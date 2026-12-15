"use client";

import { Filter, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, DataTable, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { AlertRule, RuleCondition, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const builtin = ["source", "severity", "summary", "urgency", "dedup_key"];
const ops: [RuleCondition["op"], string][] = [
  ["eq", "is"], ["ne", "is not"], ["contains", "contains"], ["not_contains", "does not contain"], ["regex", "matches pattern"], ["exists", "is present"],
];
const opLabel = Object.fromEntries(ops) as Record<string, string>;

type Form = {
  name: string; service: string; position: string; action: "suppress" | "apply"; conditions: RuleCondition[];
  route: string; urgency: string; severity: string; group: string; window: string; expires: string;
};
const blank = (service: string): Form => ({ name: "", service, position: "", action: "suppress", conditions: [{ field: "severity", op: "eq", value: "" }], route: "", urgency: "", severity: "", group: "", window: "", expires: "" });

const toLocal = (iso: string | null) => {
  if (!iso) return "";
  const d = new Date(iso);
  d.setMinutes(d.getMinutes() - d.getTimezoneOffset());
  return d.toISOString().slice(0, 16);
};
const describe = (c: RuleCondition) => `${c.field} ${opLabel[c.op] ?? c.op}${c.op === "exists" ? "" : ` "${c.value ?? ""}"`}`;

export default function AlertRules() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ alert_rules: AlertRule[] }>("/alert-rules", fetcher, { refreshInterval: 15000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [editing, setEditing] = useState<AlertRule | "new" | null>(null);
  const [f, setF] = useState<Form>(blank(""));
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const services = svc?.services ?? [];
  const name = (id: string) => services.find((s) => s.id === id)?.name ?? "unknown";

  function openForm(r: AlertRule | "new") {
    setErr(null);
    setEditing(r);
    setF(r === "new" ? blank(services[0]?.id ?? "") : {
      name: r.name, service: r.service_id, position: String(r.position), action: r.action, conditions: r.conditions.length ? r.conditions : [],
      route: r.route_service_id, urgency: r.set_urgency, severity: r.set_severity, group: r.group_by.join(", "), window: String(r.group_window_seconds || ""), expires: toLocal(r.expires_at),
    });
  }
  const setCond = (i: number, c: Partial<RuleCondition>) => setF({ ...f, conditions: f.conditions.map((x, j) => (j === i ? { ...x, ...c } : x)) });

  async function save(e: React.FormEvent) {
    e.preventDefault(); setErr(null); setBusy(true);
    const conditions = f.conditions.map((c) => (c.op === "exists" ? { field: c.field, op: c.op } : c));
    const body: Record<string, unknown> = { name: f.name, action: f.action, conditions };
    if (f.action === "apply") {
      Object.assign(body, {
        route_service_id: f.route, set_urgency: f.urgency, set_severity: f.severity,
        group_by: f.group.split(",").map((x) => x.trim()).filter(Boolean),
        group_window_seconds: f.group.trim() ? Number(f.window) : 0,
      });
    } else {
      Object.assign(body, { route_service_id: "", set_urgency: "", set_severity: "", group_by: [] });
    }
    if (f.position) body.position = Number(f.position);
    if (f.expires) body.expires_at = new Date(f.expires).toISOString();
    else if (editing !== "new") body.never_expires = true;
    try {
      if (editing === "new") await api("POST", "/alert-rules", { ...body, service_id: f.service });
      else if (editing) await api("PATCH", `/alert-rules/${editing.id}`, body);
      setEditing(null); mutate();
    } catch (x) { setErr(x); } finally { setBusy(false); }
  }

  const effects = (r: AlertRule) => {
    if (r.action === "suppress") return <Badge tone="amber">Drop the alert</Badge>;
    const out: string[] = [];
    if (r.route_service_id) out.push(`route to ${name(r.route_service_id)}`);
    if (r.set_urgency) out.push(`urgency ${r.set_urgency}`);
    if (r.set_severity) out.push(`severity ${r.set_severity}`);
    if (r.group_by.length) out.push(`group by ${r.group_by.join(", ")} ${r.group_window_seconds ? `in ${r.group_window_seconds}s windows` : "until resolved"}`);
    return <span className="text-slate-500">{out.join("; ")}</span>;
  };

  return (
    <>
      <PageHeader title="Alert rules" description="Run on every alert a service receives, before an incident opens. The first matching rule in order decides: drop the alert, send it to another service, change its urgency or severity, or group related alerts into one incident."
        actions={me.can.manage && <Button onClick={() => openForm("new")} disabled={services.length === 0}><Plus className="h-4 w-4" />New rule</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.alert_rules.length === 0 ? (
          <EmptyState icon={<Filter className="h-8 w-8" />} title="No alert rules">Every alert opens or joins an incident as it arrives. Add a rule to silence noise, route by team, or group alerts that share a cause.</EmptyState>
        ) : (
          <DataTable rows={data.alert_rules} rowKey={(r) => r.id} columns={[
            { header: "Service", className: "text-slate-500", sort: (r) => name(r.service_id), cell: (r) => name(r.service_id) },
            { header: "Order", className: "tabular-nums text-slate-500", sort: (r) => r.position, cell: (r) => r.position },
            { header: "Rule", className: "font-medium", sort: (r) => r.name, cell: (r) => r.name },
            { header: "When", className: "text-slate-500", cell: (r) => r.conditions.length === 0 ? "every alert" : r.conditions.map(describe).join(" and ") },
            { header: "Then", cell: effects },
            { header: "Status", sort: (r) => (r.expired ? "expired" : r.enabled ? "on" : "off"), cell: (r) => r.expired ? <Badge>Expired</Badge> : r.enabled ? <Badge tone="green">On</Badge> : <Badge>Off</Badge> },
            { header: "", className: "text-right whitespace-nowrap", cell: (r) => me.can.manage && (
              <>
                <Button variant="ghost" onClick={async () => { try { await api("PATCH", `/alert-rules/${r.id}`, { enabled: !r.enabled }); mutate(); } catch (x) { setErr(x); } }}>{r.enabled ? "Turn off" : "Turn on"}</Button>
                <Button variant="ghost" onClick={() => openForm(r)}>Edit</Button>
                <Button variant="ghost" aria-label={`Delete ${r.name}`} onClick={async () => { if (!confirm(`Delete the rule "${r.name}"?`)) return; try { await api("DELETE", `/alert-rules/${r.id}`); mutate(); } catch (x) { setErr(x); } }}><Trash2 className="h-4 w-4" /></Button>
              </>
            ) },
          ]} />
        )}
      </Card>
      {err !== null && editing === null && <div className="mt-3"><ErrorNote error={err} /></div>}
      <Modal open={editing !== null} onClose={() => setEditing(null)} title={editing === "new" ? "New alert rule" : "Edit alert rule"}>
        <form className="space-y-4" onSubmit={save}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Name">{(id) => <Input id={id} required maxLength={80} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} placeholder="Ignore staging" />}</Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="Applies to alerts received by">{(id) => (
              <Select id={id} value={f.service} disabled={editing !== "new"} onChange={(e) => setF({ ...f, service: e.target.value })}>
                {services.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
              </Select>
            )}</Field>
            <Field label="Order" hint="Lower runs first. Blank puts it last.">{(id) => <Input id={id} type="number" min={0} value={f.position} onChange={(e) => setF({ ...f, position: e.target.value })} />}</Field>
          </div>
          <fieldset className="space-y-2">
            <legend className="text-xs font-medium uppercase tracking-wide text-slate-500">When all of these are true</legend>
            {f.conditions.length === 0 && <p className="text-sm text-slate-500">No conditions: the rule applies to every alert.</p>}
            {f.conditions.map((c, i) => (
              <div key={i} className="flex gap-2">
                <Input aria-label="Field" list="rule-fields" className="w-44" value={c.field} onChange={(e) => setCond(i, { field: e.target.value })} placeholder="severity or $.labels.env" />
                <Select aria-label="Operator" className="w-44" value={c.op} onChange={(e) => setCond(i, { op: e.target.value as RuleCondition["op"] })}>
                  {ops.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
                </Select>
                {c.op !== "exists" && <Input aria-label="Value" required className="flex-1" value={c.value ?? ""} onChange={(e) => setCond(i, { value: e.target.value })} />}
                <Button type="button" variant="ghost" aria-label="Remove condition" onClick={() => setF({ ...f, conditions: f.conditions.filter((_, j) => j !== i) })}><Trash2 className="h-4 w-4" /></Button>
              </div>
            ))}
            <datalist id="rule-fields">{builtin.map((b) => <option key={b} value={b} />)}</datalist>
            <Button type="button" variant="ghost" onClick={() => setF({ ...f, conditions: [...f.conditions, { field: "source", op: "eq", value: "" }] })}><Plus className="h-4 w-4" />Add condition</Button>
            <p className="text-xs text-slate-500">Fields: {builtin.join(", ")}, or a path into the alert payload such as <code>$.labels.cluster</code>. Text comparisons ignore case; patterns are case sensitive.</p>
          </fieldset>
          <Field label="Then">{(id) => (
            <Select id={id} value={f.action} onChange={(e) => setF({ ...f, action: e.target.value as Form["action"] })}>
              <option value="suppress">Drop the alert (no incident, nobody is paged)</option>
              <option value="apply">Route, re-prioritise or group</option>
            </Select>
          )}</Field>
          {f.action === "apply" && (
            <div className="space-y-3 rounded border border-slate-200 p-3 dark:border-slate-800">
              <Field label="Send to another service (optional)" hint="The incident uses that service's escalation policy. Its own rules are not applied.">{(id) => (
                <Select id={id} value={f.route} onChange={(e) => setF({ ...f, route: e.target.value })}>
                  <option value="">Keep on this service</option>
                  {services.filter((s) => s.id !== f.service).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
                </Select>
              )}</Field>
              <div className="grid grid-cols-2 gap-3">
                <Field label="Set urgency">{(id) => <Select id={id} value={f.urgency} onChange={(e) => setF({ ...f, urgency: e.target.value })}><option value="">Leave as is</option><option value="high">High</option><option value="low">Low</option></Select>}</Field>
                <Field label="Set severity">{(id) => <Select id={id} value={f.severity} onChange={(e) => setF({ ...f, severity: e.target.value })}><option value="">Leave as is</option><option value="critical">Critical</option><option value="error">Error</option><option value="warning">Warning</option><option value="info">Info</option></Select>}</Field>
              </div>
              <Field label="Group alerts that share (optional)" hint="Comma-separated fields, e.g. $.labels.cluster. Matching alerts join one incident. A grouped incident closes only when a person resolves it.">{(id) => <Input id={id} value={f.group} onChange={(e) => setF({ ...f, group: e.target.value })} placeholder="$.labels.cluster, $.labels.alertname" />}</Field>
              {f.group.trim() && <Field label="Grouping window (seconds)" hint="Fixed UTC intervals by arrival time, up to 7 days. A new interval starts a separate incident. Leave blank to group until resolved.">{(id) => <Input id={id} type="number" min={1} max={604800} placeholder="Until resolved" value={f.window} onChange={(e) => setF({ ...f, window: e.target.value })} />}</Field>}
            </div>
          )}
          <Field label="Stops applying at (optional)" hint="Good for a temporary silence. Leave empty to keep the rule until you remove it.">{(id) => <Input id={id} type="datetime-local" value={f.expires} onChange={(e) => setF({ ...f, expires: e.target.value })} />}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setEditing(null)}>Cancel</Button><Button type="submit" loading={busy}>{editing === "new" ? "Create rule" : "Save"}</Button></div>
        </form>
      </Modal>
    </>
  );
}
