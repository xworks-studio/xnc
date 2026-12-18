import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { Link, useParams } from "react-router-dom";
import { api, APIError } from "../api";
import StatusBadge from "../components/StatusBadge";
import TerminalPanel from "../components/TerminalPanel";
import {
  basenameOfPath,
  formatBytes,
  sha256Hex,
  shellOptionsForPlatform,
  toWsUrl,
} from "../lib/sessionUtils";
import { formatRelativeTime } from "../reltime";
import type { ClusterDTO, NodeDTO, SessionStartResponse } from "../types";

const FILE_CHUNK_SIZE = 64 * 1024;
const FILE_MAX_BYTES = 256 * 1024 * 1024;
const WS_HIGH_WATER = 4 * 1024 * 1024;

type WorkspaceTab = "overview" | "terminal" | "exec" | "files";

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

/**
 * 集成节点工作台（Phase 2 架构重构）：
 * 顶部固定节点上下文头 + 4 个工作区 Tab（Overview / Terminal / Quick Exec / Files），
 * 在同一节点内无缝切换终端、命令执行与文件传输，不再因路由跳转打断上下文。
 */
export default function NodeDetail() {
  const { id } = useParams<{ id: string }>();
  const [node, setNode] = useState<NodeDTO | null>(null);
  const [clusters, setClusters] = useState<ClusterDTO[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [activeTab, setActiveTab] = useState<WorkspaceTab>("overview");
  const [rdpCopied, setRdpCopied] = useState(false);

  // Quick Exec 状态
  const [execShell, setExecShell] = useState("auto");
  const [execCommand, setExecCommand] = useState("");
  const [execRunning, setExecRunning] = useState(false);
  const [execChunks, setExecChunks] = useState<ExecOutputChunk[]>([]);
  const [execResult, setExecResult] = useState<ExecResultPayload | null>(null);
  const [execError, setExecError] = useState<string | null>(null);
  const execWsRef = useRef<WebSocket | null>(null);

  // Quick File Upload 状态
  const [uploadFile, setUploadFile] = useState<File | null>(null);
  const [uploadPath, setUploadPath] = useState("");
  const [uploadBusy, setUploadBusy] = useState(false);
  const [uploadPct, setUploadPct] = useState<number | null>(null);
  const [uploadStatus, setUploadStatus] = useState<string | null>(null);
  const [uploadError, setUploadError] = useState<string | null>(null);
  const uploadWsRef = useRef<WebSocket | null>(null);

  // Quick File Download 状态
  const [downloadPath, setDownloadPath] = useState("");
  const [downloadBusy, setDownloadBusy] = useState(false);
  const [downloadStatus, setDownloadStatus] = useState<string | null>(null);
  const [downloadError, setDownloadError] = useState<string | null>(null);
  const downloadWsRef = useRef<WebSocket | null>(null);

  const load = useCallback(async () => {
    try {
      setNode(await api<NodeDTO>(`/api/nodes/${id}`));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to load node");
    }
  }, [id]);

  useEffect(() => {
    const init = window.setTimeout(() => void load(), 0);
    return () => window.clearTimeout(init);
  }, [load]);

  useEffect(() => {
    let alive = true;
    api<ClusterDTO[]>("/api/clusters")
      .then((list) => {
        if (alive) setClusters(list);
      })
      .catch(() => {
        if (alive) setClusters([]);
      });
    return () => {
      alive = false;
    };
  }, []);

  useEffect(() => {
    return () => {
      execWsRef.current?.close();
      uploadWsRef.current?.close();
      downloadWsRef.current?.close();
    };
  }, []);

  async function toggleDisabled(enable: boolean) {
    if (
      !enable &&
      !window.confirm(`Disable ${node?.name ?? "this node"}? All sessions will be blocked.`)
    ) {
      return;
    }
    setBusy(true);
    setActionError(null);
    try {
      await api<void>(`/api/nodes/${id}/${enable ? "enable" : "disable"}`, {
        method: "POST",
      });
      await load();
    } catch (err) {
      if (err instanceof APIError && err.code === "FORBIDDEN") {
        setActionError("permission denied");
      } else {
        setActionError(err instanceof Error ? err.message : "action failed");
      }
    } finally {
      setBusy(false);
    }
  }

  function stopExec() {
    execWsRef.current?.close();
    execWsRef.current = null;
    setExecRunning(false);
  }

  async function onRunExec(e: FormEvent) {
    e.preventDefault();
    if (!id || !execCommand.trim() || execRunning) return;
    execWsRef.current?.close();
    setExecRunning(true);
    setExecChunks([]);
    setExecResult(null);
    setExecError(null);

    const body: { command: string; shell?: string } = { command: execCommand };
    if (execShell !== "auto") body.shell = execShell;

    try {
      const res = await api<SessionStartResponse>(`/api/nodes/${id}/exec`, {
        method: "POST",
        body: JSON.stringify(body),
      });
      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      execWsRef.current = ws;

      const decOut = new TextDecoder("utf-8");
      const decErr = new TextDecoder("utf-8");
      let settled = false;

      const appendChunk = (stream: "stdout" | "stderr", text: string) => {
        if (!text) return;
        setExecChunks((prev) => {
          const last = prev[prev.length - 1];
          if (last && last.stream === stream) {
            return [...prev.slice(0, -1), { stream, text: last.text + text }];
          }
          return [...prev, { stream, text }];
        });
      };

      ws.onmessage = (ev: MessageEvent) => {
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
            const p = (frame.payload ?? {}) as unknown as ExecResultPayload;
            setExecResult(p);
            setExecRunning(false);
          } else if (frame.type === "ERROR") {
            settled = true;
            setExecError(
              String(frame.payload?.message ?? frame.payload?.code ?? "exec failed"),
            );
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
        if (!settled) setExecError("WebSocket connection error");
      };

      ws.onclose = () => {
        if (execWsRef.current === ws) execWsRef.current = null;
        if (!settled) {
          appendChunk("stdout", decOut.decode());
          appendChunk("stderr", decErr.decode());
        }
        setExecRunning(false);
      };
    } catch (err) {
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

  async function onUpload(e: FormEvent) {
    e.preventDefault();
    if (!id || !uploadFile || !uploadPath.trim() || uploadBusy) return;
    if (uploadFile.size <= 0 || uploadFile.size > FILE_MAX_BYTES) {
      setUploadError("File size must be between 1 B and 256 MB");
      return;
    }

    uploadWsRef.current?.close();
    setUploadBusy(true);
    setUploadPct(0);
    setUploadError(null);
    setUploadStatus("Hashing file…");

    try {
      const buf = await uploadFile.arrayBuffer();
      const sha256 = await sha256Hex(buf);
      setUploadStatus("Starting upload session…");
      const res = await api<SessionStartResponse>(`/api/nodes/${id}/files/upload`, {
        method: "POST",
        body: JSON.stringify({
          path: uploadPath.trim(),
          size: buf.byteLength,
          sha256,
        }),
      });

      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      uploadWsRef.current = ws;
      let done = false;

      ws.onopen = () => {
        void (async () => {
          const view = new Uint8Array(buf);
          let sent = 0;
          while (sent < view.byteLength) {
            if (ws.readyState !== WebSocket.OPEN) return;
            while (ws.bufferedAmount > WS_HIGH_WATER) {
              if (ws.readyState !== WebSocket.OPEN) return;
              await new Promise((r) => window.setTimeout(r, 20));
            }
            const end = Math.min(sent + FILE_CHUNK_SIZE, view.byteLength);
            ws.send(view.subarray(sent, end));
            sent = end;
            const pct = Math.round((sent / view.byteLength) * 100);
            setUploadPct(pct);
            setUploadStatus(
              `Uploading… ${pct}% (${formatBytes(sent)} / ${formatBytes(view.byteLength)})`,
            );
          }
          if (ws.readyState === WebSocket.OPEN) {
            ws.send(JSON.stringify({ type: "FILE_EOF" }));
            setUploadStatus("Verifying checksum on node…");
          }
        })();
      };

      ws.onmessage = (ev: MessageEvent) => {
        if (typeof ev.data !== "string") return;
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
        if (!done) {
          setUploadError("Upload WebSocket error");
          setUploadStatus(null);
        }
      };

      ws.onclose = () => {
        if (uploadWsRef.current === ws) uploadWsRef.current = null;
        if (!done) {
          setUploadError((prev) => prev ?? "Upload connection closed unexpectedly");
          setUploadStatus(null);
        }
        setUploadBusy(false);
      };
    } catch (err) {
      setUploadBusy(false);
      setUploadStatus(null);
      setUploadPct(null);
      setUploadError(err instanceof Error ? err.message : "upload failed");
    }
  }

  async function onDownload(e: FormEvent) {
    e.preventDefault();
    const targetPath = downloadPath.trim();
    if (!id || !targetPath || downloadBusy) return;

    downloadWsRef.current?.close();
    setDownloadBusy(true);
    setDownloadError(null);
    setDownloadStatus("Starting download session…");

    try {
      const res = await api<SessionStartResponse>(`/api/nodes/${id}/files/download`, {
        method: "POST",
        body: JSON.stringify({ path: targetPath }),
      });

      const ws = new WebSocket(toWsUrl(res.websocketUrl));
      ws.binaryType = "arraybuffer";
      downloadWsRef.current = ws;

      const chunks: ArrayBuffer[] = [];
      let received = 0;
      let expectedSize = 0;
      let done = false;

      ws.onmessage = (ev: MessageEvent) => {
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
          if (expectedSize > 0) {
            const pct = Math.min(100, Math.round((received / expectedSize) * 100));
            setDownloadStatus(
              `Downloading… ${pct}% (${formatBytes(received)} / ${formatBytes(expectedSize)})`,
            );
          } else {
            setDownloadStatus(`Downloading… ${formatBytes(received)}`);
          }
        }
      };

      ws.onerror = () => {
        if (!done) {
          setDownloadError("Download WebSocket error");
          setDownloadStatus(null);
        }
      };

      ws.onclose = () => {
        if (downloadWsRef.current === ws) downloadWsRef.current = null;
        if (!done) {
          setDownloadError((prev) => prev ?? "Download connection closed unexpectedly");
          setDownloadStatus(null);
        }
        setDownloadBusy(false);
      };
    } catch (err) {
      setDownloadBusy(false);
      setDownloadStatus(null);
      setDownloadError(err instanceof Error ? err.message : "download failed");
    }
  }

  if (error && !node) {
    return (
      <div className="page-stack">
        <h1>Node</h1>
        <div className="form-error" role="alert">
          {error}
        </div>
      </div>
    );
  }
  if (!node) return <div className="loading">Loading…</div>;

  const clusterRole = clusters?.find((c) => c.name === node.cluster)?.role;
  const isOwner = clusterRole === "owner";
  const isViewer = clusterRole === "viewer";
  const canOperate = !isViewer;
  const shellOptions = shellOptionsForPlatform(node.platform);
  const pathPlaceholder =
    node.platform === "linux" ? "/tmp/example.txt" : "C:\\Temp\\example.txt";

  const specs: Array<[string, ReactNode]> = [
    ["Hostname", <span key="h" className="mono">{node.hostname}</span>],
    ["Cluster", node.cluster],
    ["Platform", node.platform === "linux" ? "Linux" : "Windows"],
    ["OS Version", node.os_version || "—"],
    ["Agent Version", <span key="a" className="mono">{node.agent_version}</span>],
    ["Default Shell", <span key="sh" className="mono">{node.shell_type}</span>],
    ["Last Seen", node.last_seen_at ? formatRelativeTime(node.last_seen_at) : "never"],
    ["Node ID", <span key="id" className="mono">{node.id}</span>],
  ];

  async function copyRdpCmd() {
    if (!node) return;
    try {
      await navigator.clipboard.writeText(`xnc rdp ${node.name}`);
      setRdpCopied(true);
      window.setTimeout(() => setRdpCopied(false), 1800);
    } catch {
      /* clipboard permission denied */
    }
  }

  return (
    <div className="page-stack">
      {/* Integrated Node Workspace Header + Tabs */}
      <div className="workspace-header">
        <div className="page-head">
          <div className="page-head-left">
            <Link to="/nodes" className="dim">
              ← Nodes /
            </Link>
            <h1>{node.name}</h1>
            <StatusBadge status={node.status} />
            {clusterRole && <span className="role-chip">{clusterRole}</span>}
          </div>

          <div className="btn-row">
            {canOperate && (
              <Link className="btn secondary small" to={`/terminal/${node.id}`}>
                Pop-out Terminal ↗
              </Link>
            )}
            {node.platform !== "linux" && (
              <Link
                className="btn small"
                to={`/desktop/${node.id}`}
                title={isViewer ? "Watch screen in view-only mode (viewer role)" : undefined}
              >
                {isViewer ? "Live Desktop (view-only)" : "Live Desktop ↗"}
              </Link>
            )}
            {isOwner &&
              (node.status !== "disabled" ? (
                <button
                  type="button"
                  className="danger small"
                  disabled={busy}
                  onClick={() => void toggleDisabled(false)}
                >
                  Disable
                </button>
              ) : (
                <button
                  type="button"
                  className="small"
                  disabled={busy}
                  onClick={() => void toggleDisabled(true)}
                >
                  Enable
                </button>
              ))}
          </div>
        </div>

        <div className="workspace-tabs" role="tablist">
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "overview"}
            className={`workspace-tab${activeTab === "overview" ? " active" : ""}`}
            onClick={() => setActiveTab("overview")}
          >
            Overview
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "terminal"}
            className={`workspace-tab${activeTab === "terminal" ? " active" : ""}`}
            disabled={!canOperate}
            title={!canOperate ? "Operator role required" : undefined}
            onClick={() => setActiveTab("terminal")}
          >
            Terminal
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "exec"}
            className={`workspace-tab${activeTab === "exec" ? " active" : ""}`}
            onClick={() => setActiveTab("exec")}
          >
            Quick Exec
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={activeTab === "files"}
            className={`workspace-tab${activeTab === "files" ? " active" : ""}`}
            onClick={() => setActiveTab("files")}
          >
            Quick Files
          </button>
        </div>
      </div>

      {actionError && (
        <div className="form-error" role="alert">
          {actionError}
        </div>
      )}

      {isViewer && (
        <div className="rbac-hint" role="note">
          Read-only access (<strong>viewer</strong> role in {node.cluster}) — you can watch Live
          Desktop in view-only mode; operator role or higher is required for Terminal, Quick Exec,
          or File Transfer.
        </div>
      )}

      {/* TAB 1: Overview */}
      {activeTab === "overview" && (
        <div className="split-2">
          <section className="card">
            <h2>Machine identity &amp; runtime</h2>
            <dl className="spec-grid">
              {specs.map(([label, value]) => (
                <div key={label} className="spec-cell">
                  <dt>{label}</dt>
                  <dd>{value}</dd>
                </div>
              ))}
            </dl>
          </section>

          {node.platform !== "linux" ? (
            <section className="card rdp-hint">
              <div className="download-card-head">
                <h2>Windows RDP Tunnel</h2>
                <span className="tag tag-info">mstsc · relay</span>
              </div>
              <div className="dim">
                Native Windows Remote Desktop session over an encrypted xnc tunnel. For zero-install
                browser access, launch Live Desktop above.
              </div>
              <code className="cmd">$ xnc rdp {node.name}</code>
              <div className="row-actions">
                <button type="button" className="secondary small" onClick={() => void copyRdpCmd()}>
                  {rdpCopied ? "Copied" : "Copy command"}
                </button>
              </div>
            </section>
          ) : (
            <section className="card rdp-hint">
              <div className="download-card-head">
                <h2>Linux SSH Tunnel</h2>
                <span className="tag tag-info">ssh · relay</span>
              </div>
              <div className="dim">
                Exec, interactive PTY shell, file transfer, and SSH port-22 tunnels route over
                xnc-relay. Remote desktop is Windows-only.
              </div>
              <code className="cmd">$ xnc shell {node.name}</code>
            </section>
          )}
        </div>
      )}

      {/* TAB 2: Embedded Terminal */}
      {activeTab === "terminal" && canOperate && (
        <TerminalPanel nodeId={node.id} initialNode={node} embedded />
      )}

      {/* TAB 3: Quick Exec */}
      {activeTab === "exec" && (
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
                  node.platform === "linux"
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
              {execRunning && execChunks.length === 0 && (
                <span className="muted">Running…</span>
              )}
            </pre>
          )}
        </section>
      )}

      {/* TAB 4: Quick File Transfer */}
      {activeTab === "files" && (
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
      )}
    </div>
  );
}
