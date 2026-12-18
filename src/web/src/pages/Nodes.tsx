import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { api } from "../api";
import { useAuth } from "../auth";
import Drawer from "../components/Drawer";
import KpiCard from "../components/KpiCard";
import StatusBadge from "../components/StatusBadge";
import type { ClusterDTO, NodeDTO } from "../types";

const REFRESH_MS = 10_000;

function lastSeen(iso: string | null): string {
  if (!iso) return "never";
  const ms = Date.now() - Date.parse(iso);
  if (Number.isNaN(ms)) return "never";
  if (ms < 60_000) return `${Math.max(1, Math.floor(ms / 1000))}s ago`;
  if (ms < 3_600_000) return `${Math.floor(ms / 60_000)}m ago`;
  if (ms < 86_400_000) return `${Math.floor(ms / 3_600_000)}h ago`;
  return new Date(iso).toLocaleString();
}

/**
 * Nodes 机群控制台（Obsidian 重构版）：
 * - 4 张真实数据驱动的 Kanu 微柱状 KPI 卡片（Online / Offline&Disabled / Platforms / Latest Agent）
 * - 高密度筛选工具栏与机群表（在线节点直出 Terminal / Desktop 快捷入口）
 * - 右侧滑出 Manage Drawer（替代居中 Modal，保持机群表上下文可见）
 */
export default function Nodes() {
  const { user } = useAuth();
  const isAdmin = user?.is_admin === true;
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const cluster = searchParams.get("cluster") ?? "";

  const [clusters, setClusters] = useState<ClusterDTO[]>([]);
  const [nodes, setNodes] = useState<NodeDTO[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [query, setQuery] = useState("");
  const [platformFilter, setPlatformFilter] = useState<"" | "windows" | "linux">("");
  const [statusFilter, setStatusFilter] = useState<"" | NodeDTO["status"]>("");

  // 右侧 Manage 抽屉状态
  const [target, setTarget] = useState<NodeDTO | null>(null);
  const [nameValue, setNameValue] = useState("");
  const [moveTarget, setMoveTarget] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [dialogBusy, setDialogBusy] = useState(false);
  const [dialogError, setDialogError] = useState<string | null>(null);
  const [dialogNotice, setDialogNotice] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const qs = cluster ? `?clusterId=${encodeURIComponent(cluster)}` : "";
      setNodes(await api<NodeDTO[]>(`/api/nodes${qs}`));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to load nodes");
    }
  }, [cluster]);

  useEffect(() => {
    const init = window.setTimeout(() => void load(), 0);
    const timer = window.setInterval(() => void load(), REFRESH_MS);
    return () => {
      window.clearTimeout(init);
      window.clearInterval(timer);
    };
  }, [load]);

  useEffect(() => {
    api<ClusterDTO[]>("/api/clusters")
      .then(setClusters)
      .catch(() => {
        /* 集群下拉为空时表格仍正常渲染 */
      });
  }, []);

  const fleetStats = useMemo(() => {
    const list = nodes ?? [];
    const total = list.length;
    let online = 0;
    let offline = 0;
    let disabled = 0;
    let winOnline = 0;
    let linOnline = 0;
    let winTotal = 0;
    let linTotal = 0;
    const versions = new Map<string, number>();

    for (const n of list) {
      const isLin = n.platform === "linux";
      if (isLin) linTotal++;
      else winTotal++;
      if (n.status === "online") {
        online++;
        if (isLin) linOnline++;
        else winOnline++;
      } else if (n.status === "disabled") {
        disabled++;
      } else {
        offline++;
      }
      if (n.agent_version) {
        versions.set(n.agent_version, (versions.get(n.agent_version) ?? 0) + 1);
      }
    }

    const sortedVers = [...versions.keys()].sort((a, b) =>
      b.localeCompare(a, undefined, { numeric: true }),
    );
    const latestVer = sortedVers[0] ?? "—";
    const latestCount = latestVer !== "—" ? (versions.get(latestVer) ?? 0) : 0;
    const upToDatePct = total > 0 ? Math.round((latestCount / total) * 1000) / 10 : 0;

    return {
      total,
      online,
      offline,
      disabled,
      attention: offline + disabled,
      winOnline,
      linOnline,
      winTotal,
      linTotal,
      latestVer,
      latestCount,
      outdatedCount: Math.max(0, total - latestCount),
      upToDatePct,
    };
  }, [nodes]);

  const filteredNodes = useMemo(() => {
    if (!nodes) return null;
    const q = query.trim().toLowerCase();
    return nodes.filter((n) => {
      if (platformFilter) {
        const plat = n.platform === "linux" ? "linux" : "windows";
        if (plat !== platformFilter) return false;
      }
      if (statusFilter && n.status !== statusFilter) return false;
      if (q) {
        const match =
          n.name.toLowerCase().includes(q) ||
          n.hostname.toLowerCase().includes(q) ||
          n.agent_version.toLowerCase().includes(q);
        if (!match) return false;
      }
      return true;
    });
  }, [nodes, query, platformFilter, statusFilter]);

  const hasClientFilter = Boolean(query.trim() || platformFilter || statusFilter);

  function onFilterChange(value: string) {
    setSearchParams(value ? { cluster: value } : {});
  }

  function roleIn(clusterName: string): string | undefined {
    return clusters.find((c) => c.name === clusterName)?.role;
  }

  function openManage(n: NodeDTO) {
    setTarget(n);
    setNameValue(n.name);
    setMoveTarget("");
    setConfirmDelete(false);
    setDialogError(null);
    setDialogNotice(null);
  }

  async function refreshAndSync(updated: Partial<NodeDTO>) {
    await load();
    setTarget((t) => (t ? { ...t, ...updated } : t));
  }

  async function onRename(e: FormEvent) {
    e.preventDefault();
    if (!target) return;
    setDialogBusy(true);
    setDialogError(null);
    setDialogNotice(null);
    try {
      const resp = await api<{ name: string }>(`/api/nodes/${target.id}`, {
        method: "PATCH",
        body: JSON.stringify({ name: nameValue }),
      });
      setDialogNotice("Name saved");
      await refreshAndSync({ name: resp.name });
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to rename node");
    } finally {
      setDialogBusy(false);
    }
  }

  async function onToggleStatus() {
    if (!target) return;
    const action = target.status === "disabled" ? "enable" : "disable";
    setDialogBusy(true);
    setDialogError(null);
    setDialogNotice(null);
    try {
      await api(`/api/nodes/${target.id}/${action}`, { method: "POST" });
      setDialogNotice(action === "disable" ? "Node disabled" : "Node re-enabled");
      await refreshAndSync({
        status: action === "disable" ? "disabled" : "offline",
      });
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "request failed");
    } finally {
      setDialogBusy(false);
    }
  }

  async function onMove() {
    if (!target || !moveTarget) return;
    setDialogBusy(true);
    setDialogError(null);
    setDialogNotice(null);
    try {
      const resp = await api<{ name: string }>(`/api/nodes/${target.id}/move`, {
        method: "POST",
        body: JSON.stringify({ target: moveTarget }),
      });
      const dest = clusters.find((c) => c.id === moveTarget);
      setDialogNotice(
        resp.name && resp.name !== target.name
          ? `Moved to ${dest?.name ?? moveTarget} (renamed to ${resp.name}: name taken)`
          : `Moved to ${dest?.name ?? moveTarget}`,
      );
      setMoveTarget("");
      await refreshAndSync({ cluster: dest?.name ?? target.cluster, name: resp.name });
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to move node");
    } finally {
      setDialogBusy(false);
    }
  }

  async function onDelete() {
    if (!target) return;
    setDialogBusy(true);
    setDialogError(null);
    try {
      await api(`/api/nodes/${target.id}`, { method: "DELETE" });
      setNotice(`Node ${target.name} deleted`);
      setTarget(null);
      await load();
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to delete node");
      setConfirmDelete(false);
    } finally {
      setDialogBusy(false);
    }
  }

  const manageOwner = target ? roleIn(target.cluster) === "owner" : false;
  const moveTargets = target
    ? clusters.filter((c) => c.role === "owner" && c.name !== target.cluster)
    : [];

  return (
    <div className="page-stack">
      <div className="page-head">
        <div className="page-head-left">
          <h1>Nodes</h1>
          <span className="page-sub">Auto-refresh 10s · Click any node to open workspace</span>
        </div>
        <div className="page-actions">
          {nodes && (
            <span className="badge badge-online">{fleetStats.online} online</span>
          )}
          <button type="button" className="ghost small" onClick={() => void load()}>
            Refresh
          </button>
          <Link to="/download" className="btn small">
            + Download agent
          </Link>
        </div>
      </div>

      {/* 4-Up Kanu Micro-Bar KPI Cards */}
      <div className="kpi-grid">
        <KpiCard
          label="Online nodes"
          value={fleetStats.online}
          unit={`of ${fleetStats.total}`}
          footnote={`${fleetStats.winOnline} Windows · ${fleetStats.linOnline} Linux active`}
          tone="ok"
          ratio={fleetStats.total > 0 ? fleetStats.online / fleetStats.total : 0}
        />
        <KpiCard
          label="Offline & disabled"
          value={fleetStats.attention}
          unit="nodes"
          footnote={`${fleetStats.disabled} disabled · ${fleetStats.offline} offline`}
          footTone={fleetStats.disabled > 0 ? "danger" : undefined}
          tone="warn"
          ratio={fleetStats.total > 0 ? fleetStats.attention / fleetStats.total : 0}
        />
        <KpiCard
          label="Fleet platforms"
          value={fleetStats.winTotal}
          unit={`Win · ${fleetStats.linTotal} Lin`}
          footnote={`${clusters.length} cluster${clusters.length === 1 ? "" : "s"} accessible`}
          tone="info"
          ratio={fleetStats.total > 0 ? fleetStats.winTotal / fleetStats.total : 0}
        />
        <KpiCard
          label="Agent up-to-date"
          value={`${fleetStats.upToDatePct}%`}
          unit={fleetStats.latestVer}
          footnote={
            fleetStats.outdatedCount > 0
              ? `${fleetStats.outdatedCount} node${fleetStats.outdatedCount === 1 ? "" : "s"} behind latest`
              : "All nodes running newest version"
          }
          tone="violet"
          ratio={fleetStats.upToDatePct / 100}
        />
      </div>

      {/* Filter Toolbar */}
      <div className="filter-bar">
        <div className="filter-bar-controls">
          <input
            className="search-box"
            type="search"
            placeholder="Name, hostname, version…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Search nodes"
          />
          <select
            aria-label="Cluster"
            value={cluster}
            onChange={(e) => onFilterChange(e.target.value)}
          >
            <option value="">Cluster: All</option>
            {clusters.map((c) => (
              <option key={c.id} value={c.name}>
                {c.name}
              </option>
            ))}
          </select>
          <select
            aria-label="Platform"
            value={platformFilter}
            onChange={(e) => setPlatformFilter(e.target.value as "" | "windows" | "linux")}
          >
            <option value="">Platform: All</option>
            <option value="windows">Windows</option>
            <option value="linux">Linux</option>
          </select>
          <select
            aria-label="Status"
            value={statusFilter}
            onChange={(e) => setStatusFilter(e.target.value as "" | NodeDTO["status"])}
          >
            <option value="">Status: All</option>
            <option value="online">Online</option>
            <option value="offline">Offline</option>
            <option value="disabled">Disabled</option>
          </select>
        </div>
        {nodes && filteredNodes && (
          <span className="mono muted">
            {hasClientFilter
              ? `${filteredNodes.length} of ${nodes.length} node${nodes.length === 1 ? "" : "s"}`
              : `${nodes.length} node${nodes.length === 1 ? "" : "s"}`}
          </span>
        )}
      </div>

      {error && <div className="form-error" role="alert">{error}</div>}
      {notice && <div className="notice" role="status">{notice}</div>}

      {filteredNodes && (
        <div className="card flush">
          <table>
            <thead>
              <tr>
                <th>Node</th>
                <th>Cluster</th>
                <th>Platform</th>
                <th>Status</th>
                <th>Agent</th>
                <th>Last seen</th>
                <th style={{ textAlign: "right" }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {filteredNodes.map((n) => (
                <tr
                  key={n.id}
                  className={`clickable${target?.id === n.id ? " row-selected" : ""}`}
                  onClick={() => navigate(`/nodes/${n.id}`)}
                >
                  <td>
                    <div className="user-email">{n.name}</div>
                    <div className="mono muted">{n.hostname}</div>
                  </td>
                  <td>
                    <span className="tag">{n.cluster}</span>
                  </td>
                  <td className="dim">{n.platform === "linux" ? "Linux" : "Windows"}</td>
                  <td>
                    <StatusBadge status={n.status} />
                  </td>
                  <td className="mono dim">{n.agent_version}</td>
                  <td className="mono muted">{lastSeen(n.last_seen_at)}</td>
                  <td className="cell-actions" onClick={(e) => e.stopPropagation()}>
                    {n.status === "online" && (
                      <>
                        <Link to={`/terminal/${n.id}`} className="btn secondary small">
                          Terminal
                        </Link>
                        {n.platform !== "linux" && (
                          <Link to={`/desktop/${n.id}`} className="btn secondary small">
                            Desktop
                          </Link>
                        )}
                      </>
                    )}
                    <button
                      type="button"
                      className="ghost small"
                      onClick={() => openManage(n)}
                    >
                      Manage…
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {filteredNodes.length === 0 && (
            <div className="empty">
              {hasClientFilter ? "No nodes match your filters." : "No nodes registered yet."}
            </div>
          )}
        </div>
      )}

      {/* Slide-over Manage Node Drawer */}
      {target && (
        <Drawer title={`Manage · ${target.name}`} onClose={() => setTarget(null)}>
          <div className="manage-head">
            <span className="user-email">{target.name}</span>
            <StatusBadge status={target.status} />
            <span className="tag">{target.cluster}</span>
            <span className="mono muted">{target.agent_version}</span>
            <span className="mono muted">seen {lastSeen(target.last_seen_at)}</span>
          </div>

          <div className="btn-row">
            <Link to={`/nodes/${target.id}`} className="btn small" onClick={() => setTarget(null)}>
              Open Workspace
            </Link>
            {target.status === "online" && (
              <>
                <Link
                  to={`/terminal/${target.id}`}
                  className="btn secondary small"
                  onClick={() => setTarget(null)}
                >
                  Terminal
                </Link>
                {target.platform !== "linux" && (
                  <Link
                    to={`/desktop/${target.id}`}
                    className="btn secondary small"
                    onClick={() => setTarget(null)}
                  >
                    Live Desktop
                  </Link>
                )}
              </>
            )}
          </div>

          {manageOwner ? (
            <>
              <form className="manage-section" onSubmit={onRename}>
                <label>
                  Display name
                  <input
                    value={nameValue}
                    onChange={(e) => setNameValue(e.target.value)}
                    autoComplete="off"
                  />
                </label>
                <button type="submit" className="secondary" disabled={dialogBusy}>
                  Save
                </button>
              </form>

              <div className="manage-card-row">
                <div>
                  <div className="user-email">Session access</div>
                  <div className="muted" style={{ fontSize: 12 }}>
                    {target.status === "disabled"
                      ? "Sessions blocked (403 NODE_DISABLED)"
                      : "Normal — interactive sessions allowed"}
                  </div>
                </div>
                <button
                  type="button"
                  className="secondary small"
                  disabled={dialogBusy}
                  onClick={() => void onToggleStatus()}
                >
                  {target.status === "disabled" ? "Enable" : "Disable"}
                </button>
              </div>

              {moveTargets.length > 0 && (
                <div className="manage-section">
                  <label>
                    Move to cluster (dual-owner)
                    <select
                      value={moveTarget}
                      onChange={(e) => setMoveTarget(e.target.value)}
                    >
                      <option value="">Target cluster…</option>
                      {moveTargets.map((c) => (
                        <option key={c.id} value={c.id}>
                          {c.name}
                        </option>
                      ))}
                    </select>
                  </label>
                  <button
                    type="button"
                    className="secondary"
                    disabled={dialogBusy || !moveTarget}
                    onClick={() => void onMove()}
                  >
                    {dialogBusy ? "Moving…" : "Move"}
                  </button>
                </div>
              )}
            </>
          ) : (
            <div className="manage-card-row">
              <span className="dim">Cluster owner role required to manage this node.</span>
            </div>
          )}

          {isAdmin && (
            <div className="manage-danger">
              <div className="manage-line">
                <div>
                  <div style={{ color: "var(--status-danger)", fontWeight: 500 }}>
                    Delete node (admin only)
                  </div>
                  <div className="dim" style={{ fontSize: 12 }}>
                    Removes machine registration permanently.
                  </div>
                </div>
                {confirmDelete ? (
                  <button
                    type="button"
                    className="danger small"
                    disabled={dialogBusy}
                    onClick={() => void onDelete()}
                  >
                    {dialogBusy ? "Deleting…" : "Confirm delete"}
                  </button>
                ) : (
                  <button
                    type="button"
                    className="danger small"
                    disabled={dialogBusy}
                    onClick={() => setConfirmDelete(true)}
                  >
                    Delete…
                  </button>
                )}
              </div>
            </div>
          )}

          {dialogError && <div className="form-error" role="alert">{dialogError}</div>}
          {dialogNotice && <div className="notice" role="status">{dialogNotice}</div>}
        </Drawer>
      )}
    </div>
  );
}
