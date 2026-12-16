import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const choice = { id: "mode", title: "模式", type: "choice", value: "A", choices: ["A", "B", "C"] };
const plugin = { name: "notes", display_name: "笔记", kind: "host", supported: true, enabled: true,
  settings: [choice, { id: "title", title: "标题", type: "string", value: "" }] };
const { page, browser } = await createWorkbench({
  beforeNavigate(page, state) {
    state.status.local_vm_storage = true;
    return page.route("**/api/host-tools**", route => {
      if (route.request().method() === "POST") {
        const change = route.request().postDataJSON();
        assert.equal(change.plugin, "notes");
        choice.value = change.settings.mode;
      }
      return route.fulfill({ json: { directory: "/tmp/plugins", enabled: true, available: true,
        plugins: [plugin], catalog: [], entries: [], drafts: [] } });
    });
  },
});

async function openSettings() {
  await page.getByRole("button", { name: "插件", exact: true }).click();
  await page.getByRole("complementary", { name: "插件", exact: true }).getByRole("button", { name: /笔记/ }).click();
  await page.getByRole("tab", { name: /设置/ }).click();
}
try {
  await openSettings();
  const picker = page.getByRole("combobox", { name: "模式" });
  const title = page.getByLabel("标题", { exact: true });
  const field = await title.boundingBox();
  assert.equal((await picker.boundingBox()).height, field.height);
  assert.equal(await picker.evaluate(el => getComputedStyle(el).justifyContent), "space-between");
  assert.equal(await picker.evaluate(el => getComputedStyle(el).fontSize), await title.evaluate(el => getComputedStyle(el).fontSize));
  await picker.press("Enter");
  const list = page.getByRole("listbox");
  await list.waitFor();
  assert.equal(await list.getByRole("option", { selected: true }).innerText(), "A");
  assert.deepEqual(await title.boundingBox(), field);
  await picker.press("End");
  await picker.press("Escape");
  await list.waitFor({ state: "hidden" });
  assert.equal((await picker.innerText()).trim(), "A");
  assert.ok(await picker.evaluate(el => el === document.activeElement));
  await picker.press("Space");
  await picker.press("End");
  await picker.press("Enter");
  assert.deepEqual(await title.boundingBox(), field);
  const saved = page.waitForResponse(r => new URL(r.url()).pathname === "/api/host-tools" && r.request().method() === "POST");
  await page.getByRole("button", { name: "保存", exact: true }).click();
  await saved;
  assert.equal(choice.value, "C");
  await page.reload();
  await openSettings();
  assert.equal((await picker.innerText()).trim(), "C");
  console.log("Plugin choice matches nearby fields and preserves focus, layout and the saved value.");
} finally {
  await browser.close();
}
