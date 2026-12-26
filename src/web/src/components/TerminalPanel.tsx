import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { Terminal as XTerm } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import "@xterm/xterm/css/xterm.css";
import "./terminal.css";
import { api, APIError } from "../api";
import { shellOptionsForPlatform, toWsUrl } from "../lib/sessionUtils";
import type { NodeDTO, SessionStartResponse } from "../types";

interface SessionFrame {
  type: string;
  payload?: { shell?: string; code?: string; message?: string };
}

type ConnState = "connecting" | "connected" | "disconnected";

const INITIAL_COLS = 120;
const INITIAL_ROWS = 30;
const DISCONNECTED = "\r\n\x1b[90m[xnc] disconnected\x1b[0m\r\n";

export default function TerminalPanel({
  nodeId,
  initialNode,
  embedded = false,
}: {
  nodeId: string;
  initialNode?: NodeDTO | null;
  embedded?: boolean;
}) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [status, setStatus] = useState<ConnState>("connecting");
  const [shell, setShell] = useState<string | null>(null);
  const [selectedShell, setSelectedShell] = useState<string>("auto");
  const [fetchedName, setFetchedName] = useState<string | null>(null);
  const [fetchedPlatform, setFetchedPlatform] = useState<string | undefined>(undefined);
  const [startError, setStartError] = useState<string | null>(null);
  const [reconnectKey, setReconnectKey] = useState(0);

  const nodeName = initialNode?.name ?? fetchedName;
  const nodePlatform = initialNode?.platform ?? fetchedPlatform;

  // 切换 nodeId 时重置错误/状态，避免残留上一个节点的报错 UI。
  const prevNodeIdRef = useRef(nodeId);
  useEffect(() => {
    if (prevNodeIdRef.current !== nodeId) {
      prevNodeIdRef.current = nodeId;
      const t = window.setTimeout(() => {
        setStartError(null);
        setShell(null);
        setStatus("connecting");
        setSelectedShell("auto");
      }, 0);
      return () => window.clearTimeout(t);
    }
  }, [nodeId]);

  useEffect(() => {
    if (initialNode) return;
    const ac = new AbortController();
    api<NodeDTO>(`/api/nodes/${nodeId}`, { signal: ac.signal })
      .then((n) => {
        if (ac.signal.aborted) return;
        setFetchedName(n.name);
        setFetchedPlatform(n.platform);
      })
      .catch(() => {
        /* status bar falls back to the node id */
      });
    return () => ac.abort();
  }, [nodeId, initialNode]);

  useEffect(() => {
    if (!nodeId) return;
    const container = containerRef.current;
    if (!container) return;

    const ac = new AbortController();
    const encoder = new TextEncoder();
    let term: XTerm | null = null;
    let fitAddon: FitAddon | null = null;
    let ws: WebSocket | null = null;
    let disposed = false;
    let cleanupExtra: (() => void) | null = null;
    let sentCols = INITIAL_COLS;
    let sentRows = INITIAL_ROWS;

    const safeFit = () => {
      if (!fitAddon || disposed || !container.isConnected) return;
      if (container.clientWidth === 0 || container.clientHeight === 0) return;
      try {
        fitAddon.fit();
      } catch {
        /* xterm renderer may not be mounted yet */
      }
    };

    const sendResize = (cols: number, rows: number) => {
      if (!ws || ws.readyState !== WebSocket.OPEN) return;
      if (cols === sentCols && rows === sentRows) return;
      sentCols = cols;
      sentRows = rows;
      ws.send(JSON.stringify({ type: "SHELL_RESIZE", payload: { cols, rows } }));
    };

    const reqBody: { cols: number; rows: number; shell?: string } = {
      cols: INITIAL_COLS,
      rows: INITIAL_ROWS,
    };
    if (selectedShell !== "auto") {
      reqBody.shell = selectedShell;
    }

    api<SessionStartResponse>(`/api/nodes/${nodeId}/shell`, {
      method: "POST",
      body: JSON.stringify(reqBody),
      signal: ac.signal,
    })
      .then((res) => {
        if (disposed || ac.signal.aborted) return;

        term = new XTerm({
          cursorBlink: true,
          scrollback: 2500,
          fontFamily: '"JetBrains Mono", ui-monospace, "Cascadia Code", Consolas, monospace',
          fontSize: 13,
          theme: {
            background: "#0d0e10",
            foreground: "#f3f5f8",
            cursor: "#24e5d6",
            cursorAccent: "#081415",
            selectionBackground: "rgba(36, 229, 214, 0.25)",
          },
        });
        fitAddon = new FitAddon();
        term.loadAddon(fitAddon);
        term.open(container);
        safeFit();

        term.onData((data) => {
          if (ws && ws.readyState === WebSocket.OPEN) {
            ws.send(encoder.encode(data));
          }
        });
        term.onResize(({ cols, rows }) => sendResize(cols, rows));

        ws = new WebSocket(toWsUrl(res.websocketUrl));
        ws.binaryType = "arraybuffer";
        ws.onopen = () => {
          if (disposed) return;
          sendResize(term!.cols, term!.rows);
        };
        ws.onmessage = (ev: MessageEvent) => {
          if (disposed || !term) return;
          if (typeof ev.data === "string") {
            let frame: SessionFrame;
            try {
              frame = JSON.parse(ev.data) as SessionFrame;
            } catch {
              return;
            }
            if (frame.type === "SHELL_BEGIN") {
              setShell(frame.payload?.shell ?? "shell");
              setStatus("connected");
            } else if (frame.type === "ERROR") {
              term.write(`\r\n\x1b[31m[xnc] ${frame.payload?.message ?? "shell failed"}\x1b[0m\r\n`);
            }
          } else {
            term.write(new Uint8Array(ev.data as ArrayBuffer));
          }
        };
        ws.onerror = () => {
          if (disposed || !term) return;
          term.write("\r\n\x1b[31m[xnc] websocket error\x1b[0m\r\n");
          setStatus("disconnected");
        };
        ws.onclose = () => {
          if (disposed || !term) return;
          setStatus("disconnected");
          term.write(DISCONNECTED);
        };

        window.addEventListener("resize", safeFit);
        const observer =
          typeof ResizeObserver !== "undefined" ? new ResizeObserver(safeFit) : null;
        observer?.observe(container);
        cleanupExtra = () => {
          window.removeEventListener("resize", safeFit);
          observer?.disconnect();
        };
      })
      .catch((err) => {
        if (disposed || ac.signal.aborted) return;
        setStatus("disconnected");
        if (err instanceof APIError && err.code === "FORBIDDEN") {
          setStartError("Permission denied — viewers cannot open a terminal");
        } else if (err instanceof APIError && err.code === "NODE_OFFLINE") {
          setStartError("Node offline");
        } else {
          setStartError(err instanceof Error ? err.message : "Failed to start shell session");
        }
      });

    return () => {
      disposed = true;
      ac.abort();
      cleanupExtra?.();
      ws?.close();
      term?.dispose();
    };
  }, [nodeId, selectedShell, reconnectKey]);

  const shellOptions = shellOptionsForPlatform(nodePlatform);

  function triggerReconnect(nextShell?: string) {
    setStartError(null);
    setShell(null);
    setStatus("connecting");
    if (nextShell !== undefined) {
      setSelectedShell(nextShell);
    } else {
      setReconnectKey((k) => k + 1);
    }
  }

  return (
    <div className={`term-page${embedded ? " embedded" : ""}`}>
      <div className="term-statusbar">
        <span className="term-node">
          {!embedded && (
            <Link to={`/nodes/${nodeId}`} className="dim">
              ← Nodes /
            </Link>
          )}
          <span>{nodeName ?? nodeId}</span>
        </span>
        <div className="term-controls">
          <label className="term-shell-picker">
            <span className="dim">Shell</span>
            <select
              aria-label="Shell"
              value={selectedShell}
              onChange={(e) => triggerReconnect(e.target.value)}
            >
              {shellOptions.map((opt) => (
                <option key={opt} value={opt}>
                  {opt}
                </option>
              ))}
            </select>
          </label>
          <span className={`term-conn term-conn-${status}`}>
            {status === "connected" && shell ? `${status} · ${shell}` : status}
          </span>
          {!embedded && (
            <Link to={`/nodes/${nodeId}`} className="btn secondary small">
              Workspace
            </Link>
          )}
          {status === "disconnected" && !startError && (
            <button type="button" className="secondary small" onClick={() => triggerReconnect()}>
              Reconnect
            </button>
          )}
        </div>
      </div>

      {startError ? (
        <div className="term-error form-error" role="alert">
          {startError}
          <button
            type="button"
            className="secondary small"
            style={{ marginLeft: 12 }}
            onClick={() => triggerReconnect()}
          >
            Retry
          </button>
        </div>
      ) : (
        <div className="term-container" ref={containerRef} />
      )}

      <div className="term-footer">
        <span>
          UTF-8 · Binary VT WebSocket · {nodePlatform === "linux" ? "Direct PTY" : "ConPTY"}
        </span>
        <span>{status === "connected" ? "Stream active" : status}</span>
      </div>
    </div>
  );
}
