import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmod, copyFile, mkdir, mkdtemp, readFile, realpath, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const repoRoot = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const buildScript = path.join(repoRoot, "mobile", "build.sh");
const pbxprojPath = path.join(repoRoot, "mobile", "ios", "CageMobile.xcodeproj", "project.pbxproj");
const infoPlistPath = path.join(repoRoot, "mobile", "ios", "CageMobile", "Info.plist");
const exportPlistPath = path.join(repoRoot, "mobile", "ios", "DebuggingExport.plist");
const bashPath = process.platform === "darwin" ? "/bin/bash" : "bash";

async function createFixture(t) {
  const root = await mkdtemp(path.join(await realpath(os.tmpdir()), "cage-mobile-build-"));
  t.after(() => rm(root, { recursive: true, force: true }));

  const binDir = path.join(root, "bin");
  const mobileDir = path.join(root, "mobile");
  const logFile = path.join(root, "xcodebuild.log");
  const xcrunLog = path.join(root, "xcrun.log");

  await mkdir(binDir, { recursive: true });
  await mkdir(path.join(root, "ui", "src"), { recursive: true });
  await mkdir(path.join(mobileDir, "assets"), { recursive: true });
  await mkdir(path.join(mobileDir, "bindings"), { recursive: true });
  await mkdir(path.join(mobileDir, "ios"), { recursive: true });
  await mkdir(path.join(mobileDir, "scripts"), { recursive: true });

  await copyFile(buildScript, path.join(mobileDir, "build.sh"));
  await copyFile(exportPlistPath, path.join(mobileDir, "ios", "DebuggingExport.plist"));
  await writeFile(path.join(root, "ui", "src", "logo.png"), "png");
  await writeFile(path.join(mobileDir, "assets", "pair-devices.png"), "png");
  await writeFile(path.join(mobileDir, "ios", "AppIcon.json"), "{}");
  await writeFile(path.join(mobileDir, "scripts", "licenses.sh"), "#!/bin/bash\nexit 0\n");

  const shims = {
    xcrun: `#!/bin/sh
printf '%s\\n' "$*" >> ${JSON.stringify(xcrunLog)}
echo /fake/iPhoneOS.sdk
`,
    node: `#!/bin/sh
exit 0
`,
    go: `#!/bin/sh
if [ "$1" = "build" ] && [ "$2" = "-o" ]; then
  out="$3"
  mkdir -p "$(dirname "$out")"
  printf '#!/bin/sh\\nexit 0\\n' > "$out"
  chmod +x "$out"
  exit 0
fi
if [ "$1" = "env" ] && [ "$2" = "GOHOSTARCH" ]; then
  echo arm64
  exit 0
fi
exit 0
`,
    sips: `#!/bin/sh
out=""
while [ "$#" -gt 0 ]; do
  if [ "$1" = "--out" ]; then
    shift
    out="$1"
  fi
  shift
done
if [ -n "$out" ]; then
  mkdir -p "$(dirname "$out")"
  printf 'png' > "$out"
fi
`,
    xcodebuild: `#!/bin/sh
sep=""
for arg in "$@"; do
  printf '%s%s' "$sep" "$arg" >> ${JSON.stringify(logFile)}
  sep="\t"
done
printf '\\n' >> ${JSON.stringify(logFile)}

scheme=""
archive_path=""
export_path=""
is_export=0
while [ "$#" -gt 0 ]; do
  case "$1" in
    -scheme) shift; scheme="$1" ;;
    -archivePath) shift; archive_path="$1" ;;
    -exportPath) shift; export_path="$1" ;;
    -exportArchive) is_export=1 ;;
  esac
  shift
done

if [ "$is_export" -eq 0 ] && [ -n "$archive_path" ]; then
  mkdir -p "$archive_path"
  printf '%s' "\${scheme:-CageMobile}" > "$archive_path/scheme.txt"
fi
if [ "$is_export" -eq 1 ] && [ -n "$export_path" ]; then
  exported_scheme="CageMobile"
  if [ -n "$archive_path" ] && [ -f "$archive_path/scheme.txt" ]; then
    exported_scheme="$(cat "$archive_path/scheme.txt")"
  fi
  mkdir -p "$export_path"
  printf 'ipa' > "$export_path/$exported_scheme.ipa"
fi
`,
    ditto: `#!/bin/sh
ipa="$3"
dest="$4"
scheme="$(basename "$ipa" .ipa)"
mkdir -p "$dest/Payload/$scheme.app"
printf 'profile' > "$dest/Payload/$scheme.app/embedded.mobileprovision"
`,
    codesign: `#!/bin/sh
exit 0
`,
  };

  for (const [name, body] of Object.entries(shims)) {
    const file = path.join(binDir, name);
    await writeFile(file, body);
    await chmod(file, 0o755);
  }

  return { root, binDir, mobileDir, logFile, xcrunLog };
}

function runBuild(fixture, args, env = {}) {
  const childEnv = {
    ...process.env,
    PATH: `${fixture.binDir}:${process.env.PATH || "/usr/bin:/bin"}`,
    ...env,
  };
  if (!("CAGE_APP_ID" in env)) delete childEnv.CAGE_APP_ID;
  return spawnSync(bashPath, [path.join(fixture.mobileDir, "build.sh"), ...args], {
    cwd: fixture.root,
    env: childEnv,
    encoding: "utf8",
  });
}

async function readInvocations(logFile) {
  const text = await readFile(logFile, "utf8");
  return text
    .trim()
    .split("\n")
    .filter(Boolean)
    .map((line) => line.split("\t"));
}

test(
  "ios-ipa accepts an optional positional bundle ID and passes CAGE_APP_ID to xcodebuild (#1564)",
  { skip: process.platform === "win32" },
  async (t) => {
    const fixture = await createFixture(t);
    const res = runBuild(fixture, ["ios-ipa", "ABCDE12345", "com.example.cage-mobile"]);
    assert.equal(res.status, 0, res.stderr);
    assert.match(res.stdout, /Cage iPhone development IPA: .*\/export\/CageMobile\.ipa/);

    const calls = await readInvocations(fixture.logFile);
    assert.equal(calls.length, 2);
    assert.ok(calls[0].includes("DEVELOPMENT_TEAM=ABCDE12345"));
    assert.ok(calls[0].includes("CAGE_APP_ID=com.example.cage-mobile"));
    assert.ok(calls[0].includes("-allowProvisioningUpdates"));
    assert.ok(calls[0].includes("archive"));
    assert.ok(calls[1].includes("-exportArchive"));
    assert.ok(calls[1].includes("-allowProvisioningUpdates"));
  },
);

test(
  "ios-ipa-basic accepts CAGE_APP_ID from the environment and positional arg overrides env (#1564)",
  { skip: process.platform === "win32" },
  async (t) => {
    const envFixture = await createFixture(t);
    const envRes = runBuild(envFixture, ["ios-ipa-basic", "12345ABCDE"], {
      CAGE_APP_ID: "org.example.cage.basic",
    });
    assert.equal(envRes.status, 0, envRes.stderr);
    assert.match(envRes.stdout, /Cage iPhone development IPA: .*\/export\/CageMobileBasic\.ipa/);
    const envCalls = await readInvocations(envFixture.logFile);
    assert.equal(envCalls.length, 2);
    assert.ok(envCalls[0].includes("CageMobileBasic"));
    assert.ok(envCalls[0].includes("CAGE_APP_ID=org.example.cage.basic"));

    const overrideFixture = await createFixture(t);
    const overrideRes = runBuild(
      overrideFixture,
      ["ios-ipa", "12345ABCDE", "com.override.cage"],
      { CAGE_APP_ID: "org.ignored.cage" },
    );
    assert.equal(overrideRes.status, 0, overrideRes.stderr);
    const overrideCalls = await readInvocations(overrideFixture.logFile);
    assert.ok(overrideCalls[0].includes("CAGE_APP_ID=com.override.cage"));
    assert.ok(!overrideCalls[0].includes("CAGE_APP_ID=org.ignored.cage"));
  },
);

test(
  "ios unsigned build forwards CAGE_APP_ID when set and omits it when unset",
  { skip: process.platform === "win32" },
  async (t) => {
    const withId = await createFixture(t);
    const resWithId = runBuild(withId, ["ios"], { CAGE_APP_ID: "com.example.cage.dev" });
    assert.equal(resWithId.status, 0, resWithId.stderr);
    const callsWithId = await readInvocations(withId.logFile);
    assert.equal(callsWithId.length, 1);
    assert.ok(callsWithId[0].includes("CAGE_APP_ID=com.example.cage.dev"));

    const withoutId = await createFixture(t);
    const resWithoutId = runBuild(withoutId, ["ios-ipa", "ABCDE12345"]);
    assert.equal(resWithoutId.status, 0, resWithoutId.stderr);
    const callsWithoutId = await readInvocations(withoutId.logFile);
    assert.equal(callsWithoutId.length, 2);
    assert.ok(callsWithoutId[0].every((arg) => !arg.startsWith("CAGE_APP_ID=")));
  },
);

test(
  "rejects invalid bundle IDs and extra arguments before invoking xcrun",
  { skip: process.platform === "win32" },
  async (t) => {
    const cases = [
      { args: ["ios-ipa", "ABCDE12345", ""], env: {} },
      { args: ["ios-ipa", "ABCDE12345", "nodot"], env: {} },
      { args: ["ios-ipa", "ABCDE12345", "com..cage"], env: {} },
      { args: ["ios-ipa", "ABCDE12345", "com.-bad.cage"], env: {} },
      { args: ["ios-ipa", "ABCDE12345", "com.bad space.cage"], env: {} },
      { args: ["ios-ipa", "ABCDE12345", "com.example.cage", "extra"], env: {} },
      { args: ["ios-ipa", "ABCDE12345"], env: { CAGE_APP_ID: "invalid_id" } },
      { args: ["ios"], env: { CAGE_APP_ID: "singlelabel" } },
    ];
    for (const { args, env } of cases) {
      const fixture = await createFixture(t);
      const res = runBuild(fixture, args, env);
      assert.equal(res.status, 2, `expected exit 2 for args=${JSON.stringify(args)} env=${JSON.stringify(env)}`);
      await assert.rejects(readFile(fixture.xcrunLog, "utf8"));
    }
  },
);

test("Xcode project binds PRODUCT_BUNDLE_IDENTIFIER to CAGE_APP_ID for both iOS targets", async () => {
  const [pbxproj, infoPlist] = await Promise.all([
    readFile(pbxprojPath, "utf8"),
    readFile(infoPlistPath, "utf8"),
  ]);
  const bindings = pbxproj.match(/PRODUCT_BUNDLE_IDENTIFIER = "\$\(CAGE_APP_ID\)";/g) || [];
  assert.equal(bindings.length, 4, "expected Debug/Release bindings for CageMobile and CageMobileBasic");
  assert.match(infoPlist, /<key>CFBundleIdentifier<\/key>\s*<string>\$\(PRODUCT_BUNDLE_IDENTIFIER\)<\/string>/);
});
