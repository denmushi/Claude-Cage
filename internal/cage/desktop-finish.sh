#!/bin/bash
# Runs as the unit's user before systemd tears down the keyring and display.
set -eu
umask 077
runtime=$1
unit=$2
if [[ -d "$runtime" ]]; then
  touch "$runtime/stopping" 2>/dev/null || :
fi
pids=()
for marker in app-pid account-browser-pid; do
  if [[ -r "$runtime/$marker" ]]; then
    read -r app < "$runtime/$marker"
    if [[ $app =~ ^[1-9][0-9]*$ ]] && grep -Fqx "0::/system.slice/$unit" "/proc/$app/cgroup" 2>/dev/null; then
      if [[ " ${pids[*]-} " != *" $app "* ]]; then
        pids+=("$app")
        kill -TERM "$app" 2>/dev/null || :
      fi
    fi
  fi
done
# Bash 3.2 treats an empty array as unset under nounset.
[[ -n ${pids[0]-} ]] || exit 0
for _ in {1..160}; do
  alive=()
  for app in "${pids[@]}"; do
    if [[ -d /proc/$app ]]; then alive+=("$app"); fi
  done
  [[ -n ${alive[0]-} ]] || break
  pids=("${alive[@]}")
  sleep .05
done
