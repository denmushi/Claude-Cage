#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
# The release and every checksum are pinned in packaging/proxy-core.json.
case "${CAGE_CORE_ARCH:-$(uname -m)}" in
  arm64) platform=darwin-arm64 ;;
  x86_64|amd64) platform=darwin-amd64 ;;
  *) echo 'Unsupported Cage proxy-core architecture' >&2; exit 1 ;;
esac
version=$(node scripts/proxy-core.mjs get version)
pinned_asset=$(node scripts/proxy-core.mjs get asset "$platform")
pinned_source=$(node scripts/proxy-core.mjs get source)
pinned_license=$(node scripts/proxy-core.mjs get license)
IFS=$'\t' read -r asset asset_url checksum <<< "$pinned_asset"
IFS=$'\t' read -r source_file source_url source_checksum <<< "$pinned_source"
IFS=$'\t' read -r license_url license_checksum <<< "$pinned_license"
directory=_output/proxy-core
mkdir -p "$directory"
archive="$directory/$asset"
node scripts/fetch-build-artifact.mjs "$asset_url" "$checksum" "$archive"
gzip -dc "$archive" > "$directory/mihomo.part"
chmod 755 "$directory/mihomo.part"
mv "$directory/mihomo.part" "$directory/mihomo"
if ! node scripts/fetch-build-artifact.mjs "$license_url" "$license_checksum" "$directory/LICENSE"; then
  source_archive="$directory/$source_file"
  echo "Could not verify LICENSE from the cache or $license_url; trying the pinned Mihomo source archive." >&2
  if ! { node scripts/fetch-build-artifact.mjs "$source_url" "$source_checksum" "$source_archive" &&
    tar -xOf "$source_archive" "mihomo-${version#v}/LICENSE" > "$directory/LICENSE.part" &&
    printf '%s  %s\n' "$license_checksum" "$directory/LICENSE.part" | shasum -a 256 -c -s; }; then
    rm -f "$directory/LICENSE.part"
    cat >&2 <<EOF
The Mihomo license could not be obtained or verified. The package requires the upstream LICENSE.
LICENSE: $license_url (SHA-256 $license_checksum)
Source archive: $source_url (SHA-256 $source_checksum)
To retry the download, remove any cached files reported as invalid. Alternatively:
  - Download the plain-text LICENSE from the URL above on a connected machine and copy it to $PWD/$directory/LICENSE
  - Save the source archive above as $PWD/$source_archive
  - Set CAGE_GITHUB_MIRROR to a reachable HTTPS GitHub mirror prefix and rerun the build
EOF
    exit 1
  fi
  mv "$directory/LICENSE.part" "$directory/LICENSE"
fi
cat > "$directory/NOTICE" <<EOF
Mihomo $version, distributed as a separate executable by Cage.
Upstream: https://github.com/MetaCubeX/mihomo
Source for this unmodified binary: $source_url
License: GPL-3.0. See LICENSE.
Archive: $asset
SHA-256: $checksum
Release digest: https://api.github.com/repos/MetaCubeX/mihomo/releases/tags/$version
EOF
"$directory/mihomo" -v
