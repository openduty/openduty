// The API holds the session in a persistent HttpOnly cookie.
const ORG = "od.org";

export class ApiError extends Error {
  status: number;
  /** A short machine-readable reason when the server gives one, such as "email_unverified". */
  code?: string;
  constructor(status: number, message: string, code?: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

export const session = {
  get org(): string | null {
    return typeof window === "undefined" ? null : window.sessionStorage.getItem(ORG) ?? window.localStorage?.getItem(ORG) ?? null;
  },
  set org(v: string | null) {
    if (v) window.sessionStorage.setItem(ORG, v);
    else window.sessionStorage.removeItem(ORG);
    // Keep each open tab scoped independently. Only the last organization ID
    // survives a restart. Credentials stay in the HttpOnly cookie.
    if (v) window.localStorage?.setItem(ORG, v);
    else window.localStorage?.removeItem(ORG);
  },
};

let onUnauthorized: () => void = () => {};
export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

export async function api<T = unknown>(method: string, path: string, body?: unknown, org = session.org): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  headers["X-OpenDuty-Web"] = "1";
  if (org) headers["X-OpenDuty-Org"] = org;
  let res: Response;
  try {
    res = await fetch(`/api/v1${path}`, { method, headers, body: body instanceof Blob ? body : JSON.stringify(body) });
  } catch {
    throw new ApiError(0, "Cannot reach the server");
  }
  // A 401 from the sign-in endpoints means "not signed in yet" (wrong code, spent ticket), not "signed out".
  if (res.status === 401 && !path.startsWith("/auth/")) onUnauthorized();
  const text = await res.text();
  let data: unknown = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    /* not JSON */
  }
  if (!res.ok) {
    const body = data as { error?: string; code?: string } | null;
    throw new ApiError(res.status, body?.error ?? `Request failed (${res.status})`, body?.code);
  }
  return data as T;
}

/** Fetches a file the API protects (a failure screenshot) with the session, as an object URL for an <img>. */
export async function fetchBlobUrl(path: string): Promise<string> {
  const headers: Record<string, string> = {};
  headers["X-OpenDuty-Web"] = "1";
  if (session.org) headers["X-OpenDuty-Org"] = session.org;
  let res: Response;
  try { res = await fetch(`/api/v1${path}`, { headers }); } catch { throw new ApiError(0, "Cannot reach the server"); }
  if (res.status === 404) throw new ApiError(404, "This screenshot has expired or was replaced by newer ones.");
  if (res.status === 403) throw new ApiError(403, "Screenshots are visible to responders and above.");
  if (!res.ok) throw new ApiError(res.status, `Request failed (${res.status})`);
  return URL.createObjectURL(await res.blob());
}

/** Downloads the full export of the organization (administrators) and hands it to the browser as a file. */
export async function downloadExport(format: "json" | "csv"): Promise<string> {
  const headers: Record<string, string> = {};
  headers["X-OpenDuty-Web"] = "1";
  if (session.org) headers["X-OpenDuty-Org"] = session.org;
  let res: Response;
  try { res = await fetch(`/api/v1/export?format=${format}`, { headers }); } catch { throw new ApiError(0, "Cannot reach the server"); }
  if (res.status === 429) throw new ApiError(429, "An export is already running. Try again in a minute.");
  if (res.status === 403) throw new ApiError(403, "Only owners and administrators can export.");
  if (!res.ok) throw new ApiError(res.status, `Export failed (${res.status})`);
  const name = /filename="([^"]+)"/.exec(res.headers.get("Content-Disposition") ?? "")?.[1] ?? `openduty-export.${format === "csv" ? "zip" : "json"}`;
  const url = URL.createObjectURL(await res.blob());
  const a = document.createElement("a");
  a.href = url; a.download = name;
  document.body.appendChild(a); a.click(); a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
  return name;
}

export const fetcher = <T,>(path: string) => api<T>("GET", path);

// ---- types ----

export type Role = "owner" | "admin" | "responder" | "viewer";

export interface Me {
  user: { id: string; name: string; email: string };
  org_id: string;
  role: Role;
  /** Owns the default organization: runs the installation, so may change installation-wide settings. */
  instance_admin?: boolean;
  orgs: { id: string; name: string; slug: string; role: Role }[];
  can: { respond: boolean; manage: boolean };
}

export type IncidentState = "triggered" | "acknowledged" | "resolved" | "suppressed" | "maintenance";

export type MaintenanceWindow = {
  id: string; service_id: string | null; name: string; starts_at: string; ends_at: string;
  recurrence: "none" | "daily" | "weekly"; repeat_until: string | null; timezone: string; public_note: string;
  status: "active" | "upcoming" | "ended" | "cancelled"; active_until: string | null; next_start: string | null;
};

export type RuleCondition = { field: string; op: "eq" | "ne" | "contains" | "not_contains" | "regex" | "exists"; value?: string };
export type AlertRule = {
  id: string; service_id: string; name: string; position: number; enabled: boolean; conditions: RuleCondition[];
  action: "suppress" | "apply"; route_service_id: string; set_urgency: string; set_severity: string; group_by: string[]; group_window_seconds: number;
  expires_at: string | null; expired: boolean;
};

export type Review = { saved: boolean; body: string; status: "draft" | "final"; updated_at: string | null; updated_by: string };
export type RcaDraft = {
  id: string; created_at: string; text: string; model: string; endpoint_host: string;
  prompt: { system: string; user: string }; unknown_citations: string[]; generated: boolean; note: string;
};
export type RcaResp = { enabled: boolean; count: number; max: number; model?: string; endpoint_host?: string; draft: RcaDraft | null };
export type ReviewResp = { review: Review; draft: string; resolved: boolean };

export type AnalyticsStats = {
  incidents: number; resolved: number; open: number; paged: number; high_urgency: number; acknowledged: number;
  mtta_mean_seconds: number | null; mtta_median_seconds: number | null;
  resolved_paged: number; mttr_mean_seconds: number | null; mttr_median_seconds: number | null;
};
export type Analytics = {
  period: { from: string; to: string };
  summary: { alerts: number; stats: AnalyticsStats };
  daily: { day: string; incidents: number; alerts: number }[];
  services: (AnalyticsStats & { id: string; name: string; alerts: number })[];
  people: { id: string; name: string; incidents_paged: number; night_incidents_paged: number; acknowledged: number; resolved: number; on_call_hours: number }[];
};

export interface Incident {
  priority?: string;
  commander_id?: string;
  responder_ids?: string[];
  id: string;
  service_id: string;
  title: string;
  state: IncidentState;
  urgency: "high" | "low";
  severity?: string;
  runbook_url?: string;
  source: string;
  triggered_at: string;
  acked_at?: string;
  resolved_at?: string;
  resolution_note?: string;
}

export interface TimelineEvent {
  ts: string;
  kind: string;
  actor: string;
  detail: Record<string, unknown> | null;
}

export interface Evidence {
  investigator: string;
  collected_at: string;
  expires_at: string;
  body: Record<string, unknown>;
}

export interface ChangeEvent {
  id: string;
  service_id: string;
  service_name: string;
  time: string;
  kind: string;
  title: string;
  url: string;
  actor: string;
}

// A change near an incident: offset_minutes is how long before it opened (negative: after).
export interface NearbyChange {
  id: string;
  time: string;
  kind: string;
  title: string;
  url: string;
  actor: string;
  offset_minutes: number;
}

export interface IncidentDetail {
  incident: Incident;
  timeline: TimelineEvent[];
  evidence: Evidence[];
  changes: NearbyChange[];
  /** The Slack channel for this incident, when its service opted in. */
  room?: { state: "pending" | "created" | "failed" | "skipped"; channel?: string; url?: string; error?: string; attempts: number };
}

export interface Service {
  id: string;
  name: string;
  slug: string;
  escalation_policy_id: string;
  auto_resolve: boolean;
  runbook_url: string;
  hold_max_seconds: number;
  depends_on: string[];
  archived: boolean;
  incident_room: boolean;
  incident_room_urgency: "high" | "any";
}

export type PolicyTarget = { target_kind: "user" | "schedule" | "channel"; target_id: string };
export interface PolicyStep {
  additional_targets?: PolicyTarget[];
  routing?: "all" | "round_robin";
  step_index: number;
  delay_seconds: number;
  target_kind: "user" | "schedule" | "agent" | "channel";
  target_id: string;
}

export interface Policy {
  id: string;
  name: string;
  repeat_count: number;
  steps: PolicyStep[];
}

export interface Schedule {
  id: string;
  name: string;
  timezone: string;
}

export type Shift = { user_id: string; user_name: string; starts_at: string; ends_at: string; source: "layer" | "override" };
export type Override = { id: string; user_id: string; user_name: string; starts_at: string; ends_at: string };
export type Swap = {
  id: string; schedule_id: string; schedule: string; from_user_id: string; from_name: string; to_user_id: string; to_name: string;
  starts_at: string; ends_at: string; note: string; state: "pending" | "accepted" | "declined" | "cancelled"; expired: boolean;
  direction: "incoming" | "outgoing"; created_at: string; decided_at: string | null;
};

export interface Member {
  id: string;
  name: string;
  email: string;
  role: Role;
  /** Only sent to people who can manage the team. */
  two_factor?: boolean;
}

export interface AuthConfig {
  password: boolean;
  /** Visitors may create their own account and organization. */
  registration?: boolean;
  /** A new account must confirm its email address (by a link we send) before it can sign in. */
  registration_requires_verification?: boolean;
  two_factor: boolean;
  sso: { enabled: boolean; label: string; start_url: string };
}

export interface TwoFactorStatus {
  available: boolean;
  enabled: boolean;
  recovery_left: number;
}

export interface Agent {
  id: string;
  name: string;
  state: "active" | "revoked";
  version: string;
  protocol_minor: number;
  protocol_lag: number;
  last_seen_at: string | null;
  stale: boolean;
  assignments: number;
  clock_skew_ms: number;
  clock_skew_flag: boolean;
  warnings: string[] | null;
  labels: Record<string, string>;
}

/** A property of a custom kind's option schema (the small JSON Schema subset core accepts). */
export interface CustomProp {
  type: "string" | "integer" | "number" | "boolean";
  title?: string;
  description?: string;
  enum?: (string | number | boolean)[];
  minimum?: number;
  maximum?: number;
  minLength?: number;
  maxLength?: number;
  default?: string | number | boolean;
}
/** A check kind declared by a custom agent. */
export interface CustomKind {
  name: string;
  title: string;
  target_label: string;
  target_placeholder: string;
  config: { properties?: Record<string, CustomProp>; required?: string[] };
  secrets: string[];
  agents: number;
}

export interface Check {
  agent_selector?: Record<string, string>;
  id: string;
  name: string;
  kind: "status_feed" | "langfuse" | "helicone" | "llm" | "cosmos_validator" | "celestia_node" | "celestia_validator" | "http" | "docker" | "mqtt" | "udp" | "tcp" | "tls" | "dns" | "icmp" | "smtp" | "grpc" | "postgres" | "redis" | "domain" | "host" | "libp2p" | "journey" | "external" | `custom:${string}`;
  target: string;
  state: string;
  confirm_quorum: number;
  interval_seconds: number;
  enabled?: boolean;
  assigned_agents: number;
  timeout_seconds: number;
  config?: Record<string, unknown>;
  /** Which credentials are set. Values are never returned by the server. */
  secrets?: { basic_auth?: boolean; bearer_token?: boolean; header_names?: string[]; var_names?: string[]; error?: string };
  quorum_suggestion?: string;
}

export interface Heartbeat {
  id: string;
  service_id: string;
  name: string;
  state: string;
  interval_seconds: number;
  grace_seconds: number;
  last_ping_at: string | null;
  expected_by: string;
  last_start_at: string | null;
  last_duration_ms: number | null;
  /** Longest a run may take between /start and its finish ping; null = no limit. */
  max_duration_seconds: number | null;
  /** A start ping arrived and nothing has finished it yet. */
  running: boolean;
  overrun: boolean;
}

export interface ContactMethod {
  id: string;
  kind: string;
  address: string;
}

export interface NotificationRule {
  id: string;
  contact_method_id: string;
  kind: string;
  delay_seconds: number;
  urgency: "high" | "low";
  scope: "default" | "org";
}

export interface AuditEntry {
  ts: string;
  actor: string;
  actor_name?: string;
  action: string;
  subject: string;
}

export interface CheckHistory {
  locations?: { celestia?: { chain?: string; jailed?: boolean; observation_error?: boolean; missed_blocks?: number; reference_failures?: number; network_height?: number; height?: number; lag?: number; age_seconds?: number; catching_up?: boolean; peers?: number; last_signed?: number; missed?: number; signed?: number; window_missed?: number; votes?: string }; slug: string; name: string; at: string | null; ok: boolean | null; latency_ms: number | null; error: string | null }[];
  range: "24h" | "7d" | "30d";
  confirm_quorum: number;
  uptime: Record<"24h" | "7d" | "30d", { percent: number | null; coverage: number }>;
  series: { t: string; total: number; failed: number; avg_ms: number; max_ms: number; down_pct: number }[];
  recent_failures: { ts: string; agent: string; error: string; steps?: { name: string; ok: boolean; status?: number; ms: number; error?: string }[]; screenshot?: string }[];
  gaps: { agent: string; from: string; to: string; dropped: number }[];
}

export type StatusPage = {
  id: string; slug: string; title: string; published: boolean;
  audience: "public" | "members"; audience_count: number;
  components: { key: string; service_id: string; display_name: string; position: number }[];
  domains: { hostname: string; cert_state: "pending" | "issued" | "failed" }[];
  posts: { id: string; components: string[]; failed: number; title: string; body: string; state: "investigating" | "identified" | "monitoring" | "resolved"; started_at: string; resolved_at: string | null }[];
  subscriptions: { email: boolean; sms: boolean; webhook: boolean; slack: boolean; confirmed: number; pending: number };
};

export type StatusSubscriber = { id: string; components: string[]; channel: "email" | "sms" | "slack" | "webhook"; address: string; confirmed_at: string | null; created_at: string };

export interface SloStatus {
  sli: number | null;
  budget_remaining: number | null;
  events: number;
  failed: number;
  burn_1h: number;
  burn_6h: number;
  fast_threshold: number;
  slow_threshold: number;
  met: boolean | null;
  alert: "ok" | "slow" | "fast";
}

export interface Slo {
  id: string;
  check_id: string;
  check_name: string;
  name: string;
  target: number;
  window_days: number;
  enabled: boolean;
  status: SloStatus;
}

export interface HostedLocation { slug: string; name: string; enabled: boolean; connected: boolean; last_seen_at?: string | null }
export interface HostedLocations { locations: HostedLocation[]; max_enabled: number }
export interface HostedDomain { domain: string; verified: boolean; verified_at?: string | null; record_type: string; record_name: string; record_value: string }
export interface HostedDomains { domains: HostedDomain[]; required: boolean; max: number }

// ---- weekly reliability report ----
export interface ReliabilityTotals {
  alerts: number; incidents: number; paged: number; high_urgency: number; self_cleared: number; after_hours: number;
  still_open: number; resolved: number; resolved_paged: number; acknowledged_paged: number;
  mttr_median_seconds: number | null; mtta_median_seconds: number | null;
}
export interface ReliabilityReport {
  period: { from: string; to: string; time_zone: string };
  totals: ReliabilityTotals;
  previous?: ReliabilityTotals;
  services: ({ id: string; name: string; archived?: boolean; share_of_pages: number; note?: string } & ReliabilityTotals)[];
  repeats: { service_id: string; service: string; title: string; count: number; count_previous_period: number; incident_ids: string[]; first: string; last: string }[];
  slos: { id: string; name: string; check: string; target: number; window_days: number; events: number; failed: number; sli: number | null; budget_remaining: number | null; met: boolean | null }[];
  missing: string[];
  definitions: string[];
}
export interface ReliabilityPreview {
  report: ReliabilityReport;
  text: string;
  people?: { id: string; name: string; incidents_paged: number; night_incidents_paged: number; acknowledged: number; resolved: number; on_call_hours: number }[];
}
export interface ReliabilitySettings {
  schedule: { enabled: boolean; weekday: number; hour: number; time_zone: string; last_period_end?: string };
  subscribed: boolean;
  contact_method_id: string;
  recipients: number;
}

// ---- automation agents ----
export interface AutomationAgent {
  id: string; name: string; role: "viewer" | "responder"; scopes: string[]; token_hint: string;
  expires_at: string | null; revoked_at: string | null; rate_per_minute: number; created_at: string; last_used_at: string | null;
}
