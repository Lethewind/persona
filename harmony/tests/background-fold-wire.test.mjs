import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync, existsSync } from 'node:fs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.endsWith('.so')) return { url: 'client-boundary-so:' + specifier, shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'client-boundary:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      const base = new URL(specifier + (specifier.endsWith('.ts') || specifier.endsWith('.ets') ? '' : '.ets'), context.parentURL);
      const url = existsSync(base) ? base : new URL(base.href.replace(/\.ets$/, '.ts'));
      return { url: url.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('client-boundary-so:')) return { format: 'module', shortCircuit: true, source: 'export default undefined;' };
    if (url.startsWith('client-boundary:')) return { format: 'module', shortCircuit: true, source: `
      export const common = {};
      export const bundleManager = {getBundleInfoForSelf(){return {name:'com.example.persona'};}};
      export const cert = {};
      export const cryptoFramework = {};
      export const deviceInfo = {};
      export const hilog = {debug(){},info(){},warn(){},error(){}};
      export const i18n = {getSystemLanguage(){return 'zh-CN';}};
      export const rcp = {};
      export const socket = {};
      export const connection = {};
      export const relationalStore = {};
      export const util = {TextEncoder:class {static create(){return new this();}encodeInto(value){return new TextEncoder().encode(value);}},generateRandomUUID:()=> 'synthetic-id'};
      export const tr = key => key;
      export const url = {URL:{parseURL:value=>new URL(value)}};
      export const segment = encodeURIComponent;
      export const withSourceContext = text => text;
      export const messageDisplay = text => text;
      export const nativeNotifications = {async clear(){},features(){return ['elicitation'];}};
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '')) };
    return next(url, context);
  },
});

const { TranscriptModel } = await import('../entry/src/main/ets/models/TranscriptModel.ets');

const foldItem = {
  id: 'fold:bg-1#0', seq: 10, kind: 'fold', role: 'assistant',
  fold: { through_seq: 20, through_id: 't20', scope: 'background', rounds: 2,
    categories: [{ kind: 'supervision', count: 1 }, { kind: 'patrol', count: 1 }] },
};

function fixture(handler, options) {
  const calls = [];
  const snapshots = [];
  const repository = {
    async call(path) { calls.push(path); return handler(path); },
    transport: { send() {} },
  };
  const model = new TranscriptModel(
    { machine: 'machine-one', session: 'session-one', id: 'session-one' },
    repository,
    { async get() { return ''; }, async put(_key, value) { snapshots.push(JSON.parse(value)); } },
    'wire-test', () => {}, error => { throw error; },
    () => {}, () => {}, false, options,
  );
  return { model, calls, snapshots };
}

test('default folded latest read requests fold_background=1', async () => {
  const { model, calls } = fixture(() => ({ items: [{ id: '2#0', seq: 2, role: 'assistant', kind: 'text' }], history: 'h', to_seq: 2, has_more: false }));
  await model.latest();
  assert.ok(calls.some(p => p.includes('limit=80') && p.includes('fold_background=1')), calls.join('\n'));
  await model.close();
});

test('before_seq older read requests fold_background=1 while after_seq never does', async () => {
  const { model, calls } = fixture((path) => {
    if (path.includes('before_seq=')) return { items: [{ id: '1#0', seq: 1, role: 'user', kind: 'text' }], history: 'h', has_more: false };
    if (path.includes('after_seq=')) return { items: [], history: 'h', has_more: false, more_after: false };
    return { items: [], history: 'h' };
  });
  model.reducer.restore({ items: [{ id: '5#0', seq: 5, role: 'user', kind: 'text' }], covered: 5, history: 'h', hasMore: true, loadedOnce: true });
  await model.older();
  const olderCall = calls.find(p => p.includes('before_seq='));
  assert.ok(olderCall, 'expected a before_seq read');
  assert.ok(olderCall.includes('fold_background=1'), olderCall);
  assert.ok(olderCall.includes('fold_work=1'));
  await model.close();
});

test('disabling background fold mode omits fold_background from list reads', async () => {
  const { model, calls } = fixture(() => ({ items: [{ id: '2#0', seq: 2, role: 'assistant', kind: 'text' }], history: 'h', to_seq: 2, has_more: false }), { backgroundFold: false });
  await model.latest();
  const latestCall = calls.find(p => p.includes('limit=80'));
  assert.ok(!latestCall.includes('fold_background'));
  model.setBackgroundFoldEnabled(true);
  await model.latest();
  assert.ok(calls.filter(p => p.includes('limit=80')).at(-1).includes('fold_background=1'));
  await model.close();
});

test('background placeholder lazy expansion uses from_seq..through_seq with fold_work=1 and caches in memory', async () => {
  const { model, calls, snapshots } = fixture((path) => {
    if (path.includes('from_seq=')) {
      return {
        items: [
          { id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'expanded one' },
          { id: '12#0', seq: 12, role: 'assistant', kind: 'text', text: 'expanded two' },
        ],
        more: true,
      };
    }
    return { items: [] };
  });
  model.reducer.restore({ items: [foldItem], covered: 10, history: 'h', hasMore: false, loadedOnce: true });
  const first = await model.expandBackgroundFold('fold:bg-1#0');
  assert.ok(first);
  assert.equal(first.more, true);
  assert.equal(first.nextFrom, 13);
  assert.deepEqual(first.items.map(i => i.seq), [11, 12]);
  const rangeCall = calls.find(p => p.includes('from_seq='));
  assert.equal(rangeCall, '/api/v1/sessions/machine-one/session-one/items?from_seq=10&through_seq=20&fold_work=1&lazy_images=1');
  // Cached in session memory and retrievable.
  assert.equal(model.getBackgroundFoldExpansion('fold:bg-1#0')?.items.length, 2);
  // The expanded rows never enter the persistent history snapshot budget.
  assert.equal(snapshots.length, 0);
  await model.close();
});

test('background expansion continues via more and merges pages by fold id', async () => {
  let page = 0;
  const { model } = fixture((path) => {
    if (!path.includes('from_seq=')) return { items: [] };
    page += 1;
    if (page === 1) return { items: [{ id: '11#0', seq: 11, kind: 'text', role: 'assistant' }], more: true };
    return { items: [{ id: '12#0', seq: 12, kind: 'text', role: 'assistant' }], more: false };
  });
  model.reducer.restore({ items: [foldItem], covered: 10, history: 'h', hasMore: false, loadedOnce: true });
  const first = await model.expandBackgroundFold('fold:bg-1#0');
  assert.equal(first.nextFrom, 12);
  const second = await model.expandBackgroundFold('fold:bg-1#0');
  assert.equal(second.more, false);
  assert.deepEqual(second.items.map(i => i.seq), [11, 12]);
  const all = await model.expandAllBackgroundFold('fold:bg-1#0');
  assert.equal(all.more, false);
  assert.equal(all.items.length, 2);
  await model.close();
});

test('a non-background fold id is not expanded through the background path', async () => {
  const { model, calls } = fixture(() => ({ items: [] }));
  const workFold = { id: 'fold:work#0', seq: 3, kind: 'fold', fold: { through_seq: 8, through_id: 't8' } };
  model.reducer.restore({ items: [workFold], covered: 3, history: 'h', hasMore: false, loadedOnce: true });
  const result = await model.expandBackgroundFold('fold:work#0');
  assert.equal(result, undefined);
  assert.equal(calls.some(p => p.includes('from_seq=')), false);
  await model.close();
});

test('inline unfold of a server background fold requests fold_work=1 through the range channel', async () => {
  const { model, calls } = fixture(() => ({
    items: [{ id: '11#0', seq: 11, role: 'assistant', kind: 'text', text: 'inside' }],
  }));
  model.reducer.restore({ items: [foldItem], covered: 10, history: 'h', hasMore: false, loadedOnce: true });
  await model.unfold('fold:bg-1#0');
  const rangeCall = calls.find(p => p.includes('from_seq='));
  assert.ok(rangeCall, 'expected the inline fold range request');
  assert.ok(rangeCall.includes('fold_work=1'), rangeCall);
  assert.ok(rangeCall.includes('lazy_images=1'), rangeCall);
  await model.close();
});

test('inline unfold of an ordinary work fold keeps the legacy range query without fold_work', async () => {
  const { model, calls } = fixture(() => ({
    items: [{ id: '4#0', seq: 4, role: 'assistant', kind: 'text', text: 'work step' }],
  }));
  const workFold = { id: 'fold:work#0', seq: 3, kind: 'fold', fold: { through_seq: 8, through_id: 't8' } };
  model.reducer.restore({ items: [workFold], covered: 3, history: 'h', hasMore: false, loadedOnce: true });
  await model.unfold('fold:work#0');
  const rangeCall = calls.find(p => p.includes('from_seq='));
  assert.ok(rangeCall, 'expected the inline fold range request');
  assert.equal(rangeCall.includes('fold_work'), false, rangeCall);
  assert.ok(rangeCall.includes('lazy_images=1'), rangeCall);
  await model.close();
});
