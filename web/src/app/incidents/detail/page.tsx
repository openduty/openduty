"use client";

import { ArrowLeft, BookOpen, ExternalLink, FileText, Sparkles } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { StateBadge, UrgencyBadge } from "@/components/status";
import { api, fetcher } from "@/lib/api";
import type { IncidentDetail, ReviewResp } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { kindLabel, offsetText } from "@/lib/changes";
import { fullTime, timeAgo } from "@/lib/format";

const eventLabel: Record<string, string> = {
  triggered: "Triggered", acknowledged: "Acknowledged", resolved: "Resolved", snoozed: "Snoozed",
  escalated: "Escalated", notified: "Notification sent", ack_expired: "Acknowledgement expired",
  deduped: "Duplicate alert merged", reopened: "Reopened", flapping: "Flap control engaged",
  held: "Held for maintenance (not paged)", maintenance_ended: "Maintenance ended, still open: escalating",
  changes_nearby: "Recent changes to this service",
};

function Detail() {
  const id = useSearchParams().get("id") ?? "";
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<IncidentDetail>(id ? `/incidents/${id}` : null, fetcher, { refreshInterval: 5000 });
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
            <span>via {inc.source} · triggered {timeAgo(inc.triggered_at)}</span>
            {inc.runbook_url && (
              <a href={inc.runbook_url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-brand-500 hover:underline">
                <BookOpen className="h-3.5 w-3.5" aria-hidden />Runbook
              </a>
            )}
          </span>
        }
        actions={
          me.can.respond && open ? (
            <>
              {inc.state === "triggered" && <Button loading={busy === "ack"} onClick={() => act("ack")}>Acknowledge</Button>}
              <Button variant="secondary" onClick={() => setSnooze(true)}>Snooze</Button>
              <Button variant="secondary" loading={busy === "resolve"} onClick={() => act("resolve")}>Resolve</Button>
            </>
          ) : undefined
        }
      />

      <div className="grid gap-6 lg:grid-cols-3">
        <Card className="lg:col-span-2">
          <CardHeader title="Timeline" />
          <ol className="space-y-4 p-4">
            {timeline.map((e, i) => (
              <li key={i} className="flex gap-3">
                <span className="mt-1.5 h-2 w-2 shrink-0 rounded-full bg-brand-500" aria-hidden />
                <div className="min-w-0">
                  <p className="text-sm font-medium">{eventLabel[e.kind] ?? e.kind}{e.actor && <span className="font-normal text-slate-500"> · {e.actor}</span>}</p>
                  <p className="text-xs text-slate-500" title={fullTime(e.ts)}>{timeAgo(e.ts)}</p>
                  {e.kind === "changes_nearby" && Array.isArray((e.detail as { changes?: unknown }).changes) ? (
                    <ul className="mt-1 space-y-0.5 text-sm">
                      {((e.detail as { changes: { title: string; kind: string; minutes_before: number }[] }).changes).map((c, k) => (
                        <li key={k}>{kindLabel[c.kind] ?? c.kind}: {c.title} <span className="text-slate-500">· {offsetText(c.minutes_before)}</span></li>
                      ))}
                    </ul>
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
                    {c.url && <a href={c.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-xs text-brand-500 hover:underline">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>}
                  </li>
                ))}
              </ul>
            </Card>
          )}
          {evidence.length > 0 && (
            <Card>
              <CardHeader title="Evidence" subtitle="Collected automatically when the incident opened" />
              <div className="space-y-4 p-4">
                {evidence.map((ev, i) => (
                  <div key={i}>
                    <p className="mb-1 flex items-center gap-2 text-sm font-medium">
                      {ev.investigator}
                      {(ev.investigator === "llm" || ev.investigator === "ai") && <Badge tone="violet"><Sparkles className="h-3 w-3" />AI-generated</Badge>}
                    </p>
                    <pre className="max-h-64 overflow-auto whitespace-pre-wrap rounded bg-slate-100 p-2 font-mono text-xs dark:bg-slate-800">{JSON.stringify(ev.body, null, 2)}</pre>
                  </div>
                ))}
              </div>
            </Card>
          )}
        </div>
      </div>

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
