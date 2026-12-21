import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/PhoneInterfaceStyle')
      return { url: new URL('../core/PhoneInterfaceStyle.ts', context.parentURL).href, shortCircuit: true };
    if ((context.parentURL?.endsWith('/Compatibility.ets') || context.parentURL?.endsWith('/ClientModel.ets')) && specifier === '../core/ChatForwardWire')
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/Markdown')
      return { url: new URL('../core/Markdown.ts', context.parentURL).href, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'followup-boundary:' + specifier, shortCircuit: true };
    if (specifier === '../core/SessionSnapshot' || context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache' || context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules') || context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility')
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules', '../core/HubCompat', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'followup-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') || context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier))
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier))
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      return { url: 'followup-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/AssistantView.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/SessionArchive.ets') || context.parentURL?.endsWith('/SessionRelations.ets') || context.parentURL?.endsWith('/NavigationContext.ets') || context.parentURL?.endsWith('/ChatDraftStore.ets') || context.parentURL?.endsWith('/Compatibility.ets')) && specifier === './Wire')
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && (specifier === '../core/OutboundSenders' || specifier === '../core/ItemsLoadRecovery' || specifier === '../core/SupervisionFleet' || specifier === '../core/DriverDescriptor'))
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/AgentAttention.ets') || (context.parentURL?.endsWith('/InteractionDecision.ets') && specifier.startsWith('.')))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('followup-boundary:')) return { format: 'module', shortCircuit: true, source: `
      export const hilog = { info() {}, warn() {}, error() {} };
      export class HttpFailure extends Error { constructor(status=0,codeOrUnknown=false,unknownOrPending=false,pending=false,userMessage='') { super(typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'synthetic failure'); this.status=status; this.code=typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'request_failed'; this.userMessage=userMessage; this.resultUnknown=typeof codeOrUnknown==='string'?unknownOrPending:codeOrUnknown; this.resultPending=typeof codeOrUnknown==='string'?pending:unknownOrPending; } }
      export class HubTransport { async request(...args) { return globalThis.followUpTestRequest(...args); } close() {} }
      export class EndpointConfig { constructor(baseUrl='',hubId='',token='',pin='',managerId='',alternateUrls=[]) { Object.assign(this,{baseUrl,hubId,token,pin,managerId,alternateUrls}); } }
      export class CredentialVault {}
      export class LocalStore { data=new Map(); revision(){return 0;} accepts(){return true;} async put(k,v){this.data.set(k,v);} async get(k){return this.data.get(k)||'';} async remove(k){this.data.delete(k);} allowHub(){} async purgeHub(){} }
      export class TranscriptModel { async open(){} close(){} }
      export class SessionWorkspace {}
      export class SshTunnel { initialize(){} stop(){} async bind(){} async acquire(){return undefined;} async forget(){} }
      export class KnowledgeRecording { static async forgetProfile(){} }
      export const dictationPreference = { choice: 'auto', last: '', load(){}, remember(){} };
      export const deviceLook = { async forgetHub(){} };
      export class Pairing { static async selectRoutes(c){ return { winner: c[0], attempts: [] }; } }
      export class PairingTarget {}
      export class ChatAttachments { static allowHub(){} static async forgetHub(){} static suppressStoredSnapshot(){} static async commitStoredSnapshot(){} }
      export function clearImagePreviews() {}
      export const common = {};
      export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
      export const preferences = { async getPreferences(){ return { getSync:()=>'', putSync(){}, async flush(){} }; } };
      export const replyTranslationStore = { pauseAll(){}, resumeAll(){}, resetAll(){}, async loadLocalPrefs(){}, toggle(){}, retry(){}, async setDefaultReplyMode(){}, async fetchRemotePrefs(){ return { enabled:false, target:'zh-Hans', mail:true }; }, async saveRemotePrefs(){ return true; } };
      export class ReplyTranslationOwner { constructor(){} }
      export const url = { URL: { parseURL: v => new URL(v) } };
      export const util = { TextEncoder: class { static create(){ return new this(); } encodeInto(v){ return new TextEncoder().encode(v); } }, generateRandomUUID: () => 'op-' + (++globalThis.followUpUUID) };
      export const tr = key => key;
      export const Strings = { refresh(){} };
      export const i18n = { getSystemLanguage(){ return 'en-US'; }, System: { setAppPreferredLanguage(){} } };
      export const segment = encodeURIComponent;
      export const withSourceContext = text => text;
      export const messageDisplay = text => text;
      export const nativeNotifications = { async clear(){}, features(){ return []; } };
      export const nativeLiveView = { async initialize(){}, async receiveFleetEvent(){}, async syncFromModel(){}, async syncActive(){}, async stopNow(){}, setForeground(){} };
      export function decodeContinuationState(){ return undefined; }
      export async function clearWidgetSnapshot(){}
      export const conversationTopicsStore = { forgetHub(){}, invalidate(){}, reconnect(){} };
      export function parseReplyTokenUsage(){ return undefined; }
      export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
      export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
      export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
      export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
      export class NativeCalendarService {}
      export function scheduleWidgetSnapshotSync() {}
      export function reconcilePendingWidgetTodoToggles() {}
      export const nativeOfflineArchive = { async init(){}, async syncSessions(){}, async search(){ return []; } };
      export const nativeOfflineOutbox = { async init(){}, async list(){ return []; }, async enqueue(){}, async remove(){}, async update(){} };
      export const UI_PLACEMENTS_FEATURE = 'ui_placements_v1';
      export const UI_PLACEMENTS_PRESENTATION_FEATURE = 'ui_placements_entry_presentation_v1';
      export class UIPlacementReads { carrier=''; disconnect(){} async setCarrierAvailable(){} }
      export function parseUIPlacementRead() { return undefined; }
      export function readCollaborationRoles() { return null; }
      export function saveCollaborationRole() { return null; }
      export function deleteCollaborationRole() { return null; }
      export function collaborationRoleDispatchSupported() { return false; }
      export function isDuplicateMentionContext() { return false; }
    ` };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s+|@Trace\s+|@Computed\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source, { mode: 'transform' }) };
    }
    if (url.endsWith('.ts')) {
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();
globalThis.followUpUUID = 0;

const {
  agentQueuesFollowUp,
  buildInterjectBackgroundPayload,
  canSteerFollowUp,
  confirmInterjectBackgroundResponse,
  followUpDeliveryMode,
  followUpSendPlan,
  isFollowUpSafetyGuarded,
  parseInterjectBackground,
  showsFollowUpModeToggle
} = await import('../entry/src/main/ets/core/FollowUpDelivery.ts');

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('FollowUpDelivery pure rules cover Queue default, Steer, coding Agents, and Assistant', () => {
  const assistantWorking = { status: 'working', state: 'working', agent: 'claude', assistant: true };
  assert.equal(followUpDeliveryMode(assistantWorking, { assistant: true, interject: false, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }), 'queue');
  assert.deepEqual(
    followUpSendPlan(assistantWorking, { assistant: true, interject: false, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }),
    { queueing: true, steer: false }
  );
  assert.deepEqual(
    followUpSendPlan(assistantWorking, { assistant: true, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }),
    { queueing: false, steer: true }
  );
  assert.equal(showsFollowUpModeToggle(assistantWorking, { assistant: true, interject: false, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }), true);

  const agents = [
    { status: 'working', state: 'working', agent: 'claude' },
    { status: 'working', state: 'working', agent: 'codex', space_kind: 'codex_app' },
    { status: 'working', state: 'working', agent: 'agy' },
    { status: 'working', state: 'working', agent: 'cursor', source_kind: 'runtime', capabilities: { read: true, send: true, queue_send_now: true } }
  ];
  for (const agent of agents) {
    assert.equal(agentQueuesFollowUp(agent), true);
    assert.deepEqual(
      followUpSendPlan(agent, { assistant: false, interject: false, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }),
      { queueing: true, steer: false }
    );
    assert.deepEqual(
      followUpSendPlan(agent, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }),
      { queueing: false, steer: true }
    );
    assert.equal(showsFollowUpModeToggle(agent, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }), true);
  }
});

test('FollowUpDelivery safety guards always keep follow-ups queued and never emit steer: true', () => {
  const guardedCases = [
    ['needs_you', { status: 'blocked', state: 'needs_you', agent: 'claude' }, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['blocked status', { status: 'blocked', state: 'working', agent: 'claude' }, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['cardWaits', { status: 'working', state: 'working', agent: 'claude', assistant: true }, { assistant: true, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: true }],
    ['pending_interactions', { status: 'working', state: 'working', agent: 'claude', pending_interactions: 1 }, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['pending_switch', { status: 'working', state: 'working', agent: 'claude', pending_switch: { launcher: 'codex' } }, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['bypass_pending', { status: 'working', state: 'working', agent: 'claude', bypass_pending: true }, { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['heldBackground option', { status: 'working', state: 'working', agent: 'claude', assistant: true }, { assistant: true, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: true, cardWaits: false }],
    ['heldBackground undelivered row', { status: 'working', state: 'working', agent: 'claude', assistant: true, undelivered: [{ id: 'u1', state: 'waiting', blocker: 'background_tasks' }] }, { assistant: true, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }],
    ['compaction running', { status: 'working', state: 'working', agent: 'claude', assistant: true, compaction: { state: 'running' } }, { assistant: true, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false }]
  ];

  for (const [label, session, opts] of guardedCases) {
    assert.equal(isFollowUpSafetyGuarded(session, opts.heldBackground, opts.cardWaits), true, `${label} must be guarded`);
    assert.equal(canSteerFollowUp(session, opts), false, `${label} must not be steerable`);
    const plan = followUpSendPlan(session, { ...opts, override: 'immediate' });
    assert.equal(plan.queueing, true, `${label} must remain queued`);
    assert.equal(plan.steer, undefined, `${label} must never send steer: true`);
    assert.equal(showsFollowUpModeToggle(session, opts), false, `${label} must hide toggle`);
  }
});

test('FollowUpDelivery handles idle, older hubs, native queue, relayed-only queue, and helper confirmation', () => {
  const idle = { status: 'idle', state: 'idle', agent: 'claude' };
  const opts = { assistant: false, interject: true, interjectAvailable: true, backgroundEnded: false, heldBackground: false, cardWaits: false };
  assert.equal(showsFollowUpModeToggle(idle, opts), false);
  assert.deepEqual(followUpSendPlan(idle, opts), { queueing: false });

  // Older hub omitting interject_background hides toggle and omits steer.
  const busy = { status: 'working', state: 'working', agent: 'claude', assistant: true };
  assert.equal(parseInterjectBackground({ main: 'm1' }), null);
  assert.equal(parseInterjectBackground({ interject_background: false }), false);
  assert.equal(parseInterjectBackground({ interject_background: true }), true);
  assert.deepEqual(buildInterjectBackgroundPayload(true), { interject_background: true });
  assert.equal(confirmInterjectBackgroundResponse({ manager: 'a', interject_background: true }, true, 'a'), true);
  assert.equal(confirmInterjectBackgroundResponse({ manager: 'a', interject_background: false }, true, 'a'), false);
  assert.equal(confirmInterjectBackgroundResponse({ manager: 'other', interject_background: true }, true, 'a'), false);
  const olderOpts = { assistant: true, interject: false, interjectAvailable: false, backgroundEnded: false, heldBackground: false, cardWaits: false };
  assert.equal(showsFollowUpModeToggle(busy, olderOpts), false);
  assert.deepEqual(followUpSendPlan(busy, olderOpts), { queueing: true });

  // Own native queue blocks steering; relayed-only queue still allows steering.
  assert.equal(canSteerFollowUp({ ...busy, queued: ['mine'], queued_relayed: 0 }, { ...opts, assistant: true }), false);
  assert.equal(canSteerFollowUp({ ...busy, queued: ['relayed'], queued_relayed: 1 }, { ...opts, assistant: true }), true);

  // Direct unqueued Codex peer hides toggle.
  const directCodex = { status: 'working', state: 'working', agent: 'codex', source_kind: 'codex_cli' };
  assert.equal(agentQueuesFollowUp(directCodex), false);
  assert.equal(showsFollowUpModeToggle(directCodex, { ...opts, interject: false }), false);
  assert.deepEqual(followUpSendPlan(directCodex, { ...opts, interject: false }), { queueing: false });
});

test('ClientModel and HubRepository send explicit steer true/false without /interrupt, guard unsafe states, and roll back unconfirmed toggles', async () => {
  const requests = [];
  let putMode = 'confirm';

  const model = new ClientModel();
  model.connected = true;
  model.profile.id = 'hub-1';
  model.profile.hubId = 'hub-1';
  model.profile.manager = 'default';
  const repo = new HubRepository(
    { baseUrl: 'https://hub.example', hubId: 'hub-1', token: 't', pin: '', managerId: 'default', alternateUrls: [] },
    model.local,
    () => {},
    'default',
    {
      hello() {},
      close() {},
      async request(path, method = 'GET', rawBody = '') {
        const body = rawBody ? JSON.parse(rawBody) : {};
        requests.push({ path, method, body });
        if (path.startsWith('/api/v1/assistant') && method === 'PUT') {
          if (putMode === 'error') throw new Error('network_failed');
          if (putMode === 'unconfirmed') return JSON.stringify({ manager: 'default', interject_background: !body.interject_background });
          if (putMode === 'wrong_manager') return JSON.stringify({ manager: 'other', interject_background: body.interject_background });
          return JSON.stringify({ manager: 'default', interject_background: body.interject_background });
        }
        return JSON.stringify({ ok: true });
      }
    }
  );
  model.repository = repo;

  const workingAgent = ResourceRow.from({
    id: 's1', session_id: 's1', machine_id: 'm1', title: 'Claude Agent',
    status: 'working', state: 'working', agent: 'claude', pane_id: 'herdr:1'
  }, 'session');
  model.sessions = [workingAgent];
  model.selected = workingAgent;
  model.decisionReadyTarget = model.target();

  // Older hub omitting interject_background: steer omitted.
  model.acceptAssistantSettings({ main: 'm1' }, false, true);
  assert.equal(model.interjectBackgroundSupported, false);
  assert.equal(await model.send(undefined, 'hello older hub'), true);
  const olderSend = requests.find((r) => r.path === '/api/v1/sessions/m1/s1/messages');
  assert.ok(olderSend);
  assert.equal('steer' in olderSend.body, false);

  // Modern hub exposing interject_background: false -> sends steer: false.
  model.acceptAssistantSettings({ manager: 'default', interject_background: false }, false, true);
  assert.equal(model.interjectBackgroundSupported, true);
  assert.equal(model.interjectBackground, false);
  assert.equal(model.agentQueuesMessages(), true);
  const messagePosts = () => requests.filter((r) => r.method === 'POST' && r.path === '/api/v1/sessions/m1/s1/messages');
  assert.equal(await model.send(undefined, 'queue me'), true);
  assert.equal(messagePosts().at(-1).body.steer, false);

  // Setting update to Steer (true) confirms via PUT /api/v1/assistant, updates queue state, and sends steer: true without /interrupt.
  assert.equal(await model.setInterjectBackground(true), true);
  assert.equal(model.interjectBackground, true);
  assert.equal(model.agentQueuesMessages(), false);
  assert.equal(await model.send(undefined, 'steer me'), true);
  assert.equal(messagePosts().at(-1).body.steer, true);
  assert.equal(requests.filter((r) => r.path.endsWith('/interrupt')).length, 0);

  // Unconfirmed echo rolls back to true and records unconfirmed error.
  putMode = 'unconfirmed';
  assert.equal(await model.setInterjectBackground(false), false);
  assert.equal(model.interjectBackground, true);
  assert.equal(model.interjectBackgroundError, 'follow_up_toggle_unconfirmed');

  // Manager mismatch rolls back to true.
  putMode = 'wrong_manager';
  assert.equal(await model.setInterjectBackground(false), false);
  assert.equal(model.interjectBackground, true);

  // Network error rolls back to true.
  putMode = 'error';
  assert.equal(await model.setInterjectBackground(false), false);
  assert.equal(model.interjectBackground, true);

  // Safety guard (compaction running) keeps queued and omits steer even while interjectBackground === true.
  const compacting = ResourceRow.from({
    id: 's1', session_id: 's1', machine_id: 'm1', title: 'Claude Agent',
    status: 'working', state: 'working', agent: 'claude', pane_id: 'herdr:1',
    compaction: { state: 'running' }
  }, 'session');
  model.sessions = [compacting];
  model.selected = compacting;
  assert.equal(model.agentQueuesMessages(), true);
  assert.equal(await model.send(undefined, 'during compaction'), true);
  assert.equal('steer' in messagePosts().at(-1).body, false);

  stopClientTimers(model);
});

test('HarmonyOS localization and settings UI wire unified follow-up copy without an ungoverned composer toggle', () => {
  const requiredKeys = [
    'admin_interject_background',
    'follow_up_behavior_title',
    'follow_up_behavior_queue',
    'follow_up_behavior_steer',
    'follow_up_behavior_note',
    'follow_up_toggle_failed',
    'follow_up_toggle_unconfirmed'
  ];
  const localeExpectations = [
    ['base', 'Assistant', 'Agents'],
    ['en_US', 'Assistant', 'Agents'],
    ['zh_CN', '助手', 'Agent'],
    ['ja_JP', 'アシスタント', 'エージェント']
  ];
  for (const [locale, assistantWord, agentWord] of localeExpectations) {
    const raw = JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url), 'utf8'));
    const byName = new Map(raw.string.map((entry) => [entry.name, entry.value]));
    for (const key of requiredKeys) {
      assert.ok(byName.get(key)?.trim(), `${locale} missing non-empty string '${key}'`);
    }
    const note = byName.get('follow_up_behavior_note');
    assert.ok(note.includes(assistantWord), `${locale} follow_up_behavior_note must mention ${assistantWord}`);
    assert.ok(note.includes(agentWord), `${locale} follow_up_behavior_note must mention ${agentWord}`);
  }

  const conversationSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(conversationSrc, /FollowUpModeToggle/);
  assert.equal(existsSync(new URL('../entry/src/main/ets/components/FollowUpModeToggle.ets', import.meta.url)), false);

  const adminPageSrc = readFileSync(new URL('../entry/src/main/ets/components/AdminWorkspacePage.ets', import.meta.url), 'utf8');
  assert.match(adminPageSrc, /Wire\.has\(this\.workspace\.assistantData,\s*'interject_background'\)/);

  const settingsPageSrc = readFileSync(new URL('../entry/src/main/ets/components/SettingsPage.ets', import.meta.url), 'utf8');
  assert.match(settingsPageSrc, /this\.model\.interjectBackgroundSupported/);
  assert.match(settingsPageSrc, /\.id\('appearance\.follow-up-behavior'\)/);
});

test('ClientModel preserves omitted withdrawn_queued_ids, clears explicit [], and settles optimistically per target without restore', async () => {
  const model = new ClientModel();
  try {
    const makeRow = (machine, sid, fields) => ResourceRow.from({
      id: sid, session_id: sid, machine_id: machine, manager: 'work', status: 'working', ...fields
    }, 'session');
    const prev = [makeRow('m1', 's1', { withdrawn_queued_ids: ['DUP-1'] })];
    const partial = [makeRow('m1', 's1', { status: 'idle' })];
    const kept = model.preserveWithdrawnQueuedSummaries(prev, partial);
    assert.deepEqual(kept[0].data().withdrawn_queued_ids, ['DUP-1']);

    const explicitEmpty = [makeRow('m1', 's1', { withdrawn_queued_ids: [] })];
    const cleared = model.preserveWithdrawnQueuedSummaries(prev, explicitEmpty);
    assert.deepEqual(cleared[0].data().withdrawn_queued_ids, []);

    let restoreCalls = 0;
    model.scheduleWithdrawnRestore = () => { restoreCalls++; };
    const t1 = model.target(makeRow('m1', 's1', {}));
    const t2 = model.target(makeRow('m1', 's2', {}));
    model.localMessages = [
      { id: 'DUP-1', target: t1, text: 'from s1', at: 1, state: 'pending', imageCount: 0 },
      { id: 'DUP-1', target: t2, text: 'from s2', at: 2, state: 'pending', imageCount: 0 }
    ];
    const authItem = { id: 'auth-1', role: 'user', text: 'authoritative transcript' };
    model.renderedMessages = [authItem];
    model.completeLocalDelivery = async () => {};
    model.publishMessages = () => {};
    model.syncOutboxState = () => {};
    model.settleWithdrawnQueuedForSessions([makeRow('m1', 's1', { withdrawn_queued_ids: ['dup-1'] })]);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(restoreCalls, 0, 'withdrawn_queued_ids must never call scheduleWithdrawnRestore');
    assert.equal(model.localMessages.length, 1);
    assert.equal(model.localMessages[0].target, t2, 'duplicate ID in second target must survive');
    assert.deepEqual(model.renderedMessages, [authItem], 'authoritative transcript must stay intact');

    // R2-06: durable cleanup rejection restores entry for retry; partial summary omitting field preserves it for retry
    let failFirst = true;
    const removedPairs = [];
    const origDiscard = model.local;
    model.completeLocalDelivery = async (entry) => {
      if (failFirst) { failFirst = false; throw new Error('disk_full'); }
      removedPairs.push([entry.target, entry.id]);
    };
    const s1With = [makeRow('m1', 's1', { withdrawn_queued_ids: ['retry-1'] })];
    const s1Partial = [makeRow('m1', 's1', { status: 'idle' })];
    model.localMessages = [
      { id: 'retry-1', target: t1, text: 'will retry', at: 3, state: 'pending', imageCount: 0 }
    ];
    model.sessions = model.preserveWithdrawnQueuedSummaries([], s1With);
    model.settleWithdrawnQueuedForSessions(model.sessions);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(model.localMessages.length, 1, 'failed durable cleanup must restore entry for retry');
    // Partial summary omits withdrawn_queued_ids -> preserveWithdrawnQueuedSummaries keeps it -> retry succeeds
    model.sessions = model.preserveWithdrawnQueuedSummaries(model.sessions, s1Partial);
    assert.deepEqual(model.sessions[0].data().withdrawn_queued_ids, ['retry-1']);
    model.settleWithdrawnQueuedForSessions(model.sessions);
    await new Promise((r) => setTimeout(r, 0));
    assert.deepEqual(removedPairs, [[t1, 'retry-1']]);
    assert.equal(model.localMessages.length, 0);

    // R2-08: real publishTranscript adopts single pre-echo turn (seq 7) immediately,
    // and on batched echoes [7, 9] binds to earliest new turn (7) so stale preview never jumps to 9
    model.liveStreamOwnerSeq = -2; // STREAM_OWNER_PRE_ECHO
    model.lastObservedEchoedUserSeq = -1;
    model.liveTranscriptText = 'Hel';
    model.publishTranscript([{ id: 'u1', seq: 7, role: 'user', kind: 'text', text: 'first' }], true, true, true);
    assert.equal(model.liveStreamOwnerSeq, 7, 'single echo adopts seq 7 via publishTranscript');
    assert.equal(model.lastObservedEchoedUserSeq, 7);

    // Batched echoes [11, 13] arriving while pre-echo binds to earliest new turn (11), not newest (13)
    model.liveStreamOwnerSeq = -2; // STREAM_OWNER_PRE_ECHO
    model.liveTranscriptText = 'Earlier preview';
    model.publishTranscript([
      { id: 'u1', seq: 7, role: 'user', kind: 'text', text: 'first' },
      { id: 'u2', seq: 11, role: 'user', kind: 'text', text: 'owner' },
      { id: 'u3', seq: 13, role: 'user', kind: 'text', text: 'interjection' }
    ], true, true, true);
    assert.equal(model.liveStreamOwnerSeq, 11, 'batched echo must bind to earliest new turn 11, not 13');
    assert.equal(model.lastObservedEchoedUserSeq, 13);
    assert.ok(model.latestEchoedUserSeq() > model.liveStreamOwnerSeq, 'placement helper sees newer echo 13 > owner 11');
  } finally {
    stopClientTimers(model);
  }
});
