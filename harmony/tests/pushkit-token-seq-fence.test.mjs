import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let getTokenImpl = async () => 'tok-1';
let tokenUpdateListener = null;

globalThis.__pkTestHooks = {
  reset() {
    getTokenImpl = async () => 'tok-1';
    tokenUpdateListener = null;
  },
  setGetToken(fn) { getTokenImpl = fn; },
  emitTokenUpdate(tok) { tokenUpdateListener?.(tok); },
  getToken: () => getTokenImpl(),
  on(event, _ability, cb) {
    if (event === 'tokenUpdate') tokenUpdateListener = cb;
  },
  off(event, cb) {
    if (event === 'tokenUpdate' && tokenUpdateListener === cb) tokenUpdateListener = null;
  },
  receiveMessage() {}
};

const stubs = new Map([
  ['@kit.PushKit', `export const pushService = {
    getToken: () => globalThis.__pkTestHooks.getToken(),
    on: (ev, ab, cb) => globalThis.__pkTestHooks.on(ev, ab, cb),
    off: (ev, cb) => globalThis.__pkTestHooks.off(ev, cb),
    receiveMessage: (ch, ab, cb) => globalThis.__pkTestHooks.receiveMessage(ch, ab, cb)
  };`],
  ['@kit.AbilityKit', 'export {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'pk-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('pk-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('pk-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativePushKit } = await import('../entry/src/main/ets/platform/NativePushKit.ets');

test('stale registerWithHub failure does not clobber newer token rotation registration', async () => {
  globalThis.__pkTestHooks.reset();
  const pk = new NativePushKit();
  const changes = [];
  let resolveOld;
  const oldGate = new Promise((r) => { resolveOld = r; });

  await pk.initialize({}, {
    onRegistrationChange: (registered, token) => changes.push({ registered, token })
  });
  changes.length = 0;

  const pOld = pk.registerWithHub(async (tok) => {
    if (tok === 'tok-1') return await oldGate;
    return true;
  });

  // Token rotates while tok-1 registration is still in flight; tok-2 succeeds immediately.
  globalThis.__pkTestHooks.emitTokenUpdate('tok-2');
  await new Promise((r) => setImmediate(r));
  assert.equal(pk.token, 'tok-2');
  assert.equal(pk.registered, true);
  assert.equal(pk.status, 'registered');

  // Old tok-1 registration now fails — must NOT overwrite tok-2's registered=true state.
  resolveOld(false);
  await pOld;

  assert.equal(pk.token, 'tok-2');
  assert.equal(pk.registered, true, 'stale registration failure must not clear newer registered state');
  assert.equal(pk.status, 'registered');
  assert.deepEqual(changes, [{ registered: true, token: 'tok-2' }]);
  pk.shutdown();
});

test('shutdown during in-flight registerWithHub prevents late registered=true commit', async () => {
  globalThis.__pkTestHooks.reset();
  const pk = new NativePushKit();
  const changes = [];
  let resolveReg;
  const regGate = new Promise((r) => { resolveReg = r; });

  await pk.initialize({}, {
    onRegistrationChange: (registered, token) => changes.push({ registered, token })
  });
  changes.length = 0;

  const pending = pk.registerWithHub(async () => await regGate);
  pk.shutdown();
  resolveReg(true);
  const res = await pending;

  assert.equal(res, false, 'superseded applyToken after shutdown must return false');
  assert.equal(pk.registered, false, 'shutdown must prevent late applyToken from setting registered=true');
  assert.deepEqual(changes, []);
});

test('stale inspectToken does not roll back a newer registered token', async () => {
  globalThis.__pkTestHooks.reset();
  const pk = new NativePushKit();
  const changes = [];

  await pk.initialize({}, {
    registerToken: async () => true,
    onRegistrationChange: (registered, token) => changes.push({ registered, token })
  });
  changes.length = 0;

  let resolveInspect;
  const inspectGate = new Promise((r) => { resolveInspect = r; });
  globalThis.__pkTestHooks.setGetToken(async () => await inspectGate);

  const inspectPromise = pk.inspectToken();

  // While inspectToken is awaiting getToken(), PushKit delivers tok-new and registers it.
  globalThis.__pkTestHooks.emitTokenUpdate('tok-new');
  await new Promise((r) => setImmediate(r));
  assert.equal(pk.token, 'tok-new');
  assert.equal(pk.registered, true);

  // Stale inspectToken resolves with tok-1 — must NOT roll back token or clear registered.
  resolveInspect('tok-1');
  await inspectPromise;

  assert.equal(pk.token, 'tok-new', 'stale inspectToken must not overwrite newer token');
  assert.equal(pk.registered, true, 'stale inspectToken must not clear registered state');
  assert.deepEqual(changes, [{ registered: true, token: 'tok-new' }]);
  pk.shutdown();
});

test('read-only inspectToken during in-flight registerWithHub does not abort registration', async () => {
  globalThis.__pkTestHooks.reset();
  const pk = new NativePushKit();
  const changes = [];
  let resolveReg;
  const regGate = new Promise((r) => { resolveReg = r; });

  await pk.initialize({}, {
    onRegistrationChange: (registered, token) => changes.push({ registered, token })
  });
  changes.length = 0;

  const regPromise = pk.registerWithHub(async () => await regGate);

  // Opening Diagnostics while registerWithHub is awaiting the Hub response must not cancel it.
  await pk.inspectToken();

  resolveReg(true);
  const ok = await regPromise;

  assert.equal(ok, true, 'read-only inspectToken must not abort in-flight registerWithHub');
  assert.equal(pk.registered, true);
  assert.equal(pk.status, 'registered');
  assert.deepEqual(changes, [{ registered: true, token: 'tok-1' }]);
  pk.shutdown();
});
