#!/bin/sh
# Builds dist/sluice.app on a Mac. Needs Go and the Xcode command line tools.
# An existing bundle is updated in place.
set -eu
cd "$(dirname "$0")/.."
app=dist/sluice.app
iconset="$(mktemp -d)/sluice.iconset"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o "$app/Contents/MacOS/sluice" ./cmd/sluice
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
	<key>CFBundleShortVersionString</key><string>0.1.0</string>
	<key>CFBundleVersion</key><string>1</string>
	<key>NSHighResolutionCapable</key><true/>
	<key>LSUIElement</key><true/>
</dict></plist>
PLIST
# An ad-hoc signature is enough to run it on the Mac that built it.
codesign --force --sign - "$app"
echo "built $app"
