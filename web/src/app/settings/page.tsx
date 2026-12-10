"use client";

import { Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, EmptyState, ErrorNote, Field, Input, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ContactMethod, NotificationRule } from "@/lib/api";
import { dur } from "@/lib/format";

const kinds = [
  ["email", "Email", "you@example.com"], ["sms", "SMS", "+4915112345678"], ["voice", "Phone call", "+4915112345678"],
  ["telegram", "Telegram", "chat id"], ["slack_dm", "Slack DM webhook", "https://hooks.slack.com/…"],
  ["pushover", "Pushover", "user key"], ["ntfy", "ntfy topic", "https://ntfy.sh/your-topic"],
  ["discord", "Discord", "https://discord.com/api/webhooks/…"], ["teams", "Microsoft Teams", "https://…logic.azure.com/workflows/…"],
  ["gchat", "Google Chat", "https://chat.googleapis.com/v1/spaces/…"], ["matrix", "Matrix room", "!roomid:example.org"],
  ["webhook", "Custom webhook", "https://hooks.example.com/openduty"],
] as const;

export default function Settings() {
  const toast = useToast();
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
      </div>
    </>
  );
}
