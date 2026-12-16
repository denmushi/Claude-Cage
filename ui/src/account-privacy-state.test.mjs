import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { addDesktopBeside, desktopTitle, reconcileAccountDesktopPanes } from "./account-desktop-state.mjs";
import {
  accountCaption,
  accountRedactor,
  anonymousDesktop,
  desktopRowLabel,
  dialogTitle,
  originalDesktop,
  renameAfterPrivacyChange,
  showText,
} from "./account-privacy-state.mjs";

const tr = (text) => `[${text}]`;
const read = (name) => readFileSync(new URL(name, import.meta.url), "utf8");
const privateValues = ["Personal alias", "private@example.invalid"];
const exposes = (text) => privateValues.some((value) => String(text).includes(value));

test("hidden account captions keep only the Cage number", () => {
  const profile = { number: 12, label: "Personal alias", email: "private@example.invalid" };
  assert.equal(accountCaption(profile, false, tr), "#12 Personal alias");
  assert.equal(accountCaption({ ...profile, label: "" }, false, tr), "#12 private@example.invalid");
  assert.equal(accountCaption(profile, true, tr), "#12");
  assert.equal(accountCaption({ ...profile, number: 0 }, true, tr), "[Claude 账号]");
});

test("masked Desktop rows keep their number in the text", () => {
  const first = { id: "a1", number: 1, label: "Personal alias" };
  const second = { id: "a2", number: 2, label: "private@example.invalid" };
  const rows = [first, second].map((item) => desktopRowLabel(anonymousDesktop(item, tr)));
  assert.deepEqual(rows, ["#01 [Claude 账号]", "#02 [Claude 账号]"]);
  assert.ok(!rows.some(exposes));
  // The tooltip and the row now read the same.
  assert.equal(rows[0], desktopTitle(anonymousDesktop(first, tr)));
  assert.equal(desktopRowLabel(anonymousDesktop({ id: "default", label: "Personal alias" }, tr)), "[默认 Desktop]");
  assert.equal(desktopRowLabel(anonymousDesktop({ id: "x", number: 0, label: "Personal alias" }, tr)), "[Claude 账号]");
  // Shown names are unchanged: the number stays in the icon only.
  assert.equal(desktopRowLabel(first), "Personal alias");
});

test("actions started from a masked Desktop keep the stored name", () => {
  const stored = { id: "a1", number: 1, label: "Personal alias", running: true };
  const masked = anonymousDesktop(anonymousDesktop(stored, tr), tr);
  assert.equal(masked.label, "[Claude 账号]");
  assert.equal(originalDesktop(masked), stored);
  assert.equal(originalDesktop(stored), stored);
  // act() places the account in pane state; with the original it is restored
  // as soon as names are shown, without waiting for a catalog refresh.
  const panes = addDesktopBeside([], originalDesktop(masked), { id: "default", label: "默认 Desktop" });
  assert.ok(panes.some((pane) => pane.label === "Personal alias"));
  assert.ok(!panes.some((pane) => pane.masked));
  const catalog = { instances: [stored] };
  assert.deepEqual(reconcileAccountDesktopPanes([originalDesktop(masked)], catalog), [stored]);
});

test("hiding names closes only the Desktop rename dialog", () => {
  const desktop = { id: "a1", title: "Personal alias", desktop: true };
  assert.equal(renameAfterPrivacyChange(desktop, true), null);
  assert.equal(renameAfterPrivacyChange({ ...desktop, saving: true }, true), null);
  assert.equal(renameAfterPrivacyChange(desktop, false), desktop);
  for (const other of [{ id: "t", title: "tab" }, { id: "s", title: "s", session: true }, { id: "/p", title: "p", project: true }]) {
    assert.equal(renameAfterPrivacyChange(other, true), other);
  }
  assert.equal(renameAfterPrivacyChange(null, true), null);
});

test("an open confirmation switches to its masked title", () => {
  const dialog = { title: "删除账号「Personal alias」？", privateTitle: "删除账号「#12」？" };
  assert.equal(dialogTitle(dialog, true), "删除账号「#12」？");
  assert.equal(dialogTitle(dialog, false), "删除账号「Personal alias」？");
  // Dialogs that name no account are unchanged.
  assert.equal(dialogTitle({ title: "停止当前环境？" }, true), "停止当前环境？");
  assert.equal(dialogTitle(null, true), undefined);
});

const fixture = {
  accounts: [
    { number: 12, id: "0123456789abcdef01234567", label: "Personal alias", email: "private@example.invalid", name: "private-command", organization: "Example Office" },
    { number: 3, id: "fedcba9876543210fedcba98", label: "Personal", email: "" },
    { number: 4, id: "default", label: "Team (a+b)", email: "team@example.invalid" },
  ],
  detected: { email: "detected@example.invalid", organization: "Private Org" },
  desktops: [anonymousDesktop({ id: "d1", number: 1, label: "Private desk one" }, tr), { id: "default", label: "默认 Desktop" }],
};
const secrets = ["Personal alias", "private@example.invalid", "private-command", "Example Office", "0123456789abcdef01234567",
  "Team (a+b)", "team@example.invalid", "detected@example.invalid", "Private Org", "Private desk one", "someone-else@corp.example"];

test("hidden messages mask account names but keep what happened", () => {
  const redact = accountRedactor(fixture, tr);
  // Guest notice paths, an unrecognized notice message, a switch error and a
  // network error, each as the controller could send them.
  const cases = [
    ["~/.local/share/workbench/claude-accounts/0123456789abcdef01234567/config/CLAUDE.md", "~/.local/share/workbench/claude-accounts/#12/config/CLAUDE.md"],
    ["共用资料冲突：private-command 的 CLAUDE.md 与 Example Office 共享内容不同", "共用资料冲突：#12 的 CLAUDE.md 与 #12 共享内容不同"],
    ["目标账号 Personal alias 登录已变化，请取消交接后检查账号", "目标账号 #12 登录已变化，请取消交接后检查账号"],
    ["guest: login failed for private@example.invalid (exit 1)", "guest: login failed for #12 (exit 1)"],
    ["Personal 与 Team (a+b) 不在同一分组", "#03 与 #04 不在同一分组"],
    ["普通终端 detected@example.invalid · Private Org", "普通终端 [普通终端账号] · [普通终端账号]"],
    ["Private desk one 无法打开", "[Claude 账号] 无法打开"],
    ["unknown someone-else@corp.example rejected", "unknown [Claude 账号] rejected"],
  ];
  for (const [raw, shown] of cases) {
    const result = redact(raw);
    assert.equal(result, shown);
    for (const value of secrets) assert.ok(!result.includes(value), `${value} exposed in ${result}`);
  }
  // The short ID "default" is a word, not an account identifier.
  assert.equal(redact("默认 Desktop 使用 default 配置"), "默认 Desktop 使用 default 配置");
  // Fixed messages, failures included, are shown unchanged.
  assert.equal(redact("请求超时，交接未完成"), "请求超时，交接未完成");
  for (const empty of ["", undefined, null]) assert.equal(redact(empty), empty);
  assert.equal(showText("private@example.invalid"), "private@example.invalid");
  // Without a registry (the phone page) emails are still masked.
  assert.equal(accountRedactor({}, tr)("failed for private@example.invalid"), "failed for [Claude 账号]");
});

test("a name inside an email cannot expose part of the address or corrupt failure text", () => {
  const redact = accountRedactor({ accounts: [
    { number: 5, label: "example", email: "known@example.com" },
    { number: 6, label: "a" },
    { number: 7, name: "user" },
  ] }, tr);
  assert.equal(redact("failed: user@example.com, other@example.com"), "failed: [Claude 账号], [Claude 账号]");
  assert.equal(redact("a failed for known@example.com"), "#06 failed for #05");
  assert.equal(redact("example: user (other+a@else.invalid)"), "#05: #07 ([Claude 账号])");
  assert.equal(redact("失败：user@example.com，未登录"), "失败：[Claude 账号]，未登录");
});

test("account views reset editors and use the masked labels", () => {
  const cards = read("./claude-accounts.jsx");
  assert.match(cards, /useEffect\(\(\) => \{ if \(hideNames\) \{ setRenaming\(false\); setLabel\(""\); \} \}, \[hideNames\]\);/);
  assert.match(cards, /renaming && !hideNames \?/);
  const main = read("./main.jsx");
  assert.match(main, /setRename\(\(current\) => renameAfterPrivacyChange\(current, claudeProfiles\.hideNames\)\);\s*\}, \[claudeProfiles\.hideNames\]\);/);
  assert.match(main, /onDesktopRename=\{claudeProfiles\.hideNames \? undefined :/);
  const desktops = read("./account-desktops.jsx");
  assert.match(desktops, /<span className="account-desktop-label">\{desktopRowLabel\(account\)\}<\/span>/);
  assert.match(desktops, /lock\.current = true;\s*account = originalDesktop\(account\);/);
});

test("open dialogs and dynamic messages follow the switch in the same render", () => {
  const main = read("./main.jsx");
  // Decided while rendering, not in an effect after the hiding commit.
  assert.match(main, /\{renameAfterPrivacyChange\(rename, claudeProfiles\.hideNames\) && \(\s*<Modal/);
  assert.match(main, /title=\{dialogTitle\(dialog, claudeProfiles\.hideNames\)\}/);
  assert.match(main, /claudeProfiles\.hideNames && dialog\.privateTitle\s*\? accountRedactor\(/);
  assert.equal((main.match(/accounts=\{claudeProfiles\.accounts\}/g) || []).length, 2);
  // Every confirmation that names an account or Desktop carries a masked title.
  const titled = (source) => (source.match(/privateTitle[,:]/g) || []).length;
  assert.equal(titled(read("./account-desktops.jsx")), 2);
  assert.equal(titled(read("./claude-accounts.jsx")), 2);
  assert.equal(titled(main), 1);
  const cards = read("./claude-accounts.jsx");
  for (const field of ["notice.item", "notice.local", "notice.shared", "notice.message"]) {
    assert.match(cards, new RegExp(`redact\\(${field.replace(".", "\\.")}\\)`));
  }
  assert.doesNotMatch(cards, /<code>\{notice\.(item|local|shared)\}<\/code>/);
  assert.match(cards, /\{redact\(actionError \|\| error\)\}/);
  assert.match(cards, /\{redact\(localizeBackendMessage\(detectionError, tr\)\)\}/);
  const session = read("./session-account.jsx");
  assert.match(session, /\$\{redact\(sw\.error\)\}/);
  assert.equal((session.match(/\{redact\(tr\(error\)\)\}/g) || []).length, 2);
  assert.doesNotMatch(session, /\{tr\(error\)\}|\$\{sw\.error\}/);
});
