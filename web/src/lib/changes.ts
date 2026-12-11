// How change events are worded. A change is context for an incident, never a cause, so the wording
// states the order of events and nothing more.
export const kindLabel: Record<string, string> = { deploy: "Deploy", config: "Config change", flag: "Feature flag", other: "Change" };

// offsetText: minutes before the incident opened (negative: after).
export function offsetText(mins: number): string {
  if (mins === 0) return "when it opened";
  const m = Math.abs(mins);
  const span = m < 60 ? `${m} min` : `${Math.floor(m / 60)} h ${m % 60 ? `${m % 60} min` : ""}`.trim();
  return mins > 0 ? `${span} before` : `${span} after`;
}
