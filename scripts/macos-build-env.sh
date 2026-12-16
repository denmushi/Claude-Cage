# Sourced by the macOS build scripts. Checks the host toolchain before the long
# build and keeps caches inside the workspace when the user cache locations are
# not writable (for example in an agent sandbox that only allows the checkout).
# Sets swift_flags for every xcrun swiftc / xcrun swift call; expand it as
# ${swift_flags[@]+"${swift_flags[@]}"} so an empty array works under set -u
# in the bash 3.2 that ships with macOS. macos_check_toolchain may add a private
# Clang VFS overlay to it (#1095), so every Swift compile must pass it.

macos_build_cache="$PWD/_output/cache"
swift_flags=()

macos_writable_directory() {
  local directory="$1"
  [[ -n "$directory" ]] || return 1
  mkdir -p "$directory" 2>/dev/null || return 1
  local probe
  probe="$(mktemp "$directory/.cage-write-check.XXXXXX" 2>/dev/null)" || return 1
  rm -f "$probe"
}

macos_prepare_caches() {
  # macOS mktemp ignores TMPDIR for default templates; the scripts pass
  # templates under _output, so only tool caches need redirecting here.
  if ! macos_writable_directory "${npm_config_cache:-$HOME/.npm}"; then
    export npm_config_cache="$macos_build_cache/npm"
    mkdir -p "$npm_config_cache"
    printf 'npm cache is not writable; using %s\n' "$npm_config_cache" >&2
  fi
  if ! macos_writable_directory "${UV_CACHE_DIR:-${XDG_CACHE_HOME:-$HOME/.cache}/uv}"; then
    export UV_CACHE_DIR="$macos_build_cache/uv"
    mkdir -p "$UV_CACHE_DIR"
    printf 'uv cache is not writable; using %s\n' "$UV_CACHE_DIR" >&2
  fi
  local user_cache
  user_cache="$(getconf DARWIN_USER_CACHE_DIR 2>/dev/null || true)"
  if ! macos_writable_directory "${user_cache:+${user_cache%/}/clang/ModuleCache}"; then
    local modules="$macos_build_cache/swift-modules"
    mkdir -p "$modules"
    # swiftc needs both: its own module cache and the one ClangImporter uses.
    swift_flags=(-module-cache-path "$modules" -Xcc "-fmodules-cache-path=$modules")
    printf 'Swift module cache is not writable; using %s\n' "$modules" >&2
  fi
}

# Vite 8 loads a native Rolldown binding whose package declares this range;
# older Node.js makes npm skip the optional binding with only an EBADENGINE
# warning, and vite build later fails with "Cannot find native binding".
# Keep in sync with engines.node in ui/package.json.
macos_node_range='^20.19.0 || >=22.12.0'

macos_node_supported() {
  [[ "$1" =~ ^v?([0-9]+)\.([0-9]+)\.([0-9]+) ]] || return 1
  local major="${BASH_REMATCH[1]}" minor="${BASH_REMATCH[2]}"
  (( major == 20 && minor >= 19 )) && return 0
  (( major == 22 && minor >= 12 )) && return 0
  (( major > 22 ))
}

# ui/package-lock.json uses lockfileVersion 3. npm documents that format as
# "the lockfile version used by npm v9+, backwards compatible to npm v7"; npm 6
# cannot read it, so npm ci fails only after the proxy core download (#1443).
# A newer Node.js does not imply a newer npm: an older global npm can come
# first on PATH. Keep in sync with lockfileVersion in ui/package-lock.json.
macos_npm_minimum=7

macos_npm_supported() {
  [[ "$1" =~ ^v?([0-9]+)\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$ ]] || return 1
  (( 10#${BASH_REMATCH[1]} >= macos_npm_minimum ))
}

# Follows symlinks with shell builtins (and readlink when present) so the
# message shows which installation a PATH entry belongs to.
macos_resolve_path() {
  local path="$1" target dir i=0
  while [[ -L "$path" ]] && (( i++ < 40 )); do
    target="$(readlink "$path" 2>/dev/null)" || break
    [[ "$target" == /* ]] || target="${path%/*}/$target"
    path="$target"
  done
  if [[ "$path" == */* ]] && dir="$(cd -P "${path%/*}" 2>/dev/null && pwd)"; then
    path="${dir%/}/${path##*/}"
  fi
  printf '%s\n' "$path"
}

macos_check_node() {
  local version node_path
  if ! node_path="$(command -v node)"; then
    printf 'Building the workbench UI requires Node.js %s: https://nodejs.org/\n' "$macos_node_range" >&2
    exit 1
  fi
  version="$(node -v 2>/dev/null || true)"
  if ! macos_node_supported "$version"; then
    printf 'Building the workbench UI requires Node.js %s; found %s at %s. Install a supported Node.js and put it first on PATH, then rerun.\n' \
      "$macos_node_range" "${version:-an unknown version}" "$node_path" >&2
    exit 1
  fi
  macos_check_npm "$version" "$node_path"
}

# Called by macos_check_node with the checked Node.js version and path. Only
# reports; it never installs or upgrades npm.
macos_check_npm() {
  local node_version="$1" node_path="$2" npm_path npm_version npm_resolved node_resolved
  node_resolved="$(macos_resolve_path "$node_path")"
  if ! npm_path="$(command -v npm)"; then
    printf 'Building the workbench UI requires npm %s or later to read ui/package-lock.json (lockfileVersion 3), but npm is not on PATH. Node.js %s is at %s (%s). Put the npm that ships with this Node.js on PATH, then rerun. This script does not install npm.\n' \
      "$macos_npm_minimum" "$node_version" "$node_path" "$node_resolved" >&2
    exit 1
  fi
  npm_resolved="$(macos_resolve_path "$npm_path")"
  # npm 6 on a newer Node.js may warn on stderr or fail; only stdout is the version.
  npm_version="$(npm -v 2>/dev/null)" || npm_version=""
  if ! macos_npm_supported "$npm_version"; then
    printf 'Building the workbench UI requires npm %s or later to read ui/package-lock.json (lockfileVersion 3); found npm %s at %s (%s). Node.js %s is at %s (%s). An older npm comes first on PATH: run "type -a npm", then put the npm that ships with this Node.js first on PATH or remove the old one, and rerun. This script does not install or upgrade npm.\n' \
      "$macos_npm_minimum" "${npm_version:-of an unknown version}" "$npm_path" "$npm_resolved" \
      "$node_version" "$node_path" "$node_resolved" >&2
    exit 1
  fi
  printf 'Using Node.js %s at %s (%s) and npm %s at %s (%s)\n' \
    "$node_version" "$node_path" "$node_resolved" "$npm_version" "$npm_path" "$npm_resolved" >&2
}

macos_link_probe() {
  local directory="$1"
  printf 'int main(void) { return 0; }\n' > "$directory/probe.c"
  xcrun clang -mmacosx-version-min=14.0 -framework CoreFoundation -framework Security \
    "$directory/probe.c" -o "$directory/probe" 2> "$directory/probe.log"
}

macos_swift_probe() {
  local directory="$1"
  printf 'import Cocoa\n' > "$directory/probe.swift"
  xcrun swiftc ${swift_flags[@]+"${swift_flags[@]}"} -typecheck "$directory/probe.swift" 2> "$directory/swift.log"
}

macos_swift_sdk_mismatch() {
  grep -Eq 'this SDK is not supported by the compiler|compiled with a newer version of the compiler' "$1"
}

macos_json_string() {
  [[ "$1" != *[[:cntrl:]]* ]] || return 1
  printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g')"
}

macos_modulemap_names() {
  { grep -Eo '(^|[^[:alnum:]_])module[[:space:]]+[[:alnum:]_]+' "$1" || true; } |
    awk '$NF != "SwiftBridging" { print $NF }' | sort
}

# Resolve the replacement next to the overlay so a moved checkout can reuse both.
macos_vfs_overlay() {
  local root external
  root="$(macos_json_string "$1")" && external="$(macos_json_string "$2")" || return 1
  printf '{"version":0,"case-sensitive":"false","overlay-relative":true,"roots":[{"name":%s,"type":"directory","contents":[{"name":"module.modulemap","type":"file","external-contents":%s}]}]}\n' \
    "$root" "$external"
}

# Publishes $1 at $2 with a no-clobber hard link (atomic on one file system).
# An existing file is accepted only if it has identical content.
macos_publish() { ln "$1" "$2" 2>/dev/null || cmp -s "$1" "$2"; }

# An in-place Command Line Tools update can leave the old
# usr/include/swift/module.modulemap next to the newer bridging.modulemap, both
# defining SwiftBridging (#1095). Only when the diagnostic names exactly those
# two files and the old file has nothing but a plain SwiftBridging block to
# drop, map it to a copy without that block through a Clang VFS overlay for
# this build's swiftc calls. The candidate is probed inside $probe, then
# published under a name derived from the toolchain path and the old file's
# content; published files are never rewritten or deleted, so concurrent builds
# in one checkout can share them. The toolchain is never modified.
macos_swift_bridging_overlay() {
  local probe="$1" log="$1/swift.log" swiftc include key
  swiftc="$(xcrun --find swiftc 2>/dev/null)" || return 1
  [[ "$swiftc" == /*/bin/swiftc && "$swiftc" != *[[:cntrl:]]* ]] || return 1
  include="${swiftc%/bin/swiftc}/include/swift"
  local old="$include/module.modulemap" new="$include/bridging.modulemap"
  # The second grep reads all input (no -q) so pipefail never sees SIGPIPE.
  grep -F "error: redefinition of module 'SwiftBridging'" "$log" | grep -F -e "$old:" -e "$new:" > /dev/null &&
    grep -Fq "$old:" "$log" && grep -Fq "$new:" "$log" && [[ -f "$old" && -f "$new" ]] &&
    grep -Eq '^module[[:space:]]+SwiftBridging([[:space:]{]|$)' "$new" || return 1
  # Remove one unindented "module SwiftBridging {" ... "}" block whose body has
  # no braces; anything else (attributes, submodules, text after the closing
  # brace other than a // comment) keeps the original error.
  awk '
    state == 0 && /^module[[:space:]]+SwiftBridging[[:space:]]*[{][[:space:]]*$/ { state = 1; next }
    state == 1 && /^[}][[:space:]]*(\/\/.*)?$/ { state = 2; next }
    state == 1 && /[{}]/ { exit 1 }
    state == 1 { next }
    { print }
    END { exit state != 2 }
  ' "$old" > "$probe/bridging.modulemap" &&
    ! grep -q SwiftBridging "$probe/bridging.modulemap" &&
    [[ "$(macos_modulemap_names "$old")" == "$(macos_modulemap_names "$probe/bridging.modulemap")" ]] &&
    macos_vfs_overlay "$include" "bridging.modulemap" > "$probe/bridging.yaml" || return 1
  local status=0
  local saved=(${swift_flags[@]+"${swift_flags[@]}"})
  swift_flags+=(-Xcc -ivfsoverlay -Xcc "$probe/bridging.yaml")
  mkdir -p "$probe/bridging"
  macos_swift_probe "$probe/bridging" || status=1
  swift_flags=(${saved[@]+"${saved[@]}"})
  (( status == 0 )) || return 1
  key="$( { printf 'swift-bridging-v2\n%s\n' "$include"; cat "$old"; } | shasum -a 256)" || return 1
  key="${key%% *}"
  [[ "$key" =~ ^[0-9a-f]{64}$ ]] || return 1
  local cache="$macos_build_cache/swift-bridging"
  mkdir -p "$cache" &&
    macos_publish "$probe/bridging.modulemap" "$cache/$key.modulemap" &&
    macos_vfs_overlay "$include" "$key.modulemap" > "$probe/published.yaml" &&
    macos_publish "$probe/published.yaml" "$cache/$key.yaml" || return 1
  swift_flags+=(-Xcc -ivfsoverlay -Xcc "$cache/$key.yaml")
  printf 'The Command Line Tools contain a leftover %s that duplicates SwiftBridging from bridging.modulemap; this build maps it to %s without that module. Reinstalling the Command Line Tools removes the leftover file.\n' "$old" "$cache/$key.modulemap" >&2
}

macos_sdk_roots() {
  local developer
  developer="$(xcode-select -p 2>/dev/null || true)"
  if [[ -n "$developer" ]]; then
    printf '%s\n' "$developer/SDKs" "$developer/Platforms/MacOSX.platform/Developer/SDKs"
  fi
  printf '%s\n' /Library/Developer/CommandLineTools/SDKs
}

macos_list_installed_sdks() {
  local root path name
  while IFS= read -r root; do
    [[ -d "$root" ]] || continue
    (find "$root" -maxdepth 1 -name 'MacOSX[0-9]*.sdk' -type d 2>/dev/null || true) | while IFS= read -r path; do
      name="${path##*/MacOSX}"
      printf '%s\t%s\n' "${name%.sdk}" "$path"
    done
  done < <(macos_sdk_roots) | sort -V -r | awk -F '\t' '!seen[$2]++ { print $2 }'
}

# Probes installed SDKs newest-to-oldest in an isolated subdirectory so failing
# candidates never overwrite the original default-SDK error logs.
macos_select_compatible_sdk() {
  local probe="$1" reason="$2" require_swift="$3"
  local candidate="$probe/candidate"
  mkdir -p "$candidate"
  local sdk
  while IFS= read -r sdk; do
    [[ -n "$sdk" ]] || continue
    if ! SDKROOT="$sdk" macos_link_probe "$candidate"; then
      continue
    fi
    if [[ "$require_swift" == true ]] && ! SDKROOT="$sdk" macos_swift_probe "$candidate"; then
      continue
    fi
    export SDKROOT="$sdk"
    printf 'The default macOS SDK is newer than this %s; using %s\n' "$reason" "$SDKROOT" >&2
    return 0
  done < <(macos_list_installed_sdks)
  return 1
}

macos_check_toolchain() {
  mkdir -p "$PWD/_output"
  local probe
  probe="$(mktemp -d "$PWD/_output/toolchain-check.XXXXXX")"
  # cgo links against the default SDK. Command Line Tools can install an SDK
  # newer than their clang understands (tapi: unknown architecture arm64e.x1) or
  # newer than their swiftc can import (this SDK is not supported by the compiler).
  if ! macos_link_probe "$probe"; then
    if [[ -z "${SDKROOT:-}" ]] && grep -q 'unknown architecture' "$probe/probe.log"; then
      if macos_select_compatible_sdk "$probe" clang true; then
        rm -rf "$probe"
        return 0
      fi
      # No installed SDK passed both clang and swiftc; if one can still link C,
      # select it so the Swift probe below reports the real Swift failure.
      macos_select_compatible_sdk "$probe" clang false || true
    fi
    if [[ -z "${SDKROOT:-}" ]] || ! macos_link_probe "$probe"; then
      cat "$probe/probe.log" >&2
      echo 'The macOS C toolchain cannot link a minimal program. If the error mentions an unknown architecture, the default SDK is newer than clang: update Xcode or the Command Line Tools, or set SDKROOT to an older SDK from xcrun --show-sdk-path.' >&2
      rm -rf "$probe"
      exit 1
    fi
  fi
  if ! macos_swift_probe "$probe"; then
    if [[ -z "${SDKROOT:-}" ]] && macos_swift_sdk_mismatch "$probe/swift.log"; then
      if macos_select_compatible_sdk "$probe" swiftc true; then
        rm -rf "$probe"
        return 0
      fi
    fi
    if macos_swift_bridging_overlay "$probe"; then
      rm -rf "$probe"
      return 0
    fi
    cat "$probe/swift.log" >&2
    if grep -q "redefinition of module 'SwiftBridging'" "$probe/swift.log"; then
      echo 'The Command Line Tools contain leftover module maps from an older version (both usr/include/swift/module.modulemap and bridging.modulemap define SwiftBridging) that the build could not safely work around. Reinstall the Command Line Tools, or select Xcode with xcode-select, then retry.' >&2
    elif macos_swift_sdk_mismatch "$probe/swift.log"; then
      echo 'The selected macOS SDK is newer than xcrun swiftc. Update Xcode or the Command Line Tools, or set SDKROOT to an older installed SDK that matches this swiftc (check xcrun --show-sdk-path and the SDKs directory).' >&2
    else
      echo 'xcrun swiftc cannot import Cocoa. Check xcode-select -p and the installed Xcode or Command Line Tools.' >&2
    fi
    rm -rf "$probe"
    exit 1
  fi
  rm -rf "$probe"
}

# Prints the C compiler go would use for cgo on darwin/$1: the CC environment
# variable, a go env -w setting, or the toolchain default. Module discovery
# and toolchain downloads are disabled for this lookup.
macos_go_cc() {
  local cc go_command="${GO-go}"
  cc="$(GOOS=darwin GOARCH="$1" GO111MODULE=off GOWORK=off GOTOOLCHAIN=local "$go_command" env CC 2>/dev/null)" || cc=''
  printf '%s\n' "${cc:-${CC:-unknown}}"
}

# macos_check_toolchain probes xcrun clang, but cgo uses go's own CC (often an
# inherited CC such as a Conda cross clang) with go's -arch flags and the
# CGO_* flags (#1681). Build a minimal cgo program with the same Objective-C
# and Foundation flags as vz, for the GOARCH the backend is built for, so an
# incompatible compiler stops before the downloads. Its own module with
# GOTOOLCHAIN=local and GOWORK=off keeps the probe offline. Called only by
# scripts that build cgo code. Leave compound GO overrides to make so that
# the preflight does not accidentally use a different compiler or wrapper.
macos_check_cgo_compiler() {
  local goarch="$1" probe status=0 go_command
  [[ "${CGO_ENABLED:-1}" != 0 ]] || return 0
  go_command="$(command -v "${GO-go}")" || return 0
  [[ "$go_command" == /* ]] || go_command="$PWD/$go_command"
  mkdir -p "$PWD/_output"
  probe="$(mktemp -d "$PWD/_output/cgo-check.XXXXXX")"
  printf 'module cagecgoprobe\n\ngo 1.21\n' > "$probe/go.mod"
  cat > "$probe/main.go" <<'GO'
package main

/*
#cgo CFLAGS: -mmacosx-version-min=11 -x objective-c -fno-objc-arc
#cgo LDFLAGS: -lobjc -framework Foundation
#import <Foundation/Foundation.h>
static NSUInteger cageProbe(void) { return [@"cage" length]; }
*/
import "C"

func main() { _ = C.cageProbe() }
GO
  (cd "$probe" && GOOS=darwin GOARCH="$goarch" CGO_ENABLED=1 GOFLAGS= GOWORK=off GOTOOLCHAIN=local \
    "$go_command" build -o cgo-probe .) > "$probe/build.log" 2>&1 || status=$?
  if (( status != 0 )); then
    local compiler source='go env (a go env -w setting or the Go default)'
    compiler="$(macos_go_cc "$goarch")"
    [[ -z "${CC:-}" ]] || source='the CC environment variable'
    cat "$probe/build.log" >&2
    printf 'Go cannot build a minimal cgo program for darwin/%s that imports Foundation, so the Cage backend would fail to compile. cgo uses CC=%s from %s, not xcrun clang, together with CGO_CFLAGS/CGO_LDFLAGS. If CC, CXX or compiler flags come from another toolchain (for example an activated Conda environment), unset them or deactivate it, or set CC to a compiler for this SDK such as CC="$(xcrun --find clang)", then rerun.\n' \
      "$goarch" "$compiler" "$source" >&2
    rm -rf "$probe"
    exit 1
  fi
  rm -rf "$probe"
}

# True when a go build log shows a module, checksum or toolchain download
# failure, the only case where GOPROXY/GOSUMDB mirrors help.
macos_go_download_failure() {
  grep -Eq 'Get "?https?://|reading https?://|toolchain not available|unrecognized import path|unable to access '"'"'https?://|^go: .*(dial tcp|i/o timeout|TLS handshake timeout|no such host|connection (refused|reset)|proxyconnect)' "$1"
}

# File Provider (iCloud Drive, other sync clients) adds Finder information and
# provider attributes that codesign rejects as detritus. Signing covers only
# the bundle's contents, so clear extended attributes first. Licenses copied
# from the Go module cache are 0444, and xattr cannot remove attributes such
# as com.apple.provenance from a file its owner cannot write.
macos_clear_bundle_attributes() {
  chmod -R u+w "$1" 2>/dev/null || true
  if ! xattr -cr "$1" 2>/dev/null; then
    echo "Could not clear extended attributes in $1. If codesign reports detritus, build from a directory that is not managed by a file sync client." >&2
  fi
}
