import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

globalThis.__uccSpoken = [];

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US" };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; } }'],
  ['../platform/NativeDictation', 'export class NativeDictation { start() { return Promise.resolve(); } finish() {} cancel() {} }'],
  ['../platform/NativeReadAloud', 'export const nativeReadAloud = { speak: async (_ctx, text) => { globalThis.__uccSpoken.push(text); }, stop: async () => {} };'],
  ['../platform/NativeVoipCall', 'export const nativeVoipCall = { setCallbacks() {}, reportIncomingCall: async () => ({ systemCallUiShown: false }), reportCallStateChange: async () => {}, reportAudioEvent: async () => {} };'],
  ['./ClientModel', 'export class ClientModel {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'ucc-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ucc-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('ucc-fence-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
  }
});

const { UrgentCallCenter } = await import('../entry/src/main/ets/models/UrgentCallCenter.ets');

function makeCallInfo(id, title = 'Urgent Call') {
  return {
    id,
    title,
    body: 'Needs confirmation',
    why: 'rule',
    happening: 'Action waiting',
    machine_id: 'm1',
    conversation_id: 'conv1',
    interaction_id: '',
    review: '',
    state: 'ringing',
    attempt: 1,
    max_seconds: 60,
    created_at: '2026-12-21T18:00:00Z'
  };
}

function makeModel(call) {
  return {
    connected: true,
    demo: false,
    language: 'en',
    pendingDecisions: [],
    decision: undefined,
    scope: () => 'hub-1:default',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:default',
    refreshDecisions: async () => {},
    repo: () => ({ call })
  };
}

test('UrgentCallCenter.answerCall does not leak timers or speak intro when hung up during reportCallState', async (t) => {
  globalThis.__uccSpoken.length = 0;
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let answerPostStarted;
  let releaseAnswerPost;
  const answerPostInFlight = new Promise((resolve) => { answerPostStarted = resolve; });
  const answerPostGate = new Promise((resolve) => { releaseAnswerPost = resolve; });

  const info = makeCallInfo('call-1', 'Deploy Approval');
  const model = makeModel(async (path, method, body) => {
    if (method === 'POST' && path.endsWith('/call-1/state') && body?.state === 'answered') {
      answerPostStarted();
      await answerPostGate;
      return { ...info, state: 'answered' };
    }
    return { ...info, state: body?.state || 'ended' };
  });

  await center.ringIncoming(model, 'call-1', info);
  const answering = center.answerCall();
  await answerPostInFlight;

  // User hangs up while POST /state { state: 'answered' } is still in flight.
  await center.hangUp();
  assert.equal(center.phase, 'idle');
  assert.equal(center.activeCall, undefined);

  // Now the in-flight answered POST resolves.
  releaseAnswerPost();
  await answering;

  assert.equal(globalThis.__uccSpoken.length, 0, 'answerCall must not speak Persona intro after hangUp');
  assert.equal(center.elapsedTimer, -1, 'answerCall must not leak elapsedTimer setInterval after hangUp');
  assert.equal(center.maxDurationTimer, -1, 'answerCall must not leak maxDurationTimer setTimeout after hangUp');
});

test('WS call-ended event during fetchUrgentCall cancels ringIncoming so a ghost call never rings', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let fetchStarted;
  let releaseFetch;
  const fetchInFlight = new Promise((resolve) => { fetchStarted = resolve; });
  const fetchGate = new Promise((resolve) => { releaseFetch = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET' && path.endsWith('/calls/call-ghost')) {
      fetchStarted();
      await fetchGate;
      return makeCallInfo('call-ghost', 'Ghost Call');
    }
    return {};
  });

  const ringing = center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-ghost', state: 'ringing' });
  await fetchInFlight;

  // Another device answered or cancelled the call before GET /calls/call-ghost resolved.
  await center.receiveUrgentCallEvent(model, { type: 'urgent_call', id: 'call-ghost', state: 'ended' });

  releaseFetch();
  await ringing;

  assert.equal(center.activeCall, undefined, 'cancelled call must not start ringing when GET resolves late');
  assert.equal(center.overlayVisible, false);
  assert.equal(center.phase, 'idle');
});

test('hangUp finishing late after a newer call starts ringing does not wipe the newer call', async (t) => {
  const center = new UrgentCallCenter();
  t.after(() => {
    center.clearTimers();
  });

  let endOldStarted;
  let releaseEndOld;
  const endOldInFlight = new Promise((resolve) => { endOldStarted = resolve; });
  const endOldGate = new Promise((resolve) => { releaseEndOld = resolve; });

  const oldInfo = makeCallInfo('call-old', 'Old Call');
  const newInfo = makeCallInfo('call-new', 'New Call');
  const model = makeModel(async (path, method) => {
    if (method === 'POST' && path.endsWith('/call-old/state')) {
      endOldStarted();
      await endOldGate;
      return { ...oldInfo, state: 'declined' };
    }
    return {};
  });

  await center.ringIncoming(model, 'call-old', oldInfo);
  const hangingOld = center.hangUp();
  await endOldInFlight;

  // A newer incoming call arrives before call-old's declined POST settles.
  await center.ringIncoming(model, 'call-new', newInfo);
  assert.equal(center.activeCall?.id, 'call-new');

  releaseEndOld();
  await hangingOld;

  assert.equal(center.activeCall?.id, 'call-new', 'stale hangUp must not wipe a newer incoming call');
  assert.equal(center.phase, 'ringing');
});

test('stale refreshLiveCalls resolving after a newer refresh does not restore ended live calls', async () => {
  const center = new UrgentCallCenter();
  let getCount = 0;
  let get1Started;
  let releaseGet1;
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  const get1Gate = new Promise((resolve) => { releaseGet1 = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET' && path === '/api/v1/assistant/live-calls') {
      getCount++;
      if (getCount === 1) {
        get1Started();
        await get1Gate;
        return { calls: [{ id: 'live-1', machine_id: 'm1', session_id: 's1', title: 'Old Call', kind: 'voice', here: false, ending: false }] };
      }
      return { calls: [] };
    }
    return {};
  });

  const stale = center.refreshLiveCalls(model);
  await get1InFlight;

  await center.refreshLiveCalls(model);
  assert.deepEqual(center.liveCalls, []);

  releaseGet1();
  await stale;
  assert.deepEqual(center.liveCalls, [], 'stale refreshLiveCalls must not restore ended calls');
});
