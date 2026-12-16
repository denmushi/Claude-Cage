import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

// With NODE_ENV=production in the host environment, npm ci omits
// devDependencies and the Vite build then cannot find vite (#1567).
test("every UI dependency install keeps devDependencies regardless of NODE_ENV (#1567)", () => {
  const files = execFileSync("git", ["ls-files", "Makefile", "scripts"], { cwd: repoRoot, encoding: "utf8" })
    .split("\n")
    .filter((file) => /(^Makefile|\.sh|\.ps1)$/.test(file));
  const installs = [];
  for (const file of files) {
    readFileSync(path.join(repoRoot, file), "utf8").split("\n").forEach((line, index) => {
      if (/^\s*#|\bprintf\b/.test(line)) return; // comments and error messages
      if (/\bnpm\b.*(?<![\w-])ui(?![\w-]).*(?<![\w-])ci(?![\w-])/.test(line)) installs.push({ where: `${file}:${index + 1}`, line });
    });
  }
  const where = installs.map((install) => install.where).sort();
  for (const expected of ["Makefile", "scripts/build-client-windows.ps1", "scripts/build-client.sh", "scripts/build-windows.ps1"]) {
    assert.ok(where.some((entry) => entry.startsWith(`${expected}:`)), `no UI npm ci found in ${expected}`);
  }
  for (const { where, line } of installs) assert.match(line, /--include=dev/, where);
});
