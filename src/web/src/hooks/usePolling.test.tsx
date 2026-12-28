// @vitest-environment happy-dom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { usePolling } from "./usePolling";

(globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;

function Harness({
  fn,
  intervalMs,
  resetKey,
}: {
  fn: (signal: AbortSignal) => void;
  intervalMs: number;
  resetKey?: unknown;
}) {
  usePolling(fn, intervalMs, resetKey);
  return null;
}

describe("usePolling", () => {
  beforeEach(() => {
    vi.useFakeTimers();
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("triggers immediately, polls periodically, aborts on resetKey change and unmount", () => {
    const signals: AbortSignal[] = [];
    const fn = vi.fn((sig: AbortSignal) => {
      signals.push(sig);
    });

    const container = document.createElement("div");
    const root = createRoot(container);

    act(() => {
      root.render(<Harness fn={fn} intervalMs={10_000} resetKey="c1" />);
    });
    expect(fn).toHaveBeenCalledTimes(0);

    act(() => {
      vi.advanceTimersByTime(0);
    });
    expect(fn).toHaveBeenCalledTimes(1);
    expect(signals[0].aborted).toBe(false);

    act(() => {
      vi.advanceTimersByTime(10_000);
    });
    expect(fn).toHaveBeenCalledTimes(2);
    expect(signals[0].aborted).toBe(false);

    // resetKey 变更应立即 abort 旧 signal 并重新拉取。
    act(() => {
      root.render(<Harness fn={fn} intervalMs={10_000} resetKey="c2" />);
    });
    expect(signals[0].aborted).toBe(true);
    act(() => {
      vi.advanceTimersByTime(0);
    });
    expect(fn).toHaveBeenCalledTimes(3);
    expect(signals[2].aborted).toBe(false);

    // 卸载时 abort 当前 signal 并停止定时器。
    act(() => {
      root.unmount();
    });
    expect(signals[2].aborted).toBe(true);
    act(() => {
      vi.advanceTimersByTime(30_000);
    });
    expect(fn).toHaveBeenCalledTimes(3);
  });
});
