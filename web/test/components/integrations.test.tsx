import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { SWRConfig } from "swr";
import Integrations from "@/app/integrations/page";

const auth = vi.hoisted(() => ({ me: { org_id: "org", can: { manage: false } } }));
vi.mock("@/lib/auth", () => ({ useAuth: () => auth }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function setup(manage: boolean) {
  auth.me.can.manage = manage;
  const requests: { method: string; path: string; body: unknown }[] = [];
  const fixtures: Record<string, unknown> = {
    "GET /langfuse-hooks": { hooks: [{ id: "lf", service_id: "a", project_id: "old" }] },
    "GET /services": { services: [{ id: "a", name: "API", slug: "api" }, { id: "b", name: "DB", slug: "db" }] },
    "GET /inbound-mappings": { inbound_mappings: [{ id: "m", service_id: "a", name: "disk", config: {}, url_path: "/api/v1/inbound/disk" }] },
    "GET /github/routes": { routes: [{ id: "r", service_id: "b", repo_pattern: "org/*", installation_id: 42 }] },
    "GET /incident-webhooks": { hooks: [{ id: "h", service_id: null, created_at: "2026-01-01" }] },
    "GET /incident-webhooks/h/deliveries": { deliveries: [
      { id: "f", event: "opened", attempts: 4, state: "failed", last_error: "Timeout" },
      { id: "s", event: "closed", attempts: 1, state: "sent" },
    ] },
    "POST /incident-webhooks": { id: "new", secret: "whsec_once" },
    "POST /inbound-mappings/test": { ok: true, summary: "Extracted" },
  };
  vi.stubGlobal("fetch", async (url: string, { method, body }: RequestInit) => {
    const path = url.slice("/api/v1".length);
    requests.push({ method: method!, path, body: body && JSON.parse(String(body)) });
    return Response.json(fixtures[method + " " + path] ?? {});
  });
  vi.stubGlobal("confirm", () => true);
  render(<SWRConfig value={{ provider: () => new Map(), shouldRetryOnError: false }}><Integrations /></SWRConfig>);
  return requests;
}

it("limits readers to public lists and service-specific snippets", async () => {
  const calls = setup(false);
  await screen.findByText("disk · API");
  await screen.findByText(/org\/\* → DB/);
  fireEvent.change(screen.getByLabelText("Ingest service"), { target: { value: "b" } });
  for (const path of ["/v2/enqueue", "/api/v1/alertmanager", "/v1/traces", "/v1/metrics", "/api/v1/alerts"]) {
    expect(screen.getByText(text => text.includes(path)).textContent).toContain("<db-ingest-token>");
  }
  expect(screen.queryByRole("button", { name: /Create|Delete|Dry run|Deliveries/ })).toBeNull();
  expect(calls.map(c => c.path).sort()).toEqual(["/github/routes", "/inbound-mappings", "/services"]);
});

it("tests unsaved JSON separately from creating and deleting mappings", async () => {
  const calls = setup(true);
  await screen.findByText("disk · API");
  const sample = screen.getByLabelText("Sample payload");
  const dryRun = () => fireEvent(sample.closest("form")!, new SubmitEvent("submit", {
    bubbles: true, cancelable: true, submitter: screen.getByText("Dry run"),
  }));
  fireEvent.change(sample, { target: { value: "{" } });
  dryRun();
  await screen.findByRole("alert");
  expect(calls.every(c => c.method === "GET")).toBe(true);
  fireEvent.change(sample, { target: { value: '{"a":1}' } });
  fireEvent.change(screen.getByLabelText("Mapping JSON"), { target: { value: '{"summary":"$.a"}' } });
  dryRun();
  await screen.findByText(/Extracted/);
  fireEvent.change(screen.getAllByLabelText("Service")[0], { target: { value: "b" } });
  fireEvent.change(screen.getByLabelText("Mapping name"), { target: { value: "new" } });
  fireEvent.click(screen.getByText("Create mapping"));
  await waitFor(() => expect(screen.queryByText(/Extracted/)).toBeNull());
  fireEvent.click(screen.getByLabelText(/Delete mapping/));
  const config = { summary: "$.a" };
  expect(calls.filter(c => c.method !== "GET")).toEqual([
    { method: "POST", path: "/inbound-mappings/test", body: { config, payload: { a: 1 } } },
    { method: "POST", path: "/inbound-mappings", body: { config, name: "new", service_id: "b" } },
    { method: "DELETE", path: "/inbound-mappings/m" },
  ]);
});

it("discards the signing secret and offers replay only for failures", async () => {
  const calls = setup(true);
  await screen.findByText("Deliveries");
  for (const dialog of document.querySelectorAll("dialog")) {
    dialog.showModal = () => { dialog.open = true; };
    dialog.close = () => { dialog.open = false; };
  }
  fireEvent.change(screen.getByLabelText("Public HTTPS endpoint"), { target: { value: "https://example.com" } });
  fireEvent.click(screen.getByText("Create webhook"));
  await screen.findByText("whsec_once");
  fireEvent.click(screen.getByLabelText("Close"));
  expect(screen.queryByText("whsec_once")).toBeNull();
  fireEvent.click(screen.getByText("Deliveries"));
  await screen.findByText("Timeout");
  fireEvent.click(screen.getByText("Replay"));
  fireEvent.click(screen.getByLabelText("Close"));
  fireEvent.click(screen.getByLabelText(/Delete webhook/));
  expect(calls.filter(c => c.method !== "GET")).toEqual([
    { method: "POST", path: "/incident-webhooks", body: { service_id: "", url: "https://example.com" } },
    { method: "POST", path: "/incident-webhooks/h/deliveries/f/replay" },
    { method: "DELETE", path: "/incident-webhooks/h" },
  ]);
});

it("posts a numeric GitHub installation and the chosen service", async () => {
  const calls = setup(true);
  await screen.findByText("disk · API");
  fireEvent.change(screen.getAllByLabelText("Service")[2], { target: { value: "b" } });
  fireEvent.change(screen.getByLabelText("Installation ID"), { target: { value: "123" } });
  fireEvent.change(screen.getByLabelText("Repository pattern"), { target: { value: "org/api" } });
  fireEvent.click(screen.getByText("Create route"));
  expect(calls).toContainEqual({ method: "POST", path: "/github/routes", body: { installation_id: 123, repo_pattern: "org/api", service_id: "b" } });
});

it("shows the Langfuse destination before setup and clears the secret after saving", async () => {
  const calls = setup(true);
  await screen.findByText("old · API");
  fireEvent.change(screen.getByLabelText("Langfuse service"), { target: { value: "b" } });
  fireEvent.change(screen.getByLabelText("Langfuse project ID"), { target: { value: "proj" } });
  expect(screen.getByText(/\/api\/v1\/langfuse\/org\/b\/proj/)).toBeTruthy();
  const secret = screen.getByLabelText("Langfuse signing secret") as HTMLInputElement;
  fireEvent.change(secret, { target: { value: "lf-whsec_fixture" } });
  fireEvent.click(screen.getByText("Connect Langfuse"));
  await waitFor(() => expect(secret.value).toBe(""));
  expect(calls).toContainEqual({ method: "POST", path: "/langfuse-hooks", body: { service_id: "b", project_id: "proj", secret: "lf-whsec_fixture" } });
  fireEvent.click(screen.getByLabelText("Delete Langfuse hook for old"));
  expect(calls).toContainEqual({ method: "DELETE", path: "/langfuse-hooks/lf" });
});
