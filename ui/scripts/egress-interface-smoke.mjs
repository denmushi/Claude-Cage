import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const { page, browser } = await createWorkbench();
try {
  let connected = false;
  await page.route("**/api/host/interfaces", route =>
    route.fulfill({ json: { interfaces: [
      { name: "Ethernet", up: true, ipv4: true },
      { name: "Wi-Fi", up: connected, ipv4: connected },
    ] } }),
  );
  await page.getByRole("button", { name: "设置", exact: true }).click();
  await page.getByRole("button", { name: "网络与代理", exact: true }).click();
  const control = page.getByRole("combobox", { name: "出口网卡" });
  await control.scrollIntoViewIfNeeded();
  const wifi = page.getByRole("option", { name: /^Wi-Fi/ });
  await control.click();
  await wifi.waitFor();
  assert.equal(await wifi.getAttribute("aria-disabled"), "true");
  await control.press("Escape");
  assert.ok(await control.evaluate(el => el === document.activeElement));
  const adjacent = page.locator(".egress-interface-row + .settings-row");
  const before = await adjacent.boundingBox();
  connected = true;
  await control.press("Enter");
  await page.getByRole("option", { name: "Wi-Fi", exact: true, disabled: false }).waitFor({ timeout: 3000 });
  assert.deepEqual(await adjacent.boundingBox(), before);
  await control.press("ArrowDown");
  await control.press("ArrowDown");
  await control.press("Enter");
  assert.equal(await control.innerText(), "Wi-Fi");
  assert.deepEqual(await adjacent.boundingBox(), before);
  await control.click();
  assert.equal(await wifi.getAttribute("aria-selected"), "true");
  await control.press("Escape");
  assert.ok(await control.evaluate(el => el === document.activeElement));
  console.log("Wi-Fi available on reopen, keyboard selection and focus restored, adjacent row stable", before);
} finally {
  await browser.close();
}
