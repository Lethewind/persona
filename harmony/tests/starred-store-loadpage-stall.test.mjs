import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (
      specifier === '../design/Strings' ||
      specifier === '../platform/HubTransport' ||
      specifier === '../platform/Haptics' ||
      specifier === './HubRepository' ||
      specifier === './ToastCenter' ||
      specifier.startsWith('@kit.') ||
      specifier.startsWith('@ohos.')
    ) {
      return { url: 'ssls-stub:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('ssls-stub:')) {
      const spec = url.slice('ssls-stub:'.length);
      if (spec === '../design/Strings') {
        return { format: 'module', shortCircuit: true, source: 'export const tr = (k) => k;' };
      }
      if (spec === '../platform/HubTransport') {
        return {
          format: 'module',
          shortCircuit: true,
          source: 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; } }'
        };
      }
      if (spec === '../platform/Haptics') {
        return { format: 'module', shortCircuit: true, source: 'export const Haptics = { success() {}, error() {}, selection() {} };' };
      }
      if (spec === './HubRepository') {
        return { format: 'module', shortCircuit: true, source: 'export const segment = (v) => encodeURIComponent(v);' };
      }
      if (spec === './ToastCenter') {
        return { format: 'module', shortCircuit: true, source: 'export const toastCenter = { success() {}, error() {} };' };
      }
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/^(\s+)(StarredSnapshot|StarredSource),$/gm, '$1type $2,');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { StarredStore } = await import('../entry/src/main/ets/models/StarredStore.ets');

function makeStar(id, itemId, text) {
  return {
    id,
    machine_id: 'm1',
    session_id: 's1',
    item_id: itemId,
    conversation: 'assistant',
    role: 'assistant',
    title: 'Session 1',
    speaker: 'Assistant',
    text,
    starred_at: '2026-12-21T16:00:00Z'
  };
}

function makeModel(call) {
  return {
    connected: true,
    demo: false,
    features: ['starred_messages'],
    starredRevision: 1,
    error: '',
    scope: () => 'hub-1/mgr',
    connectionGeneration: () => 1,
    owns: () => true,
    operationBlocked: () => false,
    reportError() {},
    repo: () => ({ call })
  };
}

test('StarredStore.add completing during initial loadPage reloads the page instead of stalling in loading state', async () => {
  const store = new StarredStore();
  const existing = makeStar('star-1', 'item-1', 'Existing starred message');
  const added = makeStar('star-2', 'item-2', 'Newly starred message');

  let page1Started;
  let releasePage1;
  const page1InFlight = new Promise((resolve) => { page1Started = resolve; });
  const page1Gate = new Promise((resolve) => { releasePage1 = resolve; });
  let pageGetCount = 0;

  const model = makeModel(async (path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      return {
        can_write: true,
        refs: [{ id: 'star-1', machine_id: 'm1', session_id: 's1', item_id: 'item-1', conversation: 'assistant' }]
      };
    }
    if (method === 'GET' && path === '/api/v1/assistant/starred') {
      pageGetCount++;
      if (pageGetCount === 1) {
        page1Started();
        await page1Gate;
        return { can_write: true, stars: [existing] };
      }
      return { can_write: true, stars: [added, existing] };
    }
    if (method === 'POST' && path === '/api/v1/assistant/starred') {
      return { star: added };
    }
    return {};
  });

  await store.loadIndex(model);
  store.startReading(model);
  await page1InFlight;
  assert.equal(store.state, 'loading');

  const ok = await store.add(model, added);
  assert.equal(ok, true);

  releasePage1();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(store.state, 'ready', 'StarredStore must not remain stuck in loading after add() invalidates initial loadPage()');
  assert.deepEqual(
    store.snapshots.map((s) => s.id),
    ['star-2', 'star-1'],
    'reloaded page must contain both the newly added star and existing stars'
  );
  store.stopReading();
});

test('StarredStore.remove completing during initial loadPage reloads the page instead of stalling in loading state', async () => {
  const store = new StarredStore();
  const star1 = makeStar('star-1', 'item-1', 'To be removed');
  const star2 = makeStar('star-2', 'item-2', 'Remaining star');

  let page1Started;
  let releasePage1;
  const page1InFlight = new Promise((resolve) => { page1Started = resolve; });
  const page1Gate = new Promise((resolve) => { releasePage1 = resolve; });
  let pageGetCount = 0;

  const model = makeModel(async (path, method = 'GET') => {
    if (method === 'GET' && path.endsWith('?index=1')) {
      return {
        can_write: true,
        refs: [
          { id: 'star-1', machine_id: 'm1', session_id: 's1', item_id: 'item-1', conversation: 'assistant' },
          { id: 'star-2', machine_id: 'm1', session_id: 's1', item_id: 'item-2', conversation: 'assistant' }
        ]
      };
    }
    if (method === 'GET' && path === '/api/v1/assistant/starred') {
      pageGetCount++;
      if (pageGetCount === 1) {
        page1Started();
        await page1Gate;
        return { can_write: true, stars: [star1, star2] };
      }
      return { can_write: true, stars: [star2] };
    }
    if (method === 'DELETE' && path === '/api/v1/assistant/starred/star-1') {
      return { removed: star1 };
    }
    return {};
  });

  await store.loadIndex(model);
  store.startReading(model);
  await page1InFlight;
  assert.equal(store.state, 'loading');

  const ok = await store.remove(model, star1, 'star-1', false);
  assert.equal(ok, true);

  releasePage1();
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(store.state, 'ready', 'StarredStore must not remain stuck in loading after remove() invalidates initial loadPage()');
  assert.deepEqual(
    store.snapshots.map((s) => s.id),
    ['star-2'],
    'reloaded page must display remaining starred messages'
  );
  store.stopReading();
});
