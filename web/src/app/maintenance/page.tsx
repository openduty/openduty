"use client";

import { Wrench, Plus } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { MaintenanceWindow, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime, when } from "@/lib/format";

const tone = { active: "amber", upcoming: "blue", ended: "slate", cancelled: "slate" } as const;
const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";

// <input type=datetime-local> holds local wall-clock time; the API wants an instant.
const toISO = (v: string) => new Date(v).toISOString();
const localNow = (plusHours: number) => {
  const d = new Date(Date.now() + plusHours * 3600e3);
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset());
  return d.toISOString().slice(0, 16);
};

export default function Maintenance() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ maintenance_windows: MaintenanceWindow[] }>("/maintenance-windows", fetcher, { refreshInterval: 15000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ name: "", service: "", start: localNow(0), end: localNow(2), recurrence: "none", until: "", note: "" });
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const name = (id: string | null) => (id ? svc?.services.find((s) => s.id === id)?.name ?? "one service" : "All services");

  async function cancel(w: MaintenanceWindow) {
    const msg = w.status === "active"
      ? `End "${w.name}" now? Alerts being held for it will page immediately.`
      : `Cancel "${w.name}"?`;
    if (!confirm(msg)) return;
    try { await api("DELETE", `/maintenance-windows/${w.id}`); mutate(); } catch (x) { setErr(x); }
  }

  return (
    <>
      <PageHeader title="Maintenance" description="Planned work. Alerts during a window are recorded but nobody is paged; anything still broken when it ends pages as normal."
        actions={me.can.manage && <Button onClick={() => { setErr(null); setOpen(true); }}><Plus className="h-4 w-4" />Schedule maintenance</Button>} />
      {err !== null && !open && <div className="mb-3"><ErrorNote error={err} /></div>}
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.maintenance_windows.length === 0 ? (
          <EmptyState icon={<Wrench className="h-8 w-8" />} title="No maintenance windows">Schedule one before a deploy or upgrade so expected alerts do not wake anyone.</EmptyState>
        ) : (
          <DataTable rows={data.maintenance_windows} rowKey={(w) => w.id} columns={[
            { header: "Name", className: "font-medium", sort: (w) => w.name, cell: (w) => w.name },
            { header: "Applies to", className: "text-slate-500", sort: (w) => name(w.service_id), cell: (w) => name(w.service_id) },
            { header: "When", className: "text-slate-500", sort: (w) => when(w.status === "upcoming" && w.next_start ? w.next_start : w.starts_at), cell: (w) => (
              <>
                {fullTime(w.status === "upcoming" && w.next_start ? w.next_start : w.starts_at)}
                <span className="text-slate-400"> to </span>
                {w.recurrence === "none" ? fullTime(w.ends_at) : new Date(w.ends_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}
              </>
            ) },
            { header: "Repeats", className: "text-slate-500", sort: (w) => w.recurrence, cell: (w) => <>{w.recurrence === "none" ? "Once" : w.recurrence === "daily" ? "Daily" : "Weekly"}{w.repeat_until ? ` until ${new Date(w.repeat_until).toLocaleDateString()}` : ""}</> },
            { header: "Status", sort: (w) => w.status, cell: (w) => <Badge tone={tone[w.status]}>{w.status === "active" ? `Active until ${new Date(w.active_until ?? w.ends_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}` : w.status}</Badge> },
            { header: "", className: "text-right", cell: (w) => me.can.manage && (w.status === "active" || w.status === "upcoming") && <Button variant="ghost" onClick={() => cancel(w)}>{w.status === "active" ? "End now" : "Cancel"}</Button> },
          ]} />
        )}
      </Card>
      <Modal open={open} onClose={() => setOpen(false)} title="Schedule maintenance">
        <form className="space-y-4" onSubmit={async (e) => {
          e.preventDefault(); setErr(null); setBusy(true);
          try {
            await api("POST", "/maintenance-windows", {
              name: f.name, service_id: f.service || null, starts_at: toISO(f.start), ends_at: toISO(f.end),
              recurrence: f.recurrence, repeat_until: f.until ? toISO(f.until) : null, timezone: zone, public_note: f.note,
            });
            setOpen(false); mutate();
          } catch (x) { setErr(x); } finally { setBusy(false); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Name">{(id) => <Input id={id} required maxLength={200} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder="Database upgrade" />}</Field>
          <Field label="Applies to">{(id) => (
            <Select id={id} value={f.service} onChange={(e) => setF({ ...f, service: e.target.value })}>
              <option value="">All services</option>
              {(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
            </Select>
          )}</Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="Starts">{(id) => <Input id={id} type="datetime-local" required value={f.start} onChange={(e) => setF({ ...f, start: e.target.value })} />}</Field>
            <Field label="Ends">{(id) => <Input id={id} type="datetime-local" required value={f.end} onChange={(e) => setF({ ...f, end: e.target.value })} />}</Field>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field label="Repeats" hint={`Keeps the same clock time in ${zone}, including across daylight saving.`}>{(id) => (
              <Select id={id} value={f.recurrence} onChange={(e) => setF({ ...f, recurrence: e.target.value })}>
                <option value="none">Does not repeat</option><option value="daily">Daily</option><option value="weekly">Weekly</option>
              </Select>
            )}</Field>
            {f.recurrence !== "none" && <Field label="Repeat until (optional)">{(id) => <Input id={id} type="datetime-local" value={f.until} onChange={(e) => setF({ ...f, until: e.target.value })} />}</Field>}
          </div>
          <Field label="Note for the public status page" hint="Shown to anyone who can see your status page. Leave empty to show only the time.">{(id) => <Textarea id={id} maxLength={500} rows={2} value={f.note} onChange={(e) => setF({ ...f, note: e.target.value })} />}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit" loading={busy}>Schedule</Button></div>
        </form>
      </Modal>
    </>
  );
}
