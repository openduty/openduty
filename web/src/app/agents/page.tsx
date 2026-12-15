"use client";

import { Globe, Plus, ServerOff } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import type { CustomKind } from "@/lib/api";
import { Badge, Button, Card, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, useToast, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Agent, HostedDomains, HostedLocations, Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { timeAgo, when } from "@/lib/format";

export default function Agents() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<{ agents: Agent[] }>("/agents", fetcher, { refreshInterval: 10000 });
  const [open, setOpen] = useState(false);
  const [token, setToken] = useState("");
  const [labels, setLabels] = useState("region=eu");
  const [err, setErr] = useState<unknown>(null);
  const { data: hosted, mutate: reloadHosted } = useSWR<HostedLocations>("/hosted/locations", fetcher, { refreshInterval: 15000 });
  const { data: dom, mutate: reloadDomains } = useSWR<HostedDomains>(hosted && hosted.locations.length > 0 ? "/hosted/domains" : null, fetcher);
  const { data: custom, mutate: reloadCustom } = useSWR<{ enabled: boolean; kinds: CustomKind[] }>("/custom-kinds", fetcher, { refreshInterval: 15000 });
  async function setCustomEnabled(enabled: boolean) {
    try {
      await api("PUT", "/custom-kinds/settings", { enabled });
      reloadCustom();
      toast(enabled ? "Custom check types are on" : "Custom check types are off");
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  const [newDomain, setNewDomain] = useState("");
  async function addDomain(e: React.FormEvent) {
    e.preventDefault();
    try {
      await api("POST", "/hosted/domains", { domain: newDomain });
      setNewDomain("");
      reloadDomains();
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  async function verifyDomain(d: string) {
    try {
      const r = await api<{ verified: boolean; message?: string }>("POST", `/hosted/domains/${d}/verify`, {});
      toast(r.verified ? "Domain verified" : r.message ?? "Not verified yet", r.verified ? undefined : "err");
      reloadDomains();
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  async function removeDomain(d: string) {
    if (!confirm(`Remove ${d}?`)) return;
    try { await api("DELETE", `/hosted/domains/${d}`, undefined); reloadDomains(); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  async function toggle(slug: string, enabled: boolean) {
    if (!enabled && !confirm("Turn this location off? Checks that run only from it stop until you turn it back on.")) return;
    try {
      const r = await api<{ checks_using?: number }>("PUT", `/hosted/locations/${slug}`, { enabled });
      toast(enabled ? "Location turned on" : r.checks_using ? `Location turned off. ${r.checks_using} check(s) were using it` : "Location turned off");
      reloadHosted();
      mutate();
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }

  async function enrol(e: React.FormEvent) {
    e.preventDefault();
    setErr(null);
    const l: Record<string, string> = {};
    for (const part of labels.split(",").map((s) => s.trim()).filter(Boolean)) {
      const [k, ...v] = part.split("=");
      if (!k || v.length === 0) return setErr(new Error(`"${part}" is not key=value`));
      l[k.trim()] = v.join("=").trim();
    }
    try {
      const r = await api<{ enrolment_token: string }>("POST", "/agents/enrolments", { labels: l });
      setToken(r.enrolment_token);
    } catch (x) { setErr(x); }
  }
  const [machine, setMachine] = useState<Agent | null>(null);
  const [machineSvc, setMachineSvc] = useState("");
  const [machineErr, setMachineErr] = useState<unknown>(null);
  const [machineBusy, setMachineBusy] = useState(false);
  const { data: svc } = useSWR<{ services: Service[] }>(machine ? "/services" : null, fetcher);
  async function monitor(e: React.FormEvent) {
    e.preventDefault();
    if (!machine) return;
    setMachineBusy(true);
    setMachineErr(null);
    try {
      const r = await api<{ created: { target: string }[]; skipped: { target: string; reason: string }[] }>("POST", `/agents/${machine.id}/monitor`, { service_id: machineSvc || svc?.services[0]?.id });
      const left = r.skipped.filter((x) => x.reason !== "already monitored");
      toast(r.created.length === 0 ? "Already monitored: nothing new to create" : `Created ${r.created.length} check${r.created.length === 1 ? "" : "s"}${left.length ? `; ${left.map((x) => x.target).join(", ")} left out: ${left[0].reason}` : ""}`);
      setMachine(null);
      mutate();
    } catch (x) {
      setMachineErr(x);
    } finally {
      setMachineBusy(false);
    }
  }
  async function revoke(a: Agent) {
    if (!confirm(`Revoke ${a.name}? It will stop receiving checks immediately.`)) return;
    try { await api("POST", `/agents/${a.id}/revoke`, {}); toast("Agent revoked"); mutate(); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }

  return (
    <>
      <PageHeader title="Agents" description="Vantage points that run your checks and report outbound. A silent agent is flagged rather than treated as a failing check."
        actions={me.can.manage && <Button onClick={() => { setToken(""); setOpen(true); }}><Plus className="h-4 w-4" />Enrol agent</Button>} />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.agents.length === 0 ? (
          <EmptyState icon={<ServerOff className="h-8 w-8" />} title="No agents">Enrol one to run HTTP, TCP, TLS and DNS checks from another network.</EmptyState>
        ) : (
          <DataTable rows={data.agents} rowKey={(a) => a.id} columns={[
            { header: "Agent", sort: (a) => a.name, cell: (a) => <><p className="font-medium">{a.name}</p><p className="text-xs text-slate-500">v{a.version} · protocol {a.protocol_minor}</p></> },
            { header: "Status", sort: (a) => (a.state === "revoked" ? "revoked" : a.stale ? "not reporting" : "healthy"), cell: (a) => (
              <div className="flex flex-wrap gap-1">
                {a.state === "revoked" ? <Badge tone="slate">Revoked</Badge> : a.stale ? <Badge tone="amber">Not reporting</Badge> : <Badge tone="green">Healthy</Badge>}
                {a.clock_skew_flag && <Badge tone="amber">Clock off {Math.round(a.clock_skew_ms / 1000)}s</Badge>}
                {a.protocol_lag > 0 && <Badge tone="blue">{a.protocol_lag} behind</Badge>}
              </div>
            ) },
            { header: "Last seen", className: "text-slate-500", sort: (a) => when(a.last_seen_at), cell: (a) => timeAgo(a.last_seen_at) },
            { header: "Checks", sort: (a) => a.assignments, cell: (a) => a.assignments },
            { header: "Labels", cell: (a) => <div className="flex flex-wrap gap-1">{Object.entries(a.labels ?? {}).map(([k, v]) => <Badge key={k}>{k}={v}</Badge>)}</div> },
            { header: "", className: "text-right whitespace-nowrap", cell: (a) => me.can.manage && a.state !== "revoked" && (
              <>
                <Button variant="ghost" size="sm" onClick={() => { setMachineErr(null); setMachineSvc(""); setMachine(a); }}>Monitor this machine</Button>
                <Button variant="ghost" size="sm" onClick={() => revoke(a)}>Revoke</Button>
              </>
            ) },
          ]} />
        )}
      </Card>
      {custom && (custom.kinds.length > 0 || !custom.enabled) && (
        <Card className="mt-6">
          <div className="flex flex-wrap items-start justify-between gap-3 border-b border-slate-200 p-4 dark:border-slate-800">
            <div className="min-w-0">
              <h2 className="font-semibold">Custom check types</h2>
              <p className="break-words text-sm text-slate-500">Agents you run can offer their own check types. OpenDuty only stores the options and passes checks to agents that offer the type; it runs nothing itself.</p>
            </div>
            {me.can.manage && (
              <Button variant="secondary" size="sm" onClick={() => setCustomEnabled(!custom.enabled)}>{custom.enabled ? "Turn off" : "Turn on"}</Button>
            )}
          </div>
          {custom.enabled ? (
            <DataTable rows={custom.kinds} rowKey={(k) => k.name} columns={[
              { header: "Type", sort: (k) => k.title, cell: (k) => <><p className="font-medium">{k.title}</p><p className="font-mono text-xs text-slate-500">custom:{k.name}</p></> },
              { header: "Options", cell: (k) => <span className="font-mono text-xs">{Object.keys(k.config.properties ?? {}).join(", ") || "none"}</span> },
              { header: "Agents", sort: (k) => k.agents, cell: (k) => k.agents },
            ]} />
          ) : <p className="p-4 text-sm text-slate-500">Off: no custom check is handed to any agent and no new ones can be created. Existing checks are kept and run again when you turn this back on.</p>}
        </Card>
      )}
      {hosted && hosted.locations.length > 0 && (
        <Card className="mt-6">
          <div className="border-b border-slate-200 p-4 dark:border-slate-800">
            <h2 className="flex items-center gap-2 font-semibold"><Globe className="h-4 w-4" />Hosted locations</h2>
            <p className="mt-1 text-sm text-slate-500">Shared agents run by the operator of this service. They check public sites and servers from outside your network, once a minute at most. They only ever see your own checks, and only connect to public addresses. Up to {hosted.max_enabled} locations.</p>
          </div>
          <ul className="divide-y divide-slate-200 dark:divide-slate-800">
            {hosted.locations.map((l) => (
              <li key={l.slug} className="flex items-center justify-between gap-3 p-4">
                <div>
                  <p className="font-medium">{l.name} <span className="font-mono text-xs text-slate-500">{l.slug}</span></p>
                  <p className="mt-1 flex gap-1">
                    {!l.enabled ? <Badge tone="slate">Off</Badge> : l.connected ? <Badge tone="green">Connected</Badge> : <Badge tone="amber">Waiting for the location to connect</Badge>}
                  </p>
                </div>
                {me.can.manage && (l.enabled
                  ? <Button variant="ghost" size="sm" onClick={() => toggle(l.slug, false)}>Turn off</Button>
                  : <Button size="sm" onClick={() => toggle(l.slug, true)}>Turn on</Button>)}
              </li>
            ))}
          </ul>
        </Card>
      )}
      {hosted && hosted.locations.length > 0 && dom && dom.required && (
        <Card className="mt-6">
          <div className="border-b border-slate-200 p-4 dark:border-slate-800">
            <h2 className="font-semibold">Domains</h2>
            <p className="mt-1 text-sm text-slate-500">Hosted locations only check domains you control. Add a domain, publish the TXT record shown, then verify. A verified domain covers its subdomains. Your own agents are not limited this way.</p>
          </div>
          {dom.domains.length > 0 && (
            <ul className="divide-y divide-slate-200 dark:divide-slate-800">
              {dom.domains.map((d) => (
                <li key={d.domain} className="space-y-2 p-4">
                  <div className="flex items-center justify-between gap-3">
                    <p className="flex items-center gap-2 font-medium">{d.domain} {d.verified ? <Badge tone="green">Verified</Badge> : <Badge tone="amber">Not verified</Badge>}</p>
                    {me.can.manage && (
                      <div className="flex gap-1">
                        {!d.verified && <Button size="sm" onClick={() => verifyDomain(d.domain)}>Verify</Button>}
                        <Button variant="ghost" size="sm" onClick={() => removeDomain(d.domain)}>Remove</Button>
                      </div>
                    )}
                  </div>
                  {!d.verified && (
                    <div className="space-y-1 text-xs text-slate-500">
                      <p>Create a <b>TXT</b> record named:</p>
                      <CopyField value={d.record_name} />
                      <p>with the value:</p>
                      <CopyField value={d.record_value} />
                    </div>
                  )}
                </li>
              ))}
            </ul>
          )}
          {me.can.manage && dom.domains.length < dom.max && (
            <form onSubmit={addDomain} className="flex gap-2 border-t border-slate-200 p-4 dark:border-slate-800">
              <Input aria-label="Domain" placeholder="example.com" value={newDomain} onChange={(e) => setNewDomain(e.target.value)} required />
              <Button type="submit">Add domain</Button>
            </form>
          )}
        </Card>
      )}
      <Modal open={machine !== null} onClose={() => setMachine(null)} title="Monitor this machine">
        <form className="space-y-4" onSubmit={monitor}>
          <p className="text-sm text-slate-600 dark:text-slate-300">Creates CPU, memory, disk (<span className="font-mono">/</span>) and load checks for <b>{machine?.name}</b>, each alerting above 90% (load above 1.5 per CPU). Running it again adds nothing that already exists. Change a limit on the check afterwards.</p>
          {machineErr ? <ErrorNote error={machineErr} /> : null}
          <Field label="Service the alerts belong to">{(id) => <Select id={id} value={machineSvc || svc?.services[0]?.id || ""} onChange={(e) => setMachineSvc(e.target.value)}>{(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setMachine(null)}>Cancel</Button><Button type="submit" loading={machineBusy}>Create checks</Button></div>
        </form>
      </Modal>
      <Modal open={open} onClose={() => { setOpen(false); mutate(); }} title="Enrol an agent">
        {token ? (
          <div className="space-y-3 text-sm">
            <p>Single-use, expires soon. Start the agent with it:</p>
            <CopyField value={`OPENDUTY_ENROL_TOKEN=${token} openduty-agent --server <core-host>:9090`} />
            <div className="flex justify-end"><Button onClick={() => { setOpen(false); mutate(); }}>Done</Button></div>
          </div>
        ) : (
          <form onSubmit={enrol} className="space-y-4">
            {err !== null && <ErrorNote error={err} />}
            <Field label="Labels" hint="Comma-separated key=value. Checks pick agents by these labels.">{(id) => <Input id={id} value={labels} onChange={(e) => setLabels(e.target.value)} />}</Field>
            <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit">Create token</Button></div>
          </form>
        )}
      </Modal>
    </>
  );
}
