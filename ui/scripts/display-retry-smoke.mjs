import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";
import { startDisplay } from "./rfb-wire-fixture.mjs";

let retryRequest;
const pendingRetry = new Promise(resolve => { retryRequest = resolve; });
let callCount = 0;
const { page, browser } = await createWorkbench({
  beforeNavigate(page, state) {
    state.status.ready = state.status.vm_running = true;
    return page.route("**/api/vnc-credentials", route => {
      if (++callCount === 1) return route.fulfill({ status: 503, body: "display offline" });
      retryRequest(route);
    });
  },
});

try {
  await page.getByRole("button", { name: "打开浏览器", exact: true }).click();
  const heading = page.getByRole("heading", { name: "画面连接已断开", exact: true });
  const reconnect = page.getByRole("button", { name: "重新连接画面", exact: true });
  await heading.waitFor();
  const original = await heading.boundingBox();
  await reconnect.click();
  const request = await pendingRetry;
  await page.locator(".view-overlay svg.spin").waitFor();
  assert.ok(await heading.isVisible());
  assert.ok(await reconnect.isVisible());
  assert.deepEqual(await heading.boundingBox(), original);
  await request.fulfill({ status: 503, body: "display offline" });
  console.log("Display retry preserves its heading and reconnect button while credentials are pending.");
} finally {
  await browser.close();
}

// A WebSocket can open while the remote display never sends its RFB greeting.
// The next attempt must draw a frame without restarting the running Desktop.
const display = await startDisplay(process.env.CAGE_UI_URL || "http://127.0.0.1:5198", {
  stallFirstHandshake: true,
});
let desktop;
try {
  desktop = await createWorkbench({
    mockWebSockets: false, url: display.url,
    async beforeNavigate(page, state) {
      await page.clock.install();
      state.status.vm_running = state.status.ready = true;
      return page.route("**/api/claude-desktop**", route => {
        const path = new URL(route.request().url()).pathname;
        if (path.endsWith("/vnc-credentials")) return route.fulfill({ json: { password: "fixture" } });
        if (path.endsWith("/resize")) return route.fulfill({ json: { ok: true } });
        return route.fulfill({ json: { installed: true, running: true, managed: true, version: "fixture" } });
      });
    },
  });
  const view = desktop.page;
  await view.getByRole("button", { name: "Claude Desktop", exact: true }).click();
  await view.getByText("正在连接画面", { exact: true }).waitFor({ timeout: 5000 });
  await view.waitForFunction(() => {
    const canvas = document.querySelector(".claude-desktop-view .remote-canvas canvas");
    return canvas?.width && canvas.getContext("2d").getImageData(0, 0, 1, 1).data[0] > 0;
  }, null, { timeout: 25000 });
  // A static screen after a successful handshake must never time out.
  display.pauseFrames(true);
  await view.clock.fastForward(30000);
  await view.clock.fastForward(5000);
  await view.locator(".claude-desktop-view .remote-canvas canvas").waitFor({ timeout: 2000 });
  assert.equal(display.stats.connections, 2);
  assert.equal(display.stats.closed, 1);
  assert.deepEqual(desktop.errors, []);
  console.log("Desktop recovered frames after one stalled handshake and closed the old connection.");
} finally {
  console.log("Display connections, closed, frames:", display.stats.connections, display.stats.closed, display.stats.frames);
  await desktop?.browser.close();
  await display.close();
}
