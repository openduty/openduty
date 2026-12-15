#!/bin/sh
# Rendered for the selected service by build-packages.sh.
set -e

if ! getent group openduty-@ROLE@ >/dev/null 2>&1; then
	groupadd --system openduty-@ROLE@
fi
if ! getent passwd openduty-@ROLE@ >/dev/null 2>&1; then
	nologin=/usr/sbin/nologin
	[ -x "$nologin" ] || nologin=/sbin/nologin
	useradd --system --gid openduty-@ROLE@ --no-create-home --home-dir /var/lib/openduty-@ROLE@ --shell "$nologin" openduty-@ROLE@
fi

if [ -d /run/systemd/system ]; then
	systemctl daemon-reload >/dev/null 2>&1 || true
	systemctl try-restart openduty-@ROLE@.service >/dev/null 2>&1 || true
fi
exit 0
