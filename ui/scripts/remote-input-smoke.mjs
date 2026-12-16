// Start the UI dev server first. Uses the real noVNC keyboard and RFB encoder,
// with an in-memory socket; this does not replace native IME/guest acceptance.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
const require = createRequire(import.meta.url);
const { chromium } = require(
  process.env.CAGE_PLAYWRIGHT_MODULE || "playwright",
);
const browser = await chromium.launch({ headless: true, executablePath: process.env.CAGE_TEST_BROWSER_PATH });
const page = await browser.newPage();
const errors = [];
page.on("pageerror", (error) => errors.push(error.message));
const origin = process.env.CAGE_UI_URL || "http://127.0.0.1:5173";
try {
  await page.route("**/remote-input-smoke", (route) =>
    route.fulfill({
      contentType: "text/html; charset=utf-8",
      body: '<div id="remote"><canvas tabindex="-1"></canvas></div><input aria-label="本机地址栏">',
    }),
  );
  await page.goto(origin + "/remote-input-smoke");
  await page.evaluate(async () => {
    const [{ default: RFB }, { default: Keyboard }, { installRemoteInput }] =
      await Promise.all([
        import("/.generated/novnc/core/rfb.js"),
        import("/.generated/novnc/core/input/keyboard.js"),
        import("/src/remote-input.js"),
      ]);
    const container = document.querySelector("#remote");
    const rfb = new EventTarget();
    // Use production methods through the final wire encoder, without opening
    // a guest connection or capturing any user clipboard content.
    for (const name of [
      "sendKey",
      "_cageSendKey",
      "_cageQueueInput",
      "_cagePasteKeys",
      "_handleKeyEvent",
      "_cageSinkTakes",
      "_handleServerFenceMsg",
      "cageSetKeyboardTarget",
      "focus",
      "blur",
    ])
      rfb[name] = RFB.prototype[name].bind(rfb);
    rfb._canvas = container.querySelector("canvas");
    Object.defineProperty(rfb, "viewOnly", Object.getOwnPropertyDescriptor(RFB.prototype, "viewOnly"));
    rfb._keyboard = new Keyboard(rfb._canvas);
    rfb._rfbConnectionState = "connected";
    rfb._remoteCapsLock = rfb._remoteNumLock = null;
    const packets = [];
    let bytes = [];
    rfb._sock = {
      sQpush8(value) {
        bytes.push(value);
      },
      sQpush16(value) {
        bytes.push((value >> 8) & 255, value & 255);
      },
      sQpush32(value) {
        bytes.push(
          value >>> 24,
          (value >> 16) & 255,
          (value >> 8) & 255,
          value & 255,
        );
      },
      sQpushString(value) {
        bytes.push(...new TextEncoder().encode(value));
      },
      flush() {
        packets.push(bytes);
        bytes = [];
      },
    };
    const texts = [];
    rfb.cagePasteText = (text) =>
      rfb._cageQueueInput(() => {
        texts.push(text);
      });
    let active = true;
    const options = {
      mode: () => "mac",
      isActive: () => active,
      insertText: (text) => rfb.cagePasteText(text),
      onStatus() {},
      onFallback() {},
    };
    const install = () => installRemoteInput({
      events: rfb,
      setKeyboardTarget: target => rfb.cageSetKeyboardTarget(target),
      sendKey: (...key) => rfb.sendKey(...key),
      focus: () => rfb.focus(),
      pasteText: text => rfb.cagePasteText(text),
      runKeyAction: action => rfb._cageQueueInput(() => action((...key) => rfb._cageSendKey(...key))),
    }, container, options);
    window.probe = {
      rfb,
      packets,
      texts,
      compositions: [],
      input: install(),
      install,
      installComposition() {
        this.input.dispose();
        options.tabId = () => "tab-1";
        options.caretRect = async () => ({ available: true, context: "a".repeat(32), rect: [240, 120, 0, 24] });
        options.insertComposition = (id, value) => rfb._cageQueueInput(async () => {
          this.compositions.push({ id, ...value });
          if (value.mode === "commit") await new Promise(resolve => { this.finishComposition = resolve; });
        });
        const canvas = rfb._canvas;
        canvas.width = 1000; canvas.height = 500;
        canvas.style.cssText = "width:500px;height:250px;margin:40px";
        this.input = install();
        rfb.focus();
      },
      installNative() {
        this.input.dispose();
        this.compositions.length = 0;
        this.nativeRequests = [];
        window.cageNativeIMEAvailable = true;
        window.webkit = { messageHandlers: { cage: { postMessage: async value => {
          this.nativeRequests.push(value); return true;
        } } } };
        options.insertComposition = (id, value) => rfb._cageQueueInput(() => { this.compositions.push({ id, ...value }); });
        this.input = install(); rfb.focus();
      },
      setActive: (value) => {
        active = value;
      },
      fence(payload) {
        const bytes = [0, 0, 0, 0, 0, 0, 0, payload.length, ...new TextEncoder().encode(payload)];
        rfb._sock.rQwait = () => false;
        rfb._sock.rQskipBytes = (length) => bytes.splice(0, length);
        rfb._sock.rQshift32 = () => bytes.splice(0, 4).reduce((value, byte) => (value << 8) | byte, 0);
        rfb._sock.rQshift8 = () => bytes.shift();
        rfb._sock.rQshiftStr = (length) => String.fromCharCode(...bytes.splice(0, length));
        rfb._handleServerFenceMsg();
      },
    };
    rfb.focus();
  });
  const target = page.getByLabel("Cage 网页输入");
  const keys = () =>
    page.evaluate(() =>
      probe.packets.filter(p => p[0] !== 248).map((p) => {
        if (p.length !== 8 || p[0] !== 4)
          throw new Error("Unexpected RFB key packet");
        return {
          down: p[1],
          sym: ((p[4] << 24) | (p[5] << 16) | (p[6] << 8) | p[7]) >>> 0,
        };
      }),
    );
  const texts = () => page.evaluate(() => [...probe.texts]);
  const clear = () =>
    page.evaluate(() => {
      probe.packets.length = 0;
      probe.texts.length = 0;
    });
  const dispatch = (type, detail) =>
    target.evaluate(
      (node, { type, detail }) => {
        const EventType = type.startsWith("composition")
          ? CompositionEvent
          : InputEvent;
        node.dispatchEvent(new EventType(type, { bubbles: true, ...detail }));
      },
      { type, detail },
    );
  const compose = async (text) => {
    await dispatch("compositionstart", { data: "" });
    await dispatch("input", {
      data: "nihao",
      isComposing: true,
      inputType: "insertCompositionText",
    });
    await dispatch("compositionend", { data: text });
    await dispatch("input", { data: text, inputType: "insertFromComposition" });
  };
  await page.keyboard.type("abc");
  assert.deepEqual(
    (await keys()).filter((k) => k.down).map((k) => k.sym),
    [97, 98, 99],
  );
  assert.equal(await target.inputValue(), "");
  await clear();
  // Check the actual keysyms on the wire. On macOS noVNC maps Option to
  // Mode_switch / ISO_Level3_Shift instead of Alt_L / Alt_R.
  for (const side of ["AltLeft", "AltRight"]) {
    await page.keyboard.down(side);
    const [option] = await keys();
    assert.equal(option.down, 1);
    const ctrl = 0xffe3;
    const shift = 0xffe1;
    const packet = (sym, down) => ({ sym, down });
    const press = sym => [packet(sym, 1), packet(sym, 0)];
    await page.keyboard.press("ArrowLeft");
    await page.keyboard.press("Shift+ArrowRight");
    await page.keyboard.press("Backspace");
    await page.keyboard.press("Delete");
    await page.keyboard.press("ArrowDown");
    await page.keyboard.up(side);
    assert.deepEqual(await keys(), [
      option, packet(ctrl, 1), packet(option.sym, 0), ...press(0xff51), packet(ctrl, 0),
      packet(shift, 1), packet(ctrl, 1), ...press(0xff53), packet(ctrl, 0), packet(shift, 0),
      packet(ctrl, 1), ...press(0xff08), packet(ctrl, 0),
      packet(ctrl, 1), ...press(0xffff), packet(ctrl, 0),
      option, ...press(0xff54), packet(option.sym, 0),
    ], side + " is suspended for word editing and restored for the next chord");
    await clear();
    // A failed paste cancels queued keystrokes. It must still release an
    // Option press that reached the server before the transfer.
    await page.keyboard.down(side);
    await page.evaluate(() => {
      const pending = new Promise((_, reject) => { probe.fail = reject; });
      probe.rfb._cageQueueInput(() => pending);
    });
    await page.keyboard.press("ArrowLeft");
    await page.keyboard.up(side);
    await page.evaluate(async () => {
      probe.fail(new Error("interrupted"));
      await probe.rfb._cageInputChain.catch(() => {});
    });
    assert.deepEqual(await keys(), [option, packet(option.sym, 0)], side + " must be released on failure");
    await clear();
  }
  // Windows may switch virtual desktops without sending WebView2 a blur
  // or keyup. Ctrl is tracked by noVNC, Shift by the workbench.
  for (const signal of ["blur", "cage-window-deactivated", "hidden", "view-only", "failed-transfer"]) {
    await page.keyboard.down("Control");
    // noVNC defers left Ctrl on Windows until it rules out AltGr.
    await page.waitForFunction(() => probe.packets.some(p => p[0] === 4 && p[1] === 1));
    await page.keyboard.down("Shift");
    const smooth = await page.evaluate(async signal => {
      const { rfb } = probe;
      rfb._cageWheelSink = () => true;
      rfb._cageWheelAt = -Infinity;
      let finish;
      const pending = new Promise((resolve, reject) => {
        finish = signal === "failed-transfer" ? () => reject(new Error("transfer failed")) : resolve;
      });
      rfb._cageQueueInput(() => pending);
      if (signal === "hidden" || signal === "view-only") {
        Object.defineProperty(document, "visibilityState", { configurable: true, value: "hidden" });
        document.dispatchEvent(new Event("visibilitychange"));
        delete document.visibilityState;
        if (signal === "view-only") rfb.viewOnly = true;
      } else window.dispatchEvent(new Event(signal === "failed-transfer" ? "blur" : signal));
      finish();
      await rfb._cageInputChain.catch(error => {
        if (signal !== "failed-transfer") throw error;
      });
      if (signal === "view-only") rfb.viewOnly = false;
      return rfb._cageSinkTakes({ deltaMode: 0, deltaX: 0, deltaY: 1.25 });
    }, signal);
    assert.equal(smooth, true, signal + " must restore plain wheel scrolling");
    await page.keyboard.up("Shift");
    await page.keyboard.up("Control");
    for (const sym of [0xffe3, 0xffe1]) {
      assert.deepEqual((await keys()).filter(k => k.sym === sym).map(k => k.down),
        [1, 0], signal + " must release each held modifier once");
    }
    await clear();
  }
  await page.keyboard.press("Shift+Enter");
  assert.deepEqual((await keys()).map(({ sym, down }) => [sym, down]), [
    [0xffe1, 1], [0xff0d, 1], [0xff0d, 0], [0xffe1, 0],
  ], "Shift+Enter must preserve the modifier through the real RFB encoder");
  assert.deepEqual(await texts(), [], "newline must not also commit textarea text");
  await clear();
  await page.keyboard.down("Shift");
  await page.evaluate(() => {
    probe.rfb._cagePasteJob = { id: "punctuation", phase: "announce", provided: true, timer: setTimeout(() => {}, 1000), resolve() {} };
    probe.fence("punctuation");
    probe.fence("punctuation-keys");
  });
  await page.keyboard.up("Shift");
  assert.deepEqual((await keys()).map(({ sym, down }) => [sym, down]), [
    [0xffe1, 1], [0xffe1, 0], [0xffe3, 1], [0x76, 1], [0x76, 0], [0xffe3, 0], [0xffe1, 1], [0xffe1, 0],
  ], "Desktop text commit releases held Shift for Ctrl+V and restores it before the host release");
  await clear();
  // Exercise Chromium's composition implementation as well as the explicit
  // cross-engine event sequences below. This still does not use macOS Pinyin.
  const cdp = await page.context().newCDPSession(page);
  for (const character of ["？", "？", "，", "。", "！"]) {
    await cdp.send("Input.dispatchKeyEvent", { type: "keyDown", key: character, code: "Slash", text: character });
    await cdp.send("Input.dispatchKeyEvent", { type: "keyUp", key: character, code: "Slash" });
  }
  assert.deepEqual(await texts(), ["？", "？", "，", "。", "！"]);
  assert.deepEqual(await keys(), [], "fullwidth punctuation must bypass X11 keysyms");
  await clear();
  await page.keyboard.press("Shift+?");
  assert.deepEqual(await texts(), ["?"]);
  assert.deepEqual((await keys()).map(({ sym }) => sym), [0xffe1, 0xffe1], "only Shift is sent as a physical key");
  await clear();
  await cdp.send("Input.imeSetComposition", {
    text: "nihao",
    selectionStart: 5,
    selectionEnd: 5,
  });
  assert.equal(await target.inputValue(), "nihao");
  assert.deepEqual(await keys(), []);
  await cdp.send("Input.insertText", { text: "你好" });
  assert.deepEqual(await texts(), ["你好"]);
  assert.deepEqual(await keys(), []);
  assert.equal(await target.inputValue(), "");
  await clear();
  await cdp.send("Input.insertText", { text: "🙂" });
  assert.deepEqual(await texts(), ["🙂"]);
  await clear();
  await cdp.detach();
  await dispatch("compositionstart", { data: "" });
  const accepted = await target.evaluate((node) =>
    node.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: "Process",
        code: "KeyN",
        keyCode: 229,
        bubbles: true,
        cancelable: true,
        isComposing: true,
      }),
    ),
  );
  assert.equal(
    accepted,
    true,
    "host IME key default action must remain enabled",
  );
  await page.keyboard.press("Space");
  assert.deepEqual(
    await keys(),
    [],
    "candidate selection must not reach the guest",
  );
  await dispatch("compositionend", { data: "你好🙂" });
  await dispatch("input", {
    data: "你好🙂",
    inputType: "insertFromComposition",
  });
  await page.keyboard.press("Enter");
  assert.deepEqual(
    (await keys()).filter((k) => k.down).map((k) => k.sym),
    [0xff0d],
  );
  assert.equal(await target.inputValue(), "");
  await clear();
  await compose("你");
  await compose("你");
  assert.deepEqual(await texts(), ["你", "你"]);
  await clear();
  // A delayed commit must keep subsequent Enter behind text completion.
  await page.evaluate(() => {
    probe.rfb._cageQueueInput(
      () =>
        new Promise((resolve) => {
          probe.finishText = resolve;
        }),
    );
  });
  await page.keyboard.press("Enter");
  assert.deepEqual(await keys(), []);
  await page.evaluate(() => probe.finishText());
  assert.deepEqual(
    (await keys()).map((k) => k.sym),
    [0xff0d, 0xff0d],
  );
  await clear();
  // On transfer failure, do not submit a form with the committed text missing.
  await page.evaluate(() => {
    probe.rfb._cageQueueInput(
      () =>
        new Promise((resolve, reject) => {
          probe.failText = reject;
        }),
    );
  });
  await page.keyboard.press("Enter");
  await page.evaluate(() => probe.failText(new Error("test transfer failure")));
  assert.deepEqual(await keys(), []);
  await compose("");
  assert.deepEqual(await keys(), []);
  await page.keyboard.down("Shift");
  await dispatch("compositionstart", { data: "" });
  await page.keyboard.up("Shift");
  assert.deepEqual(
    (await keys()).map((k) => k.down),
    [1, 0],
    "modifiers released during composition must not stick",
  );
  assert.equal(
    await page.evaluate(() => probe.input.edit("undo")),
    false,
    "native menus must edit the host composition",
  );
  await dispatch("compositionend", { data: "" });
  await clear();
  await page.getByLabel("本机地址栏").fill("本机文字");
  assert.deepEqual(await keys(), []);
  await page.evaluate(() => probe.rfb.focus());
  await page.keyboard.press("Meta+f");
  assert.deepEqual(
    (await keys()).filter((k) => k.down).map((k) => k.sym),
    [0xffe3, 102],
  );
  await clear();
  await page.evaluate(() => probe.setActive(false));
  await compose("后台不提交");
  assert.deepEqual(await keys(), []);
  await page.evaluate(() => {
    probe.setActive(true);
    probe.input.dispose();
    probe.input = probe.install();
    probe.rfb.focus();
  });
  assert.equal(await target.count(), 1);
  await page.keyboard.press("b");
  assert.deepEqual(
    (await keys()).filter((k) => k.down).map((k) => k.sym),
    [98],
  );
  await clear();
  await page.evaluate(() => probe.installComposition());
  await page.waitForFunction(() => {
    const box = probe.rfb._canvas.getBoundingClientRect();
    return document.activeElement.style.left === `${box.left + 120}px`;
  });
  const nativeCDP = await page.context().newCDPSession(page);
  await nativeCDP.send("Input.imeSetComposition", { text: "ni'hao", selectionStart: 6, selectionEnd: 6 });
  await nativeCDP.send("Input.insertText", { text: "你好？" });
  await page.waitForFunction(() => !!probe.finishComposition);
  await page.keyboard.press("Enter");
  assert.deepEqual(await keys(), [], "Enter must wait behind the native composition commit");
  const nativeMessages = await page.evaluate(() => probe.compositions);
  assert.equal(nativeMessages[0].mode, "begin");
  assert.equal(nativeMessages.at(-1).mode, "commit");
  assert.ok(nativeMessages.slice(1, -1).every(({ mode }) => mode === "update"));
  assert.ok(nativeMessages.some(({ text }) => text === "ni'hao"));
  assert.equal(nativeMessages.at(-1).text, "你好？");
  assert.equal(new Set(nativeMessages.map(({ session }) => session)).size, 1);
  await page.evaluate(() => probe.finishComposition());
  assert.deepEqual((await keys()).map(({ sym }) => sym), [0xff0d, 0xff0d]);
  await nativeCDP.detach();
  await clear();
  await page.evaluate(() => probe.installNative());
  await page.waitForFunction(() => probe.nativeRequests.some(value => value.operation === "activate"));
  await page.evaluate(() => {
    const owner = probe.nativeRequests.find(value => value.operation === "activate").owner;
    for (const kind of ["keydown", "keyup"]) {
      window.dispatchEvent(new CustomEvent("cage-native-input", {
        detail: { owner, kind, key: "Enter", code: "Enter", shiftKey: true },
      }));
    }
  });
  assert.deepEqual((await keys()).map(({ sym, down }) => [sym, down]), [
    [0xffe1, 1], [0xff0d, 1], [0xff0d, 0], [0xffe1, 0],
  ], "native Enter's shiftKey must survive without a preceding DOM Shift event");
  await clear();
  await page.evaluate(() => {
    const owner = probe.nativeRequests.find(value => value.operation === "activate").owner;
    const emit = value => window.dispatchEvent(new CustomEvent("cage-native-input", { detail: { owner, ...value } }));
    emit({kind:"compositionstart"});
    emit({kind:"compositionupdate",text:"ni'hao",selectionStart:3,selectionEnd:6});
    emit({kind:"compositionend",text:"你好"});
    emit({kind:"input",text:"？"});
    emit({kind:"keydown",key:"?",code:"Slash",textKey:true});
    emit({kind:"keyup",key:"?",code:"Slash"});
    window.dispatchEvent(new CustomEvent("cage-native-input", {detail:{owner:"stale",kind:"input",text:"误写"}}));
  });
  assert.deepEqual((await page.evaluate(() => probe.compositions)).map(({mode})=>mode), ["begin","update","commit"]);
  assert.deepEqual(await texts(), ["？"], "native direct punctuation is committed exactly once");
  assert.deepEqual((await keys()).map(({sym})=>sym), [63,63], "native ASCII punctuation keeps the key path without needing a DOM default action");
  await page.getByLabel("本机地址栏").focus();
  await page.waitForFunction(() => probe.nativeRequests.some(value => value.operation === "deactivate"));
  await clear();
  await page.evaluate(() => {
    const oldTarget = document.activeElement;
    probe.input.dispose();
    oldTarget.dispatchEvent(
      new CompositionEvent("compositionend", { data: "迟到的文字" }),
    );
    probe.rfb.focus();
  });
  assert.equal(await target.count(), 0);
  assert.equal(
    await page.evaluate(() => document.activeElement.tagName),
    "CANVAS",
  );
  assert.deepEqual(await keys(), []);
  assert.deepEqual(errors, []);
  console.log(
    JSON.stringify(
      {
        passed: true,
        checks: [
      "real noVNC keyboard and RFB encoding",
      "left and right Option word editing, selection, held chords and interrupted paste",
          "modifier release on blur, native deactivation, hide and queued transfer failure",
          "Shift+Enter and native modifier recovery",
          "English input",
          "fullwidth question mark and punctuation",
          "English question mark and modifier release",
          "Desktop paste while Shift is held",
          "shared composition begin, preedit and commit order",
          "candidate anchor maps the actual canvas bounds",
          "native host composition, punctuation and stale owner rejection",
          "native focus returns to local inputs",
          "Chromium IME engine commit",
          "composition default action",
          "candidate suppression",
          "Unicode text transfer",
          "text and Enter order",
          "failed transfer cancels queued Enter",
          "repeated commits",
          "cancel",
          "modifier release",
          "native edit routing",
          "local field isolation",
          "Command mapping",
          "inactive view",
          "reconnect and disposal",
        ],
        limitation:
          "Covers the Chromium composition engine and simulated event sequences; native macOS IME and guest rendering require separate acceptance.",
      },
      null,
      2,
    ),
  );
} finally {
  await browser.close();
}
