import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let changeCount = 1;
let getDataImpl = null;
let detectPatternsImpl = null;
let getMimeTypesImpl = null;
let hasDataSyncImpl = () => true;

globalThis.canIUse = () => true;

globalThis.__clipTestHooks = {
  reset() {
    changeCount = 1;
    hasDataSyncImpl = () => true;
    getMimeTypesImpl = () => [];
    detectPatternsImpl = async () => [0];
    getDataImpl = async () => ({
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'https://example.com'
    });
  },
  setChangeCount(n) { changeCount = n; },
  getChangeCount: () => changeCount,
  setGetData(fn) { getDataImpl = fn; },
  setDetectPatterns(fn) { detectPatternsImpl = fn; },
  setGetMimeTypes(fn) { getMimeTypesImpl = fn; },
  setHasDataSync(fn) { hasDataSyncImpl = fn; },
  getData: () => getDataImpl(),
  detectPatterns: (w) => detectPatternsImpl(w),
  getMimeTypes: () => getMimeTypesImpl(),
  hasDataSync: () => hasDataSyncImpl()
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export {};'],
  ['@kit.ArkData', `const storeMap = new Map();
  export const preferences = {
    async getPreferences() {
      return {
        getSync: (k, d) => (storeMap.has(k) ? storeMap.get(k) : d),
        putSync: (k, v) => { storeMap.set(k, v); },
        async flush() {}
      };
    }
  };`],
  ['@kit.BasicServicesKit', `export const pasteboard = {
    Pattern: { URL: 0, HTTP_URL: 1, EMAIL_ADDRESS: 2, NUMBER: 3, FLIGHT_NUMBER: 4 },
    getSystemPasteboard: () => ({
      getChangeCount: () => globalThis.__clipTestHooks.getChangeCount(),
      hasDataSync: () => globalThis.__clipTestHooks.hasDataSync(),
      getMimeTypes: () => globalThis.__clipTestHooks.getMimeTypes(),
      detectPatterns: (w) => globalThis.__clipTestHooks.detectPatterns(w),
      getData: () => globalThis.__clipTestHooks.getData()
    })
  };`],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k]),
    object: (o, k) => (o && typeof o[k] === 'object' && o[k] ? o[k] : {}),
    payload: (keys, vals) => {
      const out = {};
      for (let i = 0; i < keys.length; i++) out[keys[i]] = vals[i];
      return out;
    }
  };
  export class ResourceRow {}`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'clip-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('clip-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('clip-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeClipboardOfferWatcher } = await import('../entry/src/main/ets/platform/NativeClipboardOffer.ets');

function makeModel(machineId, calls) {
  let gen = 1;
  let scope = '["hub-1","personal"]';
  const repoObj = {
    async call(path, method, body) {
      calls.push({ path, method, body });
      return {};
    }
  };
  return {
    connected: true,
    demo: false,
    machines: [
      {
        id: machineId,
        title: 'Work Mac',
        state: 'online',
        data: () => ({ id: machineId, name: 'Work Mac', path: machineId, online: true, clipboard: { usable: true } })
      }
    ],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    repo: () => repoObj,
    switchHub(nextScope) {
      gen++;
      scope = nextScope;
    }
  };
}

test('readClipboardTextOnTap rejects clipboard text if changeCount mutated during consent getData()', async () => {
  globalThis.__clipTestHooks.reset();
  const watcher = new NativeClipboardOfferWatcher();
  globalThis.__clipTestHooks.setChangeCount(10);

  globalThis.__clipTestHooks.setGetData(async () => {
    // While OS pasteboard consent prompt is open, user copies a password in another app (changeCount bumps 10 -> 11).
    globalThis.__clipTestHooks.setChangeCount(11);
    return {
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'super-secret-password'
    };
  });

  const text = await watcher.readClipboardTextOnTap(10);
  assert.equal(
    text,
    '',
    'clipboard mutation during consent getData() must NOT return newly copied sensitive text'
  );
});

test('refreshInlineMetadata does not resurrect inlineKind after consumeInlineOffer or background during detectPatterns()', async () => {
  globalThis.__clipTestHooks.reset();
  const watcher = new NativeClipboardOfferWatcher();
  globalThis.__clipTestHooks.setChangeCount(20);
  globalThis.__clipTestHooks.setHasDataSync(() => true);
  globalThis.__clipTestHooks.setGetMimeTypes(() => []);

  let detectStarted;
  let releaseDetect;
  const started = new Promise((r) => { detectStarted = r; });
  const gate = new Promise((r) => { releaseDetect = r; });

  globalThis.__clipTestHooks.setDetectPatterns(async () => {
    detectStarted();
    await gate;
    return [0]; // URL
  });

  watcher.inlineComposerFocused = true;
  const refreshPromise = watcher.refreshInlineMetadata();
  await started;

  // User already consumes/pastes the inline offer while detectPatterns() is awaiting.
  watcher.consumeInlineOffer();
  assert.equal(watcher.inlineKind, undefined);

  releaseDetect();
  await refreshPromise;

  assert.equal(
    watcher.inlineKind,
    undefined,
    'stale refreshInlineMetadata resolving after consumeInlineOffer must not resurrect inlineKind'
  );
});

test('sendOfferToMachine aborts without pushing clipboard if Hub switches during consent dialog', async () => {
  globalThis.__clipTestHooks.reset();
  const watcher = new NativeClipboardOfferWatcher();
  const ctx = {};
  const calls = [];
  const model = makeModel('mac-a', calls);

  await watcher.initialize(ctx);
  await watcher.setEnabled(ctx, true);
  globalThis.__clipTestHooks.setChangeCount(30);
  watcher.onBackground();
  globalThis.__clipTestHooks.setChangeCount(31);
  await watcher.onForeground(ctx, model);
  assert.ok(watcher.activeOffer, 'offer should be active for changeCount 31');

  let consentEntered;
  let releaseConsent;
  const entered = new Promise((r) => { consentEntered = r; });
  const gate = new Promise((r) => { releaseConsent = r; });

  globalThis.__clipTestHooks.setGetData(async () => {
    consentEntered();
    await gate;
    return {
      getPrimaryMimeType: () => 'text/plain',
      getPrimaryText: () => 'https://internal.example'
    };
  });

  const sendPromise = watcher.sendOfferToMachine(model);
  await entered;

  // User switches to Hub B while pasteboard consent dialog is open.
  model.switchHub('["hub-2","personal"]');

  releaseConsent();
  const sent = await sendPromise;

  assert.equal(sent, false, 'sendOfferToMachine must abort when Hub ownership changes during consent dialog');
  assert.equal(calls.length, 0, 'clipboard text must NOT be sent to previous Hub after switching Hubs');
});
