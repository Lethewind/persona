import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const modelUrl = new URL('../entry/src/main/ets/models/DirectionTreeModel.ets', import.meta.url);
const directionsUrl = new URL('../entry/src/main/ets/core/Directions.ts', import.meta.url);
const preferenceUrl = 'direction-tree-hello-fixture:appearance';
const transportUrl = 'direction-tree-hello-fixture:transport';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL === modelUrl.href) {
      if (specifier === '../core/Directions') return { url: directionsUrl.href, shortCircuit: true };
      if (specifier === './DeviceLook') return { url: preferenceUrl, shortCircuit: true };
      if (specifier === '../platform/HubTransport') return { url: transportUrl, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === preferenceUrl) {
      return { format: 'module', source: 'export const deviceLook = { sidebarConversationTreeEnabled: false };', shortCircuit: true };
    }
    if (url === transportUrl) {
      return {
        format: 'module',
        source: 'export class HttpFailure extends Error { constructor(status, code = "") { super(code); this.status = status; this.code = code; } }',
        shortCircuit: true
      };
    }
    if (url === modelUrl.href) {
      const source = stripTypeScriptTypes(readFileSync(modelUrl, 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, ''), { mode: 'transform' });
      return { format: 'module', source, shortCircuit: true };
    }
    return next(url, context);
  }
});

const { DirectionTreeModel } = await import(modelUrl);

const pinned = { id: 'pinned', name: 'Community garden', tasks: [{ id: 'first', state: 'planned' }] };
const main = { id: 'main', secretary: true, tasks: [{ id: 'second', state: 'review' }] };

test('DirectionTreeModel refreshes on hello even though ClientModel notifies eventListeners before flipping connected=true', async () => {
  const requests = [];
  const listeners = new Set();
  const repo = {
    transport: { id: 't1' },
    isDefaultManager: () => true,
    call(path) {
      const d = Promise.withResolvers();
      requests.push({ path, ...d });
      return d.promise;
    }
  };
  const owner = {
    connected: false,
    generation: 1,
    scope: () => 'hub-1:default',
    connectionGeneration() { return this.generation; },
    owns(gen, sc) { return gen === this.generation && sc === this.scope(); },
    repo: () => repo,
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    }
  };

  const store = new DirectionTreeModel();
  store.bind(owner);
  assert.equal(requests.length, 0);

  // Mirrors ClientModel.event() ordering: eventListeners fire (line 3573) before connected = true (line 3622).
  for (const cb of listeners) {
    cb('{"type":"hello"}', 'hello');
  }
  owner.connected = true;

  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(requests.length, 1, 'hello event must trigger DirectionTreeModel refresh after connected flips true');
  requests[0].resolve({ directions: [pinned] });
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(store.directionTreeStatus, 'ready');
  assert.deepEqual(store.directionTree.directions.map((n) => n.id), ['pinned']);
  store.close();
});

test('DirectionTreeModel.refreshDirectionTree(false) does not reuse a stale-generation pending request after reconnect', async () => {
  const requests = [];
  let currentTransport = { id: 't1' };
  const repo = {
    get transport() { return currentTransport; },
    isDefaultManager: () => true,
    call(path) {
      const d = Promise.withResolvers();
      requests.push({ path, transport: currentTransport, ...d });
      return d.promise;
    }
  };
  const owner = {
    connected: true,
    generation: 1,
    scope: () => 'hub-1:default',
    connectionGeneration() { return this.generation; },
    owns(gen, sc) { return gen === this.generation && sc === this.scope(); },
    repo: () => repo,
    observeEvents: () => () => {}
  };

  const store = new DirectionTreeModel();
  store.bind(owner);
  const stale = store.refreshDirectionTree(false);
  assert.equal(requests.length, 1);

  // Connection generation and transport rotate on reconnect while generation-1 request is still hanging.
  owner.generation = 2;
  currentTransport = { id: 't2' };

  const fresh = store.refreshDirectionTree(false);
  assert.equal(requests.length, 2, 'refreshDirectionTree(false) must not return a dead pending request from an old connection generation');
  assert.equal(requests[1].transport.id, 't2');

  requests[1].resolve({ directions: [main] });
  await fresh;
  requests[0].resolve({ directions: [pinned] });
  await stale;

  assert.equal(store.directionTreeStatus, 'ready');
  assert.deepEqual(store.directionTree.directions.map((n) => n.id), ['main']);
  store.close();
});
