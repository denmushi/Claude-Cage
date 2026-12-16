import { spawnSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { isMainModule } from "./is-main-module.mjs";

// Runs the proxy tests against the bundled core.
//
//   node scripts/test-proxy-core.mjs <mihomo> [--lifecycle]
//
// Cage only loads the core from beside its own executable, so the tests that
// start the real Mihomo skip under a plain `go test`. This builds the test
// binaries into a temporary folder, puts the core beside them and runs them
// there. Those tests talk to servers they start on loopback; none needs the
// internet. A test that still skips for want of the core fails the run.
//
// --lifecycle (Linux) also starts and stops the core the way Cage does on a
// user's machine, which needs a physical network interface: not a container.
// It runs the proxy package alone, so it needs no built interface.
const root = fileURLToPath(new URL("../", import.meta.url));
const suites = [
  { name: "managedproxy", pkg: "./internal/managedproxy", lifecycle: true },
  // This package embeds the built interface: run it after the interface is built.
  { name: "workbench", pkg: "./internal/workbench", run: "^TestProxyImport" },
];

export function suitesFor({ lifecycle = false } = {}) {
  return lifecycle ? suites.filter(suite => suite.lifecycle) : suites;
}

// The names of the tests that skipped because the core was not found. In
// verbose output a test's reason comes after its "=== RUN" line and before
// its "--- SKIP" line, which for a subtest is printed only when its parent ends.
export function skippedForCore(output) {
  const reasons = new Map();
  const skipped = [];
  let running;
  for (const line of output.split(/\r?\n/)) {
    const started = line.match(/^=== (?:RUN|CONT|NAME)\s+(\S+)/)?.[1];
    const result = line.match(/^\s*--- (\w+): (\S+)/);
    if (started) running = started;
    else if (result?.[1] === "SKIP" && /bundled/i.test(reasons.get(result[2]) ?? "")) skipped.push(result[2]);
    else if (!result && running && /^\s/.test(line)) reasons.set(running, `${reasons.get(running) ?? ""}${line}\n`);
  }
  return skipped;
}

function run(command, args, options) {
  const result = spawnSync(command, args, { encoding: "utf8", maxBuffer: 256 * 1024 * 1024, ...options });
  if (result.error) throw result.error;
  return result;
}

export function testProxyCore(core, { lifecycle = false, log = console.log } = {}) {
  const exe = process.platform === "win32" ? ".exe" : "";
  const folder = mkdtempSync(join(tmpdir(), "proxy-core-"));
  try {
    const beside = join(folder, `mihomo${exe}`);
    copyFileSync(core, beside);
    chmodSync(beside, 0o755);
    const env = { ...process.env, CAGE_PROXY_INTEGRATION: "1" };
    if (lifecycle) env.CAGE_LINUX_INTEGRATION = "1";
    for (const suite of suitesFor({ lifecycle })) {
      const binary = join(folder, `${suite.name}.test${exe}`);
      const build = run("go", ["test", "-c", "-o", binary, suite.pkg], { cwd: root, stdio: "inherit" });
      if (build.status !== 0) throw new Error(`Could not build the ${suite.name} tests`);
      // go test runs a package's tests from its folder; so do their fixtures.
      const args = ["-test.v", "-test.count=1", ...(suite.run ? [`-test.run=${suite.run}`] : [])];
      const result = run(binary, args, { cwd: resolve(root, suite.pkg), env });
      const output = `${result.stdout}${result.stderr}`;
      const skipped = skippedForCore(output);
      if (result.status !== 0 || skipped.length) {
        log(output);
        throw new Error(skipped.length
          ? `${suite.name}: skipped without the bundled core: ${skipped.join(", ")}`
          : `${suite.name}: tests failed against the bundled core`);
      }
      log(`${suite.name}: ${(output.match(/^\s*--- PASS:/gm) ?? []).length} passed against the bundled core`);
    }
  } finally {
    rmSync(folder, { recursive: true, force: true });
  }
}

if (isMainModule(import.meta.url)) {
  const args = process.argv.slice(2);
  const core = args.find(arg => !arg.startsWith("--"));
  const unknown = args.filter(arg => arg.startsWith("--") && arg !== "--lifecycle");
  if (!core || unknown.length) {
    console.error("Usage: node scripts/test-proxy-core.mjs <mihomo> [--lifecycle]");
    process.exit(2);
  }
  try {
    testProxyCore(resolve(core), { lifecycle: args.includes("--lifecycle") });
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
