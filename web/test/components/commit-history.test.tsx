import { expect, it } from "vitest";
import { render, screen } from "@testing-library/react";
import { CommitHistory } from "@/components/commit-history";

it("shows one square per height with the latest commit last", () => {
  render(<CommitHistory votes="SMNI" height={103} />);
  const cells = screen.getAllByRole("img");
  expect(cells.map((cell) => cell.title)).toEqual([
    "Block 100 · Signed", "Block 101 · Missed", "Block 102 · Nil vote", "Block 103 · Inactive",
  ]);
  expect(cells[0].className).toContain("bg-emerald");
  expect(cells[1].className).toContain("bg-red");
});
