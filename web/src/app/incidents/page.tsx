"use client";

import { GettingStarted } from "@/components/getting-started";
import clsx from "clsx";
import { CheckCircle2 } from "lucide-react";
import Link from "next/link";
import { Suspense, useState } from "react";
import useSWR from "swr";
import { Button, Card, EmptyState, ErrorNote, PageHeader, Spinner, DataTable } from "@/components/ui";
import { StateBadge, UrgencyBadge } from "@/components/status";
import { useAuth } from "@/lib/auth";
import { api, fetcher } from "@/lib/api";
import type { Incident, Service } from "@/lib/api";
import { timeAgo, when } from "@/lib/format";
import { NewIncident } from "./new-incident";

const filters = [
  { key: "", label: "All" },
  { key: "triggered", label: "Triggered" },
  { key: "acknowledged", label: "Acknowledged" },
  { key: "maintenance", label: "Held" },
  { key: "resolved", label: "Resolved" },
];

export default function Incidents() {
  const [state, setState] = useState("");
  // Open incidents change under you during an outage, so poll.
  const { data, error, isLoading, mutate } = useSWR<{ incidents: Incident[] }>(`/incidents?limit=100${state ? `&state=${state}` : ""}`, fetcher, { refreshInterval: 5000 });
  const { data: svc, error: serviceError } = useSWR<{ services: Service[] }>("/services?archived=include", fetcher); // history keeps the names of archived services
  const names = new Map((svc?.services ?? []).map((s) => [s.id, s.name]));

  const { me } = useAuth();
  const [selected, select] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState("");
  const active = (data?.incidents ?? []).filter(i => selected.includes(i.id));
  async function bulk(action: "ack" | "resolve") {
    if (!confirm(`${action === "ack" ? "Acknowledge" : "Resolve"} ${active.length} selected incidents?`)) return;
    setBusy(true);
    try {
      const { results } = await api<{ results: Record<string, string> }>("POST", "/incidents/bulk", { action, ids: active.map(i => i.id) });
      setResult(active.map(i => i.title + " · " + results[i.id]).join(" / "));
      select([]);
      await mutate();
    } catch (err) {
      setResult(err instanceof Error ? err.message : "Action failed");
    } finally { setBusy(false); }
  }
  return (
    <>
      <PageHeader title="Incidents" description="What is wrong right now, and who is on it."
        actions={me.can.respond && <Suspense><NewIncident services={svc?.services} error={serviceError} /></Suspense>} />
      <GettingStarted key={`${me.org_id}:${me.user.id}`} hasService={svc?.services.some(s => !s.archived)} />
      <div role="tablist" aria-label="Filter by state" className="mb-4 flex gap-1 overflow-x-auto">
        {filters.map((f) => (
          <button
            key={f.key}
            role="tab"
            aria-selected={state === f.key}
            onClick={() => { setState(f.key); select([]); setResult(""); }}
            className={clsx(
              "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium",
              state === f.key ? "bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900" : "text-slate-600 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800",
            )}
          >
            {f.label}
          </button>
        ))}
      </div>
      {active.length > 0 && <div className="mb-3 flex flex-wrap items-center gap-2 text-sm">
        {active.length} selected
        <Button size="sm" disabled={busy} onClick={() => bulk("ack")}>Acknowledge selected</Button>
        <Button size="sm" variant="secondary" disabled={busy} onClick={() => bulk("resolve")}>Resolve selected</Button>
      </div>}
      {result && <p role="status" className="mb-3 max-h-32 overflow-auto text-sm">{result}</p>}
      <Card>
        {error ? (
          <div className="p-4"><ErrorNote error={error} /></div>
        ) : isLoading ? (
          <Spinner />
        ) : data!.incidents.length === 0 ? (
          <EmptyState icon={<CheckCircle2 className="h-8 w-8" />} title={state ? "Nothing here" : "All quiet"}>
            {state ? "No incidents in this state." : "No incidents. Alerts sent to a service will appear here."}
          </EmptyState>
        ) : (
          <DataTable rows={data!.incidents} rowKey={(i) => i.id} columns={[
            { header: "Incident", className: "max-w-md", sort: (i) => i.title, cell: (i) => (
              <>
              {me.can.respond && ["triggered", "acknowledged"].includes(i.state) &&
                <input type="checkbox" className="mr-2" aria-label={`Select ${i.title}`} disabled={busy} checked={selected.includes(i.id)}
                  onChange={e => select(e.target.checked ? [...selected, i.id] : selected.filter(id => id !== i.id))} />}
              <Link href={`/incidents/detail/?id=${i.id}`} className="font-medium hover:text-brand-600 hover:underline">{i.title}</Link></>
            ) },
            { header: "Service", className: "text-slate-600 dark:text-slate-300", sort: (i) => names.get(i.service_id), cell: (i) => names.get(i.service_id) ?? "—" },
            { header: "State", sort: (i) => i.state, cell: (i) => <StateBadge state={i.state} /> },
            { header: "Urgency", sort: (i) => (i.urgency === "high" ? 1 : 0), cell: (i) => <UrgencyBadge urgency={i.urgency} /> },
            { header: "Triggered", className: "whitespace-nowrap text-slate-500", sort: (i) => when(i.triggered_at), cell: (i) => timeAgo(i.triggered_at) },
          ]} />
        )}
      </Card>
    </>
  );
}
