# Linux 安装、使用与验收

Cage 的 Linux 桌面版面向 Debian 12、Ubuntu 22.04/24.04 的 x86_64 电脑，也支持在 Ubuntu 24.04 ARM64 上从源码构建，使用 GTK 3 与 WebKitGTK 显示工作台。项目、终端、浏览器、编辑器和内置代理沿用其他平台的操作方式。选择本机时，Cage 创建一台持久的 Debian 13 虚拟机，所有本机项目共用这个环境与其中的 Linux 工具链；主机发行版不需要与它相同。见[Debian 环境](guide/guest-systems.md)。

同一个桌面应用也可以从侧栏 SSH 连接已部署 Cage 的服务器。使用远程工作台只需本机图形依赖，本机模式另需 KVM 和虚拟机工具。云服务器的无 KVM 容器部署见[云端使用指南](guide/cloud.md)和[部署说明](../deploy/cloud/README.md)。

Ubuntu 22.04 的桌面包采用兼容该系统的构建基线，已在隔离容器验证真实窗口、浏览器启动、重装与卸载数据保留。完整 KVM 环境安装、物理桌面输入法和 Claude 登录尚未实测，不能把容器验证视为这些操作通过。

## 支持范围

官方发布的 Linux 桌面包只有 x86_64 的 `.deb`，面向 Debian 12、Ubuntu 22.04 和 Ubuntu 24.04；升级与卸载由 `apt`/`dpkg` 管理。Ubuntu 24.04 ARM64 用户可以在本机生成桌面包。Arch、Fedora 等非 Debian 发行版目前没有官方安装包。社区维护的转换包（例如 AUR 中由 `.deb` 解包的包）不由本项目发布，依赖、升级与卸载以其维护者说明为准。

源码构建需要 GTK 3、json-glib、WebKitGTK 4.1（2.40 或更新）的开发文件，以及 Go、Node.js 和 uv。运行 `bash scripts/package-linux.sh` 会编译本机架构的桌面程序和后端，打包相同架构的 Mihomo，并生成 `_output/releases/<版本>/linux/Cage-<版本>-linux-<架构>.deb`。其中架构为 `amd64` 或 `arm64`。安装自行构建的包时，把下方安装命令中的文件名换为实际路径。

Linux ARM64 服务器可以按[部署说明](../deploy/cloud/README.md)原生构建云端工作镜像，也可以用随附 ARM64 部署包的桌面客户端进行首次部署。默认桌面构建随附的云端部署包仍为 amd64。

## 安装前准备

Ubuntu 22.04 需要启用 `universe`、`jammy-updates` 与 `jammy-security`，并安装更新后的 WebKitGTK 4.1（至少 2.40）。系统初始镜像中的旧 WebKit 无法运行当前工作台。

电脑需要图形桌面、可用的 KVM 硬件虚拟化、足够的磁盘空间和自己的代理节点。默认虚拟磁盘上限为 24 GiB。云主机需要服务商开放嵌套虚拟化；没有 `/dev/kvm` 的服务器不能按普通桌面流程启动 Cage 环境。

检查当前用户可读写 `/dev/kvm`：

```sh
test -r /dev/kvm && test -w /dev/kvm
```

设备不存在时，检查 BIOS/UEFI 虚拟化和内核 KVM 模块。设备存在但权限不足时，可由管理员将用户加入 `kvm` 组，再退出桌面并重新登录：

```sh
sudo usermod -aG kvm "$USER"
```

本机 Debian 13 环境以 UEFI 启动。按主机架构选择 QEMU 和固件包：

| 主机 | Debian / Ubuntu 依赖 | UEFI 固件目录 |
| --- | --- | --- |
| x86_64 | `qemu-system-x86 qemu-utils ovmf` | `/usr/share/OVMF/` |
| ARM64 | `qemu-system-arm qemu-utils qemu-efi-aarch64 ipxe-qemu` | `/usr/share/AAVMF/` |

`cage agent host.inspect` 与启动时随附的 Lima 按同一顺序查找固件。使用自定义 QEMU 时，设置 `QEMU_SYSTEM_X86_64` 或 `QEMU_SYSTEM_AARCH64`。Cage 也会在该程序的安装前缀下查找对应的固件。固件缺失或不可读时，`hostCheckPassed` 为 `false`，`detail` 给出安装方法。

Cage 日常以普通用户运行。不要用 `sudo cage-desktop` 启动工作台。

## 安装并开始工作

在[项目主页](https://claude-cage.com/#download)点击“下载应用”并选择 Linux。从对应 Release 下载 `Cage-<版本>-linux-amd64.deb` 与 `SHA256SUMS`，核对该文件的 SHA-256 后安装。只有对应 Release 提供安装包时，才执行下面的安装命令：

```sh
sudo apt install ./Cage-<版本>-linux-amd64.deb
```

安装器随附 Cage 后台、工作台和 Mihomo 代理核心。APT 安装 WebKitGTK 等图形依赖。只连接 SSH 主机时可直接打开应用。要使用本机环境，请用 APT 安装上表中对应架构的虚拟机依赖及 `openssh-client iproute2 git`，并确认 KVM 可用。首次启动本机环境时会下载 Debian 镜像与环境工具。

安装和启动 Cage 不要求启用主机 Git 裸仓库保护，也不因这项设置要求升级 Git。Cage 不修改主机的全局 Git 配置。

作为手机远程主机时，Cage 通过系统的 `systemd-inhibit` 和 logind 申请保持系统运行，屏幕仍可熄灭。完整安装包依赖 systemd；服务或用户权限不满足时，“设置 → 远程连接”会显示防休眠失败原因，不会自动改动系统电源策略。

从应用菜单打开 **Cage**，也可运行 `cage-desktop`。系统包名和后台命令为 `claude-cage`，避免与发行版自带的同名 Wayland 程序冲突。导入自己的代理、选择节点，再按[开始使用](getting-started.md#2-导入并选择代理)打开项目。项目路径例如 `/home/alice/Projects/demo`，项目共享只限明确选择的目录，下载使用独立的暂存目录；项目中的修改和删除会同步到主机。已授权项目中的 Git 元数据可读写，环境内的提交直接更新主机仓库；共享范围仍限于授权目录。

Linux 使用 Ctrl 快捷键：`Ctrl+O` 打开项目，`Ctrl+T` 新建网页，`Ctrl+L` 定位地址栏，`Ctrl+W` 关闭标签，`Ctrl+Shift+Enter` 新建终端。终端用 `Ctrl+Shift+C/V` 复制粘贴，`Ctrl+C` 中断命令。

使用 v0.2.2 完整版时，从主机终端运行 `claude-cage login`，在 Cage 浏览器中登录 Claude 账号。然后进入项目目录运行 `claude-cage claude`，即可共享该目录并用默认账号启动 Claude Code。输入 `claude-cage sarah` 可为这一次调用指定已命名的账号 `sarah`。若系统中 `cage` 这个命令名空闲，可用 `claude-cage install-cli` 安装短名。[本机终端命令与示例](guide/workbench.md#在本机终端使用-claude-code)

关闭窗口保留后台环境与任务。用 `claude-cage up` 可唤回桌面工作台，用 `claude-cage start` 可提前启动本机虚拟机。完成工作后，`claude-cage stop` 会结束本机环境里的任务，并停止虚拟机、代理和后台控制服务。Linux 本地账户使用密码解锁，设备快速解锁暂不提供。

浏览器上传使用本机文件选择窗口，下载可通过 GTK“另存为”选择保存位置。侧栏“下载”提供打开文件、打开所在文件夹和再次另存为；文件按当前桌面关联的应用打开。操作与限制见[浏览器上传与下载](getting-started.md#浏览器上传与下载)。

## 更新与卸载

ARM64 自建包通过重新构建并用 APT 安装来升级。官方 x86_64 桌面包从 v0.2.2 起支持在终端运行 `claude-cage update --check` 检查版本，或用 `claude-cage update` 下载并校验官方 `.deb`。确认后由 APT 安装，使用普通账号时按系统提示授权。若安装器提示 Cage 仍在运行，请先保存工作，用 `claude-cage stop` 停止环境，退出工作台，再重试。也可手动安装新版 `.deb`。

更新和卸载保留 `~/.claude-cage` 中的配置、代理与虚拟磁盘，下载暂存、原 `~/.claude-cage-workspace` 及自行打开的项目目录也保留。卸载命令为：

```sh
sudo apt remove claude-cage
```

需要删除用户数据时应先自行备份。只保存在虚拟磁盘中的文件和登录状态会随虚拟磁盘删除而丢失。

## 常见问题

- 工作台无法显示：确认在普通用户的图形桌面会话中启动，且系统 WebKitGTK 安装完整。不要关闭 WebKit 沙箱来绕过桌面配置问题。若主机安装了 NVIDIA GStreamer 插件（`libgstnvcodec.so`）或 gst-libav（`libgstlibav.so`，会导致 WebKit 渲染进程反复崩溃），Cage 会自动为内置 WebKit 建立私有插件目录与注册表缓存并排除这些插件，内置 WebKit 因此不使用 NVIDIA 与 FFmpeg 解码，工作台不受影响；检测到 NVIDIA 专有驱动（`/proc/driver/nvidia/version` 或 `/sys/module/nvidia`）时还会关闭 WebKit DMA-BUF 渲染，其他显卡保持 WebKit 默认；也可自行设置 `WEBKIT_DISABLE_DMABUF_RENDERER=1`（关闭）或 `=0`（保持开启），显式设置始终优先，并在启动阶段渲染进程崩溃时自动回退到软件渲染重试一次。若仍失败，请查看 `~/.claude-cage/logs/events.jsonl` 中的 WebKit 退出诊断记录。
- Ubuntu 24.04 上窗口出现前报 `bwrap: setting up uid map: Permission denied` 或 `Failed to fully launch dbus-proxy`：系统默认限制非特权用户命名空间，WebKitGTK 的 bubblewrap 沙箱因此无法启动。保留沙箱，为 Cage 桌面程序添加应用专属的 AppArmor 配置，例如以管理员身份创建 `/etc/apparmor.d/claude-cage`：

  ```text
  abi <abi/4.0>,
  include <tunables/global>
  profile claude-cage /usr/lib/claude-cage/cage-desktop flags=(unconfined) {
    userns,
    include if exists <local/claude-cage>
  }
  ```

  然后运行 `sudo apparmor_parser -r /etc/apparmor.d/claude-cage`，再从应用菜单打开 Cage。如果此前从终端启动成功、从菜单却闪退，请以菜单启动结果复测：不同启动入口可能继承不同的 AppArmor 配置。可用 `journalctl --user -b` 查看上述报错。不建议用 `kernel.apparmor_restrict_unprivileged_userns=0` 放开整台机器的限制。背景见 [Ubuntu 24.04 发行说明](https://documentation.ubuntu.com/release-notes/24.04/)。
- 提示 KVM 不可用：按安装前准备检查设备和权限。普通阿里云实例未必提供嵌套虚拟化。
- 提示 `could not find readable firmware`：按上表安装本机架构对应的 UEFI 固件，并确认固件文件非空且当前用户可读。
- ARM64 虚拟机启动时报 `failed to find romfile "efi-virtio.rom"`：用 `sudo apt install ipxe-qemu` 补齐虚拟网卡启动 ROM，再启动原环境。
- 提示找不到物理网卡：内置代理需要可识别的主机网络接口。Docker 容器的 veth、VPN 隧道和桥接接口不作为物理出口；桌面主机与容器测试的网络条件不同。
- 能打开工作台但无法联网：在 Cage 内确认已选择代理节点并查看网络检查。主机浏览器能联网不能证明 Cage 代理已可用。
- Claude Desktop 画面或字体发糊：先在“设置 → 通用”确认已关闭“优先流畅”，并确认环境工具已更新（需包含 `xsettingsd`）。在 X11 下通过 `Xft.dpi` 调整的 125% / 150% 缩放会自动同步到客机并保持 1:1 像素渲染；若使用 **Wayland 分数缩放（125% / 150% / 175%）**，由于当前 Linux 客户端基于 GTK 3 与 WebKit2GTK 4.1，不支持 `wp_fractional_scale_v1`，窗口会经合成器二次缩放而整体偏软——可暂时改用整数缩放（100% / 200%）或通过支持 Wayland 分数缩放的本机浏览器访问工作台。

反馈时提供发行版、CPU 架构、Cage 版本、桌面环境以及失败步骤和错误原文。避免附带代理密码、订阅链接、账户文件和带会话信息的地址。
