#!/bin/bash
# Controlled HVF mapping lifecycle regression for the Intel Mac runtime (#1423).
#
#   scripts/test-intel-hvf-mapping.sh SOURCE
#
# SOURCE is one of:
#   - the pinned qemu-11.1.3.tar.xz (checked against its SHA-256, extracted
#     and patched with patch -F 0 exactly as build-intel-macos-runtime.sh does);
#   - a tree prepared by build-intel-macos-runtime.sh, for example
#     _output/intel-runtime/source/qemu-11.1.3 (its patch stamp is checked);
#   - an unpatched tree holding at least include/system/memory.h,
#     system/memory.c and accel/hvf/hvf-all.c of QEMU 11.1.3, which is
#     copied and patched (its version is not verified).
#
# Copies the patched MemoryRegionSection, FlatRange, section_from_flat_range()
# and hvf_set_phys_mem() out of the tree, compiles them unchanged with
# scripts/test-intel-hvf-mapping.c (stubbed QEMU and Hypervisor.framework
# calls) using ${CC:-cc} plus any CFLAGS, and runs the result. No hypervisor
# is used and no guest is started.
set -euo pipefail
repository=$(cd "$(dirname "$0")/.." && pwd)
# shellcheck source=build-intel-macos-runtime.sh
source "$repository/scripts/build-intel-macos-runtime.sh"
if [[ $# != 1 || ! -e $1 ]]; then
    echo 'Usage: scripts/test-intel-hvf-mapping.sh QEMU-11.1.3-ARCHIVE-OR-TREE' >&2
    exit 2
fi
patch_dir="$repository/$INTEL_QEMU_PATCH_DIR"
work=$(mktemp -d "${TMPDIR:-/tmp}/cage-hvf-mapping.XXXXXX")
trap 'rm -rf "$work"' EXIT

if [[ -f $1 ]]; then
    digest=$(shasum -a 256 "$1" | cut -d' ' -f1)
    if [[ $digest != "$QEMU_ARCHIVE_SHA256" ]]; then
        echo "$1 is not the pinned qemu-11.1.3.tar.xz (sha256 $digest)." >&2
        exit 1
    fi
    prepare_qemu_source "$1" "$work" qemu-11.1.3 "$patch_dir"
    tree="$work/qemu-11.1.3"
    echo "Source: pinned qemu-11.1.3.tar.xz with $INTEL_QEMU_PATCH_DIR"
elif [[ -f $1/.cage-qemu-patches ]]; then
    tree=$(cd "$1" && pwd)
    if [[ $(<"$tree/.cage-qemu-patches") != "$(qemu_source_identity "$QEMU_ARCHIVE_SHA256" "$patch_dir")" ]]; then
        echo "$1 was not prepared from the pinned archive with the current $INTEL_QEMU_PATCH_DIR." >&2
        exit 1
    fi
    echo "Source: prepared tree $tree"
else
    mkdir "$work/qemu"
    for file in include/system/memory.h system/memory.c accel/hvf/hvf-all.c; do
        mkdir -p "$work/qemu/$(dirname "$file")"
        cp "$1/$file" "$work/qemu/$file"
    done
    apply_qemu_patches "$work/qemu" "$patch_dir"
    tree="$work/qemu"
    echo "Source: unverified reference tree $1 with $INTEL_QEMU_PATCH_DIR"
fi

# extract FILE START OUTPUT: from the line matching START to the first line
# that closes a top-level block. The compiler rejects an incomplete copy.
extract() {
    awk -v start="$2" 'index($0, start) == 1 {copy = 1} copy {print} copy && /^}/ {exit}' "$tree/$1" > "$work/$3"
    [[ -s $work/$3 ]] || { echo "No '$2' in $1." >&2; exit 1; }
}
extract include/system/memory.h 'struct MemoryRegionSection {' memory-region-section.inc
extract system/memory.c 'struct FlatRange {' flat-range.inc
# section_from_flat_range()'s storage class and type are on the line before.
awk '/^section_from_flat_range\(/ {print previous; copy = 1} copy {print} copy && /^}/ {exit} {previous = $0}' \
    "$tree/system/memory.c" > "$work/section-from-flat-range.inc"
[[ -s $work/section-from-flat-range.inc ]] || { echo 'No section_from_flat_range() in system/memory.c.' >&2; exit 1; }
extract accel/hvf/hvf-all.c 'static void hvf_set_phys_mem(' hvf-set-phys-mem.inc

read -r -a cc <<< "${CC:-cc}"
read -r -a cflags <<< "${CFLAGS:-}"
"${cc[@]}" --version 2>/dev/null | head -n 1 || true
"${cc[@]}" -std=gnu11 -O2 -Wall -Wextra -Werror ${cflags[@]+"${cflags[@]}"} \
    -I "$work" "$repository/scripts/test-intel-hvf-mapping.c" \
    -o "$work/test-intel-hvf-mapping"
"$work/test-intel-hvf-mapping"
