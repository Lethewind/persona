import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const store = new Map();
let updateCalls = 0;
let addCalls = 0;
let updateHook = null;
let addHook = null;

function aliasKey(map) {
  return new TextDecoder().decode(map.get('ALIAS'));
}

function makeAssetErr(code, msg) {
  const err = new Error(msg);
  err.code = code;
  return err;
}

globalThis.__asuTestHooks = {
  reset() {
    store.clear();
    updateCalls = 0;
    addCalls = 0;
    updateHook = null;
    addHook = null;
  },
  setUpdateHook(fn) { updateHook = fn; },
  setAddHook(fn) { addHook = fn; },
  stats() { return { updateCalls, addCalls }; },
  async query(queryMap) {
    const k = aliasKey(queryMap);
    if (!store.has(k)) throw makeAssetErr(24000002, 'not_found');
    const row = new Map();
    row.set('SECRET', store.get(k));
    return [row];
  },
  async update(queryMap, valuesMap) {
    updateCalls += 1;
    if (updateHook) await updateHook(queryMap, valuesMap, updateCalls);
    const k = aliasKey(queryMap);
    if (!store.has(k)) throw makeAssetErr(24000002, 'not_found');
    store.set(k, new Uint8Array(valuesMap.get('SECRET')));
  },
  async add(entryMap) {
    addCalls += 1;
    if (addHook) await addHook(entryMap, addCalls);
    const k = aliasKey(entryMap);
    if (store.has(k)) throw makeAssetErr(24000003, 'duplicated');
    store.set(k, new Uint8Array(entryMap.get('SECRET')));
  },
  async remove(queryMap) {
    const k = aliasKey(queryMap);
    if (!store.has(k)) throw makeAssetErr(24000002, 'not_found');
    store.delete(k);
  }
};

const stubs = new Map([
  ['@kit.ArkTS', `export const util = {
    TextEncoder: class { encodeInto(v) { return new TextEncoder().encode(v); } }
  };`],
  ['@kit.AssetStoreKit', `export const asset = {
    Tag: { ALIAS: 'ALIAS', SECRET: 'SECRET', RETURN_TYPE: 'RETURN_TYPE', ACCESSIBILITY: 'ACCESSIBILITY', AUTH_TYPE: 'AUTH_TYPE', SYNC_TYPE: 'SYNC_TYPE' },
    ReturnType: { ALL: 0 },
    Accessibility: { DEVICE_FIRST_UNLOCKED: 1 },
    AuthType: { NONE: 0 },
    SyncType: { NEVER: 0 },
    query: (q) => globalThis.__asuTestHooks.query(q),
    update: (q, v) => globalThis.__asuTestHooks.update(q, v),
    add: (e) => globalThis.__asuTestHooks.add(e),
    remove: (q) => globalThis.__asuTestHooks.remove(q)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'asu-race-stub:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('asu-race-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('asu-race-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { readScopedAssetSecret, upsertScopedAssetSecret } = await import(
  '../entry/src/main/ets/platform/AssetStoreUtil.ets'
);

test('concurrent upsertScopedAssetSecret retries update when asset.add fails with DUPLICATED (24000003)', async () => {
  globalThis.__asuTestHooks.reset();
  const enc = new TextEncoder();
  const dec = new TextDecoder();

  let bothUpdatesEntered;
  let releaseUpdates;
  const barrier = new Promise((resolve) => { bothUpdatesEntered = resolve; });
  const gate = new Promise((resolve) => { releaseUpdates = resolve; });
  let entered = 0;

  globalThis.__asuTestHooks.setUpdateHook(async (_q, _v, callNo) => {
    if (callNo <= 2) {
      entered += 1;
      if (entered === 2) bothUpdatesEntered();
      await gate;
    }
  });

  const p1 = upsertScopedAssetSecret('persona.test.v1:', 'hub-1', enc.encode('token-first'));
  const p2 = upsertScopedAssetSecret('persona.test.v1:', 'hub-1', enc.encode('token-second'));

  await barrier;
  releaseUpdates();
  await Promise.all([p1, p2]);

  const saved = await readScopedAssetSecret('persona.test.v1:', 'hub-1');
  assert.ok(saved, 'secret must be persisted after concurrent upsert');
  assert.equal(dec.decode(saved), 'token-second', 'second writer must retry update and persist its latest secret');
  assert.equal(globalThis.__asuTestHooks.stats().updateCalls, 3, 'second writer should retry update once after DUPLICATED');
});

test('upsertScopedAssetSecret still throws storage_unavailable for non-DUPLICATED asset.add errors', async () => {
  globalThis.__asuTestHooks.reset();
  const enc = new TextEncoder();

  globalThis.__asuTestHooks.setAddHook(async () => {
    throw makeAssetErr(24000001, 'access_denied');
  });

  await assert.rejects(
    () => upsertScopedAssetSecret('persona.test.v1:', 'hub-err', enc.encode('token-x')),
    { message: 'storage_unavailable' }
  );
  assert.equal(globalThis.__asuTestHooks.stats().updateCalls, 1, 'non-DUPLICATED add failure must not retry update');
});
