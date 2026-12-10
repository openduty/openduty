"use client";

import { Plus, ServerOff } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Spinner, useToast, DataTable } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Agent } from "@/lib/api";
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
            { header: "", className: "text-right", cell: (a) => me.can.manage && a.state !== "revoked" && <Button variant="ghost" size="sm" onClick={() => revoke(a)}>Revoke</Button> },
          ]} />
        )}
      </Card>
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
