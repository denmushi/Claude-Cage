import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { createWorkbench, chooseInline } from "./workbench-fixture.mjs";

// Drives the shared workbench with an isolated account registry. No real credentials or VM.
const { browser, page, state, errors } = await createWorkbench();
const profiles = [];
const starts = [];
let assignedProfile = 0;
let failRefresh = false;
let revokeAtAutoLaunch = false;
let accountRequests = 0;
const usageRequests = [];
const scheduling = { mode: "balanced", switch_policy: "ask" };
const initialAccounts = Promise.withResolvers();
let savingUsage;
let heldRefresh = null;
let offlineUsage = false;
let panelWorker = false;
let usageUnavailable = "";
let defaultLogin = null;
let detectionError = "";
let lastLoginNotice = "";
const scheduleUpdates = () => usageRequests.filter(request => request.action === "update" && request.enabled !== undefined);
const profileCard = (label) => {
  const profile = profiles.find(p => p.label === label || p.email === label);
  return page.getByRole("article", { name: profile?.number ? `#${String(profile.number).padStart(2, "0")} ${label}` : label, exact: true });
};
const now = Math.floor(Date.now() / 1000);
const usageStamp = row => row.locator(".claude-quota-age time");
const usageStatus = (row, text) => row.getByTitle(new RegExp("^" + text));
const openAccounts = async () => {
  await page.getByRole("button", { name: "Claude 账号管理", exact: true }).click();
  await page.getByRole("main", { name: "Claude 账号管理", exact: true }).waitFor();
  assert.ok(await page.getByRole("navigation", { name: "主导航" }).isVisible());
  assert.equal(await page.getByRole("dialog", { name: "Claude 账号管理", exact: true }).count(), 0);
};

async function checkLongAccountList() {
  const total = 40;
  for (let number = profiles.length + 1; number <= total; number++) {
    profiles.push({
      number, id: "profile-" + number, label: "测试账号 " + number, enabled: true, status: "ready",
      email: `user.${number}@example.test`, plan: "Pro",
      quota: { observed_at: now, five_hour: { used_percentage: 28, resets_at: now + 6000 },
        seven_day: { used_percentage: 64, resets_at: now + 200000 } },
    });
  }
  await openAccounts();
  const list = page.getByRole("region", { name: "账号列表", exact: true });
  const last = profileCard("测试账号 " + total);
  await last.waitFor({ state: "attached" });
  assert.equal(await list.getByRole("article").count(), total);
  const header = page.getByRole("heading", { name: "Claude 账号管理", exact: true });
  const add = page.getByRole("button", { name: "添加账号", exact: true });
  const headerY = (await header.boundingBox()).y;
  const addY = (await add.boundingBox()).y;
  assert.ok(headerY >= 0 && addY >= 0);
  assert.ok(await list.evaluate((el) => el.scrollHeight > el.clientHeight * 2 && el.clientHeight > 0));
  await list.hover();
  await page.mouse.wheel(0, 640);
  await page.waitForFunction((el) => el.scrollTop > 0, await list.elementHandle());
  assert.ok(Math.abs((await header.boundingBox()).y - headerY) <= 1, "scrolling must not move the panel title");
  assert.ok(Math.abs((await add.boundingBox()).y - addY) <= 1, "the add action must stay in view");

  await add.focus();
  const reachableControls = await list.locator("button:not(:disabled),input:not(:disabled),[tabindex='0']").count();
  // On macOS, WebKit's all-controls traversal uses Option-Tab.
  const nextControl = process.platform === "darwin" && browser.browserType().name() === "webkit" ? "Alt+Tab" : "Tab";
  let reached = false;
  for (let step = 0; step < reachableControls + 5; step++) {
    await page.keyboard.press(nextControl);
    if (await last.evaluate((row) => row.contains(document.activeElement))) {
      reached = true;
      break;
    }
  }
  assert.ok(reached, "tab navigation must reach a control in the last account");
  const visibleFocus = await list.evaluate((el) => {
    const focused = document.activeElement.getBoundingClientRect();
    const viewport = el.getBoundingClientRect();
    return focused.top >= viewport.top - 1 && focused.bottom <= viewport.bottom + 1;
  });
  assert.ok(visibleFocus, "the account list must scroll the focused control into view");
  assert.ok(Math.abs((await add.boundingBox()).y - addY) <= 1);

  for (const width of [1280, 520, 375]) {
    await page.setViewportSize({ width, height: 700 });
    const bounds = await list.evaluate((el) => ({ scroll: el.scrollWidth, client: el.clientWidth,
      document: document.documentElement.scrollWidth, viewport: window.innerWidth }));
    assert.ok(bounds.scroll <= bounds.client + 1 && bounds.document <= bounds.viewport + 1,
      `the account list must fit a ${width}px viewport horizontally: ${JSON.stringify(bounds)}`);
    const first = await last.getByRole("progressbar", { name: "5h 已用额度" }).boundingBox();
    const second = await last.getByRole("progressbar", { name: "7d 已用额度" }).boundingBox();
    assert.ok(first.width > 0 && Math.abs(first.x - second.x) <= 1 && Math.abs(first.width - second.width) <= 1,
      "5h and 7d progress bars must start and end at the same horizontal positions");
    assert.ok(first.y + first.height <= second.y, "the two limits occupy separate rows");
  }
  await page.getByRole("button", { name: "工作台", exact: true }).click();
  await page.setViewportSize({ width: 1280, height: 850 });
}

async function checkLocalCountdown() {
  const frozen = new Date("2030-01-01T08:00:00Z");
  await page.clock.install({ time: new Date(+frozen - 60_000) });
  await page.reload();
  await page.getByRole("tab", { name: "终端 4 · 工作", exact: true }).waitFor();
  await page.clock.pauseAt(frozen);
  const seconds = +frozen / 1000;
  profiles[0].quota = { observed_at: seconds, five_hour: { used_percentage: 28, observed_at: seconds - 900, resets_at: seconds + 5 },
    seven_day: { used_percentage: 64, observed_at: seconds, resets_at: seconds + 7200 } };
  await openAccounts();
  const row = profileCard("工作");
  await row.getByText("5 秒后", { exact: true }).waitFor();
  await row.getByText("刚刚", { exact: true }).waitFor();
  await page.getByText("正在查询账号用量…").waitFor({ state: "hidden" });
  const requestsBefore = accountRequests;
  const wavesBefore = usageRequests.filter((r) => r.action === "usage_panel").length;
  await page.clock.runFor(2000);
  await row.getByText("3 秒后", { exact: true }).waitFor();
  await page.clock.runFor(3000);
  await row.getByText("等待更新", { exact: true }).waitFor();
  assert.equal(await row.getByText("28%", { exact: true }).count(), 0, "expired quota cannot remain current");
  const expired = row.getByRole("group", { name: "5h 额度" });
  assert.equal(await expired.getByRole("progressbar").count(), 0);
  const history = expired.getByText(/^上次 28% ·/);
  assert.equal(await history.locator("time").getAttribute("datetime"), new Date((seconds - 900) * 1000).toISOString());
  await row.getByText("64%", { exact: true }).waitFor();
  assert.equal(accountRequests, requestsBefore, "countdown ticks and expiry must not poll the account API");
  const updatesBefore = scheduleUpdates().length;
  defaultLogin = { identity: "fresh-session", email: "new@example.test", plan: "Pro" };
  await page.clock.runFor(8000);
  await page.getByRole("article").filter({hasText:defaultLogin.email}).getByRole("checkbox", {name:"参与自动分配", checked:false}).waitFor();
  assert.equal(scheduleUpdates().length, updatesBefore, "discovering a new default identity during polling cannot enroll it");
  assert.equal(usageRequests.filter((r) => r.action === "usage_panel").length, wavesBefore, "12-second panel polling cannot start another usage query");
  assert.ok(usageRequests.some((r) => !r.action && r.visible), "a visible panel keeps the existing queue alive via GET");
  await page.clock.runFor(47_000);
  await row.getByText("1 分钟前", { exact: true }).waitFor();
  await page.clock.runFor(240_000);
  await row.getByText("5 分钟前", { exact: true }).waitFor();
}

async function checkManualUsage() {
  const settings = page.getByRole("button", { name: "均衡分配", exact: true });
  const toggle = page.getByRole("checkbox", { name: "仅手动查询额度" });
  await settings.click();
  assert.equal(await toggle.isChecked(), false);
  // Another window changed handoff consent since this panel was loaded.
  scheduling.switch_policy = "wait";
  savingUsage = Promise.withResolvers();
  const save = page.waitForRequest(r => r.url().endsWith("/api/claude-accounts") && r.postDataJSON()?.action === "scheduling");
  await toggle.press("Space");
  await save;
  assert.ok(await toggle.evaluate(node => node === document.activeElement), "saving the manual preference lost focus");
  await page.keyboard.press("Space");
  savingUsage.resolve();
  await page.getByText("点击“检查状态”更新额度。没有有效读数时，自动接续会等待。").waitFor();
  assert.ok(await toggle.evaluate(node => node === document.activeElement));
  assert.equal(usageRequests.filter(r => r.action === "scheduling").length, 1);
  assert.deepEqual(scheduling, { mode: "balanced", switch_policy: "wait", manual_usage_only: true });
  await page.getByRole("button", { name: "工作台", exact: true }).click();
  const before = usageRequests.length;
  await openAccounts();
  await settings.click();
  assert.equal(await toggle.isChecked(), true);
  await page.clock.runFor(25_000);
  assert.ok(!usageRequests.slice(before).some(r => r.action === "usage_panel" || r.visible),
    "manual mode must neither start a batch nor poll the idle panel");
  const row = profileCard("工作");
  await row.getByText("64%", { exact: true }).waitFor();
  const refreshed = page.waitForResponse(r => r.url().endsWith("/api/claude-accounts") && r.request().postDataJSON()?.action === "refresh");
  await row.getByRole("button", { name: "检查状态" }).click();
  await refreshed;
  assert.deepEqual(usageRequests.slice(before).filter(r => r.action === "refresh").map(r => r.id), [profiles[0].id]);
  const resumed = page.waitForResponse(r => r.url().endsWith("/api/claude-accounts") && r.request().postDataJSON()?.action === "usage_panel");
  await toggle.click();
  await resumed;
  assert.equal(scheduling.manual_usage_only, false);
}

async function checkUsagePanel() {
  const profile = profiles[0];
  const waves = () => usageRequests.filter((r) => r.action === "usage_panel").length;
  const before = waves();
  panelWorker = true;
  await openAccounts();
  const row = profileCard(profile.label);
  await page.getByText("正在查询账号用量…", { exact: true }).waitFor();
  profile.usage_checking = true;
  await usageStatus(row, "正在查询额度…").waitFor();
  assert.equal(waves(), before + 1, "opening the panel initiates one real usage request");
  assert.equal(await row.getByRole("button", { name: "检查状态" }).isEnabled(), false);
  panelWorker = false;
  Object.assign(profile, { usage_checking: false, usage_status: "cached", usage_checked_at: now });
  await usageStatus(row, "本次只有缓存读数").waitFor();
  await row.getByText("23%", { exact: true }).waitFor();
  await row.getByText("历史读数", { exact: true }).waitFor();
  await page.setViewportSize({ width: 375, height: 700 });
  const list = page.getByRole("region", { name: "账号列表", exact: true });
  assert.ok(await list.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), "window history fits the narrow account list");
  await page.setViewportSize({ width: 1280, height: 850 });
  assert.equal(waves(), before + 1, "polling the completed query does not start another query");
  const back = page.getByRole("button", { name: "工作台", exact: true });
  await back.click();
  offlineUsage = true;
  await openAccounts();
  await usageStatus(row, "环境离线，无法查询").waitFor();
  await row.getByText("23%", { exact: true }).waitFor();
  assert.equal(await row.getByRole("button", { name: "检查状态" }).isEnabled(), false);
  await back.click();
  offlineUsage = false;
  usageUnavailable = "网络已暂停，恢复连接后可查询订阅额度";
  await openAccounts();
  await page.getByText(usageUnavailable).waitFor();
  assert.equal(await row.getByRole("button", { name: "检查状态" }).isEnabled(), false);
  assert.equal(await page.getByRole("button", { name: "添加账号", exact: true }).isEnabled(), true);
  await back.click();
  usageUnavailable = "";
  profile.usage_status = "not_applicable";
  await openAccounts();
  await usageStatus(row, "当前登录不提供订阅额度").waitFor();
  await row.getByText("历史读数", { exact: true }).waitFor();
  await back.click();
  // An upstream probe failure is also a normal panel response, distinct from an HTTP transport error.
  profile.usage_status = "error";
  profile.usage_checked_at = now;
  await openAccounts();
  await usageStatus(row, "额度查询失败").waitFor();
  const failedFive = row.getByRole("group", { name: "5h 额度" });
  assert.equal(await failedFive.locator("time").getAttribute("datetime"), new Date((now - 3600) * 1000).toISOString());
  const failedWeek = row.getByRole("group", { name: "7d 额度" });
  assert.equal(await failedWeek.getByRole("progressbar").count(), 0);
  assert.equal(await failedWeek.getByText(/^上次 100% ·/).locator("time").getAttribute("datetime"), new Date((now - 7200) * 1000).toISOString());
  await back.click();
}
try {
  await page.route("**/api/claude-accounts*", async (route) => {
    accountRequests++;
    const body = route.request().postDataJSON();
    usageRequests.push({ ...body, visible: new URL(route.request().url()).searchParams.get("panel") === "visible" });
    if (body) assert.ok(["update", "refresh", "cancel", "usage_panel", "scheduling"].includes(body.action));
    await initialAccounts.promise;
    if (body?.action === "scheduling") {
      await savingUsage?.promise;
      Object.assign(scheduling, body.scheduling);
    }
    if (defaultLogin && !detectionError && !offlineUsage && !profiles.some(a => a.identity === defaultLogin.identity)) {
      profiles.push({ ...defaultLogin, number: profiles.length + 1, id: "default-" + defaultLogin.identity,
        source: "default", label: defaultLogin.email, enabled: false, status: "ready" });
    }
    if (body?.action === "cancel") {
      const index = profiles.findIndex((profile) => profile.id === body.id);
      assert.equal(index, 0);
      profiles.splice(index, 1);
    }
    if (body?.action === "update") Object.assign(profiles.find((a) => a.id === body.id),
      body.label !== undefined ? { label: body.label } : { enabled: body.enabled });
    if (body?.action === "refresh" && failRefresh)
      return route.fulfill({ status: 503, contentType: "text/plain; charset=utf-8", body: "暂时无法检查登录" });
    if (body?.action === "refresh" && heldRefresh) await heldRefresh.promise;
    const refreshed = body?.action === "refresh" && profiles.find(a => a.id === body.id);
    if (refreshed?.source === "default") Object.assign(refreshed, { usage_status: "unavailable", usage_checked_at: now });
    return route.fulfill({ json: { accounts: profiles, scheduling, detection_status: offlineUsage ? "offline" : detectionError ? "unavailable" : defaultLogin ? "ready" : "signed_out",
      detection_error: detectionError, login_notice: lastLoginNotice, usage_panel_running: panelWorker,
      usage_unavailable_reason: usageUnavailable } });
  });
  await page.route("**/api/terminals", async (route) => {
    const body = route.request().postDataJSON();
    if (!body) return route.fulfill({ json: state.terminals.filter(t => !t.background_login || !t.closed) });
    starts.push(body);
    const automatic = body.claude_account_id === "auto";
    const selected = automatic ? profiles[assignedProfile] : profiles.find(a => a.id === body.claude_account_id);
    // A concurrent change can revoke an otherwise eligible account after the picker opens.
    if (automatic && revokeAtAutoLaunch) { selected.enabled = false; revokeAtAutoLaunch = false; }
    if (body.kind === "claude" && automatic && profiles.length && !selected?.enabled)
      return route.fulfill({ status: 409, contentType: "text/plain; charset=utf-8", body: "没有可用 Claude 账号" });
    const terminal = { id: String(starts.length), title: "终端 " + starts.length, kind: body.kind, worktree: body.worktree,
      workspace: body.workspace || state.settings.workspace, background_login: body.background_login,
      claude_account_id: selected?.id, claude_account_source: selected?.source };
    state.terminals.push(terminal);
    return route.fulfill({ json: terminal });
  });
  state.status.vm_running = state.status.ready = true;
  await page.reload();
  await page.getByRole("button", { name: /^在 .* 新建终端$/ }).waitFor();
  assert.equal(usageRequests.filter((r) => r.action === "usage_panel").length, 0, "launching the workbench must not query subscription usage");
  const plus = page.getByRole("button", { name: /^在 .* 新建终端$/ });
  const launchClaude = async (account, handoff = false, expectedDefault, worktreeName) => {
    await plus.click();
    await page.getByRole("menuitem", { name: /Claude 终端$/ }).press("Enter");
    const picker = page.getByRole("combobox", {name:"启动账号"});
    const worktree = page.getByRole("checkbox", {name:"在独立 Git 工作树中启动"});
    if (expectedDefault) {
      const before = await worktree.boundingBox();
      await picker.press("ArrowDown");
      await page.getByRole("option", { selected: true }).and(page.locator(`[data-value="${expectedDefault}"]`)).waitFor();
      assert.deepEqual(await worktree.boundingBox(), before);
      assert.equal(await page.getByRole("option", { name: "自动选择账号" }).getAttribute("aria-disabled"), String(expectedDefault !== "auto"));
      await picker.press("Escape");
      assert.equal(await picker.evaluate(node => node === document.activeElement), true);
      assert.deepEqual(await worktree.boundingBox(), before);
    }
    if (account) await chooseInline(picker, account);
    const checkbox = page.getByRole("checkbox", {name:"额度用尽后自动接续"});
    assert.equal(await checkbox.isChecked(), false);
    if (handoff) {
      await checkbox.check();
      await page.getByText(/目前没有同组备用账号/).waitFor();
    }
    const create = page.getByRole("button", {name:"创建 Claude Code 终端"});
    assert.equal(await worktree.isChecked(), false);
    if (worktreeName !== undefined) {
      await worktree.check();
      const name = page.getByRole("textbox", {name:"工作树名称"});
      await name.fill("../outside");
      assert.ok(await create.isDisabled());
      await name.fill(worktreeName);
    }
    await create.click();
  };
  const back = () => page.getByRole("button", { name: "工作台", exact: true }).click();
  const rename = async (before, label) => {
    const row = profileCard(before);
    await row.getByRole("button", { name: "修改 " + before + " 的备注" }).click();
    await row.getByRole("textbox", { name: "账号备注" }).fill(label);
    await row.getByRole("button", { name: "保存备注" }).click();
  };

  profiles.push({ id: "desktop-only", source: "managed", email: "desktop@example.test",
    label: "Desktop 账号", status: "signed_out", code_unlinked: true, desktop_status: "ready" });
  await openAccounts();
  const allocation = page.getByRole("button", { name: "均衡分配", exact: true });
  assert.ok(await allocation.isDisabled(), "a slow first read exposed placeholder settings for editing");
  initialAccounts.resolve();
  const desktopOnly = profileCard("Desktop 账号");
  await desktopOnly.getByText("Code 待授权", { exact: true }).waitFor();
  assert.ok(await allocation.isEnabled());
  assert.ok(await desktopOnly.getByRole("button", { name: "检查状态" }).isDisabled());
  assert.ok(await desktopOnly.getByRole("button", { name: "授权 Code", exact: true }).isEnabled());
  assert.equal(await desktopOnly.getByText("请用原账号重新登录。").count(), 0);
  await back();
  profiles.pop();

  // Records created by the previous version keep their recovery actions.
  profiles.push({ id: "legacy", label: "草稿", status: "pending", enabled: true });
  await openAccounts();
  const draft = profileCard("草稿");
  await draft.getByRole("button", { name: "撤销添加" }).click();
  const confirmation = page.getByRole("dialog", { name: "撤销添加「草稿」？" });
  await confirmation.getByText(/沿用环境原有的登录/).waitFor();
  await confirmation.getByRole("button", { name: "取消", exact: true }).click();
  assert.equal(profiles.length, 1);
  await draft.getByRole("button", { name: "撤销添加" }).click();
  await confirmation.getByRole("button", { name: "撤销添加", exact: true }).click();
  await page.getByText("尚未添加账号").waitFor();
  await page.getByText(/普通终端尚未登录 Claude 订阅/).waitFor();
  await back();
  await launchClaude(undefined, false, "login");
  await page.getByRole("tab", { name: "终端 1", exact: true }).waitFor();
  assert.deepEqual(starts[0], { workspace: state.settings.workspace, kind: "claude", claude_account_id: "login", auto_handoff: false });

  await openAccounts();
  assert.equal(await page.getByRole("textbox", { name: "账号名称" }).count(), 0);
  await page.getByRole("button", { name: "添加账号", exact: true }).click();
  await page.getByRole("button", {name: "开始授权"}).click();
  await page.getByText("正在等待 Claude 授权…").waitFor();
  assert.equal(await page.getByRole("tab", {name:/新账号登录/}).count(), 0);
  assert.deepEqual(starts[1], { kind: "claude-login", background_login: true, login_proxy_node: "" });
  assert.equal(profiles.length, 0, "opening a login terminal must not create a pool account");
  state.terminals[1].closed = true;
  const email = "example@test.invalid";
  profiles.push({ number: 1, id: "one", status: "ready", label: email, email, plan: "Pro", enabled: false, source: "managed",
    quota: { observed_at: now, five_hour: { used_percentage: 0, observed_at: now - 3600, resets_at: now + 3600 },
      seven_day: { used_percentage: 100, observed_at: now - 7200, resets_at: now - 80 } } });
  lastLoginNotice = "已归档 " + email;
  await openAccounts();
  await page.getByText(lastLoginNotice).waitFor();
  await rename(email, "工作");
  let card = profileCard("工作");
  await card.getByText("0%", { exact: true }).waitFor();
  await card.getByText("历史读数", { exact: true }).waitFor();
  await card.getByText("等待更新", { exact: true }).waitFor();
  assert.equal(await card.getByRole("button", { name: "撤销添加" }).count(), 0);
  await card.getByRole("checkbox", { name: "参与自动分配", checked: false }).waitFor();
  failRefresh = true;
  await card.getByRole("button", { name: "检查状态" }).click();
  await page.getByRole("alert").filter({ hasText: "暂时无法检查登录" }).waitFor();
  await usageStatus(card, "额度查询失败").waitFor();
  await card.getByText("0%", { exact: true }).waitFor();
  assert.equal(await card.getByRole("group", { name: "5h 额度" }).locator("time").getAttribute("datetime"), new Date((now - 3600) * 1000).toISOString());
  assert.equal(await card.getByRole("group", { name: "7d 额度" }).getByText(/^上次 100% ·/).locator("time").getAttribute("datetime"), new Date((now - 7200) * 1000).toISOString());
  failRefresh = false;
  heldRefresh = Promise.withResolvers();
  await card.getByRole("button", { name: "检查状态" }).click();
  await usageStatus(card, "正在查询额度…").waitFor();
  assert.equal(await card.getByRole("button", { name: "检查状态" }).isEnabled(), false);
  assert.deepEqual(usageRequests.filter((r) => r.action === "refresh").at(-1), { action: "refresh", id: "one", visible: false });
  // A partial result with an unknown reset is usable without inventing a countdown.
  Object.assign(profiles[0], { usage_status: "partial", usage_checked_at: now,
    quota: { five_hour: { used_percentage: 23, observed_at: now - 3600, resets_at: 0 },
      seven_day: { used_percentage: 100, observed_at: now - 7200, resets_at: now - 80 }, observed_at: now - 3600 } });
  heldRefresh.resolve();
  await usageStatus(card, "本次只返回了部分额度").waitFor();
  await card.getByText("23%", { exact: true }).waitFor();
  await card.getByText(/^读取于 /).waitFor();
  await card.getByText("重置时间未知", { exact: true }).waitFor();
  const oldWeek = card.getByRole("group", { name: "7d 额度" }).getByText(/^上次 100% ·/);
  assert.equal(await oldWeek.locator("time").getAttribute("datetime"), new Date((now - 7200) * 1000).toISOString());
  const updated = usageStamp(card);
  assert.equal(await updated.count(), 1);
  assert.equal(await updated.getAttribute("datetime"), new Date((now - 3600) * 1000).toISOString(),
    "a newer query must not make retained quota readings appear fresh");
  assert.equal(await card.getByText(/^(上次查询|最近读数) /).count(), 0);
  heldRefresh = null;
  await card.getByRole("checkbox", { name: "参与自动分配" }).click();
  await card.getByRole("checkbox", { name: "参与自动分配", checked: true }).waitFor();
  await back();
  revokeAtAutoLaunch = true;
  await launchClaude(undefined, false, "auto");
  await page.getByText("没有可用 Claude 账号", { exact: true }).waitFor();
  assert.equal(await page.getByRole("tab", { name: /^终端 / }).count(), 1);
  await launchClaude("one", true, "one", "topic-a");
  await page.getByRole("tab", { name: "终端 4 · 工作", exact: true }).waitFor();
  await page.getByText("Claude · 工作 · 工作树 topic-a", { exact: true }).waitFor();
  assert.deepEqual(starts.at(-1), { workspace: state.settings.workspace, kind: "claude", claude_account_id:"one", auto_handoff:true, worktree:"topic-a" });

  const identityA = { identity: "a-in-org", email: "a@example.test", organization: "Org", plan: "Pro" };
  defaultLogin = identityA;
  await openAccounts();
  assert.equal(await card.getByRole("button", { name: "重新授权 Code" }).isEnabled(), false);
  const detectedA = profileCard(identityA.email);
  await detectedA.getByTitle("仅手动选择", { exact: true }).waitFor();
  const clawd = await readFile(new URL("../src/claude-account-crab.svg", import.meta.url), "utf8");
  assert.ok(await detectedA.locator("img").evaluate(async (img, source) => {
    await img.decode();
    const shape = (svg) => {
      const root = new DOMParser().parseFromString(svg, "image/svg+xml").documentElement;
      return [root.getAttribute("viewBox"), root.getAttribute("fill"), ...Array.from(root.querySelectorAll("path"), (p) => p.getAttribute("d"))];
    };
    const data = /^data:image\/svg\+xml(;base64)?,(.*)$/s.exec(img.currentSrc);
    const rendered = data ? data[1] ? atob(data[2]) : decodeURIComponent(data[2]) : await (await fetch(img.currentSrc)).text();
    return img.naturalWidth > 0 && JSON.stringify(shape(rendered)) === JSON.stringify(shape(source));
  }, clawd), "the detected account renders the same Clawd artwork as managed accounts");
  await detectedA.getByRole("checkbox", {checked:false}).waitFor();
  await page.setViewportSize({ width: 375, height: 700 });
  const panelList = page.getByRole("region", { name: "账号列表", exact: true });
  assert.ok(await panelList.evaluate((el) => el.scrollWidth <= el.clientWidth + 1), "detected identities fit on a narrow screen");
  await page.setViewportSize({ width: 1280, height: 850 });
  assert.equal(profiles.length, 2, "the verified identity is archived once");
  await detectedA.getByRole("button", { name: "检查状态" }).click();
  await detectedA.locator("img").hover();
  await usageStatus(detectedA, "本次未返回额度").waitFor();
  assert.equal(await usageStamp(detectedA).getAttribute("datetime"), new Date(now * 1000).toISOString(),
    "accounts without readings fall back to the latest query time");
  assert.equal(await detectedA.getByText("暂无读数", { exact: true }).count(), 2);
  assert.deepEqual(usageRequests.filter((r) => r.action === "refresh").at(-1), { action: "refresh", id: "default-" + identityA.identity, visible: false });
  await detectedA.getByRole("checkbox", {name:"参与自动分配"}).click();
  await detectedA.getByRole("checkbox", {checked:true}).waitFor();
  assert.equal(scheduleUpdates().at(-1).id, "default-" + identityA.identity);
  await card.getByRole("checkbox", {name:"参与自动分配"}).click();
  await card.getByRole("checkbox", {checked:true}).waitFor();
  assert.equal(await detectedA.getByRole("button", { name: /授权 Code/ }).count(), 0);
  await rename(identityA.email, "个人");
  await profileCard("个人").waitFor();
  await rename("个人", "");
  await profileCard(identityA.email).waitFor();
  await rename(identityA.email, "个人");
  await back();
  assignedProfile = 1;
  await launchClaude(undefined, false, "auto");
  assert.equal(starts.at(-1).claude_account_id, "auto");
  await page.getByRole("tab", { name: "终端 5 · 个人", exact: true }).waitFor();
  defaultLogin = { identity: "b-in-org", email: "b@example.test", plan: "Pro" };
  profiles[1].status = "changed";
  profiles[1].quota = null;
  await openAccounts();
  const nextIdentity = profileCard(defaultLogin.email);
  await nextIdentity.getByTitle("仅手动选择", { exact: true }).waitFor();
  await profileCard("个人").getByText(/请重新打开工作会话确认身份/).waitFor();
  await nextIdentity.getByRole("checkbox", {checked:false}).waitFor();
  assert.equal(profiles[1].email, identityA.email);
  // Identity changes again while this stale B card remains visible.
  defaultLogin = { identity: "c-in-org", email: "c@example.test", plan: "Pro" };
  await nextIdentity.getByRole("checkbox", {name:"参与自动分配"}).click();
  await page.getByRole("article").filter({hasText:defaultLogin.email}).getByRole("checkbox", {checked:false}).waitFor();
  assert.equal(scheduleUpdates().at(-1).id, "default-b-in-org");
  assert.equal(profiles.length, 4);
  await back();
  // Re-authenticating A independently updates its registry entry, not the source of an existing terminal.
  Object.assign(profiles[1], { source: "managed", status: "ready" });
  await openAccounts();
  await profileCard("个人").getByText(/仍使用普通终端的登录/).waitFor();
  await back();
  await page.getByRole("tab", { name: "终端 5 · 个人", exact: true }).click();
  await page.getByText("Claude · 个人（启动时账号）", { exact: true }).waitFor();
  await page.getByRole("tab", { name: "终端 4 · 工作", exact: true }).click();
  await page.getByText("Claude · 工作 · 工作树 topic-a", { exact: true }).waitFor();
  assert.equal(starts.length, 5, "changing the environment identity must never replay a session");
  detectionError = "无法读取普通终端状态";
  await openAccounts();
  await page.getByRole("alert").filter({ hasText: detectionError }).waitFor();
  assert.equal(await page.getByText(/普通终端尚未登录 Claude 订阅/).count(), 0);
  await back();
  detectionError = "";
  defaultLogin = null;
  await page.reload();
  await page.getByRole("tab", { name: "终端 4 · 工作", exact: true }).waitFor();
  await page.getByRole("tab", { name: "终端 5 · 个人", exact: true }).waitFor();
  state.terminals.find((t) => t.id === "4").closed = true;
  await openAccounts();
  await card.getByRole("checkbox", { name: "参与自动分配" }).click();
  await card.getByRole("checkbox", { checked: false }).waitFor();
  const input = Promise.withResolvers();
  let received = "";
  await page.routeWebSocket("**/api/terminals/6/stream?**", socket => {
    socket.onMessage(raw => {
      const message = JSON.parse(String(raw));
      if (message.type === "input") {
        received += message.data;
        if (received.endsWith("\r")) input.resolve(received);
      }
    });
    socket.send(Buffer.from("Paste code here if prompted > "));
  });
  await card.getByRole("button", { name: "重新授权 Code" }).click();
  await page.getByText("正在等待 Claude 授权…").waitFor();
  assert.equal(await page.getByRole("tab", { name: /终端 6/ }).count(), 0);
  assert.deepEqual(starts.at(-1), { kind: "claude-login", claude_account_id: "one", background_login:true });
  assert.equal(await page.getByText(lastLoginNotice, {exact:true}).count(), 0);
  // Another window already has a login for a different account. The next
  // catalog poll must leave this window attached to its own terminal.
  state.terminals.unshift({ id: "other-login", kind: "claude-login", background_login: true, claude_account_id: "two" });
  await page.waitForResponse(response => response.url().endsWith("/api/terminals") && response.request().method() === "GET");
  await page.getByRole("button", {name:"打开授权终端"}).click();
  const loginTerminal = page.getByRole("dialog", {name:"Claude 账号登录"});
  await loginTerminal.getByText("Paste code here if prompted >", {exact: true}).waitFor();
  await loginTerminal.locator(".xterm-helper-textarea").pressSequentially("fixture-code");
  await loginTerminal.locator(".xterm-helper-textarea").press("Enter");
  assert.equal(await Promise.race([input.promise, page.waitForTimeout(3000)]), "fixture-code\r");
  state.terminals.shift();
  lastLoginNotice = "本次登录未完成。";
  state.terminals.at(-1).closed = true;
  await loginTerminal.waitFor({state:"hidden"});
  await page.getByText(lastLoginNotice, {exact:true}).waitFor();
  await page.getByText("正在等待 Claude 授权…").waitFor({state:"hidden"});
  await back();
  assert.ok(!state.requests.some((r) => r.path.startsWith("/claude-desktop") && r.method === "POST"));
  await checkUsagePanel();
  await checkLongAccountList();
  await checkLocalCountdown();
  await checkManualUsage();
  assert.deepEqual(errors, []);
  console.log("Claude account UI: background authorization, automatic account recognition, manual selection and quota handoff, identity change, quota, terminal affinity, accessible scrolling and countdown passed.");
} finally {
  await browser.close();
}
