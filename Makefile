.PHONY: build test cross app install-linux

build:
	go build -o dist/sluice ./cmd/sluice

test:
	go vet ./...
	go test ./...

# Every platform, from any machine. macOS builds made without cgo work but have
# no menu bar icon; use "make app" on a Mac for the real thing.
cross:
	for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
		GOOS=$${t%/*} GOARCH=$${t#*/} CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
			-o dist/sluice-$${t%/*}-$${t#*/} ./cmd/sluice || exit 1; \
	done

app:
	./scripts/bundle-macos.sh

install-linux: build
	install -D dist/sluice $(HOME)/.local/bin/sluice
	mkdir -p $(HOME)/.local/share/icons/hicolor/256x256/apps $(HOME)/.local/share/applications
	go run ./scripts/icon $(HOME)/.local/share/icons/hicolor/256x256/apps/sluice.png
	printf '[Desktop Entry]\nType=Application\nName=sluice\nComment=Split tunneling for Tailscale exit nodes\nExec=%s\nIcon=sluice\nCategories=Network;\n' \
		'$(HOME)/.local/bin/sluice' > $(HOME)/.local/share/applications/sluice.desktop
