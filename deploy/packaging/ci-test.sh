#!/usr/bin/env bash
# Everything the packaging promises, tested end to end on this machine's architecture (needs Go and Docker):
# builds the agent twice with different version stamps, packages both as .deb and .rpm, then runs
#   test-install.sh  in Debian, Ubuntu and Fedora (user, files, version, systemd-analyze verify, upgrade, removal)
#   test-systemd.sh  under a booted systemd
#   test-repos.sh    signed apt and dnf repositories, wrong key, tampered package
# The same script runs in CI and by hand.
set -euo pipefail
cd "$(dirname "$0")/../.."
work=$(mktemp -d); trap 'rm -rf "$work"' EXIT
old=0.0.9; new=0.0.10
# The new release's config template differs from the old one, as it will when a setting is added: an upgrade must
# still keep the file a person edited.
cp deploy/packaging/agent.env "$work/agent.env.new"; printf '# A setting added in a later release.\n#OPENDUTY_EXAMPLE=1\n' >>"$work/agent.env.new"
for v in $old $new; do
	for a in amd64 arm64; do
		CGO_ENABLED=0 GOOS=linux GOARCH=$a go build -trimpath -ldflags "-s -w -X github.com/openduty/openduty/internal/version.Version=v$v" -o "$work/agent_${v}_$a" ./cmd/openduty-agent
	done
	envfile=deploy/packaging/agent.env; [ "$v" = "$new" ] && envfile=$work/agent.env.new
	ENV_FILE=$envfile deploy/packaging/build-packages.sh "v$v" "$work/pkgs" "$work/agent_${v}_amd64" "$work/agent_${v}_arm64" >/dev/null
done
host=$(go env GOARCH); rpmarch=x86_64; [ "$host" = arm64 ] && rpmarch=aarch64
p() { echo "$work/pkgs/$1"; }
deploy/packaging/test-install.sh debian:12 deb "$(p openduty-agent_${old}_$host.deb)" "$(p openduty-agent_${new}_$host.deb)" $old $new
deploy/packaging/test-install.sh ubuntu:24.04 deb "$(p openduty-agent_${old}_$host.deb)" "$(p openduty-agent_${new}_$host.deb)" $old $new
deploy/packaging/test-install.sh fedora:41 rpm "$(p openduty-agent-${old}-1.$rpmarch.rpm)" "$(p openduty-agent-${new}-1.$rpmarch.rpm)" $old $new
deploy/packaging/test-systemd.sh "$(p openduty-agent_${old}_$host.deb)"
deploy/packaging/test-repos.sh "$work/pkgs"
echo "ALL PACKAGING CHECKS PASSED"
