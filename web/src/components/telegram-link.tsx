"use client";

import { Link2Off, Send } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, ErrorNote, Field, Input, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";

type TelegramStatus = { enabled: boolean; bot: string; links: { tg_user: number; name: string; created: number; has_contact: boolean }[] };

// TelegramLink connects a Telegram account to this OpenDuty account, so the buttons on incident messages act as
// the person pressing them. The code comes from sending /link to the bot in a private chat.
export function TelegramLink() {
  const toast = useToast();
  const [invite, setInvite] = useState("");
  // While the link is open, look for the account to appear: the person is in Telegram pressing Start.
  const { data, mutate } = useSWR<TelegramStatus>("/me/telegram", fetcher, { refreshInterval: invite ? 3000 : 0 });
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
  const connect = () => run(async () => {
    const r = await api<{ url: string }>("POST", "/me/telegram/invite");
    setInvite(r.url);
  });
  const routePagesHere = (id: number) => run(async () => {
    await api("POST", "/me/telegram/contact", { tg_user: id });
    await mutate();
    toast("Pages will now arrive in Telegram");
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
          Link your Telegram account so pages can reach you there and the Acknowledge, Snooze and Resolve buttons act as you and with your role. No chat id to look up.
        </p>
        {data.bot && data.links.length === 0 && (
          <div className="space-y-2">
            {invite === "" ? (
              <Button size="sm" onClick={connect} loading={busy}><Send className="h-4 w-4" />Connect Telegram</Button>
            ) : (
              <p>
                <a className="font-medium text-brand-600 underline" href={invite} target="_blank" rel="noopener noreferrer">Open Telegram</a>, then press <span className="font-medium">Start</span>. This page updates when it is linked. The link works once and expires in 10 minutes.
              </p>
            )}
          </div>
        )}
        {data.links.map((l) => (
          <div key={l.tg_user} className="flex items-center justify-between gap-2">
            <span>Linked as <span className="font-medium">{l.name ? `@${l.name}` : l.tg_user}</span></span>
            <span className="flex items-center gap-2">
              {l.has_contact ? <span className="text-xs text-slate-500">Pages arrive here</span> : <Button size="sm" onClick={() => routePagesHere(l.tg_user)} loading={busy}>Use for pages</Button>}
              <Button size="sm" variant="secondary" onClick={() => unlink(l.tg_user)} loading={busy}><Link2Off className="h-4 w-4" />Unlink</Button>
            </span>
          </div>
        ))}
        <details>
          <summary className="cursor-pointer text-slate-600 dark:text-slate-400">Use a code instead</summary>
          <p className="mt-2 text-slate-600 dark:text-slate-400">Send <span className="font-mono text-xs">/link</span> to the OpenDuty bot in a private chat, then enter the code it gives you.</p>
          <form className="mt-2 flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); void link(); }}>
            <Field label="Code from Telegram">{(id) => <Input id={id} required value={code} placeholder="ABCD-EFGH" autoComplete="off" onChange={(e) => setCode(e.target.value)} />}</Field>
            <Button size="sm" type="submit" loading={busy}>Link</Button>
          </form>
        </details>
        {err !== null && <ErrorNote error={err} />}
      </div>
    </Card>
  );
}
