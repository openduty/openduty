"use client";

import { CalendarClock, Plus } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Button, Card, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Member, Schedule } from "@/lib/api";
import { useAuth } from "@/lib/auth";

interface OnCall { user: { id: string; name: string; email: string } | null }

function WhoIsOnCall({ s }: { s: Schedule }) {
  const { data } = useSWR<OnCall>(`/oncall?schedule=${s.id}`, fetcher, { refreshInterval: 30000 });
  return (
    <div className="flex items-center justify-between px-4 py-3">
      <div>
        <p className="font-medium">{s.name}</p>
        <p className="text-xs text-slate-500">{s.timezone}</p>
      </div>
      <p className="text-sm">{!data ? "…" : data.user ? <><span className="font-medium">{data.user.name || data.user.email}</span> <span className="text-slate-500">is on call</span></> : <span className="text-amber-600">Nobody on call</span>}</p>
    </div>
  );
}

export default function OnCall() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ schedules: Schedule[] }>("/schedules", fetcher);
  const [open, setOpen] = useState(false);
  const [layerFor, setLayerFor] = useState<Schedule | null>(null);
  return (
    <>
      <PageHeader title="On-call" description="Who gets paged right now, per schedule." actions={me.can.manage && <Button onClick={() => setOpen(true)}><Plus className="h-4 w-4" />New schedule</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.schedules.length === 0 ? (
          <EmptyState icon={<CalendarClock className="h-8 w-8" />} title="No schedules">Create a schedule and add a rotation to decide who is on call.</EmptyState>
        ) : (
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {data.schedules.map((s) => (
              <li key={s.id}>
                <WhoIsOnCall s={s} />
                {me.can.manage && <div className="px-4 pb-3"><Button variant="ghost" size="sm" onClick={() => setLayerFor(s)}>Add rotation</Button></div>}
              </li>
            ))}
          </ul>
        )}
      </Card>
      <NewSchedule open={open} onClose={() => setOpen(false)} onDone={() => { setOpen(false); mutate(); }} />
      <AddLayer schedule={layerFor} onClose={() => setLayerFor(null)} />
    </>
  );
}

function NewSchedule({ open, onClose, onDone }: { open: boolean; onClose: () => void; onDone: () => void }) {
  const [name, setName] = useState("");
  const [tz, setTz] = useState(Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC");
  const [err, setErr] = useState<unknown>(null);
  return (
    <Modal open={open} onClose={onClose} title="New schedule">
      <form className="space-y-4" onSubmit={async (e) => { e.preventDefault(); setErr(null); try { await api("POST", "/schedules", { name, timezone: tz }); setName(""); onDone(); } catch (x) { setErr(x); } }}>
        {err !== null && <ErrorNote error={err} />}
        <Field label="Name">{(id) => <Input id={id} required value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        <Field label="Time zone" hint="IANA name, e.g. Europe/Berlin. Shifts follow this zone through daylight saving.">{(id) => <Input id={id} required value={tz} onChange={(e) => setTz(e.target.value)} />}</Field>
        <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit">Create</Button></div>
      </form>
    </Modal>
  );
}

function AddLayer({ schedule, onClose }: { schedule: Schedule | null; onClose: () => void }) {
  const { data } = useSWR<{ members: Member[] }>(schedule ? "/members" : null, fetcher);
  const toast = useToast();
  const [kind, setKind] = useState("weekly");
  const [users, setUsers] = useState<string[]>([]);
  const [handoff, setHandoff] = useState(() => new Date().toISOString().slice(0, 16));
  const [err, setErr] = useState<unknown>(null);
  return (
    <Modal open={!!schedule} onClose={onClose} title={`Add rotation to ${schedule?.name ?? ""}`}>
      <form className="space-y-4" onSubmit={async (e) => {
        e.preventDefault(); setErr(null);
        try {
          await api("POST", `/schedules/${schedule!.id}/layers`, { rotation_kind: kind, handoff_at: new Date(handoff).toISOString(), users, ...(kind === "custom" ? { shift_length_seconds: 12 * 3600 } : {}) });
          toast("Rotation added"); setUsers([]); onClose();
        } catch (x) { setErr(x); }
      }}>
        {err !== null && <ErrorNote error={err} />}
        <Field label="Rotation">{(id) => <Select id={id} value={kind} onChange={(e) => setKind(e.target.value)}><option value="daily">Daily</option><option value="weekly">Weekly</option><option value="custom">Every 12 hours</option></Select>}</Field>
        <Field label="First handoff">{(id) => <Input id={id} type="datetime-local" required value={handoff} onChange={(e) => setHandoff(e.target.value)} />}</Field>
        <fieldset>
          <legend className="mb-1 text-sm font-medium">People, in order</legend>
          <div className="space-y-1">
            {(data?.members ?? []).map((m) => (
              <label key={m.id} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={users.includes(m.id)} onChange={(e) => setUsers(e.target.checked ? [...users, m.id] : users.filter((u) => u !== m.id))} />
                {m.name || m.email}
              </label>
            ))}
          </div>
        </fieldset>
        <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" disabled={users.length === 0}>Add</Button></div>
      </form>
    </Modal>
  );
}
