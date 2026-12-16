import assert from "node:assert/strict";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const { CAGE_BROWSER_TEST_PLAYWRIGHT, CAGE_BROWSER_TEST_CHROMIUM } = process.env;
test("running plugin display fills the pane after a resize (#1484)", {
  skip: !CAGE_BROWSER_TEST_PLAYWRIGHT || !CAGE_BROWSER_TEST_CHROMIUM,
}, async (t) => {
  const { chromium } = await import(pathToFileURL(CAGE_BROWSER_TEST_PLAYWRIGHT));
  const browser = await chromium.launch({ executablePath: CAGE_BROWSER_TEST_CHROMIUM });
  t.after(() => browser.close());
  const page = await browser.newPage();
  await page.setContent(`
    <style>body { margin: 0; height: 100vh; }</style>
    <section class="claude-desktop-view plugin-desktop-app">
      <div class="desktop-screen">
        <div class="account-desktop-panes">
          <section class="account-desktop-pane"><div class="account-desktop-screen"></div></section>
        </div>
      </div>
    </section>
  `);
  await page.addStyleTag({ path: fileURLToPath(new URL("../src/claude-desktop.css", import.meta.url)) });
  for (const [width, height] of [[960, 640], [480, 350], [1200, 720]]) {
    await page.setViewportSize({ width, height });
    const screen = await page.locator(".account-desktop-screen").boundingBox();
    assert.deepEqual(screen, { x: 0, y: 0, width, height });
  }
});
