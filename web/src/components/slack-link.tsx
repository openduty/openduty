"use client";

import { Link2Off } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, ErrorNote, Field, Input, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";

type SlackStatus = { enabled: boolean; links: { team_id: string; slack_user: string; name: string; created: number }[] };

// SlackLink connects a Slack account to this OpenDuty account, so the buttons and /openduty commands in
// Slack act as the person pressing them. The code comes from typing /openduty link in Slack.
export function SlackLink() {
  const toast = useToast();
  const { data, mutate } = useSWR<SlackStatus>("/me/slack", fetcher);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  if (!data?.enabled) return null; // no Slack signing secret on this instance: nothing to link

  async function run(fn: () => Promise<void>) {
    setBusy(true); setErr(null);
    try { await fn(); } catch (x) { setErr(x); } finally { setBusy(false); }
  }
  const link = () => run(async () => {
    const r = await api<{ linked: string }>("POST", "/me/slack/link", { code });
    setCode("");
    await mutate();
    toast(`Linked to Slack as ${r.linked}`);
  });
  const unlink = (team: string, user: string) => run(async () => {
    await api("DELETE", `/me/slack/${encodeURIComponent(team)}/${encodeURIComponent(user)}`);
    await mutate();
    toast("Slack account unlinked");
  });

  return (
    <Card>
      <CardHeader title="Slack" />
      <div className="space-y-3 p-4 text-sm">
        <p className="text-slate-600 dark:text-slate-400">
          Link your Slack account so the Acknowledge, Snooze and Resolve buttons, and the <span className="font-mono text-xs">/openduty</span> command, act as you and with your role. In Slack type <span className="font-mono text-xs">/openduty link</span>, then enter the code it shows you.
        </p>
        {data.links.map((l) => (
          <div key={l.team_id + l.slack_user} className="flex items-center justify-between gap-2">
            <span>Linked as <span className="font-medium">{l.name || l.slack_user}</span> <span className="font-mono text-xs text-slate-500">({l.team_id})</span></span>
            <Button size="sm" variant="secondary" onClick={() => unlink(l.team_id, l.slack_user)} loading={busy}><Link2Off className="h-4 w-4" />Unlink</Button>
          </div>
        ))}
        <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); void link(); }}>
          <Field label="Code from Slack">{(id) => <Input id={id} required value={code} placeholder="ABCD-EFGH" autoComplete="off" onChange={(e) => setCode(e.target.value)} />}</Field>
          <Button size="sm" type="submit" loading={busy}>Link</Button>
        </form>
        {err !== null && <ErrorNote error={err} />}
      </div>
    </Card>
  );
}
