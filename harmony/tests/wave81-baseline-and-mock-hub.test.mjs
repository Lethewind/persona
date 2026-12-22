import assert from 'node:assert/strict';
import { spawn, execFileSync } from 'node:child_process';
import { once } from 'node:events';
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const native = '../entry/src/ohosTest/ets/';
const harness = read(native + 'test/MockHubHarness.ets');

// Execute the actual smoke suite and its selector. Only replace SDK calls and aa arguments.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('/MockHubHarness')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (specifier.startsWith('@') || /\/(NativeTransport.test|NativeContext)$/.test(specifier)) {
      return { url: 'wave81:platform', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave81:platform') return { format: 'module', shortCircuit: true, source: `
      import assert from 'node:assert/strict';
      export const abilityDelegatorRegistry = {}, TestRunner = {}, TEST_MODULE = 'entry_test';
      export const args = {}, fixtureArgument = key => args[key] || '';
      export const http = { RequestMethod: { GET: 'GET', POST: 'POST' }, HttpDataType: { STRING: 0 } };
      export const cases = [], it = (name, flags, run) => cases.push(run);
      export function describe(name, register) { assert.equal(name, 'MockHubHarnessSmoke'); register(); }
      export const expect = value => ({ assertTrue() { assert.equal(value, true); } });
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
    return next(url, context);
  }
});
const { args, cases, http } = await import('wave81:platform');
const { registerMockHubSmoke } = await import('../entry/src/ohosTest/ets/testrunner/OpenHarmonyTestRunner.ets');
const api = await import('../entry/src/ohosTest/ets/test/MockHubHarness.ets');
hooks.deregister();

test('only an explicit mock Hub selection registers the smoke suite before the default suites', () => {
  const ability = read(native + 'testability/TestAbility.ets');
  assert.match(ability, /if \(registerMockHubSmoke\(classArg\)\) return;\s+if \(fixtureArgument\('coreReplay'\)/);
  assert.doesNotMatch(read(native + 'test/List.test.ets'), /MockHubHarness|mockHubSmoke/);
  assert.equal(registerMockHubSmoke(''), false);
  assert.equal(registerMockHubSmoke('Wave79CoreE2E'), false);
  assert.equal(registerMockHubSmoke('Wave79VisualAcceptance#example'), false);
  assert.equal(cases.length, 0);
  assert.equal(registerMockHubSmoke('MockHubHarnessSmoke#example'), true);
  assert.equal(cases.length, 1);
  cases.length = 0;
});

async function startHub(t) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', MOCK_TASKS: '1', MOCK_PLAN_UNVERIFIED: '1' },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  const lines = createInterface({ input: child.stdout });
  t.after(async () => {
    lines.close();
    if (child.exitCode === null && child.signalCode === null) {
      const exited = once(child, 'exit');
      child.kill();
      await exited;
    }
  });
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('Mock Hub startup timed out')), 20000);
    child.once('error', reject);
    child.once('exit', () => { clearTimeout(timer); reject(new Error('Mock Hub exited during startup')); });
    lines.on('line', line => {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) { clearTimeout(timer); resolve('http://' + match[1]); }
    });
  });
}

test('NetworkKit helpers run the smoke GETs and a permission preview against the authenticated Python mock', async t => {
  const base = await startHub(t);
  const calls = [];
  let destroyed = 0;
  http.createHttp = () => ({
    async request(url, options) {
      assert.equal(options.readTimeout, 10000);
      assert.equal(options.connectTimeout, 10000);
      assert.equal(options.usingCache, false);
      assert.equal(options.usingProxy, false);
      assert.equal(options.maxRedirects, 0);
      if (options.method === 'POST') assert.deepEqual(JSON.parse(options.extraData), { check: 'preview' });
      calls.push([options.method, new URL(url).pathname]);
      const response = await fetch(url, { method: options.method, headers: options.header, body: options.extraData });
      return { responseCode: response.status, result: await response.text() };
    },
    destroy() { destroyed++; }
  });
  args.mockHubSmoke = '1';
  assert.equal(registerMockHubSmoke(''), true);
  assert.equal(cases.length, 1);
  await assert.rejects(cases[0], assert.AssertionError);
  args.mockHubUrl = 'http://example.invalid:8080';
  await assert.rejects(api.mockHubGetJson('/api/v1/machines'), /loopback/);
  assert.equal(calls.length, 0);
  args.mockHubUrl = base + '///';
  assert.equal(api.mockHubBaseUrl(), base);
  assert.equal(api.mockHubToken(), 'mock');
  await cases[0]();
  assert.deepEqual(calls, [['GET', '/api/v1/machines'], ['GET', '/mock/plan-starts']]);
  const preview = await api.mockHubPostJson('/api/v1/task-plans/plan_mock_3/permission-preview', { check: 'preview' });
  assert.equal(preview.permissions[0].owner_confirmable, true);
  args.mockHubToken = 'wrong';
  await assert.rejects(api.mockHubGetJson('/api/v1/machines'), { message: 'Mock Hub HTTP 401' });
  assert.equal(destroyed, 4);
  http.createHttp = () => ({
    async request() { throw Object.assign(new Error('private request details'), { code: 2300028 }); },
    destroy() { destroyed++; }
  });
  await assert.rejects(api.mockHubGetJson('/api/v1/machines'), { message: 'Mock Hub network error 2300028' });
  assert.equal(destroyed, 5);
  assert.match(harness, /finally\s*\{\s*client\.destroy\(\)/);
  assert.doesNotMatch(harness, /\b(any|unknown|delete)\b|console\.|\?token=/);
});

test('the macOS harness owns its emulator, mock process, reverse port and crash delta', () => {
  const path = fileURLToPath(new URL('../scripts/run_mock_hub_ui_test.sh', import.meta.url));
  const script = readFileSync(path, 'utf8');
  assert.ok(statSync(path).mode & 0o111);
  execFileSync('/bin/bash', ['-n', path]);
  assert.match(script, /mkdir "\$lock_dir"[\s\S]*trap cleanup EXIT[\s\S]*mock_hub\.py[\s\S]*\[Empty\][\s\S]*-hdcPort "\$HDC_PORT" -bootMode coldboot -noWindow/);
  assert.match(script, /fport rm [^\n]+[\s\S]*kill "\$mock_pid"[\s\S]*if \$emulator_owned;[\s\S]*-stop "\$DEVICE_NAME"[\s\S]*elif \[\[ -n \$emulator_pid \]\];[\s\S]*kill -TERM "\$emulator_pid"[\s\S]*kill -KILL "\$emulator_pid"[\s\S]*rmdir "\$lock_dir"/);
  assert.match(script, /grep -Fx -- "\$EXPECTED_TARGET"[\s\S]*emulator_owned=true[\s\S]*bootevent\.boot\.completed[\s\S]*faults >"\$run\/before"[\s\S]*rport "tcp:\$MOCK_HUB_PORT" "tcp:\$MOCK_HUB_PORT"/);
  assert.match(script, /file send [^\n]+[\s\S]*bm install -p "\$remote" -r/);
  assert.match(script, /'-s', 'timeout', '90000', \*shlex\.split\(args\), '-s', 'mockHubUrl', url/);
  assert.match(script, /'force-stop'[\s\S]*timeout=120[\s\S]*OHOS_REPORT_RESULT:[\s\S]*faults >"\$run\/after"/);
  assert.match(script, /comm -13 "\$run\/before" "\$run\/after"[\s\S]*persona[\s\S]*FAULTLOGGER_CLEAN=true/);
  assert.doesNotMatch(script, /set -\w*x|\?token=|print\(result\.stdout|\beval\b|\/Users\//);
});

test('the macOS harness never invokes named -stop when emulator launch fails before target ownership', async t => {
  const dir = mkdtempSync(join(tmpdir(), 'wave81-harness-'));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const binDir = join(dir, 'bin');
  const hapRoot = join(dir, 'haps');
  const instanceDir = join(dir, 'instances', 'FakePhone');
  const imageRoot = join(dir, 'images');
  const logFile = join(dir, 'emulator.calls');
  mkdirSync(binDir, { recursive: true });
  mkdirSync(join(hapRoot, 'default'), { recursive: true });
  mkdirSync(join(hapRoot, 'ohosTest'), { recursive: true });
  mkdirSync(instanceDir, { recursive: true });
  mkdirSync(imageRoot, { recursive: true });
  writeFileSync(join(hapRoot, 'default', 'entry-default-unsigned.hap'), 'hap');
  writeFileSync(join(hapRoot, 'ohosTest', 'entry-ohosTest-unsigned.hap'), 'hap');
  writeFileSync(join(instanceDir, 'hardware-qemu.ini'), `disk.systemPartition.initPath=${imageRoot}/system-image/a\n`);

  const fakeHdc = join(binDir, 'hdc');
  writeFileSync(fakeHdc, '#!/bin/bash\nprintf "[Empty]\\n"\n');
  chmodSync(fakeHdc, 0o755);

  const fakeEmu = join(dir, 'fake-emulator');
  writeFileSync(fakeEmu, `#!/bin/bash\nprintf "%s\\n" "$*" >> "${logFile}"\nexit 1\n`);
  chmodSync(fakeEmu, 0o755);

  const scriptPath = fileURLToPath(new URL('../scripts/run_mock_hub_ui_test.sh', import.meta.url));
  const child = spawn('/bin/bash', [scriptPath], {
    env: {
      PATH: `${binDir}:${process.env.PATH}`,
      HOME: dir,
      EMULATOR: fakeEmu,
      INSTANCE_PATH: join(dir, 'instances'),
      IMAGE_ROOT: imageRoot,
      DEVICE_NAME: 'FakePhone',
      HAP_ROOT: hapRoot,
      MOCK_HUB_PORT: '18099',
      HDC_PORT: '15999'
    },
    stdio: ['ignore', 'pipe', 'pipe']
  });
  const [code] = await once(child, 'exit');
  assert.notEqual(code, 0);
  const calls = readFileSync(logFile, 'utf8');
  assert.match(calls, /-start FakePhone/);
  assert.doesNotMatch(calls, /-stop/);
});

test('the Harmony shell and conversation stay under their line budgets', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
