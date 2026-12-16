import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { createServer } from "vite";
const require = createRequire(import.meta.url);
const browserName = process.env.CAGE_TEST_BROWSER || "chromium";
const browserEngine = require(process.env.CAGE_PLAYWRIGHT_MODULE || "playwright")[browserName];
const vite = await createServer({ root: fileURLToPath(new URL("..", import.meta.url)), configFile: fileURLToPath(new URL("../vite.config.js", import.meta.url)), server: { host: "127.0.0.1", port: 0 } });
await vite.listen();
const origin = `http://127.0.0.1:${vite.httpServer.address().port}`;
const browser = await browserEngine.launch({ headless: true, ...(browserName === "chromium" ? { args: ["--autoplay-policy=user-gesture-required"] } : {}) });
const page = await browser.newPage();
let connected = 0, open = 0;
const timers = new Set(), errors = [];
page.on("pageerror", e => errors.push(e.message));
await page.addInitScript(() => {
  const Original = window.AudioContext;
  window.AudioContext = class extends Original {
    constructor(...args) { super(...args); window.testAudioContext = this; }
    createGain() { const node = super.createGain(); window.testAudioGain = node; return node; }
  };
});
await page.route("**/audio-test", async route => route.fulfill({ contentType: "text/html", body: await vite.transformIndexHtml("/audio-test", '<div id="root"></div><script type="module" src="/scripts/audio-fixture.jsx"></script>') }));
const format = { format: "s16le", sample_rate: 48000, channels: 2 };
let permissionMissing = false, failedRequests = 0;
const permissionMessage = "请在虚拟 Mac 的系统设置中允许 Cage Guest Window 录制屏幕和系统声音";
await page.route("**/api/audio", route => {
  if (!permissionMissing) return route.fulfill({ json: format });
  failedRequests++;
  return route.fulfill({ status: 409, contentType: "text/plain", body: permissionMessage });
});
const packet = Buffer.alloc(3840), silence = Buffer.alloc(3840);
let continuous = true, pulse = false;
for (let i = 0; i < 960; i++) for (let channel = 0; channel < 2; channel++) packet.writeInt16LE(Math.round(Math.sin(i * 2 * Math.PI * 1000 / 48000) * 10000), i * 4 + channel * 2);
await page.routeWebSocket("**/api/audio**", socket => {
  assert.equal(new URL(socket.url()).searchParams.get("silence"), "compact");
  let silent = 0;
  connected++; open++;
  socket.send(JSON.stringify(format));
  const timer = setInterval(() => {
    if (continuous || pulse) silent = 0;
    else silent++;
    if (silent <= 51 || silent % 50 === 1) socket.send(continuous || pulse ? packet : silence);
    pulse = false;
  }, 20);
  timers.add(timer);
  socket.onClose(() => { clearInterval(timer); timers.delete(timer); open--; });
});
const waitFor = async predicate => {
  for (let i = 0; i < 100; i++) { if (predicate()) return; await new Promise(r => setTimeout(r, 30)); }
  throw new Error("Audio lifecycle did not settle");
};
const rms = () => page.evaluate(() => {
  const analyser = window.testAudioAnalyser;
  const samples = new Float32Array(analyser.fftSize);
  analyser.getFloatTimeDomainData(samples);
  return Math.sqrt(samples.reduce((sum, v) => sum + v * v, 0) / samples.length);
});
try {
  await page.goto(origin + "/audio-test");
  await page.waitForFunction(() => !!window.testAudioContext);
  const slider = page.getByRole("slider", { name: "环境音量" });
  const speaker = page.locator(".audio-controls button");
  const neighbor = page.getByText("文件与本机同步", { exact: true });
  const closedSpeakerBox = await speaker.boundingBox();
  const closedNeighborBox = await neighbor.boundingBox();
  assert.equal(await slider.count(), 0);
  await speaker.click();
  assert.equal(await speaker.getAttribute("aria-expanded"), "true");
  const buttonBox = await speaker.boundingBox();
  const sliderBox = await slider.boundingBox();
  assert.deepEqual(buttonBox, closedSpeakerBox, "opening the volume control moved its button");
  assert.deepEqual(await neighbor.boundingBox(), closedNeighborBox, "opening the volume control moved the adjacent status");
  assert.ok(sliderBox.height > sliderBox.width && sliderBox.y + sliderBox.height < buttonBox.y, "slider opens vertically above the speaker");
  await page.mouse.move(sliderBox.x + sliderBox.width / 2, sliderBox.y + sliderBox.height / 2, { steps: 10 });
  assert.equal(await slider.count(), 1, "moving from the speaker into the slider keeps it open");
  await page.mouse.move(10, 10);
  assert.equal(await slider.count(), 0, "moving away closes the slider");
  assert.deepEqual(await speaker.boundingBox(), closedSpeakerBox);
  assert.deepEqual(await neighbor.boundingBox(), closedNeighborBox);
  await speaker.focus();
  await page.keyboard.press("Enter");
  assert.equal(await slider.count(), 1, "keyboard opens the slider");
  assert.equal(await slider.evaluate(element => element === document.activeElement), true);
  await page.keyboard.press("Escape");
  assert.equal(await slider.count(), 0, "Escape closes the slider");
  assert.equal(await speaker.evaluate(element => element === document.activeElement), true);
  await speaker.click();
  await page.locator("output").filter({ hasText: "playing" }).waitFor();
  await page.evaluate(() => {
    window.testAudioAnalyser = window.testAudioContext.createAnalyser();
    window.testAudioAnalyser.fftSize = 2048;
    window.testAudioGain.connect(window.testAudioAnalyser);
  });
  await page.locator('input[aria-label="环境音量"]').press("End");
  await page.waitForFunction(() => window.testAudioGain.gain.value === 1);
  let full;
  for (let i = 0; i < 100; i++) { full = await rms(); if (full > .19) break; await new Promise(r => setTimeout(r, 20)); }
  assert.ok(full > .19 && full < .24, `real audio RMS ${full}`);
  for (let i = 0; i < 50; i++) await page.locator('input[aria-label="环境音量"]').press("ArrowLeft");
  await page.waitForFunction(() => window.testAudioGain.gain.value === .5);
  let half;
  for (let i = 0; i < 100; i++) { half = await rms(); if (half > .09 && half < .13) break; await new Promise(r => setTimeout(r, 20)); }
  assert.ok(half > .09 && half < .13, `half-volume RMS ${half}`);
  await page.getByRole("button", { name: "静音", exact: true }).click();
  await waitFor(() => open === 0);
  await page.waitForFunction(() => window.testAudioContext.state === "suspended");
  await page.getByRole("button", { name: "取消静音", exact: true }).click();
  await waitFor(() => connected === 2 && open === 1);
  await page.locator("output").filter({ hasText: "playing" }).waitFor();
  permissionMissing = true;
  await page.getByRole("button", { name: "静音", exact: true }).click();
  await waitFor(() => open === 0);
  await page.getByRole("button", { name: "取消静音", exact: true }).click();
  await page.waitForFunction(message => document.querySelector(".audio-controls button")?.title.includes(message), permissionMessage);
  assert.ok((await speaker.getAttribute("title")).includes(permissionMessage), "guest permission failure stays available on the audio control");
  for (let i = 0; i < 12; i++) await page.keyboard.press("a");
  await page.waitForTimeout(100);
  assert.equal(failedRequests, 1, "typing must not bypass audio reconnect backoff");
  permissionMissing = false;
  await page.locator("output").filter({ hasText: "playing" }).waitFor();
  continuous = false;
  await page.waitForFunction(() => window.testAudioContext.state === "suspended", null, { timeout: 5000 });
  await page.keyboard.press("a");
  await page.waitForTimeout(100);
  assert.equal(await page.evaluate(() => window.testAudioContext.state), "suspended", "typing during silence reopened the device");
  assert.equal(open, 1, "silence must not disconnect the output monitor");
  await page.evaluate(() => { window.testAudioAnalyser.fftSize = 8192; });
  assert.ok(await rms() < 0.001, "output must be silent before the test pulse");
  // Capture the short pulse on the audio thread. A busy browser can miss
  // the entire notification between two Playwright analyser reads.
  await page.evaluate(async () => {
    const source = `registerProcessor("pulse-meter", class extends AudioWorkletProcessor {
      process(inputs) {
        const samples = inputs[0]?.[0];
        if (!samples) return true;
        const rms = Math.sqrt(samples.reduce((sum, v) => sum + v*v, 0) / samples.length);
        if (rms > .025) this.port.postMessage(rms);
        return rms <= .025;
      }
    });`;
    const url = URL.createObjectURL(new Blob([source], { type: "text/javascript" }));
    try { await window.testAudioContext.audioWorklet.addModule(url); }
    finally { URL.revokeObjectURL(url); }
    const meter = new AudioWorkletNode(window.testAudioContext, "pulse-meter");
    window.pulseRMS = new Promise(resolve => { meter.port.onmessage = event => resolve(event.data); });
    window.testAudioGain.connect(meter).connect(window.testAudioContext.destination);
  });
  pulse = true;
  const peak = await page.evaluate(() => Promise.race([
    window.pulseRMS, new Promise(resolve => setTimeout(() => resolve(0), 2500)),
  ]));
  assert.ok(peak > .025, `lost 20 ms notification after silence: RMS ${peak}`);
  await page.getByRole("button", { name: "停止测试环境" }).click();
  await waitFor(() => open === 0);
  assert.equal(await page.evaluate(() => JSON.parse(localStorage.getItem("cage.audio")).volume), .5);
  assert.deepEqual(errors, []);
  console.log(JSON.stringify({ result: "PASS", fullVolumeRMS: full, halfVolumeRMS: half, pulseRMS: peak, failedRequests, checks: ["real AudioWorklet PCM output", "volume", "mute closes stream", "unmute reconnects", "guest permission error", "recovery after permission restored", "retry does not follow keypresses", "idle suspend", "20 ms wakeup sound", "environment stop", "preference persistence"] }));
} catch (error) {
  console.error({ pageErrors: errors, body: await page.locator("body").innerText(), connected, open, preference: await page.evaluate(() => localStorage.getItem("cage.audio")) });
  throw error;
} finally {
  for (const timer of timers) clearInterval(timer);
  await browser.close(); await vite.close();
}
