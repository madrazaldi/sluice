#!/bin/sh
set -e
# Older versions of AppArmor neither need nor understand the profile.
if [ -e /etc/apparmor.d/abi/4.0 ] && command -v apparmor_parser > /dev/null; then
	cp /usr/share/sluice/apparmor /etc/apparmor.d/sluice
	apparmor_parser -r /etc/apparmor.d/sluice || true
fi
# An update: run the new version of the helper.
if [ -e /etc/systemd/system/sluice-helper.service ]; then
	sluice helper install || true
fi
