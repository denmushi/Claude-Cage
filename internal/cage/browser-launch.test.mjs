import assert from "node:assert/strict";
import { chmod, mkdir, mkdtemp, realpath, rm, symlink, writeFile } from "node:fs/promises";
import { execFileSync } from "node:child_process";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { browserLauncher, defaultBrowserExecutable, resolveBrowserExecutable } from "./browser-launch.mjs";

test("browser override uses an administrator-owned file and falls back for invalid input", {
  skip: process.platform === "win32",
}, async (t) => {
  const directory = await realpath(await mkdtemp(join(tmpdir(), "browser-launch-")));
  t.after(() => rm(directory, { recursive: true, force: true }));
  const file = join(directory, "browser-executable");
  const executable = join(directory, "chrome");
  await writeFile(executable, "#!/bin/sh\nexit 0\n", { mode: 0o700 });
  const warnings = [];
  const options = { file, root: directory, owner: process.getuid(), warn: (warning) => warnings.push(warning) };

  assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable);
  assert.equal(warnings.length, 0);
  await writeFile(file, executable + "\n", { mode: 0o600 });
  assert.equal(resolveBrowserExecutable(options), await realpath(executable));
  assert.equal(resolveBrowserExecutable({ ...options, owner: options.owner + 1 }), defaultBrowserExecutable);

  await chmod(file, 0o666);
  assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable);
  await chmod(file, 0o600);
  const linkedConfig = join(directory, "linked-config");
  await symlink(file, linkedConfig);
  assert.equal(resolveBrowserExecutable({ ...options, file: linkedConfig }), defaultBrowserExecutable);

  for (const content of ["chrome", executable + "\n" + executable, join(directory, "missing")]) {
    await writeFile(file, content);
    assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable);
  }
  await writeFile(file, executable);
  await chmod(executable, 0o600);
  assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable);
  assert.equal(warnings.length, 7);
  assert.ok(warnings.every((warning) => !warning.includes(directory)));
});

test("a writable binary, replaceable directory or special configuration cannot select a browser", {
  skip: process.platform === "win32",
}, async t => {
  const root = await realpath(await mkdtemp(join(tmpdir(), "browser-trust-")));
  t.after(() => rm(root, { recursive: true, force: true }));
  const config = join(root, "etc");
  const bin = join(root, "opt");
  await mkdir(config, { mode: 0o755 });
  await mkdir(bin, { mode: 0o755 });
  const file = join(config, "browser-executable");
  const executable = join(bin, "chrome");
  const options = { file, root, owner: process.getuid(), warn: () => {} };
  await writeFile(executable, "#!/bin/sh\nexit 0\n", { mode: 0o755 });
  await writeFile(file, executable + "\r\n", { mode: 0o644 });
  assert.equal(resolveBrowserExecutable(options), executable);
  for (const path of [executable, bin, config]) {
    await chmod(path, 0o775);
    assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable, path);
    await chmod(path, 0o755);
  }
  const link = join(bin, "current");
  await symlink(executable, link);
  await writeFile(file, link);
  assert.equal(resolveBrowserExecutable(options), executable);
  const start = browserLauncher(() => resolveBrowserExecutable(options));
  assert.equal(await start(binary => binary), executable);
  await chmod(executable, 0o775);
  assert.equal(await start(binary => binary), defaultBrowserExecutable);
  await chmod(executable, 0o755);
  assert.equal(await start(binary => binary), defaultBrowserExecutable);
  for (const bytes of [executable + "\n\n", executable + "\0", Buffer.from([0xff]), "/".repeat(4097)]) {
    await writeFile(file, bytes);
    assert.equal(resolveBrowserExecutable(options), defaultBrowserExecutable);
  }
  await rm(file);
  execFileSync("mkfifo", [file]);
  // A blocking read would otherwise hang the entire test runner.
  const result = execFileSync(process.execPath, ["--input-type=module", "-e",
    `import { resolveBrowserExecutable } from "${new URL("./browser-launch.mjs", import.meta.url)}";
     console.log(resolveBrowserExecutable({ ...${JSON.stringify(options)}, warn: () => {} }));`],
    { timeout: 3000, encoding: "utf8" });
  assert.equal(result.trim(), defaultBrowserExecutable);
});

test("a failed launch retries the default once, and later sessions reuse the working selection", async () => {
  const attempted = [];
  const open = browserLauncher(() => "/opt/custom", () => {});
  const start = async binary => {
    attempted.push(binary);
    if (binary !== defaultBrowserExecutable) throw new Error("handshake failed");
    return "connected";
  };
  assert.equal(await open(start), "connected");
  assert.equal(await open(start), "connected");
  assert.deepEqual(attempted, ["/opt/custom", defaultBrowserExecutable, defaultBrowserExecutable]);
  attempted.length = 0;
  await assert.rejects(open(async binary => { attempted.push(binary); throw new Error("default failed"); }), /default failed/);
  assert.deepEqual(attempted, [defaultBrowserExecutable]);
});

test("cancelling an in-flight launch does not start another browser", async () => {
  const controller = new AbortController();
  const attempts = [];
  const open = browserLauncher(() => "/opt/custom", () => {});
  await assert.rejects(open(async binary => {
    attempts.push(binary);
    controller.abort();
    throw new Error("cancelled");
  }, controller.signal));
  assert.deepEqual(attempts, ["/opt/custom"]);
});
