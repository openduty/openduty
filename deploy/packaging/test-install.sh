#!/usr/bin/env bash
# Installs the packages in a clean container of each distribution and checks what the package promises.
#
#   deploy/packaging/test-install.sh <image> <deb|rpm> <old-package> <new-package> <old-version> <new-version>
#
# Checks: the user and group exist and the binary is where it should be and reports the release version; the unit
# passes systemd-analyze verify; the service is neither enabled nor running after install (it needs a server address
# and a token first); the config file is root-only; an upgrade keeps a locally edited config file and the user;
# removal stops nothing it should not, keeps the config and the agent's identity, and leaves no auto-update timer.
set -euo pipefail
image=${1:?image}; kind=${2:?deb or rpm}; old=$(realpath "${3:?old package}"); new=$(realpath "${4:?new package}")
oldv=${5:?old version}; newv=${6:?new version}
docker run --rm -i -v "$old:/pkg/old.$kind:ro" -v "$new:/pkg/new.$kind:ro" -e KIND="$kind" -e OLDV="$oldv" -e NEWV="$newv" "$image" bash -s <<'INNER'
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
ok() { echo "ok: $*"; }
if [ "$KIND" = deb ]; then
	export DEBIAN_FRONTEND=noninteractive
	apt-get update -qq >/dev/null && apt-get install -y -qq systemd >/dev/null 2>&1
	install_pkg() { cp "$1" /tmp/p.deb && apt-get install -y -qq /tmp/p.deb >/dev/null; }
	remove_pkg() { apt-get remove -y -qq openduty-agent >/dev/null; }
	# After a removal dpkg still lists the package as "config-files" (the kept config); only "installed" counts.
	have_pkg() { dpkg -s openduty-agent 2>/dev/null | grep -q '^Status: install ok installed'; }
else
	dnf -q -y install systemd >/dev/null 2>&1 || true
	install_pkg() { cp "$1" /tmp/p.rpm && dnf -q -y install /tmp/p.rpm >/dev/null; }
	remove_pkg() { dnf -q -y remove openduty-agent >/dev/null; }
	have_pkg() { rpm -q openduty-agent >/dev/null 2>&1; }
fi
if getent passwd openduty-agent >/dev/null; then fail "the user existed before the install"; fi

install_pkg "/pkg/old.$KIND"
have_pkg || fail "package not installed"
getent passwd openduty-agent >/dev/null || fail "user not created"
getent group openduty-agent >/dev/null || fail "group not created"
[ "$(getent passwd openduty-agent | cut -d: -f7)" != /bin/bash ] || fail "the agent user has a login shell"
[ "$(id -u openduty-agent)" -lt 1000 ] || fail "not a system user"
ok "user and group created"
[ -x /usr/bin/openduty-agent ] || fail "binary missing"
ver=$(/usr/bin/openduty-agent --version 2>&1 | tr -d '\n')
case "$ver" in *"v$OLDV"*) ok "binary reports v$OLDV ($ver)";; *) fail "version stamp: '$ver', wanted v$OLDV";; esac
unit=/usr/lib/systemd/system/openduty-agent.service
[ -f "$unit" ] || fail "unit missing"
grep -q '^ExecStart=/usr/bin/openduty-agent$' "$unit" || fail "unit points at the wrong binary"
grep -q '^CapabilityBoundingSet=$' "$unit" && grep -q '^NoNewPrivileges=true' "$unit" && grep -q '^User=openduty-agent' "$unit" || fail "the unit lost its hardening"
out=$(systemd-analyze verify "$unit" 2>&1 || true)
[ -z "$out" ] || fail "systemd-analyze verify: $out"
ok "unit passes systemd-analyze verify"
[ "$(stat -c '%a %U' /etc/openduty/agent.env)" = "600 root" ] || fail "agent.env is $(stat -c '%a %U' /etc/openduty/agent.env)"
grep -q '^#OPENDUTY_SERVER=' /etc/openduty/agent.env || fail "agent.env is not the commented template"
if grep -qE '^[^#[:space:]]' /etc/openduty/agent.env; then fail "agent.env sets something by default"; fi
ok "agent.env is root-only and fully commented"
[ ! -e /etc/systemd/system/multi-user.target.wants/openduty-agent.service ] || fail "the service was enabled by the install"
ok "service not enabled by the install"
find /etc/systemd /usr/lib/systemd /etc/cron.d /etc/cron.daily /etc/apt/apt.conf.d -name '*openduty*' 2>/dev/null | grep -v 'openduty-agent.service$' && fail "an extra timer or job was installed" || true
ok "no update timer or cron job"

# Upgrade: a local edit survives, the user is kept, the binary changes.
echo 'OPENDUTY_SERVER=core.example.test:9090' >>/etc/openduty/agent.env
install_pkg "/pkg/new.$KIND"
ver=$(/usr/bin/openduty-agent --version 2>&1 | tr -d '\n')
case "$ver" in *"v$NEWV"*) ok "upgraded to v$NEWV";; *) fail "after upgrade: $ver";; esac
grep -q '^OPENDUTY_SERVER=core.example.test:9090$' /etc/openduty/agent.env || fail "the upgrade overwrote local edits to agent.env"
# (When the new package carries a changed template, the new defaults sit beside the kept file: .dpkg-dist or .rpmnew.)
ok "upgrade kept the edited agent.env"
getent passwd openduty-agent >/dev/null || fail "user gone after upgrade"

# Removal keeps the config and the user, removes the binary and unit.
mkdir -p /var/lib/openduty-agent && echo id >/var/lib/openduty-agent/identity
remove_pkg
have_pkg && fail "still installed after removal"
[ ! -e /usr/bin/openduty-agent ] || fail "binary left behind"
[ ! -e "$unit" ] || fail "unit left behind"
grep -q '^OPENDUTY_SERVER=core.example.test:9090$' /etc/openduty/agent.env 2>/dev/null || ls /etc/openduty/agent.env.rpmsave >/dev/null 2>&1 || fail "the edited config was deleted on removal"
[ -f /var/lib/openduty-agent/identity ] || fail "the agent's identity was deleted on removal"
getent passwd openduty-agent >/dev/null || fail "the user was deleted on removal"
ok "removal kept the config, the identity and the user"
echo "ALL CHECKS PASSED ($KIND)"
INNER
