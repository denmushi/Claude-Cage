import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  CLAUDE_DESKTOP_UPDATE_CONFIRM,
  activeDesktopPaneID,
  loginDestination,
  addDesktopBeside,
  canDeleteDesktop,
  claudeDesktopUpdateEventAction,
  desktopClipboardState,
  desktopMergeNoticeTarget,
  desktopTitle,
  desktopToolbarStorageKey,
  fallbackDesktopInstance,
  flatDesktopTooltip,
  hasDefaultDesktop,
  isMultiDesktopMode,
  mergedDefaultInstance,
  pasteActiveDesktopPane,
  readDesktopToolbarCollapsed,
  reconcileAccountDesktopPanes,
  removeDesktopPane,
  saveDesktopToolbarCollapsed,
  soleDesktopInstance,
  visibleDesktopCount,
  workbenchAudioEnabled,
  workbenchYieldsClipboard,
} from "./account-desktop-state.mjs";

const instanceA = { id: "a".repeat(24), number: 1, label: "工作账号", running: true };
const instanceB = { id: "b".repeat(24), number: 2, label: "备用账号", running: true };
const defaultDesktop = { id: "default", number: 0, label: "默认 Desktop", running: true };

test("default and independent Desktop split left/right from either entry without duplicating an instance", () => {
  assert.deepEqual(addDesktopBeside([], instanceA, defaultDesktop), [defaultDesktop, instanceA]);
  assert.deepEqual(addDesktopBeside([instanceA], defaultDesktop, defaultDesktop), [defaultDesktop, instanceA]);
  assert.deepEqual(addDesktopBeside([defaultDesktop, instanceA], instanceA, defaultDesktop), [defaultDesktop, instanceA]);
  assert.deepEqual(addDesktopBeside([defaultDesktop, instanceA], instanceB, defaultDesktop), [defaultDesktop, instanceB]);
  assert.deepEqual(addDesktopBeside([], instanceA, null), [instanceA]);
});

test("catalog refresh keeps the mixed split, drops removed default, and never shows a merged guest twice", () => {
  const mixed = [defaultDesktop, instanceA];
  assert.deepEqual(reconcileAccountDesktopPanes(mixed, { instances: [defaultDesktop, instanceA] }), mixed);
  assert.deepEqual(reconcileAccountDesktopPanes(mixed, { instances: [instanceA] }), mixed);
  assert.deepEqual(reconcileAccountDesktopPanes(mixed, { instances: [instanceA], redirects: { default: instanceA.id } }), [instanceA]);
  assert.deepEqual(reconcileAccountDesktopPanes(mixed, { instances: [instanceA], default_removed: true }), [instanceA]);
  assert.deepEqual(reconcileAccountDesktopPanes(mixed, { instances: [defaultDesktop] }), [defaultDesktop]);
});

test("mixed split resolves active pane focus and shared clipboard ownership per focused side", () => {
  const mixed = [defaultDesktop, instanceA];
  assert.equal(activeDesktopPaneID([], ""), "default");
  assert.equal(activeDesktopPaneID(mixed, ""), instanceA.id);
  assert.equal(activeDesktopPaneID(mixed, "default"), "default");
  assert.equal(activeDesktopPaneID(mixed, instanceA.id), instanceA.id);
  assert.equal(activeDesktopPaneID([instanceA], "default"), instanceA.id);
  assert.equal(activeDesktopPaneID([defaultDesktop], instanceA.id), "default");

  const defaultFocused = activeDesktopPaneID(mixed, "default") !== "default";
  const accountFocused = activeDesktopPaneID(mixed, instanceA.id) !== "default";
  assert.equal(workbenchYieldsClipboard({ accountDesktopShown: defaultFocused }), false);
  assert.equal(workbenchYieldsClipboard({ accountDesktopShown: accountFocused }), true);
});

test("shared audio and microphone stay enabled while viewing numbered account desktops (#1290)", () => {
  const active = {
    running: true,
    storageRecovery: false,
    environmentUpdateRequired: false,
    connectionError: "",
  };
  assert.equal(workbenchAudioEnabled(active), true);
  assert.equal(workbenchAudioEnabled({ ...active, accountDesktopShown: true }), true);
  assert.equal(workbenchAudioEnabled({ ...active, running: false }), false);
  assert.equal(workbenchAudioEnabled({ ...active, storageRecovery: true }), false);
  assert.equal(workbenchAudioEnabled({ ...active, environmentUpdateRequired: true }), false);
  assert.equal(workbenchAudioEnabled({ ...active, connectionError: "连接中断" }), false);
});

test("numbered Desktop toolbars default to expanded and remember collapse per instance (#1529)", () => {
  const values = new Map();
  const storage = {
    getItem: (key) => (values.has(key) ? values.get(key) : null),
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  };
  const keyA = desktopToolbarStorageKey(instanceA.id);
  const keyB = desktopToolbarStorageKey(instanceB.id);
  assert.notEqual(keyA, keyB);
  assert.equal(readDesktopToolbarCollapsed(keyA, storage), false);

  saveDesktopToolbarCollapsed(keyA, true, storage);
  assert.equal(readDesktopToolbarCollapsed(keyA, storage), true);
  assert.equal(readDesktopToolbarCollapsed(keyB, storage), false);

  // Expanding again forgets the instance instead of storing a default.
  saveDesktopToolbarCollapsed(keyA, false, storage);
  assert.equal(readDesktopToolbarCollapsed(keyA, storage), false);
  assert.equal(values.size, 0);

  // Remote viewers keep their own preference through the client storage scope.
  assert.equal(desktopToolbarStorageKey("x", (key) => `${key}:remote:host`), "cage.desktop-toolbar-collapsed:x:remote:host");

  // Unavailable storage leaves the toolbar expanded and usable.
  const broken = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); }, removeItem() { throw new Error("denied"); } };
  assert.equal(readDesktopToolbarCollapsed(keyA, broken), false);
  assert.doesNotThrow(() => saveDesktopToolbarCollapsed(keyA, true, broken));
  assert.equal(readDesktopToolbarCollapsed(keyA, null), false);
  assert.doesNotThrow(() => saveDesktopToolbarCollapsed(keyA, true, null));
});

test("only numbered account Desktop panes get a collapsible toolbar and the screen is never remounted (#1529)", () => {
  const read = (name) => readFileSync(new URL(name, import.meta.url), "utf8");
  const source = read("./account-desktops.jsx");
  assert.match(source, /toolbarCollapsible=\{a\.number > 0\}/);
  assert.match(source, /toolbarCollapsible = false,/);
  // Plugin desktop apps keep their headerless panes.
  assert.doesNotMatch(read("./plugin-desktop-app.jsx"), /toolbarCollapsible/);
  // The screen element stays an unconditional child between the header and
  // rail slots, so collapsing does not reconnect the remote session.
  assert.match(
    source,
    /\{showHeader && !collapsed && \([\s\S]*?<\/header>\s*\)\}[\s\S]*?<div className="account-desktop-screen" ref=\{box\} \/>\s*\{collapsed && \(\s*<div className="desktop-toolbar-rail">/,
  );
});

test("only the desktop in front connects the shared clipboard", () => {
  const page = { key: "t3code/app", kind: "desktop-app" };
  const pluginShown = { managementPage: "plugin-view", page, pluginDesktopRunning: { [page.key]: true } };
  assert.equal(workbenchYieldsClipboard({ accountDesktopShown: true }), true);
  assert.equal(workbenchYieldsClipboard(pluginShown), true);
  // A plugin desktop that is not running has no connection to give way to.
  assert.equal(workbenchYieldsClipboard({ ...pluginShown, pluginDesktopRunning: {} }), false);
  assert.equal(workbenchYieldsClipboard({ ...pluginShown, managementPage: "plugins" }), false);
  assert.equal(workbenchYieldsClipboard({ ...pluginShown, page: { key: page.key, kind: "view" } }), false);
});

test("isolated desktop clipboard stays connected across window occlusion and pauses polling only", () => {
  const active = desktopClipboardState({
    ready: true,
    focused: true,
    visible: true,
    windowVisible: true,
    native: true,
  });
  assert.deepEqual(active, { connected: true, pollingVisible: true });

  // Switching to another full-screen/occluding macOS window must not tear down the clipboard socket.
  const occluded = desktopClipboardState({
    ready: true,
    focused: true,
    visible: true,
    windowVisible: false,
    native: true,
  });
  assert.deepEqual(occluded, { connected: true, pollingVisible: false });

  // Opening settings pauses polling while keeping the slot warm.
  const settingsOpen = desktopClipboardState({
    ready: true,
    focused: true,
    visible: false,
    windowVisible: true,
    native: true,
  });
  assert.deepEqual(settingsOpen, { connected: true, pollingVisible: false });

  // Losing pane focus or stopping the VM disconnects cleanly.
  assert.deepEqual(
    desktopClipboardState({ ready: true, focused: false, visible: true, windowVisible: true, native: true }),
    { connected: false, pollingVisible: false },
  );
  assert.deepEqual(
    desktopClipboardState({ ready: false, focused: true, visible: true, windowVisible: true, native: true }),
    { connected: false, pollingVisible: false },
  );
});

test("reconcileAccountDesktopPanes switches off retired default Desktop and emits merge notice once", () => {
  const catalog = {
    instances: [instanceA, instanceB],
    redirects: { default: instanceA.id },
  };
  assert.equal(desktopTitle(instanceA), "#01 工作账号");
  assert.deepEqual(mergedDefaultInstance(catalog), instanceA);
  assert.deepEqual(reconcileAccountDesktopPanes([], catalog, true), [instanceA]);
  assert.deepEqual(reconcileAccountDesktopPanes([], catalog, false), []);

  // Redirecting an account pane back to default clears account panes.
  assert.deepEqual(
    reconcileAccountDesktopPanes([instanceB], { instances: [instanceA], redirects: { [instanceB.id]: "default" } }, false),
    [],
  );

  // Merge notice fires only when default redirect changes to a new target.
  assert.deepEqual(desktopMergeNoticeTarget("", catalog), instanceA);
  assert.equal(desktopMergeNoticeTarget(instanceA.id, catalog), null);
});

test("canDeleteDesktop allows deleting any instance including default only while more than one remains", () => {
  const defaultEntry = { id: "default", number: 0, label: "默认 Desktop", running: false };
  const stoppedA = { ...instanceA, running: false };

  // Unloaded or unsupported catalog cannot delete.
  assert.equal(hasDefaultDesktop(null), true);
  assert.equal(visibleDesktopCount(null), 1);
  assert.equal(canDeleteDesktop(null), false);
  assert.equal(canDeleteDesktop({ supported: false, instances: [defaultEntry, instanceA] }), false);

  // Sole remaining default desktop cannot be deleted.
  const onlyDefault = { supported: true, instances: [defaultEntry], redirects: {}, default_removed: false };
  assert.equal(visibleDesktopCount(onlyDefault), 1);
  assert.equal(canDeleteDesktop(onlyDefault), false);
  assert.equal(fallbackDesktopInstance(onlyDefault), null);

  // Default + another desktop: both can be deleted.
  const defaultAndOne = { supported: true, instances: [defaultEntry, instanceA], redirects: {}, default_removed: false };
  assert.equal(visibleDesktopCount(defaultAndOne), 2);
  assert.equal(canDeleteDesktop(defaultAndOne), true);

  // Even before default was ever launched (omitted from instances), default + another = 2 visible.
  const implicitDefaultAndOne = { supported: true, instances: [instanceA], redirects: {} };
  assert.equal(hasDefaultDesktop(implicitDefaultAndOne), true);
  assert.equal(visibleDesktopCount(implicitDefaultAndOne), 2);
  assert.equal(canDeleteDesktop(implicitDefaultAndOne), true);

  // Once default is removed and only one isolated desktop remains, it cannot be deleted.
  const onlyIsolated = { supported: true, instances: [stoppedA], redirects: {}, default_removed: true };
  assert.equal(hasDefaultDesktop(onlyIsolated), false);
  assert.equal(visibleDesktopCount(onlyIsolated), 1);
  assert.equal(canDeleteDesktop(onlyIsolated), false);
  assert.deepEqual(fallbackDesktopInstance(onlyIsolated), stoppedA);

  // With default removed and two isolated desktops, deletion is allowed and fallback prefers running.
  const twoIsolated = { supported: true, instances: [stoppedA, instanceB], redirects: {}, default_removed: true };
  assert.equal(visibleDesktopCount(twoIsolated), 2);
  assert.equal(canDeleteDesktop(twoIsolated), true);
  assert.deepEqual(fallbackDesktopInstance(twoIsolated), instanceB);

  // When default was merged into the sole remaining desktop, deletion is blocked.
  const mergedSole = { supported: true, instances: [instanceA], redirects: { default: instanceA.id } };
  assert.equal(hasDefaultDesktop(mergedSole), false);
  assert.equal(visibleDesktopCount(mergedSole), 1);
  assert.equal(canDeleteDesktop(mergedSole), false);
  assert.deepEqual(fallbackDesktopInstance(mergedSole), instanceA);
});

test("single desktop uses flat mode and switches to tree mode only with multiple instances", () => {
  const defaultEntry = { id: "default", number: 0, label: "默认 Desktop", running: false };
  const boundDefault = { id: "default", number: 2, label: "leexeo-max", running: true };
  const renamedDefault = { id: "default", number: 0, label: "主力桌面", running: false };

  // Unloaded, unsupported, or sole-instance catalogs stay flat.
  assert.equal(isMultiDesktopMode(null), false);
  assert.deepEqual(soleDesktopInstance(null), { id: "default", number: 0, label: "" });

  const onlyDefault = { supported: true, instances: [defaultEntry], redirects: {}, default_removed: false };
  assert.equal(isMultiDesktopMode(onlyDefault), false);
  assert.deepEqual(soleDesktopInstance(onlyDefault), defaultEntry);
  assert.equal(flatDesktopTooltip(defaultEntry), "Claude Desktop");
  assert.equal(flatDesktopTooltip({ id: "default", number: 0, label: "Default Desktop" }, "Default Desktop"), "Claude Desktop");

  const boundOnlyDefault = { supported: true, instances: [boundDefault], redirects: {}, default_removed: false };
  assert.equal(isMultiDesktopMode(boundOnlyDefault), false);
  assert.deepEqual(soleDesktopInstance(boundOnlyDefault), boundDefault);
  assert.equal(flatDesktopTooltip(boundDefault), "Claude Desktop · #02 leexeo-max");
  assert.equal(flatDesktopTooltip(renamedDefault), "Claude Desktop · 主力桌面");

  const mergedSole = { supported: true, instances: [instanceA], redirects: { default: instanceA.id }, default_removed: false };
  assert.equal(isMultiDesktopMode(mergedSole), false);
  assert.deepEqual(soleDesktopInstance(mergedSole), instanceA);
  assert.equal(flatDesktopTooltip(instanceA), "Claude Desktop · #01 工作账号");

  const removedDefaultSole = { supported: true, instances: [instanceB], redirects: {}, default_removed: true };
  assert.equal(isMultiDesktopMode(removedDefaultSole), false);
  assert.deepEqual(soleDesktopInstance(removedDefaultSole), instanceB);

  // Two or more instances use tree mode.
  const twoInstances = { supported: true, instances: [defaultEntry, instanceA], redirects: {}, default_removed: false };
  assert.equal(isMultiDesktopMode(twoInstances), true);
  assert.equal(soleDesktopInstance(twoInstances), null);

  const unsupportedMulti = { supported: false, instances: [defaultEntry, instanceA], redirects: {}, default_removed: false };
  assert.equal(isMultiDesktopMode(unsupportedMulti), false);
  assert.deepEqual(soleDesktopInstance(unsupportedMulti), defaultEntry);
});

test("claudeDesktopUpdateEventAction deduplicates prompts and respects active jobs", () => {
  assert.equal(CLAUDE_DESKTOP_UPDATE_CONFIRM.title, "更新 Claude Desktop？");
  assert.equal(claudeDesktopUpdateEventAction({ job: null, dialogOpen: false, prompting: false }), "prompt");
  assert.equal(claudeDesktopUpdateEventAction({ job: { running: false, kind: "claude-desktop-update" }, dialogOpen: false, prompting: false }), "prompt");
  assert.equal(claudeDesktopUpdateEventAction({ job: null, dialogOpen: true, prompting: false }), "ignore");
  assert.equal(claudeDesktopUpdateEventAction({ job: null, dialogOpen: false, prompting: true }), "ignore");
  assert.equal(claudeDesktopUpdateEventAction({ job: { running: true, kind: "claude-desktop-update" }, dialogOpen: false, prompting: false }), "ignore");
  assert.equal(claudeDesktopUpdateEventAction({ job: { running: true, kind: "claude-desktop-install" }, dialogOpen: false, prompting: false }), "ignore");
  assert.equal(claudeDesktopUpdateEventAction({ job: { running: true, kind: "environment-tools" }, dialogOpen: false, prompting: false }), "busy");
});

test("removeDesktopPane exits split from either pane and normalizes sole default back to []", () => {
  assert.deepEqual(removeDesktopPane([defaultDesktop, instanceA], "default"), [instanceA]);
  assert.deepEqual(removeDesktopPane([defaultDesktop, instanceA], instanceA.id), []);
  assert.deepEqual(removeDesktopPane([instanceA, instanceB], instanceA.id), [instanceB]);
  assert.deepEqual(removeDesktopPane([instanceA, instanceB], instanceB.id), [instanceA]);
  assert.deepEqual(removeDesktopPane([instanceA], instanceA.id), []);
});

test("pasteActiveDesktopPane reports unavailable focused pane without falling back to the other split pane", () => {
  const pasted = [];
  const defaultControl = { pasteText: (text) => { pasted.push(["default", text]); return true; } };
  const connectingA = { pasteText: () => false };
  const readyB = { pasteText: (text) => { pasted.push(["b", text]); return true; } };
  const controls = new Map([[instanceA.id, connectingA], [instanceB.id, readyB]]);

  let unavailable = 0;
  assert.equal(
    pasteActiveDesktopPane({
      activePaneID: instanceA.id,
      defaultControl,
      controls,
      text: "hello",
      onUnavailable: () => { unavailable++; },
    }),
    false,
  );
  assert.equal(unavailable, 1);
  assert.deepEqual(pasted, []);

  // Missing control entry (pane still mounting) also notifies instead of falling back.
  assert.equal(
    pasteActiveDesktopPane({
      activePaneID: "missing-pane",
      defaultControl,
      controls,
      text: "hello",
      onUnavailable: () => { unavailable++; },
    }),
    false,
  );
  assert.equal(unavailable, 2);
  assert.deepEqual(pasted, []);

  // Ready focused pane receives text without triggering unavailable notice.
  assert.equal(
    pasteActiveDesktopPane({
      activePaneID: "default",
      defaultControl,
      controls,
      text: "for-default",
      onUnavailable: () => { unavailable++; },
    }),
    true,
  );
  assert.equal(
    pasteActiveDesktopPane({
      activePaneID: instanceB.id,
      defaultControl,
      controls,
      text: "for-b",
      onUnavailable: () => { unavailable++; },
    }),
    true,
  );
  assert.equal(unavailable, 2);
  assert.deepEqual(pasted, [["default", "for-default"], ["b", "for-b"]]);
});

test("mixed split uses close icon for exit-split on both panes and lets the default split header collapse without remounting", () => {
  const read = (name) => readFileSync(new URL(name, import.meta.url), "utf8");
  const source = read("./account-desktops.jsx");
  const css = read("./claude-desktop.css");
  // Exit-split buttons use the close icon (X), never Columns2.
  assert.doesNotMatch(source, /label=\{tr\("退出分屏"\)\}\s*icon=\{Columns2\}/);
  assert.match(source, /label=\{tr\("退出分屏"\)\}\s*icon=\{X\}/);
  // Independent DesktopPane also exposes exit-split when split is active.
  assert.match(source, /onExitSplit=\{panes\.length > 1 \? \(\) => model\.hidePane\(a\.id\) : undefined\}/);
  // Default split header collapses into the same rail while keeping renderDefault unconditional.
  assert.match(
    source,
    /\{showDefaultHeader && !defaultCollapsed && \([\s\S]*?<\/header>\s*\)\}[\s\S]*?\{renderDefault\?\.\(activePaneID === a\.id\)\}\s*\{showDefaultHeader && defaultCollapsed && \(\s*<div className="desktop-toolbar-rail">/,
  );
  assert.match(css, /\.split-default-pane\.desktop-toolbar-collapsed > \.claude-desktop-view/);
});

test("Code authorization returns only after account confirmation or terminal replacement", () => {
  const view = { desktopOpen: true, activeDesktopID: "a" };
  const pending = { session: "login", id: "a", origin: "accounts" };
  const session = { id: "login", kind: "claude-login", closed: true, background_login: true };
  assert.equal(loginDestination(pending, [session], view), null);
  assert.equal(loginDestination(pending, [], view), "claude-accounts");
  assert.equal(loginDestination(pending, [], { ...view, activeDesktopID: "b" }), "");
  assert.equal(loginDestination(pending, [], { ...view, managementPage: "ssh" }), "");
  const terminal = { ...pending, origin: "terminal" };
  assert.equal(loginDestination(terminal, [{ ...session, background_login: false, login_pending: true }], view), null);
  assert.equal(loginDestination(terminal, [{ id: "login", kind: "claude" }], view), "terminal:login");
  assert.equal(loginDestination(terminal, [], view), "");
});
