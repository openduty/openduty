"use client";

import useSWR from "swr";
import { Badge, Card, ErrorNote, PageHeader, Spinner, DataTable } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { Member } from "@/lib/api";

export default function Team() {
  const { data, error } = useSWR<{ members: Member[] }>("/members", fetcher);
  return (
    <>
      <PageHeader title="Team" description="People in this organization and their role." />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : (
          <DataTable rows={data.members} rowKey={(m) => m.id} columns={[
            { header: "Name", className: "font-medium", sort: (m) => m.name, cell: (m) => m.name || "—" },
            { header: "Email", className: "text-slate-600 dark:text-slate-300", sort: (m) => m.email, cell: (m) => m.email },
            { header: "Role", sort: (m) => m.role, cell: (m) => <Badge tone={m.role === "owner" ? "violet" : "slate"}>{m.role}</Badge> },
          ]} />
        )}
      </Card>
    </>
  );
}
