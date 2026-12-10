"use client";

import { ExternalLink, Globe, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, CardHeader, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Service, StatusPage } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { timeAgo } from "@/lib/format";

const states = ["investigating", "identified", "monitoring", "resolved"] as const;
const stateTone = { investigating: "red", identified: "amber", monitoring: "blue", resolved: "green" } as const;

export default function StatusPages() {
  const { me } = useAuth();
  const { data, error, mutate } = useSWR<{ status_pages: StatusPage[]; single_org_urls: boolean }>("/status-pages", fetcher, { refreshInterval: 20000 });
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const [open, setOpen] = useState(false);
  const [f, setF] = useState({ slug: "", title: "" });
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
            <PageCard key={p.id} p={p} services={svc?.services ?? []} singleOrg={data.single_org_urls} canManage={me.can.manage} run={run} />
          ))}
        </div>
      )}
      <Modal open={open} onClose={() => setOpen(false)} title="New status page">
        <form className="space-y-4" onSubmit={async (e) => {
          e.preventDefault(); setErr(null);
          try { await api("POST", "/status-pages", { slug: f.slug, title: f.title }); setOpen(false); setF({ slug: "", title: "" }); mutate(); }
          catch (x) { setErr(x); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Title">{(id) => <Input id={id} required value={f.title} onChange={(e) => setF({ ...f, title: e.target.value })} placeholder="Acme Status" />}</Field>
          <Field label="Address" hint="Lowercase letters, digits and dashes. It starts unpublished.">{(id) => <Input id={id} required pattern="[a-z0-9\-]+" value={f.slug} onChange={(e) => setF({ ...f, slug: e.target.value })} placeholder="acme" />}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit">Create</Button></div>
        </form>
      </Modal>
    </>
  );
}

type Run = (method: string, path: string, body?: unknown, ok?: string) => Promise<boolean>;

function PageCard({ p, services, singleOrg, canManage, run }: { p: StatusPage; services: Service[]; singleOrg: boolean; canManage: boolean; run: Run }) {
  const base = `/status-pages/${p.id}`;
  const url = singleOrg ? `${window.location.origin}/status/${p.slug}` : p.domains[0] ? `https://${p.domains[0].hostname}/` : null;
  const [comp, setComp] = useState({ service: "", name: "" });
  const [host, setHost] = useState("");
  const [post, setPost] = useState({ title: "", body: "", state: "investigating" as string });
  const free = services.filter((s) => !p.components.some((c) => c.service_id === s.id));
  const svcName = (id: string) => services.find((s) => s.id === id)?.name ?? "a service";
  const pick = comp.service || free[0]?.id || "";

  return (
    <Card>
      <CardHeader
        title={<span className="flex items-center gap-2">{p.title}<Badge tone={p.published ? "green" : "slate"}>{p.published ? "Published" : "Draft"}</Badge></span>}
        subtitle={url ? <a className="inline-flex items-center gap-1 text-brand-600 hover:underline" href={url} target="_blank" rel="noreferrer">{url}<ExternalLink className="h-3 w-3" aria-hidden /></a> : "Add a custom domain to get a public address."}
        action={canManage && (
          <div className="flex gap-2">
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
        </section>

        <section aria-label="Updates">
          <h3 className="mb-2 text-sm font-semibold">Updates</h3>
          <p className="mb-2 text-xs text-slate-500">Everything written here is public once the page is published. Credentials are removed automatically, but do not rely on that.</p>
          <form className="mb-4 space-y-2" onSubmit={async (e) => { e.preventDefault(); if (await run("POST", `${base}/posts`, post, "Update posted")) setPost({ title: "", body: "", state: "investigating" }); }}>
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
