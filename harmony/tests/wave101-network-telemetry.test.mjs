import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import {
  exportSanitizedNetworkDiagnostics, HttpRequestBatcher, httpRequestSpan, isMeasuredRequest, LayoutProbeTracker,
  NetworkLinkTelemetryTracker, protocolParts, scrubTelemetryPayload, UNMEASURED_TELEMETRY_PATHS, urlTemplate
} from '../entry/src/main/ets/core/NetworkTelemetry.ts';

const input = { path: '/api/v1/machines/m-9/sessions/s-7/items', method: 'get', startMs: 1000, endMs: 2000, status: 200 };

test('templates keep only route-position literals, including under a reverse proxy', () => {
  const cases = [
    ['https://example.test/tenant/api/v1/machines/laptop/sessions/642/items?page=3#part', '/api/v1/machines/:id/sessions/:id/items'],
    ['https://[2001:db8::1]:8443/api/v1/tasks/00000000-0000-4000-8000-000000000001', '/api/v1/tasks/:id'],
    ['/api/v1/machines/12/files/private%2Fname.md', '/api/v1/machines/:id/files/:id'],
    ['/api/v1/extensions/mail/info', '/api/v1/extensions/:id/info'],
    ['/api/v1/sessions/home/status/items/mail/full', '/api/v1/sessions/:id/:id/items/:id/full'],
    ['/api/v1/machines/workspaces/sessions/mail/items', '/api/v1/machines/:id/sessions/:id/items'],
    ['/api/v1/agents/work/a-1/messages', '/api/v1/agents/:id/:id/messages'],
    ['/api/v1/agents/work/mail/messages', '/api/v1/agents/:id/:id/messages'],
    ['/api/v1/agents/tasks/sessions/status/mail', '/api/v1/agents/:id/:id/:id/:id'],
    ['/api/v1/machines/mail/sessions/status/items/done', '/api/v1/machines/:id/sessions/:id/items/:id'],
    ['/api/v1//sessions/mail/status', '/api/v1/sessions/:id/:id'],
    ['/api//v1/sessions/mail//status/items//done', '/api/v1/sessions/:id/:id/items/:id'],
    ['/api/v1/assistant/conversations/inbox/feed', '/api/v1/assistant/conversations/:id/feed'],
    ['/api/v1/assistant/conversations/work/feed/branches/done', '/api/v1/assistant/conversations/:id/:id/branches/:id'],
    ['/api/v1/agents/accounts/mail/messages/avatar', '/api/v1/agents/:id/:id/:id/:id'],
    ['/api/v1/inbox/mutes/done', '/api/v1/inbox/:id/:id'],
    ['/api/v1/assistant/unknown/mail/status', '/api/v1/assistant/:id/:id/:id'],
    ['/api/v1/unknown/mail/status', '/api/v1/:id/:id/:id'],
    ['/api/v1/mail/status/done', '/api/v1/mail/:id/:id'],
    ['/api/v1/inbox/done/done', '/api/v1/inbox/:id/done'],
    ...['todos', 'interactions', 'projects', 'recordings', 'inbox', 'files', 'tasks'].map(family =>
      [`/api/v1/${family}/mail/status`, `/api/v1/${family}/:id/:id`]),
    ['//example.test/api/v1', '/api/v1'], ['/api/v1/', '/api/v1'], ['/api/v10/123', '/:id/:id/:id'],
    ['https://example.test?secret=/api/v1/tasks', '/'], ['/sessions/alice/items#private', '/sessions/:id/items'],
    ['/mail/hooks', '/:id/:id'], ['/alice/hooks', '/:id/:id'],
    ['/api/v1/messages/%ZZ', '/api/v1/messages/:id']
  ];
  for (const [raw, expected] of cases) {
    assert.equal(urlTemplate(raw), expected);
    assert.equal(urlTemplate(expected), expected);
  }
});

test('self-reports are excluded before templating, not by query text', () => {
  assert.deepEqual(UNMEASURED_TELEMETRY_PATHS, ['/api/v1/telemetry/', '/api/v1/error-reports']);
  for (const path of ['/api/v1/telemetry/store', '/api//v1//telemetry/store', '/api/v1/error-reports?retry=2', '/api/v1/%74elemetry/events',
    'https://example.test/hub/api/v1/telemetry/envelope', '/tenant/api/v1/error-reports']) {
    assert.equal(isMeasuredRequest(path), false);
    assert.equal(httpRequestSpan({ ...input, path }), undefined);
  }
  assert.equal(isMeasuredRequest('/api/v1/tasks?next=/api/v1/telemetry/store'), true);
});

test('protocol and request data use the shared keys, epoch seconds and byte units', () => {
  for (const [alpn, version] of [['h2', '2'], ['H3', '3'], ['http/1.1', '1.1']]) {
    assert.deepEqual(protocolParts(alpn), { name: 'http', version });
  }
  assert.deepEqual(protocolParts('http/private.test'), { name: 'other' });
  const span = httpRequestSpan({ ...input, method: 'put', status: 502, alpn: 'h2', tries: 2, redirects: 1,
    requestBytes: 9, bodyBytes: 10, decodedBytes: 12, responseBytes: 120, reused: false, cellular: true,
    expensive: true, constrained: false, multipath: false, delivery: 'network',
    timings: { domainLookupStart: 1010, domainLookupEnd: 1020, connectStart: 1021, secureConnectionStart: 1025,
      connectionEnd: 1030, requestStart: 1040, responseStart: 1100 } });
  assert.equal(span.op, 'http.client');
  assert.equal(span.failed, true);
  assert.equal(span.name, 'PUT /api/v1/machines/:id/sessions/:id/items');
  assert.deepEqual(span.attributes, {
    'http.request.method': 'PUT', 'url.path': '/api/v1/machines/:id/sessions/:id/items',
    'http.response.status_code': 502, 'http.request.tries': 2, 'http.request.redirect_count': 1,
    'http.request.fetch_start': 1, 'http.request.domain_lookup_start': 1.01, 'http.request.domain_lookup_end': 1.02,
    'http.request.connect_start': 1.021, 'http.request.secure_connection_start': 1.025, 'http.request.connection_end': 1.03,
    'http.request.request_start': 1.04, 'http.request.response_start': 1.1, 'http.request.response_end': 2,
    'http.request.body.size': 9, 'http.response.body.size': 10, 'http.response.body.decoded_size': 12, 'http.response.size': 120,
    'network.protocol.name': 'http', 'network.protocol.version': '2', 'network.connection.reused': false,
    'network.connection.cellular': true, 'network.connection.expensive': true, 'network.connection.constrained': false,
    'network.connection.multipath': false, 'http.response_delivery_type': 'network'
  });
  assert.deepEqual(scrubTelemetryPayload(span), span);
  assert.equal(httpRequestSpan({ ...input, endMs: 0 }), undefined);
  const failed = httpRequestSpan({ ...input, errorCode: -1001, status: 0 });
  assert.equal(failed.attributes['http.error_code'], -1001);
  assert.equal(failed.failed, true);
});

test('diagnostics are rebuilt from allowed keys and values, not a blacklist', () => {
  const sensitive = { user: { name: 'fixture-person' }, server_name: 'private.test', locale: 'en-GB',
    timezone: 'Etc/UTC', calendar: 'gregorian', is_24_hour_format: true, headers: { Authorization: 'Bearer private' },
    ip: '192.0.2.8', path: '/data/storage/private', bundle_id: 'org.example.fixture' };
  const payload = { ...sensitive, contexts: { culture: sensitive }, request: { ...sensitive,
    url: 'https://private.test/api/v1/files/private?token=private#hidden' },
    transactions: [{ ...sensitive, name: 'Bearer private', tags: { 'net.state': 'online', 'net.interface': 'private' },
      spans: [{ op: 'http.client', name: 'GET https://private.test/', attributes: { ...sensitive,
        'http.request.method': 'GET', 'url.path': '/api/v1/tasks/123?key=private', 'http.error_code': 'private',
        'network.protocol.name': 'private', 'network.connection.reused': 'private', 'http.response.size': Infinity } }] }] };
  const safe = exportSanitizedNetworkDiagnostics(payload);
  assert.deepEqual(safe, { contexts: {}, request: { url: '/api/v1/files/:id' }, transactions: [
    { tags: { 'net.state': 'online' }, spans: [{ op: 'http.client', name: 'GET /api/v1/tasks/:id',
      attributes: { 'http.request.method': 'GET', 'url.path': '/api/v1/tasks/:id' } }] }
  ] });
  assert.deepEqual(JSON.parse(JSON.stringify(safe)), safe);
  assert.deepEqual(scrubTelemetryPayload(safe), safe);
  assert.equal(payload.contexts.culture, sensitive);
});

test('batch deadline is measured from the first request; count, background and disposal cancel timers', (t) => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  const batches = [];
  const batcher = new HttpRequestBatcher(batch => batches.push(batch));
  t.after(() => batcher.dispose());
  const span = httpRequestSpan(input);
  batcher.add(span);
  t.mock.timers.tick(19999);
  batcher.add(httpRequestSpan({ ...input, startMs: 500, endMs: 1200 }));
  assert.equal(batches.length, 0);
  t.mock.timers.tick(1);
  assert.deepEqual(batches[0], { name: 'http.requests', op: 'http.batch', reason: 'timer', startMs: 500, endMs: 2000,
    requests: 2, spans: [span, httpRequestSpan({ ...input, startMs: 500, endMs: 1200 })] });
  for (let i = 0; i < 39; i++) batcher.add(span);
  assert.equal(batches.length, 1);
  batcher.add(span);
  assert.equal(batches[1].spans.length, 40);
  batcher.add(span);
  batcher.flush('background');
  batcher.flush('background');
  assert.equal(batches[2].reason, 'background');
  batcher.add(span);
  batcher.dispose();
  batcher.add(span);
  t.mock.timers.tick(40000);
  assert.equal(batches.length, 3);
  assert.equal(batcher.pendingCount, 0);
});

test('a failing sink has a hard backlog cap and retries the newest 200 in order', (t) => {
  let blocked = true;
  const batches = [];
  const batcher = new HttpRequestBatcher(batch => {
    if (blocked) throw Error('unavailable');
    batches.push(batch);
  });
  t.after(() => batcher.dispose());
  for (let i = 0; i < 207; i++) batcher.add(httpRequestSpan({ ...input, startMs: i }));
  assert.equal(batcher.droppedCount, 7);
  assert.equal(batcher.pendingCount, 200);
  blocked = false;
  batcher.flush('background');
  assert.equal(batches.length, 5);
  assert.equal(batches[0].spans[0].startMs, 7);
  assert.equal(batches.at(-1).spans.at(-1).startMs, 206);
});

const wifi = { online: true, bearer: 'wifi', expensive: false, constrained: false };
const lost = { ...wifi, online: false };
test('link changes are deduplicated and bounded; socket drops intersect offline intervals', () => {
  const transactions = [];
  const tracker = new NetworkLinkTelemetryTracker(tx => transactions.push(tx));
  tracker.pathChanged(wifi, 0);
  tracker.pathChanged(wifi, 2);
  tracker.pathChanged(lost, 10);
  tracker.socket(1, 'drop', false, 15);
  tracker.socket(1, 'attempt', false, 20);
  tracker.socket(1, 'drop', false, 21);
  tracker.pathChanged(wifi, 30);
  tracker.pathChanged(lost, 35);
  tracker.socket(1, 'attempt', false, 40);
  tracker.socket(1, 'hello', false, 45);
  tracker.socket(1, 'ready', false, 46);
  assert.equal(tracker.breadcrumbs.length, 4);
  assert.deepEqual(tracker.breadcrumbs[1], { category: 'persona.network', atMs: 10, attributes: {
    'net.state': 'offline', 'net.interface': 'none', 'net.expensive': false, 'net.constrained': false } });
  assert.deepEqual(transactions, [
    { name: 'net.offline', op: 'network.offline', startMs: 10, endMs: 30, attributes: { down_ms: 20 } },
    { name: 'ws.drop', op: 'network.reconnect', startMs: 15, endMs: 45,
      attributes: { down_ms: 30, offline_ms: 25, attempts: 2, cause: 'offline' } }
  ]);
  tracker.socket(1, 'drop', true, 50);
  tracker.pathChanged(wifi, 60);
  tracker.socket(1, 'ready', false, 70);
  assert.equal(transactions.at(-1).attributes.cause, 'restart');
  tracker.socket(1, 'drop', false, 80);
  tracker.socket(1, 'ready', false, 90);
  assert.equal(transactions.at(-1).attributes.cause, 'other');
  tracker.socket(1, 'drop', false, 91);
  tracker.socket(1, 'closed', false, 92);
  tracker.socket(1, 'ready', false, 93);
  assert.equal(transactions.length, 5);
  for (let i = 0; i < 50; i++) tracker.pathChanged({ ...wifi, constrained: i % 2 === 0 }, 100 + i);
  assert.equal(tracker.breadcrumbs.length, 20);
  tracker.pathChanged(lost, 150);
  tracker.onBackground();
  tracker.pathChanged(wifi, 3600150);
  assert.equal(transactions.length, 5);
});

test('simultaneous drops share only path downtime and abandoned scopes are bounded', () => {
  const completed = [];
  const tracker = new NetworkLinkTelemetryTracker(tx => completed.push(tx));
  for (let key = 1; key <= 17; key++) tracker.socket(key, 'drop', false, key);
  tracker.pathChanged(lost, 20);
  tracker.socket(2, 'attempt', false, 21);
  tracker.pathChanged(wifi, 30);
  for (let key = 1; key <= 17; key++) tracker.socket(key, 'hello', false, 40);
  const drops = completed.filter(tx => tx.name === 'ws.drop');
  assert.equal(drops.length, 16);
  assert.equal(drops[0].startMs, 2);
  assert.ok(drops.every(tx => tx.attributes.offline_ms === 10));
  assert.deepEqual(drops.map(tx => tx.attributes.attempts), [1, ...Array(15).fill(0)]);
});

const layout = { visible: true, busy: false, layout_us: 12.9, style_us: -8, composer_us: Infinity,
  active_nodes: 1e15, inbox: 1, since_route_s: NaN, age_s: 72.1, text: 'private' };
test('layout samples require a visible idle minute and emit only bounded integers', () => {
  const tracker = new LayoutProbeTracker(0);
  assert.equal(tracker.record(layout, 59999), undefined);
  assert.equal(tracker.record({ ...layout, visible: false }, 60000), undefined);
  assert.equal(tracker.record({ ...layout, busy: true }, 60001), undefined);
  const sample = tracker.record(layout, 60002);
  assert.deepEqual(sample, { op: 'probe', name: 'layout', atMs: 60002, attributes: {
    layout_us: 13, style_us: 0, composer_us: 0, active_nodes: 1000000, inbox: 1, since_route_s: 0, age_s: 72
  } });
  assert.ok(Object.values(sample.attributes).every(Number.isSafeInteger));
  assert.equal(tracker.record(layout, 120001), undefined);
  assert.equal(tracker.record({ ...layout, inbox: 9 }, 120002).attributes.inbox, 0);
});

// Execute the actual ArkTS transport and bridge. Only system kits and native video are substituted.
const rcp = { Request: class {} };
globalThis.wave101Rcp = rcp;
const kits = new Map([
  ['@kit.RemoteCommunicationKit', 'export const rcp = globalThis.wave101Rcp;'],
  ['@kit.ArkTS', `export const url = { URL: { parseURL: (s, base) => new URL(s, base) } };
    export const util = { TextEncoder: class { encodeInto(s) { return new TextEncoder().encode(s); } },
      TextDecoder: { create: () => ({ decodeToString: b => new TextDecoder().decode(b) }) } };`],
  ['@kit.AbilityKit', 'export const bundleManager = {};'], ['@kit.BasicServicesKit', 'export const deviceInfo = {}, systemDateTime = {};'],
  ['@kit.LocalizationKit', 'export const i18n = { getSystemLanguage: () => "en" };'],
  ['@kit.NetworkKit', 'export const connection = {}, socket = {};'],
  ['@kit.NetworkBoostKit', 'export const netHandover = {}, netQuality = {};'],
  ['@kit.DeviceCertificateKit', 'export const cert = {};'], ['@kit.CryptoArchitectureKit', 'export const cryptoFramework = {};'],
  ['@kit.PerformanceAnalysisKit', 'export const hilog = { error() {} };'],
  ['./NativeScreenVideo', 'export const NativeScreenVideo = {};']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'wave101:' + specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const suffix = specifier.startsWith('../core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + suffix, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave101:')) return { format: 'module', source: kits.get(url.slice(8)), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@(ObservedV2|Trace)\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});
const { HubTransport, EndpointConfig } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { Pairing } = await import('../entry/src/main/ets/platform/Pairing.ets');
const { NativeNetResilience } = await import('../entry/src/main/ets/platform/NativeNetResilience.ets');
const { harmonyNetworkTelemetry: bridge, rcpTimings } = await import('../entry/src/main/ets/platform/HarmonyNetworkTelemetry.ets');

function transport(t, path, hub = 'fixture') {
  const client = new HubTransport(new EndpointConfig('https://private.test/', hub, 'private-token', ''), path);
  client.clientMetadata = () => ({ platform: 'harmony', version: '1', build: '1', os: {} });
  client.connectSecure = async () => {};
  client.send = () => true;
  t.after(() => {
    bridge.dispose();
    bridge.onForeground();
    HubTransport.setSocketLifecycleObserver();
    HubTransport.setRequestTelemetryObserver();
    client.close();
  });
  return client;
}

test('request observers see only templated completion metrics and cannot affect success or failure', async (t) => {
  const client = transport(t);
  const seen = [], tracing = [];
  let fail = false;
  rcp.createSession = () => ({ close() {}, async fetch(request) {
    tracing.push(request.configuration.tracing?.collectTimeInfo);
    if (fail) throw Object.assign(Error('private-message'), { code: 2300028 });
    request.destination(new TextEncoder().encode('ok').buffer);
    return { statusCode: 200, headers: { 'content-length': '2', cookie: 'private-cookie' },
      get timeInfo() { throw Error('unavailable'); } };
  } });
  await client.request('/api/v1/tasks');
  HubTransport.setRequestTelemetryObserver(metrics => { seen.push(metrics); throw Error('broken observer'); });
  await client.request('/api/v1/telemetry/envelope', 'POST');
  await client.request('/api/v1/error-reports', 'POST');
  assert.equal(await client.request('/api/v1/tasks/private-id?key=private', 'PUT', '✓'), 'ok');
  fail = true;
  await assert.rejects(client.request('/api/v1/tasks'), e => e.code === 'transport_failed_2300028');
  assert.equal(seen.length, 2);
  assert.deepEqual(tracing, [undefined, undefined, undefined, true, true]);
  assert.equal(seen[0].requestBytes, 3);
  assert.equal(seen[0].bodyBytes, 2);
  assert.equal(seen[0].status, 200);
  assert.equal(seen[0].path, '/api/v1/tasks/:id');
  assert.equal(seen[1].errorCode, 2300028);
  assert.equal(seen[1].errorKind, 'transport');
  assert.equal(seen[1].status, 0);
  assert.doesNotMatch(JSON.stringify(seen), /private|Bearer|cookie/);
});

test('an invalidated assistant 304 retries once without double-counting the request', async (t) => {
  const client = transport(t), seen = [];
  let fetches = 0;
  rcp.createSession = () => ({ close() {}, async fetch(request) {
    if (++fetches === 2) {
      client.assistantEtagCache.clear();
      return { statusCode: 304, headers: {} };
    }
    request.destination(new TextEncoder().encode('ok').buffer);
    return { statusCode: 200, headers: { etag: '"example"' } };
  } });
  await client.request('/api/v1/assistant');
  HubTransport.setRequestTelemetryObserver(metrics => seen.push(metrics));
  assert.equal(await client.request('/api/v1/assistant'), 'ok');
  assert.equal(fetches, 3);
  assert.equal(seen.length, 1);
  assert.equal(seen[0].tries, 2);
  assert.equal(seen[0].redirects, 0);
  assert.equal(seen[0].status, 200);
});

test('in-flight responses cannot repopulate a disposed collector or overwrite a newer observer', async (t) => {
  const client = transport(t), replacement = [];
  const deferred = Promise.withResolvers();
  rcp.createSession = () => ({ close() {}, fetch: () => deferred.promise });
  bridge.attachTransportObservers();
  const pending = client.request('/api/v1/tasks');
  HubTransport.setRequestTelemetryObserver(metrics => replacement.push(metrics));
  bridge.dispose();
  deferred.resolve({ statusCode: 200, headers: {} });
  await pending;
  assert.equal(bridge.exportDiagnostics().pendingCount, 0);
  assert.equal(replacement.length, 0);
  await client.request('/api/v1/tasks');
  assert.equal(replacement.length, 1);
});

test('HTTP application rejections stay distinct from server and transport failures', async (t) => {
  const client = transport(t), metrics = [];
  HubTransport.setRequestTelemetryObserver(value => metrics.push(value));
  for (const status of [401, 403, 404, 409, 429, 500, 502, 0]) {
    rcp.createSession = () => ({ close() {}, async fetch() {
      if (!status) throw Object.assign(Error('timeout'), { code: 2300028 });
      return { statusCode: status, headers: {} };
    } });
    await assert.rejects(client.request('/api/v1/tasks'), error => error.status === status);
    const result = metrics.pop();
    assert.equal(result.status, status);
    assert.equal(result.errorKind, status ? undefined : 'transport');
    assert.equal(httpRequestSpan(result).failed, !status || status >= 500);
  }
});

test('partial cumulative timings start at the last measured phase', () => {
  for (const dnsTime of [undefined, 0]) {
    const cached = rcpTimings(1000, { dnsTime, tcpTime: 3, tlsTime: 6 });
    assert.equal(cached.domainLookupStart, undefined);
    assert.equal(cached.connectStart, 1000);
    assert.equal(cached.secureConnectionStart, 1003);
  }
  const quic = rcpTimings(1000, { tlsTime: 6 });
  assert.equal(quic.connectStart, undefined);
  assert.equal(quic.secureConnectionStart, 1000);
  assert.equal(quic.connectionEnd, 1006);
  assert.equal(rcpTimings(1000, { dnsTime: 2, tlsTime: 6 }).secureConnectionStart, 1002);
});

test('resilience start automatically collects local HTTP and link diagnostics until stop', async (t) => {
  const source = new NativeNetResilience(), client = transport(t);
  source.setCoalesceMs(0);
  t.after(() => source.stop());
  rcp.createSession = () => ({ close() {}, async fetch() { return { statusCode: 200, headers: {} }; } });
  source.start(false);
  source.handleCapabilitiesChange('wifi', false);
  await client.request('/api/v1/tasks');
  assert.equal(bridge.exportDiagnostics().pendingCount, 0);
  assert.equal(bridge.exportDiagnostics().breadcrumbs.length, 0);
  source.stop();
  source.start();
  source.start();
  source.handleNetLost();
  source.handleCapabilitiesChange('cellular', true);
  await client.request('/api/v1/tasks');
  assert.equal(bridge.exportDiagnostics().pendingCount, 1);
  bridge.onBackground();
  const snapshot = bridge.exportDiagnostics();
  assert.deepEqual(snapshot.transactions.map(tx => tx.name), ['net.offline', 'http.requests']);
  assert.equal(snapshot.breadcrumbs.length, 3);
  const attributes = snapshot.transactions[1].spans[0].attributes;
  assert.equal(attributes['network.connection.cellular'], true);
  assert.equal('network.connection.constrained' in attributes, false);
  assert.ok(snapshot.breadcrumbs.every(b => !('net.constrained' in b.attributes)));
  assert.doesNotMatch(JSON.stringify(snapshot), /constrained/);
  source.stop();
  source.handleNetLost();
  await client.request('/api/v1/tasks');
  assert.deepEqual(bridge.exportDiagnostics(), { pendingCount: 0, droppedCount: 0, transactions: [], breadcrumbs: [], probes: [] });
});

test('Ability background flushes only pending requests; foreground resumes batching and layout probes', async (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  const client = transport(t), source = new NativeNetResilience(), deferred = Promise.withResolvers();
  t.after(() => source.stop());
  source.setCoalesceMs(0);
  source.start();
  source.handleCapabilitiesChange('wifi', false);
  rcp.createSession = () => ({ close() {}, async fetch() { return { statusCode: 200, headers: {} }; } });
  await client.request('/api/v1/tasks');
  assert.equal(bridge.exportDiagnostics().pendingCount, 1);
  rcp.createSession = () => ({ close() {}, fetch: () => deferred.promise });
  const pending = client.request('/api/v1/tasks');
  bridge.onBackground();
  const schedule = t.mock.method(globalThis, 'setTimeout');
  deferred.resolve({ statusCode: 200, headers: {} });
  await pending;
  assert.ok(!schedule.mock.calls.some(call => call.arguments[1] === 20000));
  source.handleCapabilitiesChange('cellular', false, true);
  t.mock.timers.tick(60000);
  bridge.recordLayoutProbe(layout);
  const snapshot = bridge.exportDiagnostics();
  assert.equal(snapshot.probes.length, 0);
  assert.equal(snapshot.breadcrumbs.length, 1);
  assert.deepEqual(snapshot.transactions.map(tx => [tx.reason, tx.requests]), [['background', 1]]);
  bridge.onForeground();
  bridge.recordLayoutProbe(layout);
  assert.equal(bridge.exportDiagnostics().probes.length, 1);
  await client.request('/api/v1/tasks');
  assert.equal(bridge.exportDiagnostics().pendingCount, 1);
  t.mock.timers.tick(20000);
  const { transactions } = bridge.exportDiagnostics();
  assert.deepEqual(transactions.map(tx => tx.reason), ['background', 'timer']);
  const attributes = transactions[1].spans[0].attributes;
  assert.equal(attributes['network.connection.cellular'], true);
  assert.equal(attributes['network.connection.expensive'], false);
  assert.equal(attributes['network.connection.constrained'], true);
});

test('queued path loss and socket drops cannot count suspension as recovery time', (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  const source = new NativeNetResilience();
  t.after(() => { source.stop(); bridge.onForeground(); });
  source.start();
  source.handleCapabilitiesChange('wifi', false);
  t.mock.timers.tick(150);
  source.handleNetLost(); // The coalesced notification fires after suspension.
  bridge.onBackground();
  const socket = HubTransport.socketObserver;
  socket('drop', false, 7);
  socket('attempt', false, 7);
  t.mock.timers.tick(300000);
  assert.equal(bridge.exportDiagnostics().breadcrumbs.length, 1);
  bridge.onForeground();
  socket('hello', false, 7);
  assert.deepEqual(bridge.exportDiagnostics().transactions, []);
  const resumed = Date.now();
  source.handleCapabilitiesChange('wifi', true);
  t.mock.timers.tick(150);
  assert.deepEqual(bridge.exportDiagnostics().transactions, [
    { name: 'net.offline', op: 'network.offline', startMs: resumed, endMs: resumed + 150, attributes: { down_ms: 150 } }
  ]);
});

test('a visible idle probe and retained observers cannot repopulate diagnostics after stop or restart', (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  const source = new NativeNetResilience();
  t.after(() => source.stop());
  source.start();
  const request = HubTransport.requestObserver, socket = HubTransport.socketObserver;
  let queuedProbe;
  bridge.scheduleLayoutProbe((deliver) => { queuedProbe = deliver; });
  assert.equal(typeof queuedProbe, 'function');
  source.stop();
  bridge.onForeground();
  t.mock.timers.tick(60000);
  queuedProbe(layout);
  request({ ...input, fetchMs: input.startMs });
  socket('drop', false, 7);
  socket('hello', false, 7);
  assert.deepEqual(bridge.exportDiagnostics(), { pendingCount: 0, droppedCount: 0, transactions: [], breadcrumbs: [], probes: [] });

  // Restart into a new foreground collection: queued probe and stale observers from prior epoch stay ignored.
  source.start();
  bridge.onForeground();
  const baselineBreadcrumbs = bridge.exportDiagnostics().breadcrumbs.length;
  t.mock.timers.tick(60000);
  queuedProbe(layout);
  request({ ...input, fetchMs: input.startMs });
  socket('drop', false, 7);
  socket('hello', false, 7);
  const afterStale = bridge.exportDiagnostics();
  assert.equal(afterStale.pendingCount, 0);
  assert.equal(afterStale.droppedCount, 0);
  assert.deepEqual(afterStale.transactions, []);
  assert.deepEqual(afterStale.probes, []);
  assert.equal(afterStale.breadcrumbs.length, baselineBreadcrumbs);

  // Fresh scheduled probe and fresh observers for the current epoch still record cleanly.
  let freshProbe;
  bridge.scheduleLayoutProbe((deliver) => { freshProbe = deliver; });
  const freshRequest = HubTransport.requestObserver, freshSocket = HubTransport.socketObserver;
  freshProbe(layout);
  freshRequest({ ...input, fetchMs: input.startMs });
  freshSocket('drop', false, 8);
  freshSocket('hello', false, 8);
  const after = bridge.exportDiagnostics();
  assert.equal(after.pendingCount, 1);
  assert.equal(after.probes.length, 1);
  assert.equal(after.transactions.length, 1);
  assert.equal(after.transactions[0].name, 'ws.drop');
});

test('replacing the resilience source fences stale source A callbacks while preserving active transport observers', (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  const sourceA = new NativeNetResilience(), sourceB = new NativeNetResilience();
  t.after(() => { sourceB.stop(); sourceA.stop(); });
  sourceA.start();
  const staleListenerA = Array.from(sourceA.listeners)[0];
  bridge.attachNetResilience(sourceB);
  const baselineBreadcrumbs = bridge.exportDiagnostics().breadcrumbs.length;
  // Delivering a stale callback captured from source A must not mutate link state.
  sourceA.handleNetLost();
  staleListenerA?.({ kind: 'lost', online: false, bearer: 'none', previousBearer: 'wifi', shouldReconnect: false, shouldProbeDirect: false, pathTypeChanged: true, scene: 'normal', preferredPath: 'auto' });
  t.mock.timers.tick(200);
  assert.equal(bridge.exportDiagnostics().breadcrumbs.length, baselineBreadcrumbs);
  // Active transport observers installed before the A -> B replacement must continue recording.
  HubTransport.requestObserver({ ...input, fetchMs: input.startMs });
  HubTransport.socketObserver('drop', false, 9);
  HubTransport.socketObserver('hello', false, 9);
  const after = bridge.exportDiagnostics();
  assert.equal(after.pendingCount, 1);
  assert.equal(after.transactions.length, 1);
  assert.equal(after.transactions[0].name, 'ws.drop');
});

function connectEvents(client, connectionKey) {
  return client.connect(() => {}, undefined, undefined, connectionKey);
}

test('only a service restart code or explicit announcement marks a socket restart', async (t) => {
  const child = transport(t, '/api/v1/ws?stream=private'), events = [];
  HubTransport.setSocketLifecycleObserver((...args) => { events.push(args); throw Error('observer'); });
  await connectEvents(child, 12);
  child.failSocket(Error('private'));
  for (const [code, announced, restart] of [[1001, false, false], [1012, false, true], [1001, true, true]]) {
    const client = transport(t);
    await connectEvents(client, 13);
    assert.equal(client.hello([]), true);
    if (announced) {
      const frame = new TextEncoder().encode('{"type":"hub_restarting"}');
      client.rx.append(Uint8Array.of(0x81, frame.length, ...frame), 512);
      client.processFrames();
    }
    client.enqueueFrame = async () => {};
    client.processControl(8, Uint8Array.of(code >> 8, code & 255));
    await new Promise(resolve => setImmediate(resolve));
    client.failSocket(Error('duplicate'));
    assert.deepEqual(events.splice(0), [['attempt', false, 13], ['ready', false, 13], ['hello', false, 13], ['drop', restart, 13]]);
  }
});

test('a late close handshake cannot erase the replacement socket drop', async (t) => {
  const old = transport(t), current = transport(t), retry = transport(t);
  bridge.attachTransportObservers();
  await connectEvents(old, 31);
  old.hello([]);
  const write = Promise.withResolvers();
  old.upgraded = true;
  old.enqueueFrame = () => write.promise;
  old.close();
  await connectEvents(current, 31);
  current.hello([]);
  current.failSocket(Error('offline'));
  write.resolve();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(old.closed, true);
  await connectEvents(retry, 31);
  retry.hello([]);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => tx.attributes.attempts), [1]);
});

test('an authenticated pairing probe and another Hub cannot count or finish the first Hub recovery', async (t) => {
  const first = transport(t), other = transport(t, undefined, 'second'), retry = transport(t);
  bridge.attachTransportObservers();
  await connectEvents(first, 21);
  first.hello([]);
  first.failSocket(Error('offline'));
  const events = t.mock.method(HubTransport, 'socketObserver');
  t.mock.method(HubTransport.prototype, 'connectSecure', async function (path) {
    assert.match(path, /^\/api\/v1\/ws\?/);
    setImmediate(() => this.messageCallback('{"type":"hello","hub_id":"fixture","hub_name":"paired"}'));
  });
  assert.equal(await Pairing.verifyAuthenticatedHello('https://private.test/', 'fixture', 'fixture-token', ''), 'paired');
  assert.equal(events.mock.callCount(), 0);
  await connectEvents(other, 22);
  other.hello([]);
  other.close();
  await connectEvents(retry, 21);
  assert.deepEqual(bridge.exportDiagnostics().transactions, []);
  retry.hello([]);
  const { transactions } = bridge.exportDiagnostics();
  assert.equal(transactions.length, 1);
  assert.equal(transactions[0].name, 'ws.drop');
  assert.equal(transactions[0].attributes.attempts, 1);
  assert.doesNotMatch(JSON.stringify(transactions), /connectionKey|private|fixture|second/);
});

test('bridge maps API 26 cumulative times, coalesced link changes, reconnect, probes and background flush', async (t) => {
  t.mock.timers.enable({ apis: ['Date', 'setTimeout'], now: Date.now() });
  bridge.dispose();
  const client = transport(t), source = new NativeNetResilience();
  const timings = { nameLookupTimeMs: 1, connectTimeMs: 2, tlsHandshakeTimeMs: 4, preTransferTimeMs: 5,
    startTransferTimeMs: 6, totalTimeMs: 10 };
  assert.deepEqual(rcpTimings(1000, timings), rcpTimings(1000, { dnsTime: 1, tcpTime: 2, tlsTime: 4,
    firstSendTime: 5, firstRecvTime: 6, totalTime: 10 }));
  rcp.createSession = () => ({ close() {}, async fetch() {
    t.mock.timers.tick(10);
    return { statusCode: 200, headers: {}, timeInfo: timings, httpVersion: '3' };
  } });
  bridge.attachTransportObservers();
  bridge.attachTransportObservers();
  bridge.attachNetResilience(source);
  bridge.attachNetResilience(source);
  source.handleNetAvailable();
  source.handleCapabilitiesChange('cellular', true);
  t.mock.timers.tick(150);
  await connectEvents(client, 1);
  assert.equal(client.hello([]), true);
  client.closeCode = 1001;
  client.failSocket(Error('private'));
  source.handleNetLost();
  t.mock.timers.tick(200);
  source.handleCapabilitiesChange('wifi', false);
  t.mock.timers.tick(150);
  const next = transport(t);
  await connectEvents(next, 1);
  assert.deepEqual(bridge.exportDiagnostics().transactions.map(tx => tx.name), ['net.offline']);
  next.hello([]);
  const start = Date.now();
  await next.request('/api/v1/tasks/private?secret=private');
  assert.equal(bridge.exportDiagnostics().pendingCount, 1);
  bridge.onBackground();
  bridge.onForeground();
  t.mock.timers.tick(60000);
  bridge.recordLayoutProbe(layout);
  const snapshot = bridge.exportDiagnostics();
  assert.deepEqual(snapshot.transactions.map(tx => tx.name), ['net.offline', 'ws.drop', 'http.requests']);
  assert.equal(snapshot.transactions[1].attributes.cause, 'offline');
  assert.equal(snapshot.transactions[1].attributes.attempts, 1);
  assert.equal(snapshot.breadcrumbs.length, 3);
  assert.equal(snapshot.probes.length, 1);
  const batch = snapshot.transactions[2];
  assert.equal(batch.reason, 'background');
  const attributes = batch.spans[0].attributes;
  assert.equal(attributes['network.protocol.version'], '3');
  assert.equal(attributes['http.request.domain_lookup_end'], (start + 1) / 1000);
  assert.equal(attributes['http.request.secure_connection_start'], (start + 2) / 1000);
  assert.equal(attributes['http.request.connection_end'], (start + 4) / 1000);
  assert.equal(attributes['network.connection.cellular'], false);
  assert.doesNotMatch(JSON.stringify(snapshot), /private|secret|locale/);
  bridge.dispose();
  source.handleNetLost();
  t.mock.timers.tick(150);
  await next.request('/api/v1/tasks');
  assert.deepEqual(bridge.exportDiagnostics(), { pendingCount: 0, droppedCount: 0, transactions: [], breadcrumbs: [], probes: [] });
});
