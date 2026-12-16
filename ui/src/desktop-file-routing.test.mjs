import assert from "node:assert/strict";
import test from "node:test";
import {
  fileInputActionPayload,
  nativeChooserDesktops,
  nativeChooserMatches,
  runNativeDesktopChooser,
} from "./desktop-file-routing.mjs";

const codex = "0123456789abcdef01234567";
const other = "fedcba9876543210fedcba98";
const pane = "aaaaaaaaaaaaaaaaaaaaaaaa";
const chooser = (desktop, extra = {}) => ({ id: `req-${desktop || "none"}`, desktop, multiple: false, ...extra });

test("visible plugin desktop app answers only its own reported running instance", () => {
  const desktops = nativeChooserDesktops({
    managementPage: "plugin-view", desktopOpen: true,
    pluginDesktopOpen: true, pluginKey: "codex/codex", pluginInstance: { key: "codex/codex", id: codex },
  });
  assert.deepEqual(desktops, [codex]);
  assert.equal(nativeChooserMatches(chooser(codex), desktops), true);
  assert.equal(nativeChooserMatches(chooser(other), desktops), false, "another plugin instance");
  assert.equal(nativeChooserMatches(chooser("default"), desktops), false, "hidden default Desktop");
  assert.equal(nativeChooserMatches(chooser(undefined), desktops), false, "untagged default Desktop");
  assert.equal(nativeChooserMatches(chooser(pane), desktops), false, "hidden numbered Desktop");
});

test("plugin desktop app without a verified running instance answers nothing", () => {
  const base = { managementPage: "plugin-view", pluginDesktopOpen: true, pluginKey: "codex/codex" };
  assert.equal(nativeChooserDesktops({ ...base, pluginInstance: null }), null);
  assert.equal(nativeChooserDesktops({ ...base, pluginInstance: { key: "codex/codex", id: "" } }), null);
  // An instance reported by a different application page is not this one's.
  assert.equal(nativeChooserDesktops({ ...base, pluginInstance: { key: "antigravity/antigravity", id: other } }), null);
});

test("hidden views answer nothing", () => {
  const plugin = { managementPage: "plugin-view", pluginDesktopOpen: true, pluginKey: "codex/codex", pluginInstance: { key: "codex/codex", id: codex } };
  for (const hidden of [{ settingsOpen: true }, { storageRecovery: true }, { windowVisible: false }]) {
    assert.equal(nativeChooserDesktops({ ...plugin, ...hidden }), null);
    assert.equal(nativeChooserDesktops({ desktopOpen: true, ...hidden }), null);
  }
  // Another management page or a plugin web view hides every Desktop.
  assert.equal(nativeChooserDesktops({ desktopOpen: true, managementPage: "plugin-view" }), null);
  assert.equal(nativeChooserDesktops({ desktopOpen: true, managementPage: "claude-accounts" }), null);
  assert.equal(nativeChooserDesktops({ desktopOpen: false }), null);
  assert.equal(nativeChooserMatches(chooser(codex), null), false);
});

test("default and numbered Desktop views keep answering their own choosers", () => {
  const defaults = nativeChooserDesktops({ desktopOpen: true });
  assert.deepEqual(defaults, ["default"]);
  assert.equal(nativeChooserMatches(chooser("default"), defaults), true);
  assert.equal(nativeChooserMatches(chooser(undefined), defaults), true);
  assert.equal(nativeChooserMatches(chooser(codex), defaults), false, "plugin chooser while default Desktop is shown");

  const panes = nativeChooserDesktops({ desktopOpen: true, accountPaneIDs: [pane, other] });
  assert.deepEqual(panes, [pane, other]);
  assert.equal(nativeChooserMatches(chooser(pane), panes), true);
  assert.equal(nativeChooserMatches(chooser(other), panes), true);
  assert.equal(nativeChooserMatches(chooser("default"), panes), false, "default Desktop hidden behind panes");
  assert.equal(nativeChooserMatches(chooser(codex), panes), false, "plugin chooser while panes are shown");

  const mixed = nativeChooserDesktops({ desktopOpen: true, accountPaneIDs: ["default", pane] });
  assert.deepEqual(mixed, ["default", pane]);
  assert.equal(nativeChooserMatches(chooser("default"), mixed), true);
  assert.equal(nativeChooserMatches(chooser(undefined), mixed), true);
  assert.equal(nativeChooserMatches(chooser(pane), mixed), true);
  assert.equal(nativeChooserMatches(chooser(other), mixed), false, "hidden numbered Desktop during mixed split");
  assert.equal(nativeChooserMatches(chooser(codex), mixed), false, "plugin chooser during mixed split");
});

test("fileInputActionPayload preserves desktop instance ID for desktop and plugin upload requests", () => {
  assert.deepEqual(fileInputActionPayload({ id: "req-1" }), { id: "req-1" });
  assert.deepEqual(fileInputActionPayload({ id: "req-2", target: "browser", desktop: codex }), { id: "req-2" });
  assert.deepEqual(fileInputActionPayload({ id: "req-3", target: "desktop" }), { id: "req-3", target: "desktop" });
  assert.deepEqual(
    fileInputActionPayload({ id: "req-4", target: "desktop", desktop: codex }),
    { id: "req-4", target: "desktop", desktop: codex },
  );
});

test("a failed upload preserves the original error and only retries an unconfirmed cancellation", async () => {
  const calls = [], statuses = [];
  const options = {
    request: chooser(codex), connection: "local", assertConnection() {},
    native: async (action) => {
      calls.push(action);
      if (action === "chooseUploadFiles") return { fileSelection: "sel-1" };
      throw new Error("unsupported metadata");
    },
    api: async (path, body) => {
      calls.push([path, body]);
      if (calls.length === 3) throw new Error("service unavailable");
    },
    onStatus: message => statuses.push(message),
  };
  const state = await runNativeDesktopChooser(options);
  assert.equal(await runNativeDesktopChooser({ ...options, state }), "done");
  const cancel = ["/input/files/cancel", { id: "req-" + codex, target: "desktop", desktop: codex }];
  assert.deepEqual(calls, ["chooseUploadFiles", "uploadHostFiles", cancel, cancel]);
  assert.deepEqual(statuses, ["unsupported metadata"]);
});

test("switching connections during file selection or upload never acts on the new connection", async () => {
  for (const changeAt of ["chooseUploadFiles", "uploadHostFiles"]) {
    const calls = [];
    let connection = "local";
    await assert.rejects(runNativeDesktopChooser({
      request: chooser(codex), connection,
      assertConnection(expected) {
        if (connection !== expected) throw new Error("connection changed");
      },
      native: async action => {
        calls.push(action);
        if (action === changeAt) connection = "other";
        return { fileSelection: "sel-1" };
      },
      api: async path => calls.push(path),
      onStatus: message => calls.push(message),
    }), /connection changed/);
    assert.deepEqual(calls, changeAt === "chooseUploadFiles" ? [changeAt] : ["chooseUploadFiles", changeAt]);
  }
});
