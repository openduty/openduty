"use client";

import useSWR from "swr";
import { Badge, Button, Card, CopyField, Input, Field, ErrorNote, PageHeader, Select, Spinner, DataTable, useToast } from "@/components/ui";
import { useState } from "react";
import { api, downloadExport, fetcher } from "@/lib/api";
import type { Member, Role } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const roles: Role[] = ["owner", "admin", "responder", "viewer"];

export default function Team() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<{ members: Member[] }>("/members", fetcher);
  const manage = me.can.manage;
  const { data: pending, mutate: reloadInvites } = useSWR<{ invites: { id: string; email: string; role: Role; state: string }[] }>(manage ? "/members/invites" : null, fetcher);
  const [invite, setInvite] = useState("");
  // Administrators cannot touch owners, and cannot make new ones.
  const isOwner = me.role === "owner";

  async function act(fn: () => Promise<unknown>, ok: string) {
    try {
      await fn();
      toast(ok);
      await mutate();
    } catch (x) {
      toast(x instanceof Error ? x.message : "Failed", "err");
    }
  }

  return (
    <>
      <PageHeader title="Team" description="People in this organization and their role." />
      {manage && <Card>
        <form method="post" className="space-y-3 p-4" onChange={() => setInvite("")} onSubmit={async e => {
          e.preventDefault();
          setInvite("");
          try {
            const send_email = (e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "email";
            const result = await api<{ url?: string }>("POST", "/members/invites", { ...Object.fromEntries(new FormData(e.currentTarget)), send_email });
            if (result.url) setInvite(result.url);
            else toast("Invitation queued");
            reloadInvites();
          } catch (x) { toast(x instanceof Error ? x.message : "Could not invite member", "err"); }
        }}>
          <h2 className="font-semibold">Invite member</h2>
          <div className="flex flex-wrap items-end gap-3">
            <Field label="Email">{id => <Input name="email" id={id} type="email" required />}</Field>
            <Field label="Role">{id => <Select id={id} name="role" defaultValue="responder">{roles.filter(r => r !== "owner").map(r => <option key={r}>{r}</option>)}</Select>}</Field>
            <Button type="submit" variant="secondary">Create invite link</Button>
            <Button type="submit" value="email">Email invitation</Button>
          </div>
          {invite && <>
            <p className="text-sm">Share privately with the invited person. This single-use link expires in 48 hours and replaces any earlier invitation for this address.</p>
            <CopyField value={invite} />
          </>}
        </form>
        {pending?.invites.map(item => (
          <div className="flex flex-wrap items-center gap-2 px-4 pb-3 text-sm" key={item.id}>
            <span>{item.email} · {item.role} · {item.state}</span>
            <Button variant="ghost" size="sm" onClick={() => act(async () => {
              await api("DELETE", `/member-invites/${item.id}`);
              setInvite(""); await reloadInvites();
            }, "Invitation revoked")}>Revoke invitation</Button>
          </div>
        ))}
      </Card>}
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : (
          <DataTable rows={data.members} rowKey={(m) => m.id} columns={[
            { header: "Name", className: "font-medium", sort: (m) => m.name, cell: (m) => m.name || "—" },
            { header: "Email", className: "text-slate-600 dark:text-slate-300", sort: (m) => m.email, cell: (m) => m.email },
            {
              header: "Role", sort: (m) => m.role,
              cell: (m) => manage && m.id !== me.user.id && (isOwner || m.role !== "owner") ? (
                <Select aria-label={`Role of ${m.email}`} value={m.role} onChange={(e) => void act(() => api("PATCH", `/members/${m.id}`, { role: e.target.value }), "Role changed")}>
                  {roles.filter((r) => isOwner || r !== "owner").map((r) => <option key={r} value={r}>{r}</option>)}
                </Select>
              ) : <Badge tone={m.role === "owner" ? "violet" : "slate"}>{m.role}</Badge>,
            },
            ...(manage ? [
              { header: "Two-factor", sort: (m: Member) => (m.two_factor ? 1 : 0), cell: (m: Member) => m.two_factor ? <Badge tone="green">On</Badge> : <span className="text-slate-400">Off</span> },
              {
                header: "", cell: (m: Member) => m.id === me.user.id || (!isOwner && m.role === "owner") ? null : (
                  <div className="flex justify-end gap-2">
                    {m.two_factor && <Button size="sm" variant="secondary" onClick={() => { if (confirm(`Turn off two-factor for ${m.email}? They will sign in with just their password until they set it up again.`)) void act(() => api("DELETE", `/members/${m.id}/two-factor`), "Two-factor turned off"); }}>Reset 2FA</Button>}
                    <Button size="sm" variant="danger" onClick={() => { if (confirm(`Remove ${m.email} from this organization?`)) void act(() => api("DELETE", `/members/${m.id}`), "Member removed"); }}>Remove</Button>
                  </div>
                ),
              },
            ] : []),
          ]} />
        )}
      </Card>
      {manage && <ExportCard />}
    </>
  );
}

// Everything in the organization as a file, so nobody is locked in. Credentials are never in it (see guides/export.md).
function ExportCard() {
  const toast = useToast();
  const [busy, setBusy] = useState<"json" | "csv" | null>(null);
  async function run(format: "json" | "csv") {
    setBusy(format);
    try { toast(`Downloaded ${await downloadExport(format)}`); } catch (x) { toast(x instanceof Error ? x.message : "Export failed", "err"); } finally { setBusy(null); }
  }
  return (
    <Card className="mt-6">
      <div className="space-y-3 p-4 text-sm">
        <h2 className="font-medium">Export your data</h2>
        <p className="text-slate-600 dark:text-slate-400">
          Services, escalation policies, schedules, rules, checks, status pages, incidents with their timelines, the audit log and the team, as one file. Sign-in credentials, tokens and secrets are never included, and neither are people&apos;s contact methods. The export is recorded in the audit log.
        </p>
        <div className="flex gap-2">
          <Button size="sm" onClick={() => void run("json")} loading={busy === "json"} disabled={busy !== null}>Download JSON</Button>
          <Button size="sm" variant="secondary" onClick={() => void run("csv")} loading={busy === "csv"} disabled={busy !== null}>Download CSV (zip)</Button>
        </div>
      </div>
    </Card>
  );
}
