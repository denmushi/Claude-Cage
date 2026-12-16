#!/usr/bin/env bash
set -euo pipefail
if systemctl is-active --quiet desktop-session.service; then
  test -f /run/desktop-session/keyring-ready || { echo '请先保存并关闭现有 Claude Desktop，再使用 Cage 账户重新打开。' >&2; exit 1; }
  exit 0
fi
if systemctl is-failed --quiet desktop-session.service; then
  sudo systemctl reset-failed desktop-session.service
fi
# Only this script delivers the key. If it ends before the app is running,
# stop the start it requested so no session is left waiting for a key; the
# next open then begins from a clean unit. A killed script is covered by the
# unit's own TimeoutStartSec.
started=
trap 'if [ -z "$started" ]; then sudo systemctl stop desktop-session.service >/dev/null 2>&1 || :; fi' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
# The unit's TimeoutStartSec is the only limit on this start; see desktop_start.
. /usr/local/lib/desktop-start.sh
status=0
desktop_start /run/desktop-session desktop-session.service sudo systemctl start desktop-session.service || status=$?
case $status in
  0) started=1 ;;
  2) echo '图形会话未能启动。' >&2; exit 1 ;;
  *) echo 'Claude Desktop 未能启动或密钥环未能解锁；已有登录数据保持不变。' >&2; exit 1 ;;
esac
