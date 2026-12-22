import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.DeskTopExtensionKit', 'export const statusBarManager = {};'],
  ['@kit.AbilityKit', 'export {};'],
  ['@kit.BasicServicesKit', 'export const deviceInfo = { deviceType: "2in1" }; export const screenLock = {};'],
  ['@kit.ImageKit', 'export const image = {};'],
  ['../design/Strings', 'export function tr(k) { return k; }'],
  ['../models/Wire', `export const Wire = {
    text: (o, k) => (o && typeof o[k] === 'string' ? o[k] : ''),
    bool: (o, k) => Boolean(o && o[k])
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'dsb-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('dsb-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('dsb-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { NativeDesktopStatusBar } = await import('../entry/src/main/ets/platform/NativeDesktopStatusBar.ets');

function makeAdapter(overrides = {}) {
  const stats = {
    added: 0,
    removed: 0,
    iconOn: 0,
    iconOff: 0,
    menuOn: 0,
    menuOff: 0,
    hoverCalls: []
  };
  const adapter = {
    stats,
    canUseStatusBar: () => true,
    isCapabilitySupported: async () => true,
    isScreenLocked: async () => false,
    createIconPair: async () => ({ white: {}, black: {} }),
    releaseIconPair: () => {},
    addToStatusBar: () => { stats.added++; },
    removeFromStatusBar: () => { stats.removed++; },
    updateStatusBarMenu: () => {},
    updateStatusBarHoverTips: async (_ctx, tips) => { stats.hoverCalls.push(tips); },
    onIconClick: () => { stats.iconOn++; },
    offIconClick: () => { stats.iconOff++; },
    onRightMenuClick: () => { stats.menuOn++; },
    offRightMenuClick: () => { stats.menuOff++; },
    ...overrides
  };
  return adapter;
}

function makeModel(hubId, needsYouCount) {
  const sessions = [];
  for (let i = 0; i < needsYouCount; i++) {
    sessions.push({
      kind: 'session',
      id: `s-${hubId}-${i}`,
      session: `s-${hubId}-${i}`,
      machine: 'mac-1',
      title: `Task ${hubId} #${i}`,
      state: 'needs_you',
      data: () => ({ status: 'needs_you', needs_you: true })
    });
  }
  return {
    profile: { id: hubId },
    scope: () => `["${hubId}","personal"]`,
    connected: true,
    demo: false,
    directoryReady: false,
    directorySessions: [],
    sessions,
    phoneNeedsYouBadge: () => needsYouCount
  };
}

test('stale refreshForLocaleOrLock / syncFromModel across isScreenLocked does not overwrite newer Hub projection', async () => {
  let lockStarted;
  let releaseLock;
  const started = new Promise((r) => { lockStarted = r; });
  const gate = new Promise((r) => { releaseLock = r; });

  let blockFirst = false;
  const adapter = makeAdapter({
    isScreenLocked: async () => {
      if (blockFirst) {
        blockFirst = false;
        lockStarted();
        await gate;
      }
      return false;
    }
  });

  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx = {};
  await bar.initialize(ctx);

  // Sync Hub A with 3 needs_you items.
  await bar.syncFromModel(makeModel('hub-a', 3), ctx);
  assert.equal(bar.projection.hubId, 'hub-a');
  assert.equal(bar.projection.needsYou, 3);

  // Start refreshForLocaleOrLock() while Hub A is active; pause on isScreenLocked().
  blockFirst = true;
  const staleRefresh = bar.refreshForLocaleOrLock();
  await started;

  // User switches to Hub B (0 needs_you) and syncs immediately.
  await bar.syncFromModel(makeModel('hub-b', 0), ctx);
  assert.equal(bar.projection.hubId, 'hub-b');
  assert.equal(bar.projection.needsYou, 0);

  // Stale Hub A refreshForLocaleOrLock resolves — must NOT overwrite Hub B!
  releaseLock();
  await staleRefresh;

  assert.equal(bar.projection.hubId, 'hub-b', 'stale refreshForLocaleOrLock must not roll back Hub B to Hub A');
  assert.equal(bar.projection.needsYou, 0, 'stale refreshForLocaleOrLock must not roll back newer needsYou count');
  await bar.shutdown();
});

test('doInitialize rejection after shutdown does not poison initialized=true for the next initialize()', async () => {
  let capStarted;
  let rejectCap;
  const started = new Promise((r) => { capStarted = r; });
  const gate = new Promise((_r, rej) => { rejectCap = rej; });

  let first = true;
  const adapter = makeAdapter({
    isCapabilitySupported: async () => {
      if (first) {
        first = false;
        capStarted();
        return await gate;
      }
      return true;
    }
  });

  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx1 = { id: 1 };
  const ctx2 = { id: 2 };

  const init1 = bar.initialize(ctx1);
  await started;

  await bar.shutdown();
  rejectCap(new Error('ability_destroyed'));
  await init1;

  // Next lifecycle initialize(ctx2) must NOT be permanently poisoned to supported=false!
  const ok2 = await bar.initialize(ctx2);
  assert.equal(ok2, true, 'rejection after shutdown must not poison initialized=true for subsequent initialize()');
  assert.equal(bar.supported, true);
  assert.equal(bar.registered, true);
  await bar.shutdown();
});

test('failed updateStatusBarHoverTips does not poison lastHoverTips and block retries', async () => {
  let failOnce = true;
  const adapter = makeAdapter({
    updateStatusBarHoverTips: async (_ctx, tips) => {
      adapter.stats.hoverCalls.push(tips);
      if (failOnce) {
        failOnce = false;
        throw new Error('statusbar_ipc_busy');
      }
    }
  });

  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ctx = {};
  await bar.initialize(ctx);

  const input = {
    hubId: 'hub-1',
    scope: '["hub-1","personal"]',
    connected: true,
    demo: false,
    screenLocked: false,
    lockDetails: true,
    needsYou: 2,
    working: 0,
    unread: 0,
    topPendingTitle: 'Approve',
    topPendingMachine: 'mac-1',
    topPendingSession: 's-1'
  };

  await bar.updateProjection(input);
  await new Promise((r) => setImmediate(r));
  assert.equal(adapter.stats.hoverCalls.length, 1);

  // Retry with the same hoverTips after transient failure must NOT be skipped.
  await bar.updateProjection(input);
  await new Promise((r) => setImmediate(r));
  assert.equal(
    adapter.stats.hoverCalls.length,
    2,
    'failed updateStatusBarHoverTips must not poison lastHoverTips and suppress retry'
  );
  await bar.shutdown();
});

test('partial failure in performRegister cleans up addToStatusBar and onIconClick when onRightMenuClick throws', async () => {
  const adapter = makeAdapter({
    onRightMenuClick: () => {
      throw new Error('menu_listener_failed');
    }
  });

  const bar = new NativeDesktopStatusBar();
  bar.setAdapterForTest(adapter);
  const ok = await bar.initialize({});

  assert.equal(ok, false);
  assert.equal(bar.registered, false);
  assert.equal(adapter.stats.added, 1);
  assert.equal(
    adapter.stats.removed,
    1,
    'failed performRegister must remove status bar item added before listener throw'
  );
  assert.equal(adapter.stats.iconOn, 1);
  assert.equal(
    adapter.stats.iconOff,
    1,
    'failed performRegister must unbind onIconClick registered before onRightMenuClick threw'
  );
  await bar.shutdown();
});
