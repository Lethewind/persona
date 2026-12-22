import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';
import { buildCardUri, parseCardUri, widgetRouteParams } from '../entry/src/main/ets/core/CardRoutes.ts';
import { buildMeetingLiveViewSpec, parseLiveViewOpenRoute, reconcileMeetingStateAtTime } from '../entry/src/main/ets/core/FleetLiveState.ts';
import { encodeHomeShortcutRoute, parseHomeLaunchWant } from '../entry/src/main/ets/core/HomeShortcuts.ts';
import { parseXiaoYiWant } from '../entry/src/main/ets/core/XiaoYiRoutes.ts';
import { MeetingEventFence, parseLockScreenState } from '../entry/src/main/ets/core/LockScreenLiveFormState.ts';
import { buildWidgetCardsSnapshot, toCardFormBindingObject, WIDGET_FORM_LIMIT } from '../entry/src/main/ets/core/WidgetCards.ts';
import { buildWidgetSnapshot, countdownMs, elapsedSinceMs } from '../entry/src/main/ets/core/WidgetSnapshot.ts';

const base = 1_800_000_000_000;
const rows = new Map(), mirror = new Map(), updates = [], views = [];
let tx, beforeWrite, beforeWant, rejectUpdates = false, failOpen = false;
const db = {
  beginTransaction() { tx = new Map(rows); },
  commit() { rows.clear(); for (const pair of tx) rows.set(...pair); tx = undefined; },
  rollBack() { tx = undefined; },
  async executeSql(sql, args) {
    if (!sql.startsWith('INSERT')) return;
    tx.set(...args);
    if (beforeWrite) await beforeWrite();
  },
  async querySql(_sql, [key]) {
    const data = tx ?? rows;
    return { goToFirstRow: () => data.has(key), getString: () => data.get(key), close() {} };
  }
};
globalThis.__wave104 = {
  db, mirror, updates, views,
  updateForm(id, data) { updates.push({ id, data }); },
  start(view) { views.push(view); },
  stop() {},
  open() { if (failOpen) throw new Error('unavailable'); return db; },
  update(view) { if (rejectUpdates) throw new Error('denied'); views.push(view); },
  async want(info) { if (beforeWant) await beforeWant(); return info.wants[0]; }
};
globalThis.LocalStorage = class extends Map { setOrCreate(k, v) { this.set(k, v); } };
const kits = new Map([
  ['@kit.AbilityKit', `export const common = {}, Want = {}, bundleManager = { BundleFlag: {}, getBundleInfoForSelfSync: () => ({ name: 'test' }) },
    shortcutManager = {}, wantAgent = { OperationType: {}, WantAgentFlags: {}, getWantAgent: mock.want };`],
  ['@kit.LiveViewKit', `export class LiveViewLockScreenExtensionAbility {} export class LiveViewCardExtensionAbility {}
    export const liveViewManager = { LayoutType: { LAYOUT_TYPE_CUSTOM: 100 }, ExtensionType: {}, LineType: {}, IndicatorType: {},
      CapsuleType: {}, LifeCycleMode: {}, isLiveViewEnabled: async () => true,
      startLiveView: async view => (await mock.start(view)) ?? { resultCode: 0 },
      updateLiveView: async view => (await mock.update(view)) ?? { resultCode: 0 },
      stopLiveView: async () => (await mock.stop()) ?? { resultCode: 0 } };`],
  ['@kit.ArkData', `export const relationalStore = { SecurityLevel: {}, getRdbStore: async () => mock.open() },
    preferences = { getPreferences: async () => ({ getSync: (k, fallback) => mock.mirror.get(k) ?? fallback, put: async (k,v) => mock.mirror.set(k,v), flush: async () => {} }),
      getPreferencesSync: () => ({ getSync: (k, fallback) => mock.mirror.get(k) ?? fallback }) };`],
  ['@kit.PushKit', 'export const pushService = {};'],
  ['@kit.FormKit', `export class FormExtensionAbility {} export const formInfo = { FormParam: { IDENTITY_KEY: 'form_identity' } },
    formBindingData = { createFormBindingData: o => o }, formProvider = { updateForm: async (id, data) => mock.updateForm(id, data) };`],
  ['../design/Strings', 'export const tr = k => k, Strings = {};']
]);
registerHooks({
  resolve(specifier, context, next) {
    if (kits.has(specifier)) return { url: 'wave104:' + specifier, shortCircuit: true };
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) return resolveArkTSImport(specifier, context.parentURL);
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave104:')) return { format: 'module', shortCircuit: true,
      source: 'const mock = globalThis.__wave104;\n' + kits.get(url.slice(8)) };
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});
const { parsePushPayload } = await import('../entry/src/main/ets/platform/NativePushKit.ets');
const { NativeHomeShortcutsController } = await import('../entry/src/main/ets/platform/NativeHomeShortcuts.ets');
const { NativeLiveView } = await import('../entry/src/main/ets/platform/NativeLiveView.ets');
const { default: LockAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewLockScreenAbility.ets');
const { default: CardAbility } = await import('../entry/src/main/ets/liveview/PersonaLiveViewCardAbility.ets');
const { syncWidgetSnapshot, clearWidgetSnapshot } = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { widgetSharedStore, WIDGET_VALUE_LIMIT } = await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const meeting = (id, startMs) => ({ id, startMs, endMs: startMs + 900_000, title: 'Private planning', provider: 'Meet',
  autoJoinEnabled: true, allDay: false, isPrivate: false });
const live = (id, startsAtMs) => ({ meetingId: id, startsAtMs, endsAtMs: startsAtMs + 900_000, phase: 'live',
  title: 'Private planning', provider: 'Meet', autoJoinEnabled: true, participantCount: 2, lockDetails: true, elapsedMs: 7 });
function controller(t) {
  const lv = new NativeLiveView();
  lv.enabled = lv.lockDetails = true;
  lv.setCustomCardEnabled(true);
  views.length = 0;
  t.after(async () => { beforeWant = undefined; await lv.stopMeeting(); await lv.stopRecording(); await lv.stopNow(); });
  return lv;
}

test('jitter, suspended refresh, repeated samples and clock rollback never accumulate timer ticks', () => {
  const start = base + 300_000;
  const cards = buildWidgetCardsSnapshot({ meetings: [meeting('one', start)], nowMs: base });
  let state = live('one', start);
  const strings = { liveTitle: 'Live', capsuleLive: 'Live', capsuleUpcoming: 'Soon', upcomingTitle: 'Soon', autoJoinBadge: 'Auto' };
  for (const offset of [-301_019, -204_100, -1, 0, 3017, 3017, 90_888, -903, 118_007]) {
    const now = start + offset;
    state = reconcileMeetingStateAtTime(state, now, 8888);
    assert.equal(state.elapsedMs, Math.max(0, offset));
    assert.equal(buildMeetingLiveViewSpec(state, strings, now).timerElapsedMs, Math.max(0, offset));
    const binding = toCardFormBindingObject('PersonaWidgetCard', cards, '2*4', now);
    assert.equal(binding.remainingMs, Math.max(0, -offset));
    assert.equal(binding.elapsedMs, Math.max(0, offset));
    assert.equal(binding.targetEpochMs, start);
    const quick = toCardFormBindingObject('QuickRecordWidget', cards, '2*2', now, start);
    assert.equal(quick.recordingElapsedMs, Math.max(0, offset));
    assert.equal(binding.nextMeetingCountdown, offset >= 0 ? 'LIVE' : offset === -301019 ? '5m' : offset === -204100 ? '3m' : '<1m');
  }
  for (const clock of [NaN, Infinity, -Infinity]) {
    const upcoming = { ...live('one', start), phase: 'upcoming', endsAtMs: undefined, elapsedMs: 0 };
    assert.equal(reconcileMeetingStateAtTime(upcoming, clock).elapsedMs, 0);
  }
  assert.equal(countdownMs(NaN, base), 0);
  assert.equal(elapsedSinceMs(base, Infinity), 0);
  assert.equal(countdownMs(start, start + 1), 0);
});

test('recording resamples after WantAgent creation; paused elapsed time stays frozen', async t => {
  const lv = controller(t);
  let now = base;
  t.mock.method(Date, 'now', () => now);
  beforeWant = () => { now += 701; };
  const state = { phase: 'recording', startedAtMs: base - 5000, elapsedMs: 45, topic: 'Private planning',
    statusText: 'transcript snippet', recordingId: 'rec', lockScreenRedacted: true };
  for (const delta of [0, 1456, 48590, -7100]) {
    now = base + delta;
    assert.equal(await lv.startOrUpdateRecording(state, now), true);
    assert.equal(views.at(-1).timer.time, Math.max(0, 5701 + delta));
    assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning|transcript snippet/);
  }
  await lv.startOrUpdateRecording({ ...state, phase: 'paused' }, base + 90_000);
  assert.equal(views.at(-1).timer.time, 45);
  assert.equal(views.at(-1).timer.isPaused, true);
});

test('late calendar responses, direct edits and end events cannot replace pending or published B', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 20_000), b = meeting('b', base - 100);
  const sync = (items, revision) => lv.syncMeetingsFromSchedule(items, base, 'hub', 'mgr', revision);
  await sync([a], lv.reserveMeetingRevision());
  const late = lv.reserveMeetingRevision();
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  beforeWant = () => { entered.resolve(); return gate.promise; };
  const publishing = sync([a, b], lv.reserveMeetingRevision());
  await entered.promise;
  const stale = live('a', a.startMs);
  const send = state => lv.startOrUpdateMeeting(state, base + 200, 'hub', 'mgr');
  const attempts = [send(stale), send({ ...stale, phase: 'ended' }), sync([], late)];
  gate.resolve();
  assert.equal(await publishing, true);
  assert.deepEqual(await Promise.all(attempts), [false, false, false]);
  assert.equal(await sync([a], late), false);
  assert.equal(await sync([a]), false, 'unversioned schedule is not proof of cancellation');
  assert.equal(await send(stale), false);
  assert.equal(lv.meetingState.meetingId, 'b');
  assert.equal(views.length, 2);
  assert.ok(views[1].sequence > views[0].sequence);
  const params = views[1].liveViewData.primary.clickAction.parameters;
  assert.equal(JSON.parse(parseLiveViewOpenRoute(params).routeJson).meetingId, 'b');
  assert.equal(parseLiveViewOpenRoute({ ...params, manager: 'foreign' }).kind, 'none');
  assert.equal(await send({ ...live('b', b.startMs), revision: late }), false);
  assert.equal(await send({ ...live('a', base + 50), revision: lv.reserveMeetingRevision() }), true, 'a recurring ID with a fresh start is a new occurrence');
});

test('a newer authoritative cancellation restores the displaced live meeting, not a delayed callback', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000), b = meeting('b', base - 5_000);
  const sync = (entries, rev) => lv.syncMeetingsFromSchedule(entries, base, 'hub', 'mgr', rev);
  assert.equal(await sync([a], 1), true);
  assert.equal(await sync([a, b], 3), true);
  assert.equal(await sync([a], 2), false);
  assert.equal(await lv.startOrUpdateMeeting(live('a', a.startMs), base, 'hub', 'mgr'), false);
  assert.equal(lv.meetingState.meetingId, 'b');
  assert.equal(await sync([a], 5), true);
  assert.equal(lv.meetingState.meetingId, 'a');
  assert.equal(await sync([a, b], 4), false);
  assert.equal(await lv.startOrUpdateMeeting(live('b', b.startMs), base, 'hub', 'mgr'), false);
  assert.equal(views.length, 3);
});

test('only a newer live schedule can restore displaced A after shorter B ends', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000), b = { ...meeting('b', base - 5000), endMs: base + 5000 };
  const sync = (items, revision) => lv.syncMeetingsFromSchedule(items, base, 'hub', 'mgr', revision);
  assert.equal(await sync([a], 1), true);
  assert.equal(await sync([a, b], 2), true);
  assert.equal(await lv.startOrUpdateMeeting({ ...live('b', b.startMs), phase: 'ended' }, base, 'hub', 'mgr', 4), true);
  assert.equal(lv.meetingActive, false);
  assert.equal(await sync([a], 3), false);
  assert.equal(await sync([a]), false);
  assert.equal(await lv.startOrUpdateMeeting(live('a', a.startMs), base, 'hub', 'mgr', 6), false);
  assert.equal(await sync([b], 7), false, 'the explicitly ended occurrence is not an overlap');
  assert.equal(await sync([a], 8), true);
  assert.equal(await sync([b], 9), false, 'restoring A does not make B eligible');
  assert.equal(await sync([a, b], 10), true, 'the ended winner cannot mask A');
  assert.equal(lv.meetingState.meetingId, 'a');
  assert.deepEqual(lv.meetingRolloverSchedule.map(item => item.id), ['a']);
});

test('a fresh explicit end for displaced A preserves visible B but disallows later restoration', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000), b = meeting('b', base - 1000);
  const sync = (items, revision) => lv.syncMeetingsFromSchedule(items, base, 'hub', 'mgr', revision);
  const end = (item, rev) => lv.startOrUpdateMeeting({ ...live(item.id, item.startMs), phase: 'ended' }, base, 'hub', 'mgr', rev);
  await sync([a], 1);
  await sync([a, b], 3);
  await end(a, 2);
  assert.equal(lv.meetingRolloverSchedule.length, 2);
  await end(a, 4);
  assert.equal(lv.meetingState.meetingId, 'b');
  assert.deepEqual(lv.meetingRolloverSchedule.map(item => item.id), ['b']);
  assert.equal(await end(b, 5), true);
  assert.equal(await sync([a], 6), false);
  assert.equal(lv.meetingActive, false);
});

test('cancelling pending replacement B fences its delayed schedule without retiring A', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000), b = meeting('b', base - 1000);
  const sync = (items, revision) => lv.syncMeetingsFromSchedule(items, base, 'hub', 'mgr', revision);
  assert.equal(await sync([a], 1), true);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  beforeWant = () => { entered.resolve(); return gate.promise; };
  const replacing = sync([a, b], 2);
  await entered.promise;
  const cancelling = lv.startOrUpdateMeeting({ ...live('b', b.startMs), phase: 'ended' }, base, 'hub', 'mgr', 4);
  gate.resolve();
  await Promise.all([replacing, cancelling]);
  assert.equal(lv.meetingEvents.isFresh(base, 3), false);
  assert.equal(await sync([b], 3), false);
  assert.equal(await sync([b], 5), false);
  assert.equal(lv.meetingState.meetingId, 'a');
  assert.equal(views.length, 1);
  assert.equal(await lv.startOrUpdateMeeting(live('a', a.startMs), base, 'hub', 'mgr', 6), true);
  assert.equal(await sync([meeting('b', base - 500)], 7), true, 'later occurrence of the same series');
});

test('explicit end for displaced meeting A arriving during an in-flight update to B prevents A from being restored', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000), b = meeting('b', base - 5_000);
  const sync = (entries, rev) => lv.syncMeetingsFromSchedule(entries, base, 'hub', 'mgr', rev);
  assert.equal(await sync([a], 1), true);
  assert.equal(await sync([a, b], 2), true);
  assert.equal(lv.meetingState.meetingId, 'b');
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  t.mock.method(globalThis.__wave104, 'update', () => { entered.resolve(); return gate.promise; }, { times: 1 });
  const updatingB = lv.startOrUpdateMeeting({ ...live('b', b.startMs), title: 'B updated' }, base, 'hub', 'mgr', 3);
  await entered.promise;
  // While B's native update is held pending, displaced A receives an explicit end event sampled LATER (base + 1).
  assert.equal(await lv.startOrUpdateMeeting({ ...live('a', a.startMs), phase: 'ended' }, base + 1, 'hub', 'mgr', 4), false);
  gate.resolve();
  assert.equal(await updatingB, true);
  assert.equal(lv.meetingState.meetingId, 'b');
  assert.equal(lv.meetingState.title, 'B updated');
  // Even after B ends, a newer authoritative schedule containing A alone must NOT restore ended A!
  assert.equal(await lv.startOrUpdateMeeting({ ...live('b', b.startMs), phase: 'ended' }, base, 'hub', 'mgr', 5), true);
  assert.equal(await sync([a], 6), false);
  assert.equal(lv.meetingActive, false);
});

test('failed native start, replacement and stop leave the last committed occurrence and revision usable', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000), b = live('b', base - 3_000);
  const send = (state, rev) => lv.startOrUpdateMeeting(state, base, 'hub', 'mgr', rev);
  const fail = () => { throw new Error('unavailable'); };
  t.mock.method(globalThis.__wave104, 'start', fail, { times: 1 });
  assert.equal(await send(a, 1), false);
  assert.equal(await send(a, 1), true);
  t.mock.method(globalThis.__wave104, 'update', fail, { times: 1 });
  assert.equal(await send(b, 3), false);
  assert.equal(await send({ ...a, title: 'Updated A' }, 2), true);
  assert.equal(lv.meetingState.title, 'Updated A');
  t.mock.method(globalThis.__wave104, 'stop', fail, { times: 1 });
  assert.equal(await send({ ...a, phase: 'ended' }, 3), false);
  assert.equal(lv.meetingActive, true);
  assert.equal(await send({ ...a, phase: 'ended' }, 3), true);
  assert.equal(lv.meetingActive, false);
  assert.equal(await send(a, 4), false);
});

test('a resolved LiveViewKit partial failure is not a successful start, update or stop', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000);
  const send = (state, rev) => lv.startOrUpdateMeeting(state, base, 'hub', '', rev);
  for (const method of ['start', 'update', 'stop']) {
    t.mock.method(globalThis.__wave104, method, () => ({ resultCode: 4 }), { times: 1 });
  }
  assert.equal(await send(a, 1), false);
  assert.equal(await send(a, 1), true);
  assert.equal(await send(live('b', base - 3000), 2), false);
  assert.equal(lv.meetingState.meetingId, 'a');
  assert.equal(await send({ ...a, phase: 'ended' }, 2), false);
  assert.equal(lv.meetingActive, true);
  assert.equal(await send({ ...a, phase: 'ended' }, 2), true);
});

test('successful cleanup retry commits a failed calendar clear before rearming rollover', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000);
  assert.equal(await lv.syncMeetingsFromSchedule([a], base, 'hub', '', 1), true);
  t.mock.method(globalThis.__wave104, 'stop', () => { throw new Error('unavailable'); }, { times: 1 });
  assert.equal(await lv.syncMeetingsFromSchedule([], base, 'hub', '', 3), false);
  assert.equal(lv.meetingEvents.isFresh(base, 2), true);
  await lv.runMeetingCleanupRetry(lv.meetingCleanupRetryEpoch);
  assert.equal(lv.meetingActive, false);
  assert.equal(lv.meetingEvents.isFresh(base, 2), false);
  assert.deepEqual(lv.meetingRolloverSchedule, []);
  assert.equal(lv.meetingRolloverWakeTimer, -1);
  assert.equal(await lv.startOrUpdateMeeting(live('a', a.startMs), base, 'hub'), false);
});

test('a queued direct callback cannot republish the occurrence retired by a suspended stop', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000);
  const send = state => lv.startOrUpdateMeeting(state, base, 'hub');
  await send(a);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  t.mock.method(globalThis.__wave104, 'stop', () => { entered.resolve(); return gate.promise; });
  const stopping = send({ ...a, phase: 'ended' });
  await entered.promise;
  const queued = send(a);
  gate.resolve();
  assert.deepEqual(await Promise.all([stopping, queued]), [true, false]);
  assert.equal(lv.meetingActive, false);
  assert.equal(views.length, 1);
});

test('a matching end cancels a pending initial Want without publishing or stopping a different meeting', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  beforeWant = () => { entered.resolve(); return gate.promise; };
  const starting = lv.startOrUpdateMeeting(a, base, 'hub');
  await entered.promise;
  const ending = lv.startOrUpdateMeeting({ ...a, phase: 'ended' }, base, 'hub');
  gate.resolve();
  assert.deepEqual(await Promise.all([starting, ending]), [false, true]);
  assert.equal(views.length, 0);
  assert.equal(lv.meetingActive, false);
});

test('a superseded native start cannot reinstall rollover or retain ownership after stop', async t => {
  const lv = controller(t);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  t.mock.method(globalThis.__wave104, 'start', () => { entered.resolve(); return gate.promise; });
  const starting = lv.syncMeetingsFromSchedule([meeting('a', base - 100)], base, 'hub', '', 1);
  await entered.promise;
  const stopping = lv.stopMeeting('hub');
  gate.resolve();
  await Promise.all([starting, stopping]);
  assert.equal(lv.meetingActive, false);
  assert.deepEqual(lv.meetingRolloverSchedule, []);
  assert.equal(await lv.syncMeetingsFromSchedule([], base, 'other', '', 2), true);
  assert.equal(lv.meetingEvents.isFresh(base, 2), false);
});

test('foreign empty schedules and empty direct states cannot retire an owner or lose its rollover', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 30_000);
  const send = (state, rev) => lv.startOrUpdateMeeting(state, base, 'hub', 'mgr', rev);
  await lv.syncMeetingsFromSchedule([a], base, 'hub', 'mgr', 1);
  for (const [owner, manager] of [['other', 'mgr'], ['hub', 'other']]) {
    await lv.syncMeetingsFromSchedule([], base, owner, manager, 10);
    await lv.startOrUpdateMeeting({ phase: 'none', meetingId: '', startsAtMs: 0 }, base, owner, manager, 11);
    assert.equal(lv.meetingState.meetingId, 'a');
    assert.equal(lv.meetingRolloverSchedule[0].id, 'a');
  }
  assert.equal(await send(live('a', a.startMs), 2), true);
  assert.equal(await send({ ...live('a', a.startMs), phase: 'ended' }, 3), true);
  assert.equal(lv.meetingActive, false);
});

test('future retirements cannot poison live occurrences or other owners on chronological eviction', () => {
  const fence = new MeetingEventFence();
  fence.accept('hub', 'future', base + 90_000, false, base, 1);
  for (let i = 0; i < 129; i++) {
    assert.equal(fence.accept('hub', `m${i}`, base - 5000 + i, false, base, i + 2), true);
  }
  assert.equal(fence.isRetired('hub', 'future', base + 90_000), true);
  assert.equal(fence.accept('hub', 'live', base - 10, false, base, 131), true);
  assert.equal(fence.accept('other', 'live', base - 30_000, false, base, 132), true);
  assert.equal(fence.accept('hub', '', 0, true, base, 133), false);
  assert.equal(fence.accept('other', 'live', base - 30_000, true, base, 133), true);
});

test('direct events and calendar requests share a sequence independent of wall-clock rollback', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000);
  const oldRequest = lv.reserveMeetingRevision();
  assert.equal(await lv.startOrUpdateMeeting(a, base, 'hub'), true);
  assert.equal(await lv.syncMeetingsFromSchedule([], base + 900, 'hub', '', oldRequest), false);
  assert.equal(await lv.startOrUpdateMeeting({ ...a, title: 'Still live' }, base - 1000, 'hub'), true);
  assert.equal(lv.meetingState.title, 'Still live');
  assert.equal(lv.meetingEvents.isFresh(base - 1), false, 'rollback never lowers the wall-clock watermark');
  assert.equal(await lv.syncMeetingsFromSchedule([meeting('b', base - 100)], base, 'hub', '', 20), true);
  assert.equal(lv.reserveMeetingRevision(), 21);
});

test('a rollback or stale revision cannot defer same-occurrence lock redaction', async t => {
  const lv = controller(t);
  const a = live('a', base - 30_000);
  for (const downgrade of [{ locked: true }, { redacted: true }, { lockScreenRedacted: true }]) {
    const rev = lv.reserveMeetingRevision();
    assert.equal(await lv.startOrUpdateMeeting(a, base, 'hub', 'mgr', rev), true);
    assert.match(JSON.stringify(views.at(-1)), /Private planning/);
    assert.equal(await lv.startOrUpdateMeeting({ ...a, ...downgrade }, base - 5000, 'hub', 'mgr', rev), false);
    assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning/);
    assert.equal(lv.meetingState.lockDetails, false);
  }
  assert.equal(await lv.startOrUpdateMeeting(a, base, 'hub', 'mgr'), true);
  await lv.startOrUpdateMeeting({ ...a, locked: true }, base - 3000, 'hub', 'mgr');
  assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning/);
});

for (const stage of ['queued', 'want', 'native']) {
  test(`a stale direct privacy downgrade redacts the initial ${stage} publish`, async t => {
    const lv = controller(t);
    const a = live('a', base - 3000);
    const gate = Promise.withResolvers(), entered = Promise.withResolvers();
    const suspend = () => { entered.resolve(); return gate.promise; };
    if (stage === 'want') beforeWant = suspend;
    if (stage === 'native') t.mock.method(globalThis.__wave104, 'start', view => { views.push(view); return suspend(); });
    const publishing = lv.startOrUpdateMeeting(a, base, 'hub', 'mgr', 4);
    if (stage !== 'queued') await entered.promise;
    const downgrade = stage === 'native' ? { redacted: true } : { locked: true };
    const stale = lv.startOrUpdateMeeting({ ...a, ...downgrade }, base - 100, 'hub', 'mgr', stage === 'want' ? 4 : 3);
    gate.resolve();
    assert.deepEqual(await Promise.all([publishing, stale]), [true, false]);
    assert.equal(views.length, stage === 'native' ? 2 : 1);
    assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning/);
    assert.equal(lv.meetingState.lockDetails, false);
    assert.equal(lv.publishedMeetingRawLockDetails, false);
  });
}

test('a stale downgrade still finds the native IPC after another intent replaces the pending slot', async t => {
  const lv = controller(t);
  const a = live('a', base - 3000);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  t.mock.method(globalThis.__wave104, 'start', () => { entered.resolve(); return gate.promise; }, { times: 1 });
  const stop = t.mock.method(globalThis.__wave104, 'stop');
  const starting = lv.startOrUpdateMeeting(a, base, 'hub', 'mgr', 3);
  await entered.promise;
  const next = lv.startOrUpdateMeeting(live('b', base - 1000), base, 'hub', 'mgr', 4);
  const stale = lv.startOrUpdateMeeting({ ...a, locked: true }, base, 'hub', 'mgr', 2);
  gate.resolve();
  assert.deepEqual(await Promise.all([starting, next, stale]), [false, true, false]);
  assert.equal(stop.mock.callCount(), 1, 'tear down the superseded raw surface before starting B');
  assert.equal(lv.meetingState.meetingId, 'b');
});

test('a stale direct lock for timer-selected B stops an exposed rollover IPC', async t => {
  const lv = controller(t);
  let now = base;
  t.mock.method(Date, 'now', () => now);
  const a = meeting('a', base - 3000), b = meeting('b', base + 1000);
  await lv.syncMeetingsFromSchedule([a, b], base, 'hub', 'mgr', 4);
  const gate = Promise.withResolvers(), entered = Promise.withResolvers();
  t.mock.method(globalThis.__wave104, 'update', () => { entered.resolve(); return gate.promise; });
  const stop = t.mock.method(globalThis.__wave104, 'stop');
  now += 1500;
  const rollover = lv.runMeetingBoundaryReconcile(lv.meetingBoundaryEpoch, 'hub', 'a', a.startMs);
  await entered.promise;
  const stale = lv.startOrUpdateMeeting({ ...live('b', b.startMs), locked: true }, now, 'hub', 'mgr', 3);
  gate.resolve();
  await Promise.all([stale, rollover]);
  assert.equal(stop.mock.callCount(), 1);
  assert.equal(lv.meetingActive, false);
});

test('a failed replacement cannot prevent a fresh revocation of the still-visible meeting', async t => {
  const lv = controller(t);
  const a = meeting('a', base - 3000), b = meeting('b', base - 1000);
  assert.equal(await lv.syncMeetingsFromSchedule([a], base, 'hub', 'mgr', 1), true);
  rejectUpdates = true;
  try { assert.equal(await lv.syncMeetingsFromSchedule([b], base, 'hub', 'mgr', 2), false); }
  finally { rejectUpdates = false; }
  assert.match(JSON.stringify(views.at(-1)), /Private planning/);
  await lv.syncMeetingsFromSchedule([{ ...a, isPrivate: true }], base, 'hub', 'mgr', 3);
  assert.doesNotMatch(JSON.stringify(views.at(-1)), /Private planning/);
});

test('background push lock flag persists through the same owner’s local session fallback', async t => {
  const lv = controller(t);
  const fleet = { phase: 'working', working: 1, items: [{ id: 'mac/task', kind: 'working', title: 'Private planning' }] };
  const model = { profile: { id: 'hub', manager: 'mgr' }, machineName: () => 'mac', assistantReplyWorking: () => false,
    sessions: [{ kind: 'session', id: 'task', machine: 'mac', state: 'working', title: 'Private planning', data: () => ({}) }] };
  const parsed = parsePushPayload('BACKGROUND', { data: JSON.stringify({ locked: true, data: { fleet } }) });
  await lv.receiveFleetEvent(model, parsed.fleet, base);
  await lv.syncFromModel(model, base + 61000);
  await lv.setLockDetails(true);
  assert.doesNotMatch(JSON.stringify(views), /Private planning/);
  await lv.receiveFleetEvent(model, { locked: false, fleet }, base + 122000);
  assert.match(JSON.stringify(views.at(-1)), /Private planning/);
});

test('locked projections allow only counts, time, phase and safe action indicators, even with details opted in', async t => {
  const lv = controller(t);
  const privateText = 'Private planning participant@example.com transcript snippet confirm transfer';
  const params = { lockDetails: true, meetingTitle: privateText, statusLabel: privateText, subtitle: privateText,
    command: privateText, title: privateText, item0: privateText, topic: privateText, status: privateText, meetingPhase: 'upcoming',
    mode: 'meeting', phase: 'upcoming', working: '8', needsYou: '2', autoJoin: '1', targetEpochMs: String(base) };
  for (const mask of [{ locked: true }, { lockScreenRedacted: true }]) {
    const projected = parseLockScreenState({ ...params, ...mask });
    assert.equal(projected.redacted, true);
    assert.equal(projected.autoJoin, true);
    assert.equal(projected.targetEpochMs, base);
    assert.equal(projected.pendingCount, 2);
    assert.equal(projected.canApproveOnLockScreen, false);
    const card = new CardAbility().onRender({ ...params, ...mask }).storage;
    assert.equal(card.get('working'), '8');
    assert.equal(card.get('autoJoin'), '1');
    await lv.startOrUpdateMeeting({ ...live('item', base - 4000), ...mask, title: privateText }, base, 'hub', 'mgr');
    assert.doesNotMatch(JSON.stringify([projected, [...card], views.at(-1)]), /planning|participant@|snippet|transfer/);
  }
  let storage;
  new LockAbility().onSessionCreate({ parameters: params }, { loadContent: (_, value) => { storage = value; } });
  const raw = storage.get('lockScreenStateJson');
  assert.doesNotMatch(raw, /planning|participant@|snippet|transfer/);
  assert.equal(parseLockScreenState(JSON.parse(raw)).redacted, true);
  await lv.receiveFleetEvent({ profile: { id: 'hub', manager: 'mgr' } }, { locked: true, fleet: {
    phase: 'needsYou', needsYou: 1, items: [{ id: 'mac/one', kind: 'permission', title: privateText, detail: privateText }]
  } }, base);
  assert.doesNotMatch(JSON.stringify(views.at(-1)), /planning|participant@|snippet|transfer/);
});

// Execute the FormKit router methods, not just an independently assembled URI.
function launch(form, method, args, extra) {
  const source = readFileSync(new URL(`../entry/src/main/ets/widget/pages/${form}.ets`, import.meta.url), 'utf8');
  const methods = source.slice(source.indexOf('  private '), source.search(/^  (?:@Builder|build\()/m));
  let posted;
  const Card = new Function('widgetRouteParams', 'postCardAction', stripTypeScriptTypes(`class Card {\n${methods}\n}`) + '\nreturn Card;')(
    widgetRouteParams, (_, action) => { posted = action; });
  Object.assign(new Card(), { profileId: 'hub', managerId: 'mgr', topAgentProfile: 'hub', topAgentManager: 'mgr', ...extra })[method](...args);
  assert.equal(posted.abilityName, 'EntryAbility');
  return posted.params;
}

test('all five cards preserve scoped routes through cold and warm Want ingestion', () => {
  for (const [form, method, args, extra, dest] of [
    ['AgentsPulseWidget', 'openTopAgent', [], { topAgentMachine: 'mac', topAgentSession: 's/1' }, 'session'],
    ['PersonaWidgetCard', 'openRoute', ['hero'], { nextMeetingPhase: 'live', nextMeetingId: 'm-1' }, 'meetings'],
    ['QuickRecordWidget', 'launchAction', ['recording', true], {}, 'recording'],
    ['TodosInteractiveWidget', 'openTodo', ['t-1'], {}, 'todos'],
    ['UsageComputersWidget', 'openDestination', ['machines'], {}, 'machines']
  ]) {
    const params = launch(form, method, args, extra);
    for (const action of [undefined, 'ohos.want.action.home']) {
      const route = JSON.parse(encodeHomeShortcutRoute(parseHomeLaunchWant(action, params, [], () => true)));
      assert.deepEqual([route.dest, route.profile, route.manager], [dest, 'hub', 'mgr']);
      const deep = parseXiaoYiWant(params.personaCardUri, {});
      assert.equal(deep.dest, route.dest);
      assert.equal(deep.manager, route.manager);
      assert.equal(deep.todoId, route.todoId || '');
      if (dest === 'session') assert.equal(route.session, 's/1');
      if (dest === 'meetings') assert.equal(route.meetingId, 'm-1');
      if (dest === 'todos') assert.equal(route.todoId, 't-1');
      if (dest === 'recording') {
        assert.equal(route.autoStart, true);
        assert.equal(deep.autoStart, false);
      }
    }
  }
});

test('a copied Quick Record form identity authorizes navigation only, never capture', () => {
  const shortcuts = new NativeHomeShortcutsController();
  const context = { applicationInfo: { name: 'self' } };
  mirror.set('form_names', JSON.stringify({ desktop: 'QuickRecordWidget' }));
  mirror.set('form_ids', '["desktop"]');
  const posted = launch('QuickRecordWidget', 'launchAction', ['recording', true], {});
  for (const caller of [undefined, '', 'other', 'self']) {
    const params = { ...posted, form_identity: 'desktop', 'ohos.aafwk.param.callerBundleName': caller };
    const route = parseHomeLaunchWant('', params, [], () => shortcuts.verifiedQuickRecordLaunch(context, '', params));
    assert.equal(route.dest, 'recording');
    assert.equal(route.autoStart, caller === 'self');
  }
});

test('reserved card aliases agree before XiaoYi, FormKit or LiveViewKit can dispatch', () => {
  const widget = 'persona://open/widget/PersonaWidgetCard?dest=meetings';
  const liveUri = 'persona://open/liveview?dest=agents';
  const generic = 'persona://open?dest=assistant';
  for (const [first, second] of [[generic, widget], [liveUri, widget], [widget, generic], [widget, liveUri],
    [generic, 'PERSONA://OPEN//LIVEVIEW?dest=unknown']]) {
    assert.equal(parseXiaoYiWant(first, { personaXiaoYiUri: second }), undefined);
    for (const key of ['uri', 'deep_link', 'personaCardUri']) {
      const params = { [key]: first, personaXiaoYiUri: second };
      assert.equal(parseXiaoYiWant('', params), undefined);
      assert.equal(parseHomeLaunchWant('', params), undefined);
      assert.equal(parseLiveViewOpenRoute(params).kind, 'none');
    }
  }
  assert.equal(parseHomeLaunchWant('', { personaCardUri: widget }, [], undefined, generic), undefined);
  assert.equal(parseLiveViewOpenRoute({ personaCardUri: liveUri }, generic).kind, 'none');
  assert.equal(parseLiveViewOpenRoute({ dest: 'meetings' }, liveUri).kind, 'none');
  assert.equal(parseLiveViewOpenRoute({ dest: 'meetings', personaXiaoYiUri: liveUri }).kind, 'none');
  assert.equal(JSON.parse(parseLiveViewOpenRoute({}, liveUri).routeJson).dest, 'agents');
  assert.equal(parseXiaoYiWant(widget, { personaXiaoYiUri: widget }).dest, 'meetings');
  assert.equal(parseXiaoYiWant('', { personaXiaoYiUri: liveUri }).dest, 'agents');
});

test('native occurrence identifiers survive round trips without admitting arbitrary emails', () => {
  const event = '3/42@1797897600000';
  const route = parseHomeLaunchWant('', widgetRouteParams('TodosInteractiveWidget', 'meetings', 'hub', 'mgr', event));
  assert.equal(route.meetingId, event);
  const fallback = parseHomeLaunchWant('', widgetRouteParams('PersonaWidgetCard', 'meetings', 'hub', 'mgr', 'participant@example.com'));
  assert.deepEqual([fallback.meetingId, fallback.profile, fallback.manager], ['', 'hub', 'mgr']);
});

test('foreign, malformed, ambiguous, unowned and credential-bearing routes fail closed', () => {
  const widget = 'persona://open/widget/PersonaWidgetCard?dest=meetings';
  const liveUri = 'persona://open/liveview?dest=meetings';
  for (const suffix of ['&dest=agents', '&profile=%ZZ', '&manager=m', '&profile=hub&profile=other', '&token=x',
    '&profile=hub%0A', '&profile=hub%2526token%253Dx', '&profile=sk-abcdefghijk', '&profile=u%40example.com',
    '&machine=mac', '&meetingId=one', '&profile=hub&meetingId=..%2Fprivate', '#dest=session', '&autoStart=1']) {
    assert.equal(parseHomeLaunchWant('', { personaCardUri: widget + suffix }), undefined, suffix);
    assert.equal(parseLiveViewOpenRoute({ personaCardUri: liveUri + suffix }).kind, 'none', suffix);
    assert.equal(parseXiaoYiWant(widget + suffix, { personaDest: 'assistant' }), undefined);
  }
  for (const uri of ['https://widget/PersonaWidgetCard?dest=meetings', 'persona://open/widget/Fake?dest=agents',
    'persona://open/widget/QuickRecordWidget?dest=machines', 'persona://open/liveview@other?dest=agents', 'persona://open?dest=agents',
    'persona://open/liveview?dest=share', 'persona://open/widget/liveview?dest=meetings', 'persona://open/widget/AgentsPulseWidget?dest=session']) {
    assert.equal(parseCardUri(uri, 'widget'), undefined);
    assert.equal(parseCardUri(uri, 'liveview'), undefined);
  }
  assert.equal(parseHomeLaunchWant('', { personaCardUri: widget, personaWidgetDest: 'recording' }), undefined);
  assert.equal(parseLiveViewOpenRoute({ dest: 'agents', uri: 'https://other.invalid' }).kind, 'none');
  assert.equal(buildCardUri('liveview', { dest: 'meetings', profile: 'token=hidden' }), '');
  assert.equal(buildCardUri('liveview', { dest: 'agents', token: 'hidden' }), 'persona://open/liveview?dest=agents');
});

test('bounded snapshots, form fanout and stale WAL transaction rollback survive a concurrent clear', async () => {
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', JSON.stringify(['__proto__', 'constructor', ...Array.from({ length: 150 }, (_, i) => `form-${i}`)]));
  const cards = buildWidgetCardsSnapshot({ profileId: 'hub', managerId: 'mgr', nowMs: base });
  const summary = buildWidgetSnapshot({ workingCount: 9, updatedAt: base });
  await syncWidgetSnapshot({}, summary, { ...cards, arbitrary: 'must not persist' });
  assert.equal(updates.length, WIDGET_FORM_LIMIT);
  assert.ok(updates.every(row => row.id.startsWith('form-')));
  assert.doesNotMatch(rows.get('cards_snapshot'), /must not persist/);
  await assert.rejects(widgetSharedStore.putMany({}, { snapshot: 'x'.repeat(WIDGET_VALUE_LIMIT + 1) }), /too_large/);
  const entered = Promise.withResolvers(), gate = Promise.withResolvers();
  beforeWrite = () => { beforeWrite = undefined; entered.resolve(); return gate.promise; };
  const stale = syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 99 }), cards);
  await entered.promise;
  const clear = clearWidgetSnapshot({}, 'hub');
  gate.resolve();
  await Promise.all([stale, clear]);
  assert.equal(JSON.parse(rows.get('snapshot')).workingCount, 0);
  assert.equal(mirror.get('snapshot'), rows.get('snapshot'));
  assert.equal(JSON.parse(mirror.get('cards_snapshot')).profileId, '');
  assert.ok(!updates.some(row => row.data.workingCount === 99));
  assert.equal(updates.at(-1).data.workingCount, 0);
});

test('a committed WAL clear retries only transient empty bindings until delivered or permanently removed', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', JSON.stringify(['ok', 'busy', 'gone', 'removed']));
  await syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 9 }), buildWidgetCardsSnapshot({ profileId: 'old' }));
  const attempts = [];
  t.mock.method(globalThis.__wave104, 'updateForm', (id, data) => {
    attempts.push(id);
    const count = attempts.filter(value => value === id).length;
    if (id === 'gone' || (id === 'removed' && count > 1)) throw { code: 16501001 };
    if (id === 'removed' || (id === 'busy' && count < 3)) throw { code: 16500050 };
    updates.push({ id, data });
  });
  await clearWidgetSnapshot({}, 'old');
  assert.equal(JSON.parse(rows.get('cards_snapshot')).profileId, '');
  assert.notEqual(mirror.get('widget_clear_pending'), '1');
  assert.deepEqual(JSON.parse(rows.get('form_ids')), ['ok', 'busy', 'removed']);
  assert.equal(updates.findLast(row => row.id === 'busy').data.profileId, 'old');
  for (const delay of [1000, 2000, 30000]) {
    t.mock.timers.tick(delay);
    await new Promise(resolve => setImmediate(resolve));
  }
  assert.deepEqual(attempts, ['ok', 'busy', 'gone', 'removed', 'busy', 'removed', 'busy']);
  assert.deepEqual(JSON.parse(rows.get('form_ids')), ['ok', 'busy']);
  assert.equal(updates.at(-1).data.profileId, '');
  assert.equal(updates.at(-1).data.workingCount, 0);
});

test('an old empty-binding retry cannot clear a replacement owner', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', '["desktop"]');
  const sync = owner => syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 1 }), buildWidgetCardsSnapshot({ profileId: owner }));
  await sync('old');
  t.mock.method(globalThis.__wave104, 'updateForm', () => { throw { code: 16500050 }; }, { times: 1 });
  await clearWidgetSnapshot({}, 'old');
  await sync('new');
  t.mock.timers.tick(30000);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(updates.map(row => row.data.profileId), ['old', 'new']);
});

test('clear retries survive a failed replacement only on forms still displaying the old owner', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', '["replaced","busy"]');
  const sync = owner => syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 1 }), buildWidgetCardsSnapshot({ profileId: owner }));
  await sync('old');
  let clearing = true;
  t.mock.method(globalThis.__wave104, 'updateForm', (id, data) => {
    if (clearing || (data.profileId === 'new' && id === 'busy')) throw { code: 16500050 };
    updates.push({ id, data });
  });
  await clearWidgetSnapshot({}, 'old');
  clearing = false;
  await sync('new');
  t.mock.timers.tick(1000);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(updates.slice(2).map(row => [row.id, row.data.profileId]), [['replaced', 'new'], ['busy', '']]);
  assert.equal(JSON.parse(rows.get('cards_snapshot')).profileId, 'new');
});

test('a clear superseded before deliver still retries blanking any form whose replacement update transiently fails', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] });
  rows.clear(); mirror.clear(); updates.length = 0;
  rows.set('form_ids', '["replaced","busy"]');
  const sync = owner => syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 1 }), buildWidgetCardsSnapshot({ profileId: owner }));
  await sync('old');
  let failBusyNew = true;
  t.mock.method(globalThis.__wave104, 'updateForm', (id, data) => {
    if (failBusyNew && data.profileId === 'new' && id === 'busy') throw { code: 16500050 };
    updates.push({ id, data });
  });
  // Fire clear and immediately supersede it with sync('new') before clear's prepareWidgetBatch settles.
  const clearing = clearWidgetSnapshot({}, 'old');
  const replacing = sync('new');
  await Promise.all([clearing, replacing]);
  failBusyNew = false;
  t.mock.timers.tick(1000);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(updates.slice(2).map(row => [row.id, row.data.profileId]), [['replaced', 'new'], ['busy', '']]);
});

test('a failed clear suppresses the stale mirror and WAL snapshots until a fresh owner commits', async () => {
  const cards = buildWidgetCardsSnapshot({ profileId: 'old', nowMs: base });
  await syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 4 }), cards);
  widgetSharedStore.resetForTests();
  failOpen = true;
  try { await clearWidgetSnapshot({}, 'old'); } finally { failOpen = false; }
  assert.equal(widgetSharedStore.readSyncMirror({}, 'cards_snapshot'), '');
  assert.equal((await widgetSharedStore.getMany({}, ['cards_snapshot'])).cards_snapshot, '');
  await syncWidgetSnapshot({}, buildWidgetSnapshot({ workingCount: 2 }), buildWidgetCardsSnapshot({ profileId: 'new' }));
  assert.equal(JSON.parse(widgetSharedStore.readSyncMirror({}, 'cards_snapshot')).profileId, 'new');
});
