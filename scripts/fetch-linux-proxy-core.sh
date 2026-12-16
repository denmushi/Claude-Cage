#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
# The release and every checksum are pinned in packaging/proxy-core.json.
directory="$PWD/_output/linux-deps"
arch=amd64
case "$#:${1:-}:${2:-}" in
  0::|2:--arch:amd64) ;;
  2:--arch:arm64) arch=arm64; directory="$directory/arm64" ;;
  *) echo "Usage: $0 [--arch amd64|arm64]" >&2; exit 2 ;;
esac
mkdir -p "$directory"
version=$(node scripts/proxy-core.mjs get version)
pinned_asset=$(node scripts/proxy-core.mjs get asset "linux-$arch")
pinned_source=$(node scripts/proxy-core.mjs get source)
IFS=$'\t' read -r asset asset_url checksum <<< "$pinned_asset"
IFS=$'\t' read -r source_file source_url source_checksum <<< "$pinned_source"
node scripts/fetch-build-artifact.mjs "$asset_url" "$checksum" "$directory/$asset"
node scripts/fetch-build-artifact.mjs "$source_url" "$source_checksum" "$directory/$source_file"
gzip -dc "$directory/$asset" > "$directory/mihomo.part"
chmod 755 "$directory/mihomo.part"
mv "$directory/mihomo.part" "$directory/mihomo"
tar -xOf "$directory/$source_file" "mihomo-${version#v}/LICENSE" > "$directory/LICENSE"
cat > "$directory/NOTICE" <<EOF
Mihomo $version, unmodified executable distributed under GPL-3.0.
Source: https://github.com/MetaCubeX/mihomo/tree/$version
Corresponding source accompanies the Cage Linux release as $source_file.
Binary checksum and download URL: packaging/proxy-core.json in Cage sources.
EOF
