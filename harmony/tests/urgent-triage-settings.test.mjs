import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import {
  addUrgentRule,
  BUILTIN_URGENT_RULE_IDS,
  collapsedRuleLength,
  isValidClockHHMM,
  isValidQuietHours,
  missingBuiltinRuleIds,
  normalizeRuleText,
  parseUrgentCallSettingsAnswer,
  removeUrgentRule,
  restoreBuiltinRules,
  serializeUrgentCallSettings,
  updateUrgentRule,
  URGENT_CAP_MAX,
  URGENT_CAP_MIN,
  URGENT_RETRY_MAX,
  URGENT_RETRY_MIN,
  URGENT_RULE_TEXT_MAX,
  URGENT_RULES_MAX,
  validateUrgentCallSettings
} from '../entry/src/main/ets/core/UrgentCallSettings.ts';
import {
  applyTriageSwitch,
  canToggleTriageSwitch,
  parseTriageSwitches,
  replyReminderMinutesOf,
  serializeTriageSwitches
} from '../entry/src/main/ets/core/TriageSettings.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'persona-ut:arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('/ManagementModel.ets') && specifier === './ClientModel') {
      return { url: 'persona-ut:client-model', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'persona-ut:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'persona-ut:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'persona-ut:mutation-store', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../core/')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'persona-ut:arkts') {
      return { format: 'module', source: 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) } };', shortCircuit: true };
    }
    if (url === 'persona-ut:client-model') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url === 'persona-ut:transport') {
      return {
        format: 'module',
        source: `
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
            async request() { throw new Error('transport_unused'); }
            async requestBytes() { throw new Error('transport_unused'); }
            send() { throw new Error('transport_unused'); }
            close() {}
          }
        `,
        shortCircuit: true
      };
    }
    if (url === 'persona-ut:local-store') return { format: 'module', source: 'export class LocalStore {}', shortCircuit: true };
    if (url === 'persona-ut:mutation-store') return { format: 'module', source: 'export class MutationRecord {} export class MutationStore {}', shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ManagementModel } = await import('../entry/src/main/ets/models/ManagementModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { HttpFailure } = await import('persona-ut:transport');

test('UrgentCallSettings constants, parsing, serialization, rule ops, and validation match server contract', () => {
  assert.deepEqual(BUILTIN_URGENT_RULE_IDS, ['money_loss', 'harm', 'agent_disaster']);
  assert.equal(URGENT_CAP_MIN, 1);
  assert.equal(URGENT_CAP_MAX, 10);
  assert.equal(URGENT_RETRY_MIN, 1);
  assert.equal(URGENT_RETRY_MAX, 30);
  assert.equal(URGENT_RULES_MAX, 20);
  assert.equal(URGENT_RULE_TEXT_MAX, 200);

  // Older hub without ring_computers omits it on serialize
  const oldAnswer = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true,
      rules: [{ id: 'money_loss', builtin: true }],
      daily_cap: 5,
      quiet: { start: '23:00', end: '07:00' },
      retry_minutes: 7
    },
    today: 2,
    can_write: false
  });
  assert.ok(oldAnswer);
  assert.equal(oldAnswer.can_write, false);
  assert.equal(oldAnswer.today, 2);
  assert.equal(oldAnswer.settings.ring_computers, undefined);
  const oldSerialized = serializeUrgentCallSettings(oldAnswer.settings);
  assert.equal(Object.hasOwn(oldSerialized, 'ring_computers'), false);
  assert.equal(oldSerialized.retry_minutes, 7);

  // Modern hub preserves ring_computers and retry_minutes
  const modern = parseUrgentCallSettingsAnswer({
    settings: {
      enabled: true,
      rules: [{ id: 'money_loss', builtin: true }],
      daily_cap: 3,
      quiet: null,
      retry_minutes: 5,
      ring_computers: false
    }
  });
  assert.equal(modern.can_write, true);
  assert.equal(modern.settings.ring_computers, false);
  assert.equal(serializeUrgentCallSettings(modern.settings).ring_computers, false);
  assert.equal(serializeUrgentCallSettings(modern.settings).retry_minutes, 5);

  // Missing builtins + restore
  assert.deepEqual(missingBuiltinRuleIds(modern.settings.rules), ['harm', 'agent_disaster']);
  const withCustom = addUrgentRule(modern.settings, '  Pick up   the kids  ', 'r_custom1');
  assert.equal(withCustom.rules.at(-1).text, 'Pick up the kids');
  const edited = updateUrgentRule(withCustom, 'r_custom1', 'Anything   urgent at school');
  assert.equal(edited.rules.at(-1).text, 'Anything urgent at school');
  const restored = restoreBuiltinRules(edited);
  assert.deepEqual(restored.rules.map(r => r.id), ['money_loss', 'harm', 'agent_disaster', 'r_custom1']);
  const removed = removeUrgentRule(restored, 'r_custom1');
  assert.equal(removed.rules.length, 3);

  // Clock and quiet hours checks
  assert.equal(isValidClockHHMM('00:00'), true);
  assert.equal(isValidClockHHMM('23:59'), true);
  assert.equal(isValidClockHHMM('24:00'), false);
  assert.equal(isValidClockHHMM('9:00'), false);
  assert.equal(isValidQuietHours(null), true);
  assert.equal(isValidQuietHours({ start: '23:00', end: '07:00' }), true);
  assert.equal(isValidQuietHours({ start: '23:00', end: '23:00' }), false);

  // Text normalization & validation
  assert.equal(collapsedRuleLength('  ' + 'a'.repeat(205) + '  '), 205);
  assert.equal(Array.from(normalizeRuleText('a'.repeat(250))).length, 200);
  assert.equal(validateUrgentCallSettings(removed).valid, true);
  assert.equal(validateUrgentCallSettings({ ...removed, daily_cap: 11 }).valid, false);
  assert.equal(validateUrgentCallSettings({ ...removed, retry_minutes: 0 }).valid, false);
  assert.equal(validateUrgentCallSettings({ ...removed, quiet: { start: '10:00', end: '10:00' } }).valid, false);
});

test('TriageSettings preserves optional fields, omits undefined on serialize, and keeps reply_reminder independent', () => {
  const older = parseTriageSwitches({ enabled: false, decide: false, auto_continue: false, wake: false });
  assert.equal(older.reply_reminder, true);
  assert.equal(older.closeout, undefined);
  assert.equal(older.closeout_ask, undefined);
  assert.equal(replyReminderMinutesOf(older), 30);

  // reply_reminder MUST stay toggleable when enabled is false; after-triage switches wait for enabled
  assert.equal(canToggleTriageSwitch(older, 'enabled', false), true);
  assert.equal(canToggleTriageSwitch(older, 'reply_reminder', false), true);
  assert.equal(canToggleTriageSwitch(older, 'decide', false), false);
  assert.equal(canToggleTriageSwitch(older, 'auto_continue', false), false);
  assert.equal(canToggleTriageSwitch(older, 'wake', false), false);
  assert.equal(canToggleTriageSwitch(older, 'closeout', false), false);

  const olderSerialized = serializeTriageSwitches(applyTriageSwitch(older, 'reply_reminder', false));
  assert.equal(olderSerialized.reply_reminder, false);
  assert.equal(Object.hasOwn(olderSerialized, 'closeout'), false);
  assert.equal(Object.hasOwn(olderSerialized, 'closeout_ask'), false);
  assert.equal(Object.hasOwn(olderSerialized, 'tool_loop'), false);
  assert.equal(Object.hasOwn(olderSerialized, 'transient_retry'), false);
  assert.equal(Object.hasOwn(olderSerialized, 'reply_reminder_minutes'), false);

  const full = parseTriageSwitches({
    enabled: true,
    decide: true,
    auto_continue: false,
    wake: true,
    reply_reminder: false,
    reply_reminder_minutes: 45,
    closeout: false,
    closeout_ask: true,
    tool_loop: true,
    transient_retry: false
  });
  assert.equal(replyReminderMinutesOf(full), 45);
  assert.equal(canToggleTriageSwitch(full, 'closeout', false), true);
  assert.equal(canToggleTriageSwitch(full, 'closeout_ask', false), true);
  assert.equal(canToggleTriageSwitch(full, 'reply_reminder', true), false);

  const fullBack = serializeTriageSwitches(applyTriageSwitch(full, 'closeout', true));
  assert.equal(fullBack.closeout, true);
  assert.equal(fullBack.closeout_ask, true);
  assert.equal(fullBack.tool_loop, true);
  assert.equal(fullBack.transient_retry, false);
  assert.equal(fullBack.reply_reminder_minutes, 45);
});

test('ManagementModel handles 404 triageUnsupported and optimistic setTriage rollback', async () => {
  const makeModel = (onCall) => ({
    profile: { id: 'p1', manager: 'assistant' },
    selected: { id: '', session: '', machine: '', data: () => ({}) },
    features: [],
    forgottenProfile: '',
    forgottenEpoch: 0,
    scope: () => 'p1:assistant',
    connectionGeneration: () => 1,
    target: () => '',
    owns: () => true,
    repo: () => ({ call: onCall })
  });

  const oldHub = new ManagementModel();
  await oldHub.load('triage', makeModel(async (path) => {
    if (path === '/api/v1/agents/triage') throw new HttpFailure(404, 'not_found');
    return {};
  }));
  assert.equal(oldHub.triageUnsupported, true);
  assert.equal(oldHub.error, '');

  const liveHub = new ManagementModel();
  let failPut = true;
  const client = makeModel(async (path, method = 'GET', body = {}) => {
    if (path === '/api/v1/agents/triage' && method === 'GET') {
      return { enabled: false, decide: false, auto_continue: false, wake: false, reply_reminder: true };
    }
    if (path === '/api/v1/model-config') {
      return { purposes: [{ id: 'agent.triage', name: 'Triage' }] };
    }
    if (path === '/api/v1/agents/triage' && method === 'PUT') {
      if (failPut) throw new HttpFailure(503, 'offline');
      return body;
    }
    return {};
  });
  await liveHub.load('triage', client);
  assert.equal(liveHub.triageUnsupported, false);
  assert.equal(liveHub.catalogPurposes.length, 1);

  assert.equal(await liveHub.setTriage(client, { enabled: true, decide: false, auto_continue: false, wake: false, reply_reminder: true }), false);
  assert.equal(liveHub.data.enabled, false);
  assert.equal(liveHub.error, 'failed');

  failPut = false;
  assert.equal(await liveHub.setTriage(client, { enabled: true, decide: false, auto_continue: false, wake: false, reply_reminder: false }), true);
  assert.equal(liveHub.data.enabled, true);
  assert.equal(liveHub.data.reply_reminder, false);

  // Failed GET leaves data empty and refuses PUT so hub settings are never clobbered
  const failedGet = new ManagementModel();
  let putCalled = false;
  const failedClient = makeModel(async (path, method = 'GET') => {
    if (path === '/api/v1/agents/triage' && method === 'GET') throw new HttpFailure(503, 'offline');
    if (method === 'PUT') putCalled = true;
    return {};
  });
  await failedGet.load('triage', failedClient);
  assert.equal(failedGet.triageUnsupported, false);
  assert.equal(failedGet.error, 'failed');
  assert.deepEqual(Object.keys(failedGet.data), []);
  assert.equal(await failedGet.setTriage(failedClient, { enabled: true }), false);
  assert.equal(putCalled, false);
});

test('DemoRepository supports /api/v1/assistant/urgent-call*, /test, and /api/v1/agents/triage', async () => {
  const repo = new DemoRepository();
  const urgentGet = parseUrgentCallSettingsAnswer(await repo.call('/api/v1/assistant/urgent-call', 'GET'));
  assert.equal(urgentGet.settings.enabled, false);
  assert.equal(urgentGet.settings.ring_computers, true);
  assert.equal(urgentGet.settings.rules.length, 3);

  const updated = addUrgentRule({ ...urgentGet.settings, enabled: true, quiet: { start: '23:00', end: '07:00' } }, 'Prod outage');
  const urgentPut = parseUrgentCallSettingsAnswer(
    await repo.call('/api/v1/assistant/urgent-call', 'PUT', serializeUrgentCallSettings(updated))
  );
  assert.equal(urgentPut.settings.enabled, true);
  assert.equal(urgentPut.settings.rules.length, 4);
  assert.deepEqual(urgentPut.settings.quiet, { start: '23:00', end: '07:00' });

  const testRes = await repo.call('/api/v1/assistant/urgent-call/test', 'POST', {});
  assert.equal(testRes.devices, 1);

  const triageGet = parseTriageSwitches(await repo.call('/api/v1/agents/triage', 'GET'));
  assert.equal(triageGet.enabled, false);
  assert.equal(triageGet.reply_reminder, true);
  const triagePut = parseTriageSwitches(
    await repo.call('/api/v1/agents/triage', 'PUT', serializeTriageSwitches(applyTriageSwitch(triageGet, 'reply_reminder', false)))
  );
  assert.equal(triagePut.reply_reminder, false);
});

test('urgent_triage.json has identical keys across all 4 locales and matching placeholders', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const readEntries = (loc) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${loc}/element/urgent_triage.json`, import.meta.url), 'utf8')).string;
  const placeholders = (value) => Array.from(value.matchAll(/\{([a-zA-Z0-9_]+)\}/g), m => m[1]).sort();

  const base = readEntries('base');
  const baseMap = new Map(base.map(e => [e.name, e.value]));
  assert.equal(baseMap.size, base.length);

  for (const loc of locales) {
    const entries = readEntries(loc);
    const keys = entries.map(e => e.name);
    assert.deepEqual(keys.slice().sort(), Array.from(baseMap.keys()).sort(), `locale ${loc} key mismatch`);
    for (const e of entries) {
      assert.ok(e.value && e.value.trim().length > 0, `${loc}:${e.name} empty`);
      assert.deepEqual(placeholders(e.value), placeholders(baseMap.get(e.name)), `placeholder mismatch in ${loc}:${e.name}`);
    }
  }
});

test('UrgentCallSettingsPage, TriageExampleCard, SettingsPage, SettingsDirectory, and Index preserve selectors and wiring', () => {
  const urgentPage = readFileSync(new URL('../entry/src/main/ets/components/UrgentCallSettingsPage.ets', import.meta.url), 'utf8');
  const exampleCard = readFileSync(new URL('../entry/src/main/ets/components/TriageExampleCard.ets', import.meta.url), 'utf8');
  const settingsPage = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  const index = readFileSync(new URL('../entry/src/main/ets/models/ShellRoutes.ets', import.meta.url), 'utf8');

  for (const id of [
    'urgent_call.enabled', 'urgent_call.ring_computers', 'urgent_call.add_rule',
    'urgent_call.restore_defaults', 'urgent_call.cap', 'urgent_call.today',
    'urgent_call.retry', 'urgent_call.quiet', 'urgent_call.quiet.start',
    'urgent_call.quiet.end', 'urgent_call.test', 'urgent_call.unsupported',
    'urgent_call.readonly', 'urgent_call.sync_note'
  ]) {
    assert.ok(urgentPage.includes(`'${id}'`), `missing id ${id}`);
  }
  assert.match(urgentPage, /showTimePickerDialog/);
  assert.match(urgentPage, /Tokens\.tabularNumerals/);
  assert.match(urgentPage, /collapsedRuleLength\(this\.ruleDraft\) > URGENT_RULE_TEXT_MAX/);

  assert.match(exampleCard, /id\('triage\.example\.' \+ this\.kind\)/);
  for (const id of [
    'settings.notifications.urgent_calls', 'triage.enabled', 'triage.model',
    'triage.decide', 'triage.auto_continue', 'triage.wake',
    'triage.closeout', 'triage.closeout_ask', 'triage.reply_reminder',
    'triage.unsupported', 'triage.retry'
  ]) {
    assert.ok(settingsPage.includes(`'${id}'`) || settingsPage.includes("id('triage.' + key)"), `missing triage/notification selector ${id}`);
  }
  assert.match(settingsPage, /if \(Object\.keys\(this\.management\.data\)\.length === 0 \|\| this\.management\.triageUnsupported\) return;/);
  assert.match(settingsPage, /else if \(Object\.keys\(this\.management\.data\)\.length > 0\)/);
  const routeState = readFileSync(new URL('../entry/src/main/ets/core/ShellRouteState.ts', import.meta.url), 'utf8');
  assert.match(settingsPage, /else if \(this\.page === 'urgent_calls'\) UrgentCallSettingsPage/);
  assert.match(index, /resolveSettingsLabelKey\(/);
  assert.match(routeState, /urgent_calls/);
});
