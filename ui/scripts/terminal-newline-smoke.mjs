// Exercises the production xterm handler and final WebSocket input messages.
import assert from "node:assert/strict";
import { createWorkbench } from "./workbench-fixture.mjs";

for (const platform of ["MacIntel", "Win32", "Linux x86_64"]) {
  const inputs = [];
  let releaseClipboard;
  const { browser, page, errors } = await createWorkbench({
    mockWebSockets: false,
    nativeRequest: request => request.action === "clipboardReadContent"
      ? new Promise(resolve => { releaseClipboard = resolve; }) : null,
    beforeNavigate: page => page.addInitScript(platform => {
      Object.defineProperty(navigator, "platform", { value: platform });
    }, platform),
  });
  let socket;
  try {
    await page.routeWebSocket("**/api/**", remote => {
      if (!remote.url().includes("/terminals/")) return remote.close();
      socket = remote;
      remote.onMessage(message => {
        const { type, data } = JSON.parse(message);
        if (type === "input") inputs.push(data);
      });
      remote.send(Buffer.from("$ "));
    });
    await page.reload();
    await page.getByRole("button", { name: "启动 Cage 环境", exact: true }).click();
    await page.getByRole("button", { name: "新建终端", exact: true }).first().click();
    await page.getByRole("menuitem", { name: "普通终端", exact: true }).click();
    await page.waitForFunction(() => document.querySelector(".xterm-rows")?.textContent.includes("$"));
    await page.locator(".xterm-helper-textarea").focus();
    async function press(key, expected) {
      const start = inputs.length;
      await page.keyboard.press(key);
      await assertInputs(start, expected);
    }
    async function assertInputs(start, expected) {
      const deadline = Date.now() + 3000;
      const bytes = expected.join("");
      while (inputs.slice(start).join("").length < bytes.length && Date.now() < deadline)
        await new Promise(resolve => setTimeout(resolve, 10));
      assert.equal(inputs.slice(start).join(""), bytes);
    }
    await press("Shift+Enter", ["\x1b[13;2u"]);
    await press("Enter", ["\r"]);
    await press("Control+c", ["\x03"]);
    async function editingKeys() {
      const start = inputs.length;
      for (const modifier of ["Meta", "Alt"]) {
        for (const key of ["ArrowLeft", "ArrowRight", "Backspace"])
          await page.keyboard.press(modifier + "+" + key);
      }
      // A regular character also flushes any preceding zero-output keys.
      await page.keyboard.press("x");
      const deadline = Date.now() + 3000;
      while (!inputs.slice(start).join("").endsWith("x") && Date.now() < deadline)
        await new Promise(resolve => setTimeout(resolve, 10));
      assert.ok(inputs.slice(start).join("").endsWith("x"));
      return inputs.slice(start).join("");
    }
    socket.send(Buffer.from("\x1b[?1049hALT_SCREEN"));
    await page.locator(".xterm-rows").getByText(/ALT_SCREEN/).waitFor();
    const original = await editingKeys();
    socket.send(Buffer.from("\x1b[?1049lNORMAL_SCREEN"));
    await page.locator(".xterm-rows").getByText(/NORMAL_SCREEN/).waitFor();
    const normal = await editingKeys();
    if (platform === "MacIntel") {
      assert.equal(normal, "\x01\x05\x01\x0b\x1bb\x1bf\x1b\x7fx");
      assert.equal(original, "\x1b[1;3D\x1b[1;3C\x1b\x7fx");
    } else assert.equal(normal, original);
    socket.send(Buffer.from("\x1b[?2004hMODE_READY"));
    await page.locator(".xterm-rows").getByText(/MODE_READY/).waitFor();
    await press("Shift+Enter", ["\x1b[200~\n\x1b[201~"]);
    await press("Shift+Enter", ["\x1b[200~\n\x1b[201~"]);
    await press("Enter", ["\r"]);
    const beforePaste = inputs.length;
    await page.keyboard.press(platform === "MacIntel" ? "Meta+v" : "Control+Shift+V");
    const deadline = Date.now() + 3000;
    while (!releaseClipboard && Date.now() < deadline)
      await new Promise(resolve => setTimeout(resolve, 10));
    assert.ok(releaseClipboard, "the paste gesture must start its clipboard read");
    if (platform === "MacIntel") await page.keyboard.press("Meta+ArrowLeft");
    await page.keyboard.press("Shift+Enter");
    await page.keyboard.press("Enter");
    assert.equal(inputs.length, beforePaste, "newline and submission must wait for pending paste");
    releaseClipboard({ text: "CAGE_PASTE" });
    await assertInputs(beforePaste, ["\x1b[200~CAGE_PASTE\x1b[201~", platform === "MacIntel" ? "\x01" : "", "\x1b[200~\n\x1b[201~", "\r"]);
    socket.send(Buffer.from("\x1b[?2004lMODE_OFF"));
    await page.locator(".xterm-rows").getByText(/MODE_OFF/).waitFor();
    await press("Shift+Enter", ["\x1b[13;2u"]);
    assert.deepEqual(errors, []);
    console.log(`${platform}: normal and alternate screen editing, Shift+Enter, paste ordering, Enter and Ctrl+C passed`);
  } finally { await browser.close(); }
}
