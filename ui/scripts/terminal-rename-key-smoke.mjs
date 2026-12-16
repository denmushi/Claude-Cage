import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

// F2 on a focused sidebar terminal row opens the existing rename dialog.
const engine = process.env.CAGE_TEST_BROWSER || "chromium";
const { page, state, browser, errors } = await createWorkbench({
  url: process.env.CAGE_UI_URL || "http://127.0.0.1:5217",
});
const workspace = state.settings.workspace;
const dialog = page.getByRole("dialog", { name: "重命名标签", exact: true });
const input = dialog.getByLabel("标签名称");
const row = name => page.locator(".workspace-sidebar").getByRole("tab", { name, exact: true });
const focused = locator => locator.evaluate(node => node === document.activeElement);
try {
  state.status.ready = state.status.vm_running = true;
  state.terminals = [
    { id: "rename-a", workspace, title: "终端 A" },
    { id: "rename-b", workspace, title: "终端 B" },
  ];
  await row("终端 B").waitFor();
  await row("终端 A").click();
  assert.match(await row("终端 A").getAttribute("aria-keyshortcuts"), /(^| )F2( |$)/);

  // Arrow keys move focus to another terminal; F2 targets the focused row.
  await row("终端 A").focus();
  await page.keyboard.press("ArrowDown");
  assert.equal(await focused(row("终端 B")), true, "ArrowDown did not focus the next terminal");
  await page.keyboard.press("F2");
  await dialog.waitFor();
  assert.equal(await focused(input), true, "rename field is not focused");
  assert.equal(await input.inputValue(), "终端 B");

  await input.fill("不应保存");
  await page.keyboard.press("Escape");
  await dialog.waitFor({ state: "hidden" });
  await row("终端 B").waitFor();
  assert.equal(await focused(row("终端 B")), true, "Escape did not return focus to the row");

  await page.keyboard.press("Shift+F2");
  assert.equal(await dialog.count(), 0, "modified F2 opened rename");

  await page.keyboard.press("F2");
  await dialog.waitFor();
  await input.fill("构建终端");
  await page.keyboard.press("Enter");
  await dialog.waitFor({ state: "hidden" });
  await row("构建终端").waitFor();
  assert.equal(await row("终端 A").count(), 1, "F2 renamed the wrong terminal");
  assert.equal(await focused(row("构建终端")), true, "Enter did not return focus to the row");

  // F2 typed inside a terminal belongs to the terminal program.
  const xterm = page.locator(".xterm-helper-textarea");
  assert.ok(await xterm.count() > 0, "no terminal input to test");
  await xterm.last().focus();
  await page.keyboard.press("F2");
  assert.equal(await dialog.count(), 0, "F2 inside a terminal opened rename");

  assert.deepEqual(errors, []);
  console.log(`${engine}: sidebar F2 rename, focus, Enter/Escape, modifiers and terminal passthrough passed`);
} finally {
  await browser.close();
}
