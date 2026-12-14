#!/bin/sh
# The user, the group and /var/lib/openduty-agent (the agent's identity) are left in place on removal, so a
# reinstall comes back as the same agent. Delete them by hand to forget it.
set -e
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload >/dev/null 2>&1 || true
fi
exit 0
