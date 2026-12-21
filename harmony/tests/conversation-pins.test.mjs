import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';
import { buildQuickCommandGroups } from '../entry/src/main/ets/core/QuickCommandPalette.ts';
import {
  CONVERSATION_PINS_MAX,
  applyEndDirectionToSidebarConfig,
  applyMakeDirectionToSidebarConfig,
  applyPinChangeToSidebarConfig,
  conversationPinPath,
  conversationPinsOrthogonal,
  conversationPinsSupported,
  directionEndAndPinPath,
  directionEndPath,
  directionMakePath,
  effectiveConversationPins,
  isConversationPinned,
  isDirectionLeader,
  mapConversationPinErrorCode,
  matchesConversationPin,
  pinnedConversationIds,
  readConversationPins,
  removeConversationFromSidebarConfig,
  serializeConversationPins
} from '../entry/src/main/ets/core/ConversationPins.ts';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'pins-boundary:' + specifier, shortCircuit: true };
    if (specifier === '../core/SessionSnapshot' ||
      (context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache') ||
      (context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules')) ||
      (context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext',
        './ChatDraftStore', './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents',
        '../core/ConversationPlan', '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent',
        '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity',
        '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive',
        './SessionRelations', '../core/WorkPresentation', '../core/HubModules', '../core/HubCompat',
        '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace',
        '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings',
        '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation',
        '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover',
        '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet',
        '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings',
        '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget', '../core/PhoneInterfaceStyle',
        '../core/ChatForwardWire', '../core/Markdown'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'pins-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') ||
      context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier)) {
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      }
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier)) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'pins-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/AssistantView.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/SessionArchive.ets') || context.parentURL?.endsWith('/SessionRelations.ets') ||
      context.parentURL?.endsWith('/NavigationContext.ets') || context.parentURL?.endsWith('/ChatDraftStore.ets') ||
      context.parentURL?.endsWith('/Compatibility.ets')) && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/ChatForwardWire') {
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') &&
      ['../core/OutboundSenders', '../core/ItemsLoadRecovery', '../core/SupervisionFleet', '../core/ConversationPins', '../core/DriverDescriptor'].includes(specifier)) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/AgentAttention.ets') || context.parentURL?.endsWith('/AgentViews.ets') || context.parentURL?.endsWith('/InteractionDecision.ets')) && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('pins-boundary:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {} };
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '',
              requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') {
              super(code || 'request_failed');
              Object.assign(this, { status, code, resultUnknown, resultPending, userMessage, requestId, todoId, todoTitle, todoUrl, rawBody });
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request(...args) { return globalThis.__pinsTransportRequest(...args); }
            async requestBytes() { throw new Error('unused'); }
            send() {}
            close() {}
          }
          export class EndpointConfig {
            constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '') {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId });
            }
          }
          export class LocalStore {
            data = new Map();
            revision() { return 0; }
            accepts() { return true; }
            async put(k, v) { this.data.set(k, v); }
            async get(k) { return this.data.get(k) || ''; }
            async remove(k) { this.data.delete(k); }
            allowHub() {}
            async purgeHub() {}
          }
          export class CredentialVault {}
          export class TranscriptModel { async open() {} close() {} }
          export class SessionWorkspace {}
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() {} async forget() {} }
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            generateRandomUUID: () => crypto.randomUUID(),
            TextDecoder: { create: () => ({ decodeToString: () => '' }) }
          };
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
          export const common = {};
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const i18n = { getSystemLanguage: () => 'en-US', System: { getSystemLanguage: () => 'en-US', setAppPreferredLanguage() {} } };
          export const nativeNotifications = { receive() {}, async clear() {}, features() { return ['elicitation']; } };
          export const nativeLiveView = { async initialize() {}, async syncFromModel() {}, async receiveFleetEvent() {}, async stopNow() {}, setForeground() {} };
          export const replyTranslationStore = { pauseAll() {}, resumeAll() {}, resetAll() {}, async loadLocalPrefs() {}, toggle() {}, retry() {}, async setDefaultReplyMode() {}, async fetchRemotePrefs() { return { enabled: false, target: 'zh-Hans', mail: true }; }, async saveRemotePrefs() { return true; } };
          export class ReplyTranslationOwner { constructor(scopeKey = '', callDirect = async () => ({}), deviceId = async () => '') { Object.assign(this, { scopeKey, callDirect, deviceId }); } }
          export const conversationTopicsStore = { forgetHub() {}, reconnect() {}, invalidate() {} };
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} static suppressStoredSnapshot() {} static async commitStoredSnapshot() {} }
          export function clearImagePreviews() {}
          export function scheduleWidgetSnapshotSync() {}
          export async function clearWidgetSnapshot() {}
          export function decodeContinuationState() { return undefined; }
          export function tr(key) { return key; }
          export const Strings = { refresh() {}, get(k) { return k; } };
          export const segment = encodeURIComponent;
          export const withSourceContext = text => text;
          export const messageDisplay = text => text;
          export class IndexedArchiveStore { allowHub() {} hubEpoch() { return 0; } scopeFor(h, m, e = 0) { return JSON.stringify([h, m, e]); } isOpen() { return false; } isScopeCurrent() { return true; } async open() {} async close() {} async purgeHub() {} async clearOnDemo() {} async search() { return []; } async indexConversations() {} async indexMessages() {} async indexKnowledge() {} }
          export const nativePushKit = { diagnosticsSnapshot() { return { status: 'idle', registered: false, hasToken: false, maskedToken: '', tokenLength: 0, tokenFingerprint: '', lastCheckedAtMs: 0, messageCount: 0 }; }, async inspectToken() { return { status: 'unavailable', registered: false, hasToken: false, maskedToken: '', tokenLength: 0, tokenFingerprint: '', lastCheckedAtMs: 0, messageCount: 0 }; }, getTokenForCopy() { return ''; } };
          export class PairingTarget {}
          export const UIPlacementReads = class { connect() {} disconnect() {} async invalidate() {} async patch() {} async retry() {} };
          export const PrivateUIPlacementReads = class { carrier = ''; connectOwner() {} disconnect() {} async setCarrierAvailable() {} async invalidate() {} async patch() {} async retry() {} };
          export const UI_PLACEMENTS_FEATURE = 'ui_placements_v1';
          export function publicPlacementAccess() { return false; }
          export function conversationHeaderPatch() {}
          export function conversationPlacementPatch() {}
          export function conversationPlacementReset() {}
          export function composerModelVariantPatch() {}
          export function secondaryPlacementPatch() {}
          export function secondaryPlacementReset() {}
          export function savedPromptPlacementPatch() {}
          export function savedPromptPlacementReset() {}
          export function savedPromptsConcernsManager() { return false; }
          export function collaborationRoleDispatchSupported() { return false; }
          export function readCollaborationRoles() { return null; }
          export function saveCollaborationRole() { return null; }
          export function deleteCollaborationRole() { return null; }
          export function activityFeedRound() { return null; }
          export function splitBackgroundRounds() { return []; }
          export function isDuplicateMentionContext() { return false; }
          export function parseBranchGroup() { return null; }
          export function extractAssistantReplyFiles() { return []; }
          export function liftedMessageWords() { return ''; }
          export function markdownVisibleText() { return ''; }
          export function parseMarkdown() { return []; }
          export class AssistantViewModel { static forgetProfile() {} }
          export const chatTrace = { mark() {}, event() {} };
          export function parseReplyTokenUsage() { return null; }
          export class SnapshotIndexCache { clear() {} get() { return undefined; } }
          export function applyOptimisticArchivedToRows(rows) { return rows; }
          export function canDeleteSessionRecord() { return false; }
          export function acceptConversationTrayRecord() {}
          export function parseConversationTrayRecord() { return null; }
          export function isDeletedConversation(d) { return d?.deleted === true; }
          export function resolveVisualAnswersDensity() { return 'auto'; }
          export class HubProfile { constructor(id = '', name = '', baseUrl = '') { Object.assign(this, { id, name, baseUrl, hubId: id, manager: '', addresses: [], manualAddressOrder: false, viaAddresses: [], pin: '' }); } }
          export class Pairing { static async selectRoutes() { return { winner: null, attempts: [] }; } }
          export class PersonalTodoRequest {}
          export class UIPlacementPatch {}
          export class ConfidentialVault { probeCapability() { return {}; } async remove() {} async redactForLocalInference(_h, t) { return { redactedText: t, redactionCount: 0, categories: [] }; } }
          export class LocalAiBridge { allowHub() {} async initialize() {} async release() {} async purgeHub() {} async indexImage() { return false; } async searchImages() { return []; } async answerFromArchive() { return {}; } getDiagnostics() { return {}; } }
          export const deviceFeatures = {};
          export const phoneInterfaceStyleID = () => 'default';
          export const storedPhoneInterfaceStyle = () => 'default';
          export class TodoRead { change = 0; }
          export const UI_PLACEMENTS_SYNC_INTERVAL_MS = 0;
        `
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/@Computed\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});
registerSnapshotTaskpool();

const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { EndpointConfig, HttpFailure, LocalStore } = await import('pins-boundary:../platform/HubTransport');

const readEts = rel => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

test('core ConversationPins enforces deduplication, cap 50, role exclusion, and pure config updates', () => {
  const many = Array.from({ length: 60 }, (_, i) => ({ conversation_id: `c-${i}`, machine_id: 'mac' }));
  many.unshift({ conversation_id: 'c-0', machine_id: 'mac-dup' });
  const snap = readConversationPins({ conversation_pins_supported: true, pinned_conversations: many });
  assert.equal(snap.supported, true);
  assert.equal(snap.pins.length, CONVERSATION_PINS_MAX);
  assert.equal(snap.pins[0].conversation_id, 'c-0');
  assert.equal(snap.pins[0].machine_id, 'mac-dup');

  const cfg = {
    main: 'main-chat',
    background_supervisor: 'bg-sup',
    leaders: ['dir-1'],
    conversation_pins_supported: true,
    pinned_conversations: [
      { conversation_id: 'main-chat', machine_id: 'mac' },
      { conversation_id: 'bg-sup', machine_id: 'mac' },
      { conversation_id: 'dir-1', machine_id: 'mac' },
      { conversation_id: 'chat-a', machine_id: 'mac-a' },
      { conversation_id: 'chat-b', machine_id: 'mac-b' }
    ]
  };
  assert.deepEqual(pinnedConversationIds(cfg), ['chat-a', 'chat-b']);
  assert.equal(isConversationPinned(cfg, 'chat-a'), true);
  assert.equal(isConversationPinned(cfg, 'dir-1'), false);
  assert.equal(isDirectionLeader(cfg, 'dir-1'), true);
  assert.equal(conversationPinsSupported(cfg), true);
  assert.equal(matchesConversationPin(effectiveConversationPins(cfg), 'chat-a', 'mac-a'), true);
  assert.equal(matchesConversationPin(effectiveConversationPins(cfg), 'chat-a', 'mac-b'), false);

  // Pin prepends new chat; repinning existing keeps its order (idempotent).
  const afterPin = applyPinChangeToSidebarConfig(cfg, 'chat-c', 'mac-c', true);
  assert.deepEqual(pinnedConversationIds(afterPin), ['chat-c', 'chat-a', 'chat-b']);
  const afterRepin = applyPinChangeToSidebarConfig(afterPin, 'chat-b', 'mac-b', true);
  assert.deepEqual(pinnedConversationIds(afterRepin), ['chat-c', 'chat-a', 'chat-b']);

  // Make Direction removes from ordinary pins; End-and-Pin moves from leaders to front of pins.
  const afterMake = applyMakeDirectionToSidebarConfig(afterPin, 'chat-a');
  assert.deepEqual(afterMake.leaders, ['dir-1', 'chat-a']);
  assert.deepEqual(pinnedConversationIds(afterMake), ['chat-c', 'chat-b']);
  const afterConvert = applyEndDirectionToSidebarConfig(afterMake, 'chat-a', true, 'mac-a');
  assert.deepEqual(afterConvert.leaders, ['dir-1']);
  assert.deepEqual(pinnedConversationIds(afterConvert), ['chat-a', 'chat-c', 'chat-b']);
  const afterRemove = removeConversationFromSidebarConfig(afterConvert, 'chat-a');
  assert.deepEqual(pinnedConversationIds(afterRemove), ['chat-c', 'chat-b']);

  assert.equal(conversationPinPath('a/b'), '/api/v1/assistant/conversations/a%2Fb/pin');
  assert.equal(directionMakePath('a/b'), '/api/v1/assistant/directions/a%2Fb/make');
  assert.equal(directionEndPath('a/b'), '/api/v1/assistant/directions/a%2Fb/end');
  assert.equal(directionEndAndPinPath('a/b'), '/api/v1/assistant/directions/a%2Fb/end-and-pin');
  assert.equal(mapConversationPinErrorCode('conversation_pin_limit', 409, true), 'phone_chat_pin_limit');
  assert.equal(mapConversationPinErrorCode('conversation_role_conflict', 409, true), 'phone_chat_pin_role_conflict');
  assert.equal(mapConversationPinErrorCode('conversation_archived', 409, true), 'phone_chat_pin_archived');
  assert.equal(mapConversationPinErrorCode('not_a_direction', 409, true), 'phone_chat_not_a_direction');
  assert.equal(mapConversationPinErrorCode('route_not_found', 404, true), 'phone_chat_pins_unavailable');
  assert.equal(serializeConversationPins([{ conversation_id: ' x ', machine_id: ' m ' }])[0].conversation_id, 'x');
});

test('HubRepository routes pin, unpin, make, end and end-and-pin with manager context and never falls back to /end', async () => {
  const calls = [];
  globalThis.__pinsTransportRequest = async (path, method, payload, _op, _bytes, _timeout, headers) => {
    calls.push({ path, method, payload, headers });
    if (path.endsWith('/end-and-pin') && calls.length === 6) {
      throw new HttpFailure(404, 'route_not_found');
    }
    return JSON.stringify({ conversation_id: 'chat-1', pinned: method !== 'DELETE', ended: path.endsWith('/end-and-pin'), changed: true });
  };
  const repo = new HubRepository(new EndpointConfig('https://hub.example', 'hub-1', 'tok', '', 'mgr-a'));
  await repo.pinConversation('chat-1', 'mgr-b');
  await repo.unpinConversation('chat-1', 'mgr-b');
  await repo.makeDirection('chat-1', 'mgr-b');
  await repo.endDirection('chat-1', 'mgr-b');
  await repo.endDirectionAndPin('chat-1', 'mgr-b');
  await assert.rejects(repo.endDirectionAndPin('chat-1', 'mgr-b'), { status: 404, code: 'route_not_found' });

  assert.deepEqual(calls.map(c => [c.method, c.path, c.payload, c.headers['X-Persona-Manager']]), [
    ['POST', '/api/v1/assistant/conversations/chat-1/pin', '', 'mgr-b'],
    ['DELETE', '/api/v1/assistant/conversations/chat-1/pin', '', 'mgr-b'],
    ['POST', '/api/v1/assistant/directions/chat-1/make', '', 'mgr-b'],
    ['POST', '/api/v1/assistant/directions/chat-1/end', '', 'mgr-b'],
    ['POST', '/api/v1/assistant/directions/chat-1/end-and-pin', '', 'mgr-b'],
    ['POST', '/api/v1/assistant/directions/chat-1/end-and-pin', '', 'mgr-b']
  ]);
});

test('DemoRepository faithfully simulates ordinary pins, direction conversion, mutual exclusion and archive cleanup', async () => {
  const demo = new DemoRepository();
  const initial = await demo.call('/api/v1/assistant');
  assert.equal(initial.conversation_pins_supported, true);
  assert.deepEqual(initial.pinned_conversations, []);

  // Main chat cannot be pinned.
  await assert.rejects(demo.call(`/api/v1/assistant/conversations/${demo.mainId}/pin`, 'POST', {}), {
    status: 409, code: 'conversation_role_conflict'
  });

  // Pin + idempotent re-pin.
  const firstPin = await demo.call('/api/v1/assistant/conversations/demo-recent-review/pin', 'POST', {});
  assert.deepEqual(firstPin, { conversation_id: 'demo-recent-review', pinned: true, changed: true });
  const dupPin = await demo.call('/api/v1/assistant/conversations/demo-recent-review/pin', 'POST', {});
  assert.deepEqual(dupPin, { conversation_id: 'demo-recent-review', pinned: true, changed: false });
  assert.equal(demo.roster().pinnedConversations.length, 1);
  assert.equal(demo.roster().conversationPinsSupported, true);

  // Promoting to direction clears ordinary pin atomically.
  await demo.call('/api/v1/assistant/directions/demo-recent-review/make', 'POST', {});
  const afterMake = await demo.call('/api/v1/assistant');
  assert.deepEqual(afterMake.leaders, ['demo-recent-review']);
  assert.deepEqual(afterMake.pinned_conversations, []);

  // Direct pin on an active direction is rejected.
  await assert.rejects(demo.call('/api/v1/assistant/conversations/demo-recent-review/pin', 'POST', {}), {
    status: 409, code: 'conversation_role_conflict'
  });

  // End-and-Pin converts direction to ordinary pin in one operation; repeat is idempotent no-op.
  const converted = await demo.call('/api/v1/assistant/directions/demo-recent-review/end-and-pin', 'POST', {});
  assert.deepEqual(converted, { conversation_id: 'demo-recent-review', ended: true, pinned: true, changed: true });
  const repeatConvert = await demo.call('/api/v1/assistant/directions/demo-recent-review/end-and-pin', 'POST', {});
  assert.deepEqual(repeatConvert, { conversation_id: 'demo-recent-review', ended: false, pinned: true, changed: false });
  const afterConvert = await demo.call('/api/v1/assistant');
  assert.deepEqual(afterConvert.leaders, []);
  assert.deepEqual(afterConvert.pinned_conversations.map(p => p.conversation_id), ['demo-recent-review']);

  // Archiving clears ordinary pin and unarchiving does not revive it.
  await demo.call('/api/v1/assistant/conversations/demo-recent-review/archive', 'POST', {});
  assert.deepEqual((await demo.call('/api/v1/assistant')).pinned_conversations, []);
  await demo.call('/api/v1/assistant/conversations/demo-recent-review/unarchive', 'POST', {});
  assert.deepEqual((await demo.call('/api/v1/assistant')).pinned_conversations, []);

  // End-and-pin on non-direction returns 409 not_a_direction.
  await assert.rejects(demo.call('/api/v1/assistant/directions/demo-recent-review/end-and-pin', 'POST', {}), {
    status: 409, code: 'not_a_direction'
  });
});

test('ClientModel whitelists pins in sidebarConfig, refreshes live on assistant_settings, fences stale/foreign replies, and strips capability on snapshot restore', async () => {
  const model = new ClientModel();
  try {
    model.profile.id = 'hub-1';
    model.profile.hubId = 'hub-1';
    model.profile.manager = 'work';
    model.connected = true;
    model.demo = false;

    const pending = [];
    model.repository = {
      close() {},
      call(path) {
        const d = Promise.withResolvers();
        pending.push({ path, ...d });
        return d.promise;
      }
    };

    // 1. acceptSidebarConfig whitelists pinned_conversations and conversation_pins_supported.
    model.acceptSidebarConfig({
      main: 'main-chat',
      machine_id: 'mac',
      leaders: ['dir-1'],
      pinned_conversations: [{ conversation_id: 'pin-1', machine_id: 'mac' }],
      conversation_pins_supported: true
    });
    assert.equal(model.conversationPinsSupported(), true);
    assert.deepEqual(model.pinnedConversationIds(), ['pin-1']);

    // 2. Snapshot restore strips conversation_pins_supported while preserving cached pins.
    const scope = model.scope();
    await model.local.put('snapshot:' + scope, JSON.stringify({
      sessions: [],
      conversations: [],
      heldActions: [],
      sidebarConfig: JSON.stringify({
        main: 'main-chat',
        leaders: ['dir-1'],
        pinned_conversations: [{ conversation_id: 'cached-pin', machine_id: 'mac' }],
        conversation_pins_supported: true
      })
    }));
    await model.restoreSnapshot(model.connectionGeneration(), scope);
    assert.deepEqual(model.pinnedConversationIds(), ['cached-pin']);
    assert.equal(model.conversationPinsSupported(), false, 'offline snapshot must never grant write capability');

    // 3. Real-time refreshAssistantSettings updates sidebarConfig and fences stale / foreign-manager responses.
    const slow = model.refreshAssistantSettings();
    const fast = model.refreshAssistantSettings();
    assert.equal(pending.length, 2);
    pending[1].resolve({
      manager: 'work',
      main: 'main-chat',
      leaders: [],
      pinned_conversations: [{ conversation_id: 'live-pin', machine_id: 'mac' }],
      conversation_pins_supported: true
    });
    await fast;
    assert.deepEqual(model.pinnedConversationIds(), ['live-pin']);
    assert.equal(model.conversationPinsSupported(), true);

    // Late older response must not overwrite newer state.
    pending[0].resolve({
      manager: 'work',
      main: 'main-chat',
      leaders: ['stale-dir'],
      pinned_conversations: [],
      conversation_pins_supported: false
    });
    await slow;
    assert.deepEqual(model.pinnedConversationIds(), ['live-pin']);
    assert.equal(model.conversationPinsSupported(), true);

    // Foreign manager response must be rejected.
    const foreign = model.refreshAssistantSettings();
    pending[2].resolve({
      manager: 'other-manager',
      main: 'other-main',
      leaders: ['foreign-dir'],
      pinned_conversations: [{ conversation_id: 'foreign-pin', machine_id: 'mac' }],
      conversation_pins_supported: false
    });
    await foreign;
    assert.deepEqual(model.pinnedConversationIds(), ['live-pin']);
    assert.equal(model.conversationPinsSupported(), true);

    // 4. Ordinary assistant_settings invalidation triggers live refreshAssistantSettings -> updates sidebarConfig.
    model.queueRefresh = () => {};
    model.event(JSON.stringify({ type: 'assistant_settings', manager: 'work', sidebar: { all_chats: 5 } }));
    assert.equal(pending.length, 3, 'count-only sidebar broadcast must not trigger assistant settings refresh');
    model.event(JSON.stringify({ type: 'assistant_settings', manager: 'work' }));
    assert.equal(pending.length, 4, 'ordinary assistant_settings event must trigger live refresh');
    pending[3].resolve({
      manager: 'work',
      main: 'main-chat',
      leaders: [],
      pinned_conversations: [{ conversation_id: 'ws-pin', machine_id: 'mac' }, { conversation_id: 'live-pin', machine_id: 'mac' }],
      conversation_pins_supported: true
    });
    await new Promise(done => setImmediate(done));
    assert.deepEqual(model.pinnedConversationIds(), ['ws-pin', 'live-pin']);

    // 5. conversation_deleted prunes the deleted chat from pinned_conversations immediately.
    model.event(JSON.stringify({ type: 'conversation_deleted', manager: 'work', conversation_id: 'ws-pin' }));
    assert.deepEqual(model.pinnedConversationIds(), ['live-pin']);

    // 6. Demo roster populates sidebarConfig pins capability truthfully.
    model.useDemo();
    assert.equal(model.conversationPinsSupported(), true);
  } finally {
    stopClientTimers(model);
  }
});

test('QuickCommandPalette separates pinned and direction aliases, UI surfaces converge cleanly, and 4 locales stay in parity', () => {
  const dirMatches = buildQuickCommandGroups('direction', [], { showDirections: true, showAllChats: true });
  assert.ok(dirMatches.flatMap(g => g.entries).some(e => e.id === 'action:open_directions'));

  const pinMatches = buildQuickCommandGroups('pinned', [], { showDirections: true, showAllChats: true });
  const pinIds = pinMatches.flatMap(g => g.entries).map(e => e.id);
  assert.equal(pinIds.includes('action:open_directions'), false, 'pinned must no longer alias Directions');
  assert.equal(pinIds.includes('action:open_all_chats'), true);

  // Dual write entries converged; no legacy /directions/{id}/make|end togglePin in AutoConversationsSheet.
  const autoSheet = readEts('components/AutoConversationsSheet.ets');
  assert.doesNotMatch(autoSheet, /\/directions\/.*\/make/);
  assert.match(autoSheet, /pinConversation/);
  assert.match(autoSheet, /unpinConversation/);
  assert.match(autoSheet, /makeDirection/);
  assert.match(autoSheet, /endDirection/);
  assert.match(autoSheet, /endDirectionAndPin/);

  const allChats = readEts('components/PhoneAllChats.ets');
  assert.match(allChats, /pinConversation/);
  assert.match(allChats, /unpinConversation/);
  assert.match(allChats, /makeDirection/);
  assert.match(allChats, /endDirection/);
  assert.match(allChats, /endDirectionAndPin/);

  const sidebar = readEts('components/SidebarConversationGroups.ets');
  assert.match(sidebar, /spaces\.directions/);
  assert.match(sidebar, /spaces\.pinned_section/);
  assert.ok(sidebar.indexOf('spaces.directions') < sidebar.indexOf('spaces.pinned_section'));
  assert.ok(sidebar.indexOf('spaces.pinned_section') < sidebar.indexOf('spaces.recent'));

  // MentionMenuModel, AssistantModelSwitch, and PhoneConversationSearch keep independent semantics.
  for (const rel of ['models/MentionMenuModel.ets', 'models/AssistantModelSwitch.ets', 'components/PhoneConversationSearch.ets']) {
    assert.doesNotMatch(readEts(rel), /pinned_conversations|conversation_pins_supported/);
  }

  // No Labs switch for conversation_pins_ui anywhere under harmony/.
  for (const rel of ['core/LabsSettings.ts', 'components/LabsSettingsPage.ets', 'models/ClientModel.ets', 'core/ConversationPins.ts']) {
    assert.doesNotMatch(readEts(rel), /conversation_pins_ui/);
  }

  // All 4 locale directories contain the new keys and clarified Directions heading.
  const requiredWaveKeys = [
    'phone_sidebar_pinned', 'phone_chat_pin_ordinary', 'phone_chat_unpin_ordinary',
    'phone_chat_pinned_ordinary', 'phone_chat_unpinned_ordinary', 'phone_chat_make_direction',
    'phone_chat_end_direction', 'phone_chat_convert_to_pin', 'phone_chat_convert_to_pin_title',
    'phone_chat_convert_to_pin_message', 'phone_chat_convert_to_pin_confirm',
    'phone_chat_converted_to_pin', 'phone_chat_archive_direction_title',
    'phone_chat_archive_direction_message', 'phone_chat_pin_limit', 'phone_chat_pin_role_conflict',
    'phone_chat_pin_archived', 'phone_chat_not_a_direction', 'phone_chat_pins_unavailable',
    'phone_all_chats_directions_only', 'phone_chat_direction_settings', 'phone_chat_direction_title',
    'phone_chat_direction_standalone', 'phone_chat_direction_standalone_desc',
    'phone_chat_direction_file_under', 'phone_chat_direction_file_under_desc',
    'phone_chat_direction_search', 'phone_chat_direction_promote', 'phone_chat_direction_promote_desc',
    'phone_chat_direction_promote_confirm', 'phone_chat_direction_active_title',
    'phone_chat_direction_active_desc', 'phone_chat_direction_end_confirm',
    'phone_chat_direction_none_available'
  ];
  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const baseStrings = new Map(
      JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url), 'utf8')).string
        .map(item => [item.name, item.value])
    );
    const waveStrings = new Map(
      JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/wave38b_agents_convos.json`, import.meta.url), 'utf8')).string
        .map(item => [item.name, item.value])
    );
    assert.notEqual(baseStrings.get('phone_sidebar_directions'), 'Pinned');
    assert.notEqual(baseStrings.get('phone_sidebar_directions'), '常驻');
    assert.notEqual(baseStrings.get('phone_sidebar_directions'), '常駐');
    for (const key of requiredWaveKeys) {
      assert.ok((waveStrings.get(key) || '').trim().length > 0, `${locale}:${key} missing`);
    }
  }
});

test('conversation_pins_orthogonal decouples directions from pins, strips capability from snapshots, and wires unified UI', async () => {
  const cfg = {
    main: 'main-chat',
    background_supervisor: 'bg-sup',
    leaders: ['dir-1'],
    conversation_pins_supported: true,
    conversation_pins_orthogonal: true,
    pinned_conversations: [
      { conversation_id: 'main-chat', machine_id: 'mac' },
      { conversation_id: 'bg-sup', machine_id: 'mac' },
      { conversation_id: 'dir-1', machine_id: 'mac' },
      { conversation_id: 'chat-a', machine_id: 'mac' }
    ]
  };
  assert.equal(conversationPinsOrthogonal(cfg), true);
  assert.equal(readConversationPins(cfg).orthogonal, true);
  // Active direction lead stays in pinned_conversations while main/background stay excluded.
  assert.deepEqual(pinnedConversationIds(cfg), ['dir-1', 'chat-a']);
  assert.equal(isConversationPinned(cfg, 'dir-1'), true);
  assert.equal(isDirectionLeader(cfg, 'dir-1'), true);

  // Unpinning a direction never removes it from leaders.
  const afterUnpin = applyPinChangeToSidebarConfig(cfg, 'dir-1', 'mac', false);
  assert.deepEqual(afterUnpin.leaders, ['dir-1']);
  assert.deepEqual(pinnedConversationIds(afterUnpin), ['chat-a']);

  // Promoting a chat in orthogonal mode adds to leaders AND default-pins at front.
  const afterMake = applyMakeDirectionToSidebarConfig(afterUnpin, 'chat-b', 'mac-b');
  assert.deepEqual(afterMake.leaders, ['dir-1', 'chat-b']);
  assert.deepEqual(pinnedConversationIds(afterMake), ['chat-b', 'chat-a']);

  // ClientModel accepts conversation_pins_orthogonal and strips it on snapshot restore.
  const model = new ClientModel();
  try {
    model.profile.id = 'hub-o';
    model.profile.hubId = 'hub-o';
    model.profile.manager = 'work';
    model.connected = true;
    model.demo = false;
    model.acceptSidebarConfig({
      main: 'main-chat',
      machine_id: 'mac',
      leaders: ['dir-1'],
      pinned_conversations: [{ conversation_id: 'dir-1', machine_id: 'mac' }],
      conversation_pins_supported: true,
      conversation_pins_orthogonal: true
    });
    assert.equal(model.conversationPinsOrthogonal(), true);
    assert.deepEqual(model.pinnedConversationIds(), ['dir-1']);

    const scope = model.scope();
    await model.local.put('snapshot:' + scope, JSON.stringify({
      sessions: [],
      conversations: [],
      heldActions: [],
      sidebarConfig: JSON.stringify({
        main: 'main-chat',
        leaders: ['dir-1'],
        pinned_conversations: [{ conversation_id: 'dir-1', machine_id: 'mac' }],
        conversation_pins_supported: true,
        conversation_pins_orthogonal: true
      })
    }));
    await model.restoreSnapshot(model.connectionGeneration(), scope);
    assert.equal(model.conversationPinsOrthogonal(), false, 'offline snapshot must strip conversation_pins_orthogonal');
    assert.equal(model.conversationPinsSupported(), false);
  } finally {
    stopClientTimers(model);
  }

  // Verify unified Direction sheet, sidebar direction tree retention, and Directions-only filter wiring.
  assert.match(readEts('components/DirectionMembershipSheet.ets'), /phone_chat_direction_standalone/);
  assert.match(readEts('components/DirectionMembershipSheet.ets'), /phone_chat_direction_file_under/);
  assert.match(readEts('components/DirectionMembershipSheet.ets'), /phone_chat_direction_promote/);
  assert.match(readEts('components/PhoneAllChats.ets'), /phone_all_chats_directions_only/);
  assert.match(readEts('components/PhoneAllChats.ets'), /DirectionMembershipSheet/);
  assert.match(readEts('components/SidebarConversationGroups.ets'), /orthogonalSidebarChats/);
  assert.match(readEts('components/SidebarConversationGroups.ets'), /isDirectionRow/);
  assert.match(readEts('components/RemovalActions.ets'), /conversationPinsOrthogonal/);
});
