import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let throwOnGesture = false;
const activeBindings = [];
const onCalls = [];
const offCalls = [];

globalThis.canIUse = () => true;

globalThis.__hsShareHooks = {
  reset() {
    throwOnGesture = false;
    activeBindings.length = 0;
    onCalls.length = 0;
    offCalls.length = 0;
  },
  setThrowOnGesture(v) { throwOnGesture = v; },
  activeBindings,
  onCalls,
  offCalls,
  on(event, opts, cb) {
    onCalls.push({ event, windowId: opts.windowId });
    if (event === 'gesturesShare' && throwOnGesture) {
      throw new Error('gestures_share_unsupported');
    }
    activeBindings.push({ event, windowId: opts.windowId, cb });
  },
  off(event, opts, cb) {
    offCalls.push({ event, windowId: opts.windowId });
    const idx = activeBindings.findIndex(
      (b) => b.event === event && b.windowId === opts.windowId && (!cb || b.cb === cb)
    );
    if (idx >= 0) activeBindings.splice(idx, 1);
  }
};

const stubs = new Map([
  ['@kit.CoreFileKit', 'export const fileIo = {};'],
  ['@kit.ArkData', 'export const uniformTypeDescriptor = { UniformDataType: { PLAIN_TEXT: "general.plain-text" } };'],
  ['@kit.ShareKit', `export const harmonyShare = {
    SharableErrorCode: { NO_CONTENT_ERROR: 1 },
    on: (ev, opts, cb) => globalThis.__hsShareHooks.on(ev, opts, cb),
    off: (ev, opts, cb) => globalThis.__hsShareHooks.off(ev, opts, cb)
  };
  export const systemShare = {
    SharedData: class SharedData {
      constructor(rec) { this.records = [rec]; }
      addRecord(rec) { this.records.push(rec); }
    }
  };`],
  ['@kit.ArkUI', 'export class UIContext {} export const window = {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'hshare-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('hshare-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('hshare-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { nativeHarmonyShare } = await import('../entry/src/main/ets/platform/NativeHarmonyShare.ets');

test('partial gesturesShare registration failure does not leak knockShare listener or stack duplicates', () => {
  nativeHarmonyShare.unregisterAll();
  globalThis.__hsShareHooks.reset();
  globalThis.__hsShareHooks.setThrowOnGesture(true);

  nativeHarmonyShare.register('chat-page', 101, async () => ({}));
  // Registering a second provider on the same window must NOT stack a duplicate knockShare listener.
  nativeHarmonyShare.register('doc-page', 101, async () => ({}));

  const knockActiveBefore = globalThis.__hsShareHooks.activeBindings.filter(
    (b) => b.event === 'knockShare' && b.windowId === 101
  );
  assert.equal(
    knockActiveBefore.length,
    1,
    'knockShare must be tracked and never stacked on repeated register() when gesturesShare throws'
  );

  // suspend() must cleanly remove the bound knockShare listener (zero leak!).
  nativeHarmonyShare.suspend();
  assert.equal(
    globalThis.__hsShareHooks.activeBindings.length,
    0,
    'suspend() must detach knockShare listener even when gesturesShare failed to register'
  );

  nativeHarmonyShare.unregisterAll();
});

test('moving an existing provider id to a new windowId detaches orphaned listeners on the old window', () => {
  nativeHarmonyShare.unregisterAll();
  globalThis.__hsShareHooks.reset();

  nativeHarmonyShare.register('chat-page', 201, async () => ({}));
  assert.equal(
    globalThis.__hsShareHooks.activeBindings.filter((b) => b.windowId === 201).length,
    2
  );

  // Move the same provider id from window 201 to window 202 (e.g. detached subwindow / fold transition).
  nativeHarmonyShare.register('chat-page', 202, async () => ({}));

  assert.equal(
    globalThis.__hsShareHooks.activeBindings.filter((b) => b.windowId === 201).length,
    0,
    'old window 201 must have its ShareKit listeners detached when its last provider moves to window 202'
  );
  assert.equal(
    globalThis.__hsShareHooks.activeBindings.filter((b) => b.windowId === 202).length,
    2
  );
  assert.equal(nativeHarmonyShare.listenerCount(), 1);
  nativeHarmonyShare.unregisterAll();
});

test('knockShare-only device tracks listener cleanly across unregister() and suspend()->resume()', async () => {
  nativeHarmonyShare.unregisterAll();
  globalThis.__hsShareHooks.reset();
  globalThis.__hsShareHooks.setThrowOnGesture(true);

  nativeHarmonyShare.register('doc-page', 301, async () => ({
    data: { records: [{ content: 'shareable' }] }
  }));
  assert.equal(nativeHarmonyShare.listenerCount(), 1, 'knockShare-only registration must be tracked in listeners');

  nativeHarmonyShare.suspend();
  assert.equal(globalThis.__hsShareHooks.activeBindings.length, 0);
  nativeHarmonyShare.resume();
  assert.equal(
    globalThis.__hsShareHooks.activeBindings.filter((b) => b.event === 'knockShare' && b.windowId === 301).length,
    1,
    'resume() must re-attach exactly one knockShare listener'
  );

  nativeHarmonyShare.unregister('doc-page');
  assert.equal(
    globalThis.__hsShareHooks.activeBindings.length,
    0,
    'unregister() must detach knockShare listener when last provider on window is removed'
  );
  assert.equal(nativeHarmonyShare.listenerCount(), 0);
  nativeHarmonyShare.unregisterAll();
});
