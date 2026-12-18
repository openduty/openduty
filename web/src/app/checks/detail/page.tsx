"use client";

import clsx from "clsx";
import { ArrowLeft } from "lucide-react";
import Link from "next/link";
import { useSearchParams } from "next/navigation";
import { Suspense, useState } from "react";
import useSWR from "swr";
import { CommitHistory } from "@/components/commit-history";
import { HistoryChart } from "@/components/history-chart";
import { Button, Card, CardHeader, EmptyState, ErrorNote, Modal, PageHeader, Spinner, Table, Td } from "@/components/ui";
import { CheckForm } from "@/components/check-form";
import { useAuth } from "@/lib/auth";
import { fetcher, fetchBlobUrl } from "@/lib/api";
import type { Check, CheckHistory } from "@/lib/api";
import { dur, fullTime, timeAgo } from "@/lib/format";

const ranges = ["24h", "7d", "30d"] as const;
const windowSeconds = { "24h": 86400, "7d": 7 * 86400, "30d": 30 * 86400 };

function Detail() {
  const id = useSearchParams().get("id") ?? "";
  const [range, setRange] = useState<CheckHistory["range"]>("24h");
  const { data, error, mutate: refreshHistory } = useSWR<CheckHistory>(id ? `/checks/${id}/history?range=${range}` : null, fetcher, { refreshInterval: 30000, keepPreviousData: true });
  const { data: list, mutate: refresh } = useSWR<{ checks: Check[] }>("/checks", fetcher);
  const { me } = useAuth();
  const [editing, setEditing] = useState(false);
  const check = list?.checks.find((c) => c.id === id);
  const [shot, setShot] = useState<string | null>(null);

  if (!id) return <ErrorNote error="No check selected." />;
  if (error) return <ErrorNote error={error} />;
  if (!data) return <Spinner />;

  return (
    <>
      <Link href="/checks/" className="mb-3 inline-flex items-center gap-1 text-sm text-slate-500 hover:text-slate-900 dark:hover:text-slate-100">
        <ArrowLeft className="h-4 w-4" aria-hidden /> Checks
      </Link>
      <PageHeader
        title={check?.name ?? "Check"}
        description={check && <span className="font-mono text-xs">{check.kind.toUpperCase()} {check.target}</span>}
        actions={me.can.manage && check ? <Button variant="secondary" onClick={() => setEditing(true)}>Edit</Button> : undefined}
      />
      {check && (
        <Modal open={editing} onClose={() => setEditing(false)} title="Edit check">
          <CheckForm services={[]} existing={check} onCancel={() => setEditing(false)} onDone={() => { setEditing(false); refresh(); refreshHistory(); }} />
        </Modal>
      )}

      <Modal open={shot !== null} onClose={() => setShot(null)} title="Failure screenshot">
        {shot && check && <ScreenshotView checkId={check.id} id={shot} />}
      </Modal>

      {data.locations?.length ? (
        <section className="mb-6" aria-label="Check locations">
          <h2 className="mb-2 font-semibold">Latest check by location</h2>
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {data.locations.map((l) => (
              <Card key={l.slug} className="min-w-0 p-4">
                <h3 className="font-medium">{l.name || l.slug}</h3>
                {l.at ? (
                  <>
                    <p className="mt-2 text-sm tabular-nums">
                      <strong className={l.ok ? "text-emerald-800 dark:text-emerald-400" : "text-red-700 dark:text-red-400"}>{l.celestia?.observation_error ? "Observation unavailable" : l.ok ? "Passed" : "Failed"}</strong>
                      {" · "}{l.latency_ms} ms
                    </p>
                    <time className="text-xs text-slate-500" dateTime={l.at} title={fullTime(l.at)}>{timeAgo(l.at)}</time>
                    {l.celestia && <CelestiaReadings data={l.celestia} />}
                    {!l.ok && l.error && <p className="mt-2 break-words font-mono text-xs">{l.error}</p>}
                  </>
                ) : <p className="mt-2 text-sm text-slate-500">No live result in the last 24 hours</p>}
              </Card>
            ))}
          </div>
        </section>
      ) : null}

      <div className="mb-4 grid grid-cols-1 gap-3 sm:grid-cols-3">
        {ranges.map((r) => {
          const u = data.uptime[r];
          return (
            <Card key={r} className="p-4">
              <p className="text-xs uppercase tracking-wide text-slate-500">Uptime, {r}</p>
              <p className={clsx("mt-1 text-2xl font-semibold tabular-nums", u.percent !== null && u.percent < 99 && "text-amber-800 dark:text-amber-400", u.percent !== null && u.percent < 90 && "text-red-600")}>
                {u.percent === null ? "No data" : `${u.percent.toFixed(u.percent >= 99.995 ? 0 : 2)}%`}
              </p>
              <p className="mt-1 text-xs text-slate-500">
                {u.percent === null ? "Nothing observed yet" : u.coverage < 0.95 ? `Based on ${dur(u.coverage * windowSeconds[r])} of data; the rest of the window had no results` : "Full coverage"}
              </p>
            </Card>
          );
        })}
      </div>

      <Card className="mb-6">
        <CardHeader
          title="Response time"
          subtitle={`Down means ${data.confirm_quorum} agent${data.confirm_quorum === 1 ? "" : "s"} failing at once, the same rule that pages.`}
          action={
            <div role="tablist" aria-label="Range" className="flex gap-1">
              {ranges.map((r) => (
                <button key={r} role="tab" aria-selected={range === r} onClick={() => setRange(r)}
                  className={clsx("rounded-md px-2.5 py-1 text-xs font-medium", range === r ? "bg-slate-900 text-white dark:bg-slate-100 dark:text-slate-900" : "text-slate-600 hover:bg-slate-100 dark:text-slate-300 dark:hover:bg-slate-800")}>
                  {r}
                </button>
              ))}
            </div>
          }
        />
        <div className="p-4"><HistoryChart series={data.series} range={data.range} /></div>
      </Card>

      <div className="grid gap-6 lg:grid-cols-2">
        <Card>
          <CardHeader title="Recent failures" />
          {data.recent_failures.length === 0 ? <EmptyState title="No failures in this range" /> : (
            <Table head={["When", "Agent", "Error"]}>
              {data.recent_failures.map((f, i) => (
                <tr key={i}><Td className="whitespace-nowrap text-slate-500" ><span title={fullTime(f.ts)}>{timeAgo(f.ts)}</span></Td><Td>{f.agent}</Td><Td className="font-mono text-xs">{f.error || "failed"}{f.steps && f.steps.length > 0 && (
                  <ol className="mt-1 space-y-0.5 font-sans">
                    {f.steps.map((s, k) => <li key={k} className={s.ok ? "text-slate-500" : "text-red-600"}>{k + 1}. {s.name}: {s.ok ? "ok" : "failed"}{s.status ? ` (HTTP ${s.status})` : ""}, {s.ms} ms{!s.ok && s.error ? ` — ${s.error}` : ""}</li>)}
                  </ol>
                )}{f.screenshot && me.can.respond && <div className="mt-2 font-sans"><Button variant="secondary" size="sm" onClick={() => setShot(f.screenshot ?? null)}>View screenshot</Button></div>}</Td></tr>
              ))}
            </Table>
          )}
        </Card>
        <Card>
          <CardHeader title="Data gaps" subtitle="Periods an agent could not report. Not counted as up or down." />
          {data.gaps.length === 0 ? <EmptyState title="No gaps" /> : (
            <Table head={["Agent", "From", "Lost"]}>
              {data.gaps.map((g, i) => (
                <tr key={i}><Td>{g.agent}</Td><Td className="whitespace-nowrap text-slate-500">{fullTime(g.from)}</Td><Td>{g.dropped} results</Td></tr>
              ))}
            </Table>
          )}
        </Card>
      </div>
      {check && <BaselinePreview checkId={check.id} />}
    </>
  );
}

interface LatencyPreview {
  summary: { hours: number; judged: number; learning: number; sparse: number; missing: number; anomalous_hours: number; fixed_breach_hours: number; both: number; only_adaptive: number; only_fixed: number };
  windows: { start: string; end: string; hours: number; peak_ms: number; sustained: boolean; reason: string; ongoing: boolean }[];
  points: { start: string; observed_ms: number | null; expected_low_ms: number | null; expected_high_ms: number | null; basis?: string; anomaly: boolean; reason?: string }[];
  preview: { note: string };
}

// What adaptive latency alerts would have done over this check's own history. It only reads: nothing here alerts.
function BaselinePreview({ checkId }: { checkId: string }) {
  const [open, setOpen] = useState(false);
  const [fixed, setFixed] = useState("");
  const [k, setK] = useState("3");
  const q = `?sensitivity=${encodeURIComponent(k)}${fixed ? `&fixed_ms=${encodeURIComponent(fixed)}` : ""}`;
  const { data, error } = useSWR<LatencyPreview>(open ? `/checks/${checkId}/latency-preview${q}` : null, fetcher, { revalidateOnFocus: false });
  return (
    <Card className="mt-6">
      <CardHeader title="Latency baseline (preview)" subtitle="What a learned range would have flagged over the last 21 days, next to a fixed limit. Nothing here sends an alert." />
      <div className="space-y-3 p-4 text-sm">
        {!open ? <Button size="sm" variant="secondary" onClick={() => setOpen(true)}>Show preview</Button> : (
          <>
            <div className="flex flex-wrap items-end gap-3">
              <label className="text-xs text-slate-500">Fixed limit to compare (ms)<input className="mt-1 block w-32 rounded border border-slate-300 bg-transparent px-2 py-1 text-sm dark:border-slate-700" inputMode="numeric" value={fixed} onChange={(e) => setFixed(e.target.value.replace(/[^0-9.]/g, ""))} /></label>
              <label className="text-xs text-slate-500">Sensitivity (2 flags more, 6 fewer)<input className="mt-1 block w-24 rounded border border-slate-300 bg-transparent px-2 py-1 text-sm dark:border-slate-700" inputMode="decimal" value={k} onChange={(e) => setK(e.target.value.replace(/[^0-9.]/g, ""))} /></label>
            </div>
            {error && <ErrorNote error={error} />}
            {!data && !error && <Spinner />}
            {data && (
              <>
                <p>
                  {data.summary.judged} hours judged, {data.summary.learning} still learning, {data.summary.missing + data.summary.sparse} without enough results.
                  The baseline flagged <b>{data.summary.anomalous_hours}</b> hours{fixed ? <>; the fixed limit flagged <b>{data.summary.fixed_breach_hours}</b> (both: {data.summary.both}, only the baseline: {data.summary.only_adaptive}, only the fixed limit: {data.summary.only_fixed})</> : null}.
                </p>
                {(data.windows ?? []).length === 0 ? <p className="text-slate-500">No slowdowns found.</p> : (
                  <ul className="space-y-1">
                    {(data.windows ?? []).map((w) => (
                      <li key={w.start} className="rounded border border-slate-200 px-3 py-2 dark:border-slate-800">
                        <span className="font-medium">{fullTime(w.start)}</span> <span className="text-slate-500">for {w.hours} h{w.ongoing ? ", still going" : ""}</span>
                        <div className="text-xs text-slate-600 dark:text-slate-400">{w.reason}. {(data.points ?? []).find((p) => p.anomaly && p.start === w.start)?.reason}</div>
                      </li>
                    ))}
                  </ul>
                )}
                <p className="text-xs text-slate-500">{data.preview.note}</p>
              </>
            )}
          </>
        )}
      </div>
    </Card>
  );
}

// The picture is read with the session (an <img> cannot send it) and shown from a local object URL. Password
// fields and any listed selectors were blacked out by the runner before it was taken.
function ScreenshotView({ checkId, id }: { checkId: string; id: string }) {
  const { data, error } = useSWR(`shot:${checkId}:${id}`, () => fetchBlobUrl(`/checks/${checkId}/artifacts/${id}`), { revalidateOnFocus: false });
  if (error) return <ErrorNote error={error} />;
  if (!data) return <Spinner />;
  // eslint-disable-next-line @next/next/no-img-element
  return <><img src={data} alt="The page as the browser saw it at the failed step" className="max-h-[70vh] w-full rounded border border-slate-200 object-contain dark:border-slate-700" /><p className="mt-2 text-xs text-slate-500">Taken at the failed step. Password fields and fields listed under <code>mask</code> are blacked out; other text on the page is visible.</p></>;
}

export default function Page() {
  return <Suspense><Detail /></Suspense>;
}

function CelestiaReadings({ data: d }: { data: NonNullable<NonNullable<CheckHistory["locations"]>[number]["celestia"]> }) {
  const values = {
    Chain: d.chain,
    "Reference errors": d.reference_failures,
    "Missed blocks": d.missed_blocks,
    Jailed: d.votes ? d.jailed === undefined ? "Unknown" : d.jailed ? "Yes" : "No" : undefined,
    "Network height": d.network_height,
    [d.votes ? "Commit height" : "Node height"]: d.height,
    "Blocks behind": d.lag,
    "Head age (s)": d.age_seconds,
    "Catching up": d.catching_up === undefined ? undefined : d.catching_up ? "Yes" : "No",
    Peers: d.peers,
    "Last signed height": d.last_signed,
    "Consecutive misses": d.missed,
    "Slashing window misses": d.window_missed,
  };
  return (
    <div className="mt-3 space-y-2 text-sm">
      <dl>
        {Object.entries(values).map(([label, value]) => value !== undefined && (
          <div className="flex flex-wrap justify-between gap-1" key={label}>
            <dt>{label}</dt><dd className="font-medium tabular-nums">{value}</dd>
          </div>
        ))}
      </dl>
      {d.votes && <>
        <p>Signed {d.signed} of {d.votes.length} observed blocks</p>
        <CommitHistory votes={d.votes} height={d.height} />
      </>}
    </div>
  );
}
