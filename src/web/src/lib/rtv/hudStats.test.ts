/** hudStats 纯函数单元测试：差分速率、边界防护、格式化与控制权状态映射。 */
import { describe, expect, it } from "vitest";
import {
  computeHudRates,
  describeControlState,
  formatMbps,
  formatPktRate,
  ZERO_HUD_RATES,
} from "./hudStats";

describe("computeHudRates", () => {
  it("returns zeros on the first snapshot (prev === null)", () => {
    const rates = computeHudRates(null, {
      pkts: 500,
      bytes: 1_000_000,
      decoded: 30,
      timestampMs: 1000,
    });
    expect(rates).toEqual(ZERO_HUD_RATES);
  });

  it("computes accurate per-second rates across exact 1s interval", () => {
    const prev = { pkts: 100, bytes: 1_000_000, decoded: 60, timestampMs: 1000 };
    const curr = { pkts: 520, bytes: 2_250_000, decoded: 120, timestampMs: 2000 };
    const rates = computeHudRates(prev, curr);
    // 1,250,000 bytes * 8 / 1e6 / 1s = 10.0 Mbps
    expect(rates.mbps).toBeCloseTo(10.0, 5);
    expect(rates.pktRate).toBe(420);
    expect(rates.fps).toBe(60);
  });

  it("normalizes rates over non-1s intervals (500ms and 2000ms)", () => {
    // 500ms 窗口：500KB → 8 Mbps，200 pkts → 400 pkt/s，15 frames → 30 fps
    const halfSec = computeHudRates(
      { pkts: 0, bytes: 0, decoded: 0, timestampMs: 1000 },
      { pkts: 200, bytes: 500_000, decoded: 15, timestampMs: 1500 },
    );
    expect(halfSec.mbps).toBeCloseTo(8.0, 5);
    expect(halfSec.pktRate).toBe(400);
    expect(halfSec.fps).toBe(30);

    // 2000ms 窗口：1MB → 4 Mbps，600 pkts → 300 pkt/s，120 frames → 60 fps
    const twoSec = computeHudRates(
      { pkts: 10, bytes: 100, decoded: 5, timestampMs: 2000 },
      { pkts: 610, bytes: 1_000_100, decoded: 125, timestampMs: 4000 },
    );
    expect(twoSec.mbps).toBeCloseTo(4.0, 5);
    expect(twoSec.pktRate).toBe(300);
    expect(twoSec.fps).toBe(60);
  });

  it("clamps counter resets to zero instead of emitting negative values", () => {
    const rates = computeHudRates(
      { pkts: 9000, bytes: 50_000_000, decoded: 1200, timestampMs: 5000 },
      { pkts: 10, bytes: 12_000, decoded: 2, timestampMs: 6000 },
    );
    expect(rates).toEqual(ZERO_HUD_RATES);
  });

  it("returns zeros when elapsed time is zero or negative", () => {
    const prev = { pkts: 10, bytes: 1000, decoded: 1, timestampMs: 3000 };
    expect(computeHudRates(prev, { ...prev, pkts: 20, timestampMs: 3000 })).toEqual(ZERO_HUD_RATES);
    expect(computeHudRates(prev, { ...prev, pkts: 20, timestampMs: 2500 })).toEqual(ZERO_HUD_RATES);
  });
});

describe("formatters", () => {
  it("formats Mbps and pkt/s cleanly and guards invalid numbers", () => {
    expect(formatMbps(12.345)).toBe("12.35 Mbps");
    expect(formatMbps(0)).toBe("0.00 Mbps");
    expect(formatMbps(-5)).toBe("0.00 Mbps");
    expect(formatMbps(Number.NaN)).toBe("0.00 Mbps");

    expect(formatPktRate(420)).toBe("420 pkt/s");
    expect(formatPktRate(0)).toBe("0 pkt/s");
    expect(formatPktRate(-1)).toBe("0 pkt/s");
    expect(formatPktRate(Number.POSITIVE_INFINITY)).toBe("0 pkt/s");
  });
});

describe("describeControlState", () => {
  it("maps null, idle, self (active/paused), and other holders clearly", () => {
    expect(describeControlState(null, "s1", false).label).toContain("等待同步");
    expect(describeControlState({ holder: "", name: "" }, "s1", false).label).toContain("空闲");

    const selfActive = describeControlState({ holder: "s1", name: "Me" }, "s1", true);
    expect(selfActive.tone).toBe("ok");
    expect(selfActive.label).toContain("控制中");

    const selfPaused = describeControlState({ holder: "s1", name: "Me" }, "s1", false);
    expect(selfPaused.tone).toBe("ok");
    expect(selfPaused.label).toContain("已持控");

    const otherNamed = describeControlState({ holder: "s2", name: "Alice" }, "s1", false);
    expect(otherNamed.tone).toBe("warn");
    expect(otherNamed.label).toBe("控制：Alice");

    const otherAnon = describeControlState({ holder: "s2", name: "" }, "s1", false);
    expect(otherAnon.tone).toBe("warn");
    expect(otherAnon.label).toBe("控制：其他用户");
  });
});
