import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { api, APIError } from "../api";
import { useAuth } from "../useAuth";
import StatusBadge from "../components/StatusBadge";
import type { ClusterDTO, NodeDTO } from "../types";
import OverviewTab from "./node-detail/OverviewTab";
import ExecTab from "./node-detail/ExecTab";
import FilesTab from "./node-detail/FilesTab";

const TerminalPanel = lazy(() => import("../components/TerminalPanel"));

type WorkspaceTab = "overview" | "terminal" | "exec" | "files";

export default function NodeDetail() {
  const { id = "" } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const { user } = useAuth();
  const isAdmin = user?.is_admin === true;
  const [node, setNode] = useState<NodeDTO | null>(null);
  const [clusters, setClusters] = useState<ClusterDTO[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [activeTab, setActiveTab] = useState<WorkspaceTab>("overview");

  const load = useCallback(
    async (signal?: AbortSignal) => {
      if (!id) return;
      try {
        const data = await api<NodeDTO>(`/api/nodes/${id}`, { signal });
        if (signal?.aborted) return;
        setNode(data);
        setError(null);
      } catch (err) {
        if (signal?.aborted) return;
        setError(err instanceof Error ? err.message : "failed to load node");
      }
    },
    [id],
  );

  useEffect(() => {
    const ac = new AbortController();
    const init = window.setTimeout(() => void load(ac.signal), 0);
    return () => {
      ac.abort();
      window.clearTimeout(init);
    };
  }, [load]);

  useEffect(() => {
    const ac = new AbortController();
    api<ClusterDTO[]>("/api/clusters", { signal: ac.signal })
      .then((list) => {
        if (!ac.signal.aborted) setClusters(list);
      })
      .catch(() => {
        if (!ac.signal.aborted) setClusters([]);
      });
    return () => ac.abort();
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

  async function deleteNode() {
    if (
      !node ||
      !window.confirm(
        `Permanently delete ${node.name}? The machine will be disconnected and removed from ${node.cluster}.`,
      )
    ) {
      return;
    }
    setBusy(true);
    setActionError(null);
    try {
      await api<void>(`/api/nodes/${id}`, { method: "DELETE" });
      navigate("/nodes");
    } catch (err) {
      if (err instanceof APIError && err.code === "FORBIDDEN") {
        setActionError("permission denied");
      } else {
        setActionError(err instanceof Error ? err.message : "delete failed");
      }
    } finally {
      setBusy(false);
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
  const canDelete = isOwner || isAdmin;
  const isViewer = clusterRole === "viewer";
  const canOperate = !isViewer;

  return (
    <div className="page-stack">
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
            {canDelete && (
              <button
                type="button"
                className="danger small"
                disabled={busy}
                onClick={() => void deleteNode()}
              >
                Delete
              </button>
            )}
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

      {activeTab === "overview" && <OverviewTab node={node} />}

      {activeTab === "terminal" && canOperate && (
        <Suspense fallback={<div className="loading">Loading terminal…</div>}>
          <TerminalPanel nodeId={node.id} initialNode={node} embedded />
        </Suspense>
      )}

      {activeTab === "exec" && (
        <ExecTab key={node.id} nodeId={node.id} platform={node.platform} isViewer={isViewer} />
      )}

      {activeTab === "files" && (
        <FilesTab key={node.id} nodeId={node.id} platform={node.platform} isViewer={isViewer} />
      )}
    </div>
  );
}
