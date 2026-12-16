#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
temporary="$(mktemp -d)"
trap 'rm -rf "$temporary"' EXIT
source scripts/macos-build-env.sh
macos_check_toolchain
xcrun swiftc ${swift_flags[@]+"${swift_flags[@]}"} -O -parse-as-library -framework Cocoa -framework UniformTypeIdentifiers desktop/SharedClipboard.swift desktop/SharedClipboardTests.swift -o "$temporary/shared-clipboard-tests"
"$temporary/shared-clipboard-tests" "$@"
