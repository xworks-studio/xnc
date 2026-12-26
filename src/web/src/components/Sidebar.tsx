import { useEffect, useState } from "react";
import { Link, NavLink, useNavigate } from "react-router-dom";
import { useAuth } from "../useAuth";
import {
  AuditIcon,
  BrandMark,
  ClustersIcon,
  CollapseIcon,
  DownloadIcon,
  MonitorIcon,
  NodesIcon,
  ReleasesIcon,
  SearchIcon,
  UsersIcon,
} from "./Icons";

const COLLAPSE_KEY = "xnc_sidebar_collapsed";

function initialsOf(displayName?: string, email?: string): string {
  const src = (displayName || email || "XN").trim();
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

/**
 * 双态可折叠 Obsidian 侧栏导航：
 * - 普通成员可见 Nodes / Clusters / Monitor / Download；
 * - 仅平台管理员（user.is_admin === true）展示 Manage 组（Users / Audit / Releases）；
 * - 支持 228px 展开 / 60px 图标窄轨切换，并内置 ⌘K 全局命令面板触发器。
 */
export default function Sidebar({ onOpenPalette }: { onOpenPalette?: () => void }) {
  const { user, logout } = useAuth();
  const navigate = useNavigate();
  const [serverVersion, setServerVersion] = useState<string | null>(null);
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    try {
      return localStorage.getItem(COLLAPSE_KEY) === "1";
    } catch {
      return false;
    }
  });
  const isAdmin = user?.is_admin === true;

  useEffect(() => {
    let cancelled = false;
    fetch("/api/health")
      .then(async (res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return (await res.json()) as { version: string };
      })
      .then((h) => {
        if (!cancelled) setServerVersion(h.version);
      })
      .catch(() => {
        /* 版本小字失败静默（设计 §3.2），不打扰导航 */
      });
    return () => {
      cancelled = true;
    };
  }, []);

  function toggleCollapsed() {
    setCollapsed((prev) => {
      const next = !prev;
      try {
        localStorage.setItem(COLLAPSE_KEY, next ? "1" : "0");
      } catch {
        /* ignore storage quota errors */
      }
      return next;
    });
  }

  function onLogout() {
    logout();
    navigate("/login");
  }

  return (
    <aside className={`sidebar${collapsed ? " collapsed" : ""}`}>
      <div className="sidebar-top">
        <div className="brand-wrap">
          <BrandMark size={28} />
          {!collapsed && <div className="brand">XNC</div>}
        </div>
        <button
          type="button"
          className="sidebar-collapse-btn"
          onClick={toggleCollapsed}
          title={collapsed ? "Expand sidebar" : "Collapse sidebar"}
          aria-label={collapsed ? "Expand sidebar" : "Collapse sidebar"}
        >
          <CollapseIcon />
        </button>
      </div>

      {onOpenPalette && (
        <button
          type="button"
          className="sidebar-search-btn"
          onClick={onOpenPalette}
          title="Search XNC (Ctrl+K / ⌘K)"
        >
          <span className="sidebar-search-left">
            <SearchIcon />
            {!collapsed && <span>Search XNC…</span>}
          </span>
          {!collapsed && <span className="kbd-hint">⌘K</span>}
        </button>
      )}

      <nav>
        <NavLink to="/nodes" title="Nodes">
          <span className="nav-item-main">
            <NodesIcon />
            {!collapsed && <span>Nodes</span>}
          </span>
        </NavLink>
        <NavLink to="/clusters" title="Clusters">
          <span className="nav-item-main">
            <ClustersIcon />
            {!collapsed && <span>Clusters</span>}
          </span>
        </NavLink>
        <NavLink to="/monitor" title="Monitor">
          <span className="nav-item-main">
            <MonitorIcon />
            {!collapsed && <span>Monitor</span>}
          </span>
          {!collapsed && <span className="nav-live-dot" aria-hidden="true" />}
        </NavLink>
        <NavLink to="/download" title="Download">
          <span className="nav-item-main">
            <DownloadIcon />
            {!collapsed && <span>Download</span>}
          </span>
        </NavLink>

        {isAdmin && (
          <>
            <div className="nav-section">Manage</div>
            <NavLink to="/users" title="Users">
              <span className="nav-item-main">
                <UsersIcon />
                {!collapsed && <span>Users</span>}
              </span>
            </NavLink>
            <NavLink to="/audit" title="Audit Log">
              <span className="nav-item-main">
                <AuditIcon />
                {!collapsed && <span>Audit Log</span>}
              </span>
            </NavLink>
            <NavLink to="/releases" title="Releases">
              <span className="nav-item-main">
                <ReleasesIcon />
                {!collapsed && <span>Releases</span>}
              </span>
            </NavLink>
          </>
        )}
      </nav>

      <div className="side-foot">
        {user && (
          <div className="side-user-row">
            <Link
              to="/profile"
              className="avatar-dot"
              title={`${user.email} — Profile & Security`}
            >
              {initialsOf(user.display_name, user.email)}
            </Link>
            {!collapsed && (
              <div className="side-user-meta">
                <Link className="email" to="/profile" title={user.email}>
                  {user.email}
                </Link>
                {serverVersion && (
                  <div className="dim server-version">server v{serverVersion}</div>
                )}
              </div>
            )}
          </div>
        )}
        {!user && serverVersion && !collapsed && (
          <div className="dim server-version">server v{serverVersion}</div>
        )}
        {!collapsed && (
          <button type="button" className="ghost small" onClick={onLogout}>
            Sign out
          </button>
        )}
      </div>
    </aside>
  );
}
