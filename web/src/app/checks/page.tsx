"use client";

import { Plus, Radar } from "lucide-react";
import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CopyField, EmptyState, ErrorNote, Modal, PageHeader, Spinner, DataTable } from "@/components/ui";
import { CheckForm } from "@/components/check-form";
import type { Tone } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { Check, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const stateTone: Record<string, Tone> = { up: "green", down: "red", unknown: "slate" };

export default function Checks() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ checks: Check[] }>("/checks", fetcher, { refreshInterval: 10000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [issued, setIssued] = useState<{ check: string; token: string; url: string } | null>(null);
  const [open, setOpen] = useState(false);

  return (
    <>
      <PageHeader title="Checks" description="Probes your agents run. A page needs the configured number of agents to agree." actions={me.can.manage && <Button onClick={() => setOpen(true)}><Plus className="h-4 w-4" />New check</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.checks.length === 0 ? (
          <EmptyState icon={<Radar className="h-8 w-8" />} title="No checks">Add an HTTP, TCP, TLS or DNS check and enrol at least one agent.</EmptyState>
        ) : (
          <DataTable rows={data.checks} rowKey={(c) => c.id} columns={[
            { header: "Check", sort: (c) => c.name, cell: (c) => <><Link href={`/checks/detail/?id=${c.id}`} className="font-medium hover:text-brand-600 hover:underline">{c.name}</Link>{c.quorum_suggestion && <p className="max-w-xs text-xs text-amber-600">{c.quorum_suggestion}</p>}</> },
            { header: "Target", sort: (c) => c.target, cell: (c) => <><span className="mr-2 rounded bg-slate-100 px-1.5 py-0.5 font-mono text-xs uppercase dark:bg-slate-800">{c.kind}</span><span className="break-all font-mono text-xs">{c.target}</span></> },
            { header: "State", sort: (c) => c.state, cell: (c) => <Badge tone={stateTone[c.state] ?? "slate"}>{c.state}</Badge> },
            { header: "Agents", sort: (c) => c.assigned_agents, cell: (c) => c.kind === "external" ? <span className="text-xs text-slate-500">pushed</span> : <>{c.assigned_agents} <span className="text-xs text-slate-500">(needs {c.confirm_quorum})</span></> },
            { header: "Every", className: "text-slate-500", sort: (c) => c.interval_seconds, cell: (c) => `${c.interval_seconds}s` },
          ]} />
        )}
      </Card>
      <Modal open={open} onClose={() => setOpen(false)} title="New check">
        <CheckForm services={svc?.services ?? []} onCancel={() => setOpen(false)} onDone={() => { setOpen(false); mutate(); }} onToken={(t) => { setOpen(false); setIssued(t); mutate(); }} />
      </Modal>
      <Modal open={issued !== null} onClose={() => setIssued(null)} title={`Send results to ${issued?.check ?? ""}`}>
        {issued && (
          <div className="space-y-3 text-sm">
            <p>This token is shown once. It can only post results to this check.</p>
            <CopyField value={issued.token} />
            <p>Post a result from your script, cron job or function:</p>
            <CopyField value={`curl -X POST ${issued.url} -H "Authorization: Bearer ${issued.token}" -d '{"status":"ok","message":"done"}'`} />
            <p className="text-xs text-slate-500">status is ok, warning or critical. Optional: message, latency_ms, details (a JSON object).</p>
            <div className="flex justify-end"><Button onClick={() => setIssued(null)}>Done</Button></div>
          </div>
        )}
      </Modal>
    </>
  );
}
