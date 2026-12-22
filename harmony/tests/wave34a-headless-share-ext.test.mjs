import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');
const resRoot = resolve(mainRoot, 'resources');

const runtime = {
  capabilities: new Set([
    'SystemCapability.Collaboration.SystemShare',
    'SystemCapability.DistributedDataManager.RelationalStore.Core',
    'SystemCapability.AI.OCR.TextRecognition',
    'SystemCapability.AI.NaturalLanguage.TextProcessing'
  ]),
  ocrText: 'Meet Alex tomorrow at 3pm at Blue Bottle https://example.com/plan',
  ocrThrow: false,
  nlpEntities: [],
  sharedRecords: [],
  openedFiles: [],
  closedFds: [],
  db: null,
  prefs: new Map()
};

globalThis.__w34aRuntime = runtime;
globalThis.canIUse = (cap) => runtime.capabilities.has(cap);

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
    async insert(table, values) {
      const cols = Object.keys(values);
      const placeholders = cols.map(() => '?').join(', ');
      db.prepare(`INSERT OR REPLACE INTO ${table}(${cols.join(', ')}) VALUES (${placeholders})`)
        .run(...cols.map((c) => values[c]));
    },
    async close() {}
  };
}

globalThis.__w34aCreateSqliteAdapter = createSqliteAdapter;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w34a-kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (/\.(?:ts|ets)$/.test(specifier)) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w34a-kit:@kit.ArkTS') return { format: 'module', shortCircuit: true, source: 'export const util = { generateRandomUUID: () => crypto.randomUUID() };' };
    if (url === 'w34a-kit:@kit.AbilityKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const common = {};
          export const AbilityConstant = {};
          export const Want = {};
          export class ShareExtensionAbility {
            constructor() {
              this.context = { resourceManager: {}, applicationInfo: { name: 'com.example.persona.harmony' } };
            }
          }
          export class UIExtensionContentSession {}
        `
      };
    }
    if (url === 'w34a-kit:@kit.ShareKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const r = globalThis.__w34aRuntime;
          export const systemShare = {
            ShareAbilityResultCode: { ERROR: -1, BACK: 0, CLOSE: 1 },
            async getSharedData() {
              return { getRecords: () => r.sharedRecords.slice() };
            }
          };
        `
      };
    }
    if (url === 'w34a-kit:@kit.CoreFileKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const r = globalThis.__w34aRuntime;
          let nextFd = 100;
          export const fileIo = {
            OpenMode: { READ_ONLY: 0 },
            openSync(uri) { const fd = ++nextFd; r.openedFiles.push(uri); return { fd }; },
            closeSync(file) { r.closedFds.push(file.fd); }
          };
        `
      };
    }
    if (url === 'w34a-kit:@kit.ImageKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const image = {
            PixelMapFormat: { RGBA_8888: 3 },
            createImageSource() {
              return {
                async getImageInfo() { return { size: { width: 800, height: 600 } }; },
                async createPixelMap() { return { async release() {} }; },
                async release() {}
              };
            }
          };
        `
      };
    }
    if (url === 'w34a-kit:@kit.MediaLibraryKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const photoAccessHelper = { PhotoViewPicker: class {}, PhotoViewMIMETypes: { IMAGE_TYPE: "image/*" } };'
      };
    }
    if (url === 'w34a-kit:@kit.CoreVisionKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const r = globalThis.__w34aRuntime;
          export const textRecognition = {
            async init() { return true; },
            async recognizeText() {
              if (r.ocrThrow) throw new Error('ocr_failed');
              return {
                value: r.ocrText,
                blocks: r.ocrText ? [{ value: r.ocrText, lines: [{ value: r.ocrText, cornerPoints: [{ x: 0, y: 0 }] }] }] : []
              };
            },
            async release() {}
          };
        `
      };
    }
    if (url === 'w34a-kit:@kit.NaturalLanguageKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const r = globalThis.__w34aRuntime;
          export const EntityType = { DATETIME: 'datetime', LOCATION: 'location', URL: 'url', EMAIL: 'email', PHONE_NO: 'phoneNo' };
          export const textProcessing = {
            async getEntity() { return r.nlpEntities.slice(); }
          };
        `
      };
    }
    if (url === 'w34a-kit:@kit.LocalizationKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const resourceManager = {};'
      };
    }
    if (url === 'w34a-kit:@kit.ArkData') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const r = globalThis.__w34aRuntime;
          const makePref = (name) => {
            if (!r.prefs.has(name)) r.prefs.set(name, new Map());
            const m = r.prefs.get(name);
            return {
              getSync(k, def = '') { return m.has(k) ? m.get(k) : def; },
              async put(k, v) { m.set(k, v); },
              async flush() {}
            };
          };
          export const relationalStore = {
            SecurityLevel: { S2: 2, S3: 3 },
            ConflictResolution: { ON_CONFLICT_REPLACE: 5 },
            async getRdbStore(_ctx, cfg) {
              if (!r.db) r.db = new (globalThis.__w34aDatabaseSync)(':memory:');
              if (!r.dbAdapter) r.dbAdapter = globalThis.__w34aCreateSqliteAdapter(r.db);
              return r.dbAdapter;
            }
          };
          export const preferences = {
            removePreferencesFromCacheSync() {},
            async removePreferencesFromCache() {},
            getPreferencesSync(_ctx, cfg) { return makePref(cfg?.name || 'default'); },
            async getPreferences(_ctx, name) { return makePref(name || 'default'); }
          };
        `
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned) };
    }
    return next(url, context);
  }
});

globalThis.__w34aDatabaseSync = DatabaseSync;
globalThis.LocalStorage = class LocalStorage {
  constructor() { this.map = new Map(); }
  setOrCreate(k, v) { this.map.set(k, v); }
  get(k) { return this.map.get(k); }
};

const flow = await import('../entry/src/main/ets/core/ShareExtensionFlow.ts');
const { ShareExtensionPreFill } = await import('../entry/src/main/ets/platform/ShareExtensionPreFill.ets');
const {
  claimPendingShareHandoff,
  loadShareTargetsFromLocalStore,
  purgeShareHandoffsForHub,
  stageShareHandoff
} = await import('../entry/src/main/ets/platform/ShareHandoffStore.ets');
const { widgetSharedStore } = await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const { default: PersonaShareExtensionAbility } = await import('../entry/src/main/ets/shareability/PersonaShareExtensionAbility.ets');
const { buildTodoPrefillFromEntities, extractFallbackEntities } = await import('../entry/src/main/ets/core/NlpEntityFallback.ts');

function resetRuntime() {
  runtime.capabilities = new Set([
    'SystemCapability.Collaboration.SystemShare',
    'SystemCapability.DistributedDataManager.RelationalStore.Core',
    'SystemCapability.AI.OCR.TextRecognition',
    'SystemCapability.AI.NaturalLanguage.TextProcessing'
  ]);
  runtime.ocrText = 'Meet Alex tomorrow at 3pm at Blue Bottle https://example.com/plan';
  runtime.ocrThrow = false;
  runtime.nlpEntities = [];
  runtime.sharedRecords = [];
  runtime.openedFiles = [];
  runtime.closedFds = [];
  if (runtime.db) {
    try { runtime.db.close(); } catch (_) {}
  }
  runtime.db = new DatabaseSync(':memory:');
  runtime.dbAdapter = null;
  runtime.prefs.clear();
  widgetSharedStore.resetForTests();
}

test('1. Bounded payload normalization and unsafe URI rejection', () => {
  const longTitle = 'T'.repeat(500);
  const longText = 'X'.repeat(12000);
  const records = [
    { title: longTitle, content: longText, uri: 'https://example.com/article?id=42' },
    { uri: 'file://media/Photo/1/receipt.jpg', utd: 'general.image', title: 'receipt.jpg' },
    { uri: 'datashare:///media/photo/2.png', utd: 'general.png' },
    { uri: 'fd://19', title: 'shared.pdf' },
    { uri: 'javascript:alert(1)' },
    { uri: 'data:text/html,<script>alert(1)</script>' },
    { uri: 'vbscript:msgbox(1)' },
    { uri: 'file:///etc/passwd' },
    { uri: 'file:///proc/self/environ' },
    { uri: 'file://media/Photo/../../etc/shadow' },
    { uri: 'https://user:secret@example.com/private' },
    { content: 'javascript:void(0)' }
  ];

  const payload = flow.normalizeShareExtensionPayload(records);
  assert.equal(payload.hasContent, true);
  assert.equal(Array.from(payload.title).length, flow.MAX_SHARE_EXT_TITLE);
  assert.equal(Array.from(payload.text).length, flow.MAX_SHARE_EXT_TEXT);
  assert.equal(payload.url, 'https://example.com/article?id=42');
  assert.deepEqual(payload.mediaUris, [
    'file://media/Photo/1/receipt.jpg',
    'datashare:///media/photo/2.png',
    'fd://19'
  ]);
  assert.equal(payload.mediaItems[0].isImage, true);
  assert.equal(payload.mediaItems[1].isImage, true);
  assert.equal(payload.mediaItems[2].isImage, false);
  assert.ok(payload.rejectedUris.includes('javascript:alert(1)'));
  assert.ok(payload.rejectedUris.includes('file:///etc/passwd'));
  assert.ok(payload.rejectedUris.includes('file:///proc/self/environ'));
  assert.ok(payload.rejectedUris.includes('file://media/Photo/../../etc/shadow'));
  assert.ok(payload.rejectedUris.includes('https://user:secret@example.com/private'));

  // URI scheme validation checks
  assert.equal(flow.isSafeSharedMediaUri('file://com.example.app/data/storage/el2/base/haps/a.png'), true);
  assert.equal(flow.isSafeSharedMediaUri('file:///data/storage/el2/distributedfiles/doc.pdf'), true);
  assert.equal(flow.isSafeSharedMediaUri('file:///system/etc/hosts'), false);
  assert.equal(flow.isSafeSharedMediaUri('file:///data/local/tmp/x'), false);

  // Record cap & media URI cap
  const manyMedia = Array.from({ length: 16 }, (_, i) => ({ uri: `file://media/Photo/${i}/img.jpg` }));
  const capped = flow.normalizeShareExtensionPayload(manyMedia);
  assert.equal(capped.mediaUris.length, flow.MAX_SHARE_EXT_MEDIA_URIS);
});

test('2. Target picker state model enforces zero auto-send and explicit send confirmation', () => {
  const payload = flow.normalizeShareExtensionPayload([
    { title: 'Build Check', content: 'Review PR #23062', uri: 'https://example.com/pr/23062' }
  ]);
  const targets = flow.buildDefaultShareTargets('hub-1', 'Studio Hub', 'personal', [
    {
      id: 'session:mac-1:s-1',
      kind: 'session',
      label: 'Harmony Build',
      subtitle: 'Mac Studio',
      profileId: 'hub-1',
      managerId: 'personal',
      machineId: 'mac-1',
      sessionId: 's-1'
    }
  ]);

  let state = flow.createInitialShareExtensionState(payload, targets, undefined, true);
  assert.equal(state.mode, 'draft');
  assert.equal(state.autoSend, false);
  assert.equal(state.confirmSendArmed, false);
  assert.equal(state.selectedTargetId, 'assistant:main');
  assert.equal(flow.canDispatchConfirmedSend(state, true), false);

  // Switching to 'send' resets confirmSendArmed=false and still forbids sending until explicitly armed
  state = flow.setShareExtensionMode(state, 'send');
  assert.equal(state.mode, 'send');
  assert.equal(state.confirmSendArmed, false);
  assert.equal(state.autoSend, false);
  assert.equal(flow.canDispatchConfirmedSend(state, true), false);

  // Arming without tapping confirm is still false
  state = flow.setShareExtensionConfirmArmed(state, true);
  assert.equal(state.confirmSendArmed, true);
  assert.equal(flow.canDispatchConfirmedSend(state, false), false);
  assert.equal(flow.canDispatchConfirmedSend(state, true), true);

  // Switching back to 'todo' disarms confirmSendArmed immediately
  state = flow.setShareExtensionMode(state, 'todo');
  assert.equal(state.confirmSendArmed, false);
  assert.equal(flow.canDispatchConfirmedSend(state, true), false);

  // Parsing an untrusted envelope that attempts autoSend: true still forces autoSend: false
  const env = flow.buildShareHandoffEnvelope(state, 'tok-safe-1', 1000000);
  const tampered = JSON.parse(flow.serializeShareHandoffEnvelope(env));
  tampered.autoSend = true;
  const reparsed = flow.parseShareHandoffEnvelope(JSON.stringify(tampered), 1000100);
  assert.ok(reparsed);
  assert.equal(reparsed.autoSend, false);
});

test('3. Pre-upload OCR + NLP merge deduplicates title/URL and degrades gracefully when OCR/NLP unsupported', async () => {
  resetRuntime();
  const refMs = Date.parse('2026-12-04T09:00:00Z');
  const payload = flow.normalizeShareExtensionPayload([
    {
      title: 'Coffee Sync',
      content: 'https://example.com/plan',
      uri: 'file://media/Photo/9/note.png',
      utd: 'general.png'
    }
  ]);

  // 3a. Pure mergeSharePrefill deduplicates title and URL
  const fakeEntities = extractFallbackEntities('Coffee Sync tomorrow at 3pm at Blue Bottle https://example.com/plan alice@example.com', refMs);
  const fakePrefill = buildTodoPrefillFromEntities(fakeEntities, 'fallback');
  const merged = flow.mergeSharePrefill(payload, 'Coffee Sync\ntomorrow at 3pm at Blue Bottle\nhttps://example.com/plan', fakePrefill);
  assert.equal(merged.dueDate, '2026-12-05');
  assert.ok(merged.dueAt.includes('15:00'));
  assert.equal(merged.location, 'Blue Bottle');
  assert.deepEqual(merged.urls, ['https://example.com/plan']);
  assert.deepEqual(merged.emails, ['alice@example.com']);
  assert.equal(merged.draftText.split('https://example.com/plan').length - 1, 1, 'URL must not be duplicated');
  assert.equal(merged.draftText.split('Coffee Sync').length - 1, 1, 'Title must not be duplicated');

  // 3b. ShareExtensionPreFill runs Vision OCR + NLP when supported
  const fullRes = await ShareExtensionPreFill.extractTextAndEntities(payload, true, refMs);
  assert.equal(fullRes.ocrSupported, true);
  assert.ok(fullRes.ocrText.includes('Blue Bottle'));
  assert.equal(fullRes.merged.location, 'Blue Bottle');
  assert.equal(fullRes.merged.dueDate, '2026-12-05');
  assert.deepEqual(runtime.openedFiles, ['file://media/Photo/9/note.png']);

  // 3c. Graceful degradation on unsupported emulator (OCR + NLP syscaps off) -> image-only payload falls back cleanly
  runtime.capabilities.clear();
  const imgOnly = flow.normalizeShareExtensionPayload([
    { uri: 'file://media/Photo/10/receipt.jpg', utd: 'general.jpeg' }
  ]);
  const degraded = await ShareExtensionPreFill.extractTextAndEntities(imgOnly, true, refMs);
  assert.equal(degraded.ocrSupported, false);
  assert.equal(degraded.nlpSupported, false);
  assert.equal(degraded.ocrText, '');
  assert.equal(degraded.merged.usedFallbackSummary, true);
  assert.match(degraded.merged.draftText, /receipt\.jpg/);
  assert.equal(degraded.merged.todoTitle, 'receipt.jpg');

  // 3d. Text fallback NLP still extracts entities when native NLP is disabled
  const textPayload = flow.normalizeShareExtensionPayload([
    { title: 'Submit report tomorrow at 10am in Room 302' }
  ]);
  const textFallback = await ShareExtensionPreFill.extractTextAndEntities(textPayload, false, refMs);
  assert.equal(textFallback.prefill.source, 'fallback');
  assert.equal(textFallback.merged.dueDate, '2026-12-05');
  assert.equal(textFallback.merged.location, 'Room 302');
});

test('4. Cold WAL handoff envelope serialize/consume enforces strict idempotency in SQLite WAL', async () => {
  resetRuntime();
  const ctx = {};
  const payload = flow.normalizeShareExtensionPayload([
    { title: 'Review Wave 34A', content: 'Check WAL idempotency', uri: 'https://example.com/23062' }
  ]);
  const targets = flow.buildDefaultShareTargets('hub-1', 'Work Hub', 'personal', [
    {
      id: 'session:m1:s1',
      kind: 'session',
      label: 'Agent S1',
      subtitle: 'Mac',
      profileId: 'hub-1',
      managerId: 'personal',
      machineId: 'm1',
      sessionId: 's1'
    }
  ]);
  let state = flow.createInitialShareExtensionState(payload, targets);
  state = { ...state, selectedTargetId: 'session:m1:s1', dueDate: '2026-12-06', location: 'Studio' };
  state = flow.setShareExtensionMode(state, 'todo');

  const env = flow.buildShareHandoffEnvelope(state, 'tok-wal-100', Date.now());
  const staged = await stageShareHandoff(ctx, env);
  assert.equal(staged, true);

  const claim = await claimPendingShareHandoff(ctx, 'tok-wal-100');
  const first = claim.envelope;
  assert.ok(first);
  assert.equal(first.token, 'tok-wal-100');
  assert.equal(first.mode, 'draft');
  assert.equal(first.autoSend, false);
  assert.equal(first.targetMachineId, 'm1');
  assert.equal(first.targetSessionId, 's1');
  assert.equal(first.todoDueDate, '2026-12-06');
  assert.equal(first.todoLocation, 'Studio');

  assert.equal(await claim.acknowledge(), true);
  // Acknowledged reviews cannot be reclaimed.
  const second = await claimPendingShareHandoff(ctx, 'tok-wal-100');
  assert.equal(second, undefined);

  // Re-staging the same token is rejected by consumed-token ledger (no duplicate replay!)
  await stageShareHandoff(ctx, env);
  const replay = await claimPendingShareHandoff(ctx, 'tok-wal-100');
  assert.equal(replay, undefined);

  // Expired envelope is rejected & cleaned up cleanly
  const expiredDecision = flow.consumeShareHandoffFromStoreState(
    flow.serializeShareHandoffEnvelope({ ...env, token: 'tok-expired', createdAtMs: 1000, expiresAtMs: 2000 }),
    '',
    '',
    5000
  );
  assert.equal(expiredDecision.envelope, undefined);
  assert.equal(expiredDecision.expired, true);
  assert.equal(expiredDecision.nextEnvelopeRaw, '');

  // LocalStore target loader returns defaults safely even without seeded DB tables
  const loadedTargets = await loadShareTargetsFromLocalStore(ctx);
  assert.ok(loadedTargets.length >= 1);
  assert.equal(loadedTargets[0].id, 'assistant:main');
});

test('5. PersonaShareExtensionAbility loads ShareSheetPage via LocalStorage and releases on session destroy', async () => {
  resetRuntime();
  runtime.sharedRecords = [
    { utd: 'general.plain-text', title: 'Shared Snippet', content: 'Review at 4pm', uri: 'https://example.com/snippet' }
  ];
  const loaded = [];
  const session = {
    loadContent(page, storage) {
      loaded.push({ page, storage });
    }
  };

  const ability = new PersonaShareExtensionAbility();
  ability.onCreate({});
  ability.onSessionCreate({ action: 'ohos.want.action.sendData', uri: '', parameters: {} }, session);

  assert.equal(loaded.length, 1);
  assert.equal(loaded[0].page, 'pages/ShareSheetPage');
  const bridge = loaded[0].storage.get('shareLaunchBridge');
  assert.ok(bridge);
  assert.equal(loaded[0].storage.get('shareSession'), session);

  // Wait for async systemShare.getSharedData resolution
  await new Promise((resolve) => setTimeout(resolve, 10));
  const resolved = JSON.parse(bridge.payloadJson);
  assert.equal(resolved.title, 'Shared Snippet');
  assert.equal(resolved.url, 'https://example.com/snippet');

  ability.onSessionDestroy(session);
  assert.equal(bridge.disposed, true);
  ability.onDestroy();
});

test('6. Manifest, main_pages, EntryAbility, ClientModel, Index, ShareSheetPage, and 4-locale headless_share_ext.json parity', () => {
  const mainPages = JSON.parse(readFileSync(resolve(resRoot, 'base/profile/main_pages.json'), 'utf8'));
  assert.ok(mainPages.src.includes('pages/ShareSheetPage'), 'main_pages.json must register pages/ShareSheetPage');

  const moduleJson = JSON.parse(readFileSync(resolve(mainRoot, 'module.json5'), 'utf8'));
  const entryAbility = moduleJson.module.abilities.find((a) => a.name === 'EntryAbility');
  assert.ok(entryAbility, 'EntryAbility must remain intact');
  assert.ok(entryAbility.skills.some((s) => (s.actions || []).includes('ohos.want.action.sendData')));

  const shareExt = moduleJson.module.extensionAbilities.find((e) => e.name === 'PersonaShareExtensionAbility');
  assert.ok(shareExt, 'PersonaShareExtensionAbility must be registered in module.json5');
  assert.equal(shareExt.type, 'share');
  assert.equal(shareExt.exported, true);
  assert.equal(shareExt.srcEntry, './ets/shareability/PersonaShareExtensionAbility.ets');
  assert.ok(shareExt.skills.some((s) => (s.actions || []).includes('ohos.want.action.sendData')));

  const readEts = (rel) => readFileSync(resolve(etsRoot, rel), 'utf8');
  const sheetSrc = readEts('pages/ShareSheetPage.ets');
  assert.doesNotMatch(sheetSrc, /#[0-9A-Fa-f]{6,8}\b/, 'ShareSheetPage.ets must have zero hex literals');
  assert.match(sheetSrc, /Tokens\.controlBar/, 'ShareSheetPage.ets must use Tokens.controlBar 44vp touch targets');
  assert.match(sheetSrc, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  assert.match(sheetSrc, /\.accessibilityText\(/);
  assert.doesNotMatch(sheetSrc, /sendShareMessage|HeadlessHubService/);
  assert.match(sheetSrc, /terminateSelfWithResult|terminateSelf/);

  const entrySrc = readEts('entryability/EntryAbility.ets');
  assert.match(entrySrc, /claimPendingShareHandoff\(/);
  assert.match(entrySrc, /extractShareHandoffTokenFromWant\(/);
  assert.match(entrySrc, /receiveShareHandoff\(/);

  const clientSrc = readEts('models/ClientModel.ets');
  assert.match(clientSrc, /receiveShareHandoff\(/);
  assert.match(clientSrc, /envelope\.autoSend !== false/);

  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /consumeShareHandoff\(/);
  assert.match(indexSrc, /pendingShareHandoffRevision/);

  // 4-locale parity & zero collisions for headless_share_ext.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const baseDoc = JSON.parse(readFileSync(resolve(resRoot, 'base/element/headless_share_ext.json'), 'utf8'));
  const baseKeys = baseDoc.string.map((s) => s.name).sort();
  assert.ok(baseKeys.length >= 30);
  assert.equal(new Set(baseKeys).size, baseKeys.length);

  for (const loc of locales) {
    const dir = resolve(resRoot, loc, 'element');
    const locDoc = JSON.parse(readFileSync(resolve(dir, 'headless_share_ext.json'), 'utf8'));
    const locKeys = locDoc.string.map((s) => s.name).sort();
    assert.deepEqual(locKeys, baseKeys, `${loc} headless_share_ext.json keys mismatch`);
    for (const entry of locDoc.string) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0);
    }
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json') || file === 'headless_share_ext.json') continue;
      const other = JSON.parse(readFileSync(resolve(dir, file), 'utf8'));
      for (const entry of (other.string || [])) {
        assert.equal(baseKeys.includes(entry.name), false, `${loc}: collision ${entry.name} with ${file}`);
      }
    }
  }

  // Every tr('share_ext_*') and $string:share_extension_* ref exists in headless_share_ext.json
  for (const m of sheetSrc.matchAll(/\btr\(\s*'([a-zA-Z0-9_]+)'\s*\)/g)) {
    assert.ok(baseKeys.includes(m[1]), `ShareSheetPage.ets missing key ${m[1]} in headless_share_ext.json`);
  }
  assert.ok(baseKeys.includes('share_extension_ability_label'));
  assert.ok(baseKeys.includes('share_extension_ability_desc'));
});

test('7. Review regressions: authority-@ / double-encoded traversal / host-file rejection, WAL forget purge, atomic select() share draft, preFillSeq/userEditedDraft, and EntryAbility recheck', async () => {
  // Finding 4: Authority-@, double-encoded traversal, and arbitrary host-based file:// rejection
  assert.equal(flow.isSafeShareHttpUrl('https://secret-token@example.com/private'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://user:@example.com/private'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://example.com/@alice/post?email=a@b.com'), true);

  assert.equal(flow.isSafeSharedMediaUri('file://localhost/Users/secret.txt'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://evil-host/share/photo.png'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://com.example.app/etc/passwd'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://media/Photo/%252e%252e/etc/passwd'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://docs/%252e%252e/secret.txt'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://com.example.app/data/storage/el2/base/haps/a.png'), true);
  assert.equal(flow.isSafeSharedMediaUri('file:///data/storage/el2/distributedfiles/doc.pdf'), true);

  // Minor: rejectedUris deduplicates after clipping
  const longBad = 'javascript:' + 'a'.repeat(flow.MAX_SHARE_EXT_URI + 50);
  const dupRejected = flow.normalizeShareExtensionPayload([{ uri: longBad + '1' }, { uri: longBad + '2' }]);
  assert.equal(dupRejected.rejectedUris.length, 1);

  // Finding 2: purgeShareHandoffsForHub purges WAL entries scoped to forgotten Hub (and unscoped on last Hub)
  resetRuntime();
  const ctx = {};
  const payload = flow.normalizeShareExtensionPayload([{ title: 'Hub B note', content: 'Draft for Hub B' }]);
  const stateHubB = flow.createInitialShareExtensionState(
    payload,
    flow.buildDefaultShareTargets('hub-b', 'Hub B', 'personal')
  );
  const envHubB = flow.buildShareHandoffEnvelope(stateHubB, 'tok-hub-b', Date.now());
  await stageShareHandoff(ctx, envHubB);

  // Purging hub-a preserves hub-b WAL envelope
  await purgeShareHandoffsForHub(ctx, 'hub-a', false);
  const stillThere = await claimPendingShareHandoff(ctx, 'tok-hub-b');
  assert.ok(stillThere);
  assert.equal(stillThere.envelope.targetProfileId, 'hub-b');
  assert.equal(await stillThere.acknowledge(), true);

  // Re-stage with fresh token and purge hub-b -> envelope is immediately purged
  const envHubB2 = flow.buildShareHandoffEnvelope(stateHubB, 'tok-hub-b-2', Date.now());
  await stageShareHandoff(ctx, envHubB2);
  await purgeShareHandoffsForHub(ctx, 'hub-b', false);
  assert.equal(await claimPendingShareHandoff(ctx, 'tok-hub-b-2'), undefined);

  // Unscoped envelope purged when clearUnscoped=true (last Hub deleted)
  const unscopedState = flow.createInitialShareExtensionState(payload, flow.buildDefaultShareTargets());
  const unscopedEnv = flow.buildShareHandoffEnvelope(unscopedState, 'tok-unscoped', Date.now());
  await stageShareHandoff(ctx, unscopedEnv);
  await purgeShareHandoffsForHub(ctx, 'hub-b', true);
  assert.equal(await claimPendingShareHandoff(ctx, 'tok-unscoped'), undefined);

  // Findings 1, 2, 3, 5 structural guarantees in ClientModel, Index, EntryAbility, and ShareSheetPage
  const readEts = (rel) => readFileSync(resolve(etsRoot, rel), 'utf8');
  const clientSrc = readEts('models/ClientModel.ets');
  assert.match(clientSrc, /setPendingShareDraft\(/);
  assert.match(clientSrc, /consumePendingShareDraftNow\(/);
  assert.match(clientSrc, /setPendingShareTodo\(/);
  assert.match(clientSrc, /flushPendingShareTodo\(/);
  assert.match(clientSrc, /prepareShareHandoffTarget\(/);
  // Both an already open chat and a newly loaded selection persist before acknowledgement.
  assert.match(clientSrc, /const shareSave = this\.applyPendingShareDraft\(\);\s*if \(shareSave\) \{\s*await shareSave;/);
  const persist = clientSrc.match(/  private async persistShareDraft\([\s\S]*?\n  \}/)[0];
  assert.match(persist, /await new ChatDraftStore\(this\.local\)\.saveShare\([\s\S]*this\.draft = draft.text;[\s\S]*await claim\.acknowledge\(\)/);
  // forgetProfile clears share handoff state
  const connectionSrc = readEts('models/ClientConnectionController.ets');
  const forgetProfile = connectionSrc.match(/  async forgetProfile\([\s\S]*?\n  \}/)[0];
  assert.match(forgetProfile, /this\.host\.forgetShareTargets\(id\)[\s\S]*this\.host\.publishDirectory\(\)/);
  const forgetBlock = clientSrc.match(/  private forgetShareTargets\([\s\S]*?\n  \}/)[0];
  assert.match(forgetBlock, /this\.pendingShareHandoff = undefined/);
  assert.match(forgetBlock, /this\.clearPendingShareDraft\(\)/);
  assert.match(forgetBlock, /this\.pendingShareTodo = undefined/);
  assert.doesNotMatch(clientSrc, /consumedShareHandoffTokens/);

  const indexSrc = readEts('pages/Index.ets') + '\n' + readEts('pages/IndexRouteHelpers.ets');
  assert.match(indexSrc, /prepareShareHandoffTarget\(/);
  assert.match(indexSrc, /setPendingShareDraft\(/);
  assert.doesNotMatch(readEts('pages/IndexRouteHelpers.ets').split('function runIndexApplyShareHandoff(')[1].split('\n}')[0], /setPendingShareTodo|createTodoFromText/);
  assert.match(indexSrc, /flushPendingShareTodo\(/);

  const entrySrc = readEts('entryability/EntryAbility.ets');
  assert.match(entrySrc, /purgeShareHandoffsForHub\(/);
  assert.match(entrySrc, /pendingShareHandoffRecheck/);
  // pendingShareHandoffToken cleared before async lookup so expired/missing tokens cannot stick
  assert.match(entrySrc, /const expected = this\.pendingShareHandoffToken;\s*this\.pendingShareHandoffToken = '';/);

  const sheetSrc = readEts('pages/ShareSheetPage.ets');
  assert.match(sheetSrc, /preFillSeq/);
  assert.match(sheetSrc, /userEditedDraft/);
  assert.match(sheetSrc, /lastProgrammaticDraft/);
  assert.match(sheetSrc, /seq !== this\.preFillSeq/);
  assert.match(sheetSrc, /runPreFill\(false, true\)/);
  assert.match(sheetSrc, /this\.bridge = undefined;\s*this\.session = undefined;/);
  assert.match(sheetSrc, /if \(!staged\)/);
});

test('8. ShareExtensionFlow percent-encoded %25 filenames, canonical protected paths, HTTP URL host/port/backslash, and target ID dedupe', () => {
  // Valid literal %25 filenames must not be rejected by repeated decoding
  assert.equal(flow.isSafeSharedMediaUri('file://docs/storage/Users/currentUser/report%25.pdf'), true);
  assert.equal(flow.isSafeSharedMediaUri('file://media/Photo/1/10%25aa.png'), true);
  assert.equal(flow.isSafeSharedMediaUri('file://com.example.app/data/storage/el2/base/haps/discount%25.png'), true);

  // Malformed original escape & %25-assisted traversal/separator/NUL must still be rejected
  assert.equal(flow.isSafeSharedMediaUri('file://media/Photo/1/bad%zz.png'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://docs/100%25%2f%252e%252e/secret.txt'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://media/Photo/%255c..%255csecret.txt'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://media/Photo/a%2500.png'), false);

  // Duplicate slashes and '.' segments must not bypass protected directory checks
  assert.equal(flow.isSafeSharedMediaUri('file://docs/data//local/tmp/secret'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://docs/data/./local/tmp/secret'), false);
  assert.equal(flow.isSafeSharedMediaUri('file:///data//local/tmp/x'), false);
  assert.equal(flow.isSafeSharedMediaUri('file:///data/./system/x'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://docs/./etc/passwd'), false);
  assert.equal(flow.isSafeSharedMediaUri('file://docs//etc/passwd'), false);

  // HTTP URL validation must reject backslashes, malformed hosts, and out-of-range TCP ports
  assert.equal(flow.isSafeShareHttpUrl('https://example.com/a\\b'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://evil.example\\@good.example/path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://example.com:0/path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://example.com:65536/path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://example.com:99999/path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://..bad../path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://[bad]/path'), false);
  assert.equal(flow.isSafeShareHttpUrl('https://example.com:8443/path?x=1'), true);
  assert.equal(flow.isSafeShareHttpUrl('https://[2001:db8::1]:8443/path'), true);

  // buildDefaultShareTargets must clean IDs before deduplicating and skip control/blank IDs
  const targets = flow.buildDefaultShareTargets('hub-1', 'Studio', 'personal', [
    { id: '   ', kind: 'session', label: 'Blank ID', subtitle: '', profileId: 'hub-1', managerId: 'personal', machineId: 'm1', sessionId: 's-blank' },
    { id: 'session:m1\n:s-ctrl', kind: 'session', label: 'Ctrl ID', subtitle: '', profileId: 'hub-1', managerId: 'personal', machineId: 'm1', sessionId: 's-ctrl' },
    { id: ' assistant:main ', kind: 'session', label: 'Dup Main', subtitle: '', profileId: 'hub-1', managerId: 'personal', machineId: 'm1', sessionId: 's-main' },
    { id: 'session:m1:s1', kind: 'session', label: 'First S1', subtitle: 'Mac', profileId: 'hub-1', managerId: 'personal', machineId: 'm1', sessionId: 's1' },
    { id: ' session:m1:s1 ', kind: 'session', label: 'Dup S1', subtitle: 'Mac', profileId: 'hub-1', managerId: 'personal', machineId: 'm1', sessionId: 's1' }
  ]);
  assert.deepEqual(targets.map((t) => t.id), ['assistant:main', 'session:m1:s1']);
  assert.equal(targets[1].label, 'First S1');
});
