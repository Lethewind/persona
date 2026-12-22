import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const assetStore = new Map();
let uuidSeq = 0;
let queryHook = null;
let addHook = null;

function keyOf(assetMap) {
  const raw = assetMap.get('ALIAS');
  return new TextDecoder().decode(raw);
}

function notFoundErr() {
  const e = new Error('not_found');
  e.code = 24000002;
  return e;
}

globalThis.__cvTestHooks = {
  reset() {
    assetStore.clear();
    uuidSeq = 0;
    queryHook = null;
    addHook = null;
  },
  setQueryHook(fn) { queryHook = fn; },
  setAddHook(fn) { addHook = fn; },
  uuidCount() { return uuidSeq; },
  nextUuid() { return 'vault-uuid-' + String(++uuidSeq); },
  async query(queryMap) {
    if (queryHook) await queryHook(queryMap);
    const k = keyOf(queryMap);
    if (!assetStore.has(k)) throw notFoundErr();
    const row = new Map();
    row.set('SECRET', assetStore.get(k));
    return [row];
  },
  async update(queryMap, valuesMap) {
    const k = keyOf(queryMap);
    if (!assetStore.has(k)) throw notFoundErr();
    assetStore.set(k, valuesMap.get('SECRET'));
  },
  async add(entryMap) {
    if (addHook) await addHook(entryMap);
    const k = keyOf(entryMap);
    assetStore.set(k, entryMap.get('SECRET'));
  },
  async remove(queryMap) {
    const k = keyOf(queryMap);
    if (!assetStore.has(k)) throw notFoundErr();
    assetStore.delete(k);
  }
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.ConfidentialSpaceKit', 'export const confidentialSpace = { runApp: async () => { throw new Error("unused"); } };'],
  ['@kit.ArkTS', `export const util = {
    generateRandomUUID: () => globalThis.__cvTestHooks.nextUuid(),
    TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } },
    TextDecoder: { create: (_enc, opts) => ({ decodeToString: (b) => new TextDecoder('utf-8', opts).decode(b) }) }
  };`],
  ['@kit.AssetStoreKit', `export const asset = {
    Tag: { ALIAS: 'ALIAS', SECRET: 'SECRET', RETURN_TYPE: 'RETURN_TYPE', ACCESSIBILITY: 'ACCESSIBILITY', AUTH_TYPE: 'AUTH_TYPE', SYNC_TYPE: 'SYNC_TYPE' },
    ReturnType: { ALL: 0 },
    Accessibility: { DEVICE_FIRST_UNLOCKED: 1 },
    AuthType: { NONE: 0 },
    SyncType: { NEVER: 0 },
    query: (q) => globalThis.__cvTestHooks.query(q),
    update: (q, v) => globalThis.__cvTestHooks.update(q, v),
    add: (e) => globalThis.__cvTestHooks.add(e),
    remove: (q) => globalThis.__cvTestHooks.remove(q)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'cv-race-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('cv-race-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('cv-race-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ConfidentialVault } = await import('../entry/src/main/ets/platform/ConfidentialVault.ets');

test('concurrent ConfidentialVault.ensureProtectionKey calls share a single persisted key instead of generating divergent keys', async () => {
  globalThis.__cvTestHooks.reset();
  const vault = new ConfidentialVault({});

  let query1Started;
  let releaseQuery1;
  const query1InFlight = new Promise((resolve) => { query1Started = resolve; });
  const query1Gate = new Promise((resolve) => { releaseQuery1 = resolve; });
  let queries = 0;
  globalThis.__cvTestHooks.setQueryHook(async () => {
    queries++;
    if (queries === 1) {
      query1Started();
      await query1Gate;
    }
  });

  const p1 = vault.ensureProtectionKey('hub-a');
  await query1InFlight;
  const p2 = vault.ensureProtectionKey('hub-a');

  releaseQuery1();
  const [k1, k2] = await Promise.all([p1, p2]);

  assert.equal(k1, k2, 'concurrent ensureProtectionKey calls must return the same key');
  assert.equal(globalThis.__cvTestHooks.uuidCount(), 1, 'key must only be generated once');
  assert.equal(await vault.getSecret('hub-a'), k1, 'persisted secret must match returned key');
});

test('ConfidentialVault.remove during in-flight ensureProtectionKey does not resurrect a secret for the deleted Hub', async () => {
  globalThis.__cvTestHooks.reset();
  const vault = new ConfidentialVault({});

  // Case A: remove() runs while initial getSecret() is in flight.
  let queryStarted;
  let releaseQuery;
  const queryInFlight = new Promise((resolve) => { queryStarted = resolve; });
  const queryGate = new Promise((resolve) => { releaseQuery = resolve; });
  globalThis.__cvTestHooks.setQueryHook(async () => {
    globalThis.__cvTestHooks.setQueryHook(null);
    queryStarted();
    await queryGate;
  });

  const pendingA = vault.ensureProtectionKey('hub-del-a');
  await queryInFlight;
  await vault.remove('hub-del-a');
  releaseQuery();
  const keyA = await pendingA;

  assert.equal(keyA, '', 'ensureProtectionKey cancelled by remove() must return empty string');
  assert.equal(await vault.getSecret('hub-del-a'), null, 'deleted Hub must not have a secret resurrected in AssetStore');

  // Case B: remove() runs while asset.add() inside putSecret() is already in flight.
  let addStarted;
  let releaseAdd;
  const addInFlight = new Promise((resolve) => { addStarted = resolve; });
  const addGate = new Promise((resolve) => { releaseAdd = resolve; });
  globalThis.__cvTestHooks.setAddHook(async () => {
    globalThis.__cvTestHooks.setAddHook(null);
    addStarted();
    await addGate;
  });

  const pendingB = vault.ensureProtectionKey('hub-del-b');
  await addInFlight;
  await vault.remove('hub-del-b');
  releaseAdd();
  const keyB = await pendingB;

  assert.equal(keyB, '', 'ensureProtectionKey invalidated during add() must return empty string');
  assert.equal(await vault.getSecret('hub-del-b'), null, 'secret written concurrently with remove() must be cleaned up');
});
