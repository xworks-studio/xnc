import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { api, APIError } from "../api";
import Drawer from "../components/Drawer";
import KpiCard from "../components/KpiCard";
import Modal from "../components/Modal";
import type { UserDTO } from "../types";

function lastLogin(iso: string | null | undefined): string {
  if (!iso) return "never";
  const ms = Date.now() - Date.parse(iso);
  if (Number.isNaN(ms)) return "never";
  if (ms < 60_000) return `${Math.max(1, Math.floor(ms / 1000))}s ago`;
  if (ms < 3_600_000) return `${Math.floor(ms / 60_000)}m ago`;
  if (ms < 86_400_000) return `${Math.floor(ms / 3_600_000)}h ago`;
  return new Date(iso).toLocaleString();
}

function initialsOf(name?: string, email?: string): string {
  const src = (name || email || "U").trim();
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

/**
 * Users 管理（Obsidian 重构版）：4 列微柱状概览条 + 头像首字母高密度表 + 右侧滑出 Manage Drawer。
 */
export default function Users() {
  const [users, setUsers] = useState<UserDTO[] | null>(null);
  const [forbidden, setForbidden] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [query, setQuery] = useState("");

  const [createOpen, setCreateOpen] = useState(false);
  const [email, setEmail] = useState("");
  const [displayName, setDisplayName] = useState("");
  const [password, setPassword] = useState("");
  const [createBusy, setCreateBusy] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const [target, setTarget] = useState<UserDTO | null>(null);
  const [nameValue, setNameValue] = useState("");
  const [pwdValue, setPwdValue] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [dialogBusy, setDialogBusy] = useState(false);
  const [dialogError, setDialogError] = useState<string | null>(null);
  const [dialogNotice, setDialogNotice] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      setUsers(await api<UserDTO[]>("/api/users"));
      setError(null);
    } catch (err) {
      if (err instanceof APIError && err.code === "FORBIDDEN") setForbidden(true);
      else setError(err instanceof Error ? err.message : "failed to load users");
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const usersList = users ?? [];
  const q = query.trim().toLowerCase();
  const filtered = q
    ? usersList.filter(
        (u) =>
          u.email.toLowerCase().includes(q) || u.display_name.toLowerCase().includes(q),
      )
    : usersList;

  const stats = useMemo(() => {
    const total = usersList.length;
    const admins = usersList.filter((u) => u.is_admin).length;
    const now = Date.now();
    const active24h = usersList.filter(
      (u) => u.last_login_at && now - Date.parse(u.last_login_at) < 86_400_000,
    ).length;
    const neverLogged = usersList.filter((u) => !u.last_login_at).length;
    return { total, admins, active24h, neverLogged };
  }, [usersList]);

  function openManage(u: UserDTO) {
    setTarget(u);
    setNameValue(u.display_name);
    setPwdValue("");
    setConfirmDelete(false);
    setDialogError(null);
    setDialogNotice(null);
  }

  async function onCreateUser(e: FormEvent) {
    e.preventDefault();
    setCreateBusy(true);
    setCreateError(null);
    try {
      const created = await api<UserDTO>("/api/users", {
        method: "POST",
        body: JSON.stringify({ email, display_name: displayName, password }),
      });
      setNotice(`User ${created.email} created (personal default cluster ready)`);
      setCreateOpen(false);
      setEmail("");
      setDisplayName("");
      setPassword("");
      await load();
    } catch (err) {
      setCreateError(err instanceof Error ? err.message : "failed to create user");
    } finally {
      setCreateBusy(false);
    }
  }

  async function patch(body: Record<string, unknown>, okNotice: string) {
    if (!target) return false;
    setDialogBusy(true);
    setDialogError(null);
    setDialogNotice(null);
    try {
      await api(`/api/users/${target.id}`, {
        method: "PATCH",
        body: JSON.stringify(body),
      });
      setDialogNotice(okNotice);
      await load();
      return true;
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "request failed");
      return false;
    } finally {
      setDialogBusy(false);
    }
  }

  async function onRevokeSessions() {
    if (!target) return;
    setDialogBusy(true);
    setDialogError(null);
    setDialogNotice(null);
    try {
      await api<void>(`/api/users/${target.id}/revoke-sessions`, { method: "POST" });
      setDialogNotice("All active sessions revoked");
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to revoke sessions");
    } finally {
      setDialogBusy(false);
    }
  }

  async function onDeleteUser() {
    if (!target) return;
    setDialogBusy(true);
    setDialogError(null);
    try {
      await api(`/api/users/${target.id}`, { method: "DELETE" });
      setNotice(`User ${target.email} deleted`);
      setTarget(null);
      await load();
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to delete user");
      setConfirmDelete(false);
    } finally {
      setDialogBusy(false);
    }
  }

  if (forbidden) {
    return (
      <div className="page-stack">
        <h1>Users</h1>
        <div className="card">
          <p className="dim" style={{ margin: 0 }}>
            Admin access required.
          </p>
        </div>
      </div>
    );
  }

  return (
    <div className="page-stack">
      <div className="page-head">
        <div className="page-head-left">
          <h1>Users</h1>
          <span className="page-sub">
            {users ? `${stats.total} account${stats.total === 1 ? "" : "s"} · ${stats.admins} platform admin${stats.admins === 1 ? "" : "s"}` : "Loading…"}
          </span>
        </div>
        <div className="page-actions">
          <input
            className="search-box"
            type="search"
            placeholder="Search users…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            aria-label="Search users"
          />
          <button
            type="button"
            onClick={() => {
              setCreateOpen(true);
              setCreateError(null);
            }}
          >
            + New user
          </button>
        </div>
      </div>

      {users && (
        <div className="kpi-grid">
          <KpiCard
            label="Total users"
            value={stats.total}
            footnote="Personal cluster auto-provisioned"
            tone="cyan"
            ratio={Math.min(1, stats.total / Math.max(1, stats.total))}
          />
          <KpiCard
            label="Platform admins"
            value={stats.admins}
            footnote="Explicit users.is_admin grant"
            tone="violet"
            ratio={stats.total > 0 ? stats.admins / stats.total : 0}
          />
          <KpiCard
            label="Active last 24h"
            value={stats.active24h}
            footnote="Web console & xnc CLI logins"
            tone="ok"
            ratio={stats.total > 0 ? stats.active24h / stats.total : 0}
          />
          <KpiCard
            label="Never signed in"
            value={stats.neverLogged}
            footnote="Awaiting initial authentication"
            footTone={stats.neverLogged > 0 ? "warn" : undefined}
            tone="warn"
            ratio={stats.total > 0 ? stats.neverLogged / stats.total : 0}
          />
        </div>
      )}

      {error && <div className="form-error" role="alert">{error}</div>}
      {notice && <div className="notice" role="status">{notice}</div>}

      {users && (
        <div className="card flush">
          <table>
            <thead>
              <tr>
                <th>Display name</th>
                <th>Email</th>
                <th>Role</th>
                <th>Last login</th>
                <th style={{ textAlign: "right" }}>Action</th>
              </tr>
            </thead>
            <tbody>
              {filtered.map((u) => (
                <tr key={u.id} className={target?.id === u.id ? "row-selected" : ""}>
                  <td>
                    <span className="user-cell">
                      <span className={`avatar-dot ${u.is_admin ? "violet" : "muted"}`}>
                        {initialsOf(u.display_name, u.email)}
                      </span>
                      <span className="user-email">{u.display_name || "—"}</span>
                    </span>
                  </td>
                  <td className="mono dim">{u.email}</td>
                  <td>
                    {u.is_admin ? (
                      <span className="tag tag-admin">platform admin</span>
                    ) : (
                      <span className="tag">member</span>
                    )}
                  </td>
                  <td className="mono muted" title={u.last_login_at ?? undefined}>
                    {lastLogin(u.last_login_at)}
                  </td>
                  <td className="cell-actions">
                    <button
                      type="button"
                      className="secondary small"
                      onClick={() => openManage(u)}
                    >
                      Manage…
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          {filtered.length === 0 && (
            <div className="empty">{query ? "No user matches your search." : "No users."}</div>
          )}
        </div>
      )}

      {createOpen && (
        <Modal title="New user" onClose={() => setCreateOpen(false)}>
          <form className="form-stack" onSubmit={onCreateUser} style={{ maxWidth: "none" }}>
            <label>
              Email
              <input
                type="email"
                value={email}
                onChange={(e) => setEmail(e.target.value)}
                autoFocus
                autoComplete="off"
                required
              />
            </label>
            <label>
              Display name
              <input
                type="text"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                autoComplete="off"
              />
            </label>
            <label>
              Password
              <input
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoComplete="new-password"
                required
              />
            </label>
            <p className="muted" style={{ margin: 0, fontSize: 12 }}>
              A personal default cluster is created automatically.
            </p>
            {createError && <div className="form-error" role="alert">{createError}</div>}
            <div className="modal-foot">
              <button type="button" className="secondary" onClick={() => setCreateOpen(false)}>
                Cancel
              </button>
              <button type="submit" disabled={createBusy}>
                {createBusy ? "Creating…" : "Create user"}
              </button>
            </div>
          </form>
        </Modal>
      )}

      {target && (
        <Drawer title={`Manage · ${target.display_name || target.email}`} onClose={() => setTarget(null)}>
          <div className="manage-head">
            <span className={`avatar-dot ${target.is_admin ? "violet" : "cyan"}`}>
              {initialsOf(target.display_name, target.email)}
            </span>
            <span className="user-email">{target.display_name || target.email}</span>
            <span className="mono muted">{target.email}</span>
            {target.is_admin && <span className="tag tag-admin">admin</span>}
          </div>

          <form
            className="manage-section"
            onSubmit={async (e) => {
              e.preventDefault();
              const ok = await patch({ display_name: nameValue }, "Display name saved");
              if (ok) setTarget({ ...target, display_name: nameValue });
            }}
          >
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
              <div className="user-email">Platform admin</div>
              <div className="muted" style={{ fontSize: 12 }}>
                {target.is_admin ? "Grants full console & relay access" : "Standard member access"}
              </div>
            </div>
            <button
              type="button"
              className="secondary small"
              disabled={dialogBusy}
              onClick={async () => {
                const ok = await patch(
                  { is_admin: !target.is_admin },
                  target.is_admin ? "Admin access revoked" : "Admin access granted",
                );
                if (ok) setTarget({ ...target, is_admin: !target.is_admin });
              }}
            >
              {target.is_admin ? "Revoke" : "Make admin"}
            </button>
          </div>

          <form
            className="manage-section"
            onSubmit={async (e) => {
              e.preventDefault();
              const ok = await patch({ password: pwdValue }, "Password reset (next login)");
              if (ok) {
                setPwdValue("");
                setTarget(null);
              }
            }}
          >
            <label>
              Reset password
              <input
                type="password"
                value={pwdValue}
                onChange={(e) => setPwdValue(e.target.value)}
                placeholder="New password"
                autoComplete="new-password"
                required
              />
            </label>
            <button type="submit" className="secondary" disabled={dialogBusy || !pwdValue}>
              Reset
            </button>
          </form>

          <div className="manage-card-row">
            <div>
              <div className="user-email">Active sessions</div>
              <div className="muted" style={{ fontSize: 12 }}>
                Invalidate all web &amp; CLI JWT tokens
              </div>
            </div>
            <button
              type="button"
              className="secondary small"
              disabled={dialogBusy}
              onClick={() => void onRevokeSessions()}
            >
              Revoke sessions
            </button>
          </div>

          <div className="manage-danger">
            <div className="manage-line">
              <div>
                <div style={{ color: "var(--status-danger)", fontWeight: 500 }}>Delete user</div>
                <div className="dim" style={{ fontSize: 12 }}>
                  Their clusters must contain zero nodes.
                </div>
              </div>
              {confirmDelete ? (
                <button
                  type="button"
                  className="danger small"
                  disabled={dialogBusy}
                  onClick={() => void onDeleteUser()}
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

          {dialogError && <div className="form-error" role="alert">{dialogError}</div>}
          {dialogNotice && <div className="notice" role="status">{dialogNotice}</div>}
        </Drawer>
      )}
    </div>
  );
}
