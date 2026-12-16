import assert from "node:assert/strict";
import { execFile, spawnSync } from "node:child_process";
import { createServer } from "node:https";
import { promisify } from "node:util";
import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { chmod, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath, pathToFileURL } from "node:url";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const runtimeScript = path.join(repoRoot, "scripts", "build-intel-macos-runtime.sh");
const windowsDepsPath = path.join(repoRoot, "packaging", "windows", "dependencies.json");
const bashPath = process.platform === "darwin" ? "/bin/bash" : "bash";

async function readScriptWheels() {
  const res = spawnSync(
    bashPath,
    [
      "-c",
      `set -euo pipefail; source ${JSON.stringify(runtimeScript)}; printf '%s\\n' "\${QEMU_PYTHON_WHEELS[@]}"`,
    ],
    { encoding: "utf8" },
  );
  assert.equal(res.status, 0, res.stderr);
  return res.stdout
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => {
      const [file, url, hash] = line.split("|");
      return { file, url, hash };
    });
}

test(
  "pinned QEMU Python wheels stay in sync with packaging/windows/dependencies.json",
  { skip: process.platform === "win32" },
  async () => {
    const windowsDeps = JSON.parse(await readFile(windowsDepsPath, "utf8"));
    const expected = windowsDeps.qemuPythonWheels.map(({ file, url, hash }) => ({
      file,
      url,
      hash,
    }));
    const actual = await readScriptWheels();
    assert.deepEqual(actual, expected);
  },
);

test(
  "prepare_qemu_python_wheels uses verified cached wheels offline and encodes spaces as a file URI",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-intel-wheels space-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binDir = path.join(root, "bin");
    const wheelDir = path.join(root, "python wheels");
    await mkdir(binDir, { recursive: true });
    await mkdir(wheelDir, { recursive: true });

    const payload = Buffer.from("fake-verified-wheel");
    const digest = createHash("sha256").update(payload).digest("hex");
    await writeFile(path.join(wheelDir, "pip-test.whl"), payload);

    const curlPath = path.join(binDir, "curl");
    await writeFile(curlPath, "#!/bin/sh\necho 'UNEXPECTED_CURL' >&2\nexit 99\n");
    await chmod(curlPath, 0o755);

    const command = [
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `QEMU_PYTHON_WHEELS=(${JSON.stringify(`pip-test.whl|https://files.pythonhosted.org/pip-test.whl|${digest}`)})`,
      `prepare_qemu_python_wheels python3 ${JSON.stringify(wheelDir)}`,
      'printf "PIP_NO_INDEX=%s\\nPIP_DISABLE_PIP_VERSION_CHECK=%s\\nPIP_FIND_LINKS=%s\\n" "$PIP_NO_INDEX" "$PIP_DISABLE_PIP_VERSION_CHECK" "$PIP_FIND_LINKS"',
    ].join("\n");
    const env = { ...process.env, PATH: `${binDir}:${process.env.PATH || "/usr/bin:/bin"}` };
    delete env.PIP_NO_INDEX;
    delete env.PIP_FIND_LINKS;
    const res = spawnSync(bashPath, ["-c", command], { env, encoding: "utf8" });
    assert.equal(res.status, 0, res.stderr);
    assert.match(res.stdout, /^PIP_NO_INDEX=1$/m);
    assert.match(res.stdout, /^PIP_DISABLE_PIP_VERSION_CHECK=1$/m);
    const expectedUri = pathToFileURL(await fsRealpath(wheelDir)).href;
    assert.match(res.stdout, new RegExp(`^PIP_FIND_LINKS=${expectedUri.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}$`, "m"));
    assert.doesNotMatch(res.stdout, / /);
  },
);

async function fsRealpath(target) {
  const { realpath } = await import("node:fs/promises");
  return realpath(target);
}

test(
  "prepare_qemu_python_wheels respects explicit PIP_FIND_LINKS without contacting PyPI",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-intel-findlinks-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binDir = path.join(root, "bin");
    const wheelDir = path.join(root, "python-wheels");
    await mkdir(binDir, { recursive: true });
    const curlPath = path.join(binDir, "curl");
    await writeFile(curlPath, "#!/bin/sh\necho 'UNEXPECTED_CURL' >&2\nexit 99\n");
    await chmod(curlPath, 0o755);

    const command = [
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `prepare_qemu_python_wheels python3 ${JSON.stringify(wheelDir)}`,
      'printf "PIP_NO_INDEX=%s\\nPIP_FIND_LINKS=%s\\n" "$PIP_NO_INDEX" "$PIP_FIND_LINKS"',
    ].join("\n");
    const env = {
      ...process.env,
      PATH: `${binDir}:${process.env.PATH || "/usr/bin:/bin"}`,
      PIP_FIND_LINKS: "/custom/offline/wheels",
    };
    delete env.PIP_NO_INDEX;
    const res = spawnSync(bashPath, ["-c", command], { env, encoding: "utf8" });
    assert.equal(res.status, 0, res.stderr);
    assert.match(res.stdout, /^PIP_NO_INDEX=1$/m);
    assert.match(res.stdout, /^PIP_FIND_LINKS=\/custom\/offline\/wheels$/m);
  },
);

test(
  "prepare_qemu_python_wheels skips downloads when PIP_NO_INDEX=1 and python already provides pip, wheel, and qemu.qmp (#779)",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-intel-preinstalled-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binDir = path.join(root, "bin");
    const siteDir = path.join(root, "site");
    const wheelDir = path.join(root, "python-wheels");
    await mkdir(binDir, { recursive: true });
    await mkdir(path.join(siteDir, "pip"), { recursive: true });
    await mkdir(path.join(siteDir, "wheel"), { recursive: true });
    await mkdir(path.join(siteDir, "qemu", "qmp"), { recursive: true });
    await writeFile(path.join(siteDir, "pip", "__init__.py"), "");
    await writeFile(path.join(siteDir, "wheel", "__init__.py"), "");
    await writeFile(path.join(siteDir, "qemu", "__init__.py"), "");
    await writeFile(path.join(siteDir, "qemu", "qmp", "__init__.py"), "");

    const curlPath = path.join(binDir, "curl");
    await writeFile(curlPath, "#!/bin/sh\necho 'UNEXPECTED_CURL' >&2\nexit 99\n");
    await chmod(curlPath, 0o755);

    const command = [
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `prepare_qemu_python_wheels python3 ${JSON.stringify(wheelDir)}`,
      'printf "PIP_NO_INDEX=%s\\nPIP_FIND_LINKS=%s\\n" "$PIP_NO_INDEX" "${PIP_FIND_LINKS:-}"',
    ].join("\n");
    const env = {
      ...process.env,
      PATH: `${binDir}:${process.env.PATH || "/usr/bin:/bin"}`,
      PYTHONPATH: siteDir,
      PIP_NO_INDEX: "1",
    };
    delete env.PIP_FIND_LINKS;
    const res = spawnSync(bashPath, ["-c", command], { env, encoding: "utf8" });
    assert.equal(res.status, 0, res.stderr);
    assert.match(res.stdout, /^PIP_NO_INDEX=1$/m);
    assert.match(res.stdout, /^PIP_FIND_LINKS=$/m);
  },
);

test(
  "prepare_qemu_python_wheels reports actionable offline guidance when wheel download fails",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-intel-fail-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binDir = path.join(root, "bin");
    const wheelDir = path.join(root, "python-wheels");
    await mkdir(binDir, { recursive: true });

    const curlPath = path.join(binDir, "curl");
    await writeFile(curlPath, "#!/bin/sh\necho 'curl: TLS handshake failed' >&2\nexit 35\n");
    await chmod(curlPath, 0o755);

    const command = [
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `prepare_qemu_python_wheels python3 ${JSON.stringify(wheelDir)}`,
    ].join("\n");
    const env = { ...process.env, PATH: `${binDir}:${process.env.PATH || "/usr/bin:/bin"}` };
    delete env.PIP_NO_INDEX;
    delete env.PIP_FIND_LINKS;
    const res = spawnSync(bashPath, ["-c", command], { env, encoding: "utf8" });
    assert.equal(res.status, 1);
    assert.match(res.stderr, /Failed to fetch QEMU Python build wheel/);
    assert.match(res.stderr, /docs\/intel-macos-development\.md/);
  },
);

test(
  "download_to rejects corrupted wheels and cleans up .partial files",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-intel-badhash-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const binDir = path.join(root, "bin");
    const wheelDir = path.join(root, "python-wheels");
    await mkdir(binDir, { recursive: true });
    await mkdir(wheelDir, { recursive: true });

    const expectedHash = createHash("sha256").update("expected-bytes").digest("hex");
    await writeFile(path.join(wheelDir, "pip-test.whl"), "stale-bad-bytes");

    const curlPath = path.join(binDir, "curl");
    await writeFile(
      curlPath,
      '#!/bin/sh\nout=""\nwhile [ $# -gt 0 ]; do\n  if [ "$1" = "-o" ]; then out="$2"; shift 2; else shift; fi\ndone\nprintf "wrong-downloaded-bytes" > "$out"\n',
    );
    await chmod(curlPath, 0o755);

    const command = [
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `QEMU_PYTHON_WHEELS=(${JSON.stringify(`pip-test.whl|https://files.pythonhosted.org/pip-test.whl|${expectedHash}`)})`,
      `prepare_qemu_python_wheels python3 ${JSON.stringify(wheelDir)}`,
    ].join("\n");
    const env = { ...process.env, PATH: `${binDir}:${process.env.PATH || "/usr/bin:/bin"}` };
    delete env.PIP_NO_INDEX;
    delete env.PIP_FIND_LINKS;
    const res = spawnSync(bashPath, ["-c", command], { env, encoding: "utf8" });
    assert.equal(res.status, 1);
    assert.match(res.stderr, /Failed to fetch QEMU Python build wheel pip-test\.whl/);
    const { readdir } = await import("node:fs/promises");
    const files = await readdir(wheelDir);
    assert.deepEqual(files, ["pip-test.whl"], "checksum failure must remove the temporary download");
    assert.equal(await readFile(path.join(wheelDir, "pip-test.whl"), "utf8"), "stale-bad-bytes");
  },
);

test("concurrent source downloads retry a transient response and publish independently",
  { skip: process.platform === "win32" || !hasTool("openssl") || !hasTool("curl"), timeout: 15000 },
  async (t) => {
    const dir = await mkdtemp(path.join(os.tmpdir(), "cage-intel-source-"));
    t.after(() => rm(dir, { recursive: true, force: true }));
    const file = path.join(dir, "source.tar.xz");
    const cert = path.join(dir, "cert.pem");
    const key = path.join(dir, "key.pem");
    const config = path.join(dir, "openssl.ini");
    await writeFile(config, "[req]\nprompt=no\ndistinguished_name=dn\nx509_extensions=tls\n[dn]\nCN=localhost\n[tls]\nsubjectAltName=IP:127.0.0.1\n");
    const run = promisify(execFile);
    await run("openssl", ["req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1",
      "-config", config, "-keyout", key, "-out", cert]);
    const payload = Buffer.from("verified source fixture");
    await writeFile(file, "old cache entry");
    let requests = 0;
    const observed = [];
    const ready = [];
    const server = createServer({ key: await readFile(key), cert: await readFile(cert) }, (_request, response) => {
      observed.push(readFileSync(file, "utf8"));
      if (++requests === 1) {
        response.writeHead(503).end();
        return;
      }
      ready.push(response);
      if (ready.length === 2) for (const pending of ready) pending.end(payload);
    });
    await new Promise(resolve => server.listen(0, "127.0.0.1", resolve));
    t.after(() => new Promise(resolve => {
      server.close(resolve);
      server.closeAllConnections();
    }));
    const download = () => run(bashPath, ["-c", 'source "$1"; download_to "$2" source.tar.xz "$3" "$4"', "download",
      runtimeScript, dir, `https://127.0.0.1:${server.address().port}/source`, createHash("sha256").update(payload).digest("hex")],
      { timeout: 10000, env: { ...process.env, CURL_CA_BUNDLE: cert, NO_PROXY: "127.0.0.1", no_proxy: "127.0.0.1" } });
    await Promise.all([download(), download()]);
    assert.deepEqual(observed, ["old cache entry", "old cache entry", "old cache entry"]);
    assert.deepEqual(await readFile(file), payload);
  },
);

// Issue #1423: the Intel Mac QEMU carries patches/qemu-intel-macos.
const intelPatchDir = path.join(repoRoot, "patches", "qemu-intel-macos");
const lifecycleDriver = path.join(repoRoot, "scripts", "test-intel-hvf-mapping.sh");
const pinnedQemuDigest = "5a8289c7940dc77d3873c81a6c29ba3afe1446fc9d36e77fa1658cdbecb84b22";

function hasTool(command, args = ["--version"]) {
  const res = spawnSync(command, args, { encoding: "utf8" });
  return !res.error;
}

const cc = (process.env.CC || "cc").split(/\s+/).filter(Boolean);

function runBash(script, options = {}) {
  return spawnSync(bashPath, ["-c", script], { encoding: "utf8", ...options });
}

// The pinned archive or a QEMU tree: CAGE_QEMU_SOURCE, else a tree the build
// prepared with the current patches, else the upstream reference files.
function qemuSourceForDriver() {
  if (process.env.CAGE_QEMU_SOURCE) return process.env.CAGE_QEMU_SOURCE;
  const prepared = path.join(repoRoot, "_output", "intel-runtime", "source", "qemu-11.1.3");
  const stamp = path.join(prepared, ".cage-qemu-patches");
  if (process.platform !== "win32" && existsSync(stamp)) {
    const res = runBash(`set -euo pipefail\nsource ${JSON.stringify(runtimeScript)}\nqemu_source_identity ${pinnedQemuDigest} ${JSON.stringify(intelPatchDir)}`);
    if (res.status === 0 && readFileSync(stamp, "utf8") === res.stdout) return prepared;
  }
  const reference = path.join(repoRoot, "_output", "upstream");
  if (["include/system/memory.h", "system/memory.c", "accel/hvf/hvf-all.c"].every((file) => existsSync(path.join(reference, file)))) {
    return reference;
  }
  return null;
}

test(
  "test-intel-hvf-mapping.sh patches QEMU 11.1.3 and runs the lifecycle regression",
  {
    skip: (process.platform === "win32" || !qemuSourceForDriver() || !hasTool("patch") || !hasTool(cc[0])) &&
      "set CAGE_QEMU_SOURCE to qemu-11.1.3.tar.xz or a QEMU tree; needs patch and a C compiler",
  },
  () => {
    const res = spawnSync(bashPath, [lifecycleDriver, qemuSourceForDriver()], { encoding: "utf8" });
    assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
    assert.match(res.stdout, /^HVF mapping lifecycle: \d+ checks passed$/m);
  },
);

test(
  "prepare_qemu_source patches a fresh tree once, reuses it, and replaces trees from other patch sets",
  { skip: (process.platform === "win32" || !hasTool("patch") || !hasTool("tar")) && "needs patch and tar" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-qemu-source-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const fixture = path.join(root, "fixture", "qemu-11.1.3");
    await mkdir(fixture, { recursive: true });
    await writeFile(path.join(fixture, "hello.txt"), "hello\n");
    const archive = path.join(root, "qemu-11.1.3.tar");
    const tar = spawnSync("tar", ["-cf", archive, "-C", path.dirname(fixture), "qemu-11.1.3"], { encoding: "utf8" });
    assert.equal(tar.status, 0, tar.stderr);
    const archiveDigest = createHash("sha256").update(await readFile(archive)).digest("hex");
    const one = path.join(root, "patches-one");
    const two = path.join(root, "patches-two");
    const broken = path.join(root, "patches-broken");
    const empty = path.join(root, "patches-empty");
    for (const dir of [one, two, broken, empty]) await mkdir(dir, { recursive: true });
    const first = "--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-hello\n+hello patched\n";
    const second = "--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-hello patched\n+hello patched twice\n";
    await writeFile(path.join(one, "0001-first.patch"), first);
    await writeFile(path.join(two, "0001-first.patch"), first);
    await writeFile(path.join(two, "0002-second.patch"), second);
    await writeFile(path.join(broken, "0001-broken.patch"), "--- a/hello.txt\n+++ b/hello.txt\n@@ -1 +1 @@\n-goodbye\n+hello patched\n");
    const parent = path.join(root, "cache", "source");
    const tree = path.join(parent, "qemu-11.1.3");
    const prepare = (patchDir) => runBash([
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `prepare_qemu_source ${JSON.stringify(archive)} ${JSON.stringify(parent)} qemu-11.1.3 ${JSON.stringify(patchDir)}`,
    ].join("\n"));
    const sha = (text) => createHash("sha256").update(text).digest("hex");

    let res = prepare(one);
    assert.equal(res.status, 0, res.stderr);
    assert.equal(await readFile(path.join(tree, "hello.txt"), "utf8"), "hello patched\n");
    assert.equal(await readFile(path.join(tree, ".cage-qemu-patches"), "utf8"),
      `source ${archiveDigest}\npatch ${sha(first)} 0001-first.patch\n`);

    // A repeated build reuses the tree as is; patching it again would fail.
    await writeFile(path.join(tree, "build-marker"), "");
    res = prepare(one);
    assert.equal(res.status, 0, res.stderr);
    assert.ok(existsSync(path.join(tree, "build-marker")));

    // An unpatched tree left by an earlier build is replaced, not patched in place.
    await rm(tree, { recursive: true });
    await mkdir(tree, { recursive: true });
    await writeFile(path.join(tree, "hello.txt"), "hello\n");
    await writeFile(path.join(tree, "build-marker"), "");
    res = prepare(one);
    assert.equal(res.status, 0, res.stderr);
    assert.ok(!existsSync(path.join(tree, "build-marker")));
    assert.equal(await readFile(path.join(tree, "hello.txt"), "utf8"), "hello patched\n");

    // A changed patch set gives a fresh tree with every patch applied in order.
    res = prepare(two);
    assert.equal(res.status, 0, res.stderr);
    assert.equal(await readFile(path.join(tree, "hello.txt"), "utf8"), "hello patched twice\n");
    assert.match(await readFile(path.join(tree, ".cage-qemu-patches"), "utf8"), /0001-first\.patch\npatch [0-9a-f]{64} 0002-second\.patch\n$/);

    // A patch that does not apply fails without touching the prepared tree.
    res = prepare(broken);
    assert.notEqual(res.status, 0);
    assert.match(res.stderr, /Failed to apply .*0001-broken\.patch/);
    assert.equal(await readFile(path.join(tree, "hello.txt"), "utf8"), "hello patched twice\n");
    assert.deepEqual((await readdir(parent)).sort(), ["qemu-11.1.3"]);

    res = prepare(empty);
    assert.notEqual(res.status, 0);
    assert.match(res.stderr, /No QEMU patches in/);
  },
);

// Issue #1673: PCRE2 is static inside the private GLib; no shared libpcre2
// from an older cache may survive into GLib's or QEMU's link.
test(
  "reset_stale_pcre2 keeps a current static PCRE2 and discards shared or unstamped installs with everything linked to them",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-pcre2 cache-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const cache = path.join(root, "intel-runtime");
    const lib = path.join(cache, "dependencies", "lib");
    const dependants = ["pcre-build", "glib-build", "build", "prefix"];
    const identity = runBash(`set -euo pipefail\nsource ${JSON.stringify(runtimeScript)}\npcre2_build_identity`);
    assert.equal(identity.status, 0, identity.stderr);
    assert.match(identity.stdout, /^pcre2-10\.47 .*--disable-shared --enable-static/);
    assert.doesNotMatch(identity.stdout, /--enable-shared/);
    const populate = async ({ stamp = identity.stdout, archive = true, dylib = false } = {}) => {
      await rm(cache, { recursive: true, force: true });
      await mkdir(lib, { recursive: true });
      for (const dir of dependants) {
        await mkdir(path.join(cache, dir), { recursive: true });
        await writeFile(path.join(cache, dir, "marker"), "");
      }
      await mkdir(path.join(cache, "downloads"), { recursive: true });
      await mkdir(path.join(cache, "source"), { recursive: true });
      await writeFile(path.join(lib, "libglib-2.0.0.dylib"), "");
      if (stamp !== null) await writeFile(path.join(cache, "dependencies", ".cage-pcre2"), stamp);
      if (archive) await writeFile(path.join(lib, "libpcre2-8.a"), "");
      if (dylib) await writeFile(path.join(lib, "libpcre2-8.0.dylib"), "");
    };
    const reset = () => runBash([
      "set -euo pipefail",
      `source ${JSON.stringify(runtimeScript)}`,
      `reset_stale_pcre2 ${JSON.stringify(cache)} "$(pcre2_build_identity)"`,
    ].join("\n"));
    const kept = () => existsSync(path.join(lib, "libglib-2.0.0.dylib")) &&
      dependants.every((dir) => existsSync(path.join(cache, dir, "marker")));
    const discarded = () => !existsSync(path.join(cache, "dependencies")) &&
      dependants.every((dir) => !existsSync(path.join(cache, dir)));

    await populate();
    let res = reset();
    assert.equal(res.status, 0, res.stderr);
    assert.ok(kept(), "a current static PCRE2 keeps the incremental build");

    for (const [label, state] of [
      ["an older shared+static cache without a stamp", { stamp: null, dylib: true }],
      ["a stamped prefix that still holds a shared libpcre2", { dylib: true }],
      ["another PCRE2 configuration", { stamp: "pcre2-10.47 --enable-shared --enable-static\n" }],
      ["an interrupted build without the archive", { archive: false }],
    ]) {
      await populate(state);
      res = reset();
      assert.equal(res.status, 0, res.stderr);
      assert.ok(discarded(), `${label} must be rebuilt with GLib and QEMU`);
      assert.ok(existsSync(path.join(cache, "downloads")) && existsSync(path.join(cache, "source")),
        "verified downloads and prepared sources are reused");
    }
  },
);

test(
  "pin_static_pcre2_pkgconfig makes GLib link the PCRE2 archive itself",
  { skip: process.platform === "win32" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-pcre2-pc-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const pc = path.join(root, "libpcre2-8.pc");
    const pin = () => runBash(`set -euo pipefail\nsource ${JSON.stringify(runtimeScript)}\npin_static_pcre2_pkgconfig ${JSON.stringify(pc)}`);
    await writeFile(pc, "prefix=/x\nlibdir=${prefix}/lib\nName: libpcre2-8\nVersion: 10.47\nLibs: -L${libdir} -lpcre2-8\nLibs.private: \nCflags: -I${includedir} -DPCRE2_STATIC\n");
    let res = pin();
    assert.equal(res.status, 0, res.stderr);
    const text = await readFile(pc, "utf8");
    assert.match(text, /^Libs: \$\{libdir\}\/libpcre2-8\.a$/m);
    assert.doesNotMatch(text, /-lpcre2-8/);
    assert.match(text, /^Cflags: -I\$\{includedir\} -DPCRE2_STATIC$/m);
    assert.deepEqual(await readdir(root), ["libpcre2-8.pc"]);

    await writeFile(pc, "Name: libpcre2-8\n");
    res = pin();
    assert.notEqual(res.status, 0);
    assert.match(res.stderr, /No Libs line to pin/);
    assert.equal(await readFile(pc, "utf8"), "Name: libpcre2-8\n");
    assert.deepEqual(await readdir(root), ["libpcre2-8.pc"]);
  },
);

const hasPython311 = process.platform !== "win32" &&
  spawnSync("python3", ["-c", "import sys; sys.exit(sys.version_info < (3, 11))"]).status === 0;

function runtimeChecks(code, args, options = {}) {
  return spawnSync("python3", ["-I", "-c",
    `import sys; sys.path.insert(0, sys.argv[1]); import intel_runtime_checks as c\n${code}`,
    path.join(repoRoot, "scripts"), ...args], { encoding: "utf8", ...options });
}

test(
  "packaging refuses a bundled libpcre2, a host GLib and install names outside the runtime",
  { skip: !hasPython311 && "needs Python 3.11 or newer" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-runtime-closure-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const cache = path.join(root, "cache");
    const runtime = path.join(root, "intel-macos", "runtime");
    await mkdir(path.join(runtime, "bin"), { recursive: true });
    await mkdir(path.join(runtime, "lib"), { recursive: true });
    await writeFile(path.join(runtime, "lib", "libglib-2.0.0.dylib"), "");
    const closure = (...sources) => runtimeChecks("c.check_closure(sys.argv[3:], sys.argv[2])", [cache, ...sources]);
    const privateGlib = path.join(cache, "dependencies", "lib", "libglib-2.0.0.dylib");

    let res = closure(path.join(cache, "prefix", "bin", "qemu-img"), privateGlib,
      "/usr/local/Cellar/pixman/0.46.4/lib/libpixman-1.0.dylib");
    assert.equal(res.status, 0, res.stderr);
    res = closure(privateGlib, path.join(cache, "dependencies", "lib", "libpcre2-8.0.dylib"));
    assert.match(res.stderr, /PCRE2 must be linked statically into GLib/);
    res = closure("/usr/local/Cellar/glib/2.88.3/lib/libglib-2.0.0.dylib");
    assert.match(res.stderr, /must come from the private GLib build/);
    res = closure("/usr/local/opt/pcre2/lib/libpcre2-8.0.dylib");
    assert.match(res.stderr, /PCRE2 must be linked statically/);

    const relocated = (target, ...names) => runtimeChecks(
      "c.check_relocated(sys.argv[2], {sys.argv[3]: sys.argv[4:]})", [runtime, target, ...names]);
    const img = path.join(runtime, "bin", "qemu-img");
    const glib = path.join(runtime, "lib", "libglib-2.0.0.dylib");
    res = relocated(img, "@executable_path/../lib/libglib-2.0.0.dylib", "/usr/lib/libSystem.B.dylib",
      "/System/Library/Frameworks/CoreFoundation.framework/Versions/A/CoreFoundation");
    assert.equal(res.status, 0, res.stderr);
    res = relocated(glib, "@loader_path/libglib-2.0.0.dylib", "/usr/lib/libiconv.2.dylib");
    assert.equal(res.status, 0, res.stderr);
    for (const [target, name] of [
      [img, "/usr/local/opt/pcre2/lib/libpcre2-8.0.dylib"],
      [img, "@rpath/libglib-2.0.0.dylib"],
      [img, "@executable_path/../lib/libpcre2-8.0.dylib"],
      [img, "@loader_path/libglib-2.0.0.dylib"],
      [glib, `${path.join(cache, "dependencies", "lib")}/libpcre2-8.0.dylib`],
    ]) {
      res = relocated(target, name);
      assert.notEqual(res.status, 0, `${name} must be refused`);
      assert.match(res.stderr, /which is not a library in the runtime/);
    }
  },
);

test(
  "package-time smoke runs the bundled qemu-img as the launcher does and reports loader errors",
  { skip: !hasPython311 && "needs Python 3.11 or newer" },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-runtime smoke-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const runtime = path.join(root, "intel-macos", "runtime");
    const bin = path.join(runtime, "bin");
    const hostBin = path.join(root, "host-bin");
    await mkdir(bin, { recursive: true });
    await mkdir(hostBin, { recursive: true });
    // A DYLD_ variable from the build shell could hide a broken install name.
    const guard = 'for v in DYLD_LIBRARY_PATH DYLD_FALLBACK_LIBRARY_PATH; do eval "[ -z \\"\\${$v+x}\\" ]" || { echo "$v leaked" >&2; exit 3; }; done\n';
    const tool = async (dir, name, body) => {
      await writeFile(path.join(dir, name), `#!/bin/sh\n${guard}${body}`);
      await chmod(path.join(dir, name), 0o755);
    };
    await tool(bin, "qemu-system-x86_64", 'echo "QEMU emulator version 11.1.3"\n');
    // A host qemu-img that works must not stand in for the bundled one.
    await tool(hostBin, "qemu-img", 'echo "qemu-img version 11.1.3"\n');
    // Harmless for python3 itself: an empty directory and the default fallback.
    const emptyLib = path.join(root, "empty-lib");
    await mkdir(emptyLib);
    const env = {
      ...process.env,
      PATH: `${hostBin}:${process.env.PATH || "/usr/bin:/bin"}`,
      DYLD_LIBRARY_PATH: emptyLib,
      DYLD_FALLBACK_LIBRARY_PATH: "/usr/local/lib:/usr/lib",
    };
    const smoke = () => runtimeChecks("c.smoke_test(sys.argv[2])", [runtime], { env });

    let res = smoke();
    assert.notEqual(res.status, 0);
    assert.match(res.stderr, /qemu-img on the launcher PATH is .*, not the bundled/);

    await tool(bin, "qemu-img", 'echo "qemu-img version 11.1.3 (cage)"\necho "Copyright (c) 2003-2026 Fabrice Bellard and the QEMU Project developers"\n');
    res = smoke();
    assert.equal(res.status, 0, res.stderr);

    await tool(bin, "qemu-img",
      'echo "dyld[4242]: Symbol not found: __pcre2_default_compile_context_8" >&2\n' +
      'echo "  Referenced from: <UUID> qemu-img" >&2\nexit 134\n');
    res = smoke();
    assert.notEqual(res.status, 0);
    assert.match(res.stderr, /Bundled qemu-img --version failed \(exit 134\)/);
    assert.match(res.stderr, /Symbol not found: __pcre2_default_compile_context_8/);

    await tool(bin, "qemu-img", 'echo "qemu-img version 10.0.0"\n');
    res = smoke();
    assert.match(res.stderr, /Bundled qemu-img --version failed \(exit 0\)/);
  },
);

test(
  "packaging refuses a runtime built with other patches than the ones shipped as source",
  {
    skip: (process.platform === "win32" || spawnSync("python3", ["-c", "import sys; sys.exit(sys.version_info < (3, 11))"]).status !== 0) &&
      "needs Python 3.11 or newer",
  },
  async (t) => {
    const root = await mkdtemp(path.join(os.tmpdir(), "cage-qemu-package-"));
    t.after(() => rm(root, { recursive: true, force: true }));
    const cache = path.join(root, "cache");
    const patchDir = path.join(root, "patches");
    await mkdir(path.join(cache, "source", "qemu-11.1.3"), { recursive: true });
    await mkdir(path.join(cache, "build"), { recursive: true });
    await mkdir(patchDir, { recursive: true });
    await writeFile(path.join(patchDir, "0001-fix.patch"), "fix\n");
    const identity = (digest) => {
      const res = runBash(`set -euo pipefail\nsource ${JSON.stringify(runtimeScript)}\nqemu_source_identity ${digest} ${JSON.stringify(patchDir)}`);
      assert.equal(res.status, 0, res.stderr);
      return res.stdout;
    };
    const stamp = async (sourceText, buildText = sourceText) => {
      await writeFile(path.join(cache, "source", "qemu-11.1.3", ".cage-qemu-patches"), sourceText);
      await writeFile(path.join(cache, "build", ".cage-qemu-patches"), buildText);
    };
    const check = () => spawnSync("python3", ["-I", "-c",
      "import sys; sys.path.insert(0, sys.argv[1]); from intel_qemu_patches import built_patches; print(*[p.name for p in built_patches(sys.argv[2], sys.argv[3], sys.argv[4])])",
      path.join(repoRoot, "scripts"), cache, pinnedQemuDigest, patchDir], { encoding: "utf8", cwd: root });

    // The shell stamp and the packaging check agree on the format.
    await stamp(identity(pinnedQemuDigest));
    let res = check();
    assert.equal(res.status, 0, res.stderr);
    assert.equal(res.stdout.trim(), "0001-fix.patch");

    await stamp(identity(pinnedQemuDigest), identity("0".repeat(64)));
    assert.match(check().stderr, /not built from the prepared source tree/);
    await stamp(identity("0".repeat(64)));
    assert.match(check().stderr, /not prepared from the pinned archive/);
    await stamp(identity(pinnedQemuDigest));
    await writeFile(path.join(patchDir, "0001-fix.patch"), "changed fix\n");
    assert.match(check().stderr, /other patches than the ones shipped/);
    await stamp(identity(pinnedQemuDigest));
    assert.equal(check().status, 0);
    // A patch added after the build is not in the binaries.
    await writeFile(path.join(patchDir, "0002-extra.patch"), "extra\n");
    assert.match(check().stderr, /other patches than the ones shipped/);
    await rm(path.join(cache, "build", ".cage-qemu-patches"));
    assert.match(check().stderr, /not prepared by build-intel-macos-runtime\.sh/);
  },
);

test("GNU source mirrors can time out without losing license sources or accepting a bad hash", { skip: process.platform === "win32" }, async t => {
  const dir = await mkdtemp(path.join(os.tmpdir(), "cage-gnu-source-"));
  t.after(() => rm(dir, { recursive: true, force: true }));
  const curl = path.join(dir, "curl");
  await writeFile(curl, `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    https://*) url=$1 ;;
    -o) shift; dest=$1 ;;
  esac
  shift
done
echo "$url" >> "$REQUESTS"
case "$url" in
  https://ftp.gnu.org/gnu/gettext/gettext-1.0.tar.gz) printf 'source' > "$dest" ;;
  *) printf 'partial' > "$dest"; exit 28 ;;
esac
`, { mode: 0o755 });
  const url = "https://ftpmirror.gnu.org/gnu/gettext/gettext-1.0.tar.gz";
  const requests = path.join(dir, "requests");
  const download = hash => spawnSync(bashPath, ["-c", 'source "$1"; download_to "$2" src.tar.gz "$3" "$4"', "gnu", runtimeScript, dir, url, hash], {
    encoding: "utf8", env: { ...process.env, PATH: dir + ":" + process.env.PATH, REQUESTS: requests },
  });
  const archive = path.join(dir, "src.tar.gz");
  const corrupt = download("0".repeat(64));
  assert.notEqual(corrupt.status, 0);
  assert.match(corrupt.stderr, /SHA-256 mismatch/);
  assert.equal(existsSync(archive), false);
  const verified = download(createHash("sha256").update("source").digest("hex"));
  assert.equal(verified.status, 0, verified.stderr);
  assert.equal(await readFile(archive, "utf8"), "source");
  assert.deepEqual((await readFile(requests, "utf8")).trim().split("\n"), [url, url.replace("ftpmirror.", "ftp."), url, url.replace("ftpmirror.", "ftp.")]);
});
