"use client";

import { ExternalLink, Plus } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, useToast, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { PolicyTarget, AutomationAgent, Policy, Schedule, Service, Member } from "@/lib/api";
import { useAuth } from "@/lib/auth";

export default function Services() {
  const { me } = useAuth();
  const [showArchived, setShowArchived] = useState(false);
  const { data, error, mutate } = useSWR<{ services: Service[]; slack_rooms_available?: boolean }>(showArchived ? "/services?archived=include" : "/services", fetcher);
  const { data: pol, mutate: mutatePol } = useSWR<{ escalation_policies: Policy[] }>("/escalation-policies", fetcher);
  const [svcOpen, setSvcOpen] = useState(false);
  const [editSvc, setEditSvc] = useState<Service | null>(null);
  const [policy, setPolicy] = useState<Policy | "new" | null>(null);
  const [tokens, setTokens] = useState<{ id: string; name: string; ingest_token?: string } | null>(null);
  const toast = useToast();
  const policies = pol?.escalation_policies ?? [];
  const { data: channels } = useSWR<{ channels: { id: string; name: string }[] }>("/escalation-channels", fetcher);
  const multi = policies.some(p => p.steps.some(s => s.additional_targets?.length));
  const { data: members } = useSWR<{ members: Member[] }>(multi ? "/members" : null, fetcher);
  const { data: schedules } = useSWR<{ schedules: Schedule[] }>(multi ? "/schedules" : null, fetcher);
  const destination = (t: { target_kind: string; target_id: string }) => {
    if (t.target_kind === "channel") return channels?.channels.find(c => c.id === t.target_id)?.name ?? "Slack channel";
    if (t.target_kind === "schedule") return schedules?.schedules.find(s => s.id === t.target_id)?.name ?? "schedule";
    const m = members?.members.find(m => m.id === t.target_id);
    return m?.name || m?.email || "person";
  };
  const polName = new Map(policies.map((p) => [p.id, p.name]));

  async function archive(s: Service, on: boolean) {
    if (on && !confirm(`Archive ${s.name}? It is hidden from lists, takes no new alerts, and its checks and heartbeats are paused. History is kept, and you can unarchive it later.`)) return;
    try {
      await api("PATCH", `/services/${s.id}`, { archived: on });
      toast(on ? "Service archived" : "Service unarchived");
      mutate();
    } catch (e) {
      toast(e instanceof Error ? e.message : "Failed", "err");
    }
  }

  return (
    <>
      <PageHeader
        title="Services"
        description="Each service has an escalation policy and its own ingest tokens."
        actions={<div className="flex items-center gap-3"><label className="flex items-center gap-2 text-sm text-slate-600 dark:text-slate-300"><input type="checkbox" checked={showArchived} onChange={(e) => setShowArchived(e.target.checked)} />Show archived</label>{me.can.manage && <Button onClick={() => setSvcOpen(true)}><Plus className="h-4 w-4" />New service</Button>}</div>}
      />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.services.length === 0 ? (
          <EmptyState title="No services yet">Create an escalation policy, then a service to start receiving alerts.</EmptyState>
        ) : (
          <DataTable rows={data.services} rowKey={(s) => s.id} columns={[
            { header: "Service", sort: (s) => s.name, cell: (s) => <><p className={s.archived ? "font-medium text-slate-500" : "font-medium"}>{s.name} {s.archived && <Badge>Archived</Badge>}</p><p className="font-mono text-xs text-slate-500">{s.slug}</p></> },
            { header: "Escalation policy", sort: (s) => polName.get(s.escalation_policy_id), cell: (s) => polName.get(s.escalation_policy_id) ?? "—" },
            { header: "Runbook", sort: (s) => s.runbook_url, cell: (s) => s.runbook_url
              ? <a href={s.runbook_url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-400">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>
              : <span className="text-slate-400">—</span> },
            { header: "Auto-resolve", sort: (s) => s.auto_resolve, cell: (s) => (s.auto_resolve ? <Badge tone="green">On</Badge> : <Badge>Off</Badge>) },
            { header: "", className: "text-right whitespace-nowrap", cell: (s) => me.can.manage && (
              <>
                {s.archived ? <Button variant="secondary" size="sm" onClick={() => archive(s, false)}>Unarchive</Button> : (
                  <>
                    <Button variant="ghost" size="sm" onClick={() => setEditSvc(s)}>Edit</Button>
                    <Button variant="ghost" size="sm" onClick={() => archive(s, true)}>Archive</Button>
                    <Button variant="secondary" size="sm" onClick={() => setTokens(s)}>Tokens</Button>
                  </>
                )}
              </>
            ) },
          ]} />
        )}
      </Card>

      <div id="policies" className="mt-8">
        <Card>
          <CardHeader title="Escalation policies" action={me.can.manage && <Button variant="secondary" size="sm" onClick={() => setPolicy("new")}><Plus className="h-4 w-4" />New policy</Button>} />
          {policies.length === 0 ? <EmptyState title="No policies">A policy decides who is notified, in what order, and how long to wait.</EmptyState> : (
            <ul className="divide-y divide-slate-100 dark:divide-slate-800">
              {policies.map((p) => (
                <li key={p.id} className="px-4 py-3">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <p className="font-medium">{p.name} <span className="font-normal text-slate-500">· repeats {p.repeat_count}×</span></p>
                    {me.can.manage && <div className="flex gap-2">
                      <Button variant="ghost" size="sm" onClick={() => setPolicy(p)}>Edit</Button>
                      <Button variant="danger" size="sm" onClick={async () => {
                        if (!confirm(`Delete escalation policy ${p.name} and all its steps?`)) return;
                        try { await api("DELETE", `/escalation-policies/${p.id}`); toast("Policy deleted"); mutatePol(); }
                        catch (x) { toast(x instanceof Error ? x.message : "Could not delete policy", "err"); }
                      }}>Delete</Button>
                    </div>}
                  </div>
                  <ol className="mt-1 space-y-0.5 text-sm text-slate-600 dark:text-slate-300">
                    {p.steps.map((st) => (
                      <li key={st.step_index}>Step {st.step_index + 1}: {st.delay_seconds === 0 ? "immediately" : `after ${st.delay_seconds / 60} min`} → {st.additional_targets?.length ? [st, ...st.additional_targets].map(destination).join(st.routing === "round_robin" ? " → " : " + ") : st.target_kind === "channel" ? destination(st) : st.target_kind}{st.routing === "round_robin" && " (round robin)"}</li>
                    ))}
                  </ol>
                </li>
              ))}
            </ul>
          )}
        </Card>
      </div>

      <NewService open={svcOpen} onClose={() => setSvcOpen(false)} policies={policies} onDone={(service) => { setTokens(service); setSvcOpen(false); mutate(); }} />
      <EditService roomsAvailable={!!data?.slack_rooms_available} svc={editSvc} policies={policies} services={(data?.services ?? []).filter((x) => !x.archived)} onClose={() => setEditSvc(null)} onDone={() => { setEditSvc(null); mutate(); }} />
      {policy && <PolicyForm policy={policy === "new" ? undefined : policy} onClose={() => setPolicy(null)} onDone={() => { setPolicy(null); mutatePol(); }} />}
      {tokens && <ServiceTokens service={tokens} onClose={() => setTokens(null)} />}
    </>
  );
}

type ServiceToken = { id: string; label: string; created_at: string; last_used_at: string | null };

function ServiceTokens({ service, onClose }: { service: { id: string; name: string; ingest_token?: string }; onClose: () => void }) {
  const path = `/services/${service.id}/tokens`;
  const { data, error, mutate } = useSWR<{ tokens: ServiceToken[] }>(path, fetcher);
  const [secret, setSecret] = useState(service.ingest_token);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);

  async function revoke(token: ServiceToken) {
    if (!confirm(`Revoke ${token.label || token.id}? Integrations using it will stop sending alerts.`)) return;
    setBusy(true); setErr(null);
    try {
      await api("DELETE", `${path}/${token.id}`);
      await mutate();
    } catch (x) { setErr(x); } finally { setBusy(false); }
  }

  return (
    <Modal open onClose={onClose} title={`Tokens for ${service.name}`}>
      {secret ? (
        <>
          <p className="mb-3 text-sm">Copy this ingest token now. It is shown once and only its hash is stored.</p>
          <CopyField value={secret} />
          <div className="mt-4 flex justify-end"><Button onClick={onClose}>Done</Button></div>
        </>
      ) : (
        <>
          {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : (
            <>
              <h3 className="font-medium">Active tokens ({data.tokens.length})</h3>
              <ul className="divide-y divide-slate-200 dark:divide-slate-700">
                {data.tokens.map(t => (
                  <li key={t.id} className="flex items-center justify-between gap-2 py-3 text-sm">
                    <div className="min-w-0 break-words">
                      <p>{t.label || "Unlabeled"} · {t.id.slice(0, 8)}</p>
                      <p>Created {new Date(t.created_at).toLocaleString()}</p>
                      <p>Last used {t.last_used_at ? new Date(t.last_used_at).toLocaleString() : "—"}</p>
                    </div>
                    <Button variant="secondary" size="sm" disabled={busy} onClick={() => revoke(t)}>Revoke</Button>
                  </li>
                ))}
              </ul>
            </>
          )}
          <form className="mt-4 space-y-3" onSubmit={async e => {
            e.preventDefault();
            const fields = new FormData(e.currentTarget);
            const revoke_existing = fields.has("revoke_existing");
            if (revoke_existing && !confirm("Revoke all existing tokens immediately? Integrations will need the new token.")) return;
            setBusy(true); setErr(null);
            try {
              const result = await api<{ ingest_token: string }>("POST", path, { label: fields.get("label"), revoke_existing });
              setSecret(result.ingest_token);
              mutate();
            } catch (x) { setErr(x); } finally { setBusy(false); }
          }}>
            {err !== null && <ErrorNote error={err} />}
            <Field label="Label (optional)">{id => <Input id={id} name="label" maxLength={120} placeholder="Alertmanager prod" />}</Field>
            <label className="flex gap-2 text-sm"><input type="checkbox" name="revoke_existing" />Revoke existing tokens</label>
            <Button type="submit" loading={busy}>Create token</Button>
          </form>
        </>
      )}
    </Modal>
  );
}

function NewService({ open, onClose, policies, onDone }: { open: boolean; onClose: () => void; policies: Policy[]; onDone: (service: { id: string; name: string; ingest_token: string }) => void }) {
  const [f, setF] = useState({ name: "", slug: "", policy: "", runbook: "" });
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  return (
    <Modal open={open} onClose={onClose} title="New service">
      <form className="space-y-4" onSubmit={async (e) => {
        e.preventDefault(); setBusy(true); setErr(null);
        try { const result = await api<{ id: string; ingest_token: string }>("POST", "/services", { name: f.name, slug: f.slug, escalation_policy_id: f.policy || policies[0]?.id, runbook_url: f.runbook }); setF({ name: "", slug: "", policy: "", runbook: "" }); onDone({ ...result, name: f.name }); }
        catch (x) { setErr(x); } finally { setBusy(false); }
      }}>
        {err !== null && <ErrorNote error={err} />}
        <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value, slug: f.slug || e.target.value.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "") })} />}</Field>
        <Field label="Slug" hint="Lowercase letters, numbers and dashes.">{(id) => <Input id={id} required pattern="[a-z0-9\-]+" value={f.slug} onChange={(e) => setF({ ...f, slug: e.target.value })} />}</Field>
        <Field label="Escalation policy" hint={policies.length === 0 ? "Create a policy first." : undefined}>
          {(id) => <Select id={id} required value={f.policy || policies[0]?.id || ""} onChange={(e) => setF({ ...f, policy: e.target.value })}>{policies.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}</Select>}
        </Field>
        <Field label="Runbook link (optional)" hint="Shown on this service's incidents so responders can open it in one click.">{(id) => <Input id={id} type="url" placeholder="https://wiki.example.com/runbooks/checkout" value={f.runbook} onChange={(e) => setF({ ...f, runbook: e.target.value })} />}</Field>
        <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" loading={busy} disabled={policies.length === 0}>Create</Button></div>
      </form>
    </Modal>
  );
}

function EditService({ svc, policies, services, roomsAvailable, onClose, onDone }: { roomsAvailable: boolean; svc: Service | null; policies: Policy[]; services: Service[]; onClose: () => void; onDone: () => void }) {
  // Keyed on the service so the fields reset when a different one is opened.
  return <Modal open={!!svc} onClose={onClose} title={svc ? `Edit ${svc.name}` : "Edit service"}>{svc && <EditServiceForm key={svc.id} roomsAvailable={roomsAvailable} svc={svc} policies={policies} services={services} onClose={onClose} onDone={onDone} />}</Modal>;
}

function EditServiceForm({ svc, policies, services, roomsAvailable, onClose, onDone }: { roomsAvailable: boolean; svc: Service; policies: Policy[]; services: Service[]; onClose: () => void; onDone: () => void }) {
  const [f, setF] = useState({ name: svc.name, runbook: svc.runbook_url, auto: svc.auto_resolve, policy: svc.escalation_policy_id, hold: String(Math.round(svc.hold_max_seconds / 60)), room: svc.incident_room, roomUrgency: svc.incident_room_urgency });
  const [deps, setDeps] = useState<string[]>(svc.depends_on ?? []);
  const depsChanged = deps.length !== (svc.depends_on ?? []).length || deps.some((d) => !(svc.depends_on ?? []).includes(d));
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  return (
    <form className="space-y-4" onSubmit={async (e) => {
      e.preventDefault(); setBusy(true); setErr(null);
      try { await api("PATCH", `/services/${svc.id}`, { name: f.name, runbook_url: f.runbook, auto_resolve: f.auto, ...(f.policy !== svc.escalation_policy_id ? { escalation_policy_id: f.policy } : {}), ...(depsChanged ? { depends_on: deps } : {}), ...(Number(f.hold) * 60 !== svc.hold_max_seconds ? { hold_max_seconds: Number(f.hold) * 60 } : {}), ...(f.room !== svc.incident_room ? { incident_room: f.room } : {}), ...(f.roomUrgency !== svc.incident_room_urgency ? { incident_room_urgency: f.roomUrgency } : {}) }); onDone(); }
      catch (x) { setErr(x); } finally { setBusy(false); }
    }}>
      {err !== null && <ErrorNote error={err} />}
      <Field label="Name">{(id) => <Input id={id} required value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />}</Field>
      <Field label="Escalation policy" hint="Who is paged. New incidents use the policy chosen here; incidents already open keep the one they were paged with.">
        {(id) => <Select id={id} value={f.policy} onChange={(e) => setF({ ...f, policy: e.target.value })}>{policies.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}</Select>}
      </Field>
      <Field label="Runbook link" hint="Shown on this service's incidents. Leave empty for none.">{(id) => <Input id={id} type="url" placeholder="https://wiki.example.com/runbooks/checkout" value={f.runbook} onChange={(e) => setF({ ...f, runbook: e.target.value })} />}</Field>
      <fieldset className="space-y-2 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
        <legend className="px-1 text-xs font-medium text-slate-500">Depends on</legend>
        <p className="text-xs text-slate-500">While one of these has an incident, new failures of this service are recorded but not paged: the people fixing the cause are already being paged. If this service is still failing when the other recovers, or after the hold time, it is paged.</p>
        {services.filter((o) => o.id !== svc.id).length === 0 ? <p className="text-sm text-slate-500">There are no other services.</p> : (
          <div className="max-h-40 space-y-1 overflow-y-auto">
            {services.filter((o) => o.id !== svc.id).map((o) => (
              <label key={o.id} className="flex items-center gap-2 text-sm"><input type="checkbox" checked={deps.includes(o.id)} onChange={(e) => setDeps(e.target.checked ? [...deps, o.id] : deps.filter((d) => d !== o.id))} />{o.name}</label>
            ))}
          </div>
        )}
        <Field label="Longest hold (minutes)" hint="1 to 1440. After this a failure is paged even if the other service is still down.">{(id) => <Input id={id} type="number" min={1} max={1440} value={f.hold} onChange={(e) => setF({ ...f, hold: e.target.value })} />}</Field>
      </fieldset>
      <fieldset className="space-y-2 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
        <legend className="px-1 text-xs font-medium text-slate-500">Slack incident channel</legend>
        {!roomsAvailable && !svc.incident_room ? (
          <p className="text-xs text-slate-500">Not set up on this server. Set <code>OPENDUTY_SLACK_BOT_TOKEN</code> (single-organization installs) to make a channel for each qualifying incident.</p>
        ) : (
          <>
            <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.room} onChange={(e) => setF({ ...f, room: e.target.checked })} />Create a Slack channel for each incident</label>
            <Field label="Which incidents" hint="The channel gets the incident title, urgency, this service's name, and links back to OpenDuty and the runbook. Never alert details, evidence or notes.">
              {(id) => <Select id={id} value={f.roomUrgency} disabled={!f.room} onChange={(e) => setF({ ...f, roomUrgency: e.target.value as "high" | "any" })}><option value="high">High urgency only</option><option value="any">Any urgency</option></Select>}
            </Field>
          </>
        )}
      </fieldset>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.auto} onChange={(e) => setF({ ...f, auto: e.target.checked })} />Resolve incidents automatically when the source says the problem is gone</label>
      <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" loading={busy}>Save</Button></div>
    </form>
  );
}

function PolicyForm({ policy, onClose, onDone }: { policy?: Policy; onClose: () => void; onDone: () => void }) {
  const { data: sch, error: schError } = useSWR<{ schedules: Schedule[] }>("/schedules", fetcher);
  const { data: mem, error: memError } = useSWR<{ members: Member[] }>("/members", fetcher);
  const { data: ch, error: chError } = useSWR<{ channels: { id: string; name: string }[] }>("/escalation-channels", fetcher);
  const { data: ag, error: agError } = useSWR<{ agents: AutomationAgent[] }>("/automation-agents", fetcher);
  const [name, setName] = useState(policy?.name ?? "");
  const [repeat, setRepeat] = useState(String(policy?.repeat_count ?? 1));
  const [steps, setSteps] = useState<{ delay: string; kind: string; target: string; rotate?: boolean; extra: PolicyTarget[] }[]>(() => policy?.steps.map(s => ({
    delay: String(s.delay_seconds / 60), kind: s.target_kind, target: s.target_id,
    rotate: s.routing === "round_robin", extra: s.additional_targets ?? [],
  })) ?? [{ delay: "0", kind: "", target: "", extra: [] }]);
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  // A step with no explicit kind notifies a schedule, or a person when the organization has no schedules yet (a new
  // one has none), so the first step names someone (the owner) instead of an empty list that sends no target at all.
  const defaultKind = sch && sch.schedules.length === 0 ? "user" : "schedule";
  const kindOf = (x: { kind: string }) => x.kind || defaultKind;
  const targets = (k: string) => (k === "channel" ? ch?.channels ?? [] : k === "schedule" ? (sch?.schedules ?? []).map((s) => ({ id: s.id, name: s.name })) : k === "agent" ? (ag?.agents ?? []).filter((a) => !a.revoked_at).map((a) => ({ id: a.id, name: a.name })) : (mem?.members ?? []).map((m) => ({ id: m.id, name: m.name || m.email })));
  const last = steps[steps.length - 1];
  const missingHuman = kindOf(last) === "agent" || (kindOf(last) === "channel" && !last.extra.some(t => t.target_kind !== "channel"));
  const canRotate = (s: typeof last) => kindOf(s) !== "channel" && !s.extra.some(t => t.target_kind === "channel");
  const loadError = schError || memError || agError || chError;
  const loaded = sch !== undefined && mem !== undefined && ag !== undefined && ch !== undefined;
  const emptyStep = loaded ? steps.findIndex((s) => !(s.target || targets(kindOf(s))[0]?.id)) : -1;
  return (
    <Modal open onClose={onClose} title={policy ? "Edit escalation policy" : "New escalation policy"}>
      <form className="space-y-4" onSubmit={async (e) => {
        e.preventDefault(); setBusy(true); setErr(null);
        try {
          await api(policy ? "PUT" : "POST", policy ? `/escalation-policies/${policy.id}` : "/escalation-policies", {
            name, repeat_count: Number(repeat),
            steps: steps.map((s) => ({ additional_targets: s.extra, routing: s.extra.length && canRotate(s) && s.rotate ? "round_robin" : "all", delay_seconds: Math.round(Number(s.delay) * 60), target_kind: kindOf(s), target_id: s.target || targets(kindOf(s))[0]?.id })),
          });
          onDone();
        } catch (x) { setErr(x); } finally { setBusy(false); }
      }}>
        {(err || loadError) && <ErrorNote error={err || loadError} />}
        <Field label="Name">{(id) => <Input id={id} required value={name} onChange={(e) => setName(e.target.value)} />}</Field>
        <Field label="Repeat the whole policy" hint="Times to start over if nobody acknowledges.">{(id) => <Input id={id} type="number" min={0} max={50} value={repeat} onChange={(e) => setRepeat(e.target.value)} />}</Field>
        {steps.map((s, i) => (
          <fieldset key={i} className="space-y-2 rounded-lg border border-slate-200 p-3 dark:border-slate-700">
            <legend className="px-1 text-xs font-medium text-slate-500">Step {i + 1}</legend>
            <div className="grid grid-cols-3 gap-2">
              <Field label="Wait (min)">{(id) => <Input id={id} type="number" min={0} step="any" value={s.delay} onChange={(e) => setSteps(steps.map((x, j) => (j === i ? { ...x, delay: e.target.value } : x)))} />}</Field>
              <Field label="Notify">{(id) => <Select id={id} value={kindOf(s)} onChange={(e) => setSteps(steps.map((x, j) => (j === i ? { ...x, kind: e.target.value, target: "", extra: e.target.value === "agent" ? [] : x.extra.filter(t => t.target_kind !== e.target.value || t.target_id !== targets(e.target.value)[0]?.id) } : x)))}><option value="schedule">Schedule</option><option value="user">Person</option>{!!ch?.channels.length && <option value="channel">Slack channel</option>}{(ag?.agents ?? []).some((a) => !a.revoked_at) && <option value="agent">Automation agent (tries first, pages no one)</option>}</Select>}</Field>
              <Field label="Who">{(id) => <Select id={id} value={s.target || targets(kindOf(s))[0]?.id || ""} onChange={(e) => setSteps(steps.map((x, j) => (j === i ? { ...x, target: e.target.value, extra: x.extra.filter(t => t.target_kind !== kindOf(x) || t.target_id !== e.target.value) } : x)))}>{targets(kindOf(s)).map((t) => <option key={t.id} value={t.id}>{t.name}</option>)}</Select>}</Field>
            </div>
            {kindOf(s) !== "agent" && (
              <details className="text-sm">
                <summary className="cursor-pointer">Also page at this step ({s.extra.length})</summary>
                <div className="mt-2 max-h-48 space-y-1 overflow-y-auto">
                  {(["user", "schedule", "channel"] as const).flatMap(kind => targets(kind).map(t => {
                    if (kind === kindOf(s) && t.id === (s.target || targets(kind)[0]?.id)) return null;
                    const selected = s.extra.find(x => x.target_kind === kind && x.target_id === t.id);
                    return (
                      <label key={kind + t.id} className="flex items-center gap-2">
                        <input type="checkbox" checked={!!selected} disabled={!selected && s.extra.length >= 31}
                          onChange={() => setSteps(steps.map((x, j) => i !== j ? x : {
                            ...x, extra: selected ? x.extra.filter(item => item !== selected) : [...x.extra, { target_kind: kind, target_id: t.id }]
                          }))} />
                        {t.name} · {kind === "user" ? "Person" : kind === "channel" ? "Slack channel" : "Schedule"}
                      </label>
                    );
                  }))}
                </div>
                {s.extra.length > 0 && canRotate(s) && <label className="mt-2 flex items-center gap-2">
                  <input type="checkbox" checked={!!s.rotate} onChange={e => setSteps(steps.map((x, j) => i === j ? { ...x, rotate: e.target.checked } : x))} />
                  Round robin · page one responder per turn
                </label>}
              </details>
            )}
            {!canRotate(s) && <p className="text-xs">Slack channels receive one post per round. Everyone in this step is notified together.</p>}
            {steps.length > 1 && <Button type="button" variant="ghost" size="sm" onClick={() => setSteps(steps.filter((_, j) => j !== i))}>Remove step</Button>}
          </fieldset>
        ))}
        {steps.some((x) => kindOf(x) === "agent") && <p className="text-xs text-slate-500">An automation agent step hands the incident to your investigator and pages no one. The next step still runs after its wait, so a person is reached even if the agent does nothing. The last step must be a person or a schedule.</p>}
        {missingHuman && <p role="alert" className="text-xs text-red-600">The last step must be a person or a schedule.</p>}
        {emptyStep >= 0 && <p role="alert" className="text-xs text-red-600">Step {emptyStep + 1} has no one to notify yet. {kindOf(steps[emptyStep]) === "schedule" ? "There are no schedules: create one under Schedules, or choose Person." : "Choose who to notify."}</p>}
        <Button type="button" variant="ghost" size="sm" onClick={() => setSteps([...steps, { delay: "15", kind: "user", target: "", extra: [] }])}><Plus className="h-4 w-4" />Add step</Button>
        <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={onClose}>Cancel</Button><Button type="submit" loading={busy} disabled={!loaded || missingHuman || emptyStep >= 0}>{policy ? "Save" : "Create"}</Button></div>
      </form>
    </Modal>
  );
}
