// Isolated UI test: notifications use the production SSE consumer, without
// accessing the user's browser, login URL, or running desktop application.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198");
const { browser, page, state, errors } = await createWorkbench({ url: display.url, mockWebSockets: false });
try {
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      constructor(url) {
        super();
        if (url.includes("/browser/events")) window.testBrowserEvents = this;
        queueMicrotask(() => this.onopen?.());
      }
      close() { if (window.testBrowserEvents === this) window.testBrowserEvents = null; }
    };
  });
  await page.route("**/api/claude-desktop", (route) => route.fulfill({ json: {
    installed: true, running: true, failed: false, managed: true, version: "fixture",
  } }));
  await page.route("**/api/claude-desktop/vnc-credentials", route => route.fulfill({ json: { password: "fixture" } }));
  state.status.vm_running = true;
  state.status.ready = true;
  await page.reload();
  await page.getByRole("button", { name: "打开浏览器", exact: true }).click();
  const tabs = page.getByRole("tablist", { name: "浏览器标签页" });
  await tabs.waitFor();
  await page.waitForFunction(() => Boolean(window.testBrowserEvents?.onmessage));
  const notify = (desktopFocus) => page.evaluate(snapshot => {
    window.testBrowserEvents.onmessage({ data: JSON.stringify(snapshot) });
  }, { tabs: state.tabs, active: state.active, downloads: [], uploads: [], desktopFocus });
  await notify(true);
  await page.getByRole("region", { name: "Claude Desktop", exact: true }).waitFor();
  const canvas = page.locator(".claude-desktop-view .remote-canvas canvas");
  await canvas.waitFor();
  await canvas.click();
  await page.locator(".claude-desktop-view .remote-text-input").waitFor({ state: "attached" });
  assert.equal(state.requests.some((r) => r.path === "/claude-desktop/start"), false);
  await page.getByRole("button", { name: "打开浏览器", exact: true }).click();
  await tabs.waitFor();
  await notify(false);
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.ok(await tabs.isVisible());
  assert.equal(await canvas.isVisible(), false);
  await notify(true);
  await canvas.waitFor();
  assert.equal(state.requests.some(r => r.path === "/claude-desktop/start"), false);
  assert.deepEqual(errors, []);
  console.log("PASS: callback switches to the running desktop; ordinary snapshots do not reopen it; repeated callbacks work.");
} finally {
  await browser.close();
  await display.close();
}
