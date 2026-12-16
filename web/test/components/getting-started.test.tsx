import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import Incidents from "@/app/incidents/page";
import Settings from "@/app/settings/page";

const me = { org_id: "one", user: { id: "user" }, can: { manage: true, respond: true } };
const data = new Map<string, unknown>();
vi.mock("next/navigation", () => ({ useRouter: () => ({}), useSearchParams: () => new URLSearchParams(location.search) }));
vi.mock("@/lib/auth", () => ({ useAuth: () => ({ me }) }));
vi.mock("swr", () => ({ default: (key: string) => ({ data: data.get(key), isLoading: !data.has(key) }) }));

beforeEach(() => {
  me.org_id = "one";
  data.set("/me/contact-methods", { contact_methods: [{ id: "a", kind: "email", address: "masked" }] });
  data.set("/me/notification-rules", { notification_rules: [] });
  data.set("/escalation-policies", { escalation_policies: [{}] });
  data.set("/services?archived=include", { services: [{ id: "svc", name: "Web", archived: false }] });
});
afterEach(() => {
  cleanup();
  history.replaceState(null, "", "/");
  data.clear();
  localStorage.clear();
});

it("links to tests above the filters and persists dismissal per organization", () => {
  HTMLDialogElement.prototype.showModal = function () { this.setAttribute("open", ""); };
  HTMLDialogElement.prototype.close = function () { this.removeAttribute("open"); };
  const page = render(<Incidents />);
  expect(screen.getByText("Getting started").compareDocumentPosition(screen.getByRole("tablist")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(screen.getByText("Send a test notification").getAttribute("href")).toMatch(/^\/settings\/?#test-contact$/);
  expect(screen.getByText("Trigger a test incident").getAttribute("href")).toMatch(/^\/incidents\/?\?new=1$/);
  history.replaceState(null, "", screen.getByText("Trigger a test incident").getAttribute("href")!);
  page.rerender(<Incidents />);
  screen.getByRole("dialog", { name: "New incident" });
  history.replaceState(null, "", "/");
  page.rerender(<Incidents />);
  fireEvent.click(screen.getByText("Dismiss"));
  page.unmount();
  const next = render(<Incidents />);
  expect(screen.queryByText("Getting started")).toBeNull();
  me.org_id = "two";
  next.rerender(<Incidents />);
  expect(screen.getByText("Getting started")).toBeTruthy();
});

it("hides complete setup and waits for loaded data, excluding archived services", () => {
  data.set("/me/notification-rules", { notification_rules: [{ contact_method_id: "a" }] });
  const page = render(<Incidents />);
  expect(screen.queryByText("Getting started")).toBeNull();
  data.delete("/services?archived=include");
  page.rerender(<Incidents />);
  expect(screen.queryByText("Getting started")).toBeNull();
  data.set("/services?archived=include", { services: [{ id: "svc", name: "Web", archived: true }] });
  page.rerender(<Incidents />);
  expect(screen.getByText("Getting started")).toBeTruthy();
});

it("distinguishes missing, partial and configured adapters from URL contacts and unknown reports", () => {
  const path = "/me/notification-channels";
  data.set(path, { workers: 2, channels: { email: 2, sms: 1 } });
  const page = render(<Settings />);
  expect(screen.getByText("Send test")).toBeTruthy();
  expect(screen.getByText("Email · Configured")).toBeTruthy();
  expect(screen.getByText("SMS · Some workers only")).toBeTruthy();
  expect(screen.getByText("Phone call · Not configured")).toBeTruthy();
  expect(screen.getByText("Discord · URL only")).toBeTruthy();
  data.set(path, { workers: 0, channels: {} });
  page.rerender(<Settings />);
  expect(screen.getByText("Email · Unknown")).toBeTruthy();
});
