import test, { after } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import * as reading from '../entry/src/main/ets/core/ConversationReading.ts';
import * as continuation from '../entry/src/main/ets/core/ContinuationState.ts';
import * as flow from '../entry/src/main/ets/core/ShareExtensionFlow.ts';
import * as share from '../entry/src/main/ets/core/HarmonySharePayload.ts';

const scope = { profileScope: 'hub-a', managerId: 'mgr-1', demoMode: false };
const target = { ...scope, routeKind: 'conversation', machineId: 'computer', sessionId: 'room' };
const scroll = { id: 'message:42', offset: -17.5, atEnd: false, clearFloorSeq: 12 };
const snapshot = { ...target, section: 1, workbenchTab: 2, inspectorOpen: true, draftPreview: 'Review\nthis', scroll };
const { encodeContinuationState: encode, decodeContinuationState: decode } = continuation;

// Run the real store queue and WAL transaction against SQLite, stubbing only the SDK.
const db = new DatabaseSync(':memory:');
const ctx = { filesDir: '/data/storage/el2/base/files', cacheDir: '/data/storage/el2/base/cache', applicationInfo: { name: 'org.example.app' } };
const local = 'file://org.example.app' + ctx.filesDir + '/review/page.png';
const events = [];
const runtime = {
  failKey: '', link: '', size: 123, closed: 0,
  db: {
    beginTransaction: () => db.exec('BEGIN IMMEDIATE'), commit: () => db.exec('COMMIT'), rollBack: () => db.exec('ROLLBACK'),
    async executeSql(sql, args = []) {
      if (args[0] === runtime.failKey) throw new Error('write failure');
      db.prepare(sql).run(...args);
    },
    async querySql(sql, args) {
      const row = db.prepare(sql).get(...args);
      return { goToFirstRow: () => !!row, getString: () => row.v ?? row.value, close() {} };
    },
    async close() {}
  },
  files: {
    OpenMode: { READ_ONLY: 0, NOFOLLOW: 1 },
    lstatSync(path) { return { isSymbolicLink: () => path === runtime.link, isDirectory: () => !path.endsWith('.png'),
      isFile: () => path.endsWith('.png'), size: runtime.size }; },
    openSync(uri, mode) { assert.equal(mode, 1); return { fd: uri }; },
    statSync(fd) { return { isFile: () => true, size: runtime.size }; },
    closeSync() { runtime.closed++; },
    async open(uri, mode) { assert.equal(mode, 1); return { fd: uri }; },
    async stat() { return { isFile: () => true, size: runtime.size }; },
    async close() { runtime.closed++; }
  },
  harmony: { SharableErrorCode: { NO_CONTENT_ERROR: 1 }, on(event, opts, cb) { events.push({ event, cb }); }, off() {} },
  system: { SharedData: class { constructor(record) { this.records = [record]; } addRecord(r) { this.records.push(r); } },
    getSharedData: () => { throw new Error('service unavailable'); } }
};
const stubs = new Map([
  ['@kit.ArkTS', 'export const util = { generateRandomUUID: () => crypto.randomUUID() };'],
  ['@kit.AbilityKit', 'export const common = {}; export class Want {}'],
  ['@kit.ArkUI', 'export class UIContext {} export const window = { findWindow: () => ({ getWindowProperties: () => ({ id: 7 }) }) };'],
  ['@kit.ArkData', 'export const preferences = {}; export const relationalStore = { SecurityLevel: { S2: 2 }, getRdbStore: async () => globalThis.__wave106.db };'],
  ['@kit.CoreFileKit', 'export const fileIo = globalThis.__wave106.files;'],
  ['@kit.ShareKit', 'export const harmonyShare = globalThis.__wave106.harmony; export const systemShare = globalThis.__wave106.system;'],
  ['../models/Wire', 'export const Wire = { record: value => value || {} };'],
  ['../core/SessionSnapshot', 'export const decodeSessionSnapshot = () => undefined;'],
  ['./Wire', 'export class ResourceRow {} export const Wire = {};'],
  ['../platform/SessionSnapshotWorker', 'export const packSessionSnapshot = () => undefined;'],
  ['../core/WidgetCards', 'export const WIDGET_STORE_NAME = "test";']
]);
globalThis.__wave106 = runtime;
globalThis.canIUse = () => true;
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: 'w106:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w106:')) return { format: 'module', source: stubs.get(url.slice(5)), shortCircuit: true };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) };
    return next(url, context);
  }
});
const { LocalStore } = await import('../entry/src/main/ets/platform/LocalStore.ets');
const store = await import('../entry/src/main/ets/platform/ShareHandoffStore.ets');
const { ChatDraft, ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const native = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets');
const { ShareReceiver } = await import('../entry/src/main/ets/xiaoyi/ShareReceiver.ets');
const access = await import('../entry/src/main/ets/platform/ShareFileAccess.ets');
hooks.deregister();
after(() => { db.close(); Reflect.deleteProperty(globalThis, '__wave106'); Reflect.deleteProperty(globalThis, 'canIUse'); });
const envelope = (key) => flow.buildShareHandoffEnvelope(flow.createInitialShareExtensionState(flow.normalizeShareExtensionPayload(mixed)), key);
const reader = { profileId: 'hub-a', managerId: 'mgr-1', retryAt() {} };
const wal = () => db.prepare('SELECT v FROM widget_kv WHERE k = ?').get(flow.SHARE_HANDOFF_WAL_KEY)?.v;


test('v2 round trip keeps only the scoped navigation, reading anchor and preview', () => {
  const raw = encode({ ...snapshot, token: 'ignored', password: 'ignored', scroll: { ...scroll, path: 'ignored' } });
  assert.ok(!raw.includes('ignored'));
  const state = decode(raw, scope);
  assert.deepEqual(state, { ...snapshot, version: 2, createdAtMs: state.createdAtMs, expiresAtMs: state.createdAtMs + continuation.CONTINUATION_TTL_MS });
  assert.deepEqual(decode(JSON.stringify(state), scope), state);
  for (const mismatch of [{ profileScope: 'hub-b' }, { managerId: '' }, { managerId: 'mgr-2' }, { demoMode: true }]) {
    assert.equal(decode(raw, { ...scope, ...mismatch }), undefined);
  }
  for (const change of [{ version: 1 }, { version: 3 }, { version: undefined }, { version: 2.5 },
    { managerId: undefined }, { createdAtMs: undefined }, { expiresAtMs: Date.now() }, { expiresAtMs: state.expiresAtMs + 1 }, { createdAtMs: Date.now() + 60000 },
    { createdAtMs: Date.now() - continuation.CONTINUATION_TTL_MS }, { routeKind: 'untrusted' }]) {
    assert.equal(decode({ ...state, ...change }, scope), undefined);
  }
  const cycle = {}; cycle.self = cycle;
  for (const malformed of [null, [], cycle, '{', 'false', 42]) assert.equal(decode(malformed), undefined);
});

test('continuation tolerates bounded sender skew without relaxing expiry or TTL', t => {
  const now = Date.now();
  t.mock.timers.enable({ apis: ['Date'], now });
  const ttl = continuation.CONTINUATION_TTL_MS;
  const at = (delta, life = ttl) => decode({ ...snapshot, version: 2, createdAtMs: now + delta, expiresAtMs: now + delta + life }, scope);
  for (const skew of [1, 5000]) assert.equal(at(skew).createdAtMs, now + skew);
  for (const skew of [5001, 60000, -ttl]) assert.equal(at(skew), undefined);
  assert.equal(at(5000, ttl + 1), undefined);
  assert.equal(at(5000, 0), undefined);
  assert.equal(at(-5000, 5000), undefined);
});

test('HTTP path components are not local paths; adjacent private paths and URL credentials still redact', () => {
  const preview = draftPreview => decode(encode({ ...snapshot, draftPreview }), scope).draftPreview;
  for (const line of ['Check https://example.com/users/alice', 'http://example.com/home/page',
    '[docs](https://example.com/users/alice)']) assert.equal(preview(line), line);
  assert.equal(preview('[docs](https://example.com/help)[local](/Users/alice/private.txt)'), '');
  for (const delimiter of [')', ']', '<', '>', '"', "'", ' ', '%29']) {
    assert.equal(preview(`https://example.com/help${delimiter}/Users/alice/private.txt`), '');
  }
  for (const line of ['/Users/alice/secret', 'Note：/Users/alice/secret', 'Read "/Users/alice/secret"', 'https://example.com/users/alice /data/storage/el2/base/file',
    'file:///Users/alice/secret', 'https://example.com/users/alice?token=example']) assert.equal(preview(line), '');
});

test('Want budget counts UTF-8, JSON escaping and padding, and never splits a scalar', () => {
  const budget = continuation.CONTINUATION_MAX_BYTES;
  for (const draftPreview of ['📝'.repeat(1400), '界'.repeat(4000), '\\"\n'.repeat(2000), 'a'.repeat(1999) + '📝']) {
    const raw = encode({ ...snapshot, draftPreview });
    assert.ok(Buffer.byteLength(raw) <= budget);
    const state = decode(raw, scope);
    assert.deepEqual(state.scroll, scroll);
    assert.ok(state.draftPreview.length > 0 && draftPreview.startsWith(state.draftPreview));
    assert.ok(state.draftPreview.isWellFormed());
    assert.equal(decode(' '.repeat(budget) + raw), undefined);
    assert.equal(decode({ ...state, extra: '界'.repeat(budget / 2) }), undefined);
  }
});

test('private paths, inline credentials and encoded secrets cannot ride in drafts, IDs or anchors', () => {
  for (const value of ['file:///data/storage/el2/base/files/note', '/data/storage/el2/base/cache/copy',
    encodeURIComponent(encodeURIComponent('/data/app/el2/private')), 'credential: dummy', 'token%253Dexample',
    'Authorization: Bearer synthetic', 'https://user:pass@example.org/', 'secret=example', 'eyJabc.def.ghi']) {
    const state = decode(encode({ ...snapshot, draftPreview: value, scroll: { ...scroll, id: value } }), scope);
    assert.equal(state.draftPreview, '');
    assert.equal(state.scroll, undefined);
    assert.equal(encode({ ...target, sessionId: value }), '');
  }
});

test('only the matched reader can contribute or consume a pending position, once', () => {
  const restored = [];
  const bind = (owner) => continuation.bindContinuationReader({ target: owner, read: () => scroll,
    restore: (value) => { restored.push(value); return true; } });
  const unbind = bind(target);
  const state = decode(encode(target), scope);
  assert.deepEqual(state.scroll, scroll);
  assert.equal(decode(encode({ ...target, managerId: 'other' })).scroll, undefined);
  unbind();
  continuation.restoreContinuationScroll(state);
  bind({ ...target, sessionId: 'another' });
  assert.deepEqual(restored, []);
  bind(target);
  bind(target);
  assert.deepEqual(restored, [scroll]);
  continuation.resetContinuationReader();
  assert.equal(decode(encode(target)).scroll, undefined);
});

test('a matching but unready reader cannot discard an anchor, or replay it after success or expiry', t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.now() });
  const state = decode(encode(snapshot), scope);
  const restored = [];
  let ready = false;
  const reader = { target, read: () => undefined, restore: value => { restored.push(value); return ready; } };
  continuation.restoreContinuationScroll(state);
  continuation.bindContinuationReader(reader)();
  continuation.bindContinuationReader({ ...reader, target: { ...target, managerId: 'other' } })();
  continuation.bindContinuationReader(reader);
  ready = true;
  continuation.retryContinuationScroll();
  continuation.retryContinuationScroll();
  continuation.bindContinuationReader(reader)();
  assert.deepEqual(restored, [scroll, scroll, scroll]);
  continuation.restoreContinuationScroll(state);
  t.mock.timers.tick(continuation.CONTINUATION_TTL_MS);
  continuation.bindContinuationReader(reader)();
  assert.equal(restored.length, 3);
  continuation.resetContinuationReader();
});

test('live reader restores the message offset, retires pagination and ignores a late local lease', async () => {
  const source = readFileSync(new URL('../entry/src/main/ets/models/ConversationTranscriptReading.ets', import.meta.url), 'utf8');
  const deps = { FrameCallback: class {}, Scroller: class {}, Tokens: { page: 12 }, ScrollAlign: { START: 1 },
    LengthMetrics: { vp: x => x }, ...reading, ...continuation };
  const Reader = new Function(...Object.keys(deps), stripTypeScriptTypes(source.replace(/^import .*$/gm, '')
    .replace(/^export /gm, '').replace(/@ObservedV2|@Trace /g, '')) + '\nreturn ConversationTranscriptReading;')(...Object.values(deps));
  const lease = Promise.withResolvers();
  const model = { profile: { id: scope.profileScope, manager: scope.managerId }, demo: false, target: () => target.sessionId,
    selected: { machine: target.machineId, session: target.sessionId, kind: target.routeKind, data: () => ({ clear_floor_seq: 12 }) },
    captureView: () => ({ valid: () => true, read: () => lease.promise, write: async () => {} }),
    scope: () => 'hub-a::mgr-1', transcriptHistory: () => 'current' };
  const frames = [], calls = [];
  let mounted = false;
  const reader = new Reader({ model: () => model, active: () => true, mounted: () => mounted, lines: () => [{ readingId: scroll.id }],
    takeReturnAnchor() {}, resetReadingUI() {}, decisionTool() {}, searchHitId: () => '', feedKey: () => '', showWelcome: () => false,
    getUIContext: () => ({ postFrameCallback: frame => frames.push(frame) }) });
  reader.scroller.scrollToIndex = (...args) => calls.push(args);
  reader.scroller.getItemRect = () => ({ y: scroll.offset, height: 50 });
  continuation.restoreContinuationScroll(decode(encode(snapshot), scope));
  reader.syncReading();
  reader.readingLoading = true;
  mounted = true;
  reader.syncReading();
  lease.resolve(JSON.stringify({ id: 'local', atEnd: false, offset: 0 }));
  await lease.promise;
  for (const frame of frames) frame.onFrame(0);
  assert.equal(reader.readingLoading, false);
  assert.deepEqual(calls, [[3, false, 1, { extraOffset: 17.5 }]]);
  assert.deepEqual(decode(encode(target)).scroll, scroll);
  reader.saveReading();
  assert.equal(decode(encode(target)).scroll, undefined);
});

const photo = 'file://media/Photo/1/page.png';
const pdf = 'file://docs/storage/Documents/notes.pdf';
const mixed = [
  { utd: ' TEXT/PLAIN ', content: 'Read this' }, { utd: 'general.hyperlink', content: 'https://example.org/read' },
  { utd: 'IMAGE/PNG', uri: photo }, { utd: 'application/pdf', uri: pdf }
];

test('astral title and body stay within code-point limits through the complete WAL round trip', () => {
  const payload = flow.normalizeIncomingShare([{ title: '📝'.repeat(500), content: '📝'.repeat(12000) }]);
  assert.equal(payload.title, '📝'.repeat(flow.MAX_SHARE_EXT_TITLE));
  assert.equal(payload.text, '📝'.repeat(flow.MAX_SHARE_EXT_TEXT));
  const handoff = flow.buildShareHandoffEnvelope(flow.createInitialShareExtensionState(payload), 'astral');
  const raw = flow.serializeShareHandoffEnvelope(handoff);
  assert.ok(raw.length <= 65536 && raw.isWellFormed());
  assert.deepEqual(flow.parseShareHandoffEnvelope(raw), handoff);
  assert.equal(flow.normalizeIncomingShare([{ content: 'ok\ud83d' }]).text, 'ok');
});

test('every incoming rejection path serializes only opaque markers, including unrecognized types and fallback text', () => {
  const path = 'file:///data/storage/el2/base/files/private-note';
  const payload = flow.normalizeIncomingShare([{ utd: 'unknown.type', uri: path }, { content: path },
    { utd: 'general.hyperlink', content: path }, { uri: path }, { content: 'Review' }], path, { text: path });
  assert.deepEqual(payload.rejectedUris, Array.from({ length: 6 }, (_, i) => `unsupported:${i}`));
  assert.ok(!JSON.stringify(payload).includes('private-note'));
  assert.equal(payload.text, 'Review');
});

test('SDK, legacy and MIME WebP all round trip as the SDK UTD', () => {
  for (const utd of ['com.google.webp', 'general.webp', 'image/webp']) {
    const file = { uri: photo.replace('.png', '.webp'), utd };
    const [item] = flow.normalizeIncomingShare([file]).mediaItems;
    assert.equal(item.isImage, true);
    assert.equal(item.utd, 'com.google.webp');
    assert.equal(share.buildMultiRecordShareBundle(false, 'Image', '', '', [file]).records[0].utd, 'com.google.webp');
  }
});

test('typed mixed batch normalizes MIME aliases and collapses duplicate URI spellings', () => {
  const incoming = flow.normalizeIncomingShare([...mixed, { uri: photo.replace('page', '%70age') + '?preview=1' }]);
  const unsupported = flow.normalizeIncomingShare([...mixed, { uri: 'file://other/data/storage/el2/base/files/private' }]);
  assert.equal(unsupported.text, 'Read this');
  assert.deepEqual(unsupported.mediaUris, [photo, pdf]);
  assert.equal(unsupported.rejectedUris.length, 1);
  assert.equal(incoming.text, 'Read this');
  assert.equal(incoming.url, 'https://example.org/read');
  assert.deepEqual(incoming.mediaItems.map(item => [item.utd, item.isImage]), [['general.png', true], ['com.adobe.pdf', false]]);
  assert.deepEqual(flow.hydrateSharePayloadFromSerializedJson(JSON.stringify(incoming)).mediaUris, [photo, pdf]);
  const bundle = share.buildMultiRecordShareBundle(false, 'Review', incoming.text, incoming.url, mixed.slice(2));
  assert.deepEqual(bundle.records.map(item => item.utd), ['general.plain-text', 'general.hyperlink', 'general.png', 'com.adobe.pdf']);
  assert.equal(flow.normalizeIncomingShare([{ uri: photo, utd: 'unknown.image-data' }]).hasContent, false);
  assert.equal(flow.normalizeIncomingShare([{ utd: 'general.hyperlink', content: 'javascript:bad' }]).hasContent, false);
});

test('untrusted Want and outgoing bundle reject traversal, authority substitution, raw fds and partial batches', () => {
  for (const uri of ['file://media/Photo/../x', 'file://docs/%252e%252e/x', 'file://docs/ok%252Fother',
    'file://media%2FPhoto/x', 'file://user@media/x', 'content://other/x', 'fd://12', 'file:///etc/hosts',
    'file://docs/unsafe%00.pdf', 'file://other/data/storage/el2/base/files/note', 'javascript:bad']) {
    assert.deepEqual(flow.normalizeIncomingShare([{ uri }]).mediaUris, [], uri);
    assert.equal(share.isSafeHarmonyShareFileUri(uri, 'org.example.app'), false, uri);
  }
  assert.equal(flow.normalizeIncomingShare([], 'file:///data/storage/el2/base/files/private').hasContent, false);
  const files = Array.from({ length: 9 }, (_, i) => ({ uri: photo.replace('/1/', `/${i}/`), utd: 'general.png' }));
  assert.equal(flow.normalizeIncomingShare(files).hasContent, false);
  assert.equal(flow.normalizeIncomingShare([], '', { 'ability.params.stream': files.map(f => f.uri) }).hasContent, false);
  for (const batch of [files, [files[0], files[0]], [files[0], { ...files[1], utd: 'unknown.data' }]]) {
    assert.deepEqual(share.buildMultiRecordShareBundle(false, 'Review', '', '', batch).records, []);
  }
});

test('SQLite serializes competing writers and consumers; failed commit leaves the review available', async () => {
  const first = { ...envelope('first'), mode: 'send', autoSend: true };
  assert.deepEqual(await Promise.all([first, envelope('second')].map(e => store.stageShareHandoff(ctx, e))), [true, false]);
  assert.equal(JSON.parse(wal()).autoSend, false);
  assert.equal(JSON.parse(wal()).mode, 'draft');
  for (const key of ['other', ' ', 'first ']) assert.equal(await store.claimPendingShareHandoff(ctx, key), undefined);
  const results = await Promise.all(Array.from({ length: 5 }, () => store.claimPendingShareHandoff(ctx, 'first', reader)));
  assert.deepEqual(results.filter(Boolean).map(c => c.envelope.token), ['first']);
  const claim = results.find(Boolean);
  assert.equal(await store.cancelShareHandoff(ctx, 'first'), 'retry');
  runtime.failKey = flow.SHARE_HANDOFF_CONSUMED_KEY;
  assert.equal(await claim.acknowledge(), false);
  assert.equal(JSON.parse(wal()).token, 'first');
  runtime.failKey = '';
  assert.equal(await claim.acknowledge(), true);
  assert.equal(await claim.acknowledge(), false);
  assert.equal(await store.cancelShareHandoff(ctx, 'first'), 'delivered');
  assert.equal(wal(), '');
  assert.equal(await store.stageShareHandoff(ctx, first), false);
});

test('an unbound review opened without a paired owner cannot cross into the next account', async () => {
  for (const owner of [undefined, { ...reader, profileId: '' }, { ...reader, profileId: 'demo' }, { ...reader, profileId: ' ' }]) {
    const review = envelope('unpaired');
    assert.equal(await store.stageShareHandoff(ctx, review), true);
    assert.equal(await store.claimPendingShareHandoff(ctx, review.token, owner), undefined);
    assert.equal(wal(), '');
    assert.equal(await store.claimPendingShareHandoff(ctx, '', reader), undefined);
  }
});

test('an unscoped handoff keeps the original destination across a release and hub change', async () => {
  const review = envelope('pin-owner');
  const owner = { profileId: 'hub-a', managerId: 'work', retryAt() {} };
  assert.equal(await store.stageShareHandoff(ctx, review), true);
  const first = await store.claimPendingShareHandoff(ctx, review.token, owner);
  assert.equal(await first.release(), true);
  const retry = await store.claimPendingShareHandoff(ctx, review.token, { ...owner, profileId: 'hub-b', managerId: 'other' });
  assert.equal(retry.envelope.targetProfileId, owner.profileId);
  assert.equal(retry.envelope.targetManagerId, owner.managerId);
  assert.equal(await retry.acknowledge(), true);
});

test('a crashed reader can be replaced; neither its release nor its acknowledgement can finish the new claim', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.now() });
  const review = { ...envelope('crash'), targetProfileId: 'hub-a' };
  assert.equal(await store.stageShareHandoff(ctx, review), true);
  const stale = await store.claimPendingShareHandoff(ctx, review.token);
  const retryAt = [];
  const busy = await store.claimPendingShareHandoff(ctx, review.token, { retryAt: deadline => retryAt.push(deadline) });
  assert.equal(busy, undefined);
  assert.deepEqual(retryAt, [stale.until]);
  t.mock.timers.tick(stale.until - Date.now());
  const next = await store.claimPendingShareHandoff(ctx, review.token);
  assert.deepEqual(next.envelope, review);
  assert.equal(await stale.release(), false);
  assert.equal(await stale.acknowledge(), false);
  assert.equal(await store.claimPendingShareHandoff(ctx, review.token), undefined);
  assert.equal(await next.acknowledge(), true);
});

// Load the actual route and model methods without booting ArkUI or the rest of the app.
function etsSection(file, start, end) {
  const source = readFileSync(new URL(`../entry/src/main/ets/${file}.ets`, import.meta.url), 'utf8');
  const from = source.indexOf(start);
  const to = end ? source.indexOf(end, from) : source.length;
  assert.ok(from >= 0 && to > from);
  return source.slice(from, to).replace(/^export /gm, '');
}

function shareRuntime() {
  const code = etsSection('models/ClientBootstrap', 'export class PendingContinuationDraft', 'export type WidgetTodoToggleResult') +
    'class Client { ' + etsSection('models/ClientModel', '  receiveShareHandoff(', '  setPendingShareTodo(') + ' }' +
    etsSection('pages/IndexRouteHelpers', 'export async function runIndexApplyShareHandoff');
  const { Client, apply } = new Function('ChatDraft', 'ChatDraftStore', 'utf8Bytes', 'util', stripTypeScriptTypes(code) +
    '\nreturn { Client, apply: runIndexApplyShareHandoff };')(ChatDraft, ChatDraftStore, Buffer.byteLength, { generateRandomUUID: () => crypto.randomUUID() });
  return { Client, apply };
}

test('failed target preparation and failed persistence both permit retry; only a durable save consumes the WAL', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.now() });
  const { Client, apply } = shareRuntime();
  const saved = Promise.withResolvers();
  const records = new Map();
  const localStore = {
    revision: () => 0, accepts: () => true, get: async key => records.get(key),
    async updateRecords() { throw new Error('disk full'); }
  };
  const model = Object.assign(new Client(), {
    profile: { id: 'hub-a', manager: 'mgr-1' }, mainId: 'main', selected: { id: 'main', kind: 'conversation' },
    messaging: { flushDeferredWithdrawnRestore() {} }, draftRevision: 'original', pairingRevision: () => 0,
    pendingShareHandoffRevision: 0, draft: 'Earlier', section: 0, scope: () => 'hub-a', connectionGeneration: () => 1,
    prepareShareHandoffTarget: async () => { throw new Error('temporarily offline'); },
    local: localStore, target: () => 'main'
  });
  const host = { currentModel: () => model, closeDrawerOverlays() {}, clearStackAndSave() {} };
  const review = { ...envelope('prepare'), targetProfileId: 'hub-a', targetManagerId: 'mgr-1', draftText: 'Review me' };
  assert.equal(await store.stageShareHandoff(ctx, review), true);
  const attempt = async () => {
    const claim = await store.claimPendingShareHandoff(ctx, review.token);
    assert.ok(claim);
    assert.equal(model.receiveShareHandoff(claim), true);
    await apply(host, model.consumePendingShareHandoff());
    return claim;
  };
  await attempt();
  assert.equal(model.draft, 'Earlier');
  assert.equal(JSON.parse(wal()).token, review.token);
  model.prepareShareHandoffTarget = async () => true;
  await attempt();
  await new Promise(setImmediate);
  assert.equal(model.error, 'cache_unavailable');
  assert.equal(model.draft, 'Earlier');
  assert.equal(model.draftRevision, 'original');
  assert.equal(model.draftLoading, false);
  assert.equal(JSON.parse(wal()).token, review.token);
  localStore.updateRecords = async (key, epoch, values, deletions, current) => {
    await saved.promise;
    assert.ok(current());
    for (const [k, v] of values) records.set(k, v);
  };
  const saving = await attempt();
  assert.equal(model.draft, 'Earlier');
  assert.equal(model.draftRevision, 'original');
  assert.equal(model.draftLoading, true);
  assert.equal(JSON.parse(wal()).token, review.token);
  assert.equal(await store.claimPendingShareHandoff(ctx, review.token), undefined);
  runtime.failKey = flow.SHARE_HANDOFF_CONSUMED_KEY;
  saved.resolve();
  await new Promise(setImmediate);
  assert.equal(model.draft, 'Earlier\n\nReview me');
  assert.equal(model.draftLoading, false);
  assert.equal(JSON.parse(records.get('draft:main')).text, model.draft);
  assert.equal(JSON.parse(records.get('draft:main')).revision, model.draftRevision);
  assert.equal(records.get('share-receipt:hub-a'), review.token);
  assert.equal(JSON.parse(wal()).token, review.token);
  // After a successful save and failed acknowledgement, a cleared composer must stay clear.
  runtime.failKey = '';
  model.draft = '';
  records.delete('draft:main');
  assert.equal(await store.claimPendingShareHandoff(ctx, review.token), undefined);
  t.mock.timers.tick(saving.until - Date.now());
  runtime.failKey = flow.SHARE_HANDOFF_CONSUMED_KEY;
  const replay = await attempt();
  runtime.failKey = '';
  assert.equal(await store.claimPendingShareHandoff(ctx, review.token), undefined);
  t.mock.timers.tick(replay.until - Date.now());
  await attempt();
  assert.equal(model.draft, '');
  assert.equal(records.has('draft:main'), false);
  assert.equal(wal(), '');
  assert.equal(await store.stageShareHandoff(ctx, review), false);
});

test('a committed share follows a retained draft across reconnect but not a replacement chat, edit or pairing', async () => {
  const { Client } = shareRuntime();
  for (const change of ['reconnect', 'chat', 'edit', 'pairing', 'loading']) {
    const saved = Promise.withResolvers();
    const local = { revision: () => 0, accepts: () => true, updateRecords: () => saved.promise };
    const model = Object.assign(new Client(), {
      local, scope: () => 'owner', target: () => model.chat, pairingRevision: () => model.pairing,
      selectionGeneration: 1, chat: 'main', pairing: 1, draft: 'Before', draftRevision: 'original'
    });
    const claim = { envelope: envelope('retained'), until: Date.now() + 60000, acknowledge: async () => true };
    const saving = model.persistShareDraft(claim, 'Merged');
    model.selectionGeneration++;
    model.draftLoading = change === 'loading';
    if (change === 'chat') model.chat = 'other';
    if (change === 'edit') model.draftRevision = 'edited';
    if (change === 'pairing') model.pairing++;
    saved.resolve();
    await saving;
    assert.equal(model.draft, change === 'reconnect' ? 'Merged' : 'Before', change);
    assert.equal(model.draftLoading, change === 'loading', change);
  }
});

test('withdrawal reconciles a committed SQLite receipt even after failed acknowledgement and lease expiry', async t => {
  t.mock.timers.enable({ apis: ['Date'], now: Date.now() });
  const localStore = new LocalStore();
  await localStore.open(ctx);
  t.after(() => localStore.close());
  const review = envelope('receipt');
  assert.equal(await store.stageShareHandoff(ctx, review), true);
  const claim = await store.claimPendingShareHandoff(ctx, review.token, reader);
  const scope = JSON.stringify([reader.profileId, reader.managerId]);
  const draft = Object.assign(new ChatDraft(), { text: 'Saved once', revision: 'accepted' });
  await new ChatDraftStore(localStore).saveShare('main', draft, scope, review.token, claim.until);
  runtime.failKey = flow.SHARE_HANDOFF_CONSUMED_KEY;
  try {
    assert.equal(await claim.acknowledge(), false);
    assert.equal(await store.cancelShareHandoff(ctx, review.token), 'retry');
    assert.equal(JSON.parse(wal()).token, review.token);
  } finally { runtime.failKey = ''; }
  t.mock.timers.tick(claim.until - Date.now() + 1);
  assert.equal(await store.cancelShareHandoff(ctx, review.token), 'delivered');
  assert.equal(wal(), '');
  assert.equal(await store.cancelShareHandoff(ctx, review.token), 'delivered');
  assert.equal(await store.stageShareHandoff(ctx, review), false);
});

test('a foreground reader reclaims its own expired lease after slow chat load, but not an expired review', async t => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  const { Client } = shareRuntime();
  const client = Object.assign(new Client(), {
    profile: { id: reader.profileId, manager: reader.managerId }, profiles: [{ id: reader.profileId }],
    workspaceStatus: () => 'offline', ready: true, pendingShareHandoffRevision: 0,
    local: { get: async () => '' }, scope: () => 'hub-a', draft: '', draftLoading: true,
    mainId: 'main', selected: { id: 'main', kind: 'conversation' }
  });
  const source = 'class Ability { ' + etsSection('entryability/EntryAbility', '  private consumeShareHandoffOnResume(',
    '  onWindowStageCreate(') + ' }';
  const Ability = new Function('client', 'claimPendingShareHandoff', stripTypeScriptTypes(source) + '\nreturn Ability;')(
    client, store.claimPendingShareHandoff);
  const ability = Object.assign(new Ability(), { context: ctx, visible: true, shareLeaseTimer: -1 });
  client.demo = true;
  assert.equal(await store.stageShareHandoff(ctx, envelope('demo')), true);
  ability.consumeShareHandoffOnResume();
  await new Promise(setImmediate);
  assert.equal(wal(), '');
  client.demo = false;
  for (const expired of [false, true]) {
    const review = envelope(expired ? 'expired-load' : 'slow-load');
    assert.equal(await store.stageShareHandoff(ctx, review), true);
    ability.consumeShareHandoffOnResume();
    await new Promise(setImmediate);
    const first = client.consumePendingShareHandoff();
    assert.equal(await client.setPendingShareDraft(first, 'Review'), 'staged');
    assert.equal(client.consumePendingShareDraftNow(), false);
    t.mock.timers.tick((expired ? review.expiresAtMs : first.until) - Date.now());
    client.draftLoading = false;
    assert.equal(client.consumePendingShareDraftNow(), false);
    await new Promise(setImmediate);
    t.mock.timers.tick(1);
    await new Promise(setImmediate);
    const next = client.consumePendingShareHandoff();
    if (expired) {
      assert.equal(next, undefined);
      assert.equal(ability.shareLeaseTimer, -1);
      await store.claimPendingShareHandoff(ctx, review.token, reader);
    } else {
      assert.equal(next.envelope.token, review.token);
      assert.ok(next.until > first.until);
      assert.equal(await next.acknowledge(), true);
    }
    assert.equal(wal(), '');
    client.draftLoading = true;
  }
});

test('failed launch withdrawal must be confirmed before the sheet can mint a new token', async () => {
  const source = 'class Sheet { ' + etsSection('pages/ShareSheetPage', '  private async withdrawLaunch(',
    '  private async handlePrimaryAction(') + ' }';
  const launches = [];
  let minted = 0;
  const deps = { ...store, buildShareHandoffEnvelope: flow.buildShareHandoffEnvelope, tr: key => key,
    util: { generateRandomUUID: () => `launch-${++minted}` } };
  const Sheet = new Function(...Object.keys(deps), stripTypeScriptTypes(source) + '\nreturn Sheet;')(...Object.values(deps));
  const sheet = Object.assign(new Sheet(), {
    alive: true, draftInput: 'First', shareState: flow.createInitialShareExtensionState(flow.normalizeIncomingShare(mixed)),
    terminateSession(ok) { assert.equal(ok, true); },
    hostContext: { ...ctx, async startAbility(want) {
      launches.push(want.parameters.personaShareHandoffToken);
      if (launches.length === 1) {
        runtime.failKey = flow.SHARE_HANDOFF_WAL_KEY;
        throw new Error('launch failed');
      }
    } }
  });
  await sheet.openPersonaWithStagedHandoff();
  sheet.draftInput = 'Edited';
  await sheet.openPersonaWithStagedHandoff();
  assert.equal(minted, 1);
  assert.equal(JSON.parse(wal()).token, 'launch-1');
  runtime.failKey = '';
  await sheet.openPersonaWithStagedHandoff();
  assert.deepEqual(launches, ['launch-1', 'launch-2']);
  assert.equal(JSON.parse(wal()).draftText, 'Edited');
  assert.equal(await store.cancelShareHandoff(ctx, 'launch-2'), 'withdrawn');
});

test('failed launches release their own slot but cannot cancel a newer review', async () => {
  assert.equal(await store.stageShareHandoff(ctx, envelope('launch')), true);
  await store.cancelShareHandoff(ctx, 'launch');
  assert.equal(wal(), '');
  assert.equal(await store.stageShareHandoff(ctx, envelope('retry')), true);
  assert.equal(await store.cancelShareHandoff(ctx, 'launch'), 'withdrawn');
  const retry = await store.claimPendingShareHandoff(ctx, 'retry', reader);
  assert.equal(retry.envelope.token, 'retry');
  assert.equal(await retry.acknowledge(), true);
});

test('cancelShareHandoff reserves a cancel lease before reading receipts and terminates cleanly on empty or expired WAL', async t => {
  const localStore = new LocalStore();
  await localStore.open(ctx);
  t.after(() => localStore.close());

  // 1. Empty WAL (e.g. cleared by Hub forget) must terminate as withdrawn rather than retrying forever.
  assert.equal(wal(), '');
  assert.equal(await store.cancelShareHandoff(ctx, 'vanished-token'), 'withdrawn');

  // 2. Expired WAL without a receipt clears cleanly as withdrawn; with a receipt reconciles to delivered.
  const now = Date.now();
  const put = db.prepare('INSERT OR REPLACE INTO widget_kv(k,v) VALUES (?, ?)');
  const expiredUnreceipted = {
    ...envelope('expired-unreceipted'),
    targetProfileId: 'hub-1',
    createdAtMs: now - flow.SHARE_HANDOFF_TTL_MS,
    expiresAtMs: now
  };
  put.run(flow.SHARE_HANDOFF_WAL_KEY, JSON.stringify(expiredUnreceipted));
  assert.equal(await store.cancelShareHandoff(ctx, 'expired-unreceipted'), 'withdrawn');
  assert.equal(wal(), '');

  const expiredReceipted = {
    ...envelope('expired-receipted'),
    targetProfileId: 'hub-1',
    targetManagerId: '',
    createdAtMs: now - flow.SHARE_HANDOFF_TTL_MS,
    expiresAtMs: now
  };
  put.run(flow.SHARE_HANDOFF_WAL_KEY, JSON.stringify(expiredReceipted));
  const receiptScope = JSON.stringify(['hub-1', '']);
  await new ChatDraftStore(localStore).saveShare('main', Object.assign(new ChatDraft(), { text: 'Saved', revision: 'r1' }),
    receiptScope, 'expired-receipted', now + 60000);
  // Running claimPendingShareHandoff BEFORE cancelShareHandoff must still reconcile the receipt as delivered!
  assert.equal(await store.claimPendingShareHandoff(ctx, '', reader), undefined);
  assert.equal(wal(), '');
  assert.equal(await store.cancelShareHandoff(ctx, 'expired-receipted'), 'delivered');

  // 3. Cancellation lease blocks concurrent reader claims while persona.db is being checked.
  const raced = { ...envelope('raced-cancel'), targetProfileId: 'hub-1', targetManagerId: '' };
  assert.equal(await store.stageShareHandoff(ctx, raced), true);
  let readerResult = 'uncalled';
  const origGet = LocalStore.prototype.get;
  LocalStore.prototype.get = async function(key) {
    if (key === 'share-receipt:' + receiptScope) {
      readerResult = await store.claimPendingShareHandoff(ctx, 'raced-cancel', reader);
    }
    return origGet.call(this, key);
  };
  try {
    assert.equal(await store.cancelShareHandoff(ctx, 'raced-cancel'), 'withdrawn');
    assert.equal(readerResult, undefined);
    assert.equal(wal(), '');
  } finally {
    LocalStore.prototype.get = origGet;
  }

  // 4. Markdown table pipe boundary cannot exempt an adjacent local private path.
  const tableDraft = '|https://example.com/help|/Users/alice/private.txt|';
  assert.equal(continuation.containsSensitiveContinuationText(tableDraft), true);
  assert.equal(continuation.containsSensitiveContinuationText('|https://example.com/users/alice|notes|'), false);
});

test('expired WAL and old consume markers are evicted, forged timestamps and unsafe arrays never stage', async () => {
  const now = Date.now();
  const expired = { ...envelope('expired'), createdAtMs: now - flow.SHARE_HANDOFF_TTL_MS, expiresAtMs: now };
  const put = db.prepare('INSERT OR REPLACE INTO widget_kv(k,v) VALUES (?, ?)');
  put.run(flow.SHARE_HANDOFF_WAL_KEY, JSON.stringify(expired));
  put.run(flow.SHARE_HANDOFF_CONSUMED_KEY, JSON.stringify([{ token: 'old', consumedAtMs: now - flow.SHARE_HANDOFF_CONSUMED_TTL_MS }]));
  assert.equal(await store.claimPendingShareHandoff(ctx), undefined);
  assert.equal(wal(), '');
  assert.equal(db.prepare('SELECT v FROM widget_kv WHERE k=?').get(flow.SHARE_HANDOFF_CONSUMED_KEY).v, '[]');
  for (const change of [expired, { expiresAtMs: now + 86400000 }, { mediaUris: [pdf, pdf] }, { mediaUris: [photo, 'fd://7'] },
    { mediaUris: Array(9).fill(photo) }, { mediaUris: ['file://docs/../private'] }, { targetSessionId: 'orphan' }]) {
    assert.equal(await store.stageShareHandoff(ctx, { ...envelope('invalid'), ...change }), false);
  }
});

test('sandbox checks cover intermediate and leaf symlinks, oversize, foreign roots and replacement before consume', async () => {
  const file = { ...envelope('sandbox'), mediaUris: [local] };
  for (const link of [ctx.filesDir + '/review', ctx.filesDir + '/review/page.png']) {
    runtime.link = link;
    assert.equal(await store.stageShareHandoff(ctx, file), false);
  }
  runtime.link = '';
  runtime.size = access.MAX_SHARE_FILE_BYTES + 1;
  assert.equal(await store.stageShareHandoff(ctx, file), false);
  runtime.size = 128;
  assert.equal(await store.stageShareHandoff(ctx, { ...file, mediaUris: [local.replace('/files/', '/preferences/')] }), false);
  assert.equal(await store.stageShareHandoff(ctx, file), true);
  runtime.link = ctx.filesDir + '/review';
  assert.equal(await store.claimPendingShareHandoff(ctx, file.token, reader), undefined);
  assert.equal(wal(), '');
  runtime.link = '';
});

test('receiver catches synchronous SDK errors and closes every grant including the file over budget', async () => {
  const want = { parameters: { text: 'Review' } };
  assert.equal((await ShareReceiver.parseWant(want)).text, 'Review');
  runtime.system.getSharedData = async () => ({ getRecords: () => mixed });
  assert.equal((await ShareReceiver.readPayload(want)).mediaUris.length, 2);
  runtime.size = access.MAX_SHARE_FILE_BYTES + 1;
  assert.equal((await ShareReceiver.readPayload(want)).hasContent, false);
  assert.equal(runtime.closed, 3);
  runtime.size = access.MAX_SHARE_FILE_BYTES;
  assert.equal(await access.validProviderBatch([photo, pdf, photo.replace('/1/', '/2/')]), false);
  assert.equal(runtime.closed, 6);
  runtime.size = 128;
  runtime.system.getSharedData = async () => ({ getRecords: () => Array(17).fill(mixed[0]) });
  assert.equal((await ShareReceiver.readPayload(want)).hasContent, false);
});

test('mixed-case app authority and authority-free sandbox spellings denote a single file', () => {
  const bundle = 'org.Example.App';
  const qualified = local.replace(ctx.applicationInfo.name, bundle);
  const bare = local.replace(ctx.applicationInfo.name, '');
  for (const uri of [qualified, bare]) assert.ok(access.validHandoffFiles([uri], bundle, [ctx.filesDir]));
  assert.equal(access.validHandoffFiles([qualified, bare], bundle, [ctx.filesDir]), false);
});

test('outgoing provider and sandbox descriptors share one budget before any SharedData is created', t => {
  native.nativeHarmonyShare.resolveWindowId({ getHostContext: () => ctx, getWindowName: () => 'main' });
  const created = t.mock.method(runtime.system, 'SharedData');
  const closed = t.mock.method(runtime.files, 'closeSync');
  const build = uris => native.buildMultiRecordSharedData(share.buildMultiRecordShareBundle(false, 'Review', '', '',
    uris.map(uri => ({ uri, utd: 'general.file' })), ctx.applicationInfo.name));
  runtime.size = access.MAX_SHARE_FILE_BYTES + 1;
  assert.equal(native.buildFileSharedData('image/png', photo, 'Review'), undefined);
  runtime.size = access.MAX_SHARE_FILE_BYTES;
  assert.equal(build([photo, pdf, photo.replace('/1/', '/2/')]), undefined);
  assert.equal(build([local, photo, pdf]), undefined);
  assert.equal(closed.mock.callCount(), 6);
  assert.equal(created.mock.callCount(), 0);
  assert.equal(build([photo, local]).records.length, 2);
  t.mock.method(runtime.files, 'statSync', () => { throw new Error('grant lost'); });
  assert.equal(native.buildFileSharedData('image/png', photo, 'Review'), undefined);
  assert.equal(closed.mock.callCount(), 8);
  assert.equal(created.mock.callCount(), 1);
  runtime.size = 128;
});

test('stale callbacks cannot invoke providers in the background or after resume; pending results are fenced', async () => {
  const controller = native.nativeHarmonyShare;
  const deliveries = [];
  const destination = { async share(data) { deliveries.push(data); }, async reject() {} };
  const gate = Promise.withResolvers();
  let calls = 0;
  controller.register('chat', 7, async () => { calls++; return gate.promise; });
  const stale = events[0].cb;
  stale(destination);
  controller.suspend();
  stale(destination);
  controller.resume();
  stale(destination);
  gate.resolve({ data: 'obsolete' });
  await new Promise(setImmediate);
  assert.equal(calls, 1);
  assert.deepEqual(deliveries, []);
  controller.register('chat', 7, async () => ({ data: 'current' }));
  events.at(-1).cb(destination);
  await new Promise(setImmediate);
  assert.deepEqual(deliveries, ['current']);
  controller.unregisterAll();
  assert.equal(controller.listenerCount(), 0);
});

test('native file export validates the live sandbox, and absent or throwing capabilities fail closed', async () => {
  const controller = native.nativeHarmonyShare;
  controller.resolveWindowId({ getHostContext: () => ctx, getWindowName: () => 'main' });
  assert.ok(native.buildFileSharedData('image/png', local, 'Review'));
  runtime.link = ctx.filesDir + '/review';
  assert.equal(native.buildFileSharedData('image/png', local, 'Review'), undefined);
  runtime.link = '';
  globalThis.canIUse = cap => cap === 'SystemCapability.Collaboration.HarmonyShare';
  assert.equal(native.buildTextSharedData('Review', 'hello'), undefined);
  for (const capability of [() => false, () => { throw new Error('unavailable'); }]) {
    globalThis.canIUse = capability;
    assert.equal(native.buildTextSharedData('Review', 'hello'), undefined);
    assert.equal(await store.stageShareHandoff(ctx, envelope('unavailable')), false);
    controller.register('unsupported', 1, async () => ({}));
    assert.equal(controller.listenerCount(), 0);
  }
  globalThis.canIUse = () => true;
  controller.unregisterAll();
});
