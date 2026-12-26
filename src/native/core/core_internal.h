// core_internal.h - internal declarations shared across split pipe_server units.
#ifndef XNC_NATIVE_CORE_CORE_INTERNAL_H_
#define XNC_NATIVE_CORE_CORE_INTERNAL_H_

#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>

#include <atomic>
#include <cstdint>
#include <cstring>
#include <string>

#include "pipe_server.h"

namespace xnc {

class Watchdog;

constexpr DWORD kBufSize = 64 * 1024;
constexpr size_t kDesktopSecretLen = 32;
constexpr DWORD kPipeReadyWaitMs = 2000;

extern std::atomic<bool> g_stop;
extern Watchdog* g_wd;
extern BOOL (WINAPI* g_terminate_process)(HANDLE, UINT);

inline uint16_t GetU16(const uint8_t* p) {
  return static_cast<uint16_t>(static_cast<uint16_t>(p[0]) |
                               static_cast<uint16_t>(p[1]) << 8);
}

inline uint32_t GetU32(const uint8_t* p) {
  return static_cast<uint32_t>(p[0]) | static_cast<uint32_t>(p[1]) << 8 |
         static_cast<uint32_t>(p[2]) << 16 | static_cast<uint32_t>(p[3]) << 24;
}

inline Frame ErrorFrame(uint16_t type, uint32_t request_id, const char* code) {
  return Frame{kFlagResponse | kFlagError, type, request_id,
               std::vector<uint8_t>(code, code + std::strlen(code))};
}

bool WaitPipeReady(const wchar_t* name, Watchdog* wd);
std::wstring WidenUtf8(const std::string& s);

// capture_supervisor.cpp
Frame HandleSnapshot(const Frame& req, Watchdog* wd);
Frame HandleStartCapture(const Frame& req, Watchdog* wd);
Frame HandleStopCapture(const Frame& req);
void ShutdownCaptureChild();

// worker_spawn.cpp
Frame HandleCreateShell(const Frame& req, Watchdog* wd);
Frame HandleKillShell(const Frame& req);
Frame HandleStartTool(const Frame& req, Watchdog* wd);
Frame HandleStopTool(const Frame& req);
void ShutdownShellAndToolChildren();

// sas_handler.cpp
Frame HandleSas(const Frame& req, uint32_t client_pid);

}  // namespace xnc

#endif  // XNC_NATIVE_CORE_CORE_INTERNAL_H_
