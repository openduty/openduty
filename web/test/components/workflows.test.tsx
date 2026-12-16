import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { Workflows } from "@/app/heartbeats/workflows";
import { api, type Service } from "@/lib/api";

const target = { repository: "acme/infra", installation_id: 42, workflow: "backup.yml", ref: "main" };
vi.mock("swr", () => ({ default: () => ({
  mutate: vi.fn(),
  data: {
    targets: [target],
    schedules: [{
      id: "s", service_id: "db", name: "Report", next_at: "2026-03-01T01:00:00Z",
      config: { ...target, cron: "0 2 * * *", timezone: "Europe/Rome" },
      runs: [{ due_at: "2026-02-28T01:00:00Z", state: "success", github_id: "121", attempts: 1 }],
    }],
  },
}) }));
vi.mock("@/lib/api", () => ({
  api: vi.fn(async () => ({ ping_path: "/ping/example", preview: "2026-03-01T01:00:00Z" })),
  fetcher: vi.fn(async () => ({ next_at: "2026-03-01T01:00:00Z" })),
}));

afterEach(() => { cleanup(); vi.clearAllMocks(); });

it("shows run links without management controls to readers", () => {
  render(<Workflows services={[]} manage={false} />);
  expect(screen.queryByText("Run now")).toBeNull();
  expect(screen.getByText("Run #121").getAttribute("href")).toBe("https://github.com/acme/infra/actions/runs/121");
});

it("creates a paused workflow and explains run correlation", async () => {
  HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  render(<Workflows manage services={[{ id: "db", name: "DB" } as Service]} />);
  fireEvent.click(screen.getByText("Schedule workflow"));
  fireEvent.change(screen.getByLabelText("Name"), { target: { value: "Daily backup" } });
  fireEvent.click(screen.getByText("Preview next run"));
  await screen.findByRole("status");
  fireEvent.click(screen.getByText("Create paused schedule"));
  await waitFor(() => expect(api).toHaveBeenCalledWith("POST", "/workflow-schedules", expect.objectContaining({
    ...target, name: "Daily backup", retries: 3, runtime_seconds: 1800, grace_seconds: 300, inputs: {},
  })));
  await screen.findByText("Connect your heartbeat");
});

it("requests an immediate run", async () => {
  render(<Workflows services={[]} manage />);
  fireEvent.click(screen.getByText("Run now"));
  await waitFor(() => expect(api).toHaveBeenCalledWith("POST", "/workflow-schedules/s/run", undefined));
});
