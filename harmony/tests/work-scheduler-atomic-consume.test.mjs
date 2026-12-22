import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const storeState = {
  kv: new Map(),
  getCalls: 0,
  putManyCalls: [],
  updateCalls: 0,
  getHook: null
};

globalThis.__wsAtomicState = storeState;
globalThis.canIUse = () => true;

const moduleMap = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.BackgroundTasksKit', `
    export const workScheduler = {
      NetworkType: { NETWORK_TYPE_ANY: 0 },
      BatteryStatus: { BATTERY_STATUS_OKAY: 1 },
      StorageRequest: { STORAGE_LEVEL_OKAY: 1 },
      startWork() {},
      stopWork() {},
      stopAndClearWorks() {}
    };
  `],
  ['./WidgetSharedStore', `
    const s = globalThis.__wsAtomicState;
    let queueTail = Promise.resolve();
    function enqueue(fn) {
      const next = queueTail.then(fn, fn);
      queueTail = next.then(() => undefined, () => undefined);
      return next;
    }
    export const widgetSharedStore = {
      async get(_context, key) {
        s.getCalls++;
        const value = s.kv.get(key) || '';
        if (s.getHook) await s.getHook(key);
        return value;
      },
      async putMany(_context, entries) {
        return enqueue(async () => {
          s.putManyCalls.push({ ...entries });
          for (const [k, v] of Object.entries(entries)) {
            s.kv.set(k, v);
          }
        });
      },
      async update(_context, readKeys, mutator) {
        s.updateCalls++;
        return enqueue(async () => {
          const current = {};
          for (const k of readKeys) {
            current[k] = s.kv.get(k) || '';
          }
          const mutation = mutator(current);
          for (const [k, v] of Object.entries(mutation.writes || {})) {
            s.kv.set(k, v);
          }
          return mutation.result;
        });
      }
    };
  `]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (moduleMap.has(specifier)) {
      return { url: 'ws-atomic:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL && !context.parentURL.startsWith('ws-atomic:')) {
      for (const ext of ['.ets', '.ts']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ws-atomic:')) {
      return { format: 'module', shortCircuit: true, source: moduleMap.get(url.slice('ws-atomic:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const {
  WIDGET_STORE_LAST_BG_REFRESH_KEY,
  WIDGET_STORE_RECONCILE_FLAG_KEY
} = await import('../entry/src/main/ets/core/WidgetCards.ts');
const { WIDGET_STORE_BG_HEALTH_KEY } = await import('../entry/src/main/ets/core/WorkSchedulerPolicy.ts');
const { NativeWorkSchedulerController } = await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');

function resetState() {
  storeState.kv.clear();
  storeState.getCalls = 0;
  storeState.putManyCalls = [];
  storeState.updateCalls = 0;
  storeState.getHook = null;
}

test('concurrent consumeReconcileNeededOnResume calls deliver the flag to only one caller', async () => {
  resetState();
  const ctrl = new NativeWorkSchedulerController();
  const ctx = {};
  await ctrl.flagReconcileNeededOnResume(ctx, 3, 'unknown_mutations');

  // Hold the first read open if implementation splits get() + putMany().
  let releaseFirstGet;
  const firstGetDone = new Promise((r) => { releaseFirstGet = r; });
  let readsInFlight = 0;
  storeState.getHook = async () => {
    readsInFlight++;
    if (readsInFlight === 1) {
      await firstGetDone;
    } else {
      releaseFirstGet();
    }
  };

  const [first, second] = await Promise.all([
    ctrl.consumeReconcileNeededOnResume(ctx),
    ctrl.consumeReconcileNeededOnResume(ctx)
  ]);

  const consumed = [first, second].filter(Boolean);
  assert.equal(consumed.length, 1, 'only one concurrent resume caller may consume a single reconcile flag');
  assert.equal(consumed[0].pendingCount, 3);
  assert.equal(storeState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY), '');
});

test('consumeReconcileNeededOnResume does not wipe a newer flag written mid-consume', async () => {
  resetState();
  const ctrl = new NativeWorkSchedulerController();
  const ctx = {};
  await ctrl.flagReconcileNeededOnResume(ctx, 1, 'old_batch');

  let enteredGet;
  const enteredGetP = new Promise((r) => { enteredGet = r; });
  let releaseGet;
  const releaseGetP = new Promise((r) => { releaseGet = r; });
  storeState.getHook = async () => {
    storeState.getHook = null;
    enteredGet();
    await releaseGetP;
  };

  const consumeP = ctrl.consumeReconcileNeededOnResume(ctx);
  if (storeState.getCalls > 0) {
    await enteredGetP;
    await ctrl.flagReconcileNeededOnResume(ctx, 5, 'new_batch');
    releaseGet();
  } else {
    storeState.getHook = null;
    await ctrl.flagReconcileNeededOnResume(ctx, 5, 'new_batch');
  }

  const first = await consumeP;
  storeState.getHook = null;
  assert.ok(first, 'first consume must return the prior flag');
  assert.equal(first.reason, 'old_batch');

  const remaining = await ctrl.peekReconcileNeededOnResume(ctx);
  assert.ok(remaining, 'newer background reconcile flag must survive concurrent consume');
  assert.equal(remaining.pendingCount, 5);
  assert.equal(remaining.reason, 'new_batch');
});

test('clearOnForget atomically clears reconcile flag, bg health, and last bg refresh timestamp', async () => {
  resetState();
  const ctrl = new NativeWorkSchedulerController();
  const ctx = {};
  await ctrl.flagReconcileNeededOnResume(ctx, 2, 'work_scheduler');
  storeState.kv.set(WIDGET_STORE_BG_HEALTH_KEY, JSON.stringify({ consecutiveFailures: 2 }));
  storeState.putManyCalls = [];

  await ctrl.clearOnForget('hub-a', ctx, true);

  assert.equal(storeState.kv.get(WIDGET_STORE_RECONCILE_FLAG_KEY), '');
  assert.equal(storeState.kv.get(WIDGET_STORE_BG_HEALTH_KEY), '');
  assert.equal(
    storeState.kv.get(WIDGET_STORE_LAST_BG_REFRESH_KEY),
    '',
    'clearOnForget must clear WIDGET_STORE_LAST_BG_REFRESH_KEY so forgotten Hub timestamps do not linger'
  );
  assert.equal(storeState.putManyCalls.length, 1, 'clearOnForget should clear all three keys in one atomic write');
});
