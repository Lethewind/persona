import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let textReaderSupported = true;
let coreSpeechSupported = true;
let textReaderInitImpl = async () => {};
let textReaderStartImpl = async () => {};
let textReaderStopImpl = async () => {};
let textReaderReleaseImpl = async () => {};
let createEngineImpl = null;

const events = {
  trStarts: 0,
  trStops: 0,
  trReleases: 0,
  trListeners: new Map(),
  engines: []
};

function makeMockEngine(id) {
  const e = {
    id,
    stopped: false,
    shutDown: false,
    spoken: [],
    listener: null,
    setListener(l) { this.listener = l; },
    speak(text, opts) { this.spoken.push({ text, opts }); },
    stop() { this.stopped = true; },
    shutdown() { this.shutDown = true; }
  };
  events.engines.push(e);
  return e;
}

globalThis.canIUse = (cap) => {
  if (cap === 'SystemCapability.AI.Component.TextReader') return textReaderSupported;
  if (cap === 'SystemCapability.AI.TextToSpeech') return coreSpeechSupported;
  return false;
};

globalThis.__raTestHooks = {
  reset() {
    textReaderSupported = true;
    coreSpeechSupported = true;
    textReaderInitImpl = async () => {};
    textReaderStartImpl = async () => {};
    textReaderStopImpl = async () => {};
    textReaderReleaseImpl = async () => {};
    createEngineImpl = async () => makeMockEngine(events.engines.length + 1);
    events.trStarts = 0;
    events.trStops = 0;
    events.trReleases = 0;
    events.trListeners.clear();
    events.engines.length = 0;
  },
  setCaps({ textReader, coreSpeech }) {
    if (textReader !== undefined) textReaderSupported = textReader;
    if (coreSpeech !== undefined) coreSpeechSupported = coreSpeech;
  },
  setTextReaderInit(fn) { textReaderInitImpl = fn; },
  setTextReaderStart(fn) { textReaderStartImpl = fn; },
  setTextReaderStop(fn) { textReaderStopImpl = fn; },
  setTextReaderRelease(fn) { textReaderReleaseImpl = fn; },
  setCreateEngine(fn) { createEngineImpl = fn; },
  makeMockEngine,
  events,
  init: (...args) => textReaderInitImpl(...args),
  start: async (...args) => {
    events.trStarts++;
    return await textReaderStartImpl(...args);
  },
  stop: async (...args) => {
    events.trStops++;
    return await textReaderStopImpl(...args);
  },
  pause() {},
  release: async (...args) => {
    events.trReleases++;
    return await textReaderReleaseImpl(...args);
  },
  on(ev, cb) { events.trListeners.set(ev, cb); },
  off(ev) { events.trListeners.delete(ev); },
  createEngine: (...args) => createEngineImpl(...args)
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.SpeechKit', `export const TextReader = {
    BarAlignment: { LEFT: 0, RIGHT: 1 },
    init: (...args) => globalThis.__raTestHooks.init(...args),
    start: (...args) => globalThis.__raTestHooks.start(...args),
    stop: (...args) => globalThis.__raTestHooks.stop(...args),
    pause: () => globalThis.__raTestHooks.pause(),
    release: (...args) => globalThis.__raTestHooks.release(...args),
    on: (ev, cb) => globalThis.__raTestHooks.on(ev, cb),
    off: (ev) => globalThis.__raTestHooks.off(ev)
  };`],
  ['@kit.CoreSpeechKit', `export const textToSpeech = {
    createEngine: (...args) => globalThis.__raTestHooks.createEngine(...args)
  };`],
  ['../design/Strings', 'export function tr(k) { return k; }'],
  ['../models/ToastCenter', 'export const toastCenter = { show() {} };'],
  ['./NativeHandPreference', 'export const nativeHandPreference = { effectiveSide: "right" };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'ra-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ra-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('ra-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*|@Trace\s+/g, '')
        .replace(/^import\s*\{\s*EffectiveHandSide\s*\}\s*from\s*'\.\.\/core\/HandPreference';\s*$/m, '')
        .replace(/,\s*SpeechChunk(?=\s*\}\s*from\s*'\.\.\/core\/ReplySpeechText')/, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeReadAloudController } = await import('../entry/src/main/ets/platform/NativeReadAloud.ets');

test('stop during in-flight TextReader.start stops playback instead of leaving audio running', async () => {
  globalThis.__raTestHooks.reset();
  const ctrl = new NativeReadAloudController();

  let startEntered;
  let releaseStart;
  const entered = new Promise((r) => { startEntered = r; });
  const gate = new Promise((r) => { releaseStart = r; });

  globalThis.__raTestHooks.setTextReaderStart(async () => {
    startEntered();
    await gate;
  });

  const speakPromise = ctrl.speak({}, 'Hello from read aloud', 'Title', 'art-1');
  await entered;

  const stopsBefore = globalThis.__raTestHooks.events.trStops;
  await ctrl.stop();
  const stopsAfterUserStop = globalThis.__raTestHooks.events.trStops;
  assert.equal(stopsAfterUserStop, stopsBefore + 1);

  releaseStart();
  const ok = await speakPromise;

  assert.equal(ok, false);
  assert.equal(ctrl.active, false);
  assert.equal(
    globalThis.__raTestHooks.events.trStops,
    stopsAfterUserStop + 1,
    'late TextReader.start after stop() must immediately call TextReader.stop()'
  );
  await ctrl.shutdown();
});

test('shutdown during in-flight TextReader.init releases reader and does not attach listeners', async () => {
  globalThis.__raTestHooks.reset();
  const ctrl = new NativeReadAloudController();

  let initEntered;
  let releaseInit;
  const entered = new Promise((r) => { initEntered = r; });
  const gate = new Promise((r) => { releaseInit = r; });

  globalThis.__raTestHooks.setTextReaderInit(async () => {
    initEntered();
    await gate;
  });

  const speakPromise = ctrl.speak({}, 'Hello from read aloud', 'Title', 'art-init');
  await entered;

  await ctrl.shutdown();
  releaseInit();
  const ok = await speakPromise;

  assert.equal(ok, false);
  assert.equal(globalThis.__raTestHooks.events.trReleases, 1, 'late-initialized TextReader must be released');
  assert.equal(globalThis.__raTestHooks.events.trListeners.size, 0, 'late-initialized TextReader must not attach listeners');
  assert.equal(globalThis.__raTestHooks.events.trStarts, 0, 'shutdown must prevent TextReader.start');
});

test('stop or newer speak during textToSpeech.createEngine shuts down stale engine without overwriting newer engine', async () => {
  globalThis.__raTestHooks.reset();
  globalThis.__raTestHooks.setCaps({ textReader: false, coreSpeech: true });
  const ctrl = new NativeReadAloudController();

  let firstEntered;
  let releaseFirst;
  const entered = new Promise((r) => { firstEntered = r; });
  const gate = new Promise((r) => { releaseFirst = r; });

  let callCount = 0;
  globalThis.__raTestHooks.setCreateEngine(async () => {
    callCount++;
    const idx = callCount;
    if (idx === 1) {
      firstEntered();
      await gate;
    }
    return globalThis.__raTestHooks.makeMockEngine(idx);
  });

  const p1 = ctrl.speak(undefined, 'First English sentence', 'T1', 'a1', 'en-US');
  await entered;

  // Newer speak starts for a different message and succeeds while first createEngine is still pending.
  const ok2 = await ctrl.speak(undefined, 'Second English sentence', 'T2', 'a2', 'en-US');
  assert.equal(ok2, true);
  assert.equal(ctrl.activeArticleId, 'a2');

  // First createEngine resolves late — must be shut down immediately, NOT overwrite engine 2.
  releaseFirst();
  const ok1 = await p1;

  assert.equal(ok1, false);
  const engine1 = globalThis.__raTestHooks.events.engines.find((e) => e.id === 1);
  const engine2 = globalThis.__raTestHooks.events.engines.find((e) => e.id === 2);
  assert.ok(engine1 && engine2);
  assert.equal(engine1.shutDown, true, 'superseded late-created TTS engine must be shut down immediately');
  assert.equal(engine2.shutDown, false, 'active newer TTS engine must remain alive');

  await ctrl.shutdown();
  assert.equal(engine2.shutDown, true, 'shutdown must still reach and tear down the active newer engine');
});

test('stop during stopInternal(false) prevents stale speak from overwriting activeArticleId', async () => {
  globalThis.__raTestHooks.reset();
  const ctrl = new NativeReadAloudController();

  // Initialize TextReader with a quick first speak so stopInternal awaits TextReader.stop().
  await ctrl.speak({}, 'Warm up text', 'Warm', 'art-0');

  let stopEntered;
  let releaseStop;
  const entered = new Promise((r) => { stopEntered = r; });
  const gate = new Promise((r) => { releaseStop = r; });

  let interceptOnce = true;
  globalThis.__raTestHooks.setTextReaderStop(async () => {
    if (interceptOnce) {
      interceptOnce = false;
      stopEntered();
      await gate;
    }
  });

  const staleSpeak = ctrl.speak({}, 'First reply', 'T1', 'art-stale');
  await entered;

  // User hits Stop while staleSpeak is awaiting stopInternal(false).
  await ctrl.stop();
  assert.equal(ctrl.activeArticleId, '');

  releaseStop();
  const ok = await staleSpeak;

  assert.equal(ok, false);
  assert.equal(ctrl.activeArticleId, '', 'superseded speak resuming after stopInternal must not clobber activeArticleId');
  await ctrl.shutdown();
});
