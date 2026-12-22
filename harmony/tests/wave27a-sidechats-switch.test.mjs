import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w27a-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.LocalizationKit') return { url: 'w27a-stub:i18n', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'w27a-stub:empty:' + specifier, shortCircuit: true };
    }
    if (specifier === '../design/Strings') return { url: 'w27a-stub:strings', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w27a-stub:haptics', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'w27a-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w27a-stub:localstore', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w27a-stub:mutationstore', shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && ['../platform/CredentialVault', '../platform/ConfidentialVault', '../platform/LocalAiBridge', '../platform/NativePushKit', '../platform/Pairing',
      '../platform/NativeNotifications', '../platform/NativeLiveView', '../platform/DictationPreference',
      '../platform/NativePreview', '../platform/NativeFormSync', './ToastCenter', './SshTunnel',
      './KnowledgeRecording', './DeviceLook', './ConversationTopicsStore', './ChatAttachments',
      './SessionWorkspace', './TranscriptModel', '../core/ContinuationState',
      '../formability/PersonaFormAbility'].includes(specifier)) {
      return { url: 'w27a-stub:clientmock:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w27a-stub:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: v => new URL(v) } };
          export const util = {
            generateRandomUUID: () => "w27a-uuid-" + Math.random().toString(36).slice(2, 10),
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() }
          };
        `
      };
    }
    if (url === 'w27a-stub:i18n') {
      return { format: 'module', shortCircuit: true, source: 'export const i18n = { getSystemLanguage: () => "en-US", System: { setAppPreferredLanguage() {} } };' };
    }
    if (url === 'w27a-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export function tr(k) { return k; } export function trError(k) { return k; } export function loadStrings() {} export const Strings = { refresh() {} };' };
    }
    if (url === 'w27a-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap(){}, selection(){}, impactMedium(){}, success(){}, error(){} };' };
    }
    if (url === 'w27a-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl, hubId, token, pin, managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error {
            constructor(status = 0, code = '', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed'); this.status = status; this.code = code;
              this.resultUnknown = resultUnknown; this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class HubTransport {
            constructor(config) { this.config = config; }
            async request() { return '{}'; }
            async requestBytes() { return { data: new ArrayBuffer(0) }; }
            send() {}
            close() {}
          }
        `
      };
    }
    if (url === 'w27a-stub:localstore') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            data = new Map();
            failOps = false;
            accepts() { return true; }
            revision() { return 0; }
            async open() {}
            async close() {}
            async get(k) { if (this.failOps) throw new Error('store_unavailable'); return this.data.get(k) || ''; }
            async put(k, v) { if (this.failOps) throw new Error('store_unavailable'); this.data.set(k, v); }
            async remove(k) { if (this.failOps) throw new Error('store_unavailable'); this.data.delete(k); }
            allowHub() {}
            async purgeHub() {}
          }
        `
      };
    }
    if (url === 'w27a-stub:mutationstore') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class MutationRecord {
            constructor(path = '', method = 'GET', body = '', operationId = '') { Object.assign(this, { path, method, body, operationId, status: 'pending' }); }
            known() { return true; }
            pending() { return false; }
          }
          export class MutationStore {
            static shared() { return new MutationStore(); }
            record() { return undefined; }
            blocked() { return []; }
            all() { return []; }
            async begin(path, method, body) { return new MutationRecord(path, method, body, 'op-' + Math.random()); }
            async finish() {}
            async purgeAll() {}
          }
        `
      };
    }
    if (url.startsWith('w27a-stub:clientmock:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export class SshTunnel { initialize(){} stop(){} async bind(){} async acquire(){return undefined;} async forget(){} }
          export class KnowledgeRecording { static async forgetProfile(){} }
          export const deviceLook = { current: { accentId: 'blue' }, async forgetHub(){} };
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export const dictationPreference = { choice: 'auto', last: '', load(){}, remember(){} };
          export const conversationTopicsStore = { topicFor() { return ''; }, applyTopic() {}, forgetHub(){}, invalidate(){}, reconnect(){} };
          export const nativeNotifications = { async initialize(){}, async clear(){}, clearAll(){}, update(){}, receive(){}, features(){ return []; } };
          export const nativeLiveView = { async initialize(){}, async receiveFleetEvent(){}, async syncFromModel(){}, async stopNow(){}, setForeground(){}, sync(){}, clear(){} };
          export function clearImagePreviews() {}
          export function reportFormEvent() {}
          export const toastCenter = { error(){}, success(){}, info(){} };
          export class ChatAttachments { static allowHub(){} static async forgetHub(){} }
          export class SessionWorkspace {}
          export class TranscriptModel { async open(){} async latest(){} async older(){} close(){} }
          export function decodeContinuationState() { return undefined; }
          export const WIDGET_PREFS_NAME = 'persona_widget_store';
          export const WIDGET_SNAPSHOT_KEY = 'snapshot';
          export const WIDGET_FORM_IDS_KEY = 'form_ids';
          export const WIDGET_FORM_DIMS_KEY = 'form_dims';
          export class WidgetSnapshot { needsYouCount = 0; workingCount = 0; unreadCount = 0; topTitle = ''; todayTokens = 0; openTodos = 0; updatedAt = 0; demoMode = false; }
          export async function publishWidgetSnapshotToPreferences() {}
          export async function clearWidgetSnapshot() {}
          export function scheduleWidgetSnapshotSync() {}
          export function rememberSelectedWidgetScope() {}
          export function buildWidgetSnapshotFromModel() { return new WidgetSnapshot(); }
        `
      };
    }
    if (url.startsWith('w27a-stub:empty:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export const common = {};
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 }) };
          export const preferences = { getPreferencesSync: () => ({ getSync: (_k, d) => d, putSync() {}, flush() {} }) };
          export const relationalStore = { SecurityLevel: { S2: 2, S3: 3 } };
          export const deviceInfo = { marketName: 'StudioPhone' };
          export default {};
        `
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();

const sideChat = await import('../entry/src/main/ets/core/SideChat.ts');
const sideFold = await import('../entry/src/main/ets/core/SideFold.ts');
const modelSwitchLogic = await import('../entry/src/main/ets/core/AssistantModelSwitchLogic.ts');
const engineSwitch = await import('../entry/src/main/ets/core/EngineSwitch.ts');
const { legacyProduct, legacyContextTag } = await import('../entry/src/main/ets/core/WireCompatibility.ts');
const { ResourceRow, SessionLauncher, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { messageDisplay } = await import('../entry/src/main/ets/models/Compatibility.ets');
const { SessionRelations } = await import('../entry/src/main/ets/models/SessionRelations.ets');
const { SessionComposerModes } = await import('../entry/src/main/ets/models/SessionComposerModes.ets');
const { AssistantModelSwitchController } = await import('../entry/src/main/ets/models/AssistantModelSwitch.ets');
const { EngineStretchesLoader } = await import('../entry/src/main/ets/models/EngineStretches.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { applySideFold, collectSidesForTarget } = await import('../entry/src/main/ets/models/SideSessions.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ChatDraftStore, ChatDraft } = await import('../entry/src/main/ets/models/ChatDraftStore.ets');

test('SideChat gates assistant aside and agent side eligibility accurately and maps errors cleanly', () => {
  const features = [sideChat.ASSISTANT_ASIDE_FEATURE, sideChat.SIDE_CHAT_FEATURE];
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', agent: 'claude' }, features), true);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', agent: 'codex' }, features), true);

  // Unsupported assistant cases
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', archived: true }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', deleted: true }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', starting: true }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', space: 'health' }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', isBackgroundSupervisor: true }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', meeting: true }, features), false);
  for (const badOrigin of ['inbox', 'aside', 'task', 'meeting']) {
    assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', origin: badOrigin }, features), false);
  }
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', guest: true }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', agent: 'gemini' }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', sourceKind: 'runtime', agent: 'claude' }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: true, sessionId: 'c1', viewerRole: 'answer_only' }, features), false);

  // Agent session & subagent gating
  assert.equal(sideChat.canAskOnTheSide({ assistant: false, sessionId: 's1', machineId: 'm1' }, features), true);
  assert.equal(sideChat.canAskOnTheSide({ assistant: false, sessionId: 's1@sub1', machineId: 'm1' }, features), false);
  assert.equal(sideChat.canAskOnTheSide({ assistant: false, sessionId: 's1', machineId: 'm1', isSubagent: true }, features), false);

  // Path & payload builders
  assert.equal(sideChat.sideChatPath({ assistant: true, sessionId: 'c/1', machineId: 'm1' }), '/api/v1/assistant/conversations/c%2F1/aside');
  assert.equal(sideChat.sideChatPath({ assistant: false, sessionId: 's1', machineId: 'm1' }), '/api/v1/sessions/m1/s1/fork');
  const assistantBody = sideChat.buildSideChatPayload(true, ' Check tests ', 'zh-CN', 'op-1', 'mac-1');
  assert.deepEqual(assistantBody, { text: 'Check tests', lang: 'zh-CN', client_msg_id: 'op-1', machine_id: 'mac-1' });
  const agentBody = sideChat.buildSideChatPayload(false, 'Side check', 'en', 'op-2');
  assert.deepEqual(agentBody, { side: true, text: 'Side check', lang: 'en', client_msg_id: 'op-2' });

  // Validation & Error mapping
  assert.equal(sideChat.validateSidePrompt('   ').errorKey, 'side_chat_text_required');
  assert.equal(sideChat.validateSidePrompt('a'.repeat(32001)).errorKey, 'side_chat_text_too_long');
  assert.equal(sideChat.mapSideChatError(409, 'aside_unsupported', '', true), 'side_chat_aside_unsupported');
  assert.equal(sideChat.mapSideChatError(409, 'side_unsupported', '', false), 'side_chat_side_unsupported');
  assert.equal(sideChat.mapSideChatError(403, '', '', true), 'permission_denied');

  // Quote handoff to parent (context JSON, never auto-send)
  const quoteJson = JSON.parse(sideChat.buildSideQuoteContextJson('Side title', 'aside-1', 'mac-1', 'Verified answer', 'Side chat'));
  assert.equal(quoteJson.contexts.length, 1);
  assert.equal(quoteJson.contexts[0].kind, 'quote');
  assert.equal(quoteJson.contexts[0].text, 'Verified answer');
});

test('SideFold folds side sessions, builds SideUnreadLine summaries, separates subagents, and computes split posture', () => {
  const mkSession = (overrides) => ({
    key: 'g|mgr|mac|' + overrides.sessionId,
    group: 'g',
    manager: 'mgr',
    machineId: 'mac',
    sessionId: overrides.sessionId,
    title: overrides.title || overrides.sessionId,
    state: overrides.state || 'idle',
    countedState: overrides.countedState || overrides.state || 'idle',
    status: overrides.status || 'idle',
    assistant: false,
    awaitsReply: false,
    waitsInBackground: false,
    pendingInteractions: 0,
    updatedAtMs: overrides.updatedAtMs || 1000,
    stateSinceMs: 0,
    foldedUnder: overrides.foldedUnder || '',
    foldedUnderMachineId: overrides.foldedUnderMachineId || '',
    foldedAs: overrides.foldedAs || '',
    foldedSide: overrides.foldedSide || '',
    parentAgentId: overrides.parentAgentId || '',
    origin: '',
    originRef: '',
    children: overrides.children,
  });

  const rows = [
    mkSession({ sessionId: 'parent-1', state: 'idle', updatedAtMs: 1000 }),
    mkSession({ sessionId: 'side-a', state: 'unread', foldedUnder: 'parent-1', foldedAs: 'side', title: 'Side A', updatedAtMs: 2000 }),
    mkSession({ sessionId: 'side-b', state: 'unread', foldedUnder: 'parent-1', foldedAs: 'side', title: 'Side B', updatedAtMs: 3000 }),
    mkSession({ sessionId: 'worker-1', state: 'working', foldedUnder: 'parent-1', foldedAs: 'worker', title: 'Worker 1', updatedAtMs: 2500 }),
  ];

  const folded = sideFold.foldSideSessions(rows, new Set(['g']));
  assert.deepEqual(folded.listed.map((r) => r.sessionId), ['parent-1', 'worker-1']);
  const parent = folded.listed[0];
  assert.equal(parent.state, 'unread');
  assert.equal(parent.children?.sides, 2);
  assert.equal(parent.children?.sidesUnread, 2);
  const summary = folded.unreadByParent.get(parent.key);
  assert.ok(summary);
  assert.equal(summary.latestTitle, 'Side B');
  assert.equal(summary.extraCount, 1);
  assert.equal(summary.replacesPreview, true);

  // Working/Needs you precedence + worker under side (`folded_side`)
  const rows2 = [
    mkSession({ sessionId: 'parent-1', state: 'unread', updatedAtMs: 1000 }),
    mkSession({ sessionId: 'side-child-worker', state: 'needs_you', foldedUnder: 'parent-1', foldedAs: 'worker', foldedSide: 'side-a', updatedAtMs: 4000 }),
    mkSession({ sessionId: 'side-a', state: 'working', foldedUnder: 'parent-1', foldedAs: 'side', title: 'Side A', updatedAtMs: 2000 }),
  ];
  const folded2 = sideFold.foldSideSessions(rows2, new Set(['g']));
  assert.equal(folded2.listed[0].state, 'needs_you');
  assert.equal(folded2.rollupsByParent.get('g|mgr|mac|parent-1').needsYou, 1);
  assert.equal(folded2.unreadClearedBySeen ? 0 : sideFold.unreadClearedBySeen(rows, [mkSession({ sessionId: 'parent-1', state: 'idle' })], new Set(['g'])), 1);

  // Paged row fallback without held side children
  const pagedParent = mkSession({
    sessionId: 'paged-1',
    state: 'idle',
    children: { total: 2, working: 0, needsYou: 0, workers: 0, sides: 2, sidesWorking: 0, sidesNeedsYou: 0, sidesUnread: 2 },
  });
  const pagedFolded = sideFold.foldSideSessions([pagedParent], new Set(['g']));
  assert.equal(pagedFolded.listed[0].state, 'unread');
  const pagedUnread = pagedFolded.unreadByParent.get(pagedParent.key);
  assert.equal(pagedUnread.latestKey, '');
  assert.equal(pagedUnread.count, 2);
  assert.equal(pagedUnread.replacesPreview, true);

  // SessionRelations separates folded side sessions from subagents when sessions_side_fold active
  const rParent = ResourceRow.from({ id: 'p1', session_id: 'p1', machine_id: 'mac', title: 'Parent' }, 'session');
  rParent.group = 'g';
  const rSide = ResourceRow.from({ id: 's1', session_id: 's1', machine_id: 'mac', title: 'Side', parent_agent_id: 'p1', folded_under: 'p1', folded_as: 'side' }, 'session');
  rSide.group = 'g';
  const rSub = ResourceRow.from({ id: 'sub1', session_id: 'sub1', machine_id: 'mac', title: 'Subtask', parent_session_id: 'p1' }, 'session');
  rSub.group = 'g';
  const relsWithFold = new SessionRelations([rParent, rSide, rSub], [], undefined, new Set(['g']));
  assert.deepEqual(relsWithFold.children(rParent).map((c) => c.id), ['sub1']);

  // Foldable split pane gating
  assert.equal(sideFold.shouldUseSideSplitPane('straight', 390), false);
  assert.equal(sideFold.shouldUseSideSplitPane('dual_unfolded', 780), true);
  assert.equal(sideFold.shouldUseSideSplitPane('trifold_unfolded', 1020), true);
});

test('AssistantModelSwitchLogic and controller handle /model, /switch, segments, 409 codes, and idempotent polling', async () => {
  assert.equal(modelSwitchLogic.defaultRuleForConversation(true, false, false, 'user'), 'main');
  assert.equal(modelSwitchLogic.defaultRuleForConversation(false, true, false, 'user'), 'supervise');
  assert.equal(modelSwitchLogic.defaultRuleForConversation(false, false, false, 'user'), 'own');
  assert.equal(modelSwitchLogic.otherEngineName('antigravity'), 'Antigravity CLI');
  assert.equal(modelSwitchLogic.isOtherEngine('claude', 'codex'), true);
  assert.equal(modelSwitchLogic.isOtherEngine('claudecode', 'claude'), false);

  // Strict DisallowUnknownFields check
  const strictReq = modelSwitchLogic.buildStrictSwitchRequest({
    operationId: 'op-123',
    expectedEpoch: 3,
    sourceMachineId: 'mac-a',
    machineId: 'mac-b',
    launcher: 'codex',
    model: 'gpt-5.3-codex',
    effort: 'high',
    allowOfflineSource: true,
  });
  const allowed = new Set(['operation_id', 'expected_epoch', 'source_machine_id', 'machine_id', 'launcher', 'runtime', 'channel', 'model', 'effort', 'permission_mode', 'config_dir', 'allow_offline_source']);
  for (const key of Object.keys(strictReq)) assert.ok(allowed.has(key), 'unexpected switch field ' + key);
  assert.equal(strictReq.expected_epoch, 3);

  // Controller full round-trip + uncertain idempotent retry
  const calls = [];
  let switchPhaseStep = 0;
  let forceInDoubtOnce = true;
  const mockRepo = {
    async call(path, method = 'GET', body = {}) {
      calls.push({ path, method, body });
      if (path.startsWith('/api/v1/machines/m1/launchers?')) {
        return {
          launchers: [
            { name: 'claude', display_name: 'Claude Code', agent: 'claude', assistant: true, supervision_policy: true },
            { name: 'codex', display_name: 'Codex', agent: 'codex', assistant: true, supervision_policy: true },
          ],
          default: { provider: 'claude', model: 'claude-sonnet-4-6', effort: 'medium' },
        };
      }
      if (path.includes('/launchers/') && path.endsWith('/models?purpose=assistant')) {
        return { models: [{ id: 'default', name: 'Default', resolved: 'claude-sonnet-4-6', default: true }, { id: 'claude-opus-4-6', name: 'Opus 4.6' }] };
      }
      if (path === '/api/v1/assistant/segments' && method === 'GET') {
        return { enabled: true, feature: 'assistant_segments', routing: true };
      }
      if (path.startsWith('/api/v1/assistant/conversations/conv-1/segments')) {
        return { enabled: true, epoch: 4, supervision_required: false, blocked_input: null, direction_clear: true };
      }
      if (path === '/api/v1/assistant/conversations/conv-1/model' && method === 'PUT') {
        return { ok: true, model_pick: body };
      }
      if (path === '/api/v1/assistant/conversations/conv-1/model' && method === 'DELETE') {
        return { ok: true };
      }
      if (path === '/api/v1/assistant/conversations/conv-1/switch' && method === 'POST') {
        if (forceInDoubtOnce) {
          forceInDoubtOnce = false;
          return { operation_id: body.operation_id, phase: 'in_doubt', epoch: 4 };
        }
        return { operation_id: body.operation_id, phase: 'preparing', epoch: 4 };
      }
      if (path.startsWith('/api/v1/assistant/conversations/conv-1/switch/') && method === 'GET') {
        switchPhaseStep++;
        return { operation_id: 'op', phase: switchPhaseStep >= 2 ? 'active' : 'preparing', expected_epoch: 4, error: '' };
      }
      return { ok: true };
    }
  };
  const convRow = ResourceRow.from({ id: 'conv-1', session_id: 'conv-1', machine_id: 'm1', title: 'Main', main: true, assistant: true, launcher: 'claude', model: 'claude-sonnet-4-6', capabilities: { read: true, send: true } }, 'conversation');
  convRow.session = 'conv-1';
  convRow.manager = 'mgr';
  convRow.group = 'hub';
  const mockClient = {
    connected: true, demo: false, viewerRole: 'full', features: ['assistant_model_pick', 'assistant_segments'],
    profile: { id: 'hub', manager: 'mgr' }, mainId: 'conv-1', mainMachineId: 'm1', sidebarConfig: '{}',
    selected: convRow, conversations: [convRow], sessions: [], decision: undefined,
    scope: () => 'hub/mgr', connectionGeneration: () => 1, target: () => 't', canCompose: () => true, operationBlocked: () => false,
    refresh: async () => {}, loadChat: async () => {}, repo: () => mockRepo,
  };

  const ctrl = new AssistantModelSwitchController();
  await ctrl.load(mockClient, convRow, false);
  assert.equal(ctrl.launchers.length, 2);
  assert.equal(ctrl.segmentsEnabled, true);
  assert.equal(ctrl.segmentEpoch, 4);

  const pickedOk = await ctrl.putModelPick(mockClient, convRow, 'claude', 'claude-opus-4-6');
  assert.equal(pickedOk, true);
  assert.equal(ctrl.effectiveSetup.source, 'pick');
  assert.equal(await ctrl.clearPick(mockClient, convRow), true);
  assert.equal(ctrl.effectiveSetup.picked, false);

  // Switch triggers in_doubt first, preserves operation_id on retry, then polls preparing -> active
  await ctrl.chooseModelOrStageSwitch(mockClient, convRow, 'codex', 'gpt-5.3-codex');
  assert.equal(ctrl.confirmSwitchOpen, true);
  const firstSwitchOk = await ctrl.submitSwitch(mockClient, convRow, false);
  assert.equal(firstSwitchOk, false);
  assert.equal(ctrl.switchUncertain, true);
  const switchCalls = calls.filter((c) => c.path.endsWith('/switch'));
  const firstOpId = switchCalls[0].body.operation_id;

  const retrySwitchOk = await ctrl.submitSwitch(mockClient, convRow, true);
  assert.equal(retrySwitchOk, true);
  assert.equal(ctrl.switchUncertain, false);
  const retryCalls = calls.filter((c) => c.path.endsWith('/switch'));
  assert.equal(retryCalls[1].body.operation_id, firstOpId);
  assert.equal(retryCalls[1].body.expected_epoch, 4);

  // Verify SessionComposerModes no longer blocks assistant conversations!
  const modes = new SessionComposerModes();
  assert.equal(modes.visible(mockClient), true);
  assert.equal(modes.usesAssistantPicker(mockClient), true);
  ctrl.dispose();
});

test('AssistantModelSwitch copies launcher driver descriptors and passes session/target descriptors to engine comparison', async () => {
  const mockRepo = {
    async call(path) {
      if (path.startsWith('/api/v1/machines/m1/launchers?')) {
        return {
          launchers: [
            { name: 'claude', display_name: 'Claude Code', agent: 'claude', source: 'builtin' },
            {
              name: 'codex-custom-wrap', display_name: 'Codex Wrapper', agent: 'codex-custom-wrap',
              source: 'zshrc',
              driver: { family: 'codex', display_name: 'Codex', aliases: ['codex-custom-wrap'] }
            },
            {
              name: 'acme-bot', display_name: 'Acme Bot Launcher', agent: 'acme/bot', source: 'zshrc',
              driver: { family: 'acme/bot', ext_id: 'acme', display_name: 'Acme Bot' }
            }
          ],
          default: { provider: 'claude', model: 'claude-sonnet-4-6' }
        };
      }
      if (path.includes('/models?')) return { models: [] };
      if (path.includes('/segments')) return { enabled: false, epoch: 1 };
      return {};
    }
  };
  const convRow = ResourceRow.from({
    id: 'conv-d', session_id: 'conv-d', machine_id: 'm1', title: 'D', main: true, assistant: true,
    launcher: 'claude', agent: 'claude', capabilities: { read: true, send: true }
  }, 'conversation');
  const mockClient = {
    connected: true, demo: false, viewerRole: 'full', features: [],
    profile: { id: 'hub', manager: 'mgr' }, mainId: 'conv-d', mainMachineId: 'm1', sidebarConfig: '{}',
    selected: convRow, conversations: [convRow], sessions: [], decision: undefined,
    scope: () => 'hub/mgr', connectionGeneration: () => 1, target: () => 't',
    canCompose: () => true, operationBlocked: () => false,
    refresh: async () => {}, loadChat: async () => {}, repo: () => mockRepo
  };

  const ctrl = new AssistantModelSwitchController();
  await ctrl.load(mockClient, convRow, false);

  // parseLauncherOption must copy raw.driver through the catalog parser.
  const wrapper = ctrl.launchers.find((l) => l.name === 'codex-custom-wrap');
  const acme = ctrl.launchers.find((l) => l.name === 'acme-bot');
  assert.ok(wrapper, 'wrapper launcher parsed');
  assert.ok(acme, 'acme launcher parsed');
  assert.equal(wrapper.driver?.family, 'codex');
  // Unknown families collapse to the unknown enum, but presentation/ext fields survive.
  assert.equal(acme.driver?.ext_id, 'acme');
  assert.equal(acme.driver?.display_name, 'Acme Bot');

  // otherEngineDisplay must use the target descriptor title, not the raw agent.
  assert.equal(ctrl.otherEngineDisplay(acme), 'Acme Bot');
  assert.equal(ctrl.otherEngineDisplay(wrapper), 'Codex');

  // A plain Claude session vs the descriptor-codex wrapper is a different engine;
  // without the target descriptor the wrapper id would not resolve and the guard
  // would (wrongly) report "not other engine".
  assert.equal(ctrl.isOtherEngineLauncher(convRow, wrapper), true);
  assert.equal(ctrl.isOtherEngineLauncher(convRow, acme), true);
  assert.equal(ctrl.isOtherEngineLauncher(convRow, ctrl.launchers.find((l) => l.name === 'claude')), false);

  // Session descriptor is passed too: a wrapper session whose raw id is unknown
  // resolves to its declared codex family and matches the codex target.
  const wrapperSession = ResourceRow.from({
    id: 'conv-w', session_id: 'conv-w', machine_id: 'm1', title: 'W',
    launcher: 'codex-custom-wrap', agent: 'codex-custom-wrap',
    driver: { family: 'codex', display_name: 'Codex' },
    capabilities: { read: true, send: true }
  }, 'conversation');
  assert.equal(ctrl.isOtherEngineLauncher(wrapperSession, wrapper), false);
  ctrl.dispose();
});

test('EngineSwitch parses handoffs, splits A->B->A stretches, marks ModelChangeDivider, and EngineStretchesLoader loads legs', async () => {
  const rowA = {
    group: 'g', manager: 'mgr', machine: 'm1', sessionId: 's-new',
    engineHistory: [
      { sessionId: 's-old', agent: 'claude', until: '2026-12-01T10:00:00Z' },
      { sessionId: 's-new', agent: 'codex', until: '2026-12-01T11:00:00Z' },
    ],
  };
  const hidden = engineSwitch.historicalEngineSessionKeys([rowA]);
  assert.equal(hidden.has(engineSwitch.engineSessionKey('m1', 's-old', 'g', 'mgr')), true);
  assert.equal(engineSwitch.engineSwitchHome([rowA], 'm1', 's-old')?.sessionId, 's-new');

  // Engine switch XML parsing & Compatibility.messageDisplay
  const handoffMsg = '<persona-context kind="engine-switch" from="codex" to="claude" model="claude-opus-4-6" resumed="1">\nHandoff body\n</persona-context>\n\nContinue task.';
  const parsed = engineSwitch.parseEngineSwitchText(handoffMsg);
  assert.ok(parsed.engineSwitch);
  assert.equal(parsed.engineSwitch.from, 'codex');
  assert.equal(parsed.engineSwitch.to, 'claude');
  assert.equal(parsed.engineSwitch.resumed, true);
  assert.equal(parsed.remainingText, 'Continue task.');

  const display = messageDisplay(handoffMsg);
  assert.equal(display.text, 'Continue task.');
  assert.equal(display.sources, '');
  assert.equal(display.engineSwitch?.model, 'claude-opus-4-6');

  // Guard: pasted equal-engine or unknown-engine block stays ordinary context
  const bogus = messageDisplay('<persona-context kind="engine-switch" from="claude" to="claude" title="Fake">txt</persona-context>\nhello');
  assert.equal(bogus.engineSwitch, undefined);
  assert.equal(bogus.sources, 'Fake');

  // A -> B -> A live stretch slicing
  const itemsABA = [
    { id: '1', role: 'user', kind: 'text', text: 'first A', seq: 1, ts: '2026-12-01T09:00:00Z' },
    { id: '2', role: 'user', kind: 'text', text: 'resumed A', seq: 2, ts: '2026-12-01T11:05:00Z' },
  ];
  const liveOnly = engineSwitch.liveStretch(itemsABA, [{ sessionId: 's-new', agent: 'claude', until: '2026-12-01T11:00:00Z' }], 's-new');
  assert.deepEqual(liveOnly.map((i) => i.id), ['2']);

  // Model change divider across claude / codex / agy, ignoring <synthetic> & canonical aliases
  const lines = [
    { id: 'u1', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a1', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-6-20260101', replySeq: 2 },
    { id: 'u2', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a2', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'claude-opus-4-6', replySeq: 4 },
    { id: 'u3', role: 'user', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '', replySeq: 0 },
    { id: 'a_syn', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: '<synthetic>', replySeq: 5 },
    { id: 'a3', role: 'assistant', startsExchange: false, inFoldedRound: false, isSupervisionOrRecap: false, isUserNoticeOrImages: false, replyModel: 'gpt-5.3-codex', replySeq: 6 },
  ];
  const marks = engineSwitch.markModelChanges(lines);
  assert.equal(marks.length, 1);
  assert.equal(marks[0].lineIndex, 4);
  assert.equal(marks[0].fromLabel, 'Opus 4.6');
  assert.equal(marks[0].toLabel, 'GPT-5.3 Codex');

  // EngineStretchesLoader fetches prior leg
  const loader = new EngineStretchesLoader();
  const sRow = ResourceRow.from({
    id: 's-curr', session_id: 's-curr', machine_id: 'm1',
    engine_history: [{ session_id: 's-prior', agent: 'codex', until: '2026-12-01T10:00:00Z' }],
  }, 'session');
  loader.sync({
    scope: () => 'g/m', connectionGeneration: () => 1,
    repo: () => ({
      async call(path) {
        if (path.includes('s-prior')) {
          return { items: [{ id: 'p1', seq: 1, role: 'user', kind: 'text', text: 'prior q', ts: '2026-12-01T09:00:00Z' }], has_more: false };
        }
        return { items: [], has_more: false };
      }
    }),
  }, sRow);
  await new Promise((r) => setTimeout(r, 20));
  const projected = loader.project('s-curr', [], (items, _r, hist) => items.map((it) => ({ id: it.id, role: it.role, text: it.text, historical: hist })));
  assert.equal(projected.messages.length, 1);
  assert.equal(projected.messages[0].historical, true);
  assert.equal(projected.messages[0].text, 'prior q');
});

test('DemoRepository supports all Track 27A routes while keeping initial roster.sessions.length === 3', async () => {
  const repo = new DemoRepository();
  const roster = repo.roster();
  assert.equal(roster.sessions.length, 3);
  for (const feat of ['assistant_aside', 'session_side', 'sessions_side_fold', 'assistant_model_pick', 'launcher_switch', 'engine_switch']) {
    assert.ok(roster.features.includes(feat), 'missing demo feature ' + feat);
  }

  // Engine history fixture on demo-agent-notes
  const notesItems = repo.historyItems(roster.sessions.find((s) => s.id === 'demo-agent-notes'));
  assert.ok(messageDisplay(notesItems[0].text).engineSwitch);

  // Assistant aside creation + 409 unsupported checks
  const aside = await repo.call('/api/v1/assistant/conversations/demo-main/aside', 'POST', { text: 'Quick check' });
  assert.ok(aside.session_id.startsWith('demo-aside-'));
  await assert.rejects(
    repo.call('/api/v1/assistant/conversations/demo-auto-summary/aside', 'POST', { text: 'task origin blocked' }),
    { status: 409, code: 'aside_unsupported' }
  );

  // Agent fork { side: true }
  const side = await repo.call('/api/v1/sessions/demo-mac/demo-agent-review/fork', 'POST', { side: true, text: 'Side question' });
  assert.ok(side.session_id.startsWith('demo-side-'));

  // Launchers + models + model pick + segments + strict switch + polling
  const launchers = await repo.call('/api/v1/machines/demo-mac/launchers?purpose=assistant.supervise');
  assert.equal(launchers.launchers.some((l) => l.name === 'agy'), false);
  const putPick = await repo.call('/api/v1/assistant/conversations/demo-recent-review/model', 'PUT', { launcher: 'claude', model: 'claude-opus-4-6' });
  assert.equal(putPick.ok, true);
  await assert.rejects(
    repo.call('/api/v1/assistant/conversations/demo-recent-review/switch', 'POST', {
      operation_id: 'bad-sw', expected_epoch: 1, source_machine_id: 'demo-mac', machine_id: 'demo-mac', launcher: 'codex', extra_bogus: true
    }),
    { status: 400 }
  );
  const sw = await repo.call('/api/v1/assistant/conversations/demo-recent-review/switch', 'POST', {
    operation_id: 'op-demo-sw-1', expected_epoch: 1, source_machine_id: 'demo-mac', machine_id: 'demo-mac', launcher: 'codex', model: 'gpt-5.3-codex'
  });
  assert.equal(sw.phase, 'preparing');
  const polled = await repo.call('/api/v1/assistant/conversations/demo-recent-review/switch/op-demo-sw-1?machine_id=demo-mac');
  assert.equal(polled.phase, 'active');

  // Agent modes launcher staging + messages apply_switch
  const staged = await repo.call('/api/v1/sessions/demo-mac/demo-agent-review/modes', 'POST', { launcher: 'codex', model: 'gpt-5.3-codex' });
  assert.equal(staged.pending_switch.launcher, 'codex');
  await repo.call('/api/v1/sessions/demo-mac/demo-agent-review/messages', 'POST', { text: 'Proceed on Codex', client_msg_id: 'msg-sw-1', apply_switch: true });
  const updatedReview = (await repo.sessions()).find((s) => s.id === 'demo-agent-review');
  assert.equal(updatedReview.data().launcher, 'codex');
  assert.ok(Wire.rows(updatedReview.data(), 'engine_history').length >= 1);
});

test('Track 27A resources match across 4 locales and ArkTS UI files satisfy hygiene guardrails', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = {};
  for (const loc of locales) {
    const raw = readFileSync(new URL(`../entry/src/main/resources/${loc}/element/sidechats_engine_switch.json`, import.meta.url), 'utf8');
    const parsed = JSON.parse(raw);
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 60);
    const seen = new Set();
    const m = {};
    for (const entry of parsed.string) {
      assert.ok(entry.name && typeof entry.value === 'string' && entry.value.trim().length > 0, `${loc}:${entry.name}`);
      assert.equal(seen.has(entry.name), false, `duplicate key ${entry.name} in ${loc}`);
      seen.add(entry.name);
      m[entry.name] = entry.value;
    }
    maps[loc] = m;
  }
  const baseKeys = Object.keys(maps.base).sort();
  for (const loc of locales.slice(1)) {
    assert.deepEqual(Object.keys(maps[loc]).sort(), baseKeys, `key mismatch in ${loc}`);
    for (const k of baseKeys) {
      const basePlaceholders = (maps.base[k].match(/\{[a-zA-Z0-9_]+\}/g) || []).sort();
      const locPlaceholders = (maps[loc][k].match(/\{[a-zA-Z0-9_]+\}/g) || []).sort();
      assert.deepEqual(locPlaceholders, basePlaceholders, `placeholder mismatch for ${k} in ${loc}`);
    }
  }

  // Zero hardcoded hex literals across all new/updated Wave 27A components
  for (const rel of ['SideSessionsViews.ets', 'AssistantModelSheet.ets', 'ModelChangeDivider.ets', 'SessionComposerModeChip.ets', 'SessionLinks.ets']) {
    const src = readFileSync(new URL(`../entry/src/main/ets/components/${rel}`, import.meta.url), 'utf8');
    assert.equal(/#[0-9a-fA-F]{3,8}\b/.test(src), false, `hardcoded hex color in ${rel}`);
  }
  // ClientModel advertises all 6 feature flags and NativeNotifications uses helloFeaturesList
  const connectionSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientConnectionController.ets', import.meta.url), 'utf8');
  for (const flag of ['assistant_aside', 'session_side', 'sessions_side_fold', 'assistant_model_pick', 'launcher_switch', 'engine_switch']) {
    assert.ok(connectionSrc.includes(`'${flag}'`), `Connection missing flag ${flag}`);
  }
  const notifSrc = readFileSync(new URL('../entry/src/main/ets/platform/NativeNotifications.ets', import.meta.url), 'utf8');
  assert.ok(notifSrc.includes('model.helloFeaturesList(enabled)'));

  // No `any` or `unknown` types in new Track 27A TS/ArkTS files
  const newFiles = [
    '../entry/src/main/ets/core/SideChat.ts',
    '../entry/src/main/ets/core/SideFold.ts',
    '../entry/src/main/ets/core/AssistantModelSwitchLogic.ts',
    '../entry/src/main/ets/core/EngineSwitch.ts',
    '../entry/src/main/ets/models/SideSessions.ets',
    '../entry/src/main/ets/models/AssistantModelSwitch.ets',
    '../entry/src/main/ets/models/EngineStretches.ets',
    '../entry/src/main/ets/components/SideSessionsViews.ets',
    '../entry/src/main/ets/components/AssistantModelSheet.ets',
    '../entry/src/main/ets/components/ModelChangeDivider.ets',
  ];
  for (const f of newFiles) {
    const content = readFileSync(new URL(f, import.meta.url), 'utf8');
    assert.equal(/:\s*(?:any|unknown)\b/.test(content), false, `disallowed any/unknown type in ${f}`);
  }

  // UI wiring assertions
  const convSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const transcriptSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationTranscriptList.ets', import.meta.url), 'utf8');
  assert.ok(transcriptSrc.includes('ModelChangeDivider('));
  assert.ok(convSrc.includes('EngineSwitchDivider('));
  assert.ok(convSrc.includes('AskOnSideSheetContent('));
  assert.ok(convSrc.includes('SideSessionsSheet('));
  assert.ok(convSrc.includes('SideSessionPage('));
  assert.ok(convSrc.includes('AssistantModelSheet('));
  // The "/" list lives in core/SlashCommands.ts; the composer draws it (tests/slash-commands.test.mjs).
  const slashSrc = readFileSync(new URL('../entry/src/main/ets/core/SlashCommands.ts', import.meta.url), 'utf8');
  assert.ok(slashSrc.includes("name: '/model'") && slashSrc.includes("name: '/switch'"));
  assert.ok(readFileSync(new URL('../entry/src/main/ets/models/ConversationDecisionDockModel.ets', import.meta.url), 'utf8').includes('slashMatches(this.slashContext(), this.model.draft)'));
  assert.ok(convSrc.includes('enableOutsideInteractive: true'));

  // Zero chained .bindSheet() modifiers on any single node across Conversation / SideSessionsViews / AssistantModelSheet
  for (const rel of ['Conversation.ets', 'ConversationTranscriptList.ets', 'SideSessionsViews.ets', 'AssistantModelSheet.ets']) {
    const src = readFileSync(new URL(`../entry/src/main/ets/components/${rel}`, import.meta.url), 'utf8');
    // Find each .bindSheet(...) call and confirm the immediately following modifier is not another .bindSheet(
    let idx = src.indexOf('.bindSheet(');
    while (idx >= 0) {
      let depth = 0;
      let cursor = idx + '.bindSheet'.length;
      while (cursor < src.length) {
        const ch = src[cursor];
        if (ch === '(') depth += 1;
        else if (ch === ')') {
          depth -= 1;
          if (depth === 0) { cursor += 1; break; }
        }
        cursor += 1;
      }
      const after = src.slice(cursor, cursor + 80);
      assert.equal(/^\s*\.bindSheet\(/.test(after), false, `chained .bindSheet() detected in ${rel} near offset ${idx}`);
      idx = src.indexOf('.bindSheet(', cursor);
    }
  }

  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  assert.ok(indexSrc.includes('chat.actions.ask_side'));
  assert.ok(indexSrc.includes('openUnreadSideSession'));
  assert.ok(indexSrc.includes('chat.actions.assistant_model'));
});

test('ClientModel.quoteSideReplyToParent quotes into live parent or cold stored draft without auto-sending', async () => {
  const model = new ClientModel();
  try {
    model.useDemo();
    let sendCalls = 0;
    model.send = async () => { sendCalls += 1; return true; };

    const parentRow = ResourceRow.from({ id: 'demo-main', session_id: 'demo-main', machine_id: 'demo-mac', title: 'Main conversation', assistant: true }, 'conversation');
    const sideRow = ResourceRow.from({ id: 'demo-aside-1', session_id: 'demo-aside-1', machine_id: 'demo-mac', title: 'Quick check', assistant: true, origin: 'aside', folded_under: 'demo-main' }, 'conversation');

    // 1. Live parent viewer selected: appends quote context, preserves existing draft, persists, never auto-sends
    model.selected = parentRow;
    model.draft = 'Keep existing parent text';
    model.sourceContext = '';
    model.draftLoading = false;
    const okLive = await model.quoteSideReplyToParent(parentRow, sideRow, 'Side answer line 1');
    assert.equal(okLive, true);
    assert.equal(sendCalls, 0);
    assert.equal(model.draft, 'Keep existing parent text');
    const liveContexts = JSON.parse(model.sourceContext).contexts;
    assert.equal(liveContexts.length, 1);
    assert.equal(liveContexts[0].kind, 'quote');
    assert.equal(liveContexts[0].text, 'Side answer line 1');
    assert.equal(liveContexts[0].msg, 'demo-aside-1');

    // 2. Cold parent (viewer currently on sideRow): appends quote into ChatDraftStore without mutating sideRow's sourceContext
    const store = new ChatDraftStore(model.local);
    const parentTarget = model.target(parentRow);
    const seedDraft = new ChatDraft();
    seedDraft.text = 'Cold parent draft';
    seedDraft.context = '';
    seedDraft.revision = 'rev-seed';
    await store.save(parentTarget, seedDraft);

    model.selected = sideRow;
    model.sourceContext = '';
    const okCold = await model.quoteSideReplyToParent(parentRow, sideRow, 'Cold quoted answer');
    assert.equal(okCold, true);
    assert.equal(sendCalls, 0);
    assert.equal(model.sourceContext, '', 'side session sourceContext must stay untouched when quoting cold parent');
    const savedCold = await store.read(parentTarget);
    assert.equal(savedCold.text, 'Cold parent draft');
    const coldContexts = JSON.parse(savedCold.context).contexts;
    assert.equal(coldContexts.length, 1);
    assert.equal(coldContexts[0].text, 'Cold quoted answer');

    // 3. Storage failure on cold parent returns false and never corrupts unrelated active viewer
    model.local.failOps = true;
    const okFailed = await model.quoteSideReplyToParent(parentRow, sideRow, 'Should not leak');
    assert.equal(okFailed, false);
    assert.equal(model.error, 'cache_unavailable');
    assert.equal(model.sourceContext, '');
    assert.equal(sendCalls, 0);

    // 4. Live parent persistDraft failure rolls back sourceContext & draftRevision and sets cache_unavailable
    model.selected = parentRow;
    model.sourceContext = '';
    model.draftRevision = 'rev-before-fail';
    model.error = '';
    const okLivePersistFail = await model.quoteSideReplyToParent(parentRow, sideRow, 'Should rollback');
    assert.equal(okLivePersistFail, false);
    assert.equal(model.sourceContext, '');
    assert.equal(model.draftRevision, 'rev-before-fail');
    assert.equal(model.error, 'cache_unavailable');
    model.local.failOps = false;

    // 5. 100 KB byte-size cap rejects oversized quote cleanly
    model.error = '';
    const okTooLarge = await model.quoteSideReplyToParent(parentRow, sideRow, 'x'.repeat(100100));
    assert.equal(okTooLarge, false);
    assert.equal(model.error, 'chat_attachment_request_too_large');
    assert.equal(model.sourceContext, '');
  } finally {
    stopClientTimers(model);
  }
});

test('Review regressions (Blocking #1-#6 & Hygiene #7-#9): logical switch runtime/prepared/frozen retry, readingPrefix, aside writable, Codex switch/cancel, untimed stretches & sideViews interactions', async () => {
  // #1 & #2: Logical switch omits runtime/channel for concrete aliases, keeps polling past 'prepared',
  // replays frozen payload on uncertain retry, gates on chatSeg.enabled + assistant_segments,
  // does not derive supervisionRequired from blocked_input.id, and passes purpose=assistant on /models.
  assert.equal(modelSwitchLogic.isTerminalSwitchPhase('prepared'), false);
  assert.equal(modelSwitchLogic.isSuccessSwitchPhase('prepared'), false);
  assert.equal(modelSwitchLogic.isTerminalSwitchPhase('active'), true);
  assert.equal(modelSwitchLogic.isSuccessSwitchPhase('active'), true);
  assert.equal(modelSwitchLogic.isTerminalSwitchPhase('expired'), true);
  assert.equal(modelSwitchLogic.isSuccessSwitchPhase('expired'), false);

  const calls = [];
  let switchAttempts = 0;
  let pollStep = 0;
  const fakeRepo = {
    async call(path, method = 'GET', body = {}) {
      calls.push({ path, method, body: body ? JSON.parse(JSON.stringify(body)) : {} });
      if (path.includes('/launchers?purpose=assistant')) {
        return {
          launchers: [
            { name: 'claude', display_name: 'Claude Code', agent_type: 'claude', source: 'builtin', assistant: true },
            { name: 'codex', display_name: 'Codex', agent_type: 'codex', source: 'zshrc', assistant: true }
          ],
          unavailable: [],
          default: { provider: 'claude', model: 'claude-sonnet-4-6', effort: 'medium' }
        };
      }
      if (path.includes('/models?')) {
        return { models: [{ id: 'gpt-5.3-codex', name: 'GPT-5.3 Codex', default: true }] };
      }
      if (path === '/api/v1/assistant/segments') {
        return { enabled: true };
      }
      if (path.includes('/segments?machine_id=')) {
        return { enabled: true, epoch: 4, supervision_required: false, blocked_input: { id: 'blk-1' } };
      }
      if (path.endsWith('/switch') && method === 'POST') {
        switchAttempts += 1;
        if (switchAttempts === 1) {
          const err = new Error('uncertain');
          err.resultUnknown = true;
          throw err;
        }
        return { operation_id: body.operation_id, epoch: body.expected_epoch, phase: 'preparing' };
      }
      if (path.includes('/switch/') && method === 'GET') {
        pollStep += 1;
        return pollStep === 1
          ? { phase: 'prepared', blocked_input: { id: 'blk-2' } }
          : { phase: 'active' };
      }
      return {};
    }
  };
  const fakeClient = {
    connected: true,
    demo: false,
    mainId: 'conv-1',
    mainMachineId: 'mac-1',
    sidebarConfig: JSON.stringify({ background_supervisor: 'conv-1' }),
    features: ['assistant_model_pick', 'assistant_segments'],
    scope: () => 's',
    connectionGeneration: () => 1,
    repo: () => fakeRepo,
    async refresh() {},
    async loadChat() {}
  };
  const convRow = ResourceRow.from({ id: 'conv-1', session_id: 'conv-1', machine_id: 'mac-1', assistant: true, launcher: 'claude', agent: 'claude' }, 'conversation');
  const ctrl = new AssistantModelSwitchController();
  await ctrl.load(fakeClient, convRow, true);
  // /models always uses purpose=assistant even for supervisor defaultRule
  const modelCall = calls.find((c) => c.path.includes('/models?'));
  assert.ok(modelCall && modelCall.path.includes('purpose=assistant') && !modelCall.path.includes('assistant.supervise'));
  // blocked_input.id must NOT set supervisionRequired
  assert.equal(ctrl.supervisionRequired, false);

  // Stage cross-engine switch to codex (source: 'zshrc')
  const staged = await ctrl.chooseModelOrStageSwitch(fakeClient, convRow, 'codex', 'gpt-5.3-codex', 'high');
  assert.equal(staged, false);
  assert.equal(ctrl.confirmSwitchOpen, true);
  assert.equal(ctrl.pendingSwitchTargetRuntime, '', 'must never copy option.source into pendingSwitchTargetRuntime');

  // Attempt 1 fails with resultUnknown -> becomes uncertain with frozen payload
  const firstOk = await ctrl.submitSwitch(fakeClient, convRow, false);
  assert.equal(firstOk, false);
  assert.equal(ctrl.switchUncertain, true);
  const firstPost = calls.filter((c) => c.path.endsWith('/switch') && c.method === 'POST')[0];
  assert.equal(firstPost.body.runtime, undefined, 'must omit runtime on concrete launcher alias switch');
  assert.equal(firstPost.body.channel, undefined, 'must omit channel on concrete launcher alias switch');
  assert.equal(firstPost.body.launcher, 'codex');
  assert.equal(firstPost.body.expected_epoch, 4);

  // Mutate inspectedLauncher, pendingSwitchTargetLauncher, and segmentEpoch before retry
  ctrl.inspectedLauncher = 'claude';
  ctrl.pendingSwitchTargetLauncher = 'claude';
  ctrl.segmentEpoch = 99;
  const retryOk = await ctrl.submitSwitch(fakeClient, convRow, true);
  assert.equal(retryOk, true);
  const secondPost = calls.filter((c) => c.path.endsWith('/switch') && c.method === 'POST')[1];
  assert.deepEqual(secondPost.body, firstPost.body, 'retryExisting must replay exact frozen payload');
  assert.equal(pollStep, 2, 'must keep polling past prepared until active');
  assert.equal(ctrl.supervisionRequired, false, 'poll blocked_input must not mutate supervisionRequired');

  // Authoritative chatSeg.enabled=false overrides global enabled=true & gates chooseModelOrStageSwitch
  const disabledRepo = {
    async call(path) {
      if (path.includes('/launchers?purpose=assistant')) {
        return { launchers: [{ name: 'claude', agent_type: 'claude', source: 'builtin' }, { name: 'codex', agent_type: 'codex', source: 'builtin' }], unavailable: [] };
      }
      if (path.includes('/models?')) return { models: [] };
      if (path === '/api/v1/assistant/segments') return { enabled: true };
      if (path.includes('/segments?machine_id=')) return { enabled: false, epoch: 1 };
      return {};
    }
  };
  const ctrlDisabled = new AssistantModelSwitchController();
  await ctrlDisabled.load({ ...fakeClient, repo: () => disabledRepo }, convRow, true);
  assert.equal(ctrlDisabled.segmentsEnabled, false, 'chatSeg.enabled=false must override global enabled=true');
  const blockedCross = await ctrlDisabled.chooseModelOrStageSwitch({ ...fakeClient, repo: () => disabledRepo }, convRow, 'codex', '');
  assert.equal(blockedCross, false);
  assert.equal(ctrlDisabled.confirmSwitchOpen, false);
  assert.equal(ctrlDisabled.error, 'assistant_pick_409_other_kind');

  // #3: readingPrefix unchanged — zero extra leading ListItem and zero engineStretches.project inside transcriptList()
  const convSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const transcriptSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationTranscriptList.ets', import.meta.url), 'utf8');
  const listStart = transcriptSrc.indexOf('List({ scroller: this.reading.scroller }) {');
  const repeatIdx = transcriptSrc.indexOf('Repeat(this.lines)', listStart);
  assert.ok(listStart > 0 && repeatIdx > listStart);
  const listPrefixSrc = transcriptSrc.slice(listStart, repeatIdx);
  assert.equal((listPrefixSrc.match(/ListItem\(\)/g) || []).length, 4, 'must keep exact 4 prefix ListItems (loading, notice, conversation-welcome, load-more) matching readingPrefix()');
  assert.equal(transcriptSrc.includes('this.engineStretches.project('), false, 'must never call engineStretches.project() inside build()');
  // EngineStretchesLoader exposes reactive @Trace hasMore & nextLegAgentLabel with actual engine display name
  const stretchLoader = new EngineStretchesLoader();
  const stretchRow = ResourceRow.from({
    id: 'live-s', session_id: 'live-s', machine_id: 'mac-1', agent: 'claude',
    engine_history: [{ session_id: 'old-codex', agent: 'codex', until: '2026-12-01T10:00:00Z' }]
  }, 'session');
  stretchLoader.sync({
    scope: () => 'sc', connectionGeneration: () => 1,
    repo: () => ({ async call() { return { items: [{ id: 'i1', seq: 1, role: 'user', kind: 'text', text: 'hi' }], has_more: true }; } })
  }, stretchRow);
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(stretchLoader.hasMore, true);
  assert.equal(stretchLoader.nextLegAgentLabel, 'Codex');

  // #4: Assistant aside chat is writable for follow-ups while keeping read-only-tools provenance
  const asideClient = new ClientModel();
  try {
    asideClient.useDemo();
    const asideResp = await asideClient.demoRepository.call('/api/v1/assistant/conversations/demo-main/aside', 'POST', { text: 'Initial aside Q' });
    asideClient.refreshDemo();
    const asideRow = asideClient.conversations.find((c) => c.id === asideResp.session_id);
    assert.ok(asideRow);
    asideClient.selected = asideRow;
    assert.equal(asideClient.isAsideConversation(asideRow), true);
    assert.equal(asideClient.isReadOnlySideSession(asideRow), true);
    assert.equal(asideClient.canCompose(), true, 'origin===aside must remain writable for user follow-up questions');
  } finally {
    stopClientTimers(asideClient);
  }
  const sideViewsSrc = readFileSync(new URL('../entry/src/main/ets/components/SideSessionsViews.ets', import.meta.url), 'utf8');
  assert.ok(sideViewsSrc.includes('isReadOnlyAsideTools()') && sideViewsSrc.includes('isNonWritableSession()'));

  // #5: Codex Agent session loads /launchers even when modelCapable is false, respects per-flag filtering, and cancels pending switch
  const modeCalls = [];
  let currentPending = undefined;
  const codexRow = ResourceRow.from({
    id: 'codex-1', session_id: 'codex-1', machine_id: 'mac-1', manager: 'm', group: 'g',
    agent: 'codex', launcher: 'codex', status: 'idle', state: 'idle',
    capabilities: { read: true, send: true }
  }, 'session');
  const modeRepo = {
    mutations: { blocked: () => [] },
    async call(path, method = 'GET', body = {}) {
      modeCalls.push({ path, method, body });
      if (path.endsWith('/launchers')) {
        return {
          launchers: [
            { name: 'codex', label: 'Codex', agent: 'codex' },
            { name: 'codex-alt', label: 'Codex Alt', agent: 'codex' },
            { name: 'claude', label: 'Claude Code', agent: 'claude' }
          ]
        };
      }
      if (path.endsWith('/modes') && method === 'POST') {
        if (body.launcher === 'codex') {
          currentPending = undefined;
          return { ok: true };
        }
        currentPending = { launcher: body.launcher, agent: body.launcher === 'claude' ? 'claude' : 'codex', at: '2026-12-04T00:00:00Z' };
        return { ok: true, pending_switch: currentPending };
      }
      return {};
    }
  };
  const modeClient = {
    connected: true,
    profile: { id: 'g', manager: 'm' },
    selected: codexRow,
    sessions: [codexRow],
    conversations: [],
    features: ['engine_switch'],
    decision: undefined,
    mainMachineId: 'mac-1',
    canCompose: () => true,
    operationBlocked: () => false,
    scope: () => 'g/m',
    connectionGeneration: () => 1,
    target: () => 'codex-1',
    repo: () => modeRepo,
    async refresh() {}
  };
  const modes = new SessionComposerModes();
  assert.equal(modes.visible(modeClient), true, 'Codex session with engine_switch must show composer chip');
  await modes.load(modeClient, true);
  assert.equal(modeCalls.some((c) => c.path.endsWith('/launchers')), true, 'Codex session must still fetch /launchers even when modelCapable is false');
  assert.equal(modeCalls.some((c) => c.path.includes('/models')), false);
  // With engine_switch ONLY (no launcher_switch), cross-engine claude is visible while same-engine codex-alt is filtered out
  assert.deepEqual(modes.switchableLaunchers(modeClient).map((l) => l.name), ['codex', 'claude']);
  assert.equal(await modes.stageLauncherSwitch(modeClient, new SessionLauncher('codex-alt', 'codex', 'Codex Alt', true)), false);
  assert.equal(await modes.stageLauncherSwitch(modeClient, new SessionLauncher('claude', 'claude', 'Claude Code', true)), true);
  assert.equal(modes.pendingSwitch(modeClient)?.launcher, 'claude');
  // Cancel pending switch by sending current launcher ('codex')
  assert.equal(await modes.cancelPendingSwitch(modeClient), true);
  assert.equal(modes.pendingSwitch(modeClient), undefined, 'cancelling pending switch must clear stagedSwitch');
  // With launcher_switch ONLY (no engine_switch), same-engine codex-alt is visible while cross-engine claude is filtered out
  modeClient.features = ['launcher_switch'];
  assert.deepEqual(modes.switchableLaunchers(modeClient).map((l) => l.name), ['codex', 'codex-alt']);
  assert.equal(await modes.stageLauncherSwitch(modeClient, new SessionLauncher('claude', 'claude', 'Claude Code', true)), false);

  // #6: Live WS interaction event propagates refreshDecisions() to open Agent sideViews
  const parentModel = new ClientModel();
  try {
    parentModel.connected = true;
    parentModel.profile.id = 'hub-1';
    parentModel.profile.hubId = 'hub-1';
    parentModel.profile.manager = 'm1';
    const sideRow = ResourceRow.from({ id: 'side-agent-1', session_id: 'side-agent-1', machine_id: 'mac-1', title: 'Side Agent', state: 'idle' }, 'session');
    let sideDecisionsRefreshes = 0;
    const sideView = new ClientModel();
    sideView.selected = sideRow;
    sideView.connected = true;
    sideView.refreshDecisions = async () => { sideDecisionsRefreshes += 1; };
    parentModel.sideViews.add(sideView);
    parentModel.event(JSON.stringify({ type: 'interaction', id: 'ix-side-1', machine_id: 'mac-1', session_id: 'side-agent-1' }));
    assert.equal(sideDecisionsRefreshes, 1, 'WS interaction event must refresh decisions on active Agent sideViews');
    stopClientTimers(sideView);
  } finally {
    stopClientTimers(parentModel);
  }
  assert.ok(convSrc.includes('nextTarget !== this.sideContextTarget'), 'Conversation must clear side overlay state on target switch');
  assert.ok(convSrc.includes("!this.model.features.includes('sessions_side_fold')"), 'Conversation must gate Agent sideSessionsState on sessions_side_fold');
  const indexSrc = readFileSync(new URL('../entry/src/main/ets/models/ShellRoutes.ets', import.meta.url), 'utf8');
  assert.ok(indexSrc.includes('this.model.viewFor(resolvedParent)') && indexSrc.includes('if (sameActiveOwner)'), 'openUnreadSideSession must resolve viewFor(parent) and skip duplicate push');

  // #7: No legacy wire literals in Track 27A core files
  const switchLogicSrc = readFileSync(new URL('../entry/src/main/ets/core/AssistantModelSwitchLogic.ts', import.meta.url), 'utf8');
  const engineSwitchSrc = readFileSync(new URL('../entry/src/main/ets/core/EngineSwitch.ts', import.meta.url), 'utf8');
  assert.equal(new RegExp(`['"](?:${legacyProduct}|${legacyContextTag})['"]`).test(switchLogicSrc), false);
  assert.equal(engineSwitchSrc.includes(legacyContextTag), false);
  assert.ok(switchLogicSrc.includes('i18n-ignore'));

  // #8: A -> B -> A single-matching-leg splitStretches must NOT leak untimed live-stretch items into leg 0
  const abaHistory = [
    { sessionId: 'sess-A', agent: 'claude', until: '2026-12-01T10:00:00Z' },
    { sessionId: 'sess-B', agent: 'codex', until: '2026-12-01T11:00:00Z' }
  ];
  const abaItems = [
    { id: 'a1', seq: 1, role: 'user', kind: 'text', text: 'first stretch', ts: '2026-12-01T09:30:00Z' },
    { id: 'a1-untimed', seq: 2, role: 'assistant', kind: 'text', text: 'first stretch untimed' },
    { id: 'a2', seq: 3, role: 'user', kind: 'text', text: 'live resumed stretch', ts: '2026-12-01T12:00:00Z' },
    { id: 'a2-untimed', seq: 4, role: 'assistant', kind: 'text', text: 'live stretch untimed — must NOT leak to leg 0' }
  ];
  const splitA = engineSwitch.splitStretches(abaItems, abaHistory, 'sess-A');
  assert.deepEqual((splitA.get(0) || []).map((it) => it.id), ['a1', 'a1-untimed']);
  const liveA = engineSwitch.liveStretch(abaItems, abaHistory, 'sess-A');
  assert.deepEqual((liveA || []).map((it) => it.id), ['a2', 'a2-untimed']);

  // #9: UI hygiene checks
  const modeChipSrc = readFileSync(new URL('../entry/src/main/ets/components/SessionComposerModeChip.ets', import.meta.url), 'utf8');
  assert.ok(modeChipSrc.includes('builder: this.permissions'), 'SessionComposerModeChip must pass parameterless builder: this.permissions');
  assert.ok(modeChipSrc.includes("tr('engine_switch_cancel_pending')"));
  const dirRowSrc = readFileSync(new URL('../entry/src/main/ets/components/AgentDirectoryRowContent.ets', import.meta.url), 'utf8');
  assert.ok(dirRowSrc.includes('!(this.showUnreadSideLine() && this.sideUnread!.replacesPreview)'));
  const agentListSrc = readFileSync(new URL('../entry/src/main/ets/components/AgentListPage.ets', import.meta.url), 'utf8');
  assert.ok(agentListSrc.includes('this.unreadSideSpoken(binding.bound.value)'));
  const modelSheetSrc = readFileSync(new URL('../entry/src/main/ets/components/AssistantModelSheet.ets', import.meta.url), 'utf8');
  assert.ok(modelSheetSrc.includes("unavail.displayName + ':' + unavail.unavailableReason"));
  const convControllersSrc = readFileSync(new URL('../entry/src/main/ets/components/ConversationControllers.ets', import.meta.url), 'utf8');
  assert.ok((convSrc + '\n' + convControllersSrc).includes("if (trimmed === '/switch' && !canSwitch) return false;"));
});

test('HubRepository sends apply_switch with 510s timeout, SessionComposerModes stages launcher switch, and SideSessions folds both aside and agent sides', async () => {
  const sentReqs = [];
  const fakeTransport = {
    async request(path, method, payload, op, _limit, timeout) {
      sentReqs.push({ path, method, payload: JSON.parse(payload || '{}'), op, timeout });
      return JSON.stringify({ accepted: true, ok: true, pending_switch: { launcher: 'codex', agent: 'codex', at: '2026-12-03T00:00:00Z' } });
    }
  };
  const repo = new HubRepository({ baseUrl: 'http://h', hubId: 'h', token: 't', pin: 'p', managerId: 'm' }, undefined, () => {}, 'm', fakeTransport);
  const agentRow = ResourceRow.from({ id: 's1', session_id: 's1', machine_id: 'mac-1', title: 'S1', agent: 'claude', launcher: 'claude', capabilities: { read: true, send: true, modes: true } }, 'session');
  await repo.send(agentRow, 'Run switch', 'op-sw', '', [], undefined, undefined, '', '', '', true);
  assert.equal(sentReqs[0].payload.apply_switch, true);
  assert.equal(sentReqs[0].timeout, 510000);

  // SideSessions applySideFold + collectSidesForTarget (agent & assistant aside)
  const p = ResourceRow.from({ id: 'p1', session_id: 'p1', machine_id: 'mac', title: 'Main Agent', state: 'idle' }, 'session');
  p.group = 'hub';
  const s = ResourceRow.from({ id: 'side1', session_id: 'side1', machine_id: 'mac', title: 'Side Q', state: 'unread', folded_under: 'p1', folded_as: 'side', updated_at: '2026-12-03T10:00:00Z' }, 'session');
  s.group = 'hub';
  const folded = applySideFold([p, s], [], ['sessions_side_fold']);
  assert.equal(folded.listedRows.length, 1);
  assert.equal(folded.listedRows[0].state, 'unread');
  assert.equal(folded.unreadByParentKey.get(p.key())?.latestTitle, 'Side Q');

  const convMain = ResourceRow.from({ id: 'c1', session_id: 'c1', machine_id: 'mac', title: 'Assistant', assistant: true }, 'conversation');
  const convAside = ResourceRow.from({ id: 'a1', session_id: 'a1', machine_id: 'mac', title: 'Aside Q', origin: 'aside', folded_under: 'c1', folded_as: 'side', assistant: true, state: 'unread' }, 'conversation');
  const sides = collectSidesForTarget(convMain, [], [convMain, convAside]);
  assert.equal(sides.count, 1);
  assert.equal(sides.rows[0].readOnlyAside, true);
});
