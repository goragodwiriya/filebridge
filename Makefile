# FileBridge
#
#   make            build build/bin/filebridge for this machine (Linux)
#   make deb        ... and package it as build/filebridge_<version>_<arch>.deb
#   make windows    cross-compile build/bin/filebridge.exe (no C toolchain needed)
#   make macos      build build/FileBridge.app (on a Mac)
#   make test       go vet + go test
#   make run        build and start it
#   make install-user  install into ~/.local, with the Nemo right-click actions
#
# The version comes from the VERSION file; a release tag v<VERSION> must match.

VERSION ?= $(shell cat VERSION)
LDFLAGS := -s -w -X main.Version=$(VERSION)
# WebKitGTK 4.1 is what Debian 12, Ubuntu 22.04+ and Mint 21+ ship.
LINUX_TAGS := desktop,production,webkit2_41
GOARCH ?= $(shell go env GOARCH)

.PHONY: all build test deb windows macos run install-user clean

all: build

build:
	go build -tags $(LINUX_TAGS) -trimpath -buildmode=pie -ldflags "$(LDFLAGS)" -o build/bin/filebridge .

deb: build
	sh scripts/package-deb.sh $(VERSION)

# A Windows icon and DPI manifest would go in a rsrc_windows_amd64.syso next
# to main.go (go build picks it up); none is generated yet.
windows:
	GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags desktop,production -trimpath \
		-ldflags "$(LDFLAGS) -H windowsgui" -o build/bin/filebridge.exe .

macos:
	sh scripts/package-macos.sh $(VERSION)

test:
	go vet -tags $(LINUX_TAGS) . ./internal/...
	go test ./internal/...

run: build
	./build/bin/filebridge

# Nemo may not have ~/.local/bin on its PATH, so the installed actions and the
# menu entry call the binary by its full path.
PREFIX ?= $(HOME)/.local
install-user: build
	install -Dm755 build/bin/filebridge $(PREFIX)/bin/filebridge
	install -Dm644 frontend/assets/icons/icon-512.png $(PREFIX)/share/icons/hicolor/512x512/apps/filebridge.png
	install -Dm644 frontend/assets/icons/app-icon.svg $(PREFIX)/share/icons/hicolor/scalable/apps/filebridge.svg
	mkdir -p $(PREFIX)/share/applications $(PREFIX)/share/nemo/actions
	sed -e 's|^Exec=filebridge|Exec=$(PREFIX)/bin/filebridge|' -e '/^MimeType=/d' \
		packaging/filebridge.desktop > $(PREFIX)/share/applications/filebridge.desktop
	for action in filebridge filebridge-here; do \
		sed -e 's|^Exec=filebridge|Exec=$(PREFIX)/bin/filebridge|' -e 's|^Dependencies=filebridge;|Dependencies=$(PREFIX)/bin/filebridge;|' \
			packaging/$$action.nemo_action > $(PREFIX)/share/nemo/actions/$$action.nemo_action; \
	done

clean:
	rm -rf build
