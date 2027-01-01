# Set VERSION for a release, like 1.2.3.
VERSION ?=
OUT ?= dist/sluice
LDFLAGS = -s -w $(if $(VERSION),-X github.com/madrazaldi/sluice/internal/version.release=$(VERSION))

.PHONY: build test cross app install-linux

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o $(OUT) ./cmd/sluice

test:
	go vet ./...
	go test ./...

# Every platform, from any machine. macOS builds made without cgo work but have
# no menu bar icon; use "make app" on a Mac for the real thing.
cross:
	for t in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
		GOOS=$${t%/*} GOARCH=$${t#*/} CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" \
			-o dist/sluice-$${t%/*}-$${t#*/} ./cmd/sluice || exit 1; \
	done

app:
	./scripts/bundle-macos.sh

install-linux: build
	install -D dist/sluice $(HOME)/.local/bin/sluice
	mkdir -p $(HOME)/.local/share/icons/hicolor/256x256/apps $(HOME)/.local/share/applications
	go run ./scripts/icon $(HOME)/.local/share/icons/hicolor/256x256/apps/sluice.png
	sed 's|^Exec=.*|Exec=$(HOME)/.local/bin/sluice|' packaging/sluice.desktop > $(HOME)/.local/share/applications/sluice.desktop
