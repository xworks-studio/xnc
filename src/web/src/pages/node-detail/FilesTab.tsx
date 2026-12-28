import { useEffect, useRef, useState, type FormEvent } from "react";
import { api } from "../../api";
import { basenameOfPath, formatBytes, sha256Hex, toWsUrl } from "../../lib/sessionUtils";
import type { SessionStartResponse } from "../../types";

const FILE_CHUNK_SIZE = 64 * 1024;
const FILE_MAX_BYTES = 256 * 1024 * 1024;
const WS_HIGH_WATER = 4 * 1024 * 1024;
const PROGRESS_MIN_INTERVAL_MS = 100;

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

export default function FilesTab({
  nodeId,
  platform,
  isViewer,
}: {
  nodeId: string;
  platform?: string;
  isViewer: boolean;
}) {
  const [uploadFile, setUploadFile] = useState<File | null>(null);
  const [uploadPath, setUploadPath] = useState("");
  const [uploadBusy, setUploadBusy] = useState(false);
  const [uploadPct, setUploadPct] = useState<number | null>(null);
  const [uploadStatus, setUploadStatus] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  const uploadWsRef = useRef<WebSocket | null>(null);
  const uploadAcRef = useRef<AbortController | null>(null);

  const [downloadPath, setDownloadPath] = useState("");
  const [downloadBusy, setDownloadBusy] = useState(false);
  const [downloadStatus, setDownloadStatus] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const downloadWsRef = useRef<WebSocket | null>(null);
  const downloadAcRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      uploadAcRef.current?.abort();
      downloadAcRef.current?.abort();
      uploadWsRef.current?.close();
      downloadWsRef.current?.close();
      uploadWsRef.current = null;
      downloadWsRef.current = null;
    };
  }, [nodeId]);

  async function onUpload(e: FormEvent) {
    e.preventDefault();
    if (!nodeId || !uploadFile || !uploadPath.trim() || uploadBusy) return;
    if (uploadFile.size <= 0 || uploadFile.size > FILE_MAX_BYTES) {
      setUploadError("File size must be between 1 B and 256 MB");
      return;
    }

    uploadAcRef.current?.abort();
    uploadWsRef.current?.close();
    const ac = new AbortController();
    uploadAcRef.current = ac;

    setUploadBusy(true);
    setUploadPct(0);
    setUploadError(null);
    setUploadStatus("Hashing file…");

    try {
      const buf = await uploadFile.arrayBuffer();
      if (ac.signal.aborted) return;
      const sha256 = await sha256Hex(buf);
      if (ac.signal.aborted) return;
      setUploadStatus("Starting upload session…");
      const res = await api<SessionStartResponse>(`/api/nodes/${nodeId}/files/upload`, {
        method: "POST",
        body: JSON.stringify({
          path: uploadPath.trim(),
          size: buf.byteLength,
          sha256,
        }),
        signal: ac.signal,
      });
      if (ac.signal.aborted) return;

      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      uploadWsRef.current = ws;
      let done = false;

      ws.onopen = () => {
        void (async () => {
          const view = new Uint8Array(buf);
          let sent = 0;
          let lastPct = -1;
          let lastTs = 0;
          while (sent < view.byteLength) {
            if (ac.signal.aborted || ws.readyState !== WebSocket.OPEN) return;
            while (ws.bufferedAmount > WS_HIGH_WATER) {
              if (ac.signal.aborted || ws.readyState !== WebSocket.OPEN) return;
              await new Promise((r) => window.setTimeout(r, 20));
            }
            const end = Math.min(sent + FILE_CHUNK_SIZE, view.byteLength);
            ws.send(view.subarray(sent, end));
            sent = end;
            const pct = Math.round((sent / view.byteLength) * 100);
            const now = performance.now();
            if (sent === view.byteLength || pct >= lastPct + 1 || now - lastTs >= PROGRESS_MIN_INTERVAL_MS) {
              lastPct = pct;
              lastTs = now;
              setUploadPct(pct);
              setUploadStatus(
                `Uploading… ${pct}% (${formatBytes(sent)} / ${formatBytes(view.byteLength)})`,
              );
            }
          }
          if (!ac.signal.aborted && ws.readyState === WebSocket.OPEN) {
            ws.send(JSON.stringify({ type: "FILE_EOF" }));
            setUploadStatus("Verifying checksum on node…");
          }
        })();
      };

      ws.onmessage = (ev: MessageEvent) => {
        if (ac.signal.aborted || typeof ev.data !== "string") return;
        let frame: { type?: string; payload?: Record<string, unknown> };
        try {
          frame = JSON.parse(ev.data) as { type?: string; payload?: Record<string, unknown> };
        } catch {
          return;
        }
        if (frame.type === "FILE_RESULT") {
          done = true;
          const p = (frame.payload ?? {}) as unknown as FileResultPayload;
          if (p.ok === false) {
            setUploadError("Upload verification failed (checksum mismatch)");
            setUploadStatus(null);
            setUploadPct(null);
          } else {
            const shortSha = (p.sha256 ?? sha256).slice(0, 12);
            setUploadPct(100);
            setUploadStatus(
              `Uploaded ${formatBytes(p.bytes ?? buf.byteLength)} (sha256 ${shortSha}…)`,
            );
          }
          setUploadBusy(false);
          ws.close();
        } else if (frame.type === "FILE_ERROR" || frame.type === "ERROR") {
          done = true;
          const p = (frame.payload ?? {}) as unknown as FileErrorPayload;
          const msg = p.message ? `${p.code ?? "ERROR"}: ${p.message}` : (p.code ?? "upload failed");
          setUploadError(msg);
          setUploadStatus(null);
          setUploadPct(null);
          setUploadBusy(false);
          ws.close();
        }
      };

      ws.onerror = () => {
        if (!done && !ac.signal.aborted) {
          setUploadError("Upload WebSocket error");
          setUploadStatus(null);
        }
      };

      ws.onclose = () => {
        if (uploadWsRef.current === ws) uploadWsRef.current = null;
        if (ac.signal.aborted) return;
        if (!done) {
          setUploadError((prev) => prev ?? "Upload connection closed unexpectedly");
          setUploadStatus(null);
        }
        setUploadBusy(false);
      };
    } catch (err) {
      if (ac.signal.aborted) return;
      setUploadBusy(false);
      setUploadStatus(null);
      setUploadPct(null);
      setUploadError(err instanceof Error ? err.message : "upload failed");
    }
  }

  async function onDownload(e: FormEvent) {
    e.preventDefault();
    const targetPath = downloadPath.trim();
    if (!nodeId || !targetPath || downloadBusy) return;

    downloadAcRef.current?.abort();
    downloadWsRef.current?.close();
    const ac = new AbortController();
    downloadAcRef.current = ac;

    setDownloadBusy(true);
    setDownloadError(null);
    setDownloadStatus("Starting download session…");

    try {
      const res = await api<SessionStartResponse>(`/api/nodes/${nodeId}/files/download`, {
        method: "POST",
        body: JSON.stringify({ path: targetPath }),
        signal: ac.signal,
      });
      if (ac.signal.aborted) return;

      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      downloadWsRef.current = ws;

      const chunks: ArrayBuffer[] = [];
      let received = 0;
      let expectedSize = 0;
      let lastPct = -1;
      let lastTs = 0;
      let done = false;

      ws.onmessage = (ev: MessageEvent) => {
        if (ac.signal.aborted) return;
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
            setDownloadStatus(
              expectedSize > 0
                ? `Downloading… 0% (0 B / ${formatBytes(expectedSize)})`
                : "Downloading…",
            );
          } else if (frame.type === "FILE_RESULT") {
            done = true;
            const p = (frame.payload ?? {}) as unknown as FileResultPayload;
            if (p.ok === false) {
              setDownloadError("Download failed checksum verification");
              setDownloadStatus(null);
            } else {
              const blob = new Blob(chunks, { type: "application/octet-stream" });
              const url = URL.createObjectURL(blob);
              const a = document.createElement("a");
              a.href = url;
              a.download = basenameOfPath(targetPath);
              document.body.appendChild(a);
              a.click();
              a.remove();
              window.setTimeout(() => URL.revokeObjectURL(url), 1000);
              const shortSha = p.sha256 ? ` · sha256 ${p.sha256.slice(0, 12)}…` : "";
              setDownloadStatus(`Downloaded ${formatBytes(p.bytes ?? received)}${shortSha}`);
            }
            setDownloadBusy(false);
            ws.close();
          } else if (frame.type === "FILE_ERROR" || frame.type === "ERROR") {
            done = true;
            const p = (frame.payload ?? {}) as unknown as FileErrorPayload;
            const msg = p.message
              ? `${p.code ?? "ERROR"}: ${p.message}`
              : (p.code ?? "download failed");
            setDownloadError(msg);
            setDownloadStatus(null);
            setDownloadBusy(false);
            ws.close();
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
              setDownloadStatus(
                `Downloading… ${pct}% (${formatBytes(received)} / ${formatBytes(expectedSize)})`,
              );
            }
          } else if (now - lastTs >= PROGRESS_MIN_INTERVAL_MS) {
            lastTs = now;
            setDownloadStatus(`Downloading… ${formatBytes(received)}`);
          }
        }
      };

      ws.onerror = () => {
        if (!done && !ac.signal.aborted) {
          setDownloadError("Download WebSocket error");
          setDownloadStatus(null);
        }
      };

      ws.onclose = () => {
        if (downloadWsRef.current === ws) downloadWsRef.current = null;
        if (ac.signal.aborted) return;
        if (!done) {
          setDownloadError((prev) => prev ?? "Download connection closed unexpectedly");
          setDownloadStatus(null);
        }
        setDownloadBusy(false);
      };
    } catch (err) {
      if (ac.signal.aborted) return;
      setDownloadBusy(false);
      setDownloadStatus(null);
      setDownloadError(err instanceof Error ? err.message : "download failed");
    }
  }

  const pathPlaceholder = platform === "linux" ? "/tmp/example.txt" : "C:\\Temp\\example.txt";

  return (
    <section className="card">
      <div className="download-card-head" style={{ marginBottom: 14 }}>
        <h2>Quick File Transfer</h2>
        <span className="mono muted">64 KiB chunked WS · SHA-256 verified · max 256 MB</span>
      </div>

      <div className="file-transfer-grid">
        <form className="file-transfer-pane" onSubmit={(e) => void onUpload(e)}>
          <div className="pane-title">Upload to node</div>
          <label>
            Local file
            <input
              type="file"
              disabled={isViewer || uploadBusy}
              onChange={(e) => {
                setUploadFile(e.target.files?.[0] ?? null);
                setUploadError(null);
                setUploadStatus(null);
                setUploadPct(null);
              }}
            />
          </label>
          <label>
            Remote absolute path
            <input
              type="text"
              className="mono"
              value={uploadPath}
              disabled={isViewer || uploadBusy}
              onChange={(e) => setUploadPath(e.target.value)}
              placeholder={pathPlaceholder}
              autoComplete="off"
            />
          </label>
          <div className="row-actions">
            <button
              type="submit"
              disabled={isViewer || uploadBusy || !uploadFile || !uploadPath.trim()}
              title={isViewer ? "Operator role required" : undefined}
            >
              {uploadBusy ? "Uploading…" : "Upload"}
            </button>
            {uploadFile && <span className="mono muted">{formatBytes(uploadFile.size)}</span>}
          </div>
          {uploadPct !== null && (
            <div className="progress-track" aria-hidden="true">
              <div className="progress-fill" style={{ width: `${uploadPct}%` }} />
            </div>
          )}
          {uploadStatus && (
            <div className="notice" role="status">
              {uploadStatus}
            </div>
          )}
          {uploadError && (
            <div className="form-error" role="alert">
              {uploadError}
            </div>
          )}
        </form>

        <form className="file-transfer-pane" onSubmit={(e) => void onDownload(e)}>
          <div className="pane-title">Download from node</div>
          <label>
            Remote absolute path
            <input
              type="text"
              className="mono"
              value={downloadPath}
              disabled={isViewer || downloadBusy}
              onChange={(e) => setDownloadPath(e.target.value)}
              placeholder={pathPlaceholder}
              autoComplete="off"
            />
          </label>
          <div className="row-actions">
            <button
              type="submit"
              disabled={isViewer || downloadBusy || !downloadPath.trim()}
              title={isViewer ? "Operator role required" : undefined}
            >
              {downloadBusy ? "Downloading…" : "Download"}
            </button>
          </div>
          {downloadStatus && (
            <div className="notice" role="status">
              {downloadStatus}
            </div>
          )}
          {downloadError && (
            <div className="form-error" role="alert">
              {downloadError}
            </div>
          )}
        </form>
      </div>
    </section>
  );
}
