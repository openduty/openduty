"use client";

import Link from "next/link";
import { useEffect, useRef, useState } from "react";
import useSWR from "swr";
import { api, type Role } from "@/lib/api";
import { Button, Card, ErrorNote, Field, Input, Modal, Select, Textarea } from "@/components/ui";

type Key = {
  key_id: string; issuer: string; scheme: string; cosmos_prefix?: string; public_key: string;
  retired_at?: string; revoked_at?: string;
};
type Payload = {
  schema: string; issuer: string; event_id: string; incident_id: string; sequence: number;
  network: string; service: string; event: string; severity: string; status: string;
  summary: string; issued_at: number; expires_at: number; previous_event_hash: string;
};
type Envelope = { payload: Payload; key_id: string; signature: string };

function canonical(value: unknown) {
  return JSON.stringify(value).replace(/[&<>\u2028\u2029]/g, c => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
}

async function hash(payload: Payload) {
  const bytes = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(canonical(payload)));
  return Array.from(new Uint8Array(bytes), b => b.toString(16).padStart(2, "0")).join("");
}

async function read(path: string) {
  const response = await fetch(path, { credentials: "omit", cache: "no-store" });
  if (!response.ok) throw new Error("Public data unavailable");
  return response.json();
}

function active(k: Key) {
  return !k.revoked_at && !k.retired_at;
}

function KeyInfo({ k }: { k: Key }) {
  return <div>
    <strong>{k.revoked_at ? "Revoked — reject all signatures" : k.retired_at ? "Retired — history only" : "Active — confirm independently"}</strong>
    <p>{k.scheme} {k.cosmos_prefix} · {k.key_id}</p>
    <code>{k.public_key}</code>
  </div>;
}

function Signature({ item, path, signingKey }: { item: Envelope; path: string; signingKey?: Key }) {
  const [open, setOpen] = useState(false);
  const { data, error } = useSWR<{ valid: boolean; fresh: boolean }>(open ? path + "/verify" : null, read, { refreshInterval: 30000 });
  return <details onToggle={e => setOpen(e.currentTarget.open)}>
    <summary className="cursor-pointer">Signature and verification · {!signingKey ? "Unknown key" : signingKey.revoked_at ? "Revoked key" : signingKey.retired_at ? "Retired key" : signingKey.scheme}</summary>
    {signingKey ? <KeyInfo k={signingKey} /> : <p>Unknown key — do not trust {item.key_id}</p>}
    <p>Signature (base64) <code>{item.signature}</code></p>
    <p role="status">Server check — {error ? "unavailable" : !data ? "checking…" : !data.valid ? "invalid signature or issuer" : data.fresh ? "signature valid, within time window" : "signature valid, outside time window"}</p>
    <a className="underline" href={path}>Original signed envelope</a>
    <p>Server checks cannot establish independent trust. Confirm issuer, network, key ID, scheme and public key out of band. Check revocations. Verify the base64-decoded signature over the original payload using OpenDuty Incident v1 EIP-712 or ADR-36 with the pinned prefix. Check time, sequence and SHA-256 predecessor links from opening before acting.</p>
    <code>{canonical(item.payload)}</code>
  </details>;
}

function freshness(p: Payload, now: number) {
  return now < p.issued_at ? "Future" : now >= p.expires_at ? "Expired" : "Within time window";
}

function Preview({ p, now }: { p: Payload; now: number }) {
  return <>
    <p className="font-medium">{p.service} · {p.network} · {p.event} #{p.sequence} · {p.severity} · {p.status}</p>
    <p className="whitespace-pre-wrap">{p.summary}</p>
    <p>Issuer {p.issuer}</p>
    <p>{freshness(p, now)} · Issued {new Date(p.issued_at * 1000).toLocaleString()} · Expires {new Date(p.expires_at * 1000).toLocaleString()}</p>
  </>;
}

export function Announcements({ org, role }: { org: string; role?: Role }) {
  const manage = role === "owner" || role === "admin";
  const issuer = window.location.origin + "/" + org;
  const discovery = "/.well-known/openduty/keys?issuer=" + encodeURIComponent(issuer);
  const base = "/api/v1/public/" + org + "/broadcasts";
  const [after, setAfter] = useState(0);
  const [now, setNow] = useState(() => Date.now() / 1000);
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now() / 1000), 1000);
    return () => clearInterval(timer);
  }, []);
  const feed = useSWR<{ events: Envelope[]; next_after: number }>(base + "?after=" + after + "&limit=50", read, { refreshInterval: 30000 });
  const pins = useSWR<{ issuer: string; keys: Key[] }>(discovery, read, { refreshInterval: 30000 });
  const keys = !pins.error && pins.data?.issuer === issuer ? pins.data.keys.filter(k => k.issuer === issuer) : [];
  const [previous, setPrevious] = useState<Payload | null>();
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const [scheme, setScheme] = useState("eip712");
  const [published, setPublished] = useState<Envelope>();

  async function changeKey(path: string, body?: unknown) {
    setError(null);
    setBusy(true);
    try {
      await api("POST", "/broadcast-keys" + path, body, org);
      await pins.mutate();
    } catch (e) { setError(e); }
    finally { setBusy(false); }
  }

  return <Card className="my-6 space-y-3 p-4 text-sm wrap-anywhere">
    <h2 className="font-semibold">Signed announcements</h2>
    <p>Public across this organization. {role && <Link className="underline" href={"/announcements/?org=" + org}>Open public feed</Link>}</p>
    <a className="underline" href={discovery}>Discover keys for {issuer}</a>
    {pins.error && <p role="status">No key records available. Check the configured HTTPS origin or ask the owner to create a key.</p>}
    {role === "owner" && <details>
      <summary className="cursor-pointer">Manage signing keys</summary>
      <p>Distribute new pins independently. Rotation preserves historical verification.</p>
      {keys.map(k => <div className="my-3 space-y-1" key={k.key_id}>
        <KeyInfo k={k} />
        {active(k) && <Button disabled={busy} variant="secondary" onClick={() => {
          if (confirm("Retire " + k.key_id + " and create its replacement?")) changeKey("/" + k.key_id + "/rotate");
        }}>Rotate</Button>}
        {!k.revoked_at && <Button disabled={busy} variant="danger" onClick={() => {
          if (confirm("Permanently revoke " + k.key_id + "? All signatures including history will be rejected.")) changeKey("/" + k.key_id + "/revoke");
        }}>Revoke</Button>}
      </div>)}
      <form className="space-y-2" onSubmit={e => {
        e.preventDefault();
        changeKey("", { scheme, cosmos_prefix: new FormData(e.currentTarget).get("prefix") ?? undefined });
      }}>
        <Field label="Signing scheme">{id => <Select id={id} value={scheme} onChange={e => setScheme(e.target.value)}>
          <option value="eip712">EIP-712</option><option value="adr36">ADR-36</option>
        </Select>}</Field>
        {scheme === "adr36" && <Field label="Cosmos prefix">{id => <Input id={id} required name="prefix" pattern="[a-z][a-z0-9]{0,50}" />}</Field>}
        <Button disabled={busy || keys.some(k => active(k) && k.scheme === scheme)}>Create signing key</Button>
        {!!error && <ErrorNote error={error} />}
      </form>
    </details>}
    {manage && <Button disabled={!keys.some(active)} onClick={() => setPrevious(null)}>New announcement</Button>}
    {published && <p role="status">Published <a className="underline" href={base + "/" + published.payload.event_id}>{published.payload.event_id}</a></p>}
    {manage && previous !== undefined && <Composer {...{ org, issuer, previous, now }} keys={keys.filter(active)}
      close={() => setPrevious(undefined)} done={item => { setPublished(item); setPrevious(undefined); feed.mutate(); }} />}
    {feed.error ? <ErrorNote error={feed.error} /> : !feed.data ? <p>Loading announcements…</p> : <>
      {!feed.data.events.length && <p>No announcements on this page.</p>}
      {feed.data.events.map(item => {
        const p = item.payload;
        return <article className="space-y-2 border-t border-slate-400 py-3" key={p.event_id}>
          <Preview p={p} now={now} />
          <Signature item={item} path={base + "/" + encodeURIComponent(p.event_id)} signingKey={keys.find(k => k.key_id === item.key_id && k.issuer === p.issuer)} />
          {manage && p.issuer === issuer && p.event !== "resolved" && keys.some(active) &&
            <Button variant="secondary" onClick={() => setPrevious(p)}>Continue from #{p.sequence}</Button>}
        </article>;
      })}
      {!!after && <Button variant="secondary" onClick={() => setAfter(0)}>First page</Button>}
      {feed.data.events.length === 50 && <Button onClick={() => setAfter(feed.data!.next_after)}>Next page</Button>}
    </>}
  </Card>;
}

function Composer({ org, issuer, previous, keys, now, close, done }: {
  org: string; issuer: string; previous: Payload | null; keys: Key[]; now: number;
  close: () => void; done: (item: Envelope) => void;
}) {
  const [review, setReview] = useState<{ payload: Payload; key_id: string }>();
  const approval = useRef<HTMLInputElement>(null);
  const form = useRef<HTMLFormElement>(null);
  useEffect(() => {
    if (review) approval.current?.focus();
  }, [review]);
  const [approved, setApproved] = useState(false);
  const [error, setError] = useState<unknown>();
  const [busy, setBusy] = useState(false);
  const key = keys.find(k => k.key_id === review?.key_id);
  const ready = review && key && now >= review.payload.issued_at && now < review.payload.expires_at;

  async function preview(form: FormData) {
    setError(null);
    const field = (name: string) => String(form.get(name));
    const summary = field("summary");
    if (summary.trim() !== summary || /\p{Cc}/u.test(summary) || new TextEncoder().encode(summary).length > 1024) {
      setError("Use up to 1024 UTF-8 bytes without control characters or surrounding spaces.");
      return;
    }
    const issued = Math.floor(Date.now() / 1000);
    const status = field("status");
    try {
      setReview({ key_id: field("key"), payload: {
        schema: "openduty.incident.v1", issuer, event_id: crypto.randomUUID(),
        incident_id: previous?.incident_id ?? crypto.randomUUID(), sequence: (previous?.sequence ?? 0) + 1,
        network: field("network"), service: field("service"),
        event: status === "operational" ? "resolved" : previous ? "updated" : "opened",
        severity: field("severity"), status, summary, issued_at: issued,
        expires_at: issued + Number(field("minutes")) * 60, previous_event_hash: previous ? await hash(previous) : "",
      } });
    } catch { setError("Cannot prepare the announcement. Use a secure browser context."); }
  }

  async function publish() {
    if (!review || !ready || !approved || busy || Date.now() < review.payload.issued_at * 1000 || Date.now() >= review.payload.expires_at * 1000) return;
    setBusy(true);
    setError(null);
    try {
      const body = new Blob([canonical({ ...review, reviewed: true })], { type: "application/json" });
      done(await api<Envelope>("POST", "/broadcasts", body, org));
    } catch (e) { setError(e); setBusy(false); }
  }

  return <Modal open onClose={() => { if (!busy) close(); }} title="Public announcement">
    <p>Anyone can read this and public webhooks may deliver it. Never include private alerts, notes or credentials.</p>
    {!!error && <ErrorNote error={error} />}
    <form ref={form} hidden={!!review} className="space-y-3" onSubmit={e => { e.preventDefault(); preview(new FormData(e.currentTarget)); }}>
      <Field label="Signing key">{id => <Select id={id} name="key" required>
        {keys.map(k => <option key={k.key_id} value={k.key_id}>{k.scheme} · {k.key_id}</option>)}
      </Select>}</Field>
      <Field label="Public service slug">{id => <Input id={id} name="service" required readOnly={!!previous} defaultValue={previous?.service} pattern="[a-z0-9][a-z0-9\-]{0,62}" />}</Field>
      <Field label="Network" hint="eip155:1 or cosmos:cosmoshub-4">{id => <Input id={id} name="network" required readOnly={!!previous} defaultValue={previous?.network} pattern="eip155:[1-9][0-9]{0,31}|cosmos:[a-zA-Z0-9_\-]{1,32}" />}</Field>
      <Field label="Severity">{id => <Select id={id} name="severity">{["info","warning","error","critical"].map(s => <option key={s}>{s}</option>)}</Select>}</Field>
      <Field label="Status">{id => <Select id={id} name="status"><option>degraded</option><option>outage</option>{previous && <option value="operational">operational (resolve)</option>}</Select>}</Field>
      <Field label="Public summary">{id => <Textarea id={id} required name="summary" />}</Field>
      <Field label="Valid for (minutes)">{id => <Input id={id} name="minutes" required type="number" min={1} max={525600} defaultValue={60} />}</Field>
      <Button disabled={!keys.length}>Preview announcement</Button>
    </form>
    {review && <div className="space-y-3 wrap-anywhere">
      <Preview p={review.payload} now={now} />
      {key && <KeyInfo k={key} />}
      <code className="block">{canonical(review.payload)}</code>
      {!ready && <p role="alert">Key or time window unavailable. Edit and preview again.</p>}
      <label className="block"><input ref={approval} type="checkbox" checked={approved} onChange={e => setApproved(e.target.checked)} /> I approve this exact text and metadata for public release</label>
      <Button disabled={busy} variant="secondary" onClick={() => { setReview(undefined); setApproved(false); setError(null); requestAnimationFrame(() => form.current?.querySelector("textarea")?.focus()); }}>Edit</Button>
      <Button loading={busy} disabled={!ready || !approved} onClick={publish}>Sign and publish</Button>
    </div>}
  </Modal>;
}
