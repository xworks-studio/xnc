import { useEffect, useMemo, useState, type FormEvent } from "react";
import { api, APIError } from "../api";
import Modal from "../components/Modal";
import { formatRelativeTime } from "../reltime";
import type { NodeDTO, ReleaseDTO } from "../types";

interface VersionBucket {
  version: string;
  total: number;
  online: number;
}

/**
 * 发布与灰度页（/releases，admin-only）：
 * - 实时机群版本分布卡片（聚合 /api/nodes）
 * - 节点灰度/频道切换与全部解绑（POST /api/admin/rollout）
 * - 发布列表与二次确认删除（GET/DELETE /api/admin/releases）
 */
export default function Releases() {
  const [releases, setReleases] = useState<ReleaseDTO[] | null>(null);
  const [nodes, setNodes] = useState<NodeDTO[] | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [refreshTick, setRefreshTick] = useState(0);

  // Fleet Rollout 表单状态
  const [selectedNodeId, setSelectedNodeId] = useState("");
  const [selectedChannel, setSelectedChannel] = useState("");
  const [selectedVersion, setSelectedVersion] = useState("");
  const [rolloutBusy, setRolloutBusy] = useState(false);
  const [rolloutError, setRolloutError] = useState<string | null>(null);

  // 确认弹窗状态
  const [deleteTarget, setDeleteTarget] = useState<ReleaseDTO | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [confirmUnpin, setConfirmUnpin] = useState(false);
  const [unpinBusy, setUnpinBusy] = useState(false);

  useEffect(() => {
    let alive = true;
    Promise.all([
      api<ReleaseDTO[]>("/api/admin/releases"),
      api<NodeDTO[]>("/api/nodes").catch(() => [] as NodeDTO[]),
    ])
      .then(([rels, nodeList]) => {
        if (!alive) return;
        setReleases(rels);
        setNodes(nodeList);
        setError(null);
        setForbidden(false);
      })
      .catch((err) => {
        if (!alive) return;
        if (err instanceof APIError && err.code === "FORBIDDEN") {
          setForbidden(true);
        } else {
          setError(err instanceof Error ? err.message : "failed to load releases");
        }
      });
    return () => {
      alive = false;
    };
  }, [refreshTick]);

  // 汇总机群 agent 版本分布（按节点数降序）
  const versionSummary = useMemo(() => {
    const list = nodes ?? [];
    const map = new Map<string, VersionBucket>();
    let winCount = 0;
    let linuxCount = 0;
    for (const n of list) {
      if (n.platform === "linux") linuxCount++;
      else winCount++;
      const ver = n.agent_version || "unknown";
      const cur = map.get(ver) ?? { version: ver, total: 0, online: 0 };
      cur.total++;
      if (n.status === "online") cur.online++;
      map.set(ver, cur);
    }
    const buckets = [...map.values()].sort(
      (a, b) => b.total - a.total || b.version.localeCompare(a.version),
    );
    return { total: list.length, winCount, linuxCount, buckets };
  }, [nodes]);

  async function onApplyRollout(e: FormEvent) {
    e.preventDefault();
    if (!selectedNodeId || (!selectedChannel && !selectedVersion)) return;
    setRolloutBusy(true);
    setRolloutError(null);
    setNotice(null);
    try {
      const payload: Record<string, unknown> = { nodeId: selectedNodeId };
      if (selectedChannel) payload.channel = selectedChannel;
      if (selectedVersion) payload.version = selectedVersion;
      const resp = await api<{
        pinned?: string;
        channel?: string;
        offeredNow?: boolean;
      }>("/api/admin/rollout", {
        method: "POST",
        body: JSON.stringify(payload),
      });
      const nodeName =
        nodes?.find((n) => n.id === selectedNodeId)?.name ?? selectedNodeId.slice(0, 8);
      const parts: string[] = [];
      if (resp.pinned) parts.push(`pinned to ${resp.pinned}`);
      if (selectedChannel) parts.push(`channel → ${selectedChannel}`);
      if (resp.offeredNow) parts.push("update offered immediately");
      setNotice(`Rollout applied to ${nodeName}: ${parts.join(" · ") || "ok"}`);
      setRefreshTick((t) => t + 1);
    } catch (err) {
      setRolloutError(err instanceof Error ? err.message : "rollout failed");
    } finally {
      setRolloutBusy(false);
    }
  }

  async function onClearAllPins() {
    setUnpinBusy(true);
    setRolloutError(null);
    setNotice(null);
    try {
      await api("/api/admin/rollout", {
        method: "POST",
        body: JSON.stringify({ unpin: true }),
      });
      setConfirmUnpin(false);
      setNotice("Cleared all node version pins — fleet now follows channel latest");
      setRefreshTick((t) => t + 1);
    } catch (err) {
      setRolloutError(err instanceof Error ? err.message : "failed to clear pins");
      setConfirmUnpin(false);
    } finally {
      setUnpinBusy(false);
    }
  }

  async function onConfirmDelete() {
    if (!deleteTarget) return;
    setDeleteBusy(true);
    setError(null);
    setNotice(null);
    try {
      await api<void>(`/api/admin/releases/${deleteTarget.id}`, {
        method: "DELETE",
      });
      setNotice(`Deleted release ${deleteTarget.version} (${deleteTarget.channel})`);
      setDeleteTarget(null);
      setRefreshTick((t) => t + 1);
    } catch (err) {
      setError(err instanceof Error ? err.message : "failed to delete release");
      setDeleteTarget(null);
    } finally {
      setDeleteBusy(false);
    }
  }

  if (forbidden) {
    return (
      <div>
        <h1>Releases</h1>
        <div className="card">
          <p className="dim" style={{ margin: 0 }}>
            Admin access required.
          </p>
        </div>
      </div>
    );
  }

  const releaseList = releases ?? [];
  const nodeList = nodes ?? [];

  return (
    <div className="page-stack">
      <div className="page-head">
        <div>
          <h1>Releases</h1>
          <p className="page-sub">
            {releases
              ? `${releases.length} release${releases.length === 1 ? "" : "s"} · ${versionSummary.total} node${versionSummary.total === 1 ? "" : "s"}`
              : "Loading…"}
          </p>
        </div>
        <div className="page-actions">
          <button
            type="button"
            className="secondary"
            onClick={() => setRefreshTick((t) => t + 1)}
          >
            Refresh
          </button>
        </div>
      </div>

      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}
      {notice && (
        <div className="notice" role="status">
          {notice}
        </div>
      )}

      {/* 顶部双栏 Bento：机群版本分布 + 灰度下发 */}
      <div className="split-2">
        <section className="card">
          <div className="download-card-head" style={{ marginBottom: 14 }}>
            <h2>Fleet version distribution</h2>
            <span className="tag mono">
              {versionSummary.total} total ({versionSummary.winCount} Win ·{" "}
              {versionSummary.linuxCount} Lin)
            </span>
          </div>
          {versionSummary.buckets.length === 0 ? (
            <div className="empty" style={{ padding: 12 }}>
              No nodes registered.
            </div>
          ) : (
            <div className="dist-list">
              {versionSummary.buckets.map((b) => {
                const pct =
                  versionSummary.total > 0
                    ? Math.round((b.total / versionSummary.total) * 100)
                    : 0;
                return (
                  <div key={b.version} className="dist-row">
                    <div className="dist-row-head">
                      <span className="mono">{b.version}</span>
                      <span className="mono muted">
                        {b.total} ({b.online} online · {pct}%)
                      </span>
                    </div>
                    <div className="dist-bar-wrap" aria-hidden="true">
                      <div className="dist-bar" style={{ width: `${pct}%` }} />
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </section>

        <section className="card">
          <div className="download-card-head" style={{ marginBottom: 14 }}>
            <h2>Fleet rollout &amp; version pin</h2>
            <button
              type="button"
              className="ghost small"
              disabled={unpinBusy}
              onClick={() => setConfirmUnpin(true)}
            >
              Clear all pins…
            </button>
          </div>
          <form className="form-stack" style={{ maxWidth: "none" }} onSubmit={(e) => void onApplyRollout(e)}>
            <label>
              Target node
              <select
                value={selectedNodeId}
                onChange={(e) => setSelectedNodeId(e.target.value)}
              >
                <option value="">Select node…</option>
                {nodeList.map((n) => (
                  <option key={n.id} value={n.id}>
                    {n.name} ({n.agent_version || "?"} · {n.status})
                  </option>
                ))}
              </select>
            </label>
            <div className="form-inline">
              <label>
                Channel
                <select
                  value={selectedChannel}
                  onChange={(e) => setSelectedChannel(e.target.value)}
                >
                  <option value="">Keep current</option>
                  <option value="stable">stable</option>
                  <option value="dev">dev</option>
                </select>
              </label>
              <label>
                Pin version
                <select
                  value={selectedVersion}
                  onChange={(e) => setSelectedVersion(e.target.value)}
                >
                  <option value="">Follow channel latest</option>
                  {releaseList.map((r) => (
                    <option key={r.id} value={r.version}>
                      {r.version} ({r.channel})
                    </option>
                  ))}
                </select>
              </label>
            </div>
            <button
              type="submit"
              disabled={rolloutBusy || !selectedNodeId || (!selectedChannel && !selectedVersion)}
            >
              {rolloutBusy ? "Applying…" : "Apply rollout"}
            </button>
          </form>
          {rolloutError && (
            <div className="form-error" role="alert" style={{ marginTop: 10 }}>
              {rolloutError}
            </div>
          )}
        </section>
      </div>

      {/* 发布版本列表 */}
      {releases && (
        <div className="card flush">
          <table>
            <thead>
              <tr>
                <th>Version</th>
                <th>Channel</th>
                <th>Notes</th>
                <th>Released</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {releaseList.map((r) => (
                <tr key={r.id}>
                  <td className="mono">{r.version}</td>
                  <td>
                    <span
                      className={`badge ${
                        r.channel === "stable" ? "badge-online" : "badge-warn"
                      }`}
                    >
                      {r.channel}
                    </span>
                  </td>
                  <td className="dim">{r.notes || "—"}</td>
                  <td className="dim" title={new Date(r.createdAt).toLocaleString()}>
                    {formatRelativeTime(r.createdAt)}
                  </td>
                  <td className="cell-actions">
                    <button
                      type="button"
                      className="danger small"
                      onClick={() => setDeleteTarget(r)}
                    >
                      Delete…
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {releaseList.length === 0 && <div className="empty">No releases uploaded yet.</div>}
        </div>
      )}

      {deleteTarget && (
        <Modal
          title="Delete release?"
          onClose={() => !deleteBusy && setDeleteTarget(null)}
          footer={
            <>
              <button
                type="button"
                className="secondary"
                disabled={deleteBusy}
                onClick={() => setDeleteTarget(null)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="danger"
                disabled={deleteBusy}
                onClick={() => void onConfirmDelete()}
              >
                {deleteBusy ? "Deleting…" : "Confirm delete"}
              </button>
            </>
          }
        >
          <p className="dim" style={{ margin: 0 }}>
            Delete release <strong className="mono">{deleteTarget.version}</strong> (
            {deleteTarget.channel}) and all its artifacts? Latest for this channel will
            automatically fall back to the newest remaining release.
          </p>
        </Modal>
      )}

      {confirmUnpin && (
        <Modal
          title="Clear all version pins?"
          onClose={() => !unpinBusy && setConfirmUnpin(false)}
          footer={
            <>
              <button
                type="button"
                className="secondary"
                disabled={unpinBusy}
                onClick={() => setConfirmUnpin(false)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="danger"
                disabled={unpinBusy}
                onClick={() => void onClearAllPins()}
              >
                {unpinBusy ? "Clearing…" : "Confirm clear"}
              </button>
            </>
          }
        >
          <p className="dim" style={{ margin: 0 }}>
            This clears pinned target versions on all nodes so every node resumes tracking
            the latest release on its configured channel.
          </p>
        </Modal>
      )}
    </div>
  );
}
