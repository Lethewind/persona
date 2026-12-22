import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const stubs = new Map([
  ['../design/Strings', 'export const tr = (key) => key;'],
  ['../platform/Haptics', 'export const Haptics = { tap() {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/TimelineHighlightsStore.ets') && stubs.has(specifier)) {
      return { url: 'tlh-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('tlh-stub:')) {
      return { format: 'module', source: stubs.get(url.slice('tlh-stub:'.length)), shortCircuit: true };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { TimelineHighlightsStore } = await import('../entry/src/main/ets/models/TimelineHighlightsStore.ets');

function makeHarness(initialLines = []) {
  let target = 'chat-1';
  let generation = 1;
  const scope = 'hub-1/mgr-1';
  const scrolled = [];
  let syncCalls = 0;
  let loadOlderImpl = async () => false;
  let repoCalls = [];

  const model = {
    connected: true,
    timelineHighlights: true,
    hasMoreMessages: true,
    oldestTranscriptSeq: 100,
    selected: { machine: 'm1', session: 'chat-1', id: 'chat-1' },
    messages: [],
    pendingDecisions: [],
    isChat: () => true,
    scope: () => scope,
    connectionGeneration: () => generation,
    target: () => target,
    owns: (g, s) => g === generation && s === scope,
    transcriptItems: () => [],
    markQuestionAnswersRead: async () => {},
    loadOlder: () => loadOlderImpl(),
    repo: () => ({
      call: async (path) => {
        repoCalls.push(path);
        return { history: 'h1', inputs: [] };
      }
    })
  };

  const host = {
    model,
    lines: initialLines.slice(),
    isActive: () => true,
    isMounted: () => true,
    scrollToLine(index, id) {
      scrolled.push({ index, id });
    },
    syncTimeline() {
      syncCalls += 1;
    }
  };

  return {
    model,
    host,
    scrolled,
    repoCalls,
    getSyncCalls: () => syncCalls,
    setTarget(next) {
      target = next;
      model.selected = { machine: 'm1', session: next, id: next };
    },
    setLoadOlder(fn) {
      loadOlderImpl = fn;
    }
  };
}

test('fast-path jumpToTurn cancels an in-flight older-turn jump so it cannot yank scroll back', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([{ id: 'line-b', message: { itemId: 'turn-b', id: 'turn-b' } }]);

  let loadStarted;
  let releaseLoad;
  const started = new Promise((resolve) => { loadStarted = resolve; });
  const gate = new Promise((resolve) => { releaseLoad = resolve; });

  h.setLoadOlder(async () => {
    loadStarted();
    await gate;
    h.host.lines.unshift({ id: 'line-a', message: { itemId: 'turn-a', id: 'turn-a' } });
    return true;
  });

  const jumpA = store.jumpToTurn(h.host, 'turn-a', -1, 10);
  await started;
  assert.equal(store.jumpingTurnId, 'turn-a');

  // User taps already-loaded turn-b while turn-a is still loading older pages.
  await store.jumpToTurn(h.host, 'turn-b', 0, 20);
  assert.equal(store.jumpingTurnId, '', 'fast-path jump must clear jumpingTurnId from superseded jump');

  releaseLoad();
  await jumpA;

  assert.deepEqual(h.scrolled, [{ index: 0, id: 'line-b' }], 'superseded turn-a must not yank scroll away from turn-b');
  assert.equal(h.getSyncCalls(), 0, 'superseded turn-a must not trigger syncTimeline after cancellation');
  store.dispose();
});

test('overlapping slow jumpToTurn calls fence out the superseded jump', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);

  const gates = [];
  let loadCalls = 0;
  h.setLoadOlder(async () => {
    loadCalls += 1;
    const callNo = loadCalls;
    let release;
    const p = new Promise((resolve) => { release = resolve; });
    gates.push({ callNo, release });
    await p;
    if (callNo === 1) {
      h.host.lines.push({ id: 'line-a', message: { itemId: 'turn-a', id: 'turn-a' } });
    } else if (callNo === 2) {
      h.host.lines.push({ id: 'line-b', message: { itemId: 'turn-b', id: 'turn-b' } });
    }
    return true;
  });

  const jumpA = store.jumpToTurn(h.host, 'turn-a', -1, 10);
  while (gates.length < 1) await Promise.resolve();

  const jumpB = store.jumpToTurn(h.host, 'turn-b', -1, 20);
  while (gates.length < 2) await Promise.resolve();
  assert.equal(store.jumpingTurnId, 'turn-b');

  // Release superseded jump A first — it must not scroll or clear jump B's jumpingTurnId.
  gates[0].release();
  await jumpA;
  assert.equal(h.scrolled.length, 0, 'superseded jump A must not scroll');
  assert.equal(store.jumpingTurnId, 'turn-b', 'superseded jump A must not clear jump B indicator');

  // Release jump B — it completes normally.
  gates[1].release();
  await jumpB;
  assert.deepEqual(h.scrolled, [{ index: 1, id: 'line-b' }], 'latest jump B must scroll to turn-b');
  assert.equal(store.jumpingTurnId, '');
  store.dispose();
});

test('reset and conversation switch during loadOlder cancel jumpToTurn and skip stale syncTimeline', async () => {
  const store = new TimelineHighlightsStore();
  const h = makeHarness([]);

  let releaseLoad;
  const gate = new Promise((resolve) => { releaseLoad = resolve; });
  h.setLoadOlder(async () => {
    await gate;
    h.host.lines.push({ id: 'line-old', message: { itemId: 'turn-old', id: 'turn-old' } });
    return true;
  });

  const jump = store.jumpToTurn(h.host, 'turn-old', -1, 5);
  await Promise.resolve();
  assert.equal(store.jumpingTurnId, 'turn-old');

  // User switches conversation (same hub/generation) and store resets.
  h.setTarget('chat-2');
  store.reset();
  assert.equal(store.jumpingTurnId, '', 'reset() must clear jumpingTurnId');

  releaseLoad();
  await jump;

  assert.equal(h.getSyncCalls(), 0, 'stale jump after target switch/reset must not call syncTimeline');
  assert.equal(h.scrolled.length, 0, 'stale jump after target switch/reset must not scroll');
  store.dispose();
});
