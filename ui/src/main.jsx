import { TerminalSplitView } from "./terminal-split-view";
import { rememberDragRelease, reorderedTap } from "./reordered-tap.mjs";
import { adjacentTerminal, containsPane, resizeTerminalSplit, splitTerminal } from "./terminal-splits.mjs";
import { canPlaceTerminalSplit, terminalLayoutScope } from "./workspace-layout-state.mjs";
import { savedLayoutTab, useWorkspaceLayout } from "./workspace-layout.js";
import { isMac, shortcut } from "./platform.mjs";
import { resolveWorkbenchShortcut } from "./workbench-shortcuts.mjs";
import {
  DEFAULT_SIDEBAR_WIDTH,
  MIN_SIDEBAR_WIDTH,
  SIDEBAR_WIDTH_STEP,
  clampSidebarWidth,
  maxSidebarWidth,
  nextSidebarWidth,
} from "./sidebar-width.mjs";
import logo from "./logo.png";
import React, { useCallback, useEffect, useRef, useState } from "react";
import {
  Clock3,
  FolderOpen,
  Globe2,
  LoaderCircle,
  MapPin,
  MoreHorizontal,
  Power,
  RefreshCw,
  Shield,
  TerminalSquare,
  X,
} from "lucide-react";
import { useWorkbenchReady } from "./use-workbench-ready";
import {
  resolveDesktopEditTarget,
  resolveTextTransferTarget,
  supersedeDialog,
} from "./workbench-dialog-state.mjs";
import { api, normalizeURL, native, nativeAvailable } from "./api";
import { clientKeyboard, clientStorageKey, getClientContext, isRemoteClient, runtimeURL, runtimeSocketURL } from "./client-context.mjs";
import { shareClipboard } from "./shared-clipboard.mjs";
import { RemoteView, TerminalView, Modal } from "./views";
import { usePasswordVault } from "./password-vault";
import { SettingsPanel } from "./settings";
import { SetupProgress } from "./setup-progress";
import { GuestSystemPicker, validGuestChoice } from "./guest-system-picker";
import { AppearanceProvider } from "./appearance";
import { EnvironmentShield } from "./environment-shield";
import { TailscalePanel } from "./tailscale";
import { HostPluginsPanel, pluginPages, pluginPageTitle, useHostPlugins } from "./host-plugins";
import { HostApprovalOverlay } from "./host-approval-modal";
import { PluginView, FloatingPluginView } from "./plugin-view";
import { pluginNavigation } from "./plugin-desktop-app-state.mjs";
import { PluginDesktopApp, desktopAppPath } from "./plugin-desktop-app";
import { WorkspaceSidebar } from "./workspace-sidebar";
import { useCLISessions, desktopSessionRequest, sessionsChanged } from "./cli-sessions";
import { SessionAccount } from "./session-account";
import { accountCaption } from "./account-privacy";
import { accountRedactor, anonymousDesktop, dialogTitle, renameAfterPrivacyChange } from "./account-privacy-state.mjs";
import { TerminalMenu } from "./terminal-menu";
import { TERMINAL_LIMIT, endedTerminalTargets, liveTerminalCount, runningTerminalTargets, terminalCounts, terminalResultMatches } from "./session-order.mjs";
import { InitializationGate } from "./initialization";
import { EnvironmentStorage } from "./environment-storage";
import { ProjectRecovery } from "./project-recovery";
import { DesktopPanes, useAccountDesktops } from "./account-desktops";
import {
  CLAUDE_DESKTOP_UPDATE_CONFIRM,
  activeDesktopPaneID,
  loginDestination,
  claudeDesktopUpdateEventAction,
  desktopTitle,
  fallbackDesktopInstance,
  workbenchAudioEnabled,
  workbenchYieldsClipboard,
} from "./account-desktop-state.mjs";
import { ClaudeDesktop } from "./claude-desktop";
import { ClaudeAccountsPanel, useClaudeAccounts } from "./claude-accounts";
import { AccountProvider, AccountGate, useAccount } from "./account";
import { LoginReturn } from "./login-return";
import { BrowserHeader, BrowserTabRail, TerminalHeader, ExpandSidebar, ExpandPane } from "./pane-headers";
import { useDownloadNotifications, useDesktopFiles } from "./browser-downloads";
import { BrowserUploads } from "./browser-uploads";
import { nativeChooserDesktops } from "./desktop-file-routing.mjs";
import { BrowserSettingsPage } from "./browser-settings";
import { AudioControls, MicrophoneIndicator, useAudioInput, useAudioOutput } from "./audio";
import { EnvironmentClock } from "./environment-clock";
import { ProjectDialog } from "./project-dialog";
import {
  readLocal,
  orderedTabs,
  splitTab,
  projectName,
  projectGroups,
  togglePinnedProject,
  readProjectAppearances,
  persistProjectAppearance,
  tabName,
  sameState,
  mergeTabs,
  liveBrowserSnapshot,
  mergeBrowserTabs,
  shouldShowBrowserError,
} from "./workspace-state.mjs";
import { SafetyPanel, interruptionReason } from "./safety";
import { SafetyChecklistContext, SafetyMessage } from "./safety-message";
import { networkState, isGuestLocalURL, exitStatusLabel } from "./safety-state.mjs";
import { needsProxySetup } from "./onboarding-state.mjs";
import { NetworkLatency } from "./network-latency";
import { NetworkSpeed } from "./network-speed";
import { isWindowFocused, useWindowVisibility } from "./window-visibility";
import {
  createNotificationDeduplicator,
  defaultNotificationPreferences,
  dispatchDesktopNotification,
  normalizeNotificationPreferences,
} from "./notifications.mjs";
import { AppUpdateButton, AppUpdateDialog, useAppUpdates } from "./app-updates";
import "./appearance.css";
import { stopAndExit } from "./quit";
import { useTranslation } from "./interface-language.mjs";
import { localizeBackendMessage } from "./backend-message.mjs";

function readStoredProjectAppearances(key) {
  try { return readProjectAppearances(key); }
  catch { return {}; }
}

function App() {
  const tr = useTranslation();
  const { account } = useAccount();
  const [, refreshClientPreferences] = useState(0);
  useEffect(() => {
    const refresh = () => refreshClientPreferences((value) => value + 1);
    window.addEventListener("cage-client-preferences", refresh);
    return () => window.removeEventListener("cage-client-preferences", refresh);
  }, []);
  useEffect(() => {
    const timers = new WeakMap();
    const onScroll = (event) => {
      const target = event.target === document ? document.documentElement : event.target;
      if (!(target instanceof Element)) return;
      target.dataset.scrolling = "true";
      const prev = timers.get(target);
      if (prev) clearTimeout(prev);
      timers.set(target, setTimeout(() => {
        delete target.dataset.scrolling;
        timers.delete(target);
      }, 800));
    };
    document.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => document.removeEventListener("scroll", onScroll, { capture: true });
  }, []);
  const claudeProfiles = useClaudeAccounts();
  const [managementPage, setManagementPage] = useState("");
  const [pluginPage, setPluginPage] = useState(null);
  const [pluginSidebar, setPluginSidebar] = useState(false);
  // pluginView is the plugin page open in the workspace: "<plugin>/<view id>".
  const [pluginView, setPluginView] = useState("");
  // floatingPluginViews holds open floating plugin view keys in z-order (last is topmost).
  const [floatingPluginViews, setFloatingPluginViews] = useState([]);
  const [tailnetLogin, setTailnetLogin] = useState(null);
  const [desktopOpen, setDesktopOpen] = useState(false);
  const [defaultDesktopRunning, setDefaultDesktopRunning] = useState(false);
  const [defaultDesktopStopped, setDefaultDesktopStopped] = useState(false);
  const [defaultDesktopSignal, setDefaultDesktopSignal] = useState(0);
  const [pluginDesktopRunning, setPluginDesktopRunning] = useState({});
  const [pluginDesktopStopped, setPluginDesktopStopped] = useState({});
  const [pluginDesktopSignal, setPluginDesktopSignal] = useState(0);
  // The running instance the open plugin desktop application reported: { key, id }.
  const [pluginDesktopInstance, setPluginDesktopInstance] = useState(null);
  const [terminalChoice, setTerminalChoice] = useState(null);
  const [openingSession, setOpeningSession] = useState("");
  const [sessionAccount, setSessionAccount] = useState(null);
  const [sessionOpenError, setSessionOpenError] = useState(null);
  const sessionOpenRequest = useRef(null);
  useEffect(() => () => {
    const request = sessionOpenRequest.current;
    sessionOpenRequest.current = null;
    request?.controller.abort();
  }, []);
  const terminalTrigger = useRef(null);
  const appUpdates = useAppUpdates();
  const [recoveringEditor, setRecoveringEditor] = useState(false);
  const windowVisible = useWindowVisibility();
  const windowVisibleRef = useRef(windowVisible);
  windowVisibleRef.current = windowVisible;
  const [serverStatus, setStatus] = useState(null),
    [settings, setSettings] = useState(null),
    [proxy, setProxy] = useState(null),
    [tabs, setTabs] = useState([]),
    [terminalTabsScope, setTerminalTabsScope] = useState(""),
    [browser, setBrowser] = useState({ tabs: [] }),
    [browserSettingsRevision, setBrowserSettingsRevision] = useState(0),
    [settingsOpen, setSettingsOpen] = useState(false),
    [guestSystem, setGuestSystem] = useState(undefined),
    [startRequest, setStartRequest] = useState(null),
    [settingsSection, setSettingsSection] = useState("keyboard"),
    [home, setHome] = useState(true),
    [sidebarCollapsed, setSidebarCollapsed] = useState(
      readLocal(clientStorageKey("cage-sidebar-collapsed"), false),
    ),
    [sidebarWidth, setSidebarWidth] = useState(() =>
      clampSidebarWidth(
        readLocal(clientStorageKey("cage-sidebar-width"), DEFAULT_SIDEBAR_WIDTH),
        0,
      ),
    ),
    [sidebarResizing, setSidebarResizing] = useState(false),
    sidebarDrag = useRef(null),
    [browserTabLayout, setBrowserTabLayout] = useState(
      readLocal(clientStorageKey("cage-browser-tab-layout"), "horizontal"),
    ),
    [selectedProject, setSelectedProject] = useState(""),
    [savedProjectOrder, setSavedProjectOrder] = useState(() =>
      readLocal(clientStorageKey("cage-sidebar-project-order"), {})),
    [savedProjectPins, setSavedProjectPins] = useState(() =>
      readLocal(clientStorageKey("cage-sidebar-project-pins"), {})),
    [savedProjectAppearance, setSavedProjectAppearance] = useState(() =>
      readStoredProjectAppearances(clientStorageKey("cage-sidebar-project-appearance"))),
    [savedTabs, setSavedTabs] = useState(readLocal(clientStorageKey("cage-tab-layout"), {})),
    [privateTabMetadata, setPrivateTabMetadata] = useState({}),
    [projectDialog, setProjectDialog] = useState(null),
    [rename, setRename] = useState(null),
    [toast, setToast] = useState(""),
    [toastTone, setToastTone] = useState(""),
    [projectRefreshing, setProjectRefreshing] = useState(false),
    [fatal, setFatal] = useState(""),
    [connectionError, setConnectionError] = useState(""),
    [browserError, setBrowserError] = useState(""),
    [dialog, setDialog] = useState(null),
    [transfer, setTransfer] = useState(null),
    [details, setDetails] = useState(false),
    [safetyOpen, setSafetyOpen] = useState(false),
    [quitting, setQuitting] = useState(null);
  useEffect(() => {
    setRename((current) => renameAfterPrivacyChange(current, claudeProfiles.hideNames));
  }, [claudeProfiles.hideNames]);
  // The state keeps the width the user chose. A narrow window only limits
  // what is shown, so the choice comes back when the window grows again.
  const [viewportWidth, setViewportWidth] = useState(() => window.innerWidth);
  useEffect(() => {
    const onResize = () => setViewportWidth(window.innerWidth);
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);
  const appearanceStorageKey = clientStorageKey("cage-sidebar-project-appearance");
  useEffect(() => {
    const sync = (event) => {
      if (event && event.key !== null && event.key !== appearanceStorageKey && !event.key.startsWith(appearanceStorageKey + "/")) return;
      setSavedProjectAppearance(readStoredProjectAppearances(appearanceStorageKey));
    };
    window.addEventListener("storage", sync);
    return () => window.removeEventListener("storage", sync);
  }, [appearanceStorageKey]);
  const shownSidebarWidth = clampSidebarWidth(sidebarWidth, viewportWidth);
  // Keep feedback continuous until polling observes the accepted start job.
  const clientStatus = serverStatus && { ...serverStatus, keyboard: clientKeyboard(serverStatus.keyboard) };
  const status = clientStatus && startRequest
    ? { ...clientStatus, job: { running: true, kind: "start", message: "正在启动 Cage 环境…" } }
    : clientStatus;
  const layoutScope = terminalLayoutScope(status, clientStorageKey("cage-terminal-splits"));
  const layoutScopeRef = useRef(layoutScope);
  layoutScopeRef.current = layoutScope;
  const terminalTabsScopeRef = useRef(terminalTabsScope);
  terminalTabsScopeRef.current = terminalTabsScope;
  const terminalListRevision = useRef(0);
  const layoutTabsRef = useRef(tabs);
  layoutTabsRef.current = tabs;
  const { layout, active, setLayout, setActive, layoutRef, activeRef, terminalGroups, setTerminalGroups,
    terminalGroupsRef, rememberActive, canEditTerminalLayout, layoutStorageError } = useWorkspaceLayout({
    tabs, scope: layoutScope, tabsScope: terminalTabsScope, ready: status?.ready,
  });
  useEffect(() => {
    if (layoutStorageError) {
      setToast(tr("保存失败"));
      setToastTone("error");
    }
  }, [layoutStorageError, tr]);

  const workspaceBox = useRef(null);
  const [dropTarget, setDropTarget] = useState(null);
  const terminalControls = useRef(new Map());
  const pluginDesktopControl = useRef(null);
  const handlePluginDesktopControl = useCallback((control) => {
    pluginDesktopControl.current = control;
  }, []);
  const dialogRef = useRef(null);
  const remote = useRef(),
    lastBrowserTab = useRef(""),
    readyRef = useRef(false),
    browserIds = useRef(new Set()),
    initialized = useRef(false),
    browserStreamReady = useRef(false),
    browserSnapshot = useRef({ tabs: [] }),
    refreshStatus = useRef(null),
    lastJob = useRef(""),
    quitAfterStop = useRef(null);
  readyRef.current = Boolean(status?.ready);
  const storageRecovery = status?.storage_recovery?.required;
  const current = tabs.find((t) => t.id === active),
    terminal = !desktopOpen && current?.kind === "terminal",
    busy = Boolean(status?.job?.running),
    showHome = storageRecovery || !desktopOpen && (home || !status?.vm_running || !current);
  const setupProgress = status?.job?.setup_progress && (busy || status.job.error);
  const cliSessions = useCLISessions(Boolean(status && !busy && !storageRecovery), windowVisible);
  useEffect(() => {
    if (storageRecovery) {
      setDesktopOpen(false);
      setHome(true);
      setStartRequest(null);
    }
  }, [storageRecovery]);
  const other = tabs.find(tab => tab.id === layout.other);
  const split = Boolean(other && current && !showHome && !desktopOpen);
  const panes = !split ? [current].filter(Boolean)
    : layout.side === "left" ? [current, other] : [other, current];
  const visibleTerminalTree = !split && terminal && !showHome
    ? terminalGroups.find(tree => containsPane(tree, active)) : null;
  const webPanes = panes.filter(tab => tab.kind !== "terminal");
  const passwordVault = usePasswordVault(Boolean(status?.ready), browser.active);
  const dualBrowser = split && webPanes.length === 2;
  const leftId = dualBrowser ? panes[0].id : "";
  const rightId = dualBrowser ? panes[1].id : "";
  const nativeSplit = browser.split;
  const splitReady = dualBrowser
    ? nativeSplit?.left === leftId && nativeSplit?.right === rightId
    : !nativeSplit;
  const liveBrowser = webPanes.find(tab => tab.id === browser.active) || webPanes[0];
  const liveBrowserVisible = !managementPage && !desktopOpen && !showHome && status?.ready &&
    liveBrowser && splitReady && (!split || browser.active === liveBrowser.id);
  const viewBeforeBrowser = useRef(null);
  const browserDismissed = useRef(false);
  const browserVisible = !desktopOpen && !showHome && webPanes.length > 0;
  const browserWasVisible = useRef(false);
  useEffect(() => {
    // Preserve the return destination until the last tab's removal is handled,
    // including removals received through events or fallback polling.
    if (browserWasVisible.current && !tabs.some(tab => tab.kind !== "terminal")) closeBrowser();
    else if (!browserVisible) viewBeforeBrowser.current = {
      layout, home: showHome, desktopOpen, selectedProject,
    };
    browserWasVisible.current = browserVisible;
  }, [browserVisible, layout, showHome, desktopOpen, selectedProject, tabs]);
  const closeBrowser = () => {
    const previous = viewBeforeBrowser.current;
    browserDismissed.current = true;
    setBrowserError("");
    const available = id => tabs.some(tab => tab.id === id);
    const restored = previous?.layout;
    const id = [restored?.active, restored?.other].find(available);
    setLayout(id ? { ...restored, active: id,
      other: restored.other !== id && available(restored.other) ? restored.other : undefined,
    } : { active });
    setHome(Boolean(previous?.home || !previous?.desktopOpen && !id));
    setDesktopOpen(Boolean(previous?.desktopOpen));
    if (previous?.selectedProject) setSelectedProject(previous.selectedProject);
  };
  const splitQueue = useRef(Promise.resolve());
  const requestedSplit = useRef(false);
  const nativeSplitRef = useRef(null);
  nativeSplitRef.current = nativeSplit;
  useEffect(() => {
    if (!status?.ready) { requestedSplit.current = false; return; }
    if (!leftId && !requestedSplit.current && !nativeSplitRef.current) return;
    requestedSplit.current = Boolean(leftId);
    let cancelled = false;
    const apply = async () => {
      if (cancelled) return;
      const id = activeRef.current;
      try {
        const result = await api("/browser/split", { left: leftId, right: rightId,
          id: leftId ? (id === rightId ? rightId : leftId) : id });
        if (!cancelled) setBrowser(previous => ({ ...previous, split: result.split }));
      } catch {
        if (!cancelled) {
          setToast(tabs.some(tab => [leftId, rightId].includes(tab.id) && tab.incognito)
            ? "无痕标签可与终端分屏；两个网页分屏目前仅支持普通标签。"
            : "无法调整浏览器分屏。请确认环境组件已更新，两个网页属于同一浏览器配置，且客机 Chromium 为 155 或更高版本。");
          setLayout(previous => ({ active: previous.active }));
        }
      }
    };
    splitQueue.current = splitQueue.current.then(apply);
    return () => { cancelled = true; };
  }, [leftId, rightId, status?.ready, Boolean(!leftId && nativeSplit)]);
  useEffect(() => {
    if (!layout.other) return;
    if (!status?.vm_running || !other || !current) {
      const survivor = current || other;
      setLayout({ active: survivor?.id || "" });
      if (!current && survivor && survivor.kind !== "terminal" && status?.ready) {
        api("/browser/activate", { id: survivor.id }).catch(error => setToast(error.message));
      }
    }
  }, [layout, other, current, status?.vm_running, status?.ready]);
  const paneSide = id => !split ? "" : id === active ? layout.side :
    layout.side === "left" ? "right" : "left";
  const running = Boolean(status?.vm_running);
  const currentClient = getClientContext();
  const remotePluginsSupported = isRemoteClient() && Boolean(currentClient.connection?.manifest?.capabilities?.remote_plugins);
  const pluginsAvailable = Boolean(status?.local_vm_storage) || remotePluginsSupported;
  // The plugin list stays current, slowly, so plugin pages can sit in the main sidebar.
  const hostPlugins = useHostPlugins(pluginsAvailable && (pluginSidebar || managementPage === "plugins" ? true : "light"));
  const { pages, openPage, desktopAppPages } = pluginNavigation(pluginPages(hostPlugins), pluginView, status);
  const pluginDesktopOpen = managementPage === "plugin-view" && openPage?.kind === "desktop-app";
  const floatingPages = floatingPluginViews
    .map(key => pages.find(page => page.key === key && page.floating))
    .filter(Boolean);
  const clientConnectionId = currentClient.connection_id || "local";
  useEffect(() => {
    setFloatingPluginViews([]);
  }, [clientConnectionId]);
  const openPluginView = (page) => {
    if (page.floating) {
      setFloatingPluginViews(current =>
        current.includes(page.key)
          ? current.filter(key => key !== page.key)
          : [...current, page.key],
      );
      if (window.matchMedia("(max-width: 520px)").matches) setSidebarCollapsed(true);
      return;
    }
    setPluginView(page.key); setManagementPage("plugin-view");
    if (window.matchMedia("(max-width: 520px)").matches) setSidebarCollapsed(true);
  };
  const focusFloatingPluginView = (key) => {
    setFloatingPluginViews(current => {
      if (current.at(-1) === key || !current.includes(key)) return current;
      return [...current.filter(item => item !== key), key];
    });
  };
  const closeFloatingPluginView = (key) => {
    setFloatingPluginViews(current => current.filter(item => item !== key));
  };
  // Plugin pages belong to the plugin sidebar: they open from it and close
  // with it. Opening the sidebar alone leaves the workspace as it was.
  const openPluginPage = (page) => {
    if (!page) {
      setPluginPage(null);
      setManagementPage((current) => current === "plugins" ? "" : current);
      return;
    }
    setPluginPage(page); setManagementPage("plugins");
    if (window.matchMedia("(max-width: 520px)").matches) setSidebarCollapsed(true);
  };
  const leavePlugins = () => {
    openPluginPage(null);
    setPluginSidebar(false);
    requestAnimationFrame(() => document.querySelector(".host-plugins-entry")?.focus());
  };
  const mixedBrowserId = split && !dualBrowser ? webPanes[0]?.id : null;
  useEffect(() => {
    if (status?.ready && mixedBrowserId && mixedBrowserId !== browser.active)
      api("/browser/activate", { id: mixedBrowserId }).catch(error => setToast(error.message));
  }, [mixedBrowserId, status?.ready, browser.active]);
  const accountLogin = useRef("");
  const loginAccount = useRef("");
  const accountBrowserLogin = useRef("");
  const loginReturn = useRef(null);
  const tabsBeforeLogin = useRef("");
  const [backgroundBrowsers, setBackgroundBrowsers] = useState([]);
  const [enrollmentID, setEnrollmentID] = useState("");
  const [enrollmentAccountID, setEnrollmentAccountID] = useState("");
  const lastHostCLIFocus = useRef("");
  const terminalAccounts = [...new Set(tabs.map(t=>t.claude_account_id).filter(Boolean))].sort().join(",");
  useEffect(() => {
    if (terminalAccounts && terminalAccounts.split(",").some(id => !claudeProfiles.accounts?.some(a => a.id === id))) {
      void claudeProfiles.load();
    }
  }, [terminalAccounts, claudeProfiles.load]);
  const finishedLogins = useRef(new Set());
  useEffect(() => {
    // Removing an ended login must not refresh accounts for another login
    // that was already closed. A replacement can reuse the same tab ID.
    const closed = tabs.filter(tab => tab.terminalKind === "claude-login" && tab.closed)
      .map(tab => `${tab.id}:${tab.generation ?? 0}`);
    const newlyClosed = closed.some(id => !finishedLogins.current.has(id));
    finishedLogins.current = new Set(closed);
    if (newlyClosed) void claudeProfiles.load();
  }, [tabs, claudeProfiles.load]);
  // A plugin page may mark its notice as an error, shown in the error color.
  const notify = (text, tone) => { setToast(text); setToastTone(tone === "error" ? "error" : ""); };
  const handleDefaultDesktopRemoved = useCallback(() => {
    setDefaultDesktopRunning(false);
    setDefaultDesktopStopped(true);
    setDefaultDesktopSignal((n) => n + 1);
  }, []);
  const accountDesktops = useAccountDesktops(
    () => {setManagementPage(""); setHome(false); setDesktopOpen(true);},
    () => {setDesktopOpen(false); setHome(true);},
    notify,
    (...args) => confirm(...args),
    desktopOpen && running && status?.account_desktops_supported && !managementPage,
    status?.desktop_catalog_revision,
    handleDefaultDesktopRemoved,
    Boolean(status?.account_desktops_supported && (!running || status?.ready)),
  );
  useEffect(() => {
    if (!running) {
      setDefaultDesktopRunning(false);
      setDefaultDesktopStopped(false);
      setPluginDesktopRunning({});
      setPluginDesktopStopped({});
    }
  }, [running]);
  const handleDefaultDesktopRunning = useCallback((isRunning) => {
    setDefaultDesktopRunning(isRunning);
    if (isRunning) setDefaultDesktopStopped(false);
    if (status?.account_desktops_supported) void accountDesktops.refresh(true);
  }, [status?.account_desktops_supported, accountDesktops.refresh]);
  const handlePluginDesktopRunning = useCallback((key, isRunning) => {
    setPluginDesktopRunning((prev) => (prev[key] === isRunning ? prev : { ...prev, [key]: isRunning }));
    if (isRunning) {
      setPluginDesktopStopped((prev) => (prev[key] ? { ...prev, [key]: false } : prev));
    }
  }, []);
  const desktopAppKeys = desktopAppPages.map((page) => page.key).join("\n");
  useEffect(() => {
    if (!running || !status?.ready || !desktopAppKeys) return;
    let cancelled = false;
    for (const page of desktopAppPages) {
      void api(`${desktopAppPath(page.plugin, page.app.id)}/status`)
        .then((value) => {
          if (!cancelled && value) handlePluginDesktopRunning(page.key, Boolean(value.running));
        })
        .catch(() => {});
    }
    return () => { cancelled = true; };
  }, [running, status?.ready, desktopAppKeys, handlePluginDesktopRunning]);
  const stopPluginDesktopApp = async (page, anchor = null) => {
    if (!(await confirm({
      title: tr("关闭 {0}？", page.title),
      body: tr("请先保存应用内的工作。浏览器和终端会继续运行。"),
      confirm: tr("关闭应用"),
      anchor,
    }))) return;
    try {
      const path = desktopAppPath(page.plugin, page.app.id);
      await api(`${path}/stop`, {});
      setPluginDesktopRunning((prev) => ({ ...prev, [page.key]: false }));
      setPluginDesktopStopped((prev) => ({ ...prev, [page.key]: true }));
      setPluginDesktopSignal((n) => n + 1);
      await refreshStatus.current?.();
    } catch (e) {
      notify(e.message);
    }
  };
  const stopDefaultDesktop = async (entry, anchor = null) => {
    if (!(await confirm({
      title: entry?.label ? tr("关闭 {0}？", desktopTitle(entry)) : "关闭 Claude Desktop？",
      privateTitle: entry?.label ? tr("关闭 {0}？", desktopTitle(anonymousDesktop(entry, tr))) : undefined,
      body: "请先保存应用内的工作。浏览器和 Cage 终端会继续运行。",
      confirm: "关闭应用",
      anchor,
    }))) return;
    try {
      let job = await api("/claude-desktop/stop", {});
      while (job?.running) {
        await new Promise((resolve) => setTimeout(resolve, 500));
        job = await api("/agent/jobs/" + job.id);
      }
      if (job?.error || job?.canceled) throw new Error(job.error || tr("操作已取消"));
      setDefaultDesktopRunning(false);
      setDefaultDesktopStopped(true);
      setDefaultDesktopSignal((n) => n + 1);
      if (status?.account_desktops_supported) void accountDesktops.refresh(true);
      await refreshStatus.current?.();
    } catch (e) {
      notify(e.message);
    }
  };
  const [activeDesktopPane, setActiveDesktopPane] = useState("");
  const activeDesktopID = activeDesktopPaneID(accountDesktops.panes, activeDesktopPane);
  const viewingAccountDesktop = desktopOpen && activeDesktopID !== "default";
  const audioEnabled = workbenchAudioEnabled({
    running,
    storageRecovery,
    environmentUpdateRequired: status?.environment_update_required,
    connectionError,
  });
  const audio = useAudioOutput(audioEnabled);
  const mic = useAudioInput(audioEnabled);
  useEffect(() => {
    if (audio.error) setToast(audio.error);
  }, [audio.error]);
  const groups = projectGroups(status);
  const projects = groups.map(group => group.workspace);
  const selectedWorkspace = selectedProject || status?.workspace;
  const workspace = groups.find(group => group.folders.includes(selectedWorkspace))?.workspace || selectedWorkspace;
  const contentWorkspace =
    terminal && !showHome ? current.workspace : workspace;
  const setupProxy = needsProxySetup(settings, status, proxy);
  const network = connectionError
    ? { mode: "unknown", label: "外网状态待确认" }
    : networkState(status);
  const networkWait = exitStatusLabel(status);
  const runtimeLabel = tr(connectionError
    ? "连接中断"
    : busy
      ? network.mode === "checking" || status?.job?.kind === "safety"
        ? "检查中"
        : status?.job?.kind === "stop"
          ? "停止中"
          : running
            ? "应用中"
            : "启动中"
      : status?.ready
        ? network.mode === "open"
          ? "运行中"
          : "离线可用"
        : running
          ? status?.environment_update_required ? "环境待更新" : "浏览器待恢复"
          : "已停止");
  // A Linux environment keeps what it learned about project files for a while.
  const projectFilesCached = settings?.project_file_cache === true;
  const refreshProjectFiles = async () => {
    setProjectRefreshing(true);
    try {
      await api("/projects/refresh", {});
      setToast("项目文件已刷新");
    } catch (error) {
      setToast(error.message);
    } finally {
      setProjectRefreshing(false);
    }
  };
  const clipboardConnection = getClientContext().connection_id;
  const clipboardYielded = workbenchYieldsClipboard({ accountDesktopShown: viewingAccountDesktop, managementPage, page: openPage, pluginDesktopRunning });
  const clipboardRef = useRef(null);
  const accountDesktopControl = useRef(null);
  useEffect(() => {
    if (!status?.ready || clipboardYielded || !nativeAvailable()) return;
    const clipboard = shareClipboard({
      connect: () => new WebSocket(runtimeSocketURL("/clipboard")), native,
      onStatus: setToast,
      setActive: active => { window.cageSharedClipboardActive = active; },
      isVisible: () => windowVisibleRef.current,
    });
    clipboardRef.current = clipboard;
    window.cageSyncClipboard = () => clipboard.sync();
    return () => { clipboardRef.current = null; clipboard.dispose(); delete window.cageSyncClipboard; };
  }, [status?.ready, clipboardYielded, clipboardConnection]);
  useEffect(() => {
    clipboardRef.current?.setVisible(windowVisible);
  }, [windowVisible]);
  const nativeDesktops = nativeChooserDesktops({
    settingsOpen, storageRecovery, windowVisible, managementPage, desktopOpen,
    accountPaneIDs: accountDesktops.panes.map((pane) => pane.id),
    pluginDesktopOpen, pluginKey: pluginDesktopOpen ? openPage.key : "", pluginInstance: pluginDesktopInstance,
  });
  const desktopFiles = useDesktopFiles(Boolean(status?.ready), notify, nativeDesktops, windowVisible);
  const downloads = [...(browser.downloads || []), ...desktopFiles.downloads];
  useDownloadNotifications(downloads, notify, Boolean(browser.uploads?.length || desktopFiles.uploads.length));
  const refreshSettings = async () => {
    const results = await Promise.allSettled([api("/settings"), api("/proxy")]);
    if (results[0].status === "fulfilled") setSettings(results[0].value);
    else notify(results[0].reason.message);
    if (results[1].status === "fulfilled") setProxy(results[1].value);
    else setProxy(null);
  };
  const displayDialog = (next) => {
    dialogRef.current = next;
    setDialog(next);
  };
  const openDialog = (next) => displayDialog(supersedeDialog(dialogRef.current, next));
  const confirm = (options) =>
    new Promise((resolve) => openDialog({ ...options, resolve }));
  const openSettings = (section = "keyboard") => {
    setSafetyOpen(false);
    setSettingsSection(section);
    setSettingsOpen(true);
  };
  const select = async (id, focusContent = true) => {
    setTailnetLogin(null);
    setManagementPage("");
    const tab = tabs.find((t) => t.id === id);
    if (tab && tab.kind !== "terminal") {
      browserDismissed.current = false;
      if (browserError || !browserStreamReady.current) refreshStatus.current?.();
    }
    setDesktopOpen(false);
    setHome(false);
    if (tab?.kind === "browser-settings") setLayout({ active: id });
    else setActive(id);
    if (tab?.kind === "terminal") setSelectedProject(tab.workspace);
    if (tab && tab.kind !== "terminal") {
      try {
        await api("/browser/activate", { id });
        setBrowserError("");
        if (activeRef.current === id) {
          setBrowser(previous => ({ ...previous, active: id }));
          if (focusContent) remote.current?.focus();
        }
      } catch (e) {
        setBrowserError(e.message);
        notify(e.message);
      }
    }
  };
  const destination = (id, x, y) => {
    const box = workspaceBox.current?.getBoundingClientRect();
    const dragged = tabs.find(tab => tab.id === id);
    if (!box || !dragged || busy || !running || desktopOpen || tabs.length < 2 ||
        dragged.kind === "browser-settings" || current?.kind === "browser-settings" ||
        x < box.left || x > box.right || y < box.top || y > box.bottom) return null;

    const underPointer = document.elementFromPoint(x, y);
    if (underPointer?.closest(".chrome, .terminal-divider")) return null;
    const target = underPointer?.closest("[data-terminal-pane]");
    if (dragged.kind === "terminal" && target) {
      if (target.dataset.terminalPane === id) return null;
      const pane = target.getBoundingClientRect();
      const across = (x - pane.left) / pane.width;
      const down = (y - pane.top) / pane.height;
      const edges = [["left", across], ["right", 1 - across], ["top", down], ["bottom", 1 - down]];
      const [side] = edges.reduce((closest, edge) => edge[1] < closest[1] ? edge : closest);
      const horizontal = side === "left" || side === "right";
      const width = horizontal ? pane.width / 2 : pane.width;
      const height = horizontal ? pane.height : pane.height / 2;
      return { side, pane: target.dataset.terminalPane, style: {
        inset: "auto", width, height,
        left: pane.left - box.left + (side === "right" ? width : 0),
        top: pane.top - box.top + (side === "bottom" ? height : 0),
      }};
    }
    const side = x < box.left + box.width * (dualBrowser && nativeSplit?.fraction || 0.5) ? "left" : "right";
    return { side };
  };
  const placeTerminal = (target, pane, side, pendingPane = "") => {
    if (!canEditTerminalLayout || layoutScopeRef.current !== layoutScope ||
      (layoutScope && terminalTabsScopeRef.current !== layoutScope) ||
      !canPlaceTerminalSplit(layoutTabsRef.current, target, pane, pendingPane)) return false;
    const divider = crypto.randomUUID();
    setTerminalGroups(previous => splitTerminal(previous, target, pane, side, divider));
    setLayout({ active: pane });
    return true;
  };
  const splitDrag = {
    clear: () => setDropTarget(null),
    hover(id, x, y) {
      const target = destination(id, x, y);
      setDropTarget(target);
      return target?.side;
    },
    drop(id, x, y) {
      if (layoutScopeRef.current !== layoutScope) return false;
      const target = destination(id, x, y);
      if (!target) return false;
      if (target.pane) {
        if (!placeTerminal(target.pane, id, target.side)) return false;
      } else {
        const pair = splitTab(layout, tabs, id, target.side);
        if (id.startsWith("terminal:") && pair.other?.startsWith("terminal:")) {
          if (!placeTerminal(pair.other, id, target.side)) return false;
        } else {
          setLayout(pair);
        }
      }
      void select(id);
      return true;
    },
  };
  const action = async (path, body = {}) => {
    try {
      return await api(path, body);
    } catch (e) {
      notify(e.message);
      return null;
    }
  };
  const starting = useRef(false);
  const startEnvironment = async (options = {}) => {
    if (starting.current) return;
    starting.current = true;
    setStartRequest({ id: null });
    try {
      const result = await action("/start", options);
      setStartRequest(result ? { id: result.id } : null);
      if (result) refreshStatus.current?.();
    } finally {
      starting.current = false;
    }
  };
  const openBrowserPage = async (
    url = settings?.browser_home_url || "https://www.bing.com/",
    incognito = Boolean(current?.incognito),
  ) => {
    setTailnetLogin(null);
    browserDismissed.current = false;
    const result = await action("/browser/new", { url, incognito });
    if (result) {
      setManagementPage("");
      setDesktopOpen(false);
      setHome(false);
      setTabs((list) =>
        list.some((t) => t.id === result.id)
          ? list
          : [
              ...list,
              {
                id: result.id,
                incognito,
                kind: "web",
                url,
                title: "新标签页",
              },
            ],
      );
      setActive(result.id);
    }
    return result;
  };
  const newPage = () => openBrowserPage();
  const showBrowserResult = result => {
    if (!result?.id) return;
    browserDismissed.current = false;
    setTailnetLogin(null);
    setManagementPage(""); setDesktopOpen(false); setHome(false);
    setTabs(previous => previous.some(tab => tab.id === result.id)
      ? previous.map(tab => tab.id === result.id ? { ...tab, ...result } : tab)
      : [...previous, result]);
    setLayout({ active: result.id });
  };
  const openBrowserSettings = async (section = "general") => {
    const result = await action("/browser/settings", { mode: section });
    if (result) showBrowserResult(result);
  };
  const openInternalPage = async (mode, id) => {
    const result = await action("/browser/internal-page", { mode, id });
    if (result) showBrowserResult(result);
  };
  const showLoginTab = async (result) => {
    if (result.desktop_instance_id) {
      const catalog = await accountDesktops.refresh(true);
      const entry = catalog?.instances?.find(item => item.id === result.desktop_instance_id);
      if (entry) await accountDesktops.act(entry, "focus");
      return;
    }
    showBrowserResult({
      id: result.id, kind: "web", login: true, incognito: Boolean(result.incognito), title: "账号授权",
    });
  };
  const openSettingsPageResult = result => result.id ? showBrowserResult(result) : openBrowserPage(result.url, false);
  const openBrowser = () => {
    const tab =
      tabs.find(
        (t) => t.id === lastBrowserTab.current && t.kind !== "terminal",
      ) ||
      tabs.find((t) => t.id === browser.active && t.kind !== "terminal") ||
      tabs.find((t) => t.kind !== "terminal");
    return tab ? select(tab.id) : newPage();
  };
  const newTerminal = (path = workspace, anchor = terminalTrigger.current) => {
    if (!path) { setProjectDialog({}); return; }
    setTerminalChoice((previous) =>
      previous?.anchor === anchor ? null : { path, anchor },
    );
  };
  const newSplit = (tab, side, anchor) => {
    setTerminalChoice(previous => previous?.anchor === anchor ? null
      : { path: tab.workspace, anchor, split: { target: tab.id, side } });
  };
  const createTerminal = async (path, kind, accountId, autoHandoff, split, worktree) => {
    setTerminalChoice(null);
    const result = await api("/terminals", {
      workspace: path, kind,
      ...(accountId && { claude_account_id: accountId }),
      ...(autoHandoff !== undefined && { auto_handoff: autoHandoff }),
      ...(kind === "claude" && typeof worktree === "string" && { worktree }),
    });
    showTerminal(result, split);
    if (result.browser_instance_id) await showAccountLogin(result, "terminal");
    sessionsChanged();
    if (kind === "claude" && result.claude_account_id &&
        !claudeProfiles.accounts?.some((profile) => profile.id === result.claude_account_id)) {
      claudeProfiles.load();
    }
  };
  const showAccountLogin = async (result, origin) => {
    const id = result.browser_instance_id;
    const pending = { id, session: result.id, origin };
    loginReturn.current = pending;
    const catalog = await accountDesktops.refresh(true);
    if (loginReturn.current !== pending) return;
    const entry = catalog?.instances?.find(item => item.id === id);
    if (entry) await accountDesktops.act(entry, "focus");
  };
  const openAccountBrowser = async (profile) => {
    const entry = profile.account_id ? profile : profile.browser_profile
      ? { ...profile, id: profile.browser_instance_id || profile.desktop_instance_id, account_id: profile.id }
      : await api("/claude-account-browsers", { account_id: profile.id });
    return accountDesktops.act(entry, "browser");
  };
  const cancelAccountLogin = () => api("/terminals/" + enrollmentID, undefined, "DELETE");
  const authorizeAccount = async (id, proxyNode, browserProfile = false) => {
    browserDismissed.current = false;
    const result = await api("/terminals", {
      kind: "claude-login", background_login: true,
      ...(id ? { claude_account_id: id } : { login_proxy_node: proxyNode || "" }),
    });
    terminalListRevision.current++;
    accountLogin.current = result.id;
    loginAccount.current = result.claude_account_id || id || "";
    accountBrowserLogin.current = result.browser_instance_id || browserProfile ? result.id : "";
    setEnrollmentID(result.id);
    setEnrollmentAccountID(result.claude_account_id || "");
    if (result.browser_instance_id) await showAccountLogin(result, "accounts");
    if (result.browser_instance_id || browserProfile) return result.id;
    const tab = browserSnapshot.current?.tabs?.find(t => t.id === browserSnapshot.current.active && t.login);
    if (tab) showBrowserResult(tab);
    return result.id;
  };
  const showTerminal = (result, split) => {
    // A creation/open response belonging to a previous environment must not
    // replace the current environment's terminal catalog or layout.
    if (layoutScopeRef.current !== layoutScope) return;
    setTailnetLogin(null);
    setManagementPage("");
    const tab = {
      ...result, id: "terminal:" + result.id, sessionId: result.id,
      terminalKind: result.kind, kind: "terminal",
    };
    terminalListRevision.current++;
    const replacingScope = terminalTabsScopeRef.current !== layoutScope;
    if (replacingScope) {
      terminalTabsScopeRef.current = layoutScope;
      setTerminalTabsScope(layoutScope);
    }
    setTabs((list) => [...list.filter((t) => (!replacingScope || t.kind !== "terminal") &&
      t.id !== tab.id && (!tab.cli_session_id || t.cli_session_id !== tab.cli_session_id)), tab]);
    setSelectedProject(result.workspace);
    setDesktopOpen(false);
    setHome(false);
    if (!split || replacingScope || !placeTerminal(split.target, tab.id, split.side, tab.id)) setActive(tab.id);
  };
  const openSessionTerminal = async session => {
    if (session.running && !session.paused) return;
    if (sessionOpenRequest.current?.id === session.id) return;
    sessionOpenRequest.current?.controller.abort();
    const controller = new AbortController();
    const request = { id: session.id, controller };
    sessionOpenRequest.current = request;
    setOpeningSession(session.id);
    setSessionOpenError(null);
    const timer = setTimeout(() => controller.abort(new Error("打开会话超时，历史已保留。请重新打开；若仍失败，请在设置中导出诊断包。")), 60000);
    try {
      const view = await api("/cli/sessions/" + session.id + "/open", {}, undefined, {}, { signal: controller.signal });
      const terminals = await api("/terminals", undefined, undefined, {}, { signal: controller.signal });
      if (sessionOpenRequest.current !== request) return;
      const terminal = terminals.find(item => item.id === view.desktop_terminal_id && item.cli_session_id === session.id);
      if (!terminal) throw new Error("终端状态已变化，请重新打开会话");
      showTerminal(terminal);
      sessionsChanged();
    } catch (error) {
      if (sessionOpenRequest.current === request && error.code !== "connection_changed") {
        const message = (controller.signal.aborted ? controller.signal.reason : error).message;
        setSessionOpenError({ id: session.id, message });
      }
    } finally {
      clearTimeout(timer);
      if (sessionOpenRequest.current === request) {
        sessionOpenRequest.current = null;
        setOpeningSession("");
      }
    }
  };
  const archiveSession = async (session, anchor) => {
    await confirm({title:"归档这段会话？", body:"归档会关闭关联终端。历史将保留，可从设置中的已归档会话恢复。", confirm:"归档会话", pendingLabel:"正在归档…", anchor,
      submit: async () => {
        await api("/cli/sessions/" + session.id + "/archive", {});
        terminalListRevision.current++;
        setTabs(list => list.filter(tab => tab.cli_session_id !== session.id));
        sessionsChanged();
        refreshStatus.current?.();
      },
    });
  };
  const pinSession = async session => {
    try {
      await api("/cli/sessions/" + session.id + "/metadata", {pinned:!session.pinned});
      sessionsChanged();
    } catch (error) { notify(error.message); }
  };
  const newTerminalHere = (event) =>
    newTerminal(contentWorkspace, event?.currentTarget?.tagName === "BUTTON"
      ? event.currentTarget : terminalTrigger.current);
  const terminalMenuAt = (location) => terminalChoice?.anchor?.dataset.terminalLocation === location && (
    <TerminalMenu choice={terminalChoice} busy={busy} profiles={claudeProfiles}
      atLimit={liveTerminalCount(tabs) + (enrollmentID ? 1 : 0) >= TERMINAL_LIMIT}
      usesOfficialCLI={(settings?.claude_terminal_command?.trim() || "claude") === "claude"}
      onClose={() => setTerminalChoice(null)}
      onSelect={(kind, accountId, autoHandoff, worktree) => createTerminal(terminalChoice.path, kind, accountId, autoHandoff, terminalChoice.split, worktree).catch((e) => notify(e.message))} />
  );
  const openEditor = async (path = workspace) => {
    if (!path) { setProjectDialog({}); return; }
    browserDismissed.current = false;
    setTailnetLogin(null);
    const result = await action("/browser/editor", { workspace: path });
    if (result) {
      setManagementPage("");
      setDesktopOpen(false);
      setHome(false);
      setTabs((list) =>
        list.some((t) => t.id === result.id)
          ? list
          : [
              ...list,
              {
                id: result.id,
                kind: "editor",
                workspace: path,
                url: `http://127.0.0.1:18080/?folder=${encodeURIComponent(path)}`,
                title: "文件编辑器",
              },
            ],
      );
      setActive(result.id);
    }
  };
  const closeTab = async (tab, anchor) => {
    // An ended conversation terminal only holds its output; closing it keeps the conversation.
    if (tab.cli_session_id && !tab.closed) return archiveSession({id:tab.cli_session_id, title:tab.title}, anchor);
    if (tab.kind === "terminal") {
      if (
        !tab.closed &&
        !(await confirm({
          title: "关闭这个终端会话？",
          body: "该终端中的交互命令可能被中断。网页和其他终端不受影响。",
          confirm: "关闭终端",
        }))
      )
        return;
      try {
        await api("/terminals/" + tab.sessionId, undefined, "DELETE");
        terminalListRevision.current++;
      } catch (e) {
        notify(e.message);
        return;
      }
    } else {
      if (
        tab.kind === "editor" &&
        !(await confirm({
          title: "关闭文件编辑器？",
          body: "请先保存未完成的修改。文件仍保留在共享项目中。",
          confirm: "关闭编辑器",
        }))
      )
        return;
      if (!(await action("/browser/close", { id: tab.id }))) return;
      if (tab.id === tailnetLogin?.tabId) setTailnetLogin(null);
    }
    setTabs((list) => list.filter((t) => t.id !== tab.id));
    if (tab.incognito) setPrivateTabMetadata(previous => Object.fromEntries(Object.entries(previous).map(([key, value]) => [key,
      Object.fromEntries(Object.entries(value).filter(([id]) => id !== tab.id).map(([id, item]) =>
        [id, id === "order" ? item.filter(id => id !== tab.id) : item])),
    ])));
    // The browser visibility effect restores the previous view for an empty
    // browser. Do not overwrite it when a close response follows its event.
    if (tab.kind !== "terminal" && !tabs.some(item => item.id !== tab.id && item.kind !== "terminal")) return;
    if (split && (tab.id === active || tab.id === other.id)) {
      const remaining = tab.id === active ? other.id : active;
      setLayout({ active: remaining });
      await select(remaining);
    } else if (active === tab.id && !terminalGroups.some(tree => containsPane(tree, tab.id))) {
      const group = displayTabs.filter((item) =>
        tab.kind === "terminal"
          ? item.kind === "terminal" && item.workspace === tab.workspace
          : item.kind !== "terminal",
      );
      const at = group.findIndex((item) => item.id === tab.id);
      const next = group[at + 1] || group[at - 1];
      if (next) await select(next.id);
      else setActive("");
    }
  };
  // Closes only tabs whose process has ended. The host re-checks each one and
  // keeps any terminal that is running or replaced under the same ID.
  const dismissEndedTerminals = async () => {
    const terminals = endedTerminalTargets(tabs);
    if (!terminals.length) return;
    try {
      const result = await api("/terminals/dismiss-ended", { terminals });
      terminalListRevision.current++;
      const wasDismissed = terminalResultMatches(terminals, result.dismissed || []);
      setTabs(list => list.filter(tab => !(tab.closed && wasDismissed(tab))));
      if (result.kept?.length) notify(tr("{0} 个终端状态已变化，未处理。", result.kept.length));
    } catch (error) {
      notify(error.message);
    }
    refreshStatus.current?.();
  };
  // Ends the running terminals listed now, after an explicit confirmation.
  // Tabs, output, conversation history and archives remain.
  const stopRunningTerminals = async anchor => {
    const terminals = runningTerminalTargets(tabs);
    if (!terminals.length) return;
    const { hostControlled } = terminalCounts(tabs);
    let result = null;
    const confirmed = await confirm({
      title: tr("停止全部 {0} 个运行中的终端？", terminals.length),
      body: hostControlled
        ? tr("运行中的命令和 Claude 会被中断，其中 {0} 个由本机终端控制。终端标签、输出和会话历史会保留，归档不变。", hostControlled)
        : tr("运行中的命令和 Claude 会被中断。终端标签、输出和会话历史会保留，归档不变。"),
      confirm: "停止全部终端", pendingLabel: "正在停止…", danger: true, anchor,
      submit: async () => { result = await api("/terminals/stop-running", { terminals }); },
    });
    if (!confirmed || !result) return;
    terminalListRevision.current++;
    const stopped = result.stopped || [];
    const wasStopped = terminalResultMatches(terminals, stopped);
    setTabs(list => list.map(tab => wasStopped(tab) ? { ...tab, closed: true, host_input: false, login_pending: false, claude_running: false } : tab));
    const failed = result.failed?.length || 0, skipped = result.skipped?.length || 0;
    const report = [
      failed && tr("已停止 {0} 个终端，{1} 个未能在时限内停止。", stopped.length, failed),
      skipped && tr("{0} 个终端状态已变化，未处理。", skipped),
    ].filter(Boolean).join(" ");
    if (report) notify(report, failed ? "error" : undefined);
    sessionsChanged();
    refreshStatus.current?.();
  };
  const navigate = async (id, address) => {
    try {
      const internal = /^cage:\/\/settings(?:#(general|appearance|privacy|extensions|about))?\/?$/.exec(address.trim());
      if (internal) { await openBrowserSettings(internal[1] || "general"); return; }
      const url = normalizeURL(address);
      if (network.mode !== "open" && !isGuestLocalURL(url)) {
        setSafetyOpen(true);
        notify("请先完成关键检查，再访问外部网站。");
        return;
      }
      await action("/browser/navigate", { id, url });
      remote.current?.focus();
    } catch (error) {
      notify(error.message);
    }
  };
  const stop = async () => {
    if (
      await confirm({
        title: setupProgress ? "停止安装环境？" : "停止当前环境？",
        body: setupProgress ? "当前安装任务会停止。下次启动环境时可以继续安装。" : "请先保存文件。当前终端会话会结束，浏览器登录和项目文件会保留。",
        confirm: setupProgress ? "停止安装" : "停止环境",
      })
    )
      await action("/stop");
  };
  const cancelAutomaticExit = () => {
    quitAfterStop.current = null;
    setQuitting(null);
  };
  const quitDesktopOnly = async () => {
    cancelAutomaticExit();
    try {
      await native("quitNow");
    } catch (error) {
      setQuitting({ error: error.message, desktopOnly: true });
    }
  };
  const stopAndQuit = async () => {
    const request = { id: null };
    quitAfterStop.current = request;
    setQuitting({ error: "" });
    try {
      await stopAndExit({
        stop: () => api("/stop", {}),
        readStatus: () => api("/status"),
        exit: () => native("quitNow"),
        isCancelled: () => quitAfterStop.current !== request,
        onStatus: setStatus,
        tr,
      });
    } catch (error) {
      if (quitAfterStop.current === request) {
        quitAfterStop.current = null;
        setQuitting({ error: error.message });
      }
    }
  };
  useEffect(() => {
    let live = true,
      timer,
      polling = false;
    const poll = async () => {
      if (!live || polling) return;
      clearTimeout(timer);
      polling = true;
      let jobRunning = false, refreshTerminals = false;
      try {
        const next = await api("/status");
        if (!live) return;
        jobRunning = next.job.running;
        setStatus((previous) => (sameState(previous, next) ? previous : next));
        setStartRequest(pending => pending?.id && pending.id === next.job.id ? null : pending);
        setConnectionError("");
        if (
          !next.job.running &&
          next.job.id &&
          lastJob.current !== next.job.id
        ) {
          lastJob.current = next.job.id;
          await refreshSettings();
          if (next.job.error) notify(next.job.error);
        }
        if (next.ready) {
          const receivedScope = terminalLayoutScope(next, clientStorageKey("cage-terminal-splits"));
          const listRevision = terminalListRevision.current;
          const fetchBrowser = !next.environment_update_required && (!browserStreamReady.current || !initialized.current);
          const [browserResult, t] = await Promise.all([
            fetchBrowser ? api("/browser/tabs").then(result => {
              if (live) setBrowserError("");
              return result;
            }).catch(error => {
              if (live) setBrowserError(error.message);
              return null;
            }) : null,
            api("/terminals"),
          ]);
          if (!live) return;
          const b = browserResult ? liveBrowserSnapshot(browserResult, browserSnapshot.current.active) : browserSnapshot.current;
          const legacyMetadata = readLocal(clientStorageKey("cage-tab-layout"), {})[next.environment_identity_directory || next.environment_directory || next.workspace] || {};
          for (const item of t) {
            const saved = legacyMetadata["terminal:" + item.id];
            if (!item.cli_session_id || item.metadata_set || !saved || (!saved.title && !saved.pinned)) continue;
            try {
              const updated = await api("/terminals/" + item.id + "/metadata", {
                ...(saved.title ? {title:saved.title} : {}), pinned:Boolean(saved.pinned),
              });
              Object.assign(item, {title:updated.title, custom_title:updated.custom_title, pinned:updated.pinned, metadata_set:true});
            } catch { /* Keep the existing local label until the host accepts it. */ }
          }
          if (!live) return;
          // A local edit confirmed after this GET started already owns newer tabs.
          if (listRevision !== terminalListRevision.current) {
            refreshTerminals = true;
            return;
          }
          browserSnapshot.current = b;
          setBrowser((previous) => (sameState(previous, b) ? previous : b));
          const view = notificationViewRef.current;
          // Reconnect to an already open authorization after a UI reload.
          if (!loginReturn.current && view.desktopOpen && view.activeDesktopID) {
            const current = t.find(item => item.kind === "claude-login" && !item.closed &&
              item.browser_instance_id === view.activeDesktopID);
            if (current) loginReturn.current = {
              id: current.browser_instance_id, session: current.id,
              origin: current.background_login ? "accounts" : "terminal",
            };
          }
          if (loginReturn.current) {
            const destination = loginDestination(loginReturn.current, t, view);
            if (destination !== null) loginReturn.current = null;
            if (destination === "claude-accounts") {
              setDesktopOpen(false);
              setManagementPage(destination);
            } else if (destination) {
              void view.select(destination);
            }
          }
          const logins = t.filter(item => item.background_login);
          const ids = logins.filter(item => !item.closed && item.browser_instance_id).map(item => item.browser_instance_id);
          setBackgroundBrowsers(previous => sameState(previous, ids) ? previous : ids);
          const enrollment = accountLogin.current
            ? logins.find(item => item.id === accountLogin.current && (item.claude_account_id || "") === loginAccount.current)
            : logins.length === 1 ? logins[0] : undefined;
          if (enrollment) {
            accountLogin.current = enrollment.id;
            loginAccount.current = enrollment.claude_account_id || "";
            setEnrollmentID(enrollment.id);
            setEnrollmentAccountID(enrollment.claude_account_id || "");
          } else if (accountLogin.current) {
            const usingAccountBrowser = accountBrowserLogin.current === accountLogin.current;
            accountLogin.current = "";
            accountBrowserLogin.current = "";
            setEnrollmentID("");
            setEnrollmentAccountID("");
            void claudeProfiles.load();
            if (!usingAccountBrowser && tabsBeforeLogin.current === activeRef.current) setManagementPage("claude-accounts");
            tabsBeforeLogin.current = "";
          }
          const all = [
            ...b.tabs,
            ...t.filter(item => !item.background_login).map((item) => ({
              ...item,
              id: "terminal:" + item.id,
              sessionId: item.id,
              terminalKind: item.kind,
              kind: "terminal",
            })),
          ];
          // The legacy client-wide tab remains the fallback when the environment
          // has no saved selection or its saved tab no longer exists.
          const restoredTab = receivedScope && receivedScope !== terminalTabsScopeRef.current
            ? savedLayoutTab(receivedScope, all) : "";
          terminalTabsScopeRef.current = receivedScope;
          setTabs((previous) => mergeTabs(previous, all));
          setTerminalTabsScope(receivedScope);
          if (b.tabs.some(t => t.login && t.id === b.active) && !browserIds.current.has(b.active)) setManagementPage("");
          if (!browserDismissed.current && initialized.current && b.active && b.active !== activeRef.current && !browserIds.current.has(b.active)) {
            setDesktopOpen(false);
            setHome(false);
          }
          if (restoredTab) {
            setLayout({ active: restoredTab });
          } else if (
            !activeRef.current ||
            !all.some((item) => item.id === activeRef.current) ||
            (!browserDismissed.current && initialized.current &&
              b.active &&
              !browserIds.current.has(b.active))
          ) {
            // Let split reconciliation promote the remaining pane on close.
            const activeExists = all.some(item => item.id === activeRef.current);
            const splitGroup = terminalGroupsRef.current.find(tree => containsPane(tree, activeRef.current));
            const waitForNeighbor = splitGroup && adjacentTerminal(splitGroup, activeRef.current,
              new Set(t.map(item => "terminal:" + item.id)));
            if (browserDismissed.current && !activeExists && !waitForNeighbor) setHome(true);
            if (activeExists || (!layoutRef.current.other && !waitForNeighbor))
              setActive(b.active || all[0]?.id || "");
          }
          browserIds.current = new Set(b.tabs.map((item) => item.id));
          const focus = next.host_cli_browser;
          if (focus?.id && focus.id !== lastHostCLIFocus.current) {
            const tab = b.tabs.find(item => focus.tab ? item.id === focus.tab : item.id === b.active && item.login);
            if (focus.desktop_instance_id) {
              const desktops = notificationViewRef.current.accountDesktops;
              const catalog = await desktops.refresh(true);
              const entry = catalog?.instances?.find(item => item.id === focus.desktop_instance_id);
              if (live && entry?.running && await desktops.act(entry, "focus")) {
                lastHostCLIFocus.current = focus.id;
                accountBrowserLogin.current = enrollment?.id || "";
                setSettingsOpen(false);
              }
            } else if (tab) {
              lastHostCLIFocus.current = focus.id;
              browserDismissed.current = false;
              setSettingsOpen(false);
              setManagementPage("");
              setDesktopOpen(false);
              setHome(false);
              setActive(tab.id);
            }
          }
          initialized.current = true;
        }
      } catch (e) {
        if (live) setConnectionError(e.message);
      } finally {
        polling = false;
        if (live)
          timer = setTimeout(
            poll,
            refreshTerminals ? 0 : jobRunning ? 1200 : windowVisibleRef.current ? 3000 : 15000,
          );
      }
    };
    (async () => {
      try {
        const token = location.hash.slice(1);
        if (token) {
          await api("/session", { token });
          history.replaceState(null, "", location.pathname);
        }
        const config = await api("/settings");
        window.dispatchEvent(new Event("cage-session-ready"));
        if (!live) return;
        setSettings(config);
        try {
          const proxyState = await api("/proxy");
          if (!live) return;
          setProxy(proxyState);
        } catch {
          // Network settings remain available when the core cannot be read.
        }
        refreshStatus.current = poll;
        await poll();
      } catch (e) {
        if (live) setFatal(e.message);
      }
    })();
    return () => {
      live = false;
      refreshStatus.current = null;
      clearTimeout(timer);
    };
  }, []);
  useEffect(() => {
    if (windowVisible) refreshStatus.current?.();
  }, [windowVisible]);
  useWorkbenchReady(Boolean(settings && status && !fatal && !connectionError));
  const notificationPrefsRef = useRef(defaultNotificationPreferences);
  const notificationDedupRef = useRef(null);
  if (!notificationDedupRef.current) notificationDedupRef.current = createNotificationDeduplicator();
  const desktopUpdatePromptingRef = useRef(false);
  const notificationViewRef = useRef({});
  notificationViewRef.current = {
    activeDesktopID,
    settingsOpen,
    managementPage,
    desktopOpen,
    viewingAccountDesktop,
    showHome,
    safetyOpen,
    dialog,
    job: status?.job,
    layout,
    tabs,
    select,
    accountDesktops,
    tr,
  };
  useEffect(() => {
    const controller = new AbortController();
    api("/client/notifications", undefined, undefined, {}, { signal: controller.signal })
      .then((value) => {
        if (!controller.signal.aborted) {
          notificationPrefsRef.current = normalizeNotificationPreferences(value);
        }
      })
      .catch(() => {});
    const onUpdated = (event) => {
      notificationPrefsRef.current = normalizeNotificationPreferences(event.detail);
    };
    const onClicked = (event) => {
      const detail = event.detail || {};
      if (!detail.terminal_id) return;
      if (detail.connection_id && detail.connection_id !== getClientContext().connection_id) return;
      const state = notificationViewRef.current;
      const tabId = "terminal:" + detail.terminal_id;
      if (!state.tabs.some((item) => item.id === tabId)) return;
      state.accountDesktops.clear();
      setSettingsOpen(false);
      setSafetyOpen(false);
      setManagementPage("");
      setDesktopOpen(false);
      setHome(false);
      void state.select(tabId, true);
    };
    window.addEventListener("cage-notification-preferences", onUpdated);
    window.addEventListener("cage-notification-click", onClicked);
    return () => {
      controller.abort();
      window.removeEventListener("cage-notification-preferences", onUpdated);
      window.removeEventListener("cage-notification-click", onClicked);
    };
  }, []);
  useEffect(() => {
    // Notifications come only from this computer's own environment. A remote
    // host's terminals never raise banners on the client.
    const context = getClientContext();
    if (!status?.ready || context.mode !== "local" || context.client_only) return;
    const stream = new EventSource(runtimeURL("/notifications/events"));
    stream.addEventListener("notification", (event) => {
      let detail;
      try {
        detail = JSON.parse(event.data);
      } catch {
        return;
      }
      const state = notificationViewRef.current;
      const overlayOpen = Boolean(
        state.settingsOpen ||
        state.managementPage ||
        state.desktopOpen ||
        state.viewingAccountDesktop ||
        state.showHome ||
        state.safetyOpen ||
        state.dialog,
      );
      const viewingTerminal = !overlayOpen && Boolean(
        detail.tab_id && (state.layout.active === detail.tab_id || state.layout.other === detail.tab_id),
      );
      void dispatchDesktopNotification(detail, {
        prefs: notificationPrefsRef.current,
        viewState: { windowFocused: isWindowFocused(), viewingTerminal },
        nativeAvailable,
        native,
        tr: state.tr,
        connectionId: getClientContext().connection_id,
        dedup: notificationDedupRef.current,
        onFocus: (target) => {
          window.dispatchEvent(new CustomEvent("cage-notification-click", { detail: target }));
        },
      }).catch(() => {});
    });
    return () => {
      stream.close();
    };
  }, [status?.ready, clipboardConnection]);
  useEffect(() => {
    if (!status?.ready) return;
    const stream = new EventSource(runtimeURL("/browser/events"));
    stream.addEventListener("clipboard", (event) => {
      remote.current?.receiveCopy?.(JSON.parse(event.data));
    });
    stream.addEventListener("account-browser", async event => {
      const { id } = JSON.parse(event.data);
      const desktops = notificationViewRef.current.accountDesktops;
      const catalog = await desktops.refresh(true);
      const entry = catalog?.instances?.find(item => item.id === id && item.browser_profile);
      if (entry) await desktops.act(entry, entry.running ? "focus" : "browser");
    });
    stream.addEventListener("desktop-update", () => {
      const state = notificationViewRef.current;
      const decision = claudeDesktopUpdateEventAction({
        job: state.job,
        dialogOpen: Boolean(state.dialog),
        prompting: desktopUpdatePromptingRef.current,
      });
      if (decision === "ignore") return;
      if (decision === "busy") {
        notify(state.tr("另一个操作仍在进行，请稍候"));
        return;
      }
      desktopUpdatePromptingRef.current = true;
      void confirm({
        ...CLAUDE_DESKTOP_UPDATE_CONFIRM,
        pendingLabel: "更新应用",
        submit: async () => {
          await api("/claude-desktop/update", {});
          await refreshStatus.current?.();
        },
      }).finally(() => {
        desktopUpdatePromptingRef.current = false;
      });
    });
    stream.onopen = () => { browserStreamReady.current = true; };
    stream.onerror = () => { browserStreamReady.current = false; };
    stream.onmessage = (event) => {
      const b = liveBrowserSnapshot(JSON.parse(event.data), browserSnapshot.current.active);
      setBrowserError("");
      if (b.desktopFocus === true) {
        const currentDesktops = notificationViewRef.current.accountDesktops;
        void (async () => {
          // The catalog loads lazily; without it a removed default Desktop
          // would be opened and fail to start.
          const catalog = currentDesktops?.catalog || await currentDesktops?.refresh?.(true);
          const target = fallbackDesktopInstance(catalog);
          if (target) {
            setSettingsOpen(false);
            void currentDesktops.act(target, "start");
          } else if (!catalog?.default_removed) {
            currentDesktops?.clear();
            setDesktopOpen(true);
            setHome(false);
            setSettingsOpen(false);
          }
        })();
      }
      const previousPair = browserSnapshot.current.split;
      const local = layoutRef.current;
      if (previousPair && !b.split && [local.active, local.other].includes(previousPair.left) &&
          [local.active, local.other].includes(previousPair.right)) {
        const survivor = b.tabs.some(tab => tab.id === local.active) ? local.active : local.other;
        setLayout({ active: survivor });
      }
      browserSnapshot.current = b;
      setBrowser((previous) => {
        const merged = { ...previous, ...b };
        return sameState(previous, merged) ? previous : merged;
      });
      setTabs((previous) => mergeBrowserTabs(previous, b.tabs));
      const focusLogin = b.focus && b.tabs.some(tab => tab.id === b.active && tab.login);
      if (focusLogin) {
        if (accountLogin.current) tabsBeforeLogin.current = b.active;
        browserDismissed.current = false;
        setManagementPage("");
      }
      if (!browserDismissed.current && b.active && b.focus) {
        setDesktopOpen(false);
        setHome(false);
      }
      if (
        b.active &&
        ((!browserDismissed.current && b.focus) ||
          !activeRef.current ||
          (!layoutRef.current.other && !activeRef.current.startsWith("terminal:")))
      )
        setActive(b.active);
      browserIds.current = new Set(b.tabs.map((t) => t.id));
    };
    return () => {
      browserStreamReady.current = false;
      stream.close();
    };
  }, [status?.ready]);
  useEffect(() => {
    if (current && current.kind !== "terminal")
      lastBrowserTab.current = current.id;
    document.title =
      (current?.title && current.title !== "新标签页"
        ? current.title + " · "
        : "") + "Cage";
    if (current && !current.incognito) rememberActive(active);
  }, [current?.id, current?.url, current?.title, current?.incognito, active, rememberActive]);
  useEffect(() => {
    if (!toast) return;
    const timer = setTimeout(() => setToast(""), 4500);
    return () => clearTimeout(timer);
  }, [toast]);
  useEffect(() => {
    if (!tailnetLogin) return;
    if (!status?.ready || managementPage || showHome || desktopOpen) {
      setTailnetLogin(null);
      return;
    }
    if (settingsOpen) return;
    const controller = new AbortController();
    let timer;
    const check = async () => {
      try {
        const state = await api("/tailscale", undefined, undefined, {}, { signal: controller.signal });
        if (controller.signal.aborted) return;
        if (!state.enabled) { setTailnetLogin(null); return; }
        if (["Running", "NeedsMachineAuth"].includes(state.backend) || state.return_id && state.return_id !== tailnetLogin.returnID) {
          setTailnetLogin(null);
          setManagementPage("tailscale");
          return;
        }
      } catch { /* A temporary connection failure can recover during authorization. */ }
      if (!controller.signal.aborted) timer = setTimeout(check, 1500);
    };
    void check();
    return () => { controller.abort(); clearTimeout(timer); };
  }, [tailnetLogin, managementPage, settingsOpen, desktopOpen, showHome, status?.ready]);
  useEffect(() => {
    if (!managementPage) return;
    document.getElementById(managementPage + "-title")?.focus();
    const close = () => {
      if (!document.querySelector('[role="dialog"], .settings-page')) setManagementPage("");
    };
    document.addEventListener("cage-close-modal", close);
    return () => document.removeEventListener("cage-close-modal", close);
  }, [managementPage]);
  useEffect(() => {
    const key = (event) => {
      // Workbench shortcuts can stop the event before remote input sees it.
      window.dispatchEvent(new Event("cage-input-interrupted"));
      const targetEl = event.target instanceof Element ? event.target : null;
      const inDesktopPane = Boolean(targetEl?.closest(".account-desktop-screen, .desktop-screen"));
      const inTerminal = Boolean(targetEl?.closest(".terminal-view, .xterm"));
      const intent = resolveWorkbenchShortcut(event, {
        isMac,
        inEnvironmentDialog: Boolean(document.querySelector("[data-environment-dialog]")),
        inBrowserDialog: Boolean(document.querySelector("[data-browser-dialog]")),
        hasDialog: Boolean(dialog),
        hasModal: Boolean(
          settingsOpen ||
          managementPage ||
          transfer ||
          details ||
          safetyOpen ||
          projectDialog ||
          terminalChoice ||
          rename,
        ),
        inDesktopPane,
        inTerminal,
        hasProjectDialog: Boolean(projectDialog),
        hasRename: Boolean(rename),
        hasCurrentTab: Boolean(current),
        desktopOpen,
        switchTabCount: switchTabs.length,
      });
      if (!intent) return;
      if (intent.type === "close-modal") {
        event.preventDefault();
        event.stopImmediatePropagation();
        document.dispatchEvent(new Event("cage-close-modal"));
        return;
      }
      if (intent.type === "close-dialog") {
        event.preventDefault();
        event.stopImmediatePropagation();
        void finishDialog(false);
        return;
      }
      if (intent.type === "open-settings") {
        event.preventDefault();
        event.stopImmediatePropagation();
        openSettings();
        return;
      }
      if (intent.type === "show-favorites") {
        event.preventDefault();
        event.stopImmediatePropagation();
        document.dispatchEvent(new Event("cage-show-favorites"));
        return;
      }
      if (intent.type === "open-project") {
        event.preventDefault();
        event.stopImmediatePropagation();
        if (!busy && running) setProjectDialog({ path: "" });
        return;
      }
      let handle;
      if (intent.type === "new-page") handle = newPage;
      else if (intent.type === "new-incognito") handle = () => openBrowserPage(undefined, true);
      else if (intent.type === "add-favorite") handle = () => document.dispatchEvent(new Event("cage-add-favorite"));
      else if (intent.type === "show-history") handle = () => document.dispatchEvent(new Event("cage-show-history"));
      else if (intent.type === "new-terminal") handle = newTerminalHere;
      else if (intent.type === "focus-address") {
        handle = () => {
          const input = [...document.querySelectorAll("[data-browser-tab]")].find(node => node.dataset.browserTab === active)?.querySelector(".address-bar input");
          input?.focus();
          input?.select();
        };
      } else if (intent.type === "close-tab") {
        handle = () => closeTab(current);
      } else if (intent.type === "switch-index") {
        const tab = intent.digit === 9 ? switchTabs.at(-1) : switchTabs[intent.digit - 1];
        if (tab) handle = () => select(tab.id);
      } else if (intent.type === "switch-relative") {
        const at = switchTabs.findIndex((t) => t.id === active);
        const tab = switchTabs[(at + intent.direction + switchTabs.length) % switchTabs.length];
        if (tab) handle = () => select(tab.id);
      }
      if (handle) {
        event.preventDefault();
        event.stopImmediatePropagation();
        if (
          !busy &&
          (status?.ready ||
            (running && intent.type === "new-terminal") ||
            (intent.type === "close-tab" && terminal))
        )
          void handle();
      }
    };
    window.addEventListener("keydown", key, true);
    window.cageEditAction = (command) => {
      const blocked = Boolean(
        settingsOpen ||
        transfer ||
        dialog ||
        details ||
        safetyOpen ||
        projectDialog ||
        terminalChoice ||
        rename
      );
      const target = resolveDesktopEditTarget({
        blocked,
        showHome,
        pluginDesktopOpen,
        managementPage,
        terminal,
        desktopOpen,
        pluginDesktopControl: pluginDesktopControl.current,
        terminalControl: current ? terminalControls.current.get(current.id) : null,
        accountDesktopControl: accountDesktopControl.current,
        remoteControl: remote.current,
      });
      return target?.edit(command) || false;
    };
    window.cageWorkbenchAction = async (command) => {
      window.dispatchEvent(new Event("cage-input-interrupted"));
      if (document.querySelector("[data-environment-dialog]")) {
        if (command === "closeTab") document.dispatchEvent(new Event("cage-close-modal"));
        return;
      }
      if (command === "settings") {
        if (!projectDialog && !rename && !dialog) openSettings();
        return;
      }
      if (storageRecovery && ["openProject", "newTab", "newTerminal"].includes(command)) {
        openSettings("project");
        return;
      }
      if (command === "openProject") {
        if (
          !busy &&
          running &&
          !settingsOpen &&
          !managementPage &&
          !dialog &&
          !projectDialog &&
          !rename
        )
          setProjectDialog({ path: "" });
        return;
      }
      if (
        (settingsOpen || managementPage || dialog || projectDialog || terminalChoice || rename) &&
        ["newTab", "newTerminal"].includes(command)
      )
        return;
      if (command === "newTab" && status?.ready) await newPage();
      if (command === "newTerminal" && status?.vm_running)
        await newTerminalHere();
      if (command === "closeTab") {
        if (document.querySelector("[data-browser-dialog]")) {
          document.dispatchEvent(new Event("cage-close-modal"));
          return;
        }
        if (dialog) {
          void finishDialog(false);
        } else if (
          settingsOpen ||
          managementPage ||
          transfer ||
          details ||
          safetyOpen ||
          projectDialog ||
          terminalChoice ||
          rename
        )
          document.dispatchEvent(new Event("cage-close-modal"));
        else if (desktopOpen) setDesktopOpen(false);
        else if (current) await closeTab(current);
      }
      if (command === "quit") {
        if (quitAfterStop.current) return;
        if (isRemoteClient() || (status && !connectionError && !status.vm_running && !busy)) {
          await quitDesktopOnly();
          return;
        }
        if (connectionError || fatal) {
          openDialog({
            title: "退出 Cage",
            body: "工作台连接已中断，暂时无法确认环境状态。仍在运行的后台任务会继续。",
            confirm: "仅退出桌面应用",
            resolve: (confirmed) => {
              if (confirmed) void quitDesktopOnly();
            },
          });
          return;
        }
        openDialog({
          title: "退出 Cage",
          body: "退出前请保存文件和设置。可以保留环境，让后台任务继续运行；下次打开会重新连接。",
          confirm: "停止环境并退出",
          secondary: "保留运行并退出",
          resolve: async (result) => {
            if (result === "secondary") {
              await quitDesktopOnly();
            } else if (result) {
              await stopAndQuit();
            }
          },
        });
      }
    };
    return () => {
      window.removeEventListener("keydown", key, true);
      delete window.cageWorkbenchAction;
      delete window.cageEditAction;
    };
  }, [
    status,
    settingsOpen,
    managementPage,
    safetyOpen,
    details,
    transfer,
    dialog,
    current,
    tabs,
    busy,
    active,
    connectionError,
    fatal,
    projectDialog,
    rename,
    showHome,
    savedTabs,
    selectedProject,
    desktopOpen,
    pluginDesktopOpen,
    viewingAccountDesktop,
    terminalChoice,
  ]);
  const project = tr(projectName(contentWorkspace, groups, tr("新项目")));
  const tabLayoutKey = status?.environment_identity_directory || status?.environment_directory || status?.workspace;
  const metadata = { ...(savedTabs[tabLayoutKey] || {}), ...(privateTabMetadata[tabLayoutKey] || {}) };
  for (const tab of tabs) {
    if (tab.cli_session_id && tab.metadata_set) metadata[tab.id] = {
      ...metadata[tab.id], title:tab.custom_title || tab.title, pinned:Boolean(tab.pinned),
    };
  }
  const claudeLabels = new Map(claudeProfiles.accounts?.map((account) => [account.id,
    claudeProfiles.hideNames ? accountCaption(account, true, tr) : account.label || account.email]));
  const claudeNumbers = new Map(claudeProfiles.accounts?.map(account => [account.id, account.number]));
  const terminalAccountName = (tab) => claudeLabels.get(tab.claude_account_id) ||
    (tab.terminalKind === "claude-login" ? tr("新账号登录") : tab.claude_account_id ? tr("Claude 账号") : "");
  const displayTabs = orderedTabs(tabs, metadata).map((tab) =>
    tab.claude_account_id || tab.terminalKind === "claude-login" ? { ...tab,
      claudeLabel: terminalAccountName(tab), claudeAccountNumber: claudeNumbers.get(tab.claude_account_id) } : tab);
  const browserTabs = displayTabs.filter((tab) => tab.kind !== "terminal");
  // Keep the ordinary browser view mounted across short terminal/settings
  // visits. Never retain private/login displays or an unhealthy environment.
  const retainBrowser = browserTabs.length > 0 && !browserTabs.some(tab => tab.incognito || tab.login || tab.routeScoped)
    && running && status.ready && !connectionError && !storageRecovery && !status.environment_update_required && !managementPage && !desktopOpen && !showHome;

  const switchTabs =
    terminal && !showHome
      ? displayTabs.filter(
          (tab) =>
            tab.kind === "terminal" && tab.workspace === current.workspace,
        )
      : dualBrowser ? browserTabs.filter(tab => current.id === rightId ? tab.id === rightId : tab.id !== rightId) : browserTabs;
  const renameTab = (tab) =>
    setRename({ id: tab.id, title: tabName({ ...tab, incognito: false }, metadata, project, tr) });
  const updateSharedMetadata = async (tab, changes) => {
    const updated = await api("/terminals/" + tab.sessionId + "/metadata", changes);
    terminalListRevision.current++;
    setTabs(list => list.map(item => item.id === tab.id ? {
      ...item, title:updated.title, custom_title:updated.custom_title, pinned:updated.pinned, metadata_set:true,
    } : item));
  };
  const pinTab = (id) => {
    const tab = tabs.find(tab => tab.id === id);
    if (tab?.cli_session_id) {
      void updateSharedMetadata(tab, {pinned:!metadata[id]?.pinned}).catch(error => notify(error.message));
      return;
    }
    changeTabMetadata({
      ...metadata,
      [id]: { ...metadata[id], pinned: !metadata[id]?.pinned },
    });
  };
  const persist = (key, value, setter) => {
    try {
      localStorage.setItem(clientStorageKey(key), JSON.stringify(value));
      setter(value);
    } catch {
      notify("未能保存界面偏好，请检查本地存储空间。");
    }
  };
  const updateProjectAppearance = (paths, value) => {
    try {
      for (const path of paths) persistProjectAppearance(appearanceStorageKey, tabLayoutKey, path, value);
      setSavedProjectAppearance(readProjectAppearances(appearanceStorageKey));
      return true;
    } catch {
      notify("未能保存界面偏好，请检查本地存储空间。");
      return false;
    }
  };
  const changeTabMetadata = (next) => {
    const currentPrivateIDs = new Set(tabs.filter(tab => tab.incognito).map(tab => tab.id));
    const privateIDs = new Set([...currentPrivateIDs, ...Object.keys(privateTabMetadata[tabLayoutKey] || {}).filter(id => id !== "order" && id !== "sessionOrder")]);
    const persistent = Object.fromEntries(Object.entries(next).filter(([id]) => !privateIDs.has(id)));
    if (next.order) persistent.order = next.order.filter(id => !privateIDs.has(id) && tabs.some(tab => tab.id === id));
    setPrivateTabMetadata(previous => ({ ...previous, [tabLayoutKey]: {
      ...Object.fromEntries(Object.entries(next).filter(([id]) => currentPrivateIDs.has(id))),
      ...(next.order ? { order: next.order } : {}),
    } }));
    persist(
      "cage-tab-layout",
      { ...savedTabs, [tabLayoutKey]: persistent },
      setSavedTabs,
    );
  };
  const reorder = (from, to, scopeOrder) => {
    if (scopeOrder) {
      const ids = new Set(scopeOrder);
      let index = 0;
      const order = displayTabs.map((tab) => ids.has(tab.id) ? scopeOrder[index++] : tab.id);
      changeTabMetadata({ ...metadata, order });
      return;
    }
    if (from === to) return;
    const order = displayTabs.map((tab) => tab.id).filter((id) => id !== from);
    order.splice(order.indexOf(to), 0, from);
    changeTabMetadata({ ...metadata, order });
  };
  const openedProject = async (path) => {
    await refreshSettings();
    await refreshStatus.current?.();
    setSelectedProject(path);
    setProjectDialog(null);
    setHome(true);
  };
  const savedProject = async () => {
    await refreshSettings();
    await refreshStatus.current?.();
    setProjectDialog(null);
  };
  useEffect(() => {
    if (status?.workspace) setSelectedProject(status.workspace);
  }, [status?.workspace]);
  const finishDialog = async (value) => {
    const activeDialog = dialog;
    if (!activeDialog || activeDialog.pending || dialogRef.current !== activeDialog) return;
    if (value === true && activeDialog.submit) {
      const pendingDialog = { ...activeDialog, pending: true, error: "" };
      displayDialog(pendingDialog);
      try { await activeDialog.submit(); }
      catch (error) {
        if (dialogRef.current === pendingDialog) {
          displayDialog({ ...pendingDialog, pending: false, error: error.message });
        }
        return;
      }
      if (dialogRef.current !== pendingDialog) return;
    }
    const resolve = activeDialog.resolve;
    displayDialog(null);
    // A dialog with a checkbox answers a confirmation with what was ticked.
    resolve(value === true && activeDialog.check ? { checked: Boolean(activeDialog.checked) } : value);
  };
  const sidebarButton = side => sidebarCollapsed && side !== "right" &&
    <ExpandSidebar onClick={() => persist("cage-sidebar-collapsed", false, setSidebarCollapsed)} />;
  const expandButton = tab => (split || visibleTerminalTree) && tab && <ExpandPane onClick={() => {
    if (visibleTerminalTree) setTerminalGroups(previous => previous.filter(tree => !containsPane(tree, tab.id)));
    setLayout({ active: tab.id });
    void select(tab.id);
  }} />;
  const focusHeader = tab => {
    if (tab && tab.id !== activeRef.current) void select(tab.id, false);
  };
  const terminalAccountRequest = (path, options) => api("/cli" + path, options.body);
  const terminalHeader = (tab, firstSplitPane) => {
    const path = tab?.workspace || workspace;
    const account = tab?.claude_account_id && terminalAccountName(tab);
    const accountDetail = tab?.terminalKind === "claude-login" ? tr("登录 · {0}", account || tr("新账号"))
      : account ? tab.claude_account_source === "default" ? tr("Claude · {0}（启动时账号）", account) : `Claude · ${account}` : "";
    // The worktree is its own segment; account and terminal labels stay as they are.
    const detail = [accountDetail, tab?.worktree && tr("工作树 {0}", tab.worktree)].filter(Boolean).join(" · ");
    const location = tab ? `heading-${tab.id}` : "heading";
    const accountControl = tab?.cli_session_id ? (
      <SessionAccount
        accountNumbers={claudeNumbers}
        accounts={claudeProfiles.accounts}
        id={tab.cli_session_id}
        request={terminalAccountRequest}
        inline
        paused={tab.paused}
        onChanged={(view) => {
          if (view?.desktop_terminal_id && view.desktop_terminal_id !== tab.sessionId) {
            void openSessionTerminal({ id: tab.cli_session_id });
          }
        }}
      />
    ) : null;
    return <TerminalHeader tab={tab} project={tr(projectName(path, groups, tr("新项目")))} metadata={metadata}
      contentWorkspace={path} terminalDetail={detail} terminalDetailHint={tab?.claude_account_source === "default"
        ? "此终端按启动时的普通终端登录标记。若普通终端已换号，请重新打开工作会话确认身份。" : detail}
      accountControl={accountControl}
      busy={busy} onHome={() => setHome(true)} canSplit={running && tab && !tab.closed}
      onSplit={(side, anchor) => newSplit(tab, side, anchor)}
      sidebarButton={(!firstSplitPane || tab.id === firstSplitPane) && sidebarButton(paneSide(tab.id))}
      exitButton={expandButton(tab)}
      location={location} triggerRef={!tab || tab.id === active ? terminalTrigger : undefined}
      menu={terminalMenuAt(location) || terminalMenuAt(location + "-right") || terminalMenuAt(location + "-bottom")} onClose={() => closeTab(tab)} />;
  };
  const recoverEditor = async tab => {
    if (!(await confirm({ title: "重启编辑器？", body: "请先保存文件。浏览器、终端和环境会继续运行。", confirm: "重启编辑器" }))) return;
    setRecoveringEditor(true);
    try { await api("/browser/editor-restart", { workspace: tab.workspace || workspace }); notify("编辑器已恢复"); }
    catch (error) { notify(error.message); }
    finally { setRecoveringEditor(false); }
  };
  const paneTabs = tab => !dualBrowser ? browserTabs : browserTabs.filter(item =>
    item.id === tab.id || (tab.id === leftId && item.id !== rightId));
  const loginBrowsers = backgroundBrowsers.concat(tabs.filter(t => t.terminalKind === "claude-login" && !t.closed).map(t => t.browser_instance_id));
  const loginWindows = (accountDesktops.catalog?.instances || []).filter(entry =>
    entry.running && entry.browser_profile && (loginBrowsers.includes(entry.id) ||
      (enrollmentID && entry.account_id === enrollmentAccountID)));
  const enrollmentWindow = loginWindows.find(entry => entry.account_id === enrollmentAccountID);
  const browserHeader = tab => <BrowserHeader vault={passwordVault} onManageVault={() => openSettings("vault")} tab={tab} tabs={paneTabs(tab)} metadata={metadata}
    loginReturn={<LoginReturn key={tab.id + ":" + tab.document} tab={tab} windows={loginWindows}
      tabs={browserTabs} select={select} focus={entry => accountDesktops.act(entry, "focus")} />}
    vertical={browserTabLayout === "vertical"}
    ready={status.ready} busy={busy} focused={active === tab.id} compact={split} splitDrag={splitDrag}
    sidebarButton={sidebarButton(paneSide(tab.id))} exitButton={expandButton(tab)}
    triggerRef={tab.id === active ? terminalTrigger : undefined}
    location={split ? `heading-${tab.id}` : "heading"} menu={terminalMenuAt(split ? `heading-${tab.id}` : "heading")}
    back={tab.kind !== "browser-settings" && (browser.split?.history?.[tab.id]?.back ?? (tab.id === browser.active && browser.back))}
    forward={tab.kind !== "browser-settings" && (browser.split?.history?.[tab.id]?.forward ?? (tab.id === browser.active && browser.forward))}
    action={action} onSelect={select} onClose={closeTab} onRename={renameTab} onPin={pinTab} onReorder={reorder}
    onNew={newPage} onNavigate={address => navigate(tab.id, address)} onOpen={openBrowserPage}
    onNewPrivate={() => openBrowserPage(undefined, true)} onNewRegular={() => openBrowserPage(undefined, false)}
    onSettings={openBrowserSettings}
    onReload={() => tab.kind === "browser-settings" ? setBrowserSettingsRevision(value => value + 1) : action("/browser/reload", { id: tab.id })}
    onCloseBrowser={!dualBrowser || tab.id === rightId ? closeBrowser : undefined}
    downloads={downloads} onStatus={notify}
    onEditor={() => openEditor(tab.workspace || workspace)} recoveringEditor={recoveringEditor}
    onRecover={() => recoverEditor(tab)} />;
  const dialogs = (
    <>
      <AppUpdateDialog updates={appUpdates} onStatus={setStatus} />
      {dialog && (
        <Modal
          title={dialogTitle(dialog, claudeProfiles.hideNames)}
          anchor={dialog.anchor}
          onClose={dialog.pending ? undefined : () => finishDialog(false)}
          footer={
            <>
              <button disabled={dialog.pending} onClick={() => finishDialog(false)}>{tr("取消")}</button>
              {dialog.secondary && (
                <button disabled={dialog.pending} onClick={() => finishDialog("secondary")}>
                  {tr(dialog.secondary)}
                </button>
              )}
              <button className={dialog.danger ? "primary danger" : "primary"} disabled={dialog.pending} onClick={() => finishDialog(true)}>
                {tr(dialog.pending ? dialog.pendingLabel : dialog.confirm)}
              </button>
            </>
          }
        >
          <div className="modal-body">
            <p>{tr(dialog.body)}</p>
            {dialog.check && <label className="modal-check">
              <input type="checkbox" checked={Boolean(dialog.checked)} disabled={dialog.pending}
                onChange={event => {
                  if (dialogRef.current === dialog) displayDialog({ ...dialog, checked: event.target.checked });
                }} />
              <span>{tr(dialog.check)}</span>
            </label>}
            {dialog.error && <div className="error-message" role="alert"><SafetyMessage message={
              claudeProfiles.hideNames && dialog.privateTitle
                ? accountRedactor({ accounts: claudeProfiles.accounts, detected: claudeProfiles.detected, desktops: accountDesktops.catalog?.instances }, tr)(dialog.error)
                : dialog.error} /></div>}
          </div>
        </Modal>
      )}
      {quitting && (
        <Modal
          title={quitting.error ? tr("未能完成退出") : tr("正在停止环境")}
          onClose={cancelAutomaticExit}
          footer={
            <>
              <button onClick={cancelAutomaticExit}>
                {quitting.error ? tr("留在 Cage") : tr("取消自动退出")}
              </button>
              <button onClick={quitDesktopOnly}>{tr("仅退出桌面应用")}</button>
              {quitting.error && !quitting.desktopOnly && (
                <button className="primary" onClick={stopAndQuit}>
                  {tr("重试停止并退出")}
                </button>
              )}
            </>
          }
        >
          <div
            className="modal-body"
            role={quitting.error ? "alert" : "status"}
          >
            <p>
              {quitting.error ||
                (connectionError
                  ? tr("正在恢复工作台连接，恢复后会继续确认停止结果。")
                  : tr("停止完成后 Cage 会自动退出。取消自动退出只保留窗口，环境仍会停止。"))}
            </p>
            {!quitting.error && (
              <p>
                <LoaderCircle size={16} className="spin" />{" "}
                {status?.job?.running
                  ? localizeBackendMessage(status.job.message, tr)
                  : tr("正在确认环境已停止…")}
              </p>
            )}
          </div>
        </Modal>
      )}
    </>
  );
  if (fatal)
    return (
      <>
        <div className="boot-screen">
          <Shield size={36} />
          <h1>{tr("连接 Cage 工作台")}</h1>
          <p>{fatal}</p>
          <p className="muted">
            {tr("请从 Cage 应用打开，或在终端运行") + " "}<code>cage desktop</code>。
          </p>
          <button
            className="primary"
            onClick={() =>
              nativeAvailable() ? native("reconnect") : location.reload()
            }
          >
            {tr("重新连接")}
          </button>
        </div>
        {dialogs}
      </>
    );
  if (!status || !settings)
    return (
      <>
        <div className="boot-screen">
          <div className="brand-mark">C</div>
          <h1>Cage</h1>
          <p>
            <LoaderCircle size={16} className="spin" />
            {tr("正在连接工作区…")}
          </p>
        </div>
        {dialogs}
      </>
    );
  const currentSidebarMax = maxSidebarWidth(typeof window !== "undefined" ? window.innerWidth : 0);
  const startSidebarResize = (event) => {
    if (event.button !== 0 || reorderedTap(event)) return;
    event.preventDefault();
    const rtl = document.documentElement.dir === "rtl";
    sidebarDrag.current = { pointerId: event.pointerId, startX: event.clientX, startWidth: shownSidebarWidth, rtl, latest: shownSidebarWidth };
    setSidebarResizing(true);
    try { event.currentTarget.setPointerCapture(event.pointerId); } catch { /* noop */ }
  };
  const moveSidebarResize = (event) => {
    const drag = sidebarDrag.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    const width = nextSidebarWidth(drag.startWidth, event.clientX - drag.startX, drag.rtl, window.innerWidth);
    drag.latest = width;
    setSidebarWidth(width);
  };
  const finishSidebarResize = (event) => {
    const drag = sidebarDrag.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    sidebarDrag.current = null;
    setSidebarResizing(false);
    try {
      if (event.currentTarget.hasPointerCapture?.(event.pointerId)) {
        event.currentTarget.releasePointerCapture(event.pointerId);
      }
    } catch { /* noop */ }
    persist("cage-sidebar-width", drag.latest, setSidebarWidth);
  };
  const resetSidebarWidth = () => {
    persist("cage-sidebar-width", clampSidebarWidth(DEFAULT_SIDEBAR_WIDTH, window.innerWidth), setSidebarWidth);
  };
  const onSidebarResizeKeyDown = (event) => {
    const rtl = document.documentElement.dir === "rtl";
    if (event.key === "ArrowLeft" || event.key === "ArrowRight") {
      event.preventDefault();
      const step = event.key === "ArrowRight" ? SIDEBAR_WIDTH_STEP : -SIDEBAR_WIDTH_STEP;
      const width = nextSidebarWidth(shownSidebarWidth, step, rtl, window.innerWidth);
      persist("cage-sidebar-width", width, setSidebarWidth);
    } else if (event.key === "Home") {
      event.preventDefault();
      persist("cage-sidebar-width", MIN_SIDEBAR_WIDTH, setSidebarWidth);
    } else if (event.key === "End") {
      event.preventDefault();
      persist("cage-sidebar-width", maxSidebarWidth(window.innerWidth), setSidebarWidth);
    } else if (event.key === "Enter" || event.key === " ") {
      event.preventDefault();
      resetSidebarWidth();
    }
  };
  return (
    <SafetyChecklistContext.Provider value={() => setSafetyOpen(true)}>
    <div className={`app ${sidebarCollapsed ? "sidebar-collapsed" : ""}`}>
      <div
        className={`workbench-shell ${sidebarResizing ? "sidebar-resizing" : ""}`}
        style={sidebarWidth === DEFAULT_SIDEBAR_WIDTH ? undefined : { "--sidebar-width": `${shownSidebarWidth}px` }}
        inert={settingsOpen || undefined}
      >
        {!sidebarCollapsed && (
          <>
          <WorkspaceSidebar
            onClaudeAccounts={() => setManagementPage("claude-accounts")}
            claudeAccountsOpen={managementPage === "claude-accounts"}
            tailscaleOpen={managementPage === "tailscale"}
            plugins={pluginsAvailable ? { model: hostPlugins, open: pluginSidebar, page: managementPage === "plugins" ? pluginPage : null,
              onConfirm: confirm, onOpen: () => setPluginSidebar(true), onBack: leavePlugins, onPage: openPluginPage,
              pages, pageOpen: managementPage === "plugin-view" ? pluginView : "",
              floatingOpen: floatingPages.map(page => page.key), onView: openPluginView,
              desktopRunning: pluginDesktopRunning, onDesktopStop: stopPluginDesktopApp } : null}
            updateAction={<AppUpdateButton updates={appUpdates} />}
            workspace={selectedProject || status.workspace}
            projects={projects}
            projectGroups={groups}
            projectOrder={savedProjectOrder[tabLayoutKey]}
            pinnedProjects={savedProjectPins[tabLayoutKey] || []}
            projectAppearances={savedProjectAppearance[tabLayoutKey] || {}}
            tabs={displayTabs}
            sessions={cliSessions.sessions.map(session => ({ ...session,
              claudeAccountNumber: claudeNumbers.get(session.account_id) }))}
            sessionError={cliSessions.error}
            sessionRefreshing={cliSessions.loading}
            onSessionRefresh={cliSessions.refresh}
            onProjectRefresh={projectFilesCached ? refreshProjectFiles : undefined}
            projectRefreshing={projectRefreshing}
            onSessionOpen={openSessionTerminal}
            openingSession={openingSession}
            sessionOpenError={sessionOpenError}
            onSessionAccount={setSessionAccount}
            onSessionArchive={archiveSession}
            onSessionPin={pinSession}
            onSessionRename={session => setRename({id:session.id, title:session.title, session:true})}
            saved={metadata}
            active={managementPage ? "" : active}
            home={!managementPage && showHome}
            busy={busy || storageRecovery}
            ready={status.ready}
            running={running}
            runtimeLabel={runtimeLabel}
            network={network}
            onHome={() => { setManagementPage(""); setDesktopOpen(false); setHome(true); }}
            onOpenProject={(path = "") => setProjectDialog({ path })}
            onSelect={select}
            onClose={closeTab}
            onRename={renameTab}
            onPin={pinTab}
            onDismissEndedTerminals={dismissEndedTerminals}
            onStopRunningTerminals={stopRunningTerminals}
            splitDrag={splitDrag}
            onProjectReorder={order => persist("cage-sidebar-project-order",
              { ...savedProjectOrder, [tabLayoutKey]: order }, setSavedProjectOrder)}
            onProjectPin={path => persist("cage-sidebar-project-pins",
              { ...savedProjectPins, [tabLayoutKey]: togglePinnedProject(savedProjectPins[tabLayoutKey], path) }, setSavedProjectPins)}
            onProjectRename={path => setRename({ id: path, title: projectName(path, groups), project: true, error: "" })}
            onProjectAppearance={(path, value) =>
              updateProjectAppearance([path], value)}
            onProjectEdit={path => setProjectDialog({ path, mode: "edit" })}
            onProjectRemove={path => setProjectDialog({ path, mode: "remove" })}
            onSessionReorder={(path, order) => changeTabMetadata({ ...metadata,
              sessionOrder: { ...metadata.sessionOrder, [path]: order } })}
            onProjectSelect={setSelectedProject}
            onNewTerminal={newTerminal}
            terminalMenuAt={terminalMenuAt}
            onBrowser={openBrowser}
            onTailscale={() => {
              setManagementPage("tailscale");
              if (window.matchMedia("(max-width: 520px)").matches) setSidebarCollapsed(true);
            }}
            desktopOpen={!managementPage && desktopOpen}
            onClaudeWeb={() => openBrowserPage("https://claude.ai/")}
            defaultDesktopRunning={defaultDesktopRunning}
            onDefaultDesktopStop={stopDefaultDesktop}
            accountDesktops={status.account_desktops_supported ? accountDesktops : null}
            onDesktopRename={claudeProfiles.hideNames ? undefined : (desktop) => setRename({ id: desktop.id, title: desktop.label || "", desktop: true })}
            onClaudeDesktop={async () => {
              const catalog = accountDesktops.catalog || await accountDesktops.refresh(true);
              const target = fallbackDesktopInstance(catalog);
              if (target) {
                void accountDesktops.act(target, "start");
                return;
              }
              if (catalog?.default_removed) return;
              accountDesktops.clear();
              setManagementPage("");
              setHome(false);
              setDesktopOpen(true);
            }}
            onEditor={openEditor}
            onSettings={openSettings}
            onAccountConfirm={confirm}
            onAccountStatus={notify}
            onSafety={() => setSafetyOpen(true)}
            onCollapse={() =>
              persist("cage-sidebar-collapsed", true, setSidebarCollapsed)
            }
          />
          <div
            className="sidebar-resize-handle"
            role="separator"
            tabIndex={0}
            aria-orientation="vertical"
            aria-label={tr("调整侧栏宽度")}
            aria-valuemin={MIN_SIDEBAR_WIDTH}
            aria-valuemax={currentSidebarMax}
            aria-valuenow={shownSidebarWidth}
            onPointerDown={startSidebarResize}
            onPointerUpCapture={rememberDragRelease}
            onPointerMove={moveSidebarResize}
            onPointerUp={finishSidebarResize}
            onPointerCancel={finishSidebarResize}
            onDoubleClick={resetSidebarWidth}
            onKeyDown={onSidebarResizeKeyDown}
          />
          </>
        )}
        <div className="workbench-main">
          {!managementPage && showHome && (sidebarCollapsed || busy) && (
            <div className="home-floating-chrome">
              {sidebarButton()}
              {busy && <div className="progress-line" />}
            </div>
          )}
          {shouldShowBrowserError({ browserError, browserVisible, managementPage, running, connectionError }) && <div className="connection-banner" role="status">
            <span>{tr("客机浏览器暂时无法连接。")}{browserError}</span>
            <button onClick={() => refreshStatus.current?.()}>{tr("重试")}</button>
          </div>}
          {connectionError && (
            <div className="connection-banner" role="alert">
              {tr("工作台连接中断，后台状态暂时未知。")}
              <button
                onClick={() =>
                  nativeAvailable() ? native("reconnect") : location.reload()
                }
              >
                {tr("重新连接工作台")}
              </button>
            </div>
          )}
          {managementPage && (
            <main className="management-page" aria-labelledby={managementPage + "-title"}>
              {!pluginDesktopOpen && (
                <header className="chrome management-header">
                  {sidebarButton()}
                  <h1 id={managementPage + "-title"} tabIndex={-1}>{managementPage === "tailscale" ? "Tailscale" : managementPage === "plugins" && pluginPage ? pluginPageTitle(hostPlugins, pluginPage) : managementPage === "plugin-view" ? openPage?.title || tr("插件页面") : tr("Claude 账号管理")}</h1>
                </header>
              )}
              <div className="management-content">
                {pluginDesktopOpen ? <PluginDesktopApp key={`${currentClient.connection_id || "local"}:${pluginView}`}
                  titleId={managementPage + "-title"}
                  autoStart={!pluginDesktopStopped[openPage.key]}
                  refreshSignal={pluginDesktopSignal}
                  onRunningChange={(isRunning) => handlePluginDesktopRunning(openPage.key, isRunning)}
                  onInstanceChange={(id) => setPluginDesktopInstance((prev) => id ? { key: openPage.key, id } : prev?.key === openPage.key ? null : prev)}
                  onControl={handlePluginDesktopControl}
                  plugin={openPage.plugin} app={openPage.app} status={status} uploads={desktopFiles.uploads} visible={!settingsOpen && windowVisible}
                  keyboard={status.keyboard} systemClipboard={browser.capabilities?.systemClipboard !== false}
                  onStatus={notify} onFallback={(text, message) => setTransfer({ text, message })} onConfirm={confirm} onDetails={() => setDetails(true)}
                  onProjectOpened={async () => { await refreshSettings(); await refreshStatus.current?.(); }} />
                : managementPage === "plugin-view" && pluginView.startsWith("app:") ? <p>{tr("此环境不支持")}</p>
                : managementPage === "plugin-view" ? <PluginView key={`${currentClient.connection_id || "local"}:${pluginView}`} plugin={openPage?.plugin || pluginView.split("/")[0]} view={openPage?.view || { id: pluginView.split("/")[1] || "" }}
                  onConfirm={confirm} onNotify={notify} onOpenUrl={async url => Boolean(await openBrowserPage(url, false))} />
                : managementPage === "plugins" ? pluginPage && <HostPluginsPanel model={hostPlugins} page={pluginPage} onPage={openPluginPage} status={status} onConfirm={confirm} /> : managementPage === "tailscale" ? <TailscalePanel status={status}
                  onOpenBrowser={async url => Boolean(await openBrowserPage(url, false))}
                  onOpenLogin={async (value) => {
                    const tab = await openBrowserPage(value.auth_url, false);
                    if (tab?.id) setTailnetLogin({ tabId: tab.id, returnID: value.return_id });
                    return Boolean(tab?.id);
                  }}
                  onConfirm={confirm} onInstall={async () => {
                    await action("/tailscale/install", {});
                  }} /> : <ClaudeAccountsPanel proxySources={proxy?.sources || []} accountBrowsers={status.account_desktops_supported} desktopNetwork={status.account_networks_supported ?? status.account_desktops_supported} store={claudeProfiles} tabs={tabs} onConfirm={confirm}
                  running={status.vm_running} environmentBusy={busy || storageRecovery}
                  returnToLogin={enrollmentWindow && (() => accountDesktops.act(enrollmentWindow, "focus"))}
                  login={authorizeAccount} enrollmentID={enrollmentID} cancelLogin={cancelAccountLogin} openAccountBrowser={openAccountBrowser}
                  onLoginTab={showLoginTab} onStatus={notify} terminalVisible={windowVisible && !settingsOpen} />}
              </div>
            </main>
          )}
          <main className={`workspace ${split || visibleTerminalTree ? "workspace-split" : ""}`} ref={workspaceBox} hidden={Boolean(managementPage)}
            style={{ "--split-left": `${100 * (dualBrowser && nativeSplit?.fraction || 0.5)}%` }}>
            {dropTarget && <div aria-hidden="true" className={`split-drop split-${dropTarget.side}`} style={dropTarget.style}>
              {dropTarget.pane
                ? { left: tr("向左拆分"), right: tr("向右拆分"), top: tr("向上拆分"), bottom: tr("向下拆分") }[dropTarget.side]
                : dropTarget.side === "left" ? tr("放到左侧") : tr("放到右侧")}
            </div>}
            {!storageRecovery && desktopOpen && <DesktopPanes
              ref={accountDesktopControl}
              defaultControl={remote}
              onActivePane={setActiveDesktopPane}
              model={accountDesktops}
              proxySources={proxy?.sources || []}
              authorizeAccount={authorizeAccount}
              enrollmentID={enrollmentID}
              enrollmentAccountID={enrollmentAccountID}
              loginBrowsers={loginBrowsers}
              cancelLogin={cancelAccountLogin}
              ready={Boolean(status.ready)}
              visible={!settingsOpen && !managementPage}
              windowVisible={windowVisible}
              keyboard={status.keyboard}
              systemClipboard={browser.capabilities?.systemClipboard !== false}
              uploads={desktopFiles.uploads}
              status={status}
              onProjectOpened={async () => { await refreshSettings(); await refreshStatus.current?.(); }}
              onStatus={notify}
              onFallback={(text, message) => setTransfer({ text, message })}
              onDetails={() => setDetails(true)}
              renderDefault={(focused) => <ClaudeDesktop
                uploads={desktopFiles.uploads}
                onProjectOpened={async () => { await refreshSettings(); await refreshStatus.current?.(); }}
                status={status} visible={!settingsOpen && !managementPage} remoteRef={remote} focused={focused}
                onStatus={notify} onFallback={(text, message) => setTransfer({ text, message })}
                onDetails={() => setDetails(true)}
                refreshSignal={defaultDesktopSignal}
                autoStart={!defaultDesktopStopped}
                onRunningChange={handleDefaultDesktopRunning}
              />}
            />}
            {status.environment_update_required && !busy && (
              <div className="environment-update-banner" role="status">
                <span>{status.environment_update_error || tr("环境组件需要更新。请先保存编辑器中的文件。")}</span>
                <button onClick={() => openSettings("project")}>{tr("查看并更新")}</button>
              </div>
            )}
            {!storageRecovery && (status.vm_running || terminal) && (
              <>
                {(browserVisible || retainBrowser) && (
                  <section hidden={!browserVisible} className={`pane-lane browser-lane ${browserTabLayout === "vertical" ? "vertical-browser" : ""} ${dualBrowser ? "" : "split-" + paneSide(webPanes[0]?.id)}`}>
                    {browserTabLayout === "vertical" && <BrowserTabRail tabs={browserTabs} metadata={metadata}
                      active={liveBrowser?.id} ready={status.ready} busy={busy} splitDrag={splitDrag}
                      sidebarButton={sidebarButton(paneSide(webPanes[0]?.id))}
                      onSelect={select} onClose={closeTab} onRename={renameTab} onPin={pinTab} onReorder={reorder}
                      onNew={newPage} />}
                    <div className="browser-headers">{webPanes.map(tab =>
                      <div key={paneSide(tab.id) || "single"} className="browser-header-cell" data-focused={active === tab.id}
                        onPointerDownCapture={() => focusHeader(tab)} onFocusCapture={() => focusHeader(tab)}>
                        {browserHeader(tab)}
                      </div>)}</div>
                    <div className="pane-body" onPointerDownCapture={() => {
                      if (!dualBrowser && liveBrowser?.id !== active) focusHeader(liveBrowser);
                    }}>
                      {status.ready && liveBrowser?.kind === "browser-settings" && <BrowserSettingsPage
                        key={`${liveBrowser.id}:${browserSettingsRevision}`} tab={liveBrowser} tabs={tabs}
                        currentHome={settings.browser_home_url} layout={browserTabLayout}
                        onLayoutChange={value => persist("cage-browser-tab-layout", value, setBrowserTabLayout)}
                        onSectionChange={openBrowserSettings}
                        onSaved={next => setSettings(previous => ({ ...previous, ...next }))}
                        onInternal={openInternalPage} onOpenPage={openSettingsPageResult} onConfirm={confirm} />}
                      {status.ready && <RemoteView ref={remote} retainWhileHidden={retainBrowser} visible={Boolean(liveBrowserVisible && !settingsOpen && liveBrowser?.kind !== "browser-settings")}
                        copyScope={webPanes.map(tab => `${tab.id}:${tab.document || ""}`).join("|")}
                        focused={dualBrowser || liveBrowser?.id === active} keyboard={status.keyboard}
                        systemClipboard={browser.capabilities?.systemClipboard !== false}
                        tabId={liveBrowser?.id} onStatus={notify}
                        onFallback={(text, message) => setTransfer({ text, message })} />}
                      {!status.ready && <div className="view-overlay">
                        <RefreshCw /><h3>{tr("浏览器连接暂时不可用")}</h3>
                        <p>{tr("环境和终端仍可运行；恢复浏览器不会停止现有终端。")}</p>
                        <button className="primary" disabled={busy} onClick={() => startEnvironment({})}>{tr("恢复浏览器")}</button>
                      </div>}
                      {status.ready && !splitReady && <div className="view-overlay">{tr("正在调整浏览器布局…")}</div>}
                    </div>
                  </section>
                )}
                <TerminalSplitView tree={visibleTerminalTree} active={active}
                  visible={!desktopOpen && !showHome && (terminal || panes.some(pane => pane.kind === "terminal"))}
                  onResize={(id, ratio) => setTerminalGroups(previous => resizeTerminalSplit(previous, id, ratio))}>
                  {positions => tabs.filter(t => t.kind === "terminal").map(tab => {
                    const bounds = positions?.get(tab.id);
                    const visible = !desktopOpen && !showHome && (positions ? Boolean(bounds) : panes.some(pane => pane.id === tab.id));
                    return <section key={tab.id} className={`pane-lane terminal-lane split-${paneSide(tab.id)}`}
                      style={bounds && { ...bounds, right: "auto", bottom: "auto" }}
                      data-terminal-pane={tab.id} data-focused={active === tab.id} hidden={!visible}
                      onPointerDownCapture={event => { if (!event.target.closest("button, input, select")) focusHeader(tab); }}
                      onFocusCapture={event => { if (event.target.closest(".terminal-host")) focusHeader(tab); }}>
                      {visible && terminalHeader(tab, positions?.keys().next().value)}
                      <div className="pane-body">
                        <TerminalView
                          session={{ ...tab, id: tab.sessionId, paused: !tab.closed && cliSessions.sessions.some(s => s.id === tab.cli_session_id && s.paused) }}
                          onContinued={cliSessions.continued}
                          onLoginTab={showLoginTab}
                          onControls={(control) =>
                            control
                              ? terminalControls.current.set(tab.id, control)
                              : terminalControls.current.delete(tab.id)
                          }
                          visible={visible && windowVisible && !settingsOpen && !managementPage}
                          focused={active === tab.id}
                          onStatus={notify}
                          onAccountChanged={view => { if (view?.desktop_terminal_id && view.desktop_terminal_id !== tab.sessionId) void openSessionTerminal({id:tab.cli_session_id}); }}
                        />
                      </div>
                    </section>;
                  })}
                </TerminalSplitView>
              </>
            )}
            {showHome && (
              <div className="welcome">
                <div className="welcome-content">
                  <img className="welcome-logo" src={logo} alt="Cage" />
                  {storageRecovery ? <>
                    <h1>{tr("环境存储需要恢复")}</h1>
                    <p className="welcome-subtitle"><SafetyMessage message={status.storage_recovery.error} /></p>
                    <p className="field-help">{tr("在设置中恢复环境存储后，再启动浏览器和终端。诊断包可以从同一页面导出。")}</p>
                    <button className="primary" onClick={() => openSettings("project")}>{tr("恢复环境存储")}</button>
                  </> : status.storage_missing && status.local_vm_storage && !isRemoteClient() ? <>
                    <h1>{tr("环境目录已不存在")}</h1>
                    <p className="welcome-subtitle">{tr("这台电脑上的登录状态还在。请选择一个还在的本地文件夹，Cage 会在那里重新创建环境。原来的环境数据无法恢复。")}</p>
                    <EnvironmentStorage status={status} onConfirm={confirm} />
                  </> : setupProgress ? <>
                    <h1>{status.job.error ? tr("环境安装未完成") : tr("正在安装 Cage 环境")}</h1>
                    <SetupProgress job={status.job} onDetails={() => setDetails(true)}
                      onStop={stop} onRetry={() => startEnvironment(status.job.kind === "guest-install" ? { guest_system: status.job.setup_progress.system } : {})} disconnected={Boolean(connectionError)} />
                  </> : <>
                  <h1>
                    {busy
                      ? status.job.kind === "stop"
                        ? tr("正在停止 Cage 环境")
                        : status.job.kind === "storage"
                          ? tr("正在调整环境存储")
                        : status.job.kind === "project"
                          ? tr("正在打开项目")
                          : tr("正在准备 Cage 环境")
                      : running
                        ? !status.ready
                          ? tr("Cage 环境正在连接")
                          : tr("Cage 环境已就绪")
                        : setupProxy
                          ? tr("为 Claude 准备独立工作区")
                          : "Claude Cage"}
                  </h1>
                  {/* One line under the title holds the job or connection
                      state, or else the steps while the environment is
                      stopped, so starting does not move the card. */}
                  <div className="welcome-status">
                  {busy || (running && (!status.ready || network.mode !== "open")) ? (
                    <p className="welcome-subtitle">
                      <SafetyMessage message={busy
                        ? localizeBackendMessage(status.job.message, tr)
                        : !status.ready
                          ? status.environment_update_error || "浏览器连接尚未就绪，可以恢复连接或继续使用终端。"
                          : status.network_interruption && !status.network_paused
                            ? interruptionReason(status.network_interruption, tr)
                            : tr("{0}。终端与本地文件仍可使用。", tr(network.label))} />
                    </p>
                  ) : !running && (setupProxy || !projects.length) && (
                    <ol className="onboarding-steps" aria-label={tr("开始使用 Cage")}>
                      {["配置代理", "启动环境", "开始工作"].map(
                        (label, index) => (
                          <li
                            key={label}
                            aria-current={
                              index === (setupProxy ? 0 : 1)
                                ? "step"
                                : undefined
                            }
                          >
                            <span>{index + 1}</span>
                            {tr(label)}
                          </li>
                        ),
                      )}
                    </ol>
                  )}
                  </div>
                  <div className="start-project-box">
                    <div className="start-project-row">
                      <div className="environment-summary">
                        <span className="environment-shield-badge" aria-hidden="true">
                          <EnvironmentShield
                            healthy={status.ready && network.mode === "open"}
                            size={20}
                          />
                        </span>
                        <span className="environment-summary-copy">
                          <strong>{tr("Cage 隔离环境")}</strong>
                          <small className="environment-status-line">
                            <i className={`status-dot ${network.mode}`} />
                            {busy
                              ? runtimeLabel
                              : running
                                ? tr(network.label)
                                : setupProxy
                                  ? tr("等待配置代理")
                                  : tr("环境已停止")}
                          </small>
                        </span>
                      </div>
                      <button
                        className="primary"
                        ref={showHome ? terminalTrigger : undefined}
                        data-terminal-location="start"
                        disabled={busy || Boolean(connectionError) || (!running && !setupProxy &&
                          ((!account?.guest_system && status.local_vm_storage && !isRemoteClient() && guestSystem === undefined) || !validGuestChoice(guestSystem)))}
                        onClick={(event) => {
                          if (!running && setupProxy) openSettings("network");
                          else if (!running || !status.ready)
                            startEnvironment(!running && guestSystem ? { guest_system: guestSystem.guest_system } : {});
                          else if (!workspace)
                            setProjectDialog({ path: "" });
                          else newTerminal(workspace, event.currentTarget);
                        }}
                      >
                        {busy ? (
                          <LoaderCircle size={16} className="spin" />
                        ) : !running && setupProxy ? (
                          <Globe2 size={16} />
                        ) : !running ? (
                          <Power size={16} />
                        ) : !status.ready ? (
                          <RefreshCw size={16} />
                        ) : !workspace ? (
                          <FolderOpen size={16} />
                        ) : (
                          <TerminalSquare size={16} />
                        )}
                        {busy
                          ? tr("正在处理…")
                          : !running
                            ? setupProxy
                              ? tr("配置网络与代理")
                              : guestSystem?.pending ? tr("继续安装") : tr("启动 Cage 环境")
                            : !status.ready
                              ? tr("恢复浏览器")
                              : !workspace
                                ? tr("打开项目")
                                : tr("新建终端")}
                      </button>
                    </div>
                    {!busy && !running && !account?.guest_system && status.local_vm_storage && !isRemoteClient() && <GuestSystemPicker system={guestSystem} onChange={setGuestSystem} />}
                    {terminalMenuAt("start")}
                  </div>
                  </>}
                  {status.project_error && (
                    <div className="start-error" role="alert">
                      <strong>{tr("部分项目文件夹尚未连接")}</strong>
                      <p>{tr("环境和浏览器可继续使用。")}</p>
                      {status.project_errors?.length ? (
                        <ul className="project-connection-errors">
                          {status.project_errors.map(({ path, message, recovery }) => (
                            <li key={path}>
                              <strong>{tr(projectName(path, groups))}</strong>
                              <span className="project-error-path">{path}</span>
                              <p>{tr(message)}</p>
                              <ProjectRecovery recovery={recovery} disabled={!status.ready || busy}
                                onRetry={() => setProjectDialog({ path })} onSettings={() => openSettings("project")} />
                            </li>
                          ))}
                        </ul>
                      ) : <p>{tr(status.project_error)}</p>}
                    </div>
                  )}
                  {status.abandoned_guests?.length > 0 && (
                    <div className="start-error" role="status">
                      <strong>{status.abandoned_guests.map(name => ({ macos: "macOS", windows: "Windows", ubuntu: "Ubuntu" })[name] || name).join(" / ")}{" " + tr("客机已不再支持")}</strong>
                      <p>{tr("原有客机数据仍原样保留在磁盘上，未做任何改动；如不再需要，可以手动删除。")}</p>
                      {status.abandoned_environment && !running && status.local_vm_storage && !isRemoteClient() && (
                        <button
                          className="text-button"
                          disabled={busy}
                          onClick={async () => {
                            if (await confirm({
                              title: tr("保留旧 Ubuntu 环境并新建 Debian？"),
                              body: tr("旧 Ubuntu 环境会原样移到数据目录的 state/guests-removed 文件夹，不删除任何文件。随后 Cage 下载并创建新的 Debian 环境；旧环境里的文件和登录状态不会带到新环境。"),
                              confirm: tr("保留并新建 Debian"),
                            })) startEnvironment({ set_aside_abandoned: true });
                          }}
                        >
                          {tr("保留旧 Ubuntu 环境并新建 Debian")}
                        </button>
                      )}
                    </div>
                  )}
                  {!storageRecovery && !setupProgress && status.job?.error && (
                    <div className="start-error" role="alert">
                      <strong>{status.job.message ? localizeBackendMessage(status.job.message, tr) : tr("本次操作未完成")}</strong>
                      <p><SafetyMessage message={status.job.error} /></p>
                      {running && status.job.error.includes("客机磁盘空间不足") && (
                        <button onClick={() => openSettings("project")}>{tr("查看客机磁盘用量")}</button>
                      )}
                      {status.can_restore && (
                        <button
                          className="text-button"
                          onClick={() => openSettings("project")}
                        >
                          {tr("查看恢复选项")}
                        </button>
                      )}
                    </div>
                  )}
                  {!setupProgress && status.job?.log && (busy || Boolean(status.job?.error) || !running || !status.ready) && (
                    <button
                      className="text-button details-link"
                      onClick={() => setDetails(true)}
                    >
                      {tr("查看操作详情")}
                    </button>
                  )}
                </div>
              </div>
            )}
          </main>
          <footer className="status-bar">
            {sidebarCollapsed && (pluginDesktopOpen || (!managementPage && desktopOpen && !storageRecovery)) && (
              <span className="desktop-sidebar-reveal" title={tr("展开侧栏")}>{sidebarButton()}</span>
            )}
            {sidebarCollapsed && <AppUpdateButton updates={appUpdates} />}
            <button onClick={() => setSafetyOpen(true)} title={tr("网络与隔离检查")}>
              <EnvironmentShield
                size={14}
                healthy={status.ready && network.mode === "open"}
              />
              <span>{running ? tr(network.label) : tr("网络检查")}</span>
            </button>
            <span className="status-divider" />
            <button onClick={() => openSettings("network")}>
              <MapPin size={12} />
              <span className={!networkWait && !status.network_error && (status.location || status.safety?.exit_ip) ? "status-network-value" : undefined}>
                {networkWait
                  ? localizeBackendMessage(networkWait, tr)
                  : status.network_error
                  ? tr("出口待确认")
                  : status.location || status.safety?.exit_ip
                    ? [
                        status.safety?.exit_ip || status.location?.ip,
                        status.location?.country,
                        status.location?.city,
                      ].filter(Boolean).join(" · ")
                    : tr("指定代理出口")}
              </span>
            </button>
            <span className="status-divider" />
            <button onClick={() => openSettings("region")}>
              <Clock3 size={12} />
              {settings.timezone}
              {settings.auto_timezone ? " " + tr("· 自动") : ""}
            </button>
            <span className="status-divider" />
            <NetworkLatency
              key={`${proxy?.selected}:${proxy?.revision}:${running}:${busy}:${Boolean(connectionError)}`}
              enabled={running && !busy && !connectionError}
              revision={proxy?.revision}
              selected={proxy?.selected}
            />
            <NetworkSpeed
              key={`speed:${proxy?.selected}:${proxy?.revision}:${running}:${busy}:${Boolean(connectionError)}`}
              enabled={running && !busy && !connectionError && windowVisible}
            />
            {/* Messages sit in the free space and grow toward the start, so the
                clock and controls after them keep their place as text changes. */}
            <span className="status-spacer">
              <span className={`status-feedback${toast ? " transient" : ""}${toast && toastTone ? ` ${toastTone}` : ""}`} role="status">
                <SafetyMessage message={toast ||
                  (busy
                    ? status.job.message
                    : running
                      ? status.ready
                        ? isRemoteClient() ? "文件保存在云端" : ""
                        : "环境运行中 · 浏览器待恢复"
                      : "")} />
              </span>
              {status.job?.log && (
                <button title={tr("操作详情")} onClick={() => setDetails(true)}>
                  <MoreHorizontal size={15} />
                </button>
              )}
            </span>
            <MicrophoneIndicator mic={mic} />
            <AudioControls audio={audio} />
            <EnvironmentClock timezone={settings.timezone} clock12Hour={settings.clock_12_hour} />
            {(running || busy) && (
              <button
                onClick={stop}
                disabled={
                  Boolean(startRequest) || (status?.job?.kind === "stop" && busy)
                }
                title={tr("停止当前环境")}
              >
                <Power size={12} />
                <span>{tr("停止环境")}</span>
              </button>
            )}
          </footer>
        </div>
        {floatingPages.map((page, index) => (
          <FloatingPluginView
            key={`${clientConnectionId}:${page.key}`}
            page={page}
            stackIndex={index}
            zIndex={18}
            onFocus={() => focusFloatingPluginView(page.key)}
            onClose={() => closeFloatingPluginView(page.key)}
            onConfirm={confirm}
            onNotify={notify}
            onOpenUrl={async url => Boolean(await openBrowserPage(url, false))}
          />
        ))}
      </div>
      <BrowserUploads requests={status.ready ? browser.uploads : []} onStatus={notify} />
      {settingsOpen && (
        <SettingsPanel
          current={settings}
          status={status}
          workspace={workspace}
          initialSection={settingsSection}
          onClose={() => setSettingsOpen(false)}
          onSaved={refreshSettings}
          onConfirm={confirm}
        />
      )}
      {projectDialog && (
        <ProjectDialog
          current={settings}
          status={status}
          initialPath={projectDialog.path}
          initialMode={projectDialog.mode || "browse"}
          onClose={() => setProjectDialog(null)}
          onSettings={() => { setProjectDialog(null); openSettings("project"); }}
          onOpened={openedProject}
          onSaved={savedProject}
          onRemoved={async (removed, workspace) => {
            const members = groups.find(group => group.workspace === removed)?.folders || [removed];
            const currentPins = savedProjectPins[tabLayoutKey] || [];
            if (currentPins.some(path => members.includes(path))) {
              persist("cage-sidebar-project-pins",
                { ...savedProjectPins, [tabLayoutKey]: currentPins.filter(path => !members.includes(path)) },
                setSavedProjectPins);
            }
            const currentOrder = savedProjectOrder[tabLayoutKey] || [];
            if (currentOrder.some(path => members.includes(path))) {
              persist("cage-sidebar-project-order",
                { ...savedProjectOrder, [tabLayoutKey]: currentOrder.filter(path => !members.includes(path)) },
                setSavedProjectOrder);
            }
            updateProjectAppearance(members, { color: "", icon: "" });
            await refreshSettings();
            await refreshStatus.current?.();
            if (members.includes(selectedProject)) setSelectedProject(workspace);
          }}
        />
      )}
      {renameAfterPrivacyChange(rename, claudeProfiles.hideNames) && (
        <Modal
          title={rename.project ? tr("重命名项目") : rename.desktop ? tr("重命名 Desktop") : tr("重命名标签")}
          onClose={rename.saving ? undefined : () => setRename(null)}
          footer={
            <>
              <span className="save-note">{tr("仅修改工作台中显示的名称")}</span>
              <button disabled={rename.saving} onClick={() => setRename(null)}>{tr("取消")}</button>
              <button
                className="primary"
                form="rename-tab"
                type="submit"
                disabled={!rename.title.trim() || rename.saving}
              >
                {tr("保存名称")}
              </button>
            </>
          }
        >
          <form
            className="modal-body project-form"
            id="rename-tab"
            onSubmit={async (event) => {
              event.preventDefault();
              if (!rename.title.trim() || rename.saving) return;
              if (rename.project) {
                const group = groups.find(item => item.workspace === rename.id) || { workspace: rename.id, folders: [rename.id] };
                setRename((current) => current && { ...current, saving: true, error: "" });
                try {
                  await api("/projects/save", {
                    workspace: group.workspace,
                    name: rename.title.trim(),
                    folders: group.folders,
                  });
                  await refreshStatus.current?.();
                  setRename(null);
                } catch (error) {
                  setRename((current) => current && { ...current, saving: false, error: error.message });
                }
                return;
              }
              if (rename.desktop) {
                setRename((current) => current && { ...current, saving: true });
                try {
                  await accountDesktops.rename({ id: rename.id }, rename.title.trim());
                  setRename(null);
                } catch (error) {
                  setRename((current) => current && { ...current, saving: false });
                  notify(error.message);
                }
                return;
              }
              if (rename.session) {
                try {
                  await api("/cli/sessions/" + rename.id + "/metadata", {title:rename.title.trim()});
                  sessionsChanged(); setRename(null);
                } catch (error) { notify(error.message); }
                return;
              }
              const tab = tabs.find(tab => tab.id === rename.id);
              if (tab?.cli_session_id) {
                try {
                  await updateSharedMetadata(tab, {title:rename.title.trim()});
                  setRename(null);
                } catch (error) { notify(error.message); }
                return;
              }
              changeTabMetadata({
                ...metadata,
                [rename.id]: {
                  ...metadata[rename.id],
                  title: rename.title.trim(),
                },
              });
              setRename(null);
            }}
          >
            <label htmlFor="tab-title">{rename.project ? tr("项目名称") : rename.desktop ? tr("Desktop 名称") : tr("标签名称")}</label>
            <input
              id="tab-title"
              // Modal focuses this first field after recording the trigger
              // (pencil, menu item or F2 row) so closing can restore focus.
              disabled={rename.saving}
              maxLength={100}
              value={rename.title}
              onChange={(event) =>
                setRename({ ...rename, title: event.target.value, error: "" })
              }
            />
            {rename.error && (
              <div className="error-message" role="alert">
                <SafetyMessage message={rename.error} />
              </div>
            )}
          </form>
        </Modal>
      )}
      {sessionAccount && (
        <Modal
          title={tr("用其他账号继续")}
          onClose={() => setSessionAccount(null)}
          footer={<button onClick={() => setSessionAccount(null)}>{tr("关闭")}</button>}
        >
          <div className="modal-body">
            <SessionAccount
              accountNumbers={claudeNumbers}
              accounts={claudeProfiles.accounts}
              id={sessionAccount.id}
              request={desktopSessionRequest}
              defaultOpen
              onChanged={async (view) => {
                sessionsChanged();
                if (view?.desktop_terminal_id) {
                  try {
                    const terminals = await api("/terminals");
                    const terminal = terminals.find(item => item.id === view.desktop_terminal_id && item.cli_session_id === sessionAccount.id);
                    if (terminal) showTerminal(terminal);
                  } catch (error) { notify(error.message); }
                  setSessionAccount(null);
                }
              }}
            />
          </div>
        </Modal>
      )}
      {transfer && (
        <Modal
          title={tr("文本传递")}
          onClose={() => setTransfer(null)}
          footer={
            <>
              <span className="save-note">{tr("仅在你的操作下传递文本")}</span>
              <button onClick={() => setTransfer(null)}>{tr("关闭")}</button>
              <button
                className="primary"
                onClick={() => {
                  const controller = resolveTextTransferTarget({
                    pluginDesktopOpen,
                    desktopOpen,
                    pluginDesktopControl: pluginDesktopControl.current,
                    accountDesktopControl: accountDesktopControl.current,
                    remoteControl: remote.current,
                  });
                  if (controller?.pasteText(transfer.text)) setTransfer(null);
                  else if ((!desktopOpen && !pluginDesktopOpen) || !controller) notify(tr("粘贴连接未就绪，请重新连接画面后重试"));
                }}
              >
                {tr("粘贴到 Cage")}
              </button>
            </>
          }
        >
          <div className="modal-body">
            <p>{tr(transfer.message)}</p>
            <textarea
              aria-label={tr("待传递文本")}
              className="transfer-text"
              value={transfer.text}
              onChange={(e) =>
                setTransfer({ ...transfer, text: e.target.value })
              }
            />
          </div>
        </Modal>
      )}
      {details && (
        <Modal title={tr("操作详情")} wide onClose={() => setDetails(false)}>
          <div className="modal-body">
            <p><SafetyMessage message={status.job.message} /></p>
            {status.job.error && (
              <div className="error-message"><SafetyMessage message={status.job.error} /></div>
            )}
            <pre className="job-log">{status.job.log || tr("暂无日志")}</pre>
          </div>
        </Modal>
      )}
      {safetyOpen && (
        <SafetyPanel
          status={
            connectionError
              ? {
                  ...status,
                  safety: {
                    ...status.safety,
                    gate: null,
                    error: "控制服务连接中断，无法确认当前外网状态",
                  },
                }
              : status
          }
          onClose={() => setSafetyOpen(false)}
          onSettings={openSettings}
          onOpenPage={openBrowserPage}
          onConfirm={confirm}
        />
      )}
      {dialogs}
      <HostApprovalOverlay
        connectionKey={`${getClientContext().mode}:${getClientContext().connection_id}:${getClientContext().connection?.state || ""}`}
      />
    </div>
    </SafetyChecklistContext.Provider>
  );
}
export default function Workbench() {
  return <AccountProvider><AppearanceProvider><AccountGate><InitializationGate><App /></InitializationGate></AccountGate></AppearanceProvider></AccountProvider>;
}
