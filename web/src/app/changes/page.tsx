"use client";

import { ExternalLink, GitCommitHorizontal, Plus, Trash2 } from "lucide-react";
import { useState } from "react";
import useSWR from "swr";
import { Badge, Button, Card, DataTable, EmptyState, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { ChangeEvent, Service } from "@/lib/api";
import { kindLabel } from "@/lib/changes";
import { useAuth } from "@/lib/auth";
import { fullTime, timeAgo } from "@/lib/format";

const blank = { service: "", title: "", kind: "deploy", url: "" };

export default function Changes() {
  const { me } = useAuth();
  const toast = useToast();
  const [service, setService] = useState("");
  const [open, setOpen] = useState(false);
  const [f, setF] = useState(blank);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);
  const { data: ret, mutate: mutateRet } = useSWR<{ change_retention_days: number }>("/org/retention", fetcher);
  const [days, setDays] = useState("");
  const { data: svc } = useSWR<{ services: Service[] }>("/services", fetcher);
  const { data, error, mutate } = useSWR<{ changes: ChangeEvent[] }>(`/changes?limit=200${service ? `&service=${service}` : ""}`, fetcher, { refreshInterval: 30000 });

  async function add(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true);
    setErr(null);
    try {
      await api("POST", "/changes/manual", { service_id: f.service || svc?.services[0]?.id, title: f.title, kind: f.kind, url: f.url });
      setOpen(false);
      setF(blank);
      mutate();
    } catch (x) {
      setErr(x);
    } finally {
      setBusy(false);
    }
  }
  async function remove(c: ChangeEvent) {
    if (!confirm(`Delete "${c.title}"? It disappears from incident timelines that would show it.`)) return;
    try { await api("DELETE", `/changes/${c.id}`); mutate(); } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }
  async function saveRetention(e: React.FormEvent) {
    e.preventDefault();
    try {
      await api("PATCH", "/org/retention", { change_retention_days: Number(days) });
      toast("Retention saved");
      setDays("");
      mutateRet();
    } catch (x) { toast(x instanceof Error ? x.message : "Failed", "err"); }
  }

  return (
    <>
      <PageHeader title="Changes" description="Deploys, config changes and flag flips posted by your tools. They never page anyone. They show on an incident that opens soon after."
        actions={me.can.manage && <Button onClick={() => { setErr(null); setOpen(true); }}><Plus className="h-4 w-4" />Add change</Button>} />
      <div className="mb-4 max-w-xs">
        <Field label="Service">{(id) => (
          <Select id={id} value={service} onChange={(e) => setService(e.target.value)}>
            <option value="">All services</option>
            {(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
          </Select>
        )}</Field>
      </div>
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.changes.length === 0 ? (
          <EmptyState title="No changes recorded" icon={<GitCommitHorizontal className="h-6 w-6" />}>
            Post one from your deploy pipeline with <span className="font-mono text-xs">POST /api/v1/changes</span> and a service token, or add one by hand. See the changes guide.
          </EmptyState>
        ) : (
          <DataTable rows={data.changes} rowKey={(c) => c.id} columns={[
            { header: "When", sort: (c) => c.time, cell: (c) => <span title={fullTime(c.time)}>{timeAgo(c.time)}</span> },
            { header: "Change", sort: (c) => c.title, cell: (c) => (
              <div className="min-w-0">
                <p className="font-medium">{c.title}</p>
                {c.url && <a href={c.url} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 text-xs text-brand-700 hover:underline dark:text-brand-400">Open<ExternalLink className="h-3 w-3" aria-hidden /></a>}
              </div>
            ) },
            { header: "Type", sort: (c) => c.kind, cell: (c) => <Badge>{kindLabel[c.kind] ?? c.kind}</Badge> },
            { header: "Service", sort: (c) => c.service_name, cell: (c) => c.service_name },
            { header: "By", sort: (c) => c.actor, cell: (c) => c.actor || <span className="text-slate-400">—</span> },
            { header: "", className: "text-right", cell: (c) => me.can.manage && <Button variant="ghost" size="sm" aria-label={`Delete ${c.title}`} onClick={() => remove(c)}><Trash2 className="h-4 w-4" /></Button> },
          ]} />
        )}
      </Card>
      {me.can.manage && ret && (
        <form className="mt-4 flex flex-wrap items-end gap-3" onSubmit={saveRetention}>
          <Field label="Keep changes for (days)" hint={`Older changes are deleted once a day. Now ${ret.change_retention_days} days.`}>{(id) => <Input id={id} type="number" min={1} max={3650} required className="w-28" value={days} placeholder={String(ret.change_retention_days)} onChange={(e) => setDays(e.target.value)} />}</Field>
          <Button type="submit" variant="secondary" disabled={days === ""}>Save</Button>
        </form>
      )}
      <Modal open={open} onClose={() => setOpen(false)} title="Add change">
        <form className="space-y-4" onSubmit={add}>
          {err ? <ErrorNote error={err} /> : null}
          <Field label="Service">{(id) => <Select id={id} value={f.service || svc?.services[0]?.id || ""} onChange={(e) => setF({ ...f, service: e.target.value })}>{(svc?.services ?? []).map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
          <Field label="What changed">{(id) => <Input id={id} required maxLength={200} value={f.title} onChange={(e) => setF({ ...f, title: e.target.value })} placeholder="Rolled back checkout to v41" />}</Field>
          <Field label="Type">{(id) => <Select id={id} value={f.kind} onChange={(e) => setF({ ...f, kind: e.target.value })}>{Object.entries(kindLabel).map(([k, l]) => <option key={k} value={k}>{l}</option>)}</Select>}</Field>
          <Field label="Link (optional)">{(id) => <Input id={id} type="url" maxLength={500} value={f.url} onChange={(e) => setF({ ...f, url: e.target.value })} placeholder="https://…" />}</Field>
          <div className="flex justify-end gap-2"><Button type="button" variant="ghost" onClick={() => setOpen(false)}>Cancel</Button><Button type="submit" loading={busy}>Add</Button></div>
        </form>
      </Modal>
    </>
  );
}
