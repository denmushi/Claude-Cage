// Prepare the Linux server and installation recipe for SSH deployment.
// An explicitly selected offline kit can also be supplied for private builds.
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { execFileSync } from "node:child_process";
import { createGzip } from "node:zlib";
import { pipeline } from "node:stream/promises";
import { fetchBuildArtifact, sha256 as digest } from "./fetch-build-artifact.mjs";
import { readPin } from "./proxy-core.mjs";

const supportedArches = ["amd64", "arm64"];
const offlineKits = { amd64: process.env.CAGE_CLOUD_KIT, arm64: process.env.CAGE_CLOUD_KIT_ARM64 };

function parseArgs(args) {
  let arch = process.env.CAGE_CLOUD_KIT_ARCHES || "amd64";
  let action;
  let destination;
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === "--arch") arch = args[++i];
    else if ((arg === "--prefetch" || arg === "--list-dependencies") && !action) action = arg;
    else if (!arg.startsWith("-") && !destination) destination = arg;
    else throw Error(`Unexpected cloud kit option: ${arg}`);
  }
  if ((!action && !destination) || (action && destination) || !["all", ...supportedArches].includes(arch)) {
    throw Error("Usage: node scripts/bundle-cloud-kit.mjs [--arch amd64|arm64|all] (--prefetch | --list-dependencies | <destination>)");
  }
  return { arches: arch === "all" ? supportedArches : [arch], destination, action };
}

function coreAsset(arch) {
  const mihomo = readPin().assets[`linux-${arch}`];
  if (!mihomo) throw Error(`No proxy core is pinned for linux-${arch}`);
  return mihomo;
}

async function prepareCore(arch) {
  const mihomo = coreAsset(arch);
  const archive = await fetchBuildArtifact(mihomo.url, mihomo.sha256, path.resolve("_output/linux-deps", mihomo.file));
  return { archive, checksum: mihomo.sha256 };
}

async function bundleOnline(target, arch) {
  const { archive, checksum } = await prepareCore(arch);
  const stage = fs.mkdtempSync(path.join(os.tmpdir(), "cage-bootstrap-"));
  try {
    const version = fs.readFileSync("VERSION", "utf8").trim();
    const binary = path.join(stage, "cage");
    for (const tailnetArch of supportedArches) {
      if (!fs.existsSync(path.resolve("internal/tailnetassets/assets/cage-tailnet-linux-" + tailnetArch + ".gz"))) throw Error("Build Tailscale guest assets before packaging the cloud kit");
    }
    execFileSync("go", ["build", "-trimpath", "-ldflags", "-s -w -X github.com/Lee-xeo/Claude-Cage/internal/version.Version=" + version, "-o", binary, "./cmd/cage"], {
      env: {...process.env, CGO_ENABLED:"0", GOOS:"linux", GOARCH:arch}, stdio:"inherit"
    });
    await pipeline(fs.createReadStream(binary), createGzip(), fs.createWriteStream(binary + ".gz"));
    fs.unlinkSync(binary);
    const core = path.join(stage, "mihomo.gz");
    fs.copyFileSync(archive, core);
    if (await digest(core) !== checksum) throw Error("Linux Mihomo checksum mismatch");
    const recipe = path.join(stage, "deploy/cloud");
    fs.mkdirSync(recipe, {recursive:true});
    for (const name of ["Dockerfile.guest","restore-apt-sources.sh","build-guest.sh"])
      fs.copyFileSync(path.join("deploy/cloud",name),path.join(recipe,name));
    fs.mkdirSync(path.join(stage,"internal/cage"),{recursive:true});
    for (const name of ["apt-lock.sh","apt-bootstrap.sh"])
      fs.copyFileSync(path.join("internal/cage", name),path.join(stage,"internal/cage", name));
    for (const name of ["cage-server.service","cage-container-engine.service"])
      fs.copyFileSync(path.join("deploy/cloud",name),path.join(stage,name));
    const runtime = JSON.parse(fs.readFileSync("deploy/cloud/runtime-artifacts.json"));
    const artifacts = runtime.artifacts[arch];
    if (!artifacts?.length) throw Error(`No Docker runtime is pinned for linux-${arch}`);
    fs.writeFileSync(path.join(stage,"engine-downloads"),artifacts.map(a=>[a.sha256,a.file,a.url].join(" ")).join("\n")+"\n");
    // Git Bash's GNU tar treats the drive letter in a Windows path as a remote host.
    const tar = process.platform === "win32" ? path.join(process.env.SystemRoot, "System32", "tar.exe") : "tar";
    execFileSync(tar, ["-cf",target,"-C",stage,"."],{env:{...process.env,COPYFILE_DISABLE:"1"},stdio:"inherit"});
  } finally { fs.rmSync(stage,{recursive:true,force:true}); }
}

const { arches, destination, action } = parseArgs(process.argv.slice(2));
for (const arch of arches) {
  const offline = offlineKits[arch];
  if (action === "--list-dependencies") {
    if (!offline) console.log(JSON.stringify(coreAsset(arch)));
    continue;
  }
  if (action === "--prefetch") {
    if (!offline) console.log("Verified cloud kit dependency at " + (await prepareCore(arch)).archive);
    continue;
  }
  const target = path.resolve(destination, `cloud-linux-${arch}.tar`);
  fs.mkdirSync(path.dirname(target), { recursive: true });
  if (offline) {
    if (await digest(offline) !== fs.readFileSync(offline + ".sha256", "utf8").trim()) {
      throw Error(`Cloud deployment kit checksum mismatch (${arch})`);
    }
    fs.copyFileSync(offline, target);
  } else {
    await bundleOnline(target, arch);
  }
  fs.writeFileSync(target + ".sha256", await digest(target) + "\n");
}
