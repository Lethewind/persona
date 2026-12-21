import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/KnowledgeWorkspace.ets') && specifier === './Wire') {
      return { url: new URL('./Wire.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/KnowledgeWorkspace.ets') && specifier === '../core/KBCorrections') {
      return { url: new URL('../core/KBCorrections.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { KnowledgeWorkspace } = await import('../entry/src/main/ets/models/KnowledgeWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function trashItem(id, slug = id, name = id) {
  return { id, kind: 'projects', slug, name, deleted_at: '2026-12-21T00:00:00Z' };
}

function makeClient(hubId, manager, handler) {
  const calls = [];
  const repo = {
    async call(path, method = 'GET', body = {}, op = '') {
      calls.push({ path, method, body, op });
      return await handler({ path, method, body, op });
    }
  };
  const client = {
    connected: true,
    demo: false,
    profile: { id: hubId, manager },
    machines: [],
    scope: () => `${hubId}:${manager}`,
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === `${hubId}:${manager}`,
    repo: () => repo,
    loadView: async () => '{}',
    saveView: async () => {},
    viewRevision: () => 1,
    operationBlocked: () => false
  };
  return { client, calls };
}

test('hide() and open() on a different Hub/Manager clear previous trashItems, trashError, and lastTrashedProject', async () => {
  const ws = new KnowledgeWorkspace();
  const { client: clientA } = makeClient('hub-a', 'mgr-a', async ({ path, method }) => {
    if (path === '/api/v1/kb/projects') return { items: [], tags: [] };
    if (path === '/api/v1/kb-trash' && method === 'GET') return { items: [trashItem('tr-secret', 'secret-proj', 'Secret Project')] };
    if (path === '/api/v1/kb/projects/proj-a' && method === 'GET') {
      return { detail: { id: 'proj-a', kind: 'projects', meta: { name: 'Proj A' } }, matches: [], agents: [] };
    }
    if (path === '/api/v1/kb/projects/proj-a' && method === 'DELETE') {
      return trashItem('tr-del', 'proj-a', 'Proj A');
    }
    return { items: [], tags: [] };
  });

  const rowA = ResourceRow.from({ id: 'proj-a', kind: 'projects', name: 'Proj A', manager: 'mgr-a' }, 'knowledge');
  rowA.path = 'projects';
  rowA.manager = 'mgr-a';
  await ws.open(clientA, rowA);
  await ws.deleteProject();
  await ws.loadTrash();
  assert.equal(ws.trashItems.length, 1);
  assert.equal(ws.lastTrashedProject?.id, 'tr-del');

  // Opening another Hub/Manager must clear all prior trash state immediately (even before network settles).
  let releaseB;
  const gateB = new Promise((resolve) => { releaseB = resolve; });
  const { client: clientB } = makeClient('hub-b', 'mgr-b', async () => {
    await gateB;
    return { items: [], tags: [] };
  });

  const openB = ws.open(clientB);
  assert.deepEqual(ws.trashItems, [], 'open() on new Hub must clear previous trashItems immediately');
  assert.equal(ws.lastTrashedProject, undefined, 'open() on new Hub must clear previous lastTrashedProject');
  assert.equal(ws.trashError, '');
  assert.equal(ws.trashLoading, false);
  releaseB();
  await openB;

  // Populate trash on Hub B and verify hide() clears it as well.
  await ws.open(clientA);
  await ws.loadTrash();
  assert.equal(ws.trashItems.length, 1);
  ws.hide();
  assert.deepEqual(ws.trashItems, [], 'hide() must clear trashItems');
  assert.equal(ws.lastTrashedProject, undefined, 'hide() must clear lastTrashedProject');
  assert.equal(ws.trashLoading, false);
});

test('loadTrash fences out-of-order responses, premature trashLoading clear, and restoreTrashedProject races', async () => {
  const ws = new KnowledgeWorkspace();
  const trashGets = [];
  let restorePost;

  const { client } = makeClient('hub-a', 'mgr-a', async ({ path, method }) => {
    if (path === '/api/v1/kb/projects') return { items: [], tags: [] };
    if (path === '/api/v1/kb-trash' && method === 'GET') {
      let resolve;
      const promise = new Promise((r) => { resolve = r; });
      trashGets.push({ resolve });
      return await promise;
    }
    if (path === '/api/v1/kb-trash/tr-1/restore' && method === 'POST') {
      let resolve;
      const promise = new Promise((r) => { resolve = r; });
      restorePost = { resolve };
      return await promise;
    }
    return { items: [], tags: [] };
  });

  await ws.open(client);

  // Overlapping loadTrash calls: Call 1 enters network GET, then Call 2 supersedes it.
  const load1 = ws.loadTrash();
  await Promise.resolve();
  const load2 = ws.loadTrash();
  await Promise.resolve();
  assert.equal(trashGets.length, 2);
  assert.equal(ws.trashLoading, true);

  // Call 1 finishes first with stale list while Call 2 is still in flight.
  trashGets[0].resolve({ items: [trashItem('tr-stale')] });
  await load1;
  assert.equal(ws.trashLoading, true, 'superseded loadTrash finishing must not clear trashLoading while newer loadTrash is in flight');
  assert.deepEqual(ws.trashItems, [], 'superseded loadTrash must not write stale items');

  // Call 2 resolves with [tr-1, tr-2].
  trashGets[1].resolve({ items: [trashItem('tr-1'), trashItem('tr-2')] });
  await load2;
  assert.equal(ws.trashLoading, false);
  assert.deepEqual(ws.trashItems.map((i) => i.id), ['tr-1', 'tr-2']);

  // Now Call 3 (loadTrash) is in flight while user restores tr-1.
  const load3 = ws.loadTrash();
  await Promise.resolve();
  assert.equal(trashGets.length, 3);

  const restore1 = ws.restoreTrashedProject('tr-1');
  await Promise.resolve();
  // Concurrent double-tap restore must be rejected by busy guard without sending a second POST.
  const restoreDup = await ws.restoreTrashedProject('tr-1');
  assert.equal(restoreDup.error, 'pending_action', 'concurrent restoreTrashedProject must not send duplicate POST');

  restorePost.resolve(trashItem('tr-1'));
  const outcome = await restore1;
  assert.equal(outcome.error, '');
  assert.deepEqual(ws.trashItems.map((i) => i.id), ['tr-2']);

  // Late Call 3 resolves with pre-restore [tr-1, tr-2] — must NOT resurrect tr-1!
  trashGets[2].resolve({ items: [trashItem('tr-1'), trashItem('tr-2')] });
  await load3;
  assert.deepEqual(
    ws.trashItems.map((i) => i.id),
    ['tr-2'],
    'stale loadTrash resolving after restoreTrashedProject must not resurrect restored project'
  );
  ws.hide();
});
