/**
 * Kanu 风格微柱状 KPI 卡片：展示主数值、单位、24 段语义柱状条与状态脚注。
 * ratio ∈ [0, 1] 控制高亮柱比例（从右侧激活，呈现实时增长/健康态势）。
 */
export type KpiTone = "ok" | "warn" | "danger" | "info" | "violet" | "cyan";

const BAR_WEIGHTS = [
  38, 46, 42, 54, 58, 50, 65, 62, 72, 68, 82, 75,
  86, 78, 88, 92, 82, 96, 88, 94, 86, 98, 90, 96,
];

export default function KpiCard({
  label,
  value,
  unit,
  footnote,
  footTone,
  tone = "ok",
  ratio = 0.6,
}: {
  label: string;
  value: string | number;
  unit?: string;
  footnote: string;
  footTone?: "ok" | "warn" | "danger";
  tone?: KpiTone;
  ratio?: number;
}) {
  const clamped = Math.max(0, Math.min(1, ratio));
  const activeCount = Math.round(clamped * BAR_WEIGHTS.length);
  const activeStart = BAR_WEIGHTS.length - activeCount;

  return (
    <div className="kpi-card">
      <div className="kpi-label">{label}</div>
      <div className="kpi-value-row">
        <span className="kpi-value">{value}</span>
        {unit && <span className="kpi-unit">{unit}</span>}
      </div>
      <div className="kpi-bars" aria-hidden="true">
        {BAR_WEIGHTS.map((h, i) => {
          const isActive = i >= activeStart;
          return (
            <span
              key={i}
              className={`kpi-bar${isActive ? ` active ${tone}` : ""}`}
              style={{ height: `${Math.max(25, Math.round(h * (isActive ? 1 : 0.62)))}%` }}
            />
          );
        })}
      </div>
      <div className={`kpi-foot${footTone ? ` ${footTone}` : ""}`}>{footnote}</div>
    </div>
  );
}
