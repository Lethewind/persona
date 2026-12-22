import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers } from './support/test-resources.mjs';

const backgroundMod = await import('../entry/src/main/ets/core/BackgroundActivity.ts');
const feedMod = await import('../entry/src/main/ets/core/FeedTailProtocol.ts');
const { isMeaningfulTime } = await import('../entry/src/main/ets/core/TimeRule.ts');
const { phoneWhenText } = await import('../entry/src/main/ets/core/PhoneDate.ts');

const strings = new Map();
const elements = new URL('../entry/src/main/resources/en_US/element/', import.meta.url);
for (const file of readdirSync(elements).filter((name) => name.endsWith('.json'))) {
  for (const { name, value } of JSON.parse(readFileSync(new URL(file, elements))).string || []) {
    strings.set(name, value);
  }
}

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w77cm-boundary:' + specifier, shortCircuit: true };
    if (specifier === '../core/SessionSnapshot' ||
      (context.parentURL?.endsWith('/SessionSnapshot.ts') && specifier === './TranscriptCache') ||
      (context.parentURL?.endsWith('/BotmuxSettings.ts') && (specifier === './BotmuxPresentation' || specifier === './UnreadQuietRules')) ||
      (context.parentURL?.endsWith('/WithdrawnMessages.ts') && specifier === './WireCompatibility') ||
      (context.parentURL?.endsWith('/BackgroundActivity.ts') && specifier.startsWith('.'))) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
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
      return { url: 'w77cm-boundary:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') ||
      context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/MutationStore.ets')) {
      if (['./Wire', './TodoViewWire', './IDsWire', './HubRepository', './InteractionDecision', './MutationStore', './DemoTransport', './TaskRouteCompat'].includes(specifier)) {
        return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
      }
      if (['../core/StorageOwnership', '../core/DemoRichMediaFixtures', '../core/ClientLocale', '../core/SupervisionFleet'].includes(specifier)) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: 'w77cm-boundary:' + specifier, shortCircuit: true };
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
    if (context.parentURL?.endsWith('/PhoneAgentSettings.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/AgentAttention.ets') || context.parentURL?.endsWith('/AgentViews.ets') || context.parentURL?.endsWith('/InteractionDecision.ets')) && specifier.startsWith('.')) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('w77cm-boundary:')) {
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
            async request(...args) {
              const byKey = globalThis.__w77cmByKey;
              const fn = (byKey && byKey.get(this.config?.token)) || globalThis.__w77cmRequest;
              const res = await fn(...args);
              return typeof res === 'string' ? res : JSON.stringify(res);
            }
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

const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { PhoneAgentSettings } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');
const { EndpointConfig, HubProfile, LocalStore } = await import('w77cm-boundary:../platform/HubTransport');

let nextModelTok = 1;
globalThis.__w77cmByKey = new Map();
function createModel(hubId, manager, transportFn) {
  const tok = 'tok-' + (nextModelTok++);
  globalThis.__w77cmByKey.set(tok, transportFn);
  globalThis.__w77cmRequest = transportFn;
  const model = new ClientModel();
  const profile = new HubProfile(hubId, hubId, 'https://hub.example');
  profile.hubId = hubId;
  profile.manager = manager;
  model.profile = profile;
  model.local = new LocalStore();
  model.connected = true;
  model.demo = false;
  model.repository = new HubRepository(new EndpointConfig('https://hub.example', hubId, tok, 'pin', manager));
  return model;
}

function makeMainRow(id = 'main-1', machine = 'mac-1', manager = 'mgr-a') {
  const row = ResourceRow.from({ id, session: id, machine, manager, title: 'Main', role: 'main' }, 'conversation');
  row.manager = manager;
  row.machine = machine;
  return row;
}

function createActivityPage(model, row) {
  const text = readFileSync(new URL('../entry/src/main/ets/components/PhoneBackgroundActivity.ets', import.meta.url), 'utf8');
  const plain = text.slice(text.indexOf('const VERDICT_LABELS'))
    .replace(/^  (?:@Builder (\w+)|build)\([^\n]*\) \{[\s\S]*?^  \}$/gm, '')
    .replace(/@Monitor\([^\n]*\)/g, '')
    .replace(/@(ComponentV2|Require|Param|Event|Local|Computed|Builder)\b\s*/g, '')
    .replace('export struct PhoneBackgroundActivity', 'class PhoneBackgroundActivity');
  const bindings = {
    ...backgroundMod, ...feedMod, conversationFeedPath: feedMod.buildConversationFeedPath,
    Wire, ResourceRow, reconcileBoundRows, isMeaningfulTime, phoneWhenText,
    nativeEnvironment: { reduceMotion: true }, Haptics: { tap() {} },
    Motion: { layout() {}, run(_c, _m, fn) { fn(); } },
    tr: (k) => strings.get(k) ?? k,
    Tokens: new Proxy({}, { get: () => () => 0 }), Colors: {}, HorizontalAlign: {}, TextAlign: {}, FontWeight: {}
  };
  const Page = new Function(...Object.keys(bindings), stripTypeScriptTypes(plain, { mode: 'transform' }) + '\nreturn PhoneBackgroundActivity;')(...Object.values(bindings));
  return Object.assign(new Page(), { model, row, getUIContext: () => undefined });
}

test('R2-01 & R2-02: real ClientModel projection gates on pendingStateUnknown, active interaction/tool/plan, and reprojects on WS resolution', async () => {
  const model = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const mainRow = makeMainRow('main-1', 'mac-1', 'mgr-a');
    model.mainId = 'main-1';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const patrolWithInteraction = [
      {
        id: 'ai1',
        role: 'user',
        kind: 'text',
        text: 'patrol check',
        ts: '2026-12-20T05:00:00Z',
        source: { kind: 'patrol', title: 'Health', push: 'asked' }
      },
      {
        id: 'ai2',
        role: 'assistant',
        kind: 'text',
        interaction_id: 'int-42',
        text: 'waiting on owner',
        ts: '2026-12-20T05:00:01Z'
      }
    ];

    // Before readInteractionSnapshot(), pendingStateUnknown keeps round inline!
    model.publishTranscript(patrolWithInteraction, false, true, true);
    assert.equal(model.activityRounds.length, 0, 'unknown pending state must keep round inline');

    // Load authoritative pending snapshot containing int-42 -> still inline
    model.repository.decisions = async () => [{ id: 'int-42', machine_id: 'mac-1', session_id: 'main-1', manager: 'mgr-a', status: 'open' }];
    await model.readInteractionSnapshot();
    assert.equal(model.activityRounds.length, 0, 'active interaction int-42 must keep round inline');

    // Resolve int-42 via WS event WITHOUT any transcript mutation -> immediately detaches!
    model.event(JSON.stringify({ type: 'interaction_resolved', id: 'int-42' }));
    assert.equal(model.activityRounds.length, 1, 'resolved interaction must immediately reproject and detach');
    assert.equal(model.activityRounds[0].detachCategory, 'patrol');

    // Open task_plan via feed index keeps round inline; WS closed state detaches!
    const planItems = [
      {
        id: 'pl1',
        role: 'user',
        kind: 'text',
        text: 'patrol plan',
        source: { kind: 'patrol', title: 'Health', push: 'asked' }
      },
      { id: 'pl2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-pl', tool_name: 'task_plan', tool_input: {} },
      { id: 'pl3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-pl', text: '{"plan_id":"plan-9","state":"started"}' }
    ];
    model.publishTranscript(planItems, false, true, true);
    assert.equal(model.activityRounds.length, 1);
    model.recordFeedPlans('main-1', { 'plan-9': { id: 'plan-9', conversation: 'main-1', state: 'open' } });
    assert.equal(model.activityRounds.length, 0, 'open plan-9 must keep round inline');
    model.event(JSON.stringify({ type: 'task_plan', plan: { id: 'plan-9', conversation: 'main-1', state: 'done' } }));
    assert.equal(model.activityRounds.length, 1, 'closed plan-9 must immediately detach');
  } finally {
    stopClientTimers(model);
  }
});

test('R2-05, R2-06, R2-07: managerless isolation, A->B->A & A->demo->A reset, and idle open chat live reprojection', async () => {
  const model = createModel('hub-a', '', async () => ({}));
  try {
    // R2-05: Managerless profile with rosterDefaultId 'A' opts in A; unknown manager B stays false!
    model.rosterDefaultId = 'A';
    model.acceptAssistantSettings({ manager: 'A', main_background_to_notifications: true }, false, true);
    assert.equal(model.mainBackgroundToNotificationsFor('A'), true);
    assert.equal(model.mainBackgroundToNotificationsFor('B'), false, 'unknown manager B must stay default-off');

    // R2-06: A -> B -> A clears mainBackgroundByManager (no stale opt-in revival)
    model.resetMainBackgroundState(true);
    assert.equal(model.mainBackgroundToNotificationsFor('A'), false);

    // R2-06: A -> demo -> A also clears mainBackgroundByManager
    model.acceptAssistantSettings({ manager: 'A', main_background_to_notifications: true }, false, true);
    assert.equal(model.mainBackgroundToNotificationsFor('A'), true);
    model.demo = true;
    assert.equal(model.mainBackgroundToNotificationsFor('A'), false);
    model.resetMainBackgroundState(true);
    model.demo = false;
    assert.equal(model.mainBackgroundToNotificationsFor('A'), false);

    // R2-07: Idle open Main Chat reprojects immediately on confirmed enable AND disable without transcript event
    model.profile.manager = 'A';
    const mainRow = makeMainRow('main-1', 'mac-1', 'A');
    model.mainId = 'main-1';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.rawPendingInteractionsLoaded = true;
    const patrol = [
      { id: 'p1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', title: 'P', push: 'asked' } },
      { id: 'p2', role: 'assistant', kind: 'text', text: 'ok' }
    ];
    model.publishTranscript(patrol, false, true, true);
    assert.equal(model.activityRounds.length, 0);
    model.acceptAssistantSettings({ manager: 'A', main_background_to_notifications: true }, true, false);
    assert.equal(model.activityRounds.length, 1, 'confirmed enable must reproject idle open chat');
    model.acceptAssistantSettings({ manager: 'A', main_background_to_notifications: false }, true, false);
    assert.equal(model.activityRounds.length, 0, 'confirmed disable must immediately restore inline round');
  } finally {
    stopClientTimers(model);
  }
});

test('R2-08: pre-edit parent refreshAssistantSettings GET cannot overwrite confirmed child propagation', async () => {
  let resolveParentGet;
  const parentGetP = new Promise((r) => { resolveParentGet = r; });
  const parent = createModel('hub-1', 'mgr-a', async () => parentGetP);
  const child = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    child.directoryParent = parent;
    const mainRow = makeMainRow('main-1', 'mac-1', 'mgr-a');
    parent.mainId = 'main-1';
    parent.mainMachineId = 'mac-1';
    parent.selected = mainRow;
    parent.rawPendingInteractionsLoaded = true;
    parent.publishTranscript([
      { id: 'p1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', title: 'P', push: 'asked' } },
      { id: 'p2', role: 'assistant', kind: 'text', text: 'ok' }
    ], false, true, true);

    // Start parent GET before child PUT confirms
    const getTask = parent.refreshAssistantSettings();
    // Child confirms PUT true and propagates to parent (must fence parent.assistantSettingsReadRev!)
    child.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, true, false);
    assert.equal(parent.mainBackgroundToNotificationsFor('mgr-a'), true);
    assert.equal(parent.activityRounds.length, 1);

    // Now stale pre-edit parent GET resolves with false -> must be ignored!
    resolveParentGet({ manager: 'mgr-a', main_background_to_notifications: false });
    await getTask;
    assert.equal(parent.mainBackgroundToNotificationsFor('mgr-a'), true, 'stale parent GET must not clobber confirmed child edit');
    assert.equal(parent.activityRounds.length, 1);
  } finally {
    stopClientTimers(parent);
    stopClientTimers(child);
  }
});

test('R2-09 & R2-10: strict seen acknowledgment, manager mismatch rejection, and stale-ticket markAllSeen recovery', async () => {
  let seenResponder = async () => ({});
  const model = createModel('hub-1', 'mgr-a', async (path, method) => {
    if (String(path).includes('/notifications/seen')) return seenResponder(method, path);
    return { items: [], older_cursor: '' };
  });
  try {
    // R2-09a: Response with background_seen lacking requested session must return false
    seenResponder = async () => ({ background_seen: { main_seen_at: '2026-12-20T05:00:00Z' } });
    assert.equal(await model.markBackgroundActivitySeen('main', '2026-12-20T05:00:00Z', 'main-1', 'mgr-a'), false);
    assert.equal(model.mainBackgroundSeenAt('main-1', 'mgr-a'), '');

    // R2-09b: Response with mismatched manager must be rejected before merging
    seenResponder = async () => ({ manager: 'mgr-b', background_seen: { main_seen_by_session: { 'main-1': '2026-12-20T05:00:00Z' } } });
    assert.equal(await model.markBackgroundActivitySeen('main', '2026-12-20T05:00:00Z', 'main-1', 'mgr-a'), false);
    assert.equal(model.mainBackgroundSeenAt('main-1', 'mgr-a'), '');

    // R2-09c: Matching manager + session ack succeeds
    seenResponder = async () => ({ manager: 'mgr-a', background_seen: { main_seen_by_session: { 'main-1': '2026-12-20T05:00:00Z' } } });
    assert.equal(await model.markBackgroundActivitySeen('main', '2026-12-20T05:00:00Z', 'main-1', 'mgr-a'), true);
    assert.equal(model.mainBackgroundSeenAt('main-1', 'mgr-a'), '2026-12-20T05:00:00Z');

    // R2-10: PhoneBackgroundActivity.markAllSeen surfaces failure, clears markingSeen even across ticket replacement
    const row = makeMainRow('main-2', 'mac-1', 'mgr-a');
    model.mainActivityRow = () => row;
    model.readActivityTranscript = (_row, publish) => ({
      open: async () => publish([{ id: 'r1', role: 'user', kind: 'text', text: 'patrol', ts: '2026-12-20T06:00:00Z', source: { kind: 'patrol', push: 'asked' } }], false),
      close() {},
      older: async () => {}
    });
    model.repo = () => ({ todos: async () => [], call: async (path) => seenResponder('POST', path) });
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    model.rawPendingInteractionsLoaded = true;
    const page = createActivityPage(model, row);
    await page.load();
    seenResponder = async () => { throw new Error('network'); };
    page.markAllSeen();
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(page.markSeenError, 'failed');
    assert.equal(page.error, '');
    assert.equal(page.markingSeen, false);

    // R3-11: Successful retry clears markSeenError without manual reset
    seenResponder = async () => ({ manager: 'mgr-a', background_seen: { main_seen_by_session: { 'main-2': '2026-12-20T06:00:00Z' } } });
    page.markAllSeen();
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(page.markSeenError, '', 'successful retry must clear markSeenError');
    assert.equal(page.markingSeen, false);

    // Mid-flight ticket invalidation still clears markingSeen (Rev B P2 #4)
    let releaseSeen;
    const delayedSeen = new Promise((r) => { releaseSeen = r; });
    seenResponder = async () => delayedSeen;
    page.markAllSeen();
    assert.equal(page.markingSeen, true);
    page.ticket++; // simulate ticket replacement without load() clearing the old request's finally
    releaseSeen({ background_seen: { main_seen_by_session: { 'main-2': '2026-12-20T06:00:00Z' } } });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(page.markingSeen, false, 'markingSeen must reset even if ticket was invalidated mid-flight');
  } finally {
    stopClientTimers(model);
  }
});

test('R3-06, R3-07, R3-08: mixed feed-plan transitions, stale feed vs WS done on open sheet, and distinct conversation/session IDs', async () => {
  let feedHandler = async () => ({ items: [], plans: {}, older_cursor: '' });
  const model = createModel('hub-1', 'mgr-a', async (path) => {
    if (String(path).includes('/feed')) return feedHandler();
    return {};
  });
  try {
    const mainRow = makeMainRow('conversation-42', 'mac-1', 'mgr-a');
    mainRow.session = 'session-93';
    model.mainId = 'conversation-42';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.rawPendingInteractionsLoaded = true;
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    // R3-06: Closing last plan and opening another on the same page preserves newly open plan in BOTH orders
    model.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a');
    model.recordFeedPlans('conversation-42', {
      p1: { id: 'p1', conversation: 'conversation-42', state: 'done' },
      p2: { id: 'p2', conversation: 'conversation-42', state: 'open' }
    }, 'mgr-a');
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p2'), true, 'R3-06 forward order');
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p1'), false);

    model.recordFeedPlans('conversation-42', {
      p3: { id: 'p3', conversation: 'conversation-42', state: 'open' },
      p2: { id: 'p2', conversation: 'conversation-42', state: 'done' }
    }, 'mgr-a');
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p3'), true, 'R3-06 reverse order');
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p2'), false);

    // R3-08: Distinct conversation ID (conversation-42) vs backing session ID (session-93)
    const planItems = [
      { id: 'dp1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'dp2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-dp', tool_name: 'task_plan', tool_input: {} },
      { id: 'dp3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-dp', text: '{"plan_id":"plan-9","state":"started"}' }
    ];
    model.mainActivityRow = () => mainRow;
    model.readActivityTranscript = (_row, publish) => ({
      open: async () => publish(planItems, false),
      close() {},
      older: async () => {}
    });
    // Simulate feed response with plan-9 open, then WS done BEFORE a delayed stale feed arrives
    let resolveDelayedFeed;
    const delayedFeed = new Promise((r) => { resolveDelayedFeed = r; });
    feedHandler = () => delayedFeed;
    const page = createActivityPage(model, mainRow);
    const loadTask = page.load();
    // Feed reports plan-9 open via direct ingestion before WS close
    model.recordFeedPlans('conversation-42', { 'plan-9': { id: 'plan-9', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', model.currentPlanAuthoritySeq());
    model.publishTranscript(planItems, false, true, true);
    assert.equal(model.activityRounds.length, 0, 'R3-08: open plan-9 on conversation-42 keeps round inline');

    // WS reports plan-9 done -> Main Chat AND open sheet both reproject cleanly
    model.event(JSON.stringify({ type: 'task_plan', plan: { id: 'plan-9', conversation: 'conversation-42', manager: 'mgr-a', state: 'done' } }));
    assert.equal(model.activityRounds.length, 1, 'R3-07: WS done detaches in Main Chat');
    page.rolesChanged();
    assert.equal(page.rounds.length, 1, 'R3-07: WS done updates open activity sheet without stale resurrection');

    // Now the delayed pre-WS feed arrives claiming plan-9 is still open -> must NOT resurrect plan-9!
    resolveDelayedFeed({ items: [], plans: { 'plan-9': { id: 'plan-9', conversation: 'conversation-42', state: 'open' } }, older_cursor: '' });
    await loadTask;
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('plan-9'), false, 'R3-07: stale feed must not resurrect WS-closed plan');
    assert.equal(model.activityRounds.length, 1);
    assert.equal(page.rounds.length, 1);
  } finally {
    stopClientTimers(model);
  }
});

test('R3-09: WS interaction event and failed snapshot refresh invalidate pending certainty and fence stale GETs', async () => {
  let decisionsHandler = async () => [];
  const model = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const mainRow = makeMainRow('main-9', 'mac-1', 'mgr-a');
    model.mainId = 'main-9';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    model.repository.decisions = () => decisionsHandler();

    const patrol = [
      { id: 'i1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'i2', role: 'assistant', kind: 'text', text: 'ok' }
    ];
    await model.readInteractionSnapshot();
    model.publishTranscript(patrol, false, true, true);
    assert.equal(model.activityRounds.length, 1);

    // Start an older snapshot read, then WS interaction arrives -> fences older read & fails open!
    let resolveOldRead;
    decisionsHandler = () => new Promise((r) => { resolveOldRead = r; });
    const oldTask = model.readInteractionSnapshot();
    model.event(JSON.stringify({ type: 'interaction', id: 'ix-new' }));
    assert.equal(model.activityRounds.length, 0, 'R3-09: WS interaction must immediately invalidate & keep inline');
    resolveOldRead([]);
    await oldTask;
    assert.equal(model.activityRounds.length, 0, 'R3-09: fenced older empty GET must not restore stale certainty');

    // Failed snapshot refresh keeps pending state unknown
    decisionsHandler = async () => { throw new Error('decisions_down'); };
    await assert.rejects(() => model.readInteractionSnapshot(), /decisions_down/);
    assert.equal(model.activityRounds.length, 0, 'R3-09: failed snapshot refresh must stay inline');
  } finally {
    stopClientTimers(model);
  }
});

test('R3-10: confirmed PhoneAgentSettings toggle updates ClientModel even after form.close()', async () => {
  let resolvePut;
  const putP = new Promise((r) => { resolvePut = r; });
  const model = createModel('hub-1', 'mgr-a', async (path, method) => {
    if (method === 'PUT') return putP;
    return { manager: 'mgr-a', main_background_to_notifications: false };
  });
  try {
    const mainRow = makeMainRow('main-10', 'mac-1', 'mgr-a');
    model.mainId = 'main-10';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.rawPendingInteractionsLoaded = true;
    model.publishTranscript([
      { id: 'p1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'p2', role: 'assistant', kind: 'text', text: 'ok' }
    ], false, true, true);
    assert.equal(model.activityRounds.length, 0);

    const form = new PhoneAgentSettings();
    await form.open(model, 'phone_agent_followup');
    const togglePromise = form.setOption('main_background_to_notifications', true);
    // Simulate user navigating away immediately before PUT resolves
    form.close();
    resolvePut({ manager: 'mgr-a', main_background_to_notifications: true });
    const uiReturn = await togglePromise;
    assert.equal(uiReturn, false, 'unmounted form suppresses UI toast return');
    assert.equal(model.mainBackgroundToNotificationsFor('mgr-a'), true, 'R3-10: model must still accept confirmed PUT');
    assert.equal(model.activityRounds.length, 1, 'R3-10: idle Main Chat must reproject after confirmed PUT');
  } finally {
    stopClientTimers(model);
  }
});

test('P2-R3-01, P2-R3-02, P2-R3-03: alias plan reconciliation, interaction_resolved read fence, and numeric timestamps', async () => {
  let decisionsHandler = async () => [];
  let seenCalls = [];
  const model = createModel('hub-1', 'mgr-a', async (path, method, body) => {
    if (String(path).includes('/notifications/seen')) {
      seenCalls.push({ path, method, body });
      const parsed = typeof body === 'string' ? JSON.parse(body) : (body || {});
      return { manager: 'mgr-a', background_seen: { main_seen_by_session: { [parsed.session_id || 'session-93']: parsed.observed_at } } };
    }
    return { items: [], plans: {}, older_cursor: '' };
  });
  try {
    const mainRow = makeMainRow('conversation-42', 'mac-1', 'mgr-a');
    mainRow.session = 'session-93';
    model.mainId = 'conversation-42';
    model.mainMachineId = 'mac-1';
    model.selected = mainRow;
    model.conversations = [mainRow];
    model.repository.decisions = () => decisionsHandler();
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    // P2-R3-01a: Feed opens p1 under conversation-42, legacy WS closes p1 under session-93 -> closed & fenced
    const seqBefore = model.currentPlanAuthoritySeq();
    model.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seqBefore);
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p1'), true);
    model.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p1'), false, 'P2-R3-01a: WS close under alias must clear canonical plan');
    // Delayed feed under canonical ID cannot resurrect WS-closed alias transition
    model.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seqBefore);
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p1'), false, 'P2-R3-01a: delayed feed must not resurrect p1');

    // P2-R3-01b: Reverse direction — legacy WS opens p2 under session-93, canonical closes p2 under conversation-42
    model.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p2', conversation: 'session-93', manager: 'mgr-a', state: 'open' } }));
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p2'), true);
    model.recordFeedPlans('conversation-42', { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', model.currentPlanAuthoritySeq());
    assert.equal(model.activePendingSignalsFor(mainRow).activePlanIds.has('p2'), false, 'P2-R3-01b: canonical close must clear alias-opened plan');

    // P2-R3-02: Delayed GET with open ix-42 -> WS interaction_resolved -> delayed GET resolves -> stays resolved & detached
    const openIx = [{ id: 'ix-42', machine_id: 'mac-1', session_id: 'session-93', manager: 'mgr-a', status: 'open' }];
    decisionsHandler = async () => openIx;
    await model.refreshDecisions();
    const patrol = [
      { id: 'r-ix1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r-ix2', role: 'assistant', kind: 'text', interaction_id: 'ix-42', text: 'waiting' }
    ];
    model.publishTranscript(patrol, false, true, true);
    assert.equal(model.activityRounds.length, 0);

    let resolveStaleGet;
    decisionsHandler = () => new Promise((r) => { resolveStaleGet = r; });
    const staleRefreshTask = model.refreshDecisions();
    model.event(JSON.stringify({ type: 'interaction_resolved', id: 'ix-42' }));
    assert.equal(model.activityRounds.length, 1, 'WS resolution detaches round');
    assert.equal(model.pendingDecisions.some((d) => d.id === 'ix-42'), false);
    resolveStaleGet(openIx);
    await staleRefreshTask;
    assert.equal(model.pendingDecisions.some((d) => d.id === 'ix-42'), false, 'P2-R3-02: stale GET must not resurrect ix-42 in pendingDecisions');
    assert.equal(model.activePendingSignalsFor(mainRow).activeInteractionIds.has('ix-42'), false, 'P2-R3-02: stale GET must not resurrect ix-42 in rawPendingInteractions');
    assert.equal(model.activityRounds.length, 1, 'P2-R3-02: detached projection stays stable');

    // P2-R3-03: Exclusively numeric epoch seconds & ms + mixed RFC3339Nano/numeric timestamps on PhoneBackgroundActivity
    const secTs = 1766200000;
    const msTs = 1766200500123;
    const nanoTs = '2025-12-20T03:15:00.123000009Z';
    model.mainActivityRow = () => mainRow;
    model.readActivityTranscript = (_row, publish) => ({
      open: async () => publish([
        { id: 'n1', role: 'user', kind: 'text', text: 'patrol s', ts: secTs, source: { kind: 'patrol', push: 'asked' } },
        { id: 'n2', role: 'user', kind: 'text', text: 'patrol ms', ts: msTs, source: { kind: 'patrol', push: 'asked' } }
      ], false),
      close() {},
      older: async () => {}
    });
    const page = createActivityPage(model, mainRow);
    await page.load();
    assert.equal(page.unseenCount(), 2, 'P2-R3-03: numeric seconds & ms rounds must be counted as unseen');
    assert.equal(page.latestRoundIso(), new Date(msTs).toISOString());
    page.markAllSeen();
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(page.markSeenError, '');
    assert.equal(seenCalls.length, 1);
    assert.equal(page.unseenCount(), 0, 'P2-R3-03: numeric mark-seen ack clears unseen count');

    // Mixed RFC3339Nano + numeric preserves exact nanosecond string when newer
    model.readActivityTranscript = (_row, publish) => ({
      open: async () => publish([
        { id: 'm1', role: 'user', kind: 'text', text: 'patrol mix', ts: msTs, source: { kind: 'patrol', push: 'asked' } },
        { id: 'm2', role: 'assistant', kind: 'text', text: 'ok', ts: nanoTs }
      ], false),
      close() {},
      older: async () => {}
    });
    const pageMix = createActivityPage(model, mainRow);
    await pageMix.load();
    assert.equal(pageMix.latestRoundIso(), nanoTs, 'P2-R3-03: mixed round preserves RFC3339Nano string precision');
  } finally {
    stopClientTimers(model);
  }
});

test('P2-R4-01 & P2-R4-02: backing session row precedence and sequence-aware plan reconciliation across delayed hydration', async () => {
  const modelA = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    // P2-R4-01: Both conversations AND backing sessions populated
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    modelA.mainId = 'conversation-42';
    modelA.mainMachineId = 'mac-1';
    modelA.selected = convRow;
    modelA.conversations = [convRow];
    modelA.sessions = [sessRow];
    modelA.rawPendingInteractionsLoaded = true;
    modelA.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    // Direction 1: feed opens p1 under conversation-42, WS closes p1 under session-93 (must beat backing session exact match)
    const seq0 = modelA.currentPlanAuthoritySeq();
    modelA.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seq0);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p1'), true);
    modelA.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R4-01: WS close under backing session must clear canonical plan');
    // Delayed feed under conversation-42 cannot resurrect p1
    modelA.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seq0);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R4-01: delayed feed must not resurrect p1');

    // Direction 2: WS opens p2 under session-93, feed closes p2 under conversation-42, delayed session-93 feed cannot resurrect
    modelA.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p2', conversation: 'session-93', manager: 'mgr-a', state: 'open' } }));
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p2'), true);
    const seqAfterP2 = modelA.currentPlanAuthoritySeq();
    modelA.recordFeedPlans('conversation-42', { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', seqAfterP2);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p2'), false, 'P2-R4-01: canonical close must clear alias-opened p2');
    // Delayed pre-close feed using session-93 must NOT resurrect p2
    modelA.recordFeedPlans('session-93', { p2: { id: 'p2', conversation: 'session-93', state: 'open' } }, 'mgr-a', seqAfterP2 - 1);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p2'), false, 'P2-R4-01: delayed session-93 feed must not resurrect p2');

    // Fresh feed reopening p1 after WS close stays open across subsequent unrelated reconciliation
    const freshSeq = modelA.currentPlanAuthoritySeq();
    modelA.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', freshSeq);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p1'), true, 'fresh feed reopen must stay open');
    modelA.recordFeedPlans('conversation-42', { p99: { id: 'p99', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', freshSeq);
    assert.equal(modelA.activePendingSignalsFor(convRow).activePlanIds.has('p1'), true, 'unrelated feed must not undo fresh feed reopen');
  } finally {
    stopClientTimers(modelA);
  }

  // P2-R4-02: Delayed roster hydration with conflicting alias states
  const modelB = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    modelB.conversations = [];
    modelB.sessions = [];
    modelB.selected = new ResourceRow();
    modelB.rawPendingInteractionsLoaded = true;
    modelB.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    // seq 1: WS opens p1 under session-93 BEFORE roster hydration
    modelB.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'open' } }));
    // seq 2: WS closes p1 under conversation-42 BEFORE roster hydration
    modelB.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'conversation-42', manager: 'mgr-a', state: 'done' } }));

    // Now hydrate roster with both conversation and backing session rows
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    modelB.conversations = [convRow];
    modelB.sessions = [sessRow];
    modelB.selected = convRow;

    // Immediately absent (read-only winning seq check)
    assert.equal(modelB.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R4-02: seq 2 close must beat seq 1 open immediately after hydration');

    // Unrelated feed plan triggers reconcilePlanAliasKeys('conversation-42', 'mgr-a') -> p1 must stay closed!
    modelB.recordFeedPlans('conversation-42', { p9: { id: 'p9', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', 2);
    assert.equal(modelB.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R4-02: unrelated feed reconciliation must not resurrect closed p1');
    assert.equal(modelB.activePendingSignalsFor(convRow).activePlanIds.has('p9'), true);

    // Delayed feed with observedSeq = 1 claiming p1 is open -> must stay fenced and closed!
    modelB.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', 1);
    assert.equal(modelB.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R4-02: delayed feed seq 1 must not resurrect seq 2 closed p1');
  } finally {
    stopClientTimers(modelB);
  }
});

test('P2-R5-02: total-order feed and WS plan authority across delayed alias hydration (no prior prevAuth)', async () => {
  const makeRoster = () => {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    return { convRow, sessRow };
  };

  // Case 1: Pre-hydration WS open (session-93, seq 1) -> fresh canonical feed close (conversation-42, observedSeq=1) -> hydration
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    m1.conversations = [];
    m1.sessions = [];
    m1.selected = new ResourceRow();
    m1.rawPendingInteractionsLoaded = true;
    m1.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'open' } }));
    const seq1 = m1.currentPlanAuthoritySeq();
    assert.equal(seq1, 1);
    // Fresh feed under conversation-42 (no prior prevAuth on conversation-42) closes p1 at observedSeq = 1
    m1.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', seq1);

    const { convRow, sessRow } = makeRoster();
    m1.conversations = [convRow];
    m1.sessions = [sessRow];
    m1.selected = convRow;
    assert.equal(m1.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R5-02(1): fresh canonical feed close must beat same-seq WS open immediately after hydration');
    // Unrelated feed reconciliation preserves closed tombstone
    m1.recordFeedPlans('conversation-42', { p9: { id: 'p9', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seq1);
    assert.equal(m1.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R5-02(1): unrelated reconciliation must keep p1 closed');
    assert.equal(m1.activePendingSignalsFor(convRow).activePlanIds.has('p9'), true);
    // Delayed pre-WS feed (observedSeq = 0) must not resurrect p1
    m1.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', 0);
    assert.equal(m1.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R5-02(1): delayed feed seq 0 must stay fenced');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: Pre-hydration WS close (session-93, seq 1) -> fresh canonical feed reopen (conversation-42, observedSeq=1) -> hydration
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    m2.conversations = [];
    m2.sessions = [];
    m2.selected = new ResourceRow();
    m2.rawPendingInteractionsLoaded = true;
    m2.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    const seq1 = m2.currentPlanAuthoritySeq();
    assert.equal(seq1, 1);
    m2.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', seq1);

    const { convRow, sessRow } = makeRoster();
    m2.conversations = [convRow];
    m2.sessions = [sessRow];
    m2.selected = convRow;
    assert.equal(m2.activePendingSignalsFor(convRow).activePlanIds.has('p1'), true, 'P2-R5-02(2): fresh canonical feed reopen must beat same-seq WS close immediately after hydration');
    m2.recordFeedPlans('conversation-42', { p9: { id: 'p9', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', seq1);
    assert.equal(m2.activePendingSignalsFor(convRow).activePlanIds.has('p1'), true, 'P2-R5-02(2): unrelated reconciliation must keep p1 active');
  } finally {
    stopClientTimers(m2);
  }

  // Case 3: Pre-hydration delayed feed (conversation-42, observedSeq=0, p1 open) racing newer WS close (session-93, seq 1) -> hydration
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    m3.conversations = [];
    m3.sessions = [];
    m3.selected = new ResourceRow();
    m3.rawPendingInteractionsLoaded = true;
    // seq 0 observed before WS close
    m3.recordFeedPlans('conversation-42', { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } }, 'mgr-a', 0);
    // seq 1 WS close under backing session
    m3.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));

    const { convRow, sessRow } = makeRoster();
    m3.conversations = [convRow];
    m3.sessions = [sessRow];
    m3.selected = convRow;
    assert.equal(m3.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R5-02(3): seq 1 WS close must beat observedSeq=0 delayed feed after hydration');
    m3.recordFeedPlans('conversation-42', { p9: { id: 'p9', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', 1);
    assert.equal(m3.activePendingSignalsFor(convRow).activePlanIds.has('p1'), false, 'P2-R5-02(3): unrelated reconciliation must keep p1 closed');
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R6-01: PhoneBackgroundActivity.readFeed refreshes plan authority sequence before tail fallback GET', async () => {
  const setupScenario = async (scenario) => {
    const model = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    model.mainId = 'conversation-42';
    model.mainMachineId = 'mac-1';
    model.selected = convRow;
    model.conversations = [convRow];
    model.rawPendingInteractionsLoaded = true;
    model.mainActivityRow = () => convRow;
    model.readActivityTranscript = (_row, publish) => ({
      open: async () => publish([], false),
      close() {},
      older: async () => {}
    });
    let callCount = 0;
    model.repo = () => ({
      todos: async () => [],
      call: async () => {
        callCount++;
        if (callCount === 1) {
          // Simulate WS transition arriving during the initial tail GET (before fallback GET starts)
          scenario.duringInitial(model);
          return { items: [] }; // no older_cursor / no next_cursor -> triggers fallback GET
        }
        // Fallback GET
        return scenario.duringFallback(model);
      }
    });
    const page = createActivityPage(model, convRow);
    page.owner = model;
    page.generation = model.generation;
    page.scope = model.scope();
    page.target = model.target(convRow);
    page.manager = 'mgr-a';
    page.feedTail = true;
    return { model, convRow, page, getCallCount: () => callCount };
  };

  // Scenario 1: WS close during initial tail request -> fresh fallback GET reopens p1
  const s1 = await setupScenario({
    duringInitial: (m) => m.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'conversation-42', manager: 'mgr-a', state: 'done' } })),
    duringFallback: () => ({ items: [], plans: { p1: { id: 'p1', conversation: 'conversation-42', state: 'open' } } })
  });
  try {
    await s1.page.readFeed(s1.page.ticket, '');
    assert.equal(s1.getCallCount(), 2);
    assert.equal(s1.model.activePendingSignalsFor(s1.convRow).activePlanIds.has('p1'), true, 'P2-R6-01(1): fresh fallback GET must reopen p1');
  } finally {
    stopClientTimers(s1.model);
  }

  // Scenario 2: WS open during initial tail request -> fresh fallback GET closes p2
  const s2 = await setupScenario({
    duringInitial: (m) => m.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p2', conversation: 'conversation-42', manager: 'mgr-a', state: 'open' } })),
    duringFallback: () => ({ items: [], plans: { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } } })
  });
  try {
    await s2.page.readFeed(s2.page.ticket, '');
    assert.equal(s2.getCallCount(), 2);
    assert.equal(s2.model.activePendingSignalsFor(s2.convRow).activePlanIds.has('p2'), false, 'P2-R6-01(2): fresh fallback GET must close p2');
  } finally {
    stopClientTimers(s2.model);
  }

  // Scenario 3: Newer WS close DURING fallback GET still fences stale fallback reopen of p3
  const s3 = await setupScenario({
    duringInitial: () => {},
    duringFallback: (m) => {
      m.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p3', conversation: 'conversation-42', manager: 'mgr-a', state: 'done' } }));
      return { items: [], plans: { p3: { id: 'p3', conversation: 'conversation-42', state: 'open' } } };
    }
  });
  try {
    await s3.page.readFeed(s3.page.ticket, '');
    assert.equal(s3.getCallCount(), 2);
    assert.equal(s3.model.activePendingSignalsFor(s3.convRow).activePlanIds.has('p3'), false, 'P2-R6-01(3): newer WS close during fallback must fence stale reopen');
  } finally {
    stopClientTimers(s3.model);
  }
});

test('P1-R7-01 & P2-R7-01: liveActive tail stays inline and stale todo plan_state yields to WS/feed authority', async () => {
  const model = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    model.mainId = 'conversation-42';
    model.mainMachineId = 'mac-1';
    model.selected = convRow;
    model.conversations = [convRow];
    model.sessions = [sessRow];
    model.rawPendingInteractionsLoaded = true;
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    // P1-R7-01: running=false, liveActive=true keeps eligible patrol tail inline until completion with unchanged items
    const liveItems = [
      { id: 'lv1', role: 'user', kind: 'text', text: 'patrol check', ts: '2026-12-20T07:00:00Z', source: { kind: 'patrol', title: 'Health', push: 'asked' } },
      { id: 'lv2', role: 'assistant', kind: 'text', text: 'streaming...', ts: '2026-12-20T07:00:01Z' }
    ];
    model.transcript = { liveActive: true };
    model.publishTranscript(liveItems, false, true, true);
    assert.equal(model.activityRounds.length, 0, 'P1-R7-01: liveActive tail must stay inline while running=false');

    // Sheet consistency while liveActive=true
    model.mainActivityRow = () => convRow;
    const page = createActivityPage(model, convRow);
    page.owner = model;
    page.generation = model.generation;
    page.scope = model.scope();
    page.target = model.target(convRow);
    page.manager = 'mgr-a';
    page.transcript = { liveActive: true };
    page.reprojectTranscript(liveItems, false);
    assert.equal(page.rounds.length, 0, 'P1-R7-01: activity sheet must keep liveActive tail inline');

    // Completion with unchanged items array immediately detaches
    model.transcript.liveActive = false;
    model.publishTranscript(liveItems, false, true, true);
    assert.equal(model.activityRounds.length, 1, 'P1-R7-01: completing liveActive stream with unchanged items must detach');
    page.transcript.liveActive = false;
    page.reprojectTranscript(liveItems, false);
    assert.equal(page.rounds.length, 1, 'P1-R7-01: activity sheet detaches once liveActive clears');

    // P2-R7-01: Stale todo plan_state='open' is strictly fallback when no authoritative WS/feed entry exists
    const todoP1 = ResourceRow.from({ id: 't1', conversation: 'session-93', manager: 'mgr-a', plan_id: 'p1', plan_state: 'open' }, 'todo');
    todoP1.manager = 'mgr-a';
    const todoP2 = ResourceRow.from({ id: 't2', conversation: 'conversation-42', manager: 'mgr-a', plan_id: 'p2', plan_state: 'open' }, 'todo');
    todoP2.manager = 'mgr-a';
    const todoFallback = ResourceRow.from({ id: 't3', conversation: 'session-93', manager: 'mgr-a', plan_id: 'p-fallback', plan_state: 'open' }, 'todo');
    todoFallback.manager = 'mgr-a';
    const todoOtherMgr = ResourceRow.from({ id: 't4', conversation: 'conversation-42', manager: 'mgr-b', plan_id: 'p-other-mgr', plan_state: 'open' }, 'todo');
    todoOtherMgr.manager = 'mgr-b';
    model.todos = [todoP1, todoP2, todoFallback, todoOtherMgr];

    const initialPlans = model.activePendingSignalsFor(convRow).activePlanIds;
    assert.equal(initialPlans.has('p1'), true);
    assert.equal(initialPlans.has('p2'), true);
    assert.equal(initialPlans.has('p-fallback'), true);
    assert.equal(initialPlans.has('p-other-mgr'), false, 'P2-R7-01: cross-manager todo must not leak');

    // WS closes p1 under session-93 alias -> overrides stale open todo
    model.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    const afterWsClose = model.activePendingSignalsFor(convRow).activePlanIds;
    assert.equal(afterWsClose.has('p1'), false, 'P2-R7-01: WS close must override stale open todo');
    assert.equal(afterWsClose.has('p2'), true);
    assert.equal(afterWsClose.has('p-fallback'), true);

    // Fresh feed closes p2 under canonical conversation-42 -> overrides stale open todo
    model.recordFeedPlans('conversation-42', { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', model.currentPlanAuthoritySeq());
    const afterFeedClose = model.activePendingSignalsFor(convRow).activePlanIds;
    assert.equal(afterFeedClose.has('p2'), false, 'P2-R7-01: feed close must override stale open todo');
    assert.equal(afterFeedClose.has('p-fallback'), true, 'P2-R7-01: fallback todo with no WS/feed entry stays active');
  } finally {
    stopClientTimers(model);
  }
});

test('P2-R8-01: first authoritative WS or feed closure immediately reprojects todo-blocked round & bumps pendingSignalsRev', async () => {
  // Part 1: First authoritative WS closure under alias session-93
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    m1.mainId = 'conversation-42';
    m1.mainMachineId = 'mac-1';
    m1.selected = convRow;
    m1.conversations = [convRow];
    m1.sessions = [sessRow];
    m1.rawPendingInteractionsLoaded = true;
    m1.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const todoP1 = ResourceRow.from({ id: 't1', conversation: 'session-93', manager: 'mgr-a', plan_id: 'p1', plan_state: 'open' }, 'todo');
    todoP1.manager = 'mgr-a';
    m1.todos = [todoP1];

    const planRoundP1 = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
    ];
    m1.publishTranscript(planRoundP1, false, true, true);
    assert.equal(m1.activityRounds.length, 0, 'P2-R8-01(WS): open todo fallback keeps round inline');

    m1.mainActivityRow = () => convRow;
    const page1 = createActivityPage(m1, convRow);
    page1.owner = m1;
    page1.generation = m1.generation;
    page1.scope = m1.scope();
    page1.target = m1.target(convRow);
    page1.manager = 'mgr-a';
    page1.transcript = { liveActive: false };
    page1.reprojectTranscript(planRoundP1, false);
    assert.equal(page1.rounds.length, 0, 'P2-R8-01(WS): sheet keeps round inline initially');

    const revBefore1 = m1.pendingSignalsRev;
    // First authoritative WS closure under alias session-93 (no prior WS/feed authority entry!)
    m1.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    assert.ok(m1.pendingSignalsRev > revBefore1, 'P2-R8-01(WS): pendingSignalsRev must bump on first authoritative closure');
    assert.equal(m1.activityRounds.length, 1, 'P2-R8-01(WS): Main Chat must reproject and detach immediately without manual republish');
    page1.rolesChanged();
    assert.equal(page1.rounds.length, 1, 'P2-R8-01(WS): open activity sheet updates via pendingSignalsRev monitor');
  } finally {
    stopClientTimers(m1);
  }

  // Part 2: First authoritative feed closure under canonical conversation-42
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const sessRow = ResourceRow.from({ id: 'session-93', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Session' }, 'session');
    sessRow.manager = 'mgr-a';
    sessRow.machine = 'mac-1';
    m2.mainId = 'conversation-42';
    m2.mainMachineId = 'mac-1';
    m2.selected = convRow;
    m2.conversations = [convRow];
    m2.sessions = [sessRow];
    m2.rawPendingInteractionsLoaded = true;
    m2.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const todoP2 = ResourceRow.from({ id: 't2', conversation: 'conversation-42', manager: 'mgr-a', plan_id: 'p2', plan_state: 'open' }, 'todo');
    todoP2.manager = 'mgr-a';
    m2.todos = [todoP2];

    const planRoundP2 = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p2', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p2', text: '{"plan_id":"p2","state":"done"}' }
    ];
    m2.publishTranscript(planRoundP2, false, true, true);
    assert.equal(m2.activityRounds.length, 0, 'P2-R8-01(Feed): open todo fallback keeps round inline');

    m2.mainActivityRow = () => convRow;
    const page2 = createActivityPage(m2, convRow);
    page2.owner = m2;
    page2.generation = m2.generation;
    page2.scope = m2.scope();
    page2.target = m2.target(convRow);
    page2.manager = 'mgr-a';
    page2.transcript = { liveActive: false };
    page2.reprojectTranscript(planRoundP2, false);
    assert.equal(page2.rounds.length, 0, 'P2-R8-01(Feed): sheet keeps round inline initially');

    const revBefore2 = m2.pendingSignalsRev;
    // First authoritative feed closure under canonical conversation-42 (no prior WS/feed authority entry!)
    m2.recordFeedPlans('conversation-42', { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', m2.currentPlanAuthoritySeq());
    assert.ok(m2.pendingSignalsRev > revBefore2, 'P2-R8-01(Feed): pendingSignalsRev must bump on first authoritative closure');
    assert.equal(m2.activityRounds.length, 1, 'P2-R8-01(Feed): Main Chat must reproject and detach immediately without manual republish');
    page2.rolesChanged();
    assert.equal(page2.rounds.length, 1, 'P2-R8-01(Feed): open activity sheet updates via pendingSignalsRev monitor');
  } finally {
    stopClientTimers(m2);
  }
});

test('P2-R9-01: PhoneBackgroundActivity.readTasks uses fenced ClientModel.refreshTodosSnapshot for transcript-first, todo-first, and stale-fetch races', async () => {
  const makeConvRow = () => {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    return convRow;
  };
  const makeOpenTodo = (id, planId, conv = 'session-93') => {
    const t = ResourceRow.from({ id, conversation: conv, manager: 'mgr-a', plan_id: planId, plan_state: 'open' }, 'todo');
    t.manager = 'mgr-a';
    return t;
  };

  // Case 1: Transcript-first, then readTasks() resolves with fresh open todo p1 -> both stay inline until WS closure
  const m1 = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    m1.mainId = 'conversation-42';
    m1.mainMachineId = 'mac-1';
    m1.selected = convRow;
    m1.conversations = [convRow];
    m1.todos = [];
    m1.rawPendingInteractionsLoaded = true;
    m1.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const planRoundP1 = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
    ];
    let resolveTodos;
    const todosP = new Promise((r) => { resolveTodos = r; });
    const repo = {
      todos: () => todosP,
      call: async () => ({ items: [], older_cursor: '' })
    };
    m1.repository = repo;
    m1.mainActivityRow = () => convRow;
    m1.readActivityTranscript = (_row, publish) => ({
      open: async () => {
        m1.publishTranscript(planRoundP1, false, true, true);
        publish(planRoundP1, false);
      },
      close() {},
      older: async () => {}
    });

    const revBefore = m1.pendingSignalsRev;
    const page = createActivityPage(m1, convRow);
    const loadTask = page.load();
    await new Promise((r) => setTimeout(r, 5));
    // Transcript landed before todos resolved: initially detached
    assert.equal(m1.activityRounds.length, 1);
    assert.equal(page.rounds.length, 1);

    resolveTodos([makeOpenTodo('t-p1', 'p1', 'session-93')]);
    await loadTask;
    assert.equal(m1.todos.length, 1, 'P2-R9-01(1): model.todos updated through shared refreshTodosSnapshot');
    assert.equal(page.taskRows.length, 1);
    assert.ok(m1.pendingSignalsRev > revBefore, 'P2-R9-01(1): pendingSignalsRev incremented');
    assert.equal(m1.activityRounds.length, 0, 'P2-R9-01(1): fresh open todo pulls Main Chat round back inline');
    assert.equal(page.rounds.length, 0, 'P2-R9-01(1): fresh open todo pulls activity sheet round back inline');

    // Authoritative WS closure still supersedes fresh todo fallback
    m1.event(JSON.stringify({ type: 'task_plan', plan: { id: 'p1', conversation: 'session-93', manager: 'mgr-a', state: 'done' } }));
    assert.equal(m1.activityRounds.length, 1);
    page.rolesChanged();
    assert.equal(page.rounds.length, 1);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: Todo-first, then transcript completes -> stays inline until authoritative feed closure
  const m2 = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    m2.mainId = 'conversation-42';
    m2.mainMachineId = 'mac-1';
    m2.selected = convRow;
    m2.conversations = [convRow];
    m2.todos = [];
    m2.rawPendingInteractionsLoaded = true;
    m2.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const planRoundP2 = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p2', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p2', text: '{"plan_id":"p2","state":"done"}' }
    ];
    let emitTranscript;
    Object.assign(m2.repository, {
      todos: async () => [makeOpenTodo('t-p2', 'p2', 'conversation-42')],
      call: async () => ({ items: [], older_cursor: '' })
    });
    m2.mainActivityRow = () => convRow;
    m2.readActivityTranscript = (_row, publish) => ({
      open: async () => { emitTranscript = publish; },
      close() {},
      older: async () => {}
    });

    const page = createActivityPage(m2, convRow);
    await page.load();
    assert.equal(m2.todos.length, 1);
    m2.publishTranscript(planRoundP2, false, true, true);
    emitTranscript(planRoundP2, false);
    assert.equal(m2.activityRounds.length, 0, 'P2-R9-01(2): todo-first keeps Main Chat inline');
    assert.equal(page.rounds.length, 0, 'P2-R9-01(2): todo-first keeps sheet inline');

    m2.recordFeedPlans('conversation-42', { p2: { id: 'p2', conversation: 'conversation-42', state: 'done' } }, 'mgr-a', m2.currentPlanAuthoritySeq());
    assert.equal(m2.activityRounds.length, 1);
    page.rolesChanged();
    assert.equal(page.rounds.length, 1);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3: Stale todo fetch cannot overwrite a newer snapshot after todoRead.change bumps
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let resolveStale;
    let callIdx = 0;
    Object.assign(m3.repository, {
      todos: () => {
        callIdx++;
        if (callIdx === 1) return new Promise((r) => { resolveStale = r; });
        return Promise.resolve([makeOpenTodo('t-new', 'p-new', 'conversation-42')]);
      }
    });
    const staleTask = m3.refreshTodosSnapshot(true);
    // Simulate WS todo invalidation + newer snapshot landing
    m3.event(JSON.stringify({ type: 'todo', id: 't-new' }));
    const freshRows = await m3.refreshTodosSnapshot(true);
    assert.equal(freshRows[0]?.id, 't-new');
    // Stale first fetch resolves with old open todo -> must be ignored!
    resolveStale([makeOpenTodo('t-stale', 'p-stale', 'conversation-42')]);
    await staleTask;
    assert.equal(m3.todos.length, 1);
    assert.equal(m3.todos[0].id, 't-new', 'P2-R9-01(3): stale todo fetch must not overwrite newer snapshot');
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R10-01: listResources(todo) shares todoRead.change fence with refreshTodosSnapshot in both race directions', async () => {
  const makeConvRow = () => {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    return convRow;
  };
  const makeOpenTodo = (id, planId) => {
    const t = ResourceRow.from({ id, conversation: 'conversation-42', manager: 'mgr-a', plan_id: planId, plan_state: 'open' }, 'todo');
    t.manager = 'mgr-a';
    return t;
  };
  const planRound = [
    { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
    { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
    { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
  ];

  // Direction 1: stale empty listResources('todo') vs newer open p1 snapshot
  const m1 = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    m1.mainId = 'conversation-42';
    m1.mainMachineId = 'mac-1';
    m1.selected = convRow;
    m1.conversations = [convRow];
    m1.todos = [];
    m1.rawPendingInteractionsLoaded = true;
    m1.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    m1.publishTranscript(planRound, false, true, true);
    assert.equal(m1.activityRounds.length, 1);

    m1.mainActivityRow = () => convRow;
    const page1 = createActivityPage(m1, convRow);
    page1.owner = m1;
    page1.generation = m1.generation;
    page1.scope = m1.scope();
    page1.target = m1.target(convRow);
    page1.manager = 'mgr-a';
    page1.transcript = { liveActive: false };
    page1.reprojectTranscript(planRound, false);
    assert.equal(page1.rounds.length, 1);

    let resolveGetA;
    let calls = 0;
    Object.assign(m1.repository, {
      todos: () => {
        calls++;
        if (calls === 1) return new Promise((r) => { resolveGetA = r; });
        return Promise.resolve([makeOpenTodo('t-p1', 'p1')]);
      }
    });
    const listTask = m1.listResources('todo');
    m1.event(JSON.stringify({ type: 'todo', id: 't-p1' }));
    await m1.refreshTodosSnapshot(true);
    assert.equal(m1.todos.length, 1);
    assert.equal(m1.activityRounds.length, 0, 'P2-R10-01(1): fresh open p1 pulls Main Chat inline');
    page1.rolesChanged();
    assert.equal(page1.rounds.length, 0, 'P2-R10-01(1): open sheet reflects inline p1');

    resolveGetA([]);
    await listTask;
    assert.equal(m1.todos.length, 1, 'P2-R10-01(1): stale empty listResources must not overwrite newer p1');
    assert.equal(m1.todos[0].id, 't-p1');
    assert.equal(m1.activityRounds.length, 0, 'P2-R10-01(1): Main Chat stays inline after stale empty listResources');
    page1.rolesChanged();
    assert.equal(page1.rounds.length, 0, 'P2-R10-01(1): sheet stays consistent');
  } finally {
    stopClientTimers(m1);
  }

  // Direction 2: reverse — stale open p1 listResources('todo') vs newer empty snapshot
  const m2 = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    m2.mainId = 'conversation-42';
    m2.mainMachineId = 'mac-1';
    m2.selected = convRow;
    m2.conversations = [convRow];
    m2.todos = [makeOpenTodo('t-p1', 'p1')];
    m2.rawPendingInteractionsLoaded = true;
    m2.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    m2.publishTranscript(planRound, false, true, true);
    assert.equal(m2.activityRounds.length, 0);

    m2.mainActivityRow = () => convRow;
    const page2 = createActivityPage(m2, convRow);
    page2.owner = m2;
    page2.generation = m2.generation;
    page2.scope = m2.scope();
    page2.target = m2.target(convRow);
    page2.manager = 'mgr-a';
    page2.transcript = { liveActive: false };
    page2.reprojectTranscript(planRound, false);
    assert.equal(page2.rounds.length, 0);

    let resolveGetA;
    let calls = 0;
    Object.assign(m2.repository, {
      todos: () => {
        calls++;
        if (calls === 1) return new Promise((r) => { resolveGetA = r; });
        return Promise.resolve([]);
      }
    });
    const listTask = m2.listResources('todo');
    m2.event(JSON.stringify({ type: 'todo', id: 't-p1' }));
    await m2.refreshTodosSnapshot(true);
    assert.equal(m2.todos.length, 0);
    assert.equal(m2.activityRounds.length, 1, 'P2-R10-01(2): fresh empty snapshot detaches round');

    resolveGetA([makeOpenTodo('t-stale-p1', 'p1')]);
    await listTask;
    assert.equal(m2.todos.length, 0, 'P2-R10-01(2): stale open p1 listResources must not resurrect todo');
    assert.equal(m2.activityRounds.length, 1, 'P2-R10-01(2): Main Chat stays detached');
    page2.rolesChanged();
    assert.equal(page2.rounds.length, 1, 'P2-R10-01(2): sheet stays consistent');
  } finally {
    stopClientTimers(m2);
  }
});

test('P2-R11-01: deleteResource(todo) bumps todoRead.change so post-delete refresh does not reuse pre-delete GET', async () => {
  const model = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    const todoP1 = ResourceRow.from({ id: 't-p1', conversation: 'conversation-42', manager: 'mgr-a', plan_id: 'p1', plan_state: 'open' }, 'todo');
    todoP1.manager = 'mgr-a';
    model.mainId = 'conversation-42';
    model.mainMachineId = 'mac-1';
    model.selected = convRow;
    model.conversations = [convRow];
    model.todos = [todoP1];
    model.rawPendingInteractionsLoaded = true;
    model.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);

    const planRound = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
    ];
    model.publishTranscript(planRound, false, true, true);
    assert.equal(model.activityRounds.length, 0);

    model.mainActivityRow = () => convRow;
    const page = createActivityPage(model, convRow);
    page.owner = model;
    page.generation = model.generation;
    page.scope = model.scope();
    page.target = model.target(convRow);
    page.manager = 'mgr-a';
    page.transcript = { liveActive: false };
    page.reprojectTranscript(planRound, false);
    assert.equal(page.rounds.length, 0);

    let resolvePreDelete;
    let todosCalls = 0;
    let removed = false;
    Object.assign(model.repository, {
      remove: async (row) => {
        assert.equal(row.id, 't-p1');
        removed = true;
      },
      todos: () => {
        todosCalls++;
        if (todosCalls === 1) return new Promise((r) => { resolvePreDelete = r; });
        return Promise.resolve([]);
      }
    });

    // Overlapping pre-delete GET starts (no WS event at any step)
    const preDeleteTask = model.refreshTodosSnapshot(true);
    const deleted = await model.deleteResource(todoP1);
    assert.equal(deleted, true);
    assert.equal(removed, true);
    assert.equal(todosCalls, 2, 'P2-R11-01: deleteResource must issue a fresh post-delete GET instead of reusing pre-delete GET');
    assert.equal(model.todos.length, 0);
    assert.equal(model.resourceRows.length, 0);
    assert.equal(model.activityRounds.length, 1, 'P2-R11-01: Main Chat detaches immediately after post-delete empty snapshot');
    page.rolesChanged();
    assert.equal(page.rounds.length, 1, 'P2-R11-01: activity sheet updates consistently');

    // Delayed pre-delete GET resolves with deleted open todo -> must NOT resurrect!
    resolvePreDelete([todoP1]);
    await preDeleteTask;
    assert.equal(model.todos.length, 0, 'P2-R11-01: delayed pre-delete GET must not resurrect deleted todo');
    assert.equal(model.resourceRows.length, 0);
    assert.equal(model.activityRounds.length, 1, 'P2-R11-01: Main Chat stays detached');
    page.rolesChanged();
    assert.equal(page.rounds.length, 1, 'P2-R11-01: activity sheet stays detached');
  } finally {
    stopClientTimers(model);
  }
});

test('P2-R12-01: concurrent WS todo invalidation keeps resourceRows atomically synced and prevents view-switch overwrite', async () => {
  const makeConvRow = () => {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    return convRow;
  };
  const planRound = [
    { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
    { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
    { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
  ];

  // Part 1: Post-delete WS invalidation supersession keeps BOTH todos and resourceRows empty without redundant GET #3
  const m1 = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    const todoP1 = ResourceRow.from({ id: 't-p1', conversation: 'conversation-42', manager: 'mgr-a', plan_id: 'p1', plan_state: 'open' }, 'todo');
    todoP1.manager = 'mgr-a';
    m1.mainId = 'conversation-42';
    m1.mainMachineId = 'mac-1';
    m1.selected = convRow;
    m1.conversations = [convRow];
    m1.todos = [todoP1];
    m1.resourceRows = [todoP1];
    m1.rawPendingInteractionsLoaded = true;
    m1.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    m1.publishTranscript(planRound, false, true, true);
    assert.equal(m1.activityRounds.length, 0);

    m1.mainActivityRow = () => convRow;
    const page = createActivityPage(m1, convRow);
    page.owner = m1;
    page.generation = m1.generation;
    page.scope = m1.scope();
    page.target = m1.target(convRow);
    page.manager = 'mgr-a';
    page.transcript = { liveActive: false };
    page.reprojectTranscript(planRound, false);
    assert.equal(page.rounds.length, 0);

    let resolveGet1;
    let todosCalls = 0;
    Object.assign(m1.repository, {
      remove: async () => {},
      todos: () => {
        todosCalls++;
        if (todosCalls === 1) return new Promise((r) => { resolveGet1 = r; });
        return Promise.resolve([]);
      }
    });

    const deleteTask = m1.deleteResource(todoP1);
    await new Promise((r) => setTimeout(r, 5));
    // WS invalidation arrives while post-delete GET #1 is held pending
    m1.event(JSON.stringify({ type: 'todo', id: 't-p1' }));
    // Newer authoritative empty snapshot completes as GET #2
    await m1.refreshTodosSnapshot(true);
    assert.equal(todosCalls, 2);
    assert.equal(m1.todos.length, 0);
    assert.equal(m1.resourceRows.length, 0, 'P2-R12-01(1): resourceRows must sync with accepted replacement todo snapshot');
    assert.equal(m1.activityRounds.length, 1);
    page.rolesChanged();
    assert.equal(page.rounds.length, 1);

    // Release superseded GET #1 with deleted open todo -> both lists stay empty and no GET #3 needed
    resolveGet1([todoP1]);
    assert.equal(await deleteTask, true);
    assert.equal(todosCalls, 2, 'P2-R12-01(1): deleteResource must reuse already-authoritative snapshot without redundant GET #3');
    assert.equal(m1.todos.length, 0);
    assert.equal(m1.resourceRows.length, 0, 'P2-R12-01(1): resourceRows stays empty after superseded GET #1 releases');
    assert.equal(m1.activityRounds.length, 1);
    page.rolesChanged();
    assert.equal(page.rounds.length, 1);
  } finally {
    stopClientTimers(m1);
  }

  // Part 2: Switching active resource view from todo to knowledge prevents delayed todo refresh from overwriting resourceRows
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const todoP1 = ResourceRow.from({ id: 't-p1', conversation: 'conversation-42', manager: 'mgr-a', plan_id: 'p1', plan_state: 'open' }, 'todo');
    todoP1.manager = 'mgr-a';
    const knowledgeK1 = ResourceRow.from({ id: 'k-1', manager: 'mgr-a', title: 'Doc 1' }, 'knowledge');
    knowledgeK1.manager = 'mgr-a';
    let resolveTodo;
    Object.assign(m2.repository, {
      todos: () => new Promise((r) => { resolveTodo = r; }),
      knowledge: async () => [knowledgeK1]
    });

    const todoTask = m2.listResources('todo');
    await m2.listResources('knowledge');
    assert.equal(m2.resourceRows.length, 1);
    assert.equal(m2.resourceRows[0].id, 'k-1');

    resolveTodo([todoP1]);
    await todoTask;
    assert.equal(m2.todos.length, 1, 'P2-R12-01(2): model.todos still receives fresh todo snapshot');
    assert.equal(m2.todos[0].id, 't-p1');
    assert.equal(m2.resourceRows.length, 1, 'P2-R12-01(2): delayed todo refresh must not overwrite knowledge resourceRows');
    assert.equal(m2.resourceRows[0].id, 'k-1');
  } finally {
    stopClientTimers(m2);
  }
});

test('P2-R13-01 & P2-R13-02: searchKnowledge busy handoff and originListSeq mutation guard', async () => {
  const makeConvRow = () => {
    const convRow = ResourceRow.from({ id: 'conversation-42', session_id: 'session-93', machine: 'mac-1', manager: 'mgr-a', title: 'Main', role: 'main' }, 'conversation');
    convRow.manager = 'mgr-a';
    convRow.machine = 'mac-1';
    return convRow;
  };
  const makeRow = (id, kind, extra = {}) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', ...extra }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R13-01(A): search finishes BEFORE superseded list GET resolves -> busy clears and stays false
  const ma = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let resolveList;
    const kRow = makeRow('k-search', 'knowledge', { title: 'Found' });
    Object.assign(ma.repository, {
      todos: () => new Promise((r) => { resolveList = r; }),
      knowledge: async () => [kRow]
    });
    const listTask = ma.listResources('todo');
    assert.equal(ma.busy, true);
    await ma.searchKnowledge('q');
    assert.equal(ma.busy, false, 'P2-R13-01(A): searchKnowledge clears inherited resource-list busy');
    assert.equal(ma.resourceRows[0]?.id, 'k-search');
    resolveList([makeRow('t-old', 'todo')]);
    await listTask;
    assert.equal(ma.busy, false);
    assert.equal(ma.resourceRows[0]?.id, 'k-search');
  } finally {
    stopClientTimers(ma);
  }

  // P2-R13-01(B): list GET finishes BEFORE search resolves -> busy remains true until search resolves
  const mb = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let resolveList;
    let resolveSearch;
    const kRow = makeRow('k-late', 'knowledge', { title: 'Late' });
    Object.assign(mb.repository, {
      todos: () => new Promise((r) => { resolveList = r; }),
      knowledge: () => new Promise((r) => { resolveSearch = r; })
    });
    const listTask = mb.listResources('todo');
    const searchTask = mb.searchKnowledge('q');
    assert.equal(mb.busy, true);
    resolveList([makeRow('t-old', 'todo')]);
    await listTask;
    assert.equal(mb.busy, true, 'P2-R13-01(B): busy remains true while superseding search is still pending');
    resolveSearch([kRow]);
    await searchTask;
    assert.equal(mb.busy, false, 'P2-R13-01(B): busy clears when superseding search resolves');
  } finally {
    stopClientTimers(mb);
  }

  // P2-R13-01(C): search rejection still clears inherited busy state
  const mc = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let resolveList;
    Object.assign(mc.repository, {
      todos: () => new Promise((r) => { resolveList = r; }),
      knowledge: async () => { throw new Error('search_boom'); }
    });
    const listTask = mc.listResources('todo');
    assert.equal(mc.busy, true);
    await mc.searchKnowledge('q');
    assert.equal(mc.busy, false, 'P2-R13-01(C): rejected search still clears inherited busy');
    resolveList([]);
    await listTask;
    assert.equal(mc.busy, false);
  } finally {
    stopClientTimers(mc);
  }

  // P2-R13-01(D): unrelated busy (not owned by listResources) is NOT cleared by searchKnowledge
  const md = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    md.busy = true;
    Object.assign(md.repository, { knowledge: async () => [] });
    await md.searchKnowledge('q');
    assert.equal(md.busy, true, 'P2-R13-01(D): unrelated busy must stay true');
  } finally {
    stopClientTimers(md);
  }

  // P2-R13-02(1): delayed DELETE vs newer knowledge view
  const mDel = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const convRow = makeConvRow();
    const todoP1 = makeRow('t-p1', 'todo', { conversation: 'conversation-42', plan_id: 'p1', plan_state: 'open' });
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    mDel.mainId = 'conversation-42';
    mDel.mainMachineId = 'mac-1';
    mDel.selected = convRow;
    mDel.conversations = [convRow];
    mDel.todos = [todoP1];
    mDel.resourceRows = [todoP1];
    mDel.rawPendingInteractionsLoaded = true;
    mDel.acceptAssistantSettings({ manager: 'mgr-a', main_background_to_notifications: true }, false, true);
    const planRound = [
      { id: 'r1', role: 'user', kind: 'text', text: 'patrol', source: { kind: 'patrol', push: 'asked' } },
      { id: 'r2', role: 'assistant', kind: 'tool_use', tool_use_id: 'tu-p1', tool_name: 'task_plan', tool_input: {} },
      { id: 'r3', role: 'user', kind: 'tool_result', tool_use_id: 'tu-p1', text: '{"plan_id":"p1","state":"done"}' }
    ];
    mDel.publishTranscript(planRound, false, true, true);
    mDel.mainActivityRow = () => convRow;
    const page = createActivityPage(mDel, convRow);
    page.owner = mDel;
    page.generation = mDel.generation;
    page.scope = mDel.scope();
    page.target = mDel.target(convRow);
    page.manager = 'mgr-a';
    page.transcript = { liveActive: false };
    page.reprojectTranscript(planRound, false);

    let resolveRemove;
    Object.assign(mDel.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      knowledge: async () => [k1],
      todos: async () => []
    });
    const delTask = mDel.deleteResource(todoP1);
    await mDel.listResources('knowledge');
    assert.equal(mDel.resourceRows[0]?.id, 'k-1');
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.equal(mDel.todos.length, 0, 'P2-R13-02(1): todos reflects post-delete empty snapshot');
    assert.equal(mDel.activityRounds.length, 1, 'P2-R13-02(1): Main Chat detaches after delete');
    page.rolesChanged();
    assert.equal(page.rounds.length, 1, 'P2-R13-02(1): sheet reflects delete');
    assert.equal(mDel.resourceRows[0]?.id, 'k-1', 'P2-R13-02(1): delayed delete must not reclaim knowledge resourceRows');
    await mDel.refreshTodosSnapshot(true);
    assert.equal(mDel.resourceRows[0]?.id, 'k-1', 'P2-R13-02(1): subsequent background todo refresh preserves knowledge view');
  } finally {
    stopClientTimers(mDel);
  }

  // P2-R13-02(2): delayed PUT vs newer inbox view
  const mPut = createModel('hub-1', 'mgr-a', async () => ({ items: [] }));
  try {
    const todoP1 = makeRow('t-p1', 'todo', { title: 'Old' });
    const todoUpdated = makeRow('t-p1', 'todo', { title: 'Updated' });
    const in1 = makeRow('in-1', 'inbox', { title: 'Inbox 1' });
    mPut.todos = [todoP1];
    mPut.resourceRows = [todoP1];
    let resolveSave;
    Object.assign(mPut.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      inbox: async () => [in1],
      todos: async () => [todoUpdated]
    });
    const saveTask = mPut.saveResource(todoP1, 'Updated', '', false);
    await mPut.listResources('inbox');
    assert.equal(mPut.resourceRows[0]?.id, 'in-1');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.equal(mPut.todos[0]?.title, 'Updated', 'P2-R13-02(2): todos reflects updated snapshot');
    assert.equal(mPut.resourceRows[0]?.id, 'in-1', 'P2-R13-02(2): delayed PUT must not reclaim inbox resourceRows');
    await mPut.refreshTodosSnapshot(true);
    assert.equal(mPut.resourceRows[0]?.id, 'in-1', 'P2-R13-02(2): subsequent background todo refresh preserves inbox view');
  } finally {
    stopClientTimers(mPut);
  }
});

test('P2-R14-01 & P2-R14-02: reset releases resourceListBusy and superseded mutations survive post-write todo read failures', async () => {
  const makeRow = (id, kind, extra = {}) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', ...extra }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R14-01(1): Pending listResources('todo') -> useDemo() -> busy clears immediately and stays cleared after stale GET resolves
  const mReset = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let resolveList;
    Object.assign(mReset.repository, { todos: () => new Promise((r) => { resolveList = r; }) });
    const listTask = mReset.listResources('todo');
    assert.equal(mReset.busy, true);
    mReset.useDemo();
    assert.equal(mReset.busy, false, 'P2-R14-01(1): useDemo reset must immediately release resource-list busy');
    resolveList([makeRow('t-old', 'todo')]);
    await listTask;
    assert.equal(mReset.busy, false, 'P2-R14-01(1): stale completion must keep busy false');
  } finally {
    stopClientTimers(mReset);
  }

  // P2-R14-01(2): resetPendingSignalState without resourceListBusy preserves unrelated busy state
  const mUnrel = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    mUnrel.busy = true;
    mUnrel.resetPendingSignalState(false);
    assert.equal(mUnrel.busy, true, 'P2-R14-01(2): reset must preserve unrelated busy owner');
  } finally {
    stopClientTimers(mUnrel);
  }

  // P2-R14-02(1): Delayed DELETE -> newer knowledge view -> DELETE succeeds -> rejected todos GET -> returns true & keeps knowledge view
  const mDelErr = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const todoP1 = makeRow('t-p1', 'todo', { title: 'P1' });
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    mDelErr.todos = [todoP1];
    mDelErr.resourceRows = [todoP1];
    let resolveRemove;
    let todosCalls = 0;
    Object.assign(mDelErr.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      knowledge: async () => [k1],
      todos: async () => {
        todosCalls++;
        if (todosCalls === 1) throw new Error('transient_todos_err');
        return [];
      }
    });
    const delTask = mDelErr.deleteResource(todoP1);
    await mDelErr.listResources('knowledge');
    assert.equal(mDelErr.resourceRows[0]?.id, 'k-1');
    const changeBefore = mDelErr.todoRead.change;
    resolveRemove(undefined);
    assert.equal(await delTask, true, 'P2-R14-02(1): acknowledged DELETE must still return true when post-write todos GET rejects');
    assert.ok(mDelErr.todoRead.change > changeBefore, 'P2-R14-02(1): todoRead.change invalidation remains intact');
    assert.equal(mDelErr.resourceRows[0]?.id, 'k-1', 'P2-R14-02(1): newer knowledge view preserved');
    // Recovery refresh succeeds and updates todos while preserving knowledge view
    await mDelErr.refreshTodosSnapshot(true);
    assert.equal(mDelErr.todos.length, 0);
    assert.equal(mDelErr.resourceRows[0]?.id, 'k-1');
  } finally {
    stopClientTimers(mDelErr);
  }

  // P2-R14-02(2): Delayed PUT -> newer inbox view -> PUT succeeds -> rejected todos GET -> returns true & keeps inbox view
  const mPutErr = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const todoP1 = makeRow('t-p1', 'todo', { title: 'Old' });
    const in1 = makeRow('in-1', 'inbox', { title: 'Inbox 1' });
    mPutErr.todos = [todoP1];
    mPutErr.resourceRows = [todoP1];
    let resolveSave;
    Object.assign(mPutErr.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      inbox: async () => [in1],
      todos: async () => { throw new Error('transient_todos_err'); }
    });
    const saveTask = mPutErr.saveResource(todoP1, 'Updated', '', false);
    await mPutErr.listResources('inbox');
    assert.equal(mPutErr.resourceRows[0]?.id, 'in-1');
    resolveSave(undefined);
    assert.equal(await saveTask, true, 'P2-R14-02(2): acknowledged PUT must still return true when post-write todos GET rejects');
    assert.equal(mPutErr.resourceRows[0]?.id, 'in-1', 'P2-R14-02(2): newer inbox view preserved');
  } finally {
    stopClientTimers(mPutErr);
  }
});

test('P2-R15-01: unified post-mutation reconciliation covers same-kind races, search preservation, cross-kind ownership, and error isolation', async () => {
  const makeRow = (id, kind, extra = {}) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', ...extra }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // 1. Delayed knowledge DELETE vs newer same-kind GET completing BEFORE delete ack
  const mBefore = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    mBefore.resourceRows = [k1];
    mBefore.knowledge = [k1];
    let resolveRemove;
    let deleted = false;
    Object.assign(mBefore.repository, {
      remove: () => new Promise((r) => { resolveRemove = () => { deleted = true; r(undefined); }; }),
      knowledge: async () => (deleted ? [] : [k1])
    });
    const delTask = mBefore.deleteResource(k1);
    // Newer same-kind GET completes BEFORE delete ack with pre-delete [k-1]
    await mBefore.listResources('knowledge');
    assert.equal(mBefore.resourceRows.length, 1);
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.equal(mBefore.resourceRows.length, 0, 'P2-R15-01(1): post-delete refresh must clear k-1 after pre-delete GET completed');
  } finally {
    stopClientTimers(mBefore);
  }

  // 2. Delayed knowledge DELETE vs newer same-kind GET completing AFTER delete ack
  const mAfter = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    mAfter.resourceRows = [k1];
    let resolveRemove;
    let resolveStaleGet;
    let getCalls = 0;
    Object.assign(mAfter.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      knowledge: () => {
        getCalls++;
        if (getCalls === 1) return new Promise((r) => { resolveStaleGet = r; });
        return Promise.resolve([]);
      }
    });
    const delTask = mAfter.deleteResource(k1);
    const staleListTask = mAfter.listResources('knowledge');
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.equal(mAfter.resourceRows.length, 0);
    // Stale pre-delete GET resolves AFTER delete ack -> must be fenced!
    resolveStaleGet([k1]);
    await staleListTask;
    assert.equal(mAfter.resourceRows.length, 0, 'P2-R15-01(2): stale pre-delete GET must not resurrect k-1');
  } finally {
    stopClientTimers(mAfter);
  }

  // 3. Equivalent inbox PUT and knowledge PUT (saveKnowledge) racing newer same-kind pre-mutation GET
  const mInboxPut = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldIn = makeRow('in-1', 'inbox', { title: 'Old' });
    const newIn = makeRow('in-1', 'inbox', { title: 'New' });
    mInboxPut.resourceRows = [oldIn];
    let resolveSave;
    let saved = false;
    Object.assign(mInboxPut.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => (saved ? [newIn] : [oldIn])
    });
    const saveTask = mInboxPut.saveResource(oldIn, 'New', '', false);
    await mInboxPut.listResources('inbox');
    assert.equal(mInboxPut.resourceRows[0]?.title, 'Old');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.equal(mInboxPut.resourceRows[0]?.title, 'New', 'P2-R15-01(3): inbox PUT reconciles newer same-kind GET');
  } finally {
    stopClientTimers(mInboxPut);
  }

  const mKnowPut = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeRow('k-1', 'knowledge', { title: 'Old', tags: 'a' });
    const newK = makeRow('k-1', 'knowledge', { title: 'Old', tags: 'b' });
    mKnowPut.resourceRows = [oldK];
    let resolveSave;
    let saved = false;
    Object.assign(mKnowPut.repository, {
      saveKnowledge: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      knowledge: async () => (saved ? [newK] : [oldK])
    });
    const saveTask = mKnowPut.saveKnowledge(oldK, 'b', 'high');
    await mKnowPut.listResources('knowledge');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.equal(mKnowPut.resourceRows[0]?.data().tags, 'b', 'P2-R15-01(3): knowledge PUT reconciles newer same-kind GET');
  } finally {
    stopClientTimers(mKnowPut);
  }

  // 4a. Knowledge search filter preservation across delayed knowledge DELETE
  const mSearch = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeRow('k-1', 'knowledge', { title: 'filter hit' });
    const seenQueries = [];
    let resolveRemove;
    let deleted = false;
    Object.assign(mSearch.repository, {
      remove: () => new Promise((r) => { resolveRemove = () => { deleted = true; r(undefined); }; }),
      knowledge: async (_kind, query) => {
        seenQueries.push(query);
        return deleted ? [] : [k1];
      }
    });
    const delTask = mSearch.deleteResource(k1);
    await mSearch.searchKnowledge('filter');
    assert.equal(mSearch.resourceRows.length, 1);
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.deepEqual(seenQueries, ['filter', 'filter'], 'P2-R15-01(4a): search filter preserved during post-delete reconciliation');
    assert.equal(mSearch.resourceRows.length, 0);
  } finally {
    stopClientTimers(mSearch);
  }

  // 4b. Cross-kind view ownership: delayed knowledge DELETE after switching to inbox does NOT reclaim inbox
  const mCross = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    const in1 = makeRow('in-1', 'inbox', { title: 'Inbox 1' });
    let resolveRemove;
    let knowCalls = 0;
    Object.assign(mCross.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      inbox: async () => [in1],
      knowledge: async () => { knowCalls++; return []; }
    });
    const delTask = mCross.deleteResource(k1);
    await mCross.listResources('inbox');
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.equal(knowCalls, 0, 'P2-R15-01(4b): cross-kind switch must not trigger knowledge list takeover');
    assert.equal(mCross.resourceRows[0]?.id, 'in-1');
  } finally {
    stopClientTimers(mCross);
  }

  // 5. Post-write reconciliation failure on same-kind knowledge DELETE & inbox PUT still returns true (isolated models)
  const mErrKnow = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeRow('k-1', 'knowledge', { title: 'Doc 1' });
    let knowCalls = 0;
    Object.assign(mErrKnow.repository, {
      remove: async () => {},
      knowledge: async () => { knowCalls++; throw new Error('know_get_down'); }
    });
    assert.equal(await mErrKnow.deleteResource(k1), true, 'P2-R15-01(5): knowledge DELETE stays true when post-write GET fails');
    assert.equal(knowCalls, 1, 'P2-R15-01(5): same-kind knowledge GET must have been invoked');
  } finally {
    stopClientTimers(mErrKnow);
  }
  const mErrInbox = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1 = makeRow('in-1', 'inbox', { title: 'Inbox 1' });
    let inboxCalls = 0;
    Object.assign(mErrInbox.repository, {
      save: async () => {},
      inbox: async () => { inboxCalls++; throw new Error('inbox_get_down'); }
    });
    assert.equal(await mErrInbox.saveResource(in1, 'New', '', false), true, 'P2-R15-01(5): inbox PUT stays true when post-write GET fails');
    assert.equal(inboxCalls, 1, 'P2-R15-01(5): same-kind inbox GET must have been invoked');
  } finally {
    stopClientTimers(mErrInbox);
  }
});

test('P2-R16-01: filtered knowledge edit refreshes selected via fenced unfiltered read without clobbering search filter', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const oldK = makeK('k-1', 'Old');
  const newK = makeK('k-1', 'New');

  // Case 1: Unfiltered cache + active 'Old' search -> edit title to 'New' -> search returns [], selected & cache update to 'New'
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let saved = false;
    const seenSearchQueries = [];
    Object.assign(m1.repository, {
      save: async () => { saved = true; },
      remove: async () => {},
      knowledge: async (_kind, query) => {
        if (query) {
          seenSearchQueries.push(query);
          return saved ? [] : [oldK];
        }
        return saved ? [newK] : [oldK];
      }
    });
    await m1.listResources('knowledge');
    m1.selected = oldK;
    await m1.searchKnowledge('Old');
    assert.equal(m1.resourceRows.length, 1);

    assert.equal(await m1.saveResource(oldK, 'New', '', false), true, 'P2-R16-01(1): saveResource returns true');
    assert.deepEqual(seenSearchQueries, ['Old', 'Old'], 'P2-R16-01(1): original Old search filter stays active');
    assert.equal(m1.resourceRows.length, 0, 'P2-R16-01(1): filtered resourceRows stays empty');
    assert.equal(m1.selected.title, 'New', 'P2-R16-01(1): selected updated to New rather than stale Old cache');
    assert.equal(m1.knowledge[0]?.title, 'New', 'P2-R16-01(1): unfiltered knowledge cache updated to New');

    // Original search filter remains active for subsequent mutations
    await m1.deleteResource(newK);
    assert.deepEqual(seenSearchQueries, ['Old', 'Old', 'Old'], 'P2-R16-01(1): search filter persists after edit');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: Delayed pre-write unfiltered GET resolves after filtered edit -> cannot restore Old in cache, resourceRows, or selected
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    let saved = false;
    let resolveStaleUnfiltered;
    let unfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return new Promise((r) => { resolveStaleUnfiltered = r; });
        return Promise.resolve([newK]);
      }
    });
    // Pre-write unfiltered GET starts and stalls
    const staleListTask = m2.listResources('knowledge');
    m2.knowledge = [oldK];
    m2.selected = oldK;
    await m2.searchKnowledge('Old');
    assert.equal(await m2.saveResource(oldK, 'New', '', false), true);
    assert.equal(m2.resourceRows.length, 0);
    assert.equal(m2.selected.title, 'New');
    assert.equal(m2.knowledge[0]?.title, 'New');

    // Delayed pre-write GET finally resolves with stale [oldK] -> fenced!
    resolveStaleUnfiltered([oldK]);
    await staleListTask;
    assert.equal(m2.resourceRows.length, 0, 'P2-R16-01(2): delayed GET must not restore filtered resourceRows');
    assert.equal(m2.knowledge[0]?.title, 'New', 'P2-R16-01(2): delayed GET must not restore stale knowledge cache');
    assert.equal(m2.selected.title, 'New', 'P2-R16-01(2): delayed GET must not restore stale selected');
  } finally {
    stopClientTimers(m2);
  }
});

test('P2-R17-01, P2-R17-02, P2-R17-03: saveKnowledge cross-view refresh, superseding list selected sync, and filtered knowledge delete cache prune', async () => {
  const makeK = (id, title, tags = 'a') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, tags }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R17-01(a): Delayed saveKnowledge vs cross-kind inbox switch (keeping selected = k-1)
  const mCrossSave = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Doc', 'a');
    const newK = makeK('k-1', 'Doc', 'b');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let resolveSave;
    Object.assign(mCrossSave.repository, {
      saveKnowledge: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      knowledge: async () => (saved ? [newK] : [oldK]),
      inbox: async () => [in1]
    });
    await mCrossSave.listResources('knowledge');
    mCrossSave.selected = oldK;
    const saveTask = mCrossSave.saveKnowledge(oldK, 'b', 'high');
    await mCrossSave.listResources('inbox');
    assert.equal(mCrossSave.resourceRows[0]?.id, 'in-1');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.equal(mCrossSave.resourceRows[0]?.id, 'in-1', 'P2-R17-01(a): inbox view preserved');
    assert.equal(mCrossSave.knowledge[0]?.data().tags, 'b', 'P2-R17-01(a): unfiltered knowledge cache refreshed');
    assert.equal(mCrossSave.selected.data().tags, 'b', 'P2-R17-01(a): selected refreshed cross-view');
  } finally {
    stopClientTimers(mCrossSave);
  }

  // P2-R17-01(b): Unfiltered same-kind saveKnowledge refreshes resourceRows, knowledge, AND selected
  const mSameSave = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Doc', 'a');
    const newK = makeK('k-1', 'Doc', 'b');
    let saved = false;
    Object.assign(mSameSave.repository, {
      saveKnowledge: async () => { saved = true; },
      knowledge: async () => (saved ? [newK] : [oldK])
    });
    await mSameSave.listResources('knowledge');
    mSameSave.selected = oldK;
    assert.equal(await mSameSave.saveKnowledge(oldK, 'b', 'high'), true);
    assert.equal(mSameSave.resourceRows[0]?.data().tags, 'b');
    assert.equal(mSameSave.knowledge[0]?.data().tags, 'b');
    assert.equal(mSameSave.selected.data().tags, 'b', 'P2-R17-01(b): unfiltered saveKnowledge updates selected');
  } finally {
    stopClientTimers(mSameSave);
  }

  // P2-R17-02: Newer unfiltered listResources('knowledge') supersedes held background cache GET, updates selected, and fences stale cache GET
  const mSup = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let resolveHeldCache;
    let unfilteredCalls = 0;
    Object.assign(mSup.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return new Promise((r) => { resolveHeldCache = r; }); // held background cache GET
        return Promise.resolve([newK]); // newer listResources('knowledge')
      }
    });
    mSup.knowledge = [oldK];
    mSup.selected = oldK;
    await mSup.searchKnowledge('Old');
    const saveTask = mSup.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    // Complete newer unfiltered listResources('knowledge') returning [New] while held cache GET is still pending
    await mSup.listResources('knowledge');
    assert.equal(mSup.resourceRows[0]?.title, 'New');
    assert.equal(mSup.knowledge[0]?.title, 'New');
    assert.equal(mSup.selected.title, 'New', 'P2-R17-02: newer listResources updates selected');
    // Release held background cache GET returning STALE [Old] -> fenced by knowledgeCacheSeq!
    resolveHeldCache([oldK]);
    assert.equal(await saveTask, true);
    assert.equal(mSup.knowledge[0]?.title, 'New', 'P2-R17-02: held cache GET fenced by knowledgeCacheSeq');
    assert.equal(mSup.selected.title, 'New', 'P2-R17-02: stale cache GET cannot overwrite selected');
  } finally {
    stopClientTimers(mSup);
  }

  // P2-R17-03: Filtered knowledge DELETE prunes unfiltered cache & fences delayed background cache GET
  const mDelCache = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const k1 = makeK('k-1', 'Keep match');
    let deleted = false;
    let resolveHeldBg;
    let unfilteredCalls = 0;
    const seenSearch = [];
    Object.assign(mDelCache.repository, {
      save: async () => {},
      remove: async () => { deleted = true; },
      knowledge: (_kind, query) => {
        if (query) {
          seenSearch.push(query);
          return Promise.resolve(deleted ? [] : [k1]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([k1]);
        if (unfilteredCalls === 2) return new Promise((r) => { resolveHeldBg = r; });
        return Promise.resolve([]);
      }
    });
    await mDelCache.listResources('knowledge');
    mDelCache.selected = k1;
    await mDelCache.searchKnowledge('Keep');
    // Start a filtered edit whose background unfiltered cache GET stalls returning pre-delete [k1]
    const editTask = mDelCache.saveResource(k1, 'Keep match', '', false);
    await new Promise((r) => setTimeout(r, 5));
    // Now delete k1 while filtered search is active
    assert.equal(await mDelCache.deleteResource(k1), true);
    assert.equal(mDelCache.resourceRows.length, 0, 'P2-R17-03: filtered resourceRows cleared');
    assert.equal(mDelCache.knowledge.length, 0, 'P2-R17-03: unfiltered knowledge cache immediately pruned on delete');
    // Release pre-delete held background cache GET -> fenced by knowledgeCacheSeq!
    resolveHeldBg([k1]);
    await editTask;
    assert.equal(mDelCache.knowledge.length, 0, 'P2-R17-03: pre-delete cache GET cannot resurrect deleted record');
    assert.equal(seenSearch.every((q) => q === 'Keep'), true, 'P2-R17-03: search filter preserved');
  } finally {
    stopClientTimers(mDelCache);
  }
});

test('P2-R18-01 & P2-R18-02: clearing search updates unfiltered cache/selected and view switch never discards authoritative cache GET', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R18-01: Hold post-save filtered GET, complete searchKnowledge('') with [New], release held filtered GET
  const mClear = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let resolveFiltered;
    let filteredCalls = 0;
    Object.assign(mClear.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          return new Promise((r) => { resolveFiltered = r; });
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await mClear.listResources('knowledge');
    mClear.selected = oldK;
    await mClear.searchKnowledge('Old');
    const saveTask = mClear.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    // Clear search while post-save filtered GET is still held
    await mClear.searchKnowledge('');
    assert.equal(mClear.resourceRows[0]?.title, 'New', 'P2-R18-01: resourceRows updated by empty search');
    assert.equal(mClear.knowledge[0]?.title, 'New', 'P2-R18-01: unfiltered knowledge cache updated by empty search');
    assert.equal(mClear.selected.title, 'New', 'P2-R18-01: selected updated by empty search');

    resolveFiltered([]);
    assert.equal(await saveTask, true);
    assert.equal(mClear.resourceRows[0]?.title, 'New', 'P2-R18-01: resourceRows stays New after superseded filtered GET resolves');
    assert.equal(mClear.knowledge[0]?.title, 'New', 'P2-R18-01: knowledge stays New');
    assert.equal(mClear.selected.title, 'New', 'P2-R18-01: selected stays New');
  } finally {
    stopClientTimers(mClear);
  }

  // P2-R18-02: A (bg cache kSeq=1) -> B (listResources knowledge kSeq=2) -> inbox completes -> B resolves [New] -> A resolves [Old]
  const mThree = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let resolveA;
    let resolveB;
    let unfilteredCalls = 0;
    Object.assign(mThree.repository, {
      save: async () => { saved = true; },
      inbox: async () => [in1],
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return new Promise((r) => { resolveA = r; }); // GET A (kSeq=1)
        return new Promise((r) => { resolveB = r; }); // GET B (kSeq=2)
      }
    });
    mThree.knowledge = [oldK];
    mThree.selected = oldK;
    await mThree.searchKnowledge('Old');
    const saveTask = mThree.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = mThree.listResources('knowledge');
    await mThree.listResources('inbox');
    assert.equal(mThree.resourceRows[0]?.id, 'in-1');

    // Release GET B with [New] after inbox took foreground ownership
    resolveB([newK]);
    await listBTask;
    assert.equal(mThree.resourceRows[0]?.id, 'in-1', 'P2-R18-02: inbox retains foreground resourceRows ownership');
    assert.equal(mThree.knowledge[0]?.title, 'New', 'P2-R18-02: authoritative GET B still updates knowledge cache despite view switch');
    assert.equal(mThree.selected.title, 'New', 'P2-R18-02: authoritative GET B still updates selected despite view switch');

    // Release older GET A with stale [Old] -> fenced by knowledgeCacheSeq!
    resolveA([oldK]);
    assert.equal(await saveTask, true);
    assert.equal(mThree.resourceRows[0]?.id, 'in-1', 'P2-R18-02: inbox remains foreground');
    assert.equal(mThree.knowledge[0]?.title, 'New', 'P2-R18-02: stale GET A fenced by knowledgeCacheSeq');
    assert.equal(mThree.selected.title, 'New', 'P2-R18-02: stale GET A cannot overwrite selected');
  } finally {
    stopClientTimers(mThree);
  }
});

test('P2-R19-01 & P2-R19-02: filtered search never writes archive and filtered delete replaces invalidated unfiltered cache read', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R19-01: Held filtered search must NOT overwrite archive indexed by newer unfiltered refresh
  const mArch = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const archiveCalls = [];
    const origIndex = mArch.indexKnowledgeArchive.bind(mArch);
    mArch.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    let resolveFiltered;
    Object.assign(mArch.repository, {
      knowledge: (_kind, query) => {
        if (query && query.trim()) return new Promise((r) => { resolveFiltered = r; });
        return Promise.resolve([newK]);
      }
    });
    mArch.selected = oldK;
    const searchTask = mArch.searchKnowledge('Old');
    await mArch.resources.refreshUnfilteredKnowledgeCache(mArch.generation, mArch.scope(), mArch.target(), mArch.knowledgeKind);
    assert.deepEqual(archiveCalls, [['New']], 'P2-R19-01: unfiltered refresh writes [New] to archive');
    resolveFiltered([oldK]);
    await searchTask;
    assert.equal(mArch.resourceRows[0]?.title, 'Old', 'P2-R19-01: foreground resourceRows receives filtered [Old]');
    assert.deepEqual(archiveCalls, [['New']], 'P2-R19-01: filtered search must never write to archive');
    assert.equal(mArch.knowledge[0]?.title, 'New', 'P2-R19-01: knowledge cache remains New');
    assert.equal(mArch.selected.title, 'New', 'P2-R19-01: selected remains New');
  } finally {
    stopClientTimers(mArch);
  }

  // P2-R19-02: Filtered delete invalidating an unrelated in-flight unfiltered save refresh schedules replacement read
  const mReplace = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeK('k-a', 'A-old');
    const aNew = makeK('k-a', 'A-new');
    const bRow = makeK('k-b', 'B');
    let savedA = false;
    let deletedB = false;
    let resolveHeldBg;
    let postSetupUnfiltered = 0;
    let setupDone = false;
    const archiveCalls = [];
    const seenSearch = [];
    Object.assign(mReplace.repository, {
      save: async () => { savedA = true; },
      remove: async () => { deletedB = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          seenSearch.push(query);
          return Promise.resolve(savedA ? [aNew] : [aOld]);
        }
        if (!setupDone) return Promise.resolve([aOld, bRow]);
        postSetupUnfiltered++;
        if (postSetupUnfiltered === 1) return new Promise((r) => { resolveHeldBg = r; });
        return Promise.resolve(deletedB ? [aNew] : [aNew, bRow]);
      }
    });
    await mReplace.listResources('knowledge');
    setupDone = true;
    mReplace.selected = aOld;
    await mReplace.searchKnowledge('A');
    assert.equal(mReplace.resourceRows[0]?.title, 'A-old');

    const origIndex = mReplace.indexKnowledgeArchive.bind(mReplace);
    mReplace.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const saveATask = mReplace.saveResource(aOld, 'A-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(postSetupUnfiltered, 1, 'P2-R19-02: saveA background unfiltered GET must be in flight');

    assert.equal(await mReplace.deleteResource(bRow), true);
    assert.equal(postSetupUnfiltered, 2, 'P2-R19-02: deleteResource must schedule replacement unfiltered GET');
    assert.deepEqual(mReplace.knowledge.map((r) => r.title), ['A-new'], 'P2-R19-02: knowledge cache updated to [A-new] without B');
    assert.equal(mReplace.selected.title, 'A-new', 'P2-R19-02: selected updated to A-new');
    assert.deepEqual(mReplace.resourceRows.map((r) => r.title), ['A-new'], 'P2-R19-02: active filtered search projection preserved');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new'], 'P2-R19-02: final archive snapshot is [A-new]');
    assert.equal(seenSearch.every((q) => q === 'A'), true, 'P2-R19-02: search filter stayed A');

    // Release saveA's invalidated pre-delete GET [A-new, B] -> fenced, cannot resurrect B
    resolveHeldBg([aNew, bRow]);
    assert.equal(await saveATask, true);
    assert.deepEqual(mReplace.knowledge.map((r) => r.title), ['A-new'], 'P2-R19-02: invalidated GET cannot resurrect B');
    assert.equal(mReplace.selected.title, 'A-new', 'P2-R19-02: selected remains A-new');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new'], 'P2-R19-02: archive remains [A-new]');
  } finally {
    stopClientTimers(mReplace);
  }
});

test('P2-R20-01: acknowledged delete prunes active foreground resourceRows even when post-delete GET fails without touching cross-kind views', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // 1. Active filtered knowledge + rejected post-delete GET (+ fenced held pre-delete filtered GET)
  const mFilt = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aRow = makeRow('k-a', 'knowledge', 'A');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const archiveCalls = [];
    const seenQueries = [];
    let filteredCalls = 0;
    let resolvePreDelete;
    Object.assign(mFilt.repository, {
      remove: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          seenQueries.push(query);
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([bRow]);
          if (filteredCalls === 2) return new Promise((r) => { resolvePreDelete = r; });
          return Promise.reject(new Error('filtered_get_down'));
        }
        return Promise.resolve([aRow, bRow]);
      }
    });
    await mFilt.listResources('knowledge');
    const origIndex = mFilt.indexKnowledgeArchive.bind(mFilt);
    mFilt.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await mFilt.searchKnowledge('B');
    assert.deepEqual(mFilt.resourceRows.map((r) => r.title), ['B']);

    // Start held pre-delete filtered GET #2 before acknowledged delete
    const heldPreDelete = mFilt.searchKnowledge('B');
    assert.equal(await mFilt.deleteResource(bRow), true);
    assert.deepEqual(mFilt.knowledge.map((r) => r.title), ['A'], 'P2-R20-01(1): knowledge cache pruned to [A]');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A'], 'P2-R20-01(1): archive submission pruned to [A]');
    assert.equal(mFilt.resourceRows.length, 0, 'P2-R20-01(1): filtered resourceRows pruned immediately on delete ack');
    assert.deepEqual(seenQueries, ['B', 'B', 'B'], 'P2-R20-01(1): search query B preserved');

    // Held pre-delete filtered GET #2 resolves with [B] -> fenced by resourceListSeq
    resolvePreDelete([bRow]);
    await heldPreDelete;
    assert.equal(mFilt.resourceRows.length, 0, 'P2-R20-01(1): stale pre-delete filtered GET cannot resurrect B');
  } finally {
    stopClientTimers(mFilt);
  }

  // 2. Active unfiltered knowledge + rejected post-delete GET
  const mUnfilt = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aRow = makeRow('k-a', 'knowledge', 'A');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const archiveCalls = [];
    let failGet = false;
    Object.assign(mUnfilt.repository, {
      remove: async () => {},
      knowledge: async () => {
        if (failGet) throw new Error('unfiltered_get_down');
        return [aRow, bRow];
      }
    });
    await mUnfilt.listResources('knowledge');
    assert.deepEqual(mUnfilt.resourceRows.map((r) => r.title), ['A', 'B']);
    const origIndex = mUnfilt.indexKnowledgeArchive.bind(mUnfilt);
    mUnfilt.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    failGet = true;
    assert.equal(await mUnfilt.deleteResource(bRow), true);
    assert.deepEqual(mUnfilt.knowledge.map((r) => r.title), ['A'], 'P2-R20-01(2): knowledge cache pruned to [A]');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A'], 'P2-R20-01(2): archive submission pruned to [A]');
    assert.deepEqual(mUnfilt.resourceRows.map((r) => r.title), ['A'], 'P2-R20-01(2): unfiltered resourceRows pruned to [A]');
  } finally {
    stopClientTimers(mUnfilt);
  }

  // 3. Newer cross-kind foreground projection untouched
  const mCross = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aRow = makeRow('k-a', 'knowledge', 'A');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const in1 = makeRow('k-b', 'inbox', 'Inbox Same ID');
    let resolveRemove;
    let knowCalls = 0;
    Object.assign(mCross.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      inbox: async () => [in1],
      knowledge: async () => {
        knowCalls++;
        return [aRow, bRow];
      }
    });
    await mCross.listResources('knowledge');
    assert.equal(knowCalls, 1);
    const delTask = mCross.deleteResource(bRow);
    await mCross.listResources('inbox');
    const inboxSnapshot = mCross.resourceRows;
    assert.deepEqual(inboxSnapshot.map((r) => r.id), ['k-b']);

    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.deepEqual(mCross.knowledge.map((r) => r.title), ['A'], 'P2-R20-01(3): knowledge cache pruned to [A]');
    assert.equal(mCross.resourceRows, inboxSnapshot, 'P2-R20-01(3): inbox foreground resourceRows reference untouched');
    assert.deepEqual(mCross.resourceRows.map((r) => r.id), ['k-b'], 'P2-R20-01(3): inbox row preserved');
    assert.equal(knowCalls, 1, 'P2-R20-01(3): zero post-delete knowledge GET calls after cross-kind switch');
  } finally {
    stopClientTimers(mCross);
  }

  // 4. Symmetric inbox & todo delete with rejected post-delete GET
  const mInbox = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1 = makeRow('in-1', 'inbox', 'In 1');
    const in2 = makeRow('in-2', 'inbox', 'In 2');
    let failGet = false;
    Object.assign(mInbox.repository, {
      remove: async () => {},
      inbox: async () => {
        if (failGet) throw new Error('inbox_get_down');
        return [in1, in2];
      }
    });
    await mInbox.listResources('inbox');
    failGet = true;
    assert.equal(await mInbox.deleteResource(in2), true);
    assert.deepEqual(mInbox.inbox.map((r) => r.id), ['in-1'], 'P2-R20-01(4): inbox pruned to [in-1]');
    assert.deepEqual(mInbox.resourceRows.map((r) => r.id), ['in-1'], 'P2-R20-01(4): inbox resourceRows pruned to [in-1]');
  } finally {
    stopClientTimers(mInbox);
  }

  const mTodo = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const t1 = makeRow('t-1', 'todo', 'Todo 1');
    const t2 = makeRow('t-2', 'todo', 'Todo 2');
    let failGet = false;
    Object.assign(mTodo.repository, {
      remove: async () => {},
      todos: async () => {
        if (failGet) throw new Error('todos_get_down');
        return [t1, t2];
      }
    });
    await mTodo.listResources('todo');
    failGet = true;
    assert.equal(await mTodo.deleteResource(t2), true);
    assert.deepEqual(mTodo.todos.map((r) => r.id), ['t-1'], 'P2-R20-01(4): todos pruned to [t-1]');
    assert.deepEqual(mTodo.resourceRows.map((r) => r.id), ['t-1'], 'P2-R20-01(4): todo resourceRows pruned to [t-1]');
  } finally {
    stopClientTimers(mTodo);
  }
});

test('P2-R21-01: acknowledged delete prunes committed resourceRows across rejected or pending cross-kind navigation', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // 1. Knowledge DELETE racing a rejected inbox GET
  const mRejInbox = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aRow = makeRow('k-a', 'knowledge', 'A');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const archiveCalls = [];
    let resolveRemove;
    let knowCalls = 0;
    Object.assign(mRejInbox.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      inbox: async () => { throw new Error('inbox_get_down'); },
      knowledge: async () => {
        knowCalls++;
        return [aRow, bRow];
      }
    });
    await mRejInbox.listResources('knowledge');
    assert.equal(knowCalls, 1);
    const origIndex = mRejInbox.indexKnowledgeArchive.bind(mRejInbox);
    mRejInbox.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const delTask = mRejInbox.deleteResource(bRow);
    await mRejInbox.listResources('inbox');
    // activeResourceListKind is now 'inbox', yet resourceRows still displays knowledge [A, B]
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.deepEqual(mRejInbox.knowledge.map((r) => r.title), ['A'], 'P2-R21-01(1): knowledge cache pruned to [A]');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A'], 'P2-R21-01(1): archive pruned to [A]');
    assert.deepEqual(mRejInbox.resourceRows.map((r) => r.title), ['A'], 'P2-R21-01(1): committed resourceRows pruned despite rejected inbox GET');
    assert.equal(knowCalls, 1, 'P2-R21-01(1): zero extra post-delete knowledge GET calls');
  } finally {
    stopClientTimers(mRejInbox);
  }

  // 2. Knowledge DELETE acked while inbox GET remains pending, followed by rejection
  const mPendInbox = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aRow = makeRow('k-a', 'knowledge', 'A');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    let rejectInbox;
    Object.assign(mPendInbox.repository, {
      remove: async () => {},
      inbox: () => new Promise((_r, rej) => { rejectInbox = rej; }),
      knowledge: async () => [aRow, bRow]
    });
    await mPendInbox.listResources('knowledge');
    const inboxTask = mPendInbox.listResources('inbox');
    assert.equal(await mPendInbox.deleteResource(bRow), true);
    assert.deepEqual(mPendInbox.knowledge.map((r) => r.title), ['A'], 'P2-R21-01(2): knowledge cache pruned to [A]');
    assert.deepEqual(mPendInbox.resourceRows.map((r) => r.title), ['A'], 'P2-R21-01(2): committed resourceRows pruned immediately while inbox GET pending');
    rejectInbox(new Error('inbox_timeout'));
    await inboxTask;
    assert.deepEqual(mPendInbox.resourceRows.map((r) => r.title), ['A'], 'P2-R21-01(2): B stays pruned after pending inbox GET rejects');
  } finally {
    stopClientTimers(mPendInbox);
  }

  // 3a. Reverse direction: inbox delete + rejected knowledge search
  const mInboxRev = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1 = makeRow('in-1', 'inbox', 'In 1');
    const in2 = makeRow('in-2', 'inbox', 'In 2');
    let removed = false;
    let resolveRemove;
    Object.assign(mInboxRev.repository, {
      remove: () => new Promise((r) => { resolveRemove = () => { removed = true; r(undefined); }; }),
      inbox: async () => (removed ? [in1] : [in1, in2]),
      knowledge: async () => { throw new Error('know_search_down'); }
    });
    await mInboxRev.listResources('inbox');
    const delTask = mInboxRev.deleteResource(in2);
    await mInboxRev.searchKnowledge('q');
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.deepEqual(mInboxRev.inbox.map((r) => r.id), ['in-1'], 'P2-R21-01(3a): inbox pruned to [in-1]');
    assert.deepEqual(mInboxRev.resourceRows.map((r) => r.id), ['in-1'], 'P2-R21-01(3a): committed inbox resourceRows pruned despite rejected knowledge search');
  } finally {
    stopClientTimers(mInboxRev);
  }

  // 3b. Reverse direction: todo delete + rejected knowledge search
  const mTodoRev = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const t1 = makeRow('t-1', 'todo', 'Todo 1');
    const t2 = makeRow('t-2', 'todo', 'Todo 2');
    let removed = false;
    let resolveRemove;
    Object.assign(mTodoRev.repository, {
      remove: () => new Promise((r) => { resolveRemove = () => { removed = true; r(undefined); }; }),
      todos: async () => (removed ? [t1] : [t1, t2]),
      knowledge: async () => { throw new Error('know_search_down'); }
    });
    await mTodoRev.listResources('todo');
    const delTask = mTodoRev.deleteResource(t2);
    await mTodoRev.searchKnowledge('q');
    resolveRemove(undefined);
    assert.equal(await delTask, true);
    assert.deepEqual(mTodoRev.todos.map((r) => r.id), ['t-1'], 'P2-R21-01(3b): todos pruned to [t-1]');
    assert.deepEqual(mTodoRev.resourceRows.map((r) => r.id), ['t-1'], 'P2-R21-01(3b): committed todo resourceRows pruned despite rejected knowledge search');
  } finally {
    stopClientTimers(mTodoRev);
  }
});

test('P2-R22-01: acknowledged saves reconcile committed foreground resourceRows across rejected or pending cross-kind navigation without touching loaded cross-kind views', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1: Knowledge save + rejected cross-kind inbox navigation
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aNew = makeRow('k-a', 'knowledge', 'A-new');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    let saved = false;
    let resolveSave;
    const archiveCalls = [];
    Object.assign(m1.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => { throw new Error('inbox_get_down'); },
      knowledge: async () => (saved ? [aNew, bRow] : [aOld, bRow])
    });
    await m1.listResources('knowledge');
    m1.selected = aOld;
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const saveTask = m1.saveResource(aOld, 'A-new', '', false);
    await m1.listResources('inbox');
    resolveSave(undefined);
    assert.equal(await saveTask, true, 'P2-R22-01(1): saveResource returns true');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['A-new', 'B'], 'P2-R22-01(1): knowledge cache updated');
    assert.equal(m1.selected.title, 'A-new', 'P2-R22-01(1): selected updated');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new', 'B'], 'P2-R22-01(1): archive updated');
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['A-new', 'B'], 'P2-R22-01(1): committed resourceRows updated despite rejected inbox GET');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2a: Knowledge save + pending cross-kind inbox navigation that later SUCCEEDS
  const m2a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aNew = makeRow('k-a', 'knowledge', 'A-new');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const in1 = makeRow('in-1', 'inbox', 'Inbox 1');
    let saved = false;
    let resolveInbox;
    Object.assign(m2a.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((r) => { resolveInbox = r; }),
      knowledge: async () => (saved ? [aNew, bRow] : [aOld, bRow])
    });
    await m2a.listResources('knowledge');
    m2a.selected = aOld;
    const inboxTask = m2a.listResources('inbox');
    assert.equal(await m2a.saveResource(aOld, 'A-new', '', false), true);
    assert.deepEqual(m2a.knowledge.map((r) => r.title), ['A-new', 'B']);
    assert.equal(m2a.selected.title, 'A-new');
    assert.deepEqual(m2a.resourceRows.map((r) => r.title), ['A-new', 'B'], 'P2-R22-01(2a): resourceRows updated while inbox GET pending');
    resolveInbox([in1]);
    await inboxTask;
    assert.deepEqual(m2a.resourceRows.map((r) => r.id), ['in-1'], 'P2-R22-01(2a): pending inbox navigation remains eligible to commit');
  } finally {
    stopClientTimers(m2a);
  }

  // Case 2b: Knowledge save + pending cross-kind inbox navigation that later REJECTS
  const m2b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aNew = makeRow('k-a', 'knowledge', 'A-new');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    let saved = false;
    let rejectInbox;
    Object.assign(m2b.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((_r, rej) => { rejectInbox = rej; }),
      knowledge: async () => (saved ? [aNew, bRow] : [aOld, bRow])
    });
    await m2b.listResources('knowledge');
    m2b.selected = aOld;
    const inboxTask = m2b.listResources('inbox');
    assert.equal(await m2b.saveResource(aOld, 'A-new', '', false), true);
    assert.deepEqual(m2b.resourceRows.map((r) => r.title), ['A-new', 'B']);
    rejectInbox(new Error('inbox_timeout'));
    await inboxTask;
    assert.deepEqual(m2b.resourceRows.map((r) => r.title), ['A-new', 'B'], 'P2-R22-01(2b): resourceRows stays A-new after pending inbox GET rejects');
  } finally {
    stopClientTimers(m2b);
  }

  // Case 3a: Todo save + rejected cross-kind knowledge navigation
  const m3a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const t1Old = makeRow('t-1', 'todo', 'T1-old');
    const t1New = makeRow('t-1', 'todo', 'T1-new');
    const t2 = makeRow('t-2', 'todo', 'T2');
    let saved = false;
    let resolveSave;
    Object.assign(m3a.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      todos: async () => (saved ? [t1New, t2] : [t1Old, t2]),
      knowledge: async () => { throw new Error('know_get_down'); }
    });
    await m3a.listResources('todo');
    m3a.selected = t1Old;
    const saveTask = m3a.saveResource(t1Old, 'T1-new', '', false);
    await m3a.listResources('knowledge');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.deepEqual(m3a.todos.map((r) => r.title), ['T1-new', 'T2']);
    assert.equal(m3a.selected.title, 'T1-new');
    assert.deepEqual(m3a.resourceRows.map((r) => r.title), ['T1-new', 'T2'], 'P2-R22-01(3a): committed todo resourceRows updated despite rejected knowledge GET');
  } finally {
    stopClientTimers(m3a);
  }

  // Case 3b: Todo save + pending cross-kind knowledge navigation -> commits [k1] -> subsequent bg todo refresh preserves strict identity
  const m3b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const t1Old = makeRow('t-1', 'todo', 'T1-old');
    const t1New = makeRow('t-1', 'todo', 'T1-new');
    const t2 = makeRow('t-2', 'todo', 'T2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let saved = false;
    let resolveKnow;
    Object.assign(m3b.repository, {
      save: async () => { saved = true; },
      todos: async () => (saved ? [t1New, t2] : [t1Old, t2]),
      knowledge: () => new Promise((r) => { resolveKnow = r; })
    });
    await m3b.listResources('todo');
    m3b.selected = t1Old;
    const knowTask = m3b.listResources('knowledge');
    assert.equal(await m3b.saveResource(t1Old, 'T1-new', '', false), true);
    assert.deepEqual(m3b.resourceRows.map((r) => r.title), ['T1-new', 'T2'], 'P2-R22-01(3b): todo resourceRows updated while knowledge GET pending');
    resolveKnow([k1]);
    await knowTask;
    const kSnap = m3b.resourceRows;
    assert.deepEqual(kSnap.map((r) => r.id), ['k-1']);
    await m3b.refreshTodosSnapshot(true);
    assert.equal(m3b.resourceRows, kSnap, 'P2-R22-01(3b): subsequent bg todo refresh preserves loaded knowledge reference identity');
  } finally {
    stopClientTimers(m3b);
  }

  // Case 4a: Inbox save + rejected cross-kind knowledge navigation
  const m4a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let saved = false;
    let resolveSave;
    Object.assign(m4a.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => (saved ? [in1New, in2] : [in1Old, in2]),
      knowledge: async () => { throw new Error('know_get_down'); }
    });
    await m4a.listResources('inbox');
    m4a.selected = in1Old;
    const saveTask = m4a.saveResource(in1Old, 'In1-new', '', false);
    await m4a.listResources('knowledge');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.deepEqual(m4a.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(m4a.selected.title, 'In1-new');
    assert.deepEqual(m4a.resourceRows.map((r) => r.title), ['In1-new', 'In2'], 'P2-R22-01(4a): committed inbox resourceRows updated despite rejected knowledge GET');
  } finally {
    stopClientTimers(m4a);
  }

  // Case 4b: Inbox save with genuinely loaded cross-kind knowledge view -> strict array reference identity preserved
  const m4b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('in-1', 'knowledge', 'Knowledge Same ID');
    let saved = false;
    let resolveSave;
    Object.assign(m4b.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => (saved ? [in1New, in2] : [in1Old, in2]),
      knowledge: async () => [k1]
    });
    await m4b.listResources('inbox');
    m4b.selected = in1Old;
    const saveTask = m4b.saveResource(in1Old, 'In1-new', '', false);
    await m4b.listResources('knowledge');
    const kSnap = m4b.resourceRows;
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.deepEqual(m4b.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(m4b.selected.title, 'In1-new');
    assert.equal(m4b.resourceRows, kSnap, 'P2-R22-01(4b): loaded cross-kind knowledge reference identity preserved');
  } finally {
    stopClientTimers(m4b);
  }

  // Case 5: Filtered knowledge search + failed cross-kind navigation + knowledge save (no non-matching leak)
  const m5 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aNew = makeRow('k-a', 'knowledge', 'A-new');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    let saved = false;
    let resolveSave;
    Object.assign(m5.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => { throw new Error('inbox_get_down'); },
      knowledge: async (_kind, query) => {
        if (query && query.trim()) return saved ? [aNew] : [aOld];
        return saved ? [aNew, bRow] : [aOld, bRow];
      }
    });
    await m5.listResources('knowledge');
    await m5.searchKnowledge('A');
    assert.deepEqual(m5.resourceRows.map((r) => r.title), ['A-old']);
    m5.selected = aOld;
    const saveTask = m5.saveResource(aOld, 'A-new', '', false);
    await m5.listResources('inbox');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.deepEqual(m5.knowledge.map((r) => r.title), ['A-new', 'B']);
    assert.equal(m5.selected.title, 'A-new');
    assert.deepEqual(m5.resourceRows.map((r) => r.title), ['A-new'], 'P2-R22-01(5): filtered projection updated without leaking B');
  } finally {
    stopClientTimers(m5);
  }
});

test('P2-R23-01, P2-R23-02, P2-R23-03: filtered knowledge query revalidation, post-save inbox supersession, and inboxRead.change fencing', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R23-01(a): Membership-dropping rename under committed filtered query 'A-old' + rejected inbox navigation
  const mRen = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aRenamed = makeRow('k-a', 'knowledge', 'Completely renamed');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    let saved = false;
    let resolveSave;
    const seenQueries = [];
    Object.assign(mRen.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(undefined); }; }),
      inbox: async () => { throw new Error('inbox_get_down'); },
      knowledge: async (_kind, query) => {
        if (query && query.trim()) {
          seenQueries.push(query);
          return saved ? [] : [aOld];
        }
        return saved ? [aRenamed, bRow] : [aOld, bRow];
      }
    });
    await mRen.listResources('knowledge');
    await mRen.searchKnowledge('A-old');
    assert.deepEqual(mRen.resourceRows.map((r) => r.title), ['A-old']);
    mRen.selected = aOld;

    const saveTask = mRen.saveResource(aOld, 'Completely renamed', '', false);
    await mRen.listResources('inbox');
    resolveSave(undefined);
    assert.equal(await saveTask, true);
    assert.deepEqual(mRen.knowledge.map((r) => r.title), ['Completely renamed', 'B'], 'P2-R23-01(a): unfiltered knowledge cache updated');
    assert.equal(mRen.selected.title, 'Completely renamed', 'P2-R23-01(a): selected updated');
    assert.deepEqual(mRen.resourceRows, [], 'P2-R23-01(a): non-matching renamed row dropped from committed filtered projection');
    assert.deepEqual(seenQueries, ['A-old', 'A-old'], 'P2-R23-01(a): authoritative search revalidated with committed query');
  } finally {
    stopClientTimers(mRen);
  }

  // P2-R23-01(b1): Pending inbox SUCCEEDS after revalidation held -> epoch fence preserves inboxSnap identity
  const mEp1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aRenamed = makeRow('k-a', 'knowledge', 'Completely renamed');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const in1 = makeRow('in-1', 'inbox', 'Inbox 1');
    let saved = false;
    let resolveInbox;
    let resolveReval;
    let searchCalls = 0;
    Object.assign(mEp1.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((r) => { resolveInbox = r; }),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          searchCalls++;
          if (searchCalls === 1) return Promise.resolve([aOld]);
          return new Promise((r) => { resolveReval = r; });
        }
        return Promise.resolve(saved ? [aRenamed, bRow] : [aOld, bRow]);
      }
    });
    await mEp1.listResources('knowledge');
    await mEp1.searchKnowledge('A-old');
    mEp1.selected = aOld;
    const inboxTask = mEp1.listResources('inbox');
    const saveTask = mEp1.saveResource(aOld, 'Completely renamed', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(searchCalls, 2, 'P2-R23-01(b1): revalidation search must be in flight');

    resolveInbox([in1]);
    await inboxTask;
    const inboxSnap = mEp1.resourceRows;
    assert.deepEqual(inboxSnap.map((r) => r.id), ['in-1']);

    resolveReval([]);
    assert.equal(await saveTask, true);
    assert.equal(mEp1.resourceRows, inboxSnap, 'P2-R23-01(b1): stale revalidation fenced by committedResourceEpoch');
  } finally {
    stopClientTimers(mEp1);
  }

  // P2-R23-01(b2): Pending inbox SUCCEEDS AFTER revalidation completes -> commits [in1]
  const mEp2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeRow('k-a', 'knowledge', 'A-old');
    const aRenamed = makeRow('k-a', 'knowledge', 'Completely renamed');
    const bRow = makeRow('k-b', 'knowledge', 'B');
    const in1 = makeRow('in-1', 'inbox', 'Inbox 1');
    let saved = false;
    let resolveInbox;
    Object.assign(mEp2.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((r) => { resolveInbox = r; }),
      knowledge: async (_kind, query) => {
        if (query && query.trim()) return saved ? [] : [aOld];
        return saved ? [aRenamed, bRow] : [aOld, bRow];
      }
    });
    await mEp2.listResources('knowledge');
    await mEp2.searchKnowledge('A-old');
    const inboxTask = mEp2.listResources('inbox');
    assert.equal(await mEp2.saveResource(aOld, 'Completely renamed', '', false), true);
    assert.deepEqual(mEp2.resourceRows, [], 'P2-R23-01(b2): revalidation updates filtered projection before inbox settles');
    resolveInbox([in1]);
    await inboxTask;
    assert.deepEqual(mEp2.resourceRows.map((r) => r.id), ['in-1'], 'P2-R23-01(b2): pending inbox remains eligible to commit');
  } finally {
    stopClientTimers(mEp2);
  }

  // P2-R23-01(b3): Concurrent deleteResource(A2) while save's filtered revalidation GET is held
  const mDelReval = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const a1Old = makeRow('k-1', 'knowledge', 'A-old');
    const a1New = makeRow('k-1', 'knowledge', 'A-new');
    const a2Row = makeRow('k-2', 'knowledge', 'A-2');
    let saved = false;
    let deleted = false;
    let resolveHeldReval;
    let searchCalls = 0;
    Object.assign(mDelReval.repository, {
      save: async () => { saved = true; },
      remove: async () => { deleted = true; },
      inbox: async () => { throw new Error('inbox_get_down'); },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          searchCalls++;
          if (searchCalls === 1) return Promise.resolve([a1Old, a2Row]);
          if (searchCalls === 2) return new Promise((r) => { resolveHeldReval = r; });
          return Promise.resolve(deleted ? [a1New] : [a1New, a2Row]);
        }
        if (deleted) return Promise.resolve([a1New]);
        return Promise.resolve(saved ? [a1New, a2Row] : [a1Old, a2Row]);
      }
    });
    await mDelReval.listResources('knowledge');
    await mDelReval.searchKnowledge('A');
    const saveTask = mDelReval.saveResource(a1Old, 'A-new', '', false);
    await mDelReval.listResources('inbox');
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(searchCalls, 2, 'P2-R23-01(b3): save revalidation GET must be in flight');

    assert.equal(await mDelReval.deleteResource(a2Row), true);
    assert.equal(searchCalls, 3, 'P2-R23-01(b3): delete schedules replacement revalidation GET');
    assert.deepEqual(mDelReval.resourceRows.map((r) => r.title), ['A-new']);

    resolveHeldReval([a1New, a2Row]);
    assert.equal(await saveTask, true);
    assert.deepEqual(mDelReval.resourceRows.map((r) => r.title), ['A-new'], 'P2-R23-01(b3): pre-delete revalidation cannot resurrect A-2');
  } finally {
    stopClientTimers(mDelReval);
  }

  // P2-R23-02(a): Inbox post-save GET held -> listResources('knowledge') starts & rejects -> held GET still updates inbox, selected, and resourceRows
  const mInSup = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolvePostSave;
    Object.assign(mInSup.repository, {
      save: async () => {},
      knowledge: async () => { throw new Error('know_get_down'); },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        return new Promise((r) => { resolvePostSave = r; });
      }
    });
    await mInSup.listResources('inbox');
    mInSup.selected = in1Old;
    const saveTask = mInSup.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(inboxCalls, 2, 'P2-R23-02(a): post-save inbox GET must be in flight');

    await mInSup.listResources('knowledge');
    resolvePostSave([in1New, in2]);
    assert.equal(await saveTask, true);
    assert.deepEqual(mInSup.inbox.map((r) => r.title), ['In1-new', 'In2'], 'P2-R23-02(a): inbox cache updated after supersession');
    assert.equal(mInSup.selected.title, 'In1-new', 'P2-R23-02(a): selected updated after supersession');
    assert.deepEqual(mInSup.resourceRows.map((r) => r.title), ['In1-new', 'In2'], 'P2-R23-02(a): committed resourceRows updated after rejected knowledge navigation');
  } finally {
    stopClientTimers(mInSup);
  }

  // P2-R23-02(b): Inbox post-save GET held -> listResources('knowledge') SUCCEEDS -> inbox & selected update while kSnap identity preserved
  const mInOk = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let inboxCalls = 0;
    let resolvePostSave;
    Object.assign(mInOk.repository, {
      save: async () => {},
      knowledge: async () => [k1],
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        return new Promise((r) => { resolvePostSave = r; });
      }
    });
    await mInOk.listResources('inbox');
    mInOk.selected = in1Old;
    const saveTask = mInOk.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mInOk.listResources('knowledge');
    const kSnap = mInOk.resourceRows;
    resolvePostSave([in1New, in2]);
    assert.equal(await saveTask, true);
    assert.deepEqual(mInOk.inbox.map((r) => r.title), ['In1-new', 'In2'], 'P2-R23-02(b): inbox cache updated');
    assert.equal(mInOk.selected.title, 'In1-new', 'P2-R23-02(b): selected updated');
    assert.equal(mInOk.resourceRows, kSnap, 'P2-R23-02(b): loaded knowledge reference identity preserved');
  } finally {
    stopClientTimers(mInOk);
  }

  // P2-R23-03: Foreground listResources('inbox') shares inboxRead.change fence with refreshInboxSnapshot
  const mFence = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const inOld = makeRow('in-1', 'inbox', 'In1-old');
    const inNew = makeRow('in-1', 'inbox', 'In1-new');
    let inboxCalls = 0;
    let resolveStale;
    Object.assign(mFence.repository, {
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return new Promise((r) => { resolveStale = r; });
        return Promise.resolve([inNew]);
      }
    });
    const listTask = mFence.listResources('inbox');
    mFence.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));
    await mFence.refreshInboxSnapshot(true);
    assert.deepEqual(mFence.inbox.map((r) => r.title), ['In1-new']);
    assert.deepEqual(mFence.resourceRows.map((r) => r.title), ['In1-new']);

    resolveStale([inOld]);
    await listTask;
    assert.equal(inboxCalls, 2, 'P2-R23-03: reuses authoritative snapshot without redundant GET #3');
    assert.deepEqual(mFence.inbox.map((r) => r.title), ['In1-new'], 'P2-R23-03: stale foreground GET cannot regress inbox cache');
    assert.deepEqual(mFence.resourceRows.map((r) => r.title), ['In1-new'], 'P2-R23-03: stale foreground GET cannot regress resourceRows');
  } finally {
    stopClientTimers(mFence);
  }
});

test('P2-R24-01 & P2-R24-02: superseded inbox save + WS invalidation syncs selected and replyTo/processInbox share inbox change fence', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R24-01(a): Combined R23-02 + R23-03 with SUCCESSFUL knowledge navigation (GET A released BEFORE GET B resolves)
  const mCombOk = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let inboxCalls = 0;
    let resolveA;
    let resolveB;
    Object.assign(mCombOk.repository, {
      save: async () => {},
      knowledge: async () => [k1],
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolveA = r; });
        return new Promise((r) => { resolveB = r; });
      }
    });
    await mCombOk.listResources('inbox');
    mCombOk.selected = in1Old;
    const saveTask = mCombOk.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mCombOk.listResources('knowledge');
    const kSnap = mCombOk.resourceRows;

    mCombOk.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));
    const getBTask = mCombOk.refreshInboxSnapshot(true);
    // Release stale GET A BEFORE replacement GET B resolves
    resolveA([in1Old, in2]);
    assert.equal(await saveTask, true, 'P2-R24-01(a): saveResource settles cleanly when GET B already in flight');
    assert.equal(mCombOk.resourceRows, kSnap, 'P2-R24-01(a): loaded knowledge reference identity preserved');

    resolveB([in1New, in2]);
    await getBTask;
    assert.deepEqual(mCombOk.inbox.map((r) => r.title), ['In1-new', 'In2'], 'P2-R24-01(a): inbox cache updated by GET B');
    assert.equal(mCombOk.selected.title, 'In1-new', 'P2-R24-01(a): selected synced when replacement GET B completes');
    assert.equal(mCombOk.resourceRows, kSnap, 'P2-R24-01(a): kSnap identity still preserved');
  } finally {
    stopClientTimers(mCombOk);
  }

  // P2-R24-01(b): Same combined interleaving with REJECTED knowledge navigation
  const mCombRej = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolveA;
    let resolveB;
    Object.assign(mCombRej.repository, {
      save: async () => {},
      knowledge: async () => { throw new Error('know_get_down'); },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolveA = r; });
        return new Promise((r) => { resolveB = r; });
      }
    });
    await mCombRej.listResources('inbox');
    mCombRej.selected = in1Old;
    const saveTask = mCombRej.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mCombRej.listResources('knowledge');
    mCombRej.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));
    const getBTask = mCombRej.refreshInboxSnapshot(true);

    resolveA([in1Old, in2]);
    assert.equal(await saveTask, true);
    resolveB([in1New, in2]);
    await getBTask;
    assert.deepEqual(mCombRej.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(mCombRej.selected.title, 'In1-new', 'P2-R24-01(b): selected synced on GET B');
    assert.deepEqual(mCombRej.resourceRows.map((r) => r.title), ['In1-new', 'In2'], 'P2-R24-01(b): committed resourceRows updated on GET B');
  } finally {
    stopClientTimers(mCombRej);
  }

  // P2-R24-01(c): WS inbox invalidation with NO manually started GET B -> reconcileAfterSave triggers replacement GET B automatically
  const mAutoB = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolveA;
    Object.assign(mAutoB.repository, {
      save: async () => {},
      knowledge: async () => { throw new Error('know_get_down'); },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolveA = r; });
        return Promise.resolve([in1New, in2]);
      }
    });
    await mAutoB.listResources('inbox');
    mAutoB.selected = in1Old;
    const saveTask = mAutoB.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mAutoB.listResources('knowledge');
    mAutoB.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));
    resolveA([in1Old, in2]);
    assert.equal(await saveTask, true);
    assert.equal(inboxCalls, 3, 'P2-R24-01(c): reconcileAfterSave automatically issues replacement GET B');
    assert.deepEqual(mAutoB.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(mAutoB.selected.title, 'In1-new');
    assert.deepEqual(mAutoB.resourceRows.map((r) => r.title), ['In1-new', 'In2']);
  } finally {
    stopClientTimers(mAutoB);
  }

  // P2-R24-02(a): replyTo() with held pre-mutation GET, rejected post-mutation GET, and cross-kind knowledge variant
  const mRep1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Rep = makeRow('in-1', 'inbox', 'In1-replied');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolvePreGet;
    Object.assign(mRep1.repository, {
      reply: async () => in1Rep,
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolvePreGet = r; });
        return Promise.reject(new Error('inbox_get_down'));
      }
    });
    await mRep1.listResources('inbox');
    mRep1.selected = in1Old;
    const preGet = mRep1.refreshInboxSnapshot(true);
    assert.equal(await mRep1.replyTo(in1Old, 'ok'), true, 'P2-R24-02(a1): replyTo returns true despite post-mutation GET failure');
    assert.deepEqual(mRep1.inbox.map((r) => r.title), ['In1-replied', 'In2']);
    assert.equal(mRep1.selected.title, 'In1-replied');
    assert.deepEqual(mRep1.resourceRows.map((r) => r.title), ['In1-replied', 'In2']);

    resolvePreGet([in1Old, in2]);
    await preGet;
    assert.deepEqual(mRep1.inbox.map((r) => r.title), ['In1-replied', 'In2'], 'P2-R24-02(a1): stale pre-mutation GET fenced');
    assert.equal(mRep1.selected.title, 'In1-replied', 'P2-R24-02(a1): selected stays replied');
    assert.deepEqual(mRep1.resourceRows.map((r) => r.title), ['In1-replied', 'In2'], 'P2-R24-02(a1): committed resourceRows stays replied');
  } finally {
    stopClientTimers(mRep1);
  }

  const mRep2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Rep = makeRow('in-1', 'inbox', 'In1-replied');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let inboxCalls = 0;
    let resolvePreGet;
    Object.assign(mRep2.repository, {
      reply: async () => in1Rep,
      knowledge: async () => [k1],
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolvePreGet = r; });
        return Promise.resolve([in1Rep, in2]);
      }
    });
    await mRep2.listResources('inbox');
    mRep2.selected = in1Old;
    const preGet = mRep2.refreshInboxSnapshot(true);
    await mRep2.listResources('knowledge');
    const kSnap = mRep2.resourceRows;
    assert.equal(await mRep2.replyTo(in1Old, 'ok'), true);
    resolvePreGet([in1Old, in2]);
    await preGet;
    assert.deepEqual(mRep2.inbox.map((r) => r.title), ['In1-replied', 'In2']);
    assert.equal(mRep2.selected.title, 'In1-replied');
    assert.equal(mRep2.resourceRows, kSnap, 'P2-R24-02(a2): cross-kind knowledge reference identity preserved');
  } finally {
    stopClientTimers(mRep2);
  }

  // P2-R24-02(b): processInbox() mirror
  const mProc1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Done = makeRow('in-1', 'inbox', 'In1-done');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolvePreGet;
    Object.assign(mProc1.repository, {
      processInbox: async () => in1Done,
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolvePreGet = r; });
        return Promise.reject(new Error('inbox_get_down'));
      }
    });
    await mProc1.listResources('inbox');
    mProc1.selected = in1Old;
    const preGet = mProc1.refreshInboxSnapshot(true);
    await mProc1.processInbox(in1Old);
    assert.deepEqual(mProc1.inbox.map((r) => r.title), ['In1-done', 'In2']);
    assert.equal(mProc1.selected.title, 'In1-done');
    assert.deepEqual(mProc1.resourceRows.map((r) => r.title), ['In1-done', 'In2']);

    resolvePreGet([in1Old, in2]);
    await preGet;
    assert.deepEqual(mProc1.inbox.map((r) => r.title), ['In1-done', 'In2'], 'P2-R24-02(b1): stale pre-mutation GET fenced');
    assert.equal(mProc1.selected.title, 'In1-done');
    assert.deepEqual(mProc1.resourceRows.map((r) => r.title), ['In1-done', 'In2']);
  } finally {
    stopClientTimers(mProc1);
  }

  const mProc2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Done = makeRow('in-1', 'inbox', 'In1-done');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let inboxCalls = 0;
    let resolvePreGet;
    Object.assign(mProc2.repository, {
      processInbox: async () => in1Done,
      knowledge: async () => [k1],
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolvePreGet = r; });
        return Promise.resolve([in1Done, in2]);
      }
    });
    await mProc2.listResources('inbox');
    mProc2.selected = in1Old;
    const preGet = mProc2.refreshInboxSnapshot(true);
    await mProc2.listResources('knowledge');
    const kSnap = mProc2.resourceRows;
    await mProc2.processInbox(in1Old);
    resolvePreGet([in1Old, in2]);
    await preGet;
    assert.deepEqual(mProc2.inbox.map((r) => r.title), ['In1-done', 'In2']);
    assert.equal(mProc2.selected.title, 'In1-done');
    assert.equal(mProc2.resourceRows, kSnap, 'P2-R24-02(b2): cross-kind knowledge reference identity preserved');
  } finally {
    stopClientTimers(mProc2);
  }
});

test('P2-R25-01 & P2-R25-02: obsolete pending replacement GET triggers current-gen refresh and replyTo preserves success across selection changes', async () => {
  const makeRow = (id, kind, title = id) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, kind);
    r.manager = 'mgr-a';
    return r;
  };

  // P2-R25-01(a): Inbox with two consecutive WS invalidations (N+1 held GET B, then N+2) + successful knowledge navigation
  const mInOk = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let inboxCalls = 0;
    let resolveA;
    let resolveB;
    Object.assign(mInOk.repository, {
      save: async () => {},
      knowledge: async () => [k1],
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolveA = r; });
        if (inboxCalls === 3) return new Promise((r) => { resolveB = r; });
        return Promise.resolve([in1New, in2]);
      }
    });
    await mInOk.listResources('inbox');
    mInOk.selected = in1Old;
    const saveTask = mInOk.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mInOk.listResources('knowledge');
    const kSnap = mInOk.resourceRows;

    mInOk.event(JSON.stringify({ type: 'inbox', id: 'in-1' })); // N+1
    const getBTask = mInOk.refreshInboxSnapshot(true); // GET B at N+1
    mInOk.event(JSON.stringify({ type: 'inbox', id: 'in-1' })); // N+2 (GET B now obsolete)

    resolveA([in1Old, in2]);
    assert.equal(await saveTask, true, 'P2-R25-01(a): saveResource issues current-gen GET C and settles true');
    resolveB([in1Old, in2]);
    await getBTask;

    assert.equal(inboxCalls, 4, 'P2-R25-01(a): initial + A + obsolete B + current-gen C');
    assert.deepEqual(mInOk.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(mInOk.selected.title, 'In1-new');
    assert.equal(mInOk.resourceRows, kSnap, 'P2-R25-01(a): strict kSnap reference identity preserved');
  } finally {
    stopClientTimers(mInOk);
  }

  // P2-R25-01(b1): Inbox two-invalidation obsolete-GET-B race with REJECTED knowledge navigation
  const mInRej = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1New = makeRow('in-1', 'inbox', 'In1-new');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let inboxCalls = 0;
    let resolveA;
    let resolveB;
    Object.assign(mInRej.repository, {
      save: async () => {},
      knowledge: async () => { throw new Error('know_get_down'); },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        if (inboxCalls === 2) return new Promise((r) => { resolveA = r; });
        if (inboxCalls === 3) return new Promise((r) => { resolveB = r; });
        return Promise.resolve([in1New, in2]);
      }
    });
    await mInRej.listResources('inbox');
    mInRej.selected = in1Old;
    const saveTask = mInRej.saveResource(in1Old, 'In1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mInRej.listResources('knowledge');
    mInRej.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));
    const getBTask = mInRej.refreshInboxSnapshot(true);
    mInRej.event(JSON.stringify({ type: 'inbox', id: 'in-1' }));

    resolveA([in1Old, in2]);
    assert.equal(await saveTask, true);
    resolveB([in1Old, in2]);
    await getBTask;

    assert.equal(inboxCalls, 4);
    assert.deepEqual(mInRej.inbox.map((r) => r.title), ['In1-new', 'In2']);
    assert.equal(mInRej.selected.title, 'In1-new');
    assert.deepEqual(mInRej.resourceRows.map((r) => r.title), ['In1-new', 'In2'], 'P2-R25-01(b1): committed resourceRows converges to In1-new');
  } finally {
    stopClientTimers(mInRej);
  }

  // P2-R25-01(b2): Symmetric todo two-invalidation obsolete-GET-B race with successful knowledge navigation
  const mTodo = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const t1Old = makeRow('t-1', 'todo', 'T1-old');
    const t1New = makeRow('t-1', 'todo', 'T1-new');
    const t2 = makeRow('t-2', 'todo', 'T2');
    const k1 = makeRow('k-1', 'knowledge', 'K1');
    let todosCalls = 0;
    let resolveA;
    let resolveB;
    Object.assign(mTodo.repository, {
      save: async () => {},
      knowledge: async () => [k1],
      todos: () => {
        todosCalls++;
        if (todosCalls === 1) return Promise.resolve([t1Old, t2]);
        if (todosCalls === 2) return new Promise((r) => { resolveA = r; });
        if (todosCalls === 3) return new Promise((r) => { resolveB = r; });
        return Promise.resolve([t1New, t2]);
      }
    });
    await mTodo.listResources('todo');
    mTodo.selected = t1Old;
    const saveTask = mTodo.saveResource(t1Old, 'T1-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await mTodo.listResources('knowledge');
    const kSnap = mTodo.resourceRows;

    mTodo.event(JSON.stringify({ type: 'todo', id: 't-1' }));
    const getBTask = mTodo.refreshTodosSnapshot(true);
    mTodo.event(JSON.stringify({ type: 'todo', id: 't-1' }));

    resolveA([t1Old, t2]);
    assert.equal(await saveTask, true);
    resolveB([t1Old, t2]);
    await getBTask;

    assert.equal(todosCalls, 4, 'P2-R25-01(b2): todo issues current-gen GET C');
    assert.deepEqual(mTodo.todos.map((r) => r.title), ['T1-new', 'T2']);
    assert.equal(mTodo.selected.title, 'T1-new');
    assert.equal(mTodo.resourceRows, kSnap, 'P2-R25-01(b2): kSnap reference identity preserved');
  } finally {
    stopClientTimers(mTodo);
  }

  // P2-R25-02(a): replyTo() with post-reply GET held, selection changed to In2, GET resolves
  const mRepRes = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Rep = makeRow('in-1', 'inbox', 'In1-replied');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let replyCalls = 0;
    let inboxCalls = 0;
    let resolvePostGet;
    Object.assign(mRepRes.repository, {
      reply: async () => { replyCalls++; return in1Rep; },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        return new Promise((r) => { resolvePostGet = r; });
      }
    });
    await mRepRes.listResources('inbox');
    mRepRes.selected = in1Old;
    const repTask = mRepRes.replyTo(in1Old, 'ok');
    await new Promise((r) => setTimeout(r, 5));
    mRepRes.selected = in2;
    resolvePostGet([in1Rep, in2]);
    assert.equal(await repTask, true, 'P2-R25-02(a): replyTo stays true after selection change (GET resolves)');
    assert.equal(replyCalls, 1, 'P2-R25-02(a): no duplicate reply dispatch');
    assert.equal(mRepRes.selected.id, 'in-2', 'P2-R25-02(a): new selection preserved');
    assert.deepEqual(mRepRes.inbox.map((r) => r.title), ['In1-replied', 'In2']);
    assert.deepEqual(mRepRes.resourceRows.map((r) => r.title), ['In1-replied', 'In2']);
  } finally {
    stopClientTimers(mRepRes);
  }

  // P2-R25-02(b): replyTo() with post-reply GET held, selection changed to In2, GET rejects
  const mRepRej = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const in1Old = makeRow('in-1', 'inbox', 'In1-old');
    const in1Rep = makeRow('in-1', 'inbox', 'In1-replied');
    const in2 = makeRow('in-2', 'inbox', 'In2');
    let replyCalls = 0;
    let inboxCalls = 0;
    let rejectPostGet;
    Object.assign(mRepRej.repository, {
      reply: async () => { replyCalls++; return in1Rep; },
      inbox: () => {
        inboxCalls++;
        if (inboxCalls === 1) return Promise.resolve([in1Old, in2]);
        return new Promise((_r, rej) => { rejectPostGet = rej; });
      }
    });
    await mRepRej.listResources('inbox');
    mRepRej.selected = in1Old;
    const repTask = mRepRej.replyTo(in1Old, 'ok');
    await new Promise((r) => setTimeout(r, 5));
    mRepRej.selected = in2;
    rejectPostGet(new Error('inbox_get_down'));
    assert.equal(await repTask, true, 'P2-R25-02(b): replyTo stays true after selection change (GET rejects)');
    assert.equal(replyCalls, 1, 'P2-R25-02(b): no duplicate reply dispatch');
    assert.equal(mRepRej.selected.id, 'in-2', 'P2-R25-02(b): new selection preserved');
    assert.deepEqual(mRepRej.inbox.map((r) => r.title), ['In1-replied', 'In2']);
    assert.deepEqual(mRepRej.resourceRows.map((r) => r.title), ['In1-replied', 'In2']);
  } finally {
    stopClientTimers(mRepRej);
  }
});

test('P2-R26-01: failed search clearing triggers fenced replacement unfiltered knowledge refresh without reclaiming foreground ownership', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1: Astra's exact reproduction — filtered save GET A held -> searchKnowledge('') GET B rejects -> GET A releases []
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    const archiveCalls = [];
    Object.assign(m1.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return Promise.reject(new Error('clear_get_down'));
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m1.listResources('knowledge');
    m1.selected = oldK;
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1.searchKnowledge('Old');

    const saveTask = m1.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await m1.searchKnowledge('');
    resolveFilteredA([]);

    assert.equal(await saveTask, true, 'P2-R26-01(1): acknowledged save returns true');
    assert.equal(m1.knowledge[0]?.title, 'New', 'P2-R26-01(1): knowledge cache updated to New');
    assert.equal(m1.selected.title, 'New', 'P2-R26-01(1): selected updated to New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New'], 'P2-R26-01(1): final archive snapshot is [New]');
    assert.deepEqual(m1.resourceRows, [], 'P2-R26-01(1): committed filtered results are []');
    assert.equal(saveCalls, 1, 'P2-R26-01(1): zero duplicate mutation dispatches');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: searchKnowledge('') GET B is still PENDING when GET A releases -> no duplicate GET C, GET B updates all projections
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let resolveClearB;
    const archiveCalls = [];
    Object.assign(m2.repository, {
      save: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        return new Promise((r) => { resolveClearB = r; });
      }
    });
    await m2.listResources('knowledge');
    m2.selected = oldK;
    const origIndex = m2.indexKnowledgeArchive.bind(m2);
    m2.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m2.searchKnowledge('Old');

    const saveTask = m2.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m2.searchKnowledge('');
    resolveFilteredA([]);
    assert.equal(await saveTask, true);
    assert.equal(unfilteredCalls, 2, 'P2-R26-01(2): must NOT spawn duplicate GET C while current-gen GET B is pending');

    resolveClearB([newK]);
    await clearTask;
    assert.equal(m2.knowledge[0]?.title, 'New');
    assert.equal(m2.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m2.resourceRows.map((r) => r.title), ['New']);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3: Loaded cross-kind inbox view took foreground after failed searchKnowledge('') -> replacement refresh preserves inboxSnap identity
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    const archiveCalls = [];
    Object.assign(m3.repository, {
      save: async () => { saved = true; },
      inbox: async () => [in1],
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return Promise.reject(new Error('clear_get_down'));
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m3.listResources('knowledge');
    m3.selected = oldK;
    const origIndex = m3.indexKnowledgeArchive.bind(m3);
    m3.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m3.searchKnowledge('Old');

    const saveTask = m3.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await m3.searchKnowledge('');
    await m3.listResources('inbox');
    const inboxSnap = m3.resourceRows;
    resolveFilteredA([]);

    assert.equal(await saveTask, true);
    assert.equal(m3.knowledge[0]?.title, 'New', 'P2-R26-01(3): knowledge cache updated to New');
    assert.equal(m3.selected.title, 'New', 'P2-R26-01(3): selected updated to New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New'], 'P2-R26-01(3): archive updated to [New]');
    assert.equal(m3.resourceRows, inboxSnap, 'P2-R26-01(3): inbox foreground reference identity preserved');
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R27-01: late rejection of delegated unfiltered knowledge read triggers one bounded fenced recovery without reclaiming foreground', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1: Late-rejection variant of R27 Case 2 (Astra's exact reproduction)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let rejectClearB;
    const archiveCalls = [];
    Object.assign(m1.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m1.listResources('knowledge');
    m1.selected = oldK;
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1.searchKnowledge('Old');

    const saveTask = m1.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m1.searchKnowledge('');
    resolveFilteredA([]);
    assert.equal(await saveTask, true);
    assert.equal(unfilteredCalls, 2, 'P2-R27-01(1): no duplicate GET C while B is pending');

    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 3, 'P2-R27-01(1): recovery GET C issued after delegated B rejects');
    assert.equal(saveCalls, 1, 'P2-R27-01(1): zero duplicate mutation dispatches');
    assert.equal(m1.knowledge[0]?.title, 'New');
    assert.equal(m1.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m1.resourceRows, []);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: Loaded cross-kind inboxSnap equivalent — recovery updates cache/selected/archive without reclaiming inbox
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let rejectClearB;
    const archiveCalls = [];
    Object.assign(m2.repository, {
      save: async () => {},
      inbox: async () => [in1],
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.resolve([newK]);
      }
    });
    await m2.listResources('knowledge');
    m2.selected = oldK;
    const origIndex = m2.indexKnowledgeArchive.bind(m2);
    m2.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m2.searchKnowledge('Old');

    const saveTask = m2.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m2.searchKnowledge('');
    resolveFilteredA([]);
    assert.equal(await saveTask, true);

    await m2.listResources('inbox');
    const inboxSnap = m2.resourceRows;
    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 3);
    assert.equal(m2.knowledge[0]?.title, 'New');
    assert.equal(m2.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.equal(m2.resourceRows, inboxSnap, 'P2-R27-01(2): inboxSnap reference identity preserved');
  } finally {
    stopClientTimers(m2);
  }

  // Case 3a: Bounded retry — recovery GET C ALSO rejects -> strictly 1 recovery attempt
  const m3a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let rejectClearB;
    Object.assign(m3a.repository, {
      save: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.reject(new Error('recovery_also_down'));
      }
    });
    await m3a.listResources('knowledge');
    await m3a.searchKnowledge('Old');
    const saveTask = m3a.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m3a.searchKnowledge('');
    resolveFilteredA([]);
    assert.equal(await saveTask, true);
    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 3, 'P2-R27-01(3a): strictly 1 bounded recovery attempt');
  } finally {
    stopClientTimers(m3a);
  }

  // Case 3b: Retired ownership — resetPendingSignalState() before GET B rejects -> NO recovery across retired scope
  const m3b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let rejectClearB;
    Object.assign(m3b.repository, {
      save: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.resolve([]);
      }
    });
    await m3b.listResources('knowledge');
    await m3b.searchKnowledge('Old');
    const saveTask = m3b.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m3b.searchKnowledge('');
    resolveFilteredA([]);
    assert.equal(await saveTask, true);
    m3b.resetPendingSignalState(false);
    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 2, 'P2-R27-01(3b): no recovery after retired generation/scope reset');
  } finally {
    stopClientTimers(m3b);
  }

  // Case 4: Symmetric deleteResource delegated-pending late-rejection recovery
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeK('k-a', 'A-old');
    const aNew = makeK('k-a', 'A-new');
    const bRow = makeK('k-b', 'B');
    let setupDone = false;
    let filteredCalls = 0;
    let postSetupUnfiltered = 0;
    let resolveHeldSaveBg;
    let resolveDelFiltered;
    let rejectClearB;
    const archiveCalls = [];
    Object.assign(m4.repository, {
      save: async () => {},
      remove: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([aOld]);
          if (filteredCalls === 2) return Promise.resolve([aNew]);
          if (filteredCalls === 3) return new Promise((r) => { resolveDelFiltered = r; });
          return Promise.resolve([aNew]);
        }
        if (!setupDone) return Promise.resolve([aOld, bRow]);
        postSetupUnfiltered++;
        if (postSetupUnfiltered === 1) return new Promise((r) => { resolveHeldSaveBg = r; });
        if (postSetupUnfiltered === 2) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.resolve([aNew]);
      }
    });
    await m4.listResources('knowledge');
    setupDone = true;
    m4.selected = aOld;
    await m4.searchKnowledge('A');
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const saveATask = m4.saveResource(aOld, 'A-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(postSetupUnfiltered, 1);

    const delTask = m4.deleteResource(bRow);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m4.searchKnowledge('');
    resolveDelFiltered([aNew]);
    assert.equal(await delTask, true);
    assert.equal(postSetupUnfiltered, 2, 'P2-R27-01(4): delete delegates to pending GET B without duplicate GET C');

    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(postSetupUnfiltered, 3, 'P2-R27-01(4): recovery GET C issued after delegated B rejects');
    assert.deepEqual(m4.knowledge.map((r) => r.title), ['A-new']);
    assert.equal(m4.selected.title, 'A-new');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new']);

    // Stale pre-delete saveA bg GET #1 [A-new, B] cannot resurrect B
    resolveHeldSaveBg([aNew, bRow]);
    assert.equal(await saveATask, true);
    assert.deepEqual(m4.knowledge.map((r) => r.title), ['A-new'], 'P2-R27-01(4): stale GET #1 cannot resurrect B');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new']);
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R28-01: delegated recovery works from initial knowledgeCacheSeq === 0 after filtered-only read', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const m = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saveCalls = 0;
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    let resolveFilteredA;
    let rejectClearB;
    const archiveCalls = [];
    Object.assign(m.repository, {
      save: async () => { saveCalls++; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveFilteredA = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return new Promise((_r, rej) => { rejectClearB = rej; });
        return Promise.resolve([newK]);
      }
    });

    // NO initial listResources('knowledge'): knowledgeCacheSeq stays 0
    await m.searchKnowledge('Old');
    m.selected = oldK;
    const origIndex = m.indexKnowledgeArchive.bind(m);
    m.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const saveTask = m.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = m.searchKnowledge(''); // kSeq = 1
    resolveFilteredA([]);
    assert.equal(await saveTask, true, 'P2-R28-01: save returns true while GET B pending');
    assert.equal(unfilteredCalls, 1, 'P2-R28-01: no duplicate GET while delegated GET B is pending');

    rejectClearB(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 2, 'P2-R28-01: exactly one recovery GET C issued from afterSeq === 0');
    assert.equal(saveCalls, 1, 'P2-R28-01: zero duplicate mutation dispatches');
    assert.equal(m.knowledge[0]?.title, 'New', 'P2-R28-01: knowledge cache converged to New');
    assert.equal(m.selected.title, 'New', 'P2-R28-01: selected converged to New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New'], 'P2-R28-01: archive converged to [New]');
    assert.deepEqual(m.resourceRows, [], 'P2-R28-01: committed filtered resourceRows is []');
  } finally {
    stopClientTimers(m);
  }
});

test('P2-R29-01: mid-refresh supersession triggers one bounded recovery in both response orderings for save and delete', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };

  // Ordering 1 (Astra's exact repro): superseded bg GET B resolves BEFORE newer searchKnowledge('') GET C rejects
  const mOrd1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let unfilteredCalls = 0;
    let resolveBgB;
    let rejectClearC;
    const archiveCalls = [];
    Object.assign(mOrd1.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((r) => { resolveBgB = r; });
        if (unfilteredCalls === 3) return new Promise((_r, rej) => { rejectClearC = rej; });
        return Promise.resolve([newK]);
      }
    });
    await mOrd1.listResources('knowledge');
    mOrd1.selected = oldK;
    const origIndex = mOrd1.indexKnowledgeArchive.bind(mOrd1);
    mOrd1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await mOrd1.searchKnowledge('Old');

    const saveTask = mOrd1.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(unfilteredCalls, 2, 'P2-R29-01(1): bg GET B must be in flight');

    const clearTask = mOrd1.searchKnowledge(''); // GET C supersedes GET B
    resolveBgB([newK]); // GET B loses sequence fence
    assert.equal(await saveTask, true);
    assert.equal(unfilteredCalls, 3, 'P2-R29-01(1): no duplicate GET D while GET C pending');

    rejectClearC(new Error('clear_get_down'));
    await clearTask;
    assert.equal(unfilteredCalls, 4, 'P2-R29-01(1): recovery GET D issued after GET C rejects');
    assert.equal(saveCalls, 1, 'P2-R29-01(1): zero duplicate mutation dispatches');
    assert.equal(mOrd1.knowledge[0]?.title, 'New');
    assert.equal(mOrd1.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(mOrd1.resourceRows, []);
  } finally {
    stopClientTimers(mOrd1);
  }

  // Ordering 2a: newer GET C rejects BEFORE superseded bg GET B resolves (recovery GET D succeeds)
  const mOrd2a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let unfilteredCalls = 0;
    let resolveBgB;
    let rejectClearC;
    const archiveCalls = [];
    Object.assign(mOrd2a.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((r) => { resolveBgB = r; });
        if (unfilteredCalls === 3) return new Promise((_r, rej) => { rejectClearC = rej; });
        return Promise.resolve([newK]);
      }
    });
    await mOrd2a.listResources('knowledge');
    mOrd2a.selected = oldK;
    const origIndex = mOrd2a.indexKnowledgeArchive.bind(mOrd2a);
    mOrd2a.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await mOrd2a.searchKnowledge('Old');

    const saveTask = mOrd2a.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = mOrd2a.searchKnowledge('');
    rejectClearC(new Error('clear_get_down'));
    await clearTask;
    resolveBgB([newK]);
    assert.equal(await saveTask, true);

    assert.equal(unfilteredCalls, 4, 'P2-R29-01(2a): exactly one recovery GET D, no duplicate GET E');
    assert.equal(saveCalls, 1);
    assert.equal(mOrd2a.knowledge[0]?.title, 'New');
    assert.equal(mOrd2a.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(mOrd2a.resourceRows, []);
  } finally {
    stopClientTimers(mOrd2a);
  }

  // Ordering 2b: newer GET C rejects -> recovery GET D ALSO rejects -> THEN GET B resolves (strictly 1 bounded retry)
  const mOrd2b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    let saved = false;
    let unfilteredCalls = 0;
    let resolveBgB;
    let rejectClearC;
    Object.assign(mOrd2b.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((r) => { resolveBgB = r; });
        if (unfilteredCalls === 3) return new Promise((_r, rej) => { rejectClearC = rej; });
        return Promise.reject(new Error('recovery_also_down'));
      }
    });
    await mOrd2b.listResources('knowledge');
    await mOrd2b.searchKnowledge('Old');
    const saveTask = mOrd2b.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearTask = mOrd2b.searchKnowledge('');
    rejectClearC(new Error('clear_get_down'));
    await clearTask;
    resolveBgB([oldK]);
    assert.equal(await saveTask, true);
    assert.equal(unfilteredCalls, 4, 'P2-R29-01(2b): strictly 1 bounded recovery GET D, no GET E');
  } finally {
    stopClientTimers(mOrd2b);
  }

  // Case 3: Ordinary direct refresh failure (no supersession) -> strictly 0 retries
  const mDirect = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    let saved = false;
    let unfilteredCalls = 0;
    Object.assign(mDirect.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(saved ? [] : [oldK]);
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        return Promise.reject(new Error('direct_bg_down'));
      }
    });
    await mDirect.listResources('knowledge');
    await mDirect.searchKnowledge('Old');
    assert.equal(await mDirect.saveResource(oldK, 'New', '', false), true);
    assert.equal(unfilteredCalls, 2, 'P2-R29-01(3): ordinary direct refresh failure does not retry');
  } finally {
    stopClientTimers(mDirect);
  }

  // Case 4: Symmetric deleteResource mid-refresh supersession (Ordering 1)
  const mDel = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeK('k-a', 'A-old');
    const aNew = makeK('k-a', 'A-new');
    const bRow = makeK('k-b', 'B');
    let setupDone = false;
    let savedA = false;
    let postSetupUnfiltered = 0;
    let resolveHeldSaveBg;
    let resolveDelBgB;
    let rejectClearC;
    const archiveCalls = [];
    Object.assign(mDel.repository, {
      save: async () => { savedA = true; },
      remove: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) return Promise.resolve(savedA ? [aNew] : [aOld]);
        if (!setupDone) return Promise.resolve([aOld, bRow]);
        postSetupUnfiltered++;
        if (postSetupUnfiltered === 1) return new Promise((r) => { resolveHeldSaveBg = r; });
        if (postSetupUnfiltered === 2) return new Promise((r) => { resolveDelBgB = r; });
        if (postSetupUnfiltered === 3) return new Promise((_r, rej) => { rejectClearC = rej; });
        return Promise.resolve([aNew]);
      }
    });
    await mDel.listResources('knowledge');
    setupDone = true;
    mDel.selected = aOld;
    await mDel.searchKnowledge('A');
    const origIndex = mDel.indexKnowledgeArchive.bind(mDel);
    mDel.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };

    const saveATask = mDel.saveResource(aOld, 'A-new', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const delTask = mDel.deleteResource(bRow);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(postSetupUnfiltered, 2, 'P2-R29-01(4): delete replacement bg GET B must be in flight');

    const clearTask = mDel.searchKnowledge('');
    resolveDelBgB([aNew]);
    assert.equal(await delTask, true);
    assert.equal(postSetupUnfiltered, 3, 'P2-R29-01(4): no duplicate GET D while GET C pending');

    rejectClearC(new Error('clear_get_down'));
    await clearTask;
    assert.equal(postSetupUnfiltered, 4, 'P2-R29-01(4): recovery GET D issued after GET C rejects');
    assert.deepEqual(mDel.knowledge.map((r) => r.title), ['A-new']);
    assert.equal(mDel.selected.title, 'A-new');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new']);

    resolveHeldSaveBg([aNew, bRow]);
    assert.equal(await saveATask, true);
    assert.deepEqual(mDel.knowledge.map((r) => r.title), ['A-new'], 'P2-R29-01(4): stale GET #1 cannot resurrect B');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['A-new']);
  } finally {
    stopClientTimers(mDel);
  }
});

test('P2-R30-01: failed superseding same-query filtered search triggers bounded revalidation in both orderings without clobbering cross-kind views', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Ordering 1 (Astra's exact repro): superseding same-query GET B rejects BEFORE GET A resolves
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let filteredCalls = 0;
    let resolveA;
    const archiveCalls = [];
    Object.assign(m1.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return Promise.reject(new Error('same_query_get_b_down'));
          return Promise.resolve([]);
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m1.listResources('knowledge');
    m1.selected = oldK;
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1.searchKnowledge('Old');

    const saveTask = m1.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    await m1.searchKnowledge('Old'); // GET B rejects
    resolveA([]); // GET A discarded by resourceListSeq

    assert.equal(await saveTask, true, 'P2-R30-01(1): save returns true');
    assert.equal(saveCalls, 1, 'P2-R30-01(1): single mutation dispatch');
    assert.equal(filteredCalls, 4, 'P2-R30-01(1): initial + A + failed B + recovery C');
    assert.equal(m1.knowledge[0]?.title, 'New');
    assert.equal(m1.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m1.resourceRows, [], 'P2-R30-01(1): stale [Old] cleared by bounded recovery C');
  } finally {
    stopClientTimers(m1);
  }

  // Ordering 2a: GET A resolves while superseding same-query GET B remains pending, followed by B rejecting
  const m2a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let filteredCalls = 0;
    let resolveA;
    let rejectB;
    const archiveCalls = [];
    Object.assign(m2a.repository, {
      save: async () => { saveCalls++; saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((_r, rej) => { rejectB = rej; });
          return Promise.resolve([]);
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m2a.listResources('knowledge');
    m2a.selected = oldK;
    const origIndex = m2a.indexKnowledgeArchive.bind(m2a);
    m2a.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m2a.searchKnowledge('Old');

    const saveTask = m2a.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m2a.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);
    assert.equal(filteredCalls, 3, 'P2-R30-01(2a): no duplicate GET C while GET B pending');

    rejectB(new Error('same_query_get_b_down'));
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R30-01(2a): recovery GET C issued after GET B rejects');
    assert.equal(saveCalls, 1);
    assert.equal(m2a.knowledge[0]?.title, 'New');
    assert.equal(m2a.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m2a.resourceRows, []);
  } finally {
    stopClientTimers(m2a);
  }

  // Ordering 2b: recovery GET C ALSO rejects -> strictly 1 bounded retry
  const m2b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    let filteredCalls = 0;
    let resolveA;
    let rejectB;
    Object.assign(m2b.repository, {
      save: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((_r, rej) => { rejectB = rej; });
          return Promise.reject(new Error('recovery_c_down'));
        }
        return Promise.resolve([oldK]);
      }
    });
    await m2b.listResources('knowledge');
    await m2b.searchKnowledge('Old');
    const saveTask = m2b.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m2b.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);
    rejectB(new Error('same_query_get_b_down'));
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R30-01(2b): strictly 1 bounded recovery attempt');
  } finally {
    stopClientTimers(m2b);
  }

  // Case 3: Cross-kind preservation during Ordering 2 -> no GET C, inboxSnap identity preserved
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let filteredCalls = 0;
    let resolveA;
    let rejectB;
    const archiveCalls = [];
    Object.assign(m3.repository, {
      save: async () => { saved = true; },
      inbox: async () => [in1],
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          return new Promise((_r, rej) => { rejectB = rej; });
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m3.listResources('knowledge');
    m3.selected = oldK;
    const origIndex = m3.indexKnowledgeArchive.bind(m3);
    m3.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m3.searchKnowledge('Old');
    const saveTask = m3.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m3.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);

    await m3.listResources('inbox');
    const inboxSnap = m3.resourceRows;
    rejectB(new Error('same_query_get_b_down'));
    await searchBTask;
    assert.equal(filteredCalls, 3, 'P2-R30-01(3): cross-kind view discharges filtered recovery without GET C');
    assert.equal(m3.resourceRows, inboxSnap, 'P2-R30-01(3): inboxSnap reference identity preserved');
    assert.equal(m3.knowledge[0]?.title, 'New');
    assert.equal(m3.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
  } finally {
    stopClientTimers(m3);
  }

  // Case 4: Ordinary direct filtered GET A failure (no supersession) -> 0 retries
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let filteredCalls = 0;
    const archiveCalls = [];
    Object.assign(m4.repository, {
      save: async () => { saved = true; },
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          return Promise.reject(new Error('direct_filtered_down'));
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m4.listResources('knowledge');
    m4.selected = oldK;
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m4.searchKnowledge('Old');
    assert.equal(await m4.saveResource(oldK, 'New', '', false), true);
    assert.equal(filteredCalls, 2, 'P2-R30-01(4): ordinary direct filtered failure does not retry');
    assert.equal(m4.knowledge[0]?.title, 'New');
    assert.equal(m4.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R31-01: delegated filtered GET discarded after failed or pending cross-kind navigation triggers bounded recovery', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1: Delegated GET B succeeds [] after rejected listResources('inbox')
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let saveCalls = 0;
    let filteredCalls = 0;
    let resolveA;
    let resolveB;
    const archiveCalls = [];
    Object.assign(m1.repository, {
      save: async () => { saveCalls++; saved = true; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveB = r; });
          return Promise.resolve([]);
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m1.listResources('knowledge');
    m1.selected = oldK;
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1.searchKnowledge('Old');

    const saveTask = m1.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m1.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);
    assert.equal(filteredCalls, 3, 'P2-R31-01(1): no duplicate GET C while GET B pending');

    await m1.listResources('inbox'); // rejects, bumping resourceListSeq without committedResourceEpoch
    resolveB([]); // succeeds, but discarded by resourceListSeq fence
    await searchBTask;

    assert.equal(filteredCalls, 4, 'P2-R31-01(1): discarded successful GET B triggers bounded recovery GET C');
    assert.equal(saveCalls, 1);
    assert.equal(m1.knowledge[0]?.title, 'New');
    assert.equal(m1.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m1.resourceRows, [], 'P2-R31-01(1): stale [Old] replaced by recovery GET C');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2: Delegated GET B succeeds [] while inboxTask is pending, followed by inbox rejection
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let filteredCalls = 0;
    let resolveA;
    let resolveB;
    let rejectInbox;
    const archiveCalls = [];
    Object.assign(m2.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((_r, rej) => { rejectInbox = rej; }),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveB = r; });
          return Promise.resolve([]);
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m2.listResources('knowledge');
    m2.selected = oldK;
    const origIndex = m2.indexKnowledgeArchive.bind(m2);
    m2.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m2.searchKnowledge('Old');

    const saveTask = m2.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m2.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);

    const inboxTask = m2.listResources('inbox');
    resolveB([]);
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R31-01(2): recovery GET C ran while inboxTask pending');
    assert.deepEqual(m2.resourceRows, [], 'P2-R31-01(2): recovery GET C updated resourceRows to []');

    rejectInbox(new Error('inbox_down'));
    await inboxTask;
    assert.deepEqual(m2.resourceRows, [], 'P2-R31-01(2): resourceRows stays [] after inbox rejection');
    assert.equal(m2.knowledge[0]?.title, 'New');
    assert.equal(m2.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3a: Pending inboxTask resolves [in1] AFTER recovery GET C settled
  const m3a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let filteredCalls = 0;
    let resolveA;
    let resolveB;
    let resolveInbox;
    Object.assign(m3a.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((r) => { resolveInbox = r; }),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveB = r; });
          return Promise.resolve([]);
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m3a.listResources('knowledge');
    m3a.selected = oldK;
    await m3a.searchKnowledge('Old');

    const saveTask = m3a.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m3a.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);

    const inboxTask = m3a.listResources('inbox');
    resolveB([]);
    await searchBTask;
    assert.equal(filteredCalls, 4);
    assert.deepEqual(m3a.resourceRows, []);

    resolveInbox([in1]);
    await inboxTask;
    assert.deepEqual(m3a.resourceRows.map((r) => r.id), ['in-1'], 'P2-R31-01(3a): inboxTask commits [in1] after recovery GET C settled');
    assert.equal(m3a.knowledge[0]?.title, 'New');
    assert.equal(m3a.selected.title, 'New');
  } finally {
    stopClientTimers(m3a);
  }

  // Case 3b: Pending inboxTask resolves [in1] WHILE recovery GET C is held -> epoch fence preserves inboxSnap identity
  const m3b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    const in1 = makeIn('in-1', 'Inbox 1');
    let saved = false;
    let filteredCalls = 0;
    let resolveA;
    let resolveB;
    let resolveC;
    let resolveInbox;
    Object.assign(m3b.repository, {
      save: async () => { saved = true; },
      inbox: () => new Promise((r) => { resolveInbox = r; }),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveB = r; });
          return new Promise((r) => { resolveC = r; });
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m3b.listResources('knowledge');
    m3b.selected = oldK;
    await m3b.searchKnowledge('Old');

    const saveTask = m3b.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m3b.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);

    const inboxTask = m3b.listResources('inbox');
    resolveB([]);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(filteredCalls, 4, 'P2-R31-01(3b): recovery GET C is held in flight');

    resolveInbox([in1]);
    await inboxTask;
    const inboxSnap = m3b.resourceRows;
    assert.deepEqual(inboxSnap.map((r) => r.id), ['in-1']);

    resolveC([]);
    await searchBTask;
    assert.equal(m3b.resourceRows, inboxSnap, 'P2-R31-01(3b): epoch fence preserves inboxSnap reference identity');
    assert.equal(m3b.knowledge[0]?.title, 'New');
    assert.equal(m3b.selected.title, 'New');
  } finally {
    stopClientTimers(m3b);
  }

  // Case 4: Recovery GET C rejects -> strictly 1 bounded retry
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const newK = makeK('k-1', 'New');
    let saved = false;
    let filteredCalls = 0;
    let resolveA;
    let resolveB;
    const archiveCalls = [];
    Object.assign(m4.repository, {
      save: async () => { saved = true; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveB = r; });
          return Promise.reject(new Error('recovery_c_down'));
        }
        return Promise.resolve(saved ? [newK] : [oldK]);
      }
    });
    await m4.listResources('knowledge');
    m4.selected = oldK;
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m4.searchKnowledge('Old');

    const saveTask = m4.saveResource(oldK, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m4.searchKnowledge('Old');
    resolveA([]);
    assert.equal(await saveTask, true);

    await m4.listResources('inbox');
    resolveB([]);
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R31-01(4): strictly 1 bounded recovery attempt');
    assert.equal(m4.knowledge[0]?.title, 'New');
    assert.equal(m4.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R32-01: overlapping knowledge saves fence stale filtered/unfiltered revalidations and preserve newer delegated recovery', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1a (Astra exact repro — rejected GET B)
  const m1a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const old2K = makeK('k-1', 'Old2');
    const newK = makeK('k-1', 'New');
    let saveCalls = 0;
    let unfilteredCalls = 0;
    let filteredCalls = 0;
    let resolveGetA;
    let rejectGetB;
    let resolveSave2Unfiltered;
    const archiveCalls = [];
    Object.assign(m1a.repository, {
      save: async () => { saveCalls++; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
          if (filteredCalls === 3) return new Promise((_r, rej) => { rejectGetB = rej; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return Promise.resolve([old2K]);
        return new Promise((r) => { resolveSave2Unfiltered = r; });
      }
    });
    await m1a.listResources('knowledge');
    m1a.selected = oldK;
    const origIndex = m1a.indexKnowledgeArchive.bind(m1a);
    m1a.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1a.searchKnowledge('Old');
    await m1a.listResources('inbox'); // rejected, activeResourceListKind = 'inbox', committed filtered 'Old'

    const save1Task = m1a.saveResource(oldK, 'Old2', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(filteredCalls, 2, 'P2-R32-01(1a): save #1 filtered revalidation GET A held');

    const save2Task = m1a.saveResource(old2K, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m1a.searchKnowledge('Old');
    resolveSave2Unfiltered([newK]);
    assert.equal(await save2Task, true, 'P2-R32-01(1a): save #2 returns true delegating to GET B');
    assert.equal(filteredCalls, 3, 'P2-R32-01(1a): no duplicate GET C while GET B pending');

    resolveGetA([old2K]);
    assert.equal(await save1Task, true, 'P2-R32-01(1a): save #1 finishes after fenced GET A');
    assert.deepEqual(m1a.resourceRows.map((r) => r.title), ['Old'], 'P2-R32-01(1a): stale GET A cannot commit [Old2]');

    rejectGetB(new Error('get_b_down'));
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R32-01(1a): recovery GET C runs after GET B rejects');
    assert.equal(saveCalls, 2);
    assert.equal(m1a.knowledge[0]?.title, 'New');
    assert.equal(m1a.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m1a.resourceRows, [], 'P2-R32-01(1a): recovery GET C clears resourceRows to []');
  } finally {
    stopClientTimers(m1a);
  }

  // Case 1b (Astra exact repro — discarded successful GET B after rejected inbox)
  const m1b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const old2K = makeK('k-1', 'Old2');
    const newK = makeK('k-1', 'New');
    let saveCalls = 0;
    let unfilteredCalls = 0;
    let filteredCalls = 0;
    let resolveGetA;
    let resolveGetB;
    let resolveSave2Unfiltered;
    const archiveCalls = [];
    Object.assign(m1b.repository, {
      save: async () => { saveCalls++; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveGetB = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return Promise.resolve([old2K]);
        return new Promise((r) => { resolveSave2Unfiltered = r; });
      }
    });
    await m1b.listResources('knowledge');
    m1b.selected = oldK;
    const origIndex = m1b.indexKnowledgeArchive.bind(m1b);
    m1b.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m1b.searchKnowledge('Old');
    await m1b.listResources('inbox');

    const save1Task = m1b.saveResource(oldK, 'Old2', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const save2Task = m1b.saveResource(old2K, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m1b.searchKnowledge('Old');
    resolveSave2Unfiltered([newK]);
    assert.equal(await save2Task, true);

    resolveGetA([old2K]);
    assert.equal(await save1Task, true);
    assert.deepEqual(m1b.resourceRows.map((r) => r.title), ['Old'], 'P2-R32-01(1b): stale GET A fenced');

    await m1b.listResources('inbox'); // rejects, advancing resourceListSeq without committedResourceEpoch
    resolveGetB([]); // succeeds, discarded by resourceListSeq
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R32-01(1b): discarded successful GET B triggers recovery GET C');
    assert.equal(saveCalls, 2);
    assert.equal(m1b.knowledge[0]?.title, 'New');
    assert.equal(m1b.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m1b.resourceRows, []);
  } finally {
    stopClientTimers(m1b);
  }

  // Case 2: GET A resolves BEFORE save #2 completes unfiltered refresh
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const old2K = makeK('k-1', 'Old2');
    const newK = makeK('k-1', 'New');
    let unfilteredCalls = 0;
    let filteredCalls = 0;
    let resolveGetA;
    let rejectGetB;
    let resolveSave2Unfiltered;
    const archiveCalls = [];
    Object.assign(m2.repository, {
      save: async () => {},
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
          if (filteredCalls === 3) return new Promise((_r, rej) => { rejectGetB = rej; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return Promise.resolve([old2K]);
        return new Promise((r) => { resolveSave2Unfiltered = r; });
      }
    });
    await m2.listResources('knowledge');
    m2.selected = oldK;
    const origIndex = m2.indexKnowledgeArchive.bind(m2);
    m2.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m2.searchKnowledge('Old');
    await m2.listResources('inbox');

    const save1Task = m2.saveResource(oldK, 'Old2', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const save2Task = m2.saveResource(old2K, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m2.searchKnowledge('Old');

    resolveGetA([old2K]);
    assert.equal(await save1Task, true);
    assert.equal(filteredCalls, 3, 'P2-R32-01(2): fenced GET A causes zero stray GET');
    assert.deepEqual(m2.resourceRows.map((r) => r.title), ['Old']);

    resolveSave2Unfiltered([newK]);
    assert.equal(await save2Task, true);
    assert.equal(filteredCalls, 3, 'P2-R32-01(2): save #2 delegates to GET B without extra GET');

    rejectGetB(new Error('get_b_down'));
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R32-01(2): recovery GET C runs after GET B rejects');
    assert.equal(m2.knowledge[0]?.title, 'New');
    assert.equal(m2.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m2.resourceRows, []);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3: Symmetric unfiltered cache mirror
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldK = makeK('k-1', 'Old');
    const old2K = makeK('k-1', 'Old2');
    const newK = makeK('k-1', 'New');
    let unfilteredCalls = 0;
    let filteredCalls = 0;
    let resolveSave2Filtered;
    let resolveU1;
    let rejectU2;
    const archiveCalls = [];
    Object.assign(m3.repository, {
      save: async () => {},
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([oldK]);
          if (filteredCalls === 2) return Promise.resolve([]);
          if (filteredCalls === 3) return new Promise((r) => { resolveSave2Filtered = r; });
          return Promise.resolve([]);
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([oldK]);
        if (unfilteredCalls === 2) return new Promise((r) => { resolveU1 = r; });
        if (unfilteredCalls === 3) return new Promise((_r, rej) => { rejectU2 = rej; });
        return Promise.resolve([newK]);
      }
    });
    await m3.listResources('knowledge');
    m3.selected = oldK;
    const origIndex = m3.indexKnowledgeArchive.bind(m3);
    m3.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m3.searchKnowledge('Old');

    const save1Task = m3.saveResource(oldK, 'Old2', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(unfilteredCalls, 2, 'P2-R32-01(3): save #1 bg unfiltered GET U1 held');

    const save2Task = m3.saveResource(old2K, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const clearU2Task = m3.searchKnowledge('');
    resolveSave2Filtered([]);
    assert.equal(await save2Task, true, 'P2-R32-01(3): save #2 delegates unfiltered recovery to GET U2');
    assert.equal(unfilteredCalls, 3);

    resolveU1([old2K]);
    assert.equal(await save1Task, true);
    assert.notEqual(m3.knowledge[0]?.title, 'Old2', 'P2-R32-01(3): fenced U1 cannot commit Old2');
    assert.equal(archiveCalls.some((snap) => snap.includes('Old2')), false, 'P2-R32-01(3): archive never receives Old2');

    rejectU2(new Error('u2_down'));
    await clearU2Task;
    assert.equal(unfilteredCalls, 4, 'P2-R32-01(3): recovery GET U3 runs after U2 rejects');
    assert.equal(m3.knowledge[0]?.title, 'New');
    assert.equal(m3.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
    assert.deepEqual(m3.resourceRows, []);
  } finally {
    stopClientTimers(m3);
  }

  // Case 4: deleteResource taking over save #1's delegated filtered recovery
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeK('k-a', 'aOld');
    const aNew = makeK('k-a', 'aNew');
    const bRow = makeK('k-b', 'B');
    let saved = false;
    let deleted = false;
    let filteredCalls = 0;
    let resolveGetA;
    let resolveGetB;
    const archiveCalls = [];
    Object.assign(m4.repository, {
      save: async () => { saved = true; },
      remove: async () => { deleted = true; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([aOld, bRow]);
          if (filteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
          if (filteredCalls === 3) return new Promise((r) => { resolveGetB = r; });
          return Promise.resolve([aNew]);
        }
        if (deleted) return Promise.resolve([aNew]);
        return Promise.resolve(saved ? [aNew, bRow] : [aOld, bRow]);
      }
    });
    await m4.listResources('knowledge');
    m4.selected = aOld;
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m4.searchKnowledge('A');

    const save1Task = m4.saveResource(aOld, 'aNew', '', false);
    await new Promise((r) => setTimeout(r, 5));
    const searchBTask = m4.searchKnowledge('A');
    resolveGetA([aNew, bRow]);
    assert.equal(await save1Task, true, 'P2-R32-01(4): save #1 delegates filtered recovery to GET B');
    assert.equal(filteredCalls, 3);

    await m4.listResources('inbox'); // rejected -> activeResourceListKind = 'inbox'
    assert.equal(await m4.deleteResource(bRow), true, 'P2-R32-01(4): deleteResource takes over delegated filtered recovery');
    assert.equal(filteredCalls, 4, 'P2-R32-01(4): deleteResource revalidates committed filtered search');

    resolveGetB([aNew, bRow]); // stale pre-delete GET B must be discarded
    await searchBTask;
    assert.equal(filteredCalls, 4, 'P2-R32-01(4): stale GET B triggers zero extra GET');
    assert.deepEqual(m4.resourceRows.map((r) => r.title), ['aNew']);
    assert.deepEqual(m4.knowledge.map((r) => r.title), ['aNew']);
    assert.equal(m4.selected.title, 'aNew');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['aNew']);
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R33-01: same-query cross-knowledge-kind navigation does not suppress committed-kind filtered revalidation or unfiltered cache refresh', async () => {
  const makeK = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'knowledge');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1 (Astra exact repro — rejected kind-B navigation + rejected post-ack kind-B search)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldA = makeK('k-a', 'Old');
    const noteB = makeK('k-b', 'Note B');
    let resolveSave;
    let projectsFilteredCalls = 0;
    let notesFilteredCalls = 0;
    Object.assign(m1.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          if (kKind === 'projects') {
            projectsFilteredCalls++;
            if (projectsFilteredCalls === 1) return Promise.resolve([oldA]);
            return Promise.resolve([]); // revalidation after rename Old -> New
          }
          notesFilteredCalls++;
          return Promise.reject(new Error('notes_filtered_down'));
        }
        return Promise.resolve(kKind === 'projects' ? [oldA] : [noteB]);
      }
    });
    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = oldA;
    await m1.searchKnowledge('Old');
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['Old']);

    const saveTask = m1.saveResource(oldA, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old'); // rejects, leaving committed view on ('projects', 'Old')

    resolveSave();
    assert.equal(await saveTask, true, 'P2-R33-01(1): save returns true');
    assert.equal(projectsFilteredCalls, 2, 'P2-R33-01(1): committed projects filtered view is revalidated');
    assert.equal(notesFilteredCalls, 2, 'P2-R33-01(1): failed nav + failed post-ack active notes search');
    assert.deepEqual(m1.resourceRows, [], 'P2-R33-01(1): stale [Old] replaced by []');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Note B'], 'P2-R33-01(1): active notes unfiltered cache refreshed');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2a (Control — successful kind-B navigation protects newer committed kind-B view on post-ack failure)
  const m2a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldA = makeK('k-a', 'Old');
    const noteOld = makeK('k-b', 'Note Old');
    let resolveSave;
    let projectsFilteredCalls = 0;
    let notesFilteredCalls = 0;
    Object.assign(m2a.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          if (kKind === 'projects') {
            projectsFilteredCalls++;
            return Promise.resolve([oldA]);
          }
          notesFilteredCalls++;
          if (notesFilteredCalls === 1) return Promise.resolve([noteOld]);
          return Promise.reject(new Error('notes_post_ack_down'));
        }
        return Promise.resolve(kKind === 'projects' ? [oldA] : [noteOld]);
      }
    });
    m2a.knowledgeKind = 'projects';
    await m2a.listResources('knowledge');
    m2a.selected = oldA;
    await m2a.searchKnowledge('Old');

    const saveTask = m2a.saveResource(oldA, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2a.knowledgeKind = 'notes';
    await m2a.searchKnowledge('Old'); // succeeds -> commits ('notes', 'Old')
    const notesSnap = m2a.resourceRows;

    resolveSave();
    assert.equal(await saveTask, true);
    assert.equal(projectsFilteredCalls, 1, 'P2-R33-01(2a): replaced projects view is not revalidated');
    assert.equal(notesFilteredCalls, 2, 'P2-R33-01(2a): direct same-kind post-ack failure does not retry');
    assert.equal(m2a.resourceRows, notesSnap, 'P2-R33-01(2a): notesSnap reference identity preserved');
  } finally {
    stopClientTimers(m2a);
  }

  // Case 2b (Control — pending kind-B search resolves while kind-A revalidation is held -> epoch fence preserves notesSnap)
  const m2b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldA = makeK('k-a', 'Old');
    const noteOld = makeK('k-b', 'Note Old');
    let resolveSave;
    let resolveProjectsReval;
    let resolveNotesNav;
    let projectsFilteredCalls = 0;
    let notesFilteredCalls = 0;
    Object.assign(m2b.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          if (kKind === 'projects') {
            projectsFilteredCalls++;
            if (projectsFilteredCalls === 1) return Promise.resolve([oldA]);
            return new Promise((r) => { resolveProjectsReval = r; });
          }
          notesFilteredCalls++;
          if (notesFilteredCalls <= 2) return Promise.reject(new Error('notes_down'));
          return new Promise((r) => { resolveNotesNav = r; });
        }
        return Promise.resolve(kKind === 'projects' ? [oldA] : [noteOld]);
      }
    });
    m2b.knowledgeKind = 'projects';
    await m2b.listResources('knowledge');
    m2b.selected = oldA;
    await m2b.searchKnowledge('Old');

    const saveTask = m2b.saveResource(oldA, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2b.knowledgeKind = 'notes';
    await m2b.searchKnowledge('Old'); // rejects (#1), committed view stays on ('projects', 'Old')

    resolveSave(); // post-ack notes search rejects (#2) -> holds kind-A revalidation
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsFilteredCalls, 2, 'P2-R33-01(2b): kind-A revalidation held in flight');

    const notesNavTask = m2b.searchKnowledge('Old'); // held pending (#3, newest listSeq)
    resolveNotesNav([noteOld]);
    await notesNavTask;
    const notesSnap = m2b.resourceRows;
    assert.deepEqual(notesSnap.map((r) => r.title), ['Note Old']);

    resolveProjectsReval([]);
    assert.equal(await saveTask, true);
    assert.equal(m2b.resourceRows, notesSnap, 'P2-R33-01(2b): epoch fence discards held kind-A revalidation');
  } finally {
    stopClientTimers(m2b);
  }

  // Case 3 (Symmetric deleteResource across same-query distinct knowledge kinds)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const aOld = makeK('k-a', 'aOld');
    const aNew = makeK('k-a', 'aNew');
    const bRow = makeK('k-b', 'B');
    let projectsFilteredCalls = 0;
    let notesFilteredCalls = 0;
    let resolveGetA;
    Object.assign(m3.repository, {
      save: async () => {},
      remove: async () => {},
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          if (kKind === 'projects') {
            projectsFilteredCalls++;
            if (projectsFilteredCalls === 1) return Promise.resolve([aOld, bRow]);
            if (projectsFilteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
            return Promise.resolve([aNew]);
          }
          notesFilteredCalls++;
          return Promise.reject(new Error('notes_filtered_down'));
        }
        return Promise.resolve([aNew]);
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = aOld;
    await m3.searchKnowledge('Old');
    await m3.listResources('inbox'); // rejected -> activeResourceListKind = 'inbox'

    const save1Task = m3.saveResource(aOld, 'aNew', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsFilteredCalls, 2, 'P2-R33-01(3): save #1 revalidation GET A held');

    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old'); // rejects, leaving committed view on ('projects', 'Old')

    assert.equal(await m3.deleteResource(bRow), true, 'P2-R33-01(3): delete succeeds across kind switch');
    assert.equal(notesFilteredCalls, 2, 'P2-R33-01(3): failed nav + failed post-ack notes search');
    assert.equal(projectsFilteredCalls, 3, 'P2-R33-01(3): delete revalidates committed projects filtered view');

    resolveGetA([aNew, bRow]);
    await save1Task;
    assert.deepEqual(m3.resourceRows.map((r) => r.title), ['aNew'], 'P2-R33-01(3): stale GET A fenced');
  } finally {
    stopClientTimers(m3);
  }

  // Case 4 (Unfiltered cache kind-switch control)
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const oldA = makeK('k-a', 'Old');
    const newA = makeK('k-a', 'New');
    const noteB = makeK('k-b', 'Note B');
    let saved = false;
    let resolveHeldProjFiltered;
    let projUnfilteredCalls = 0;
    const archiveCalls = [];
    Object.assign(m4.repository, {
      save: async () => { saved = true; },
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          if (saved) return new Promise((r) => { resolveHeldProjFiltered = r; });
          return Promise.resolve([oldA]);
        }
        if (kKind === 'projects') {
          projUnfilteredCalls++;
          return Promise.resolve(saved ? [newA] : [oldA]);
        }
        return Promise.resolve([noteB]);
      }
    });
    m4.knowledgeKind = 'projects';
    await m4.listResources('knowledge');
    m4.selected = oldA;
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveCalls.push(rows.map((r) => r.title));
      origIndex(rows, kind);
    };
    await m4.searchKnowledge('Old');

    const saveTask = m4.saveResource(oldA, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m4.knowledgeKind = 'notes';
    await m4.listResources('knowledge'); // sets knowledgeCacheCommittedKind = 'notes'
    m4.knowledgeKind = 'projects';

    resolveHeldProjFiltered([]);
    assert.equal(await saveTask, true, 'P2-R33-01(4): save returns true');
    assert.equal(projUnfilteredCalls, 2, 'P2-R33-01(4): projects unfiltered cache refreshed after notes commit');
    assert.equal(m4.knowledge[0]?.title, 'New');
    assert.equal(m4.selected.title, 'New');
    assert.deepEqual(archiveCalls[archiveCalls.length - 1], ['New']);
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R34-01 & P2-R34-02: cross-kind unfiltered committed view revalidates on save and deletion archives under committed cache kind', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };

  // P2-R34-01 Case 1 (Astra exact repro)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saved = false;
    let resolveSave;
    let projectsUnfilteredCalls = 0;
    Object.assign(m1.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(); }; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(saved ? [projectNew] : [projectOld]);
        }
        return Promise.resolve([noteB]);
      }
    });
    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old'); // rejects, leaving committed view as unfiltered 'projects'

    resolveSave();
    assert.equal(await saveTask, true, 'P2-R34-01(1): save returns true');
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R34-01(1): committed unfiltered projects view revalidated');
    assert.equal(m1.knowledgeKind, 'notes', 'P2-R34-01(1): active navigation kind stays notes');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Note B'], 'P2-R34-01(1): active notes cache not replaced');
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['New'], 'P2-R34-01(1): committed projects resourceRows refreshed');
    assert.equal(m1.selected.title, 'New', 'P2-R34-01(1): selected synced to New');
  } finally {
    stopClientTimers(m1);
  }

  // P2-R34-01 Case 2 (Control — newer notes navigation succeeds while projects revalidation is held)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteOld = makeK('k-n1', 'Note Old', 'notes');
    let resolveSave;
    let resolveProjectsReval;
    let projectsUnfilteredCalls = 0;
    let notesFilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          notesFilteredCalls++;
          if (notesFilteredCalls <= 2) return Promise.reject(new Error('notes_search_down'));
          return Promise.resolve([noteOld]);
        }
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsReval = r; });
        }
        return Promise.resolve([noteOld]);
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old'); // rejects (#1)

    resolveSave(); // post-ack notes search rejects (#2), holds projects revalidation
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R34-01(2): projects revalidation held in flight');

    await m2.searchKnowledge('Old'); // succeeds (#3), commits notes view
    const notesSnap = m2.resourceRows;
    assert.deepEqual(notesSnap.map((r) => r.title), ['Note Old']);

    resolveProjectsReval([projectNew]);
    assert.equal(await saveTask, true);
    assert.equal(m2.resourceRows, notesSnap, 'P2-R34-01(2): notesSnap reference identity preserved');
    assert.deepEqual(m2.knowledge.map((r) => r.title), ['Note Old']);
  } finally {
    stopClientTimers(m2);
  }

  // P2-R34-01 Case 3 (Control — saving a notes row does not spuriously refetch committed unfiltered projects view)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Project Old', 'projects');
    const noteOld = makeK('k-n1', 'Note Old', 'notes');
    let projectsUnfilteredCalls = 0;
    Object.assign(m3.repository, {
      save: async () => {},
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve([projectOld]);
        }
        return Promise.resolve([noteOld]);
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old'); // rejects, committed view remains unfiltered projects

    assert.equal(await m3.saveResource(noteOld, 'Note New', '', false), true);
    assert.equal(projectsUnfilteredCalls, 1, 'P2-R34-01(3): saving notes row must not refetch unfiltered projects');
  } finally {
    stopClientTimers(m3);
  }

  // P2-R34-02 Case 4 (Astra exact repro + init fallback without committed watermark)
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectA = makeK('k-a', 'Project A', 'projects');
    const projectB = makeK('k-b', 'Project B', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let resolveRemove;
    const archiveSubmissions = [];
    Object.assign(m4.repository, {
      remove: () => new Promise((r) => { resolveRemove = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.resolve([noteB]);
        return Promise.resolve(kKind === 'projects' ? [projectA, projectB] : [noteB]);
      }
    });
    const origIndex = m4.indexKnowledgeArchive.bind(m4);
    m4.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m4.knowledgeKind = 'projects';
    await m4.listResources('knowledge');

    const deleteTask = m4.deleteResource(projectB);
    await new Promise((r) => setTimeout(r, 5));

    m4.knowledgeKind = 'notes';
    await m4.searchKnowledge('Note'); // filtered notes search succeeds without replacing unfiltered cache
    const notesSnap = m4.resourceRows;
    assert.deepEqual(notesSnap.map((r) => r.title), ['Note B']);

    resolveRemove();
    assert.equal(await deleteTask, true, 'P2-R34-02(4): delete succeeds');
    assert.equal(
      archiveSubmissions.every((s) => !(s.kind === 'notes' && s.titles.includes('Project A'))),
      true,
      'P2-R34-02(4): projects rows must never be archived under notes'
    );
    assert.deepEqual(
      archiveSubmissions[archiveSubmissions.length - 1],
      { kind: 'projects', titles: ['Project A'] },
      'P2-R34-02(4): delete archives under committed projects kind'
    );
    assert.deepEqual(m4.knowledge.map((r) => r.title), ['Project A']);
    assert.deepEqual(m4.resourceRows.map((r) => r.title), ['Note B'], 'P2-R34-02(4): notes foreground projection intact');
  } finally {
    stopClientTimers(m4);
  }

  // P2-R34-02 init fallback without committed watermark
  const mInit = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectA = makeK('k-a', 'Project A', 'projects');
    const projectB = makeK('k-b', 'Project B', 'projects');
    const archiveSubmissions = [];
    Object.assign(mInit.repository, {
      remove: async () => {},
      knowledge: async () => []
    });
    const origIndex = mInit.indexKnowledgeArchive.bind(mInit);
    mInit.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };
    mInit.knowledge = [projectA, projectB];
    mInit.knowledgeKind = 'notes';
    assert.equal(await mInit.deleteResource(projectB), true);
    assert.equal(
      archiveSubmissions.every((s) => !(s.kind === 'notes' && s.titles.includes('Project A'))),
      true,
      'P2-R34-02(init): fallback archives under row.path (projects), never notes'
    );
    assert.deepEqual(archiveSubmissions[0], { kind: 'projects', titles: ['Project A'] });
  } finally {
    stopClientTimers(mInit);
  }
});

test('P2-R35-01: unrelated cross-kind save or delete does not cancel held unfiltered committed-view revalidation', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };

  // Case 1 (Astra exact repro — held projects revalidation + unrelated notes save)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteOld = makeK('k-n1', 'Note Old', 'notes');
    const noteNew = makeK('k-n1', 'Note New', 'notes');
    let saveCalls = 0;
    let noteSaved = false;
    let resolveProjectSave;
    let resolveProjectsReval;
    let projectsUnfilteredCalls = 0;
    Object.assign(m1.repository, {
      save: (row) => {
        saveCalls++;
        if (row.path === 'projects') return new Promise((r) => { resolveProjectSave = r; });
        noteSaved = true;
        return Promise.resolve();
      },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsReval = r; });
        }
        return Promise.resolve(noteSaved ? [noteNew] : [noteOld]);
      }
    });
    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveProjectTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old'); // rejects, committed view remains unfiltered projects

    resolveProjectSave();
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R35-01(1): projects revalidation GET A held');

    assert.equal(await m1.saveResource(noteOld, 'Note New', '', false), true, 'P2-R35-01(1): unrelated notes save succeeds');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Note New']);

    resolveProjectsReval([projectNew]);
    assert.equal(await saveProjectTask, true, 'P2-R35-01(1): project save completes');
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R35-01(1): held GET A not cancelled or duplicated');
    assert.equal(saveCalls, 2, 'P2-R35-01(1): zero duplicate mutation dispatches');
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['New'], 'P2-R35-01(1): resourceRows converged to New');
    assert.equal(m1.selected.title, 'New', 'P2-R35-01(1): selected converged to New');
    assert.equal(m1.knowledgeKind, 'notes');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Note New'], 'P2-R35-01(1): active notes cache stays authoritative');
  } finally {
    stopClientTimers(m1);
  }

  // Case 2 (Symmetric repro — held projects revalidation + unrelated notes delete)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteA = makeK('k-n1', 'Note A', 'notes');
    const noteB = makeK('k-n2', 'Note B', 'notes');
    let saveCalls = 0;
    let removeCalls = 0;
    let resolveProjectSave;
    let resolveProjectsReval;
    let projectsUnfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveProjectSave = r; }); },
      remove: async () => { removeCalls++; },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsReval = r; });
        }
        return Promise.resolve(removeCalls > 0 ? [noteA] : [noteA, noteB]);
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveProjectTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old');

    resolveProjectSave();
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R35-01(2): projects revalidation GET A held');

    assert.equal(await m2.deleteResource(noteB), true, 'P2-R35-01(2): unrelated notes delete succeeds');
    assert.deepEqual(m2.knowledge.map((r) => r.title), ['Note A']);

    resolveProjectsReval([projectNew]);
    assert.equal(await saveProjectTask, true);
    assert.equal(projectsUnfilteredCalls, 2);
    assert.equal(saveCalls, 1);
    assert.equal(removeCalls, 1);
    assert.deepEqual(m2.resourceRows.map((r) => r.title), ['New']);
    assert.equal(m2.selected.title, 'New');
    assert.equal(m2.knowledgeKind, 'notes');
    assert.deepEqual(m2.knowledge.map((r) => r.title), ['Note A']);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3 (Control — newer successful foreground notes navigation still wins over held GET A)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteOld = makeK('k-n1', 'Note Old', 'notes');
    const noteNew = makeK('k-n1', 'Note New', 'notes');
    let noteSaved = false;
    let resolveProjectSave;
    let resolveProjectsReval;
    let projectsUnfilteredCalls = 0;
    let notesSearchCalls = 0;
    Object.assign(m3.repository, {
      save: (row) => {
        if (row.path === 'projects') return new Promise((r) => { resolveProjectSave = r; });
        noteSaved = true;
        return Promise.resolve();
      },
      knowledge: (kKind, query) => {
        if (query && query.trim()) {
          notesSearchCalls++;
          if (notesSearchCalls <= 3) return Promise.reject(new Error('notes_search_down'));
          return Promise.resolve([noteNew]);
        }
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsReval = r; });
        }
        return Promise.resolve(noteSaved ? [noteNew] : [noteOld]);
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = projectOld;

    const saveProjectTask = m3.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old'); // rejects (#1)

    resolveProjectSave(); // post-ack notes search rejects (#2) -> holds GET A
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2);

    assert.equal(await m3.saveResource(noteOld, 'Note New', '', false), true); // notes search rejects (#3)
    await m3.searchKnowledge('Old'); // succeeds (#4), commits newer notes foreground view
    const notesSnap = m3.resourceRows;
    assert.deepEqual(notesSnap.map((r) => r.title), ['Note New']);

    resolveProjectsReval([projectNew]);
    assert.equal(await saveProjectTask, true);
    assert.equal(m3.resourceRows, notesSnap, 'P2-R35-01(3): newer foreground notes view preserves reference identity');
    assert.equal(m3.knowledgeKind, 'notes');
    assert.deepEqual(m3.knowledge.map((r) => r.title), ['Note New']);
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R36-01: newer unfiltered cache snapshot fences older committed-view revalidation while preserving cross-kind and filtered isolation', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };

  // Case 1 (Astra exact repro)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const projectNewest = makeK('k-p1', 'Newest', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let resolveProjectSave;
    let resolveGetA;
    let resolveGetB;
    let projectsUnfilteredCalls = 0;
    const archiveSubmissions = [];
    Object.assign(m1.repository, {
      save: () => new Promise((r) => { resolveProjectSave = r; }),
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          if (projectsUnfilteredCalls === 2) return new Promise((r) => { resolveGetA = r; });
          return new Promise((r) => { resolveGetB = r; });
        }
        return Promise.resolve([noteB]);
      }
    });
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveProjectTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old');

    resolveProjectSave(); // rejects post-ack notes search, allows notes cache [noteB], holds projects GET A
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R36-01(1): projects revalidation GET A held');

    m1.knowledgeKind = 'projects';
    const listBTask = m1.listResources('knowledge'); // holds newer unfiltered GET B
    await m1.listResources('inbox'); // rejects, bumping resourceListSeq without committedResourceEpoch

    resolveGetB([projectNewest]);
    await listBTask;
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Newest']);
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['Newest']);
    assert.equal(m1.selected.title, 'Newest');
    const projArchivesAfterB = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchivesAfterB[projArchivesAfterB.length - 1]?.titles, ['Newest']);

    resolveGetA([projectNew]); // older GET A must be fenced out
    assert.equal(await saveProjectTask, true);
    assert.equal(projectsUnfilteredCalls, 3, 'P2-R36-01(1): zero extra projects GETs issued');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['Newest']);
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['Newest'], 'P2-R36-01(1): resourceRows must not regress to New');
    assert.equal(m1.selected.title, 'Newest', 'P2-R36-01(1): selected must not regress to New');
    const projArchivesFinal = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchivesFinal[projArchivesFinal.length - 1]?.titles, ['Newest']);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2 (Control — unrelated notes snapshot with colliding same ID does not clobber projects view or fence GET A)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('shared-1', 'Old', 'projects');
    const projectNew = makeK('shared-1', 'New', 'projects');
    const noteSameId = makeK('shared-1', 'Note Same ID', 'notes');
    let resolveProjectSave;
    let resolveGetA;
    let resolveNotesList;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => new Promise((r) => { resolveProjectSave = r; }),
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('notes_search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveGetA = r; });
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return Promise.resolve([noteSameId]);
        return new Promise((r) => { resolveNotesList = r; });
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveProjectTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old');

    resolveProjectSave();
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2);

    const notesListTask = m2.listResources('knowledge');
    await m2.listResources('inbox'); // rejects, keeping committed view on unfiltered 'projects'
    resolveNotesList([noteSameId]);
    await notesListTask;

    assert.deepEqual(m2.resourceRows.map((r) => r.title), ['Old'], 'P2-R36-01(2): colliding notes ID must not overwrite projects view');
    assert.equal(m2.selected.title, 'Old', 'P2-R36-01(2): colliding notes ID must not overwrite selected project');

    resolveGetA([projectNew]);
    assert.equal(await saveProjectTask, true);
    assert.deepEqual(m2.resourceRows.map((r) => r.title), ['New'], 'P2-R36-01(2): GET A was not fenced by unrelated notes commit');
    assert.equal(m2.selected.title, 'New');
    assert.deepEqual(m2.knowledge.map((r) => r.title), ['Note Same ID']);
  } finally {
    stopClientTimers(m2);
  }

  // Case 3 (Control — filtered committed view membership preserved when unfiltered snapshot reconciles)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNewest = makeK('k-p1', 'Newest', 'projects');
    let saved = false;
    let resolveGetA;
    let resolveUnfilteredB;
    let filteredCalls = 0;
    let unfilteredCalls = 0;
    Object.assign(m3.repository, {
      save: async () => { saved = true; },
      inbox: () => Promise.reject(new Error('inbox_down')),
      knowledge: (_kKind, query) => {
        if (query && query.trim()) {
          filteredCalls++;
          if (filteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveGetA = r; });
        }
        unfilteredCalls++;
        if (unfilteredCalls === 1) return Promise.resolve([projectOld]);
        if (unfilteredCalls === 2) return Promise.resolve([projectOld]);
        return new Promise((r) => { resolveUnfilteredB = r; });
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = projectOld;
    await m3.searchKnowledge('Old');
    await m3.listResources('inbox'); // rejected -> activeResourceListKind = 'inbox', committed filtered 'Old'

    const saveTask = m3.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(filteredCalls, 2, 'P2-R36-01(3): filtered revalidation GET A held');

    const listBTask = m3.listResources('knowledge');
    await m3.listResources('inbox'); // rejects, keeping committed view on filtered ('projects', 'Old')
    resolveUnfilteredB([projectNewest]);
    await listBTask;

    assert.deepEqual(m3.knowledge.map((r) => r.title), ['Newest']);
    assert.deepEqual(m3.resourceRows.map((r) => r.title), ['Old'], 'P2-R36-01(3): filtered membership not replaced by unfiltered snapshot');
    assert.equal(m3.selected.title, 'Newest');

    resolveGetA([]);
    assert.equal(await saveTask, true);
    assert.deepEqual(m3.resourceRows, [], 'P2-R36-01(3): filtered GET A was not fenced and cleared stale [Old]');
    assert.deepEqual(m3.knowledge.map((r) => r.title), ['Newest']);
    assert.equal(m3.selected.title, 'Newest');
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R37-01: knowledge-kind switch back during post-save cache refresh performs bounded reconciliation without breaking foreground ownership', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1 (Astra exact repro)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saved = false;
    let saveCalls = 0;
    let resolveSave;
    let resolveNotesCache;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    const archiveSubmissions = [];
    Object.assign(m1.repository, {
      save: () => {
        saveCalls++;
        return new Promise((r) => { resolveSave = () => { saved = true; r(); }; });
      },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(saved ? [projectNew] : [projectOld]);
        }
        notesUnfilteredCalls++;
        return new Promise((r) => { resolveNotesCache = r; });
      }
    });
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old'); // rejects, committed view remains unfiltered 'projects'

    resolveSave(); // post-ack notes search rejects, holds bg unfiltered notes cache GET
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(notesUnfilteredCalls, 1, 'P2-R37-01(1): notes bg cache GET held');

    m1.knowledgeKind = 'projects';
    await m1.searchKnowledge('Old'); // rejects, committed view & epoch unchanged

    resolveNotesCache([noteB]);
    assert.equal(await saveTask, true, 'P2-R37-01(1): save returns true');
    assert.equal(saveCalls, 1, 'P2-R37-01(1): zero duplicate mutation dispatches');
    assert.equal(notesUnfilteredCalls, 1, 'P2-R37-01(1): single notes cache read');
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R37-01(1): bounded projects replacement read ran');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['New']);
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['New']);
    assert.equal(m1.selected.title, 'New');
    const projArchives = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchives[projArchives.length - 1]?.titles, ['New']);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2 (Control — bounded on failure, zero retry loop)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saveCalls = 0;
    let resolveSave;
    let resolveNotesCache;
    let projectsUnfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveSave = r; }); },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return Promise.reject(new Error('projects_replacement_down'));
        }
        return new Promise((r) => { resolveNotesCache = r; });
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'projects';
    await m2.searchKnowledge('Old');

    resolveNotesCache([noteB]);
    assert.equal(await saveTask, true, 'P2-R37-01(2): save returns true even when replacement rejects');
    assert.equal(saveCalls, 1);
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R37-01(2): strictly 1 bounded replacement attempt');
  } finally {
    stopClientTimers(m2);
  }

  // Case 3 (Control — subsequent successful foreground navigation retains ownership)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    const in1 = makeIn('in-1', 'Inbox 1');
    let resolveSave;
    let resolveNotesCache;
    let resolveProjectsReplacement;
    let projectsUnfilteredCalls = 0;
    Object.assign(m3.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      inbox: async () => [in1],
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsReplacement = r; });
        }
        return new Promise((r) => { resolveNotesCache = r; });
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = projectOld;

    const saveTask = m3.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'projects';
    await m3.searchKnowledge('Old');

    resolveNotesCache([noteB]);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R37-01(3): bounded projects replacement held in flight');

    await m3.listResources('inbox');
    const fgSnap = m3.resourceRows;
    assert.deepEqual(fgSnap.map((r) => r.id), ['in-1']);

    resolveProjectsReplacement([projectNew]);
    assert.equal(await saveTask, true);
    assert.equal(m3.resourceRows, fgSnap, 'P2-R37-01(3): foreground inbox reference identity preserved');
    assert.deepEqual(m3.knowledge.map((r) => r.title), ['New']);
    assert.equal(m3.selected.title, 'New');
  } finally {
    stopClientTimers(m3);
  }
});

test('P2-R38-01: superseding read for abandoned knowledge kind settling first still performs bounded kind-switch recovery', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1 (Astra exact repro — GET B discarded FIRST, THEN GET A resolves)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saved = false;
    let saveCalls = 0;
    let resolveSave;
    let resolveGetA;
    let resolveGetB;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    const archiveSubmissions = [];
    Object.assign(m1.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveSave = () => { saved = true; r(); }; }); },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(saved ? [projectNew] : [projectOld]);
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        return new Promise((r) => { resolveGetB = r; });
      }
    });
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old');

    resolveSave(); // holds bg unfiltered notes GET A
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m1.listResources('knowledge'); // holds superseding notes GET B
    assert.equal(notesUnfilteredCalls, 2);

    m1.knowledgeKind = 'projects';
    await m1.searchKnowledge('Old'); // rejects

    resolveGetB([noteB]); // discarded first -> recovers active 'projects'
    await listBTask;
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R38-01(1): GET B triggers bounded projects recovery');

    resolveGetA([noteB]);
    assert.equal(await saveTask, true, 'P2-R38-01(1): save returns true');
    assert.equal(saveCalls, 1);
    assert.equal(notesUnfilteredCalls, 2);
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R38-01(1): zero duplicate projects recovery GET');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['New']);
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['New']);
    assert.equal(m1.selected.title, 'New');
    const projArchives = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchives[projArchives.length - 1]?.titles, ['New']);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2 (Bounded failure control — GET B recovery rejects, THEN GET A resolves -> strictly 1 attempt)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saveCalls = 0;
    let resolveSave;
    let resolveGetA;
    let resolveGetB;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveSave = r; }); },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return Promise.reject(new Error('projects_recovery_down'));
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        return new Promise((r) => { resolveGetB = r; });
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m2.listResources('knowledge');

    m2.knowledgeKind = 'projects';
    await m2.searchKnowledge('Old');

    resolveGetB([noteB]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, true);
    assert.equal(saveCalls, 1);
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R38-01(2): strictly 1 bounded projects recovery attempt');
  } finally {
    stopClientTimers(m2);
  }

  // Case 3 (Reverse ordering — GET B commits 'notes' BEFORE user switches back to 'projects', THEN GET A resolves)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saved = false;
    let resolveSave;
    let resolveGetA;
    let resolveGetB;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    const archiveSubmissions = [];
    Object.assign(m3.repository, {
      save: () => new Promise((r) => { resolveSave = () => { saved = true; r(); }; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(saved ? [projectNew] : [projectOld]);
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        return new Promise((r) => { resolveGetB = r; });
      }
    });
    const origIndex = m3.indexKnowledgeArchive.bind(m3);
    m3.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = projectOld;

    const saveTask = m3.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m3.listResources('knowledge');

    resolveGetB([noteB]); // commits 'notes' and clears recovery slot
    await listBTask;
    const notesSnap = m3.resourceRows;
    assert.deepEqual(notesSnap.map((r) => r.title), ['Note B']);

    m3.knowledgeKind = 'projects';
    await m3.searchKnowledge('Old'); // rejects

    resolveGetA([noteB]);
    assert.equal(await saveTask, true, 'P2-R38-01(3): save returns true');
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R38-01(3): abandonedKindCommitted triggers 1 bounded projects replacement');
    assert.deepEqual(m3.knowledge.map((r) => r.title), ['New']);
    assert.equal(m3.resourceRows, notesSnap, 'P2-R38-01(3): committed notes foreground view identity preserved');
    assert.equal(m3.selected.title, 'New');
    const projArchives = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchives[projArchives.length - 1]?.titles, ['New']);
  } finally {
    stopClientTimers(m3);
  }

  // Case 4 (Foreground navigation ownership control — inbox wins while projects recovery GET C is held)
  const m4 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    const in1 = makeIn('in-1', 'Inbox 1');
    let resolveSave;
    let resolveGetA;
    let resolveGetB;
    let resolveProjectsRecovery;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m4.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      inbox: async () => [in1],
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveProjectsRecovery = r; });
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        return new Promise((r) => { resolveGetB = r; });
      }
    });
    m4.knowledgeKind = 'projects';
    await m4.listResources('knowledge');
    m4.selected = projectOld;

    const saveTask = m4.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m4.knowledgeKind = 'notes';
    await m4.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m4.listResources('knowledge');

    m4.knowledgeKind = 'projects';
    await m4.searchKnowledge('Old');

    resolveGetB([noteB]);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R38-01(4): projects recovery GET C held');

    await m4.listResources('inbox');
    const fgSnap = m4.resourceRows;
    assert.deepEqual(fgSnap.map((r) => r.id), ['in-1']);

    resolveProjectsRecovery([projectNew]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, true);
    assert.equal(m4.resourceRows, fgSnap, 'P2-R38-01(4): foreground inbox identity preserved');
    assert.deepEqual(m4.knowledge.map((r) => r.title), ['New']);
    assert.equal(m4.selected.title, 'New');
  } finally {
    stopClientTimers(m4);
  }
});

test('P2-R39-01: kind switch during in-flight delegated recovery performs bounded active-kind replacement with full controls', async () => {
  const makeK = (id, title, path = 'projects') => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title, path }, 'knowledge');
    r.manager = 'mgr-a';
    r.path = path;
    return r;
  };
  const makeIn = (id, title) => {
    const r = ResourceRow.from({ id, manager: 'mgr-a', title }, 'inbox');
    r.manager = 'mgr-a';
    return r;
  };

  // Case 1 (Astra exact repro)
  const m1 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saved = false;
    let saveCalls = 0;
    let resolveSave;
    let resolveGetA;
    let rejectGetB;
    let resolveGetC;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    const archiveSubmissions = [];
    Object.assign(m1.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveSave = () => { saved = true; r(); }; }); },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(saved ? [projectNew] : [projectOld]);
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        if (notesUnfilteredCalls === 2) return new Promise((_r, rej) => { rejectGetB = rej; });
        return new Promise((r) => { resolveGetC = r; });
      }
    });
    const origIndex = m1.indexKnowledgeArchive.bind(m1);
    m1.indexKnowledgeArchive = (rows, kind) => {
      archiveSubmissions.push({ kind, titles: rows.map((r) => r.title) });
      origIndex(rows, kind);
    };

    m1.knowledgeKind = 'projects';
    await m1.listResources('knowledge');
    m1.selected = projectOld;

    const saveTask = m1.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m1.knowledgeKind = 'notes';
    await m1.searchKnowledge('Old');

    resolveSave(); // holds bg unfiltered notes GET A
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m1.listResources('knowledge'); // holds superseding notes GET B
    assert.equal(notesUnfilteredCalls, 2);

    rejectGetB(new Error('notes_b_down')); // while notes is still active -> clears slot & holds notes GET C
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(notesUnfilteredCalls, 3, 'P2-R39-01(1): delegated recovery started notes GET C');

    m1.knowledgeKind = 'projects';
    await m1.searchKnowledge('Old'); // rejects

    resolveGetC([noteB]); // discarded by kind fence -> bounded projects replacement GET D runs
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, true, 'P2-R39-01(1): save returns true');
    assert.equal(saveCalls, 1);
    assert.equal(notesUnfilteredCalls, 3);
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R39-01(1): bounded projects GET D ran exactly once');
    assert.deepEqual(m1.knowledge.map((r) => r.title), ['New']);
    assert.deepEqual(m1.resourceRows.map((r) => r.title), ['New']);
    assert.equal(m1.selected.title, 'New');
    const projArchives = archiveSubmissions.filter((s) => s.kind === 'projects');
    assert.deepEqual(projArchives[projArchives.length - 1]?.titles, ['New']);
  } finally {
    stopClientTimers(m1);
  }

  // Case 2 (Rejecting final projects replacement GET D -> zero retry loop)
  const m2 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let saveCalls = 0;
    let resolveSave;
    let resolveGetA;
    let rejectGetB;
    let resolveGetC;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m2.repository, {
      save: () => { saveCalls++; return new Promise((r) => { resolveSave = r; }); },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return Promise.reject(new Error('projects_d_down'));
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        if (notesUnfilteredCalls === 2) return new Promise((_r, rej) => { rejectGetB = rej; });
        return new Promise((r) => { resolveGetC = r; });
      }
    });
    m2.knowledgeKind = 'projects';
    await m2.listResources('knowledge');
    m2.selected = projectOld;

    const saveTask = m2.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'notes';
    await m2.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m2.listResources('knowledge');
    rejectGetB(new Error('notes_b_down'));
    await new Promise((r) => setTimeout(r, 5));

    m2.knowledgeKind = 'projects';
    await m2.searchKnowledge('Old');

    resolveGetC([noteB]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, true, 'P2-R39-01(2): save returns true');
    assert.equal(saveCalls, 1);
    assert.equal(notesUnfilteredCalls, 3);
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R39-01(2): strictly 1 projects GET D attempt');
  } finally {
    stopClientTimers(m2);
  }

  // Case 3 (Newer successful foreground inbox navigation while GET D is held)
  const m3 = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectNew = makeK('k-p1', 'New', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    const in1 = makeIn('in-1', 'Inbox 1');
    let resolveSave;
    let resolveGetA;
    let rejectGetB;
    let resolveGetC;
    let resolveGetD;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m3.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      inbox: async () => [in1],
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          if (projectsUnfilteredCalls === 1) return Promise.resolve([projectOld]);
          return new Promise((r) => { resolveGetD = r; });
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        if (notesUnfilteredCalls === 2) return new Promise((_r, rej) => { rejectGetB = rej; });
        return new Promise((r) => { resolveGetC = r; });
      }
    });
    m3.knowledgeKind = 'projects';
    await m3.listResources('knowledge');
    m3.selected = projectOld;

    const saveTask = m3.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'notes';
    await m3.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m3.listResources('knowledge');
    rejectGetB(new Error('notes_b_down'));
    await new Promise((r) => setTimeout(r, 5));

    m3.knowledgeKind = 'projects';
    await m3.searchKnowledge('Old');

    resolveGetC([noteB]);
    await new Promise((r) => setTimeout(r, 5));
    assert.equal(projectsUnfilteredCalls, 2, 'P2-R39-01(3): projects GET D held');

    await m3.listResources('inbox');
    const fgSnap = m3.resourceRows;
    assert.deepEqual(fgSnap.map((r) => r.id), ['in-1']);

    resolveGetD([projectNew]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, true);
    assert.equal(m3.resourceRows, fgSnap, 'P2-R39-01(3): foreground inbox identity preserved');
    assert.deepEqual(m3.knowledge.map((r) => r.title), ['New']);
    assert.equal(m3.selected.title, 'New');
  } finally {
    stopClientTimers(m3);
  }

  // Case 4a (Superseding mutation prevents obsolete recovery)
  const m4a = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const projectFinal = makeK('k-p1', 'Final', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let savedFinal = false;
    let resolveSave1;
    let resolveGetA;
    let rejectGetB;
    let resolveGetC;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m4a.repository, {
      save: (_row, title) => {
        if (title === 'Final') { savedFinal = true; return Promise.resolve(); }
        return new Promise((r) => { resolveSave1 = r; });
      },
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve(savedFinal ? [projectFinal] : [projectOld]);
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        if (notesUnfilteredCalls === 2) return new Promise((_r, rej) => { rejectGetB = rej; });
        return new Promise((r) => { resolveGetC = r; });
      }
    });
    m4a.knowledgeKind = 'projects';
    await m4a.listResources('knowledge');
    m4a.selected = projectOld;

    const save1Task = m4a.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m4a.knowledgeKind = 'notes';
    await m4a.searchKnowledge('Old');

    resolveSave1();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m4a.listResources('knowledge');
    rejectGetB(new Error('notes_b_down'));
    await new Promise((r) => setTimeout(r, 5));

    m4a.knowledgeKind = 'projects';
    assert.equal(await m4a.saveResource(projectOld, 'Final', '', false), true);
    const projCallsAfterSave2 = projectsUnfilteredCalls;

    resolveGetC([noteB]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await save1Task, true);
    assert.equal(projectsUnfilteredCalls, projCallsAfterSave2, 'P2-R39-01(4a): obsolete GET C/A trigger zero extra projects GET');
    assert.deepEqual(m4a.knowledge.map((r) => r.title), ['Final']);
    assert.deepEqual(m4a.resourceRows.map((r) => r.title), ['Final']);
    assert.equal(m4a.selected.title, 'Final');
  } finally {
    stopClientTimers(m4a);
  }

  // Case 4b (Retired scope prevents obsolete recovery)
  const m4b = createModel('hub-1', 'mgr-a', async () => ({}));
  try {
    const projectOld = makeK('k-p1', 'Old', 'projects');
    const noteB = makeK('k-n1', 'Note B', 'notes');
    let resolveSave;
    let resolveGetA;
    let rejectGetB;
    let resolveGetC;
    let projectsUnfilteredCalls = 0;
    let notesUnfilteredCalls = 0;
    Object.assign(m4b.repository, {
      save: () => new Promise((r) => { resolveSave = r; }),
      knowledge: (kKind, query) => {
        if (query && query.trim()) return Promise.reject(new Error('search_down'));
        if (kKind === 'projects') {
          projectsUnfilteredCalls++;
          return Promise.resolve([projectOld]);
        }
        notesUnfilteredCalls++;
        if (notesUnfilteredCalls === 1) return new Promise((r) => { resolveGetA = r; });
        if (notesUnfilteredCalls === 2) return new Promise((_r, rej) => { rejectGetB = rej; });
        return new Promise((r) => { resolveGetC = r; });
      }
    });
    m4b.knowledgeKind = 'projects';
    await m4b.listResources('knowledge');
    m4b.selected = projectOld;

    const saveTask = m4b.saveResource(projectOld, 'New', '', false);
    await new Promise((r) => setTimeout(r, 5));

    m4b.knowledgeKind = 'notes';
    await m4b.searchKnowledge('Old');

    resolveSave();
    await new Promise((r) => setTimeout(r, 5));
    const listBTask = m4b.listResources('knowledge');
    rejectGetB(new Error('notes_b_down'));
    await new Promise((r) => setTimeout(r, 5));

    m4b.knowledgeKind = 'projects';
    m4b.generation++; // retire scope

    resolveGetC([noteB]);
    await listBTask;
    resolveGetA([noteB]);
    assert.equal(await saveTask, false, 'P2-R39-01(4b): retired scope save returns false');
    assert.equal(projectsUnfilteredCalls, 1, 'P2-R39-01(4b): zero projects recovery after scope retired');
  } finally {
    stopClientTimers(m4b);
  }
});
