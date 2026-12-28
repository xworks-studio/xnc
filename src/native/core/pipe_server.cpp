// pipe_server.cpp - console/service XNIP pipe accept loop, handshake, and
// frame dispatch. Split units: timed_io.cpp, capture_supervisor.cpp,
// worker_spawn.cpp, sas_handler.cpp.
#include "core_internal.h"
#include "pipe_server.h"
#include "timed_io.h"

#include "../common/handshake.h"
#include "../common/log.h"
#include "watchdog.h"

#include <bcrypt.h>
#include <sddl.h>

#include <chrono>
#include <condition_variable>
#include <mutex>
#include <thread>
#include <vector>

namespace xnc {

std::atomic<bool> g_stop{false};
Watchdog* g_wd = nullptr;
BOOL (WINAPI* g_terminate_process)(HANDLE, UINT) = nullptr;

namespace {

// DACL: SYSTEM + Administrators full access, everyone else denied (spec 9.1).
constexpr wchar_t kSddl[] = L"D:P(A;;GA;;;SY)(A;;GA;;;BA)";

WtsMonitor g_wts;

std::mutex g_conn_mu;
std::condition_variable g_conn_cv;
size_t g_active_conns = 0;

BOOL WINAPI OnCtrlEvent(DWORD type) {
  XNC_LOG_INFO("console control event %lu, stopping", type);
  g_stop = true;
  return TRUE;
}

bool ServerHandshake(TimedIo& io, const uint8_t* secret, size_t secret_len,
                     uint32_t* client_pid) {
  Frame f;
  if (ReadFrameTimed(io, f) != DecodeResult::Ok || f.message_type != kMsgHello) {
    XNC_LOG_INFO("handshake: expected HELLO, disconnecting");
    return false;
  }
  uint32_t pid = 0;
  uint8_t cnonce[kNonceSize];
  if (DecodeHello(f, pid, cnonce) != DecodeResult::Ok) {
    XNC_LOG_INFO("handshake: malformed HELLO, disconnecting");
    return false;
  }
  uint8_t ononce[kNonceSize];
  NTSTATUS rng = BCryptGenRandom(nullptr, ononce, static_cast<ULONG>(kNonceSize),
                                 BCRYPT_USE_SYSTEM_PREFERRED_RNG);
  if (!BCRYPT_SUCCESS(rng)) {
    XNC_LOG_ERROR("handshake: BCryptGenRandom failed status=0x%08lX", (unsigned long)rng);
    return false;
  }
  uint8_t proof[kProofSize];
  if (!HmacSha256(secret, secret_len, cnonce, kNonceSize, proof)) {
    XNC_LOG_ERROR("handshake: HMAC failed");
    return false;
  }
  Frame hp{0, kMsgHelloProof, 0, EncodeHelloProof(GetCurrentProcessId(), ononce, proof)};
  if (!WriteFrameTimed(io, hp)) {
    XNC_LOG_INFO("handshake: send HELLO_PROOF failed, disconnecting");
    return false;
  }
  if (ReadFrameTimed(io, f) != DecodeResult::Ok || f.message_type != kMsgProof) {
    XNC_LOG_INFO("handshake: expected PROOF, disconnecting");
    return false;
  }
  uint8_t cproof[kProofSize], want[kProofSize];
  if (DecodeProof(f, cproof) != DecodeResult::Ok ||
      !HmacSha256(secret, secret_len, ononce, kNonceSize, want)) {
    XNC_LOG_INFO("handshake: malformed PROOF, disconnecting");
    return false;
  }
  uint8_t diff = 0;
  for (size_t i = 0; i < kProofSize; i++) diff |= want[i] ^ cproof[i];
  if (diff != 0) {
    XNC_LOG_ERROR("handshake: client proof rejected, disconnecting");
    return false;
  }
  *client_pid = pid;
  return true;
}

void ServeFrames(TimedIo& io, Watchdog* wd, uint32_t client_pid) {
  XNC_LOG_INFO("connection established (client pid=%lu)", client_pid);
  for (;;) {
    Frame f;
    DecodeResult r = ReadFrameTimed(io, f);
    if (wd != nullptr) wd->Heartbeat();
    if (r != DecodeResult::Ok) {
      if (!g_stop.load()) {
        XNC_LOG_INFO("client pid=%lu disconnected (decode=%d)", client_pid, (int)r);
      }
      return;
    }
    switch (f.message_type) {
      case kMsgPing: {
        Frame pong{kFlagResponse, kMsgPong, f.request_id, {}};
        if (!WriteFrameTimed(io, pong)) return;
        break;
      }
      case kMsgStartCapture: {
        Frame resp = HandleStartCapture(f, wd);
        if (wd != nullptr) wd->Heartbeat();
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgStopCapture: {
        Frame resp = HandleStopCapture(f);
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgSas: {
        Frame resp = HandleSas(f, client_pid);
        if (wd != nullptr) wd->Heartbeat();
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgSnapshot: {
        Frame resp = HandleSnapshot(f, wd);
        if (wd != nullptr) wd->Heartbeat();
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgCreateShell: {
        Frame resp = HandleCreateShell(f, wd);
        if (wd != nullptr) wd->Heartbeat();
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgKillShell: {
        Frame resp = HandleKillShell(f);
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgStartTool: {
        Frame resp = HandleStartTool(f, wd);
        if (wd != nullptr) wd->Heartbeat();
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgStopTool: {
        Frame resp = HandleStopTool(f);
        if (!WriteFrameTimed(io, resp)) return;
        break;
      }
      case kMsgBye:
        XNC_LOG_INFO("client pid=%lu said BYE", client_pid);
        return;
      default: {
        XNC_LOG_INFO("unknown message type=0x%04x from pid=%lu, replying FlagError",
                     f.message_type, client_pid);
        Frame err{kFlagResponse | kFlagError, f.message_type, f.request_id, {}};
        if (!WriteFrameTimed(io, err)) return;
        break;
      }
    }
  }
}

}  // namespace

bool WaitPipeReady(const wchar_t* name, Watchdog* wd) {
  const ULONGLONG deadline = GetTickCount64() + kPipeReadyWaitMs;
  for (;;) {
    if (WaitNamedPipeW(name, 50)) return true;
    const DWORD e = GetLastError();
    if (wd != nullptr) wd->Heartbeat();
    if (e != ERROR_FILE_NOT_FOUND && e != ERROR_PIPE_BUSY) {
      XNC_LOG_ERROR("capture pipe wait failed err=%lu", e);
      return false;
    }
    if (GetTickCount64() >= deadline) return false;
    Sleep(50);
  }
}

std::wstring WidenUtf8(const std::string& s) {
  if (s.empty()) return L"";
  int n = MultiByteToWideChar(CP_UTF8, 0, s.data(), static_cast<int>(s.size()),
                              nullptr, 0);
  if (n <= 0) return L"";
  std::wstring w(static_cast<size_t>(n), L'\0');
  MultiByteToWideChar(CP_UTF8, 0, s.data(), static_cast<int>(s.size()), &w[0],
                      n);
  return w;
}

void RequestCoreStop() {
  XNC_LOG_INFO("core stop requested (service), stopping");
  g_stop = true;
}

WtsMonitor& CoreWts() { return g_wts; }

bool ServeConnection(HANDLE pipe, Watchdog* wd, const uint8_t* secret,
                     size_t secret_len, uint32_t* client_pid) {
  TimedIo io(pipe, wd);
  if (!io.Ok()) {
    XNC_LOG_ERROR("CreateEvent failed err=%lu", GetLastError());
    return false;
  }
  *client_pid = 0;
  if (!ServerHandshake(io, secret, secret_len, client_pid)) return false;
  ServeFrames(io, wd, *client_pid);
  return true;
}

int RunPipeServer(const wchar_t* pipe_name, const uint8_t* secret, size_t secret_len) {
  SetConsoleCtrlHandler(OnCtrlEvent, TRUE);
  Watchdog* wd = new Watchdog();
  wd->Start();
  g_wd = wd;
  XNC_LOG_INFO("console pipe server starting (pipe=%ls)", pipe_name);

  {
    WtsMonitor::Opts mo;
    mo.on_change = OnActiveConsoleSessionChanged;
    g_wts.Configure(mo);
    g_wts.Start();
    XNC_LOG_INFO("wts monitor active console session=%lu",
                 static_cast<unsigned long>(g_wts.console_session()));
  }

  PSECURITY_DESCRIPTOR sd = nullptr;
  if (!ConvertStringSecurityDescriptorToSecurityDescriptorW(
          kSddl, SDDL_REVISION_1, &sd, nullptr)) {
    XNC_LOG_ERROR("SDDL parse failed err=%lu", GetLastError());
    return 1;
  }
  SECURITY_ATTRIBUTES sa{sizeof(sa), sd, FALSE};

  int rc = 1;
  bool first_instance = true;
  for (;;) {
    const DWORD access = PIPE_ACCESS_DUPLEX | FILE_FLAG_OVERLAPPED |
                         (first_instance ? FILE_FLAG_FIRST_PIPE_INSTANCE : 0);
    first_instance = false;
    HANDLE pipe = CreateNamedPipeW(
        pipe_name, access,
        PIPE_TYPE_BYTE | PIPE_READMODE_BYTE | PIPE_WAIT,
        PIPE_UNLIMITED_INSTANCES, kBufSize, kBufSize,
        0, &sa);
    if (pipe == INVALID_HANDLE_VALUE) {
      XNC_LOG_ERROR("CreateNamedPipe failed err=%lu (name taken by another instance?)",
                    GetLastError());
      break;
    }
    XNC_LOG_INFO("listening on %ls", pipe_name);

    HANDLE ev = CreateEventW(nullptr, TRUE, FALSE, nullptr);
    OVERLAPPED ov{};
    ov.hEvent = ev;
    BOOL connected = ConnectNamedPipe(pipe, &ov);
    DWORD err = connected ? 0 : GetLastError();
    bool ok = connected || err == ERROR_PIPE_CONNECTED;
    if (!ok && err == ERROR_IO_PENDING && ev) {
      for (;;) {
        DWORD w = WaitForSingleObject(ev, kWaitSliceMs);
        if (w == WAIT_OBJECT_0) {
          DWORD unused = 0;
          ok = GetOverlappedResult(pipe, &ov, &unused, FALSE) != 0;
          break;
        }
        if (w != WAIT_TIMEOUT) {
          CancelIoEx(pipe, &ov);
          DWORD drained = 0;
          GetOverlappedResult(pipe, &ov, &drained, TRUE);
          break;
        }
        wd->Heartbeat();
        if (g_stop.load()) {
          // 同步等待取消完成,防止 CloseHandle(ev)/退栈后 ov 悬垂写。
          CancelIoEx(pipe, &ov);
          DWORD drained = 0;
          GetOverlappedResult(pipe, &ov, &drained, TRUE);
          break;
        }
      }
    }
    if (ev) CloseHandle(ev);
    if (g_stop.load()) {
      CloseHandle(pipe);
      rc = 0;
      break;
    }
    if (!ok) {
      XNC_LOG_ERROR("ConnectNamedPipe failed err=%lu", GetLastError());
      CloseHandle(pipe);
      break;
    }

    wd->Heartbeat();
    XNC_LOG_INFO("client connected");
    // 每连接线程持有 secret 独立拷贝,避免 RunPipeServer 返回后指针悬垂。
    std::vector<uint8_t> secret_copy(secret, secret + secret_len);
    {
      std::lock_guard<std::mutex> lk(g_conn_mu);
      g_active_conns++;
    }
    std::thread([pipe, wd, secret_copy = std::move(secret_copy)]() {
      uint32_t client_pid = 0;
      ServeConnection(pipe, wd, secret_copy.data(), secret_copy.size(),
                      &client_pid);
      FlushFileBuffers(pipe);
      DisconnectNamedPipe(pipe);
      CloseHandle(pipe);
      XNC_LOG_INFO("connection closed, accepting next");
      {
        std::lock_guard<std::mutex> lk(g_conn_mu);
        if (g_active_conns > 0) g_active_conns--;
      }
      g_conn_cv.notify_all();
    }).detach();
  }

  LocalFree(sd);
  g_wts.Stop();
  ShutdownCaptureChild();
  ShutdownShellAndToolChildren();

  // 有界排空活跃连接线程(各 TimedIo 在 g_stop 后一个 slice 内退出)。
  {
    std::unique_lock<std::mutex> lk(g_conn_mu);
    g_conn_cv.wait_for(lk, std::chrono::seconds(10),
                       [] { return g_active_conns == 0; });
  }
  if (rc == 0) XNC_LOG_INFO("shutting down (Ctrl+C)");
  return rc;
}

}  // namespace xnc
