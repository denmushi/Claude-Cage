#!/bin/bash
set -euo pipefail

# build-intel-macos-runtime.sh builds its own pinned GLib and PCRE2.
# Reinstalling outdated formulae can trigger unrelated source builds on Intel.
for formula in gettext libffi pixman pkgconf ninja; do
    if [[ -z $(brew list --versions "$formula") ]]; then
        brew install "$formula"
    fi
done

# Use actions/setup-python for Meson. Homebrew's Python tries to link over
# the Python framework already installed on the Intel runner.
python3 -m pip install --disable-pip-version-check --no-index --no-deps \
    'https://files.pythonhosted.org/packages/9c/d5/582789135863eec7c8c1fa31fbde401b3d5d82dbbb4a0973351a1698f738/meson-1.10.1-py3-none-any.whl#sha256=fe43d1cc2e6de146fbea78f3a062194bcc0e779efc8a0f0d7c35544dfb86731f'
