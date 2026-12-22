import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/ExtensionNavigation.ets') && specifier === './ClientModel') {
      return { url: 'extnav-sp-mock:client', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      const base = new URL(specifier, context.parentURL);
      return { url: base.href + (existsSync(new URL(base.href + '.ts')) ? '.ts' : '.ets'), shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'extnav-sp-mock:client') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(cleaned), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { ExtensionNavigation } = await import('../entry/src/main/ets/models/ExtensionNavigation.ets');

function panelEntry(id, title = id) {
  return { extension: 'example', id, title, placement: 'side_panel' };
}

function makeFixture() {
  const generation = 1;
  const manager = 'assistant';
  const pendingCalls = [];
  const client = {
    profile: { id: 'hub', manager },
    connected: true,
    features: ['extensions', 'extension_ui_slots'],
    scope: () => `hub:${manager}`,
    connectionGeneration: () => generation,
    owns: (g, s) => g === generation && s === `hub:${manager}`,
    repo: () => ({
      call: (path) => {
        let resolve;
        let reject;
        const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
        pendingCalls.push({ path, resolve, reject });
        return promise;
      }
    }),
    observeEvents: () => () => {}
  };
  const nav = new ExtensionNavigation();
  nav.bind(client);
  return { nav, client, pendingCalls };
}

test('out-of-order refreshSidePanels does not overwrite newer sidePanels with stale response', async () => {
  const { nav, pendingCalls } = makeFixture();
  try {
    const p1 = nav.refreshSidePanels();
    const p2 = nav.refreshSidePanels();
    assert.equal(pendingCalls.length, 2);

    pendingCalls[1].resolve({ ui: [panelEntry('fresh-panel', 'Fresh')] });
    await p2;
    assert.deepEqual(nav.sidePanels.map((p) => p.uiId), ['fresh-panel']);

    pendingCalls[0].resolve({ ui: [panelEntry('stale-panel', 'Stale')] });
    await p1;
    assert.deepEqual(
      nav.sidePanels.map((p) => p.uiId),
      ['fresh-panel'],
      'stale refreshSidePanels response must not overwrite newer sidePanels'
    );
  } finally {
    nav.dispose();
  }
});

test('late rejection from superseded refreshSidePanels does not wipe newer sidePanels', async () => {
  const { nav, pendingCalls } = makeFixture();
  try {
    const p1 = nav.refreshSidePanels();
    const p2 = nav.refreshSidePanels();
    assert.equal(pendingCalls.length, 2);

    pendingCalls[1].resolve({ ui: [panelEntry('live-panel', 'Live')] });
    await p2;
    assert.deepEqual(nav.sidePanels.map((p) => p.uiId), ['live-panel']);

    pendingCalls[0].reject(new Error('transient_timeout'));
    await p1;
    assert.deepEqual(
      nav.sidePanels.map((p) => p.uiId),
      ['live-panel'],
      'stale refreshSidePanels failure must not wipe newer sidePanels'
    );
  } finally {
    nav.dispose();
  }
});

test('in-flight refreshSidePanels resolving after disconnect or invalidation does not repopulate sidePanels', async () => {
  const { nav, client, pendingCalls } = makeFixture();
  try {
    const p1 = nav.refreshSidePanels();
    assert.equal(pendingCalls.length, 1);

    client.connected = false;
    nav.connectionChanged();
    await nav.refreshSidePanels();
    assert.deepEqual(nav.sidePanels, []);

    pendingCalls[0].resolve({ ui: [panelEntry('ghost-panel', 'Ghost')] });
    await p1;
    assert.deepEqual(
      nav.sidePanels,
      [],
      'refreshSidePanels resolving while disconnected must not repopulate sidePanels'
    );
  } finally {
    nav.dispose();
  }
});
