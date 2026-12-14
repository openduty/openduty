#!/bin/sh
# Runs after the files are in place. It creates the unprivileged user and tells systemd about the unit. It does not
# enable or start the service: that needs OPENDUTY_SERVER and an enrolment token in /etc/openduty/agent.env first.
# On an upgrade of a running agent it restarts it onto the new binary; it never starts one that was not running.
set -e

if ! getent group openduty-agent >/dev/null 2>&1; then
	groupadd --system openduty-agent
fi
if ! getent passwd openduty-agent >/dev/null 2>&1; then
	nologin=/usr/sbin/nologin
	[ -x "$nologin" ] || nologin=/sbin/nologin
	useradd --system --gid openduty-agent --no-create-home --home-dir /var/lib/openduty-agent --shell "$nologin" openduty-agent
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload >/dev/null 2>&1 || true
	systemctl try-restart openduty-agent.service >/dev/null 2>&1 || true
fi
exit 0
