import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import { useAuth } from "../useAuth";
import Modal from "../components/Modal";
import type { UserDTO } from "../types";

function initialsOf(displayName?: string, email?: string): string {
  const src = (displayName || email || "XN").trim();
  const parts = src.split(/[\s@._-]+/).filter(Boolean);
  if (parts.length >= 2) return (parts[0][0] + parts[1][0]).toUpperCase();
  return src.slice(0, 2).toUpperCase();
}

/**
 * 个人信息与安全页（Obsidian 双栏重构版）：
 * 左侧 = Account 身份卡 + Sessions 危险区；右侧 = Change Password 卡 + CLI 会话速查卡。
 */
export default function Profile() {
  const { user, updateUser, logout } = useAuth();
  const navigate = useNavigate();
  const [displayName, setDisplayName] = useState(user?.display_name ?? "");
  const [savingName, setSavingName] = useState(false);
  const [nameNotice, setNameNotice] = useState("");
  const [nameError, setNameError] = useState("");

  const [currentPassword, setCurrentPassword] = useState("");
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [savingPw, setSavingPw] = useState(false);
  const [pwNotice, setPwNotice] = useState("");
  const [pwError, setPwError] = useState("");

  const [confirmRevoke, setConfirmRevoke] = useState(false);
  const [revoking, setRevoking] = useState(false);
  const [revokeError, setRevokeError] = useState("");

  async function saveProfile(e: FormEvent) {
    e.preventDefault();
    setSavingName(true);
    setNameNotice("");
    setNameError("");
    try {
      const res = await api<{ user: UserDTO }>("/api/auth/me", {
        method: "PATCH",
        body: JSON.stringify({ display_name: displayName }),
      });
      updateUser(res.user);
      setNameNotice("Saved");
    } catch (err) {
      setNameError(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingName(false);
    }
  }

  async function changePassword(e: FormEvent) {
    e.preventDefault();
    if (newPassword !== confirmPassword) {
      setPwError("new passwords do not match");
      setPwNotice("");
      return;
    }
    setSavingPw(true);
    setPwError("");
    setPwNotice("");
    try {
      await api("/api/auth/password", {
        method: "POST",
        on401: "throw",
        body: JSON.stringify({
          current_password: currentPassword,
          new_password: newPassword,
        }),
      });
      setPwNotice("Password updated");
      setCurrentPassword("");
      setNewPassword("");
      setConfirmPassword("");
    } catch (err) {
      setPwError(err instanceof Error ? err.message : String(err));
    } finally {
      setSavingPw(false);
    }
  }

  async function revokeAllSessions() {
    setRevoking(true);
    setRevokeError("");
    try {
      await api<void>("/api/auth/revoke-sessions", { method: "POST" });
      setConfirmRevoke(false);
      logout();
      navigate("/login");
    } catch (err) {
      setRevokeError(err instanceof Error ? err.message : String(err));
      setConfirmRevoke(false);
    } finally {
      setRevoking(false);
    }
  }

  if (!user) return null;

  return (
    <div className="page-stack">
      <div className="page-head">
        <div>
          <h1>Profile &amp; Security</h1>
          <p className="page-sub">
            Manage your display identity, password credentials, and active web / CLI tokens
          </p>
        </div>
      </div>

      <div className="split-2">
        <div className="page-stack">
          <section className="card">
            <h2>Account</h2>
            <div className="manage-head" style={{ marginBottom: 16 }}>
              <span className="avatar-dot" style={{ width: 38, height: 38, fontSize: 13 }}>
                {initialsOf(user.display_name, user.email)}
              </span>
              <div>
                <div className="row-actions">
                  <span className="user-email">{user.display_name || user.email}</span>
                  {user.is_admin && <span className="tag tag-admin">platform admin</span>}
                </div>
                <div className="mono muted">{user.email}</div>
              </div>
            </div>

            <form className="form-stack" onSubmit={(e) => void saveProfile(e)}>
              <label>
                Display name
                <input
                  name="display_name"
                  value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)}
                  placeholder="Shown next to your email"
                />
              </label>
              <div className="row-actions">
                <button type="submit" disabled={savingName}>
                  {savingName ? "Saving…" : "Save"}
                </button>
                {nameNotice && <span className="notice">{nameNotice}</span>}
              </div>
              {nameError && <span className="form-error">{nameError}</span>}
            </form>
          </section>

          <section className="card danger-card">
            <h2 style={{ color: "var(--status-danger)" }}>Sessions</h2>
            <p className="dim" style={{ marginTop: 0, marginBottom: 14 }}>
              Sign out all active web browsers and CLI logins for your account, including this
              session.
            </p>
            <button
              type="button"
              className="danger"
              disabled={revoking}
              onClick={() => {
                setRevokeError("");
                setConfirmRevoke(true);
              }}
            >
              Sign out all devices
            </button>
            {revokeError && (
              <div className="form-error" role="alert" style={{ marginTop: 10 }}>
                {revokeError}
              </div>
            )}
          </section>
        </div>

        <div className="page-stack">
          <section className="card">
            <h2>Change password</h2>
            <form className="form-stack" onSubmit={(e) => void changePassword(e)}>
              <label>
                Current password
                <input
                  name="current_password"
                  type="password"
                  value={currentPassword}
                  onChange={(e) => setCurrentPassword(e.target.value)}
                  autoComplete="current-password"
                />
              </label>
              <label>
                New password
                <input
                  name="new_password"
                  type="password"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  autoComplete="new-password"
                />
              </label>
              <label>
                Confirm new password
                <input
                  name="confirm_password"
                  type="password"
                  value={confirmPassword}
                  onChange={(e) => setConfirmPassword(e.target.value)}
                  autoComplete="new-password"
                />
              </label>
              <div className="row-actions">
                <button type="submit" className="secondary" disabled={savingPw}>
                  {savingPw ? "Updating…" : "Update password"}
                </button>
                {pwNotice && <span className="notice">{pwNotice}</span>}
              </div>
              {pwError && <span className="form-error">{pwError}</span>}
            </form>
          </section>

          <section className="card">
            <h2>CLI authentication</h2>
            <code className="cmd">
              $ xnc login   # stores user JWT in ~/.xnc{"\n"}
              $ xnc logout  # clears local session (nodes stay online)
            </code>
          </section>
        </div>
      </div>

      {confirmRevoke && (
        <Modal
          title="Sign out all devices?"
          onClose={() => !revoking && setConfirmRevoke(false)}
          footer={
            <>
              <button
                type="button"
                className="secondary"
                disabled={revoking}
                onClick={() => setConfirmRevoke(false)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="danger"
                disabled={revoking}
                onClick={() => void revokeAllSessions()}
              >
                {revoking ? "Signing out…" : "Confirm sign out"}
              </button>
            </>
          }
        >
          <p className="dim" style={{ margin: 0 }}>
            All active JWT tokens (web and CLI) for <strong>{user.email}</strong> will be revoked
            immediately. You will need to sign in again.
          </p>
        </Modal>
      )}
    </div>
  );
}
