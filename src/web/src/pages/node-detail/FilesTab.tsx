import { useEffect, useRef, useState, type FormEvent } from "react";
import { downloadFileFromNode, FILE_MAX_BYTES, uploadFileToNode } from "../../lib/fileTransfer";
import { formatBytes } from "../../lib/sessionUtils";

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
  const uploadAcRef = useRef<AbortController | null>(null);

  const [downloadPath, setDownloadPath] = useState("");
  const [downloadBusy, setDownloadBusy] = useState(false);
  const [downloadStatus, setDownloadStatus] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const downloadAcRef = useRef<AbortController | null>(null);

  useEffect(() => {
    return () => {
      uploadAcRef.current?.abort();
      downloadAcRef.current?.abort();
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
    const ac = new AbortController();
    uploadAcRef.current = ac;

    setUploadBusy(true);
    setUploadPct(0);
    setUploadError(null);
    setUploadStatus("Hashing file…");

    try {
      const result = await uploadFileToNode({
        nodeId,
        file: uploadFile,
        remotePath: uploadPath.trim(),
        signal: ac.signal,
        onProgress: (p) => {
          if (ac.signal.aborted) return;
          setUploadPct(p.pct);
          setUploadStatus(p.status);
        },
      });
      if (ac.signal.aborted) return;
      const shortSha = result.sha256.slice(0, 12);
      setUploadPct(100);
      setUploadStatus(`Uploaded ${formatBytes(result.bytes)} (sha256 ${shortSha}…)`);
    } catch (err) {
      if (ac.signal.aborted) return;
      setUploadStatus(null);
      setUploadPct(null);
      setUploadError(err instanceof Error ? err.message : "upload failed");
    } finally {
      if (uploadAcRef.current === ac) uploadAcRef.current = null;
      if (!ac.signal.aborted) setUploadBusy(false);
    }
  }

  async function onDownload(e: FormEvent) {
    e.preventDefault();
    const targetPath = downloadPath.trim();
    if (!nodeId || !targetPath || downloadBusy) return;

    downloadAcRef.current?.abort();
    const ac = new AbortController();
    downloadAcRef.current = ac;

    setDownloadBusy(true);
    setDownloadError(null);
    setDownloadStatus("Starting download session…");

    try {
      const result = await downloadFileFromNode({
        nodeId,
        remotePath: targetPath,
        signal: ac.signal,
        onProgress: (p) => {
          if (ac.signal.aborted) return;
          setDownloadStatus(p.status);
        },
      });
      if (ac.signal.aborted) return;
      const shortSha = result.sha256 ? ` · sha256 ${result.sha256.slice(0, 12)}…` : "";
      setDownloadStatus(`Downloaded ${formatBytes(result.bytes)}${shortSha}`);
    } catch (err) {
      if (ac.signal.aborted) return;
      setDownloadStatus(null);
      setDownloadError(err instanceof Error ? err.message : "download failed");
    } finally {
      if (downloadAcRef.current === ac) downloadAcRef.current = null;
      if (!ac.signal.aborted) setDownloadBusy(false);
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
