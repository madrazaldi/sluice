#!/bin/sh
# Launches dist/sluice.app with a throwaway config and checks that the main
# process, the settings window and shutdown work. The system proxy settings stay
# as they are, because there is no Tailscale with an exit node.
set -eu
cd "$(dirname "$0")/.."
SLUICE_DIR="$(mktemp -d)"
export SLUICE_DIR
bin="$PWD/dist/sluice.app/Contents/MacOS/sluice"
mkdir -p dist/screenshots
"$bin" > "$SLUICE_DIR/log" 2>&1 &
pid=$!
trap 'kill $pid 2>/dev/null || true' EXIT
ready=
for _ in $(seq 30); do
	if "$bin" status 2>/dev/null | grep -q "Tailscale is not running"; then
		ready=1
		break
	fi
	sleep 1
done
if [ -z "$ready" ]; then
	echo "not ready"
	cat "$SLUICE_DIR/log"
	exit 1
fi
"$bin" add example.com | grep "sites:.*example.com"
"$bin" mode include | grep "mode:.*include"
"$bin" rules
"$bin" doctor || true # there is no Tailscale
"$bin" # a second launch opens the settings window
sleep 6
if ! pgrep -f "MacOS/sluice-window" > /dev/null; then
	echo "no settings window"
	cat "$SLUICE_DIR/log" "$SLUICE_DIR"/*.log
	exit 1
fi
screencapture -x dist/screenshots/desktop.png || echo "no screenshot"
"$bin" quit
for _ in $(seq 10); do
	if ! kill -0 $pid 2>/dev/null; then
		echo "ok"
		exit 0
	fi
	sleep 1
done
echo "did not quit"
exit 1
