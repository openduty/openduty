"use client";

import useSWR from "swr";
import { Card, EmptyState, ErrorNote, PageHeader, Spinner, Table, Td } from "@/components/ui";
import { fetcher } from "@/lib/api";
import type { AuditEntry } from "@/lib/api";
import { useAuth } from "@/lib/auth";
import { fullTime } from "@/lib/format";

export default function Audit() {
  const { me } = useAuth();
  const { data, error } = useSWR<{ entries: AuditEntry[] }>(me.can.manage ? "/audit" : null, fetcher);
  return (
    <>
      <PageHeader title="Audit log" description="Who changed what, newest first." />
      <Card>
        {!me.can.manage ? <EmptyState title="Admins only">Your role cannot view the audit log.</EmptyState>
          : error ? <div className="p-4"><ErrorNote error={error} /></div> : !data ? <Spinner /> : data.entries.length === 0 ? <EmptyState title="Nothing recorded yet" /> : (
          <Table head={["When", "Actor", "Action", "Subject"]}>
            {data.entries.map((e, i) => (
              <tr key={i}><Td className="whitespace-nowrap text-slate-500">{fullTime(e.ts)}</Td><Td className="font-mono text-xs">{e.actor}</Td><Td>{e.action}</Td><Td className="font-mono text-xs">{e.subject}</Td></tr>
            ))}
          </Table>
        )}
      </Card>
    </>
  );
}
