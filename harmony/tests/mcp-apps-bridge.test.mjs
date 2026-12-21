import test from 'node:test';
import assert from 'node:assert/strict';

import { resolveHTMLCardThemeTokens } from '../entry/src/main/ets/core/AssistantHTMLCard.ts';
import { McpAppsHostBridge } from '../entry/src/main/ets/core/McpAppsBridge.ts';

function makeBridge(nonce = 'nonce-mcp-reg', throttleMs = 75) {
  return new McpAppsHostBridge(nonce, {
    dark: false,
    theme: resolveHTMLCardThemeTokens(false),
    locale: 'en-US',
    containerWidth: 360,
    displayMode: 'inline',
    availableDisplayModes: ['inline', 'fullscreen']
  }, throttleMs);
}

test('McpAppsHostBridge strips camelCase and separator-variant credentials from tool-input notifications', () => {
  const bridge = makeBridge();
  const payload = JSON.parse(JSON.stringify({
    query: 'status',
    accessToken: 'at-secret',
    refreshToken: 'rt-secret',
    idToken: 'id-secret',
    authToken: 'auth-secret',
    sessionToken: 'sess-secret',
    clientSecret: 'cs-secret',
    privateKey: 'pk-secret',
    secretKey: 'sk-secret',
    xApiKey: 'xak-secret',
    xPersonaToken: 'xpt-secret',
    xAuthToken: 'xat-secret',
    proxyAuthorization: 'Basic xyz',
    setCookie: 'sid=1',
    items: [{ accessToken: 'nested-secret', clientSecret: 'nested-cs', ok: true }]
  }));
  const note = bridge.buildToolInputNotification(payload);
  assert.deepEqual(note.params.arguments, {
    query: 'status',
    items: [{ ok: true }]
  });

  const partial = bridge.buildToolInputPartialNotification(payload, 1000);
  assert.ok(partial);
  assert.deepEqual(partial.params.arguments, {
    query: 'status',
    items: [{ ok: true }]
  });
});

test('McpAppsHostBridge trims ui/open-link URLs and rejects ASCII control characters and whitespace', () => {
  const nonce = 'nonce-mcp-link';
  const bridge = makeBridge(nonce);
  const post = (p) => bridge.handleGuestEnvelope(
    JSON.stringify({ instance: nonce, kind: 'rpc', payload: p }),
    true,
    (u) => u.startsWith('https://')
  );

  const badCrLf = post({ jsonrpc: '2.0', id: 10, method: 'ui/open-link', params: { url: 'https://example.com/a\r\nb' } });
  assert.equal(badCrLf.kind, 'none');
  assert.equal(badCrLf.response.error.code, -32602);

  const badSpace = post({ jsonrpc: '2.0', id: 11, method: 'ui/open-link', params: { url: 'https://example.com/a b' } });
  assert.equal(badSpace.kind, 'none');
  assert.equal(badSpace.response.error.code, -32602);

  const badNull = post({ jsonrpc: '2.0', id: 12, method: 'ui/open-link', params: { url: 'https://example.com/a\u0000b' } });
  assert.equal(badNull.kind, 'none');
  assert.equal(badNull.response.error.code, -32602);

  const trimmedOk = post({ jsonrpc: '2.0', id: 13, method: 'ui/open-link', params: { url: '  https://example.com/ok  ' } });
  assert.equal(trimmedOk.kind, 'request');
  assert.equal(trimmedOk.request.url, 'https://example.com/ok');
});

test('McpAppsHostBridge resets partial throttle after buildToolInputNotification so back-to-back calls emit immediately', () => {
  const bridge = makeBridge('nonce-mcp-throttle', 75);
  assert.ok(bridge.buildToolInputPartialNotification({ call: 1 }, 1000));
  assert.equal(bridge.buildToolInputPartialNotification({ call: 1, step: 2 }, 1020), undefined);

  bridge.buildToolInputNotification({ call: 1, done: true });
  const nextCallFirstPartial = bridge.buildToolInputPartialNotification({ call: 2 }, 1020);
  assert.ok(nextCallFirstPartial, 'first partial of a new tool call must not be throttled by previous completed call');
  assert.deepEqual(nextCallFirstPartial.params.arguments, { call: 2 });
});
