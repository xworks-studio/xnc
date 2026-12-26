import { useEffect, useRef, useState, type FormEvent } from "react";
import { api, APIError } from "../../api";
import { shellOptionsForPlatform, toWsUrl } from "../../lib/sessionUtils";
import type { SessionStartResponse } from "../../types";

interface ExecOutputChunk {
  stream: "stdout" | "stderr";
  text: string;
}

interface ExecResultPayload {
  exitCode: number | null;
  timedOut?: boolean;
  durationMs?: number;
  code?: string;
  truncated?: boolean;
}

const MAX_EXEC_OUTPUT_CHARS = 512 * 1024;

export default function ExecTab({
  nodeId,
  platform,
  isViewer,
}: {
  nodeId: string;
  platform?: string;
  isViewer: boolean;
}) {
  const [execShell, setExecShell] = useState("auto");
  const [execCommand, setExecCommand] = useState("");
  const [execRunning, setExecRunning] = useState(false);
  const [execChunks, setExecChunks] = useState<ExecOutputChunk[]>([]);
  const [execResult, setExecResult] = useState<ExecResultPayload | null>(null);
  const [execError, setExecError] = useState<string | null>(null);
  const execWsRef = useRef<WebSocket | null>(null);
  const acRef = useRef<AbortController | null>(null);
  const rafRef = useRef(0);
  const pendingRef = useRef<ExecOutputChunk[]>([]);
  const totalCharsRef = useRef(0);

  useEffect(() => {
    return () => {
      acRef.current?.abort();
      execWsRef.current?.close();
      execWsRef.current = null;
      if (rafRef.current) cancelAnimationFrame(rafRef.current);
      rafRef.current = 0;
      pendingRef.current = [];
      totalCharsRef.current = 0;
    };
  }, [nodeId]);

  function stopExec() {
    acRef.current?.abort();
    execWsRef.current?.close();
    execWsRef.current = null;
    setExecRunning(false);
  }

  async function onRunExec(e: FormEvent) {
    e.preventDefault();
    if (!nodeId || !execCommand.trim() || execRunning) return;
    acRef.current?.abort();
    execWsRef.current?.close();
    if (rafRef.current) cancelAnimationFrame(rafRef.current);
    rafRef.current = 0;
    pendingRef.current = [];
    totalCharsRef.current = 0;

    const ac = new AbortController();
    acRef.current = ac;
    setExecRunning(true);
    setExecChunks([]);
    setExecResult(null);
    setExecError(null);

    const body: { command: string; shell?: string } = { command: execCommand };
    if (execShell !== "auto") body.shell = execShell;

    const flushPending = () => {
      rafRef.current = 0;
      const batch = pendingRef.current;
      if (batch.length === 0) return;
      pendingRef.current = [];
      setExecChunks((prev) => {
        const next = prev.slice();
        for (const item of batch) {
          const last = next[next.length - 1];
          if (last && last.stream === item.stream) {
            next[next.length - 1] = { stream: item.stream, text: last.text + item.text };
          } else {
            next.push(item);
          }
        }
        return next;
      });
    };

    const appendChunk = (stream: "stdout" | "stderr", text: string) => {
      if (!text || totalCharsRef.current >= MAX_EXEC_OUTPUT_CHARS) return;
      const room = MAX_EXEC_OUTPUT_CHARS - totalCharsRef.current;
      const clipped = text.length > room ? `${text.slice(0, room)}\n[output capped at 512 KiB]` : text;
      totalCharsRef.current += Math.min(text.length, room);
      pendingRef.current.push({ stream, text: clipped });
      if (!rafRef.current) {
        rafRef.current = requestAnimationFrame(flushPending);
      }
    };

    try {
      const res = await api<SessionStartResponse>(`/api/nodes/${nodeId}/exec`, {
        method: "POST",
        body: JSON.stringify(body),
        signal: ac.signal,
      });
      if (ac.signal.aborted) return;

      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      execWsRef.current = ws;

      const decOut = new TextDecoder("utf-8");
      const decErr = new TextDecoder("utf-8");
      let settled = false;

      ws.onmessage = (ev: MessageEvent) => {
        if (ac.signal.aborted) return;
        if (typeof ev.data === "string") {
          let frame: { type?: string; payload?: Record<string, unknown> };
          try {
            frame = JSON.parse(ev.data) as { type?: string; payload?: Record<string, unknown> };
          } catch {
            return;
          }
          if (frame.type === "EXEC_RESULT") {
            settled = true;
            appendChunk("stdout", decOut.decode());
            appendChunk("stderr", decErr.decode());
            flushPending();
            const p = (frame.payload ?? {}) as unknown as ExecResultPayload;
            setExecResult(p);
            setExecRunning(false);
          } else if (frame.type === "ERROR") {
            settled = true;
            setExecError(String(frame.payload?.message ?? frame.payload?.code ?? "exec failed"));
            setExecRunning(false);
          }
        } else {
          const bytes = new Uint8Array(ev.data as ArrayBuffer);
          if (bytes.byteLength < 2) return;
          const prefix = bytes[0];
          const payload = bytes.subarray(1);
          if (prefix === 0x01) {
            appendChunk("stdout", decOut.decode(payload, { stream: true }));
          } else if (prefix === 0x02) {
            appendChunk("stderr", decErr.decode(payload, { stream: true }));
          }
        }
      };

      ws.onerror = () => {
        if (!settled && !ac.signal.aborted) setExecError("WebSocket connection error");
      };

      ws.onclose = () => {
        if (execWsRef.current === ws) execWsRef.current = null;
        if (ac.signal.aborted) return;
        if (!settled) {
          appendChunk("stdout", decOut.decode());
          appendChunk("stderr", decErr.decode());
          flushPending();
        }
        setExecRunning(false);
      };
    } catch (err) {
      if (ac.signal.aborted) return;
      setExecRunning(false);
      if (err instanceof APIError && err.code === "FORBIDDEN") {
        setExecError("Permission denied — operator role required");
      } else if (err instanceof APIError && err.code === "NODE_OFFLINE") {
        setExecError("Node offline");
      } else {
        setExecError(err instanceof Error ? err.message : "exec failed");
      }
    }
  }

  const shellOptions = shellOptionsForPlatform(platform);

  return (
    <section className="card">
      <div className="download-card-head" style={{ marginBottom: 14 }}>
        <h2>Quick Exec</h2>
        {execResult && (
          <span className="row-actions">
            <span
              className={`badge ${
                execResult.exitCode === 0 && !execResult.timedOut && !execResult.code
                  ? "badge-online"
                  : "badge-disabled"
              }`}
            >
              {execResult.timedOut
                ? "timed out"
                : execResult.code
                  ? execResult.code
                  : execResult.exitCode !== null
                    ? `exit ${execResult.exitCode}`
                    : "terminated"}
            </span>
            {typeof execResult.durationMs === "number" && (
              <span className="mono muted">{execResult.durationMs}ms</span>
            )}
            {execResult.truncated && <span className="tag">truncated</span>}
          </span>
        )}
      </div>

      <form className="form-inline" onSubmit={(e) => void onRunExec(e)}>
        <label style={{ flex: "0 0 130px", minWidth: 120 }}>
          Shell
          <select
            value={execShell}
            disabled={isViewer || execRunning}
            onChange={(e) => setExecShell(e.target.value)}
          >
            {shellOptions.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
        </label>
        <label style={{ flex: "1 1 280px" }}>
          Command
          <input
            type="text"
            className="mono"
            value={execCommand}
            disabled={isViewer || execRunning}
            onChange={(e) => setExecCommand(e.target.value)}
            placeholder={
              platform === "linux"
                ? "e.g. uname -a && df -h"
                : "e.g. Get-Service XNC* | Format-Table -AutoSize"
            }
            autoComplete="off"
          />
        </label>
        {execRunning ? (
          <button type="button" className="danger" onClick={stopExec}>
            Stop
          </button>
        ) : (
          <button
            type="submit"
            disabled={isViewer || !execCommand.trim()}
            title={isViewer ? "Operator role required" : undefined}
          >
            Run
          </button>
        )}
      </form>

      {execError && (
        <div className="form-error" role="alert" style={{ marginTop: 12 }}>
          {execError}
        </div>
      )}

      {(execChunks.length > 0 || execRunning) && (
        <pre className="exec-output" aria-live="polite">
          {execChunks.map((c, idx) => (
            <span key={idx} className={c.stream === "stderr" ? "exec-stderr" : undefined}>
              {c.text}
            </span>
          ))}
          {execRunning && execChunks.length === 0 && <span className="muted">Running…</span>}
        </pre>
      )}
    </section>
  );
}
