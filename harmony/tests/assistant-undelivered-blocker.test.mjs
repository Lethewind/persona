import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, existsSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const STUBS = new Map([
  ['aub-stub:transport', `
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
      async request(...args) { return globalThis.aubTestRequest ? globalThis.aubTestRequest(...args) : '{}'; }
      async requestBytes() { return { data: new ArrayBuffer(0), contentType: 'application/octet-stream' }; }
      send() {}
      hello() { return true; }
      close() {}
    }
  `],
  ['aub-stub:local-store', `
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
  ['aub-stub:arkts', `
    export const url = { URL: { parseURL: value => new URL(value) } };
    export const util = {
      TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
      TextDecoder: { create: () => new TextDecoder() },
      generateRandomUUID: () => 'aub-uuid-' + (++globalThis.aubUuidCounter)
    };
  `],
  ['aub-stub:client-boundary', `
    export const common = {};
    export const bundleManager = {
      BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
      getBundleInfoForSelfSync: () => ({ versionCode: 1000000 })
    };
    export const preferences = {
      async getPreferences() {
        return { getSync: () => '', putSync() {}, async flush() {} };
      }
    };
    export const hilog = { info() {}, debug() {}, warn() {}, error() {} };
    export const i18n = {
      getSystemLanguage: () => 'en-US',
      System: { setAppPreferredLanguage() {} }
    };
    export const tr = key => key;
    export const Strings = { refresh() {} };
    export const segment = encodeURIComponent;
    export const withSourceContext = text => text;
    export const messageDisplay = text => ({ text, sources: [] });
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
    if (specifier === '@kit.ArkTS') return { url: 'aub-stub:arkts', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'aub-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'aub-stub:local-store', shortCircuit: true };
    if (specifier === './TaskRouteCompat') return { url: new URL('./TaskRouteCompat.ets', context.parentURL).href, shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'aub-stub:client-boundary', shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/SessionSnapshot', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubCompat', '../core/HubModules', '../core/Markdown', '../core/ChatForwardWire', '../core/PhoneInterfaceStyle', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget', './ReplyTranslationStore'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'aub-stub:client-boundary', shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const candidates = specifier.endsWith('.ts') || specifier.endsWith('.ets')
        ? [specifier]
        : [specifier + '.ts', specifier + '.ets'];
      for (const cand of candidates) {
        const target = new URL(cand, context.parentURL);
        if (existsSync(target)) {
          if (cand.includes('/platform/') || cand.includes('/design/')) {
            return { url: 'aub-stub:client-boundary', shortCircuit: true };
          }
          return { url: target.href, shortCircuit: true };
        }
      }
      return { url: 'aub-stub:client-boundary', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'aub-stub:client-boundary', shortCircuit: true };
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
globalThis.aubUuidCounter = 0;

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HeldAgentMessage, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
const readRes = (loc, file) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${loc}/element/${file}`, import.meta.url), 'utf8'));

test('HeldAgentMessage.from accepts assistant-kept undelivered entries with empty computer and decodes background blocker fields', () => {
  const held = HeldAgentMessage.from({
    id: 'msg-bg-1',
    text: 'Please deploy now',
    state: 'waiting',
    queued: true,
    error: 'Waiting on 2 background tasks: npm test (4m)',
    blocker: 'background_tasks',
    background_tasks: [
      { description: 'npm test', started_at: '2026-12-16T05:00:00Z' },
      { command: 'go build ./...', started_at: 1797400000 }
    ],
    background_tasks_count: 3
  });
  assert.ok(held, 'assistant-kept undelivered entry without computer must not be dropped');
  assert.equal(held.id, 'msg-bg-1');
  assert.equal(held.computer, '');
  assert.equal(held.state, 'waiting');
  assert.equal(held.queued, true);
  assert.equal(held.line, 'Waiting on 2 background tasks: npm test (4m)');
  assert.equal(held.blocker, 'background_tasks');
  assert.equal(held.backgroundTasks.length, 2);
  assert.equal(held.backgroundTasks[0].description, 'npm test');
  assert.equal(held.backgroundTasks[0].startedAtMs, Date.parse('2026-12-16T05:00:00Z'));
  assert.equal(held.backgroundTasks[1].description, 'go build ./...');
  assert.equal(held.backgroundTasks[1].startedAtMs, 1797400000 * 1000);
  assert.equal(held.backgroundTasksCount, 3);

  const failedHeld = HeldAgentMessage.from({
    id: 'msg-fail-1',
    text: 'Old prompt',
    state: 'failed',
    queued: true,
    blocker: 'background_tasks'
  });
  assert.ok(failedHeld);
  assert.equal(failedHeld.queued, false);
  assert.equal(failedHeld.blocker, '');
  assert.equal(failedHeld.backgroundTasks.length, 0);

  assert.equal(HeldAgentMessage.from({ id: '', state: 'waiting' }), undefined);
  assert.equal(HeldAgentMessage.from({ id: 'bad', state: 'unknown' }), undefined);
});

test('ClientModel surfaces assistant-kept background-blocked messages, routes actions to assistant undelivered endpoints, and clears blocker after stop-background-and-send', async () => {
  const client = createClient();
  const calls = [];
  client.connected = true;
  client.demo = false;
  client.profile = { id: 'hub-1', manager: 'mgr-1', name: 'Hub', url: 'https://hub.example' };
  client.repository = {
    async call(path, method) {
      calls.push({ path, method });
      return { ok: true };
    }
  };

  const convRow = ResourceRow.from({
    id: 'conv-42',
    session_id: 'conv-42',
    machine_id: 'mac-1',
    state: 'working',
    background_working: true,
    capabilities: { can_read: true, can_send: true, can_approve: true, can_interrupt: true },
    undelivered: [
      {
        id: 'u-bg-1',
        text: 'Continue after build',
        state: 'waiting',
        queued: true,
        error: 'Waiting on 1 background task: build (2m)',
        blocker: 'background_tasks',
        background_tasks: [{ description: 'build', started_at: '2026-12-16T05:10:00Z' }],
        background_tasks_count: 1
      }
    ]
  }, 'conversation');

  // Even when a backing session row exists in client.sessions without undelivered,
  // assistant conversation undelivered entries must stay visible and actionable.
  const backingSession = ResourceRow.from({
    id: 'conv-42',
    session_id: 'conv-42',
    machine_id: 'mac-1',
    state: 'working',
    background_working: true,
    capabilities: { can_read: true, can_send: true, can_approve: true, can_interrupt: true }
  }, 'session');

  client.conversations = [convRow];
  client.sessions = [backingSession];
  client.selected = convRow;
  client.publishMessages();

  assert.equal(client.messages.length, 1, 'queued assistant undelivered message must be published');
  const heldMsg = client.messages[0];
  assert.equal(heldMsg.held?.id, 'u-bg-1');
  const blocker = client.heldBlockerFor(heldMsg);
  assert.equal(blocker?.blocker, 'background_tasks');
  assert.equal(blocker?.totalCount, 1);
  assert.equal(client.activeBackgroundBlockedHeld()?.message.held?.id, 'u-bg-1');
  assert.equal(client.offersHeldAction(heldMsg, false), true, 'assistant queued message must allow cancel');
  assert.equal(client.offersHeldAction(heldMsg, true), false, 'waiting queued message must not offer retry');

  const stopped = await client.stopBackgroundTasksAndSend('u-bg-1');
  assert.equal(stopped, true);
  assert.deepEqual(calls[0], {
    path: '/api/v1/assistant/conversations/conv-42/undelivered/u-bg-1/stop-background-and-send',
    method: 'POST'
  });
  assert.equal(client.activeBackgroundBlockedHeld(), undefined, 'blocker must clear after stop-background-and-send');
  assert.equal(client.messages[0].held?.blocker, '');

  // Cancel routes to assistant undelivered endpoint (never /held/).
  await client.actOnHeld(client.messages[0], false);
  assert.deepEqual(calls[1], {
    path: '/api/v1/assistant/conversations/conv-42/undelivered/u-bg-1',
    method: 'DELETE'
  });

  // Conversation heldReceipts reconcile cleanly on conversation refresh:
  // a stale conversation snapshot cannot resurrect a deleted entry, and once the hub removes it the receipt is pruned.
  const staleConv = ResourceRow.from({
    id: 'conv-42',
    session_id: 'conv-42',
    machine_id: 'mac-1',
    state: 'idle',
    capabilities: { can_read: true, can_send: true },
    undelivered: [{ id: 'u-bg-1', text: 'Continue after build', state: 'waiting', queued: true }]
  }, 'conversation');
  client.conversations = [staleConv];
  client.reconcileHeldReceipts(client, client.scope(), 'conversation');
  assert.equal(client.heldMessages(staleConv).length, 0, 'stale conversation snapshot must not resurrect canceled message');
  assert.equal(client.heldReceipts.length, 1, 'receipt stays until hub omits deleted entry');

  const cleanConv = ResourceRow.from({
    id: 'conv-42',
    session_id: 'conv-42',
    machine_id: 'mac-1',
    state: 'idle',
    capabilities: { can_read: true, can_send: true },
    undelivered: []
  }, 'conversation');
  client.conversations = [cleanConv];
  client.reconcileHeldReceipts(client, client.scope(), 'conversation');
  assert.equal(client.heldReceipts.length, 0, 'conversation cancel receipt must be pruned once hub drops the entry');

  // Read-only conversation viewer must not be offered held actions.
  const readOnlyConv = ResourceRow.from({
    id: 'conv-ro',
    session_id: 'conv-ro',
    machine_id: 'mac-1',
    state: 'idle',
    read_only: true,
    capabilities: { can_read: true, can_send: false, read_only: true },
    undelivered: [{ id: 'u-ro-1', text: 'Nope', state: 'failed', error: 'Failed' }]
  }, 'conversation');
  client.conversations = [readOnlyConv];
  client.selected = readOnlyConv;
  client.publishMessages();
  assert.equal(client.messages.length, 1);
  assert.equal(client.offersHeldAction(client.messages[0], true), false, 'read-only viewer must not be offered retry');
  assert.equal(client.offersHeldAction(client.messages[0], false), false, 'read-only viewer must not be offered cancel');

  // Assistant session row (kind === 'session', assistant === true) with empty computer routes to assistant undelivered path, not /held/.
  const assistantSession = ResourceRow.from({
    id: 'conv-sess-9',
    session_id: 'conv-sess-9',
    machine_id: 'mac-1',
    state: 'idle',
    assistant: true,
    capabilities: { can_read: true, can_send: true },
    undelivered: [{ id: 'u-sess-1', text: 'Retry me', state: 'failed', error: 'Timed out' }]
  }, 'session');
  client.features = ['agent_message_hold'];
  client.sessions = [assistantSession];
  client.selected = assistantSession;
  client.publishMessages();
  assert.equal(client.messages.length, 1);
  assert.equal(client.offersHeldAction(client.messages[0], true), true);
  await client.actOnHeld(client.messages[0], true);
  assert.deepEqual(calls[2], {
    path: '/api/v1/assistant/conversations/conv-sess-9/undelivered/u-sess-1/retry',
    method: 'POST'
  });

  // Non-assistant Agent session rows ignore empty/whitespace computer entries while keeping computer-bound entries.
  const agentSession = ResourceRow.from({
    id: 'agent-sess-1',
    session_id: 'agent-sess-1',
    machine_id: 'mac-1',
    state: 'idle',
    capabilities: { can_read: true, can_send: true },
    undelivered: [
      { id: 'u-agent-ok', text: 'For Desk', state: 'waiting', computer: 'Desk', error: 'Will send later.' },
      { id: 'u-agent-empty', text: 'Persona kept', state: 'failed', computer: '', error: 'Should drop' },
      { id: 'u-agent-blank', text: 'Blank computer', state: 'waiting', computer: '   ', error: 'Should drop' }
    ]
  }, 'session');
  client.sessions = [agentSession];
  client.selected = agentSession;
  client.publishMessages();
  assert.deepEqual(client.messages.map((m) => m.held?.id), ['u-agent-ok']);

  // heldBlockerFor must never resurrect a cached blocker once a message becomes unblocked or failed.
  const unblockedMsg = {
    held: HeldAgentMessage.from({ id: 'u-bg-1', text: 'Now failed', state: 'failed', blocker: 'background_tasks' })
  };
  assert.equal(client.heldBlockerFor(unblockedMsg), undefined);

  // ChatDraftStore.cacheHeldMessage persists conversation held updates under snapshot.conversations (not snapshot.sessions).
  const { ChatDraftStore } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');
  const { LocalStore } = await import('aub-stub:local-store');
  const local = new LocalStore();
  const store = new ChatDraftStore(local);
  await store.cacheHeldMessage('scope-1', 'target-conv', convRow, 'u-bg-1', { id: 'u-bg-1', state: 'waiting' }, () => true);
  const savedSnap = JSON.parse(await local.get('snapshot:scope-1'));
  assert.equal((savedSnap.conversations || []).length, 1);
  assert.equal((savedSnap.sessions || []).length, 0);
});

test('HeldMessagePresentation formats hub blocker error and no-computer fallbacks cleanly across locales', async () => {
  const { formatHeldStatusLine, formatHeldBlockerStatusLine } = await import('../entry/src/main/ets/core/HeldMessagePresentation.ts');
  const enBase = new Map(readRes('base', 'wave40_chat_parity.json').string.map((entry) => [entry.name, entry.value]));
  const enStr = new Map(readRes('base', 'string.json').string.map((entry) => [entry.name, entry.value]));
  const enReply = new Map(readRes('base', 'reply_translation.json').string.map((entry) => [entry.name, entry.value]));
  const trFn = (k) => enBase.get(k) ?? enReply.get(k) ?? enStr.get(k) ?? k;

  // Hub-produced blocker error line takes precedence over fallback copy.
  assert.equal(
    formatHeldBlockerStatusLine('Waiting on 1 background task: pytest (3m)', {
      blocker: 'background_tasks',
      tasks: [{ description: 'pytest', startedAtMs: null }],
      totalCount: 1
    }, trFn),
    'Waiting on 1 background task: pytest (3m)'
  );
  // Fallback copy when hub error is absent.
  assert.equal(
    formatHeldBlockerStatusLine('', {
      blocker: 'background_tasks',
      tasks: [{ description: 'pytest', startedAtMs: null }],
      totalCount: 1
    }, trFn),
    'Waiting on 1 running background task · pytest'
  );

  // Assistant-kept messages with empty computer must never render dangling "{computer}" sentences.
  assert.equal(
    formatHeldStatusLine({ computer: '', line: '', state: 'failed', queued: false }, trFn),
    'Could not deliver this message.'
  );
  assert.equal(
    formatHeldStatusLine({ computer: '', line: '', state: 'waiting', queued: false }, trFn),
    'Waiting to send.'
  );
  assert.equal(
    formatHeldStatusLine({ computer: '', line: '', state: 'waiting', queued: true }, trFn),
    'Waiting for your computer to finish the current turn'
  );
  assert.equal(
    formatHeldStatusLine({ computer: 'MacBook', line: '', state: 'failed', queued: false }, trFn),
    'Could not deliver this message to MacBook.'
  );

  // Verify all 4 Harmony locales carry the fallback strings.
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const map = new Map(readRes(loc, 'wave40_chat_parity.json').string.map((entry) => [entry.name, entry.value]));
    assert.ok(map.get('chat_undelivered_failed_default'), `${loc} missing chat_undelivered_failed_default`);
    assert.ok(map.get('chat_undelivered_waiting_default'), `${loc} missing chat_undelivered_waiting_default`);
  }

  // Verify Conversation.ets, ConversationInteractionHost.ets, and ConversationFallbackSlot.ets delegate to the presentation helpers.
  assert.match(readEts('components/Conversation.ets'), /ConversationHeldStatusRow\(/);
  assert.match(readEts('components/ConversationInteractionHost.ets'), /formatHeldStatusLine\(/);
  assert.match(readEts('components/ConversationFallbackSlot.ets'), /formatHeldBlockerStatusLine\(/);
});
