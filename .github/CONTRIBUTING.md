# 贡献指南

Cage 采用与开放插件市场解耦的协作方式：

- **为 Claude 新增 MCP 能力，或为 Cage 制作自定义扩展页面**：请直接前往开放插件市场仓库 [cage-plugins](https://github.com/Lee-xeo/cage-plugins) 提交插件（开发规范见 [docs/plugins.md](../docs/plugins.md)），无需在 Cage 主仓库提 Issue。
- **改进 Cage 本体（隔离环境、网络、工作台、跨平台桌面端与文档）**：采用“贡献 Issue 审核 → 邀请成为协作者 → 提交 PR → 审查合入”的流程。仓库仅允许协作者创建 PR；修复代码、改进功能和修改文档都从明确的贡献方案开始。

## 提交方案并等待审核

在[新建 Issue 页面](https://github.com/Lee-xeo/Claude-Cage/issues/new/choose)选择“方案贡献（Contribution）”。说明要解决的问题、基于的版本或提交、适用系统、解决思路、验证结果和影响范围。有代码时附上 Fork 分支、具体提交、diff 或补丁；尚未验证的部分请明确注明。

只有问题描述时使用“问题反馈”；尚无具体方案的功能需求使用“功能建议”。提交前先搜索已有 Issue，已有相关讨论时在贡献 Issue 中关联它。

通过 GitHub CLI 或 API 创建时，请保留标题开头的 `[Contribution]`。这类请求无法带上表单标签，**Label contribution issues** 工作流会按标题前缀补上 `contribution` 标签；修改标题后同样生效。

仓库管理员或具有 `maintain` 权限的维护者审核方案、确认愿意接纳本次贡献后，为仍处于打开状态的 `contribution` Issue 添加 `accepted` 标签。通过审核表示可以进入实现和 PR 审查阶段，最终合入仍取决于代码审查与验证结果。

## 系统标签

Issue 按涉及的主机系统带有三个标签：`macOS 主机`、`Windows 主机`、`Linux 主机`。主机是运行 Cage 的电脑；Cage 内的环境固定为 Debian 13，不单独打标签。一条 Issue 可以同时带多个标签。各平台的维护者按标签筛选并认领自己负责的 Issue。

新建 Issue 时，**Label issues by system** 工作流读取正文里标题含“主机”的字段并添加对应标签。通过 GitHub CLI 或 API 创建时沿用表单的字段标题即可，例如 `### 主机系统` 下写 `macOS`。

工作流只添加标签，维护者手动调整的标签会保留。正文修改后需要重新识别时，在 **Actions → Label issues by system** 选择 **Run workflow** 并填写 Issue 编号；识别有误或正文没有系统信息时由维护者手动修正。

## 接受协作者邀请

添加 `accepted` 标签会触发 **Invite approved contributors** 工作流，向该 Issue 的作者发送协作者邀请，并在 Issue 中说明后续步骤。已有写权限的协作者可直接提交 PR；待接受的邀请会被复用。

贡献者需要通过 GitHub 通知或[仓库邀请页面](https://github.com/Lee-xeo/Claude-Cage/invitations)接受邀请。邀请过期或流程失败时，请在原 Issue 中联系维护者处理。

协作者拥有整个仓库的写权限，该权限不限于这一条 Issue。`main` 受分支保护，协作者通过独立分支和 PR 交付变更，由代码所有者 `@Lee-xeo` 审核后合入；新增提交后需要重新审核。关闭 Issue 或移除 `accepted` 标签不会自动取消邀请或撤销已有权限；权限调整由仓库管理员在仓库设置中处理。

## 提交 PR

1. 接受邀请后，将本地基线更新到仓库最新的 `main`。
2. 为本次贡献创建独立分支，命名为“开始日期-GitHub用户名-工作内容”，例如 `261112-alice-fix-startup`。保留无关的在途改动，提交范围与审核通过的方案保持一致；扩大范围时先在原 Issue 中讨论。
3. 完成实现并运行与改动相关的检查。按[开发约定](#开发约定三平台对齐与防回归)对齐 macOS、Windows 和 Linux，三个平台分别说明是实测、仅 CI 还是未验证。
4. 推送分支并按 [PR 模板](PULL_REQUEST_TEMPLATE.md) 创建指向 `main` 的 PR，在正文中关联贡献 Issue（例如 `Closes #123`），说明用户可见的变化、验证结果、未验证范围和已知限制。
5. 根据评审意见更新 PR。通过审查与所需检查后由维护者合入，随后删除已合入的分支并关闭对应 Issue。

源代码、配置、日志和附件中均不得包含密码、令牌、订阅链接等敏感信息。引用第三方代码时注明来源并保留所需许可。

## 开发约定：三平台对齐与防回归

这一节对人和编码 Agent 同样适用。

### 三平台对齐

一个功能在 macOS（Apple Silicon 与 Intel）、Windows、Linux 上的操作方式、结果和性能预期都一致，才算做完。先在 macOS 做完、其他平台以后再补，不算完成。

- **动手前先列落点**：按下面的对应表找出这个功能在三个平台各落在哪些文件，在同一个 PR 里改齐。某个平台确实不适用时，在代码或 `desktop/native-actions.json` 里写明理由；不留空分支，也不让它落进 `default`。
- **策略放共用层，平台层只做系统调用**：判据、阈值、超时、重试、文案和状态机写在共用的 Go 或 JS 里，平台文件只负责取数和调用系统接口。同一个判断不在 Swift、C#、C 里各写一份。
- **依赖和运行方式也要对齐**：某个平台用了更旧的依赖版本、多一层脚本宿主或另一种系统接口时，它就是那个平台专属故障的来源，优先消除差异；暂时消除不了的记进下面的「已知差异」。
- **验证按平台分别如实写**：PR 里三个平台各写一行，取值为实测、仅 CI 或未验证。在一个平台实测通过不能写成已验证。改动落在 Windows 专属路径（安装与更新事务、WHPX 与 QEMU 参数、ConPTY、WebView2 壳、网卡绑定）时，要么上 Windows 真机，要么写明未验证并给出真机步骤。
- **性能同样要对齐**：改动启动、显示、输入延迟或虚拟机资源时，给出 Windows 上的数字，或写明未测。

自动检查只有两项：三个壳的原生桥动作与清单一致（`node scripts/check-native-actions.mjs`）；三个平台的 CI 都跑全量 Go 测试，平台不适用的测试用 `t.Skip` 写明理由。

#### 三平台对应表

| 功能面 | 共用 | macOS | Windows | Linux |
| --- | --- | --- | --- | --- |
| 原生桥动作 | `ui/src/api.js`、`desktop/native-actions.json` | `desktop/Cage.swift` | `desktop/windows/MainWindow.cs` | `desktop/linux/cage-desktop.c` |
| 菜单与快捷键 | `ui/src/workbench-shortcuts.mjs` | `desktop/Cage.swift` 菜单 | `MainWindow.cs`、`TrayMenu.cs` | `cage-desktop.c` 菜单 |
| 窗口位置与外观 | — | `desktop/Cage.swift` | `WindowLayout.cs`、`WindowChrome.cs` | `cage-desktop.c` |
| 输入法与按键转发 | `ui/src/remote-input.js` | `desktop/NativeInput.swift`、`MacKeyboard.swift` | `desktop/windows/NativeInput.cs` | `desktop/linux/native-input.h` |
| 剪贴板 | `internal/workbench/shared_clipboard.go` | `desktop/Cage.swift` | `desktop/windows/SharedClipboard.cs` | `cage-desktop.c` |
| 应用更新 | `internal/appupdate`、`cmd/cage/update_native.go` | `desktop/Updates.swift`、`UpdateInstaller.swift` | `AppUpdater.cs`、`UpdateInstaller.cs`、`UpdateRecovery.cs` | `internal/appupdate/package_linux.go` |
| 安装、卸载与打包 | — | `scripts/build-app.sh`、`package-macos.sh` | `packaging/windows/Cage.nsi`、`installation-files.ps1` | `scripts/build-linux.sh`、`package-linux.sh`、`packaging/linux` |
| 终端 | `internal/workbench/terminal*.go` | `terminal_unix.go` | `terminal_windows.go`（ConPTY） | `terminal_unix.go` |
| 打开本机文件、通知与询问 | `internal/workbench/desktop_file_open.go`、`internal/desktop` | `desktop_file_open_unix.go` | `desktop_file_open_windows.go` | `desktop_file_open_unix.go` |
| 按 Agent 活动防止空闲休眠 | `ui/src/agent-awake-settings.jsx`、`internal/workbench` | 本地虚拟机，`internal/keepawake/keepawake_darwin.go` | 不适用（仅 macOS 本地虚拟机） | 不适用（仅 macOS 本地虚拟机） |
| 宿主资源度量 | `internal/cage/resources.go` | `internal/host/memory_darwin.go` | `memory_windows.go` | `memory_linux.go` |
| 代理核心的网卡与路由 | `internal/managedproxy/interface.go` | `platform_other.go` | `platform_windows.go`、`physical_interface_windows.go` | `platform_linux.go`、`interface_linux.go` |
| 虚拟机驱动 | `internal/vm`、`third_party/lima/pkg/driver/qemu` | vz（Apple Silicon）、QEMU + HVF（Intel） | QEMU + WHPX（`cpu_windows_amd64.go`） | QEMU + KVM |
| CI | `.github/workflows/ci.yml` | `macos-build.yml` | `windows-build.yml`、`scripts/ci-windows-build.ps1` | `linux-build.yml` |

新增一个按平台分叉的功能面时，在表里加一行。

#### 已知差异

这些差异目前还在，改动相关代码时要按差异分别验证；消除一项就删掉一行。

- Windows 的安装与更新事务由 PowerShell 脚本执行，macOS 由 Swift 更新器完成，Linux 交给包管理器。只有 Windows 有持久的安装回执。
- Linux ARM64 桌面仅支持从源码构建，无应用内更新。升级时需重新构建 `.deb` 并用 APT 安装，见 [Linux 更新与卸载](../docs/linux.md#更新与卸载)。
- Windows 随包的 QEMU 版本低于 `host` CPU 型号的要求，客机 CPU 用 `qemu64` 加手工特性白名单；Intel Mac 与 Linux 直接透传宿主 CPU。
- 主机到客机的 SSH，macOS（vz）走 vsock，Windows 与 Linux 走 QEMU 的用户态网络。
- 代理核心绑定网卡时，三个平台用的系统接口不同（`IP_BOUND_IF`、`IP_UNICAST_IF`、`SO_BINDTODEVICE`），同一份 `interface-name` 配置的行为不完全相同。
- Windows 的终端经 ConPTY 转一层。Windows 10（build 20348 之前）必须使用安装目录中的 OpenConsole，缺少这对文件时终端直接失败，不再退回会丢掉滚轮的系统 conhost；Windows 11 及更新版本仍用系统主机。macOS 与 Linux 的 PTY 原样透传字节，不加载 ConPTY。
- Linux 原生窗口仍基于 GTK 3 与 WebKit2GTK 4.1（以兼容 Ubuntu 22.04 基线），不支持 Wayland 的 `wp_fractional_scale_v1` 分数缩放协议；X11 下的 `Xft.dpi` 分数缩放由 `cage-desktop.c` 透传给共用层保持 1:1 渲染，Wayland 125%/150%/175% 分数缩放仍依赖合成器缩放。Windows WebView2 与 macOS WKWebView 原生上报准确 `devicePixelRatio`。

### 防回归与防漂移

- **修 bug 带一条测试**：修复前失败、修复后通过，断言用户能看到的行为，不断言实现细节。
- **跨模块的约定写成代码**：一方依赖另一方返回的错误类型或数据形状时，用双方共用的判定函数表达，并有一条用真实产出值的交界测试；两端各自打桩不算。在已有判断之前新增提前返回时，先看后面的分支依赖什么。
- **一个概念一份实现**：发现同一件事有第二份实现时合并它，不抄第三份。新增导入格式、重试、独占、清理等逻辑前，先找已有的那一份。
- **收尾路径和正路径一起写**：新增常驻进程、锁、回执或其他会留下的状态时，写清被中断后由谁清理，并测试「被打断后它消失或能自愈」。
- **测试不把缺口当规格**：断言已知限制时注明限制和 Issue 号，后人才知道它可以改。
- **改共用的常量、超时和默认值前查全部调用方。**
- **不过度防御**：不为没有观察到的失败加重试、看门狗、开关或兜底分支。联网门禁的规则只有一条：确定性失败立即关闸，暂时性失败在现有许可内重试，分类只在一处定义。

## 工作台构建

macOS、Linux 和 Windows 的工作台构建都通过 `PATH` 上的 `uv` 运行 noVNC 补丁脚本。[uv 安装说明](https://docs.astral.sh/uv/getting-started/installation/) · [Windows 源码构建](../docs/windows.md#windows-源码构建)

## macOS 源码构建

macOS 应用的构建入口是 `bash scripts/build-app.sh`，Apple Silicon 与 Intel 都会通过 `make cage` 构建嵌入式 Tailscale 环境组件。完整构建需要同时满足两个 Go 模块的最低版本：

| 模块 | 最低 Go 版本 | 版本来源 |
| --- | --- | --- |
| 工作台与控制服务 | 1.26.10 | 根目录 [go.mod](../go.mod) |
| Tailscale 环境组件 | 1.27.3 | [tools/tailnet/go.mod](../tools/tailnet/go.mod) |

版本以各模块的 `go.mod` 为准。在仓库根目录先检查两个模块，再开始下载材料和编译：

```sh
go version
go list -m
(cd tools/tailnet && GOFLAGS= go version && GOFLAGS= go list -m)
bash scripts/build-app.sh
```

`GOTOOLCHAIN=auto` 会在需要时查找或下载满足模块要求的工具链；未在本地找到时，需要能访问 Go 工具链下载服务。macOS CI 的 `setup-go` 读取根 `go.mod`，构建子模块时也依赖这一选择机制。规则见 [Go 工具链说明](https://go.dev/doc/toolchain)。

使用 `GOTOOLCHAIN=local` 时，先让 `PATH` 中的 Go 本身满足两个模块的要求，例如 Go 1.27.3 或更新版本；仅准备 Go 1.26.10 会在构建 `tools/tailnet` 时失败。离线构建还需预先准备 Go 模块、前端依赖和构建脚本所需的下载材料。Windows 与 Linux 构建也会使用该子模块，须核对同一版本要求。

前端由 `make` 通过 `npm --prefix ui ci` 和 `npm run --prefix ui build` 构建。macOS CI 使用 Node.js 24；`ui` 依赖的 Vite 8 及其 Rolldown 打包器要求 Node.js 20.19+ 或 22.12+。建议与 CI 一致，使用 Node 24 的最新补丁版，构建前用 `node -v` 确认。`ui/package-lock.json` 为 lockfileVersion 3，需要 npm 7 或更新版本才能读取（Node.js 20.19+ 自带的 npm 均满足）；`PATH` 上较早出现的旧版全局 npm 会让 `npm ci` 失败，构建前用 `npm -v` 和 `type -a npm` 确认。macOS 上的 `build-app.sh` 和构建 UI 的 `build-client.sh` 会在下载 Mihomo 等依赖前检查 Node.js 与 npm，并打印两者的版本和解析后的路径；脚本不会安装或升级 npm。

`build-app.sh` 会先获取随附的代理核心 Mihomo。单独运行 `make cage` 只生成 `_output/bin/cage`，不含代理核心，此时代理导入会直接报“随附代理核心缺失”；在 macOS 或 Linux x86_64 上运行 `make cage-core`，它会校验并放到 `_output/proxy-core/mihomo`，`cage` 运行时从这里或同目录加载。

### macOS 构建排查

构建开始时会先链接一个最小 C 程序并让 Swift 导入 Cocoa，工具链有问题时在编译前报出原因。

| 现象 | 处理 |
| --- | --- |
| cgo 链接报 `unknown architecture`（例如 `arm64e.x1`）或 Swift 报 `this SDK is not supported by the compiler` | 默认 SDK 比本机 clang 或 swiftc 新。未设置 `SDKROOT` 时，脚本会改用本机已安装、同时通过 C 链接与 Swift 导入 Cocoa 探测的最新 SDK 并提示所用路径；都不可用时请更新 Xcode 或 Command Line Tools，或手动设置 `SDKROOT`。 |
| Swift 报 `redefinition of module 'SwiftBridging'` | Command Line Tools 升级后残留了旧的模块映射文件，`usr/include/swift/module.modulemap` 与 `bridging.modulemap` 重复定义。报错指向 `swiftc` 所在工具链中的这两个文件、且旧文件只需删去一个简单的 `SwiftBridging` 块时，构建脚本先在本次探测目录中验证去掉该块的副本，再按工具链路径和旧文件内容发布到 `_output/cache/swift-bridging`（已发布的文件不改写也不删除，同一检出中的并行构建可共用），并只为本次构建的 `swiftc` 加上 Clang VFS overlay，同时提示所用路径；条件不满足或加上 overlay 后仍失败时，原样报错。彻底解决请重新安装 Command Line Tools，或用 `xcode-select` 选择完整 Xcode。脚本不修改系统工具链。 |
| 图标生成阶段出现与 Swift 无关的报错 | `PATH` 上可能有同名的非 Apple `swift`。构建脚本通过 `xcrun` 调用 Swift，若仍失败，检查 `xcode-select -p`。 |
| 签名报 `resource fork, Finder information, or similar detritus not allowed` | 文件同步软件可能在签名期间写入 Finder 属性。脚本在本机临时目录签名，使用 `--install` 可直接安装到 `~/Applications`。若只需构建且同步目录中的成品无法通过校验，可将 `CAGE_BUILD_OUTPUT` 设为同步目录外的绝对 `.app` 路径。 |
| `npm ci` 报 `EBADENGINE`，随后 Rolldown 可能报 `Cannot find native binding` | 用 `node -v` 与警告中的版本要求对照。若当前 Node 版本不符合要求，切换到 Node 24 后重新构建。 |
| 构建开始时报 `requires npm 7 or later to read ui/package-lock.json`，或 `npm ci` 报无法识别 lockfile | `PATH` 上的 npm 比当前 Node.js 自带的旧（例如 Node 24 搭配 npm 6.14）。按提示用 `type -a npm` 查看所有 npm，把当前 Node.js 自带的 npm（通常与 `node` 位于同一目录）放到 `PATH` 首位，或移除旧的全局 npm，再重新构建。提示中会列出 npm 与 Node.js 的版本和解析后的真实路径。 |
| Rolldown 报 `Cannot find native binding`，内层 `dlopen` 错误含 `different Team IDs` | 用 `node -p 'process.execPath'` 查看实际运行的 Node。如果路径指向其他桌面应用内置的 Node，将 Node.js 官方 macOS 发行包的 `bin` 目录放到当前终端的 `PATH` 首位，再运行构建。 |
| 只允许写入工作区的沙箱中 npm、uv 或 Swift 模块缓存报 `Operation not permitted` | 脚本发现默认缓存目录不可写时，改用 `_output/cache` 下的 npm、uv 和 Swift 模块缓存。`iconutil` 在部分沙箱中仍会报 `Failed to generate ICNS`，这一步需要在沙箱外运行构建。 |
| 检出路径经过 `/tmp` 等符号链接 | 构建脚本按真实路径判断入口，可以在符号链接目录中构建。 |
| 获取代理核心时报 `The Mihomo license could not be obtained` | `raw.githubusercontent.com` 不可达时，脚本会改从 GitHub 源码归档提取 Mihomo 的 LICENSE，许可证正文和源码归档均按固定 SHA-256 校验；两者都失败时停止构建，避免应用包缺少许可证。按报错把对应版本的 LICENSE 纯文本或源码归档放到提示的 `_output/proxy-core/` 路径，或把 `CAGE_GITHUB_MIRROR` 设为可访问的 HTTPS GitHub 下载镜像前缀，再重新运行。 |
| `make cage` 下载 Go 工具链或模块失败，例如访问 `sum.golang.org` 超时 | 设置可访问的模块代理和校验数据库后重试，例如 `GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.google.cn bash scripts/build-app.sh`。`tools/tailnet` 需要的 Go 1.27.3 工具链也经由 `GOPROXY` 下载；也可以先安装满足要求的 Go 并使用 `GOTOOLCHAIN=local`。 |

## 维护者：配置自动邀请

自动邀请使用 `contribution-invites` Environment 中的 Secret `CONTRIBUTION_INVITE_TOKEN`。使用只授权 `Lee-xeo/Claude-Cage` 的 fine-grained personal access token，并授予仓库权限 **Administration: Read and write**；其余权限保持最小范围。令牌应设置有效期，并在到期前更新。

在仓库 **Settings → Environments → contribution-invites** 中，只允许 `main` 分支部署，并将该令牌保存为 Environment Secret。邀请令牌不得放进普通仓库 Secret，否则具有写权限的协作者可以在其他分支的工作流中使用它。GitHub Actions 自带的 `GITHUB_TOKEN` 用于检查审核者权限和写入提醒，无法单独完成协作者邀请。

`main` 的分支保护要求 PR、至少一次代码所有者审核及新提交后的重新审核，禁止强制推送和删除；`.github/CODEOWNERS` 将所有路径的代码所有者设为 `@Lee-xeo`。管理员保留处理自有改动的权限。这些保护与仅限 `main` 的 Environment 共同阻止普通协作者在未审核的分支中取得邀请令牌。

日常审核步骤：

1. 确认 Issue 有 `contribution` 标签，并完成方案与贡献者的审核。标题没有 `[Contribution]` 前缀的贡献不会自动获得标签，确认属于贡献后手动添加。
2. 由管理员或具有 `maintain` 权限的维护者添加 `accepted` 标签。普通 `write`、`triage` 和 `read` 权限不会触发授权成功。
3. 查看 **Actions → Invite approved contributors** 的结果。只有邀请成功、已有待接受邀请或作者已有写权限时，工作流才会在 Issue 中发布后续步骤。
4. 如凭据缺失、过期、权限不足或邀请发送失败，先修复原因，再在该工作流页面选择 **Run workflow**，使用 `main` 分支并填写原 Issue 编号重试。重试同样检查当前审核者权限、Issue 状态及两个标签，并复用已有提醒。

自动化读取默认分支中的脚本，不执行申请者的代码。它只负责审核后的邀请和提醒；方案审核、接受邀请、实现代码和 PR 审查由对应参与者完成。

GitHub 参考：[邀请协作者 API](https://docs.github.com/en/rest/collaborators/collaborators#add-a-repository-collaborator)、[工作流令牌的权限边界](https://docs.github.com/en/actions/tutorials/authenticate-with-github_token#granting-additional-permissions)。
