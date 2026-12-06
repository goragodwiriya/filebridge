# FileBridge
#
#   make            build build/bin/filebridge for this machine (Linux)
#   make deb        ... and package it as build/filebridge_<version>_<arch>.deb
#   make windows    cross-compile build/bin/filebridge.exe (no C toolchain needed)
#   make macos      build build/FileBridge.app (on a Mac)
#   make test       go vet + go test
#   make run        build and start it
#
# The version comes from the VERSION file; a release tag v<VERSION> must match.

VERSION ?= $(shell cat VERSION)
LDFLAGS := -s -w -X main.Version=$(VERSION)
# WebKitGTK 4.1 is what Debian 12, Ubuntu 22.04+ and Mint 21+ ship.
LINUX_TAGS := desktop,production,webkit2_41
GOARCH ?= $(shell go env GOARCH)

.PHONY: all build test deb windows macos run clean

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

clean:
	rm -rf build
