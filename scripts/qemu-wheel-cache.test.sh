#!/usr/bin/env bash
set -euo pipefail

# Run the real configure phase with a small source archive. The native
# interpreter must be able to open the one offline location passed to pip.
export PATH="/usr/bin:$PATH"
root=$(cygpath -u "$1")
script=$(dirname "$(cygpath -u "$0")")/build-qemu-windows.sh
cache="$root/wheel cache #中文"
mkdir -p "$root/fixture" "$root/patches" "$cache"
printf 'local' > "$cache/marker"
printf 'before\n' > "$root/fixture/version"
printf '%s\n' '--- a/version' '+++ b/version' '@@ -1 +1 @@' '-before' '+after' > "$root/patches/test.patch"
cat > "$root/fixture/configure" <<'CONFIGURE'
#!/usr/bin/env bash
set -eu
"$MINGW_PREFIX/bin/python.exe" - <<'PY'
import os
from pathlib import Path
from urllib.parse import urlsplit
from urllib.request import url2pathname
assert os.environ["PIP_NO_INDEX"] == "1"
location, = os.environ["PIP_FIND_LINKS"].split()
url = urlsplit(location)
assert url.scheme == "file" and not url.fragment
assert (Path(url2pathname(url.path)) / "marker").read_text() == "local"
PY
CONFIGURE
chmod +x "$root/fixture/configure"
tar -cf "$root/source.tar" -C "$root" fixture
tar -czf "$root/keymap.tar.gz" -C "$root" fixture/version
bash "$script" configure "$root/stage" "$root/source.tar" "$root/keymap.tar.gz" "$root/patches" "$cache"
