#!/bin/sh
# Rendered for the selected service by build-packages.sh.
set -e
case "$1" in
	remove | 0) # deb: "remove"; rpm: 0 remaining copies
		if [ -d /run/systemd/system ]; then
			systemctl disable --now openduty-@ROLE@.service >/dev/null 2>&1 || true
		fi
		;;
esac
exit 0
