# shellcheck shell=bash
# One lock deadline per provisioning script, including optional packages.
# APT waits for dpkg itself, but update takes a separate, non-waiting lists
# lock. Retry only an actual holder, never a permission or download failure.
cage_apt_get() {
  local status errors remaining archives='' options
  : "${cage_apt_deadline:=$((SECONDS + cage_apt_lock_wait))}"
  while :; do
    remaining=$((cage_apt_deadline - SECONDS))
    if (( remaining < 0 )); then remaining=0; fi
    options=(-o DPkg::Lock::Timeout="$remaining")
    if [[ $1 == update ]]; then
      # Run under the lists lock. Leave lock files and nonempty indexes alone.
      options+=(-o 'APT::Update::Pre-Invoke::=find /var/lib/apt/lists -maxdepth 1 -type f -name "*_Packages*" -empty -delete'
                -o APT::Update::Error-Mode=any)
    fi
    if errors=$(sudo env LC_ALL=C DEBIAN_FRONTEND=noninteractive APT_CONFIG="${CAGE_APT_CONFIG:-/dev/null}" \
        apt-get "${options[@]}" "$@" </dev/null 2>&1 >&3); then
      status=0
    else
      status=$?
    fi
    if [[ $1 == update && $status == 100 && $SECONDS -lt $cage_apt_deadline &&
          ( $errors == *"E: Could not get lock /var/lib/apt/lists/lock. It is held by process "* ||
            $errors == *"E: Could not get lock /var/lib/apt/lists/lock - open (11: Resource temporarily unavailable)"* ) ]]; then
      printf 'Waiting for another package manager to release the APT lists lock...\n'
      sleep 1
      continue
    fi
    if [[ -n $errors ]]; then printf '%s\n' "$errors" >&2; fi
    if (( status == 0 )); then return 0; fi
    break
  done
  if [[ $1 == install ]]; then
    eval "$(APT_CONFIG="${CAGE_APT_CONFIG:-/dev/null}" apt-config shell archives Dir::Cache::archives/d 2>/dev/null || :)"
    if [[ -n $archives ]]; then
      sudo find "${archives%/}/partial" -maxdepth 1 -type f -name '*.deb' -exec wc -c {} \; 2>/dev/null |
        awk '{ total += $1 } END { if (total > 0) printf "APT_PARTIAL bytes=%.0f\n", total }' >&2 || :
    fi
  fi
  printf 'APT_FAILED exit=%s command=apt-get %s\n' "$status" "$*" >&2
  return "$status"
} 3>&1
