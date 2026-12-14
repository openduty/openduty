"use client";

import { Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, CopyField, EmptyState, ErrorNote, Field, Input, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ContactMethod, NotificationRule, TwoFactorStatus } from "@/lib/api";
import { dur } from "@/lib/format";
import { useAuth } from "@/lib/auth";
import { DeviceNotifications } from "@/components/device-notifications";
import { SlackLink } from "@/components/slack-link";
import { TelegramLink } from "@/components/telegram-link";

const kinds = [
  ["email", "Email", "you@example.com"], ["sms", "SMS", "+4915112345678"], ["voice", "Phone call", "+4915112345678"],
  ["telegram", "Telegram", "chat id"], ["slack_dm", "Slack DM webhook", "https://hooks.slack.com/…"],
  ["pushover", "Pushover", "user key"], ["ntfy", "ntfy topic", "https://ntfy.sh/your-topic"],
  ["discord", "Discord", "https://discord.com/api/webhooks/…"], ["teams", "Microsoft Teams", "https://…logic.azure.com/workflows/…"],
  ["gchat", "Google Chat", "https://chat.googleapis.com/v1/spaces/…"], ["matrix", "Matrix room", "!roomid:example.org"], ["mattermost", "Mattermost", "https://chat.example.com/hooks/…"],
  ["webhook", "Custom webhook", "https://hooks.example.com/openduty"],
] as const;

export default function Settings() {
  const toast = useToast();
  const { me } = useAuth();
  const { data: cm, mutate: mcm } = useSWR<{ contact_methods: ContactMethod[] }>("/me/contact-methods", fetcher);
  const { data: nr, error, mutate: mnr } = useSWR<{ notification_rules: NotificationRule[] }>("/me/notification-rules", fetcher);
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
          <CardHeader title="Contact methods" />
          {!cm ? <Spinner /> : methods.length === 0 ? <EmptyState title="None yet">Add at least one so you can be notified.</EmptyState> : (
            <ul className="divide-y divide-slate-100 dark:divide-slate-800">
              {methods.map((m) => (
                <li key={m.id} className="flex items-center justify-between px-4 py-2.5 text-sm">
                  <span><Badge>{m.kind}</Badge> <span className="ml-2 font-mono text-xs">{m.address}</span></span>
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
            <div className="grid grid-cols-3 gap-2">
              <Field label="Type">{(id) => <Select id={id} value={kind} onChange={(e) => setKind(e.target.value)}>{kinds.map(([k, l]) => <option key={k} value={k}>{l}</option>)}</Select>}</Field>
              <div className="col-span-2"><Field label="Address">{(id) => <Input id={id} required value={addr} placeholder={kinds.find((k) => k[0] === kind)?.[2]} onChange={(e) => setAddr(e.target.value)} />}</Field></div>
            </div>
            <Button type="submit" size="sm">Add</Button>
          </form>
        </Card>
        <DeviceNotifications methods={methods} rules={nr?.notification_rules ?? []} refresh={mcm} />
        <SlackLink />
        <TelegramLink />
        </div>

        <Card>
          <CardHeader title="Notification rules" subtitle="Applied in order after an incident reaches you." />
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
        <TwoFactorCard />
        {me.instance_admin && <RegistrationCard />}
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

type InstanceSettings = { registration_open: boolean; registration_default: boolean; registration_changed_in_app: boolean };

/** Installation-wide: shown only to the people who run this installation. */
function RegistrationCard() {
  const toast = useToast();
  const { data, error, mutate } = useSWR<InstanceSettings>("/instance/settings", fetcher);
  const [busy, setBusy] = useState(false);
  async function set(open: boolean) {
    setBusy(true);
    try {
      await mutate(await api<InstanceSettings>("PUT", "/instance/settings", { registration_open: open }), { revalidate: false });
      toast(open ? "Registration is open" : "Registration is closed");
    } catch (x) {
      toast(x instanceof Error ? x.message : "Failed", "err");
    } finally {
      setBusy(false);
    }
  }
  return (
    <Card>
      <CardHeader title="Registration" subtitle="Whether visitors can create their own account and organization from the sign-in screen. This applies to the whole installation." />
      <div className="space-y-3 p-4">
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : (
          <>
            <label className="flex items-start gap-3 text-sm">
              <input type="checkbox" className="mt-1" checked={data.registration_open} disabled={busy} onChange={(e) => void set(e.target.checked)} />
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
          </>
        )}
      </div>
    </Card>
  );
}
