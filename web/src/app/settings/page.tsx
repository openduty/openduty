"use client";

import Link from "next/link";
import { Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, CopyField, EmptyState, ErrorNote, Field, Input, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ContactMethod, NotificationRule, TwoFactorStatus } from "@/lib/api";
import { dur } from "@/lib/format";
import { useAuth } from "@/lib/auth";
import { DeviceNotifications } from "@/components/device-notifications";
import { SlackLink } from "@/components/slack-link";
import { TelegramLink } from "@/components/telegram-link";

const kinds = [
  ["email", "Email", "you@example.com"], ["sms", "SMS", "+4915112345678"], ["voice", "Phone call", "+4915112345678"],
  ["telegram", "Telegram", "chat id (easier: link Telegram below)"], ["slack_dm", "Slack DM webhook", "https://hooks.slack.com/…"],
  ["pushover", "Pushover", "user key"], ["ntfy", "ntfy topic", "https://ntfy.sh/your-topic"],
  ["discord", "Discord", "https://discord.com/api/webhooks/…"], ["teams", "Microsoft Teams", "https://…logic.azure.com/workflows/…"],
  ["gchat", "Google Chat", "https://chat.googleapis.com/v1/spaces/…"], ["matrix", "Matrix room", "!roomid:example.org"], ["mattermost", "Mattermost", "https://chat.example.com/hooks/…"],
  ["webhook", "Custom webhook", "https://hooks.example.com/openduty"],
] as const;

const providers: Record<string, string> = {
  email: "SMTP or Cloudflare Email", sms: "Twilio or Vonage", voice: "Twilio or Vonage",
  telegram: "Telegram bot token", pushover: "Pushover app token", matrix: "Matrix homeserver and access token",
};

export default function Settings() {
  const toast = useToast();
  const { me } = useAuth();
  const { data: cm, mutate: mcm } = useSWR<{ contact_methods: ContactMethod[] }>("/me/contact-methods", fetcher);
  const { data: nr, error, mutate: mnr } = useSWR<{ notification_rules: NotificationRule[] }>("/me/notification-rules", fetcher);
  const { data: report, error: reportError } = useSWR<{ workers: number; channels: Record<string, number> }>("/me/notification-channels", fetcher, { refreshInterval: 30000 });
  function availability(k: string) {
    if (!providers[k]) return "URL only";
    if (reportError || !report?.workers) return "Unknown";
    const count = report.channels[k];
    if (!count) return "Not configured";
    return count === report.workers ? "Configured" : "Some workers only";
  }
  const [kind, setKind] = useState("email");
  const [addr, setAddr] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [rule, setRule] = useState({ method: "", delay: "0", urgency: "high" });
  const methods = cm?.contact_methods ?? [];
  const label = (id: string) => { const m = methods.find((x) => x.id === id); return m ? `${m.kind} ${m.address}` : "—"; };

  async function remove(path: string, after: () => unknown) {
    try { await api("DELETE", path); after(); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  return (
    <>
      <PageHeader title="My settings" description="How and when OpenDuty reaches you. Addresses are shown masked." />
      <div className="grid gap-6 lg:grid-cols-2">
        <div className="space-y-6">
        <Card>
          <CardHeader title={<span id="contacts">Contact methods</span>} />
          <p id="test-contact" className="px-4 pt-3 text-sm">Use Send test to send a real notification. {me.can.respond && <Link className="underline" href="/incidents/?new=1">Trigger a test incident</Link>}</p>
          {!cm ? <Spinner /> : methods.length === 0 ? <EmptyState title="None yet">Add at least one so you can be notified.</EmptyState> : (
            <ul className="divide-y divide-slate-100 dark:divide-slate-800">
              {methods.map((m) => (
                <li key={m.id} className="flex items-center justify-between px-4 py-2.5 text-sm">
                  <span className="min-w-0 break-words"><Badge>{m.kind}</Badge> {providers[m.kind] && availability(m.kind)} <span className="ml-2 font-mono text-xs">{m.address}</span></span>
                  <TestContact id={m.id} />
                  <button aria-label={`Remove ${m.kind}`} onClick={() => remove(`/me/contact-methods/${m.id}`, mcm)} className="rounded p-1.5 text-slate-400 hover:bg-slate-100 hover:text-red-600 dark:hover:bg-slate-800"><Trash2 className="h-4 w-4" /></button>
                </li>
              ))}
            </ul>
          )}
          <form className="space-y-3 border-t border-slate-200 p-4 dark:border-slate-800" onSubmit={async (e) => {
            e.preventDefault(); setErr(null);
            try { await api("POST", "/me/contact-methods", { kind, address: addr }); setAddr(""); mcm(); toast("Contact method added"); } catch (x) { setErr(x); }
          }}>
            {err !== null && <ErrorNote error={err} />}
            <div className="grid gap-2 sm:grid-cols-3">
              <Field label="Type">{(id) => <Select id={id} value={kind} onChange={(e) => setKind(e.target.value)}>{kinds.map(([k, l]) => <option key={k} value={k}>{l} · {availability(k)}</option>)}</Select>}</Field>
              <div className="sm:col-span-2"><Field label="Address">{(id) => <Input id={id} required value={addr} placeholder={kinds.find((k) => k[0] === kind)?.[2]} onChange={(e) => setAddr(e.target.value)} />}</Field></div>
            </div>
            <p role="status" className="text-sm text-slate-600 dark:text-slate-400">
              {providers[kind] ? `Requires ${providers[kind]} on openduty-notify. ${availability(kind)}.` : "Use the destination URL. No provider credentials are needed on the worker."}
              {(reportError || !report?.workers) && " No recent worker report available. Delivery is unknown."}
            </p>
            <Button type="submit" size="sm">Add</Button>
          </form>
        </Card>
        <DeviceNotifications methods={methods} rules={nr?.notification_rules ?? []} refresh={mcm} />
        <SlackLink />
        <TelegramLink />
        </div>

        <Card>
          <CardHeader title={<span id="rules">Notification rules</span>} subtitle="Applied in order after an incident reaches you." />
          {error ? <div className="p-4"><ErrorNote error={error} /></div> : !nr ? <Spinner /> : nr.notification_rules.length === 0 ? <EmptyState title="No rules">Without a rule you will not be notified.</EmptyState> : (
            <ul className="divide-y divide-slate-100 dark:divide-slate-800">
              {nr.notification_rules.map((r) => (
                <li key={r.id} className="flex items-center justify-between px-4 py-2.5 text-sm">
                  <span>{r.delay_seconds === 0 ? "Immediately" : `After ${dur(r.delay_seconds)}`} → {label(r.contact_method_id)} <Badge tone={r.urgency === "high" ? "violet" : "slate"}>{r.urgency}</Badge></span>
                  <button aria-label="Remove rule" onClick={() => remove(`/me/notification-rules/${r.id}`, mnr)} className="rounded p-1.5 text-slate-400 hover:bg-slate-100 hover:text-red-600 dark:hover:bg-slate-800"><Trash2 className="h-4 w-4" /></button>
                </li>
              ))}
            </ul>
          )}
          <form className="space-y-3 border-t border-slate-200 p-4 dark:border-slate-800" onSubmit={async (e) => {
            e.preventDefault();
            try { await api("POST", "/me/notification-rules", { contact_method_id: rule.method || methods[0]?.id, delay_seconds: Number(rule.delay) * 60, urgency: rule.urgency }); mnr(); toast("Rule added"); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
          }}>
            <div className="grid grid-cols-3 gap-2">
              <Field label="Contact">{(id) => <Select id={id} value={rule.method || methods[0]?.id || ""} onChange={(e) => setRule({ ...rule, method: e.target.value })}>{methods.map((m) => <option key={m.id} value={m.id}>{m.kind} {m.address}</option>)}</Select>}</Field>
              <Field label="After (min)">{(id) => <Input id={id} type="number" min={0} value={rule.delay} onChange={(e) => setRule({ ...rule, delay: e.target.value })} />}</Field>
              <Field label="For">{(id) => <Select id={id} value={rule.urgency} onChange={(e) => setRule({ ...rule, urgency: e.target.value })}><option value="high">High urgency</option><option value="low">Low urgency</option></Select>}</Field>
            </div>
            <Button type="submit" size="sm" disabled={methods.length === 0}>Add rule</Button>
          </form>
        </Card>
        <ReminderCard methods={methods} />
        <CalendarCard />
        <PasswordCard />
        <TwoFactorCard />
        {me.instance_admin && <RegistrationCard />}
        {me.instance_admin && <AdministratorsCard />}
      </div>
    </>
  );
}

// Kinds a reminder can go by: plain text that reads well without an incident behind it.
const reminderKinds = ["email", "sms", "ntfy", "pushover", "telegram", "slack_dm"];
const leadOptions = [[15, "15 minutes"], [30, "30 minutes"], [60, "1 hour"], [120, "2 hours"], [240, "4 hours"], [720, "12 hours"], [1440, "1 day"]] as const;

function ReminderCard({ methods }: { methods: ContactMethod[] }) {
  const toast = useToast();
  const { data, mutate } = useSWR<{ enabled: boolean; minutes_before?: number; contact_method_id?: string; kind?: string }>("/me/shift-reminder", fetcher);
  const usable = methods.filter((m) => reminderKinds.includes(m.kind));
  const [mins, setMins] = useState<number | null>(null);
  const [method, setMethod] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const curMins = mins ?? data?.minutes_before ?? 60;
  const curMethod = method || data?.contact_method_id || usable[0]?.id || "";
  const lead = leadOptions.some(([m]) => m === curMins) ? leadOptions : [...leadOptions, [curMins, `${curMins} minutes`] as const];
  return (
    <Card>
      <CardHeader title="Shift reminders" subtitle="A message shortly before your on-call shift begins." />
      <form className="space-y-3 p-4" onSubmit={async (e) => {
        e.preventDefault(); setErr(null);
        try { await api("PUT", "/me/shift-reminder", { minutes_before: curMins, contact_method_id: curMethod }); setMins(null); setMethod(""); mutate(); toast("Reminder saved"); } catch (x) { setErr(x); }
      }}>
        {err !== null && <ErrorNote error={err} />}
        {!data ? <Spinner /> : usable.length === 0 ? (
          <p className="text-sm text-slate-600 dark:text-slate-400">Add an email, SMS, ntfy, Pushover, Telegram or Slack contact method first. Phone calls and app pushes are kept for pages.</p>
        ) : (
          <>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Remind me">{(id) => <Select id={id} value={curMins} onChange={(e) => setMins(Number(e.target.value))}>{lead.map(([m, l]) => <option key={m} value={m}>{l} before</option>)}</Select>}</Field>
              <Field label="By">{(id) => <Select id={id} value={curMethod} onChange={(e) => setMethod(e.target.value)}>{usable.map((m) => <option key={m.id} value={m.id}>{m.kind} {m.address}</option>)}</Select>}</Field>
            </div>
            <div className="flex items-center gap-2">
              <Button type="submit" size="sm">{data.enabled ? "Update" : "Turn on"}</Button>
              {data.enabled && <Button type="button" size="sm" variant="ghost" onClick={async () => { try { await api("DELETE", "/me/shift-reminder"); mutate(); toast("Reminders turned off"); } catch (x) { setErr(x); } }}>Turn off</Button>}
              {data.enabled && <Badge tone="green">On</Badge>}
            </div>
          </>
        )}
      </form>
    </Card>
  );
}

// A secret address for subscribing to your on-call shifts from a calendar app. Only a hash is kept,
// so the address is shown once, when it is made.
function CalendarCard() {
  const toast = useToast();
  const { data, mutate } = useSWR<{ enabled: boolean; created_at: string | null }>("/me/ical", fetcher);
  const [url, setUrl] = useState<string | null>(null);
  const [err, setErr] = useState<unknown>(null);
  async function make() {
    if (data?.enabled && !confirm("This replaces your current calendar address. Calendars subscribed to the old one will stop updating.")) return;
    setErr(null);
    try { const r = await api<{ url: string }>("POST", "/me/ical"); setUrl(r.url); mutate(); } catch (x) { setErr(x); }
  }
  async function revoke() {
    if (!confirm("Stop sharing your calendar? Calendars subscribed to it will stop updating.")) return;
    try { await api("DELETE", "/me/ical"); setUrl(null); mutate(); toast("Calendar address revoked"); } catch (x) { setErr(x); }
  }
  return (
    <Card>
      <CardHeader title="Calendar" subtitle="See your on-call shifts in Google Calendar, Apple Calendar or Outlook." />
      <div className="space-y-3 p-4 text-sm">
        {err !== null && <ErrorNote error={err} />}
        {url && (
          <div className="space-y-2">
            <p className="text-slate-600 dark:text-slate-400">Copy this address now. It is not shown again, and anyone who has it can see your shifts.</p>
            <CopyField value={url} />
          </div>
        )}
        {!data ? <Spinner /> : (
          <>
            {data.enabled && !url && <p className="text-slate-600 dark:text-slate-400">A calendar address is active. It cannot be shown again; make a new one if you lost it.</p>}
            {!data.enabled && <p className="text-slate-600 dark:text-slate-400">No calendar address yet.</p>}
            <div className="flex gap-2">
              <Button size="sm" onClick={make}>{data.enabled ? "Make a new address" : "Make calendar address"}</Button>
              {data.enabled && <Button size="sm" variant="ghost" onClick={revoke}>Revoke</Button>}
            </div>
          </>
        )}
      </div>
    </Card>
  );
}

function TestContact({ id }: { id: string }) {
  const [delivery, setDelivery] = useState("");
  const [busy, setBusy] = useState(false);
  const toast = useToast();
  const path = `/me/contact-methods/${id}/test`;
  const { data, error } = useSWR<{ state: string; error: string }>(delivery ? `${path}/${delivery}` : null, fetcher, {
    refreshInterval: result => result?.state === "pending" ? 2000 : 0,
  });
  const pending = delivery && !error && (!data || data.state === "pending");
  return <div className="ml-auto space-y-1 px-2 text-right">
    <Button size="sm" variant="secondary" disabled={busy || !!pending} onClick={async () => {
      setBusy(true);
      try {
        const result = await api<{ id: string }>("POST", path);
        setDelivery(result.id);
      } catch (x) { toast(x instanceof Error ? x.message : "Could not queue test", "err"); }
      finally { setBusy(false); }
    }}>Send test</Button>
    <p role="status" className="max-w-56 break-words text-xs">{error ? "Cannot check delivery" : pending ? "Queued for delivery" : data?.error || data?.state}</p>
  </div>;
}

function PasswordCard() {
  const { data } = useSWR<{ password: boolean }>("/auth/config", fetcher);
  const [error, setError] = useState<unknown>(null);
  if (!data?.password) return null;
  return <Card>
    <CardHeader title="Change password" subtitle="Changing your password signs you out on all devices." />
    <form method="post" className="space-y-3 p-4" onSubmit={async e => {
      e.preventDefault();
      try {
        await api("POST", "/me/password", Object.fromEntries(new FormData(e.currentTarget)));
        window.location.replace("/app/login/");
      } catch (x) { setError(x); }
    }}>
      <Field label="Current password">{id => <Input id={id} type="password" autoComplete="current-password" name="current" required />}</Field>
      <Field label="New password">{id => <Input id={id} type="password" autoComplete="new-password" name="password" minLength={8} maxLength={200} required />}</Field>
      {error !== null && <ErrorNote error={error} />}
      <Button type="submit">Change password</Button>
    </form>
  </Card>;
}

function TwoFactorCard() {
  const toast = useToast();
  const { data: st, mutate } = useSWR<TwoFactorStatus>("/me/two-factor", fetcher);
  const [setup, setSetup] = useState<{ secret: string; uri: string } | null>(null);
  const [codes, setCodes] = useState<string[] | null>(null);
  const [code, setCode] = useState("");
  const [mode, setMode] = useState<"" | "regenerate" | "disable">("");
  const [err, setErr] = useState<unknown>(null);

  const guard = async (fn: () => Promise<void>) => {
    setErr(null);
    try { await fn(); } catch (x) { setErr(x); }
  };
  const reset = () => { setSetup(null); setCode(""); setMode(""); setErr(null); };

  return (
    <Card>
      <CardHeader title="Two-factor authentication" subtitle="Ask for a code from an authenticator app after your password. Signing in through single sign-on is protected by your identity provider instead." />
      <div className="space-y-3 p-4">
        {!st ? <Spinner /> : !st.available ? (
          <p className="text-sm text-slate-500">Not available: the server has no OPENDUTY_SIGNING_SECRET, which is needed to keep authenticator secrets safe.</p>
        ) : (
          <>
            <p className="text-sm">
              {st.enabled ? <><Badge tone="green">On</Badge> <span className="ml-2 text-slate-500">{st.recovery_left} recovery code{st.recovery_left === 1 ? "" : "s"} left</span></> : <Badge tone="slate">Off</Badge>}
            </p>
            {err !== null && <ErrorNote error={err} />}
            {codes && (
              <div className="space-y-2 rounded border border-amber-300 bg-amber-50 p-3 text-sm dark:border-amber-800 dark:bg-amber-950">
                <p className="font-medium">Save these recovery codes now. They are shown once, and each works once if you lose your authenticator.</p>
                <pre className="select-all font-mono text-sm">{codes.join("\n")}</pre>
                <Button size="sm" variant="secondary" onClick={() => setCodes(null)}>I have saved them</Button>
              </div>
            )}
            {!st.enabled && !setup && !codes && (
              <Button size="sm" onClick={() => guard(async () => { setSetup(await api("POST", "/me/two-factor/setup")); })}>Set up</Button>
            )}
            {!st.enabled && setup && (
              <form className="space-y-3" onSubmit={(e) => { e.preventDefault(); void guard(async () => {
                const r = await api<{ recovery_codes: string[] }>("POST", "/me/two-factor/enable", { code: code.trim() });
                setCodes(r.recovery_codes); reset(); await mutate(); toast("Two-factor authentication is on");
              }); }}>
                <p className="text-sm text-slate-600 dark:text-slate-300">Add this account to your authenticator app by entering the key (or opening the link on your phone), then type the 6-digit code it shows.</p>
                <CopyField value={setup.secret} />
                <a className="block break-all text-xs text-brand-600 underline dark:text-brand-400" href={setup.uri}>{setup.uri}</a>
                <Field label="Code">{(id) => <Input id={id} inputMode="numeric" autoComplete="one-time-code" required value={code} onChange={(e) => setCode(e.target.value)} />}</Field>
                <div className="flex gap-2"><Button type="submit" size="sm">Turn on</Button><Button type="button" size="sm" variant="ghost" onClick={reset}>Cancel</Button></div>
              </form>
            )}
            {st.enabled && !mode && !codes && (
              <div className="flex gap-2">
                <Button size="sm" variant="secondary" onClick={() => { setErr(null); setMode("regenerate"); }}>New recovery codes</Button>
                <Button size="sm" variant="danger" onClick={() => { setErr(null); setMode("disable"); }}>Turn off</Button>
              </div>
            )}
            {st.enabled && mode && (
              <form className="space-y-3" onSubmit={(e) => { e.preventDefault(); void guard(async () => {
                if (mode === "disable") { await api("POST", "/me/two-factor/disable", { code: code.trim() }); toast("Two-factor authentication is off"); reset(); }
                else { const r = await api<{ recovery_codes: string[] }>("POST", "/me/two-factor/recovery-codes", { code: code.trim() }); setCodes(r.recovery_codes); reset(); }
                await mutate();
              }); }}>
                <Field label={mode === "disable" ? "Code to turn it off" : "Code for new recovery codes"} hint="A code from your app, or a recovery code.">{(id) => <Input id={id} autoComplete="one-time-code" required autoFocus value={code} onChange={(e) => setCode(e.target.value)} />}</Field>
                <div className="flex gap-2"><Button type="submit" size="sm" variant={mode === "disable" ? "danger" : "primary"}>{mode === "disable" ? "Turn off" : "Generate"}</Button><Button type="button" size="sm" variant="ghost" onClick={reset}>Cancel</Button></div>
              </form>
            )}
          </>
        )}
      </div>
    </Card>
  );
}

type InstanceSettings = {
  registration_open: boolean; registration_default: boolean; registration_changed_in_app: boolean;
  registration_verify_email: boolean; registration_verify_default: boolean; registration_verify_changed_in_app: boolean;
  /** The server has a signing secret, which the confirmation links need. */
  can_verify_email: boolean;
  blocked_domains: string[]; blocked_domains_from_server: string[];
  captcha: boolean;
  default_quotas: Record<string, number | null>; quota_keys: string[];
};

const quotaLabels: Record<string, string> = { services: "Services", checks: "Checks", members: "People" };

/** Installation-wide: shown only to the people who run this installation. */
function RegistrationCard() {
  const toast = useToast();
  const { data, error, mutate } = useSWR<InstanceSettings>("/instance/settings", fetcher);
  const [busy, setBusy] = useState(false);
  const [domains, setDomains] = useState<string | null>(null);
  const [quotas, setQuotas] = useState<Record<string, string>>({});
  const [formErr, setFormErr] = useState<unknown>(null);

  // Sends only what changed, and shows what the server stored.
  async function save(patch: Record<string, unknown>, done: string) {
    setBusy(true);
    setFormErr(null);
    try {
      await mutate(await api<InstanceSettings>("PUT", "/instance/settings", patch), { revalidate: false });
      toast(done);
      return true;
    } catch (x) {
      setFormErr(x);
      return false;
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card>
      <CardHeader title="Registration" subtitle="Whether visitors can create their own account and organization from the sign-in screen. This applies to the whole installation." />
      <div className="space-y-5 p-4">
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : (
          <>
            {formErr !== null && <ErrorNote error={formErr} />}
            <div className="space-y-3">
              <label className="flex items-start gap-3 text-sm">
                <input type="checkbox" className="mt-1" checked={data.registration_open} disabled={busy}
                  onChange={(e) => void save({ registration_open: e.target.checked }, e.target.checked ? "Registration is open" : "Registration is closed")} />
                <span>
                  <span className="font-medium">Anyone can register</span>
                  <span className="block text-slate-600 dark:text-slate-400">
                    {data.registration_open
                      ? "A \"Create an account\" link shows on the sign-in screen. Each new account gets an organization of its own and cannot see anyone else's."
                      : "Registration is closed. People can still be added by an administrator or by single sign-on."}
                  </span>
                </span>
              </label>
              <p className="text-xs text-slate-500">
                {data.registration_changed_in_app ? "Set here." : `Using the server's startup default (${data.registration_default ? "open" : "closed"}, from OPENDUTY_REGISTRATION).`}
              </p>
            </div>

            <div className="space-y-2 border-t border-slate-200 pt-4 dark:border-slate-800">
              <label className="flex items-start gap-3 text-sm">
                <input type="checkbox" className="mt-1" checked={data.registration_verify_email} disabled={busy || (!data.can_verify_email && !data.registration_verify_email)}
                  onChange={(e) => void save({ registration_verify_email: e.target.checked }, e.target.checked ? "New accounts must confirm their email" : "Email confirmation is off")} />
                <span>
                  <span className="font-medium">New accounts must confirm their email address</span>
                  <span className="block text-slate-600 dark:text-slate-400">
                    They get a link by email and cannot sign in until they open it. Turn this on before opening registration to the internet.
                    {!data.can_verify_email && " It needs OPENDUTY_SIGNING_SECRET on the server, which is not set."}
                  </span>
                </span>
              </label>
              {data.registration_verify_email && (
                <p className="text-xs text-amber-700 dark:text-amber-400">
                  The link goes out by email, so email delivery must work. Register a test account before relying on it: if mail is not set up, nobody new can finish signing up.
                </p>
              )}
            </div>

            <form className="space-y-2 border-t border-slate-200 pt-4 dark:border-slate-800" onSubmit={async (e) => {
              e.preventDefault();
              const list = (domains ?? data.blocked_domains.join("\n")).split(/[\s,]+/).filter(Boolean);
              if (await save({ blocked_domains: list }, "Blocked domains saved")) setDomains(null);
            }}>
              <Field label="Blocked email domains" hint="One per line, such as mailinator.com. A domain also blocks its subdomains. Use it for disposable-mail services.">
                {(id) => <Textarea id={id} rows={3} spellCheck={false} value={domains ?? data.blocked_domains.join("\n")} onChange={(e) => setDomains(e.target.value)} />}
              </Field>
              {data.blocked_domains_from_server.length > 0 && (
                <p className="text-xs text-slate-500">Also blocked by the server&apos;s settings: {data.blocked_domains_from_server.join(", ")}.</p>
              )}
              <Button type="submit" size="sm" loading={busy} disabled={domains === null}>Save domains</Button>
            </form>

            <form className="space-y-2 border-t border-slate-200 pt-4 dark:border-slate-800" onSubmit={async (e) => {
              e.preventDefault();
              const out: Record<string, number | null> = {};
              for (const k of data.quota_keys) {
                const raw = (quotas[k] ?? (data.default_quotas[k] == null ? "" : String(data.default_quotas[k]))).trim();
                out[k] = raw === "" ? null : Number(raw);
                if (out[k] !== null && !Number.isInteger(out[k])) { setFormErr(new Error(`${quotaLabels[k] ?? k}: enter a whole number, or leave it empty for no limit`)); return; }
              }
              if (await save({ default_quotas: out }, "Default limits saved")) setQuotas({});
            }}>
              <p className="text-sm font-medium">Limits for new organizations</p>
              <p className="text-sm text-slate-600 dark:text-slate-400">
                Each new account&apos;s organization starts with these. Empty means no limit. Organizations that already exist are not changed.
              </p>
              <div className="grid grid-cols-3 gap-3">
                {data.quota_keys.map((k) => (
                  <Field key={k} label={quotaLabels[k] ?? k}>
                    {(id) => <Input id={id} inputMode="numeric" placeholder="No limit" value={quotas[k] ?? (data.default_quotas[k] == null ? "" : String(data.default_quotas[k]))} onChange={(e) => setQuotas({ ...quotas, [k]: e.target.value })} />}
                  </Field>
                ))}
              </div>
              <Button type="submit" size="sm" loading={busy}>Save limits</Button>
            </form>

            {data.captcha && <p className="border-t border-slate-200 pt-4 text-xs text-slate-500 dark:border-slate-800">A captcha check is configured on the server: sign-up needs a token it accepts.</p>}
          </>
        )}
      </div>
    </Card>
  );
}

type Admin = { id: string; email: string; name: string };

/** The people who run this installation, named by email. Shown only to them. */
function AdministratorsCard() {
  const toast = useToast();
  const { data, error, mutate } = useSWR<{ admins: Admin[] }>("/instance/admins", fetcher);
  const [email, setEmail] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  async function change(address: string, admin: boolean) {
    setBusy(true);
    setErr(null);
    try {
      await mutate(await api<{ admins: Admin[] }>("PUT", "/instance/admins", { email: address, admin }), { revalidate: false });
      toast(admin ? "Administrator added" : "Administrator removed");
      if (admin) setEmail("");
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Card>
      <CardHeader title="Administrators" subtitle="The people who run this installation. They can change the settings above for everyone. This is separate from owning an organization." />
      <div className="space-y-3 p-4">
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : (
          <>
            {err !== null && <ErrorNote error={err} />}
            <ul className="divide-y divide-slate-200 text-sm dark:divide-slate-800">
              {data.admins.map((a) => (
                <li key={a.id} className="flex items-center justify-between gap-3 py-2">
                  <span><span className="font-medium">{a.name}</span> <span className="text-slate-600 dark:text-slate-400">{a.email}</span></span>
                  <Button type="button" size="sm" variant="ghost" disabled={busy || data.admins.length < 2} title={data.admins.length < 2 ? "An installation needs at least one administrator" : undefined} onClick={() => void change(a.email, false)}>Remove</Button>
                </li>
              ))}
            </ul>
            <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); if (email.trim()) void change(email.trim(), true); }}>
              <Field label="Add by email" hint="They must already have an account.">
                {(id) => <Input id={id} type="email" autoComplete="off" value={email} onChange={(e) => setEmail(e.target.value)} />}
              </Field>
              <Button type="submit" size="sm" loading={busy} disabled={!email.trim()}>Add</Button>
            </form>
          </>
        )}
      </div>
    </Card>
  );
}
