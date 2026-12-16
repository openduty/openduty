import { secp256k1 } from "@noble/curves/secp256k1.js";
import assert from "node:assert/strict";
import { readFileSync as read } from "node:fs";
import { verify } from "./dist/index.js";

const shared = "../../internal/broadcast/testdata/";
const trust = JSON.parse(read("../testdata/trust.json"));
const open = read("../testdata/open.json");
const update = read("../testdata/update.json");
const raw = read(shared + "opened.json", "utf8");
const { network, issued_at, expires_at } = JSON.parse(raw);
const eth = JSON.parse(read(shared + "eip712.json"));
const adr = JSON.parse(read(shared + "adr36.json"));
assert.equal(trust.keys[0].public_key, eth.publicKey);
assert.equal(trust.keys[1].public_key, Buffer.from(adr.publicKey, "base64").toString("hex"));
assert.equal(JSON.parse(open).signature, adr.signature);
assert(open.includes(raw));
for (const v of eth.vectors) {
  function envelope(sig) {
    const payload = raw.replace(network, v.network);
    const signature = Buffer.from(sig, "hex").toString("base64");
    return Buffer.from(`{"payload":${payload},"key_id":"${trust.keys[0].key_id}","signature":"${signature}"}`);
  }
  assert.equal(verify(trust, v.network, issued_at, envelope(v.signature)).code, "ok");
  assert.equal(verify(trust, v.network, issued_at, envelope(v.wrongDomain)).code, "invalid_signature");
}
const check = (...events) => verify(trust, network, expires_at, ...events);
assert.equal(check(open, update).code, "ok");
// A separately signed opening for the same incident has a different hash.
const alternate = raw.replace("RPC", "API");
const doc = adr.signBytes.replace(Buffer.from(raw).toString("base64"), Buffer.from(alternate).toString("base64"));
const sig = secp256k1.sign(Buffer.from(doc), new Uint8Array(32).fill(1), { prehash: true, format: "compact" });
const fork = Buffer.from(open.toString().replace(raw, alternate).replace(adr.signature, Buffer.from(sig).toString("base64")));
assert.equal(check(fork).code, "expired");
assert.equal(check(fork, update).code, "invalid_history");
assert.equal(check(update).code, "invalid_history");
assert.equal(check(open, open).code, "invalid_history");
assert.equal(check(open).code, "expired");
assert(check(open).authentic && !check(open).fresh);
assert.equal(verify(trust, network, issued_at - 1, open).code, "not_yet_valid");
assert.equal(verify(trust, "eip155:1", issued_at, open).code, "wrong_network");
assert.equal(check(Buffer.from(open.toString().replace("RPC", "rpc"))).code, "invalid_signature");
assert.equal(check(Buffer.from(open.toString().replace('"schema"', ' "schema"'))).code, "invalid_envelope");
assert.equal(check(Buffer.from(open.toString().replace('"key_id"', '"key_id":"","key_id"'))).code, "invalid_envelope");
const other = structuredClone(trust);
other.issuer = other.keys[0].issuer = other.keys[1].issuer = "https://other.example.org";
assert.equal(verify(other, network, issued_at, open).code, "wrong_issuer");
assert.equal(verify({ ...trust, keys: [{ ...trust.keys[1], public_key: eth.publicKey }] },
  network, issued_at, open).code, "invalid_signature");
trust.keys[1].retired_at = "2026-12-16T00:00:00Z";
assert.equal(check(open).code, "retired_key");
assert.equal(check(open, update).code, "ok");
trust.keys[1].revoked_at = trust.keys[1].retired_at;
assert.equal(check(open, update).code, "revoked_key");
trust.keys.pop();
assert.equal(check(open).code, "unknown_key");
