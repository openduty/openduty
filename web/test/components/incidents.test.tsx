import { afterEach, expect, it, vi } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import Incidents from "@/app/incidents/page";

vi.mock("next/navigation", () => ({ useRouter: () => ({}), useSearchParams: () => new URLSearchParams(location.search) }));
vi.mock("@/lib/auth", () => ({ useAuth: () => ({ me: { org_id: "one", user: { id: "user" }, can: { respond: true } } }) }));
vi.mock("swr", () => ({ default: (path: string, _: unknown, options: unknown) => {
  if (path.startsWith("/services")) return { data: { services: [{ id: "s", name: "Web" }] } };
  if (!path.startsWith("/incidents")) return {};
  expect(options).toEqual({ refreshInterval: 5000 });
  request = new URL(path, location.origin);
  return { data: path.startsWith("/incidents/search") ? { results: rows } : { incidents: rows } };
} }));

let request: URL;
const rows = Array.from({ length: 16 }, (_, id) => ({
  id: String(id), title: "Alert " + id, state: "triggered", service_id: "s", urgency: "high", triggered_at: "2026-01-01T00:00:00Z",
}));

afterEach(() => {
  cleanup();
  vi.useRealTimers();
  history.replaceState(null, "", "/");
  rows[0].state = "triggered";
});

it("restores shared filters and debounces web search without losing syntax", () => {
  vi.useFakeTimers();
  history.replaceState(null, "", "/incidents/?state=triggered&service_id=s&urgency=high&page=2");
  const view = render(<Incidents />);
  expect(request.searchParams.get("offset")).toBe("100");
  const input = screen.getByRole("searchbox");
  const q = '"disk full" or timeout -staging';
  fireEvent.change(input, { target: { value: "disk" } });
  vi.advanceTimersByTime(200);
  fireEvent.change(input, { target: { value: q } });
  vi.advanceTimersByTime(200);
  expect(location.search).toContain("page=2");
  vi.advanceTimersByTime(100);
  view.rerender(<Incidents />);
  expect(request.pathname).toBe("/incidents/search");
  expect(Object.fromEntries(request.searchParams)).toMatchObject({ q, offset: "0", state: "triggered", service_id: "s", urgency: "high" });
  expect(location.search).not.toContain("page=");
});

it("drops selections on polling and navigation and hides the extra result", () => {
  history.replaceState(null, "", "/incidents/?q=alert");
  const view = render(<Incidents />);
  expect(screen.queryByText("Alert 15")).toBeNull();
  fireEvent.click(screen.getByLabelText("Select Alert 0"));
  expect(screen.getByText("Resolve selected")).toBeTruthy();
  rows[0].state = "resolved";
  view.rerender(<Incidents />);
  expect(screen.queryByText("Resolve selected")).toBeNull();
  fireEvent.click(screen.getByLabelText("Select Alert 1"));
  fireEvent.click(screen.getByText("Next"));
  view.rerender(<Incidents />);
  expect(request.searchParams.get("offset")).toBe("15");
  expect(screen.queryByText("Resolve selected")).toBeNull();
  fireEvent.change(screen.getByLabelText("Urgency"), { target: { value: "low" } });
  expect(location.search).toBe("?q=alert&urgency=low");
});
