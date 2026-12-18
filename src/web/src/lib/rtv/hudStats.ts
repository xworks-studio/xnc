/**
 * RTV Desktop HUD 统计纯函数模块：
 * - 按真实经过时间做滑动差分速率（Mbps / pkt/s / fps），永不产生负数 / NaN / Infinity。
 * - 将服务器广播的 controlState 规范化为统一英文 HUD 状态结构。
 */

export interface HudCounterSnapshot {
  pkts: number;
  bytes: number;
  decoded: number;
  timestampMs: number;
}

export interface HudRates {
  mbps: number;
  pktRate: number;
  fps: number;
}

export interface ControlDisplayState {
  label: string;
  tone: "ok" | "warn" | "";
  detail: string;
}

export const ZERO_HUD_RATES: HudRates = { mbps: 0, pktRate: 0, fps: 0 };

export function computeHudRates(
  prev: HudCounterSnapshot | null,
  curr: HudCounterSnapshot,
): HudRates {
  if (!prev) return { ...ZERO_HUD_RATES };
  const dtMs = curr.timestampMs - prev.timestampMs;
  if (!Number.isFinite(dtMs) || dtMs <= 0) return { ...ZERO_HUD_RATES };

  const dtSec = dtMs / 1000;
  const dBytes = Math.max(0, curr.bytes - prev.bytes);
  const dPkts = Math.max(0, curr.pkts - prev.pkts);
  const dDecoded = Math.max(0, curr.decoded - prev.decoded);

  return {
    mbps: (dBytes * 8) / 1e6 / dtSec,
    pktRate: Math.round(dPkts / dtSec),
    fps: Math.round(dDecoded / dtSec),
  };
}

export function formatMbps(mbps: number): string {
  const safe = Number.isFinite(mbps) && mbps > 0 ? mbps : 0;
  return `${safe.toFixed(2)} Mbps`;
}

export function formatPktRate(pktRate: number): string {
  const safe = Number.isFinite(pktRate) && pktRate > 0 ? Math.round(pktRate) : 0;
  return `${safe} pkt/s`;
}

/** 将服务器 controlState 广播翻译为统一英文 UI 标签与语义色。 */
export function describeControlState(
  control: { holder: string; name: string } | null,
  selfSessionId: string,
  inputOn: boolean,
  viewOnly = false,
): ControlDisplayState {
  if (viewOnly) {
    if (control?.holder && control.holder !== selfSessionId) {
      const holderName = control.name || "Other user";
      return {
        label: `View-only · ${holderName}`,
        tone: "warn",
        detail: `${holderName} currently holds control (your cluster role is viewer — read-only)`,
      };
    }
    return {
      label: "View-only",
      tone: "warn",
      detail: "Read-only session (cluster role is viewer — operator or owner role required to take control)",
    };
  }
  if (control === null) {
    return {
      label: "Control: Syncing",
      tone: "",
      detail: "Waiting for server control lease state",
    };
  }
  if (!control.holder) {
    return {
      label: "Control: Idle",
      tone: "",
      detail: "No active controller — click Take Control to acquire lease",
    };
  }
  if (selfSessionId && control.holder === selfSessionId) {
    if (inputOn) {
      return {
        label: "Control: You (active)",
        tone: "ok",
        detail: "Keyboard & mouse input injection is active",
      };
    }
    return {
      label: "Control: You (paused)",
      tone: "ok",
      detail: "You hold the control lease; input injection is paused",
    };
  }
  const holderName = control.name || "Other user";
  return {
    label: `Control: ${holderName}`,
    tone: "warn",
    detail: `${holderName} currently holds control — click Take Control to preempt`,
  };
}
