import assert from "node:assert/strict";
import test from "node:test";
import {
  createSessionBootstrapper,
  resolveDesktopEditTarget,
  resolveTextTransferTarget,
  supersedeDialog,
} from "./workbench-dialog-state.mjs";

test("supersedeDialog resolves previous dialog with false to avoid deadlocked callers", () => {
  const outcomes = [];
  const first = { title: "first", resolve: (v) => outcomes.push(v) };
  const second = { title: "second", resolve: (v) => outcomes.push(v) };

  const active = supersedeDialog(first, second);
  assert.equal(active, second);
  assert.deepEqual(outcomes, [false]);
});

test("resolveDesktopEditTarget and resolveTextTransferTarget route to plugin desktop when open", () => {
  const pluginDesktopControl = { id: "plugin" };
  const accountDesktopControl = { id: "account" };
  const terminalControl = { id: "terminal" };
  const remoteControl = { id: "remote" };

  assert.equal(
    resolveDesktopEditTarget({
      blocked: false,
      pluginDesktopOpen: true,
      managementPage: "plugin-view",
      pluginDesktopControl,
      accountDesktopControl,
      terminalControl,
      remoteControl,
    }),
    pluginDesktopControl,
  );
  assert.equal(
    resolveDesktopEditTarget({
      blocked: true,
      pluginDesktopOpen: true,
      managementPage: "plugin-view",
      pluginDesktopControl,
    }),
    null,
  );
  assert.equal(
    resolveDesktopEditTarget({
      blocked: false,
      pluginDesktopOpen: false,
      managementPage: "plugins",
      pluginDesktopControl,
      remoteControl,
    }),
    null,
  );
  assert.equal(
    resolveTextTransferTarget({
      pluginDesktopOpen: true,
      desktopOpen: false,
      pluginDesktopControl,
      accountDesktopControl,
      remoteControl,
    }),
    pluginDesktopControl,
  );
});

test("createSessionBootstrapper retains token after transient /session failure and recovers on retry", async () => {
  let sessionCalls = 0;
  let hashCleared = 0;
  let readyEvents = 0;
  let polls = 0;
  let refreshes = 0;
  let lastError = "";

  const bootstrap = createSessionBootstrapper({
    initialToken: "secret-token",
    postSession: async (token) => {
      sessionCalls++;
      assert.equal(token, "secret-token");
      if (sessionCalls === 1) throw new Error("backend starting");
    },
    clearHash: () => { hashCleared++; },
    onReady: () => { readyEvents++; },
    startPolling: async () => { polls++; },
    refresh: async () => { refreshes++; },
    onError: (msg) => { lastError = msg; },
  });

  await assert.rejects(bootstrap(), /backend starting/);
  assert.equal(lastError, "backend starting");
  assert.equal(hashCleared, 0);
  assert.equal(readyEvents, 0);
  assert.equal(polls, 0);

  await bootstrap();
  assert.equal(sessionCalls, 2);
  assert.equal(hashCleared, 1);
  assert.equal(readyEvents, 1);
  assert.equal(polls, 1);

  await bootstrap();
  assert.equal(sessionCalls, 2);
  assert.equal(refreshes, 1);
});

test("createSessionBootstrapper awaits async onReady before startPolling and propagates errors", async () => {
  const order = [];
  let postCount = 0;
  let clearCount = 0;
  let lastError = "";
  let failReady = true;

  const bootstrap = createSessionBootstrapper({
    initialToken: "tok-once",
    postSession: async () => {
      postCount++;
      order.push("session");
    },
    clearHash: () => { clearCount++; },
    onReady: async () => {
      order.push("ready-start");
      await new Promise((r) => setTimeout(r, 20));
      if (failReady) throw new Error("language catalog failed");
      order.push("ready-done");
    },
    startPolling: async () => { order.push("poll"); },
    refresh: async () => { order.push("refresh"); },
    onError: (msg) => { lastError = msg; },
  });

  await assert.rejects(bootstrap(), /language catalog failed/);
  assert.equal(lastError, "language catalog failed");
  assert.equal(postCount, 1);
  assert.equal(clearCount, 1);
  assert.deepEqual(order, ["session", "ready-start"]);

  failReady = false;
  await bootstrap();
  // Consumed token must not be re-posted, and startPolling must run strictly after onReady resolves.
  assert.equal(postCount, 1);
  assert.deepEqual(order, ["session", "ready-start", "ready-start", "ready-done", "poll"]);
});

test("a desktop plugin can be the first view opened from Home", () => {
  const pluginDesktopControl = { id: "editor" };
  const remoteControl = { id: "browser" };
  const home = { showHome: true, remoteControl };
  const plugin = { ...home, pluginDesktopOpen: true, managementPage: "plugin-view" };
  assert.equal(resolveDesktopEditTarget(home), null);
  assert.equal(resolveDesktopEditTarget(plugin), null, "never route to a background browser");
  assert.equal(resolveDesktopEditTarget({ ...plugin, pluginDesktopControl }), pluginDesktopControl);
});
