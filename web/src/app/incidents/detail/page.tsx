"use client";

import { ArrowLeft, Sparkles } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, ErrorNote, Field, Input, Modal, PageHeader, Spinner, useToast } from "@/components/ui";
import { StateBadge, UrgencyBadge } from "@/components/status";
import { api, fetcher } from "@/lib/api";
import type { IncidentDetail } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime, timeAgo } from "@/lib/format";

const eventLabel: Record<string, string> = {
  triggered: "Triggered", acknowledged: "Acknowledged", resolved: "Resolved", snoozed: "Snoozed",
  escalated: "Escalated", notified: "Notification sent", ack_expired: "Acknowledgement expired",
  deduped: "Duplicate alert merged", reopened: "Reopened", flapping: "Flap control engaged",
  held: "Held for maintenance (not paged)", maintenance_ended: "Maintenance ended, still open: escalating",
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
                  {e.detail && Object.keys(e.detail).length > 0 && (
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

const Row = ({ k, v }: { k: string; v: string }) => (
  <div className="flex justify-between gap-4"><dt className="text-slate-500">{k}</dt><dd className="text-right">{v}</dd></div>
);

export default function Page() {
  return <Suspense><Detail /></Suspense>;
}
