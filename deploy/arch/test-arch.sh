#!/usr/bin/env bash
# Builds both Arch packages with makepkg in an archlinux container and installs them with pacman, then checks what the
# packaging promises: the version is stamped, the unprivileged user is created, the unit passes systemd-analyze verify and
# is neither enabled nor running, agent.env is a protected config file that an upgrade does not overwrite, nothing
# widens the sandbox, there is no update timer, and removal keeps the user and the agent's identity.
#
# Nothing is downloaded from a release: the source package is built from `git archive HEAD` and the -bin package from a
# binary compiled here the same way the release compiles it, with the PKGBUILD's source URLs pointed at those local
# files. Run from anywhere:   deploy/arch/test-arch.sh
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
w=$(mktemp -d)
name=odagt-arch-$$
cleanup() { docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$w"; }
trap cleanup EXIT
ver=9.8.7

# The source package is built from a copy of the working tree (without the web app, which the agent does not use), so the
# test also runs before a commit.
mkdir -p "$w/openduty-$ver"
rsync -a --exclude .git --exclude /web --exclude /data --exclude node_modules "$root/" "$w/openduty-$ver/"
COPYFILE_DISABLE=1 tar --no-xattrs -czf "$w/openduty-agent-$ver.tar.gz" -C "$w" "openduty-$ver"
mkdir -p "$w/in" && cp "$root/LICENSE" "$w/in/LICENSE"
for p in openduty-agent openduty-agent-bin; do "$root/deploy/arch/make-aur.sh" "$p" "$w/$p" >/dev/null; done
cp "$w/openduty-agent-$ver.tar.gz" "$w/openduty-agent/" && cp "$w/in/LICENSE" "$w/openduty-agent-bin/LICENSE"
cp "$root/deploy/systemd/openduty-agent.service" "$w/unit.orig"

# Point each PKGBUILD's remote sources at the local files (a name before :: is the local file name).
for p in openduty-agent openduty-agent-bin; do
	sed -i.orig -E "s/^pkgver=.*/pkgver=$ver/; s/::[^\"']+//g" "$w/$p/PKGBUILD"
done
# The -bin package asks for aarch64 sources too: makepkg only reads the arrays of the architecture it runs on.

# Keep the builder's ownership changes inside the container. A bind mount
# also changes the runner's temp directory, preventing reads and cleanup.
docker run -d --name "$name" archlinux:latest sleep 3600 >/dev/null
docker cp "$w" "$name:/w"
d() { docker exec "$name" bash -c "$1"; }
fail() { echo "FAIL: $*" >&2; exit 1; }

echo "== tools"
d 'pacman -Syu --disable-sandbox --noconfirm --needed go base-devel git namcap systemd sudo >/dev/null'
d 'useradd -m builder && echo "builder ALL=(ALL) NOPASSWD: ALL" >/etc/sudoers.d/b'
# Go builds of this repository need its module cache and the in-tree sources: unpack the working tree where the PKGBUILD looks.
d "cd /w && tar -xzf openduty-agent-$ver.tar.gz"
d "chown -R builder /w"

echo "== the -bin package: a binary compiled the way the release compiles it"
d "cd /w/openduty-$ver && CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X github.com/openduty/openduty/internal/version.Version=v$ver' -o /w/openduty-agent-bin/openduty-agent-$ver-x86_64 ./cmd/openduty-agent && chown builder /w/openduty-agent-bin/*"

for p in openduty-agent openduty-agent-bin; do
	echo "== makepkg $p"
	d "cd /w/$p && su builder -c 'makepkg -f --noconfirm --nodeps 2>&1 | tail -4'"
	d "ls /w/$p/*.pkg.tar.* >/dev/null" || fail "$p: no package was built"
	echo "-- namcap (lint)"
	d "namcap /w/$p/*.pkg.tar.zst 2>&1 | sed 's/^/   /'" || true
	echo "== install $p"
	d "pacman -U --noconfirm /w/$p/*.pkg.tar.zst >/dev/null 2>&1" || fail "$p: pacman -U failed"

	got=$(d "openduty-agent --version 2>&1 | head -1")
	case "$got" in *"v$ver"*) echo "   version: $got" ;; *) fail "$p: the binary reports '$got', not v$ver" ;; esac
	d 'getent passwd openduty-agent' >/dev/null || fail "$p: the openduty-agent user was not created"
	shell=$(d "getent passwd openduty-agent | cut -d: -f7")
	case "$shell" in */nologin) ;; *) fail "$p: the user has a login shell ($shell)" ;; esac
	[ "$(d "stat -c %a /etc/openduty/agent.env")" = 600 ] || fail "$p: agent.env is not mode 600"
	[ "$(d "stat -c %a /usr/bin/openduty-agent")" = 755 ] || fail "$p: the binary is not mode 755"
	out=$(d "systemd-analyze verify /usr/lib/systemd/system/openduty-agent.service 2>&1" || true)
	# A container has no udev or dbus; the only acceptable output is nothing about the unit itself. When Docker is running the
	# amd64 image under emulation (an Apple-silicon laptop), systemd's executability check (AT_EXECVE_CHECK) is not supported
	# and answers "Invalid argument" for any binary: that single message is then ignored. A native run (CI) allows nothing.
	unit_out=$(echo "$out" | grep -i 'openduty-agent.service' || true)
	if [ "$(docker info --format '{{.Architecture}}')" != x86_64 ]; then unit_out=$(echo "$unit_out" | grep -v 'is not executable: Invalid argument' || true); fi
	[ -z "$unit_out" ] || fail "$p: systemd-analyze verify: $out"
	d 'grep -q "^ExecStart=/usr/bin/openduty-agent$" /usr/lib/systemd/system/openduty-agent.service' || fail "$p: ExecStart is not the packaged path"
	# The sandbox must be the same one the deb ships: every hardening line of the repository's unit is in the packaged unit.
	grep -E '^(NoNewPrivileges|ProtectSystem|ProtectHome|PrivateTmp|PrivateDevices|ProtectKernel|ProtectControlGroups|RestrictAddressFamilies|RestrictNamespaces|LockPersonality|MemoryDenyWriteExecute|RestrictRealtime|SystemCallArchitectures|CapabilityBoundingSet|AmbientCapabilities|UMask|User|Group)' "$w/unit.orig" | while read -r line; do
		d "grep -qxF '$line' /usr/lib/systemd/system/openduty-agent.service" || fail "$p: the packaged unit lost: $line"
	done
	[ -z "$(d 'ls /usr/lib/systemd/system/*.timer /etc/systemd/system/*.timer 2>/dev/null | grep -i openduty' || true)" ] || fail "$p: an update timer was installed"
	[ "$(d 'systemctl is-enabled openduty-agent 2>&1 || true')" != enabled ] || fail "$p: the service is enabled after install"
	if d "pacman -Qkk $p 2>&1 | grep -v ': [0-9]* total files, 0 altered files'"; then fail "$p: pacman -Qkk reports altered files"; fi

	echo "== upgrade keeps local edits to agent.env ($p)"
	d 'echo "OPENDUTY_SERVER=core.example.com:9090" >>/etc/openduty/agent.env'
	d "cd /w/$p && sed -i -E 's/^pkgrel=.*/pkgrel=2/' PKGBUILD && su builder -c 'makepkg -f --noconfirm --nodeps >/dev/null 2>&1' && pacman -U --noconfirm /w/$p/*-2-*.pkg.tar.zst >/dev/null 2>&1" || fail "$p: the upgrade failed"
	d 'grep -q "^OPENDUTY_SERVER=core.example.com:9090$" /etc/openduty/agent.env' || fail "$p: the upgrade overwrote /etc/openduty/agent.env"

	echo "== remove keeps the user and the identity ($p)"
	d 'mkdir -p /var/lib/openduty-agent && echo id >/var/lib/openduty-agent/identity'
	d "pacman -Rns --noconfirm $p >/dev/null 2>&1" || fail "$p: removal failed"
	d 'getent passwd openduty-agent' >/dev/null || fail "$p: removal deleted the user"
	d 'test -f /var/lib/openduty-agent/identity' || fail "$p: removal deleted the agent's identity"
	d 'test ! -e /usr/bin/openduty-agent' || fail "$p: the binary is still there after removal"
	d 'userdel openduty-agent 2>/dev/null; rm -rf /var/lib/openduty-agent /etc/openduty'
	echo "   ok: $p"
done
echo "PASS: both Arch packages build, install, upgrade and remove as promised"
