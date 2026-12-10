"use client";

import { Plus, Radar } from "lucide-react";
import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, EmptyState, ErrorNote, Modal, PageHeader, Spinner, Table, Td } from "@/components/ui";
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
  const [open, setOpen] = useState(false);

  return (
    <>
      <PageHeader title="Checks" description="Probes your agents run. A page needs the configured number of agents to agree." actions={me.can.manage && <Button onClick={() => setOpen(true)}><Plus className="h-4 w-4" />New check</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.checks.length === 0 ? (
          <EmptyState icon={<Radar className="h-8 w-8" />} title="No checks">Add an HTTP, TCP, TLS or DNS check and enrol at least one agent.</EmptyState>
        ) : (
          <Table head={["Check", "Target", "State", "Agents", "Every"]}>
            {data.checks.map((c) => (
              <tr key={c.id}>
                <Td><Link href={`/checks/detail/?id=${c.id}`} className="font-medium hover:text-brand-600 hover:underline">{c.name}</Link>{c.quorum_suggestion && <p className="max-w-xs text-xs text-amber-600">{c.quorum_suggestion}</p>}</Td>
                <Td><span className="mr-2 rounded bg-slate-100 px-1.5 py-0.5 font-mono text-xs uppercase dark:bg-slate-800">{c.kind}</span><span className="break-all font-mono text-xs">{c.target}</span></Td>
                <Td><Badge tone={stateTone[c.state] ?? "slate"}>{c.state}</Badge></Td>
                <Td>{c.assigned_agents} <span className="text-xs text-slate-500">(needs {c.confirm_quorum})</span></Td>
                <Td className="text-slate-500">{c.interval_seconds}s</Td>
              </tr>
            ))}
          </Table>
        )}
      </Card>
      <Modal open={open} onClose={() => setOpen(false)} title="New check">
        <CheckForm services={svc?.services ?? []} onCancel={() => setOpen(false)} onDone={() => { setOpen(false); mutate(); }} />
      </Modal>
    </>
  );
}
