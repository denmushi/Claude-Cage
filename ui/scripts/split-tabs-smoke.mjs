// Exercise the actual pointer paths in an isolated workbench.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const { page, state, browser, errors } = await createWorkbench();
try {
  await page.getByRole("button", { name: "启动 Cage 环境", exact: true }).click();
  await page.getByRole("heading", { name: "Cage 环境已就绪" }).waitFor();
  await page.getByRole("button", { name: "打开浏览器", exact: true }).click();
  await page.getByRole("tablist", { name: "浏览器标签页" }).waitFor();
  await page.getByRole("button", { name: "新建网页", exact: true }).click();
  const workspace = page.locator("main.workspace");
  const tabs = page.locator(".browser-tabs [role=tab]");
  const first = state.tabs[0].id;
  const second = state.tabs[1].id;
  // A WebKit trackpad tap with an active IME can deliver the release first.
  // There is no second release and the pointer continues moving unpressed.
  async function reversedTap(target, nativeClick = false) {
    await target.evaluate((el, click) => {
      const { x, y } = el.getBoundingClientRect();
      const init = { pointerId: 1, pointerType: "mouse", isPrimary: true, buttons: 0,
        button: 0, bubbles: true, cancelable: true, clientX: x + 5, clientY: y + 5 };
      el.dispatchEvent(new PointerEvent("pointerup", init));
      el.dispatchEvent(new PointerEvent("pointerdown", init));
      if (click) el.click();
      el.dispatchEvent(new PointerEvent("pointermove", { ...init, button: -1, clientX: x + 90 }));
    }, nativeClick);
  }
  const sidebarHandle = page.locator(".sidebar-resize-handle");
  const before = await sidebarHandle.getAttribute("aria-valuenow");
  await reversedTap(sidebarHandle);
  assert.equal(await sidebarHandle.getAttribute("aria-valuenow"), before, "a tap must not resize the sidebar");
  const activations = () => state.requests.filter(r => r.path === "/browser/activate").length;
  const initial = activations();
  for (const [index, hasClick] of [[0, false], [1, true]]) {
    await reversedTap(tabs.nth(index), hasClick);
    await page.waitForFunction(i => document.querySelectorAll(".browser-tabs [role=tab]")[i]?.getAttribute("aria-selected") === "true",
      index, { timeout: 2000 });
    await page.waitForTimeout(120);
    assert.equal(await page.locator(".browser-tab.dragging").count(), 0);
    assert.equal(activations(), initial + index + 1, "each tap selects its tab exactly once");
  }
  await reversedTap(page.locator(".browser-tab .tab-close").last());
  await page.waitForTimeout(120);
  assert.equal(state.tabs.length, 2, "a reordered press must not synthesize a close action");
  await reversedTap(tabs.first());
  await page.keyboard.press("Escape");
  await page.waitForTimeout(120);
  assert.equal(activations(), initial + 2, "new input cancels a pending tab selection");
  async function drag(tab, fraction, cancel = false) {
    await tab.click({ trial: true });
    const from = await tab.boundingBox();
    const to = await workspace.boundingBox();
    await page.mouse.move(from.x + from.width / 2, from.y + from.height / 2);
    await page.mouse.down();
    await page.mouse.move(to.x + fraction * to.width, to.y + to.height / 2, { steps: 6 });
    await workspace.locator(fraction < 0.5 ? ".split-drop.split-left" : ".split-drop.split-right").waitFor();
    if (cancel) await page.keyboard.press("Escape");
    await page.mouse.up();
    await workspace.locator(".split-drop").waitFor({ state: "hidden" });
  }

  // Reordering inside the strip must still work independently of pane drops.
  await page.waitForFunction(() => {
    const list = [...document.querySelectorAll(".browser-tab")];
    return list.length === 2 && list.every(tab => tab.getBoundingClientRect().width >= 100);
  });
  const start = await tabs.first().boundingBox();
  const end = await tabs.last().boundingBox();
  await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(end.x + end.width - 3, end.y + end.height / 2, { steps: 10 });
  await page.mouse.up();
  await page.waitForFunction(id => document.querySelector(".browser-tab").dataset.tabId === id, second);
  const firstTab = page.locator(`.browser-tab[data-tab-id="${first}"] [role=tab]`);
  await drag(firstTab, 0.25, true);
  assert.equal(await workspace.locator(".browser-header-cell").count(), 1);
  await drag(firstTab, 0.75);
  const cells = workspace.locator(".browser-header-cell");
  const left = cells.first(), right = cells.last();
  await right.locator(`[data-browser-tab="${first}"]`).waitFor();
  await left.locator(`[data-browser-tab="${second}"]`).waitFor();
  await workspace.locator(".remote-view:not(.concealed)").waitFor();
  const surface = await workspace.locator(".remote-view:not(.concealed)").boundingBox();
  const box = await workspace.boundingBox();
  assert.equal(Math.round(surface.width), Math.round(box.width));
  assert.ok(state.split.left === second && state.split.right === first);
  const leftAddress = left.getByRole("textbox", { name: "网页地址或搜索" });
  await leftAddress.fill("https://example.com/left");
  await leftAddress.press("Enter");
  assert.equal(state.requests.filter(r => r.path === "/browser/navigate").at(-1).body.id, second);
  assert.equal(await right.getByRole("textbox", { name: "网页地址或搜索" }).inputValue(), state.tabs.find(t => t.id === first).url);
  await left.getByRole("button", { name: "退出分屏" }).click();
  assert.equal(await tabs.count(), 2);
  await page.waitForFunction(() => document.querySelectorAll(".browser-header-cell").length === 1);

  await drag(firstTab, 0.25);
  await left.locator(`[data-browser-tab="${first}"]`).waitFor();
  await page.locator(`.browser-tab[data-tab-id="${first}"] .tab-close`).click();
  await page.waitForFunction(() => !document.querySelector(".workspace-split"));
  await page.setViewportSize({ width: 820, height: 558 });
  const term = { id: "split-term", title: "分屏终端", workspace: state.settings.workspace };
  state.terminals.push(term);
  const terminal = page.getByRole("tab", { name: term.title, exact: true });
  await terminal.waitFor();
  assert.equal(state.terminalConnections, 0, "an unopened terminal has no stream");
  await drag(terminal, 0.75);
  const terminalRight = workspace.locator(".terminal-lane.split-right:visible");
  await terminalRight.getByText(term.title, { exact: true }).waitFor();
  await terminalRight.locator(".xterm-rows").getByText(/Linux terminal/).waitFor();
  assert.equal(state.terminalConnections, 1, "showing the terminal opens its first stream");
  const browserBox = await workspace.locator(".browser-lane .browser-chrome").boundingBox();
  const terminalBox = await terminalRight.locator("header").boundingBox();
  assert.ok(browserBox.x + browserBox.width <= terminalBox.x + 1);
  assert.ok((await terminalRight.locator(".terminal-view").boundingBox()).y <
    (await workspace.locator(".browser-lane .remote-view").boundingBox()).y);
  await workspace.locator(".browser-chrome .address-bar input").click();
  await terminalRight.locator("textarea.xterm-helper-textarea").click({ force: true });
  assert.equal(await workspace.locator(".browser-chrome").count(), 1);
  assert.equal(state.terminalConnections, 1, "moving focus between visible panes keeps the stream");
  const secondTerm = { ...term, id: "split-term-2", title: "第二个终端" };
  state.terminals.push(secondTerm);
  const secondTerminal = page.getByRole("tab", { name: secondTerm.title, exact: true });
  await secondTerminal.waitFor();
  assert.equal(state.terminalConnections, 1);
  await drag(secondTerminal, 0.25);
  const terminalPane = id => workspace.locator(`[data-terminal-pane="terminal:${id}"]:visible`);
  const primaryPane = terminalPane(term.id);
  const newPane = terminalPane(secondTerm.id);
  await newPane.getByText(secondTerm.title, { exact: true }).waitFor();
  await primaryPane.getByText(term.title, { exact: true }).waitFor();
  await newPane.locator(".xterm-rows").getByText(/Linux terminal/).waitFor();
  assert.equal(state.terminalConnections, 2);
  const firstBox = await newPane.boundingBox();
  const secondBox = await primaryPane.boundingBox();
  assert.ok(firstBox.x + firstBox.width < secondBox.x);
  assert.equal(await workspace.getByRole("tablist").count(), 0);
  assert.equal(await workspace.locator(".terminal-chrome:visible").count(), 2);
  assert.equal(await workspace.locator(".terminal-view:not(.concealed)").count(), 2);
  await page.setViewportSize({ width: 1360, height: 850 });
  // Hold a list fetched before creation until the new pane is visible.
  const staleList = Promise.withResolvers();
  const releaseList = Promise.withResolvers();
  const terminalRoute = "**/api/terminals";
  let holding = true;
  const holdList = async route => {
    if (!holding || route.request().method() !== "GET") return route.fallback();
    const snapshot = structuredClone(state.terminals);
    staleList.resolve();
    await releaseList.promise;
    await route.fulfill({ json: snapshot });
  };
  await page.route(terminalRoute, holdList);
  await staleList.promise;
  await primaryPane.getByRole("button", { name: "向下拆分" }).click();
  await page.getByRole("menuitem", { name: "普通终端", exact: true }).click();
  const third = terminalPane(state.terminals.at(-1).id);
  await third.waitFor();
  // Removing the handler here also releases outstanding intercepted requests.
  // Let the stale response reach the workbench before removing the handler.
  holding = false;
  const thirdID = state.terminals.at(-1).id;
  const freshList = page.waitForResponse(async response => {
    if (new URL(response.url()).pathname !== "/api/terminals" || response.request().method() !== "GET") return false;
    return (await response.json()).some(row => row.id === thirdID);
  });
  releaseList.resolve();
  await freshList;
  await page.unroute(terminalRoute, holdList);
  await third.waitFor();
  const below = await third.boundingBox();
  const above = await primaryPane.boundingBox();
  assert.equal(above.x, below.x);
  assert.ok(above.y + above.height < below.y);

  await page.getByRole("button", { name: "收起侧栏", exact: true }).click();
  const expandSidebar = workspace.getByRole("button", { name: "展开侧栏", exact: true });
  const leftExpandSidebar = newPane.getByRole("button", { name: "展开侧栏", exact: true });
  await leftExpandSidebar.waitFor();
  await primaryPane.locator(".xterm-screen").click();
  assert.equal(await primaryPane.getAttribute("data-focused"), "true");
  assert.equal(await expandSidebar.count(), 1);
  await leftExpandSidebar.click();

  const vertical = workspace.getByRole("separator", { name: "调整终端窗格宽度" });
  const horizontal = workspace.getByRole("separator", { name: "调整终端窗格高度" });
  const value = separator => separator.getAttribute("aria-valuenow");
  const initialWidth = await value(vertical);
  await reversedTap(vertical);
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  assert.equal(await value(vertical), initialWidth, "a tap must not move the terminal divider");
  await vertical.press("ArrowLeft");
  assert.ok(Number(await value(vertical)) < Number(initialWidth));
  const resizedWidth = await value(vertical);
  const grip = await horizontal.boundingBox();
  await page.mouse.move(grip.x + grip.width / 2, grip.y + grip.height / 2);
  await page.mouse.down();
  await page.mouse.move(grip.x + grip.width / 2, grip.y + 45, { steps: 5 });
  await page.mouse.up();
  assert.ok(Number(await value(horizontal)) > 50);
  assert.equal(await value(vertical), resizedWidth);
  if (process.env.CAGE_SPLIT_SCREENSHOT) await workspace.screenshot({ path: process.env.CAGE_SPLIT_SCREENSHOT });

  // Move the running left terminal above the bottom pane without reconnecting it.
  const beforeMove = state.terminalConnections;
  const handle = await secondTerminal.boundingBox();
  const dest = await third.boundingBox();
  await page.mouse.move(handle.x + handle.width / 2, handle.y + handle.height / 2);
  await page.mouse.down();
  await page.mouse.move(dest.x + dest.width / 2, dest.y + 52, { steps: 10 });
  await workspace.locator(".split-drop.split-top").waitFor();
  await page.mouse.up();
  await page.waitForFunction(() => document.querySelectorAll('.terminal-divider-y').length === 2);
  assert.equal(state.terminalConnections, beforeMove);
  await newPane.getByRole("button", { name: "关闭当前标签", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "关闭终端", exact: true }).click();
  await newPane.waitFor({ state: "hidden" });
  await page.waitForFunction(() => document.querySelectorAll('[data-terminal-pane]:not([hidden])').length === 2);
  assert.equal(await third.getAttribute("data-focused"), "true");
  // Visit another environment before returning to this focused pane.
  const originalDirectory = state.status.environment_directory;
  const originalTerminals = state.terminals;
  state.status.environment_directory = "/another-environment";
  state.terminals = [{ ...term, id: "other-terminal", title: "另一环境终端" }];
  await page.getByRole("tab", { name: "另一环境终端", exact: true }).click();
  await terminalPane("other-terminal").waitFor();
  state.status.environment_directory = originalDirectory;
  state.terminals = originalTerminals;
  await third.waitFor();
  await page.waitForFunction(id => document.querySelector(`[data-terminal-pane="terminal:${id}"]`)?.dataset.focused === "true",
    thirdID);
  await third.getByRole("button", { name: "退出分屏" }).click();
  await horizontal.waitFor({ state: "hidden" });
  assert.equal(await workspace.locator("[data-terminal-pane]:visible").count(), 1);
  assert.equal(state.terminals.length, 2);

  // Both tabs still exist. A global preference from a different environment
  // must not replace this environment's last focused pane on reload.
  const thirdTitle = state.terminals.find(tab => tab.id === thirdID).title;
  await page.evaluate(id => localStorage.setItem("cage-active", "terminal:" + id), term.id);
  await page.reload();
  await page.waitForFunction(title => document.title === title + " · Cage", thirdTitle);

  // A first visit after an upgrade can still use the old client preference.
  state.status.environment_directory = "/never-visited";
  await page.evaluate(id => localStorage.setItem("cage-active", "terminal:" + id), term.id);
  await page.reload();
  await page.waitForFunction(title => document.title === title + " · Cage", term.title);
  assert.deepEqual(errors, []);
  console.log("Passed: cancel, left/right drops, pane focus, native split, independent headers and navigation, nested terminal splits, pointer/keyboard resize, move, close, exit, stale-list rejection and per-environment pane focus");
} finally {
  await browser.close();
}
