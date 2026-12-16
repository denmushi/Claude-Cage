import React, { useRef, useState, useEffect, useMemo, useCallback, forwardRef, useImperativeHandle } from "react";
import { accountNamesHidden, useAccountPrivacy } from "./account-privacy";
import { anonymousDesktop, desktopRowLabel, originalDesktop } from "./account-privacy-state.mjs";
import {
  ChevronDown,
  ChevronRight,
  ChevronUp,
  Monitor,
  Columns2,
  Pencil,
  Power,
  Plus,
  RefreshCw,
  Trash2,
  X,
} from "lucide-react";
import RFB from "../.generated/novnc/core/rfb.js";
import { LoginReturn } from "./login-return";
import { InlineSelect } from "./inline-select";
import { api, native, nativeAvailable } from "./api";
import { AccountIconNumber } from "./agent-icon";
import { BrowserUploads } from "./browser-uploads";
import { ProjectDialog } from "./project-dialog";
import { sendFiles } from "./file-transfer";
import { shareClipboard } from "./shared-clipboard.mjs";
import { commitDesktopText } from "./desktop-text-input.mjs";
import { desktopInputChannel } from "./desktop-input-channel.mjs";
import { installRemoteInput } from "./remote-input";
import { guestKeys } from "./guest-keys.mjs";
import { followDisplaySize, limitDisplayHandshake } from "./remote-display.mjs";
import { clientStorageKey, isRemoteClient, runtimeSocketURL } from "./client-context.mjs";
import { translate, useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";
import {
  activeDesktopPaneID,
  addDesktopBeside,
  canDeleteDesktop,
  desktopClipboardState,
  desktopInstances,
  desktopMergeNoticeTarget,
  desktopTitle as title,
  desktopToolbarStorageKey,
  flatDesktopTooltip,
  hasDefaultDesktop,
  isMultiDesktopMode,
  pasteActiveDesktopPane,
  readDesktopToolbarCollapsed,
  reconcileAccountDesktopPanes,
  removeDesktopPane,
  saveDesktopToolbarCollapsed,
  soleDesktopInstance,
} from "./account-desktop-state.mjs";

const entry = (id) => "/desktop-instances/" + id;
const toolbarKey = (id) => desktopToolbarStorageKey(id, clientStorageKey);
// Focus that lands on a toolbar toggle stays there instead of jumping back
// into the remote display, like focus in the workbench chrome.
const keepsFocus = ".chrome, .desktop-toolbar-toggle";

function DesktopAccountLabel({ account }) {
  return <>
    <Monitor size={20} strokeWidth={1.75} aria-hidden="true">
      {account.number > 0 && <AccountIconNumber number={account.number} y={10} />}
    </Monitor>
    <span className="account-desktop-label">{desktopRowLabel(account)}</span>
  </>;
}

function DesktopRowAction({ label, icon: Icon, disabled, className = "", onClick, ...props }) {
  return (
    <button
      type="button"
      className={`icon-button ${className}`.trim()}
      aria-label={label}
      title={label}
      disabled={disabled}
      onClick={onClick}
      {...props}
    >
      <Icon size={14} />
    </button>
  );
}

function DesktopCreateForm({ catalog, accountID, onAccountChange, disabled, pending, onSubmit, onCancel, flat = false }) {
  const tr = useTranslation();
  return (
    <div
      className={`desktop-create-fields ${flat ? "desktop-create-flat" : ""}`.trim()}
      onKeyDown={(event) => {
        if (event.key === "Escape" && !event.defaultPrevented) {
          event.preventDefault();
          onCancel();
        }
      }}
    >
      <label>
        {tr("所属账号")}
        <InlineSelect inline aria-label={tr("Desktop 所属账号")} value={accountID} onValueChange={onAccountChange}>
          <option value="">{tr("在此实例中登录")}</option>
          {(catalog?.accounts || []).map((a) => (
            <option key={a.id} value={a.id}>{title(a)}</option>
          ))}
        </InlineSelect>
      </label>
      <div className="desktop-create-actions">
        <button type="button" className="primary" disabled={disabled || Boolean(pending)} onClick={onSubmit}>
          {tr("打开 Desktop")}
        </button>
        {flat && (
          <button type="button" className="quiet-button" disabled={Boolean(pending)} onClick={onCancel}>
            {tr("取消")}
          </button>
        )}
      </div>
    </div>
  );
}

export function useAccountDesktops(onShow, onHide, notify, confirm, visible, revision, onDefaultRemoved, preload = false) {
  const hideNames = useAccountPrivacy();
  const tr = useTranslation();
  const [expanded, setExpanded] = useState(false);
  const [catalog, setCatalog] = useState(null);
  const [panes, setPanes] = useState([]);
  const [pending, setPending] = useState("");
  const lock = useRef(false);
  const generation = useRef(0);
  const catalogRef = useRef(catalog);
  catalogRef.current = catalog;
  const panesRef = useRef(panes);
  panesRef.current = panes;
  const visibleRef = useRef(visible);
  visibleRef.current = visible;
  const previousDefaultRedirect = useRef(null);
  const notifyRef = useRef(notify);
  notifyRef.current = notify;
  const onHideRef = useRef(onHide);
  onHideRef.current = onHide;
  const onDefaultRemovedRef = useRef(onDefaultRemoved);
  onDefaultRemovedRef.current = onDefaultRemoved;
  const refresh = useCallback(async (background = false, silent = false) => {
    const g = ++generation.current;
    try {
      const next = await api("/desktop-instances");
      // A newer request owns the rendered list, but the caller may still
      // need this response to focus a specific authorized instance.
      if (g !== generation.current) return next;
      const nextDefaultRedirect = next?.redirects?.default || "";
      if (previousDefaultRedirect.current !== null) {
        const merged = desktopMergeNoticeTarget(previousDefaultRedirect.current, next);
        if (merged) {
          notifyRef.current(translate("默认 Desktop 与 {0} 为同一账号，已合并到该实例。", title(accountNamesHidden() ? anonymousDesktop(merged, translate) : merged)));
        }
      }
      previousDefaultRedirect.current = nextDefaultRedirect;
      setCatalog(next);
      if (Boolean(visibleRef.current) && !panesRef.current.some((pane) => pane.id !== "default") && next?.default_removed) {
        onDefaultRemovedRef.current?.();
        onHideRef.current?.();
      }
      setPanes((old) => reconcileAccountDesktopPanes(old, next, Boolean(visibleRef.current)));
      return next;
    } catch (e) {
      if (g === generation.current && !silent && !(background && e.status === 409)) notifyRef.current(e.message);
    }
  }, []);
  // Guest login and window lifecycle events advance the revision in the
  // normal workbench status response. Idle panes need no extra SSH polling.
  useEffect(() => {
    if (expanded || visible) void refresh(true);
    else if (preload) void refresh(true, true);
  }, [expanded, visible, preload, revision, refresh]);
  const focus = id => requestAnimationFrame(() =>
    document.getElementById("desktop-pane-" + id)?.querySelector("canvas")?.focus());
  async function act(account, action, beside = false, create = false, anchor = null) {
    if (lock.current) return;
    lock.current = true;
    account = originalDesktop(account);
    try {
      if (
        action === "stop" &&
        !(await confirm({
          title: translate("关闭 {0}？", title(hideNames ? anonymousDesktop(account, translate) : account)),
          privateTitle: translate("关闭 {0}？", title(anonymousDesktop(account, translate))),
          body: translate(account.browser_profile ? "关闭前请先保存该账号浏览器和 Desktop 中的工作。" : "请先保存这个 Desktop 中的工作。"),
          confirm: translate("关闭实例"),
          anchor,
        }))
      )
        return;
      setPending(account.id || "create");
      if (create) {
        account = await api("/desktop-instances", {account_id: account.id});
        setPending(account.id);
      }
      if (action === "start" && account.id === "default") {
        setPanes((old) => (beside ? addDesktopBeside(old, account, account) : []));
        onShow();
        focus(account.id);
        return true;
      }
      if (action === "start" && panesRef.current.some(p => p.id === account.id) && account.running && !account.browser_only) {
        onShow(); focus(account.id); return true;
      }
      const showAccount = (old) => {
        if (old.some((pane) => pane.id === account.id)) return old;
        if (!beside) return [account];
        const currentCatalog = catalogRef.current;
        const defaultEntry = hasDefaultDesktop(currentCatalog)
          ? currentCatalog?.instances?.find((item) => item.id === "default") || { id: "default", label: translate("默认 Desktop") }
          : null;
        return addDesktopBeside(old, account, defaultEntry);
      };
      if (action === "start" && beside && account.running && !account.browser_only) {
        setPanes(showAccount);
        onShow();
        focus(account.id);
        return true;
      }
      if (action !== "focus") {
        let job = await api(entry(account.id) + "/" + action, {});
        while (job.running) {
          await new Promise((resolve) => setTimeout(resolve, 500));
          job = await api("/agent/jobs/" + job.id);
        }
        if (job.error || job.canceled) throw new Error(translate(job.error || "操作已取消"));
      }
      if (action !== "stop") {
        setPanes(showAccount);
        onShow();
      } else {
        const closingOnly = panesRef.current.length === 1 && panesRef.current[0].id === account.id;
        setPanes((old) => removeDesktopPane(old, account.id));
        if (closingOnly) onHide();
      }
      await refresh();
      if (action !== "stop") focus(account.id);
      return true;
    } catch (e) {
      notify(e.message);
    } finally {
      lock.current = false;
      setPending("");
    }
  }
  async function rename(account, label) {
    const updated = await api(entry(account.id) + "/metadata", { label });
    setPanes((old) => old.map((pane) => pane.id === account.id ? { ...pane, label: updated.label } : pane));
    await refresh();
    return updated;
  }
  async function restoreDefault() {
    if (lock.current) return;
    await confirm({
      title: translate("恢复默认 Desktop"),
      body: translate("旧默认 Desktop 的本机应用资料会归档。恢复后可在电脑上重新登录，再从手机打开默认 Desktop。"),
      confirm: translate("恢复默认 Desktop"),
      submit: async () => {
        if (lock.current) throw new Error(translate("另一个操作仍在进行，请稍候"));
        lock.current = true;
        setPending("restore-default");
        try {
          await api("/desktop-instances/restore-default", {confirm:true});
          await refresh();
        } finally {
          lock.current = false;
          setPending("");
        }
      },
    });
  }
  async function remove(account, anchor = null) {
    if (lock.current) return false;
    const confirmed = await confirm({
      title: translate("删除 {0}？", title(hideNames ? anonymousDesktop(account, translate) : account)),
      privateTitle: translate("删除 {0}？", title(anonymousDesktop(account, translate))),
      body: account.browser_profile
        ? translate("删除会关闭此实例并清除 Desktop 资料。账号浏览器的登录和网站数据会保留。")
        : account.running
        ? translate("删除会先关闭此 Desktop 实例，并清除该实例在环境内的本地应用数据与登录状态。不会删除 Claude 账号或 Claude Code 会话历史。")
        : translate("删除会移除此 Desktop 实例，并清除该实例在环境内的本地应用数据与登录状态。不会删除 Claude 账号或 Claude Code 会话历史。"),
      confirm: translate("删除实例"),
      pendingLabel: translate("正在删除…"),
      danger: true,
      anchor,
      submit: async () => {
        if (lock.current) throw new Error(translate("另一个操作仍在进行，请稍候"));
        lock.current = true;
        setPending(account.id);
        try {
          await api(entry(account.id), undefined, "DELETE");
          saveDesktopToolbarCollapsed(toolbarKey(account.id), false);
          if (account.id === "default") {
            const hasOtherPanes = panesRef.current.some((pane) => pane.id !== "default");
            setPanes((old) => removeDesktopPane(old, "default"));
            onDefaultRemovedRef.current?.();
            if (Boolean(visibleRef.current) && !hasOtherPanes) onHideRef.current?.();
          } else {
            const closingOnly = panesRef.current.length === 1 && panesRef.current[0].id === account.id;
            setPanes((old) => removeDesktopPane(old, account.id));
            if (closingOnly) onHideRef.current?.();
          }
          await refresh();
        } finally {
          lock.current = false;
          setPending("");
        }
      },
    });
    return Boolean(confirmed);
  }
  // Project only the view. Account IDs and the controller's stored names are
  // used for actions and are never replaced by a placeholder in the registry.
  const visibleCatalog = useMemo(() => !hideNames || !catalog ? catalog : {
    ...catalog, accounts: catalog.accounts?.map(item => anonymousDesktop(item, tr)), instances: catalog.instances?.map(item => anonymousDesktop(item, tr)),
  }, [catalog, hideNames, tr]);
  const visiblePanes = useMemo(() => hideNames ? panes.map(item => anonymousDesktop(item, tr)) : panes, [panes, hideNames, tr]);
  return {
    expanded,
    catalog: visibleCatalog,
    panes: visiblePanes,
    pending,
    act,
    rename,
    restoreDefault,
    remove,
    refresh,
    hidePane: (id) => setPanes((old) => removeDesktopPane(old, id)),
    clear: () => setPanes([]),
    expand: () => setExpanded(true),
    toggle: () => {
      setExpanded(!expanded);
    },
  };
}

export function DesktopList({ model, disabled, selected, defaultRunning = false, onDefault, onDefaultStop, onRename }) {
  const tr = useTranslation();
  const { catalog, expanded, panes, pending } = model;
  const [creating, setCreating] = useState(false);
  const [accountID, setAccountID] = useState("");
  const instances = desktopInstances(catalog);
  const multiMode = isMultiDesktopMode(catalog);
  const showDefault = hasDefaultDesktop(catalog);
  const showDelete = canDeleteDesktop(catalog);
  const canCreate = catalog ? Boolean(catalog.supported && Array.isArray(catalog.instances)) : true;
  const original = instances.find((a) => a.id === "default");
  const defaultEntry = original || { id: "default", label: tr("默认 Desktop") };
  const isDefaultRunning = Boolean(defaultEntry.running || defaultRunning);
  const defaultSelected = selected && (!panes.length || panes.some((p) => p.id === "default"));
  const showDefaultBeside = Boolean(catalog?.supported && panes.length > 0 && !panes.some((p) => p.id === "default"));
  const hasDefaultActions = showDefaultBeside || (isDefaultRunning && Boolean(onDefaultStop)) || (Boolean(catalog?.supported) && (Boolean(onRename) || showDelete));
  const otherInstances = catalog?.supported ? instances.filter((a) => a.id !== "default") : [];
  useEffect(() => {
    setCreating(false);
    setAccountID("");
  }, [multiMode]);
  const focusRowActions = (event) => {
    event.preventDefault();
    event.currentTarget.focus();
    event.currentTarget.parentElement?.querySelector(".terminal-row-actions button:not(:disabled)")?.focus();
  };
  const toggleCreate = () => {
    const next = !creating;
    setCreating(next);
    if (next) void model.refresh(true);
  };
  const cancelCreate = () => {
    setCreating(false);
    setAccountID("");
  };
  const restoreButton = !showDefault && !isRemoteClient() && (
    <button type="button" className="quiet-button" disabled={disabled || Boolean(pending)}
      onClick={() => model.restoreDefault()}>
      {tr("恢复默认 Desktop")}
    </button>
  );
  const choose = async () => {
    if (await model.act({ id: accountID }, "start", false, true)) {
      setCreating(false);
      setAccountID("");
      model.expand();
    }
  };
  if (!multiMode) {
    const sole = soleDesktopInstance(catalog);
    const isDefaultSole = !sole || sole.id === "default";
    const isSoleRunning = isDefaultSole ? isDefaultRunning : Boolean(sole.running);
    const isSolePending = Boolean(pending && (pending === (sole?.id || "default") || pending === "create"));
    const flatSelected = Boolean(selected);
    const hasCustomDefault = Boolean(
      isDefaultSole &&
        sole &&
        (sole.number > 0 || (sole.label && sole.label !== tr("默认 Desktop") && sole.label !== "默认 Desktop")),
    );
    const showStop = isSoleRunning && (isDefaultSole ? Boolean(onDefaultStop) : true);
    const openSole = () => {
      setCreating(false);
      if (isDefaultSole) onDefault();
      else void model.act(sole, "start");
    };
    const stopSole = (event) => {
      if (isDefaultSole) onDefaultStop(hasCustomDefault ? sole : null, event.currentTarget);
      else void model.act(sole, "stop", false, false, event.currentTarget);
    };
    return (
      <div className="account-desktop-nav">
        <div className={`account-desktop-row ${flatSelected ? "active" : ""}`}>
          <button
            type="button"
            className="sidebar-link"
            title={flatDesktopTooltip(sole, tr("默认 Desktop"))}
            aria-current={flatSelected ? "page" : undefined}
            disabled={Boolean(pending) || disabled}
            onClick={openSole}
            onContextMenu={focusRowActions}
            onKeyDown={(event) => {
              if (event.key === "F10" && event.shiftKey) focusRowActions(event);
            }}
          >
            <Monitor size={17} />
            Claude Desktop
            {isSolePending || isSoleRunning ? (
              <span className="account-desktop-status" aria-hidden="true">
                {isSolePending ? "…" : "●"}
              </span>
            ) : null}
          </button>
          {(showStop || canCreate) && (
            <div className="terminal-row-actions" role="group" aria-label={tr("{0} 的操作", "Claude Desktop")}>
              {showStop && (
                <DesktopRowAction
                  label={tr("关闭应用")}
                  icon={Power}
                  disabled={Boolean(pending) || disabled}
                  onClick={stopSole}
                />
              )}
              {canCreate && (
                <DesktopRowAction
                  label={tr("新建 Desktop")}
                  icon={Plus}
                  aria-expanded={creating}
                  disabled={Boolean(pending) || disabled}
                  onClick={toggleCreate}
                />
              )}
            </div>
          )}
        </div>
        {creating && canCreate && restoreButton}
        {creating && canCreate && (
          <DesktopCreateForm
            catalog={catalog}
            accountID={accountID}
            onAccountChange={setAccountID}
            disabled={disabled}
            pending={pending}
            onSubmit={choose}
            onCancel={cancelCreate}
            flat
          />
        )}
      </div>
    );
  }
  const anyChildActive =
    (showDefault && defaultSelected) ||
    otherInstances.some((a) => selected && panes.some((p) => p.id === a.id));
  const headerSelected = selected && (!expanded || !anyChildActive);
  return (
    <div className="account-desktop-nav">
      <button
        type="button"
        className={`sidebar-link ${headerSelected ? "selected" : ""}`.trim()}
        aria-expanded={expanded}
        onClick={model.toggle}
      >
        <Monitor size={17} />
        Claude Desktop{" "}
        {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
      </button>
      {expanded && (
        <div className="account-desktop-list">
          {showDefault && (
            <div className={`account-desktop-row ${defaultSelected ? "active" : ""}`}>
              <button
                type="button"
                className="sidebar-link"
                title={title(defaultEntry)}
                aria-pressed={defaultSelected}
                disabled={Boolean(pending) || disabled}
                onClick={onDefault}
                onContextMenu={focusRowActions}
                onKeyDown={(event) => {
                  if (event.key === "F10" && event.shiftKey) focusRowActions(event);
                }}
              >
                <DesktopAccountLabel account={defaultEntry} />
                {pending === "default" || isDefaultRunning ? <span className="account-desktop-status" aria-hidden="true">{pending === "default" ? "…" : "●"}</span> : null}
              </button>
              {hasDefaultActions && (
                <div className="terminal-row-actions" role="group" aria-label={tr("{0} 的操作", title(defaultEntry))}>
                  {showDefaultBeside && (
                    <DesktopRowAction
                      label={tr("并排打开")}
                      icon={Columns2}
                      disabled={Boolean(pending) || disabled}
                      onClick={() => model.act(defaultEntry, "start", true)}
                    />
                  )}
                  {isDefaultRunning && onDefaultStop && (
                    <DesktopRowAction
                      label={tr("关闭")}
                      icon={Power}
                      disabled={Boolean(pending) || disabled}
                      onClick={(event) => onDefaultStop(defaultEntry, event.currentTarget)}
                    />
                  )}
                  {catalog?.supported && onRename && (
                    <DesktopRowAction
                      label={tr("重命名")}
                      icon={Pencil}
                      disabled={Boolean(pending) || disabled}
                      onClick={() => onRename(defaultEntry)}
                    />
                  )}
                  {showDelete && (
                    <DesktopRowAction
                      label={tr("删除")}
                      icon={Trash2}
                      className="desktop-delete-action"
                      disabled={Boolean(pending) || disabled}
                      onClick={(event) => model.remove({ ...defaultEntry, running: isDefaultRunning }, event.currentTarget)}
                    />
                  )}
                </div>
              )}
            </div>
          )}
          {otherInstances.map((a) => {
              const active = selected && panes.some((p) => p.id === a.id);
              const showBeside = (panes.length > 0 || showDefault) && !panes.some((p) => p.id === a.id);
              const hasRowActions = showBeside || a.running || Boolean(onRename) || showDelete;
              return (
                <div className={`account-desktop-row ${active ? "active" : ""}`} key={a.id}>
                  <button
                    type="button"
                    title={title(a) + (a.running ? " " + tr("· 运行中") : " " + tr("· 未启动"))}
                    aria-label={title(a) + (pending === a.id ? " " + tr("· 处理中") : a.running ? " " + tr("· 运行中") : " " + tr("· 未启动"))}
                    aria-pressed={active}
                    className="sidebar-link"
                    disabled={Boolean(pending) || disabled}
                    onClick={() => model.act(a, "start")}
                    onContextMenu={focusRowActions}
                    onKeyDown={(event) => {
                      if (event.key === "F10" && event.shiftKey) focusRowActions(event);
                    }}
                  >
                    <DesktopAccountLabel account={a} />
                    {pending === a.id || a.running ? <span className="account-desktop-status" aria-hidden="true">{pending === a.id ? "…" : "●"}</span> : null}
                  </button>
                  {hasRowActions && (
                    <div className="terminal-row-actions" role="group" aria-label={tr("{0} 的操作", title(a))}>
                      {showBeside && (
                        <DesktopRowAction
                          label={tr("并排打开")}
                          icon={Columns2}
                          disabled={Boolean(pending) || disabled}
                          onClick={() => model.act(a, "start", true)}
                        />
                      )}
                      {a.running && (
                        <DesktopRowAction
                          label={tr("关闭")}
                          icon={Power}
                          disabled={Boolean(pending) || disabled}
                          onClick={(event) => model.act(a, "stop", false, false, event.currentTarget)}
                        />
                      )}
                      {onRename && (
                        <DesktopRowAction
                          label={tr("重命名")}
                          icon={Pencil}
                          disabled={Boolean(pending) || disabled}
                          onClick={() => onRename(a)}
                        />
                      )}
                      {showDelete && (
                        <DesktopRowAction
                          label={tr("删除")}
                          icon={Trash2}
                          className="desktop-delete-action"
                          disabled={Boolean(pending) || disabled}
                          onClick={(event) => model.remove(a, event.currentTarget)}
                        />
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          {canCreate && (
            <div className="desktop-create">
              <button
                type="button"
                className="sidebar-link"
                disabled={disabled || Boolean(pending)}
                aria-expanded={creating}
                onClick={toggleCreate}
              >
                <Plus size={16} />
                {tr("新建 Desktop")}
              </button>
              {creating && restoreButton}
              {creating && (
                <DesktopCreateForm
                  catalog={catalog}
                  accountID={accountID}
                  onAccountChange={setAccountID}
                  disabled={disabled}
                  pending={pending}
                  onSubmit={choose}
                  onCancel={cancelCreate}
                />
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

// DesktopPane shows one Desktop instance's display. A plugin's desktop
// application uses it too, with its own address and labels.
export function DesktopPane({
  account,
  claudeDesktop = false,
  path: instancePath = entry(account.id),
  heading,
  headerActions,
  showHeader = true,
  toolbarCollapsible = false,
  inputLabel = "Claude Desktop 输入",
  closeLabel = "关闭实例",
  ready = true,
  visible,
  windowVisible = true,
  focused,
  onFocus,
  keyboard,
  systemClipboard = true,
  onStatus,
  onFallback,
  onControl,
  onExitSplit,
  close,
  busy,
}) {
  const tr = useTranslation();
  const box = useRef(null);
  const rfb = useRef(null);
  const input = useRef(null);
  const clipboardRef = useRef(null);
  const clipboardReady = useRef(false);
  const screenVisible = visible && windowVisible;
  const clipboardState = desktopClipboardState({
    ready,
    focused,
    visible,
    windowVisible,
    native: nativeAvailable(),
  });
  const clipboardVisibleRef = useRef(clipboardState.pollingVisible);
  clipboardVisibleRef.current = clipboardState.pollingVisible;
  const current = useRef({ visible: screenVisible && focused, keyboard, systemClipboard, onStatus, onFallback });
  current.current = { visible: screenVisible && focused, keyboard, systemClipboard, onStatus, onFallback };
  const [message, setMessage] = useState("");
  const [sizeError, setSizeError] = useState(false);
  const [connected, setConnected] = useState(false);
  const [attempt, retry] = useState(0);
  const failures = useRef(0);
  const sizingRef = useRef(null);
  const canCollapse = Boolean(showHeader && toolbarCollapsible);
  const [toolbarCollapsed, setToolbarCollapsed] = useState(() => readDesktopToolbarCollapsed(toolbarKey(account.id)));
  const collapsed = canCollapse && toolbarCollapsed;
  const collapseButton = useRef(null);
  const restoreButton = useRef(null);
  const toggleFocus = useRef(false);
  const setCollapsed = (next) => {
    // Move focus to the opposite toggle only when it was on the one pressed,
    // so a pointer click does not pull focus out of the remote display.
    toggleFocus.current = Boolean(document.activeElement?.closest(".desktop-toolbar-toggle"));
    setToolbarCollapsed(next);
    saveDesktopToolbarCollapsed(toolbarKey(account.id), next);
  };
  useEffect(() => {
    if (!toggleFocus.current) return;
    toggleFocus.current = false;
    (collapsed ? restoreButton : collapseButton).current?.focus();
  }, [collapsed]);
  useEffect(() => {
    if (!focused) input.current?.deactivate();
  }, [focused]);
  useEffect(() => {
    if (focused && screenVisible && connected) {
      const timer = setTimeout(() => {
        if (!document.activeElement?.closest(keepsFocus)) rfb.current?.focus();
      }, 80);
      return () => clearTimeout(timer);
    }
  }, [focused, screenVisible, connected]);
  useEffect(() => {
    if (!clipboardState.connected) return;
    clipboardReady.current = false;
    const clipboard = shareClipboard({
      connect: () => new WebSocket(runtimeSocketURL(instancePath + "/clipboard")),
      native,
      onStatus: (text) => current.current.onStatus?.(text),
      setActive: (active) => { clipboardReady.current = Boolean(active); },
      isVisible: () => clipboardVisibleRef.current,
    });
    clipboardRef.current = clipboard;
    return () => {
      clipboardReady.current = false;
      clipboardRef.current = null;
      clipboard.dispose();
    };
  }, [account.id, account.generation, clipboardState.connected, instancePath]);
  useEffect(() => {
    clipboardRef.current?.setVisible(clipboardState.pollingVisible);
  }, [clipboardState.pollingVisible]);
  useEffect(() => {
    onControl(account.id, {
      focus: () => rfb.current?.focus(),
      edit: (action) => (input.current?.focused() ? input.current.edit(action) : false),
      pasteText: (text) => Boolean(input.current?.paste(text)),
    });
    return () => onControl(account.id, null);
  }, [account.id, onControl]);
  useEffect(() => {
    if (!screenVisible) return;
    const container = box.current;
    if (!container) return;
    let live = true,
      client,
      keys,
      channel,
      sizing,
      clearHandshake,
      reconnectTimer;
    const valid = () => live && current.current.visible;
    setConnected(false);
    setMessage("正在连接…");
    setSizeError(false);
    const path = instancePath;
    const scheduleRetry = (text) => {
      if (!live) return;
      setConnected(false);
      setMessage(text);
      clearTimeout(reconnectTimer);
      reconnectTimer = setTimeout(
        () => retry((v) => v + 1),
        Math.min(1000 * 2 ** failures.current++, 5000),
      );
    };
    const stopSizing = () => {
      sizing?.dispose();
      sizing = undefined;
      sizingRef.current = null;
    };
    const credentials = new AbortController();
    api(path + "/vnc-credentials", undefined, "GET", {}, { signal: credentials.signal })
      .then(({ password, native_input, display_scale, dynamic_scale }) => {
        if (!live) return;
        client = new RFB(container, runtimeSocketURL(path + "/vnc"), {
          credentials: { password },
        });
        clearHandshake = limitDisplayHandshake(client);
        rfb.current = client;
        keys = guestKeys(client.sendKey.bind(client));
        client.sendKey = keys.sendKey;
        client.scaleViewport = true;
        client.background = "var(--paper)";
        // The workbench sizes the display in screen pixels and sets its density;
        // noVNC's own request would use CSS pixels at 96 DPI.
        client.resizeSession = false;
        client.focusOnClick = true;
        client.qualityLevel = 8;
        client.compressionLevel = 2;
        client.addEventListener("firstframe", () => {
          if (!live) return;
          failures.current = 0;
          setConnected(true);
          setMessage("");
        });
        client.addEventListener("connect", () => {
          if (!live) return;
          setMessage("正在连接画面");
          stopSizing();
          // A session started by an earlier version keeps 96 DPI and reports
          // display_scale 1: its pane is sized in CSS pixels as before.
          sizing = followDisplaySize({
            client, container, desktop: true, density: display_scale ?? 1, follow: dynamic_scale === true,
            resize: (size) => api(path + "/resize", size),
            onError: () => { if (live) setSizeError(true); },
            onSuccess: () => { if (live) setSizeError(false); },
          });
          sizingRef.current = sizing;
          input.current?.dispose();
          channel?.dispose();
          const connection = desktopInputChannel(() => new WebSocket(runtimeSocketURL(path + "/input")));
          channel = connection;
          const request = async (value) => {
            if (value.mode !== "cancel" && !valid()) throw new Error("输入实例已切换，请重新点击输入框");
            const result = await connection.request(value);
            if (value.mode !== "cancel" && !valid()) throw new Error("输入实例已切换，请重新点击输入框");
            return result;
          };
          input.current = installRemoteInput(
            {
              events: client,
              setKeyboardTarget: (target) => client.cageSetKeyboardTarget(target),
              sendKey: (...key) => client.sendKey(...key),
              focus: () => client.focus(),
              pasteText: (text) => client.cagePasteText(text),
              runKeyAction: (action) => client.cageRunInput(action),
            },
            container,
            {
              claudeDesktop,
              systemClipboard: () => current.current.systemClipboard,
              clipboardActive: () => clipboardReady.current,
              syncClipboard: async () => {
                const clipboard = clipboardRef.current;
                if (!clipboard || !clipboardReady.current) throw new Error("剪贴板连接尚未就绪");
                await clipboard.sync();
                if (!valid() || clipboard !== clipboardRef.current) throw new Error("粘贴实例已切换");
              },
              caretRect: native_input ? (session) => request({ mode: "status", session }) : undefined,
              insertComposition: native_input
                ? (_id, value) => client.cageRunInput(async () => {
                    const result = await request(value);
                    if (value.mode !== "cancel" && !result.available) {
                      throw new Error("输入位置已失去焦点，请重新点击输入框");
                    }
                    return result;
                  }, value)
                : undefined,
              insertText: (text, { committed = false } = {}) => {
                // A confirmed batch may finish after another pane gains focus.
                // Both transports here belong to this account and connection.
                const targetValid = committed ? () => live : valid;
                if (!native_input) return client.cagePasteContent(Promise.resolve({ text }), undefined, targetValid);
                return client.cageRunInput(async () => {
                  if (!targetValid()) throw new Error("输入实例已切换，请重新点击输入框");
                  const state = await connection.request({ mode: "status" });
                  return commitDesktopText(connection.request, state, text, targetValid);
                });
              },
              pasteContent: (content) => client.cagePasteContent(
                content,
                (payload) => {
                  if (!valid()) throw new Error("输入目标已切换，请重新传递文件");
                  if (payload.files || payload.fileSelection) {
                    return sendFiles(payload, "desktop", undefined, {
                      valid,
                      desktop: account.id,
                    });
                  }
                  throw new Error("请从本机复制图片后，在此实例按粘贴快捷键，或以文件方式拖入图片");
                },
                valid,
              ),
              inputLabel,
              tabId: () => `desktop:${account.id}`,
              mode: () => current.current.keyboard,
              isActive: valid,
              onStatus: (text) => current.current.onStatus?.(text),
              onFallback: (...args) => current.current.onFallback?.(...args),
            },
          );
          if (valid() && !document.activeElement?.closest(keepsFocus)) {
            client.focus();
          }
        });
        client.addEventListener("disconnect", () => {
          if (!live) return;
          keys?.stop();
          stopSizing();
          input.current?.dispose();
          input.current = null;
          channel?.dispose();
          channel = undefined;
          scheduleRetry("画面已断开");
        });
        client.addEventListener("securityfailure", () => {
          scheduleRetry("画面连接校验失败");
        });
      })
      .catch((e) => {
        scheduleRetry(e.message || "画面连接失败");
      });
    return () => {
      live = false;
      credentials.abort();
      clearTimeout(reconnectTimer);
      stopSizing();
      input.current?.dispose();
      input.current = null;
      channel?.dispose();
      keys?.stop();
      rfb.current = null;
      clearHandshake?.();
      client?.disconnect();
    };
  }, [account.id, account.generation, screenVisible, attempt, instancePath, claudeDesktop]);
  return (
    <section
      className={`account-desktop-pane ${collapsed ? "desktop-toolbar-collapsed" : ""}`.trim()}
      id={"desktop-pane-" + account.id}
      aria-label={title(account)}
      data-focused={focused}
      onPointerDownCapture={onFocus}
      onFocusCapture={onFocus}
    >
      {showHeader && !collapsed && (
        <header className={[headerActions && "account-browser-header", canCollapse && "desktop-toolbar-collapsible"].filter(Boolean).join(" ") || undefined}>
          <strong className="account-desktop-title" title={title(account)}>
            {heading ?? <DesktopAccountLabel account={account} />}
          </strong>
          {headerActions}
          {onExitSplit && (
            <DesktopRowAction
              label={tr("退出分屏")}
              icon={X}
              disabled={busy}
              onClick={onExitSplit}
            />
          )}
          <button disabled={busy} onClick={close}>
            {tr(closeLabel)}
          </button>
          {canCollapse && (
            <button
              type="button"
              ref={collapseButton}
              className="icon-button desktop-toolbar-toggle"
              aria-label={tr("收起 {0} 的工具栏", title(account))}
              title={tr("收起 {0} 的工具栏", title(account))}
              aria-expanded="true"
              onClick={() => setCollapsed(true)}
            >
              <ChevronUp size={16} aria-hidden="true" />
            </button>
          )}
        </header>
      )}
      {/* The screen keeps its place among the children so collapsing never
          remounts it: the remote session stays connected. */}
      <div className="account-desktop-screen" ref={box} />
      {collapsed && (
        <div className="desktop-toolbar-rail">
          <button
            type="button"
            ref={restoreButton}
            className="icon-button desktop-toolbar-toggle"
            aria-label={tr("展开 {0} 的工具栏", title(account))}
            title={tr("展开 {0} 的工具栏", title(account))}
            aria-expanded="false"
            onClick={() => setCollapsed(false)}
          >
            <ChevronDown size={16} aria-hidden="true" />
          </button>
        </div>
      )}
      {sizeError && !message && (
        <div className="account-desktop-message" role="alert">
          {tr("画面尺寸未能同步，显示比例可能不准确。")}{" "}
          <button onClick={() => sizingRef.current?.retry()}>{tr("重试调整")}</button>
        </div>
      )}
      {message && (
        <div className="account-desktop-message" role="status">
          {localizeBackendMessage(message, tr)}{" "}
          {message !== "正在连接…" && (
            <button onClick={() => retry(attempt + 1)}>{tr("重新连接")}</button>
          )}
        </div>
      )}
    </section>
  );
}

export const DesktopPanes = forwardRef(function DesktopPanes(
  {
    model,
    ready = true,
    visible,
    windowVisible = true,
    keyboard,
    systemClipboard = true,
    uploads = [],
    status,
    onProjectOpened,
    onStatus,
    onFallback,
    onDetails,
    proxySources = [],
    authorizeAccount,
    enrollmentID,
    enrollmentAccountID,
    loginBrowsers,
    cancelLogin,
    renderDefault,
    defaultControl,
    onActivePane,
  },
  ref,
) {
  const tr = useTranslation();
  const [focusedID, setFocusedID] = useState("");
  const [closedChooser, setClosedChooser] = useState("");
  const [defaultToolbarCollapsed, setDefaultToolbarCollapsed] = useState(() => readDesktopToolbarCollapsed(toolbarKey("default")));
  const defaultCollapseButton = useRef(null);
  const defaultRestoreButton = useRef(null);
  const defaultToggleFocus = useRef(false);
  const desktopUpdating = Boolean(status?.job?.running && status.job.kind === "claude-desktop-update");
  const controls = useRef(new Map());
  const setControl = useCallback((id, control) => {
    if (control) controls.current.set(id, control);
    else controls.current.delete(id);
  }, []);
  const defaultEntry = model.catalog?.instances?.find((item) => item.id === "default") || { id: "default", label: tr("默认 Desktop") };
  const panes = model.panes.length ? model.panes : [defaultEntry];
  const hasDefaultPane = panes.some((pane) => pane.id === "default");
  const showDefaultHeader = panes.length > 1;
  const defaultCollapsed = showDefaultHeader && defaultToolbarCollapsed;
  const setDefaultCollapsed = (next) => {
    defaultToggleFocus.current = Boolean(document.activeElement?.closest(".desktop-toolbar-toggle"));
    setDefaultToolbarCollapsed(next);
    saveDesktopToolbarCollapsed(toolbarKey("default"), next);
  };
  useEffect(() => {
    if (!defaultToggleFocus.current) return;
    defaultToggleFocus.current = false;
    (defaultCollapsed ? defaultRestoreButton : defaultCollapseButton).current?.focus();
  }, [defaultCollapsed]);
  const activePaneID = activeDesktopPaneID(panes, focusedID);
  useEffect(() => onActivePane?.(activePaneID), [activePaneID, onActivePane]);
  useImperativeHandle(
    ref,
    () => ({
      edit: (action) => {
        const target = activePaneID === "default" ? defaultControl?.current : controls.current.get(activePaneID);
        return target?.edit(action) || false;
      },
      pasteText: (text) => pasteActiveDesktopPane({
        activePaneID,
        defaultControl: defaultControl?.current,
        controls: controls.current,
        text,
        onUnavailable: () => onStatus?.(tr("粘贴连接未就绪，请重新连接画面后重试")),
      }),
    }),
    [activePaneID, defaultControl, onStatus, tr],
  );
  const paneIDs = new Set(model.panes.filter((pane) => pane.id !== "default").map((pane) => pane.id));
  const paneUploads = uploads.filter((item) => item.desktop && paneIDs.has(item.desktop));
  const directoryRequest = paneUploads.find((item) => item.directory && item.id !== closedChooser);
  return (
    <div className="account-desktop-shell">
      {desktopUpdating && !hasDefaultPane && (
        <div className="desktop-progress" role="status">
          <RefreshCw size={16} className="spin" />
          {localizeBackendMessage(status.job.message, tr)}
          {onDetails && (
            <button className="text-button" onClick={onDetails}>
              {tr("查看进度")}
            </button>
          )}
        </div>
      )}
      <div className="account-desktop-panes">
        {!nativeAvailable() && <BrowserUploads requests={paneUploads} onStatus={onStatus} />}
        {directoryRequest && status && (
          <ProjectDialog
            key={directoryRequest.id}
            status={status}
            activate={false}
            onClose={() => {
              setClosedChooser(directoryRequest.id);
              void api("/input/files/cancel", {
                target: "desktop",
                id: directoryRequest.id,
                desktop: directoryRequest.desktop,
              }).catch((e) => onStatus?.(e.message));
            }}
            onOpened={async (workspace) => {
              await api("/input/files/directory", {
                target: "desktop",
                id: directoryRequest.id,
                desktop: directoryRequest.desktop,
                workspace,
              });
              setClosedChooser(directoryRequest.id);
              await onProjectOpened?.(workspace);
            }}
          />
        )}
        {panes.map((a) => {
          if (a.id === "default") {
            return (
              <section
                key={a.id}
                id="desktop-pane-default"
                className={`account-desktop-pane split-default-pane ${defaultCollapsed ? "desktop-toolbar-collapsed" : ""}`.trim()}
                aria-label={title(a)}
                data-focused={activePaneID === a.id}
                onPointerDownCapture={() => setFocusedID(a.id)}
                onFocusCapture={() => setFocusedID(a.id)}
              >
                {showDefaultHeader && !defaultCollapsed && (
                  <header className="split-default-header desktop-toolbar-collapsible">
                    <strong className="account-desktop-title" title={title(a)}>
                      <DesktopAccountLabel account={a} />
                    </strong>
                    <DesktopRowAction
                      label={tr("退出分屏")}
                      icon={X}
                      onClick={() => model.hidePane(a.id)}
                    />
                    <button
                      type="button"
                      ref={defaultCollapseButton}
                      className="icon-button desktop-toolbar-toggle"
                      aria-label={tr("收起 {0} 的工具栏", title(a))}
                      title={tr("收起 {0} 的工具栏", title(a))}
                      aria-expanded="true"
                      onClick={() => setDefaultCollapsed(true)}
                    >
                      <ChevronUp size={16} aria-hidden="true" />
                    </button>
                  </header>
                )}
                {renderDefault?.(activePaneID === a.id)}
                {showDefaultHeader && defaultCollapsed && (
                  <div className="desktop-toolbar-rail">
                    <button
                      type="button"
                      ref={defaultRestoreButton}
                      className="icon-button desktop-toolbar-toggle"
                      aria-label={tr("展开 {0} 的工具栏", title(a))}
                      title={tr("展开 {0} 的工具栏", title(a))}
                      aria-expanded="false"
                      onClick={() => setDefaultCollapsed(false)}
                    >
                      <ChevronDown size={16} aria-hidden="true" />
                    </button>
                  </div>
                )}
              </section>
            );
          }
          const node = a.proxy_node_id && proxySources.flatMap(source => source.nodes).find(item => item.id === a.proxy_node_id);
          const route = a.proxy_node_id ? node?.name || tr("已绑定节点不可用") : tr("跟随环境出口");
          const blocked = Boolean(a.proxy_node_id && (!node || node.blocked_reason || node.relay_required));
          const run = Boolean(model.pending) || !ready || desktopUpdating;
          const enrolling = enrollmentID && enrollmentAccountID === a.account_id;
          const authorizing = enrolling || loginBrowsers.includes(a.id);
          const cancelEnrollment = () => cancelLogin().catch(error => onStatus(error.message));
          return <DesktopPane
            key={a.id}
            account={a}
            heading={a.browser_profile && <span className="account-browser-heading">
              <DesktopAccountLabel account={a} />
              <small title={route}>{tr("账号出口")} · {route}{node?.blocked_reason || node?.relay_required ? " · " + tr("已绑定节点不可用") : ""}</small>
            </span> || undefined}
            headerActions={a.browser_profile && <span className="account-browser-actions">
              <button disabled={run} onClick={() => model.act(a, "browser")}
                title={tr("打开账号浏览器")}>{tr("浏览器")}</button>
              <button disabled={run || blocked} onClick={() => model.act(a, "browser-ip")}
                title="IP.SB">{tr("查询出口 IP")}</button>
              <button disabled={run || blocked} onClick={() => model.act(a, "browser-claude")}>claude.ai</button>
              {!a.account_bound && <button disabled={run || blocked || Boolean(enrollmentID) || authorizing}
                onClick={() => authorizeAccount(a.account_id, undefined, true).catch(error => onStatus(error.message))}>{tr("授权 Code")}</button>}
              {a.browser_only && <button disabled={run || blocked || Boolean(enrollmentID) || authorizing}
                onClick={() => model.act(a, "start")}>{tr("打开 Desktop")}</button>}
              {authorizing && <LoginReturn onCancelLogin={enrolling && !run ? cancelEnrollment : undefined} />}
              {authorizing && <button disabled={run || blocked}
                onClick={() => model.act(a, "browser-resume")}>{tr("返回 Code 授权页")}</button>}
              {enrolling && <button disabled={run} onClick={cancelEnrollment}>{tr("取消授权")}</button>}
            </span> || undefined}
            toolbarCollapsible={a.number > 0}
            claudeDesktop={!a.browser_only}
            ready={ready && !(desktopUpdating && !a.browser_only)}
            visible={visible}
            windowVisible={windowVisible}
            focused={activePaneID === a.id}
            onFocus={() => setFocusedID(a.id)}
            keyboard={keyboard}
            systemClipboard={systemClipboard}
            onStatus={onStatus}
            onFallback={onFallback}
            onControl={setControl}
            onExitSplit={panes.length > 1 ? () => model.hidePane(a.id) : undefined}
            busy={Boolean(model.pending) || desktopUpdating}
            close={() => model.act(a, "stop")}
          />;
        })}
      </div>
    </div>
  );
});
