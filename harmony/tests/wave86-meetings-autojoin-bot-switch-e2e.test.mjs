import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { createInterface } from 'node:readline';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { publicMutationError } from '../entry/src/main/ets/core/TransportPolicy.ts';

const read = path => readFileSync(new URL(path, import.meta.url), 'utf8');
const actions = '/mock/meeting-actions';
const bookings = '/api/v1/meetings/bookings';
const rulesPath = '/api/v1/meetings/rules';
const provider = 'feishu';

// Keep the real Hypium entry points, selected suites, wire parsers, HttpFailure and state owners.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@') || specifier === 'libpersona_screen_video.so' || specifier.endsWith('/NativeContext') ||
      (specifier.endsWith('.test') && !/(PlanOwnerConfirm|ChatQueueSteer|MeetingsAutoJoinBot)E2E\.test$/.test(specifier))) {
      return { url: 'wave86:platform', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const ext = specifier.includes('/core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.') && !specifier.endsWith('.ts')) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave86:platform') return { format: 'module', shortCircuit: true, source: `
      export const args = {}, suites = [], TEST_MODULE = 'entry_test', bindNativeTestContext = () => {};
      export const abilityDelegatorRegistry = { getArguments: () => ({ parameters: args }), getAbilityDelegator: () => ({}) };
      export const fixtureArgument = key => args[key] || args['-s ' + key] || '';
      export class UIAbility {}
      export const Hypium = { hypiumTest: (delegator, options, register) => register() };
      export const describe = (name, register) => { suites.push(name); register(); }, it = () => {}, expect = {};
      export const TestRunner = {}, Component = {}, ON = {}, On = {}, Driver = {}, MatchPattern = {}, ConfigurationConstant = {};
      export const nativeIPv6TransportTests = {}, nativeXiaoYiHubE2ETests = {}, nativeXiaoYiPreviewHold = {};
      export const wave79CoreTests = {}, wave79VisualTests = {}, bundleManager = {}, deviceInfo = {}, i18n = {}, hilog = {};
      export const cryptoFramework = {}, cert = {}, connection = {}, socket = {}, rcp = {}, url = {}, util = {}, http = {};
      export default () => suites.push('native');
    ` };
    if (!url.endsWith('.ets')) return next(url, context);
    const source = read(url).replace(/@(ObservedV2|Trace)\s+/g, '');
    return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(source) };
  }
});
const { args, suites } = await import('wave86:platform');
const { default: TestAbility } = await import('../entry/src/ohosTest/ets/testability/TestAbility.ets');
const { HttpFailure } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { MeetingsBookingModel } = await import('../entry/src/main/ets/models/MeetingsBookingModel.ets');
const { MeetingsAutoJoinRulesModel } = await import('../entry/src/main/ets/models/MeetingsAutoJoinRulesModel.ets');
const { LarkMeetingJoinModel } = await import('../entry/src/main/ets/models/LarkMeetingJoinModel.ets');
const { MeetingAttendance } = await import('../entry/src/main/ets/models/MeetingAttendance.ets');
const { MeetingPreferences } = await import('../entry/src/main/ets/models/MeetingPreferences.ets');
const { meetingOccurrenceKey, parseMeetingsUpcoming } = await import('../entry/src/main/ets/core/MeetingsBooking.ts');
const { isLarkMeetingJoinSupported } = await import('../entry/src/main/ets/core/LarkMeetingJoin.ts');
hooks.deregister();

test('-s mockHubSuite meetingsAutoJoinBot registers only its own suite through TestAbility', () => {
  for (const [value, name] of [['meetingsAutoJoinBot', 'MeetingsAutoJoinBotE2E'], ['smoke', 'MockHubHarnessSmoke'],
    ['planOwnerConfirm', 'PlanOwnerConfirmE2E'], ['chatQueueSteer', 'ChatQueueSteerE2E']]) {
    args['-s mockHubSuite'] = value;
    new TestAbility().onCreate();
    assert.deepEqual(suites.splice(0), [name]);
  }
  args['-s mockHubSuite'] = 'typo';
  assert.throws(() => new TestAbility().onCreate(), /Unsupported mockHubSuite/);
  delete args['-s mockHubSuite'];
  for (const className of ['', 'MeetingsAutoJoinBotE2E', 'MeetingsAutoJoinBotE2E#case']) {
    args['-s class'] = className;
    new TestAbility().onCreate();
    assert.ok(suites.length && suites.splice(0).every(s => s === 'native'));
  }
  delete args['-s class'];
  assert.doesNotMatch(read('../entry/src/ohosTest/ets/test/List.test.ets'), /mockHubSuite|MeetingsAutoJoinBotE2E/);
});

async function startHub(t, enabled = true) {
  const script = fileURLToPath(new URL('../../scripts/mock/mock_hub.py', import.meta.url));
  const env = { PATH: process.env.PATH, TZ: process.env.TZ || 'UTC', PORT: '0', MOCK_DEVICE_TOKEN: 'mock', MOCK_TASKS: '1',
    MOCK_MEETINGS: '1', MOCK_LARK_MEETING_JOIN: '1' };
  if (enabled) env.MOCK_MEETING_ACTIONS = '1';
  const child = spawn('python3', ['-IB', script], { env, stdio: ['ignore', 'pipe', 'inherit'] });
  const ready = Promise.withResolvers();
  const closed = Promise.withResolvers();
  child.once('error', error => {
    ready.reject(error);
    closed.resolve();
  });
  child.once('close', (code, signal) => {
    ready.reject(new Error(`Mock Hub exited before listening: ${code ?? signal}`));
    closed.resolve();
  });
  const lines = createInterface({ input: child.stdout });
  t.after(async () => {
    lines.close();
    if (child.exitCode !== null || child.signalCode !== null) return closed.promise;
    child.kill();
    const killTimer = setTimeout(() => child.kill('SIGKILL'), 1000);
    await closed.promise.finally(() => clearTimeout(killTimer));
  });
  lines.on('line', line => {
    const match = /^mock hub on (127\.0\.0\.1:\d+)$/.exec(line);
    if (match) ready.resolve('http://' + match[1]);
  });
  const timer = setTimeout(() => ready.reject(new Error('Mock Hub startup timed out')), 20000);
  const base = await ready.promise.finally(() => clearTimeout(timer));
  async function call(path, method = 'GET', body, op, admit) {
    if (admit) assert.equal(admit(), true, path);
    const response = await fetch(base + path, {
      method, headers: { Authorization: 'Bearer mock', 'Content-Type': 'application/json' },
      body: method === 'GET' ? undefined : JSON.stringify(body ?? {}), signal: AbortSignal.timeout(10000)
    });
    const text = await response.text();
    const data = JSON.parse(text);
    if (!response.ok) throw new HttpFailure(response.status, data.code, false, false,
      publicMutationError(method, path, response.status, text));
    return data;
  }
  const { features } = await call('/api/v1/health');
  const repo = { call };
  const client = {
    features, connected: true, demo: false, viewerRole: 'full', profile: { id: 'test', manager: (await call('/api/v1/managers')).default },
    repo: () => repo, scope: () => 'mock', connectionGeneration: () => 1, owns: (gen, scope) => gen === 1 && scope === 'mock',
    isAppInForeground: () => true, isRecordingModuleAllowed: () => true, operationBlocked: () => false, observeEvents: () => () => {}
  };
  return { call, client, writes: async () => (await call(actions)).requests };
}

test('without MOCK_MEETING_ACTIONS the existing meetings hub has no action log or rules', async t => {
  const { call, client } = await startHub(t, false);
  await assert.rejects(call(actions), { status: 404 });
  const rules = new MeetingsAutoJoinRulesModel();
  await rules.refresh(client);
  assert.equal(rules.unsupported, true);
  const booking = new MeetingsBookingModel();
  assert.equal(booking.isAvailable(client), true);
  await booking.refresh(client);
  const joined = await booking.joinOccurrence(client, provider, 'live_customer_call_0');
  const room = await call(`/api/v1/recordings/${joined.recordingId}/live?parts=room`);
  assert.equal(room.can_speak, undefined);
  assert.equal(room.attendance, undefined);
});

test('calendar, one-off and series bookings refresh after create, skip and cancel; change time by rebooking', async t => {
  const { call, client, writes } = await startHub(t);
  const model = new MeetingsBookingModel();
  await model.refresh(client);
  assert.equal(model.bookingsSnapshotCurrent && model.upcomingSnapshotCurrent, true);
  const event = id => model.eventsByOccurrenceMap().get(meetingOccurrenceKey(provider, id));
  const demo = event('vendor_demo_0');
  assert.equal(demo.title, 'Vendor demo');
  const once = await model.bookOccurrence(client, provider, demo.eventId, 'once');
  assert.equal(event(demo.eventId).bookingId, once.id);
  assert.equal(model.canBookOccurrence(provider, demo.eventId, 'once'), false);
  assert.equal(await model.cancelRenderedBooking(client, once.id, 'once', provider, demo.eventId), true);
  assert.equal(model.canBookOccurrence(provider, demo.eventId, 'once'), true);

  const review = model.events.find(e => e.title === 'Design review' && e.repeating);
  const series = await model.bookOccurrence(client, provider, review.eventId, 'series');
  assert.equal(series.next.eventId, review.eventId);
  const skipped = await model.skipRenderedBooking(client, series.id, 'series', 'owner', review.eventId, provider, review.eventId, 'next');
  assert.ok(Date.parse(skipped.next.start) > Date.parse(series.next.start));
  assert.equal(event(review.eventId).bookingId, '');
  assert.equal(event(skipped.next.eventId).bookingId, series.id);
  assert.equal(await model.cancelBooking(client, series.id, 'series'), true);
  assert.deepEqual(model.bookings, []);

  // No PATCH on this wire. Reuse calendar instants (second precision), not a local wall clock.
  const input = '912345678';
  const first = await model.bookTyped(client, input, demo.start);
  assert.equal(first.next.start, demo.start);
  assert.equal(await model.cancelBooking(client, first.id, 'once'), true);
  const moved = await model.bookTyped(client, input, demo.end);
  assert.notEqual(moved.id, first.id);
  assert.deepEqual(model.bookings.map(b => [b.id, b.next.start]), [[moved.id, demo.end]]);
  assert.equal(await model.cancelBooking(client, moved.id, 'once'), true);
  assert.deepEqual(await call(bookings), { bookings: [] });
  const cancel = b => ({ method: 'DELETE', path: `${bookings}/${b.id}?repeat=${b.repeat}`, body: {} });
  const book = body => ({ method: 'POST', path: bookings, body });
  assert.deepEqual(await writes(), [
    book({ provider, event_id: demo.eventId, repeat: 'once' }), cancel(once),
    book({ provider, event_id: review.eventId, repeat: 'series' }),
    { method: 'POST', path: `${bookings}/${series.id}/skip`, body: { event_id: review.eventId } }, cancel(series),
    book({ input, start: demo.start }), cancel(first), book({ input, start: demo.end }), cancel(moved)
  ]);
});

test('the action log preserves extra, repeated and blank query parameters but redacts sensitive values', async t => {
  const { call, writes } = await startHub(t);
  const query = '?extra=first&repeat=once&extra=second&blank=&Passcode=hidden&access_token=hidden';
  await call(rulesPath + query, 'PUT', { provider, rules: [], password: 'hidden' });
  assert.deepEqual(await writes(), [{
    method: 'PUT', path: rulesPath + '?extra=first&repeat=once&extra=second&blank=&Passcode=%5Bredacted%5D&access_token=%5Bredacted%5D',
    body: { provider, rules: [], password: '[redacted]' }
  }]);
});

test('invalid auto-join flags leave the entire previous rule set intact', async t => {
  const { call } = await startHub(t);
  const prior = await call(rulesPath, 'PUT', { provider, rules: [{ kind: 'accepted', on: true }],
    exclude_keywords: ['review'], include_private: true, include_unanswered: true });
  for (const invalid of [{ include_private: 'false' }, { include_unanswered: 1 }, { include_private: null }, { include_unanswered: null }]) {
    await assert.rejects(call(rulesPath, 'PUT', { provider, rules: [], ...invalid }), { status: 400 });
    assert.deepEqual(await call(rulesPath), { sets: [prior] });
  }
});

test('auto-join refuses unknown replacement kinds at preflight and rolls a rejected toggle back', async t => {
  const { call, client, writes } = await startHub(t);
  const model = new MeetingsAutoJoinRulesModel();
  const toggle = on => model.setRuleEnabled(client, provider, model.confirmedRevisionForProvider(provider), 'organizer', on);
  await model.refresh(client);
  assert.equal(model.canMutateProvider(provider), true);
  await call(actions + '?rules=unknown'); // Another client changed the provider after the card rendered.
  assert.equal(await toggle(true), null);
  assert.equal(model.validationError, 'unsupported_rule_kind');
  assert.equal(model.canMutateProvider(provider), false);
  assert.equal(await toggle(true), null);
  assert.deepEqual(await writes(), []);
  await call(actions + '?rules=ok');
  await model.refresh(client);
  const replacement = on => ({ provider, rules: [{ kind: 'organizer', on }, { kind: 'title', on: false },
    { kind: 'accepted', on: false }], exclude_keywords: [], include_private: false, include_unanswered: false });
  assert.equal((await toggle(true)).rules[0].on, true);
  await call(actions + '?rules=refuse');
  assert.equal(await toggle(false), null);
  assert.equal(model.lastErrorCode, 'invalid_request');
  assert.equal(model.ruleSets[0].rules[0].on, true);
  assert.deepEqual(model.ruleSets, model.confirmedRuleSets());
  assert.deepEqual(await call(rulesPath), { sets: [replacement(true)] });
  assert.deepEqual(await writes(), [true, false].map(on => ({ method: 'PUT', path: rulesPath, body: replacement(on) })));
  await call('/mock/reset');
  assert.deepEqual(await writes(), []);
  assert.deepEqual(await call(rulesPath), { sets: [replacement(false)] });
  for (const invalid of [[], { provider, rules: [{ kind: 'future' }] }, { provider, rules: [{ kind: 'title', on: true }] }]) {
    await assert.rejects(call(rulesPath, 'PUT', invalid), { status: 400 });
  }
  assert.deepEqual(await call(rulesPath), { sets: [replacement(false)] });
  await call('/mock/meetings?calendar=forbidden');
  await assert.rejects(call(rulesPath), { status: 403 });
  await call('/mock/meetings?calendar=off');
  await assert.rejects(call(rulesPath), { status: 409 });
});

test('the invitation default can be off; a live Lark bot switches roles and rolls back a 409', async t => {
  const { call, client, writes } = await startHub(t);
  const preferences = new MeetingPreferences();
  await preferences.open(client);
  assert.equal(preferences.ready, true);
  assert.equal(preferences.role, 'off');
  for (const role of ['listener', 'participant', 'off']) {
    await preferences.choose(role);
    assert.equal(preferences.role, role);
    assert.equal((await call('/mock/meeting_attendance')).default, role);
  }
  const lark = new LarkMeetingJoinModel();
  await call('/mock/lark-meeting-join?feature=0');
  client.features = (await call('/api/v1/health')).features;
  assert.equal(isLarkMeetingJoinSupported(client.features), false);
  await lark.refreshUpcoming(client);
  assert.equal(lark.visible, false);
  assert.equal(await lark.join(client, '123456789'), null);
  assert.deepEqual(await writes(), []);
  await call('/mock/lark-meeting-join?feature=1');
  client.features = (await call('/api/v1/health')).features;
  await lark.refreshUpcoming(client);
  assert.equal(lark.visible, true);
  const sync = lark.upcoming.find(e => e.inProgress);
  const joined = await lark.join(client, sync.meetingNo, '', sync.eventId);
  assert.equal(joined.state, 'joined');
  const id = joined.recordingId;
  const path = '/api/v1/recordings/' + id;
  const { detail } = await call('/api/v1/kb/recordings/' + id);
  assert.equal(detail.meta.device, 'lark');
  const row = new ResourceRow(id, sync.title, 'knowledge');
  row.path = 'recordings';
  const attendance = new MeetingAttendance();
  t.after(() => attendance.close());
  // sync starts a room read without awaiting it. Wait for that actual request, not a timer.
  const repo = client.repo();
  let roomRead;
  repo.call = (route, ...args) => {
    const response = call(route, ...args);
    if (route === path + '/live?parts=room') roomRead = response;
    return response;
  };
  attendance.sync(client, row, detail, true);
  assert.ok(roomRead);
  const initial = await roomRead;
  assert.equal(attendance.role, 'listener');
  assert.equal(attendance.switchable, true);
  await attendance.choose('off'); // Only the invitation default may be off.
  const change = attendance.choose('participant');
  assert.equal(attendance.role, 'participant');
  assert.equal(attendance.busy, true);
  await change;
  assert.equal(attendance.role, 'participant');
  assert.equal(attendance.errorCode, '');
  const confirmed = await call(path + '/live?parts=room');
  assert.ok(confirmed.revs.room > initial.revs.room);
  assert.equal(confirmed.attendance, 'participant');
  assert.equal((await call('/api/v1/kb/recordings/' + id)).detail.meta.attendance, 'participant');
  assert.equal((await call(path + '/live', 'POST', { from: 0, segments: [] })).attendance, 'participant');
  await call(actions + '?attendance=refuse');
  const refused = attendance.choose('listener');
  assert.equal(attendance.role, 'listener');
  await refused;
  assert.equal(attendance.role, 'participant');
  assert.equal(attendance.switchable, false);
  assert.equal(attendance.problem, 'Meeting role locked');
  assert.deepEqual(await call(path + '/live?parts=room'), confirmed);
  assert.deepEqual(await writes(), [
    { method: 'POST', path: '/api/v1/meetings/lark/join', body: { meeting_no: '123456789', event_id: sync.eventId } },
    { method: 'PUT', path: path + '/attendance', body: { attendance: 'participant' } },
    { method: 'PUT', path: path + '/attendance', body: { attendance: 'listener' } }
  ]);
  const conversation = async () => (await call('/mock/meeting_conversation')).meetings;
  const live = async () => (await call('/mock/meeting_attendance')).live;
  assert.ok(Object.hasOwn(await conversation(), id));
  assert.equal((await live())[id].attendance, 'participant');
  await call('/mock/reset');
  assert.equal(Object.hasOwn(await conversation(), id), false);
  assert.equal(Object.hasOwn(await live(), id), false);
  assert.equal((await call(actions)).mode.attendance, 'ok');
});

test('the mounted provider join creates a Lark recording reachable from All Meetings', async t => {
  const { call, client, writes } = await startHub(t);
  const model = new MeetingsBookingModel();
  await model.refresh(client);
  const events = parseMeetingsUpcoming(await call('/api/v1/meetings/upcoming?days=14')).events;
  const live = events.find(e => e.eventId === 'live_customer_call_0');
  const joined = await model.joinOccurrence(client, live.provider, live.eventId);
  assert.equal(joined.state, 'joined');
  const { recording_id } = await call('/api/v1/meetings/joins/' + joined.joinId);
  assert.equal(recording_id, joined.recordingId);
  assert.ok((await call('/api/v1/kb/recordings')).items.some(item => item.id === recording_id));
  const livePath = `/api/v1/recordings/${recording_id}/live`;
  assert.equal((await call(livePath + '?parts=room')).can_speak, true);
  const full = await call(livePath);
  assert.equal(full.attendance, 'listener');
  assert.equal(full.next, 0);
  assert.equal(full.fed, 0);
  assert.deepEqual(await call(livePath + '?parts=asks'), { asks: [], revs: { asks: 0 } });
  await assert.rejects(call(livePath + '?from=bad'), { status: 400 });
  assert.deepEqual(await writes(), [{ method: 'POST', path: '/api/v1/meetings/join', body: { provider, event_id: live.eventId } }]);
});

test('the Harmony shell and conversation stay under their line budgets', () => {
  assert.ok(read('../entry/src/main/ets/pages/Index.ets').split('\n').length < 6800);
  assert.ok(read('../entry/src/main/ets/components/Conversation.ets').split('\n').length < 6500);
});
