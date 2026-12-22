import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, existsSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const STUBS = new Map([
  ['rtp-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '', alternateUrls = []) {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId, alternateUrls });
      }
    }
    export class HttpFailure extends Error {
      constructor(status = 0, codeOrUnknown = false, unknownOrPending = false, pending = false, userMessage = '') {
        super(typeof codeOrUnknown === 'string' && codeOrUnknown ? codeOrUnknown : 'request_failed');
        this.status = status;
        this.code = typeof codeOrUnknown === 'string' && codeOrUnknown ? codeOrUnknown : 'request_failed';
        this.resultUnknown = typeof codeOrUnknown === 'string' ? unknownOrPending : codeOrUnknown;
        this.resultPending = typeof codeOrUnknown === 'string' ? pending : unknownOrPending;
        this.userMessage = userMessage;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request(...args) { return globalThis.rtpTestRequest ? globalThis.rtpTestRequest(...args) : '{}'; }
      async requestBytes() { return { data: new ArrayBuffer(0), contentType: 'application/octet-stream' }; }
      send() {}
      hello() { return true; }
      close() {}
    }
  `],
  ['rtp-stub:local-store', `
    export class LocalStore {
      data = new Map();
      revision() { return 0; }
      accepts() { return true; }
      async get(key) { return this.data.get(key) || ''; }
      async put(key, value) { this.data.set(key, value); }
      async remove(key) { this.data.delete(key); }
      allowHub() {}
      async purgeHub() {}
      async open() {}
      async close() {}
    }
  `],
  ['rtp-stub:arkts', `
    export const url = { URL: { parseURL: value => new URL(value) } };
    export const util = {
      TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
      TextDecoder: { create: () => new TextDecoder() },
      generateRandomUUID: () => 'rtp-uuid-' + (++globalThis.rtpUuidCounter)
    };
  `],
  ['rtp-stub:client-boundary', `
    export const common = {};
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync: () => ({ versionCode: globalThis.rtpAppBuild ?? 1000000 })
    };
    export const preferences = {
      async getPreferences() {
        return {
          getSync: () => '',
          putSync() {},
          async flush() {}
        };
      }
    };
    export const hilog = { info() {}, debug() {}, warn() {}, error() {} };
    export const i18n = {
      getSystemLanguage: () => globalThis.rtpSystemLanguage ?? 'zh-CN',
      System: { setAppPreferredLanguage() {} }
    };
    export const tr = key => key;
    export const Strings = { refresh() {} };
    export const segment = encodeURIComponent;
    export const withSourceContext = text => text;
    export const messageDisplay = text => text;
    export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
    export const deviceLook = { async forgetHub() {} };
    export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
    export class KnowledgeRecording { static async forgetProfile() {} }
    export class CredentialVault {}
    export class Pairing { static async reachable(primary) { return primary; } }
    export class PairingTarget {}
    export class MutationRecord { id = ''; state = ''; path = ''; requiresReceipt = false; }
    export class MutationStore {
      static forgetHub() {}
      static shared() { throw new Error('mutation_store_unavailable'); }
      async load() {}
      blocked() { return []; }
    }
    export class ChatAttachments { static allowHub() {} static async forgetHub() {} }
    export function clearImagePreviews() {}
    export const nativeNotifications = { async clear() {}, features() { return []; }, receive() {} };
    export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
    export class SessionWorkspace {}
    export class TranscriptModel { async open() {} async latest() {} async older() {} close() {} }
    export class HubRepository {}
    export class AssistantViewModel { static forgetProfile() {} }
    export function decodeContinuationState() { return undefined; }
    export async function clearWidgetSnapshot() {}
    export function scheduleWidgetSnapshotSync() {}
    export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
    export function parseReplyTokenUsage() { return undefined; }
    export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
    export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
    export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
    export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (STUBS.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'rtp-stub:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'rtp-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'rtp-stub:local-store', shortCircuit: true };
    if (specifier === './TaskRouteCompat') return { url: new URL('./TaskRouteCompat.ets', context.parentURL).href, shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'rtp-stub:client-boundary', shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/SessionSnapshot', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubCompat', '../core/HubModules', '../core/Markdown', '../core/ChatForwardWire', '../core/PhoneInterfaceStyle', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget', './ReplyTranslationStore'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'rtp-stub:client-boundary', shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const candidates = specifier.endsWith('.ts') || specifier.endsWith('.ets')
        ? [specifier]
        : [specifier + '.ts', specifier + '.ets'];
      for (const cand of candidates) {
        const target = new URL(cand, context.parentURL);
        if (existsSync(target)) {
          if (cand.includes('/platform/') || cand.includes('/design/')) {
            return { url: 'rtp-stub:client-boundary', shortCircuit: true };
          }
          return { url: target.href, shortCircuit: true };
        }
      }
      return { url: 'rtp-stub:client-boundary', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'rtp-stub:client-boundary', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (STUBS.has(url)) return { format: 'module', source: STUBS.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.rtpUuidCounter = 0;

const {
  bilingualSlottedMarkdown,
  buildCopiedBilingualText,
  buildSpeakableTranslatedText,
  buildTranslatePrefsPayload,
  buildTranslatedMarkdown,
  layoutMatchesSource,
  offersReplyTranslation,
  parseDeviceTranslatePrefs,
  ReplyTranslationController,
  TRANSLATION_LANGUAGES,
  translationLanguageFamily,
  ttsLocaleForTarget
} = await import('../entry/src/main/ets/core/ReplyTranslation.ts');
const { parseMarkdown, markdownVisibleText } = await import('../entry/src/main/ets/core/Markdown.ts');
const { CLIENT_PROTOCOL, evaluateHubCompat, MIN_HUB_PROTOCOL } = await import('../entry/src/main/ets/core/HubCompat.ts');
const { DELTA_PACER_WINDOW_MS, DeltaPacer } = await import('../entry/src/main/ets/core/DeltaPacer.ts');
const { NEUTRAL_QUEUED_TONE, resolveHeldMessageTone } = await import('../entry/src/main/ets/core/ComposerQueue.ts');
const { normalizeSpeechLocale, splitSpeechChunks } = await import('../entry/src/main/ets/core/ReplySpeechText.ts');
const { ReplyTranslationOwner, ReplyTranslationStore } = await import('../entry/src/main/ets/models/ReplyTranslationStore.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HeldAgentMessage } = await import('../entry/src/main/ets/models/Wire.ets');
const { LocalStore } = await import('rtp-stub:local-store');
const { HttpFailure } = await import('rtp-stub:transport');

const createClient = testFixture(ClientModel, stopClientTimers);
const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
const readRes = (loc, file) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${loc}/element/${file}`, import.meta.url), 'utf8'));

test('ReplyTranslationController streams blocks/deltas/end/done and handles cancel, 404 translation_gone restart, model_busy retry, and legacy fallback', async () => {
  // 1. Multi-poll streaming flow + bilingual slots + translation replacement + speakable text
  const text = '# Release\n\nFirst line.\n\n```ts\nconst x = 1;\n```\n';
  const blocks = [
    { id: 'b0', kind: 'heading', prefix: '# ', source: 'Release' },
    { id: 'b1', kind: 'paragraph', prefix: '\n\n', source: 'First line.' }
  ];
  const suffix = '\n\n```ts\nconst x = 1;\n```\n';
  assert.equal(layoutMatchesSource(text, blocks, suffix), true);

  let polls = 0;
  let cancelledId = '';
  const sleeps = [];
  const ctrl = new ReplyTranslationController(
    text,
    'zh-Hans',
    {
      start: async () => ({
        id: 'job-1',
        events: [{ type: 'start', blocks, suffix, target: 'zh-Hans' }],
        next: 1
      }),
      poll: async (id, after) => {
        polls++;
        if (after === 1) {
          return {
            id,
            events: [
              { type: 'delta', id: 'b0', text: '发' },
              { type: 'delta', id: 'b0', text: '布' },
              { type: 'end', id: 'b0', text: '发布', kept: false }
            ],
            next: 4
          };
        }
        return {
          id,
          events: [
            { type: 'delta', id: 'b1', text: '第一行。' },
            { type: 'end', id: 'b1', text: '第一行。', kept: false },
            { type: 'done' }
          ],
          next: 7
        };
      },
      cancel: async (id) => { cancelledId = id; },
      sleep: async (ms) => { sleeps.push(ms); }
    },
    () => {},
    () => 'bilingual',
    0
  );

  ctrl.show();
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(ctrl.phase, 'done');
  assert.equal(polls, 2);
  assert.equal(ctrl.slotState('b0').text, '发布');
  assert.equal(ctrl.slotState('b1').text, '第一行。');
  assert.equal(ctrl.speakableText(), '发布\n\n第一行。');
  assert.ok(ctrl.copiedText().includes('First line.\n第一行。'));
  assert.equal(ctrl.inPlace, false);
  ctrl.setMode('translation');
  assert.equal(ctrl.inPlace, true);
  assert.equal(ctrl.translatedMarkdown(), '# 发布\n\n第一行。\n\n```ts\nconst x = 1;\n```\n');

  // 2. Bilingual slotted Markdown parses cleanly via Markdown.ts with zero leaking slot markers
  const slotted = bilingualSlottedMarkdown(blocks, suffix);
  const parsedSlotted = parseMarkdown(slotted, true);
  assert.equal(parsedSlotted[0].slotId, 'b0');
  assert.equal(parsedSlotted[1].slotId, 'b1');
  assert.equal(parsedSlotted[2].kind, 'code');
  assert.equal(markdownVisibleText(parsedSlotted).includes('\uE010'), false);

  // 3. 404 translation_gone triggers clean restart and model_busy with retry_after waits once then succeeds
  let startCount = 0;
  let gonePoll = 0;
  const retrySleeps = [];
  const recoverCtrl = new ReplyTranslationController(
    'Hello world',
    'ja',
    {
      start: async () => {
        startCount++;
        return {
          id: 'j-' + startCount,
          events: [{ type: 'start', blocks: [{ id: 's0', kind: 'block', prefix: '', source: 'Hello world' }], suffix: '' }],
          next: 1
        };
      },
      poll: async (id) => {
        gonePoll++;
        if (id === 'j-1') throw new HttpFailure(404, 'translation_gone');
        if (id === 'j-2') {
          return { id, events: [{ type: 'error', code: 'model_busy', retry_after: 1.5 }], next: 2 };
        }
        return {
          id,
          events: [
            { type: 'end', id: 's0', text: 'こんにちは世界', kept: false },
            { type: 'done' }
          ],
          next: 3
        };
      },
      cancel: async () => {},
      sleep: async (ms) => { retrySleeps.push(ms); }
    },
    () => {},
    () => 'bilingual',
    0
  );
  recoverCtrl.show();
  await new Promise((r) => setTimeout(r, 30));
  assert.equal(startCount, 3);
  assert.equal(gonePoll, 3);
  assert.deepEqual(retrySleeps, [1500]);
  assert.equal(recoverCtrl.phase, 'done');
  assert.equal(recoverCtrl.slotState('s0').text, 'こんにちは世界');

  // 4. Detach / cancel stops active poll loop and sends cancel: true
  let releasePoll;
  const detachCtrl = new ReplyTranslationController(
    'Hold this stream',
    'zh-Hans',
    {
      start: async () => ({ id: 'job-cancel', events: [], next: 0 }),
      poll: async () => await new Promise((resolve) => { releasePoll = resolve; }),
      cancel: async (id) => { cancelledId = id; }
    },
    () => {},
    () => 'bilingual',
    0
  );
  const detach = detachCtrl.attach();
  detachCtrl.show();
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(detachCtrl.running, true);
  detach();
  assert.equal(cancelledId, 'job-cancel');
  assert.equal(detachCtrl.phase, 'stopped');
  releasePoll?.({ id: 'job-cancel', events: [], next: 0 });

  // 5. Legacy synchronous `{ text }` hub response
  const legacyCtrl = new ReplyTranslationController(
    'Hello',
    'zh-Hans',
    {
      start: async () => ({ text: '你好' }),
      poll: async () => { throw new Error('must_not_poll'); },
      cancel: async () => {}
    }
  );
  legacyCtrl.show();
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(legacyCtrl.phase, 'done');
  assert.equal(legacyCtrl.whole, '你好');
  assert.equal(legacyCtrl.translatedMarkdown(), '你好');
});

test('Markdown.ts extractSlots populates cellSlotIds in tables cleanly without leaking markers', () => {
  const md = '| Area | Status |\n| --- | --- |\n| Host tests \uE010b0\uE011 | Pass \uE010b1\uE011 |';
  const blocks = parseMarkdown(md, true);
  assert.equal(blocks[0].kind, 'table');
  assert.deepEqual(blocks[0].rows[1].cellSlotIds, ['b0', 'b1']);
  assert.equal(markdownVisibleText(blocks).includes('\uE010'), false);
  assert.equal(markdownVisibleText(blocks).includes('Host tests'), true);
});

test('offersReplyTranslation matches spec/fixtures/reply-language/cases.json and treats zh-Hans/zh-Hant as same family (#21763)', () => {
  const fixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/reply-language/cases.json', import.meta.url), 'utf8'));
  assert.ok(Array.isArray(fixture.cases) && fixture.cases.length > 0);
  for (const row of fixture.cases) {
    for (const [target, expectedOffer] of Object.entries(row.expected.offer || {})) {
      assert.equal(
        offersReplyTranslation(row.expected.lang, target),
        expectedOffer,
        `${row.name}: lang=${row.expected.lang} target=${target}`
      );
    }
  }
  assert.equal(offersReplyTranslation('zh-Hans', 'zh-Hant'), false);
  assert.equal(offersReplyTranslation('zh-Hant', 'zh-Hans'), false);
  assert.equal(offersReplyTranslation('zh', 'zh-Hans'), false);
  assert.equal(offersReplyTranslation('en-US', 'en'), false);
  assert.equal(offersReplyTranslation('en', 'zh-Hans'), true);
  assert.equal(offersReplyTranslation('ja', 'zh-Hans'), true);
  assert.equal(offersReplyTranslation('', 'zh-Hans'), true);
  assert.equal(offersReplyTranslation(undefined, 'zh-Hans'), true);
  assert.equal(ttsLocaleForTarget('zh-Hans'), 'zh-CN');
  assert.equal(ttsLocaleForTarget('zh-Hant'), 'zh-CN');
  assert.equal(ttsLocaleForTarget('ja'), 'ja-JP');
  assert.equal(ttsLocaleForTarget('en'), 'en-US');
  assert.equal(normalizeSpeechLocale('ja'), 'ja-JP');
  assert.equal(normalizeSpeechLocale('zh-Hant'), 'zh-CN');
  assert.ok(splitSpeechChunks('第一段。\n\n第二段。', 'zh-Hans').length >= 1);
});

test('Settings › Translation payload stays isolated to { translate } across all 10 languages and ReplyTranslationStore persists cleanly', async () => {
  assert.deepEqual(TRANSLATION_LANGUAGES.map((l) => l.code), [
    'zh-Hans', 'zh-Hant', 'en', 'ja', 'ko', 'fr', 'de', 'es', 'ru', 'pt'
  ]);
  const body = buildTranslatePrefsPayload({ enabled: true, target: 'ja', mail: false });
  assert.deepEqual(Object.keys(body), ['translate']);
  assert.deepEqual(body, { translate: { enabled: true, target: 'ja', mail: false } });
  assert.deepEqual(parseDeviceTranslatePrefs(body), { enabled: true, target: 'ja', mail: false });

  const store = new ReplyTranslationStore();
  const local = new LocalStore();
  const calls = [];
  const owner = new ReplyTranslationOwner(
    '["hub","mgr"]',
    async (path, method, reqBody) => {
      calls.push({ path, method, body: reqBody });
      if (method === 'PUT') return { ok: true, translate: reqBody.translate };
      return { translate: { enabled: true, target: 'fr', mail: true } };
    },
    async () => 'dev-123'
  );
  await store.setDefaultReplyMode(local, 'translation');
  assert.equal(store.replyMode, 'translation');
  const saved = await store.saveRemotePrefs(owner, local, { enabled: true, target: 'zh-Hant', mail: false });
  assert.equal(saved, true);
  assert.equal(calls[0].path, '/api/v1/devices/dev-123/prefs');
  assert.equal(calls[0].method, 'PUT');
  assert.deepEqual(calls[0].body, { translate: { enabled: true, target: 'zh-Hant', mail: false } });
  assert.deepEqual(JSON.parse(await local.get('device:translate.prefs')), { enabled: true, target: 'zh-Hant', mail: false });

  // Failed PUT must rollback in-memory prefs and NOT persist the unconfirmed value into LocalStore
  const failingOwner = new ReplyTranslationOwner(
    '["hub","mgr"]',
    async () => { throw new HttpFailure(503, 'upstream_down'); },
    async () => 'dev-123'
  );
  const failedSave = await store.saveRemotePrefs(failingOwner, local, { enabled: false, target: 'ko', mail: true });
  assert.equal(failedSave, false);
  assert.deepEqual(store.prefs, { enabled: true, target: 'zh-Hant', mail: false });
  assert.deepEqual(JSON.parse(await local.get('device:translate.prefs')), { enabled: true, target: 'zh-Hant', mail: false });

  // Server localized wait/error strings preserve noticeCode for busy detection without losing human text
  const waitCtrl = new ReplyTranslationController('Hi', 'zh-Hans', {
    start: async () => ({ id: 'w1', events: [], next: 0 }),
    poll: async () => ({ id: 'w1', events: [], next: 0 }),
    cancel: async () => {}
  });
  waitCtrl.applyEvents([{ type: 'wait', code: 'model_busy', error: 'Translation model is busy; retrying in 5s.' }]);
  assert.equal(waitCtrl.noticeCode, 'model_busy');
  assert.equal(waitCtrl.notice, 'Translation model is busy; retrying in 5s.');
});

test('#21232 HubTransport hello constants, HubCompat evaluation, and ClientModel hello compat banner state work accurately', () => {
  assert.equal(CLIENT_PROTOCOL, 2);
  assert.equal(MIN_HUB_PROTOCOL, 1);
  const transportSrc = readEts('platform/HubTransport.ets');
  assert.match(transportSrc, /identity\['client_protocol'\]\s*=\s*CLIENT_PROTOCOL/);
  assert.match(transportSrc, /identity\['min_hub_protocol'\]\s*=\s*MIN_HUB_PROTOCOL/);

  assert.equal(evaluateHubCompat(undefined, 100), 'ok');
  assert.equal(evaluateHubCompat({ protocol: 1, min_app_build: 0 }, 100), 'ok');
  assert.equal(evaluateHubCompat({}, 100), 'hubTooOld');
  assert.equal(evaluateHubCompat({ protocol: 0 }, 100), 'hubTooOld');
  assert.equal(evaluateHubCompat({ protocol: 1, min_app_build: 120 }, 100), 'appTooOld');
  assert.equal(evaluateHubCompat({ protocol: 1, min_app_build: 120 }, 0), 'appTooOld');
  assert.equal(evaluateHubCompat({ protocol: 2, min_app_build: 100 }, 100), 'ok');

  globalThis.rtpAppBuild = 100;
  const model = createClient();
  model.profile.hubId = 'hub-1';
  model.profile.id = 'hub-1';
  model.connected = true;
  model.event(JSON.stringify({ type: 'hello', hub_id: 'hub-1', protocol: 0, features: [] }));
  assert.equal(model.hubCompat, 'hubTooOld');
  assert.equal(model.showHubCompatBanner(), true);
  model.dismissHubCompatNotice();
  assert.equal(model.showHubCompatBanner(), false);

  model.event(JSON.stringify({ type: 'hello', hub_id: 'hub-1', protocol: 1, min_app_build: 200, features: [] }));
  assert.equal(model.hubCompat, 'appTooOld');
  assert.equal(model.showHubCompatBanner(), true);

  model.event(JSON.stringify({ type: 'hello', hub_id: 'hub-1', protocol: 1, min_app_build: 50, features: [] }));
  assert.equal(model.hubCompat, 'ok');
  assert.equal(model.showHubCompatBanner(), false);
  delete globalThis.rtpAppBuild;
});

test('DeltaPacer coalesces bursts within 160ms (~<=7/s), preserves final characters on flush(), and TranscriptModel paces live deltas cleanly', async () => {
  assert.equal(DELTA_PACER_WINDOW_MS, 160);
  const pacer = new DeltaPacer(160);
  let draws = 0;
  let lastDrawn = '';
  let clock = 1000;
  for (let i = 1; i <= 50; i++) {
    const nextText = 'token '.repeat(i);
    const decision = pacer.offer('s1', nextText, clock);
    if (decision.kind === 'draw') {
      draws++;
      lastDrawn = decision.text;
    } else if (i > 1 && (clock - 1000) % 160 === 0) {
      const due = pacer.due('s1', clock);
      if (due !== undefined) {
        draws++;
        lastDrawn = due;
      }
    }
    clock += 6; // 50 * 6ms = 300ms
  }
  const trailing = pacer.flush('s1', clock);
  if (trailing !== undefined) {
    draws++;
    lastDrawn = trailing;
  }
  assert.ok(draws <= 4, `expected <=4 commits over 300ms (160ms window), got ${draws}`);
  assert.equal(lastDrawn, 'token '.repeat(50));

  // Real TranscriptModel integration: burst commits leading frame, buffers intermediate, and flushes on empty delta
  const seen = [];
  const tmodel = new TranscriptModel(
    { machine: 'm', session: 's', kind: 'session' },
    { transport: { send() {} } },
    new LocalStore(),
    'k',
    () => {},
    (err) => { throw err; },
    (text) => seen.push(text)
  );
  const target = { machine_id: 'm', session_id: 's' };
  tmodel.receive({ ...target, type: 'delta', text: 'A' });
  tmodel.receive({ ...target, type: 'delta', text: 'AB' });
  tmodel.receive({ ...target, type: 'delta', text: 'ABC' });
  assert.deepEqual(seen, ['A']);
  tmodel.receive({ ...target, type: 'delta', text: '' });
  assert.deepEqual(seen, ['A', 'ABC']);
  tmodel.close();
});

test('DemoRepository streams block-by-block translations, handles cancel->404 translation_gone, serves device prefs, and stamps text_lang', async () => {
  const repo = new DemoRepository();
  const roster = repo.roster();
  const main = roster.conversations.find((r) => r.id === repo.mainId);
  assert.ok(main);
  const msgs = repo.history(main);
  assert.equal(msgs[0].textLang, 'en');

  const start = await repo.requestDirect('/api/v1/translate/message', 'POST', {
    text: msgs[0].text,
    target: 'zh-Hans',
    stream: true
  });
  assert.ok(start.id);
  const allEvents = [...(start.events || [])];
  let next = start.next;
  for (let i = 0; i < 10; i++) {
    const page = await repo.requestDirect('/api/v1/translate/message', 'POST', { id: start.id, after: next });
    allEvents.push(...(page.events || []));
    next = page.next;
    if (allEvents.some((e) => e.type === 'done')) break;
  }
  assert.ok(allEvents.some((e) => e.type === 'start'));
  assert.ok(allEvents.some((e) => e.type === 'delta'));
  assert.ok(allEvents.some((e) => e.type === 'end'));
  assert.ok(allEvents.some((e) => e.type === 'done'));

  const syncFallback = await repo.requestDirect('/api/v1/translate/message', 'POST', {
    text: 'Start with the release checks, then confirm the changelog and open issues.',
    target: 'zh-Hans'
  });
  assert.ok(typeof syncFallback.text === 'string' && syncFallback.text.length > 0);

  const startedToCancel = await repo.requestDirect('/api/v1/translate/message', 'POST', {
    text: 'Cancel me cleanly',
    target: 'zh-Hans',
    stream: true
  });
  await repo.requestDirect('/api/v1/translate/message', 'POST', { id: startedToCancel.id, cancel: true });
  await assert.rejects(
    repo.requestDirect('/api/v1/translate/message', 'POST', { id: startedToCancel.id, after: 0 }),
    { status: 404, code: 'translation_gone' }
  );

  const initialPrefs = await repo.requestDirect('/api/v1/devices/demo-dev/prefs', 'GET');
  assert.equal(initialPrefs.translate.enabled, false);
  const updatedPrefs = await repo.requestDirect('/api/v1/devices/demo-dev/prefs', 'PUT', {
    translate: { enabled: true, target: 'ja', mail: false }
  });
  assert.deepEqual(updatedPrefs.translate, { enabled: true, target: 'ja', mail: false });
});

test('#21829 neutral queued tones, source hygiene, Surpass-iOS Read Aloud translation, and 4-locale reply_translation.json parity hold', () => {
  assert.equal(NEUTRAL_QUEUED_TONE, 'neutral');
  assert.equal(resolveHeldMessageTone('waiting', true), 'neutral');
  assert.equal(resolveHeldMessageTone('waiting', false), 'warning');
  assert.equal(resolveHeldMessageTone('failed', true), 'danger');
  const heldQueued = HeldAgentMessage.from({ id: 'h1', computer: 'Mac', state: 'waiting', queued: true });
  assert.equal(heldQueued?.queued, true);
  const heldFailed = HeldAgentMessage.from({ id: 'h2', computer: 'Mac', state: 'failed', queued: true });
  assert.equal(heldFailed?.queued, false);

  // Neutral queued chrome & zero false warning/error styling on queued badges
  const topStrip = readEts('components/ComposerTopStrip.ets');
  assert.doesNotMatch(topStrip, /Colors\.needs/);
  const talkCapsule = readEts('components/ComposerTalkCapsule.ets');
  assert.match(talkCapsule, /this\.queued \? Colors\.control : Colors\.selection/);
  const sendStatus = readEts('components/BeautifulSendStatus.ets');
  assert.match(sendStatus, /this\.phase === 'queued'/);

  // UI files touched have zero hex literals and zero chained .bindSheet()
  const checkedUiFiles = [
    'components/TranslationSettingsSheet.ets',
    'components/ComposerTopStrip.ets',
    'components/ComposerTalkCapsule.ets',
    'components/BeautifulSendStatus.ets',
    'components/SettingsPage.ets',
    'components/SettingsDirectory.ets',
    'components/AgentListPage.ets',
    'components/MarkdownText.ets',
    'components/AssistantMessage.ets',
    'components/Conversation.ets',
    'components/ConversationMessageRow.ets',
    'components/ConversationStreamOverlay.ets',
    'models/ConversationMessages.ets',
    'components/ConversationMessageFooter.ets',
    'components/AdminWorkspacePage.ets'
  ];
  for (const rel of checkedUiFiles) {
    const src = readEts(rel);
    const hex = src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [];
    assert.deepEqual(hex, [], `${rel} contains hardcoded hex color literals: ${hex.join(', ')}`);
  }
  const translationSheet = readEts('components/TranslationSettingsSheet.ets');
  assert.doesNotMatch(translationSheet, /\.bindSheet\(/);
  assert.ok(translationSheet.includes('.selected(') && translationSheet.includes('.value('));
  const settingsPage = readEts('components/SettingsPage.ets');
  assert.match(settingsPage, /TranslationSettingsSheet\(/);
  assert.doesNotMatch(settingsPage, /else if \(this\.page === 'model_purpose' \|\| this\.page === 'translation'\)/);

  // Surpass-iOS Read Aloud translated reply wiring & localized server sentence error handling
  const conv = readEts('components/Conversation.ets');
  assert.match(conv, /readAloudTranslation/);
  const footer = readEts('components/ConversationMessageFooter.ets');
  assert.match(footer, /chat\.translate\.read\./);
  assert.match(conv, /onReadTranslation:.*this\.messages\.readAloudTranslation/);
  assert.match(readEts('models/ConversationMessages.ets'), /ttsLocaleForTarget/);
  assert.match(conv + '\n' + readEts('components/ConversationInteractionHost.ets'), /formatHeldStatusLine/);
  assert.match(readEts('core/HeldMessagePresentation.ts'), /chat_undelivered_queued_default/);
  assert.match(footer, /!\s*\/?\^?\[a-z0-9_\]\+\$\/\.test\(trimmed\)/);
  assert.match(footer, /entry\.error && !entry\.visible/);

  // MarkdownText SelectionContainer ownership, inline Markdown slot spans, and Repeat recycling cleanup
  const markdownText = readEts('components/MarkdownText.ets');
  const slotCalls = [...markdownText.matchAll(/MarkdownTranslationSlot\(\{[\s\S]*?\}\)/g)];
  assert.equal(slotCalls.length, 6);
  for (const call of slotCalls) {
    assert.match(call[0], /copyable:\s*this\.nativeTextSelection\s*&&\s*!this\.usesSelectionContainer\(\)/);
  }
  assert.match(markdownText, /parseInlines\(this\.slot\.text\)/);
  assert.match(markdownText, /aboutToRecycle\(\):\s*void/);
  assert.match(markdownText, /aboutToReuse\(\):\s*void/);

  // TranslationSettingsSheet queries & opens translate model config against default manager scope
  assert.match(translationSheet, /defaultManagerId\(/);
  assert.match(translationSheet, /owner\.viewFor\(ref\)/);
  assert.match(settingsPage, /managerOverride/);

  // 4-locale parity on reply_translation.json and zero key collisions in each locale
  const baseEntries = readRes('base', 'reply_translation.json').string.map((s) => s.name);
  assert.ok(baseEntries.length >= 30);
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const list = readRes(loc, 'reply_translation.json').string;
    assert.deepEqual(list.map((s) => s.name), baseEntries, `${loc}/reply_translation.json key parity`);
    for (const entry of list) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${loc}:${entry.name} empty`);
    }
  }
});

test('ReplyTranslationController prunes orphaned slots on layout change, cancels detachTimer on startRun, guards stale poll goneRestarts, and drops partials on cancel', async () => {
  const flushMicrotasks = async () => {
    for (let i = 0; i < 6; i++) await new Promise((resolve) => setImmediate(resolve));
  };

  // 1. Orphaned slots pruned when start delivers a new block layout
  const layoutCtrl = new ReplyTranslationController('Hello', 'zh-Hans', {
    start: async () => ({ id: 'l1', events: [], next: 0 }),
    poll: async () => ({ id: 'l1', events: [], next: 0 }),
    cancel: async () => {}
  });
  layoutCtrl.applyEvents([
    { type: 'start', blocks: [{ id: 'old-b0', kind: 'paragraph', prefix: '', source: 'Hello' }], suffix: '' },
    { type: 'end', id: 'old-b0', text: '你好', kept: false }
  ]);
  assert.equal(layoutCtrl.hasText, true);
  assert.equal(layoutCtrl.hasSpeakableText, true);
  layoutCtrl.applyEvents([
    { type: 'start', blocks: [{ id: 'new-b0', kind: 'paragraph', prefix: '', source: 'Hello' }], suffix: '' }
  ]);
  assert.equal(layoutCtrl.snapshot().slots.has('old-b0'), false, 'obsolete block slot must be pruned on layout change');
  assert.equal(layoutCtrl.hasText, false);
  assert.equal(layoutCtrl.hasSpeakableText, false);

  // 2. Hub-cancelled run drops partial deltas
  const cancelCtrl = new ReplyTranslationController('Hello', 'zh-Hans', {
    start: async () => ({
      id: 'c1',
      events: [
        { type: 'start', blocks: [{ id: 'b0', kind: 'paragraph', prefix: '', source: 'Hello' }], suffix: '' },
        { type: 'delta', id: 'b0', text: '半截' }
      ],
      next: 2
    }),
    poll: async () => ({ id: 'c1', events: [{ type: 'error', code: 'cancelled' }], next: 3 }),
    cancel: async () => {}
  });
  cancelCtrl.show();
  await flushMicrotasks();
  assert.equal(cancelCtrl.phase, 'stopped');
  assert.equal(cancelCtrl.slotState('b0').text, '', 'partial delta text must be cleared on hub cancel');

  // 3. startRun clears pending detachTimer so a retried run is not killed by an old detach
  const origSetTimeout = globalThis.setTimeout;
  const origClearTimeout = globalThis.clearTimeout;
  const pendingTimers = new Map();
  let nextTimerId = 1;
  globalThis.setTimeout = (fn) => {
    const id = nextTimerId++;
    pendingTimers.set(id, fn);
    return id;
  };
  globalThis.clearTimeout = (id) => {
    pendingTimers.delete(id);
  };
  try {
    let runCounter = 0;
    const polls = [];
    const timerCtrl = new ReplyTranslationController(
      'Detach race',
      'zh-Hans',
      {
        start: async () => ({ id: 't-' + (++runCounter), events: [], next: 0 }),
        poll: async () => await new Promise((resolve) => { polls.push(resolve); }),
        cancel: async () => {}
      },
      () => {},
      () => 'bilingual',
      300
    );
    const detach = timerCtrl.attach();
    timerCtrl.show();
    await flushMicrotasks();
    detach();
    assert.equal(pendingTimers.size, 1, 'detach should schedule grace timer');
    timerCtrl.retry();
    await flushMicrotasks();
    assert.equal(pendingTimers.size, 0, 'startRun must clear stale detachTimer');
    for (const fn of Array.from(pendingTimers.values())) fn();
    assert.equal(timerCtrl.running, true);
    timerCtrl.stop(false);
    for (const resolve of polls) resolve({ events: [], next: 0 });
  } finally {
    globalThis.setTimeout = origSetTimeout;
    globalThis.clearTimeout = origClearTimeout;
  }

  // 4. Late poll resolution from a cancelled run must not reset goneRestarts on the active run
  let seq = 0;
  let resolveStalePoll;
  let rejectFinalPoll;
  const goneCtrl = new ReplyTranslationController(
    'Gone race',
    'zh-Hans',
    {
      start: async () => ({ id: 'g-' + (++seq), events: [], next: 0 }),
      poll: async (id) => {
        if (id === 'g-1') {
          return await new Promise((resolve) => { resolveStalePoll = resolve; });
        }
        if (id === 'g-2' || id === 'g-3' || id === 'g-4') {
          throw new HttpFailure(404, 'translation_gone');
        }
        return await new Promise((_resolve, reject) => { rejectFinalPoll = reject; });
      },
      cancel: async () => {}
    },
    () => {},
    () => 'bilingual',
    0
  );
  goneCtrl.show();
  await flushMicrotasks();
  goneCtrl.retry(); // cancels g-1, starts g-2 -> g-3 -> g-4 -> g-5 (3 gone restarts consumed)
  await flushMicrotasks();
  assert.equal(seq, 5);
  // Late resolution of g-1's poll must NOT reset goneRestarts
  resolveStalePoll({ id: 'g-1', events: [], next: 1 });
  await flushMicrotasks();
  rejectFinalPoll(new HttpFailure(404, 'translation_gone'));
  await flushMicrotasks();
  assert.equal(seq, 5, 'stale poll resolution must not reset goneRestarts and allow extra restart');
  assert.equal(goneCtrl.phase, 'failed');
  assert.equal(goneCtrl.error, 'translation_gone');
});

test('ReplyTranslation resets changed reused-ID slots, stops on terminal event, bounds empty-poll 404 restarts, and places slots before trailing newlines', async () => {
  const flushMicrotasks = async () => {
    for (let i = 0; i < 12; i++) await new Promise((resolve) => setImmediate(resolve));
  };

  // 1. Reused block ID whose source changed must reset stale ended state so new deltas are accepted
  const reusedCtrl = new ReplyTranslationController('Updated text', 'zh-Hans', {
    start: async () => ({ id: 'r1', events: [], next: 0 }),
    poll: async () => ({ id: 'r1', events: [], next: 0 }),
    cancel: async () => {}
  });
  reusedCtrl.applyEvents([
    { type: 'start', blocks: [{ id: 'b0', kind: 'paragraph', prefix: '', source: 'Old text' }], suffix: '' },
    { type: 'end', id: 'b0', text: '旧文本', kept: false }
  ]);
  assert.equal(reusedCtrl.slotState('b0').ended, true);
  reusedCtrl.applyEvents([
    { type: 'start', blocks: [{ id: 'b0', kind: 'paragraph', prefix: '', source: 'Updated text' }], suffix: '' },
    { type: 'delta', id: 'b0', text: '新文本' }
  ]);
  assert.equal(reusedCtrl.slotState('b0').ended, false, 'changed block with reused ID must clear stale ended flag');
  assert.equal(reusedCtrl.slotState('b0').text, '新文本', 'new deltas must not be dropped by stale ended slot');

  // 2. applyEvents stops at the first terminal event and ignores trailing events in the same batch
  const termCtrl = new ReplyTranslationController('Hello', 'zh-Hans', {
    start: async () => ({ id: 'tm1', events: [], next: 0 }),
    poll: async () => ({ id: 'tm1', events: [], next: 0 }),
    cancel: async () => {}
  });
  const term = termCtrl.applyEvents([
    { type: 'start', blocks: [{ id: 'b0', kind: 'paragraph', prefix: '', source: 'Hello' }], suffix: '' },
    { type: 'error', code: 'model_refused', error: 'refused' },
    { type: 'delta', id: 'b0', text: 'should_ignore' },
    { type: 'done' }
  ]);
  assert.equal(term?.type, 'error', 'trailing done must not overwrite earlier error terminal');
  assert.equal(term?.code, 'model_refused');
  assert.equal(termCtrl.slotState('b0').text, '', 'trailing delta after terminal event must be ignored');

  // 3. Empty long-poll responses must NOT reset goneRestarts and cause infinite 404 restart loops
  let flapStarts = 0;
  const pollCountById = new Map();
  const flapCtrl = new ReplyTranslationController(
    'Flapping hub',
    'zh-Hans',
    {
      start: async () => {
        flapStarts++;
        if (flapStarts > 10) throw new Error('infinite_restart_loop');
        return { id: 'fl-' + flapStarts, events: [], next: 0 };
      },
      poll: async (id) => {
        const seen = (pollCountById.get(id) ?? 0) + 1;
        pollCountById.set(id, seen);
        if (seen === 1) return { id, events: [], next: 0 };
        throw new HttpFailure(404, 'translation_gone');
      },
      cancel: async () => {}
    },
    () => {},
    () => 'bilingual',
    0
  );
  flapCtrl.show();
  await flushMicrotasks();
  assert.equal(flapStarts, 4, 'initial start + 3 MAX_GONE_RESTARTS must bound empty-poll 404 loops');
  assert.equal(flapCtrl.phase, 'failed');
  assert.equal(flapCtrl.error, 'translation_gone');

  // 4. bilingualSlottedMarkdown keeps slot markers inside headings with trailing newlines and skips kind="code"
  const slotted = bilingualSlottedMarkdown(
    [
      { id: 'h0', kind: 'heading', prefix: '# ', source: 'Release\n' },
      { id: 'c1', kind: 'code', prefix: '\n', source: '    const x = 1;\n' },
      { id: 'p2', kind: 'paragraph', prefix: '\n', source: 'Done.' }
    ],
    ''
  );
  const parsed = parseMarkdown(slotted, true);
  assert.equal(parsed[0].kind, 'heading');
  assert.equal(parsed[0].slotId, 'h0', 'slot marker must stay on heading line before trailing newline');
  assert.equal(slotted.includes('\uE010c1\uE011'), false, 'indented kind=code blocks must not get slot markers');
  assert.equal(parsed.some((b) => b.slotId === 'p2'), true);
});
