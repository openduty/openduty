"use client";

import { Workflows } from "./workflows";
import { HeartPulse, Plus } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Heartbeat, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { dur, timeAgo, when } from "@/lib/format";

function EditHeartbeat({ hb, canManage, onClose, onDone }: { hb: Heartbeat; canManage: boolean; onClose: () => void; onDone: () => void }) {
  const [f, setF] = useState({ name: hb.name, interval: String(hb.interval_seconds), grace: String(hb.grace_seconds), maxRun: hb.max_duration_seconds ? String(hb.max_duration_seconds) : "" });
  const [err, setErr] = useState<unknown>(null);
  return (
    <form className="space-y-4" onSubmit={async (e) => {
      e.preventDefault(); setErr(null);
      try {
        const maxRun = f.maxRun === "" ? 0 : Number(f.maxRun);
        if (!Number.isInteger(maxRun) || maxRun < 0 || maxRun > 604800) throw new Error("Longest run must be a whole number of seconds, up to 604800 (7 days)");
        await api("PATCH", `/heartbeats/${hb.id}`, { name: f.name, interval_seconds: Number(f.interval), grace_seconds: Number(f.grace), max_duration_seconds: maxRun });
        onDone();
      } catch (x) { setErr(x); }
    }}>
      {err !== null && <ErrorNote error={err} />}
      <Field label="Name">{(id) => <Input id={id} required disabled={!canManage} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Expected every (s)">{(id) => <Input id={id} type="number" min={10} disabled={!canManage} value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })} />}</Field>
        <Field label="Grace (s)">{(id) => <Input id={id} type="number" min={0} disabled={!canManage} value={f.grace} onChange={(e) => setF({ ...f, grace: e.target.value })} />}</Field>
      </div>
      <Field label="Longest run (s)" hint="Optional. Needs your job to ping /start when it begins. Empty means no limit.">{(id) => <Input id={id} type="number" min={1} max={604800} placeholder="No limit" disabled={!canManage} value={f.maxRun} onChange={(e) => setF({ ...f, maxRun: e.target.value })} />}</Field>
      <p className="text-xs text-slate-500">The ping URL was shown once when it was created and cannot be shown again.</p>
      <div className="flex justify-between gap-2">
        {canManage ? <Button type="button" variant="ghost" onClick={async () => {
          if (!confirm(`Delete ${hb.name}? Its ping URL stops working.`)) return;
          try { await api("DELETE", `/heartbeats/${hb.id}`); onDone(); } catch (x) { setErr(x); }
        }}>Delete</Button> : <span />}
        <div className="flex gap-2"><Button type="button" variant="ghost" onClick={onClose}>{canManage ? "Cancel" : "Close"}</Button>{canManage && <Button type="submit">Save</Button>}</div>
      </div>
    </form>
  );
}

export default function Heartbeats() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ heartbeats: Heartbeat[] }>("/heartbeats", fetcher, { refreshInterval: 10000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<Heartbeat | null>(null);
  const [f, setF] = useState({ name: "", service: "", interval: "300", grace: "60", maxRun: "" });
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
            { header: "Name", className: "font-medium", sort: (h) => h.name, cell: (h) => <button type="button" className="text-left hover:text-brand-600 hover:underline" onClick={() => setEditing(h)}>{h.name}</button> },
            { header: "State", sort: (h) => (h.overrun ? "overrunning" : h.running ? "running" : h.state), cell: (h) => (
              <div className="flex flex-wrap gap-1">
                <Badge tone={h.state === "late" || h.state === "down" ? "red" : h.state === "healthy" || h.state === "up" ? "green" : "slate"}>{h.state}</Badge>
                {h.overrun ? <Badge tone="red">Running too long</Badge> : h.running && <Badge tone="blue">Running</Badge>}
              </div>
            ) },
            { header: "Last ping", className: "text-slate-500", sort: (h) => when(h.last_ping_at), cell: (h) => timeAgo(h.last_ping_at) },
            { header: "Last run", className: "text-slate-500", sort: (h) => h.last_duration_ms,
              cell: (h) => (h.last_duration_ms === null ? "—" : dur(h.last_duration_ms / 1000)) + (h.max_duration_seconds ? ` (limit ${dur(h.max_duration_seconds)})` : "") },
            { header: "Expected every", className: "text-slate-500", sort: (h) => h.interval_seconds, cell: (h) => `${dur(h.interval_seconds)} + ${dur(h.grace_seconds)} grace` },
          ]} />
        )}
      </Card>
      <Workflows services={svc?.services ?? []} manage={me.can.manage} />
      <Modal open={editing !== null} onClose={() => setEditing(null)} title="Edit heartbeat">
        {editing && <EditHeartbeat key={editing.id} hb={editing} canManage={me.can.manage} onClose={() => setEditing(null)} onDone={() => { setEditing(null); mutate(); }} />}
      </Modal>
      <Modal open={open} onClose={() => { setOpen(false); mutate(); }} title="New heartbeat">
        {created ? (
          <div className="space-y-3 text-sm">
            <p>Created. Ping this URL from your job (shown once):</p>
            <CopyField value={`${window.location.origin}${created.ping_path}`} />
            <p className="text-slate-500">To time a run, also ping <code className="font-mono text-xs">/start</code> when it begins, and <code className="font-mono text-xs">/fail</code> if it fails:</p>
            <CopyField value={`${window.location.origin}${created.ping_path}/start`} />
            <div className="flex justify-end"><Button onClick={() => { setOpen(false); mutate(); }}>Done</Button></div>
          </div>
        ) : (
          <form className="space-y-4" onSubmit={async (e) => {
            e.preventDefault(); setErr(null);
            try {
              const maxRun = f.maxRun === "" ? 0 : Number(f.maxRun);
              if (!Number.isInteger(maxRun) || maxRun < 0 || maxRun > 604800) throw new Error("Longest run must be a whole number of seconds, up to 604800 (7 days)");
              setCreated(await api("POST", "/heartbeats", { name: f.name, service_id: f.service || svc?.services[0]?.id, interval_seconds: Number(f.interval), grace_seconds: Number(f.grace), max_duration_seconds: maxRun }));
            }
            catch (x) { setErr(x); }
          }}>
            {err !== null && <ErrorNote error={err} />}
            <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
            <Field label="Service">{(id) => <Select id={id} value={f.service || svc?.services[0]?.id || ""} onChange={(e) => setF({ ...f, service: e.target.value })}>{(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label="Expected every (s)">{(id) => <Input id={id} type="number" min={10} value={f.interval} onChange={(e) => setF({ ...f, interval: e.target.value })} />}</Field>
              <Field label="Grace (s)">{(id) => <Input id={id} type="number" min={0} value={f.grace} onChange={(e) => setF({ ...f, grace: e.target.value })} />}</Field>
            </div>
            <Field label="Longest run (s)" hint="Optional. Needs your job to ping /start when it begins. If it is still running after this long, you are paged.">{(id) => <Input id={id} type="number" min={1} max={604800} placeholder="No limit" value={f.maxRun} onChange={(e) => setF({ ...f, maxRun: e.target.value })} />}</Field>
            <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit">Create</Button></div>
          </form>
        )}
      </Modal>
    </>
  );
}
