"use client";

import { Bell, BellOff } from "lucide-react";
import { useEffect, useState } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, ErrorNote, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ContactMethod, NotificationRule } from "@/lib/api";
import * as wp from "@/lib/webpush";

type Probe = { support: wp.Support; endpoint: string | null; permission: NotificationPermission | "none" };

// DeviceNotifications turns this browser into a contact method. Push is only a way of being reached,
// never the only one: the rules form below still needs a phone, email or chat rule first.
export function DeviceNotifications({ methods, rules, refresh }: { methods: ContactMethod[]; rules: NotificationRule[]; refresh: () => unknown }) {
  const toast = useToast();
  const { data: key } = useSWR<{ enabled: boolean; public_key?: string }>("/webpush/key", fetcher);
  const [probe, setProbe] = useState<Probe | null>(null);
  const [contact, setContact] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);

  useEffect(() => {
    let live = true;
    async function detect() {
      const s = wp.support();
      const c = s === "yes" ? await wp.current() : { endpoint: null, permission: "none" as const };
      if (live) { setProbe({ support: s, ...c }); setContact(wp.remembered.get()); }
    }
    void detect();
    return () => { live = false; };
  }, []);

  // Devices enabled before the worker could renew a replaced subscription have no renewal record yet. Opening
  // this page gives them one (and re-registers a subscription the browser replaced while nobody was looking).
  const publicKey = key?.enabled ? key.public_key ?? "" : "";
  const endpoint = probe?.endpoint ?? null;
  useEffect(() => {
    if (!publicKey || !endpoint || !contact) return;
    let live = true;
    void (async () => {
      const have = await wp.renewal.get();
      if (have && have.id === contact && have.endpoint === endpoint) return;
      const sub = await wp.currentJSON();
      if (!sub || !live) return;
      const r = await api<{ contact_method_id: string; renew_token?: string }>("POST", "/me/webpush", { endpoint: sub.endpoint, keys: sub.keys, label: wp.deviceLabel() });
      if (!live || !r.renew_token || !sub.endpoint) return;
      await wp.renewal.set({ id: r.contact_method_id, endpoint: sub.endpoint, token: r.renew_token, key: publicKey, label: wp.deviceLabel() });
      if (r.contact_method_id !== contact) { wp.remembered.set(r.contact_method_id); setContact(r.contact_method_id); void refresh(); }
    })().catch(() => { /* best effort: enabling again does the same */ });
    return () => { live = false; };
  }, [publicKey, endpoint, contact, refresh]);

  if (!key || !probe) return null;
  if (!key.enabled) return null; // the instance has no Web Push key: nothing to offer

  const mine = methods.find((m) => m.id === contact && m.kind === "webpush");
  const subscribed = probe.endpoint !== null && mine !== undefined;
  const inUse = subscribed && rules.some((r) => r.contact_method_id === contact);

  async function run(fn: () => Promise<void>) {
    setBusy(true); setErr(null);
    try { await fn(); } catch (x) { setErr(x); } finally { setBusy(false); }
  }

  const enable = () => run(async () => {
    const sub = await wp.subscribe(key.public_key ?? "");
    const r = await api<{ contact_method_id: string; renew_token?: string }>("POST", "/me/webpush", { endpoint: sub.endpoint, keys: sub.keys, label: wp.deviceLabel() });
    wp.remembered.set(r.contact_method_id);
    if (r.renew_token && sub.endpoint) await wp.renewal.set({ id: r.contact_method_id, endpoint: sub.endpoint, token: r.renew_token, key: key?.public_key ?? "", label: wp.deviceLabel() });
    setContact(r.contact_method_id);
    setProbe({ ...probe, endpoint: sub.endpoint ?? null, permission: "granted" });
    await refresh();
    toast("This device can now receive notifications");
  });

  const disable = () => run(async () => {
    await wp.unsubscribe();
    if (mine) await api("DELETE", `/me/contact-methods/${mine.id}`);
    wp.remembered.clear();
    await wp.renewal.clear();
    setContact("");
    setProbe({ ...probe, endpoint: null });
    await refresh();
    toast("Notifications turned off on this device");
  });

  const test = () => run(async () => {
    await api("POST", `/me/webpush/${contact}/test`);
    toast("Test sent. It should arrive in a moment.");
  });

  return (
    <Card>
      <CardHeader title="Notifications on this device" />
      <div className="space-y-3 p-4 text-sm">
        {probe.support === "ios-install" && (
          <p className="text-slate-600 dark:text-slate-400">On iPhone and iPad, notifications only work from the Home Screen. Tap Share, choose Add to Home Screen, then open OpenDuty from there and come back to this page.</p>
        )}
        {probe.support === "no" && <p className="text-slate-600 dark:text-slate-400">This browser cannot receive push notifications.</p>}
        {probe.support === "yes" && probe.permission === "denied" && !subscribed && (
          <p className="text-slate-600 dark:text-slate-400">Notifications are blocked for this site. Allow them in the browser&apos;s site settings, then reload.</p>
        )}
        {probe.support === "yes" && !subscribed && probe.permission !== "denied" && (
          <>
            <p className="text-slate-600 dark:text-slate-400">Get pages as notifications on this device, with Acknowledge and Snooze buttons where the browser supports them. Install OpenDuty to your Home Screen or desktop for the most reliable delivery.</p>
            <Button size="sm" onClick={enable} loading={busy}><Bell className="h-4 w-4" />Enable on this device</Button>
          </>
        )}
        {subscribed && (
          <>
            <p className="text-slate-600 dark:text-slate-400">This device is subscribed as <span className="font-mono text-xs">{mine?.address}</span>.</p>
            {!inUse && <p className="text-amber-700 dark:text-amber-400">Nothing uses it yet. Add a notification rule for it below; add one for a phone or email first if you have none, because push is never your only way of being reached.</p>}
            <div className="flex gap-2">
              <Button size="sm" variant="secondary" onClick={test} loading={busy}>Send a test</Button>
              <Button size="sm" variant="secondary" onClick={disable} loading={busy}><BellOff className="h-4 w-4" />Turn off</Button>
            </div>
          </>
        )}
        {err !== null && <ErrorNote error={err} />}
        <p className="text-xs text-slate-500">A browser cannot override Do Not Disturb or silent mode, so a push can be missed. That is why it is never the only method.</p>
      </div>
    </Card>
  );
}
