import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { mkdtempSync, readFileSync, writeFileSync, existsSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { test } from 'node:test';
import { releaseAssets, checksumFor, releaseMetadata, platformMetadata, resolvePlatforms, request, publicManifestRelease } from './sync-release.mjs';

test('exhausted version API falls back to anonymous public manifest and attachment checks', async () => {
  const calls = [];
  const tag = 'v0.2.0';
  const manifest = `${'a'.repeat(64)}  Cage-0.2.0-macos-arm64.dmg\n${'b'.repeat(64)}  mihomo-v1.19.33-source.tar.gz\n`;
  const fetchImpl = async (url, options) => {
    calls.push({ url, ...options });
    assert.equal(options.headers.Authorization, undefined);
    if (url.startsWith('https://api.github.com/')) return new Response('', { status: 403, headers: { 'x-ratelimit-remaining': '0' } });
    if (url.endsWith('/SHA256SUMS')) return new Response(manifest);
    assert.equal(options.method, 'HEAD');
    return new Response('', { headers: { 'content-length': '100' } });
  };
  const response = await request(`https://api.github.com/repos/Lee-xeo/Claude-Cage/releases/tags/${tag}`, 1000, { fetchImpl });
  assert.equal(releaseAssets(await response.json()).version, '0.2.0');
  assert.equal(calls.length, 4);
});

test('ordinary API errors, unversioned lists and other origins do not use a fallback', async () => {
  for (const [url, status, headers] of [
    ['https://api.github.com/repos/Lee-xeo/Claude-Cage/releases/tags/v0.2.0', 404, {}],
    ['https://api.github.com/repos/Lee-xeo/Claude-Cage/releases/tags/v0.2.0', 403, {}],
    ['https://api.github.com/repos/Lee-xeo/Claude-Cage/releases', 403, { 'x-ratelimit-remaining': '0' }],
    ['https://github.com/Lee-xeo/Claude-Cage/releases/download/v0.2.0/SHA256SUMS', 403, { 'x-ratelimit-remaining': '0' }],
    ['https://example.test/repos/Lee-xeo/Claude-Cage/releases', 403, { 'x-ratelimit-remaining': '0' }],
  ]) {
    let count = 0;
    await assert.rejects(request(url, 1000, { fetchImpl: async (_url, options) => {
      count++; assert.equal(options.headers.Authorization, undefined);
      return new Response('', { status, headers });
    } }));
    assert.equal(count, 1);
  }
});

test('manifest fallback rejects missing bytes, duplicate digests, traversal and wrong versions', async () => {
  const valid = `${'a'.repeat(64)}  Cage-0.2.0-macos-arm64.dmg\n${'b'.repeat(64)}  mihomo-v1.19.33-source.tar.gz\n`;
  for (const [text, missing] of [[valid, true], [valid + valid, false], [valid.replace('Cage-', '../Cage-'), false], [valid.replace('0.2.0-macos', '0.1.0-macos'), false], ['', false]]) {
    await assert.rejects(publicManifestRelease('v0.2.0', async (url) => {
      if (url.endsWith('/SHA256SUMS')) return new Response(text);
      return new Response('', { status: missing ? 404 : 200, headers: { 'content-length': '100' } });
    }));
  }
});

const hash = 'a'.repeat(64);
function fixture() {
  return { tag_name: 'v0.2.0-alpha.10', draft: false, prerelease: true, assets:
    ['Cage-0.2.0-alpha.10-macos-arm64.dmg', 'SHA256SUMS', 'mihomo-v1.19.33-source.tar.gz'].map(name => ({
      name, state: 'uploaded', size: 100, digest: `sha256:${hash}`,
      browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/v0.2.0-alpha.10/${name}`,
    })),
  };
}
test('accept complete Alpha release; reject drafts, incomplete uploads and cross-version assets', () => {
  assert.equal(releaseAssets(fixture()).version, '0.2.0-alpha.10');
  for (const mutate of [
    r => { r.draft = true; }, r => { r.assets.pop(); },
    r => { r.assets[0].state = 'new'; }, r => { r.assets[0].size = 0; },
    r => { r.assets[0].browser_download_url = r.assets[0].browser_download_url.replace('/v0.2.0-alpha.10/', '/v0.1.0/'); },
  ]) {
    const release = fixture(); mutate(release);
    assert.throws(() => releaseAssets(release));
  }
});
test('checksum must uniquely match the archive and GitHub digest', () => {
  const archive = fixture().assets[0];
  const line = `${hash}  ${archive.name}\n`;
  assert.equal(checksumFor(line, archive), hash);
  for (const text of ['', line + line, `${'b'.repeat(64)}  ${archive.name}`, `${hash}  another.dmg`]) {
    assert.throws(() => checksumFor(text, archive));
  }
});

function windowsFixture() {
  const release = fixture();
  const name = 'Cage-0.2.0-alpha.10-windows-amd64-setup.exe';
  release.assets.push({ ...release.assets[0], name,
    browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}` });
  return release;
}
const sums = release => release.assets.filter(asset => asset.name !== 'SHA256SUMS').map(asset => `${hash}  ${asset.name}\n`).join('');

test('Windows download is optional and preserves the existing macOS metadata', () => {
  const mac = fixture();
  assert.deepEqual(releaseMetadata(mac, sums(mac)), {
    version: '0.2.0-alpha.10',
    releaseURL: 'https://github.com/Lee-xeo/Claude-Cage/releases/tag/v0.2.0-alpha.10',
    downloadURL: mac.assets[0].browser_download_url,
  });
  const both = windowsFixture();
  assert.deepEqual(releaseMetadata(both, sums(both)), {
    ...releaseMetadata(mac, sums(mac)), windowsDownloadURL: both.assets.at(-1).browser_download_url,
  });
  assert.throws(() => releaseAssets({ ...both, assets: both.assets.slice(1) }), 'Windows-only release must not replace the macOS homepage selection');
});

test('unsigned, incomplete, oversized and cross-version Windows assets never produce a download URL', () => {
  for (const mutate of [
    asset => { asset.name = asset.name.replace('-setup.exe', '-setup-unsigned.exe'); },
    asset => { asset.state = 'new'; }, asset => { asset.size = 0; },
    asset => { asset.size = 512 * 1024 * 1024 + 1; },
    asset => { asset.browser_download_url = asset.browser_download_url.replace('/v0.2.0-alpha.10/', '/v0.1.0/'); },
  ]) {
    const release = windowsFixture(); mutate(release.assets.at(-1));
    const metadata = releaseMetadata(release, sums(release));
    assert.ok(!('windowsDownloadURL' in metadata));
    assert.equal(metadata.downloadURL, release.assets[0].browser_download_url);
  }
  const duplicate = windowsFixture(); duplicate.assets.push({ ...duplicate.assets.at(-1) });
  assert.ok(!('windowsDownloadURL' in releaseMetadata(duplicate, sums(duplicate))));
});

test('missing, duplicate or mismatching Windows checksum omits only the Windows link', () => {
  const release = windowsFixture();
  const windows = release.assets.at(-1);
  const all = sums(release);
  for (const text of [sums(fixture()), all + `${hash}  ${windows.name}\n`, all.replace(`${hash}  ${windows.name}`, `${'b'.repeat(64)}  ${windows.name}`)]) {
    const metadata = releaseMetadata(release, text);
    assert.ok(!('windowsDownloadURL' in metadata));
    assert.equal(metadata.downloadURL, release.assets[0].browser_download_url);
  }
});

test('Linux links require a unique complete DEB and a matching checksum', () => {
  const release = fixture();
  const name = 'Cage-0.2.0-alpha.10-linux-amd64.deb';
  release.assets.push({ ...release.assets[0], name,
    browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}` });
  assert.equal(releaseMetadata(release, sums(release)).linuxDownloadURL, release.assets.at(-1).browser_download_url);
  assert.ok(!releaseMetadata(release, sums(fixture())).linuxDownloadURL);
  release.assets.at(-1).browser_download_url = release.assets[0].browser_download_url;
  assert.ok(!releaseMetadata(release, sums(release)).linuxDownloadURL);
  release.assets.at(-1).browser_download_url = `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}`;
  release.assets.push({ ...release.assets.at(-1) });
  assert.ok(!releaseMetadata(release, sums(release)).linuxDownloadURL);
});

function androidFixture() {
  const release = fixture();
  const name = `Cage-${release.tag_name.slice(1)}-android-arm64.apk`;
  release.assets.push({ ...release.assets[0], name,
    browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}` });
  return release;
}

function versionedFixture(version, platforms) {
  const release = { tag_name: `v${version}`, prerelease: version.includes('-'), draft: false, assets: [] };
  for (const suffix of ['macos-arm64.dmg', 'windows-amd64-setup.exe', 'linux-amd64.deb', 'android-arm64.apk', 'macos-amd64.dmg'].filter((_, index) => platforms.includes(index))) {
    const name = `Cage-${version}-${suffix}`;
    release.assets.push({ name, state: 'uploaded', size: 100, digest: `sha256:${hash}`,
      browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}` });
  }
  if (platforms.includes(0) || platforms.includes(4)) release.assets.push({ ...fixture().assets[2], browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/mihomo-v1.19.33-source.tar.gz` });
  return release;
}

test('each platform retains its latest verified version and release notes independently', async () => {
  const latest = versionedFixture('0.3.0-rc', [0]);
  const windowsOnly = versionedFixture('0.2.9', [1]);
  const older = versionedFixture('0.2.8', [0, 1, 2, 3]);
  const platforms = await resolvePlatforms([latest, windowsOnly, older], async release => sums(release));
  for (const [platform, version] of Object.entries({ macos: '0.3.0-rc', windows: '0.2.9', linux: '0.2.8', android: '0.2.8' })) {
    assert.equal(platforms[platform].version, version);
    assert.equal(platforms[platform].releaseURL, `https://github.com/Lee-xeo/Claude-Cage/releases/tag/v${version}`);
    assert.ok(platforms[platform].downloadURL.includes(`/v${version}/Cage-${version}-`));
  }
});

test('the Intel Mac package is listed separately and older releases without it keep Apple Silicon', async () => {
  const latest = versionedFixture('0.3.0', [0, 1, 2, 4]);
  const platforms = await resolvePlatforms([latest, versionedFixture('0.2.9', [0, 1, 2])], async release => sums(release));
  assert.equal(platforms.macosIntel.version, '0.3.0');
  assert.ok(platforms.macosIntel.downloadURL.endsWith('/Cage-0.3.0-macos-amd64.dmg'));
  assert.ok(platforms.macos.downloadURL.endsWith('/Cage-0.3.0-macos-arm64.dmg'));
  const before = await resolvePlatforms([versionedFixture('0.2.9', [0, 1, 2])], async release => sums(release));
  assert.equal(before.macosIntel, undefined);
});

test('new Android package replaces the fallback without relabeling other platforms', async () => {
  const latest = versionedFixture('0.3.0-rc', [0, 1, 2, 3]);
  const platforms = await resolvePlatforms([latest, versionedFixture('0.2.9', [3])], async release => sums(release));
  assert.deepEqual(platforms, platformMetadata(latest, sums(latest)));
  assert.equal(platforms.android.version, '0.3.0-rc');
});

test('drafts, invalid assets, missing checksums and failed manifests preserve the older package', async () => {
  const older = versionedFixture('0.2.0', [0, 1, 2, 3]);
  for (const mutate of [
    r => { r.draft = true; }, r => { r.assets.at(-1).state = 'new'; },
    r => { r.assets.at(-1).browser_download_url = older.assets[3].browser_download_url; },
    r => { r.assets.push({ ...r.assets.at(-1) }); },
    r => { r.assets.at(-1).digest = `sha256:${'b'.repeat(64)}`; },
  ]) {
    const invalid = versionedFixture('0.3.0', [3]); mutate(invalid);
    const platforms = await resolvePlatforms([invalid, older], async release => sums(release));
    assert.equal(platforms.android.version, '0.2.0');
  }
  for (const fail of [false, true]) {
    const latest = versionedFixture('0.3.0', [3]);
    const platforms = await resolvePlatforms([latest, older], async release => {
      if (release === latest) { if (fail) throw new Error('manifest unavailable'); return ''; }
      return sums(release);
    });
    assert.equal(platforms.android.version, '0.2.0');
  }
});

test('unsigned Windows fallback retains its version and unsigned status', async () => {
  const unsigned = fixture();
  for (const name of [`Cage-${unsigned.tag_name.slice(1)}-windows-amd64-setup-unsigned.exe`, `qemu-${'a'.repeat(40)}-source.tar.gz`]) {
    unsigned.assets.push({ ...unsigned.assets[0], name, browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${unsigned.tag_name}/${name}` });
  }
  const platforms = await resolvePlatforms([versionedFixture('0.3.0', [0]), unsigned], async release => sums(release));
  assert.equal(platforms.windows.version, '0.2.0-alpha.10');
  assert.equal(platforms.windows.unsigned, true);
});

test('website CLI syncs a complete tag from its public manifest when release history is rate limited', () => {
  const directory = mkdtempSync(join(tmpdir(), 'cage-complete-tag-'));
  const release = versionedFixture('0.2.5', [0, 1, 2, 3, 4]);
  const manifest = sums(release);
  const mock = join(directory, 'limited-fetch.mjs');
  writeFileSync(mock, `
    globalThis.fetch = async (url, options) => {
      if (options.headers.Authorization) throw new Error('Unexpected credentials');
      if (url.startsWith('https://api.github.com/')) {
        return new Response('', { status: 403, headers: { 'x-ratelimit-remaining': '0' } });
      }
      if (url.endsWith('/SHA256SUMS')) return new Response(${JSON.stringify(manifest)});
      if (options.method === 'HEAD') return new Response(null, { headers: { 'content-length': '100' } });
      throw new Error('Unexpected request: ' + url);
    };
  `);
  try {
    const output = join(directory, 'release.json');
    const result = spawnSync(process.execPath, ['--import', pathToFileURL(mock).href, fileURLToPath(new URL('./sync-release.mjs', import.meta.url)), '--tag', release.tag_name, '--output', output], { encoding: 'utf8' });
    assert.equal(result.status, 0, result.stderr);
    const metadata = JSON.parse(readFileSync(output, 'utf8'));
    assert.deepEqual(metadata.platforms, platformMetadata(release, manifest));
    assert.equal(Object.keys(metadata.platforms).length, 5);
  } finally { rmSync(directory, { recursive: true, force: true }); }
});

test('website CLI discovers paginated releases and pins fallbacks to the requested release or older', () => {
  const directory = mkdtempSync(join(tmpdir(), 'cage-platform-fallback-'));
  const latest = versionedFixture('0.3.0', [0]); latest.published_at = '2026-11-14T00:00:00Z';
  const older = versionedFixture('0.2.0', [0, 1, 2, 3]); older.published_at = '2026-11-13T00:00:00Z';
  for (const release of [latest, older]) {
    const text = sums(release);
    release.assets.push({ name: 'SHA256SUMS', state: 'uploaded', size: Buffer.byteLength(text), browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/SHA256SUMS` });
  }
  const mock = join(directory, 'fetch-fixture.mjs');
  writeFileSync(mock, `
    const releases = ${JSON.stringify([latest, older])};
    const sums = ${JSON.stringify(Object.fromEntries([latest, older].map(release => [release.tag_name, sums(release)])))};
    globalThis.fetch = async (url, options) => {
      if (options.headers.Authorization) throw new Error('Public download used authentication');
      if (url.endsWith('releases?per_page=100')) return new Response(JSON.stringify([releases[0]]), { headers: { link: '<https://api.github.com/repos/Lee-xeo/Claude-Cage/releases?page=2>; rel="next"' } });
      if (url.endsWith('releases?page=2')) return new Response(JSON.stringify([releases[1]]));
      for (const release of releases) {
        if (url.endsWith('/tags/' + release.tag_name)) return new Response(JSON.stringify(release));
        if (url.endsWith('/' + release.tag_name + '/SHA256SUMS')) return new Response(sums[release.tag_name]);
      }
      throw new Error('Unexpected request: ' + url);
    };
  `);
  try {
    for (const tag of [undefined, latest.tag_name, older.tag_name]) {
      const output = join(directory, 'release.json');
      const result = spawnSync(process.execPath, ['--import', pathToFileURL(mock).href, fileURLToPath(new URL('./sync-release.mjs', import.meta.url)), '--output', output, ...(tag ? ['--tag', tag] : [])], { encoding: 'utf8' });
      assert.equal(result.status, 0, result.stderr);
      const metadata = JSON.parse(readFileSync(output, 'utf8'));
      assert.equal(metadata.platforms.android.version, '0.2.0');
      assert.equal(metadata.platforms.macos.version, tag === older.tag_name ? '0.2.0' : '0.3.0');
    }
  } finally { rmSync(directory, { recursive: true, force: true }); }
});

test('Android APK is optional and requires a unique same-version asset and verified checksum', () => {
  const release = androidFixture();
  const apk = release.assets.at(-1);
  assert.equal(releaseAssets(release).android.name, apk.name);
  assert.equal(releaseMetadata(release, sums(release)).androidDownloadURL, apk.browser_download_url);
  assert.ok(!releaseMetadata(fixture(), sums(fixture())).androidDownloadURL);
  for (const mutate of [
    asset => { asset.name = 'cage-mobile-debug.apk'; },
    asset => { asset.name = asset.name.replace('arm64', 'amd64'); },
    asset => { asset.state = 'new'; }, asset => { asset.size = 0; },
    asset => { asset.size = 512 * 1024 * 1024 + 1; },
    asset => { asset.browser_download_url = asset.browser_download_url.replace(release.tag_name, 'v0.1.0'); },
  ]) {
    const invalid = structuredClone(release); mutate(invalid.assets.at(-1));
    const metadata = releaseMetadata(invalid, sums(invalid));
    assert.ok(!metadata.androidDownloadURL);
    assert.equal(metadata.downloadURL, release.assets[0].browser_download_url);
  }
  const duplicate = structuredClone(release); duplicate.assets.push({ ...apk });
  assert.ok(!releaseMetadata(duplicate, sums(duplicate)).androidDownloadURL);
  for (const text of [sums(fixture()), sums(release) + `${hash}  ${apk.name}\n`, sums(release).replace(`${hash}  ${apk.name}`, `${'b'.repeat(64)}  ${apk.name}`)]) {
    assert.ok(!releaseMetadata(release, text).androidDownloadURL);
  }
});

test('archive-directory downloads the verified Android APK through the shipped CLI', () => {
  const directory = mkdtempSync(join(tmpdir(), 'cage-android-download-'));
  const release = androidFixture();
  const payloads = {};
  for (const asset of release.assets.filter(asset => asset.name !== 'SHA256SUMS')) {
    const bytes = Buffer.from(`fixture bytes for ${asset.name}\n`);
    asset.size = bytes.length;
    asset.digest = `sha256:${createHash('sha256').update(bytes).digest('hex')}`;
    payloads[asset.browser_download_url] = bytes.toString('base64');
  }
  const text = release.assets.filter(asset => asset.name !== 'SHA256SUMS').map(asset => `${asset.digest.slice(7)}  ${asset.name}\n`).join('');
  const checksums = release.assets.find(asset => asset.name === 'SHA256SUMS');
  checksums.size = Buffer.byteLength(text);
  payloads[checksums.browser_download_url] = Buffer.from(text).toString('base64');
  const mock = join(directory, 'fetch-fixture.mjs');
  writeFileSync(mock, `
    const release = ${JSON.stringify(release)};
    const payloads = ${JSON.stringify(payloads)};
    globalThis.fetch = async (url, options) => {
      if (options.headers.Authorization) throw new Error('Public download used authentication');
      if (url === 'https://api.github.com/repos/Lee-xeo/Claude-Cage/releases/tags/' + release.tag_name) return new Response(JSON.stringify(release));
      if (!payloads[url]) throw new Error('Unexpected download');
      return new Response(Buffer.from(payloads[url], 'base64'));
    };
  `);
  try {
    const output = join(directory, 'release.json'), downloads = join(directory, 'downloads');
    const result = spawnSync(process.execPath, ['--import', pathToFileURL(mock).href, fileURLToPath(new URL('./sync-release.mjs', import.meta.url)), '--tag', release.tag_name, '--output', output, '--archive-directory', downloads], { encoding: 'utf8' });
    assert.equal(result.status, 0, result.stderr);
    const apk = release.assets.at(-1);
    assert.deepEqual(readFileSync(join(downloads, apk.name)), Buffer.from(payloads[apk.browser_download_url], 'base64'));
    assert.equal(JSON.parse(readFileSync(output, 'utf8')).androidDownloadURL, apk.browser_download_url);
  } finally { rmSync(directory, { recursive: true, force: true }); }
});

test('same-version unsigned Windows uses the version release and preserves the signed channel', () => {
  const release = fixture();
  for (const name of ['Cage-0.2.0-alpha.10-windows-amd64-setup-unsigned.exe', `qemu-${'a'.repeat(40)}-source.tar.gz`]) {
    release.assets.push({ ...release.assets[0], name, browser_download_url: `https://github.com/Lee-xeo/Claude-Cage/releases/download/${release.tag_name}/${name}` });
  }
  const metadata = releaseMetadata(release, sums(release));
  assert.equal(metadata.windowsPreview.downloadURL, release.assets[3].browser_download_url);
  assert.equal(metadata.windowsPreview.releaseURL, metadata.releaseURL);
  assert.ok(!metadata.windowsDownloadURL);
  const signed = windowsFixture().assets.at(-1);
  const both = { ...release, assets: [...release.assets, signed] };
  assert.equal(releaseMetadata(both, sums(both)).windowsDownloadURL, signed.browser_download_url);
  assert.ok(!releaseMetadata(both, sums(both)).windowsPreview);
  for (const mutate of [
    r => { r.prerelease = false; }, r => { r.assets[3].state = 'new'; },
    r => { r.assets[3].browser_download_url = r.assets[3].browser_download_url.replace('/v0.2.0-alpha.10/', '/desktop-preview-0.2.0-alpha.10/'); },
    r => { r.assets.push({ ...r.assets[3] }); }, r => { r.assets.pop(); },
    r => { r.assets[3].digest = 'sha256:' + 'b'.repeat(64); },
  ]) {
    const invalid = structuredClone(release); mutate(invalid);
    assert.ok(!releaseMetadata(invalid, sums(invalid)).windowsPreview);
  }
  assert.ok(!releaseMetadata(release, sums(fixture())).windowsPreview);
});

test('macOS verification checks all owned archives without requiring other-platform source files', {
  // This shell integration test uses a POSIX PATH and an executable codesign stub.
  skip: process.platform === 'win32' && 'requires a POSIX shell environment',
}, () => {
  const directory = mkdtempSync(join(tmpdir(), 'cage-release-check-'));
  const script = new URL('../../scripts/verify-macos-release.sh', import.meta.url);
  const nativeReached = join(directory, 'native-check-reached');
  // Stop at the first macOS-specific validation. Hash verification above it
  // remains the actual shipped shell entry, including missing/duplicate checks.
  writeFileSync(join(directory, 'codesign'), '#!/bin/sh\nprintf reached > "$CAGE_TEST_NATIVE_MARKER"\nexit 42\n', { mode: 0o700 });
  const owned = ['Cage-0.2.0-macos-arm64.dmg', 'mihomo-v1.19.33-source.tar.gz'];
  for (const name of owned) writeFileSync(join(directory, name), name);
  const valid = owned.map(name => `${createHash('sha256').update(name).digest('hex')}  ${name}\n`).join('');
  const extra = `${hash}  qemu-windows-full-source.zip\n${hash}  Cage-0.2.0-windows-amd64-setup.exe\n`;
  const run = text => {
    rmSync(nativeReached, { force: true });
    writeFileSync(join(directory, 'SHA256SUMS'), text);
    return spawnSync('bash', [fileURLToPath(script), directory], { encoding: 'utf8', env: { ...process.env, PATH: `${directory}:${process.env.PATH}`, CAGE_TEST_NATIVE_MARKER: nativeReached } });
  };
  try {
    const checked = run(valid + extra);
    assert.equal(checked.status, 42, checked.error?.message || checked.stderr ||
      'unrelated release assets blocked macOS checksum verification');
    assert.ok(existsSync(nativeReached));
    const missingSource = valid.split('\n').filter(line => !line.includes(owned[1])).join('\n');
    for (const invalid of [extra, valid + valid, missingSource, valid.replace(/^[a-f0-9]{64}/, '0'.repeat(64))]) {
      assert.notEqual(run(invalid).status, 42);
      assert.ok(!existsSync(nativeReached), 'invalid macOS checksum reached native signature verification');
    }
    // An Intel DMG beside it shares the Mihomo source; each DMG is checked.
    const intel = 'Cage-0.2.0-macos-amd64.dmg';
    writeFileSync(join(directory, intel), intel);
    const both = valid + `${createHash('sha256').update(intel).digest('hex')}  ${intel}\n`;
    assert.equal(run(both).status, 42, 'Intel DMG blocked macOS checksum verification');
    assert.notEqual(run(valid).status, 42, 'an Intel DMG missing from SHA256SUMS reached native verification');
  } finally { rmSync(directory, { recursive: true, force: true }); }
});

test('explicit RC manifest exposes signed Windows and all platforms with complete QEMU sources', async () => {
  const tag = 'v0.1.7-rc.1', version = tag.slice(1);
  const names = [`Cage-${version}-macos-arm64.dmg`, `Cage-${version}-windows-amd64-setup.exe`, `Cage-${version}-linux-amd64.deb`, `cage-macos-guest-${version}-source.tar.gz`, 'mihomo-v1.19.33-source.tar.gz', 'qemu-11.1.0-windows-full-source.tar.gz', `qemu-${'a'.repeat(40)}-source.tar.gz`, `qemu-keycodemapdb-${'b'.repeat(40)}-source.tar.gz`, 'qemu-11.1.0-cage-changes-source.tar.gz', `Cage-${version}-android-arm64.apk`];
  const manifest = names.map(name => `${hash}  ${name}\n`).join('');
  const release = await publicManifestRelease(tag, async (url, options = {}) => {
    assert.equal(options.headers?.Authorization, undefined);
    if (url.endsWith('/SHA256SUMS')) return new Response(manifest);
    assert.equal(options.method, 'HEAD');
    return new Response('', { headers: { 'content-length': String(url.includes('full-source') ? 700 * 1024 * 1024 : 100) } });
  });
  assert.equal(release.prerelease, true);
  assert.equal(releaseAssets(release).guestSource.name, `cage-macos-guest-${version}-source.tar.gz`);
  const metadata = releaseMetadata(release, manifest);
  assert.equal(metadata.version, version);
  assert.equal(metadata.windowsDownloadURL, release.assets.find(asset => asset.name === names[1]).browser_download_url);
  assert.equal(metadata.linuxDownloadURL, release.assets.find(asset => asset.name === names[2]).browser_download_url);
  assert.equal(metadata.androidDownloadURL, release.assets.find(asset => asset.name === names[9]).browser_download_url);
  assert.ok(!metadata.windowsPreview);
  assert.equal(metadata.releaseURL, `https://github.com/Lee-xeo/Claude-Cage/releases/tag/${tag}`);
});

test('manifest source allowance keeps installer and source size bounds separate and names constrained', async () => {
  const names = ['Cage-0.1.7-rc.1-macos-arm64.dmg', 'mihomo-v1.19.33-source.tar.gz', 'qemu-11.1.0-windows-full-source.tar.gz'];
  for (const [oversized, size] of [[names[0], 512 * 1024 * 1024 + 1], [names[2], 2048 * 1024 * 1024 + 1]]) {
    await assert.rejects(publicManifestRelease('v0.1.7-rc.1', async url => url.endsWith('/SHA256SUMS')
      ? new Response(names.map(name => `${hash}  ${name}\n`).join(''))
      : new Response('', { headers: { 'content-length': String(url.endsWith(oversized) ? size : 100) } })), /Missing or incomplete public asset/);
  }
  for (const invalid of ['qemu-11.1.0-windows-full-source.tar.gz.exe', 'qemu-latest-windows-full-source.tar.gz', 'qemu-11.1.0-windows-full-source/escape.tar.gz', 'Cage-0.1.6-android-arm64.apk', 'Cage-0.1.7-rc.1-android-arm64.apk.exe', 'Cage-0.1.7-rc.1-android-amd64.apk']) {
    await assert.rejects(publicManifestRelease('v0.1.7-rc.1', async () => new Response([...names, invalid].map(name => `${hash}  ${name}\n`).join(''))));
  }
});
