import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useAuth } from "../useAuth";
import { BrandMark } from "../components/Icons";
import { formatRelativeTime } from "../reltime";

export interface SetupManifest {
  version: string;
  url: string;
  sha256: string;
  size: number;
  releasedAt: string;
}

function formatMB(bytes: number): string {
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

type Platform = "windows" | "linux";

type CardState =
  | { kind: "loading" }
  | { kind: "ready"; manifest: SetupManifest }
  | { kind: "missing" };

function ChannelCard({
  channel,
  platform,
  title,
  note,
}: {
  channel: string;
  platform: Platform;
  title: string;
  note: string;
}) {
  const [state, setState] = useState<CardState>({ kind: "loading" });
  const [copyHint, setCopyHint] = useState<"copied" | "select" | null>(null);
  const shaRef = useRef<HTMLSpanElement>(null);

  const manifestQ = platform === "linux" ? `&platform=linux` : "";
  const installerHref = `/installer?channel=${channel}${manifestQ}`;

  useEffect(() => {
    const ac = new AbortController();
    fetch(`/installer.json?channel=${channel}${manifestQ}`, { signal: ac.signal })
      .then(async (res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        return (await res.json()) as SetupManifest;
      })
      .then((m) => {
        if (!ac.signal.aborted) setState({ kind: "ready", manifest: m });
      })
      .catch(() => {
        if (!ac.signal.aborted) setState({ kind: "missing" });
      });
    return () => {
      ac.abort();
    };
  }, [channel, manifestQ]);

  useEffect(() => {
    if (!copyHint) return;
    const t = setTimeout(() => setCopyHint(null), 2000);
    return () => clearTimeout(t);
  }, [copyHint]);

  async function onCopy() {
    if (state.kind !== "ready") return;
    try {
      await navigator.clipboard.writeText(state.manifest.sha256);
      setCopyHint("copied");
    } catch {
      const sel = window.getSelection();
      const node = shaRef.current;
      if (sel && node) {
        const range = document.createRange();
        range.selectNodeContents(node);
        sel.removeAllRanges();
        sel.addRange(range);
      }
      setCopyHint("select");
    }
  }

  return (
    <div className="card download-card">
      <div className="download-card-head">
        <h2>{title}</h2>
        <span className={`badge ${channel === "stable" ? "badge-online" : "badge-warn"}`}>
          {note}
        </span>
      </div>

      {state.kind === "loading" && <div className="loading">Loading…</div>}
      {state.kind === "missing" && (
        <div className="empty">No release yet — check back later.</div>
      )}
      {state.kind === "ready" && (
        <>
          <dl className="spec-grid">
            <div className="spec-cell">
              <dt>Version</dt>
              <dd className="mono">{state.manifest.version}</dd>
            </div>
            <div className="spec-cell">
              <dt>Released</dt>
              <dd>{formatRelativeTime(state.manifest.releasedAt)}</dd>
            </div>
            <div className="spec-cell">
              <dt>Size</dt>
              <dd className="mono">{formatMB(state.manifest.size)}</dd>
            </div>
          </dl>

          <div className="download-sha-row">
            <span className="muted">SHA-256</span>
            <button
              type="button"
              className="secondary download-sha"
              onClick={() => void onCopy()}
              aria-label="Copy sha256"
              title={state.manifest.sha256}
            >
              <span className="mono" ref={shaRef}>
                {state.manifest.sha256}
              </span>
            </button>
            {copyHint === "copied" && <span className="notice">Copied</span>}
            {copyHint === "select" && <span className="dim">Press Ctrl+C</span>}
          </div>

          <a className="download-btn" href={installerHref}>
            Download {platform === "linux" ? "tarball" : "installer"}
          </a>
        </>
      )}
    </div>
  );
}

/** 公开下载页（Obsidian 风格独立布局，在 LoginGuard 之外）。 */
export default function Download() {
  const { user } = useAuth();
  const [platform, setPlatform] = useState<Platform>("windows");
  const [cmdCopied, setCmdCopied] = useState(false);
  const installOneLiner = `curl -L ${window.location.origin}/install.sh | sudo bash`;

  async function copyOneLiner() {
    try {
      await navigator.clipboard.writeText(installOneLiner);
      setCmdCopied(true);
      window.setTimeout(() => setCmdCopied(false), 1800);
    } catch {
      /* ignore clipboard error */
    }
  }

  return (
    <div className="download-page">
      <header className="download-head">
        <div className="brand-wrap">
          <BrandMark size={28} />
          <span className="download-brand">XNC</span>
          <span className="tag">Public distribution</span>
        </div>
        <Link to={user ? "/nodes" : "/login"} className="btn secondary small">
          {user ? "Back to console" : "Sign in to console"}
        </Link>
      </header>

      <main className="download-main">
        <div className="download-hero">
          <div>
            <h1>Download the installer</h1>
            <p className="download-sub">
              {platform === "windows"
                ? "Windows installer for XNC nodes — the xnc CLI & RTV desktop host ship inside."
                : "Linux (Ubuntu/Debian, systemd) — one-line install; the xnc CLI ships inside."}
            </p>
          </div>

          <div className="download-platform-toggle" role="tablist">
            <button
              type="button"
              role="tab"
              aria-selected={platform === "windows"}
              className={platform === "windows" ? "active" : ""}
              onClick={() => setPlatform("windows")}
            >
              Windows
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={platform === "linux"}
              className={platform === "linux" ? "active" : ""}
              onClick={() => setPlatform("linux")}
            >
              Linux
            </button>
          </div>
        </div>

        {platform === "windows" ? (
          <>
            <div className="download-channels">
              <ChannelCard key="win-stable" channel="stable" platform="windows" title="Stable" note="Recommended" />
              <ChannelCard key="win-dev" channel="dev" platform="windows" title="Dev" note="Latest builds" />
            </div>
            <section className="card download-steps">
              <h2>Install in three steps</h2>
              <ol>
                <li>
                  <strong>Run the installer</strong> — download and run it (administrator
                  privileges required, zero credentials needed).
                </li>
                <li>
                  <strong>Register the node</strong> — open a terminal and run{" "}
                  <code className="mono">xnc register</code>: sign in with your account, pick a
                  cluster, and the node comes online.
                </li>
                <li>
                  <strong>Manage from the console</strong> — monitor nodes, open terminals, live
                  desktops, and manage users after signing in.
                </li>
              </ol>
            </section>
          </>
        ) : (
          <>
            <section className="card download-steps">
              <div className="download-card-head" style={{ marginBottom: 10 }}>
                <h2>One-line install</h2>
                <button type="button" className="small" onClick={() => void copyOneLiner()}>
                  {cmdCopied ? "Copied" : "Copy command"}
                </button>
              </div>
              <code className="cmd">{installOneLiner}</code>
              <p className="dim" style={{ margin: "10px 0 0" }}>
                Fetches the latest tarball, verifies its sha256, and runs the bundled install.sh
                (idempotent: re-run to upgrade; <code className="mono">--uninstall</code> to remove).
              </p>
            </section>
            <div className="download-channels">
              <ChannelCard key="lin-stable" channel="stable" platform="linux" title="Stable" note="Recommended" />
              <ChannelCard key="lin-dev" channel="dev" platform="linux" title="Dev" note="Latest builds" />
            </div>
            <section className="card download-steps">
              <h2>Then</h2>
              <ol>
                <li>
                  <strong>Register the node</strong> — run{" "}
                  <code className="mono">sudo xnc register</code>: sign in, pick a cluster, and the
                  node comes online (agentctl socket is root-only).
                </li>
                <li>
                  <strong>Manage from the console</strong> — exec/shell/file sessions work over the
                  same relay data plane as Windows nodes; remote desktop is Windows-only for now.
                </li>
              </ol>
            </section>
          </>
        )}
      </main>
    </div>
  );
}
