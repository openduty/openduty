"use client";

import { ArrowLeft, Lock } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense } from "react";
import useSWR from "swr";
import { Badge, Card, CardHeader, ErrorNote, PageHeader, Spinner } from "@/components/ui";
import { fetcher } from "@/lib/api";
import { fullTime } from "@/lib/format";

type Day = "operational" | "degraded" | "major_outage";
type View = {
  audience: "public" | "members"; published: boolean; preview: boolean; slug: string;
  page: {
    title: string; overall: string;
    components: { name: string; status: string; days?: Day[] }[];
    posts: { title: string; body: string; state: string; started_at: string }[];
    maintenance?: { component: string; starts_at: string; ends_at: string; note?: string; active: boolean }[];
  };
};

const tone = { operational: "green", degraded: "amber", major_outage: "red", maintenance: "blue" } as const;
const label = { operational: "Operational", degraded: "Degraded", major_outage: "Major outage", maintenance: "Under maintenance" } as const;
const bar = { operational: "bg-emerald-500", degraded: "bg-amber-500", major_outage: "bg-red-500" } as const;

function Status({ s }: { s: string }) {
  const k = (s in tone ? s : "operational") as keyof typeof tone;
  return <Badge tone={tone[k]}>{label[k]}</Badge>;
}

// The signed-in view of a status page: what visitors would see, read with your session. It is how
// members read a members-only page, since a plain link cannot carry the session.
function View() {
  const id = useSearchParams().get("id") ?? "";
  const { data, error } = useSWR<View>(id ? `/status-pages/${id}/view` : null, fetcher, { refreshInterval: 30000 });
  if (!id) return <ErrorNote error="No status page selected." />;
  if (error) return <ErrorNote error={error} />;
  if (!data) return <Spinner />;
  const p = data.page;
  return (
    <>
      <Link href="/status-pages/" className="mb-3 inline-flex items-center gap-1 text-sm text-slate-500 hover:underline"><ArrowLeft className="h-4 w-4" aria-hidden />Status pages</Link>
      <PageHeader title={p.title} description={data.audience === "members" ? "Visible to signed-in members of this organization only." : "A preview of the public page."}
        actions={<span className="flex items-center gap-2">{data.audience === "members" && <Badge tone="slate"><Lock className="mr-1 inline h-3 w-3" aria-hidden />Members only</Badge>}{data.preview && <Badge tone="amber">{data.published ? "Preview" : "Draft preview"}</Badge>}<Status s={p.overall} /></span>} />
      <div className="space-y-6">
        <Card>
          <CardHeader title="Components" />
          <ul className="divide-y divide-slate-100 px-4 dark:divide-slate-800">
            {(p.components ?? []).map((c) => (
              <li key={c.name} className="py-3">
                <div className="flex items-center justify-between"><span>{c.name}</span><Status s={c.status} /></div>
                {c.days && c.days.length > 0 && (
                  <div className="mt-2 flex h-6 gap-px" role="img" aria-label={`${c.name}: last ${c.days.length} days, ${c.days.filter((d) => d !== "operational").length} with an incident`}>
                    {c.days.map((d, i) => <i key={i} className={`flex-1 rounded-sm ${bar[d]}`} />)}
                  </div>
                )}
              </li>
            ))}
            {(p.components ?? []).length === 0 && <li className="py-3 text-sm text-slate-500">No components yet.</li>}
          </ul>
        </Card>
        {(p.maintenance ?? []).length > 0 && (
          <Card>
            <CardHeader title="Planned maintenance" />
            <ul className="divide-y divide-slate-100 px-4 text-sm dark:divide-slate-800">
              {p.maintenance!.map((m, i) => (
                <li key={i} className="flex items-center justify-between py-2"><span>{m.component}{m.note ? `: ${m.note}` : ""}</span><span className="text-slate-500">{m.active ? "now until " : `${fullTime(m.starts_at)} to `}{fullTime(m.ends_at)}</span></li>
              ))}
            </ul>
          </Card>
        )}
        {(p.posts ?? []).length > 0 && (
          <Card>
            <CardHeader title="Recent updates" />
            <ul className="divide-y divide-slate-100 px-4 dark:divide-slate-800">
              {p.posts.map((x, i) => (
                <li key={i} className="py-3"><div className="font-medium">{x.title} <span className="text-xs text-slate-500">({x.state}, {fullTime(x.started_at)})</span></div>{x.body && <p className="mt-1 whitespace-pre-wrap text-sm text-slate-600 dark:text-slate-300">{x.body}</p>}</li>
              ))}
            </ul>
          </Card>
        )}
      </div>
    </>
  );
}

export default function Page() {
  return <Suspense><View /></Suspense>;
}
