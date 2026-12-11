// Tests for public/sw.js, run with: node --test test/
// The worker is loaded into a sandbox with a fake ServiceWorkerGlobalScope, so no browser is needed.
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import vm from "node:vm";
import { fileURLToPath } from "node:url";

const src = fs.readFileSync(path.join(path.dirname(fileURLToPath(import.meta.url)), "../public/sw.js"), "utf8");
// Values built inside the sandbox have its own Array prototype, which strict deep equality rejects.
const plain = (x) => JSON.parse(JSON.stringify(x));
const ORIGIN = "https://duty.example.com";
const ID = "11111111-2222-3333-4444-555555555555";

function load({ fetchImpl, windows = [] } = {}) {
  const handlers = {};
  const shown = [];
  const closed = [];
  const opened = [];
  const fetched = [];
  const self = {
    location: { origin: ORIGIN },
    addEventListener: (type, fn) => { (handlers[type] ||= []).push(fn); },
    skipWaiting: () => {},
    clients: {
      claim: () => Promise.resolve(),
      matchAll: () => Promise.resolve(windows),
      openWindow: (u) => { opened.push(u); return Promise.resolve({}); },
    },
    registration: {
      showNotification: (title, options) => { shown.push({ title, options }); return Promise.resolve(); },
      getNotifications: ({ tag }) => Promise.resolve(shown.filter((s) => s.options.tag === tag).map((s) => ({ close: () => closed.push(s.options.tag) }))),
    },
  };
  const module = { exports: {} };
  const ctx = vm.createContext({
    self, module, URL, setTimeout: (f) => { f(); return 0; }, Promise,
    fetch: (u, o) => { fetched.push({ url: u, ...o }); return (fetchImpl || (() => Promise.resolve({ ok: true })))(u, o); },
  });
  vm.runInContext(src, ctx);
  const fire = async (type, event) => {
    const waits = [];
    event.waitUntil = (p) => waits.push(p);
    for (const h of handlers[type] || []) h(event);
    await Promise.all(waits);
  };
  return { handlers, shown, closed, opened, fetched, fire, api: module.exports };
}

const push = (payload) => ({ data: { json: () => (payload instanceof Error ? (() => { throw payload; })() : payload) } });
const page = { v: 1, incident: ID, urgency: "high", title: "Disk full on db-1", url: `/app/incidents/detail/?id=${ID}`, ack: "/a/ackTOKEN_1", snooze: "/a/snz.TOKEN-2" };
const click = (data, action = "") => ({ action, notification: { data, close() { this.closedFlag = true; } } });

test("registers only what it needs: no fetch handler, so nothing is cached or intercepted", () => {
  const { handlers } = load();
  assert.deepEqual(Object.keys(handlers).sort(), ["activate", "install", "notificationclick", "push"]);
  assert.ok(!/caches\.|\.respondWith|importScripts|XMLHttpRequest/.test(src));
});

test("a high urgency page stays on screen, buzzes, and offers both actions", async () => {
  const w = load();
  await w.fire("push", push(page));
  assert.equal(w.shown.length, 1);
  const { title, options: o } = w.shown[0];
  assert.equal(title, "Disk full on db-1");
  assert.equal(o.tag, `incident-${ID}`);
  assert.equal(o.renotify, true);
  assert.equal(o.requireInteraction, true);
  assert.ok(o.vibrate.length > 1);
  assert.deepEqual(plain(o.actions.map((a) => a.action)), ["ack", "snooze"]);
  assert.deepEqual(plain(o.actions.map((a) => a.title)), ["Acknowledge", "Snooze 1h"]);
  assert.equal(o.data.url, page.url);
  assert.equal(o.data.ack, "/a/ackTOKEN_1");
  assert.match(o.body, /High urgency/);
});

test("a low urgency page is quiet", async () => {
  const w = load();
  await w.fire("push", push({ ...page, urgency: "low" }));
  const o = w.shown[0].options;
  assert.equal(o.requireInteraction, false);
  assert.deepEqual(plain(o.vibrate), [120]);
  assert.match(o.body, /Low urgency/);
});

test("without signed links there are no action buttons", async () => {
  const w = load();
  await w.fire("push", push({ ...page, ack: undefined, snooze: undefined }));
  assert.deepEqual(plain(w.shown[0].options.actions), []);
});

test("something is always shown, because browsers require it, even for a message it cannot read", async () => {
  for (const bad of [new Error("not json"), null, "text", 42, [], {}, { urgency: 7, title: 5, url: {}, ack: [] }]) {
    const w = load();
    await w.fire("push", push(bad));
    assert.equal(w.shown.length, 1, JSON.stringify(bad));
    const { title, options } = w.shown[0];
    assert.equal(typeof title, "string");
    assert.ok(title.length > 0);
    assert.ok(options.tag, "renotify with an empty tag throws in browsers");
    assert.deepEqual(plain(options.actions), []);
    assert.equal(options.data.url, "/app/incidents/");
  }
  const w = load();
  await w.fire("push", { data: null });
  assert.equal(w.shown.length, 1);
});

test("links that do not point back into this app or its signed action path are dropped", async () => {
  const hostile = [
    "https://evil.example/a/x", "//evil.example/a/x", "/a/../../x", "/a/", "/a/x y", "/a/x/y", "javascript:alert(1)",
    "/a/" + "x".repeat(513), "/app/incidents/", "/a/..", "/a/...", "/a/x..y",
  ];
  for (const h of hostile) {
    const w = load();
    await w.fire("push", push({ ...page, ack: h, snooze: h }));
    assert.deepEqual(plain(w.shown[0].options.actions), [], h);
    assert.equal(w.shown[0].options.data.ack, "");
  }
  for (const u of ["https://evil.example/", "//evil.example/app/", "/other/", "javascript:alert(1)", "/app/../x", "/app/" + "a".repeat(301), "/app/x y"]) {
    const w = load();
    await w.fire("push", push({ ...page, url: u }));
    assert.equal(w.shown[0].options.data.url, "/app/incidents/", u);
  }
});

test("the title is shown as text and bounded", async () => {
  const w = load();
  await w.fire("push", push({ ...page, title: "<img src=x onerror=alert(1)>" + "A".repeat(400) }));
  const t = w.shown[0].title;
  assert.ok(t.length <= 160);
  assert.ok(t.startsWith("<img"), "kept verbatim: a notification title is plain text, never HTML");
  const blank = load();
  await blank.fire("push", push({ ...page, title: "   " }));
  assert.equal(blank.shown[0].title, "OpenDuty alert");
});

test("a test notification says so and carries no incident", async () => {
  const w = load();
  await w.fire("push", push({ v: 1, test: true, title: "Test notification", urgency: "low", url: "/app/settings/" }));
  assert.match(w.shown[0].options.body, /working/);
  assert.equal(w.shown[0].options.tag, "test");
});

test("tapping the page opens the incident in a new window when the app is not open", async () => {
  const w = load();
  const ev = click(page);
  await w.fire("notificationclick", ev);
  assert.equal(ev.notification.closedFlag, true);
  assert.deepEqual(w.opened, [`${ORIGIN}/app/incidents/detail/?id=${ID}`]);
  assert.equal(w.fetched.length, 0, "a plain tap must not acknowledge anything");
});

test("tapping the page focuses and navigates a window that is already open", async () => {
  const calls = [];
  const win = { url: `${ORIGIN}/app/oncall/`, focus: () => { calls.push("focus"); return Promise.resolve(win); }, navigate: (u) => { calls.push(u); return Promise.resolve(); } };
  const other = { url: "https://elsewhere.example/", focus: () => { calls.push("WRONG"); return Promise.resolve(); } };
  const w = load({ windows: [other, win] });
  await w.fire("notificationclick", click(page));
  assert.deepEqual(calls, ["focus", `${ORIGIN}/app/incidents/detail/?id=${ID}`]);
  assert.deepEqual(w.opened, []);
});

test("Acknowledge posts to the signed link on this origin, without credentials, and confirms", async () => {
  const w = load();
  await w.fire("notificationclick", click(page.data || { incident: ID, title: page.title, url: page.url, ack: page.ack, snooze: page.snooze }, "ack"));
  assert.equal(w.fetched.length, 1);
  assert.equal(w.fetched[0].url, `${ORIGIN}/a/ackTOKEN_1`);
  assert.equal(w.fetched[0].method, "POST");
  assert.equal(w.fetched[0].credentials, "omit");
  assert.equal(w.opened.length, 0);
  assert.equal(w.shown.length, 1);
  assert.equal(w.shown[0].title, "Acknowledged");
  assert.equal(w.shown[0].options.body, "Disk full on db-1");
  assert.equal(w.shown[0].options.tag, `incident-${ID}`, "replaces the page it answers");
  assert.deepEqual(w.closed, [`incident-${ID}`], "the confirmation clears itself");
});

test("Snooze uses its own link", async () => {
  const w = load();
  await w.fire("notificationclick", click({ incident: ID, title: "t", url: page.url, ack: page.ack, snooze: page.snooze }, "snooze"));
  assert.equal(w.fetched[0].url, `${ORIGIN}/a/snz.TOKEN-2`);
  assert.equal(w.shown[0].title, "Snoozed for an hour");
});

test("when the link is refused or the network is down, it says so and the failure stays", async () => {
  for (const impl of [() => Promise.resolve({ ok: false, status: 403 }), () => Promise.reject(new TypeError("offline"))]) {
    const w = load({ fetchImpl: impl });
    await w.fire("notificationclick", click({ incident: ID, title: "t", url: page.url, ack: page.ack, snooze: "" }, "ack"));
    assert.equal(w.shown.length, 1);
    assert.match(w.shown[0].title, /Could not acknowledge/);
    assert.match(w.shown[0].options.body, /Tap to open/);
    assert.equal(w.shown[0].options.data.url, page.url, "tapping the failure opens the incident");
    assert.deepEqual(w.closed, [], "a failure must not disappear on its own");
    assert.equal(w.shown[0].options.actions, undefined, "and offers no second try that could fail the same way");
  }
});

test("an action with no link in the payload falls back to opening the incident", async () => {
  const w = load();
  await w.fire("notificationclick", click({ incident: ID, title: "t", url: page.url, ack: "", snooze: "" }, "ack"));
  assert.equal(w.fetched.length, 0);
  assert.equal(w.opened.length, 1);
});

test("a tap with no data at all still opens the app", async () => {
  const w = load();
  await w.fire("notificationclick", { action: "", notification: { data: null, close() {} } });
  assert.deepEqual(w.opened, [`${ORIGIN}/app/incidents/`]);
});

test("an absurdly long incident id cannot make an absurd tag", async () => {
  const w = load();
  await w.fire("push", push({ ...page, incident: "x".repeat(500) }));
  assert.equal(w.shown[0].options.tag, "incident-" + "x".repeat(64));
});
