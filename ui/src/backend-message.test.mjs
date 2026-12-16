import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { backendMessageKeys, browserControlFailureCodes, browserSSHFailureCodes, localizeBackendMessage } from "./backend-message.mjs";
import { formatMessage } from "./message-catalog.mjs";
import { httpErrorMessage, nativeFailureMessage } from "./error-message.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const languages = JSON.parse(read("../../internal/uilocale/languages.json")).slice(1);

test("localizeBackendMessage preserves original Chinese in default locale", () => {
  const errLocalNode = "本机代理端口不能用作节点。请导入原客户端的具体节点，在 Cage 中按中转到最终出口的顺序重新配置并应用";
  assert.equal(localizeBackendMessage(errLocalNode, formatMessage), errLocalNode);
  const routeErr = `节点 "local-1080" 需要迁移：${errLocalNode}`;
  assert.equal(localizeBackendMessage(routeErr, formatMessage), routeErr);
});

test("desktop app progress uses the selected locale and preserves app names", () => {
  const messages = [
    "正在下载并安装 Claude Desktop，可在操作详情查看进度…",
    "正在把 Codex 更新到官方最新版本，可在操作详情查看进度…",
    "正在打开 Claude Desktop…",
    "正在关闭 Claude Desktop…",
    "正在卸载 Codex…",
  ];
  for (const { id } of languages) {
    const catalog = JSON.parse(read(`./locales/${id}.json`));
    const localize = (source, ...values) => formatMessage(catalog[source] ?? source, ...values);
    for (const message of messages) {
      const app = message.includes("Claude Desktop") ? "Claude Desktop" : "Codex";
      const result = localizeBackendMessage(message, localize);
      assert.notEqual(result, message, `${id} leaked ${message}`);
      assert.ok(result.includes(app), `${id} lost the app name in ${result}`);
    }
  }
  assert.equal(localizeBackendMessage(messages[0], formatMessage), messages[0]);
});

test("the workbench translates manual update notices returned by the native launcher", () => {
  const catalog = JSON.parse(read("./locales/ru.json"));
  const localize = (source, ...values) => formatMessage(catalog[source] ?? source, ...values);
  const linux = localizeBackendMessage("Linux 版本使用系统安装包更新。请保存工作、停止环境并退出 Cage，再安装新版 .deb；用户数据会保留。", localize);
  const client = localizeBackendMessage("轻量客户端使用独立安装包更新。退出客户端后更换程序；连接配置会保留，云端任务继续运行。", localize);
  assert.match(linux, /установите новый пакет \.deb/u);
  assert.match(client, /Настройки подключения сохранятся/u);
  assert.doesNotMatch(linux + client, /\p{Script=Han}/u);
});

test("all check titles in an isolation report have a Russian translation", () => {
  const catalog = JSON.parse(read("./locales/ru.json"));
  const titles = [
    "环境外出站约束", "终端检测通道", "DNS 与解析约束", "系统时区与语言", "浏览器时区与语言",
    "共享文件与宿主私有目录", "宿主管理接口", "代理故障关闭", "UDP 出站约束", "IPv6 出站约束",
    "出口符合已保存规则", "第三方 IP 信誉", "地区语言建议",
  ];
  for (const title of titles) {
    const translation = localizeBackendMessage(title, source => catalog[source] ?? source);
    assert.match(translation, /\p{Script=Cyrillic}/u, title);
    assert.doesNotMatch(translation, /\p{Script=Han}/u, title);
  }
});

test("proxy diagnostics translate the summary and preserve the configured resolvers", () => {
  const catalog = JSON.parse(read("./locales/ru.json"));
  const localize = (source, ...values) => formatMessage(catalog[source] ?? source, ...values);
  const diagnostics = [
    "客机公网 UDP、IPv6、ICMP：阻断",
    "业务 DNS：经选定节点转发",
    "代理基础设施 DNS：https://dns.example.test/dns-query、https://other.example.test/dns-query（主机网络，并行查询）",
    "内置核心运行中；已读回当前节点选择",
    "中转自动切换：已启用（最终出口保持固定）",
    "内置核心未就绪；不会直连回退",
  ];
  const translated = diagnostics.map(line => localizeBackendMessage(line, localize));
  assert.doesNotMatch(translated.join("\n"), /\p{Script=Han}/u);
  assert.match(translated[2], /https:\/\/dns\.example\.test\/dns-query, https:\/\/other\.example\.test\/dns-query/);
  assert.deepEqual(diagnostics.map(line => localizeBackendMessage(line, formatMessage)), diagnostics);
});

test("device diagnostics translate check labels and preserve observed hardware fields", () => {
  const catalog = JSON.parse(read("./locales/ru.json"));
  const localize = (source, ...values) => formatMessage(catalog[source] ?? source, ...values);
  const report = ["浏览器 UA 与 Client Hints", "WebGL 渲染正确性", "工作主目录", "实际值：/home/work", "检测到软件渲染：llvmpipe", "虚拟 GPU 驱动：virgl"];
  assert.deepEqual(report.map(message => localizeBackendMessage(message, localize)), [
    "User-Agent и Client Hints браузера", "Корректность рендеринга WebGL", "Домашний каталог рабочего пользователя",
    "Фактическое значение — /home/work", "Обнаружен программный рендеринг — llvmpipe", "Драйвер виртуального GPU — virgl",
  ]);
});

test("localizeBackendMessage translates ErrLocalProxyNode and dynamic backend errors across all 14 languages", () => {
  const errLocalNode = "本机代理端口不能用作节点。请导入原客户端的具体节点，在 Cage 中按中转到最终出口的顺序重新配置并应用";
  const samples = [
    "Windows 可用物理内存不足 3 GiB（本次瞬时采样：可用物理内存 2.5 GiB，系统提交余量（提交上限减已提交量）18.6 GiB）。自动模式为 Windows 和虚拟机进程预留 1 GiB。请先关闭占用内存的应用。也可在“计算资源”中手动重新输入内存上限 2 GiB 并保存，但电脑可能会卡顿。",
    "准备 Debian 13 镜像失败：Windows 可用物理内存不足 3 GiB。自动模式为 Windows 和虚拟机进程预留 1 GiB。请先关闭占用内存的应用。也可在“计算资源”中手动重新输入内存上限 2 GiB 并保存，但电脑可能会卡顿。",
    "启动环境失败：Windows 可用物理内存不足 3 GiB。自动模式为 Windows 和虚拟机进程预留 1 GiB。请先关闭占用内存的应用。也可在“计算资源”中手动重新输入内存上限 2 GiB 并保存，但电脑可能会卡顿。",
    "Windows 系统提交余量不足 3 GiB（本次瞬时采样：可用物理内存 17.8 GiB，系统提交余量（提交上限减已提交量）2.1 GiB）",
    "启动 Linux 基础环境失败：虚拟机内存分配失败。请关闭占用内存的应用，或在“计算资源”中调低内存上限后重试。",
    "准备 Linux 环境失败：Windows 可用物理内存不足 3 GiB。请关闭占用内存的应用，释放内存后重试。",
    "启动环境失败：Windows 系统提交余量不足 3 GiB。提交余量是系统提交上限减已提交量的瞬时采样，与可用物理内存分开计算，本次数值见操作详情。请关闭占用内存的应用以释放提交额度，或使用系统管理大小的页面文件后重试。",
    "启动环境失败：虚拟机内存分配失败。可用物理内存和 Windows 系统提交余量都可能不足，且随时变化。请关闭占用内存的应用以释放内存和提交额度，或在“计算资源”中调低内存上限；提交余量持续偏低时，可改用系统管理大小的页面文件。",
    errLocalNode,
    `节点 "local-socks" 需要迁移：${errLocalNode}`,
    `没有可导入的节点，已跳过 2 个；第 1 个节点 "socks1"：${errLocalNode}；第 2 个节点 "bad"：节点协议暂不支持`,
    `没有可导入的节点，已跳过 1 个；第 1 个节点 "hk"：Clash Verge Ninja 专用的 ninja 协议，Cage 随附的标准 Mihomo 核心无法解析，请向服务商获取同一出口的标准 Mihomo 节点后重新导入`,
    `没有可导入的节点，已跳过 1 个；第 1 个节点 ""：MASQUE 分享链接暂不支持：随附 Mihomo 核心的 masque 节点需要 ECDSA 客户端私钥和服务器公钥，这类链接只提供用户认证和 HTTP/3 传输参数，无法转换。Cage 目前也不能导入 MASQUE 节点，请向服务商获取其他协议的节点`,
    `没有可导入的节点，已跳过 1 个；第 1 个节点 "warp"：MASQUE 节点暂不支持：Cage 目前不能导入 masque 协议节点，请向服务商获取同一出口的其他协议节点后重新导入`,
    `没有可导入的节点，已跳过 1 个；第 1 个节点 "neo"：Clash Neo 专用的 nexo 协议，Cage 随附的标准 Mihomo 核心无法解析，请向服务商获取同一出口的标准 Mihomo 节点后重新导入`,
    `订阅更新移除或跳过了当前出口或中转节点 "HK-01"：节点未包含在更新中；原配置已保留，请先应用其他节点再更新`,
    "已导入 18 个节点，跳过 34 个",
    "订阅服务器返回 HTTP 403",
    "测速失败：代理核心返回 HTTP 504",
    "测速失败：节点未载入核心；请先应用节点以载入当前列表",
    "节点字段 server 存在重复写法，请仅保留一种",
    "Hysteria2 字段 up 与 up_mbps 冲突",
    "订阅的第 2 个节点 DNS 端口无效",
    "有 3 份节点列表未能从本机缓存读取，这些节点不会导入。可先在原软件中更新配置，再重新检测。",
    "以下节点未导入：WireGuard 暂不支持（2 个）；协议 ssr 暂不支持（1 个）",
    "包含暂不支持的连接选项：proxycommand",
    "另一个操作仍在进行，请稍候：当前正在应用代理节点。请等待完成，或先停止当前操作。",
    "已取消：已被启动环境替换",
    "应用代理节点失败",
    "启动环境失败：启动前的代理出口检查未通过。连接在返回完整结果前中断",
    "启动环境失败：代理出口预检未通过，首跳状态未确定，请检查宿主机经物理网卡到首跳节点端口的连接。等待响应超时",
    "恢复联网失败：等待响应超时。请重新检测；仍失败时导出诊断包。",
    "恢复代理连接失败：程序提前结束（退出码 1），未返回可识别的原因。连接恢复后会自动重试，也可手动重新检测。",
    "恢复代理连接失败：程序提前结束（退出码 1），未返回可识别的原因。 自动重试已停止，请手动重新检测或切换节点。",
    "Claude Code 正在安装或更新，请等待完成后重试",
    "未找到官方 Claude Code CLI，请先在环境中安装后重试",
    // #1490: the recovery notice after an interrupted background self-update.
    "未找到官方 Claude Code CLI，可能是后台自动更新中断。请在“版本与组件”中点击“更新环境工具”重新安装；会话历史已保留",
    "所选出口网卡（Ethernet）不存在，外网保持关闭。请在设置中重新选择或改回自动；Cage 不会改用其他网卡",
    "所选出口网卡（Wi-Fi 2）未启用，外网保持关闭。请启用该网卡，或在设置中重新选择或改回自动；Cage 不会改用其他网卡",
    "所选出口网卡（Ethernet）没有可用的 IPv4 地址，外网保持关闭。请为该网卡配置 IPv4，或在设置中重新选择或改回自动；Cage 不会改用其他网卡",
    "设置已保存，但代理核心未能按所选出口网卡重新绑定，外网保持关闭：所选出口网卡（Ethernet）不存在，外网保持关闭。请在设置中重新选择或改回自动；Cage 不会改用其他网卡",
  ];

  for (const { id } of languages) {
    const catalog = JSON.parse(read(`./locales/${id}.json`));
    const localize = (source, ...values) => formatMessage(Object.hasOwn(catalog, source) ? catalog[source] : source, ...values);

    for (const key of backendMessageKeys) {
      assert.ok(typeof catalog[key] === "string" && catalog[key].trim(), `${id} missing backend key: ${key}`);
    }
    for (const sample of samples) {
      const translated = localizeBackendMessage(sample, localize);
      assert.notEqual(translated, sample, `${id} failed to translate: ${sample}`);
      if (id !== "zh-TW") {
        assert.doesNotMatch(translated, /\p{Script=Han}/u, `${id} leaked Han characters in: ${translated}`);
      }
    }

    // Verify HTTP text/plain and native error bridges also translate backend messages.
    const httpTranslated = httpErrorMessage("/proxy/import", 400, errLocalNode, "text/plain; charset=utf-8", "POST", localize);
    assert.notEqual(httpTranslated, errLocalNode, `${id} httpErrorMessage did not translate ErrLocalProxyNode`);
    if (id !== "zh-TW") {
      assert.doesNotMatch(httpTranslated, /\p{Script=Han}/u, `${id} httpErrorMessage leaked Han: ${httpTranslated}`);
    }
    const nativeTranslated = nativeFailureMessage("uploadHostFiles", "每个文件不能超过 2 GB", localize);
    assert.notEqual(nativeTranslated, "每个文件不能超过 2 GB", `${id} nativeFailureMessage did not translate`);
    if (id !== "zh-TW") {
      assert.doesNotMatch(nativeTranslated, /\p{Script=Han}/u, `${id} nativeFailureMessage leaked Han: ${nativeTranslated}`);
    }
  }
});

test("Russian ErrLocalProxyNode and daily refresh interval match issue #749 expectations", () => {
  const catalog = JSON.parse(read("./locales/ru.json"));
  const localize = (source, ...values) => formatMessage(Object.hasOwn(catalog, source) ? catalog[source] : source, ...values);

  assert.equal(localize("每天"), "Каждый день");
  const errLocalNode = "本机代理端口不能用作节点。请导入原客户端的具体节点，在 Cage 中按中转到最终出口的顺序重新配置并应用";
  const ruErr = localizeBackendMessage(errLocalNode, localize);
  assert.match(ruErr, /\p{Script=Cyrillic}/u);
  assert.doesNotMatch(ruErr, /\p{Script=Han}/u);
});

test("a coded failure is translated under its code and keeps the code", () => {
  const message = "连接代理节点失败：所选代理节点拒绝了连接，它的端口没有开放。请核对该节点的服务器地址和端口。外网保持关闭。（代码 node.connect.refused）";
  const catalog = { "node.connect.refused": "The selected node refused the connection." };
  const localize = (source, ...values) => formatMessage(Object.hasOwn(catalog, source) ? catalog[source] : source, ...values);
  assert.equal(localizeBackendMessage(message, localize), "The selected node refused the connection. (node.connect.refused)");
  // Without a translation for the code, the message stays as the backend wrote it.
  assert.equal(localizeBackendMessage(message, formatMessage), message);
  assert.equal(localizeBackendMessage(message.replace("node.connect.refused", "node.connect.timeout"), localize), message.replace("node.connect.refused", "node.connect.timeout"));
});

test("browser SSH failure codes are localized once per code in every language, whatever operation failed", () => {
  // As internal/workbench/browser_ssh.go and usererror.Coded write them; the
  // operation in front varies, the code at the end does not.
  const reasons = {
    "browser.ssh.forward": "环境已连接，但浏览器组件没有接受转发，可能仍在启动或已停止。请等待环境启动完成后重新连接浏览器；持续失败时重启环境。",
    "browser.ssh.host_key": "环境的 SSH 主机密钥校验未通过。请在设置中重新检测环境；持续失败时导出诊断包。",
    "browser.ssh.auth": "环境拒绝了 SSH 认证。请在设置中重新检测环境或重启环境；持续失败时导出诊断包。",
    "browser.ssh.refused": "环境的 SSH 端口拒绝连接，环境可能未运行或仍在启动。请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。",
    "browser.ssh.timeout": "连接环境的 SSH 超时。请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。",
    "browser.ssh.unreachable": "无法到达环境的 SSH 地址。请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。",
    "browser.ssh.handshake": "环境的 SSH 在建立连接时断开。请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。",
    "browser.ssh.interrupted": "浏览器与环境之间的 SSH 连接已中断。请重新连接浏览器，核对刚才的操作是否已完成后再重试。",
    "browser.ssh.config": "环境的 SSH 配置缺失或无效。请在设置中重新检测或修复环境；持续失败时导出诊断包。",
    "browser.ssh.failed": "SSH 连接异常结束，未返回可识别的原因。请确认环境已启动并运行正常后重新连接浏览器；持续失败时在设置中导出诊断包。",
  };
  assert.deepEqual(Object.keys(reasons).sort(), [...browserSSHFailureCodes].sort());
  for (const code of browserSSHFailureCodes) assert.ok(backendMessageKeys.includes(code), `${code} is not registered`);
  const operations = ["读取浏览器标签页", "滚动浏览器页面", "传递浏览器文件"];
  // zh-CN has no catalog: the backend's message is shown as written.
  const zhMessage = `${operations[0]}失败：${reasons["browser.ssh.refused"]}（代码 browser.ssh.refused）`;
  assert.equal(localizeBackendMessage(zhMessage, formatMessage), zhMessage);
  for (const { id } of languages) {
    const catalog = JSON.parse(read(`./locales/${id}.json`));
    const localize = (source, ...values) => formatMessage(Object.hasOwn(catalog, source) ? catalog[source] : source, ...values);
    for (const [code, reason] of Object.entries(reasons)) {
      assert.ok(catalog[code]?.trim() && catalog[code] !== code, `${id}: missing ${code}`);
      for (const operation of operations) {
        const localized = localizeBackendMessage(`${operation}失败：${reason}（代码 ${code}）`, localize);
        assert.equal(localized, `${catalog[code]} (${code})`, `${id}: ${operation} ${code}`);
        if (id !== "zh-TW") assert.doesNotMatch(localized, /\p{Script=Han}/u, `${id}: Han leak for ${code}`);
      }
    }
  }
});

test("browser control failures during tab open are localized once per code", () => {
  assert.deepEqual([...browserControlFailureCodes].sort(), [
    "browser.control.busy",
    "browser.control.gateway_timeout",
    "browser.control.starting",
    "browser.control.tab_open",
    "browser.control.timeout",
    "browser.control.unavailable",
  ]);
  const samples = {
    "browser.control.timeout": "执行浏览器操作失败：浏览器控制暂时无响应，命令超时。请稍候再试；若正在打开标签，等待页面出现后再操作。（代码 browser.control.timeout）",
    "browser.control.busy": "执行浏览器操作失败：浏览器正在打开标签，这次操作暂时无法完成。请稍候再试。（代码 browser.control.busy）",
    "browser.control.starting": "执行浏览器操作失败：浏览器仍在启动。请等待启动完成后再操作。（代码 browser.control.starting）",
    "browser.control.unavailable": "读取浏览器检测结果失败：环境内的服务尚未就绪或已停止响应。请先确认环境已启动；等待后仍无法连接时，查看环境设置中的组件状态。（代码 browser.control.unavailable）",
    "browser.control.gateway_timeout": "读取浏览器检测结果失败：等待环境内服务响应超时。请检查环境负载并稍后再试；持续超时则导出诊断包。（代码 browser.control.gateway_timeout）",
    "browser.control.tab_open": "打开标签时浏览器控制暂时无响应，时区与语言尚未重新采样。现有联网许可保持到原到期时间，浏览器恢复响应后会自动重新检查。（代码 browser.control.tab_open）",
  };
  for (const code of browserControlFailureCodes) assert.equal(localizeBackendMessage(samples[code], formatMessage), samples[code]);
  for (const { id } of languages) {
    const catalog = JSON.parse(read(`./locales/${id}.json`));
    const localize = (source, ...values) => formatMessage(Object.hasOwn(catalog, source) ? catalog[source] : source, ...values);
    for (const code of browserControlFailureCodes) {
      assert.ok(catalog[code]?.trim() && catalog[code] !== code, `${id}: missing ${code}`);
      const localized = localizeBackendMessage(samples[code], localize);
      assert.equal(localized, `${catalog[code]} (${code})`, `${id}: ${code}`);
      if (id !== "zh-TW") assert.doesNotMatch(localized, /\p{Script=Han}/u, `${id}: Han leak for ${code}`);
    }
  }
});
