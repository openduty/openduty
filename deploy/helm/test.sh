#!/usr/bin/env bash
# Chart tests: render the chart in each Web Push mode and check what the pods get. Needs helm and python3 with PyYAML.
set -euo pipefail
cd "$(dirname "$0")"
chart=openduty
base=(--set existingSecret=ci)

render() { helm template ci "$chart" "${base[@]}" "$@"; }

check() { # name, python assertion over the list of rendered documents `docs`
  local name=$1; shift
  python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
pods = {d["metadata"]["name"]: d["spec"]["template"]["spec"] for d in docs if d.get("kind") == "Deployment"}
def env(p): return {e["name"]: e for c in p["containers"] for e in c.get("env", [])}
'"$1" || { echo "FAIL: $name" >&2; exit 1; }
  echo "ok: $name"
}

# 1. Off by default: no key variables, no volume.
render | check "web push off by default" '
for n in ("ci-core", "ci-timer", "ci-notify"):
    p = pods[n]
    assert not [k for k in env(p) if k.startswith("OPENDUTY_WEBPUSH")], n
    assert not p.get("volumes"), n
    assert not any(c.get("volumeMounts") for c in p["containers"]), n
'

# 2. Key from a Secret: mounted read-only on every pod that uses the common environment, and wired to the key file.
render --set webpush.existingSecret=od-webpush --set webpush.subject=mailto:ops@example.test --set webpush.extraHosts=push.example.test \
  | check "web push key from a mounted Secret" '
for n in ("ci-core", "ci-timer", "ci-notify"):
    p, e = pods[n], env(pods[n])
    assert e["OPENDUTY_WEBPUSH_KEY_FILE"]["value"] == "/etc/openduty/webpush/webpush.pem", n
    assert e["OPENDUTY_WEBPUSH_SUBJECT"]["value"] == "mailto:ops@example.test", n
    assert e["OPENDUTY_WEBPUSH_EXTRA_HOSTS"]["value"] == "push.example.test", n
    assert "OPENDUTY_WEBPUSH_KEY" not in e, n
    vol = [v for v in p["volumes"] if v["name"] == "webpush-key"]
    assert len(vol) == 1 and vol[0]["secret"]["secretName"] == "od-webpush", n
    assert vol[0]["secret"]["items"] == [{"key": "webpush.pem", "path": "webpush.pem"}], n
    m = [m for c in p["containers"] for m in c["volumeMounts"] if m["name"] == "webpush-key"]
    assert len(m) == 1 and m[0]["readOnly"] is True and m[0]["mountPath"] == "/etc/openduty/webpush", n
    assert p["containers"][0]["securityContext"]["readOnlyRootFilesystem"] is True, n
'

# 3. A different key name in the Secret.
render --set webpush.existingSecret=od-webpush --set webpush.subject=https://example.test/contact --set webpush.secretKey=vapid.pem \
  | check "custom key name in the Secret" '
e = env(pods["ci-core"])
assert e["OPENDUTY_WEBPUSH_KEY_FILE"]["value"] == "/etc/openduty/webpush/vapid.pem"
assert pods["ci-core"]["volumes"][0]["secret"]["items"][0]["key"] == "vapid.pem"
'

# 4. The inline key through extraEnv still works, and mounts nothing.
render --set 'extraEnv[0].name=OPENDUTY_WEBPUSH_KEY' --set 'extraEnv[0].value=pem' --set 'extraEnv[1].name=OPENDUTY_WEBPUSH_SUBJECT' --set 'extraEnv[1].value=mailto:a@b.test' \
  | check "inline key through extraEnv" '
for n in ("ci-core", "ci-notify"):
    e = env(pods[n])
    assert "OPENDUTY_WEBPUSH_KEY" in e and "OPENDUTY_WEBPUSH_KEY_FILE" not in e, n
    assert not pods[n].get("volumes"), n
'

# 5. Mistakes fail at render time with a clear message, not at pod start.
expect_fail() { # name, expected message fragment, helm args...
  local name=$1 want=$2; shift 2
  if out=$(render "$@" 2>&1); then echo "FAIL: $name rendered" >&2; exit 1; fi
  grep -q "$want" <<<"$out" || { echo "FAIL: $name: wrong message: $out" >&2; exit 1; }
  echo "ok: $name"
}
expect_fail "Secret without a subject" "webpush.subject is required" --set webpush.existingSecret=od-webpush
expect_fail "both ways at once" "not both" --set webpush.existingSecret=od-webpush --set webpush.subject=mailto:a@b.test \
  --set 'extraEnv[0].name=OPENDUTY_WEBPUSH_KEY' --set 'extraEnv[0].value=pem'

helm lint "$chart" "${base[@]}" --set webpush.existingSecret=od-webpush --set webpush.subject=mailto:a@b.test >/dev/null
echo "ok: helm lint with the Secret"
