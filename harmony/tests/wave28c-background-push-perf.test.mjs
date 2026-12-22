import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { TranscriptReducer } from '../entry/src/main/ets/core/Domain.ts';
import {
  FLEET_LIVE_VIEW_ID,
  LIVE_VIEW_CARD_ABILITY_NAME,
  RECORDING_LIVE_VIEW_ID,
  buildFleetLiveViewSpec,
  buildRecordingLiveViewSpec,
  sampleFleetState
} from '../entry/src/main/ets/core/FleetLiveState.ts';

const sdkState = {
  netListeners: new Map(),
  netRegistered: 0,
  netUnregistered: 0,
  boostHandoverCb: null,
  boostSceneCb: null,
  boostQosCb: null,
  boostThrow801: false,
  suspendSeq: 100,
  suspendRequested: [],
  suspendCancelled: [],
  suspendCallbacks: new Map(),
  bgRunningCalls: [],
  bgUpdatedCalls: [],
  bgStopped: 0,
  bgCancelCb: null,
  avSessions: [],
  avFailCreate: false,
  avFailActivate: false,
  wantAgentFail: false,
  bgStartGate: null,
  bgFailStart: false,
  stringsBound: [],
  recWriteGate: null,
  pushToken: 'push-token-api26-abc',
  pushTokenThrow: false,
  pushChannels: new Map(),
  pushTokenUpdateCb: null,
  pushOffCalls: 0,
  liveStarted: [],
  liveUpdated: [],
  liveStopped: [],
  liveSystemEnabled: true,
  rcpConfigs: [],
  rcpFailConfig: false,
  recWrites: [],
  recWriteSyncCalls: 0,
  recFsyncCalls: 0,
  recCloseCalls: 0,
  recCapturerReadCb: null,
  taskpoolExecutions: 0,
  taskpoolFail: false
};
globalThis.__wave28c = sdkState;

globalThis.LocalStorage = class MockLocalStorage {
  constructor() { this.map = new Map(); }
  setOrCreate(key, value) { this.map.set(key, value); return true; }
  get(key) { return this.map.get(key); }
};

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'libpersona_core_ohos.so') return { url: 'w28c:core-so', shortCircuit: true };
    if (specifier === 'libpersona_ssh.so' || specifier === 'libpersona_screen_video.so') return { url: 'w28c:ssh-so', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w28c-kit:' + specifier, shortCircuit: true };
    }
    if (specifier === './MeetingAudioNetwork' && context.parentURL?.endsWith('/NativeRecording.ets')) {
      return { url: 'w28c:meeting-net', shortCircuit: true };
    }
    if (specifier.endsWith('/design/Strings')) return { url: 'w28c:strings', shortCircuit: true };
    if (context.parentURL?.endsWith('/SshTunnel.ets') && specifier === './ClientModel') {
      return { url: 'w28c:ssh-client', shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (/\.(?:ets|ts)$/.test(base.pathname)) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(base.href + '.ts');
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(base.href + '.ets');
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w28c:core-so') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export default { coreProjectSort(input) { return globalThis.__wave28cCoreSort(input); } };'
      };
    }
    if (url === 'w28c:ssh-so') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const openIds = new Set();
          export default {
            async open(req) { openIds.add(req.id); return { id: req.id, host: '127.0.0.1', port: 44556, username: 'u', password: 'p' }; },
            async close(id) { openIds.delete(id); },
            isOpen(id) { return openIds.has(id); }
          };
        `
      };
    }
    if (url === 'w28c:meeting-net') {
      return { format: 'module', shortCircuit: true, source: 'export const meetingAudioNetwork = { async initialize() {} };' };
    }
    if (url === 'w28c:strings') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__wave28c;
          export const tr = (k) => k;
          export const Strings = { bind(rm) { s.stringsBound.push(rm); } };
        `
      };
    }
    if (url === 'w28c:ssh-client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url.startsWith('w28c-kit:')) {
      const kit = url.slice('w28c-kit:'.length);
      const map = {
        '@kit.NetworkKit': `
          const s = globalThis.__wave28c;
          export const connection = {
            NetBearType: { BEARER_CELLULAR: 0, BEARER_WIFI: 1, BEARER_BLUETOOTH: 2, BEARER_ETHERNET: 3 },
            createNetConnection() {
              return {
                on(ev, cb) { s.netListeners.set(ev, cb); },
                register(cb) { s.netRegistered++; cb?.(undefined); },
                unregister(cb) { s.netUnregistered++; cb?.(undefined); }
              };
            },
            async getAddressesByName() { return [{ address: '192.0.2.1' }]; }
          };
          export const socket = {};
        `,
        '@kit.NetworkBoostKit': `
          const s = globalThis.__wave28c;
          export const netHandover = {
            ReEstAction: { DEFAULT: 0, QUERY_DNS: 1, CHANGE_REMOTE_IP: 2 },
            on(type, cb) {
              if (s.boostThrow801) { const e = new Error('unsupported'); e.code = 801; throw e; }
              if (type === 'handoverChange') s.boostHandoverCb = cb;
            },
            off(type) { if (type === 'handoverChange') s.boostHandoverCb = null; }
          };
          export const netQuality = {
            on(type, cb) {
              if (s.boostThrow801) { const e = new Error('unsupported'); e.code = 801; throw e; }
              if (type === 'netSceneChange') s.boostSceneCb = cb;
              if (type === 'netQosChange') s.boostQosCb = cb;
            },
            off(type) {
              if (type === 'netSceneChange') s.boostSceneCb = null;
              if (type === 'netQosChange') s.boostQosCb = null;
            }
          };
        `,
        '@kit.RemoteCommunicationKit': `
          const s = globalThis.__wave28c;
          export const rcp = {
            createSession(config) {
              if (config && s.rcpFailConfig) throw new Error('unsupported_path_pref');
              s.rcpConfigs.push(config || null);
              return {
                close() {},
                cancel() {},
                async fetch(req) {
                  req.destination(new TextEncoder().encode('{"ok":true}').buffer);
                  return { statusCode: 200, headers: { 'content-type': 'application/json' } };
                }
              };
            },
            Request: class { constructor(url, method, headers, content) { this.url = url; this.method = method; this.headers = headers; this.content = content; } }
          };
        `,
        '@kit.BackgroundTasksKit': `
          const s = globalThis.__wave28c;
          export const backgroundTaskManager = {
            BackgroundMode: { DATA_TRANSFER: 1, AUDIO_PLAYBACK: 2, AUDIO_RECORDING: 3, VOIP: 8 },
            requestSuspendDelay(reason, cb) {
              const id = ++s.suspendSeq;
              s.suspendRequested.push({ id, reason });
              s.suspendCallbacks.set(id, cb);
              return { requestId: id, actualDelayTime: 180000 };
            },
            cancelSuspendDelay(id) { s.suspendCancelled.push(id); },
            async startBackgroundRunning(_ctx, mode, _agent) {
              if (s.bgStartGate) await s.bgStartGate;
              if (s.bgFailStart) throw new Error('bg_start_denied');
              s.bgRunningCalls.push({ mode, avActiveAtStart: s.avSessions.some((x) => x.active && !x.destroyed) });
            },
            async updateBackgroundRunning(_ctx, modes) {
              s.bgUpdatedCalls.push(modes);
            },
            async stopBackgroundRunning() { s.bgStopped++; },
            on(type, cb) { if (type === 'continuousTaskCancel') s.bgCancelCb = cb; },
            off(type) { if (type === 'continuousTaskCancel') s.bgCancelCb = null; }
          };
        `,
        '@kit.AVSessionKit': `
          const s = globalThis.__wave28c;
          export const avSession = {
            PlaybackState: { PLAYBACK_STATE_PLAY: 2 },
            async createAVSession(_ctx, tag, type) {
              if (s.avFailCreate) throw new Error('avsession_failed');
              const inst = {
                tag, type, active: false, destroyed: false, metadata: null, playbackState: null,
                async setAVMetadata(m) { this.metadata = m; },
                async setAVPlaybackState(p) { this.playbackState = p; },
                async activate() {
                  if (s.avFailActivate) throw new Error('avsession_activate_failed');
                  this.active = true;
                },
                async deactivate() { this.active = false; },
                async destroy() { this.destroyed = true; }
              };
              s.avSessions.push(inst);
              return inst;
            }
          };
        `,
        '@kit.PushKit': `
          const s = globalThis.__wave28c;
          export const pushCommon = {};
          export const pushService = {
            async getToken() {
              if (s.pushTokenThrow) { const e = new Error('no_push_entitlement'); e.code = 1000900007; throw e; }
              return s.pushToken;
            },
            receiveMessage(channel, _ability, cb) { s.pushChannels.set(channel, cb); },
            on(type, _ability, cb) { if (type === 'tokenUpdate') s.pushTokenUpdateCb = cb; },
            off(type) { if (type === 'tokenUpdate') { s.pushOffCalls++; s.pushTokenUpdateCb = null; } }
          };
          export class RemoteNotificationExtensionAbility {}
        `,
        '@kit.LiveViewKit': `
          const s = globalThis.__wave28c;
          export const liveViewManager = {
            LayoutType: { LAYOUT_TYPE_DEFAULT: -1, LAYOUT_TYPE_PROGRESS: 3, LAYOUT_TYPE_PICKUP: 4, LAYOUT_TYPE_CUSTOM: 100 },
            ExtensionType: { EXTENSION_TYPE_CAPSULE_TEXT: 2 },
            LineType: { LINE_TYPE_NORMAL_SOLID_LINE: 1 },
            IndicatorType: { INDICATOR_TYPE_UNDISPLAYED: 0 },
            CapsuleType: { CAPSULE_TYPE_TEXT: 1, CAPSULE_TYPE_TIMER: 2, CAPSULE_TYPE_PROGRESS: 3 },
            LifeCycleMode: { STOP_BY_APP: 0, AUTO_STOP_WHEN_APP_TERMINATE: 1 },
            async isLiveViewEnabled() { return s.liveSystemEnabled; },
            async startLiveView(v) { s.liveStarted.push(v); return { resultCode: 0 }; },
            async updateLiveView(v) { s.liveUpdated.push(v); return { resultCode: 0 }; },
            async stopLiveView(v) { s.liveStopped.push(v); return { resultCode: 0 }; }
          };
          export class LiveViewCardExtensionAbility {}
        `,
        '@kit.AbilityKit': `
          const s = globalThis.__wave28c;
          export const common = {};
          export const abilityAccessCtrl = {
            PermissionStatus: { GRANTED: 0, DENIED: -1, NOT_DETERMINED: 1, RESTRICTED: 2 },
            createAtManager: () => ({ getSelfPermissionStatus: () => 0 })
          };
          export const Permissions = {};
          export const bundleManager = {
            BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
            getBundleInfoForSelfSync: () => ({ name: 'com.example.persona.harmony', versionName: '1.0.0', versionCode: 1 })
          };
          export const wantAgent = {
            OperationType: { START_ABILITY: 0 },
            WantAgentFlags: { UPDATE_PRESENT_FLAG: 0 },
            async getWantAgent(info) {
              if (s.wantAgentFail) throw new Error('want_agent_failed');
              return info;
            }
          };
        `,
        '@ohos.wantAgent': 'export {};',
        '@kit.ArkTS': `
          const s = globalThis.__wave28c;
          export const url = { URL: { parseURL: (v) => new URL(v) } };
          export const util = {
            TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } },
            TextDecoder: { create: () => ({ decodeToString: (b) => new TextDecoder().decode(b) }) },
            Base64Helper: class { encodeToStringSync(b) { return Buffer.from(b).toString('base64'); } },
            generateRandomUUID: () => '11111111-1111-4111-8111-111111111111'
          };
          export const taskpool = {
            Task: class { constructor(fn, ...args) { this.fn = fn; this.args = structuredClone(args); } },
            async execute(task) {
              s.taskpoolExecutions++;
              if (s.taskpoolFail) throw new Error('taskpool_unavailable');
              await new Promise((r) => setImmediate(r));
              return task.fn(...task.args);
            }
          };
        `,
        '@kit.CoreFileKit': `
          const s = globalThis.__wave28c;
          export const fileIo = {
            OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4, READ_ONLY: 8 },
            statSync() { return { size: 0 }; },
            mkdirSync() {},
            listFileSync() { return []; },
            openSync() { return { fd: 42 }; },
            writeSync(_fd, buf) { s.recWriteSyncCalls++; return buf.byteLength || buf.length || 0; },
            async write(_fd, buf) {
              if (s.recWriteGate) await s.recWriteGate;
              await new Promise((r) => setImmediate(r));
              const copy = new Uint8Array(buf.byteLength);
              copy.set(new Uint8Array(buf));
              s.recWrites.push(copy);
              return copy.byteLength;
            },
            async fsync() { s.recFsyncCalls++; },
            fsyncSync() { s.recFsyncCalls++; },
            async close() { s.recCloseCalls++; },
            closeSync() { s.recCloseCalls++; }
          };
        `,
        '@kit.AudioKit': `
          const s = globalThis.__wave28c;
          export const audio = {
            AudioChannel: { CHANNEL_1: 1 },
            AudioSampleFormat: { SAMPLE_FORMAT_S16LE: 16 },
            AudioEncodingType: { ENCODING_TYPE_RAW: 0 },
            SourceType: { SOURCE_TYPE_MIC: 0, SOURCE_TYPE_VOICE_COMMUNICATION: 7 },
            AudioState: { STATE_RUNNING: 2, STATE_STOPPED: 3 },
            DeviceType: { BLUETOOTH_SCO: 7 },
            getAudioManager: () => ({ getStreamManager: () => ({ isAcousticEchoCancelerSupported: () => false }) }),
            async createAudioCapturer() {
              return {
                state: 1,
                on(ev, cb) { if (ev === 'readData') s.recCapturerReadCb = cb; },
                off(ev) { if (ev === 'readData') s.recCapturerReadCb = null; },
                async start() { this.state = 2; },
                async stop() { this.state = 3; },
                async release() { this.state = 4; }
              };
            }
          };
        `,
        '@kit.CoreSpeechKit': 'export const speechRecognizer = {}; export const textToSpeech = {};',
        '@kit.BasicServicesKit': 'export const deviceInfo = { osFullName: "HarmonyOS 7", sdkApiVersion: 26 };',
        '@kit.LocalizationKit': 'export const i18n = { getSystemLanguage: () => "en-US" };',
        '@kit.PerformanceAnalysisKit': 'export const hilog = { debug(){}, info(){}, warn(){}, error(){} };',
        '@kit.CryptoArchitectureKit': 'export const cryptoFramework = {};',
        '@kit.DeviceCertificateKit': 'export const cert = {};',
        '@kit.AssetStoreKit': 'export const asset = { Tag: {}, Accessibility: {}, AuthType: {}, SyncType: {}, ReturnType: {}, ConflictResolution: {}, async add(){}, async query(){return [];}, async remove(){} };',
        '@kit.ArkData': 'export const relationalStore = {}; export const preferences = {};'
      };
      return { format: 'module', shortCircuit: true, source: map[kit] || 'export {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1')
        .replace(/^@Concurrent\s*$/gm, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { CoreAgentListAdapter, clearAgentListSortCaches } = await import('../entry/src/main/ets/core/AgentListAdapter.ts');
const { NativeNetResilience, classifyNetBearers, resolveRcpSessionPathPreference } = await import('../entry/src/main/ets/platform/NativeNetResilience.ets');
const { NativeBackgroundContinuity } = await import('../entry/src/main/ets/platform/NativeBackgroundContinuity.ets');
const { NativePushKit, parsePushPayload } = await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { default: PersonaRemoteNotificationAbility } = await import('../entry/src/main/ets/push/PersonaRemoteNotificationAbility.ets');
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { default: PersonaLiveViewCardAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');
const { AudioWriteQueue, NativeRecording } = await import('../entry/src/main/ets/platform/NativeRecording.ets');
const { packTranscriptSnapshot } = await import('../entry/src/main/ets/platform/TranscriptSnapshotWorker.ets');
const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');
const { HubTransport, EndpointConfig } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { SshTunnel, SshConfiguration } = await import('../entry/src/main/ets/models/SshTunnel.ets');

// ---------------------------------------------------------------------------
// 1. TranscriptReducer.items caching + invalidation + snapshot immutability
// ---------------------------------------------------------------------------
test('TranscriptReducer.items caches sorted array by contentVersion, invalidates on mutation, and keeps snapshot isolated', () => {
  const reducer = new TranscriptReducer();
  reducer.apply({
    history: 'h1',
    toSeq: 2,
    backlog: true,
    items: [
      { id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'second' },
      { id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'first' }
    ]
  });

  const firstRead = reducer.items;
  const secondRead = reducer.items;
  assert.strictEqual(firstRead, secondRead, 'repeat items reads must return the cached sorted array');
  assert.equal(Object.isFrozen(firstRead), true, 'cached items array must be frozen against external mutation');
  assert.deepEqual(firstRead.map((i) => i.seq), [1, 2]);

  // Identical no-op merge keeps contentVersion and cache identity intact.
  const versionBefore = reducer.contentVersion;
  reducer.apply({
    history: 'h1',
    toSeq: 2,
    items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'first' }]
  });
  assert.equal(reducer.contentVersion, versionBefore);
  assert.strictEqual(reducer.items, firstRead);

  // Snapshot returns deep clones so mutating snapshot items cannot corrupt reducer cache.
  const snap = reducer.snapshot();
  snap.items[0].text = 'mutated-snapshot';
  assert.equal(reducer.items[0].text, 'first');

  // New item invalidates cache and produces newly sorted array.
  reducer.apply({
    history: 'h1',
    fromSeq: 2,
    toSeq: 3,
    items: [{ id: '3#0', seq: 3, role: 'assistant', kind: 'text', text: 'third' }]
  });
  const thirdRead = reducer.items;
  assert.notStrictEqual(thirdRead, firstRead);
  assert.deepEqual(thirdRead.map((i) => i.seq), [1, 2, 3]);
  assert.strictEqual(reducer.items, thirdRead);

  // Replace invalidates cache cleanly.
  reducer.replace([{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'replaced' }], 'h2', 1, false);
  const replacedRead = reducer.items;
  assert.notStrictEqual(replacedRead, thirdRead);
  assert.equal(replacedRead.length, 1);
  assert.equal(replacedRead[0].text, 'replaced');
});

// ---------------------------------------------------------------------------
// 2. ResourceRow.data() memoization + invalidation + mutation safety
// ---------------------------------------------------------------------------
test('ResourceRow.data() memoizes JSON.parse, auto-invalidates on raw change, and isolates caller mutations', () => {
  const realParse = JSON.parse;
  let parseCount = 0;
  JSON.parse = (...args) => {
    parseCount++;
    return realParse(...args);
  };
  try {
    const row = new ResourceRow('s1', 'Agent 1', 'session');
    row.raw = JSON.stringify({ state: 'working', work: { just_finished: true, count: 2 }, tags: ['a', 'b'] });

    const d1 = row.data();
    assert.equal(parseCount, 1);
    for (let i = 0; i < 40; i++) {
      const di = row.data();
      assert.equal(di.state, 'working');
    }
    assert.equal(parseCount, 1, 'repeated data() calls must not re-run JSON.parse');

    // In-place top-level and nested mutations MUST NOT corrupt the memoized cache.
    d1.state = 'corrupted';
    d1.work.just_finished = false;
    d1.tags.push('z');
    const d2 = row.data();
    assert.equal(d2.state, 'working');
    assert.equal(d2.work.just_finished, true);
    assert.deepEqual(d2.tags, ['a', 'b']);
    assert.equal(parseCount, 1);

    // Zero-copy readData() reuses the same cached object.
    assert.strictEqual(row.readData(), row.readData());
    assert.equal(parseCount, 1);

    // Mutating row.raw invalidates memoized cache automatically.
    row.raw = JSON.stringify({ state: 'idle', work: { just_finished: false } });
    const d3 = row.data();
    assert.equal(parseCount, 2);
    assert.equal(d3.state, 'idle');
    assert.equal(d3.work.just_finished, false);

    // ResourceRow.from pre-populates cache (0 JSON.parse calls), strips undefined keys like JSON, and omits cache fields from JSON.stringify(row).
    parseCount = 0;
    const source = { id: 's2', title: 'T', state: 'unread', omitted: undefined, work: { just_finished: true } };
    const fromRow = ResourceRow.from(source, 'session');
    source.state = 'mutated-source';
    source.work.just_finished = false;
    assert.equal(fromRow.data().state, 'unread');
    assert.equal(fromRow.data().work.just_finished, true);
    assert.equal(Wire.has(fromRow.data(), 'omitted'), false, 'undefined keys must be omitted for JSON round-trip parity');
    assert.equal(parseCount, 0, 'ResourceRow.from should populate parsed cache without calling JSON.parse');
    const serializedKeys = Object.keys(realParse(JSON.stringify(fromRow)));
    assert.equal(serializedKeys.some((k) => k.toLowerCase().includes('cache')), false);
  } finally {
    JSON.parse = realParse;
  }
});

// ---------------------------------------------------------------------------
// 3. CoreAgentListAdapter call-count optimization & LRU cache
// ---------------------------------------------------------------------------
test('CoreAgentListAdapter avoids redundant NAPI round-trips via single-pass shortcuts and LRU caching', () => {
  let coreCalls = 0;
  globalThis.__wave28cCoreSort = (raw) => {
    coreCalls++;
    const req = JSON.parse(raw);
    const ids = req.sessions.map((s) => s.session_id);
    const workingCount = req.sessions.filter((s) => s.state === 'working').length;
    const needsCount = req.sessions.filter((s) => s.state === 'needs_you').length;
    const filtered = req.settings.quick === 'needsYou'
      ? req.sessions.filter((s) => s.state === 'needs_you').map((s) => s.session_id)
      : req.settings.quick === 'working'
        ? req.sessions.filter((s) => s.state === 'working').map((s) => s.session_id)
        : ids;
    return JSON.stringify({
      counts: { needsYou: needsCount, working: workingCount, unread: 0, agentIntroducedUnread: 0 },
      filter_counts: { needsYou: needsCount, working: workingCount, unread: 0, backgroundWaiting: 0 },
      groups: filtered.length ? [{ id: 'state/working', title: 'Working', rows: filtered, visible_rows: filtered, folded: false }] : [],
      rows: filtered.map((id) => ({ id })),
      quiet_title: filtered.length ? '空闲的空间' : null,
      unread_shown: [],
      filtered
    });
  };

  const adapter = new CoreAgentListAdapter();
  const makeInput = (quick, rows) => ({
    includeSourceFilters: true,
    rows,
    history: false,
    grouping: 'state',
    quick,
    machineFilter: '',
    query: '',
    reading: false,
    kept: [],
    machines: [{ id: 'm1', name: 'Studio' }],
    coreSettings: { include_filter_counts: true },
    preferencesFor: () => ({ pinsSpaces: [], pinsSessions: [], mutesSpaces: [], mutesSessions: [], mutesAllowed: [] }),
    machineIdentity: () => 'm1',
    machineName: () => 'Studio'
  });

  const rows = [
    { id: 's1', raw: { session_id: 's1', machine_id: 'm1', state: 'working', pane_id: 'herdr:p1' }, source: {} },
    { id: 's2', raw: { session_id: 's2', machine_id: 'm1', state: 'working', pane_id: 'botmux:p2' }, source: {} }
  ];

  // First call with quick='all' -> 1 core pass
  const pAll1 = adapter.project(makeInput('all', rows));
  assert.equal(coreCalls, 1);
  assert.equal(pAll1.filter_counts.terminal, 1);
  assert.equal(pAll1.filter_counts.feishu, 1);

  // Repeat identical projection -> 0 additional core calls (cache hit)
  pAll1.groups.push({ id: 'mutated', title: '', rows: [], visible_rows: [], folded: false });
  const pAll2 = adapter.project(makeInput('all', rows));
  assert.equal(coreCalls, 1, 'identical projection must hit LRU cache');
  assert.equal(pAll2.groups.length, 1, 'cached projection must be isolated from caller mutation');

  // Empty quick bucket (needsYou === 0) -> reuses cached base, skips 2nd pass, AND clears quiet_title & rows!
  const pNeeds = adapter.project(makeInput('needsYou', rows));
  assert.equal(coreCalls, 1, 'empty quick bucket must skip 2nd core call');
  assert.deepEqual(pNeeds.groups, []);
  assert.deepEqual(pNeeds.filtered, []);
  assert.equal(pNeeds.quiet_title, null, 'empty quick bucket must reset quiet_title to null');
  assert.deepEqual(pNeeds.rows, [], 'empty quick bucket must reset rows to []');

  // Switching to terminal source filter reuses cached base -> only 1 new core call instead of 2!
  const pTerm = adapter.project(makeInput('terminal', rows));
  assert.equal(coreCalls, 2);
  assert.deepEqual(pTerm.filtered, ['s1']);

  // Empty sourceFilter bucket routes through core sort so counts are zeroed accurately (no stale base.counts!)
  const onlyTermRows = [
    { id: 't1', raw: { session_id: 't1', machine_id: 'm1', state: 'working', pane_id: 'herdr:p1' }, source: {} }
  ];
  const pEmptyFeishu = adapter.project(makeInput('feishu', onlyTermRows));
  assert.equal(pEmptyFeishu.counts.working, 0, 'empty sourceFilter must zero counts via core sort');
  assert.equal(pEmptyFeishu.quiet_title, null);
  assert.deepEqual(pEmptyFeishu.rows, []);

  // clearAgentListSortCaches() flushes tracked adapter caches on memory pressure
  const beforeClearCalls = coreCalls;
  clearAgentListSortCaches();
  adapter.project(makeInput('all', rows));
  assert.equal(coreCalls, beforeClearCalls + 1, 'clearAgentListSortCaches must evict cached sort results');

  // Source filter matching ALL rows skips 2nd core call completely (1 total on cold adapter!)
  adapter.clearCache();
  coreCalls = 0;
  const allTermRows = [
    { id: 't1', raw: { session_id: 't1', machine_id: 'm1', state: 'working', pane_id: 'herdr:p1' }, source: {} },
    { id: 't2', raw: { session_id: 't2', machine_id: 'm1', state: 'working', pane_id: 'tmux:p2' }, source: {} }
  ];
  const pAllTerm = adapter.project(makeInput('terminal', allTermRows));
  assert.equal(coreCalls, 1, 'when source filter selects all rows, skip redundant 2nd core call');
  assert.deepEqual(pAllTerm.filtered, ['t1', 't2']);
});

// ---------------------------------------------------------------------------
// 4. TranscriptSnapshotWorker + TranscriptModel async off-thread persistence
// ---------------------------------------------------------------------------
test('TranscriptSnapshotWorker offloads boundedTranscriptCache via taskpool with safe fallback and flush await', async () => {
  sdkState.taskpoolExecutions = 0;
  sdkState.taskpoolFail = false;

  const snap = {
    items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'hello' }],
    covered: 1,
    history: 'h-taskpool',
    hasMore: false,
    loadedOnce: true
  };
  const encoded = await packTranscriptSnapshot(snap);
  assert.equal(sdkState.taskpoolExecutions, 1);
  assert.equal(JSON.parse(encoded).history, 'h-taskpool');

  // Safe fallback if taskpool throws
  sdkState.taskpoolFail = true;
  const fallback = await packTranscriptSnapshot(snap);
  assert.equal(JSON.parse(fallback).history, 'h-taskpool');
  sdkState.taskpoolFail = false;

  // Wire into TranscriptModel and verify flush() awaits async off-thread pack before resolving.
  const writes = [];
  const prevPacker = TranscriptModel.snapshotPacker;
  TranscriptModel.snapshotPacker = packTranscriptSnapshot;
  try {
    const model = new TranscriptModel(
      { machine: 'm1', session: 's1', id: 's1' },
      { async call() { return { items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'hi' }], history: 'h1', to_seq: 1, has_more: false }; }, transport: { send() {} } },
      { async get() { return ''; }, async put(_k, v) { writes.push(JSON.parse(v)); } },
      'k1',
      () => {},
      () => {}
    );
    await model.latest();
    await model.flush();
    assert.equal(writes.length, 1);
    assert.equal(writes[0].history, 'h1');
    assert.equal(writes[0].items.length, 1);
  } finally {
    TranscriptModel.snapshotPacker = prevPacker;
  }
});

// ---------------------------------------------------------------------------
// 5. NativeNetResilience + SshTunnel.probeDirectNow + HubTransport RCP path preference
// ---------------------------------------------------------------------------
test('NativeNetResilience reacts to Wi-Fi <-> 5G transitions, NetworkBoostKit handovers, and graceful 801 fallback', () => {
  sdkState.netListeners.clear();
  sdkState.netRegistered = 0;
  sdkState.netUnregistered = 0;
  sdkState.boostThrow801 = false;

  assert.equal(classifyNetBearers([1]), 'wifi');
  assert.equal(classifyNetBearers([0]), 'cellular');
  assert.equal(classifyNetBearers([3]), 'ethernet');
  assert.equal(classifyNetBearers([2]), 'other');
  assert.equal(classifyNetBearers([]), 'none');
  assert.equal(resolveRcpSessionPathPreference('frequentHandover', 'wifi', true), 'mptcp');
  assert.equal(resolveRcpSessionPathPreference('weakSignal', 'wifi', true), 'cellular-if-could');
  assert.equal(resolveRcpSessionPathPreference('normal', 'wifi', true), 'auto');

  const resilience = new NativeNetResilience();
  resilience.setCoalesceMs(0);
  const events = [];
  const unsub = resilience.subscribe((ev) => events.push(ev));
  resilience.start();
  assert.equal(sdkState.netRegistered, 1);
  assert.equal(resilience.boostAvailable, true);

  // The initial capabilities event must publish the bearer even when availability arrived first.
  sdkState.netListeners.get('netAvailable')({ netId: 10 });
  assert.equal(events.at(-1).bearer, 'none');
  sdkState.netListeners.get('netCapabilitiesChange')({ netCap: { bearerTypes: [1] } });
  assert.equal(resilience.bearer, 'wifi');
  assert.equal(events.at(-1).bearer, 'wifi');
  assert.equal(events.at(-1).shouldProbeDirect, true);

  // Wi-Fi -> 5G transition triggers immediate reconnect + direct-route probe
  sdkState.netListeners.get('netCapabilitiesChange')({ netCap: { bearerTypes: [0] } });
  const bearerEvent = events.at(-1);
  assert.equal(bearerEvent.kind, 'bearer_change');
  assert.equal(bearerEvent.previousBearer, 'wifi');
  assert.equal(bearerEvent.bearer, 'cellular');
  assert.equal(bearerEvent.shouldReconnect, true);
  assert.equal(bearerEvent.shouldProbeDirect, true);

  // NetworkBoostKit handoverComplete triggers immediate reconnect + probe
  sdkState.boostHandoverCb({ handoverComplete: { pathTypeChanged: true, reEstAction: 1 } });
  const handoverEv = events.at(-1);
  assert.equal(handoverEv.kind, 'handover_complete');
  assert.equal(handoverEv.shouldReconnect, true);
  assert.equal(handoverEv.shouldProbeDirect, true);
  assert.equal(resilience.handoverCount, 1);

  // NetworkBoostKit scene change updates preferred RCP path
  sdkState.boostSceneCb([{ scene: 'frequentHandover' }]);
  assert.equal(resilience.preferredPath, 'mptcp');

  unsub();
  resilience.stop();
  assert.equal(sdkState.netUnregistered, 1);

  // Graceful fallback when NetworkBoostKit throws 801 (emulator / unsupported device)
  sdkState.boostThrow801 = true;
  const fallbackResilience = new NativeNetResilience();
  fallbackResilience.start();
  assert.equal(fallbackResilience.started, true);
  assert.equal(fallbackResilience.boostAvailable, false);
  fallbackResilience.stop();
  sdkState.boostThrow801 = false;
});

test('SshTunnel.probeDirectNow triggers immediate direct reachability check instead of 120s poll', async () => {
  const tunnel = new SshTunnel();
  tunnel.initialize({});
  const cfg = new SshConfiguration();
  cfg.enabled = true;
  cfg.sshHost = 'ssh.test';
  cfg.sshPort = 22;
  cfg.username = 'alice';
  cfg.hostKey = 'SHA256:' + 'A'.repeat(43);
  cfg.deviceIdentity = true;
  cfg.routePolicy = 'fallback';
  cfg.forwardHost = '127.0.0.1';
  cfg.forwardPort = 18660;
  const fakeClient = {
    profile: { id: 'p1', baseUrl: 'https://hub.test:8443/', pin: 'B'.repeat(43) },
    demo: false,
    scope: () => 'p1:m1',
    connectionGeneration: () => 1,
    owns: () => true,
    viewRevision: () => 0,
    pairingRevision: () => 0,
    async loadView() { return JSON.stringify(cfg); }
  };
  await tunnel.bind(fakeClient);
  // Inject a valid lease without requiring vault crypto
  tunnel.lease = { id: 'lease-1', host: '127.0.0.1', port: 44556, username: 'u', password: 'p', isCurrent: () => true };

  let checks = 0;
  let restored = 0;
  tunnel.watchDirect(async () => { checks++; return 'https://hub.test:8443/'; }, () => { restored++; return true; });
  assert.equal(checks, 0, '120s timer should not have fired yet');

  const ok = await tunnel.probeDirectNow();
  assert.equal(ok, true);
  assert.equal(checks, 1, 'probeDirectNow must run immediately without waiting 120s');
  assert.equal(restored, 1);
  tunnel.stop();
});

test('HubTransport applies API 26 rcp.sessionPathPreference safely with proxy guard and fallback', async () => {
  sdkState.rcpConfigs = [];
  sdkState.rcpFailConfig = false;
  HubTransport.setSessionPathPreference('mptcp');
  assert.equal(HubTransport.getSessionPathPreference(), 'mptcp');

  const direct = new HubTransport(new EndpointConfig('https://hub.test/', 'hub1', 'tok', ''));
  await direct.request('/api/v1/health');
  assert.deepEqual(sdkState.rcpConfigs[0], { sessionPathPreference: 'mptcp' });

  // Fallback to default createSession() when sessionPathPreference config throws
  sdkState.rcpFailConfig = true;
  await direct.request('/api/v1/health');
  assert.equal(sdkState.rcpConfigs[1], null);
  sdkState.rcpFailConfig = false;

  // Proxy requests never override loopback proxy path preference
  const proxy = { host: '127.0.0.1', port: 44556, username: 'u', password: 'p', isCurrent: () => true };
  const proxied = new HubTransport(new EndpointConfig('https://hub.test/', 'hub1', 'tok', 'A'.repeat(43), '', [], proxy));
  await proxied.request('/api/v1/health');
  assert.equal(sdkState.rcpConfigs[2], null);

  HubTransport.setSessionPathPreference('auto');
});

// ---------------------------------------------------------------------------
// 6. NativeBackgroundContinuity: suspend delay & continuous task + AVSession lifecycle
// ---------------------------------------------------------------------------
test('NativeBackgroundContinuity runs suspend delay with guaranteed cancel and pairs AVSession before AUDIO_PLAYBACK / VOIP', async () => {
  sdkState.suspendRequested = [];
  sdkState.suspendCancelled = [];
  sdkState.bgRunningCalls = [];
  sdkState.bgUpdatedCalls = [];
  sdkState.bgStopped = 0;
  sdkState.avSessions = [];
  sdkState.avFailCreate = false;

  const continuity = new NativeBackgroundContinuity();
  continuity.initialize({});

  // Normal suspend delay lifecycle: request -> work -> cancel once
  let ranWork = false;
  await continuity.runWithSuspendDelay('persona_bg_flush', async () => {
    ranWork = true;
    assert.equal(sdkState.suspendRequested.length, 1);
    assert.equal(sdkState.suspendCancelled.length, 0);
  });
  assert.equal(ranWork, true);
  assert.equal(sdkState.suspendCancelled.length, 1);
  assert.equal(sdkState.suspendCancelled[0], sdkState.suspendRequested[0].id);

  // Throwing work STILL cancels suspend delay cleanly in finally
  await assert.rejects(
    continuity.runWithSuspendDelay('failing_flush', async () => { throw new Error('flush_boom'); }),
    /flush_boom/
  );
  assert.equal(sdkState.suspendCancelled.length, 2);

  // AUDIO_PLAYBACK creates & activates AVSession BEFORE startBackgroundRunning
  const okPlayback = await continuity.acquireContinuousTask('play:1', 'audio_playback', 'Meeting playback');
  assert.equal(okPlayback, true);
  assert.equal(continuity.continuousRunning, true);
  assert.equal(continuity.avSessionActive, true);
  assert.equal(sdkState.bgRunningCalls[0].avActiveAtStart, true, 'AVSession must be active BEFORE startBackgroundRunning');
  assert.equal(sdkState.avSessions[0].type, 'audio');

  // Co-acquiring DATA_TRANSFER updates continuous task cleanly without stopping
  const okUpload = await continuity.acquireContinuousTask('upload:1', 'data_transfer', 'Uploading');
  assert.equal(okUpload, true);
  assert.equal(continuity.hasActiveMode('audio_playback'), true);
  assert.equal(continuity.hasActiveMode('data_transfer'), true);
  assert.equal(sdkState.bgUpdatedCalls.length, 1);

  // Releasing playback keeps DATA_TRANSFER alive and destroys AVSession
  await continuity.releaseContinuousTask('play:1');
  assert.equal(continuity.hasActiveMode('audio_playback'), false);
  assert.equal(continuity.hasActiveMode('data_transfer'), true);
  assert.equal(continuity.avSessionActive, false);
  assert.equal(sdkState.avSessions[0].destroyed, true);

  // Releasing last lease stops continuous running
  await continuity.releaseContinuousTask('upload:1');
  assert.equal(continuity.continuousRunning, false);
  assert.equal(sdkState.bgStopped, 1);

  // VOIP creates voice_call AVSession and handles OS cancel callback cleanly
  const cancelledEvents = [];
  continuity.onTaskCancelled((reason, active) => cancelledEvents.push({ reason, active }));
  assert.equal(await continuity.acquireContinuousTask('voice:1', 'voip', 'Voice call'), true);
  assert.equal(sdkState.avSessions.at(-1).type, 'voice_call');
  sdkState.bgCancelCb({ reason: 13 });
  assert.equal(continuity.continuousRunning, false);
  assert.equal(cancelledEvents.length, 1);
  assert.equal(cancelledEvents[0].reason, 13);

  await continuity.stopAll();
});

// ---------------------------------------------------------------------------
// 7. NativePushKit + PersonaRemoteNotificationAbility
// ---------------------------------------------------------------------------
test('NativePushKit registers channels, updates registration state, handles unsigned fallback, and parses push payloads', async () => {
  sdkState.pushChannels.clear();
  sdkState.pushTokenThrow = false;
  sdkState.pushToken = 'hms-push-token-xyz';
  sdkState.pushOffCalls = 0;

  // Push without Hub registerToken keeps registered=false (no false-positive hasPushRoute!)
  const push = new NativePushKit();
  const registrationEvents = [];
  const received = [];
  const okWithoutHub = await push.initialize({}, {
    onRegistrationChange: (reg, tok) => registrationEvents.push({ reg, tok }),
    onMessage: (msg) => received.push(msg)
  });
  assert.equal(okWithoutHub, false, 'local token alone without Hub registerToken must NOT mark push route registered');
  assert.equal(push.registered, false);
  assert.equal(push.status, 'token_ready');
  assert.equal(push.token, 'hms-push-token-xyz');
  assert.deepEqual([...sdkState.pushChannels.keys()].sort(), ['BACKGROUND', 'DEFAULT', 'IM', 'VoIP']);
  assert.deepEqual(registrationEvents.at(-1), { reg: false, tok: 'hms-push-token-xyz' });

  // Hub registration failing keeps registered=false; succeeding flips registered=true
  assert.equal(await push.registerWithHub(async () => false), false);
  assert.equal(push.registered, false);
  assert.equal(await push.registerWithHub(async (tok) => tok === 'hms-push-token-xyz'), true);
  assert.equal(push.registered, true);
  assert.equal(push.status, 'registered');
  assert.deepEqual(registrationEvents.at(-1), { reg: true, tok: 'hms-push-token-xyz' });

  // Incoming IM message dispatches cleanly
  sdkState.pushChannels.get('IM')({
    type: 'IM',
    data: JSON.stringify({ type: 'fleet', fleet: { phase: 'needsYou', needsYou: 1 }, machine: 'm1', session: 's1' })
  });
  assert.equal(received.length, 1);
  assert.equal(received[0].channel, 'IM');
  assert.equal(received[0].kind, 'fleet');
  assert.equal(received[0].fleet.needsYou, 1);

  // Unsigned / emulator build fallback when getToken() throws
  sdkState.pushTokenThrow = true;
  const okFallback = await push.refreshToken();
  assert.equal(okFallback, false);
  assert.equal(push.registered, false);
  assert.equal(push.status, 'unavailable');
  assert.deepEqual(registrationEvents.at(-1), { reg: false, tok: '' });

  // Malformed payload never throws
  const bad = parsePushPayload('BACKGROUND', { type: 'BACKGROUND', data: '{broken-json' });
  assert.equal(bad.channel, 'BACKGROUND');
  assert.equal(bad.fleet, undefined);

  // RemoteNotificationExtensionAbility reads localized fallback strings via resourceManager
  const ext = new PersonaRemoteNotificationAbility();
  ext.context = {
    resourceManager: {
      getStringByNameSync(name) {
        if (name === 'push_remote_notification_title') return 'Localized Persona';
        if (name === 'push_remote_notification_body') return 'Localized update body';
        return '';
      }
    }
  };
  const fallbackContent = await ext.onReceiveMessage({ id: 0, type: 'ALERT', data: '{}' });
  assert.equal(fallbackContent.title, 'Localized Persona');
  assert.equal(fallbackContent.text, 'Localized update body');

  const content = await ext.onReceiveMessage({
    id: 1,
    type: 'ALERT',
    data: JSON.stringify({ title: 'Agent waiting', body: 'Approve bash command', machine: 'mac-1', session: 'sess-9' })
  });
  assert.equal(content.title, 'Agent waiting');
  assert.equal(content.text, 'Approve bash command');
  assert.equal(content.wantAgent.abilityName, 'EntryAbility');
  assert.equal(content.wantAgent.parameters.machine, 'mac-1');
  assert.equal(content.wantAgent.parameters.session, 'sess-9');

  push.shutdown();
  assert.equal(sdkState.pushOffCalls, 1);
});

// ---------------------------------------------------------------------------
// 8. API 26 Custom LiveView (LAYOUT_TYPE_CUSTOM = 100) + Recording LiveView + Grace Window
// ---------------------------------------------------------------------------
test('NativeLiveView supports API 26 LAYOUT_TYPE_CUSTOM, Recording LiveView, PersonaLiveViewCardAbility, and grace window', async () => {
  sdkState.liveStarted = [];
  sdkState.liveUpdated = [];
  sdkState.liveStopped = [];
  sdkState.liveSystemEnabled = true;

  const lv = new NativeLiveView();
  await lv.setEnabled(true);
  lv.setBackgroundGraceMs(40);
  const okFleet = await lv.publishSample('needsYou', 1_700_000_000_000);
  assert.equal(okFleet, true);
  assert.equal(sdkState.liveStarted.length, 1);
  const fleetPayload = sdkState.liveStarted[0];
  assert.equal(fleetPayload.id, FLEET_LIVE_VIEW_ID);
  assert.equal(fleetPayload.liveViewData.primary.layoutData.layoutType, 100, 'API 26 must use LAYOUT_TYPE_CUSTOM = 100');
  assert.equal(fleetPayload.liveViewData.primary.layoutData.abilityName, LIVE_VIEW_CARD_ABILITY_NAME);

  // PersonaLiveViewCardAbility binds Strings to extension resourceManager and renders into pages/LiveViewCardPage
  sdkState.stringsBound = [];
  const cardAbility = new PersonaLiveViewCardAbility();
  const mockRm = { tag: 'liveview-rm' };
  cardAbility.context = { resourceManager: mockRm };
  const cardInfo = cardAbility.onRender({
    ...fleetPayload.liveViewData.primary.layoutData.abilityParameters,
    'ohos.extra.param.key.fontColor': '#FFFFFFFF'
  });
  assert.equal(sdkState.stringsBound.includes(mockRm), true, 'PersonaLiveViewCardAbility.onRender must bind Strings');
  assert.equal(cardInfo.pagePath, 'pages/LiveViewCardPage');
  assert.equal(cardInfo.storage.get('mode'), 'fleet');
  assert.equal(cardInfo.storage.get('fontColor'), '#FFFFFFFF');

  // Independent Recording LiveView (id = 7002) with timer capsule + topic
  const okRec = await lv.startOrUpdateRecording({
    phase: 'recording',
    recordingId: 'rec-1',
    topic: 'Weekly Sync',
    statusText: 'Listening',
    startedAtMs: 1_700_000_000_000,
    elapsedMs: 12000,
    participantMode: true
  }, 1_700_000_012_000);
  assert.equal(okRec, true);
  assert.equal(lv.recordingActive, true);
  const recPayload = sdkState.liveStarted[1];
  assert.equal(recPayload.id, RECORDING_LIVE_VIEW_ID);
  assert.equal(recPayload.liveViewData.capsule.type, 2, 'recording capsule must use timer');
  assert.equal(recPayload.liveViewData.primary.layoutData.abilityParameters.mode, 'recording');
  assert.equal(recPayload.liveViewData.primary.layoutData.abilityParameters.topic, 'Weekly Sync');

  // Grace window keeps Fleet LiveView alive briefly on background and cancels teardown on quick return
  lv.setForeground(false, false, false);
  assert.equal(lv.active, true, 'grace window keeps LiveView alive on immediate background');
  assert.equal(lv.recordingActive, true, 'recording LiveView survives background');
  lv.setForeground(true);
  await new Promise((r) => setTimeout(r, 60));
  assert.equal(lv.active, true, 'returning to foreground within grace window cancels teardown');

  // Background without returning tears down Fleet LiveView after grace expires, keeping Recording LiveView alive
  lv.setForeground(false, false, false);
  await new Promise((r) => setTimeout(r, 70));
  assert.equal(lv.active, false, 'Fleet LiveView stops cleanly after grace expires without push route');
  assert.equal(lv.recordingActive, true, 'Recording LiveView remains active independently');

  await lv.stopRecording();
  assert.equal(lv.recordingActive, false);
  await lv.stopNow();
});

// ---------------------------------------------------------------------------
// 9. NativeRecording non-blocking async AudioWriteQueue (zero writeSync on readData)
// ---------------------------------------------------------------------------
test('AudioWriteQueue and NativeRecording stream PCM frames asynchronously without fileIo.writeSync and drain before finalize', async () => {
  // Unit test AudioWriteQueue directly: buffer copy isolation, coalescing, full drain, backpressure failure
  const writtenChunks = [];
  const failures = [];
  let releaseFirst;
  const firstGate = new Promise((r) => { releaseFirst = r; });
  let callIndex = 0;
  const queue = new AudioWriteQueue(async (buf) => {
    const idx = callIndex++;
    if (idx === 0) await firstGate;
    writtenChunks.push(new Uint8Array(buf));
    return buf.byteLength;
  }, (reason) => failures.push(reason), 8192);

  const b1 = new Uint8Array([1, 2, 3, 4]);
  const b2 = new Uint8Array([5, 6, 7, 8]);
  const b3 = new Uint8Array([9, 10, 11, 12]);
  assert.equal(queue.enqueue(b1.buffer), true);
  // Mutate caller buffer immediately after enqueue — copy must isolate queued audio!
  b1.fill(0xff);
  assert.equal(queue.enqueue(b2.buffer), true);
  assert.equal(queue.enqueue(b3.buffer), true);
  releaseFirst();
  const totalBytes = await queue.drain();
  assert.equal(totalBytes, 12);
  assert.equal(failures.length, 0);
  // b2 + b3 were coalesced into a single batch write while b1 was in flight -> 2 write calls for 3 chunks!
  assert.equal(queue.totalWriteCalls, 2);
  const merged = Buffer.concat(writtenChunks.map((c) => Buffer.from(c)));
  assert.deepEqual([...merged], [1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12]);

  // Backpressure ceiling triggers clean failure
  const bpFailures = [];
  const bpQueue = new AudioWriteQueue(() => new Promise(() => {}), (r) => bpFailures.push(r), 4096);
  assert.equal(bpQueue.enqueue(new ArrayBuffer(2048)), true);
  assert.equal(bpQueue.enqueue(new ArrayBuffer(4096)), false);
  assert.deepEqual(bpFailures, ['recording_write_failed']);

  // End-to-end NativeRecording.start() -> readData -> stop(): ZERO writeSync calls, onSamples fires ONLY AFTER disk write!
  sdkState.recWrites = [];
  sdkState.recWriteSyncCalls = 0;
  sdkState.recFsyncCalls = 0;
  sdkState.recCloseCalls = 0;
  let releaseDiskWrite;
  sdkState.recWriteGate = new Promise((r) => { releaseDiskWrite = r; });
  const rec = new NativeRecording();
  await rec.initialize({ filesDir: '/tmp/test-rec' });
  const recId = '11111111-1111-4111-8111-111111111111';
  const limits = [];
  const reportedSamples = [];
  await rec.start({ filesDir: '/tmp/test-rec' }, recId, (r) => limits.push(r), false, (samples) => reportedSamples.push(samples));
  const frameA = new Uint8Array(640).fill(7);
  const frameB = new Uint8Array(640).fill(9);
  sdkState.recCapturerReadCb(frameA.buffer);
  sdkState.recCapturerReadCb(frameB.buffer);
  assert.equal(sdkState.recWriteSyncCalls, 0, 'readData must NEVER invoke synchronous fileIo.writeSync');
  assert.deepEqual(reportedSamples, [], 'onSamples MUST NOT fire before async fileIo.write flushes bytes to disk');
  releaseDiskWrite();
  sdkState.recWriteGate = null;
  await new Promise((r) => setTimeout(r, 15));
  assert.equal(reportedSamples.at(-1), 640, 'onSamples must advance to 640 samples (1280 bytes) right after disk flush');
  const stopped = await rec.stop();
  assert.equal(limits.length, 0);
  assert.equal(stopped.bytes, 1280);
  assert.equal(sdkState.recWriteSyncCalls, 0);
  assert.equal(sdkState.recFsyncCalls, 1);
  assert.equal(sdkState.recCloseCalls, 1);
  const diskBytes = sdkState.recWrites.reduce((acc, chunk) => acc + chunk.byteLength, 0);
  assert.equal(diskBytes, 1280);
});

// ---------------------------------------------------------------------------
// 10. Source guards (zero setDataSync, Repeat templates, EntryAbility hooks, module.json5, 4-locale parity)
// ---------------------------------------------------------------------------
test('Updated UI/store files have zero setDataSync, stable ForEach keys, Repeat templates, EntryAbility wiring, and 4-locale parity', () => {
  const readEts = (rel) => readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');

  // Zero setDataSync in updated files
  for (const rel of [
    'components/MarkdownText.ets',
    'models/SavedPromptsStore.ets',
    'components/NativeImageInspectorSheet.ets'
  ]) {
    const src = readEts(rel);
    assert.equal(src.includes('setDataSync('), false, `${rel} must use async setData(), not setDataSync()`);
    assert.ok(src.includes('.setData('), `${rel} must call async pasteboard setData()`);
  }

  // Zero bare String(index) keys in MarkdownText.ets quote/list/item/table-cell ForEach
  const mdSrc = readEts('components/MarkdownText.ets');
  assert.equal(/=>\s*'quote\.'\s*\+\s*String\(index\)\)/.test(mdSrc), false);
  assert.equal(/=>\s*'list\.'\s*\+\s*String\(index\)\)/.test(mdSrc), false);
  assert.equal(/=>\s*'item\.'\s*\+\s*String\(index\)\)/.test(mdSrc), false);
  assert.equal(/\(_cell:\s*MarkdownInline\[\],\s*col:\s*number\)\s*=>\s*String\(col\)\)/.test(mdSrc), false);

  // Transcript list Repeat templates + API 26 RepeatMemOptStrategy + zero double-padded continuation outer ListItem
  const transcriptSrc = readEts('components/ConversationTranscriptList.ets');
  assert.ok(transcriptSrc.includes('.templateId('));
  assert.ok(transcriptSrc.includes(".template('message'"));
  assert.ok(transcriptSrc.includes('RepeatMemOptStrategy.ENABLE_AUTO_CACHE_OPTIMIZATION'));
  const contIdx = transcriptSrc.indexOf(".template('continuation'");
  const contSlice = transcriptSrc.slice(contIdx, contIdx + 420);
  assert.ok(contSlice.includes('.padding({ left: 0, right: 0 })'), 'continuation outer ListItem must not double-pad by 2*Tokens.page');

  // ClientModel.trimMemory never clears authoritative echoedMessages or sendAttempts
  const clientSrc = readEts('models/ClientModel.ets');
  const trimStart = clientSrc.indexOf('trimMemory(level: number): void');
  const trimBody = clientSrc.slice(trimStart, clientSrc.indexOf('\n  }', trimStart) + 4);
  assert.equal(trimBody.includes('echoedMessages.clear'), false, 'trimMemory must never clear echoedMessages');
  assert.equal(trimBody.includes('sendAttempts.clear'), false, 'trimMemory must never clear sendAttempts');

  // DeviceFeatures keeps voice alive in background via backgroundVoiceKept and stops cleanly on OS cancel
  const devSrc = readEts('models/DeviceFeatures.ets');
  assert.ok(devSrc.includes('backgroundVoiceKept'));
  assert.ok(devSrc.includes('this.foregrounded || this.backgroundVoiceKept'));
  assert.ok(devSrc.includes('stopBackgroundVoiceIfCancelled'));

  // LiveViewCardPage uses @ComponentV2, getSharedLocalStorage, Flex wrap, and phase-specific recording badges
  const cardPageSrc = readEts('pages/LiveViewCardPage.ets');
  assert.ok(cardPageSrc.includes('@ComponentV2'));
  assert.ok(cardPageSrc.includes('getSharedLocalStorage()'));
  assert.ok(cardPageSrc.includes('Flex({ wrap: FlexWrap.Wrap, alignItems: ItemAlign.Center, alignContent: FlexAlign.Center })'));
  assert.ok(cardPageSrc.includes('recordingBadgeLabel()'));

  // EntryAbility.ets wiring for suspend delay, PushKit, NetResilience, snapshotPacker, task cancel, and onMemoryLevel
  const entrySrc = readEts('entryability/EntryAbility.ets');
  assert.ok(entrySrc.includes('TranscriptModel.snapshotPacker = packTranscriptSnapshot'));
  assert.ok(entrySrc.includes('nativeBackgroundContinuity.runWithSuspendDelay('));
  assert.ok(entrySrc.includes('nativeBackgroundContinuity.onTaskCancelled('));
  assert.ok(entrySrc.includes('const preserveForVoicePermission = deviceFeatures.isRequestingVoicePermission()'));
  assert.ok(entrySrc.includes('client.background(keepVoiceAlive || preserveForVoicePermission)'));
  assert.ok(entrySrc.includes('nativeNetResilience.start()'));
  assert.ok(entrySrc.includes('nativePushKit.initialize('));
  assert.ok(entrySrc.includes('onMemoryLevel('));
  assert.ok(entrySrc.includes('appMemoryOptimizer.evictFilePages('));

  // module.json5 + main_pages.json declarations (including action.ohos.push.listener)
  const moduleJson = JSON.parse(readFileSync(new URL('../entry/src/main/module.json5', import.meta.url), 'utf8'));
  const entryAbility = moduleJson.module.abilities.find((a) => a.name === 'EntryAbility');
  assert.deepEqual(entryAbility.backgroundModes.slice().sort(), ['audioPlayback', 'audioRecording', 'dataTransfer', 'voip']);
  const skillActions = entryAbility.skills.flatMap((sk) => sk.actions || []);
  assert.ok(skillActions.includes('action.ohos.push.listener'), 'EntryAbility must declare action.ohos.push.listener skill');
  const extTypes = new Map(moduleJson.module.extensionAbilities.map((e) => [e.name, e.type]));
  assert.equal(extTypes.get('PersonaLiveViewCardAbility'), 'liveViewCard');
  assert.equal(extTypes.get('PersonaRemoteNotificationAbility'), 'remoteNotification');
  const mainPages = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/main_pages.json', import.meta.url), 'utf8'));
  assert.ok(mainPages.src.includes('pages/LiveViewCardPage'));

  // 4-locale parity & zero collisions with string.json
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const readRes = (locale, file) => JSON.parse(readFileSync(new URL(`../entry/src/main/resources/${locale}/element/${file}`, import.meta.url), 'utf8'));
  const baseData = readRes('base', 'background_push_perf.json');
  const baseKeys = baseData.string.map((x) => x.name);
  assert.equal(new Set(baseKeys).size, baseKeys.length, 'duplicate keys in base background_push_perf.json');
  assert.ok(baseKeys.length >= 16);

  const stringJsonKeys = new Set(readRes('base', 'string.json').string.map((x) => x.name));
  for (const key of baseKeys) {
    assert.equal(stringJsonKeys.has(key), false, `collision with string.json: ${key}`);
  }
  for (const locale of locales) {
    const loc = readRes(locale, 'background_push_perf.json');
    const keys = loc.string.map((x) => x.name);
    assert.equal(new Set(keys).size, keys.length, `duplicate keys in ${locale}`);
    assert.deepEqual(keys.slice().sort(), baseKeys.slice().sort(), `locale key mismatch in ${locale}`);
    for (const item of loc.string) {
      assert.ok(String(item.value).trim().length > 0, `empty translation for ${item.name} in ${locale}`);
    }
  }
});

// ---------------------------------------------------------------------------
// 11. Review regressions: FIFO continuity queue, AVSession cleanup, coalesce priority, TranscriptModel revert/close flush
// ---------------------------------------------------------------------------
test('NativeBackgroundContinuity serializes rapid acquire+release and cleans up AVSession on activate/wantAgent/start failures', async () => {
  sdkState.bgRunningCalls = [];
  sdkState.bgUpdatedCalls = [];
  sdkState.bgStopped = 0;
  sdkState.avSessions = [];
  sdkState.avFailCreate = false;
  sdkState.avFailActivate = false;
  sdkState.wantAgentFail = false;
  sdkState.bgFailStart = false;

  const continuity = new NativeBackgroundContinuity();
  continuity.initialize({});

  // Rapid acquire + release while startBackgroundRunning is gated -> serialized FIFO, zero 0-lease leak!
  let releaseStart;
  sdkState.bgStartGate = new Promise((r) => { releaseStart = r; });
  const acqPromise = continuity.acquireContinuousTask('race:1', 'audio_playback', 'Track');
  const relPromise = continuity.releaseContinuousTask('race:1');
  releaseStart();
  sdkState.bgStartGate = null;
  assert.equal(await acqPromise, true);
  await relPromise;
  assert.equal(continuity.continuousRunning, false, 'serialized release after acquire must stop continuous task');
  assert.equal(continuity.avSessionActive, false);
  assert.equal(sdkState.bgStopped, 1);
  assert.equal(sdkState.avSessions.at(-1).destroyed, true);

  // activate() throws -> AVSession destroyed cleanly (zero leak)
  sdkState.avFailActivate = true;
  assert.equal(await continuity.acquireContinuousTask('fail:act', 'audio_playback', 'Track'), false);
  assert.equal(sdkState.avSessions.at(-1).destroyed, true, 'AVSession must be destroyed when activate() throws');
  sdkState.avFailActivate = false;

  // wantAgent fails -> AVSession destroyed cleanly (zero leak)
  sdkState.wantAgentFail = true;
  assert.equal(await continuity.acquireContinuousTask('fail:agent', 'audio_playback', 'Track'), false);
  assert.equal(sdkState.avSessions.at(-1).destroyed, true, 'AVSession must be destroyed when buildWantAgent fails');
  sdkState.wantAgentFail = false;

  // startBackgroundRunning throws -> AVSession destroyed cleanly after rollback
  sdkState.bgFailStart = true;
  assert.equal(await continuity.acquireContinuousTask('fail:start', 'voip', 'Voice'), false);
  assert.equal(sdkState.avSessions.at(-1).destroyed, true, 'AVSession must be destroyed when startBackgroundRunning fails');
  sdkState.bgFailStart = false;

  await continuity.stopAll();
});

test('NativeNetResilience preserves handover_complete over trailing quality_change and ignores callbacks after stop()', async () => {
  sdkState.netListeners.clear();
  const resilience = new NativeNetResilience();
  resilience.setCoalesceMs(25);
  const events = [];
  resilience.subscribe((ev) => events.push(ev));
  resilience.start();

  // Burst: handoverComplete followed immediately by netSceneChange within coalesce window
  sdkState.boostHandoverCb({ handoverComplete: { pathTypeChanged: true, reEstAction: 1 } });
  sdkState.boostSceneCb([{ scene: 'frequentHandover' }]);
  await new Promise((r) => setTimeout(r, 45));
  assert.equal(events.length, 1);
  assert.equal(events[0].kind, 'handover_complete', 'trailing quality_change must NOT downgrade handover_complete');
  assert.equal(events[0].shouldReconnect, true);
  assert.equal(events[0].preferredPath, 'mptcp');

  // Late callback fired after stop() must be ignored
  const staleNetAvailable = sdkState.netListeners.get('netAvailable');
  resilience.stop();
  staleNetAvailable({ netId: 99 });
  await new Promise((r) => setTimeout(r, 35));
  assert.equal(events.length, 1, 'callbacks firing after stop() must be ignored');
});

test('TranscriptModel revert write is not skipped while intermediate write is pending and close() awaits pendingItems flush', async () => {
  const puts = [];
  let releasePut;
  const put2Gate = new Promise((r) => { releasePut = r; });
  let putIndex = 0;
  let putChain = Promise.resolve();
  const model = new TranscriptModel(
    { machine: 'm1', session: 's1', id: 's1' },
    { async call() { return { items: [], history: 'h1', to_seq: 0, has_more: false }; }, transport: { send() {} } },
    {
      async get() { return ''; },
      put(_k, v) {
        const idx = ++putIndex;
        const step = putChain.then(async () => {
          if (idx === 2) await put2Gate;
          puts.push(JSON.parse(v));
        });
        putChain = step;
        return step;
      }
    },
    'revert-k',
    () => {},
    () => {}
  );

  // Initial state A written and committed
  model.receive({ type: 'items_replace', machine_id: 'm1', session_id: 's1', history: 'h1', to_seq: 1, items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'A' }] });
  await model.flush();
  assert.equal(puts.length, 1);
  assert.equal(puts[0].items[0].text, 'A');

  // Intermediate state B queued (put #2 blocks) -> lastPersistedPayload must be cleared immediately
  model.receive({ type: 'items_replace', machine_id: 'm1', session_id: 's1', history: 'h1', to_seq: 1, items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'B' }] });
  // Rapid revert back to A before put #2 completes -> MUST NOT be skipped!
  model.receive({ type: 'items_replace', machine_id: 'm1', session_id: 's1', history: 'h1', to_seq: 1, items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text', text: 'A' }] });
  if (releasePut) releasePut();
  await model.flush();
  assert.equal(puts.at(-1).items[0].text, 'A');
  assert.equal(puts.length >= 3, true, 'revert write back to A must not be skipped while B was in flight');

  // Held history reading + incoming live item sets pendingItems -> close() must return promise awaiting flush!
  const releaseHistory = model.holdHistoryRendering();
  model.receive({ type: 'items', machine_id: 'm1', session_id: 's1', history: 'h1', from_seq: 1, to_seq: 2, items: [{ id: '2#0', seq: 2, role: 'assistant', kind: 'text', text: 'held-tail' }] });
  const beforeClose = puts.length;
  await model.close();
  releaseHistory();
  assert.equal(puts.length, beforeClose + 1, 'close() must flush pendingItems before resolving');
  assert.equal(puts.at(-1).items.length, 2);
});

