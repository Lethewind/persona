import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'ctr-stub:transport', shortCircuit: true };
    if (specifier === './ClientModel') return { url: 'ctr-stub:client', shortCircuit: true };
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'ctr-stub:kit', shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'ctr-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'request_failed', _u = false, _p = false, userMessage = '') {
              super(code);
              this.status = status;
              this.code = code;
              this.userMessage = userMessage;
            }
          }
        `
      };
    }
    if (url === 'ctr-stub:client') {
      return { format: 'module', shortCircuit: true, source: 'export class ClientModel {}' };
    }
    if (url === 'ctr-stub:kit') {
      return { format: 'module', shortCircuit: true, source: 'export const util = {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { ConversationTopicsStore } = await import('../entry/src/main/ets/models/ConversationTopicsStore.ets');
const { HttpFailure } = await import('ctr-stub:transport');

function topicBoardPayload(version, topics) {
  return {
    capability: 'available',
    board: {
      conversation_id: 'conv-1',
      version,
      topics,
      updated_at: '2026-12-21T16:00:00Z'
    },
    labels: {}
  };
}

function makeModel(call) {
  return {
    profile: { id: 'hub-1' },
    demo: false,
    connected: true,
    features: ['conversation_topics'],
    connectionGeneration: () => 1,
    scope: () => 'hub-1/mgr',
    owns: () => true,
    repo: () => ({ call })
  };
}

test('WebSocket invalidation arriving before addTopic/resolveTopic HTTP response does not cause mutation to return false', async () => {
  const store = new ConversationTopicsStore();
  let postStarted;
  let releasePost;
  const postInFlight = new Promise((resolve) => { postStarted = resolve; });
  const postGate = new Promise((resolve) => { releasePost = resolve; });

  const initialTopics = [{ id: 't1', title: 'Existing', status: 'needs_action' }];
  const addedTopics = [
    { id: 't1', title: 'Existing', status: 'needs_action' },
    { id: 't2', title: 'New topic', status: 'needs_action' }
  ];

  let serverVersion = 1;
  let serverTopics = initialTopics;

  const model = makeModel(async (path, method = 'GET') => {
    if (method === 'GET') {
      return topicBoardPayload(serverVersion, serverTopics);
    }
    if (method === 'POST' && path.endsWith('/topics/items')) {
      serverVersion = 2;
      serverTopics = addedTopics;
      postStarted();
      await postGate;
      return topicBoardPayload(2, addedTopics);
    }
    return topicBoardPayload(serverVersion, serverTopics);
  });

  await store.load(model, 'conv-1');
  const cell = store.cell('hub-1', 'conv-1');
  assert.equal(cell.state, 'ready');
  assert.equal(cell.board.version, 1);

  const adding = store.addTopic(model, 'conv-1', 'New topic', false, '');
  await postInFlight;

  // Simulate Hub broadcasting conversation_topics (version 2) over WS before HTTP POST response arrives.
  store.invalidate(model, 'conv-1', 2);
  await Promise.resolve();
  await Promise.resolve();

  releasePost();
  const ok = await adding;
  assert.equal(ok, true, 'addTopic must return true when HTTP POST succeeds even if WS invalidation arrived first');
  assert.equal(cell.board.version, 2);
  assert.equal(cell.board.topics.length, 2);
  assert.equal(cell.mutating, false);
});

test('ConversationTopicsStore surfaces validation errors, mutating state, and server errors on empty boards', async () => {
  const store = new ConversationTopicsStore();
  let failPost = true;
  let postStarted;
  let releasePost;
  const postInFlight = new Promise((resolve) => { postStarted = resolve; });
  const postGate = new Promise((resolve) => { releasePost = resolve; });

  const model = makeModel(async (_path, method = 'GET') => {
    if (method === 'GET') {
      return topicBoardPayload(0, []);
    }
    postStarted();
    await postGate;
    if (failPost) {
      throw new HttpFailure(500, 'topics_write_failed', false, false, 'Could not save topic');
    }
    return topicBoardPayload(1, [{ id: 't1', title: 'First topic', status: 'needs_action' }]);
  });

  await store.load(model, 'conv-empty');
  const cell = store.cell('hub-1', 'conv-empty');
  assert.equal(cell.state, 'empty');

  // 1. Validation error when adding a resolved topic without a resolution note on an empty board.
  const invalidOk = await store.addTopic(model, 'conv-empty', 'Already done', true, '   ');
  assert.equal(invalidOk, false);
  assert.equal(cell.actionError, 'topics_resolve_note_required', 'empty board must expose validation error');
  store.dismissError('hub-1', 'conv-empty');
  assert.equal(cell.actionError, '', 'dismissError must clear actionError on empty board');

  // 2. Server error on empty board must set mutating while in flight and surface actionError on failure.
  const adding = store.addTopic(model, 'conv-empty', 'First topic', false, '');
  await postInFlight;
  assert.equal(cell.mutating, true, 'empty board must reflect mutating=true while POST is in flight');
  releasePost();
  const failedOk = await adding;
  assert.equal(failedOk, false);
  assert.equal(cell.mutating, false);
  assert.equal(cell.actionError, 'Could not save topic', 'empty board must expose server error on mutation failure');
});
