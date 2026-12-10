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

export function fullTime(iso?: string | null): string {
  return iso ? new Date(iso).toLocaleString() : "—";
}

/** Sort key for a timestamp: epoch milliseconds, or null when absent. */
export const when = (iso?: string | null): number | null => (iso ? Date.parse(iso) : null);
