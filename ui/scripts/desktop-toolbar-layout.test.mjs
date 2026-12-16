import assert from "node:assert/strict";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const { CAGE_BROWSER_TEST_PLAYWRIGHT, CAGE_BROWSER_TEST_CHROMIUM } = process.env;
const css = (name) => fileURLToPath(new URL(`../src/${name}`, import.meta.url));

// Mirrors the markup DesktopPane renders for a numbered account Desktop.
const pane = (collapsed, rtl = false) => `
  <style>body { margin: 0; height: 100vh; } .account-desktop-shell { height: 100vh; }</style>
  <div dir="${rtl ? "rtl" : "ltr"}" class="account-desktop-shell">
    <div class="account-desktop-panes">
      <section class="account-desktop-pane ${collapsed ? "desktop-toolbar-collapsed" : ""}">
        ${collapsed ? "" : `<header class="account-browser-header desktop-toolbar-collapsible">
          <strong class="account-desktop-title">#01 Work</strong>
          <span class="account-browser-actions"><button>Browser</button></span>
          <button>Close</button>
          <button class="icon-button desktop-toolbar-toggle" aria-label="Collapse">^</button>
        </header>`}
        <div class="account-desktop-screen"></div>
        ${collapsed ? `<div class="desktop-toolbar-rail">
          <button class="icon-button desktop-toolbar-toggle" aria-label="Expand">v</button>
        </div>` : ""}
      </section>
    </div>
  </div>`;

test("a collapsed numbered Desktop toolbar gives the display the full height beside a rail (#1529)", {
  skip: !CAGE_BROWSER_TEST_PLAYWRIGHT || !CAGE_BROWSER_TEST_CHROMIUM,
}, async (t) => {
  const { chromium } = await import(pathToFileURL(CAGE_BROWSER_TEST_PLAYWRIGHT));
  const browser = await chromium.launch({ executablePath: CAGE_BROWSER_TEST_CHROMIUM });
  t.after(() => browser.close());
  const page = await browser.newPage({ viewport: { width: 960, height: 640 } });
  const load = async (html) => {
    await page.setContent(html);
    await page.addStyleTag({ path: css("style.css") });
    await page.addStyleTag({ path: css("claude-desktop.css") });
  };

  await load(pane(false));
  const expanded = await page.locator(".account-desktop-screen").boundingBox();
  const header = await page.locator("header").boundingBox();
  assert.ok(header.height > 0 && expanded.y >= header.height, "the expanded toolbar sits above the display");
  const toggle = await page.getByRole("button", { name: "Collapse" }).boundingBox();
  assert.ok(toggle.x + toggle.width <= 960, "the collapse toggle stays inside the header");

  for (const rtl of [false, true]) {
    await load(pane(true, rtl));
    const screen = await page.locator(".account-desktop-screen").boundingBox();
    const rail = await page.locator(".desktop-toolbar-rail").boundingBox();
    const restore = await page.getByRole("button", { name: "Expand" }).boundingBox();
    assert.equal(screen.y, 0);
    assert.equal(screen.height, 640, "the display reclaims the toolbar height");
    assert.ok(screen.height > expanded.height);
    assert.ok(rail.width > 0 && rail.width <= 32, `rail is narrow, got ${rail.width}`);
    // The restore button is outside the remote display, so it never covers
    // the remote app's menus.
    const overlaps = restore.x < screen.x + screen.width && screen.x < restore.x + restore.width;
    assert.equal(overlaps, false, `restore button overlaps the display (rtl=${rtl})`);
    if (rtl) assert.ok(rail.x < screen.x, "the rail follows the inline end in RTL");
    else assert.ok(rail.x >= screen.x + screen.width, "the rail sits at the inline end");
    await page.getByRole("button", { name: "Expand" }).focus();
    assert.equal(await page.evaluate(() => document.activeElement?.getAttribute("aria-label")), "Expand");
  }

  // Mixed split: when both left default pane and right numbered pane collapse,
  // both displays reclaim the full viewport height and stay vertically aligned.
  await load(`
    <style>body { margin: 0; height: 100vh; } .account-desktop-shell { height: 100vh; }</style>
    <div class="account-desktop-shell">
      <div class="account-desktop-panes">
        <section class="account-desktop-pane split-default-pane desktop-toolbar-collapsed">
          <section class="claude-desktop-view"><div class="desktop-screen"></div></section>
          <div class="desktop-toolbar-rail">
            <button class="icon-button desktop-toolbar-toggle" aria-label="Expand default">v</button>
          </div>
        </section>
        <section class="account-desktop-pane desktop-toolbar-collapsed">
          <div class="account-desktop-screen"></div>
          <div class="desktop-toolbar-rail">
            <button class="icon-button desktop-toolbar-toggle" aria-label="Expand account">v</button>
          </div>
        </section>
      </div>
    </div>
  `);
  const leftScreen = await page.locator(".split-default-pane .desktop-screen").boundingBox();
  const rightScreen = await page.locator(".account-desktop-screen").boundingBox();
  assert.equal(leftScreen.y, 0);
  assert.equal(rightScreen.y, 0);
  assert.equal(leftScreen.height, 640);
  assert.equal(rightScreen.height, 640);
});
