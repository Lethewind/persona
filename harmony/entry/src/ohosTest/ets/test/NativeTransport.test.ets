import { nativeHubAccessTests } from './NativeHubAccess.test';
import { ReconnectEpochFence } from '../../../main/ets/core/ReconnectEpochFence';
import { TranscriptPaginationGuard, MAX_AUTO_EARLIER_FILLS } from '../../../main/ets/core/TranscriptPaginationGuard';
import type { LinkTransaction } from '../../../main/ets/core/NetworkTelemetry';
import { NetworkLinkTelemetryTracker, scrubTelemetryPayload } from '../../../main/ets/core/NetworkTelemetry';
import { HarmonyNetworkTelemetry } from '../../../main/ets/platform/HarmonyNetworkTelemetry';
import { NativeNetResilience } from '../../../main/ets/platform/NativeNetResilience';
import { Pairing } from '../../../main/ets/platform/Pairing';
import { afterAll, beforeAll, describe, it, expect } from '@ohos/hypium';
import { abilityDelegatorRegistry } from '@kit.TestKit';
import { util } from '@kit.ArkTS';
import type { BusinessError } from '@kit.BasicServicesKit';
import { relationalStore } from '@kit.ArkData';
import { connection, socket, webSocket } from '@kit.NetworkKit';
import { startIPv6Relay } from './NativeIPv6Relay';
import { HubTransport, EndpointConfig, HttpFailure } from '../../../main/ets/platform/HubTransport';
import { HubRepository } from '../../../main/ets/models/HubRepository';
import { LocalStore } from '../../../main/ets/platform/LocalStore';
import { Wire } from '../../../main/ets/models/Wire';
import { nativeTestContext } from './NativeContext';
import { setClientLanguage } from '../../../main/ets/core/ClientLocale';

export function fixtureArgument(key: string): string {
  const parameters = abilityDelegatorRegistry.getArguments().parameters;
  return parameters[key] || parameters['-s ' + key] || '';
}
function fixture(pin: string = fixtureArgument('fixturePin')): HubTransport {
  return new HubTransport(new EndpointConfig(fixtureArgument('fixtureAddress'), '00000000-0000-4000-8000-000000000001', 'synthetic-fixture-token', pin, 'synthetic'));
}
async function pause(): Promise<void> { await new Promise<void>((resolve) => setTimeout(resolve, 20)); }
async function count(name: string, pin: string = fixtureArgument('fixturePin')): Promise<number> {
  const transport = fixture(pin);
  try { return Wire.number(Wire.parse(await transport.request('/api/v1/test/stats')), name); } finally { transport.close(); }
}

const ipv6FixtureHost = 'hub-v6.test';

function ipv6Fixture(host: string, pin: string = fixtureArgument('fixturePin')): HubTransport {
  const port = Number(fixtureArgument('ipv6FixturePort'));
  if (!Number.isInteger(port) || port < 1 || port > 65535) throw new Error('invalid_fixture_port');
  return new HubTransport(new EndpointConfig('https://' + host + ':' + port + '/',
    '00000000-0000-4000-8000-000000000001', 'synthetic-fixture-token', pin, 'synthetic'));
}

async function receiveHello(transport: HubTransport, key?: number): Promise<Record<string, Object>> {
  let hello: Record<string, Object> = {};
  await transport.connect((payload: string): void => {
    const message = Wire.parse(payload);
    if (Wire.text(message, 'type') === 'hello') hello = message;
  }, undefined, undefined, key);
  for (let attempt = 0; attempt < 100 && !Wire.has(hello, 'type'); attempt++) await pause();
  expect(Wire.text(hello, 'type')).assertEqual('hello');
  expect(transport.hello(['elicitation'])).assertTrue();
  return Wire.object(hello, 'fixture_identity');
}

export function nativeIPv6TransportTests(): void {
  describe('NativeIPv6Transport', (): void => {
    let relay: socket.TCPSocketServer | undefined;
    beforeAll(async (): Promise<void> => {
      if (fixtureArgument('ipv6ForwardPort')) relay = await startIPv6Relay(Number(fixtureArgument('ipv6FixturePort')),
        Number(fixtureArgument('ipv6ForwardPort')));
    });
    afterAll(async (): Promise<void> => { if (relay) await relay.close(); });
    it('receives_a_hub_hello_over_the_ipv6_loopback_literal', 0, async (): Promise<void> => {
      const literal = ipv6Fixture('[::1]');
      try { await receiveHello(literal); } finally { literal.close(); }
    });
    it('resolves_only_ipv6_for_the_fixture_domain', 0, async (): Promise<void> => {
      await connection.addCustomDnsRule(ipv6FixtureHost, ['::1']);
      try {
        const results = await connection.getAddressesByName(ipv6FixtureHost);
        expect(results.length > 0).assertTrue();
        expect(results.every((address: connection.NetAddress): boolean => address.family === 2)).assertTrue();
      } finally { await connection.removeCustomDnsRule(ipv6FixtureHost); }
    });
    it('connects_the_hub_and_child_stream_with_the_aaaa_only_domain_and_pin', 0, async (): Promise<void> => {
      await connection.addCustomDnsRule(ipv6FixtureHost, ['::1']);
      const main = ipv6Fixture(ipv6FixtureHost), child = main.stream('/api/v1/ws?stream=ipv6');
      const wrongPin = ipv6Fixture(ipv6FixtureHost, 'A'.repeat(43));
      try {
        const primary = await receiveHello(main), stream = await receiveHello(child);
        for (const peer of [primary, stream]) {
          expect(Wire.text(peer, 'host')).assertEqual(ipv6FixtureHost + ':' + fixtureArgument('ipv6FixturePort'));
          expect(Wire.text(peer, 'sni')).assertEqual(ipv6FixtureHost);
        }
        expect(Wire.text(primary, 'path')).assertEqual('/api/v1/ws');
        expect(Wire.text(stream, 'path')).assertEqual('/api/v1/ws?stream=ipv6');
        let rejected = false;
        try { await wrongPin.connect((): void => {}); } catch (_) { rejected = true; }
        expect(rejected).assertTrue();
      } finally {
        wrongPin.close(); child.close(); main.close();
        await connection.removeCustomDnsRule(ipv6FixtureHost);
      }
    });
  });
}

// WebSocketServer has no getLocalAddress. Retry only the race between
// releasing the OS-selected TCP port and starting the WebSocket listener.
async function startLoopbackServer(server: webSocket.WebSocketServer): Promise<number> {
  const attempts = 4;
  for (let attempt = 1; attempt <= attempts; attempt++) {
    try {
      const probe = socket.constructTCPSocketServerInstance();
      let port = 0;
      try {
        await probe.listen({ address: '127.0.0.1', port: 0, family: 1 });
        port = (await probe.getLocalAddress()).port || 0;
      } finally { await probe.close(); }
      if (port <= 0) throw new Error('invalid_loopback_port');
      if (await server.start({ serverIP: '127.0.0.1', serverPort: port, maxConnectionsForOneClient: 4,
        maxConcurrentClientsNumber: 4 })) return port;
      throw new Error('loopback_start_failed');
    } catch (error) {
      // TCP listen and WebSocket start have distinct address-in-use codes.
      const code = (error as BusinessError).code;
      if (attempt === attempts || (code !== 2303198 && code !== 2302007)) throw error as Error;
    }
  }
  throw new Error('loopback_start_failed');
}

export default function nativeTransportTests(): void {
  nativeHubAccessTests(fixtureArgument('fixtureAddress'), fixtureArgument('fixturePin'));
  describe('NativeTransport', (): void => {
    it('distinguishes_a_live_route_switch_from_a_peer_restart_on_loopback', 0, async (): Promise<void> => {
      // Never send fixture credentials to this listener.
      const server = webSocket.createWebSocketServer();
      const peers: webSocket.WebSocketConnection[] = [];
      server.on('connect', (peer: webSocket.WebSocketConnection): void => {
        peers.push(peer);
        server.send('{"type":"hello","hub_id":"loopback"}', peer).catch((): boolean => false);
      });
      const port = await startLoopbackServer(server);
      const config = new EndpointConfig('http://127.0.0.1:' + port + '/', 'loopback', 'synthetic-loopback', '');
      config.debugLoopbackMock = true;
      const first = new HubTransport(config), second = new HubTransport(config), third = new HubTransport(config);
      const telemetry = new HarmonyNetworkTelemetry();
      try {
        telemetry.attachTransportObservers();
        await receiveHello(first, 109);
        first.beginReplacement('route');
        first.close();
        await receiveHello(second, 109);
        telemetry.onBackground();
        await server.close(peers[1], { code: 1001, reason: 'fixture-restart' });
        for (let attempt = 0; attempt < 100 && !second.getCloseCode(); attempt++) await pause();
        expect(second.getCloseCode()).assertEqual(1001);
        telemetry.onForeground();
        await receiveHello(third, 109);
        const spans = Wire.rows(telemetry.exportDiagnostics(), 'transactions');
        expect(spans.length).assertEqual(2);
        expect(Wire.text(spans[0], 'name')).assertEqual('ws.switch');
        expect(Wire.text(spans[0], 'op')).assertEqual('network.reroute');
        const switched = Wire.object(spans[0], 'attributes');
        expect(Wire.text(switched, 'reason')).assertEqual('route');
        expect(Wire.number(switched, 'offline_ms', -1)).assertEqual(0);
        expect(Wire.number(switched, 'down_ms', -1) >= 0).assertTrue();
        expect(Wire.text(spans[1], 'name')).assertEqual('ws.drop');
        const drop = Wire.object(spans[1], 'attributes');
        expect(Wire.number(drop, 'close_code')).assertEqual(1001);
        expect(Wire.text(drop, 'cause')).assertEqual('restart');
        expect(Wire.text(drop, 'app_state')).assertEqual('background');
        expect(Wire.has(drop, 'error_code')).assertFalse();
        expect(JSON.stringify(spans).includes('fixture-restart')).assertFalse();
      } finally {
        first.close(); second.close(); third.close(); telemetry.dispose(); await server.stop();
      }
    });
    it('keeps_an_unclosed_socket_error_numeric_without_inventing_a_close_code', 0, (): void => {
      const spans: LinkTransaction[] = [];
      const link = new NetworkLinkTelemetryTracker((span: LinkTransaction): void => { spans.push(span); });
      link.socket(1, 'drop', false, 10, { errorCode: 2303109, appState: 'foreground' });
      link.socket(1, 'hello', false, 20);
      const drop = Wire.object(scrubTelemetryPayload(spans[0]), 'attributes');
      expect(Wire.number(drop, 'error_code')).assertEqual(2303109);
      expect(Wire.text(drop, 'cause')).assertEqual('other');
      expect(Wire.has(drop, 'close_code')).assertFalse();
    });
    it('stops_non_advancing_history_and_rejects_stale_writer_callbacks', 0, (): void => {
      const pages = new TranscriptPaginationGuard();
      const first = pages.begin('a', 10);
      if (!first) throw new Error('expected_first_page');
      expect(pages.finish(first, 10, false, true)).assertFalse();
      expect(pages.begin('a', 10) === undefined).assertTrue();
      pages.observeUserScroll(-1);
      expect(pages.begin('a', 10) === undefined).assertTrue();
      let before = 10;
      for (let round = 0; round < 8; round++) {
        const page = pages.begin('b', before);
        if (page) { before--; expect(pages.finish(page, before, true, true)).assertTrue(); }
      }
      expect(10 - before).assertEqual(MAX_AUTO_EARLIER_FILLS);
      expect(pages.begin('b', before, true) !== undefined).assertTrue();
      const fence = new ReconnectEpochFence();
      const old = fence.advance('a');
      expect(fence.admit(old, 8)).assertTrue();
      const wake = fence.advance();
      expect(fence.admit(old, 90)).assertFalse();
      expect(fence.admit(wake, 7)).assertFalse();
      expect(fence.admit(wake)).assertTrue();
      expect(fence.admit(wake, 9)).assertTrue();
      expect(fence.admit(fence.advance('b'), 1)).assertTrue();
      expect(fence.admit(wake, 10)).assertFalse();
    });
    it('reports_only_templated_fixture_requests_and_detaches_on_dispose', 0, async (): Promise<void> => {
      const telemetry = new HarmonyNetworkTelemetry();
      const transport = fixture();
      try {
        telemetry.attachTransportObservers();
        await transport.request('/api/v1/test/stats');
        expect(Wire.number(telemetry.exportDiagnostics(), 'pendingCount')).assertEqual(1);
        telemetry.onBackground();
        const snapshot = JSON.stringify(telemetry.exportDiagnostics());
        expect(snapshot.includes('http.requests')).assertTrue();
        expect(snapshot.includes('GET /api/v1/:id/:id')).assertTrue();
        expect(snapshot.includes('http.response.status_code')).assertTrue();
        expect(snapshot.includes(fixtureArgument('fixtureAddress'))).assertFalse();
        expect(snapshot.includes('synthetic-fixture-token')).assertFalse();
        telemetry.dispose();
        await transport.request('/api/v1/test/stats');
        expect(Wire.number(telemetry.exportDiagnostics(), 'pendingCount')).assertEqual(0);
      } finally { telemetry.dispose(); transport.close(); }
    });
    it('reports_a_link_outage_without_culture_and_unsubscribes', 0, (): void => {
      const telemetry = new HarmonyNetworkTelemetry();
      const source = new NativeNetResilience();
      source.setCoalesceMs(0);
      try {
        telemetry.attachNetResilience(source);
        source.handleNetLost();
        source.handleCapabilitiesChange('wifi', true);
        const snapshot = telemetry.exportDiagnostics();
        snapshot['contexts'] = Wire.parse('{"culture":{"locale":"en","timezone":"UTC","calendar":"gregorian","is_24_hour_format":true}}');
        const clean = JSON.stringify(scrubTelemetryPayload(snapshot));
        expect(clean.includes('net.offline')).assertTrue();
        expect(clean.includes('persona.network')).assertTrue();
        expect(clean.includes('culture')).assertFalse();
        expect(clean.includes('timezone')).assertFalse();
        telemetry.dispose();
        source.handleNetLost();
        expect(JSON.stringify(telemetry.exportDiagnostics()).includes('persona.network')).assertFalse();
      } finally { telemetry.dispose(); }
    });
    it('committed_app_language_updates_http_and_existing_websocket_locale', 0, async (): Promise<void> => {
      const transport = fixture();
      try {
        await transport.connect((): void => {});
        for (const language of ['en-US', 'ja-JP', 'zh-CN']) {
          const expected = language === 'zh-CN' ? 'zh-Hans' : language === 'ja-JP' ? 'ja' : 'en';
          setClientLanguage(language); expect(transport.hello(['elicitation'])).assertTrue();
          let response: Record<string, Object> = {};
          for (let attempt = 0; attempt < 100; attempt++) {
            response = Wire.parse(await transport.request('/api/v1/test/client'));
            if (Wire.text(Wire.object(response, 'hello'), 'locale') === expected) break;
            await pause();
          }
          expect(Wire.text(response, 'locale')).assertEqual(expected);
          expect(Wire.text(Wire.object(response, 'hello'), 'locale')).assertEqual(expected);
        }
      } finally { setClientLanguage('default'); transport.close(); }
    });
    it('http_client_identity_matches_the_websocket_capability_registration', 0, async (): Promise<void> => {
      const transport = fixture();
      try {
        await transport.connect(() => {}, () => {}); expect(transport.hello(['elicitation'])).assertTrue();
        let response: Record<string, Object> = Wire.payload([], []);
        for (let attempt = 0; attempt < 100; attempt++) {
          response = Wire.parse(await transport.request('/api/v1/test/client'));
          if (Wire.text(Wire.object(response, 'hello'), 'platform')) break; await pause();
        }
        const header = Wire.text(response, 'client'), hello = Wire.object(response, 'hello');
        expect(header).assertEqual('harmony/' + Wire.text(hello, 'version'));
        expect(Wire.text(response, 'legacy')).assertEqual(header); expect(Wire.text(response, 'source')).assertEqual('app');
        expect(Wire.strings(hello, 'features').includes('elicitation')).assertTrue();
      } finally { transport.close(); }
    });

    it('pairing_verifies_candidates_anonymously_before_the_confirmed_exchange', 0, async (): Promise<void> => {
      const address = fixtureArgument('fixtureAddress'), pin = fixtureArgument('fixturePin');
      const query = 'persona://pair?url=' + encodeURIComponent(address) + '&token=synthetic-fixture-token&hub=00000000-0000-4000-8000-000000000001&fp=' + encodeURIComponent(pin) + '&alt=' + encodeURIComponent('https://127.0.0.1:38664/');
      const pairing = Pairing.parse(query), target = await pairing.inspect(), endpoint = await pairing.redeem(target, 'Synthetic native test');
      expect(endpoint.hubId).assertEqual('00000000-0000-4000-8000-000000000001');
      expect(endpoint.token).assertEqual('synthetic-fixture-token'); expect(endpoint.alternateUrls.length).assertEqual(1);
      expect(await count('anonymous_health') >= 2).assertTrue(); expect(await count('authenticated_health')).assertEqual(0);
      let rejected = false; try { await pairing.redeem(target); } catch (_) { rejected = true; } expect(rejected).assertTrue();
    });
    it('a_pinned_reconnect_uses_a_verified_advertised_address_without_bearer_probes', 0, async (): Promise<void> => {
      const address = fixtureArgument('fixtureAddress'), pin = fixtureArgument('fixturePin');
      expect(await Pairing.reachable('https://127.0.0.1:1/', [address], '00000000-0000-4000-8000-000000000001', pin)).assertEqual(address.endsWith('/') ? address : address + '/');
      let rejected = false;
      try { await Pairing.reachable(address, [address], 'a-different-hub', pin); } catch (_) { rejected = true; }
      expect(rejected).assertTrue(); expect(await count('authenticated_health')).assertEqual(0);
    });

    it('wrong_pins_send_neither_http_authorization_nor_websocket_upgrade', 0, async (): Promise<void> => {
      const before = await count('forbidden'), upgrades = await count('ws');
      const bad = fixture('A'.repeat(43)); let rejected = false;
      try { await bad.request('/api/v1/test/forbidden'); } catch (_) { rejected = true; } finally { bad.close(); }
      expect(rejected).assertTrue();
      const wrongSocket = fixture('A'.repeat(43)); rejected = false;
      try { await wrongSocket.connect(() => {}, () => {}); } catch (_) { rejected = true; } finally { wrongSocket.close(); }
      expect(rejected).assertTrue(); expect(await count('forbidden')).assertEqual(before); expect(await count('ws')).assertEqual(upgrades);
    });
    it('http_accepted_operations_remain_nonreleasable_in_the_real_transport_and_database', 0, async (): Promise<void> => {
      const context = nativeTestContext(), name = 'native-pending-' + util.generateRandomUUID() + '.db', local = new LocalStore(name);
      const config = new EndpointConfig(fixtureArgument('fixtureAddress'), '00000000-0000-4000-8000-000000000001', 'synthetic-fixture-token', fixtureArgument('fixturePin'), 'synthetic');
      const repo = new HubRepository(config, local);
      try {
        await local.open(context); let pending = false;
        try { await repo.call('/api/v1/test/pending', 'POST'); } catch (error) { pending = error instanceof HttpFailure && error.resultPending; }
        expect(pending).assertTrue(); const record = repo.mutations?.blocked()[0]; expect(!!record).assertTrue();
        if (record) { expect(record.state).assertEqual('pending'); await repo.mutations?.acknowledge(record.id); }
        expect(repo.mutations?.blocked().length).assertEqual(1);
      } finally { repo.close(); await local.close(); await relationalStore.deleteRdbStore(context, name); }
    });
    it('transfer_acceptance_returns_its_task_id_without_releasing_other_pending_writes', 0, async (): Promise<void> => {
      const transport = fixture();
      try {
        const accepted = Wire.parse(await transport.requestAccepted('/api/v1/files/transfer', 'POST', '{}'));
        expect(Wire.text(accepted, 'id')).assertEqual('synthetic-transfer');
        expect(Wire.text(accepted, 'state')).assertEqual('running');
        let blocked = false;
        try { await transport.request('/api/v1/files/transfer', 'POST', '{}'); } catch (error) { blocked = error instanceof HttpFailure && error.resultPending; }
        expect(blocked).assertTrue();
        let restricted = false;
        try { await transport.requestAccepted('/api/v1/test/pending', 'POST', '{}'); } catch (_) { restricted = true; }
        expect(restricted).assertTrue();
      } finally { transport.close(); }
    });
    it('an_invalid_utf8_transfer_receipt_remains_an_unknown_dispatched_result', 0, async (): Promise<void> => {
      const transport = fixture();
      try {
        let uncertain = false;
        try { await transport.requestAccepted('/api/v1/files/transfer?invalid_utf8=1', 'POST', '{}'); }
        catch (error) { uncertain = error instanceof HttpFailure && error.resultUnknown; }
        expect(uncertain).assertTrue();
      } finally { transport.close(); }
    });
    it('invalid_utf8_put_and_delete_responses_keep_dispatched_writes_unknown', 0, async (): Promise<void> => {
      const transport = fixture();
      try {
        const methods: string[] = ['PUT', 'DELETE'];
        for (const method of methods) {
          let uncertain = false;
          try { await transport.request('/api/v1/test/invalid-utf8', method, '{}'); }
          catch (error) { uncertain = error instanceof HttpFailure && error.resultUnknown; }
          expect(uncertain).assertTrue();
        }
      } finally { transport.close(); }
    });
    it('fragmented_hello_is_reassembled_and_close_discards_queued_application_frames', 0, async (): Promise<void> => {
      const transport = fixture(), before = await count('data'); let hello = false;
      try {
        await transport.connect((payload: string) => { if (Wire.text(Wire.parse(payload), 'type') === 'hello') hello = true; }, () => {});
        for (let attempt = 0; attempt < 100 && !hello; attempt++) await pause();
        expect(hello).assertTrue(); expect(transport.send('{"must_not_send_after_close":true}')).assertTrue(); transport.close();
        for (let attempt = 0; attempt < 30; attempt++) await pause();
        expect(await count('data')).assertEqual(before); expect(transport.send('{}')).assertFalse();
      } finally { transport.close(); }
    });
    it('oversized_http_bodies_and_websocket_headers_close_without_unbounded_reads', 0, async (): Promise<void> => {
      const transport = fixture(); let rejected = false;
      try { await transport.request('/api/v1/test/oversized'); } catch (_) { rejected = true; } finally { transport.close(); }
      expect(rejected).assertTrue();
      const owner = fixture(), stream = owner.stream('/api/v1/test/large-ws'); let ended = false;
      try {
        await stream.connect(() => {}, (state: string) => { if (state === 'offline' || state === 'closed') ended = true; }).catch(() => { ended = true; });
        for (let attempt = 0; attempt < 100 && !ended; attempt++) await pause();
        expect(ended).assertTrue(); expect(stream.send('{}')).assertFalse();
      } finally { owner.close(); }
    });
    it('an_overfull_send_queue_closes_and_rejects_further_work', 0, async (): Promise<void> => {
      const transport = fixture(); let ended = false;
      try {
        await transport.connect(() => {}, (state: string) => { if (state === 'offline' || state === 'closed') ended = true; });
        const bytes = new ArrayBuffer(1024 * 1024); let refused = false;
        for (let index = 0; index < 10; index++) { if (!transport.sendBinary(bytes)) refused = true; }
        expect(refused).assertTrue(); for (let attempt = 0; attempt < 100 && !ended; attempt++) await pause();
        expect(ended).assertTrue(); expect(transport.send('{}')).assertFalse();
      } finally { transport.close(); }
    });
    it('a_rotated_certificate_cannot_receive_authorization_under_the_previous_pin', 0, async (): Promise<void> => {
      const transport = fixture(), before = await count('forbidden');
      try { await transport.request('/api/v1/test/rotate', 'POST', '{}'); } finally { transport.close(); }
      const stale = fixture(); let rejected = false;
      try { await stale.request('/api/v1/test/forbidden'); } catch (_) { rejected = true; } finally { stale.close(); }
      expect(rejected).assertTrue(); expect(await count('forbidden', fixtureArgument('fixtureRotatedPin'))).assertEqual(before);
    });
  });
}
