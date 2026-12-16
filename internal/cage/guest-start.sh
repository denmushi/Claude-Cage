#!/usr/bin/env bash
set -euo pipefail
missing_tool() {
  echo "Missing $1; this environment may have been created from an older base." >&2
  case "$1" in
    chromium) echo 'Update the environment tools from Cage settings or run cage update-tools, then cage start.' >&2 ;;
  esac
  echo 'To rebuild from the base, run cage setup --preinstall=default, then cage start --reset (files and logins on its disk are lost).' >&2
  exit 1
}
if [[ ! -x /usr/bin/chromium ]]; then
  missing_tool chromium
fi
for app in Xtigervnc openbox; do
  command -v "$app" >/dev/null || missing_tool "$app"
done
# English text keeps its requested fonts. For missing Han glyphs, prefer the
# Simplified Chinese face of the installed Noto collection.
sudo tee /etc/fonts/conf.d/71-english-cjk-fallback.conf >/dev/null <<'FONTCONFIG'
<?xml version="1.0"?>
<!DOCTYPE fontconfig SYSTEM "urn:fontconfig:fonts.dtd">
<fontconfig>
  <match target="pattern">
    <test name="lang" qual="first" compare="contains"><string>en</string></test>
    <test name="family"><string>sans-serif</string></test>
    <edit name="family" mode="append_last" binding="weak"><string>Noto Sans CJK SC</string></edit>
  </match>
  <match target="pattern">
    <test name="lang" qual="first" compare="contains"><string>en</string></test>
    <test name="family"><string>serif</string></test>
    <edit name="family" mode="append_last" binding="weak"><string>Noto Serif CJK SC</string></edit>
  </match>
  <match target="pattern">
    <test name="lang" qual="first" compare="contains"><string>en</string></test>
    <test name="family"><string>monospace</string></test>
    <edit name="family" mode="append_last" binding="weak"><string>Noto Sans Mono CJK SC</string></edit>
  </match>
</fontconfig>
FONTCONFIG
mkdir -p "$HOME/.config/workbench"
chmod 700 "$HOME/.config/workbench"
if ! grep -qE '^password:[[:space:]]*[^[:space:]]+' "$HOME/.config/workbench/code-server.yaml" 2>/dev/null; then
  (umask 077; tmp=$(mktemp "$HOME/.config/workbench/.code-server.yaml.XXXXXX"); printf 'auth: password\npassword: %s\ncert: false\n' "$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')" > "$tmp"; sync "$tmp" 2>/dev/null || true; mv -f "$tmp" "$HOME/.config/workbench/code-server.yaml"; sync "$HOME/.config/workbench" 2>/dev/null || true)
fi
if [ ! -s "$HOME/.config/workbench/browser-password" ]; then
  (umask 077; tmp=$(mktemp "$HOME/.config/workbench/.browser-password.XXXXXX"); od -An -N4 -tx1 /dev/urandom | tr -d ' \n' > "$tmp"; sync "$tmp" 2>/dev/null || true; mv -f "$tmp" "$HOME/.config/workbench/browser-password"; sync "$HOME/.config/workbench" 2>/dev/null || true)
fi
sudo install -d -o cage-browser -g cage-browser -m 0700 /home/cage-browser/.vnc
cat "$HOME/.config/workbench/browser-password" | sudo -u cage-browser sh -c 'umask 077; tigervncpasswd -f > "$HOME/.vnc/passwd"'
sudo systemctl stop browser-session || true
# Existing images may predate the explicit locale dependency. The scoped
# maintenance channel can install it while business networking stays closed.
if ! dpkg-query -W -f='${Status}' chromium-l10n 2>/dev/null | grep -qx 'install ok installed'; then
  # APT can reuse an empty Packages file after an InRelease cache hit. Clear
  # empty package indexes under APT's lists lock so they are fetched again.
  cage_apt_get update
  cage_apt_get install -y --no-install-recommends --no-remove chromium-l10n
fi
# Publish per-VM control credentials for the browser process and SSH owner only.
sudo env CAGE_DISPLAY_SCALE="${CAGE_DISPLAY_SCALE:-2}" CAGE_WORKSPACE="$PWD" CAGE_USER_HOME="$HOME" python3 - <<'PYCONTROL'
import json, os, secrets, grp, tempfile
from pathlib import Path
def atomic_write(target, text, mode, gid=None):
    fd, name = tempfile.mkstemp(prefix='.' + target.name + '-', dir=target.parent)
    try:
        with os.fdopen(fd, 'w') as f:
            f.write(text)
            f.flush()
            os.fsync(f.fileno())
        os.chmod(name, mode)
        if gid is not None:
            os.chown(name, 0, gid)
        os.replace(name, target)
        # Flush the rename too, or a power loss can bring the old file back.
        directory = os.open(target.parent, os.O_RDONLY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    except Exception:
        try:
            os.unlink(name)
        except OSError:
            pass
        raise
p=Path('/etc/workbench/browser-control.json')
try:
    loaded = json.loads(p.read_text()) if p.exists() else {}
    d = loaded if isinstance(loaded, dict) else {}
except (OSError, ValueError):
    d = {}
if not isinstance(d.get('token'), str) or not d['token']:
    d['token'] = secrets.token_hex(32)
scale = 1.5 if os.environ['CAGE_DISPLAY_SCALE'] == '1.5' else 2
d['display_scale'] = scale
# With a settings manager each viewer chooses the density of its own screen.
d['dynamic_scale'] = os.path.exists('/usr/bin/xsettingsd')
scale_file = Path('/etc/workbench/display-scale')
atomic_write(scale_file, str(scale) + '\n', 0o644)
d['workspace']=os.environ['CAGE_WORKSPACE']
yaml=Path(os.environ['CAGE_USER_HOME']) / '.config/workbench/code-server.yaml'
d['editorPassword']=next(line.split(':',1)[1].strip() for line in yaml.read_text().splitlines() if line.startswith('password:'))
atomic_write(p, json.dumps(d), 0o640, grp.getgrnam('cage-browser').gr_gid)
atomic_write(p.with_name('desktop-downloads.json'), json.dumps({'workspace': d['workspace']}), 0o644)
PYCONTROL
sudo -u cage-browser env BROWSER_LANG="$BROWSER_LANG" GUEST_THEME="${GUEST_THEME:-}" python3 - <<'PYCODE'
import json, os
from pathlib import Path
p = Path.home() / "profile/Default/Preferences"
import tempfile
p.parent.mkdir(parents=True, exist_ok=True)
try:
    loaded = json.loads(p.read_text()) if p.exists() else {}
except (OSError, ValueError):
    loaded = None
d = loaded if isinstance(loaded, dict) else {}
if p.exists() and not isinstance(loaded, dict) and p.stat().st_size > 0:
    # Keep a damaged file beside the new one instead of losing its settings.
    import time
    backup = p.with_name("%s.corrupt-%s-%d" % (p.name, time.strftime("%Y%m%d%H%M%S"), os.getpid()))
    os.replace(p, backup)
if not isinstance(d.get("intl"), dict):
    d["intl"] = {}
# A stock Chromium lists the base language after a regional tag (en-US, en).
language = os.environ["BROWSER_LANG"]
languages = ",".join(dict.fromkeys([language, language.split("-")[0]]))
d["intl"]["accept_languages"] = languages
d["intl"]["selected_languages"] = languages
if not isinstance(d.get("translate"), dict):
    d["translate"] = {}
d["translate"]["enabled"] = False
d["credentials_enable_service"] = False
if not isinstance(d.get("profile"), dict):
    d["profile"] = {}
d["profile"]["password_manager_enabled"] = False
theme = os.environ.get("GUEST_THEME", "")
if theme in ("light", "dark"):
    if not isinstance(d.get("browser"), dict):
        d["browser"] = {}
    if not isinstance(d["browser"].get("theme"), dict):
        d["browser"]["theme"] = {}
    d["browser"]["theme"]["color_scheme2"] = 2 if theme == "dark" else 1
fd, name = tempfile.mkstemp(prefix=".Preferences-", dir=p.parent)
try:
    with os.fdopen(fd, "w") as f:
        f.write(json.dumps(d))
        f.flush()
        os.fsync(f.fileno())
    os.replace(name, p)
    directory = os.open(p.parent, os.O_RDONLY)
    try:
        os.fsync(directory)
    finally:
        os.close(directory)
except Exception:
    try:
        os.unlink(name)
    except OSError:
        pass
    raise
PYCODE
if [ "${GUEST_THEME:-}" = light ] || [ "${GUEST_THEME:-}" = dark ]; then
  # Appearance never decides whether the session starts.
  sudo -u cage-browser env GUEST_THEME="$GUEST_THEME" python3 - <<'PYTHEME' || echo 'theme: browser preference not updated' >&2
import json, os, tempfile
from pathlib import Path
p = Path("/home/cage-browser/theme.json")
theme = os.environ["GUEST_THEME"]
fd, name = tempfile.mkstemp(prefix=".theme-", dir=p.parent)
try:
    os.fchmod(fd, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8") as f:
        f.write(json.dumps({"variant": theme}))
        f.flush()
        os.fsync(f.fileno())
    os.replace(name, p)
except Exception:
    try:
        os.unlink(name)
    except OSError:
        pass
    raise
PYTHEME
fi
sudo systemctl reset-failed browser-display browser-window-manager browser-session browser-web-viewer 2>/dev/null || true
sudo systemctl reset-failed display-governor 2>/dev/null || true
# Seed only appearance settings for a new editor profile. Existing preferences stay intact.
python3 - <<'PYEDITOR'
import shutil
from pathlib import Path
p = Path.home() / '.local/share/code-server/User/settings.json'
if not p.exists():
    p.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile('/etc/workbench/editor-theme.json', p)
PYEDITOR
# Systemd owns the editor independently of the SSH session and restarts crashes.
(umask 077; tmp=$(mktemp "$HOME/.config/workbench/.editor-workspace.XXXXXX"); printf '%s' "$PWD" > "$tmp"; sync "$tmp" 2>/dev/null || true; mv -f "$tmp" "$HOME/.config/workbench/editor-workspace"; sync "$HOME/.config/workbench" 2>/dev/null || true)
if ! systemctl is-active --quiet code-editor.socket && systemctl is-active --quiet code-editor.service; then
  # Release an older editor's TCP port before systemd takes the listener.
  sudo systemctl stop code-editor.service
fi
if ! systemctl is-active --quiet code-editor.service; then
  sudo /usr/local/libexec/editor-migrate
fi
sudo systemctl reset-failed code-editor.socket code-editor-forward.service code-editor.service browser-web-viewer.socket 2>/dev/null || true
sudo systemctl start code-editor.socket browser-web-viewer.socket
# Restored editor tabs can request their original URL as soon as Chromium starts.
sudo systemctl restart browser-display browser-window-manager browser-session
if [ "${GUEST_THEME:-}" = light ] || [ "${GUEST_THEME:-}" = dark ]; then
  /usr/local/libexec/apply-theme "$GUEST_THEME" || echo 'theme: some preferences not updated' >&2
fi
sudo python3 /usr/local/lib/wait-services.py
printf 'Services ready. Timezone=%s Locale=%s Browser=%s\n' "$CAGE_TZ" "$CAGE_LOCALE" "$BROWSER_LANG"
