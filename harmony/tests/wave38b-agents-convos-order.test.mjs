import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { spawnSync } from 'node:child_process';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const coreHelper = process.env.PERSONA_CORE_HOST_REPLAY;
const runHostCore = (input) => {
  const payload = Buffer.from(input);
  const frame = Buffer.alloc(5);
  frame.writeUInt32LE(payload.length + 1, 0);
  frame[4] = 10;
  const r = spawnSync(coreHelper, [], {
    input: Buffer.concat([frame, payload]),
    encoding: 'buffer',
    timeout: 10000,
    maxBuffer: 32 * 1024 * 1024
  });
  if (!coreHelper || r.error || r.status !== 0 || r.stdout.readUInt32LE(0) < 1 || r.stdout[4] !== 1) {
    throw new Error('real core helper failed');
  }
  return r.stdout.subarray(5, 4 + r.stdout.readUInt32LE(0)).toString('utf8');
};

const stubs = new Map([
  ['w38b:so', 'export default { coreProjectSort(i) { return globalThis.__w38bCoreSort(i); } };'],
  ['w38b:kit:@kit.ArkTS', `
    export const url = { URL: { parseURL: value => new URL(value) } };
    export const util = {
      TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
      TextDecoder: { create: () => new TextDecoder() },
      generateRandomUUID: () => crypto.randomUUID()
    };
  `],
  ['w38b:kit:@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US", System: { getSystemLanguage: () => "en-US", setAppPreferredLanguage() {} } };'],
  ['w38b:kit:default', `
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
    export const deviceInfo = { osFullName: '5.0', sdkApiVersion: 26 };
  `],
  ['w38b:strings', `
    export function tr(key) {
      return ({
        chat_forward_me: 'Me',
        chat_forward_from: 'Forwarded from {1}',
        chat_forward_cut: 'CUT',
        chat_forward_file: 'File {1}',
        chat_forward_computer_file: 'File on {1}: {2}'
      })[key] || key;
    }
    export function trError(v) { return v; }
    export const Strings = { refresh() {} };
  `],
  ['w38b:haptics', 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {}, tick() {} };'],
  ['w38b:transport', `
    export class EndpointConfig {
      constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '', alternateUrls = []) {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId, alternateUrls });
      }
    }
    export class HttpFailure extends Error {
      constructor(status = 0, message = '') {
        super(message || String(status));
        this.status = status;
      }
    }
    export class HubTransport {
      async request() { return '{}'; }
      events = () => {};
      close() {}
      hello() { return true; }
      send() { return true; }
    }
  `],
  ['w38b:localstore', `
    export class LocalStore {
      map = new Map();
      async open() {}
      async close() {}
      async get(k) { return this.map.get(k) || ''; }
      async put(k, v) { this.map.set(k, v); }
      async remove(k) { this.map.delete(k); }
      async keys() { return Array.from(this.map.keys()); }
      allowHub() {}
      async purgeHub() {}
      async updateRecords(_k, _e, changes, remove, valid) {
        if (valid && !valid()) throw new Error('request_updated');
        for (const [k, v] of changes) this.map.set(k, v);
        for (const k of remove) this.map.delete(k);
      }
      revision() { return 0; }
      accepts() { return true; }
    }
  `],
  ['w38b:toast', 'export const toastCenter = { error() {}, success() {}, info() {} };'],
  ['w38b:empty', `
    export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
    export class KnowledgeRecording { static async forgetProfile() {} }
    export const deviceLook = { async forgetHub() {} };
    export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
    export class ChatAttachments { static allowHub() {} static async forgetHub() {} static async forwardImage() { return { mime: "image/png", data: "AAEC" }; } }
    export class SessionWorkspace {}
    export class TranscriptModel { async open() {} close() {} }
    export class ReplyTranslationStore { resetAll() {} bindOwner() {} }
    export class ReplyTranslationOwner {}
    export const replyTranslationStore = new ReplyTranslationStore();
    export const nativeNotifications = {
      initialize: async () => {},
      clear: async () => {},
      features() { return ['managers', 'extension_operations', 'extension_ui_stream_v1', 'elicitation', 'file_transfer', 'counts_view']; },
      receive() {}
    };
    export const nativeLiveView = { initialize: async () => {}, receiveFleetEvent: async () => {}, syncFromModel: async () => {}, stopNow: async () => {}, setForeground() {} };
    export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {}, get: async () => "" };
    export const clearImagePreviews = () => {};
    export const scheduleWidgetSnapshotSync = () => {};
    export const clearWidgetSnapshot = async () => {};
    export function decodeContinuationState() { return undefined; }
    export const nativeFormSync = {};
    export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
    export const localAiBridge = new LocalAiBridge();
    export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
    export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
    export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
    export class PairingTarget {}
    export class Pairing { static async reachable(p) { return p; } }
    export const pairing = {};
    export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
    export async function loadMessageImage() { return { data: new ArrayBuffer(0) }; }
  `]
]);

globalThis.__w38bCoreSort = runHostCore;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) return { url: 'w38b:so', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w38b:kit:@kit.ArkTS', shortCircuit: true };
    if (specifier === '@kit.LocalizationKit') return { url: 'w38b:kit:@kit.LocalizationKit', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) return { url: 'w38b:kit:default', shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../design/Strings') return { url: 'w38b:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w38b:haptics', shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: 'w38b:transport', shortCircuit: true };
      if (specifier === '../platform/LocalStore') return { url: 'w38b:localstore', shortCircuit: true };
      if (specifier === './ToastCenter') return { url: 'w38b:toast', shortCircuit: true };
      if ([
        '../platform/NativeNotifications', '../platform/NativeLiveView',
        '../platform/CredentialVault', '../platform/Pairing', '../platform/DictationPreference',
        '../platform/NativePreview', '../platform/NativeFormSync', '../platform/LocalAiBridge',
        '../platform/ConfidentialVault', '../platform/NativePushKit', '../platform/NativeHealthSync',
        '../platform/IndexedArchiveStore', '../platform/AssetStoreUtil', '../platform/SessionSnapshotWorker',
        '../core/ContinuationState', '../formability/PersonaFormAbility', './SshTunnel',
        './KnowledgeRecording', './DeviceLook', './ConversationTopicsStore', './ChatAttachments',
        './SessionWorkspace', './TranscriptModel', './MessageImage', './ReplyTranslationStore'
      ].includes(specifier)) {
        return { url: 'w38b:empty', shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      if (/\.(?:ts|ets)$/.test(base.pathname)) return { url: base.href, shortCircuit: true };
      const target = existsSync(new URL(base.href + '.ts')) ? base.href + '.ts' : base.href + '.ets';
      return { url: target, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

registerSnapshotTaskpool();

const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { ChatMessage, ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { PhoneAgentSettings } = await import('../entry/src/main/ets/models/PhoneAgentSettings.ets');
const { PhoneChatForward } = await import('../entry/src/main/ets/models/PhoneChatForward.ets');
const { AgentWorkspace } = await import('../entry/src/main/ets/models/AgentWorkspace.ets');
const { AgentViewCore } = await import('../entry/src/main/ets/models/AgentViews.ets');
const { hostAgentViews } = await import('./agent-view-core.mjs');
AgentViewCore.fallback = hostAgentViews;
const { assistantSidebarChats, allAssistantChatGroups, ScheduledChatOrigins } = await import('../entry/src/main/ets/models/AssistantRecentChats.ets');
const { HttpFailure } = await import('w38b:transport');

const {
  parseTurnChangesSettings,
  isTurnChangesUnsupportedStatus,
  buildTurnChangesSettingsPayload,
  canShowTurnChangesCard
} = await import('../entry/src/main/ets/core/TurnChanges.ts');

const {
  parseAgentsDisplaySettings,
  normalizeBotmuxDisplayMode,
  shouldShowBotmuxSessionInAgents
} = await import('../entry/src/main/ets/core/BotmuxSettings.ts');

const {
  parsePersonalAgentSources,
  parsePersonalAgentSessionsPage,
  parsePersonalAgentSession,
  parsePersonalAgentMessages,
  parsePersonalAgentPrefs,
  togglePersonalAgentPin,
  isPersonalAgentPinned,
  personalAgentAccountOf,
  personalAgentExtensionIdOf,
  personalAgentWebURL,
  personalAgentForwardLink,
  personalAgentAccountState,
  personalAgentProviderLabel,
  findPersonalAgentAccountsUIPage,
  isPersonalAgentPrefsUnsupportedStatus,
  personalAgentPrefsLocalKey,
  sortPersonalAgentSessionsByPin
} = await import('../entry/src/main/ets/core/PersonalAgents.ts');

const {
  forwardOrigin,
  makeForward
} = await import('../entry/src/main/ets/core/ChatForwardWire.ts');

const {
  CONVERSATION_ORDER_UNSUPPORTED,
  ConversationOrderCoordinator,
  parseConversationOrder,
  isConversationOrderAcknowledged,
  sortByConversationOrder,
  afterConversationMove,
  afterConversationStep,
  moveConversationIndices
} = await import('../entry/src/main/ets/core/ConversationOrder.ts');

const createClient = testFixture(ClientModel, stopClientTimers);

function makeRepo(handler) {
  const calls = [];
  return {
    calls,
    features: [],
    transport: { events() {}, close() {}, hello() {} },
    hasSessionRevision() { return false; },
    close() {},
    async sessions(paged) { return handler('/api/v1/sessions', 'GET', { paged }); },
    async machines() { return handler('/api/v1/machines', 'GET', {}); },
    async todos() { return handler('/api/v1/todos', 'GET', {}); },
    async inbox() { return handler('/api/v1/inbox', 'GET', {}); },
    async knowledge() { return handler('/api/v1/knowledge', 'GET', {}); },
    async call(path, method = 'GET', body = {}) {
      calls.push({ path, method, body });
      return handler(path, method, body);
    }
  };
}

function attachRepo(model, repo, id = 'hub-1', manager = 'work') {
  model.profile = { id, hubId: id, manager, name: 'Test Hub', baseUrl: 'https://hub.example.test/persona' };
  model.connected = true;
  model.demo = false;
  model.repository = repo;
  model.repo = () => repo;
}

test('1. TurnChanges pure helpers and ClientModel gating hide Changed files until hub enables it', async () => {
  assert.deepEqual(parseTurnChangesSettings({ shown: false, configured: false, can_write: true }), {
    shown: false, configured: false, canWrite: true
  });
  assert.deepEqual(parseTurnChangesSettings({ shown: true }), { shown: true, configured: false, canWrite: true });
  assert.equal(parseTurnChangesSettings({}), undefined);
  assert.equal(isTurnChangesUnsupportedStatus(404), true);
  assert.equal(isTurnChangesUnsupportedStatus(405), true);
  assert.equal(isTurnChangesUnsupportedStatus(501), true);
  assert.equal(isTurnChangesUnsupportedStatus(403), false);
  assert.deepEqual(buildTurnChangesSettingsPayload(true, true), { shown: true, only_if_unset: true });

  assert.equal(canShowTurnChangesCard(null, false, 'session', false, '', 's1'), false);
  assert.equal(canShowTurnChangesCard(false, false, 'session', false, '', 's1'), false);
  assert.equal(canShowTurnChangesCard(true, true, 'session', false, '', 's1'), false);
  assert.equal(canShowTurnChangesCard(true, false, 'conversation', false, '', 'c1'), false);
  assert.equal(canShowTurnChangesCard(true, false, 'session', true, '', 's1'), false);
  assert.equal(canShowTurnChangesCard(true, false, 'session', false, 'subagent_transcript', 's1'), false);
  assert.equal(canShowTurnChangesCard(true, false, 'session', false, '', 's1@sub'), false);
  assert.equal(canShowTurnChangesCard(true, false, 'session', false, '', 's1'), true);

  const model = createClient();
  let hubShown = false;
  let failPut = false;
  let oldHub = false;
  const repo = makeRepo(async (path, method, body) => {
    if (path === '/api/v1/agents/turn-changes/settings') {
      if (oldHub) throw new HttpFailure(404);
      if (method === 'PUT') {
        if (failPut) throw new HttpFailure(500);
        hubShown = body.shown === true;
      }
      return { shown: hubShown, configured: true, can_write: true };
    }
    return {};
  });
  attachRepo(model, repo);

  const agentRow = ResourceRow.from({ session_id: 's1', machine_id: 'm1', manager: 'work', title: 'Agent', state: 'idle' }, 'session');
  model.sessions = [agentRow];
  model.selected = agentRow;
  const msg = new ChatMessage('m1', 'assistant', 'Done');
  msg.turnChanges = { files: [{ path: 'a.ts', added: 2, removed: 1 }], totals: { added: 2, removed: 1 } };
  model.renderedMessages = [msg];
  model.publishMessages();

  // Default null -> card hidden on visible message copy, raw projection keeps turnChanges
  assert.equal(model.turnChangesShown, null);
  assert.equal(model.messages[0].turnChanges, undefined);
  assert.ok(model.renderedMessages[0].turnChanges);

  await model.refreshTurnChangesSettings(repo, model.connectionGeneration(), model.scope());
  assert.equal(model.turnChangesShown, false);
  assert.equal(model.messages[0].turnChanges, undefined);

  // Turn on via PhoneAgentSettings -> Card appears cleanly
  const agentForm = new PhoneAgentSettings();
  await agentForm.open(model, 'phone_codex_config');
  assert.equal(await agentForm.setTurnChangesShown(model, true), true);
  assert.equal(model.turnChangesShown, true);
  assert.equal(model.messages[0].turnChanges.files[0].path, 'a.ts');

  // Cannot write when turnChangesCanWrite is false (including read-only or cached value before hub responds)
  model.turnChangesCanWrite = false;
  assert.equal(await model.setTurnChangesShown(false), false);
  assert.equal(model.turnChangesShown, true);
  model.turnChangesCanWrite = true;

  // Failed write restores previous state, records trError-safe key, and retries cleanly
  failPut = true;
  assert.equal(await agentForm.setTurnChangesShown(model, false), false);
  assert.equal(model.turnChangesShown, true);
  assert.equal(model.turnChangesError, 'failed');
  failPut = false;
  assert.equal(await agentForm.retryTurnChanges(model), true);
  assert.equal(model.turnChangesShown, false);
  assert.equal(model.turnChangesError, '');
  assert.equal(model.messages[0].turnChanges, undefined);

  // Older hub 404 -> disabled/unsupported & stays off
  oldHub = true;
  await model.refreshTurnChangesSettings(repo, model.connectionGeneration(), model.scope());
  assert.equal(model.turnChangesUnsupported, true);
  assert.equal(model.turnChangesShown, null);
  assert.equal(model.turnChangesCanWrite, false);
  assert.equal(await model.setTurnChangesShown(true), false);

  const agentSettingsPageSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneAgentSettingsPage.ets', import.meta.url), 'utf8');
  assert.match(agentSettingsPageSrc, /this\.model\.turnChangesConnected|this\.model\.turnChangesCanWrite/);
  assert.doesNotMatch(agentSettingsPageSrc, /this\.model\.turnChangesCanWrite \|\| this\.model\.turnChangesShown !== null/);
  assert.match(agentSettingsPageSrc, /trError\(this\.model\.turnChangesError\)/);
});

test('2. BotMux visibility (show_botmux) and transcript format live in Agents settings & filter AgentWorkspace', async () => {
  const settings = parseAgentsDisplaySettings({
    show_botmux: false,
    configured: true,
    use_herdr_tab_name: true,
    botmux_owner_union_id: 'ou_owner'
  });
  assert.equal(settings.showBotmuxSupported, true);
  assert.equal(settings.showBotmux, false);
  assert.equal(settings.botmuxOwnerUnionId, 'ou_owner');
  assert.equal(normalizeBotmuxDisplayMode('all'), 'all');
  assert.equal(normalizeBotmuxDisplayMode('unknown'), 'decode');
  assert.equal(shouldShowBotmuxSessionInAgents({ host: 'botmux' }, false, true, false), false);
  assert.equal(shouldShowBotmuxSessionInAgents({ host: 'botmux' }, true, true, false), true);
  assert.equal(shouldShowBotmuxSessionInAgents({ host: 'orca' }, false, true, false), true);

  const model = createClient();
  let hubShowBotmux = true;
  const recentUpdate = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString();
  const botmuxRaw = {
    session_id: 'bmx-1', machine_id: 'm1', manager: 'work', host: 'botmux',
    pane_id: 'botmux:1', cwd: '/repo', repo_root: '/repo', state: 'idle', status: 'idle', updated_at: recentUpdate
  };
  const cliRaw = {
    session_id: 'cli-1', machine_id: 'm1', manager: 'work',
    pane_id: 'herdr:1', cwd: '/repo', repo_root: '/repo', state: 'idle', status: 'idle', updated_at: recentUpdate
  };
  const repo = makeRepo(async (path, method, body) => {
    if (path === '/api/v1/agents/display-settings') {
      if (method === 'PUT' && typeof body.show_botmux === 'boolean') {
        hubShowBotmux = body.show_botmux;
      }
      return { show_botmux: hubShowBotmux, configured: true, use_herdr_tab_name: false };
    }
    if (path === '/api/v1/pins') return { spaces: [], sessions: [] };
    if (path === '/api/v1/mutes') return { spaces: [], sessions: [], allowed: [] };
    if (path === '/api/v1/sessions') return [botmuxRaw, cliRaw];
    if (path === '/api/v1/machines') return [{ id: 'm1', manager: 'work', name: 'Studio', online: true, trust: 'personal' }];
    return {};
  });
  attachRepo(model, repo);

  await model.refreshAgentsDisplay(repo, model.connectionGeneration(), model.scope());
  assert.equal(model.showBotmuxSupported, true);
  assert.equal(model.showBotmux, true);

  // AgentWorkspace shows BotMux session when showBotmux is true
  const botmuxSession = ResourceRow.from(botmuxRaw, 'session');
  botmuxSession.group = 'hub-1';
  const cliSession = ResourceRow.from(cliRaw, 'session');
  cliSession.group = 'hub-1';
  const machineRow = ResourceRow.from({ id: 'm1', manager: 'work', name: 'Studio', online: true, trust: 'personal' }, 'machine');
  machineRow.group = 'hub-1';
  model.machines = [machineRow];
  model.sessions = [botmuxSession, cliSession];
  model.directorySessions = [botmuxSession, cliSession];
  model.directoryMachines = [machineRow];
  model.sessionsReady = true;
  model.refreshDirectory = async () => {};

  const ws = new AgentWorkspace();
  await ws.open(model);
  assert.deepEqual(ws.sourceRows.map((r) => r.id).sort(), ['bmx-1', 'cli-1']);

  assert.equal(await model.setShowBotmux(false), true);
  assert.equal(model.showBotmux, false);
  ws.update(model);
  assert.deepEqual(ws.sourceRows.map((r) => r.id), ['cli-1']);

  // AgentWorkspace.loadHistory() also filters archived BotMux sessions when showBotmux is false
  const archBotmux = { ...botmuxRaw, session_id: 'bmx-arch', archived: true };
  const archCli = { ...cliRaw, session_id: 'cli-arch', archived: true };
  model.features = ['agent_session_archives'];
  model.archives = {
    async read(call) {
      await call('/api/v1/sessions/archived');
      return [ResourceRow.from(archBotmux, 'session'), ResourceRow.from(archCli, 'session')];
    }
  };
  await ws.setHistory(true);
  assert.deepEqual(ws.historyRows.map((r) => r.id), ['cli-arch']);
  assert.deepEqual(ws.sourceRows.map((r) => r.id), ['cli-arch']);

  assert.equal(await model.setShowBotmux(true), true);
  await ws.setHistory(true);
  assert.deepEqual(ws.historyRows.map((r) => r.id).sort(), ['bmx-arch', 'cli-arch']);

  // Transcript format is saved on device independently of showBotmux
  await model.setBotmuxDisplayMode('all');
  assert.equal(model.botmuxDisplayMode, 'all');
  assert.equal(await model.local.get('agent-botmux-mode'), 'all');

  // Verify settings UI houses BotMux visibility + conditional raw toggle cleanly and Conversation.ets binds reactively to model.botmuxDisplayMode without BotmuxModeBar
  const settingsPageSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneAgentSettingsPage.ets', import.meta.url), 'utf8');
  assert.match(settingsPageSrc, /settings\.agent\.option\.show_botmux/);
  assert.match(settingsPageSrc, /if \(this\.model\.showBotmux\)[\s\S]*settings\.agent\.option\.botmux_mode/);
  assert.match(settingsPageSrc, /settings\.agent\.option\.turn_changes/);
  const listPageSrc = readFileSync(new URL('../entry/src/main/ets/components/AgentListPage.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(listPageSrc, /botmux_mode/);
  const convSrc = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const messages = readFileSync(new URL('../entry/src/main/ets/models/ConversationMessages.ets', import.meta.url), 'utf8');
  assert.match(messages, /this\.model\.botmuxDisplayMode\s*===\s*'decode'/);
  assert.match(convSrc, /hidesBotmuxSentinel\([^)]*this\.model\.botmuxDisplayMode/);
  assert.match(messages, /hidesBotmuxSentinel\([^)]*this\.model\.botmuxDisplayMode/);
  const row = readFileSync(new URL('../entry/src/main/ets/components/ConversationMessageRow.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(convSrc + messages + row, /BotmuxModeBar|private botmuxMode|this\.botmuxMode\b/);
});

test('3. Personal Agent chats parse extension/model, prefs pin, web URL, account UI state, and external forward', async () => {
  const sources = parsePersonalAgentSources({
    sources: [
      { source: 'other', extension: 'other-ext', enabled: true, accounts: [{ accountId: 'acc-1', provider: 'muse', displayName: 'Not This' }] },
      {
        source: 'pac',
        extension: 'personal-agent-club',
        enabled: true,
        accounts: [{ accountId: 'acc-1', provider: 'claude_duet', displayName: 'Work Claude', lastError: 'Sign in again' }]
      }
    ]
  });
  const page = parsePersonalAgentSessionsPage({
    sessions: [{
      id: 'pac:agent:claude_duet:acc-1:main',
      source: 'pac',
      sessionKey: 'agent:claude_duet:acc-1:main',
      accountId: 'acc-1',
      provider: 'claude_duet',
      model: 'claude-duet-pro',
      title: 'Trip plans',
      canSend: true,
      unreadCount: 0,
      rankTimeMs: 1800000000000
    }],
    hasMore: false
  });
  const session = page.sessions[0];
  assert.equal(session.model, 'claude-duet-pro');
  assert.equal(personalAgentProviderLabel(session.provider), 'Claude Duet');
  assert.equal(personalAgentAccountOf(session, sources)?.displayName, 'Work Claude');
  assert.equal(personalAgentAccountOf(session, sources)?.lastError, 'Sign in again');
  assert.equal(personalAgentExtensionIdOf(session, sources), 'personal-agent-club');
  assert.equal(personalAgentWebURL('https://hub.example.com/persona', 'pac:a/b c'), 'https://hub.example.com/persona/a/pac%3Aa%2Fb%20c');
  assert.equal(personalAgentWebURL('ftp://hub.example.com', 'pac:a'), '');
  assert.deepEqual(JSON.parse(personalAgentAccountState('acc-1')), { a: 'acc-1', p: 'account' });
  assert.deepEqual(
    findPersonalAgentAccountsUIPage({ contributions: [{ extension: 'personal-agent-club', id: 'accounts', title: 'Accounts', placement: 'extension_page' }] }, 'personal-agent-club'),
    { extensionId: 'personal-agent-club', uiId: 'accounts', title: 'Accounts' }
  );

  // Message model parsing & forward block URL
  const messages = parsePersonalAgentMessages({
    messages: [{ externalId: 'm-1', role: 'assistant', model: 'claude-duet-pro', createTimeMs: 1800000000000, blocks: [{ type: 'text', text: 'Book 9:40 train.' }] }]
  });
  assert.equal(messages[0].model, 'claude-duet-pro');
  const updatedSession = parsePersonalAgentSession({ id: session.id, source: 'pac', sessionKey: session.sessionKey, provider: 'claude_duet', model: 'claude-duet-2' });
  assert.equal(updatedSession?.model, 'claude-duet-2');

  let prefs = parsePersonalAgentPrefs({ pins: ['other'], assign: { 'a': 'sec-1' } });
  prefs = togglePersonalAgentPin(prefs, session.id);
  assert.equal(isPersonalAgentPinned(prefs, session.id), true);
  assert.deepEqual(prefs.raw.assign, { a: 'sec-1' });
  const unpinnedSession = parsePersonalAgentSession({ id: 'pac:unpinned', source: 'pac', sessionKey: 'unpinned', provider: 'muse', title: 'Newer', rankTimeMs: 1900000000000 });
  const sorted = sortPersonalAgentSessionsByPin([unpinnedSession, session], prefs);
  assert.deepEqual(sorted.map((s) => s.id), [session.id, 'pac:unpinned']);
  assert.equal(isPersonalAgentPrefsUnsupportedStatus(404), true);
  assert.equal(isPersonalAgentPrefsUnsupportedStatus(405), true);
  assert.equal(isPersonalAgentPrefsUnsupportedStatus(500), false);
  assert.equal(personalAgentPrefsLocalKey('hub-1'), 'personal-agents-prefs:hub-1');
  prefs = togglePersonalAgentPin(prefs, session.id);
  assert.equal(isPersonalAgentPinned(prefs, session.id), false);

  // External Forward goes through PhoneChatForward into a target without fetching /items/.../full
  const block = makeForward({
    machineID: 'agents',
    sessionID: session.id,
    item: messages[0].externalId,
    role: 'other',
    author: personalAgentProviderLabel(session.provider),
    chat: session.title,
    project: '',
    machine: '',
    time: '2027-01-15T08:00:00Z',
    url: personalAgentForwardLink(session.id)
  }, messages[0].plainText, 'Forwarded from Claude Duet · Trip plans');
  assert.equal(block.url, 'persona://agents/pac%3Aagent%3Aclaude_duet%3Aacc-1%3Amain');
  assert.equal(forwardOrigin(block), undefined);

  const model = createClient();
  const mainConv = ResourceRow.from({ session_id: 'main', machine_id: 'mac', manager: 'work', title: 'Main', assistant: true }, 'conversation');
  const agentRow = ResourceRow.from({ session_id: 'blog', machine_id: 'mac', manager: 'work', title: 'Blog', state: 'idle' }, 'session');
  mainConv.group = 'hub-1';
  agentRow.group = 'hub-1';
  attachRepo(model, makeRepo(async () => ({})));
  model.mainId = 'main';
  model.mainMachineId = 'mac';
  model.conversations = [mainConv];
  model.sessions = [agentRow];
  model.selected = mainConv;

  const received = [];
  model.receiveForward = async (target, refs, images, transfer, admit, allowSelected) => {
    assert.ok(admit());
    assert.equal(allowSelected, true);
    received.push({ target, refs, images, transfer });
  };

  const forward = new PhoneChatForward();
  forward.startExternalForward(model, Wire.record(block), messages[0].plainText);
  assert.equal(forward.isChoosing(model), true);
  assert.equal(forward.main(model)?.id, 'main');
  assert.equal(forward.previews(model)[0].url, block.url);
  assert.equal(await forward.choose(model, mainConv), true);
  assert.equal(received.length, 1);
  assert.equal(received[0].refs[0].text, 'Book 9:40 train.');

  const sheetSrc = readFileSync(new URL('../entry/src/main/ets/components/PersonalAgentsSheet.ets', import.meta.url), 'utf8');
  assert.match(sheetSrc, /personal\.agents\.message\.copy/);
  assert.match(sheetSrc, /personal\.agents\.message\.forward/);
  assert.match(sheetSrc, /personal\.agents\.message\.share/);
  assert.match(sheetSrc, /personal\.agents\.settings\.pin/);
  assert.match(sheetSrc, /personal\.agents\.settings\.account/);
  assert.match(sheetSrc, /personal\.agents\.settings\.web/);
  assert.match(sheetSrc, /personal\.agents\.settings\.remove/);
  assert.match(sheetSrc, /if \(this\.forwardState\)\s*\{\s*this\.forwardState\.startExternalForward/);
  assert.match(sheetSrc, /@Monitor\('localForward\.choosing'\)/);
  assert.match(sheetSrc, /isPersonalAgentPrefsUnsupportedStatus/);
  assert.match(sheetSrc, /this\.replyDraft = ''/);
});

test('4. Hub conversation_order sorts Recent & All Chats, serializes moves/steps, handles legacy hubs, and resets with Undo', async () => {
  const rows = [
    ResourceRow.from({ session_id: 'main', machine_id: 'm1', manager: 'work', title: 'Main', updated_at: '2026-12-06T00:00:00Z' }, 'conversation'),
    ResourceRow.from({ session_id: 'c1', machine_id: 'm1', manager: 'work', title: 'First', updated_at: '2026-12-05T00:00:00Z' }, 'conversation'),
    ResourceRow.from({ session_id: 'c2', machine_id: 'm1', manager: 'work', title: 'Second', updated_at: '2026-12-06T01:00:00Z' }, 'conversation'),
    ResourceRow.from({ session_id: 'c3', machine_id: 'm1', manager: 'work', title: 'Third', updated_at: '2026-12-04T00:00:00Z' }, 'conversation')
  ];
  const history = new ScheduledChatOrigins([], []);
  const sidebarDefault = assistantSidebarChats(rows, 'main', 'm1', {}, history, '', 'work', []);
  assert.deepEqual(sidebarDefault.recent.map((r) => r.id), ['c2', 'c1', 'c3']);
  const sidebarOrdered = assistantSidebarChats(rows, 'main', 'm1', {}, history, '', 'work', ['c3', 'c1']);
  assert.deepEqual(sidebarOrdered.recent.map((r) => r.id), ['c3', 'c1', 'c2']);
  const groupsOrdered = allAssistantChatGroups(rows, 'main', 'm1', '', 'work', true, history, ['c3', 'c1']);
  assert.deepEqual(groupsOrdered[0].rows.map((r) => r.id), ['c3', 'c1', 'c2']);

  assert.deepEqual(afterConversationMove(['c3', 'c1', 'c2'], ['c3', 'c1', 'hidden-remote'], 'c2', 'c3'), ['c2', 'c3', 'c1', 'hidden-remote']);
  assert.deepEqual(afterConversationStep(['c3', 'c1', 'c2'], ['c3', 'c2'], ['c3', 'c1', 'c2'], 'c3', 1), ['c1', 'c2', 'c3']);
  assert.deepEqual(moveConversationIndices(['c3', 'c1', 'c2'], 2, 0), { from: 'c2', to: 'c3' });
  assert.deepEqual(isConversationOrderAcknowledged({}, ['c1']), { acknowledged: false, order: [] });
  assert.deepEqual(isConversationOrderAcknowledged({}, []), { acknowledged: true, order: [] });
  assert.deepEqual(parseConversationOrder([' a ', 'b', 'a', '']), ['a', 'b']);

  // Coordinator: serialized writes, newer move survives older error, failure rolls back
  const coord = new ConversationOrderCoordinator();
  const deferred = [];
  const kept = [];
  const p1 = coord.save(['c1', 'c2'], 'hub|work', () => new Promise((_res, rej) => deferred.push({ rej })), (s) => kept.push(s));
  const p2 = coord.save(['c2', 'c1'], 'hub|work', () => new Promise((res) => deferred.push({ res })), (s) => kept.push(s));
  assert.deepEqual(coord.shown('hub|work', []), ['c2', 'c1']);
  while (deferred.length < 1) await Promise.resolve();
  assert.equal(deferred.length, 1, 'second write waits for first write to finish');
  deferred[0].rej(new Error('first failed'));
  const r1 = await p1;
  assert.equal(r1.outcome, 'superseded');
  while (deferred.length < 2) await Promise.resolve();
  deferred[1].res({ conversation_order: ['c2', 'c1'] });
  const r2 = await p2;
  assert.equal(r2.outcome, 'saved');
  assert.deepEqual(kept.at(-1), ['c2', 'c1']);

  // ClientModel roundtrip: PUT /api/v1/assistant + reset returns prior order + unsupported hub detection
  const model = createClient();
  let storedOrder = ['c3', 'c1', 'c2'];
  let legacyOmitOrder = false;
  const repo = makeRepo(async (path, method, body) => {
    const basePath = path.split('?')[0];
    if (basePath === '/api/v1/assistant') {
      if (method === 'PUT' && Array.isArray(body.conversation_order)) {
        if (legacyOmitOrder) return { main: 'main', manager: 'work' };
        storedOrder = body.conversation_order.slice();
      }
      return {
        main: 'main',
        machine_id: 'm1',
        manager: 'work',
        conversation_order: storedOrder,
        conversations: rows.map((r) => ({ id: r.id, session_id: r.id, machine_id: 'm1', title: r.title, updated_at: Wire.text(r.data(), 'updated_at') }))
      };
    }
    return {};
  });
  attachRepo(model, repo);
  model.conversations = rows;
  model.mainId = 'main';
  model.mainMachineId = 'm1';
  await model.refreshAssistantSettings();
  assert.deepEqual(model.conversationOrder, ['c3', 'c1', 'c2']);

  assert.equal(await model.stepConversation('c2', -1, ['c3', 'c1', 'c2']), true);
  assert.deepEqual(model.conversationOrder, ['c3', 'c2', 'c1']);

  const beforeReset = await model.resetConversationOrder();
  assert.deepEqual(beforeReset, ['c3', 'c2', 'c1']);
  assert.deepEqual(model.conversationOrder, []);

  // Legacy hub omits conversation_order on non-empty PUT -> fails with CONVERSATION_ORDER_UNSUPPORTED and restores
  legacyOmitOrder = true;
  storedOrder = [];
  assert.equal(await model.saveConversationOrder(['c1', 'c2']), false);
  assert.equal(model.error, CONVERSATION_ORDER_UNSUPPORTED);
  assert.deepEqual(model.conversationOrder, []);

  // Optimistic update before PUT settles + stale refreshCurrent cannot overwrite newer save
  let resolveSlowSessions;
  let releasePut;
  const staleModel = createClient();
  const staleRepo = makeRepo(async (path, method) => {
    const basePath = path.split('?')[0];
    if (basePath === '/api/v1/sessions') {
      return new Promise((res) => { resolveSlowSessions = res; });
    }
    if (basePath === '/api/v1/assistant') {
      if (method === 'PUT') {
        return new Promise((res) => { releasePut = res; });
      }
      return { main: 'main', machine_id: 'm1', manager: 'work', conversation_order: ['c1', 'c2'], conversations: [] };
    }
    return {};
  });
  attachRepo(staleModel, staleRepo);
  staleModel.features = ['sessions_list'];
  const refreshP = staleModel.refresh();
  for (let i = 0; i < 4; i++) await Promise.resolve();
  assert.deepEqual(staleModel.conversationOrder, ['c1', 'c2']);
  const saveP = staleModel.saveConversationOrder(['c3', 'c1']);
  assert.deepEqual(staleModel.conversationOrder, ['c3', 'c1'], 'optimistic order visible immediately before awaiting network');
  resolveSlowSessions([]);
  await refreshP;
  assert.deepEqual(staleModel.conversationOrder, ['c3', 'c1'], 'slow refresh must not clobber newer pending order');
  releasePut({ conversation_order: ['c3', 'c1'] });
  assert.equal(await saveP, true);
  assert.deepEqual(staleModel.conversationOrder, ['c3', 'c1']);

  const allChatsSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneAllChats.ets', import.meta.url), 'utf8');
  const indexSrc = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  const menuSrc = readFileSync(new URL('../entry/src/main/ets/components/PhoneRecentChatMenu.ets', import.meta.url), 'utf8');
  assert.match(allChatsSrc, /\.onMove\(/);
  assert.match(allChatsSrc, /all_chats\.action\.move_up/);
  assert.match(allChatsSrc, /all_chats\.action\.reset_order/);
  assert.match(allChatsSrc, /this\.rows\.length > 1 \|\| this\.model\.conversationOrder\.length > 0/);
  assert.match(menuSrc, /recent\.action\.move_up/);
  assert.match(indexSrc, /recentChatMenu/);
  assert.match(indexSrc, /canReorderRecentChat\(this\.model, binding\.value, this\.conversationRowBindings\.length\)/);
  assert.match(indexSrc, /model\.conversationOrder/);
});

test('5. Cold-launch sessions_list hydrates Assistant history immediately from /api/v1/assistant and coalesces .hello', async () => {
  const model = createClient();
  let resolveSessions;
  let sessionCallCount = 0;
  let assistantCallCount = 0;

  const repo = makeRepo(async (path) => {
    const basePath = path.split('?')[0];
    if (basePath === '/api/v1/sessions') {
      sessionCallCount++;
      return new Promise((resolve) => { resolveSessions = resolve; });
    }
    if (basePath === '/api/v1/machines') return [];
    if (basePath === '/api/v1/assistant') {
      assistantCallCount++;
      return {
        main: 'main-chat',
        machine_id: 'mac-1',
        manager: 'work',
        conversation_order: ['conv-2', 'conv-1'],
        conversations: [
          { id: 'main-chat', session_id: 'main-chat', title: 'Main', updated_at: '2026-12-06T00:00:00Z' },
          { id: 'conv-1', session_id: 'conv-1', title: 'First History', updated_at: '2026-12-06T01:00:00Z' },
          { id: 'conv-2', session_id: 'conv-2', title: 'Second History', updated_at: '2026-12-05T00:00:00Z' }
        ]
      };
    }
    return {};
  });
  attachRepo(model, repo);
  model.features = ['sessions_list'];

  // Fire coalesced .hello hydration twice while /api/v1/sessions has NOT resolved yet
  const g = model.connectionGeneration();
  const s = model.scope();
  const h1 = model.hydrateSessionListAfterHello(g, s);
  const h2 = model.hydrateSessionListAfterHello(g, s);

  // Yield microtasks so /api/v1/assistant settles immediately while /api/v1/sessions stays pending
  for (let i = 0; i < 6; i++) await Promise.resolve();
  assert.equal(assistantCallCount, 1);
  assert.equal(sessionCallCount, 1);
  assert.equal(model.conversations.length, 3);
  assert.equal(model.mainId, 'main-chat');
  assert.deepEqual(model.conversationOrder, ['conv-2', 'conv-1']);

  resolveSessions([]);
  await Promise.all([h1, h2]);
  assert.equal(model.sessionsReady, true, 'the paged list was reconciled before marking hydration complete');
  assert.equal(sessionCallCount, 1, 'duplicate .hello frames coalesce onto one initial sessions_list hydration');

  // Repeated .hello on the same (generation, scope) skips redundant full hydration
  await model.hydrateSessionListAfterHello(g, s);
  assert.equal(sessionCallCount, 1, 'completed initial hydration is not repeated for the same generation and scope');

  // New generation hydrates again cleanly
  resolveSessions = undefined;
  const g2 = g + 1;
  model.generation = g2;
  const h3 = model.hydrateSessionListAfterHello(g2, s);
  for (let i = 0; i < 6; i++) await Promise.resolve();
  assert.equal(sessionCallCount, 2);
  resolveSessions([]);
  await h3;
});

test('6. Wave 38B 4-locale string catalogs stay in strict parity without duplicating base string.json keys', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const maps = new Map();
  for (const loc of locales) {
    const dir = new URL(`../entry/src/main/resources/${loc}/element/`, import.meta.url);
    const wave = JSON.parse(readFileSync(new URL('wave38b_agents_convos.json', dir), 'utf8')).string;
    assert.ok(wave.length >= 25);
    const waveMap = new Map(wave.map((e) => [e.name, e.value]));
    maps.set(loc, waveMap);

    const others = new Set();
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json') || file === 'wave38b_agents_convos.json' || file === 'color.json' || file === 'float.json') continue;
      const parsed = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      for (const entry of (parsed.string || [])) others.add(entry.name);
    }
    for (const key of waveMap.keys()) {
      assert.ok(waveMap.get(key).trim().length > 0, `${loc}:${key} empty`);
      assert.equal(others.has(key), false, `${loc}:${key} collides with existing element json`);
    }
  }
  const baseKeys = Array.from(maps.get('base').keys()).sort();
  for (const loc of locales) {
    assert.deepEqual(Array.from(maps.get(loc).keys()).sort(), baseKeys, `locale key mismatch for ${loc}`);
  }
});

test('7. Wave 38B polish: child views sync BotMux/TurnChanges settings & superseded conversation_order returns non-error', async () => {
  const root = createClient();
  let hubShowBotmux = true;
  let hubTurnChanges = false;
  const repo = makeRepo(async (path, method, body) => {
    if (path === '/api/v1/agents/display-settings') {
      if (method === 'PUT' && typeof body.show_botmux === 'boolean') hubShowBotmux = body.show_botmux;
      return { show_botmux: hubShowBotmux, configured: true, botmux_owner_union_id: 'ou_main' };
    }
    if (path === '/api/v1/agents/turn-changes/settings') {
      if (method === 'PUT') hubTurnChanges = body.shown === true;
      return { shown: hubTurnChanges, configured: true, can_write: true };
    }
    return {};
  });
  attachRepo(root, repo, 'hub-1', 'work');

  const sameProfileChild = createClient();
  attachRepo(sameProfileChild, repo, 'hub-1', 'personal');
  const childSession = ResourceRow.from({ session_id: 's-child', machine_id: 'm1', manager: 'personal', title: 'Child', state: 'idle' }, 'session');
  sameProfileChild.sessions = [childSession];
  sameProfileChild.selected = childSession;
  const childMsg = new ChatMessage('cm1', 'assistant', 'Updated');
  childMsg.turnChanges = { files: [{ path: 'x.ts', added: 1, removed: 0 }], totals: { added: 1, removed: 0 } };
  sameProfileChild.renderedMessages = [childMsg];

  const retiredChild = createClient();
  attachRepo(retiredChild, repo, 'hub-1', 'retired');
  retiredChild.retired = true;

  const foreignChild = createClient();
  attachRepo(foreignChild, repo, 'hub-2', 'work');

  root.views.set('hub-1|personal', sameProfileChild);
  root.views.set('hub-1|retired', retiredChild);
  root.views.set('hub-2|work', foreignChild);

  await root.refreshAgentsDisplay(repo, root.connectionGeneration(), root.scope());
  await root.refreshTurnChangesSettings(repo, root.connectionGeneration(), root.scope());
  assert.equal(sameProfileChild.showBotmuxSupported, true);
  assert.equal(sameProfileChild.showBotmux, true);
  assert.equal(sameProfileChild.botmuxOwnerUnionId, 'ou_main');
  assert.equal(sameProfileChild.turnChangesShown, false);
  assert.equal(sameProfileChild.turnChangesCanWrite, true);
  assert.equal(retiredChild.showBotmuxSupported, false);
  assert.equal(foreignChild.showBotmuxSupported, false);

  await root.setBotmuxDisplayMode('all');
  assert.equal(sameProfileChild.botmuxDisplayMode, 'all');
  assert.equal(retiredChild.botmuxDisplayMode, 'decode');
  assert.equal(foreignChild.botmuxDisplayMode, 'decode');

  assert.equal(await root.setShowBotmux(false), true);
  assert.equal(sameProfileChild.showBotmux, false);
  assert.equal(retiredChild.showBotmux, true);
  assert.equal(foreignChild.showBotmux, true);

  assert.equal(await root.setTurnChangesShown(true), true);
  assert.equal(sameProfileChild.turnChangesShown, true);
  assert.equal(sameProfileChild.messages[0].turnChanges.files[0].path, 'x.ts');
  assert.equal(retiredChild.turnChangesShown, null);
  assert.equal(foreignChild.turnChangesShown, null);

  assert.equal(await root.setTurnChangesShown(false), true);
  assert.equal(sameProfileChild.turnChangesShown, false);
  assert.equal(sameProfileChild.messages[0].turnChanges, undefined);

  // Superseded conversation_order save returns true without error when replaced by a newer move,
  // while a non-superseded failure returns false and surfaces model.error.
  const orderModel = createClient();
  const putResolvers = [];
  const orderRepo = makeRepo(async (path, method) => {
    if (path.split('?')[0] === '/api/v1/assistant' && method === 'PUT') {
      return new Promise((resolve, reject) => putResolvers.push({ resolve, reject }));
    }
    return {};
  });
  attachRepo(orderModel, orderRepo, 'hub-1', 'work');
  const firstMove = orderModel.saveConversationOrder(['c1', 'c2']);
  const secondMove = orderModel.saveConversationOrder(['c2', 'c1']);
  while (putResolvers.length < 1) await Promise.resolve();
  putResolvers[0].reject(new Error('transient_first_failure'));
  assert.equal(await firstMove, true, 'superseded move must not surface as a failure');
  assert.equal(orderModel.error, '');
  assert.deepEqual(orderModel.conversationOrder, ['c2', 'c1']);

  while (putResolvers.length < 2) await Promise.resolve();
  putResolvers[1].resolve({ conversation_order: ['c2', 'c1'] });
  assert.equal(await secondMove, true);

  const failingMove = orderModel.saveConversationOrder(['c1', 'c2']);
  while (putResolvers.length < 3) await Promise.resolve();
  putResolvers[2].reject(new Error('latest_failure'));
  assert.equal(await failingMove, false, 'non-superseded move failure still returns false');
  assert.equal(orderModel.error, 'failed');
});
