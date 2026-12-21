import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'arl-stub:transport', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'arl-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'arl-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed') {
              super(code);
              this.status = status;
              this.code = code;
            }
          }
        `
      };
    }
    if (url === 'arl-stub:kit') {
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

const { ActiveRecordingsStore } = await import('../entry/src/main/ets/models/ActiveRecordingsStore.ets');

function recPayload(id, title = 'Meeting') {
  return {
    now: [
      {
        id,
        title,
        state: 'recording',
        started_at: '2026-12-21T16:00:00Z'
      }
    ]
  };
}

test('ActiveRecordingsStore reconfigures on singleton ClientModel hub/scope switch during refresh', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let hubId = 'hub-A';
  let scope = 'hub-A/mgr';
  let gen = 1;
  let failHubB = false;

  const model = {
    connected: true,
    demo: false,
    get profile() { return { id: hubId }; },
    scope: () => scope,
    connectionGeneration: () => gen,
    owns: (g, s) => g === gen && s === scope,
    observeEvents: () => () => {},
    repo: () => ({
      call: async () => {
        if (hubId === 'hub-A') return recPayload('rec-a', 'Hub A Meeting');
        if (failHubB) throw new Error('offline');
        return { now: [] };
      }
    })
  };

  store.configure(model);
  await store.refresh(model);
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-a']);

  // Singleton ClientModel switches from Hub A to Hub B (same object identity!).
  hubId = 'hub-B';
  scope = 'hub-B/mgr';
  gen = 2;
  failHubB = true;

  await store.refresh(model);
  assert.deepEqual(
    store.recordings,
    [],
    'stale Hub A recordings must be cleared when singleton ClientModel switches hubs'
  );
});

test('ActiveRecordingsStore does not resurrect an ended recording from an in-flight poll and queues follow-up refresh', async (t) => {
  const store = new ActiveRecordingsStore();
  t.after(() => store.dispose());

  let getCount = 0;
  let poll2Started;
  let releasePoll2;
  const poll2InFlight = new Promise((resolve) => { poll2Started = resolve; });
  const poll2Gate = new Promise((resolve) => { releasePoll2 = resolve; });
  let serverHasRec1 = true;

  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1' },
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => 1,
    owns: () => true,
    observeEvents: () => () => {},
    repo: () => ({
      call: async (path, method = 'GET') => {
        if (method === 'GET') {
          getCount++;
          if (getCount === 1) return recPayload('rec-1', 'Standup');
          if (getCount === 2) {
            poll2Started();
            await poll2Gate;
            // Pre-stop snapshot still contains rec-1.
            return recPayload('rec-1', 'Standup');
          }
          // Post-stop snapshot reflects server truth.
          return serverHasRec1 ? recPayload('rec-1', 'Standup') : { now: [] };
        }
        if (method === 'POST' && path.endsWith('/stop')) {
          serverHasRec1 = false;
          return { state: 'ended' };
        }
        return {};
      }
    })
  };

  store.configure(model);
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(store.recordings.map((r) => r.id), ['rec-1']);

  // Start periodic poll #2 while rec-1 is active; wait until it is in flight.
  const poll2 = store.refresh(model);
  await poll2InFlight;

  // User taps Stop and server confirms 'ended' while poll #2 is still in flight.
  const state = await store.stopRecording(model, 'rec-1');
  assert.equal(state, 'ended');
  assert.deepEqual(store.recordings, []);

  // Poll #2 now resolves with the stale pre-stop payload: it must NOT resurrect rec-1,
  // and the queued post-stop refresh must run before poll2 settles.
  releasePoll2();
  await poll2;

  assert.deepEqual(
    store.recordings,
    [],
    'stale in-flight pre-stop poll must not resurrect an ended recording'
  );
  assert.equal(getCount, 3, 'follow-up refresh requested during in-flight poll must execute');
});
