// timed_io.cpp - overlapped named-pipe IO with CancelIoEx drain discipline.
#include "timed_io.h"

#include "core_internal.h"
#include "watchdog.h"

#include <cstring>
#include <vector>

namespace xnc {

TimedIo::TimedIo(HANDLE file, Watchdog* wd) : file_(file), wd_(wd) {
  event_ = CreateEventW(nullptr, TRUE, FALSE, nullptr);
}

TimedIo::~TimedIo() {
  if (event_) CloseHandle(event_);
}

bool TimedIo::ReadFull(uint8_t* buf, size_t len) {
  return Xfer(true, buf, len);
}

bool TimedIo::WriteFull(const uint8_t* buf, size_t len) {
  return Xfer(false, const_cast<uint8_t*>(buf), len);
}

bool TimedIo::Xfer(bool read, uint8_t* buf, size_t len) {
  size_t done = 0;
  while (done < len) {
    std::memset(&ov_, 0, sizeof(ov_));
    ov_.hEvent = event_;
    ResetEvent(event_);
    BOOL ok = read ? ReadFile(file_, buf + done, static_cast<DWORD>(len - done),
                              nullptr, &ov_)
                   : WriteFile(file_, buf + done, static_cast<DWORD>(len - done),
                               nullptr, &ov_);
    if (!ok && GetLastError() != ERROR_IO_PENDING) return false;
    DWORD got = 0;
    if (!WaitAndGet(&got) || got == 0) return false;
    done += got;
  }
  return true;
}

bool TimedIo::WaitAndGet(DWORD* got) {
  for (;;) {
    DWORD w = WaitForSingleObject(event_, kWaitSliceMs);
    if (w == WAIT_OBJECT_0) {
      return GetOverlappedResult(file_, &ov_, got, FALSE) != 0;
    }
    if (w != WAIT_TIMEOUT) {
      // 超时外失败:取消挂起 IO 并同步等待内核完成,防止析构后 ov_/buf UAF。
      CancelIoEx(file_, &ov_);
      DWORD drained = 0;
      GetOverlappedResult(file_, &ov_, &drained, TRUE);
      return false;
    }
    if (wd_ != nullptr) wd_->Heartbeat();
    if (g_stop.load()) {
      CancelIoEx(file_, &ov_);
      DWORD drained = 0;
      GetOverlappedResult(file_, &ov_, &drained, TRUE);
      return false;
    }
  }
}

DecodeResult ReadFrameTimed(TimedIo& io, Frame& out) {
  uint8_t h[kHeaderSize];
  if (!io.ReadFull(h, sizeof(h))) return DecodeResult::Truncated;
  if (std::memcmp(h, kMagic, sizeof(kMagic)) != 0) return DecodeResult::BadMagic;
  if (h[4] != kProtocolVersion) return DecodeResult::BadVersion;
  uint32_t n = GetU32(h + 12);
  if (n > kMaxFrameBytes) return DecodeResult::TooLarge;
  out.flags = h[5];
  out.message_type = GetU16(h + 6);
  out.request_id = GetU32(h + 8);
  out.payload.assign(n, 0);
  if (n > 0 && !io.ReadFull(out.payload.data(), n)) return DecodeResult::Truncated;
  return DecodeResult::Ok;
}

bool WriteFrameTimed(TimedIo& io, const Frame& f) {
  std::vector<uint8_t> wire;
  if (!EncodeFrame(f, wire)) return false;
  return io.WriteFull(wire.data(), wire.size());
}

}  // namespace xnc
