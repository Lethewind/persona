import { registerSnapshotTaskpool } from './support/session-snapshot-taskpool.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { existsSync, readFileSync } from 'node:fs';
import { stopClientTimers, testFixture } from './support/test-resources.mjs';

const stubs = new Map([
  ['dev-rich-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false) {
        super(code || 'request_failed'); this.status = status; this.code = code;
        this.resultUnknown = resultUnknown; this.resultPending = resultPending;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['dev-rich-stub:local-store', 'export class LocalStore { data=new Map(); revision(){return 0;} accepts(){return true;} async put(k,v){this.data.set(k,v);} async get(k){return this.data.get(k)||"";} async remove(k){this.data.delete(k);} allowHub(){} async purgeHub(){} }'],
  ['dev-rich-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static forgetHub(){} static shared() { throw new Error("stub"); } }'],
  ['dev-rich-stub:client-model', 'export class ClientModel {}'],
  ['dev-rich-stub:arkts', 'export const url = { URL: { parseURL: (v) => new URL(v) } }; export const util = { generateRandomUUID: () => "uuid-1", TextEncoder: class { static create(){ return new this(); } encodeInto(v){ return new TextEncoder().encode(v); } }, TextDecoder: { create: () => ({ decodeToString: () => "" }) } };'],
  ['dev-rich-stub:client-boundary', `
    export const hilog = { info(){}, warn(){}, error(){}, debug(){} };
    export class SshTunnel { initialize(){} stop(){} async bind(client){this.client=client;} async acquire(){return undefined;} async forget(){} }
    export class KnowledgeRecording { static async forgetProfile(){} }
    export const deviceLook = { async forgetHub(){} };
    export const dictationPreference = { choice:'auto', last:'', load(){}, remember(){} };
    export const i18n = { getSystemLanguage(){ return 'en-US'; }, System: { setAppPreferredLanguage(){} } };
    export function clearImagePreviews() {}
    export class ChatAttachments { static allowHub(){} static async forgetHub(){} static suppressStoredSnapshot(){} static async commitStoredSnapshot(){} }
    export const nativeNotifications = { async clear(){}, features(){ return ['elicitation']; } };
    export const nativeLiveView = { async initialize(){}, async receiveFleetEvent(){}, async syncFromModel(){}, async stopNow(){}, setForeground(){} };
    export class SessionWorkspace {}
    export const common = {};
    export const bundleManager = { BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 }, getBundleInfoForSelfSync: () => ({ versionCode: 1000000 }) };
    export const preferences = { async getPreferences(){ return { getSync:()=>'', putSync(){}, async flush(){} }; } };
    export const replyTranslationStore = { pauseAll(){}, resumeAll(){}, resetAll(){}, async loadLocalPrefs(){}, toggle(){}, retry(){}, async setDefaultReplyMode(){}, async fetchRemotePrefs(){ return { enabled:false, target:'zh-Hans', mail:true }; }, async saveRemotePrefs(){ return true; } };
    export class ReplyTranslationOwner { constructor(scopeKey='', callDirect=async()=>({}), deviceId=async()=>'') { this.scopeKey=scopeKey; this.callDirect=callDirect; this.deviceId=deviceId; } }
    export class CredentialVault {}
    export const tr = (k) => k;
    export const Strings = { refresh(){} };
    export const withSourceContext = (t) => t;
    export const messageDisplay = (t) => t;
    export class TranscriptModel {}
    export class Pairing { static async reachable(p){ return p; } }
    export class PairingTarget {}
    export function decodeContinuationState(){ return undefined; }
    export async function clearWidgetSnapshot(){}
    export function scheduleWidgetSnapshotSync(){}
    export const conversationTopicsStore = { forgetHub(){}, invalidate(){}, reconnect(){} };
    export function parseReplyTokenUsage(){ return undefined; }
    export class IndexedArchiveStore { allowHub(){} hubEpoch(){return 0;} scopeFor(h,m,e=0){return JSON.stringify([h,m,e]);} isOpen(){return false;} isScopeCurrent(){return true;} async open(){} async close(){} async purgeHub(){} async clearOnDemo(){} async search(){return [];} async indexConversations(){} async indexMessages(){} async indexKnowledge(){} }
    export class LocalAiBridge { allowHub(){} async initialize(){} async release(){} async purgeHub(){} async indexImage(){return false;} async searchImages(){return [];} async answerFromArchive(){return {query:'',answer:'',engine:'extractive_fallback',citations:[],promptBytes:0,redactionCount:0,rejectedCrossScopeCount:0,truncated:false};} getDiagnostics(){return {localChatModelSupported:false,ragSupported:false,retrievalSupported:false,visionSearchSupported:false,activeRagEngine:'extractive_fallback',indexedImageCount:0,lastError:''};} }
    export class ConfidentialVault { probeCapability(){return {capability:'SystemCapability.Security.ConfidentialSpace',capabilitySupported:false,enclaveAppConfigured:false,assetStoreReady:false,mode:'asset_store_fallback',lastProbeError:''};} async remove(){} async redactForLocalInference(_h,t){return {redactedText:t,redactionCount:0,categories:[],mode:'asset_store_fallback',enclaveUsed:false,fallbackReason:''};} }
    export const nativePushKit = { diagnosticsSnapshot(){return {status:'idle',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, async inspectToken(){return {status:'unavailable',registered:false,hasToken:false,maskedToken:'',tokenLength:0,tokenFingerprint:'',lastCheckedAtMs:0,messageCount:0};}, getTokenForCopy(){return '';} };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Compatibility.ets') && specifier === '../core/ChatForwardWire') {
      return { url: new URL('../core/ChatForwardWire.ts', context.parentURL).href, shortCircuit: true };
    }
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets')) {
      return { url: 'dev-rich-stub:client-model', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') return { url: 'dev-rich-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'dev-rich-stub:local-store', shortCircuit: true };
    if (specifier === './TaskRouteCompat') return { url: new URL('./TaskRouteCompat.ets', context.parentURL).href, shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'dev-rich-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'dev-rich-stub:arkts', shortCircuit: true };
    if (context.parentURL?.endsWith('/ClientModel.ets')) {
      if (['./SessionRelations', './ClientBootstrap', './SessionArchive', '../core/SessionSnapshot', '../core/BackgroundActivity', '../core/ChatForwardWire', '../core/ChatSendFeedback', '../core/RequestSource', '../core/ClientLocale', '../core/DictationLanguage', '../core/HubDictationWire', '../core/UnreadQuietRules', '../core/Domain', '../core/HubCompat', '../core/HubModules', '../core/Markdown', '../core/MessageContent', '../core/NextSuggestions', '../core/PhoneInterfaceStyle', '../core/RewindEdit', '../core/ScopePolicy', '../core/StorageOwnership', '../core/TranscriptCache', '../core/FeedCacheSync', '../core/XiaoYiActions', '../core/CountsView', '../core/CardReplyPlace', '../core/SideRequest', '../core/WithdrawnMessages', '../core/InterjectionPlacement', '../core/NotificationSettings', '../core/TokenUsage', '../core/QuestionReads', '../core/AssistantSearch', '../core/SidebarNavigation', '../core/IntegrationsV2', '../core/LabsSettings', '../core/MultiComputerLaunch', '../core/ClaudeTakeover', '../core/MeshPairing', '../core/HubRoutePreferences', '../core/AssistantWatches', '../core/SupervisionFleet', '../core/OfflineArchiveSearch', '../core/OfflineOutboxQueue', '../core/TurnChanges', '../core/BotmuxSettings', '../core/ConversationOrder', '../core/ConversationPins', '../core/FollowUpDelivery', '../core/PendingWriteSummary', '../core/RuntimeMemoryBudget', './AgentAttention', './AssistantView', './ChatDraftStore', './DemoRepository', './HubRepository', './InteractionDecision', './NavigationContext', './Wire', '../core/WorkPresentation', '../core/AgentEvents', '../core/ConversationPlan', '../core/MessageImageGallery'].includes(specifier)) {
        const base = new URL(specifier, context.parentURL);
        return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
      }
      return { url: 'dev-rich-stub:client-boundary', shortCircuit: true };
    }
    if ((context.parentURL?.endsWith('/AssistantView.ets') || context.parentURL?.endsWith('/DemoRepository.ets') || context.parentURL?.endsWith('/DemoTransport.ets') || context.parentURL?.endsWith('/HubRepository.ets') || context.parentURL?.endsWith('/NavigationContext.ets') || context.parentURL?.endsWith('/ChatDraftStore.ets') || context.parentURL?.endsWith('/InteractionDecision.ets') || context.parentURL?.endsWith('/AgentAttention.ets')) && specifier.startsWith('.')) {
      if (specifier === '../core/StorageOwnership') return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      if (specifier.startsWith('../platform/') || specifier === '@kit.ArkTS') return { url: 'dev-rich-stub:client-boundary', shortCircuit: true };
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      if (specifier.startsWith('../core/')) {
        return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
      }
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ts') ? specifier : specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});
registerSnapshotTaskpool();

const {
  buildConnectorThreadPath,
  buildConnectorThreadReplyBody,
  buildConnectorThreadReplyPath,
  computeThreadRunLayouts,
  formatGitHubQuoteReply,
  formatThreadReference,
  mergeOlderThreadMessages,
  mergeRefreshedThreadMessages,
  parseThreadPage,
  threadMessageSummary
} = await import('../entry/src/main/ets/core/ConnectorThread.ts');

const {
  buildServiceTierPayload,
  currentServiceTier,
  parseServiceTiers,
  speedOptionsForSession,
  speedUnavailableReason
} = await import('../entry/src/main/ets/core/ModelSpeed.ts');

const {
  formatDetailedFileSize,
  isWritableFileFolder,
  modeChangeSummaryWords,
  octalPermissions,
  parseFileInfoResponse,
  permissionAccessKey,
  permissionMatrix,
  permissionSummaryWords,
  symbolicPermissions,
  tildeFilePath,
  togglePermissionMatrixBit
} = await import('../entry/src/main/ets/core/FilePermissions.ts');

const {
  buildChatExportCard,
  CHAT_EXPORT_CARD_MAX_MESSAGES
} = await import('../entry/src/main/ets/core/ChatExportCard.ts');

const { CHAT_EXPORT_DEFAULT_LIMIT } = await import('../entry/src/main/ets/core/ChatExport.ts');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { ClientModel } = await import('../entry/src/main/ets/models/ClientModel.ets');
const createClient = testFixture(ClientModel, stopClientTimers);
const { InboxWorkspace } = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const createInboxWorkspace = testFixture(InboxWorkspace, workspace => workspace.close());
const { SessionComposerModes } = await import('../entry/src/main/ets/models/SessionComposerModes.ets');
const { sessionModeAvailable, sessionModeSettingsPage } = await import('../entry/src/main/ets/models/SessionModes.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

test('ConnectorThread parses pages, formats GitHub quotes & references, and merges older/refreshed messages', () => {
  const page = parseThreadPage({
    chat: {
      id: 'example-org/releasedesk#142',
      name: 'Developer Parity',
      kind: 'pr',
      state: 'open',
      reply: 'github_comment',
      branch: { head: 'feat/harmony-dev-rich-parity', base: 'main' },
      labels: [{ name: 'harmony', color: '0055FF' }]
    },
    messages: [
      { id: 'm2', at: '2026-11-27T08:10:00Z', sender: { id: 'u1', name: 'Alex' }, mine: false, text: 'Line one\nLine two' },
      { id: 'm3', at: '2026-11-27T08:11:00Z', sender: { id: 'u1', name: 'Alex' }, mine: false, media: [{ kind: 'video', duration: 65 }] }
    ],
    before: 'm2'
  });

  assert.equal(page.chat.id, 'example-org/releasedesk#142');
  assert.equal(formatThreadReference(page.chat.id), 'example-org/releasedesk · #142');
  assert.equal(page.before, 'm2');
  assert.equal(threadMessageSummary(page.messages[1]), '[Video 1:05]');

  const quoted = formatGitHubQuoteReply(page.messages[0], 'Looks good!');
  assert.equal(quoted, '> Line one\n> Line two\n\nLooks good!');

  const layouts = computeThreadRunLayouts(page.messages);
  assert.equal(layouts[0].separates, true);
  assert.equal(layouts[1].continues, true);
  assert.equal(layouts[0].endsRun, false);
  assert.equal(layouts[1].endsRun, true);

  const olderPage = parseThreadPage({
    chat: page.chat,
    messages: [
      { id: 'm1', at: '2026-11-27T08:00:00Z', sender: { id: 'u2', name: 'Mina' }, text: 'Earlier note' },
      { id: 'm2', at: '2026-11-27T08:10:00Z', sender: { id: 'u1', name: 'Alex' }, text: 'Duplicate ignored' }
    ]
  });
  const combined = mergeOlderThreadMessages(page.messages, olderPage.messages);
  assert.deepEqual(combined.map((m) => m.id), ['m1', 'm2', 'm3']);

  const refreshed = mergeRefreshedThreadMessages(combined, [
    page.messages[0],
    page.messages[1],
    parseThreadPage({ chat: page.chat, messages: [{ id: 'm4', at: '2026-11-27T08:20:00Z', sender: { name: 'Me' }, mine: true, text: 'Done' }] }).messages[0]
  ]);
  assert.deepEqual(refreshed.map((m) => m.id), ['m1', 'm2', 'm3', 'm4']);

  assert.equal(
    buildConnectorThreadPath('github', 'example-org/releasedesk#142', 'm2', 30, 'mgr'),
    '/api/v1/connectors/github/thread?thread=example-org%2Freleasedesk%23142&limit=30&before=m2&manager=mgr'
  );
  assert.equal(buildConnectorThreadReplyPath('github', 'mgr'), '/api/v1/connectors/github/thread/reply?manager=mgr');
  assert.deepEqual(buildConnectorThreadReplyBody('t1', 'telegram_send', 'Hi', 'm3'), {
    thread: 't1',
    action: 'telegram_send',
    text: 'Hi',
    reply_to: 'm3'
  });
});

test('InboxWorkspace connector thread enforces owns(generation, scope) across load, pagination, and reply', async () => {
  const repo = new DemoRepository();
  const ws = createInboxWorkspace();
  let generation = 1;
  let scope = 'demo-scope';
  const calls = [];
  let onCall = undefined;
  const wrappedRepo = {
    async call(path, method = 'GET', body = {}) {
      calls.push({ path, method, body });
      const res = await repo.call(path, method, body);
      onCall?.(path, method);
      return res;
    }
  };
  const client = {
    connected: true,
    demo: true,
    features: ['messaging'],
    profile: { id: 'demo-hub', manager: 'demo' },
    connectionGeneration: () => generation,
    scope: () => scope,
    owns: (g, s) => g === generation && s === scope,
    repo: () => wrappedRepo,
    loadView: async () => '',
    saveView: async () => {}
  };

  const rows = await repo.inbox();
  const gh = rows.find((r) => r.id === 'demo-inbox-github');
  assert.ok(gh, 'demo-inbox-github fixture must exist');

  await ws.open(client, gh);
  assert.equal(ws.hasConnectorThread(), true);
  await ws.loadConnectorThread();
  assert.equal(ws.connectorThreadLoaded, true);
  assert.equal(ws.connectorThreadMessages.length, 3);
  assert.ok(ws.connectorThreadBefore);

  const loadedOlder = await ws.loadOlderConnectorThread();
  assert.equal(loadedOlder, true);
  assert.equal(ws.connectorThreadMessages.length, 5);
  assert.equal(ws.connectorThreadBefore, '');

  const sent = await ws.replyConnectorThread('Ship it!', ws.connectorThreadMessages[1]);
  assert.equal(sent, true);
  const replyCall = calls.find((c) => c.method === 'POST' && c.path.includes('/connectors/github/thread/reply'));
  assert.ok(replyCall);
  assert.match(replyCall.body.text, /^> Verified 44vp touch targets/);
  assert.equal(ws.connectorThreadMessages.at(-1).text.includes('Ship it!'), true);

  // Stale owner guard: rotating generation mid-flight rejects reply & refresh state updates.
  const countBeforeStale = ws.connectorThreadMessages.length;
  onCall = () => { generation = 2; };
  assert.equal(await ws.replyConnectorThread('Stale reply'), false);
  assert.equal(ws.connectorThreadMessages.length, countBeforeStale);
});

test('ModelSpeed gates on advertised service_tiers, sends service_tier alone, and works on Demo main & changelog', async () => {
  assert.deepEqual(parseServiceTiers({ service_tiers: ['default', 'priority'] }), ['default', 'priority']);
  assert.deepEqual(
    parseServiceTiers({ service_tiers: [{ id: 'default', name: 'Native' }, { id: 'priority', name: 'Fast' }] }),
    ['default', 'priority']
  );
  assert.deepEqual(speedOptionsForSession({}), []);
  assert.deepEqual(speedOptionsForSession({ service_tiers: [] }), []);

  const opts = speedOptionsForSession({ service_tiers: ['default', 'priority'], service_tier: 'priority' });
  assert.deepEqual(opts.map((o) => o.id), ['default', 'priority']);
  assert.equal(currentServiceTier({ service_tier: 'priority' }), 'priority');

  assert.equal(speedUnavailableReason({ status: 'working', state: 'working', capabilities: { send: true } }), '');
  assert.equal(speedUnavailableReason({ status: 'offline' }), 'offline');
  assert.equal(speedUnavailableReason({ starting: true }), 'session_starting');
  assert.equal(speedUnavailableReason({ read_only: true }), 'session_view_only');
  assert.deepEqual(buildServiceTierPayload('priority'), { service_tier: 'priority' });

  // SessionComposerModes single-field service_tier dispatch on DemoRepository
  const repo = new DemoRepository();
  const roster = repo.roster();
  const mainRow = roster.conversations.find((c) => c.id === 'demo-main');
  const changelogRow = roster.sessions.find((s) => s.id === 'demo-agent-changelog');
  const reviewRow = roster.sessions.find((s) => s.id === 'demo-agent-review');

  assert.equal(sessionModeAvailable(mainRow, 'service_tier'), true);
  assert.equal(sessionModeAvailable(changelogRow, 'service_tier'), true);
  assert.equal(sessionModeAvailable(reviewRow, 'service_tier'), false);
  assert.equal(sessionModeSettingsPage('service_tier'), 'session_speed');

  const sentBodies = [];
  const wrappedRepo = {
    mutations: { blocked: () => [] },
    async call(path, method = 'GET', body = {}, _op = '', admit = undefined) {
      if (admit && !admit()) throw new Error('request_updated');
      if (method === 'POST') sentBodies.push({ path, body });
      return repo.call(path, method, body);
    }
  };
  let selected = mainRow;
  const client = {
    connected: true,
    decision: undefined,
    profile: { id: 'demo', manager: 'demo' },
    get selected() { return selected; },
    sessions: roster.sessions,
    conversations: roster.conversations,
    scope: () => 'demo-scope',
    connectionGeneration: () => 1,
    target: () => selected.id,
    canCompose: () => true,
    operationBlocked: () => false,
    repo: () => wrappedRepo,
    refresh: async () => {
      const next = repo.roster();
      client.sessions = next.sessions;
      client.conversations = next.conversations;
      selected = next.conversations.concat(next.sessions).find((r) => r.id === selected.id);
    }
  };

  const modes = new SessionComposerModes();
  await modes.load(client, false, false);
  assert.equal(modes.visible(client), true);
  assert.equal(modes.currentServiceTier(client), 'default');
  assert.equal(await modes.change(client, 'service_tier', 'priority', () => true), true);
  assert.deepEqual(sentBodies[0], {
    path: '/api/v1/sessions/demo-mac/demo-main/modes',
    body: { service_tier: 'priority' }
  });
  assert.equal(modes.currentServiceTier(client), 'priority');

  // Also test demo-agent-changelog (working state still allows Speed change)
  selected = changelogRow;
  await modes.load(client, false, false);
  assert.equal(await modes.change(client, 'service_tier', 'priority', () => true), true);
  assert.deepEqual(sentBodies[1], {
    path: '/api/v1/sessions/demo-mac/demo-agent-changelog/modes',
    body: { service_tier: 'priority' }
  });

  // Combined payload with service_tier + effort must be rejected by DemoRepository
  await assert.rejects(
    repo.call('/api/v1/sessions/demo-mac/demo-main/modes', 'POST', { service_tier: 'default', effort: 'high' }),
    { code: 'demo_invalid_input' }
  );
});

test('FilePermissions formats rwx/octal/access, toggles matrix bits, and exercises Demo stat & chmod', async () => {
  assert.equal(symbolicPermissions(0o644), 'rw-r--r--');
  assert.equal(symbolicPermissions(0o755), 'rwxr-xr-x');
  assert.equal(symbolicPermissions(0o4755), 'rwsr-xr-x');
  assert.equal(symbolicPermissions(0o1777), 'rwxrwxrwt');
  assert.equal(symbolicPermissions(0o2640), 'rw-r-S---');
  assert.equal(octalPermissions(0o644), '644');
  assert.equal(octalPermissions(0o4755), '4755');
  assert.equal(permissionAccessKey(7), 'file_perm_access_7');
  assert.equal(permissionAccessKey(0), 'file_perm_access_0');

  const matrix = permissionMatrix(0o750);
  assert.equal(matrix[0].id, 'owner');
  assert.equal(matrix[0].read && matrix[0].write && matrix[0].run, true);
  assert.equal(matrix[1].id, 'group');
  assert.equal(matrix[1].read && !matrix[1].write && matrix[1].run, true);
  assert.equal(matrix[2].id, 'others');
  assert.equal(!matrix[2].read && !matrix[2].write && !matrix[2].run, true);

  // Toggle others-read (row 2, col 0) on 0o750 -> 0o754
  const nextMode = togglePermissionMatrixBit(0o750, 2, 0, true);
  assert.equal(nextMode, 0o754);
  assert.equal(symbolicPermissions(nextMode), 'rwxr-xr--');

  const labels = {
    owner: 'Owner',
    group: 'Group',
    others: 'Everyone else',
    access: (bits) => ['No Access', 'Run Only', 'Write Only', 'Write & Run', 'Read Only', 'Read & Run', 'Read & Write', 'Read, Write & Run'][bits & 7]
  };
  assert.equal(permissionSummaryWords(0o644, labels), 'Owner: Read & Write · Everyone else: Read Only');
  assert.equal(permissionSummaryWords(0o750, labels), 'Owner: Read, Write & Run · Group: Read & Run · Everyone else: No Access');
  assert.equal(modeChangeSummaryWords(0o750, 0o754, labels), 'Everyone else: No Access → Read Only');

  assert.equal(formatDetailedFileSize(512), '512 bytes');
  assert.equal(formatDetailedFileSize(1840), '1.8 KB (1,840 bytes)');
  assert.equal(tildeFilePath('/Users/me/code', '/Users/me'), '~/code');
  assert.equal(isWritableFileFolder('/Users/me/code', '/Users/me'), true);
  assert.equal(isWritableFileFolder('/Users/me/.persona/x', '/Users/me'), false);
  assert.equal(isWritableFileFolder('/Users/me/Library', '/Users/me'), false);

  const parsed = parseFileInfoResponse({
    stats: [{ path: '/demo/ReleaseDesk/src/release.ts', kind: 'file', size: 1420, mode: 0o750, owner: 'demo', group: 'staff', mtime: '2026-11-27T08:50:00Z' }]
  });
  assert.equal(parsed.mode, 0o750);
  assert.equal(parsed.detailed, true);

  // Demo stat + chmod roundtrip
  const repo = new DemoRepository();
  const initialStat = parseFileInfoResponse(await repo.call('/api/v1/machines/demo-mac/stat?path=%2Fdemo%2FReleaseDesk%2Fsrc%2Frelease.ts&detail=1'));
  assert.equal(initialStat.mode, 0o750);
  const chmodResp = await repo.call('/api/v1/machines/demo-mac/files/chmod', 'POST', {
    path: '/demo/ReleaseDesk/src/release.ts',
    cwd: '/demo/ReleaseDesk',
    mode: 0o644
  });
  assert.equal(chmodResp.mode, 0o644);
  const updatedStat = parseFileInfoResponse(await repo.call('/api/v1/machines/demo-mac/stat?path=%2Fdemo%2FReleaseDesk%2Fsrc%2Frelease.ts&detail=1'));
  assert.equal(updatedStat.mode, 0o644);
});

test('ChatExportCard builds truncated share card model and ChatExportSheet wires PNG snapshot & ShareKit cleanly', () => {
  const longText = 'A'.repeat(CHAT_EXPORT_DEFAULT_LIMIT + 150);
  const card = buildChatExportCard(
    [
      { id: '1', role: 'user', text: 'Summarize the release checks.', at: Date.UTC(2026, 10, 27, 8, 30) },
      { id: '2', role: 'work', text: 'Internal work step', at: Date.UTC(2026, 10, 27, 8, 31) },
      { id: '3', role: 'assistant', text: longText, at: Date.UTC(2026, 10, 27, 8, 32) }
    ],
    {
      title: 'Release Audit',
      machineName: 'My Mac',
      modelName: 'gpt-5.3-codex',
      userSpeaker: 'Me',
      assistantSpeaker: 'Persona',
      includeTimestamps: true
    }
  );

  assert.equal(card.title, 'Release Audit');
  assert.equal(card.badgeText, 'My Mac · gpt-5.3-codex');
  assert.equal(card.messages.length, 2);
  assert.equal(card.messages[0].speaker, 'Me');
  assert.equal(card.messages[1].speaker, 'Persona');
  assert.equal(card.messages[1].truncated, true);
  assert.equal(card.truncatedCount, 1);
  assert.ok(card.messages[1].text.includes('150 characters truncated'));
  assert.equal(card.subtitle, '2026-11-27 · Persona');

  // Omit assistantSpeaker from subtitle when it duplicates the card title
  const sameTitleCard = buildChatExportCard(
    [{ id: '1', role: 'assistant', text: 'Hello', at: Date.UTC(2026, 10, 27, 8, 30) }],
    { title: 'Persona', assistantSpeaker: 'Persona', includeTimestamps: true }
  );
  assert.equal(sameTitleCard.subtitle, '2026-11-27');

  const noDateSameTitle = buildChatExportCard(
    [{ id: '1', role: 'assistant', text: 'Hello' }],
    { title: 'Persona', assistantSpeaker: 'Persona' }
  );
  assert.equal(noDateSameTitle.subtitle, '');

  // Verify maxMessages cap
  const many = Array.from({ length: CHAT_EXPORT_CARD_MAX_MESSAGES + 5 }, (_, idx) => ({
    id: String(idx),
    role: idx % 2 === 0 ? 'user' : 'assistant',
    text: `Msg ${idx}`
  }));
  const capped = buildChatExportCard(many, { title: 'Long chat' });
  assert.equal(capped.messages.length, CHAT_EXPORT_CARD_MAX_MESSAGES);
  assert.equal(capped.omittedMessagesCount, 5);

  const sheetSrc = readFileSync(new URL('../entry/src/main/ets/components/ChatExportSheet.ets', import.meta.url), 'utf8');
  assert.match(sheetSrc, /'export\.mode\.markdown'/);
  assert.match(sheetSrc, /'export\.mode\.card'/);
  assert.match(sheetSrc, /id\('chat\.export\.card\.canvas'\)/);
  assert.match(sheetSrc, /getComponentSnapshot\(\)\.get\('chat\.export\.card\.canvas'\)/);
  assert.match(sheetSrc, /image\.createImagePacker\(\)/);
  assert.match(sheetSrc, /packToData\(pixelMap,\s*\{\s*format:\s*'image\/png'/);
  assert.match(sheetSrc, /pixelMap\?\.release\(\)/);
  assert.match(sheetSrc, /UniformDataType\.PNG/);
  assert.match(sheetSrc, /ShareController/);
});

test('InboxWorkspace connector thread resets busy flags on disconnect/reconnect and rejects stale (connector, thread) / sequence responses', async () => {
  const repo = new DemoRepository();
  const ws = createInboxWorkspace();
  let generation = 1;
  let scope = 'demo-scope';
  const gates = [];
  let holdNextCall = false;
  const calls = [];
  const wrappedRepo = {
    async call(path, method = 'GET', body = {}) {
      calls.push({ path, method, body });
      if (holdNextCall && path.includes('/connectors/')) {
        holdNextCall = false;
        await new Promise((resolve) => { gates.push(resolve); });
      }
      return repo.call(path, method, body);
    }
  };
  const client = {
    connected: true,
    demo: true,
    features: ['messaging'],
    profile: { id: 'demo-hub', manager: 'demo' },
    connectionGeneration: () => generation,
    scope: () => scope,
    owns: (g, s) => g === generation && s === scope,
    repo: () => wrappedRepo,
    loadView: async () => '',
    saveView: async () => {}
  };

  const rows = await repo.inbox();
  const gh = rows.find((r) => r.id === 'demo-inbox-github');
  assert.ok(gh);

  await ws.open(client, gh);

  // 1. Concurrent duplicate loadConnectorThread calls for the same (connector, thread) coalesce into one request.
  holdNextCall = true;
  const p1 = ws.loadConnectorThread();
  assert.equal(ws.connectorThreadLoading, true);
  const p2 = ws.loadConnectorThread();
  assert.equal(calls.filter((c) => c.path.includes('/connectors/')).length, 1);
  gates.shift()?.();
  await Promise.all([p1, p2]);
  assert.equal(ws.connectorThreadLoading, false);
  assert.equal(ws.connectorThreadMessages.length, 3);

  // 2. Disconnect mid-load resets busy flags and outdated response cannot clobber newer reconnect request.
  holdNextCall = true;
  const stalledLoad = ws.loadOlderConnectorThread();
  assert.equal(ws.connectorThreadLoadingOlder, true);
  ws.onDisconnected();
  assert.equal(ws.connectorThreadLoading, false);
  assert.equal(ws.connectorThreadLoadingOlder, false);
  assert.equal(ws.connectorThreadSending, false);
  client.connected = true;
  generation = 2;
  await ws.reconnect();
  holdNextCall = true;
  const newerLoad = ws.loadOlderConnectorThread();
  assert.equal(ws.connectorThreadLoadingOlder, true);
  // Release older stalled request first: must not clear newer request's busy flag or overwrite messages.
  gates.shift()?.();
  assert.equal(await stalledLoad, false);
  assert.equal(ws.connectorThreadLoadingOlder, true);
  gates.shift()?.();
  assert.equal(await newerLoad, true);
  assert.equal(ws.connectorThreadLoadingOlder, false);

  // 3. Stale (connector, thread) rejection: changing detail.connector.thread mid-flight drops stale response.
  const beforeMsgs = ws.connectorThreadMessages.map((m) => m.id);
  holdNextCall = true;
  const crossThreadLoad = ws.loadConnectorThread();
  const detailCopy = Object.assign({}, ws.detail);
  detailCopy['connector'] = { thread: 'other/repo#999' };
  ws.detail = detailCopy;
  gates.shift()?.();
  await crossThreadLoad;
  assert.deepEqual(ws.connectorThreadMessages.map((m) => m.id), beforeMsgs);
  assert.equal(ws.connectorThreadLoading, false);
});

test('ClientModel.refreshDemo syncs selected conversation service_tier', async () => {
  const model = createClient();
  model.useDemo();
  const mainRow = model.conversations.find((r) => r.id === 'demo-main');
  assert.ok(mainRow, 'demo-main conversation must exist');
  model.selected = mainRow;
  assert.equal(currentServiceTier(model.selected.data()), 'default');

  await model.repo().call('/api/v1/sessions/demo-mac/demo-main/modes', 'POST', { service_tier: 'priority' });
  model.refreshDemo();
  assert.equal(model.selected.kind, 'conversation');
  assert.equal(model.selected.id, 'demo-main');
  assert.equal(currentServiceTier(model.selected.data()), 'priority');
});
