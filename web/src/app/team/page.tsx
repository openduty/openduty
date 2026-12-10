"use client";

import useSWR from "swr";
import { Badge, Button, Card, ErrorNote, PageHeader, Select, Spinner, DataTable, useToast } from "@/components/ui";
import { api, fetcher } from "@/lib/api";
import type { Member, Role } from "@/lib/api";
import { useAuth } from "@/lib/auth";

const roles: Role[] = ["owner", "admin", "responder", "viewer"];

export default function Team() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, error, mutate } = useSWR<{ members: Member[] }>("/members", fetcher);
  const manage = me.can.manage;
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
    </>
  );
}
