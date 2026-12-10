import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../api";
import { useAuth } from "../auth";
import { formatRelativeTime } from "../reltime";
import type { AdminRelayDTO, AdminSessionDTO } from "../types";

/** GET /api/rtv/stats 响应。relay-only 形态（XNC_RTV_EMBEDDED=false，
 * 2026-09-11 主站缩减默认）：{enabled:false, relays}——主站不跑媒体，只有
 * 外置 relay 池视图；内嵌形态补 hosts（本地 relay-0 的在服采集端）。 */
interface RtvStats {
  enabled?: boolean;
  uptimeSec?: number;
  hosts?: {
    node: string;
    connectedSince: string;
    viewers: number;
    rxPkgs: number;
    rxBytes: number;
    txPkgs: number;
    txBytes: number;
    framesSeen: number;
    hostLegLatencyMs: number;
  }[];
  relays?: RelayInfo[];
}

/** 外置 relay（rtvpool 快照元素）。 */
interface RelayInfo {
  id: string;
  region: string;
  status: string;
  online: boolean;
  probeFails: number;
  clockDriftMs: number;
  stats: {
    sessions: number;
    viewers: number;
    mbpsIn: number;
    mbpsOut: number;
  };
  liveSessions: number;
  lastBeat: string;
}

type RelayStatusTarget = "active" | "draining" | "retired";

const REFRESH_MS = 10_000;

function relayBadgeClass(status: string): string {
  switch (status) {
    case "active":
      return "badge-online";
    case "pending":
    case "draining":
      return "badge-warn";
    case "retired":
      return "badge-disabled";
    default:
      return "badge-offline";
  }
}

export default function Monitor() {
  const { user } = useAuth();
  const isAdmin = user?.is_admin === true;

  const [stats, setStats] = useState<RtvStats | null>(null);
  const [failed, setFailed] = useState(false);

  // Admin 扩展视图状态（仅 is_admin 拉取）
  const [adminRelays, setAdminRelays] = useState<AdminRelayDTO[] | null>(null);
  const [relaysError, setRelaysError] = useState<string | null>(null);
  const [relayBusyId, setRelayBusyId] = useState<string | null>(null);
  const [relayNotice, setRelayNotice] = useState<string | null>(null);

  const [sessions, setSessions] = useState<AdminSessionDTO[] | null>(null);
  const [sessionsError, setSessionsError] = useState<string | null>(null);
  const [killConfirmId, setKillConfirmId] = useState<string | null>(null);
  const [killBusyId, setKillBusyId] = useState<string | null>(null);
  const [sessionNotice, setSessionNotice] = useState<string | null>(null);

  const fetchAll = useCallback(async () => {
    try {
      const next = await api<RtvStats>("/api/rtv/stats");
      setStats(next);
      setFailed(false);
    } catch {
      setFailed(true);
    }

    if (!isAdmin) return;

    try {
      setAdminRelays(await api<AdminRelayDTO[]>("/api/admin/relays"));
      setRelaysError(null);
    } catch (err) {
      setRelaysError(err instanceof Error ? err.message : "failed to load relay inventory");
    }

    try {
      setSessions(await api<AdminSessionDTO[]>("/api/admin/sessions"));
      setSessionsError(null);
    } catch (err) {
      setSessionsError(err instanceof Error ? err.message : "failed to load active sessions");
    }
  }, [isAdmin]);

  useEffect(() => {
    let alive = true;
    const tick = () => {
      if (alive) void fetchAll();
    };
    const init = window.setTimeout(tick, 0);
    const t = window.setInterval(tick, REFRESH_MS);
    return () => {
      alive = false;
      window.clearTimeout(init);
      window.clearInterval(t);
    };
  }, [fetchAll]);

  async function setRelayStatus(relayId: string, status: RelayStatusTarget) {
    setRelayBusyId(relayId);
    setRelaysError(null);
    setRelayNotice(null);
    try {
      await api<AdminRelayDTO>(`/api/admin/relays/${encodeURIComponent(relayId)}`, {
        method: "PATCH",
        body: JSON.stringify({ status }),
      });
      setRelayNotice(`Relay ${relayId} → ${status}`);
      await fetchAll();
    } catch (err) {
      setRelaysError(err instanceof Error ? err.message : "failed to update relay status");
    } finally {
      setRelayBusyId(null);
    }
  }

  async function killSession(sessionId: string) {
    setKillBusyId(sessionId);
    setSessionsError(null);
    setSessionNotice(null);
    try {
      await api<void>(`/api/admin/sessions/${encodeURIComponent(sessionId)}`, {
        method: "DELETE",
      });
      setKillConfirmId(null);
      setSessionNotice(`Session ${sessionId.slice(0, 8)} terminated`);
      await fetchAll();
    } catch (err) {
      setSessionsError(err instanceof Error ? err.message : "failed to kill session");
    } finally {
      setKillBusyId(null);
    }
  }

  if (failed && !stats) {
    return (
      <div className="page-stack">
        <h1>Monitor</h1>
        <div className="empty">Failed to load RTV relay stats.</div>
      </div>
    );
  }
  if (!stats) {
    return (
      <div className="page-stack">
        <h1>Monitor</h1>
        <div className="loading">Loading…</div>
      </div>
    );
  }

  const relays = stats.relays ?? [];
  const hosts = stats.hosts ?? [];

  return (
    <div className="page-stack">
      <div className="page-head">
        <div>
          <h1>Monitor</h1>
          <p className="page-sub">
            {stats.enabled === false
              ? "Relay-only mode (embedded relay disabled)"
              : `Embedded relay uptime ${stats.uptimeSec ?? 0}s`}
          </p>
        </div>
        <div className="page-actions">
          <button type="button" className="secondary" onClick={() => void fetchAll()}>
            Refresh
          </button>
        </div>
      </div>

      {/* 实时中继池指标（所有登录用户可见） */}
      <section className="card">
        <div className="download-card-head" style={{ marginBottom: 10 }}>
          <h2>Relay pool (live)</h2>
          <span className="dim mono">
            {relays.length} relay{relays.length === 1 ? "" : "s"}
          </span>
        </div>
        {relays.length === 0 ? (
          <div className="empty">
            No external relays registered. Desktop sessions require at least one approved
            xnc-relay.
          </div>
        ) : (
          <table>
            <thead>
              <tr>
                <th>Relay</th>
                <th>Region</th>
                <th>Status</th>
                <th>Sessions</th>
                <th>Viewers</th>
                <th>Out</th>
                <th>Probe fails</th>
                <th>Last beat</th>
              </tr>
            </thead>
            <tbody>
              {relays.map((r) => (
                <tr key={r.id}>
                  <td className="mono">{r.id}</td>
                  <td className="dim">{r.region || "—"}</td>
                  <td>
                    <span className={`badge ${relayBadgeClass(r.status)}`}>{r.status}</span>
                  </td>
                  <td className="mono">{r.stats?.sessions ?? 0}</td>
                  <td className="mono">{r.stats?.viewers ?? 0}</td>
                  <td className="dim mono">{(r.stats?.mbpsOut ?? 0).toFixed(1)} Mbps</td>
                  <td className="mono">{r.probeFails}</td>
                  <td className="dim mono">{new Date(r.lastBeat).toLocaleTimeString()}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      {/* Admin: 中继审批与生命周期管理 */}
      {isAdmin && (
        <section className="card">
          <div className="download-card-head" style={{ marginBottom: 10 }}>
            <h2>Relay management</h2>
            <span className="dim mono">
              {adminRelays ? `${adminRelays.length} registered` : "Loading…"}
            </span>
          </div>
          {relaysError && (
            <div className="form-error" role="alert" style={{ marginBottom: 8 }}>
              {relaysError}
            </div>
          )}
          {relayNotice && (
            <div className="notice" role="status" style={{ marginBottom: 8 }}>
              {relayNotice}
            </div>
          )}
          {adminRelays && adminRelays.length === 0 ? (
            <div className="empty">No relays in registry.</div>
          ) : (
            adminRelays && (
              <table>
                <thead>
                  <tr>
                    <th>ID</th>
                    <th>Region</th>
                    <th>Version</th>
                    <th>Capacity</th>
                    <th>Endpoints</th>
                    <th>Status</th>
                    <th>Last seen</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {adminRelays.map((r) => {
                    const busy = relayBusyId === r.id;
                    const epSummary =
                      r.endpoints && r.endpoints.length > 0
                        ? r.endpoints
                            .map((ep) => `${ep.transport}:${ep.host}:${ep.port}`)
                            .join(", ")
                        : "—";
                    return (
                      <tr key={r.id}>
                        <td className="mono" title={`pubkey: ${r.pubkey}`}>
                          {r.id}
                        </td>
                        <td className="dim">{r.region || "—"}</td>
                        <td className="mono dim">{r.version || "—"}</td>
                        <td className="mono dim">
                          {r.maxSessions} sess · {r.maxMbpsOut} Mbps
                        </td>
                        <td className="mono dim meta-summary" title={epSummary}>
                          {epSummary}
                        </td>
                        <td>
                          <span className={`badge ${relayBadgeClass(r.status)}`}>{r.status}</span>
                        </td>
                        <td className="dim" title={r.lastSeenAt}>
                          {r.lastSeenAt ? formatRelativeTime(r.lastSeenAt) : "never"}
                        </td>
                        <td className="cell-actions">
                          {r.status === "pending" && (
                            <>
                              <button
                                type="button"
                                className="small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "active")}
                              >
                                Approve
                              </button>
                              <button
                                type="button"
                                className="danger small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "retired")}
                              >
                                Reject
                              </button>
                            </>
                          )}
                          {r.status === "active" && (
                            <>
                              <button
                                type="button"
                                className="secondary small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "draining")}
                              >
                                Drain
                              </button>
                              <button
                                type="button"
                                className="danger small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "retired")}
                              >
                                Retire
                              </button>
                            </>
                          )}
                          {r.status === "draining" && (
                            <>
                              <button
                                type="button"
                                className="small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "active")}
                              >
                                Activate
                              </button>
                              <button
                                type="button"
                                className="danger small"
                                disabled={busy}
                                onClick={() => void setRelayStatus(r.id, "retired")}
                              >
                                Retire
                              </button>
                            </>
                          )}
                          {r.status === "retired" && (
                            <button
                              type="button"
                              className="secondary small"
                              disabled={busy}
                              onClick={() => void setRelayStatus(r.id, "active")}
                            >
                              Activate
                            </button>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )
          )}
        </section>
      )}

      {/* Admin: 实时活跃会话监控与强制终止 */}
      {isAdmin && (
        <section className="card">
          <div className="download-card-head" style={{ marginBottom: 10 }}>
            <h2>Active sessions</h2>
            <span className="dim mono">
              {sessions ? `${sessions.length} active` : "Loading…"}
            </span>
          </div>
          {sessionsError && (
            <div className="form-error" role="alert" style={{ marginBottom: 8 }}>
              {sessionsError}
            </div>
          )}
          {sessionNotice && (
            <div className="notice" role="status" style={{ marginBottom: 8 }}>
              {sessionNotice}
            </div>
          )}
          {sessions && sessions.length === 0 ? (
            <div className="empty">No active sessions.</div>
          ) : (
            sessions && (
              <table>
                <thead>
                  <tr>
                    <th>Kind</th>
                    <th>Node</th>
                    <th>User</th>
                    <th>Route</th>
                    <th>Started</th>
                    <th>Last activity</th>
                    <th></th>
                  </tr>
                </thead>
                <tbody>
                  {sessions.map((s) => {
                    const busy = killBusyId === s.id;
                    const confirming = killConfirmId === s.id;
                    return (
                      <tr key={s.id}>
                        <td>
                          <span className="tag mono">{s.kind}</span>
                        </td>
                        <td>
                          <Link to={`/nodes/${s.node_id}`}>
                            {s.node_name || s.node_id.slice(0, 8)}
                          </Link>
                        </td>
                        <td className="dim">{s.user_email || s.user_id.slice(0, 8)}</td>
                        <td>
                          <span className="tag">{s.relay_routed ? "relay" : "direct"}</span>
                        </td>
                        <td className="dim" title={new Date(s.started_at).toLocaleString()}>
                          {formatRelativeTime(s.started_at)}
                        </td>
                        <td className="dim" title={new Date(s.last_activity).toLocaleString()}>
                          {formatRelativeTime(s.last_activity)}
                        </td>
                        <td className="cell-actions">
                          {confirming ? (
                            <>
                              <button
                                type="button"
                                className="secondary small"
                                disabled={busy}
                                onClick={() => setKillConfirmId(null)}
                              >
                                Cancel
                              </button>
                              <button
                                type="button"
                                className="danger small"
                                disabled={busy}
                                onClick={() => void killSession(s.id)}
                              >
                                {busy ? "Killing…" : "Confirm kill"}
                              </button>
                            </>
                          ) : (
                            <button
                              type="button"
                              className="danger small"
                              disabled={busy}
                              onClick={() => setKillConfirmId(s.id)}
                            >
                              Kill
                            </button>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            )
          )}
        </section>
      )}

      {stats.enabled !== false && (
        <section className="card">
          <div className="download-card-head" style={{ marginBottom: 10 }}>
            <h2>Embedded relay hosts (relay-0)</h2>
            <span className="dim mono">uptime {stats.uptimeSec ?? 0}s</span>
          </div>
          {hosts.length === 0 ? (
            <div className="empty">No desktop hosts are connected.</div>
          ) : (
            <table>
              <thead>
                <tr>
                  <th>Node</th>
                  <th>Since</th>
                  <th>Viewers</th>
                  <th>Rx</th>
                  <th>Tx</th>
                  <th>Frames</th>
                  <th>Host leg</th>
                </tr>
              </thead>
              <tbody>
                {hosts.map((h) => (
                  <tr key={h.node}>
                    <td className="mono">{h.node.slice(0, 8)}</td>
                    <td className="dim mono">
                      {new Date(h.connectedSince).toLocaleTimeString()}
                    </td>
                    <td className="mono">{h.viewers}</td>
                    <td className="dim mono">
                      {(h.rxBytes / 1e6).toFixed(1)} MB / {h.rxPkgs} pkts
                    </td>
                    <td className="dim mono">
                      {(h.txBytes / 1e6).toFixed(1)} MB / {h.txPkgs} pkts
                    </td>
                    <td className="mono">{h.framesSeen}</td>
                    <td className="mono">
                      {h.hostLegLatencyMs < 0 ? "—" : `${h.hostLegLatencyMs.toFixed(1)} ms`}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
      )}

      <section className="card">
        <h2>Notes</h2>
        <p className="dim" style={{ margin: 0 }}>
          Desktop media relays through xnc-relay servers; this server runs{" "}
          {stats.enabled === false
            ? "relay-only (embedded relay disabled)"
            : "the embedded relay-0"}
          . Host leg latency includes clock skew and is trend-only.
        </p>
      </section>
    </div>
  );
}
