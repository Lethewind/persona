import './support/client-model-host.mjs';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { stopClientTimers } from './support/test-resources.mjs';
import { NetworkLinkTelemetryTracker, scrubTelemetryPayload } from '../entry/src/main/ets/core/NetworkTelemetry.ts';
import { ReconnectEpochFence } from '../entry/src/main/ets/core/ReconnectEpochFence.ts';
import { historyRetryMs, MAX_AUTO_EARLIER_FILLS, TranscriptPaginationGuard } from '../entry/src/main/ets/core/TranscriptPaginationGuard.ts';
import * as reading from '../entry/src/main/ets/core/ConversationReading.ts';

// Keep the real frame parser, HTTP text boundary, telemetry bridge and connection
// controller. Only the device kits and actual dial are substituted.
registerHooks({
  resolve(specifier, context, next) {
    if (/\/(HubTransport|HarmonyNetworkTelemetry)\.ets$/.test(context.parentURL)) {
      if (specifier.startsWith('@kit.') || specifier === './NativeScreenVideo') return { url: 'wave109:kit', shortCircuit: true };
      return resolveArkTSImport(specifier, context.parentURL);
    }
    if (specifier === '../platform/HubTransport' && /\/(ClientConnectionController|HubRepository)\.ets$/.test(context.parentURL)) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url !== 'wave109:kit') return next(url, context);
    return { format: 'module', shortCircuit: true, source: `
      export const hilog={error(){}}, bundleManager={}, deviceInfo={}, i18n={getSystemLanguage:()=> 'en'},
        cert={}, cryptoFramework={}, connection={}, socket={}, rcp={}, NativeScreenVideo={};
      export const url={URL:{parseURL:s=>new URL(s)}};
      export const util={TextEncoder:class {encodeInto(s){return new TextEncoder().encode(s)}},
        TextDecoder:{create:()=>({decodeToString:b=>new TextDecoder().decode(b)})}};` };
  }
});
const { HubTransport, EndpointConfig } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { HarmonyNetworkTelemetry } = await import('../entry/src/main/ets/platform/HarmonyNetworkTelemetry.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile } = await import('../entry/src/main/ets/models/Wire.ets');

function socket(t) {
  const client = new HubTransport(new EndpointConfig('https://private.test/', 'fixture', 'private-secret', ''));
  client.clientMetadata = () => ({});
  client.connectSecure = async () => {};
  client.send = () => true;
  client.enqueueFrame = async () => {};
  t.after(() => client.close());
  return client;
}
function collect(t) {
  const bridge = new HarmonyNetworkTelemetry();
  bridge.attachTransportObservers();
  t.after(() => { bridge.dispose(); HubTransport.setDemoModeSource(() => false); });
  return bridge;
}
async function admitted(t, key = 8) {
  const client = socket(t);
  await client.connect(() => {}, undefined, undefined, key);
  assert.equal(client.hello([]), true);
  return client;
}
const settle = () => new Promise(resolve => setImmediate(resolve));

test('a real 1001 frame is a restart; a background OS error is not a close frame', async t => {
  const bridge = collect(t);
  const first = await admitted(t);
  first.processControl(8, Uint8Array.of(3, 233, ...Buffer.from('Bearer private-secret 192.0.2.10')));
  await settle();
  const retained = await admitted(t);
  bridge.onBackground();
  retained.failSocket(Object.assign(Error('private.test'), { code: 57 }));
  bridge.onForeground();
  await admitted(t);
  const snapshot = bridge.exportDiagnostics();
  const [restart, lost] = snapshot.transactions;
  assert.equal(snapshot.transactions.length, 2);
  assert.equal(restart.name, 'ws.drop');
  assert.equal(restart.attributes.close_code, 1001);
  assert.equal(restart.attributes.cause, 'restart');
  assert.equal(restart.attributes.app_state, 'foreground');
  assert.ok(!('error_code' in restart.attributes));
  assert.equal(lost.attributes.error_code, 57);
  assert.ok(!('close_code' in lost.attributes));
  assert.equal(lost.attributes.cause, 'other');
  assert.equal(lost.attributes.app_state, 'background');
  assert.doesNotMatch(JSON.stringify(snapshot), /private|Bearer|192\.0\.2|fixture|locale|culture/);
});

for (const reason of ['route', 'stalled', 'config']) test(`${reason}: only replacement hello ends the switch, even across failed dials`, async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 100 });
  const bridge = collect(t), old = await admitted(t);
  old.beginReplacement(reason);
  old.close();
  old.failSocket(Error('late'));
  t.mock.timers.tick(10);
  bridge.link.pathChanged({ online: false, bearer: 'none', expensive: false });
  const failed = socket(t);
  await failed.connect(() => {}, undefined, undefined, 8);
  failed.failSocket(Error('dial'));
  t.mock.timers.tick(40);
  bridge.link.pathChanged({ online: true, bearer: 'wifi', expensive: false });
  const next = socket(t);
  await next.connect(() => {}, undefined, undefined, 8);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => tx.name), ['net.offline']);
  t.mock.timers.tick(10);
  next.hello([]); next.hello([]);
  assert.deepEqual(bridge.exportDiagnostics().transactions.slice(1), [{ name: 'ws.switch', op: 'network.reroute',
    startMs: 100, endMs: 160, attributes: { reason, down_ms: 60, offline_ms: 40 } }]);
});

test('an empty peer Close in the background records one drop without a status code', async t => {
  const bridge = collect(t), client = await admitted(t);
  bridge.onBackground();
  client.processControl(8, new Uint8Array());
  await settle();
  bridge.onForeground();
  await admitted(t);
  const transactions = bridge.exportDiagnostics().transactions;
  assert.equal(transactions.length, 1);
  const [drop] = transactions;
  assert.equal(drop.name, 'ws.drop');
  assert.equal(drop.attributes.app_state, 'background');
  assert.equal(drop.attributes.cause, 'other');
  assert.ok(!('close_code' in drop.attributes) && !('error_code' in drop.attributes));
});

test('background callbacks without a peer Close or numeric code are ignored', async t => {
  const bridge = collect(t), first = await admitted(t), second = await admitted(t, 9);
  const ends = [];
  HubTransport.setSocketLifecycleObserver((event, restart, key, end) => {
    if (event === 'drop') ends.push(end);
    bridge.socketObserver(event, restart, key, end);
  }, true);
  t.after(() => HubTransport.setSocketLifecycleObserver(undefined));
  bridge.onBackground();
  first.processControl(8, Uint8Array.of(3)); // Invalid one-byte payload is not a peer Close.
  second.failSocket(Error('no_code'));
  await settle();
  assert.deepEqual(ends, [undefined, undefined]);
  bridge.socketObserver('drop', false, 8, { closeCode: undefined, peerClosed: false });
  bridge.socketObserver('drop', false, 9, { errorCode: undefined });
  bridge.onForeground();
  await admitted(t); await admitted(t, 9);
  assert.deepEqual(bridge.exportDiagnostics().transactions, []);
});

test('the native fixture re-probes occupied ports only, with a bounded retry count', async () => {
  const native = readFileSync(new URL('../entry/src/ohosTest/ets/test/NativeTransport.test.ets', import.meta.url), 'utf8');
  const helper = native.match(/^async function startLoopbackServer\([\s\S]+?^\}/m)[0];
  const started = [], closed = [], listenErrors = [];
  const start = new Function('socket', stripTypeScriptTypes(helper) + '\nreturn startLoopbackServer;')({
    constructTCPSocketServerInstance() {
      const port = 41000 + closed.length;
      return { async listen(address) {
        assert.equal(address.port, 0);
        if (listenErrors.length) throw listenErrors.shift();
      }, async getLocalAddress() { return { port }; }, async close() { closed.push(port); } };
    }
  });
  const occupied = Object.assign(Error('occupied'), { code: 2302007 });
  const server = { async start({ serverPort }) {
    started.push(serverPort);
    assert.equal(closed.at(-1), serverPort);
    if (started.length === 1) throw occupied;
    return true;
  } };
  assert.equal(await start(server), 41001);
  assert.deepEqual(started, [41000, 41001]);
  await assert.rejects(start({ async start() { throw occupied; } }), occupied);
  assert.equal(closed.length, 6);
  const denied = Object.assign(Error('denied'), { code: 201 });
  await assert.rejects(start({ async start() { throw denied; } }), denied);
  assert.equal(closed.length, 7);
  await assert.rejects(start({ async start() { return false; } }), /loopback_start_failed/);
  assert.equal(closed.length, 8);
  listenErrors.push(Object.assign(Error('address in use'), { code: 2303198 }));
  assert.equal(await start(server), 41009);
  assert.deepEqual(closed.slice(-2), [41008, 41009]);
  listenErrors.push(denied);
  await assert.rejects(start(server), denied);
  assert.equal(closed.length, 11);
});

test('disconnect, background, and Demo Mode never report a replacement or leak it into the next admission', async t => {
  const bridge = collect(t);
  const first = await admitted(t);
  first.beginReplacement('route');
  HubTransport.cancelSocketRecovery(8);
  const second = await admitted(t);
  second.beginReplacement('stalled');
  bridge.onBackground(); bridge.onForeground();
  const third = await admitted(t);
  HubTransport.setDemoModeSource(() => true);
  third.beginReplacement('config');
  const demo = await admitted(t);
  demo.failSocket(Object.assign(Error('demo'), { code: 57 }));
  await admitted(t);
  HubTransport.setDemoModeSource(() => false);
  await admitted(t);
  assert.deepEqual(bridge.exportDiagnostics().transactions, []);
});

test('schema rejects arbitrary codes, reasons, lifecycle values, identifiers, headers and culture', () => {
  const dirty = { name: 'ws.drop', op: 'network.reconnect', attributes: { close_code: 1006, error_code: '192.0.2.9',
    app_state: 'private.test', reason: 'Bearer private', user: 'name', locale: 'ja-JP', timezone: 'UTC',
    ip: '2001:db8::1', culture: 'en', host: 'private.test', headers: { Authorization: 'Bearer private' } } };
  assert.deepEqual(scrubTelemetryPayload(dirty), { name: dirty.name, op: dirty.op, attributes: {} });
  const spans = [], link = new NetworkLinkTelemetryTracker(tx => spans.push(tx));
  link.socket(1, 'drop', false, 1, { appState: 'suspended', errorCode: -1005, closeCode: 1000 });
  link.socket(1, 'hello', false, 3);
  assert.deepEqual(scrubTelemetryPayload(spans[0]).attributes, { down_ms: 2, offline_ms: 0, attempts: 0,
    cause: 'other', app_state: 'suspended', error_code: -1005, close_code: 1000 });
});

const ScrollSource = { DRAG: 1, FLING: 2, SCROLLER: 3, SCROLLER_ANIMATION: 4, SCROLL_BAR: 5, OTHER_USER_INPUT: 6 };
const deps = { ...reading, historyRetryMs, TranscriptPaginationGuard, ScrollSource, Tokens: { page: 12 }, FrameCallback: class {},
  Scroller: class {}, LengthMetrics: { vp: x => x }, ScrollAlign: { START: 1 } };
const source = readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets', import.meta.url), 'utf8');
const Reader = new Function(...Object.keys(deps), stripTypeScriptTypes(source.replace(/^import .*$/gm, '')
  .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(...Object.values(deps));
function readerFixture() {
  const requests = [], frames = [], jumps = [], fence = new ReconnectEpochFence();
  const items = [{ id: '10', seq: 10 }];
  const model = { connected: true, selected: { kind: 'session' }, messages: [{ itemId: '10' }],
    scope: () => 'scope', target: () => 'room', transcriptHistory: () => 'history', transcriptItems: () => items,
    repo: () => ({ transport: { reconnectFence: fence } }), connectionGeneration: () => 1, owns: () => true,
    hasMoreMessages: true, oldestTranscriptSeq: 10, holdHistoryRendering: () => () => {},
    loadOlder: async () => {
      requests.push(model.oldestTranscriptSeq);
      const seq = --model.oldestTranscriptSeq;
      items.unshift({ id: String(seq), seq });
      model.messages.unshift({ itemId: String(seq) });
      return true;
    } };
  const lines = [{ readingId: '10' }];
  const reader = new Reader({ model: () => model, active: () => true, lines: () => lines, feed: () => ({ nextCursor: '' }),
    photoOpen: () => false, searchHitId: () => '', decisionTool: () => undefined, getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) }), environment: () => ({}),
    lineIndexCache: () => ({ get: () => 1 }), linesPosVersion: () => 1, fieldFocused: () => false, readingHeader: () => undefined,
    syncTimeline() { lines.splice(0, lines.length, ...model.messages.map(m => ({ readingId: m.itemId }))); } });
  reader.scroller.isAtEnd = () => false;
  reader.scroller.getItemRect = () => ({ y: 3, height: 40 });
  reader.scroller.scrollToIndex = index => jumps.push(index);
  reader.readingRestoring = false;
  return { model, reader, requests, fence, jumps, flush() { for (const frame of frames.splice(0)) frame.onFrame(0); } };
}

for (const mode of ['repeat', 'held', 'suppressed', 'forward']) test(`automatic earlier paging stops after one ${mode} page even with has_more`, async () => {
  const { reader, model, requests } = readerFixture();
  const ordinary = model.loadOlder;
  model.loadOlder = async () => {
    await ordinary();
    if (mode === 'repeat') model.oldestTranscriptSeq = 10;
    if (mode === 'forward') model.oldestTranscriptSeq = 11;
    if (mode === 'held') model.messages[0].held = {};
    if (mode === 'suppressed') model.messages.shift();
    return true;
  };
  for (let i = 0; i < 5; i++) await reader.loadEarlier(false);
  assert.deepEqual(requests, [10]);
  assert.equal(model.hasMoreMessages, true);
  model.loadOlder = async () => { model.hasMoreMessages = false; return ordinary(); };
  await reader.loadEarlier(true);
  assert.equal(requests.length, 2);
});

test('eight relayout and anchor scrolls cannot buy a fifth fill; a real upward drag can', async () => {
  const { reader, requests, flush } = readerFixture();
  for (let i = 0; i < 8; i++) {
    await reader.loadEarlier(false); flush();
    reader.userScroll(480, ScrollSource.SCROLLER);
    reader.userScroll(-480, ScrollSource.SCROLLER_ANIMATION);
    reader.pullHistory(-480); reader.reachedEarliest();
  }
  assert.equal(MAX_AUTO_EARLIER_FILLS, 4);
  assert.deepEqual(requests, [10, 9, 8, 7]);
  reader.userScroll(-1, ScrollSource.FLING);
  reader.reachedEarliest(); await settle();
  assert.equal(requests.length, 4);
  reader.finishScroll();
  reader.userScroll(-3, ScrollSource.DRAG);
  reader.pullHistory(-3); await settle();
  assert.deepEqual(requests, [10, 9, 8, 7, 6]);
});

test('one sustained drag cannot refresh the four-fill cap between ticks', async () => {
  const { reader, requests } = readerFixture();
  for (let i = 0; i < 9; i++) {
    reader.userScroll(-3, ScrollSource.DRAG);
    reader.reachedEarliest(); await settle();
  }
  assert.deepEqual(requests, [10, 9, 8, 7]);
  reader.finishScroll();
  reader.userScroll(-3, ScrollSource.DRAG);
  reader.reachedEarliest(); await settle();
  assert.deepEqual(requests, [10, 9, 8, 7, 6]);
});

test('a new gesture resets the budget, not a repeated cursor’s retry delay', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 100 });
  const { reader, model, requests } = readerFixture();
  model.loadOlder = async () => { requests.push(model.oldestTranscriptSeq); return true; };
  for (let i = 0; i < 2; i++) {
    reader.userScroll(-3, ScrollSource.DRAG);
    reader.pullHistory(-3); await settle();
    reader.finishScroll();
    await reader.loadEarlier(false);
  }
  t.mock.timers.tick(historyRetryMs - 1);
  reader.userScroll(-3, ScrollSource.DRAG);
  reader.reachedEarliest(); await settle();
  assert.deepEqual(requests, [10]);
  t.mock.timers.tick(1);
  reader.reachedEarliest(); await settle();
  assert.deepEqual(requests, [10, 10]);
});

test('a tap on a held-only page stops even though its cursor moved; another tap can advance', async () => {
  const { reader, model, requests } = readerFixture();
  const ordinary = model.loadOlder;
  model.loadOlder = async () => { await ordinary(); model.messages[0].held = {}; return true; };
  reader.host.syncTimeline = () => {}; // Held messages do not produce timeline rows.
  await reader.loadEarlier(true);
  assert.equal(reader.earlierFailed, true);
  reader.userScroll(-2, ScrollSource.DRAG);
  await reader.loadEarlier(false);
  assert.deepEqual(requests, [10]);
  await reader.loadEarlier(true);
  assert.deepEqual(requests, [10, 9]);
});

for (const mode of ['feed', 'both', 'restore']) test(`${mode}: changing feed cursors share the four automatic fills`, async () => {
  const { model, reader, requests } = readerFixture();
  model.hasMoreMessages = mode === 'both';
  let reads = 0;
  const feed = { nextCursor: 'initial', async loadMore() {
    this.nextCursor = ++reads === 12 ? '' : String(reads);
    return true;
  } };
  reader.host.feed = () => feed;
  reader.host.syncTimeline = () => {};
  if (mode === 'restore') {
    reader.host.showWelcome = () => false;
    reader.readingRestoring = reader.readingAnchorReady = true;
    reader.anchor = { id: 'missing', offset: 0, atEnd: false };
    reader.scheduleReading = () => {};
    for (let i = 0; i < 8; i++) await reader.restoreReading();
    assert.equal(reads, 4);
    assert.equal(reader.readingFailed, true);
  } else {
    await reader.loadEarlier(true);
    await reader.loadEarlier(false);
    assert.equal(reads, 5, 'one tap plus four follow-ups');
    assert.equal(requests.length, mode === 'both' ? 5 : 0);
  }
});

test('restore finds an anchor on the next feed page without retrying stalled items', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 100 });
  const { reader, model, requests, jumps, flush } = readerFixture();
  model.selected.kind = 'conversation';
  model.loadOlder = async () => { requests.push(model.oldestTranscriptSeq); return true; };
  const cursors = [];
  const feed = { hasLoaded: true, nextCursor: 'first', async loadMore() {
    cursors.push(this.nextCursor);
    if (this.nextCursor === 'second') reader.host.lines().unshift({ readingId: 'activity' });
    this.nextCursor = this.nextCursor === 'first' ? 'second' : '';
    return true;
  } };
  reader.host.feedKey = () => 'room';
  reader.host.feed = () => feed;
  reader.host.showWelcome = () => false;
  reader.readingRestoring = reader.readingAnchorReady = true;
  reader.anchor = { id: 'activity', offset: 0, atEnd: false };
  await reader.restoreReading();
  flush(); await settle(); flush();
  assert.deepEqual(cursors, ['first', 'second']);
  assert.deepEqual(requests, [10]);
  assert.deepEqual(jumps, [reader.readingPrefix()]);
  assert.equal(reader.readingFailed, false);
  assert.equal(reader.readingRestoring, false);
});

test('restore finds an anchor on the terminal feed page even when items stall on the same fetch', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: 100 });
  for (const suppliesAnchor of [true, false]) {
    const { reader, model, requests, jumps, flush } = readerFixture();
    model.selected.kind = 'conversation';
    model.loadOlder = async () => { requests.push(model.oldestTranscriptSeq); return true; };
    const cursors = [];
    const feed = { hasLoaded: true, nextCursor: 'only', async loadMore() {
      cursors.push(this.nextCursor);
      if (suppliesAnchor) reader.host.lines().unshift({ readingId: 'activity-terminal' });
      this.nextCursor = '';
      return true;
    } };
    reader.host.feedKey = () => 'room';
    reader.host.feed = () => feed;
    reader.host.showWelcome = () => false;
    reader.readingRestoring = reader.readingAnchorReady = true;
    reader.anchor = { id: 'activity-terminal', offset: 0, atEnd: false };
    await reader.restoreReading();
    flush(); await settle();
    assert.deepEqual(cursors, ['only']);
    assert.deepEqual(requests, [10]);
    if (suppliesAnchor) {
      assert.deepEqual(jumps, [reader.readingPrefix()]);
      assert.equal(reader.readingFailed, false);
      assert.equal(reader.readingRestoring, false);
    } else {
      assert.deepEqual(jumps, []);
      assert.equal(reader.readingFailed, true);
    }
  }
});

test('scope, conversation, and history replacement retire previous stalls and pending completions', () => {
  const guard = new TranscriptPaginationGuard();
  let page = guard.begin('a/room/h', 10);
  assert.equal(guard.begin('a/room/h', 10), undefined);
  for (const key of ['b/room/h', 'b/room2/h', 'b/room2/new']) {
    const old = page;
    page = guard.begin(key, 10);
    assert.ok(page);
    assert.equal(guard.finish(old, 9, true, true), false);
    assert.equal(guard.finish(page, 10, false, true), false);
    assert.equal(guard.begin(key, 10), undefined);
  }
});

test('a wake cancels pending UI writes and post-frame anchor restoration without wedging the next read', async () => {
  const { reader, model, fence, jumps, flush } = readerFixture();
  const deferred = Promise.withResolvers(), normal = model.loadOlder;
  model.loadOlder = () => deferred.promise;
  const pending = reader.loadEarlier(false);
  fence.advance(); deferred.resolve(false); await pending;
  assert.equal(reader.earlierFailed, false);
  assert.equal(reader.readingLoading, false);
  model.loadOlder = normal;
  await reader.loadEarlier(false); fence.advance(); flush();
  assert.deepEqual(jumps, []);
  await reader.loadEarlier(false); flush();
  assert.equal(jumps.length, 1);
});

test('a reconnect storm rejects stale HTTP success and error deliveries before the reducer', async t => {
  const client = socket(t), fence = client.reconnectFence;
  const pending = [], applied = [];
  const reply = data => ({ data: new TextEncoder().encode(JSON.stringify(data)).buffer, status: 200 });
  client.requestData = () => { const d = Promise.withResolvers(); pending.push(d); return d.promise; };
  const read = path => client.request(path).then(text => { applied.push(JSON.parse(text).seq); }, error => assert.equal(error.code, 'request_updated'));
  const path = '/api/v1/sessions/m/s/items?before_seq=10';
  const operations = [];
  for (let i = 0; i < 30; i++) {
    fence.advance(i % 3 ? 'scope' : 'other');
    operations.push(read(i % 2 ? path : '/api/v1/assistant/conversations/c/feed?older_cursor=x'));
  }
  pending.pop().resolve(reply({ seq: 29, writer_epoch: 5 }));
  for (const [i, d] of pending.reverse().entries()) {
    if (i % 2) d.reject(Error('late'));
    else d.resolve(reply({ seq: i, writer_epoch: 9000 }));
  }
  await Promise.all(operations);
  for (const writer_epoch of [4, 6, undefined, 5]) {
    const op = read(path); pending.pop().resolve(reply({ seq: writer_epoch ?? 7, writer_epoch })); await op;
  }
  assert.deepEqual(applied, [29, 6, 7]);
});

test('writer watermark survives reconnects, not a scope change; old A tickets cannot write on returning to A', () => {
  const fence = new ReconnectEpochFence(), first = fence.advance('A');
  assert.ok(fence.admit(first, 7));
  const next = fence.advance();
  assert.ok(!fence.admit(first, 800));
  for (const stale of [6, -1, 7.1, NaN, Infinity, '8', null]) assert.equal(fence.admit(next, stale), false);
  assert.ok(fence.admit(next)); assert.ok(fence.admit(next, 7));
  assert.ok(fence.admit(fence.advance('B'), 1));
  const last = fence.advance('A');
  assert.ok(!fence.admit(first, 900)); assert.ok(fence.admit(last, 2));
});

test('controller discards delayed dial states and old writer frames, while the surviving socket keeps receiving', async t => {
  const model = new ClientModel();
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  t.after(() => stopClientTimers(model));
  const seen = [], controller = model.connection;
  controller.host.event = payload => seen.push(JSON.parse(payload).seq);
  const first = socket(t), current = socket(t);
  const dial = transport => controller.connectHubSocket(transport, 'fixture', () => true, undefined, assert.fail);
  const open = Promise.withResolvers();
  first.connectSecure = () => open.promise;
  const pending = dial(first);
  controller.handleNetworkResilienceEvent('lost', false, false, false);
  await dial(current);
  open.resolve(); await settle();
  first.stateCallback('offline');
  assert.equal(await pending, false);
  assert.equal(model.connected, true);
  for (const [seq, writer_epoch] of [[1, 12], [2, 11], [3, undefined], [4, 13]]) {
    current.messageCallback(JSON.stringify({ type: 'items', seq, writer_epoch }));
  }
  assert.deepEqual(seen, [1, 3, 4]);
  controller.disconnect();
  current.stateCallback('online');
  assert.equal(model.connected, false);
});


for (const reason of ['route', 'config', 'stalled']) test(`controller connects ${reason} replacement to the original recovery key`, async t => {
  const bridge = collect(t), model = new ClientModel();
  const controller = model.connection;
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  model.profiles = [model.profile];
  t.after(() => stopClientTimers(model));
  // Stop profile selection at the credential boundary, then drive the socket owner directly.
  model.vault = { get: async () => undefined };
  await model.selectProfile(model.profile, true);
  model.reconnectPaused = false; model.pairingRequired = false; model.error = '';
  const old = socket(t), repository = { transport: old, close() { this.transport.close(); },
    replaceTransport(next) { const previous = this.transport; this.transport = next; previous.close(); } };
  model.repository = repository;
  controller.host.event = () => repository.transport.hello([]);
  const hello = JSON.stringify({ type: 'hello', hub_id: 'fixture', writer_epoch: 23 });
  await controller.connectHubSocket(old, 'fixture', () => repository.transport === old, undefined, assert.fail);
  old.messageCallback(hello);
  const previous = old.reconnectFence.capture();
  if (reason === 'route') {
    t.mock.method(HubTransport.prototype, 'connectSecure', async function () {
      this.send = () => true;
      this.clientMetadata = () => ({});
      setImmediate(() => this.messageCallback(hello));
    });
    assert.equal(await controller.handoffRoute({ url: 'https://second.test/', isVia: false, pin: '' },
      'synthetic', undefined, 'wifi', () => true), true);
    t.after(() => repository.close());
  } else {
    if (reason === 'config') await model.selectProfile(model.profile, true);
    else {
      controller.handleNetworkResilienceEvent('lost', false, false, false);
      controller.handleNetworkResilienceEvent('available', true, true, false, 'wifi');
      await settle();
    }
    const next = socket(t);
    repository.transport = next; model.repository = repository;
    await controller.connectHubSocket(next, 'fixture', () => true, undefined, assert.fail);
    next.messageCallback(hello);
  }
  assert.equal(old.reconnectFence.current(previous), false);
  old.stateCallback('offline');
  assert.equal(model.connected, true);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => [tx.name, tx.attributes.reason]), [['ws.switch', reason]]);
});


test('a resolved prefetch is retired when its writer or path changes, before a later scroll can consume it', async t => {
  const model = new ClientModel(), link = socket(t), controller = model.connection;
  model.profile = new HubProfile('fixture', '', 'https://private.test/');
  model.profile.hubId = 'fixture';
  t.after(() => stopClientTimers(model));
  model.repository = { transport: link };
  controller.host.event = () => {};
  await controller.connectHubSocket(link, 'fixture', () => true, undefined, assert.fail);
  model.hasMoreMessages = true;
  let closes = 0;
  const buffered = { close() { closes++; } };
  link.requestData = async () => ({ data: new TextEncoder().encode('{"writer_epoch":12}').buffer });
  const path = '/api/v1/sessions/m/s/items?before_seq=10';
  model.transcript = buffered;
  await link.request(path);
  link.messageCallback('{"type":"items","writer_epoch":13}');
  assert.equal(closes, 1);
  assert.equal(model.transcript, undefined);
  model.transcript = buffered;
  link.requestData = async () => ({ data: new TextEncoder().encode('{}').buffer });
  await link.request(path);
  controller.handleNetworkResilienceEvent('bearer_change', true, false, false, 'cellular');
  assert.equal(closes, 2);
  assert.equal(model.transcript, undefined);
  assert.equal(model.connected, true);
});

test('a retained socket resumes primary and side transcripts only after both are foreground', async t => {
  const model = new ClientModel(), side = new ClientModel(), link = socket(t);
  t.after(() => { stopClientTimers(model); stopClientTimers(side); });
  model.repository = side.repository = { transport: link };
  side.detached = true;
  model.sideViews.add(side);
  await model.connection.connectHubSocket(link, 'fixture', () => true, undefined, assert.fail);
  await model.background(true);
  side.foreground = false;
  side.connected = true;
  const resumed = [], closed = [];
  for (const [name, owner] of [['primary', model], ['side', side]]) {
    owner.hasMoreMessages = true;
    owner.transcript = { close() { closed.push(name); } };
    owner.connection.resumeSocketChat = replaced => {
      assert.ok(model.foreground && side.foreground && owner.connected && replaced);
      resumed.push(name);
    };
  }
  link.reconnectFence.noteEarlierPage();
  model.activateForeground();
  const ticket = link.reconnectFence.capture();
  model.activateForeground();
  assert.ok(link.reconnectFence.current(ticket));
  assert.deepEqual(closed, ['primary', 'side']);
  assert.deepEqual(resumed, closed);
});

test('a delayed SSH route restore needs both the original socket and its fence ticket', async t => {
  const model = new ClientModel(), controller = model.connection;
  const profile = new HubProfile('fixture', '', 'https://private.test/');
  profile.hubId = profile.id; profile.manager = 'work'; profile.pin = 'B'.repeat(43);
  model.profile = profile; model.profiles = [profile];
  model.vault = { get: async () => 'synthetic' };
  let probe, restore;
  model.ssh.configuration = { enabled: true, routePolicy: 'fallback' };
  model.ssh.acquire = async () => ({ host: '127.0.0.1', isCurrent: () => true });
  model.ssh.watchDirect = (check, callback) => { probe = check; restore = callback; };
  const priorPairing = globalThis.clientPairingAddress;
  globalThis.clientPairingAddress = async () => { throw Error('unavailable'); };
  t.after(() => { globalThis.clientPairingAddress = priorPairing; stopClientTimers(model); model.repository?.close(); });
  t.mock.method(HubTransport.prototype, 'request', async () => '{"default":"work","managers":[{"id":"work"}]}');
  t.mock.method(HubTransport.prototype, 'connectSecure', async () => {});
  const calls = [];
  controller.reconnectNow = reason => calls.push(reason);
  await model.selectProfile(profile, true);
  assert.equal(model.connected, true);
  const original = model.repository.transport;
  globalThis.clientPairingAddress = async address => address;
  const ssh = readFileSync(new URL('../entry/src/main/ets/models/SshTunnel.ets', import.meta.url), 'utf8');
  const Tunnel = new Function(stripTypeScriptTypes(ssh.replace(/^import .*$/gm, '')
    .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn SshTunnel;')();
  const tunnel = new Tunnel();
  tunnel.configuration = model.ssh.configuration;
  tunnel.lease = await model.ssh.acquire();
  t.after(() => tunnel.stop());
  let transition = true;
  tunnel.watchDirect(async () => {
    const result = await probe();
    if (transition) controller.handleNetworkResilienceEvent('bearer_change', true, false, false, 'cellular');
    return result;
  }, restore);
  assert.equal(await tunnel.probeDirectNow(), false);
  assert.notEqual(tunnel.directRecheck, -1, 'a stale result must not cancel periodic checks');
  assert.equal(calls.length, 0, 'same transport, retired ticket');
  transition = false;
  assert.equal(await tunnel.probeDirectNow(), true);
  assert.equal(tunnel.directRecheck, -1);
  assert.deepEqual(calls, ['route'], 'a fresh probe on the retained socket can still restore direct routing');
  await probe();
  const next = socket(t);
  model.repository.activeTransport = next;
  t.after(() => original.close());
  await controller.connectHubSocket(next, profile.hubId, () => true, undefined, assert.fail);
  restore();
  assert.equal(calls.length, 1, 'same generation and ticket, different transport');
  await assert.rejects(probe(), /request_updated/);
});

test('unconfirmed probes cannot poison the admitted writer floor or invalidate its buffer', async t => {
  const model = new ClientModel(), controller = model.connection, live = socket(t);
  t.after(() => stopClientTimers(model));
  controller.host.event = () => {};
  await controller.connectHubSocket(live, 'fixture', () => true, undefined, assert.fail);
  live.messageCallback('{"type":"items","writer_epoch":8}');
  const fence = live.reconnectFence;
  fence.noteEarlierPage();
  let invalidations = 0;
  fence.onInvalidateBuffer = () => invalidations++;
  for (const accepted of [false, true]) {
    const probe = socket(t), isolated = probe.reconnectFence;
    const dial = controller.connectHubSocket(probe, 'fixture', () => true, () => accepted, assert.fail);
    await settle();
    assert.equal(probe.reconnectFence, isolated);
    probe.requestData = async () => rawReply('{"writer_epoch":999}');
    await probe.request('/api/v1/sessions/m/s/items');
    assert.equal(invalidations, 0);
    assert.ok(fence.accepts(fence.capture(), 8));
    probe.messageCallback('{"type":"hello","hub_id":"fixture","writer_epoch":9}');
    assert.equal(await dial, accepted);
    assert.equal(probe.reconnectFence, accepted ? fence : isolated);
    assert.equal(invalidations, accepted ? 1 : 0);
  }
});

function rawReply(text) { return { data: new TextEncoder().encode(text).buffer, status: 200 }; }

test('a socket writer advance retires unversioned in-flight HTTP but admits proven and fresh pages', async t => {
  const model = new ClientModel(), link = socket(t);
  t.after(() => stopClientTimers(model));
  model.connection.host.event = () => {};
  await model.connection.connectHubSocket(link, 'fixture', () => true, undefined, assert.fail);
  const path = '/api/v1/sessions/m/s/items?before_seq=10';
  const unversioned = Promise.withResolvers(), versioned = Promise.withResolvers();
  link.requestData = async () => rawReply('{}');
  assert.equal(await link.request(path), '{}');
  link.messageCallback('{"type":"items","writer_epoch":8}');
  link.requestData = () => unversioned.promise;
  const late = link.request(path);
  link.requestData = () => versioned.promise;
  const proven = link.request(path);
  link.messageCallback('{"type":"items","writer_epoch":9}');
  unversioned.resolve(rawReply('{}')); versioned.resolve(rawReply('{"writer_epoch":9}'));
  await assert.rejects(late, { code: 'request_updated' });
  assert.equal(await proven, '{"writer_epoch":9}');
  link.requestData = async () => rawReply('{}');
  assert.equal(await link.request(path), '{}');
});

test('escaped top-level writer keys are checked, nested keys do not raise the floor', async t => {
  const link = socket(t), path = '/api/v1/assistant/conversations/c/feed?older_cursor=x';
  link.requestData = async () => rawReply(String.raw`{"writer\u005fepoch":9,"nested":{"writer_epoch":99}}`);
  await link.request(path);
  link.requestData = async () => rawReply(String.raw`{"writer\u005fepoch":8}`);
  await assert.rejects(link.request(path), { code: 'request_updated' });
  link.requestData = async () => rawReply('{"writer_epoch":9}');
  await link.request(path);
});

for (const suffix of ['', '?limit=80']) test(`a bearer transition leaves initial items${suffix} eligible for bounded retry`, async t => {
  const link = socket(t), response = Promise.withResolvers();
  link.requestData = () => response.promise;
  const pending = link.request('/api/v1/sessions/m/s/items' + suffix);
  link.reconnectFence.advance();
  response.resolve({ data: new TextEncoder().encode('{}').buffer });
  await assert.rejects(pending, e => e.status === 0 && e.code === 'transport_failed');
});

test('a fully withdrawn display page still allows a tap to advance the reducer and activity feed', async () => {
  const { reader, model } = readerFixture();
  model.oldestTranscriptSeq = 0;
  let reads = 0;
  model.loadOlder = async () => { reads++; return true; };
  const feed = { nextCursor: 'older', async loadMore() { this.nextCursor = ''; return true; } };
  reader.host.feed = () => feed;
  await reader.loadEarlier(true);
  assert.equal(reads, 1);
  assert.equal(feed.nextCursor, '');
});
