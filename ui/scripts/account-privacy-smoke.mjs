// Isolated fixture data only; no request reaches the Cage service or a real account.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

const profile = {
  number: 12, id: "account-12", label: "Personal alias", name: "private-command",
  email: "private@example.invalid", organization: "Example Office", enabled: true, status: "ready",
  // Guest notices: a known kind with paths, and a kind this UI does not know
  // whose raw message names the account.
  notices: [
    { id: "n1", kind: "resource_conflict", item: "CLAUDE.md", since: 1,
      local: "~/.local/share/workbench/claude-accounts/account-12/config/private-command/CLAUDE.md", shared: "~/.claude/CLAUDE.md" },
    { id: "n2", kind: "future_notice", since: 1, message: "无法同步 private@example.invalid（Personal alias）的设置" },
  ],
};
const detected = { email: "detected@example.invalid", identity: "fixture", organization: "Private Org" };
const detectionError = "读取 detected@example.invalid 的登录失败";
const desktops = {
  supported: true, redirects: {}, default_removed: false,
  accounts: [{ id: "a".repeat(24), number: 1, label: "Private desk one" }],
  instances: [
    { id: "default", number: 0, label: "默认 Desktop", running: false },
    { id: "b".repeat(24), account_id: "a".repeat(24), number: 1, label: "Private desk one", running: false },
    { id: "c".repeat(24), number: 2, label: "private-two@example.invalid", running: false },
    { id: "d".repeat(24), number: 3, label: "Private browser", running: true,
      browser_standalone: true, browser_profile: true, browser_only: true },
  ],
};
const draft = "Draft alias";
// Requests are split by meaning, not by HTTP method. `usage_panel` is how the
// open panel reads the registry while the environment runs: the controller
// answers with the same view as GET and starts a quota read, without changing
// names, emails, notes or scheduling (internal/workbench/claude_accounts_http.go).
// Any other request that is not a GET counts as a write.
const panelReads = [];
const writes = [];
const { browser, page, errors } = await createWorkbench({
  beforeNavigate: async (page, state) => {
    state.status.ready = state.status.vm_running = true;
    state.status.account_desktops_supported = true;
    state.status.desktop_catalog_revision = 1;
    await page.route("**/api/claude-accounts*", route => {
      const request = route.request();
      if (request.method() !== "GET") {
        const body = request.postDataJSON();
        if (JSON.stringify(body) === JSON.stringify({ action: "usage_panel" })) panelReads.push(body);
        else writes.push({ url: request.url(), body });
      }
      return route.fulfill({ json: { accounts: [profile], detected, detection_status: "unavailable", detection_error: detectionError, scheduling: { mode: "balanced" } } });
    });
    await page.route("**/api/desktop-instances**", route => {
      const request = route.request();
      if (request.method() !== "GET") {
        writes.push({ url: request.url(), body: request.postData() });
        return route.fulfill({ status: 409, contentType: "text/plain", body: "fixture is read-only" });
      }
      return route.fulfill({ json: desktops });
    });
  },
});
// The preference is shared by every window of this WebView; another window
// changing it reaches this one as a storage event.
const setHiddenElsewhere = hidden => page.evaluate(value => {
  localStorage.setItem("cage-hide-claude-account-names", value ? "1" : "0");
  window.dispatchEvent(new StorageEvent("storage", { key: "cage-hide-claude-account-names" }));
}, hidden);
const assertHidden = (markup, values, where) => {
  for (const value of values) assert.ok(!markup.includes(value), `${value} exposed in ${where}`);
};
try {
  page.setDefaultTimeout(8000);
  const showAccounts = page.getByRole("button", { name: "Claude 账号管理", exact: true });
  const toggle = page.getByRole("button", { name: "隐藏 Claude 账号名和邮箱", exact: true });
  const panel = page.locator(".claude-profiles");
  const editor = panel.locator(".claude-profile-rename");
  const notices = panel.locator(".claude-profile-notice");
  const verifyHidden = async () => {
    assertHidden(await panel.innerHTML(), [profile.label, profile.name, profile.email, profile.organization, profile.id,
      detected.email, detected.organization, draft], "account panel");
    // The notices and the failed detection stay visible, with names masked.
    const [known, unknown] = await notices.allTextContents();
    assert.match(known, /同名配置冲突 · CLAUDE\.md/);
    assert.match(known, /claude-accounts\/#12\/config\/#12\/CLAUDE\.md/);
    assert.match(unknown, /账号配置提示/);
    assert.match(unknown, /无法同步 #12（#12）的设置/);
    assert.equal(await panel.getByRole("alert").filter({ hasText: "读取 普通终端账号 的登录失败" }).count(), 1);
  };
  await showAccounts.click();
  // A second window can turn privacy on while a browser label is being edited.
  await panel.getByRole("button", { name: "添加账号", exact: true }).click();
  await panel.getByRole("button", { name: "先在浏览器核验出口", exact: true }).click();
  const browserName = panel.getByRole("textbox", { name: "账号浏览器名称" });
  const createBrowser = panel.getByRole("button", { name: "创建并打开浏览器" });
  await browserName.fill(draft);
  await setHiddenElsewhere(true);
  await page.getByRole("article", { name: "#12", exact: true }).waitFor();
  assertHidden(await panel.innerHTML(), [draft], "new browser name");
  assert.equal(await browserName.count(), 0);
  assert.equal(await createBrowser.isEnabled(), false);
  await toggle.click();
  assert.equal(await browserName.inputValue(), draft);
  await panel.locator(".claude-add-form").getByRole("button", { name: "取消" }).click();
  const card = page.getByRole("article", { name: "#12 Personal alias", exact: true });
  await card.getByRole("button", { name: "设置", exact: true }).click();
  const shown = await panel.innerHTML();
  for (const value of [profile.email, profile.notices[0].local, profile.notices[1].message, detectionError]) assert.ok(shown.includes(value), `${value} missing while shown`);

  // An open note editor is discarded when names are hidden and stays closed
  // when they are shown again.
  await card.getByRole("button", { name: "修改 Personal alias 的备注", exact: true }).click();
  await card.getByRole("textbox", { name: "账号备注", exact: true }).fill(draft);
  await toggle.click();
  await page.getByRole("article", { name: "#12", exact: true }).waitFor();
  await verifyHidden();
  assert.equal(await editor.count(), 0);
  await toggle.click();
  await card.waitFor();
  assert.equal(await editor.count(), 0, "note editor came back after names were shown");
  assert.ok(!(await panel.innerHTML()).includes(draft));

  await toggle.click();
  await page.getByRole("article", { name: "#12", exact: true }).waitFor();
  await verifyHidden();
  await page.reload();
  await showAccounts.click();
  await page.getByRole("article", { name: "#12", exact: true }).waitFor();
  await verifyHidden();
  await toggle.click();
  await card.waitFor();
  assert.ok((await panel.innerHTML()).includes(profile.email));

  // Desktop rows keep their number in the text while hidden, and an open
  // Desktop rename dialog closes instead of showing the stored name.
  await page.getByRole("button", { name: "Claude Desktop", exact: true }).click();
  const rowLabels = page.locator(".account-desktop-label");
  await page.getByRole("button", { name: "#01 Private desk one · 未启动", exact: true }).hover();
  await page.getByRole("group", { name: "#01 Private desk one 的操作" }).getByRole("button", { name: "重命名", exact: true }).click();
  const renameDialog = page.getByRole("dialog", { name: "重命名 Desktop" });
  assert.equal(await renameDialog.getByRole("textbox", { name: "Desktop 名称" }).inputValue(), "Private desk one");
  await setHiddenElsewhere(true);
  await renameDialog.waitFor({ state: "detached" });
  await page.getByRole("button", { name: "#02 Claude 账号 · 未启动", exact: true }).waitFor();
  assert.deepEqual(await rowLabels.allTextContents(), ["默认 Desktop", "#01 Claude 账号", "#02 Claude 账号"]);
  const desktopNav = page.locator(".account-desktop-nav");
  assertHidden(await desktopNav.innerHTML(), ["Private desk one", "private-two@example.invalid"], "Desktop list");
  assert.equal(await desktopNav.getByRole("button", { name: "重命名", exact: true }).count(), 0);
  await setHiddenElsewhere(false);
  await page.getByRole("button", { name: "#01 Private desk one · 未启动", exact: true }).waitFor();
  assert.deepEqual(await rowLabels.allTextContents(), ["默认 Desktop", "Private desk one", "private-two@example.invalid"]);
  assert.equal(await renameDialog.count(), 0);

  // A confirmation opened while names are shown switches its title when they
  // are hidden; cancelling it writes nothing.
  await page.getByRole("button", { name: "#01 Private desk one · 未启动", exact: true }).hover();
  await page.getByRole("group", { name: "#01 Private desk one 的操作" }).getByRole("button", { name: "删除", exact: true }).click();
  await page.getByRole("dialog", { name: "删除 #01 Private desk one？" }).waitFor();
  await setHiddenElsewhere(true);
  const maskedDelete = page.getByRole("dialog", { name: "删除 #01 Claude 账号？" });
  await maskedDelete.waitFor();
  assertHidden(await maskedDelete.innerHTML(), ["Private desk one"], "delete confirmation");
  await maskedDelete.getByRole("button", { name: "取消", exact: true }).click();
  await setHiddenElsewhere(false);

  // A second window can enable masking while the close hint is still visible.
  const browsers = page.getByRole("button", { name: "账号浏览器", exact: true });
  await browsers.click();
  await page.getByRole("button", { name: "#03 Private browser", exact: true }).hover();
  await page.getByRole("button", { name: "关闭 #03 Private browser" }).hover();
  await page.getByRole("tooltip", { name: "关闭 #03 Private browser" }).waitFor();
  await setHiddenElsewhere(true);
  await page.getByRole("button", { name: "#03 Claude 账号", exact: true }).waitFor();
  assertHidden(await page.locator("body").innerHTML(), ["Private browser"], "browser sidebar and close hint");
  await setHiddenElsewhere(false);
  await page.getByRole("button", { name: "#03 Private browser", exact: true }).waitFor();
  await browsers.click();

  // The panel was opened twice, once before and once after the reload.
  assert.equal(panelReads.length, 2, "each panel opening reads the registry once");
  assert.deepEqual(writes, []);
  assert.deepEqual(errors, []);

  // Phone page: a switch that failed with a message naming both accounts.
  const sid = "12345678-1234-4321-aaaa-123456789abc";
  const source = "0123456789abcdef01234567", target = "fedcba9876543210fedcba98";
  const failure = "guest: Work alias (work@example.invalid) 登录已变化";
  const session = { id: sid, workspace: "/Users/fixture/.claude-cage-workspace", title: "隐私验证", terminal_available: true,
    desktop_terminal_id: "first", can_send: true, revision: 1, account_id: source, account_label: "Personal alias", switch_policy: "ask", turns: [],
    account_switch: { id: "request-1", phase: "preparing", target_label: "Work alias", error: failure } };
  const view = { session, source_id: "12345678-1234-4321-aaaa-123456789abd", switch_policy: "ask", supported: true, candidates: [{ id: target, label: "Work alias" }] };
  const inspections = [];
  const phoneWrites = [];
  const phoneContext = await browser.newContext({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true, userAgent: "CageMobile/1" });
  const phone = await phoneContext.newPage();
  const phoneErrors = [];
  phone.on("pageerror", error => phoneErrors.push(error.message));
  await phone.route("**/api/**", route => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/account")) {
      const body = route.request().postDataJSON();
      if (JSON.stringify(body) === JSON.stringify({ action: "inspect" })) inspections.push(body);
      else phoneWrites.push(body);
      return route.fulfill({ json: view });
    }
    if (path.endsWith("/projects")) return route.fulfill({ json: { host: "测试电脑", ready: true, shared_sessions: true, projects: [{ path: session.workspace, name: ".claude-cage-workspace" }] } });
    if (path.endsWith("/sessions")) return route.fulfill({ json: { sessions: [session] } });
    return route.fulfill({ json: session });
  });
  await phone.goto((process.env.CAGE_UI_URL || "http://127.0.0.1:5198") + "/mobile.html");
  const drawer = phone.getByRole("dialog", { name: "工作区侧栏" });
  await drawer.waitFor();
  const folder = drawer.getByRole("button", { name: "项目 .claude-cage-workspace", exact: true });
  if (await folder.getAttribute("aria-expanded") === "false") await folder.click();
  await phone.getByRole("button", { name: "隐私验证", exact: true }).click();
  await phone.getByRole("button", { name: "Personal alias · 正在交接", exact: true }).click();
  const options = phone.locator(".session-account-options");
  const status = options.getByRole("status").filter({ hasText: "接续目标：" });
  assert.equal(await status.textContent(), `接续目标：Work alias · ${failure}`);
  await options.getByRole("button", { name: "隐藏 Claude 账号名和邮箱", exact: true }).click();
  await phone.getByRole("button", { name: "Claude 账号 · 正在交接", exact: true }).waitFor();
  // Still reported as a failed, unfinished switch, with the names masked.
  assert.equal(await status.textContent(), "接续目标：Claude 账号 · guest: Claude 账号 (Claude 账号) 登录已变化");
  await options.getByRole("button", { name: "重试账号交接", exact: true }).waitFor();
  assert.equal(await options.getByText("已接续至").count(), 0);
  assertHidden(await phone.locator(".session-account").first().innerHTML(), ["Personal alias", "Work alias", "work@example.invalid", source, target], "phone session account");
  await options.getByRole("button", { name: "隐藏 Claude 账号名和邮箱", exact: true }).click();
  await phone.getByRole("button", { name: "Personal alias · 正在交接", exact: true }).waitFor();
  assert.equal(await status.textContent(), `接续目标：Work alias · ${failure}`);
  assert.ok(inspections.length > 0);
  assert.deepEqual(phoneWrites, []);
  assert.deepEqual(phoneErrors, []);
  console.log(`Account, Desktop and phone session masking passed: ${panelReads.length} panel reads, ${inspections.length} session inspections, no writes.`);
} finally {
  await browser.close();
}
