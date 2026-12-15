import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { CheckForm } from "@/components/check-form";
import { api, type Service } from "@/lib/api";

vi.mock("swr", () => ({ default: () => ({}) }));
vi.mock("@/lib/api", () => ({ api: vi.fn(async () => ({})), fetcher: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
});

it.each([
  ["udp", "echo:7", { payload: "ping", expect: "pong" }],
  ["mqtt", "broker:8883", { tls: true }],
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
