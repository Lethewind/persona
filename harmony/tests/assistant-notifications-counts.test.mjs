import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

const toastErrors = [];

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) {
      return { url: 'anc-stub:so', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'anc-stub:kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if ([
        './Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore',
        './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan',
        '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent',
        '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity',
        '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention',
        './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules',
        '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit',
        '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement',
        '../core/PhoneInterfaceStyle', '../core/ChatForwardWire', '../core/Markdown',
        '../core/SessionSnapshot', '../core/HubCompat', '../core/CountsView', '../core/NotificationSettings',
        '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation',
        '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover',
        '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet',
        '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue',
        '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins',
        '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget'
      ].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'anc-stub:' + specifier, shortCircuit: true };
    }
    if (
      context.parentURL?.includes('/entry/src/main/ets/') &&
      specifier.startsWith('.')
    ) {
      if (specifier === './TaskRouteCompat') return { url: new URL('./TaskRouteCompat.ets', context.parentURL).href, shortCircuit: true };
      if (specifier === './MutationStore') return { url: 'anc-stub:mutation-store', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'anc-stub:../platform/LocalStore', shortCircuit: true };
      if (specifier === '../platform/NativeNotifications') return { url: 'anc-stub:../platform/NativeNotifications', shortCircuit: true };
      if (specifier === '../platform/NativeLiveView') return { url: 'anc-stub:../platform/NativeLiveView', shortCircuit: true };
      if (specifier === '../platform/CredentialVault') return { url: 'anc-stub:../platform/CredentialVault', shortCircuit: true };
      if (specifier === '../platform/Pairing') return { url: 'anc-stub:../platform/Pairing', shortCircuit: true };
      if (specifier === '../platform/DictationPreference') return { url: 'anc-stub:../platform/DictationPreference', shortCircuit: true };
      if (specifier === '../platform/NativePreview') return { url: 'anc-stub:../platform/NativePreview', shortCircuit: true };
      if (specifier === '../platform/NativeFormSync') return { url: 'anc-stub:../platform/NativeFormSync', shortCircuit: true };
      if (specifier === '../design/Strings') return { url: 'anc-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'anc-stub:haptics', shortCircuit: true };
      if (specifier === './ToastCenter') return { url: 'anc-stub:toast-center', shortCircuit: true };
      if (specifier === './SshTunnel') return { url: 'anc-stub:./SshTunnel', shortCircuit: true };
      if (specifier === './KnowledgeRecording') return { url: 'anc-stub:./KnowledgeRecording', shortCircuit: true };
      if (specifier === './DeviceLook') return { url: 'anc-stub:./DeviceLook', shortCircuit: true };
      if (specifier === './ConversationTopicsStore') return { url: 'anc-stub:./ConversationTopicsStore', shortCircuit: true };
      if (specifier === './ChatAttachments') return { url: 'anc-stub:./ChatAttachments', shortCircuit: true };
      if (specifier === './SessionWorkspace') return { url: 'anc-stub:./SessionWorkspace', shortCircuit: true };
      if (specifier === './TranscriptModel') return { url: 'anc-stub:./TranscriptModel', shortCircuit: true };
      if (specifier === '../core/ContinuationState') return { url: 'anc-stub:../core/ContinuationState', shortCircuit: true };
      if (specifier === '../core/SessionSnapshot') return { url: new URL('../core/SessionSnapshot.ts', context.parentURL).href, shortCircuit: true };
      if (/\.(?:ts|ets)$/.test(specifier)) return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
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
    if (url === 'anc-stub:so') {
      return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    }
    if (url === 'anc-stub:kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => ({ decodeToString: () => '' }) },
            generateRandomUUID: () => crypto.randomUUID()
          };
        `
      };
    }
    if (url.startsWith('anc-stub:kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export const common = {};
          export const cert = {};
          export const connection = {};
          export const socket = {};
          export const cryptoFramework = {};
          export const rcp = {};
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 }) };
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const wantAgent = { OperationType: { START_ABILITY: 0 }, WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 }, async getWantAgent() { return {}; } };
          export const notificationManager = { async isNotificationEnabled() { return false; }, async cancelAll() {} };
          export const i18n = { getSystemLanguage: () => 'en-US', System: { setAppPreferredLanguage() {} } };
          export const deviceInfo = { osFullName: '5.0', sdkApiVersion: 26 };
        `
      };
    }
    if (url === 'anc-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export const tr = k => k; export const trError = k => k; export const Strings = { refresh() {} };' };
    }
    if (url === 'anc-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };' };
    }
    if (url === 'anc-stub:toast-center') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export const toastCenter = { error(msg) { globalThis.__ancToastErrors.push(msg); }, success() {}, info() {} };`
      };
    }
    if (url === 'anc-stub:mutation-store') {
      return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore { static forgetHub() {} }' };
    }
    if (url.startsWith('anc-stub:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed');
              this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class EndpointConfig {
            constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '', alternateUrls = []) {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId, alternateUrls });
            }
          }
          export class HubTransport { async request() { return '{}'; } close() {} hello() { return true; } send() { return true; } }
          export class LocalStore {
            data = new Map();
            revision() { return 0; }
            accepts() { return true; }
            async open() {}
            async close() {}
            async put(k, v) { this.data.set(k, v); }
            async get(k) { return this.data.get(k) || ''; }
            async remove(k) { this.data.delete(k); }
            allowHub() {}
            async purgeHub(hub) {
              for (const key of Array.from(this.data.keys())) {
                if (globalThis.__ancIsHubKey(key, hub)) this.data.delete(key);
              }
            }
          }
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class HubRepository {}
          export class TranscriptModel { async open() {} close() {} }
          export class SessionWorkspace {}
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} }
          export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export function clearImagePreviews() {}
          export const tr = k => k;
          export const trError = k => k;
          export const Strings = { refresh() {} };
          export const i18n = { getSystemLanguage: () => 'en-US', System: { setAppPreferredLanguage() {} } };
          export const common = {};
          export const util = { TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } }, generateRandomUUID: () => crypto.randomUUID() };
          export const url = { URL: { parseURL: v => new URL(v) } };
          export const segment = encodeURIComponent;
          export const withSourceContext = text => text;
          export const messageDisplay = text => text;
          export const nativeNotifications = {
            async initialize() {}, async clear() {},
            features(enabled) {
              const out = ['managers', 'extension_operations', 'extension_ui_stream_v1', 'elicitation', 'file_transfer', 'counts_view'];
              if (enabled) out.push('ws_notify');
              return out;
            },
            receive() {}
          };
          export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
          export function decodeContinuationState() { return undefined; }
          export async function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
          export function parseReplyTokenUsage() { return undefined; }
          export const replyTranslationStore = { resetAll() {}, bindOwner() {} };
          export class ReplyTranslationOwner {}
        `
      };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.__ancToastErrors = toastErrors;
const { isHubStateKey } = await import('../entry/src/main/ets/core/StorageOwnership.ts');
globalThis.__ancIsHubKey = isHubStateKey;

const notifCore = await import('../entry/src/main/ets/core/AssistantNotifications.ts');
const countsCore = await import('../entry/src/main/ets/core/CountsView.ts');
const prefsCore = await import('../entry/src/main/ets/core/NotificationSettings.ts');
const { buildQuickCommandGroups } = await import('../entry/src/main/ets/core/QuickCommandPalette.ts');
const { phoneSettingsSearchCatalog } = await import('../entry/src/main/ets/core/PhoneSettingsNavigation.ts');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { AssistantNotificationsStore } = await import('../entry/src/main/ets/models/AssistantNotificationsStore.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { HubProfile, ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubTransport, EndpointConfig, HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport.ets');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

test('AssistantNotifications: parses all 28 record fields, maps all 10 held reasons + generic fallback, and URL-encodes ack path', () => {
  assert.equal(notifCore.assistantNotificationsPath(), '/api/v1/assistant/notifications?limit=150');
  assert.equal(
    notifCore.assistantNotificationAckPath('notif/a b?c#1'),
    '/api/v1/assistant/notifications/notif%2Fa%20b%3Fc%231/ack'
  );
  assert.deepEqual(notifCore.buildNotificationAckPayload('handled'), { state: 'handled' });
  assert.deepEqual(notifCore.buildNotificationAckPayload('unhandled'), { state: 'unhandled' });

  const allReasons = [
    'decision_gate_not_owner_action',
    'decision_gate_quote_unverified',
    'decision_gate_quote_used',
    'ln_p1_held',
    'ln_p2_silent',
    'ln_dedup_12h',
    'attn_fragment_batch',
    'attn_immersive_held',
    'attn_quiet_held',
    'attn_deep_deferred'
  ];
  const seenKeys = new Set();
  for (const code of allReasons) {
    const key = notifCore.heldReasonExplanationKey(true, code);
    assert.ok(key && key !== 'notif_held_generic', `reason ${code} must have dedicated plain-language key`);
    seenKeys.add(key);
  }
  assert.equal(seenKeys.size, 10);
  assert.equal(notifCore.heldReasonExplanationKey(true, 'future_reason_v2'), 'notif_held_generic');
  assert.equal(notifCore.heldReasonExplanationKey(true, ''), 'notif_held_generic');
  assert.equal(notifCore.heldReasonExplanationKey(false, 'ln_p1_held'), '');

  const parsed = notifCore.parseAssistantNotificationsResponse({
    notifications: [
      {
        id: 'n-full',
        kind: 'routine_push',
        source: 'schedule',
        title: 'Nightly report',
        body: 'Everything passed',
        at: '2026-12-03T10:00:00Z',
        machine_id: 'mac-1',
        session_id: 'sess-1',
        conversation_title: 'Main chat',
        todo_id: 'todo-1',
        task_id: 'task-1',
        task_title: 'Daily digest',
        run_id: 'run-1',
        run_status: 'done',
        space: 'release-ops',
        held: true,
        held_reason: 'attn_quiet_held',
        push_id: 'p-1',
        push_level: 'P1',
        delivery_failed: true,
        delivery_outcome: 'refused',
        delivery_reason: 'apns_bad_device_token',
        delivery_followup_sent: true,
        delivery_suppress_wake: false,
        fallback_channel: 'feishu',
        fallback_status: 'sent',
        fallback_reason: 'Delivered to Feishu DM',
        ack: { state: 'handled', at: '2026-12-03T10:05:00Z' }
      }
    ]
  });
  assert.equal(parsed.length, 1);
  assert.equal(parsed[0].ack.state, 'handled');
  assert.equal(parsed[0].delivery_outcome, 'refused');
  assert.equal(parsed[0].fallback_channel, 'feishu');

  const delivery = notifCore.resolveDeliveryBadge(parsed[0]);
  assert.equal(delivery?.labelKey, 'notif_delivery_refused');
  assert.equal(delivery?.tone, 'danger');
  assert.equal(delivery?.detail, 'apns_bad_device_token');

  const fallback = notifCore.resolveFallbackBadge(parsed[0]);
  assert.equal(fallback?.labelKey, 'notif_fallback_sent');
  assert.equal(fallback?.channel, 'feishu');
  assert.equal(fallback?.tone, 'positive');

  assert.deepEqual(notifCore.resolveNotificationDestination(parsed[0]), {
    kind: 'session',
    group: '',
    machineId: 'mac-1',
    sessionId: 'sess-1'
  });
  assert.deepEqual(
    notifCore.resolveNotificationDestination({
      id: 'n-task', kind: 'routine_push', title: 'Task', at: '', task_id: 't1', run_id: 'r1', ack: { state: 'unhandled' }
    }),
    { kind: 'task_run', taskId: 't1', runId: 'r1' }
  );
});

test('AssistantNotifications: 120s dedup merge deduplicates covered intercepts, preserves standalone/also/uncovered ones, and scopes WS invalidation', () => {
  const baseMs = Date.UTC(2026, 11, 3, 12, 0, 0);
  const isoAt = (deltaSec) => new Date(baseMs + deltaSec * 1000).toISOString();

  const merged = notifCore.mergeNotificationsAndIntercepts({
    notifications: [
      {
        id: 'notif-1',
        kind: 'notify_user',
        title: 'Build waiting for approval',
        body: 'Approve deployment to staging environment with updated manifest.',
        at: isoAt(0),
        machine_id: 'mac-1',
        session_id: 'sess-1',
        todo_id: 'todo-1',
        held: true,
        held_reason: 'ln_p1_held',
        ack: { state: 'unhandled' }
      },
      {
        id: 'notif-done',
        kind: 'notify_user',
        title: 'Handled alert',
        at: isoAt(-300),
        ack: { state: 'handled', at: isoAt(-200) }
      }
    ],
    intercepts: [
      // Covered within 120s (at +60s) with truncated body prefix '…' -> deduplicated out
      {
        at: isoAt(60),
        level: 'P1',
        reason: 'ln_p1_held',
        title: 'Other title',
        body: 'Approve deployment to staging…',
        manager: 'assistant',
        machine_id: 'mac-1',
        session_id: 'sess-1',
        todo_id: 'todo-1',
        also: ['Second uncovered batched alert']
      },
      // Outside 120s window (+121s) -> kept even with matching title
      {
        at: isoAt(121),
        level: 'P1',
        reason: 'ln_p1_held',
        title: 'Build waiting for approval',
        manager: 'assistant'
      },
      // Conflicting session_id within 120s -> kept
      {
        at: isoAt(20),
        level: 'P2',
        reason: 'ln_p1_held',
        title: 'Build waiting for approval',
        manager: 'assistant',
        machine_id: 'mac-1',
        session_id: 'sess-other'
      },
      // Different manager -> filtered out
      {
        at: isoAt(10),
        level: 'P1',
        reason: 'ln_p2_silent',
        summary: 'Foreign manager alert',
        manager: 'other-manager'
      }
    ],
    includeIntercepts: true,
    nowMs: baseMs,
    shownManager: 'assistant',
    defaultManager: 'assistant',
    sameDay: () => true
  });

  // Expected rows:
  // 1) '+121s' Build waiting for approval (outside 120s window) -> held push (All only)
  // 2) '+60s' uncovered 'also' entry ('Second uncovered batched alert') -> held push (All only)
  // 3) '+20s' conflicting session_id intercept -> held push (All only)
  // 4) '0s' notif-1 -> unhandled notification record
  // 5) '-300s' notif-done -> handled notification record
  assert.equal(merged.length, 5);
  assert.equal(merged.find((e) => e.timestampMs === baseMs + 60000)?.title, 'Second uncovered batched alert');
  assert.equal(notifCore.filterNotifications(merged, 'all').length, 5);
  assert.equal(notifCore.filterNotifications(merged, 'unhandled').length, 1);
  assert.equal(notifCore.filterNotifications(merged, 'handled').length, 1);

  const withoutIntercepts = notifCore.mergeNotificationsAndIntercepts({
    notifications: [{ id: 'n1', kind: 'notify_user', title: 'Alert', at: isoAt(0), ack: { state: 'unhandled' } }],
    intercepts: [{ at: isoAt(10), level: 'P2', reason: 'ln_p2_silent', summary: 'Hidden', manager: 'assistant' }],
    includeIntercepts: false,
    nowMs: baseMs,
    sameDay: () => true
  });
  assert.equal(withoutIntercepts.length, 1);

  assert.equal(notifCore.assistantNotificationConcernsManager('', 'personal', 'personal'), true);
  assert.equal(notifCore.assistantNotificationConcernsManager('personal', 'personal', 'assistant'), true);
  assert.equal(notifCore.assistantNotificationConcernsManager('other', 'personal', 'personal'), false);
});

test('AssistantNotificationsStore: handles ack optimistic update, failure rollback, WS events, and 404 unsupported hubs', async () => {
  toastErrors.length = 0;
  let calls = [];
  let failAck = false;
  let mode = 200; // 200 ok | 404 unsupported | 501 notif_only_unsupported
  const listeners = new Set();
  const notifState = {
    notifications: [
      { id: 'n1', kind: 'notify_user', title: 'Check plan', at: '2026-12-03T10:00:00Z', ack: { state: 'unhandled' } }
    ],
    ln: true,
    intercepts: [{ at: new Date().toISOString(), level: 'P2', reason: 'ln_p2_silent', summary: 'Held summary', manager: 'personal' }]
  };

  const fakeModel = {
    profile: { id: 'hub-1', manager: 'personal', hubId: 'hub-1' },
    connected: true,
    demo: false,
    rosterDefaultId: 'personal',
    mainMachineId: 'mac-1',
    machines: [{ id: 'mac-1' }],
    todos: [],
    pushGradingEnabled: undefined,
    scope: () => '["hub-1","personal"]',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === '["hub-1","personal"]',
    observeEvents(cb) {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    repo() {
      return {
        call: async (path, method = 'GET', body = {}) => {
          calls.push({ path, method, body });
          if (mode === 404) {
            throw new HttpFailure(404, 'not_found');
          }
          if (path.startsWith('/api/v1/assistant/notifications?')) {
            if (mode === 501) {
              throw new HttpFailure(501, 'unimplemented');
            }
            return { notifications: structuredClone(notifState.notifications) };
          }
          if (path === '/api/v1/push/ln-mode') {
            return { enabled: notifState.ln };
          }
          if (path === '/api/v1/push/intercepts') {
            return { intercepts: structuredClone(notifState.intercepts) };
          }
          if (path.endsWith('/ack') && method === 'POST') {
            if (failAck) throw new Error('network_down');
            notifState.notifications[0].ack = { state: body.state, at: '2026-12-03T10:02:00Z' };
            return { notification: structuredClone(notifState.notifications[0]) };
          }
          return {};
        }
      };
    }
  };

  const store = new AssistantNotificationsStore();
  await store.load(fakeModel);
  assert.equal(store.state, 'ready');
  assert.equal(store.entries.length, 2); // n1 + Held summary intercept
  assert.equal(store.unhandledEntries.length, 1); // n1 only; held pushes are in All only

  // Optimistic ack rollback on failure
  failAck = true;
  const failedOk = await store.toggleAck(fakeModel, 'n1', true);
  assert.equal(failedOk, false);
  assert.equal(store.unhandledEntries.length, 1);
  assert.ok(toastErrors.length >= 1);

  // Successful ack
  failAck = false;
  const ackOk = await store.toggleAck(fakeModel, 'n1', true);
  assert.equal(ackOk, true);
  assert.equal(store.handledEntries.length, 1);
  assert.equal(store.unhandledEntries.length, 0);

  // push_grading=false hides intercepts immediately
  notifState.ln = false;
  for (const cb of listeners) cb(JSON.stringify({ type: 'push_grading', enabled: false }), 'push_grading');
  assert.equal(store.lowDistractionEnabled, false);
  assert.equal(store.entries.length, 1);
  await new Promise((r) => setTimeout(r, 15));

  // assistant_notifications WS event triggers reload
  notifState.notifications.push({ id: 'n2', kind: 'notify_user', title: 'New item', at: '2026-12-03T10:05:00Z', ack: { state: 'unhandled' } });
  for (const cb of listeners) cb(JSON.stringify({ type: 'assistant_notifications', manager: 'personal' }), 'assistant_notifications');
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(store.unhandledEntries.length, 1);

  // Notifications endpoint returns 501 while /ln-mode still enabled -> stays ready with intercepts only
  mode = 501;
  notifState.ln = true;
  await store.load(fakeModel);
  assert.equal(store.state, 'ready');
  assert.equal(store.entries.length, 1);
  assert.equal(store.unhandledEntries.length, 0);

  // Legacy hub returns 404 for both -> unsupported, cleared state, zero error banner
  mode = 404;
  await store.load(fakeModel);
  assert.equal(store.state, 'unsupported');
  assert.equal(store.entries.length, 0);
  assert.equal(store.unhandledEntries.length, 0);
  assert.equal(store.lowDistractionEnabled, false);
  assert.equal(store.errorMessage, '');

  store.dispose();
});

test('AssistantNotificationsStore: preserves concurrent/recent ack across stale GET, refreshes destinations without ln-mode, and loads on hello', async () => {
  toastErrors.length = 0;
  const deferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };

  let getNotifGate = null;
  let ackGate = null;
  let serverAckState = 'unhandled';
  const listeners = new Set();

  const raceModel = {
    profile: { id: 'hub-race', manager: 'personal', hubId: 'hub-race' },
    connected: true,
    demo: false,
    rosterDefaultId: 'personal',
    mainMachineId: '',
    machines: [],
    todos: [],
    pushGradingEnabled: false,
    scope: () => '["hub-race","personal"]',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === '["hub-race","personal"]',
    observeEvents(cb) {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    repo() {
      return {
        call: async (path, method = 'GET', body = {}) => {
          if (path.startsWith('/api/v1/assistant/notifications?')) {
            if (getNotifGate) {
              const gate = getNotifGate;
              getNotifGate = null;
              return gate.promise;
            }
            return {
              notifications: [
                { id: 'n-race', kind: 'notify_user', title: 'Session ping', session_id: 'sess-9', at: '2026-12-03T10:00:00Z', ack: { state: serverAckState } }
              ]
            };
          }
          if (path === '/api/v1/push/ln-mode') {
            return { enabled: false };
          }
          if (path.endsWith('/ack') && method === 'POST') {
            if (ackGate) {
              const gate = ackGate;
              ackGate = null;
              return gate.promise;
            }
            serverAckState = body.state;
            return {
              notification: {
                id: 'n-race', kind: 'notify_user', title: 'Session ping', session_id: 'sess-9', at: '2026-12-03T10:00:00Z',
                ack: { state: serverAckState, at: '2026-12-03T10:01:00Z' }
              }
            };
          }
          return {};
        }
      };
    }
  };

  const store = new AssistantNotificationsStore();
  await store.load(raceModel);
  assert.equal(store.entries.length, 1);
  assert.equal(store.entries[0].destination, null);
  assert.equal(store.unhandledEntries.length, 1);

  // refreshDestinations must recompute session_id-only links even while lowDistractionEnabled === false
  raceModel.machines = [{ id: 'mac-late' }];
  store.refreshDestinations(raceModel);
  assert.deepEqual(store.entries[0].destination, {
    kind: 'session',
    group: '',
    machineId: 'mac-late',
    sessionId: 'sess-9'
  });

  // Case 1: GET leaves server first, toggleAck completes BEFORE stale GET settles -> must NOT revert
  const gate1 = deferred();
  getNotifGate = gate1;
  const staleLoad = store.load(raceModel);
  await Promise.resolve();
  const ackRes = await store.toggleAck(raceModel, 'n-race', true);
  assert.equal(ackRes, true);
  assert.equal(store.unhandledEntries.length, 0);
  gate1.resolve({
    notifications: [
      { id: 'n-race', kind: 'notify_user', title: 'Session ping', session_id: 'sess-9', at: '2026-12-03T10:00:00Z', ack: { state: 'unhandled' } }
    ]
  });
  await staleLoad;
  assert.equal(store.entries[0].isHandled, true);
  assert.equal(store.unhandledEntries.length, 0);

  // Case 2: GET settles while POST /ack is still in-flight (busy), then POST /ack fails -> preserves optimistic then rolls back cleanly
  const gate2 = deferred();
  const ackDeferred = deferred();
  getNotifGate = gate2;
  ackGate = ackDeferred;
  const loadDuringAck = store.load(raceModel);
  await Promise.resolve();
  const unackTask = store.toggleAck(raceModel, 'n-race', false);
  assert.equal(store.entries[0].isHandled, false);
  gate2.resolve({
    notifications: [
      { id: 'n-race', kind: 'notify_user', title: 'Session ping', session_id: 'sess-9', at: '2026-12-03T10:00:00Z', ack: { state: 'handled' } }
    ]
  });
  await loadDuringAck;
  assert.equal(store.entries[0].isHandled, false); // Optimistic override preserved while busy
  ackDeferred.reject(new Error('ack_timeout'));
  assert.equal(await unackTask, false);
  assert.equal(store.entries[0].isHandled, true); // Rolled back cleanly

  // Fresh GET after ack settled picks up server truth normally
  serverAckState = 'unhandled';
  await store.load(raceModel);
  assert.equal(store.entries[0].isHandled, false);
  assert.equal(store.unhandledEntries.length, 1);
  store.dispose();

  // Case 3: 'hello' event arrives BEFORE ClientModel sets `connected = true`
  const helloListeners = new Set();
  const helloModel = {
    profile: { id: 'hub-hello', manager: 'assistant', hubId: 'hub-hello' },
    connected: false,
    demo: false,
    rosterDefaultId: 'assistant',
    mainMachineId: 'mac-1',
    machines: [{ id: 'mac-1' }],
    todos: [],
    pushGradingEnabled: undefined,
    scope: () => '["hub-hello","assistant"]',
    connectionGeneration: () => 2,
    owns: (g, s) => g === 2 && s === '["hub-hello","assistant"]',
    observeEvents(cb) {
      helloListeners.add(cb);
      return () => helloListeners.delete(cb);
    },
    repo() {
      if (!this.connected) throw new Error('offline');
      return {
        call: async (path) => {
          if (path.startsWith('/api/v1/assistant/notifications?')) {
            return {
              notifications: [
                { id: 'n-hello', kind: 'notify_user', title: 'After hello', at: '2026-12-03T10:10:00Z', ack: { state: 'unhandled' } }
              ]
            };
          }
          if (path === '/api/v1/push/ln-mode') return { enabled: false };
          return {};
        }
      };
    }
  };
  const helloStore = new AssistantNotificationsStore();
  helloStore.configure(helloModel);
  assert.equal(helloStore.state, 'idle');
  for (const cb of helloListeners) cb(JSON.stringify({ type: 'hello', hub_id: 'hub-hello', push_grading: false }), 'hello');
  helloModel.connected = true; // Mirrors ClientModel.event() setting connected = true immediately after eventListeners loop
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(helloStore.state, 'ready');
  assert.equal(helloStore.unhandledEntries.length, 1);
  assert.equal(helloStore.entries[0]?.id, 'n-hello');
  helloStore.dispose();
});

test('CountsView: replays spec/fixtures/counts/views.json, enforces 16 KiB limit, epoch/rev ordering, and roster/feature gates', () => {
  // Replay canonical fixture cases from spec/fixtures/counts/views.json
  const fixture = JSON.parse(readFileSync(new URL('../../spec/fixtures/counts/views.json', import.meta.url), 'utf8'));
  const toKeptMap = (items) => {
    const out = {};
    for (const item of items) {
      if (!out[item.hub]) out[item.hub] = {};
      out[item.hub][item.manager] = item.view;
    }
    return out;
  };

  for (const c of fixture.cases) {
    let kept = toKeptMap(c.given.kept);
    if (c.when.event === 'arrived') {
      kept = countsCore.reduceCountsViews(kept, {
        event: 'arrived',
        hub: c.when.hub,
        manager: c.when.manager,
        view: c.when.view
      });
    } else {
      kept = countsCore.reduceCountsViews(kept, c.when);
    }
    const expectedKept = toKeptMap(c.then.kept);
    assert.deepEqual(kept, expectedKept, `fixture case failed: ${c.name}`);
  }

  // Exact 16 KiB (16384 bytes) size boundary
  const baseObj = { epoch: 'ep-size', rev: 1, as_of: 1000, build: '', counts: { agents_needs_you: { n: 0 } } };
  const overhead = countsCore.utf8ByteLength(JSON.stringify(baseObj));
  const exact16384 = { ...baseObj, build: 'x'.repeat(countsCore.COUNTS_VIEW_MAX_BYTES - overhead) };
  assert.equal(countsCore.utf8ByteLength(JSON.stringify(exact16384)), 16384);
  assert.ok(countsCore.parseCountsViewObject(exact16384));

  const over16385 = { ...baseObj, build: 'x'.repeat(countsCore.COUNTS_VIEW_MAX_BYTES - overhead + 1) };
  assert.equal(countsCore.utf8ByteLength(JSON.stringify(over16385)), 16385);
  assert.equal(countsCore.parseCountsViewObject(over16385), undefined);

  const oversizedFrame = JSON.stringify({ type: 'counts', manager: 'assistant', view: over16385 });
  assert.equal(countsCore.parseCountsFrame(oversizedFrame).valid, false);

  const nullFrame = countsCore.parseCountsFrame(JSON.stringify({ type: 'counts', manager: 'assistant', view: null }));
  assert.equal(nullFrame.valid, true);
  assert.equal(nullFrame.view, null);

  // Roster online without counts_view drops view & forces undefined fallback; offline preserves view
  const view = countsCore.parseCountsViewObject({
    epoch: 'e1',
    rev: 2,
    as_of: 1000,
    build: '1.0',
    counts: {
      agents_needs_you: { n: 3 },
      todos_needs_you: { n: 4 },
      persona_cards: { n: 2 }
    }
  });
  let state = countsCore.reduceCountsViews({}, { event: 'arrived', hub: 'hub-1', manager: 'assistant', view });
  assert.equal(
    countsCore.canonicalAgentsNeedsYouCount(state, 'hub-1', ['counts_view'], [{ id: 'assistant', online: false }], 'assistant'),
    3
  );
  assert.equal(
    countsCore.canonicalTodosNeedsYouCount(state, 'hub-1', ['counts_view'], [{ id: 'assistant', online: true, counts_view: true }], 'assistant'),
    4
  );
  assert.equal(
    countsCore.canonicalPersonaCardsCount(state, 'hub-1', ['counts_view'], [{ id: 'assistant', online: true, counts_view: true }], 'assistant'),
    2
  );
  // Online WITHOUT counts_view -> unavailable -> fallback (undefined)
  assert.equal(
    countsCore.canonicalAgentsNeedsYouCount(state, 'hub-1', ['counts_view'], [{ id: 'assistant', online: true, counts_view: false }], 'assistant'),
    undefined
  );
  const reconciled = countsCore.reconcileCountsViewsWithRoster(
    state,
    'hub-1',
    ['counts_view'],
    [{ id: 'assistant', online: true, counts_view: false }]
  );
  assert.deepEqual(reconciled, {});
});

test('ClientModel + HubTransport: advertises counts_view, ingests WS counts/push_grading frames, persists/purges, and updates badges cleanly', async () => {
  const transport = new HubTransport(new EndpointConfig('https://desk.test/', '', 'tok'));
  let connectedPath = '';
  transport.connectSecure = async (reqPath) => {
    connectedPath = reqPath;
    throw new Error('stop_after_capture');
  };
  transport.connectPlain = async (reqPath) => {
    connectedPath = reqPath;
    throw new Error('stop_after_capture');
  };
  await assert.rejects(transport.connect(() => {}), /stop_after_capture/);
  assert.equal(connectedPath, '/api/v1/ws?features=sessions_list,counts_view');

  const model = new ClientModel();
  stopClientTimers(model);
  model.profile = { id: 'hub-live', hubId: 'hub-live', manager: 'assistant' };
  model.connected = true;
  model.managers = [ResourceRow.from({ id: 'assistant', online: true, counts_view: true }, 'manager')];
  assert.ok(model.helloFeaturesList(true).includes('counts_view'));
  assert.ok(model.helloFeaturesList(false).includes('counts_view'));

  // Inject hello with counts_view and push_grading=true
  model.repository = {
    close() {},
    transport: { hello() {}, send() { return true; } },
    hasSessionRevision: () => true,
    mutations: { blocked: () => [] },
    sessions: async () => [],
    call: async () => ({ conversations: [] }),
    machines: async () => [],
    list: async () => [model.managers[0]],
    decisions: async () => [],
    todos: async () => [],
    inbox: async () => []
  };
  model.event(JSON.stringify({ type: 'hello', hub_id: 'hub-live', features: ['counts_view'], push_grading: true }));
  assert.equal(model.pushGradingEnabled, true);

  // Inject counts WS frame
  model.event(JSON.stringify({
    type: 'counts',
    manager: 'assistant',
    view: {
      epoch: 'ep-1',
      rev: 7,
      as_of: 12345,
      build: '1.0.0',
      counts: {
        agents_needs_you: { n: 5 },
        todos_needs_you: { n: 3 },
        persona_cards: { n: 2 }
      },
      totals: { agents_needs_you: 5, todos_needs_you: 3, persona_cards: 2 }
    }
  }));
  assert.equal(model.phoneAgentBadge(() => false), 5);
  assert.equal(model.phoneTodoBadge(), 3);
  assert.equal(model.phonePersonaCardsBadge(), 2);
  assert.equal(model.phoneNeedsYouBadge(() => false), 7);
  assert.ok(model.local.data.has(model.countsViewsKey('hub-live')));

  // Lower rev in same epoch ignored
  model.event(JSON.stringify({
    type: 'counts',
    manager: 'assistant',
    view: { epoch: 'ep-1', rev: 6, as_of: 12340, build: '1.0.0', counts: { agents_needs_you: { n: 99 } } }
  }));
  assert.equal(model.phoneAgentBadge(() => false), 5);

  // view: null keeps persisted count
  model.event(JSON.stringify({ type: 'counts', manager: 'assistant', view: null }));
  assert.equal(model.phoneAgentBadge(() => false), 5);

  // push_grading WS frame updates state
  model.event(JSON.stringify({ type: 'push_grading', enabled: false }));
  assert.equal(model.pushGradingEnabled, false);

  // Online manager without counts_view triggers fallback
  model.managers = [ResourceRow.from({ id: 'assistant', online: true, counts_view: false }, 'manager')];
  model.applyCountsRosterReconcile('hub-live');
  assert.equal(model.phoneAgentBadge(() => false), 0);
  assert.equal(model.phoneTodoBadge(), 0);
  assert.equal(model.phonePersonaCardsBadge(), 0);

  model.connected = false;
  assert.equal(model.phoneNeedsYouBadge(() => false), 0);

  // Detached viewFor() routes applyCountsRosterReconcile through countsAuthority()
  const root = new ClientModel();
  stopClientTimers(root);
  root.profile = new HubProfile('prof-root', 'Root', 'https://root.test');
  root.profile.hubId = 'hub-auth';
  root.profile.manager = 'assistant';
  root.connected = true;
  root.features = ['counts_view'];
  root.managers = [ResourceRow.from({ id: 'assistant', online: true, counts_view: true }, 'manager')];
  root.event(JSON.stringify({
    type: 'counts',
    manager: 'assistant',
    view: {
      epoch: 'ep-auth',
      rev: 1,
      as_of: 2000,
      build: '1.0.0',
      counts: { agents_needs_you: { n: 4 }, todos_needs_you: { n: 2 }, persona_cards: { n: 1 } }
    }
  }));
  assert.equal(root.phoneAgentBadge(() => false), 4);
  assert.ok(root.local.data.has(root.countsViewsKey('hub-auth')));

  const child = new ClientModel();
  stopClientTimers(child);
  child.detached = true;
  child.directoryParent = root;
  child.profile = new HubProfile('prof-root', 'Child', 'https://root.test');
  child.profile.hubId = 'hub-auth';
  child.profile.manager = 'work';
  child.managers = [ResourceRow.from({ id: 'assistant', online: true, counts_view: false }, 'manager')];
  child.applyCountsRosterReconcile('hub-auth');
  assert.equal(root.phoneAgentBadge(() => false), 0);
  assert.equal(root.local.data.has(root.countsViewsKey('hub-auth')), false);

  // Re-seed view under distinct hubId and test forgetProfile() cleanup
  root.managers = [ResourceRow.from({ id: 'assistant', online: true, counts_view: true }, 'manager')];
  root.event(JSON.stringify({
    type: 'counts',
    manager: 'assistant',
    view: {
      epoch: 'ep-auth',
      rev: 2,
      as_of: 2001,
      build: '1.0.0',
      counts: { agents_needs_you: { n: 3 } }
    }
  }));
  assert.ok(root.local.data.has(root.countsViewsKey('hub-auth')));

  // When another profile still shares hub-auth, forgetting prof-root preserves shared hub cache
  const sharedOther = new HubProfile('prof-other', 'Other', 'https://root.test');
  sharedOther.hubId = 'hub-auth';
  sharedOther.manager = 'work';
  root.profiles = [root.profile, sharedOther];
  await root.forgetProfile('prof-root');
  assert.ok(root.local.data.has(root.countsViewsKey('hub-auth')));

  // When no other profile shares hub-auth, forgetProfile() removes distinct hubId counts cache & in-memory counts
  await root.forgetProfile('prof-other');
  assert.equal(root.local.data.has(root.countsViewsKey('hub-auth')), false);
  assert.equal(root.countsViews['hub-auth'], undefined);
});

test('NotificationSettings: isolated partial PUT payloads, roster filtering, FIFO queue, single-edit rollback, and 409 push_registration_required retry', async () => {
  assert.deepEqual(
    prefsCore.filterMutedManagersByRoster(['assistant', 'removed-mgr', 'work', 'assistant'], ['work', 'assistant']),
    ['assistant', 'work']
  );
  assert.deepEqual(prefsCore.buildMuteWhileDesktopPayload(true), { mute_while_desktop: true });
  assert.deepEqual(prefsCore.buildMutedManagersPayload(['work', 'gone'], ['work', 'assistant']), { muted_managers: ['work'] });
  assert.deepEqual(prefsCore.buildQuietHoursPayload({ enabled: true, start: '22:30', end: '07:15', tz: 'Asia/Shanghai' }), {
    quiet: { enabled: true, start: '22:30', end: '07:15', tz: 'Asia/Shanghai' }
  });
  assert.deepEqual(prefsCore.buildCoreNotifyPrefsPayload({ input: false, done: 'always', live_activity: true, lock_details: true }), {
    input: false,
    done: 'always',
    live_activity: true,
    lock_details: true
  });

  // FIFO serialization + failure isolation
  const sent = [];
  const appliedSnapshots = [];
  const deferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };
  const d1 = deferred();
  const d2 = deferred();
  const queue = new prefsCore.NotifyPrefsMutationQueue({
    putPrefs: async (payload) => {
      sent.push(payload);
      if (sent.length === 1) return d1.promise;
      return d2.promise;
    },
    registerDevice: async () => true,
    onApplied: (s) => appliedSnapshots.push(structuredClone(s))
  });
  queue.setLoaded({ input: true, done: 'long', live_activity: true, lock_details: false, mute_while_desktop: false, muted_managers: [] });

  const p1 = queue.enqueueCoreChange({ done: 'always' });
  const p2 = queue.enqueueMuteWhileDesktop(true);
  // Second write does NOT dispatch until first finishes!
  assert.equal(sent.length, 1);
  assert.deepEqual(sent[0], { input: true, done: 'always', live_activity: true, lock_details: false });
  assert.equal(appliedSnapshots.at(-1).mute_while_desktop, true);
  assert.equal(appliedSnapshots.at(-1).done, 'always');

  // Fail first write: rolls back `done` to `'long'`, while still dispatching second isolated write cleanly
  d1.reject(new Error('first_failed'));
  assert.equal(await p1, false);
  await Promise.resolve();
  assert.equal(sent.length, 2);
  assert.deepEqual(sent[1], { mute_while_desktop: true });
  d2.resolve({ input: true, done: 'long', live_activity: true, lock_details: false, mute_while_desktop: true, muted_managers: [] });
  assert.equal(await p2, true);
  assert.equal(appliedSnapshots.at(-1).done, 'long');
  assert.equal(appliedSnapshots.at(-1).mute_while_desktop, true);

  // 409 push_registration_required triggers registerDevice() ONCE and retries once
  let putAttempts = 0;
  let registrations = 0;
  const q409 = new prefsCore.NotifyPrefsMutationQueue({
    putPrefs: async (payload) => {
      putAttempts++;
      if (putAttempts === 1) {
        throw { status: 409, code: 'push_registration_required', message: 'push_registration_required' };
      }
      return { input: true, done: 'long', live_activity: true, lock_details: false, mute_while_desktop: payload.mute_while_desktop === true };
    },
    registerDevice: async () => { registrations++; return true; },
    onApplied: () => {}
  });
  q409.setLoaded({ input: true, done: 'long', live_activity: true, lock_details: false, mute_while_desktop: false });
  assert.equal(await q409.enqueueMuteWhileDesktop(true), true);
  assert.equal(registrations, 1);
  assert.equal(putAttempts, 2);

  // Concurrent muted_managers and quiet field deltas when edit #1 fails must NOT commit failed edit #1
  const mutePayloads = [];
  const md1 = deferred();
  const md2 = deferred();
  const qMuted = new prefsCore.NotifyPrefsMutationQueue({
    putPrefs: async (payload) => {
      mutePayloads.push(structuredClone(payload));
      return mutePayloads.length === 1 ? md1.promise : md2.promise;
    },
    registerDevice: async () => true,
    onApplied: () => {}
  });
  qMuted.setLoaded({
    input: true,
    done: 'long',
    live_activity: true,
    lock_details: false,
    mute_while_desktop: false,
    muted_managers: []
  });
  const mp1 = qMuted.enqueueToggleMutedManager('assistant', true, ['assistant', 'work']);
  const mp2 = qMuted.enqueueToggleMutedManager('work', true, ['assistant', 'work']);
  assert.deepEqual(mutePayloads[0], { muted_managers: ['assistant'] });
  assert.deepEqual(qMuted.getShown().muted_managers, ['assistant', 'work']);
  md1.reject(new Error('mute_1_failed'));
  assert.equal(await mp1, false);
  await Promise.resolve();
  assert.deepEqual(mutePayloads[1], { muted_managers: ['work'] });
  md2.resolve({
    input: true,
    done: 'long',
    live_activity: true,
    lock_details: false,
    mute_while_desktop: false,
    muted_managers: ['work']
  });
  assert.equal(await mp2, true);
  assert.deepEqual(qMuted.getConfirmed().muted_managers, ['work']);

  const quietPayloads = [];
  const qd1 = deferred();
  const qd2 = deferred();
  const qQuiet = new prefsCore.NotifyPrefsMutationQueue({
    putPrefs: async (payload) => {
      quietPayloads.push(structuredClone(payload));
      return quietPayloads.length === 1 ? qd1.promise : qd2.promise;
    },
    registerDevice: async () => true,
    onApplied: () => {}
  });
  qQuiet.setLoaded({
    input: true,
    done: 'long',
    live_activity: true,
    lock_details: false,
    mute_while_desktop: false,
    quiet: { enabled: true, start: '23:00', end: '07:00', tz: 'Asia/Shanghai' }
  });
  const qp1 = qQuiet.enqueueQuietHours({ start: '22:00', tz: 'Asia/Shanghai' });
  const qp2 = qQuiet.enqueueQuietHours({ end: '06:30', tz: 'Asia/Shanghai' });
  assert.deepEqual(quietPayloads[0], { quiet: { enabled: true, start: '22:00', end: '07:00', tz: 'Asia/Shanghai' } });
  assert.deepEqual(qQuiet.getShown().quiet, { enabled: true, start: '22:00', end: '06:30', tz: 'Asia/Shanghai' });
  qd1.reject(new Error('quiet_start_failed'));
  assert.equal(await qp1, false);
  await Promise.resolve();
  // Because qp1 failed, qp2 MUST start from confirmed start='23:00' instead of failed '22:00'
  assert.deepEqual(quietPayloads[1], { quiet: { enabled: true, start: '23:00', end: '06:30', tz: 'Asia/Shanghai' } });
  qd2.resolve({
    input: true,
    done: 'long',
    live_activity: true,
    lock_details: false,
    mute_while_desktop: false,
    quiet: { enabled: true, start: '23:00', end: '06:30', tz: 'Asia/Shanghai' }
  });
  assert.equal(await qp2, true);
  assert.deepEqual(qQuiet.getConfirmed().quiet, { enabled: true, start: '23:00', end: '06:30', tz: 'Asia/Shanghai' });
});

test('DemoRepository: serves /api/v1/assistant/notifications, /ack, /api/v1/devices, and /prefs cleanly offline', async () => {
  const repo = new DemoRepository();
  const initial = notifCore.parseAssistantNotificationsResponse(await repo.call(notifCore.assistantNotificationsPath()));
  assert.ok(initial.length >= 4);

  const ackRes = notifCore.parseNotificationAckResponse(
    await repo.call(notifCore.assistantNotificationAckPath('demo-notif-1'), 'POST', notifCore.buildNotificationAckPayload('handled'))
  );
  assert.equal(ackRes?.ack.state, 'handled');

  const reg = await repo.call(prefsCore.deviceRegisterPath(), 'POST', prefsCore.buildDeviceRegisterPayload('demo-dev-9', 'Harmony Phone', 'en-US'));
  assert.equal(reg.ok, true);

  const prefs = prefsCore.parseNotifyPrefs(await repo.call(prefsCore.devicePrefsPath('demo-dev-9')));
  assert.equal(prefs.input, true);
  assert.equal(prefs.done, 'long');
  assert.equal(prefs.long_turn_seconds, 60);

  const updatedQuiet = prefsCore.parseNotifyPrefs(
    await repo.call(
      prefsCore.devicePrefsPath('demo-dev-9'),
      'PUT',
      prefsCore.buildQuietHoursPayload({ enabled: true, start: '22:00', end: '07:00', tz: 'Asia/Tokyo' })
    )
  );
  assert.equal(updatedQuiet.quiet?.enabled, true);
  assert.equal(updatedQuiet.quiet?.start, '22:00');
  assert.equal(updatedQuiet.input, true); // Isolated PUT keeps existing fields!

  const mutedUpdated = prefsCore.parseNotifyPrefs(
    await repo.call(prefsCore.devicePrefsPath('demo-dev-9'), 'PUT', prefsCore.buildMutedManagersPayload(['demo', 'gone']))
  );
  assert.deepEqual(mutedUpdated.muted_managers, ['demo']);
});

test('Localization, QuickCommandPalette, Settings search, UI wiring, and wire-schema literal isolation remain clean across all 4 locales', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  const placeholderRegex = /\{[a-z_]+\}/g;

  for (const locale of locales) {
    const raw = JSON.parse(readFileSync(new URL(`${locale}/element/assistant_notifications.json`, resRoot), 'utf8'));
    assert.ok(Array.isArray(raw.string), `${locale} assistant_notifications.json missing string[]`);
    const names = raw.string.map((entry) => entry.name);
    assert.equal(new Set(names).size, names.length, `${locale} has duplicate keys in assistant_notifications.json`);
    keySets.push(new Set(names));

    const strJson = JSON.parse(readFileSync(new URL(`${locale}/element/string.json`, resRoot), 'utf8'));
    const existingKeys = new Set(strJson.string.map((e) => e.name));
    for (const entry of raw.string) {
      assert.equal(existingKeys.has(entry.name), false, `${locale} key ${entry.name} collides with string.json`);
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `${locale} ${entry.name} empty`);
    }
  }

  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(Array.from(keySets[i]).sort(), Array.from(keySets[0]).sort(), `${locales[i]} keys differ from base`);
  }

  // Placeholder parity across locales
  const baseMap = new Map(
    JSON.parse(readFileSync(new URL('base/element/assistant_notifications.json', resRoot), 'utf8')).string.map((e) => [e.name, e.value])
  );
  for (const locale of locales.slice(1)) {
    const cur = JSON.parse(readFileSync(new URL(`${locale}/element/assistant_notifications.json`, resRoot), 'utf8')).string;
    for (const entry of cur) {
      const expectedPh = (baseMap.get(entry.name).match(placeholderRegex) || []).sort();
      const actualPh = (entry.value.match(placeholderRegex) || []).sort();
      assert.deepEqual(actualPh, expectedPh, `${locale} placeholder mismatch on ${entry.name}`);
    }
  }

  // QuickCommandPalette opt-in notification action routes to Inbox > History with zero client badge
  const defaultGroups = buildQuickCommandGroups('', [], { showWorkbench: true, showLiveView: true });
  const defaultActionIds = defaultGroups.find((g) => g.category === 'actions').entries.map((e) => e.id);
  assert.equal(defaultActionIds.includes('action:open_notifications'), false);

  const withNotifGroups = buildQuickCommandGroups('', [], {
    showNotifications: true,
    unhandledNotificationCount: 4
  });
  const notifAction = withNotifGroups.find((g) => g.category === 'actions').entries.find((e) => e.id === 'action:open_notifications');
  assert.ok(notifAction);
  assert.equal(notifAction.badge, '');
  assert.equal(notifAction.tone, 'accent');

  assert.ok(phoneSettingsSearchCatalog.includes('assistant_notifications'));

  // UI wiring & schema key guard checks (folded into Inbox > History, zero standalone sheet/sidebar row/badges)
  const indexSrc = readEts('pages/Index.ets');
  assert.doesNotMatch(indexSrc, /notificationsSheetShown/);
  assert.doesNotMatch(indexSrc, /spaceRow\('notifications'\)/);
  assert.doesNotMatch(indexSrc, /shell\.rail\.notifications/);
  assert.match(indexSrc, /openInboxHistory/);
  assert.match(indexSrc, /shell\.menu\.notifications/);
  assert.match(readEts('models/ShellNavigationCommands.ets'), /'action:open_notifications': host\.openInboxHistory\(\)/);

  const inboxSrc = readEts('components/InboxWorkspacePage.ets');
  assert.match(inboxSrc, /AssistantNotificationsPage/);
  assert.match(inboxSrc, /inbox\.tab\.switcher/);

  const settingsSrc = readEts('components/SettingsPage.ets');
  assert.match(settingsSrc, /settings\.notifications\.center/);
  assert.match(settingsSrc, /schedules\.notifications_history/);
  assert.doesNotMatch(settingsSrc, /settings\.notifications\.center\.badge/);
  assert.match(settingsSrc, /NotificationSettingsPanel/);

  const pageSrc = readEts('components/AssistantNotificationsPage.ets');
  assert.doesNotMatch(pageSrc, /#[0-9A-Fa-f]{6,8}\b/);
  assert.doesNotMatch(pageSrc, /JSON\.stringify/);
  assert.doesNotMatch(pageSrc, /\.swipeAction\(/);
  assert.match(pageSrc, /\.bindSheet\(\$\$this\.detailsOpen/);
  assert.match(pageSrc, /history_details_title/);

  const prefsSheetSrc = readEts('components/NotificationSettingsSheet.ets');
  assert.doesNotMatch(prefsSheetSrc, /#[0-9A-Fa-f]{6,8}\b/);
  assert.doesNotMatch(prefsSheetSrc, /JSON\.stringify/);
  assert.doesNotMatch(prefsSheetSrc, /export struct NotificationSettingsSheet/);
  assert.match(prefsSheetSrc, /err\.status === 501/);

  // Guarded schema keys must NEVER appear in .ets files
  for (const rel of ['models/ClientModel.ets', 'pages/Index.ets', 'models/DemoRepository.ets']) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /['"](agents_needs_you|todos_needs_you|persona_cards)['"]/);
  }
});
