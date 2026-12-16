import assert from "node:assert/strict";
import test from "node:test";
import { AudioOutput } from "./audio-output-controller.mjs";
import { PCMQueue } from "./audio-worklet.js";

const flush = () => new Promise(resolve => setImmediate(resolve));
const format = { format: "s16le", sample_rate: 48000, channels: 2 };

function harness(t) {
  const h = { now: 0, requests: 0, wakeups: 0, timers: new Map(), sockets: [] };
  h.player = new AudioOutput(state => { h.state = state; }, () => {}, {
    now: () => h.now,
    setTimeout(fn, delay) { h.timers.set(fn, delay); return fn; },
    clearTimeout(fn) { h.timers.delete(fn); },
    async api() {
      h.requests++;
      if (h.offline) throw new Error("unavailable");
      return format;
    },
    socketURL: path => path,
    WebSocket: class {
      constructor() { h.sockets.push(this); }
      close() { this.onclose?.(); }
      header() { this.onmessage({ data: JSON.stringify(format) }); }
      send(data = new ArrayBuffer(3840)) { this.onmessage({ data }); }
    },
    AudioContext: class {
      audioWorklet = { addModule: async () => {} };
      createGain() { return { gain: {}, connect() {}, disconnect() {} }; }
      async resume() { h.wakeups++; this.state = h.device = "running"; this.onstatechange(); }
      async suspend() { this.state = h.device = "suspended"; this.onstatechange(); }
      async close() { h.device = "closed"; }
    },
    AudioWorkletNode: class {
      port = { postMessage(data) {
        if (data === "reset") h.queue = new PCMQueue();
        else h.queue.push(data);
      } };
      connect(node) { h.queue = new PCMQueue(); return node; }
      disconnect() {}
    },
  });
  h.retry = async delay => {
    assert.deepEqual([...h.timers.values()], [delay]);
    const [fn] = h.timers.keys();
    h.timers.delete(fn);
    h.now += delay;
    fn();
    await flush();
  };
  t.after(() => h.player.close());
  return h;
}

test("gestures cannot bypass output backoff, hidden windows defer recovery and mute cancels it", async t => {
  const h = harness(t);
  h.offline = true;
  h.player.setActive(true);
  await flush();
  for (const delay of [2500, 5000, 10000, 20000, 40000, 60000]) {
    const before = h.requests;
    for (let i = 0; i < 30; i++) { h.player.activate(); await flush(); }
    assert.equal(h.requests, before);
    assert.equal(h.device, "suspended");
    await h.retry(delay);
    assert.equal(h.requests, before + 1);
  }
  const before = h.requests;
  h.player.setVisible(false);
  await h.retry(60000);
  assert.equal(h.requests, before);
  assert.equal(h.timers.size, 0);
  h.player.setVisible(true);
  await flush();
  assert.equal(h.requests, before + 1);
  assert.equal(h.wakeups, 1);
  h.player.setActive(false);
  assert.equal(h.timers.size, 0);
});

test("an audio header alone cannot defeat backoff, a stable stream can recover", async t => {
  const h = harness(t);
  h.player.setActive(true);
  await flush();
  for (const delay of [2500, 5000]) {
    const socket = h.sockets.at(-1);
    socket.header();
    socket.close();
    await h.retry(delay);
  }
  const socket = h.sockets.at(-1);
  socket.header();
  const tone = new ArrayBuffer(3840);
  new Int16Array(tone)[0] = 1;
  socket.send(tone);
  assert.equal(h.device, "running");
  h.now += 10000;
  socket.close();
  assert.equal(h.device, "suspended");
  await h.retry(2500);
  assert.equal(h.sockets.length, 4);
});

test("background silence sleeps the device but preserves a one-sample notification and short gaps", async t => {
  const h = harness(t);
  h.player.setActive(true);
  await flush();
  const [socket] = h.sockets;
  socket.header();
  h.player.setVisible(false);
  socket.send();
  h.now += 1000;
  socket.send();
  assert.equal(h.device, "suspended");
  h.player.setVisible(true);
  h.player.activate();
  await flush();
  assert.equal(h.wakeups, 1);
  h.player.setVisible(false);
  const tone = new ArrayBuffer(3840);
  new Int16Array(tone)[0] = 1;
  socket.send(tone);
  socket.send();
  socket.send(tone);
  assert.equal(h.device, "running");
  assert.equal(h.requests, 1);
  const left = new Float32Array(2880);
  // The existing worklet queue must play both impulses exactly 40 ms apart.
  h.queue.render(left, new Float32Array(2880), 48000);
  assert.deepEqual([...left.keys()].filter(i => left[i] !== 0).map(i => [i, left[i]]), [[0, 1 / 32768], [1920, 1 / 32768]]);
});
