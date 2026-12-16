import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

const script = fileURLToPath(new URL("./bundle-cloud-kit.mjs", import.meta.url));

function offlineKits(t) {
  const root = mkdtempSync(path.join(os.tmpdir(), "cage-bundle-test-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const env = { ...process.env };
  delete env.CAGE_CLOUD_KIT_ARCHES;
  const files = {};
  for (const [arch, variable] of [["amd64", "CAGE_CLOUD_KIT"], ["arm64", "CAGE_CLOUD_KIT_ARM64"]]) {
    const file = path.join(root, arch + ".tar");
    writeFileSync(file, arch + " archive");
    writeFileSync(file + ".sha256", createHash("sha256").update(readFileSync(file)).digest("hex") + "\n");
    env[variable] = files[arch] = file;
  }
  return { root, env, files };
}

test("默认构建仍只复制 amd64 包", t => {
  const { root, env, files } = offlineKits(t);
  delete env.CAGE_CLOUD_KIT_ARM64;
  const output = path.join(root, "default");
  mkdirSync(output);
  execFileSync(process.execPath, [script, output], { env });
  assert.deepEqual(readdirSync(output).sort(), ["cloud-linux-amd64.tar", "cloud-linux-amd64.tar.sha256"]);
  assert.deepEqual(readFileSync(path.join(output, "cloud-linux-amd64.tar")), readFileSync(files.amd64));
});

test("桌面双架构构建独立打包并保留两个校验值", t => {
  const { root, env, files } = offlineKits(t);
  const output = path.join(root, "both");
  mkdirSync(output);
  execFileSync(process.execPath, [script, output], { env: { ...env, CAGE_CLOUD_KIT_ARCHES: "all" } });
  for (const arch of ["amd64", "arm64"]) {
    const target = path.join(output, "cloud-linux-" + arch + ".tar");
    assert.deepEqual(readFileSync(target), readFileSync(files[arch]));
    assert.deepEqual(readFileSync(target + ".sha256"), readFileSync(files[arch] + ".sha256"));
  }
});

test("显式选择 ARM64 时拒绝退回 amd64 或继续使用损坏的包", t => {
  const { root, env, files } = offlineKits(t);
  delete env.CAGE_CLOUD_KIT;
  writeFileSync(files.arm64, "wrong checksum");
  const result = spawnSync(process.execPath, [script, "--arch", "arm64", path.join(root, "corrupt")], {
    env, encoding: "utf8", timeout: 10000,
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /Cloud deployment kit checksum mismatch \(arm64\)/);
});

test("Windows 预取依赖只列出需要在线构建的架构", t => {
  const { env } = offlineKits(t);
  const list = () => execFileSync(process.execPath, [script, "--arch", "all", "--list-dependencies"], {
    env, encoding: "utf8",
  }).trim().split("\n").filter(Boolean).map(line => JSON.parse(line));
  assert.deepEqual(list(), []);
  delete env.CAGE_CLOUD_KIT_ARM64;
  const [arm] = list();
  assert.match(arm.file, /linux-arm64/);
  assert.ok(arm.url.endsWith("/" + arm.file));
  assert.match(arm.sha256, /^[0-9a-f]{64}$/);
  delete env.CAGE_CLOUD_KIT;
  const [amd, second] = list();
  assert.match(amd.file, /linux-amd64/);
  assert.deepEqual(second, arm);
});
