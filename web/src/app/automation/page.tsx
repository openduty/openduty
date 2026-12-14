"use client";

import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, CopyField, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Table, Td, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { AutomationAgent } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime, timeAgo } from "@/lib/format";

const scopeHelp: Record<string, string> = {
  read: "Read incidents, services, schedules, on-call, changes, checks and objectives",
  ack: "Acknowledge an incident",
  snooze: "Snooze an incident (a reason is required)",
  note: "Add a note to an incident's timeline",
  resolve: "Resolve an incident (a reason is required)",
};

function NewAgent({ onDone }: { onDone: (token: { name: string; token: string }) => void }) {
  const [name, setName] = useState("");
  const [role, setRole] = useState<"viewer" | "responder">("viewer");
  const [scopes, setScopes] = useState<string[]>(["read"]);
  const [days, setDays] = useState("90");
  const [rate, setRate] = useState("60");
  const [err, setErr] = useState<unknown>(null);
  const [busy, setBusy] = useState(false);
  const all = Object.keys(scopeHelp);
  const writable = role === "responder";
  return (
    <form className="space-y-3" onSubmit={async (e) => {
      e.preventDefault(); setErr(null); setBusy(true);
      try {
        const r = await api<{ name: string; token: string }>("POST", "/automation-agents", { name, role, scopes, expires_in_days: Number(days), rate_per_minute: Number(rate) });
        onDone(r);
      } catch (x) { setErr(x); } finally { setBusy(false); }
    }}>
      {err !== null && <ErrorNote error={err} />}
      <Field label="Name" hint="Lowercase letters, digits and hyphens. It appears on the timeline and in the audit log as agent:name.">{(id) => <Input id={id} required value={name} onChange={(e) => setName(e.target.value.toLowerCase())} />}</Field>
      <Field label="Role" hint="Never administrator or owner.">{(id) => (
        <Select id={id} value={role} onChange={(e) => { const r = e.target.value as "viewer" | "responder"; setRole(r); if (r === "viewer") setScopes(["read"]); }}>
          <option value="viewer">Read-only</option><option value="responder">Can respond to incidents</option>
        </Select>
      )}</Field>
      <fieldset className="space-y-1">
        <legend className="text-sm font-medium">Allowed actions</legend>
        {all.map((s) => (
          <label key={s} className="flex items-start gap-2 text-sm">
            <input type="checkbox" className="mt-1" checked={scopes.includes(s)} disabled={s !== "read" && !writable}
              onChange={(e) => setScopes((cur) => e.target.checked ? [...cur, s] : cur.filter((x) => x !== s))} />
            <span><code>{s}</code> <span className="text-slate-500">{scopeHelp[s]}</span></span>
          </label>
        ))}
      </fieldset>
      <div className="grid grid-cols-2 gap-3">
        <Field label="Expires after (days)" hint="0 for never.">{(id) => <Input id={id} inputMode="numeric" value={days} onChange={(e) => setDays(e.target.value.replace(/\D/g, ""))} />}</Field>
        <Field label="Calls per minute">{(id) => <Input id={id} inputMode="numeric" value={rate} onChange={(e) => setRate(e.target.value.replace(/\D/g, ""))} />}</Field>
      </div>
      <Button type="submit" loading={busy} disabled={scopes.length === 0}>Create and show token</Button>
    </form>
  );
}

function Policy() {
  const toast = useToast();
  const { data, mutate } = useSWR<{ require_approval: string[]; actions: string[]; default: boolean }>("/automation-policy", fetcher);
  if (!data) return null;
  const toggle = async (a: string, on: boolean) => {
    const next = on ? [...data.require_approval, a] : data.require_approval.filter((x) => x !== a);
    try { await api("PUT", "/automation-policy", { require_approval: next }); await mutate(); toast("Saved"); }
    catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  };
  return (
    <Card>
      <CardHeader title="Approval" />
      <div className="space-y-2 p-4 text-sm">
        <p className="text-slate-600 dark:text-slate-300">When an automation agent does one of these, a responder must approve it before it takes effect. People are never held.{data.default && " This is the default: nothing has been set for your organization."}</p>
        {data.actions.map((a) => (
          <label key={a} className="flex items-center gap-2">
            <input type="checkbox" checked={data.require_approval.includes(a)} onChange={(e) => toggle(a, e.target.checked)} />
            <code>{a}</code> <span className="text-slate-500">{scopeHelp[a]}</span>
          </label>
        ))}
      </div>
    </Card>
  );
}

export default function AutomationPage() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<{ agents: AutomationAgent[] }>(me.can.manage ? "/automation-agents" : null, fetcher);
  const [creating, setCreating] = useState(false);
  const [shown, setShown] = useState<{ name: string; token: string } | null>(null);
  if (!me.can.manage) return <><PageHeader title="Automation" /><p className="text-sm text-slate-600">Administrators manage automation agents.</p></>;
  const act = async (fn: () => Promise<unknown>, done: string) => { try { await fn(); mutate(); toast(done); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); } };
  return (
    <>
      <PageHeader title="Automation" description="Named tokens for software that reads OpenDuty or acts on incidents: a coding agent, a bot, a script. Each token has a role, a list of allowed actions, an expiry and a rate limit, and everything it does is recorded under its name."
        actions={<Button onClick={() => setCreating(true)}>New agent</Button>} />
      <Modal open={creating} onClose={() => setCreating(false)} title="New automation agent">
        <NewAgent onDone={(t) => { setCreating(false); setShown(t); mutate(); }} />
      </Modal>
      <Modal open={shown !== null} onClose={() => setShown(null)} title={`Token for ${shown?.name ?? ""}`}>
        {shown && <div className="space-y-3 text-sm"><p>Copy it now. It is not stored and cannot be shown again; if it is lost, rotate it.</p><CopyField value={shown.token} /></div>}
      </Modal>
      <div className="mb-6"><Policy /></div>
      <Card>
        <CardHeader title="Agents" />
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : data.agents.length === 0 ? <EmptyState title="No automation agents" /> : (
          <Table head={["Name", "Can", "Token", "Expires", "Last used", ""]}>
            {data.agents.map((a) => (
              <tr key={a.id} className={a.revoked_at ? "opacity-50" : ""}>
                <Td className="font-medium">{a.name} {a.revoked_at && <Badge tone="red">revoked</Badge>}</Td>
                <Td className="text-xs">{a.role === "viewer" ? "read only" : a.scopes.join(", ")}<div className="text-slate-500">{a.rate_per_minute}/min</div></Td>
                <Td className="font-mono text-xs">{a.token_hint}</Td>
                <Td className="whitespace-nowrap text-xs text-slate-500">{a.expires_at ? <span title={fullTime(a.expires_at)}>{timeAgo(a.expires_at).replace(" ago", "")}</span> : "never"}</Td>
                <Td className="whitespace-nowrap text-xs text-slate-500">{a.last_used_at ? timeAgo(a.last_used_at) : "never"}</Td>
                <Td className="whitespace-nowrap text-right">
                  {!a.revoked_at && <>
                    <Button size="sm" variant="ghost" onClick={() => act(async () => { const r = await api<{ name: string; token: string }>("POST", `/automation-agents/${a.id}/rotate`); setShown(r); }, "Token replaced")}>Rotate</Button>
                    <Button size="sm" variant="ghost" onClick={() => { if (window.confirm(`Revoke ${a.name}? Its token stops working at once.`)) act(() => api("DELETE", `/automation-agents/${a.id}`), "Revoked"); }}>Revoke</Button>
                  </>}
                </Td>
              </tr>
            ))}
          </Table>
        )}
      </Card>
    </>
  );
}
