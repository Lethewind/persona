import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

let startBgImpl = async () => {};
let stopBgImpl = async () => {};
let cancelListener = null;

const state = {
  starts: 0,
  stops: 0,
  onCount: 0,
  offCount: 0,
  sessions: []
};

function makeSession(id) {
  const s = {
    id,
    activated: false,
    deactivated: false,
    destroyed: false,
    async setAVMetadata() {},
    async setAVPlaybackState() {},
    async activate() { this.activated = true; },
    async deactivate() { this.deactivated = true; },
    async destroy() { this.destroyed = true; }
  };
  state.sessions.push(s);
  return s;
}

globalThis.__bgTestHooks = {
  reset() {
    startBgImpl = async () => {};
    stopBgImpl = async () => {};
    cancelListener = null;
    state.starts = 0;
    state.stops = 0;
    state.onCount = 0;
    state.offCount = 0;
    state.sessions.length = 0;
  },
  setStartBg(fn) { startBgImpl = fn; },
  setStopBg(fn) { stopBgImpl = fn; },
  emitCancel(reason = 1) { cancelListener?.({ reason }); },
  hasCancelListener: () => cancelListener !== null,
  state,
  startBackgroundRunning: async (...args) => {
    state.starts++;
    return await startBgImpl(...args);
  },
  stopBackgroundRunning: async (...args) => {
    state.stops++;
    return await stopBgImpl(...args);
  },
  on(ev, cb) {
    if (ev === 'continuousTaskCancel') {
      state.onCount++;
      cancelListener = cb;
    }
  },
  off(ev, cb) {
    if (ev === 'continuousTaskCancel' && (!cb || cancelListener === cb)) {
      state.offCount++;
      cancelListener = null;
    }
  },
  createAVSession: async () => makeSession(state.sessions.length + 1)
};

const stubs = new Map([
  ['@kit.BackgroundTasksKit', `export const backgroundTaskManager = {
    BackgroundMode: { AUDIO_RECORDING: 1, AUDIO_PLAYBACK: 2, VOIP: 3, DATA_TRANSFER: 4 },
    requestSuspendDelay: () => ({ requestId: 1 }),
    cancelSuspendDelay: () => {},
    startBackgroundRunning: (...args) => globalThis.__bgTestHooks.startBackgroundRunning(...args),
    stopBackgroundRunning: (...args) => globalThis.__bgTestHooks.stopBackgroundRunning(...args),
    on: (ev, cb) => globalThis.__bgTestHooks.on(ev, cb),
    off: (ev, cb) => globalThis.__bgTestHooks.off(ev, cb)
  };`],
  ['@kit.AVSessionKit', `export const avSession = {
    PlaybackState: { PLAYBACK_STATE_PLAY: 2 },
    createAVSession: (...args) => globalThis.__bgTestHooks.createAVSession(...args)
  };`],
  ['@kit.AbilityKit', `export const bundleManager = {
    BundleFlag: { GET_BUNDLE_INFO_DEFAULT: 0 },
    getBundleInfoForSelfSync: () => ({ name: 'com.persona.test' })
  };
  export const wantAgent = {
    OperationType: { START_ABILITY: 1 },
    WantAgentFlags: { UPDATE_PRESENT_FLAG: 1 },
    getWantAgent: async () => ({ id: 'agent-1' })
  };`],
  ['@ohos.wantAgent', 'export {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../core/ContinuationState') return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    if (stubs.has(specifier)) {
      return { url: 'bg-fence-stub:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('bg-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('bg-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeBackgroundContinuity } = await import('../entry/src/main/ets/platform/NativeBackgroundContinuity.ets');

test('continuousTaskCancel during startBackgroundRunning stops late task and does not leave continuousRunning=true with 0 leases', async () => {
  globalThis.__bgTestHooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  let startEntered;
  let releaseStart;
  const entered = new Promise((r) => { startEntered = r; });
  const gate = new Promise((r) => { releaseStart = r; });

  globalThis.__bgTestHooks.setStartBg(async () => {
    startEntered();
    await gate;
  });

  const acqPromise = c.acquireContinuousTask('audio-1', 'audio_playback', 'Read Aloud');
  await entered;

  // OS cancels continuous task while startBackgroundRunning IPC is still in flight.
  globalThis.__bgTestHooks.emitCancel(2);
  releaseStart();

  const ok = await acqPromise;
  // Drain opQueue so any queued cancel cleanup completes.
  await c.releaseContinuousTask('non-existent');

  assert.equal(ok, false, 'acquire cancelled mid-start must return false');
  assert.equal(c.continuousRunning, false, 'cancelled task must not leave continuousRunning=true with 0 leases');
  assert.equal(c.avSessionActive, false, 'cancelled task must tear down AVSession');
  assert.equal(globalThis.__bgTestHooks.state.stops, 1, 'late-started continuous task must be stopped immediately');
  await c.stopAll();
});

test('queued cancel cleanup does not destroy AVSession created for a newer queued audio/voip lease', async () => {
  globalThis.__bgTestHooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});

  let firstEntered;
  let releaseFirst;
  const entered = new Promise((r) => { firstEntered = r; });
  const gate = new Promise((r) => { releaseFirst = r; });

  let calls = 0;
  globalThis.__bgTestHooks.setStartBg(async () => {
    calls++;
    if (calls === 1) {
      firstEntered();
      await gate;
    }
  });

  // Op 1 starts and blocks in startBackgroundRunning.
  const p1 = c.acquireContinuousTask('call-1', 'voip', 'Call 1');
  await entered;

  // Op 2 is queued behind Op 1 BEFORE the OS cancel fires.
  const p2 = c.acquireContinuousTask('call-2', 'voip', 'Call 2');

  // OS cancels Op 1; cancel handler queues cleanup BEHIND Op 2 in opQueue.
  globalThis.__bgTestHooks.emitCancel(3);
  releaseFirst();

  await p1;
  const ok2 = await p2;
  // Drain opQueue so the queued cancel cleanup definitely runs.
  await c.releaseContinuousTask('non-existent');

  assert.equal(ok2, true, 'queued newer voip lease must succeed');
  assert.equal(c.continuousRunning, true);
  assert.equal(c.hasActiveMode('voip'), true);
  assert.equal(
    c.avSessionActive,
    true,
    'stale cancel cleanup running after newer voip lease must not destroy the active AVSession'
  );
  const latestSession = globalThis.__bgTestHooks.state.sessions.at(-1);
  assert.ok(latestSession);
  assert.equal(latestSession.destroyed, false, 'active AVSession for call-2 must remain alive');
  await c.stopAll();
});

test('acquireContinuousTask re-registers continuousTaskCancel listener after stopAll()', async () => {
  globalThis.__bgTestHooks.reset();
  const c = new NativeBackgroundContinuity();
  c.initialize({});
  assert.equal(globalThis.__bgTestHooks.hasCancelListener(), true);

  await c.stopAll();
  assert.equal(globalThis.__bgTestHooks.hasCancelListener(), false);

  const ok = await c.acquireContinuousTask('upload-1', 'data_transfer', 'Upload');
  assert.equal(ok, true);
  assert.equal(
    globalThis.__bgTestHooks.hasCancelListener(),
    true,
    're-acquiring a continuous task after stopAll() must re-register the OS cancel listener'
  );

  const notifications = [];
  c.onTaskCancelled((reason, modes) => notifications.push({ reason, modes }));
  globalThis.__bgTestHooks.emitCancel(4);
  assert.equal(c.continuousRunning, false);
  assert.deepEqual(notifications, [{ reason: 4, modes: ['data_transfer'] }]);
  await c.stopAll();
});
