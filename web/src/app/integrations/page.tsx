"use client";

import { useState, type ReactNode } from "react";
import useSWR from "swr";
import { Button, Card, CardHeader, CopyField, ErrorNote, Field, Input, Modal, PageHeader, Select, Spinner, Textarea, useToast } from "@/components/ui";
import { api, fetcher, type Service } from "@/lib/api";
import { useAuth } from "@/lib/auth";

type Mapping = { id: string; name: string; service_id: string; config: object; url_path: string };
type Route = { id: string; installation_id: number; repo_pattern: string; service_id: string };
type Hook = { id: string; service_id: string | null; created_at: string };
type Delivery = { id: string; event: string; event_id: string; state: string; attempts: number; last_error: string | null; created_at: string; delivered_at: string | null };

const mappingsPath = "/inbound-mappings";
const hooksPath = "/incident-webhooks";
const routesPath = "/github/routes";

function ActionForm({ children, submit }: { children: ReactNode; submit: (data: FormData) => Promise<void> }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<unknown>();
  return (
    <form onChange={() => setError(null)} onSubmit={async e => {
      e.preventDefault();
      const form = e.currentTarget;
      const data = new FormData(form, (e.nativeEvent as SubmitEvent).submitter);
      setBusy(true);
      setError(null);
      try {
        await submit(data);
        if (!data.has("preview")) form.reset();
      } catch (err) {
        setError(err);
      } finally {
        setBusy(false);
      }
    }}>
      <fieldset disabled={busy} className="min-w-0 space-y-3">{children}</fieldset>
      {!!error && <ErrorNote error={error} />}
    </form>
  );
}

function Remove({ path, label, refresh }: { path: string; label: string; refresh: () => void }) {
  return (
    <ActionForm submit={async () => {
      if (!confirm(`Delete ${label}?`)) return;
      await api("DELETE", path);
      refresh();
    }}>
      <Button size="sm" variant="danger" aria-label={`Delete ${label}`}>Delete</Button>
    </ActionForm>
  );
}

function ServiceField({ services, all }: { services: Service[]; all?: boolean }) {
  return (
    <Field label="Service">{id => (
      <Select id={id} name="service_id" required={!all}>
        <option value="">{all ? "All services" : "Choose service"}</option>
        {services.map(s => <option key={s.id} value={s.id}>{s.name}</option>)}
      </Select>
    )}</Field>
  );
}

function Snippets({ services }: { services: Service[] }) {
  const [selected, setSelected] = useState("");
  const service = services.find(s => s.id === selected) ?? services[0];
  if (!service) return <p>Create a service to see ingest examples.</p>;
  const token = `<${service.slug.replace(/[^a-zA-Z0-9_-]/g, "_")}-ingest-token>`;
  const base = window.location.origin;
  const auth = `-H 'Authorization: Bearer ${token}'`;
  const snippets = [
    ["PagerDuty v2", `curl ${base}/v2/enqueue --json '{"routing_key":"${token}","event_action":"trigger","payload":{"summary":"Disk full","source":"db1","severity":"critical"}}'`],
    ["Alertmanager", `curl ${base}/api/v1/alertmanager ${auth} --json @alertmanager.json`],
    ...["traces", "metrics"].map(kind => [`OTLP ${kind}`, `curl ${base}/v1/${kind} ${auth} -H 'Content-Type: application/x-protobuf' --data-binary @${kind}.pb`]),
    ["Native alerts", `curl ${base}/api/v1/alerts ${auth} --json '{"summary":"Disk full","severity":"error"}'`],
  ];
  return (
    <>
      <Field label="Ingest service" hint={`Replace ${token} with a token from Services. Supply your own JSON or protobuf files. Sending alerts can page responders.`}>
        {id => <Select id={id} value={service.id} onChange={e => setSelected(e.target.value)}>
          {services.map(s => <option key={s.id} value={s.id}>{s.name}</option>)}
        </Select>}
      </Field>
      {snippets.map(([label, value]) => <div key={label}>{label}<CopyField key={value} value={value} /></div>)}
    </>
  );
}

const example = {
  summary: "$.title", dedup_key: "$.id", severity: "$.level", severity_map: { high: "critical" },
  severity_default: "error", action: "$.status", resolve_when: ["resolved"], ignore_when: ["ping"],
};

function NewMapping({ services, refresh }: { services: Service[]; refresh: () => void }) {
  const [result, setResult] = useState<{ ok: boolean; error?: string }>();
  const toast = useToast();
  return (
    <ActionForm submit={async data => {
      setResult(undefined);
      const config = JSON.parse(String(data.get("config")));
      if (data.has("preview")) {
        const payload = JSON.parse(String(data.get("payload")));
        setResult(await api("POST", mappingsPath + "/test", { config, payload }));
        return;
      }
      await api("POST", mappingsPath, { config, name: data.get("name"), service_id: data.get("service_id") });
      toast("Mapping created");
      refresh();
    }}>
      <div className="grid gap-3 md:grid-cols-2" onChange={() => setResult(undefined)}>
        <Field label="Mapping JSON" hint="Use paths like $.alerts[0].name or templates like {{$.title}} on {{$.host}}. Only summary is required.">
          {id => <Textarea id={id} name="config" className="font-mono" rows={12} required defaultValue={JSON.stringify(example, null, 2)} />}
        </Field>
        <Field label="Sample payload" hint="Dry runs do not create alerts. The sample is never saved.">
          {id => <Textarea id={id} name="payload" className="font-mono" rows={12} defaultValue={'{"title":"Disk full","id":"db1","level":"high","status":"firing"}'} />}
        </Field>
      </div>
      <Button name="preview" formNoValidate variant="secondary">Dry run</Button>
      <div aria-live="polite">{result && (result.ok ? <pre className="whitespace-pre-wrap break-all">{JSON.stringify(result, null, 2)}</pre> : <ErrorNote error={result.error} />)}</div>
      <ServiceField services={services} />
      <Field label="Mapping name" hint="Lowercase letters, digits and dashes. Start with a letter or digit.">
        {id => <Input id={id} name="name" required maxLength={63} pattern="[a-z0-9][a-z0-9\-]*" />}
      </Field>
      <Button>Create mapping</Button>
    </ActionForm>
  );
}

function History({ id }: { id: string }) {
  const path = `${hooksPath}/${id}/deliveries`;
  const { data, error, mutate } = useSWR<{ deliveries: Delivery[] }>(path, fetcher);
  const toast = useToast();
  return (
    <div className="space-y-3 text-sm">
      <Button size="sm" variant="secondary" onClick={() => mutate()}>Refresh</Button>
      {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : !data.deliveries.length ? "No deliveries yet." :
        data.deliveries.map(d => (
          <div className="space-y-1 break-all" key={d.id}>
            <strong>{d.event} · {d.state}</strong> · {d.attempts} attempts
            <p>{d.event_id} · {new Date(d.created_at).toLocaleString()}</p>
            {d.delivered_at && <p>Delivered {new Date(d.delivered_at).toLocaleString()}</p>}
            {d.last_error && <ErrorNote error={d.last_error} />}
            {d.state === "failed" && <ActionForm submit={async () => {
              await api("POST", `${path}/${d.id}/replay`);
              toast("Replay queued");
              mutate();
            }}>
              <Button size="sm">Replay</Button>
            </ActionForm>}
          </div>
        ))}
    </div>
  );
}

function Outbound({ services, serviceName }: { services: Service[]; serviceName: (id: string) => string }) {
  const { data, error, mutate } = useSWR<{ hooks: Hook[] }>(hooksPath, fetcher);
  const [created, setCreated] = useState<{ id: string; secret: string }>();
  const [history, setHistory] = useState<string>();
  return (
    <Card>
      <CardHeader title="Outbound incident webhooks" subtitle="Destinations are hidden after creation. Keep the webhook ID with your signing secret." />
      <div className="space-y-4 p-4">
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : !data.hooks.length ? "No webhooks yet." :
          data.hooks.map(h => (
            <div key={h.id} className="flex flex-wrap items-center gap-2">
              <div className="flex-1">{h.service_id ? serviceName(h.service_id) : "All services"} · {new Date(h.created_at).toLocaleString()}
                <p className="break-all font-mono text-xs">{h.id}</p>
              </div>
              <Button size="sm" variant="secondary" onClick={() => setHistory(h.id)}>Deliveries</Button>
              <Remove path={hooksPath + "/" + h.id} label={`webhook ${h.id} and cancel pending deliveries`} refresh={mutate} />
            </div>
          ))}
        <ActionForm submit={async data => {
          setCreated(await api("POST", hooksPath, Object.fromEntries(data)));
          mutate();
        }}>
          <ServiceField services={services} all />
          <Field label="Public HTTPS endpoint">{id => <Input id={id} name="url" type="url" pattern="https://.+" required />}</Field>
          <Button>Create webhook</Button>
        </ActionForm>
      </div>
      <Modal open={!!created} title="Signing secret" onClose={() => setCreated(undefined)}>
        {created && <><p className="mb-3">Copy this secret now. It is shown once for webhook {created.id}.</p><CopyField value={created.secret} /></>}
      </Modal>
      <Modal open={!!history} title="Recent deliveries" onClose={() => setHistory(undefined)}>
        {history && <History id={history} />}
      </Modal>
    </Card>
  );
}

function Langfuse({ services, org }: { services: Service[]; org: string }) {
  const path = "/langfuse-hooks";
  const { data, error, mutate } = useSWR<{ hooks: { id: string; service_id: string; project_id: string }[] }>(path, fetcher);
  const [service, setService] = useState("");
  const [project, setProject] = useState("");
  const toast = useToast();
  const url = (svc: string, id: string) => `${window.location.origin}/api/v1/langfuse/${org}/${svc}/${id}`;
  return (
    <Card>
      <CardHeader title="Langfuse alerts" subtitle="Choose a service and enter the Langfuse project ID to get your webhook URL." />
      <div className="space-y-4 p-4">
        {error ? <ErrorNote error={error} /> : !data ? <Spinner /> : data.hooks.map(h => (
          <div key={h.id}>
            <div className="flex items-center justify-between">
              <strong>{h.project_id} · {services.find(s => s.id === h.service_id)?.name ?? h.service_id}</strong>
              <Remove path={path + "/" + h.id} label={`Langfuse hook for ${h.project_id}`} refresh={mutate} />
            </div>
            <CopyField value={url(h.service_id, h.project_id)} />
          </div>
        ))}
        <ActionForm submit={async form => {
          await api("POST", path, Object.fromEntries(form));
          setService("");
          setProject("");
          toast("Langfuse connected. Attach the automation to your alerts.");
          mutate();
        }}>
          <Field label="Langfuse service">{id => (
            <Select id={id} name="service_id" required value={service} onChange={e => setService(e.target.value)}>
              <option value="">Choose service</option>
              {services.map(s => <option key={s.id} value={s.id}>{s.name}</option>)}
            </Select>
          )}</Field>
          <Field label="Langfuse project ID">{id => <Input id={id} name="project_id" required pattern="[a-zA-Z0-9_\-]{1,200}" value={project} onChange={e => setProject(e.target.value)} />}</Field>
          {service && /^[a-zA-Z0-9_-]{1,200}$/.test(project) && <CopyField key={url(service, project)} value={url(service, project)} />}
          <Field label="Langfuse signing secret" hint="Create a Langfuse alert webhook automation with this URL. Paste its full secret here, save, then attach the automation to your alerts.">
            {id => <Input id={id} name="secret" type="password" autoComplete="new-password" minLength={16} maxLength={512} required />}
          </Field>
          <Button>Connect Langfuse</Button>
        </ActionForm>
      </div>
    </Card>
  );
}

export default function Integrations() {
  const { me } = useAuth();
  const toast = useToast();
  const { data, error } = useSWR<{ services: Service[] }>("/services", fetcher);
  const mappings = useSWR<{ inbound_mappings: Mapping[] }>(mappingsPath, fetcher);
  const routes = useSWR<{ routes: Route[] }>(routesPath, fetcher);
  const services = data?.services ?? [];
  const serviceName = (id: string) => services.find(s => s.id === id)?.name ?? id;
  return (
    <>
      <PageHeader title="Integrations" description="Connect alert sources and send incident updates." />
      <div className="space-y-6 text-sm">
        {error && <ErrorNote error={error} />}
        <Card>
          <CardHeader title="Inbound mappings" subtitle="Send JSON with the service token in the Authorization header as a Bearer token." />
          <div className="space-y-4 p-4">
            {mappings.error ? <ErrorNote error={mappings.error} /> : !mappings.data ? <Spinner /> : !mappings.data.inbound_mappings.length ? "No mappings yet." :
              mappings.data.inbound_mappings.map(m => (
                <div key={m.id} className="space-y-2">
                  <div className="flex items-center justify-between">
                    <strong>{m.name} · {serviceName(m.service_id)}</strong>
                    {me.can.manage && <Remove path={mappingsPath + "/" + m.id} label={`mapping ${m.name} for ${serviceName(m.service_id)}`} refresh={mappings.mutate} />}
                  </div>
                  <CopyField value={window.location.origin + m.url_path} />
                  <details><summary className="cursor-pointer">Configuration</summary><pre className="overflow-auto">{JSON.stringify(m.config, null, 2)}</pre></details>
                </div>
              ))}
            {me.can.manage && <NewMapping services={services} refresh={mappings.mutate} />}
          </div>
        </Card>
        {me.can.manage && <Outbound services={services} serviceName={serviceName} />}
        <Card>
          <CardHeader title="GitHub Actions routes" />
          <div className="space-y-4 p-4">
            {routes.error ? <ErrorNote error={routes.error} /> : !routes.data ? <Spinner /> : !routes.data.routes.length ? "No routes yet." :
              routes.data.routes.map(r => <p key={r.id}>{r.repo_pattern} → {serviceName(r.service_id)} · Installation {r.installation_id}</p>)}
            {me.can.manage && <ActionForm submit={async data => {
              await api("POST", routesPath, { ...Object.fromEntries(data), installation_id: Number(data.get("installation_id")) });
              toast("Route created");
              routes.mutate();
            }}>
              <ServiceField services={services} />
              <Field label="Installation ID">{id => <Input id={id} required name="installation_id" type="number" min={1} max={Number.MAX_SAFE_INTEGER} />}</Field>
              <Field label="Repository pattern" hint="owner/repo, owner/* or *">{id => <Input id={id} required name="repo_pattern" />}</Field>
              <Button>Create route</Button>
            </ActionForm>}
          </div>
        </Card>
        {me.can.manage && <Langfuse services={services} org={me.org_id} />}
        <Card>
          <CardHeader title="Ingest examples" />
          <div className="space-y-3 p-4">{data ? <Snippets services={services} /> : !error && <Spinner />}</div>
        </Card>
      </div>
    </>
  );
}
