import { useCallback, useEffect, useMemo, useState, type FormEvent } from "react";
import { api, APIError } from "../api";
import AdminForbidden from "../components/AdminForbidden";
import Drawer from "../components/Drawer";
import KpiCard from "../components/KpiCard";
import Modal from "../components/Modal";
import { formatRelativeTime } from "../reltime";
import type { UserDTO } from "../types";

function lastLogin(iso: string | null | undefined): string {
  return iso ? formatRelativeTime(iso) : "never";
}

function initialsOf(name?: string, email?: string): string {
  const src = (name || email || "U").trim();
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

export default function Users() {
  const [users, setUsers] = useState<UserDTO[] | null>(null);
  const [loadedAt, setLoadedAt] = useState<number>(0);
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

  const [targetId, setTargetId] = useState<string | null>(null);
  const [nameValue, setNameValue] = useState("");
  const [pwdValue, setPwdValue] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [dialogBusy, setDialogBusy] = useState(false);
  const [dialogError, setDialogError] = useState<string | null>(null);
  const [dialogNotice, setDialogNotice] = useState<string | null>(null);

  const load = useCallback(async (signal?: AbortSignal) => {
    try {
      const data = await api<UserDTO[]>("/api/users", { signal });
      if (signal?.aborted) return;
      setUsers(data);
      setLoadedAt(Date.now());
      setError(null);
    } catch (err) {
      if (signal?.aborted) return;
      if (err instanceof APIError && err.code === "FORBIDDEN") setForbidden(true);
      else setError(err instanceof Error ? err.message : "failed to load users");
    }
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    const init = window.setTimeout(() => void load(ac.signal), 0);
    return () => {
      ac.abort();
      window.clearTimeout(init);
    };
  }, [load]);

  const usersList = useMemo(() => users ?? [], [users]);
  const target = useMemo(
    () => (targetId ? (usersList.find((u) => u.id === targetId) ?? null) : null),
    [targetId, usersList],
  );
  const q = query.trim().toLowerCase();
  const filtered = useMemo(
    () =>
      q
        ? usersList.filter(
            (u) =>
              u.email.toLowerCase().includes(q) || u.display_name.toLowerCase().includes(q),
          )
        : usersList,
    [q, usersList],
  );

  const stats = useMemo(() => {
    const total = usersList.length;
    const admins = usersList.filter((u) => u.is_admin).length;
    const active24h = usersList.filter(
      (u) => u.last_login_at && loadedAt - Date.parse(u.last_login_at) < 86_400_000,
    ).length;
    const neverLogged = usersList.filter((u) => !u.last_login_at).length;
    return { total, admins, active24h, neverLogged };
  }, [usersList, loadedAt]);

  function openManage(u: UserDTO) {
    setTargetId(u.id);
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
      setTargetId(null);
      await load();
    } catch (err) {
      setDialogError(err instanceof Error ? err.message : "failed to delete user");
      setConfirmDelete(false);
    } finally {
      setDialogBusy(false);
    }
  }

  if (forbidden) {
    return <AdminForbidden title="Users" />;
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
        <Drawer title={`Manage · ${target.display_name || target.email}`} onClose={() => setTargetId(null)}>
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
              await patch({ display_name: nameValue }, "Display name saved");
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
                await patch(
                  { is_admin: !target.is_admin },
                  target.is_admin ? "Admin access revoked" : "Admin access granted",
                );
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
                setTargetId(null);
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
