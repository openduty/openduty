"use client";

import useSWR from "swr";
import { Badge, Card, ErrorNote, PageHeader, Spinner, Table, Td } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { Member } from "@/lib/api";

export default function Team() {
  const { data, error } = useSWR<{ members: Member[] }>("/members", fetcher);
  return (
    <>
      <PageHeader title="Team" description="People in this organization and their role." />
      <Card>
        {error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : (
          <Table head={["Name", "Email", "Role"]}>
            {data.members.map((m) => (
              <tr key={m.id}><Td className="font-medium">{m.name || "—"}</Td><Td className="text-slate-600 dark:text-slate-300">{m.email}</Td><Td><Badge tone={m.role === "owner" ? "violet" : "slate"}>{m.role}</Badge></Td></tr>
            ))}
          </Table>
        )}
      </Card>
    </>
  );
}
