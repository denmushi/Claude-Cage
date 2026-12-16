#!/usr/bin/env bash
set -euo pipefail
# Packaged files must stay readable by every user, whatever the caller's umask.
umask 022
cd "$(dirname "$0")/.."
source scripts/linux-desktop-env.sh
case "$arch" in
  amd64) vm_packages="qemu-system-x86, qemu-utils, ovmf" ;;
  arm64) vm_packages="qemu-system-arm, qemu-utils, qemu-efi-aarch64, ipxe-qemu" ;;
esac
case "${1:-}" in '') bash scripts/build-linux.sh ;; --skip-build) ;; *) echo 'Usage: scripts/package-linux.sh [--skip-build]' >&2; exit 2 ;; esac
version=$(tr -d '\r\n' < VERSION)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]] || { echo 'Invalid VERSION.' >&2; exit 1; }
[[ "$(cat "$build_dir/app/VERSION")" == "$version" ]] || { echo 'Build version does not match VERSION.' >&2; exit 1; }
deb_version="${version/-/\~}"
output="$PWD/_output/releases/$version/linux"
mkdir -p "$output"
stage=$(mktemp -d "$build_dir/package.XXXXXX")
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage"/{DEBIAN,usr/bin,usr/lib/claude-cage,usr/share/applications,usr/share/icons/hicolor/512x512/apps,usr/share/doc/claude-cage}
cp -a "$build_dir/app/." "$stage/usr/lib/claude-cage/"
# The distro already owns /usr/bin/cage (a Wayland compositor).
# Keep the backend adjacent to Mihomo, with a distinct public command.
ln -s ../lib/claude-cage/cage "$stage/usr/bin/claude-cage"
ln -s ../lib/claude-cage/cage-desktop "$stage/usr/bin/cage-desktop"
install -m 644 packaging/linux/io.github.lee_xeo.Cage.desktop "$stage/usr/share/applications/"
install -m 644 logo.png "$stage/usr/share/icons/hicolor/512x512/apps/io.github.lee_xeo.Cage.png"
install -m 644 docs/linux.md "$stage/usr/share/doc/claude-cage/README.md"
install -m 755 packaging/linux/install-update "$stage/usr/lib/claude-cage/install-update"
install -m 755 packaging/linux/preinst "$stage/DEBIAN/preinst"
install -m 755 packaging/linux/preinst "$stage/DEBIAN/prerm"
# dpkg-shlibdeps derives glibc/GTK dependencies from the build distribution.
# Use Ubuntu 22.04 for releases; a newer build must not claim an older ABI.
mkdir -p "$stage/debian"
printf 'Source: claude-cage\nSection: devel\nPriority: optional\nMaintainer: Cage contributors <noreply@github.com>\n\nPackage: claude-cage\nArchitecture: %s\nDescription: Cage desktop\n' "$arch" > "$stage/debian/control"
dependencies=$(cd "$stage" && dpkg-shlibdeps -O usr/lib/claude-cage/cage-desktop | sed -n 's/^shlibs:Depends=//p')
[[ -n "$dependencies" ]] || { echo 'Cannot determine native dependencies.' >&2; exit 1; }
rm -rf "$stage/debian"
# Debian Policy 5.6.20: regular files and symlinks round up to whole KiB each
# (hard links once, symlinks not followed); other payload objects count 1 KiB.
installed_size=$(cd "$stage" && find . -path ./DEBIAN -prune -o -printf '%D:%i %n %y %s\n' |
  awk '
    $3 == "f" || $3 == "l" {
      if ($2 > 1 && seen[$1]++) next
      kib += int(($4 + 1023) / 1024)
      next
    }
    { kib++ }
    END { printf "%.0f\n", kib }
  ')
[[ "$installed_size" =~ ^[1-9][0-9]*$ ]] || { echo 'Cannot determine installed size.' >&2; exit 1; }
cat > "$stage/DEBIAN/control" <<EOF
Package: claude-cage
Version: $deb_version
Installed-Size: $installed_size
Section: devel
Priority: optional
Architecture: $arch
Maintainer: Cage contributors <noreply@github.com>
Depends: $dependencies, libwebkit2gtk-4.1-0 (>= 2.40), libglib2.0-bin, ca-certificates, systemd
Suggests: $vm_packages, openssh-client, iproute2, git
Recommends: dbus-user-session, fonts-noto-core, fonts-noto-cjk, libnotify-bin, zenity | kdialog
Homepage: https://github.com/Lee-xeo/Claude-Cage
Description: Isolated coding workspace with a persistent Linux VM
 Cage combines projects, terminals, a browser and an editor in a native
 desktop window. Select a local virtual machine or connect to a Cage server over SSH.
EOF
# Files copied from the Go module cache can be read-only or owner-only.
chmod -R u+rwX,go+rX,go-w "$stage"
deb="$output/Cage-$version-linux-$arch.deb"
dpkg-deb --root-owner-group --build "$stage" "$deb"
core_source="mihomo-$(node scripts/proxy-core.mjs get version)-source.tar.gz"
cp "$deps_dir/$core_source" "$output/"
(cd "$output" && sha256sum "$(basename "$deb")" "$core_source" > SHA256SUMS)
printf 'Packaged: %s\n' "$deb"
