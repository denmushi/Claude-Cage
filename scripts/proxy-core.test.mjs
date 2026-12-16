import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { manifestEntries, readPin, resolvePin, staleManifests } from './proxy-core.mjs';

const root = new URL('../', import.meta.url);
const sum = letter => letter.repeat(64);
const sample = {
  version: 'v9.8.7',
  repository: 'https://github.com/example/core',
  license: { sha256: sum('a') },
  source: { sha256: sum('b') },
  assets: {
    'linux-amd64': { file: 'core-linux-{version}.gz', sha256: sum('c') },
    'windows-amd64': { file: 'core-windows-{version}.zip', sha256: sum('d') },
  },
};

test('every download is derived from the pinned version', () => {
  const pin = resolvePin(sample);
  assert.equal(pin.assets['linux-amd64'].url, 'https://github.com/example/core/releases/download/v9.8.7/core-linux-v9.8.7.gz');
  assert.equal(pin.source.url, 'https://github.com/example/core/archive/refs/tags/v9.8.7.tar.gz');
  assert.equal(pin.source.file, 'mihomo-v9.8.7-source.tar.gz');
  assert.equal(pin.license.url, 'https://raw.githubusercontent.com/example/core/v9.8.7/LICENSE');
});

test('an incomplete pin is rejected before anything is downloaded', () => {
  assert.throws(() => resolvePin({ ...sample, version: '9.8.7' }), /version/);
  assert.throws(() => resolvePin({ ...sample, repository: 'http://github.com/example/core' }), /repository/);
  assert.throws(() => resolvePin({ ...sample, source: {} }), /source\.sha256/);
  assert.throws(() => resolvePin({ ...sample, assets: { 'linux-amd64': { file: 'core.gz', sha256: sum('c') } } }), /\{version\}/);
  assert.throws(() => resolvePin({ ...sample, assets: { 'linux-amd64': { file: 'core-{version}.gz', sha256: 'ABC' } } }), /SHA-256/);
});

test('a manifest that kept another release is reported as stale', () => {
  const pin = resolvePin(sample);
  const entries = manifestEntries(pin);
  const current = url => structuredClone(entries[String(url).includes('/linux/') ? 'linux' : 'windows']);
  assert.deepEqual(staleManifests(pin, current), []);
  const older = url => {
    const manifest = current(url);
    if (manifest.mihomo.hash) manifest.mihomo.hash = sum('e');
    return manifest;
  };
  assert.deepEqual(staleManifests(pin, older), ['windows']);
});

test('the platform manifests carry the pinned release', () => {
  assert.deepEqual(staleManifests(readPin()), [], 'run: node scripts/proxy-core.mjs sync');
});

test('subscriptions are fetched as the bundled core version', () => {
  const source = readFileSync(new URL('internal/managedproxy/fetch.go', root), 'utf8');
  const agent = source.match(/^const subscriptionUserAgent = "([^"]+)"$/m)?.[1];
  assert.equal(agent, `clash.meta/${readPin().version}`);
});

test('build scripts and workflows read the version from the pin', () => {
  const version = readPin().version.slice(1);
  const copies = new Set(['packaging/proxy-core.json', 'packaging/linux/dependencies.json', 'packaging/windows/dependencies.json']);
  const files = execFileSync('git', ['ls-files', '-z', 'scripts', 'packaging', '.github', 'deploy', 'Makefile'], { cwd: root, encoding: 'utf8' })
    .split('\0').filter(file => file && !copies.has(file) && !/\.test\.[a-z]+$/.test(file));
  const repeated = files.filter(file => readFileSync(new URL(file, root), 'utf8').includes(version));
  assert.deepEqual(repeated, []);
});
