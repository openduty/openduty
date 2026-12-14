// Sign-in must bring a person back to exactly where they were headed, and never off-site.
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const mod = await import(pathToFileURL(path.join(path.dirname(fileURLToPath(import.meta.url)), "../src/lib/signin.ts")).href);

test("an incident link keeps its query through sign-in", () => {
  const url = mod.loginUrl("/incidents/detail/", "?id=3f1c0a9e-1111-4222-8333-444455556666");
  assert.equal(url, "/login/?next=%2Fincidents%2Fdetail%2F%3Fid%3D3f1c0a9e-1111-4222-8333-444455556666");
  const next = new URL(url, "https://od.test").searchParams.get("next");
  assert.equal(mod.safeNext(next, "/incidents/"), "/incidents/detail/?id=3f1c0a9e-1111-4222-8333-444455556666");
});

test("a page without a query is unchanged", () => {
  assert.equal(mod.loginUrl("/oncall/", ""), "/login/?next=%2Foncall%2F");
});

test("only same-site paths are followed after sign-in", () => {
  for (const bad of ["//evil.example", "/\\evil.example", "https://evil.example", "javascript:alert(1)", "evil", "", null, undefined, "/ok\r\nSet-Cookie: x=1", "/a\\b"]) {
    assert.equal(mod.safeNext(bad, "/incidents/"), "/incidents/", String(bad));
  }
  assert.equal(mod.safeNext("/services/?x=1", "/incidents/"), "/services/?x=1");
});
