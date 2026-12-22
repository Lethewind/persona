import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['@kit.AbilityKit', 'export const common = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en-US" };'],
  ['../design/Strings', 'export const tr = (k) => k;'],
  ['../platform/HubTransport', 'export class HttpFailure extends Error { constructor(status = 0, code = "failed") { super(code); this.status = status; this.code = code; this.userMessage = ""; } }'],
  ['../platform/NativeDictation', 'export class NativeDictation { start() { return Promise.resolve(); } finish() {} cancel() {} }'],
  ['../platform/NativeReadAloud', 'export const nativeReadAloud = { speak: () => Promise.resolve(), stop: () => Promise.resolve() };'],
  ['./ClientModel', 'export class ClientModel {}'],
  ['./UrgentCallCenter', 'export const urgentCallCenter = { activeCall: undefined, hangUp: async () => {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) {
      return { url: 'wr-fence-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wr-fence-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('wr-fence-stub:'.length)), shortCircuit: true };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
  }
});

const { WeeklyReviewModel } = await import('../entry/src/main/ets/models/WeeklyReviewModel.ets');

function makeReview(id, title) {
  return {
    id,
    state: 'ready',
    from: '2026-12-14',
    to: '2026-12-20',
    version: 1,
    title,
    updated_at: '2026-12-21T00:00:00Z',
    pages: [
      { kind: 'summary', title: 'Summary', lead: title, items: [], more: 0, measures: [], days: [], script: title },
      { kind: 'done', title: 'Done', lead: 'Highlights', items: [], more: 0, measures: [], days: [], script: 'Done' }
    ],
    sources: [],
    problem: ''
  };
}

function makeClient(hubId, call) {
  return {
    connected: true,
    demo: false,
    language: 'en',
    mainId: '',
    mainMachineId: '',
    selected: { machine: '', session: '', id: '' },
    scope: () => hubId + ':default',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === hubId + ':default',
    repo: () => ({ call })
  };
}

test('switching Hubs clears prior WeeklyReviewModel state and fences in-flight responses from the previous Hub', async () => {
  const store = new WeeklyReviewModel();

  let revA2Started;
  let releaseRevA2;
  let hubBListStarted;
  let releaseHubBList;
  const revA2InFlight = new Promise((resolve) => { revA2Started = resolve; });
  const revA2Gate = new Promise((resolve) => { releaseRevA2 = resolve; });
  const hubBListInFlight = new Promise((resolve) => { hubBListStarted = resolve; });
  const hubBListGate = new Promise((resolve) => { releaseHubBList = resolve; });

  const hubA = makeClient('hub-a', async (path) => {
    if (path === '/api/v1/weekly-reviews') {
      return { reviews: [makeReview('rev-a-1', 'Hub A Week 1')] };
    }
    if (path === '/api/v1/weekly-reviews/rev-a-1') {
      return makeReview('rev-a-1', 'Hub A Week 1');
    }
    if (path === '/api/v1/weekly-reviews/rev-a-2') {
      revA2Started();
      await revA2Gate;
      return makeReview('rev-a-2', 'Hub A Week 2');
    }
    if (path === '/api/v1/weekly-review/settings') {
      return { enabled: true, weekday: 5, hour: 17, minute: 0, call_mode: 'ring', sources: ['todos'] };
    }
    return {};
  });

  const hubB = makeClient('hub-b', async (path) => {
    if (path === '/api/v1/weekly-reviews') {
      hubBListStarted();
      await hubBListGate;
      return { reviews: [makeReview('rev-b-1', 'Hub B Week 1')] };
    }
    if (path === '/api/v1/weekly-reviews/rev-b-1') {
      return makeReview('rev-b-1', 'Hub B Week 1');
    }
    if (path === '/api/v1/weekly-review/settings') {
      return { enabled: false, weekday: 1, hour: 9, minute: 0, call_mode: 'notify', sources: ['assistant'] };
    }
    return {};
  });

  await store.loadAll(hubA);
  assert.equal(store.selected?.id, 'rev-a-1');
  assert.equal(store.reviews.length, 1);
  assert.equal(store.settings?.enabled, true);

  // Start an in-flight read on Hub A, then switch to Hub B.
  const staleHubARead = store.loadReview(hubA, 'rev-a-2');
  await revA2InFlight;

  store.bind(hubB);
  assert.equal(store.selected, undefined, 'bind() to another Hub must clear prior selected review');
  assert.deepEqual(store.reviews, [], 'bind() to another Hub must clear prior reviews list');
  assert.equal(store.settings, undefined, 'bind() to another Hub must clear prior settings');

  const loadHubB = store.loadAll(hubB);
  await hubBListInFlight;
  assert.equal(store.loading, true);

  // Stale Hub A response resolves while Hub B is still loading.
  releaseRevA2();
  await staleHubARead;

  assert.equal(store.selected, undefined, 'stale Hub A loadReview must not leak into Hub B');
  assert.equal(store.loading, true, 'stale Hub A finally block must not clear Hub B loading state');

  releaseHubBList();
  await loadHubB;
  assert.equal(store.selected?.id, 'rev-b-1');
  assert.equal(store.reviews[0]?.id, 'rev-b-1');
  assert.equal(store.loading, false);
});

test('out-of-order WeeklyReviewModel.loadReview calls do not overwrite newer selected review or reset slideIndex', async () => {
  const store = new WeeklyReviewModel();

  let rev1Started;
  let releaseRev1;
  const rev1InFlight = new Promise((resolve) => { rev1Started = resolve; });
  const rev1Gate = new Promise((resolve) => { releaseRev1 = resolve; });

  const client = makeClient('hub-1', async (path) => {
    if (path === '/api/v1/weekly-reviews/rev-1') {
      rev1Started();
      await rev1Gate;
      return makeReview('rev-1', 'Older Week');
    }
    if (path === '/api/v1/weekly-reviews/rev-2') {
      return makeReview('rev-2', 'Newer Week');
    }
    return {};
  });

  const slowRead = store.loadReview(client, 'rev-1');
  await rev1InFlight;

  const fastRead = await store.loadReview(client, 'rev-2');
  assert.equal(fastRead?.id, 'rev-2');
  assert.equal(store.selected?.id, 'rev-2');
  store.turnToSlide(1);
  assert.equal(store.slideIndex, 1);

  releaseRev1();
  await slowRead;

  assert.equal(store.selected?.id, 'rev-2', 'older slower loadReview must not overwrite newer selected review');
  assert.equal(store.slideIndex, 1, 'older slower loadReview must not reset slideIndex');
});
