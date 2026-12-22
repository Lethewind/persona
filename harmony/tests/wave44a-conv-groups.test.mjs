import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { registerSidebarGroupHost } from './support/sidebar-group-host.mjs';
import test from 'node:test';
import { GROUP_COLORS, groupNameError, groupTagChoices, movedConversationTags, readConversationGroups, sidebarGroups } from '../entry/src/main/ets/core/ConversationGroups.ts';
import { filterSidebarConversationRows, preserveReorderedNavigationKeys, SIDEBAR_PAGES_MAX } from '../entry/src/main/ets/core/SidebarNavigation.ts';
import { isSidebarDerivedNavEnabled } from '../entry/src/main/ets/core/LabsSettings.ts';
import { isDeletedConversation } from '../entry/src/main/ets/core/RemovalRules.ts';

const root = new URL('../entry/src/main/ets/', import.meta.url);
const source = path => readFileSync(new URL(path, root), 'utf8');

registerSidebarGroupHost();

const { ConversationGroupActions, ChatActionTarget, GroupEditorTarget } = await import('../entry/src/main/ets/models/AllChatActions.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { DirectionTreeModel } = await import('../entry/src/main/ets/models/DirectionTreeModel.ets');
const { SidebarConversationLabel, SidebarDirectionEntry } = await import('../entry/src/main/ets/components/SidebarDirectionEntry.ets');
const { SidebarGroupList, SidebarConversationGroups, ConversationGroupHeadingMenu, ConversationGroupRowMenu, NewConversationGroupItem } =
  await import('../entry/src/main/ets/components/SidebarConversationGroups.ets');
const { PhoneRecentChatMenu, stepRecentConversation } = await import('../entry/src/main/ets/components/PhoneRecentChatMenu.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { BoundRow, reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { toasts, deviceLook, HttpFailure } = await import('wave44a:native');
const { ConversationGroupEditorSheet } = await import('../entry/src/main/ets/components/ConversationGroupEditorSheet.ets');
const { ScheduledChatOrigins, SidebarTaskHistory } = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');
const nextTurn = () => new Promise(done => setImmediate(done));
const group = (tag, color = 'blue') => ({ tag, color });
const one = group('One'), two = group('Two', 'green');

function chat(id, tags = [], fields = {}) {
  return ResourceRow.from({ session_id: id, machine_id: 'computer', title: id, tags, ...fields }, 'conversation');
}

async function fixture(rows = [chat('chat/1', ['note', 'One'])], profile = { conversation_groups: [one, two], conversation_groups_conditional: true }, clientFields = {}) {
  const state = { profile: structuredClone(profile), calls: [], reads: 0, generation: 1, refreshes: 0 };
  const repo = {
    transport: {}, isDefaultManager: () => true,
    async call(path, method, body, op, admit, _completed, acknowledged, _empty, _max, headers) {
      if (path.startsWith('/api/v1/assistant/directions/tree')) return state.readTree(path);
      assert.ok(admit());
      assert.equal(headers['X-Persona-Manager'], client.profile.manager || client.rosterDefaultId);
      if (method === 'GET') { state.reads++; return state.get ? state.get() : structuredClone(state.profile); }
      state.calls.push({ method, path, body: structuredClone(body), op, headers: { ...headers } });
      assert.ok(Array.isArray(body.expected_conversation_groups));
      if (JSON.stringify(body.expected_conversation_groups) !== JSON.stringify(state.profile.conversation_groups)) {
        throw refusal(409, 'conflict', 'conversation groups changed');
      }
      let result = { ok: true, changed: true };
      if (state.change) result = await state.change(path, body, admit);
      else if (path === listPath) state.profile.conversation_groups = structuredClone(body.conversation_groups);
      else if (path === renamePath) state.profile.conversation_groups = state.profile.conversation_groups.map(g =>
        g.tag === body.from ? group(body.to, g.color) : g);
      else if (path.endsWith('/group') && body.color) state.profile.conversation_groups.push(group(body.group, body.color));
      assert.equal(typeof acknowledged, 'function');
      if (!acknowledged(result)) throw Object.assign(new Error('result_unknown'), { resultUnknown: true });
      return result;
    }
  };
  const client = {
    profile: { id: 'group', manager: 'desk' }, connected: true, viewerRole: 'full', demo: false, features: [],
    sidebarConfig: JSON.stringify({ leaders: ['pinned'], background_supervisor: 'supervisor' }), mainId: 'main',
    mainMachineId: 'computer', conversations: rows, conversationOrder: [], assistantSettingsRevision: 0,
    scope: () => 'group/' + client.profile.manager, connectionGeneration: () => state.generation,
    owns: (gen, scope) => gen === state.generation && scope === client.scope(), repo: () => repo, observeEvents: () => () => {},
    refresh: async () => { state.refreshes++; }, operationBlocked: () => false, ...clientFields
  };
  const actions = new ConversationGroupActions();
  actions.bind(client);
  await nextTurn();
  return { state, client, actions, owner: actions.owner, snapshot: () => actions.actionSnapshot(), target: row => new ChatActionTarget(client, row) };
}

const listPath = '/api/v1/assistant/conversation-groups', renamePath = listPath + '/rename';
const receiptId = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;
function refusal(status, code, detail = code) {
  return Object.assign(new Error(code), { status, code, rawBody: JSON.stringify({ code, error: detail }) });
}

// Execute the page handlers themselves, including their choice of projection inputs, row bindings and targets.
const pageSource = source('pages/Index.ets');
const pageMethods = ['syncConversationRows', 'sidebarRowVisible', 'hideChatTitle', 'openSidebarTreeTarget'].map(name =>
  pageSource.match(new RegExp(`^  private ${name}\\([^\\n]*\\{[\\s\\S]*?^  \\}`, 'm'))[0]).join('\n');
const PageProjection = new Function('Wire', 'reconcileBoundRows', 'filterSidebarConversationRows', 'isSidebarDerivedNavEnabled',
  'isDeletedConversation', 'return ' + stripTypeScriptTypes('class PageProjection {\n' + pageMethods + '\n}'))(
  Wire, reconcileBoundRows, filterSidebarConversationRows, isSidebarDerivedNavEnabled, isDeletedConversation);

async function orderView(rows = [chat('a'), chat('b'), chat('beyond-recent', ['One'])], saved = [], clientFields = {}) {
  const f = await fixture(rows, undefined, clientFields), { client, state } = f;
  const view = new SidebarConversationGroups(), tree = new DirectionTreeModel();
  const page = Object.assign(new PageProjection(), { model: client, sidebarMounted: true, wide: () => false,
    sidebarGroups: new SidebarGroupList(), sidebarTaskHistory: new SidebarTaskHistory(), sidebarDirectionTree: tree,
    conversationGroupActions: f.actions, directionRowBindings: [], recentConversationRowBindings: [] });
  view.model = client; view.actions = f.actions; view.tree = tree;
  client.conversationOrder = saved.slice();
  state.rosterVisits = 0;
  client.conversations = new Proxy(client.conversations, { get(array, prop, receiver) {
    if (typeof prop === 'string' && /^\d+$/.test(prop)) state.rosterVisits++;
    return Reflect.get(array, prop, receiver);
  } });
  const project = () => {
    page.syncConversationRows();
    view.treeEnabled = deviceLook.sidebarConversationTreeEnabled;
    view.order = page.conversationRowBindings; view.recent = page.recentConversationRowBindings;
    view.directions = page.directionRowBindings; view.sections = page.sidebarGroups.sections; view.groupAction = page.sidebarGroups.action;
  };
  project();
  view.aboutToAppear();
  state.orderWrites = [];
  state.rosterVisits = 0;
  client.saveConversationOrder = async order => {
    state.orderWrites.push(order.slice()); client.conversationOrder = order.slice(); return true;
  };
  return { ...f, view, tree, page, project };
}

test('the current profile, explicit null and empty lists, and legacy filters have distinct capabilities', () => {
  assert.deepEqual(readConversationGroups({ conversation_groups: null, conversation_tag_filters: ['old'], conversation_groups_conditional: true }), {
    supported: false, groups: [group('old')]
  });
  assert.deepEqual(readConversationGroups({ conversation_groups: undefined, conversation_tag_filters: ['old'], conversation_groups_conditional: true }), {
    supported: false, groups: [group('old')]
  });
  assert.deepEqual(readConversationGroups({ conversation_groups: [], conversation_tag_filters: ['old'], conversation_groups_conditional: true }), { supported: true, groups: [] });
  assert.deepEqual(readConversationGroups({ conversation_groups: [one], conversation_groups_conditional: false }), { supported: false, groups: [one] });
  const filters = [' tag0 ', 'tag0', '', ...Array.from({ length: 25 }, (_, i) => 'tag' + i)];
  const legacy = readConversationGroups({ conversation_tag_filters: filters });
  assert.equal(legacy.supported, false);
  assert.equal(legacy.groups.length, 20);
  assert.deepEqual(legacy.groups.slice(0, 9).map(g => g.color), ['blue', 'green', 'amber', 'orange', 'pink', 'purple', 'teal', 'gray', 'blue']);
  assert.deepEqual(readConversationGroups({ conversation_groups: [one, two] }).groups, [one, two]);
  assert.throws(() => readConversationGroups({ conversation_groups: [group('work', 'future')] }), /response_invalid/);
  assert.equal(groupNameError(' 🐈'.trim().repeat(32)), '');
  assert.equal(groupNameError('🐈'.repeat(33)), 'conversation_groups_too_long');
  const wire = readFileSync(new URL('../../server/internal/assistantwire/conversation_groups.go', import.meta.url), 'utf8');
  assert.equal(GROUP_COLORS.map(color => '"' + color + '"').join(', '), wire.match(/ConversationGroupColors = \[\]string\{([^}]+)\}/)[1]);
});

test('null or invalid snapshots cannot enable a write; a reply for another manager cannot enable editing', async () => {
  for (const raw of [null, undefined, [one, one], [group('bad', 'future')], {}, Array(21).fill(one)]) {
    const { state, actions, owner, snapshot } = await fixture([], {
      conversation_groups_conditional: true, conversation_groups: raw, conversation_tag_filters: ['legacy']
    });
    assert.equal(snapshot(), undefined);
    assert.equal(actions.editable(owner), false);
    assert.equal(actions.loadFailed, raw != null);
    assert.deepEqual(state.calls, []);
  }
  const f = await fixture();
  f.state.profile.manager = 'other';
  assert.equal(await f.actions.refresh(f.owner), false);
  assert.equal(await f.actions.create({ owner: f.owner, groups: [] }, 'New', 'blue'), 'request_updated');
  assert.deepEqual(f.state.calls, []);
});

test('the sidebar can create its first group without a chat; incomplete and legacy profiles stay read-only', async t => {
  for (const [shape, profile, editable] of [
    ['empty', { conversation_groups: [], conversation_groups_conditional: true }, true],
    ['missing', { conversation_groups_conditional: true }, false],
    ['null', { conversation_groups: null, conversation_groups_conditional: true }, false],
    ['legacy filters', { conversation_tag_filters: ['Legacy'] }, false],
    ['no conditional writes', { conversation_groups: [], conversation_groups_conditional: false }, false]
  ]) await t.test(shape, async t => {
    const { actions, owner, snapshot, state } = await fixture([], profile);
    const action = snapshot(); // the shell supplies this to its new-group menu item
    assert.equal(!!action, editable);
    if (!action) {
      assert.deepEqual(actions.groups, profile.conversation_tag_filters ? [group('Legacy')] : []);
      assert.equal(await actions.create({ owner, groups: [] }, 'planning', 'blue'), 'request_updated');
      assert.deepEqual(state.calls, []);
      t.diagnostic(`profile=${JSON.stringify(profile)}; editable=false; writes=${state.calls.length}`);
      return;
    }
    Object.assign(new NewConversationGroupItem(), { actions, action, current: () => true }).openNew();
    const panel = Object.assign(new ConversationGroupEditorSheet(), { actions, target: actions.editor });
    panel.aboutToAppear(); panel.name = 'planning'; await panel.submit();
    assert.equal(panel.error, ''); assert.equal(actions.editor, undefined);
    assert.deepEqual(state.calls.map(c => [c.method, c.path, c.body]), [
      ['PUT', listPath, { conversation_groups: [group('planning')], expected_conversation_groups: [] }]
    ]);
    assert.deepEqual(actions.groups, [group('planning')]);
    t.diagnostic(`profile=${JSON.stringify(profile)}; ${JSON.stringify(state.calls[0].body)}; groups=${JSON.stringify(actions.groups)}`);
  });
});

function groupRepository(manager, transport) {
  const values = new Map();
  const local = { get: async k => values.get(k) || '', put: async (k, v) => values.set(k, v), remove: async k => values.delete(k) };
  return new HubRepository({ managerId: manager, hubId: 'test-hub' }, local, () => {}, manager, transport);
}

test('only a fresh read after an unknown group receipt releases the persisted route', async t => {
  for (const [path, method, reply] of [
    [listPath, 'PUT', 'unknown'], [renamePath, 'POST', 'in_doubt'],
    ['/api/v1/assistant/conversations/chat%2F1/group', 'PUT', 'unknown']
  ]) await t.test(path, async () => {
    const { client, actions, snapshot } = await fixture();
    const values = new Map(), events = [];
    let status = 'unknown', profile = 'failed', sends = 0, manager = 'desk';
    const transport = { async request(url, verb, raw, id) {
      if (verb !== 'GET') {
        sends++;
        if (sends > 1) return JSON.stringify({ ok: true, changed: true });
        if (reply === 'in_doubt') throw new HttpFailure(502, 'assistant_in_doubt', true, false);
        return JSON.stringify({ state: 'unknown' });
      }
      events.push(url);
      if (url.startsWith('/api/v1/ops/')) return JSON.stringify({ id: url.split('/').pop(), state: status, target: { query: 'manager=' + manager } });
      if (profile === 'failed') throw new Error('offline');
      return JSON.stringify({ manager: 'desk', conversation_groups_conditional: profile !== 'legacy',
        conversation_groups: [one], conversations: [{ session_id: 'chat/1', machine_id: 'computer', tags: ['One'] }] });
    } };
    const reopen = async () => {
      const local = { get: async k => values.get(k) || '', put: async (k, v) => values.set(k, v), remove: async k => values.delete(k) };
      const repo = new HubRepository({ managerId: 'desk', hubId: 'test-hub' }, local,
        () => { client.unresolvedWrites = repo.mutations.blocked(); }, 'desk', transport);
      await repo.mutations.load();
      client.unresolvedWrites = repo.mutations.blocked();
      client.repo = () => repo;
      client.features = ['client_ops'];
      client.operationBlocked = route => client.unresolvedWrites.some(record => record.path === route);
      return repo;
    };
    const first = await reopen();
    await assert.rejects(first.call(path, method, { expected_conversation_groups: [one, two] }, '44000000-0000-4000-8000-000000000042'));
    const uncertain = first.mutations.blocked()[0];
    assert.equal(uncertain.state, 'unknown');
    const other = await first.mutations.begin('/api/v1/sessions/box/1/messages', 'POST', '', '44000000-0000-4000-8000-000000000043');
    await first.mutations.finish(other, 'unknown');
    const journal = (await reopen()).mutations;
    actions.bind(client); await nextTurn();
    assert.equal(client.operationBlocked(path), true);
    profile = 'legacy';
    await actions.refresh(actions.owner);
    assert.equal(client.operationBlocked(path), true);
    profile = 'current'; manager = 'other';
    await actions.refresh(actions.owner);
    assert.equal(client.operationBlocked(path), true);
    manager = 'desk'; status = 'pending';
    await actions.refresh(actions.owner);
    assert.equal(client.operationBlocked(path), true);
    status = 'unknown';
    events.length = 0;
    if (path === listPath) assert.equal(await actions.create(snapshot(), 'Later', 'green'), 'request_updated');
    else assert.equal(await actions.refresh(actions.owner), true);
    assert.deepEqual(events, ['/api/v1/ops/' + uncertain.id, '/api/v1/assistant']);
    assert.equal(client.operationBlocked(path), false);
    assert.equal(journal.record(uncertain.id).state, 'checked');
    assert.equal(journal.record(other.id).state, 'unknown');
    assert.equal(sends, 1, 'a read must never replay the write');
    assert.deepEqual(snapshot().groups, [one]);
    const again = await reopen();
    assert.equal(again.mutations.record(uncertain.id).state, 'checked');
    await again.call(path, method, { expected_conversation_groups: [one] }, '44000000-0000-4000-8000-000000000044');
    assert.equal(sends, 2);
  });
});

test('a forgotten or unavailable receipt only releases the same manager group after a fresh conditional profile', async t => {
  for (const mode of ['404', 'no client_ops']) await t.test(mode, async () => {
    const { client, actions, snapshot } = await fixture();
    const saved = new Map(), requests = [];
    let profile = 'failed', receipt = 404, sends = 0;
    client.features = mode === '404' ? ['client_ops'] : [];
    client.profile.manager = '';
    client.rosterDefaultId = 'desk';
    client.operationBlocked = path => client.unresolvedWrites.some(r => r.path === path);
    const connect = async () => {
      const local = { get: async k => saved.get(k) || '', put: async (k, v) => saved.set(k, v), remove: async k => saved.delete(k) };
      const transport = { async request(url, method, body, id) {
        requests.push([url, method]);
        if (method !== 'GET') {
          sends++;
          if (sends === 1) throw new HttpFailure(503, 'assistant_offline', true, false);
          assert.deepEqual(JSON.parse(body).expected_conversation_groups, [one]);
          return JSON.stringify({ ok: true, changed: true });
        }
        if (url.startsWith('/api/v1/ops/')) throw new HttpFailure(receipt, 'no_operation', false, false);
        if (profile === 'failed') throw new Error('not connected');
        return JSON.stringify({ manager: profile === 'wrong' ? 'other' : client.rosterDefaultId,
          conversation_groups_conditional: profile !== 'legacy', conversation_groups: [one], conversations: [] });
      } };
      const repo = new HubRepository({ managerId: '', hubId: 'hub' }, local,
        () => { client.unresolvedWrites = repo.mutations.blocked(); }, '', transport);
      await repo.mutations.load();
      client.unresolvedWrites = repo.mutations.blocked();
      client.repo = () => repo;
      actions.bind(client); await nextTurn();
      return repo.mutations;
    };
    profile = 'ok';
    const first = await connect();
    assert.equal(await actions.create(snapshot(), 'Next', 'green'), 'result_unknown');
    const id = first.blocked()[0].id;
    const pending = await first.begin(renamePath, 'POST', '', '44000000-0000-4000-8000-000000000048');
    await first.finish(pending, 'pending');
    const unrelated = await first.begin('/api/v1/sessions/box/1/messages', 'POST', '', '44000000-0000-4000-8000-000000000049');
    await first.finish(unrelated, 'unknown');
    profile = 'failed';
    client.rosterDefaultId = 'other';
    profile = 'ok';
    const switched = await connect();
    assert.equal(switched.record(id).state, 'unknown', 'another default manager cannot acknowledge this edit');
    client.rosterDefaultId = 'desk';
    profile = 'failed';
    const journal = await connect();
    assert.equal(journal.record(id).manager, 'desk');
    for (profile of ['failed', 'legacy', 'wrong']) {
      await actions.refresh(actions.owner);
      assert.equal(journal.record(id).state, 'unknown');
    }
    profile = 'ok';
    if (mode === '404') {
      receipt = 503;
      await actions.refresh(actions.owner);
      assert.equal(journal.record(id).state, 'unknown', 'a transport failure is not a missing receipt');
      receipt = 404;
    }
    const start = requests.length;
    assert.equal(await actions.refresh(actions.owner), true);
    assert.equal(journal.record(id).state, 'checked');
    assert.equal(client.operationBlocked(listPath), false);
    assert.equal(journal.record(pending.id).state, 'pending');
    assert.equal(journal.record(unrelated.id).state, 'unknown');
    assert.equal(sends, 1);
    assert.equal(requests.slice(start).some(([url]) => url === '/api/v1/ops/' + id), mode === '404');
    if (mode !== '404') assert.equal(requests.some(([url]) => url.startsWith('/api/v1/ops/')), false);
    const restored = await connect();
    assert.equal(restored.record(id).state, 'checked');
    assert.equal(await actions.create(snapshot(), 'Next', 'green'), '');
    assert.equal(sends, 2);
  });
});

test('every group route passes its exact snapshot, manager and own stable v4 ID through the real repository and journal', async () => {
  const { client, actions, target, snapshot } = await fixture();
  const calls = [];
  const transport = { async request(path, method, raw, id, _max, _timeout, headers) {
    calls.push({ path, method, body: raw ? JSON.parse(raw) : null, id, headers });
    if (method === 'GET') return JSON.stringify({ manager: 'default-desk', conversation_groups: [], conversation_groups_conditional: true });
    assert.equal(repo.mutations.record(id)?.state, 'pending');
    return JSON.stringify({ ok: true, changed: true });
  } };
  const repo = groupRepository('', transport);
  client.profile.manager = ''; client.rosterDefaultId = 'default-desk'; client.repo = () => repo;
  actions.bind(client); await nextTurn();
  assert.equal(await actions.move(snapshot(), target(client.conversations[0]), 'One', 'blue'), '');
  assert.equal(await actions.rename(snapshot(), 'One', 'First'), '');
  assert.equal(await actions.ungroup(snapshot(), 'First'), '');
  assert.equal(await actions.create(snapshot(), 'Two', 'green'), '');
  const [read, ...writes] = calls;
  assert.deepEqual([read.method, read.id, read.path], ['GET', '', '/api/v1/assistant']);
  assert.deepEqual(writes.map(c => [c.method, c.path, c.body]), [
    ['PUT', '/api/v1/assistant/conversations/chat%2F1/group', { group: 'One', color: 'blue', expected_conversation_groups: [] }],
    ['POST', renamePath, { from: 'One', to: 'First', expected_conversation_groups: [one] }],
    ['PUT', listPath, { conversation_groups: [], expected_conversation_groups: [group('First')] }],
    ['PUT', listPath, { conversation_groups: [two], expected_conversation_groups: [] }]
  ]);
  assert.equal(new Set(writes.map(c => c.id)).size, writes.length);
  for (const call of writes) {
    assert.match(call.id, receiptId);
    assert.deepEqual(call.headers, { 'X-Persona-Manager': 'default-desk' });
    assert.equal(repo.mutations.record(call.id)?.state, 'done');
  }
  // A previously admitted operation can block this one inside the journal, even after the UI's preflight.
  await repo.mutations.begin(listPath, 'PUT', '{}', '00000000-0000-4000-8000-000000000001');
  assert.equal(await actions.ungroup(snapshot(), 'Two'), 'pending_action');
  assert.equal(calls.length, 5, 'a pre-dispatch refusal does not reach the transport');
});

test('membership follows group order, moves preserve ordinary tags and never truncate a full chat', () => {
  const rows = [{ id: 1, tags: ['Two', 'One', 'note'] }, { id: 2, tags: ['other'] }];
  assert.deepEqual(sidebarGroups(rows, [one, two], row => row.tags).map(s => s.rows.map(r => r.id)), [[1], []]);
  assert.deepEqual(movedConversationTags(rows[0].tags, [one, two], 'Two'), ['Two', 'note']);
  assert.deepEqual(movedConversationTags(rows[0].tags, [one, two], ''), ['note']);
  assert.equal(movedConversationTags(Array.from({ length: 10 }, (_, i) => String(i)), [one], 'One'), undefined);
  const choices = groupTagChoices([['x', 'x'], ['x', 'One'], ['x'], ['__proto__']], [one], row => row, row => row.length === 2 && row[1] === 'x');
  assert.deepEqual(Object.fromEntries(choices.map(c => [c.tag, c.count])), { ['__proto__']: 1, x: 1 });
});

test('native sidebar groups all eligible chats before capping Recent and keeps permanent chats separate', async () => {
  const rows = ['main', 'pinned', 'supervisor', 'old', ...Array.from({ length: 8 }, (_, i) => 'plain' + i)].map(id =>
    chat(id, ['main', 'pinned', 'supervisor', 'old'].includes(id) ? ['Two', 'One'] : []));
  rows.push(chat('archived', ['One'], { archived: true }), chat('foreign', ['One'], { manager_id: 'other' }));
  const { client, actions } = await fixture(rows);
  client.conversationOrder = ['plain5', 'plain4', 'plain3', 'plain2', 'plain1', 'old'];
  const list = new SidebarGroupList();
  const history = new ScheduledChatOrigins([], []);
  const result = list.project(client, rows, history, actions, -1);
  assert.deepEqual(list.sections.map(s => s.rows.map(r => r.value.id)), [['old'], []]);
  assert.deepEqual(result.recent.map(row => row.id), client.conversationOrder.slice(0, 5));
  assert.deepEqual(result.directions.map(row => row.id), ['pinned']);
  const legacy = await fixture(rows, { conversation_tag_filters: ['Two', 'One'] });
  assert.equal(legacy.actions.editable(legacy.owner), false);
  list.project(legacy.client, rows, history, legacy.actions, -1);
  assert.deepEqual(list.sections[0].rows.map(r => r.value.id), ['old']);
});

const classicTree = { directions: [{ id: 'pinned', tasks: [{ id: 'pinned-task' }] }, { id: 'main', secretary: true, tasks: [{ id: 'main-task' }] }] };
const conversationTree = { ...classicTree, conversations: [
  { id: 'grouped', running: true, tasks: [{ id: 'group-task', agents: [{ machine_id: 'computer', session_id: 'worker' }] }] },
  { id: 'from-tree', running: true, tasks: [{ id: 'recent-task' }] }, ...classicTree.directions
] };
const idsOf = bindings => bindings.map(binding => binding.value.session);

// Only the device preference and Hub replies are synthetic; the tree refresh, decoder and shell projection are real.
async function treeView(t) {
  deviceLook.sidebarConversationTreeEnabled = false;
  const first = Array.from({ length: 5 }, (_, i) => 'plain-' + i);
  const saved = ['pinned', ...first, 'idle-tail', 'grouped', 'from-tree', 'supervisor', 'on-device', 'hidden-id'];
  const fields = { updated_at: '2026-06-01T00:00:00Z' };
  const rows = [...first.map(id => chat(id, [], fields)), chat('idle-tail', [], fields), chat('from-tree', [], { title: 'Match recent' }),
    chat('on-device', [], { state: 'working' }), chat('grouped', ['Two', 'One'], { title: 'Match group' }),
    chat('pinned', ['One'], { title: 'Match pinned' }), chat('main', ['Two']), chat('supervisor', ['Two'])];
  const f = await orderView(rows, saved), { tree, view, state, project } = f;
  const pending = [];
  state.readTree = path => { const reply = Promise.withResolvers(); pending.push({ path, ...reply }); return reply.promise; };
  const answer = async (body, optIn) => {
    assert.equal(pending.length, 1);
    const read = tree.refreshDirectionTree(), reply = pending.shift();
    assert.equal(pending.length, 0, 'refresh reuses the in-flight read');
    assert.equal(reply.path, '/api/v1/assistant/directions/tree' + (optIn ? '?conversation_homes=1' : ''));
    reply.resolve(body); await read; project();
  };
  const mode = enabled => {
    deviceLook.sidebarConversationTreeEnabled = enabled; tree.preferenceChanged(); project(); view.treeModeChanged();
  };
  t.after(() => { view.aboutToDisappear(); tree.close(); deviceLook.sidebarConversationTreeEnabled = false; });
  tree.bind(f.client); await answer(classicTree, false);
  return { ...f, first, saved, mode, answer };
}

test('flat, pending opt-in and authoritative tree modes share one grouped sidebar without losing running chats or order', async t => {
  const { view, tree, client, first, saved, project, mode, answer, state } = await treeView(t);
  const parked = view.order.slice(), groupBinding = view.sections[0].rows[0];
  const entry = (home, row) => Object.assign(new SidebarDirectionEntry(), { model: client, tree, home, row });
  const pinned = entry('pinned', view.directions[0].value), main = entry('main'), grouped = entry('conversation', groupBinding.value);
  assert.deepEqual(tree.runningConversationIds(), undefined);
  assert.deepEqual(idsOf(view.recent), first);
  assert.deepEqual(view.sections.map(s => idsOf(s.rows)), [['grouped'], []]);
  assert.deepEqual(idsOf(view.directions), ['pinned']);
  assert.equal(pinned.showsBranch, true); tree.toggle('pinned', pinned.homeId);
  assert.equal(main.showsBranch, false); assert.equal(grouped.showsBranch, false);

  mode(true);
  assert.deepEqual(tree.runningConversationIds(), new Set());
  assert.deepEqual(idsOf(view.recent), [...first, 'on-device']);
  assert.equal(grouped.node, undefined); assert.equal(pinned.node.id, 'pinned');
  await answer(conversationTree, true);
  assert.deepEqual(tree.runningConversationIds(), new Set(['grouped', 'from-tree']));
  assert.deepEqual(idsOf(view.recent), [...first, 'from-tree', 'on-device']);
  assert.deepEqual(idsOf(view.directions), ['pinned']); assert.deepEqual(view.sections.map(s => idsOf(s.rows)), [['grouped'], []]);
  assert.equal(view.sections[0].rows[0], groupBinding);
  assert.equal(main.node.tasks[0].id, 'main-task'); assert.equal(grouped.node.tasks[0].id, 'group-task');
  tree.toggle('conversation', grouped.homeId); assert.equal(tree.isExpanded('conversation', 'grouped'), true);
  assert.equal(entry('conversation', view.recent[5].value).node.tasks[0].id, 'recent-task');
  view.search = ' MATCH '; project();
  assert.deepEqual([view.directions, view.sections[0].rows, view.recent].map(part => idsOf(view.visibleRows(part))),
    [['pinned'], ['grouped'], ['from-tree']]);
  assert.deepEqual(view.order, parked); view.search = '';

  // Drag the out-of-window home over a visible row: preserve pinned, grouped, background, idle and saved-only IDs.
  view.beginRecentDrag(5); await view.moveRecent(5, 4); await view.moveRecent(5, 4);
  const ordered = saved.filter(id => id !== 'from-tree'); ordered.splice(ordered.indexOf(first[4]), 0, 'from-tree');
  assert.deepEqual(state.orderWrites, [ordered]);
  client.conversationOrder = saved.slice(); mode(false);
  assert.deepEqual(idsOf(view.recent), first); assert.equal(grouped.node, undefined);
  assert.equal(tree.isExpanded('conversation', 'grouped'), false); assert.equal(tree.isExpanded('pinned', 'pinned'), true);
  await answer(classicTree, false); assert.deepEqual(tree.runningConversationIds(), undefined); assert.deepEqual(view.order, parked);
});

test('tree refresh or mode changes fence captured row and heading menus, drag and Reset Undo without forbidding menu dismissal', async t => {
  const { view, tree, client, actions, state, target, first, mode, answer } = await treeView(t);
  for (const change of ['refresh', 'mode round-trip']) {
    if (!view.treeEnabled) mode(true); else void tree.refreshDirectionTree(true);
    await answer(conversationTree, true);
    const i = first.length, row = view.recent[i].value, held = view.orderMenuView(row);
    const heading = Object.assign(new ConversationGroupHeadingMenu(), { actions, action: view.groupAction, tag: 'One', current: view.menuGuard(actions.owner) });
    const menu = Object.assign(new ConversationGroupRowMenu(), { actions, action: view.groupAction, target: target(row), view: held });
    const reset = Object.assign(new PhoneRecentChatMenu(), { model: client, row, orderOwner: held.owner, current: held.current });
    client.conversationOrder = ['plain-0'];
    client.resetConversationOrder = async () => { const before = client.conversationOrder; client.conversationOrder = []; return before; };
    toasts.length = 0; reset.reset(); reset.aboutToDisappear?.(); await nextTurn();
    assert.equal(toasts.length, 1); assert.equal(held.current(), true); view.beginRecentDrag(i);
    if (change === 'refresh') {
      void tree.refreshDirectionTree(true); await answer(classicTree, true);
      assert.ok(!idsOf(view.recent).includes('from-tree'));
      assert.ok(idsOf(view.order).includes('from-tree'), 'global order alone cannot guard a disappeared tree row');
    } else {
      mode(false); await answer(classicTree, false); mode(true); await answer(conversationTree, true);
    }
    assert.equal(held.current(), false, change);
    await view.moveRecent(i, 0); menu.move('Two'); await heading.ungroup(); toasts[0][3](); await nextTurn();
    assert.deepEqual(state.orderWrites, [], change); assert.deepEqual(state.calls, [], change);
  }
});

test('grouped headers alone own activation, menus and visibility; branch tasks and Agents open their own targets', async t => {
  const { view, tree, page, client, mode, answer } = await treeView(t);
  mode(true); await answer(conversationTree, true);
  const binding = view.sections[0].rows[0], main = client.conversations.find(r => r.id === 'main');
  const task = new ResourceRow('group-task', 'Garden plan', 'todo'), opened = [], session = new ResourceRow('worker', 'Worker', 'session');
  session.machine = 'computer'; session.session = 'worker'; client.todos = [task]; client.sessions = [session]; client.directorySessions = [];
  Object.assign(page, { drawerAcceptsTap: () => true, spacesShown: true, sheets: { directionsSheetShown: true },
    openLinkedResource: row => opened.push(row), openPickedChat: row => opened.push(row) });
  const entry = Object.assign(new SidebarDirectionEntry(), { model: client, tree, home: 'conversation', row: binding.value,
    onTarget: row => page.openSidebarTreeTarget(row) });
  const child = entry.node.tasks[0]; entry.openTask(child.id, child.title);
  assert.equal(opened[0], task); assert.equal(page.spacesShown, false); assert.equal(page.sheets.directionsSheetShown, false);
  const agent = child.agents[0]; entry.openAgent(agent.machine_id, agent.session_id, agent.title, false);
  assert.equal(opened[1], session); page.drawerAcceptsTap = () => false; entry.openTask(child.id, child.title); assert.equal(opened.length, 2);

  let selected = binding.value;
  client.target = (row = selected) => row.key();
  Object.assign(page, { routeRow: () => selected, detailModel: client, visibilityEpoch: 0, routes: { rowVisibility: new Map() }, mainRowVisible: 0,
    peer: () => 0, wide: () => true, rail: () => false });
  for (const row of [selected, main]) row.raw = JSON.stringify({ ...row.data(), navigation_root: true });
  page.sidebarRowVisible(selected, 0.5); assert.equal(page.hideChatTitle('conversation', ''), false);
  page.sidebarRowVisible(selected, 1); assert.equal(page.hideChatTitle('conversation', ''), true);
  page.sidebarRowVisible(selected, -1); assert.equal(page.hideChatTitle('conversation', ''), false); assert.equal(page.routes.rowVisibility.size, 0);
  selected = main; page.sidebarRowVisible(main, 1); assert.equal(page.hideChatTitle('conversation', ''), false);
  page.mainRowVisible = 1; assert.equal(page.hideChatTitle('conversation', ''), true);

  const sidebar = source('components/SidebarConversationGroups.ets'), branch = source('components/SidebarDirectionEntry.ets');
  const header = sidebar.slice(sidebar.indexOf('  @Builder chatHeader('), sidebar.indexOf('  @Builder chat('));
  const item = sidebar.slice(sidebar.indexOf('  @Builder chat('), sidebar.indexOf('  private beginRecentDrag('));
  assert.match(header, /!pinned[\s\S]*\.bindContextMenu\(this\.recentChatMenu\(/);
  assert.match(item, /home: \(prefix === 'spaces\.direction\.' \|\| this\.isDirectionRow\(binding\.value\)\) \? 'pinned' : 'conversation'/);
  assert.match(item, /content: \(\) => \{ this\.chatHeader\(/);
  assert.match(item, /onHeaderVisibility:[^\n]*!this\.drawer[^\n]*visible \? ratio : -1/);
  assert.doesNotMatch(item, /\.onClick\(|\.bindContextMenu\(|\.accessibilityGroup\(/);
  assert.match(branch, /Row\(\) \{ this\.content\(\) \}[\s\S]*?\.accessibilityText\(this\.label[^\n]*\n\s*\.accessibilitySelected\(this\.selected\)\s*\.onClick\(\(\) => this\.onActivate\(\)\)/);
  assert.match(branch, /\.onVisibleAreaChange\([^\n]*onHeaderVisibility[^\n]*\n\s*\.onDisAppear\([^\n]*onHeaderVisibility\(false, 0\)\)\s*if [^\n]*\{\s*DirectionBranchContents\(/);
  assert.match(pageSource, /content: \(\) => \{ this\.wideSidebarMainLabel\(\); \}/, 'startup requires a receiver-bound builder');
  assert.doesNotMatch(pageSource, /content: this\.wideSidebarMainLabel\b/);
  assert.match(pageSource, /home: 'main', selected: this\.routes\.isMainChatSelected\(\)[\s\S]*?onHeaderVisibility:[^\n]*this\.mainRowVisible = visible \? ratio : 0/);
});

test('wide sidebar uses the ordinary conversation icon until direction icons are enabled', () => {
  const model = { sidebarConfig: JSON.stringify({ leaders: ['lead'] }) };
  const label = Object.assign(new SidebarConversationLabel(), { model, row: chat('lead'), showDirectionBadges: false });
  assert.equal(label.showsDirectionBadge, false);
  label.showDirectionBadges = true;
  assert.equal(label.showsDirectionBadge, true);
  label.row = chat('ordinary');
  assert.equal(label.showsDirectionBadge, false);
});

test('search filters directions, group and Recent rows without truncating the global order menu for Recent row five', async () => {
  const plain = Array.from({ length: 7 }, (_, i) => `plain-${i}`);
  const rows = [...plain, 'pinned', 'grouped'].map(id => chat(id, id === 'grouped' ? ['One'] : [], {
    title: ['plain-4', 'pinned', 'grouped'].includes(id) ? 'Search match' : 'Other'
  }));
  const { client, view } = await orderView(rows);
  assert.deepEqual(view.recent.map(b => b.value.session), plain.slice(0, 5));
  const full = view.order.map(b => b.value.session);
  assert.deepEqual(full, ['grouped', ...plain]);
  view.search = ' MATCH ';
  const shown = bs => view.visibleRows(bs).map(b => b.value.session);
  assert.deepEqual([shown(view.directions), shown(view.sections[0].rows), shown(view.recent)], [['pinned'], ['grouped'], ['plain-4']]);
  const row = view.recent[4].value, captured = view.orderMenuView(row);
  const menu = Object.assign(new PhoneRecentChatMenu(), { row, model: client, bindings: view.order, orderOwner: captured.owner, current: captured.current });
  assert.equal(menu.bindings[menu.orderIndex() + 1].value.session, 'plain-5');
  const calls = [];
  client.stepConversation = async (...args) => { calls.push(args); return true; };
  await stepRecentConversation(client, menu.bindings, row, 1, menu.orderOwner, menu.current);
  assert.deepEqual(calls, [['plain-4', 1, full]]);
  assert.deepEqual(view.order.map(b => b.value.session), full);
  const sidebar = source('components/SidebarConversationGroups.ets');
  for (const name of ['this.directions', 'entry.item.rows', 'this.recent']) assert.ok(sidebar.includes(`this.visibleRows(${name})`));
});

test('menu eligibility indexes a replaced roster exactly once for 1,000 and 2,000 grouped conversations', async () => {
  for (const n of [1000, 2000]) {
    const rows = Array.from({ length: n }, (_, i) => chat('row-' + i, ['One']));
    const { actions, owner, client, target } = await fixture(rows);
    const list = new SidebarGroupList();
    assert.equal(list.project(client, rows, new ScheduledChatOrigins([], []), actions, -1).recent.length, 0);
    assert.equal(list.sections[0].rows.length, n);
    let visits = 0;
    client.conversations = new Proxy(rows, { get(array, prop, receiver) {
      if (typeof prop === 'string' && /^\d+$/.test(prop)) visits++;
      return Reflect.get(array, prop, receiver);
    } });
    for (const binding of list.sections[0].rows) assert.equal(actions.chatRow(owner, target(binding.value)), binding.value);
    assert.equal(visits, n);
    for (const binding of list.sections[0].rows) assert.equal(actions.chatRow(owner, target(binding.value)), binding.value);
    assert.equal(visits, n, 'no additional roster scans on the same snapshot');
  }
});

test('a drag commits its start order once, including hidden or remotely saved rows; a bare or replayed drop cannot write', async () => {
  const rows = [chat('a'), chat('b'), chat('pinned', [], { created_at: '2026-06-01T00:00:00Z' }),
    chat('supervisor', [], { updated_at: '2026-05-01T00:00:00.123456Z' }),
    chat('grouped', ['One'], { updated_at: '2026-05-01T00:00:00.123123Z' }),
    chat('z-tie', [], { updated_at: '2026-04-01T00:00:00Z' }), chat('a-tie', [], { updated_at: '2026-04-01T00:00:00Z' }),
    chat('z-undated'), chat('a-undated'), chat('main'), chat('main', [], { machine_id: 'second' }),
    chat('archived', [], { archived: true }), chat('aside', [], { origin: ' aside ' }), chat('foreign', [], { manager: 'other' })];
  const otherGroup = chat('other-group'); otherGroup.group = 'elsewhere'; rows.push(otherGroup);
  const { view, state } = await orderView(rows, ['a', 'b', 'remote-2', 'remote-1']);
  assert.deepEqual(view.recent.slice(0, 2).map(binding => binding.value.session), ['a', 'b']);
  assert.equal(view.recent.length, 5);
  for (const id of ['pinned', 'supervisor']) assert.ok(!view.order.some(binding => binding.value.session === id));
  await view.moveRecent(0, 1);
  assert.deepEqual(state.orderWrites, []); assert.equal(state.rosterVisits, 0);
  view.beginRecentDrag(0);
  assert.equal(state.rosterVisits, rows.length, 'start visited the full live roster once');
  await view.moveRecent(0, 1); await view.moveRecent(0, 1);
  assert.deepEqual(state.orderWrites, [['b', 'a', 'pinned', 'supervisor', 'grouped', 'a-tie', 'z-tie',
    'z-undated', 'a-undated', 'main', 'remote-2', 'remote-1']]);
  assert.equal(state.rosterVisits, rows.length, 'neither drop reread the roster');
});

test('drop rejects changed owner, view, search, source, visible or hidden row identity, or saved order without a write', async () => {
  for (const [why, change, from = 0] of [
    ['generation', f => f.state.generation++], ['manager', f => { f.client.profile.manager = 'elsewhere'; }],
    ['repository', f => { f.client.repo = () => ({}); }], ['disconnect', f => { f.client.connected = false; }],
    ['unmount', f => { f.view.aboutToDisappear(); f.view.aboutToAppear(); }],
    ['selection', f => { f.view.selectedKey = 'other'; }], ['search', f => { f.view.search = 'a'; }],
    ['source', () => {}, 1], ['recent order', f => f.view.recent.reverse()],
    ['roster before re-projection', f => { f.client.conversations = [chat('new-hidden'), ...f.client.conversations]; }],
    ['hidden binding', f => { f.view.order[2] = new BoundRow('replacement', f.view.order[2].value); }],
    ['hidden ID on retained binding', f => { f.view.order[2].value = chat('different-hidden-id'); }],
    ['saved order outside the roster', f => { f.client.conversationOrder = ['elsewhere']; }]
  ]) {
    const f = await orderView(); f.view.beginRecentDrag(0);
    assert.equal(f.state.rosterVisits, f.client.conversations.length, why);
    change(f);
    const visits = f.state.rosterVisits;
    await f.view.moveRecent(from, 1);
    assert.deepEqual(f.state.orderWrites, [], why);
    assert.equal(f.state.rosterVisits, visits, why);
  }
  const f = await orderView(); f.view.search = 'filter'; f.view.beginRecentDrag(0); f.view.search = '';
  await f.view.moveRecent(0, 1);
  assert.deepEqual(f.state.orderWrites, []);
});

test('Recent Reset can finish after normal menu dismissal; Undo observes the sidebar, manager, target and post-Reset order', async () => {
  for (const outcome of ['restore', 'new-order', 'unmount', 'new-manager', 'new-generation', 'roster', 'missing-row', 'selection', 'stale-reply']) {
    toasts.length = 0;
    const { view, client, state } = await orderView();
    const row = view.recent[0].value, captured = view.orderMenuView(row);
    let menu = Object.assign(new PhoneRecentChatMenu(), { model: client, row, bindings: view.order, orderOwner: captured.owner, current: captured.current });
    const ack = Promise.withResolvers(), previous = ['b', 'a']; let resets = 0;
    client.conversationOrder = previous.slice();
    client.resetConversationOrder = async () => { resets++; client.conversationOrder = []; await ack.promise; return previous.slice(); };
    menu.reset(); menu.aboutToDisappear?.(); menu = undefined;
    assert.equal(resets, 1); assert.deepEqual(toasts, []);
    if (outcome === 'stale-reply') view.aboutToDisappear();
    ack.resolve(); await nextTurn();
    if (outcome === 'stale-reply') { assert.deepEqual(toasts, []); assert.deepEqual(state.orderWrites, []); continue; }
    assert.equal(toasts.length, 1); assert.deepEqual(toasts[0].slice(0, 3), ['success', 'conversation_order_reset_done', 'undo']);
    if (outcome === 'new-order') client.conversationOrder = ['new'];
    if (outcome === 'unmount') { view.aboutToDisappear(); view.aboutToAppear(); }
    if (outcome === 'new-manager') client.profile.manager = 'other';
    if (outcome === 'new-generation') state.generation++;
    if (outcome === 'roster') client.conversations = client.conversations.filter(item => item !== row);
    if (outcome === 'missing-row') view.order = view.order.slice(1);
    if (outcome === 'selection') view.selectedKey = 'different';
    toasts[0][3](); await nextTurn();
    assert.deepEqual(state.orderWrites, outcome === 'restore' ? [previous] : [], outcome);
    if (outcome === 'new-order') { assert.equal(toasts.at(-1)[1], 'conversation_order_undo_stale'); assert.deepEqual(client.conversationOrder, ['new']); }
  }
});

test('derived segments distinguish origins, explicit continuations and earlier server titles', async () => {
  const rows = [chat('mine'), chat('channel', [], { origin: 'channel' }), chat('inbox', [], { origin: 'inbox' }),
    chat('spawn', [], { origin: 'spawned' }), chat('ext', [], { origin: 'extension' }),
    chat('continued', [], { continued_from: 'previous' }), chat('legacy', [], { title: '旧主对话 · 2' }),
    chat('timer', [], { origin: 'task', continued_from: 'old' }), chat('supervisor')];
  const { client, actions } = await fixture(rows, { conversation_groups: [] });
  const list = new SidebarGroupList(), history = new ScheduledChatOrigins([], []);
  const ids = filter => list.project(client, rows, history, actions, filter).recent.map(r => r.id).sort();
  assert.deepEqual(ids(0), ['channel', 'mine']);
  assert.deepEqual(ids(1), ['continued', 'legacy']);
  assert.deepEqual(ids(2), ['supervisor', 'timer']);
  assert.ok(ids(-1).includes('ext'));
});

test('a chat creates its group in one scoped PUT, can leave it, and protected or ambiguous targets cannot write', async () => {
  const rows = [chat('chat/1', ['note', 'One']), chat('main'), chat('pinned'), chat('supervisor')];
  const { actions, client, snapshot, state, target } = await fixture(rows);
  assert.equal(await actions.move(snapshot(), target(rows[0]), ' New ', 'teal'), '');
  assert.equal(state.calls[0].path, '/api/v1/assistant/conversations/chat%2F1/group');
  assert.equal(state.calls[0].method, 'PUT');
  assert.deepEqual(state.calls[0].body, { group: 'New', color: 'teal', expected_conversation_groups: [one, two] });
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'New']);
  assert.equal(await actions.move(snapshot(), target(rows[0]), ''), '');
  assert.deepEqual(state.calls.at(-1).body, { group: '', expected_conversation_groups: [one, two, group('New', 'teal')] });
  assert.deepEqual(actions.tags(client.conversations[0]), ['note']);
  const held = snapshot();
  for (const row of rows.slice(1)) assert.equal(await actions.move(held, target(row), 'One'), 'request_updated');
  client.conversations = [...client.conversations, chat('chat/1', [], { machine_id: 'another' })];
  assert.equal(await actions.move(held, target(rows[0]), 'One'), 'request_updated');
  client.viewerRole = 'answer_only';
  assert.equal(snapshot(), undefined);
  assert.equal(await actions.ungroup(held, 'One'), 'request_updated');
  assert.equal(state.calls.length, 2);
});

test('the last free group slot and the ten-tag limit reject without creating a phantom group', async () => {
  const row = chat('full-chat', Array.from({ length: 10 }, (_, i) => 'n' + i));
  const { actions, owner, state, snapshot, target } = await fixture([row]);
  assert.equal(await actions.move(snapshot(), target(row), 'New', 'pink'), 'conversation_groups_tags_full');
  state.profile.conversation_groups = Array.from({ length: 20 }, (_, i) => group('g' + i));
  await actions.refresh(owner);
  assert.equal(await actions.create(snapshot(), 'overflow', 'amber'), 'conversation_groups_full');
  assert.equal(await actions.move(snapshot(), target(row), 'overflow', 'amber'), 'conversation_groups_full');
  assert.equal(state.calls.length, 0);
});

test('rename is atomic, reports duplicate and missing groups, and a malformed receipt is unknown', async () => {
  const { actions, snapshot, state, client } = await fixture();
  const held = snapshot();
  for (const [error, expected] of [
    [refusal(409, 'conflict', 'There is already a group with that name.'), 'conversation_groups_name_taken'],
    [refusal(409, 'conflict', 'conversation groups changed'), 'request_updated'],
    [refusal(409, 'conversation_groups_changed'), 'request_updated'], [refusal(409, 'conflict'), 'request_updated'],
    [refusal(404, 'not_found'), 'conversation_groups_missing'], [refusal(403, 'forbidden'), 'permission_denied'],
    [Object.assign(new Error('pending'), { resultPending: true }), 'result_unknown'],
    [Object.assign(new Error('offline'), { resultUnknown: true }), 'result_unknown']
  ]) {
    state.change = () => { throw error; };
    assert.equal(await actions.rename(held, 'One', 'Nouvelle'), expected);
    assert.equal(state.calls.at(-1).path, renamePath);
    assert.equal(state.calls.at(-1).method, 'POST');
    assert.deepEqual(state.calls.at(-1).body, { from: 'One', to: 'Nouvelle', expected_conversation_groups: [one, two] });
    assert.deepEqual(actions.groups, [one, two]);
    assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'One']);
  }
  for (const malformed of [{}, { ok: true, changed: 'yes' }, { state: 'pending', ok: true, changed: true }]) {
    state.change = () => malformed;
    assert.equal(await actions.recolor(held, 'One', 'pink'), 'result_unknown');
  }
  assert.equal(state.reads, 1);
});

test('Undo compares the exact post-Ungroup list, including empty; concurrent additions are never overwritten', async () => {
  const { actions, state, snapshot, client } = await fixture();
  assert.equal(await actions.step(snapshot(), 'Two', -1), '');
  const original = snapshot();
  assert.equal(await actions.ungroup(original, 'One'), '');
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'One']);
  assert.equal(await actions.restore(original, 'One'), '');
  assert.deepEqual(state.calls.at(-1).body, { expected_conversation_groups: [two], conversation_groups: [two, one] });
  assert.equal(await actions.ungroup(original, 'One'), '');
  state.profile.conversation_groups.push(group('Elsewhere', 'orange'));
  assert.equal(await actions.restore(original, 'One'), 'request_updated');
  assert.deepEqual(state.calls.at(-1).body, { expected_conversation_groups: [two], conversation_groups: [two, one] });
  assert.deepEqual(state.profile.conversation_groups, [two, group('Elsewhere', 'orange')]);
  assert.equal(state.reads, 1);
  assert.equal(state.refreshes, 0);
  const last = await fixture([], { conversation_groups: [one], conversation_groups_conditional: true });
  const start = last.snapshot();
  assert.equal(await last.actions.ungroup(start, 'One'), '');
  assert.equal(await last.actions.restore(start, 'One'), '');
  assert.deepEqual(last.state.calls.at(-1).body, { expected_conversation_groups: [], conversation_groups: [one] });
  assert.equal(last.state.reads, 1);
});

test('a superseded settings read cannot overwrite newer group headings or member bindings', async () => {
  const { actions, owner, state, client, view, project } = await orderView([chat('member', ['One'])]);
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  let n = 0;
  state.get = () => (++n === 1 ? first : second).promise;
  const earlier = actions.refresh(owner), later = actions.refresh(owner);
  const reply = tag => ({ manager: 'desk', conversation_groups: [group(tag)], conversation_groups_conditional: true,
    conversations: [{ machine_id: 'computer', session_id: 'member', tags: [tag] }] });
  second.resolve(reply('Newer'));
  assert.equal(await later, true);
  const landed = client.conversations;
  first.resolve(reply('Superseded'));
  assert.equal(await earlier, false); project();
  assert.equal(client.conversations, landed);
  assert.deepEqual(view.sections.map(s => [s.group.tag, idsOf(s.rows)]), [['Newer', ['member']]]);
  assert.deepEqual(state.calls, []);
});

test('pending writes serialize, preserve a newer row snapshot, and retire with their owner', async () => {
  const { actions, client, snapshot, state, target } = await fixture();
  const t = target(client.conversations[0]), ack = Promise.withResolvers(), held = snapshot();
  state.change = () => ack.promise;
  const moving = actions.move(held, t, 'Two');
  assert.deepEqual(actions.tags(client.conversations[0]), ['note', 'Two']);
  assert.equal(await actions.step(held, 'Two', -1), 'request_updated');
  client.conversations = [chat('chat/1', ['added-elsewhere', 'Two'])];
  ack.resolve({ ok: true, changed: true });
  assert.equal(await moving, '');
  assert.deepEqual(actions.tags(client.conversations[0]), ['added-elsewhere', 'Two']);
  const delayed = Promise.withResolvers();
  state.change = () => delayed.promise;
  const rename = actions.rename(snapshot(), 'One', 'New');
  state.generation++;
  actions.bind(client);
  delayed.resolve({ ok: true, changed: true });
  assert.equal(await rename, 'request_updated');
  assert.deepEqual(actions.groups, [one, two]);
  assert.equal(actions.busy, false);
});

test('editor keeps a refused draft across repeated submit and ignores a dismissed sheet’s late answer', async () => {
  const { actions, snapshot, state } = await fixture();
  const panel = new ConversationGroupEditorSheet();
  panel.actions = actions;
  panel.target = actions.editor = new GroupEditorTarget(snapshot(), 'One');
  panel.aboutToAppear();
  panel.name = 'New';
  const ack = Promise.withResolvers();
  state.change = () => ack.promise;
  const saving = panel.submit();
  await panel.submit();
  ack.reject(refusal(409, 'group_exists'));
  await saving;
  assert.equal(panel.error, 'conversation_groups_name_taken');
  assert.equal(panel.name, 'New');
  const delayed = Promise.withResolvers();
  state.change = () => delayed.promise;
  const pending = panel.submit();
  panel.aboutToDisappear();
  const replacement = actions.editor = new GroupEditorTarget(panel.target.snapshot, 'Two');
  delayed.resolve({ ok: true, changed: true });
  await pending;
  assert.equal(actions.editor, replacement);
});

test('open row/header menus, a new-group item and an open editor retain their action-start lists through a real re-projection', async () => {
  const { actions, client, view, owner, state, target } = await orderView();
  const history = new ScheduledChatOrigins([], []), list = new SidebarGroupList();
  const project = () => list.project(client, client.conversations, history, actions, -1);
  project();
  const opened = list.action, row = client.conversations[0];
  assert.notEqual(opened.groups[0], actions.groups[0]);
  const guard = view.menuGuard(owner);
  const rowMenu = Object.assign(new ConversationGroupRowMenu(), { actions, action: opened, target: target(row), view: view.orderMenuView(row) });
  const heading = Object.assign(new ConversationGroupHeadingMenu(), { actions, action: opened, tag: 'One', current: guard });
  const item = Object.assign(new NewConversationGroupItem(), { actions, action: opened, current: guard });
  heading.edit();
  const panel = Object.assign(new ConversationGroupEditorSheet(), { actions, target: actions.editor });
  panel.aboutToAppear(); panel.name = 'Edited';
  state.profile.conversation_groups = [group('Two', 'pink'), one];
  client.assistantSettingsRevision++; actions.bind(client); await nextTurn(); project();
  assert.deepEqual(list.action.groups, state.profile.conversation_groups);
  rowMenu.move('Two'); await nextTurn();
  await heading.ungroup();
  await panel.submit();
  assert.equal(panel.name, 'Edited'); assert.equal(panel.error, 'request_updated');
  item.openNew();
  assert.equal(actions.editor.snapshot, opened);
  const freshPanel = Object.assign(new ConversationGroupEditorSheet(), { actions, target: actions.editor });
  freshPanel.aboutToAppear(); freshPanel.name = 'New'; await freshPanel.submit();
  assert.equal(freshPanel.error, 'request_updated');
  assert.deepEqual(state.calls.map(c => c.path), ['/api/v1/assistant/conversations/a/group', listPath, renamePath, listPath]);
  for (const call of state.calls) assert.deepEqual(call.body.expected_conversation_groups, [one, two]);
  assert.equal(state.reads, 2); assert.deepEqual(actions.groups, state.profile.conversation_groups);
  view.aboutToDisappear();
  rowMenu.move('Two'); heading.step(1); await heading.ungroup();
  assert.equal(state.calls.length, 4, 'retired menus do not send a request');
});

test('only a confirmed recolor by this editor advances the draft used for rename', async () => {
  const { actions, snapshot, state, owner } = await fixture();
  const panel = new ConversationGroupEditorSheet();
  panel.actions = actions; panel.target = actions.editor = new GroupEditorTarget(snapshot(), 'One'); panel.aboutToAppear();
  await panel.chooseColor('teal');
  assert.deepEqual(state.calls[0].body.expected_conversation_groups, [one, two]);
  state.profile.conversation_groups.reverse(); await actions.refresh(owner);
  await panel.chooseColor('pink');
  assert.equal(panel.error, 'request_updated'); assert.equal(panel.color, 'teal');
  panel.name = 'New'; await panel.submit();
  assert.equal(panel.name, 'New'); assert.equal(panel.error, 'request_updated');
  assert.equal(state.calls.length, 3);
  for (const call of state.calls.slice(1)) assert.deepEqual(call.body.expected_conversation_groups, [group('One', 'teal'), two]);
});

test('settings events during a write are consumed once on the next bind, not by the write or by a stale read', async () => {
  const { actions, snapshot, owner, client, state } = await fixture();
  const ack = Promise.withResolvers(); state.change = () => ack.promise;
  const write = actions.recolor(snapshot(), 'One', 'teal');
  assert.equal(snapshot(), undefined);
  state.profile.conversation_groups = [two, group('One', 'teal')];
  client.assistantSettingsRevision++; actions.bind(client);
  assert.equal(await actions.refresh(owner), false); assert.equal(state.reads, 1);
  ack.resolve({ ok: true, changed: true }); assert.equal(await write, '');
  assert.equal(state.calls.length, 1); assert.equal(state.reads, 1); assert.equal(state.refreshes, 0);
  actions.bind(client); await nextTurn(); actions.bind(client); await nextTurn();
  assert.deepEqual(actions.groups, state.profile.conversation_groups); assert.equal(state.reads, 2); assert.equal(state.calls.length, 1);
});

test('the organizer preserves disabled slots while reserving capacity for every available page', () => {
  assert.deepEqual(preserveReorderedNavigationKeys(['a', 'hidden', 'b', 'hidden'], ['b', 'a', 'new']), ['b', 'hidden', 'a', 'new']);
  const stored = Array.from({ length: SIDEBAR_PAGES_MAX }, (_, i) => 'plugin' + i);
  const output = preserveReorderedNavigationKeys(stored, ['mine', 'other']);
  assert.deepEqual(output, stored.slice(0, -2).concat(['mine', 'other']));
});

test('both shell layouts mount the same sections, and all four locales include labels for the complete palette', () => {
  const shell = source('pages/Index.ets'), sidebar = source('components/SidebarConversationGroups.ets');
  assert.ok(shell.split('\n').length < 7450);
  assert.match(shell, /this\.sidebarChats\(true\)/);
  assert.match(shell, /this\.sidebarChats\(false\)/);
  assert.match(shell, /ConversationGroupEditorSheet\(\{ actions: this\.conversationGroupActions/);
  assert.match(sidebar, /Rect\(\)\.width\(2\)/);
  // UI strings include returned validation messages, not the wire capability field or server conflict code.
  const ui = shell + sidebar + source('components/ConversationGroupEditorSheet.ets');
  const used = new Set([...ui.matchAll(/'(conversation_groups_[a-z_]+)'/g)].map(match => match[1]).filter(key => !key.endsWith('_')));
  for (const match of (source('models/AllChatActions.ets') + source('core/ConversationGroups.ts')).matchAll(/(?:return |\? )'(conversation_groups_[a-z_]+)'/g)) used.add(match[1]);
  for (const color of GROUP_COLORS) used.add('conversation_groups_color_' + color);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const { string } = JSON.parse(readFileSync(new URL('../resources/' + locale + '/element/wave44a_conv_groups.json', root)));
    assert.deepEqual(new Set(string.map(entry => entry.name)), used);
    assert.ok(string.every(entry => entry.value.trim()));
  }
});

test('the unfiltered assistant GET after a 409 binds the peer-renamed member to the sidebar without another roster publication', async t => {
  const manager = 'assistant', machine = 'mac', main = 'conv-a-0001', member = 'conv-b-0002';
  const profile = tag => ({ manager, machine_id: machine, main, conversation_groups: [group(tag)], conversation_groups_conditional: true,
    conversations: [[main, 'misc'], [member, 'keep']].map(([session_id, ordinary]) =>
      ({ machine_id: machine, session_id, assistant: true, title: session_id, status: 'idle', tags: [tag, ordinary] })) });
  const before = profile('planning'), winner = profile('plans');
  const calls = [];
  let response = before;
  const repo = groupRepository(manager, { async request(path, method, body, id, _max, _timeout, headers) {
    calls.push([method, path, id, body, headers]);
    if (method === 'GET' && path === '/api/v1/assistant') return JSON.stringify(response);
    assert.equal(method, 'PUT'); assert.equal(path, listPath);
    assert.deepEqual(JSON.parse(body), { conversation_groups: [], expected_conversation_groups: before.conversation_groups });
    const detail = 'conversation groups changed';
    throw Object.assign(new HttpFailure(409, 'conflict', false, false), { rawBody: JSON.stringify({ code: 'conflict', error: detail }), userMessage: detail });
  } });
  const rows = before.conversations.map(r => chat(r.session_id, r.tags, { ...r, manager, title: 'Local title', unread: true }));
  const { client, view, project, state } = await orderView(rows, [member], {
    repo: () => repo, profile: { id: 'group', manager }, mainId: main, mainMachineId: machine
  });
  const sections = () => view.sections.map(s => [s.group.tag, idsOf(s.rows)]);
  assert.deepEqual(sections(), [['planning', [member]]]);
  const retained = view.sections[0].rows[0];
  response = winner; // The peer committed. Our heading still carries the old list.
  const menu = Object.assign(new ConversationGroupHeadingMenu(), { actions: view.actions, action: view.groupAction, tag: 'planning',
    current: view.menuGuard(view.actions.owner) });
  toasts.length = 0; await menu.ungroup();
  assert.deepEqual(toasts, [['error', 'request_updated']]);
  project(); await nextTurn(); project(); // busy cleared, then the scoped GET landed (the shell's two monitor callbacks).
  assert.deepEqual(calls.map(([method, path]) => [method, path]), [['GET', '/api/v1/assistant'], ['PUT', listPath], ['GET', '/api/v1/assistant']]);
  for (const [method, , id, body, headers] of calls) {
    assert.deepEqual(headers, { 'X-Persona-Manager': manager });
    if (method === 'GET') assert.deepEqual([id, body], ['', '']);
    else { assert.match(id, receiptId); assert.equal(repo.mutations.record(id).state, 'failed'); }
  }
  assert.equal(state.refreshes, 0);
  t.diagnostic(`after GET: sections=${JSON.stringify(sections())}, recent=${JSON.stringify(idsOf(view.recent))}, tags=${JSON.stringify(retained.value.data().tags)}`);
  assert.deepEqual(sections(), [['plans', [member]]]);
  assert.deepEqual(idsOf(view.recent), []);
  assert.equal(view.sections[0].rows[0], retained);
  assert.equal(retained.value, client.conversations[1]);
  assert.deepEqual(retained.value.data(), { ...rows[1].data(), tags: ['plans', 'keep'] });
  assert.deepEqual(client.conversations[0].data().tags, ['plans', 'misc']);
  assert.deepEqual(rows[1].data().tags, ['planning', 'keep'], 'do not mutate a previously published row');
});

test('a group reread merges only the tag facts of matching conversations not retagged since dispatch', async () => {
  const [member, newer, cleared, unlisted, otherMachine, otherManager, otherHub, removed] = [
    chat('member', ['One', 'ordinary']), chat('retagged', ['One']), chat('cleared', ['One']), chat('unlisted', ['One']),
    chat('member', ['other machine'], { machine_id: 'other' }), chat('member', ['other manager'], { manager: 'elsewhere' }),
    chat('member', ['other hub']), chat('removed', ['One'])
  ];
  otherHub.group = 'another-hub';
  otherManager.manager = 'desk'; // The broad roster stamps the selected profile; retain the wire row's manager fence too.
  const malformed = chat('malformed', ['ordinary']);
  const { actions, client, owner, state } = await fixture([member, newer, cleared, unlisted, otherMachine, otherManager, otherHub, removed, malformed]);
  const gate = Promise.withResolvers(); state.get = () => gate.promise;
  const reading = actions.refresh(owner);
  const changedTitle = chat('member', ['One', 'ordinary'], { title: 'New title', pending_interactions: 2, archived: true });
  const retagged = chat('retagged', ['newer edit']);
  const added = chat('added', ['local']);
  client.conversations = [retagged, changedTitle, otherMachine, otherManager, otherHub, cleared, unlisted, added, malformed];
  const localData = changedTitle.data();
  const reply = { manager: 'desk', machine_id: 'computer', conversation_groups: [two], conversation_groups_conditional: true,
    conversations: [{ session_id: 'member', tags: ['Two', 'ordinary'], title: 'Old title' },
      { session_id: 'member', manager: 'elsewhere', tags: ['foreign'] }, { session_id: 'malformed', tags: ['wrong', 7] },
      ...['retagged', 'removed', 'added'].map(session_id => ({ session_id, tags: ['stale'] })),
      { session_id: 'cleared' }] }; // proto.Session omits tags when the returned conversation has no tags.
  gate.resolve(reply);
  assert.equal(await reading, true);
  assert.deepEqual(client.conversations.map(r => r.session), [newer, member, otherMachine, otherManager, otherHub, cleared, unlisted, added, malformed].map(r => r.session));
  assert.deepEqual(client.conversations[1].data(), { ...localData, tags: ['Two', 'ordinary'] });
  assert.deepEqual(actions.tags(client.conversations[5]), []);
  for (const [i, row] of [[0, retagged], [2, otherMachine], [3, otherManager], [4, otherHub], [6, unlisted], [7, added], [8, malformed]])
    assert.equal(client.conversations[i], row);
  const landed = client.conversations;
  state.get = () => ({ ...reply, conversations: [reply.conversations[0]] });
  assert.equal(await actions.refresh(owner), true);
  assert.equal(client.conversations, landed, 'identical membership does not republish the roster');
});

test('a read-only manager can report tags but cannot clear an omitted or malformed field or enable edits', async () => {
  const [tagged, empty, absent, malformed] = ['tagged', 'empty', 'absent', 'malformed'].map(id => chat(id, ['keep']));
  const { actions, client, snapshot, state } = await fixture([tagged, empty, absent, malformed], {
    manager: 'desk', machine_id: 'computer', conversation_groups: [one], conversation_groups_conditional: false,
    conversations: [{ session_id: 'tagged', tags: ['One'] }, { session_id: 'empty', tags: [] },
      { session_id: 'absent' }, { session_id: 'malformed', tags: ['One', 42] }] });
  assert.deepEqual(client.conversations.map(row => actions.tags(row)), [['One'], [], ['keep'], ['keep']]);
  assert.equal(client.conversations[2], absent); assert.equal(client.conversations[3], malformed);
  assert.equal(snapshot(), undefined); assert.equal(state.calls.length, 0);
});

test('a rename or move cannot change a row whose wire owner differs from the roster stamp', async () => {
  const local = chat('local', ['One', 'keep']), foreign = chat('foreign', ['One'], { manager: 'elsewhere' });
  foreign.manager = 'desk'; // An ordinary refresh stamps the selected manager on the display row.
  const { actions, client, target, state, snapshot } = await fixture([local, foreign]);
  assert.equal(await actions.rename(snapshot(), 'One', 'First'), '');
  assert.deepEqual(actions.tags(client.conversations[0]), ['First', 'keep']);
  assert.equal(client.conversations[1], foreign);
  assert.deepEqual(actions.tags(foreign), ['One']);
  assert.equal(await actions.move(snapshot(), target(foreign), 'Two'), 'request_updated');
  assert.equal(state.calls.length, 1);
});

test('a confirmed move keeps a newer title and unread state without dropping the move', async () => {
  const { actions, client, target, state, snapshot } = await fixture();
  const ack = Promise.withResolvers(); state.change = () => ack.promise;
  const moving = actions.move(snapshot(), target(client.conversations[0]), 'Two');
  const newer = chat('chat/1', ['note', 'One'], { title: 'New title', unread: true });
  client.conversations = [newer];
  ack.resolve({ ok: true, changed: true });
  assert.equal(await moving, '');
  assert.deepEqual(client.conversations[0].readData(), { ...newer.readData(), tags: ['note', 'Two'] });
  assert.deepEqual(actions.tags(newer), ['note', 'One']);
});

test('a no-op move does not publish a predicted tag list and rereads without another write', async () => {
  const { actions, client, target, state, snapshot } = await fixture();
  const original = client.conversations[0];
  state.change = () => ({ ok: true, changed: false });
  state.profile.conversations = [{ session_id: 'chat/1', machine_id: original.machine, tags: ['Two', 'peer note'] }];
  assert.equal(await actions.move(snapshot(), target(original), 'Two'), '');
  assert.equal(client.conversations[0], original);
  actions.bind(client); await nextTurn();
  assert.deepEqual(actions.tags(client.conversations[0]), ['Two', 'peer note']);
  assert.equal(state.reads, 2); assert.equal(state.calls.length, 1);
});

test('a group reread for a retired or mismatched owner cannot publish membership', async () => {
  for (const change of ['generation', 'manager', 'repository', 'reply manager']) {
    const row = chat('member', ['One']);
    const { actions, client, owner, state } = await fixture([row]);
    const gate = Promise.withResolvers(); state.get = () => gate.promise;
    const reading = actions.refresh(owner);
    if (change === 'generation') state.generation++;
    if (change === 'manager') client.profile.manager = 'other';
    if (change === 'repository') { const repo = { ...client.repo() }; client.repo = () => repo; }
    if (change !== 'reply manager') { state.get = undefined; actions.bind(client); await nextTurn(); }
    const roster = client.conversations;
    gate.resolve({ manager: change === 'reply manager' ? 'other' : 'desk', conversation_groups: [two], conversation_groups_conditional: true,
      conversations: [{ session_id: 'member', machine_id: 'computer', tags: ['Two'] }] });
    assert.equal(await reading, false, change);
    assert.deepEqual(actions.groups, [one, two], change);
    assert.equal(client.conversations, roster, change);
    assert.deepEqual(actions.tags(row), ['One'], change);
  }
});

test('a rejected edit never retries; the next scoped bind reads authoritative settings for display only', async () => {
  const { actions, client, snapshot, state } = await fixture();
  const held = snapshot();
  state.profile.conversation_groups = [two, one, group('Added elsewhere', 'purple')];
  assert.equal(await actions.step(held, 'One', 1), 'request_updated');
  assert.equal(state.reads, 1);
  assert.deepEqual(state.calls[0].body.expected_conversation_groups, [one, two]);
  actions.bind(client);
  await nextTurn();
  assert.equal(state.reads, 2);
  assert.equal(state.calls.length, 1);
  assert.deepEqual(actions.groups, state.profile.conversation_groups);
});
