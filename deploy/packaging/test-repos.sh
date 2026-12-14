#!/usr/bin/env bash
# Builds both repositories with a throwaway key and installs from them in clean Debian, Ubuntu and Fedora containers
# over plain HTTP from a local server, then checks that tampered metadata or a different key is refused.
#
#   deploy/packaging/test-repos.sh <packages-dir>      (needs the packages for this machine's architecture)
set -euo pipefail
pkgs=$(realpath "${1:?packages dir}")
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d); trap 'docker rm -f odagt-repo-$$ >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
# 1. Build the repositories inside a Debian container that has the tools; the key lives only in that container.
docker run --rm -e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" -v "$pkgs:/pkgs:ro" -v "$work:/out" -v "$here/build-repos.sh:/build-repos.sh:ro" debian:12 bash -c '
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null && apt-get install -y -qq gnupg apt-utils createrepo-c rpm >/dev/null 2>&1
export GNUPGHOME=$(mktemp -d); chmod 700 $GNUPGHOME
gpg --batch --pinentry-mode loopback --passphrase "" --quick-generate-key "OpenDuty test <test@example.invalid>" rsa3072 sign never >/dev/null 2>&1
export GPG_KEY=$(gpg --batch --with-colons --list-keys | awk -F: "/^fpr:/ {print \$10; exit}")
# A second key that is NOT the repository key, to prove a wrong key is refused.
GNUPGHOME2=$(mktemp -d); chmod 700 $GNUPGHOME2
GNUPGHOME=$GNUPGHOME2 gpg --batch --pinentry-mode loopback --passphrase "" --quick-generate-key "Someone else <else@example.invalid>" rsa3072 sign never >/dev/null 2>&1
GNUPGHOME=$GNUPGHOME2 gpg --batch --armor --export >/out/other.gpg.asc
REPO_URL=http://repo.test /build-repos.sh /pkgs /out/site
# The container ran as root; hand the files back so the host user can change and remove them (matters on Linux).
chown -R "$HOST_UID:$HOST_GID" /out
' 2>&1 | tail -3
# 2. Serve them.
docker network create odagt-net-$$ >/dev/null
trap 'docker rm -f odagt-repo-$$ >/dev/null 2>&1 || true; docker network rm odagt-net-$$ >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
docker run -d --name odagt-repo-$$ --network odagt-net-$$ --network-alias repo.test -v "$work/site:/usr/share/nginx/html" nginx:alpine >/dev/null
sleep 2
run() { # image, script
	docker run --rm -i --network odagt-net-$$ -v "$work:/work:ro" "$1" bash -s
}
deb_test() {
	run "$1" <<'INNER'
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null && apt-get install -y -qq ca-certificates gnupg >/dev/null 2>&1
install -d /etc/apt/keyrings
cp /work/site/openduty-archive-keyring.gpg /etc/apt/keyrings/openduty.gpg
echo "deb [signed-by=/etc/apt/keyrings/openduty.gpg] http://repo.test/apt stable main" >/etc/apt/sources.list.d/openduty.list
apt-get update 2>&1 | grep -qi "^Err\|not signed\|NO_PUBKEY" && { echo "FAIL: signed repo refused"; exit 1; }
apt-get install -y -qq openduty-agent >/dev/null 2>&1
/usr/bin/openduty-agent --version | grep -q '^v' || { echo "FAIL: not installed from the repo"; exit 1; }
echo "ok: apt installed $(openduty-agent --version) from the signed repository"
# A different key must be refused.
apt-get remove -y -qq openduty-agent >/dev/null
gpg --dearmor </work/other.gpg.asc >/etc/apt/keyrings/openduty.gpg 2>/dev/null
out=$(apt-get update 2>&1 || true)
echo "$out" | grep -qiE "NO_PUBKEY|not signed|signatures couldn.t be verified|invalid signature|EXPKEYSIG" || { echo "FAIL: a repository signed by another key was accepted: $out"; exit 1; }
echo "ok: apt refuses the repository when the key does not match"
INNER
}
rpm_test() {
	run fedora:41 <<'INNER'
set -euo pipefail
cp /work/site/openduty-agent.repo /etc/yum.repos.d/openduty.repo
dnf -q -y install openduty-agent >/dev/null 2>&1 || { dnf -y install openduty-agent 2>&1 | tail -15; echo "FAIL: dnf install from the signed repo"; exit 1; }
/usr/bin/openduty-agent --version | grep -q '^v' || { echo "FAIL: not installed from the repo"; exit 1; }
rpm -qi openduty-agent | grep -q '^Signature.*Key ID' || { echo "FAIL: the installed rpm carries no signature"; exit 1; }
echo "ok: dnf installed $(openduty-agent --version) from the signed repository; the rpm is signed"
INNER
}
rpm_wrong_key() {
	run fedora:41 <<'INNER'
set -euo pipefail
cp /work/site/openduty-agent.repo /etc/yum.repos.d/openduty.repo
cp /work/other.gpg.asc /tmp/other.asc
sed -i "s|^gpgkey=.*|gpgkey=file:///tmp/other.asc|" /etc/yum.repos.d/openduty.repo
if dnf -q -y install openduty-agent >/tmp/out 2>&1; then echo "FAIL: dnf accepted a repository signed by another key"; cat /tmp/out; exit 1; fi
echo "ok: dnf refuses the repository when the key does not match"
INNER
}
deb_test debian:12
deb_test ubuntu:24.04
rpm_test
rpm_wrong_key
# Tampering: a package changed on the server after the metadata was signed must be refused by both clients.
site=$work/site
for f in "$site"/apt/pool/main/o/openduty-agent/*.deb "$site"/rpm/*/*.rpm; do printf 'tampered' >>"$f"; done
run debian:12 <<'INNER'
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null && apt-get install -y -qq ca-certificates gnupg >/dev/null 2>&1
install -d /etc/apt/keyrings && cp /work/site/openduty-archive-keyring.gpg /etc/apt/keyrings/openduty.gpg
echo "deb [signed-by=/etc/apt/keyrings/openduty.gpg] http://repo.test/apt stable main" >/etc/apt/sources.list.d/openduty.list
apt-get update >/dev/null 2>&1
if apt-get install -y openduty-agent >/tmp/out 2>&1; then echo "FAIL: apt installed a tampered package"; exit 1; fi
grep -qiE "hash sum mismatch|size mismatch|has an unexpected size|Failed to fetch" /tmp/out || { echo "FAIL: refused for an unexpected reason"; cat /tmp/out; exit 1; }
echo "ok: apt refuses a package changed after the metadata was signed"
INNER
run fedora:41 <<'INNER'
set -euo pipefail
cp /work/site/openduty-agent.repo /etc/yum.repos.d/openduty.repo
if dnf -q -y install openduty-agent >/tmp/out 2>&1; then echo "FAIL: dnf installed a tampered package"; exit 1; fi
grep -qiE "checksum|signature|digest|mismatch|not signed|corrupt|Failed to download" /tmp/out || { echo "FAIL: refused for an unexpected reason"; cat /tmp/out; exit 1; }
echo "ok: dnf refuses a package changed after the metadata was signed"
INNER
echo "REPOSITORY CHECKS PASSED"
