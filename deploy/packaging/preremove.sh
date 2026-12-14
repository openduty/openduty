#!/bin/sh
# Stops the agent when the package is removed, but not when it is being upgraded: the new version's postinstall
# restarts a running agent once.
set -e
case "$1" in
	remove | 0) # deb: "remove"; rpm: 0 remaining copies
		if [ -d /run/systemd/system ]; then
			systemctl disable --now openduty-agent.service >/dev/null 2>&1 || true
		fi
		;;
esac
exit 0
