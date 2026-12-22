import './support/client-model-host.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ClientConnectionController } = await import('../entry/src/main/ets/models/ClientConnectionController.ets');
const { ClientSessionStore } = await import('../entry/src/main/ets/models/ClientSessionStore.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { toAlphanumericVisionScope } = await import('../entry/src/main/ets/core/LocalRagEngine.ts');
const { encodeArchiveChatKey } = await import('../entry/src/main/ets/core/OfflineArchiveSearch.ts');
const createClient = testFixture(ClientModel, stopClientTimers);

function fixture(id = 'workspace') {
  const model = createClient();
  model.profile = new HubProfile(id, '', 'https://primary.example.com/');
  model.profile.manager = 'work';
  model.profile.hubId = id;
  model.profiles = [model.profile];
  return model;
}

function session(id, machine = 'first', data = {}) {
  const row = new ResourceRow(id, id, 'session');
  row.machine = machine;
  row.session = id;
  row.raw = JSON.stringify(data);
  return row;
}

test('Wave 99: the observable façade delegates to both real controllers', () => {
  const source = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  assert.ok(source.trimEnd().split('\n').length < 8500);
  assert.match(source, /@ObservedV2\s+export class ClientModel/);
  for (const field of ['connected', 'sessions', 'conversations', 'machines', 'managers']) {
    assert.match(source, new RegExp(`@Trace ${field}:`));
  }
  const model = fixture();
  assert.ok(model.connection instanceof ClientConnectionController);
  assert.ok(model.sessionStore instanceof ClientSessionStore);
  for (const [delegate, methods] of [
    ['connection', ['selectProfile', 'scheduleReconnect', 'background', 'foregrounded']],
    ['sessionStore', ['refresh', 'publishDirectory', 'mergeArchivedSearchRow', 'setConversationArchived']]
  ]) {
    for (const method of methods) {
      assert.match(source, new RegExp(` ${method}\\([^\\n]*?\\{\\s+(?:return )?this\\.${delegate}\\.${method}\\(`));
    }
  }
});

test('Wave 99: public event callbacks retain the owning model as their receiver', () => {
  const model = fixture();
  const received = [];
  model.setDeviceEvents(function (payload) { received.push([this, JSON.parse(payload).type]); });
  model.setCallEvents(function (type, data) { received.push([this, type, data.type]); });
  model.event(JSON.stringify({ type: 'tool_call' }));
  model.event(JSON.stringify({ type: 'urgent_call' }));
  assert.equal(received.length, 2);
  assert.equal(received[0][0], model);
  assert.equal(received[1][0], model);
  assert.equal(received[0][1], 'tool_call');
  assert.deepEqual(received[1].slice(1), ['urgent_call', 'urgent_call']);
});

test('Wave 99: a failed automatic route is deferred for the next dial without rewriting the profile', async t => {
  const model = fixture();
  const profile = model.profile;
  profile.pin = 'B'.repeat(43);
  profile.addresses = ['https://backup.example.com/'];
  model.vault = { async get() { return 'synthetic'; } };
  const attempted = [];
  globalThis.clientTestTransports = attempted;
  globalThis.clientTestRequest = async () => { throw new Error('offline'); };
  t.after(() => { delete globalThis.clientTestTransports; delete globalThis.clientTestRequest; });
  await model.selectProfile(profile, true);
  assert.equal(model.error, 'offline');
  assert.notEqual(model.reconnectTimer, -1);
  await model.selectProfile(profile, true);
  assert.deepEqual(attempted.map(config => config.baseUrl), ['https://primary.example.com/', 'https://backup.example.com/']);
  assert.equal(profile.baseUrl, 'https://primary.example.com/');
});

test('Wave 99: retry gates, backoff, and stale generation or manager callbacks', t => {
  const model = fixture();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const calls = [];
  model.selectProfile = async (profile, keep) => { calls.push([profile.id, keep]); };
  for (const [field, value] of [['foreground', false], ['hubCompat', 'appTooOld'], ['pairingRequired', true],
    ['reconnectPaused', true], ['error', 'cloudflare_access_required']]) {
    const original = model[field];
    model[field] = value;
    model.scheduleReconnect();
    assert.equal(model.reconnectTimer, -1, field);
    model[field] = original;
  }
  model.scheduleReconnect();
  model.generation++;
  t.mock.timers.tick(1000);
  assert.equal(model.reconnectTimer, -1);
  model.scheduleReconnect();
  model.profile.manager = 'other';
  t.mock.timers.tick(2000);
  assert.equal(model.reconnectTimer, -1);
  model.scheduleReconnect();
  model.scheduleReconnect();
  t.mock.timers.tick(3999);
  assert.deepEqual(calls, []);
  t.mock.timers.tick(1);
  assert.deepEqual(calls, [['workspace', true]]);
});

test('Wave 99: background keep-alive is suspended only while still in background', async () => {
  const model = fixture();
  const events = [];
  model.repository = { close() { events.push('close'); } };
  model.ssh.stop = () => events.push('stop');
  model.selectProfile = async () => { events.push('resume'); };
  await model.background(true);
  assert.equal(model.foreground, false);
  assert.deepEqual(events, []);
  model.suspendBackgroundTransport();
  assert.deepEqual(events, ['stop', 'close']);
  await model.foregrounded();
  assert.equal(model.foreground, true);
  model.suspendBackgroundTransport();
  assert.deepEqual(events, ['stop', 'close', 'resume']);
});

test('Wave 99: conversation lookup preserves first-match legacy order and replaces snapshot indexes', () => {
  const model = fixture();
  const first = session('chat'), legacy = session('chat', ''), second = session('chat', 'second');
  for (const row of [first, legacy, second]) row.kind = 'conversation';
  model.conversations = [first, legacy, second];
  assert.equal(model.revisionConversationRow(session('chat')), first);
  assert.equal(model.revisionConversationRow(session('chat', 'second')), legacy);
  assert.equal(model.revisionConversationRow(session('chat', '')), first);
  model.conversations = [second, first];
  assert.equal(model.revisionConversationRow(session('chat', 'second')), second);
  assert.equal(model.revisionConversationRow(session('chat', 'missing')), undefined);
  const row = session('chat');
  model.sessions = [row];
  const key = model.target(row);
  assert.equal(model.cachedSessionByTarget(key), row);
  const replacement = session('chat');
  model.sessions = [replacement];
  assert.equal(model.cachedSessionByTarget(key), replacement);
  model.profile.manager = 'other';
  assert.equal(model.cachedSessionByTarget(key), undefined);
  assert.equal(model.cachedSessionByTarget(model.target(row)), replacement);
});

test('Wave 99: archive search is isolated, and stale snapshots cannot retire newer optimistic edits', () => {
  const model = fixture();
  const store = model.sessionStore;
  const row = session('active'), other = session('active', 'other');
  const original = [row, other];
  model.sessions = original;
  const rawRecord = { session_id: 'archived', machine_id: 'first' };
  const hit = model.mergeArchivedSearchRow({ rawRecord, archived: true, session_id: 'archived', machine_id: 'first' });
  assert.equal(hit.data().archived, true);
  assert.equal(rawRecord.archived, undefined);
  assert.equal(model.sessions, original);
  const before = store.optimisticArchiveEpoch;
  model.setConversationArchived('first', 'active', true);
  assert.equal(model.sessions[0].data().archived, true);
  assert.equal(model.sessions[1], other);
  store.reconcileOptimisticArchiveSnapshot(before, [], []);
  assert.equal(store.applyOptimisticArchiveState([row])[0].data().archived, true);
  const confirmed = session('active', 'first', { archived: true });
  assert.equal(store.applyOptimisticArchiveState([confirmed])[0], confirmed);
  assert.equal(store.applyOptimisticArchiveState([row])[0].data().archived, true);
  store.reconcileOptimisticArchiveSnapshot(store.optimisticArchiveEpoch, [confirmed], []);
  assert.equal(store.applyOptimisticArchiveState([row])[0], row);
  model.setConversationArchived('first', 'active', true);
  store.reconcileOptimisticArchiveSnapshot(store.optimisticArchiveEpoch, [], []);
  assert.equal(store.applyOptimisticArchiveState([row])[0], row);
});

test('Wave 99: withdrawn queue summaries survive omission but not an explicit clear or machine change', () => {
  const model = fixture();
  const previous = session('chat', 'first', { withdrawn_queued_ids: ['queued'] });
  const incoming = session('chat'), other = session('chat', 'second');
  const cleared = session('chat', 'first', { withdrawn_queued_ids: [] });
  const result = model.preserveWithdrawnQueuedSummaries([previous], [incoming, other, cleared]);
  assert.deepEqual(result[0].data().withdrawn_queued_ids, ['queued']);
  assert.equal(incoming.data().withdrawn_queued_ids, undefined);
  assert.equal(result[1], other);
  assert.equal(result[2], cleared);
});

test('Wave 99: directory reconciles eligible views, projects offline copies and excludes deleted and assistant rows', () => {
  const root = fixture(), child = fixture('secondary');
  root.profiles = [root.profile, child.profile];
  root.views.set(child.scope(), child);
  child.directoryParent = root;
  root.connected = true;
  root.sessions = [session('visible'), session('gone', 'first', { deleted: true }), session('assistant', 'first', { assistant: true })];
  child.connected = false;
  child.sessions = [session('remote')];
  child.sessions[0].state = 'working';
  child.machines = [new ResourceRow('second', 'Computer', 'machine')];
  child.publishDirectory();
  assert.deepEqual(root.directorySessions.map(row => row.id), ['visible', 'remote']);
  assert.equal(root.directorySessions[1].state, 'offline');
  assert.equal(child.sessions[0].state, 'working');
  assert.equal(root.directoryMachines[0].group, child.profile.id);
  const published = root.directorySessions;
  root.publishDirectory();
  assert.equal(root.directorySessions, published);
  root.forgettingProfiles.add(child.profile.id);
  root.publishDirectory();
  assert.deepEqual(root.directorySessions.map(row => row.id), ['visible']);
  assert.deepEqual(root.directoryMachines, []);
});

// Keep the production refresh, reconciliation, snapshot worker and navigation paths.
function directoryFixture() {
  const model = fixture();
  const wire = { sessions: [], conversations: [], navigation: [], failures: [] };
  const repo = {
    async sessions() { return wire.sessions; },
    async machines() { return []; },
    async call(path, method = 'GET', body) {
      if (path === '/api/v1/assistant') return { conversations: wire.conversations };
      if (path === '/api/v1/navigation') wire.navigation.push({ method, body });
      return {};
    }
  };
  model.connected = true;
  model.repository = repo;
  model.features = ['sessions_list'];
  model.failure = error => wire.failures.push(error.message);
  model.refreshPhoneList = async () => {};
  model.readInteractionSnapshot = async () => [];
  model.refreshAgentsDisplay = model.refreshTurnChangesSettings = model.refreshTodayTokens = async () => {};
  return { model, repo, wire };
}

test('Wave 99 R2: switching owners during snapshot storage or chat loading stops refresh follow-ups', async () => {
  for (const boundary of ['snapshot', 'chat']) {
    const { model, wire } = directoryFixture();
    const entered = Promise.withResolvers(), resume = Promise.withResolvers();
    const calls = [];
    model.chatVisible = true;
    model.selected = session('chat');
    wire.sessions = [model.selected];
    model.local.put = async key => {
      if (boundary === 'snapshot' && key.startsWith('snapshot:')) {
        entered.resolve();
        await resume.promise;
      }
    };
    model.loadChat = async () => {
      calls.push('chat');
      if (boundary === 'chat') {
        entered.resolve();
        await resume.promise;
      }
    };
    model.refreshPhoneList = async kind => calls.push(kind);
    const refresh = model.refresh();
    await Promise.race([entered.promise, refresh.then(() => assert.fail(`missed ${boundary}`))]);
    if (boundary === 'snapshot') model.profile.manager = 'other';
    else model.repository = { async call() { return {}; } };
    model.connected = false;
    await model.saveNavigationPatch({ start: 'inbox' });
    model.connected = true;
    resume.resolve();
    await refresh;
    assert.deepEqual(wire.failures, []);
    assert.deepEqual(calls, boundary === 'chat' ? ['chat'] : []);
    assert.deepEqual(wire.navigation, []);
    assert.equal(model.navPendingUpload, true);
  }
});

test('Wave 99 R2: stale navigation owners cannot even construct a pending PUT', async () => {
  const { model, repo, wire } = directoryFixture();
  model.connected = false;
  await model.saveNavigationPatch({ start: 'inbox' });
  model.connected = true;
  const generation = model.connectionGeneration(), scope = model.scope();
  model.sidebarPagesConfig = () => assert.fail('read another owner’s settings');
  await model.refreshNavigation(repo, generation - 1, scope);
  await model.refreshNavigation(repo, generation, 'other');
  model.repository = {};
  await model.refreshNavigation(repo, generation, scope);
  assert.deepEqual(wire.navigation, []);
  assert.equal(model.navPendingUpload, true);
});

test('Wave 99 R2: local hits and citations retain their producer scope across lookup and fallback', () => {
  const model = fixture();
  const chat = session('chat');
  model.sessions = [chat];
  const scope = model.archiveScope(), chatKey = encodeArchiveChatKey('session', 'first', 'chat');
  const archive = { scope, kind: 'message', chatKey, title: 'Result' };
  const citation = { scope, kind: 'message', targetKey: chatKey, excerpt: 'Excerpt' };
  const visual = { scope: toAlphanumericVisionScope(model.profile.id, model.profile.manager), sessionId: 'chat', machineId: 'first' };
  const knowledge = { scope, kind: 'knowledge', refId: 'note', title: 'Note' };
  assert.equal(model.rowFromArchiveHit(archive), chat);
  assert.equal(model.rowFromRagCitation(citation), chat);
  assert.equal(model.rowFromVisualHit(visual), chat);
  assert.equal(model.rowFromVisualHit({ sessionId: 'chat' }), chat);
  assert.equal(model.rowFromVisualHit({ sessionId: 'chat', payload: { scope: visual.scope } }), chat);
  assert.equal(model.rowFromVisualHit({ ...visual, payload: { scope: 'other' } }), undefined);
  assert.equal(model.rowFromArchiveHit({ ...archive, scope: model.archiveStore.scopeFor('workspace', 'work', 1) }), undefined);
  model.profile.manager = 'other';
  model.knowledge = [new ResourceRow('note', 'Other note', 'knowledge')];
  for (const existing of [true, false]) {
    if (!existing) { model.sessions = []; model.knowledge = []; }
    assert.equal(model.rowFromArchiveHit(knowledge), undefined);
    assert.equal(model.rowFromArchiveHit(archive), undefined);
    assert.equal(model.rowFromRagCitation(citation), undefined);
    assert.equal(model.rowFromVisualHit(visual), undefined);
  }
});

test('Wave 99 R2: status coalesces only within one generation, scope and repository', async () => {
  const model = fixture(), machine = new ResourceRow('first', 'Computer', 'machine');
  const requests = [];
  const call = () => {
    const pending = Promise.withResolvers();
    requests.push(pending);
    return pending.promise;
  };
  model.connected = true;
  model.repository = { call };
  const first = model.prefetchComputerStatus(machine), duplicate = model.prefetchComputerStatus(machine);
  assert.equal(requests.length, 1);
  model.profile.manager = 'other';
  const second = model.prefetchComputerStatus(machine);
  model.generation++;
  const third = model.prefetchComputerStatus(machine);
  model.repository = { call };
  const current = model.prefetchComputerStatus(machine);
  assert.equal(requests.length, 4);
  requests[3].resolve({ owner: 'current' });
  assert.deepEqual(await current, { owner: 'current' });
  for (const pending of requests.slice(0, 3)) pending.resolve({ owner: 'stale' });
  assert.deepEqual(await Promise.all([first, duplicate, second, third]), Array(4).fill(undefined));
  assert.deepEqual(model.cachedComputerStatus(machine), { owner: 'current' });
});

test('Wave 99 R2: neither half of a split archive acknowledgement retires the overlay', async () => {
  const { model, wire } = directoryFixture();
  const refresh = async (conversationArchived, sessionArchived) => {
    wire.conversations = [{ id: 'chat', machine_id: 'first', archived: conversationArchived }];
    wire.sessions = [session('chat', 'first', { archived: sessionArchived })];
    await model.refresh();
    assert.deepEqual(wire.failures, []);
    return [model.conversations[0].data().archived, model.sessions[0].data().archived];
  };
  for (const archived of [true, false]) {
    model.setConversationArchived('first', 'chat', archived);
    assert.deepEqual(await refresh(archived, !archived), [archived, archived]);
    assert.deepEqual(await refresh(!archived, archived), [archived, archived]);
    assert.deepEqual(await refresh(!archived, !archived), [archived, archived]);
    assert.deepEqual(await refresh(archived, archived), [archived, archived]);
    assert.deepEqual(await refresh(!archived, !archived), [!archived, !archived]);
  }
});

test('Wave 99 R2: a deletion fences early and final publications until a post-delete read confirms absence', async () => {
  const { model, repo, wire } = directoryFixture();
  const assistant = Promise.withResolvers(), sessions = Promise.withResolvers();
  const chat = { id: 'chat', session_id: 'backing', machine_id: 'first' };
  const backing = session('backing', 'first', { assistant: true });
  const agent = session('backing', 'other');
  const call = repo.call, list = repo.sessions;
  repo.call = async path => path === '/api/v1/assistant' ? assistant.promise : {};
  repo.sessions = () => sessions.promise;
  const refresh = model.refresh();
  model.sessionStore.removeConversation('chat');
  assistant.resolve({ conversations: [chat, { id: 'live' }] });
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(model.conversations.map(row => row.id), ['live']);
  sessions.resolve([backing, agent]);
  await refresh;
  assert.deepEqual(model.conversations.map(row => row.id), ['live']);
  assert.deepEqual(model.sessions.map(row => row.machine), ['other']);
  repo.call = call;
  repo.sessions = list;
  wire.sessions = [backing];
  await model.refresh();
  assert.deepEqual(model.sessions, []);
  wire.sessions = [];
  wire.conversations = [chat];
  await model.refresh();
  assert.deepEqual(model.conversations, []);
  wire.conversations = [];
  await model.refresh();
  wire.conversations = [chat];
  wire.sessions = [backing];
  await model.refresh();
  assert.equal(model.conversations[0].id, 'chat');
  assert.equal(model.sessions[0].id, 'backing');
  assert.deepEqual(wire.failures, []);
});

test('Wave 99 R2: an older empty read cannot confirm deletion, and another manager can reuse the ID', async () => {
  const { model, wire } = directoryFixture();
  const refresh = model.refresh();
  model.sessionStore.removeConversation('chat');
  await refresh;
  wire.conversations = [{ id: 'chat' }];
  await model.refresh();
  assert.deepEqual(model.conversations, []);
  model.profile.manager = 'other';
  await model.refresh();
  assert.equal(model.conversations[0].id, 'chat');
  assert.deepEqual(wire.failures, []);
});

test('Wave 99 R2: late detail merges current withdrawals and archive intent into all published rows', async () => {
  const { model, repo } = directoryFixture();
  const pending = Promise.withResolvers();
  repo.call = () => pending.promise;
  model.selected = session('chat');
  model.sessions = [model.selected];
  const detail = model.refreshSessionDetail();
  model.sessions = [session('chat', 'first', { withdrawn_queued_ids: ['new'] })];
  model.setConversationArchived('first', 'chat', true);
  pending.resolve({ session: { title: 'Updated', archived: false } });
  assert.equal(await detail, true);
  for (const row of [model.sessions[0], model.selected, model.directorySessions[0]]) {
    assert.equal(row.title, 'Updated');
    assert.equal(row.data().archived, true);
    assert.deepEqual(row.data().withdrawn_queued_ids, ['new']);
  }
  repo.call = async () => ({ session: { withdrawn_queued_ids: [] } });
  assert.equal(await model.refreshSessionDetail(), true);
  assert.deepEqual(model.selected.data().withdrawn_queued_ids, []);
  assert.equal(model.selected.data().archived, true);
});

test('Wave 99 R2: a delayed detail cannot undo an archive already confirmed by both lists', async () => {
  const { model, repo, wire } = directoryFixture();
  const pending = Promise.withResolvers(), call = repo.call;
  repo.call = (path, ...args) => path === '/api/v1/sessions/first/chat' ? pending.promise : call(path, ...args);
  model.selected = session('chat');
  model.sessions = [model.selected];
  const detail = model.refreshSessionDetail();
  model.setConversationArchived('first', 'chat', true);
  wire.sessions = [session('chat', 'first', { archived: true })];
  wire.conversations = [{ id: 'chat', machine_id: 'first', archived: true }];
  await model.refresh();
  assert.deepEqual(wire.failures, []);
  pending.resolve({ session: { title: 'Late detail', archived: false } });
  assert.equal(await detail, true);
  for (const row of [model.sessions[0], model.selected, model.directorySessions[0]]) {
    assert.equal(row.title, 'Late detail');
    assert.equal(row.data().archived, true);
  }
});

test('Wave 99 R2: an obsolete pending PUT cannot clear or overwrite a more recent offline edit', async () => {
  const { model, repo, wire } = directoryFixture();
  const pending = Promise.withResolvers(), call = repo.call;
  model.connected = false;
  await model.saveNavigationPatch({ start: 'inbox' });
  model.connected = true;
  repo.call = () => pending.promise;
  const upload = model.refreshNavigation(repo, model.connectionGeneration(), model.scope());
  model.connected = false;
  await model.saveNavigationPatch({ start: '' });
  model.connected = true;
  pending.resolve({ start: 'inbox' });
  await upload;
  assert.equal(model.startPageKey, '');
  assert.equal(model.navPendingUpload, true);
  repo.call = call;
  await model.refreshNavigation(repo, model.connectionGeneration(), model.scope());
  assert.deepEqual(wire.navigation, [{ method: 'PUT', body: { start: '' } }]);
  assert.equal(model.navPendingUpload, false);
});

test('Wave 99 R2: stale navigation failures cannot mark the next edit read-only or stop its upload', async () => {
  const { HttpFailure } = await import('client-boundary:../platform/HubTransport');
  for (const status of [403, 404]) {
    const { model, repo } = directoryFixture();
    const pending = Promise.withResolvers();
    model.connected = false;
    await model.saveNavigationPatch({ start: 'inbox' });
    model.connected = true;
    let admit;
    repo.call = (path, method, body, operation, current) => {
      assert.equal(method, 'PUT');
      admit = current;
      return pending.promise;
    };
    const upload = model.refreshNavigation(repo, model.connectionGeneration(), model.scope());
    assert.equal(admit(), true);
    model.connected = false;
    await model.saveNavigationPatch({ start: 'home' });
    model.connected = true;
    assert.equal(admit(), false);
    pending.reject(new HttpFailure(status));
    await upload;
    assert.equal(model.navPendingUpload, true);
    assert.equal(model.navigationSyncStatus, 'error');
    assert.equal(model.startPageKey, 'home');
  }
});

test('Wave 99 R2: hello retries failed paged hydration even when a cached list is ready', async () => {
  const { model, repo, wire } = directoryFixture();
  model.sessionsReady = true;
  model.sessions = [session('cached')];
  const reads = [];
  repo.sessions = async paged => {
    reads.push(paged);
    if (reads.length === 1) throw new Error('incomplete_sessions');
    return [session('fresh')];
  };
  const hello = () => model.hydrateSessionListAfterHello(model.connectionGeneration(), model.scope());
  await hello();
  assert.deepEqual(wire.failures, ['incomplete_sessions']);
  assert.equal(model.sessions[0].id, 'cached');
  await Promise.all([hello(), hello()]);
  assert.equal(model.sessions[0].id, 'fresh');
  await hello();
  assert.deepEqual(reads, [true, true]);
});

test('Wave 99 R3: stale computer-status rejection resolves undefined while current rejection propagates', async () => {
  const { model, repo } = directoryFixture();
  const machine = ResourceRow.from({ id: 'm1', name: 'Studio', online: true }, 'machine');
  const first = Promise.withResolvers();
  repo.call = () => first.promise;
  const stale = model.prefetchComputerStatus(machine, true);
  model.profile.manager = 'other';
  first.reject(new Error('network_reset'));
  assert.equal(await stale, undefined);

  const second = Promise.withResolvers();
  repo.call = () => second.promise;
  const current = model.prefetchComputerStatus(machine, true);
  second.reject(new Error('still_current'));
  await assert.rejects(current, /still_current/);
});

test('Wave 99 R3: absence or missing assistant list never retires an optimistic unarchive', async () => {
  const { model, repo, wire } = directoryFixture();
  model.setConversationArchived('first', 'chat', false);
  // Missing assistant conversations array skips retirement even if session is absent.
  const call = repo.call;
  repo.call = async (path, ...args) => path === '/api/v1/assistant' ? {} : call(path, ...args);
  wire.sessions = [];
  await model.refresh();
  repo.call = call;
  // Empty active rosters also cannot confirm an unarchive.
  wire.sessions = [];
  wire.conversations = [];
  await model.refresh();
  // A later stale row with archived: true must still be overridden to false.
  wire.sessions = [session('chat', 'first', { archived: true })];
  wire.conversations = [{ id: 'chat', machine_id: 'first', archived: true }];
  await model.refresh();
  assert.equal(model.sessions[0].data().archived, false);
  assert.equal(model.conversations[0].data().archived, false);
  // Once a live row confirms archived: false across both lists, the overlay retires.
  wire.sessions = [session('chat', 'first', { archived: false })];
  wire.conversations = [{ id: 'chat', machine_id: 'first', archived: false }];
  await model.refresh();
  wire.sessions = [session('chat', 'first', { archived: true })];
  wire.conversations = [{ id: 'chat', machine_id: 'first', archived: true }];
  await model.refresh();
  assert.equal(model.sessions[0].data().archived, true);
});

test('Wave 99 R3: stale detail with empty withdrawn_queued_ids cannot erase a withdrawal made during the GET', async () => {
  const { model, repo } = directoryFixture();
  const pending = Promise.withResolvers();
  repo.call = () => pending.promise;
  model.selected = session('chat');
  model.sessions = [model.selected];
  const detail = model.refreshSessionDetail();
  model.sessions = [session('chat', 'first', { withdrawn_queued_ids: ['q'] })];
  pending.resolve({ session: { title: 'Stale', withdrawn_queued_ids: [] } });
  assert.equal(await detail, true);
  for (const row of [model.sessions[0], model.selected, model.directorySessions[0]]) {
    assert.deepEqual(row.data().withdrawn_queued_ids, ['q']);
  }
});
