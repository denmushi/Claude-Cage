import test from "node:test";
import { syncBuiltinESMExports } from "node:module";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { saveHomepage } from "./browser-homepage.mjs";

test("rechecking the same saved homepage leaves the file untouched", t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "cage-homepage-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, "homepage.json");
  saveHomepage(file, "https://example.test/");
  fs.utimesSync(file, 100, 100);
  saveHomepage(file, "https://example.test/");
  assert.equal(fs.statSync(file).mtimeMs, 100000);
  saveHomepage(file, "https://other.test/");
  assert.equal(JSON.parse(fs.readFileSync(file)).url, "https://other.test/");
  assert.deepEqual(fs.readdirSync(dir), ["homepage.json"]);
});

test("a full disk while writing a new homepage preserves the previous file", t => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "cage-homepage-full-"));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, "homepage.json");
  saveHomepage(file, "https://old.example/");
  const write = t.mock.method(fs, "writeFileSync", () => {
    throw Object.assign(new Error("disk full"), {code:"ENOSPC"});
  });
  syncBuiltinESMExports();
  try { assert.throws(() => saveHomepage(file, "https://new.example/"), {code:"ENOSPC"}); }
  finally { write.mock.restore(); syncBuiltinESMExports(); }
  assert.deepEqual(fs.readdirSync(dir), ["homepage.json"]);
  assert.equal(JSON.parse(fs.readFileSync(file)).url, "https://old.example/");
});
