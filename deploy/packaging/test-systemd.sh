#!/usr/bin/env bash
# Runs the packaged unit under a booted systemd (a privileged Debian container with systemd as PID 1): the hardening
# options in the unit must not stop the agent from executing. The agent is pointed at a local port that accepts
# connections and never answers, so it waits to enrol and stays up; what is checked is that systemd starts the process
# as the unprivileged user, with its state directory, inside the sandbox (NoNewPrivileges, no capabilities).
#
#   deploy/packaging/test-systemd.sh <deb-package>
set -euo pipefail
pkg=$(realpath "${1:?deb package}")
name=odagt-systemd-$$
img=odagt-systemd-test:$$
cleanup() { docker rm -f "$name" >/dev/null 2>&1 || true; docker rmi -f "$img" >/dev/null 2>&1 || true; }
trap cleanup EXIT
docker build -q -t "$img" - >/dev/null <<'DOCKERFILE'
FROM debian:12
RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq systemd systemd-sysv procps netcat-openbsd >/dev/null 2>&1
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
DOCKERFILE
docker run -d --name "$name" --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock "$img" >/dev/null
for _ in $(seq 30); do
	state=$(docker exec "$name" systemctl is-system-running 2>/dev/null || true)
	case "$state" in running | degraded) break ;; esac
	sleep 1
done
echo "systemd state: ${state:-unknown}"
case "${state:-}" in running | degraded) ;; *) echo "FAIL: systemd did not boot" >&2; exit 1 ;; esac
docker cp "$pkg" "$name:/tmp/p.deb"
docker exec "$name" bash -c 'DEBIAN_FRONTEND=noninteractive apt-get install -y -qq /tmp/p.deb >/dev/null 2>&1'
docker exec "$name" bash -c 'echo "OPENDUTY_SERVER=127.0.0.1:9099" >>/etc/openduty/agent.env && echo "OPENDUTY_INSECURE=true" >>/etc/openduty/agent.env && echo "OPENDUTY_ENROL_TOKEN=odenr_test" >>/etc/openduty/agent.env'
docker exec -d "$name" nc -lk 127.0.0.1 9099
sleep 1
docker exec "$name" systemctl start openduty-agent.service
sleep 4
[ "$(docker exec "$name" systemctl is-active openduty-agent.service || true)" = active ] || { docker exec "$name" journalctl -u openduty-agent --no-pager | tail -20; echo "FAIL: not active" >&2; exit 1; }
pid=$(docker exec "$name" systemctl show -p MainPID --value openduty-agent.service)
[ "$pid" -gt 0 ] || { docker exec "$name" journalctl -u openduty-agent --no-pager | tail -15; echo "FAIL: no main pid" >&2; exit 1; }
status=$(docker exec "$name" cat /proc/$pid/status)
user=$(docker exec "$name" ps -o user= -p "$pid" | tr -d ' ')
[ "$user" = openduty-agent ] || { echo "FAIL: runs as '$user'" >&2; exit 1; }
grep -q '^NoNewPrivs:[[:space:]]*1' <<<"$status" || { echo "FAIL: NoNewPrivs is not set" >&2; exit 1; }
grep -q '^CapEff:[[:space:]]*0000000000000000' <<<"$status" || { echo "FAIL: the agent holds capabilities" >&2; exit 1; }
docker exec "$name" test -d /var/lib/openduty-agent || { echo "FAIL: no state directory" >&2; exit 1; }
owner=$(docker exec "$name" stat -c %U /var/lib/openduty-agent)
[ "$owner" = openduty-agent ] || { echo "FAIL: state directory owned by $owner" >&2; exit 1; }
echo "ok: started under a booted systemd as openduty-agent, NoNewPrivs=1, no capabilities, state directory owned by it"
# A package upgrade of a running agent restarts it onto the new binary; stopping it keeps it stopped.
docker exec "$name" systemctl stop openduty-agent.service
st=$(docker exec "$name" systemctl is-active openduty-agent.service || true)
[ "$st" = inactive ] || { docker exec "$name" journalctl -u openduty-agent --no-pager | tail -5; echo "FAIL: after stop the state is $st" >&2; exit 1; }
echo "ok: stops cleanly"
[ "$(docker exec "$name" systemctl is-enabled openduty-agent.service 2>&1 || true)" = disabled ] || { echo "FAIL: was enabled" >&2; exit 1; }
echo "ok: disabled until the operator enables it"
echo "SYSTEMD CHECKS PASSED"
