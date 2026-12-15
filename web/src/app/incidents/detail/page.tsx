"use client";

import { ArrowLeft, BookOpen, ExternalLink, FileText, MessageSquare, Sparkles } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";
import useSWR, { useSWRConfig } from "swr";
import { Badge, Button, Card, CardHeader, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { StateBadge, UrgencyBadge } from "@/components/status";
import { api, fetcher } from "@/lib/api";
import type { Member, Policy, IncidentDetail, RcaResp, ReviewResp } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { kindLabel, offsetText } from "@/lib/changes";
import { fullTime, timeAgo } from "@/lib/format";

const eventLabel: Record<string, string> = {
  manual_route: "Manual routing",
  note: "Note",
  evidence_added: "Evidence added", incident_linked: "Linked to another incident", incident_unlinked: "Link removed",
  merged_into: "Merged into another incident", merge_received: "Another incident merged into this one", unmerged: "Merge undone",
  merge_removed: "Merge undone", merge_released: "Merge ended: escalation resumes",
  agent_proposal: "Automation agent proposes", agent_proposal_approved: "Proposal approved", agent_proposal_rejected: "Proposal rejected",
  triggered: "Triggered", acknowledged: "Acknowledged", resolved: "Resolved", snoozed: "Snoozed",
  escalated: "Escalated", notified: "Notification sent", ack_expired: "Acknowledgement expired",
  deduped: "Duplicate alert merged", reopened: "Reopened", flapping: "Flap control engaged",
  room_created: "Slack channel created", room_failed: "Slack channel could not be created",
  held: "Held (not paged)", maintenance_ended: "Maintenance ended, still open: escalating",
  upstream_hold_ended: "Hold ended, still open: escalating",
  changes_nearby: "Recent changes to this service", rca_draft: "Root-cause draft written (AI)",
};

interface HeldDetail { reason: string; window?: string; until?: string; upstream?: { service: string }[] }

function heldReason(d: HeldDetail): string {
  const until = d.until ? ` Longest hold: until ${fullTime(d.until)}.` : "";
  if (d.reason === "upstream") {
    const names = (d.upstream ?? []).map((u) => u.service).join(", ");
    return `Recorded but not paged: ${names || "a service this one depends on"} already has an incident and its owners are being paged. If this is still failing when that recovers, it will be paged.${until}`;
  }
  return `Planned maintenance${d.window ? ` "${d.window}"` : ""}. Recorded but not paged; if still open when the window ends it will be paged.${until}`;
}

interface Proposal { id: string; agent: string; action: string; reason: string; params: { minutes?: number; text?: string }; state: string; expires_at: string }

function Proposals({ incidentId, onDone }: { incidentId: string; onDone: () => void }) {
  const { me } = useAuth();
  const toast = useToast();
  const { data, mutate } = useSWR<{ proposals: Proposal[] }>(`/proposals?state=pending&incident_id=${incidentId}`, fetcher, { refreshInterval: 5000 });
  const [busy, setBusy] = useState("");
  const list = data?.proposals ?? [];
  if (list.length === 0) return null;
  async function decide(p: Proposal, verb: "approve" | "reject") {
    setBusy(p.id + verb);
    try { await api("POST", `/proposals/${p.id}/${verb}`, {}); toast(verb === "approve" ? "Approved and carried out" : "Rejected"); await mutate(); onDone(); }
    catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); } finally { setBusy(""); }
  }
  const what = (p: Proposal) => p.action === "snooze" ? `snooze for ${p.params.minutes} minutes` : p.action === "note" ? "add a note" : p.action === "ack" ? "acknowledge" : "resolve";
  return (
    <Card>
      <CardHeader title="Waiting for a decision" />
      <ul className="divide-y divide-slate-200 dark:divide-slate-800">
        {list.map((p) => (
          <li key={p.id} className="space-y-2 p-4 text-sm">
            <p><span className="font-medium">agent:{p.agent}</span> (automation) wants to <span className="font-medium">{what(p)}</span> this incident.</p>
            {p.action === "note" && p.params.text && <p className="whitespace-pre-wrap break-words rounded bg-slate-100 p-2 dark:bg-slate-800">{p.params.text}</p>}
            {p.action !== "note" && <p className="text-slate-600 dark:text-slate-300">Reason given: <span className="whitespace-pre-wrap break-words">{p.reason}</span></p>}
            <p className="text-xs text-slate-500">Nothing happens until someone decides. The agent wrote this text; read it as a claim, not as fact. Lapses {timeAgo(p.expires_at).replace(" ago", "")} from now unless decided.</p>
            {me.can.respond && (
              <div className="flex gap-2">
                <Button size="sm" loading={busy === p.id + "approve"} onClick={() => decide(p, "approve")}>Approve</Button>
                <Button size="sm" variant="secondary" loading={busy === p.id + "reject"} onClick={() => decide(p, "reject")}>Reject</Button>
              </div>
            )}
          </li>
        ))}
      </ul>
    </Card>
  );
}

interface SimilarMatch {
  id: string; title: string; service: string; triggered_at: string; seconds_to_resolve?: number; same_service: boolean;
  matched_terms?: string[]; resolution_note?: string; review_excerpt?: string; runbook_url?: string;
}

function Similar({ incidentId }: { incidentId: string }) {
  const { data } = useSWR<{ similar: SimilarMatch[] }>(`/incidents/${incidentId}/similar`, fetcher);
  const list = data?.similar ?? [];
  if (list.length === 0) return null;
  return (
    <Card>
      <CardHeader title="Seen before" />
      <ul className="divide-y divide-slate-200 dark:divide-slate-800">
        {list.map((m) => (
          <li key={m.id} className="space-y-1 p-4 text-sm">
            <p>
              <Link href={`/incidents/detail/?id=${m.id}`} className="font-medium text-brand-700 hover:underline dark:text-brand-400">{m.title}</Link>
              <span className="text-slate-500"> · {m.service}{m.same_service ? " (same service)" : ""} · {timeAgo(m.triggered_at)}{m.seconds_to_resolve !== undefined && ` · fixed in ${Math.max(1, Math.round(m.seconds_to_resolve / 60))} min`}</span>
            </p>
            {m.resolution_note && <p className="whitespace-pre-wrap break-words text-slate-700 dark:text-slate-300">What fixed it: {m.resolution_note}</p>}
            {m.review_excerpt && <p className="break-words text-xs text-slate-500">Review: {m.review_excerpt}</p>}
            <p className="flex flex-wrap gap-x-3 text-xs text-slate-500">
              {m.matched_terms && m.matched_terms.length > 0 && <span>Shared words: {m.matched_terms.join(", ")}</span>}
              {m.runbook_url && <a href={m.runbook_url} target="_blank" rel="noopener noreferrer" className="text-brand-700 hover:underline dark:text-brand-400">Runbook</a>}
            </p>
          </li>
        ))}
      </ul>
    </Card>
  );
}

interface RelItem { id: string; title: string; service: string; state: string; reasons: { signal: string; text: string }[] }

interface RelData { linked: RelItem[]; suggestions: RelItem[]; merged_into: RelItem | null; merged: RelItem[] }

const isOpen = (state: string) => state === "triggered" || state === "acknowledged";

function Related({ incidentId, state, title }: { incidentId: string; state: string; title: string }) {
  const { me } = useAuth();
  const toast = useToast();
  const { data, mutate } = useSWR<RelData>(`/incidents/${incidentId}/related`, fetcher, { refreshInterval: 15000 });
  const [busy, setBusy] = useState("");
  if (!data || (data.linked.length === 0 && data.suggestions.length === 0 && !data.merged_into && data.merged.length === 0)) return null;
  async function run(key: string, message: string, call: () => Promise<unknown>) {
    setBusy(key);
    try {
      await call();
      toast(message);
      await mutate();
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); } finally { setBusy(""); }
  }
  const decide = (other: string, st: "linked" | "dismissed" | "undo") => run(other + st, st === "linked" ? "Linked" : st === "dismissed" ? "Dismissed" : "Link removed", () =>
    st === "undo" ? api("DELETE", `/incidents/${incidentId}/related/${other}`) : api("PUT", `/incidents/${incidentId}/related/${other}`, { state: st }));
  function merge(child: string, into: string, childTitle: string, intoTitle: string) {
    if (!confirm(`Merge "${childTitle}" into "${intoTitle}"? The merged incident stops escalating while the other one is open, and resumes the moment it resolves or you undo the merge. Notifications already sent or queued are not recalled.`)) return;
    void run("merge" + child, "Merged", () => api("PUT", `/incidents/${child}/merge`, { into }));
  }
  const unmerge = (child: string) => run("unmerge" + child, "Merge undone", () => api("DELETE", `/incidents/${child}/merge`));
  const mergeable = me.can.respond && isOpen(state) && !data.merged_into;
  const row = (it: RelItem, linked: boolean) => (
    <li key={it.id} className="space-y-1 p-4 text-sm">
      <p>
        <Link href={`/incidents/detail/?id=${it.id}`} className="font-medium text-brand-700 hover:underline dark:text-brand-400">{it.title}</Link>
        <span className="text-slate-500"> · {it.service} · {it.state}</span>
      </p>
      {it.reasons.map((r, i) => <p key={i} className="text-xs text-slate-500">{r.text}</p>)}
      {me.can.respond && (
        <div className="flex flex-wrap gap-2 pt-1">
          {linked ? <>
            <Button size="sm" variant="secondary" loading={busy === it.id + "undo"} onClick={() => decide(it.id, "undo")}>Unlink</Button>
            {mergeable && isOpen(it.state) && data.merged.length === 0 && <Button size="sm" variant="secondary" loading={busy === "merge" + incidentId} onClick={() => merge(incidentId, it.id, title, it.title)}>Merge this one into it</Button>}
            {mergeable && isOpen(it.state) && <Button size="sm" variant="secondary" loading={busy === "merge" + it.id} onClick={() => merge(it.id, incidentId, it.title, title)}>Merge it into this one</Button>}
          </> : <>
            <Button size="sm" loading={busy === it.id + "linked"} onClick={() => decide(it.id, "linked")}>Link</Button>
            <Button size="sm" variant="secondary" loading={busy === it.id + "dismissed"} onClick={() => decide(it.id, "dismissed")}>Not related</Button>
          </>}
        </div>
      )}
    </li>
  );
  return (
    <>
      {data.merged_into && (
        <Card>
          <CardHeader title="Merged into another incident" />
          <div className="space-y-2 p-4 text-sm">
            <p><Link href={`/incidents/detail/?id=${data.merged_into.id}`} className="font-medium text-brand-700 hover:underline dark:text-brand-400">{data.merged_into.title}</Link><span className="text-slate-500"> · {data.merged_into.service} · {data.merged_into.state}</span></p>
            <p className="text-xs text-slate-500">This incident keeps its own history and state, but its further escalation waits while that one is open. It escalates again as soon as that one resolves.</p>
            {me.can.respond && <Button size="sm" variant="secondary" loading={busy === "unmerge" + incidentId} onClick={() => unmerge(incidentId)}>Undo merge</Button>}
          </div>
        </Card>
      )}
      {data.merged.length > 0 && (
        <Card>
          <CardHeader title="Merged into this incident" />
          <ul className="divide-y divide-slate-200 dark:divide-slate-800">{data.merged.map((it) => (
            <li key={it.id} className="space-y-1 p-4 text-sm">
              <p><Link href={`/incidents/detail/?id=${it.id}`} className="font-medium text-brand-700 hover:underline dark:text-brand-400">{it.title}</Link><span className="text-slate-500"> · {it.service} · {it.state}</span></p>
              {me.can.respond && <Button size="sm" variant="secondary" loading={busy === "unmerge" + it.id} onClick={() => unmerge(it.id)}>Undo merge</Button>}
            </li>
          ))}</ul>
        </Card>
      )}
      {data.linked.length > 0 && <Card><CardHeader title="Linked incidents" /><ul className="divide-y divide-slate-200 dark:divide-slate-800">{data.linked.map((i) => row(i, true))}</ul></Card>}
      {data.suggestions.length > 0 && (
        <Card>
          <CardHeader title="Possibly related" />
          <p className="px-4 pt-3 text-xs text-slate-500">Hints from timing, dependencies, labels and changes. Nothing is merged or silenced: every incident still pages on its own until a person merges it.</p>
          <ul className="divide-y divide-slate-200 dark:divide-slate-800">{data.suggestions.map((i) => row(i, false))}</ul>
        </Card>
      )}
    </>
  );
}

function RouteIncident({ id, refresh }: { id: string; refresh: () => void }) {
  const [mode, setMode] = useState<"route" | "manage" | null>(null);
  const [choice, setChoice] = useState("next");
  const [busy, setBusy] = useState(false);
  const [request, setRequest] = useState("");
  const toast = useToast();
  const { data: members } = useSWR<{ members: Member[] }>(mode ? "/members" : null, fetcher);
  const { data: policies } = useSWR<{ escalation_policies: Policy[] }>(mode === "route" ? "/escalation-policies" : null, fetcher);
  const [kind, target_id] = choice.split("/");
  const saving = kind === "commander" || kind === "priority";
  const responders = members?.members.filter(m => m.role !== "viewer");
  async function send() {
    setBusy(true);
    try {
      await api("POST", `/incidents/${id}/route`, { kind, request_id: request, ...(kind === "priority" ? { priority: target_id } : { target_id }) });
      setMode(null);
      toast(saving ? "Incident updated" : "Paging queued");
      refresh();
    } catch (err) {
      toast(err instanceof Error ? err.message : "Routing failed", "err");
    } finally { setBusy(false); }
  }
  return <>
    <Button size="sm" variant="secondary" onClick={() => { setChoice("next"); setRequest(crypto.randomUUID()); setMode("route"); }}>Escalate or reassign</Button>
    <Button size="sm" variant="secondary" onClick={() => { setChoice(""); setRequest(crypto.randomUUID()); setMode("manage"); }}>Manage response</Button>
    <Modal title={mode === "manage" ? "Manage response" : "Escalate or reassign"} open={!!mode} onClose={() => { if (!busy) setMode(null); }}>
      <Field label={mode === "manage" ? "Action" : "Page now"}>{label => <Select id={label} value={choice} disabled={busy} onChange={e => { setChoice(e.target.value); setRequest(crypto.randomUUID()); }}>
        {mode === "manage" ? <>
          <option value="" disabled>Choose an action</option>
          <optgroup label="Add and page a responder">{responders?.map(m => <option key={m.id} value={"responder/" + m.id}>{m.name || m.email}</option>)}</optgroup>
          <optgroup label="Incident commander">
            {responders?.map(m => <option key={m.id} value={"commander/" + m.id}>{m.name || m.email}</option>)}
            <option value="commander/">Clear commander</option>
          </optgroup>
          <optgroup label="Priority">
            {["P1", "P2", "P3", "P4", "P5"].map(p => <option key={p} value={"priority/" + p}>{p}</option>)}
            <option value="priority/">Clear priority</option>
          </optgroup>
        </> : <>
          <option value="next">Next policy step</option>
          <optgroup label="Reassign to responder">{responders?.map(m => <option key={m.id} value={"user/" + m.id}>{m.name || m.email}</option>)}</optgroup>
          <optgroup label="Policies">{policies?.escalation_policies.map(p => <option key={p.id} value={"policy/" + p.id}>{p.name}</option>)}</optgroup>
        </>}
      </Select>}</Field>
      <p className="my-4 text-sm">
        {kind === "priority" ? "Priority does not change paging urgency." :
          kind === "commander" ? "Assign incident command without paging." :
          kind === "responder" ? "Page this responder without changing acknowledgement or escalation." :
          kind && "This clears the acknowledgement and replaces pending pages."}
        {kind === "user" && " If nobody acknowledges within five minutes, the current policy starts again."}
      </p>
      <Button disabled={!choice} loading={busy} onClick={send}>{saving ? "Save" : kind === "responder" ? "Add and page" : "Confirm routing"}</Button>
    </Modal>
  </>;
}

function Detail() {
  const id = useSearchParams().get("id") ?? "";
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<IncidentDetail>(id ? `/incidents/${id}` : null, fetcher, { refreshInterval: 5000 });
  const incTeam = data?.incident;
  const { data: members } = useSWR<{ members: Member[] }>(incTeam?.commander_id || incTeam?.responder_ids?.length ? "/members" : null, fetcher);
  function memberName(uid: string) {
    const member = members?.members.find(m => m.id === uid);
    return member?.name || member?.email || uid;
  }
  const [snooze, setSnooze] = useState(false);
  const [minutes, setMinutes] = useState("60");
  const [busy, setBusy] = useState("");

  if (!id) return <ErrorNote error="No incident selected." />;
  if (error) return <ErrorNote error={error} />;
  if (!data) return <Spinner />;
  const { incident: inc, timeline, evidence } = data;
  const changes = data.changes ?? [];

  async function act(action: "ack" | "resolve" | "snooze", body?: unknown) {
    setBusy(action);
    try {
      await api("POST", `/incidents/${id}/${action}`, body ?? {});
      toast(action === "ack" ? "Acknowledged" : action === "resolve" ? "Resolved" : `Snoozed for ${minutes} minutes`);
      setSnooze(false);
      await mutate();
    } catch (e) {
      toast(e instanceof Error ? e.message : "Failed", "err");
    } finally {
      setBusy("");
    }
  }

  const open = inc.state !== "resolved";
  return (
    <>
      <Link href="/incidents/" className="mb-3 inline-flex items-center gap-1 text-sm text-slate-500 hover:text-slate-900 dark:hover:text-slate-100">
        <ArrowLeft className="h-4 w-4" aria-hidden /> Incidents
      </Link>
      <PageHeader
        title={inc.title}
        description={
          <span className="flex flex-wrap items-center gap-2">
            <StateBadge state={inc.state} /> <UrgencyBadge urgency={inc.urgency} />
            {inc.priority && <strong>{inc.priority}</strong>}
            {inc.commander_id && <span>Commander · {memberName(inc.commander_id)}</span>}
            {!!inc.responder_ids?.length && <span>Additional responders · {inc.responder_ids.map(memberName).join(", ")}</span>}
            <span>via {inc.source} · triggered {timeAgo(inc.triggered_at)}</span>
            {data.room?.url && (
              <a href={data.room.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-400">
                <MessageSquare className="h-3.5 w-3.5" aria-hidden />#{data.room.channel}
              </a>
            )}
            {inc.runbook_url && (
              <a href={inc.runbook_url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-400">
                <BookOpen className="h-3.5 w-3.5" aria-hidden />Runbook
              </a>
            )}
          </span>
        }
        actions={
          me.can.respond && open ? (
            <>
              {isOpen(inc.state) && <RouteIncident key={id} id={id} refresh={mutate} />}
              {inc.state === "triggered" && <Button loading={busy === "ack"} onClick={() => act("ack")}>Acknowledge</Button>}
              <Button variant="secondary" onClick={() => setSnooze(true)}>Snooze</Button>
              <Button variant="secondary" loading={busy === "resolve"} onClick={() => act("resolve")}>Resolve</Button>
            </>
          ) : undefined
        }
      />

      {data.room && (data.room.state === "failed" || (data.room.state === "pending" && data.room.error)) && (
        <div role="alert" className="mb-4 rounded-lg border border-amber-300 bg-amber-50 p-3 text-sm text-amber-900 dark:border-amber-700 dark:bg-amber-950 dark:text-amber-200">
          <p className="font-medium">{data.room.state === "failed" ? "No Slack channel was made for this incident." : "Making the Slack channel is taking retries."} Paging is not affected.</p>
          <p className="mt-1 text-xs">{data.room.error}</p>
          {data.room.state === "failed" && me.can.respond && (
            <Button className="mt-2" variant="secondary" size="sm" loading={busy === "room"} onClick={async () => {
              setBusy("room");
              try { await api("POST", `/incidents/${id}/room/retry`); toast("Trying again"); mutate(); }
              catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); } finally { setBusy(""); }
            }}>Try again</Button>
          )}
        </div>
      )}
      <Proposals incidentId={id} onDone={() => mutate()} />
      <Related incidentId={id} state={inc.state} title={inc.title} />
      <Similar incidentId={id} />
      <div className="grid grid-cols-1 gap-6 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader title="Timeline" />
          <ol className="space-y-4 p-4">
            {timeline.map((e, i) => (
              <li key={i} className="flex gap-3">
                <span className="mt-1.5 h-2 w-2 shrink-0 rounded-full bg-brand-500" aria-hidden />
                <div className="min-w-0">
                  <p className="text-sm font-medium">{eventLabel[e.kind] ?? e.kind}{e.actor && <span className="font-normal text-slate-500"> · {e.actor}{e.actor.startsWith("agent:") && " (automation)"}</span>}</p>
                  <p className="text-xs text-slate-500" title={fullTime(e.ts)}>{timeAgo(e.ts)}</p>
                  {e.kind === "rule_applied" && e.detail?.grouped === true && (
                    <p className="mt-1 text-sm">Grouping window: {typeof e.detail.group_window_seconds === "number"
                      ? `${e.detail.group_window_seconds}s · ${fullTime(String(e.detail.group_window_start))} to ${fullTime(String(e.detail.group_window_end))} (exclusive)`
                      : "until resolved"}</p>
                  )}
                  {e.kind === "changes_nearby" && Array.isArray((e.detail as { changes?: unknown }).changes) ? (
                    <ul className="mt-1 space-y-0.5 text-sm">
                      {((e.detail as { changes: { title: string; kind: string; minutes_before: number }[] }).changes).map((c, k) => (
                        <li key={k}>{kindLabel[c.kind] ?? c.kind}: {c.title} <span className="text-slate-500">· {offsetText(c.minutes_before)}</span></li>
                      ))}
                    </ul>
                  ) : e.kind === "note" && typeof (e.detail as { text?: unknown }).text === "string" ? (
                    <p className="mt-1 whitespace-pre-wrap break-words text-sm text-slate-700 dark:text-slate-300">{(e.detail as { text: string }).text}</p>
                  ) : e.kind === "held" && (e.detail as { reason?: string }).reason ? (
                    <p className="mt-1 text-sm text-slate-600 dark:text-slate-300">{heldReason(e.detail as unknown as HeldDetail)}</p>
                  ) : e.detail && Object.keys(e.detail).length > 0 && (
                    <pre className="mt-1 overflow-x-auto rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{JSON.stringify(e.detail, null, 2)}</pre>
                  )}
                </div>
              </li>
            ))}
          </ol>
        </Card>

        <div className="space-y-6">
          <Card>
            <CardHeader title="Details" />
            <dl className="space-y-3 p-4 text-sm">
              <Row k="Triggered" v={fullTime(inc.triggered_at)} />
              <Row k="Acknowledged" v={fullTime(inc.acked_at)} />
              <Row k="Resolved" v={fullTime(inc.resolved_at)} />
              {inc.resolution_note && <Row k="Note" v={inc.resolution_note} />}
            </dl>
          </Card>
          {changes.length > 0 && (
            <Card>
              <CardHeader title="Changes around this incident" subtitle="Posted by your tools for this service. Order, not cause." />
              <ul className="divide-y divide-slate-100 dark:divide-slate-800">
                {changes.map((c) => (
                  <li key={c.id} className="p-4 text-sm">
                    <p className="font-medium">{c.title}</p>
                    <p className="text-xs text-slate-500">
                      {kindLabel[c.kind] ?? c.kind} · {offsetText(c.offset_minutes)}{c.actor && ` · ${c.actor}`}
                    </p>
                    {c.url && <a href={c.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-xs text-brand-700 hover:underline dark:text-brand-400">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>}
                  </li>
                ))}
              </ul>
            </Card>
          )}
          {evidence.some((ev) => ev.investigator !== "llm_rca") && (
            <Card>
              <CardHeader title="Evidence" subtitle="Collected automatically when the incident opened" />
              <div className="space-y-4 p-4">
                {evidence.filter((ev) => ev.investigator !== "llm_rca").map((ev, i) => (
                  <div key={i}>
                    <p className="mb-1 flex items-center gap-2 text-sm font-medium">
                      {ev.investigator}
                      {ev.investigator.startsWith("llm") && <Badge tone="violet"><Sparkles className="h-3 w-3" />AI-generated</Badge>}
                    </p>
                    {ev.body.machine_gathered === true ? <GatheredEvidence body={ev.body} /> : (
                      <pre className="max-h-64 overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{JSON.stringify(ev.body, null, 2)}</pre>
                    )}
                  </div>
                ))}
              </div>
            </Card>
          )}
        </div>
      </div>

      <RcaCard id={id} canWrite={me.can.respond} />

      <ReviewCard id={id} canWrite={me.can.respond} resolved={inc.state === "resolved"} />

      <Modal open={snooze} onClose={() => setSnooze(false)} title="Snooze incident">
        <form onSubmit={(e) => { e.preventDefault(); act("snooze", { minutes: Number(minutes) }); }} className="space-y-4">
          <Field label="Snooze for (minutes)" hint="Notifications resume after this, unless the incident is resolved first.">
            {(fid) => <Input id={fid} type="number" min={1} max={1440} required value={minutes} onChange={(e) => setMinutes(e.target.value)} />}
          </Field>
          <div className="flex justify-end gap-2">
            <Button type="button" variant="ghost" onClick={() => setSnooze(false)}>Cancel</Button>
            <Button type="submit" loading={busy === "snooze"}>Snooze</Button>
          </div>
        </form>
      </Modal>
    </>
  );
}

function RcaCard({ id, canWrite }: { id: string; canWrite: boolean }) {
  const toast = useToast();
  const { mutate: refresh } = useSWRConfig();
  const { data, mutate } = useSWR<RcaResp>(`/incidents/${id}/rca-draft`, fetcher);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState<unknown>(null);
  const [showPrompt, setShowPrompt] = useState(false);
  // Not enabled here, or an older server: nothing to show.
  if (!data || (!data.enabled && !data.draft)) return null;
  const d = data.draft;

  async function generate() {
    setBusy("make"); setErr(null);
    try { await api("POST", `/incidents/${id}/rca-draft`); await Promise.all([mutate(), refresh(`/incidents/${id}`)]); toast("Draft written"); } catch (x) { setErr(x); } finally { setBusy(""); }
  }
  // Adds the draft to the review as a clearly marked section; never replaces what is there, never touches a final review.
  async function addToReview() {
    if (!d) return;
    setBusy("add"); setErr(null);
    try {
      const r = await api<ReviewResp>("GET", `/incidents/${id}/review`);
      if (r.review.saved && r.review.status === "final") throw new Error("The review is marked final. Reopen it as a draft before adding to it.");
      const base = r.review.saved ? r.review.body : r.draft;
      await api("PUT", `/incidents/${id}/review`, { body: `${base.trimEnd()}\n\n## AI-assisted root cause draft (unverified)\n\n${d.text}\n`, status: "draft" });
      await refresh(`/incidents/${id}/review`);
      toast("Added to the review as a draft");
    } catch (x) { setErr(x); } finally { setBusy(""); }
  }
  async function copy() {
    if (!d) return;
    try { await navigator.clipboard.writeText(d.text); toast("Copied"); } catch { toast("Could not copy", "err"); }
  }

  return (
    <div className="mt-6">
      <Card>
        <CardHeader
          title={<span className="inline-flex items-center gap-2">Root-cause draft <Badge tone="violet"><Sparkles className="h-3 w-3" />AI-generated</Badge></span>}
          subtitle="Optional. A starting point written by a language model from this incident's timeline, evidence and nearby changes. Check it before relying on it."
          action={canWrite && data.enabled && data.count < data.max && <Button variant="secondary" size="sm" loading={busy === "make"} onClick={generate}>{d ? "Write another" : "Draft a root cause"}</Button>}
        />
        <div className="space-y-3 p-4 text-sm">
          {err !== null && <ErrorNote error={err} />}
          {!d ? (
            <p className="text-slate-500">
              Nothing is sent until you press the button. It then sends this incident&apos;s title, timeline, evidence and recent changes to{" "}
              <span className="font-mono text-xs">{data.model}</span> at <span className="font-mono text-xs">{data.endpoint_host}</span>.
              Credentials are redacted first and people are not named. Nothing it writes is run or changes the incident.
            </p>
          ) : (
            <>
              {d.unknown_citations.length > 0 && (
                <p className="rounded bg-amber-50 p-2 text-xs text-amber-800 dark:bg-amber-950 dark:text-amber-200">
                  The draft cites sources that were not in the data it was given ({d.unknown_citations.join(", ")}). Treat what it says about them as unsupported.
                </p>
              )}
              <pre className="max-h-[28rem] overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-3 text-sm dark:bg-slate-800">{d.text}</pre>
              <p className="text-xs text-slate-500">Written by {d.model} · {timeAgo(d.created_at)}{data.count > 1 ? ` · newest of ${data.count} drafts` : ""}</p>
              <div className="flex flex-wrap gap-2">
                {canWrite && <Button size="sm" loading={busy === "add"} onClick={addToReview}>Add to review</Button>}
                <Button size="sm" variant="ghost" onClick={copy}>Copy</Button>
                <Button size="sm" variant="ghost" onClick={() => setShowPrompt(!showPrompt)}>{showPrompt ? "Hide what was sent" : "Show what was sent"}</Button>
              </div>
              {showPrompt && (
                <div className="space-y-2">
                  <p className="text-xs font-medium text-slate-500">Instructions</p>
                  <pre className="max-h-64 overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{d.prompt.system}</pre>
                  <p className="text-xs font-medium text-slate-500">Data (as sent, after redaction)</p>
                  <pre className="max-h-96 overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{d.prompt.user}</pre>
                </div>
              )}
            </>
          )}
        </div>
      </Card>
    </div>
  );
}

interface GatheredItem { title?: string; source?: string; text?: string; query?: string; link?: string }

// Findings an investigator gathered on its own. Every item says where it came from and the query that produced it,
// so a person can run the same query and check it.
function GatheredEvidence({ body }: { body: Record<string, unknown> }) {
  const items = (Array.isArray(body.items) ? body.items : []) as GatheredItem[];
  return (
    <div className="space-y-2">
      <p className="flex flex-wrap items-center gap-2 text-sm">
        <Badge tone="violet"><Sparkles className="h-3 w-3" />Machine-gathered</Badge>
        {typeof body.model === "string" && body.model !== "" && <span className="text-xs text-slate-500">model: {body.model}</span>}
        <span>{typeof body.summary === "string" ? body.summary : ""}</span>
      </p>
      <ul className="space-y-2">
        {items.map((it, i) => (
          <li key={i} className="rounded border border-slate-200 p-2 dark:border-slate-700">
            <p className="text-sm font-medium">
              {it.title} {it.source && <span className="ml-1 text-xs font-normal text-slate-500">{it.source}</span>}
              {it.link && /^https?:\/\//.test(it.link) && (
                <a href={it.link} target="_blank" rel="noopener noreferrer" className="ml-2 inline-flex items-center gap-1 text-xs text-brand-700 hover:underline dark:text-brand-400">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>
              )}
            </p>
            {it.text && <pre className="mt-1 max-h-48 overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{it.text}</pre>}
            {it.query && <p className="mt-1 break-all font-mono text-[11px] text-slate-500">Query: {it.query}</p>}
          </li>
        ))}
      </ul>
    </div>
  );
}

function ReviewCard({ id, canWrite, resolved }: { id: string; canWrite: boolean; resolved: boolean }) {
  const toast = useToast();
  const { data, error, mutate } = useSWR<ReviewResp>(`/incidents/${id}/review`, fetcher);
  const [editing, setEditing] = useState(false);
  const [body, setBody] = useState("");
  const [status, setStatus] = useState<"draft" | "final">("draft");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  if (error) return <div className="mt-6"><ErrorNote error={error} /></div>;
  if (!data) return null;
  const { review } = data;

  // Re-read first: the draft is built from the timeline, which may have moved since the page loaded.
  async function edit() {
    setErr(null);
    try {
      const fresh = (await mutate()) ?? data;
      if (!fresh) return;
      setBody(fresh.review.body); setStatus(fresh.review.status); setEditing(true);
    } catch (x) { setErr(x); }
  }
  async function save() {
    setBusy(true); setErr(null);
    try {
      await api("PUT", `/incidents/${id}/review`, { body, status });
      toast(status === "final" ? "Review saved as final" : "Review saved");
      setEditing(false); await mutate();
    } catch (x) { setErr(x); } finally { setBusy(false); }
  }

  return (
    <Card className="mt-6">
      <CardHeader
        title={<span className="inline-flex items-center gap-2"><FileText className="h-4 w-4" aria-hidden />Post-incident review {review.saved ? <Badge tone={review.status === "final" ? "green" : "amber"}>{review.status === "final" ? "Final" : "Draft"}</Badge> : <Badge>Not started</Badge>}</span>}
        subtitle={review.saved ? (review.updated_by ? `Last saved by ${review.updated_by}${review.updated_at ? ` · ${timeAgo(review.updated_at)}` : ""}` : undefined) : "A starting draft is built from the timeline. Nothing is saved until you save it."}
        action={canWrite && !editing && <Button variant="secondary" size="sm" onClick={edit}>{review.saved ? "Edit review" : "Start review"}</Button>}
      />
      {editing ? (
        <div className="space-y-3 p-4">
          {err !== null && <ErrorNote error={err} />}
          <Textarea aria-label="Review (Markdown)" rows={24} className="font-mono text-xs" value={body} onChange={(e) => setBody(e.target.value)} />
          <p className="text-xs text-slate-500">The table and timeline are a snapshot from when the draft was made. If the incident has moved on since, use &ldquo;Replace with a fresh draft&rdquo; and re-apply your notes.</p>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <Button type="button" variant="ghost" size="sm" onClick={() => { if (!confirm("Replace the text with a fresh draft from the timeline? Your edits in the box will be lost.")) return; setBody(data.draft); }}>Replace with a fresh draft</Button>
            <div className="flex items-center gap-2">
              <Select aria-label="Status" className="w-40" value={status} onChange={(e) => setStatus(e.target.value as "draft" | "final")}>
                <option value="draft">Draft</option>
                <option value="final" disabled={!resolved}>Final{resolved ? "" : " (resolve first)"}</option>
              </Select>
              <Button type="button" variant="ghost" onClick={() => setEditing(false)}>Cancel</Button>
              <Button type="button" loading={busy} onClick={save}>Save review</Button>
            </div>
          </div>
        </div>
      ) : review.saved ? (
        <pre className="max-h-[32rem] overflow-auto whitespace-pre-wrap p-4 font-mono text-xs">{review.body}</pre>
      ) : (
        <p className="p-4 text-sm text-slate-500">No review has been written for this incident yet.</p>
      )}
    </Card>
  );
}

const Row = ({ k, v }: { k: string; v: string }) => (
  <div className="flex justify-between gap-4"><dt className="text-slate-500">{k}</dt><dd className="text-right">{v}</dd></div>
);

export default function Page() {
  return <Suspense><Detail /></Suspense>;
}
