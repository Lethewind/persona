import test from 'node:test';
import assert from 'node:assert/strict';

import {
  WIDGET_SNAPSHOT_VERSION,
  WIDGET_TOP_TITLE_MAX_LEN,
  buildWidgetSnapshot,
  defaultWidgetSnapshot,
  formatCompactTokens,
  parseWidgetSnapshot,
  serializeWidgetSnapshot,
  toFormBindingObject
} from '../entry/src/main/ets/core/WidgetSnapshot.ts';

import {
  CONTINUATION_MAX_DRAFT_PREVIEW_LEN,
  CONTINUATION_MAX_ID_LEN,
  CONTINUATION_MAX_PROFILE_SCOPE_LEN,
  CONTINUATION_STATE_VERSION,
  decodeContinuationState,
  encodeContinuationState
} from '../entry/src/main/ets/core/ContinuationState.ts';

import {
  MAX_DROP_TEXT_CHARS,
  MAX_DROP_URIS,
  isSafeCodeFilePath,
  isSafeDropUri,
  mergeDroppedTextIntoDraft,
  sanitizeDropRecords,
  sanitizeDropText
} from '../entry/src/main/ets/core/DragDropPayload.ts';

import {
  buildHealthKitDailySummary,
  healthKitStatusStringKey,
  toHealthKitProteinPayload,
  toHealthKitWaterPayload,
  toHealthKitWorkoutPayload
} from '../entry/src/main/ets/core/HealthKitBridge.ts';

test('WidgetSnapshot clamps counts, truncates topTitle, strips secrets, and recovers on malformed JSON', () => {
  const def = defaultWidgetSnapshot();
  assert.equal(def.version, WIDGET_SNAPSHOT_VERSION);
  assert.equal(def.needsYouCount, 0);
  assert.equal(def.workingCount, 0);
  assert.equal(def.unreadCount, 0);
  assert.equal(def.topTitle, '');
  assert.equal(def.todayTokens, '0');
  assert.equal(def.openTodos, 0);
  assert.equal(def.demoMode, false);

  assert.equal(formatCompactTokens(0), '0');
  assert.equal(formatCompactTokens(850), '850');
  assert.equal(formatCompactTokens(12400), '12.4K');
  assert.equal(formatCompactTokens(1500000), '1.5M');

  const longTitle = 'Release check ' + 'x'.repeat(200);
  const built = buildWidgetSnapshot({
    needsYouCount: -4,
    workingCount: 3.9,
    unreadCount: 2,
    topTitle: longTitle,
    todayTokens: 12400,
    openTodos: 5,
    updatedAt: 1700000000000,
    demoMode: true,
    token: 'secret-token-value',
    password: 'hub-password',
    sshKey: '-----BEGIN OPENSSH PRIVATE KEY-----',
    cookie: 'session=abc',
    messageBody: 'private message body'
  });

  assert.equal(built.needsYouCount, 0);
  assert.equal(built.workingCount, 3);
  assert.equal(built.unreadCount, 2);
  assert.ok(built.topTitle.length <= WIDGET_TOP_TITLE_MAX_LEN);
  assert.ok(built.topTitle.endsWith('…'));
  assert.equal(built.todayTokens, '12.4K');
  assert.equal(built.openTodos, 5);
  assert.equal(built.demoMode, true);
  assert.equal('token' in built, false);
  assert.equal('password' in built, false);
  assert.equal('sshKey' in built, false);
  assert.equal('cookie' in built, false);
  assert.equal('messageBody' in built, false);

  const secretTitle = buildWidgetSnapshot({ topTitle: 'Authorization: Bearer supersecret_1234567890' });
  assert.equal(secretTitle.topTitle, '');

  const serialized = serializeWidgetSnapshot(built);
  assert.equal(serialized.includes('secret-token-value'), false);
  assert.equal(serialized.includes('hub-password'), false);
  assert.deepEqual(parseWidgetSnapshot(serialized), built);

  assert.deepEqual(parseWidgetSnapshot('not-json{'), def);
  assert.deepEqual(parseWidgetSnapshot('[1,2,3]'), def);
  assert.deepEqual(parseWidgetSnapshot(''), def);

  const binding = toFormBindingObject(built, '4*4');
  assert.equal(binding['dimension'], '4*4');
  assert.equal(binding['todayTokens'], '12.4K');
  assert.equal(binding['openTodos'], 5);
  assert.equal(toFormBindingObject(built, 'invalid')['dimension'], '2*4');
});

test('ContinuationState whitelists navigation fields, strips all secrets, and enforces strict fail-closed identities', () => {
  const encoded = encodeContinuationState({
    section: 5,
    routeKind: 'session',
    machineId: 'mac-studio-1',
    sessionId: 'sess-alpha-1',
    draftPreview: 'hello\r\n' + 'a'.repeat(2500),
    workbenchTab: 9,
    demoMode: true,
    profileScope: 'hub-ignored-in-demo',
    token: 'top-secret-token',
    password: 'pw',
    secret: 'secret-value-xyz',
    key: 'priv-key',
    credential: 'cred',
    cookie: 'sid=1',
    auth: 'Bearer abc',
    hubUrl: 'https://user:pass@hub.example.com'
  });

  assert.ok(encoded.length > 0);
  for (const forbidden of ['top-secret-token', 'pw', 'secret-value-xyz', 'priv-key', 'cred', 'sid=1', 'Bearer abc', 'hub.example.com', 'hubUrl', 'password', 'credential']) {
    assert.equal(encoded.includes(forbidden), false, `encoded must not contain ${forbidden}`);
  }

  const decoded = decodeContinuationState(encoded);
  assert.ok(decoded);
  assert.equal(decoded.version, CONTINUATION_STATE_VERSION);
  assert.equal(decoded.section, 5);
  assert.equal(decoded.routeKind, 'session');
  assert.equal(decoded.machineId, 'mac-studio-1');
  assert.equal(decoded.sessionId, 'sess-alpha-1');
  assert.equal(decoded.draftPreview.length, CONTINUATION_MAX_DRAFT_PREVIEW_LEN);
  assert.equal(decoded.draftPreview.includes('\r'), false);
  assert.equal(decoded.workbenchTab, 2);
  assert.equal(decoded.demoMode, true);
  assert.equal(decoded.profileScope, 'demo');

  // Overlong identity fields are rejected fail-closed rather than truncated into colliding IDs.
  assert.equal(encodeContinuationState({
    section: 1,
    routeKind: 'session',
    machineId: 'm'.repeat(CONTINUATION_MAX_ID_LEN + 1),
    sessionId: 's1',
    demoMode: false,
    profileScope: 'hub-alpha'
  }), '');
  assert.equal(encodeContinuationState({
    section: 1,
    routeKind: 'session',
    machineId: 'm1',
    sessionId: 's'.repeat(CONTINUATION_MAX_ID_LEN + 1),
    demoMode: false,
    profileScope: 'hub-alpha'
  }), '');
  assert.equal(encodeContinuationState({
    section: 1,
    routeKind: 'session',
    machineId: 'm1',
    sessionId: 's1',
    demoMode: false,
    profileScope: 'hub-alpha-' + 'x'.repeat(CONTINUATION_MAX_PROFILE_SCOPE_LEN)
  }), '');

  const realHubEncoded = encodeContinuationState({
    section: 1,
    routeKind: 'session',
    machineId: 'm1',
    sessionId: 's1',
    demoMode: false,
    profileScope: 'hub-alpha'
  });
  const realHubDecoded = decodeContinuationState(realHubEncoded);
  assert.ok(realHubDecoded);
  assert.equal(realHubDecoded.demoMode, false);
  assert.equal(realHubDecoded.profileScope, 'hub-alpha');

  for (const unsafeScope of ['https://hub.example.com', 'user@hub.example', 'token=abc', 'Bearer xyz', 'hub 1']) {
    assert.equal(encodeContinuationState({
      section: 2,
      demoMode: false,
      profileScope: unsafeScope
    }), '', `unsafe profileScope must fail closed: ${unsafeScope}`);
  }

  assert.equal(encodeContinuationState({ section: 0, routeKind: '', machineId: '', sessionId: '', draftPreview: '   ', workbenchTab: 0, demoMode: false }), '');
  assert.equal(decodeContinuationState(''), undefined);
  assert.equal(decodeContinuationState('{bad'), undefined);
  assert.equal(decodeContinuationState({ version: 0, section: 1 }), undefined);
  assert.equal(decodeContinuationState({ section: 0 }), undefined);
});

test('DragDropPayload sanitizes text, enforces URI allowlist & traversal guards, and caps count/length', () => {
  const dirtyText = 'Line 1\r\nLine 2\u0000\u0007\tOK';
  assert.equal(sanitizeDropText(dirtyText), 'Line 1\nLine 2\tOK');
  assert.equal(sanitizeDropText('z'.repeat(MAX_DROP_TEXT_CHARS + 500)).length, MAX_DROP_TEXT_CHARS);

  assert.equal(isSafeDropUri('file:///data/storage/el2/base/haps/entry/files/photo.png'), true);
  assert.equal(isSafeDropUri('datashare://media/external/images/media/42'), true);
  assert.equal(isSafeDropUri('dataability:///com.example.provider/item/1'), true);

  for (const bad of [
    '',
    '   ',
    'javascript:alert(1)',
    'http://example.com/a.png',
    'https://example.com/a.png',
    'data:image/png;base64,AAAA',
    'blob:https://example.com/123',
    'file:///tmp/../etc/passwd',
    'file:///tmp/%2e%2e/secret',
    'file:///tmp/a\nfile:///tmp/b'
  ]) {
    assert.equal(isSafeDropUri(bad), false, `expected rejected URI: ${bad}`);
  }

  const records = [
    { kind: 'text', text: 'First\r\nSecond\u0001' },
    { kind: 'uri', uri: 'javascript:alert(1)' },
    { kind: 'uri', uri: 'https://evil.example/payload' },
    { kind: 'uri', uri: 'file:///tmp/../escape' }
  ];
  for (let i = 0; i < 12; i++) {
    records.push({ kind: 'file', uri: `file:///data/docs/file-${i}.pdf` });
  }
  records.push({ kind: 'file', uri: 'file:///data/docs/file-0.pdf' }); // duplicate

  const sanitized = sanitizeDropRecords(records);
  assert.deepEqual(sanitized.texts, ['First\nSecond']);
  assert.equal(sanitized.uris.length, MAX_DROP_URIS);
  assert.equal(sanitized.uris[0], 'file:///data/docs/file-0.pdf');
  assert.equal(sanitized.uris[7], 'file:///data/docs/file-7.pdf');
  assert.equal(sanitized.rejectedCount, 7); // 3 unsafe + 4 overflow

  assert.equal(mergeDroppedTextIntoDraft('', 'Hello'), 'Hello');
  assert.equal(mergeDroppedTextIntoDraft('Existing', 'Dropped'), 'Existing\nDropped');
  assert.equal(mergeDroppedTextIntoDraft('Existing\n', 'Dropped'), 'Existing\nDropped');
});

test('DragDropPayload blocks double-encoded traversal, decoded control bytes, userinfo, system paths, and surrogate splits', () => {
  // Legitimate URIs with percent-encoded spaces or user subfolders named dev/vendor stay allowed
  assert.equal(isSafeDropUri('file:///data/my%20photo.png'), true);
  assert.equal(isSafeDropUri('file:///data/storage/el2/base/files/dev/notes.md'), true);
  assert.equal(isSafeCodeFilePath('/repo/vendor/pkg/index.ts'), true);

  for (const badUri of [
    'file:///data/storage/%252e%252e/etc/passwd',
    'file:///data/%252e./secret',
    'file:///data/a%255c..%255csecret',
    'file:///data/sample.png%00.jpg',
    'file:///data/line%0abreak.txt',
    'file://user@host/data/pic.png',
    'datashare://user%40provider/media/1',
    'file:///etc/passwd',
    'file:///proc/self/environ',
    'file:///data/system/users/0',
    'file:///data/local/tmp/x',
    'file://localhost/etc/hosts'
  ]) {
    assert.equal(isSafeDropUri(badUri), false, `expected rejected URI: ${badUri}`);
  }

  for (const badPath of [
    '/repo/%252e%252e/etc/passwd',
    '/repo/%252e./secret',
    '/repo/src/app.ts%00',
    '/repo/src/a%0db.ts'
  ]) {
    assert.equal(isSafeCodeFilePath(badPath), false, `expected rejected code path: ${badPath}`);
  }

  // Surrogate pair truncation must never emit a dangling high surrogate
  const clipped = sanitizeDropText('ab🚀cd', 3);
  assert.equal(clipped, 'ab');
  assert.equal(sanitizeDropText('ab🚀cd', 4), 'ab🚀');

  const mergedNew = mergeDroppedTextIntoDraft('', 'ab🚀cd', 3);
  assert.equal(mergedNew, 'ab');
  const mergedAppend = mergeDroppedTextIntoDraft('hi', '🚀cd', 4);
  assert.equal(mergedAppend, 'hi\n');
});

test('DragDropPayload accepts encoded literal percents and blocks uncanonicalized protected file:// paths', () => {
  // Valid filenames containing percent-encoded literal % (%25) must stay accepted
  for (const goodUri of [
    'file:///data/report%25.pdf',
    'file:///data/100%25_done.png',
    'file:///data/save-10%25aa.pdf'
  ]) {
    assert.equal(isSafeDropUri(goodUri), true, `expected valid percent-encoded URI to pass: ${goodUri}`);
  }
  assert.equal(isSafeCodeFilePath('/repo/report%25.md'), true);

  // Malformed raw percent escapes, nested traversal, and nested control bytes must still be rejected
  for (const badUri of [
    'file:///data/report%.pdf',
    'file:///data/%ZZ.pdf',
    'file:///data/%252e%252e/secret',
    'file:///data/%252e%252e/%25ff',
    'file:///data/%2500.png',
    'file:///data/%2500%25ff.png',
    // Uncanonicalized protected system paths (duplicate slashes / dot segments)
    'file:///data//local/tmp/x',
    'file:///data/./local/tmp/x',
    'file:///./etc/passwd',
    'file:///data/./system/users/0',
    'file:///data//system/x',
    'file://localhost/./etc/hosts'
  ]) {
    assert.equal(isSafeDropUri(badUri), false, `expected rejected URI: ${badUri}`);
  }
});

test('HealthKitBridge normalizes summaries, water/protein/workout payloads, and localization keys', () => {
  const summary = buildHealthKitDailySummary({
    date: '2026-12-01',
    steps: 8420.7,
    calories: 412.6,
    activeMinutes: -5,
    workoutCount: 2,
    waterMl: 1500,
    proteinGrams: 92.34,
    updatedAt: 1700000000000
  });
  assert.equal(summary.date, '2026-12-01');
  assert.equal(summary.steps, 8421 - 1); // Math.floor(8420.7) = 8420
  assert.equal(summary.calories, 413);
  assert.equal(summary.activeMinutes, 0);
  assert.equal(summary.workoutCount, 2);
  assert.equal(summary.waterMl, 1500);
  assert.equal(summary.proteinGrams, 92.3);

  const water = toHealthKitWaterPayload(250, 1700000000000);
  assert.ok(water);
  assert.equal(water.kind, 'water');
  assert.equal(water.amountMl, 250);
  assert.equal(toHealthKitWaterPayload(0), undefined);
  assert.equal(toHealthKitWaterPayload(6000), undefined);

  const protein = toHealthKitProteinPayload(24.56, 1700000000000);
  assert.ok(protein);
  assert.equal(protein.kind, 'protein');
  assert.equal(protein.amountGrams, 24.6);
  assert.equal(toHealthKitProteinPayload(0), undefined);

  const workout = toHealthKitWorkoutPayload(1, 1800000, 220, 1700000000000, 1700001800000);
  assert.ok(workout);
  assert.equal(workout.durationMin, 30);
  assert.equal(workout.calories, 220);
  assert.equal(toHealthKitWorkoutPayload(-1, 1000, 10, 100, 200), undefined);

  assert.equal(healthKitStatusStringKey('unavailable'), 'health_kit_sync_status_unavailable');
  assert.equal(healthKitStatusStringKey('unauthorized'), 'health_kit_sync_status_unauthorized');
  assert.equal(healthKitStatusStringKey('ready'), 'health_kit_sync_status_ready');
  assert.equal(healthKitStatusStringKey('syncing'), 'health_kit_sync_status_syncing');
  assert.equal(healthKitStatusStringKey('error'), 'health_kit_sync_status_error');
});
