#!/usr/bin/env bash
# Verify installation, the authenticated API and a config-preserving upgrade, offline.
set -euo pipefail
cd "$(dirname "$0")/../.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
deploy/packaging/probe-packages.sh v0.0.1 "$work"
cp deploy/packaging/probe.env "$work/changed.env"
echo '# new default' >> "$work/changed.env"
ENV_FILE="$work/changed.env" deploy/packaging/probe-packages.sh v0.0.2 "$work"
arch=$(go env GOARCH)
rpmarch=x86_64
if [ "$arch" = arm64 ]; then rpmarch=aarch64; fi
for image in debian:12 fedora:41; do
  docker run --rm --network none -i -v "$work:/pkgs:ro" -e ARCH="$arch" -e RPMARCH="$rpmarch" "$image" bash -s <<'INNER'
set -euo pipefail
install_version() {
  if command -v dpkg >/dev/null; then
    dpkg --force-confold -i "/pkgs/openduty-probe_${1}_${ARCH}.deb"
  else
    rpm -U "/pkgs/openduty-probe-$1-1.$RPMARCH.rpm"
  fi
  test "$(openduty-probe --version)" = "v$1"
}
install_version 0.0.1
unit=/usr/lib/systemd/system/openduty-probe.service
config=/etc/openduty/probe.env
test "$(stat -c '%a %U' "$config")" = '600 root'
test ! -L /etc/systemd/system/multi-user.target.wants/openduty-probe.service
grep -qx 'User=openduty-probe' "$unit"
grep -qx 'ExecStart=/usr/bin/openduty-probe' "$unit"
test "$(id -u openduty-probe)" -ne 0
echo OPENDUTY_PROBE_LOCATION=test-1 >> "$config"
echo OPENDUTY_PROBE_TOKEN=01234567890123456789012345678901 >> "$config"
install_version 0.0.2
set -a
. "$config"
set +a
test "$OPENDUTY_PROBE_LOCATION" = test-1
chroot --userspec=openduty-probe:openduty-probe / /usr/bin/openduty-probe &
pid=$!
connect() {
  for i in {1..50}; do
    if { exec 3<>/dev/tcp/127.0.0.1/"$1"; } 2>/dev/null; then return; fi
    sleep 0.1
  done
  return 1
}
connect 9187
printf 'GET /healthz HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n' "$OPENDUTY_PROBE_TOKEN" >&3
grep '"location":"test-1"' <&3
export OPENDUTY_PROBE_COORDINATOR='{"max_locations":1,"workers":[{"id":"test-1","city":"Test","provider":"fixture","outbound_ip":"8.8.8.8","url":"http://127.0.0.1:9187","token":"01234567890123456789012345678901"}]}'
unset OPENDUTY_PROBE_TOKEN OPENDUTY_PROBE_LOCATION
chroot --userspec=openduty-probe:openduty-probe / /usr/bin/openduty-probe -port 9188 &
coordinator=$!
connect 9188
printf 'GET /v1/locations HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n' >&3
grep '"healthy":true' <&3
kill "$coordinator"
wait "$coordinator" || true
kill "$pid"
wait "$pid" || true
if command -v dpkg >/dev/null; then dpkg -r openduty-probe; else rpm -e openduty-probe; fi
test ! -e /usr/bin/openduty-probe
test ! -e "$unit"
test -f "$config" || test -f "$config.rpmsave"
INNER
done
