import { useState, type FormEvent } from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";
import { useAuth } from "../useAuth";
import { BrandMark } from "../components/Icons";

export default function Login() {
  const { login } = useAuth();
  const navigate = useNavigate();
  const location = useLocation();
  const from = (location.state as { from?: string } | null)?.from ?? "/nodes";

  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  async function onSubmit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setBusy(true);
    try {
      await login(email, password);
      navigate(from, { replace: true });
    } catch (err) {
      setError(err instanceof Error ? err.message : "login failed");
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="login-page">
      <header className="login-topbar">
        <div className="brand-wrap">
          <BrandMark size={28} />
          <span className="download-brand">XNC</span>
        </div>
        <Link to="/download" className="btn secondary small">
          Download installer →
        </Link>
      </header>

      <div className="login-center">
        <form className="login-card" onSubmit={onSubmit}>
          <div className="login-card-head">
            <BrandMark size={36} />
            <h1>Sign in to XNC</h1>
            <p className="login-sub">
              Manage Windows &amp; Linux nodes, terminals, and live desktops
            </p>
          </div>

          <label>
            Email
            <input
              type="email"
              value={email}
              onChange={(e) => setEmail(e.target.value)}
              placeholder="you@xnc.app"
              autoComplete="username"
              autoFocus
              required
            />
          </label>
          <label>
            Password
            <input
              type="password"
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder="••••••••••••"
              autoComplete="current-password"
              required
            />
          </label>

          {error && (
            <div className="form-error" role="alert">
              {error}
            </div>
          )}

          <button type="submit" disabled={busy}>
            {busy ? "Signing in…" : "Sign in"}
          </button>

          <p className="login-foot dim">
            Need the node installer? <Link to="/download">Download installer →</Link>
          </p>
        </form>

        <span className="badge badge-online">Control plane online · Relay-routed data plane</span>
      </div>
    </div>
  );
}
