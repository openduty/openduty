/* OpenDuty service worker.
 *
 * It does three things and nothing else: show a notification when the server pushes a page, act on a tap, and
 * keep this device's push subscription registered when the browser replaces it.
 * It caches nothing and intercepts no requests, so the app always loads fresh from your own instance.
 *
 * The push message is encrypted for this browser alone (RFC 8291). Its JSON, written by notify/webpush.go:
 *   { v, incident, urgency: "high"|"low", title, url, ack?, snooze? }
 * url, ack and snooze are paths on this origin. ack and snooze are the same signed, expiring links a chat
 * message would carry; this worker holds no login, so they are how it can act at all.
 */
"use strict";

var APP = "/app/";
var ACK_PATH = /^\/a\/[A-Za-z0-9_.~-]{1,512}$/;
var URL_PATH = /^\/app\/[A-Za-z0-9_\-./?=&%]{0,300}$/;

// safe returns v when it is a path of the expected shape that stays where it says: ".." would let
// "/app/../x" or "/a/.." resolve to somewhere else on this origin.
function safe(v, shape) {
  return typeof v === "string" && shape.test(v) && v.indexOf("..") === -1 ? v : "";
}

// describe turns a push payload into notification text and options. It never throws: Chrome and Safari
// require every push to show something, so a message that cannot be read still shows a generic page.
function describe(raw) {
  var p = {};
  try {
    p = raw && typeof raw === "object" ? raw : {};
  } catch (e) {
    p = {};
  }
  var high = p.urgency === "high";
  var incident = typeof p.incident === "string" && p.incident ? p.incident.slice(0, 64) : "";
  var title = typeof p.title === "string" && p.title.trim() ? p.title.slice(0, 160) : "OpenDuty alert";
  var url = safe(p.url, URL_PATH) || APP + "incidents/";
  var ack = safe(p.ack, ACK_PATH);
  var snooze = safe(p.snooze, ACK_PATH);
  var actions = [];
  if (ack) actions.push({ action: "ack", title: "Acknowledge" });
  if (snooze) actions.push({ action: "snooze", title: "Snooze 1h" });
  var test = p.test === true;
  return {
    title: title,
    options: {
      body: test ? "Notifications are working on this device." : high ? "High urgency. Tap to open." : "Low urgency. Tap to open.",
      icon: APP + "icon-192.png",
      // One notification per incident: a repeat page replaces it and rings again.
      tag: incident ? "incident-" + incident : test ? "test" : "openduty",
      renotify: true,
      // Stay on screen until dealt with, and buzz, only for a page that should wake someone.
      requireInteraction: high,
      vibrate: high ? [300, 150, 300, 150, 600] : [120],
      actions: actions,
      data: { incident: incident, title: title, url: url, ack: ack, snooze: snooze },
    },
  };
}

function parse(event) {
  try {
    return event.data ? event.data.json() : {};
  } catch (e) {
    return {};
  }
}

// act posts to a signed link and reports what happened in a short-lived notification.
function act(d, kind) {
  var path = kind === "snooze" ? d.snooze : d.ack;
  var past = kind === "snooze" ? "Snoozed for an hour" : "Acknowledged";
  var tag = d.incident ? "incident-" + d.incident : "openduty";
  var report = function (title, body, ok) {
    return self.registration
      .showNotification(title, {
        body: body,
        icon: APP + "icon-192.png",
        tag: tag,
        renotify: false,
        data: { incident: d.incident, title: d.title, url: d.url, ack: "", snooze: "" },
      })
      .then(function () {
        if (!ok) return; // a failure stays until read; a success clears itself
        return new Promise(function (resolve) {
          setTimeout(resolve, 4000);
        }).then(function () {
          return self.registration.getNotifications({ tag: tag }).then(function (list) {
            list.forEach(function (n) {
              n.close();
            });
          });
        });
      });
  };
  return fetch(self.location.origin + path, { method: "POST", credentials: "omit", cache: "no-store" }).then(
    function (r) {
      if (r.ok) return report(past, d.title, true);
      return report("Could not " + (kind === "snooze" ? "snooze" : "acknowledge"), "Tap to open the incident.", false);
    },
    function () {
      return report("Could not " + (kind === "snooze" ? "snooze" : "acknowledge"), "No connection. Tap to open the incident.", false);
    }
  );
}

// open focuses a window of the app on the incident, or opens one.
function open(d) {
  var target = new URL(d.url || APP + "incidents/", self.location.origin).href;
  return self.clients.matchAll({ type: "window", includeUncontrolled: true }).then(function (list) {
    for (var i = 0; i < list.length; i++) {
      var c = list[i];
      if (c.url.indexOf(self.location.origin + APP) === 0) {
        return c.focus().then(function (f) {
          return f && f.navigate ? f.navigate(target).catch(function () {}) : undefined;
        });
      }
    }
    return self.clients.openWindow(target);
  });
}

// ---- the browser replaced the push subscription ----
//
// Browsers may rotate a subscription ("pushsubscriptionchange"); the old one then stops delivering. The worker holds
// no login, so the page leaves it what it needs in IndexedDB when notifications are enabled: the contact method id,
// the endpoint in use, the application server key, a label, and a renewal token. The token is bound to that one
// contact method and endpoint, so it can replace this subscription and do nothing else, and it changes every time.

var DB = "od-push";
var KV = "kv";
var RENEW = "/api/v1/webpush/renew";

function store(mode, fn) {
  return new Promise(function (resolve, reject) {
    var open = indexedDB.open(DB, 1);
    open.onupgradeneeded = function () {
      open.result.createObjectStore(KV);
    };
    open.onerror = function () {
      reject(open.error);
    };
    open.onsuccess = function () {
      var tx = open.result.transaction(KV, mode);
      var result;
      try {
        result = fn(tx.objectStore(KV));
      } catch (e) {
        reject(e);
        return;
      }
      tx.oncomplete = function () {
        open.result.close();
        resolve(result && "result" in result ? result.result : undefined);
      };
      tx.onerror = function () {
        reject(tx.error);
      };
    };
  });
}

function readRenewal() {
  return store("readonly", function (os) {
    return os.get("renewal");
  });
}

function writeRenewal(v) {
  return store("readwrite", function (os) {
    return os.put(v, "renewal");
  });
}

function keyBytes(b64url) {
  var raw = atob(b64url.replace(/-/g, "+").replace(/_/g, "/")); // atob accepts the unpadded form
  var out = new Uint8Array(raw.length);
  for (var i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i);
  return out;
}

// renew re-subscribes (when the browser has not already) and tells the server, which swaps the subscription.
// It resolves to "renewed", "skipped" (nothing to renew: notifications were never enabled here) or "failed".
function renew(event) {
  return readRenewal().then(function (rec) {
    if (!rec || !rec.id || !rec.token || !rec.endpoint || !rec.key) return "skipped";
    var fresh = event.newSubscription
      ? Promise.resolve(event.newSubscription)
      : self.registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: keyBytes(rec.key) });
    return fresh.then(function (sub) {
      var j = sub.toJSON();
      var body = JSON.stringify({ contact_method_id: rec.id, old_endpoint: rec.endpoint, token: rec.token, endpoint: j.endpoint, keys: j.keys, label: rec.label || "" });
      return fetch(self.location.origin + RENEW, { method: "POST", credentials: "omit", cache: "no-store", headers: { "Content-Type": "application/json" }, body: body }).then(
        function (r) {
          if (!r.ok) return "failed";
          return r.json().then(function (out) {
            if (!out || typeof out.renew_token !== "string") return "failed";
            return writeRenewal({ id: rec.id, endpoint: j.endpoint, token: out.renew_token, key: rec.key, label: rec.label }).then(function () {
              return "renewed";
            });
          });
        },
        function () {
          return "failed";
        }
      );
    });
  }).catch(function () {
    return "failed";
  });
}

self.addEventListener("install", function () {
  self.skipWaiting();
});
self.addEventListener("activate", function (event) {
  event.waitUntil(self.clients.claim());
});

self.addEventListener("push", function (event) {
  var n = describe(parse(event));
  event.waitUntil(self.registration.showNotification(n.title, n.options));
});

self.addEventListener("notificationclick", function (event) {
  event.notification.close();
  var d = event.notification.data || {};
  if (event.action === "ack" && d.ack) return event.waitUntil(act(d, "ack"));
  if (event.action === "snooze" && d.snooze) return event.waitUntil(act(d, "snooze"));
  event.waitUntil(open(d));
});

self.addEventListener("pushsubscriptionchange", function (event) {
  event.waitUntil(renew(event));
});

// Exposed for the Node test (web/test/sw.test.mjs); a browser worker has no `module`.
if (typeof module !== "undefined") module.exports = { describe: describe, act: act, open: open, renew: renew };
