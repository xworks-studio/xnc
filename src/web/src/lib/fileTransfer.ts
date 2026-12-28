import { api } from "../api";
import { basenameOfPath, formatBytes, sha256Hex, toWsUrl } from "./sessionUtils";
import type { SessionStartResponse } from "../types";

export const FILE_CHUNK_SIZE = 64 * 1024;
export const FILE_MAX_BYTES = 256 * 1024 * 1024;
export const WS_HIGH_WATER = 4 * 1024 * 1024;
export const PROGRESS_MIN_INTERVAL_MS = 100;

// 与 src/server/internal/api/file_handlers.go 的 absPathRe 保持一致。
const ABS_PATH_RE = /^[A-Za-z]:\\.+|^\\\\.+|^\//;

interface FileBeginPayload {
  size?: number;
}
interface FileResultPayload {
  bytes?: number;
  sha256?: string;
  ok?: boolean;
}
interface FileErrorPayload {
  code?: string;
  message?: string;
}

export interface TransferProgress {
  phase: "hashing" | "connecting" | "transferring" | "verifying";
  pct: number | null;
  transferred: number;
  total: number;
  status: string;
}

/** 校验远端绝对路径（Windows 盘符 / UNC / POSIX 绝对路径）。 */
export function isAbsoluteRemotePath(p: string): boolean {
  return ABS_PATH_RE.test(p.trim());
}

/** 拼接远端目录与文件名，避免重复分隔符并处理 Windows 盘符根/UNC/POSIX。 */
export function joinRemotePath(dir: string, filename: string, platform?: string): string {
  const cleanDir = dir.trim();
  const cleanName = filename.trim().replace(/^[\\/]+/, "");
  if (!cleanDir) return cleanName;
  const isWin =
    /^[A-Za-z]:/.test(cleanDir) || cleanDir.startsWith("\\\\") || (platform !== "linux" && cleanDir.includes("\\"));
  const sep = isWin ? "\\" : "/";
  const stripped = cleanDir.replace(/[\\/]+$/, "");
  if (!stripped) return `${sep}${cleanName}`;
  return `${stripped}${sep}${cleanName}`;
}

export function uploadFileToNode(opts: {
  nodeId: string;
  file: File;
  remotePath: string;
  signal?: AbortSignal;
  onProgress?: (p: TransferProgress) => void;
}): Promise<{ bytes: number; sha256: string }> {
  const { nodeId, file, remotePath, signal, onProgress } = opts;
  const target = remotePath.trim();

  if (file.size <= 0 || file.size > FILE_MAX_BYTES) {
    return Promise.reject(new Error("File size must be between 1 B and 256 MB"));
  }
  if (!isAbsoluteRemotePath(target)) {
    return Promise.reject(new Error("Target path must be an absolute path"));
  }

  return new Promise<{ bytes: number; sha256: string }>((resolve, reject) => {
    let ws: WebSocket | null = null;
    let settled = false;

    const cleanup = () => {
      signal?.removeEventListener("abort", onAbort);
      if (ws) {
        try {
          ws.close();
        } catch {
          /* ignore */
        }
        ws = null;
      }
    };

    const fail = (err: Error) => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(err);
    };

    const succeed = (res: { bytes: number; sha256: string }) => {
      if (settled) return;
      settled = true;
      cleanup();
      resolve(res);
    };

    const onAbort = () => fail(new DOMException("Upload aborted", "AbortError"));
    if (signal?.aborted) {
      onAbort();
      return;
    }
    signal?.addEventListener("abort", onAbort, { once: true });

    void (async () => {
      try {
        onProgress?.({
          phase: "hashing",
          pct: 0,
          transferred: 0,
          total: file.size,
          status: "Hashing file…",
        });
        const buf = await file.arrayBuffer();
        if (settled) return;
        const sha256 = await sha256Hex(buf);
        if (settled) return;

        onProgress?.({
          phase: "connecting",
          pct: 0,
          transferred: 0,
          total: buf.byteLength,
          status: "Starting upload session…",
        });
        const res = await api<SessionStartResponse>(`/api/nodes/${encodeURIComponent(nodeId)}/files/upload`, {
          method: "POST",
          body: JSON.stringify({
            path: target,
            size: buf.byteLength,
            sha256,
          }),
          signal,
        });
        if (settled) return;

        const sock = new WebSocket(toWsUrl(res.websocketUrl));
        sock.binaryType = "arraybuffer";
        ws = sock;

        sock.onopen = () => {
          void (async () => {
            const view = new Uint8Array(buf);
            let sent = 0;
            let lastPct = -1;
            let lastTs = 0;
            while (sent < view.byteLength) {
              if (settled || sock.readyState !== WebSocket.OPEN) return;
              while (sock.bufferedAmount > WS_HIGH_WATER) {
                if (settled || sock.readyState !== WebSocket.OPEN) return;
                await new Promise((r) => window.setTimeout(r, 20));
              }
              const end = Math.min(sent + FILE_CHUNK_SIZE, view.byteLength);
              sock.send(view.subarray(sent, end));
              sent = end;
              const pct = Math.round((sent / view.byteLength) * 100);
              const now = performance.now();
              if (sent === view.byteLength || pct >= lastPct + 1 || now - lastTs >= PROGRESS_MIN_INTERVAL_MS) {
                lastPct = pct;
                lastTs = now;
                onProgress?.({
                  phase: "transferring",
                  pct,
                  transferred: sent,
                  total: view.byteLength,
                  status: `Uploading… ${pct}% (${formatBytes(sent)} / ${formatBytes(view.byteLength)})`,
                });
              }
            }
            if (!settled && sock.readyState === WebSocket.OPEN) {
              sock.send(JSON.stringify({ type: "FILE_EOF" }));
              onProgress?.({
                phase: "verifying",
                pct: 100,
                transferred: view.byteLength,
                total: view.byteLength,
                status: "Verifying checksum on node…",
              });
            }
          })();
        };

        sock.onmessage = (ev: MessageEvent) => {
          if (settled || typeof ev.data !== "string") return;
          let frame: { type?: string; payload?: Record<string, unknown> };
          try {
            frame = JSON.parse(ev.data) as { type?: string; payload?: Record<string, unknown> };
          } catch {
            return;
          }
          if (frame.type === "FILE_RESULT") {
            const p = (frame.payload ?? {}) as unknown as FileResultPayload;
            if (p.ok === false) {
              fail(new Error("Upload verification failed (checksum mismatch)"));
            } else {
              succeed({ bytes: p.bytes ?? buf.byteLength, sha256: p.sha256 ?? sha256 });
            }
          } else if (frame.type === "FILE_ERROR" || frame.type === "ERROR") {
            const p = (frame.payload ?? {}) as unknown as FileErrorPayload;
            const msg = p.message ? `${p.code ?? "ERROR"}: ${p.message}` : (p.code ?? "upload failed");
            fail(new Error(msg));
          }
        };

        sock.onerror = () => {
          fail(new Error("Upload WebSocket error"));
        };

        sock.onclose = () => {
          if (ws === sock) ws = null;
          fail(new Error("Upload connection closed unexpectedly"));
        };
      } catch (err) {
        if (settled) return;
        fail(err instanceof Error ? err : new Error("upload failed"));
      }
    })();
  });
}

export function downloadFileFromNode(opts: {
  nodeId: string;
  remotePath: string;
  saveAs?: string;
  signal?: AbortSignal;
  onProgress?: (p: TransferProgress) => void;
}): Promise<{ bytes: number; sha256?: string }> {
  const { nodeId, remotePath, saveAs, signal, onProgress } = opts;
  const target = remotePath.trim();

  if (!isAbsoluteRemotePath(target)) {
    return Promise.reject(new Error("Remote path must be an absolute path"));
  }

  return new Promise<{ bytes: number; sha256?: string }>((resolve, reject) => {
    let ws: WebSocket | null = null;
    let settled = false;

    const cleanup = () => {
      signal?.removeEventListener("abort", onAbort);
      if (ws) {
        try {
          ws.close();
        } catch {
          /* ignore */
        }
        ws = null;
      }
    };

    const fail = (err: Error) => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(err);
    };

    const succeed = (res: { bytes: number; sha256?: string }) => {
      if (settled) return;
      settled = true;
      cleanup();
      resolve(res);
    };

    const onAbort = () => fail(new DOMException("Download aborted", "AbortError"));
    if (signal?.aborted) {
      onAbort();
      return;
    }
    signal?.addEventListener("abort", onAbort, { once: true });

    void (async () => {
      try {
        onProgress?.({
          phase: "connecting",
          pct: null,
          transferred: 0,
          total: 0,
          status: "Starting download session…",
        });
        const res = await api<SessionStartResponse>(`/api/nodes/${encodeURIComponent(nodeId)}/files/download`, {
          method: "POST",
          body: JSON.stringify({ path: target }),
          signal,
        });
        if (settled) return;

        const sock = new WebSocket(toWsUrl(res.websocketUrl));
        sock.binaryType = "arraybuffer";
        ws = sock;

        const chunks: ArrayBuffer[] = [];
        let received = 0;
        let expectedSize = 0;
        let lastPct = -1;
        let lastTs = 0;

        sock.onmessage = (ev: MessageEvent) => {
          if (settled) return;
          if (typeof ev.data === "string") {
            let frame: { type?: string; payload?: Record<string, unknown> };
            try {
              frame = JSON.parse(ev.data) as { type?: string; payload?: Record<string, unknown> };
            } catch {
              return;
            }
            if (frame.type === "FILE_BEGIN") {
              const p = (frame.payload ?? {}) as unknown as FileBeginPayload;
              expectedSize = typeof p.size === "number" ? p.size : 0;
              onProgress?.({
                phase: "transferring",
                pct: expectedSize > 0 ? 0 : null,
                transferred: 0,
                total: expectedSize,
                status:
                  expectedSize > 0
                    ? `Downloading… 0% (0 B / ${formatBytes(expectedSize)})`
                    : "Downloading…",
              });
            } else if (frame.type === "FILE_RESULT") {
              const p = (frame.payload ?? {}) as unknown as FileResultPayload;
              if (p.ok === false) {
                fail(new Error("Download failed checksum verification"));
                return;
              }
              const blob = new Blob(chunks, { type: "application/octet-stream" });
              const url = URL.createObjectURL(blob);
              const a = document.createElement("a");
              a.href = url;
              a.download = saveAs || basenameOfPath(target);
              document.body.appendChild(a);
              a.click();
              a.remove();
              window.setTimeout(() => URL.revokeObjectURL(url), 1000);
              succeed({ bytes: p.bytes ?? received, sha256: p.sha256 });
            } else if (frame.type === "FILE_ERROR" || frame.type === "ERROR") {
              const p = (frame.payload ?? {}) as unknown as FileErrorPayload;
              const msg = p.message
                ? `${p.code ?? "ERROR"}: ${p.message}`
                : (p.code ?? "download failed");
              fail(new Error(msg));
            }
          } else {
            const ab = ev.data as ArrayBuffer;
            chunks.push(ab);
            received += ab.byteLength;
            const now = performance.now();
            if (expectedSize > 0) {
              const pct = Math.min(100, Math.round((received / expectedSize) * 100));
              if (received >= expectedSize || pct >= lastPct + 1 || now - lastTs >= PROGRESS_MIN_INTERVAL_MS) {
                lastPct = pct;
                lastTs = now;
                onProgress?.({
                  phase: "transferring",
                  pct,
                  transferred: received,
                  total: expectedSize,
                  status: `Downloading… ${pct}% (${formatBytes(received)} / ${formatBytes(expectedSize)})`,
                });
              }
            } else if (now - lastTs >= PROGRESS_MIN_INTERVAL_MS) {
              lastTs = now;
              onProgress?.({
                phase: "transferring",
                pct: null,
                transferred: received,
                total: 0,
                status: `Downloading… ${formatBytes(received)}`,
              });
            }
          }
        };

        sock.onerror = () => {
          fail(new Error("Download WebSocket error"));
        };

        sock.onclose = () => {
          if (ws === sock) ws = null;
          fail(new Error("Download connection closed unexpectedly"));
        };
      } catch (err) {
        if (settled) return;
        fail(err instanceof Error ? err : new Error("download failed"));
      }
    })();
  });
}
