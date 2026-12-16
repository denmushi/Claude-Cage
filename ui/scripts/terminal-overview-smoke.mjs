// Use the real terminal API. All unrelated workbench services stay isolated.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

let data = "";
for await (const chunk of process.stdin) data += chunk;
const { origin, cookie, workspace } = JSON.parse(data);
let stops = 0;
let release;
const hold = new Promise(resolve => { release = resolve; });
const { browser, page, errors, state } = await createWorkbench({
  url: process.env.CAGE_UI_URL || origin,
  beforeNavigate: async (page, state) => {
    state.settings.workspace = workspace;
    Object.assign(state.status, { ready: true, vm_running: true, projects: [workspace], environment_directory: workspace });
    await page.route(/\/api\/terminals(?:\/.*)?$/, async route => {
      const request = route.request();
      const { pathname } = new URL(request.url());
      if (pathname === "/api/terminals/stop-running") {
        stops++;
        if (stops === 1) return route.fulfill({ status: 503, contentType: "text/plain; charset=utf-8", body: "终端暂时不可用，请重试" });
        await hold;
      }
      const response = await fetch(origin + pathname, {
        method: request.method(),
        headers: { Origin: origin, Cookie: cookie, "Content-Type": "application/json" },
        body: request.postData() || undefined,
      });
      await route.fulfill({ status: response.status, contentType: response.headers.get("Content-Type"), body: await response.text() });
    });
  },
});

try {
  page.setDefaultTimeout(8000);
  const overview = page.locator(".terminal-overview");
  const summary = (running, claude, host, ended) =>
    overview.getByText(`运行中 ${running} · Claude ${claude} · 本机控制 ${host} · 已结束 ${ended}`, { exact: true });
  const stop = overview.getByRole("button", { name: "停止全部运行中的终端" });
  const clear = overview.getByRole("button", { name: "清除已结束的终端" });
  const dialog = page.getByRole("dialog", { name: "停止全部 3 个运行中的终端？" });
  await summary(3, 1, 1, 2).waitFor();
  await clear.click();
  await summary(3, 1, 1, 1).waitFor();
  assert.equal(await clear.isDisabled(), true, "a login waiting for authorization stays protected");
  await stop.click();
  await dialog.getByText(/其中 1 个由本机终端控制/).waitFor();
  await dialog.getByRole("button", { name: "取消" }).click();
  await dialog.waitFor({ state: "hidden" });
  assert.equal(stops, 0, "cancelling must not send a stop request");
  await stop.click();
  const confirm = dialog.getByRole("button", { name: "停止全部终端", exact: true });
  await confirm.click();
  await dialog.getByRole("alert").filter({ hasText: "终端暂时不可用，请重试" }).waitFor();
  await summary(3, 1, 1, 1).waitFor();
  await confirm.click();
  const pending = dialog.getByRole("button", { name: "正在停止…" });
  await pending.waitFor();
  assert.equal(await pending.isDisabled(), true);
  await page.keyboard.press("Enter");
  await page.keyboard.press("Escape");
  assert.equal(await dialog.isVisible(), true);
  const accountRefresh = page.waitForResponse(response => new URL(response.url()).pathname === "/api/claude-accounts");
  release();
  await summary(0, 0, 0, 4).waitFor();
  await accountRefresh;
  assert.equal(stops, 2, "one failed request and one confirmed retry");
  const accountReads = () => state.requests.filter(request => request.path === "/claude-accounts").length;
  const readsAfterStop = accountReads();
  const updated = page.waitForResponse(response => new URL(response.url()).pathname === "/api/terminals");
  await clear.click();
  await summary(0, 0, 0, 1).waitFor();
  await updated;
  assert.equal(accountReads(), readsAfterStop, "removing ended logins must not refresh the remaining login again");
  await page.waitForLoadState("networkidle");
  await page.reload();
  await summary(0, 0, 0, 1).waitFor();
  assert.equal(await stop.isDisabled(), true);
  assert.equal(await clear.isDisabled(), true);
  const preferences = async () => {
    await page.getByRole("button", { name: /^设置/ }).click();
    await page.getByRole("navigation", { name: "设置分组" }).getByRole("button", { name: "通用", exact: true }).click();
  };
  await preferences();
  const toggle = page.getByRole("switch", { name: /本机启动的 Claude 正常退出后关闭标签/ });
  const save = page.getByRole("button", { name: "保存设置", exact: true });
  assert.equal(await toggle.isChecked(), false);
  await toggle.click();
  await save.waitFor();
  await toggle.click();
  assert.equal(await save.count(), 0, "returning to the default must clear the unsaved change");
  await toggle.click();
  await save.click();
  await save.waitFor({ state: "hidden" });
  assert.equal(state.saves.at(-1)?.auto_dismiss_host_terminals, true);
  await page.waitForLoadState("networkidle");
  await page.reload();
  await preferences();
  assert.equal(await toggle.isChecked(), true);
  assert.deepEqual(errors, []);
  console.log("Terminal overview, confirmation, pending guard, cleanup and exit preference passed.");
} finally {
  release();
  await browser.close();
}
