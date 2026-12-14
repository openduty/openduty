// Where sign-in sends a person, and where it brings them back to.

/** Only same-site paths are honoured, so a crafted link cannot redirect off-site. */
export function safeNext(next: string | null | undefined, fallback: string): string {
  const n = next ?? "";
  if (!n.startsWith("/") || n.startsWith("//") || n.startsWith("/\\") || /[\u0000-\u001f\u007f\\]/.test(n)) return fallback;
  return n;
}

/** The sign-in address for someone who opened `path` (with its query) without being signed in. */
export function loginUrl(path: string, search: string): string {
  return `/login/?next=${encodeURIComponent(path + search)}`;
}
