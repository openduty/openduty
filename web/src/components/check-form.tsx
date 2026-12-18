"use client";

import { useState } from "react";
import useSWR from "swr";
import { Button, ErrorNote, Field, Input, Select, Textarea } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Agent, Check, CustomKind, HostedLocations, Service } from "@/lib/api";
import { CustomFields, customConfig, customSecrets, initialCustom } from "@/components/custom-kind-fields";
import { parseLabels, tooOldFor } from "@/lib/hostchecks";

type Row = { name: string; value: string };
// Header names that look like credentials are stored encrypted and never shown
// again; the server enforces the same rule, this just routes them correctly.
const sensitive = /(auth|token|secret|key|password|cookie|session|credential)/i;

type BuiltinKind = Exclude<Check["kind"], `custom:${string}`>;
const aiKinds = { langfuse: "Langfuse", helicone: "Helicone", llm: "Synthetic LLM" };
const placeholder: Record<BuiltinKind, string> = {
  status_feed: "https://www.githubstatus.com/history.atom",
  langfuse: "https://cloud.langfuse.com", helicone: "https://api.helicone.ai", llm: "https://api.openai.com/v1",
  cosmos_validator: "cosmosvalcons1…",
  celestia_validator: "celestiavalcons1…", celestia_node: "http://127.0.0.1:26657",
  http: "https://example.com/health", tcp: "db.example.com:5432", docker: "web-1", udp: "echo.internal:7", mqtt: "broker.internal:1883", tls: "example.com:443", dns: "example.com",
  icmp: "db.internal", host: "cpu", smtp: "mail.example.com:587", grpc: "api.internal:50051", postgres: "db.internal:5432", redis: "cache.internal:6379", domain: "example.com", libp2p: "bootstrap.example.org", journey: "https://shop.example.com", external: "nightly backup job (optional note)",
};
const kindLabels: Record<Exclude<BuiltinKind, keyof typeof aiKinds>, string> = {
  status_feed: "Vendor status (RSS / Atom)",
  cosmos_validator: "Cosmos Hub · Validator signing",
  celestia_validator: "Celestia · Validator signing", celestia_node: "Celestia · Consensus node",
  http: "HTTP(S)", tcp: "TCP", docker: "Docker container", udp: "UDP", mqtt: "MQTT", tls: "TLS certificate", dns: "DNS", icmp: "Ping (ICMP)", smtp: "SMTP mail server", grpc: "gRPC health",
  postgres: "PostgreSQL", redis: "Redis", domain: "Domain expiry", host: "Host usage", libp2p: "libp2p peers", journey: "Multi-step HTTP journey (login, then more)", external: "Pushed result (script, cron job, function)",
};
const kindHelp: Partial<Record<BuiltinKind, string>> = {
  status_feed: "Public HTTPS incident feed. Requires agent protocol 10 or later.",
  cosmos_validator: "Cosmos Hub consensus address (cosmosvalcons or 40 hex digits). Requires protocol 11 and a configured Cosmos Hub RPC.",
  celestia_validator: "Mainnet consensus address (celestiavalcons or 40 hex digits). Use an agent on protocol 8 or later. Never paste a private key.",
  celestia_node: "Mainnet consensus RPC origin. Use your own agent for private nodes. Checks head age, sync state and lag against a public reference.",
  icmp: "A hostname or IP, with no port. Needs the agent host to allow unprivileged ping; the agent never uses raw sockets.",
  smtp: "Connects, reads the greeting and says EHLO. It never sends mail.",
  grpc: "Calls the standard grpc.health.v1 Health/Check.",
  postgres: "Checks the server speaks the PostgreSQL protocol. No login is used, so no credentials are stored.",
  docker: "Container name or ID. Set OPENDUTY_DOCKER_SOCKET on the selected agent. Checks running state and health when available.",
  udp: "Sends text and waits for a reply. Use a service that responds to datagrams.",
  mqtt: "Requires an accepted anonymous MQTT 3.1.1 connection.",
  redis: "Sends PING. A password-protected server still counts as up.",
  domain: "The bare domain name. Registration expiry is read from the registry (RDAP), at most hourly.",
  libp2p: "A hostname with a _dnsaddr record (or a multiaddr). Every listed peer is dialled over TCP and asked to identify itself. Needs a current agent; peers that only offer QUIC or websockets are counted as unsupported, not down.",
  journey: "The site's base URL. The steps below run in order on that host with one cookie jar, so a login in step 1 is still in effect in step 2.",
  external: "Nothing is probed. Your script, cron job or function posts ok, warning or critical to this check. If it goes quiet for twice the interval, it alerts.",
  host: "Usage of the machine an agent runs on: CPU, memory, swap, disk space, disk inodes or load average. Works on Linux and macOS agents. To watch a whole machine at once, use Monitor this machine on the Agents page."
};
// Config keys each kind's fields own. Anything else already stored on a check
// (for example a DNS baseline) is preserved when the check is edited.
const managedKeys: Record<string, string[]> = {
  status_feed: ["title_contains"],
  http: ["method", "expect_status", "keyword", "keyword_absent", "json_path", "json_equals", "json_min", "json_max", "body_regex", "max_response_ms", "max_ttfb_ms", "min_body_bytes", "min_kbps", "expect_headers", "follow_redirects", "headers"],
  tls: ["pin_txt", "warn_days"],
  icmp: ["count", "max_loss_percent", "max_rtt_ms"],
  smtp: ["tls", "starttls"],
  grpc: ["service", "tls"],
  postgres: ["require_tls"],
  redis: ["tls"], mqtt: ["tls"], udp: ["payload", "expect"],
  domain: ["warn_days"],
  host: ["max_percent", "max_per_cpu"],
  cosmos_validator: ["missed_blocks", "min_signed_percent", "missed_window_limit", "max_age_seconds"],
  celestia_validator: ["missed_blocks", "min_signed_percent", "missed_window_limit", "max_age_seconds"],
  celestia_node: ["max_lag", "min_peers", "max_age_seconds"],
  libp2p: ["min_up", "min_peers"],
  journey: ["steps"],
  external: [],
};

const journeyExample = [
  { name: "login", method: "POST", url: "/api/login", headers: { "Content-Type": "application/json" },
    body: '{"user":"monitor","password":"{{secret.password}}"}', expect_status: [200], extract: { token: "json:$.token" } },
  { name: "profile", url: "/api/me", headers: { Authorization: "Bearer {{var.token}}" }, expect_status: [200], json_path: "$.plan", max_ms: 1500 },
];

interface Props {
  services: Service[];
  existing?: Check; // edit mode
  onDone: () => void;
  /** Called instead of onDone when creating a check that has a token to show once. */
  onToken?: (t: { check: string; token: string; url: string }) => void;
  onCancel: () => void;
}

export function CheckForm({ services, existing, onDone, onToken, onCancel }: Props) {
  const cfg = (existing?.config ?? {}) as Record<string, unknown>;
  const selector = existing?.agent_selector ?? {};
  const initialRunFrom = selector.hosted_location ? `loc:${selector.hosted_location}` : selector.hosted === "true" ? "hosted" : "own";
  const initialLabels = initialRunFrom === "own" ? Object.entries(selector).map(([k, v]) => `${k}=${v}`).join(", ") : "";
  const [f, setF] = useState({
    name: existing?.name ?? "", kind: (existing?.kind ?? "http") as Check["kind"], target: existing?.target ?? "",
    service: "", interval: String(existing?.interval_seconds ?? 60),
    payload: String(cfg.payload ?? ""), reply: String(cfg.expect ?? ""),
    method: String(cfg.method ?? "GET"), expect: Array.isArray(cfg.expect_status) ? (cfg.expect_status as number[]).join(", ") : "",
    keyword: String(cfg.keyword ?? ""), keywordAbsent: String(cfg.keyword_absent ?? ""),
    jsonPath: String(cfg.json_path ?? ""), jsonEquals: cfg.json_equals === undefined ? "" : String(cfg.json_equals),
    follow: cfg.follow_redirects !== false,
    bodyRegex: String(cfg.body_regex ?? ""),
    jsonMin: cfg.json_min === undefined ? "" : String(cfg.json_min), jsonMax: cfg.json_max === undefined ? "" : String(cfg.json_max),
    maxMs: cfg.max_response_ms === undefined ? "" : String(cfg.max_response_ms),
    maxTtfb: cfg.max_ttfb_ms === undefined ? "" : String(cfg.max_ttfb_ms),
    minBytes: cfg.min_body_bytes === undefined ? "" : String(cfg.min_body_bytes), minKbps: cfg.min_kbps === undefined ? "" : String(cfg.min_kbps),
    pinTxt: String(cfg.pin_txt ?? ""),
    signedPercent: String(cfg.min_signed_percent ?? 95), missed: String(cfg.missed_blocks ?? 5), windowLimit: String(cfg.missed_window_limit ?? ""), maxLag: String(cfg.max_lag ?? 15), maxAge: String(cfg.max_age_seconds ?? 60),
    minUp: cfg.min_up === undefined ? "" : String(cfg.min_up), minPeers: cfg.min_peers === undefined ? "" : String(cfg.min_peers),
    count: String(cfg.count ?? ""), maxLoss: cfg.max_loss_percent === undefined ? "" : String(cfg.max_loss_percent), maxRtt: cfg.max_rtt_ms === undefined ? "" : String(cfg.max_rtt_ms),
    smtpMode: cfg.tls === true ? "tls" : cfg.starttls === true ? "starttls" : "none",
    tls: cfg.tls === true, requireTls: cfg.require_tls === true,
    hostMetric: (existing?.kind === "host" ? String(existing.target).split(":")[0] : "cpu") as "cpu" | "memory" | "swap" | "disk" | "inodes" | "load" | "load5" | "load15",
    hostPath: existing?.kind === "host" && /^(disk|inodes):/.test(existing.target) ? existing.target.slice(existing.target.indexOf(":") + 1) : "/",
    maxPercent: cfg.max_percent === undefined ? "" : String(cfg.max_percent), maxPerCpu: cfg.max_per_cpu === undefined ? "" : String(cfg.max_per_cpu), agentLabels: initialLabels, runFrom: initialRunFrom,
    service_name: String(cfg.service ?? ""), warnDays: cfg.warn_days === undefined ? "" : String(cfg.warn_days),
    steps: JSON.stringify(Array.isArray(cfg.steps) ? cfg.steps : journeyExample, null, 2),
    expectHeaders: Object.entries((cfg.expect_headers ?? {}) as Record<string, string>).map(([k, v]) => `${k}: ${v}`).join("\n"),
  });
  const { data: customData } = useSWR<{ enabled: boolean; kinds: CustomKind[] }>("/custom-kinds", fetcher);
  const ai = Object.hasOwn(aiKinds, f.kind);
  const showAgentLabels = (ai || f.runFrom === "own") && f.kind !== "external" && !f.kind.startsWith("custom:") && (f.kind !== "host" || !!existing);
  const customKind = f.kind.startsWith("custom:") ? customData?.kinds.find((k) => `custom:${k.name}` === f.kind) : undefined;
  const [custom, setCustom] = useState(() => initialCustom(cfg));
  const [customSecretVals, setCustomSecretVals] = useState<Record<string, string>>({});
  const { data: hostedData } = useSWR<HostedLocations>("/hosted/locations", fetcher);
  const { data: agentList } = useSWR<{ agents: Agent[] }>(!existing && f.kind === "host" ? "/agents" : null, fetcher);
  const oldAgent = f.kind === "host" && !existing ? tooOldFor(f.hostMetric, parseLabels(f.agentLabels), agentList?.agents ?? []) : "";
  const hostedOn = (hostedData?.locations ?? []).filter((l) => l.enabled);
  const [rows, setRows] = useState<Row[]>(
    Object.entries((cfg.headers ?? {}) as Record<string, string>).map(([name, value]) => ({ name, value })),
  );
  const hasCreds = !!(existing?.secrets && (existing.secrets.basic_auth || existing.secrets.bearer_token || (existing.secrets.header_names?.length ?? 0) > 0 || (existing.secrets.var_names?.length ?? 0) > 0));
  const [replaceCreds, setReplaceCreds] = useState(!existing || !hasCreds);
  const [clearCreds, setClearCreds] = useState(false);
  const [auth, setAuth] = useState<"none" | "basic" | "bearer">("none");
  const [cred, setCred] = useState({ user: "", pass: "", token: "" });
  const [secretRows, setSecretRows] = useState<Row[]>([]);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const [varRows, setVarRows] = useState<Row[]>([]);
  const metrics = {
    cost_usd: "Cost (USD)", latency_ms: "Latency (ms)",
    ...(f.kind === "langfuse" ? { tokens: "Tokens" } : { error_percent: "Error rate (%)" }),
    spend_ratio: "Spend ratio (×)",
  };
  const [metric, setMetric] = useState(String(cfg.metric ?? "cost_usd"));
  const http = f.kind === "http";
  const journey = f.kind === "journey";

  function build(data: FormData) {
    const config: Record<string, unknown> = { ...cfg };
    for (const k of managedKeys[f.kind] ?? []) delete config[k];
    const whole = (label: string, v: string, lo: number, hi: number) => {
      const n = Number(v);
      if (!Number.isInteger(n) || n < lo || n > hi) throw new Error(`${label} must be a whole number from ${lo} to ${hi}`);
      return n;
    };
    if (f.kind === "status_feed") {
      const title = String(data.get("title_contains") ?? "").trim();
      if (title) config.title_contains = title;
    }
    if (ai) {
      const url = URL.canParse(f.target) ? new URL(f.target) : null;
      if (!url || url.protocol !== "https:" || !/^https:\/\//i.test(f.target) || url.username || url.password || /[?#]/.test(f.target))
        throw new Error("Use an HTTPS base URL without credentials, query or fragment.");
      if (f.kind === "llm") {
        for (const key of ["model", "prompt", "expect_contains"]) {
          const value = String(data.get(key) ?? "");
          if (!value.trim()) throw new Error("Enter a model, prompt and expected response text.");
          config[key] = value;
        }
      } else {
        const threshold = String(data.get("threshold") ?? "");
        if (!Object.hasOwn(metrics, metric) || !threshold || !Number.isFinite(Number(threshold))) throw new Error("Choose a metric and enter a numeric maximum.");
        config.metric = metric;
        config.threshold = Number(threshold);
        config.window_minutes = whole("Window", String(data.get("window_minutes")), 1, 1440);
        delete config.min_spend_usd;
        if (metric === "spend_ratio") {
          const floor = Number(data.get("min_spend_usd"));
          if (!Number.isFinite(floor) || floor <= 0) throw new Error("Minimum spend must be greater than zero.");
          config.min_spend_usd = floor;
        }
      }
    }
    if (f.kind === "cosmos_validator" || f.kind === "celestia_validator" || f.kind === "celestia_node") {
      config.max_age_seconds = whole("Maximum block age", f.maxAge, 5, 86400);
      if (f.kind === "cosmos_validator" || f.kind === "celestia_validator") {
        config.min_signed_percent = whole("Signing rate", f.signedPercent, 1, 100);
        config.missed_blocks = whole("Consecutive misses", f.missed, 1, 20);
        if (f.windowLimit) config.missed_window_limit = whole("Window misses", f.windowLimit, 1, 1000000);
      } else {
        config.max_lag = whole("Block lag", f.maxLag, 1, 1000000);
        if (f.minPeers) config.min_peers = whole("Minimum peers", f.minPeers, 1, 50);
      }
    }
    if (customKind) Object.assign(config, customConfig(customKind, custom));
    if (journey) {
      let steps: unknown;
      try { steps = JSON.parse(f.steps); } catch { throw new Error("The steps are not valid JSON"); }
      if (!Array.isArray(steps) || steps.length === 0) throw new Error("A journey needs at least one step");
      config.steps = steps;
    }
    if (f.kind === "icmp") {
      if (f.count !== "") config.count = whole("Packets per probe", f.count, 1, 10);
      if (f.maxLoss !== "") config.max_loss_percent = whole("Allowed packet loss", f.maxLoss, 0, 100);
      if (f.maxRtt !== "") config.max_rtt_ms = whole("Slowest average round trip", f.maxRtt, 1, 60000);
    } else if (f.kind === "smtp") {
      if (f.smtpMode === "tls") config.tls = true;
      if (f.smtpMode === "starttls") config.starttls = true;
    } else if (f.kind === "grpc") {
      if (f.service_name) config.service = f.service_name;
      if (f.tls) config.tls = true;
    } else if (f.kind === "postgres") {
      if (f.requireTls) config.require_tls = true;
    } else if (f.kind === "udp") {
      config.payload = f.payload;
      if (f.reply) config.expect = f.reply;
    } else if (f.kind === "redis" || f.kind === "mqtt") {
      if (f.tls) config.tls = true;
    } else if (f.kind === "host") {
      if (f.hostMetric.startsWith("load")) {
        if (f.maxPerCpu !== "") {
          const n = Number(f.maxPerCpu);
          if (!Number.isFinite(n) || n < 0.05 || n > 1000) throw new Error("Alert above (load per CPU) must be a number from 0.05 to 1000");
          config.max_per_cpu = n;
        }
      } else if (f.maxPercent !== "") config.max_percent = whole("Alert above (%)", f.maxPercent, 1, 100);
    } else if (f.kind === "libp2p") {
      if (f.minUp !== "") config.min_up = whole("Peers that must answer", f.minUp, 1, 50);
      if (f.minPeers !== "") config.min_peers = whole("Peers the list must name", f.minPeers, 1, 50);
    } else if (f.kind === "tls") {
      if (f.pinTxt.trim()) config.pin_txt = f.pinTxt.trim();
      if (f.warnDays !== "") config.warn_days = whole("Warning period", f.warnDays, 1, 365);
    } else if (f.kind === "domain") {
      if (f.warnDays !== "") config.warn_days = whole("Warning period", f.warnDays, 1, 365);
    }
    if (http) {
      if (f.method !== "GET") config.method = f.method;
      const codes = f.expect.split(",").map((s) => s.trim()).filter(Boolean).map(Number);
      if (codes.some((n) => !Number.isInteger(n))) throw new Error("Expected status codes must be numbers like 200, 204");
      if (codes.length) config.expect_status = codes;
      if (f.keyword) config.keyword = f.keyword;
      if (f.keywordAbsent) config.keyword_absent = f.keywordAbsent;
      if (f.jsonPath) {
        config.json_path = f.jsonPath;
        if (f.jsonEquals !== "") config.json_equals = f.jsonEquals;
      } else if (f.jsonEquals !== "") throw new Error("A JSON value to compare needs a JSON path");
      if (f.bodyRegex) config.body_regex = f.bodyRegex;
      for (const [key, label, value] of [["json_min", "JSON minimum", f.jsonMin], ["json_max", "JSON maximum", f.jsonMax]] as const) {
        if (value === "") continue;
        if (!f.jsonPath) throw new Error(`${label} needs a JSON path`);
        if (!Number.isFinite(Number(value))) throw new Error(`${label} must be a number`);
        config[key] = Number(value);
      }
      if (f.maxMs !== "") {
        const ms = Number(f.maxMs);
        if (!Number.isInteger(ms) || ms < 1 || ms > 60000) throw new Error("Slowest acceptable response must be a whole number of milliseconds, 1 to 60000");
        config.max_response_ms = ms;
      }
      if (f.maxTtfb !== "") config.max_ttfb_ms = whole("Slowest first byte", f.maxTtfb, 1, 60000);
      if (f.minBytes !== "") config.min_body_bytes = whole("Smallest acceptable response", f.minBytes, 1, 64 * 1024 * 1024);
      if (f.minKbps !== "") {
        if (Number(f.minBytes || 0) < 65536) throw new Error("Slowest transfer rate needs a smallest response of at least 65536 bytes, so the rate is measured over a real download");
        config.min_kbps = whole("Slowest transfer rate", f.minKbps, 1, 10000000);
      }
      const eh: Record<string, string> = {};
      for (const line of f.expectHeaders.split("\n").map((l) => l.trim()).filter(Boolean)) {
        const i = line.indexOf(":");
        if (i < 1 || !line.slice(i + 1).trim()) throw new Error(`Expected header "${line}" should look like Name: text`);
        eh[line.slice(0, i).trim()] = line.slice(i + 1).trim();
      }
      if (Object.keys(eh).length) config.expect_headers = eh;
      if (!f.follow) config.follow_redirects = false;
    }
    // Plain headers vs credentials: route by name.
    const plain: Record<string, string> = {};
    const secretHeaders: Record<string, string> = {};
    for (const r of [...rows, ...secretRows].filter((r) => r.name.trim())) {
      (sensitive.test(r.name) ? secretHeaders : plain)[r.name.trim()] = r.value;
    }
    if (http && Object.keys(plain).length) config.headers = plain;
    return { config, secretHeaders };
  }

  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    setBusy(true);
    setErr(null);
    try {
      const { config, secretHeaders } = build(new FormData(e.currentTarget));
      const secrets: Record<string, unknown> = {};
      if (ai && replaceCreds) {
        if (f.kind === "langfuse") {
          if (!cred.user.trim() || !cred.pass.trim()) throw new Error("Enter both Langfuse keys.");
          secrets.basic_auth = { username: cred.user.trim(), password: cred.pass.trim() };
        } else {
          if (!cred.token.trim()) throw new Error("Enter an API key.");
          secrets.bearer_token = cred.token.trim();
        }
      }
      if (journey && replaceCreds) {
        const vars: Record<string, string> = {};
        for (const r of varRows.filter((r) => r.name.trim())) vars[r.name.trim()] = r.value;
        if (Object.keys(vars).length) secrets.vars = vars;
      }
      if (http && replaceCreds) {
        if (auth === "basic") secrets.basic_auth = { username: cred.user, password: cred.pass };
        if (auth === "bearer") secrets.bearer_token = cred.token;
        if (Object.keys(secretHeaders).length) secrets.headers = secretHeaders;
      }
      if (customKind) {
        const vars = customSecrets(customKind, customSecretVals);
        if (Object.keys(vars).length) secrets.vars = vars;
      }
      const body: Record<string, unknown> = { name: f.name, interval_seconds: Number(f.interval), config };
      if (Object.keys(secrets).length) body.secrets = secrets;
      if (f.kind !== "external" && (!existing || (ai && initialRunFrom !== "own") || f.runFrom !== initialRunFrom || f.agentLabels !== initialLabels)) {
        if (!ai && f.runFrom === "hosted") {
          body.agent_selector = { hosted: "true" };
        } else if (!ai && f.runFrom.startsWith("loc:")) {
          body.agent_selector = { hosted_location: f.runFrom.slice(4) };
        } else {
          const sel: Record<string, string> = {};
          for (const part of f.agentLabels.split(",").map((s) => s.trim()).filter(Boolean)) {
            const i = part.indexOf("=");
            if (i < 1 || i === part.length - 1) throw new Error(`Label "${part}" should look like key=value`);
            sel[part.slice(0, i).trim()] = part.slice(i + 1).trim();
          }
          if (f.kind === "host" && !Object.keys(sel).length) throw new Error("Give the label that identifies the machine, for example host=db1");
          if (ai && ("hosted" in sel || "hosted_location" in sel)) throw new Error("AI checks require private agents.");
          body.agent_selector = sel;
        }
      }
      if (existing) {
        if (clearCreds) body.clear_secrets = true;
        await api("PATCH", `/checks/${existing.id}`, body);
      } else {
        let target = f.target;
        if (f.kind === "host") {
          const withPath = f.hostMetric === "disk" || f.hostMetric === "inodes";
          if (withPath && !f.hostPath.startsWith("/")) throw new Error("The path must be absolute, like /var/lib");
          if (oldAgent) throw new Error(oldAgent);
          target = withPath ? `${f.hostMetric}:${f.hostPath}` : f.hostMetric;
        }
        const made = await api<{ result_token?: string; result_url?: string }>("POST", "/checks", { ...body, kind: f.kind, target, service_id: f.service || services[0]?.id });
        if (made.result_token && onToken) {
          onToken({ check: f.name, token: made.result_token, url: made.result_url ?? "" });
          return;
        }
      }
      onDone();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }

  const rowEditor = (list: Row[], set: (r: Row[]) => void, valueType = "text") => (
    <div className="space-y-2">
      {list.map((r, i) => (
        <div key={i} className="grid grid-cols-[1fr_1fr_auto] gap-2">
          <Input aria-label="Header name" placeholder="Header" value={r.name} onChange={(e) => set(list.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
          <Input aria-label="Header value" type={valueType} autoComplete="off" placeholder="Value" value={r.value} onChange={(e) => set(list.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
          <Button type="button" variant="ghost" size="sm" aria-label="Remove header" onClick={() => set(list.filter((_, j) => j !== i))}>✕</Button>
        </div>
      ))}
      <Button type="button" variant="ghost" size="sm" onClick={() => set([...list, { name: "", value: "" }])}>+ Add header</Button>
    </div>
  );

  return (
    <form className="space-y-4" onSubmit={submit}>
      {err !== null && <ErrorNote error={err} />}
      <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Type">{(id) => <Select id={id} disabled={!!existing} value={f.kind} onChange={(e) => {
          const kind = e.target.value as Check["kind"];
          const reset = ai || Object.hasOwn(aiKinds, kind);
          if (reset) {
            setCred({ user: "", pass: "", token: "" });
            setMetric("cost_usd");
          }
          setF({ ...f, kind, ...(reset && { target: "", runFrom: "own" }), interval: kind === "domain" ? "86400" : kind === "status_feed" ? "300" : f.kind === "domain" ? "60" : f.interval });
        }}>
          {Object.entries(kindLabels).map(([k, label]) => <option key={k} value={k}>{label}</option>)}
          <optgroup label="AI monitoring">{Object.entries(aiKinds).map(([k, label]) => <option key={k} value={k}>{label}</option>)}</optgroup>
          {((customData?.kinds.length ?? 0) > 0 || customKind || (existing && f.kind.startsWith("custom:"))) && <optgroup label="From custom agents">{(customData?.kinds ?? []).map((k) => <option key={k.name} value={`custom:${k.name}`}>{k.title}</option>)}{existing && f.kind.startsWith("custom:") && !customKind && <option value={f.kind}>{f.kind}</option>}</optgroup>}</Select>}</Field>
        <Field label={f.kind === "external" ? "Expect a result every (seconds)" : "Every (seconds)"}>{(id) => <Input id={id} type="number" min={f.kind === "domain" ? 3600 : f.kind === "status_feed" ? 60 : f.kind === "external" ? 30 : 10} value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })} />}</Field>
      </div>
      {f.kind === "host" && !existing ? (
        <div className="space-y-3">
          <div className="grid grid-cols-2 gap-3">
            <Field label="Measure">{(id) => <Select id={id} value={f.hostMetric} onChange={(e) => setF({ ...f, hostMetric: e.target.value as typeof f.hostMetric })}><option value="cpu">CPU</option><option value="memory">Memory</option><option value="swap">Swap</option><option value="disk">Disk space</option><option value="inodes">Disk inodes</option><option value="load">Load average (1 min)</option><option value="load5">Load average (5 min)</option><option value="load15">Load average (15 min)</option></Select>}</Field>
            {(f.hostMetric === "disk" || f.hostMetric === "inodes") && <Field label="Path">{(id) => <Input id={id} className="font-mono" value={f.hostPath} onChange={(e) => setF({ ...f, hostPath: e.target.value })} />}</Field>}
          </div>
          <Field label="Machine (agent labels)" hint="Labels the agent was enrolled with, like host=db1. They must select exactly one agent, so give each machine its own label.">{(id) => <Input id={id} required className="font-mono" placeholder="host=db1" value={f.agentLabels} onChange={(e) => setF({ ...f, agentLabels: e.target.value })} />}</Field>
          {oldAgent && <p role="alert" className="text-sm text-amber-700 dark:text-amber-400">{oldAgent}</p>}
          <p className="text-xs text-slate-500">{kindHelp.host}</p>
        </div>
      ) : (
      <Field label={f.kind === "external" ? "Note" : customKind?.target_label || "Target"} hint={existing ? "The target cannot be changed; create a new check instead." : ai ? "HTTPS base URL without credentials. For OpenAI, include /v1." : http ? "Do not put credentials in the URL; use Authentication below." : kindHelp[f.kind as BuiltinKind]}>
        {(id) => <Input id={id} required={f.kind !== "external"} disabled={!!existing} placeholder={customKind ? customKind.target_placeholder : placeholder[f.kind as BuiltinKind]} value={f.target} onChange={(e) => setF({ ...f, target: e.target.value })} />}
      </Field>
      )}
      {showAgentLabels && (
        <Field label="Agent labels" hint={f.kind === "docker" ? "Select exactly one agent." : "Optional. Separate labels with commas."}>{(id) => <Input id={id} required={f.kind === "docker"} placeholder="host=db1" value={f.agentLabels} onChange={(e) => setF({ ...f, agentLabels: e.target.value })} />}</Field>
      )}
      {!ai && !["docker", "udp", "mqtt"].includes(f.kind) && f.kind !== "host" && f.kind !== "libp2p" && f.kind !== "external" && !f.kind.startsWith("custom:") && hostedData && hostedData.locations.length > 0 && (
        <Field label="Run from" hint={!hostedOn.length ? "Enable hosted locations on the Agents page to use them here." : f.kind === "cosmos_validator" || f.kind === "celestia_validator" ? "Select agents configured for this chain. Hosted validators use public mainnet data." : f.runFrom === "own" ? "Your own agents, or any agent that can reach the target." : "Shared locations only reach public addresses you have verified, at most once a minute. Turn locations on and verify domains from the Agents page."}>
          {(id) => (
            <Select id={id} value={f.runFrom} onChange={(e) => setF({ ...f, runFrom: e.target.value })}>
              <option value="own">My own agents</option>
              {(hostedOn.length > 0 || f.runFrom === "hosted") && <option value="hosted">All my hosted locations ({hostedOn.length})</option>}
              {f.runFrom.startsWith("loc:") && !hostedOn.some((l) => f.runFrom === `loc:${l.slug}`) && <option disabled value={f.runFrom}>{f.runFrom.slice(4)} (disabled)</option>}
              {hostedOn.map((l) => <option key={l.slug} value={`loc:${l.slug}`}>Hosted: {l.name}</option>)}
            </Select>
          )}
        </Field>
      )}
      {!existing && (
        <Field label="Service" hint="Incidents from this check open on this service.">{(id) => <Select id={id} value={f.service || services[0]?.id || ""} onChange={(e) => setF({ ...f, service: e.target.value })}>{services.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
      )}

      {f.kind === "status_feed" && (
        <Field label="Title contains (optional)" hint="Matches incident titles regardless of case. Use a dedicated vendor service and select it under Depends on for downstream services. Failed polls appear in history without changing incident state.">
          {(id) => <Input id={id} name="title_contains" maxLength={200} defaultValue={String(cfg.title_contains ?? "")} />}
        </Field>
      )}
      {ai && (
        <fieldset key={f.kind} className="space-y-3">
          <legend className="text-sm font-medium">Private agents only</legend>
          <p className="text-sm">Requires agent protocol 9 or later. Each matching agent runs this check independently.</p>
          {f.kind === "helicone" && <p className="text-sm">Choose a window with fewer than 1,000 requests. Larger windows fail to prevent incomplete totals.</p>}
          {f.kind === "llm" ? <>
            <p className="text-sm">Each run sends the prompt to the provider and may incur costs. Keep secrets out of the prompt and expected text.</p>
            <Field label="Model">{(id) => <Input id={id} name="model" required defaultValue={String(cfg.model ?? "")} />}</Field>
            <Field label="Test prompt">{(id) => <Textarea id={id} name="prompt" required defaultValue={String(cfg.prompt ?? "")} />}</Field>
            <Field label="Response must contain">{(id) => <Textarea id={id} name="expect_contains" required defaultValue={String(cfg.expect_contains ?? "")} />}</Field>
          </> : <>
            <Field label="Metric">{(id) => <Select id={id} value={metric} onChange={(e) => setMetric(e.target.value)}>
              {Object.entries(metrics).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
            </Select>}</Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Maximum" hint={metric === "spend_ratio" ? "2 means twice the spend of the previous equal window." : undefined}>{(id) => <Input key={metric} id={id} name="threshold" type="number" min={0} max={metric === "error_percent" ? 100 : undefined} step="any" required defaultValue={metric === cfg.metric ? String(cfg.threshold ?? "") : ""} />}</Field>
              <Field label="Window (minutes)">{(id) => <Input id={id} name="window_minutes" type="number" min={1} max={1440} required defaultValue={String(cfg.window_minutes ?? 60)} />}</Field>
            </div>
            {metric === "spend_ratio" && <Field label="Minimum spend (USD)">{(id) => <Input id={id} name="min_spend_usd" type="number" step="any" required defaultValue={String(cfg.min_spend_usd ?? "")} />}</Field>}
          </>}
          {hasCreds && <label className="text-sm"><input type="checkbox" checked={replaceCreds} onChange={(e) => setReplaceCreds(e.target.checked)} /> Replace saved credentials</label>}
          {replaceCreds && (f.kind === "langfuse" ? <>
            <Field label="Public key">{(id) => <Input id={id} required autoComplete="off" value={cred.user} onChange={(e) => setCred({ ...cred, user: e.target.value })} />}</Field>
            <Field label="Secret key">{(id) => <Input id={id} required type="password" autoComplete="new-password" value={cred.pass} onChange={(e) => setCred({ ...cred, pass: e.target.value })} />}</Field>
          </> : <Field label="API key">{(id) => <Input id={id} required type="password" autoComplete="new-password" value={cred.token} onChange={(e) => setCred({ ...cred, token: e.target.value })} />}</Field>)}
        </fieldset>
      )}
      {f.kind === "icmp" && (
        <div className="grid grid-cols-3 gap-3">
          <Field label="Packets per probe" hint="1–10, default 3.">{(id) => <Input id={id} inputMode="numeric" placeholder="3" value={f.count} onChange={(e) => setF({ ...f, count: e.target.value })} />}</Field>
          <Field label="Allowed loss (%)" hint="Default 50.">{(id) => <Input id={id} inputMode="numeric" placeholder="50" value={f.maxLoss} onChange={(e) => setF({ ...f, maxLoss: e.target.value })} />}</Field>
          <Field label="Slowest average (ms)">{(id) => <Input id={id} inputMode="numeric" value={f.maxRtt} onChange={(e) => setF({ ...f, maxRtt: e.target.value })} />}</Field>
        </div>
      )}
      {f.kind === "smtp" && (
        <Field label="Encryption">{(id) => <Select id={id} value={f.smtpMode} onChange={(e) => setF({ ...f, smtpMode: e.target.value })}><option value="none">None (plain port 25)</option><option value="starttls">Require STARTTLS (port 587)</option><option value="tls">Implicit TLS (port 465)</option></Select>}</Field>
      )}
      {f.kind === "grpc" && (
        <div className="grid grid-cols-2 gap-3">
          <Field label="Health service name" hint="Blank = the server as a whole.">{(id) => <Input id={id} value={f.service_name} onChange={(e) => setF({ ...f, service_name: e.target.value })} />}</Field>
          <label className="flex items-center gap-2 self-end pb-2 text-sm"><input type="checkbox" checked={f.tls} onChange={(e) => setF({ ...f, tls: e.target.checked })} /> Use TLS</label>
        </div>
      )}
      {f.kind === "postgres" && (
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.requireTls} onChange={(e) => setF({ ...f, requireTls: e.target.checked })} /> Fail when the server does not offer TLS</label>
      )}
      {f.kind === "udp" && (
        <>
          <Field label="Request text">{(id) => <Input required id={id} value={f.payload} onChange={(e) => setF({ ...f, payload: e.target.value })} />}</Field>
          <Field label="Exact reply (optional)">{(id) => <Input id={id} value={f.reply} onChange={(e) => setF({ ...f, reply: e.target.value })} />}</Field>
        </>
      )}
      {(f.kind === "redis" || f.kind === "mqtt") && (
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.tls} onChange={(e) => setF({ ...f, tls: e.target.checked })} /> Use TLS</label>
      )}
      {f.kind === "host" && (
        f.hostMetric.startsWith("load")
          ? <Field label="Alert above (load per CPU)" hint="The load average divided by the number of CPUs. 1 means every CPU is always busy. Default 1.">{(id) => <Input id={id} inputMode="decimal" placeholder="1" value={f.maxPerCpu} onChange={(e) => setF({ ...f, maxPerCpu: e.target.value })} />}</Field>
          : <Field label="Alert above (% used)" hint="Default 90.">{(id) => <Input id={id} inputMode="numeric" placeholder="90" value={f.maxPercent} onChange={(e) => setF({ ...f, maxPercent: e.target.value })} />}</Field>
      )}
      {(f.kind === "cosmos_validator" || f.kind === "celestia_validator" || f.kind === "celestia_node") && (
        <div className="grid gap-3 sm:grid-cols-3">
          <Field label="Maximum head age (s)">{(id) => <Input id={id} type="number" min={5} max={86400} required value={f.maxAge} onChange={(e) => setF({ ...f, maxAge: e.target.value })} />}</Field>
          {f.kind === "cosmos_validator" || f.kind === "celestia_validator" ? <>
            <Field label="Consecutive misses">{(id) => <Input id={id} type="number" min={1} max={20} required value={f.missed} onChange={(e) => setF({ ...f, missed: e.target.value })} />}</Field>
            <Field label="Minimum signed (%)" hint="After 100 continuous blocks.">{(id) => <Input id={id} type="number" min={1} max={100} required value={f.signedPercent} onChange={(e) => setF({ ...f, signedPercent: e.target.value })} />}</Field>
            <Field label="Slashing window misses" hint="Optional threshold for the chain’s missed block counter.">{(id) => <Input id={id} type="number" min={1} value={f.windowLimit} onChange={(e) => setF({ ...f, windowLimit: e.target.value })} />}</Field>
          </> : <>
            <Field label="Alert at lag (blocks)">{(id) => <Input id={id} type="number" min={1} required value={f.maxLag} onChange={(e) => setF({ ...f, maxLag: e.target.value })} />}</Field>
            <Field label="Minimum peers" hint="Optional. Requires /net_info.">{(id) => <Input id={id} type="number" min={1} max={50} value={f.minPeers} onChange={(e) => setF({ ...f, minPeers: e.target.value })} />}</Field>
          </>}
        </div>
      )}
      {f.kind === "libp2p" && (
        <div className="grid grid-cols-2 gap-3">
          <Field label="Peers that must answer" hint="Default: every dialable peer.">{(id) => <Input id={id} inputMode="numeric" placeholder="all" value={f.minUp} onChange={(e) => setF({ ...f, minUp: e.target.value })} />}</Field>
          <Field label="Peers the list must name" hint="Fails if the list shrinks below this.">{(id) => <Input id={id} inputMode="numeric" placeholder="3" value={f.minPeers} onChange={(e) => setF({ ...f, minPeers: e.target.value })} />}</Field>
        </div>
      )}
      {f.kind === "tls" && (
        <div className="grid grid-cols-2 gap-3">
          <Field label="Pinned in DNS TXT record" hint="Name of a TXT record holding the certificate's SHA-256. Fails when it differs.">{(id) => <Input id={id} className="font-mono" placeholder="pin.example.com" value={f.pinTxt} onChange={(e) => setF({ ...f, pinTxt: e.target.value })} />}</Field>
          <Field label="Warn when fewer than (days) remain" hint="Off unless set.">{(id) => <Input id={id} inputMode="numeric" placeholder="14" value={f.warnDays} onChange={(e) => setF({ ...f, warnDays: e.target.value })} />}</Field>
        </div>
      )}
      {f.kind === "domain" && (
        <Field label="Warn when fewer than (days) remain" hint="Default 30.">{(id) => <Input id={id} inputMode="numeric" placeholder="30" value={f.warnDays} onChange={(e) => setF({ ...f, warnDays: e.target.value })} />}</Field>
      )}

      {customKind && (
        <CustomFields kind={customKind} values={custom} onChange={setCustom} secretValues={customSecretVals} onSecretChange={setCustomSecretVals}
          labels={f.agentLabels} onLabels={(v) => setF({ ...f, agentLabels: v })} hasSecrets={!!existing?.secrets?.var_names?.length} />
      )}
      {journey && (
        <>
          <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">Steps</legend>
            <Field label="Steps (JSON)" hint="Up to 10, in order. Each has a url (a path such as /login), and optionally method, headers, body, expect_status, keyword, json_path with json_equals, max_ms, timeout_ms and extract. extract takes values from the response as json:$.path or header:Name; later steps use them as {{var.name}}. Secret variables below are {{secret.name}}.">
              {(id) => <Textarea id={id} rows={14} spellCheck={false} className="font-mono text-xs" value={f.steps} onChange={(e) => setF({ ...f, steps: e.target.value })} />}
            </Field>
            <p className="text-xs text-slate-500">The check&apos;s timeout (default 10 s) is the limit for the whole journey. Extracted values and secrets are never stored in results or shown in alerts.</p>
          </fieldset>
          <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">Secret variables</legend>
            {existing && hasCreds && !replaceCreds ? (
              <div className="space-y-2 text-sm">
                <p>Variables are set{(existing.secrets?.var_names?.length ?? 0) > 0 && <>: <span className="font-mono">{existing.secrets!.var_names!.join(", ")}</span></>}. They are stored encrypted and cannot be shown again.</p>
                {clearCreds ? <p className="text-amber-800 dark:text-amber-400">They will be removed when you save.</p> : (
                  <div className="flex gap-2">
                    <Button type="button" variant="secondary" size="sm" onClick={() => setReplaceCreds(true)}>Replace…</Button>
                    <Button type="button" variant="ghost" size="sm" onClick={() => setClearCreds(true)}>Remove</Button>
                  </div>
                )}
              </div>
            ) : (
              <>
                <div className="space-y-2">
                  {varRows.map((r, i) => (
                    <div key={i} className="grid grid-cols-[1fr_1fr_auto] gap-2">
                      <Input aria-label="Variable name" placeholder="password" value={r.name} onChange={(e) => setVarRows(varRows.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)))} />
                      <Input aria-label="Variable value" type="password" autoComplete="new-password" placeholder="Value" value={r.value} onChange={(e) => setVarRows(varRows.map((x, j) => (j === i ? { ...x, value: e.target.value } : x)))} />
                      <Button type="button" variant="ghost" size="sm" aria-label="Remove variable" onClick={() => setVarRows(varRows.filter((_, j) => j !== i))}>✕</Button>
                    </div>
                  ))}
                  <Button type="button" variant="ghost" size="sm" onClick={() => setVarRows([...varRows, { name: "", value: "" }])}>+ Add variable</Button>
                </div>
                <p className="text-xs text-slate-500">Use them in steps as {"{{secret.name}}"}. Stored encrypted and never shown again. They are sent to every agent that runs this check, so scope it to agents you trust.</p>
              </>
            )}
          </fieldset>
        </>
      )}
      {http && (
        <>
          <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">What counts as healthy</legend>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Method">{(id) => <Select id={id} value={f.method} onChange={(e) => setF({ ...f, method: e.target.value })}>{["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"].map((m) => <option key={m}>{m}</option>)}</Select>}</Field>
              <Field label="Status codes" hint="Blank = any 2xx/3xx.">{(id) => <Input id={id} placeholder="200, 204" value={f.expect} onChange={(e) => setF({ ...f, expect: e.target.value })} />}</Field>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Body contains">{(id) => <Input id={id} value={f.keyword} onChange={(e) => setF({ ...f, keyword: e.target.value })} />}</Field>
              <Field label="Body must not contain">{(id) => <Input id={id} value={f.keywordAbsent} onChange={(e) => setF({ ...f, keywordAbsent: e.target.value })} />}</Field>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <Field label="JSON path" hint="e.g. $.status">{(id) => <Input id={id} placeholder="$.status" value={f.jsonPath} onChange={(e) => setF({ ...f, jsonPath: e.target.value })} />}</Field>
              <Field label="…equals">{(id) => <Input id={id} placeholder="ok" value={f.jsonEquals} onChange={(e) => setF({ ...f, jsonEquals: e.target.value })} />}</Field>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <Field label="…at least" hint="Needs a JSON path.">{(id) => <Input id={id} inputMode="decimal" value={f.jsonMin} onChange={(e) => setF({ ...f, jsonMin: e.target.value })} />}</Field>
              <Field label="…at most">{(id) => <Input id={id} inputMode="decimal" value={f.jsonMax} onChange={(e) => setF({ ...f, jsonMax: e.target.value })} />}</Field>
            </div>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Body matches pattern" hint="Regular expression (RE2).">{(id) => <Input id={id} className="font-mono" placeholder="build-\\d+" value={f.bodyRegex} onChange={(e) => setF({ ...f, bodyRegex: e.target.value })} />}</Field>
              <Field label="Slowest acceptable response (ms)" hint="Slower than this counts as down.">{(id) => <Input id={id} inputMode="numeric" placeholder="2000" value={f.maxMs} onChange={(e) => setF({ ...f, maxMs: e.target.value })} />}</Field>
            </div>
            <div className="grid grid-cols-3 gap-3">
              <Field label="Slowest first byte (ms)" hint="Time until the server starts answering.">{(id) => <Input id={id} inputMode="numeric" placeholder="500" value={f.maxTtfb} onChange={(e) => setF({ ...f, maxTtfb: e.target.value })} />}</Field>
              <Field label="Smallest response (bytes)" hint="Downloads at least this much. Max 64 MiB.">{(id) => <Input id={id} inputMode="numeric" placeholder="1048576" value={f.minBytes} onChange={(e) => setF({ ...f, minBytes: e.target.value })} />}</Field>
              <Field label="Slowest transfer (kbit/s)" hint="Needs 65536 bytes or more above.">{(id) => <Input id={id} inputMode="numeric" placeholder="2000" value={f.minKbps} onChange={(e) => setF({ ...f, minKbps: e.target.value })} />}</Field>
            </div>
            <Field label="Response headers must contain" hint="One per line, as Name: text.">{(id) => <Textarea id={id} rows={2} className="font-mono" placeholder="Content-Type: json" value={f.expectHeaders} onChange={(e) => setF({ ...f, expectHeaders: e.target.value })} />}</Field>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.follow} onChange={(e) => setF({ ...f, follow: e.target.checked })} /> Follow redirects</label>
          </fieldset>

          <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">Request headers</legend>
            {rowEditor(rows, setRows)}
            <p className="text-xs text-slate-500">Names that look like credentials (Authorization, X-Api-Key, Cookie…) are not allowed here; add them under Authentication.</p>
          </fieldset>

          <fieldset className="space-y-3 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">Authentication</legend>
            {existing && hasCreds && !replaceCreds ? (
              <div className="space-y-2 text-sm">
                <p>Credentials are set{existing.secrets?.basic_auth ? " (basic auth)" : existing.secrets?.bearer_token ? " (bearer token)" : ""}
                  {(existing.secrets?.header_names?.length ?? 0) > 0 && <> and headers <span className="font-mono">{existing.secrets!.header_names!.join(", ")}</span></>}. They are stored encrypted and cannot be shown again.</p>
                {clearCreds ? <p className="text-amber-800 dark:text-amber-400">They will be removed when you save.</p> : (
                  <div className="flex gap-2">
                    <Button type="button" variant="secondary" size="sm" onClick={() => setReplaceCreds(true)}>Replace…</Button>
                    <Button type="button" variant="ghost" size="sm" onClick={() => setClearCreds(true)}>Remove</Button>
                  </div>
                )}
              </div>
            ) : (
              <>
                <Field label="Method">{(id) => <Select id={id} value={auth} onChange={(e) => setAuth(e.target.value as typeof auth)}><option value="none">None</option><option value="basic">Basic auth</option><option value="bearer">Bearer token</option></Select>}</Field>
                {auth === "basic" && (
                  <div className="grid grid-cols-2 gap-3">
                    <Field label="Username">{(id) => <Input id={id} autoComplete="off" value={cred.user} onChange={(e) => setCred({ ...cred, user: e.target.value })} />}</Field>
                    <Field label="Password">{(id) => <Input id={id} type="password" autoComplete="new-password" value={cred.pass} onChange={(e) => setCred({ ...cred, pass: e.target.value })} />}</Field>
                  </div>
                )}
                {auth === "bearer" && <Field label="Token">{(id) => <Input id={id} type="password" autoComplete="new-password" value={cred.token} onChange={(e) => setCred({ ...cred, token: e.target.value })} />}</Field>}
                <div>
                  <p className="mb-1 text-sm font-medium">Secret headers</p>
                  {rowEditor(secretRows, setSecretRows, "password")}
                </div>
                <p className="text-xs text-slate-500">Stored encrypted and never shown again. They are sent to every agent that runs this check, so scope the check to agents you trust.</p>
              </>
            )}
          </fieldset>
        </>
      )}
      <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onCancel}>Cancel</Button><Button type="submit" loading={busy}>{existing ? "Save" : "Create"}</Button></div>
    </form>
  );
}
