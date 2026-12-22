import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier.startsWith('@kit.') ||
      specifier.startsWith('@ohos.') ||
      specifier.endsWith('/design/Strings') ||
      specifier.endsWith('/ToastCenter')
    ) {
      return { url: 'awl-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('awl-stub:')) {
      const spec = url.slice('awl-stub:'.length);
      if (spec.endsWith('/design/Strings')) {
        return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k; export const trError = (k) => k;' };
      }
      if (spec.endsWith('/ToastCenter')) {
        return { format: 'module', shortCircuit: true, source: 'export const toastCenter = { success() {}, error() {} };' };
      }
      return { format: 'module', shortCircuit: true, source: 'export const i18n = { getSystemLanguage: () => "en-US" };' };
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

const { AssistantWatchesModel } = await import('../entry/src/main/ets/models/AssistantWatchesModel.ets');

function makeWatch(id, title, status = 'active') {
  return {
    id,
    title,
    source: 'mail',
    action: 'notify',
    lifecycle: 'standing',
    status,
    match_count: 0
  };
}

function makeClient({ hubId = 'hub-A', manager = 'mgr-1', demo = false, call }) {
  return {
    connected: true,
    demo,
    language: 'en-US',
    profile: { id: hubId, manager },
    rosterDefaultId: manager,
    connectionGeneration: () => 1,
    observeEvents: () => () => {},
    repo: () => ({ call })
  };
}

test('AssistantWatchesModel clears stale state and invalidates in-flight mutations when switching hubs or demo mode', async () => {
  let resolveHubAPause;
  let hubAPauseStarted;
  const pauseInFlight = new Promise((resolve) => { hubAPauseStarted = resolve; });
  const pauseGate = new Promise((resolve) => { resolveHubAPause = resolve; });

  const hubAClient = makeClient({
    hubId: 'hub-A',
    call: async (path, method) => {
      if (method === 'GET') {
        return { watches: [makeWatch('w-shared', 'Hub A Watch', 'active')], counts: { active: 1, paused: 0, completed: 0 } };
      }
      if (path.endsWith('/pause')) {
        hubAPauseStarted();
        await pauseGate;
        return { watch: makeWatch('w-shared', 'Hub A Watch', 'paused') };
      }
      return {};
    }
  });

  const model = new AssistantWatchesModel();
  await model.load(hubAClient);
  assert.equal(model.watches.length, 1);
  assert.equal(model.watches[0].title, 'Hub A Watch');

  // Start a pause mutation on Hub A and wait until it is in flight.
  const hubAPause = model.setWatching(model.watches[0], false);
  await pauseInFlight;
  assert.equal(model.isBusy('w-shared'), true);

  // Switch to Hub B whose first load fails transiently: Hub A watches must not stay visible under Hub B.
  let hubBFailOnce = true;
  const hubBClient = makeClient({
    hubId: 'hub-B',
    call: async () => {
      if (hubBFailOnce) {
        hubBFailOnce = false;
        throw new Error('network_timeout');
      }
      return { watches: [makeWatch('w-shared', 'Hub B Watch', 'active')], counts: { active: 1, paused: 0, completed: 0 } };
    }
  });

  await model.load(hubBClient);
  assert.equal(model.watches, undefined, 'Hub A watches must be cleared when switching to Hub B');
  assert.equal(model.failureKind, 'unavailable');
  assert.equal(model.isBusy('w-shared'), false, 'Hub A busy state must be cleared on hub switch');

  // Hub B load succeeds; Hub A's late pause response must not mutate Hub B's watch list.
  await model.load(hubBClient);
  assert.equal(model.watches.length, 1);
  assert.equal(model.watches[0].title, 'Hub B Watch');
  assert.equal(model.watches[0].status, 'active');

  resolveHubAPause();
  const hubAResult = await hubAPause;
  assert.equal(hubAResult, false, 'stale Hub A mutation must reject/return false after hub switch');
  assert.equal(model.watches[0].title, 'Hub B Watch');
  assert.equal(model.watches[0].status, 'active', 'Hub A pause must not overwrite Hub B watch status');
});

test('AssistantWatchesModel clears refreshing flag when setWatching or deleteWatch supersedes an in-flight load', async () => {
  let getCount = 0;
  let load2Started;
  let releaseLoad2;
  const load2InFlight = new Promise((resolve) => { load2Started = resolve; });
  const load2Gate = new Promise((resolve) => { releaseLoad2 = resolve; });

  const client = makeClient({
    hubId: 'hub-A',
    call: async (path, method) => {
      if (method === 'GET') {
        getCount++;
        if (getCount === 1) {
          return {
            watches: [makeWatch('w1', 'Watch 1', 'active'), makeWatch('w2', 'Watch 2', 'active')],
            counts: { active: 2, paused: 0, completed: 0 }
          };
        }
        load2Started();
        await load2Gate;
        return {
          watches: [makeWatch('w1', 'Watch 1', 'active'), makeWatch('w2', 'Watch 2', 'active')],
          counts: { active: 2, paused: 0, completed: 0 }
        };
      }
      if (path.endsWith('/pause')) {
        return { watch: makeWatch('w1', 'Watch 1', 'paused') };
      }
      return {};
    }
  });

  const model = new AssistantWatchesModel();
  await model.load(client);
  assert.equal(model.refreshing, false);

  // Start an explicit refresh, then pause w1 while the refresh is in flight.
  const refresh = model.load(client, undefined, false);
  await load2InFlight;
  assert.equal(model.refreshing, true);

  const paused = await model.setWatching(model.watches[0], false);
  assert.equal(paused, true);

  releaseLoad2();
  await refresh;

  assert.equal(model.refreshing, false, 'refreshing must not stay stuck true after a mutation supersedes an in-flight load');
  assert.equal(model.loading, false);
  assert.equal(model.watches.find((w) => w.id === 'w1')?.status, 'paused');
});
