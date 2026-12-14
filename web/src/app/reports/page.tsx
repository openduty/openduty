"use client";

import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, EmptyState, ErrorNote, Field, Input, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ContactMethod, ReliabilityPreview, ReliabilitySettings, ReliabilityTotals } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { span } from "@/lib/format";

const weekdays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const pct = (a: number, b: number) => (b > 0 ? `${Math.round((a / b) * 100)}%` : "n/a");
const stamp = (iso: string, tz: string) => new Date(iso).toLocaleString(undefined, { timeZone: tz, weekday: "short", day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });

function Delta({ cur, prev }: { cur: number; prev?: number }) {
  if (prev === undefined) return null;
  const d = cur - prev;
  return <span className="ml-2 text-xs text-slate-500">{d === 0 ? `same as before (${prev})` : `${d > 0 ? "+" : ""}${d} vs ${prev}`}</span>;
}

function Row({ label, value, sub, children }: { label: string; value: string | number; sub?: string; children?: React.ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-3 border-b border-slate-100 py-2 text-sm last:border-0 dark:border-slate-800">
      <span className="text-slate-600 dark:text-slate-400">{label}</span>
      <span className="text-right"><span className="font-mono font-semibold tabular-nums">{value}</span>{children}{sub && <span className="ml-2 text-xs text-slate-500">{sub}</span>}</span>
    </div>
  );
}

function Numbers({ t, prev }: { t: ReliabilityTotals; prev?: ReliabilityTotals }) {
  return (
    <div className="px-4 py-2">
      <Row label="Alerts received" value={t.alerts}><Delta cur={t.alerts} prev={prev?.alerts} /></Row>
      <Row label="Incidents" value={t.incidents}><Delta cur={t.incidents} prev={prev?.incidents} /></Row>
      <Row label="Pages sent out" value={t.paged}><Delta cur={t.paged} prev={prev?.paged} /></Row>
      <Row label="After hours" value={t.after_hours} sub={`of ${t.paged} pages (${pct(t.after_hours, t.paged)})`} />
      <Row label="Cleared on their own" value={t.self_cleared} sub={`of ${t.paged} pages (${pct(t.self_cleared, t.paged)}): a hint of noise, not confirmed`} />
      <Row label="Median time to acknowledge" value={t.mtta_median_seconds === null ? "n/a" : span(t.mtta_median_seconds)} sub={`over ${t.acknowledged_paged} incidents`} />
      <Row label="Median time to resolve" value={t.mttr_median_seconds === null ? "n/a" : span(t.mttr_median_seconds)} sub={`over ${t.resolved_paged} incidents`} />
    </div>
  );
}

function Preview({ days, tz, people }: { days: number; tz: string; people: boolean }) {
  const [to] = useState(() => new Date().toISOString());
  const from = new Date(new Date(to).getTime() - days * 86400000).toISOString();
  const q = `?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}&tz=${encodeURIComponent(tz)}${people ? "&include_people=true" : ""}`;
  const { data, error } = useSWR<ReliabilityPreview>(`/reports/reliability${q}`, fetcher, { revalidateOnFocus: false });
  if (error) return <ErrorNote error={error} />;
  if (!data) return <Spinner />;
  const r = data.report;
  return (
    <div className="space-y-4">
      <p className="text-xs text-slate-500">{stamp(r.period.from, r.period.time_zone)} to {stamp(r.period.to, r.period.time_zone)} ({r.period.time_zone})</p>
      <Card><CardHeader title="The period in numbers" /><Numbers t={r.totals} prev={r.previous} /></Card>
      <Card>
        <CardHeader title="Where the pages came from" subtitle={`Shares are of the ${r.totals.paged} pages sent. High volume is not the same as noise: a service that fails a lot is a reliability problem.`} />
        {r.services.length === 0 ? <EmptyState title="Nothing was received" /> : (
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {r.services.map((s) => (
              <li key={s.id} className="px-4 py-2 text-sm">
                <div className="flex items-baseline justify-between gap-3">
                  <Link href="/services/" className="font-medium hover:underline">{s.name}{s.archived ? " (archived)" : ""}</Link>
                  <span className="font-mono tabular-nums">{s.paged} pages ({Math.round(s.share_of_pages * 100)}%) · {s.alerts} alerts · {s.incidents} incidents</span>
                </div>
                {s.note && <p className="mt-0.5 text-xs text-slate-500">{s.note}</p>}
              </li>
            ))}
          </ul>
        )}
      </Card>
      <Card>
        <CardHeader title="What keeps coming back" subtitle="The same title on the same service three or more times." />
        {r.repeats.length === 0 ? <EmptyState title="Nothing repeated" /> : (
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {r.repeats.map((x) => (
              <li key={x.service_id + x.title} className="px-4 py-2 text-sm">
                <span className="font-mono font-semibold">{x.count}×</span> {x.service}: {x.title}
                <span className="ml-2 text-xs text-slate-500">previous period: {x.count_previous_period}</span>
                <div className="mt-1 flex flex-wrap gap-2 text-xs">
                  {x.incident_ids.map((id, i) => <Link key={id} href={`/incidents/detail/?id=${id}`} className="text-brand-700 hover:underline dark:text-brand-400">incident {i + 1}</Link>)}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Card>
      <Card>
        <CardHeader title="Error budgets" subtitle="Read at the end of the period, least budget left first." />
        {r.slos.length === 0 ? <EmptyState title="No objectives set up" /> : (
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {r.slos.map((s) => (
              <li key={s.id} className="flex items-baseline justify-between gap-3 px-4 py-2 text-sm">
                <Link href="/slos/" className="font-medium hover:underline">{s.name}</Link>
                <span className="font-mono tabular-nums">
                  {s.sli === null || s.budget_remaining === null ? `no results in ${s.window_days} days` : `${s.sli.toFixed(2)}% vs ${s.target}% · budget left ${Math.round(s.budget_remaining)}% · ${s.failed} failed of ${s.events}`}
                </span>
              </li>
            ))}
          </ul>
        )}
      </Card>
      {data.people && (
        <Card>
          <CardHeader title="Load per person" subtitle="Shown to administrators only, and never part of the emailed report." />
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {data.people.map((p) => <li key={p.id} className="flex justify-between px-4 py-2 text-sm"><span>{p.name}</span><span className="font-mono tabular-nums">{p.incidents_paged} paged · {p.night_incidents_paged} at night · {Math.round(p.on_call_hours)} h on call</span></li>)}
          </ul>
        </Card>
      )}
      <Card>
        <CardHeader title="What this does not cover" />
        <ul className="list-disc space-y-1 px-8 py-3 text-sm text-slate-600 dark:text-slate-400">{r.missing.map((m) => <li key={m}>{m}</li>)}</ul>
      </Card>
      <Card>
        <CardHeader title="How the numbers are made" />
        <ul className="list-disc space-y-1 px-8 py-3 text-sm text-slate-600 dark:text-slate-400">{r.definitions.map((m) => <li key={m}>{m}</li>)}</ul>
      </Card>
    </div>
  );
}

function Schedule({ settings, mutate, methods }: { settings: ReliabilitySettings; mutate: () => void; methods: ContactMethod[] }) {
  const { me } = useAuth();
  const toast = useToast();
  const [err, setErr] = useState<unknown>(null);
  const [method, setMethod] = useState("");
  const emails = methods.filter((m) => m.kind === "email");
  const cur = method || settings.contact_method_id || emails[0]?.id || "";
  const s = settings.schedule;
  const save = async (body: Record<string, unknown>) => {
    setErr(null);
    try { await api("PUT", "/reports/reliability/settings", body); mutate(); toast("Saved"); } catch (x) { setErr(x); }
  };
  return (
    <Card>
      <CardHeader title="Weekly email" subtitle="Off until an administrator turns it on. Each person chooses whether to receive it." />
      <div className="space-y-4 p-4">
        {err !== null && <ErrorNote error={err} />}
        {me.can.manage ? (
          <div className="grid gap-3 sm:grid-cols-4">
            <Field label="Send">{(id) => <Select id={id} value={s.enabled ? "on" : "off"} onChange={(e) => save({ enabled: e.target.value === "on" })}><option value="off">Off</option><option value="on">On</option></Select>}</Field>
            <Field label="On">{(id) => <Select id={id} value={s.weekday} onChange={(e) => save({ weekday: Number(e.target.value) })}>{weekdays.map((d, i) => <option key={d} value={i}>{d}</option>)}</Select>}</Field>
            <Field label="At">{(id) => <Select id={id} value={s.hour} onChange={(e) => save({ hour: Number(e.target.value) })}>{Array.from({ length: 24 }, (_, h) => <option key={h} value={h}>{String(h).padStart(2, "0")}:00</option>)}</Select>}</Field>
            <Field label="Time zone" hint="An IANA name, for example Europe/Berlin.">{(id) => <Input id={id} defaultValue={s.time_zone} onBlur={(e) => e.target.value !== s.time_zone && save({ time_zone: e.target.value })} />}</Field>
          </div>
        ) : (
          <p className="text-sm text-slate-600 dark:text-slate-400">{s.enabled ? `Sent ${weekdays[s.weekday]}s at ${String(s.hour).padStart(2, "0")}:00 (${s.time_zone}).` : "Not switched on by an administrator."}</p>
        )}
        <div className="border-t border-slate-100 pt-4 dark:border-slate-800">
          {emails.length === 0 ? (
            <p className="text-sm text-slate-600 dark:text-slate-400">Add an email address under <Link className="text-brand-700 underline dark:text-brand-400" href="/settings/">My settings</Link> to receive it. It goes by email only.</p>
          ) : (
            <div className="flex flex-wrap items-end gap-3">
              <Field label="Email me at">{(id) => <Select id={id} value={cur} onChange={(e) => setMethod(e.target.value)}>{emails.map((m) => <option key={m.id} value={m.id}>{m.address}</option>)}</Select>}</Field>
              <Button size="sm" onClick={async () => { try { await api("PUT", "/me/reliability-report", { contact_method_id: cur }); mutate(); toast("You will get it"); } catch (x) { setErr(x); } }}>{settings.subscribed ? "Update" : "Send it to me"}</Button>
              {settings.subscribed && <Button size="sm" variant="secondary" onClick={async () => { try { await api("POST", "/reports/reliability/send-to-me"); toast("Queued: check your inbox"); } catch (x) { setErr(x); } }}>Send me one now</Button>}
              {settings.subscribed && <Button size="sm" variant="ghost" onClick={async () => { try { await api("DELETE", "/me/reliability-report"); mutate(); toast("Turned off for you"); } catch (x) { setErr(x); } }}>Stop</Button>}
              {settings.subscribed && <Badge tone="green">On for you</Badge>}
            </div>
          )}
          <p className="mt-2 text-xs text-slate-500">{settings.recipients} {settings.recipients === 1 ? "person receives" : "people receive"} it. Counts only, no names.</p>
        </div>
      </div>
    </Card>
  );
}

export default function ReportsPage() {
  const { me } = useAuth();
  const { data: settings, mutate } = useSWR<ReliabilitySettings>("/reports/reliability/settings", fetcher);
  const { data: cm } = useSWR<{ contact_methods: ContactMethod[] }>("/me/contact-methods", fetcher);
  const [days, setDays] = useState(7);
  const [people, setPeople] = useState(false);
  const tz = settings?.schedule.time_zone ?? "UTC";
  return (
    <>
      <PageHeader title="Weekly reliability report" description="Where pages came from, what repeats, which error budgets are burning and how much load fell outside working hours. Computed from your own data; no AI is involved." />
      <div className="space-y-4">
        {settings && <Schedule settings={settings} mutate={() => mutate()} methods={cm?.contact_methods ?? []} />}
        <div className="flex flex-wrap items-center gap-2">
          {[[7, "7 days"], [14, "14 days"], [30, "30 days"]].map(([d, l]) => <Button key={d} size="sm" variant={days === d ? "primary" : "secondary"} onClick={() => setDays(d as number)}>{l}</Button>)}
          {me.can.manage && <label className="ml-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={people} onChange={(e) => setPeople(e.target.checked)} /> Show load per person</label>}
        </div>
        {settings && <Preview key={`${days}-${tz}-${people}`} days={days} tz={tz} people={people} />}
      </div>
    </>
  );
}
