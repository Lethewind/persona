import test from 'node:test';
import assert from 'node:assert/strict';
import { parseCardUri, widgetRouteParams } from '../entry/src/main/ets/core/CardRoutes.ts';
import { parseHomeLaunchWant, encodeHomeShortcutRoute } from '../entry/src/main/ets/core/HomeShortcuts.ts';
import {
  buildXiaoYiRouteUri,
  createXiaoYiRoute,
  formatSharedDraftText,
  parseXiaoYiUri,
  parseXiaoYiWant
} from '../entry/src/main/ets/core/XiaoYiRoutes.ts';

test('parseXiaoYiUri parses all supported persona://open destinations and rejects unknown hosts or destinations', () => {
  for (const dest of ['assistant', 'agents', 'todos', 'knowledge', 'health', 'inbox', 'recording', 'dictate', 'settings_xiaoyi', 'share']) {
    const parsed = parseXiaoYiUri(`persona://open?dest=${dest}`);
    assert.ok(parsed, dest);
    assert.equal(parsed.dest, dest);
  }
  assert.equal(parseXiaoYiUri('persona://open?dest=todo')?.dest, 'todos');
  assert.equal(parseXiaoYiUri('persona://open?dest=recordings')?.dest, 'recording');
  assert.equal(parseXiaoYiUri('persona://open?dest=xiaoyi')?.dest, 'settings_xiaoyi');
  assert.equal(parseXiaoYiUri('persona://pair?code=123'), undefined);
  assert.equal(parseXiaoYiUri('persona://password-login?state=abc'), undefined);
  assert.equal(parseXiaoYiUri('https://example.com/open?dest=assistant'), undefined);
  assert.equal(parseXiaoYiUri('persona://open?dest=unknown_dest'), undefined);
});

test('session destination requires machine and session and preserves profile and manager', () => {
  assert.equal(parseXiaoYiUri('persona://open?dest=session&machine=m1'), undefined);
  assert.equal(parseXiaoYiUri('persona://open?dest=session&session=s1'), undefined);
  const full = parseXiaoYiUri('persona://open?dest=session&profile=hub-a&manager=work&machine=m1&session=s1');
  assert.ok(full);
  assert.equal(full.profile, 'hub-a');
  assert.equal(full.manager, 'work');
  assert.equal(full.machine, 'm1');
  assert.equal(full.session, 's1');
});

test('parseXiaoYiUri enforces URI length, control-char rejection, URL scheme allowlist, and text bounds', () => {
  assert.equal(parseXiaoYiUri('persona://open?dest=assistant&text=' + 'a'.repeat(17000)), undefined);
  assert.equal(parseXiaoYiUri('persona://open?dest=assistant\n'), undefined);
  assert.equal(parseXiaoYiUri('persona://open?dest=session&machine=m1%00bad&session=s1'), undefined);
  assert.equal(parseXiaoYiUri('persona://open?dest=assistant&text=%E0%A4%A'), undefined);

  const share = parseXiaoYiUri('persona://open?dest=share&title=Note&text=Hello&url=javascript%3Aalert(1)');
  assert.ok(share);
  assert.equal(share.url, '');
  assert.equal(share.title, 'Note');
  assert.equal(share.text, 'Hello');

  const safeShare = parseXiaoYiUri('persona://open?dest=share&url=https%3A%2F%2Fexample.com%2Fdoc&autoStart=1');
  assert.ok(safeShare);
  assert.equal(safeShare.url, 'https://example.com/doc');
  assert.equal(safeShare.autoStart, false);
});

test('buildXiaoYiRouteUri round-trips cleanly and parseXiaoYiWant reads Want parameters', () => {
  const route = createXiaoYiRoute('session');
  route.profile = 'hub-1';
  route.manager = 'personal';
  route.machine = 'workstation';
  route.session = 'sess-42';
  const uri = buildXiaoYiRouteUri(route);
  const roundTripped = parseXiaoYiUri(uri);
  assert.deepEqual(roundTripped, route);

  const fromParam = parseXiaoYiWant('', { personaDest: 'recording', autoStart: true });
  assert.ok(fromParam);
  assert.equal(fromParam.dest, 'recording');
  assert.equal(fromParam.autoStart, false);

  const fromParamUri = parseXiaoYiWant('', { personaXiaoYiUri: uri });
  assert.deepEqual(fromParamUri, route);
});

test('formatSharedDraftText deduplicates title/url cleanly without auto-sending', () => {
  assert.equal(formatSharedDraftText('Article', 'Summary here', 'https://example.com/a'), 'Article\nSummary here\nhttps://example.com/a');
  assert.equal(formatSharedDraftText('https://example.com/a', 'Check https://example.com/a', 'https://example.com/a'), 'Check https://example.com/a');
  assert.equal(formatSharedDraftText('Only', '', 'file:///etc/passwd'), 'Only');
});

test('buildXiaoYiRouteUri preserves session routing identifiers when long payload text overflows MAX_URI_LENGTH', () => {
  const route = createXiaoYiRoute('session');
  route.profile = 'hub-1';
  route.manager = 'work';
  route.machine = 'devbox';
  route.session = 'sess-99';
  route.title = 'Long shared note';
  route.text = '你'.repeat(3000); // > 16384 bytes once percent-encoded

  const uri = buildXiaoYiRouteUri(route);
  assert.ok(uri.length <= 16384);
  const parsed = parseXiaoYiUri(uri);
  assert.ok(parsed, 'overflowing text must not produce an unparseable session URI');
  assert.equal(parsed.dest, 'session');
  assert.equal(parsed.profile, 'hub-1');
  assert.equal(parsed.manager, 'work');
  assert.equal(parsed.machine, 'devbox');
  assert.equal(parsed.session, 'sess-99');
  assert.equal(parsed.title, 'Long shared note');
});

test('parseXiaoYiUri preserves literal + in /notifications/<id> path segment focus', () => {
  const parsed = parseXiaoYiUri('persona://open/notifications/notif+42');
  assert.ok(parsed);
  assert.equal(parsed.dest, 'inbox_history');
  assert.equal(parsed.focus, 'notif+42');
});

test('XiaoYiRoutes rejects unsafe HTTP URLs, fails closed on invalid Want IDs, and encodes lone surrogates safely', () => {
  const unsafeUrls = [
    'https://user:secret@example.com/private',
    'https://admin@example.com/admin',
    'https://example.com/path with spaces',
    'https://evil.example/foo\\bar',
    'https://example.com:0/doc',
    'https://example.com:65536/doc',
    'https://[2001:db8::1]:70000/doc',
    'https://[invalid]/doc'
  ];
  for (const bad of unsafeUrls) {
    assert.equal(formatSharedDraftText('Title', '', bad), 'Title', `expected rejected URL in draft: ${bad}`);
    const parsed = parseXiaoYiUri('persona://open?dest=share&url=' + encodeURIComponent(bad));
    assert.ok(parsed);
    assert.equal(parsed.url, '', `expected rejected URL in URI: ${bad}`);
  }

  for (const good of [
    'https://example.com:8443/doc?q=1',
    'https://[2001:db8::1]:8443/doc',
    'https://example.com/@alice/post'
  ]) {
    const parsed = parseXiaoYiUri('persona://open?dest=share&url=' + encodeURIComponent(good));
    assert.ok(parsed);
    assert.equal(parsed.url, good, `expected allowed URL: ${good}`);
  }

  // parseXiaoYiWant must fail closed on invalid explicit profile/manager/focus instead of stripping to ''
  assert.equal(parseXiaoYiWant('', { personaDest: 'todos', profile: 'hub\u0000bad' }), undefined);
  assert.equal(parseXiaoYiWant('', { personaDest: 'todos', manager: 'm'.repeat(300) }), undefined);
  assert.equal(parseXiaoYiWant('', { personaDest: 'todos', focus: 'f\n1' }), undefined);
  assert.equal(parseXiaoYiWant('', { personaDest: 'session', machine: 'm\t1', session: 's1' }), undefined);

  // buildXiaoYiRouteUri must not throw URIError on unpaired UTF-16 surrogates
  const route = createXiaoYiRoute('share');
  route.title = 'Note \uD800 title';
  route.text = 'Body \uDC00 text';
  const uri = buildXiaoYiRouteUri(route);
  const reparsed = parseXiaoYiUri(uri);
  assert.ok(reparsed);
  assert.equal(reparsed.title, 'Note \uFFFD title');
  assert.equal(reparsed.text, 'Body \uFFFD text');
});

test('Quick Record is a separate FormKit action, never a property of a public launch URL', () => {
  const params = widgetRouteParams('QuickRecordWidget', 'recording', 'hub', '', '', '', '', true);
  const uri = params.personaCardUri;
  assert.doesNotMatch(uri, /autoStart/);
  const legacy = `${uri}&autoStart=1`;
  assert.equal(parseCardUri(legacy, 'widget').autoStart, false);
  assert.equal(parseHomeLaunchWant('', params).autoStart, false);
  assert.equal(parseHomeLaunchWant('', params, [], () => true).autoStart, true);
  for (const link of [uri, legacy, 'persona://open?dest=recording&autoStart=1', 'persona://open/recording?autoStart=true']) {
    for (const route of [parseXiaoYiUri(link), parseXiaoYiWant(link, { autoStart: true }),
      parseXiaoYiWant('', { personaXiaoYiUri: link, autoStart: true })]) {
      assert.equal(route.dest, 'recording');
      assert.equal(route.autoStart, false);
    }
  }
  for (const launch of [{ uri }, { deep_link: uri }, { personaCardUri: uri }, { ...params, uri },
    { ...params, deep_link: uri }, { personaWidgetDest: 'recording', autoStart: true }]) {
    const route = parseHomeLaunchWant('', launch);
    assert.equal(route.dest, 'recording');
    assert.equal(route.autoStart, false);
  }
});

test('reserved card paths never fall through to a secondary destination', () => {
  for (const prefix of ['widget', 'liveview']) {
    const malformed = `  PERSONA://OPEN//${prefix}?dest=unknown   `;
    assert.equal(parseXiaoYiWant(malformed, { personaDest: 'recording' }), undefined);
    for (const key of ['uri', 'deep_link', 'personaXiaoYiUri']) {
      assert.equal(parseXiaoYiWant('', { [key]: malformed, personaDest: 'recording' }), undefined);
    }
    for (const key of ['uri', 'deep_link']) {
      assert.equal(parseXiaoYiWant('', { [key]: `persona://open/${prefix}?dest=agents`, personaDest: 'recording' }), undefined);
    }
  }
});

test('legacy widget items require a profile and keep the card boundary when encoded', () => {
  for (const field of ['manager', 'machine', 'session', 'meetingId', 'todoId', 'personaTodoId']) {
    for (const profile of [undefined, '', ' ']) {
      assert.equal(parseHomeLaunchWant('', { personaWidgetDest: 'meetings', profile, [field]: 'item' }), undefined, field);
    }
  }
  assert.equal(parseHomeLaunchWant('', { personaWidgetDest: 'session', machine: 'm', session: 's' }), undefined);
  const todo = parseHomeLaunchWant('', { personaWidgetDest: 'todos', profile: 'hub', personaTodoId: 't' });
  assert.deepEqual(JSON.parse(encodeHomeShortcutRoute(todo)), { dest: 'todos', profile: 'hub', todoId: 't', cardRoute: true });
  assert.equal(JSON.parse(encodeHomeShortcutRoute(parseHomeLaunchWant('', { personaWidgetDest: 'todos' }))).cardRoute, true);
});
