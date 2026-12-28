// capture_supervisor.cpp - RTV capture host lifecycle, crash-loop backoff,
// and WTS session respawn supervision.
#include "core_internal.h"

#include "../common/log.h"
#include "spawn.h"
#include "token_manager.h"
#include "watchdog.h"

#include <cstdio>
#include <deque>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace xnc {
namespace {

struct CaptureHost {
  std::mutex mu;
  bool valid = false;
  // 是否有活跃的采集会话意图（仅 StartCapture 置位，StopCapture/Shutdown 清零；
  // 控制台会话切换时据此决定是否立即在新会话重拉起 xnc-host）。
  bool want_active = false;
  DWORD pid = 0;
  HANDLE child = nullptr;
  uint32_t session = 0;
  uint32_t gen = 0;
  std::string cfg;
};
CaptureHost g_capture;

struct DesktopSupervisor {
  uint32_t crash_index = 0;
  std::deque<uint64_t> exit_ms;
  uint64_t last_spawn_ms = 0;
  uint32_t restart_epoch = 0;
  bool degraded = false;
  bool restart_pending = false;
};
DesktopSupervisor g_desktop;

CaptureSpawnFn g_capture_spawn_fn = nullptr;

CaptureSpawnResult RealCaptureSpawn(uint32_t session, const std::string& cfg,
                                    Watchdog* wd, bool degraded);

CaptureSpawnFn CurrentSpawnFn() {
  return g_capture_spawn_fn != nullptr ? g_capture_spawn_fn
                                       : &RealCaptureSpawn;
}

void TerminateCaptureChildLocked(DWORD pid, HANDLE child) {
  XNC_LOG_INFO("capture child terminate pid=%lu (scoped by stored handle)",
               pid);
  g_desktop.restart_epoch += 1;
  if (g_terminate_process != nullptr)
    g_terminate_process(child, 1);
  else
    TerminateProcess(child, 1);
}

void DesktopRestartLoop(uint32_t spawn_epoch, uint32_t session,
                        std::string cfg);

void WatchCaptureChild(HANDLE child, DWORD pid, uint32_t spawn_epoch) {
  WaitForSingleObject(child, INFINITE);
  DWORD code = 0;
  if (!GetExitCodeProcess(child, &code)) code = 1;
  XNC_LOG_INFO("worker_exited kind=desktop pid=%lu exit=%lu", pid, code);

  uint32_t session = 0;
  std::string cfg;
  bool arm_restart = false;
  const uint64_t now = GetTickCount64();
  {
    std::lock_guard<std::mutex> lk(g_capture.mu);
    session = g_capture.session;
    cfg = g_capture.cfg;
    if (g_capture.child == child) {
      g_capture.valid = false;
      g_capture.child = nullptr;
      g_capture.pid = 0;
      g_capture.session = 0;
    }
    if (spawn_epoch == g_desktop.restart_epoch) {
      g_desktop.exit_ms.push_back(now);
      while (!g_desktop.exit_ms.empty() &&
             now - g_desktop.exit_ms.front() >= kCrashLoopWindowMs)
        g_desktop.exit_ms.pop_front();
      if (!g_desktop.degraded &&
          CrashLoopReached(
              std::vector<uint64_t>(g_desktop.exit_ms.begin(),
                                    g_desktop.exit_ms.end()),
              now)) {
        g_desktop.degraded = true;
        XNC_LOG_INFO(
            "crash_loop_degraded kind=desktop exits=%zu window_ms=%zu "
            "(desktop locked to --encoder libopenh264)",
            g_desktop.exit_ms.size(), (size_t)kCrashLoopWindowMs);
      }
      if (now - g_desktop.last_spawn_ms >= kCrashLoopWindowMs)
        g_desktop.crash_index = 0;
      g_desktop.crash_index += 1;
      if (!g_desktop.restart_pending) {
        g_desktop.restart_pending = true;
        arm_restart = true;
      }
    }
  }
  CloseHandle(child);
  if (arm_restart && session != 0xFFFFFFFF && !cfg.empty()) {
    std::thread(DesktopRestartLoop, spawn_epoch, session, std::move(cfg))
        .detach();
  }
}

CaptureSpawnResult RealCaptureSpawn(uint32_t session, const std::string& cfg,
                                    Watchdog* wd, bool degraded) {
  CaptureSpawnResult r{};

  HANDLE token = nullptr;
  std::string err;
  if (!TokenManager::SessionSystemToken(session, &token, &err)) {
    XNC_LOG_ERROR("start_capture: session token failed err=\"%s\"", err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "TOKEN_FAILED");
    return r;
  }

  HANDLE cfg_rd = nullptr, cfg_wr = nullptr;
  SECURITY_ATTRIBUTES inherit_sa{sizeof(inherit_sa), nullptr, TRUE};
  // 显式指定管道缓冲区大于 cfg,避免子进程启动前 WriteFile 阻塞死锁。
  const DWORD pipe_buf = static_cast<DWORD>(cfg.size() + 256);
  if (!CreatePipe(&cfg_rd, &cfg_wr, &inherit_sa, pipe_buf) ||
      !SetHandleInformation(cfg_wr, HANDLE_FLAG_INHERIT, 0)) {
    const DWORD pipe_err = GetLastError();
    if (cfg_rd) CloseHandle(cfg_rd);
    if (cfg_wr) CloseHandle(cfg_wr);
    CloseHandle(token);
    XNC_LOG_ERROR("start_capture: config stdin pipe failed err=%lu", pipe_err);
    snprintf(r.err, sizeof(r.err), "%s", "INTERNAL");
    return r;
  }

  std::vector<std::wstring> args = {L"--stdin-config"};
  args.push_back(L"--log-file");
  args.push_back(LogFilePath(L"xnc-host.log"));
  if (degraded) {
    args.push_back(L"--encoder");
    args.push_back(L"libopenh264");
  }
  std::vector<wchar_t*> av;
  for (auto& a : args) av.push_back(&a[0]);
  std::wstring cmd;
  std::string cmd_err;
  if (!BuildChildCommandLine(L"xnc-host.exe", static_cast<int>(av.size()),
                             av.data(), 0, &cmd, &cmd_err)) {
    CloseHandle(token);
    CloseHandle(cfg_rd);
    CloseHandle(cfg_wr);
    XNC_LOG_ERROR("start_capture: child cmdline rejected err=\"%s\"",
                  cmd_err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "INTERNAL");
    return r;
  }

  DWORD pid = 0;
  HANDLE child = nullptr;
  if (!SpawnInSession(token, L"xnc-host.exe", cmd.c_str(), &pid, &child,
                      &err, cfg_rd)) {
    CloseHandle(token);
    CloseHandle(cfg_rd);
    CloseHandle(cfg_wr);
    XNC_LOG_ERROR("start_capture: spawn failed err=\"%s\"", err.c_str());
    snprintf(r.err, sizeof(r.err), "%s", "SPAWN_FAILED");
    return r;
  }
  CloseHandle(token);
  CloseHandle(cfg_rd);

  {
    DWORD wrote = 0;
    if (!WriteFile(cfg_wr, cfg.data(), static_cast<DWORD>(cfg.size()), &wrote,
                   nullptr) ||
        wrote != cfg.size()) {
      XNC_LOG_ERROR("start_capture: config stdin write failed err=%lu",
                    GetLastError());
    }
    CloseHandle(cfg_wr);
  }

  if (wd != nullptr) wd->Heartbeat();
  r.ok = true;
  r.pid = pid;
  r.child = child;
  return r;
}

void DesktopRestartLoop(uint32_t spawn_epoch, uint32_t session,
                        std::string cfg) {
  for (;;) {
    uint32_t delay = 0, idx = 0;
    bool degraded = false;
    {
      std::lock_guard<std::mutex> lk(g_capture.mu);
      if (!g_capture.want_active || g_desktop.restart_epoch != spawn_epoch) {
        g_desktop.restart_pending = false;
        return;
      }
      idx = g_desktop.crash_index;
      degraded = g_desktop.degraded;
    }
    // 会话切换引发的首轮重试（crash_index==0）使用 150ms 快速重试，
    // 保留 WorkerBackoffMs(0)==1000 的既有纯函数契约。
    delay = (idx == 0) ? 150u : WorkerBackoffMs(idx);
    XNC_LOG_INFO("desktop restart in %lums (crash #%lu%s)",
                 static_cast<unsigned long>(delay),
                 static_cast<unsigned long>(idx), degraded ? " degraded" : "");
    for (uint32_t slept = 0; slept < delay && !g_stop.load(); slept += 200)
      Sleep(200);
    if (g_stop.load()) {
      std::lock_guard<std::mutex> lk(g_capture.mu);
      g_desktop.restart_pending = false;
      return;
    }
    if (g_wd != nullptr) g_wd->Heartbeat();

    {
      const uint32_t resolved = ResolveRestartSession(
          session, WTSGetActiveConsoleSessionId());
      if (resolved != session) {
        XNC_LOG_INFO("desktop restart session re-resolved old=%lu new=%lu",
                     static_cast<unsigned long>(session),
                     static_cast<unsigned long>(resolved));
        session = resolved;
      }
    }

    Watchdog* wd = g_wd;
    const CaptureSpawnResult r = CurrentSpawnFn()(session, cfg, wd, degraded);
    std::lock_guard<std::mutex> lk(g_capture.mu);
    if (!r.ok) {
      XNC_LOG_ERROR("desktop restart spawn failed code=%s", r.err);
      const uint64_t now = GetTickCount64();
      g_desktop.exit_ms.push_back(now);
      while (!g_desktop.exit_ms.empty() &&
             now - g_desktop.exit_ms.front() >= kCrashLoopWindowMs)
        g_desktop.exit_ms.pop_front();
      if (!g_desktop.degraded &&
          CrashLoopReached(std::vector<uint64_t>(g_desktop.exit_ms.begin(),
                                                 g_desktop.exit_ms.end()),
                           now)) {
        g_desktop.degraded = true;
        XNC_LOG_INFO(
            "crash_loop_degraded kind=desktop exits=%zu window_ms=%zu "
            "(desktop locked to --encoder libopenh264)",
            g_desktop.exit_ms.size(), (size_t)kCrashLoopWindowMs);
      }
      g_desktop.crash_index += 1;
      continue;
    }
    if (!g_capture.want_active || g_desktop.restart_epoch != spawn_epoch ||
        g_capture.valid) {
      XNC_LOG_INFO("desktop restart superseded, killing fresh pid=%lu", r.pid);
      TerminateProcess(r.child, 1);
      CloseHandle(r.child);
      g_desktop.restart_pending = false;
      return;
    }
    g_capture.valid = true;
    g_capture.pid = r.pid;
    g_capture.child = r.child;
    g_capture.session = session;
    g_capture.gen += 1;
    g_capture.cfg = cfg;
    g_desktop.last_spawn_ms = GetTickCount64();
    XNC_LOG_INFO("desktop restart spawned pid=%lu gen=%u session=%u%s",
                 r.pid, g_capture.gen, session,
                 degraded ? " degraded" : "");
    g_desktop.restart_pending = false;
    std::thread(WatchCaptureChild, r.child, r.pid, g_desktop.restart_epoch)
        .detach();
    return;
  }
}

}  // namespace

Frame HandleSnapshot(const Frame& req, Watchdog* wd) {
  (void)wd;
  return ErrorFrame(kMsgSnapshot, req.request_id, "SNAPSHOT_RETIRED");
}

Frame HandleStartCapture(const Frame& req, Watchdog* wd) {
  if (req.payload.size() < 6) {
    return ErrorFrame(kMsgStartCapture, req.request_id, "BAD_PAYLOAD");
  }
  const uint32_t wts = GetU32(req.payload.data());
  const size_t cfg_len = static_cast<uint16_t>(req.payload[4]) |
                         static_cast<uint16_t>(req.payload[5]) << 8;
  if (cfg_len == 0 || cfg_len > kMaxStartCfgBytes ||
      req.payload.size() != 6 + cfg_len) {
    return ErrorFrame(kMsgStartCapture, req.request_id, "BAD_PAYLOAD");
  }
  const std::string cfg(reinterpret_cast<const char*>(req.payload.data()) + 6,
                        cfg_len);
  const uint32_t active_pre = CoreWts().console_session();
  if (!SessionTargetAllowed(wts, active_pre)) {
    return ErrorFrame(kMsgStartCapture, req.request_id, "SESSION_MISMATCH");
  }

  std::lock_guard<std::mutex> lk(g_capture.mu);
  const uint32_t active = CoreWts().console_session();
  if (!SessionTargetAllowed(wts, active)) {
    return ErrorFrame(kMsgStartCapture, req.request_id, "SESSION_MISMATCH");
  }
  const bool alive = g_capture.valid && g_capture.child != nullptr &&
                     WaitForSingleObject(g_capture.child, 0) == WAIT_TIMEOUT;
  switch (DecideCaptureReuse(g_capture.valid, alive, g_capture.session,
                             active)) {
    case CaptureReuse::kReuse:
      if (g_capture.cfg == cfg) {
        g_capture.want_active = true;
        XNC_LOG_INFO("start_capture: reuse pid=%lu gen=%u session=%u",
                     g_capture.pid, g_capture.gen, g_capture.session);
        return EncodeStartCaptureOk(req, g_capture.pid, g_capture.gen);
      }
      XNC_LOG_INFO(
          "start_capture: cfg changed, restarting host pid=%lu gen=%u",
          g_capture.pid, g_capture.gen);
      TerminateCaptureChildLocked(g_capture.pid, g_capture.child);
      g_capture.valid = false;
      break;
    case CaptureReuse::kRespawnStaleSession:
      XNC_LOG_INFO(
          "start_capture: console moved %u->%u, terminating stale child "
          "pid=%lu",
          g_capture.session, active, g_capture.pid);
      TerminateCaptureChildLocked(g_capture.pid, g_capture.child);
      g_capture.valid = false;
      break;
    case CaptureReuse::kFresh:
      break;
  }

  const CaptureSpawnResult r =
      CurrentSpawnFn()(wts, cfg, wd, g_desktop.degraded);
  if (!r.ok) {
    XNC_LOG_ERROR("start_capture: spawn failed code=%s", r.err);
    return ErrorFrame(kMsgStartCapture, req.request_id, r.err);
  }

  g_capture.valid = true;
  g_capture.want_active = true;
  g_capture.pid = r.pid;
  g_capture.child = r.child;
  g_capture.session = wts;
  g_capture.gen += 1;
  g_capture.cfg = cfg;
  g_desktop.last_spawn_ms = GetTickCount64();
  XNC_LOG_INFO("start_capture: spawned pid=%lu gen=%u session=%u%s",
               r.pid, g_capture.gen, wts,
               g_desktop.degraded ? " degraded" : "");
  std::thread(WatchCaptureChild, r.child, r.pid, g_desktop.restart_epoch)
      .detach();
  return EncodeStartCaptureOk(req, r.pid, g_capture.gen);
}

Frame HandleStopCapture(const Frame& req) {
  std::lock_guard<std::mutex> lk(g_capture.mu);
  g_capture.want_active = false;
  // 无论当前 child 是否仍有效都递增 epoch，取消在途的 DesktopRestartLoop。
  g_desktop.restart_epoch += 1;
  if (g_capture.valid && g_capture.child != nullptr) {
    XNC_LOG_INFO("stop_capture: terminating pid=%lu (graceful drain = Slice3)",
                 g_capture.pid);
    TerminateCaptureChildLocked(g_capture.pid, g_capture.child);
    g_capture.valid = false;
  } else {
    XNC_LOG_INFO("stop_capture: idle (idempotent ok)");
  }
  return Frame{kFlagResponse, kMsgStopCapture, req.request_id, {}};
}

void ShutdownCaptureChild() {
  std::lock_guard<std::mutex> lk(g_capture.mu);
  g_capture.want_active = false;
  g_desktop.restart_epoch += 1;
  if (g_capture.valid && g_capture.child != nullptr) {
    XNC_LOG_INFO("shutdown: terminating capture child pid=%lu", g_capture.pid);
    TerminateCaptureChildLocked(g_capture.pid, g_capture.child);
    g_capture.valid = false;
  }
}

CaptureReuse DecideCaptureReuse(bool child_valid, bool child_running,
                                uint32_t child_session,
                                uint32_t active_session) {
  if (!child_valid || !child_running) return CaptureReuse::kFresh;
  if (child_session == active_session) return CaptureReuse::kReuse;
  return CaptureReuse::kRespawnStaleSession;
}

void OnActiveConsoleSessionChanged(const WtsSessionChange& change) {
  uint32_t spawn_epoch = 0;
  std::string retry_cfg;
  bool arm_retry = false;
  {
    std::lock_guard<std::mutex> lk(g_capture.mu);
    if (g_capture.valid && g_capture.child != nullptr) {
      XNC_LOG_INFO(
          "session_changed: terminating capture child pid=%lu (child "
          "session=%u, console now %u)",
          g_capture.pid, g_capture.session, change.to);
      TerminateCaptureChildLocked(g_capture.pid, g_capture.child);
      g_capture.valid = false;
    }
    if (g_capture.want_active && !g_capture.cfg.empty() &&
        change.to != 0xFFFFFFFF) {
      // 若旧子进程已提前退出（g_capture.valid==false），仍递增 epoch 使上一会话的重试线程失效。
      g_desktop.restart_epoch += 1;
      // 登录/切换用户后立即尝试在新会话拉起 xnc-host，消除等待下一轮 StartCapture 的空窗。
      const CaptureSpawnResult r =
          CurrentSpawnFn()(change.to, g_capture.cfg, g_wd, g_desktop.degraded);
      if (r.ok) {
        g_capture.valid = true;
        g_capture.pid = r.pid;
        g_capture.child = r.child;
        g_capture.session = change.to;
        g_capture.gen += 1;
        g_desktop.last_spawn_ms = GetTickCount64();
        g_desktop.crash_index = 0;
        XNC_LOG_INFO(
            "session_changed: respawned capture child pid=%lu gen=%u session=%u%s",
            r.pid, g_capture.gen, change.to,
            g_desktop.degraded ? " degraded" : "");
        std::thread(WatchCaptureChild, r.child, r.pid, g_desktop.restart_epoch)
            .detach();
      } else {
        XNC_LOG_ERROR("session_changed: immediate respawn failed code=%s, arming retry",
                      r.err);
        g_desktop.crash_index = 0;
        if (!g_desktop.restart_pending) {
          g_desktop.restart_pending = true;
          spawn_epoch = g_desktop.restart_epoch;
          retry_cfg = g_capture.cfg;
          arm_retry = true;
        }
      }
    }
  }
  if (arm_retry) {
    std::thread(DesktopRestartLoop, spawn_epoch, change.to,
                std::move(retry_cfg))
        .detach();
  }
}

void SetCaptureSpawnForTest(CaptureSpawnFn fn) { g_capture_spawn_fn = fn; }
void SetTerminateForTest(BOOL(WINAPI* fn)(HANDLE, UINT)) {
  g_terminate_process = fn;
}

uint32_t WorkerBackoffMs(uint32_t crash_index) {
  if (crash_index == 0) crash_index = 1;
  uint64_t ms = 1000;
  for (uint32_t i = 1; i < crash_index; i++) {
    ms <<= 1;
    if (ms >= 60000) return 60000;
  }
  return static_cast<uint32_t>(ms < 60000 ? ms : 60000);
}

bool CrashLoopReached(const std::vector<uint64_t>& exit_ms, uint64_t now_ms) {
  size_t in_window = 0;
  for (uint64_t t : exit_ms)
    if (t <= now_ms && now_ms - t < kCrashLoopWindowMs) in_window++;
  return in_window >= kCrashLoopExits;
}

Frame EncodeStartCaptureOk(const Frame& req, DWORD pid, uint32_t gen) {
  std::vector<uint8_t> p;
  p.reserve(8);
  auto put32 = [&p](uint32_t v) {
    for (int i = 0; i < 4; i++) p.push_back(static_cast<uint8_t>(v >> (8 * i)));
  };
  put32(pid);
  put32(gen);
  return Frame{kFlagResponse, kMsgStartCapture, req.request_id, std::move(p)};
}

}  // namespace xnc
