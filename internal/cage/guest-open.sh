#!/bin/sh
set -eu
login="${LOGIN_ID:-}"
route=""
account=""
while [ "$#" -ge 3 ]; do
  case "$1" in
    --login-id|--account-id|--route-id) ;;
    *) exit 2 ;;
  esac
  case "$2" in ''|*[!a-f0-9]*) exit 2 ;; esac
  [ "${#2}" = 24 ] || exit 2
  case "$1" in
    --login-id) login="$2";;
    --account-id) account="$2";;
    --route-id) route="$2";;
  esac
  shift 2
done
if [ "${1:-}" = --stdin ]; then set -- "$(cat)"; fi

# sudo records its arguments in the system journal. Send the URL on stdin.
browser_request() {
  # Chromium already runs as cage-browser, whose sudo rules intentionally do
  # not allow running arbitrary commands (even as itself).
  if [ "$(id -un)" = cage-browser ]; then
    /usr/bin/node "$@"
  else
    sudo -u cage-browser /usr/bin/node "$@"
  fi
}

send_browser_request() {
  printf '%s' "${2:-}" | browser_request --input-type=module -e '
import {readFileSync} from "node:fs";
const {token}=JSON.parse(readFileSync("/etc/workbench/browser-control.json","utf8"));
const response=await fetch("http://127.0.0.1:18500"+process.argv[1],{method:"POST",headers:{Authorization:"Bearer "+token,"Content-Type":"application/json"},body:JSON.stringify({url:readFileSync(0,"utf8"),login:process.argv[2],route:process.argv[3] || undefined,account:process.argv[4] || undefined})});
if(!response.ok){console.error(await response.text().catch(()=>""));process.exit(1);}
' "$1" "${3:-}" "${4:-}" "${5:-}"
}

is_claude_desktop_update_url() {
  case "${1:-}" in
    *[[:space:]]*) return 1 ;;
    https://code.claude.com/*#update|https://code.claude.com:443/*#update) ;;
    *) return 1 ;;
  esac
  [ "${1#*#}" = update ] || return 1
  rest=${1#https://}
  host=${rest%%/*}
  case "$host" in
    code.claude.com|code.claude.com:443) ;;
    *) return 1 ;;
  esac
  path=${rest#"$host"}
  path=${path%%#*}
  path=${path%%\?*}
  path=${path%/}
  case "$path" in
    /docs/desktop-linux) return 0 ;;
    /docs/*/desktop-linux)
      locale=${path#/docs/}
      locale=${locale%/desktop-linux}
      case "$locale" in
        ''|*/*|*[!A-Za-z0-9-]*) return 1 ;;
        *) return 0 ;;
      esac
      ;;
  esac
  return 1
}

# Absolute opener paths skip the independent Desktop's PATH. Use the same
# per-instance MIME handlers as its xdg-open, including for browser callbacks.
if [ -z "$route$account$login" ]; then
  case "${HOME:-}" in
    */.local/share/desktop-profiles/*/home)
      case "${1:-}" in
        http://*|https://*|claude://*)
          profile=${HOME%/home}
          [ "${XDG_RUNTIME_DIR:-}" -ef "/run/desktop-${profile##*/}" ] || exit 1
          exec /usr/bin/gio open "$1"
          ;;
      esac
      ;;
  esac
fi
case "${1:-}" in
  --account-browser)
    [ -n "$account" ] && [ -z "$login$route" ] && [ "$#" = 1 ] || exit 2
    send_browser_request /account-browser "" "" "" "$account"
    exit $?
    ;;
  --desktop-update)
    [ -z "$route$account$login" ] && [ "$#" = 1 ] || exit 2
    send_browser_request /desktop-update "" "" "" ""
    exit $?
    ;;
  --finish-login)
    [ -n "$login" ] || exit 2
    set -- /login-finish "" "$login"
    ;;
  tailscale:*)
    if [ "$(id -un)" = cage ]; then exec /usr/local/bin/tailnet --browser-return; fi
    exec sudo -n -H -u cage /usr/local/bin/tailnet --browser-return
    ;;
  claude://*)
    sudo -u cage /usr/local/libexec/claude-desktop-open "$1"
    # Publish focus only after the running application accepted the handoff.
    # The browser service never receives the login URL or its credentials.
    set -- /desktop-focus
    ;;
  http://*|https://*|about:blank)
    # Claude Desktop on Linux links its "Update available" button to the Linux
    # update docs. Route that click to Cage's in-app updater when connected,
    # and fall back to opening the documentation page if signaling fails.
    if [ -z "$route$account$login" ] && [ "${XDG_RUNTIME_DIR:-}" -ef /run/desktop-session ] && is_claude_desktop_update_url "$1"; then
      update_mode=shared
      if [ -s "$XDG_RUNTIME_DIR/account-scope" ]; then
        read -r _ update_mode _ < "$XDG_RUNTIME_DIR/account-scope" || :
      fi
      if [ "$update_mode" = node ] || [ "$update_mode" = dedicated ]; then
        if sudo -n nsenter --net=/proc/1/ns/net setpriv --reuid="$(id -u)" --regid="$(id -g)" --init-groups /usr/local/bin/xdg-open --desktop-update 2>/dev/null; then
          exit 0
        fi
      elif send_browser_request /desktop-update "" "" "" "" 2>/dev/null; then
        exit 0
      fi
    fi
    if [ -z "$route$account$login" ] && [ -s "${XDG_RUNTIME_DIR:-/nonexistent}/account-scope" ]; then
      read -r owner mode _ < "$XDG_RUNTIME_DIR/account-scope"
      case "$owner" in ''|*[!a-f0-9]*) exit 2 ;; esac
      [ "${#owner}" = 24 ] || exit 2
      account=$owner
      if [ "$mode" = node ]; then
        printf '%s' "$1" | "/usr/local/lib/account-routes/$owner/open" --account-id "$owner" --stdin
        exit $?
      fi
    fi
    if [ -n "$login" ]; then
      set -- /login-open "$1" "$login"
    else
      set -- /new "$1"
    fi
    ;;
  [a-z]*:*)
    # A plugin's desktop application takes the sign-in links of its schemes.
    # The link goes on stdin: sudo records its arguments in the journal.
    scheme=${1%%:*}
    case "$scheme" in
      *[!a-z0-9+.-]*) ;;
      *)
        if [ -r /usr/local/lib/desktop-apps/schemes ] && awk -v s="$scheme" '$1 == s {found = 1} END {exit !found}' /usr/local/lib/desktop-apps/schemes; then
          if [ "$(id -un)" = cage ]; then
            printf '%s' "$1" | /usr/local/bin/desktop-app-open --stdin
          else
            printf '%s' "$1" | sudo -n -H -u cage /usr/local/bin/desktop-app-open --stdin
          fi
          exit $?
        fi
        ;;
    esac
    exec /usr/local/libexec/desktop-files --open "$1"
    ;;
  *)
    # File operations belong to the desktop session, never the browser control
    # token. The host resolves them only within Cage project directories.
    exec /usr/local/libexec/desktop-files --open "${1:-}"
    ;;
esac
send_browser_request "$1" "${2:-}" "${3:-}" "$route" "$account"
