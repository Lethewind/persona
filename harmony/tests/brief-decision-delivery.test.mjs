import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash, randomUUID } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Only the Harmony kits are substituted. The feed, ledger, mutation journal,
// repository, transport policy and native request/response processing are real.
const exportsByKit = {
  '@kit.AbilityKit': ['bundleManager', 'common'], '@kit.BasicServicesKit': ['deviceInfo'],
  '@kit.LocalizationKit': ['i18n'], '@kit.PerformanceAnalysisKit': ['hilog'], '@kit.ArkData': ['relationalStore'],
  '@kit.CryptoArchitectureKit': ['cryptoFramework'], '@kit.DeviceCertificateKit': ['cert'],
  '@kit.NetworkKit': ['connection', 'socket'], '@kit.RemoteCommunicationKit': ['rcp'], '@kit.ArkTS': ['url', 'util']
};
const rcp = { Request: class { constructor(target, method, headers, body) { Object.assign(this, {target, method, headers, body}); } } };
globalThis.briefDecisionKits = { rcp, url: {URL: {parseURL: input => new URL(input)}},
  i18n: {getSystemLanguage: () => 'en-US'}, hilog: {error() {}},
  bundleManager: {BundleFlag: {GET_BUNDLE_INFO_DEFAULT: 0}, getBundleInfoForSelfSync: () => ({versionName: '1', versionCode: 1})}, deviceInfo: {},
  util: {generateRandomUUID: randomUUID, TextEncoder: class { encodeInto(text) { return new TextEncoder().encode(text); } },
    TextDecoder: {create: (encoding, options) => ({decodeToString: bytes => new TextDecoder(encoding, options).decode(bytes)})}}
};
registerHooks({
  resolve(specifier, context, next) {
    if (specifier in exportsByKit || specifier === 'libpersona_screen_video.so') return {url: 'brief-kit:' + specifier, shortCircuit: true};
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('brief-kit:')) return {format: 'module', shortCircuit: true, source:
      exportsByKit[url.slice(10)]?.map(k => `export const ${k} = globalThis.briefDecisionKits.${k};`).join('\n') || 'export default undefined;'};
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return {format: 'module', source: stripTypeScriptTypes(source, {mode: 'transform'}), shortCircuit: true};
  }
});
const {EndpointConfig, HubTransport} = await import('../entry/src/main/ets/platform/HubTransport.ets');
const {HubRepository} = await import('../entry/src/main/ets/models/HubRepository.ets');
const {AssistantFeedModel} = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const {ResourceRow} = await import('../entry/src/main/ets/models/Wire.ets');
const presentation = await import('../entry/src/main/ets/models/BriefRowActions.ets');
const round = '2026-09-02T06:13:40.123456789Z', nextRound = '2026-09-02T06:13:40.123456790Z';
const recorded = {ok: true, delivered: 'pending', still_running: {title: 'A separate run'}};
const refused = {error: 'Close the approval dialog first.', code: 'dialog_open', delivered: 'none'};
const storedBlocked = {...refused, recorded: true};
const option = 'Keep', task = 'task-a', origin = 'conversation-a', mid = 'computer-a', sid = 'run-a';
const take = {id: task, asked_at: round, title: 'Choose a format', outcome: 'decide', recommend: option};
const brief = {kind: 'brief', conversation: origin, id: 'brief-a', body: {accept: [take]}};
const copy = {...brief, id: 'brief-b'};
const todo = {id: task, origin, agents: [{machine_id: mid, session_id: sid}]};
const blockedAsk = {asked_at: round, outcome: 'decide', delivery: 'blocked', chosen: option};
// The localized manager text is the hash input, not the button caption. The node may wrap it in provenance.
const relayText = 'The user took the recommended option:\nKeep\n\nGo on with it.';
const routed = {id: 'routed-a', kind: 'routed', conversation: origin, ref: task,
  body: {machine_id: mid, session_id: sid, text: relayText, relay: 'answer', answer: option}};
function echoId({id = task, at = round, session = sid, text = relayText} = {}) {
  return `task-decision:${id}:${at}:${session}:${createHash('sha256').update(text).digest('hex')}`;
}
const echo = {id: 'line-a', seq: 7, role: 'user', kind: 'text', client_msg_id: echoId(),
  text: relayText, source: {kind: 'conversation', conversation_id: origin}};
function httpFixture(handler) {
  const calls = [];
  rcp.createSession = () => ({close() {}, async fetch(req) {
    const url = new URL(req.target);
    const call = {url, method: req.method, body: req.body ? JSON.parse(req.body) : undefined, headers: req.headers};
    calls.push(call);
    const [status, reply] = await handler(call);
    req.destination(new TextEncoder().encode(typeof reply === 'string' ? reply : JSON.stringify(reply)).buffer);
    return {statusCode: status, headers: {'content-type': 'application/json'}};
  }});
  return calls;
}
function repo(manager, hub = 'account-a') {
  const config = new EndpointConfig('https://desk.test', hub, '', '', manager);
  const map = new Map();
  return new HubRepository(config, {get: async k => map.get(k), put: async (k,v) => map.set(k,v), remove: async k => map.delete(k)});
}
for (const alias of ['todos', 'tasks']) {
  test(`${alias} accept: native transport distinguishes operation 202, manager 202 and the two 423 bodies`, async () => {
    let status = 202, reply;
    httpFixture(() => [status, reply]);
    const client = new HubTransport(new EndpointConfig('https://desk.test', 'account-a', '', '', 'work'));
    for (const suffix of ['', '?manager=work']) {
      const path = `/api/v1/${alias}/${task}/accept${suffix}`;
      const write = () => client.request(path, 'POST', JSON.stringify({asked_at: round}), 'this-operation');
      status = 202;
      for (reply of [{state: 'pending'}, {ok: true}, {...recorded, state: 'pending'}, {...recorded, recorded: false},
        {...recorded, code: 'ask_stale'}, {...recorded, error: 'not kept'}, 'not json']) {
        await assert.rejects(write(), e => e.status === 202 && e.resultPending && e.resultUnknown);
      }
      reply = recorded;
      assert.deepEqual(JSON.parse(await write()), recorded);
      status = 423;
      for (reply of [refused, storedBlocked]) await assert.rejects(write(), e =>
        e.status === 423 && !e.resultUnknown && e.userMessage === refused.error && e.fields.recorded === reply.recorded && e.fields.delivered === 'none');
    }
  });
}

async function scenario(response = [202, recorded]) {
  const state = {reply: response, todos: [todo], feed: [brief, copy], items: [], strictRead: true, partial: false, fallback: false, generation: 1};
  const repositories = new Map();
  const repository = (manager, hub) => {
    const key = JSON.stringify([manager, hub]);
    if (!repositories.has(key)) repositories.set(key, repo(manager, hub));
    return repositories.get(key);
  };
  const calls = httpFixture(async c => {
    const {url, method} = c;
    // The real Hub dual-registers the same handler at /tasks and /todos (#34278).
    if (method === 'POST' && (url.pathname === `/api/v1/todos/${task}/accept` || url.pathname === `/api/v1/tasks/${task}/accept`)) return state.reply;
    if (method === 'POST' && (url.pathname.endsWith('/asks/' + 'ask-1' + '/answer') || url.pathname.includes('/asks/'))) return state.askReply ?? [200, recorded];
    if (method !== 'GET') throw Error('unexpected write: ' + method + ' ' + url.pathname);
    if (url.pathname === '/api/v1/todos') return [200, {todos: state.todos}];
    if (url.pathname === `/api/v1/todos/${task}` || url.pathname === `/api/v1/tasks/${task}`) return [200, {todo: state.foreignTodo}];
    if (url.pathname.endsWith('/feed')) {
      const key = `${c.headers['X-Persona-Manager']} ${url.pathname}`;
      return [200, {items: state.feeds ? state.feeds.get(key) ?? [] : state.feed}];
    }
    if (url.pathname === `/api/v1/sessions/${mid}/${sid}/items`) {
      assert.equal(url.searchParams.get('limit'), '80');
      assert.equal(url.searchParams.get('strict'), '1');
      assert.equal(url.searchParams.get('lazy_images'), '1');
      if (state.readGate) await state.readGate();
      return [200, {strict_read: state.strictRead, partial: state.partial, fallback: state.fallback, items: state.items}];
    }
    throw Error('unexpected read: ' + url.pathname);
  });
  const client = {profile: {id: 'account-a', manager: 'work'}, connected: true, todos: [], managers: [],
    repo() { return repository(this.profile.manager, this.profile.id); },
    scope() { return JSON.stringify([this.profile.id, this.profile.manager]); }, connectionGeneration: () => state.generation,
    owns(g,s) { return g === state.generation && s === this.scope(); }, target(r = this.selected) { return this.scope() + '/' + r.id; },
    operationBlocked(path) { return this.repo().mutations.blocked().some(r => r.path === path); }, observeEvents: () => () => {}};
  client.viewFor = async row => ({...client, profile: {id: row.group, manager: row.manager}});
  const feed = new AssistantFeedModel();
  const open = async () => {
    const row = new ResourceRow(origin, 'Briefing', 'conversation'); row.group = client.profile.id; row.manager = client.profile.manager;
    client.selected = row; await feed.open(client, row, false); await feed.refresh();
    assert.equal(feed.error, ''); assert.equal(feed.todosReady, true);
  };
  await open();
  const act = (item = brief, row = take, action = 'accept') => feed.performBriefAction(item, 'accept', row, action, () => true);
  return {state, calls, client, feed, open, act, posts: () => calls.filter(c => c.method === 'POST'),
    outcome: (row = take) => feed.briefOutcome('accept', row), detail: () => feed.briefFailureDetail('accept', take)};
}

test('briefing copies lock at tap, keep generic Hub pending separate and never replay either 202', async () => {
  for (const [reply, outcome, accepted] of [[{state: 'pending'}, 'pending', false], [recorded, 'recorded_pending', true]]) {
    const s = await scenario([202, reply]);
    const send = s.act(); assert.equal(s.outcome(), 'busy'); assert.equal(await s.act(copy), false);
    assert.equal(await send, accepted); assert.equal(s.outcome(), outcome);
    const post = s.posts()[0]; assert.equal(post.url.searchParams.get('manager'), 'work'); assert.deepEqual(post.body, {asked_at: round});
    assert.equal(s.client.repo().mutations.record(post.headers['X-Persona-Op-Id'])?.state, accepted ? 'done' : 'pending');
    assert.equal(await s.act(copy), false); assert.equal(s.posts().length, 1);
  }
});
test('recorded 423 keeps the answer and public reason without offering another accept or complete', async () => {
  const s = await scenario([423, storedBlocked]);
  assert.equal(await s.act(), false); assert.equal(s.outcome(), 'recorded_blocked');
  assert.equal(s.detail(), refused.error); assert.equal(s.feed.briefError('accept', take), '');
  assert.equal(await s.act(copy), false); assert.equal(await s.act(copy, take, 'complete'), false); assert.equal(s.posts().length, 1);
});
test('definite, unrecorded 423 remains deliberately retryable; supervisor handoff is not Agent delivery', async () => {
  const s = await scenario([423, refused]);
  assert.equal(await s.act(), false); assert.equal(s.outcome(), ''); assert.equal(s.detail(), refused.error);
  assert.equal(s.feed.briefError('accept', take), 'brief_row_accept_failed');
  s.state.reply = [200, {ok: true, delivered: 'none', reason: 'Computer offline.'}];
  assert.equal(await s.act(copy), true); assert.equal(s.outcome(), 'recorded_supervisor'); assert.equal(s.detail(), 'Computer offline.');
  assert.equal(await s.act(), false); assert.equal(s.posts().length, 2);
});
test('refresh of an exact blocked round replaces pending, including during the acknowledgment refresh', async () => {
  for (const immediate of [false, true]) {
    const s = await scenario();
    if (immediate) s.state.todos = [{...todo, ask: blockedAsk}];
    await s.act();
    if (!immediate) {
      assert.equal(s.outcome(), 'recorded_pending');
      const newBrief = {...brief, body: {accept: [{...take, handled: true}]}};
      s.state.feed = [newBrief, copy];
      for (const notProof of [[], [todo], [{...todo, id: 'other', ask: blockedAsk}], [{...todo, manager: 'other', ask: blockedAsk}],
        [{...todo, group: 'unrelated-account', ask: blockedAsk}], [{...todo, ask: {...blockedAsk, asked_at: nextRound}}]]) {
        s.state.todos = notProof; await s.feed.refresh(); assert.equal(s.outcome(), 'recorded_pending');
      }
      s.state.todos = [{...todo, ask: blockedAsk}]; await s.feed.refresh();
    }
    assert.equal(s.outcome(), 'recorded_blocked'); assert.notEqual(s.outcome({...take, asked_at: nextRound}), 'recorded_pending');
    assert.equal(await s.act(copy), false); assert.equal(s.posts().length, 1);
  }
});
test('cold refreshed blocked or handled rounds cannot post; handled is not a sent receipt', async () => {
  for (const [todos, row, outcome] of [[[todo], {...take, handled: true}, 'already'], [[{...todo, ask: blockedAsk}], take, 'recorded_blocked']]) {
    const s = await scenario(); s.state.todos = todos; s.state.feed = [{...brief, body: {accept: [row]}}, {...copy, body: {accept: [row]}}];
    await s.feed.refresh(); assert.equal(s.outcome(row), outcome);
    assert.equal(await s.act(brief, row), false); assert.equal(s.posts().length, 0);
  }
});
test('a scoped relay plus an exact Agent echo confirms sent; absence, another round, choice, session or withdrawn input cannot', async () => {
  const s = await scenario(); await s.act();
  s.state.feed = [{...brief, body: {accept: [{...take, handled: true}]}}, copy, routed];
  for (const items of [[], ...[echoId({at: nextRound}), echoId({id: 'another'}), echoId({session: 'another'}), echoId({text: option})]
    .map(client_msg_id => [{...echo, client_msg_id}]), [{...echo, withdrawn: true}], [{...echo, role: 'assistant'}],
    [{...echo, kind: 'tool_result'}], [{...echo, source: {kind: 'conversation', conversation_id: 'other'}}]]) {
    s.state.items = items; await s.feed.refresh(); assert.equal(s.outcome(), 'recorded_pending');
  }
  s.state.items = [echo];
  for (const wrong of [{...routed, conversation: 'other'}, {...routed, manager: 'another'}, {...routed, group: 'other'},
    {...routed, ref: 'different-task'}, {...routed, body: {...routed.body, session_id: 'other'}},
    {...routed, body: {...routed.body, answer: 'Change'}}]) {
    // A new model loads the authoritative page without a previous valid routed item in its history.
    s.state.feed = [brief, copy, wrong]; await s.open(); assert.equal(s.outcome(), 'recorded_pending');
  }
  s.state.feed = [brief, copy, routed]; s.state.todos = [{...todo, agents: [{machine_id: 'another', session_id: sid}]}];
  await s.open(); assert.equal(s.outcome(), 'recorded_pending');
  s.state.todos = [todo];
  for (const [strictRead, partial, fallback] of [[false, false, false], [undefined, false, false], [true, true, false], [true, false, true]]) {
    Object.assign(s.state, {strictRead, partial, fallback});
    await s.feed.refresh(); assert.equal(s.outcome(), 'recorded_pending');
  }
  Object.assign(s.state, {strictRead: true, partial: false, fallback: false});
  await s.feed.refresh(); assert.equal(s.outcome(), 'sent');
  assert.equal(await s.act(copy), false); assert.equal(s.posts().length, 1);
});
test('a late authoritative read cannot settle a different owner, manager or reopened route', async () => {
  const s = await scenario(); await s.act(); s.state.feed = [brief, copy, routed]; s.state.items = [echo];
  let release; const gate = new Promise(resolve => {release = resolve;});
  let started; const start = new Promise(resolve => {started = resolve;}); s.state.readGate = () => {started(); return gate;};
  const refresh = s.feed.refresh();
  assert.equal(await Promise.race([start.then(() => true), refresh.then(() => false)]), true, 'an exact read was started');
  s.state.generation++; s.client.profile = {id: 'account-b', manager: 'other'}; s.state.feed = [brief, copy]; s.state.readGate = undefined;
  await s.open(); release(); await refresh; assert.equal(s.outcome(), '');
  s.state.generation++; s.client.profile = {id: 'account-a', manager: 'work'}; await s.open();
  assert.equal(s.outcome(), 'recorded_pending'); assert.equal(s.posts().length, 1);
});
test('a foreign-owned decision uses its own manager for the write and authoritative read', async () => {
  const s = await scenario(); s.state.todos = []; await s.feed.refresh();
  const target = new ResourceRow(task, 'Remote task', 'todo'); target.group = 'account-a'; target.manager = 'other'; s.client.todos = [target];
  s.state.foreignTodo = {...todo, ask: {...blockedAsk, asked_at: nextRound}};
  await s.act(); assert.equal(s.outcome(), 'recorded_pending');
  s.state.foreignTodo = {...todo, ask: blockedAsk}; await s.feed.refresh();
  assert.equal(s.outcome(), 'recorded_blocked');
  const post = s.posts()[0], reads = s.calls.filter(c => c.method === 'GET' && (c.url.pathname === `/api/v1/todos/${task}` || c.url.pathname === `/api/v1/tasks/${task}`));
  assert.ok(reads.length > 0);
  for (const call of [post, ...reads]) {
    assert.equal(call.headers['X-Persona-Manager'], 'other'); assert.equal(call.url.searchParams.get('manager'), 'other');
  }
  assert.equal(await s.act(copy), false); assert.equal(s.posts().length, 1);
});
test('a foreign task settles only from its own origin, manager and exact round, not a matching home relay', async () => {
  const s = await scenario(); s.state.todos = []; await s.feed.refresh();
  const target = new ResourceRow(task, 'Remote task', 'todo'); target.group = 'account-a'; target.manager = 'other'; s.client.todos = [target];
  const remoteOrigin = 'remote-conversation', remoteFeed = `/api/v1/assistant/conversations/${remoteOrigin}/feed`;
  const remoteRelay = {...routed, conversation: remoteOrigin};
  s.state.foreignTodo = {...todo, origin: remoteOrigin};
  s.state.feeds = new Map([[`work /api/v1/assistant/conversations/${origin}/feed`, [brief, copy, routed]],
    [`work ${remoteFeed}`, [remoteRelay]], [`other ${remoteFeed}`, []]]);
  s.state.items = [{...echo, source: {...echo.source, conversation_id: remoteOrigin}}];
  await s.act(); assert.equal(s.outcome(), 'recorded_pending');
  assert.equal(s.calls.some(c => c.url.pathname.endsWith('/items')), false);
  s.state.feeds.set(`other ${remoteFeed}`, [remoteRelay]);
  s.state.items[0].client_msg_id = echoId({at: nextRound});
  await s.feed.refresh(); assert.equal(s.outcome(), 'recorded_pending');
  s.state.items[0].client_msg_id = echo.client_msg_id;
  await s.feed.refresh(); assert.equal(s.outcome(), 'sent');
  const feeds = s.calls.filter(c => c.url.pathname === remoteFeed), pages = s.calls.filter(c => c.url.pathname.endsWith('/items'));
  assert.ok(feeds.length > 0 && pages.length > 0);
  for (const c of feeds) assert.equal(c.url.searchParams.get('manager'), 'other');
  for (const c of [...feeds, ...pages]) assert.equal(c.headers['X-Persona-Manager'], 'other');
  assert.equal(await s.act(copy), false); assert.equal(s.posts().length, 1);
});
test('the same card slot renders a new round without its old result or a stale tap', async () => {
  const s = await scenario(); await s.act();
  const next = {...take, asked_at: nextRound}, nextBrief = {...brief, body: {accept: [next]}};
  s.state.feed = [nextBrief, copy]; await s.feed.refresh();
  assert.equal(s.outcome(), 'recorded_pending'); assert.equal(s.outcome(next), '');
  assert.equal(s.feed.canBriefAction(nextBrief, 'accept', next, 'accept'), true);
  assert.equal(await s.act(brief, take), false); assert.equal(s.posts().length, 1);
  assert.equal(await s.act(nextBrief, next), true); assert.deepEqual(s.posts().map(c => c.body.asked_at), [round, nextRound]);
  s.state.todos = [{...todo, ask: {...blockedAsk, asked_at: nextRound}}]; await s.feed.refresh();
  assert.equal(s.outcome(), 'recorded_pending'); assert.equal(s.outcome(next), 'recorded_blocked');
  // ArkUI reuses ForEach children with the same key. Equal titles/details must not keep the first round's row parameter.
  const card = readFileSync(new URL('../entry/src/main/ets/components/AssistantBriefCard.ets', import.meta.url), 'utf8');
  const rows = card.slice(card.indexOf('ForEach(this.rows(section)'), card.indexOf('this.more(this.count(section)'));
  assert.match(rows, /Wire\.text\(row,\s*'asked_at'\)/, 'the briefing row key must include the exact round');
});
test('brief row renders distinct, localized feedback for operation, recording, refusal, handoff and delivery', () => {
  const expected = {pending: 'brief_row_pending', recorded_pending: 'card_action_recorded_pending', recorded_blocked: 'w42b2_recorded_refused_short',
    recorded_supervisor: 'card_action_recorded_supervisor', sent: 'chat_side_request_sent_note', recommended: 'brief_row_recommended'};
  assert.equal(typeof presentation.briefOutcomeTextKey, 'function');
  for (const [outcome, key] of Object.entries(expected)) assert.equal(presentation.briefOutcomeTextKey(outcome), key);
  const component = readFileSync(new URL('../entry/src/main/ets/components/BriefRowActions.ets', import.meta.url), 'utf8');
  assert.match(component, /tr\(briefOutcomeTextKey\(this\.outcome\)\)/);
});
