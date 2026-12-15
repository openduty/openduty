"use client";

import useSWR from "swr";
import { Card, EmptyState, ErrorNote, PageHeader, Spinner, DataTable } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { AuditEntry } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime, when } from "@/lib/format";

export default function Audit() {
  const { me } = useAuth();
  const { data, error } = useSWR<{ entries: AuditEntry[] }>(me.can.manage ? "/audit" : null, fetcher);
  return (
    <>
      <PageHeader title="Audit log" description="Who changed what, newest first." />
      <Card>
        {!me.can.manage ? <EmptyState title="Admins only">Your role cannot view the audit log.</EmptyState>
          : error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.entries.length === 0 ? <EmptyState title="Nothing recorded yet" /> : (
          <DataTable rows={data.entries} rowKey={(e) => `${e.ts}|${e.actor}|${e.action}|${e.subject}`} columns={[
            { header: "When", className: "whitespace-nowrap text-slate-500", sort: (e) => when(e.ts), cell: (e) => fullTime(e.ts) },
            { header: "Actor", className: "text-xs", sort: (e) => e.actor_name || e.actor, cell: (e) => (e.actor_name ? <span title={e.actor}>{e.actor_name}</span> : <span className="font-mono">{e.actor}</span>) },
            { header: "Action", sort: (e) => e.action, cell: (e) => e.action },
            { header: "Subject", className: "font-mono text-xs", sort: (e) => e.subject, cell: (e) => e.subject },
          ]} />
        )}
      </Card>
    </>
  );
}
