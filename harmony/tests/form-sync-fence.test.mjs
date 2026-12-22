import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

let storeGetImpl = async () => '';
let storeUpdateImpl = null;
let updateFormImpl = async () => {};

const state = {
  storeData: new Map(),
  formUpdates: [],
  updateCalls: 0
};

globalThis.__fsTestHooks = {
  reset() {
    state.storeData.clear();
    state.formUpdates.length = 0;
    state.updateCalls = 0;
    storeGetImpl = async (_ctx, key) => state.storeData.get(key) || '';
    storeUpdateImpl = async (_ctx, keys, mutator) => {
      state.updateCalls++;
      const current = {};
      for (const k of keys) current[k] = state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) state.storeData.set(k, v);
      }
      return out.result;
    };
    updateFormImpl = async (formId, binding) => {
      state.formUpdates.push({ formId, binding });
    };
  },
  setStoreGet(fn) { storeGetImpl = fn; },
  setStoreUpdate(fn) { storeUpdateImpl = fn; },
  setUpdateForm(fn) { updateFormImpl = fn; },
  state,
  storeGet: (...args) => storeGetImpl(...args),
  storeGetMany: async (_ctx, keys) => {
    const out = {};
    for (const k of keys) out[k] = state.storeData.get(k) || '';
    return out;
  },
  storeUpdate: (...args) => storeUpdateImpl(...args),
  updateForm: (...args) => updateFormImpl(...args)
};

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.FormKit', `export const formBindingData = {
    createFormBindingData: (payload) => payload
  };
  export const formProvider = {
    updateForm: (id, binding) => globalThis.__fsTestHooks.updateForm(id, binding)
  };`],
  ['../formability/PersonaFormAbility', `export const WIDGET_PREFS_NAME = 'persona_widget_prefs';
  export const WIDGET_SNAPSHOT_KEY = 'widget_snapshot';
  export const WIDGET_FORM_IDS_KEY = 'widget_form_ids';
  export const WIDGET_FORM_DIMS_KEY = 'widget_form_dims';`],
  ['./WidgetSharedStore', `export const widgetSharedStore = {
    get: (...args) => globalThis.__fsTestHooks.storeGet(...args),
    getMany: (...args) => globalThis.__fsTestHooks.storeGetMany(...args),
    update: (...args) => globalThis.__fsTestHooks.storeUpdate(...args)
  };`]
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'fs-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('fs-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('fs-fence-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const {
  clearWidgetSnapshot,
  drainPendingWidgetTodoToggles,
  refreshWidgetFromModelNow,
  scheduleWidgetSnapshotSync
} = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  serializePendingTodoToggles
} = await import('../entry/src/main/ets/core/WidgetCards.ts');

function makeMockModel(profileId, todoTitle) {
  return {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: profileId, manager: 'personal' },
    profiles: [{ id: profileId }],
    selected: { title: 'Chat' },
    sessions: [],
    directoryReady: false,
    directorySessions: [],
    machines: [],
    messages: [],
    todayTokens: 0,
    unresolvedWrites: [],
    widgetMeetingsScope: '',
    widgetMeetings: [],
    todos: [
      {
        id: 't1',
        title: todoTitle,
        state: 'open',
        data: () => ({ title: todoTitle, state: 'open', done: false })
      }
    ],
    applyWidgetTodoToggle: async () => 'applied'
  };
}

test('clearWidgetSnapshot during in-flight refreshWidgetFromModelNow prevents stale sync from re-publishing forgotten Hub data', async () => {
  globalThis.__fsTestHooks.reset();
  globalThis.__fsTestHooks.state.storeData.set('widget_form_ids', JSON.stringify(['form-1']));

  let getEntered;
  let releaseGet;
  const entered = new Promise((r) => { getEntered = r; });
  const gate = new Promise((r) => { releaseGet = r; });

  globalThis.__fsTestHooks.setStoreGet(async (_ctx, key) => {
    if (key === WIDGET_STORE_PENDING_TOGGLES_KEY) {
      getEntered();
      await gate;
    }
    return globalThis.__fsTestHooks.state.storeData.get(key) || '';
  });

  const modelHubA = makeMockModel('hub-a', 'Secret Hub A Todo');
  const syncPromise = refreshWidgetFromModelNow({}, modelHubA);
  await entered;

  // User forgets hub-a while syncFromModel is awaiting widgetSharedStore.get().
  await clearWidgetSnapshot({}, 'hub-a');

  // Stale syncFromModel now resumes — must NOT overwrite cleared widget storage or push Hub A cards.
  releaseGet();
  await syncPromise;

  const storedCards = parseWidgetCardsSnapshot(
    globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_CARDS_KEY) || ''
  );
  assert.equal(storedCards.profileId, '', 'stale sync after clear() must not re-publish forgotten Hub profile');
  assert.equal(storedCards.todos.length, 0, 'stale sync after clear() must not re-publish forgotten Hub todos');
  const lastFormPush = globalThis.__fsTestHooks.state.formUpdates.at(-1);
  assert.ok(lastFormPush);
  assert.equal(lastFormPush.binding.openTodos, 0, 'last desktop widget push must remain cleared');
});

test('transient storage failure in applyWidgetSnapshot does not poison lastSerialized and block subsequent retries', async (t) => {
  globalThis.__fsTestHooks.reset();
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const realNow = Date.now;
  Date.now = () => 1700000000000;
  try {
    let failFirstUpdate = true;
    globalThis.__fsTestHooks.setStoreUpdate(async (_ctx, keys, mutator) => {
      globalThis.__fsTestHooks.state.updateCalls++;
      if (failFirstUpdate) {
        failFirstUpdate = false;
        throw new Error('sqlite_busy');
      }
      const current = {};
      for (const k of keys) current[k] = globalThis.__fsTestHooks.state.storeData.get(k) || '';
      const out = mutator(current);
      if (out && out.writes) {
        for (const [k, v] of Object.entries(out.writes)) globalThis.__fsTestHooks.state.storeData.set(k, v);
      }
      return out.result;
    });

    const model = makeMockModel('hub-retry', 'Retry Todo');
    // Force a clean baseline first.
    failFirstUpdate = false;
    await clearWidgetSnapshot({}, '');
    // Enable failure injection for the actual sync attempt.
    failFirstUpdate = true;
    globalThis.__fsTestHooks.state.updateCalls = 0;

    // First sync fails transiently inside applyWidgetSnapshot().
    await refreshWidgetFromModelNow({}, model);
    assert.equal(globalThis.__fsTestHooks.state.updateCalls, 1);

    // Non-forced debounced sync with identical snapshot must NOT be skipped due to poisoned lastSerialized.
    scheduleWidgetSnapshotSync({}, model);
    t.mock.timers.tick(650);
    await new Promise((r) => setImmediate(r));

    assert.equal(
      globalThis.__fsTestHooks.state.updateCalls,
      2,
      'failed applyWidgetSnapshot must not poison lastSerialized and skip subsequent non-forced sync'
    );
    const storedCards = parseWidgetCardsSnapshot(
      globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_CARDS_KEY) || ''
    );
    assert.equal(storedCards.profileId, 'hub-retry');
  } finally {
    Date.now = realNow;
  }
});

test('drainPendingWidgetTodoToggles preserves a newer toggle on the same todo clicked during in-flight network call', async () => {
  globalThis.__fsTestHooks.reset();
  const now = Date.now();
  const firstToggle = {
    todoId: 't1',
    done: true,
    queuedAt: now - 1000,
    profileId: 'hub-1',
    managerId: 'personal',
    demoMode: false
  };
  globalThis.__fsTestHooks.state.storeData.set(
    WIDGET_STORE_PENDING_TOGGLES_KEY,
    serializePendingTodoToggles([firstToggle])
  );

  const model = makeMockModel('hub-1', 'Buy milk');
  model.applyWidgetTodoToggle = async (todoId, done) => {
    assert.equal(todoId, 't1');
    assert.equal(done, true);
    // While the first check network call is in flight, the user taps the SAME widget todo to UNCHECK it!
    const newerToggle = {
      todoId: 't1',
      done: false,
      queuedAt: now,
      profileId: 'hub-1',
      managerId: 'personal',
      demoMode: false
    };
    globalThis.__fsTestHooks.state.storeData.set(
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      serializePendingTodoToggles([newerToggle])
    );
    return 'applied';
  };

  const applied = await drainPendingWidgetTodoToggles({}, model);
  assert.equal(applied, 1);

  const remaining = parsePendingTodoToggles(
    globalThis.__fsTestHooks.state.storeData.get(WIDGET_STORE_PENDING_TOGGLES_KEY) || ''
  );
  assert.equal(
    remaining.length,
    1,
    'newer toggle on the same todo queued during in-flight apply must NOT be silently dropped'
  );
  assert.equal(remaining[0].todoId, 't1');
  assert.equal(remaining[0].done, false);
});
