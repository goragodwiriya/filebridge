#!/bin/sh
# Build build/FileBridge.app (universal: Apple silicon + Intel) and zip it.
# Runs on macOS with Xcode command line tools.
#
#   sh scripts/package-macos.sh <version>
set -eu

version=${1:?version required}
here=$(cd "$(dirname "$0")/.." && pwd)
out="$here/build"
app="$out/FileBridge.app"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

export CGO_ENABLED=1
export CGO_CFLAGS="-mmacosx-version-min=10.15"
export CGO_LDFLAGS="-framework UniformTypeIdentifiers -mmacosx-version-min=10.15"
export MACOSX_DEPLOYMENT_TARGET=10.15

cd "$here"
for arch in arm64 amd64; do
    GOOS=darwin GOARCH=$arch go build -tags desktop,production -trimpath \
        -ldflags "-s -w -X main.Version=$version" -o "$work/filebridge-$arch" .
done

rm -rf "$app"
mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources"
lipo -create -output "$app/Contents/MacOS/filebridge" "$work/filebridge-arm64" "$work/filebridge-amd64"

# The icon, at every size the Finder asks for.
iconset="$work/icon.iconset"
mkdir -p "$iconset"
src="$here/frontend/assets/icons/icon-512.png"
for size in 16 32 128 256 512; do
    sips -z $size $size "$src" --out "$iconset/icon_${size}x${size}.png" >/dev/null
    double=$((size * 2))
    [ $double -le 512 ] && sips -z $double $double "$src" --out "$iconset/icon_${size}x${size}@2x.png" >/dev/null
done
iconutil -c icns "$iconset" -o "$app/Contents/Resources/FileBridge.icns"

sed "s/@VERSION@/$version/g" "$here/packaging/Info.plist" > "$app/Contents/Info.plist"

# Ad-hoc signature: enough for Apple silicon to run it. Not notarised, so the
# first launch needs right-click → Open (see README).
codesign --force --deep --sign - "$app"

cd "$out"
ditto -c -k --keepParent FileBridge.app "FileBridge_${version}_macos_universal.zip"
echo "$out/FileBridge_${version}_macos_universal.zip"
