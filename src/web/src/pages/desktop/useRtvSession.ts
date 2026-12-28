import { useCallback, useEffect, useRef, useState, type RefObject } from "react";
import { api } from "../../api";
import type { DesktopCandidate } from "../../types";
import {
  computeHudRates,
  ZERO_HUD_RATES,
  type HudCounterSnapshot,
  type HudRates,
} from "../../lib/rtv/hudStats";
import type { WorkerStats } from "./DesktopTelemetryDrawer";

export type DesktopPhase = "connecting" | "waiting" | "live" | "hostOffline" | "fatal";

interface DesktopOpenResp {
  sessionId: string;
  token: string;
  expiresAt: string;
  wtUrl: string;
  wsUrl: string;
  viewOnly?: boolean;
  lease: { granted: boolean; leaseId: string };
  candidates?: DesktopCandidate[];
}

interface HostConfig {
  type: "config";
  width: number;
  height: number;
  fps: number;
  encoder: string;
  encoderHw: boolean;
  fecPercentage: number;
}

const MAX_QUEUE = 3;
const MAX_RETRIES = 8;
const REPOST_ROUNDS = 3;
const REPOST_THROTTLE_MS = 10_000;
const SMOOTH_WIN = 9;
// 会话切换（如登录→用户桌面）时 host 会在数百毫秒内重启，短暂保留末帧避免闪烁离线遮罩。
const HOST_OFFLINE_GRACE_MS = 800;

function minOf(nums: number[]): number {
  return nums.reduce((m, v) => Math.min(m, v), Infinity);
}

function hexTo32Bytes(hex: string): Uint8Array<ArrayBuffer> | null {
  if (!/^[0-9a-fA-F]{64}$/.test(hex)) return null;
  const out = new Uint8Array(32);
  for (let i = 0; i < 32; i++) {
    out[i] = parseInt(hex.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

interface UseRtvSessionOptions {
  nodeId: string;
  canvasRef: RefObject<HTMLCanvasElement | null>;
  inputAllowedRef: RefObject<boolean>;
  inputOnRef: RefObject<boolean>;
  onPauseInput: () => void;
  onClipboardMsg: (v: Record<string, unknown>, log: (s: string) => void) => void;
}

export function useRtvSession({
  nodeId,
  canvasRef,
  inputAllowedRef,
  inputOnRef,
  onPauseInput,
  onClipboardMsg,
}: UseRtvSessionOptions) {
  const [epoch, setEpoch] = useState(0);
  const [phase, setPhase] = useState<DesktopPhase>("connecting");
  const [fatalMsg, setFatalMsg] = useState("");
  const [transport, setTransport] = useState<"wt" | "ws" | "-">("-");
  const [relayHost, setRelayHost] = useState<string | null>(null);
  const [relayRegion, setRelayRegion] = useState("");
  const [relayReal, setRelayReal] = useState<string | null>(null);
  const [codecInfo, setCodecInfo] = useState("");
  const [control, setControl] = useState<{ holder: string; name: string } | null>(null);
  const [selfSessionId, setSelfSessionId] = useState("");
  const [viewOnly, setViewOnly] = useState(false);
  const [hud, setHud] = useState<WorkerStats | null>(null);
  const [rates, setRates] = useState<HudRates>(ZERO_HUD_RATES);
  const [rttMs, setRttMs] = useState<number | null>(null);
  const [e2eMs, setE2eMs] = useState<number | null>(null);
  const [logLines, setLogLines] = useState<string[]>([]);

  const selfSessionRef = useRef("");
  const sendCtrlRef = useRef<((obj: unknown) => void) | null>(null);
  const pendingMoveRef = useRef<{ x: number; y: number } | null>(null);
  const retryRef = useRef(0);
  const repostRef = useRef(0);
  const prevStatsRef = useRef<HudCounterSnapshot | null>(null);
  const decodedFpsRef = useRef(0);
  const rttRef = useRef(0);
  const rttWinRef = useRef<{ rtt: number; off: number | null }[]>([]);
  const clockOffsetRef = useRef<number | null>(null);
  const e2eRawRef = useRef<number | null>(null);

  const onPauseInputRef = useRef(onPauseInput);
  const onClipboardMsgRef = useRef(onClipboardMsg);
  useEffect(() => {
    onPauseInputRef.current = onPauseInput;
    onClipboardMsgRef.current = onClipboardMsg;
  }, [onPauseInput, onClipboardMsg]);

  const appendLog = useCallback((s: string) => {
    setLogLines((ls) => [`[${new Date().toTimeString().slice(0, 8)}] ${s}`, ...ls.slice(0, 11)]);
  }, []);

  const retryNow = useCallback(() => {
    retryRef.current = 0;
    repostRef.current = 0;
    setFatalMsg("");
    setPhase("connecting");
    setRelayHost(null);
    setRelayRegion("");
    setRelayReal(null);
    setEpoch((e) => e + 1);
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    let cancelled = false;
    let worker: Worker | null = null;
    let wt: WebTransport | null = null;
    let ws: WebSocket | null = null;
    let ctrlWriter: WritableStreamDefaultWriter<Uint8Array> | null = null;
    let helloTimer: number | undefined;
    let hbTimer: number | undefined;
    let fbTimer: number | undefined;
    let retryTimer: number | undefined;
    let offlineGraceTimer: number | undefined;
    let moveTimer: number | undefined;
    let raf = 0;
    let rafActive = false;
    let gotFrame = false;
    let cachedCanvas: HTMLCanvasElement | null = null;
    let cachedCtx: CanvasRenderingContext2D | null = null;

    const queue: { frame: VideoFrame; captureUnixUs: number }[] = [];
    let lastDrawn: VideoFrame | null = null;
    let workerStats: WorkerStats | null = null;
    let config: HostConfig | null = null;
    let curTransport: "wt" | "ws" = "wt";

    const stopRaf = () => {
      if (raf) {
        cancelAnimationFrame(raf);
        raf = 0;
      }
      rafActive = false;
    };

    const scheduleRaf = () => {
      if (cancelled || rafActive || document.hidden) return;
      rafActive = true;
      raf = requestAnimationFrame(renderLoop);
    };

    const cleanup = () => {
      cancelled = true;
      ac.abort();
      document.removeEventListener("visibilitychange", onVisibility);
      window.clearInterval(helloTimer);
      window.clearInterval(hbTimer);
      window.clearInterval(fbTimer);
      window.clearInterval(moveTimer);
      window.clearTimeout(retryTimer);
      window.clearTimeout(offlineGraceTimer);
      stopRaf();
      worker?.terminate();
      worker = null;
      for (const m of queue) m.frame.close();
      queue.length = 0;
      lastDrawn?.close();
      lastDrawn = null;
      try {
        wt?.close({});
      } catch {
        /* already closed */
      }
      wt = null;
      try {
        ws?.close();
      } catch {
        /* already closed */
      }
      ws = null;
      sendCtrlRef.current = null;
      cachedCanvas = null;
      cachedCtx = null;
    };

    const onVisibility = () => {
      if (document.hidden) {
        stopRaf();
      } else if (queue.length > 0 || lastDrawn) {
        scheduleRaf();
      }
    };
    document.addEventListener("visibilitychange", onVisibility);

    const bumpEpoch = () => {
      if (cancelled) return;
      window.clearTimeout(retryTimer);
      retryRef.current += 1;
      if (retryRef.current > MAX_RETRIES) {
        if (repostRef.current >= REPOST_ROUNDS) {
          setFatalMsg("Connection retries exhausted; check network and retry.");
          setPhase("fatal");
          return;
        }
        repostRef.current += 1;
        retryRef.current = 0;
        appendLog(
          `Retries exhausted, rebuilding session in ${REPOST_THROTTLE_MS / 1000}s (round ${repostRef.current}/${REPOST_ROUNDS})`,
        );
        retryTimer = window.setTimeout(() => {
          if (!cancelled) setEpoch((e) => e + 1);
        }, REPOST_THROTTLE_MS);
        return;
      }
      retryTimer = window.setTimeout(() => {
        if (!cancelled) setEpoch((e) => e + 1);
      }, 2000 * Math.min(retryRef.current, 6));
    };

    const sendCtrl = (obj: unknown) => {
      if (ws && ws.readyState === WebSocket.OPEN) {
        ws.send(JSON.stringify(obj));
        return;
      }
      if (ctrlWriter) {
        const body = new TextEncoder().encode(JSON.stringify(obj));
        const frame = new Uint8Array(4 + body.length);
        new DataView(frame.buffer).setUint32(0, body.length, true);
        frame.set(body, 4);
        void ctrlWriter.write(frame).catch(() => {
          /* handled by closed promise */
        });
      }
    };
    sendCtrlRef.current = sendCtrl;

    const handleCtrl = (v: Record<string, unknown>) => {
      if (cancelled) return;
      switch (v.type) {
        case "config":
          window.clearTimeout(offlineGraceTimer);
          config = v as unknown as HostConfig;
          setCodecInfo(
            `H.264 ${config.width}×${config.height}@${config.fps} · ${config.encoder}${config.encoderHw ? " HW" : ""} · FEC ${config.fecPercentage}%`,
          );
          worker?.postMessage({ type: "config", ...v });
          // 仅在尺寸真正变化时重置 canvas 宽高，避免同分辨率重发 config 清屏闪烁黑帧
          if (
            canvasRef.current &&
            (canvasRef.current.width !== config.width || canvasRef.current.height !== config.height)
          ) {
            canvasRef.current.width = config.width;
            canvasRef.current.height = config.height;
          }
          if (!gotFrame) {
            setPhase((p) => (p === "hostOffline" ? "waiting" : p));
          }
          break;
        case "qosAdjust":
          appendLog(`QoS: fps=${v.fps} kbps=${v.bitrateKbps} fec=${v.fecPercentage}% (${v.reason})`);
          break;
        case "controlState": {
          const holder = typeof v.holderSession === "string" ? v.holderSession : "";
          const name = typeof v.holderName === "string" ? v.holderName : "";
          setControl({ holder, name });
          if (holder && holder !== selfSessionRef.current && inputOnRef.current) {
            onPauseInputRef.current();
            appendLog(`Control taken over by ${name || "other user"}; input paused`);
          }
          break;
        }
        case "controlResult":
          if (v.ok === false) {
            const why =
              v.reason === "cooldown"
                ? "too frequent, retry shortly"
                : v.reason === "capability"
                  ? "read-only session (viewer role lacks control permission)"
                  : String(v.reason);
            if (v.reason === "capability") setViewOnly(true);
            onPauseInputRef.current();
            appendLog(`Control takeover rejected: ${why}`);
          }
          break;
        case "hostOffline":
          config = null;
          window.clearTimeout(offlineGraceTimer);
          if (gotFrame) {
            // 已有画面时延迟显示离线遮罩，平滑覆盖登录/会话切换重启窗口
            offlineGraceTimer = window.setTimeout(() => {
              if (!cancelled && !config) setPhase("hostOffline");
            }, HOST_OFFLINE_GRACE_MS);
          } else {
            setPhase("hostOffline");
          }
          break;
        case "clipboard":
          onClipboardMsgRef.current(v, appendLog);
          break;
        case "heartbeat": {
          if (typeof v.tMs !== "number") break;
          const rtt = Date.now() - v.tMs;
          if (rtt < 0 || rtt > 10_000) break;
          const off = typeof v.hostNowMs === "number" ? v.hostNowMs - (v.tMs + rtt / 2) : null;
          const win = rttWinRef.current;
          win.push({ rtt, off });
          if (win.length > SMOOTH_WIN) win.shift();
          rttRef.current = minOf(win.map((s) => s.rtt));
          setRttMs(rttRef.current);
          let best: { rtt: number; off: number | null } | null = null;
          for (const s of win) if (!best || s.rtt < best.rtt) best = s;
          if (best && best.off !== null) clockOffsetRef.current = best.off;
          break;
        }
        default:
          break;
      }
    };

    const startLoops = () => {
      const hello = {
        type: "hello",
        role: "viewer",
        transport: curTransport,
        codecs: ["h264"],
        maxBitrateKbps: 30000,
        fps: 60,
      };
      sendCtrl(hello);
      helloTimer = window.setInterval(() => {
        if (!config) sendCtrl(hello);
      }, 2000);
      hbTimer = window.setInterval(() => sendCtrl({ type: "heartbeat", tMs: Date.now() }), 1000);
      fbTimer = window.setInterval(() => {
        const s = workerStats;
        sendCtrl({
          type: "feedback",
          rttMs: Math.round(rttRef.current),
          arrivalGapP95Ms: s?.arrivalGapP95Ms || 0,
          decodeQueueDepth: s?.decodeQueue || 0,
          decodedFps: decodedFpsRef.current,
        });
        setE2eMs(e2eRawRef.current);
      }, 1000);
    };

    const startWorker = (reliable: boolean) => {
      worker?.terminate();
      worker = new Worker(new URL("../../lib/rtv/worker.js", import.meta.url), {
        type: "module",
      });
      worker.postMessage({ type: "transport", reliable });
      worker.onmessage = (ev: MessageEvent) => {
        if (cancelled) return;
        const m = ev.data;
        switch (m.type) {
          case "decoded":
            window.clearTimeout(offlineGraceTimer);
            queue.push(m);
            while (queue.length > MAX_QUEUE) {
              queue.shift()?.frame.close();
            }
            gotFrame = true;
            setPhase("live");
            scheduleRaf();
            break;
          case "frameLoss":
            sendCtrl({ type: "frameLoss", frameIndex: m.frameIndex, reason: m.reason });
            break;
          case "stats": {
            workerStats = m;
            setHud(m);
            const snap: HudCounterSnapshot = {
              pkts: m.pkts,
              bytes: m.bytes,
              decoded: m.decoded,
              timestampMs: performance.now(),
            };
            const nextRates = computeHudRates(prevStatsRef.current, snap);
            decodedFpsRef.current = nextRates.fps;
            setRates(nextRates);
            prevStatsRef.current = snap;
            break;
          }
          case "decoderError":
            appendLog(`Decoder error: ${m.error} (IDR requested)`);
            break;
          default:
            break;
        }
      };
    };

    const renderLoop = () => {
      rafActive = false;
      raf = 0;
      if (cancelled || document.hidden) return;
      const canvas = canvasRef.current;
      if (canvas && canvas !== cachedCanvas) {
        cachedCanvas = canvas;
        cachedCtx = canvas.getContext("2d", { desynchronized: true, alpha: false });
      }
      if (canvas && cachedCtx) {
        if (queue.length > 0) {
          const m = queue.shift()!;
          cachedCtx.drawImage(m.frame, 0, 0, canvas.width, canvas.height);
          if (m.captureUnixUs) {
            const off = clockOffsetRef.current;
            e2eRawRef.current =
              off === null
                ? null
                : Math.max(0, Math.round(Date.now() + off - m.captureUnixUs / 1000));
          }
          lastDrawn?.close();
          lastDrawn = m.frame;
        } else if (lastDrawn) {
          cachedCtx.drawImage(lastDrawn, 0, 0);
        }
      }
      // 仅在队列仍有待渲染帧时继续 rAF，空闲期由 decoded 消息重新唤醒。
      if (queue.length > 0) {
        scheduleRaf();
      }
    };

    const connectWS = async (url: string) => {
      startWorker(true);
      const sock = new WebSocket(url);
      sock.binaryType = "arraybuffer";
      await new Promise<void>((res, rej) => {
        sock.onopen = () => res();
        sock.onerror = () => rej(new Error("ws error"));
      });
      if (cancelled) {
        sock.close();
        return;
      }
      ws = sock;
      sock.onmessage = (ev) => {
        if (cancelled) return;
        if (typeof ev.data === "string") {
          try {
            handleCtrl(JSON.parse(ev.data));
          } catch {
            /* bad json */
          }
        } else {
          worker?.postMessage({ type: "datagram", buf: ev.data }, [ev.data]);
        }
      };
      sock.onclose = () => {
        if (ws !== sock) return;
        appendLog("WS 断开");
        bumpEpoch();
      };
    };

    const connectWT = async (url: string, certHash?: Uint8Array<ArrayBuffer>) => {
      const t = new WebTransport(
        url,
        certHash
          ? { serverCertificateHashes: [{ algorithm: "sha-256", value: certHash }] }
          : undefined,
      );
      void t.closed.then(
        () => {
          if (wt === t) {
            appendLog("WT 关闭");
            bumpEpoch();
          }
        },
        () => {
          if (wt === t) {
            appendLog("WT 异常关闭");
            bumpEpoch();
          }
        },
      );
      await t.ready;
      if (cancelled) {
        try { t.close({}); } catch { /* ignore */ }
        return;
      }
      const stream = await t.createBidirectionalStream();
      if (cancelled) {
        try { t.close({}); } catch { /* ignore */ }
        return;
      }
      wt = t;
      ctrlWriter = stream.writable.getWriter();
      startWorker(false);

      void (async () => {
        const reader = stream.readable.getReader();
        const dec = new TextDecoder();
        let carry = new Uint8Array(0);
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done || !value || cancelled) return;
            const buf = new Uint8Array(carry.length + value.length);
            buf.set(carry);
            buf.set(value, carry.length);
            let off = 0;
            for (;;) {
              if (off + 4 > buf.length) break;
              const len = new DataView(buf.buffer, off, 4).getUint32(0, true);
              if (off + 4 + len > buf.length) break;
              try {
                handleCtrl(JSON.parse(dec.decode(buf.subarray(off + 4, off + 4 + len))));
              } catch {
                /* bad json */
              }
              off += 4 + len;
            }
            carry = buf.slice(off);
          }
        } catch (err) {
          if (!cancelled && wt === t) {
            appendLog(`WT 控制流错误：${err instanceof Error ? err.message : String(err)}`);
            bumpEpoch();
          }
        }
      })();

      void (async () => {
        const reader = t.datagrams.readable.getReader();
        try {
          for (;;) {
            const { done, value } = await reader.read();
            if (done || !value || cancelled) return;
            worker?.postMessage({ type: "datagram", buf: value.buffer }, [value.buffer]);
          }
        } catch (err) {
          if (!cancelled && wt === t) {
            appendLog(`WT 媒体流错误：${err instanceof Error ? err.message : String(err)}`);
          }
        }
      })();
    };

    const run = async () => {
      prevStatsRef.current = null;
      decodedFpsRef.current = 0;
      const resp = await api<DesktopOpenResp>(
        `/api/nodes/${encodeURIComponent(nodeId)}/desktop`,
        { method: "POST", body: "{}", signal: ac.signal },
      );
      if (cancelled) return;
      const isViewOnly = Boolean(resp.viewOnly);
      setViewOnly(isViewOnly);
      if (isViewOnly) {
        onPauseInputRef.current();
        appendLog("Session opened in view-only mode (viewer role — operator+ required to control)");
      }
      selfSessionRef.current = resp.sessionId;
      setSelfSessionId(resp.sessionId);

      const wanted = new URLSearchParams(location.search).get("transport");
      const sep = (u: string) => (u.includes("?") ? "&" : "?");
      const withToken = (u: string) => `${u}${sep(u)}token=${encodeURIComponent(resp.token)}`;
      const finish = () => {
        if (cancelled) return;
        setTransport(curTransport);
        startLoops();
        setPhase("waiting");
      };

      const cands = Array.isArray(resp.candidates) ? resp.candidates : [];
      const usable = wanted === "ws" ? cands.filter((c) => c.transport === "ws") : cands;
      if (usable.length > 0) {
        let lastErr: unknown = new Error("无可用候选");
        for (const c of usable) {
          if (cancelled) return;
          const base = `${c.transport === "wt" ? "https" : "wss"}://${c.host}:${c.port}${c.path.startsWith("/") ? c.path : `/${c.path}`}`;
          const pin = c.certSha256 ? hexTo32Bytes(c.certSha256) : null;
          if (c.certSha256 && !pin) {
            appendLog(`候选 ${c.host}:${c.port} 的 certSha256 非法，跳过`);
            lastErr = new Error("bad certSha256");
            continue;
          }
          try {
            if (c.transport === "wt") {
              curTransport = "wt";
              await connectWT(withToken(base), pin ?? undefined);
            } else {
              curTransport = "ws";
              await connectWS(withToken(base));
            }
            if (cancelled) return;
            setRelayReal(base);
            if (c.relayId === "rl-0") {
              setRelayHost("Embedded relay");
              setRelayRegion("");
            } else {
              setRelayHost(c.displayHost || c.host);
              setRelayRegion(c.region ?? "");
            }
            finish();
            return;
          } catch (e) {
            if (cancelled) return;
            lastErr = e;
            appendLog(`${c.transport.toUpperCase()} 候选 ${c.host}:${c.port} 失败（${e}），尝试下一候选`);
          }
        }
        throw lastErr;
      }

      const wtUrl = withToken(resp.wtUrl);
      const wsUrl = withToken(resp.wsUrl);
      const setLegacyRelay = (u: string) => {
        try {
          const p = new URL(u);
          setRelayHost(p.host);
          setRelayReal(p.origin + p.pathname);
        } catch {
          setRelayHost("主站内嵌");
          setRelayReal(null);
        }
        setRelayRegion("");
      };
      if (wanted === "ws") {
        curTransport = "ws";
        await connectWS(wsUrl);
        if (cancelled) return;
        setLegacyRelay(wsUrl);
      } else {
        curTransport = "wt";
        try {
          await connectWT(wtUrl);
          if (cancelled) return;
          setLegacyRelay(wtUrl);
        } catch (e) {
          if (cancelled) return;
          appendLog(`WebTransport 失败（${e}），回退 WebSocket`);
          curTransport = "ws";
          await connectWS(wsUrl);
          if (cancelled) return;
          setLegacyRelay(wsUrl);
        }
      }
      finish();
    };

    run().catch((e) => {
      if (cancelled || ac.signal.aborted) return;
      const msg = e instanceof Error ? e.message : String(e);
      setFatalMsg(`会话建立失败：${msg}`);
      setPhase("fatal");
    });

    moveTimer = window.setInterval(() => {
      if (inputAllowedRef.current && pendingMoveRef.current) {
        sendCtrl({ type: "input", event: "mouse", kind: "move", ...pendingMoveRef.current });
        pendingMoveRef.current = null;
      }
    }, 16);

    return cleanup;
  }, [nodeId, epoch, canvasRef, inputAllowedRef, inputOnRef, appendLog]);

  return {
    phase,
    fatalMsg,
    transport,
    relayHost,
    relayRegion,
    relayReal,
    codecInfo,
    control,
    selfSessionId,
    viewOnly,
    hud,
    rates,
    rttMs,
    e2eMs,
    logLines,
    sendCtrlRef,
    pendingMoveRef,
    appendLog,
    retryNow,
  };
}
