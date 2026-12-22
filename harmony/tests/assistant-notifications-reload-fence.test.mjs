import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['../design/Strings', 'export const tr = (k) => k; export const trError = (k) => k;'],
  ['../platform/Haptics', 'export const Haptics = { success() {}, error() {}, selection() {} };'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; this.userMessage = ""; } }'],
  ['./ToastCenter', 'export const toastCenter = { success() {}, error() {} };'],
  ['./ClientModel', 'export class ClientModel {}']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'anrf-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('anrf-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('anrf-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { AssistantNotificationsStore } = await import('../entry/src/main/ets/models/AssistantNotificationsStore.ets');

function makeNotif(id, title) {
  return {
    id,
    kind: 'summary',
    source: 'assistant',
    title,
    body: title,
    at: '2026-12-21T18:00:00Z'
  };
}

function makeModel(call, pushGradingEnabled = false) {
  return {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'default' },
    rosterDefaultId: 'default',
    pushGradingEnabled,
    mainId: 'main-1',
    mainMachineId: 'm1',
    machines: [{ id: 'm1' }],
    todos: [],
    conversations: [],
    sessions: [],
    directorySessions: [],
    language: 'en',
    scope: () => 'hub-1:default',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:default',
    observeEvents: () => () => {},
    repo: () => ({ call })
  };
}

test('AssistantNotificationsStore.load queues pendingReload when called while another load is already in flight', async (t) => {
  const store = new AssistantNotificationsStore();
  t.after(() => store.dispose());

  let notifGets = 0;
  let get1Started;
  let releaseGet1;
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  const get1Gate = new Promise((resolve) => { releaseGet1 = resolve; });

  const model = makeModel(async (path) => {
    if (path.includes('/assistant/notifications')) {
      notifGets++;
      if (notifGets === 1) {
        get1Started();
        await get1Gate;
        return { notifications: [makeNotif('n-old', 'Old notification')] };
      }
      return { notifications: [makeNotif('n-new', 'Fresh notification after reconnect')] };
    }
    if (path.includes('/ln-mode')) return { enabled: false };
    if (path.includes('/interactions')) return { interactions: [] };
    return {};
  });

  const first = store.load(model);
  await get1InFlight;

  // Pull-to-refresh or 'hello' reconnect triggers load() while first load is still in flight.
  const second = store.load(model, 150, true);

  releaseGet1();
  await Promise.all([first, second]);

  assert.equal(notifGets, 2, 'concurrent load() must trigger a follow-up reload instead of returning stale first load');
  assert.deepEqual(store.entries.map((e) => e.id), ['n-new']);
});

test('AssistantNotificationsStore.setVisible(true) queues pendingReload when an older load is in flight', async (t) => {
  const store = new AssistantNotificationsStore();
  t.after(() => store.dispose());

  let notifGets = 0;
  let get1Started;
  let releaseGet1;
  const get1InFlight = new Promise((resolve) => { get1Started = resolve; });
  const get1Gate = new Promise((resolve) => { releaseGet1 = resolve; });

  const model = makeModel(async (path) => {
    if (path.includes('/assistant/notifications')) {
      notifGets++;
      if (notifGets === 1) {
        get1Started();
        await get1Gate;
        return { notifications: [makeNotif('n-1', 'Stale')] };
      }
      return { notifications: [makeNotif('n-2', 'Fresh on visible')] };
    }
    if (path.includes('/ln-mode')) return { enabled: false };
    if (path.includes('/interactions')) return { interactions: [] };
    return {};
  });

  const first = store.load(model);
  await get1InFlight;

  store.setVisible(true);

  releaseGet1();
  await first;

  assert.equal(notifGets, 2, 'setVisible(true) during an in-flight load must trigger a follow-up reload');
  assert.deepEqual(store.entries.map((e) => e.id), ['n-2']);
});

test('disabling push-grading during runLoad() prevents stale intercepts from flashing back', async (t) => {
  const store = new AssistantNotificationsStore();
  t.after(() => store.dispose());

  let notifGets = 0;
  let intercepts1Started;
  let releaseIntercepts1;
  let reload2Started;
  let releaseReload2;
  const intercepts1InFlight = new Promise((resolve) => { intercepts1Started = resolve; });
  const intercepts1Gate = new Promise((resolve) => { releaseIntercepts1 = resolve; });
  const reload2InFlight = new Promise((resolve) => { reload2Started = resolve; });
  const reload2Gate = new Promise((resolve) => { releaseReload2 = resolve; });

  const heldIntercept = {
    at: '2026-12-21T18:00:00Z',
    level: 'low',
    reason: 'quiet_hours',
    summary: 'Held update',
    title: 'Held update',
    body: 'Body',
    manager: 'default'
  };

  let serverLnEnabled = true;
  const model = makeModel(async (path) => {
    if (path.includes('/assistant/notifications')) {
      notifGets++;
      if (notifGets === 2) {
        reload2Started();
        await reload2Gate;
      }
      return { notifications: [] };
    }
    if (path.includes('/ln-mode')) {
      return { enabled: serverLnEnabled };
    }
    if (path.includes('/intercepts')) {
      intercepts1Started();
      await intercepts1Gate;
      return { intercepts: [heldIntercept] };
    }
    if (path.includes('/interactions')) return { interactions: [] };
    return {};
  }, true);

  const loadTask = store.load(model);
  await intercepts1InFlight;

  // User/Hub disables low-distraction mode while GET /intercepts from iteration 1 is still in flight.
  serverLnEnabled = false;
  store.handlePushGradingChanged(model, false);
  assert.equal(store.lowDistractionEnabled, false);
  assert.equal(store.entries.length, 0);

  // Release iteration 1's stale intercepts and pause iteration 2 to observe state immediately after iteration 1 finishes.
  releaseIntercepts1();
  await reload2InFlight;

  assert.equal(
    store.lowDistractionEnabled,
    false,
    'stale pre-toggle runLoad() must not re-enable lowDistractionEnabled after handlePushGradingChanged(false)'
  );
  assert.equal(
    store.entries.length,
    0,
    'stale pre-toggle runLoad() must not flash cleared held intercepts back into entries'
  );

  releaseReload2();
  await loadTask;
});
