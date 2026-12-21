import assert from 'node:assert/strict';
import fs from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/models/ExtensionSidePanelModel.ets')) {
      if (specifier === './ClientModel') return { url: 'mock:esp-client', shortCircuit: true };
      if (specifier === './ExtensionUI') return { url: 'mock:esp-ui', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (fs.existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'mock:esp-client') return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    if (url === 'mock:esp-ui') return { format: 'module', source: 'export {};', shortCircuit: true };
    if (url.endsWith('.ets')) {
      const src = fs.readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ExtensionSidePanelModel } = await import('../entry/src/main/ets/models/ExtensionSidePanelModel.ets');

test('ExtensionSidePanelModel refreshes after hello even though ClientModel notifies listeners before updating connected and features', async () => {
  const listeners = new Set();
  const requests = [];
  const client = {
    profile: { id: 'hub-1', manager: 'assistant' },
    connected: false,
    features: [],
    scope: () => 'hub-1:assistant',
    connectionGeneration: () => 2,
    owns: (g, s) => g === 2 && s === 'hub-1:assistant',
    observeEvents(cb) {
      listeners.add(cb);
      return () => { listeners.delete(cb); };
    },
    repo: () => ({
      call: async (path) => {
        requests.push(path);
        return {
          ui: [
            { extension: 'bookshelf', extension_name: 'Bookshelf', id: 'reader', placement: 'side_panel', title: 'Reading' }
          ]
        };
      }
    })
  };

  const panel = new ExtensionSidePanelModel();
  panel.bind(client);

  // Mirrors ClientModel.event() ordering: eventListeners fire (line 3573) before features (line 3599) and connected = true (line 3622).
  for (const cb of listeners) {
    cb('{"type":"hello"}', 'hello');
  }
  client.features = ['extensions', 'extension_ui_slots'];
  client.connected = true;

  await new Promise((resolve) => setImmediate(resolve));
  await new Promise((resolve) => setImmediate(resolve));

  assert.equal(requests.length, 1, 'hello event must trigger side-panel slot refresh once ClientModel flips connected=true and features');
  assert.equal(panel.places.length, 1);
  assert.equal(panel.places[0].uiId, 'reader');
  panel.dispose();
});

test('stale ExtensionSidePanelModel.refresh resolving or failing late does not overwrite newer places or close an open panel', async () => {
  const pending = [];
  const client = {
    profile: { id: 'hub-1', manager: 'assistant' },
    connected: true,
    features: ['extensions', 'extension_ui_slots'],
    scope: () => 'hub-1:assistant',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:assistant',
    observeEvents: () => () => {},
    repo: () => ({
      call: () => {
        const d = Promise.withResolvers();
        pending.push(d);
        return d.promise;
      }
    })
  };

  const panel = new ExtensionSidePanelModel();
  panel.bind(client);

  const staleRefresh = panel.refresh();
  const latestRefresh = panel.refresh();
  assert.equal(pending.length, 2);

  // Newer refresh completes first with the newly installed extension side panel.
  pending[1].resolve({
    ui: [
      { extension: 'bookshelf', extension_name: 'Bookshelf', id: 'reader', placement: 'side_panel', title: 'Reading' }
    ]
  });
  await latestRefresh;
  assert.equal(panel.places.length, 1);
  assert.equal(panel.toggleForExtension('bookshelf', 'library'), true);
  assert.equal(panel.open, true);

  // Older refresh fails late; it must not wipe places or close the active panel.
  pending[0].reject(new Error('timeout'));
  await staleRefresh;

  assert.equal(panel.places.length, 1, 'late failing refresh must not clear newer places');
  assert.equal(panel.open, true, 'late failing refresh must not close an already open side panel');
  panel.dispose();
});
