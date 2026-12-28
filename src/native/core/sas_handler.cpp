// sas_handler.cpp - 0x0110 MSG_SAS gate, SEH-guarded SendSAS, and audit state.
#include "core_internal.h"

#include "../common/log.h"

#include <bcrypt.h>

#include <atomic>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <vector>

namespace xnc {
namespace {

std::atomic<bool> g_sas_allowed{false};
std::mutex g_sas_audit_mu;
SasAuditEvent g_sas_audit_last;
uint32_t g_sas_audit_count = 0;

SasSendFn g_sas_send = nullptr;
SasResolveFn g_sas_resolve = nullptr;
SasPolicyFn g_sas_policy = nullptr;

void RecordSasAudit(uint32_t pid, bool allowed, bool attempted,
                    const char* action, const char* reason, uint32_t hr) {
  XNC_LOG_INFO(
      "sas_audit action=%s caller_pid=%lu allowed=%d attempted=%d "
      "reason=\"%s\" hr=0x%08lX",
      action, pid, allowed ? 1 : 0, attempted ? 1 : 0, reason, hr);
  std::lock_guard<std::mutex> lk(g_sas_audit_mu);
  g_sas_audit_last = SasAuditEvent{};
  g_sas_audit_last.client_pid = pid;
  g_sas_audit_last.allowed = allowed;
  g_sas_audit_last.attempted = attempted;
  snprintf(g_sas_audit_last.action, sizeof(g_sas_audit_last.action), "%s",
           action);
  snprintf(g_sas_audit_last.reason, sizeof(g_sas_audit_last.reason), "%s",
           reason);
  g_sas_audit_last.hr = hr;
  g_sas_audit_count += 1;
}

DWORD RunSendSasGuarded(SasSendFn fn, BOOL as_user) {
  __try {
    fn(as_user);
    return 0;
  } __except (EXCEPTION_EXECUTE_HANDLER) {
    return GetExceptionCode();
  }
}

SasSendFn RealResolveSendSas() {
  static SasSendFn cached = []() -> SasSendFn {
    HMODULE m = LoadLibraryW(L"sas.dll");
    if (m == nullptr) {
      XNC_LOG_ERROR("sas: LoadLibrary(sas.dll) failed err=%lu", GetLastError());
      return nullptr;
    }
    SasSendFn fn = reinterpret_cast<SasSendFn>(GetProcAddress(m, "SendSAS"));
    if (fn == nullptr)
      XNC_LOG_ERROR("sas: SendSAS not exported by sas.dll err=%lu",
                    GetLastError());
    return fn;
  }();
  return cached;
}

bool RealEnsureSoftwareSasPolicy() {
  HKEY k = nullptr;
  LONG r = RegCreateKeyExW(
      HKEY_LOCAL_MACHINE,
      L"SOFTWARE\\Microsoft\\Windows\\CurrentVersion\\Policies\\System", 0,
      nullptr, 0, KEY_QUERY_VALUE | KEY_SET_VALUE, nullptr, &k, nullptr);
  if (r != ERROR_SUCCESS) {
    XNC_LOG_ERROR("sas: open Policies\\System failed err=%ld", r);
    return false;
  }
  DWORD v = 0, sz = sizeof(v), type = 0;
  r = RegQueryValueExW(k, L"SoftwareSASGeneration", nullptr, &type,
                       reinterpret_cast<LPBYTE>(&v), &sz);
  if (r == ERROR_SUCCESS && type == REG_DWORD && v != 0) {
    RegCloseKey(k);
    return true;
  }
  v = 1;
  r = RegSetValueExW(k, L"SoftwareSASGeneration", 0, REG_DWORD,
                     reinterpret_cast<const BYTE*>(&v), sizeof(v));
  RegCloseKey(k);
  if (r != ERROR_SUCCESS) {
    XNC_LOG_ERROR("sas: set SoftwareSASGeneration failed err=%ld", r);
    return false;
  }
  XNC_LOG_INFO("sas: SoftwareSASGeneration=1 (services) enabled");
  return true;
}

}  // namespace

Frame HandleSas(const Frame& req, uint32_t client_pid) {
  if (req.payload.size() != kSasReasonLen) {
    return ErrorFrame(kMsgSas, req.request_id, "BAD_PAYLOAD");
  }
  char reason[kSasReasonLen + 1];
  std::memcpy(reason, req.payload.data(), kSasReasonLen);
  reason[kSasReasonLen] = '\0';

  if (!g_sas_allowed.load()) {
    RecordSasAudit(client_pid, false, false, "sas_denied", reason, 0);
    return ErrorFrame(kMsgSas, req.request_id, "SAS_DENIED");
  }
  SasPolicyFn policy = g_sas_policy != nullptr ? g_sas_policy
                                               : &RealEnsureSoftwareSasPolicy;
  if (!policy()) {
    RecordSasAudit(client_pid, true, false, "sas_unavailable", reason, 0);
    return ErrorFrame(kMsgSas, req.request_id, "SAS_UNAVAILABLE");
  }
  SasSendFn send = g_sas_send != nullptr
                       ? g_sas_send
                       : (g_sas_resolve != nullptr ? g_sas_resolve()
                                                   : RealResolveSendSas());
  if (send == nullptr) {
    RecordSasAudit(client_pid, true, false, "sas_unavailable", reason, 0);
    return ErrorFrame(kMsgSas, req.request_id, "SAS_UNAVAILABLE");
  }
  const DWORD code = RunSendSasGuarded(send, FALSE);
  const uint32_t hr =
      code == 0 ? 0
                : static_cast<uint32_t>(HRESULT_FROM_NT(
                      static_cast<NTSTATUS>(code)));
  RecordSasAudit(client_pid, true, true, "sas_sent", reason, hr);
  std::vector<uint8_t> p(4, 0);
  for (int i = 0; i < 4; i++)
    p[i] = static_cast<uint8_t>(hr >> (8 * i));
  return Frame{kFlagResponse, kMsgSas, req.request_id, std::move(p)};
}

void SetSasAllowed(bool allow) { g_sas_allowed.store(allow); }
bool SasAllowed() { return g_sas_allowed.load(); }

bool SasAuditLast(SasAuditEvent* out) {
  std::lock_guard<std::mutex> lk(g_sas_audit_mu);
  if (out != nullptr) *out = g_sas_audit_last;
  return g_sas_audit_count > 0;
}

uint32_t SasAuditCount() {
  std::lock_guard<std::mutex> lk(g_sas_audit_mu);
  return g_sas_audit_count;
}

void SetSasSendForTest(SasSendFn fn) { g_sas_send = fn; }
void SetSasResolveForTest(SasResolveFn fn) { g_sas_resolve = fn; }
void SetSasPolicyForTest(SasPolicyFn fn) { g_sas_policy = fn; }

}  // namespace xnc
