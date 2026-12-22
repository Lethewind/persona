import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { once } from 'node:events';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { mainConversationData } from '../entry/src/main/ets/core/DefaultConversation.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const handoff = 'ix_secret_handoff';
const task = 'todo_task_tests';
const log = '/mock/approvals-log';
const hold = '/mock/approvals/mode?mode=hold';
const release = '/mock/approvals/release';
const ok = '/mock/approvals/mode?mode=ok';
const features = { 'X-Persona-Features': 'secret_handoff' };

// Load the real native registration, decision queue, Assistant feed and wire repository without a device store.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier === './ClientModel') return { url: 'wave84:client', shortCircuit: true };
    if (specifier.startsWith('@') || specifier === 'libpersona_screen_video.so' ||
        /\/(NativeContext|HubTransport|LocalStore|MutationStore)$/.test(specifier) ||
        (specifier.endsWith('.test') && !specifier.endsWith('/ApprovalsDecisionsE2E.test'))) {
      return { url: 'wave84:platform', shortCircuit: true };
    }
    if (/\.e?ts$/.test(context.parentURL) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave84:client') return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    if (url === 'wave84:platform') return { format: 'module', shortCircuit: true, source: `
      export const args = {}, suites = [], TEST_MODULE = 'entry_test', bindNativeTestContext = () => {};
      export const abilityDelegatorRegistry = {
        getArguments: () => ({ parameters: args, bundleName: 'test' }), getAbilityDelegator: () => ({})
      };
      export const fixtureArgument = key => args['-s ' + key] || '';
      export class UIAbility {}
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export const describe = name => suites.push(name), it = {}, expect = {}, http = {}, fileIo = {}, ConfigurationConstant = {};
      export const TestRunner = {}, Driver = {}, ON = {}, On = {}, Component = {}, util = {};
      export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
      export const wave79CoreTests = {}, wave79VisualTests = {};
      export const HubTransport = {}, EndpointConfig = {}, LocalStore = {}, MutationStore = {}, MutationRecord = {};
      export class HttpFailure extends Error {}
      export default undefined;
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '')) };
    return next(url, context);
  }
});
const { args, suites } = await import('wave84:platform');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
const { assertResolution } = await import('../entry/src/ohosTest/ets/test/ApprovalsDecisionsE2E.test.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { AgentDecisionQueue } = await import('../entry/src/main/ets/models/AgentDecisionQueue.ets');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { assistantTrayRows } = await import('../entry/src/main/ets/models/AssistantTrays.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
hooks.deregister();

test('TestAbility selects only ApprovalsDecisionsE2E by suite or class, outside List.test', () => {
  for (const [key, value] of [['mockHubSuite', 'approvalsDecisions'], ['class', 'ApprovalsDecisionsE2E']]) {
    args['-s ' + key] = value;
    new TestAbility().onCreate();
    assert.deepEqual(suites.splice(0), ['ApprovalsDecisionsE2E']);
    args['-s ' + key] = '';
  }
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /mockHubSuite|[Aa]pprovalsDecisions/);
});

test('the native wire assertion rejects extra fields and cross-turn values without printing them', () => {
  for (const body of [{ allow: true, always: true }, { allow: true, variables: ['private-marker'] }, { allow: 1 }]) {
    assert.throws(() => assertResolution(body, '', ''), { message: 'Unexpected resolution fields or values' });
  }
  for (const answers of [{ second: 'private-marker' }, { first: 'yes', second: 'no' }]) {
    assert.throws(() => assertResolution({ answers }, 'second', 'no'), { message: 'Unexpected resolution fields or values' });
  }
});

async function startHub(t) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const child = spawn('python3', ['-IB', script], {
    env: { PATH: process.env.PATH, TZ: process.env.TZ, PORT: '0', MOCK_DEVICE_TOKEN: 'mock', FAKE_NOW: process.env.FAKE_NOW,
      MOCK_TASKS: '1', MOCK_TASK_DECISION: '1', MOCK_DECISIONS: '1', MOCK_TASKS_NO_ASKS: '1',
      MOCK_SECRET_HANDOFF: '1', MOCK_APPROVALS: '1' }, stdio: ['ignore', 'pipe', 'inherit']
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
  const timeout = setTimeout(() => lines.close(), 20000);
  try {
    for await (const line of lines) {
      const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
      if (match) return 'http://' + match[1];
    }
    assert.fail('Mock Hub did not announce a loopback port');
  } finally { clearTimeout(timeout); }
}

async function live(t) {
  const base = await startHub(t);
  async function request(path, method = 'GET', body, headers, status = 200) {
    const response = await fetch(base + path, { method, body: body || undefined, signal: AbortSignal.timeout(12000),
      headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json', ...headers } });
    assert.equal(response.status, status, path);
    return response.text();
  }
  const get = async path => JSON.parse(await request(path));
  const manager = (await get('/api/v1/managers')).default;
  const main = mainConversationData(await get('/api/v1/assistant?manager=' + encodeURIComponent(manager)));
  const row = new ResourceRow(main.session_id, 'Main', 'conversation');
  row.manager = manager;
  row.machine = main.machine_id;
  const transport = {
    request(path, method, body, op, limit, timeout, headers) {
      return request(path, method, body, headers);
    }
  };
  const repo = new HubRepository({ managerId: manager }, undefined, undefined, manager, transport);
  const owner = {
    profile: { manager }, connected: true, sessions: [], machines: [], repo: () => repo, target: () => row.id,
    directoryOwners: () => [owner], directoryOwnerFor: () => owner, connectionGeneration: () => 1, scope: () => manager,
    owns: (generation, scope) => generation === 1 && scope === manager, observeEvents: () => () => {},
    operationBlocked: () => false, canApproveSession: () => true, canApprove: () => true
  };
  const todo = async () => (await get('/api/v1/todos')).todos.find(item => item.id === task);
  return { request, get, repo, row, owner, todo };
}

async function waitForArrival(get, id) {
  for (let i = 0; i < 50 && !(await get(log)).attempts[id]; i++) await delay(40);
  assert.equal((await get(log)).attempts[id], 1);
}

test('invalid resolutions count as rejected arrivals without reaching the resolver', async t => {
  const { request, get, row } = await live(t);
  const { id: ask } = await get('/mock/assistant_ask?session=' + encodeURIComponent(row.id) + '&question=Ready');
  const counts = {};
  async function reject(id, body, headers = features, status = 400) {
    const response = await request(`/api/v1/interactions/${id}/resolve`, 'POST', body, headers, status);
    counts[id] = (counts[id] || 0) + 1;
    const snapshot = await get(log);
    assert.equal(snapshot.attempts[id], counts[id]);
    assert.equal(snapshot.rejected[id], counts[id]);
    assert.ok(!response.includes('private-marker') && !JSON.stringify(snapshot).includes('private-marker'));
    assert.equal((await get('/mock/resolved')).resolved.length, 0);
  }
  await reject(handoff, '{"allow":true,"variables":{"secret":"x"}}');
  await reject(handoff, '{"allow":true}', {}, 403);
  await reject(handoff, '{');
  await reject(handoff, '{"allow":1}');
  await reject(handoff, '{"allow":false}');
  await reject(handoff, '{"allow":true,"always":true}');
  await reject(handoff, '{"allow":true,"variables":{"secret":"private-marker"}}');
  await reject(ask, '{"answers":{"Ready":"yes"},"allow":true}');
  await reject(ask, '{"answers":{"Ready":1}}');
  await reject(ask, '{"answers":[]}');
  await reject(ask, '{"answers":{}}');
  await reject('ix_ask_long', '{"answers":{},"variables":"private-marker"}');
  const firstTurn = await get('/mock/assistant_ask?session=' + encodeURIComponent(row.id) + '&question=' + encodeURIComponent('Move the meeting?'));
  const secondTurn = await get('/mock/assistant_ask?session=' + encodeURIComponent(row.id) + '&question=' + encodeURIComponent('Notify attendees?'));
  await reject(secondTurn.id, JSON.stringify({ answers: { 'Move the meeting?': '好' } })); // i18n-ignore: mock option
  await reject(secondTurn.id, JSON.stringify({ answers: { 'Notify attendees?': 'Invalid option' } }));
  assert.equal((await get('/mock/resolved')).resolved.filter(item => item.id === secondTurn.id).length, 0);
  const pending = (await get('/api/v1/interactions')).interactions.map(item => item.id);
  assert.ok(pending.includes(handoff) && pending.includes(ask) && pending.includes(firstTurn.id) && pending.includes(secondTurn.id));
  // Resolve Turn 1 once, then verify replaying its exact answer is rejected without a second resolution.
  const turn1Body = JSON.stringify({ answers: { 'Move the meeting?': '好' } }); // i18n-ignore: mock option
  await request(`/api/v1/interactions/${firstTurn.id}/resolve`, 'POST', turn1Body, {}, 200);
  await request(`/api/v1/interactions/${firstTurn.id}/resolve`, 'POST', turn1Body, {}, 400);
  const afterReplay = await get(log);
  assert.equal(afterReplay.attempts[firstTurn.id], 2);
  assert.equal(afterReplay.rejected[firstTurn.id], 1);
  assert.equal((await get('/mock/resolved')).resolved.filter(item => item.id === firstTurn.id).length, 1);
});

for (const control of [ok, '/mock/reset']) {
  test(`${control} releases a held approval without an explicit release`, async t => {
    const { request, get } = await live(t);
    await get(hold);
    async function releaseHeldRequest() {
      await waitForArrival(get, handoff);
      assert.equal((await get('/mock/resolved')).resolved.length, 0);
      await get(control);
    }
    try {
      await Promise.all([
        request(`/api/v1/interactions/${handoff}/resolve`, 'POST', '{"allow":true}', features),
        releaseHeldRequest()
      ]);
      assert.equal((await get('/mock/resolved')).resolved.length, 1);
    } finally {
      await get(release);
    }
  });
}

test('live handoff locks before acknowledgement; two subsequent Ask-User replies are isolated', async t => {
  const { get, repo, row, owner } = await live(t);
  const queue = new AgentDecisionQueue();
  async function submit(id, question = '', choice = '') {
    await queue.reload(owner);
    const cards = queue.forSession(owner, row);
    assert.deepEqual(cards.map(card => card.request.id), [id]);
    const [card] = cards;
    const values = { variables: ['private-marker'], ...(question ? { [question]: choice } : {}) };
    const send = op => queue.answerForm(owner, row, card, question ? 'answer' : 'allow', values, op, () => true, true);
    const first = send('first');
    assert.equal(queue.enabled(owner, row, card), false);
    await send('duplicate');
    if (!question) {
      await waitForArrival(get, id);
      assert.equal(queue.enabled(owner, row, card), false);
      assert.equal((await get('/mock/resolved')).resolved.length, 0);
      assert.equal((await get(log)).attempts[id], 1);
      await get(release);
    }
    await first;
    assert.equal(queue.error, '');
    assert.equal(card.request.status, 'resolved');
    assert.equal((await get(log)).attempts[id], 1);
    const completed = (await get('/mock/resolved')).resolved.filter(item => item.id === id);
    assert.equal(completed.length, 1);
    assertResolution(completed[0].resolution, question, choice);
    assert.deepEqual(completed[0].resolution, question ? { answers: { [question]: choice } } : { allow: true });
    assert.ok(!(await repo.decisions()).some(item => item.id === id));
  }
  await get(hold);
  try {
    await submit(handoff);
  } finally {
    try { await get(release); } finally { await get(ok); }
  }
  await get('/mock/reset');
  assert.deepEqual(await get(log), { attempts: { [handoff]: 1 }, rejected: {}, declines: [] });
  const ids = [];
  for (const [question, choice] of [['Move the meeting?', '好'], ['Notify attendees?', '先不']]) { // i18n-ignore: mock options
    const { id } = await get('/mock/assistant_ask?session=' + encodeURIComponent(row.id) + '&question=' + encodeURIComponent(question));
    assert.ok(id && !ids.includes(id));
    ids.push(id);
    await submit(id, question, choice);
  }
  assert.deepEqual((await get(log)).attempts, { [handoff]: 1, [ids[0]]: 1, [ids[1]]: 1 });
  assert.equal((await get('/mock/resolved')).resolved.filter(item => item.id === handoff).length, 1);
});

test('the live blocked round accepts one inline decline, refreshes the tray and rejects replay', async t => {
  const { request, get, owner, row, todo } = await live(t);
  const feed = new AssistantFeedModel();
  t.after(() => feed.close());
  await feed.open(owner, row, false);
  const now = process.env.FAKE_NOW ? Date.parse(process.env.FAKE_NOW) : Date.now();
  const needsDecision = directory => assistantTrayRows(directory, [], [], {}, [], row.manager, '', row.id, row.id, now)
    .some(item => item.kind === 'todo' && item.id === task && item.bucket === 'needs');
  const decision = await todo();
  assert.ok(needsDecision([decision]));
  const { ask, origin } = decision;
  assert.equal(origin, row.id);
  assert.equal(ask.delivery, 'blocked');
  assert.ok(ask.options.some(option => option.label === ask.chosen));
  const round = 'todo:decision@' + ask.asked_at;
  const decline = () => feed.dismissTodoDecision(task, ask.asked_at, '', true);
  const first = decline();
  const key = feed.decisionRoundKey(task, ask.asked_at);
  assert.equal(feed.decisionOutcome(key), 'busy');
  assert.deepEqual(await Promise.all([first, decline()]), [true, false]);
  assert.equal(feed.decisionOutcome(key), 'recorded');
  assert.deepEqual((await get(log)).declines, [{ ask: round, body: { outcome: 'decline' } }]);
  assert.ok(feed.todos.some(item => item.id === task && !item.ask && !item.decision_review));
  assert.equal(needsDecision(feed.directoryTodos), false);
  const path = id => `/api/v1/tasks/${task}/asks/${encodeURIComponent(id)}/answer`;
  const headers = { 'X-Persona-Op-Id': 'test-operation' };
  const body = '{"outcome":"decline"}';
  await request(path(round), 'POST', body, headers, 409);
  await get('/mock/reset');
  assert.deepEqual((await get(log)).declines, []);
  await request(path('old'), 'POST', body, headers, 409);
  await request(path(round), 'POST', body, {}, 400);
  await request(path(round), 'POST', '{"outcome":"decline","extra":"private-marker"}', headers, 400);
  await request(path(round), 'POST', '{', headers, 400);
  assert.deepEqual((await get(log)).declines, [{}, {}, {}, {}]);
  assert.equal((await todo()).ask.delivery, 'blocked');
});

test('the Harmony shell and conversation stay under their line budgets', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
