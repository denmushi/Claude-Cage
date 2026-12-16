// Exercise the shared source editor without connecting to a subscription.
import assert from "node:assert/strict";
import { chooseInline, createWorkbench } from "./workbench-fixture.mjs";

const { page, browser, state, errors } = await createWorkbench({ viewport: { width: 1200, height: 960 } });
const updated_at = new Date().toISOString();
const remote = { id: "r", name: "订阅样例", host: "nodes.example.org", updated_at, remote: true, interval_hours: 8, nodes: [
  { id: "a", name: "A", type: "vless", reality_mlkem: "source" },
  { id: "b", name: "B", type: "vless", reality_mlkem: "off" },
  { id: "c", name: "C", type: "socks5" },
] };
const local = { id: "l", name: "本地样例", updated_at, remote: false, nodes: [
  { id: "d", name: "D", type: "socks5", server: "local.example", port: 443 },
  { id: "e", name: "E", type: "vless", server: "example.org", port: 443, reality_mlkem: "source" },
] };
const updates = [];
const button = name => page.getByRole("button", { name, exact: true });
const picker = page.getByRole("combobox", { name: "X25519-MLKEM768", exact: true });
const nodes = page.getByRole("combobox", { name: "节点", exact: true });
const save = button("保存节点设置");
try {
  await page.route("**/api/proxy", r => r.fulfill({ json: {
    sources: [remote, local], active: false, port: 17896, core_available: true,
  } }));
  await page.route("**/api/proxy/edit-node", r => {
    const body = r.request().postDataJSON();
    updates.push(body);
    const src = [remote, local].find(s => s.id === body.id);
    const job = { id: "edit-" + updates.length, running: false, message: "已完成" };
    if (updates.length === 1) job.error = "节点校验失败";
    else src.nodes.find(n => n.id === body.node_id).reality_mlkem = body.reality_mlkem;
    state.status.job = job;
    return r.fulfill({ json: job });
  });
  await page.getByRole("button", { name: /^设置/ }).click();
  await button("网络与代理").click();
  await page.getByRole("tab", { name: "订阅", exact: true }).click();
  const open = async source => button("编辑 " + source.name).click();
  await open(remote);
  await picker.waitFor({ timeout: 4000 });
  assert.equal(await picker.innerText(), "跟随来源");
  await page.locator(".proxy-node-edit").evaluate(el => el.scrollIntoView({ block: "center" }));
  const position = await nodes.boundingBox();
  await picker.press("Enter");
  const selected = page.getByRole("option", { selected: true });
  await selected.waitFor();
  assert.equal(await selected.innerText(), "跟随来源");
  assert.deepEqual(await nodes.boundingBox(), position);
  if (process.env.CAGE_REALITY_SCREENSHOT) await page.screenshot({ path: process.env.CAGE_REALITY_SCREENSHOT, animations: "disabled" });
  await picker.press("Escape");
  assert.equal(await picker.evaluate(el => el === document.activeElement), true);
  assert.deepEqual(await nodes.boundingBox(), position);
  await picker.press("Enter");
  await picker.press("ArrowDown");
  await picker.press("Enter");
  assert.equal(await picker.innerText(), "始终开启");
  await chooseInline(nodes, "a");
  assert.equal(await picker.innerText(), "始终开启");
  await chooseInline(nodes, "b");
  await page.getByText("放弃尚未保存的修改？", { exact: true }).waitFor({ timeout: 3000 });
  await page.keyboard.press("Escape");
  assert.equal(await picker.innerText(), "始终开启");
  const sourceName = page.getByLabel("来源名称", { exact: true });
  await sourceName.fill("正在编辑");
  await save.click();
  await page.getByText("节点校验失败", { exact: true }).first().waitFor();
  assert.equal(await picker.innerText(), "始终开启");
  await save.click();
  await page.getByText("已完成", { exact: true }).first().waitFor();
  assert.equal(await sourceName.inputValue(), "正在编辑");
  assert.equal(await save.isDisabled(), true);
  assert.deepEqual(updates[0], { id: "r", node_id: "a", reality_mlkem: "on" });
  assert.deepEqual(updates[1], updates[0]);
  await button("取消").click();
  await open(remote);
  assert.equal(await picker.innerText(), "始终开启");
  await chooseInline(nodes, "b");
  assert.equal(await picker.innerText(), "始终关闭");
  await chooseInline(picker, "source");
  await button("取消").click();
  assert.equal(updates.length, 2);
  await open(local);
  assert.equal(await picker.count(), 0);
  await chooseInline(nodes, "e");
  await chooseInline(picker, "off");
  await save.click();
  await page.getByText("已完成", { exact: true }).first().waitFor();
  assert.deepEqual(updates[2], { id: "l", node_id: "e", reality_mlkem: "off" });
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
