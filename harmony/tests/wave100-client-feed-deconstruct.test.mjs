import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers, testFixture, waitForRequest } from './support/test-resources.mjs';

// Keep Wave 99's client platform mocks, but load the real feed and its dependencies.
registerHooks({
  resolve(specifier, context, next) {
    if (/\/(Assistant(Feed|FeedActions|PlanController|TodoController|Receipt)|BriefRowActions|TodoDomainRead)\.ets$/.test(context.parentURL) && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  }
});

const models = new URL('../entry/src/main/ets/models/', import.meta.url);
const source = name => readFileSync(new URL(`${name}.ets`, models), 'utf8');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const createFeed = testFixture(AssistantFeedModel, feed => feed.close());

// Fingerprint declarations, not bodies. Include multiline parameters, defaults, static methods,
// getters and non-traced properties. Keep the baseline independent of Git history on shallow CI.
function declarations(text) {
  const trace = text.match(/^  @Trace .+$/gm) ?? [];
  const api = [];
  for (const [, name, body] of text.matchAll(/^export class (\w+) \{\n([\s\S]*?)^\}/gm)) {
    for (const match of body.matchAll(/^  (?!private |@Trace )(?:(?:readonly )?\w+\??: [^\n]+|(?:(?:static|async|get|set) )*\w+\([\s\S]*?\)(?::[^\n{]+)?\s*\{)/gm)) {
      api.push(`${name}.${match[0].trim().replace(/\s+/g, ' ')}`);
    }
  }
  const exports = text.match(/^export (?:type \{[^}]+\}|\{[^}]+\}|interface \w+ \{[^}]+\}|function \w+\([\s\S]*?\): [^{]+\{|(?:class|const) .+)/gm);
  return [trace, api, exports].map(rows => [rows.length, createHash('sha256').update(rows.join('\n')).digest('hex')]);
}

test('Wave 100: observable façades retain their trace, public API and export fingerprints', () => {
  const client = source('ClientModel'), feed = source('AssistantFeed');
  assert.ok(client.trimEnd().split('\n').length < 6000);
  assert.ok(feed.trimEnd().split('\n').length < 2000);
  assert.match(client, /@ObservedV2\s+export class ClientModel/);
  assert.match(feed, /@ObservedV2\s+export class AssistantFeedModel/);
  assert.deepEqual(declarations(client), [
    [213, '0b49cecb71fa7f7ebd01a292e1c012cd4f54b085effcda4b5aa385b18e00f3d7'],
    // Wave 106: receive, take and stage pass the same share claim through to the draft save.
    [446, '689d6378dfaed0a495be1fd820cec42fa92563f49bfd6f8af0d68cad36601299'],
    [6, '2cb024e78ef1fae85bdba27cc4d2f9522e75a6e7942e7b4a2f61d5d91799966f']
  ]);
  assert.deepEqual(declarations(feed), [
    [77, '33a3352fa725f2f033306238c231c3683ac39f6aa4e97b3e8726d900398ca762'],
    [114, '1152ae960dbd557d2c5eeeb9565981d79303f706e3591f352680a6356f079ad7'],
    [13, 'a5d7a8a35124685a8fbedbc8481b8deb79f654c8da65fc5adfbd31281f4998ea']
  ]);
});

test('Wave 100: typed hosts use only arrow properties, delegates load without value-importing the owner', async () => {
  const client = createClient(), feed = createFeed();
  for (const [model, file, field, controller, methods] of [
    [client, 'ClientModel', 'interactions', 'ClientInteractionController', ['answer', 'refreshDecisions', 'markQuestionAnswersRead']],
    [client, 'ClientModel', 'messaging', 'ClientMessagingController', ['updateDraft', 'dispatchMessage', 'queueOfflineMessage']],
    [client, 'ClientModel', 'resources', 'ClientResourceController', ['listResources', 'saveResource', 'searchKnowledge']],
    [feed, 'AssistantFeed', 'planController', 'AssistantPlanController', ['previewPlanPermissions', 'startPlan', 'refreshPlan']],
    [feed, 'AssistantFeed', 'todoController', 'AssistantTodoController', ['retryReceipt', 'answerTodoDecision', 'setTodoDoneFromTray']]
  ]) {
    const module = await import(new URL(`${controller}.ets`, models));
    assert.ok(model[field] instanceof module[controller]);
    for (const method of methods) {
      assert.match(source(file), new RegExp(` ${method}\\([^{}]*?\\{\\s+(?:return )?this\\.${field}\\.${method}\\(`));
    }
    const code = source(controller);
    assert.match(code, new RegExp(`import type \\{ ${file === 'ClientModel' ? file : 'AssistantFeedModel'}\\b`));
    assert.doesNotMatch(code, /^(?:import (?!type )[^;]+ from '\.\/(?:ClientModel|AssistantFeed)'|.*@Trace |.*from '.*\/(?:components|pages)\/)/m);
    const host = source(file === 'ClientModel' ? controller : 'AssistantFeedActions');
    const contract = host.match(/export interface \w+Host \{\n([\s\S]+?)\n\}/)?.[1];
    assert.ok(contract, controller);
    for (const line of contract.split('\n')) assert.match(line, /^  \w+: \(.*\) => .+;$/);
  }
});

function clientWith(repository) {
  const model = createClient();
  model.profile = new HubProfile('workspace', '', 'https://example.com/');
  model.profile.manager = 'work';
  model.connected = true;
  model.selected = new ResourceRow('thread', 'Conversation', 'conversation');
  model.selected.manager = 'work';
  model.selected.machine = 'computer';
  model.repository = repository;
  model.canApprove = () => true;
  model.operationBlocked = () => false;
  model.features = ['permissions.task-plan-preview'];
  return model;
}

test('Wave 100: stale decisions, delegated answers and question reads do not publish into a new repository', async () => {
  const decisions = Promise.withResolvers(), answer = Promise.withResolvers(), reads = Promise.withResolvers();
  const client = clientWith({ decisions: () => decisions.promise, reanswer: () => answer.promise, call: () => reads.promise });
  const snapshot = client.refreshDecisions();
  const changed = client.reanswerDelegated({ id: 'question', interactionId: 'question', manager: 'work' }, { Q: 'yes' });
  const loaded = client.loadQuestionReads();
  client.repository = {};
  client.pendingDecisions = [{ id: 'current' }];
  client.error = 'current';
  decisions.resolve([]);
  answer.resolve({});
  reads.resolve({ ids: ['old'] });
  await Promise.all([snapshot, loaded]);
  assert.equal(await changed, 'delegate_error_offline');
  assert.equal(client.reansweredFor('question'), undefined);
  assert.deepEqual(client.pendingDecisions, [{ id: 'current' }]);
  assert.equal(client.questionReadsRevision, 0);
  assert.equal(client.questionReadsFor().loaded, false);
  assert.equal(client.error, 'current');
});

test('Wave 100: late interaction and resource failures cannot replace a new scope’s error', async () => {
  const pending = Promise.withResolvers();
  const client = clientWith({ decisions: () => pending.promise, knowledge: () => pending.promise });
  const work = [client.refreshDecisions(), client.searchKnowledge('topic')];
  client.profile.manager = 'other';
  client.error = 'active';
  pending.reject(new Error('old_error'));
  await Promise.all(work);
  assert.equal(client.error, 'active');
  assert.equal(client.pendingSignalsRev, 0);
});

test('Wave 100: superseded list promises cannot overwrite or retire a newer phone read', async () => {
  const old = Promise.withResolvers(), active = Promise.withResolvers();
  const client = clientWith({ todos: () => old.promise });
  const first = client.refreshTodosSnapshot();
  let attempts = 0;
  client.repository = { todos: () => { attempts++; return active.promise; } };
  const next = client.refreshTodosSnapshot();
  old.resolve([new ResourceRow('stale', '', 'todo')]);
  assert.deepEqual(await first, []);
  const shared = client.refreshTodosSnapshot();
  assert.equal(attempts, 1);
  active.resolve([new ResourceRow('current', '', 'todo')]);
  await Promise.all([next, shared]);
  assert.equal(client.todos[0].id, 'current');
});

test('Wave 100: offline queue completion preserves the next generation’s draft, queue and busy state', async () => {
  const old = Promise.withResolvers(), active = Promise.withResolvers();
  const client = clientWith({ close() {} });
  client.canCompose = () => true;
  client.draft = 'same draft';
  const row = client.selected;
  let stages = 0;
  client.offlineOutbox = {
    allowScope() {},
    stage: () => ++stages === 1 ? old.promise : active.promise,
    loadChat: async () => ({ items: [], optIn: false })
  };
  const queued = client.queueOfflineMessage(client.draft);
  assert.equal(client.offlineQueueBusy, true);
  const other = new HubProfile('other', '', 'https://example.com/');
  other.manager = 'work';
  client.foreground = false;
  await client.selectProfile(other);
  assert.equal(client.offlineQueueBusy, false);
  client.selected = row;
  client.draft = 'same draft';
  client.offlineQueueItems = [{ id: 'new' }];
  const current = client.queueOfflineMessage(client.draft);
  assert.equal(client.offlineQueueBusy, true);
  assert.equal(stages, 2);
  old.resolve();
  assert.equal(await queued, true);
  assert.equal(client.draft, 'same draft');
  assert.deepEqual(client.offlineQueueItems, [{ id: 'new' }]);
  assert.equal(client.offlineQueueBusy, true);
  active.resolve();
  assert.equal(await current, true);
  assert.equal(client.offlineQueueBusy, false);
});

const plan = { id: 'p', conversation: 'thread', state: 'open', tasks: [{ title: 'Review', permission: 'auto' }] };
const permission = { requested: 'auto', revision: 'r1', reason: 'unverified', owner_confirmable: true };
async function openFeed(call) {
  const client = clientWith({ call });
  const feed = createFeed();
  await feed.open(client, client.selected, false);
  feed.plans = { p: plan };
  feed.freshPlanIds = ['p'];
  return { feed, client };
}

test('Wave 100: permission start requires the confirmed revision through final dispatch admission', async () => {
  const started = Promise.withResolvers(), reply = Promise.withResolvers();
  const { feed } = await openFeed(async (path, method, body, op, admit) => {
    if (path.split('?')[0].endsWith('/permission-preview')) return { permissions: [permission] };
    if (path.split('?')[0].endsWith('/permission-start')) {
      started.resolve({ body, admit });
      return reply.promise;
    }
    return { plan };
  });
  assert.equal(await feed.previewPlanPermissions('p'), true);
  const permissions = feed.planPermissionPreview('p').permissions;
  const start = () => feed.startPlan('p', false, undefined, JSON.stringify(plan), permissions, false, [0]);
  feed.setPlanOwnerConfirmed('p', 0, 'older');
  assert.equal(await start(), false);
  assert.equal(feed.planActionError('p'), 'request_updated');
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  const work = start();
  await waitForRequest(started.promise, work);
  const { body, admit } = await started.promise;
  assert.deepEqual(body.confirm_unverified, [0]);
  assert.equal(admit(), true);
  assert.equal(feed.planBusy('p'), true);
  feed.clearPlanOwnerConfirmed('p');
  assert.equal(admit(), false);
  reply.reject(new Error('request_updated'));
  assert.equal(await work, false);
  assert.equal(feed.planBusy('p'), false);
});

test('Wave 100: an older failed detail read or preview cannot erase the latest plan and confirmation', async () => {
  const first = Promise.withResolvers(), preview = Promise.withResolvers();
  let reads = 0, previews = 0;
  const { feed } = await openFeed(async path => {
    if (path.split('?')[0].endsWith('/permission-preview')) return ++previews === 1 ? preview.promise : { permissions: [permission] };
    return ++reads === 1 ? first.promise : { plan };
  });
  const old = feed.refreshPlan('p'), oldPreview = feed.previewPlanPermissions('p');
  assert.equal(await feed.refreshPlan('p'), true);
  assert.equal(await feed.previewPlanPermissions('p'), true);
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  first.reject(new Error('stale'));
  preview.reject(new Error('stale'));
  assert.deepEqual(await Promise.all([old, oldPreview]), [false, false]);
  assert.equal(feed.planIsFresh('p'), true);
  assert.equal(feed.error, '');
  assert.deepEqual(feed.planPermissionErrors, {});
  assert.deepEqual(feed.planOwnerConfirmedFor('p'), { 0: 'r1' });
});

test('Wave 100: old todo rejection and preview cannot clear the same keys after reopening', async () => {
  const old = Promise.withResolvers(), active = Promise.withResolvers();
  const { feed, client } = await openFeed(() => old.promise);
  const writes = [feed.setTodoDoneFromTray('p', true), feed.previewPlanPermissions('p')];
  client.generation++;
  client.repository = { call: (path, method) => method === 'PATCH' ? active.promise : Promise.resolve({ todos: [] }) };
  await feed.open(client, client.selected, false);
  const current = feed.setTodoDoneFromTray('p', false);
  assert.equal(await feed.setTodoDoneFromTray('p', true), false);
  old.reject(new Error('stale'));
  assert.deepEqual(await Promise.all(writes), [false, false]);
  assert.deepEqual(feed.busyKeys, ['todo:p']);
  assert.equal(feed.todoError, '');
  assert.deepEqual(feed.planPermissionErrors, {});
  active.resolve({});
  assert.equal(await current, true);
  assert.deepEqual(feed.busyKeys, []);
});

test('Wave 100: an uncertain permission start blocks only that plan until reconciliation or reopen', async () => {
  let blocked = false;
  const { feed, client } = await openFeed(async path => {
    if (path.split('?')[0].endsWith('/permission-preview')) return { permissions: [permission] };
    if (path.split('?')[0].endsWith('/permission-start')) {
      blocked = true;
      throw Object.assign(new Error('lost_ack'), { resultUnknown: true });
    }
    return path.includes('/todos') ? { todos: [] } : { plan };
  });
  client.operationBlocked = path => blocked && path.split('?')[0].endsWith('/permission-start');
  await feed.previewPlanPermissions('p');
  feed.setPlanOwnerConfirmed('p', 0, 'r1');
  assert.equal(await feed.startPlan('p', false, undefined, JSON.stringify(plan), [permission], false, [0]), false);
  blocked = false;
  assert.deepEqual(feed.uncertainKeys, ['/api/v1/task-plans/p/permission-start?manager=work']);
  assert.equal(feed.planCanStart('p'), false);
  assert.equal(await feed.setTodoDoneFromTray('p', true), true);
  assert.equal(await feed.refreshPlan('p'), true);
  assert.deepEqual(feed.uncertainKeys, []);
  assert.equal(feed.planCanStart('p'), true);
});

test('Wave 100: a reconnect cannot duplicate an in-flight create for the same scope and title', async () => {
  const pending = Promise.withResolvers();
  const client = clientWith({ call: () => pending.promise });
  const create = client.createTodoFromText('Read notes');
  client.generation++;
  let attempts = 0;
  client.repository = { call: async () => { attempts++; }, todos: async () => [] };
  assert.equal(await client.createTodoFromText('Read notes'), false);
  assert.equal(attempts, 0);
  pending.resolve({});
  assert.equal(await create, true);
  assert.equal(client.todoRead.change, 0);
  assert.equal(await client.createTodoFromText('Read notes'), true);
  assert.equal(attempts, 1);
});

test('Wave 100: delegated cards and reanswers are scoped even if manager-local IDs collide', async () => {
  let writes = 0;
  const client = clientWith({ reanswer: async () => { writes++; } });
  client.queueRefresh = () => {};
  const receive = manager => client.event(JSON.stringify({
    type: 'interaction_resolved',
    interaction: { id: 'q', kind: 'question', machine_id: 'computer', session_id: 'thread', manager },
    resolution: { answered_by: 'assistant', answers: { Q: manager } }
  }));
  receive('work');
  const [answer] = client.delegatedForSelected();
  assert.equal(answer.manager, 'work');
  client.noteReanswered('q', { Q: 'edit' });
  assert.equal(client.reansweredFor(answer.id).Q, 'edit');
  client.profile.manager = 'other';
  client.selected.manager = 'other';
  assert.deepEqual(client.delegatedForSelected(), []);
  assert.equal(client.reansweredFor(answer.id), undefined);
  assert.equal(client.canChangeDelegatedAnswer(answer), false);
  assert.equal(await client.reanswerDelegated(answer, { Q: 'late' }), 'delegate_error_offline');
  assert.equal(writes, 0);
  receive('other');
  client.event(JSON.stringify({ type: 'interaction_reanswered', id: 'q', manager: 'work', resolution: { answers: { Q: 'old' } } }));
  assert.equal(client.reansweredFor(answer.id), undefined);
  assert.deepEqual(client.delegatedForSelected().map(row => row.answers.Q), ['other']);
});

test('Wave 100: a permission change releases the reply lock and preserves the draft for retry', async () => {
  let attempts = 0;
  const { feed } = await openFeed(async (path, method) => {
    if (method !== 'POST') return { todos: [] };
    if (++attempts === 1) throw Object.assign(new Error('changed'), { status: 409, code: 'execution_permission_changed' });
    return { delivered: 'sent' };
  });
  const key = feed.decisionRoundKey('task', 'round');
  feed.setDecisionReplyDraft(key, 'review');
  const submit = () => feed.sendTodoDecisionWords('task', 'round', 'ask', 'thread', feed.decisionReplyDraft(key));
  assert.equal(await submit(), false);
  assert.equal(feed.decisionReplyState(key), 'failed');
  assert.equal(feed.decisionReplyDraft(key), 'review');
  assert.equal(feed.decisionError(key), 'perm_changed_notice');
  assert.equal(await submit(), true);
  assert.equal(feed.decisionReplyState(key), 'done');
  assert.equal(feed.decisionError(key), '');
  assert.equal(feed.decisionReplyDraft(key), '');
});

test('Wave 100: a foreign offline row cannot be displayed or dispatched under matching chat IDs', async () => {
  const client = clientWith({});
  const target = client.target();
  const item = { id: 'old', scope: 'foreign', targetKey: target, text: 'old draft', status: 'pending', autoSendOnReconnect: true };
  let dispatches = 0;
  client.offlineOutbox = {
    listScopeTargets: async () => [target],
    loadChat: async () => ({ items: [item], optIn: true }),
    claimForDispatch: async () => { dispatches++; return undefined; }
  };
  client.capabilities = () => ({ canSend: true });
  client.canSend = () => true;
  await client.drainAutoSendOfflineQueue();
  assert.deepEqual(client.offlineQueueItems, []);
  assert.equal(dispatches, 0);
});

test('Wave 100: an option write and a typed reply cannot both submit the same decision round', async () => {
  const pending = Promise.withResolvers();
  let posts = 0;
  const { feed } = await openFeed(async (path, method) => {
    if (method !== 'POST') return { todos: [] };
    posts++;
    return pending.promise;
  });
  const answer = feed.answerTodoDecision('t', 'r', 'yes');
  const words = feed.sendTodoDecisionWords('t', 'r', 'ask', 'thread', 'yes');
  assert.equal(posts, 1);
  pending.resolve({ delivered: 'sent' });
  assert.equal(await words, false);
  assert.equal(await answer, true);
});

test('Wave 100: all plan reads, mutations and journal fences use the explicit feed owner', async () => {
  for (const action of ['start', 'permission-start', 'dismiss']) {
    const calls = [], journal = [];
    const { feed, client } = await openFeed(async (path, method) => {
      calls.push(path);
      if (path.includes('/permission-preview?')) return { permissions: [permission] };
      if (method === 'POST') throw Object.assign(new Error('lost_ack'), { resultUnknown: true });
      return { plan };
    });
    const prefix = '/api/v1/task-plans/p', suffix = '?manager=work';
    client.operationBlocked = path => {
      journal.push(path);
      return calls.includes(`${prefix}/${action}${suffix}`) && path === `${prefix}/${action}${suffix}`;
    };
    if (action === 'permission-start') assert.equal(await feed.previewPlanPermissions('p'), true);
    const result = action === 'dismiss' ? await feed.dismissPlan('p') :
      await feed.startPlan('p', false, undefined, '', action === 'start' ? undefined : [permission]);
    assert.equal(result, false);
    if (action === 'permission-start') assert.ok(calls.includes(`${prefix}/permission-preview${suffix}`));
    assert.ok(calls.includes(prefix + suffix));
    assert.ok(calls.includes(`${prefix}/${action}${suffix}`));
    assert.ok(journal.includes(`${prefix}/${action}${suffix}`));
    assert.deepEqual(feed.uncertainKeys, [`${prefix}/${action}${suffix}`]);
    assert.equal(feed.planCanStart('p'), false);
    assert.equal(feed.planCanDismiss('p'), false);
  }
});

test('Wave 100: permission-aware starts never downgrade to legacy when the capability disappears', async () => {
  const posts = [];
  const { feed, client } = await openFeed(async (path, method) => {
    if (path.includes('/permission-preview?')) return { permissions: [permission] };
    if (method === 'POST') posts.push(path);
    return { plan };
  });
  assert.equal(await feed.previewPlanPermissions('p'), true);
  client.features = [];
  for (const args of [[[permission]], [undefined, true], [undefined, false, [0]]]) {
    assert.equal(await feed.startPlan('p', false, undefined, '', ...args), false);
    assert.equal(feed.planActionError('p'), 'request_updated');
  }
  assert.deepEqual(posts, []);
});

test('Wave 100: an edited preview is tied to its base plan and exact task patch through start', async () => {
  const base = { ...plan, tasks: [{ ...plan.tasks[0], prompt: 'Check', cwd: '/app', machine: 'computer' }] };
  const posts = [];
  const { feed, client } = await openFeed(async (path, method, body) => {
    if (method !== 'POST') return { plan: base };
    posts.push(body);
    if (path.includes('/permission-preview?')) return { permissions: [permission] };
    return { plan: { ...base, state: 'started' } };
  });
  feed.plans = { p: base };
  assert.equal(feed.beginEditPlan('p'), true);
  feed.updateEditTask(0, 'title', 'My revision');
  feed.plans = { p: { ...base, title: 'Changed elsewhere' } };
  assert.equal(await feed.startEditedPlan(), false);
  assert.equal(feed.error, 'request_updated');
  assert.equal(feed.editTasks[0].title, 'My revision');
  assert.equal(posts.length, 0);
  feed.plans = { p: base };
  assert.equal(await feed.startEditedPlan(), true);
  assert.deepEqual(feed.planPermissionTaskEdits('p'), [{ title: 'My revision' }]);
  const detail = feed.refreshPlan('p');
  feed.planController.mergePlans({ plans: { p: { ...base } } }, ['p'], true);
  assert.equal(await detail, false);
  assert.deepEqual(feed.planPermissionTaskEdits('p'), [{ title: 'My revision' }]);
  client.features = [];
  assert.equal(await feed.startPlan('p', false, undefined, JSON.stringify(base)), false);
  assert.equal(feed.planActionError('p'), 'request_updated');
  client.features = ['permissions.task-plan-preview'];
  const start = edits => feed.startPlan('p', false, edits, JSON.stringify(base), [permission]);
  assert.equal(await start([{ title: 'Unexpected' }]), false);
  assert.equal(await start(undefined), false);
  assert.equal(posts.length, 1);
  assert.equal(await start(feed.planPermissionTaskEdits('p')), true);
  assert.deepEqual(posts[1].tasks, posts[0].tasks);
});

test('Wave 100: a replacement preview revokes the last permission snapshot even on failure', async () => {
  const next = Promise.withResolvers();
  let previews = 0, starts = 0;
  const { feed } = await openFeed(async (path, method) => {
    if (path.includes('/permission-preview?')) return ++previews === 1 ? { permissions: [permission] } : next.promise;
    if (method === 'POST') starts++;
    return { plan };
  });
  const start = row => feed.startPlan('p', false, undefined, '', [row]);
  assert.equal(await start(permission), false);
  assert.equal(await feed.previewPlanPermissions('p'), true);
  assert.equal(await start({ ...permission, revision: 'different' }), false);
  const replacement = feed.previewPlanPermissions('p');
  assert.deepEqual(feed.planPermissionPreview('p'), {});
  assert.equal(await start(permission), false);
  next.reject(new Error('failed'));
  assert.equal(await replacement, false);
  assert.equal(await start(permission), false);
  assert.equal(await feed.startPlan('p'), false);
  assert.equal(starts, 0);
});

test('Wave 100: a feed merge retires an older detail read without marking the new open plan fresh', async () => {
  const detail = Promise.withResolvers();
  const { feed } = await openFeed(() => detail.promise);
  const reading = feed.refreshPlan('p');
  const replacement = { ...plan, title: 'Newer open plan' };
  feed.planController.mergePlans({ plans: { p: replacement } }, ['p'], true);
  detail.resolve({ plan });
  assert.equal(await reading, false);
  assert.deepEqual(feed.plan('p'), replacement);
  assert.equal(feed.planLoading('p'), false);
  assert.equal(feed.planIsFresh('p'), false);
});

test('Wave 100: stale phone repositories cannot start a read or displace a current snapshot', async () => {
  let attempts = 0;
  const stale = { todos: async () => { attempts++; return []; } };
  const client = clientWith({ todos: async () => [new ResourceRow('active', '', 'todo')] });
  await client.refreshPhoneList('todo', stale, client.connectionGeneration(), client.scope(), true);
  assert.equal(attempts, 0);
  assert.equal((await client.refreshTodosSnapshot(false))[0].id, 'active');
});

test('Wave 100: a reset retires todo creation locks without letting stale cleanup unlock a new login', async () => {
  const old = Promise.withResolvers(), next = Promise.withResolvers();
  const client = clientWith({ call: () => old.promise });
  const first = client.createTodoFromText('Read notes');
  client.resetPendingSignalState();
  client.generation++;
  let posts = 0;
  client.repository = { call: () => { posts++; return next.promise; }, todos: async () => [] };
  const second = client.createTodoFromText('Read notes');
  assert.equal(posts, 1);
  old.resolve({});
  await first;
  const duplicate = client.createTodoFromText('Read notes');
  next.resolve({});
  assert.equal(await second, true);
  assert.equal(await duplicate, false);
  assert.equal(posts, 1);
});

test('Wave 100: folded approvals use the parent for display and the child for dispatch', async () => {
  const sent = [];
  const client = clientWith({
    decisions: async () => [{ folded_under: 'thread', folded_under_machine_id: 'computer', folded_as: 'side',
      interaction: { id: 'approval', kind: 'permission', machine_id: 'remote', session_id: 'child' } }],
    resolve: async (request, option, values, op, admit) => {
      sent.push([request.machine, request.session, admit()]);
      return {};
    }
  });
  client.loadChat = async () => {};
  client.features = ['sessions_side_fold'];
  await client.refreshDecisions();
  const [decision] = client.pendingDecisions;
  assert.equal(decision.id, 'approval');
  client.features = [];
  await client.answer('allow', {}, decision);
  assert.equal(client.error, 'request_updated');
  assert.deepEqual(sent, []);
  client.features = ['sessions_side_fold'];
  await client.answer('allow', {}, decision);
  assert.deepEqual(sent, [['remote', 'child', true]]);
  assert.equal(decision.status, 'resolved');
});

test('Wave 100: owner approval acknowledgement cannot remove a replacement with the same ID', async () => {
  const reply = Promise.withResolvers();
  let revision = 'old';
  const client = clientWith({
    decisions: async () => [{ id: 'approval', kind: 'permission', machine_id: 'computer', session_id: 'thread',
      revision, tool_name: 'Edit', owner_proposal: true, owner_approval_phrases: ['proceed'] }],
    replyOwnerApproval: () => reply.promise
  });
  client.queueRefresh = () => {};
  await client.refreshDecisions();
  const old = client.decision;
  const work = client.sendOwnerApprovalPhrase(old);
  assert.equal(old.status, 'pending');
  revision = 'new';
  await client.refreshDecisions();
  const replacement = client.decision;
  reply.resolve({ approval_reply: true, interaction_id: 'approval' });
  assert.equal(await work, true);
  assert.equal(old.status, 'resolved');
  assert.equal(client.decision, replacement);
  assert.equal(replacement.status, 'open');
  assert.deepEqual(client.pendingDecisions, [replacement]);
});

test('Wave 100: reopening the same chat on a new repository retires the old transcript and its callbacks', async () => {
  const repo = () => ({ decisions: async () => [], call: async () => ({ ids: [] }) });
  const first = repo(), second = repo();
  const client = clientWith(first);
  client.acknowledgeVisibleSession = async () => {};
  client.publishMessages = () => {};
  await client.loadChat(client.selected);
  const old = client.transcript;
  assert.equal(old.repository, first);
  await client.loadChat(client.selected);
  assert.equal(old.reads, 1);
  client.repository = second;
  await client.loadChat(client.selected);
  assert.equal(old.closed, true);
  assert.equal(client.transcript.repository, second);
  client.transcript.preview('current');
  old.preview('late');
  assert.equal(client.liveTranscriptText, 'current');
  client.repository = first;
  await client.loadChat(client.selected);
  client.transcript.preview('reopened');
  old.preview('late again');
  assert.equal(client.liveTranscriptText, 'reopened');
});

test('Wave 100: top-level and nested manager_id route resolutions and changed answers to the right view', () => {
  const primary = clientWith({}), side = clientWith({}), otherHub = clientWith({});
  primary.queueRefresh = () => {};
  side.profile.manager = side.selected.manager = 'side';
  otherHub.profile.id = 'other';
  otherHub.profile.manager = otherHub.selected.manager = 'side';
  primary.sideViews.add(side);
  primary.sideViews.add(otherHub);
  for (const client of [primary, side, otherHub]) {
    client.pendingDecisions = [{ id: 'same', status: 'open' }];
    client.decision = client.pendingDecisions[0];
  }
  const resolve = fields => primary.event(JSON.stringify({ type: 'interaction_resolved', id: 'same', ...fields }));
  const change = (fields, text) => primary.event(JSON.stringify({ type: 'interaction_reanswered', id: 'same',
    resolution: { answers: { Q: text } }, ...fields }));
  resolve({ interaction: { manager_id: 'side' } });
  change({ manager_id: 'side' }, 'side answer');
  assert.equal(primary.decision.status, 'open');
  assert.equal(primary.reansweredFor('same'), undefined);
  assert.deepEqual(side.pendingDecisions, []);
  assert.equal(side.reansweredFor('same').Q, 'side answer');
  assert.equal(otherHub.decision.status, 'open');
  assert.equal(otherHub.reansweredFor('same'), undefined);
  resolve({ manager_id: 'work' });
  change({ interaction: { manager_id: 'work' } }, 'primary answer');
  assert.deepEqual(primary.pendingDecisions, []);
  assert.equal(primary.reansweredFor('same').Q, 'primary answer');
  assert.equal(side.reansweredFor('same').Q, 'side answer');
});

test('Wave 100: a receipt crossing the outbox read settles storage but never clears a new generation’s draft', async () => {
  const { ChatDraftStore, ChatOutboxEntry } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
  for (const [reconcile, replaceRepo] of [[false, false], [true, false], [true, true], [false, true]]) {
    const client = clientWith({ call: async () => ({ state: 'done' }) });
    client.features = ['client_ops'];
    const entry = Object.assign(new ChatOutboxEntry(), { id: 'message', revision: 'same', text: 'queued', target: client.target() });
    const store = new ChatDraftStore(client.local);
    await store.stage(client.scope(), entry);
    const started = Promise.withResolvers(), resume = Promise.withResolvers();
    const get = client.local.get.bind(client.local);
    let reads = 0;
    client.local.get = async key => {
      if (key === 'outbox:' + client.scope() && ++reads === (reconcile ? 2 : 1)) {
        started.resolve();
        await resume.promise;
      }
      return get(key);
    };
    const work = reconcile ? client.reconcileWrites() : client.acknowledgeWrite(entry.id);
    await waitForRequest(started.promise, work);
    if (replaceRepo) client.repository = {};
    else client.generation++;
    client.draft = 'new draft';
    client.draftRevision = entry.revision;
    client.operationState = 'active';
    resume.resolve();
    await work;
    assert.equal(client.draft, 'new draft');
    assert.equal(client.operationState, 'active');
    assert.equal((await store.list(client.scope()))[0].state, 'done');
  }
});

test('Wave 100: verification batches must be visible both at entry and when the repository dispatches', async () => {
  const queued = Promise.withResolvers(), gate = Promise.withResolvers();
  let calls = 0, posts = 0;
  const { feed } = await openFeed(async (path, method, body, id, admit) => {
    if (method !== 'POST') return { todos: [] };
    calls++;
    queued.resolve();
    await gate.promise;
    if (!admit()) throw new Error('request_updated');
    posts++;
    return { accepted: 1 };
  });
  const submit = () => feed.acceptVerifications([{ todo_id: 'task' }]);
  feed.setRouteAdmission(() => false);
  assert.equal(await submit(), undefined);
  assert.equal(calls, 0);
  feed.setRouteAdmission(() => true);
  const work = submit();
  await waitForRequest(queued.promise, work);
  feed.setRouteAdmission(() => true);
  gate.resolve();
  await assert.rejects(work, /request_updated/);
  assert.equal(posts, 0);
  assert.equal(feed.acceptingVerifications, false);
});

test('Wave 100: only evidence for the target decision can release an unsure reply', async () => {
  const round = '2026-12-01T12:00:00Z', task = { id: 'task', origin: 'thread' };
  const inconclusive = [undefined, {}, { todos: [] }, { todos: [{ id: 'other', done: true }] },
    { todos: [{ ...task, manager: 'elsewhere', done: true }] }, { todos: [task] },
    { todos: [{ ...task, ask: { asked_at: round } }] },
    { todos: [{ ...task, ask: { asked_at: '2026-12-01T11:59:00Z' } }] }];
  for (const evidence of [{ done_at: '2026-12-01T12:02:00Z' }, { ask: { asked_at: '2026-12-01T12:01:00Z' } },
    { ask: { asked_at: round, delivery: 'blocked', chosen: 'words' } }]) {
    let posts = 0, result;
    const { feed } = await openFeed(async (path, method) => {
      if (method === 'POST') {
        posts++;
        throw Object.assign(new Error('lost'), { status: 502 });
      }
      if (!result) throw new Error('offline');
      return result;
    });
    const key = feed.decisionRoundKey('task', round);
    const send = () => feed.sendTodoDecisionWords('task', round, 'ask', 'thread', 'words');
    assert.equal(await send(), false);
    for (result of inconclusive) {
      await feed.refreshDecisionReplyStatus(key);
      feed.setDecisionReplyDraft(key, 'edited');
      assert.equal(feed.decisionReplyState(key), 'unsure');
      assert.equal(await send(), false);
      assert.equal(await feed.answerTodoDecision('task', round, 'yes'), false);
      assert.equal(posts, 1);
    }
    result = { todos: [{ ...task, ...evidence }] };
    await feed.refreshDecisionReplyStatus(key);
    assert.equal(feed.decisionReplyState(key), '');
    assert.equal(feed.decisionReplyDraft(key), 'edited');
  }
});

test('Wave 100: concurrent item lookups return local matches and publish only the newest status', async () => {
  for (const delayPage of [false, true]) {
    const pending = Promise.withResolvers(), started = Promise.withResolvers();
    let delayed = false;
    const { feed } = await openFeed(async path => {
      const page = path.includes('/feed');
      if (!delayed && delayPage === page) {
        delayed = true;
        started.resolve();
        await pending.promise;
      }
      return page ? { items: [{ id: 'item', kind: 'receipt', conversation: 'thread' }] } : { todos: [] };
    });
    const first = feed.locateItem('item', 'receipt');
    await waitForRequest(started.promise, first);
    assert.equal(await feed.locateItem('item', 'message'), 'mismatch');
    pending.resolve();
    assert.equal(await first, 'found');
    assert.equal(feed.itemLookupStatus, 'mismatch');
  }
});

function queueClient(sent = []) {
  const client = clientWith({ send: async (_row, text) => { sent.push(text); return {}; } });
  client.canCompose = () => true;
  client.canSend = () => true;
  client.capabilities = () => ({ canSend: true });
  client.loadChat = async () => {};
  return client;
}

test('Wave 100: staging commits once even if refreshing the queue fails', async () => {
  const client = queueClient(), gate = Promise.withResolvers();
  const queue = client.offlineOutbox, stage = queue.stage.bind(queue), read = queue.loadChat.bind(queue);
  let calls = 0;
  queue.stage = async (...args) => { calls++; await gate.promise; return stage(...args); };
  queue.loadChat = async () => { throw new Error('read_failed'); };
  client.updateDraft('queued text');
  const first = client.queueOfflineMessage(client.draft);
  const duplicate = client.queueOfflineMessage(client.draft);
  gate.resolve();
  assert.deepEqual(await Promise.all([first, duplicate]), [true, false]);
  assert.equal(calls, 1);
  assert.equal(client.draft, '');
  assert.equal(JSON.parse(await client.local.get('draft:' + client.target())).text, '');
  assert.deepEqual((await read(client.scope(), client.target())).items.map(item => item.text), ['queued text']);
});

test('Wave 100: a queue commit cannot clear identical words retyped under a new revision', async () => {
  const client = queueClient();
  client.updateDraft('same words');
  const staged = client.queueOfflineMessage(client.draft);
  client.updateDraft('');
  client.updateDraft('same words');
  assert.equal(await staged, true);
  assert.equal(client.draft, 'same words');
});

test('Wave 100: revoking auto-send after the drain snapshot prevents the claim; manual send survives a failed mid-read', async () => {
  const sent = [], client = queueClient(sent), queue = client.offlineOutbox;
  assert.equal(await client.queueOfflineMessage('send once', true), true);
  const [item] = client.offlineQueueItems;
  const read = queue.loadChat.bind(queue);
  queue.loadChat = async (...args) => {
    const snapshot = await read(...args);
    await queue.setAutoSend(item.scope, item.targetKey, item.id, false);
    return snapshot;
  };
  await client.drainAutoSendOfflineQueue();
  assert.deepEqual(sent, []);
  const [latest] = (await read(item.scope, item.targetKey)).items;
  assert.equal(latest.status, 'pending');
  assert.equal(latest.autoSendOnReconnect, false);
  let refreshes = 0;
  queue.loadChat = async () => { refreshes++; throw new Error('read_failed'); };
  assert.equal(await client.sendOfflineQueueItemNow(item.id), true);
  assert.equal(refreshes, 1);
  assert.deepEqual(sent, ['send once']);
  assert.deepEqual((await read(item.scope, item.targetKey)).items, []);
});

test('Wave 100: queue edit merges the draft at handoff, persisting before removal and retaining the source on failure', async () => {
  const client = queueClient(), queue = client.offlineOutbox;
  assert.equal(await client.queueOfflineMessage('queued text'), true);
  const [item] = client.offlineQueueItems;
  const persist = client.persistDraft.bind(client);
  client.updateDraft('initial');
  client.persistDraft = async () => { throw new Error('disk_full'); };
  assert.equal(await client.editOfflineQueueItem(item.id), false);
  assert.equal(client.draft, 'initial');
  assert.equal((await queue.loadChat(item.scope, item.targetKey)).items[0].text, 'queued text');
  client.persistDraft = persist;
  const get = client.local.get.bind(client.local), remove = client.local.remove.bind(client.local);
  const reading = Promise.withResolvers(), resume = Promise.withResolvers();
  client.local.get = async key => {
    if (key.includes(':offline-items:')) { reading.resolve(); await resume.promise; }
    return get(key);
  };
  let durableAtRemoval;
  client.local.remove = async (key, ...args) => {
    if (key.includes(':offline-items:')) durableAtRemoval = JSON.parse(await get('draft:' + item.targetKey)).text;
    return remove(key, ...args);
  };
  const editing = client.editOfflineQueueItem(item.id);
  await waitForRequest(reading.promise, editing);
  client.updateDraft('typed while reading');
  resume.resolve();
  assert.equal(await editing, true);
  assert.equal(durableAtRemoval, 'queued text\ntyped while reading');
  assert.equal(client.draft, durableAtRemoval);
  assert.deepEqual((await queue.loadChat(item.scope, item.targetKey)).items, []);
});

test('Wave 100: an immediate send cannot overwrite the withdrawal journal before hydration', async () => {
  const client = queueClient(), target = client.target(), key = 'own-sends:' + client.scope();
  const reading = Promise.withResolvers(), resume = Promise.withResolvers(), staged = Promise.withResolvers();
  const get = client.local.get.bind(client.local);
  client.local.get = async name => {
    if (name !== key) return get(name);
    reading.resolve();
    await resume.promise;
    return JSON.stringify({ entries: [{ id: 'old', target, text: 'before', at: 1 }] });
  };
  await client.restoreLocalDelivery();
  client.updateDraft('after');
  const sending = client.send(undefined, undefined, () => staged.resolve());
  await waitForRequest(Promise.all([reading.promise, staged.promise]), sending);
  assert.equal(await get(key), '');
  resume.resolve();
  assert.equal(await sending, true);
  assert.deepEqual(JSON.parse(await get(key)).entries.map(entry => entry.text), ['before', 'after']);
  await client.local.purgeHub(client.profile.id);
  assert.equal(await get(key), '');
});

test('Wave 100: UUID failures do not drop a keystroke or keep a stale acknowledgement revision', () => {
  const client = queueClient();
  client.updateDraft('older');
  const previous = client.draftRevision;
  client.messaging.newId = () => { throw new Error('cache_unavailable'); };
  assert.doesNotThrow(() => client.updateDraft('newer'));
  assert.equal(client.draft, 'newer');
  assert.notEqual(client.draftRevision, previous);
  assert.equal(client.error, 'cache_unavailable');
});

test('Wave 100: a plan event revokes an older detail read before the feed refresh completes', async () => {
  const detail = Promise.withResolvers();
  const { feed, client } = await openFeed(() => detail.promise);
  feed.refresh = async () => {};
  const reading = feed.refreshPlan('p');
  client.event(JSON.stringify({ type: 'task_plan', manager: 'work', plan: { ...plan, title: 'New revision' } }));
  detail.resolve({ plan: { ...plan, title: 'Old revision' } });
  assert.equal(await reading, false);
  assert.notEqual(feed.plan('p').title, 'Old revision');
  assert.equal(feed.planIsFresh('p'), false);
  assert.equal(feed.planLoading('p'), false);
});

test('Wave 100: committed queue edits cannot dispatch after a chat switch or failed removal', async () => {
  for (const switchChat of [true, false]) {
    const sent = [], client = queueClient(sent), queue = client.offlineOutbox;
    await client.queueOfflineMessage('edit me', true);
    const [{ id, scope, targetKey }] = client.offlineQueueItems;
    const persist = client.persistDraft.bind(client), save = queue.saveDoc.bind(queue);
    let committed = false;
    client.persistDraft = async () => {
      await persist();
      committed = true;
      if (switchChat) {
        client.selected = new ResourceRow('next', 'Next', 'conversation');
        client.draft = 'new chat';
        client.offlineQueueItems = [];
      } else {
        client.updateDraft('rewritten');
      }
    };
    queue.saveDoc = async (...args) => {
      if (committed && !switchChat) throw new Error('disk_full');
      return save(...args);
    };
    assert.equal(await client.editOfflineQueueItem(id), true);
    assert.equal(client.draft, switchChat ? 'new chat' : 'rewritten');
    assert.equal(JSON.parse(await client.local.get('draft:' + targetKey)).text, 'edit me');
    assert.deepEqual(client.offlineQueueItems, []);
    const reopened = new queue.constructor(client.local);
    const { items } = await reopened.loadChat(scope, targetKey);
    if (switchChat) assert.deepEqual(items, []);
    else assert.equal(items[0].autoSendOnReconnect, false);
    for (const mode of ['automatic', 'manual']) assert.equal(await reopened.claimForDispatch(scope, targetKey, id, mode), undefined);
    await client.drainAutoSendOfflineQueue();
    assert.deepEqual(sent, []);
  }
});

test('Wave 100: a failed permission-only retry keeps the override even without preview support', async () => {
  const previews = [], starts = [];
  const { feed, client } = await openFeed(async (path, method, body) => {
    if (path.includes('/permission-preview?')) {
      previews.push(body);
      if (previews.length === 2) throw new Error('offline');
      return { permissions: [permission] };
    }
    if (method === 'POST') starts.push(path);
    return { plan };
  });
  feed.setPlanPermissionOverride('p', 0, 'default');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(await feed.previewPlanPermissions('p'), false);
  assert.deepEqual(previews, Array(2).fill({ tasks: [{ permission: 'default' }] }));
  assert.equal(await feed.startPlan('p'), false);
  client.features = [];
  assert.equal(await feed.previewPlanPermissions('p'), false);
  assert.equal(await feed.startPlan('p'), false);
  assert.equal(feed.planPermissionOverride('p', 0), 'default');
  assert.deepEqual(starts, []);
  client.features = ['permissions.task-plan-preview'];
  assert.equal(await feed.previewPlanPermissions('p'), true);
  assert.deepEqual(previews[2], previews[0]);
  assert.equal(feed.planPermissionOverride('p', 0), 'default');
});

test('Wave 100: repository replacement fences echo removal and nonterminal receipt cleanup', async () => {
  const { ChatDraftStore, ChatOutboxEntry } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
  for (const phase of ['echo', 'finish', 'list', 'acknowledge-list', 'checked']) {
    const record = { id: 'message', state: 'pending' };
    const client = clientWith({ call: async () => ({ state: 'failed' }) });
    const scope = client.scope(), store = new ChatDraftStore(client.local);
    const entry = Object.assign(new ChatOutboxEntry(), { id: record.id, target: client.target(), text: 'keep' });
    await store.stage(scope, entry);
    client.features = phase === 'checked' ? [] : ['client_ops'];
    const replace = () => { client.repository = {}; };
    if (phase === 'echo') {
      client.localMessages = [entry];
      client.echoedMessages.add(entry.id);
      client.completeLocalDelivery = async () => { await Promise.resolve(); replace(); };
      client.reconcileMessageCopies();
      await new Promise(resolve => setImmediate(resolve));
    } else {
      client.repository.mutations = {
        blocked: () => phase === 'checked' ? [] : [record], record: () => record,
        finish: async () => { if (phase === 'finish') replace(); }, acknowledge: async () => replace()
      };
      const get = client.local.get.bind(client.local);
      let reads = 0;
      client.local.get = async key => {
        if (key === 'outbox:' + scope && ++reads === (phase === 'acknowledge-list' ? 1 : 2)) replace();
        return get(key);
      };
      if (phase === 'acknowledge-list' || phase === 'checked') await client.acknowledgeWrite(entry.id);
      else await client.reconcileWrites();
      if (phase === 'finish') assert.equal(reads, 1);
    }
    assert.deepEqual(client.repository, {}, phase);
    assert.deepEqual((await store.list(scope)).map(row => row.state), ['pending'], phase);
  }
});

test('Wave 100: failed withdrawal journal writes leave claims and the draft retryable exactly once', async () => {
  const client = queueClient(), scope = client.scope(), target = client.target(), key = 'own-sends:' + scope;
  const raw = JSON.stringify({ entries: [{ id: 'message', target, text: 'restore', at: 1 }] });
  await client.local.put(key, raw);
  const put = client.local.put.bind(client.local);
  let writes = 0;
  client.local.put = async (name, ...args) => {
    if (name === key && ++writes === 1) throw new Error('disk_full');
    return put(name, ...args);
  };
  client.updateDraft('existing');
  const retry = async () => {
    client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: 'message', withdrawn: true }], ['message']);
    await client.messaging.restoreOwnSendsForScope(scope);
  };
  await retry();
  assert.equal(client.error, 'cache_unavailable');
  assert.equal(client.draft, 'existing');
  assert.equal(client.withdrawnNoticeId, '');
  assert.equal(client.messaging.ownSends.hasHandled(target, 'message'), false);
  assert.equal(await client.local.get(key), raw);
  await retry();
  await retry();
  assert.equal(writes, 2);
  assert.equal(client.draft, 'restore\nexisting');
  assert.equal(client.withdrawnNoticeId, 'message');
  assert.equal(client.messaging.ownSends.hasHandled(target, 'message'), true);
  assert.deepEqual(JSON.parse(await client.local.get(key)).handled, [target + '\nmessage']);
  assert.equal(JSON.parse(await client.local.get('draft:' + target)).text, 'restore\nexisting');
});

test('Wave 100: superseded legacy, tail, pending and older pages cannot publish items or cursors', async () => {
  for (const lane of ['legacy', 'initial', 'pending', 'older']) {
    const started = Promise.withResolvers(), resume = Promise.withResolvers();
    const tail = lane !== 'legacy';
    const page = id => ({ items: [{ id, kind: 'receipt', conversation: 'thread' }],
      [tail ? 'older_cursor' : 'next_cursor']: id + '-cursor' });
    let newer = false, todos = 0;
    const { feed, client } = await openFeed(async path => {
      if (!path.includes('/feed')) { todos++; return { todos: [] }; }
      if (newer) return page('new');
      if (lane === 'pending' && !path.includes('pending_cursor=')) return { pending_cursor: 'p', older_cursor: 'o' };
      if (lane === 'older' && !path.includes('older_cursor=')) return { older_cursor: 'o' };
      started.resolve();
      await resume.promise;
      return page('old');
    });
    client.managers = [{ id: 'work', feed_tail: tail }];
    const first = feed.locateItem('old', 'receipt');
    await waitForRequest(started.promise, first);
    newer = true;
    assert.equal(await feed.locateItem('new', 'receipt'), 'found');
    resume.resolve();
    assert.equal(await first, 'found');
    assert.equal(feed.nextCursor, 'new-cursor', lane);
    assert.deepEqual(feed.items.map(item => item.id), ['new'], lane);
    if (tail) assert.equal(feed.tailState.olderCursor, 'new-cursor', lane);
    assert.equal(todos, 1);
  }
});

test('Wave 100: only exhausted pending history permits an authoritative missing result', async () => {
  for (const more of [true, false]) {
    let pages = 0;
    const { feed, client } = await openFeed(async path => {
      if (!path.includes('/feed')) return { todos: [] };
      if (path.includes('pending_cursor=')) pages++;
      return { pending_items: [], pending_cursor: pages < 20 || more ? 'page-' + pages : '' };
    });
    client.managers = [{ id: 'work', feed_tail: true }];
    const expected = more ? 'error' : 'missing';
    assert.equal(await feed.locateItem('absent', 'message'), expected);
    assert.equal(feed.itemLookupStatus, expected);
    assert.equal(pages, 20);
  }
});

test('Wave 100: the editor inherits card permissions and its own reviewed change wins', async () => {
  const base = { ...plan, tasks: [{ ...plan.tasks[0], prompt: 'Check', cwd: '/app', machine: 'computer' }] };
  const previews = [];
  const { feed } = await openFeed(async (path, method, body) => {
    if (!path.includes('/permission-preview?')) return { plan: base };
    previews.push(body.tasks);
    return { permissions: [permission] };
  });
  feed.plans = { p: base };
  feed.setPlanPermissionOverride('p', 0, 'default');
  assert.equal(feed.beginEditPlan('p'), true);
  assert.equal(feed.editTasks[0].permission, 'default');
  feed.updateEditTask(0, 'permission', 'plan');
  assert.equal(await feed.startEditedPlan(), true);
  assert.equal(await feed.previewPlanPermissions('p'), true);
  assert.deepEqual(previews.slice(1), [[{ permission: 'plan' }], [{ permission: 'plan' }]]);
});

test('Wave 100: a large journal can still claim the newest withdrawal and rehydrate it', async () => {
  const client = queueClient(), scope = client.scope(), target = client.target();
  const ids = [];
  for (let i = 0; i < 3; i++) {
    client.updateDraft(String(i).repeat(90000));
    assert.equal(await client.send(), true);
    ids.push(JSON.parse(await client.local.get('own-sends:' + scope)).entries.at(-1).id);
  }
  const id = ids.at(-1);
  client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: id, withdrawn: true }], [id]);
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.withdrawnNoticeId, id);
  assert.equal(client.draft.length, 90000);
  assert.equal(client.draft[0], '2');
  const reloaded = new client.messaging.ownSends.constructor();
  reloaded.adoptJson(await client.local.get('own-sends:' + scope));
  assert.equal(reloaded.hasHandled(target, id), true);
});

test('Wave 100: a superseded lookup cannot publish a late plan detail or failure', async () => {
  for (const fail of [false, true]) {
    const started = Promise.withResolvers(), detail = Promise.withResolvers();
    const { feed } = await openFeed(async path => {
      if (path.includes('/task-plans/')) { started.resolve(); return detail.promise; }
      if (path.includes('/feed')) return { items: [{ id: 'card', kind: 'plan', ref: 'p' }, { id: 'new', kind: 'receipt' }] };
      return { todos: [] };
    });
    const first = feed.locateItem('card', 'plan');
    await waitForRequest(started.promise, first);
    assert.equal(await feed.locateItem('new', 'receipt'), 'found');
    if (fail) detail.reject(new Error('offline'));
    else detail.resolve({ plan: { ...plan, title: 'stale' } });
    assert.equal(await first, 'found');
    assert.equal(feed.error, '');
    assert.equal(feed.plans.p.title, undefined);
    assert.deepEqual(feed.loadingPlanIds, []);
  }
});

test('Wave 100: switching conversations during a pending withdrawal write recovers draft once on reopen', async () => {
  const client = queueClient();
  const scope = client.scope();
  const rowA = client.selected;
  const targetA = client.target();
  const rowB = Object.assign(new ResourceRow(), { kind: 'session', id: 'chat-b', machine: 'mac', session: 'chat-b', title: 'Chat B' });
  client.updateDraft('recover me after switch');
  assert.equal(await client.send(), true);
  const id = JSON.parse(await client.local.get('own-sends:' + scope)).entries.at(-1).id;
  client.draft = '';
  client.draftRevision = '';

  const putStarted = Promise.withResolvers();
  const releasePut = Promise.withResolvers();
  const origPut = client.local.put.bind(client.local);
  let intercepted = false;
  client.local.put = async (key, value, epoch) => {
    if (!intercepted && key === 'own-sends:' + scope) {
      intercepted = true;
      putStarted.resolve();
      await releasePut.promise;
    }
    return origPut(key, value, epoch);
  };

  client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: id, withdrawn: true }], [id]);
  await putStarted.promise;

  // Switch away to conversation B while own-sends persistence is still pending.
  client.selected = rowB;
  client.draft = 'chat b draft';
  releasePut.resolve();
  await client.messaging.restoreOwnSendsForScope(scope);

  // Conversation B must remain untouched while A's claim and restored draft committed atomically.
  assert.equal(client.draft, 'chat b draft');
  assert.equal(client.withdrawnNoticeId, '');
  assert.equal(JSON.parse(await client.local.get('draft:' + targetA)).text, 'recover me after switch');
  assert.equal(client.messaging.ownSends.hasHandled(targetA, id), true);

  // Reopen A: A reads its atomically persisted draft exactly once; subsequent restore or clearing never reinserts it.
  const reopenedDraft = JSON.parse(await client.local.get('draft:' + targetA));
  client.selected = rowA;
  client.draft = reopenedDraft.text;
  client.draftRevision = reopenedDraft.revision;
  client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: id, withdrawn: true }], [id]);
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.draft, 'recover me after switch');

  // If the user clears A's restored draft and saves, reopening A must NOT reinsert the deleted text.
  client.updateDraft('');
  await client.persistDraft();
  client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: id, withdrawn: true }], [id]);
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.draft, '');
  assert.equal(JSON.parse(await client.local.get('draft:' + targetA)).text, '');
});

test('Wave 100: image-only withdrawal rolls back if switched mid-transaction and recovers on reopen', async () => {
  const client = queueClient();
  const scope = client.scope();
  const rowA = client.selected;
  const targetA = client.target();
  const rowB = Object.assign(new ResourceRow(), { kind: 'session', id: 'chat-b', machine: 'mac', session: 'chat-b', title: 'Chat B' });
  await client.messaging.restoreOwnSendsForScope(scope, staged => {
    staged.noteSend(targetA, 'img-msg', '', 1, ['image/png\nBASE64DATA'], '', 10);
    return { publish: () => client.messaging.ownSends.noteSend(targetA, 'img-msg', '', 1, ['image/png\nBASE64DATA'], '', 10) };
  });

  const putStarted = Promise.withResolvers();
  const releasePut = Promise.withResolvers();
  const origPut = client.local.put.bind(client.local);
  let held = false;
  client.local.put = async (key, value, epoch) => {
    if (!held && key === 'own-sends:' + scope) {
      held = true;
      putStarted.resolve();
      await releasePut.promise;
    }
    return origPut(key, value, epoch);
  };

  client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: 'img-msg', withdrawn: true }], ['img-msg']);
  await putStarted.promise;
  client.selected = rowB;
  client.draft = 'b stays clean';
  releasePut.resolve();
  await client.messaging.restoreOwnSendsForScope(scope);

  // Switch rolled back / aborted image withdrawal: B untouched and img-msg NOT marked handled.
  assert.equal(client.draft, 'b stays clean');
  assert.deepEqual(client.withdrawnRestoreImages, []);
  assert.equal(client.messaging.ownSends.hasHandled(targetA, 'img-msg'), false);

  // Reopen A: image withdrawal now commits and delivers its image exactly once.
  client.selected = rowA;
  client.draft = '';
  client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: 'img-msg', withdrawn: true }], ['img-msg']);
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.deepEqual(client.withdrawnRestoreImages, ['image/png\nBASE64DATA']);
  assert.equal(client.withdrawnNoticeId, 'img-msg');
  assert.equal(client.messaging.ownSends.hasHandled(targetA, 'img-msg'), true);
});

test('Wave 100: withdrawal arriving during draft loading replays once on load completion without a new feed event', async () => {
  const client = queueClient();
  const scope = client.scope();
  const target = client.target();
  client.updateDraft('recover after load');
  assert.equal(await client.send(), true);
  const id = JSON.parse(await client.local.get('own-sends:' + scope)).entries.at(-1).id;
  client.draft = '';
  client.draftRevision = '';
  client.draftLoading = true;

  client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: id, withdrawn: true }], [id]);
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.draft, '');
  assert.equal(client.withdrawnNoticeId, '');

  // Draft load completes with NO additional feed event.
  client.draftLoading = false;
  client.messaging.flushDeferredWithdrawnRestore();
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.draft, 'recover after load');
  assert.equal(client.withdrawnNoticeId, id);

  // Calling flush again does not duplicate.
  client.messaging.flushDeferredWithdrawnRestore();
  await client.messaging.restoreOwnSendsForScope(scope);
  assert.equal(client.draft, 'recover after load');
});

test('Wave 100: late draftLoading rollback before commit and multiple deferred withdrawals replay on flush', async () => {
  // 1. Late draftLoading toggle right before commitAdmit rolls back and defers image restore for flush.
  {
    const client = queueClient();
    const scope = client.scope();
    const target = client.target();
    await client.messaging.restoreOwnSendsForScope(scope, staged => {
      staged.noteSend(target, 'late-img', '', 1, ['image/png\nLATEIMG'], '', 10);
      return { publish: () => client.messaging.ownSends.noteSend(target, 'late-img', '', 1, ['image/png\nLATEIMG'], '', 10) };
    });
    const putStarted = Promise.withResolvers();
    const releasePut = Promise.withResolvers();
    const origPut = client.local.put.bind(client.local);
    let held = false;
    client.local.put = async (key, value, epoch) => {
      if (!held && key === 'own-sends:' + scope) {
        held = true;
        putStarted.resolve();
        await releasePut.promise;
      }
      return origPut(key, value, epoch);
    };
    client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: 'late-img', withdrawn: true }], ['late-img']);
    await putStarted.promise;
    client.draftLoading = true;
    releasePut.resolve();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.deepEqual(client.withdrawnRestoreImages, []);
    assert.equal(client.messaging.ownSends.hasHandled(target, 'late-img'), false);
    client.draftLoading = false;
    client.messaging.flushDeferredWithdrawnRestore();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.deepEqual(client.withdrawnRestoreImages, ['image/png\nLATEIMG']);
    assert.equal(client.withdrawnNoticeId, 'late-img');
  }

  // 2. Two disjoint non-cumulative withdrawals during draftLoading are both preserved and replayed on a single flush.
  {
    const client = queueClient();
    const scope = client.scope();
    const target = client.target();
    await client.messaging.restoreOwnSendsForScope(scope, staged => {
      staged.noteSend(target, 'w-1', 'first withdrawn', 0, [], '', 10);
      staged.noteSend(target, 'w-2', 'second withdrawn', 0, [], '', 20);
      return {
        publish: () => {
          client.messaging.ownSends.noteSend(target, 'w-1', 'first withdrawn', 0, [], '', 10);
          client.messaging.ownSends.noteSend(target, 'w-2', 'second withdrawn', 0, [], '', 20);
        }
      };
    });
    client.draft = '';
    client.draftRevision = '';
    client.draftLoading = true;
    client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: 'w-1', withdrawn: true }], ['w-1']);
    client.messaging.scheduleWithdrawnRestore(scope, target, [{ client_msg_id: 'w-2', withdrawn: true }], ['w-2']);
    client.draftLoading = false;
    client.messaging.flushDeferredWithdrawnRestore();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.equal(client.messaging.ownSends.hasHandled(target, 'w-1'), true);
    assert.equal(client.messaging.ownSends.hasHandled(target, 'w-2'), true);
    assert.ok(client.draft.includes('first withdrawn'));
    assert.ok(client.draft.includes('second withdrawn'));
  }

  // 3. Per-(scope, target) deferred queues survive an A -> B -> A switch without clearing each other.
  {
    const client = queueClient();
    const scope = client.scope();
    const rowA = client.selected;
    const targetA = client.target();
    const rowB = Object.assign(new ResourceRow(), { kind: 'session', id: 'chat-b', machine: 'mac', session: 'chat-b', title: 'Chat B' });
    client.selected = rowB;
    const targetB = client.target();
    client.selected = rowA;
    await client.messaging.restoreOwnSendsForScope(scope, staged => {
      staged.noteSend(targetA, 'wa', 'text for A', 0, [], '', 10);
      staged.noteSend(targetB, 'wb', 'text for B', 0, [], '', 20);
      return {
        publish: () => {
          client.messaging.ownSends.noteSend(targetA, 'wa', 'text for A', 0, [], '', 10);
          client.messaging.ownSends.noteSend(targetB, 'wb', 'text for B', 0, [], '', 20);
        }
      };
    });
    client.draft = '';
    client.draftRevision = '';
    client.draftLoading = true;
    client.messaging.scheduleWithdrawnRestore(scope, targetA, [{ client_msg_id: 'wa', withdrawn: true }], ['wa']);
    client.selected = rowB;
    client.messaging.scheduleWithdrawnRestore(scope, targetB, [{ client_msg_id: 'wb', withdrawn: true }], ['wb']);
    client.draftLoading = false;
    client.messaging.flushDeferredWithdrawnRestore();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.equal(client.draft, 'text for B');
    assert.equal(client.messaging.ownSends.hasHandled(targetA, 'wa'), false);

    client.selected = rowA;
    client.draft = '';
    client.draftRevision = '';
    client.messaging.flushDeferredWithdrawnRestore();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.equal(client.draft, 'text for A');
    assert.equal(client.messaging.ownSends.hasHandled(targetA, 'wa'), true);
  }

  // 4. Revisit first pair after 64 other pairs enqueue while loading: first pair's deferred queue survives intact.
  {
    const client = queueClient();
    const scope = client.scope();
    const rowFirst = client.selected;
    const targetFirst = client.target();
    await client.messaging.restoreOwnSendsForScope(scope, staged => {
      staged.noteSend(targetFirst, 'w-first', 'first survives 64 others', 0, [], '', 10);
      return { publish: () => client.messaging.ownSends.noteSend(targetFirst, 'w-first', 'first survives 64 others', 0, [], '', 10) };
    });
    client.draft = '';
    client.draftRevision = '';
    client.draftLoading = true;
    client.messaging.scheduleWithdrawnRestore(scope, targetFirst, [{ client_msg_id: 'w-first', withdrawn: true }], ['w-first']);
    for (let i = 0; i < 65; i++) {
      client.selected = Object.assign(new ResourceRow(), { kind: 'session', id: 'other-' + i, machine: 'mac', session: 'other-' + i, title: 'Other ' + i });
      client.messaging.scheduleWithdrawnRestore(scope, client.target(), [{ client_msg_id: 'w-o-' + i, withdrawn: true }], ['w-o-' + i]);
    }
    client.selected = rowFirst;
    client.draftLoading = false;
    client.messaging.flushDeferredWithdrawnRestore();
    await client.messaging.restoreOwnSendsForScope(scope);
    assert.equal(client.draft, 'first survives 64 others');
    assert.equal(client.messaging.ownSends.hasHandled(targetFirst, 'w-first'), true);
  }
});

test('Wave 100: capped pending history still searches older pages before reporting error', async () => {
  for (const matchOlder of [true, false]) {
    let pendingPages = 0;
    let olderReads = 0;
    const { feed, client } = await openFeed(async path => {
      if (!path.includes('/feed')) return { todos: [] };
      if (path.includes('pending_cursor=')) {
        pendingPages++;
        return { pending_items: [], pending_cursor: 'page-' + pendingPages };
      }
      if (path.includes('older_cursor=older-1')) {
        olderReads++;
        return matchOlder
          ? { items: [{ id: 'older-hit', kind: 'message' }] }
          : { items: [] };
      }
      return { pending_items: [], pending_cursor: 'page-0', older_cursor: 'older-1' };
    });
    client.managers = [{ id: 'work', feed_tail: true }];
    const expected = matchOlder ? 'found' : 'error';
    assert.equal(await feed.locateItem('older-hit', 'message'), expected);
    assert.equal(feed.itemLookupStatus, expected);
    assert.equal(pendingPages, 20);
    assert.equal(olderReads, 1);
  }
});
