import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  buildModelDirectionPinRequest, buildModelOverrideRestoreRequest, buildModelSwitchAllRequest,
  canApplyModelSwitchResult, parseModelDirectionPins, parseModelInheritanceCatalog,
  parseModelSwitchAllResult, parseModelSwitchSources, requiresLegacyBackgroundSwitchConfirm
} from '../entry/src/main/ets/core/ModelSwitchAll.ts';
import {
  buildModelPickBody, buildModelPickPinBody, buildStrictSwitchRequest, isExplicitSwitchHandoffRequired
} from '../entry/src/main/ets/core/AssistantModelSwitchLogic.ts';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const native = '../entry/src/ohosTest/ets/';
const config = '/api/v1/model-config';
const control = '/mock/switch_all';

// Execute TestAbility and its real registration callback, not a copy of the suite-selection condition.
test('aa -s mockHubSuite modelCatalogSwitchAll reaches only the opt-in UI suite', async t => {
  const hooks = registerHooks({
    resolve(specifier, context, next) {
      if (specifier.startsWith('@') || specifier.endsWith('/NativeContext') ||
          (specifier.endsWith('.test') && !specifier.endsWith('/ModelCatalogSwitchAllE2E.test'))) {
        return { url: 'wave85:platform', shortCircuit: true };
      }
      if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url === 'wave85:platform') return { format: 'module', shortCircuit: true, source: `
        export const args = {}, suites = [], cases = [], TEST_MODULE = 'entry_test';
        export const fixtureArgument = key => args['-s ' + key] || '';
        export const abilityDelegatorRegistry = { getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({}) };
        export class UIAbility {}
        export const Hypium = { hypiumTest: (_, options, register) => register() };
        export function describe(name, register) { suites.push(name); register(); }
        export function it(name) { cases.push(name); }
        export const bindNativeTestContext = () => {}, ConfigurationConstant = {}, TestRunner = {}, http = {}, expect = {};
        export const Component = {}, Driver = {}, ON = {}, On = {}, wave79CoreTests = {}, wave79VisualTests = {};
        export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
        export default undefined;
      ` };
      if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')) };
      return next(url, context);
    }
  });
  t.after(() => hooks.deregister());
  const { args, suites, cases } = await import('wave85:platform');
  const { default: TestAbility } = await import(native + 'testability/TestAbility.ets');
  args['-s mockHubSuite'] = 'modelCatalogSwitchAll';
  new TestAbility().onCreate();
  assert.deepEqual(suites, ['ModelCatalogSwitchAllE2E']);
  assert.equal(cases.length, 2);
  assert.doesNotMatch(read(native + 'test/List.test.ets'), /mockHubSuite|ModelCatalogSwitchAll/);
});

async function startHub(t, flags) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, PORT: '0', MOCK_TASKS: '1', MOCK_DEVICE_TOKEN: 'mock', MOCK_MODELS_SECONDS: '0', ...flags },
    stdio: ['ignore', 'pipe', 'inherit']
  });
  const lines = createInterface({ input: child.stdout });
  const timeout = setTimeout(() => lines.close(), 20000);
  t.after(async () => {
    clearTimeout(timeout);
    lines.close();
    if (child.exitCode === null && child.signalCode === null) {
      const exited = once(child, 'exit');
      child.kill();
      await exited;
    }
  });
  for await (const line of lines) {
    const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
    if (!match) continue;
    clearTimeout(timeout);
    return async (path, method = 'GET', body, status = 200) => {
      const res = await fetch('http://' + match[1] + path, {
        method, headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' },
        body: JSON.stringify(body), signal: AbortSignal.timeout(10000)
      });
      assert.equal(res.status, status, `${method} ${path}: HTTP ${res.status}`);
      return res.json();
    };
  }
  assert.fail('Mock Hub did not announce a loopback port');
}

const live = { MOCK_SWITCH_ALL: '1', MOCK_MODEL_PICK: 'switch' };

test('purpose PATCH stores a provider and model, rejects stale revisions, and clears all overrides with null', async t => {
  const call = await startHub(t, live);
  const catalog = await call(config);
  assert.deepEqual(catalog.purposes.filter(p => p.uses).map(p => p.id), ['assistant', 'agent.new', 'kb', 'inbox.triage']);
  assert.ok(catalog.purposes[0].uses.length > 0);
  const provider = 'launcher.cc_main';
  assert.ok(catalog.providers.some(p => p.id === provider && !p.hidden));
  assert.ok((await call('/api/v1/launchers')).launchers.some(l => l.name === 'cc_main'));
  const { models } = await call(`${config}/providers/${provider}/models`);
  assert.equal(models.find(m => m.id === 'haiku').name, 'Haiku 5.5');
  const path = `${config}/purposes/assistant`;
  const original = (await call(path)).purpose;
  const patch = { revision: original.revision, provider, model: 'haiku', effort: null, permission_mode: null };
  const saved = (await call(path, 'PATCH', patch)).purpose;
  assert.equal(saved.revision, 1);
  assert.deepEqual(saved.override, { provider, model: 'haiku' });
  await call(path, 'PATCH', patch, 409);
  assert.deepEqual((await call(path)).purpose.effective, saved.override);
  const reset = { ...patch, revision: saved.revision, provider: null, model: null };
  await call(path, 'PATCH', reset);
  const restored = (await call(path)).purpose;
  assert.deepEqual(restored.override, {});
  assert.deepEqual(restored.effective, original.effective);
  assert.equal(restored.revision, 2);
  assert.deepEqual((await call(control)).requests, [patch, patch, reset].map(body => ({ route: 'PATCH purposes/assistant', body })));
  await call('/mock/reset');
  assert.deepEqual((await call(path)).purpose, original);
  assert.deepEqual((await call(control)).requests, []);
});

test('Switch-All uses advertised inheritance, explicit background opt-in, pinned exclusions, fresh preview and one-use restore', async t => {
  const call = await startHub(t, live);
  const catalog = async () => parseModelInheritanceCatalog((await call(config)).inheritance);
  const meta = await catalog();
  assert.equal(meta.switchAll, true);
  assert.equal(meta.overrideWrites, true);
  const sources = parseModelSwitchSources(await call(config + '/switch-sources'));
  assert.equal(sources.backgroundOptIn, true);
  assert.equal(requiresLegacyBackgroundSwitchConfirm(sources), false);
  const provider = 'launcher.codex', model = 'gpt-5.5-codex';
  assert.equal(sources.sources.find(s => s.provider === provider).models[0].id, model);
  const direction = 'dir-lead-beta';
  const pin = buildModelDirectionPinRequest(provider, model);
  const pins = config + '/direction-pins';
  await call(`${pins}/${direction}`, 'PUT', pin);
  assert.ok(parseModelDirectionPins(await call(pins)).pins.some(p => p.directionId === direction && p.model === model));
  const opts = { provider, model, expectedRevision: meta.overridesRevision, backgroundOptIn: sources.backgroundOptIn };
  const preview = buildModelSwitchAllRequest({ ...opts, dryRun: true });
  const route = config + '/switch-all';
  const result = parseModelSwitchAllResult(await call(route, 'POST', preview));
  assert.equal(canApplyModelSwitchResult(result, true, false, false, ''), true);
  assert.ok(result.skipped.some(s => s.id === direction && s.code === 'pinned_direction'));
  assert.equal((await catalog()).overridesRevision, 'rev-1');
  opts.includeBackground = true;
  await call(route, 'POST', buildModelSwitchAllRequest({ ...opts, dryRun: true }));
  await call(control + '?advance_revision=1');
  await call(route, 'POST', buildModelSwitchAllRequest({ ...opts, dryRun: false }), 409);
  opts.expectedRevision = (await catalog()).overridesRevision;
  assert.notEqual(opts.expectedRevision, meta.overridesRevision);
  await call(route, 'POST', buildModelSwitchAllRequest({ ...opts, dryRun: true }));
  const applied = parseModelSwitchAllResult(await call(route, 'POST', buildModelSwitchAllRequest({ ...opts, dryRun: false })));
  assert.equal(applied.applied, true);
  assert.equal((await catalog()).overridesRevision, applied.revision);
  const undo = buildModelOverrideRestoreRequest(applied.undoReceipt);
  const restore = config + '/overrides/restore';
  await call(restore, 'POST', undo);
  assert.equal((await catalog()).overridesRevision, 'rev-restored-1');
  const initial = { provider, model, expected_revision: 'rev-1', dry_run: true };
  const reviewed = { ...initial, include_background: true };
  const fresh = { ...reviewed, expected_revision: opts.expectedRevision };
  assert.deepEqual((await call(control)).requests, [
    { route: 'PUT direction-pin', direction, body: { provider, model } },
    ...[initial, reviewed, { ...reviewed, dry_run: false }, fresh, { ...fresh, dry_run: false }]
      .map(body => ({ route: 'POST switch-all', body })),
    { route: 'POST overrides/restore', body: { undo_receipt: 'mock-undo-receipt-1' } }
  ]);
  await call(restore, 'POST', undo, 400);
});

test('a 404 or ordinary 409 cannot authorize handoff; only an undelivered explicit 409 can open confirmation', async t => {
  const call = await startHub(t, live);
  const main = mainConversationData(await call('/api/v1/assistant'));
  const path = '/api/v1/assistant/conversations/' + main.session_id;
  const { enabled, epoch } = await call(`${path}/segments?machine_id=${main.machine_id}`);
  assert.equal(epoch, 1);
  assert.equal(main.machine_id, 'server');
  const listing = await call(`/api/v1/machines/${main.machine_id}/launchers/claude/models?purpose=assistant`);
  assert.ok(listing.models.some(m => m.id === 'haiku' && !m.efforts?.length));
  const pick = buildModelPickBody('claude', 'haiku', '', '', '', main.machine_id);
  assert.deepEqual(pick, { launcher: 'claude', model: 'haiku', machine_id: 'server' });
  const ordinary = await call(path + '/model', 'PUT', { launcher: 'far-gw' }, 409);
  assert.equal(isExplicitSwitchHandoffRequired(409, ordinary.code, ordinary.reason, ordinary.delivered, enabled), false);
  for (const status of [404, 409]) {
    await call(control + '?next_pick=' + status);
    const refusal = await call(path + '/model', 'PUT', pick, status);
    assert.equal(refusal.reason, 'explicit_switch_required');
    assert.equal(refusal.delivered, 'none');
    assert.equal(isExplicitSwitchHandoffRequired(status, refusal.code, refusal.reason, refusal.delivered, enabled), status === 409);
    assert.equal(isExplicitSwitchHandoffRequired(status, refusal.code, refusal.reason, refusal.delivered, false), false);
  }
  assert.deepEqual((await call(control)).requests, [404, 409].map(status => ({ route: 'PUT model', body: pick, status })));
  assert.deepEqual((await call('/mock/model_pick?refuse_next_switch=1')).switch_requests, []);
  const handoff = buildStrictSwitchRequest({ operationId: 'switch-1', expectedEpoch: epoch, launcher: pick.launcher,
    model: pick.model, machineId: main.machine_id, sourceMachineId: main.machine_id });
  assert.equal((await call(path + '/switch', 'POST', handoff, 409)).delivered, 'none');
  assert.deepEqual((await call('/mock/model_pick')).switch_requests, [handoff]);
  await call(path + '/model', 'PUT', pick);
  const pin = buildModelPickPinBody(true, main.machine_id);
  assert.deepEqual(pin, { pinned: true, machine_id: 'server' });
  const pinned = await call(path + '/model', 'PUT', pin);
  assert.deepEqual(pinned.model_pick, { launcher: 'claude', model: 'haiku', pinned: true });
  assert.deepEqual((await call('/mock/model_pick')).requests.at(-1), {
    method: 'PUT', session_id: main.session_id, pinned: true
  });
  assert.deepEqual(mainConversationData(await call('/api/v1/assistant')).model_pick, pinned.model_pick);
  await call(path + '/model', 'DELETE');
  await call(path + '/model', 'PUT', buildModelPickPinBody(true, main.machine_id), 400);
});

test('an older Hub does not advertise Switch-All or expose switch sources', async t => {
  const call = await startHub(t, {});
  assert.equal(parseModelInheritanceCatalog((await call(config)).inheritance), null);
  await call(config + '/switch-sources', 'GET', undefined, 404);
});

test('the shell and conversation remain below the ArkUI source limits', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
