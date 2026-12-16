import { readFileSync, writeFileSync } from "node:fs";
import { isDeepStrictEqual } from "node:util";
import { isMainModule } from "./is-main-module.mjs";

// packaging/proxy-core.json is the one place that pins the bundled proxy
// core. To move to another release, edit the version and the checksums there
// and run `node scripts/proxy-core.mjs sync`.
//
// The platform dependency manifests keep their own copy of the entry: the
// Windows manifest ships inside the installer and both are hashed into CI
// cache keys. `sync` writes those copies and `check` fails when they differ.
const root = new URL("../", import.meta.url);
const manifests = {
  linux: new URL("packaging/linux/dependencies.json", root),
  windows: new URL("packaging/windows/dependencies.json", root),
};
const readJSON = url => JSON.parse(readFileSync(url, "utf8"));
const digest = /^[0-9a-f]{64}$/;

export function resolvePin(pin) {
  const { version, repository } = pin;
  if (!/^v\d+\.\d+\.\d+$/.test(version ?? "")) throw new Error("proxy-core.json: version must look like v1.2.3");
  if (!/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+$/.test(repository ?? "")) throw new Error("proxy-core.json: repository must be a GitHub HTTPS URL");
  const checked = (value, name) => {
    if (!digest.test(value ?? "")) throw new Error(`proxy-core.json: ${name} needs a lowercase SHA-256`);
    return value;
  };
  const assets = {};
  for (const [platform, asset] of Object.entries(pin.assets ?? {})) {
    if (!asset.file?.includes("{version}")) throw new Error(`proxy-core.json: ${platform} file must contain {version}`);
    const file = asset.file.replaceAll("{version}", version);
    assets[platform] = {
      file,
      url: `${repository}/releases/download/${version}/${file}`,
      sha256: checked(asset.sha256, `assets.${platform}.sha256`),
    };
  }
  return {
    version,
    repository,
    assets,
    source: {
      file: `mihomo-${version}-source.tar.gz`,
      url: `${repository}/archive/refs/tags/${version}.tar.gz`,
      sha256: checked(pin.source?.sha256, "source.sha256"),
    },
    license: {
      url: `${repository.replace("https://github.com/", "https://raw.githubusercontent.com/")}/${version}/LICENSE`,
      sha256: checked(pin.license?.sha256, "license.sha256"),
    },
  };
}

export const readPin = () => resolvePin(readJSON(new URL("packaging/proxy-core.json", root)));

// The entries each platform manifest carries, in the shape its build scripts
// already read.
export function manifestEntries(pin) {
  const { version, source } = pin;
  const linux = pin.assets["linux-amd64"];
  const windows = pin.assets["windows-amd64"];
  return {
    linux: {
      mihomo: { version, file: linux.file, url: linux.url, sha256: linux.sha256 },
      mihomoSource: { file: source.file, url: source.url, sha256: source.sha256 },
    },
    windows: {
      mihomo: { version, file: windows.file, url: windows.url, algorithm: "SHA256", hash: windows.sha256, source: source.url },
      mihomoSource: { version, file: source.file, url: source.url, algorithm: "SHA256", hash: source.sha256 },
    },
  };
}

export function staleManifests(pin, read = readJSON) {
  const entries = manifestEntries(pin);
  return Object.keys(manifests).filter(name => {
    const manifest = read(manifests[name]);
    return Object.entries(entries[name]).some(([key, value]) => !isDeepStrictEqual(manifest[key], value));
  });
}

function sync(pin) {
  const entries = manifestEntries(pin);
  for (const name of staleManifests(pin)) {
    // Assigning to existing keys keeps each manifest's key order.
    const manifest = Object.assign(readJSON(manifests[name]), entries[name]);
    writeFileSync(manifests[name], JSON.stringify(manifest, null, 2) + "\n");
    console.log(`Updated packaging/${name}/dependencies.json`);
  }
}

// Tab-separated fields for shell callers: `read -r` splits them without eval.
function get(pin, what, platform) {
  if (what === "version") return pin.version;
  if (what === "source") return [pin.source.file, pin.source.url, pin.source.sha256].join("\t");
  if (what === "license") return [pin.license.url, pin.license.sha256].join("\t");
  if (what === "asset") {
    const asset = pin.assets[platform];
    if (!asset) throw new Error(`No proxy core is pinned for ${platform || "(missing platform)"}`);
    return [asset.file, asset.url, asset.sha256].join("\t");
  }
  throw new Error("Usage: proxy-core.mjs sync | check | get version|source|license | get asset <os>-<arch>");
}

if (isMainModule(import.meta.url)) {
  const [command, ...rest] = process.argv.slice(2);
  try {
    const pin = readPin();
    if (command === "sync") {
      sync(pin);
    } else if (command === "check") {
      const stale = staleManifests(pin);
      if (stale.length) {
        throw new Error(`${stale.map(name => `packaging/${name}/dependencies.json`).join(", ")} differ from packaging/proxy-core.json; run: node scripts/proxy-core.mjs sync`);
      }
    } else {
      console.log(get(pin, command === "get" ? rest[0] : undefined, rest[1]));
    }
  } catch (error) {
    console.error(error.message);
    process.exit(1);
  }
}
