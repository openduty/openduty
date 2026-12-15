"use client";

import { useState } from "react";
import useSWR, { mutate } from "swr";
import { Button, ErrorNote, Field, Input, Modal, useToast } from "@/components/ui";
import { api, fetcher, type Schedule } from "@/lib/api";

type Window = { days: number[]; start: string; end: string };
export type Hours = { windows: Window[]; timezone: string };
type Layer = Hours & { layer_index: number; rotation_kind: string };
const days = ["Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"];

export function HoursFields({ value, change, zone }: { value: Hours; change: (v: Hours) => void; zone: string }) {
  const { windows } = value;
  const set = (next: Window[]) => change({ ...value, windows: next });
  return (
    <fieldset className="space-y-2 text-sm">
      <legend className="font-medium">Coverage hours</legend>
      <Field label="Rotation time zone">
        {(id) => <Input id={id} placeholder={zone} value={value.timezone} onChange={(e) => change({ ...value, timezone: e.target.value })} />}
      </Field>
      <p>Leave blank to use {zone}. Handoffs continue outside coverage hours.</p>
      {!windows.length && <p>Continuous coverage</p>}
      {windows.map((w, i) => {
        const update = (patch: Partial<Window>) => set(windows.map((item, j) => i === j ? { ...w, ...patch } : item));
        return (
          <fieldset key={i} className="space-y-2 rounded border border-slate-300 p-3 dark:border-slate-700">
            <legend>Window {i + 1}</legend>
            <div className="flex flex-wrap gap-2">
              {days.map((day, j) => (
                <label key={day} className="flex items-center gap-1">
                  <input type="checkbox" checked={w.days.includes(j + 1)} onChange={(e) => update({ days: e.target.checked ? [...w.days, j + 1] : w.days.filter(d => d !== j + 1) })} />
                  {day}
                </label>
              ))}
            </div>
            <div className="grid grid-cols-2 gap-2">
              <Field label="Starts">{(id) => <Input id={id} type="time" required value={w.start} onChange={e => update({ start: e.target.value })} />}</Field>
              <Field label="Ends">{(id) => <Input id={id} type="time" required value={w.end} onChange={e => update({ end: e.target.value })} />}</Field>
            </div>
            {!w.days.length && <p role="alert">Select at least one weekday.</p>}
            {w.end <= w.start && <p>Ends the following day.</p>}
            <Button type="button" size="sm" variant="ghost" onClick={() => set(windows.filter((_, j) => i !== j))}>Remove window</Button>
          </fieldset>
        );
      })}
      <Button type="button" size="sm" variant="ghost" disabled={windows.length >= 64} onClick={() => set([...windows, { days: [1, 2, 3, 4, 5], start: "09:00", end: "17:00" }])}>Add window</Button>
    </fieldset>
  );
}

export function RotationHours({ schedule }: { schedule: Schedule }) {
  const path = `/schedules/${schedule.id}/layers`;
  const { data, error } = useSWR<{ layers: Layer[] }>(path, fetcher);
  const [editing, setEditing] = useState<Layer | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const toast = useToast();
  if (error) return <ErrorNote error={error} />;
  return (
    <>
      {data?.layers.map(l => (
        <Button key={l.layer_index} variant="ghost" size="sm" onClick={() => { setEditing(l); setErr(null); }}>
          Edit hours · {l.rotation_kind} #{l.layer_index + 1}
        </Button>
      ))}
      <Modal open={!!editing} title={`Edit rotation hours on ${schedule.name}`} onClose={() => setEditing(null)}>
        {editing && <form className="space-y-4" onSubmit={async e => {
          e.preventDefault();
          try {
            await api("PUT", `${path}/${editing.layer_index}/windows`, { windows: editing.windows, timezone: editing.timezone });
            mutate(path);
            mutate(`/schedules/${schedule.id}/shifts`);
            mutate(`/oncall?schedule=${schedule.id}`);
            toast("Rotation hours saved");
            setEditing(null);
          } catch (x) { setErr(x); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <HoursFields value={editing} change={v => setEditing({ ...editing, ...v })} zone={schedule.timezone} />
          <Button type="submit" disabled={editing.windows.some(w => !w.days.length)}>Save hours</Button>
        </form>}
      </Modal>
    </>
  );
}
