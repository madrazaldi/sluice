#!/bin/sh
# Tests the installed package on a disposable Ubuntu machine, such as a CI
# runner: programs started with "sluice run" reach the internet although AppArmor
# restricts user namespaces, the helper can be installed and removed, and the
# window opens.
set -eu
SLUICE_DIR="$(mktemp -d)"
export SLUICE_DIR
sluice --headless > "$SLUICE_DIR/out" 2>&1 &
trap 'sluice quit || true; cat "$SLUICE_DIR/out"' EXIT
for _ in $(seq 20); do
	sluice status > /dev/null 2>&1 && break
	sleep 0.5
done
sluice status
sluice doctor || true # there is no Tailscale
if [ "$(sysctl -n kernel.apparmor_restrict_unprivileged_userns)" != 1 ]; then
	echo "AppArmor does not restrict user namespaces here, so this proves little"
	exit 1
fi
sluice run -- curl -sSf -o /dev/null -w 'sluice run: %{http_code}\n' https://example.com
sluice run --follow-rules -- curl -sSf -o /dev/null -w 'following the rules: %{http_code}\n' https://example.com
sluice activity
sudo sluice helper install
sleep 2
systemctl is-active sluice-helper
test "$(sluice helper status)" = running
sudo sluice helper uninstall
test "$(sluice helper status)" != running
# The window stays open until it is stopped.
status=0
LIBGL_ALWAYS_SOFTWARE=1 timeout 10 xvfb-run -a sluice settings || status=$?
test "$status" = 124
