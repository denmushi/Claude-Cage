import assert from "node:assert/strict";
import test from "node:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { AccountLoginCookies } from "./browser-cookies.mjs";
import { magicLinkPage, verificationStatus, LoginBrowser, formatCDPDiagnostic, isClaudeSignIn } from "./browser-login.mjs";

test("email verification exposes only the last same-origin HTTP failure", async () => {
  const url = "https://claude.ai/magic-link?token=private#private";
  assert.equal(magicLinkPage(url), "https://claude.ai/magic-link");
  assert.equal(magicLinkPage("https://claude.ai.example.test/magic-link"), "");
  assert.equal(magicLinkPage("http://claude.ai/magic-link"), "");
  const entries = [
    { name: "https://claude.ai/api/auth/verify_magic_link?token=private", responseStatus: 400 },
    { name: "https://other.test/api/auth/verify_magic_link", responseStatus: 403 },
    { name: "https://claude.ai/api/auth/other", responseStatus: 500 },
  ];
  const evaluate = async (_, { expression }) => ({ result: {
    value: Function("location", "performance", "return " + expression)(new URL(url), { getEntriesByType: () => [...entries] }),
  } });
  assert.deepEqual(await verificationStatus(evaluate, "tab"), { status: 400 });
  entries.push({ ...entries[0], responseStatus: 200 });
  assert.deepEqual(await verificationStatus(evaluate, "tab"), {});
  assert.deepEqual(await verificationStatus(async () => ({ result: { value: "private" } }), "tab"), {});
});

test("login redirects and popups stay private, closing one login leaves the other open", async () => {
  const closed = [];
  let contexts = 0;
  const browser = new LoginBrowser(async (method, params, sessionId) => {
    if (method === "Target.createBrowserContext") return { browserContextId: String(++contexts) };
    if (method === "Target.createTarget") {
      assert.equal(params.url, "about:blank", "login must be prepared before navigation");
      return { targetId: "tab-" + params.browserContextId };
    }
    if (method === "Page.navigate") assert.equal(sessionId, "prepared-page");
    if (method === "Target.disposeBrowserContext") closed.push(params.browserContextId);
  });
  const page = { url: "https://claude.ai/oauth/authorize?state=secret", title: "secret" };
  assert.equal(browser.tab(page), page);
  for (const id of ["a", "b"]) {
    await browser.open(id.repeat(24), page.url, async tab => {
      assert.equal(browser.tab(tab).url, "https://claude.ai");
      return "prepared-page";
    }, { private: true });
  }
  const popup = { ...page, targetId: "popup", browserContextId: "1", url: "http://localhost:9123/callback?code=secret" };
  const privateTab = browser.tab(popup);
  assert.equal(privateTab.title, "账号授权");
  assert.equal(privateTab.url, "http://localhost:9123");
  await browser.finish("a".repeat(24));
  assert.deepEqual(closed, ["1"]);
  assert.equal(browser.tab(popup, privateTab).url, privateTab.url);
  await browser.finish("b".repeat(24));
  assert.deepEqual(closed, ["1", "2"]);
});

test("regular account cookies survive a browser restart without entering other logins", async t => {
  const root = await mkdtemp(join(tmpdir(), "login-cookies-"));
  t.after(() => rm(root,{recursive:true, force:true}));
  const authorization = "https://claude.ai/oauth/authorize?state=synthetic";
  const a = "a".repeat(24), b = "b".repeat(24);
  const cookie = {name:"test", value:"account-a-only", domain:"claude.ai",path:"/",secure:true,httpOnly:true,session:true};
  function launch() {
    const contexts=new Map();
    let sequence=0;
    const cdp=async (action,params) => {
      if (action==="Target.createBrowserContext") {
        const id=String(++sequence); contexts.set(id,[]); return {browserContextId:id};
      }
      if (action==="Target.createTarget") return {targetId:"tab-"+sequence};
      if (action==="Storage.getCookies") return {cookies:contexts.get(params.browserContextId)};
      if (action==="Storage.setCookies") contexts.set(params.browserContextId,params.cookies.map(c => ({...c, domain:c.domain || new URL(c.url).hostname})));
      if (action==="Target.disposeBrowserContext") contexts.delete(params.browserContextId);
    };
    return {browser:new LoginBrowser(cdp,new AccountLoginCookies(root)),contexts};
  }
  const first=launch();
  await first.browser.open(a,authorization,async ({browserContextId})=>{
    first.contexts.set(browserContextId,[cookie]); return "session";
  },{private:false,account:a});
  await first.browser.finish(a);
  assert.equal(first.contexts.size,0);
  assert.ok(!(await readFile(join(root,a))).includes(Buffer.from(cookie.value)));
  const second=launch();
  for(const [account,privateMode,want] of [[b,false,[]],[a,true,[]],[a,false,[cookie.value]]]){
    await second.browser.open(account,authorization,async ({browserContextId})=>{
      assert.deepEqual(second.contexts.get(browserContextId).map(c=>c.value),want);
      return "session";
    },{private:privateMode,account});
    await second.browser.finish(account);
  }
});

test("only official sign-in paths opt external links into login handling", () => {
  for (const address of ["https://claude.ai/login/app-google-auth","https://claude.com/cai/login/app-google-auth","https://claude.ai/magic-link","https://claude.ai/sso-callback","https://claude.ai/login/sso-providers","https://claude.com/cai/oauth/authorize?state=one","https://api.workos.com/sso/authorize?redirect_uri=https://claude.ai/sso-callback","https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=https://claude.com/auth"])
    assert.equal(isClaudeSignIn(address), true, address);
  for (const address of ["https://claude.ai/chat/123","https://claude.ai.example.org/login","https://docs.example.org/login","https://claude.ai:445/login","https://api.workos.com/sso/authorize","https://api.workos.com/sso/authorize?redirect_uri=https://example.org/auth","https://accounts.google.com/o/oauth2/v2/auth?redirect_uri=https://claude.ai.example.org/auth"])
    assert.equal(isClaudeSignIn(address), false, address);
  assert.equal(isClaudeSignIn("https://api.workos.com/sso/authorize", true), true);
});

test("slow Page.navigate hands off the live login tab instead of disposing it (#791)", async () => {
  const timeouts = new Map();
  const disposed = [];
  let finishNavigate;
  const navigatePending = new Promise((resolve, reject) => {
    finishNavigate = { resolve, reject };
  });
  const browser = new LoginBrowser(
    (method, params, sessionId, timeout) => {
      timeouts.set(method, timeout);
      if (method === "Target.createBrowserContext") return Promise.resolve({ browserContextId: "ctx-1" });
      if (method === "Target.createTarget") return Promise.resolve({ targetId: "tab-1" });
      if (method === "Page.navigate") {
        assert.equal(sessionId, "session-1");
        return navigatePending;
      }
      if (method === "Target.disposeBrowserContext") {
        disposed.push(params.browserContextId);
        return Promise.resolve({});
      }
      return Promise.resolve({});
    },
    undefined,
    { commandTimeout: 12000, navigateTimeout: 30000, navigateWait: 25 },
  );

  const opened = await browser.open(
    "c".repeat(24),
    "https://claude.ai/oauth/authorize?state=slow-proxy",
    async () => "session-1",
    { private: true },
  );
  assert.deepEqual(opened, { id: "tab-1", incognito: true });
  assert.deepEqual(disposed, [], "slow navigation must not dispose the login browser context");
  assert.equal(timeouts.get("Target.createBrowserContext"), 12000);
  assert.equal(timeouts.get("Target.createTarget"), 12000);
  assert.equal(timeouts.get("Page.navigate"), 30000);

  // Late failure after handoff is logged cleanly without an unhandled rejection.
  const errors = [];
  const origError = console.error;
  console.error = (...args) => errors.push(args.join(" "));
  try {
    finishNavigate.reject(new Error("Browser command timed out: Page.navigate"));
    await new Promise(resolve => setTimeout(resolve, 10));
  } finally {
    console.error = origError;
  }
  assert.ok(errors.some(line => line.includes("stage=navigate") && line.includes("Page/navigate")), errors.join("\n"));

  await browser.finish("c".repeat(24));
  assert.deepEqual(disposed, ["ctx-1"]);
});

test("login open failures log stage and redaction-safe CDP method and still clean up (#791)", async () => {
  const cases = [
    {
      name: "create-context",
      failAt: "Target.createBrowserContext",
      wantStage: "stage=create-context",
      wantMethod: "Target/createBrowserContext",
    },
    {
      name: "create-target",
      failAt: "Target.createTarget",
      wantStage: "stage=create-target",
      wantMethod: "Target/createTarget",
    },
    {
      name: "navigate",
      failAt: "Page.navigate",
      wantStage: "stage=navigate",
      wantMethod: "Page/navigate",
    },
  ];
  for (const tc of cases) {
    const disposed = [];
    const errors = [];
    const origError = console.error;
    console.error = (...args) => errors.push(args.join(" "));
    try {
      const browser = new LoginBrowser(async (method, params) => {
        if (method === tc.failAt) throw new Error(`Browser command timed out: ${method}`);
        if (method === "Target.createBrowserContext") return { browserContextId: "ctx-" + tc.name };
        if (method === "Target.createTarget") return { targetId: "tab-" + tc.name };
        if (method === "Target.disposeBrowserContext") {
          disposed.push(params.browserContextId);
          throw new Error("dispose failed");
        }
      });
      await assert.rejects(
        browser.open("d".repeat(24), "https://claude.ai/oauth/authorize?state=fail", async () => "session", { private: true }),
        /授权页面未能打开/,
      );
    } finally {
      console.error = origError;
    }
    assert.ok(
      errors.some(line => line.includes(tc.wantStage) && line.includes(tc.wantMethod)),
      `${tc.name}: unexpected error logs: ${errors.join(" | ")}`,
    );
    if (tc.failAt !== "Target.createBrowserContext") {
      assert.deepEqual(disposed, ["ctx-" + tc.name], `${tc.name}: context should be disposed`);
    }
  }
});

test("formatCDPDiagnostic rewrites only fixed CDP methods and leaves hostnames untouched", () => {
  assert.equal(
    formatCDPDiagnostic(new Error("Browser command timed out: Target.createTarget")),
    "Browser command timed out: Target/createTarget",
  );
  assert.equal(
    formatCDPDiagnostic(new Error("Browser command timed out: Page.navigate at example.com")),
    "Browser command timed out: Page/navigate at example.com",
  );
});

test("a signed-in Claude homepage can resume its own Code authorization in the same tab", async () => {
  const navigations = [];
  let targets = 0;
  const browser = new LoginBrowser(async (method, params, session) => {
    if (method === "Target.createBrowserContext") return { browserContextId: "context-" + targets };
    if (method === "Target.createTarget") return { targetId: "tab-" + ++targets };
    if (method === "Page.navigate") navigations.push([session, params.url]);
    return {};
  });
  const id = "a".repeat(24);
  const url = "https://claude.com/cai/oauth/authorize?state=fixture";
  await browser.open(id, url, async () => "original");
  const tab = browser.tab({ targetId: "tab-1", url: "https://claude.ai/new", title: "private" });
  const popup = browser.tab({ targetId: "popup", openerId: "tab-1", url: "https://claude.ai/new" });
  assert.equal(popup.resumeAuthorization, false);
  await assert.rejects(browser.resumeAuthorization("popup", async () => "popup-session"));
  assert.equal(tab.resumeAuthorization, true);
  assert.equal(JSON.stringify(tab).includes("fixture"), false);
  await browser.resumeAuthorization("tab-1", async () => "original");
  assert.deepEqual(navigations, [["original", url], ["original", url]]);
  assert.equal(targets, 1);
  await browser.finish(id);
  await assert.rejects(browser.resumeAuthorization("tab-1", async () => "original"));
});

test("reopening the same Code authorization link preserves only that login's private session (#1693)", async () => {
  let sequence = 0;
  const sessions = new Map(), visits = [];
  const browser = new LoginBrowser(async (method, params, session) => {
    if (method === "Target.createBrowserContext") {
      const browserContextId = "profile-" + ++sequence;
      sessions.set(browserContextId, {});
      return { browserContextId };
    }
    if (method === "Target.disposeBrowserContext") sessions.delete(params.browserContextId);
    if (method === "Target.createTarget") return { targetId: "tab-" + sequence };
    if (method === "Page.navigate") visits.push([params.url, sessions.get(session).signedIn]);
    return {};
  });
  let active;
  const activate = async tab => {
    active = sessions.get(tab.browserContextId);
    return tab.browserContextId;
  };
  const id = "a".repeat(24), account = "b".repeat(24);
  const url = "https://claude.ai/oauth/authorize?state=one";
  const first = await browser.open(id, url, activate, { account, private: true });
  active.signedIn = true;
  const reopened = await browser.open(id, url, activate, { account, private: true });
  assert.equal(reopened.id, first.id);
  assert.deepEqual(visits, [[url, undefined], [url, true]]);

  await browser.open(id, url, activate, { account: "c".repeat(24), private: true });
  assert.equal(visits.at(-1)[1], undefined);
  active.signedIn = true;
  await browser.open(id, url + "-other", activate, { account: "c".repeat(24), private: true });
  assert.equal(visits.at(-1)[1], undefined);
  await browser.finish(id);
  assert.equal(sessions.size, 0);
});

test("reopening a regular login keeps the callback in the same tab without a private context", async () => {
  const visits = [];
  const browser = new LoginBrowser(async (method, params) => {
    if (method === "Target.createTarget") {
      assert.equal(params.browserContextId, undefined);
      return { targetId: "regular" };
    }
    if (method === "Page.navigate") visits.push(params.url);
    else assert.equal(method, "Target.closeTarget");
  });
  const url = "https://claude.com/cai/oauth/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A1234%2Fcallback&state=test";
  const login = "b".repeat(24);
  for (let i = 0; i < 2; i++) {
    const result = await browser.open(login, url, async tab => {
      assert.equal(browser.tab(tab).url, "https://claude.com");
      return "session";
    });
    assert.deepEqual(result, { id: "regular", incognito: false });
  }
  assert.deepEqual(visits, [url, url]);
  await browser.finish(login);
});
