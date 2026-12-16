import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

let state = { supported: true, enabled: false, pairedMode: "always", paired: true, active: false, reason: "disabled" };
let rejectNext = false;
const writes = [];
const { browser, page, errors } = await createWorkbench({ beforeNavigate: async (page, fixture) => {
  fixture.status.ready = fixture.status.vm_running = fixture.status.local_vm_storage = true;
  await page.route("**/api/agent-awake", route => {
    if (route.request().method() === "POST") {
      const body = route.request().postDataJSON();
      writes.push(body);
      if (rejectNext) {
        rejectNext = false;
        return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "保存失败，请重试" });
      }
      state = { ...state, ...body, active: body.enabled, reason: body.enabled ? "approval" : "disabled",
        expiresAt: body.enabled ? new Date(Date.now() + 60000).toISOString() : undefined };
    }
    return route.fulfill({ json: state });
  });
  await page.route("**/api/mobile-pair", route => route.fulfill({ json: {
    devices: [{ id: "test-phone", device: { model: "Test phone", platform: "ios" } }],
    keep_awake_mode: state.pairedMode, keep_awake: { active: state.pairedMode === "always" },
  } }));
} });
const nav = page.getByRole("navigation", { name: "设置分组" });
const open = async () => {
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await nav.getByRole("button", { name: "环境与恢复", exact: true }).click();
};
try {
  await open();
  const toggle = page.getByRole("switch", { name: "Agent 工作时保持唤醒" });
  const mode = page.getByRole("combobox", { name: "手机配对" });
  await toggle.waitFor();
  assert.equal(await toggle.isChecked(), false);

  await mode.scrollIntoViewIfNeeded();
  const neighbor = toggle.locator("xpath=ancestor::label");
  const before = await neighbor.boundingBox();
  await mode.press("Enter");
  const selected = page.getByRole("option", { name: "配对期间始终保持唤醒" });
  assert.equal(await selected.getAttribute("aria-selected"), "true");
  assert.deepEqual(await neighbor.boundingBox(), before);
  await mode.press("Escape");
  await page.getByRole("listbox", { name: "手机配对选项" }).waitFor({ state: "hidden" });
  assert.deepEqual(await neighbor.boundingBox(), before);
  assert.equal(await mode.evaluate(el => el === document.activeElement), true);

  await mode.press("Enter");
  await mode.press("ArrowDown");
  await mode.press("Enter");
  await page.getByText("等待审批", { exact: true }).waitFor();
  await page.getByText(/有效至/).waitFor();
  assert.equal(await toggle.isChecked(), true);
  assert.deepEqual(writes, [{ enabled: true, pairedMode: "activity" }]);
  assert.equal(await mode.evaluate(el => el === document.activeElement), true);

  rejectNext = true;
  await toggle.click();
  await page.getByRole("alert").filter({ hasText: "保存失败" }).waitFor();
  assert.equal(await toggle.isChecked(), true);
  await toggle.click();
  await page.getByText("保持唤醒已关闭，Mac 可正常休眠。").waitFor();
  assert.deepEqual(writes.at(-1), { enabled: false, pairedMode: "activity" });

  await nav.getByRole("button", { name: "远程连接" }).click();
  await page.getByText("手机配对 · 仅在 Agent 工作时", { exact: true }).waitFor();
  await page.getByRole("button", { name: "Agent 工作时保持唤醒 · 环境与恢复" }).click();
  await page.getByText("保持唤醒已关闭，Mac 可正常休眠。").waitFor();
  assert.equal(await toggle.isChecked(), false);

  await page.reload();
  await open();
  await page.getByText("保持唤醒已关闭，Mac 可正常休眠。").waitFor();
  state = { ...state, supported: false };
  await nav.getByRole("button", { name: "通用", exact: true }).click();
  const seen = page.waitForResponse(response => response.url().endsWith("/api/agent-awake"));
  await nav.getByRole("button", { name: "环境与恢复", exact: true }).click();
  await seen;
  await toggle.waitFor({ state: "hidden" });
  assert.deepEqual(errors, []);
  console.log("Agent awake controls, pairing, keyboard focus, layout, failed save, reload and capability gating passed.");
} finally {
  await browser.close();
}
