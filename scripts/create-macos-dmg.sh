#!/usr/bin/env bash
set -euo pipefail

stage=${1:?Usage: create-macos-dmg.sh STAGING_DIR [hdiutil options] OUTPUT.dmg}
shift
# hdiutil can underestimate the volume needed for Cage.app and its cloud kit.
# Use logical file sizes, round up to MiB, and leave room for filesystem metadata.
stage_kib=$(/usr/bin/du -Ask "$stage" | cut -f1)
image_mib=$(( (stage_kib + 1023) / 1024 + 128 ))
exec hdiutil create -size "${image_mib}m" -srcfolder "$stage" -format UDZO "$@"
