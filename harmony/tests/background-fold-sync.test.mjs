import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';
import { stopClientTimers } from './support/test-resources.mjs';
import { resolveArkTSImport } from './support/arkts-import.mjs';

// Focused regression for the #36137 round-1 review fixes:
//  1. a real fold-policy change reloads the open transcript exactly once; same value is a no-op;
//  2. a remote main_background_folded change that diverges from the cached placement leaf refreshes
//     the authoritative placements projection, while a local same-value echo does not.
// The harness mirrors follow-up-delivery.test.mjs (a proven ClientModel construction boundary), with
// ConversationPlacements loaded for real so the leaf projection is exercised end to end.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ClientModel.ets') && specifier === '../core/PhoneInterfaceStyle')
      return { url: new URL('../core/PhoneInterfaceStyle.ts', context.parentURL).href, shortCircuit: true };
    if ((context.parentURL?.endsWith('/Compatibility.ets') || context.parentURL?.endsWith('/ClientModel.ets')) && specifier === '../core/ChatForwardWire')
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets') &&
      (specifier === '../core/Markdown' || specifier === '../core/RuntimeMemoryBudget'))
      return resolveArkTSImport(specifier, context.parentURL);
    if (specifier === '@kit.ArkTS' || specifier.startsWith('@kit.'))
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    if (specifier === '../core/SessionSnapshot' || context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache' || context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules') || context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility')
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore', './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision', '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan', '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent', '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity', '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules', '../core/HubCompat', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/CountsView', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/ConversationPlacements'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') || context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier))
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier))
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      return { url: 'fold-sync-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/AssistantView.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/SessionArchive.ets') || context.parentURL?.endsWith('/SessionRelations.ets') || context.parentURL?.endsWith('/NavigationContext.ets') || context.parentURL?.endsWith('/ChatDraftStore.ets') || context.parentURL?.endsWith('/Compatibility.ets')) && specifier === './Wire')
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && (specifier === '../core/OutboundSenders' || specifier === '../core/ItemsLoadRecovery' || specifier === '../core/SupervisionFleet' || specifier === '../core/DriverDescriptor'))
      return resolveArkTSImport(specifier, context.parentURL);
    if (context.parentURL?.endsWith('/AgentAttention.ets') || (context.parentURL?.endsWith('/InteractionDecision.ets') && specifier.startsWith('.')))
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    // The real placement projection chain uses extensionless relative imports from .ts files; resolve
    // only that narrow chain so native/platform modules stay behind the boundary stub.
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') &&
      (context.parentURL.includes('/core/ConversationPlacements.ts') || context.parentURL.includes('/core/UIPlacementProjection.ts')))
      return resolveArkTSImport(specifier, context.parentURL);
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('fold-sync-boundary:')) return { format: 'module', shortCircuit: true, source: `
      export const hilog = { info() {}, warn() {}, error() {} };
      export class HttpFailure extends Error { constructor(status=0,codeOrUnknown=false,unknownOrPending=false,pending=false,userMessage='') { super(typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'synthetic failure'); this.status=status; this.code=typeof codeOrUnknown==='string' && codeOrUnknown ? codeOrUnknown : 'request_failed'; this.userMessage=userMessage; } }
      export class HubTransport { async request(...args) { return globalThis.foldSyncTestRequest?.(...args); } close() {} }
      export class EndpointConfig { constructor(baseUrl='',hubId='',token='',pin='',managerId='',alternateUrls=[]) { Object.assign(this,{baseUrl,hubId,token,pin,managerId,alternateUrls}); } }
      export class CredentialVault {}
      export class LocalStore { data=new Map(); revision(){return 0;} accepts(){return true;} async put(k,v){this.data.set(k,v);} async get(k){return this.data.get(k)||'';} async remove(k){this.data.delete(k);} allowHub(){} async purgeHub(){} }
      export class TranscriptModel { async open(){} async latest(){} }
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
      export const util = { TextEncoder: class { static create(){ return new this(); } encodeInto(v){ return new TextEncoder().encode(v); } }, generateRandomUUID: () => 'op-' + (++globalThis.foldSyncUUID) };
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
      export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexMessages(){return [];} async indexKnowledge(){return [];} }
      export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedMessageCount:0,lastError:''};} }
      export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',lastProbeError:''};} }
      export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
      export class NativeCalendarService {}
      export function scheduleWidgetSnapshotSync() {}
      export function reconcilePendingWidgetTodoToggles() {}
      export const nativeOfflineArchive = { async init(){}, async syncSessions(){}, async search(){ return []; } };
      export const nativeOfflineOutbox = { async init(){}, async list(){ return []; }, async enqueue(){}, async remove(){}, async update(){} };
      export const UI_PLACEMENTS_FEATURE = 'ui_placements_v1';
      export const UI_PLACEMENTS_PRESENTATION_FEATURE = 'ui_placements_entry_presentation_v1';
      export class UIPlacementReads { carrier=''; disconnect(){} async setCarrierAvailable(){} async retry(){} }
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
globalThis.foldSyncUUID = 0;

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

const REGION = 'core/message.process-blocks';
const LEAF = 'core/message.background-activity';

function placementRead(visibility) {
  const bucket = [{
    scope: 'global',
    region_id: REGION,
    entries: [{ id: LEAF, visibility, binding: { hosts: ['harmony'] } }],
  }];
  return {
    layout: { owner: { kind: 'hub_public', hub_scope: 'hub-1', manager_id: 'default' }, revision: 'rev-1', baseline: bucket, overrides: [] },
    recommendation: { digest: 'catalog-1', baseline: bucket },
  };
}

function openSession(model) {
  const row = ResourceRow.from({ id: 's1', session_id: 's1', machine_id: 'm1' }, 'session');
  model.sessions = [row];
  model.selected = row;
  model.transcriptKey = model.target(row);
  const applied = [];
  model.transcript = { setBackgroundFoldEnabled(enabled) { applied.push(enabled); } };
  return { row, applied };
}

test('fold sync reloads the open transcript only on a real effective-value change', () => {
  const model = new ClientModel();
  try {
    model.mainBackgroundFolded = true;
    model.publicPlacementRead = undefined; // legacy authority
    const { applied } = openSession(model);
    let reloads = 0;
    model.loadChat = async () => { reloads += 1; };

    // First sync seeds the transcript with the current value but must not issue a redundant reload.
    model.syncTranscriptBackgroundFold();
    assert.deepEqual(applied, [true]);
    assert.equal(reloads, 0);

    // A real change pushes the new hint and reloads the open session once.
    model.mainBackgroundFolded = false;
    model.syncTranscriptBackgroundFold();
    assert.deepEqual(applied, [true, false]);
    assert.equal(reloads, 1);

    // Repeated syncs with the same effective value are no-ops.
    model.syncTranscriptBackgroundFold();
    model.syncTranscriptBackgroundFold();
    assert.equal(reloads, 1);

    // Changing back reloads again.
    model.mainBackgroundFolded = true;
    model.syncTranscriptBackgroundFold();
    assert.equal(reloads, 2);
  } finally {
    stopClientTimers(model);
  }
});

test('fold sync does not reload when no transcript is open for the selected target', () => {
  const model = new ClientModel();
  try {
    model.mainBackgroundFolded = true;
    let reloads = 0;
    model.loadChat = async () => { reloads += 1; };
    // No transcript at all (settings page / closed chat): the next open reads the new flag fresh.
    model.syncTranscriptBackgroundFold();
    model.mainBackgroundFolded = false;
    model.syncTranscriptBackgroundFold();
    assert.equal(reloads, 0);

    // A transcript for a different target must not be reloaded by a selected-target change.
    const row = ResourceRow.from({ id: 's1', session_id: 's1', machine_id: 'm1' }, 'session');
    model.selected = row;
    model.transcriptKey = 'some-other-target';
    model.transcript = { setBackgroundFoldEnabled() {} };
    model.mainBackgroundFolded = true;
    model.syncTranscriptBackgroundFold();
    assert.equal(reloads, 0);
  } finally {
    stopClientTimers(model);
  }
});

test('remote main_background_folded divergence from the cached leaf refreshes placements; local echo does not', () => {
  const model = new ClientModel();
  try {
    // Cached leaf says hidden => folded=true; canonical cache starts in agreement.
    model.publicPlacementRead = placementRead('hidden');
    model.mainBackgroundFolded = true;
    let refreshes = 0;
    model.placementReads.retry = async () => { refreshes += 1; };

    // Remote edit from another device/settings tool: canonical flips to expanded (false), leaf is stale.
    model.acceptAssistantSettings({ main_background_folded: false }, false, false);
    assert.equal(model.mainBackgroundFolded, false);
    assert.equal(refreshes, 1, 'divergent remote change must re-fetch the authoritative placements');

    // A repeated frame carrying the same value (e.g. our own optimistic echo) is not a change: no GET.
    model.acceptAssistantSettings({ main_background_folded: false }, false, false);
    assert.equal(refreshes, 1);

    // A remote value that agrees with the leaf needs no refresh.
    model.publicPlacementRead = placementRead('pinned'); // leaf => expanded=false
    model.mainBackgroundFolded = true; // stale canonical cache
    refreshes = 0;
    model.acceptAssistantSettings({ main_background_folded: false }, false, false);
    assert.equal(refreshes, 0, 'leaf already agrees with the incoming canonical value');

    // An old Hub without the managed leaf is governed by the canonical value alone: no placement refresh.
    model.publicPlacementRead = undefined;
    model.mainBackgroundFolded = false;
    model.acceptAssistantSettings({ main_background_folded: true }, false, false);
    assert.equal(refreshes, 0);
  } finally {
    stopClientTimers(model);
  }
});
