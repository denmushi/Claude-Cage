import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const id = "b".repeat(24);
const browserInstance = {
  id, account_id: id, number: 1, label: "研发浏览器", proxy_node_id: "fixture-node",
  browser_profile: true, browser_standalone: true, browser_only: true, running: true, generation: 1,
};
const second = { ...browserInstance, number: 2, id: "c".repeat(24), account_id: "d".repeat(24), label: "个人浏览器" };
const actions = [];
let created = false;
let verificationStatus = 400;
const { page, browser, errors, state } = await createWorkbench({
  beforeNavigate: async (page, state) => {
    state.status.account_desktops_supported = true;
    state.tabs = [{ id: "mail", title: "账号授权", kind: "web", emailVerification: true, url: "https://claude.ai/magic-link" }];
    state.active = "mail";
    await page.route("**/api/browser/login-status", route => {
      assert.deepEqual(route.request().postDataJSON(), { id: "mail" });
      return route.fulfill({ json: { status: verificationStatus } });
    });
    state.status.vm_running = state.status.ready = true;
    await page.route("**/api/claude-accounts*", route => route.fulfill({ json: {
      accounts: created ? [{ ...browserInstance, source: "managed", status: "signed_out", browser_instance_id: id }] : [],
      detection_status: "signed_out",
    }}));
    await page.route("**/api/claude-account-browsers", route => {
      assert.deepEqual(route.request().postDataJSON(), { label: "研发浏览器", proxy_node_id: "fixture-node" });
      created = true;
      return route.fulfill({ json: browserInstance });
    });
    await page.route("**/api/desktop-instances", route => route.fulfill({ json: {
      supported: true, instances: created ? [browserInstance, second] : [], accounts: [], redirects: {},
    }}));
    await page.route("**/api/desktop-instances/" + id + "/browser*", route => {
      const action = new URL(route.request().url()).pathname.split("/").at(-1);
      if (action !== "browser" && action !== "browser-ip" && action !== "browser-claude" && action !== "browser-resume") return route.fallback();
      actions.push(action);
      return route.fulfill({ json: { id: action, running: false } });
    });
    await page.route("**/api/desktop-instances/" + id + "/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1 } }));
    await page.route("**/api/desktop-instances/" + second.id + "/vnc-credentials",
      route => route.fulfill({ json: { native_input: false, display_scale: 1 } }));
    await page.route("**/api/terminals", route => {
      if (route.request().method() !== "POST") return route.fallback();
      const request = route.request().postDataJSON();
      if (request.kind === "claude") {
        assert.equal(request.claude_account_id, "login");
        state.terminals = [{ id: "project-login", title: "项目授权", workspace: request.workspace, kind: "claude-login",
          claude_account_id: id, browser_instance_id: id }];
        return route.fulfill({ json: state.terminals[0] });
      }
      if (request.claude_account_id) assert.equal(request.claude_account_id, id);
      else {
        assert.equal(request.login_proxy_node, "");
        created = true;
      }
      assert.equal(request.kind, "claude-login");
      assert.equal(request.background_login, true);
      state.terminals = [{ id: "fixture-login", kind: "claude-login", background_login: true, claude_account_id: id, browser_instance_id: id }];
      actions.push("code-login");
      return route.fulfill({ json: state.terminals[0] });
    });
  },
});
try {
  const accountPage = page.getByRole("main", { name: "Claude 账号管理", exact: true });
  await page.getByRole("navigation", { name: "主导航" }).getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("button", { name: "添加账号", exact: true }).click();
  await accountPage.getByRole("button", { name: "先在浏览器核验出口" }).click();
  await accountPage.getByLabel("账号浏览器名称").fill("研发浏览器");
  const exit = accountPage.getByRole("combobox", { name: "新账号出口" });
  const submit = accountPage.getByRole("button", { name: "创建并打开浏览器" });
  const closed = await submit.boundingBox();
  await exit.focus();
  await exit.press("Enter");
  await page.getByRole("option", { name: "测试节点" }).waitFor();
  assert.deepEqual(await submit.boundingBox(), closed);
  await exit.press("Escape");
  assert.equal(await exit.getAttribute("aria-expanded"), "false");
  assert.equal(await exit.evaluate(element => element === document.activeElement), true);
  await exit.press("Enter");
  await exit.press("ArrowDown");
  await exit.press("Enter");
  await exit.click();
  assert.equal(await page.getByRole("option", { name: "测试节点" }).getAttribute("aria-selected"), "true");
  await exit.press("Escape");
  assert.deepEqual(await submit.boundingBox(), closed);
  if (process.env.CAGE_TEST_CAPTURE) await accountPage.screenshot({ path: process.env.CAGE_TEST_CAPTURE });
  assert.deepEqual(actions, []);
  await accountPage.getByRole("button", { name: "创建并打开浏览器" }).click();

  const pane = page.getByRole("region", { name: "#01 研发浏览器" });
  await pane.getByText("账号出口 · 测试节点").waitFor();
  await pane.getByRole("button", { name: "查询出口 IP" }).click();
  await pane.getByRole("button", { name: "claude.ai" }).click();
  await pane.getByRole("button", { name: "授权 Code" }).click();
  await pane.getByRole("button", { name: "取消授权" }).waitFor();
  await pane.getByRole("button", { name: "邮箱验证" }).click();
  const accountHelp = page.getByRole("dialog", { name: "邮箱验证" });
  await accountHelp.getByText(/邮箱验证码/).waitFor();
  assert.match(await accountHelp.innerText(), /无法完成登录.*停止重试/);
  await page.keyboard.press("Escape");
  await page.getByRole("navigation", { name: "主导航" }).getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("button", { name: "返回登录窗口" }).click();
  await pane.getByRole("button", { name: "取消授权" }).waitFor();
  state.terminals.push({ id: "parallel", kind: "claude-login", background_login: true,
    claude_account_id: second.account_id, browser_instance_id: second.id });
  const openMail = page.getByRole("button", { name: "打开浏览器", exact: true });
  await openMail.click();
  const back = page.getByRole("button", { name: "返回登录窗口" });
  await back.click({ timeout: 5000 });
  const help = page.getByRole("dialog", { name: "邮箱验证" });
  await help.getByText(/HTTP 400/).waitFor();
  await help.getByText(/邮箱验证码/).waitFor();
  await page.keyboard.press("Escape");
  await help.waitFor({ state: "hidden" });
  assert(await back.evaluate(element => document.activeElement === element));
  verificationStatus = 403;
  await back.press("Enter");
  await help.getByText(/HTTP 403/).waitFor({ timeout: 5000 });
  assert.match(await help.innerText(), /无法完成登录.*停止重试/);
  assert.equal(await help.getByRole("button", { name: "取消授权" }).count(), 0);
  await help.getByRole("button", { name: "#02 个人浏览器" }).click({ timeout: 8000 });
  const otherPane = page.getByRole("region", { name: "#02 个人浏览器" });
  await otherPane.getByRole("button", { name: "邮箱验证" }).click({ timeout: 5000 });
  await accountHelp.waitFor();
  assert.equal(await accountHelp.getByRole("button", { name: "取消授权" }).count(), 0,
    "another browser must not cancel the active enrollment");
  await page.keyboard.press("Escape");
  assert.equal(actions.at(-1), "code-login");
  state.terminals = state.terminals.filter(t => t.id !== "parallel");
  await openMail.click();
  await back.click();
  await help.getByRole("button", { name: "#02 个人浏览器" }).waitFor({ state: "hidden", timeout: 8000 });
  await help.getByRole("button", { name: "#01 研发浏览器" }).click();
  await pane.getByRole("button", { name: "返回 Code 授权页" }).waitFor();
  assert.equal(actions.at(-1), "code-login", "returning to email verification must not restart OAuth");
  await pane.getByRole("button", { name: "返回 Code 授权页" }).click();
  await pane.getByRole("button", { name: "取消授权" }).click();
  await pane.getByRole("button", { name: "取消授权" }).waitFor({ state: "hidden" });
  assert.deepEqual(actions, ["browser", "browser-ip", "browser-claude", "code-login", "browser-resume"]);
  const navigation = page.getByRole("navigation", { name: "主导航" });
  await navigation.getByRole("button", { name: "账号浏览器", exact: true }).click();
  await navigation.getByRole("button", { name: "#01 研发浏览器", exact: true }).click();
  await pane.getByRole("button", { name: "授权 Code" }).waitFor();
  await navigation.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await accountPage.getByRole("button", { name: "授权 Code", exact: true }).click();
  await pane.getByRole("button", { name: "取消授权" }).waitFor();
  await pane.getByRole("button", { name: "邮箱验证" }).click();
  await accountHelp.getByRole("button", { name: "取消授权" }).click({ timeout: 4000 });
  await accountHelp.waitFor({ state: "hidden" });
  assert.equal(state.terminals.length, 0);
  await accountPage.getByRole("button", { name: "添加账号", exact: true }).waitFor();
  assert.equal(actions.at(-1), "code-login");
  // A project login is a visible terminal, separate from account enrollment.
  await page.getByRole("button", { name: /^在 .* 新建终端$/ }).first().click();
  await page.getByRole("menuitem", { name: /Claude 终端$/ }).press("Enter");
  await page.getByRole("button", { name: "创建 Claude Code 终端" }).click();
  await pane.getByRole("button", { name: "返回 Code 授权页" }).click();
  assert.equal(actions.at(-1), "browser-resume");
  state.terminals = [{ ...state.terminals[0], kind: "claude", title: "项目继续", browser_instance_id: "" }];
  await pane.waitFor({ state: "hidden" });
  await page.locator(".xterm").first().waitFor({ state: "visible" });
  assert.equal(state.tabs.some(tab => tab.incognito), false);
  assert.deepEqual(errors, []);
} finally {
  await browser.close();
}
