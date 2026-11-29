import assert from 'node:assert/strict';
import test from 'node:test';
import { skippedForCore, suitesFor } from './test-proxy-core.mjs';

test('a test that skipped for want of the core is named', () => {
  const output = [
    '=== RUN   TestCoreLatencyExcludesProxyHandshake',
    '--- SKIP: TestCoreLatencyExcludesProxyHandshake (0.00s)',
    '    latency_test.go:46: requires a test binary beside the bundled Mihomo',
    '=== RUN   TestImport',
    '--- PASS: TestImport (0.00s)',
  ].join('\n');
  assert.deepEqual(skippedForCore(output), ['TestCoreLatencyExcludesProxyHandshake']);
});

test('skips for other reasons are left alone', () => {
  const output = [
    '--- SKIP: TestInfrastructureDNSLiveIntegration (0.00s)',
    '    dns_test.go:12: set CAGE_LIVE_DNS=1 to query public resolvers',
    '--- PASS: TestBundledCoreValidatesVLESSXHTTPParameters (0.01s)',
  ].join('\r\n');
  assert.deepEqual(skippedForCore(output), []);
});

test('the lifecycle run leaves out the package that embeds the built interface', () => {
  assert.deepEqual(suitesFor().map(suite => suite.name), ['managedproxy', 'workbench']);
  assert.deepEqual(suitesFor({ lifecycle: true }).map(suite => suite.name), ['managedproxy']);
});
