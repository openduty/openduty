"use client";

import clsx from "clsx";
import { CheckCircle2 } from "lucide-react";
import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Card, EmptyState, ErrorNote, PageHeader, Spinner, DataTable } from "@/components/ui";
import { StateBadge, UrgencyBadge } from "@/components/status";
import { fetcher } from "@/lib/api";
import type { Incident, Service } from "@/lib/api";
import { timeAgo, when } from "@/lib/format";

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
  const { data, error, isLoading } = useSWR<{ incidents: Incident[] }>(`/incidents?limit=100${state ? `&state=${state}` : ""}`, fetcher, { refreshInterval: 5000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services?archived=include", fetcher); // history keeps the names of archived services
  const names = new Map((svc?.services ?? []).map((s) => [s.id, s.name]));

  return (
    <>
      <PageHeader title="Incidents" description="What is wrong right now, and who is on it." />
      <div role="tablist" aria-label="Filter by state" className="mb-4 flex gap-1 overflow-x-auto">
        {filters.map((f) => (
          <button
            key={f.key}
            role="tab"
            aria-selected={state === f.key}
            onClick={() => setState(f.key)}
            className={clsx(
              "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium",
              state === f.key ? "bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900" : "text-slate-600 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800",
            )}
          >
            {f.label}
          </button>
        ))}
      </div>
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
              <Link href={`/incidents/detail/?id=${i.id}`} className="font-medium hover:text-brand-600 hover:underline">{i.title}</Link>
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
