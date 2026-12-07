#!/bin/sh
# Build a .deb from build/bin/filebridge.
#
#   sh scripts/package-deb.sh <version> [arch]
#
# The package is staged in a temporary folder on a Linux filesystem: dpkg-deb
# refuses files whose permissions it does not like, and a checkout on an NTFS
# or exFAT mount reports every file as 0777.
set -eu

version=${1:?version required}
arch=${2:-$(dpkg --print-architecture)}
here=$(cd "$(dirname "$0")/.." && pwd)
binary="$here/build/bin/filebridge"
[ -x "$binary" ] || [ -f "$binary" ] || { echo "missing $binary - run make build first" >&2; exit 1; }

maintainer=${MAINTAINER:-"$(git -C "$here" config user.name 2>/dev/null || echo FileBridge) <$(git -C "$here" config user.email 2>/dev/null || echo maintainer@localhost)>"}
homepage=${HOMEPAGE:-https://github.com/goragodwiriya/filebridge}

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
pkg="$stage/filebridge_${version}_${arch}"

install -Dm755 "$binary" "$pkg/usr/bin/filebridge"
install -Dm644 "$here/packaging/filebridge.desktop" "$pkg/usr/share/applications/filebridge.desktop"
for action in filebridge filebridge-here; do
    install -Dm644 "$here/packaging/$action.nemo_action" "$pkg/usr/share/nemo/actions/$action.nemo_action"
done
icons="$here/frontend/assets/icons"
install -Dm644 "$icons/icon-512.png" "$pkg/usr/share/icons/hicolor/512x512/apps/filebridge.png"
install -Dm644 "$icons/icon-192.png" "$pkg/usr/share/icons/hicolor/192x192/apps/filebridge.png"
install -Dm644 "$icons/app-icon.svg" "$pkg/usr/share/icons/hicolor/scalable/apps/filebridge.svg"
install -Dm644 "$here/LICENSE" "$pkg/usr/share/doc/filebridge/copyright"

# The changelog Debian policy wants in every package, generated from git.
{
    echo "filebridge ($version) stable; urgency=medium"
    echo
    git -C "$here" log -n 20 --pretty='  * %s' 2>/dev/null | cut -c1-79 | grep . || echo "  * Release $version"
    echo
    echo " -- $maintainer  $(date -R)"
} | gzip -9n > "$stage/changelog.gz"
install -Dm644 "$stage/changelog.gz" "$pkg/usr/share/doc/filebridge/changelog.gz"

# Lowest glibc the binary was linked against, so apt refuses an older system.
glibc=$(objdump -T "$binary" 2>/dev/null | grep -o 'GLIBC_[0-9.]*' | sed 's/GLIBC_//' | sort -uV | tail -1)
libc="libc6${glibc:+ (>= $glibc)}"

size=$(du -sk "$pkg/usr" | cut -f1)
mkdir -p "$pkg/DEBIAN"
cat > "$pkg/DEBIAN/control" <<CONTROL
Package: filebridge
Version: $version
Architecture: $arch
Maintainer: $maintainer
Installed-Size: $size
Depends: $libc, libgtk-3-0 | libgtk-3-0t64, libwebkit2gtk-4.1-0
Recommends: xdg-utils
Section: net
Priority: optional
Homepage: $homepage
Description: two-panel file manager for local files, SFTP, FTP and FTPS
 FileBridge copies and moves files between this computer and any number of
 SFTP, FTP and FTPS servers - or straight from one server to another - from a
 two-panel window. Connections stay open between actions, SFTP transfers
 pipeline their requests, and several files move at once.
CONTROL
chmod 0644 "$pkg/DEBIAN/control"

mkdir -p "$here/build"
out="$here/build/filebridge_${version}_${arch}.deb"
dpkg-deb --root-owner-group --build "$pkg" "$stage/out.deb" >/dev/null
cp "$stage/out.deb" "$out"
echo "$out"
