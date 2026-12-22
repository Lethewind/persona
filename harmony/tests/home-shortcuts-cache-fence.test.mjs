import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let setVisibleImpl = async () => {};
let storeGetImpl = async () => '';
let storePutManyImpl = async () => {};
let storeUpdateImpl = async (_ctx, _keys, mutator) => mutator({}).result;

const state = {
  visCalls: [],
  putManyCalls: [],
  storeData: new Map()
};

globalThis.canIUse = () => true;

globalThis.__hsTestHooks = {
  reset() {
    state.visCalls.length = 0;
    state.putManyCalls.length = 0;
    state.storeData.clear();
    setVisibleImpl = async () => {};
    storeGetImpl = async (_ctx, key) => state.storeData.get(key) || '';
    storePutManyImpl = async (_ctx, writes) => {
      for (const [k, v] of Object.entries(writes)) state.storeData.set(k, v);
    };
    storeUpdateImpl = async (_ctx, keys, mutator) => {
      const current = {};
      for (const k of keys) current[k] = state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) state.storeData.set(k, v);
      }
      return out.result;
    };
  },
  setVisibleHandler(fn) { setVisibleImpl = fn; },
  setStoreGet(fn) { storeGetImpl = fn; },
  setStorePutMany(fn) { storePutManyImpl = fn; },
  setStoreUpdate(fn) { storeUpdateImpl = fn; },
  state,
  setShortcutVisibleForSelf: async (id, visible) => {
    state.visCalls.push({ id, visible });
    return await setVisibleImpl(id, visible);
  },
  storeGet: (...args) => storeGetImpl(...args),
  storePutMany: async (ctx, writes, prefs) => {
    state.putManyCalls.push({ writes: { ...writes }, prefs });
    return await storePutManyImpl(ctx, writes, prefs);
  },
  storeUpdate: (...args) => storeUpdateImpl(...args),
  readSyncMirror: (_ctx, key) => state.storeData.get(key) || ''
};

const stubs = new Map([
  ['@kit.FormKit', `export const formInfo = { FormParam: { IDENTITY_KEY: 'form_identity' } };`],
  ['@kit.AbilityKit', `export const common = {};
  export const shortcutManager = {
    isShortcutSupported: () => true,
    getAllShortcutInfoForSelf: async () => [],
    setShortcutVisibleForSelf: (id, v) => globalThis.__hsTestHooks.setShortcutVisibleForSelf(id, v)
  };`],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k])
  };`],
  ['./WidgetSharedStore', `export const widgetSharedStore = {
    get: (...args) => globalThis.__hsTestHooks.storeGet(...args),
    putMany: (...args) => globalThis.__hsTestHooks.storePutMany(...args),
    update: (...args) => globalThis.__hsTestHooks.storeUpdate(...args),
    readSyncMirror: (...args) => globalThis.__hsTestHooks.readSyncMirror(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'hs-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('hs-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('hs-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeHomeShortcutsController, HOME_SHORTCUTS_RECENTS_KEY } =
  await import('../entry/src/main/ets/platform/NativeHomeShortcuts.ets');

test('failed setShortcutVisibleForSelf does not poison visibilityCache so retries succeed', async () => {
  globalThis.__hsTestHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  let failOnce = true;
  globalThis.__hsTestHooks.setVisibleHandler(async () => {
    if (failOnce) {
      failOnce = false;
      throw new Error('launcher IPC busy');
    }
  });

  await ctrl.setShortcutVisible('recent_chat_1', true);
  assert.equal(globalThis.__hsTestHooks.state.visCalls.length, 1);

  // Retry after transient failure must NOT be skipped by a poisoned visibilityCache.
  await ctrl.setShortcutVisible('recent_chat_1', true);
  assert.equal(
    globalThis.__hsTestHooks.state.visCalls.length,
    2,
    'failed visibility update must not poison visibilityCache and block retries'
  );

  // Subsequent identical call after success SHOULD be deduplicated.
  await ctrl.setShortcutVisible('recent_chat_1', true);
  assert.equal(globalThis.__hsTestHooks.state.visCalls.length, 2);
});

test('failed widgetSharedStore.putMany does not poison lastRecentsSerialized so retries persist', async () => {
  globalThis.__hsTestHooks.reset();
  const ctrl = new NativeHomeShortcutsController();
  const items = [
    { slot: 0, shortcutId: 'recent_chat_1', profile: 'hub-a', manager: 'm', machine: 'mac', session: 's1', title: 'Chat', kind: 'conversation', updatedAtMs: 5000 }
  ];

  let failOnce = true;
  globalThis.__hsTestHooks.setStorePutMany(async (_ctx, writes) => {
    if (failOnce) {
      failOnce = false;
      throw new Error('sqlite busy');
    }
    for (const [k, v] of Object.entries(writes)) {
      globalThis.__hsTestHooks.state.storeData.set(k, v);
    }
  });

  await ctrl.persistRecentChats({}, items);
  assert.equal(globalThis.__hsTestHooks.state.putManyCalls.length, 1);
  assert.equal(globalThis.__hsTestHooks.state.storeData.has(HOME_SHORTCUTS_RECENTS_KEY), false);

  // Retry with the same items must persist instead of returning early from poisoned lastRecentsSerialized.
  await ctrl.persistRecentChats({}, items);
  assert.equal(
    globalThis.__hsTestHooks.state.putManyCalls.length,
    2,
    'failed putMany must not poison lastRecentsSerialized and block retries'
  );
  assert.equal(globalThis.__hsTestHooks.state.storeData.has(HOME_SHORTCUTS_RECENTS_KEY), true);
});

test('clearOnForget during in-flight syncFromCandidates prevents stale sync from re-showing forgotten Hub shortcuts', async () => {
  globalThis.__hsTestHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  let putStarted;
  let releasePut;
  const started = new Promise((r) => { putStarted = r; });
  const gate = new Promise((r) => { releasePut = r; });

  globalThis.__hsTestHooks.setStorePutMany(async (_ctx, writes) => {
    putStarted();
    await gate;
    for (const [k, v] of Object.entries(writes)) {
      globalThis.__hsTestHooks.state.storeData.set(k, v);
    }
  });

  const candidates = [
    { profile: 'hub-a', manager: 'personal', machine: 'm1', session: 's1', title: 'Secret Hub A Chat', kind: 'conversation', updatedAtMs: 5000 }
  ];

  const syncPromise = ctrl.syncFromCandidates({}, candidates, 1, true, false);
  await started;

  // User forgets hub-a while syncFromCandidates is awaiting putMany.
  const forgetPromise = ctrl.clearOnForget('hub-a', {}, 'hub-a');
  await forgetPromise;

  // Release the stale syncFromCandidates — it must NOT re-show recent_chat_1 or needs_you.
  releasePut();
  await syncPromise;

  const recentCalls = globalThis.__hsTestHooks.state.visCalls.filter((c) => c.id === 'recent_chat_1');
  assert.ok(recentCalls.length > 0);
  assert.equal(
    recentCalls.at(-1).visible,
    false,
    'stale syncFromCandidates after clearOnForget must not re-show forgotten Hub dynamic shortcuts'
  );
});

test('clearOnForget during in-flight loadRecentChats prevents stale read from resurrecting forgotten Hub entries', async () => {
  globalThis.__hsTestHooks.reset();
  const ctrl = new NativeHomeShortcutsController();

  const stalePayload = JSON.stringify([
    { slot: 0, shortcutId: 'recent_chat_1', profile: 'hub-a', manager: 'personal', machine: 'm1', session: 's1', title: 'Old Chat', kind: 'conversation', updatedAtMs: 5000 }
  ]);
  globalThis.__hsTestHooks.state.storeData.set(HOME_SHORTCUTS_RECENTS_KEY, stalePayload);

  let getStarted;
  let releaseGet;
  const started = new Promise((r) => { getStarted = r; });
  const gate = new Promise((r) => { releaseGet = r; });

  globalThis.__hsTestHooks.setStoreGet(async () => {
    getStarted();
    await gate;
    return stalePayload;
  });

  const loadPromise = ctrl.loadRecentChats({});
  await started;

  // User forgets hub-a while loadRecentChats is still awaiting SQLite read.
  await ctrl.clearOnForget('hub-a', {}, 'hub-a');

  releaseGet();
  await loadPromise;

  assert.deepEqual(
    ctrl.readCachedRecentChatsSync({}),
    [],
    'stale loadRecentChats resolving after clearOnForget must not resurrect forgotten Hub entries in memory'
  );
});

test('Quick Record requires an internal caller even for a registered form and rejects public links', () => {
  globalThis.__hsTestHooks.reset();
  const ctrl = new NativeHomeShortcutsController();
  const context = { applicationInfo: { name: 'app' } };
  const params = { personaWidgetAction: 'quick_record', form_identity: 'f1' };
  const internal = { 'ohos.aafwk.param.callerBundleName': 'app' };
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', params), false);
  state.storeData.set('form_names', JSON.stringify({ f1: 'AgentsPulseWidget', f2: 'QuickRecordWidget' }));
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', params), false);
  const registered = { ...params, form_identity: 'f2' };
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', registered), false, 'a stale name is not registration');
  state.storeData.set('form_ids', JSON.stringify(['f1', 'f2']));
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', params), false);
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', registered), false);
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', { ...registered, 'ohos.aafwk.param.callerBundleName': 'other' }), false);
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', { ...registered, ...internal }), true);
  assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', internal), true);
  const uri = 'persona://open?dest=recording&autoStart=1';
  for (const launch of [registered, internal]) {
    assert.equal(ctrl.verifiedQuickRecordLaunch(context, uri, launch), false);
    for (const key of ['uri', 'deep_link', 'personaXiaoYiUri']) {
      assert.equal(ctrl.verifiedQuickRecordLaunch(context, '', { ...launch, [key]: uri }), false);
    }
  }
});
