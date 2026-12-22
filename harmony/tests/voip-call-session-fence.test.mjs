import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

let reportIncomingImpl = async () => 0;
let createAvSessionImpl = null;
let createPixelMapImpl = null;
const voipStateChanges = [];
const createdSessions = [];
const createdPixelMaps = [];

function makeMockSession(id) {
  const s = {
    id,
    activated: false,
    deactivated: false,
    destroyed: false,
    states: [],
    on() {},
    async setCallMetadata() {},
    async setAVCallState(st) { this.states.push(st); },
    async activate() { this.activated = true; },
    async deactivate() { this.deactivated = true; },
    async destroy() { this.destroyed = true; }
  };
  createdSessions.push(s);
  return s;
}

function makeMockPixelMap(id) {
  const pm = {
    id,
    released: false,
    async release() { this.released = true; }
  };
  createdPixelMaps.push(pm);
  return pm;
}

globalThis.canIUse = () => true;

globalThis.__voipTestHooks = {
  reset() {
    reportIncomingImpl = async () => 0;
    createAvSessionImpl = async () => makeMockSession(createdSessions.length + 1);
    createPixelMapImpl = async () => makeMockPixelMap(createdPixelMaps.length + 1);
    voipStateChanges.length = 0;
    createdSessions.length = 0;
    createdPixelMaps.length = 0;
  },
  setReportIncoming(fn) { reportIncomingImpl = fn; },
  setCreateAvSession(fn) { createAvSessionImpl = fn; },
  setCreatePixelMap(fn) { createPixelMapImpl = fn; },
  makeMockSession,
  makeMockPixelMap,
  voipStateChanges,
  createdSessions,
  createdPixelMaps,
  reportIncomingCall: (attr) => reportIncomingImpl(attr),
  reportCallStateChange: async (callId, state) => { voipStateChanges.push({ callId, state }); },
  reportCallAudioEventChange: async () => {},
  on() {},
  off() {},
  createAVSession: (...args) => createAvSessionImpl(...args),
  createPixelMap: (...args) => createPixelMapImpl(...args)
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.AVSessionKit', `export const avSession = {
    CallState: { CALL_STATE_IDLE: 0, CALL_STATE_INCOMING: 1, CALL_STATE_ACTIVE: 2, CALL_STATE_HOLDING: 3 },
    createAVSession: (...args) => globalThis.__voipTestHooks.createAVSession(...args)
  };`],
  ['@kit.CallServiceKit', `export const voipCall = {
    VoipCallType: { VOIP_CALL_VOICE: 0 },
    VoipCallState: { VOIP_CALL_STATE_RINGING: 1, VOIP_CALL_STATE_ANSWERED: 2, VOIP_CALL_STATE_ACTIVE: 3, VOIP_CALL_STATE_HOLDING: 4, VOIP_CALL_STATE_DISCONNECTED: 5 },
    ErrorReason: { ERROR_NONE: 0 },
    CallAudioEvent: { AUDIO_EVENT_MUTED: 1, AUDIO_EVENT_UNMUTED: 2, AUDIO_EVENT_SPEAKER_ON: 3, AUDIO_EVENT_SPEAKER_OFF: 4 },
    VoipCallUiEvent: { VOIP_CALL_EVENT_VOICE_ANSWER: 1, VOIP_CALL_EVENT_VIDEO_ANSWER: 2, VOIP_CALL_EVENT_REJECT: 3, VOIP_CALL_EVENT_HANGUP: 4, VOIP_CALL_EVENT_MUTED: 5, VOIP_CALL_EVENT_UNMUTED: 6, VOIP_CALL_EVENT_SPEAKER_ON: 7, VOIP_CALL_EVENT_SPEAKER_OFF: 8 },
    on: (ev, cb) => globalThis.__voipTestHooks.on(ev, cb),
    off: (ev, cb) => globalThis.__voipTestHooks.off(ev, cb),
    reportIncomingCall: (attr) => globalThis.__voipTestHooks.reportIncomingCall(attr),
    reportCallStateChange: (id, st) => globalThis.__voipTestHooks.reportCallStateChange(id, st),
    reportCallAudioEventChange: (id, ev) => globalThis.__voipTestHooks.reportCallAudioEventChange(id, ev)
  };`],
  ['@kit.ImageKit', `export const image = {
    PixelMapFormat: { RGBA_8888: 3 },
    createPixelMap: (...args) => globalThis.__voipTestHooks.createPixelMap(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'voip-fence-stub:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('voip-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('voip-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeVoipCallBridge } = await import('../entry/src/main/ets/platform/NativeVoipCall.ets');

test('disconnect during in-flight reportIncomingCall cancels late system call UI and skips AVSession activation', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let ringStarted;
  let releaseRing;
  const started = new Promise((r) => { ringStarted = r; });
  const gate = new Promise((r) => { releaseRing = r; });

  globalThis.__voipTestHooks.setReportIncoming(async () => {
    ringStarted();
    await gate;
    return 0; // ERROR_NONE
  });

  const ringPromise = bridge.reportIncomingCall({}, 'call-1', 'Urgent');
  await started;

  // Call ends before CallServiceKit finishes reporting incoming call.
  await bridge.reportCallStateChange('call-1', 'disconnected');

  releaseRing();
  const res = await ringPromise;

  assert.equal(res.systemCallUiShown, false, 'cancelled incoming call must not report systemCallUiShown=true');
  assert.equal(res.avSessionActive, false, 'cancelled incoming call must not activate AVSession');
  assert.equal(bridge.activeSessionCallId(), '', 'cancelled call must not stay active');
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 0, 'cancelled call must not create AVSession');
  assert.ok(
    globalThis.__voipTestHooks.voipStateChanges.some((c) => c.callId === 'call-1' && c.state === 5),
    'late-acknowledged system call must be disconnected immediately'
  );
  await bridge.cleanup();
});

test('activateVoiceCallSession coalesces concurrent creation and destroys AVSession if deactivated mid-create', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let createStarted;
  let releaseCreate;
  const started = new Promise((r) => { createStarted = r; });
  const gate = new Promise((r) => { releaseCreate = r; });

  globalThis.__voipTestHooks.setCreateAvSession(async () => {
    createStarted();
    await gate;
    return globalThis.__voipTestHooks.makeMockSession(globalThis.__voipTestHooks.createdSessions.length + 1);
  });

  const a1 = bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'call-a');
  await started;
  const a2 = bridge.activateVoiceCallSession({}, 'Persona', 'active', false, 'call-a');

  // Deactivate while AVSession creation is still in flight.
  await bridge.deactivateVoiceCallSession();
  releaseCreate();
  const [ok1, ok2] = await Promise.all([a1, a2]);

  assert.equal(ok1, false);
  assert.equal(ok2, false);
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 1, 'concurrent activations must coalesce createAVSession');
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].activated, false, 'torn-down AVSession must not activate');
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].destroyed, true, 'torn-down AVSession must be destroyed');
  await bridge.cleanup();
});

test('stale reportCallStateChange(call-1, disconnected) does not tear down active call-2 AVSession', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  await bridge.reportIncomingCall({}, 'call-2', 'Active Call');
  assert.equal(bridge.activeSessionCallId(), 'call-2');
  assert.equal(globalThis.__voipTestHooks.createdSessions.length, 1);
  assert.equal(globalThis.__voipTestHooks.createdSessions[0].destroyed, false);

  // Late disconnect arrives for an older superseded call-1.
  const ok = await bridge.reportCallStateChange('call-1', 'disconnected');
  assert.equal(ok, false);
  assert.equal(bridge.activeSessionCallId(), 'call-2', 'stale disconnect must not clear active call-2');
  assert.equal(
    globalThis.__voipTestHooks.createdSessions[0].destroyed,
    false,
    'stale disconnect for call-1 must not destroy active call-2 AVSession'
  );
  await bridge.cleanup();
});

test('cleanup during in-flight createPixelMap releases late-created PixelMap', async () => {
  globalThis.__voipTestHooks.reset();
  const bridge = new NativeVoipCallBridge();

  let pmStarted;
  let releasePm;
  const started = new Promise((r) => { pmStarted = r; });
  const gate = new Promise((r) => { releasePm = r; });

  globalThis.__voipTestHooks.setCreatePixelMap(async () => {
    pmStarted();
    await gate;
    return globalThis.__voipTestHooks.makeMockPixelMap(1);
  });

  const ringPromise = bridge.reportIncomingCall({}, 'call-pm', 'Caller');
  await started;
  await bridge.cleanup();
  releasePm();
  await ringPromise;

  assert.equal(globalThis.__voipTestHooks.createdPixelMaps.length, 1);
  assert.equal(
    globalThis.__voipTestHooks.createdPixelMaps[0].released,
    true,
    'PixelMap created across cleanup() must be released immediately'
  );
});

test('a synchronous AVSession creation failure allows a subsequent activation', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  let calls = 0;
  hooks.setCreateAvSession(() => {
    if (++calls === 1) throw new Error('creation rejected before returning a promise');
    return Promise.resolve(hooks.makeMockSession(calls));
  });

  assert.equal(await bridge.activateVoiceCallSession({}, 'Persona'), false);
  assert.equal(await bridge.activateVoiceCallSession({}, 'Persona'), true);
  assert.equal(calls, 2);
  await bridge.cleanup();
});

test('a late AVSession creation cannot clear a pending replacement', async () => {
  const hooks = globalThis.__voipTestHooks;
  hooks.reset();
  const bridge = new NativeVoipCallBridge();
  const first = Promise.withResolvers();
  const replacement = Promise.withResolvers();
  let calls = 0;
  hooks.setCreateAvSession(() => (++calls === 1 ? first : replacement).promise);
  const old = bridge.activateVoiceCallSession({}, 'Persona');
  await bridge.deactivateVoiceCallSession();
  const current = bridge.activateVoiceCallSession({}, 'Persona');
  const stale = hooks.makeMockSession(1);
  first.resolve(stale);
  assert.equal(await old, false);
  assert.equal(stale.destroyed, true);
  const concurrent = bridge.activateVoiceCallSession({}, 'Persona');
  replacement.resolve(hooks.makeMockSession(2));

  assert.deepEqual(await Promise.all([current, concurrent]), [true, true]);
  assert.equal(calls, 2);
  await bridge.cleanup();
});
