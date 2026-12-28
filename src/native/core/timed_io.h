// timed_io.h - overlapped named-pipe IO with heartbeat-sliced waits.
#ifndef XNC_NATIVE_CORE_TIMED_IO_H_
#define XNC_NATIVE_CORE_TIMED_IO_H_

#ifndef WIN32_LEAN_AND_MEAN
#define WIN32_LEAN_AND_MEAN
#endif
#include <windows.h>

#include <cstddef>
#include <cstdint>

#include "../common/frame.h"

namespace xnc {

class Watchdog;

constexpr DWORD kWaitSliceMs = 5000;

class TimedIo {
 public:
  TimedIo(HANDLE file, Watchdog* wd);
  ~TimedIo();
  TimedIo(const TimedIo&) = delete;
  TimedIo& operator=(const TimedIo&) = delete;
  bool Ok() const { return event_ != nullptr; }

  bool ReadFull(uint8_t* buf, size_t len);
  bool WriteFull(const uint8_t* buf, size_t len);

 private:
  bool Xfer(bool read, uint8_t* buf, size_t len);
  bool WaitAndGet(DWORD* got);

  HANDLE file_;            // pipe instance, not owned
  HANDLE event_ = nullptr; // manual-reset
  OVERLAPPED ov_{};
  Watchdog* wd_;
};

DecodeResult ReadFrameTimed(TimedIo& io, Frame& out);
bool WriteFrameTimed(TimedIo& io, const Frame& f);

}  // namespace xnc

#endif  // XNC_NATIVE_CORE_TIMED_IO_H_
