import { expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import Page from "@/app/incidents/detail/page";

vi.mock("next/navigation", () => ({ useSearchParams: () => new URLSearchParams("id=current") }));
vi.mock("@/lib/auth", () => ({ useAuth: () => ({ me: { can: {} } }) }));
vi.mock("swr", () => ({
  useSWRConfig: () => ({}),
  default: (key: string) => {
    const triggered_at = "2026-01-01T00:00:00Z";
    if (key === "/incidents/current") return { data: {
      incident: { title: "Lag", state: "triggered", urgency: "high", triggered_at }, timeline: [], evidence: [],
    } };
    if (key === "/incidents/current/similar") return { data: { similar: [{
      id: "past", title: "Replica lag", triggered_at, service: "DB", matched_terms: ["lag"],
      resolution_note: "Restarted replica", review_excerpt: "Blocked query", runbook_url: "https://example.test/db",
    }] } };
    return {};
  },
}));

it("shows the past incident, shared words and fix on the incident page", () => {
  render(<Page />);
  screen.getByText("Seen before");
  screen.getByText("What fixed it: Restarted replica");
  screen.getByText("Review: Blocked query");
  screen.getByText("Shared words: lag");
  expect(screen.getByRole("link", { name: "Replica lag" }).getAttribute("href")).toBe("/incidents/detail?id=past");
  expect(screen.getByRole("link", { name: "Runbook" }).getAttribute("href")).toBe("https://example.test/db");
});
