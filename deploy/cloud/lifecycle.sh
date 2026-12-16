# Invoked over a host-key verified SSH connection. Stdout is protocol data.
set -eu
umask 077
action=$1
exe=$2
# 自动部署留空时沿用原有的受管配置路径。
config=${3:-"$HOME/.claude-cage/config.json"}
export CLAUDE_CAGE_CONFIG="$config"
profile=$(dirname -- "$config")
root="$profile/cloud-host"
key=$(printf %s "$config" | sha256sum | cut -c1-16)
unit=cage-cloud-$key
engine=$unit-engine
units="${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user"
owned() { [[ -f "$root/owner" && $(cat "$root/owner") == "$config" ]]; }
exists() { [[ -e "$1" || -L "$1" ]]; }
installed() { owned && [[ -e "$root/ready" ]]; }
manual() {
  if [[ "$exe" != cage ]]; then [[ -x "$exe" ]] && printf '%s' "$exe"
  elif command -v cage >/dev/null; then command -v cage
  elif [[ -x "$HOME/.local/lib/cage/cage" ]]; then printf '%s' "$HOME/.local/lib/cage/cage"
  else return 1
  fi
}
# 镜像构建与工作环境在用户管理器下设置 CPU、内存和进程上限，需要
# user@UID.service 委派 cpu、memory、pids。读不到 ControlGroup 或控制器
# 文件时无法判定，放行并由后续步骤报告。CGROUP_FS_ROOT 仅供测试改读别处。
delegated() {
  local group controllers controller
  group=$(systemctl --user show -p ControlGroup --value 2>/dev/null) || return 0
  [[ "$group" == /* ]] || return 0
  controllers=$(cat -- "${CGROUP_FS_ROOT:-/sys/fs/cgroup}$group/cgroup.controllers" 2>/dev/null) || return 0
  for controller in cpu memory pids; do
    [[ " $controllers " == *" $controller "* ]] || return 1
  done
}
preflight() {
  # Non-interactive SSH sessions may omit the system tool directories
  # included in the private engine's PATH. Keep the change local to the probe.
  local PATH="$PATH:/usr/sbin:/sbin"
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) host_arch=amd64; docker_arch=x86_64; elf_machine=3e00 ;;
    Linux/aarch64) host_arch=arm64; docker_arch=aarch64; elf_machine=b700 ;;
    *) exit 61 ;;
  esac
  [[ $(id -u) != 0 ]] || exit 61
  [[ -c /dev/fuse && -c /dev/net/tun && -f /sys/fs/cgroup/cgroup.controllers ]] || exit 62
  for tool in iptables ip; do command -v "$tool" >/dev/null || exit 81; done
  for tool in newuidmap newgidmap tar sha256sum systemctl flock od; do command -v "$tool" >/dev/null || exit 62; done
  systemctl --user show-environment >/dev/null || exit 63
  # systemctl can contact the user manager on its private socket even
  # without the session bus used by the engine's systemd cgroup driver.
  [[ -S "/run/user/$(id -u)/bus" ]] || exit 80
  delegated || exit 77
  for map in /etc/subuid /etc/subgid; do
    awk -F: -v user="$(id -un)" -v uid="$(id -u)" '($1==user || $1==uid) && $3>=65536 {ok=1} END {exit !ok}' "$map" || exit 62
  done
  # Unit templates and JSON below deliberately accept portable absolute paths.
  [[ "$config" =~ ^/[a-zA-Z0-9._/-]+$ && "$config" != *'/../'* && "$profile" != / ]] || exit 64
}
vacant() {
  if exists "$root"; then owned || exit 65
  elif exists "$profile" && [[ -n $(ls -A -- "$profile") ]]; then exit 65
  fi
}
missing() {
  preflight; vacant
  if [[ "$host_arch" == amd64 ]]; then printf missing
  else printf 'missing:%s' "$host_arch"; fi
}
check_elf_arch() {
  local header
  [[ -f "$1" && ! -L "$1" ]] || return 1
  header=$(od -An -tx1 -N 20 "$1" | tr -d ' \n\r\t')
  [[ ${#header} -eq 40 && "${header:0:12}" == 7f454c460201 && "${header:36:4}" == "$elf_machine" ]]
}
extract_engine() {
  local tgz
  mkdir -p "$stage/engine-tools"
  for tgz in "$stage"/docker-*.tgz; do
    tar -xzf "$tgz" --strip-components=1 -C "$stage/engine-tools" || exit 69
  done
  for binary in docker dockerd rootlesskit; do
    check_elf_arch "$stage/engine-tools/$binary" || exit 78
  done
}
case "$action" in
probe)
  if [[ "$exe" == cage ]] && owned; then
    # Resume our incomplete installation even if another cage is on PATH.
    if [[ -e "$root/ready" ]]; then printf managed; else missing; fi
  elif binary=$(manual); then
    # Match the service's exact profile before starting a manual installation.
    if [[ " $(systemctl --user show cage-server.service -p Environment --value) " == *" CLAUDE_CAGE_CONFIG=$config "* ]] &&
       [[ "$(systemctl --user show cage-server.service -p ExecStart --value)" == *"path=$binary ;"* ]]; then printf manual
    # 控制服务可在同目录的配置文件名变动后继续运行。空目录则不要
    # 执行已有程序，未就绪的 server-entry 可能写诊断日志。
    elif [[ "$exe" != cage ]] || exists "$config" || exists "$profile/control.json"; then
      exec "$binary" server-entry --json
    else missing; fi
  elif [[ "$exe" != cage ]]; then exit 66
  else missing
  fi ;;
entry)
  if [[ "$exe" == cage ]] && installed; then binary="$root/bin/cage"; else binary=$(manual); fi
  exec "$binary" server-entry --json ;;
start)
  if [[ "$exe" == cage ]] && installed; then systemctl --user start "$unit.service"
  else systemctl --user start cage-server.service; fi ;;
install)
  preflight; vacant
  [[ "$exe" == cage ]] || exit 66
  digest=$4
  [[ "$digest" =~ ^[0-9a-f]{64}$ ]]
  mkdir -p -- "$profile"
  if mkdir -- "$root" 2>/dev/null; then printf '%s' "$config" > "$root/owner"; fi
  owned || exit 65
  exec 9>"$root/install.lock"
  flock -n 9 || exit 67
  installed && { cat >/dev/null; exit 0; }
  [[ $(df -Pk "$root" | awk 'END {print $4}') -gt 7340032 ]] || exit 68
  previous=
  if exists "$root/kit-id"; then
    [[ -f "$root/kit-id" && ! -L "$root/kit-id" ]] || exit 65
    previous=$(cat "$root/kit-id")
    [[ "$previous" =~ ^[0-9a-f]{64}$ ]] || exit 65
    if [[ "$previous" != "$digest" ]]; then
      # Only an unfinished image build can switch kits. Keep a committed
      # image and any configured instance paired with their original kit.
      for marker in "$root/image-id" "$root/image-id.new" "$config" "$profile/control.json"; do
        if exists "$marker"; then exit 79; fi
      done
    fi
  fi
  stage=$(mktemp -d "$root/upload.XXXXXX")
  trap 'rm -rf -- "$stage"' EXIT
  cat > "$stage/payload.tar"
  (cd "$stage"; printf '%s  payload.tar\n' "$digest" | sha256sum -c --status -) || exit 69
  tar -xf "$stage/payload.tar" -C "$stage"
  rm "$stage/payload.tar"
  for name in cage mihomo; do
    if [[ -f "$stage/engine-downloads" ]]; then
      gzip -dc "$stage/$name.gz" > "$stage/$name" || exit 69
    fi
    check_elf_arch "$stage/$name" || exit 78
  done
  if [[ ! -f "$stage/engine-downloads" ]]; then extract_engine; fi
  if [[ -f "$stage/engine-downloads" ]]; then
    mkdir -p "$root/downloads"
    while read -r checksum name url; do
      # 两个架构的 Docker 存档同名。按摘要区分缓存及部分下载，避免跨架构续传。
      cached="$root/downloads/$checksum-$name"
      if ! printf '%s  %s\n' "$checksum" "$cached" | sha256sum -c --status - 2>/dev/null; then
        # Fixed-size ranges also work through mirrors which truncate a large response.
        if [[ -f "$cached.part" ]] && printf '%s  %s\n' "$checksum" "$cached.part" | sha256sum -c --status -; then
          mv "$cached.part" "$cached"
          ln "$cached" "$stage/$name"
          continue
        fi
        length=0
        while [[ $length -eq 0 || $offset -lt $length ]]; do
          offset=$(stat -c %s "$cached.part" 2>/dev/null || echo 0)
          end=$((offset + 4194303))
          ok=false
          for source in "$url" "https://mirrors.ustc.edu.cn/docker-ce/linux/static/stable/$docker_arch/$name" "https://mirrors.tuna.tsinghua.edu.cn/docker-ce/linux/static/stable/$docker_arch/$name"; do
            if curl -fsSL --connect-timeout 8 --max-time 90 --range "$offset-$end" -D "$stage/headers" -o "$stage/chunk" "$source"; then
              range=$(tr -d '\r' < "$stage/headers" | awk 'tolower($1)=="content-range:" {print $3}' | tail -1)
              if [[ "$range" =~ ^([0-9]+)-([0-9]+)/([0-9]+)$ ]]; then
                first=${BASH_REMATCH[1]} last=${BASH_REMATCH[2]} total=${BASH_REMATCH[3]}
                if (( first == offset && last <= end && last < total && total < 268435456 && last-first+1 == $(stat -c %s "$stage/chunk") )); then
                  cat "$stage/chunk" >> "$cached.part"; length=$total; offset=$((last+1)); ok=true; break
                fi
              elif printf '%s  %s\n' "$checksum" "$stage/chunk" | sha256sum -c --status -; then
                mv "$stage/chunk" "$cached.part"; length=1; offset=1; ok=true; break
              fi
            fi
          done
          [[ "$ok" == true ]] || exit 74
        done
        printf '%s  %s\n' "$checksum" "$cached.part" | sha256sum -c --status - || { rm -f "$cached.part"; exit 69; }
        mv "$cached.part" "$cached"
      fi
      ln "$cached" "$stage/$name"
    done < "$stage/engine-downloads"
  fi
  eng="$root/engine"
  if [[ ! -f "$eng/tools/.complete" && ! -d "$stage/engine-tools" ]]; then extract_engine; fi
  # Check both units before changing the previous kit or binaries.
  check_unit() {
    local name=$1 src=$2
    sed -e "s|%h/.claude-cage/container-engine|$eng|g" \
        -e "s|%h/.claude-cage/config.json|$config|g" -e "s|%h/.local/lib/cage|$root/bin|g" \
        -e "s|cage-container-engine|$engine|g" "$src" > "$stage/$name"
    if ! exists "$units/$name"; then return 0; fi
    [[ -f "$units/$name" && ! -L "$units/$name" ]] || exit 65
    if cmp -s "$stage/$name" "$units/$name"; then return 0; fi
    # v0.2.2 used the same private engine without this optional environment
    # setting. Keep its unit intact only if the entire old template matches.
    [[ -n "$previous" && "$name" == "$engine.service" ]] || exit 65
    sed '/^#/d; /^Environment=DOCKER_IGNORE_BR_NETFILTER_ERROR=1$/d' "$stage/$name" | cmp -s - "$units/$name" || exit 65
  }
  check_unit "$engine.service" "$stage/cage-container-engine.service"
  check_unit "$unit.service" "$stage/cage-server.service"
  # 二进制架构确认后再固定部署包；错包可用正确包直接重试。
  printf '%s' "$digest" > "$root/kit-id"
  mkdir -p "$root/bin" "$eng/tools" "$eng/client" "$units"
  for name in cage mihomo; do
    if ! cmp -s "$stage/$name" "$root/bin/$name"; then
      install -m 700 "$stage/$name" "$root/bin/$name.new"
      mv "$root/bin/$name.new" "$root/bin/$name"
    fi
  done
  if [[ ! -f "$eng/tools/.complete" ]]; then
    cp -a "$stage/engine-tools/." "$eng/tools/"
    touch "$eng/tools/.complete"
  fi
  [[ -f "$eng/daemon.json" ]] || printf '{}\n' > "$eng/daemon.json"
  for name in "$engine.service" "$unit.service"; do
    if ! exists "$units/$name"; then
      ln "$stage/$name" "$units/$name" 2>/dev/null || ( set -C; cat "$stage/$name" > "$units/$name" )
    fi
  done
  systemctl --user daemon-reload
  systemctl --user start "$engine.service" || exit 70
  export DOCKER_HOST="unix:///run/user/$(id -u)/$engine/docker.sock" DOCKER_CONFIG="$eng/client"
  unset DOCKER_CONTEXT
  docker="$eng/tools/docker"
  for i in {1..120}; do "$docker" info >/dev/null 2>&1 && break; sleep 1; done
  [[ $("$docker" info --format '{{json .SecurityOptions}} {{.CgroupDriver}} {{.CgroupVersion}}') == *'name=rootless'*' systemd 2' ]] || exit 70
  image_file="$root/image-id"
  if [[ -f "$stage/engine-downloads" ]]; then
    if [[ ! -f "$image_file" ]]; then
      base=$(sed -n 's/^ARG BASE_IMAGE=//p' "$stage/deploy/cloud/Dockerfile.guest")
      ref=${base#*@}
      [[ "$ref" =~ ^sha256:[0-9a-f]{64}$ ]]
      for repo in docker.io/library/debian docker.m.daocloud.io/library/debian docker.1ms.run/library/debian public.ecr.aws/docker/library/debian; do
        if timeout 120 "$docker" pull "$repo@$ref" >> "$root/build.log" 2>&1; then
          base_id=$("$docker" image inspect --format '{{.Id}}' "$repo@$ref")
          break
        fi
      done
      [[ -n "${base_id:-}" ]] || exit 75
      mirror=http://deb.debian.org
      best=0
      for site in http://deb.debian.org http://mirrors.ustc.edu.cn http://mirrors.nju.edu.cn; do
        rate=$(curl -fsSL --range 0-131071 --max-time 4 -o /dev/null -w '%{speed_download}' "$site/debian/dists/trixie/main/binary-$host_arch/Packages.xz") || continue
        rate=${rate%%.*}
        if [[ "$rate" =~ ^[0-9]+$ ]] && ((rate > best)); then mirror=$site; best=$rate; fi
      done
      CAGE_DEBIAN_MIRROR="$mirror" CAGE_CONTAINER_ENGINE="$docker" CAGE_SERVER_BINARY="$root/bin/cage" CAGE_GUEST_BASE_IMAGE="$base_id" \
        CAGE_IMAGE_BUILD_DIR="$root/build" CAGE_IMAGE_ID_OUTPUT="$root/image-id.new" \
        bash "$stage/deploy/cloud/build-guest.sh" >> "$root/build.log" 2>&1 || exit 76
      image_file="$root/image-id.new"
    fi
    image=$(cat "$image_file")
  else
    image=$(cat "$stage/image-id")
    "$docker" image inspect "$image" >/dev/null 2>&1 || "$docker" load -i "$stage/guest.tar.zst" >/dev/null || exit 71
  fi
  [[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]]
  image_platform=$("$docker" image inspect --format '{{.Os}}/{{.Architecture}}' "$image") || exit 71
  if [[ "$image_platform" != "linux/$host_arch" ]]; then
    # 仅释放未完成部署的包和镜像标记，保留控制服务和已有数据。
    rm -f -- "$root/kit-id" "$root/image-id" "$root/image-id.new"
    exit 78
  fi
  if [[ "$image_file" == "$root/image-id.new" ]]; then mv "$image_file" "$root/image-id"; fi
  cage="$root/bin/cage"
  [[ -e "$config" ]] || "$cage" init >/dev/null
  printf '{"engine":"docker","executable":"%s","socket":"%s","image":"%s","cpus":2,"memory_bytes":4294967296}\n' "$docker" "$DOCKER_HOST" "$image" | "$cage" container-configure --json >/dev/null
  "$cage" setup >"$root/setup.log" 2>&1 || exit 72
  systemctl --user enable --now "$unit.service" || exit 73
  touch "$root/ready" ;;
*) exit 2 ;;
esac
