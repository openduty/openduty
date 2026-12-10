import type { CheckHistory } from "@/lib/api";

// A dependency-free SVG chart: response time as a line, downtime as red bands
// behind it, and stretches with no data left blank (silence is not "up").
export function HistoryChart({ series, range }: { series: CheckHistory["series"]; range: CheckHistory["range"] }) {
  const W = 800, H = 220, L = 44, R = 8, T = 10, B = 24;
  const pts = series.map((p) => ({ ...p, x: new Date(p.t).getTime() }));
  if (pts.length === 0) return null;
  const x0 = pts[0].x, x1 = pts[pts.length - 1].x || x0 + 1;
  const maxMs = Math.max(50, ...pts.map((p) => p.avg_ms)) * 1.1;
  const sx = (x: number) => L + ((x - x0) / (x1 - x0 || 1)) * (W - L - R);
  const sy = (v: number) => T + (1 - v / maxMs) * (H - T - B);
  const bw = Math.max(2, (W - L - R) / pts.length);

  // Break the line where there is no data so a gap reads as a gap.
  const segs: string[] = [];
  let cur = "";
  for (const p of pts) {
    if (p.total === 0) { if (cur) segs.push(cur); cur = ""; continue; }
    cur += `${cur ? "L" : "M"}${sx(p.x).toFixed(1)},${sy(p.avg_ms).toFixed(1)}`;
  }
  if (cur) segs.push(cur);

  const fmt = (ms: number) => new Date(ms).toLocaleString([], range === "24h" ? { hour: "2-digit", minute: "2-digit" } : { month: "short", day: "numeric" });
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((f) => x0 + f * (x1 - x0));
  const downs = pts.filter((p) => p.down_pct > 0).length;
  const observed = pts.filter((p) => p.total > 0);
  const label = `Response time over the last ${range}: ${observed.length ? `average ${Math.round(observed.reduce((a, p) => a + p.avg_ms, 0) / observed.length)} ms` : "no data"}, ${downs} intervals with downtime.`;

  return (
    <svg viewBox={`0 0 ${W} ${H}`} role="img" aria-label={label} className="h-auto w-full">
      {[0, 0.5, 1].map((f) => (
        <g key={f}>
          <line x1={L} x2={W - R} y1={sy(maxMs * f)} y2={sy(maxMs * f)} className="stroke-slate-200 dark:stroke-slate-800" />
          <text x={L - 6} y={sy(maxMs * f) + 4} textAnchor="end" className="fill-slate-500 text-[10px]">{Math.round(maxMs * f)} ms</text>
        </g>
      ))}
      {pts.filter((p) => p.down_pct > 0).map((p) => (
        <rect key={p.t} x={sx(p.x) - bw / 2} y={T} width={bw} height={H - T - B} className="fill-red-500" opacity={0.15 + 0.35 * (p.down_pct / 100)}>
          <title>{`${new Date(p.t).toLocaleString()}: down ${Math.round(p.down_pct)}%`}</title>
        </rect>
      ))}
      {segs.map((d, i) => <path key={i} d={d} fill="none" strokeWidth={1.75} className="stroke-brand-600" />)}
      {observed.length === 1 && <circle cx={sx(observed[0].x)} cy={sy(observed[0].avg_ms)} r={3} className="fill-brand-600" />}
      {ticks.map((t) => <text key={t} x={sx(t)} y={H - 6} textAnchor="middle" className="fill-slate-500 text-[10px]">{fmt(t)}</text>)}
    </svg>
  );
}
