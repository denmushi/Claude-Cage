import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { randomUUID } from 'node:crypto';
import vm from 'node:vm';
import { loadManifest } from './check-native-actions.mjs';

const source = await readFile(new URL('../desktop/windows/MainWindow.cs', import.meta.url), 'utf8');
const script = source.match(/private const string BridgeScript = """\s*([\s\S]*?)\s*""";/)?.[1];
assert.ok(script);
// The bridge's long-deadline actions, read from the bridge itself and checked
// against the shared manifest so a renamed or removed action cannot linger.
const fileActions = [...(script.match(/const fileActions = new Set\(\[([\s\S]*?)\]\)/)?.[1] ?? '').matchAll(/'(\w+)'/g)].map(m => m[1]);
const manifest = loadManifest();

function bridge() {
  let reply, sent;
  const timers = new Map();
  const window = {};
  window.top = window;
  vm.runInNewContext(script, {
    window, location: { protocol: 'http:', hostname: 'localhost' }, crypto: { randomUUID },
    chrome: { webview: {
      addEventListener: (_, callback) => { reply = callback; },
      postMessage: value => { sent = value; },
    } },
    setTimeout: (callback, delay) => { const id = randomUUID(); timers.set(id, { callback, delay }); return id; },
    clearTimeout: id => timers.delete(id),
  });
  return {
    call: request => window.webkit.messageHandlers.cage.postMessage(request),
    reply: value => reply({ data: { id: sent.id, ...value } }),
    get sent() { return sent; },
    timers,
  };
}

test('native file replies remain pending beyond four minutes and through the backend deadline', async () => {
  assert.ok(fileActions.length >= 10, 'fileActions not found in BridgeScript');
  for (const action of fileActions) {
    assert.ok(manifest.actions.has(action) && !manifest.unsupported[action]?.windows, `${action} is not a Windows action in desktop/native-actions.json`);
    const fixture = bridge();
    const pending = fixture.call({ action });
    const timer = [...fixture.timers.values()][0];
    assert.ok(timer.delay > 30 * 60 * 1000, action);
    fixture.reply({ result: { saved: true } });
    assert.equal((await pending).saved, true, action);
    assert.equal(fixture.timers.size, 0);
  }
});

test('file failure reaches the caller and the following request can succeed', async () => {
  const fixture = bridge();
  const first = fixture.call({ action: 'saveBrowserDownload' });
  fixture.reply({ error: '磁盘空间不足' });
  await assert.rejects(first, /磁盘空间不足/);
  const second = fixture.call({ action: 'clipboardSyncRead' });
  fixture.reply({ result: { text: 'next copy' } });
  assert.equal((await second).text, 'next copy');
  assert.equal(fixture.timers.size, 0);
});

test('deferred file reads preserve the request flag and pending reply', async () => {
  const fixture = bridge();
  const pending = fixture.call({ action: 'clipboardSyncRead', connection_id: 'local', defer_files: true });
  assert.equal(fixture.sent.request.defer_files, true);
  assert.equal(fixture.sent.request.connection_id, 'local');
  fixture.reply({ result: { revision: 42, files_pending: true, count: 2 } });
  const result = await pending;
  assert.equal(result.revision, 42);
  assert.equal(result.files_pending, true);
  assert.equal(result.count, 2);
  assert.equal('files' in result, false);
  assert.equal(fixture.timers.size, 0);
});

test('cancel and an interrupted file read settle independently', async () => {
  const fixture = bridge();
  const read = fixture.call({ action: 'clipboardSyncRead' });
  const id = fixture.sent.id;
  const cancel = fixture.call({ action: 'clipboardSyncCancel' });
  fixture.reply({ result: true });
  assert.equal(await cancel, true);
  fixture.reply({ id, error: '剪贴板文件传递已取消' });
  await assert.rejects(read, /剪贴板文件传递已取消/);
  assert.equal(fixture.timers.size, 0);
});

test('ordinary native commands retain their bounded timeout', async () => {
  const fixture = bridge();
  const pending = fixture.call({ action: 'accountDevice' });
  const timer = [...fixture.timers.values()][0];
  assert.equal(timer.delay, 240_000);
  timer.callback();
  await assert.rejects(pending, /原生操作超时/);
  fixture.reply({ result: true });
});
