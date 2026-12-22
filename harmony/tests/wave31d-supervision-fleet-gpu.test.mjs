import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const mainRoot = resolve(testDir, '../entry/src/main');
const etsRoot = resolve(mainRoot, 'ets');
const resRoot = resolve(mainRoot, 'resources');

const stubs = new Map([
  ['w31d-stub:transport', `
    export class EndpointConfig {
      constructor(baseUrl, hubId, token, pin, managerId = '') {
        Object.assign(this, { baseUrl, hubId, token, pin, managerId });
      }
    }
    export class HttpFailure extends Error {
      constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', rawBody = '') {
        super(code || 'request_failed');
        this.status = status;
        this.code = code;
        this.resultUnknown = resultUnknown;
        this.resultPending = resultPending;
        this.userMessage = userMessage;
        this.rawBody = rawBody;
      }
    }
    export class HubTransport {
      constructor(config) { this.config = config; }
      meetingCredentialKey() { return 'demo-cred'; }
      async request() { throw new Error('transport_must_not_be_used'); }
      async requestBytes() { throw new Error('transport_must_not_be_used'); }
      send() { throw new Error('transport_must_not_be_used'); }
      close() {}
    }
  `],
  ['w31d-stub:local-store', 'export class LocalStore {}'],
  ['w31d-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return { list: async () => [] }; } }'],
  ['w31d-stub:arkts', 'export const util = { TextDecoder: { create: () => ({ decodeToString: () => "" }) }, generateRandomUUID: () => "uuid-1" };'],
  ['w31d-stub:haptics', 'export const Haptics = { tap() {}, selection() {}, warning() {}, success() {}, error() {}, attention() {} };'],
  ['w31d-stub:native-rec', 'export class NativeRecording { static async purgeProfile() {} async initialize() {} async load() { return []; } async save() {} async remove() {} async forgetProfile() {} async cancelTranscription() {} async stop() { return { path: "", bytes: 0, duration: 0 }; } loadRoom() { return null; } saveRoom() {} meetingConsent() { return null; } saveMeetingConsent() {} clearMeetingConsent() {} }'],
  ['w31d-stub:native-core', `
    export default {
      coreProjectSort(encoded) {
        const input = JSON.parse(encoded);
        const sessions = input.sessions || [];
        const pinned = [];
        const unpinned = [];
        for (const s of sessions) {
          const mid = s.machine_id || '';
          const sid = s.session_id || '';
          const key = mid + '/' + sid;
          const mgr = s.manager || '';
          const group = s.app_hub_group || '';
          const mgrPrefs = mgr && input.manager_preferences ? input.manager_preferences[group + '|' + mgr] : undefined;
          const hubPrefs = group && input.hub_preferences ? input.hub_preferences[group] : undefined;
          const pins = (mgrPrefs && mgrPrefs.pins && mgrPrefs.pins.sessions) ||
            (hubPrefs && hubPrefs.pins && hubPrefs.pins.sessions) ||
            (input.pins && input.pins.sessions) || [];
          const spacePins = (mgrPrefs && mgrPrefs.pins && mgrPrefs.pins.spaces) ||
            (hubPrefs && hubPrefs.pins && hubPrefs.pins.spaces) ||
            (input.pins && input.pins.spaces) || [];
          const fullKey = mgr ? mgr + '|' + key : key;
          const idx = pins.findIndex((p) => p === key || p === fullKey);
          const spaceKey = s.space ? (mid ? mid + '/' + s.space : s.space) : '';
          const spacePinned = !!spaceKey && spacePins.includes(spaceKey);
          const coreId = group
            ? group + '|' + (mgr ? mgr + '|' + mid + '|' + sid : key)
            : (mgr ? mgr + '|' + mid + '|' + sid : key);
          if (idx >= 0 || spacePinned) pinned.push({ coreId, idx: idx >= 0 ? idx : 100000 });
          else unpinned.push(coreId);
        }
        pinned.sort((a, b) => a.idx - b.idx);
        const groups = [];
        if (pinned.length) {
          const ids = pinned.map((p) => p.coreId);
          groups.push({ id: 'pinned', title: 'Pinned', rows: ids, visible_rows: ids, folded: false });
        }
        if (unpinned.length) {
          groups.push({ id: 'state/idle', title: 'Idle', rows: unpinned, visible_rows: unpinned, folded: false });
        }
        return JSON.stringify({
          counts: { needsYou: 0, unread: 0, working: 0, backgroundWaiting: 0 },
          filter_counts: { needsYou: 0, unread: 0, working: 0, backgroundWaiting: 0 },
          groups,
          unread_shown: [],
          filtered: [...pinned.map((p) => p.coreId), ...unpinned],
          unpinned
        });
      },
      coreProjectAgentViews(raw) {
        const parsed = JSON.parse(raw);
        const rows = Array.isArray(parsed.sessions) ? parsed.sessions : [];
        return JSON.stringify(rows.map(() => ({ phase: 'idle', reason: { kind: 'seen' }, actions: [] })));
      }
    };
  `],
  ['w31d-stub:strings', 'export function tr(k) { return k; } export function trError(k) { return k; }'],
  ['w31d-stub:toast', 'export const toastCenter = { show() {}, success() {}, error() {}, info() {} };']
]);

const TS_MODULES = new Set([
  '../core/SupervisionFleet',
  '../core/OutboundSenders',
  '../core/DelegateDecisions',
  '../core/Domain',
  '../core/MeetingTapes',
  '../core/TokenFormat',
  '../core/AgentListAdapter',
  '../core/AgentListProjection',
  '../core/WorkingPeerOrder',
  '../core/CloseSpace',
  '../core/SideFold',
  '../core/EngineSwitch',
  '../core/DemoRichMediaFixtures',
  '../core/BotmuxPresentation',
  '../core/ChatForwardWire',
  '../core/AssistantNotifications',
  '../core/PushIntercepts',
  './SupervisionFleet',
  './PushIntercepts',
  './AgentListProjection',
  './WorkingPeerOrder',
  './AgentViews'
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'w31d-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w31d-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w31d-stub:mutation-store', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w31d-stub:arkts', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w31d-stub:haptics', shortCircuit: true };
    if (specifier === '../platform/NativeRecording') return { url: 'w31d-stub:native-rec', shortCircuit: true };
    if (specifier === 'libpersona_core_ohos.so') return { url: 'w31d-stub:native-core', shortCircuit: true };
    if (specifier === '../design/Strings') return { url: 'w31d-stub:strings', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'w31d-stub:toast', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts'))) {
      if (specifier.startsWith('.')) {
        if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
          return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
        }
        const etsUrl = new URL(specifier + '.ets', context.parentURL);
        if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
        const tsUrl = new URL(specifier + '.ts', context.parentURL);
        if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      }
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

const fleet = await import('../entry/src/main/ets/core/SupervisionFleet.ts');
const { AgentViewCore } = await import('../entry/src/main/ets/models/AgentViews.ets');
if (process.env.PERSONA_CORE_HOST_REPLAY) {
  const { hostAgentViews } = await import('./agent-view-core.mjs');
  AgentViewCore.fallback = hostAgentViews;
} else {
  AgentViewCore.fallback = (raw) => {
    const parsed = JSON.parse(raw);
    const sessions = Array.isArray(parsed.sessions) ? parsed.sessions : [];
    return JSON.stringify({
      views: sessions.map((s) => ({
        id: (s.machine_id || '') + '/' + (s.session_id || ''),
        view: { phase: 'idle', reason: { kind: 'seen' }, rank: 40 }
      }))
    });
  };
}
const { InteractionHistoryModel } = await import('../entry/src/main/ets/models/InteractionHistory.ets');
const { MeetingHubAudio } = await import('../entry/src/main/ets/models/MeetingHubAudio.ets');
const { KnowledgeRecording } = await import('../entry/src/main/ets/models/KnowledgeRecording.ets');
const { ActiveRecordingsStore } = await import('../entry/src/main/ets/models/ActiveRecordingsStore.ets');
const { PhoneMeetingTranscription } = await import('../entry/src/main/ets/models/PhoneMeetingTranscription.ets');
const { MachineReading, machineGpus } = await import('../entry/src/main/ets/models/MachineDashboard.ets');
const { AgentWorkspace } = await import('../entry/src/main/ets/models/AgentWorkspace.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { notificationsEntriesFromRecords, parseNotificationRecord } = await import('../entry/src/main/ets/core/AssistantNotifications.ts');
const { NativeRecording } = await import('w31d-stub:native-rec');

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function makeClient(handler, overrides = {}) {
  const state = {
    generation: 1,
    scope: 'hub:work',
    manager: 'work',
    hubId: 'hub-1',
    connected: true,
    demo: false,
    features: ['meeting_conversation', 'meeting_live_view', 'meeting_transcription', 'agent_session_archives'],
    selected: overrides.selected || new ResourceRow('s1', 'Session 1', 'session'),
    sessions: overrides.sessions || [],
    machines: overrides.machines || [],
    calls: [],
    listeners: new Set()
  };
  if (state.selected.kind === 'session') {
    state.selected.machine = state.selected.machine || 'm1';
    state.selected.session = state.selected.session || state.selected.id;
    state.selected.manager = state.selected.manager || state.manager;
  }
  const repo = {
    transport: {
      meetingCredentialKey: () => 'demo-cred',
      request: async (path, method = 'GET', body = '') => {
        const parsedBody = body ? JSON.parse(body) : {};
        state.calls.push({ path, method, body: parsedBody });
        return JSON.stringify(await handler(path, method, parsedBody));
      }
    },
    call: async (path, method = 'GET', body = {}) => {
      state.calls.push({ path, method, body });
      return handler(path, method, body);
    }
  };
  const client = {
    profile: { id: state.hubId, hubId: state.hubId, manager: state.manager, pin: '1234', baseUrl: 'https://hub.example.com' },
    get connected() { return state.connected; },
    set connected(v) { state.connected = v; },
    get demo() { return state.demo; },
    get features() { return state.features; },
    get selected() { return state.selected; },
    get sessions() { return state.sessions; },
    get conversations() { return []; },
    get directorySessions() { return state.sessions; },
    get directoryReady() { return true; },
    get sessionsReady() { return true; },
    get machines() { return state.machines; },
    get directoryMachines() { return state.machines; },
    get managers() { return []; },
    keepSeenUnread: false,
    hideAgentIntroducedUnread: false,
    broadHideAgentIntroducedUnread: false,
    hasAnyQuietUnreadActive: () => false,
    connectionGeneration: () => state.generation,
    scope: () => state.scope,
    target: (row = state.selected) => JSON.stringify([state.scope, row.kind, row.machine, row.id]),
    owns: (g, s) => g === state.generation && s === state.scope,
    repo: () => repo,
    operationBlocked: () => false,
    directoryOwners: () => [client],
    directoryOwnerFor: () => client,
    machineName: (id) => id,
    groupName: () => 'Work',
    shortPath: (p) => p,
    loadView: async () => '',
    saveView: async () => {},
    refreshDirectory: async () => {},
    observeEvents: (fn) => {
      state.listeners.add(fn);
      return () => state.listeners.delete(fn);
    },
    emit: (payload, type) => {
      for (const fn of state.listeners) fn(payload, type);
    }
  };
  return { client, state, repo };
}

test('1. #22743 Card answered_by and answered_via provenance decoding, UI formatting, and secret redaction', async () => {
  assert.deepEqual(
    fleet.describeAnsweredVia(fleet.parseAnsweredVia({ kind: 'device', device_id: 'd1', device: 'Work browser', platform: 'web', owner: true })),
    { key: 'supervision_answered_on_device', param: 'Work browser' }
  );
  assert.deepEqual(
    fleet.describeAnsweredVia(fleet.parseAnsweredVia({ kind: 'device', device_id: 'd2' })),
    { key: 'supervision_answered_on_unnamed_device' }
  );
  assert.deepEqual(
    fleet.describeAnsweredVia(fleet.parseAnsweredVia({ kind: 'extension', extension: 'auto-triage' })),
    { key: 'supervision_answered_by_extension', param: 'auto-triage' }
  );
  assert.deepEqual(
    fleet.describeAnsweredVia(fleet.parseAnsweredVia({ kind: 'channel', channel: 'lark' })),
    { key: 'supervision_answered_in_channel', channelKey: 'supervision_channel_lark' }
  );
  assert.deepEqual(
    fleet.describeAnsweredVia(fleet.parseAnsweredVia({ kind: 'token' })),
    { key: 'supervision_answered_without_device' }
  );
  assert.deepEqual(fleet.describeAnsweredBy('timeout'), { key: 'supervision_answered_by_timeout' });

  const { client } = makeClient(async () => ({
    interactions: [
      {
        interaction: {
          id: 'ix-device',
          machine_id: 'm1',
          session_id: 's1',
          manager: 'work',
          kind: 'permission',
          summary: 'Deploy release',
          fields: [{ key: 'token', label: 'Token', secret: true }]
        },
        status: 'resolved',
        resolution: { allow: true, values: { token: 'super-secret-value' } },
        answered_via: { kind: 'device', device_id: 'dev_web', device: 'Work browser', platform: 'web', role: 'full', owner: true },
        resolved_at: '2026-12-04T19:00:00Z'
      },
      {
        interaction: {
          id: 'ix-channel',
          machine_id: 'm1',
          session_id: 's1',
          manager: 'work',
          kind: 'question',
          questions: [{ question: 'Ship today?', options: [{ label: 'Yes' }] }]
        },
        status: 'resolved',
        resolution: { answers: { 'Ship today?': 'Yes' }, answered_by: 'assistant' },
        answered_via: { kind: 'channel', channel: 'feishu' },
        resolved_at: '2026-12-04T19:01:00Z'
      }
    ]
  }));

  const history = new InteractionHistoryModel();
  await history.open(client);
  assert.equal(history.rows.length, 2);
  assert.equal(history.rows[0].answeredVia?.device, 'Work browser');
  assert.equal(history.rows[0].request.raw.includes('super-secret-value'), false, 'secret field value must remain redacted');
  assert.equal(history.rows[0].request.raw.includes('"device":"Work browser"'), true);
  assert.equal(history.rows[1].answeredBy, 'assistant');
  assert.equal(history.rows[1].answeredVia?.channel, 'feishu');

  const provenance = fleet.extractCardProvenance(JSON.parse(history.rows[1].request.raw));
  assert.equal(provenance.answeredBy, 'assistant');
  assert.equal(provenance.answeredVia?.kind, 'channel');

  const formSrc = readEts('components/InteractionDecisionForm.ets');
  assert.match(formSrc, /interaction\.answered\.provenance/);
  const histPageSrc = readEts('components/InteractionHistoryPage.ets');
  assert.match(histPageSrc, /describeAnsweredVia/);
  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /InteractionDecisionForm\(\{ model: this\.model, request: entry\.item\.decision!, readOnly: true/);
});

test('2. #22617 & #22687 Cross-device meeting stop, active recordings store, socket reminders, and guard settings', async () => {
  // Pure helpers
  const activeList = fleet.parseActiveRecordingsNow({
    now: [
      { id: 'REC-1', name: 'Arch Sync', device: 'computer', started_at: '2026-12-04T19:00:00Z' },
      { id: 'rec-1', name: 'Dup', device: 'phone' },
      { id: 'rec-2', name: 'Hallway', device: 'watch', started_at: '2026-12-04T19:05:00Z' }
    ]
  });
  assert.equal(activeList.length, 2);
  assert.equal(activeList[0].id, 'rec-1');
  assert.equal(fleet.recordingDeviceLabelKey(activeList[0].device), 'supervision_device_computer');
  assert.equal(fleet.recordingDeviceLabelKey(activeList[1].device), 'supervision_device_watch');
  assert.equal(fleet.isRecordingStopUnsupported(405, ''), true);
  assert.equal(fleet.isRecordingStopUnsupported(404, 'recording_not_found'), false);
  assert.equal(fleet.isValidMeetingQuietMinutes(0), true);
  assert.equal(fleet.isValidMeetingQuietMinutes(4), false);
  assert.equal(fleet.isValidMeetingQuietMinutes(20), true);
  assert.equal(fleet.isValidMeetingQuietMinutes(241), false);
  assert.equal(fleet.isValidMeetingLimitMinutes(0), true);
  assert.equal(fleet.isValidMeetingLimitMinutes(29), false);
  assert.equal(fleet.isValidMeetingLimitMinutes(180), true);
  assert.equal(fleet.isValidMeetingLimitMinutes(721), false);
  assert.deepEqual(fleet.formatMeetingReminderDurationParts(150), { hours: 2, minutes: 30 });
  assert.equal(fleet.extractRecordingIdFromRelatedKey('meeting-reminder:rec-99:quiet'), 'rec-99');

  // ActiveRecordingsStore polling & POST /api/v1/recordings/{id}/stop
  let nowRows = [
    { id: 'rec-remote', name: 'Weekly Sync', device: 'computer', started_at: '2026-12-04T19:00:00Z' },
    { id: 'rec-slow', name: 'Design Sync', device: 'watch', started_at: '2026-12-04T19:05:00Z' },
    { id: 'rec-local', name: 'Local', device: 'phone', started_at: '2026-12-04T19:10:00Z' }
  ];
  const { client, state } = makeClient(async (path, method) => {
    if (path === '/api/v1/recordings?now=1' && method === 'GET') {
      return { now: nowRows };
    }
    if (path === '/api/v1/recordings/rec-remote/stop' && method === 'POST') {
      nowRows = nowRows.filter((r) => r.id !== 'rec-remote');
      return { state: 'ended' };
    }
    if (path === '/api/v1/recordings/rec-slow/stop' && method === 'POST') {
      return { state: 'stopping' };
    }
    throw new Error('unexpected route ' + method + ' ' + path);
  });

  const store = new ActiveRecordingsStore();
  try {
    store.configure(client);
    await store.refresh(client);
    assert.equal(store.recordings.length, 3);
    assert.deepEqual(store.otherThan('rec-local').map((r) => r.id), ['rec-remote', 'rec-slow']);

    const stopState = await store.stopRecording(client, 'rec-remote');
    assert.equal(stopState, 'ended');
    assert.ok(state.calls.some((c) => c.path === '/api/v1/recordings/rec-remote/stop' && c.method === 'POST'));
    assert.equal(store.recordings.some((r) => r.id === 'rec-remote'), false);

    const slowState = await store.stopRecording(client, 'rec-slow');
    assert.equal(slowState, 'stopping');
    assert.equal(store.isStopping('rec-slow'), true);
  } finally {
    store.dispose();
  }

  // MeetingHubAudio socket reminder & remote stop frames
  const audio = new MeetingHubAudio();
  let pipeMsg = null;
  let remoteStopped = 0;
  audio.onRemoteStop = () => { remoteStopped++; };
  audio.begin({
    current: () => true,
    network: () => 'wifi:home',
    authorize: async () => true,
    pipe: () => ({
      connect: async (onMessage) => { pipeMsg = onMessage; },
      send: () => true,
      sendBinaryAsync: async () => {},
      close: () => {}
    }),
    pcm: async () => new ArrayBuffer(0),
    live: async () => ({}),
    timeline: () => ({})
  }, 'listener');
  audio.effective({ transcription: 'hub' });
  await new Promise((r) => setTimeout(r, 10));
  assert.ok(pipeMsg, 'audio socket handler bound');
  pipeMsg(JSON.stringify({ type: 'ready', from: 0, next: 0 }));
  pipeMsg(JSON.stringify({ type: 'reminder', reason: 'quiet', minutes: 20 }));
  assert.equal(audio.reminderReason, 'quiet');
  assert.equal(audio.reminderMinutes, 20);
  pipeMsg(JSON.stringify({ type: 'reminder', reason: 'loud', minutes: 5 }));
  assert.equal(audio.reminderReason, 'quiet', 'unknown reminder reason must be ignored');
  audio.clearReminder();
  assert.equal(audio.reminderReason, '');
  pipeMsg(JSON.stringify({ type: 'stop' }));
  assert.equal(audio.stopRequestedElsewhere, true);
  assert.equal(remoteStopped, 1);
  audio.clear();

  // PhoneMeetingTranscription reminder guard settings
  let assistantState = {
    manager: 'work',
    meeting_transcription_default: 'hub',
    meeting_transcription_ready: true,
    meeting_glossary: [],
    meeting_transcription_extension: '',
    meeting_quiet_minutes: 20,
    meeting_limit_minutes: 180,
    meeting_quiet_auto_end: false
  };
  const { client: settingsClient } = makeClient(async (path, method, body) => {
    if (path === '/api/v1/assistant' && method === 'GET') return { ...assistantState };
    if (path === '/api/v1/assistant' && method === 'PUT') {
      assistantState = { ...assistantState, ...body };
      return { ...assistantState };
    }
    if (path === '/api/v1/extensions') return { extensions: [] };
    return {};
  });
  const tx = new PhoneMeetingTranscription();
  await tx.open(settingsClient);
  assert.equal(tx.guardOffered, true);
  assert.equal(tx.quietMinutes, 20);
  assert.equal(tx.limitMinutes, 180);
  assert.equal(tx.quietAutoEnd, false);

  assert.equal(await tx.chooseGuard('meeting_quiet_minutes', 3), false);
  assert.equal(tx.guardError, 'bad_meeting_guard');
  assert.equal(await tx.chooseGuard('meeting_quiet_minutes', 30), true);
  assert.equal(tx.quietMinutes, 30);
  assert.equal(await tx.chooseGuard('meeting_limit_minutes', 240), true);
  assert.equal(tx.limitMinutes, 240);
  assert.equal(await tx.chooseGuard('meeting_quiet_auto_end', true), true);
  assert.equal(tx.quietAutoEnd, true);
  tx.close();

  // Notification recording_id extraction
  const notifRec = parseNotificationRecord({
    id: 'n1',
    kind: 'notify_user',
    title: 'Meeting quiet for 20 min',
    at: '2026-12-04T19:20:00Z',
    related_key: 'meeting-reminder:rec-remote:quiet',
    ack: { state: 'unhandled' }
  });
  const [entry] = notificationsEntriesFromRecords([notifRec]);
  assert.equal(entry.recordingId, 'rec-remote');

  // Verify UI wiring in Harmony components
  assert.match(readEts('components/KnowledgeRecordingView.ets'), /recordings\.reminder\.stop[\s\S]*recordings\.reminder\.keep/);
  assert.match(readEts('components/PhoneMeetingServices.ets'), /settings\.meeting\.reminder\.auto_end[\s\S]*settings\.meeting\.reminders/);
  assert.match(readEts('components/KnowledgeWorkspacePage.ets'), /recordings\.active\./);
  assert.match(readEts('components/AssistantNotificationsPage.ets'), /notifications\.row\.stop_recording\./);
  const indexSrc = readEts('pages/Index.ets') + '\n' + readEts('pages/IndexSheetHosts.ets');
  assert.match(indexSrc, /shell\.active_recording\.stop/);
  assert.match(indexSrc, /shell\.active_recording\.banner/);
});

test('3. #22682 Live NVIDIA GPU metrics parsing, formatting, and Linux card/inspector rendering', () => {
  const reading = new MachineReading({
    system: { os: 'linux', distro: 'ubuntu', cores: 32, memory: 137438953472 },
    latest: {
      t: 1700000000,
      cpu: 42.5,
      mem_used: 68719476736,
      mem_total: 137438953472,
      gpus: [
        { index: 1, name: 'NVIDIA L4', utilization_percent: 12, memory_used_bytes: 512 * 1024 * 1024, memory_total_bytes: 24 * 1024 * 1024 * 1024 },
        { index: 0, name: 'NVIDIA RTX 4090', utilization_percent: 87.3, memory_used_bytes: 16 * 1024 * 1024 * 1024, memory_total_bytes: 24 * 1024 * 1024 * 1024, temp_c: 68 }
      ]
    },
    points: []
  });

  const gpus = machineGpus(reading);
  assert.equal(gpus.length, 2);
  assert.equal(gpus[0].index, 0);
  assert.equal(gpus[0].name, 'NVIDIA RTX 4090');
  assert.equal(gpus[0].utilizationPercent, 87.3);
  assert.equal(gpus[0].tempC, 68);
  assert.equal(fleet.formatGpuVramUsage(gpus[0].memoryUsedBytes, gpus[0].memoryTotalBytes), '16.0 GiB / 24.0 GiB');
  assert.equal(fleet.formatGpuSummaryText(gpus[0]), '87% · 16.0 GiB / 24.0 GiB · 68°C');

  assert.equal(gpus[1].index, 1);
  assert.equal(fleet.formatGpuVramUsage(gpus[1].memoryUsedBytes, gpus[1].memoryTotalBytes), '512 MiB / 24.0 GiB');
  assert.equal(gpus[1].tempC, -1);

  assert.deepEqual(fleet.parseMachineGpus({}), []);

  const dirSrc = readEts('components/MachineDirectory.ets');
  assert.match(dirSrc, /const HISTORY_FIELDS: string\[\] = \['cpu','mem','network','load'\];/);
  assert.match(dirSrc, /summaryGpuStrip/);
  assert.match(dirSrc, /gpuDetailSection/);
  const foldSrc = readEts('components/FoldInspectorPanel.ets');
  assert.match(foldSrc, /fold\.workbench\.machine\.gpu\./);
});

test('4. #22709 Custom pinned agent ordering in AgentWorkspace and AgentListPage', async () => {
  // Pure reorderPinnedKeys preserves hidden pins and swaps visible neighbors
  const pins = ['m-other/hidden', 'm1/s1', 'm1/s2', 'm1/s3'];
  const visible = [['m1/s1'], ['m1/s2'], ['m1/s3']];
  assert.deepEqual(fleet.reorderPinnedKeys(pins, ['m1/s2'], visible, 'up'), ['m-other/hidden', 'm1/s2', 'm1/s1', 'm1/s3']);
  assert.deepEqual(fleet.reorderPinnedKeys(pins, ['m1/s2'], visible, 'down'), ['m-other/hidden', 'm1/s1', 'm1/s3', 'm1/s2']);
  assert.equal(fleet.reorderPinnedKeys(pins, ['m1/s1'], visible, 'up'), null);
  assert.equal(fleet.reorderPinnedKeys(pins, ['m1/s3'], visible, 'down'), null);

  let serverPins = { spaces: ['m1/ReleaseDesk'], sessions: ['m1/s1', 'm1/s2', 'm1/s3'] };
  const s1 = ResourceRow.from({ id: 's1', session_id: 's1', machine_id: 'm1', manager: 'work', title: 'Alpha', state: 'idle' }, 'session');
  const s2 = ResourceRow.from({ id: 's2', session_id: 's2', machine_id: 'm1', manager: 'work', title: 'Beta', state: 'idle' }, 'session');
  const s3 = ResourceRow.from({ id: 's3', session_id: 's3', machine_id: 'm1', manager: 'work', title: 'Gamma', state: 'idle' }, 'session');
  [s1, s2, s3].forEach((r) => { r.machine = 'm1'; r.session = r.id; r.manager = 'work'; });

  const { client } = makeClient(async (path, method, body) => {
    if (path === '/api/v1/pins' && method === 'GET') return serverPins;
    if (path === '/api/v1/pins' && method === 'PUT') {
      serverPins = { spaces: body.spaces, sessions: body.sessions };
      return serverPins;
    }
    if (path === '/api/v1/mutes' && method === 'GET') return { spaces: [], sessions: [], allowed: [] };
    return {};
  }, { sessions: [s1, s2, s3], selected: s1 });

  const ws = new AgentWorkspace();
  try {
    await ws.open(client);
    assert.equal(ws.error, '', 'workspace open error: ' + ws.error);
    const pinnedGroupBefore = ws.groups.find((g) => g.id === 'pinned');
    assert.deepEqual(pinnedGroupBefore?.rows.map((r) => r.id), ['s1', 's2', 's3'], 'groups=' + JSON.stringify(ws.groups.map((g) => [g.id, g.rows.map((r) => r.id)])));
    assert.equal(ws.canMovePin(s1, 'up'), false);
    assert.equal(ws.canMovePin(s1, 'down'), true);
    assert.equal(ws.canMovePin(s2, 'up'), true);
    assert.equal(ws.canMovePin(s3, 'down'), false);

    const moved = await ws.movePin(s2, 'up');
    assert.equal(moved, true);
    assert.deepEqual(serverPins.sessions, ['m1/s2', 'm1/s1', 'm1/s3']);
    assert.deepEqual(serverPins.spaces, ['m1/ReleaseDesk']);
    const pinnedGroupAfter = ws.groups.find((g) => g.id === 'pinned');
    assert.deepEqual(pinnedGroupAfter?.rows.map((r) => r.id), ['s2', 's1', 's3']);
  } finally {
    ws.hide();
  }

  const listSrc = readEts('components/AgentListPage.ets');
  assert.match(listSrc, /agents\.menu\.pin_up/);
  assert.match(listSrc, /agents\.menu\.pin_down/);
  assert.match(listSrc, /agents\.pinned\.reorder/);
  assert.match(listSrc, /agents\.pin\.up\./);
  assert.match(listSrc, /agents\.pin\.down\./);
});

test('5. #22695 One-tap in-chat live computer screen panel on wide split and slab modal sheet', () => {
  assert.equal(fleet.resolveInChatScreenMode(true), 'split');
  assert.equal(fleet.resolveInChatScreenMode(false), 'sheet');

  const indexSrc = readEts('pages/Index.ets') + '\n' + readEts('pages/IndexSheetHosts.ets');
  assert.match(indexSrc, /chat\.title\.screen/);
  assert.match(indexSrc, /in_chat_screen\.split/);
  assert.match(indexSrc, /in_chat_screen\.sheet/);
  assert.match(indexSrc, /in_chat_screen\.back_to_chat/);
  assert.match(readEts('models/ShellRoutes.ets'), /resolveInChatScreenMode\(this\.wide\(\)\)/);

  const convSrc = readEts('components/Conversation.ets');
  assert.match(convSrc, /chat\.diagnostics\.screen/);
  assert.match(convSrc, /this\.onOpenInChatScreen\(computer\)/);
});

test('6. DemoRepository fixtures & 4-locale supervision_fleet_gpu.json parity', async () => {
  const repo = new DemoRepository();
  const hist = await repo.call('/api/v1/interactions/history?machine_id=demo-mac&session_id=demo-agent-changelog');
  const viaEntry = hist.interactions.find((i) => i.id === 'demo-perm-answered-via-1');
  assert.ok(viaEntry, 'demo history includes answered_via fixture');
  assert.equal(viaEntry.answered_via.device, 'Work browser');

  const nowResp = await repo.call('/api/v1/recordings?now=1');
  assert.equal(nowResp.now.length, 1);
  assert.equal(nowResp.now[0].id, 'demo-rec-live-1');
  const stopResp = await repo.call('/api/v1/recordings/demo-rec-live-1/stop', 'POST', {});
  assert.equal(stopResp.state, 'ended');
  const nowAfter = await repo.call('/api/v1/recordings?now=1');
  assert.equal(nowAfter.now.length, 0);

  const assistantBefore = await repo.call('/api/v1/assistant');
  assert.equal(assistantBefore.meeting_quiet_minutes, 20);
  assert.equal(assistantBefore.meeting_limit_minutes, 180);
  assert.equal(assistantBefore.meeting_quiet_auto_end, false);
  await repo.call('/api/v1/assistant', 'PUT', { meeting_quiet_minutes: 30, meeting_quiet_auto_end: true });
  const assistantAfter = await repo.call('/api/v1/assistant');
  assert.equal(assistantAfter.meeting_quiet_minutes, 30);
  assert.equal(assistantAfter.meeting_quiet_auto_end, true);
  await assert.rejects(repo.call('/api/v1/assistant', 'PUT', { meeting_quiet_minutes: 2 }), { status: 400, code: 'bad_meeting_guard' });

  const metricsResp = await repo.call('/api/v1/metrics');
  assert.equal(metricsResp.machines[0].latest.gpus[0].name, 'NVIDIA RTX 4090');

  const pinsBefore = await repo.call('/api/v1/pins');
  assert.deepEqual(pinsBefore.sessions, ['demo-mac/demo-agent-changelog', 'demo-mac/demo-agent-notes']);

  // 4-locale parity & zero key collision with string.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const baseKeys = new Set(JSON.parse(readFileSync(resolve(resRoot, 'base/element/string.json'), 'utf8')).string.map((s) => s.name));
  let expectedKeys = null;
  for (const locale of locales) {
    const data = JSON.parse(readFileSync(resolve(resRoot, locale, 'element/supervision_fleet_gpu.json'), 'utf8'));
    assert.ok(Array.isArray(data.string) && data.string.length > 0);
    const keys = data.string.map((entry) => entry.name);
    for (const entry of data.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${locale} empty value for ${entry.name}`);
      assert.equal(baseKeys.has(entry.name), false, `${entry.name} collides with string.json`);
      if (locale === 'base' || locale === 'en_US') {
        assert.equal(/[\u4e00-\u9fff\u3040-\u30ff]/.test(entry.value), false, `${locale} ${entry.name} must not contain CJK`);
      }
    }
    if (!expectedKeys) expectedKeys = keys.slice().sort();
    else assert.deepEqual(keys.slice().sort(), expectedKeys, `${locale} keys must match base`);
  }
});

test('7. Review regression: Blocking #1-#4 and Polish #1-#7 invariants', async () => {
  // Blocking #1: AgentListPage ForEach/Repeat keys include pinnedReordering and pinned row order/canMovePin state
  const listSrc = readEts('components/AgentListPage.ets');
  assert.match(listSrc, /binding\.value\.id === 'pinned'[\s\S]*this\.pinnedReordering[\s\S]*binding\.rows\.map/);
  assert.match(listSrc, /Repeat<SpaceListLine>[\s\S]*line\.group\.value\.id === 'pinned'[\s\S]*this\.pinnedReordering[\s\S]*canMovePin/);
  assert.match(listSrc, /Repeat<BoundAgentRow>[\s\S]*binding\.value\.id === 'pinned'[\s\S]*this\.pinnedReordering[\s\S]*canMovePin/);

  // Blocking #2: AgentWorkspace.ownerPinnedRows ignores space-pinned rows
  const sOnly = ResourceRow.from({ id: 's-only', session_id: 's-only', machine_id: 'm1', manager: 'work', space: 'UnpinnedSpace', title: 'Only Session Pin', state: 'idle' }, 'session');
  const sViaSpace = ResourceRow.from({ id: 's-space', session_id: 's-space', machine_id: 'm1', manager: 'work', space: 'PinnedSpace', title: 'Space Pinned', state: 'idle' }, 'session');
  sOnly.machine = 'm1'; sOnly.session = 's-only'; sOnly.manager = 'work';
  sViaSpace.machine = 'm1'; sViaSpace.session = 's-space'; sViaSpace.manager = 'work';
  const { client: spaceClient } = makeClient(async (path, method) => {
    if (path === '/api/v1/pins' && method === 'GET') {
      return { spaces: ['m1/PinnedSpace'], sessions: ['m1/s-only'] };
    }
    if (path === '/api/v1/mutes' && method === 'GET') return { spaces: [], sessions: [], allowed: [] };
    return {};
  }, { sessions: [sOnly, sViaSpace], selected: sOnly });
  const ws2 = new AgentWorkspace();
  try {
    await ws2.open(spaceClient);
    const pinnedGroup = ws2.groups.find((g) => g.id === 'pinned');
    assert.deepEqual(pinnedGroup?.rows.map((r) => r.id), ['s-only', 's-space']);
    assert.equal(ws2.isPinned(sOnly), true);
    assert.equal(ws2.isPinned(sViaSpace), false);
    assert.equal(ws2.canMovePin(sOnly, 'down'), false, 'must not enable Move Down toward a space-pinned neighbor');
    assert.equal(ws2.canMovePin(sViaSpace, 'up'), false);
  } finally {
    ws2.hide();
  }

  // Blocking #3: Index.ets in-chat screen monitor, route gating, same-machine session switch guard
  const indexSrc = readEts('pages/Index.ets');
  assert.match(indexSrc, /@Monitor\('routes\.detailModel', 'routes\.detailModel\.selected', 'routes\.detailModel\.connected', 'routes\.shownName'\)\s+inChatScreenContextChanged/);
  assert.match(indexSrc, /this\.detailModel\.selected\.key\(\) !== this\.inChatScreenSession\.key\(\)/);
  assert.match(readEts('models/ShellRoutes.ets'), /showInChatSplitScreen\(\): boolean[\s\S]*this\.shownName === 'session' \|\| this\.shownName === 'conversation'/);

  // Blocking #4 + Polish #1, #6: KnowledgeWorkspacePage guards activeRecordings by !this.row || initialKind === 'recordings', touch target, and ownership check
  const kwSrc = readEts('components/KnowledgeWorkspacePage.ets');
  const activeRecCalls = kwSrc.match(/this\.activeRecordings\.(configure|refresh)\(/g) || [];
  assert.equal(activeRecCalls.length, 5);
  assert.equal((kwSrc.match(/if \(!this\.row \|\| this\.initialKind === 'recordings'\)/g) || []).length, 4);
  assert.match(kwSrc, /if \(this\.initialKind === 'recordings' && !this\.row\) \{\s*this\.loadRecordings\(\)\.catch\(\(\) => undefined\);\s*this\.activeRecordings\.refresh\(this\.model\)/);
  const stopBtnIdx = kwSrc.indexOf("recordings.active.stop.");
  assert.ok(stopBtnIdx > 0);
  const stopBtnSlice = kwSrc.slice(Math.max(0, stopBtnIdx - 700), stopBtnIdx + 30);
  assert.match(stopBtnSlice, /\.responseRegion\(ButtonStyles\.barTouchRegion\(Tokens\.controlCompact\)\)/);
  assert.match(kwSrc, /confirmStopActiveRecording[\s\S]*owner\.owns\(generation, scope\)/);
  assert.match(indexSrc, /confirmStopWorkspaceRecording\(this\.getUIContext\(\), this\.model, this\.activeRecordings, rec\)/);
  assert.match(readEts('components/ShellBannerOverlayHost.ets'), /confirmStopWorkspaceRecording[\s\S]*owner\.owns\(generation, scope\)/);

  // Polish #2: extractCardProvenance uses fallbackResolution for already: true responses
  const fallbackProv = fleet.extractCardProvenance({ interaction: { id: 'ix1' } }, { answered_by: 'assistant' });
  assert.equal(fallbackProv.answeredBy, 'assistant');
  assert.match(readEts('components/InteractionDecisionForm.ets'), /extractCardProvenance\(Wire\.parse\(this\.request\.raw\), this\.request\.resolution\)/);

  // Polish #3 & #4: KnowledgeRecording keepReminder only clears reminder on success, resets keepingReminder, and deduplicates handleRemoteStop
  let keepShouldFail = true;
  let stopCalls = 0;
  const { client: recClient } = makeClient(async (path, method) => {
    if (path === '/api/v1/recordings/rec-1/keep' && method === 'POST') {
      if (keepShouldFail) throw new Error('keep_failed');
      return { kept: true };
    }
    return {};
  });
  const kr = new KnowledgeRecording(new NativeRecording());
  await kr.open(recClient, 'work', {});
  kr.entry = {
    id: 'rec-1', title: 'Sync', kind: 'meeting', createdAt: '', startedAt: '', endedAt: '',
    duration: 10, audioBytes: 0, path: '', transcript: '', captureState: 'recording',
    transcriptionState: 'idle', uploadState: 'idle', error: '', uploadError: '',
    uploadBody: undefined, serverStatus: '', serverRevision: 0, revision: 1,
    roomRole: 'listener', askedTranscription: 'hub', effectiveTranscription: 'hub',
    profileId: 'hub-1', hubId: 'hub-1', managerId: 'work', privateMeeting: false, interrupted: false
  };
  kr.captureState = 'recording';
  kr.hubAudio.reminderReason = 'quiet';
  kr.hubAudio.reminderMinutes = 20;

  assert.equal(await kr.keepReminder(), false);
  assert.equal(kr.hubAudio.reminderReason, 'quiet', 'failed /keep must retain reminder banner');
  assert.equal(kr.keepingReminder, false);

  keepShouldFail = false;
  assert.equal(await kr.keepReminder(), true);
  assert.equal(kr.hubAudio.reminderReason, '', 'succeeded /keep must clear reminder banner');
  assert.equal(kr.keepingReminder, false);

  let releaseStop;
  kr.stop = async () => {
    stopCalls++;
    await new Promise((res) => { releaseStop = res; });
    kr.captureState = 'stopped';
    if (kr.entry) kr.entry.captureState = 'stopped';
    return true;
  };
  const p1 = kr.handleRemoteStop();
  const p2 = kr.handleRemoteStop();
  assert.equal(stopCalls, 1, 'back-to-back stop & recording_stopped frames must not call stop() twice');
  releaseStop();
  assert.equal(await p1, true);
  assert.equal(await p2, false);
  await kr.dispose();
  assert.equal(kr.keepingReminder, false);

  // Polish #5 & #7: AssistantNotificationsPage onModelScopeChanged configures activeRecordings; GPU ForEach includes memoryTotalBytes
  assert.match(readEts('components/AssistantNotificationsPage.ets'), /onModelScopeChanged\(\): void \{[\s\S]*this\.activeRecordings\.configure\(this\.model\)/);
  assert.match(readEts('components/MachineDirectory.ets'), /String\(gpu\.memoryUsedBytes\) \+ ':' \+ String\(gpu\.memoryTotalBytes\)/);
  assert.match(readEts('components/FoldInspectorPanel.ets'), /String\(gpu\.memoryUsedBytes\) \+ ':' \+ String\(gpu\.memoryTotalBytes\)/);
});
