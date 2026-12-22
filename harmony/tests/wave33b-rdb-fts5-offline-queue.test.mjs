import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const nativeXorCalls = [];
const socketWrites = [];
const toastErrors = [];

const sdkState = {
  archiveFactory: undefined,
  nativeXorBackend: undefined
};

function createSqliteAdapter(db, options = {}) {
  return {
    async executeSql(sql, bindArgs = []) {
      if (options.disableFts5 && /USING\s+fts5/i.test(sql)) {
        throw new Error('fts5_unavailable');
      }
      if (!bindArgs || bindArgs.length === 0) {
        db.exec(sql);
        return;
      }
      db.prepare(sql).run(...bindArgs);
    },
    async querySql(sql, bindArgs = []) {
      if (options.disableFts5 && /archive_fts/i.test(sql)) {
        throw new Error('fts5_unavailable');
      }
      const rows = db.prepare(sql).all(...(bindArgs || []));
      let index = -1;
      const valuesAt = (row) => (row ? Object.values(row) : []);
      return {
        goToFirstRow() {
          if (rows.length === 0) return false;
          index = 0;
          return true;
        },
        goToNextRow() {
          if (index + 1 >= rows.length) return false;
          index += 1;
          return true;
        },
        getString(col) {
          const vals = valuesAt(rows[index]);
          const v = vals[col];
          return v === null || v === undefined ? '' : String(v);
        },
        getLong(col) {
          const vals = valuesAt(rows[index]);
          const v = vals[col];
          return typeof v === 'number' ? Math.trunc(v) : Number(v || 0);
        },
        close() {}
      };
    },
    beginTransaction() {
      db.exec('BEGIN IMMEDIATE');
    },
    commit() {
      db.exec('COMMIT');
    },
    rollBack() {
      db.exec('ROLLBACK');
    },
    async close() {
      db.close();
    }
  };
}

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_screen_video.so') {
      return { url: 'w33b-stub:screen-video-so', shortCircuit: true };
    }
    if (specifier === 'libpersona_core_ohos.so' || specifier === 'libpersona_ssh.so') {
      return { url: 'w33b-stub:empty-so', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w33b-kit:' + specifier, shortCircuit: true };
    }
    if (specifier === '../design/Strings') return { url: 'w33b-stub:strings', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w33b-stub:haptics', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'w33b-stub:toast', shortCircuit: true };
    if (specifier === '../platform/SessionSnapshotWorker') return { url: 'w33b-stub:snapshot-worker', shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      const realTargets = [
        './Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore',
        './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        './AgentAttention', './SessionArchive', './SessionRelations',
        '../platform/IndexedArchiveStore', '../platform/HubTransport', '../platform/LocalStore'
      ];
      if (realTargets.includes(specifier) || specifier.startsWith('../core/')) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'w33b-client-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../design/Strings') return { url: 'w33b-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w33b-stub:haptics', shortCircuit: true };
      if (specifier === './ToastCenter') return { url: 'w33b-stub:toast', shortCircuit: true };
      if (specifier === '../platform/SessionSnapshotWorker') return { url: 'w33b-stub:snapshot-worker', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView') return { url: 'w33b-client-stub:../platform/NativeLiveView', shortCircuit: true };
      if (specifier === '../platform/NativeNotifications') return { url: 'w33b-client-stub:../platform/NativeNotifications', shortCircuit: true };
      if (specifier === '../platform/NativeFormSync') return { url: 'w33b-client-stub:../platform/NativeFormSync', shortCircuit: true };
      if (specifier === './SshTunnel') return { url: 'w33b-client-stub:./SshTunnel', shortCircuit: true };
      if (specifier === './KnowledgeRecording') return { url: 'w33b-client-stub:./KnowledgeRecording', shortCircuit: true };
      if (specifier === './DeviceLook') return { url: 'w33b-client-stub:./DeviceLook', shortCircuit: true };
      if (specifier === './ConversationTopicsStore') return { url: 'w33b-client-stub:./ConversationTopicsStore', shortCircuit: true };
      if (specifier === './ChatAttachments') return { url: 'w33b-client-stub:./ChatAttachments', shortCircuit: true };
      if (specifier === './SessionWorkspace') return { url: 'w33b-client-stub:./SessionWorkspace', shortCircuit: true };
      if (specifier === './TranscriptModel') return { url: 'w33b-client-stub:./TranscriptModel', shortCircuit: true };
      if (/\.(?:ts|ets)$/.test(specifier)) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w33b-stub:screen-video-so') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export default undefined;'
      };
    }
    if (url === 'w33b-stub:empty-so') {
      return { format: 'module', shortCircuit: true, source: 'export default {};' };
    }
    if (url === 'w33b-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export const tr = k => k; export const trError = k => k; export const Strings = { refresh() {} };' };
    }
    if (url === 'w33b-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };' };
    }
    if (url === 'w33b-stub:toast') {
      return { format: 'module', shortCircuit: true, source: 'export const toastCenter = { error(m) { globalThis.__w33bToasts.push(m); }, success() {}, show() {} };' };
    }
    if (url === 'w33b-stub:snapshot-worker') {
      return { format: 'module', shortCircuit: true, source: 'export async function packSessionSnapshot(s, c, h) { return JSON.stringify({ sessions: s, conversations: c, heldActions: h }); }' };
    }
    if (url === 'w33b-kit:@kit.ArkData') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const relationalStore = {
            SecurityLevel: { S2: 2, S3: 3 },
            ConflictResolution: { ON_CONFLICT_REPLACE: 3 },
            async getRdbStore(_ctx, config) {
              if (globalThis.__w33bArchiveFactory) return globalThis.__w33bArchiveFactory(config.name);
              const data = new Map();
              return {
                async executeSql(sql, args = []) {
                  if (sql.startsWith('CREATE TABLE')) return;
                  if (sql.startsWith('INSERT OR REPLACE INTO client_state')) data.set(args[0], args[1]);
                  else if (sql.startsWith('DELETE FROM client_state WHERE key = ? AND value = ?')) {
                    if (data.get(args[0]) === args[1]) data.delete(args[0]);
                  } else if (sql.startsWith('DELETE FROM client_state WHERE key = ?')) data.delete(args[0]);
                },
                async insert(_t, row) { data.set(row.key, row.value); },
                async querySql(sql, args = []) {
                  let rows = [];
                  if (sql === 'SELECT key FROM client_state') rows = Array.from(data.keys()).map(k => [k]);
                  else if (sql.startsWith('SELECT value FROM client_state WHERE key = ?')) {
                    if (data.has(args[0])) rows = [[data.get(args[0])]];
                  }
                  let idx = -1;
                  return {
                    goToFirstRow() { if (!rows.length) return false; idx = 0; return true; },
                    goToNextRow() { if (idx + 1 >= rows.length) return false; idx++; return true; },
                    getString(i) { return rows[idx]?.[i] ?? ''; },
                    close() {}
                  };
                },
                async beginTransaction() {},
                async commit() {},
                async rollBack() {},
                async close() {}
              };
            }
          };
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
        `
      };
    }
    if (url === 'w33b-kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: (enc, opts) => ({ decodeToString: b => new TextDecoder(enc, opts).decode(b) }) },
            Base64Helper: class { encodeToStringSync(b) { return Buffer.from(b).toString('base64'); } },
            generateRandomUUID: () => crypto.randomUUID()
          };
        `
      };
    }
    if (url === 'w33b-kit:@kit.CryptoArchitectureKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const cryptoFramework = {
            createRandom() {
              return {
                async generateRandom(n) {
                  return { data: new Uint8Array(Array.from({ length: n }, (_, i) => (i + 1) * 17 & 0xff)) };
                }
              };
            },
            createMd() {
              return { updateSync() {}, digestSync() { return { data: new Uint8Array(32) }; }, async update() {}, async digest() { return { data: new Uint8Array(20) }; } };
            }
          };
        `
      };
    }
    if (url.startsWith('w33b-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export const common = {};
          export const cert = { EncodingFormat: { FORMAT_DER: 0, FORMAT_PEM: 1 } };
          export const connection = {};
          export const socket = {};
          export const rcp = { createSession() { return { cancel() {}, close() {} }; } };
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionName: '1.0.0', versionCode: 1000000 }) };
          export const i18n = { getSystemLanguage: () => 'en-US', System: { setAppPreferredLanguage() {} } };
          export const deviceInfo = { osFullName: '5.0', sdkApiVersion: 26 };
        `
      };
    }
    if (url.startsWith('w33b-client-stub:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} static suppressStoredSnapshot() {} static async commitStoredSnapshot() {} }
          export function clearImagePreviews() {}
          export const nativeNotifications = { async initialize() {}, async clear() {}, features() { return ['elicitation']; }, receive() {} };
          export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
          export function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
          export const replyTranslationStore = { pauseAll() {}, resumeAll() {}, resetAll() {}, async loadLocalPrefs() {} };
          export class ReplyTranslationOwner {}
          export class SessionWorkspace {}
          export class TranscriptModel { async open() {} close() {} }
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.__w33bToasts = toastErrors;
globalThis.__w33bArchiveFactory = undefined;

const archiveSearchCore = await import('../entry/src/main/ets/core/OfflineArchiveSearch.ts');
const backpressureCore = await import('../entry/src/main/ets/core/TransportBackpressure.ts');
const outboxCore = await import('../entry/src/main/ets/core/OfflineOutboxQueue.ts');
const domainCore = await import('../entry/src/main/ets/core/Domain.ts');
const { isHubStateKey } = await import('../entry/src/main/ets/core/StorageOwnership.ts');

const { IndexedArchiveStore, setIndexedArchiveRdbFactoryForTest } = await import('../entry/src/main/ets/platform/IndexedArchiveStore.ets');
const { HubTransport, EndpointConfig, HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { NativeScreenVideo, setNativeScreenVideoBackendForTest } = await import('../entry/src/main/ets/platform/NativeScreenVideo.ets');
const { LocalStore } = await import('../entry/src/main/ets/platform/LocalStore.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ChatDraftStore, ChatOutboxEntry } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const createClient = testFixture(ClientModel, stopClientTimers);
const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

function unmaskWsFrame(buf) {
  const bytes = new Uint8Array(buf);
  const opcode = bytes[0] & 0x0f;
  const masked = (bytes[1] & 0x80) !== 0;
  let len = bytes[1] & 0x7f;
  let offset = 2;
  if (len === 126) {
    len = (bytes[2] << 8) | bytes[3];
    offset = 4;
  } else if (len === 127) {
    len = (bytes[6] << 24) | (bytes[7] << 16) | (bytes[8] << 8) | bytes[9];
    offset = 10;
  }
  assert.equal(masked, true, 'client frame must be masked');
  const mask = bytes.subarray(offset, offset + 4);
  offset += 4;
  const payload = new Uint8Array(len);
  for (let i = 0; i < len; i++) {
    payload[i] = bytes[offset + i] ^ mask[i & 3];
  }
  return { opcode, payload };
}

test('OfflineArchiveSearch: scope isolation, FTS5 query building, LIKE escaping, and snippet ranking', () => {
  const s1 = archiveSearchCore.buildArchiveScope('hub1', 'mgr1', 0);
  const s10 = archiveSearchCore.buildArchiveScope('hub10', 'mgr1', 0);
  assert.equal(archiveSearchCore.archiveScopeBelongsToHub(s1, 'hub1'), true);
  assert.equal(archiveSearchCore.archiveScopeBelongsToHub(s10, 'hub1'), false);
  assert.deepEqual(archiveSearchCore.parseArchiveScope(s1), { hubId: 'hub1', managerId: 'mgr1', epoch: 0 });

  assert.deepEqual(archiveSearchCore.tokenizeArchiveQuery('Deploy: "Fix" (auth_v2) 离线队列!'), [
    'deploy', 'fix', 'auth_v2', '离线队列'
  ]);
  assert.equal(
    archiveSearchCore.buildFts5MatchQuery('deploy 离线'),
    '"deploy"* AND "离线"'
  );
  assert.equal(archiveSearchCore.escapeSqlLikeTerm('100%_test\\path'), '100\\%\\_test\\\\path');
  assert.deepEqual(archiveSearchCore.buildLikePatterns('100%_test\\path'), ['%100%', '%\\_test%', '%path%']);

  const ranked = archiveSearchCore.rankArchiveHits([
    {
      scope: s1, kind: 'message', refId: 'm1', chatKey: 'c1',
      title: 'Weekly Notes', body: 'Reviewed deploy checklist and auth_v2 rollout plan.', timestamp: 1000
    },
    {
      scope: s1, kind: 'conversation', refId: 'c2', chatKey: 'c2',
      title: 'Deploy Hotfix', body: 'Quick deploy fix for auth_v2', timestamp: 2000
    }
  ], 'deploy auth_v2', 10, 3000);
  assert.equal(ranked.length, 2);
  assert.equal(ranked[0].refId, 'c2');
  assert.ok(ranked[0].ranges.length >= 1);
  assert.ok(ranked[1].snippet.includes('deploy'));

  // Surrogate pairs must never be split in half when slicing snippets
  const hasLoneSurrogate = (s) => {
    for (let i = 0; i < s.length; i++) {
      const c = s.charCodeAt(i);
      if (c >= 0xd800 && c <= 0xdbff) {
        const next = i + 1 < s.length ? s.charCodeAt(i + 1) : 0;
        if (next < 0xdc00 || next > 0xdfff) return true;
        i++;
      } else if (c >= 0xdc00 && c <= 0xdfff) {
        return true;
      }
    }
    return false;
  };
  const emojiText = 'a' + '😀'.repeat(30) + ' needle ' + '🚀'.repeat(30);
  const emojiSnippet = archiveSearchCore.extractArchiveSnippet(emojiText, ['needle'], 40);
  assert.equal(hasLoneSurrogate(emojiSnippet.snippet), false, 'snippet must not split UTF-16 surrogate pairs');
  assert.ok(emojiSnippet.snippet.includes('needle'));

  // Highlight ranges must align to original UTF-16 indices even when toLowerCase() expands length (e.g. Turkish İ U+0130)
  const dottedText = 'İİİ deploy İ';
  const dottedRanges = archiveSearchCore.archiveHitSearchRanges(dottedText, ['deploy']);
  assert.deepEqual(dottedRanges, [[4, 10]]);
  assert.equal(dottedText.slice(dottedRanges[0][0], dottedRanges[0][1]), 'deploy');

  // rankArchiveHits must not collide distinct chatKey/refId pairs that contain '|'
  const pipeRanked = archiveSearchCore.rankArchiveHits([
    { scope: s1, kind: 'message', refId: 'c', chatKey: 'a|b', title: 'Alpha', body: 'deploy one', timestamp: 1000 },
    { scope: s1, kind: 'message', refId: 'b|c', chatKey: 'a', title: 'Beta', body: 'deploy two', timestamp: 2000 }
  ], 'deploy', 10, 3000);
  assert.equal(pipeRanked.length, 2);
});

test('IndexedArchiveStore: real SQLite WAL + FTS5 search, scope isolation, purgeHub, clearOnDemo, and retention cap', async () => {
  const sqliteDb = new DatabaseSync(':memory:');
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(sqliteDb));

  const store = new IndexedArchiveStore('persona_archive.db');
  await store.open();
  try {
    assert.equal(store.isOpen(), true);
    assert.equal(store.isFts5Available(), true);

    const scopeHub1Mgr1 = store.scopeFor('hub1', 'mgr1');
    const scopeHub1Mgr2 = store.scopeFor('hub1', 'mgr2');
    const scopeHub10 = store.scopeFor('hub10', 'mgr1');
    const scopeDemo = store.scopeFor('demo', 'demo');

    const ck1 = archiveSearchCore.encodeArchiveChatKey('conversation', 'mac-1', 'chat-1');
    const ck10 = archiveSearchCore.encodeArchiveChatKey('conversation', 'mac-10', 'chat-10');

    await store.indexConversations(scopeHub1Mgr1, [
      { id: ck1, title: 'SQLite WAL Sync', summary: 'FTS5 search and offline outbox', updatedAt: 5000 }
    ]);
    await store.indexMessages(scopeHub1Mgr1, ck1, [
      { itemId: 'msg-1', role: 'user', seq: 1, body: 'Enable FTS5 unicode61 tokenization for offline archive', createdAt: 5001 },
      { itemId: 'msg-2', role: 'assistant', seq: 2, body: '支持中文离线归档检索与即时匹配', createdAt: 5002 }
    ]);
    await store.indexKnowledge(scopeHub1Mgr1, 'projects', [
      { itemId: 'know-1', title: 'Harmony Architecture', body: 'WAL archive uses SecurityLevel.S3', updatedAt: 5003 }
    ]);
    await store.indexConversations(scopeHub1Mgr2, [
      { id: ck1, title: 'Manager Two Secret', summary: 'Isolated manager chat', updatedAt: 5004 }
    ]);
    await store.indexConversations(scopeHub10, [
      { id: ck10, title: 'Hub Ten FTS5 Chat', summary: 'Must survive hub1 purge', updatedAt: 5005 }
    ]);
    await store.indexConversations(scopeDemo, [
      { id: ck1, title: 'Demo FTS5 Session', summary: 'Demo data only', updatedAt: 5006 }
    ]);

    const ftsHits = await store.search(scopeHub1Mgr1, 'FTS5');
    assert.equal(ftsHits.length, 2);
    assert.ok(ftsHits.some((h) => h.kind === 'conversation' && h.title === 'SQLite WAL Sync'));
    assert.ok(ftsHits.some((h) => h.kind === 'message' && h.refId === 'msg-1'));

    const cjkHits = await store.search(scopeHub1Mgr1, '离线归档');
    assert.equal(cjkHits.length, 1);
    assert.equal(cjkHits[0].refId, 'msg-2');

    const knowHits = await store.search(scopeHub1Mgr1, 'SecurityLevel');
    assert.equal(knowHits.length, 1);
    assert.equal(knowHits[0].kind, 'knowledge');

    // Polish 6: kind IN (...) filter pushed into FTS5 SQL prevents knowledge rows from crowding out chats/messages under LIMIT
    const crowdKnow = [];
    for (let i = 0; i < 10; i++) {
      crowdKnow.push({
        itemId: 'crowd-' + i,
        title: 'FTS5 Crowd Knowledge ' + i,
        body: 'FTS5 high density knowledge document ' + i,
        updatedAt: 9000 + i
      });
    }
    await store.indexKnowledge(scopeHub1Mgr1, 'projects', crowdKnow);
    const filteredChatOnly = await store.search(scopeHub1Mgr1, 'FTS5', { kinds: ['conversation', 'message'], limit: 2 });
    assert.equal(filteredChatOnly.length, 2);
    assert.equal(filteredChatOnly.every((h) => h.kind === 'conversation' || h.kind === 'message'), true);

    // Manager & hub isolation
    const mgr2Hits = await store.search(scopeHub1Mgr2, 'FTS5');
    assert.equal(mgr2Hits.length, 0);

    // Purge hub1: deletes hub1 rows across all managers, bumps epoch, leaves hub10 untouched
    await store.purgeHub('hub1');
    assert.equal(store.hubEpoch('hub1'), 1);
    assert.equal(store.isScopeCurrent(scopeHub1Mgr1), false);
    assert.deepEqual(await store.search(scopeHub1Mgr1, 'FTS5'), []);

    store.allowHub('hub1');
    const newEpochScope = store.scopeFor('hub1', 'mgr1');
    assert.notEqual(newEpochScope, scopeHub1Mgr1);
    assert.deepEqual(await store.search(newEpochScope, 'FTS5'), []);

    // hub10 must NOT be touched by hub1 purge
    const hub10Hits = await store.search(scopeHub10, 'FTS5');
    assert.equal(hub10Hits.length, 1);
    assert.equal(hub10Hits[0].title, 'Hub Ten FTS5 Chat');

    // clearOnDemo purges demo only
    await store.clearOnDemo();
    assert.deepEqual(await store.search(scopeDemo, 'Demo'), []);

    // Bounded retention: cap conversations per hub at ARCHIVE_MAX_CONVERSATIONS_PER_HUB (200)
    const manyConvs = [];
    for (let i = 0; i < archiveSearchCore.ARCHIVE_MAX_CONVERSATIONS_PER_HUB + 25; i++) {
      manyConvs.push({
        id: archiveSearchCore.encodeArchiveChatKey('conversation', 'mac', 'conv-' + i),
        title: 'Retention Conv ' + i,
        summary: 'bounded retention item',
        updatedAt: 10000 + i
      });
    }
    await store.indexConversations(newEpochScope, manyConvs.slice(0, 200));
    await store.indexConversations(newEpochScope, manyConvs.slice(200));
    const countRow = sqliteDb.prepare('SELECT COUNT(*) AS cnt FROM archive_conversations WHERE scope = ?').get(newEpochScope);
    assert.equal(countRow.cnt, archiveSearchCore.ARCHIVE_MAX_CONVERSATIONS_PER_HUB);
    const ftsCountRow = sqliteDb.prepare("SELECT COUNT(*) AS cnt FROM archive_fts WHERE scope = ? AND kind = 'conversation'").get(newEpochScope);
    assert.equal(ftsCountRow.cnt, archiveSearchCore.ARCHIVE_MAX_CONVERSATIONS_PER_HUB);
  } finally {
    setIndexedArchiveRdbFactoryForTest(undefined);
    await store.close();
  }
});

test('IndexedArchiveStore: FTS5 unavailable probe falls back cleanly to parameterized LIKE search', async () => {
  const sqliteDb = new DatabaseSync(':memory:');
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(sqliteDb, { disableFts5: true }));

  const store = new IndexedArchiveStore('persona_archive.db');
  await store.open();
  try {
    assert.equal(store.isOpen(), true);
    assert.equal(store.isFts5Available(), false);

    const scope = store.scopeFor('hub-fallback', 'mgr1');
    const ck = archiveSearchCore.encodeArchiveChatKey('conversation', 'mac-fb', 'chat-fb');
    await store.indexConversations(scope, [
      { id: ck, title: 'Fallback Search 100%_Match', summary: 'No FTS5 module present', updatedAt: 8000 }
    ]);
    await store.indexMessages(scope, ck, [
      { itemId: 'fb-m1', role: 'assistant', seq: 1, body: 'Parameterized LIKE fallback finds token_alpha cleanly', createdAt: 8001 }
    ]);
    await store.indexKnowledge(scope, 'notes', [
      { itemId: 'fb-k1', title: 'Offline Note', body: 'SQLite WAL fallback note', updatedAt: 8002 }
    ]);

    const msgHits = await store.search(scope, 'token_alpha');
    assert.equal(msgHits.length, 1);
    assert.equal(msgHits[0].kind, 'message');
    assert.equal(msgHits[0].refId, 'fb-m1');

    const titleHits = await store.search(scope, '100%_Match');
    assert.equal(titleHits.length, 1);
    assert.equal(titleHits[0].kind, 'conversation');

    const knowHits = await store.search(scope, 'WAL');
    assert.equal(knowHits.length, 1);
    assert.equal(knowHits[0].kind, 'knowledge');
  } finally {
    setIndexedArchiveRdbFactoryForTest(undefined);
    await store.close();
  }
});

test('TransportBackpressureQueue: soft watermark (48) coalesces/evicts replaceable frames, hard ceiling (128) protects memory', () => {
  const queue = new backpressureCore.TransportBackpressureQueue();
  assert.equal(queue.softWatermark, 48);
  assert.equal(queue.hardCeiling, 128);

  // Fill 48 mixed frames: 40 normal + 8 replaceable cursor/ping/video_report frames
  const frameIds = [];
  for (let i = 0; i < 40; i++) {
    const res = queue.admit({ opcode: 1, byteLength: 64, replaceable: false });
    assert.equal(res.action, 'admit');
    frameIds.push(res.frameId);
  }
  for (let i = 0; i < 8; i++) {
    const cat = i % 2 === 0 ? 'cursor' : 'video_report';
    const res = queue.admit({ opcode: 2, byteLength: 32, replaceable: true, category: cat });
    assert.equal(res.action, 'admit');
    frameIds.push(res.frameId);
  }
  assert.equal(queue.queuedFrames, 48);

  // At soft watermark (48): incoming replaceable video_report (matches tail category) coalesces in place!
  const coalescedTail = queue.admit({ opcode: 2, byteLength: 40, replaceable: true, category: 'video_report' });
  assert.equal(coalescedTail.action, 'coalesce');
  assert.equal(queue.queuedFrames, 48);

  // At soft watermark (48): incoming replaceable cursor (earlier than tail) evicts old cursor & admits at tail (strict ordering)
  const replacedCursor = queue.admit({ opcode: 2, byteLength: 40, replaceable: true, category: 'cursor' });
  assert.equal(replacedCursor.action, 'admit');
  assert.equal(replacedCursor.evictedFrameIds.length, 1);
  assert.equal(queue.queuedFrames, 48);

  // At soft watermark (48): incoming replaceable ping without prior ping drops gracefully instead of reject_full
  const droppedPing = queue.admit({ opcode: 9, byteLength: 4, replaceable: true, category: 'ping' });
  assert.equal(droppedPing.action, 'drop_incoming');
  assert.equal(queue.queuedFrames, 48);

  // At soft watermark (48): critical normal frame evicts an older waiting replaceable frame!
  const critical = queue.admit({ opcode: 1, byteLength: 100, replaceable: false });
  assert.equal(critical.action, 'admit');
  assert.equal(critical.evictedFrameIds.length, 1);
  assert.equal(queue.queuedFrames, 48);

  // Fill up to hard ceiling (128) with non-replaceable frames
  while (queue.queuedFrames < 128) {
    const res = queue.admit({ opcode: 1, byteLength: 64, replaceable: false });
    assert.equal(res.action, 'admit');
  }
  assert.equal(queue.queuedFrames, 128);

  // At hard ceiling (128) with no replaceable frames left: non-replaceable rejects with reject_full!
  const overflow = queue.admit({ opcode: 1, byteLength: 64, replaceable: false });
  assert.equal(overflow.action, 'reject_full');

  // Blocking 1: replaceable frame separated from tail by non-replaceable frame must evict old slot & admit at tail (no reordering)
  const orderQueue = new backpressureCore.TransportBackpressureQueue(4, 10);
  const move1 = orderQueue.admit({ opcode: 2, byteLength: 10, replaceable: true, category: 'motion' });
  const click1 = orderQueue.admit({ opcode: 2, byteLength: 10, replaceable: false });
  const key1 = orderQueue.admit({ opcode: 2, byteLength: 10, replaceable: false });
  const key2 = orderQueue.admit({ opcode: 2, byteLength: 10, replaceable: false });
  assert.equal(orderQueue.queuedFrames, 4);
  const move2 = orderQueue.admit({ opcode: 2, byteLength: 12, replaceable: true, category: 'motion' });
  assert.equal(move2.action, 'admit');
  assert.deepEqual(move2.evictedFrameIds, [move1.frameId]);
  assert.equal(orderQueue.queuedFrames, 4);
  assert.notEqual(move2.frameId, move1.frameId);
  assert.ok(move2.frameId > key2.frameId && click1.frameId < move2.frameId);
});

test('HubTransport: uses NativeScreenVideo.fastXorMask and tiered backpressure without false send_queue_full teardowns', async () => {
  nativeXorCalls.length = 0;
  socketWrites.length = 0;
  setNativeScreenVideoBackendForTest({
    probeHardwareCodecs: () => ({ hevc: true, avc: true, hevcName: 'h265', avcName: 'h264' }),
    xorMaskInPlace: (buffer, maskKey) => {
      nativeXorCalls.push(buffer.byteLength);
      const view = new Uint8Array(buffer);
      for (let i = 0; i < view.length; i++) view[i] ^= maskKey[i & 3];
    }
  });

  try {
    const transport = new HubTransport(new EndpointConfig('https://hub.test/', 'hub1', 'tok', ''));
    let stateFailures = 0;
    transport.stateCallback = (state) => {
      if (state === 'offline') stateFailures++;
    };
    transport.upgraded = true;
    let releaseSocketWrite;
    let gate = new Promise((resolve) => { releaseSocketWrite = resolve; });
    transport.tlsSocket = {
      async send(data) {
        socketWrites.push(data);
        await gate;
      },
      off() {},
      async close() {}
    };

    // Send 100 consecutive replaceable motion/report frames while socket write is backpressured:
    // Must coalesce/drop without triggering send_queue_full!
    for (let i = 0; i < 100; i++) {
      const payload = new Uint8Array([1, 2, 3, i & 0xff]).buffer;
      assert.equal(transport.sendBinary(payload, true, i % 2 === 0 ? 'motion' : 'video_report'), true);
    }
    assert.equal(stateFailures, 0);
    assert.equal(transport.closed, false);

    // Send one critical text frame with exact payload verification through NativeScreenVideo.fastXorMask
    assert.equal(transport.send('{"type":"ping_check"}'), true);

    releaseSocketWrite();
    gate = Promise.resolve();
    await transport.sendQueue;

    assert.ok(nativeXorCalls.length >= 2, 'NativeScreenVideo.fastXorMask must be invoked for frame masking');
    const lastFrame = unmaskWsFrame(socketWrites[socketWrites.length - 1]);
    assert.equal(lastFrame.opcode, 1);
    assert.equal(new TextDecoder().decode(lastFrame.payload), '{"type":"ping_check"}');

    // Blocking 1 end-to-end wire order: Move1 -> Click -> Key -> Key -> ... (48 frames) -> Move2 must send Click BEFORE Move2
    socketWrites.length = 0;
    let orderGateResolve;
    gate = new Promise((resolve) => { orderGateResolve = resolve; });
    assert.equal(transport.sendBinary(new Uint8Array([0x01, 0x01]).buffer, true, 'motion'), true); // Move1 (first slot, in-flight or waiting)
    for (let i = 0; i < 47; i++) {
      assert.equal(transport.sendBinary(new Uint8Array([0x02, i]).buffer, false), true);
    }
    assert.equal(transport.sendBinary(new Uint8Array([0x01, 0x7f]).buffer, true, 'motion'), true); // Move2 must appear AFTER 0x02 clicks
    orderGateResolve();
    gate = Promise.resolve();
    await transport.sendQueue;
    const wirePayloads = socketWrites.map((buf) => Array.from(unmaskWsFrame(buf).payload));
    const idxMove2 = wirePayloads.findIndex((p) => p[0] === 0x01 && p[1] === 0x7f);
    const lastClickIdx = wirePayloads.map((p) => p[0]).lastIndexOf(0x02);
    assert.ok(idxMove2 > lastClickIdx && lastClickIdx >= 0, 'Move2 must be sent after all preceding clicks');

    // Blocking 2: sendBinaryAsync queued behind an active write must REJECT (never silently resolve) when socket closes/fails
    let holdCloseGate;
    gate = new Promise((resolve) => { holdCloseGate = resolve; });
    const firstAsync = transport.sendBinaryAsync(new Uint8Array([9, 1]).buffer);
    const queuedAsync = transport.sendBinaryAsync(new Uint8Array([9, 2]).buffer);
    transport.close();
    holdCloseGate();
    await assert.rejects(queuedAsync, /connection_closed/);
    await firstAsync.catch(() => {});

    // Now verify hard ceiling (128) on non-replaceable frames still bounds memory and fails closed
    const ceilingTransport = new HubTransport(new EndpointConfig('https://hub.test/', 'hub1', 'tok', ''));
    let ceilingFailures = 0;
    ceilingTransport.stateCallback = (state) => {
      if (state === 'offline') ceilingFailures++;
    };
    ceilingTransport.upgraded = true;
    let holdGate;
    const ceilingGate = new Promise((resolve) => { holdGate = resolve; });
    ceilingTransport.tlsSocket = {
      async send(data) {
        socketWrites.push(data);
        await ceilingGate;
      },
      off() {},
      async close() {}
    };
    for (let i = 0; i < 128; i++) {
      ceilingTransport.send('msg-' + i);
    }
    assert.equal(ceilingTransport.closed, false);
    ceilingTransport.send('msg-128-overflow');
    assert.equal(ceilingTransport.closed, true);
    assert.equal(ceilingFailures, 1);
    holdGate();
  } finally {
    setNativeScreenVideoBackendForTest(undefined);
  }
});

test('OfflineOutboxQueue & ClientModel: opt-in staging, fail-closed unknown non-retry, edit/remove/sendNow, and forget/scopeChanged purge', async () => {
  assert.equal(domainCore.mayAutomaticallyRetryOperation('unknown'), false);

  const local = new LocalStore('persona.db');
  await local.open({});
  const queue = new outboxCore.OfflineOutboxQueue(local);
  const scope = JSON.stringify(['hubA', 'mgrA']);
  const target = JSON.stringify([scope, 'conversation', 'macA', 'chat1']);

  // Conservative defaults: optIn = false, autoSendOnReconnect = false
  const init = await queue.loadChat(scope, target);
  assert.equal(init.optIn, false);
  assert.deepEqual(init.items, []);

  // Keys belong to hubA under StorageOwnership
  await queue.setOptIn(scope, target, true);
  const staged = await queue.stage(scope, target, 'op-1', 'Follow up offline', false, 1000);
  assert.equal(staged.status, 'pending');
  assert.equal(staged.autoSendOnReconnect, false);
  assert.equal(outboxCore.canAutoSendOfflineItem(staged), false);
  assert.equal(isHubStateKey(outboxCore.offlineOutboxChatKey(scope, target), 'hubA'), true);
  assert.equal(isHubStateKey(outboxCore.offlineOutboxIndexKey(scope), 'hubA'), true);

  // Enable auto-send explicitly -> allowed while pending and never dispatched
  const autoEnabled = await queue.setAutoSend(scope, target, 'op-1', true, 1001);
  assert.equal(autoEnabled.autoSendOnReconnect, true);
  assert.equal(outboxCore.canAutoSendOfflineItem(autoEnabled), true);

  // Simulate crash mid-dispatch: new queue instance (fresh process without inFlightIds) sees `sending` -> normalizes fail-closed to `paused` + `unknown`!
  await queue.markSending(scope, target, 'op-1', 1002);
  const restartedQueue = new outboxCore.OfflineOutboxQueue(local);
  const reloaded = await restartedQueue.loadChat(scope, target, 1003);
  assert.equal(reloaded.items.length, 1);
  assert.equal(reloaded.items[0].status, 'paused');
  assert.equal(reloaded.items[0].receiptState, 'unknown');
  assert.equal(reloaded.items[0].dispatchedBefore, true);
  assert.equal(reloaded.items[0].autoSendOnReconnect, false);
  assert.equal(outboxCore.canAutoSendOfflineItem(reloaded.items[0]), false);
  assert.equal(outboxCore.canManualSendOfflineItem(reloaded.items[0], true), false);

  // Polish 1: concurrent staging across two chats in the same scope never clobbers target index
  const target2 = JSON.stringify([scope, 'conversation', 'macA', 'chat2']);
  await Promise.all([
    queue.stage(scope, target, 'op-c1', 'Chat 1 msg', false, 1006),
    queue.stage(scope, target2, 'op-c2', 'Chat 2 msg', false, 1006)
  ]);
  const targets = await queue.listScopeTargets(scope);
  assert.equal(targets.includes(target), true);
  assert.equal(targets.includes(target2), true);

  // Polish 2: remove() refuses to delete an item currently in 'sending' state
  await queue.markSending(scope, target, 'op-c1', 1007);
  const afterAttemptedRemove = await queue.remove(scope, target, 'op-c1', 1008);
  assert.equal(afterAttemptedRemove.items.some((it) => it.id === 'op-c1' && it.status === 'sending'), true);

  // Polish 3: canAutoSendOfflineItem honors externalReceiptState === 'pending'
  const pendingItem = await queue.stage(scope, target, 'op-p3', 'Pending external', true, 1009);
  assert.equal(outboxCore.canAutoSendOfflineItem(pendingItem, 'pending'), false);
  assert.equal(outboxCore.canAutoSendOfflineItem(pendingItem), true);

  // Polish 4: forgetHub retires idle scopes (no active write in queue)
  const idleScope = JSON.stringify(['hubIdle', 'mgr1']);
  const idleTarget = JSON.stringify([idleScope, 'conversation', 'mac', 'c1']);
  await queue.loadChat(idleScope, idleTarget);
  queue.forgetHub('hubIdle');
  await assert.rejects(queue.stage(idleScope, idleTarget, 'op-idle', 'Blocked', false, 1010), /scope_retired/);
  queue.allowScope(idleScope);

  // Refuses re-enabling auto-send or editing an unknown/dispatched item
  const refusedAuto = await queue.setAutoSend(scope, target, 'op-1', true, 1004);
  assert.equal(refusedAuto.autoSendOnReconnect, false);
  assert.equal(await queue.updateText(scope, target, 'op-1', 'edited', 1005), undefined);

  // ClientModel end-to-end offline queue + reconnect auto-send + fail-closed + forget purge
  const sqliteDb = new DatabaseSync(':memory:');
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(sqliteDb));
  const model = createClient();
  await model.initialize({});
  try {
    const profile = new HubProfile('hubA', 'Hub A', 'https://hub-a.test/');
    profile.hubId = 'hubA';
    profile.manager = 'mgrA';
    model.profile = profile;
    model.profiles = [profile];

    const convData = {
      id: 'chat1',
      session_id: 'chat1',
      machine_id: 'macA',
      title: 'Main Chat',
      assistant: true,
      capabilities: { read: true, send: true }
    };
    const convRow = ResourceRow.from(convData, 'conversation');
    convRow.group = 'hubA';
    convRow.manager = 'mgrA';
    model.conversations = [convRow];
    model.selected = convRow;
    model.decisionReadyTarget = model.target();
    model.connected = false;

    const sentCalls = [];
    model.repository = {
      sessionListRevision: 'r1',
      async call() { return { interactions: [] }; },
      async send(_row, text, id) {
        sentCalls.push({ text, id });
        if (text === 'will-unknown') {
          const err = new Error('timeout');
          err.resultUnknown = true;
          throw err;
        }
        return { ok: true };
      },
      close() {}
    };

    // Opt-in flag defaults conservative (false) and persists per chat
    assert.equal(model.offlineQueueOptIn, false);
    await model.setOfflineQueueOptIn(true);
    assert.equal(model.offlineQueueOptIn, true);

    // Stage two items while offline: one autoSend=true, one autoSend=false
    assert.equal(await model.queueOfflineMessage('Auto follow-up', true), true);
    assert.equal(await model.queueOfflineMessage('Manual follow-up', false), true);
    assert.equal(model.offlineQueueItems.length, 2);

    // Edit the manual item back to draft and remove a third item
    const manualId = model.offlineQueueItems[1].id;
    assert.equal(await model.editOfflineQueueItem(manualId), true);
    assert.equal(model.draft, 'Manual follow-up');
    assert.equal(model.offlineQueueItems.length, 1);

    assert.equal(await model.queueOfflineMessage('Discard me', false), true);
    assert.equal(model.offlineQueueItems.length, 2);
    await model.removeOfflineQueueItem(model.offlineQueueItems[1].id);
    assert.equal(model.offlineQueueItems.length, 1);

    // Stage an unknown-prone item and a manual item, reconnect, and send manual explicitly with sendOfflineQueueItemNow
    assert.equal(await model.queueOfflineMessage('will-unknown', true), true);
    assert.equal(await model.queueOfflineMessage('Manual send now', false), true);
    assert.equal(model.offlineQueueItems.length, 3);

    model.connected = true;
    assert.equal(await model.sendOfflineQueueItemNow(model.offlineQueueItems[2].id), true);
    assert.deepEqual(sentCalls.map((c) => c.text), ['Manual send now']);
    assert.equal(model.offlineQueueItems.length, 2);

    // Drain auto-send on reconnect:
    // - 'Auto follow-up' sends and clears
    // - 'will-unknown' fails with resultUnknown=true -> settles paused/unknown, NEVER auto-retried on next reconnect!
    await model.drainAutoSendOfflineQueue();
    assert.deepEqual(sentCalls.map((c) => c.text), ['Manual send now', 'Auto follow-up', 'will-unknown']);
    assert.equal(model.offlineQueueItems.length, 1);
    assert.equal(model.offlineQueueItems[0].status, 'paused');
    assert.equal(model.offlineQueueItems[0].receiptState, 'unknown');
    assert.equal(model.offlineQueueItems[0].autoSendOnReconnect, false);

    // Manual Send Now also refuses an item whose receipt is unknown, and second reconnect drain must NOT retry it
    assert.equal(await model.sendOfflineQueueItemNow(model.offlineQueueItems[0].id), false);
    await model.drainAutoSendOfflineQueue();
    assert.equal(sentCalls.length, 3);

    // Blocking 3 + Polish 5 on a clean second chat (not blocked by will-unknown on chat1):
    const convRow2 = ResourceRow.from({
      id: 'chat2',
      session_id: 'chat2',
      machine_id: 'macA',
      title: 'Second Chat',
      assistant: true,
      capabilities: { read: true, send: true }
    }, 'conversation');
    convRow2.group = 'hubA';
    convRow2.manager = 'mgrA';
    model.conversations = [convRow, convRow2];
    model.selected = convRow2;
    model.decisionReadyTarget = model.target();
    model.operationState = '';
    await model.loadOfflineQueueForCurrentChat?.(model.connectionGeneration(), model.scope(), model.target());

    // 1) editOfflineQueueItem refuses > 100KB merged draft BEFORE removing queued item
    model.connected = false;
    await model.queueOfflineMessage('Keep me safe', false);
    const keepId = model.offlineQueueItems[model.offlineQueueItems.length - 1].id;
    model.draft = 'x'.repeat(99995);
    assert.equal(await model.editOfflineQueueItem(keepId), false);
    assert.equal(model.offlineQueueItems.some((e) => e.id === keepId), true);
    model.draft = '';
    await model.removeOfflineQueueItem(keepId);

    // 2) Blocked checks: operationState='pending' or operationBlocked(msgPath) or ChatDraftStore pending blocks sendOfflineQueueItemNow WITHOUT marking sending
    model.connected = true;
    await model.queueOfflineMessage('Blocked check msg', false);
    const blockedItemId = model.offlineQueueItems[model.offlineQueueItems.length - 1].id;
    model.operationState = 'pending';
    assert.equal(model.canSendOfflineQueuedNow(), false);
    assert.equal(await model.sendOfflineQueueItemNow(blockedItemId), false);
    assert.equal(model.offlineQueueItems.find((e) => e.id === blockedItemId)?.status, 'pending');
    assert.equal(model.offlineQueueItems.find((e) => e.id === blockedItemId)?.dispatchedBefore, false);
    model.operationState = '';

    // 3) pending_action pre-dispatch refusal settles to failed_pre_dispatch (NOT unknown), and retry succeeds without duplicate localMessages
    let forcePendingAction = true;
    const prevSend = model.repository.send;
    model.repository.send = async (r, text, id) => {
      if (forcePendingAction && text === 'Blocked check msg') {
        throw new HttpFailure(0, 'pending_action', true);
      }
      return prevSend(r, text, id);
    };
    assert.equal(await model.sendOfflineQueueItemNow(blockedItemId), false);
    const failedPre = model.offlineQueueItems.find((e) => e.id === blockedItemId);
    assert.equal(failedPre?.status, 'failed');
    assert.equal(failedPre?.receiptState, 'failed');
    assert.equal(failedPre?.dispatchedBefore, false);
    assert.equal(model.operationState, 'failed');

    // Retry the failed_pre_dispatch item: succeeds cleanly with no duplicate localMessages and fresh dispatch id
    forcePendingAction = false;
    assert.equal(await model.sendOfflineQueueItemNow(blockedItemId), true);
    assert.equal(model.offlineQueueItems.some((e) => e.id === blockedItemId), false);
    assert.equal(sentCalls.filter((c) => c.text === 'Blocked check msg').length, 1);
    assert.notEqual(sentCalls.find((c) => c.text === 'Blocked check msg')?.id, blockedItemId);
    model.repository.send = prevSend;

    // 4) ChatDraftStore.stage directly resets a 'failed' entry on retry instead of staying 'failed'
    const draftStore = new ChatDraftStore(model.local);
    const retryEntry = new ChatOutboxEntry();
    retryEntry.id = 'retry-same-id';
    retryEntry.target = model.target();
    retryEntry.text = 'Same ID retry';
    retryEntry.draft = 'Same ID retry';
    await draftStore.stage(model.scope(), retryEntry);
    await draftStore.settle(model.scope(), 'retry-same-id', 'failed');
    retryEntry.state = 'pending';
    await draftStore.stage(model.scope(), retryEntry);
    const listedEntries = await draftStore.list(model.scope());
    assert.equal(listedEntries.find((e) => e.id === 'retry-same-id')?.state, 'pending');

    // ClientModel local archive search & row reconstruction when offline
    await model.archiveStore.indexKnowledge(model.archiveScope(), 'projects', [
      { itemId: 'k-offline', title: 'Offline Search Spec', body: 'SQLite WAL FTS5 instant search', updatedAt: 9000 }
    ]);
    model.connected = false;
    const hits = await model.searchLocalArchive('SQLite', 'chats');
    assert.equal(hits.length, 1);
    const resolvedRow = model.rowFromArchiveHit(hits[0]);
    assert.equal(resolvedRow?.id, 'k-offline');
    assert.equal(resolvedRow?.kind, 'knowledge');

    // clearOnDemo & forgetProfile purge
    model.useDemo();
    await new Promise((r) => setTimeout(r, 20));
    await model.clearOnDemo();
    assert.equal(model.offlineQueueItems.length, 0);

    model.profile = profile;
    model.profiles = [profile];
    model.demo = false;
    await model.forgetProfile('hubA');
    assert.equal(model.archiveStore.hubEpoch('hubA') >= 1, true);
    assert.equal(model.offlineQueueItems.length, 0);
  } finally {
    setIndexedArchiveRdbFactoryForTest(undefined);
    await model.shutdown();
  }
});

test('ArkUI V2 & 4-locale offline_fts5_queue.json parity check (string.json untouched)', () => {
  const bannerSrc = readEts('components/OfflineQueueBanner.ets');
  const searchSrc = readEts('components/AssistantSearchSheet.ets');
  const convSrc = readEts('components/Conversation.ets');
  const convHostSrc = readEts('components/ConversationInteractionHost.ets');

  for (const src of [bannerSrc, searchSrc, convSrc, convHostSrc]) {
    assert.match(src, /@ComponentV2/);
    assert.equal(/@Component\b(?!V2)/.test(src), false, 'must use ArkUI V2 only');
    assert.equal(/@State\b|@Prop\b|@Link\b/.test(src), false, 'must not use legacy V1 decorators');
  }
  assert.match(searchSrc, /offline_archive_section_title/);
  assert.match(searchSrc, /selectScope[\s\S]*this\.localArchiveHits\s*=\s*\[\]/);
  assert.equal(/ForEach\([\s\S]*JSON\.stringify/.test(searchSrc), false, 'AssistantSearchSheet ForEach keys must not use JSON.stringify');
  assert.match(convSrc, /ConversationOfflineQueueHost/);
  assert.match(convHostSrc, /OfflineQueueBanner/);
  assert.match(convHostSrc, /canSendOnline:\s*this\.model\.canSendOfflineQueuedNow\(\)/);
  assert.match(bannerSrc, /accessibilityText\(tr\('offline_queue_auto_send'\)\)/);
  assert.match(bannerSrc, /responseRegion\(\{\s*x:\s*0,\s*y:\s*-9,\s*width:\s*Tokens\.controlBar,\s*height:\s*Tokens\.controlBar\s*\}\)/);
  assert.match(bannerSrc, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);

  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  for (const loc of locales) {
    const fileUrl = new URL(`${loc}/element/offline_fts5_queue.json`, resRoot);
    assert.equal(existsSync(fileUrl), true, `missing ${loc}/element/offline_fts5_queue.json`);
    const parsed = JSON.parse(readFileSync(fileUrl, 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 12);
    const names = parsed.string.map((entry) => entry.name);
    for (const entry of parsed.string) {
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `empty translation for ${loc}:${entry.name}`);
    }
    keySets.set(loc, names);
  }
  const baseKeys = keySets.get('base');
  for (const loc of locales.slice(1)) {
    assert.deepEqual(keySets.get(loc), baseKeys, `locale key mismatch for ${loc}`);
  }
});

test('OfflineOutboxQueue cleans up inFlightIds on storage failure/forgetHub/clearScope, preserves unknown state on late failed_pre_dispatch, and counts unpaired surrogates accurately', async () => {
  const scope = JSON.stringify(['hubInFlight', 'mgr1']);
  const target = JSON.stringify([scope, 'conversation', 'mac1', 'chat1']);
  const chatKey = outboxCore.offlineOutboxChatKey(scope, target);

  // 1. Storage failure during markSending must not leave stale inFlightIds preventing fail-closed normalization
  const map = new Map();
  let failNextPut = false;
  const flakyStorage = {
    async get(k) { return map.get(k) || ''; },
    async put(k, v) {
      if (failNextPut && k === chatKey) {
        failNextPut = false;
        // Simulate partial/ambiguous persistence where row is written as sending right before write error surfaces
        map.set(k, v);
        throw new Error('disk_io_error');
      }
      map.set(k, v);
    },
    async remove(k) { map.delete(k); }
  };
  const q1 = new outboxCore.OfflineOutboxQueue(flakyStorage);
  await q1.stage(scope, target, 'op-fail', 'Hello', false, 1000);
  failNextPut = true;
  await assert.rejects(() => q1.markSending(scope, target, 'op-fail', 1001), /disk_io_error/);
  const recovered = await q1.loadChat(scope, target, 1002);
  assert.equal(recovered.items[0].status, 'paused', 'failed markSending must not keep inFlightIds alive across loadChat');
  assert.equal(recovered.items[0].receiptState, 'unknown');
  assert.equal(recovered.items[0].dispatchedBefore, true);

  // 2. Late failed_pre_dispatch must NEVER downgrade an already-unknown/dispatched item back to retryable
  const afterLatePreDispatch = await q1.settleDispatchResult(scope, target, 'op-fail', 'failed_pre_dispatch', 'late_err', 1003);
  assert.equal(afterLatePreDispatch.items[0].status, 'paused', 'unknown item must stay paused on late failed_pre_dispatch');
  assert.equal(afterLatePreDispatch.items[0].receiptState, 'unknown', 'unknown receiptState must never be downgraded to failed');
  assert.equal(afterLatePreDispatch.items[0].dispatchedBefore, true, 'dispatchedBefore must stay true');

  // 3. forgetHub + retired settleDispatchResult + allowScope must not retain stale inFlightIds
  await q1.stage(scope, target, 'op-forget', 'Pending send', false, 1010);
  await q1.markSending(scope, target, 'op-forget', 1011);
  q1.forgetHub('hubInFlight');
  await assert.rejects(() => q1.settleDispatchResult(scope, target, 'op-forget', 'sent', '', 1012), /scope_retired/);
  q1.allowScope(scope);
  const afterRepaired = await q1.loadChat(scope, target, 1013);
  const forgottenItem = afterRepaired.items.find((it) => it.id === 'op-forget');
  assert.equal(forgottenItem.status, 'paused', 'forgetHub must clear inFlightIds so persisted sending row normalizes fail-closed');
  assert.equal(forgottenItem.receiptState, 'unknown');

  // 4. UTF-8 byte cap must not undercount characters following an unpaired high surrogate
  // 20_000 pairs of ('\ud800' + '中') = 20_000 * (3 + 3) = 120_000 UTF-8 bytes > 100_000 limit
  // (Buggy code counts 20_000 * 4 = 80_000 bytes and erroneously accepts it!)
  const unpairedOverflow = '\ud800中'.repeat(20_000);
  await assert.rejects(
    () => q1.stage(scope, target, 'op-surrogate', unpairedOverflow, false, 1020),
    /chat_attachment_text_too_large/
  );
});
