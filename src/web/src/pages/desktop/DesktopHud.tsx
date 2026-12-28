import { memo } from "react";
import { formatMbps, formatPktRate, type HudRates } from "../../lib/rtv/hudStats";

export interface ControlDisplay {
  label: string;
  detail: string;
  tone: string;
}

interface DesktopHudProps {
  transport: "wt" | "ws" | "-";
  phase: "connecting" | "waiting" | "live" | "hostOffline" | "fatal";
  controlDisplay: ControlDisplay;
  rttMs: number | null;
  e2eMs: number | null;
  rates: HudRates;
  codecInfo: string;
}

export const DesktopHud = memo(function DesktopHud({
  transport,
  phase,
  controlDisplay,
  rttMs,
  e2eMs,
  rates,
  codecInfo,
}: DesktopHudProps) {
  return (
    <div className="dt-chips">
      <span className={`dt-chip ${transport === "wt" ? "ok" : transport === "ws" ? "warn" : ""}`}>
        {transport === "-" ? "Connecting" : transport === "wt" ? "WebTransport" : "WS Fallback"}
      </span>
      {phase === "live" && <span className="dt-chip ok">● Live</span>}
      {phase === "hostOffline" && <span className="dt-chip bad">○ Host Offline</span>}
      <span
        className={`dt-chip${controlDisplay.tone === "ok" ? " cyan" : controlDisplay.tone ? ` ${controlDisplay.tone}` : ""}`}
        title={controlDisplay.detail}
      >
        {controlDisplay.label}
      </span>
      <span className="dt-chip dt-chip-num" title="Control round-trip latency (minimum window baseline)">
        rtt {rttMs === null ? "–" : `${Math.round(rttMs)}ms`}
      </span>
      {phase === "live" && (
        <>
          <span className="dt-chip dt-chip-num" title="Decoded frame rate">
            {rates.fps} fps
          </span>
          <span className="dt-chip dt-chip-num" title="Real-time bitrate">
            {formatMbps(rates.mbps)}
          </span>
          <span className="dt-chip dt-chip-num" title="Packet arrival rate">
            {formatPktRate(rates.pktRate)}
          </span>
        </>
      )}
      <span className="dt-chip dt-chip-num" title="Estimated capture-to-render latency (clock-offset adjusted)">
        e2e ≈{e2eMs === null ? "–" : `${e2eMs}ms`}
      </span>
      {codecInfo && (
        <span className="dt-chip" title={codecInfo}>
          {codecInfo}
        </span>
      )}
    </div>
  );
});
