import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import Incidents from "@/app/incidents/page";
import { api } from "@/lib/api";

const push = vi.fn();
let respond = true;
vi.mock("next/navigation", () => ({
  useSearchParams: () => new URLSearchParams(location.search),
  useRouter: () => ({ push }),
}));
vi.mock("@/lib/auth", () => ({ useAuth: () => ({ me: { org_id: "one", user: { id: "user" }, can: { respond } } }) }));
vi.mock("@/lib/api", () => ({ api: vi.fn(), fetcher: vi.fn() }));
vi.mock("swr", () => ({ default: (key: string) => ({ data: key.startsWith("/me/") ? undefined : { incidents: [], services: [
  { id: "svc", name: "Web" }, { id: "old", name: "Archived", archived: true },
] } }) }));

afterEach(() => {
  cleanup();
  vi.clearAllMocks();
  respond = true;
  history.replaceState(null, "", "/incidents/");
});

it("hides creation from viewers even with a deep link", () => {
  respond = false;
  history.replaceState(null, "", "/incidents/?new=1");
  render(<Incidents />);
  expect(screen.queryByText("New incident")).toBeNull();
});

it("opens from the header and submits a live incident to an active service", async () => {
  HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
  HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
  const user = userEvent.setup();
  const view = render(<Incidents />);
  await user.click(screen.getByRole("button", { name: "New incident" }));
  expect(location.search).toBe("?new=1");
  view.rerender(<Incidents />);
  const dialog = within(screen.getByRole("dialog", { name: "New incident" }));
  screen.getByText(/live paging/i);
  expect(dialog.queryByRole("option", { name: "Archived" })).toBeNull();
  await user.selectOptions(dialog.getByLabelText("Service"), "svc");
  await user.type(dialog.getByLabelText("Title"), "Outage");
  await user.selectOptions(dialog.getByLabelText("Urgency"), "low");
  await user.type(dialog.getByLabelText("Summary (optional)"), "Report");
  await user.type(dialog.getByLabelText("Dedup key (optional)"), "web");
  vi.mocked(api).mockResolvedValueOnce({ incident_id: "" }).mockResolvedValueOnce({ incident_id: "abc" });
  const create = screen.getByRole("button", { name: "Create incident" });
  await user.click(create);
  screen.getByText(/filtered this alert/);
  expect(push).not.toHaveBeenCalled();
  await user.click(create);
  expect(api).toHaveBeenCalledWith("POST", "/incidents", {
    service_id: "svc", title: "Outage", urgency: "low", summary: "Report", dedup_key: "web",
  });
  expect(push).toHaveBeenCalledWith("/incidents/detail/?id=abc");
  expect(location.search).toBe("");
});
