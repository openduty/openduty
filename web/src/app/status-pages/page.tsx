"use client";

import { ExternalLink, Globe, Lock, Plus, Trash2, Users } from "lucide-react";
import { useState } from "react";
import Link from "next/link";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Service, StatusPage, StatusSubscriber } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { timeAgo } from "@/lib/format";
import { Announcements } from "@/components/announcements";

const states = ["investigating", "identified", "monitoring", "resolved"] as const;
const stateTone = { investigating: "red", identified: "amber", monitoring: "blue", resolved: "green" } as const;

export default function StatusPages() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ status_pages: StatusPage[]; single_org_urls: boolean; subscribers_available: boolean }>("/status-pages", fetcher, { refreshInterval: 20000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ slug: "", title: "", audience: "public" });
  const [err, setErr] = useState<unknown>(null);
  const toast = useToast();

  // Every change goes through here so failures surface the server's message.
  async function run(method: string, path: string, body?: unknown, ok?: string) {
    try { await api(method, path, body); await mutate(); if (ok) toast(ok); return true; }
    catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); return false; }
  }

  return (
    <>
      <PageHeader title="Status pages" description="What your customers see. Component status is derived from your incidents; only the text you write in updates is public."
        actions={me.can.manage && <Button onClick={() => { setErr(null); setOpen(true); }}><Plus className="h-4 w-4" />New status page</Button>} />
      {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : data.status_pages.length === 0 ? (
        <Card><EmptyState icon={<Globe className="h-8 w-8" />} title="No status pages">Create one, add the services people care about, then publish it.</EmptyState></Card>
      ) : (
        <div className="space-y-6">
          {data.status_pages.map((p) => (
            <PageCard key={p.id} p={p} services={svc?.services ?? []} singleOrg={data.single_org_urls} subsAvailable={data.subscribers_available} canManage={me.can.manage} run={run} />
          ))}
        </div>
      )}
      <Announcements key={me.org_id} org={me.org_id} role={me.role} />
      <Modal open={open} onClose={() => setOpen(false)} title="New status page">
        <form className="space-y-4" onSubmit={async (e) => {
          e.preventDefault(); setErr(null);
          try { await api("POST", "/status-pages", { slug: f.slug, title: f.title, audience: f.audience }); setOpen(false); setF({ slug: "", title: "", audience: "public" }); mutate(); }
          catch (x) { setErr(x); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Title">{(id) => <Input id={id} required value={f.title} onChange={(e) => setF({ ...f, title: e.target.value })} placeholder="Acme Status" />}</Field>
          <Field label="Address" hint="Lowercase letters, digits and dashes. It starts unpublished.">{(id) => <Input id={id} required pattern="[a-z0-9\-]+" value={f.slug} onChange={(e) => setF({ ...f, slug: e.target.value })} placeholder="acme" />}</Field>
          <Field label="Who can read it" hint="Members-only pages need a signed-in member of this organization, and have no subscribers.">{(id) => (
            <Select id={id} value={f.audience} onChange={(e) => setF({ ...f, audience: e.target.value })}>
              <option value="public">Anyone with the link</option>
              <option value="members">Signed-in members of this organization</option>
            </Select>
          )}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit">Create</Button></div>
        </form>
      </Modal>
    </>
  );
}

type Run = (method: string, path: string, body?: unknown, ok?: string) => Promise<boolean>;

function PageCard({ p, services, singleOrg, subsAvailable, canManage, run }: { p: StatusPage; services: Service[]; singleOrg: boolean; subsAvailable: boolean; canManage: boolean; run: Run }) {
  const base = `/status-pages/${p.id}`;
  const url = singleOrg ? `${window.location.origin}/status/${p.slug}` : p.domains[0] ? `https://${p.domains[0].hostname}/` : null;
  const [comp, setComp] = useState({ service: "", name: "" });
  const [host, setHost] = useState("");
  const [post, setPost] = useState({ title: "", body: "", state: "investigating" as string, components: [] as string[] });
  const free = services.filter((s) => !p.components.some((c) => c.service_id === s.id));
  const svcName = (id: string) => services.find((s) => s.id === id)?.name ?? "a service";
  const pick = comp.service || free[0]?.id || "";
  const members = p.audience === "members";
  // Changing who can read a page is confirmed here, with what it will do spelled out.
  async function setAudience(to: "public" | "members") {
    if (to === p.audience) return;
    const subs = p.subscriptions.confirmed + p.subscriptions.pending;
    if (to === "members") {
      const msg = `Make "${p.title}" readable only by signed-in members (${p.audience_count > 0 ? p.audience_count : "all"} people in this organization)? Anonymous visitors, its custom domains and its public address stop working.` +
        (subs > 0 ? ` Its ${subs} subscriber${subs === 1 ? "" : "s"} will be removed and get no more updates.` : "");
      if (!confirm(msg)) return;
      await run("PATCH", base, { audience: "members", confirm_remove_subscribers: subs > 0 }, "Now members only");
    } else {
      if (!confirm(`Make "${p.title}" public? Anyone with the link will be able to read it${p.published ? ", right away" : " once it is published"}.`)) return;
      await run("PATCH", base, { audience: "public" }, "Now public");
    }
  }

  return (
    <Card>
      <CardHeader
        title={<span className="flex items-center gap-2">{p.title}<Badge tone={p.published ? "green" : "slate"}>{p.published ? "Published" : "Draft"}</Badge>{members && <Badge tone="blue"><Lock className="mr-1 inline h-3 w-3" aria-hidden />Members only</Badge>}</span>}
        subtitle={members ? <Link className="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-400" href={`/status-pages/view/?id=${p.id}`}>Open the members view</Link> : url ? <a className="inline-flex items-center gap-1 text-brand-700 hover:underline dark:text-brand-400" href={url} target="_blank" rel="noreferrer">{url}<ExternalLink className="h-3 w-3" aria-hidden /></a> : "Add a custom domain to get a public address."}
        action={canManage && (
          <div className="flex flex-wrap gap-2">
            <Select aria-label="Who can read this page" value={p.audience} onChange={(e) => setAudience(e.target.value as "public" | "members")}>
              <option value="public">Public</option>
              <option value="members">Members only</option>
            </Select>
            <Button variant="secondary" onClick={() => { const t = prompt("Page title", p.title); if (t?.trim()) run("PATCH", base, { title: t }); }}>Rename</Button>
            <Button variant="secondary" onClick={() => run("POST", `${base}/publish`, { published: !p.published }, p.published ? "Unpublished" : "Published")}>{p.published ? "Unpublish" : "Publish"}</Button>
            <Button variant="ghost" aria-label={`Delete ${p.title}`} onClick={() => { if (confirm(`Delete "${p.title}", its updates and domains? The public page disappears.`)) run("DELETE", base, undefined, "Deleted"); }}><Trash2 className="h-4 w-4" /></Button>
          </div>
        )}
      />
      <div className="grid gap-6 p-4 lg:grid-cols-2">
        <section aria-label="Components">
          <h3 className="mb-2 text-sm font-semibold">Components</h3>
          {p.components.length === 0 && <p className="text-sm text-slate-500">None yet. A page with no components shows nothing.</p>}
          <ul className="divide-y divide-slate-100 text-sm dark:divide-slate-800">
            {p.components.map((c) => (
              <li key={c.service_id} className="flex items-center justify-between py-2">
                <span>{c.display_name} <span className="text-slate-400">· {svcName(c.service_id)}</span></span>
                {canManage && <Button variant="ghost" aria-label={`Remove ${c.display_name}`} onClick={() => run("DELETE", `${base}/components/${c.service_id}`)}><Trash2 className="h-4 w-4" /></Button>}
              </li>
            ))}
          </ul>
          {canManage && free.length > 0 && (
            <form className="mt-3 flex gap-2" onSubmit={async (e) => { e.preventDefault(); const name = comp.name.trim() || svcName(pick); if (await run("POST", `${base}/components`, { service_id: pick, display_name: name, position: p.components.length })) setComp({ service: "", name: "" }); }}>
              <Select aria-label="Service" value={pick} onChange={(e) => setComp({ ...comp, service: e.target.value })}>{free.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>
              <Input aria-label="Public name" placeholder="Public name (optional)" value={comp.name} onChange={(e) => setComp({ ...comp, name: e.target.value })} />
              <Button type="submit" variant="secondary">Add</Button>
            </form>
          )}

          <h3 className="mb-2 mt-6 text-sm font-semibold">Custom domains</h3>
          <ul className="divide-y divide-slate-100 text-sm dark:divide-slate-800">
            {p.domains.map((d) => (
              <li key={d.hostname} className="flex items-center justify-between py-2">
                <span>{d.hostname} <Badge tone={d.cert_state === "issued" ? "green" : d.cert_state === "failed" ? "red" : "slate"}>certificate {d.cert_state}</Badge></span>
                {canManage && <Button variant="ghost" aria-label={`Remove ${d.hostname}`} onClick={() => run("DELETE", `${base}/domains/${d.hostname}`)}><Trash2 className="h-4 w-4" /></Button>}
              </li>
            ))}
          </ul>
          {canManage && (
            <form className="mt-3 flex gap-2" onSubmit={async (e) => { e.preventDefault(); if (await run("POST", `${base}/domains`, { hostname: host })) setHost(""); }}>
              <Input aria-label="Hostname" required placeholder="status.example.com" value={host} onChange={(e) => setHost(e.target.value)} />
              <Button type="submit" variant="secondary">Add</Button>
            </form>
          )}
          <p className="mt-2 text-xs text-slate-500">Point the hostname at this server and terminate TLS in front of it. The certificate state is informational.</p>

          {members ? (
            <p className="mt-6 text-xs text-slate-500"><Lock className="mr-1 inline h-3 w-3" aria-hidden />Members-only pages have no subscribers. {p.audience_count} {p.audience_count === 1 ? "person" : "people"} in this organization can read it, signed in.</p>
          ) : (
            <>
              <Subscribers p={p} base={base} available={subsAvailable} canManage={canManage} run={run} />
              <Embed url={url} published={p.published} title={p.title} components={p.components.map((c) => c.display_name)} />
            </>
          )}
        </section>

        <section aria-label="Updates">
          <h3 className="mb-2 text-sm font-semibold">Updates</h3>
          <p className="mb-2 text-xs text-slate-500">{members ? "Everything written here is visible to every signed-in member once the page is published." : "Everything written here is public once the page is published."} Credentials are removed automatically, but do not rely on that.</p>
          <form className="mb-4 space-y-2" onSubmit={async (e) => { e.preventDefault(); if (await run("POST", `${base}/posts`, post, "Update posted")) setPost({ title: "", body: "", state: "investigating", components: [] }); }}>
            {!members && p.components.length > 0 && (
              <fieldset className="space-y-1 text-sm">
                <legend className="font-medium">Affected components</legend>
                <p className="text-xs text-slate-500">Leave unchecked for a page-wide announcement.</p>
                {p.components.map((c) => (
                  <label key={c.key} className="flex items-center gap-2">
                    <input type="checkbox" checked={post.components.includes(c.key)} onChange={(e) => setPost({ ...post, components: e.target.checked ? [...post.components, c.key] : post.components.filter((key) => key !== c.key) })} />
                    {c.display_name}
                  </label>
                ))}
              </fieldset>
            )}
            <Input aria-label="Update title" required placeholder="Elevated errors on checkout" value={post.title} onChange={(e) => setPost({ ...post, title: e.target.value })} />
            <Textarea aria-label="Update details" rows={2} placeholder="What customers should know" value={post.body} onChange={(e) => setPost({ ...post, body: e.target.value })} />
            <div className="flex gap-2">
              <Select aria-label="Update state" value={post.state} onChange={(e) => setPost({ ...post, state: e.target.value })}>{states.map((s) => <option key={s} value={s}>{s}</option>)}</Select>
              <Button type="submit">Post update</Button>
            </div>
          </form>
          <ul className="space-y-3">
            {p.posts.map((x) => (
              <li key={x.id} className="rounded-lg border border-slate-200 p-3 text-sm dark:border-slate-800">
                <div className="flex items-start justify-between gap-2">
                  <div><div className="font-medium">{x.title}</div><div className="text-xs text-slate-500">{timeAgo(x.started_at)}</div></div>
                  <Badge tone={stateTone[x.state]}>{x.state}</Badge>
                </div>
                {x.components?.length > 0 && <p className="mt-1 text-xs text-slate-500">{scope(p, x.components)}</p>}
                {canManage && !members && p.published && x.failed > 0 && (
                  <Button variant="secondary" onClick={() => {
                    if (confirm("Retry failed deliveries of this stage’s original message? SMS charges may apply.")) run("POST", `${base}/posts/${x.id}/retry`, undefined, "Retries queued");
                  }}>Retry failed deliveries ({x.failed})</Button>
                )}
                {x.body && <p className="mt-1 whitespace-pre-wrap text-slate-600 dark:text-slate-300">{x.body}</p>}
                <div className="mt-2 flex gap-2">
                  <Select aria-label={`State of ${x.title}`} value={x.state} onChange={(e) => run("PATCH", `${base}/posts/${x.id}`, { state: e.target.value })}>{states.map((s) => <option key={s} value={s}>{s}</option>)}</Select>
                  <Button variant="ghost" aria-label={`Delete update ${x.title}`} onClick={() => { if (confirm("Delete this update?")) run("DELETE", `${base}/posts/${x.id}`); }}><Trash2 className="h-4 w-4" /></Button>
                </div>
              </li>
            ))}
          </ul>
        </section>
      </div>
    </Card>
  );
}

function scope(p: StatusPage, keys: string[]) {
  return keys?.length ? keys.map((key) => p.components.find((c) => c.key === key)?.display_name ?? "Removed component").join(", ") : "All updates";
}

function Subscribers({ p, base, available, canManage, run }: { p: StatusPage; base: string; available: boolean; canManage: boolean; run: Run }) {
  const [open, setOpen] = useState(false);
  const s = p.subscriptions;
  return (
    <>
      <h3 className="mb-2 mt-6 text-sm font-semibold">Subscribers</h3>
      {!available && (
        <p role="note" className="mb-2 rounded-lg border border-amber-300 bg-amber-50 p-2 text-xs text-amber-900 dark:border-amber-700 dark:bg-amber-950 dark:text-amber-200">
          Subscriptions are switched off on this server. Set <code>OPENDUTY_SIGNING_SECRET</code> on the core and notify services to turn them on.
        </p>
      )}
      <div className="space-y-2 text-sm">
        <label className="flex items-center gap-2">
          <input type="checkbox" disabled={!canManage} checked={s.email} onChange={(e) => run("PUT", `${base}/subscriptions`, { email: e.target.checked }, e.target.checked ? "Email subscriptions on" : "Email subscriptions off")} />
          Let customers subscribe by email
        </label>
        <label className="flex items-center gap-2">
          <input type="checkbox" disabled={!canManage} checked={s.sms} onChange={(e) => run("PUT", `${base}/subscriptions`, { sms: e.target.checked }, e.target.checked ? "Text message subscriptions on" : "Text message subscriptions off")} />
          Let customers subscribe by text message <span className="text-xs text-slate-500">(each confirmation and update costs an SMS)</span>
        </label>
        {(["webhook", "slack"] as const).map((channel) => (
          <label key={channel} className="flex items-center gap-2">
            <input type="checkbox" disabled={!canManage} checked={s[channel]} onChange={(e) => run("PUT", `${base}/subscriptions`, { [channel]: e.target.checked })} />
            Let customers subscribe by {channel === "webhook" ? "HTTPS webhook" : "Slack incoming webhook"}
          </label>
        ))}
      </div>
      <div className="mt-2 flex items-center justify-between text-xs text-slate-500">
        <span>{s.confirmed} confirmed · {s.pending} waiting for confirmation</span>
        {canManage && <Button variant="secondary" onClick={() => setOpen(true)}><Users className="h-4 w-4" />View subscribers</Button>}
      </div>
      <p className="mt-1 text-xs text-slate-500">Confirmed subscribers are told when you post an update and when you change its stage.</p>
      {open && <SubscriberList p={p} base={base} onClose={() => setOpen(false)} run={run} />}
    </>
  );
}

const PAGE = 50;

function SubscriberList({ p, base, onClose, run }: { p: StatusPage; base: string; onClose: () => void; run: Run }) {
  const [offset, setOffset] = useState(0);
  const { data, error, mutate } = useSWR<{ subscribers: StatusSubscriber[] }>(`${base}/subscribers?limit=${PAGE}&offset=${offset}`, fetcher);
  const total = p.subscriptions.confirmed + p.subscriptions.pending;
  return (
    <Modal open onClose={onClose} title={`Subscribers to ${p.title}`}>
      {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : data.subscribers.length === 0 ? (
        <p className="text-sm text-slate-500">Nobody has subscribed yet.</p>
      ) : (
        <ul className="divide-y divide-slate-100 text-sm dark:divide-slate-800">
          {data.subscribers.map((x) => (
            <li key={x.id} className="flex items-center justify-between gap-2 py-2">
              <span className="min-w-0 truncate">{x.address} <span className="text-slate-400">· {x.channel === "sms" ? "text" : x.channel} · {scope(p, x.components)}</span></span>
              <span className="flex shrink-0 items-center gap-2">
                <Badge tone={x.confirmed_at ? "green" : "slate"}>{x.confirmed_at ? "confirmed" : "waiting"}</Badge>
                <Button variant="ghost" aria-label={`Remove ${x.address}`} onClick={async () => { if (confirm(`Remove ${x.address}? They stop receiving updates, and can subscribe again.`) && await run("DELETE", `${base}/subscribers/${x.id}`, undefined, "Removed")) mutate(); }}><Trash2 className="h-4 w-4" /></Button>
              </span>
            </li>
          ))}
        </ul>
      )}
      <div className="mt-3 flex items-center justify-between text-xs text-slate-500">
        <span>{total} in total</span>
        <span className="flex gap-2">
          <Button variant="secondary" disabled={offset === 0} onClick={() => setOffset(Math.max(0, offset - PAGE))}>Previous</Button>
          <Button variant="secondary" disabled={!data || data.subscribers.length < PAGE} onClick={() => setOffset(offset + PAGE)}>Next</Button>
        </span>
      </div>
    </Modal>
  );
}

// Badges for a README and a widget for a site. They show only what the public page shows.
function Embed({ url, published, title, components }: { url: string | null; published: boolean; title: string; components: string[] }) {
  const [comp, setComp] = useState("");
  if (!url) return null;
  const root = url.replace(/\/$/, "");
  const q = comp ? `?component=${encodeURIComponent(comp)}` : "";
  const snippets = [
    { label: "Badge for a README (Markdown)", text: `[![${title} status](${root}/badge.svg${q})](${url})` },
    { label: "Badge for a web page (HTML)", text: `<a href="${url}"><img src="${root}/badge.svg${q}" alt="${title} status"></a>` },
    { label: "90-day uptime badge (Markdown)", text: `![${title} uptime](${root}/uptime.svg${q})` },
    { label: "Widget (adds a small status pill where you paste it)", text: `<script src="${root}/widget.js" async></script>` },
  ];
  return (
    <>
      <h3 className="mb-2 mt-6 text-sm font-semibold">Badges and widget</h3>
      {!published && <p role="note" className="mb-2 text-xs text-slate-500">Nothing is served until this page is published.</p>}
      <p className="mb-2 text-xs text-slate-500">They show only what the public page shows. Add <code>?label=…</code> to rename a badge or <code>&amp;style=flat-square</code> to flatten it.</p>
      {components.length > 0 && (
        <Field label="Show" hint="The whole page, or one component.">
          {(id) => <Select id={id} value={comp} onChange={(e) => setComp(e.target.value)}><option value="">The whole page</option>{components.map((c) => <option key={c} value={c}>{c}</option>)}</Select>}
        </Field>
      )}
      <div className="mt-2 space-y-2">
        {snippets.map((x) => (
          <Field key={x.label} label={x.label}>
            {(id) => <Input id={id} readOnly className="font-mono text-xs" value={x.text} onFocus={(e) => e.currentTarget.select()} />}
          </Field>
        ))}
      </div>
    </>
  );
}
