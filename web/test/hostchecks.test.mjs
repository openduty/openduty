// The form's early warning about agents too old for a host metric.
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

// Node strips the types itself, so the real module is tested, not a copy.
const mod = await import(pathToFileURL(path.join(path.dirname(fileURLToPath(import.meta.url)), "../src/lib/hostchecks.ts")).href);

test("each metric needs the agent protocol core expects", () => {
  assert.equal(mod.hostTargetMinProtocol("cpu"), 2);
  assert.equal(mod.hostTargetMinProtocol("disk"), 2);
  assert.equal(mod.hostTargetMinProtocol("load"), 4);
  assert.equal(mod.hostTargetMinProtocol("load15"), 4);
  assert.equal(mod.hostTargetMinProtocol("swap"), 5);
  assert.equal(mod.hostTargetMinProtocol("inodes"), 5);
});

test("labels are parsed as key=value pairs", () => {
  assert.deepEqual({ ...mod.parseLabels("host=db1, zone=a") }, { host: "db1", zone: "a" });
  assert.equal(mod.parseLabels("host"), null);
  assert.equal(mod.parseLabels("host="), null);
  assert.equal(mod.parseLabels("=x"), null);
});

test("an agent that is too old for the metric is named before the check is made", () => {
  const agents = [
    { labels: { host: "old" }, protocol_minor: 3, state: "active" },
    { labels: { host: "new" }, protocol_minor: 5, state: "active" },
    { labels: { host: "gone" }, protocol_minor: 1, state: "revoked" },
  ];
  assert.match(mod.tooOldFor("load", { host: "old" }, agents), /too old/);
  assert.match(mod.tooOldFor("swap", { host: "old" }, agents), /protocol 5/);
  assert.equal(mod.tooOldFor("cpu", { host: "old" }, agents), "");
  assert.equal(mod.tooOldFor("swap", { host: "new" }, agents), "");
  assert.equal(mod.tooOldFor("swap", { host: "gone" }, agents), "", "a revoked agent is not the machine");
  assert.equal(mod.tooOldFor("swap", { host: "nobody" }, agents), "", "no match is the server's to report");
  assert.equal(mod.tooOldFor("swap", null, agents), "");
  assert.equal(mod.tooOldFor("swap", {}, agents), "");
});
