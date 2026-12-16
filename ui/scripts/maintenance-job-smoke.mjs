import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const { cleanup, quick } of [{cleanup: false}, {cleanup: true}, {cleanup: true, quick: true}]) {
  let lastResult = null;
  let requestCount = 0;
  let task = { id: "aabbcc112233", kind: "device-reset", running: true, message: "正在准备…" };
  const fixture = await createWorkbench({
    beforeNavigate: async (page, state) => {
      state.status.ready = state.status.vm_running = true;
      await page.route("**/api/environment/device-reset", route => route.fulfill({ json: {
        supported: true, ready: true, current: {}, targets: [], archives: [], recovery_batches: [], last_result: lastResult,
      } }));
      await page.route("**/api/environment/device-reset/execute", route => {
        requestCount++;
        assert.equal(route.request().postDataJSON().irreversible, cleanup);
        return route.fulfill({ json: task });
      });
      await page.route("**/api/agent/jobs/" + task.id, route => route.fulfill({ json: task }));
    },
  });
  const { page, browser, errors } = fixture;
  const panel = page.getByRole("region", { name: "一键换机与指纹重置" });
  const settings = page.getByRole("button", { name: "设置", exact: true });
  const group = page.getByRole("navigation", { name: "设置分组" });
  const environment = group.getByRole("button", { name: "环境与恢复", exact: true });
  try {
    await settings.click();
    await environment.click();
    if (quick) await panel.getByRole("radio", { name: /快速换机（原地重置）/ }).check();
    const start = panel.getByRole("button", { name: quick ? "执行快速换机" : "一键换新机", exact: true });
    if (cleanup) await panel.getByRole("checkbox", { name: /彻底清理旧数据/ }).check();
    await start.click();
    const dialog = page.getByRole("dialog");
    if (cleanup) {
      task = { ...task, running: false, message: "操作失败", error: "测试任务校验失败，旧环境已保留。" };
      if (quick) lastResult = {mode: "quick", batch_state: "retained", batch_id:"aabbcc"};
    }
    await dialog.getByRole("button", { name: quick ? "确认快速换机（不可恢复）" : cleanup ? "确认彻底换新机（不可恢复）" : "开始一键换新机", exact: true }).click();
    if (cleanup) {
      await panel.getByRole("alert").getByText(task.error, { exact: true }).waitFor();
      if (quick) await panel.getByText("旧资料已保留在恢复批次 aabbcc 中。", {exact: true}).waitFor();
    } else {
      await panel.getByRole("progressbar").waitFor();
      assert.equal(await start.isDisabled(), true);
      task = { ...task, message: "正在读取归档…" };
      await panel.getByText(task.message, { exact: true }).waitFor();
      await group.getByRole("button", { name: "通用", exact: true }).click();
      await environment.click();
      await panel.getByText(task.message, { exact: true }).waitFor();
      task = { ...task, running: false, message: "已完成" };
      await panel.getByRole("status").getByText("已完成", { exact: true }).waitFor();
    }
    // Global /status deliberately has no record of this operation. A fresh
    // page must recover the receipt without submitting another mutation.
    await page.reload();
    if (!await environment.isVisible()) await settings.click();
    await environment.click();
    await panel.getByText(task.error || task.message, { exact: true }).waitFor();
    assert.equal(await panel.getByRole("button", { name: "一键换新机", exact: true }).isEnabled(), true);
    assert.equal(requestCount, 1);
    assert.deepEqual(errors, []);
  } finally { await browser.close(); }
}
console.log("Maintenance job receipts survived navigation and reload, including immediate failure.");
