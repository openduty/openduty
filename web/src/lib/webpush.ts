// Browser side of Web Push. Everything here runs only in the browser; nothing touches the network
// except the push subscription itself, which goes to the browser's own push service.

export const SW_URL = "/app/sw.js";
export const SW_SCOPE = "/app/";
const STORE = "od.webpush"; // the contact method id of this browser's subscription

export type Support = "yes" | "no" | "ios-install";

export function isStandalone(): boolean {
  return window.matchMedia("(display-mode: standalone)").matches || (navigator as Navigator & { standalone?: boolean }).standalone === true;
}

// iPhones and iPads only expose push to a page that was added to the Home Screen, so a plain Safari tab
// reports no support. Say what to do instead of showing a dead button.
export function support(): Support {
  if ("serviceWorker" in navigator && "PushManager" in window && "Notification" in window) return "yes";
  const ios = /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
  return ios && !isStandalone() ? "ios-install" : "no";
}

// deviceLabel names this browser for the contact list, for example "Chrome on Android".
export function deviceLabel(ua: string = navigator.userAgent): string {
  const browser = /Edg\//.test(ua) ? "Edge" : /OPR\//.test(ua) ? "Opera" : /Firefox\//.test(ua) ? "Firefox"
    : /Chrome\/|CriOS\//.test(ua) ? "Chrome" : /Safari\//.test(ua) ? "Safari" : "Browser";
  const os = /Android/.test(ua) ? "Android" : /iPhone|iPad|iPod/.test(ua) ? "iOS" : /Windows/.test(ua) ? "Windows"
    : /Mac OS X|Macintosh/.test(ua) ? "macOS" : /CrOS/.test(ua) ? "ChromeOS" : /Linux/.test(ua) ? "Linux" : "";
  return os ? `${browser} on ${os}` : browser;
}

export function keyBytes(b64url: string): Uint8Array<ArrayBuffer> {
  const pad = "=".repeat((4 - (b64url.length % 4)) % 4);
  const raw = atob((b64url + pad).replace(/-/g, "+").replace(/_/g, "/"));
  const out = new Uint8Array(new ArrayBuffer(raw.length));
  for (let i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

function sameKey(a: ArrayBuffer | null, b: Uint8Array): boolean {
  if (!a || a.byteLength !== b.length) return false;
  const x = new Uint8Array(a);
  return x.every((v, i) => v === b[i]);
}

export const remembered = {
  get: (): string => { try { return localStorage.getItem(STORE) ?? ""; } catch { return ""; } },
  set: (id: string) => { try { localStorage.setItem(STORE, id); } catch { /* private mode: the list still works */ } },
  clear: () => { try { localStorage.removeItem(STORE); } catch { /* ignore */ } },
};

// current reports this browser's push subscription, without asking for anything.
export async function current(): Promise<{ endpoint: string | null; permission: NotificationPermission }> {
  const reg = await navigator.serviceWorker.getRegistration(SW_SCOPE);
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  return { endpoint: sub?.endpoint ?? null, permission: Notification.permission };
}

// subscribe asks permission, registers the worker and subscribes with the server's key. A subscription
// made with a different key (the instance's key was replaced) is dropped first: it could never be used.
export async function subscribe(publicKey: string): Promise<PushSubscriptionJSON> {
  if ((await Notification.requestPermission()) !== "granted") {
    throw new Error("Notifications are blocked for this site. Allow them in the browser's site settings, then try again.");
  }
  const reg = await navigator.serviceWorker.register(SW_URL, { scope: SW_SCOPE });
  await navigator.serviceWorker.ready;
  const key = keyBytes(publicKey);
  let sub = await reg.pushManager.getSubscription();
  if (sub && !sameKey(sub.options.applicationServerKey, key)) {
    await sub.unsubscribe();
    sub = null;
  }
  sub ??= await reg.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key });
  return sub.toJSON();
}

export async function unsubscribe(): Promise<void> {
  const reg = await navigator.serviceWorker.getRegistration(SW_SCOPE);
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  await sub?.unsubscribe();
}

// ---- what the service worker needs to keep this device subscribed ----
//
// When the browser replaces a push subscription the worker has no login, so it cannot register the new one by
// itself. This record, in IndexedDB (shared with the worker), is what it uses: the contact method, the endpoint and
// a renewal token that only works for that one pair, the server's key to subscribe with, and a label.

export type Renewal = { id: string; endpoint: string; token: string; key: string; label: string };
const DB = "od-push";
const KV = "kv";

function idb<T>(mode: IDBTransactionMode, fn: (os: IDBObjectStore) => IDBRequest<T>): Promise<T> {
  return new Promise((resolve, reject) => {
    const open = indexedDB.open(DB, 1);
    open.onupgradeneeded = () => { open.result.createObjectStore(KV); };
    open.onerror = () => reject(open.error);
    open.onsuccess = () => {
      const db = open.result;
      const tx = db.transaction(KV, mode);
      const req = fn(tx.objectStore(KV));
      tx.oncomplete = () => { db.close(); resolve(req.result); };
      tx.onerror = () => { db.close(); reject(tx.error); };
    };
  });
}

export const renewal = {
  get: async (): Promise<Renewal | null> => {
    try { return (await idb<Renewal | undefined>("readonly", (os) => os.get("renewal"))) ?? null; } catch { return null; }
  },
  set: async (r: Renewal): Promise<void> => {
    try { await idb("readwrite", (os) => os.put(r, "renewal")); } catch { /* private mode: the device works until the browser rotates its subscription */ }
  },
  clear: async (): Promise<void> => {
    try { await idb("readwrite", (os) => os.delete("renewal")); } catch { /* ignore */ }
  },
};

// currentJSON is this browser's subscription as the server stores it, or null when there is none.
export async function currentJSON(): Promise<PushSubscriptionJSON | null> {
  const reg = await navigator.serviceWorker.getRegistration(SW_SCOPE);
  const sub = reg ? await reg.pushManager.getSubscription() : null;
  return sub ? sub.toJSON() : null;
}
