import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';
import { DatabaseSync } from 'node:sqlite';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);

function readEts(rel) {
  return readFileSync(new URL(rel, etsRoot), 'utf8');
}

const mockEnv = {
  archiveFactory: undefined,
  assetStore: new Map(),
  prefsStore: new Map(),
  visionCalls: [],
  clearDataCalls: 0,
  chatModelCalls: [],
  ragSessionCalls: [],
  enclaveCalls: []
};

function createSqliteAdapter(db) {
  return {
    async executeSql(sql, bindArgs = []) {
      if (!bindArgs || bindArgs.length === 0) {
        db.exec(sql);
        return;
      }
      db.prepare(sql).run(...bindArgs);
    },
    async querySql(sql, bindArgs = []) {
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
    beginTransaction() { db.exec('BEGIN IMMEDIATE'); },
    commit() { db.exec('COMMIT'); },
    rollBack() { db.exec('ROLLBACK'); },
    async close() { db.close(); }
  };
}

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so' || specifier === 'libpersona_ssh.so' || specifier === 'libpersona_screen_video.so') {
      return { url: 'w34b-stub:empty-so', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w34b-kit:' + specifier, shortCircuit: true };
    }
    if (specifier === '../design/Strings') return { url: 'w34b-stub:strings', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w34b-stub:haptics', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'w34b-stub:toast', shortCircuit: true };
    if (specifier === '../platform/SessionSnapshotWorker') return { url: 'w34b-stub:snapshot-worker', shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      const realTargets = [
        './Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore',
        './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        './AgentAttention', './SessionArchive', './SessionRelations',
        '../platform/IndexedArchiveStore', '../platform/HubTransport', '../platform/LocalStore',
        '../platform/LocalAiBridge', '../platform/ConfidentialVault', '../platform/AssetStoreUtil', '../platform/CredentialVault'
      ];
      if (realTargets.includes(specifier) || specifier.startsWith('../core/')) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'w34b-client-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../design/Strings') return { url: 'w34b-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w34b-stub:haptics', shortCircuit: true };
      if (specifier === './ToastCenter') return { url: 'w34b-stub:toast', shortCircuit: true };
      if (specifier === './ScreenCredentialStore') return { url: 'w34b-stub:screen-cred', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView' || specifier === '../platform/NativeNotifications' ||
        specifier === '../platform/NativeFormSync' || specifier === './SshTunnel' ||
        specifier === './KnowledgeRecording' || specifier === './DeviceLook' ||
        specifier === './ConversationTopicsStore' || specifier === './ChatAttachments' ||
        specifier === './SessionWorkspace' || specifier === './TranscriptModel') {
        return { url: 'w34b-client-stub:' + specifier, shortCircuit: true };
      }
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
    if (url === 'w34b-stub:empty-so') {
      return { format: 'module', shortCircuit: true, source: 'export default {};' };
    }
    if (url === 'w34b-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export const tr = k => k; export const trError = k => k; export const Strings = { refresh() {} };' };
    }
    if (url === 'w34b-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };' };
    }
    if (url === 'w34b-stub:toast') {
      return { format: 'module', shortCircuit: true, source: 'export const toastCenter = { error() {}, success() {}, show() {} };' };
    }
    if (url === 'w34b-stub:screen-cred') {
      return { format: 'module', shortCircuit: true, source: 'export class ScreenCredentialStore { static async forgetProfile() {} }' };
    }
    if (url === 'w34b-stub:snapshot-worker') {
      return { format: 'module', shortCircuit: true, source: 'export async function packSessionSnapshot(s, c, h) { return JSON.stringify({ sessions: s, conversations: c, heldActions: h }); }' };
    }
    if (url === 'w34b-kit:@kit.ArkData') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const relationalStore = {
            SecurityLevel: { S2: 2, S3: 3 },
            ConflictResolution: { ON_CONFLICT_REPLACE: 3 },
            async getRdbStore(_ctx, config) {
              if (config.name === 'persona_archive.db' && globalThis.__w34bArchiveFactory) {
                return globalThis.__w34bArchiveFactory(config.name);
              }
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
          export const preferences = {
            async getPreferences(_ctx, name) {
              if (!globalThis.__w34bPrefs.has(name)) globalThis.__w34bPrefs.set(name, new Map());
              const store = globalThis.__w34bPrefs.get(name);
              return {
                getSync(k, def = '') { return store.has(k) ? store.get(k) : def; },
                putSync(k, v) { store.set(k, v); },
                deleteSync(k) { store.delete(k); },
                getAllSync() {
                  const obj = {};
                  for (const [k, v] of store.entries()) obj[k] = v;
                  return obj;
                },
                async flush() {}
              };
            }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.AssetStoreKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          function keyStr(aliasBytes) { return new TextDecoder().decode(aliasBytes); }
          export const asset = {
            Tag: { ALIAS: 'alias', SECRET: 'secret', RETURN_TYPE: 'ret', ACCESSIBILITY: 'acc', AUTH_TYPE: 'auth', SYNC_TYPE: 'sync' },
            ReturnType: { ALL: 1 },
            Accessibility: { DEVICE_FIRST_UNLOCKED: 1 },
            AuthType: { NONE: 0 },
            SyncType: { NEVER: 0 },
            async query(map) {
              const k = keyStr(map.get('alias'));
              if (!globalThis.__w34bAssets.has(k)) { const e = new Error('not_found'); e.code = 24000002; throw e; }
              const out = new Map();
              out.set('secret', globalThis.__w34bAssets.get(k));
              return [out];
            },
            async update(query, values) {
              const k = keyStr(query.get('alias'));
              if (!globalThis.__w34bAssets.has(k)) { const e = new Error('not_found'); e.code = 24000002; throw e; }
              globalThis.__w34bAssets.set(k, values.get('secret'));
            },
            async add(entry) {
              const k = keyStr(entry.get('alias'));
              globalThis.__w34bAssets.set(k, entry.get('secret'));
            },
            async remove(query) {
              const k = keyStr(query.get('alias'));
              if (!globalThis.__w34bAssets.has(k)) { const e = new Error('not_found'); e.code = 24000002; throw e; }
              globalThis.__w34bAssets.delete(k);
            }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.DataAugmentationKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const localChatModel = {
            async init() { return false; },
            async chat() {}
          };
          export const retrieval = {
            ChannelType: { VECTOR_DATABASE: 0, INVERTED_INDEX_DATABASE: 1 },
            Operator: { OP_EQ: '=' },
            async getRetriever() { return { async retrieveRdb() { return { records: [] }; } }; }
          };
          export const rag = {
            LLMRequestStatus: { LLM_SUCCESS: 0, LLM_REQUEST_ERROR: 1 },
            StreamType: { THOUGHT: 0, REFERENCE: 1, ANSWER: 2 },
            ChatLLM: class {},
            async createRagSession() { throw new Error('unavailable'); }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.CoreVisionKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const textSearchImage = {
            async init() { return false; },
            async insertImage() { return false; },
            async search() { return []; },
            async deleteImage() { return false; },
            async clearData() { globalThis.__w34bClearDataCalls++; return true; },
            async release() { return true; }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.ConfidentialSpaceKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const confidentialSpace = {
            async runApp() { throw new Error('unavailable'); }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          let uuidSeq = 1;
          export const util = {
            TextEncoder: class {
              static create() { return new this(); }
              encodeInto(v) { return new TextEncoder().encode(v); }
            },
            TextDecoder: {
              create() { return { decodeToString(b) { return new TextDecoder().decode(b); } }; }
            },
            Base64Helper: class { encodeToStringSync(b) { return Buffer.from(b).toString('base64'); } },
            generateRandomUUID() { return 'uuid-w34b-' + String(uuidSeq++); }
          };
          export const url = { URL: { parseURL: v => new URL(v) } };
        `
      };
    }
    if (url === 'w34b-kit:@kit.AbilityKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const common = {};
          export const bundleManager = {
            BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
            getBundleInfoForSelfSync() { return { versionCode: 1000000 }; }
          };
        `
      };
    }
    if (url === 'w34b-kit:@kit.PerformanceAnalysisKit') {
      return { format: 'module', shortCircuit: true, source: 'export const hilog = { info() {}, warn() {}, error() {} };' };
    }
    if (url === 'w34b-kit:@kit.LocalizationKit') {
      return { format: 'module', shortCircuit: true, source: 'export const i18n = { getSystemLanguage() { return "en-US"; }, System: { setAppPreferredLanguage() {} } };' };
    }
    if (url === 'w34b-kit:@kit.CryptoArchitectureKit') {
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
    if (url.startsWith('w34b-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const cert = { EncodingFormat: { FORMAT_DER: 0, FORMAT_PEM: 1 } };
          export const connection = {};
          export const socket = {};
          export const rcp = { createSession() { return { cancel() {}, close() {} }; } };
          export const deviceInfo = { osFullName: '5.0', sdkApiVersion: 26 };
          export default {};
        `
      };
    }
    if (url.startsWith('w34b-client-stub:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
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
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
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
globalThis.__w34bAssets = mockEnv.assetStore;
globalThis.__w34bPrefs = mockEnv.prefsStore;
globalThis.__w34bClearDataCalls = 0;
globalThis.__w34bArchiveFactory = undefined;

const ragCore = await import('../entry/src/main/ets/core/LocalRagEngine.ts');
const archiveCore = await import('../entry/src/main/ets/core/OfflineArchiveSearch.ts');
const { IndexedArchiveStore, setIndexedArchiveRdbFactoryForTest } = await import('../entry/src/main/ets/platform/IndexedArchiveStore.ets');
const {
  LocalAiBridge,
  setLocalAiAdaptersForTest,
  setLocalAiCapabilityProbeForTest
} = await import('../entry/src/main/ets/platform/LocalAiBridge.ets');
const {
  ConfidentialVault,
  setConfidentialSpaceRunnerForTest,
  setConfidentialVaultProbeForTest
} = await import('../entry/src/main/ets/platform/ConfidentialVault.ets');
const { CredentialVault } = await import('../entry/src/main/ets/platform/CredentialVault.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('LocalRagEngine: vision scope <=32 alphanumeric, 4000-byte bound, secret redaction, cross-hub rejection & extractive synthesis', () => {
  // 1. Alphanumeric <=32 scope collision resistance
  const pairs = [
    ['hub-a', 'mgr-1'],
    ['hub_a', 'mgr_1'],
    ['huba', 'mgr1'],
    ['hubA', 'mgr1'],
    ['hubA', 'mgr2'],
    ['---', '!!!'],
    ['very-long-hub-identifier-exceeding-32-characters-easily', 'very-long-manager-name']
  ];
  const seenScopes = new Set();
  for (const [h, m] of pairs) {
    const sc = ragCore.toAlphanumericVisionScope(h, m);
    assert.match(sc, /^[A-Za-z0-9]{1,32}$/, `invalid vision scope for (${h}, ${m}): ${sc}`);
    assert.equal(seenScopes.has(sc), false, `scope collision for (${h}, ${m}): ${sc}`);
    seenScopes.add(sc);
  }
  assert.equal(ragCore.toAlphanumericVisionScope('hub-a', 'mgr-1'), ragCore.toAlphanumericVisionScope('hub-a', 'mgr-1'));

  // 2. Prompt 4000-byte bound + secret redaction + strict (hubId, managerId) isolation
  const scopeA = archiveCore.buildArchiveScope('hubA', 'mgrA', 0);
  const scopeOtherMgr = archiveCore.buildArchiveScope('hubA', 'mgrB', 0);
  const scopeOtherHub = archiveCore.buildArchiveScope('hubB', 'mgrA', 0);
  const bigBody = '部署流水线验证报告：'.repeat(300) + ' token=super_secret_123 Bearer abcdefghij123456 sk-proj1234567890abcdef';
  const hits = [
    {
      scope: scopeOtherHub,
      kind: 'message',
      refId: 'leak-hub',
      chatKey: archiveCore.encodeArchiveChatKey('conversation', 'm1', 's-leak-hub'),
      title: 'Cross Hub Leak',
      body: 'Cross hub secret payload should be rejected',
      timestamp: 1000,
      score: 99,
      snippet: 'Cross hub secret payload',
      ranges: []
    },
    {
      scope: scopeOtherMgr,
      kind: 'message',
      refId: 'leak-mgr',
      chatKey: archiveCore.encodeArchiveChatKey('conversation', 'm1', 's-leak-mgr'),
      title: 'Cross Manager Leak',
      body: 'Cross manager secret payload should be rejected',
      timestamp: 1000,
      score: 95,
      snippet: 'Cross manager secret payload',
      ranges: []
    },
    {
      scope: scopeA,
      kind: 'message',
      refId: 'msg-1',
      chatKey: archiveCore.encodeArchiveChatKey('conversation', 'm1', 'chat-1'),
      title: 'Deploy Spec',
      body: bigBody,
      timestamp: 2000,
      score: 88,
      snippet: 'Deploy Spec',
      ranges: []
    },
    {
      scope: scopeA,
      kind: 'knowledge',
      refId: 'kb-1',
      chatKey: 'projects',
      title: 'Harmony Release Checklist',
      body: 'Run hvigorw assembleHap and verify all four locales. API key AIzaSyD1234567890abcdefghij must stay redacted.',
      timestamp: 2500,
      score: 80,
      snippet: 'Run hvigorw assembleHap',
      ranges: []
    }
  ];

  const assembled = ragCore.assembleLocalRagPrompt({
    query: 'How do we deploy with Bearer my_query_secret_token123? 🚀'.repeat(40),
    hits,
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });

  assert.ok(assembled.byteLength <= 4000, `prompt byteLength ${assembled.byteLength} exceeded 4000`);
  assert.ok(ragCore.utf8ByteLength(assembled.prompt) <= 4000);
  assert.equal(assembled.rejectedCrossScopeCount, 2);
  assert.ok(assembled.redactionCount >= 2);
  assert.equal(assembled.prompt.includes('Cross hub secret payload'), false);
  assert.equal(assembled.prompt.includes('Cross manager secret payload'), false);
  assert.equal(assembled.prompt.includes('super_secret_123'), false);
  assert.equal(assembled.prompt.includes('abcdefghij123456'), false);
  assert.equal(assembled.prompt.includes('sk-proj1234567890abcdef'), false);
  assert.equal(assembled.prompt.includes('my_query_secret_token123'), false);
  assert.ok(assembled.citations.every((c) => c.scope === scopeA));

  // 3. Extractive synthesis fallback
  const answer = ragCore.synthesizeExtractiveAnswer({
    query: 'hvigorw assembleHap deploy',
    hits,
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });
  assert.equal(answer.engine, 'extractive_fallback');
  assert.equal(answer.rejectedCrossScopeCount, 2);
  assert.ok(answer.answer.includes('[1]') || answer.answer.includes('[2]'));
  assert.ok(answer.citations.length >= 1);
  assert.equal(answer.citations[0].targetKey.length > 0, true);
  assert.equal(answer.citations[0].sessionId.length > 0, true);
  assert.equal(answer.citations[0].itemId.length > 0, true);
  assert.equal(answer.answer.includes('AIzaSyD1234567890abcdefghij'), false);

  // 4. Visual query normalizer & ranker
  assert.equal(ragCore.normalizeVisualQuery('  sunset\n\tbeach   photo  '), 'sunset beach photo');
  assert.equal(ragCore.normalizeVisualQuery('a'.repeat(150)).length, 100);
  const vScopeA = ragCore.toAlphanumericVisionScope('hubA', 'mgrA');
  const vScopeB = ragCore.toAlphanumericVisionScope('hubB', 'mgrA');
  const rankedVisual = ragCore.rankVisualSearchHits({
    query: 'architecture diagram',
    visionHits: [
      { imagePath: '/cache/b/secret.jpg', scope: vScopeB, similarity: 0.99 },
      { imagePath: '/cache/a/arch.jpg', scope: vScopeA, similarity: 0.91 }
    ],
    manifestEntries: [
      {
        imagePath: '/cache/a/arch.jpg',
        scope: vScopeA,
        hubId: 'hubA',
        managerId: 'mgrA',
        sessionId: 'chat-1',
        machineId: 'm1',
        itemId: 'item-img-1',
        title: 'System Architecture',
        caption: 'architecture diagram draft',
        updatedAt: 1000
      },
      {
        imagePath: '/cache/a/notes.png',
        scope: vScopeA,
        hubId: 'hubA',
        managerId: 'mgrA',
        sessionId: 'chat-2',
        machineId: 'm1',
        itemId: 'item-img-2',
        title: 'Whiteboard Diagram',
        caption: 'diagram notes',
        updatedAt: 900
      }
    ],
    hubId: 'hubA',
    managerId: 'mgrA'
  });
  assert.equal(rankedVisual.length, 2);
  assert.equal(rankedVisual[0].imagePath, '/cache/a/arch.jpg');
  assert.equal(rankedVisual[0].source, 'vision_kit');
  assert.equal(rankedVisual[1].imagePath, '/cache/a/notes.png');
  assert.equal(rankedVisual[1].source, 'fallback_metadata');
  assert.equal(rankedVisual.some((h) => h.imagePath.includes('/cache/b/')), false);
});

test('LocalRagEngine redacts quoted multi-word/JSON secrets, keeps peak VisionKit scores, and avoids UTF-16 surrogate splits', () => {
  // 1. Quoted multi-word secrets and JSON key-value secrets must be redacted without swallowing sibling JSON fields
  const redacted = ragCore.redactSecretsForLocalInference(
    'password="correct horse battery" secret=\'two words here\' {"api_key": "my secret value", "ok": true}'
  );
  assert.equal(redacted.redactedText.includes('correct horse battery'), false);
  assert.equal(redacted.redactedText.includes('two words here'), false);
  assert.equal(redacted.redactedText.includes('my secret value'), false);
  assert.equal(redacted.redactedText.includes('"ok": true'), true);
  assert.equal(redacted.redactionCount, 3);

  // synthesizeExtractiveAnswer must scrub secrets from the returned query field too
  const scopeA = archiveCore.buildArchiveScope('hubA', 'mgrA', 0);
  const ans = ragCore.synthesizeExtractiveAnswer({
    query: 'deploy password="my secret passphrase"',
    hits: [
      {
        scope: scopeA,
        kind: 'message',
        refId: 'm-sec',
        chatKey: archiveCore.encodeArchiveChatKey('conversation', 'm1', 'chat-1'),
        title: 'a'.repeat(78) + '🚀' + 'tail',
        body: 'deploy checklist ' + 'b'.repeat(302) + '🚀' + 'tail',
        timestamp: 2000,
        score: 80,
        snippet: 'deploy checklist',
        ranges: []
      }
    ],
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });
  assert.equal(ans.query.includes('my secret passphrase'), false);
  // Title (max 80) and excerpt (max 320) must not end in a lone high surrogate before '…'
  const loneHigh = /[\uD800-\uDBFF](?![\uDC00-\uDFFF])/;
  assert.equal(loneHigh.test(ans.citations[0].title), false);
  assert.equal(loneHigh.test(ans.citations[0].excerpt), false);

  // normalizeVisualQuery must not split a surrogate pair at index 100
  const normQuery = ragCore.normalizeVisualQuery('a'.repeat(99) + '🚀tail');
  assert.equal(loneHigh.test(normQuery), false);
  assert.ok(normQuery.length <= 100);

  // 2. Duplicate visionHits for the same imagePath must keep the highest similarity score
  const vScope = ragCore.toAlphanumericVisionScope('hubA', 'mgrA');
  const rankedDup = ragCore.rankVisualSearchHits({
    query: 'diagram',
    visionHits: [
      { imagePath: '/cache/a/arch.jpg', scope: vScope, similarity: 0.91 },
      { imagePath: '/cache/a/arch.jpg', scope: vScope, similarity: 0.35 }
    ],
    manifestEntries: [
      {
        imagePath: '/cache/a/arch.jpg',
        scope: vScope,
        hubId: 'hubA',
        managerId: 'mgrA',
        sessionId: 'chat-1',
        machineId: 'm1',
        itemId: 'item-1',
        title: 'Arch',
        caption: 'diagram',
        updatedAt: 1000
      }
    ],
    hubId: 'hubA',
    managerId: 'mgrA'
  });
  assert.equal(rankedDup.length, 1);
  assert.equal(rankedDup[0].similarity, 0.91);
});

test('LocalAiBridge: 2in1 localChatModel/rag vs phone/tablet extractive fallback + per-hub vision deleteImage (never clearData)', async () => {
  mockEnv.prefsStore.clear();
  globalThis.__w34bClearDataCalls = 0;

  const bridge = new LocalAiBridge();
  await bridge.initialize({});

  const scopeA = archiveCore.buildArchiveScope('hubA', 'mgrA', 0);
  const sampleHits = [
    {
      scope: scopeA,
      kind: 'message',
      refId: 'm-1',
      chatKey: archiveCore.encodeArchiveChatKey('conversation', 'm1', 'chat-1'),
      title: 'Release Sync',
      body: 'Wave 34B adds local RAG Q&A and semantic image search.',
      timestamp: 5000,
      score: 90,
      snippet: 'Wave 34B adds local RAG Q&A',
      ranges: []
    }
  ];

  // 1. Phone/emulator: canIUse = false -> deterministic extractive_fallback
  setLocalAiCapabilityProbeForTest(() => false);
  setLocalAiAdaptersForTest(undefined);
  const fallbackRes = await bridge.answerFromArchive({
    query: 'What does Wave 34B add?',
    hits: sampleHits,
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });
  assert.equal(fallbackRes.engine, 'extractive_fallback');
  assert.match(fallbackRes.answer, /Wave 34B/);
  assert.equal(fallbackRes.citations.length, 1);
  assert.equal(bridge.getDiagnostics().activeRagEngine, 'extractive_fallback');

  // 2. 2in1: canIUse LocalChatModel = true -> invokes localChatModel adapter
  const chatCalls = [];
  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.DataAugmentation.LocalChatModel');
  setLocalAiAdaptersForTest({
    localChatModel: {
      async init() { return true; },
      async chat(info, config, cb) {
        chatCalls.push({ info, config });
        cb(undefined, { questionId: info.questionId, content: 'Grounded answer: Wave 34B supports local Q&A [1].', isFinished: true });
      }
    }
  });
  const localModelRes = await bridge.answerFromArchive({
    query: 'What does Wave 34B add?',
    hits: sampleHits,
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });
  assert.equal(localModelRes.engine, 'local_chat_model');
  assert.equal(chatCalls.length, 1);
  assert.ok(Buffer.byteLength(chatCalls[0].info.content, 'utf8') <= 4000);
  assert.match(localModelRes.answer, /Grounded answer/);

  // 3. 2in1: RAG + Retrieval + LocalChatModel = true -> uses rag_kit (passes scrubbed user question, scrubs RagSession streamChat prompts, closes session)
  let ragClosed = false;
  let capturedRagQuestion = '';
  const capturedStreamChatPrompts = [];
  setLocalAiCapabilityProbeForTest((cap) =>
    cap === 'SystemCapability.DataAugmentation.RAG' ||
    cap === 'SystemCapability.DataAugmentation.Retrieval' ||
    cap === 'SystemCapability.DataAugmentation.LocalChatModel'
  );
  setLocalAiAdaptersForTest({
    localChatModel: {
      async init() { return true; },
      async chat(info, _cfg, cb) {
        capturedStreamChatPrompts.push(info.content);
        cb(undefined, { questionId: info.questionId, content: 'LLM ok', isFinished: true });
      }
    },
    rag: {
      async createRagSession(_ctx, cfg) {
        return {
          async streamRun(q, _runCfg, cb) {
            capturedRagQuestion = q;
            await cfg.llm.streamChat(
              'Raw FTS row with Bearer raw_fts_secret_999 and sk-rawftssecret123456',
              () => {}
            );
            cb(undefined, { type: 2, answer: { chunk: 'RAG kit answer [1].' }, isFinished: true });
            return 1;
          },
          async cancel() {},
          async close() { ragClosed = true; }
        };
      }
    }
  });
  const ragRes = await bridge.answerFromArchive({
    query: 'What does Wave 34B add? Bearer query_secret_123',
    hits: sampleHits,
    hubId: 'hubA',
    managerId: 'mgrA',
    expectedEpoch: 0
  });
  assert.equal(ragRes.engine, 'rag_kit');
  assert.equal(ragClosed, true);
  assert.match(ragRes.answer, /RAG kit answer/);
  assert.equal(capturedRagQuestion.startsWith('Answer the question strictly'), false, 'streamRun must receive scrubbed user question, not finalPrompt');
  assert.equal(capturedRagQuestion.includes('query_secret_123'), false);
  assert.match(capturedRagQuestion, /What does Wave 34B add\?/);
  assert.equal(capturedStreamChatPrompts.length, 1);
  assert.equal(capturedStreamChatPrompts[0].includes('raw_fts_secret_999'), false, 'streamChat must redact raw FTS secrets before localChatModel.chat');
  assert.equal(capturedStreamChatPrompts[0].includes('sk-rawftssecret123456'), false);

  // 3b. retrieveWithKit reads recalled fields from item.columns[...] per API 26 RdbRecords/ItemInfo
  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.DataAugmentation.Retrieval');
  setLocalAiAdaptersForTest({
    retrieval: {
      async getRetriever() {
        return {
          async retrieveRdb() {
            return {
              records: [
                {
                  primaryKey: 'r-1',
                  score: 0.92,
                  columns: {
                    scope: scopeA,
                    kind: 'knowledge',
                    ref_id: 'kb-col-1',
                    chat_key: 'projects',
                    title: 'Column Title',
                    body: 'Body from ItemInfo.columns'
                  }
                },
                {
                  primaryKey: 'r-other',
                  score: 0.99,
                  columns: {
                    scope: archiveCore.buildArchiveScope('hubB', 'mgrA', 0),
                    kind: 'message',
                    ref_id: 'leak-col',
                    chat_key: 'c1',
                    title: 'Leak',
                    body: 'Should be rejected'
                  }
                }
              ]
            };
          }
        };
      }
    }
  });
  const retrievedHits = await bridge.retrieveWithKit('Column', scopeA, 10);
  assert.equal(retrievedHits.length, 1);
  assert.equal(retrievedHits[0].refId, 'kb-col-1');
  assert.equal(retrievedHits[0].kind, 'knowledge');
  assert.equal(retrievedHits[0].title, 'Column Title');
  assert.equal(retrievedHits[0].body, 'Body from ItemInfo.columns');

  // 4. VisionBase: index for hubA & hubB, search, purgeHub('hubA') deletes ONLY hubA via deleteImage, NEVER clearData()
  const inserted = [];
  const deleted = [];
  let released = false;
  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      async init() { return true; },
      async insertImage(imagePath, scope) {
        inserted.push({ imagePath, scope });
        return true;
      },
      async search(query, scope) {
        return inserted
          .filter((item) => item.scope === scope && query.includes('diagram'))
          .map((item) => ({ imagePath: item.imagePath, scope: item.scope, similarity: 0.88 }));
      },
      async deleteImage(imagePath, scope) {
        deleted.push({ imagePath, scope });
        return true;
      },
      async release() { released = true; return true; }
    }
  });

  await bridge.indexImage('hubA', 'mgrA', {
    imagePath: '/cache/hubA/diagram-1.png',
    sessionId: 'chat-a1',
    machineId: 'm1',
    itemId: 'img-a1',
    title: 'Diagram A1',
    caption: 'architecture diagram'
  });
  await bridge.indexImage('hubB', 'mgrB', {
    imagePath: '/cache/hubB/diagram-2.png',
    sessionId: 'chat-b1',
    machineId: 'm2',
    itemId: 'img-b1',
    title: 'Diagram B1',
    caption: 'architecture diagram'
  });

  assert.equal(inserted.length, 2);
  assert.match(inserted[0].scope, /^[A-Za-z0-9]{1,32}$/);
  assert.notEqual(inserted[0].scope, inserted[1].scope);

  const hitsA = await bridge.searchImages('hubA', 'mgrA', 'architecture diagram');
  assert.equal(hitsA.length, 1);
  assert.equal(hitsA[0].imagePath, '/cache/hubA/diagram-1.png');

  await bridge.purgeHub('hubA');
  assert.equal(globalThis.__w34bClearDataCalls, 0, 'purgeHub MUST NEVER call clearData()');
  assert.deepEqual(deleted, [{
    imagePath: '/cache/hubA/diagram-1.png',
    scope: ragCore.toAlphanumericVisionScope('hubA', 'mgrA')
  }]);

  // Sibling hubB search still works after hubA is purged!
  const hitsB = await bridge.searchImages('hubB', 'mgrB', 'architecture diagram');
  assert.equal(hitsB.length, 1);
  assert.equal(hitsB[0].imagePath, '/cache/hubB/diagram-2.png');

  // Regression #5b: requireManifest rejects stale unpurged native visionHits even when manifest is empty
  const staleNativeOnly = ragCore.rankVisualSearchHits({
    query: 'architecture diagram',
    visionHits: [{ imagePath: '/cache/hubA/stale-unpurged.png', scope: ragCore.toAlphanumericVisionScope('hubA', 'mgrA'), similarity: 0.99 }],
    manifestEntries: [],
    hubId: 'hubA',
    managerId: 'mgrA',
    requireManifest: true
  });
  assert.deepEqual(staleNativeOnly, []);

  // Regression #5a: late initialize() after purgeHub() prunes retired hub from prefs and never resurrects it
  const lateBridge = new LocalAiBridge();
  const lateScopeA = ragCore.toAlphanumericVisionScope('hubLate', 'mgrA');
  const prefsBucket = new Map();
  prefsBucket.set('hub:hubLate', JSON.stringify([{
    imagePath: '/cache/hubLate/old.png',
    scope: lateScopeA,
    hubId: 'hubLate',
    managerId: 'mgrA',
    sessionId: 's1',
    machineId: 'm1',
    itemId: 'i1',
    title: 'Old Diagram',
    caption: 'architecture diagram',
    updatedAt: 100
  }]));
  mockEnv.prefsStore.set('persona_local_ai_vision_v1', prefsBucket);
  await lateBridge.purgeHub('hubLate');
  await lateBridge.initialize({});
  assert.deepEqual(await lateBridge.searchImages('hubLate', 'mgrA', 'architecture diagram'), []);
  assert.equal(prefsBucket.has('hub:hubLate'), false);

  await bridge.release();
  assert.equal(released, true);

  // Also verify non-comment source code of LocalAiBridge.ets never invokes clearData() and has no top-level extends rag.ChatLLM
  const bridgeNoComments = readEts('platform/LocalAiBridge.ets')
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/\/\/[^\n]*/g, '');
  assert.equal(/\bclearData\s*\(/.test(bridgeNoComments), false, 'LocalAiBridge.ets must never call clearData()');
  assert.equal(/extends\s+rag\.ChatLLM/.test(bridgeNoComments), false, 'LocalAiBridge.ets must not declare top-level extends rag.ChatLLM');

  setLocalAiAdaptersForTest(undefined);
  setLocalAiCapabilityProbeForTest(undefined);
});

test('ConfidentialVault & CredentialVault: AssetStoreKit lifecycle, ConfidentialSpace enclave vs deterministic redaction fallback', async () => {
  mockEnv.assetStore.clear();
  const credVault = new CredentialVault({});
  await credVault.put('hubA', 'device-tok-1');
  assert.equal(await credVault.get('hubA'), 'device-tok-1');

  const confVault = new ConfidentialVault({});
  // 1. Default / unavailable ConfidentialSpace -> asset_store_fallback
  setConfidentialVaultProbeForTest(() => false);
  setConfidentialSpaceRunnerForTest(undefined);
  const statusFallback = confVault.probeCapability();
  assert.equal(statusFallback.mode, 'asset_store_fallback');
  assert.equal(statusFallback.capabilitySupported, false);

  const key1 = await confVault.ensureProtectionKey('hubA');
  assert.ok(key1.length > 0);
  const key2 = await confVault.rotateProtectionKey('hubA');
  assert.notEqual(key1, key2);
  assert.equal(await confVault.getSecret('hubA'), key2);
  // CredentialVault entry for hubA must remain isolated from ConfidentialVault entry
  assert.equal(await credVault.get('hubA'), 'device-tok-1');

  const redactionFallback = await confVault.redactForLocalInference(
    'hubA',
    'Connect with Bearer my_secret_token_999 and password=hunter2'
  );
  assert.equal(redactionFallback.mode, 'asset_store_fallback');
  assert.equal(redactionFallback.enclaveUsed, false);
  assert.ok(redactionFallback.redactionCount >= 2);
  assert.equal(redactionFallback.redactedText.includes('my_secret_token_999'), false);
  assert.equal(redactionFallback.redactedText.includes('hunter2'), false);

  // 2. ConfidentialSpace available -> runs enclave handle, stops handle, falls back on error
  let stopped = false;
  setConfidentialVaultProbeForTest((cap) => cap === 'SystemCapability.Security.ConfidentialSpace');
  setConfidentialSpaceRunnerForTest(async (_appPath, _argv) => {
    let dataCb = null;
    return {
      onReceiveData(cb) { dataCb = cb; },
      offReceiveData() { dataCb = null; },
      onReceiveDataError() {},
      offReceiveDataError() {},
      async sendData(_bytes) {
        dataCb?.(new TextEncoder().encode('Enclave sanitized output'));
      },
      stop() { stopped = true; }
    };
  });
  const statusEnclave = confVault.probeCapability();
  assert.equal(statusEnclave.mode, 'confidential_enclave');
  const redactionEnclave = await confVault.redactForLocalInference('hubA', 'Raw text');
  assert.equal(redactionEnclave.mode, 'confidential_enclave');
  assert.equal(redactionEnclave.enclaveUsed, true);
  assert.equal(redactionEnclave.redactedText, 'Enclave sanitized output');
  assert.equal(stopped, true);

  // Enclave error -> stops handle and falls back cleanly
  let errorStopped = false;
  setConfidentialSpaceRunnerForTest(async () => ({
    onReceiveData() {},
    offReceiveData() {},
    onReceiveDataError() {},
    offReceiveDataError() {},
    async sendData() { throw new Error('1028700008'); },
    stop() { errorStopped = true; }
  }));
  const errFallback = await confVault.redactForLocalInference('hubA', 'token=secret_abc_123');
  assert.equal(errorStopped, true);
  assert.equal(errFallback.mode, 'asset_store_fallback');
  assert.equal(errFallback.redactedText.includes('secret_abc_123'), false);

  await confVault.remove('hubA');
  assert.equal(await confVault.getSecret('hubA'), null);
  assert.equal(await credVault.get('hubA'), 'device-tok-1');

  setConfidentialSpaceRunnerForTest(undefined);
  setConfidentialVaultProbeForTest(undefined);
});

test('ClientModel: askLocalArchive, searchVisualArchive, scope generation fencing, and forgetProfile cleanup', async () => {
  mockEnv.assetStore.clear();
  mockEnv.prefsStore.clear();
  globalThis.__w34bClearDataCalls = 0;

  const db = new DatabaseSync(':memory:');
  globalThis.__w34bArchiveFactory = async () => createSqliteAdapter(db);
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(db));
  setLocalAiCapabilityProbeForTest(() => false);
  setLocalAiAdaptersForTest(undefined);
  setConfidentialVaultProbeForTest(() => false);
  setConfidentialSpaceRunnerForTest(undefined);

  const model = new ClientModel();
  try {
    await model.initialize({});
    const profileA = new HubProfile('hubA', 'Hub A', 'https://huba.example.test');
    profileA.hubId = 'hubA';
    profileA.manager = 'mgrA';
    model.profile = profileA;
    model.profiles = [profileA];
    model.demo = false;
    model.archiveStore.allowHub('hubA');
    model.localAiBridge.allowHub('hubA');

    const row = ResourceRow.from({ id: 'chat-1', session_id: 'chat-1', machine_id: 'm1', title: 'Wave 34B Notes' }, 'conversation');
    model.conversations = [row];

    await model.archiveStore.indexConversations(model.archiveScope(), [
      { id: archiveCore.encodeArchiveChatKey('conversation', 'm1', 'chat-1'), title: 'Wave 34B Notes', summary: 'ConfidentialSpace vault uses AssetStoreKit fallback.', updatedAt: 5000 }
    ]);
    await model.indexVisualArchiveImage('/cache/hubA/ui-spec.png', row, 'img-1', 'Wave 34B UI Spec');

    const ragAnswer = await model.askLocalArchive('ConfidentialSpace AssetStoreKit', 'chats');
    assert.equal(ragAnswer.engine, 'extractive_fallback');
    assert.ok(ragAnswer.citations.length >= 1);
    const citedRow = model.rowFromRagCitation(ragAnswer.citations[0]);
    assert.equal(citedRow?.id, 'chat-1');

    const visualHits = await model.searchVisualArchive('Wave 34B Spec');
    assert.equal(visualHits.length, 1);
    assert.equal(visualHits[0].imagePath, '/cache/hubA/ui-spec.png');
    const visualRow = model.rowFromVisualHit(visualHits[0]);
    assert.equal(visualRow?.id, 'chat-1');

    const diag = model.getLocalAiDiagnostics();
    assert.equal(diag.ai.activeRagEngine, 'extractive_fallback');
    assert.equal(diag.vault.mode, 'asset_store_fallback');
    assert.ok(model.localAiDiagnosticsSummary().length > 0);

    // Scope/generation fencing: mid-flight hub switch discards stale RAG answer
    setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.DataAugmentation.LocalChatModel');
    setLocalAiAdaptersForTest({
      localChatModel: {
        async init() { return true; },
        async chat(info, _cfg, cb) {
          model.profile = new HubProfile('hubB', 'Hub B', 'https://hubb.example.test');
          cb(undefined, { questionId: info.questionId, content: 'Stale hubA answer', isFinished: true });
        }
      }
    });
    const fencedAnswer = await model.askLocalArchive('ConfidentialSpace', 'chats');
    assert.equal(fencedAnswer.answer, '');
    assert.deepEqual(fencedAnswer.citations, []);
    model.profile = profileA;
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(() => false);

    await model.forgetProfile('hubA');
    assert.equal(globalThis.__w34bClearDataCalls, 0);
    const afterPurge = await model.localAiBridge.searchImages('hubA', 'mgrA', 'Wave 34B');
    assert.deepEqual(afterPurge, []);
  } finally {
    stopClientTimers(model);
    await model.shutdown();
    setIndexedArchiveRdbFactoryForTest(undefined);
    globalThis.__w34bArchiveFactory = undefined;
  }
});

test('UI wiring, ArkUI V2 / 4-Morph / design-system compliance, and 4-locale local_ai_rag.json parity', () => {
  const searchSrc = readEts('components/AssistantSearchSheet.ets');
  const settingsSrc = readEts('components/SettingsPage.ets');

  // ArkUI V2 only
  for (const src of [searchSrc, settingsSrc]) {
    assert.match(src, /@ComponentV2/);
    assert.equal(/@Component\b(?!V2)/.test(src), false);
    assert.equal(/@State\b|@Prop\b|@Link\b/.test(src), false);
    assert.doesNotMatch(src, /#[0-9A-Fa-f]{6,8}\b/, 'zero hardcoded hex color literals');
  }

  // AssistantSearchSheet Wave 34B hooks
  assert.match(searchSrc, /assistant\.search\.rag\.card/);
  assert.match(searchSrc, /assistant\.search\.rag\.ask/);
  assert.match(searchSrc, /assistant\.search\.rag\.answer/);
  assert.match(searchSrc, /assistant\.search\.rag\.cite\./);
  assert.match(searchSrc, /ButtonStyles\.barTouchRegion\(Tokens\.controlCompact\)/);
  assert.match(searchSrc, /assistant\.search\.scope\.visual/);
  assert.match(searchSrc, /selectScope[\s\S]*this\.localArchiveHits\s*=\s*\[\]/);
  assert.match(searchSrc, /selectScope[\s\S]*this\.visualHits\s*=\s*\[\]/);
  assert.match(searchSrc, /selectScope[\s\S]*this\.ragAnswer\s*=\s*undefined/);
  assert.match(searchSrc, /clearSearchQuery\s*\(\)[\s\S]*this\.ragAnswer\s*=\s*undefined[\s\S]*this\.ragLoading\s*=\s*false[\s\S]*this\.ragSeq\+\+/);
  assert.equal((searchSrc.match(/this\.clearSearchQuery\(\)/g) || []).length >= 4, true, 'clear button and all 3 empty-state actions must invoke clearSearchQuery()');
  assert.equal(/ForEach\([\s\S]*JSON\.stringify/.test(searchSrc), false, 'ForEach keys must never use JSON.stringify');

  // SettingsPage Diagnostics row
  assert.match(settingsSrc, /settings\.diagnostics\.local_ai/);
  assert.match(settingsSrc, /localAiDiagnosticsSummary\(\)/);

  // 4-locale local_ai_rag.json parity
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keyMaps = new Map();
  for (const loc of locales) {
    const fileUrl = new URL(`${loc}/element/local_ai_rag.json`, resRoot);
    assert.equal(existsSync(fileUrl), true, `missing ${loc}/element/local_ai_rag.json`);
    const parsed = JSON.parse(readFileSync(fileUrl, 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 20);
    const map = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `empty translation for ${loc}:${entry.name}`);
      assert.equal(map.has(entry.name), false, `duplicate key ${loc}:${entry.name}`);
      map.set(entry.name, entry.value);
    }
    keyMaps.set(loc, map);
  }
  const baseKeys = [...keyMaps.get('base').keys()];
  const placeholderRe = /\{[a-zA-Z0-9_]+\}/g;
  for (const loc of locales.slice(1)) {
    assert.deepEqual([...keyMaps.get(loc).keys()], baseKeys, `key mismatch for ${loc}`);
    for (const key of baseKeys) {
      const basePh = (keyMaps.get('base').get(key).match(placeholderRe) || []).sort();
      const locPh = (keyMaps.get(loc).get(key).match(placeholderRe) || []).sort();
      assert.deepEqual(locPh, basePh, `placeholder mismatch for ${loc}:${key}`);
    }
  }
});

test('Regression #1: LocalAiBridge.ets loads cleanly when @kit.DataAugmentationKit and @kit.CoreVisionKit export {} (rag/localChatModel/retrieval/textSearchImage all undefined)', () => {
  const bridgeUrl = new URL('../entry/src/main/ets/platform/LocalAiBridge.ets', import.meta.url).href;
  const script = `
    import assert from 'node:assert/strict';
    import { existsSync, readFileSync } from 'node:fs';
    import { registerHooks, stripTypeScriptTypes } from 'node:module';

    registerHooks({
      resolve(specifier, context, next) {
        if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
          return { url: 'undef-kit:' + specifier, shortCircuit: true };
        }
        if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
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
        if (url === 'undef-kit:@kit.DataAugmentationKit' || url === 'undef-kit:@kit.CoreVisionKit') {
          return { format: 'module', shortCircuit: true, source: 'export const rag = undefined; export const localChatModel = undefined; export const retrieval = undefined; export const textSearchImage = undefined; export default {};' };
        }
        if (url.startsWith('undef-kit:')) {
          return { format: 'module', shortCircuit: true, source: 'export const relationalStore = { SecurityLevel: { S3: 3 } }; export const preferences = { async getPreferences() { return { getAllSync: () => ({}), putSync() {}, deleteSync() {}, async flush() {} }; } }; export const common = {}; export default {};' };
        }
        if (url.endsWith('.ets') || url.endsWith('.ts')) {
          return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) };
        }
        return next(url, context);
      }
    });

    const { LocalAiBridge } = await import(${JSON.stringify(bridgeUrl)});
    const bridge = new LocalAiBridge();
    await bridge.initialize({});
    const ans = await bridge.answerFromArchive({
      query: 'deploy',
      hits: [{
        scope: JSON.stringify(['hubA', 'mgrA', 0]),
        kind: 'message',
        refId: 'm1',
        chatKey: JSON.stringify(['conversation', 'm1', 'chat-1']),
        title: 'Deploy',
        body: 'Deploy safely offline.',
        timestamp: 100,
        score: 50,
        snippet: 'Deploy safely offline.',
        ranges: []
      }],
      hubId: 'hubA',
      managerId: 'mgrA',
      expectedEpoch: 0
    });
    assert.equal(ans.engine, 'extractive_fallback');
    assert.match(ans.answer, /Deploy safely offline/);
    assert.deepEqual(await bridge.searchImages('hubA', 'mgrA', 'deploy'), []);
  `;
  const res = spawnSync(process.execPath, ['--input-type=module', '-e', script], {
    cwd: fileURLToPath(new URL('..', import.meta.url)),
    encoding: 'utf8',
    timeout: 15000
  });
  assert.equal(res.status, 0, `subprocess failed:\nstdout:\n${res.stdout}\nstderr:\n${res.stderr}`);
});
