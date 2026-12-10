/**
 * RTV Desktop HUD 统计纯函数模块（Phase 4 模块化拆分的起点）：
 * - 按真实经过时间做滑动差分速率（Mbps / pkt/s / fps），容忍采样间隔抖动、
 *   Worker 重建导致的计数器归零，永不产生负数 / NaN / Infinity。
 * - 将服务器广播的 controlState 规范化为顶栏与统计面板可直接展示的状态结构。
 */

/** Worker 单次 stats 采样快照（附主线程采样时间戳 ms）。 */
export interface HudCounterSnapshot {
  pkts: number;
  bytes: number;
  decoded: number;
  timestampMs: number;
}

/** 差分后的每秒速率指标。 */
export interface HudRates {
  mbps: number;
  pktRate: number;
  fps: number;
}

/** 控制权状态展示模型。 */
export interface ControlDisplayState {
  label: string;
  tone: "ok" | "warn" | "";
  detail: string;
}

export const ZERO_HUD_RATES: HudRates = { mbps: 0, pktRate: 0, fps: 0 };

/**
 * 计算相邻两次累计采样快照之间的每秒速率（码率 Mbps、收包 pkt/s、解码 fps）。
 *
 * - prev 为 null（首样本）或时间差 ≤ 0：返回全 0。
 * - 任一累计计数器回退（如重连重启 Worker）：该项增量夹紧到 0，不输出负速率。
 */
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

/** 格式化码率为定宽小数（例："12.40 Mbps"）。 */
export function formatMbps(mbps: number): string {
  const safe = Number.isFinite(mbps) && mbps > 0 ? mbps : 0;
  return `${safe.toFixed(2)} Mbps`;
}

/** 格式化每秒收包数（例："420 pkt/s"）。 */
export function formatPktRate(pktRate: number): string {
  const safe = Number.isFinite(pktRate) && pktRate > 0 ? Math.round(pktRate) : 0;
  return `${safe} pkt/s`;
}

/**
 * 将服务器 controlState 广播翻译为清晰的 UI 标签与语义色。
 */
export function describeControlState(
  control: { holder: string; name: string } | null,
  selfSessionId: string,
  inputOn: boolean,
): ControlDisplayState {
  if (control === null) {
    return {
      label: "控制：等待同步",
      tone: "",
      detail: "等待服务器广播控制权归属",
    };
  }
  if (!control.holder) {
    return {
      label: "控制：空闲",
      tone: "",
      detail: "当前无人持有控制权，点击“接管控制”可获取",
    };
  }
  if (selfSessionId && control.holder === selfSessionId) {
    if (inputOn) {
      return {
        label: "控制：本机（控制中）",
        tone: "ok",
        detail: "你正在向远程桌面注入键鼠输入",
      };
    }
    return {
      label: "控制：本机（已持控）",
      tone: "ok",
      detail: "你持有控制权，当前输入注入已暂停",
    };
  }
  const holderName = control.name || "其他用户";
  return {
    label: `控制：${holderName}`,
    tone: "warn",
    detail: `${holderName} 当前持有控制权，点击“接管控制”可抢占`,
  };
}
