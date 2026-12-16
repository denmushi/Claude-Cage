import React, { useState } from "react";
import {
  ShieldCheck,
  ShieldAlert,
  Check,
  CircleHelp,
  X,
  LoaderCircle,
  ArrowUpRight,
  Copy,
  Settings,
  ChevronDown,
} from "lucide-react";
import { api, writeClipboard } from "./api";
import { Modal } from "./views";
import { DeviceChecks } from "./device-checks";
import { networkState, reportForSharing } from "./safety-state.mjs";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

const diagnostics = [
  {
    name: "IP 质量",
    source: "ip.net.coffee",
    url: "https://ip.net.coffee/claude/",
    description: "查看 IP 属性、ASN、信誉评分与网络诊断。",
  },
  {
    name: "浏览器信息",
    source: "fuck-claude.vercel.app",
    url: "https://fuck-claude.vercel.app/",
    description: "查看时区、语言、字体等浏览器信号的社区评估。",
    attribution: "原项目 FuckClaude 由 LinXiaoTao 创建并持续维护。",
    links: [
      { label: "原项目官网", url: "https://fuck-claude.vercel.app/" },
      { label: "开源仓库", url: "https://github.com/LinXiaoTao/FuckClaude" },
      {
        label: "初始提交",
        url: "https://github.com/LinXiaoTao/FuckClaude/commit/420c79bb0531b12ea2788e726ffbf81075111737",
      },
    ],
  },
];

export function interruptionReason(interruption, tr) {
  return interruption.reason
    ? tr("首次关闭原因：{0}", localizeBackendMessage(interruption.reason, tr))
    : tr("首次关闭原因未记录");
}

function InterruptionDetails({ interruption, status, tr }) {
  const formatTime = value => new Date(value).toLocaleString(activeInterfaceLanguage());
  return <>
    <p>{interruption.closed_at && <time dateTime={interruption.closed_at}>{formatTime(interruption.closed_at)} · </time>}{interruptionReason(interruption, tr)}</p>
    {interruption.last_error && <p>
      {tr("最近一次检查结果")}{interruption.last_checked_at && <> · <time dateTime={interruption.last_checked_at}>{formatTime(interruption.last_checked_at)}</time></>}
      <br />{localizeBackendMessage(interruption.last_error, tr)}
    </p>}
    {!interruption.reason && !interruption.last_error && status.safety?.gate?.reason &&
      <p>{localizeBackendMessage(status.safety.gate.reason, tr)}</p>}
    {status.job?.running ? <p>{localizeBackendMessage(status.job.message, tr)}</p>
      : interruption.next ? <p>{tr("下次重检：{0}", formatTime(interruption.next))}</p>
        : interruption.recovery_status && <p>{localizeBackendMessage(interruption.recovery_status, tr)}</p>}
  </>;
}

export function SafetyPanel({
  status,
  onClose,
  onSettings,
  onOpenPage,
  onConfirm,
}) {
  const tr = useTranslation();
  const [error, setError] = useState(""),
    [notice, setNotice] = useState("");
  const network = networkState(status),
    safety = status.safety || {},
    report = safety.report;
  const busy = Boolean(status.job?.running),
    online = network.mode === "open";
  const summary = busy ? status.job.message : status.network_error || (online
    ? tr("关键检查已通过，后台继续核对出口规则与环境配置。")
    : safety.error || safety.gate?.reason || tr("完成关键检查后，才允许连接外部网站。"));
  const passed =
    report?.checks?.filter((c) => c.critical && c.state === "passed").length ||
    0;
  const total = report?.checks?.filter((c) => c.critical).length || 0;
  const canRecheck = Boolean(status.ready && safety.gate);
  const run = async () => {
    setError("");
    if (
      status.vm_running &&
      !canRecheck &&
      !(await onConfirm({
        title: safety.gate ? "重启并检查" : "重启环境并加载检测组件？",
        body: "当前终端会话将结束。请先保存文件，浏览器登录与项目文件会保留。",
        confirm: "重启并检查",
      }))
    )
      return;
    try {
      await api(canRecheck ? "/safety/check" : "/start", {});
    } catch (e) {
      setError(e.message);
    }
  };
  const pause = async () => {
    setError("");
    try {
      await api("/safety/close", {});
    } catch (e) {
      setError(e.message);
    }
  };
  const copy = async () => {
    try {
      await writeClipboard(JSON.stringify(reportForSharing(report), null, 2));
      setNotice("已复制报告，不含代理凭据、IP 地址和本机路径");
    } catch {
      setError("无法写入本机剪贴板，请检查浏览器的剪贴板权限。");
    }
  };
  const open = async (url) => {
    if (await onOpenPage(url)) onClose();
  };
  return (
    <Modal
      title={tr("网络与隔离检查")}
      wide
      onClose={onClose}
      footer={
        <>
          <span className="save-note">
            {busy ? localizeBackendMessage(status.job.message, tr) : tr("外网关闭时，离线终端和文件仍可使用")}
          </span>
          {(online || network.mode === "checking") && (
            <button onClick={pause}>
              {network.mode === "checking" ? tr("取消检测并关闭外网") : tr("暂停外网")}
            </button>
          )}
          <button className="primary" disabled={busy} onClick={run}>
            {busy ? (
              <LoaderCircle size={15} className="spin" />
            ) : (
              <ShieldCheck size={15} />
            )}
            {busy
              ? tr("检查进行中")
              : online
                ? tr("暂停外网并重检")
                : canRecheck
                  ? tr("重新检测")
                  : status.vm_running
                    ? tr("重启并检查")
                    : tr("启动并检查")}
          </button>
        </>
      }
    >
      <div className="modal-body safety-body">
        <div className={`safety-summary ${network.mode}`}>
          {online ? (
            <ShieldCheck size={27} />
          ) : network.mode === "checking" ? (
            <LoaderCircle size={27} className="spin" />
          ) : (
            <ShieldAlert size={27} />
          )}
          <div>
            <h3>{tr(network.label)}</h3>
            {status.network_interruption && (network.mode === "closed" || network.mode === "checking") && !status.network_paused
              ? <InterruptionDetails interruption={status.network_interruption} status={status} tr={tr} />
              : <p>{localizeBackendMessage(summary, tr)}</p>}
          </div>
          <button className="text-button" onClick={() => onSettings("network")}>
            <Settings size={15} />
            {tr("出口规则")}
          </button>
        </div>
        {(error || notice) && (
          <div
            role="status"
            className={error ? "error-message" : "inline-info"}
          >
            {localizeBackendMessage(error || notice, tr)}
          </div>
        )}
        <div className="safety-section-heading">
          <h4>{tr("关键检查")}</h4>
          <span>{total ? tr("{0} / {1} 通过", (passed), (total)) : tr("尚无检测记录")}</span>
          {report && (
            <button className="text-button" onClick={copy}>
              <Copy size={14} />
              {tr("复制报告")}
            </button>
          )}
        </div>
        {report ? (
          <>
            <p className="safety-timestamp">
              {tr("检测于") + " "}{new Date(report.created_at).toLocaleString(activeInterfaceLanguage())} ·{" "}
              {online ? tr("当前运行实例") : tr("报告不代表当前已放行")}
            </p>
            <div className="safety-checks">
              {report.checks
                .filter((check) => check.critical)
                .map((check) => {
                  const Icon =
                    check.state === "passed"
                      ? Check
                      : check.state === "failed"
                        ? X
                        : CircleHelp;
                  return (
                    <details
                      className={`safety-check ${check.state}`}
                      key={check.id}
                    >
                      <summary>
                        <Icon size={16} />
                        <strong>{localizeBackendMessage(check.title, tr)}</strong>
                        <span>
                          {check.state === "passed"
                            ? tr("通过")
                            : check.state === "failed"
                              ? tr("未通过")
                              : busy && check.checked_at === report.created_at
                                ? tr("待检查")
                                : tr("未知")}
                        </span>
                        <ChevronDown size={14} />
                      </summary>
                      <div>
                        <p>{localizeBackendMessage(check.evidence, tr)}</p>
                        {check.state !== "passed" && check.remedy && (
                          <p className="check-remedy">{localizeBackendMessage(check.remedy, tr)}</p>
                        )}
                      </div>
                    </details>
                  );
                })}
            </div>
          </>
        ) : (
          <p className="safety-empty">
            {tr("检查涵盖出站规则、代理故障关闭、DNS、共享目录、宿主管理接口，以及系统和浏览器的实际配置。关键项失败或未知时保持外网关闭。")}
          </p>
        )}
        <DeviceChecks disabled={busy || !status.vm_running} />
        {report?.checks?.some((check) => !check.critical) && (
          <div className="safety-advisories">
            {report.checks
              .filter((check) => !check.critical)
              .map((check) => (
                <p key={check.id}>
                  <CircleHelp size={15} />
                  <span>
                    <strong>{localizeBackendMessage(check.title, tr)}</strong>{" "}
                    {localizeBackendMessage(check.evidence, tr)}
                  </span>
                </p>
              ))}
          </div>
        )}
        <div className="safety-section-heading">
          <h4>{tr("社区补充检查")}</h4>
          <span>{tr("提示项，不参与联网准入")}</span>
        </div>
        <div className="diagnostic-sites">
          {diagnostics.map((site) => (
            <div key={site.url}>
              <strong>{tr(site.name)}</strong>
              <small>{site.source}</small>
              <p>{tr(site.description)}</p>
              <button disabled={!online || busy} onClick={() => open(site.url)}>
                {tr("在 Cage 中打开")}
                <ArrowUpRight size={14} />
              </button>
              {site.attribution && (
                <div className="safety-scope">
                  <p>{tr(site.attribution)}</p>
                  <div className="safety-sources">
                    {site.links.map((link) => (
                      <button
                        key={link.url}
                        className="text-button"
                        disabled={!online || busy}
                        onClick={() => open(link.url)}
                      >
                        {tr(link.label)}
                        <ArrowUpRight size={12} />
                      </button>
                    ))}
                  </div>
                </div>
              )}
            </div>
          ))}
        </div>
        <p className="field-help">
          {tr("点击后才访问第三方站点。站点会收到 Cage 的出口 IP，并可读取该页面可访问的浏览器信息。评分属于社区参考。")}
        </p>
        <details className="safety-scope">
          <summary>{tr("检查范围与来源")}</summary>
          <p>
            {tr("当前版本验证 IPv4 出口，客机公网 IPv6 与 UDP 关闭。出口监测约每 30 秒执行；位置来自 IP 数据库，城市判断具有误差。代理自身按目标分流的行为仍需在代理侧约束。")}
          </p>
          <p>
            {tr("报告包含运行时策略和采样证据，不能代替完整虚拟化审计，也不代表平台账号资格或封禁预测。全面检查有效期为 24 小时；控制服务失联后，联网授权最多保留 90 秒。")}
          </p>
          <div className="safety-sources">
            <span>{tr("方法参考")}</span>
            <button
              className="text-button"
              disabled={!online}
              onClick={() =>
                open("https://github.com/YOURSJEYO/claude-switcher")
              }
            >
              claude-switcher
              <ArrowUpRight size={12} />
            </button>
            <button
              className="text-button"
              disabled={!online}
              onClick={() =>
                open("https://github.com/DUNHKpcc/Claude-Guardian")
              }
            >
              Claude-Guardian
              <ArrowUpRight size={12} />
            </button>
          </div>
        </details>
      </div>
    </Modal>
  );
}
