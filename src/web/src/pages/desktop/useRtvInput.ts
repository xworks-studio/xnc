import { useCallback, useEffect, useRef, useState, type PointerEvent as ReactPointerEvent, type RefObject } from "react";
import {
  classifyKeyDown,
  ClipAssembler,
  isPasteCombo,
  isTextPathKey,
  makeSetChunks,
  truncateUtf8,
} from "../../lib/rtvInput";

export interface RemoteClipFile {
  path: string;
  name: string;
  size: number;
}

interface UseRtvInputOptions {
  canvasRef: RefObject<HTMLCanvasElement | null>;
  sendCtrlRef: RefObject<((obj: unknown) => void) | null>;
  inputAllowed: boolean;
  inputAllowedRef: RefObject<boolean>;
  /** 弹窗/菜单打开时暂停远端键盘转发，但不释放控制租约。 */
  keyboardPaused?: boolean;
  /** 远端剪贴板文件列表变化时通知外层（用于同步关闭多文件下载菜单）。 */
  onRemoteFilesCount?: (count: number) => void;
}

export function useRtvInput({
  canvasRef,
  sendCtrlRef,
  inputAllowed,
  inputAllowedRef,
  keyboardPaused = false,
  onRemoteFilesCount,
}: UseRtvInputOptions) {
  const [remoteClipLen, setRemoteClipLen] = useState(0);
  const [remoteFiles, setRemoteFiles] = useState<RemoteClipFile[]>([]);
  const [clipNotice, setClipNotice] = useState<string | null>(null);
  const [pasteOpen, setPasteOpen] = useState(false);
  const [pasteText, setPasteText] = useState("");

  const remoteClipRef = useRef("");
  const clipAssemblerRef = useRef(new ClipAssembler());
  const pasteSeqRef = useRef(0);
  const pendingPasteRef = useRef<number | null>(null);
  const pasteTimerRef = useRef<number | undefined>(undefined);
  const suppressKeyUpRef = useRef<Set<string>>(new Set());
  const pressedCodesRef = useRef<Set<string>>(new Set());
  const pressedButtonsRef = useRef<Set<number>>(new Set());
  const pendingMoveRef = useRef<{ x: number; y: number } | null>(null);
  const lastSentPosRef = useRef<{ x: number; y: number } | null>(null);
  const lastMoveSentAtRef = useRef(0);
  const moveTimerRef = useRef<number | undefined>(undefined);
  const wasKeyboardActiveRef = useRef(false);
  const wasInputAllowedRef = useRef(false);

  const mapToVideo = useCallback(
    (clientX: number, clientY: number) => {
      const canvas = canvasRef.current;
      if (!canvas || canvas.width === 0) return null;
      const r = canvas.getBoundingClientRect();
      const scale = Math.min(r.width / canvas.width, r.height / canvas.height);
      const vw = canvas.width * scale;
      const vh = canvas.height * scale;
      const ox = r.left + (r.width - vw) / 2;
      const oy = r.top + (r.height - vh) / 2;
      const x = Math.round((clientX - ox) / scale);
      const y = Math.round((clientY - oy) / scale);
      return {
        x: Math.max(0, Math.min(canvas.width - 1, x)),
        y: Math.max(0, Math.min(canvas.height - 1, y)),
      };
    },
    [canvasRef],
  );

  const flushPendingMove = useCallback(() => {
    window.clearTimeout(moveTimerRef.current);
    moveTimerRef.current = undefined;
    const p = pendingMoveRef.current;
    pendingMoveRef.current = null;
    if (!p || !inputAllowedRef.current) return;
    sendCtrlRef.current?.({ type: "input", event: "mouse", kind: "move", ...p });
    lastSentPosRef.current = p;
    lastMoveSentAtRef.current = performance.now();
  }, [inputAllowedRef, sendCtrlRef]);

  const queueMove = useCallback(
    (p: { x: number; y: number }) => {
      const prev = lastSentPosRef.current;
      if (prev && prev.x === p.x && prev.y === p.y) {
        // 已发送到边缘/同一点时跳过重复坐标，同时清理待发旧点
        pendingMoveRef.current = null;
        return;
      }
      // 拖拽中提升至 125Hz（8ms），悬停保持 62.5Hz（16ms）；前缘立即发送避免拖拽起步延迟
      const minInterval = pressedButtonsRef.current.size > 0 ? 8 : 16;
      const elapsed = performance.now() - lastMoveSentAtRef.current;
      if (elapsed >= minInterval) {
        window.clearTimeout(moveTimerRef.current);
        moveTimerRef.current = undefined;
        pendingMoveRef.current = null;
        sendCtrlRef.current?.({ type: "input", event: "mouse", kind: "move", ...p });
        lastSentPosRef.current = p;
        lastMoveSentAtRef.current = performance.now();
        return;
      }
      pendingMoveRef.current = p;
      if (moveTimerRef.current === undefined) {
        moveTimerRef.current = window.setTimeout(flushPendingMove, Math.max(1, minInterval - elapsed));
      }
    },
    [flushPendingMove, sendCtrlRef],
  );

  const releaseAllMouseButtons = useCallback(() => {
    flushPendingMove();
    const send = sendCtrlRef.current;
    const buttons = pressedButtonsRef.current;
    if (send) {
      for (const button of buttons) {
        send({ type: "input", event: "mouse", kind: "up", button });
      }
    }
    buttons.clear();
  }, [flushPendingMove, sendCtrlRef]);

  useEffect(() => {
    const buttons = pressedButtonsRef.current;
    return () => {
      window.clearTimeout(pasteTimerRef.current);
      window.clearTimeout(moveTimerRef.current);
      moveTimerRef.current = undefined;
      buttons.clear();
    };
  }, []);

  const sendPasteText = useCallback(
    (raw: string) => {
      const { text } = truncateUtf8(raw);
      if (!text) return;
      const seq = ++pasteSeqRef.current;
      pendingPasteRef.current = seq;
      for (const c of makeSetChunks(text, seq)) {
        sendCtrlRef.current?.({
          type: "input",
          event: "clipboard",
          kind: "set-text",
          ...c,
        });
      }
      window.clearTimeout(pasteTimerRef.current);
      pasteTimerRef.current = window.setTimeout(() => {
        if (pendingPasteRef.current === seq) {
          pendingPasteRef.current = null;
          setClipNotice("Paste timed out waiting for remote ack (3s)");
        }
      }, 3000);
    },
    [sendCtrlRef],
  );

  const startPaste = useCallback(() => {
    const clip = navigator.clipboard;
    if (!clip?.readText) {
      setClipNotice("Clipboard read unavailable — use toolbar Paste dialog");
      setPasteOpen(true);
      return;
    }
    clip
      .readText()
      .then((text) => sendPasteText(text))
      .catch(() => {
        setClipNotice("Clipboard read denied — use toolbar Paste dialog");
        setPasteOpen(true);
      });
  }, [sendPasteText]);

  const copyRemote = useCallback(() => {
    navigator.clipboard
      ?.writeText(remoteClipRef.current)
      .then(() => setClipNotice("Copied to local clipboard"))
      .catch(() => setClipNotice("Clipboard copy denied by browser"));
  }, []);

  const clearRemoteFiles = useCallback(() => {
    setRemoteFiles([]);
    onRemoteFilesCount?.(0);
  }, [onRemoteFilesCount]);

  const handleClipboardMsg = useCallback(
    (v: Record<string, unknown>, log: (s: string) => void) => {
      const ev = v.event;
      if (ev === "files-ready") {
        const raw = Array.isArray(v.files) ? v.files : [];
        const parsed: RemoteClipFile[] = [];
        for (const item of raw) {
          if (!item || typeof item !== "object") continue;
          const obj = item as Record<string, unknown>;
          if (
            typeof obj.path === "string" &&
            typeof obj.name === "string" &&
            typeof obj.size === "number" &&
            Number.isFinite(obj.size) &&
            obj.size >= 0
          ) {
            parsed.push({ path: obj.path, name: obj.name, size: obj.size });
          }
        }
        if (parsed.length > 0) {
          setRemoteFiles(parsed);
          onRemoteFilesCount?.(parsed.length);
          log(`Remote clipboard: ${parsed.length} file(s) ready to download`);
        }
      } else if (ev === "files-cleared") {
        setRemoteFiles([]);
        onRemoteFilesCount?.(0);
      } else if (ev === "text-chunk") {
        const done = clipAssemblerRef.current.push({
          seq: Number(v.seq),
          index: Number(v.index),
          total: Number(v.total),
          text: typeof v.text === "string" ? v.text : "",
        });
        if (done) {
          setRemoteFiles([]);
          onRemoteFilesCount?.(0);
          remoteClipRef.current = done.text;
          setRemoteClipLen(done.text.length);
          setClipNotice(`Remote clipboard updated (${done.text.length} chars)`);
          navigator.clipboard?.writeText(done.text).catch(() => {});
          log(`Remote clipboard synced: ${done.text.length} chars`);
        }
      } else if (ev === "text-end") {
        if (v.truncated === true) {
          setClipNotice("Remote clipboard updated (truncated at 256 KiB)");
        }
      } else if (ev === "set-ack") {
        const seq = Number(v.seq);
        if (pendingPasteRef.current === seq) {
          pendingPasteRef.current = null;
          window.clearTimeout(pasteTimerRef.current);
          if (v.ok === true) {
            const seq2 = [
              ["ControlLeft", "down"],
              ["KeyV", "down"],
              ["KeyV", "up"],
              ["ControlLeft", "up"],
            ] as const;
            for (const [code, kind] of seq2) {
              sendCtrlRef.current?.({ type: "input", event: "keyboard", kind, code });
            }
            log("Paste completed (remote clipboard set & Ctrl+V injected)");
          } else {
            setClipNotice("Failed to write remote clipboard; paste aborted");
            log("clipboard set-ack: host write failed");
          }
        }
      }
    },
    [onRemoteFilesCount, sendCtrlRef],
  );

  useEffect(() => {
    const canvas = canvasRef.current;
    if (!canvas || !inputAllowed) return;
    const onWheel = (e: WheelEvent) => {
      if (!inputAllowedRef.current) return;
      e.preventDefault();
      const p = mapToVideo(e.clientX, e.clientY);
      sendCtrlRef.current?.({
        type: "input",
        event: "mouse",
        kind: "wheel",
        dy: Math.sign(e.deltaY) * Math.min(3, Math.abs(e.deltaY) / 100),
        dx: Math.sign(e.deltaX),
        ...(p ?? {}),
      });
    };
    canvas.addEventListener("wheel", onWheel, { passive: false });
    return () => canvas.removeEventListener("wheel", onWheel);
  }, [canvasRef, inputAllowed, inputAllowedRef, mapToVideo, sendCtrlRef]);

  const releaseAllRemoteKeys = useCallback(() => {
    releaseAllMouseButtons();
    const send = sendCtrlRef.current;
    const pressed = pressedCodesRef.current;
    if (send) {
      for (const code of pressed) {
        send({ type: "input", event: "keyboard", kind: "up", code });
      }
      if (pressed.size > 0 || wasKeyboardActiveRef.current) {
        send({ type: "input", event: "keyboard", kind: "release-all" });
      }
    }
    pressed.clear();
  }, [releaseAllMouseButtons, sendCtrlRef]);

  // 鼠标失焦/失权独立监听（即便菜单暂停键盘转发，拖拽中切走窗口也必须释放按住的鼠标键）。
  useEffect(() => {
    if (wasInputAllowedRef.current && !inputAllowed) {
      releaseAllMouseButtons();
    }
    wasInputAllowedRef.current = inputAllowed;
  }, [inputAllowed, releaseAllMouseButtons]);

  useEffect(() => {
    if (!inputAllowed) return;
    const onBlur = () => releaseAllMouseButtons();
    const onVisibility = () => {
      if (document.hidden) releaseAllMouseButtons();
    };
    window.addEventListener("blur", onBlur);
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("blur", onBlur);
      document.removeEventListener("visibilitychange", onVisibility);
    };
  }, [inputAllowed, releaseAllMouseButtons]);

  const sendKeyCombo = useCallback(
    (codes: readonly string[]) => {
      if (!inputAllowedRef.current || !sendCtrlRef.current || codes.length === 0) return;
      for (const code of codes) {
        sendCtrlRef.current({ type: "input", event: "keyboard", kind: "down", code });
      }
      for (let i = codes.length - 1; i >= 0; i--) {
        sendCtrlRef.current({ type: "input", event: "keyboard", kind: "up", code: codes[i] });
      }
    },
    [inputAllowedRef, sendCtrlRef],
  );

  const keyboardActive = inputAllowed && !keyboardPaused && !pasteOpen;

  useEffect(() => {
    if (wasKeyboardActiveRef.current && !keyboardActive) {
      releaseAllRemoteKeys();
    }
    wasKeyboardActiveRef.current = keyboardActive;
  }, [keyboardActive, releaseAllRemoteKeys]);

  useEffect(() => {
    if (!keyboardActive) return;
    const suppress = suppressKeyUpRef.current;
    const pressed = pressedCodesRef.current;
    const editable = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      return t !== null && (t.tagName === "INPUT" || t.tagName === "TEXTAREA");
    };
    const onDown = (e: KeyboardEvent) => {
      if (editable(e)) return;
      e.preventDefault();
      if (e.isComposing || e.key === "Process") return;
      if (isPasteCombo(e)) {
        suppress.add(e.code);
        startPaste();
        return;
      }
      const c = classifyKeyDown(e);
      if (!c) return;
      if (c.kind === "text") {
        sendCtrlRef.current?.({ type: "input", event: "keyboard", kind: "text", text: c.text });
      } else if (c.code) {
        pressed.add(c.code);
        sendCtrlRef.current?.({ type: "input", event: "keyboard", kind: "down", code: c.code });
      }
    };
    const onUp = (e: KeyboardEvent) => {
      if (editable(e)) return;
      e.preventDefault();
      if (e.isComposing) return;
      if (suppress.delete(e.code)) return;
      if (isTextPathKey(e)) return;
      // Windows Chromium 对 PrintScreen 只派发 keyup：无前置 keydown 时补发完整 down+up
      if (e.code === "PrintScreen" && !pressed.has("PrintScreen")) {
        sendCtrlRef.current?.({ type: "input", event: "keyboard", kind: "down", code: "PrintScreen" });
        sendCtrlRef.current?.({ type: "input", event: "keyboard", kind: "up", code: "PrintScreen" });
        return;
      }
      pressed.delete(e.code);
      sendCtrlRef.current?.({ type: "input", event: "keyboard", kind: "up", code: e.code });
    };
    const onBlur = () => {
      suppress.clear();
      releaseAllRemoteKeys();
    };
    const onVisibility = () => {
      if (document.hidden) {
        suppress.clear();
        releaseAllRemoteKeys();
      }
    };
    window.addEventListener("keydown", onDown);
    window.addEventListener("keyup", onUp);
    window.addEventListener("blur", onBlur);
    document.addEventListener("visibilitychange", onVisibility);
    return () => {
      window.removeEventListener("keydown", onDown);
      window.removeEventListener("keyup", onUp);
      window.removeEventListener("blur", onBlur);
      document.removeEventListener("visibilitychange", onVisibility);
      suppress.clear();
    };
  }, [keyboardActive, startPaste, sendCtrlRef, releaseAllRemoteKeys]);

  const onPointerDown = useCallback(
    (e: ReactPointerEvent<HTMLCanvasElement>) => {
      if (!inputAllowedRef.current) return;
      e.preventDefault();
      try {
        e.currentTarget.setPointerCapture(e.pointerId);
      } catch {
        /* 合成事件或已失活 pointer 忽略 */
      }
      const p = mapToVideo(e.clientX, e.clientY);
      window.clearTimeout(moveTimerRef.current);
      moveTimerRef.current = undefined;
      pendingMoveRef.current = null;
      if (p) {
        lastSentPosRef.current = p;
        lastMoveSentAtRef.current = performance.now();
      }
      pressedButtonsRef.current.add(e.button);
      sendCtrlRef.current?.({
        type: "input",
        event: "mouse",
        kind: "down",
        button: e.button,
        ...(p ?? {}),
      });
    },
    [inputAllowedRef, mapToVideo, sendCtrlRef],
  );

  const onPointerMove = useCallback(
    (e: ReactPointerEvent<HTMLCanvasElement>) => {
      if (!inputAllowedRef.current) return;
      // 自愈保护：若系统吞掉了 pointerup 导致 buttons 已归零，立即松开远端残留按键
      if (pressedButtonsRef.current.size > 0 && e.buttons === 0) {
        releaseAllMouseButtons();
      }
      const p = mapToVideo(e.clientX, e.clientY);
      if (p) queueMove(p);
    },
    [inputAllowedRef, mapToVideo, queueMove, releaseAllMouseButtons],
  );

  const onPointerUp = useCallback(
    (e: ReactPointerEvent<HTMLCanvasElement>) => {
      if (!inputAllowedRef.current && !pressedButtonsRef.current.has(e.button)) return;
      const p = mapToVideo(e.clientX, e.clientY);
      window.clearTimeout(moveTimerRef.current);
      moveTimerRef.current = undefined;
      pendingMoveRef.current = null;
      if (p) {
        lastSentPosRef.current = p;
        lastMoveSentAtRef.current = performance.now();
      }
      pressedButtonsRef.current.delete(e.button);
      sendCtrlRef.current?.({
        type: "input",
        event: "mouse",
        kind: "up",
        button: e.button,
        ...(p ?? {}),
      });
      if (pressedButtonsRef.current.size === 0) {
        try {
          if (e.currentTarget.hasPointerCapture?.(e.pointerId)) {
            e.currentTarget.releasePointerCapture(e.pointerId);
          }
        } catch {
          /* ignore */
        }
      }
    },
    [inputAllowedRef, mapToVideo, sendCtrlRef],
  );

  const onPointerCancel = useCallback(() => {
    if (pressedButtonsRef.current.size > 0) {
      releaseAllMouseButtons();
    }
  }, [releaseAllMouseButtons]);

  const onLostPointerCapture = useCallback(() => {
    if (pressedButtonsRef.current.size > 0) {
      releaseAllMouseButtons();
    }
  }, [releaseAllMouseButtons]);

  return {
    remoteClipLen,
    remoteFiles,
    clearRemoteFiles,
    clipNotice,
    setClipNotice,
    pasteOpen,
    setPasteOpen,
    pasteText,
    setPasteText,
    sendPasteText,
    sendKeyCombo,
    releaseAllRemoteKeys,
    copyRemote,
    handleClipboardMsg,
    onPointerDown,
    onPointerMove,
    onPointerUp,
    onPointerCancel,
    onLostPointerCapture,
  };
}
