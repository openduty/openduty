#!/bin/sh
# Rendered for the selected service by build-packages.sh.
set -e
if [ -d /run/systemd/system ]; then
	systemctl daemon-reload >/dev/null 2>&1 || true
fi
exit 0
