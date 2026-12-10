"use client";

import { Plus, Radar } from "lucide-react";
import Link from "next/link";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Table, Td } from "@/components/ui";
import type { Tone } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Check, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const stateTone: Record<string, Tone> = { up: "green", down: "red", unknown: "slate" };
const placeholder = { http: "https://example.com/health", tcp: "db.example.com:5432", tls: "example.com:443", dns: "example.com" };

export default function Checks() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ checks: Check[] }>("/checks", fetcher, { refreshInterval: 10000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ name: "", kind: "http" as Check["kind"], target: "", service: "", interval: "60" });
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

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
        <form className="space-y-4" onSubmit={async (e) => {
          e.preventDefault(); setBusy(true); setErr(null);
          try {
            await api("POST", "/checks", { name: f.name, kind: f.kind, target: f.target, service_id: f.service || svc?.services[0]?.id, interval_seconds: Number(f.interval) });
            setOpen(false); setF({ ...f, name: "", target: "" }); mutate();
          } catch (x) { setErr(x); } finally { setBusy(false); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="Type">{(id) => <Select id={id} value={f.kind} onChange={(e) => setF({ ...f, kind: e.target.value as Check["kind"] })}><option value="http">HTTP(S)</option><option value="tcp">TCP</option><option value="tls">TLS certificate</option><option value="dns">DNS</option></Select>}</Field>
            <Field label="Every (seconds)">{(id) => <Input id={id} type="number" min={10} value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })} />}</Field>
          </div>
          <Field label="Target">{(id) => <Input id={id} required placeholder={placeholder[f.kind]} value={f.target} onChange={(e) => setF({ ...f, target: e.target.value })} />}</Field>
          <Field label="Service" hint="Incidents from this check open on this service.">{(id) => <Select id={id} value={f.service || svc?.services[0]?.id || ""} onChange={(e) => setF({ ...f, service: e.target.value })}>{(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit" loading={busy}>Create</Button></div>
        </form>
      </Modal>
    </>
  );
}
