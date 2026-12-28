import { Fragment, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api, APIError } from "../api";
import AdminForbidden from "../components/AdminForbidden";
import { formatRelativeTime } from "../reltime";
import type { AuditEntryDTO, NodeDTO } from "../types";

const PAGE_SIZE = 50;

const ACTION_PRESETS = [
  "",
  "exec.start",
  "shell.open",
  "file.upload",
  "file.download",
  "desktop.open",
  "relay.status",
  "node.register",
] as const;

const SINCE_OPTIONS = [
  { value: "24h", label: "Last 24 hours" },
  { value: "7d", label: "Last 7 days" },
  { value: "30d", label: "Last 30 days" },
  { value: "", label: "All time" },
] as const;

/** 将 metadata 对象格式化为紧凑的单行摘要，供表格行直接扫读。 */
function summarizeMetadata(meta: Record<string, unknown> | null): string {
  if (!meta) return "";
  const entries = Object.entries(meta);
  if (entries.length === 0) return "";
  return entries
    .slice(0, 3)
    .map(([k, v]) => `${k}=${typeof v === "string" ? v : JSON.stringify(v)}`)
    .join(" · ");
}

/**
 * 审计日志页（/audit，admin-only）：按 action / node / since 组合过滤，
 * 支持翻页与每行 metadata 展开查看原始 JSON。
 */
export default function Audit() {
  const [rows, setRows] = useState<AuditEntryDTO[] | null>(null);
  const [nodes, setNodes] = useState<NodeDTO[]>([]);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(false);

  const [actionInput, setActionInput] = useState("");
  const [actionFilter, setActionFilter] = useState("");
  const [nodeId, setNodeId] = useState("");
  const [since, setSince] = useState("7d");
  const [offset, setOffset] = useState(0);
  const [refreshTick, setRefreshTick] = useState(0);
  const [expanded, setExpanded] = useState<Record<number, boolean>>({});

  // 拉取节点清单填充过滤下拉（非关键路径，失败静默）。
  useEffect(() => {
    const ac = new AbortController();
    api<NodeDTO[]>("/api/nodes", { signal: ac.signal })
      .then((list) => {
        if (!ac.signal.aborted) setNodes(list);
      })
      .catch(() => {
        /* 下拉保持仅 All nodes */
      });
    return () => ac.abort();
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    const params = new URLSearchParams();
    if (actionFilter.trim()) params.set("action", actionFilter.trim());
    if (nodeId) params.set("nodeId", nodeId);
    if (since) params.set("since", since);
    params.set("limit", String(PAGE_SIZE));
    if (offset > 0) params.set("offset", String(offset));

    const qs = params.toString();
    api<AuditEntryDTO[]>(`/api/audit${qs ? `?${qs}` : ""}`, { signal: ac.signal })
      .then((data) => {
        if (ac.signal.aborted) return;
        setRows(data);
        setError(null);
        setForbidden(false);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted) return;
        setLoading(false);
        if (err instanceof APIError && err.code === "FORBIDDEN") {
          setForbidden(true);
        } else {
          setError(err instanceof Error ? err.message : "failed to load audit log");
        }
      });

    return () => ac.abort();
  }, [actionFilter, nodeId, since, offset, refreshTick]);

  function applyAction(next: string) {
    setActionInput(next);
    if (next !== actionFilter || offset !== 0) {
      setLoading(true);
    }
    setActionFilter(next);
    setOffset(0);
  }

  function toggleRow(id: number) {
    setExpanded((prev) => ({ ...prev, [id]: !prev[id] }));
  }

  if (forbidden) {
    return <AdminForbidden title="Audit Log" />;
  }

  const count = rows?.length ?? 0;
  const hasPrev = offset > 0;
  const hasNext = count === PAGE_SIZE;

  return (
    <div className="page-stack">
      <div className="page-head">
        <div>
          <h1>Audit Log</h1>
          <p className="page-sub">
            {rows
              ? count === 0
                ? "0 entries"
                : `Showing ${offset + 1}–${offset + count}`
              : "Loading…"}
          </p>
        </div>
        <div className="page-actions">
          <button
            type="button"
            className="secondary"
            disabled={loading}
            onClick={() => {
              setLoading(true);
              setRefreshTick((t) => t + 1);
            }}
          >
            Refresh
          </button>
        </div>
      </div>

      <section className="card">
        <div className="toolbar" style={{ flexWrap: "wrap", marginBottom: 12 }}>
          <form
            className="inline-form"
            onSubmit={(e) => {
              e.preventDefault();
              applyAction(actionInput);
            }}
          >
            <label className="inline-label">
              Action
              <input
                className="search-box"
                type="search"
                placeholder="e.g. exec.start"
                value={actionInput}
                onChange={(e) => setActionInput(e.target.value)}
              />
            </label>
            <button type="submit" className="secondary">
              Filter
            </button>
          </form>

          <label className="inline-label">
            Node
            <select
              value={nodeId}
              onChange={(e) => {
                setNodeId(e.target.value);
                setOffset(0);
                setLoading(true);
              }}
            >
              <option value="">All nodes</option>
              {nodes.map((n) => (
                <option key={n.id} value={n.id}>
                  {n.name}
                </option>
              ))}
            </select>
          </label>

          <label className="inline-label">
            Time range
            <select
              value={since}
              onChange={(e) => {
                setSince(e.target.value);
                setOffset(0);
                setLoading(true);
              }}
            >
              {SINCE_OPTIONS.map((opt) => (
                <option key={opt.value || "all"} value={opt.value}>
                  {opt.label}
                </option>
              ))}
            </select>
          </label>
        </div>

        <div className="preset-row" aria-label="Quick action filters">
          {ACTION_PRESETS.map((preset) => {
            const active = actionFilter === preset;
            return (
              <button
                key={preset || "all"}
                type="button"
                className={`chip-btn${active ? " active" : ""}`}
                onClick={() => applyAction(preset)}
              >
                {preset || "All actions"}
              </button>
            );
          })}
        </div>
      </section>

      {error && (
        <div className="form-error" role="alert">
          {error}
        </div>
      )}

      {rows && (
        <div className="card flush">
          <table>
            <thead>
              <tr>
                <th>Time</th>
                <th>Action</th>
                <th>User</th>
                <th>Node</th>
                <th>Metadata</th>
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const summary = summarizeMetadata(row.metadata);
                const hasMeta =
                  row.metadata !== null && Object.keys(row.metadata).length > 0;
                const isOpen = expanded[row.id] === true;
                return (
                  <Fragment key={row.id}>
                    <tr>
                      <td
                        className="dim"
                        style={{ whiteSpace: "nowrap" }}
                        title={new Date(row.created_at).toLocaleString()}
                      >
                        {formatRelativeTime(row.created_at)}
                      </td>
                      <td>
                        <span className="tag mono">{row.action}</span>
                      </td>
                      <td className="dim">
                        {row.user_email ?? (row.user_id ? row.user_id.slice(0, 8) : "system")}
                      </td>
                      <td>
                        {row.node_id ? (
                          <Link to={`/nodes/${row.node_id}`}>
                            {row.node_name ?? row.node_id.slice(0, 8)}
                          </Link>
                        ) : (
                          <span className="dim">—</span>
                        )}
                      </td>
                      <td>
                        {hasMeta ? (
                          <div className="meta-cell">
                            <span className="mono dim meta-summary" title={summary}>
                              {summary}
                            </span>
                            <button
                              type="button"
                              className="secondary small"
                              onClick={() => toggleRow(row.id)}
                            >
                              {isOpen ? "Hide" : "Details"}
                            </button>
                          </div>
                        ) : (
                          <span className="dim">—</span>
                        )}
                      </td>
                    </tr>
                    {isOpen && hasMeta && (
                      <tr className="meta-expand-row">
                        <td colSpan={5}>
                          <pre className="meta-json">
                            {JSON.stringify(row.metadata, null, 2)}
                          </pre>
                        </td>
                      </tr>
                    )}
                  </Fragment>
                );
              })}
            </tbody>
          </table>
          {rows.length === 0 && <div className="empty">No audit entries match the filters.</div>}
        </div>
      )}

      {rows && (hasPrev || hasNext) && (
        <div className="pager">
          <button
            type="button"
            className="secondary"
            disabled={!hasPrev || loading}
            onClick={() => {
              setOffset((o) => Math.max(0, o - PAGE_SIZE));
              setLoading(true);
            }}
          >
            ← Previous
          </button>
          <span className="dim mono">
            Page {Math.floor(offset / PAGE_SIZE) + 1}
          </span>
          <button
            type="button"
            className="secondary"
            disabled={!hasNext || loading}
            onClick={() => {
              setOffset((o) => o + PAGE_SIZE);
              setLoading(true);
            }}
          >
            Next →
          </button>
        </div>
      )}
    </div>
  );
}
