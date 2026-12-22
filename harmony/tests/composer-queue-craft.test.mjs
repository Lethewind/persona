import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const stubs = new Map([
  ['craft-stub:transport', `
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
  ['craft-stub:local-store', 'export class LocalStore {}'],
  ['craft-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { throw new Error("demo_mutation_store_must_not_be_used"); } }'],
  ['craft-stub:arkts', 'export const util = { generateRandomUUID: () => crypto.randomUUID(), TextDecoder: { create: () => ({ decodeToString: () => "" }) } };'],
  ['craft-stub:client', 'export class ClientModel {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'craft-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'craft-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'craft-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'craft-stub:arkts', shortCircuit: true };
    if (specifier === '../core/DemoRichMediaFixtures') return { url: new URL('../core/DemoRichMediaFixtures.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'craft-stub:client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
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

const { extractComposerQueue } = await import('../entry/src/main/ets/core/ComposerQueue.ts');
const { extractTurnChangesFromRaw, extractWorkStepsFromRaw } = await import('../entry/src/main/ets/core/WorkPresentation.ts');
const { projectToolTurn } = await import('../entry/src/main/ets/core/Domain.ts');
const { parseMarkdown } = await import('../entry/src/main/ets/core/Markdown.ts');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { assistantTrayRows, TrayRequest } = await import('../entry/src/main/ets/models/AssistantTrays.ets');

const read = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
const readResource = (locale) => JSON.parse(readFileSync(new URL('../entry/src/main/resources/' + locale + '/element/string.json', import.meta.url), 'utf8'));

test('extractComposerQueue aligns with Hub queued_relayed, capabilities.queue_send_now, Claude-in-pane, and malformed inputs', () => {
  // Empty / malformed inputs
  for (const bad of [undefined, null, {}, { queued: 'not-an-array' }, { queued: [null, 42, '   ', { text: '  ' }] }]) {
    assert.deepEqual(extractComposerQueue(bad), {
      items: [],
      ownCount: 0,
      relayedCount: 0,
      unconfirmedCount: 0,
      sendableOwnCount: 0,
      awaitingProjectionCount: 0,
      preview: '',
      steersQueue: false,
      editableQueue: true,
      reordersQueue: false
    });
  }

  // Real Hub wire: queued_relayed marks trailing N items as relayed; Claude in a terminal pane steersQueue
  const claudePane = extractComposerQueue({
    queued: ['  Include Mate XT 2\n  tri-fold notes  ', '', 'Double-check zh_CN strings', 'Relayed from Release room'],
    queued_relayed: 1,
    pane_id: 'herdr-pane-1',
    agent: 'claude',
    capabilities: { send: true }
  });
  assert.equal(claudePane.items.length, 3);
  assert.equal(claudePane.ownCount, 2);
  assert.equal(claudePane.relayedCount, 1);
  assert.equal(claudePane.items[0].relayed, false);
  assert.equal(claudePane.items[1].relayed, false);
  assert.equal(claudePane.items[2].relayed, true);
  assert.equal(claudePane.preview, 'Include Mate XT 2 tri-fold notes');
  assert.equal(claudePane.steersQueue, true);

  // Clamping queued_relayed > items.length and negative queued_relayed
  const allRelayed = extractComposerQueue({
    queued: ['Relayed A', 'Relayed B'],
    queued_relayed: 99,
    assistant: true,
    capabilities: { send: true }
  });
  assert.equal(allRelayed.ownCount, 0);
  assert.equal(allRelayed.relayedCount, 2);
  assert.equal(allRelayed.items.every((item) => item.relayed), true);
  assert.equal(allRelayed.steersQueue, true);

  const clampedNeg = extractComposerQueue({
    queued: ['Own A'],
    queued_relayed: -3,
    assistant: true,
    capabilities: { send: false }
  });
  assert.equal(clampedNeg.ownCount, 1);
  assert.equal(clampedNeg.relayedCount, 0);
  assert.equal(clampedNeg.steersQueue, false);

  // Codex without queue_send_now cannot steer queue; with capabilities.queue_send_now it can
  const codexDefault = extractComposerQueue({
    queued: ['Check diffs'],
    agent: 'codex',
    pane_id: 'herdr-pane-2',
    capabilities: { send: true }
  });
  assert.equal(codexDefault.steersQueue, false);

  const codexCap = extractComposerQueue({
    queued: ['Check diffs'],
    agent: 'codex',
    source_kind: 'live',
    capabilities: { send: true, queue_send_now: true }
  });
  assert.equal(codexCap.steersQueue, true);

  // Claude outside terminal (source_kind set, no queue_send_now) cannot steer queue
  const claudeDesktop = extractComposerQueue({
    queued: ['Wait'],
    agent: 'claude',
    source_kind: 'claude_desktop',
    pane_id: 'pane-1',
    capabilities: { send: true }
  });
  assert.equal(claudeDesktop.steersQueue, false);

  // Colliding fallback & duplicate explicit IDs always produce unique item IDs
  const uniqueCheck = extractComposerQueue({
    queued: [
      { id: 'idx-1', body: 'First' },
      'Second',
      { id: 'dup', text: 'Third' },
      { id: 'dup', text: 'Fourth' }
    ]
  });
  const ids = uniqueCheck.items.map((item) => item.id);
  assert.equal(new Set(ids).size, 4);
  assert.equal(ids[0], 'idx-1');
});

test('DemoRepository exposes live main counts (Needs You 1, In Progress 1), wire-aligned changelog queue, work steps, code block, interrupt, and 409 nothing_queued', async () => {
  const repo = new DemoRepository();
  const roster = repo.roster();

  // 1. demo-main status bar counts via assistantTrayRows
  const feed = await repo.call('/api/v1/assistant/conversations/demo-main/feed?paginate=1&manager=demo');
  assert.ok(Array.isArray(feed.task_cards));
  const todosResp = await repo.call('/api/v1/todos?manager=demo');
  const interactionsResp = await repo.call('/api/v1/interactions');
  const requests = interactionsResp.interactions.map((item) => {
    const inner = item.interaction || {};
    return new TrayRequest(item.machine_id, item.session_id, item.id, inner.plan || '', 0, false, false);
  });
  const trayRows = assistantTrayRows(
    todosResp.todos,
    roster.sessions,
    feed.items || [],
    feed.plans || {},
    requests,
    'demo',
    'demo',
    'demo-main',
    'demo-main',
    Date.parse('2026-11-27T09:05:00Z')
  );
  assert.equal(trayRows.filter((row) => row.bucket === 'needs').length, 1);
  assert.equal(trayRows.filter((row) => row.bucket === 'progress').length, 1);

  // 2. demo-agent-changelog real Hub wire fields & queue state
  const changelog = roster.sessions.find((row) => row.id === 'demo-agent-changelog');
  assert.ok(changelog);
  const rawChangelog = changelog.data();
  assert.equal(rawChangelog.queued_relayed, 0);
  assert.equal(rawChangelog.capabilities?.queue_send_now, true);
  const queue = extractComposerQueue(rawChangelog);
  assert.deepEqual(queue.items.map((item) => item.text), [
    'Include Mate XT 2 tri-fold notes',
    'Double-check zh_CN strings'
  ]);
  assert.equal(queue.ownCount, 2);
  assert.equal(queue.relayedCount, 0);
  assert.equal(queue.steersQueue, true);

  // 3. demo-agent-changelog transcript has work steps, changed files, and fenced TypeScript code block
  const changelogItems = repo.historyItems(changelog);
  const turn = projectToolTurn(changelogItems[0].id, changelogItems, false);
  assert.equal(turn.summaryVisible, true);
  assert.ok(turn.toolCount >= 3);
  assert.ok(turn.thoughtCount >= 1);
  const steps = extractWorkStepsFromRaw(JSON.stringify(changelogItems), false);
  assert.ok(steps.length >= 4);
  const changes = extractTurnChangesFromRaw(JSON.stringify(changelogItems));
  assert.ok(changes && changes.files.length >= 1);
  const blocks = parseMarkdown(turn.visibleAssistantText?.text || '');
  assert.ok(blocks.some((b) => b.kind === 'code' && b.language === 'typescript'));

  // 4. Interrupt transitions demo-agent-changelog to idle/interrupted with updated last_text
  await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/interrupt', 'POST', {});
  const afterInterrupt = (await repo.sessions()).find((row) => row.id === 'demo-agent-changelog');
  assert.equal(afterInterrupt.state, 'idle');
  assert.equal(afterInterrupt.data().status, 'interrupted');
  assert.equal(afterInterrupt.data().last_text, 'Interrupted in local demo.');

  // 5. Send now dequeues queued items cleanly into transcript, and empty queue returns 409 nothing_queued
  await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/queue/send-now', 'POST', {}, '', undefined, false, undefined, true);
  const afterSendNow = (await repo.sessions()).find((row) => row.id === 'demo-agent-changelog');
  assert.equal(extractComposerQueue(afterSendNow.data()).items.length, 0);
  const transcriptAfterSendNow = repo.historyItems(afterSendNow);
  assert.ok(transcriptAfterSendNow.some((item) => item.text === 'Include Mate XT 2 tri-fold notes'));
  assert.ok(transcriptAfterSendNow.some((item) => item.text === 'Double-check zh_CN strings'));
  await assert.rejects(
    repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/queue/send-now', 'POST', {}),
    { status: 409, code: 'nothing_queued' }
  );

  // 6. Posting a message also dequeues remaining queued items cleanly
  repo.seed();
  await repo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/messages', 'POST', {
    text: 'Ship the changelog draft.',
    client_msg_id: 'demo-msg-dequeue'
  });
  const afterPost = (await repo.sessions()).find((row) => row.id === 'demo-agent-changelog');
  assert.equal(extractComposerQueue(afterPost.data()).items.length, 0);
  assert.ok(repo.historyItems(afterPost).some((item) => item.text === 'Ship the changelog draft.'));
});

test('ComposerTopStrip, Conversation, MarkdownText, WorkStepsCard, and localized strings satisfy Stage 1B craft and lifecycle hygiene', () => {
  const strip = read('components/ComposerTopStrip.ets');
  const conversation = read('components/Conversation.ets');
  const markdown = read('components/MarkdownText.ets');
  const workSteps = read('components/WorkStepsCard.ets');

  assert.ok(strip.includes('@ComponentV2'));
  assert.ok(strip.includes("id('composer.queue.strip')"));
  assert.ok(strip.includes("id('composer.queue.toggle')"));
  assert.ok(strip.includes("id('composer.queue.send_now')"));
  assert.ok(strip.includes('canSendQueueNow(this.queue)'));
  assert.ok(strip.includes("id('composer.queue.list')"));
  assert.ok(strip.includes('Colors.divider'));
  assert.ok(strip.includes('Motion.state'));
  assert.ok(strip.includes('Haptics.selection()'));
  assert.ok(strip.includes("toastCenter.show(tr('copied'))"));
  assert.ok(strip.includes("tr('composer_queue_relayed')"));

  // Conversation: syncFeed active in demo, sessions+conversations lookup, target-scoped send-now busy, emptyRequest & admit & reportError
  const syncFeedMatch = conversation.match(/private syncFeed\(\): void \{[\s\S]*?\n  \}/);
  assert.ok(syncFeedMatch);
  assert.doesNotMatch(syncFeedMatch[0], /this\.model\.demo/);
  assert.ok(conversation.includes('ComposerTopStrip'));
  assert.ok(read('models/ConversationDecisionDockModel.ets').includes('extractComposerQueue'));
  assert.ok(conversation.includes('this.model.conversations'));
  assert.ok(conversation.includes('this.model.sessions'));
  const convBundle = conversation + '\n' + read('components/ConversationControllers.ets');
  assert.ok(conversation.includes('queueSendNowTarget'));
  assert.ok(convBundle.includes('/queue/send-now'));
  assert.ok(convBundle.includes('owner.reportError(error as Error)'));
  assert.ok(convBundle.includes('toastCenter.error(tr('));

  // MarkdownText: async pasteboard + disposed guard + wrappedCodeKeys cleanup/pruning
  assert.ok(markdown.includes('wrappedCodeKeys'));
  assert.ok(markdown.includes('setData('));
  assert.ok(!markdown.includes('setDataSync('));
  assert.ok(markdown.includes('this.disposed'));
  assert.ok(markdown.includes('this.wrappedCodeKeys = []'));
  assert.ok(markdown.includes("tr(this.isCodeWrapped(blockKey) ? 'code_unwrap_lines' : 'code_wrap_lines')"));
  assert.ok(markdown.includes("id('markdown.code.wrap')"));
  assert.ok(markdown.includes("id('markdown.code.copy')"));
  assert.ok(markdown.includes('Haptics.selection()'));
  assert.ok(markdown.includes("toastCenter.show(tr('copied'))"));
  assert.ok(markdown.includes("tr('copied')"));

  assert.ok(workSteps.includes('Motion.state'));
  assert.ok(workSteps.includes("id('chat.work.timeline.count')"));
  assert.ok(workSteps.includes('Haptics.selection()'));
  assert.ok(workSteps.includes("toastCenter.show(tr('copied'))"));

  const requiredKeys = [
    'composer_queued_count',
    'composer_queue_send_now',
    'composer_queue_relayed',
    'code_wrap_lines',
    'code_unwrap_lines',
    'copied'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const names = new Set(readResource(locale).string.map((entry) => entry.name));
    for (const key of requiredKeys) {
      assert.ok(names.has(key), `${locale} missing string key: ${key}`);
    }
  }
});

const quiet = '来自「Design」（不唤醒）：Pick up the draft';
const later = '来自「Review」（稍后唤醒）：Check the table';
const normal = '来自「Calendar」：After this turn';

test('only trailing kept rows carry timing, even with the same text in an owner message', () => {
  const q = extractComposerQueue({queued: [later, quiet, later, normal, 'A notice'], queued_relayed: 4});
  assert.equal(q.ownCount, 1);
  assert.equal(q.items[0].text, later);
  assert.deepEqual(q.items.map(item => item.noWake), [false, true, true, false, false]);
  assert.equal(q.items[1].sender, 'Design');
  assert.equal(q.items[2].sender, 'Review');
  assert.equal(q.items[2].text, 'Check the table');
  assert.equal(q.items[2].deferred, true);
  const nested = extractComposerQueue({queued: ['来自「Team」：' + later, '来自「  」（稍后唤醒）：Empty'], queued_relayed: 2});
  assert.equal(nested.items[0].text, later);
  assert.equal(nested.items.some(i => i.noWake), false);
  const skipped = extractComposerQueue({queued: [quiet, ' '], queued_relayed: 1});
  assert.equal(skipped.items[0].relayed, false);
});

async function relayFixture() {
  const { RelayDelivery, composerQueueRow, relayDeliveryKey } = await import('../entry/src/main/ets/models/RelayDelivery.ets');
  const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
  const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
  const calls = [], notes = [];
  const data = {session_id: 'room + 1', machine_id: 'desk', manager: 'west', assistant: true};
  const selected = ResourceRow.from(data, 'conversation');
  const row = ResourceRow.from({...data, queued: ['Owner', quiet, later, normal], queued_relayed: 3}, 'session');
  const transport = {requestWithResponse: async (...args) => { calls.push(args); return state.reply(); }};
  const repo = new HubRepository({managerId: 'west'}, undefined, () => {}, 'west', transport);
  const model = {
    selected, sessions: [row], conversations: [selected], connected: true, viewerRole: 'full', demo: false,
    profile: {manager: 'west', id: 'one'}, generation: 1, repo: () => repo, canCompose: () => true,
    hasCompactionInFlight: () => false, target: () => model.selected.id, connectionGeneration: () => model.generation,
    scope: () => model.profile.id + model.profile.manager, refresh: async () => { state.refreshes++; }
  };
  const delivery = new RelayDelivery();
  const state = {
    model, row, selected, calls, notes, delivery, refreshes: 0, visible: true,
    reply: () => ({status: 200, body: '{"queued_count":2}'}),
    source: () => composerQueueRow(model),
    key: () => relayDeliveryKey(model),
    tap: (key = state.key()) => delivery.deliver(model, key, () => state.visible, (message, count) => notes.push([message, count]))
  };
  return state;
}

test('Assistant reads the session projection and promotes only the kept relays once, with an empty POST', async () => {
  const f = await relayFixture();
  const before = f.row.raw;
  assert.equal(f.source(), f.row);
  assert.ok(f.key());
  const first = f.tap();
  assert.equal(f.delivery.busy(f.key()), true);
  await Promise.all([first, f.tap()]);
  assert.deepEqual(f.calls, [['/api/v1/assistant/conversations/room%20%2B%201/relays/deliver', 'POST']]);
  assert.deepEqual(f.notes, [['queued', 2]]);
  assert.equal(f.row.raw, before);
  assert.equal(f.delivery.busy(f.key()), false);
  f.row.raw = JSON.stringify({assistant:true, queued: [quiet, normal], queued_relayed: 1});
  assert.equal(f.key(), '');
  assert.equal(f.source(), f.row);
  await f.tap();
  assert.equal(f.calls.length, 1);
});

test('owner-only relay delivery rechecks the live role, destination, session and compaction before posting', async () => {
  for (const block of [
    f => f.model.viewerRole = 'answer_only', f => f.model.viewerRole = 'read_only',
    f => f.model.connected = false, f => f.model.demo = true, f => f.model.canCompose = () => false,
    f => f.model.hasCompactionInFlight = () => true, f => f.selected.manager = 'east',
    f => f.row.group = 'another', f => f.model.profile.manager = 'other', f => f.model.sessions = [],
    f => f.selected.raw = JSON.stringify({compaction: {state: 'running'}}),
    ...[{guest:true},{guest_kind:'shared'},{archived:true},{deleted:true},{read_only:true},{readonly:true},
      {capabilities:{send:false}},{compaction:{state:'running'}},{pane_id:'pane'},{assistant:false}].map(
      patch => f => f.row.raw = JSON.stringify({...f.row.data(), ...patch}))
  ]) {
    const f = await relayFixture(), key = f.key();
    block(f);
    assert.equal(f.key(), '', String(block));
    await f.tap(key);
    assert.deepEqual(f.calls, []);
  }
});

test('a deferred relay alone or an explicitly quiet relay can be released, while notices and owner text cannot', async () => {
  const f = await relayFixture();
  f.model.selected = f.row;
  for (const [queued, queued_relayed, eligible] of [
    [[quiet], 1, true], [[later], 1, true], [[{text:'Note', relayed:true, no_wake:true}], 1, true],
    [[normal], 1, false], [[quiet], 0, false], [['Reminder'], 1, false], [[], 0, false]
  ]) {
    f.row.raw = JSON.stringify({assistant:true, queued, queued_relayed});
    assert.equal(Boolean(f.key()), eligible);
  }
});

test('a denied, busy, unavailable or uncertain relay delivery can be retried explicitly without replay', async () => {
  for (const reply of [
    () => { throw Object.assign(new Error(), {status:403}); },
    () => { throw Object.assign(new Error(), {status:409}); },
    () => { throw Object.assign(new Error(), {status:404}); },
    () => { throw new Error('offline'); },
    () => ({status:202, body:'{"state":"pending"}'}),
    ...[undefined, null, '2', -1, 1.5, false, Number.MAX_SAFE_INTEGER + 1].map(queued_count =>
      () => ({status:200,body: JSON.stringify({queued_count})}))
  ]) {
    const f = await relayFixture(), before = f.row.raw;
    f.reply = reply;
    await f.tap();
    assert.equal(f.notes.length, 1);
    assert.ok(['failed', 'unknown', 'denied'].includes(f.notes[0][0]));
    assert.equal(f.row.raw, before);
    assert.equal(f.calls.length, 1);
    f.reply = () => ({status:200, body:'{"queued_count":0}'});
    await f.tap();
    assert.equal(f.calls.length, 2);
    assert.equal(f.notes[1][0], 'empty');
  }
});

test('a late relay reply cannot show feedback or refresh another chat, owner or generation', async () => {
  for (const change of [
    f => f.model.generation++, f => f.model.profile.manager = 'east', f => f.model.profile.id = 'another',
    f => f.selected.id = 'other', f => f.selected.session = 'other', f => f.model.viewerRole = 'read_only',
    f => f.visible = false, f => f.delivery.invalidate()
  ]) {
    const f = await relayFixture();
    let finish;
    f.reply = () => new Promise(resolve => { finish = resolve; });
    const task = f.tap();
    assert.equal(f.calls.length, 1);
    change(f);
    finish({status:200, body:'{"queued_count":1}'});
    await task;
    assert.deepEqual(f.notes, []);
    assert.equal(f.refreshes, 0);
  }
});

test('mixed queues preserve the draft and keep delivery separate from Send now, including same-text timing updates', () => {
  const strip = read('components/ComposerTopStrip.ets');
  const conversation = read('components/Conversation.ets');
  const relay = read('models/RelayDelivery.ets');
  assert.match(strip, /if \(this\.relayKey\) \{\s+this\.relayAction\(\)/);
  assert.match(strip, /this\.onDeliverRelays\(this\.relayKey\)/);
  assert.match(strip, /item\.text, item\.relayed, item\.sender, item\.noWake, item\.deferred/);
  assert.match(strip, /enabled\(!this\.busy && !this\.delivering\)/);
  const timing = strip.slice(strip.indexOf("Text(tr(item.deferred"), strip.indexOf('if (canMutateQueueIndex'));
  assert.match(timing, /relay_arrives_later/);
  assert.doesNotMatch(timing, /maxLines|TextOverflow/, 'keep both delivery conditions visible at large text sizes');
  assert.match(strip, /accessibilityText\(tr\(this\.delivering/);
  assert.match(conversation, /owner === this\.model && this\.sendCurrent\(\) && !this\.viewingHistory/);
  assert.doesNotMatch(relay, /updateDraft|\/queue|sendQueuedNow|setInterval/);
  const action = conversation.slice(conversation.indexOf('onDeliverRelays:'), conversation.indexOf('onSendNow:', conversation.indexOf('onDeliverRelays:')));
  assert.match(action, /this\.relayDelivery\.deliver/);
  assert.doesNotMatch(action, /updateDraft|sendQueuedNow|mutateQueued/);
  const expected = ['arrives_later','deliver','deliver_label','delivering','denied','empty','failed','queued','unknown','waiting']
    .map(key => 'relay_' + key);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const file = new URL('../entry/src/main/resources/' + locale + '/element/relay_delivery.json', import.meta.url);
    const entries = JSON.parse(readFileSync(file, 'utf8')).string;
    assert.deepEqual(entries.map(row => row.name).sort(), expected);
    for (const {name, value} of entries) {
      assert.ok(value.trim() && (strip + action).includes("'" + name + "'"), name);
      assert.equal(value.includes('{count}'), ['relay_queued','relay_waiting'].includes(name));
    }
  }
});

test('a second composer cannot post to the same repository while its relay request is outstanding', async () => {
  const f = await relayFixture();
  let finish;
  f.reply = () => new Promise(resolve => { finish = resolve; });
  const first = f.tap();
  await assert.rejects(f.model.repo().deliverKeptRelays(f.row.session));
  assert.equal(f.calls.length, 1);
  finish({status:200, body:'{"queued_count":2}'});
  await first;
  assert.equal(f.refreshes, 1);
  assert.equal(f.notes[0][0], 'queued');
});

test('changing chats retires captured relay taps, including the same name on a different computer', async () => {
  const f = await relayFixture();
  const original = f.key();
  f.row.machine = f.selected.machine = 'second';
  assert.ok(f.key() && f.key() !== original);
  await f.tap(original);
  assert.deepEqual(f.calls, []);
  f.selected.raw = JSON.stringify({...f.selected.data(), archived:true});
  assert.equal(f.key(), '');
  await assert.rejects(f.model.repo().deliverKeptRelays('..'));
  assert.deepEqual(f.calls, []);
});

test('returning to the same chat retires the earlier receipt but a roster refresh keeps it', async () => {
  for (const switched of [false, true]) {
    const f = await relayFixture();
    let finish;
    f.reply = () => new Promise(resolve => { finish = resolve; });
    const task = f.tap();
    if (switched) {
      f.model.selected = new f.selected.constructor('second', 'Other', 'conversation');
      f.delivery.rebind(f.model, true);
    }
    f.model.selected = f.selected.copy();
    f.delivery.rebind(f.model, true);
    finish({status:200, body:'{"queued_count":1}'});
    await task;
    assert.deepEqual(f.notes, switched ? [] : [['queued', 1]]);
  }
});

test('the delivery button stays on one line and the waiting count stays with its label at large sizes', () => {
  const strip = read('components/ComposerTopStrip.ets');
  const action = strip.slice(strip.indexOf('@Builder relayAction'), strip.indexOf('  build()'));
  assert.match(action, /\.maxLines\(1\)/);
  assert.doesNotMatch(action, /\.(?:width|height)\(\d/);
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const file = new URL('../entry/src/main/resources/' + locale + '/element/relay_delivery.json', import.meta.url);
    const copy = JSON.parse(readFileSync(file, 'utf8')).string.find(row => row.name === 'relay_waiting');
    assert.ok(!copy.value.endsWith('{count}'));
  }
});

test('DemoRepository new-segment replay preserves nextEpoch, validates machine_id, and isolates op kind', async () => {
  const repo = new DemoRepository();
  const roster = repo.roster();
  const target = roster.conversations.find((c) => c.id !== 'demo-main') || roster.conversations[0];
  assert.ok(target);
  const cid = target.session || target.id;
  const machine = target.machine || 'demo-mac';
  await repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/segments?manager=demo&machine_id=${encodeURIComponent(machine)}`, 'GET');
  await repo.call('/api/v1/assistant/segments?manager=demo', 'PUT', { enabled: true });

  // Wrong machine_id rejected with 400
  await assert.rejects(
    () => repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
      machine_id: 'wrong-machine', operation_id: 'seg-op-bad', expected_epoch: 1, carry: 'summary'
    }),
    (err) => err.status === 400 && err.code === 'invalid_machine_id'
  );

  const first = await repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
    machine_id: machine, operation_id: 'seg-op-1', expected_epoch: 1, carry: 'summary'
  });
  assert.equal(first.phase, 'active');
  assert.equal(first.epoch, 2);

  // Idempotent replay returns resulting epoch 2 (not stale expected_epoch 1)
  const replay = await repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
    machine_id: machine, operation_id: 'seg-op-1', expected_epoch: 1, carry: 'summary'
  });
  assert.equal(replay.phase, 'active');
  assert.equal(replay.epoch, 2);

  // Mismatched carry on same opId rejected with 409 operation_conflict
  await assert.rejects(
    () => repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
      machine_id: machine, operation_id: 'seg-op-1', expected_epoch: 1, carry: 'none'
    }),
    (err) => err.status === 409 && err.code === 'operation_conflict'
  );

  // Next independent segment succeeds using recovered epoch 2
  const second = await repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
    machine_id: machine, operation_id: 'seg-op-2', expected_epoch: 2, carry: 'none'
  });
  assert.equal(second.epoch, 3);

  // Stale epoch on a fresh operation ID rejected with 409
  await assert.rejects(
    () => repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
      machine_id: machine, operation_id: 'seg-op-stale', expected_epoch: 2, carry: 'summary'
    }),
    (err) => err.status === 409
  );

  // Model-switch operation ID cannot replay as a new-segment operation (op_kind isolation)
  const swOp = await repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/switch`, 'POST', {
    machine_id: machine, operation_id: 'switch-op-iso', expected_epoch: 3, launcher: 'claude-team'
  });
  assert.ok(swOp.operation_id);
  await assert.rejects(
    () => repo.call(`/api/v1/assistant/conversations/${encodeURIComponent(cid)}/new-segment`, 'POST', {
      machine_id: machine, operation_id: 'switch-op-iso', expected_epoch: 3, carry: 'summary'
    }),
    (err) => err.status === 409 && err.code === 'operation_conflict'
  );
});

test('extractComposerQueue disables queue mutations on read_only/identity_conflict/archived/deleted sessions and preserves surrogate pairs in preview', () => {
  // 1. read_only: true disables steering/editing/reordering even when capabilities.send or legacy pane flags are present
  const readOnlyLegacy = extractComposerQueue({
    queued: ['Queued note'],
    read_only: true,
    pane_id: 'pane-1',
    agent: 'claude'
  });
  assert.equal(readOnlyLegacy.steersQueue, false, 'read_only session must not steer queue');
  assert.equal(readOnlyLegacy.editableQueue, false, 'read_only session must not allow editing queue');
  assert.equal(readOnlyLegacy.reordersQueue, false, 'read_only session must not allow reordering queue');

  // 2. source_kind === identity_conflict overrides capabilities.send/queue_edit/queue_send_now (Domain.ts parity)
  const conflict = extractComposerQueue({
    queued: ['Queued note'],
    source_kind: 'identity_conflict',
    capabilities: { send: true, queue_edit: true, queue_send_now: true }
  });
  assert.equal(conflict.steersQueue, false);
  assert.equal(conflict.editableQueue, false);
  assert.equal(conflict.reordersQueue, false);

  // 3. archived and deleted sessions cannot mutate queue
  for (const flag of [{ archived: true }, { deleted: true }]) {
    const state = extractComposerQueue({
      queued: ['Queued note'],
      assistant: true,
      capabilities: { send: true, queue_edit: true, queue_send_now: true },
      ...flag
    });
    assert.equal(state.steersQueue, false);
    assert.equal(state.editableQueue, false);
    assert.equal(state.reordersQueue, false);
  }

  // 4. Explanatory read_only_reason alone (with read_only: false) must NOT disable writable sessions
  const writableWithNotice = extractComposerQueue({
    queued: ['Queued note'],
    source_kind: 'codex_app_server',
    read_only: false,
    read_only_reason: 'external_origin_notice',
    capabilities: { send: true, queue_edit: true, queue_send_now: true }
  });
  assert.equal(writableWithNotice.steersQueue, true);
  assert.equal(writableWithNotice.editableQueue, true);
  assert.equal(writableWithNotice.reordersQueue, true);

  // 5. Preview truncation must not split a UTF-16 surrogate pair at maxLength - 1 (139)
  const emojiBoundary = 'a'.repeat(138) + '😀' + 'z';
  const truncated = extractComposerQueue({ queued: [emojiBoundary] });
  assert.equal(truncated.preview.endsWith('…'), true);
  const beforeEllipsis = truncated.preview.charCodeAt(truncated.preview.length - 2);
  assert.equal(beforeEllipsis >= 0xd800 && beforeEllipsis <= 0xdbff, false, 'preview must not end with an unpaired high surrogate before ellipsis');
  assert.equal(truncated.preview, 'a'.repeat(138) + '…');
});
