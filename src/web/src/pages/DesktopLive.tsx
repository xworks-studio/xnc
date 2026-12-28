import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { api } from "../api";
import type { NodeDTO } from "../types";
import { describeControlState } from "../lib/rtv/hudStats";
import { DesktopHud } from "./desktop/DesktopHud";
import { DesktopTelemetryDrawer } from "./desktop/DesktopTelemetryDrawer";
import { useRtvSession } from "./desktop/useRtvSession";
import { useRtvInput } from "./desktop/useRtvInput";
import "./desktop/desktop.css";

interface KeyboardLockNavigator {
  keyboard?: {
    lock?: (keyCodes?: string[]) => Promise<void>;
    unlock?: () => void;
  };
}

const SYSTEM_KEY_COMBOS: readonly { label: string; codes: readonly string[] }[] = [
  { label: "Win", codes: ["MetaLeft"] },
  { label: "Win + R", codes: ["MetaLeft", "KeyR"] },
  { label: "Win + D", codes: ["MetaLeft", "KeyD"] },
  { label: "Win + E", codes: ["MetaLeft", "KeyE"] },
  { label: "Win + L", codes: ["MetaLeft", "KeyL"] },
  { label: "Win + V", codes: ["MetaLeft", "KeyV"] },
  { label: "Alt + Tab", codes: ["AltLeft", "Tab"] },
  { label: "Alt + F4", codes: ["AltLeft", "F4"] },
  { label: "Ctrl + Shift + Esc", codes: ["ControlLeft", "ShiftLeft", "Escape"] },
  { label: "PrintScreen", codes: ["PrintScreen"] },
];

const LOCKED_KEY_CODES = [
  "MetaLeft",
  "MetaRight",
  "AltLeft",
  "AltRight",
  "Tab",
  "Escape",
  "F11",
  "ContextMenu",
];

export default function DesktopLive() {
  const { nodeId = "" } = useParams();
  const [nodeName, setNodeName] = useState<string | null>(null);
  const [inputOn, setInputOn] = useState(false);
  const [statsOpen, setStatsOpen] = useState(false);
  const [isFs, setIsFs] = useState(false);
  const [keysMenuOpen, setKeysMenuOpen] = useState(false);
  const [sasBusy, setSasBusy] = useState(false);
  const [sasMsg, setSasMsg] = useState<string | null>(null);

  const rootRef = useRef<HTMLDivElement | null>(null);
  const canvasRef = useRef<HTMLCanvasElement | null>(null);
  const keysMenuRef = useRef<HTMLDivElement | null>(null);
  const inputOnRef = useRef(false);
  const inputAllowedRef = useRef(false);
  const sasTimerRef = useRef<number | undefined>(undefined);
  const clipHandlerRef = useRef<(v: Record<string, unknown>, log: (s: string) => void) => void>(() => {});

  useEffect(() => {
    inputOnRef.current = inputOn;
  }, [inputOn]);

  useEffect(() => {
    return () => window.clearTimeout(sasTimerRef.current);
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    api<NodeDTO>(`/api/nodes/${nodeId}`, { signal: ac.signal })
      .then((n) => {
        if (!ac.signal.aborted) setNodeName(n.name);
      })
      .catch(() => {
        /* 顶栏回落 node id 前缀 */
      });
    return () => ac.abort();
  }, [nodeId]);

  const pauseInput = useCallback(() => setInputOn(false), []);
  const onClipboardMsg = useCallback(
    (v: Record<string, unknown>, log: (s: string) => void) => clipHandlerRef.current(v, log),
    [],
  );

  const session = useRtvSession({
    nodeId,
    canvasRef,
    inputAllowedRef,
    inputOnRef,
    onPauseInput: pauseInput,
    onClipboardMsg,
  });

  const controlSelf =
    session.control !== null &&
    session.selfSessionId !== "" &&
    session.control.holder === session.selfSessionId;
  const controlOther =
    session.control !== null &&
    session.control.holder !== "" &&
    session.control.holder !== session.selfSessionId;
  const controlDisplay = useMemo(
    () => describeControlState(session.control, session.selfSessionId, inputOn, session.viewOnly),
    [session.control, session.selfSessionId, inputOn, session.viewOnly],
  );
  const inputAllowed = !session.viewOnly && inputOn && controlSelf;

  useEffect(() => {
    inputAllowedRef.current = inputAllowed;
  }, [inputAllowed]);

  const input = useRtvInput({
    canvasRef,
    sendCtrlRef: session.sendCtrlRef,
    pendingMoveRef: session.pendingMoveRef,
    inputAllowed,
    inputAllowedRef,
    keyboardPaused: keysMenuOpen,
  });

  useEffect(() => {
    clipHandlerRef.current = input.handleClipboardMsg;
  }, [input.handleClipboardMsg]);

  // 全屏且控制激活时启用 Keyboard Lock API，尽量把 Win/Alt+Tab 等系统键转发到远端。
  useEffect(() => {
    const nav = navigator as unknown as KeyboardLockNavigator;
    const kb = nav.keyboard;
    if (!kb) return;
    if (isFs && inputAllowed) {
      void kb.lock?.(LOCKED_KEY_CODES)?.catch(() => {});
    } else {
      kb.unlock?.();
    }
    return () => {
      kb.unlock?.();
    };
  }, [isFs, inputAllowed]);

  useEffect(() => {
    if (!keysMenuOpen) return;
    const onDocDown = (e: MouseEvent) => {
      if (keysMenuRef.current && !keysMenuRef.current.contains(e.target as Node)) {
        setKeysMenuOpen(false);
      }
    };
    const onEsc = (e: KeyboardEvent) => {
      if (e.key === "Escape") setKeysMenuOpen(false);
    };
    document.addEventListener("mousedown", onDocDown);
    window.addEventListener("keydown", onEsc);
    return () => {
      document.removeEventListener("mousedown", onDocDown);
      window.removeEventListener("keydown", onEsc);
    };
  }, [keysMenuOpen]);

  const toggleFullscreen = useCallback(() => {
    const el = rootRef.current;
    if (!el) return;
    if (document.fullscreenElement) void document.exitFullscreen();
    else void el.requestFullscreen().catch(() => {});
  }, []);

  useEffect(() => {
    const onFs = () => setIsFs(Boolean(document.fullscreenElement));
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA")) return;
      if (inputAllowedRef.current) return;
      if (e.key === "f" || e.key === "F") toggleFullscreen();
    };
    document.addEventListener("fullscreenchange", onFs);
    window.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("fullscreenchange", onFs);
      window.removeEventListener("keydown", onKey);
    };
  }, [toggleFullscreen]);

  const sendSas = async () => {
    if (sasBusy || session.viewOnly) return;
    setSasBusy(true);
    const flash = (m: string) => {
      setSasMsg(m);
      window.clearTimeout(sasTimerRef.current);
      sasTimerRef.current = window.setTimeout(() => setSasMsg(null), 4000);
    };
    try {
      const r = await api<{ ok: boolean; hr?: number; code?: string; err?: string }>(
        `/api/nodes/${encodeURIComponent(nodeId)}/desktop/sas`,
        { method: "POST", body: "{}" },
      );
      if (r.ok && !r.hr) flash("SAS sent (waiting for secure desktop)");
      else if (r.ok) flash(`SAS sent, hr=0x${(r.hr ?? 0).toString(16)} (may be blocked by policy)`);
      else flash(`Rejected by node: ${r.code || r.err || "unknown error"}`);
    } catch (e) {
      flash(`Failed to send: ${e instanceof Error ? e.message : String(e)}`);
    } finally {
      setSasBusy(false);
    }
  };

  const onControlClick = () => {
    if (session.viewOnly) return;
    if (controlSelf && inputOn) {
      setInputOn(false);
      session.sendCtrlRef.current?.({ type: "releaseControl" });
      return;
    }
    setInputOn(true);
    if (!controlSelf) session.sendCtrlRef.current?.({ type: "takeControl" });
  };

  const controlLabel = session.viewOnly
    ? "View-only"
    : controlSelf
      ? inputOn
        ? "Release Control"
        : "Resume Control"
      : controlOther
        ? `Take Control (${session.control?.name || "other"})`
        : "Take Control";

  return (
    <div className="dt-root" ref={rootRef}>
      <header className="dt-topbar">
        <Link className="dt-back" to={`/nodes/${nodeId}`} title="Back to node workspace">
          ←
        </Link>
        <span className="dt-title">Desktop · {nodeName ?? nodeId.slice(0, 8)}</span>
        <DesktopHud
          transport={session.transport}
          phase={session.phase}
          controlDisplay={controlDisplay}
          rttMs={session.rttMs}
          e2eMs={session.e2eMs}
          rates={session.rates}
          codecInfo={session.codecInfo}
        />
        <div className="dt-actions">
          <button
            type="button"
            className={`btn${inputAllowed ? " dt-btn-on" : ""}`}
            disabled={session.viewOnly}
            title={
              session.viewOnly
                ? "Read-only session — operator or owner role required in this cluster"
                : controlSelf
                  ? inputOn
                    ? "Stop input injection and release control"
                    : "Resume input injection"
                  : "Take control lease (3s cooldown when preempting)"
            }
            onClick={onControlClick}
          >
            {controlLabel}
          </button>
          <button
            type="button"
            className="btn"
            disabled={session.viewOnly || !inputAllowed}
            onClick={() => input.setPasteOpen(true)}
            title={
              session.viewOnly
                ? "Read-only session (viewer role)"
                : inputAllowed
                  ? "Send text to remote clipboard (recommended for IME / CJK)"
                  : "Take control first"
            }
          >
            Paste
          </button>
          <button
            type="button"
            className="btn"
            disabled={input.remoteClipLen === 0}
            onClick={input.copyRemote}
            title="Copy remote clipboard text locally"
          >
            Copy
          </button>
          <button
            type="button"
            className="btn"
            disabled={session.viewOnly || !inputAllowed || sasBusy}
            onClick={() => void sendSas()}
            title={
              session.viewOnly
                ? "Read-only session (viewer role)"
                : inputAllowed
                  ? "Send Ctrl+Alt+Del (secure attention sequence)"
                  : "Take control first"
            }
          >
            {sasBusy ? "Sending…" : "Ctrl+Alt+Del"}
          </button>
          <div className="dt-menu-wrap" ref={keysMenuRef}>
            <button
              type="button"
              className="btn"
              disabled={session.viewOnly || !inputAllowed}
              onClick={() => setKeysMenuOpen((v) => !v)}
              title={
                session.viewOnly
                  ? "Read-only session (viewer role)"
                  : inputAllowed
                    ? "Send Windows or system key combinations"
                    : "Take control first"
              }
            >
              Keys ▾
            </button>
            {keysMenuOpen && inputAllowed && (
              <div className="dt-menu" role="menu">
                {SYSTEM_KEY_COMBOS.map((item) => (
                  <button
                    key={item.label}
                    type="button"
                    role="menuitem"
                    className="dt-menu-item"
                    onClick={() => {
                      input.sendKeyCombo(item.codes);
                      setKeysMenuOpen(false);
                    }}
                  >
                    {item.label}
                  </button>
                ))}
              </div>
            )}
          </div>
          {sasMsg && <span className="dt-chip dt-chip-num">{sasMsg}</span>}
          <button
            type="button"
            className={`btn${statsOpen ? " dt-btn-violet" : ""}`}
            onClick={() => setStatsOpen((v) => !v)}
            title="Toggle telemetry drawer"
          >
            Stats
          </button>
          <button type="button" className="btn" onClick={toggleFullscreen} title="Fullscreen (F)">
            {isFs ? "Exit Fullscreen" : "Fullscreen"}
          </button>
        </div>
      </header>

      <div className="dt-body">
        <div className="dt-stage">
          <canvas
            ref={canvasRef}
            className={session.phase === "live" ? "dt-canvas dt-live" : "dt-canvas"}
            onMouseMove={input.onMouseMove}
            onMouseDown={(e) => {
              if (!inputAllowed) return;
              e.preventDefault();
              input.sendMouse("down", { button: e.button });
            }}
            onMouseUp={(e) => input.sendMouse("up", { button: e.button })}
            onContextMenu={(e) => {
              if (inputAllowed) e.preventDefault();
            }}
          />
          {session.phase === "connecting" && (
            <div className="dt-overlay">
              <div className="dt-spin" />
              <div>Establishing RTV session…</div>
            </div>
          )}
          {session.phase === "waiting" && (
            <div className="dt-overlay dim">
              <div className="dt-spin" />
              <div>Connected — waiting for host video frame…</div>
            </div>
          )}
          {session.phase === "hostOffline" && (
            <div className="dt-overlay dim">
              <div className="dt-pulse" />
              <div>Host offline — waiting for reconnect…</div>
            </div>
          )}
          {session.phase === "fatal" && (
            <div className="dt-overlay">
              <div className="dt-err">{session.fatalMsg}</div>
              <button type="button" className="btn" onClick={session.retryNow}>
                Reconnect
              </button>
            </div>
          )}
          {input.pasteOpen && (
            <div className="dt-overlay">
              <div className="dt-pastebox">
                <div>Send text to remote clipboard (recommended for IME / CJK input)</div>
                <textarea
                  value={input.pasteText}
                  onChange={(e) => input.setPasteText(e.target.value)}
                  rows={6}
                  autoFocus
                  placeholder="Paste or type text here…"
                />
                <div className="dt-pastebox-actions">
                  <button
                    type="button"
                    className="secondary small"
                    onClick={() => input.setPasteOpen(false)}
                  >
                    Cancel
                  </button>
                  <button
                    type="button"
                    className="small"
                    disabled={!inputAllowed || !input.pasteText}
                    title={inputAllowed ? undefined : "Take control first"}
                    onClick={() => {
                      input.sendPasteText(input.pasteText);
                      input.setPasteOpen(false);
                      input.setPasteText("");
                    }}
                  >
                    Send &amp; Paste
                  </button>
                </div>
              </div>
            </div>
          )}
        </div>

        <DesktopTelemetryDrawer
          open={statsOpen}
          relayHost={session.relayHost}
          relayReal={session.relayReal}
          relayRegion={session.relayRegion}
          controlDisplay={controlDisplay}
          rates={session.rates}
          hud={session.hud}
          logLines={session.logLines}
        />
      </div>

      {input.clipNotice && (
        <div className="dt-clipnote">
          <span>{input.clipNotice}</span>
          {input.remoteClipLen > 0 && (
            <button type="button" className="small" onClick={input.copyRemote}>
              Copy locally
            </button>
          )}
          <button type="button" className="ghost small" onClick={() => input.setClipNotice(null)}>
            ×
          </button>
        </div>
      )}
      {(inputOn || (session.viewOnly && session.phase === "live")) && (
        <footer className="dt-hint">
          <span>
            {session.viewOnly
              ? "Read-only viewer session · Keyboard & mouse control requires operator or owner role in this cluster"
              : inputAllowed
                ? "Keyboard & mouse control active · Local zero-latency crosshair · Ctrl+V syncs clipboard"
                : "Acquiring control lease…"}
          </span>
          {session.codecInfo && <span className="mono">{session.codecInfo}</span>}
        </footer>
      )}
    </div>
  );
}
