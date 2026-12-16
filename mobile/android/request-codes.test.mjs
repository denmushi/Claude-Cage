import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const sourceDir = join(here, "src/io/github/leexeo/cage/mobile");

function stripJava(source) {
  return source.replace(/\/\*[\s\S]*?\*\//g, "").replace(/\/\/.*$/gm, "");
}

function intConstants(source) {
  const found = [];
  const re = /static\s+final\s+int\b([^;]*);/g;
  let match;
  while ((match = re.exec(source))) {
    const body = match[1].trim();
    if (body.startsWith("[")) continue;
    for (const part of body.split(",")) {
      const item = part.trim().match(/^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(\d+)$/);
      if (!item) throw new Error(`unparsed int constant: ${part.trim()}`);
      found.push({ name: item[1], value: Number(item[2]) });
    }
  }
  return found;
}

function callArguments(source, method) {
  const calls = [];
  const token = `${method}(`;
  let from = 0;
  while (from < source.length) {
    const at = source.indexOf(token, from);
    if (at < 0) return calls;
    const open = at + method.length;
    let depth = 0;
    let end = -1;
    for (let i = open; i < source.length; i++) {
      const ch = source[i];
      if (ch === "(") depth++;
      else if (ch === ")") {
        depth--;
        if (depth === 0) {
          end = i;
          break;
        }
      }
    }
    if (end < 0) throw new Error(`unclosed ${method} call`);
    calls.push(source.slice(open + 1, end));
    from = end + 1;
  }
  return calls;
}

function lastArgument(args) {
  let depth = 0;
  let start = 0;
  for (let i = 0; i < args.length; i++) {
    const ch = args[i];
    if (ch === "(") depth++;
    else if (ch === ")") depth--;
    else if (ch === "," && depth === 0) start = i + 1;
  }
  return args.slice(start).trim();
}

// Activity results share one onActivityResult callback. Collect every code
// passed to startActivityForResult, resolving RequestCodes.NAME, a local
// constant, or a numeric literal.
export function activityResultUses(files) {
  const constants = new Map();
  for (const [file, raw] of Object.entries(files)) {
    for (const item of intConstants(stripJava(raw))) {
      const prev = constants.get(item.name);
      if (prev && prev.value !== item.value) {
        throw new Error(`${item.name} is ${prev.value} in ${prev.file} and ${item.value} in ${file}`);
      }
      if (!prev) constants.set(item.name, { value: item.value, file });
    }
  }
  const used = [];
  for (const [file, raw] of Object.entries(files)) {
    for (const args of callArguments(stripJava(raw), "startActivityForResult")) {
      const code = lastArgument(args);
      const named = code.match(/^(?:RequestCodes\.)?([A-Za-z_][A-Za-z0-9_]*)$/);
      const literal = code.match(/^(\d+)$/);
      if (named) {
        const resolved = constants.get(named[1]);
        if (!resolved) throw new Error(`${file} uses unknown activity request code ${code}`);
        used.push({ name: named[1], value: resolved.value, file, definedIn: resolved.file, expression: code });
      } else if (literal) {
        const value = Number(literal[1]);
        used.push({ name: String(value), value, file, definedIn: file, expression: code });
      } else {
        throw new Error(`${file} passes ${code} to startActivityForResult`);
      }
    }
  }
  return used;
}

export function assertUnique(uses) {
  const byValue = new Map();
  for (const item of uses) {
    const other = byValue.get(item.value);
    if (other && other.name !== item.name) {
      throw new Error(`activity request code ${item.value} is shared by ${other.name} (${other.file}) and ${item.name} (${item.file})`);
    }
    byValue.set(item.value, item);
  }
}

function readSources() {
  const files = {};
  for (const name of readdirSync(sourceDir)) {
    if (name.endsWith(".java")) files[name] = readFileSync(join(sourceDir, name), "utf8");
  }
  return files;
}

const collision = {
  "MainActivity.java": `
    private static final int PICK_INVITATION = 41;
    private static final int SCAN = 42;
    private static final int PICK_WEB_MEDIA = 43;
    void open() { startActivityForResult(intent, PICK_WEB_MEDIA); }
  `,
  "AppUpdate.java": `
    private static final int ALLOW_INSTALL = 43, INSTALL = 44;
    void open() {
      startActivityForResult(intent, INSTALL);
      startActivityForResult(settings, ALLOW_INSTALL);
    }
  `,
};

test("a file-chooser code of 43 is rejected when install permission also uses 43", () => {
  // #1608: AppUpdate.onResult runs first and returns for ALLOW_INSTALL, so the
  // WebView file chooser never receives its result.
  assert.throws(() => assertUnique(activityResultUses(collision)), /request code 43 is shared by/);
});

test("android activity request codes are unique", () => {
  const uses = activityResultUses(readSources());
  assertUnique(uses);
  const byName = new Map(uses.map(item => [item.name, item]));
  assert.equal(byName.get("PICK_WEB_MEDIA")?.value, 45);
  assert.equal(byName.get("ALLOW_INSTALL")?.value, 43);
  assert.equal(byName.get("INSTALL")?.value, 44);
  assert.notEqual(byName.get("PICK_WEB_MEDIA")?.value, byName.get("ALLOW_INSTALL")?.value);
  for (const item of uses) {
    assert.match(item.expression, /^RequestCodes\.[A-Z][A-Z0-9_]*$/);
    assert.equal(item.definedIn, "RequestCodes.java");
  }
});

test("RequestCodes checks every declared activity request code for duplicates", () => {
  const source = stripJava(readFileSync(join(sourceDir, "RequestCodes.java"), "utf8"));
  const declared = intConstants(source).map(item => item.name);
  const match = source.match(/requireUnique\(\s*new int\[\]\s*\{([^}]*)\}\s*\)/);
  assert.ok(match, "RequestCodes must reject duplicate codes from a static initializer");
  const listed = match[1].split(",").map(item => item.trim()).filter(Boolean);
  assert.deepEqual(listed.slice().sort(), declared.slice().sort());
  const values = new Map();
  for (const item of intConstants(source)) {
    assert.equal(values.has(item.value), false, `RequestCodes reuses ${item.value} for ${values.get(item.value)} and ${item.name}`);
    values.set(item.value, item.name);
  }
});

test("RequestCodes initialization rejects the old 43/43 collision", () => {
  const out = mkdtempSync(join(tmpdir(), "request-codes-"));
  try {
    execFileSync("javac", [
      "--release", "8",
      "-encoding", "UTF-8",
      "-d", out,
      join(sourceDir, "RequestCodes.java"),
      join(here, "test/io/github/leexeo/cage/mobile/RequestCodesTest.java"),
    ], { stdio: "pipe" });
    const output = execFileSync("java", ["-cp", out, "io.github.leexeo.cage.mobile.RequestCodesTest"], { encoding: "utf8" });
    assert.match(output, /^ok\n?$/);
  } finally {
    rmSync(out, { recursive: true, force: true });
  }
});
