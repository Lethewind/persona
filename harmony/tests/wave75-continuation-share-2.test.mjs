import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function parseJson5(raw) {
  const noComments = raw
    .replace(/\/\*[\s\S]*?\*\//g, '')
    .replace(/^\s*\/\/.*$/gm, '')
    .replace(/,(\s*[}\]])/g, '$1');
  return JSON.parse(noComments);
}

const continuation = await import('../entry/src/main/ets/core/ContinuationState.ts');
const sharePayload = await import('../entry/src/main/ets/core/HarmonySharePayload.ts');
const shareFlow = await import('../entry/src/main/ets/core/ShareExtensionFlow.ts');
const bootstrapHook = registerHooks({
  load(url, context, next) {
    if (url.endsWith('/ClientBootstrap.ets')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
      };
    }
    return next(url, context);
  }
});
const bootstrap = await import('../entry/src/main/ets/models/ClientBootstrap.ets');
bootstrapHook.deregister();

test('1. ContinuationState v2 enforces strict identities, integer versions, v1 compat, and multi-form credential redaction', () => {
  assert.equal(continuation.CONTINUATION_STATE_VERSION, 2);
  assert.equal(continuation.CONTINUATION_MAX_SECTION, 13);

  const encoded = continuation.encodeContinuationState({
    section: 13,
    routeKind: 'swarm',
    machineId: 'mac-studio',
    sessionId: 'sess-42',
    draftPreview: 'Check Swarm rollout status (85% done)',
    workbenchTab: 0,
    inspectorOpen: true,
    demoMode: false,
    profileScope: 'hub-prod',
    managerId: 'mgr-work'
  });
  const decoded = continuation.decodeContinuationState(encoded);
  assert.ok(decoded);
  assert.equal(decoded.version, 2);
  assert.equal(decoded.section, 13);
  assert.equal(decoded.routeKind, 'swarm');
  assert.equal(decoded.workbenchTab, 0);
  assert.equal(decoded.inspectorOpen, true);
  assert.equal(decoded.profileScope, 'hub-prod');
  assert.equal(decoded.managerId, 'mgr-work');
  assert.equal('focusId' in decoded, false);
  assert.equal(decoded.draftPreview, 'Check Swarm rollout status (85% done)');

  for (const kind of ['overview', 'resources', 'meetings', 'swarm']) {
    const k = continuation.decodeContinuationState(continuation.encodeContinuationState({
      routeKind: kind,
      profileScope: 'hub-prod'
    }));
    assert.equal(k?.routeKind, kind);
  }

  // Backward compatibility: v1 payload decodes cleanly with empty managerId & inspectorOpen:false
  const v1 = continuation.decodeContinuationState(JSON.stringify({
    version: 1,
    section: 10,
    routeKind: 'recordings',
    machineId: '',
    sessionId: '',
    draftPreview: '',
    workbenchTab: 1,
    demoMode: false,
    profileScope: 'hub-legacy'
  }));
  assert.ok(v1);
  assert.equal(v1.version, 1);
  assert.equal(v1.section, 10);
  assert.equal(v1.managerId, '');
  assert.equal(v1.inspectorOpen, false);

  // Strict integer version rejection
  for (const badVer of [0, 3, 1.5, 2.5, Number.POSITIVE_INFINITY, Number.NaN, '2']) {
    assert.equal(continuation.decodeContinuationState({ version: badVer, section: 1, profileScope: 'hub-prod' }), undefined);
  }
  assert.equal(continuation.decodeContinuationState('[]'), undefined);
  assert.equal(continuation.decodeContinuationState('null'), undefined);
  assert.equal(continuation.decodeContinuationState('{invalid'), undefined);

  // Fail-closed identities: invalid/overlong/untrimmed values MUST fail closed instead of colliding or becoming wildcard
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: 'hub-prod', managerId: 'm'.repeat(81) }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: 'hub-prod', managerId: ' mgr-1 ' }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: ' hub-prod', managerId: 'mgr-1' }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: 'https://evil.example', draftPreview: 'hi' }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: '', managerId: 'mgr-orphan' }), '');
  assert.equal(continuation.encodeContinuationState({ section: 0, routeKind: 'session', profileScope: '', draftPreview: 'private draft' }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: 'hub-prod', machineId: 'm'.repeat(129) }), '');
  assert.equal(continuation.encodeContinuationState({ section: 1, profileScope: 'hub-prod', sessionId: 's\u00001' }), '');

  // Demo mode forces profileScope='demo' and managerId=''
  const demo = continuation.decodeContinuationState(continuation.encodeContinuationState({
    section: 1,
    demoMode: true,
    profileScope: 'hub-real',
    managerId: 'mgr-real'
  }));
  assert.equal(demo?.profileScope, 'demo');
  assert.equal(demo?.managerId, '');

  // Credential redaction: raw, NUL/CR/LF/tab split, invisible Unicode, percent-encoded, double-encoded, and post-truncation
  const secrets = [
    'Bearer super_secret_token_999',
    'B\u0000earer super_secret_token_999',
    'B\u0000earer\tabcdefgh12345678',
    'Bea\trer\tabcdefgh12345678',
    'Bea\r\nrer secret_token_12345',
    'B\u0000ea\trer\nsecret_token_12345',
    'Bea%09rer%20secret_token_12345',
    'Auth\torization: Ba\tsic dXNlcjpwYXNz',
    '-----BE\tGIN RSA PRI\nVATE KEY-----',
    'B\u0000earer\vabcdefgh12345678',
    'Bea\frer\fabcdefgh12345678',
    'Bearer\ufeffabcdefgh12345678',
    'Be\ufeffarer\tabcdefgh12345678',
    'Be\ufeffarer\ufeffabcdefgh12345678',
    'Auth\ufefforization:\ufeffBa\ufeffsic\ufeffdXNlcjpwYXNz',
    'Be%EF%BB%BFarer%EF%BB%BFabcdefgh12345678',
    '-----BE\vGIN RSA\fPRI\nVATE\tKEY-----',
    'Bea\r\nrer super_secret_token_999',
    'Bea\trer super_secret_token_999',
    'Be\u200barer super_secret_token_999',
    'pass\ufeffword=hunter2',
    'password%3Dsecret123',
    'password%253Dsecret123',
    'Bearer%20super_secret_token_999',
    'B%00earer%20super_secret_token_999',
    'https%3A%2F%2Fuser%3Apass%40hub.internal%2Fapi',
    'Authorization: Basic dXNlcjpwYXNz',
    'sk-1234567890abcdef',
    'ghp_1234567890abcdef',
    'github_pat_1234567890abcdef',
    'x-api-key: "my secret key"',
    'https://meet.example.com/room?pwd=hidden',
    '-----BEGIN RSA PRIVATE KEY-----',
    'x'.repeat(1998) + ' sk-boundary-secret-999',
    'x'.repeat(2050) + ' sk-trailing-secret-999'
  ];
  for (const s of secrets) {
    assert.equal(continuation.containsSensitiveContinuationText(s), true, `should detect secret: ${s.slice(0, 40)}`);
    const res = continuation.decodeContinuationState(continuation.encodeContinuationState({
      section: 1,
      profileScope: 'hub-prod',
      managerId: 'mgr-work',
      draftPreview: s
    }));
    assert.ok(res);
    assert.equal(res.draftPreview, '', `draftPreview must drop secret: ${s.slice(0, 40)}`);
    assert.equal(continuation.encodeContinuationState({
      section: 1,
      profileScope: 'hub-prod',
      managerId: 'mgr-work',
      machineId: s
    }), '', `machineId must reject secret: ${s.slice(0, 40)}`);
  }
});

test('2. Real ClientBootstrap ownership predicates enforce exact manager and known mainId', () => {
  const contDraft = new bootstrap.PendingContinuationDraft('hub-a', 'm1', 's1', 'draft', 'mgr-1');
  assert.equal(bootstrap.matchesPendingContinuationDraft(contDraft, 'hub-a', 'mgr-1', 'm1', 's1'), true);
  assert.equal(bootstrap.matchesPendingContinuationDraft(contDraft, 'hub-a', 'mgr-2', 'm1', 's1'), false);
  assert.equal(bootstrap.matchesPendingContinuationDraft(contDraft, 'hub-b', 'mgr-1', 'm1', 's1'), false);

  // Empty managerId is NEVER a wildcard for a non-empty currentManager
  const emptyMgrDraft = new bootstrap.PendingContinuationDraft('hub-a', 'm1', 's1', 'draft', '');
  assert.equal(bootstrap.matchesPendingContinuationDraft(emptyMgrDraft, 'hub-a', 'mgr-1', 'm1', 's1'), false);
  assert.equal(bootstrap.matchesPendingContinuationDraft(emptyMgrDraft, 'hub-a', '', 'm1', 's1'), true);

  // Main-chat share draft MUST stay pending before mainId is hydrated
  const mainShare = new bootstrap.PendingContinuationDraft('hub-a', '', '', 'hello', 'mgr-1');
  assert.equal(bootstrap.matchesPendingShareDraft(mainShare, 'hub-a', 'mgr-1', 'conversation', 'm1', 'any-chat', 'any-chat', ''), false);
  assert.equal(bootstrap.matchesPendingShareDraft(mainShare, 'hub-a', 'mgr-1', 'conversation', 'm1', 'other-chat', 'other-chat', 'main-1'), false);
  assert.equal(bootstrap.matchesPendingShareDraft(mainShare, 'hub-a', 'mgr-1', 'conversation', 'm1', 'main-1', 'main-1', 'main-1'), true);
  assert.equal(bootstrap.matchesPendingShareDraft(mainShare, 'hub-a', 'mgr-2', 'conversation', 'm1', 'main-1', 'main-1', 'main-1'), false);
});

test('3. Runtime EntryAbility.onContinue and IndexRouteHelpers enforce isolation, unmatched-session guard, inspector visibility, and autoSend=false', async () => {
  const mockClient = {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    section: 12,
    selected: { kind: '', machine: '', session: '', id: '' },
    draft: 'Continue checking overview',
    continuationWorkbenchTab: 0,
    continuationInspectorOpen: true
  };
  globalThis.__w75Client = mockClient;
  const hooks = registerHooks({
    resolve(specifier, context, next) {
      if (context.parentURL?.endsWith('/EntryAbility.ets')) {
        if (specifier === '../core/ContinuationState' || specifier === '../core/WireCompatibility' ||
          specifier === '../core/XiaoYiRoutes' || specifier === '../core/NativeShortcuts' ||
          specifier === '../core/HomeShortcuts' || specifier === '../core/ShareExtensionFlow' ||
          specifier === '../core/MeetingGuard' || specifier === '../core/PushNotificationPolicy') {
          return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        }
        if (specifier === '../models/Wire') return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
        return { url: 'w75-ea:' + specifier, shortCircuit: true };
      }
      if (context.parentURL?.endsWith('/IndexRouteHelpers.ets')) {
        if (specifier === '../core/ContinuationState' || specifier === '../core/ShareExtensionFlow' ||
          specifier === '../core/XiaoYiRoutes') {
          return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        }
        return { url: 'w75-rh:' + specifier, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url.startsWith('w75-ea:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const phoneTextSize={attach(){},refresh(){},detach(){}};
            export const phonePasswordLogin={receive(){return false;}};
            export const AbilityConstant={OnContinueResult:{AGREE:0,REJECT:1},LaunchReason:{CONTINUATION:4},MemoryLevel:{}};
            export const ConfigurationConstant={ColorMode:{}};
            export const Want={}; export const common={}; export const appMemoryOptimizer={};
            export const rpc={}; export class UIAbility { context={}; callee={on(){},off(){}}; }
            export const window={}; export const Strings={bind(){},refresh(){}}; export const tr=(k)=>k;
            export const parseDebugMockHubLaunch=()=>undefined;
            export const client=globalThis.__w75Client;
            export const ClientModel={registerForgetHook(){},registerStatusHook(){},registerMemoryTrimHook(){},registerModelSyncHook(){}};
            export const TranscriptModel={}; export const DeviceFeatures={}; export const deviceFeatures={isRequestingVoicePermission:()=>false};
            export const shouldSuspendBackgroundTransportAfterVoicePermission=(visible,pending,voice,urgent)=>!visible&&!pending&&!voice&&!urgent;
            export const UrgentCallCenter={}; export const urgentCallCenter={}; export const nativeVoipCall={};
            export const XiaoYiRuntimeContext={}; export const IntentSuggestionsService={}; export const ShareReceiver={};
            export const nativeNotifications={}; export const NOTIFICATION_ACTION='persona.notification.OPEN';
            export const nativeLiveView={}; export const LIVE_VIEW_ACTION='persona.liveview.OPEN'; export const LIVE_VIEW_BACKGROUND_GRACE_MS=15000;
            export const parseLiveViewOpenRoute=()=>({kind:'none'});
            export const AgentViewCore={}; export const nativeAgentViews=(x)=>x; export const clearAgentListSortCaches=()=>{};
            export const clearNativeCoreCaches=()=>{}; export const registerNativeCoreContinuity=()=>{}; export const registerNativeCoreProjections=()=>{};
            export const registerNativeScreenVideoDecoder=()=>{}; export const nativeMemoryOptimizer={};
            export const KnowledgeRecording={}; export const activeRecordingsStore={}; export const toastCenter={};
            export const NativeRecording={}; export const HttpFailure=Error; export const HubTransport={};
            export const packTranscriptSnapshot=async()=>'{}'; export const nativeNetResilience={}; export const nativeBackgroundContinuity={};
            export const harmonyNetworkTelemetry={onBackground(){},onForeground(){}};
            export const nativePushKit={}; export const deviceLook={}; export const NativeDictation={}; export const nativeEnvironment={};
            export const nativeHomeShortcuts={}; export const clearHomeShortcutsOnForget=async()=>{};
            export const readCachedRecentChatShortcutsSync=()=>[]; export const syncHomeShortcutsFromModel=()=>{};
            export const nativeHandPreference={}; export const nativeReadAloud={}; export const nativeHarmonyShare={};
            export const drainPendingWidgetTodoToggles=async()=>0; export const prunePendingWidgetTogglesForHub=async()=>{};
            export const refreshWidgetFromModelNow=async()=>{}; export const cancelWorkSchedulerOnForget=async()=>{};
            export const nativeWorkScheduler={}; export const clipboardOfferWatcher={}; export const documentScanBridge={};
            export const nativeDesktopStatusBar={}; export const nativeFloatWindow={};
            export const claimPendingShareHandoff=async()=>undefined; export const purgeShareHandoffsForHub=async()=>{};
            export const nativeMeetingServices={};
          `
        };
      }
      if (url.startsWith('w75-rh:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const KeyCode={}; export const common={}; export const photoAccessHelper={}; export const util={};
            export const detectBarcode={}; export const scanBarcode={}; export const scanCore={};
            export const UIContext={}; export const BusinessError=Error;
            export const isPairingAddress=()=>false; export const Pairing={}; export const PairingTarget={}; export const PairingSsh=class{};
            export const phonePasswordLogin={}; export const ProjectCatalog=class{}; export const ProjectWorktree=class{};
            export const AgentReconnectRetryCoordinator=class{}; export const AgentStartBlocker={};
            export const resolveDefaultAgentFolder=()=>''; export const ClientModel={};
            export const NavigationContext={}; export const ResourceRow=class{};
            export const Wire={text:(o,k)=>o?.[k]||'',parse:(s)=>JSON.parse(s||'{}'),payload:(ks,vs)=>Object.fromEntries(ks.map((k,i)=>[k,vs[i]]))};
            export const deviceFeatures={canStartVoice:()=>true}; export const urgentCallCenter={};
            export const nativeVoipCall={}; export const toastCenter={}; export const Haptics={};
            export const tr=(k)=>k; export const trError=(k)=>k;
          `
        };
      }
      if (url.endsWith('.ets') || url.endsWith('.ts')) {
        const raw = readFileSync(new URL(url), 'utf8')
          .replace(/^@ObservedV2\s*$/gm, '')
          .replace(/^(\s*)@Trace\s+/gm, '$1');
        return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
      }
      return next(url, context);
    }
  });

  try {
    const { default: EntryAbility } = await import('../entry/src/main/ets/entryability/EntryAbility.ets');
    const { dispatchPendingContinuation, runIndexApplyShareHandoff } = await import('../entry/src/main/ets/pages/IndexRouteHelpers.ets');

    const ability = new EntryAbility();
    const outParam = {};
    assert.equal(ability.onContinue(outParam), 0);
    const cont = continuation.decodeContinuationState(outParam.personaContinuation);
    assert.equal(cont?.version, 2);
    assert.equal(cont?.section, 12);
    assert.equal(cont?.routeKind, 'overview');
    assert.equal(cont?.profileScope, 'hub-a');
    assert.equal(cont?.managerId, 'mgr-1');
    assert.equal(cont?.inspectorOpen, true);

    // Connected real client WITHOUT profileId must REJECT
    mockClient.profile = { id: '', manager: '' };
    assert.equal(ability.onContinue({}), 1);
    mockClient.profile = { id: 'hub-a', manager: 'mgr-1' };

    const makeHost = (overrides = {}) => {
      const events = [];
      const model = {
        ready: true,
        demo: false,
        connected: true,
        profile: { id: 'hub-a', manager: 'mgr-1' },
        managers: [{ id: 'mgr-1' }],
        scope: () => 'hub-a::mgr-1',
        connectionGeneration: () => 1,
        owns: () => true,
        section: 0,
        mainId: 'main-1',
        mainMachineId: 'm-main',
        selected: { machine: '', session: '', id: '' },
        draft: '',
        draftLoading: false,
        sessions: [],
        conversations: [],
        pendingContinuation: '',
        inboxPageVisible: () => true,
        todosPageVisible: () => false,
        knowledgePageVisible: () => true,
        clearPendingContinuationDraft: () => events.push('clearDraft'),
        setPendingContinuationDraft: (sc, m, s, d, mgr) => events.push({ op: 'setDraft', sc, m, s, d, mgr }),
        setPendingShareDraft: (sc, m, s, d, mgr) => events.push({ op: 'setShareDraft', sc, m, s, d, mgr }),
        consumePendingShareDraftNow: () => { events.push('consumeShareNow'); return true; },
        prepareShareHandoffTarget: async () => true,
        updateDraft: (d) => events.push({ op: 'updateDraft', d }),
        ...overrides
      };
      return {
        events,
        host: {
          model,
          currentModel: () => model,
          navigationRestoredScope: model.scope(),
          supportsFoldInspector: true,
          closeOverlays: () => events.push('closeOverlays'),
          closeDrawerOverlays: () => events.push('closeDrawerOverlays'),
          openPickedChat: (r) => events.push({ op: 'openChat', id: r.id }),
          openSpace: (sp) => events.push({ op: 'openSpace', sp }),
          changeSection: (sec) => events.push({ op: 'changeSection', sec }),
          openRow: () => {},
          clearStackAndSave: () => {},
          pushChat: () => {},
          switchFoldWorkbenchTab: (tab) => events.push({ op: 'switchTab', tab }),
          setFoldInspectorOpen: (open) => events.push({ op: 'setInspectorOpen', open }),
          setFoldWorkbenchTab: (tab) => events.push({ op: 'setInspectorTab', tab })
        }
      };
    };

    // 3a. Cross-manager rejection (v2)
    const crossMgr = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 12,
        routeKind: 'overview',
        profileScope: 'hub-a',
        managerId: 'mgr-other'
      })
    });
    dispatchPendingContinuation(crossMgr.host);
    assert.deepEqual(crossMgr.events, ['clearDraft']);

    // 3b. Legacy v1 without managerId fails closed on multi-manager Hub
    const v1MultiMgr = makeHost({
      managers: [{ id: 'mgr-1' }, { id: 'mgr-2' }],
      pendingContinuation: JSON.stringify({
        version: 1,
        section: 1,
        routeKind: 'session',
        profileScope: 'hub-a'
      })
    });
    dispatchPendingContinuation(v1MultiMgr.host);
    assert.deepEqual(v1MultiMgr.events, ['clearDraft']);

    // 3c. Unmatched explicitly targeted session on section 0 NEVER stages draft into main chat
    const unmatchedSession = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 0,
        routeKind: 'session',
        machineId: 'm-gone',
        sessionId: 's-gone',
        draftPreview: 'Private session draft',
        profileScope: 'hub-a',
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(unmatchedSession.host);
    assert.deepEqual(unmatchedSession.events, [
      'closeOverlays',
      'clearDraft',
      { op: 'openSpace', sp: 'agents' },
      { op: 'setInspectorTab', tab: 0 },
      { op: 'setInspectorOpen', open: false }
    ]);

    // 3d. Closed inspector with non-zero saved tab restores tab 2 AND explicitly closes inspector
    const closedInsp = makeHost({
      pendingContinuation: continuation.encodeContinuationState({
        section: 12,
        routeKind: 'overview',
        workbenchTab: 2,
        inspectorOpen: false,
        profileScope: 'hub-a',
        managerId: 'mgr-1'
      })
    });
    dispatchPendingContinuation(closedInsp.host);
    assert.deepEqual(closedInsp.events, [
      'closeOverlays',
      { op: 'openSpace', sp: 'overview' },
      { op: 'setInspectorTab', tab: 2 },
      { op: 'setInspectorOpen', open: false }
    ]);

    // 3e. runIndexApplyShareHandoff rejects autoSend:true and owner replacement during async prepare
    const released = [];
    const claim = envelope => ({ envelope, until: envelope.expiresAtMs, release: async () => released.push(envelope.token) });
    const autoSendHandoff = makeHost();
    await runIndexApplyShareHandoff(autoSendHandoff.host, claim({
      version: 1, token: 't-auto', createdAtMs: 1, expiresAtMs: 9999999999999,
      mode: 'send', autoSend: true, targetProfileId: 'hub-a', targetManagerId: 'mgr-1',
      targetMachineId: '', targetSessionId: '', title: '', text: 'hello', url: '',
      mediaUris: [], ocrText: '', draftText: 'hello', todoTitle: '', todoDueDate: '',
      todoDueAt: '', todoLocation: '', urls: [], emails: []
    }));
    assert.deepEqual(autoSendHandoff.events, []);

    const swappedEvents = [];
    const ownerA = {
      profile: { id: 'hub-a', manager: 'mgr-1' },
      demo: false,
      connected: true,
      prepareShareHandoffTarget: async () => true
    };
    const ownerB = {
      profile: { id: 'hub-other', manager: 'mgr-9' },
      demo: false,
      connected: true,
      scope: () => 'hub-other::mgr-9',
      connectionGeneration: () => 2,
      setPendingShareDraft: () => swappedEvents.push('LEAK')
    };
    let reads = 0;
    await runIndexApplyShareHandoff({
      currentModel: () => (reads++ === 0 ? ownerA : ownerB),
      closeDrawerOverlays: () => swappedEvents.push('close'),
      openSpace: () => swappedEvents.push('openSpace'),
      changeSection: () => {},
      openRow: () => {},
      clearStackAndSave: () => {},
      pushChat: () => {}
    }, claim({
      version: 1, token: 't-swap', createdAtMs: 1, expiresAtMs: 9999999999999,
      mode: 'draft', autoSend: false, targetProfileId: 'hub-a', targetManagerId: 'mgr-1',
      targetMachineId: '', targetSessionId: '', title: '', text: 'hello', url: '',
      mediaUris: [], ocrText: '', draftText: 'hello', todoTitle: '', todoDueDate: '',
      todoDueAt: '', todoLocation: '', urls: [], emails: []
    }));
    assert.deepEqual(released, ['t-auto', 't-swap']);
    assert.deepEqual(swappedEvents, []);
  } finally {
    hooks.deregister();
    delete globalThis.__w75Client;
  }
});

test('4. HarmonyShare 2.0 validates decoded URLs, own-bundle file URIs, lifecycle generation, and fail-closed addRecord', async () => {
  // Multi-form credential scanning
  assert.equal(sharePayload.containsSensitiveShareData('ghp_1234567890abcdef'), true);
  assert.equal(sharePayload.containsSensitiveShareData('pass\u200bword=hunter2'), true);
  assert.equal(sharePayload.containsSensitiveShareData('Bea\r\nrer secret_value_123'), true);
  assert.equal(sharePayload.containsSensitiveShareData('B\u0000earer\tabcdefgh12345678'), true);
  assert.equal(sharePayload.sanitizeShareText('B\u0000earer\tabcdefgh12345678'), '');
  for (const mixed of [
    'Bea\trer\tabcdefgh12345678',
    'Bea\r\nrer secret_token_12345',
    'B\u0000ea\trer\nsecret_token_12345',
    'Bea%09rer%20secret_token_12345',
    'Auth\torization: Ba\tsic dXNlcjpwYXNz',
    '-----BE\tGIN RSA PRI\nVATE KEY-----',
    'B\u0000earer\vabcdefgh12345678',
    'Bea\frer\fabcdefgh12345678',
    'Bearer\ufeffabcdefgh12345678',
    'Be\ufeffarer\tabcdefgh12345678',
    'Be\ufeffarer\ufeffabcdefgh12345678',
    'Auth\ufefforization:\ufeffBa\ufeffsic\ufeffdXNlcjpwYXNz',
    'Be%EF%BB%BFarer%EF%BB%BFabcdefgh12345678',
    '-----BE\vGIN RSA\fPRI\nVATE\tKEY-----'
  ]) {
    assert.equal(sharePayload.containsSensitiveShareData(mixed), true, `should detect mixed ws: ${mixed}`);
    assert.equal(sharePayload.sanitizeShareText(mixed), '');
    assert.equal(sharePayload.sanitizeShareTitle(mixed, 'Fallback'), 'Fallback');
  }
  assert.equal(sharePayload.containsSensitiveShareData('Be a reroute helper\tfor\nlong text 85% complete'), false);
  assert.equal(sharePayload.containsSensitiveShareData('Bearer of good news today'), false);
  assert.equal(sharePayload.containsSensitiveShareData('-----BEGINPRIVATE KEY-----'), false);
  assert.equal(continuation.containsSensitiveContinuationText('Be a reroute helper\tfor\nlong text 85% complete'), false);
  assert.equal(continuation.containsSensitiveContinuationText('Bearer of good news today'), false);
  assert.equal(continuation.containsSensitiveContinuationText('-----BEGINPRIVATE KEY-----'), false);
  assert.equal(sharePayload.containsSensitiveShareData('password%3Dsecret123'), true);
  assert.equal(sharePayload.containsSensitiveShareData('a'.repeat(4200) + ' password=hunter2'), true);
  assert.equal(sharePayload.sanitizeShareText('Progress 85% complete'), 'Progress 85% complete');

  // Hardened URL validator: decoded @, encoded controls, scheme restriction, non-converging 5-layer encoding
  assert.equal(sharePayload.sanitizeShareUrl('https://user%40evil.example/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com/a%0d%0ab'), '');
  assert.equal(sharePayload.sanitizeShareUrl('persona://pair?host=example.com'), '');
  assert.equal(sharePayload.sanitizeShareUrl('persona://open?dest=agents'), 'persona://open?dest=agents');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com/%252525252561'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://zoom.us/j/123?pwd=hide'), '');
  // Strict TCP port & DNS label validation
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com:99999/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com:65536/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com:0/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://-evil.example/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://evil-.example/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://a.-b.example/path'), '');
  assert.equal(sharePayload.sanitizeShareUrl('https://sub-1.example.com:8443/ok'), 'https://sub-1.example.com:8443/ok');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com:1/ok'), 'https://example.com:1/ok');
  assert.equal(sharePayload.sanitizeShareUrl('https://example.com:65535/ok'), 'https://example.com:65535/ok');
  const lbl63 = 'a'.repeat(63);
  const lbl64 = 'a'.repeat(64);
  assert.equal(sharePayload.sanitizeShareUrl(`https://${lbl63}.example.com/ok`), `https://${lbl63}.example.com/ok`);
  assert.equal(sharePayload.sanitizeShareUrl(`https://${lbl64}.example.com/ok`), '');
  const host253 = `${'a'.repeat(63)}.${'b'.repeat(63)}.${'c'.repeat(63)}.${'d'.repeat(58)}.co`;
  assert.equal(host253.length, 253);
  assert.equal(sharePayload.sanitizeShareUrl(`https://${host253}/ok`), `https://${host253}/ok`);
  const host254 = `${'a'.repeat(63)}.${'b'.repeat(63)}.${'c'.repeat(63)}.${'d'.repeat(59)}.co`;
  assert.equal(host254.length, 254);
  assert.equal(sharePayload.sanitizeShareUrl(`https://${host254}/ok`), '');

  // Own-bundle-only file URI check (rejects foreign bundle & arbitrary content://)
  assert.equal(sharePayload.isSafeHarmonyShareFileUri('file://com.evil.other/data/storage/el2/base/a.png', 'com.example.persona'), false);
  assert.equal(sharePayload.isSafeHarmonyShareFileUri('file://com.example.persona/data/storage/el2/base/a.png', 'com.example.persona'), true);
  assert.equal(sharePayload.isSafeHarmonyShareFileUri('content://com.evil.provider/secret', 'com.example.persona'), false);

  // Structure-first single-pass canonicalization keeps distinct encoded delimiters & filenames apart
  assert.notEqual(
    sharePayload.canonicalHarmonyShareUriKey('file://media/Photo/1/foo%23a.png'),
    sharePayload.canonicalHarmonyShareUriKey('file://media/Photo/1/foo%23b.png')
  );
  assert.notEqual(
    sharePayload.canonicalHarmonyShareUriKey('file://media/Photo/1/report%231.png'),
    sharePayload.canonicalHarmonyShareUriKey('file://media/Photo/1/report%25231.png')
  );
  const distinctEncodedBundle = sharePayload.buildMultiRecordShareBundle(
    false,
    'Reports',
    '',
    '',
    [
      { uri: 'file://media/Photo/1/report%231.png', utd: 'general.png' },
      { uri: 'file://media/Photo/1/report%25231.png', utd: 'general.png' }
    ]
  );
  assert.equal(distinctEncodedBundle.records.length, 2);

  // Sensitive bundle title produces accurate droppedCount (text + url + files = 4)
  const blocked = sharePayload.buildMultiRecordShareBundle(
    false,
    'Title token=secret123',
    'body',
    'https://example.com',
    [{ uri: 'file://media/Photo/1/a.png', utd: 'general.png' }, { uri: 'file://media/Photo/2/b.png', utd: 'general.png' }]
  );
  assert.equal(blocked.blockedReason, 'sensitive');
  assert.equal(blocked.droppedCount, 4);

  // Runtime NativeHarmonyShare: suspend->resume, provider replacement, missing/throwing addRecord
  const events = [];
  let releaseFirst;
  globalThis.__w75ShareKit = {
    on(event, cap, cb) { events.push({ op: 'on', event, cb }); },
    off(event) { events.push({ op: 'off', event }); },
    SharableErrorCode: { NO_CONTENT_ERROR: 1 }
  };
  globalThis.__w75NoAddRecord = false;
  globalThis.__w75ThrowAddRecord = false;
  const prevCanIUse = globalThis.canIUse;
  globalThis.canIUse = (cap) => cap === 'SystemCapability.Collaboration.HarmonyShare' ||
    cap === 'SystemCapability.Collaboration.SystemShare';
  const shareHooks = registerHooks({
    resolve(specifier, context, next) {
      if (context.parentURL?.includes('/NativeHarmonyShare.ets')) {
        if (specifier === './ShareFileAccess') return { url: 'share-file-stub:local', shortCircuit: true };
        if (specifier === '../core/HarmonySharePayload') return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
        return { url: 'w75-hs:' + specifier, shortCircuit: true };
      }
      return next(specifier, context);
    },
    load(url, context, next) {
      if (url === 'share-file-stub:local') return { format: 'module', shortCircuit: true, source: 'export const validHandoffFiles = (uris, bundle, roots, outgoing) => outgoing && uris.length === 1;' };
      if (url === 'w75-hs:@kit.ShareKit') {
        return {
          format: 'module',
          shortCircuit: true,
          source: `
            export const harmonyShare = globalThis.__w75ShareKit;
            export const systemShare = {
              SharedData: class SharedData {
                constructor(r) {
                  this.records = [r];
                  if (!globalThis.__w75NoAddRecord) {
                    this.addRecord = (next) => {
                      if (globalThis.__w75ThrowAddRecord) throw new Error('ipc_limit');
                      this.records.push(next);
                    };
                  }
                }
                getRecords() { return this.records; }
              }
            };
          `
        };
      }
      if (url.startsWith('w75-hs:')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export const uniformTypeDescriptor = { UniformDataType: { PLAIN_TEXT: "general.plain-text", PNG: "general.png" } }; export const UIContext = {}; export const window = {};'
        };
      }
      if (url.includes('/NativeHarmonyShare.ets')) {
        return {
          format: 'module',
          shortCircuit: true,
          source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' })
        };
      }
      return next(url, context);
    }
  });
  try {
    const mod = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets?w75r2=' + Date.now());
    assert.equal(mod.buildTextSharedData('Secret sk-1234567890abcdef', 'Clean body'), undefined);

    const validBundle = sharePayload.buildMultiRecordShareBundle(
      false,
      'Release Pack',
      'Summary',
      'https://example.com/release',
      [{ uri: 'file://media/Photo/1/a.png', utd: 'general.png' }]
    );
    assert.equal(mod.buildMultiRecordSharedData(validBundle).getRecords().length, 3);
    globalThis.__w75NoAddRecord = true;
    assert.equal(mod.buildMultiRecordSharedData(validBundle), undefined);
    globalThis.__w75NoAddRecord = false;
    globalThis.__w75ThrowAddRecord = true;
    assert.equal(mod.buildMultiRecordSharedData(validBundle), undefined);
    globalThis.__w75ThrowAddRecord = false;

    // Suspend -> resume mid-flight invalidates stale share result via generation counter
    mod.nativeHarmonyShare.register('gen-1', 99, () => new Promise((r) => { releaseFirst = r; }));
    const onKnock = events.find((e) => e.op === 'on' && e.event === 'knockShare').cb;
    let sharedCount = 0;
    let rejectedCount = 0;
    onKnock({
      async share() { sharedCount++; },
      async clarifyNonShare() {},
      async reject() { rejectedCount++; }
    });
    mod.nativeHarmonyShare.suspend();
    mod.nativeHarmonyShare.resume();
    releaseFirst({ data: mod.buildTextSharedData('Late', 'Should not share after suspend/resume') });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(sharedCount, 0);
    assert.equal(rejectedCount, 1);

    // Replacing active provider on same window invalidates earlier pending result
    let releaseOld;
    mod.nativeHarmonyShare.register('gen-old', 99, () => new Promise((r) => { releaseOld = r; }));
    const knock2 = events.filter((e) => e.op === 'on' && e.event === 'knockShare').at(-1).cb;
    knock2({
      async share() { sharedCount++; },
      async clarifyNonShare() {},
      async reject() { rejectedCount++; }
    });
    mod.nativeHarmonyShare.register('gen-new', 99, async () => ({ data: mod.buildTextSharedData('New', 'Active') }));
    releaseOld({ data: mod.buildTextSharedData('Old', 'Stale') });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(sharedCount, 0);
    assert.equal(rejectedCount, 2);

    // Registering/unregistering Window B must NOT cancel Window A's in-flight share
    let releaseWinA;
    mod.nativeHarmonyShare.register('win-a', 101, () => new Promise((r) => { releaseWinA = r; }));
    const knockA = events.filter((e) => e.op === 'on' && e.event === 'knockShare').at(-1).cb;
    knockA({
      async share() { sharedCount++; },
      async clarifyNonShare() {},
      async reject() { rejectedCount++; }
    });
    mod.nativeHarmonyShare.register('win-b', 202, async () => ({ data: mod.buildTextSharedData('B', 'Other window') }));
    mod.nativeHarmonyShare.unregister('win-b');
    releaseWinA({ data: mod.buildTextSharedData('A', 'Window A still valid') });
    await new Promise((r) => setTimeout(r, 10));
    assert.equal(sharedCount, 1);
    assert.equal(rejectedCount, 2);
    mod.nativeHarmonyShare.unregisterAll();
  } finally {
    shareHooks.deregister();
    delete globalThis.__w75ShareKit;
    delete globalThis.__w75NoAddRecord;
    delete globalThis.__w75ThrowAddRecord;
    if (prevCanIUse === undefined) delete globalThis.canIUse;
    else globalThis.canIUse = prevCanIUse;
  }
});

test('5. ShareExtension 2.0 handles encoded delimiters, duplicate UTD upgrade, global scan budget, and JSON5 manifest', () => {
  // Encoded delimiters & report#1.png vs report%231.png keep distinct files separate
  const distinct = shareFlow.normalizeShareExtensionPayload([
    { uri: 'file://media/Photo/1/foo%23a.png', utd: 'general.png' },
    { uri: 'file://media/Photo/1/foo%23b.png', utd: 'general.png' },
    { uri: 'file://media/Photo/1/report%231.png', utd: 'general.png' },
    { uri: 'file://media/Photo/1/report%25231.png', utd: 'general.png' }
  ]);
  assert.equal(distinct.mediaUris.length, 4);

  // Duplicate with empty UTD first & valid general.png second upgrades metadata
  const upgraded = shareFlow.hydrateSharePayloadFromSerializedJson(JSON.stringify({
    title: 'Batch',
    text: '',
    url: '',
    mediaItems: [
      { uri: 'fd://19', fileName: 'photo.png', utd: '', isImage: false },
      { uri: 'fd://19', fileName: 'photo.png', utd: 'general.png', isImage: true }
    ],
    mediaUris: ['fd://19'],
    rejectedUris: ['javascript:alert(1)', 'https://safe.example.com/should-not-stick'],
    overflowMediaCount: 2
  }));
  assert.equal(upgraded.mediaItems.length, 1);
  assert.equal(upgraded.mediaItems[0].utd, 'general.png');
  assert.equal(upgraded.mediaItems[0].isImage, true);
  assert.equal(upgraded.mediaItems[0].fileName, 'photo.png');
  assert.ok(upgraded.rejectedUris.includes('javascript:alert(1)'));
  assert.equal(upgraded.rejectedUris.includes('https://safe.example.com/should-not-stick'), false);

  // Global scan budget sets scanTruncated=true cleanly
  const manyRecords = Array.from({ length: shareFlow.MAX_SHARE_EXT_SCAN_RECORDS + 5 }, (_, i) => ({
    uri: `file://media/Photo/${i}/item.png`,
    utd: 'general.png'
  }));
  const truncated = shareFlow.normalizeShareExtensionPayload(manyRecords);
  assert.equal(truncated.scanTruncated, true);
  assert.equal(truncated.mediaUris.length, shareFlow.MAX_SHARE_EXT_MEDIA_URIS);

  // Mixed mediaItems + mediaUris exceeding global scan cap marks scanTruncated while keeping title
  const mixedHydrate = shareFlow.hydrateSharePayloadFromSerializedJson(JSON.stringify({
    title: 'Keep Me',
    text: '',
    url: '',
    mediaItems: Array.from({ length: 40 }, (_, i) => ({ uri: `file://media/Photo/${i}/a.png`, utd: 'general.png' })),
    mediaUris: Array.from({ length: 40 }, (_, i) => `file://media/Photo/${i + 40}/b.png`)
  }));
  assert.equal(mixedHydrate.title, 'Keep Me');
  assert.equal(mixedHydrate.scanTruncated, true);
  assert.equal(mixedHydrate.mediaUris.length, shareFlow.MAX_SHARE_EXT_MEDIA_URIS);

  // JSON5-tolerant manifest check
  const moduleJson = parseJson5(readFileSync(resolve(mainRoot, 'module.json5'), 'utf8'));
  const shareExt = moduleJson.module.extensionAbilities.find((e) => e.name === 'PersonaShareExtensionAbility');
  const uris = shareExt.skills[0].uris;
  assert.equal(uris.find((u) => u.utd === 'general.image').maxFileSupported, 8);
  assert.equal(uris.find((u) => u.utd === 'general.file').maxFileSupported, 8);

  const indexLines = readEts('pages/Index.ets').split('\n').length;
  assert.ok(indexLines <= 6800, `Index.ets line count ${indexLines} must stay <= 6800`);
});
