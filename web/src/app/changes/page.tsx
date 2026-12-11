"use client";

import { ExternalLink, GitCommitHorizontal } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Card, DataTable, EmptyState, ErrorNote, Field, PageHeader, Select, Spinner } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { ChangeEvent, Service } from "@/lib/api";
import { kindLabel } from "@/lib/changes";
import { fullTime, timeAgo } from "@/lib/format";

export default function Changes() {
  const [service, setService] = useState("");
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const { data, error } = useSWR<{ changes: ChangeEvent[] }>(`/changes?limit=200${service ? `&service=${service}` : ""}`, fetcher, { refreshInterval: 30000 });

  return (
    <>
      <PageHeader title="Changes" description="Deploys, config changes and flag flips posted by your tools. They never page anyone. They show on an incident that opens soon after." />
      <div className="mb-4 max-w-xs">
        <Field label="Service">{(id) => (
          <Select id={id} value={service} onChange={(e) => setService(e.target.value)}>
            <option value="">All services</option>
            {(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
          </Select>
        )}</Field>
      </div>
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.changes.length === 0 ? (
          <EmptyState title="No changes recorded" icon={<GitCommitHorizontal className="h-6 w-6" />}>
            Post one from your deploy pipeline with <span className="font-mono text-xs">POST /api/v1/changes</span> and a service token. See the changes guide.
          </EmptyState>
        ) : (
          <DataTable rows={data.changes} rowKey={(c) => c.id} columns={[
            { header: "When", sort: (c) => c.time, cell: (c) => <span title={fullTime(c.time)}>{timeAgo(c.time)}</span> },
            { header: "Change", sort: (c) => c.title, cell: (c) => (
              <div className="min-w-0">
                <p className="font-medium">{c.title}</p>
                {c.url && <a href={c.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-xs text-brand-500 hover:underline">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>}
              </div>
            ) },
            { header: "Type", sort: (c) => c.kind, cell: (c) => <Badge>{kindLabel[c.kind] ?? c.kind}</Badge> },
            { header: "Service", sort: (c) => c.service_name, cell: (c) => c.service_name },
            { header: "By", sort: (c) => c.actor, cell: (c) => c.actor || <span className="text-slate-400">—</span> },
          ]} />
        )}
      </Card>
    </>
  );
}
