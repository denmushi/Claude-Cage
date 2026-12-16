import assert from "node:assert/strict";
import { fileURLToPath } from "node:url";
import fs from "node:fs/promises";
import { createWorkbench } from "./workbench-fixture.mjs";

const output = new URL("../../docs/test-reports/2026-11-04-desktop-memory/", import.meta.url);
await fs.mkdir(output, { recursive: true });
const { browser, page, state, errors } = await createWorkbench();
let unavailable = true;
const actions = [];
const desktop = { installed: true, running: false, failed: true, failure_reason: "oom-kill", version: "4.4212.0" };
await page.route("**/api/claude-desktop**", async route => {
  if (route.request().method() === "POST") {
    actions.push(new URL(route.request().url()).pathname);
    return route.fulfill({ status: 502, contentType: "text/plain; charset=utf-8", body: "测试：打开操作失败，请重试" });
  }
  if (unavailable) return route.fulfill({ status: 502, contentType: "text/plain; charset=utf-8", body: "无法读取 Claude Desktop 状态，请重试" });
  return route.fulfill({ json: desktop });
});
try {
  state.status.vm_running = true;
  state.status.ready = true;
  await page.clock.install();
  for (const failed of [true, false]) {
    unavailable = true;
    desktop.failed = failed;
    actions.length = 0;
    await page.reload();
    await page.getByRole("button", { name: "Claude Desktop", exact: true }).click();
    await page.getByRole("alert").filter({ hasText: "无法读取 Claude Desktop 状态" }).waitFor();
    unavailable = false;
    // The empty pane has its own retry button. It must update before the
    // five-second background poll can mask a failed click.
    await page.getByRole("button", { name: "重新读取状态", exact: true }).click();
    if (desktop.failed) {
      await page.getByRole("alert").filter({ hasText: "环境内存不足" }).waitFor({ timeout: 3000 });
      assert.equal(await page.getByText("无法读取 Claude Desktop 状态，请重试", { exact: true }).count(), 0);
      await page.screenshot({ path: fileURLToPath(new URL("oom-message.png", output)) });
      desktop.failed = false;
      desktop.failure_reason = "";
      await Promise.all([page.waitForResponse("**/api/claude-desktop"), page.clock.fastForward(5000)]);
      await page.getByRole("alert").waitFor({ state: "hidden" });
      assert.deepEqual(actions, [], "a status poll restarted the failed desktop");
    }
    const open = page.getByRole("button", { name: "打开 Claude Desktop", exact: true });
    await open.click({ timeout: 3000 });
    await page.getByRole("alert").filter({ hasText: "打开操作失败" }).waitFor();
    await Promise.all([page.waitForResponse("**/api/claude-desktop"), page.clock.fastForward(5000)]);
    await page.getByRole("alert").filter({ hasText: "打开操作失败" }).waitFor();
    assert.deepEqual(actions, ["/api/claude-desktop/start"]);
  }
  assert.deepEqual(errors, []);
  const checks = ["status recovery clears stale read error", "OOM reason displayed", "healthy status clears OOM message", "status polling preserves failed user operation"];
  await fs.writeFile(new URL("ui-checks.json", output), JSON.stringify({ complete: true, checks }, null, 2));
  console.log(JSON.stringify({ complete: true, checks }));
} finally { await browser.close(); }
