"use client";

import { ArrowLeftRight, CalendarClock, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR, { mutate } from "swr";
import { Badge, Button, Card, CardHeader, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Member, Override, Schedule, Shift, Swap } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime } from "@/lib/format";

interface OnCall { user: { id: string; name: string; email: string } | null }

function WhoIsOnCall({ s }: { s: Schedule }) {
  const { data } = useSWR<OnCall>(`/oncall?schedule=${s.id}`, fetcher, { refreshInterval: 30000 });
  return (
    <div className="flex items-center justify-between px-4 py-3">
      <div>
        <p className="font-medium">{s.name}</p>
        <p className="text-xs text-slate-500">{s.timezone}</p>
      </div>
      <p className="text-sm">{!data ? "…" : data.user ? <><span className="font-medium">{data.user.name || data.user.email}</span> <span className="text-slate-500">is on call</span></> : <span className="text-amber-800 dark:text-amber-400">Nobody on call</span>}</p>
    </div>
  );
}

export default function OnCall() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ schedules: Schedule[] }>("/schedules", fetcher);
  const [open, setOpen] = useState(false);
  const [layerFor, setLayerFor] = useState<Schedule | null>(null);
  const [overrideFor, setOverrideFor] = useState<Schedule | null>(null);
  const [swapFor, setSwapFor] = useState<Schedule | null>(null);
  return (
    <>
      <PageHeader title="On-call" description="Who gets paged right now, per schedule." actions={me.can.manage && <Button onClick={() => setOpen(true)}><Plus className="h-4 w-4" />New schedule</Button>} />
      <SwapRequests />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.schedules.length === 0 ? (
          <EmptyState icon={<CalendarClock className="h-8 w-8" />} title="No schedules">Create a schedule and add a rotation to decide who is on call.</EmptyState>
        ) : (
          <ul className="divide-y divide-slate-100 dark:divide-slate-800">
            {data.schedules.map((s) => (
              <li key={s.id}>
                <WhoIsOnCall s={s} />
                <Upcoming s={s} />
                <div className="flex flex-wrap gap-2 px-4 pb-3">
                  {me.can.manage && <Button variant="ghost" size="sm" onClick={() => setLayerFor(s)}>Add rotation</Button>}
                  {me.can.manage && <Button variant="ghost" size="sm" onClick={() => setOverrideFor(s)}>Add override</Button>}
                  {me.can.respond && <Button variant="ghost" size="sm" onClick={() => setSwapFor(s)}><ArrowLeftRight className="h-4 w-4" />Swap my shift</Button>}
                </div>
              </li>
            ))}
          </ul>
        )}
      </Card>
      <NewSchedule open={open} onClose={() => setOpen(false)} onDone={() => { setOpen(false); mutate(); }} />
      <AddLayer schedule={layerFor} onClose={() => setLayerFor(null)} />
      <AddOverride schedule={overrideFor} onClose={() => setOverrideFor(null)} />
      <SwapShift schedule={swapFor} onClose={() => setSwapFor(null)} />
    </>
  );
}

// Datetime inputs hold local wall-clock time; the API wants instants.
const toLocalInput = (d: Date) => new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
const fromLocalInput = (v: string) => new Date(v).toISOString();
const range = (a: string, b: string) => `${fullTime(a)} to ${fullTime(b)}`;

function Upcoming({ s }: { s: Schedule }) {
  const { me } = useAuth();
  const toast = useToast();
  const { data: sh } = useSWR<{ shifts: Shift[] }>(`/schedules/${s.id}/shifts`, fetcher, { refreshInterval: 60000 });
  const { data: ov, mutate: mutateOv } = useSWR<{ overrides: Override[] }>(`/schedules/${s.id}/overrides`, fetcher);
  if (!sh) return null;
  const rows = sh.shifts.slice(0, 8);
  return (
    <div className="px-4 pb-3">
      <p className="mb-1 text-xs font-medium uppercase tracking-wide text-slate-500">Next 14 days</p>
      {rows.length === 0 ? <p className="text-sm text-slate-500">No shifts are scheduled.</p> : (
        <ul className="space-y-1 text-sm">
          {rows.map((r, i) => (
            <li key={i} className="flex flex-wrap items-center gap-2">
              <span className={r.user_id === me.user.id ? "font-medium" : ""}>{r.user_name || "Unknown"}{r.user_id === me.user.id ? " (you)" : ""}</span>
              <span className="text-slate-500">{range(r.starts_at, r.ends_at)}</span>
              {r.source === "override" && <Badge tone="amber">Override</Badge>}
            </li>
          ))}
        </ul>
      )}
      {ov && ov.overrides.length > 0 && me.can.manage && (
        <div className="mt-3">
          <p className="mb-1 text-xs font-medium uppercase tracking-wide text-slate-500">Overrides</p>
          <ul className="space-y-1 text-sm">
            {ov.overrides.map((o) => (
              <li key={o.id} className="flex flex-wrap items-center gap-2">
                <span>{o.user_name}</span><span className="text-slate-500">{range(o.starts_at, o.ends_at)}</span>
                <Button variant="ghost" size="sm" aria-label={`Remove the override for ${o.user_name}`} onClick={async () => {
                  if (!confirm(`Remove the override for ${o.user_name}? The rotation applies again for that time.`)) return;
                  try { await api("DELETE", `/overrides/${o.id}`); toast("Override removed"); mutateOv(); mutate(`/schedules/${s.id}/shifts`); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
                }}><Trash2 className="h-4 w-4" /></Button>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

function SwapRequests() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, mutate: mutateSwaps } = useSWR<{ swaps: Swap[] }>("/swaps", fetcher, { refreshInterval: 20000 });
  if (!data || data.swaps.length === 0) return null;
  const act = async (id: string, action: "accept" | "decline" | "cancel") => {
    try {
      await api("POST", `/swaps/${id}/${action}`, {});
      toast(action === "accept" ? "You are now on call for that time" : action === "decline" ? "Declined" : "Request cancelled");
      mutateSwaps(); mutate((k) => typeof k === "string" && k.includes("/shifts"));
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); mutateSwaps(); }
  };
  const live = (w: Swap) => w.state === "pending" && !w.expired;
  return (
    <Card className="mb-6">
      <CardHeader title="Swap requests" subtitle="Nothing changes until the other person accepts." />
      <ul className="divide-y divide-slate-100 dark:divide-slate-800">
        {data.swaps.map((w) => (
          <li key={w.id} className="flex flex-wrap items-center justify-between gap-3 px-4 py-3 text-sm">
            <div>
              <p>
                {w.direction === "incoming" ? <><span className="font-medium">{w.from_name}</span> asks you to take</> : <>You asked <span className="font-medium">{w.to_name}</span> to take</>} {w.schedule}: {range(w.starts_at, w.ends_at)}
              </p>
              {w.note && <p className="text-xs text-slate-500">&ldquo;{w.note}&rdquo;</p>}
            </div>
            <div className="flex items-center gap-2">
              {w.state !== "pending" ? <Badge tone={w.state === "accepted" ? "green" : "slate"}>{w.state}</Badge> : w.expired ? <Badge>Expired</Badge> : null}
              {live(w) && w.direction === "incoming" && me.can.respond && <><Button size="sm" onClick={() => act(w.id, "accept")}>Accept</Button><Button size="sm" variant="secondary" onClick={() => act(w.id, "decline")}>Decline</Button></>}
              {w.state === "pending" && w.direction === "outgoing" && <Button size="sm" variant="ghost" onClick={() => act(w.id, "cancel")}>Cancel</Button>}
              {w.state === "pending" && w.expired && w.direction === "incoming" && <Button size="sm" variant="ghost" onClick={() => act(w.id, "decline")}>Dismiss</Button>}
            </div>
          </li>
        ))}
      </ul>
    </Card>
  );
}

function AddOverride({ schedule, onClose }: { schedule: Schedule | null; onClose: () => void }) {
  return <Modal open={!!schedule} onClose={onClose} title={`Override on ${schedule?.name ?? ""}`}>{schedule && <AddOverrideForm key={schedule.id} schedule={schedule} onClose={onClose} />}</Modal>;
}

function AddOverrideForm({ schedule, onClose }: { schedule: Schedule; onClose: () => void }) {
  const { data } = useSWR<{ members: Member[] }>("/members", fetcher);
  const toast = useToast();
  const [who, setWho] = useState("");
  const [start, setStart] = useState(() => toLocalInput(new Date(Date.now() + 3600e3)));
  const [end, setEnd] = useState(() => toLocalInput(new Date(Date.now() + 9 * 3600e3)));
  const [err, setErr] = useState<unknown>(null);
  const members = data?.members ?? [];
  return (
    <form className="space-y-4" onSubmit={async (e) => {
      e.preventDefault(); setErr(null);
      try {
        await api("POST", `/schedules/${schedule.id}/overrides`, { user_id: who || members[0]?.id, starts_at: fromLocalInput(start), ends_at: fromLocalInput(end) });
        toast("Override added"); mutate(`/schedules/${schedule.id}/shifts`); mutate(`/schedules/${schedule.id}/overrides`); mutate(`/oncall?schedule=${schedule.id}`); onClose();
      } catch (x) { setErr(x); }
    }}>
      {err !== null && <ErrorNote error={err} />}
      <p className="text-sm text-slate-500">Puts someone on call for a window, whoever the rotation says. Use it for cover that was agreed outside OpenDuty.</p>
      <Field label="Who is on call">{(id) => <Select id={id} value={who || members[0]?.id || ""} onChange={(e) => setWho(e.target.value)}>{members.map((m) => <option key={m.id} value={m.id}>{m.name || m.email}</option>)}</Select>}</Field>
      <div className="grid grid-cols-2 gap-3">
        <Field label="From">{(id) => <Input id={id} type="datetime-local" required value={start} onChange={(e) => setStart(e.target.value)} />}</Field>
        <Field label="Until">{(id) => <Input id={id} type="datetime-local" required value={end} onChange={(e) => setEnd(e.target.value)} />}</Field>
      </div>
      <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" disabled={members.length === 0}>Add override</Button></div>
    </form>
  );
}

function SwapShift({ schedule, onClose }: { schedule: Schedule | null; onClose: () => void }) {
  return <Modal open={!!schedule} onClose={onClose} title={`Swap my shift on ${schedule?.name ?? ""}`}>{schedule && <SwapShiftForm key={schedule.id} schedule={schedule} onClose={onClose} />}</Modal>;
}

function SwapShiftForm({ schedule, onClose }: { schedule: Schedule; onClose: () => void }) {
  const { me } = useAuth();
  const toast = useToast();
  // The moment the dialog opened: shifts are looked up from here, and the default window starts a little after it.
  const [opened] = useState(() => Date.now());
  const { data: sh } = useSWR<{ shifts: Shift[] }>(
    `/schedules/${schedule.id}/shifts?from=${encodeURIComponent(new Date(opened).toISOString())}&to=${encodeURIComponent(new Date(opened + 31 * 86400e3).toISOString())}`, fetcher);
  const { data: mem } = useSWR<{ members: Member[] }>("/members", fetcher);
  const mine = (sh?.shifts ?? []).filter((s) => s.user_id === me.user.id && new Date(s.ends_at).getTime() > opened);
  const [pick, setPick] = useState(0);
  const [who, setWho] = useState("");
  const [note, setNote] = useState("");
  const [times, setTimes] = useState<{ pick: number; start: string; end: string } | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const colleagues = (mem?.members ?? []).filter((m) => m.id !== me.user.id);
  const cur = mine[pick];
  // Until edited, the window is the whole of the chosen shift (or what is left of it, starting a little from now).
  const startDefault = cur ? toLocalInput(new Date(Math.max(new Date(cur.starts_at).getTime(), opened + 5 * 60e3))) : "";
  const endDefault = cur ? toLocalInput(new Date(cur.ends_at)) : "";
  const start = times?.pick === pick ? times.start : startDefault;
  const end = times?.pick === pick ? times.end : endDefault;
  return (
    <form className="space-y-4" onSubmit={async (e) => {
      e.preventDefault(); setErr(null);
      try {
        await api("POST", `/schedules/${schedule.id}/swaps`, { to_user_id: who || colleagues[0]?.id, starts_at: fromLocalInput(start), ends_at: fromLocalInput(end), note });
        toast("Request sent. Nothing changes until they accept."); mutate("/swaps"); onClose();
      } catch (x) { setErr(x); }
    }}>
      {err !== null && <ErrorNote error={err} />}
      {!sh ? <Spinner /> : mine.length === 0 ? <p className="text-sm text-slate-500">You have no upcoming shifts on this schedule in the next 31 days.</p> : (
        <>
          <Field label="Which shift">{(id) => <Select id={id} value={pick} onChange={(e) => setPick(Number(e.target.value))}>{mine.map((m, i) => <option key={i} value={i}>{range(m.starts_at, m.ends_at)}</option>)}</Select>}</Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="Hand over from" hint="Part of the shift is fine.">{(id) => <Input id={id} type="datetime-local" required value={start} onChange={(e) => setTimes({ pick, start: e.target.value, end })} />}</Field>
            <Field label="Until">{(id) => <Input id={id} type="datetime-local" required value={end} onChange={(e) => setTimes({ pick, start, end: e.target.value })} />}</Field>
          </div>
          <Field label="Ask">{(id) => <Select id={id} value={who || colleagues[0]?.id || ""} onChange={(e) => setWho(e.target.value)}>{colleagues.map((m) => <option key={m.id} value={m.id}>{m.name || m.email}</option>)}</Select>}</Field>
          <Field label="Note (optional)">{(id) => <Input id={id} maxLength={200} value={note} onChange={(e) => setNote(e.target.value)} placeholder="Dentist appointment" />}</Field>
        </>
      )}
      <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" disabled={mine.length === 0 || colleagues.length === 0}>Send request</Button></div>
    </form>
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
  const [limited, setLimited] = useState(false);
  const [days, setDays] = useState([1, 2, 3, 4, 5]);
  const [start, setStart] = useState("09:00");
  const [end, setEnd] = useState("17:00");
  const [handoff, setHandoff] = useState(() => new Date().toISOString().slice(0, 16));
  const [err, setErr] = useState<unknown>(null);
  return (
    <Modal open={!!schedule} onClose={onClose} title={`Add rotation to ${schedule?.name ?? ""}`}>
      <form className="space-y-4" onSubmit={async (e) => {
        e.preventDefault(); setErr(null);
        try {
          await api("POST", `/schedules/${schedule!.id}/layers`, { rotation_kind: kind, windows: limited ? [{ days, start, end }] : [], handoff_at: new Date(handoff).toISOString(), users, ...(kind === "custom" ? { shift_length_seconds: 12 * 3600 } : {}) });
          toast("Rotation added"); setUsers([]); mutate(`/schedules/${schedule!.id}/shifts`); mutate(`/oncall?schedule=${schedule!.id}`); onClose();
        } catch (x) { setErr(x); }
      }}>
        {err !== null && <ErrorNote error={err} />}
        <Field label="Rotation">{(id) => <Select id={id} value={kind} onChange={(e) => setKind(e.target.value)}><option value="daily">Daily</option><option value="weekly">Weekly</option><option value="custom">Every 12 hours</option></Select>}</Field>
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={limited} onChange={e => setLimited(e.target.checked)} />Limit coverage by day and time</label>
        {limited && <fieldset className="space-y-2 text-sm">
          <legend>Coverage in {schedule?.timezone}</legend>
          <div className="flex flex-wrap gap-2">{["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"].map((day, i) =>
            <label key={day}><input type="checkbox" checked={days.includes(i)} onChange={e => setDays(e.target.checked ? [...days, i] : days.filter(d => d !== i))} /> {day}</label>)}</div>
          <div className="flex gap-3">
            <Field label="Start">{id => <Input id={id} type="time" required value={start} onChange={e => setStart(e.target.value)} />}</Field>
            <Field label="End">{id => <Input id={id} type="time" required value={end} onChange={e => setEnd(e.target.value)} />}</Field>
          </div>
          <p>Earlier end times run overnight. Equal times cover a full day. Outside this window, lower layers apply or coverage is empty.</p>
        </fieldset>}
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
        <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" disabled={users.length === 0 || (limited && !days.length)}>Add</Button></div>
      </form>
    </Modal>
  );
}
