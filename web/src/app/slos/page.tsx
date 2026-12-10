"use client";

import { Plus, Target } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Check, Slo } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const windows = [7, 14, 28, 30];
const pct = (n: number | null, digits = 3) => (n === null ? "no data" : `${n.toFixed(digits)}%`);

// The share of the error budget left, as a bar: full is good, empty or negative is spent.
function Budget({ s }: { s: Slo }) {
  const v = s.status.budget_remaining;
  if (v === null) return <span className="text-slate-400">no data</span>;
  const w = Math.max(0, Math.min(100, v));
  const color = v < 0 ? "bg-red-600" : v < 25 ? "bg-amber-500" : "bg-emerald-600";
  return (
    <div className="flex items-center gap-2">
      <div className="h-2 w-28 rounded-sm bg-slate-200 dark:bg-slate-800" role="img" aria-label={`${v.toFixed(0)}% of the error budget left`}>
        <div className={`h-2 rounded-sm ${color}`} style={{ width: `${w}%` }} />
      </div>
      <span className={v < 0 ? "text-red-600 dark:text-red-400" : ""}>{v.toFixed(0)}%</span>
    </div>
  );
}

type Form = { id: string; name: string; check: string; target: string; days: string };
const blank: Form = { id: "", name: "", check: "", target: "99.9", days: "30" };

export default function Slos() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ slos: Slo[] }>("/slos", fetcher, { refreshInterval: 30000 });
  const { data: ck } = useSWR<{ checks: Check[] }>(me.can.manage ? "/checks" : null, fetcher);
  const [form, setForm] = useState<Form | null>(null);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);

  async function save(e: React.FormEvent) {
    e.preventDefault();
    if (!form) return;
    setBusy(true);
    setErr(null);
    try {
      const target = Number(form.target);
      if (!Number.isFinite(target) || target < 90 || target >= 100) throw new Error("Target must be at least 90 and below 100, for example 99.9");
      const body = { name: form.name.trim(), target, window_days: Number(form.days) };
      if (form.id) await api("PATCH", `/slos/${form.id}`, body);
      else await api("POST", "/slos", { ...body, check_id: form.check || ck?.checks[0]?.id });
      setForm(null);
      await mutate();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }

  async function act(fn: () => Promise<unknown>) {
    setErr(null);
    try {
      await fn();
      await mutate();
    } catch (x) {
      setErr(x);
    }
  }

  return (
    <>
      <PageHeader title="SLOs" description="How reliably a check has to succeed, and how fast the error budget is being spent. A fast burn pages; a slow one opens a low-urgency incident."
        actions={me.can.manage && <Button onClick={() => { setErr(null); setForm(blank); }}><Plus className="h-4 w-4" />New objective</Button>} />
      {err !== null && !form && <div className="mb-3"><ErrorNote error={err} /></div>}
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.slos.length === 0 ? (
          <EmptyState icon={<Target className="h-8 w-8" />} title="No objectives">Pick a check and say how often it has to succeed, such as 99.9% over 30 days. A latency objective is a check with a response-time limit.</EmptyState>
        ) : (
          <DataTable rows={data.slos} rowKey={(s) => s.id} columns={[
            { header: "Objective", className: "font-medium", sort: (s) => s.name, cell: (s) => <>{s.name}{!s.enabled && <span className="ml-2 text-xs text-slate-400">paused</span>}</> },
            { header: "Check", className: "text-slate-500", sort: (s) => s.check_name, cell: (s) => s.check_name },
            { header: "Target", sort: (s) => s.target, cell: (s) => `${s.target}% / ${s.window_days}d` },
            { header: "Achieved", sort: (s) => s.status.sli ?? -1, cell: (s) => (
              s.status.met === null ? <span className="text-slate-400">no data</span>
                : <span className={s.status.met ? "" : "text-red-600 dark:text-red-400"}>{pct(s.status.sli)}</span>
            ) },
            { header: "Error budget left", sort: (s) => s.status.budget_remaining ?? -1e9, cell: (s) => <Budget s={s} /> },
            { header: "Burn (1h)", className: "text-slate-500", sort: (s) => s.status.burn_1h, cell: (s) => `${s.status.burn_1h.toFixed(1)}x` },
            { header: "Alert", sort: (s) => s.status.alert, cell: (s) => (
              <Badge tone={s.status.alert === "fast" ? "red" : s.status.alert === "slow" ? "amber" : "green"}>{s.status.alert === "ok" ? "ok" : `${s.status.alert} burn`}</Badge>
            ) },
            ...(me.can.manage ? [{
              header: "", cell: (s: Slo) => (
                <div className="flex justify-end gap-2">
                  <Button size="sm" variant="secondary" onClick={() => void act(() => api("PATCH", `/slos/${s.id}`, { enabled: !s.enabled }))}>{s.enabled ? "Pause" : "Resume"}</Button>
                  <Button size="sm" variant="secondary" onClick={() => { setErr(null); setForm({ id: s.id, name: s.name, check: s.check_id, target: String(s.target), days: String(s.window_days) }); }}>Edit</Button>
                  <Button size="sm" variant="danger" onClick={() => { if (confirm(`Delete "${s.name}"? Any burn incident it has open is resolved.`)) void act(() => api("DELETE", `/slos/${s.id}`)); }}>Delete</Button>
                </div>
              ),
            }] : []),
          ]} />
        )}
      </Card>
      <p className="mt-3 text-xs text-slate-500">Counts every probe from every agent. Planned maintenance counts against the objective. A burn alert needs at least 3 failed probes.</p>
      <Modal open={form !== null} onClose={() => setForm(null)} title={form?.id ? "Edit objective" : "New objective"}>
        {form && (
          <form className="space-y-4" onSubmit={save}>
            {err !== null && <ErrorNote error={err} />}
            <Field label="Name">{(id) => <Input id={id} required value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder="Checkout availability" />}</Field>
            {!form.id && (
              <Field label="Check">{(id) => (
                <Select id={id} value={form.check || ck?.checks[0]?.id || ""} onChange={(e) => setForm({ ...form, check: e.target.value })}>
                  {(ck?.checks ?? []).map((c) => <option key={c.id} value={c.id}>{c.name}</option>)}
                </Select>
              )}</Field>
            )}
            <div className="grid grid-cols-2 gap-3">
              <Field label="Target (%)" hint="90 up to, not including, 100.">{(id) => <Input id={id} inputMode="decimal" required value={form.target} onChange={(e) => setForm({ ...form, target: e.target.value })} />}</Field>
              <Field label="Window">{(id) => <Select id={id} value={form.days} onChange={(e) => setForm({ ...form, days: e.target.value })}>{windows.map((d) => <option key={d} value={d}>{d} days</option>)}</Select>}</Field>
            </div>
            <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setForm(null)}>Cancel</Button><Button type="submit" loading={busy}>{form.id ? "Save" : "Create"}</Button></div>
          </form>
        )}
      </Modal>
    </>
  );
}
