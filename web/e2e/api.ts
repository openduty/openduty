// Seeding through the public REST API: the tests then drive the real UI against real data.
import { base } from "../playwright.config";

export const ADMIN = { email: "admin@e2e.test", password: "e2e-password-123" };
let n = 0;
export const uniq = (p = "x") => `${p}-${Date.now().toString(36)}-${(n++).toString(36)}-${Math.random().toString(36).slice(2, 6)}`;

async function req(method: string, path: string, token: string | null, body?: unknown) {
  const r = await fetch(base + "/api/v1" + path, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: `Bearer ${token}` } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  if (!r.ok) throw new Error(`${method} ${path} -> ${r.status} ${text}`);
  return text ? JSON.parse(text) : {};
}

let adminToken: string | undefined;
export async function admin() {
  adminToken ??= (await req("POST", "/auth/login", null, ADMIN)).token as string;
  return adminToken;
}
export const call = async (method: string, path: string, body?: unknown) => req(method, path, await admin(), body);

export type Svc = { id: string; name: string; token: string };
export async function service(name = uniq("svc")): Promise<Svc> {
  const t = await admin();
  const me = (await req("GET", "/members", t)).members[0];
  const p = await req("POST", "/escalation-policies", t, { name: uniq("pol"), steps: [{ delay_seconds: 0, target_kind: "user", target_id: me.id }] });
  const s = await req("POST", "/services", t, { name, slug: name, escalation_policy_id: p.id });
  return { id: s.id, name, token: s.ingest_token };
}
export async function alert(svc: Svc, summary: string, severity = "critical"): Promise<string> {
  await req("POST", "/alerts", svc.token, { summary, severity, details: { host: "db-1" } });
  for (let i = 0; i < 40; i++) {
    const list = (await req("GET", "/incidents", await admin())).incidents as { id: string; title: string }[];
    const f = list.find((x) => x.title === summary);
    if (f) return f.id;
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error("incident never appeared: " + summary);
}
