# Windows 安装、更新与发布

Cage 的 Windows 版本面向 Windows 10 22H2（内部版本 19045）和 Windows 11 的 x64 电脑，家庭版同样可用。安装后从开始菜单打开 Cage，导入自己的代理，再进入工作台。环境是一台 Debian 13 虚拟机，见[Debian 环境](guide/guest-systems.md)。

## 安装前准备

| 项目 | 要求 |
|---|---|
| 系统 | x64 Windows 10 22H2 或 Windows 11；不包含 Windows ARM64 与 32 位系统 |
| 虚拟化 | BIOS/UEFI 已启用处理器虚拟化，Windows 已启用“Windows 虚拟机监控程序平台” |
| 存储 | 使用本地磁盘，保留安装包、Linux 镜像、虚拟磁盘和更新备份所需空间；初始虚拟磁盘上限为 24 GiB |
| 代理 | 自己的 Clash/Mihomo YAML 来源或 HTTP/SOCKS5 节点；Cage 不提供代理服务 |

在“启用或关闭 Windows 功能”中启用“Windows 虚拟机监控程序平台”，按系统要求重启。也可在管理员终端执行：

```powershell
DISM /Online /Enable-Feature /FeatureName:HypervisorPlatform /All
```

这个系统功能需要一次管理员授权；Cage 日常运行和应用安装使用普通用户权限。企业电脑若禁止虚拟化，应由设备管理员启用。环境使用独立的 QEMU 虚拟机，不依赖 Hyper-V 管理工具、WSL 或 Docker。

## 安装并开始工作

1. 在[项目主页](https://claude-cage.com/#download)点击“下载应用”并选择 Windows，核对对应发行条目的 `SHA256SUMS`。签名安装包名为 `Cage-<版本>-windows-amd64-setup.exe`；单独标明未签名的开发预览包名为 `Cage-<版本>-windows-amd64-setup-unsigned.exe`。未签名包可能触发未知发布者提示，需手动安装和更新。
2. 运行安装程序，选择安装位置。首次安装时，如果本地固定 D 盘根目录可创建暂存目录，默认选择 `D:\Cage`；否则使用当前用户的 `%LOCALAPPDATA%\Programs\Cage`。已有安装沿用原目录，也可以手动选择其他位置。安装器随附 .NET 桌面运行组件、WebView2 安装程序、QEMU、OpenSSH 客户端、代理核心，以及给 Windows 10 全屏终端转发滚轮的 OpenConsole ConPTY（`resources/runtime/conpty`）。无需另装 Go、Node.js 或 Clash。Windows 11 仍使用系统控制台主机。
3. 在“快捷方式”页选择“添加桌面快捷方式”和“添加到开始菜单”。首次安装默认勾选两项，覆盖安装沿用上次选择，旧安装按已有快捷方式恢复选择。卸载会清理 Cage 创建的快捷方式。
4. 从选中的快捷方式启动 Cage。如果 C 盘空间有限，在初始化界面的“存储目录”中选择其他磁盘的专用空文件夹，再导入代理并启动环境；已有环境也可以从设置迁移。见[选盘与迁移步骤](getting-started.md#选择环境存储位置)。

v0.2.2 完整版安装成功后会将终端命令所在的 `resources` 目录加入当前用户的 PATH。在新开的 PowerShell 或命令提示符中运行 `cage --help` 核对命令，`cage login` 登录 Claude 账号，进入项目文件夹后输入 `cage claude` 用默认账号开始工作。卸载时只清理安装器添加的 PATH 项。[终端命令与项目共享](guide/workbench.md#在本机终端使用-claude-code)

安装器不设置系统代理，不安装 SSH 服务，也不修改系统级 PATH。WebView2 是 Microsoft 提供的系统浏览器运行时，其安装与维护由 Microsoft 安装程序负责。

安装器逐文件解压到安装位置所在磁盘的暂存目录，成功后替换应用，避免在系统临时目录生成整包解压副本。Windows 临时目录仍可能保存少量安装器辅助文件；缺少 WebView2 时，Microsoft 安装程序会管理其共享运行组件的位置。

“打开项目”接受 Windows 文件夹，例如 `C:\Users\姓名\Projects\demo` 在环境内对应 `/c/Users/姓名/Projects/demo`。项目文件仍保存在原来的主机文件夹中，编辑和删除直接影响原文件；项目内的 `.git` 可读写，可在 Cage 中暂存、提交和切换分支。项目共享只限明确打开的目录，下载使用独立的暂存目录。

Windows 快捷键以 `Ctrl` 为主：`Ctrl+O` 打开项目、`Ctrl+T` 新建网页、`Ctrl+L` 定位地址栏、`Ctrl+W` 关闭标签，`Ctrl+Shift+Enter` 新建终端。终端使用 `Ctrl+Shift+C/V` 复制粘贴，`Ctrl+C` 中断命令。

网页输入框短暂失焦时，工作台会尝试恢复同一标签和窗格的键盘输入。恢复期间的点击、按键、切换标签、打开设置或切换窗口会取消这次自动恢复，保留用户选择的焦点。如果网页仍不接收按键，可重新点击输入框；尚未确认的输入法组合文字会在失焦时取消。用 Alt+Tab 等方式切到其他窗口再回到 Cage 时，Cage 浏览器等远程画面里的输入框继续接收键盘和输入法输入，无需重新点击；切走前仍按住的按键（如 Alt）会在客机中松开。

窗口仅保留系统标题栏，工作台直接占据下方区域。文件、项目和设置操作使用工作台入口与快捷键；检查应用更新和版本信息可从托盘图标的右键菜单打开。窗口首次打开时按当前屏幕的可用区域居中，并适配 Windows 显示缩放。手动调整后的窗口尺寸和最大化状态会保存；换屏或降低分辨率时，窗口保持在当前屏幕内。后台启动与版本检测不显示命令行窗口。

从开始菜单打开 Cage 时，完整版和轻量客户端的后台服务都会静默启动。关闭工作台窗口会保留环境与后台任务，可从托盘图标重新打开。使用完整版时，也可在终端输入 `cage up` 来唤回窗口，或用 `cage start` 提前启动本机虚拟机。要结束本机环境里的任务并停止虚拟机、代理和后台控制服务，运行 `cage stop`。要退出桌面程序，在托盘菜单选择“退出 Cage”，本机环境仍在运行时可以选择保留任务或停止环境。

浏览器上传通过本机文件选择窗口选取文件；下载完成可用 Windows“另存为”选择位置。侧栏“下载”提供打开文件、在资源管理器中显示与再次另存为，取消保存窗口时保留默认 Downloads 中的文件。操作与限制见[浏览器上传与下载](getting-started.md#浏览器上传与下载)。

## 更新与卸载

v0.2.2 完整版可在 PowerShell 运行 `cage update --check` 检查新版，或运行 `cage update` 下载、校验并确认安装。已打开工作台时使用同一窗口的更新程序。遇到本机环境正在使用的提示，先保存任务并运行 `cage stop`，再重试。待新版工作台就绪，可用 `cage version` 核对。[命令行升级](guide/maintenance.md#从终端升级-cage)

应用内更新从固定的公开 GitHub Releases 来源选择 Windows x64 安装器，并沿用预发行与正式版通道规则。检查与下载优先使用主机网络，遵循系统代理与主机代理环境变量；连接失败或等待响应超时后尝试 Cage 所选代理。下载安装器后校验 SHA-256、版本、产品名称和 Windows 信任的 Authenticode 签名。新安装器与当前应用的发布者公钥相同，或证书主体的国家与组织均相同，才允许自动安装；后一个条件允许发布者续期证书时更换密钥。通过 Cage 安装程序安装的未签名源码构建（安装目录包含官方 `Cage.install-id`）也会按内置的官方发布者身份校验官方签名安装包，并在用户确认后原地切换为官方签名发行版（设置 `CAGE_DISABLE_OFFICIAL_UPGRADE=1` 可禁用）；直接从开发构建目录运行的未签名程序保持手动更新。

工作台发现新版后会显示更新按钮。点击即可下载，期间可继续使用 Cage。安装包校验通过后，先保存文件，再在工作台确认“保存并停止环境后安装”。更新器会备份应用，并核对本机环境已停止。旧程序退出后才开始替换文件。新版工作台启动并确认就绪后，更新才算完成。安装或启动失败时会尝试恢复旧程序，并保留失败原因和必要备份。磁盘空间不足或文件被其他软件占用时，按错误信息处理。

手动更新前也应保存文件、停止环境并退出 Cage，再运行新版安装器。旧后台仍运行时安装器会拒绝覆盖。环境工具在“设置 → 环境与恢复”中单独更新，替换应用会保留原环境与数据。

卸载前停止环境并退出，在 Windows“设置 → 应用”中卸载 Cage。卸载保留用户数据：默认配置、代理和环境数据根目录为 `%USERPROFILE%\.claude-cage`，另选的环境存储位置继续保留；下载暂存通常位于 `%USERPROFILE%\.claude-cage-downloads\Downloads`，原 `%USERPROFILE%\.claude-cage-workspace` 中的文件也保留，自行打开的项目仍在原目录。WebView2 可能由其他程序共用，不随 Cage 自动卸载。需要另行删除数据时先备份，删除虚拟磁盘会丢失只保存在环境中的文件与登录状态。

## 常见启动问题

Windows Hypervisor Platform 已启用时，QEMU 仍可能因嵌套虚拟化初始化失败而退出，错误码为 `80370302`。当前开发构建在 Windows x64 的默认 WHPX 参数中使用 `kernel-irqchip=off`，由 QEMU 实现中断控制器，保留 WHPX 的 CPU 加速。正常桌面入口直接使用该参数，无需外部 PowerShell 兼容脚本；显式设置的 QEMU machine 参数仍优先。此设置改变中断控制器实现，具体性能取决于硬件及虚拟化能力。启动失败时，“操作详情”显示经过脱敏的 QEMU stderr 摘要，完整脱敏诊断包可从设置导出。

当前开发构建在升级或强制结束后会自动检查旧连接记录及控制锁。旧锁空闲时修复其所有者和私有权限，再由新后台重建连接记录；真实后台持有的锁继续阻止接管。权限无法迁移时显示具体原因。请保留个人配置目录，不要通过删除账户或虚拟磁盘解决连接问题。点右上角 × 隐藏窗口并保留托盘，结束应用请使用“退出 Cage”；运行中的环境可选择保留运行或停止后退出。

Cage 支持含中文的安装目录。启动时优先读取随附 QEMU 的 UEFI 固件，无需在用户目录另存副本。在默认虚拟 CPU 配置下，Cage 会向 Windows 虚拟机监控程序平台查询可用指令；Claude Code 需要虚拟 CPU 提供 SSE4.2。自行指定了虚拟 CPU 型号的环境仍沿用该设置。

- 提示虚拟化不可用：检查 BIOS/UEFI 的虚拟化开关及 Windows 虚拟机监控程序平台，重启后再试。远程或嵌套虚拟机还需要外层宿主允许嵌套虚拟化。
- 功能已启用但提示虚拟机监控程序没有运行：Cage 会读取 Windows 为本次启动记录的 `hypervisorlaunchtype`。显示为 Off 时，启动项禁止了虚拟机监控程序，启用 Windows 功能不会改变这一设置；显示“未能检查”时，可在管理员终端运行只读命令 `bcdedit /enum`，查看当前启动项中的 `hypervisorlaunchtype`。值为 Off 时由管理员运行 `bcdedit /set hypervisorlaunchtype auto`，重启电脑后再在 Cage 中重新检测；修改只在下次启动后生效，重启前检测结果不会变化。Cage 不会修改启动设置。
- 安装、更新或卸载提示 PowerShell 受限语言模式（ConstrainedLanguage）：WDAC 或 AppLocker 策略限制了 Windows PowerShell，安装器所需的脚本无法运行，与文件夹权限无关。可在 PowerShell 运行 `$ExecutionContext.SessionState.LanguageMode` 核对，请由设备管理员调整策略后重试。
- 提示缺少 WebView2：重新运行完整安装程序。不要从第三方站点下载同名 DLL。
- 提示 Windows 应用程序控制或签名校验阻止了 QEMU：检查 Windows 安全中心和 CodeIntegrity/Operational 事件。使用带可信签名的完整发布包，保留原来的环境存储位置和虚拟磁盘。
- 工作台能打开，环境不能联网：检查 Cage 内是否已选择节点及网络检查结果。Windows 浏览器能联网不表示 Cage 节点已配置。
- 提示权限或路径不可用：使用当前用户有权限访问的本地目录，不把 Cage 安装目录、私有配置或磁盘根目录作为共享项目。更新器拒绝含符号链接或目录联接的安装路径。
- Go 或运行时进程无报错挂起且 CPU 为 0%：检查本机是否安装了企业/高校同步盘客户端（如基于 AnyShare 的同步盘）或其他向新建进程注入监控 DLL 的软件；可在 PowerShell 中用 `(Get-Process cage).Modules`（构建期查看 `compile`）确认是否被注入非系统 DLL，并将 `cage.exe`、`Cage.exe`、`mihomo.exe`、`qemu-system-x86_64.exe`、`qemu-img.exe`、`ssh.exe` 加入其排除列表或暂停相关监控服务后重试。

Windows 同时安装了原生 Claude Desktop（MSIX）或 CLI 时，先确认连接来自哪个进程，可在任务管理器中核对程序路径和启动项。Cage 的联网状态只描述 Cage 环境。若 Windows 防火墙已设为默认阻止出站，仍需查看当前网络配置文件下按程序路径或应用包匹配的有效规则：显式允许规则可放行匹配的连接，匹配的显式阻止规则优先。[Windows 防火墙规则优先级](https://learn.microsoft.com/en-us/windows/security/operating-system-security/network-security/windows-firewall/rules) · [程序和应用包规则筛选](https://learn.microsoft.com/en-us/powershell/module/netsecurity/get-netfirewallapplicationfilter)

反馈问题时提供 Cage 版本、Windows 版本与内部版本号、CPU 架构、失败步骤和错误原文。不要附带代理密码、订阅链接、会话地址或未脱敏的配置文件。

## Windows 源码构建

在 Windows x64 上安装以下工具。构建脚本需要 PowerShell 7，可用 `pwsh` 打开终端。安装命令行工具后重新打开终端，或在当前会话中更新 `PATH`。

| 工具 | 版本与用途 |
| --- | --- |
| [PowerShell 7](https://learn.microsoft.com/powershell/scripting/install/install-powershell-on-windows) | 用 `pwsh --version` 检查。系统自带的 `powershell.exe` 是 5.1。 |
| [Git](https://git-scm.com/install/windows)、[Node.js](https://nodejs.org/en/download) | Git 用于获取源码，CI 使用 Node.js 24 和随附的 npm 构建工作台。建议使用 24.x 的最新补丁版。若旧版 Node 以 `0xC0000409` 退出，可切换到较新的 Node 24。Node 24.22.1 已在相同的 Windows 检出目录通过复验。[#301](https://github.com/Lee-xeo/Claude-Cage/issues/301) `build-windows.ps1` 在构建 QEMU 之前，会用 PATH 上的 Node 在本次构建目录中执行收集许可证时的 `fs.cpSync` 复制；若该 Node 在此路径下崩溃（例如中文路径下的 Node 24.14.0，而 24.23.0 正常），构建会立即停止并给出版本与处理方法。[#1525](https://github.com/Lee-xeo/Claude-Cage/issues/1525) |
| [Go](https://go.dev/dl/) | 核对根目录 [go.mod](../go.mod) 和 [tools/tailnet/go.mod](../tools/tailnet/go.mod)。当前最低版本分别为 1.26.10 和 1.27.3。安装 Go 1.27.3 可同时满足两者。使用 `GOTOOLCHAIN=auto` 时可联网下载所需工具链。 |
| [.NET SDK](https://dotnet.microsoft.com/download/dotnet/10.0) | 在仓库根目录运行 `dotnet --version`，应输出 [global.json](../global.json) 锁定的 10.0.404。构建还会核对 [dependencies.json](../packaging/windows/dependencies.json) 中的 .NET 运行时 10.0.15。 |
| [uv](https://docs.astral.sh/uv/getting-started/installation/)、[7-Zip](https://www.7-zip.org/) | 工作台构建需要 `uv` 运行 noVNC 补丁脚本。Windows 构建需要完整的 7-Zip（`7z` 或 `7zz`）解包依赖，其中须包含 PE/NSIS 格式支持；构建开始时会用 `7z i` 检查，精简版即使同名也会被拒绝。可用 `uv --version` 和 `Get-Command 7z, 7zz -ErrorAction SilentlyContinue` 检查。 |
| [WebView2 Evergreen 运行时](https://developer.microsoft.com/microsoft-edge/webview2/) | 本机需安装此运行时，构建完成后会启动工作台进行自检。 |
| [MSYS2](https://www.msys2.org/)、NSIS | MSYS2 的 UCRT64 环境用于编译 QEMU。生成安装包还需要 NSIS。 |

先在可写的本地 NTFS 目录中打开 PowerShell，用 Git 获取源码。仓库中的 Lima 配置和模板包含相对符号链接。请确认当前用户有创建符号链接的权限，例如已启用 Windows 开发者模式。[Git for Windows 符号链接说明](https://gitforwindows.org/symbolic-links.html)

```powershell
git clone -c core.symlinks=true https://github.com/Lee-xeo/Claude-Cage.git
Set-Location Claude-Cage
Get-Content .\third_party\lima\pkg\cidata\cloud-config.yaml -TotalCount 1
```

最后一条命令应输出 `#cloud-config`。若输出 `cidata.TEMPLATE.d/user-data`，说明 Git 将链接检出为只含目标路径的文本文件。用 Windows 自带的 `tar.exe` 解压 GitHub 的 **Code → Download ZIP** 也可能因无法创建链接而报错，即使其他文件已解压，源码仍不完整。遇到这两种情况时，确认链接权限后，在新的目录按上述命令重新克隆。

把 MSYS2 安装到简短、只含 ASCII 且无空格的本地路径，例如 `C:\msys64`。打开 **MSYS2 UCRT64**，运行 `pacman -Syu` 更新。若更新时终端关闭，重新打开 UCRT64 再运行一次。

更新或安装依赖时，若 `pacman` 反复报告 `SSL routines::unexpected eof while reading`，说明 TLS 连接提前中断。使用 TUN 或代理时也可能遇到这种情况，仅凭这条报错无法判断原因。若默认镜像 `mirror.msys2.org` 持续出现这类错误、HTTP 503 或超时，可按以下步骤切换镜像。

1. 备份 `/etc/pacman.d/mirrorlist.msys` 和 `/etc/pacman.d/mirrorlist.mingw`。前者用于 MSYS，后者供 UCRT64 等 MinGW 仓库共用。
2. 分别将可用镜像站（如 USTC 或 TUNA）对应的 HTTPS `Server` 行移到列表首位。列表中没有该站点时，按镜像站的 MSYS2 使用说明添加相应条目。保留各自原有的路径和变量，包括 `mirrorlist.mingw` 中的 `$repo`。保持 TLS 证书和软件包签名校验开启。
3. 在 UCRT64 里重新运行 `pacman -Syu`，更新成功后再执行下方的依赖安装命令。如果仍然失败，检查代理到镜像站的连接。需要恢复时用备份还原两份列表。

若 `pacman` 长时间没有进度，日志反复出现 `gpg: waiting for lock` 或 `starting migration from earlier GnuPG versions`，可能是 gpg-agent 无法建立本机套接字（目前见于部分 Windows 11 预览版本）。结束 MSYS2 中残留的 `gpg`、`gpg-agent`、`dirmngr` 和 `pacman` 进程，删除 `/etc/pacman.d/gnupg/` 下的 `.#lk*`、`*.lock` 和 `S.gpg-agent*` 后重试；仍然卡住时先排查 Windows 更新或安全软件对 AF_UNIX 套接字的影响，不建议关闭软件包签名校验。

较早的 MSYS2 安装包（含官方 base 包）早于 `gcc-libs` 拆分为 `libgcc` 与 `cc-libs`，`pacman -Syu` 可能提示 `mingw-w64-ucrt-x86_64-libgcc` 与 `mingw-w64-ucrt-x86_64-gcc-libs` 冲突后失败，随后安装依赖时报无法满足 `mingw-w64-ucrt-x86_64-cc-libs`。下面的命令会跳过依赖检查并允许降级，仅适用于刚解压的独立构建环境。已有开发环境请保留原目录，在新的空目录中准备 MSYS2。确认使用的是新环境后，移除冲突包并完成升级。

```bash
pacman -Rdd mingw-w64-ucrt-x86_64-gcc-libs
pacman -Suu
```

更新完成后安装下列依赖，包清单与 CI 一致。[Windows CI 工具配置](../.github/actions/windows-toolchain/action.yml)

```bash
pacman -S --needed make patch diffutils git tar gzip findutils curl \
  mingw-w64-ucrt-x86_64-{gcc,glib2,pixman,libslirp,dtc,ninja,python,pkgconf}
```

仓库中的 Lima 模板包含 Git 符号链接。Windows 上的 Git 未启用 `core.symlinks`，或当前账户不能创建符号链接时，这些条目会检出为只含目标路径的文本文件，例如 `third_party/lima/pkg/cidata/cloud-config.yaml` 只有一行 `cidata.TEMPLATE.d/user-data`。构建开始时会逐项核对，条目未还原时在编译 QEMU 之前停止。可以启用 Windows 开发者模式后用 `git clone -c core.symlinks=true` 重新克隆；受管电脑无法启用时，在仓库根目录运行 `.\scripts\link-windows.ps1`，脚本以普通用户权限创建文件硬链接和目录联接。exFAT、FAT32 等分区不支持硬链接，脚本会复制文件，并在构建前核对内容。目录联接仍需支持它的文件系统，构建自检也仍需把 `RUNNER_TEMP` 指向 NTFS 分区。还原后 `git status` 会把这些文件列为已修改。拉取或切换分支时若 Git 提示它们有本地修改，先运行 `.\scripts\link-windows.ps1 -Undo`，完成后再运行一次 `.\scripts\link-windows.ps1`。链接目标被 Git 替换后，旧硬链接和副本不会跟随更新，构建检查会提示重新运行脚本。还原和撤销时，若普通文件含有本地编辑或旧模板内容，脚本会先在 Git 目录的 `cage-link-backups` 下保留副本，并打印备份路径。已有符号链接或目录联接指向其他位置时，脚本会停下并显示路径；手动移开该链接后可再运行同一命令。
回到普通用户的 PowerShell 7，从仓库根目录构建。按实际安装位置设置 `CAGE_MSYS2_ROOT`。

```powershell
$env:CAGE_MSYS2_ROOT = 'C:\msys64'
.\scripts\build-windows.ps1
```

首次构建会下载并校验 QEMU 源码，再编译 `qemu-system-x86_64.exe` 和 `qemu-img.exe`。QEMU 配置阶段所需的 pip、setuptools、wheel 与 packaging 由 [dependencies.json](../packaging/windows/dependencies.json) 固定版本与 SHA-256，下载校验后放在依赖缓存的 `qemu-python-wheels` 目录，配置时不访问 PyPI。这些包只用于构建，不随安装包分发。源码优先使用项目发行页上的归档，下载失败时回退到 Git。两种方式都校验源码 tar 文件的 SHA-256。MSYS2 的 tar 会将归档里的相对链接展开为普通文件或目录，普通账户即可解包。QEMU 在独立的短路径目录下编译，默认尝试 MSYS2 的 `tmp`，Cage 仓库路径可以有空格和中文。如果该目录不可写，可设置 `$env:CAGE_QEMU_BUILD_ROOT = 'D:\CageBuildTemp'`，使用普通用户可写、无空格且仅含 ASCII 字符的路径。这个目录还要足够短：QEMU 配置阶段由 pip 在其下创建很深的临时路径，目录过长时会报 `The filename or extension is too long`，脚本会提前给出警告。用 `SUBST` 映射的短盘符无效，Python 会展开为原来的物理路径，须直接使用短的物理目录。

QEMU 下载前会分别编译、链接并运行最小 C 和 C++ 程序。默认 GCC 和 G++ 的 `-B` 指向 MSYS2 的 `ucrt64/bin`，使汇编器和链接器从同一目录加载工具链 DLL。这能避开 `System32` 内旧版 `zlib1.dll` 与 GCC 默认子工具的冲突。如果设置了 `CC` 或 `CXX`，构建沿用对应的显式配置。

预检失败时，终端显示失败阶段、可取得的退出码和本地 `compiler-preflight.log` 的路径。详细编译器输出保存在这个日志里。若系统目录有 `zlib1.dll` 且日志出现 DLL 加载或汇编器错误，可先清除自定义的 `CC` 和 `CXX`，让构建使用默认工具目录后重试。如果失败发生在随后的 QEMU 配置阶段，脚本会显示 `config.log` 和 `meson-logs/meson-log.txt` 所在目录。[#403](https://github.com/Lee-xeo/Claude-Cage/issues/403)

如果日志只有 `CC compile/link exited with 1 (0x00000001)`，可以在 PowerShell 中直接运行同一套 GCC 的 C 编译前端，读取 Windows 返回的状态码。将第一行改为构建实际使用的 MSYS2 目录。若报错阶段是 `CXX`，将 `gcc.exe` 换成 `g++.exe`，将 `cc1` 换成 `cc1plus`。

```powershell
$msys = 'C:\msys64'
$bin = Join-Path $msys 'ucrt64\bin'
$env:Path = "$bin;$msys\usr\bin;$env:Path"
$frontend = & "$bin\gcc.exe" "-B$bin/" -print-prog-name=cc1
'int main(void) { return 0; }' | & $frontend -quiet -fsyntax-only -o - -
'0x{0:X8}' -f $LASTEXITCODE
```

`0xC0000135` 表示 Windows 加载程序时缺少 DLL，具体依赖仍需核查。若得到 `0x00000000`，该编译前端可以启动，继续检查原命令的汇编和链接步骤。[#1344](https://github.com/Lee-xeo/Claude-Cage/issues/1344)

依赖默认缓存到 `_output/windows-deps`，可给构建和打包命令传入相同的 `-DependencyCache` 复用缓存。QEMU 按源码、构建脚本和 `CC`/`CXX` 分目录缓存。完整运行时通过加载及哈希校验后才写入缓存，失败后可以直接重试。云部署包的 Linux Mihomo 归档缓存在 `_output/linux-deps`，下载完成并通过 SHA-256 校验后才写入缓存。也可先运行 `.\scripts\fetch-windows-dependencies.ps1` 预取。若公司网络要求代理，在当前构建会话按需设置 `HTTPS_PROXY`、`HTTP_PROXY` 和获准使用的 `GOPROXY`，再重试 NuGet、Go 或构建依赖下载。保留原有证书与哈希校验。

NuGet 报 `Central Directory corrupt` 或 `Received an unexpected EOF or 0 bytes from the transport stream` 时，检查代理是否截断了运行时包的下载。已完成的 QEMU、前端和 NuGet 全局包缓存可以保留。从官方来源下载完整的同版本 `.nupkg`，与 NuGet 官方目录记录的 `packageHash` 核对一致后放入本地目录，再保留 `--locked-mode` 重试还原。命令行同时指定官方源和本地目录时，把 HTTPS 源写在前面，例如 `dotnet restore .\desktop\windows\Cage.Windows.csproj --locked-mode -r win-x64 -p:Configuration=Release --source https://api.nuget.org/v3/index.json --source C:\CageNuGetFeed`；本地目录在前时，部分 SDK 会把后面的地址当作文件路径并报 `NU1301`。也可通过 `NuGet.Config` 配置本地包源。

应用输出到 `_output/windows-amd64/app`。本地默认自检目录是仓库内的 `_output/workbench-smoke`。源码如果检出到 AppData 或重解析到其他私有目录，构建会在开始前提示把 `RUNNER_TEMP` 指向 AppData 外的普通本地目录，例如 `D:\CageBuildTemp`。源码位于 exFAT、FAT32 等不保存文件所有者和权限的分区（常见于外接 SSD、U 盘）时，Cage 无法确认私有文件归当前用户所有，自检窗口不会启动；构建同样会在开始前提示，把 `RUNNER_TEMP` 指向 NTFS 分区上 AppData 外的目录，例如 `C:\CageBuildTemp`。若自检失败，构建输出会显示已识别的共享目录错误、候选应用目录和诊断路径。可查看 `smoke.json` 和 `profile/logs/events.jsonl`。`prepareStatus=prepared` 是自检结束时后台的停止确认。

工作台自检会打开 WebView2 窗口，需要已登录用户的交互式桌面。通过 Win32-OpenSSH 或服务运行的进程位于会话 0，自检会报 `无效的窗口句柄 (0x80070578)`；`build-windows.ps1` 和 `package-windows.ps1` 会在开始时检测并提前停止。远程构建时，在桌面会话中运行，或用交互式登录的一次性计划任务运行构建与打包脚本（该用户须已登录桌面）：

```powershell
$action = New-ScheduledTaskAction -Execute 'pwsh.exe' -Argument '-NoProfile -WindowStyle Hidden -File C:\path\package.ps1'
$principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType Interactive -RunLevel Highest
Register-ScheduledTask -TaskName CageBuildOnce -Action $action -Principal $principal -Force
Start-ScheduledTask CageBuildOnce   # 完成后 Unregister-ScheduledTask CageBuildOnce
```

源码构建常见主机环境问题排查：

- **`Your Windows doesn't fully support CET`**。部分补丁较旧的 Windows 10 22H2 可以运行 `dotnet --version`，但无法启动 SDK 的原生 C# 编译器或打包后的 `Cage.exe`。构建脚本会在编译 QEMU 之前运行所选 SDK 的 `Roslyn\bincore\csc.exe -version`。遇到此错误时，先安装可用的 Windows 更新，重启后重试构建。[#1714](https://github.com/Lee-xeo/Claude-Cage/issues/1714)
- **Go 编译进程（`compile.exe`）停在 0% CPU 且无报错挂起**：通常是第三方企业/高校同步盘（如 AnyShare 文件监控服务）或安全软件向子进程注入了 Hook DLL。可在 PowerShell 运行 `(Get-Process compile).Modules` 查看加载的非系统 DLL，并将 `go.exe`、`compile.exe`、`link.exe`、`vet.exe`、`asm.exe`、`cgo.exe`（以及运行期使用的 `cage.exe`、`Cage.exe`、`mihomo.exe`、`qemu-system-x86_64.exe`、`qemu-img.exe`、`ssh.exe`）加入其排除列表，或构建期间暂停该服务。
- **低完整性（Low Mandatory Level / Low IL）检出目录导致 `verify-vm-assets` 报 `mkdir %TEMP%\cage-vm-assets-*: Access is denied`**：部分自动化 Agent 沙箱创建的目录带有 `Low Mandatory Level` 标签，从该目录启动的可执行文件继承低完整性级别，无法写入中等完整性的 `%TEMP%`。`build-windows.ps1` 会在开始前调用 `icacls` 与 `whoami /groups` 预检并提示。遇到此情况请将仓库复制到不带低完整性标签的普通本地目录（如 `C:\src\Claude-Cage`）再构建；若仅因默认 `%TEMP%` 对构建子进程不可写，也可在构建前设置 `$env:CAGE_TEMP`（或 `TEMP`/`TMP`）指向可写临时目录。

生成未签名安装包时，用仓库脚本安装校验过的 NSIS，再打包刚构建的应用。脚本先从 SourceForge 默认地址下载，失败或拿到的不是 ZIP 时依次改用几个指定镜像；每个地址只做少量重试且超时较短，所有地址都失败才报错。无论来自哪个地址，ZIP 都要通过固定的 SHA-256 校验才会解压使用。

```powershell
$tools = Join-Path (Get-Location).Path '_output/windows-tools'
.\scripts\install-nsis.ps1 -Destination $tools
$env:Path = "$(Join-Path $tools 'nsis-3.13');$env:Path"
.\scripts\package-windows.ps1 -SkipBuild
```

安装包及 SHA-256 校验文件位于 `_output/releases/<版本>/windows`。

正式发布还会检查随包 QEMU 两个 EXE 及其 DLL 的发布者签名、时间戳和文件哈希。签名后的运行时路径与对应源码归档必须来自同一次构建。发布验收应在开启智能应用控制的 Windows 11 测试机上，用正式签名的安装包升级并启动已有 Linux 环境。普通的构建自检只检查工作台、QEMU 加载及固件路径。

## 静默安装选项

静默安装可同时传入 `/DESKTOPSHORTCUT=0|1` 和 `/STARTMENUSHORTCUT=0|1`。若指定安装目录，`/D=` 必须是最后一项，只出现一次。目录要用绝对盘符和反斜杠，路径中有空格也无需加引号。未提供快捷方式参数的静默更新沿用上次选择。

`/DIAGNOSTICS=` 后面跟一个可写的 JSON 路径时，安装器记下当前阶段、结果和 `helperExit`。`/S` 或 `/UPDATE` 没有这个参数时，同一条记录写到临时目录的 `Cage-setup-diagnostics.json`。解包应用时阶段仍是 `unpacking_application`，`helperExit` 为 `unpack_files`；写出 `Uninstall.exe` 时阶段是 `writing_uninstaller`，`helperExit` 为 `write_uninstaller`。注册卸载项和用户 PATH 时，安装器回读 `InstallLocation`，并单独查看终端注册 helper 的退出码。回读与安装目录不一致，快捷方式登记值没有写上，或该退出码不是 0 时，阶段停在 `registering_installation`，`status` 为 `failed`。`helperExit` 为 `install_location`、`shortcut_preferences`、`terminal_path:<退出码>` 中实际失败的项，多项以 `/` 连接。首次安装以退出码 2 结束。已经安装的旧版更新助手只接受退出码 0，所以单独的 `/UPDATE` 在注册失败时仍退出 0，诊断保持 `failed`，程序文件留在安装目录。新助手会额外带上 `installer-exit-codes.nsh` 里的 `CAGE_UPDATE_REGISTRATION_SWITCH`；安装器这时才用 `CAGE_EXIT_REGISTRATION_INCOMPLETE`（退出码 3）。自动更新看到 3 就保留新版本，不把这次注册失败当成整次安装失败。两种情况下都可以从安装目录启动，或在普通用户会话中重新注册。安装器进程在进入自己的脚本之前就退出时，这个文件不会出现。

若安装在 `creating_staging_directory` 阶段失败，请查看 `helperExit`。例如 `cannot_create_staging_directory/gettempfilename:5` 表示创建临时文件时被拒绝访问。`deletefile` 表示删除临时文件失败，`createdirectory` 表示创建暂存目录失败，末尾数字是 Windows 错误码。错误码 5 不能单独确定原因。请检查安装位置的父目录是否允许当前用户创建和删除文件、创建目录，并查看安全软件在失败时刻的拦截记录。即使其他程序能正常写入，安装器也可能受单独的策略限制。

安装或卸载前，安装器会以独占方式打开 `Cage.exe`、`resources\cage.exe`、`resources\mihomo.exe` 和 `resources\runtime\qemu\qemu-system-x86_64.exe` 来确认它们未被使用。阶段 `checking_destination`、更新中的 `rechecking_running_application` 或卸载的 `checking_stopped_processes` 中，任一文件仍被打开时，`helperExit` 为 `application_file_in_use`，记录会多一个 `busyFile` 字段，值为该文件相对安装目录的路径，例如 `{"phase":"checking_destination","status":"failed","helperExit":"application_file_in_use","busyFile":"resources\\runtime\\qemu\\qemu-system-x86_64.exe"}`。其他记录仍只有前三个字段。安装器无法可靠判断是哪个进程打开了文件，因此不会记录或结束任何进程。Cage 的环境已停止时，请关闭仍在使用该文件的程序（例如另开的 QEMU、杀毒软件扫描或调试工具）再重试。自动更新失败时，更新结果也会给出这个文件。
