import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let prefsHook = null;
const prefsMap = new Map();

globalThis.__laTestHooks = {
  reset() {
    prefsHook = null;
    prefsMap.clear();
  },
  setPrefsHook(fn) { prefsHook = fn; },
  async getPreferences() {
    if (prefsHook) await prefsHook();
    return {
      getAllSync: () => Object.fromEntries(prefsMap.entries()),
      putSync: (k, v) => { prefsMap.set(k, v); },
      deleteSync: (k) => { prefsMap.delete(k); },
      flush: async () => {}
    };
  }
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ArkData', `export const preferences = { getPreferences: () => globalThis.__laTestHooks.getPreferences() };
export const relationalStore = { SecurityLevel: { S3: 3 } };`],
  ['@kit.DataAugmentationKit', 'export const localChatModel = {}; export const retrieval = {};'],
  ['@kit.CoreVisionKit', 'export const textSearchImage = {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'la-race-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('la-race-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('la-race-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  LocalAiBridge,
  setLocalAiAdaptersForTest,
  setLocalAiCapabilityProbeForTest
} = await import('../entry/src/main/ets/platform/LocalAiBridge.ets');

test('searchImages does not leak pre-purge images when Hub is purged and re-paired while search is in flight', async () => {
  globalThis.__laTestHooks.reset();
  const bridge = new LocalAiBridge();
  let searchStarted;
  let releaseSearch;
  const started = new Promise((r) => { searchStarted = r; });
  const gate = new Promise((r) => { releaseSearch = r; });
  let capturedScope = '';

  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      init: async () => true,
      insertImage: async (_p, scope) => { capturedScope = scope; return true; },
      deleteImage: async () => true,
      release: async () => true,
      search: async () => {
        searchStarted();
        await gate;
        return [{ imagePath: '/cache/secret-invoice.png', scope: capturedScope, similarity: 0.95 }];
      }
    }
  });

  try {
    await bridge.initialize({});
    const ok = await bridge.indexImage('hub-a', 'mgr-a', {
      imagePath: '/cache/secret-invoice.png',
      sessionId: 's1',
      machineId: 'm1',
      itemId: 'i1',
      title: 'Private Invoice',
      caption: 'Quarterly invoice total'
    });
    assert.equal(ok, true);

    const searchPromise = bridge.searchImages('hub-a', 'mgr-a', 'invoice');
    await started;

    // Hub A is forgotten and then re-paired while searchImages is still awaiting vision search.
    await bridge.purgeHub('hub-a');
    bridge.allowHub('hub-a');

    releaseSearch();
    const hits = await searchPromise;
    assert.deepEqual(
      hits,
      [],
      'searchImages started before purgeHub must not return deleted images after Hub re-pair'
    );
  } finally {
    releaseSearch?.();
    await bridge.release();
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  }
});

test('searchImages waits for queued initialize manifest load instead of missing persisted entries', async () => {
  globalThis.__laTestHooks.reset();
  const { toAlphanumericVisionScope } = await import('../entry/src/main/ets/core/LocalRagEngine.ts');
  const scope = toAlphanumericVisionScope('hub-q', 'mgr-q');
  prefsMap.set('hub:hub-q', JSON.stringify([{
    imagePath: '/cache/queued-receipt.png',
    scope,
    hubId: 'hub-q',
    managerId: 'mgr-q',
    sessionId: 's1',
    machineId: 'm1',
    itemId: 'i1',
    title: 'Queued Receipt',
    caption: 'Receipt from dinner',
    updatedAt: 100
  }]));

  let prefsStarted;
  let releasePrefs;
  const started = new Promise((r) => { prefsStarted = r; });
  const gate = new Promise((r) => { releasePrefs = r; });
  globalThis.__laTestHooks.setPrefsHook(async () => {
    prefsStarted();
    await gate;
  });

  setLocalAiCapabilityProbeForTest(() => false);
  setLocalAiAdaptersForTest(undefined);

  const bridge = new LocalAiBridge();
  try {
    const initPromise = bridge.initialize({});
    await started;

    const searchPromise = bridge.searchImages('hub-q', 'mgr-q', 'receipt');
    releasePrefs();
    await initPromise;

    const hits = await searchPromise;
    assert.equal(hits.length, 1, 'searchImages must wait for writeQueue manifest load before reading manifestByHub');
    assert.equal(hits[0].imagePath, '/cache/queued-receipt.png');
  } finally {
    releasePrefs?.();
    await bridge.release();
    setLocalAiCapabilityProbeForTest(undefined);
  }
});

test('ensureVisionReady coalesces concurrent init calls and fences against release()', async () => {
  globalThis.__laTestHooks.reset();
  const bridge = new LocalAiBridge();

  let initCalls = 0;
  let releaseCalls = 0;
  let init1Started;
  let releaseInit1;
  const started1 = new Promise((r) => { init1Started = r; });
  const gate1 = new Promise((r) => { releaseInit1 = r; });

  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  setLocalAiAdaptersForTest({
    textSearchImage: {
      init: async () => {
        initCalls += 1;
        if (initCalls === 1) {
          init1Started();
          await gate1;
        }
        return true;
      },
      insertImage: async () => true,
      deleteImage: async () => true,
      release: async () => { releaseCalls += 1; return true; },
      search: async () => []
    }
  });

  try {
    // Two concurrent searches must coalesce into a single vision init call.
    const s1 = bridge.searchImages('hub-r', 'mgr-r', 'alpha');
    await started1;
    const s2 = bridge.searchImages('hub-r', 'mgr-r', 'beta');
    await Promise.resolve();
    assert.equal(initCalls, 1, 'concurrent ensureVisionReady calls must coalesce into one init()');

    // Calling release() while init() is in flight must fence out the late init completion.
    const relPromise = bridge.release();
    releaseInit1();
    await Promise.all([s1, s2, relPromise]);

    assert.equal(releaseCalls, 1, 'late vision init after release() must immediately release its handle');

    // A new search after release() must re-initialize cleanly rather than assuming visionInitialized is still true.
    await bridge.searchImages('hub-r', 'mgr-r', 'gamma');
    assert.equal(initCalls, 2, 'bridge must re-init after release() instead of remaining stuck initialized');
  } finally {
    releaseInit1?.();
    await bridge.release();
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  }
});
