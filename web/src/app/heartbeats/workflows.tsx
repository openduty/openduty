"use client";

import { useState } from "react";
import useSWR from "swr";
import { Button, Card, CopyField, ErrorNote, Field, Input, Modal, Select } from "@/components/ui";
import { api, fetcher, type Service } from "@/lib/api";
import { fullTime } from "@/lib/format";

type Target = { installation_id: number; repository: string; workflow: string; ref: string };
type Run = { due_at: string; state: string; attempts: number; github_id: string | null; manual: boolean };
type Schedule = {
  id: string; name: string; next_at: string | null; service_id: string;
  config: Target & { cron: string; timezone: string; grace_seconds: number; runtime_seconds: number; retries: number };
  runs: Run[];
};
const path = "/workflow-schedules";
const label = (t: Target) => `${t.repository} · ${t.workflow} @ ${t.ref}`;
const fields = [
  ["grace_seconds", "Start grace (s)", 300, 1, 86400],
  ["runtime_seconds", "Max runtime (s)", 1800, 1, 604800],
  ["retries", "Dispatch retries", 3, 0, 8],
] as const;

export function Workflows({ services, manage }: { services: Service[]; manage: boolean }) {
  const { data, error, mutate } = useSWR<{ schedules: Schedule[]; targets: Target[] }>(path, fetcher, { refreshInterval: 15000 });
  const [open, setOpen] = useState(false);
  const [created, setCreated] = useState<{ ping_path: string; preview: string } | null>(null);
  const [preview, setPreview] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<unknown>(null);

  async function submit(url: string, body?: Record<string, unknown>) {
    setBusy(true);
    setErr(null);
    try {
      const result = await api<{ ping_path: string; preview: string }>("POST", url, body);
      if (url === path) setCreated(result);
      await mutate();
    } catch (x) { setErr(x); }
    finally { setBusy(false); }
  }

  if (error) return <ErrorNote error={error} />;
  if (!data) return null;
  const { schedules, targets } = data;
  if (!manage && !schedules.length) return null;
  return (
    <section className="mt-6 space-y-3" aria-label="GitHub Actions">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 className="font-semibold">GitHub Actions</h2>
        {manage && targets.length > 0 && <Button onClick={() => { setOpen(true); setPreview(""); setCreated(null); setErr(null); }}>Schedule workflow</Button>}
      </div>
      {manage && !targets.length && <p className="text-sm">Ask your operator to configure a GitHub App and approve workflows for this organization with <code>OPENDUTY_GITHUB_WORKFLOWS</code>.</p>}
      {!open && err !== null && <ErrorNote error={err} />}
      {schedules.map(({ id, name, next_at, config, runs, service_id }) => (
        <Card key={id} className="space-y-2 p-4 text-sm">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="font-semibold">{name}</h3>
            {manage && <div className="flex gap-2">
              <Button size="sm" variant="secondary" disabled={busy} onClick={() => submit(`${path}/${id}/${next_at ? "pause" : "resume"}`)}>{next_at ? "Pause" : "Resume"}</Button>
              <Button size="sm" disabled={busy || !next_at} onClick={() => submit(`${path}/${id}/run`)}>Run now</Button>
            </div>}
          </div>
          <p className="break-words">{label(config)} · {services.find((s) => s.id === service_id)?.name}</p>
          <p><code>{config.cron}</code> · {config.timezone} · {next_at ? `Next run ${new Date(next_at).toLocaleString(undefined, { timeZone: config.timezone, timeZoneName: "short" })}` : "Paused"}</p>
          <p>Grace {config.grace_seconds}s · Runtime limit {config.runtime_seconds}s · {config.retries} retries</p>
          <details>
            <summary className="cursor-pointer">Recent runs · {runs[0]?.state.replaceAll("_", " ") ?? "No runs yet"}</summary>
            {runs.map((run) => (
              <div key={run.due_at} className="flex flex-wrap gap-3 border-t border-slate-200 py-2 dark:border-slate-700">
                <time dateTime={run.due_at}>{fullTime(run.due_at)}</time>
                <span>{run.manual ? "Manual" : "Scheduled"} · {run.state.replaceAll("_", " ")} · Attempts {run.attempts}</span>
                {run.github_id && <a className="underline" href={`https://github.com/${config.repository}/actions/runs/${run.github_id}`}>Run #{run.github_id}</a>}
              </div>
            ))}
          </details>
        </Card>
      ))}
      <Modal open={open} onClose={() => { if (!busy) { setOpen(false); setCreated(null); } }} title={created ? "Connect your heartbeat" : "Schedule workflow"}>
        {created ? <div className="space-y-3 text-sm">
          <p>Save this URL as the GitHub secret OPENDUTY_PING_URL. It is shown only once.</p>
          <CopyField value={window.location.origin + created.ping_path} />
          <p>Use this value for both the start and finish steps in openduty/heartbeat-action.</p>
          <CopyField value={"${{ secrets.OPENDUTY_PING_URL }}_${{ github.run_id }}"} />
          <p>Paused until you choose Resume. Next possible run {fullTime(created.preview)}.</p>
        </div> : <form className="space-y-3" onChange={() => setPreview("")} onSubmit={(event) => {
          event.preventDefault();
          const form = new FormData(event.currentTarget);
          try {
            const inputs = JSON.parse(String(form.get("inputs")));
            if (!inputs || typeof inputs !== "object" || Array.isArray(inputs) || Object.values(inputs).some((v) => typeof v !== "string")) throw new Error("Provide a JSON object with string values.");
            const target = targets.find((t) => JSON.stringify(t) === form.get("target"));
            if (!target) throw new Error("Select an approved workflow.");
            void submit(path, { ...target, name: form.get("name"), service_id: form.get("service"), cron: form.get("cron"), timezone: form.get("timezone"), inputs,
              ...Object.fromEntries(fields.map(([key]) => [key, Number(form.get(key))])) });
          } catch (x) { setErr(x); }
        }}>
          {err !== null && <ErrorNote error={err} />}
          <Field label="Name">{(id) => <Input id={id} name="name" required maxLength={160} />}</Field>
          <Field label="Service">{(id) => <Select id={id} name="service" required>{services.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}</Select>}</Field>
          <Field label="Repository, workflow and branch">{(id) => <Select id={id} name="target" required>{targets.map((t) => <option key={JSON.stringify(t)} value={JSON.stringify(t)}>{label(t)}</option>)}</Select>}</Field>
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label="Cron schedule">{(id) => <Input id={id} name="cron" required defaultValue="0 2 * * *" />}</Field>
            <Field label="Timezone">{(id) => <Input id={id} name="timezone" required defaultValue={Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"} />}</Field>
            {fields.map(([name, title, value, min, max]) => <Field key={name} label={title}>{(id) => <Input id={id} name={name} type="number" min={min} max={max} required defaultValue={value} />}</Field>)}
          </div>
          <Field label="Inputs (JSON)" hint="Use string values. Store secrets in GitHub.">{(id) => <Input id={id} name="inputs" required defaultValue="{}" />}</Field>
          {preview && <p role="status">Next run {preview}</p>}
          <div className="flex flex-wrap gap-2">
            <Button type="button" variant="secondary" disabled={busy} onClick={async (event) => {
              const form = new FormData(event.currentTarget.form!);
              const query = new URLSearchParams({ cron: String(form.get("cron")), timezone: String(form.get("timezone")) });
              setErr(null);
              try {
                const result = await fetcher<{ next_at: string }>(`${path}/preview?${query}`);
                setPreview(fullTime(result.next_at));
              } catch (x) { setErr(x); }
            }}>Preview next run</Button>
            <Button type="submit" loading={busy}>Create paused schedule</Button>
          </div>
        </form>}
      </Modal>
    </section>
  );
}
