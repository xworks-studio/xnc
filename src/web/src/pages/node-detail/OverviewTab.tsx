import { useState, type ReactNode } from "react";
import { formatRelativeTime } from "../../reltime";
import type { NodeDTO } from "../../types";

export default function OverviewTab({ node }: { node: NodeDTO }) {
  const [rdpCopied, setRdpCopied] = useState(false);

  const specs: Array<[string, ReactNode]> = [
    ["Hostname", <span key="h" className="mono">{node.hostname}</span>],
    ["Cluster", node.cluster],
    ["Platform", node.platform === "linux" ? "Linux" : "Windows"],
    ["OS Version", node.os_version || "—"],
    ["Agent Version", <span key="a" className="mono">{node.agent_version}</span>],
    ["Default Shell", <span key="sh" className="mono">{node.shell_type}</span>],
    ["Last Seen", node.last_seen_at ? formatRelativeTime(node.last_seen_at) : "never"],
    ["Node ID", <span key="id" className="mono">{node.id}</span>],
  ];

  async function copyRdpCmd() {
    try {
      await navigator.clipboard.writeText(`xnc rdp ${node.name}`);
      setRdpCopied(true);
      window.setTimeout(() => setRdpCopied(false), 1800);
    } catch {
      /* clipboard permission denied */
    }
  }

  return (
    <div className="split-2">
      <section className="card">
        <h2>Machine identity &amp; runtime</h2>
        <dl className="spec-grid">
          {specs.map(([label, value]) => (
            <div key={label} className="spec-cell">
              <dt>{label}</dt>
              <dd>{value}</dd>
            </div>
          ))}
        </dl>
      </section>

      {node.platform !== "linux" ? (
        <section className="card rdp-hint">
          <div className="download-card-head">
            <h2>Windows RDP Tunnel</h2>
            <span className="tag tag-info">mstsc · relay</span>
          </div>
          <div className="dim">
            Native Windows Remote Desktop session over an encrypted xnc tunnel. For zero-install
            browser access, launch Live Desktop above.
          </div>
          <code className="cmd">$ xnc rdp {node.name}</code>
          <div className="row-actions">
            <button type="button" className="secondary small" onClick={() => void copyRdpCmd()}>
              {rdpCopied ? "Copied" : "Copy command"}
            </button>
          </div>
        </section>
      ) : (
        <section className="card rdp-hint">
          <div className="download-card-head">
            <h2>Linux SSH Tunnel</h2>
            <span className="tag tag-info">ssh · relay</span>
          </div>
          <div className="dim">
            Exec, interactive PTY shell, file transfer, and SSH port-22 tunnels route over
            xnc-relay. Remote desktop is Windows-only.
          </div>
          <code className="cmd">$ xnc shell {node.name}</code>
        </section>
      )}
    </div>
  );
}
