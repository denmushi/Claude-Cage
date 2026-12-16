import React, { useEffect, useMemo, useRef, useState } from "react";
import {
  Check,
  Copy,
  FolderOpen,
  Globe2,
  Keyboard,
  Monitor,
  Puzzle,
  Server,
  ShieldAlert,
  SquareTerminal,
  X,
} from "lucide-react";
import { api, native, nativeAvailable, writeClipboard } from "./api.js";
import { getClientContext, runtimeURL } from "./client-context.mjs";
import { useTranslation } from "./interface-language.mjs";
import {
  approvalChannelsForContext,
  approvalProgressRatio,
  approvalRemainingSeconds,
  approvalAllowDelayMs,
  formatApprovalPayload,
  removeApprovalFromQueue,
  upsertApprovalQueue,
} from "./host-approval-state.mjs";
import "./host-approval-modal.css";

const permissionMeta = {
  files: { label: "读写文件", icon: FolderOpen },
  commands: { label: "运行命令", icon: SquareTerminal },
  screen: { label: "查看屏幕", icon: Monitor },
  input: { label: "控制键盘和鼠标", icon: Keyboard },
  network: { label: "访问网络", icon: Globe2 },
};

function modalHeader(item, tr) {
  const host = item.host_name || tr("远程主机");
  if (item.kind === "command") {
    if (item.target === "remote") {
      return {
        title: tr("在远程主机运行命令"),
        badgeClass: "remote",
        Icon: Server,
        sub: [host, item.project_name].filter(Boolean),
      };
    }
    return {
      title: tr("在本机运行命令"),
      badgeClass: "",
      Icon: SquareTerminal,
      sub: [item.project_name].filter(Boolean),
    };
  }
  if (item.target === "remote_to_local") {
    return {
      title: tr("远程主机调用本机插件"),
      badgeClass: "remote-local",
      Icon: Puzzle,
      sub: [`${host} → ${tr("本机")}`, item.plugin].filter(Boolean),
    };
  }
  if (item.target === "remote") {
    return {
      title: tr("在远程主机调用插件"),
      badgeClass: "remote",
      Icon: Server,
      sub: [host, item.plugin].filter(Boolean),
    };
  }
  return {
    title: item.from_view ? tr("插件页面调用工具") : tr("调用本机插件"),
    badgeClass: "",
    Icon: Puzzle,
    sub: [item.plugin].filter(Boolean),
  };
}

function modalSecurityNote(item, tr) {
  const host = item.host_name || tr("远程主机");
  if (item.force_ask) return tr("此敏感操作每次均需确认。");
  if (item.target === "remote_to_local") return tr("远程主机「{0}」请求在当前电脑上运行此插件。", host);
  if (item.target === "remote") return tr("将在远程主机「{0}」上运行。", host);
  if (item.kind === "command") return tr("以当前用户权限在本机运行，可访问本机文件与程序。");
  return tr("以当前用户权限在本机运行。");
}

function alwaysTooltip(item, tr) {
  if (item.target === "remote_to_local") return tr("仅记住该远程主机对此插件的授权（可在插件页随时撤销）");
  if (item.kind === "command" && item.project_grant) return tr("记住该项目，后续不再询问（可在插件页随时撤销）");
  if (item.target === "local" && (item.kind === "command" || item.plugin === "commands")) {
    return tr("Claude 在本机运行命令、调用软件和读写文件时不再询问，可随时切回每次询问。");
  }
  return tr("记住该插件，后续不再询问（可在插件页随时撤销）");
}

export function HostApprovalModal({ item, queueCount = 1, submitting = false, error = "", onRespond }) {
  const tr = useTranslation();
  const panelRef = useRef(null);
  const denyRef = useRef(null);
  const respondRef = useRef(onRespond);
  respondRef.current = onRespond;
  const [now, setNow] = useState(() => Date.now());
  const [copied, setCopied] = useState(false);
  const [allowReady, setAllowReady] = useState(false);

  const payload = useMemo(() => formatApprovalPayload(item), [item]);
  const header = useMemo(() => modalHeader(item, tr), [item, tr]);
  const remainingSec = approvalRemainingSeconds(item, now);
  const progress = approvalProgressRatio(item, now);
  const urgent = remainingSec <= 20;

  useEffect(() => {
    setNow(Date.now());
    setCopied(false);
    setAllowReady(false);
    const timer = window.setInterval(() => setNow(Date.now()), 250);
    const ready = window.setTimeout(() => setAllowReady(true), approvalAllowDelayMs);
    return () => {
      window.clearInterval(timer);
      window.clearTimeout(ready);
    };
  }, [item.id]);

  useEffect(() => {
    const previous = document.activeElement;
    denyRef.current?.focus();
    const onKeyDown = (event) => {
      if (!panelRef.current) return;
      if ([...document.querySelectorAll('[role="dialog"]')].at(-1) !== panelRef.current) return;
      if (event.key === "Escape") {
        event.preventDefault();
        event.stopPropagation();
        respondRef.current?.("deny");
        return;
      }
      if (event.key === "Tab") {
        const nodes = [
          ...panelRef.current.querySelectorAll(
            'button:not([disabled]),[tabindex]:not([tabindex="-1"])',
          ),
        ].filter((node) => node.offsetParent !== null);
        if (!nodes.length) return;
        const index = nodes.indexOf(document.activeElement);
        if (event.shiftKey && index <= 0) {
          event.preventDefault();
          nodes.at(-1).focus();
        } else if (!event.shiftKey && (index === nodes.length - 1 || index < 0)) {
          event.preventDefault();
          nodes[0].focus();
        }
      }
    };
    document.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("keydown", onKeyDown, true);
      previous?.focus?.();
    };
  }, [item.id]);

  const copyPayload = async () => {
    if (!payload.text) return;
    try {
      await writeClipboard(payload.text);
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    } catch { /* Clipboard failure should not block approval. */ }
  };

  const permissions = Array.isArray(item.permissions)
    ? item.permissions.filter((name) => Boolean(permissionMeta[name]))
    : [];

  return (
    <div className="host-approval-scrim">
      <section
        ref={panelRef}
        className="host-approval-modal"
        role="dialog"
        aria-modal="true"
        aria-label={header.title}
      >
        <div className={`host-approval-progress${urgent ? " urgent" : ""}`} aria-hidden="true">
          <i style={{ transform: `scaleX(${progress})` }} />
        </div>

        <header className="host-approval-head">
          <span className={`host-approval-badge${header.badgeClass ? ` ${header.badgeClass}` : ""}`} aria-hidden="true">
            <header.Icon size={18} />
          </span>
          <div className="host-approval-titles">
            <div className="host-approval-title-row">
              <h2>{header.title}</h2>
              {queueCount > 1 && <span className="host-approval-queue">+{queueCount - 1}</span>}
            </div>
            <div className="host-approval-sub">
              {header.sub.map((part, idx) => (
                <React.Fragment key={`${part}-${idx}`}>
                  {idx > 0 && <span aria-hidden="true">·</span>}
                  <span>{part}</span>
                </React.Fragment>
              ))}
              {item.kind === "tool" && item.tool && <code>{item.tool}</code>}
              {item.kind === "command" && item.shell && <code>{item.shell}</code>}
            </div>
          </div>
          <div className="host-approval-head-right">
            {remainingSec > 0 && (
              <span className={`host-approval-timer${urgent ? " urgent" : ""}`}>
                {remainingSec}s
              </span>
            )}
            <button
              type="button"
              className="icon-button close-modal"
              aria-label={tr("拒绝")}
              disabled={submitting}
              onClick={() => onRespond("deny")}
            >
              <X size={16} />
            </button>
          </div>
        </header>

        <div className="host-approval-body">
          {item.kind === "command" && item.dir && (
            <div className="host-approval-dir" title={item.dir}>
              <FolderOpen size={14} aria-hidden="true" />
              <code>{item.dir}</code>
            </div>
          )}

          {(permissions.length > 0 || item.from_view) && (
            <div className="host-approval-meta">
              {permissions.map((perm) => {
                const info = permissionMeta[perm];
                const PermIcon = info.icon;
                return (
                  <span key={perm} className="host-approval-chip">
                    <PermIcon size={12} aria-hidden="true" />
                    {tr(info.label)}
                  </span>
                );
              })}
              {item.from_view && (
                <span className="host-approval-chip">{tr("来自插件页面")}</span>
              )}
            </div>
          )}

          <div className="host-approval-code-card">
            <div className="host-approval-code-bar">
              <span className="host-approval-code-label">
                {item.kind === "command" ? `$ ${payload.badge}` : tr("参数")}
              </span>
              {!payload.isEmpty && (
                <button
                  type="button"
                  className="host-approval-copy"
                  onClick={copyPayload}
                >
                  {copied ? <Check size={12} /> : <Copy size={12} />}
                  <span>{copied ? tr("已复制") : tr("复制")}</span>
                </button>
              )}
            </div>
            {payload.isEmpty ? (
              <div className="host-approval-empty">{tr("无参数")}</div>
            ) : (
              <pre className="host-approval-code"><code>{payload.text}</code></pre>
            )}
          </div>

          {item.stdin && (
            <div className="host-approval-code-card">
              <div className="host-approval-code-bar"><span className="host-approval-code-label">stdin</span></div>
              <pre className="host-approval-code"><code>{item.stdin}</code></pre>
            </div>
          )}

          {item.options && (
            <div className="host-approval-code-card">
              <div className="host-approval-code-bar"><span className="host-approval-code-label">{tr("参数")}</span></div>
              <pre className="host-approval-code"><code>{item.options}</code></pre>
            </div>
          )}

          <p className="host-approval-note">
            <ShieldAlert size={14} aria-hidden="true" />
            <span>{modalSecurityNote(item, tr)} {!item.force_ask && <>{tr("始终允许")} · {alwaysTooltip(item, tr)}</>}</span>
          </p>

          {error && (
            <div className="error-message" role="alert">
              {error}
            </div>
          )}
        </div>

        <footer className="host-approval-footer">
          <div className="host-approval-footer-left">
            <button
              ref={denyRef}
              type="button"
              disabled={submitting}
              onClick={() => onRespond("deny")}
            >
              {tr("拒绝")}
            </button>
          </div>
          <div className="host-approval-footer-right">
            {!item.force_ask && (
              <button
                type="button"
                className="host-approval-always"
                title={alwaysTooltip(item, tr)}
                disabled={submitting || !allowReady}
                onClick={() => onRespond("always")}
              >
                {tr("始终允许")}
              </button>
            )}
            <button
              type="button"
              className="primary"
              disabled={submitting || !allowReady}
              onClick={() => onRespond("once")}
            >
              {tr("允许一次")}
            </button>
          </div>
        </footer>
      </section>
    </div>
  );
}

export function HostApprovalOverlay({ connectionKey }) {
  const [queue, setQueue] = useState([]);
  const [submittingId, setSubmittingId] = useState("");
  const [error, setError] = useState("");
  const focusedIdsRef = useRef(new Set());

  useEffect(() => {
    if (!nativeAvailable()) return;
    const context = getClientContext();
    const channels = approvalChannelsForContext(context, runtimeURL);
    if (!channels.length) return;

    const streams = channels.map((channel) => {
      const stream = new EventSource(channel.eventsUrl);
      stream.addEventListener("request", (event) => {
        let payload;
        try {
          payload = JSON.parse(event.data);
        } catch {
          return;
        }
        if (!payload?.id) return;
        setQueue((prev) => upsertApprovalQueue(prev, { ...payload, channel: channel.key, respondPath: channel.respondPath(payload.id) }));
        if (!focusedIdsRef.current.has(payload.id)) {
          focusedIdsRef.current.add(payload.id);
          if (focusedIdsRef.current.size > 64) {
            const first = focusedIdsRef.current.values().next().value;
            if (first) focusedIdsRef.current.delete(first);
          }
          void native("focusWindow").catch(() => {});
        }
      });
      stream.addEventListener("resolved", (event) => {
        let payload;
        try {
          payload = JSON.parse(event.data);
        } catch {
          return;
        }
        if (!payload?.id) return;
        setQueue((prev) => removeApprovalFromQueue(prev, payload.id));
        setSubmittingId((cur) => (cur === payload.id ? "" : cur));
      });
      stream.addEventListener("error", () => {
        // The broker replays its active prompt when the stream reconnects.
        setQueue((prev) => prev.filter((entry) => entry.channel !== channel.key));
      });
      return stream;
    });

    return () => {
      for (const stream of streams) stream.close();
      setQueue([]);
      setSubmittingId("");
      setError("");
    };
  }, [connectionKey]);

  const active = queue[0];
  if (!active) return null;

  const respond = async (scope) => {
    if (submittingId === active.id) return;
    setSubmittingId(active.id);
    setError("");
    try {
      await api(active.respondPath, { scope });
      setQueue((prev) => removeApprovalFromQueue(prev, active.id));
    } catch (err) {
      if (err?.status === 404) {
        setQueue((prev) => removeApprovalFromQueue(prev, active.id));
      } else {
        setError(err?.message || "");
      }
    } finally {
      setSubmittingId("");
    }
  };

  return (
    <HostApprovalModal
      key={active.id}
      item={active}
      queueCount={queue.length}
      submitting={submittingId === active.id}
      error={error}
      onRespond={respond}
    />
  );
}
