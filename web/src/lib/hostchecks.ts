// Host targets that need a newer agent than the host kind does. Core enforces the same numbers
// (internal/checks HostTargetMinProtocol); this only lets the form say so before it is submitted.
export function hostTargetMinProtocol(metric: string): number {
  if (metric.startsWith("load")) return 4;
  if (metric === "swap" || metric === "inodes") return 5;
  return 2;
}

// parseLabels reads "host=db1, zone=a" into a map. It returns null when a part is not key=value.
export function parseLabels(text: string): Record<string, string> | null {
  const out: Record<string, string> = {};
  for (const part of text.split(",").map((s) => s.trim()).filter(Boolean)) {
    const i = part.indexOf("=");
    if (i < 1 || i === part.length - 1) return null;
    out[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return out;
}

// tooOldFor says why the agents the labels select cannot read the metric, or "" when they can (or none is known).
export function tooOldFor(metric: string, labels: Record<string, string> | null, agents: { labels: Record<string, string>; protocol_minor: number; state: string }[]): string {
  if (!labels || Object.keys(labels).length === 0) return "";
  const need = hostTargetMinProtocol(metric);
  const matching = agents.filter((a) => a.state === "active" && Object.entries(labels).every(([k, v]) => a.labels[k] === v));
  if (matching.length === 0 || matching.every((a) => a.protocol_minor >= need)) return "";
  return `The agent that matches these labels is too old to read ${metric === "inodes" ? "inode usage" : metric === "swap" ? "swap usage" : "load average"} (it needs protocol ${need}). Upgrade it first, or the check will fail.`;
}
