#!/usr/bin/env bash
set -euo pipefail
# Packaged files must stay readable by every user, whatever the caller's umask.
umask 022
cd "$(dirname "$0")/.."
source scripts/linux-desktop-env.sh
case "${1:-}" in ''|--prebuilt-backend) ;; *) echo 'Usage: scripts/build-linux.sh [--prebuilt-backend]' >&2; exit 2 ;; esac
version=$(tr -d '\r\n' < VERSION)
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[A-Za-z0-9.-]+)?$ ]] || { echo 'Invalid VERSION.' >&2; exit 1; }
pkg-config --atleast-version=2.40 webkit2gtk-4.1
pkg-config --exists gtk+-3.0 json-glib-1.0
bash scripts/fetch-linux-proxy-core.sh --arch "$arch"
if [[ "${1:-}" != --prebuilt-backend ]]; then
  make cage GOOS=linux GOARCH="$arch" CGO_ENABLED=0 VERSION="$version"
else
  # For constrained remote test hosts. The caller supplies the backend built
  # from this exact source tree, and npm licenses from a locked npm ci.
  [[ -x _output/bin/cage ]] || { echo 'Missing prebuilt Linux backend.' >&2; exit 1; }
  _output/bin/cage help >/dev/null
fi
_output/bin/cage verify-web-assets
mkdir -p "$build_dir"
stage=$(mktemp -d "$build_dir/build.XXXXXX")
trap 'rm -rf "$stage"' EXIT
app="$stage/app"
mkdir -p "$app/licenses/mihomo"
cc -std=c11 -O2 -Wall -Wextra -Werror -Wno-deprecated-declarations \
  "-DCAGE_VERSION=\"$version\"" desktop/linux/cage-desktop.c \
  $(pkg-config --cflags --libs gtk+-3.0 webkit2gtk-4.1 json-glib-1.0) \
  -o "$app/cage-desktop"
install -m 755 _output/bin/cage "$app/cage"
# The default amd64 deployment kit embeds its own Lima guest agent.
if [[ "$arch" == arm64 && "${CAGE_CLOUD_KIT_ARCHES:-amd64}" != arm64 && -z "${CAGE_CLOUD_KIT:-}" ]]; then
  # Keep a second native build from embedding an extra amd64 helper left by
  # this step. Preserve helpers that were already present in the checkout.
  cloud_agent=internal/limaembed/assets/lima-guestagent.Linux-x86_64
  if [[ ! -e "$cloud_agent" && ! -e "$cloud_agent.gz" ]]; then
    trap 'rm -rf "$stage"; rm -f "$cloud_agent" "$cloud_agent.gz"' EXIT
  fi
  make assets GOOS=linux GOARCH=amd64 CGO_ENABLED=0
fi
node scripts/bundle-cloud-kit.mjs "$app"
install -m 755 "$deps_dir/mihomo" "$app/mihomo"
cp "$deps_dir"/{LICENSE,NOTICE} "$app/licenses/mihomo/"
if [[ "${1:-}" == --prebuilt-backend && -d "$build_dir/prebuilt-licenses" ]]; then
  cp -a "$build_dir/prebuilt-licenses/." "$app/licenses/"
else
  node scripts/collect-app-licenses.mjs "$app/licenses"
fi
"$app/cage" help >/dev/null
"$app/cage-desktop" --version
"$app/cage-desktop" --self-test
"$app/mihomo" -v
printf '%s\n' "$version" > "$app/VERSION"
# Build output only; installed files are changed exclusively by dpkg/apt.
rm -rf "$build_dir/app"
mv "$app" "$build_dir/app"
printf 'Built: %s/app\n' "$build_dir"
