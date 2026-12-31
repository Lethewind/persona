import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function makeRng(seed) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s / 0x100000000;
  };
}

registerHooks({
  resolve(spec, ctx, next) {
    if (ctx.parentURL?.includes('/entry/src/main/ets/')) {
      if (spec === '../platform/HubTransport') return { url: 'virtual:ds-hub-transport', shortCircuit: true };
      if (spec.startsWith('.')) return resolveArkTSImport(spec, ctx.parentURL);
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url === 'virtual:ds-hub-transport') {
      return {
        format: 'module',
        source: `export class HttpFailure extends Error { constructor(status, code = 'failed') { super(code); this.status = status; this.code = code; } }`,
        shortCircuit: true
      };
    }
    if ((url.endsWith('.ets') || url.endsWith('.ts')) && url.includes('/entry/src/main/ets/')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\b|@Trace\b/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const directionsCore = await import('../entry/src/main/ets/core/Directions.ts');
const multiComputer = await import('../entry/src/main/ets/core/MultiComputerLaunch.ts');
const { reconcileBoundRows } = await import('../entry/src/main/ets/models/RowBinding.ets');
const { ResourceRow, Wire } = await import('../entry/src/main/ets/models/Wire.ets');
const { HttpFailure } = await import('virtual:ds-hub-transport');

function compileSheet() {
  const raw = readFileSync(
    new URL('../entry/src/main/ets/components/DirectionsSheet.ets', import.meta.url),
    'utf8'
  );
  const start = raw.indexOf('export struct DirectionsSheet {') + 'export struct DirectionsSheet {'.length;
  const stop = raw.indexOf('  @Builder liveStatusDot(', start);
  assert.ok(start > 0 && stop > start);
  const body = raw
    .slice(start, stop)
    .replace(/@Monitor\([^)]*\)|@(?:Local|Require|Param|Event|Computed)\b/g, '');

  const env = {
    ...directionsCore,
    indexLeaderMachines: multiComputer.indexLeaderMachines,
    reconcileBoundRows,
    assistantChatBranchRunKind: () => 'none',
    assistantChatState: () => '',
    ResourceRow,
    Wire,
    HttpFailure,
    Haptics: { tap() {}, selection() {} },
    nativeEnvironment: { isCompactSlab: false, dark: false },
    tr: (k) => k,
    trError: (k) => k
  };
  const js = stripTypeScriptTypes('class Subject {' + body + '\n}', { mode: 'transform' });
  const Cls = new Function(...Object.keys(env), 'return ' + js)(...Object.values(env));
  return { Cls, raw };
}

const { Cls: DirectionsSheet } = compileSheet();

function makeDirectionNode(id, name) {
  return {
    id,
    name,
    secretary: false,
    running: false,
    machine_id: 'm1',
    counts: { needs_you: 0, working: 0, unread: 0, done: 0 },
    tasks: [],
    agents: []
  };
}

function createHarness(callImpl) {
  let gen = 1;
  let scope = 'hub-a:mgr-1';
  const model = {
    connected: true,
    demo: false,
    profile: { id: 'hub-a', manager: 'mgr-1' },
    conversations: [],
    directorySessions: [],
    sessions: [],
    mainMachineId: 'm1',
    sidebarConfig: '{}',
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    mainActivityRow: () => undefined,
    fetchAssistantLeaders: async () => [],
    repo: () => ({
      isDefaultManager: () => false,
      call: callImpl
    }),
    reconnect() { gen++; },
    switchHub(nextHub) {
      gen++;
      scope = `${nextHub}:mgr-1`;
      model.profile = { id: nextHub, manager: 'mgr-1' };
    }
  };
  const treeModel = {
    directionTree: {
      directions: [makeDirectionNode('dir-a', 'Hub A Direction'), makeDirectionNode('dir-b', 'Hub B Direction')],
      conversations: []
    },
    directionTreeStatus: 'ready',
    directionTreeError: '',
    directionTreeConversationHomes: false,
    sidebarConversationTreesEnabled: () => false,
    refreshDirectionTree: async () => {}
  };
  const sheet = new DirectionsSheet();
  sheet.model = model;
  sheet.treeModel = treeModel;
  sheet.initialDirectionId = '';
  sheet.backRevision = 0;
  sheet.onCanStepBackChange = () => {};
  sheet.onOpenSession = () => {};
  sheet.onOpenTask = () => {};
  sheet.onClose = () => {};
  return { model, treeModel, sheet };
}

test('loadDirectionDetail() clears detailLoading across reconnect, checks offline, and supplies admit predicate', async () => {
  const calls = [];
  const { model, sheet } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  sheet.openDirection('dir-a');
  assert.equal(sheet.detailLoading, true);
  assert.equal(calls.length, 1);
  assert.equal(typeof calls[0].admit, 'function', 'loadDirectionDetail GET must pass an admit predicate');
  assert.equal(calls[0].admit(), true);

  // Same-Hub reconnect bumps generation -> owns() becomes false.
  model.reconnect();
  assert.equal(calls[0].admit(), false, 'loadDirectionDetail admit must become false after reconnect');
  calls[0].deferred.reject(new Error('closed'));
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.detailLoading, false, 'detailLoading must not deadlock true after reconnect');

  // Offline loadDirectionDetail must not dispatch GET and must set offline error with detailLoading=false.
  model.connected = false;
  await sheet.loadDirectionDetail('dir-a');
  assert.equal(calls.length, 1, 'offline loadDirectionDetail must not dispatch GET');
  assert.equal(sheet.detailLoading, false);
  assert.equal(sheet.detailError, 'offline');
  sheet.aboutToDisappear();
});

test('onBackRequested() and Hub switch via syncTreeRows() cancel in-flight detail load and clear stale detail state', async () => {
  const calls = [];
  const { model, sheet } = createHarness((path, method, body, op, admit) => {
    const d = deferred();
    calls.push({ path, method, admit, deferred: d });
    return d.promise;
  });

  sheet.aboutToAppear();
  sheet.openDirection('dir-a');
  assert.equal(sheet.selectedId, 'dir-a');
  assert.equal(sheet.detailLoading, true);

  // User navigates back before detail GET finishes -> must bump detailRevision and clear detailLoading!
  sheet.backRevision = 1;
  sheet.onBackRequested();
  assert.equal(sheet.selectedId, '');
  assert.equal(sheet.detailLoading, false, 'onBackRequested must clear detailLoading');
  assert.equal(calls[0].admit(), false, 'onBackRequested must invalidate in-flight detail admit');

  calls[0].deferred.resolve({ id: 'dir-a', name: 'Stale A', sessions: [] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.detail, undefined, 'stale detail response after Back must not populate this.detail');

  // Open detail again, finish load, then switch Hub -> stale Hub A detail must be cleared!
  sheet.openDirection('dir-a');
  calls[1].deferred.resolve({ id: 'dir-a', name: 'Hub A Loaded', sessions: [] });
  await new Promise((r) => setImmediate(r));
  await new Promise((r) => setImmediate(r));
  assert.equal(sheet.detail.name, 'Hub A Loaded');

  model.switchHub('hub-b');
  sheet.onModelChanged();
  assert.equal(sheet.selectedId, '');
  assert.equal(sheet.detail, undefined, 'Hub switch must clear previous Hub detail');
  assert.equal(sheet.detailLoading, false);
  assert.equal(sheet.detailError, '');
  assert.equal(sheet.detailGone, false);
  sheet.aboutToDisappear();
});

test('seeded interleaving: 50 seeds of openDirection, back, reconnects, offline, and Hub switches never deadlock detailLoading or leak stale detail', async () => {
  for (let seed = 1; seed <= 50; seed++) {
    const rng = makeRng(seed);
    const pending = [];
    const { model, sheet } = createHarness((path, method, body, op, admit) => {
      const d = deferred();
      pending.push({ path, admit, hub: model.profile.id, deferred: d });
      return d.promise;
    });

    sheet.aboutToAppear();
    for (let step = 0; step < 25; step++) {
      const r = rng();
      if (r < 0.28) {
        sheet.openDirection(rng() < 0.5 ? 'dir-a' : 'dir-b');
      } else if (r < 0.44) {
        sheet.backRevision++;
        sheet.onBackRequested();
      } else if (r < 0.56) {
        model.reconnect();
      } else if (r < 0.68) {
        model.switchHub(rng() < 0.5 ? 'hub-a' : 'hub-b');
        sheet.onModelChanged();
      } else if (r < 0.76) {
        model.connected = !model.connected;
        sheet.onModelChanged();
      } else if (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        const item = pending.splice(idx, 1)[0];
        if (rng() < 0.7) {
          item.deferred.resolve({ id: 'dir-a', name: `${item.hub}-detail`, sessions: [] });
        } else {
          item.deferred.reject(new HttpFailure(500, 'err'));
        }
      }
      await new Promise((r) => setImmediate(r));
    }

    while (pending.length > 0) {
      pending.shift().deferred.reject(new HttpFailure(503, 'drain'));
    }
    await new Promise((r) => setImmediate(r));
    await new Promise((r) => setImmediate(r));

    assert.equal(sheet.detailLoading, false, `seed=${seed}: detailLoading leaked true`);
    if (!sheet.selectedId) {
      assert.equal(sheet.detail, undefined, `seed=${seed}: detail leaked when no direction selected`);
    } else if (sheet.detail) {
      assert.ok(
        sheet.detail.name.startsWith(model.profile.id),
        `seed=${seed}: cross-Hub detail leaked (${sheet.detail.name} under ${model.profile.id})`
      );
    }
    sheet.aboutToDisappear();
  }
});
