import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { CheckForm } from "@/components/check-form";
import { api, type Check, type Service } from "@/lib/api";

vi.mock("swr", () => ({ default: (path: string) => path === "/hosted/locations" ? { data: { locations: [{ slug: "lon", name: "London", enabled: true }, { slug: "tyo", name: "Tokyo", enabled: true }] } } : {} }));
vi.mock("@/lib/api", () => ({ api: vi.fn(async () => ({})), fetcher: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it.each([
  ["udp", "echo:7", { payload: "ping", expect: "pong" }],
  ["mqtt", "broker:8883", { tls: true }],
  ["celestia_node", "http://localhost:26657", { max_lag: 15, max_age_seconds: 60 }],
  ["docker", "worker", {}],
] as const)("creates a %s check with agent labels", async (kind, target, config) => {
  const u = userEvent.setup();
  render(<CheckForm services={[{ id: "svc", name: "Web" } as Service]} onDone={vi.fn()} onCancel={vi.fn()} />);
  await u.type(screen.getByLabelText("Name"), "probe");
  await u.selectOptions(screen.getByLabelText("Type"), kind);
  await u.type(screen.getByLabelText("Target"), target);
  await u.type(screen.getByLabelText("Agent labels"), "host=db1");
  if (kind === "udp") {
    await u.type(screen.getByLabelText("Request text"), "ping");
    await u.type(screen.getByLabelText("Exact reply (optional)"), "pong");
  }
  if (kind === "mqtt") await u.click(screen.getByLabelText("Use TLS"));
  await u.click(screen.getByRole("button", { name: "Create" }));
  await waitFor(() => expect(api).toHaveBeenCalledWith("POST", "/checks", expect.objectContaining({
    kind, target, config, agent_selector: { host: "db1" },
  })));
});

it.each([
  ["celestia_validator", "A6AE5A4868BE44FF6BBA721467406E75F641C698", { missed_blocks: 5, max_age_seconds: 60, min_signed_percent: 95 }],
  ["celestia_node", "http://127.0.0.1:26657", { max_lag: 15, max_age_seconds: 60 }],
])("creates a %s check with mainnet thresholds", async (kind, target, config) => {
  const u = userEvent.setup();
  render(<CheckForm services={[{ id: "svc", name: "Web" } as Service]} onDone={vi.fn()} onCancel={vi.fn()} />);
  await u.type(screen.getByLabelText("Name"), "Celestia");
  await u.selectOptions(screen.getByLabelText("Type"), kind);
  await u.type(screen.getByLabelText("Target"), target);
  await u.click(screen.getByRole("button", { name: "Create" }));
  await waitFor(() => expect(api).toHaveBeenCalledWith("POST", "/checks", expect.objectContaining({ kind, target, config })));
});

it("edits a check in place and switches from one hosted agent to all", async () => {
  const u = userEvent.setup();
  const existing = { id: "c", kind: "celestia_validator", name: "Validator", target: "A6AE5A4868BE44FF6BBA721467406E75F641C698", state: "up", confirm_quorum: 1, assigned_agents: 1, timeout_seconds: 10, interval_seconds: 60, agent_selector: { hosted_location: "lon" } } satisfies Check;
  render(<CheckForm existing={existing} services={[]} onDone={vi.fn()} onCancel={vi.fn()} />);
  const location = screen.getByLabelText("Run from") as HTMLSelectElement;
  expect(location.value).toBe("loc:lon");
  await u.selectOptions(location, "hosted");
  await u.click(screen.getByRole("button", { name: "Save" }));
  await waitFor(() => expect(api).toHaveBeenCalledWith("PATCH", "/checks/c", expect.objectContaining({ agent_selector: { hosted: "true" } })));
});
