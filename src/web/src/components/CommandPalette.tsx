import { useEffect, useMemo, useState } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import { useAuth } from "../useAuth";
import type { ClusterDTO, NodeDTO } from "../types";
import { SearchIcon } from "./Icons";

interface PaletteItem {
  id: string;
  group: "Nodes" | "Clusters" | "Navigation";
  title: string;
  subtitle: string;
  node?: NodeDTO;
  onSelect: () => void;
}

/**
 * 全局 ⌘K / Ctrl+K 命令面板：即时搜索节点、集群与页面入口，
 * 支持键盘上下切换、Enter 直达详情，以及对在线节点一键开 Terminal / Live Desktop。
 */
export default function CommandPalette({
  onClose,
}: {
  onClose: () => void;
}) {
  const { user } = useAuth();
  const isAdmin = user?.is_admin === true;
  const navigate = useNavigate();

  const [query, setQuery] = useState("");
  const [nodes, setNodes] = useState<NodeDTO[]>([]);
  const [clusters, setClusters] = useState<ClusterDTO[]>([]);
  const [activeIdx, setActiveIdx] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    void Promise.all([
      api<NodeDTO[]>("/api/nodes", { signal: ac.signal }).catch(() => [] as NodeDTO[]),
      api<ClusterDTO[]>("/api/clusters", { signal: ac.signal }).catch(() => [] as ClusterDTO[]),
    ]).then(([ns, cs]) => {
      if (ac.signal.aborted) return;
      setNodes(ns);
      setClusters(cs);
    });
    return () => {
      ac.abort();
    };
  }, []);

  const items = useMemo<PaletteItem[]>(() => {
    const q = query.trim().toLowerCase();
    const go = (to: string) => {
      onClose();
      navigate(to);
    };

    const nodeItems: PaletteItem[] = nodes
      .filter(
        (n) =>
          !q ||
          n.name.toLowerCase().includes(q) ||
          n.hostname.toLowerCase().includes(q) ||
          n.cluster.toLowerCase().includes(q),
      )
      .slice(0, 8)
      .map((n) => ({
        id: `node-${n.id}`,
        group: "Nodes",
        title: n.name,
        subtitle: `${n.cluster} · ${n.platform === "linux" ? "Linux" : "Windows"} · ${n.status} · ${n.agent_version}`,
        node: n,
        onSelect: () => go(`/nodes/${n.id}`),
      }));

    const clusterItems: PaletteItem[] = clusters
      .filter((c) => !q || c.name.toLowerCase().includes(q))
      .slice(0, 4)
      .map((c) => ({
        id: `cluster-${c.id}`,
        group: "Clusters",
        title: c.name,
        subtitle: `${c.role ?? "member"} · ${c.nodeCount ?? 0} nodes · ${c.memberCount ?? 0} members`,
        onSelect: () => go(`/nodes?cluster=${encodeURIComponent(c.name)}`),
      }));

    const navCandidates: Array<[string, string, string]> = [
      ["Nodes Fleet", "View all Windows & Linux nodes", "/nodes"],
      ["Clusters", "Manage clusters and RBAC members", "/clusters"],
      ["Monitor", "Relay pool telemetry & active sessions", "/monitor"],
      ["Download Installer", "Windows setup.exe & Linux install.sh", "/download"],
      ["Profile & Security", "Account display name, password & tokens", "/profile"],
      ...(isAdmin
        ? ([
            ["Users (Admin)", "Create and manage console accounts", "/users"],
            ["Audit Log (Admin)", "Security & session event trail", "/audit"],
            ["Releases (Admin)", "Fleet rollout & version pinning", "/releases"],
          ] as Array<[string, string, string]>)
        : []),
    ];

    const navItems: PaletteItem[] = navCandidates
      .filter(
        ([t, s]) =>
          !q || t.toLowerCase().includes(q) || s.toLowerCase().includes(q),
      )
      .map(([t, s, to]) => ({
        id: `nav-${to}`,
        group: "Navigation",
        title: t,
        subtitle: s,
        onSelect: () => go(to),
      }));

    return [...nodeItems, ...clusterItems, ...navItems];
  }, [nodes, clusters, query, isAdmin, navigate, onClose]);

  const safeIdx = items.length > 0 ? Math.min(activeIdx, items.length - 1) : 0;

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        onClose();
      } else if (e.key === "ArrowDown") {
        e.preventDefault();
        setActiveIdx((i) => (items.length ? (i + 1) % items.length : 0));
      } else if (e.key === "ArrowUp") {
        e.preventDefault();
        setActiveIdx((i) => (items.length ? (i - 1 + items.length) % items.length : 0));
      } else if (e.key === "Enter" && items[safeIdx]) {
        e.preventDefault();
        items[safeIdx].onSelect();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [items, safeIdx, onClose]);

  let lastGroup: string | null = null;

  return (
    <div className="cmdk-overlay" onClick={onClose}>
      <div
        className="cmdk-card"
        role="dialog"
        aria-modal="true"
        aria-label="Command palette"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="cmdk-input-row">
          <SearchIcon />
          <input
            type="search"
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setActiveIdx(0);
            }}
            placeholder="Jump to node, cluster, or page…"
            aria-label="Search XNC"
          />
          <span className="kbd-hint">ESC</span>
        </div>

        <div className="cmdk-list">
          {items.length === 0 ? (
            <div className="empty">No matching nodes or pages.</div>
          ) : (
            items.map((item, idx) => {
              const showGroup = item.group !== lastGroup;
              lastGroup = item.group;
              return (
                <div key={item.id}>
                  {showGroup && <div className="cmdk-group-label">{item.group}</div>}
                  <div
                    className={`cmdk-item${idx === safeIdx ? " active" : ""}`}
                    onMouseEnter={() => setActiveIdx(idx)}
                    onClick={item.onSelect}
                  >
                    <div className="cmdk-item-meta">
                      <span className="cmdk-item-title">{item.title}</span>
                      <span className="cmdk-item-sub">{item.subtitle}</span>
                    </div>
                    {item.node && item.node.status === "online" && (
                      <div
                        className="row-actions"
                        onClick={(e) => e.stopPropagation()}
                      >
                        <button
                          type="button"
                          className="ghost small"
                          onClick={() => {
                            onClose();
                            navigate(`/terminal/${item.node!.id}`);
                          }}
                        >
                          Terminal
                        </button>
                        {item.node.platform !== "linux" && (
                          <button
                            type="button"
                            className="violet small"
                            onClick={() => {
                              onClose();
                              navigate(`/desktop/${item.node!.id}`);
                            }}
                          >
                            Desktop
                          </button>
                        )}
                      </div>
                    )}
                  </div>
                </div>
              );
            })
          )}
        </div>

        <div className="cmdk-foot">
          <span>↑↓ Navigate · Enter Open</span>
          <span className="mono">⌘K / Ctrl+K</span>
        </div>
      </div>
    </div>
  );
}
