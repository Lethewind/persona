import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { decodeSavedPromptsCache } from '../entry/src/main/ets/core/SavedPrompts.ts';

const storeStubs = new Map([
  [
    '@kit.BasicServicesKit',
    'export const pasteboard = { MIMETYPE_TEXT_PLAIN: "text/plain", createData: (m, t) => ({ m, t }), getSystemPasteboard: () => ({ setData: async () => {} }) };'
  ],
  [
    '../design/Strings',
    'export const tr = (k) => k;\nexport const trError = (k) => k;'
  ],
  [
    '../platform/Haptics',
    'export class Haptics { static tap() {} static selection() {} static success() {} static error() {} static attention() {} }'
  ],
  [
    '../platform/HubTransport',
    'export class HttpFailure extends Error { constructor(status, code = "request_failed") { super(code); this.status = status; this.code = code; this.userMessage = ""; } }'
  ],
  ['./HubRepository', 'export const segment = encodeURIComponent;'],
  [
    './ToastCenter',
    'export const toastCenter = { success() {}, error() {}, show() {} };'
  ],
  [
    './Wire',
    'export class Wire { static parse(s) { try { return JSON.parse(s || "{}"); } catch (_) { return {}; } } static text(r, k) { return typeof r?.[k] === "string" ? r[k] : ""; } }'
  ]
]);

registerHooks({
  resolve(spec, ctx, next) {
    if (spec.startsWith('.') && ['/SavedPromptPlacements.ts', '/UIPlacementProjection.ts'].some(
      (path) => ctx.parentURL?.endsWith(path)
    )) {
      return resolveArkTSImport(spec, ctx.parentURL);
    }
    if (ctx.parentURL?.endsWith('/SavedPromptsStore.ets')) {
      if (storeStubs.has(spec)) {
        return { url: 'sp-race-stub:' + spec, shortCircuit: true };
      }
      if (spec.startsWith('.')) {
        const target = new URL(spec, ctx.parentURL);
        const ext = existsSync(new URL(target.href + '.ts')) ? '.ts' : '.ets';
        return { url: target.href + ext, shortCircuit: true };
      }
    }
    return next(spec, ctx);
  },
  load(url, ctx, next) {
    if (url.endsWith('/UIPlacementsWire.ets')) {
      return { format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8')), shortCircuit: true };
    }
    if (url.startsWith('sp-race-stub:')) {
      return { format: 'module', source: storeStubs.get(url.slice('sp-race-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('/SavedPromptsStore.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, ctx);
  }
});

const { SavedPromptsStore } = await import('../entry/src/main/ets/models/SavedPromptsStore.ets');

function makeModel(handler) {
  let cached = '';
  const listeners = new Set();
  return {
    demo: false,
    connected: true,
    draft: '',
    profile: { id: 'hub-1', manager: 'default' },
    scope: () => 'hub-1:default',
    connectionGeneration: () => 1,
    owns: () => true,
    isChat: () => true,
    operationBlocked: () => false,
    updateDraft: () => {},
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    },
    emitEvent(payload, type) {
      for (const cb of listeners) {
        cb(payload, type);
      }
    },
    captureView: () => ({
      valid: () => true,
      read: async () => cached,
      write: async (val) => { cached = val; },
      clearIfUnchanged: async () => {}
    }),
    repo: () => ({
      call: handler
    }),
    getCached: () => cached
  };
}

test('stale refresh resolving after save() does not overwrite updated prompt or local cache', async () => {
  const store = new SavedPromptsStore();
  const initialPrompt = { id: 'sp1', name: 'review', text: 'Old review text' };
  const updatedPrompt = { id: 'sp1', name: 'review', text: 'Updated review text' };

  let getCount = 0;
  let refresh2Started;
  let releaseRefresh2;
  const refresh2InFlight = new Promise((resolve) => { refresh2Started = resolve; });
  const refresh2Gate = new Promise((resolve) => { releaseRefresh2 = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET') {
      getCount++;
      if (getCount === 1) {
        return { prompts: [initialPrompt] };
      }
      refresh2Started();
      await refresh2Gate;
      return { prompts: [initialPrompt] };
    }
    if (method === 'PUT' && path === '/api/v1/assistant/saved-prompts/sp1') {
      return { prompt: updatedPrompt };
    }
    return {};
  });

  await store.refresh(model);
  assert.equal(store.prompts[0].text, 'Old review text');

  const staleRefresh = store.refresh(model);
  await refresh2InFlight;

  const saved = await store.save(model, 'sp1', 'review', 'Updated review text');
  assert.equal(saved, true);
  assert.equal(store.prompts[0].text, 'Updated review text');

  releaseRefresh2();
  await staleRefresh;

  assert.equal(
    store.prompts[0].text,
    'Updated review text',
    'stale refresh resolving after save() must not revert store.prompts'
  );
  assert.equal(
    decodeSavedPromptsCache(model.getCached())[0]?.text,
    'Updated review text',
    'stale refresh resolving after save() must not overwrite cached prompt'
  );
});

test('stale refresh resolving after move() does not revert reordered prompts', async () => {
  const store = new SavedPromptsStore();
  const sp1 = { id: 'sp1', name: 'first', text: 'First prompt' };
  const sp2 = { id: 'sp2', name: 'second', text: 'Second prompt' };

  let getCount = 0;
  let refresh2Started;
  let releaseRefresh2;
  const refresh2InFlight = new Promise((resolve) => { refresh2Started = resolve; });
  const refresh2Gate = new Promise((resolve) => { releaseRefresh2 = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET') {
      getCount++;
      if (getCount === 1) {
        return { prompts: [sp1, sp2] };
      }
      refresh2Started();
      await refresh2Gate;
      return { prompts: [sp1, sp2] };
    }
    if (method === 'PUT' && path === '/api/v1/assistant/saved-prompts/order') {
      return { prompts: [sp2, sp1] };
    }
    return {};
  });

  await store.refresh(model);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp1', 'sp2']);

  const staleRefresh = store.refresh(model);
  await refresh2InFlight;

  const moved = await store.move(model, 'sp2', -1);
  assert.equal(moved, true);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp2', 'sp1']);

  releaseRefresh2();
  await staleRefresh;

  assert.deepEqual(
    store.prompts.map((p) => p.id),
    ['sp2', 'sp1'],
    'stale refresh resolving after move() must not revert prompt order'
  );
});

test('WS assistant_saved_prompts refresh completing before POST save() returns does not duplicate the created prompt', async () => {
  const store = new SavedPromptsStore();
  const sp1 = { id: 'sp1', name: 'review', text: 'Check diff' };
  const sp2 = { id: 'sp2', name: 'standup', text: 'Daily standup summary' };

  let getCount = 0;
  let postStarted;
  let releasePost;
  let wsGetResolved;
  const postInFlight = new Promise((resolve) => { postStarted = resolve; });
  const postGate = new Promise((resolve) => { releasePost = resolve; });
  const wsRefreshCompleted = new Promise((resolve) => { wsGetResolved = resolve; });

  const model = makeModel(async (path, method) => {
    if (method === 'GET') {
      getCount++;
      if (getCount === 1) {
        return { prompts: [sp1] };
      }
      wsGetResolved();
      return { prompts: [sp1, sp2] };
    }
    if (method === 'POST' && path === '/api/v1/assistant/saved-prompts') {
      postStarted();
      await postGate;
      return { prompt: sp2 };
    }
    return {};
  });

  await store.refresh(model);
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp1']);

  const createPromise = store.save(model, undefined, 'standup', 'Daily standup summary');
  await postInFlight;

  // Hub broadcasts assistant_saved_prompts before the POST response reaches the client.
  model.emitEvent(JSON.stringify({ manager: 'default' }), 'assistant_saved_prompts');
  await wsRefreshCompleted;
  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(store.prompts.map((p) => p.id), ['sp1', 'sp2']);

  releasePost();
  const created = await createPromise;
  assert.equal(created, true);

  assert.deepEqual(
    store.prompts.map((p) => p.id),
    ['sp1', 'sp2'],
    'POST save() must upsert instead of duplicating a prompt already loaded by WS refresh'
  );
  assert.deepEqual(
    decodeSavedPromptsCache(model.getCached()).map((p) => p.id),
    ['sp1', 'sp2'],
    'cached prompts must not contain duplicate entries'
  );
});
