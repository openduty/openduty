"use client";

import { GettingStarted } from "@/components/getting-started";
import clsx from "clsx";
import { CheckCircle2 } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useEffect, useRef, useState } from "react";
import useSWR from "swr";
import { Button, Card, EmptyState, ErrorNote, PageHeader, Spinner, DataTable, Input, Select } from "@/components/ui";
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
  return <Suspense fallback={<Spinner />}><IncidentList /></Suspense>;
}

function update(name: string, value: string) {
  const url = new URL(window.location.href);
  if (name !== "page") url.searchParams.delete("page");
  if (value) url.searchParams.set(name, value);
  else url.searchParams.delete(name);
  if (name === "q") window.history.replaceState(null, "", url);
  else window.history.pushState(null, "", url);
}

function IncidentList() {
  const params = useSearchParams();
  const state = params.get("state") ?? "";
  const service = params.get("service_id") ?? "";
  const urgency = params.get("urgency") ?? "";
  const q = params.get("q") ?? "";
  const [draft, setDraft] = useState(q);
  const [previous, setPrevious] = useState(q);
  if (previous !== q) {
    setPrevious(q);
    setDraft(q);
  }
  useEffect(() => {
    if (draft.trim() === q) return;
    const timer = setTimeout(() => update("q", draft.trim()), 300);
    return () => clearTimeout(timer);
  }, [draft, q]);

  const size = q ? 15 : 100;
  const requested = Number(params.get("page"));
  const page = Number.isInteger(requested) && requested > 0 && requested * size <= 2147483647 ? requested : 1;
  const query = new URLSearchParams({ limit: String(size + 1), offset: String((page - 1) * size) });
  if (state) query.set("state", state);
  if (service) query.set("service_id", service);
  if (urgency) query.set("urgency", urgency);
  if (q) {
    query.set("q", q);
    query.set("days", "730");
  }
  const path = `/incidents${q ? "/search" : ""}?${query}`;
  const { data: svc, error: serviceError } = useSWR<{ services: Service[] }>("/services?archived=include", fetcher); // history keeps the names of archived services
  const { me } = useAuth();
  const names = new Map((svc?.services ?? []).map((s) => [s.id, s.name]));

  return (
    <>
      <PageHeader title="Incidents" description="What is wrong right now, and who is on it."
        actions={me.can.respond && <NewIncident services={svc?.services} error={serviceError} />} />
      <GettingStarted key={`${me.org_id}:${me.user.id}`} hasService={svc?.services.some(s => !s.archived)} />
      <div role="tablist" aria-label="Filter by state" className="mb-4 flex gap-1 overflow-x-auto">
        {filters.map((f) => (
          <button
            key={f.key}
            role="tab"
            aria-selected={state === f.key}
            onClick={() => update("state", f.key)}
            className={clsx(
              "whitespace-nowrap rounded-lg px-3 py-1.5 text-sm font-medium",
              state === f.key ? "bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900" : "text-slate-600 hover:bg-slate-200 dark:text-slate-300 dark:hover:bg-slate-800",
            )}
          >
            {f.label}
          </button>
        ))}
      </div>
      <div className="mb-4 grid gap-2 sm:grid-cols-[2fr_1fr_1fr]">
        <Input type="search" aria-label="Search incidents" placeholder="Search incidents (last 730 days)" maxLength={200}
          value={draft} onChange={e => setDraft(e.target.value)} />
        <Select aria-label="Service" value={service} onChange={e => update("service_id", e.target.value)}>
          <option value="">All services</option>
          {service && !names.has(service) && <option value={service}>{service}</option>}
          {Array.from(names, ([id, name]) => <option key={id} value={id}>{name}</option>)}
        </Select>
        <Select aria-label="Urgency" value={urgency} onChange={e => update("urgency", e.target.value)}>
          <option value="">All urgencies</option>
          <option value="high">High</option>
          <option value="low">Low</option>
        </Select>
      </div>
      <Results key={path} path={path} names={names} page={page} size={size} filtered={!!(q || state || service || urgency || page > 1)} />
    </>
  );
}

type Row = Pick<Incident, "id" | "title" | "state" | "service_id" | "urgency" | "priority" | "triggered_at">;

function selectable(i: Row) {
  return i.state === "triggered" || i.state === "acknowledged";
}

function Results({ path, names, page, size, filtered }: {
  path: string; names: Map<string, string>; page: number; size: number; filtered: boolean;
}) {
  // Open incidents change under you during an outage, so poll.
  const { data, error, isLoading, mutate } = useSWR<{ incidents?: Row[]; results?: Row[] }>(path, fetcher, { refreshInterval: 5000 });
  const rows = data?.incidents ?? data?.results ?? [];
  const visible = rows.slice(0, size);
  const { me } = useAuth();
  const [selected, select] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState("");
  const retry = useRef<{ key: string; id: string } | null>(null);
  const eligible = me.can.respond && !error ? visible.filter(selectable) : [];
  const active = eligible.filter(i => selected.includes(i.id));
  if (active.length !== selected.length) select(active.map(i => i.id));

  async function bulk(action: "ack" | "resolve") {
    if (!confirm(`${action === "ack" ? "Acknowledge" : "Resolve"} ${active.length} selected incidents?`)) return;
    setBusy(true);
    try {
      const ids = active.map(i => i.id);
      const key = action + ids.toSorted().join();
      if (retry.current?.key !== key) retry.current = { key, id: crypto.randomUUID() };
      const { results } = await api<{ results: Record<string, string> }>("POST", "/incidents/bulk", { action, request_id: retry.current.id, ids });
      retry.current = null;
      setResult(active.map(i => `${i.title} · ${results[i.id]} (${i.id.slice(0, 8)})`).join("\n"));
      select([]);
      await mutate();
    } catch (err) {
      setResult(err instanceof Error ? err.message : "Action failed");
    } finally { setBusy(false); }
  }
  return (
    <>
      {eligible.length > 0 && <div className="mb-3 flex flex-wrap items-center gap-2 text-sm">
        <label><input type="checkbox" disabled={busy} checked={active.length === eligible.length}
          onChange={e => select(e.target.checked ? eligible.map(i => i.id) : [])} /> Select all open on this page</label>
        {active.length > 0 && <>
          {active.length} selected
          <Button size="sm" disabled={busy} onClick={() => bulk("ack")}>Acknowledge selected</Button>
          <Button size="sm" variant="secondary" disabled={busy} onClick={() => bulk("resolve")}>Resolve selected</Button>
        </>}
      </div>}
      {result && <p role="status" className="mb-3 max-h-32 overflow-auto whitespace-pre-wrap text-sm">{result}</p>}
      <Card>
        {error ? (
          <div className="p-4"><ErrorNote error={error} /></div>
        ) : isLoading ? (
          <Spinner />
        ) : visible.length === 0 ? (
          <EmptyState icon={<CheckCircle2 className="h-8 w-8" />} title={filtered ? "Nothing here" : "All quiet"}>
            {filtered ? "No incidents match on this page." : "No incidents. Alerts sent to a service will appear here."}
          </EmptyState>
        ) : (
          <DataTable pageSizes={[]} rows={visible} rowKey={(i) => i.id} columns={[
            { header: "Incident", className: "max-w-md", sort: (i) => i.title, cell: (i) => (
              <>
              {me.can.respond && selectable(i) &&
                <input type="checkbox" className="mr-2" aria-label={`Select ${i.title}`} disabled={busy} checked={selected.includes(i.id)}
                  onChange={e => select(e.target.checked ? [...selected, i.id] : selected.filter(id => id !== i.id))} />}
              <Link href={`/incidents/detail/?id=${i.id}`} className="font-medium hover:text-brand-600 hover:underline">{i.title}</Link> {i.priority && <strong>{i.priority}</strong>}</>
            ) },
            { header: "Service", className: "text-slate-600 dark:text-slate-300", sort: (i) => names.get(i.service_id), cell: (i) => names.get(i.service_id) ?? "—" },
            { header: "State", sort: (i) => i.state, cell: (i) => <StateBadge state={i.state} /> },
            { header: "Urgency", sort: (i) => (i.urgency === "high" ? 1 : 0), cell: (i) => <UrgencyBadge urgency={i.urgency} /> },
            { header: "Triggered", className: "whitespace-nowrap text-slate-500", sort: (i) => when(i.triggered_at), cell: (i) => timeAgo(i.triggered_at) },
          ]} />
        )}
      </Card>
      {(page > 1 || rows.length > size) && (
        <nav aria-label="Incident pages" className="mt-4 flex items-center justify-center gap-3 text-sm">
          <Button size="sm" variant="secondary" disabled={page === 1} onClick={() => update("page", page === 2 ? "" : String(page - 1))}>Previous</Button>
          Page {page}
          <Button size="sm" variant="secondary" disabled={rows.length <= size} onClick={() => update("page", String(page + 1))}>Next</Button>
        </nav>
      )}
    </>
  );
}
