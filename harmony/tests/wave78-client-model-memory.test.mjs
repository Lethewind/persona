import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) return { url: 'w78cm-boundary:so', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w78cm-boundary:kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if ([
        './Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore',
        './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan',
        '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent',
        '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity',
        '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules',
        './AgentAttention', './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubModules',
        '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit',
        '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement',
        '../core/PhoneInterfaceStyle', '../core/ChatForwardWire', '../core/Markdown',
        '../core/SessionSnapshot', '../core/HubCompat', '../core/CountsView', '../core/NotificationSettings',
        '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation',
        '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover',
        '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet',
        '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings',
        '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary',
        '../core/RuntimeMemoryBudget', './ReplyTranslationStore'
      ].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'w78cm-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') && specifier.startsWith('.')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier)) {
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      }
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier)) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'w78cm-boundary:' + specifier, shortCircuit: true };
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
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('../platform/')) {
      return { url: 'w78cm-boundary:' + specifier, shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts')) && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(base) && (base.pathname.endsWith('.ts') || base.pathname.endsWith('.ets'))) return { url: base.href, shortCircuit: true };
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/AgentAttention.ets') || context.parentURL?.endsWith('/AgentViews.ets') || context.parentURL?.endsWith('/InteractionDecision.ets')) && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w78cm-boundary:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {} };
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') { super(code); this.status = status; this.code = code; }
          }
          export class HubTransport { constructor(config) { this.config = config; } async request() { return '{}'; } async requestBytes() { throw new Error('unused'); } send() {} close() {} }
          export class EndpointConfig { constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class LocalStore { data = new Map(); revision() { return 0; } accepts() { return true; } async put(k, v) { this.data.set(k, v); } async get(k) { return this.data.get(k) || ''; } async remove(k) { this.data.delete(k); } allowHub() {} async purgeHub() {} }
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
          export default {};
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

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ConversationMarkdownCache } = await import('../entry/src/main/ets/core/Markdown.ts');

test('ClientModel enforces bounded trim tiers, computerStatus peek validation, sparse metadata pruning (F08), and foreground recovery', async () => {
  const model = new ClientModel();
  try {
    model.generation = 7;
    model.profile = { id: 'p1', manager: 'm1', hubId: 'h1' };
    model.chatVisible = true;
    const scope = model.scope();

    const mkRow = (id, desktop = false) => ({
      id,
      isLinuxDesktop: () => desktop
    });

    // Obs #4: cachedComputerStatus must NOT promote expired entries and MUST delete wrong-gen/wrong-scope entries
    const validRow = mkRow('valid-1');
    const expiredRow = mkRow('expired-1');
    const wrongGenRow = mkRow('wrong-gen');
    const wrongScopeRow = mkRow('wrong-scope');
    model.computerStatusCache.set('computer:expired-1', { data: { ok: 1 }, fetchedAt: Date.now() - 60000, generation: 7, scope });
    model.computerStatusCache.set('computer:wrong-gen', { data: { ok: 2 }, fetchedAt: Date.now(), generation: 6, scope });
    model.computerStatusCache.set('computer:wrong-scope', { data: { ok: 3 }, fetchedAt: Date.now(), generation: 7, scope: 'other' });
    model.computerStatusCache.set('computer:valid-1', { data: { ok: 4 }, fetchedAt: Date.now(), generation: 7, scope });

    assert.equal(model.cachedComputerStatus(expiredRow), undefined);
    // expired-1 must remain oldest (not promoted)
    assert.equal(model.computerStatusCache.keys().next().value, 'computer:expired-1');
    // wrong-gen & wrong-scope deleted eagerly
    assert.equal(model.cachedComputerStatus(wrongGenRow), undefined);
    assert.equal(model.computerStatusCache.has('computer:wrong-gen'), false);
    assert.equal(model.cachedComputerStatus(wrongScopeRow), undefined);
    assert.equal(model.computerStatusCache.has('computer:wrong-scope'), false);
    // valid hit returns data & promotes
    assert.deepEqual(model.cachedComputerStatus(validRow), { ok: 4 });

    // Authoritative send/echo state must survive CRITICAL trimMemory(2)
    model.echoedMessages.add('echo-1');
    model.sendAttempts.set('send-1', { id: 'send-1' });

    // Expanded attachments shrink per tier
    for (let i = 0; i < 80; i++) {
      model.expandedAttachments.set(`att-${i}`, { attachmentOnly: false, history: 'h', seq: i, at: '', preview: '', images: [], files: [] });
    }

    // Moderate trim (0): prunes stale computer status, keeps valid, trims attachments to 64
    ClientModel.registerActivePaneCountProvider(() => 3);
    model.trimMemory(0);
    assert.equal(model.memoryPressureTier, 'moderate');
    assert.equal(model.memoryTrimGeneration, 1);
    assert.equal(model.computerStatusCache.has('computer:expired-1'), false);
    assert.equal(model.computerStatusCache.has('computer:valid-1'), true);
    assert.equal(model.expandedAttachments.size, 64);
    assert.ok(model.listCachedCount('transcript', 3) <= model.listCachedCount('transcript', 1));

    // F08: Sparse metadata pruning over 20,000 messages retains exact active IDs and evicts stale IDs
    model.messages = new Array(20000);
    for (let i = 0; i < 20000; i++) {
      model.messages[i] = { id: `m-${i}`, itemId: `it-${i}` };
    }
    model.messageSideRequests.set('m-5', { isSideRequest: true, cleanText: 'a' });
    model.messageSideRequests.set('it-12345', { isSideRequest: true, cleanText: 'b' });
    model.messageSideRequests.set('stale-side', { isSideRequest: true, cleanText: 'drop' });
    model.messageCardReplies.set('m-19999', { text: 'keep' });
    model.messageCardReplies.set('stale-card', { text: 'drop' });

    // F08 + R2-F05: Instrument pruneNotIn() to assert keep-set cardinality is strictly 3 (NOT 40,000)
    const keepSizes = [];
    const origSidePrune = model.messageSideRequests.pruneNotIn.bind(model.messageSideRequests);
    const origCardPrune = model.messageCardReplies.pruneNotIn.bind(model.messageCardReplies);
    model.messageSideRequests.pruneNotIn = (s) => { keepSizes.push(['side', s.size]); return origSidePrune(s); };
    model.messageCardReplies.pruneNotIn = (s) => { keepSizes.push(['card', s.size]); return origCardPrune(s); };

    model.trimMemory(1);
    assert.deepEqual(keepSizes, [['side', 3], ['card', 3]]);
    assert.equal(model.memoryPressureTier, 'low');
    assert.equal(model.computerStatusCache.size, 0);
    assert.equal(model.expandedAttachments.size, 32);
    assert.equal(model.messageSideRequests.has('m-5'), true);
    assert.equal(model.messageSideRequests.has('it-12345'), true);
    assert.equal(model.messageSideRequests.has('stale-side'), false);
    assert.equal(model.messageCardReplies.has('m-19999'), true);
    assert.equal(model.messageCardReplies.has('stale-card'), false);

    // R2-F05: Proxy-instrument model.messages to deterministically prove zero scan when both caches are empty
    model.messageSideRequests.clear();
    model.messageCardReplies.clear();
    let indexedReads = 0;
    model.messages = new Proxy(model.messages, {
      get(target, property, receiver) {
        if (typeof property === 'string' && /^\d+$/.test(property)) {
          indexedReads++;
        }
        return Reflect.get(target, property, receiver);
      }
    });
    model.trimMemory(2);
    assert.equal(indexedReads, 0, 'empty metadata caches must not scan model.messages');
    assert.equal(model.memoryPressureTier, 'critical');
    assert.equal(model.expandedAttachments.size, 16);
    assert.equal(model.echoedMessages.size, 1);
    assert.equal(model.sendAttempts.size, 1);

    // Foreground recovery resets memoryPressureTier AND lastMemoryTrimLevel so trimDocumentCache uses normal budgets
    model.activateForeground();
    assert.equal(model.memoryPressureTier, 'normal');
    const docCache = new ConversationMarkdownCache();
    for (let i = 0; i < 24; i++) docCache.parse(`paragraph ${i}`);
    assert.equal(model.trimDocumentCache(docCache, 1, true), 0);
    assert.equal(docCache.entryCount(), 24);
  } finally {
    ClientModel.registerActivePaneCountProvider(undefined);
    stopClientTimers(model);
  }
});
