// Production workbench with a temporary controller, plugin and RFB display.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198");
const plugin = { name: "qa", supported: true, enabled: true,
  contributes: { desktop_apps: [{ id: "editor", title: "QA Editor" }] } };
let sessions = 0, reconnects = 0, polls = 0;
const { page, browser, errors } = await createWorkbench({
  url: display.url + "/#test-only", mockWebSockets: false, waitForReady: false,
  nativeRequest({ action }) {
    if (action === "reconnect") { reconnects++; throw new Error("bridge offline"); }
    if (action === "quitNow") throw new Error("quit failed");
    return true;
  },
  async beforeNavigate(page, state) {
    state.status.ready = state.status.local_vm_storage = state.status.vm_running = true;
    await page.addInitScript(() => {
      window.EventSource = class extends EventTarget {
        constructor(url) {
          super();
          if (url.includes("/browser/events")) window.events = this;
          queueMicrotask(() => this.onopen?.());
        }
        close() {}
      };
      localStorage.setItem("cage.audio", JSON.stringify({ muted: true, volume: 1 }));
    });
    await page.route("**/api/session", route => {
      assert.equal(route.request().postDataJSON().token, "test-only");
      return route.fulfill(++sessions === 1 ? { status: 503, body: "starting" } : { json: {} });
    });
    await page.route("**/api/client/context", route => { polls++; return route.fallback(); });
    await page.route("**/api/host-tools**", route => route.fulfill({ json: {
      enabled: true, available: true, plugins: [plugin], catalog: [], entries: [], drafts: [],
    } }));
    await page.route("**/api/desktop-apps/qa/editor/**", route => route.fulfill({ json: {
      installed: true, running: true, id: "editor", password: "fixture-only",
    } }));
    await page.route("**/api/account/suspend", route => route.fulfill({ json: {} }));
  },
});
page.setDefaultTimeout(8000);
const button = name => page.getByRole("button", { name, exact: true });
const update = () => page.evaluate(() => window.events.dispatchEvent(new Event("desktop-update")));
const quit = () => page.evaluate(() => window.cageNativeAction("quit"));
const edit = command => page.evaluate(command => window.cageEditAction(command), command);
try {
  await button("重新连接").click();
  await page.waitForFunction(() => window.events?.onmessage && window.cageWorkbenchAction);
  assert.equal(reconnects, 1);
  assert.equal(sessions, 2);
  assert.equal(new URL(page.url()).hash, "");

  // Start on Home with no previous browser, terminal or desktop tab.
  await button("打开 QA Editor").click();
  await page.locator(".plugin-desktop-app textarea").waitFor({ state: "attached" });
  await page.locator(".plugin-desktop-app canvas").click();
  await page.waitForFunction(() => document.activeElement?.classList.contains("remote-text-input"));
  assert.equal(await edit("selectAll"), true, "plugin must handle the native Select All command from Home");
  assert.equal(await edit("copy"), true);
  await button("粘贴到 Cage").waitFor();
  assert.equal(await edit("selectAll"), false, "modal must block editing in the plugin");
  assert.deepEqual(display.stats.keys.filter(event => event.down).map(event => event.symbol),
    [0xffe3, 97, 0xffe3, 99]);
  await page.getByRole("textbox", { name: "待传递文本" }).fill("fixture");
  await button("粘贴到 Cage").click();
  await page.getByRole("dialog").waitFor({ state: "hidden" });

  // A superseded prompt must release the lock held by its caller.
  await update();
  await button("更新应用").waitFor();
  await quit();
  await button("保留运行并退出").waitFor();
  await button("取消").click();
  await page.getByRole("dialog").waitFor({ state: "hidden" });
  await update();
  // A late response from the submitted update must not dismiss the newer prompt.
  let release;
  const pending = new Promise(resolve => { release = resolve; });
  await page.route("**/api/claude-desktop/update", async route => {
    await pending;
    await route.fulfill({ status: 503, body: "offline" });
  });
  const request = page.waitForRequest("**/api/claude-desktop/update");
  await button("更新应用").click();
  await request;
  await quit();
  await button("保留运行并退出").waitFor();
  const finished = page.waitForResponse("**/api/claude-desktop/update");
  release();
  await finished;
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await button("保留运行并退出").click();
  await page.getByRole("dialog", { name: "未能完成退出" }).getByRole("alert").waitFor();
  await button("留在 Cage").click();
  await page.getByRole("dialog").waitFor({ state: "hidden" });
  if (polls < 2) await page.waitForResponse(response => response.url().endsWith("/api/client/context"));
  assert.ok(polls >= 2, "context polling must restart");
  assert.deepEqual(errors, []);
  console.log("PASS: session retry and polling, plugin editing and transfer, prompt replacement, visible quit error.");
} finally {
  await browser.close();
  await display.close();
}
