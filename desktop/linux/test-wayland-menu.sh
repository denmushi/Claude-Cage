#!/usr/bin/env bash
# Run from an Ubuntu Wayland session with appmenu-gtk3-module installed.
# Arguments are the native executable and report path used by test-smoke.mjs.
set -euo pipefail

module=$(dpkg-query -L appmenu-gtk3-module | awk '/\/libappmenu-gtk-module\.so$/ {print}')
[[ -f "$module" ]] || { echo 'Install appmenu-gtk3-module to test Wayland menu startup.' >&2; exit 1; }

export GDK_BACKEND=wayland
export GTK_MODULES="${GTK_MODULES:+$GTK_MODULES:}$module"
exec node "$(dirname "$0")/test-smoke.mjs" "$@"
