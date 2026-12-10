"use client";

import { HeartPulse, Plus } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Heartbeat, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { dur, timeAgo, when } from "@/lib/format";

export default function Heartbeats() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ heartbeats: Heartbeat[] }>("/heartbeats", fetcher, { refreshInterval: 10000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ name: "", service: "", interval: "300", grace: "60" });
  const [created, setCreated] = useState<{ ping_path: string } | null>(null);
  const [err, setErr] = useState<unknown>(null);
  return (
    <>
      <PageHeader title="Heartbeats" description="Dead-man switches: your job pings OpenDuty, and silence pages you." actions={me.can.manage && <Button onClick={() => { setCreated(null); setOpen(true); }}><Plus className="h-4 w-4" />New heartbeat</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.heartbeats.length === 0 ? (
          <EmptyState icon={<HeartPulse className="h-8 w-8" />} title="No heartbeats">Use one for cron jobs and backups: if the ping stops, you are paged.</EmptyState>
        ) : (
          <DataTable rows={data.heartbeats} rowKey={(h) => h.id} columns={[
            { header: "Name", className: "font-medium", sort: (h) => h.name, cell: (h) => h.name },
            { header: "State", sort: (h) => h.state, cell: (h) => <Badge tone={h.state === "late" || h.state === "down" ? "red" : h.state === "healthy" || h.state === "up" ? "green" : "slate"}>{h.state}</Badge> },
            { header: "Last ping", className: "text-slate-500", sort: (h) => when(h.last_ping_at), cell: (h) => timeAgo(h.last_ping_at) },
            { header: "Expected every", className: "text-slate-500", sort: (h) => h.interval_seconds, cell: (h) => `${dur(h.interval_seconds)} + ${dur(h.grace_seconds)} grace` },
          ]} />
        )}
      </Card>
      <Modal open={open} onClose={() => { setOpen(false); mutate(); }} title="New heartbeat">
        {created ? (
          <div className="space-y-3 text-sm">
            <p>Created. Ping this URL from your job (shown once):</p>
            <CopyField value={`${window.location.origin}${created.ping_path}`} />
            <div className="flex justify-end"><Button onClick={() => { setOpen(false); mutate(); }}>Done</Button></div>
          </div>
        ) : (
          <form className="space-y-4" onSubmit={async (e) => {
            e.preventDefault(); setErr(null);
            try { setCreated(await api("POST", "/heartbeats", { name: f.name, service_id: f.service || svc?.services[0]?.id, interval_seconds: Number(f.interval), grace_seconds: Number(f.grace) })); }
            catch (x) { setErr(x); }
          }}>
            {err !== null && <ErrorNote error={err} />}
            <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
            <Field label="Service">{(id) => <Select id={id} value={f.service || svc?.services[0]?.id || ""} onChange={(e) => setF({ ...f, service: e.target.value })}>{(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Expected every (s)">{(id) => <Input id={id} type="number" min={10} value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })} />}</Field>
              <Field label="Grace (s)">{(id) => <Input id={id} type="number" min={0} value={f.grace} onChange={(e) => setF({ ...f, grace: e.target.value })} />}</Field>
            </div>
            <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit">Create</Button></div>
          </form>
        )}
      </Modal>
    </>
  );
}
