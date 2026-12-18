/** hudStats 纯函数单元测试：差分速率、边界防护、格式化与统一英文控制权状态映射。 */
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
    expect(rates.mbps).toBeCloseTo(10.0, 5);
    expect(rates.pktRate).toBe(420);
    expect(rates.fps).toBe(60);
  });

  it("normalizes rates over non-1s intervals (500ms and 2000ms)", () => {
    const halfSec = computeHudRates(
      { pkts: 0, bytes: 0, decoded: 0, timestampMs: 1000 },
      { pkts: 200, bytes: 500_000, decoded: 15, timestampMs: 1500 },
    );
    expect(halfSec.mbps).toBeCloseTo(8.0, 5);
    expect(halfSec.pktRate).toBe(400);
    expect(halfSec.fps).toBe(30);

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
  it("maps null, idle, self (active/paused), and other holders clearly in English", () => {
    expect(describeControlState(null, "s1", false).label).toBe("Control: Syncing");
    expect(describeControlState({ holder: "", name: "" }, "s1", false).label).toBe("Control: Idle");

    const selfActive = describeControlState({ holder: "s1", name: "Me" }, "s1", true);
    expect(selfActive.tone).toBe("ok");
    expect(selfActive.label).toBe("Control: You (active)");

    const selfPaused = describeControlState({ holder: "s1", name: "Me" }, "s1", false);
    expect(selfPaused.tone).toBe("ok");
    expect(selfPaused.label).toBe("Control: You (paused)");

    const otherNamed = describeControlState({ holder: "s2", name: "Alice" }, "s1", false);
    expect(otherNamed.tone).toBe("warn");
    expect(otherNamed.label).toBe("Control: Alice");

    const otherAnon = describeControlState({ holder: "s2", name: "" }, "s1", false);
    expect(otherAnon.tone).toBe("warn");
    expect(otherAnon.label).toBe("Control: Other user");

    const viewerIdle = describeControlState({ holder: "", name: "" }, "s1", false, true);
    expect(viewerIdle.tone).toBe("warn");
    expect(viewerIdle.label).toBe("View-only");

    const viewerWatchingOther = describeControlState({ holder: "s2", name: "Alice" }, "s1", false, true);
    expect(viewerWatchingOther.tone).toBe("warn");
    expect(viewerWatchingOther.label).toBe("View-only · Alice");
  });
});
