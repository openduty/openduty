"use client";

import { Link2Off } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, ErrorNote, Field, Input, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";

type TelegramStatus = { enabled: boolean; links: { tg_user: number; name: string; created: number }[] };

// TelegramLink connects a Telegram account to this OpenDuty account, so the buttons on incident messages act as
// the person pressing them. The code comes from sending /link to the bot in a private chat.
export function TelegramLink() {
  const toast = useToast();
  const { data, mutate } = useSWR<TelegramStatus>("/me/telegram", fetcher);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  if (!data?.enabled) return null; // no webhook secret on this instance: the bot is not connected

  async function run(fn: () => Promise<void>) {
    setBusy(true); setErr(null);
    try { await fn(); } catch (x) { setErr(x); } finally { setBusy(false); }
  }
  const link = () => run(async () => {
    const r = await api<{ linked: string }>("POST", "/me/telegram/link", { code });
    setCode("");
    await mutate();
    toast(`Linked to Telegram as ${r.linked}`);
  });
  const unlink = (id: number) => run(async () => {
    await api("DELETE", `/me/telegram/${id}`);
    await mutate();
    toast("Telegram account unlinked");
  });

  return (
    <Card>
      <CardHeader title="Telegram" />
      <div className="space-y-3 p-4 text-sm">
        <p className="text-slate-600 dark:text-slate-400">
          Link your Telegram account so the Acknowledge, Snooze and Resolve buttons act as you and with your role. Send <span className="font-mono text-xs">/link</span> to the OpenDuty bot in a private chat, then enter the code it gives you.
        </p>
        {data.links.map((l) => (
          <div key={l.tg_user} className="flex items-center justify-between gap-2">
            <span>Linked as <span className="font-medium">{l.name ? `@${l.name}` : l.tg_user}</span></span>
            <Button size="sm" variant="secondary" onClick={() => unlink(l.tg_user)} loading={busy}><Link2Off className="h-4 w-4" />Unlink</Button>
          </div>
        ))}
        <form className="flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); void link(); }}>
          <Field label="Code from Telegram">{(id) => <Input id={id} required value={code} placeholder="ABCD-EFGH" autoComplete="off" onChange={(e) => setCode(e.target.value)} />}</Field>
          <Button size="sm" type="submit" loading={busy}>Link</Button>
        </form>
        {err !== null && <ErrorNote error={err} />}
      </div>
    </Card>
  );
}
