#!/bin/bash
# Runs as the workspace user. Starts or stops one plugin desktop application in
# a display of its own. The caller supplies a validated instance ID; what the
# instance runs comes only from the record its installation wrote as root.
set -euo pipefail
umask 077
id=$1
action=$2
[[ $id =~ ^[0-9a-f]{24}$ ]]
unit="desktop-$id"
runtime="/run/$unit"
record="/usr/local/lib/desktop-apps/$id/app.json"
base="$HOME/.local/share/desktop-apps/$id"
mkdir -p "$base"
exec 9>"$base/launch.lock"
flock -w 55 9
if [[ $action == stop ]]; then
  if systemctl is-active --quiet "$unit.service"; then
    # A failed stop is fine only when the unit is no longer active (set -e
    # ignores a status inverted with `!`).
    sudo systemctl stop "$unit.service" 2>/dev/null || if systemctl is-active --quiet "$unit.service"; then echo 'Could not stop the application.' >&2; exit 1; fi
  fi
  exit 0
fi
[[ $action == start ]] || exit 2
if systemctl is-active --quiet "$unit.service"; then exit 0; fi
test -s "$record" || { echo '应用尚未安装' >&2; exit 1; }
# The record is root's. A program outside the installed release, or one that
# is missing, stops here instead of running something else.
python3 -I - "$record" <<'CHECK'
import json, os, sys
record = json.load(open(sys.argv[1]))
program = record["command"][0]
if not (os.path.isabs(program) and (program.startswith("/usr/") or program.startswith("/opt/")) and "/../" not in program):
    sys.exit("应用记录无效")
if not os.access(program, os.X_OK):
    sys.exit("应用程序缺失，请修复安装")
CHECK
sudo systemctl reset-failed "$unit.service" 2>/dev/null || :
program=$(mktemp "$base/session.XXXXXX")
trap 'rm -f -- "$program"' EXIT
cat >"$program" <<'SESSION'
set -euo pipefail
umask 077
base=$1
record=$2
export XDG_RUNTIME_DIR="$RUNTIME_DIRECTORY"
unset RUNTIME_DIRECTORY INVOCATION_ID JOURNAL_STREAM SYSTEMD_EXEC_PID MANAGERPID
rm -f "$XDG_RUNTIME_DIR/stopping"
app=
# shellcheck disable=SC2329
on_term() {
  if [[ -n "$app" ]]; then
    kill -TERM "$app" 2>/dev/null || :
  fi
  if [[ -f "$XDG_RUNTIME_DIR/stopping" ]]; then
    rm -f "$XDG_RUNTIME_DIR/stopping"
    exit 0
  fi
  trap - TERM
  kill -TERM "$$"
}
trap on_term TERM
export PATH=/usr/local/bin:/usr/bin:/bin XDG_CURRENT_DESKTOP=Openbox
mapfile -d '' -t command < <(python3 -I -c 'import json,sys
for value in json.load(open(sys.argv[1]))["command"]: sys.stdout.write(value + "\0")' "$record")
mapfile -t schemes < <(python3 -I -c 'import json,sys
print("\n".join(json.load(open(sys.argv[1])).get("schemes", [])))' "$record")
# Web addresses go to the browser and the application's own sign-in links
# back to the application. Local files and folders go to this session's file
# broker, which resolves them only within shared project folders.
mkdir -p "$XDG_RUNTIME_DIR/bin"
{
  printf '#!/bin/sh\ncase "${1:-}" in\n  http://*|https://*|about:blank) exec /usr/local/bin/xdg-open "$1" ;;\n'
  for scheme in "${schemes[@]}"; do
    [[ $scheme =~ ^[a-z][a-z0-9+.-]*$ ]] || continue
    printf '  %s:*) exec %q "$1" ;;\n' "$scheme" "${command[0]}"
  done
  printf '  *) exec /usr/local/libexec/desktop-files --open "${1:-}" ;;\nesac\n'
} > "$XDG_RUNTIME_DIR/bin/xdg-open"
chmod 0700 "$XDG_RUNTIME_DIR/bin/xdg-open"
export PATH="$XDG_RUNTIME_DIR/bin:$PATH" BROWSER="$XDG_RUNTIME_DIR/bin/xdg-open"
export XAUTHORITY="$XDG_RUNTIME_DIR/Xauthority"
touch "$XAUTHORITY"
cookie=$(mcookie)
xauth -f "$XAUTHORITY" add :0 . "$cookie"
od -An -N4 -tx1 /dev/urandom | tr -d ' \n' > "$XDG_RUNTIME_DIR/password"
tigervncpasswd -f < "$XDG_RUNTIME_DIR/password" > "$XDG_RUNTIME_DIR/vnc-password"
# The viewer sets the density of the screen showing it through the settings
# manager; until then the configured one applies. Record both for the viewer.
display_scale=2
if [[ -r /etc/workbench/display-scale && $(< /etc/workbench/display-scale) == 1.5 ]]; then
  display_scale=1.5
fi
printf '%s\n' "$display_scale" > "$XDG_RUNTIME_DIR/display-scale"
printf '%s\n' "$display_scale" > "$XDG_RUNTIME_DIR/base-display-scale"
dpi=$(awk -v scale="$display_scale" 'BEGIN {printf "%.0f", scale * 96 * 1024}')
# Start with the logical size an earlier version had at 96 DPI.
geometry=$(awk -v scale="$display_scale" 'BEGIN {printf "%dx%d", 1280 * scale, 800 * scale}')
# -displayfd picks a free X display under concurrent launches.
Xtigervnc -displayfd 3 3>"$XDG_RUNTIME_DIR/display" -geometry "$geometry" -depth 24 -rfbport -1 -rfbunixpath "$XDG_RUNTIME_DIR/vnc.sock" -rfbunixmode 0600 -auth "$XAUTHORITY" -nolisten tcp -SecurityTypes VncAuth -PasswordFile "$XDG_RUNTIME_DIR/vnc-password" &
for _ in {1..100}; do test -s "$XDG_RUNTIME_DIR/display" && break; sleep .05; done
export DISPLAY=":$(cat "$XDG_RUNTIME_DIR/display")"
xauth -f "$XAUTHORITY" add "$DISPLAY" . "$cookie"
dbus-update-activation-environment DISPLAY XAUTHORITY HOME XDG_RUNTIME_DIR TZ LANG LC_ALL
# Sign-in links that come back from the browser start a second process in
# this session, which hands them to the open window.
printf '%s' "$DBUS_SESSION_BUS_ADDRESS" > "$XDG_RUNTIME_DIR/bus-address"
cat > "$XDG_RUNTIME_DIR/windows.xml" <<'XML'
<openbox_config xmlns="http://openbox.org/3.4/rc"><desktops><number>1</number></desktops><applications><application type="normal"><decor>no</decor><maximized>yes</maximized></application></applications></openbox_config>
XML
openbox --config-file "$XDG_RUNTIME_DIR/windows.xml" >/dev/null 2>&1 &
# Some desktop apps (for example Electron onboarding windows) call setBounds
# right after mapping, which unmaximizes them in Openbox and exposes the black
# X11 root window around the edges. Keep top-level normal windows maximized
# without touching dialogs, transient popups or fullscreen windows.
python3 -I - <<'PYMAX' >/dev/null 2>&1 &
from Xlib import X, display, protocol

conn = display.Display()
root = conn.screen().root
a_clients = conn.intern_atom('_NET_CLIENT_LIST')
a_state = conn.intern_atom('_NET_WM_STATE')
a_max_h = conn.intern_atom('_NET_WM_STATE_MAXIMIZED_HORZ')
a_max_v = conn.intern_atom('_NET_WM_STATE_MAXIMIZED_VERT')
a_full = conn.intern_atom('_NET_WM_STATE_FULLSCREEN')
a_hidden = conn.intern_atom('_NET_WM_STATE_HIDDEN')
a_type = conn.intern_atom('_NET_WM_WINDOW_TYPE')
a_normal = conn.intern_atom('_NET_WM_WINDOW_TYPE_NORMAL')
a_transient = conn.intern_atom('WM_TRANSIENT_FOR')

root.change_attributes(event_mask=X.PropertyChangeMask)
watched = set()
attempts = {}

def ensure(wid):
    if attempts.get(wid, 0) >= 8:
        return
    try:
        win = conn.create_resource_object('window', wid)
        if win.get_full_property(a_transient, X.AnyPropertyType):
            return
        wtype = win.get_full_property(a_type, X.AnyPropertyType)
        if wtype and wtype.value and a_normal not in wtype.value:
            return
        if wid not in watched:
            win.change_attributes(event_mask=X.PropertyChangeMask | X.StructureNotifyMask)
            watched.add(wid)
        st = win.get_full_property(a_state, X.AnyPropertyType)
        vals = set(st.value) if st and st.value else set()
        if a_full in vals or a_hidden in vals or (a_max_h in vals and a_max_v in vals):
            return
        attempts[wid] = attempts.get(wid, 0) + 1
        ev = protocol.event.ClientMessage(
            window=win,
            client_type=a_state,
            data=(32, [1, a_max_h, a_max_v, 2, 0]),
        )
        root.send_event(ev, event_mask=X.SubstructureRedirectMask | X.SubstructureNotifyMask)
        conn.flush()
    except Exception:
        pass

def sync_clients():
    prop = root.get_full_property(a_clients, X.AnyPropertyType)
    wids = list(prop.value) if prop and prop.value else []
    for wid in wids:
        ensure(wid)
    stale = watched - set(wids)
    watched.difference_update(stale)
    for wid in stale:
        attempts.pop(wid, None)

sync_clients()
while True:
    ev = conn.next_event()
    if ev.type == X.PropertyNotify:
        if ev.window == root and ev.atom == a_clients:
            sync_clients()
        elif ev.atom == a_state and ev.window.id in watched:
            ensure(ev.window.id)
    elif ev.type == X.ConfigureNotify and ev.window.id in watched:
        ensure(ev.window.id)
    elif ev.type == X.DestroyNotify:
        watched.discard(ev.window.id)
        attempts.pop(ev.window.id, None)
PYMAX
# Pace this instance's display independently of the other Desktop sessions.
if [ -x /usr/local/libexec/display-governor ]; then
  /usr/local/libexec/display-governor &
fi
# Settings that stay as they are when the density changes. Electron draws its
# own GTK controls; Openbox decorations alone do not hide them.
printf 'Gtk/DecorationLayout ":"\n' > "$XDG_RUNTIME_DIR/xsettings.fixed"
if [ "$display_scale" = 1.5 ]; then
  printf 'Gtk/EnableAnimations 0\n' >> "$XDG_RUNTIME_DIR/xsettings.fixed"
fi
guest_theme=
if [ -r "$HOME/.config/workbench/theme-variant" ]; then
  read -r guest_theme < "$HOME/.config/workbench/theme-variant" || true
  if [ "$guest_theme" = dark ]; then
    printf 'Net/ThemeName "Adwaita-dark"\nGtk/ApplicationPreferDarkTheme 1\n' >> "$XDG_RUNTIME_DIR/xsettings.fixed"
  elif [ "$guest_theme" = light ]; then
    printf 'Net/ThemeName "Adwaita"\nGtk/ApplicationPreferDarkTheme 0\n' >> "$XDG_RUNTIME_DIR/xsettings.fixed"
  fi
fi
if [ -n "$guest_theme" ]; then
  if [ -x /usr/local/libexec/apply-theme ]; then
    /usr/local/libexec/apply-theme "$guest_theme" >/dev/null 2>&1 || true
  fi
  if command -v gsettings >/dev/null 2>&1; then
    if [ "$guest_theme" = dark ]; then
      gsettings set org.gnome.desktop.interface color-scheme prefer-dark 2>/dev/null || true
      gsettings set org.gnome.desktop.interface gtk-theme Adwaita-dark 2>/dev/null || true
    elif [ "$guest_theme" = light ]; then
      gsettings set org.gnome.desktop.interface color-scheme prefer-light 2>/dev/null || true
      gsettings set org.gnome.desktop.interface gtk-theme Adwaita 2>/dev/null || true
    fi
  fi
fi
{ printf 'Xft/DPI %s\nGdk/WindowScalingFactor 1\nGdk/UnscaledDPI %s\nXft/Antialias 1\nXft/Hinting 1\nXft/HintStyle "hintslight"\nXft/RGBA "none"\n' "$dpi" "$dpi"; cat "$XDG_RUNTIME_DIR/xsettings.fixed"; } > "$XDG_RUNTIME_DIR/xsettings.conf"
xsettingsd --config="$XDG_RUNTIME_DIR/xsettings.conf" &
printf '%s\n' "$!" > "$XDG_RUNTIME_DIR/xsettings.pid"
python3 -I - <<'PYSETTINGS'
from Xlib import display
import time
d = display.Display()
selection = d.intern_atom('_XSETTINGS_S0')
for _ in range(60):
    if d.get_selection_owner(selection):
        break
    time.sleep(.05)
else:
    raise SystemExit('Display settings unavailable')
d.close()
PYSETTINGS
# The application keeps its sign-in in a keyring of its own, so it never
# shares a keyring file with another running session in the same home.
mkdir -p "$base/keyring"
mkfifo "$XDG_RUNTIME_DIR/unlock"
XDG_DATA_HOME="$base/keyring" gnome-keyring-daemon --unlock --components=secrets < "$XDG_RUNTIME_DIR/unlock" >/dev/null
rm "$XDG_RUNTIME_DIR/unlock"
for _ in {1..60}; do
  gdbus call --session --dest org.freedesktop.secrets --object-path /org/freedesktop/secrets/aliases/default --method org.freedesktop.DBus.Properties.Get org.freedesktop.Secret.Collection Locked 2>/dev/null | grep -q false && break
  sleep .1
done
gdbus call --session --dest org.freedesktop.secrets --object-path /org/freedesktop/secrets/aliases/default --method org.freedesktop.DBus.Properties.Get org.freedesktop.Secret.Collection Locked | grep -q false
touch "$XDG_RUNTIME_DIR/keyring-ready"
if [[ -x /usr/local/libexec/desktop-files ]]; then
  /usr/local/libexec/desktop-files &
  files_pid=$!
  for _ in {1..100}; do
    kill -0 "$files_pid"
    if [[ -S "$XDG_RUNTIME_DIR/files.sock" ]]; then break; fi
    sleep .1
  done
  test -S "$XDG_RUNTIME_DIR/files.sock"
  export GTK_USE_PORTAL=1
fi
notify=$NOTIFY_SOCKET
unset NOTIFY_SOCKET
cd "$HOME"
# The input method keeps its sockets under a home of the instance's own; the
# application itself runs in the user's home with the user's projects.
input_session=()
if [[ -x /usr/local/libexec/input-session ]]; then
  mkdir -p "$base/input"
  input_session=(/usr/bin/env HOME="$base/input" /usr/local/libexec/input-session /usr/bin/env HOME="$HOME")
fi
# The neutral launcher keeps the application's own state out of the
# environment it passes on and renames the audio and input socket paths.
client_runtime=()
if [[ -r /usr/local/bin/client_runtime.py ]]; then client_runtime=(/usr/bin/python3 -I /usr/local/bin/client_runtime.py); fi
${input_session[@]+"${input_session[@]}"} ${client_runtime[@]+"${client_runtime[@]}"} "${command[@]}" >/dev/null 2>&1 &
app=$!
printf '%s\n' "$app" > "$XDG_RUNTIME_DIR/app-pid"
. /usr/local/lib/desktop-start.sh
desktop_follow "$app" "$notify"
SESSION
user=$(id -un)
ok=
trap 'if [[ -z "$ok" ]]; then sudo systemctl stop "$unit.service" >/dev/null 2>&1 || :; fi; rm -f -- "$program"' EXIT
# No limit of its own: waits while the unit starts or runs (see desktop_start
# in /usr/local/lib/desktop-start.sh).
. /usr/local/lib/desktop-start.sh
desktop_start "$runtime" "$unit.service" sudo systemd-run --quiet --collect --unit="$unit" --service-type=notify \
  --property="User=$user" --property="RuntimeDirectory=$unit" --property=RuntimeDirectoryMode=0700 \
  --property=NotifyAccess=all --property=TimeoutStartSec=60 --property=TimeoutStopSec=8 \
  --property="ExecStop=/bin/bash /usr/local/lib/desktop-finish.sh $runtime $unit.service" \
  --property=KillMode=control-group --property=EnvironmentFile=-/etc/workbench/environment \
  /usr/bin/dbus-run-session -- /bin/bash "$program" "$base" "$record"
ok=1
