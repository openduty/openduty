// Times and durations are read by people at 3am; the wording must be exact and never throw.
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const f = await import(pathToFileURL(path.join(here, "../src/lib/format.ts")).href);
const c = await import(pathToFileURL(path.join(here, "../src/lib/changes.ts")).href);

test("dur: seconds, minutes, hours, then days", () => {
  assert.equal(f.dur(0), "0s");
  assert.equal(f.dur(59), "59s");
  assert.equal(f.dur(60), "1m");
  assert.equal(f.dur(3599), "59m");
  assert.equal(f.dur(3600), "1h");
  assert.equal(f.dur(3660), "1h 1m");
  assert.equal(f.dur(30 * 3600), "30h");
  assert.equal(f.dur(48 * 3600), "2d");
  assert.equal(f.dur(-5), "0s");
});

test("timeAgo: past, future, just now and never", () => {
  const now = Date.parse("2026-01-01T12:00:00Z");
  assert.equal(f.timeAgo(null, now), "never");
  assert.equal(f.timeAgo(undefined, now), "never");
  assert.equal(f.timeAgo("2026-01-01T11:59:58Z", now), "just now");
  assert.equal(f.timeAgo("2026-01-01T11:55:00Z", now), "5m ago");
  assert.equal(f.timeAgo("2026-01-01T12:05:00Z", now), "in 5m");
});

test("span: a measured duration reads at a glance, and nothing to average is a dash", () => {
  assert.equal(f.span(null), "—");
  assert.equal(f.span(undefined), "—");
  assert.equal(f.span(45), "45s");
  assert.equal(f.span(252), "4m 12s");
  assert.equal(f.span(245), "4m 05s");
  assert.equal(f.span(3780), "1h 03m");
  assert.equal(f.span(2 * 86400 + 4 * 3600), "2d 4h");
  assert.equal(f.span(-3), "0s");
});

test("when and fullTime tolerate a missing timestamp", () => {
  assert.equal(f.when(null), null);
  assert.equal(f.when("2026-01-01T00:00:00Z"), Date.parse("2026-01-01T00:00:00Z"));
  assert.equal(f.fullTime(null), "—");
  assert.notEqual(f.fullTime("2026-01-01T00:00:00Z"), "—");
});

test("a change is worded by order of events, never as a cause", () => {
  assert.equal(c.offsetText(0), "when it opened");
  assert.equal(c.offsetText(5), "5 min before");
  assert.equal(c.offsetText(-5), "5 min after");
  assert.equal(c.offsetText(60), "1 h before");
  assert.equal(c.offsetText(125), "2 h 5 min before");
  assert.equal(c.kindLabel.deploy, "Deploy");
  for (const w of Object.values(c.kindLabel)) assert.doesNotMatch(w, /cause/i);
});
