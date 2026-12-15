// The REST client: what it sends, how it reports failures, and when it signs a person out.
import { test, beforeEach } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const store = new Map();
globalThis.window = { sessionStorage: { getItem: (k) => store.get(k) ?? null, setItem: (k, v) => store.set(k, String(v)), removeItem: (k) => store.delete(k) } };
const api = await import(pathToFileURL(path.join(path.dirname(fileURLToPath(import.meta.url)), "../src/lib/api.ts")).href);

let last;
function reply(status, body) {
  globalThis.fetch = async (url, init) => {
    last = { url, init };
    return { status, ok: status >= 200 && status < 300, text: async () => (body === undefined ? "" : typeof body === "string" ? body : JSON.stringify(body)) };
  };
}
let signedOut;
beforeEach(() => {
  store.clear();
  last = undefined;
  signedOut = 0;
  api.setUnauthorizedHandler(() => signedOut++);
});

test("browser requests use a CSRF header and organization without a bearer token", async () => {
  api.session.org = "org-1";
  reply(200, { ok: true });
  await api.api("GET", "/incidents");
  assert.equal(last.url, "/api/v1/incidents");
  assert.equal(last.init.headers.Authorization, undefined);
  assert.equal(last.init.headers["X-OpenDuty-Web"], "1");
  assert.equal(last.init.headers["X-OpenDuty-Org"], "org-1");
  assert.doesNotMatch(last.url, /tok-123/);
});

test("a body is sent as JSON, and a GET sends none", async () => {
  reply(200, {});
  await api.api("POST", "/x", { a: 1 });
  assert.equal(last.init.headers["Content-Type"], "application/json");
  assert.equal(last.init.body, '{"a":1}');
  await api.api("GET", "/x");
  assert.equal(last.init.body, undefined);
  assert.equal(last.init.headers["Content-Type"], undefined);
});

test("no session means no credentials header", async () => {
  reply(200, {});
  await api.api("GET", "/x");
  assert.equal(last.init.headers.Authorization, undefined);
  assert.equal(last.init.headers["X-OpenDuty-Org"], undefined);
});

test("an error carries the server's message and status", async () => {
  reply(409, { error: "email already registered" });
  await assert.rejects(api.api("POST", "/x", {}), (e) => e instanceof api.ApiError && e.status === 409 && e.message === "email already registered");
});

test("an error with no readable body still says what failed", async () => {
  reply(502, "<html>bad gateway</html>");
  await assert.rejects(api.api("GET", "/x"), (e) => e.status === 502 && /502/.test(e.message));
});

test("an empty success is null, and a non-JSON success does not throw", async () => {
  reply(204);
  assert.equal(await api.api("POST", "/x"), null);
  reply(200, "plain");
  assert.equal(await api.api("GET", "/x"), null);
});

test("an unreachable server is a status 0 error", async () => {
  globalThis.fetch = async () => {
    throw new TypeError("failed");
  };
  await assert.rejects(api.api("GET", "/x"), (e) => e.status === 0 && /reach/i.test(e.message));
});

test("a 401 signs the person out, except on the sign-in endpoints", async () => {
  reply(401, { error: "unauthorized" });
  await assert.rejects(api.api("GET", "/incidents"));
  assert.equal(signedOut, 1);
  await assert.rejects(api.api("POST", "/auth/login", {}));
  await assert.rejects(api.api("POST", "/auth/two-factor", {}));
  assert.equal(signedOut, 1);
});

test("clearing the session removes it", () => {
  api.session.org = "a";
  api.session.org = null;
  assert.equal(api.session.org, null);
});

test("a cold tab resumes the last organization and an open tab retains its selection", () => {
  const saved = new Map();
  window.localStorage = { getItem: k => saved.get(k), setItem: (k,v) => saved.set(k,v), removeItem: k => saved.delete(k) };
  api.session.org = "first";
  saved.set("od.org", "second");
  assert.equal(api.session.org, "first");
  store.clear();
  assert.equal(api.session.org, "second");
  api.session.org = null;
  assert.equal(saved.size, 0);
});
