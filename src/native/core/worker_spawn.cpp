// worker_spawn.cpp - CreateShell/KillShell (0x0120/0x0121) and
// StartTool/StopTool (0x0130/0x0131) spawning, payload codec, and teardown.
#include "core_internal.h"

#include "../common/log.h"
#include "spawn.h"
#include "token_manager.h"
#include "watchdog.h"

#include <bcrypt.h>

#include <atomic>
#include <cstdio>
#include <map>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace xnc {
namespace {

struct ShellHost {
  std::mutex mu;
  std::map<DWORD, HANDLE> children;
};
ShellHost g_shells;

struct ToolHost {
  std::mutex mu;
  std::map<DWORD, HANDLE> children;
};
ToolHost g_tools;

ShellTokenFn g_shell_token_fn = nullptr;
ShellSpawnFn g_shell_spawn_fn = nullptr;

bool RealShellToken(uint32_t session, uint8_t token_kind, HANDLE* out);
ShellSpawnResult RealShellSpawn(const ShellCreateReq& req, uint32_t session,
                                const wchar_t* pipe_name, const uint8_t* secret,
                                HANDLE token, Watchdog* wd);

ShellTokenFn CurrentShellTokenFn() {
  return g_shell_token_fn != nullptr ? g_shell_token_fn : &RealShellToken;
}
ShellSpawnFn CurrentShellSpawnFn() {
  return g_shell_spawn_fn != nullptr ? g_shell_spawn_fn : &RealShellSpawn;
}

void WatchShellChild(DWORD pid, HANDLE child) {
  WaitForSingleObject(child, INFINITE);
  DWORD code = 0;
  if (!GetExitCodeProcess(child, &code)) code = 1;
  XNC_LOG_INFO("worker_exited kind=shell pid=%lu exit=%lu", pid, code);
  {
    std::lock_guard<std::mutex> lk(g_shells.mu);
    auto it = g_shells.children.find(pid);
    if (it != g_shells.children.end() && it->second == child)
      g_shells.children.erase(it);
  }
  CloseHandle(child);
}

void WatchToolChild(DWORD pid, HANDLE child) {
  WaitForSingleObject(child, INFINITE);
  DWORD code = 0;
  if (!GetExitCodeProcess(child, &code)) code = 1;
  XNC_LOG_INFO("worker_exited kind=tool pid=%lu exit=%lu", pid, code);
  {
    std::lock_guard<std::mutex> lk(g_tools.mu);
    auto it = g_tools.children.find(pid);
    if (it != g_tools.children.end() && it->second == child)
      g_tools.children.erase(it);
  }
  CloseHandle(child);
}

bool RealShellToken(uint32_t session, uint8_t token_kind, HANDLE* out) {
  if (out == nullptr) return false;
  *out = nullptr;
  if (token_kind == 0) {
    if (WTSQueryUserToken(session, out) == FALSE) {
      XNC_LOG_ERROR("create_shell: WTSQueryUserToken(%u) failed err=%lu",
                    session, GetLastError());
      return false;
    }
    return true;
  }
  std::string err;
  if (!TokenManager::SessionSystemToken(session, out, &err)) {
    XNC_LOG_ERROR("create_shell: session token failed err=\"%s\"", err.c_str());
    return false;
  }
  return true;
}

ShellSpawnResult RealShellSpawn(const ShellCreateReq& req, uint32_t session,
                                const wchar_t* pipe_name, const uint8_t* secret,
                                HANDLE token, Watchdog* wd) {
  (void)session;
  ShellSpawnResult r{};

  HANDLE sec_rd = nullptr, sec_wr = nullptr;
  SECURITY_ATTRIBUTES inherit_sa{sizeof(inherit_sa), nullptr, TRUE};
  // 显式指定管道缓冲区大于 secret 行 + 命令帧,防 WriteFile 阻塞。
  const DWORD pipe_buf = static_cast<DWORD>(req.cmd.size() + 256);
  if (!CreatePipe(&sec_rd, &sec_wr, &inherit_sa, pipe_buf) ||
      !SetHandleInformation(sec_wr, HANDLE_FLAG_INHERIT, 0)) {
    const DWORD pipe_err = GetLastError();
    if (sec_rd) CloseHandle(sec_rd);
    if (sec_wr) CloseHandle(sec_wr);
    XNC_LOG_ERROR("create_shell: secret stdin pipe failed err=%lu", pipe_err);
    snprintf(r.err, sizeof(r.err), "%s", "INTERNAL");
    return r;
  }

  wchar_t cols[8], rows[8], timeout[12];
  swprintf(cols, 8, L"%u", req.cols);
  swprintf(rows, 8, L"%u", req.rows);
  swprintf(timeout, 12, L"%u", req.timeout_sec);
  std::vector<std::wstring> args = {L"--pipe",         pipe_name,
                                    L"--secret-stdin",
                                    L"--profile",      ShellProfileWName(req.profile),
                                    L"--mode",         req.mode == 1 ? L"oneshot" : L"interactive",
                                    L"--cols",         cols,
                                    L"--rows",         rows};
  const std::wstring cwd_w = WidenUtf8(req.cwd);
  if (!cwd_w.empty()) {
    args.push_back(L"--cwd");
    args.push_back(cwd_w);
  }
  for (const auto& kv : SplitShellEnv(req.env)) {
    args.push_back(L"--env");
    args.push_back(WidenUtf8(kv));
  }
  if (!req.cmd.empty()) {
    args.push_back(L"--command-stdin");
  }
  args.push_back(L"--timeout");
  args.push_back(timeout);
  args.push_back(L"--log-file");
  args.push_back(LogFilePath(L"xnc-shell.log"));

  std::vector<wchar_t*> av;
  for (auto& a : args) av.push_back(&a[0]);
  std::wstring cmd;
  std::string cmd_err;
  if (!BuildChildCommandLine(L"xnc-shell.exe", static_cast<int>(av.size()),
                             av.data(), 0, &cmd, &cmd_err)) {
    CloseHandle(sec_rd);
    CloseHandle(sec_wr);
    XNC_LOG_ERROR("create_shell: child cmdline rejected err=\"%s\"",
                  cmd_err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "BAD_PAYLOAD");
    return r;
  }

  DWORD pid = 0;
  HANDLE child = nullptr;
  std::string err;
  if (!SpawnInSession(token, L"xnc-shell.exe", cmd.c_str(), &pid, &child,
                      &err, sec_rd)) {
    CloseHandle(sec_rd);
    CloseHandle(sec_wr);
    XNC_LOG_ERROR("create_shell: spawn failed err=\"%s\"", err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "SPAWN_FAILED");
    return r;
  }
  CloseHandle(sec_rd);

  {
    char hexline[2 * kDesktopSecretLen + 2] = {0};
    for (size_t i = 0; i < kDesktopSecretLen; i++)
      sprintf_s(hexline + 2 * i, 3, "%02x", secret[i]);
    hexline[2 * kDesktopSecretLen] = '\n';
    DWORD wrote = 0;
    if (!WriteFile(sec_wr, hexline, 2 * kDesktopSecretLen + 1, &wrote,
                   nullptr) ||
        wrote != 2 * kDesktopSecretLen + 1) {
      XNC_LOG_ERROR("create_shell: secret stdin write failed err=%lu",
                    GetLastError());
    }
    if (!req.cmd.empty()) {
      const uint32_t clen = static_cast<uint32_t>(req.cmd.size());
      const unsigned char hdr[4] = {static_cast<unsigned char>(clen & 0xFF),
                                    static_cast<unsigned char>((clen >> 8) & 0xFF),
                                    static_cast<unsigned char>((clen >> 16) & 0xFF),
                                    static_cast<unsigned char>((clen >> 24) & 0xFF)};
      if (!WriteFile(sec_wr, hdr, sizeof(hdr), &wrote, nullptr) ||
          wrote != sizeof(hdr) ||
          !WriteFile(sec_wr, req.cmd.data(), clen, &wrote, nullptr) ||
          wrote != clen) {
        XNC_LOG_ERROR("create_shell: command stdin frame write failed err=%lu",
                      GetLastError());
      }
    }
    CloseHandle(sec_wr);
  }

  if (wd != nullptr) wd->Heartbeat();
  if (!WaitPipeReady(pipe_name, wd)) {
    XNC_LOG_ERROR("create_shell: shell pipe not ready in %lums, killing pid=%lu",
                  kPipeReadyWaitMs, pid);
    TerminateProcess(child, 1);
    CloseHandle(child);
    snprintf(r.err, sizeof(r.err), "%s", "PIPE_TIMEOUT");
    return r;
  }

  r.ok = true;
  r.pid = pid;
  r.child = child;
  return r;
}

struct ToolSpawnResult {
  bool ok = false;
  DWORD pid = 0;
  HANDLE child = nullptr;
  char err[24] = {0};
};

ToolSpawnResult RealToolSpawn(uint32_t session, const wchar_t* pipe_name,
                              const uint8_t* secret, HANDLE token,
                              Watchdog* wd) {
  (void)session;
  ToolSpawnResult r{};

  HANDLE sec_rd = nullptr, sec_wr = nullptr;
  SECURITY_ATTRIBUTES inherit_sa{sizeof(inherit_sa), nullptr, TRUE};
  const DWORD pipe_buf = static_cast<DWORD>(2 * kDesktopSecretLen + 256);
  if (!CreatePipe(&sec_rd, &sec_wr, &inherit_sa, pipe_buf) ||
      !SetHandleInformation(sec_wr, HANDLE_FLAG_INHERIT, 0)) {
    const DWORD pipe_err = GetLastError();
    if (sec_rd) CloseHandle(sec_rd);
    if (sec_wr) CloseHandle(sec_wr);
    XNC_LOG_ERROR("start_tool: secret stdin pipe failed err=%lu", pipe_err);
    snprintf(r.err, sizeof(r.err), "%s", "INTERNAL");
    return r;
  }

  std::vector<std::wstring> args = {L"--pipe", pipe_name, L"--secret-stdin",
                                    L"--log-file", LogFilePath(L"xnc-uia.log")};
  std::vector<wchar_t*> av;
  for (auto& a : args) av.push_back(&a[0]);
  std::wstring cmd;
  std::string cmd_err;
  if (!BuildChildCommandLine(L"xnc-uia.exe", static_cast<int>(av.size()),
                             av.data(), 0, &cmd, &cmd_err)) {
    CloseHandle(sec_rd);
    CloseHandle(sec_wr);
    XNC_LOG_ERROR("start_tool: child cmdline rejected err=\"%s\"",
                  cmd_err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "BAD_PAYLOAD");
    return r;
  }

  DWORD pid = 0;
  HANDLE child = nullptr;
  std::string err;
  if (!SpawnInSession(token, L"xnc-uia.exe", cmd.c_str(), &pid, &child,
                      &err, sec_rd)) {
    CloseHandle(sec_rd);
    CloseHandle(sec_wr);
    XNC_LOG_ERROR("start_tool: spawn failed err=\"%s\"", err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "SPAWN_FAILED");
    return r;
  }
  CloseHandle(sec_rd);

  {
    char hexline[2 * kDesktopSecretLen + 2] = {0};
    for (size_t i = 0; i < kDesktopSecretLen; i++)
      sprintf_s(hexline + 2 * i, 3, "%02x", secret[i]);
    hexline[2 * kDesktopSecretLen] = '\n';
    DWORD wrote = 0;
    if (!WriteFile(sec_wr, hexline, 2 * kDesktopSecretLen + 1, &wrote,
                   nullptr) ||
        wrote != 2 * kDesktopSecretLen + 1) {
      XNC_LOG_ERROR("start_tool: secret stdin write failed err=%lu",
                    GetLastError());
    }
    CloseHandle(sec_wr);
  }

  if (wd != nullptr) wd->Heartbeat();
  if (!WaitPipeReady(pipe_name, wd)) {
    XNC_LOG_ERROR("start_tool: tool pipe not ready in %lums, killing pid=%lu",
                  kPipeReadyWaitMs, pid);
    TerminateProcess(child, 1);
    CloseHandle(child);
    snprintf(r.err, sizeof(r.err), "%s", "PIPE_TIMEOUT");
    return r;
  }

  r.ok = true;
  r.pid = pid;
  r.child = child;
  return r;
}

}  // namespace

Frame HandleCreateShell(const Frame& req, Watchdog* wd) {
  ShellCreateReq sr;
  if (!DecodeShellCreatePayload(req.payload.data(), req.payload.size(), &sr) ||
      !ShellProfileAllowed(sr.profile) || !ShellTokenKindAllowed(sr.token_kind) ||
      sr.mode > 1 || (sr.mode == 1 && sr.cmd.empty()))
    return ErrorFrame(kMsgCreateShell, req.request_id, "BAD_PAYLOAD");
  for (const auto& kv : SplitShellEnv(sr.env)) {
    if (kv.find('=') == std::string::npos)
      return ErrorFrame(kMsgCreateShell, req.request_id, "BAD_PAYLOAD");
  }
  uint32_t wts = sr.wts == 0xFFFFFFFFu ? CoreWts().console_session() : sr.wts;
  if (!SessionTargetAllowed(wts, CoreWts().console_session()))
    return ErrorFrame(kMsgCreateShell, req.request_id, "SESSION_MISMATCH");

  uint8_t secret[kDesktopSecretLen];
  NTSTATUS rng = BCryptGenRandom(nullptr, secret, sizeof(secret),
                                 BCRYPT_USE_SYSTEM_PREFERRED_RNG);
  if (!BCRYPT_SUCCESS(rng)) {
    XNC_LOG_ERROR("create_shell: secret RNG failed status=0x%08lX",
                  (unsigned long)rng);
    return ErrorFrame(kMsgCreateShell, req.request_id, "RNG_FAILED");
  }

  static std::atomic<uint32_t> s_shell_counter{0};
  wchar_t pipe_name[96];
  swprintf(pipe_name, 96, L"\\\\.\\pipe\\xnc-shell-%lu-%u",
           GetCurrentProcessId(), s_shell_counter.fetch_add(1) + 1);

  HANDLE token = nullptr;
  if (!CurrentShellTokenFn()(wts, sr.token_kind, &token)) {
    if (token != nullptr) CloseHandle(token);
    return ErrorFrame(kMsgCreateShell, req.request_id,
                      sr.token_kind == 0 ? "NO_ACTIVE_SESSION" : "TOKEN_FAILED");
  }
  ShellSpawnResult r =
      CurrentShellSpawnFn()(sr, wts, pipe_name, secret, token, wd);
  CloseHandle(token);
  if (!r.ok) {
    XNC_LOG_ERROR("create_shell: spawn failed code=%s", r.err);
    return ErrorFrame(kMsgCreateShell, req.request_id, r.err);
  }

  {
    std::lock_guard<std::mutex> lk(g_shells.mu);
    g_shells.children[r.pid] = r.child;
  }
  XNC_LOG_INFO(
      "shell_spawned kind=%s token=%s pid=%lu pipe=%ls mode=%s",
      ShellProfileName(sr.profile), sr.token_kind == 0 ? "user" : "system",
      r.pid, pipe_name, sr.mode == 1 ? "oneshot" : "interactive");
  std::thread(WatchShellChild, r.pid, r.child).detach();
  return EncodeCreateShellOk(kMsgCreateShell, req, r.pid, pipe_name, secret);
}

Frame HandleKillShell(const Frame& req) {
  if (req.payload.size() != 4)
    return ErrorFrame(kMsgKillShell, req.request_id, "BAD_PAYLOAD");
  const uint32_t pid = GetU32(req.payload.data());
  std::lock_guard<std::mutex> lk(g_shells.mu);
  auto it = g_shells.children.find(pid);
  if (it != g_shells.children.end()) {
    XNC_LOG_INFO("kill_shell pid=%u (scoped by stored handle)", pid);
    if (g_terminate_process != nullptr)
      g_terminate_process(it->second, 1);
    else
      TerminateProcess(it->second, 1);
  } else {
    XNC_LOG_INFO("kill_shell pid=%u unknown (idempotent ok)", pid);
  }
  return Frame{kFlagResponse, kMsgKillShell, req.request_id, {}};
}

Frame HandleStartTool(const Frame& req, Watchdog* wd) {
  if (req.payload.size() != 5)
    return ErrorFrame(kMsgStartTool, req.request_id, "BAD_PAYLOAD");
  const uint32_t raw_wts = GetU32(req.payload.data());
  const uint8_t token_kind = req.payload[4];
  if (token_kind != 0) {
    XNC_LOG_INFO("start_tool: token_kind=%u rejected (user token only)",
                 token_kind);
    return ErrorFrame(kMsgStartTool, req.request_id, "BAD_PAYLOAD");
  }
  uint32_t wts = raw_wts == 0xFFFFFFFFu ? CoreWts().console_session() : raw_wts;
  if (!SessionTargetAllowed(wts, CoreWts().console_session()))
    return ErrorFrame(kMsgStartTool, req.request_id, "SESSION_MISMATCH");

  uint8_t secret[kDesktopSecretLen];
  NTSTATUS rng = BCryptGenRandom(nullptr, secret, sizeof(secret),
                                 BCRYPT_USE_SYSTEM_PREFERRED_RNG);
  if (!BCRYPT_SUCCESS(rng)) {
    XNC_LOG_ERROR("start_tool: secret RNG failed status=0x%08lX",
                  (unsigned long)rng);
    return ErrorFrame(kMsgStartTool, req.request_id, "RNG_FAILED");
  }

  static std::atomic<uint32_t> s_tool_counter{0};
  wchar_t pipe_name[96];
  swprintf(pipe_name, 96, L"\\\\.\\pipe\\xnc-uia-%lu-%u",
           GetCurrentProcessId(), s_tool_counter.fetch_add(1) + 1);

  HANDLE token = nullptr;
  if (!CurrentShellTokenFn()(wts, token_kind, &token)) {
    if (token != nullptr) CloseHandle(token);
    return ErrorFrame(kMsgStartTool, req.request_id, "NO_ACTIVE_SESSION");
  }
  ToolSpawnResult r = RealToolSpawn(wts, pipe_name, secret, token, wd);
  CloseHandle(token);
  if (!r.ok) {
    XNC_LOG_ERROR("start_tool: spawn failed code=%s", r.err);
    return ErrorFrame(kMsgStartTool, req.request_id, r.err);
  }

  {
    std::lock_guard<std::mutex> lk(g_tools.mu);
    g_tools.children[r.pid] = r.child;
  }
  XNC_LOG_INFO("tool_spawned kind=uia pid=%lu pipe=%ls", r.pid, pipe_name);
  std::thread(WatchToolChild, r.pid, r.child).detach();
  return EncodeCreateShellOk(kMsgStartTool, req, r.pid, pipe_name, secret);
}

Frame HandleStopTool(const Frame& req) {
  if (req.payload.size() != 4)
    return ErrorFrame(kMsgStopTool, req.request_id, "BAD_PAYLOAD");
  const uint32_t pid = GetU32(req.payload.data());
  std::lock_guard<std::mutex> lk(g_tools.mu);
  auto it = g_tools.children.find(pid);
  if (it != g_tools.children.end()) {
    XNC_LOG_INFO("stop_tool pid=%u (scoped by stored handle)", pid);
    if (g_terminate_process != nullptr)
      g_terminate_process(it->second, 1);
    else
      TerminateProcess(it->second, 1);
  } else {
    XNC_LOG_INFO("stop_tool pid=%u unknown (idempotent ok)", pid);
  }
  return Frame{kFlagResponse, kMsgStopTool, req.request_id, {}};
}

void ShutdownShellAndToolChildren() {
  {
    std::lock_guard<std::mutex> lk(g_shells.mu);
    for (auto& e : g_shells.children) {
      XNC_LOG_INFO("shutdown: terminating shell child pid=%lu", e.first);
      TerminateProcess(e.second, 1);
    }
  }
  {
    std::lock_guard<std::mutex> lk(g_tools.mu);
    for (auto& e : g_tools.children) {
      XNC_LOG_INFO("shutdown: terminating tool child pid=%lu", e.first);
      TerminateProcess(e.second, 1);
    }
  }
}

void SetShellTokenForTest(ShellTokenFn fn) { g_shell_token_fn = fn; }
void SetShellSpawnForTest(ShellSpawnFn fn) { g_shell_spawn_fn = fn; }

static const char* const kShellProfileNames[] = {"POWERSHELL", "PWSH", "CMD",
                                                 "BASH"};
bool ShellProfileAllowed(uint8_t profile) {
  return profile < sizeof(kShellProfileNames) / sizeof(kShellProfileNames[0]);
}
const char* ShellProfileName(uint8_t profile) {
  return ShellProfileAllowed(profile) ? kShellProfileNames[profile] : "?";
}
const wchar_t* ShellProfileWName(uint8_t profile) {
  static const wchar_t* const w[] = {L"POWERSHELL", L"PWSH", L"CMD", L"BASH"};
  return ShellProfileAllowed(profile) ? w[profile] : L"?";
}
bool ShellTokenKindAllowed(uint8_t kind) { return kind <= 1; }

bool DecodeShellCreatePayload(const uint8_t* p, size_t n, ShellCreateReq* out) {
  if (p == nullptr || out == nullptr || n < 21) return false;
  size_t off = 0;
  auto u8 = [&]() { return p[off++]; };
  auto u16 = [&](uint16_t* dst) {
    if (n - off < 2) return false;
    *dst = static_cast<uint16_t>(static_cast<uint16_t>(p[off]) |
                                 static_cast<uint16_t>(p[off + 1]) << 8);
    off += 2;
    return true;
  };
  auto u32 = [&](uint32_t* dst) {
    if (n - off < 4) return false;
    *dst = static_cast<uint32_t>(p[off]) |
           static_cast<uint32_t>(p[off + 1]) << 8 |
           static_cast<uint32_t>(p[off + 2]) << 16 |
           static_cast<uint32_t>(p[off + 3]) << 24;
    off += 4;
    return true;
  };
  auto blob = [&](const char** dst, size_t* dst_len) {
    uint16_t len = 0;
    if (!u16(&len)) return false;
    if (n - off < len) return false;
    *dst = reinterpret_cast<const char*>(p + off);
    *dst_len = len;
    off += len;
    return true;
  };
  if (!u32(&out->wts)) return false;
  if (n - off < 3) return false;
  out->token_kind = u8();
  out->profile = u8();
  out->mode = u8();
  if (!u16(&out->cols) || !u16(&out->rows)) return false;
  const char *cwd = nullptr, *env = nullptr, *cmd = nullptr;
  size_t cwd_len = 0, env_len = 0, cmd_len = 0;
  if (!blob(&cwd, &cwd_len) || !blob(&env, &env_len) || !blob(&cmd, &cmd_len))
    return false;
  if (!u32(&out->timeout_sec)) return false;
  if (off != n) return false;
  out->cwd.assign(cwd, cwd_len);
  out->env.assign(env, env_len);
  out->cmd.assign(cmd, cmd_len);
  return true;
}

std::vector<std::string> SplitShellEnv(const std::string& envJoined) {
  std::vector<std::string> out;
  size_t start = 0;
  while (start <= envJoined.size()) {
    size_t nl = envJoined.find('\n', start);
    if (nl == std::string::npos) {
      if (start < envJoined.size()) out.push_back(envJoined.substr(start));
      break;
    }
    if (nl > start) out.push_back(envJoined.substr(start, nl - start));
    start = nl + 1;
  }
  return out;
}

Frame EncodeCreateShellOk(uint16_t msg_type, const Frame& req, DWORD pid,
                          const std::wstring& pipe, const uint8_t* secret) {
  std::string name;
  for (wchar_t c : pipe) name.push_back(c < 128 ? static_cast<char>(c) : '?');
  std::vector<uint8_t> p;
  p.reserve(6 + name.size() + kDesktopSecretLen);
  auto put32 = [&p](uint32_t v) {
    for (int i = 0; i < 4; i++) p.push_back(static_cast<uint8_t>(v >> (8 * i)));
  };
  put32(pid);
  p.push_back(static_cast<uint8_t>(name.size()));
  p.push_back(static_cast<uint8_t>(name.size() >> 8));
  p.insert(p.end(), name.begin(), name.end());
  p.insert(p.end(), secret, secret + kDesktopSecretLen);
  return Frame{kFlagResponse, msg_type, req.request_id, std::move(p)};
}

}  // namespace xnc
