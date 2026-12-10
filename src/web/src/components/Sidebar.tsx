import { useEffect, useState } from "react";
import { Link, NavLink, useNavigate } from "react-router-dom";
import { useAuth } from "../auth";

/**
 * 侧栏导航：普通成员可见 Nodes / Clusters / Monitor / Download；
 * 仅平台管理员（user.is_admin === true，经 /api/auth/me 同步）展示
 * Users / Audit / Releases，消除"点进去才吃 403"的意外体验。
 */
export default function Sidebar() {
  const { user, logout } = useAuth();
  const navigate = useNavigate();
  const [serverVersion, setServerVersion] = useState<string | null>(null);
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

  function onLogout() {
    logout();
    navigate("/login");
  }

  return (
    <aside className="sidebar">
      <div className="brand">XNC</div>
      <nav>
        <NavLink to="/nodes">Nodes</NavLink>
        <NavLink to="/clusters">Clusters</NavLink>
        <NavLink to="/monitor">Monitor</NavLink>
        <NavLink to="/download">Download</NavLink>
        {isAdmin && (
          <>
            <div className="nav-section">Admin</div>
            <NavLink to="/users">Users</NavLink>
            <NavLink to="/audit">Audit</NavLink>
            <NavLink to="/releases">Releases</NavLink>
          </>
        )}
      </nav>
      <div className="side-foot">
        {serverVersion && <div className="dim server-version">server v{serverVersion}</div>}
        {user && (
          <Link className="email" to="/profile" title={user.email}>
            {user.email}
          </Link>
        )}
        <button type="button" className="secondary" onClick={onLogout}>
          Sign out
        </button>
      </div>
    </aside>
  );
}
