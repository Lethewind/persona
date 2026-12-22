import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const stubCalls = {
  links: [],
  navEffects: [],
  toastErrors: [],
  sends: []
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier.endsWith('.so')) {
      return { url: 'w26d-stub:kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      const target = specifier.endsWith('.ts') ? specifier : specifier + '.ts';
      return { url: new URL(target, context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if ([
        './Wire', './ClientBootstrap', './AssistantView', './DemoRepository', './NavigationContext', './ChatDraftStore',
        './HubRepository', './MutationStore', './TaskRouteCompat', './Compatibility', './InteractionDecision',
        '../core/RequestSource', '../core/ClientLocale', '../core/Domain', '../core/AgentEvents', '../core/ConversationPlan',
        '../core/ScopePolicy', '../core/StorageOwnership', '../core/MessageContent',
        '../core/MessageImageGallery', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/BackgroundActivity',
        '../core/ChatSendFeedback', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', './AgentAttention',
        './SessionArchive', './SessionRelations', '../core/WorkPresentation', '../core/HubCompat',
        '../core/HubModules', '../core/XiaoYiActions', '../core/NextSuggestions', '../core/RewindEdit',
        '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement',
        '../core/PhoneInterfaceStyle', '../core/ChatForwardWire', '../core/Markdown',
        '../core/SessionSnapshot', '../core/CountsView', '../core/NotificationSettings',
        '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch',
        '../core/SidebarNavigation', '../core/LabsSettings', '../core/TodoSubtasks',
        '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover',
        '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet',
        '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue',
        '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins',
        '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget',
        '../platform/NativeFormSync'
      ].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'w26d-stub:client:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../design/Strings') return { url: 'w26d-stub:strings', shortCircuit: true };
      if (specifier === '../platform/Haptics') return { url: 'w26d-stub:haptics', shortCircuit: true };
      if (specifier === './TaskRouteCompat') return { url: new URL('./TaskRouteCompat.ets', context.parentURL).href, shortCircuit: true };
      if (specifier === './MutationStore') return { url: 'w26d-stub:mutation-store', shortCircuit: true };
      if (['../platform/LocalStore', '../platform/CredentialVault', '../platform/Pairing',
        '../platform/NativeNotifications', '../platform/NativeLiveView', '../platform/DictationPreference',
        '../platform/NativePreview', './ToastCenter', './SshTunnel', './KnowledgeRecording',
        './DeviceLook', './ConversationTopicsStore', './ChatAttachments', './SessionWorkspace',
        './TranscriptModel', '../core/ContinuationState', '../platform/HubTransport',
        '../formability/PersonaFormAbility'
      ].includes(specifier)) {
        return { url: 'w26d-stub:client:' + specifier, shortCircuit: true };
      }
      if (specifier === './ExtensionUIModel' || specifier === './ClientModel') {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + '.ets', shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w26d-stub:kit:@kit.ArkTS') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const url = { URL: { parseURL: value => new URL(value) } };
          export const util = {
            TextEncoder: class { static create() { return new this(); } encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => new TextDecoder() },
            generateRandomUUID: () => crypto.randomUUID()
          };
        `
      };
    }
    if (url.startsWith('w26d-stub:kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const hilog = { info() {}, error() {} };
          export const common = {};
          export const i18n = { getSystemLanguage: () => 'en-US', System: { setAppPreferredLanguage() {} } };
          export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ name: 'com.nwverse.persona', versionCode: 1000000 }) };
          export const preferences = { async getPreferences() { return { getSync: () => '', putSync() {}, async flush() {} }; } };
          export const relationalStore = {};
          export const wantAgent = {};
          export const notificationManager = {};
          export class FormExtensionAbility {}
          export const formBindingData = { createFormBindingData: v => v };
          export const formInfo = { FormDimension: {} };
          export const formProvider = { async updateForm() {} };
          export class UIExtensionContentSession {}
          export class Want {}
        `
      };
    }
    if (url === 'w26d-stub:strings') {
      return { format: 'module', shortCircuit: true, source: 'export const tr = k => k; export const trError = k => k; export const Strings = { refresh() {} };' };
    }
    if (url === 'w26d-stub:haptics') {
      return { format: 'module', shortCircuit: true, source: 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };' };
    }
    if (url === 'w26d-stub:mutation-store') {
      return { format: 'module', shortCircuit: true, source: 'export class MutationRecord { id = ""; state = ""; path = ""; requiresReceipt = false; } export class MutationStore { static forgetHub() {} blocked() { return []; } }' };
    }
    if (url.startsWith('w26d-stub:client:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
          export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
          export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
          export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
          export const hilog = { info() {}, error() {} };
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', resultUnknown = false, resultPending = false, userMessage = '') {
              super(code || 'request_failed');
              this.status = status; this.code = code || 'request_failed'; this.resultUnknown = resultUnknown;
              this.resultPending = resultPending; this.userMessage = userMessage;
            }
          }
          export class EndpointConfig {
            constructor(baseUrl = '', hubId = '', token = '', pin = '', managerId = '', alternateUrls = []) {
              Object.assign(this, { baseUrl, hubId, token, pin, managerId, alternateUrls });
            }
          }
          export class HubTransport {
            async request() { return '{}'; }
            close() {}
            hello() { return true; }
            send() { return true; }
          }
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
            async purgeHub() {}
          }
          export class CredentialVault { async get() { return null; } async put() {} async remove() {} }
          export class TranscriptModel { async open() {} async latest() {} async older() {} close() {} }
          export class SessionWorkspace {}
          export class SshTunnel { initialize() {} stop() {} async bind() {} async acquire() { return undefined; } async forget() {} }
          export class KnowledgeRecording { static async forgetProfile() {} }
          export const dictationPreference = { choice: 'auto', last: '', load() {}, remember() {} };
          export const deviceLook = { async forgetHub() {} };
          export class Pairing { static async reachable(p) { return p; } }
          export class PairingTarget {}
          export class ChatAttachments { static allowHub() {} static async forgetHub() {} }
          export function clearImagePreviews() {}
          export const toastCenter = { error(m) { globalThis.__w26dToastErrors?.push(m); }, success() {}, info() {} };
          export const segment = encodeURIComponent;
          export const withSourceContext = text => text;
          export const messageDisplay = text => text;
          export const nativeNotifications = {
            async initialize() {}, async clear() {},
            features() { return ['managers', 'extension_operations', 'extension_ui_stream_v1', 'elicitation', 'file_transfer', 'agent_session_archives', 'sessions_search']; },
            receive() {}
          };
          export const nativeLiveView = { async initialize() {}, async receiveFleetEvent() {}, async syncFromModel() {}, async stopNow() {}, setForeground() {} };
          export function decodeContinuationState() { return undefined; }
          export const conversationTopicsStore = { forgetHub() {}, invalidate() {}, reconnect() {} };
          export function parseReplyTokenUsage() { return undefined; }
          export const replyTranslationStore = { pauseAll() {}, resumeAll() {}, resetAll() {}, bindOwner() {} };
          export class ReplyTranslationOwner {}
          export class WidgetSnapshot {
            needsYouCount = 0; workingCount = 0; unreadCount = 0; topTitle = ''; todayTokens = 0;
            openTodos = 0; updatedAt = 0; demoMode = false;
          }
          export const tr = k => k;
          export const trError = k => k;
          export const Strings = { refresh() {} };
          export const WIDGET_PREFS_NAME = 'persona_widget_store';
          export const WIDGET_SNAPSHOT_KEY = 'snapshot';
          export const WIDGET_FORM_IDS_KEY = 'form_ids';
          export const WIDGET_FORM_DIMS_KEY = 'form_dims';
          export async function publishWidgetSnapshotToPreferences() {}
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
globalThis.__w26dToastErrors = stubCalls.toastErrors;

const newAgentStart = await import('../entry/src/main/ets/core/NewAgentStart.ts');
const extLinks = await import('../entry/src/main/ets/core/ExtensionLinks.ts');
const wireCompat = await import('../entry/src/main/ets/core/WireCompatibility.ts');
const questionReads = await import('../entry/src/main/ets/core/QuestionReads.ts');
const sidebarNav = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
const assistantSearch = await import('../entry/src/main/ets/core/AssistantSearch.ts');
const tokenUsage = await import('../entry/src/main/ets/core/TokenUsage.ts');
const { AgentLaunchChoices } = await import('../entry/src/main/ets/models/AgentLaunchChoices.ets');
const { ExtensionUIModel } = await import('../entry/src/main/ets/models/ExtensionUI.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { PhoneSearchIndex } = await import('../entry/src/main/ets/models/PhoneChatSearch.ets');
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const { HubProfile, ResourceRow, ChatMessage } = await import('../entry/src/main/ets/models/Wire.ets');
const { buildWidgetSnapshotFromModel, resolveWidgetTodayTokens } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { HttpFailure } = await import('w26d-stub:client:../platform/HubTransport');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');
const createClient = testFixture(ClientModel, stopClientTimers);

function makeInboxRow(id, extra = {}) {
  return ResourceRow.from({ id, title: id, source: 'lark', account: 'acc', ...extra }, 'inbox');
}

function makeMockClient(callHandler) {
  const client = createClient();
  client.demo = false;
  client.connected = true;
  client.profile = new HubProfile('hub-1', 'Work Hub', 'https://hub.example', 't', '', 'work');
  client.features = ['managers', 'agent_session_archives', 'sessions_search', 'assistant_search'];
  client.repository = {
    async call(path, method = 'GET', body = {}) {
      return callHandler(path, method, body);
    },
    transport: {
      async request(path, method = 'GET', rawBody = '') {
        return JSON.stringify(await callHandler(path, method, rawBody ? JSON.parse(rawBody) : {}));
      }
    },
    close() {}
  };
  return client;
}

test('Track 1: NewAgentStart normalizes folders, filters Codex scratch dirs, orders primary vs worktree, and resolves fallbacks', () => {
  assert.equal(newAgentStart.canonicalDirectory(' /Users/dev/app/../repo/ '), '/Users/dev/repo');
  assert.equal(newAgentStart.canonicalDirectory('C:\\Work\\Sub\\..\\Proj'), 'c:/Work/Proj');
  assert.equal(newAgentStart.canonicalDirectory('\\\\NAS\\Share\\a\\..\\b'), '//nas/share/b');
  assert.equal(newAgentStart.canonicalDirectory('relative/path'), undefined);
  assert.equal(newAgentStart.canonicalDirectory('C:noSlash'), undefined);
  assert.equal(newAgentStart.normalizeDirectoryInput('  C:\\Work\\Proj\\  '), 'C:\\Work\\Proj');
  assert.equal(newAgentStart.normalizeDirectoryInput('  /Users//dev/../app/ '), '/Users/app');
  assert.equal(newAgentStart.validAbsoluteFolder('relative'), undefined);

  assert.equal(newAgentStart.isCodexScratchFolder('/Users/dev/Documents/Codex/2026-12-03/scratch'), true);
  assert.equal(newAgentStart.isCodexScratchFolder('/Users/dev/Projects/persona'), false);
  assert.equal(newAgentStart.usableProjectFolder('/Users/dev/Documents/Codex/2026-12-03/scratch'), undefined);

  const ordered = newAgentStart.orderedProjectPaths(['/Users/dev/worktrees/repo-wt', '/Users/dev/repo-main']);
  assert.deepEqual(ordered, ['/Users/dev/repo-main', '/Users/dev/worktrees/repo-wt']);

  const resolved = newAgentStart.resolveDefaultAgentFolder({
    saved: '/Users/dev/Documents/Codex/2026-12-03/scratch',
    recentDirs: ['relative', '/Users/dev/Projects/workspace'],
    sessions: [
      { machineId: 'other', manager: 'work', group: 'hub-1', cwd: '/wrong-machine', updatedAt: '2026-12-03T12:00:00Z' },
      { machineId: 'm1', manager: 'work', group: 'hub-1', assistant: true, cwd: '/assistant-dir', updatedAt: '2026-12-03T12:00:00Z' },
      { machineId: 'm1', manager: 'work', group: 'hub-1', cwd: '/session-fallback', updatedAt: '2026-12-03T11:00:00Z' }
    ],
    machineId: 'm1',
    machineManager: 'work',
    machineGroup: 'hub-1',
    machineHome: '/Users/dev'
  });
  assert.equal(resolved, '/Users/dev/Projects/workspace');

  const fromSession = newAgentStart.resolveDefaultAgentFolder({
    saved: '',
    recentDirs: ['/Users/dev/Documents/Codex/2026-12-03/tmp'],
    sessions: [
      { machineId: 'm1', manager: 'work', group: 'hub-1', archived: true, cwd: '/archived-dir', updatedAt: '2026-12-03T12:00:00Z' },
      { machineId: 'm1', manager: 'work', group: 'hub-1', cwd: '/session-live', updatedAt: '2026-12-03T11:00:00Z' }
    ],
    machineId: 'm1',
    machineManager: 'work',
    machineGroup: 'hub-1',
    machineHome: '/Users/dev'
  });
  assert.equal(fromSession, '/session-live');
});

test('Track 1: StartBlocker priority, ReconnectRetry, permission modes, attachment staging, and pinned default model', async () => {
  const offlineBlocker = newAgentStart.resolveAgentStartBlocker({
    hubConnected: false, hasMachine: true, machineOnline: true, hasPreset: false,
    hasMachinesShown: true, hasOnlineMachine: true, defaultsLoaded: true, loading: false,
    starting: false, cwd: '/repo', launcher: 'claude', hasLaunchers: true, codexNeedsMessage: false
  });
  assert.equal(offlineBlocker.kind, 'hubOffline');
  assert.equal(offlineBlocker.recovery, 'waitReconnect');

  const dirBlocker = newAgentStart.resolveAgentStartBlocker({
    hubConnected: true, hasMachine: true, machineOnline: true, hasPreset: false,
    hasMachinesShown: true, hasOnlineMachine: true, defaultsLoaded: true, loading: false,
    starting: false, cwd: 'not-absolute', launcher: 'claude', hasLaunchers: true, codexNeedsMessage: false
  });
  assert.equal(dirBlocker.kind, 'directoryMissing');
  assert.equal(dirBlocker.recovery, 'pickFolder');

  const retry = new newAgentStart.AgentReconnectRetryCoordinator();
  retry.arm('fp1', false, 1);
  assert.equal(retry.armed, true);
  assert.equal(retry.shouldAutoRetry(false, 1, 'fp1'), false);
  assert.equal(retry.shouldAutoRetry(true, 1, 'fp1'), true);
  assert.equal(retry.armed, false);

  retry.arm('fp1', false, 1);
  retry.onFingerprintChanged('fp2');
  assert.equal(retry.armed, false);

  const claudeModes = newAgentStart.resolveNewAgentPermissionModes({ name: 'claude', agent: 'claude' });
  assert.ok(claudeModes.some(m => m.id === 'acceptEdits'));
  assert.ok(claudeModes.some(m => m.id === 'bypassPermissions'));
  assert.equal(newAgentStart.sentNewAgentPermissionMode('bypassPermissions', { name: 'claude', agent: 'claude' }), 'bypassPermissions');

  assert.deepEqual(newAgentStart.resolveNewAgentPermissionModes({ name: 'omp', agent: 'omp', source: 'path' }), []);
  assert.deepEqual(newAgentStart.resolveNewAgentPermissionModes({ name: 'traex', agentType: 'traex', source: 'zshrc' }), []);
  assert.equal(newAgentStart.supportsFirstMessageAttachments({ name: 'codex', agent: 'codex' }), false);
  assert.equal(newAgentStart.supportsFirstMessageAttachments({ name: 'omp', agent: 'omp', source: 'path' }), false);
  assert.equal(newAgentStart.supportsFirstMessageAttachments({ name: 'claude', agent: 'claude' }), true);

  assert.equal(newAgentStart.validateFirstMessageAttachmentSize(0, 1024), '');
  assert.equal(newAgentStart.validateFirstMessageAttachmentSize(0, newAgentStart.NEW_AGENT_MAX_FILE_BYTES + 1), 'chat_attachment_file_too_large');
  assert.equal(newAgentStart.validateFirstMessageAttachmentSize(8, 1024), 'chat_attachment_limit_reached');
  assert.equal(
    newAgentStart.buildFirstMessageText('', '', ['/tmp/a b/c.png'], 0),
    "'/tmp/a b/c.png'"
  );
  assert.equal(
    newAgentStart.buildFirstMessageText('', '', [], 1),
    newAgentStart.FIRST_MESSAGE_IMAGE_FALLBACK
  );

  // Pin concrete default model (#18912)
  const choices = new AgentLaunchChoices();
  await choices.loadModels({
    scope: () => 'hub-1/work',
    connectionGeneration: () => 1,
    owns: () => true,
    repo: () => ({
      call: async () => ({
        agent: 'claude',
        models: [
          { id: 'default', name: 'Follow Default', default: true },
          { id: 'claude-sonnet', name: 'Claude Sonnet', is_default: true },
          { id: 'claude-opus', name: 'Claude Opus' }
        ]
      })
    })
  }, 'mac', 'claude');
  assert.deepEqual(choices.models.map(m => [m.id, m.isDefault]), [
    ['claude-sonnet', true],
    ['claude-opus', false]
  ]);
  assert.equal(choices.selectedModelId('default'), '');
  assert.equal(choices.selectedModelId('claude-sonnet'), 'claude-sonnet');
  assert.match(readEts('components/AgentStartPicker.ets'), /agent\.model\.default_badge/);
});

test('Track 2: ExtensionOpenTarget (#21673) & persona://compose handoff validation and ExtensionUIPage routing', async () => {
  const legacy = wireCompat.legacyProduct;
  assert.deepEqual(extLinks.parseExtensionOpenTarget('persona://session/mac-1/sess%209'), {
    kind: 'session',
    machine: 'mac-1',
    session: 'sess 9'
  });
  assert.deepEqual(extLinks.parseExtensionOpenTarget(`${legacy}://task/todo-42`), {
    kind: 'task',
    id: 'todo-42'
  });

  for (const bad of [
    '',
    'persona://Session/mac/sess',
    'persona://TASK/id',
    'persona://kb/doc',
    'persona://session/only-one',
    'persona://session/m/s/extra',
    'persona://task/a/b',
    'persona://task/..',
    'persona://task/%2e',
    'persona://session/m/a%2fb',
    'persona://session/m/s?x=1',
    'persona://session/m/s#frag',
    'persona://session/m/s\\bad',
    'persona://user@session/m/s',
    'persona://session:8080/m/s',
    'persona://task/id\x07',
    'https://evil.example/session/m/s'
  ]) {
    assert.equal(extLinks.parseExtensionOpenTarget(bad), undefined, `expected reject openTarget: ${bad}`);
  }

  assert.deepEqual(
    extLinks.parseExtensionComposeLink('persona://compose?prompt=daily_brief&text=Summarize%20today%27s%20inbox%20items'),
    { promptId: 'daily_brief', text: "Summarize today's inbox items" }
  );
  assert.deepEqual(
    extLinks.parseExtensionComposeLink(`${legacy.toUpperCase()}://CoMpOsE/?text=hi+world&prompt=p1`),
    { promptId: 'p1', text: 'hi world' }
  );

  for (const badCompose of [
    'persona://compose',
    'persona://compose?prompt=p1',
    'persona://compose?prompt=p1&text=ok&extra=1',
    'persona://compose?prompt=has%20space&text=ok',
    `persona://compose?prompt=${'😀'.repeat(65)}&text=ok`,
    'persona://compose?prompt=p1&text=%20%20%0A',
    `persona://compose?prompt=p1&text=${'a'.repeat(8001)}`,
    'persona://compose/sub?prompt=p1&text=ok',
    'persona://compose?prompt=p1&text=ok#hash',
    'persona://user@compose?prompt=p1&text=ok',
    'persona://compose:9000?prompt=p1&text=ok'
  ]) {
    assert.equal(extLinks.parseExtensionComposeLink(badCompose), undefined, `expected reject compose: ${badCompose}`);
  }

  // Verify ExtensionUIModel routes valid action.open (HTTP & stream) and compose URLs without hitting server callbacks
  let serverCalls = 0;
  const ui = new ExtensionUIModel();
  const initialView = {
    state: 's1',
    sections: [
      {
        title: 'Quick',
        items: [
          {
            key: 'jump',
            type: 'button',
            label: 'Open Task',
            action: { id: 'act-open', open: 'persona://task/todo-77', label: 'Open Task' }
          },
          {
            key: 'bad-open',
            type: 'button',
            label: 'Bad Open',
            action: { id: 'act-bad', open: 'persona://task/..', label: 'Bad Open' }
          }
        ]
      }
    ]
  };
  const client = makeMockClient(async () => {
    serverCalls++;
    return { view: initialView };
  });
  const effects = [];
  const externalLinks = [];
  ui.setNavigationHandler(effect => effects.push(effect));
  ui.setLinkHandler(addr => externalLinks.push(addr));
  ui.bind(client, 'ext-1', 'main', {}, initialView, false, '');
  ui.setVisible(true);
  ui.phase = 'ready';

  await ui.performAction('jump', 'act-open', 'press', {}, 'Open Task');
  assert.equal(serverCalls, 0);
  assert.equal(effects.length, 1);
  assert.equal(effects[0].kind, 'open');
  assert.deepEqual(effects[0].openTarget, { kind: 'task', id: 'todo-77' });

  // Invalid open target fails locally with extension_ui_open_invalid without firing network requests
  await ui.performAction('bad-open', 'act-bad', 'press', {}, 'Bad Open');
  assert.equal(serverCalls, 0);
  assert.equal(ui.error, 'extension_ui_open_invalid');
  ui.error = '';

  // Compose link through handleLink dispatches compose handoff without opening external browser
  ui.handleLink('persona://compose?prompt=review&text=Check%20PR%2026D');
  assert.equal(externalLinks.length, 0);
  assert.equal(effects.length, 2);
  assert.equal(effects[1].kind, 'compose');
  assert.equal(effects[1].composePromptId, 'review');
  assert.equal(effects[1].composeText, 'Check PR 26D');
  ui.dispose();

  // Stream event action.open routes locally without emitting extension_ui_event over transport
  const streamSent = [];
  const streamUi = new ExtensionUIModel();
  const streamClient = makeMockClient(async () => ({}));
  streamClient.features = ['managers', 'extension_ui_stream_v1'];
  streamClient.observeEvents = () => () => {};
  streamClient.repository.transport.send = raw => {
    streamSent.push(JSON.parse(raw));
    return true;
  };
  const streamEffects = [];
  streamUi.setNavigationHandler(effect => streamEffects.push(effect));
  streamUi.bind(streamClient, 'ext-s', 'main', {}, undefined, false, undefined, false);
  streamUi.setVisible(true);
  const openMsg = streamSent.find(m => m.request?.request === 'open');
  assert.ok(openMsg);
  const sentBefore = streamSent.length;
  streamUi.receive(JSON.stringify({
    type: 'extension_ui_stream',
    kind: 'snapshot',
    request_id: openMsg.request.request_id,
    snapshot: {
      protocol: 1,
      session: 'sess-s',
      epoch: 'e-1',
      version: 1,
      root_key: 'root',
      view: {
        sections: [
          {
            key: 'sec-s',
            items: [
              {
                type: 'button',
                key: 'stream-jump',
                action: { id: 'open-sess', open: 'persona://session/m1/s-9', label: 'Open Session' }
              }
            ]
          }
        ]
      }
    }
  }));
  await streamUi.performAction('stream-jump', 'open-sess', 'press', {}, 'Open Session');
  assert.equal(streamSent.length, sentBefore, 'internal openTarget must not send extension_ui_event');
  assert.equal(streamEffects.length, 1);
  assert.deepEqual(streamEffects[0].openTarget, { kind: 'session', machine: 'm1', session: 's-9' });
  streamUi.dispose();
});

test('Track 3: Inbox Collapsed (noise) chip appears with count, filters cleanly, and persists empty state when chosen', () => {
  const ws = new InboxWorkspace();
  ws.items = [
    makeInboxRow('a1', { tier: 'action' }),
    makeInboxRow('n1', { tier: 'noise' }),
    makeInboxRow('n2', { tier: 'noise' }),
    makeInboxRow('f1', { tier: 'fyi' }),
    makeInboxRow('d1', { done_at: '2026-12-03T10:00:00Z' })
  ];
  const initialView = ws.listView();
  assert.deepEqual(
    initialView.choices.map(c => [c.key, c.count]),
    [['action', 1], ['fyi', 1], ['noise', 2], ['done', 1], ['all', 0]]
  );
  ws.statusFilter = 'noise';
  const chosenNoiseView = ws.listView();
  assert.equal(chosenNoiseView.sections.length, 1);
  assert.equal(chosenNoiseView.sections[0].key, 'noise');
  assert.deepEqual(chosenNoiseView.sections[0].rows.map(r => r.id), ['n1', 'n2']);

  // When all collapsed rows are gone, the chosen 'noise' chip remains selectable
  ws.items = [makeInboxRow('a1', { tier: 'action' })];
  const emptiedNoiseView = ws.listView();
  assert.deepEqual(
    emptiedNoiseView.choices.map(c => [c.key, c.count]),
    [['action', 1], ['noise', 0], ['all', 0]]
  );
  assert.equal(emptiedNoiseView.sections.length, 0);
  assert.match(readEts('components/InboxWorkspacePage.ets'), /statusFilter === 'noise' \? 'flow_inbox_collapsed_empty'/);
});

test('Track 4: QuestionReadsBook GET/POST sync, 200-ID batching, 256-byte filter, 404 fallback, and unread gating', async () => {
  assert.equal(questionReads.questionReadsPath('m/1', 's 2'), '/api/v1/sessions/m%2F1/s%202/question-reads');

  const book = new questionReads.QuestionReadsBook();
  const requests = [];
  const transport = async (path, method, body) => {
    requests.push({ path, method, body });
    if (method === 'GET') {
      return { since: '2026-12-03T10:00:00Z', ids: ['q-server'] };
    }
    return { ok: true };
  };
  const snap1 = await book.load('m1', 's1', transport, Date.parse('2026-12-03T09:30:00Z'));
  assert.equal(snap1.ids.includes('q-server'), true);
  assert.equal(
    questionReads.isQuestionAnswerUnread('q-old', Date.parse('2026-12-03T09:00:00Z'), snap1),
    false,
    'entries < since should not be unread'
  );
  assert.equal(
    questionReads.isQuestionAnswerUnread('q-new', Date.parse('2026-12-03T11:00:00Z'), snap1),
    true
  );

  // Batch >200 IDs and skip >256-byte IDs
  const ids = [];
  for (let i = 0; i < 205; i++) ids.push('id-' + i);
  ids.push('x'.repeat(257));
  await book.markRead('m1', 's1', ids, transport);
  const posts = requests.filter(r => r.method === 'POST');
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.ids.length, 200);
  assert.equal(posts[1].body.ids.length, 5);
  const snapAfter = book.snapshot('m1', 's1');
  assert.equal(snapAfter.ids.includes('id-204'), true);
  assert.equal(snapAfter.ids.includes('x'.repeat(257)), false);

  // 404 latches local-only fallback per session book without losing in-memory read marks
  const fallbackBook = new questionReads.QuestionReadsBook();
  let calls = 0;
  const legacyTransport = async () => {
    calls++;
    throw new HttpFailure(404, 'not_found');
  };
  const fbSnap = await fallbackBook.load('m1', 's2', legacyTransport);
  assert.equal(fbSnap.localOnly, true);
  await fallbackBook.markRead('m1', 's2', ['local-q'], legacyTransport);
  assert.equal(calls, 1, 'should not keep calling server once 404 latched unsupported');
  assert.equal(fallbackBook.snapshot('m1', 's2').ids.includes('local-q'), true);
});

test('Track 5: Archived agent deep-link resolution (/sessions include_archived=1 -> /info -> /sessions/archived) & runtime search', async () => {
  assert.equal(
    assistantSearch.runtimeSessionExactLookupPath('mac-1', 'abc', true),
    '/api/v1/sessions?summary=0&limit=50&machine_id=mac-1&session_id=abc&include_archived=1'
  );
  assert.equal(
    assistantSearch.runtimeAgentSearchPath('fix bug', 40, true),
    '/api/v1/sessions?search=fix%20bug&summary=1&roots=1&limit=40&include_archived=1'
  );
  assert.equal(assistantSearch.isShortArchivedSessionPrefix('1234567'), false);
  assert.equal(assistantSearch.isShortArchivedSessionPrefix('12345678'), true);
  assert.equal(assistantSearch.isShortArchivedSessionPrefix('12345678-1234-1234-1234-1234567890ab'), false);

  const parsedSearch = assistantSearch.parseRuntimeSessionSearchAnswer({
    sessions: [
      {
        session_id: 's-arch',
        machine_id: 'm1',
        manager: 'work',
        title: 'Old Auth Audit',
        archived: true,
        archive_source: { kind: 'user', action: 'archive_close', client: 'web', device: 'Mac Studio' }
      }
    ],
    search_hits: {
      'm1/s-arch': {
        score: 42,
        evidence: { role: 'agent', before: 'Fixed ', match: 'auth', after: ' bug' }
      }
    },
    has_more: false,
    revision: 'rev-1',
    total: 1
  });
  assert.equal(parsedSearch.hits.length, 1);
  assert.equal(parsedSearch.hits[0].archived, true);
  assert.equal(parsedSearch.hits[0].archive_source.kind, 'user');
  assert.deepEqual(assistantSearch.archiveSourceTranslationSpec(parsedSearch.hits[0].archive_source), {
    key: 'archive_source_user_close_at',
    param: 'Web · Mac Studio'
  });

  // Fallback chain in ClientModel.resolveSessionByIds without polluting active sessions
  const seenPaths = [];
  const client = makeMockClient(async path => {
    seenPaths.push(path);
    if (path.startsWith('/api/v1/sessions?summary=0')) return { sessions: [] };
    if (path === '/api/v1/sessions/m1/deadbeef/info') throw new HttpFailure(404, 'not_found');
    if (path === '/api/v1/sessions/archived?machine_id=m1') {
      return {
        sessions: [
          { id: 'deadbeef-1111-2222-3333-444455556666', machine_id: 'm1', title: 'Archived Target', archived: true }
        ]
      };
    }
    return {};
  });
  const resolved = await client.resolveSessionByIds('m1', 'deadbeef', true);
  assert.ok(resolved);
  assert.equal(resolved.id, 'deadbeef-1111-2222-3333-444455556666');
  assert.equal(client.sessions.length, 0, 'archived deep-link row must not pollute active session roster');
  assert.equal(seenPaths.length, 3);
});

test('Track 6: SidebarNavigation partial PUT, validation bounds, merge preservation, and ClientModel WS/403/404 handling', async () => {
  const payloadOnlyPages = sidebarNav.buildNavigationPutPayload({
    pages: { order: ['home', 'inbox', 'settings'], shown: ['inbox'], hidden: ['schedules'] }
  });
  assert.equal(Object.hasOwn(payloadOnlyPages, 'pages'), true);
  assert.equal(Object.hasOwn(payloadOnlyPages, 'start'), false);

  assert.throws(() => sidebarNav.buildNavigationPutPayload({ start: 'Invalid Key!' }), /navigation_invalid_page_key/);
  assert.throws(() => sidebarNav.buildNavigationPutPayload({}), /navigation_empty_patch/);
  assert.equal(
    sidebarNav.validateSidebarPages({
      order: Array.from({ length: 257 }, (_, i) => 'p' + i),
      shown: [],
      hidden: []
    }),
    'navigation_too_many_pages'
  );

  // Merge preserves unmodified overview and assistant config fields
  const merged = sidebarNav.mergeNavigationRecord(
    { main: 'c1', overview: [{ kind: 'stat' }], start: 'inbox', hidden: ['old'] },
    { pages: { order: ['home', 'inbox'], shown: ['inbox'], hidden: ['health'] } }
  );
  assert.equal(merged.main, 'c1');
  assert.deepEqual(merged.overview, [{ kind: 'stat' }]);
  assert.equal(merged.start, 'inbox');
  assert.equal(Object.hasOwn(merged, 'hidden'), false);

  // arrangeHarmonyNavigationPages never hides settings and maps persona<->home, todo<->todos
  const arranged = sidebarNav.arrangeHarmonyNavigationPages(
    ['inbox', 'todo', 'health', 'settings'],
    { order: ['health', 'inbox'], shown: [], hidden: ['health', 'settings'] },
    new Set()
  );
  assert.deepEqual(arranged.shownSpaces, ['todo', 'inbox', 'settings']);
  assert.deepEqual(arranged.hiddenSpaces, ['health']);

  // ClientModel 403 rollback test
  const client403 = makeMockClient(async (_path, method) => {
    if (method === 'PUT') throw new HttpFailure(403, 'forbidden');
    return {};
  });
  client403.applyNavigationConfig({
    start: 'home',
    pages: { order: ['home', 'inbox', 'todo', 'settings'], shown: ['inbox'], hidden: [] },
    overview: [{ id: 'keep-me' }]
  });
  const ok403 = await client403.saveNavigationPatch({ start: 'inbox' });
  assert.equal(ok403, false);
  assert.equal(client403.navigationSyncStatus, 'readOnly');
  assert.equal(client403.startPageKey, 'home');

  // ClientModel 404 localOnly keeps edit locally
  const client404 = makeMockClient(async (_path, method) => {
    if (method === 'PUT') throw new HttpFailure(404, 'not_found');
    return {};
  });
  const ok404 = await client404.saveNavigationPatch({ start: 'inbox' });
  assert.equal(ok404, true);
  assert.equal(client404.navigationSyncStatus, 'localOnly');
  assert.equal(client404.startPageKey, 'inbox');

  // Offline local edit sets navPendingUpload=true and ignores partial inbound WS navigation frames
  const clientOffline = makeMockClient(async () => ({}));
  clientOffline.connected = false;
  clientOffline.applyNavigationConfig({ start: 'home', pages: { order: ['home', 'inbox'], shown: ['inbox'], hidden: [] } });
  const okOff = await clientOffline.saveNavigationPatch({ start: 'inbox' });
  assert.equal(okOff, false);
  assert.equal(clientOffline.navPendingUpload, true);
  assert.equal(clientOffline.startPageKey, 'inbox');
  // Inbound WS while navPendingUpload is true must not clobber local startPageKey
  clientOffline.applyNavigationConfig({ start: 'health' }, true);
  assert.equal(clientOffline.startPageKey, 'inbox');
});

test('Sidebar-only pushes leave the active page, route gates and modules available across Harmony layouts', () => {
  const model = makeMockClient(() => ({}));
  model.features = ['modules', 'module.mail', 'module.recording'];
  function method(source, name) {
    const start = source.indexOf(`${name}(`);
    assert.ok(start >= 0, name);
    return source.slice(start, source.indexOf('\n  }', start) + 4);
  }
  const index = readEts('pages/Index.ets');
  const methods = [method(index, 'hiddenPagesChanged'), method(index, 'arrangedSpaces'),
    method(readEts('components/PhoneMoreOverlay.ets'), 'destinationKeys')];
  const Shell = new Function('return ' + stripTypeScriptTypes(`class Shell { ${methods.join('\n')} }`))();
  const opened = [];
  const shell = Object.assign(new Shell(), {
    model, wide: () => true, applications: { visible: true }, openSpace: key => opened.push(key)
  });
  model.event(JSON.stringify({ type: 'navigation', sidebar_omitted: ['inbox', 'todos', 'knowledge', 'settings'] }));
  for (const layout of ['drawer', 'wide', 'rail']) {
    const entries = shell.arrangedSpaces(layout);
    assert.ok(!entries.some(key => ['inbox', 'todo', 'knowledge'].includes(key)));
    if (layout !== 'drawer') assert.ok(entries.includes('settings'));
  }
  shell.spaces = shell.arrangedSpaces('drawer');
  assert.deepEqual(shell.destinationKeys(), [...shell.spaces, 'review_center', 'settings']);
  for (const section of [2, 5, 6]) {
    model.section = section;
    shell.hiddenPagesChanged();
  }
  assert.deepEqual(opened, []);
  assert.equal(model.inboxPageVisible(), true);
  assert.equal(model.todosPageVisible(), true);
  assert.equal(model.knowledgePageVisible(), true);
  assert.equal(model.mailModuleAllowed(), true);
  assert.equal(model.larkModuleAllowed(), false);
  model.event(JSON.stringify({ type: 'navigation', sidebar_omitted: [] }));
  assert.ok(shell.arrangedSpaces('drawer').includes('knowledge'));
  model.applyNavigationConfig({ pages: { hidden: ['kb'] } });
  shell.hiddenPagesChanged();
  assert.deepEqual(opened, ['persona']);
});

test('sidebar recovery is a single authorized PATCH, never a page or start preference write', async () => {
  const writes = [];
  const model = makeMockClient((path, method, body) => {
    writes.push({ path, method, body });
    return { sidebar_omitted: body.op === 'restore_page' ? [] : ['kb'], pages: { hidden: ['kb'] }, start: 'home' };
  });
  const pages = { order: ['kb', 'inbox'], shown: ['kb'], hidden: ['health'] };
  model.applyNavigationConfig({ start: 'kb', pages, sidebar_omitted: ['knowledge', 'settings'] });
  assert.equal(await model.setSidebarOmitted('kb', false), false);
  model.features.push('navigation_sidebar_visibility_v1');
  for (const key of ['settings', '', 'bad page']) assert.equal(await model.setSidebarOmitted(key, true), false);
  model.viewerRole = 'answer';
  assert.equal(await model.setSidebarOmitted('kb', false), false);
  model.viewerRole = 'full';
  model.connected = false;
  assert.equal(await model.setSidebarOmitted('kb', false), false);
  model.connected = true;
  assert.equal(await model.setSidebarOmitted('knowledge', false), true);
  assert.deepEqual(model.sidebarOmitted(), []);
  assert.equal(await model.setSidebarOmitted('kb', true), true);
  assert.deepEqual(model.sidebarOmitted(), ['kb']);
  assert.deepEqual(writes, ['restore_page', 'omit_page'].map(op => ({
    path: '/api/v1/navigation', method: 'PATCH', body: { op, page: 'kb' }
  })));
  assert.deepEqual(JSON.parse(model.sidebarConfig).pages, pages);
  assert.equal(model.startPageKey, 'kb');
  await model.saveNavigationPatch({ start: 'inbox' });
  assert.deepEqual(writes[2].body, { start: 'inbox' });
});

test('sidebar PATCH keeps the latest push, rejects stale owners and exposes failed saves without replay', async () => {
  let finish;
  const model = makeMockClient(() => new Promise(resolve => { finish = resolve; }));
  model.features.push('navigation_sidebar_visibility_v1');
  model.applyNavigationConfig({ sidebar_omitted: ['inbox'] });
  const pending = model.setSidebarOmitted('inbox', false);
  assert.equal(await model.setSidebarOmitted('todos', true), false);
  model.event(JSON.stringify({ type: 'navigation', sidebar_omitted: ['todos'], start: 'kb' }));
  finish({ sidebar_omitted: [] });
  await pending;
  assert.deepEqual(model.sidebarOmitted(), ['todos']);
  assert.equal(model.startPageKey, 'kb');
  const invalid = model.setSidebarOmitted('todos', false);
  finish({});
  assert.equal(await invalid, false);
  assert.deepEqual(model.sidebarOmitted(), ['todos']);
  assert.equal(model.sidebarVisibilityError, 'conversation_layout_unconfirmed');
  assert.equal(model.navPendingUpload, false);
  const stale = model.setSidebarOmitted('todos', false);
  model.generation++;
  finish({ sidebar_omitted: [] });
  assert.equal(await stale, false);
  assert.deepEqual(model.sidebarOmitted(), ['todos']);
});

test('Navigation edits preserve the mask across assistant refresh, server replies and offline retries', async () => {
  const writes = [];
  const model = makeMockClient((_path, _method, body) => {
    writes.push(body);
    return { sidebar_omitted: ['schedules'] };
  });
  model.applyNavigationConfig({ sidebar_omitted: ['knowledge', 'settings'], future: { compact: true } });
  model.acceptSidebarConfig({ main: 'chat', leaders: ['chat'] });
  const pages = { order: ['kb'], shown: ['kb'], hidden: [] };
  assert.equal(await model.saveNavigationPatch({ pages }), true);
  assert.deepEqual(writes[0], { pages, sidebar_omitted: ['kb'], future: { compact: true } });
  assert.deepEqual(JSON.parse(model.sidebarConfig).sidebar_omitted, ['routines']);
  model.connected = false;
  await model.saveNavigationPatch({ start: 'kb' });
  model.event(JSON.stringify({ type: 'navigation', start: 'inbox', sidebar_omitted: ['todos'] }));
  model.connected = true;
  await model.refreshNavigation(model.repository, model.connectionGeneration(), model.scope());
  assert.deepEqual(writes[1], { start: 'kb', sidebar_omitted: ['todos'], future: { compact: true } });
});

test('Track 7a: NativeFormSync hydrates todayTokens from ClientModel /usage/days, /metrics fallback, and today message replyUsage', async () => {
  const fixedNow = Date.parse('2026-12-03T12:00:00Z');
  const fromDays = tokenUsage.todayTokensFromUsageDays(
    {
      usage: {
        zone: 'UTC',
        days: [
          { date: '2026-12-02', in: 9000, out: 0 },
          { date: '2026-12-03', in: 1000, out: 500, cache_read: 200 }
        ]
      }
    },
    fixedNow
  );
  assert.equal(fromDays, 1700);

  const fromMetrics = tokenUsage.todayTokensFromMetrics({
    machines: [{ usage: { today: 1200 } }, { usage: { today: 800 } }]
  });
  assert.equal(fromMetrics, 2000);

  // ClientModel refreshTodayTokens populates todayTokens -> WidgetSnapshot carries real total
  const client = makeMockClient(async path => {
    if (path === '/api/v1/usage/days?days=2') throw new HttpFailure(500, 'unavailable');
    if (path === '/api/v1/metrics') return { machines: [{ usage: { today: 4321 } }] };
    return {};
  });
  await client.refreshTodayTokens(client.repository, client.connectionGeneration(), client.scope());
  assert.equal(client.todayTokens, 4321);
  assert.equal(resolveWidgetTodayTokens(client), 4321);
  const snap = buildWidgetSnapshotFromModel(client);
  assert.equal(snap.todayTokens, '4.32K');

  // Fallback to today's replyUsage messages when cached todayTokens is 0
  client.todayTokens = 0;
  const now = new Date();
  const todayMsg = new ChatMessage();
  todayMsg.role = 'assistant';
  todayMsg.at = now.getTime();
  todayMsg.replyUsage = { inTokens: 10, outTokens: 20, cacheReadTokens: 0, cacheWriteTokens: 0, total: 30 };
  const oldMsg = new ChatMessage();
  oldMsg.role = 'assistant';
  oldMsg.at = now.getTime() - 48 * 3600_000;
  oldMsg.replyUsage = { inTokens: 500, outTokens: 500, cacheReadTokens: 0, cacheWriteTokens: 0, total: 1000 };
  client.messages = [oldMsg, todayMsg];
  assert.equal(resolveWidgetTodayTokens(client), 30);
});

test('Track 7b: Conversation.ets Ctrl/Cmd+Enter sends unconditionally in inline & expanded draftPage regardless of returnSends', () => {
  const convSrc = readEts('components/Conversation.ets');
  const dockSrc = readEts('models/ConversationDecisionDockModel.ets');
  const start = dockSrc.indexOf('  private returnActive(');
  const observerEnd = dockSrc.indexOf('  private syncMentionForDraft(', start);
  assert.ok(start >= 0 && observerEnd > start);
  assert.match(convSrc, /onKeyPreIme\(\(event:\s*KeyEvent\): boolean\s*=>\s*this\.dock\.observeReturnModifiers\(event\)\)/);

  const snippet = dockSrc.slice(start, observerEnd);
  const KeyCode = { KEYCODE_ENTER: 2054, KEYCODE_NUMPAD_ENTER: 2119 };
  const KeyType = { Down: 0, Up: 1 };
  const EnterKeyType = { Send: 4 };
  const Harness = new Function(
    'KeyCode', 'KeyType', 'EnterKeyType', 'inputMethod', 'setTimeout',
    'return ' + stripTypeScriptTypes('class Harness {\n' + snippet + '\n}')
  )(KeyCode, KeyType, EnterKeyType, { getCurrentInputMethodSubtype: () => ({ id: 'Direct', language: 'english', mode: 'lower' }) }, fn => fn());

  const makeHarness = (returnSends, draftEditorOpen, meta = false) => {
    const sent = [];
    const instance = Object.assign(new Harness(), {
      look: { returnSends },
      fieldFocused: !draftEditorOpen,
      draftEditorOpen,
      modeMenuOpen: false,
      actionsVisible: false,
      chooser: { session: '' },
      attachmentSheet: false,
      sending: false,
      composingReturn: false,
      returnDispatching: false,
      inputRevision: 0,
      modifierRevision: 0,
      returnKeyMode: '',
      allowLineBreak: false,
      refocusInline: true,
      pageField: { stopEditing() {} },
      inlineField: { addText() {} },
      model: { draftLoading: false, connected: true, operationBlocked: () => false },
      sendCurrent: () => true,
      draftEditorCurrent: () => draftEditorOpen,
      composerAvailable: () => true,
      primaryStop: () => false,
      primaryEnabled: () => true,
      stop() {},
      async sendDraft() { sent.push(returnSends ? 'send-on-return' : 'newline-on-return'); }
    });
    const event = {
      type: KeyType.Down,
      keyCode: KeyCode.KEYCODE_ENTER,
      metaKey: meta ? 1 : 0,
      getModifierKeyState(mods) {
        if (mods.includes('Ctrl')) return !meta;
        return false;
      }
    };
    return { instance, event, sent };
  };

  // returnSends=false + Ctrl+Enter (inline) -> sends immediately and consumes key (true)
  const a = makeHarness(false, false, false);
  assert.equal(a.instance.observeReturnModifiers(a.event), true);
  assert.deepEqual(a.sent, ['newline-on-return']);

  // returnSends=false + Cmd/Meta+Enter (expanded draftPage) -> sends immediately and closes draftEditorOpen
  const b = makeHarness(false, true, true);
  assert.equal(b.instance.observeReturnModifiers(b.event), true);
  assert.equal(b.instance.draftEditorOpen, false);
  assert.deepEqual(b.sent, ['newline-on-return']);

  // returnSends=true + Ctrl+Enter -> also sends immediately and consumes key
  const c = makeHarness(true, false, false);
  assert.equal(c.instance.observeReturnModifiers(c.event), true);
  assert.deepEqual(c.sent, ['send-on-return']);

  // Active IME composition never triggers Ctrl/Cmd+Enter send
  const comp = makeHarness(false, false, false);
  comp.instance.composingReturn = true;
  assert.equal(comp.instance.observeReturnModifiers(comp.event), false);
  assert.deepEqual(comp.sent, []);
});

test('Track 8: navigation_agent_links.json has identical non-empty keys across all 4 locales and string.json stays clean', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  for (const locale of locales) {
    const items = JSON.parse(readFileSync(new URL(`${locale}/element/navigation_agent_links.json`, resRoot), 'utf8')).string;
    assert.ok(Array.isArray(items) && items.length >= 60, `${locale} has expected keys`);
    const names = items.map(e => e.name);
    assert.equal(new Set(names).size, names.length, `${locale} duplicate keys in navigation_agent_links.json`);
    for (const item of items) {
      assert.ok(typeof item.value === 'string' && item.value.trim().length > 0, `${locale}.${item.name} empty`);
    }
    keySets.set(locale, names.slice().sort());
  }
  const baseKeys = keySets.get('base');
  for (const locale of locales.slice(1)) {
    assert.deepEqual(keySets.get(locale), baseKeys, `${locale} mismatches base keys`);
  }

  // Review Fix 7: zh_CN uses "在 {arg}" (surface/device), never "于 {arg}" (timestamp preposition)
  const zhItems = JSON.parse(readFileSync(new URL('zh_CN/element/navigation_agent_links.json', resRoot), 'utf8')).string;
  for (const k of ['archive_source_user_at', 'archive_source_user_close_at', 'archive_source_user_force_at', 'archive_source_space_close_at', 'archive_source_idle_at']) {
    const val = zhItems.find(e => e.name === k)?.value || '';
    assert.match(val, /在 \{arg\}/, `${k} must use 在 {arg}, got ${val}`);
    assert.doesNotMatch(val, /于 \{arg\}/, `${k} must not use 于 {arg}, got ${val}`);
  }
});

test('Review fixes: SettingsDirectory avoids chained .bindSheet(), ExtensionView linkView & openReader trust boundary', () => {
  const settingsDirSrc = readEts('components/SettingsDirectory.ets');
  assert.doesNotMatch(settingsDirSrc, /\}\s*\)\s*\.bindSheet\(/, 'SettingsDirectory must not chain two .bindSheet() modifiers on one node');
  assert.match(settingsDirSrc, /Column\(\)\.width\(0\)\.height\(0\)\.bindSheet\(\$\$this\.navigationOrderOpen/);
  assert.match(settingsDirSrc, /\.bindSheet\(\$\$this\.savedPromptsOpen/);

  const navSheetSrc = readEts('components/NavigationOrderSheet.ets');
  assert.doesNotMatch(navSheetSrc, /\}\s*\)\s*\.bindSheet\(/);

  const extViewSrc = readEts('components/ExtensionView.ets');
  const linkViewStart = extViewSrc.indexOf('@Builder private linkView(');
  const fieldViewStart = extViewSrc.indexOf('@Builder private fieldView(', linkViewStart);
  assert.ok(linkViewStart >= 0 && fieldViewStart > linkViewStart);
  const linkViewBlock = extViewSrc.slice(linkViewStart, fieldViewStart);
  assert.match(linkViewBlock, /this\.allowedLink\(Wire\.text\(item, 'url'\)\)/);
  assert.match(extViewSrc, /safeHTTPS\(address\) \|\| !!parseExtensionComposeLink\(address\) \|\| !!parseExtensionOpenTarget\(address\)/);

  // Untrusted general openReader must NOT route persona://compose or ExtensionOpenTarget
  const indexSrc = readEts('pages/Index.ets');
  const openReaderBlock = indexSrc.slice(indexSrc.indexOf('private openReader('), indexSrc.indexOf('@Builder readerContent('));
  assert.doesNotMatch(openReaderBlock, /parseExtensionComposeLink|parseExtensionOpenTarget/);
});

test('Review fixes: multi-step Conversation question read scanning marks turn only once final reply enters viewport', () => {
  const readingSrc = readEts('models/ConversationTranscriptReading.ets');
  const start = readingSrc.indexOf('  private markVisibleQuestionsInViewport(');
  const end = readingSrc.indexOf('\n  }', start);
  assert.ok(start >= 0 && end > start);
  const method = readingSrc.slice(start, end + 4);
  const Harness = new Function(
    'questionEntryKey', 'isQuestionAnswerUnread',
    'return ' + stripTypeScriptTypes('class Harness {\n' + method + '\n}')
  )(questionReads.questionEntryKey, questionReads.isQuestionAnswerUnread);

  const marked = [];
  const reads = { scope: 'm1/s1', since: 1000, ids: [], localOnly: false, loaded: true, pendingCount: 0 };
  const h = Object.assign(new Harness(), {
    active: true,
    readingPrefix: () => 1,
    lines: [
      { id: 'u1', message: { id: 'q1#0', itemId: 'q1', role: 'user', at: 1500, narration: false } },
      { id: 'process:step1', message: undefined },
      { id: 'work1', message: undefined },
      { id: 'plan1', message: undefined },
      { id: 'nar1', message: { id: 'nar1', itemId: 'nar1', role: 'assistant', at: 1600, narration: true } },
      { id: 'ans1', message: { id: 'ans1', itemId: 'ans1', role: 'assistant', at: 2000, narration: false } },
      { id: 'u2', message: { id: 'q2', itemId: 'q2', role: 'user', at: 2500, narration: false } }
    ],
    model: {
      selected: { id: 's1', machine: 'm1' },
      isChat: () => true,
      questionReadsFor: () => reads,
      markQuestionAnswersRead: async (keys) => { marked.push(...keys); }
    }
  });

  // Viewport shows u1 + intermediate process/work/narration only (prefix=1 -> line index 0..4) -> do NOT mark q1 yet
  h.markVisibleQuestionsInViewport(1, 5);
  assert.deepEqual(marked, []);

  // Viewport now includes ans1 (line index 5 -> list index 6) -> marks q1 even though scrolled past u1
  h.markVisibleQuestionsInViewport(3, 6);
  assert.deepEqual(marked, ['q1']);
});

test('extension compose opens only a fresh editable draft and leaves the main draft untouched', async () => {
  const requests = [], opened = [];
  const client = makeMockClient(async (path, method, body) => {
    requests.push({ path, method, body });
    return { session: { id: 'fresh', machine_id: 'm1', assistant: true } };
  });
  client.repository.newConversation = HubRepository.prototype.newConversation;
  client.mainId = 'main-conv';
  client.refresh = async () => {};
  client.loadChat = async () => {};
  client.acknowledgeVisibleSession = async () => {};
  const mainRow = ResourceRow.from({ id: 'main-conv', machine_id: 'm1', assistant: true }, 'conversation');
  client.conversations = [mainRow];
  await client.select(mainRow);
  client.updateDraft('Keep writing here');
  await client.persistDraft();

  const source = readEts('models/ShellRoutes.ets');
  const methods = ['handoffComposeToAssistant', 'newConversation'].map(name => {
    const start = source.search(new RegExp(`  (?:async )?${name}\\(`));
    assert.notEqual(start, -1);
    return source.slice(start, source.indexOf('\n  }', start) + 4);
  });
  const Shell = new Function('return ' + stripTypeScriptTypes(`class Shell { ${methods.join('\n')} }`))();
  const shell = Object.assign(new Shell(), {
    model: client, detailModel: client, shownName: 'conversation', navigationIntent: 0,
    creatingConversations: new Set(), stack: { clear() {} }, savePath() {},
    pushChat: row => opened.push(row.id)
  });
  await shell.handoffComposeToAssistant(client, 'What happened?');
  assert.deepEqual(opened, ['fresh']);
  assert.equal(client.selected.id, 'fresh');
  assert.equal(client.draft, 'What happened?');
  await shell.handoffComposeToAssistant(client, 'Another prompt');
  assert.deepEqual(opened, ['fresh']);
  assert.equal(client.draft, 'Another prompt');
  client.updateDraft('Edited before sending');
  const fresh = client.selected;
  await client.select(mainRow);
  assert.equal(client.draft, 'Keep writing here');
  assert.equal(JSON.parse(await client.local.get('draft:' + client.target(fresh))).text, 'Edited before sending');
  assert.deepEqual(requests, [{ path: '/api/v1/assistant/conversations', method: 'POST', body: { main: false, prompt: '' } }]);

  const errors = [];
  client.reportError = error => errors.push(error.message);
  client.repository.newConversation = async () => { throw new Error('offline'); };
  await shell.handoffComposeToAssistant(client, 'Never fall back to main');
  assert.deepEqual(errors, ['offline']);
  assert.deepEqual(opened, ['fresh']);
  await client.select(mainRow);
  assert.equal(client.draft, 'Keep writing here');
});

test('Review fixes: sessions_lookup gate, navStartPendingUpload reset preserve, preserveReorderedNavigationKeys, todayTokensRefreshing reset & PhoneSearchIndex failure', async () => {
  // 1. sessions_lookup gating: sessions_list alone must NOT trigger /api/v1/sessions?summary=0
  const callsNoLookup = [];
  const cNoLookup = makeMockClient(async path => { callsNoLookup.push(path); return {}; });
  cNoLookup.features = ['managers', 'sessions_list'];
  await cNoLookup.resolveSessionByIds('m1', 's1', false);
  assert.deepEqual(callsNoLookup, []);

  const callsWithLookup = [];
  const cLookup = makeMockClient(async path => {
    callsWithLookup.push(path);
    return {
      sessions: [{ session_id: 's1', machine_id: 'm1', title: 'Found' }],
      remove: [],
      has_more: false,
      revision: 'rev-1'
    };
  });
  cLookup.features = ['managers', 'sessions_lookup'];
  const hit = await cLookup.resolveSessionByIds('m1', 's1', false);
  assert.ok(hit);
  assert.equal(callsWithLookup[0], '/api/v1/sessions?summary=0&limit=50&machine_id=m1&session_id=s1');

  // 2. preserveReorderedNavigationKeys retains unmapped p:<ext>/<page> keys
  assert.deepEqual(
    sidebarNav.preserveReorderedNavigationKeys(
      ['home', 'p:notes/daily', 'inbox', 'todos', 'settings'],
      ['home', 'todos', 'inbox', 'settings']
    ),
    ['home', 'p:notes/daily', 'todos', 'inbox', 'settings']
  );

  // 3. navStartPendingUpload replays "start": "" on reconnect after offline Start Page reset to Main
  const navCalls = [];
  const cNav = makeMockClient(async (path, method, body) => {
    navCalls.push({ path, method, body });
    if (path === '/api/v1/navigation' && method === 'PUT') return { start: body.start ?? '' };
    return {};
  });
  cNav.applyNavigationConfig({ start: 'inbox', pages: { order: ['home', 'inbox'], shown: ['inbox'], hidden: [] } }, true);
  cNav.connected = false;
  const savedOffline = await cNav.saveNavigationPatch({ start: '' });
  assert.equal(savedOffline, false);
  assert.equal(cNav.startPageKey, '');
  cNav.connected = true;
  await cNav.refreshNavigation(cNav.repository, cNav.connectionGeneration(), cNav.scope());
  assert.equal(navCalls.length, 1);
  assert.equal(navCalls[0].method, 'PUT');
  assert.equal(Object.hasOwn(navCalls[0].body, 'start'), true);
  assert.equal(navCalls[0].body.start, '');

  // 4. PhoneChatSearch marks failed=true and clears stale matches on malformed runtime search reply
  const searchIdx = new PhoneSearchIndex();
  const dummyRow = ResourceRow.from({ session_id: 'old', machine_id: 'm1', title: 'Stale' }, 'session');
  searchIdx.matches = [{ row: dummyRow, subtitle: 'old', hitId: '', ranges: [], archived: false }];
  const searchOwner = makeMockClient(async () => ({ sessions: 'invalid-payload' }));
  await searchIdx.lookupAgents(searchOwner, 'audit', searchIdx.revision, searchOwner.connectionGeneration(), searchOwner.scope());
  assert.equal(searchIdx.failed, true);
  assert.deepEqual(searchIdx.matches, []);
  searchIdx.close();

  // 5. selectProfile resets in-flight todayTokensRefreshing lock so next Hub can refresh
  const slowDays = new Promise(() => {});
  const cSlow = makeMockClient(async () => slowDays);
  void cSlow.refreshTodayTokens(cSlow.repository, cSlow.connectionGeneration(), cSlow.scope());
  await cSlow.selectProfile(new HubProfile('hub-2', 'Personal', 'https://hub2.example', 't2', '', 'personal'), false);
  const c2Calls = [];
  cSlow.connected = true;
  cSlow.repository = {
    async call(path) { c2Calls.push(path); return { usage: { zone: 'UTC', days: [{ date: new Date().toISOString().slice(0, 10), in: 55 }] } }; },
    close() {}
  };
  await cSlow.refreshTodayTokens(cSlow.repository, cSlow.connectionGeneration(), cSlow.scope());
  assert.equal(c2Calls.length, 1);

  // 6. NavigationOrderSheet excludes settings from startPageOptions, wraps start picker & uses controlBar touch targets
  const navSheetSrc = readEts('components/NavigationOrderSheet.ets');
  assert.match(navSheetSrc, /k !== 'home' && k !== 'settings' && !this\.isHidden\(k\)/);
  assert.match(navSheetSrc, /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  assert.match(navSheetSrc, /\.id\('navigation\.order\.reset'\)/);
  assert.match(navSheetSrc, /\.constraintSize\(\{ minHeight: Tokens\.controlBar \}\)/);

  // 7. AgentStartPicker wraps badge & Index touch targets + loadingLaunchers guard
  assert.match(readEts('components/AgentStartPicker.ets'), /Flex\(\{\s*wrap:\s*FlexWrap\.Wrap/);
  const idxSrc = readEts('pages/Index.ets');
  assert.match(readEts('models/ShellAgentLaunch.ets'), /@Trace loadingLaunchers: boolean = false;/);
  assert.match(idxSrc, /ButtonStyles\.touchRegion\(18\)/);
  assert.match(idxSrc, /ButtonStyles\.touchRegion\(24\)/);
});
