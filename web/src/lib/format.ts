export function timeAgo(iso?: string | null, now = Date.now()): string {
  if (!iso) return "never";
  const s = Math.round((now - new Date(iso).getTime()) / 1000);
  if (s < 0) return "in " + dur(-s);
  if (s < 5) return "just now";
  return dur(s) + " ago";
}

export function dur(totalSeconds: number): string {
  const s = Math.max(0, Math.round(totalSeconds));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 48) return `${h}h ${m % 60 ? (m % 60) + "m" : ""}`.trim();
  return `${Math.floor(h / 24)}d`;
}

/** A measured duration for reports: 45s, 4m 12s, 1h 03m, 2d 4h. Null (nothing to average) is a dash. */
export function span(seconds?: number | null): string {
  if (seconds == null) return "—";
  const s = Math.max(0, Math.round(seconds));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${String(s % 60).padStart(2, "0")}s`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ${String(Math.floor(s / 60) % 60).padStart(2, "0")}m`;
  return `${Math.floor(s / 86400)}d ${Math.floor(s / 3600) % 24}h`;
}

export function fullTime(iso?: string | null): string {
  return iso ? new Date(iso).toLocaleString() : "—";
}

/** Sort key for a timestamp: epoch milliseconds, or null when absent. */
export const when = (iso?: string | null): number | null => (iso ? Date.parse(iso) : null);
