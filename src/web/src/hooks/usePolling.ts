import { useEffect, useRef } from "react";

/**
 * 周期轮询 hook：挂载立即触发（setTimeout 0 避免同步 setState 告警），
 * intervalMs 或 resetKey 变化时立即中止旧请求并重新调度，卸载自动中止。
 */
export function usePolling(
  fn: (signal: AbortSignal) => void | Promise<void>,
  intervalMs: number,
  resetKey?: unknown,
) {
  const fnRef = useRef(fn);
  useEffect(() => {
    fnRef.current = fn;
  }, [fn]);

  useEffect(() => {
    const ac = new AbortController();
    const run = () => {
      if (!ac.signal.aborted) void fnRef.current(ac.signal);
    };
    const init = window.setTimeout(run, 0);
    const timer = window.setInterval(run, intervalMs);
    return () => {
      ac.abort();
      window.clearTimeout(init);
      window.clearInterval(timer);
    };
  }, [intervalMs, resetKey]);
}
