export const desktopTitle = (a) =>
  a.number ? `#${String(a.number).padStart(2, "0")} ${a.label}` : a.label;

export function addDesktopBeside(panes, account, defaultEntry) {
  const current = panes.length ? panes : defaultEntry ? [defaultEntry] : [];
  if (current.some((pane) => pane.id === account.id)) return current;
  if (account.id === "default") return [account, ...current.slice(0, 1)];
  return current.length ? [current[0], account] : [account];
}

export function removeDesktopPane(panes, id) {
  const next = panes.filter((pane) => pane.id !== id);
  if (next.length === 1 && next[0].id === "default") return [];
  return next;
}

export function pasteActiveDesktopPane({ activePaneID, defaultControl, controls, text, onUnavailable }) {
  const target = activePaneID === "default" ? defaultControl : controls?.get(activePaneID);
  if (target?.pasteText(text)) return true;
  onUnavailable?.();
  return false;
}

export function activeDesktopPaneID(panes, focusedID = "") {
  if (!Array.isArray(panes) || !panes.length) return "default";
  return panes.some((pane) => pane.id === focusedID)
    ? focusedID
    : panes[panes.length - 1].id;
}

export function hasDefaultDesktop(catalog) {
  if (!catalog) return true;
  return !catalog.default_removed && !catalog.redirects?.default;
}

export function desktopInstances(catalog) {
  return (catalog?.instances ?? catalog?.accounts ?? []).filter(item => !item.browser_standalone);
}

export function visibleDesktopCount(catalog) {
  const instances = desktopInstances(catalog);
  const others = instances.filter((item) => item.id !== "default");
  return (hasDefaultDesktop(catalog) ? 1 : 0) + others.length;
}

export function canDeleteDesktop(catalog) {
  return Boolean(catalog?.supported) && visibleDesktopCount(catalog) > 1;
}

export function isMultiDesktopMode(catalog) {
  return Boolean(catalog?.supported) && visibleDesktopCount(catalog) > 1;
}

export function soleDesktopInstance(catalog) {
  if (isMultiDesktopMode(catalog)) return null;
  const instances = desktopInstances(catalog);
  if (hasDefaultDesktop(catalog)) {
    return instances.find((item) => item.id === "default") || { id: "default", number: 0, label: "" };
  }
  return instances.find((item) => item.id !== "default") || null;
}

export function flatDesktopTooltip(instance, defaultLabel = "默认 Desktop") {
  if (!instance) return "Claude Desktop";
  const label = (instance.label || "").trim();
  const hasDetail = Boolean(instance.number > 0 || (label && label !== defaultLabel && label !== "默认 Desktop"));
  return hasDetail ? `Claude Desktop · ${desktopTitle(instance)}` : "Claude Desktop";
}

export function mergedDefaultInstance(catalog) {
  const target = catalog?.redirects?.default;
  if (!target || !Array.isArray(catalog?.instances)) return null;
  return catalog.instances.find((item) => item.id === target) || null;
}

export function fallbackDesktopInstance(catalog) {
  const merged = mergedDefaultInstance(catalog);
  if (merged) return merged;
  if (!catalog?.default_removed || !Array.isArray(catalog?.instances)) return null;
  const others = desktopInstances(catalog).filter((item) => item.id !== "default");
  return others.find((item) => item.running) || others[0] || null;
}

export function reconcileAccountDesktopPanes(oldPanes, catalog, viewingDefault = false) {
  if (!catalog?.instances) return oldPanes;
  if (!oldPanes.length) {
    if (!viewingDefault) return oldPanes;
    const merged = mergedDefaultInstance(catalog);
    return merged && merged.id !== "default" ? [merged] : oldPanes;
  }
  if (oldPanes.length === 1 && catalog.redirects?.[oldPanes[0].id] === "default") return [];
  const seen = new Set();
  const updated = [];
  for (const pane of oldPanes) {
    const id = catalog.redirects?.[pane.id] || pane.id;
    if (id === "default" && !hasDefaultDesktop(catalog)) continue;
    const item = catalog.instances.find((a) => a.id === id) || (pane.id === id && id === "default" ? pane : null);
    if (!item || seen.has(id)) continue;
    seen.add(id);
    updated.push(item);
  }
  return updated;
}

export function desktopClipboardState({ ready, focused, visible, windowVisible, native }) {
  const connected = Boolean(ready && focused && native);
  return {
    connected,
    pollingVisible: Boolean(connected && visible && windowVisible),
  };
}

// Guest PulseAudio mixes playback and captures microphone input across the
// whole environment (default Desktop, numbered account Desktops, account
// browsers, and plugin desktop apps), so viewing an isolated Desktop pane
// keeps the workbench speaker and microphone bridges active (#1290).
export function workbenchAudioEnabled({
  running,
  storageRecovery,
  environmentUpdateRequired,
  connectionError,
}) {
  return Boolean(
    running && !storageRecovery && !environmentUpdateRequired && !connectionError,
  );
}

// The workbench's own clipboard connection gives way to the desktop in front,
// which opens its own: both share one backend slot, and each connecting
// would take it from the other again and again.
export function workbenchYieldsClipboard({ accountDesktopShown, managementPage, page, pluginDesktopRunning }) {
  if (accountDesktopShown) return true;
  return managementPage === "plugin-view" && page?.kind === "desktop-app" && Boolean(pluginDesktopRunning?.[page.key]);
}

export const CLAUDE_DESKTOP_UPDATE_CONFIRM = {
  title: "更新 Claude Desktop？",
  body: "请先保存应用内的工作。更新会关闭 Claude Desktop，从官方软件源安装可用版本，再重新打开；登录资料继续保留。",
  confirm: "更新应用",
};

export function claudeDesktopUpdateEventAction({ job, dialogOpen, prompting }) {
  if (prompting || dialogOpen) return "ignore";
  if (job?.running) {
    if (job.kind === "claude-desktop-update" || job.kind === "claude-desktop-install") {
      return "ignore";
    }
    return "busy";
  }
  return "prompt";
}

// #1529: a numbered Desktop pane's account toolbar can be collapsed to give
// the remote display its height. The choice is a per-instance viewer
// preference: expanded unless this client stored "collapsed" for the id.
const desktopToolbarPrefix = "cage.desktop-toolbar-collapsed:";
export const desktopToolbarStorageKey = (id, scope = (key) => key) => scope(desktopToolbarPrefix + id);

export function readDesktopToolbarCollapsed(key, storage) {
  try {
    return (storage ?? globalThis.localStorage)?.getItem(key) === "1";
  } catch {
    return false;
  }
}

export function saveDesktopToolbarCollapsed(key, collapsed, storage) {
  try {
    const target = storage ?? globalThis.localStorage;
    if (collapsed) target?.setItem(key, "1");
    else target?.removeItem(key);
  } catch { /* The toolbar stays usable without storage; it just is not remembered. */ }
}

export function desktopMergeNoticeTarget(previousRedirect, catalog) {
  const nextRedirect = catalog?.redirects?.default || "";
  if (!nextRedirect || nextRedirect === previousRedirect) return null;
  return mergedDefaultInstance(catalog);
}

// A background login remains in the terminal list until the account probe
// finishes. A foreground login keeps the same tab ID when Code replaces it.
// null means still waiting, "" means leave the user's current view alone.
export function loginDestination(pending, sessions, view) {
  const current = sessions.find(item => item.id === pending.session);
  if (current?.kind === "claude-login" &&
      (!current.closed || current.background_login || current.login_pending)) return null;
  if (!view.desktopOpen || view.settingsOpen || view.managementPage ||
      view.activeDesktopID !== pending.id) return "";
  if (pending.origin === "terminal") return current ? "terminal:" + pending.session : "";
  return "claude-accounts";
}
