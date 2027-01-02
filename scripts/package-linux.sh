#!/bin/sh
# Builds dist/sluice-VERSION-linux-ARCH.{deb,rpm,tar.gz} for a version like
# 1.2.3, for the architecture of this machine, because the window uses cgo.
set -eu
cd "$(dirname "$0")/.."
VERSION="${1:?usage: package-linux.sh VERSION}"
export VERSION
mkdir -p dist
go run ./scripts/icon dist/sluice.png
ARCH="$(go env GOARCH)"
export ARCH
out="dist/linux-$ARCH"
CGO_ENABLED=0 make build VERSION="$VERSION" OUT="$out/sluice"
for format in deb rpm; do
	go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.2 package \
		--config packaging/nfpm.yaml --packager "$format" --target "dist/sluice-$VERSION-linux-$ARCH.$format"
done
cp LICENSE packaging/sluice.desktop packaging/apparmor dist/sluice.png "$out/"
cp internal/gui/assets/fonts/LICENSE "$out/LICENSE.inter"
cp internal/gui/assets/icons/LICENSE "$out/LICENSE.lucide"
tar -C dist --owner=0 --group=0 --numeric-owner --transform "s,^linux-$ARCH,sluice-$VERSION," -czf "dist/sluice-$VERSION-linux-$ARCH.tar.gz" "linux-$ARCH"
