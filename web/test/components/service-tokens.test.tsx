import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { SWRConfig } from "swr";
import { ToastProvider } from "@/components/ui";
import Services from "@/app/services/page";
import { api, fetcher } from "@/lib/api";

vi.mock("@/lib/auth", () => ({ useAuth: () => ({ me: { can: { manage: true } } }) }));
vi.mock("@/lib/api", () => ({ api: vi.fn(), fetcher: vi.fn() }));

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

it("shows the initial secret once and manages labeled tokens", async () => {
  const user = userEvent.setup();
  vi.stubGlobal("confirm", () => true);
  HTMLDialogElement.prototype.showModal = function () { this.open = true; };
  HTMLDialogElement.prototype.close = function () { this.open = false; };
  const path = "/services/web/tokens";
  const fixtures = new Map<string, unknown>([
    ["/services", { services: [{ id: "web", name: "Web", slug: "web" }] }],
    ["/escalation-policies", { escalation_policies: [{ id: "p", name: "Default", steps: [] }] }],
    [path, { tokens: [{ id: "one", label: "Initial", created_at: "2026-01-01", last_used_at: null }] }],
  ]);
  vi.mocked(fetcher).mockImplementation(async key => fixtures.get(key));
  vi.mocked(api).mockResolvedValueOnce({ id: "web", ingest_token: "first-secret" })
    .mockResolvedValueOnce({ status: "revoked" }).mockResolvedValueOnce({ ingest_token: "next-secret" });
  render(<SWRConfig value={{ provider: () => new Map() }}><ToastProvider><Services /></ToastProvider></SWRConfig>);
  await screen.findByText("Web");
  await user.click(screen.getByText("New service"));
  const form = within(screen.getByRole("dialog"));
  await user.type(form.getByLabelText("Name"), "Web");
  await user.click(form.getByText("Create"));
  await screen.findByText("first-secret");
  await user.click(screen.getByText("Done"));
  await user.click(screen.getByText("Tokens"));
  expect(screen.queryByText("first-secret")).toBeNull();
  await user.click(await screen.findByText("Revoke"));
  expect(api).toHaveBeenCalledWith("DELETE", path + "/one");
  await user.type(screen.getByLabelText("Label (optional)"), "Prod");
  await user.click(screen.getByLabelText("Revoke existing tokens"));
  await user.click(screen.getByText("Create token"));
  expect(api).toHaveBeenCalledWith("POST", path, { label: "Prod", revoke_existing: true });
  await screen.findByText("next-secret");
});
