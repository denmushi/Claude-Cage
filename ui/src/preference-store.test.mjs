import assert from "node:assert/strict";
import test from "node:test";
import { transactPreference, withPreferenceLock } from "./preference-store.mjs";
import { decodeStoredTerminalLayout, encodeStoredTerminalLayout } from "./workspace-layout-state.mjs";
import { removeTerminalPanes, resizeTerminalSplit, splitTerminal } from "./terminal-splits.mjs";

const scope = "test-environment";
const memory = initial => {
  let raw = initial;
  return { getItem: () => raw, setItem: (_key, value) => { raw = value; } };
};
function lockedQueue() {
  const queues = new Map();
  return {
    request(name, options, callback) {
      assert.equal(options.mode, "exclusive");
      const current = (queues.get(name) || Promise.resolve()).then(callback);
      queues.set(name, current.catch(() => {}));
      return current;
    },
  };
}
const transaction = (storage, lock, transform) => transactPreference({
  key: "terminal-layout", scope, decode: decodeStoredTerminalLayout, encode: encodeStoredTerminalLayout,
  storage: () => storage, lock, transform,
});

test("independent window edits to terminal layouts merge instead of replacing each other", async () => {
  const a = "terminal:a", b = "terminal:b", c = "terminal:c", d = "terminal:d", e = "terminal:e", f = "terminal:f";
  const saved = splitTerminal([], a, b, "right", "existing");
  const disk = memory(encodeStoredTerminalLayout(scope, saved));
  const locks = lockedQueue(), lock = (key, operation) => withPreferenceLock(key, operation, { locks });
  const save = transform => transaction(disk, lock, transform);
  assert.deepEqual(await Promise.all([
    save(groups => splitTerminal(groups, c, d, "left", "window-a")),
    save(groups => splitTerminal(groups, e, f, "bottom", "window-b")),
    save(groups => resizeTerminalSplit(groups, "existing", .72)),
  ]), [{ ok: true }, { ok: true }, { ok: true }]);
  const merged = decodeStoredTerminalLayout(disk.getItem(), scope);
  assert.equal(merged.length, 3);
  assert.equal(merged[0].ratio, .72);
  // Window A knows a was closed, but does not know window B's new panes.
  assert.deepEqual(await save(groups => removeTerminalPanes(groups, new Set([a]))), { ok: true });
  assert.deepEqual(decodeStoredTerminalLayout(disk.getItem(), scope), merged.slice(1));
});

test("ordinary layout transactions never replace unreadable or unsupported stored data", async () => {
  const disk = memory(JSON.stringify({ version: 2, scope, groups: [] }));
  const original = disk.getItem();
  const options = {
    key: "terminal-layout", scope, decode: decodeStoredTerminalLayout, encode: encodeStoredTerminalLayout,
    lock: (_key, operation) => Promise.resolve(operation()),
    transform: groups => splitTerminal(groups, "terminal:a", "terminal:b", "right", "new"),
  };
  assert.deepEqual(await transactPreference({ ...options, storage: () => disk }), { error: "storage" });
  assert.equal(disk.getItem(), original);
  assert.deepEqual(await transactPreference({
    ...options,
    storage: () => ({ getItem() { throw Error("unavailable"); }, setItem() { assert.fail("unexpected write"); } }),
  }), { error: "storage" });
});

test("no supported origin lock means a safe error, never an unlocked write", async () => {
  const disk = memory(null);
  const result = await transaction(disk, (key, operation) => withPreferenceLock(key, operation, { locks: null, indexedDB: null }),
    groups => splitTerminal(groups, "terminal:a", "terminal:b", "right", "none"));
  assert.deepEqual(result, { error: "storage" });
  assert.equal(disk.getItem(), null);
});

test("IndexedDB fallback serializes layout transactions across windows", async () => {
  let queue = Promise.resolve(), opened = 0, closed = 0;
  const indexedDB = {
    open(name, version) {
      assert.equal(name, "cage-preference-locks");
      assert.equal(version, 1);
      const request = {
        result: {
          objectStoreNames: { contains: () => true }, close() { closed++; },
          transaction(store, mode) {
            assert.equal(store, "mutex");
            assert.equal(mode, "readwrite");
            const tx = {
              objectStore() {
                return {
                  get() {
                    const read = {};
                    queue = queue.then(() => { read.onsuccess(); tx.oncomplete(); });
                    return read;
                  },
                };
              },
            };
            return tx;
          },
        },
      };
      opened++;
      queueMicrotask(() => request.onsuccess());
      return request;
    },
  };
  const disk = memory(null);
  const lock = (key, operation) => withPreferenceLock(key, operation, { locks: null, indexedDB });
  assert.deepEqual(await Promise.all([
    transaction(disk, lock, groups => splitTerminal(groups, "terminal:a", "terminal:b", "right", "one")),
    transaction(disk, lock, groups => splitTerminal(groups, "terminal:c", "terminal:d", "bottom", "two")),
  ]), [{ ok: true }, { ok: true }]);
  assert.equal(decodeStoredTerminalLayout(disk.getItem(), scope).length, 2);
  assert.equal(opened, 2);
  assert.equal(closed, 2);
});
