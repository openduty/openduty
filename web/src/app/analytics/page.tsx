"use client";

import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, DataTable, ErrorNote, Field, Input, PageHeader, Spinner } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { Analytics } from "@/lib/api";
import { span } from "@/lib/format";

const presets = [{ label: "24 hours", days: 1 }, { label: "7 days", days: 7 }, { label: "30 days", days: 30 }, { label: "90 days", days: 90 }];
const day = (iso: string) => new Date(iso).toLocaleDateString(undefined, { month: "short", day: "numeric", timeZone: "UTC" });
const localDate = (d: Date) => new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 10);

function Stat({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <Card className="p-4">
      <p className="text-xs uppercase tracking-wide text-slate-500">{label}</p>
      <p className="mt-1 font-mono text-2xl font-semibold tabular-nums">{value}</p>
      {sub && <p className="mt-1 text-xs text-slate-500">{sub}</p>}
    </Card>
  );
}

/** Two series per UTC day. Drawn with plain elements: no chart library, no network. */
function DailyBars({ rows }: { rows: Analytics["daily"] }) {
  const max = Math.max(1, ...rows.flatMap((r) => [r.alerts, r.incidents]));
  const total = (k: "alerts" | "incidents") => rows.reduce((n, r) => n + r[k], 0);
  return (
    <div>
      <div className="mb-3 flex items-center gap-4 text-xs text-slate-500">
        <span className="inline-flex items-center gap-1.5"><span className="h-2.5 w-2.5 rounded-sm bg-slate-400 dark:bg-slate-600" aria-hidden />Alerts</span>
        <span className="inline-flex items-center gap-1.5"><span className="h-2.5 w-2.5 rounded-sm bg-brand-500" aria-hidden />Incidents</span>
        <span className="ml-auto">Days are UTC. Tallest bar: {max}</span>
      </div>
      <div role="img" aria-label={`Alerts and incidents per day: ${total("alerts")} alerts and ${total("incidents")} incidents over ${rows.length} days`}
        className="flex h-40 items-end gap-px border-b border-slate-200 dark:border-slate-800">
        {rows.map((r) => (
          <div key={r.day} className="group relative flex h-full min-w-0 flex-1 items-end justify-center gap-px" title={`${day(r.day)}: ${r.alerts} alerts, ${r.incidents} incidents`}>
            <span className="w-full max-w-3 rounded-t-sm bg-slate-400 dark:bg-slate-600" style={{ height: `${(r.alerts / max) * 100}%`, minHeight: r.alerts ? 2 : 0 }} />
            <span className="w-full max-w-3 rounded-t-sm bg-brand-500" style={{ height: `${(r.incidents / max) * 100}%`, minHeight: r.incidents ? 2 : 0 }} />
          </div>
        ))}
      </div>
      <div className="mt-1 flex justify-between text-xs text-slate-500">
        <span>{day(rows[0].day)}</span><span>{day(rows[Math.floor(rows.length / 2)].day)}</span><span>{day(rows[rows.length - 1].day)}</span>
      </div>
      {/* The clipping has to be on a wrapper: a table ignores sr-only's size and would widen the page. */}
      <div className="sr-only">
        <table>
          <caption>Alerts and incidents per day</caption>
          <thead><tr><th>Day</th><th>Alerts</th><th>Incidents</th></tr></thead>
          <tbody>{rows.map((r) => <tr key={r.day}><td>{day(r.day)}</td><td>{r.alerts}</td><td>{r.incidents}</td></tr>)}</tbody>
        </table>
      </div>
    </div>
  );
}

export default function AnalyticsPage() {
  const [days, setDays] = useState(30);
  const [custom, setCustom] = useState<{ from: string; to: string } | null>(null);
  const [draft, setDraft] = useState(() => ({ from: localDate(new Date(Date.now() - 14 * 86400000)), to: localDate(new Date()) }));
  // A preset asks for "the last N days", so every refresh measures up to now. A custom range is fixed.
  const key = custom
    ? `/analytics?from=${encodeURIComponent(new Date(custom.from + "T00:00:00").toISOString())}&to=${encodeURIComponent(new Date(new Date(custom.to + "T00:00:00").getTime() + 86400000).toISOString())}`
    : `/analytics?days=${days}`;
  const { data, error, isLoading } = useSWR<Analytics>(key, fetcher, { keepPreviousData: true });
  const s = data?.summary.stats;
  const apd = s && s.incidents ? (data.summary.alerts / s.incidents).toFixed(1) : null;

  return (
    <>
      <PageHeader title="Analytics" description="How quickly incidents are acknowledged and resolved, where the alerts come from, and who carries the pager. Computed from your existing incident history." />
      <div className="mb-6 flex flex-wrap items-end gap-2">
        {presets.map((p) => (
          <Button key={p.days} size="sm" variant={!custom && days === p.days ? "primary" : "secondary"} onClick={() => { setCustom(null); setDays(p.days); }}>Last {p.label}</Button>
        ))}
        <form className="ml-2 flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); setCustom({ ...draft }); }}>
          <Field label="From">{(id) => <Input id={id} type="date" required max={draft.to} value={draft.from} onChange={(e) => setDraft({ ...draft, from: e.target.value })} />}</Field>
          <Field label="To (included)">{(id) => <Input id={id} type="date" required min={draft.from} value={draft.to} onChange={(e) => setDraft({ ...draft, to: e.target.value })} />}</Field>
          <Button size="sm" type="submit" variant={custom ? "primary" : "secondary"}>Apply</Button>
        </form>
      </div>
      {error ? <ErrorNote error={error} /> : !data || !s ? <Spinner /> : (
        <div className={isLoading ? "opacity-60 transition-opacity" : "transition-opacity"}>
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <Stat label="Incidents" value={String(s.incidents)} sub={`${s.resolved} resolved · ${s.open} open · ${s.high_urgency} high urgency`} />
            <Stat label="Mean time to acknowledge" value={span(s.mtta_mean_seconds)} sub={s.acknowledged ? `median ${span(s.mtta_median_seconds)} · ${s.acknowledged} acknowledged` : "nothing acknowledged yet"} />
            <Stat label="Mean time to resolve" value={span(s.mttr_mean_seconds)} sub={s.resolved_paged ? `median ${span(s.mttr_median_seconds)} · ${s.resolved_paged} resolved` : "nothing resolved yet"} />
            <Stat label="Alerts received" value={String(data.summary.alerts)} sub={apd ? `${apd} alerts per incident` : "no incidents"} />
          </div>

          <Card className="mt-6">
            <CardHeader title="Volume per day" />
            <div className="p-4">{data.daily.length ? <DailyBars rows={data.daily} /> : null}</div>
          </Card>

          <Card className="mt-6">
            <CardHeader title="By service" subtitle="Alerts that arrived, incidents they became, and how long those took" />
            {data.services.length === 0 ? <p className="p-4 text-sm text-slate-500">No alerts or incidents in this period.</p> : (
              <DataTable rows={data.services} rowKey={(r) => r.id} columns={[
                { header: "Service", className: "font-medium", sort: (r) => r.name, cell: (r) => r.name || "Deleted service" },
                { header: "Alerts", className: "tabular-nums", sort: (r) => r.alerts, cell: (r) => r.alerts },
                { header: "Incidents", className: "tabular-nums", sort: (r) => r.incidents, cell: (r) => r.incidents },
                { header: "Alerts / incident", className: "tabular-nums text-slate-500", sort: (r) => (r.incidents ? r.alerts / r.incidents : null), cell: (r) => (r.incidents ? (r.alerts / r.incidents).toFixed(1) : "—") },
                { header: "Mean ack", className: "tabular-nums", sort: (r) => r.mtta_mean_seconds, cell: (r) => span(r.mtta_mean_seconds) },
                { header: "Mean resolve", className: "tabular-nums", sort: (r) => r.mttr_mean_seconds, cell: (r) => span(r.mttr_mean_seconds) },
                { header: "Still open", className: "tabular-nums text-slate-500", sort: (r) => r.open, cell: (r) => r.open },
              ]} />
            )}
          </Card>

          <Card className="mt-6">
            <CardHeader title="On-call load per person" subtitle="Night means 22:00 to 08:00 in the person's own time zone (set in My settings)" />
            {data.people.length === 0 ? <p className="p-4 text-sm text-slate-500">Nobody was paged, acknowledged an incident or was on call in this period.</p> : (
              <DataTable rows={data.people} rowKey={(r) => r.id} columns={[
                { header: "Person", className: "font-medium", sort: (r) => r.name, cell: (r) => r.name },
                { header: "Incidents paged", className: "tabular-nums", sort: (r) => r.incidents_paged, cell: (r) => r.incidents_paged },
                { header: "First paged at night", className: "tabular-nums", sort: (r) => r.night_incidents_paged, cell: (r) => (r.incidents_paged ? `${r.night_incidents_paged} (${Math.round((r.night_incidents_paged / r.incidents_paged) * 100)}%)` : "—") },
                { header: "Acknowledged", className: "tabular-nums", sort: (r) => r.acknowledged, cell: (r) => r.acknowledged },
                { header: "Resolved", className: "tabular-nums", sort: (r) => r.resolved, cell: (r) => r.resolved },
                { header: "Hours on call", className: "tabular-nums", sort: (r) => r.on_call_hours, cell: (r) => (r.on_call_hours ? r.on_call_hours.toFixed(1) : "—") },
              ]} />
            )}
          </Card>

          <div className="mt-6 space-y-1 text-xs text-slate-500">
            <p>Incidents are counted by when they started. Averages cover only incidents that paged someone when they started: incidents held for maintenance or parked as flapping are counted but not averaged. Time to acknowledge uses acknowledged incidents only; time to resolve uses resolved ones, so long-running open incidents are not in either until they finish.</p>
            <p>Hours on call are the schedule shifts that have already happened in this period, counted once when someone is on several schedules at once. They exist only from when a schedule was first set up.</p>
          </div>
        </div>
      )}
    </>
  );
}
