import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const netState = {
  registerErr: null,
  unregisterCount: 0,
  boostThrow: false
};

globalThis.__nrTest = netState;

const moduleMap = new Map([
  ['./HarmonyNetworkTelemetry', `export const harmonyNetworkTelemetry = {
    attachNetResilience() {}, attachTransportObservers() {}, dispose() {}
  };`],
  ['@kit.NetworkKit', `
    const s = globalThis.__nrTest;
    export const connection = {
      NetBearType: { BEARER_CELLULAR: 0, BEARER_WIFI: 1, BEARER_BLUETOOTH: 2, BEARER_ETHERNET: 3 },
      createNetConnection() {
        return {
          on() {},
          register() {
            if (s.registerErr) throw s.registerErr;
          },
          unregister() {
            s.unregisterCount++;
          }
        };
      }
    };
  `],
  ['@kit.NetworkBoostKit', `
    const s = globalThis.__nrTest;
    export const netHandover = {
      ReEstAction: { QUERY_DNS: 1 },
      on() { if (s.boostThrow) throw new Error('801'); },
      off() {}
    };
    export const netQuality = {
      on() { if (s.boostThrow) throw new Error('801'); },
      off() {}
    };
  `],
  ['@kit.RemoteCommunicationKit', 'export const rcp = {};']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (moduleMap.has(specifier)) {
      return { url: 'nrtest:' + specifier, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('nrtest:')) {
      return { format: 'module', shortCircuit: true, source: moduleMap.get(url.slice('nrtest:'.length)) };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { NativeNetResilience } = await import('../entry/src/main/ets/platform/NativeNetResilience.ets');

test('lost event is not downgraded to quality_change or handover_start within coalesce window', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const nr = new NativeNetResilience();
  nr.setCoalesceMs(150);
  const events = [];
  nr.subscribe((ev) => events.push(ev));

  nr.handleNetLost();
  nr.handleNetScenes([{ scene: 'weakSignal' }]);
  t.mock.timers.tick(150);

  assert.equal(events.length, 1);
  assert.equal(events[0].kind, 'lost', 'trailing quality_change must not overwrite lost');
  assert.equal(events[0].online, false);
  assert.equal(events[0].shouldReconnect, false);

  nr.handleNetLost();
  nr.handleHandover({ handoverStart: {} });
  t.mock.timers.tick(150);

  assert.equal(events.length, 2);
  assert.equal(events[1].kind, 'lost', 'trailing handover_start must not overwrite lost');
  assert.equal(events[1].online, false);
});

test('handover_complete is not downgraded by trailing handover_start or available within coalesce window', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const nr = new NativeNetResilience();
  nr.setCoalesceMs(150);
  const events = [];
  nr.subscribe((ev) => events.push(ev));

  nr.handleHandover({ handoverComplete: { pathTypeChanged: true, reEstAction: 1 } });
  nr.handleHandover({ handoverStart: {} });
  t.mock.timers.tick(150);

  assert.equal(events.length, 1);
  assert.equal(events[0].kind, 'handover_complete', 'trailing handover_start must not overwrite handover_complete');
  assert.equal(events[0].shouldReconnect, true);
  assert.equal(events[0].shouldProbeDirect, true);

  nr.handleHandover({ handoverComplete: { pathTypeChanged: false, reEstAction: 0 } });
  nr.handleNetAvailable();
  t.mock.timers.tick(150);

  assert.equal(events.length, 2);
  assert.equal(events[1].kind, 'handover_complete', 'trailing available must not overwrite handover_complete');
  assert.equal(events[1].shouldReconnect, true);
  assert.equal(events[1].shouldProbeDirect, true);
});

test('startNetConnection unregisters NetConnection handle when register() throws', () => {
  netState.registerErr = new Error('register_failed');
  netState.unregisterCount = 0;
  netState.boostThrow = false;

  const nr = new NativeNetResilience();
  nr.start();
  nr.stop();
  netState.registerErr = null;

  assert.equal(netState.unregisterCount, 1, 'failed netCon.register() must unregister created NetConnection');
});

test('handleNetQos recovers from congestion on low RTT and notifies listeners when preferredPath changes', () => {
  const nr = new NativeNetResilience();
  nr.setCoalesceMs(0);
  const events = [];
  nr.subscribe((ev) => events.push(ev));

  // Put preferredPath into mptcp while scene remains normal (e.g. handoverStart).
  nr.handleHandover({ handoverStart: {} });
  assert.equal(nr.preferredPath, 'mptcp');
  events.length = 0;

  // High RTT enters congestion and changes preferredPath back to auto -> must notify subscribers.
  nr.handleNetQos([{ rttMs: 950 }]);
  assert.equal(nr.scene, 'congestion');
  assert.equal(nr.preferredPath, 'auto');
  assert.equal(events.length, 1, 'preferredPath update in handleNetQos must dispatch quality_change');
  assert.equal(events[0].kind, 'quality_change');
  assert.equal(events[0].preferredPath, 'auto');

  // Healthy RTT recovers scene back to normal.
  nr.handleNetQos([{ rttMs: 80 }]);
  assert.equal(nr.scene, 'normal', 'healthy RTT must clear congestion state back to normal');
});
