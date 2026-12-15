"use client";

import { useRouter, useSearchParams } from "next/navigation";
import { useState, type FormEvent } from "react";
import { Button, ErrorNote, Field, Input, Modal, Select, Spinner, Textarea } from "@/components/ui";
import { api, type Service } from "@/lib/api";

export function NewIncident({ services, error }: { services?: Service[]; error: unknown }) {
  const router = useRouter();
  const params = useSearchParams();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<unknown>();
  const active = services?.filter(s => !s.archived);

  function toggle(open: boolean) {
    const url = new URL(window.location.href);
    if (open) url.searchParams.set("new", "1");
    else url.searchParams.delete("new");
    window.history.replaceState(null, "", url);
    setFailure(undefined);
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    setFailure(undefined);
    try {
      const body = Object.fromEntries(new FormData(event.currentTarget));
      const { incident_id } = await api<{ incident_id: string }>("POST", "/incidents", body);
      if (!incident_id) {
        setFailure("An alert rule filtered this alert. No incident was created.");
        return;
      }
      toggle(false);
      router.push(`/incidents/detail/?id=${incident_id}`);
    } catch (err) {
      setFailure(err);
    } finally {
      setBusy(false);
    }
  }

  return <>
    <Button onClick={() => toggle(true)}>New incident</Button>
    <Modal open={params.get("new") === "1"} title="New incident" onClose={() => { if (params.get("new") === "1") toggle(false); }}>
      {error ? <ErrorNote error={error} /> : !active ? <Spinner /> : !active.length ? <p>No active services available.</p> :
        <form className="space-y-4" onSubmit={submit}>
          <Field label="Service">{id => <Select id={id} name="service_id" required defaultValue="">
            <option value="" disabled>Choose a service</option>
            {active.map(s => <option key={s.id} value={s.id}>{s.name}</option>)}
          </Select>}</Field>
          <Field label="Title">{id => <Input id={id} name="title" required pattern=".*\S.*" />}</Field>
          <Field label="Urgency">{id => <Select id={id} name="urgency">
            <option value="high">High</option><option value="low">Low</option>
          </Select>}</Field>
          <Field label="Summary (optional)">{id => <Textarea id={id} name="summary" />}</Field>
          <Field label="Dedup key (optional)">{id => <Input id={id} name="dedup_key" />}</Field>
          <p className="text-sm font-medium text-amber-800 dark:text-amber-300">Live paging warning. Even a test can notify on-call responders immediately.</p>
          {!!failure && <ErrorNote error={failure} />}
          <div className="flex justify-end gap-2">
            <Button type="button" variant="secondary" onClick={() => toggle(false)}>Cancel</Button>
            <Button type="submit" loading={busy}>Create incident</Button>
          </div>
        </form>}
    </Modal>
  </>;
}
