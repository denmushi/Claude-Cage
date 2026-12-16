#!/bin/bash
# Build the Intel Mac runtime from public source. No guest disk is an input.
set -euo pipefail

# Pinned pure-Python wheels used only by QEMU's mkvenv bootstrap (MIT /
# Apache-2.0 OR BSD-2-Clause licensed, never bundled into Cage.app). Kept in
# sync with packaging/windows/dependencies.json.
QEMU_PYTHON_WHEELS=(
    "pip-26.3-py3-none-any.whl|https://files.pythonhosted.org/packages/07/25/ee8c38ae72d66b844ce8eb9711ba905dba21ca1a8a0c960057c41cd23337/pip-26.3-py3-none-any.whl|f3b60b20ffaadd4415ed7957212a38ac63fa4c5fa375bd0f4a797777940fad13"
    "setuptools-84.2.1-py3-none-any.whl|https://files.pythonhosted.org/packages/ef/55/6dc6d6bb953bdfc52519a0059592c52b6e3b8ad51cf8256dffceb55b0610/setuptools-84.2.1-py3-none-any.whl|ca140b45d5325a9478f880e351484f62fef15f336462e449ca0c03c873d589c2"
    "wheel-0.48.0-py3-none-any.whl|https://files.pythonhosted.org/packages/2e/29/69cfbb602cd91690c55d38ba9fe53e6a7e76a6fa647bf38f19c138d25449/wheel-0.48.0-py3-none-any.whl|3217dcc807155e45db462d7ef2431f5ddda0d7273b700d05a67b271ceb1287ab"
    "packaging-26.4-py3-none-any.whl|https://files.pythonhosted.org/packages/ba/7b/5504f91c9c2733f693d7759e50ede5d27119d4da7e5836c46d3b5ff81d56/packaging-26.4-py3-none-any.whl|81383611a09c1bc0b08b76e0fd5829d7c6824c65b27a6aee339da133f4233ea2"
)

download_to() (
    local dest_dir=$1 name=$2 url=$3 expected=$4
    local file="$dest_dir/$name" partial
    mkdir -p "$dest_dir" || return 1
    if [[ -f $file && $(shasum -a 256 "$file" | cut -d' ' -f1) == "$expected" ]]; then
        return 0
    fi
    partial=$(mktemp "$dest_dir/.$name.XXXXXXXX") || return 1
    trap 'rm -f "$partial"' EXIT
    # GNU's redirector may repeatedly send this runner to a dead mirror.
    # Retry the same path at the origin only on transfer failure.
    local -a options=(--disable -fLsS --proto '=https' --proto-redir '=https'
        --connect-timeout 20 --max-time 300 --retry 2 --retry-all-errors)
    if ! curl "${options[@]}" "$url" -o "$partial"; then
        [[ $url == https://ftpmirror.gnu.org/gnu/* ]] || return 1
        curl "${options[@]}" "https://ftp.gnu.org/${url#https://ftpmirror.gnu.org/}" -o "$partial" || return 1
    fi
    if [[ $(shasum -a 256 "$partial" | cut -d' ' -f1) != "$expected" ]]; then
        printf 'SHA-256 mismatch for %s.\n' "$name" >&2
        return 1
    fi
    mv -f "$partial" "$file"
)

prepare_qemu_python_wheels() {
    local python=$1 wheel_dir=$2
    export PIP_DISABLE_PIP_VERSION_CHECK=1
    if [[ -n "${PIP_FIND_LINKS:-}" ]]; then
        export PIP_NO_INDEX=1
        return 0
    fi
    case "${PIP_NO_INDEX:-}" in
        1|[Tt][Rr][Uu][Ee]|[Yy][Ee][Ss]|[Oo][Nn])
            if "$python" -c 'import pip, wheel, qemu.qmp' >/dev/null 2>&1; then
                export PIP_NO_INDEX=1
                return 0
            fi
            ;;
    esac
    local entry name url expected
    for entry in "${QEMU_PYTHON_WHEELS[@]}"; do
        IFS='|' read -r name url expected <<< "$entry"
        if ! download_to "$wheel_dir" "$name" "$url" "$expected"; then
            printf 'Failed to fetch QEMU Python build wheel %s. For offline or PyPI-restricted networks, place the verified wheels in %s, set PIP_FIND_LINKS, or pre-install pip/wheel/qemu.qmp in CAGE_BUILD_PYTHON with PIP_NO_INDEX=1 (see docs/intel-macos-development.md).\n' "$name" "$wheel_dir" >&2
            return 1
        fi
    done
    # pip splits PIP_FIND_LINKS on whitespace. A file URI keeps paths with
    # spaces or non-ASCII characters as one verified offline location.
    PIP_FIND_LINKS=$("$python" -c 'from pathlib import Path; import sys; print(Path(sys.argv[1]).resolve().as_uri())' "$wheel_dir")
    export PIP_NO_INDEX=1 PIP_FIND_LINKS
}

# Cage's QEMU patches for the Intel Mac runtime only. The Windows runtime
# applies patches/qemu; Apple Silicon ships no QEMU.
INTEL_QEMU_PATCH_DIR=patches/qemu-intel-macos
QEMU_ARCHIVE_SHA256=5a8289c7940dc77d3873c81a6c29ba3afe1446fc9d36e77fa1658cdbecb84b22

# The identity of a prepared QEMU tree: the source archive and each patch
# in application order. Written into the tree and the build directory.
qemu_source_identity() {
    local archive_digest=$1 patch_dir=$2 patch digest found=false LC_ALL=C
    printf 'source %s\n' "$archive_digest"
    for patch in "$patch_dir"/*.patch; do
        [[ -f $patch ]] || continue
        found=true
        digest=$(shasum -a 256 "$patch" | cut -d' ' -f1) || return 1
        printf 'patch %s %s\n' "$digest" "${patch##*/}"
    done
    $found || { printf 'No QEMU patches in %s.\n' "$patch_dir" >&2; return 1; }
}

apply_qemu_patches() {
    local source_dir=$1 patch_dir=$2 patch found=false LC_ALL=C
    for patch in "$patch_dir"/*.patch; do
        [[ -f $patch ]] || continue
        found=true
        # Exact context only (-F 0); an already applied patch fails (-N -t).
        patch -p1 -N -t -F 0 -d "$source_dir" < "$patch" || {
            printf 'Failed to apply %s to the QEMU source.\n' "$patch" >&2
            return 1
        }
    done
    $found || { printf 'No QEMU patches in %s.\n' "$patch_dir" >&2; return 1; }
}

# Extract the archive's top directory NAME into PARENT with every patch
# applied. A tree with the same identity is reused; any other tree there
# (including an unpatched one from an earlier build) is replaced as a whole
# and never patched a second time. Interrupted runs leave no stamped tree.
prepare_qemu_source() {
    local archive=$1 parent=$2 name=$3 patch_dir=$4 digest identity stage
    digest=$(shasum -a 256 "$archive" | cut -d' ' -f1) || return 1
    [[ $digest =~ ^[0-9a-f]{64}$ ]] || return 1
    identity=$(qemu_source_identity "$digest" "$patch_dir") || return 1
    if [[ -f $parent/$name/.cage-qemu-patches && $(<"$parent/$name/.cage-qemu-patches") == "$identity" ]]; then
        return 0
    fi
    mkdir -p "$parent" || return 1
    stage=$(mktemp -d "$parent/.$name.XXXXXX") || return 1
    if ! tar -xf "$archive" -C "$stage" || [[ ! -d $stage/$name ]] ||
        ! apply_qemu_patches "$stage/$name" "$patch_dir" ||
        ! printf '%s\n' "$identity" > "$stage/$name/.cage-qemu-patches"; then
        rm -rf "$stage"
        return 1
    fi
    rm -rf "${parent:?}/$name" && mv "$stage/$name" "$parent/$name" && rm -rf "$stage"
}

# The bundled shared PCRE2 failed to load an internal symbol during qemu-img
# startup on Intel macOS (#1673). Link the pinned archive into private GLib.
PCRE2_VERSION=10.47
PCRE2_CONFIGURE_FLAGS=(--disable-shared --enable-static --enable-jit --disable-pcre2grep --disable-pcre2test)

pcre2_build_identity() {
    printf 'pcre2-%s %s\n' "$PCRE2_VERSION" "${PCRE2_CONFIGURE_FLAGS[*]}"
}

# Keep the private dependency prefix only when it holds the static PCRE2 of
# this identity and no shared libpcre2. Otherwise (including any cache from
# before the stamp existed) discard it with everything linked against it:
# PCRE2's build, GLib's build and the QEMU build and install prefix.
reset_stale_pcre2() {
    local cache=$1 identity=$2 dylib current=false
    if [[ -f $cache/dependencies/.cage-pcre2 && $(<"$cache/dependencies/.cage-pcre2") == "$identity" &&
        -f $cache/dependencies/lib/libpcre2-8.a ]]; then
        current=true
    fi
    for dylib in "$cache/dependencies/lib"/libpcre2-*.dylib; do
        if [[ -e $dylib || -L $dylib ]]; then current=false; fi
    done
    $current && return 0
    rm -rf "${cache:?}/dependencies" "$cache/pcre-build" "$cache/glib-build" "$cache/build" "$cache/prefix"
}

# Name the archive itself in libpcre2-8.pc, so that no -L directory earlier on
# GLib's link line (such as a Homebrew prefix with a shared libpcre2) can
# supply PCRE2 instead.
pin_static_pcre2_pkgconfig() {
    local pc=$1 pinned='Libs: ${libdir}/libpcre2-8.a'
    sed 's#^Libs:.*#'"$pinned"'#' "$pc" > "$pc.tmp" || return 1
    if ! grep -qxF "$pinned" "$pc.tmp"; then
        rm -f "$pc.tmp"
        printf 'No Libs line to pin in %s.\n' "$pc" >&2
        return 1
    fi
    mv -f "$pc.tmp" "$pc"
}

if [[ "${BASH_SOURCE[0]}" != "$0" ]]; then
    return 0
fi

cd "$(dirname "$0")/.."
[[ $(uname -s) == Darwin && $(uname -m) == x86_64 && $# == 1 && $1 == /* && ! -e $1 ]] || exit 2
destination=$1
cache="$PWD/_output/intel-runtime"
mkdir -p "$cache/downloads" "$cache/source"
download() {
    download_to "$cache/downloads" "$@"
}
download qemu-11.1.3.tar.xz https://download.qemu.org/qemu-11.1.3.tar.xz "$QEMU_ARCHIVE_SHA256"
download glib-2.88.3-source.tar.xz https://download.gnome.org/sources/glib/2.88/glib-2.88.3.tar.xz ab24d24e698dfa1e408b7bcdb508f4aafc906185a8b8ce72fdf79bbbdc9b383b
download pcre2-10.47.tar.bz2 https://github.com/PCRE2Project/pcre2/releases/download/pcre2-10.47/pcre2-10.47.tar.bz2 47fe8c99461250d42f89e6e8fdaeba9da057855d06eb7fc08d9ca03fd08d7bc7
prepare_qemu_source "$cache/downloads/qemu-11.1.3.tar.xz" "$cache/source" qemu-11.1.3 "$PWD/$INTEL_QEMU_PATCH_DIR"
qemu_identity=$(<"$cache/source/qemu-11.1.3/.cage-qemu-patches")
python=${CAGE_BUILD_PYTHON:-python3}
"$python" -c 'import sys; assert sys.version_info >= (3, 11), "QEMU build needs Python 3.11 or newer"'
command -v ninja >/dev/null
command -v pkg-config >/dev/null
export MACOSX_DEPLOYMENT_TARGET=14.0
sdk=$(xcrun --show-sdk-path)
mkdir -p "$cache/pkgconfig"
# Homebrew keeps some formulae, such as pixman, outside the default pkg-config
# search path. Add the installed ones that QEMU links against.
if command -v brew >/dev/null; then
    for formula in pixman libffi; do
        if prefix=$(brew --prefix "$formula" 2>/dev/null) && [[ -d $prefix/lib/pkgconfig ]]; then
            PKG_CONFIG_PATH="$prefix/lib/pkgconfig${PKG_CONFIG_PATH:+:$PKG_CONFIG_PATH}"
        fi
    done
    export PKG_CONFIG_PATH
fi
ffi_pc=$(pkg-config --variable=pcfiledir libffi)/libffi.pc
sed "s#^homebrew_sdkroot=.*#homebrew_sdkroot=$sdk#" "$ffi_pc" > "$cache/pkgconfig/libffi.pc"
export PKG_CONFIG_PATH="$cache/pkgconfig:${PKG_CONFIG_PATH:-}"
if [[ ! -d $cache/source/pcre2-$PCRE2_VERSION ]]; then tar -xf "$cache/downloads/pcre2-$PCRE2_VERSION.tar.bz2" -C "$cache/source"; fi
pcre2_identity=$(pcre2_build_identity)
reset_stale_pcre2 "$cache" "$pcre2_identity"
if [[ ! -f $cache/dependencies/.cage-pcre2 ]]; then
    mkdir -p "$cache/pcre-build"
    (
        cd "$cache/pcre-build"
        "../source/pcre2-$PCRE2_VERSION/configure" --prefix="$cache/dependencies" "${PCRE2_CONFIGURE_FLAGS[@]}"
        make -j "${CAGE_BUILD_JOBS:-8}"
        make install
    )
    pin_static_pcre2_pkgconfig "$cache/dependencies/lib/pkgconfig/libpcre2-8.pc"
    printf '%s\n' "$pcre2_identity" > "$cache/dependencies/.cage-pcre2"
fi
export PKG_CONFIG_PATH="$cache/dependencies/lib/pkgconfig:$PKG_CONFIG_PATH"
if [[ ! -d $cache/source/glib-2.88.3 ]]; then tar -xf "$cache/downloads/glib-2.88.3-source.tar.xz" -C "$cache/source"; fi
glib_identity="$sdk $pcre2_identity"
if [[ ! -f $cache/glib-build/.cage-sdk || $(<"$cache/glib-build/.cage-sdk") != "$glib_identity" ]]; then
    setup=(meson setup)
    if [[ -f $cache/glib-build/build.ninja ]]; then setup+=(--wipe); fi
    "${setup[@]}" "$cache/glib-build" "$cache/source/glib-2.88.3" --prefix="$cache/dependencies" \
        -Ddefault_library=both -Dintrospection=disabled -Dtests=false -Dinstalled_tests=false -Ddocumentation=false -Dnls=disabled
    printf '%s\n' "$glib_identity" > "$cache/glib-build/.cage-sdk"
fi
ninja -C "$cache/glib-build" -j "${CAGE_BUILD_JOBS:-8}"
ninja -C "$cache/glib-build" install
export PKG_CONFIG_PATH="$cache/dependencies/lib/pkgconfig:${PKG_CONFIG_PATH:-}"
# Objects from another source identity (an unpatched tree from an earlier
# build, or other patches) must not be reused: a re-extracted file keeps the
# archive's older timestamp, which ninja would not rebuild.
if [[ ! -f $cache/build/.cage-qemu-patches || $(<"$cache/build/.cage-qemu-patches") != "$qemu_identity" ]]; then
    rm -rf "$cache/build" "$cache/prefix"
fi
mkdir -p "$cache/build"
(
    cd "$cache/build"
    if [[ ! -f build.ninja || ! -f .cage-private-glib ]]; then
        prepare_qemu_python_wheels "$python" "$cache/python-wheels"
        ../source/qemu-11.1.3/configure --target-list=x86_64-softmmu \
            --prefix="$cache/prefix" --python="$(command -v "$python")" \
            --without-default-features --enable-system --enable-tools \
            --enable-hvf --enable-pvg --enable-pixman --enable-install-blobs \
            --disable-docs --disable-guest-agent --disable-werror
        touch .cage-private-glib
        printf '%s\n' "$qemu_identity" > .cage-qemu-patches
    fi
    ninja -j "${CAGE_BUILD_JOBS:-8}"
    ninja install
)
"$python" scripts/package-intel-macos-runtime.py "$cache" "$destination" "${CAGE_SIGNING_IDENTITY:--}"
