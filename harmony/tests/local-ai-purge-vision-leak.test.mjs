import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const prefsBacking = new Map();

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkData') return { url: 'laipv-stub:arkdata', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'laipv-stub:kit', shortCircuit: true };
    }
    if (specifier === './IndexedArchiveStore') return { url: 'laipv-stub:archive', shortCircuit: true };
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'laipv-stub:arkdata') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export const relationalStore = { SecurityLevel: { S3: 3 } };
          export const preferences = {
            async getPreferences() {
              const store = globalThis.__laipvPrefs;
              return {
                getAllSync() {
                  const out = {};
                  for (const [k, v] of store.entries()) out[k] = v;
                  return out;
                },
                putSync(k, v) { store.set(k, v); },
                deleteSync(k) { store.delete(k); },
                async flush() {}
              };
            }
          };
        `
      };
    }
    if (url === 'laipv-stub:kit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const common = {}; export const localChatModel = {}; export const retrieval = {}; export const textSearchImage = {};'
      };
    }
    if (url === 'laipv-stub:archive') {
      return { format: 'module', shortCircuit: true, source: 'export const ARCHIVE_DB_NAME = "persona_archive.db";' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

globalThis.__laipvPrefs = prefsBacking;

const { LocalAiBridge, setLocalAiAdaptersForTest, setLocalAiCapabilityProbeForTest } = await import(
  '../entry/src/main/ets/platform/LocalAiBridge.ets'
);
const { toAlphanumericVisionScope } = await import('../entry/src/main/ets/core/LocalRagEngine.ts');

test('LocalAiBridge.indexImage cleans up vision index when purgeHub runs during init or insertImage', async (t) => {
  prefsBacking.clear();
  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  t.after(() => {
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  });

  // Case 1: purgeHub runs while callVisionInsert is in flight (even if allowHub re-enables hub afterwards).
  let insertStarted;
  let releaseInsert;
  const insertInFlight = new Promise((resolve) => { insertStarted = resolve; });
  const insertGate = new Promise((resolve) => { releaseInsert = resolve; });
  const liveIndex = new Set();

  setLocalAiAdaptersForTest({
    textSearchImage: {
      async init() { return true; },
      async insertImage(imagePath, scope) {
        insertStarted();
        await insertGate;
        liveIndex.add(scope + '::' + imagePath);
        return true;
      },
      async search() { return []; },
      async deleteImage(imagePath, scope) {
        liveIndex.delete(scope + '::' + imagePath);
        return true;
      },
      async release() { return true; }
    }
  });

  const bridge1 = new LocalAiBridge();
  await bridge1.initialize({});
  const indexing = bridge1.indexImage('hub-race', 'mgr', {
    imagePath: '/cache/hub-race/secret.png',
    sessionId: 's1',
    machineId: 'm1',
    itemId: 'i1',
    title: 'Secret',
    caption: 'Secret diagram',
    updatedAt: 1000
  });
  await insertInFlight;
  await bridge1.purgeHub('hub-race');
  // Re-pairing the same hub ID before insertImage resolves must still clean up the pre-purge insert.
  bridge1.allowHub('hub-race');
  releaseInsert();
  const indexed = await indexing;
  assert.equal(indexed, false, 'pre-purge indexImage must not report success after hub purge');
  assert.equal(liveIndex.size, 0, 'in-flight insertImage that landed after purgeHub must be deleted from textSearchImage');

  // Case 2: purgeHub runs while ensureVisionReady (init) is pending — insertImage must never be called.
  let initStarted;
  let releaseInit;
  const initInFlight = new Promise((resolve) => { initStarted = resolve; });
  const initGate = new Promise((resolve) => { releaseInit = resolve; });
  const insertedAfterInit = [];

  let initCalls = 0;
  setLocalAiAdaptersForTest({
    textSearchImage: {
      async init() {
        initCalls++;
        if (initCalls === 1) {
          initStarted();
          await initGate;
        }
        return true;
      },
      async insertImage(imagePath, scope) {
        insertedAfterInit.push(scope + '::' + imagePath);
        return true;
      },
      async search() { return []; },
      async deleteImage() { return true; },
      async release() { return true; }
    }
  });

  const bridge2 = new LocalAiBridge();
  await bridge2.initialize({});
  const indexing2 = bridge2.indexImage('hub-init-race', 'mgr', {
    imagePath: '/cache/hub-init-race/secret.png',
    sessionId: 's2',
    machineId: 'm2',
    itemId: 'i2',
    title: 'Secret 2',
    caption: 'Secret 2',
    updatedAt: 2000
  });
  await initInFlight;
  const purging2 = bridge2.purgeHub('hub-init-race');
  await purging2;
  releaseInit();
  const indexed2 = await indexing2;
  assert.equal(indexed2, false);
  assert.deepEqual(insertedAfterInit, [], 'insertImage must not run after hub was purged during vision init');
});

test('LocalAiBridge.purgeHub called before initialize() deletes persisted forgotten-hub images from textSearchImage', async (t) => {
  prefsBacking.clear();
  setLocalAiCapabilityProbeForTest((cap) => cap === 'SystemCapability.AI.Vision.VisionBase');
  t.after(() => {
    setLocalAiAdaptersForTest(undefined);
    setLocalAiCapabilityProbeForTest(undefined);
  });

  const oldScope = toAlphanumericVisionScope('hub-old', 'mgr');
  const keepScope = toAlphanumericVisionScope('hub-keep', 'mgr');
  prefsBacking.set('hub:' + encodeURIComponent('hub-old'), JSON.stringify([
    { imagePath: '/cache/old/a.png', scope: oldScope, hubId: 'hub-old', managerId: 'mgr', updatedAt: 100 },
    { imagePath: '/cache/old/b.png', scope: oldScope, hubId: 'hub-old', managerId: 'mgr', updatedAt: 200 }
  ]));
  prefsBacking.set('hub:' + encodeURIComponent('hub-keep'), JSON.stringify([
    { imagePath: '/cache/keep/c.png', scope: keepScope, hubId: 'hub-keep', managerId: 'mgr', updatedAt: 300 }
  ]));

  const deleted = [];
  setLocalAiAdaptersForTest({
    textSearchImage: {
      async init() { return true; },
      async insertImage() { return true; },
      async search() { return []; },
      async deleteImage(imagePath, scope) {
        deleted.push({ imagePath, scope });
        return true;
      },
      async release() { return true; }
    }
  });

  const bridge = new LocalAiBridge();
  await bridge.purgeHub('hub-old');
  await bridge.initialize({});

  assert.deepEqual(deleted, [
    { imagePath: '/cache/old/a.png', scope: oldScope },
    { imagePath: '/cache/old/b.png', scope: oldScope }
  ], 'persisted entries for a pre-init purged hub must be deleted from textSearchImage during initialize');
  assert.equal(prefsBacking.has('hub:' + encodeURIComponent('hub-old')), false);
  assert.equal(prefsBacking.has('hub:' + encodeURIComponent('hub-keep')), true);
});
