#!/bin/sh
# Builds dist/sluice.app on a Mac. Needs Go and the Xcode command line tools.
# An existing bundle is updated in place. VERSION sets the version of a release,
# and ARCHS="arm64 amd64" makes a universal binary.
set -eu
cd "$(dirname "$0")/.."
app=dist/sluice.app
iconset="$(mktemp -d)/sluice.iconset"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
VERSION="${VERSION:-}"
set --
for arch in ${ARCHS:-$(go env GOARCH)}; do
	CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" make build VERSION="$VERSION" OUT="dist/darwin-$arch/sluice"
	set -- "$@" "dist/darwin-$arch/sluice"
done
lipo -create -output "$app/Contents/MacOS/sluice" "$@"
# The paths of the other program only differ at the end.
for file; do
	set -- "$@" "$file-window"
	shift
done
lipo -create -output "$app/Contents/MacOS/sluice-window" "$@"
cp LICENSE "$app/Contents/Resources/LICENSE"
cp internal/gui/assets/fonts/LICENSE "$app/Contents/Resources/LICENSE.inter"
cp internal/gui/assets/icons/LICENSE "$app/Contents/Resources/LICENSE.lucide"
go run ./scripts/icon "$iconset"
iconutil -c icns -o "$app/Contents/Resources/sluice.icns" "$iconset"
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
	<key>CFBundleIdentifier</key><string>io.github.madrazaldi.sluice</string>
	<key>CFBundleName</key><string>sluice</string>
	<key>CFBundleExecutable</key><string>sluice</string>
	<key>CFBundleIconFile</key><string>sluice</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>CFBundleShortVersionString</key><string>${VERSION:-0.0.0}</string>
	<key>CFBundleVersion</key><string>${VERSION:-0.0.0}</string>
	<key>NSHighResolutionCapable</key><true/>
	<key>LSUIElement</key><true/>
</dict></plist>
PLIST
# An ad-hoc signature is enough to run it on the Mac that built it. IDENTITY is
# the name of a Developer ID certificate.
for code in "$app/Contents/MacOS/sluice-window" "$app"; do
	if [ -n "${IDENTITY:-}" ]; then
		codesign --force --options runtime --timestamp --sign "$IDENTITY" "$code"
	else
		codesign --force --sign - "$code"
	fi
done
echo "built $app"
