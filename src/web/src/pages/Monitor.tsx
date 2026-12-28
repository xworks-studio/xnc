import { useCallback, useMemo, useState } from "react";
import { Link } from "react-router-dom";
import { api, APIError } from "../api";
import { useAuth } from "../useAuth";
import { usePolling } from "../hooks/usePolling";
import AdminForbidden from "../components/AdminForbidden";
import KpiCard from "../components/KpiCard";
import { formatRelativeTime } from "../reltime";
import type { AdminRelayDTO, AdminSessionDTO } from "../types";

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

interface TelemetryPoint {
  ts: number;
  mbpsOut: number;
  sessions: number;
}

type RelayStatusTarget = "active" | "draining" | "retired";
type ChartMetric = "throughput" | "sessions";

const REFRESH_MS = 10_000;
const MAX_HISTORY = 24;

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

/**
 * Monitor 指挥台（Kanu 风格可观测视图）：
 * - 4 列微柱状 KPI 卡（Active relays / Live sessions / Total egress / Probe health）
 * - 实时滑动采样面积图（吞吐 Mbps / 活跃会话数，电光紫分段切换）
 * - 双栏 Bento：Relay pool (live) + Active sessions (admin)
 * - 全宽 Admin Relay Registry & Lifecycle
 */
export default function Monitor() {
  const { user } = useAuth();
  const isAdmin = user?.is_admin === true;

  const [stats, setStats] = useState<RtvStats | null>(null);
  const [loadError, setLoadError] = useState<{ code?: string; message: string } | null>(null);
  const [history, setHistory] = useState<TelemetryPoint[]>([]);
  const [metric, setMetric] = useState<ChartMetric>("throughput");

  const [adminRelays, setAdminRelays] = useState<AdminRelayDTO[] | null>(null);
  const [relaysError, setRelaysError] = useState<string | null>(null);
  const [relayBusyId, setRelayBusyId] = useState<string | null>(null);
  const [relayNotice, setRelayNotice] = useState<string | null>(null);

  const [sessions, setSessions] = useState<AdminSessionDTO[] | null>(null);
  const [sessionsError, setSessionsError] = useState<string | null>(null);
  const [killConfirmId, setKillConfirmId] = useState<string | null>(null);
  const [killBusyId, setKillBusyId] = useState<string | null>(null);
  const [sessionNotice, setSessionNotice] = useState<string | null>(null);

  const fetchAll = useCallback(
    async (opts?: { signal?: AbortSignal; recordSample?: boolean }) => {
      const signal = opts?.signal;
      const tasks: Promise<unknown>[] = [api<RtvStats>("/api/rtv/stats", { signal })];
      if (isAdmin) {
        tasks.push(
          api<AdminRelayDTO[]>("/api/admin/relays", { signal }),
          api<AdminSessionDTO[]>("/api/admin/sessions", { signal }),
        );
      }
      const results = await Promise.allSettled(tasks);
      if (signal?.aborted) return;

      const statsRes = results[0];
      if (statsRes.status === "fulfilled") {
        const next = statsRes.value as RtvStats;
        setStats(next);
        setLoadError(null);
        if (opts?.recordSample !== false) {
          const list = next.relays ?? [];
          const mbpsOut = list.reduce((acc, r) => acc + (r.stats?.mbpsOut ?? 0), 0);
          const sess = list.reduce((acc, r) => acc + (r.stats?.sessions ?? 0), 0);
          setHistory((prev) => [
            ...prev.slice(-(MAX_HISTORY - 1)),
            { ts: Date.now(), mbpsOut, sessions: sess },
          ]);
        }
      } else {
        const err = statsRes.reason;
        setLoadError(
          err instanceof APIError
            ? { code: err.code, message: err.message }
            : { message: err instanceof Error ? err.message : "Failed to load RTV relay stats." },
        );
      }

      if (!isAdmin) return;

      const relaysRes = results[1];
      if (relaysRes.status === "fulfilled") {
        setAdminRelays(relaysRes.value as AdminRelayDTO[]);
        setRelaysError(null);
      } else {
        const err = relaysRes.reason;
        setRelaysError(err instanceof Error ? err.message : "failed to load relay inventory");
      }

      const sessionsRes = results[2];
      if (sessionsRes.status === "fulfilled") {
        setSessions(sessionsRes.value as AdminSessionDTO[]);
        setSessionsError(null);
      } else {
        const err = sessionsRes.reason;
        setSessionsError(err instanceof Error ? err.message : "failed to load active sessions");
      }
    },
    [isAdmin],
  );

  usePolling((signal) => fetchAll({ signal, recordSample: true }), REFRESH_MS, isAdmin);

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
      await fetchAll({ recordSample: false });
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
      await fetchAll({ recordSample: false });
    } catch (err) {
      setSessionsError(err instanceof Error ? err.message : "failed to kill session");
    } finally {
      setKillBusyId(null);
    }
  }

  const relays = useMemo(() => stats?.relays ?? [], [stats]);
  const hosts = stats?.hosts ?? [];

  const summary = useMemo(() => {
    const activeRelays = relays.filter((r) => r.status === "active" && r.online).length;
    const totalSessions = sessions ? sessions.length : relays.reduce((a, r) => a + (r.stats?.sessions ?? 0), 0);
    const totalViewers = relays.reduce((a, r) => a + (r.stats?.viewers ?? 0), 0);
    const totalMbps = relays.reduce((a, r) => a + (r.stats?.mbpsOut ?? 0), 0);
    const totalFails = relays.reduce((a, r) => a + (r.probeFails ?? 0), 0);
    const regions = [...new Set(relays.map((r) => r.region).filter(Boolean))].join(" · ");
    return { activeRelays, totalSessions, totalViewers, totalMbps, totalFails, regions };
  }, [relays, sessions]);

  const chartSvg = useMemo(() => {
    const W = 900;
    const H = 160;
    const vals = history.map((p) => (metric === "throughput" ? p.mbpsOut : p.sessions));
    const series = vals.length >= 2 ? vals : [vals[0] ?? 0, vals[0] ?? 0];
    const maxVal = Math.max(metric === "throughput" ? 10 : 4, ...series) * 1.2;
    const pts = series.map((v, i) => {
      const x = (i / Math.max(1, series.length - 1)) * W;
      const y = H - 14 - (v / maxVal) * (H - 30);
      return [Math.round(x * 10) / 10, Math.round(y * 10) / 10] as const;
    });
    const linePath = pts.map(([x, y], i) => `${i === 0 ? "M" : "L"}${x} ${y}`).join(" ");
    const areaPath = `${linePath} L${W} ${H} L0 ${H} Z`;
    const lastPt = pts[pts.length - 1];
    return { W, H, linePath, areaPath, lastPt };
  }, [history, metric]);

  if (loadError && !stats) {
    if (loadError.code === "FORBIDDEN") {
      return <AdminForbidden title="Monitor" />;
    }
    return (
      <div className="page-stack">
        <h1>Monitor</h1>
        <div className="card" style={{ display: "flex", alignItems: "center", justifyContent: "space-between", gap: 12 }}>
          <span className="dim">{loadError.message || "Failed to load RTV relay stats."}</span>
          <button type="button" className="small" onClick={() => void fetchAll({ recordSample: false })}>
            Retry
          </button>
        </div>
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

  return (
    <div className="page-stack">
      <div className="page-head">
        <div className="page-head-left">
          <h1>Monitor</h1>
          <span className="page-sub">
            {stats.enabled === false
              ? "Relay-only mode (embedded relay disabled)"
              : `Embedded relay uptime ${stats.uptimeSec ?? 0}s`}
          </span>
        </div>
        <div className="page-actions">
          <span className="badge badge-online">
            {summary.activeRelays} relay{summary.activeRelays === 1 ? "" : "s"} active
          </span>
          <button type="button" className="small" onClick={() => void fetchAll({ recordSample: false })}>
            Refresh
          </button>
        </div>
      </div>

      {/* 4-Up Kanu Micro-Bar KPI Strip */}
      <div className="kpi-grid">
        <KpiCard
          label="Active relays"
          value={summary.activeRelays}
          unit={`of ${relays.length}`}
          footnote={summary.regions || "No external relay regions"}
          tone="ok"
          ratio={relays.length > 0 ? summary.activeRelays / relays.length : 0}
        />
        <KpiCard
          label="Live sessions"
          value={summary.totalSessions}
          unit="routed"
          footnote={`${summary.totalViewers} active desktop viewer${summary.totalViewers === 1 ? "" : "s"}`}
          tone="info"
          ratio={Math.min(1, summary.totalSessions / 12)}
        />
        <KpiCard
          label="Total egress"
          value={summary.totalMbps.toFixed(1)}
          unit="Mbps"
          footnote="Real-time fan-out across relay pool"
          tone="cyan"
          ratio={Math.min(1, summary.totalMbps / 100)}
        />
        <KpiCard
          label="Probe health"
          value={summary.totalFails === 0 ? "100%" : `${summary.totalFails} fails`}
          unit={summary.totalFails === 0 ? "healthy" : "probe"}
          footnote="10s live heartbeat & health probes"
          footTone={summary.totalFails > 0 ? "danger" : "ok"}
          tone={summary.totalFails > 0 ? "warn" : "violet"}
          ratio={summary.totalFails === 0 ? 1 : 0.45}
        />
      </div>

      {/* Live Telemetry Area Chart */}
      <section className="card">
        <div className="download-card-head">
          <div>
            <h2 style={{ marginBottom: 4 }}>Relay telemetry (live window)</h2>
            <div className="telemetry-legend">
              <span className="legend-item">
                <span className="legend-dot" style={{ background: "var(--chart-line)" }} />
                Egress <strong className="mono">{summary.totalMbps.toFixed(1)} Mbps</strong>
              </span>
              <span className="legend-item">
                <span className="legend-dot" style={{ background: "var(--status-info)" }} />
                Sessions <strong className="mono">{summary.totalSessions}</strong>
              </span>
              <span className="legend-item muted">
                Samples: <span className="mono">{history.length}/{MAX_HISTORY}</span>
              </span>
            </div>
          </div>

          <div className="seg-tabs" role="tablist">
            <button
              type="button"
              role="tab"
              aria-selected={metric === "throughput"}
              className={metric === "throughput" ? "active" : ""}
              onClick={() => setMetric("throughput")}
            >
              Throughput
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={metric === "sessions"}
              className={metric === "sessions" ? "active" : ""}
              onClick={() => setMetric("sessions")}
            >
              Sessions
            </button>
          </div>
        </div>

        <div className="telemetry-chart-wrap">
          <svg
            className="telemetry-chart-svg"
            viewBox={`0 0 ${chartSvg.W} ${chartSvg.H}`}
            preserveAspectRatio="none"
            aria-label="Relay live telemetry trend"
          >
            <defs>
              <linearGradient id="xncTelemetryGrad" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stopColor="#24E5D6" stopOpacity="0.36" />
                <stop offset="55%" stopColor="#34D399" stopOpacity="0.14" />
                <stop offset="100%" stopColor="#34D399" stopOpacity="0.01" />
              </linearGradient>
              <linearGradient id="xncTelemetryStroke" x1="0" y1="0" x2="1" y2="0">
                <stop offset="0%" stopColor="#24E5D6" />
                <stop offset="50%" stopColor="#34D399" />
                <stop offset="100%" stopColor="#7C5CFF" />
              </linearGradient>
              <filter id="xncLineGlow" x="-4%" y="-20%" width="108%" height="140%">
                <feGaussianBlur stdDeviation="2.5" result="blur" />
                <feMerge>
                  <feMergeNode in="blur" />
                  <feMergeNode in="SourceGraphic" />
                </feMerge>
              </filter>
            </defs>
            <line x1="0" y1="30" x2={chartSvg.W} y2="30" stroke="#22252B" strokeDasharray="3 4" />
            <line x1="0" y1="76" x2={chartSvg.W} y2="76" stroke="#22252B" strokeDasharray="3 4" />
            <line x1="0" y1="122" x2={chartSvg.W} y2="122" stroke="#22252B" strokeDasharray="3 4" />
            <path d={chartSvg.areaPath} fill="url(#xncTelemetryGrad)" />
            <path
              d={chartSvg.linePath}
              fill="none"
              stroke="url(#xncTelemetryStroke)"
              strokeWidth="2.2"
              strokeLinecap="round"
              strokeLinejoin="round"
              filter="url(#xncLineGlow)"
            />
            {chartSvg.lastPt && (
              <>
                <circle cx={chartSvg.lastPt[0]} cy={chartSvg.lastPt[1]} r="7" fill="#34D399" fillOpacity="0.22" />
                <circle cx={chartSvg.lastPt[0]} cy={chartSvg.lastPt[1]} r="3.5" fill="#34D399" />
              </>
            )}
          </svg>
        </div>
      </section>

      {/* Split Bento: Relay Pool + Active Sessions */}
      <div className={isAdmin ? "split-2" : ""}>
        <section className="card flush">
          <div className="download-card-head" style={{ padding: "16px 18px 12px" }}>
            <h2>Relay pool (live)</h2>
            <span className="tag mono">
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
                  <th>Out</th>
                  <th>Fails</th>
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
                    <td className="mono dim">{(r.stats?.mbpsOut ?? 0).toFixed(1)} Mbps</td>
                    <td className="mono">{r.probeFails}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>

        {isAdmin && (
          <section className="card flush">
            <div className="download-card-head" style={{ padding: "16px 18px 12px" }}>
              <h2>Active sessions</h2>
              <span className="tag tag-info mono">
                {sessions ? `${sessions.length} active` : "Loading…"}
              </span>
            </div>
            {sessionsError && (
              <div className="form-error" role="alert" style={{ margin: "0 16px 10px" }}>
                {sessionsError}
              </div>
            )}
            {sessionNotice && (
              <div className="notice" role="status" style={{ margin: "0 16px 10px" }}>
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
                      <th style={{ textAlign: "right" }}>Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {sessions.map((s) => {
                      const busy = killBusyId === s.id;
                      const confirming = killConfirmId === s.id;
                      return (
                        <tr key={s.id}>
                          <td>
                            <span className="tag tag-violet mono">{s.kind}</span>
                          </td>
                          <td>
                            <Link to={`/nodes/${s.node_id}`}>
                              {s.node_name || s.node_id.slice(0, 8)}
                            </Link>
                          </td>
                          <td className="dim mono">{s.user_email || s.user_id.slice(0, 8)}</td>
                          <td>
                            <span className="tag">{s.relay_routed ? "relay" : "direct"}</span>
                          </td>
                          <td className="cell-actions">
                            {confirming ? (
                              <>
                                <button
                                  type="button"
                                  className="ghost small"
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
                                  {busy ? "Killing…" : "Confirm"}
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
      </div>

      {/* Admin: Relay Registry & Lifecycle */}
      {isAdmin && (
        <section className="card flush">
          <div className="download-card-head" style={{ padding: "16px 18px 12px" }}>
            <h2>Relay registry &amp; lifecycle</h2>
            <span className="tag mono">
              {adminRelays ? `${adminRelays.length} registered` : "Loading…"}
            </span>
          </div>
          {relaysError && (
            <div className="form-error" role="alert" style={{ margin: "0 18px 10px" }}>
              {relaysError}
            </div>
          )}
          {relayNotice && (
            <div className="notice" role="status" style={{ margin: "0 18px 10px" }}>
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
                    <th style={{ textAlign: "right" }}>Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {adminRelays.map((r) => {
                    const busy = relayBusyId === r.id;
                    const epSummary =
                      r.endpoints && r.endpoints.length > 0
                        ? r.endpoints.map((ep) => `${ep.transport}:${ep.host}:${ep.port}`).join(", ")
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
                        <td className="mono muted meta-summary" title={epSummary}>
                          {epSummary}
                        </td>
                        <td>
                          <span className={`badge ${relayBadgeClass(r.status)}`}>{r.status}</span>
                        </td>
                        <td className="mono muted" title={r.lastSeenAt}>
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

      {isAdmin && stats.enabled !== false && (
        <section className="card flush">
          <div className="download-card-head" style={{ padding: "16px 18px 12px" }}>
            <h2>Embedded relay hosts (relay-0)</h2>
            <span className="tag mono">uptime {stats.uptimeSec ?? 0}s</span>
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
                    <td className="dim mono">{new Date(h.connectedSince).toLocaleTimeString()}</td>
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
    </div>
  );
}
