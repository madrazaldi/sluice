#!/bin/sh
set -e
case "$1" in
upgrade | 1) exit 0 ;; # deb, rpm
esac
if [ -e /etc/systemd/system/sluice-helper.service ]; then
	sluice helper uninstall || true
fi
if [ -e /etc/apparmor.d/sluice ]; then
	if command -v apparmor_parser > /dev/null; then
		apparmor_parser -R /etc/apparmor.d/sluice || true
	fi
	rm -f /etc/apparmor.d/sluice
fi
