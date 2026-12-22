import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { once } from 'node:events';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { Socket } from 'node:net';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';
import { buildConversationFeedPath } from '../entry/src/main/ets/core/FeedTailProtocol.ts';
import { resolveManagerScope } from '../entry/src/main/ets/core/ScopePolicy.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const base = 'http://127.0.0.1:18088';
const lanUrls = [[10, 0], [172, 16], [192, 168]].map(prefix => `http://${[...prefix, 0, 1].join('.')}:18088`);
const plan = '/api/v1/task-plans/plan_mock_3';

// Load the actual parser, transport, TestAbility, runner and selected suites; leave unrelated native suites inert.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@') || specifier === 'libpersona_screen_video.so' || specifier.endsWith('/NativeContext') ||
      (specifier.endsWith('.test') && !specifier.endsWith('/PlanOwnerConfirmE2E.test'))) {
      return { url: 'wave82:platform', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const ext = specifier.includes('/core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave82:platform') return { format: 'module', shortCircuit: true, source: `
      export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_WITH_APPLICATION: 1, GET_BUNDLE_INFO_DEFAULT: 0 } };
      export const url = { URL: { parseURL: s => new URL(s) } }, deviceInfo = {}, i18n = { getSystemLanguage: () => 'en-US' };
      export const util = {}, cryptoFramework = {}, socket = {}, connection = {}, cert = {}, rcp = {}, hilog = { error() {} };
      export const args = {}, suites = [], TEST_MODULE = 'entry_test', nativeTestContext = {}, bindNativeTestContext = () => {};
      export const launches = [], abilityDelegatorRegistry = {
        getArguments: () => ({ parameters: args, bundleName: 'test' }),
        getAbilityDelegator: () => ({ startAbility: want => launches.push(want) })
      };
      export const fixtureArgument = key => args[key] || args['-s ' + key] || '';
      export class UIAbility {}
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export const describe = name => suites.push(name), it = {}, expect = {}, http = {}, fileIo = {}, ConfigurationConstant = {};
      export const TestRunner = {}, Driver = {}, ON = {}, On = {}, Component = {}, MatchPattern = {};
      export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
      export const wave79CoreTests = {}, wave79VisualTests = {};
      export default undefined;
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
    return next(url, context);
  }
});
const { args, suites, launches, bundleManager, cryptoFramework, socket, util } = await import('wave82:platform');
const { launchMockHubAbility } = await import('../entry/src/ohosTest/ets/test/MockHubHarness.ets');
const { assertMockPlanMode } = await import('../entry/src/ohosTest/ets/test/PlanOwnerConfirmE2E.test.ets');
const { isDebugAppBuild, isDebugLoopbackMockUrl, parseDebugMockHubLaunch } =
  await import('../entry/src/main/ets/platform/DebugMockHubLaunch.ets');
const { EndpointConfig, HubTransport } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
hooks.deregister();

function build(debug) {
  bundleManager.getBundleInfoForSelfSync = flag => ({
    versionName: '1', versionCode: 1,
    appInfo: flag === bundleManager.BundleFlag.GET_BUNDLE_INFO_WITH_APPLICATION ? { debug } : undefined
  });
}
function mockTransport(url) {
  const config = new EndpointConfig(url, '', 'mock', '');
  config.debugLoopbackMock = true;
  return new HubTransport(config);
}

test('the bundle debug bit and explicit endpoint opt-in are both required for loopback credentials', () => {
  bundleManager.getBundleInfoForSelfSync = () => { throw new Error('no application info'); };
  assert.equal(isDebugAppBuild(), false);
  assert.equal(isDebugLoopbackMockUrl(base), false);
  assert.throws(() => mockTransport(base), /credentials_require_https/);
  for (const debug of [false, undefined, 'true', 1]) {
    build(debug);
    assert.equal(isDebugAppBuild(), false);
    assert.throws(() => mockTransport(base), /credentials_require_https/);
  }
  build(true);
  assert.equal(isDebugAppBuild(), true);
  assert.throws(() => new HubTransport(new EndpointConfig(base, '', 'mock', '')), /credentials_require_https/);
  assert.throws(() => mockTransport('http://example.invalid:18088'), /credentials_require_https/);
  for (const url of lanUrls) assert.throws(() => mockTransport(url), /credentials_require_https/);
  assert.throws(() => mockTransport('http://127.1:18088'), /credentials_require_https/);
  assert.throws(() => mockTransport('http://127.0.0.1:018088'), /credentials_require_https/);
  const root = mockTransport(base);
  root.stream('/api/v1/ws').close();
  build(false);
  assert.throws(() => root.stream('/api/v1/ws'), /credentials_require_https/);
  root.close();
});

test('debug Wants accept only strict loopback URLs, a bounded token and supported presentation options', () => {
  assert.equal(isDebugLoopbackMockUrl(base, false), false);
  assert.equal(parseDebugMockHubLaunch({ mockHubUrl: base }, false), undefined);
  assert.equal(parseDebugMockHubLaunch({}, true), undefined);
  for (const url of [
    ...lanUrls, 'http://localhost:18088', 'http://0.0.0.0:18088', 'http://[::1]:18088',
    'http://example.invalid:18088', 'http://user:pass@127.0.0.1:18088', 'https://127.0.0.1:18088',
    'http://127.0.0.1:0', 'http://127.0.0.1:01', 'http://127.0.0.1:65536', 'http://127.0.0.1:99999',
    base + '?k=v', base + '/path?x', base + '/#frag', base + '@example.invalid', base + '\n'
  ]) {
    assert.equal(isDebugLoopbackMockUrl(url, true), false, url);
    assert.equal(parseDebugMockHubLaunch({ mockHubUrl: url }, true), undefined, url);
  }
  assert.equal(isDebugLoopbackMockUrl(base, true), true);
  assert.equal(isDebugLoopbackMockUrl('http://127.0.0.1:65535/mock', true), true);
  assert.equal(parseDebugMockHubLaunch({ mockHubUrl: base }, true).token, 'mock');
  for (const option of [{ mockHubToken: 'x'.repeat(129) }, { mockHubToken: 'mock\r\nx' }, { mockHubToken: 1 },
    { mockAppearance: 'system' }, { mockLanguage: 'ja' }, { mockSection: 'settings' }]) {
    assert.equal(parseDebugMockHubLaunch({ mockHubUrl: base, ...option }, true), undefined);
  }
});

test('the harness sends light and dark EntryAbility Wants that the gated parser can consume', async () => {
  args.mockHubUrl = base;
  args.mockHubToken = 'x'.repeat(128);
  for (const [appearance, mode, language] of [['light', 1, 'en-US'], ['dark', 2, 'zh-CN']]) {
    await launchMockHubAbility({ appearance, language });
    const want = launches.shift();
    assert.equal(want.abilityName, 'EntryAbility');
    assert.equal(want.moduleName, 'entry');
    assert.equal(parseDebugMockHubLaunch(want.parameters, false), undefined);
    const spec = parseDebugMockHubLaunch(want.parameters, true);
    assert.equal(spec.url, base);
    assert.equal(spec.token, args.mockHubToken);
    assert.equal(spec.appearance, mode);
    assert.equal(spec.language, language);
    assert.equal(spec.section, 'assistant');
  }
  args.mockHubUrl = args.mockHubToken = '';
});

test('aa suite selection enters only the requested Hypium suite through TestAbility', () => {
  for (const [key, value, suite] of [['mockHubSuite', 'smoke', 'MockHubHarnessSmoke'],
    ['mockHubSmoke', '1', 'MockHubHarnessSmoke'], ['mockHubSuite', 'planOwnerConfirm', 'PlanOwnerConfirmE2E']]) {
    args['-s ' + key] = value;
    new TestAbility().onCreate();
    assert.deepEqual(suites.splice(0), [suite]);
    args['-s ' + key] = '';
  }
  args['-s mockHubSuite'] = 'typo';
  assert.throws(() => new TestAbility().onCreate(), /Unsupported mockHubSuite/);
  args['-s mockHubSuite'] = '';
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /mockHubSuite|mockHubSmoke|PlanOwnerConfirmE2E/);
});

test('an explicit mockPlanMode is required, must match the permission preview, and cannot fall back to auto-detection', () => {
  for (const confirmable of [true, false]) {
    args['-s mockPlanMode'] = '';
    assert.throws(() => assertMockPlanMode(confirmable), /Expected -s mockPlanMode/);
    args['-s mockPlanMode'] = confirmable ? 'confirmable' : 'plain';
    assertMockPlanMode(confirmable);
    assert.throws(() => assertMockPlanMode(!confirmable), /contradicts mockPlanMode/);
    args['-s mockPlanMode'] = 'typo';
    assert.throws(() => assertMockPlanMode(confirmable), /Unsupported mockPlanMode/);
  }
  args['-s mockPlanMode'] = '';
});

async function startHub(t, mode) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', MOCK_TASKS: '1', MOCK_PLAN_UNVERIFIED: mode },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  const lines = createInterface({ input: child.stdout });
  const connection = {};
  t.after(async () => {
    lines.close();
    connection.stream?.close();
    await connection.closed;
    if (child.exitCode === null && child.signalCode === null) {
      const exited = once(child, 'exit');
      child.kill();
      await exited;
    }
  });
  const timeout = setTimeout(() => lines.close(), 20000);
  try {
    for await (const line of lines) {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) {
        const url = 'http://' + match[1];
        await verifyHello(connection, url);
        return url;
      }
    }
    assert.fail('Mock Hub did not announce a loopback port');
  } finally { clearTimeout(timeout); }
}

// Adapt NetworkKit to Node TCP. HubTransport performs the real upgrade, authentication and frame parsing.
async function verifyHello(connection, url) {
  build(true);
  socket.constructTCPSocketInstance = () => {
    const tcp = new Socket();
    connection.closed = new Promise(resolve => tcp.once('close', resolve));
    tcp.on('data', chunk => tcp.emit('message', { message: Uint8Array.from(chunk).buffer }));
    return {
      on: tcp.on.bind(tcp), off: tcp.off.bind(tcp),
      connect: ({ address }) => once(tcp.connect(address.port, address.address), 'connect'),
      async send({ data }) { tcp.write(typeof data === 'string' ? data : Buffer.from(data)); },
      async close() { tcp.destroy(); }
    };
  };
  cryptoFramework.createRandom = () => ({ generateRandom: size => ({ data: randomBytes(size) }) });
  cryptoFramework.createMd = name => {
    const hash = createHash(name);
    return { update: ({ data }) => hash.update(data), digest: () => ({ data: hash.digest() }) };
  };
  util.TextEncoder = class { encodeInto(text) { return new TextEncoder().encode(text); } };
  util.TextDecoder = { create: (name, options) => ({ decodeToString: bytes => new TextDecoder(name, options).decode(bytes) }) };
  util.Base64Helper = class { encodeToStringSync(bytes) { return bytes.toString('base64'); } };
  // Keep reading the initial machines, sessions and interactions while the HTTP checks run.
  const stream = mockTransport(url);
  connection.stream = stream;
  const hello = Promise.withResolvers();
  const timer = setTimeout(() => hello.reject(new Error('No mock Hub hello')), 10000);
  try {
    const [event] = await Promise.all([hello.promise, stream.connect(text => {
      const message = JSON.parse(text);
      if (message.type === 'hello') hello.resolve(message);
    }, (state, error) => { if (state === 'offline') hello.reject(error); })]);
    assert.ok(event.hub_id);
    assert.ok(event.features.includes('permissions.task-plan-preview'));
  } finally { clearTimeout(timer); }
}

for (const mode of ['1', 'plain']) {
  test(`live mock Hub: MOCK_PLAN_UNVERIFIED=${mode} advertises and enforces the permission preview`, async t => {
    const url = await startHub(t, mode);
    async function call(path, body, status = 200) {
      const response = await fetch(url + path, {
        method: body === undefined ? 'GET' : 'POST', headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' },
        body: JSON.stringify(body), signal: AbortSignal.timeout(10000)
      });
      assert.equal(response.status, status, path);
      return response.json();
    }
    const roster = await call('/api/v1/managers');
    const manager = resolveManagerScope('', roster.default, roster.managers.map(row => row.id));
    const main = mainConversationData(await call('/api/v1/assistant?manager=' + encodeURIComponent(manager)));
    assert.ok(main?.session_id);
    const feedPath = buildConversationFeedPath(main.session_id, manager);
    const feed = await call(feedPath);
    assert.ok(feed.items.some(item => item.id === 'feed_m9' && item.kind === 'plan' && item.ref === 'plan_mock_3'));
    assert.equal(feed.plans.plan_mock_3.tasks[0].title, '清理旧的发布脚本'); // i18n-ignore: mock task
    async function assertStarts(all, reviewed = all, legacyAttempts = 0) {
      assert.deepEqual(await call('/mock/plan-starts'), { requests: all });
      assert.deepEqual(await call('/mock/plan-unverified/starts'), { requests: reviewed, legacy_attempts: legacyAttempts });
    }
    const { permissions } = await call(plan + '/permission-preview', {});
    assert.equal(permissions.length, 1);
    assert.equal(permissions[0].reason, 'unverified');
    assert.equal(permissions[0].owner_confirmable ?? false, mode === '1');
    assert.ok(permissions[0].revision);
    const rejected = await call(plan + '/permission-start', { permissions }, 409);
    assert.equal(rejected.code, 'permission_preview_changed');
    await assertStarts([]);
    const confirmed = { permissions, confirm_unverified: [0] };
    if (mode === 'plain') {
      await call(plan + '/permission-start', confirmed, 409);
      await call('/mock/plan-unverified/reset', { multi: true }, 400);
      await assertStarts([]);
      return;
    }
    await call(plan + '/permission-start', confirmed);
    await assertStarts([confirmed]);
    await call(plan + '/start', confirmed, 409);
    await assertStarts([confirmed], [confirmed], 1);
    await call('/mock/plan-unverified/reset', { multi: true });
    await assertStarts([]);
    assert.equal((await call(plan)).plan.tasks.length, 2);
    assert.equal((await call(feedPath)).plans.plan_mock_3.tasks.length, 2);
    const multi = await call(plan + '/permission-preview', {});
    assert.equal(multi.permissions.length, 2);
    assert.equal(multi.ready_count, 1);
    await call(plan + '/permission-start', confirmed, 409); // stale single-row snapshot
    await assertStarts([]);
    const tray = { permissions: multi.permissions, confirm_unverified: [0] };
    await call(plan + '/permission-start', tray);
    await assertStarts([tray]);
    assert.equal((await call('/mock/reset')).ok, true);
    await assertStarts([]);
    await call('/mock/plan-unverified/reset', { multi: false });
    assert.equal((await call(plan)).plan.tasks.length, 1);
    await assertStarts([]);
    // Even a byte-for-byte reviewed payload on /start must not count as a permission-start.
    await call(plan + '/start', confirmed);
    await assertStarts([confirmed], [], 1);
    assert.equal((await call('/mock/reset')).ok, true);
    assert.equal((await call(plan)).plan.state, 'open');
    await assertStarts([]);
  });
}

test('a cold mock window never supplies the health store when the normal client takes over', async t => {
  const { makeClient } = await import('./support/device-runtime.mjs');
  const { DeviceFeatures } = await import('../entry/src/main/ets/models/DeviceFeatures.ets');
  const device = new DeviceFeatures();
  t.after(() => device.background());
  const debugWindow = makeClient().model, normalClient = makeClient().model;
  debugWindow.isDetached = () => true;
  debugWindow.profile.debugMock = true;
  const ephemeral = { closed: false }, persistent = {};
  debugWindow.healthSnapshotBacking = () => ephemeral;
  normalClient.healthSnapshotBacking = () => persistent;
  device.bind(debugWindow, {}, () => {});
  assert.equal(device.healthStoreBacking, undefined);
  ephemeral.closed = true;
  device.bind(normalClient, {}, () => {});
  assert.equal(device.healthStoreBacking, persistent);

  const override = {};
  device.setHealthSnapshotStore(override);
  device.bind(normalClient, {}, () => {});
  assert.equal(device.healthStoreBacking, override);
});

test('the Harmony shell and conversation stay under their line budgets', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
