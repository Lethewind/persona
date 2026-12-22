import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/LocalStore') return { url: 'rtpr-stub:local-store', shortCircuit: true };
    if (specifier === '../platform/HubTransport') return { url: 'rtpr-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'rtpr-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'rtpr-stub:local-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class LocalStore {
            data = new Map();
            async get(k) { return this.data.get(k) || ''; }
            async put(k, v) { this.data.set(k, v); }
          }
        `
      };
    }
    if (url === 'rtpr-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', _u = false, _p = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (url === 'rtpr-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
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

const { ReplyTranslationOwner, ReplyTranslationStore } = await import(
  '../entry/src/main/ets/models/ReplyTranslationStore.ets'
);
const { LocalStore } = await import('rtpr-stub:local-store');
const { HttpFailure } = await import('rtpr-stub:transport');

test('stale fetchRemotePrefs response does not overwrite a newer saveRemotePrefs or newer fetchRemotePrefs', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();

  let resolveOldGet;
  let get1Started;
  const oldGetGate = new Promise((resolve) => { resolveOldGet = resolve; });
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  let getCount = 0;

  const owner = new ReplyTranslationOwner(
    'scope-1',
    async (_path, method, body) => {
      if (method === 'GET') {
        getCount++;
        if (getCount === 1) {
          get1Started();
          await oldGetGate;
          return { translate: { enabled: false, target: 'zh-CN', mail: true } };
        }
        return { translate: { enabled: true, target: 'ja', mail: false } };
      }
      return body;
    },
    async () => 'dev-1'
  );

  // 1. Start GET #1 (slow), wait until its HTTP request is in flight, then save new prefs.
  const slowGet = store.fetchRemotePrefs(owner);
  await get1InFlight;
  const saved = await store.saveRemotePrefs(owner, local, { enabled: true, target: 'en', mail: false });
  assert.equal(saved, true);
  assert.deepEqual(store.prefs, { enabled: true, target: 'en', mail: false });

  // Stale GET #1 resolves afterwards and must NOT overwrite the saved prefs.
  resolveOldGet();
  await slowGet;
  assert.deepEqual(store.prefs, { enabled: true, target: 'en', mail: false });

  // 2. Two overlapping GETs: wait until GET A is in flight, then run GET B, then resolve GET A.
  let resolveGetA;
  let getAStarted;
  const getAGate = new Promise((resolve) => { resolveGetA = resolve; });
  const getAInFlight = new Promise((resolve) => { getAStarted = resolve; });
  let secondPhaseCount = 0;
  const owner2 = new ReplyTranslationOwner(
    'scope-1',
    async () => {
      secondPhaseCount++;
      if (secondPhaseCount === 1) {
        getAStarted();
        await getAGate;
        return { translate: { enabled: false, target: 'zh-CN', mail: true } };
      }
      return { translate: { enabled: true, target: 'fr', mail: true } };
    },
    async () => 'dev-1'
  );
  const getA = store.fetchRemotePrefs(owner2);
  await getAInFlight;
  const getB = store.fetchRemotePrefs(owner2);
  await getB;
  assert.deepEqual(store.prefs, { enabled: true, target: 'fr', mail: true });
  resolveGetA();
  await getA;
  assert.deepEqual(store.prefs, { enabled: true, target: 'fr', mail: true });
});

test('overlapping failed saveRemotePrefs calls revert to the last confirmed state instead of an unconfirmed optimistic write', async () => {
  const store = new ReplyTranslationStore();
  const local = new LocalStore();
  await local.put('device:translate.prefs', JSON.stringify({ enabled: false, target: 'zh-Hans', mail: true }));
  await store.loadLocalPrefs(local);
  assert.deepEqual(store.prefs, { enabled: false, target: 'zh-Hans', mail: true });

  let rejectFirst;
  let rejectSecond;
  let putCount = 0;
  const owner = new ReplyTranslationOwner(
    'scope-1',
    async () => {
      putCount++;
      if (putCount === 1) {
        return new Promise((_resolve, reject) => { rejectFirst = reject; });
      }
      return new Promise((_resolve, reject) => { rejectSecond = reject; });
    },
    async () => 'dev-1'
  );

  // User rapidly toggles enabled -> true, then target -> 'en', and both PUTs fail.
  const first = store.saveRemotePrefs(owner, local, { enabled: true, target: 'zh-Hans', mail: true });
  const second = store.saveRemotePrefs(owner, local, { enabled: true, target: 'en', mail: true });
  await Promise.resolve();
  await Promise.resolve();

  rejectFirst(new HttpFailure(503, 'hub_unavailable'));
  rejectSecond(new HttpFailure(503, 'hub_unavailable'));
  const [ok1, ok2] = await Promise.all([first, second]);
  assert.equal(ok1, false);
  assert.equal(ok2, false);
  assert.deepEqual(
    store.prefs,
    { enabled: false, target: 'zh-Hans', mail: true },
    'prefs must revert to the last confirmed value rather than the failed first optimistic state'
  );
  assert.equal(store.savingPrefs, false);
});
