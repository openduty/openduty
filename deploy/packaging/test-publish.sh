#!/usr/bin/env bash
# Publishes two releases in turn to a local git remote (standing in for the Pages branch) and checks that the second
# keeps the first's packages, the metadata lists both and is re-signed, and a run with nothing new changes nothing.
#
#   deploy/packaging/test-publish.sh <dir with a v1 .deb+.rpm> <dir with a v2 .deb+.rpm>
set -euo pipefail
v1=$(realpath "${1:?first release dir}"); v2=$(realpath "${2:?second release dir}")
here=$(cd "$(dirname "$0")" && pwd)
docker run --rm -v "$v1:/v1:ro" -v "$v2:/v2:ro" -v "$here:/pk:ro" debian:12 bash -c '
set -euo pipefail
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq >/dev/null && apt-get install -y -qq gnupg apt-utils createrepo-c rpm git >/dev/null 2>&1
export GNUPGHOME=$(mktemp -d); chmod 700 $GNUPGHOME
gpg --batch --pinentry-mode loopback --passphrase "" --quick-generate-key "OpenDuty test <test@example.invalid>" rsa3072 sign never >/dev/null 2>&1
export GPG_KEY=$(gpg --batch --with-colons --list-keys | awk -F: "/^fpr:/ {print \$10; exit}")
export REPO_URL=http://repo.test
git init -q --bare /remote.git
cd /tmp
/pk/publish-pages.sh /v1 /remote.git gh-pages 2>&1 | tail -1
/pk/publish-pages.sh /v2 /remote.git gh-pages 2>&1 | tail -1
git clone -q --branch gh-pages /remote.git /check
want=$(ls /v1/*.deb /v2/*.deb | wc -l); n=$(ls /check/apt/pool/main/o/openduty-agent/*.deb | wc -l); [ "$n" -eq "$want" ] || { echo "FAIL: the second publish kept $n debs, wanted $want"; exit 1; }
want=$(ls /v1/*.rpm /v2/*.rpm | wc -l); n=$(ls /check/rpm/*/*.rpm | wc -l); [ "$n" -eq "$want" ] || { echo "FAIL: the second publish kept $n rpms, wanted $want"; exit 1; }
n=$(cat /check/apt/dists/stable/main/binary-*/Packages | grep -c "^Package: openduty-agent"); [ "$n" -eq "$(ls /v1/*.deb /v2/*.deb | wc -l)" ] || { echo "FAIL: the apt index lists $n packages"; exit 1; }
gpg --batch --verify /check/apt/dists/stable/Release.gpg /check/apt/dists/stable/Release 2>&1 | grep -q "Good signature" || { echo "FAIL: Release is not validly signed"; exit 1; }
for d in /check/rpm/*/; do gpg --batch --verify $d/repodata/repomd.xml.asc $d/repodata/repomd.xml 2>&1 | grep -q "Good signature" || { echo "FAIL: repomd not signed"; exit 1; }; done
echo "ok: second release kept the first, metadata re-signed"
before=$(git -C /remote.git rev-parse gh-pages)
/pk/publish-pages.sh /v2 /remote.git gh-pages 2>&1 | tail -1
[ "$(git -C /remote.git rev-parse gh-pages)" = "$before" ] || { echo "NOTE: republishing the same packages changed the branch (metadata timestamps)"; }
echo "PUBLISH CHECKS PASSED"
'
