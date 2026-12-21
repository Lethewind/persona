import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (/\/Health(Workspace|Intake)\.ets$/.test(context.parentURL || '') && ['./Wire', './HealthIntake'].includes(specifier)) {
      return { url: new URL(specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/HealthIntake.ets') && specifier === '@kit.ArkTS') {
      return {
        url: 'data:text/javascript,' + encodeURIComponent("import {randomUUID} from 'node:crypto'; export const util={generateRandomUUID:randomUUID};"),
        shortCircuit: true
      };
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

const { HealthWorkspace, HealthMemoryFile } = await import('../entry/src/main/ets/models/HealthWorkspace.ets');

function makeHealthFixture(options = {}) {
  const loadViewHandlers = new Map();
  let memoryCallHandler = options.onMemoryCall || (async () => ({ files: [] }));
  let reportsCallHandler = options.onReportsCall || (async () => ({ reports: [] }));

  const repo = {
    async call(path) {
      if (path === '/api/v1/managers') {
        return { default: 'health-owner', managers: [{ id: 'health-owner', name: 'Health', online: true, default: true }] };
      }
      if (path === '/api/v1/assistant?space=health') {
        return { machine_id: 'health-machine', conversations: [] };
      }
      if (path === '/api/v1/machines') {
        return { machines: [{ id: 'health-machine', manager: 'health-owner', online: true, trust: 'personal' }] };
      }
      if (path === '/api/v1/assistant/memory?space=health') {
        return await memoryCallHandler();
      }
      if (path === '/api/v1/machines/health-machine/health/reports') {
        return await reportsCallHandler();
      }
      return {};
    }
  };

  const client = {
    connected: true,
    demo: false,
    features: [],
    profile: { id: 'hub-1', manager: 'health-owner' },
    scope: () => 'hub-1:health-owner',
    connectionGeneration: () => 5,
    owns: (g, s) => g === 5 && s === 'hub-1:health-owner',
    repo: () => repo,
    viewFor: async () => client,
    loadView: async (key) => {
      if (loadViewHandlers.has(key)) return await loadViewHandlers.get(key)(key);
      return '{}';
    },
    saveView: async () => {},
    viewRevision: () => 1,
    operationBlocked: () => false
  };

  return {
    client,
    setLoadView(key, fn) { loadViewHandlers.set(key, fn); },
    setMemoryCall(fn) { memoryCallHandler = fn; },
    setReportsCall(fn) { reportsCallHandler = fn; }
  };
}

test('loadMemoryDraft does not overwrite newer user typing in setMemoryDraft', async () => {
  const ws = new HealthWorkspace();
  const f = makeHealthFixture();
  await ws.open(f.client);

  let resolveDraft;
  const draftGate = new Promise((resolve) => { resolveDraft = resolve; });
  f.setLoadView('health-memory-draft:["health-owner","sleep.md"]', async () => await draftGate);

  const sleep = new HealthMemoryFile('sleep.md', 'server content', '2026-12-21T00:00:00Z');
  ws.openMemory(sleep);
  ws.setMemoryDraft('7h deep sleep typed by user');

  resolveDraft(JSON.stringify({ content: 'stale persisted draft' }));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(
    ws.memoryDraft,
    '7h deep sleep typed by user',
    'late loadMemoryDraft must not overwrite edits typed after openMemory'
  );
  ws.hide();
});

test('rejected loadMemoryDraft from a previous file does not attach memoryError to the newly selected file', async () => {
  const ws = new HealthWorkspace();
  const f = makeHealthFixture();
  await ws.open(f.client);

  let rejectSleep;
  const sleepGate = new Promise((_res, rej) => { rejectSleep = rej; });
  f.setLoadView('health-memory-draft:["health-owner","sleep.md"]', async () => await sleepGate);
  f.setLoadView('health-memory-draft:["health-owner","diet.md"]', async () => '');

  ws.openMemory(new HealthMemoryFile('sleep.md', 'sleep server', '2026-12-21T00:00:00Z'));
  ws.openMemory(new HealthMemoryFile('diet.md', 'diet server', '2026-12-21T00:00:00Z'));
  await Promise.resolve();

  rejectSleep(new Error('storage_failed'));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(ws.selectedMemory?.name, 'diet.md');
  assert.equal(ws.memoryError, '', 'error from previous file loadMemoryDraft must not pollute newly opened file');
  ws.hide();
});

test('overlapping refresh calls fence stale memories/reports and premature loading clear', async () => {
  const ws = new HealthWorkspace();
  const f = makeHealthFixture();
  await ws.open(f.client);

  const memoryGates = [];
  f.setMemoryCall(async () => {
    let resolve;
    const p = new Promise((r) => { resolve = r; });
    memoryGates.push({ resolve });
    return await p;
  });

  const refresh1 = ws.refresh();
  while (memoryGates.length < 1) await Promise.resolve();

  const refresh2 = ws.refresh();
  while (memoryGates.length < 2) await Promise.resolve();
  assert.equal(ws.loading, true);

  // Refresh 2 resolves first with authoritative new memory.
  memoryGates[1].resolve({ files: [{ name: 'fresh.md', content: 'fresh', updated_at: '2026-12-21T02:00:00Z' }] });
  await refresh2;
  assert.deepEqual(ws.memories.map((m) => m.name), ['fresh.md']);

  // Stale Refresh 1 resolves late with old memory — must NOT overwrite fresh.md.
  memoryGates[0].resolve({ files: [{ name: 'stale.md', content: 'stale', updated_at: '2026-12-21T01:00:00Z' }] });
  await refresh1;
  assert.deepEqual(
    ws.memories.map((m) => m.name),
    ['fresh.md'],
    'stale refresh resolving late must not overwrite newer memories'
  );
  ws.hide();
});
