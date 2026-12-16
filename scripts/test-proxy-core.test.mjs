import assert from 'node:assert/strict';
import test from 'node:test';
import { skippedForCore, suitesFor } from './test-proxy-core.mjs';

test('a test that skipped for want of the core is named', () => {
  const output = [
    '=== RUN   TestCoreLatencyExcludesProxyHandshake',
    '    latency_test.go:46: requires a test binary beside the bundled Mihomo',
    '--- SKIP: TestCoreLatencyExcludesProxyHandshake (0.00s)',
    '=== RUN   TestImport',
    '--- PASS: TestImport (0.00s)',
  ].join('\n');
  assert.deepEqual(skippedForCore(output), ['TestCoreLatencyExcludesProxyHandshake']);
});

test('skips for other reasons are left alone, whatever the next test is called', () => {
  const output = [
    '=== RUN   TestInfrastructureDNSLiveIntegration',
    '    fetch_test.go:166: explicit host-network DNS test required',
    '--- SKIP: TestInfrastructureDNSLiveIntegration (0.00s)',
    '=== RUN   TestStartPreflightUsesCandidateDNSAndIsolatesFromActiveProxy',
    '    preflight_test.go:105: helper re-exec uses POSIX test binary flags; Windows cross-compile verified separately',
    '--- SKIP: TestStartPreflightUsesCandidateDNSAndIsolatesFromActiveProxy (0.00s)',
    '=== RUN   TestStartPreflightWithRealBundledMihomo',
    '--- PASS: TestStartPreflightWithRealBundledMihomo (1.20s)',
  ].join('\r\n');
  assert.deepEqual(skippedForCore(output), []);
});

test('a subtest is matched with its own reason', () => {
  const output = [
    '=== RUN   TestRelay',
    '=== RUN   TestRelay/live',
    '    relay_test.go:424: set CAGE_TEST_REAL_MIHOMO or provide the bundled Mihomo binary',
    '=== RUN   TestRelay/static',
    '    relay_test.go:90: no non-loopback IPv4 interface',
    '--- PASS: TestRelay (0.00s)',
    '    --- SKIP: TestRelay/live (0.00s)',
    '    --- SKIP: TestRelay/static (0.00s)',
  ].join('\n');
  assert.deepEqual(skippedForCore(output), ['TestRelay/live']);
});

test('the lifecycle run leaves out the package that embeds the built interface', () => {
  assert.deepEqual(suitesFor().map(suite => suite.name), ['managedproxy', 'workbench']);
  assert.deepEqual(suitesFor({ lifecycle: true }).map(suite => suite.name), ['managedproxy']);
});
