import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  ANTHROPIC_OFFICIAL_URL,
  ASSIGN_PURPOSES,
  RESERVED_LAUNCHER_NAMES,
  validateLauncherName,
  launcherNameProblem,
  extractUrlHost,
  isHttpUrl,
  groupLaunchersForDirectory,
  deriveProxyMode,
  proxyValues,
  validateProxyServer,
  buildProbePayload,
  buildPresetSavePayload,
  buildLauncherSavePayload,
  formatAssignSummary,
  parseLauncherQuota,
  parseLauncherView,
  defaultProviderScopeState,
  cloneScopeState,
  toggleScopeMachine,
  choosableScopeMachines
} from '../entry/src/main/ets/core/ProviderWizard.ts';

const stubs = new Map([
  ['pw-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed'); this.status = status; this.code = code;
        this.resultUnknown = resultUnknown; this.resultPending = resultPending;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['pw-stub:local-store', 'export class LocalStore {}'],
  ['pw-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['pw-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/ChatForwardWire') {
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'pw-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'pw-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'pw-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'pw-stub:arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const etsUrl = new URL(specifier.endsWith('.ets') || specifier.endsWith('.ts') ? specifier : specifier + '.ets', context.parentURL);
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { AdminWorkspace } = await import('../entry/src/main/ets/models/AdminWorkspace.ets');

test('ProviderWizard.ts contains zero any/unknown type annotations', () => {
  const src = readFileSync(new URL('../entry/src/main/ets/core/ProviderWizard.ts', import.meta.url), 'utf8');
  assert.doesNotMatch(src, /:\s*(any|unknown)\b|<any>|<unknown>|\bas\s+(any|unknown)\b/);
});

test('validateLauncherName enforces regex and reserved words', () => {
  assert.equal(validateLauncherName('jv_glm-1').valid, true);
  assert.equal(validateLauncherName('_private').valid, true);
  assert.equal(validateLauncherName('9bad').valid, false);
  assert.equal(validateLauncherName('-bad').valid, false);
  assert.equal(validateLauncherName('bad space').valid, false);
  assert.equal(launcherNameProblem(''), '');

  for (const name of RESERVED_LAUNCHER_NAMES) {
    const res = validateLauncherName(name);
    assert.equal(res.valid, false, `${name} must be rejected`);
    assert.ok(res.problem.includes(name));
  }
});

test('groupLaunchersForDirectory groups managed, rcFiles, onPath, builtin, hidden and filters by query', () => {
  const launchers = [
    { name: 'jv_glm', display_name: 'Zhipu GLM', source: 'persona', model: 'glm-5', base_url: 'https://open.bigmodel.cn', machines: ['m1'] },
    { name: 'work-rc', source: 'zshrc', rc_files: ['~/.zshrc'], model: 'sonnet', machines: ['m1'] },
    { name: 'bash-rc', source: 'zshrc', rc_files: ['~/.bashrc'], model: 'opus', machines: ['m2'] },
    { name: 'hidden-rc', source: 'zshrc', hidden: true, model: 'haiku', machines: ['m1'] },
    { name: 'wrapper', source: 'path', model: 'claude-4', machines: ['m1'] },
    { name: 'claude', source: 'builtin', machines: ['m1', 'm2'] }
  ];
  const grouped = groupLaunchersForDirectory(launchers, '', { m1: 'Studio Mac', m2: 'Linux Box' });
  assert.deepEqual(grouped.managed.map((l) => l.name), ['jv_glm']);
  assert.deepEqual(grouped.rcFiles.map((g) => g.file), ['~/.bashrc', '~/.zshrc']);
  assert.deepEqual(grouped.onPath.map((l) => l.name), ['wrapper']);
  assert.deepEqual(grouped.builtin.map((l) => l.name), ['claude']);
  assert.deepEqual(grouped.hidden.map((l) => l.name), ['hidden-rc']);
  assert.equal(grouped.totalMatched, 6);

  const byMachine = groupLaunchersForDirectory(launchers, 'linux', { m1: 'Studio Mac', m2: 'Linux Box' });
  assert.deepEqual(byMachine.rcFiles.map((g) => g.file), ['~/.bashrc']);
  assert.deepEqual(byMachine.builtin.map((l) => l.name), ['claude']);
  assert.equal(byMachine.managed.length, 0);

  const byHidden = groupLaunchersForDirectory(launchers, 'haiku');
  assert.deepEqual(byHidden.hidden.map((l) => l.name), ['hidden-rc']);
  assert.equal(byHidden.totalMatched, 1);
});

test('deriveProxyMode, proxyValues, and validateProxyServer match hub rules and reject URL credentials', () => {
  assert.equal(deriveProxyMode('', '.corp.example', 'gateway.example.com'), 'follow');
  assert.equal(deriveProxyMode('', '*', 'gateway.example.com'), 'follow');
  assert.equal(deriveProxyMode('', 'Gateway.example.com', 'gateway.example.com'), 'direct');
  assert.equal(deriveProxyMode('http://127.0.0.1:7890', 'localhost', 'gateway.example.com'), 'manual');

  assert.deepEqual(proxyValues('follow', 'http://127.0.0.1:7890', ' localhost ', 'gateway.example.com'), {
    proxy: '',
    no_proxy: 'localhost'
  });
  assert.deepEqual(proxyValues('direct', 'http://127.0.0.1:7890', 'localhost', 'Gateway.example.com'), {
    proxy: '',
    no_proxy: 'gateway.example.com'
  });
  assert.deepEqual(proxyValues('manual', ' socks5h://127.0.0.1:1080 ', ' localhost ', 'gateway.example.com'), {
    proxy: 'socks5h://127.0.0.1:1080',
    no_proxy: 'localhost'
  });

  for (const bad of ['', '127.0.0.1:7890', 'ftp://127.0.0.1:21', 'http://', 'http://user:secret@127.0.0.1:7890', 'http://user@127.0.0.1:7890']) {
    assert.equal(validateProxyServer(bad, 'manual').valid, false, `${bad} should fail`);
  }
  for (const good of ['http://127.0.0.1:7890', 'HTTPS://proxy.example.com', 'socks5://127.0.0.1:1080', 'socks5h://[::1]:1080', 'http://:8080']) {
    assert.equal(validateProxyServer(good, 'manual').valid, true, `${good} should pass`);
  }
  assert.equal(validateProxyServer('http://user:secret@127.0.0.1:7890', 'follow').valid, true);
});

test('validateProxyServer, isHttpUrl, and extractUrlHost reject bad IPv6 ports, whitespace/control chars, and malformed hosts', () => {
  for (const badProxy of [
    'socks5h://[::1]:0',
    'socks5h://[::1]:99999',
    'http://[not-ipv6]:8080',
    'http://127.0.0.1:7890/bad\nexport X=1',
    'http://127.0.0.1:7890 extra',
    'http://127.0.0.1:7890/\u0000',
    'http://evil.example\\@127.0.0.1:7890'
  ]) {
    assert.equal(validateProxyServer(badProxy, 'manual').valid, false, `expected rejected proxy: ${badProxy}`);
  }
  assert.equal(validateProxyServer('socks5h://[2001:db8::1]:1080', 'manual').valid, true);

  assert.equal(isHttpUrl('https://api.example.com/v1'), true);
  assert.equal(isHttpUrl('http://127.0.0.1:8080/v1'), true);
  assert.equal(isHttpUrl('https://[::1]:8443/v1'), true);
  assert.equal(extractUrlHost('https://API.Example.com:8443/v1'), 'api.example.com');
  assert.equal(extractUrlHost('https://[::1]:8443/v1'), '::1');

  for (const badUrl of [
    'https://example.com bad',
    'https://example.com\nexport X=1',
    'https://bad host/v1',
    'https://:443/v1',
    'https://example.com:99999/v1',
    'https://example.com:0/v1',
    'https://[::1]:99999/v1',
    'https://example.com\\@evil.example/v1'
  ]) {
    assert.equal(isHttpUrl(badUrl), false, `expected rejected HTTP URL: ${badUrl}`);
  }
});

test('buildProbePayload, buildPresetSavePayload, and buildLauncherSavePayload construct exact wire payloads', () => {
  const probeRef = buildProbePayload({
    preset: 'builtin/zhipu',
    auth: 'api_key',
    apiKey: 'op://vault/key',
    apiKeyByReference: true
  });
  assert.equal(Object.hasOwn(probeRef, 'api_key'), false);

  const probeLive = buildProbePayload({
    baseUrl: 'https://gateway.example.com',
    auth: 'bearer',
    apiKey: ' sk-test-12345678 ',
    model: 'glm-5'
  });
  assert.deepEqual(probeLive, {
    base_url: 'https://gateway.example.com',
    auth: 'bearer',
    api_key: 'sk-test-12345678',
    model: 'glm-5'
  });

  const preset = {
    id: 'builtin/zhipu',
    plugin: 'builtin',
    name: 'Zhipu',
    kind: 'launcher',
    base_url: 'https://open.bigmodel.cn',
    model: 'glm-5',
    auth: 'api_key'
  };
  const presetPayload = buildPresetSavePayload({
    preset,
    key: ' sk-live-secret ',
    name: 'jv_glm',
    displayName: 'Zhipu GLM',
    model: 'glm-5',
    assign: true
  });
  assert.equal(presetPayload.preset, 'builtin/zhipu');
  assert.equal(presetPayload.api_key, 'sk-live-secret');
  assert.equal(presetPayload.model, '');
  assert.deepEqual(presetPayload.assign, ASSIGN_PURPOSES);

  const presetRefPayload = buildPresetSavePayload({
    preset,
    key: 'op://vault/zhipu',
    keyByReference: true,
    assign: false
  });
  assert.equal(presetRefPayload.api_key_reference, 'op://vault/zhipu');
  assert.equal(Object.hasOwn(presetRefPayload, 'api_key'), false);
  assert.equal(Object.hasOwn(presetRefPayload, 'assign'), false);

  const existing = parseLauncherView({
    name: 'jv_glm',
    source: 'persona',
    kind: 'launcher',
    api: 'messages',
    agent: 'codex',
    base_url: 'https://gateway.example.com',
    model: 'glm-5',
    has_key: true,
    has_headers: true,
    args: ['--flag']
  });
  const editPayload = buildLauncherSavePayload({
    existing,
    name: 'jv_glm',
    kind: 'anthropic',
    baseUrl: 'https://ignored.example.com',
    auth: 'bearer',
    models: [{ id: 'glm-5', context_window: 200000 }],
    defaultModel: 'glm-5',
    proxyMode: 'direct',
    clearHeaders: false,
    clearEnv: true
  });
  assert.equal(editPayload.base_url, ANTHROPIC_OFFICIAL_URL);
  assert.equal(editPayload.auth, 'api_key');
  assert.equal(editPayload.agent, 'codex');
  assert.deepEqual(editPayload.args, ['--flag']);
  assert.equal(editPayload.no_proxy, 'api.anthropic.com');
  assert.equal(Object.hasOwn(editPayload, 'headers'), false);
  assert.equal(editPayload.env, '');
  assert.equal(Object.hasOwn(editPayload, 'api_key'), false);
});

test('formatAssignSummary and parseLauncherQuota handle server answers', () => {
  assert.deepEqual(formatAssignSummary({ assigned: ['assistant', 'agent.new'], kept: [] }, true), {
    assigned: 'The main conversation and new agents now use it.',
    kept: []
  });
  const partial = formatAssignSummary({
    assigned: ['assistant'],
    kept: [{ purpose: 'agent.new', reason: 'customized' }]
  }, true);
  assert.equal(partial.assigned, 'Main Chat now uses it.');
  assert.deepEqual(partial.kept, ['New agents unchanged: you had changed it, so your choice stays.']);

  const quota = parseLauncherQuota({
    machine: 'demo-mac',
    checked_at: '2026-12-03T09:00:00Z',
    quota: {
      gateway: 'zhipu',
      gateway_name: 'Zhipu GLM',
      key_name: 'team-key',
      budget: [{ label: 'Monthly', used: 42, limit: 100, unit: 'usd', used_ratio: 0.42 }],
      pools: [{ name: 'Primary', state: 'available', windows: [{ label: '5h', used_ratio: 0.25 }] }],
      usage: [{ label: 'Today', period: 'day', requests: 120, tokens: 45000, cost_usd: 1.25 }]
    }
  });
  assert.ok(quota);
  assert.equal(quota.quota?.gateway_name, 'Zhipu GLM');
  assert.equal(quota.quota?.budget?.[0].limit, 100);
  assert.equal(quota.quota?.pools?.[0].windows?.[0].used_ratio, 0.25);
  assert.equal(quota.quota?.usage?.[0].requests, 120);
});

test('DemoRepository and AdminWorkspace support launchers sync, probe, discover, quota, restore, and readiness', async () => {
  const repo = new DemoRepository();
  const client = {
    profile: { id: 'demo', manager: 'demo' },
    connected: true,
    demo: true,
    features: repo.features,
    machines: [],
    scope: () => 'demo:demo',
    connectionGeneration: () => 1,
    owns: (gen, scope) => gen === 1 && scope === 'demo:demo',
    operationBlocked: () => false,
    repo: () => repo,
    loadView: async () => '',
    viewRevision: () => 0,
    saveView: async () => {}
  };

  const ws = new AdminWorkspace();
  await ws.open(client, 'launchers', true);
  assert.ok(ws.launchers.length >= 4);
  assert.equal(ws.launchersSync.length, 1);
  assert.equal(ws.launchersSync[0].state, 'ok');
  assert.ok(ws.presets.length >= 3);

  // Restore hidden launcher cc_old
  assert.equal(await ws.restoreLauncher(ws.capture('/api/v1/launchers/cc_old/restore'), 'cc_old'), true);
  assert.equal(ws.launchers.find((l) => l.name === 'cc_old')?.hidden, false);

  // Probe ok, bad key, and region_blocked
  const okProbe = await ws.testLauncherProbe(ws.capture(), { preset: 'builtin/zhipu', api_key: 'sk-valid-0123456789' });
  assert.equal(okProbe?.ok, true);
  const badProbe = await ws.testLauncherProbe(ws.capture(), { preset: 'builtin/zhipu', api_key: 'sk-bad-key-1234' });
  assert.equal(badProbe?.ok, false);
  const blockedProbe = await ws.testLauncherProbe(ws.capture(), { preset: 'builtin/zhipu', api_key: 'sk-region-blocked' });
  assert.equal(blockedProbe?.ok, false);
  assert.equal(blockedProbe?.code, 'region_blocked');

  // Discover models
  const discovered = await ws.discoverLauncherModels(ws.capture(), { base_url: 'https://example.test', api_key: 'sk-12345678' });
  assert.ok(Array.isArray(discovered?.models) && discovered.models.length >= 2);

  // Quota
  const quotaRaw = await ws.loadLauncherQuota(ws.capture(), 'jv_glm');
  const quota = parseLauncherQuota(quotaRaw);
  assert.equal(quota?.quota?.gateway, 'jv_glm');

  // Assistant readiness probe
  const readiness = await ws.checkAssistantReadiness(ws.capture(), true);
  assert.equal(readiness?.claude_works, true);
  assert.equal(readiness?.probe?.ok, true);

  // Add preset with assign -> verify returned launcher + assigned
  const added = await ws.saveLauncherWizard(
    ws.capture('/api/v1/launchers'),
    { preset: 'builtin/deepseek', api_key: 'sk-deepseek-01234567', assign: ['assistant', 'agent.new'] },
    true
  );
  assert.equal(added?.launcher?.name, 'deepseek');
  assert.deepEqual(added?.assigned, ['assistant', 'agent.new']);
  // Ensure secret is never exposed in launcher list/detail
  assert.equal(Object.hasOwn(added?.launcher || {}, 'api_key'), false);
  ws.hide();
});

test('ProviderWizardSheet, ModelLaunchersDirectory, AdminWorkspacePage invariants, and 4-locale catalogs hold', () => {
  const wizardSrc = readFileSync(new URL('../entry/src/main/ets/components/ProviderWizardSheet.ets', import.meta.url), 'utf8');
  const dirSrc = readFileSync(new URL('../entry/src/main/ets/components/ModelLaunchersDirectory.ets', import.meta.url), 'utf8');
  const adminPageSrc = readFileSync(new URL('../entry/src/main/ets/components/AdminWorkspacePage.ets', import.meta.url), 'utf8');

  // Zero hardcoded hex colors
  assert.doesNotMatch(wizardSrc, /#[0-9a-fA-F]{3,8}\b/);
  assert.doesNotMatch(dirSrc, /#[0-9a-fA-F]{3,8}\b/);

  // Secret fields use InputType.Password and never call saveView or log
  assert.match(wizardSrc, /InputType\.Password/);
  assert.doesNotMatch(wizardSrc, /saveView|console\.log|hilog/);

  // Required wizard IDs
  for (const id of [
    'wizard.step', 'wizard.back', 'wizard.next', 'wizard.save', 'wizard.done',
    'wizard.preset.', 'wizard.kind.custom', 'wizard.kind.import',
    'wizard.path.claude', 'wizard.claude.try', 'wizard.claude.result', 'wizard.path.get',
    'wizard.preset.key', 'wizard.preset.retest', 'wizard.preset.other', 'wizard.assign', 'wizard.preset.more',
    'wizard.name', 'wizard.url', 'wizard.key', 'wizard.test', 'wizard.testResult',
    'wizard.discover', 'wizard.model.', 'wizard.default', 'wizard.advanced', 'wizard.doneResult'
  ]) {
    assert.ok(wizardSrc.includes(id), `Missing ID ${id} in ProviderWizardSheet.ets`);
  }

  // Required directory IDs
  for (const id of [
    'launchers.search', 'launchers.add', 'launchers.hidden.toggle', 'launcher.row.',
    'launcher.detail', 'launcher.detail.edit', 'launcher.detail.check', 'launcher.detail.restore', 'launcher.detail.delete'
  ]) {
    assert.ok(dirSrc.includes(id), `Missing ID ${id} in ModelLaunchersDirectory.ets`);
  }

  // AdminWorkspacePage integration & test invariants preserved
  assert.match(adminPageSrc, /ModelLaunchersDirectory\(/);
  assert.match(adminPageSrc, /private launcherAgent\(\): string/);
  assert.match(adminPageSrc, /admin\.launcher\.edit\.base_url/);
  assert.match(adminPageSrc, /@Monitor\('refreshRevision'\)/);

  // 4-locale provider_wizard.json completeness
  const usedKeys = new Set([
    ...[...wizardSrc.matchAll(/tr\('([a-z0-9_]+)'\)/g)].map((m) => m[1]),
    ...[...dirSrc.matchAll(/tr\('([a-z0-9_]+)'\)/g)].map((m) => m[1])
  ].filter((k) => k.startsWith('pw_')));
  assert.ok(usedKeys.size > 40);

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(
      readFileSync(new URL(`../entry/src/main/resources/${locale}/element/provider_wizard.json`, import.meta.url), 'utf8')
    );
    const names = new Set(json.string.map((entry) => entry.name));
    for (const k of usedKeys) {
      assert.ok(names.has(k), `${locale}/element/provider_wizard.json missing key ${k}`);
    }
  }

  // Review regression guards: top-level @Local scopeState reassignment and selected-machine picker UI
  assert.doesNotMatch(wizardSrc, /this\.scopeState\.share\s*=[^=]/);
  assert.ok(wizardSrc.includes('wizard.scope.share'));
  assert.ok(wizardSrc.includes('wizard.scope.machine.'));
  assert.ok(wizardSrc.includes('wizard.scope.problem'));
  assert.doesNotMatch(dirSrc, /\}\s*\)\s*\.bindSheet\(/, 'ModelLaunchersDirectory must not chain two .bindSheet() modifiers on the same ArkUI node');

  const s0 = defaultProviderScopeState();
  const s1 = cloneScopeState(s0, { share: 'selected' });
  assert.notEqual(s1, s0);
  assert.equal(s1.share, 'selected');
  const s2 = toggleScopeMachine(s1, 'm1');
  assert.deepEqual(s2.machines, ['m1']);
  const s3 = toggleScopeMachine(s2, 'm1');
  assert.deepEqual(s3.machines, []);
  const choosable = choosableScopeMachines(
    [{ id: 'm1', name: 'Mac', pending: false }, { id: 'm2', name: 'Pending', pending: true }],
    ['m2', 'm3']
  );
  assert.deepEqual(choosable.map((m) => m.id), ['m1', 'm2', 'm3']);
});
