import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const platform of ["darwin", "windows", "linux"]) {
  const { browser, page, state, errors } = await createWorkbench({
    clientContext: { mode: "local", connection_id: "local", client_platform: platform, server_platform: platform, connection: { state: "disconnected" } },
  });
  try {
    const firstReason = "宿主出口采样超时";
    Object.assign(state.status, {
      ready: true, vm_running: true, job: {},
      safety: { gate: { mode: "closed", reason: "DNS 检查未响应" } },
      network_interruption: {
        reason: firstReason, closed_at: "2026-01-01T03:00:00Z",
        last_error: "终端已取得出口 IP，DNS 检查未响应",
        last_checked_at: "2026-01-01T03:01:00Z", next: "2026-01-01T03:02:00Z",
      },
    });
    await page.reload();
    await page.locator(".welcome-subtitle").getByText("首次关闭原因：" + firstReason).waitFor();
    const openPanel = () => page.locator(".status-bar").getByRole("button", { name: "外网已关闭" }).click();
    const panel = page.getByRole("dialog", { name: "网络与隔离检查" });
    await openPanel();
    await panel.getByText("首次关闭原因：" + firstReason).waitFor();
    await panel.getByText(state.status.network_interruption.last_error).waitFor();
    await panel.getByText(/下次重检：/).waitFor();

    delete state.status.network_interruption;
    state.status.ready = false;
    await page.reload();
    await openPanel();
    await panel.getByText("DNS 检查未响应").waitFor();
    const starts = () => state.requests.filter(r => r.path === "/start" && r.method === "POST").length;
    const before = starts();
    await panel.getByRole("button", { name: "重启并检查" }).click();
    const confirm = page.getByRole("dialog", { name: "重启并检查", exact: true });
    await confirm.getByText(/当前终端会话将结束/).waitFor();
    await confirm.getByRole("button", { name: "取消" }).click();
    assert.equal(starts(), before, "cancelling a restart must leave sessions running");
    assert.deepEqual(errors, []);
    console.log(`PASS ${platform}: original closure, fresh check, next check, older server and restart cancellation`);
  } finally {
    await browser.close();
  }
}
