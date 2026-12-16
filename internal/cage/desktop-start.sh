# Shared by every desktop session (Claude Desktop, account Desktops and plugin
# desktop applications) and by the scripts that open them.
#
# Neither function sets a time limit of its own. The session waits for a
# window for as long as the application runs, and the opener waits for as
# long as the unit is starting or running; the unit's TimeoutStartSec is the
# limit on a start that has not become ready.

# desktop_start RUNTIME UNIT COMMAND...
# Runs COMMAND, which starts UNIT and returns once the unit is ready or has
# failed (systemctl start or systemd-run without --no-block). Hands this
# shell's standard input to the session's unlock channel in RUNTIME. Returns 0
# when the unit is ready, 2 when it ended before opening the channel and 1
# otherwise. The caller stops the unit when this does not return 0.
#
# A unit whose session bus announces readiness on its own (dbus-daemon does
# when the session leaves it NOTIFY_SOCKET) is ready before its channel opens;
# the channel is then awaited for as long as the unit runs.
desktop_start() {
  local runtime=$1 unit=$2 starting
  shift 2
  "$@" &
  starting=$!
  until [[ -p "$runtime/unlock" ]]; do
    if ! kill -0 "$starting" 2>/dev/null && ! systemctl is-active --quiet "$unit"; then
      return 2
    fi
    sleep .1
  done
  # The key comes only from standard input, never argv or disk. The child
  # shell opens the FIFO so the limit covers open as well as write.
  # shellcheck disable=SC2016
  timeout 10 sh -c 'cat >"$1/unlock"' sh "$runtime" || return 1
  wait "$starting" || return 1
}

# desktop_follow APP NOTIFY_SOCKET
# Called by a session once it has started the application APP, a child of the
# calling shell. Reports the unit ready when the application has opened a
# window and then ends the session with the application's result. A stop
# requested through desktop-finish.sh leaves a marker in XDG_RUNTIME_DIR and
# ends the session cleanly.
desktop_follow() {
  local app=$1 notify=$2 ready= status=0
  while kill -0 "$app" 2>/dev/null; do
    if xprop -root _NET_CLIENT_LIST 2>/dev/null | grep -q '0x[1-9a-f]'; then
      NOTIFY_SOCKET="$notify" systemd-notify --ready
      ready=1
      break
    fi
    sleep .1
  done
  wait "$app" || status=$?
  if [[ -f "$XDG_RUNTIME_DIR/stopping" ]]; then
    rm -f "$XDG_RUNTIME_DIR/stopping"
    exit 0
  fi
  # An application that ends before showing a window did not start, even
  # when it exits cleanly.
  if [[ -z $ready && $status -eq 0 ]]; then
    status=1
  fi
  exit "$status"
}
