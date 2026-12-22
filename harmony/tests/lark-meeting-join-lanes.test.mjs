import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('.ets') && specifier === '../platform/HubTransport') {
      return { url: 'lmj-lanes:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'lmj-lanes:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export class HttpFailure extends Error {
          constructor(status = 0, code = 'failed', resultUnknown = false, resultPending = false, userMessage = '') {
            super(code);
            this.status = status; this.code = code; this.userMessage = userMessage;
          }
        }`
      };
    }
    if (!url.endsWith('.ets')) return next(url, context);
    const cleaned = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
    return { format: 'module', source: stripTypeScriptTypes(cleaned, { mode: 'transform' }), shortCircuit: true };
  }
});

const { LarkMeetingJoinModel } = await import('../entry/src/main/ets/models/LarkMeetingJoinModel.ets');

function makeModel(scope, call) {
  return {
    connected: true,
    features: ['lark_meeting_join'],
    scope: () => scope,
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === scope,
    repo: () => ({ call })
  };
}

test('LarkMeetingJoinModel keeps refreshUpcoming and join on independent lanes without sticking loadingUpcoming/joining or dropping join result', async () => {
  const jm = new LarkMeetingJoinModel();

  let upcomingCalls = 0;
  let upcoming1Started;
  let releaseUpcoming1;
  let joinStarted;
  let releaseJoin;
  const upcoming1InFlight = new Promise((resolve) => { upcoming1Started = resolve; });
  const upcoming1Gate = new Promise((resolve) => { releaseUpcoming1 = resolve; });
  const joinInFlight = new Promise((resolve) => { joinStarted = resolve; });
  const joinGate = new Promise((resolve) => { releaseJoin = resolve; });

  const client = makeModel('hub-1:default', async (path, method) => {
    if (method === 'GET' && path.includes('/upcoming')) {
      upcomingCalls++;
      if (upcomingCalls === 1) {
        upcoming1Started();
        await upcoming1Gate;
      }
      return {
        calendar: 'ready',
        events: [{ event_id: 'ev-1', title: 'Standup', meeting_no: '123456789', in_progress: true, is_organizer: true, private: false }]
      };
    }
    if (method === 'POST' && path.endsWith('/join')) {
      joinStarted();
      await joinGate;
      return { recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
    }
    return {};
  });

  const upcoming1 = jm.refreshUpcoming(client);
  await upcoming1InFlight;
  assert.equal(jm.loadingUpcoming, true);

  const join1 = jm.join(client, '123456789');
  await joinInFlight;
  assert.equal(jm.joining, true);

  // First refreshUpcoming completes while join is still in flight.
  releaseUpcoming1();
  await upcoming1;
  assert.equal(jm.loadingUpcoming, false, 'loadingUpcoming must clear even though join() started concurrently');
  assert.equal(jm.upcoming.length, 1);

  // Another refreshUpcoming runs while join is still in flight.
  await jm.refreshUpcoming(client);
  assert.equal(jm.loadingUpcoming, false);

  // Join finishes after the overlapping refreshUpcoming.
  releaseJoin();
  const result = await join1;
  assert.equal(result?.recordingId, 'rec-1', 'concurrent refreshUpcoming must not discard active join() result');
  assert.equal(jm.activeJoin?.recordingId, 'rec-1');
  assert.equal(jm.joining, false, 'joining must clear even after overlapping refreshUpcoming');
});

test('LarkMeetingJoinModel cancelWait is not broken by refreshUpcoming and fences stale pollOnce responses', async () => {
  const jm = new LarkMeetingJoinModel();

  let pollStarted;
  let releasePoll;
  let cancelStarted;
  let releaseCancel;
  const pollInFlight = new Promise((resolve) => { pollStarted = resolve; });
  const pollGate = new Promise((resolve) => { releasePoll = resolve; });
  const cancelInFlight = new Promise((resolve) => { cancelStarted = resolve; });
  const cancelGate = new Promise((resolve) => { releaseCancel = resolve; });

  const client = makeModel('hub-1:default', async (path, method) => {
    if (method === 'POST' && path.endsWith('/join')) {
      return { recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
    }
    if (method === 'GET' && path.includes('/upcoming')) {
      return { calendar: 'ready', events: [] };
    }
    if (method === 'GET' && path.includes('/rec-1')) {
      pollStarted();
      await pollGate;
      return { recording_id: 'rec-1', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
    }
    if (method === 'POST' && path.endsWith('/stop')) {
      cancelStarted();
      await cancelGate;
      return { ok: true };
    }
    return {};
  });

  await jm.join(client, '123456789');
  assert.equal(jm.activeJoin?.state, 'waiting');

  const stalePoll = jm.pollOnce(client);
  await pollInFlight;

  const cancel = jm.cancelWait(client);
  await cancelInFlight;
  assert.equal(jm.cancelling, true);

  // Overlapping refreshUpcoming while cancelWait is in flight.
  await jm.refreshUpcoming(client);

  releaseCancel();
  assert.equal(await cancel, true, 'concurrent refreshUpcoming must not drop cancelWait()');
  assert.equal(jm.cancelling, false, 'cancelling flag must clear after cancelWait()');
  assert.equal(jm.activeJoin?.state, 'cancelled');

  // Stale poll started before cancelWait resolves late.
  releasePoll();
  await stalePoll;
  assert.equal(jm.activeJoin?.state, 'cancelled', 'stale pollOnce started before cancelWait must not revert cancelled state');
});

test('LarkMeetingJoinModel resets stale upcoming, activeJoin, and grantLink when switching Hubs', async () => {
  const jm = new LarkMeetingJoinModel();

  const hubA = makeModel('hub-a:default', async (path, method) => {
    if (method === 'GET' && path.includes('/upcoming')) {
      return {
        calendar: 'needs_grant',
        grant_pending: true,
        grant_link: 'https://open.feishu.cn/grant/a',
        events: [{ event_id: 'ev-a', title: 'Hub A Meeting', meeting_no: '111222333', in_progress: false, is_organizer: true, private: false }]
      };
    }
    if (method === 'POST' && path.endsWith('/join')) {
      return { recording_id: 'rec-a', state: 'waiting', reason: '', message: '', retryable: false, action: 'none' };
    }
    return {};
  });

  const hubB = makeModel('hub-b:default', async (path, method) => {
    if (method === 'GET' && path.includes('/upcoming')) {
      throw new Error('network_error');
    }
    return {};
  });

  await jm.refreshUpcoming(hubA);
  await jm.join(hubA, '111222333');
  assert.equal(jm.upcoming.length, 1);
  assert.equal(jm.activeJoin?.recordingId, 'rec-a');
  assert.equal(jm.grantLink, 'https://open.feishu.cn/grant/a');

  await jm.refreshUpcoming(hubB);
  assert.deepEqual(jm.upcoming, [], 'switching to Hub B must clear Hub A upcoming meetings');
  assert.equal(jm.activeJoin, null, 'switching to Hub B must clear Hub A activeJoin');
  assert.equal(jm.grantLink, '', 'switching to Hub B must clear Hub A grantLink');
});
