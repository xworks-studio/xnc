import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";
import { api } from "../api";
import { useAuth } from "../auth";
import Modal from "../components/Modal";
import type { UserDTO } from "../types";

/**
 * 个人信息页（设计 §3.3）：账号卡（email 只读 + display_name 自助修改）、
 * 改密卡（current/new/confirm；改密成功不登出）与全设备登出卡
 * （POST /api/auth/revoke-sessions，带二次确认弹窗）。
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
        // 401=当前密码错误（服务端防枚举）而非会话过期：豁免自动登出，
        // 由 catch 走 setPwError 页内展示服务端错误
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

  if (!user) return null; // LoginGuard 兜底，类型收窄

  return (
    <div className="page-stack">
      <h1>Profile</h1>

      <section className="card">
        <h2>Account</h2>
        <dl className="detail-grid" style={{ marginBottom: 14 }}>
          <dt>Email</dt>
          <dd>{user.email}</dd>
        </dl>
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
          <button type="submit" disabled={savingName}>
            {savingName ? "Saving…" : "Save"}
          </button>
          {nameNotice && <span className="notice">{nameNotice}</span>}
          {nameError && <span className="form-error">{nameError}</span>}
        </form>
      </section>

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
          <button type="submit" disabled={savingPw}>
            {savingPw ? "Updating…" : "Update password"}
          </button>
          {pwNotice && <span className="notice">{pwNotice}</span>}
          {pwError && <span className="form-error">{pwError}</span>}
        </form>
      </section>

      <section className="card">
        <h2>Sessions</h2>
        <p className="dim" style={{ marginTop: 0, marginBottom: 12, fontSize: 13 }}>
          Sign out all active web browsers and CLI logins for your account, including this session.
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
            All active JWT tokens (web and CLI) for <strong>{user.email}</strong> will be
            revoked immediately. You will need to sign in again.
          </p>
        </Modal>
      )}
    </div>
  );
}
