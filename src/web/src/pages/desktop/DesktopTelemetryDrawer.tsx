import { memo } from "react";
import { formatMbps, formatPktRate, type HudRates } from "../../lib/rtv/hudStats";
import type { ControlDisplay } from "./DesktopHud";

export interface WorkerStats {
  pkts: number;
  bytes: number;
  framesComplete: number;
  fecRecovered: number;
  fecFailed: number;
  lossSent: number;
  decoded: number;
  decodeQueue: number;
  arrivalGapP95Ms: number;
}

const REGION_LABELS: Record<string, string> = {
  "cn-hangzhou": "Hangzhou",
  "cn-shanghai": "Shanghai",
  "cn-beijing": "Beijing",
  "cn-shenzhen": "Shenzhen",
  "cn-guangzhou": "Guangzhou",
  "cn-qingdao": "Qingdao",
  "cn-zhangjiakou": "Zhangjiakou",
  "cn-huhehaote": "Hohhot",
  "cn-chengdu": "Chengdu",
  "cn-hongkong": "Hong Kong",
};

const regionLabel = (r: string) => (r ? (REGION_LABELS[r] ?? r) : "–");

interface DesktopTelemetryDrawerProps {
  open: boolean;
  relayHost: string | null;
  relayReal: string | null;
  relayRegion: string;
  controlDisplay: ControlDisplay;
  rates: HudRates;
  hud: WorkerStats | null;
  logLines: string[];
}

export const DesktopTelemetryDrawer = memo(function DesktopTelemetryDrawer({
  open,
  relayHost,
  relayReal,
  relayRegion,
  controlDisplay,
  rates,
  hud,
  logLines,
}: DesktopTelemetryDrawerProps) {
  return (
    <aside className={`dt-stats${open ? " open" : ""}`}>
      <div className="dt-stats-inner">
        <div className="dt-stats-title">Live Telemetry</div>
        <div className="dt-m">
          <div className="k">Relay node</div>
          <div className="v" title={relayReal ?? undefined}>
            {relayHost ?? "–"}
          </div>
        </div>
        <div className="dt-m">
          <div className="k">Region</div>
          <div className="v">{regionLabel(relayRegion)}</div>
        </div>
        <div className="dt-m">
          <div className="k">Control lease</div>
          <div className="v" title={controlDisplay.detail}>
            {controlDisplay.label.replace(/^Control:\s*/, "")}
          </div>
        </div>
        <div className="dt-mgrid">
          <div className="dt-m">
            <div className="k">Bitrate</div>
            <div className="v">{formatMbps(rates.mbps)}</div>
          </div>
          <div className="dt-m">
            <div className="k">Packet rate</div>
            <div className="v">{formatPktRate(rates.pktRate)}</div>
          </div>
          <div className="dt-m">
            <div className="k">Decoded FPS</div>
            <div className="v">{rates.fps} fps</div>
          </div>
          <div className="dt-m">
            <div className="k">Decode queue</div>
            <div className="v">{hud?.decodeQueue ?? 0}</div>
          </div>
          <div className="dt-m">
            <div className="k">FEC rec / fail</div>
            <div className="v">
              {hud?.fecRecovered ?? 0} / {hud?.fecFailed ?? 0}
            </div>
          </div>
          <div className="dt-m">
            <div className="k">Complete frames</div>
            <div className="v">{hud?.framesComplete ?? 0}</div>
          </div>
          <div className="dt-m">
            <div className="k">Loss reported</div>
            <div className="v">{hud?.lossSent ?? 0}</div>
          </div>
          <div className="dt-m">
            <div className="k">Arrival p95</div>
            <div className="v">{hud?.arrivalGapP95Ms ?? 0} ms</div>
          </div>
        </div>
        <div className="dt-stats-title">Session Events</div>
        <div className="dt-log">
          {logLines.length === 0 ? (
            <div style={{ opacity: 0.5 }}>(none)</div>
          ) : (
            logLines.map((l, i) => <div key={i}>{l}</div>)
          )}
        </div>
      </div>
    </aside>
  );
});
