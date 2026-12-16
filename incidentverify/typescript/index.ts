import { secp256k1 } from "@noble/curves/secp256k1.js";
import { sha256 } from "@noble/hashes/sha2.js";
import { ripemd160 } from "@noble/hashes/legacy.js";
import { keccak_256 } from "@noble/hashes/sha3.js";
import { concatBytes, utf8ToBytes } from "@noble/hashes/utils.js";
import { base64, bech32, hex } from "@scure/base";

export interface Key {
  key_id: string;
  issuer: string;
  scheme: "eip712" | "adr36";
  public_key: string;
  cosmos_prefix?: string;
  retired_at?: string | null;
  revoked_at?: string | null;
}

export interface Snapshot {
  issuer: string;
  keys: Key[];
}

const fields = [
  "schema", "issuer", "event_id", "incident_id", "sequence", "network", "service",
  "event", "severity", "status", "summary", "issued_at", "expires_at", "previous_event_hash",
] as const;
type Field = typeof fields[number];
export type Announcement = {
  [K in Field]: K extends "sequence" | "issued_at" | "expires_at" ? number : string
};

export interface Result {
  authentic: boolean;
  fresh: boolean;
  code: "ok" | "expired" | "not_yet_valid" | "retired_key" | "invalid_trust" |
    "missing_history" | "invalid_envelope" | "wrong_issuer" | "wrong_network" |
    "unknown_key" | "revoked_key" | "invalid_signature" | "invalid_history" | "invalid_time";
  latest?: Announcement;
}

const uuid = /^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$/;
const issuer = /^https:\/\/([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(\/[a-z0-9][a-z0-9_-]{0,62})?$/;
const numeric = new Set(["sequence", "issued_at", "expires_at"]);

function parse(raw: string) {
  const { payload: a, key_id, signature } = JSON.parse(raw) as {
    payload: Announcement; key_id: string; signature: string;
  };
  if (typeof key_id !== "string" || typeof signature !== "string" ||
      !fields.every(k => numeric.has(k) ? Number.isSafeInteger(a[k]) : typeof a[k] === "string") ||
      a.schema !== "openduty.incident.v1" || a.issuer.length > 255 || !issuer.test(a.issuer) ||
      !uuid.test(a.event_id) || !uuid.test(a.incident_id) || a.event_id === a.incident_id ||
      !/^(eip155:[1-9][0-9]{0,31}|cosmos:[a-zA-Z0-9_-]{1,32})$/.test(a.network) ||
      !/^[a-z0-9][a-z0-9-]{0,62}$/.test(a.service) ||
      a.sequence < 1 || a.issued_at <= 0 || a.expires_at <= a.issued_at ||
      (a.sequence === 1 ? a.event !== "opened" || a.previous_event_hash !== "" :
        !["updated", "resolved"].includes(a.event) || !/^[a-f0-9]{64}$/.test(a.previous_event_hash)) ||
      !["info", "warning", "error", "critical"].includes(a.severity) ||
      (a.event === "resolved" ? a.status !== "operational" : !["degraded", "outage"].includes(a.status)) ||
      !a.summary || utf8ToBytes(a.summary).length > 1024 ||
      /\p{Cc}|\p{Cs}|^\p{White_Space}|\p{White_Space}$/u.test(a.summary)) return;

  const canonical = JSON.stringify(a, [...fields]).replace(/[<>&\u2028\u2029]/g,
    c => "\\u" + c.charCodeAt(0).toString(16).padStart(4, "0"));
  // Count separators outside strings to catch duplicate or extra envelope keys.
  const separators = raw.replace(/"(?:[^"\\]|\\.)*"/g, "").split(":").length - 1;
  const bytes = utf8ToBytes(canonical);
  if (separators !== fields.length + 3 || !raw.includes(canonical) || bytes.length > 8192) return;
  return { a, key_id, signature, bytes };
}

const hash = (s: string) => keccak_256(utf8ToBytes(s));
const domain = keccak_256(concatBytes(
  hash("EIP712Domain(string name,string version)"), hash("OpenDuty Incident"), hash("1")));
const typeHash = hash("Announcement(" + fields.map(k =>
  (numeric.has(k) ? "uint64 " : "string ") + k).join(",") + ")");

function digest(a: Announcement) {
  const words = fields.map(k => {
    const value = a[k];
    if (typeof value === "string") return hash(value);
    const word = new Uint8Array(32);
    new DataView(word.buffer).setBigUint64(24, BigInt(value));
    return word;
  });
  return keccak_256(concatBytes(Uint8Array.of(25, 1), domain,
    keccak_256(concatBytes(typeHash, ...words))));
}

type Envelope = NonNullable<ReturnType<typeof parse>>;

function validSignature(key: Key, event: Envelope) {
  const pub = hex.decode(key.public_key);
  const sig = base64.decode(event.signature);
  if (pub.length !== 33 || base64.encode(sig) !== event.signature) return false;
  if (key.scheme === "eip712") {
    if (key.cosmos_prefix || sig.length !== 65 || ![27, 28].includes(sig[64])) return false;
    const compact = secp256k1.Signature.fromBytes(sig.slice(0, 64));
    if (compact.hasHighS()) return false;
    const recovered = compact.addRecoveryBit(sig[64] - 27).recoverPublicKey(digest(event.a));
    return recovered.equals(secp256k1.Point.fromBytes(pub));
  }
  const prefix = key.cosmos_prefix;
  if (key.scheme !== "adr36" || !prefix || !/^[a-z][a-z0-9]{0,50}$/.test(prefix) || sig.length !== 64) return false;
  const signer = bech32.encode(prefix, bech32.toWords(ripemd160(sha256(pub))));
  const doc = JSON.stringify({
    account_number: "0", chain_id: "", fee: { amount: [], gas: "0" }, memo: "",
    msgs: [{ type: "sign/MsgSignData", value: { data: base64.encode(event.bytes), signer } }],
    sequence: "0",
  });
  return secp256k1.verify(sig, utf8ToBytes(doc), pub, { lowS: true, format: "compact", prehash: true });
}

export function verify(trusted: Snapshot, network: string, now: number, ...envelopes: Uint8Array[]): Result {
  const fail = (code: Result["code"]): Result => ({ authentic: false, fresh: false, code });
  if (!Number.isSafeInteger(now)) return fail("invalid_time");
  if (!Array.isArray(trusted?.keys) || typeof trusted.issuer !== "string" ||
      trusted.issuer.length > 255 || !issuer.test(trusted.issuer)) return fail("invalid_trust");
  const keys = new Map<string, Key>();
  for (const key of trusted.keys) {
    if (!key || typeof key.key_id !== "string" || !uuid.test(key.key_id) ||
        key.issuer !== trusted.issuer || keys.has(key.key_id)) return fail("invalid_trust");
    keys.set(key.key_id, key);
  }
  const seen = new Set<string>();
  let previous: Envelope | undefined;
  let retired = false;
  for (const raw of envelopes) {
    let event;
    try {
      event = parse(new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(raw));
    } catch { return fail("invalid_envelope"); }
    if (!event) return fail("invalid_envelope");
    const { a } = event;
    if (a.issuer !== trusted.issuer) return fail("wrong_issuer");
    if (a.network !== network) return fail("wrong_network");
    const key = keys.get(event.key_id);
    if (!key) return fail("unknown_key");
    if (key.revoked_at != null) return fail("revoked_key");
    try {
      if (!validSignature(key, event)) return fail("invalid_signature");
    } catch { return fail("invalid_signature"); }
    if (seen.has(a.event_id) || a.sequence !== seen.size + 1) return fail("invalid_history");
    if (previous) {
      const p = previous.a;
      if (p.incident_id !== a.incident_id || p.service !== a.service ||
          p.event === "resolved" || p.issued_at > a.issued_at ||
          hex.encode(sha256(previous.bytes)) !== a.previous_event_hash) return fail("invalid_history");
    }
    seen.add(a.event_id);
    previous = event;
    retired = key.retired_at != null;
  }
  if (!previous) return fail("missing_history");
  const latest = previous.a;
  const fresh = now >= latest.issued_at && now < latest.expires_at;
  return { authentic: true, fresh, latest,
    code: retired ? "retired_key" : fresh ? "ok" : now < latest.issued_at ? "not_yet_valid" : "expired" };
}
