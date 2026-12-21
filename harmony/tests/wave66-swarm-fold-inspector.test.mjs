import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === '@kit.ArkTS') {
      return { url: 'data:text/javascript,export const util={generateRandomUUID:()=>"w66-uuid"};', shortCircuit: true };
    }
    if (specifier === '@kit.PerformanceAnalysisKit') {
      return { url: 'data:text/javascript,export const hilog={info:()=>{},warn:()=>{},error:()=>{},debug:()=>{}};export default {hilog};', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier === '@ohos.abilityAccessCtrl') {
      return { url: 'data:text/javascript,export default {};', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport') {
      return {
        url:
          'data:text/javascript,' +
          'export class HttpFailure extends Error {' +
          'constructor(status,code="",resultUnknown=false,resultPending=false,userMessage="",requestId="",todoId="",todoTitle="",todoUrl="",rawBody=""){' +
          'super(code||String(status));this.status=status;this.code=code;this.resultUnknown=resultUnknown;this.resultPending=resultPending;this.userMessage=userMessage;this.requestId=requestId;this.todoId=todoId;this.todoTitle=todoTitle;this.todoUrl=todoUrl;this.rawBody=rawBody;}' +
          'static requestFailed(m){return new HttpFailure(0,"failed",true,false,m);}}' +
          'export class HubTransport{}export class EndpointConfig{}',
        shortCircuit: true
      };
    }
    if (specifier === '../platform/LocalStore') {
      return { url: 'data:text/javascript,export class LocalStore{};', shortCircuit: true };
    }
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      for (const ext of ['.ts', '.ets']) {
        const candidate = new URL(specifier + ext, context.parentURL);
        if (existsSync(candidate)) {
          return { url: candidate.href, shortCircuit: true };
        }
      }
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8')
        .replace(/@(?:ObservedV2|Observed|ComponentV2|Computed|Require|Param|Event|Local|Trace|Track)\s*/g, '')
        .replace(/@Monitor\([^)]*\)\s*/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return nextLoad(url, context);
  }
});

const swarmMod = await import('../entry/src/main/ets/core/SwarmBoard.ts');
const foldSwarmMod = await import('../entry/src/main/ets/core/SwarmFoldInspector.ts');
const { SwarmBoardModel } = await import('../entry/src/main/ets/models/SwarmBoardModel.ets');
const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { HttpFailure } = await import('../platform/HubTransport');

const readText = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => {
    resolveFn = res;
    rejectFn = rej;
  });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

function createFakeScheduler(startMs = 1_000_000) {
  let nowMs = startMs;
  let nextId = 1;
  const timers = new Map();
  return {
    now: () => nowMs,
    setTimeout(fn, delayMs) {
      const id = nextId++;
      timers.set(id, { id, at: nowMs + delayMs, delayMs, fn });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    pending() {
      return [...timers.values()].sort((a, b) => a.at - b.at || a.id - b.id);
    },
    async advanceBy(ms) {
      const target = nowMs + ms;
      while (true) {
        const next = this.pending()[0];
        if (!next || next.at > target) break;
        nowMs = next.at;
        timers.delete(next.id);
        next.fn();
        await Promise.resolve();
      }
      nowMs = target;
    }
  };
}

function extractMethodBody(src, name) {
  const idx = src.search(new RegExp(`\\b${name}\\s*\\([^)]*\\)\\s*(?::\\s*[^{]+)?\\{`));
  assert.ok(idx >= 0, `method ${name} not found`);
  const braceStart = src.indexOf('{', idx);
  let depth = 0;
  for (let i = braceStart; i < src.length; i += 1) {
    if (src[i] === '{') depth += 1;
    else if (src[i] === '}') {
      depth -= 1;
      if (depth === 0) return src.slice(braceStart + 1, i);
    }
  }
  assert.fail(`unclosed method ${name}`);
}

test('SwarmFoldInspector target resolution & whitespace-safe fallback IDs', () => {
  assert.equal(
    foldSwarmMod.resolveFoldSwarmTarget({
      kind: 'session',
      id: 's-claude',
      session: 's-claude',
      machine: 'm1',
      data: { agent: 'claude', launcher: 'claude-code' }
    }),
    null
  );

  assert.deepEqual(
    foldSwarmMod.resolveFoldSwarmTarget({
      kind: 'session',
      id: 's-agy',
      session: '   ',
      machine: ' m1 ',
      data: { agent: 'agy', launcher: 'antigravity' }
    }),
    { mid: 'm1', sid: 's-agy', assistant: false }
  );

  assert.deepEqual(
    foldSwarmMod.resolveFoldSwarmTarget({
      kind: 'session',
      id: 's-typed',
      session: 's-typed',
      machine: 'm1',
      data: { agent: 'claude', swarm: { present: true, active: true, worker_count: 2, working_count: 1 } }
    }),
    { mid: 'm1', sid: 's-typed', assistant: false }
  );

  assert.deepEqual(
    foldSwarmMod.resolveFoldSwarmTarget({
      kind: 'session',
      id: 's-legacy',
      session: 's-legacy',
      machine: 'm1',
      data: { swarm_workers: [{ name: 'w1', state: 'working' }] }
    }),
    { mid: 'm1', sid: 's-legacy', assistant: false }
  );

  // Explicit typed absence suppresses legacy swarm_workers (P2-03)
  assert.equal(
    swarmMod.extractSwarmFleetSummary({
      swarm: { present: false },
      swarm_workers: [{ name: 'old-worker', state: 'working' }]
    }),
    null
  );
  assert.equal(
    foldSwarmMod.resolveFoldSwarmTarget({
      kind: 'session',
      id: 's-absent-typed',
      session: 's-absent-typed',
      machine: 'm1',
      data: { agent: 'claude', swarm: { present: false }, swarm_workers: [{ name: 'old-worker', state: 'working' }] }
    }),
    null
  );

  // Legacy active parity with server/internal/node/agyswarm/swarm.go:342 (working + waiting > 0)
  const waitingOnly = swarmMod.extractSwarmFleetSummary({
    swarm_workers: [{ name: 'w-wait', state: 'waiting' }]
  });
  assert.equal(waitingOnly?.active, true);
  assert.equal(waitingOnly?.waitingCount, 1);
  assert.equal(waitingOnly?.workingCount, 0);

  const stoppedOnly = swarmMod.extractSwarmFleetSummary({
    swarm_workers: [{ name: 'w-stop', state: 'stopped' }]
  });
  assert.equal(stoppedOnly?.active, false);

  // Assistant conversations accept optional machine_id
  assert.deepEqual(
    foldSwarmMod.resolveFoldSwarmTarget({ kind: 'conversation', id: 'conv-1', session: '  ', machine: '', data: {} }),
    { mid: '', sid: 'conv-1', assistant: true }
  );

  // Session missing machine or missing sid fails closed
  assert.equal(foldSwarmMod.resolveFoldSwarmTarget({ kind: 'session', id: 's1', session: 's1', machine: '', data: { agent: 'agy' } }), null);
  assert.equal(foldSwarmMod.resolveFoldSwarmTarget({ kind: 'conversation', id: '  ', session: '  ', machine: 'm1', data: {} }), null);

  // Member target whitespace-before-fallback (P2-06)
  assert.deepEqual(
    swarmMod.resolveSwarmMemberTarget({ sessionId: '   ', conversationId: 'conv-w', machineId: '   ' }, 'm1'),
    { mid: 'm1', sid: 'conv-w' }
  );
  assert.equal(
    swarmMod.resolveSwarmMemberTarget({ sessionId: '  ', conversationId: '', machineId: 'm2' }, 'm1'),
    null
  );
});

test('nextSwarmPollDelayMs handles active/idle/catchup/backoff and non-finite error counts (P2-04)', () => {
  const base = {
    visible: true,
    connected: true,
    hasTarget: true,
    unavailable: false,
    forbidden: false,
    present: true,
    active: true,
    errorCode: '',
    consecutiveErrors: 0,
    hasMore: false
  };
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs(base), 3000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, active: false }), 12000);
  // NOTE: Model-level hasPendingCatchup prevents tight 500ms loop when latestSeq <= deliveredSeq.
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, hasMore: true }), 500);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, visible: false }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, connected: false }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, hasTarget: false }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, unavailable: true }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, forbidden: true }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, present: false }), -1);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: 0 }), 5000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: -2 }), 5000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: 1.9 }), 5000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: NaN }), 5000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: 2 }), 10000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: 3 }), 20000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: 99 }), 30000);
  assert.equal(foldSwarmMod.nextSwarmPollDelayMs({ ...base, errorCode: 'swarm_load_failed', consecutiveErrors: Infinity }), 5000);
});

test('collectAllFleetSwarmEntries is uncapped (P1-01), deduplicates keys, and digest tracks minimal presence (P1-03)', () => {
  const rows = [];
  for (let i = 1; i <= 8; i += 1) {
    rows.push({
      key: `k-act-${i}`,
      machine: 'm1',
      session: `s-act-${i}`,
      id: `s-act-${i}`,
      title: '   ',
      data: { swarm: { present: true, active: true, worker_count: 3, working_count: 2 } }
    });
  }
  // Duplicate key should be ignored
  rows.push({
    key: 'k-act-1',
    machine: 'm1',
    session: 's-act-1',
    id: 's-act-1',
    title: 'Dup',
    data: { swarm: { present: true, active: true, worker_count: 9, working_count: 9 } }
  });
  // Missing machine should be dropped
  rows.push({
    key: 'k-no-mid',
    machine: '  ',
    session: 's-nomid',
    id: 's-nomid',
    title: 'NoMid',
    data: { swarm: { present: true, active: true, worker_count: 5, working_count: 5 } }
  });
  // Two inactive Swarms
  for (let i = 1; i <= 2; i += 1) {
    rows.push({
      key: `k-idle-${i}`,
      machine: 'm1',
      session: `s-idle-${i}`,
      id: `s-idle-${i}`,
      title: `Idle ${i}`,
      data: { swarm: { present: true, active: false, worker_count: 4, working_count: 0 } }
    });
  }

  const all = foldSwarmMod.collectAllFleetSwarmEntries(rows);
  assert.equal(all.length, 10);
  assert.equal(all[0].title, 's-act-1', 'whitespace title falls back to sid');
  assert.deepEqual(foldSwarmMod.summarizeActiveFleetSwarms(all), {
    activeCount: 8,
    workingCount: 16,
    workerCount: 24
  });

  const capped = foldSwarmMod.collectFleetSwarmEntries(rows);
  assert.equal(capped.length, 6);

  // P1-03: already-eligible candidate transitioning to minimal present/inactive/zero-worker summary without swarm_id
  const emptyCandidate = { kind: 'session', id: 's-agy', session: 's-agy', machine: 'm1', data: { agent: 'antigravity' } };
  const minimalPresent = {
    kind: 'session',
    id: 's-agy',
    session: 's-agy',
    machine: 'm1',
    data: { agent: 'antigravity', swarm: { present: true, active: false, worker_count: 0, working_count: 0 } }
  };
  assert.equal(
    foldSwarmMod.swarmSelectionIdentityKey('scope-a', 1, true, emptyCandidate, false, 1),
    foldSwarmMod.swarmSelectionIdentityKey('scope-a', 1, true, minimalPresent, false, 1),
    'identity key stays stable for same-target summary discovery'
  );
  assert.notEqual(
    foldSwarmMod.swarmSelectionActivityKey(emptyCandidate),
    foldSwarmMod.swarmSelectionActivityKey(minimalPresent),
    'activity key must change when minimal present summary appears'
  );
  assert.notEqual(
    foldSwarmMod.swarmSelectionDigest('scope-a', 1, true, emptyCandidate, false, 1),
    foldSwarmMod.swarmSelectionDigest('scope-a', 1, true, minimalPresent, false, 1)
  );
  assert.notEqual(
    foldSwarmMod.swarmSelectionIdentityKey('scope-a', 1, true, emptyCandidate, false, 1),
    foldSwarmMod.swarmSelectionIdentityKey('scope-a', 1, true, emptyCandidate, false, 2),
    'owner epoch change must change identity key'
  );

  const board = swarmMod.parseSwarmBoard({
    present: true,
    active: true,
    members: [
      { name: 'coordinator', role: 'coordinator', state: 'working' },
      { name: 'w1', role: 'worker', state: 'working' },
      { name: 'w2', role: 'worker', state: 'waiting' },
      { name: 'w3', role: 'worker', state: 'stopped' }
    ],
    messages: []
  });
  assert.equal(
    foldSwarmMod.swarmMemberBreakdownText(board, { working: 'Working', waiting: 'Waiting', stopped: 'Stopped' }),
    '1 Working · 1 Waiting · 1 Stopped'
  );
});

test('SwarmFoldPollController executes full lifecycle, coalescing, backoff, owner-epoch, and terminal matrix', async () => {
  const mkSel = (sid, data = { agent: 'antigravity' }, mid = 'm1') => ({
    kind: 'session',
    id: sid,
    session: sid,
    machine: mid,
    data
  });

  const makeHarness = () => {
    const scheduler = createFakeScheduler(10_000);
    const events = [];
    const requests = [];
    let ctx = {
      ownerEpoch: 1,
      ownerScope: 'hub-1',
      ownerGen: 1,
      connected: true,
      demo: false,
      selection: mkSel('sA')
    };
    let state = {
      unavailable: false,
      forbidden: false,
      present: true,
      active: true,
      errorCode: '',
      consecutiveErrors: 0,
      hasMore: false
    };
    const controller = new foldSwarmMod.SwarmFoldPollController({
      readContext: () => ctx,
      isCurrentOwner: (c) => c.ownerEpoch === ctx.ownerEpoch && c.ownerScope === ctx.ownerScope && c.ownerGen === ctx.ownerGen,
      refresh: (c, target, preferIncremental) => {
        const d = deferred();
        const rec = { ctx: c, target, preferIncremental, ...d };
        requests.push(rec);
        events.push(`refresh:${target.sid}:inc=${preferIncremental}`);
        return d.promise;
      },
      readState: () => state,
      detach: () => events.push('detach'),
      reset: () => events.push('reset')
    }, scheduler);
    return {
      scheduler,
      events,
      requests,
      controller,
      setCtx: (next) => { ctx = { ...ctx, ...next }; },
      setState: (next) => { state = { ...state, ...next }; }
    };
  };

  // 1. Appear on non-Pulse tab -> zero refreshes
  {
    const h = makeHarness();
    h.controller.mount(false);
    assert.equal(h.requests.length, 0);
    // Return to Pulse -> initial full load
    h.controller.setVisible(true);
    assert.equal(h.requests.length, 1);
    assert.equal(h.requests[0].preferIncremental, false);
    h.requests[0].resolve();
    await Promise.resolve();
    // Hide tab -> timer cleared + detach
    assert.equal(h.scheduler.pending().length, 1);
    h.controller.setVisible(false);
    assert.equal(h.scheduler.pending().length, 0);
    assert.deepEqual(h.events.slice(-1), ['detach']);
    // Return same target -> incremental refresh reuses cached cursor
    h.controller.setVisible(true);
    assert.equal(h.requests.length, 2);
    assert.equal(h.requests[1].preferIncremental, true);
    // Change target while hidden -> reset & full refresh on return
    h.controller.setVisible(false);
    h.setCtx({ selection: mkSel('sB') });
    h.controller.onSelectionChanged();
    assert.ok(h.events.includes('reset'));
    h.controller.setVisible(true);
    assert.equal(h.requests.length, 3);
    assert.equal(h.requests[2].target.sid, 'sB');
    assert.equal(h.requests[2].preferIncremental, false);
    // Disappear during in-flight -> no late timer scheduled
    h.controller.dispose();
    h.requests[2].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 0);
  }

  // 2. Disappear with scheduled timer -> zero subsequent requests
  {
    const h = makeHarness();
    h.controller.mount(true);
    h.requests[0].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 1);
    h.controller.dispose();
    await h.scheduler.advanceBy(60_000);
    assert.equal(h.requests.length, 1);
  }

  // 3. A -> B selection race resets A immediately; stale A resolution ignored
  {
    const h = makeHarness();
    h.controller.mount(true);
    const reqA = h.requests[0];
    h.setCtx({ selection: mkSel('sB') });
    h.controller.onSelectionChanged();
    const reqB = h.requests[1];
    assert.equal(reqB.target.sid, 'sB');
    assert.ok(h.events.indexOf('reset') < h.events.indexOf('refresh:sB:inc=false'));
    reqA.resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 0, 'stale A must not schedule timer');
    reqB.resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 1);
  }

  // 4. Same-target metadata churn coalesces during in-flight & respects 500ms floor
  {
    const h = makeHarness();
    h.controller.mount(true);
    const req1 = h.requests[0];
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: true, working_count: 1, worker_count: 2 } }) });
    h.controller.onSelectionChanged();
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: true, working_count: 2, worker_count: 2 } }) });
    h.controller.onSelectionChanged();
    assert.equal(h.requests.length, 1, 'must NOT supersede in-flight request on metadata churn');
    req1.resolve();
    await Promise.resolve();
    assert.equal(h.requests.length, 1, 'must enforce 500ms floor before coalesced follow-up');
    assert.equal(h.scheduler.pending()[0].delayMs, 500);
    await h.scheduler.advanceBy(500);
    assert.equal(h.requests.length, 2);
    assert.equal(h.requests[1].preferIncremental, true);
  }

  // 5. Metadata churn during transient-error backoff preserves retry deadline
  {
    const h = makeHarness();
    h.controller.mount(true);
    h.setState({ errorCode: 'swarm_load_failed', consecutiveErrors: 2 });
    h.requests[0].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending()[0].delayMs, 10_000);
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: true, working_count: 3, worker_count: 3 } }) });
    h.controller.onSelectionChanged();
    await h.scheduler.advanceBy(9_999);
    assert.equal(h.requests.length, 1, 'must preserve 10s error backoff deadline');
    await h.scheduler.advanceBy(1);
    assert.equal(h.requests.length, 2);
  }

  // 6. Confirmed-absent stays stopped on unrelated legacy swarm_workers length churn during in-flight AND settled states,
  //    wakes on genuine minimal present summary (P1-03), and preserves retry deadline after revisit rejection (P2-03).
  {
    const h = makeHarness();
    h.controller.mount(true);
    // Unrelated swarm_workers length change (0 -> 1) while absent request is in flight (typed summary still absent)
    h.setCtx({
      selection: mkSel('sA', { agent: 'antigravity', swarm: { present: false }, swarm_workers: [{ name: 'old', state: 'working' }] })
    });
    h.controller.onSelectionChanged();
    h.setState({ present: false, active: false });
    h.requests[0].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 0, 'unrelated metadata churn during absent request must not reschedule');

    // Also stays stopped when settled and unrelated legacy workers array changes again while typed summary stays absent
    h.setCtx({
      selection: mkSel('sA', {
        agent: 'antigravity',
        swarm: { present: false },
        swarm_workers: [{ name: 'a', state: 'stopped' }, { name: 'b', state: 'stopped' }]
      })
    });
    h.controller.onSelectionChanged();
    assert.equal(h.scheduler.pending().length, 0);

    // Tab revisit rejects unexpectedly -> 5s retry deadline MUST survive minimal present summary discovery (P2-03)
    h.controller.setVisible(false);
    h.controller.setVisible(true);
    h.requests[1].reject(new Error('revisit-fail'));
    await Promise.resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending()[0].delayMs, 5000);
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: false, worker_count: 0, working_count: 0 } }) });
    h.controller.onSelectionChanged();
    await h.scheduler.advanceBy(4_999);
    assert.equal(h.requests.length, 2, 'must NOT bypass 5s retry deadline on discovery');
    await h.scheduler.advanceBy(1);
    assert.equal(h.requests.length, 3);
  }

  // 7. Forbidden AND unavailable both stay terminalStopped across metadata churn and tab revisit
  for (const terminalState of [{ forbidden: true }, { unavailable: true }]) {
    const h = makeHarness();
    h.controller.mount(true);
    h.setState({ ...terminalState, present: false, active: false });
    h.requests[0].resolve();
    await Promise.resolve();
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: true, worker_count: 2, working_count: 2 } }) });
    h.controller.onSelectionChanged();
    h.controller.setVisible(false);
    h.controller.setVisible(true);
    await h.scheduler.advanceBy(30_000);
    assert.equal(h.requests.length, 1);
  }

  // 9. Scheduled timer reconciles target/owner change BEFORE dispatching (P2-02)
  {
    const h = makeHarness();
    h.controller.mount(true);
    h.requests[0].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending()[0].delayMs, 3000);
    // Mutate to B (and bump ownerEpoch) WITHOUT calling onSelectionChanged()
    h.setCtx({ ownerEpoch: 2, selection: mkSel('sB') });
    await h.scheduler.advanceBy(3000);
    assert.equal(h.requests.length, 2);
    assert.equal(h.requests[1].target.sid, 'sB');
    assert.equal(h.requests[1].preferIncremental, false, 'timer must run hard reset and full load for B');
    assert.ok(h.events.includes('reset'));
  }

  // 10. recoveryFailed takes precedence over pending metadata refresh (schedules 5s backoff, not 500ms catch-up)
  {
    const h = makeHarness();
    h.controller.mount(true);
    h.setState({ present: true, active: true, recoveryFailed: true, consecutiveErrors: 1 });
    // Metadata arrives during in-flight
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: true, working_count: 2, worker_count: 2 } }) });
    h.controller.onSelectionChanged();
    h.requests[0].resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending()[0].delayMs, 5000, 'recoveryFailed must schedule transient-error backoff instead of 500ms catch-up');
  }

  // 11. Confirmed-absent revisit with in-flight presence discovery coalesces (no concurrent >500ms dispatch),
  //     honors forbidden terminal stop, and produces exactly one follow-up on absent completion (Astra R3 P2-01)
  {
    // (a) Slow revisit >500ms does NOT dispatch a concurrent request
    const h = makeHarness();
    h.controller.mount(true);
    h.setState({ present: false, active: false });
    h.requests[0].resolve();
    await Promise.resolve();
    h.controller.setVisible(false);
    h.controller.setVisible(true);
    h.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: false, worker_count: 0, working_count: 0 } }) });
    h.controller.onSelectionChanged();
    await h.scheduler.advanceBy(1_000);
    assert.equal(h.requests.length, 2, 'must coalesce discovery while revisit is still in flight');
    h.requests[1].resolve();
    await Promise.resolve();
    await h.scheduler.advanceBy(500);
    assert.equal(h.requests.length, 3, 'absent completion schedules single coalesced discovery follow-up');

    // (b) Forbidden revisit cancels any timer and stays stopped
    const h2 = makeHarness();
    h2.controller.mount(true);
    h2.setState({ present: false, active: false });
    h2.requests[0].resolve();
    await Promise.resolve();
    h2.controller.setVisible(false);
    h2.controller.setVisible(true);
    h2.setCtx({ selection: mkSel('sA', { agent: 'antigravity', swarm: { present: true, active: false, worker_count: 0, working_count: 0 } }) });
    h2.controller.onSelectionChanged();
    h2.setState({ forbidden: true, present: false, active: false });
    h2.requests[1].resolve();
    await Promise.resolve();
    await h2.scheduler.advanceBy(30_000);
    assert.equal(h2.requests.length, 2, 'terminal forbidden stops polling even after in-flight discovery');
  }

  // 12. Owner replacement during unresolved request WITHOUT onSelectionChanged() reconciles cleanly on both resolve and reject (Astra R3 P2-02)
  for (const settle of ['resolve', 'reject']) {
    const h = makeHarness();
    h.controller.mount(true);
    h.setCtx({ ownerEpoch: 2 });
    if (settle === 'resolve') h.requests[0].resolve();
    else h.requests[0].reject(new Error('stale-owner-err'));
    await Promise.resolve();
    await Promise.resolve();
    assert.equal(h.requests.length, 2, `owner replacement (${settle}) must issue exactly one full refresh`);
    assert.equal(h.requests[1].preferIncremental, false);
    assert.equal(h.requests[1].ctx.ownerEpoch, 2);
    assert.ok(h.events.includes('reset'));
  }

  // 8. Owner epoch change with identical scope/gen restarts polling; disconnect & rejection handled cleanly
  {
    const h = makeHarness();
    h.controller.mount(true);
    const oldReq = h.requests[0];
    h.setCtx({ ownerEpoch: 2 });
    h.controller.onSelectionChanged();
    assert.equal(h.requests.length, 2);
    oldReq.resolve();
    await Promise.resolve();
    h.requests[1].reject(new Error('boom'));
    await Promise.resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending()[0].delayMs, 5000, 'unexpected rejection schedules backoff');
    // Disconnect during request stops polling even on rejection
    await h.scheduler.advanceBy(5000);
    assert.equal(h.requests.length, 3);
    h.setCtx({ connected: false });
    h.requests[2].reject(new Error('offline'));
    await Promise.resolve();
    await Promise.resolve();
    assert.equal(h.scheduler.pending().length, 0);
    // Invalid target resets
    h.setCtx({ connected: true, selection: mkSel('sPlain', { agent: 'claude' }) });
    h.controller.onSelectionChanged();
    assert.ok(h.events.includes('reset'));
  }
});

test('SwarmBoardModel error streak across partial pages (P2-01), detach/finally, !path, 403, unavailable, non-Error throw & demo', async () => {
  const queue = [];
  const makeClient = (demo, connected = true) => ({
    connected,
    demo,
    connectionGeneration: () => 1,
    scope: () => 'hub-w66',
    owns: (g, s) => g === 1 && s === 'hub-w66',
    repo: () => ({
      call: (path) => {
        const d = deferred();
        queue.push({ path, ...d });
        return d.promise;
      }
    })
  });

  const sm = new SwarmBoardModel();
  const client = makeClient(false);
  const target = { mid: 'm1', sid: 's1', assistant: false };

  // Initial load succeeds
  const p1 = sm.refreshBoard(client, target);
  assert.equal(sm.refreshing, true);
  queue.shift().resolve({
    present: true,
    active: true,
    latest_seq: 1,
    has_more: false,
    truncated: false,
    swarm: { swarm_id: 'sw-1', title: 'Live Swarm' },
    members: [{ name: 'w1', role: 'worker', state: 'working' }],
    messages: [{ seq: 1, agent: 'w1', text: 'hello', time: '2026-12-19T08:00:00Z' }]
  });
  await p1;
  assert.equal(sm.hasVisibleBoard, true);
  assert.equal(sm.refreshing, false);
  assert.equal(sm.consecutiveErrors, 0);

  // Two transient 5xx errors preserve cached board and increment streak
  const pe1 = sm.refreshBoard(client, target, /* incremental */ true);
  queue.shift().reject(new HttpFailure(500, 'server_error'));
  await pe1;
  assert.equal(sm.consecutiveErrors, 1);
  assert.equal(sm.errorCode, 'swarm_load_failed');
  assert.equal(sm.hasVisibleBoard, true);
  assert.equal(sm.board?.swarmId, 'sw-1');

  const pe2 = sm.refreshBoard(client, target, /* incremental */ true);
  queue.shift().reject(new HttpFailure(502, 'bad_gateway'));
  await pe2;
  assert.equal(sm.consecutiveErrors, 2);
  assert.equal(sm.errorCode, 'swarm_load_failed');

  // P2-01: partial multi-page success followed by page-2 failure increments streak (2 -> 3, NOT 1!)
  const pPartial = sm.refreshBoard(client, target, /* incremental */ true);
  queue.shift().resolve({
    present: true,
    active: true,
    latest_seq: 3,
    has_more: true,
    truncated: false,
    swarm: { swarm_id: 'sw-1', title: 'Live Swarm' },
    members: [{ name: 'w1', role: 'worker', state: 'working' }],
    messages: [{ seq: 2, agent: 'w1', text: 'p1', time: '2026-12-19T08:00:01Z' }]
  });
  await new Promise((r) => setImmediate(r));
  const p2Req = queue.shift();
  assert.ok(p2Req, 'expected page-2 catch-up request');
  p2Req.reject(new HttpFailure(503, 'upstream_down'));
  await pPartial;
  assert.equal(sm.consecutiveErrors, 3, 'intermediate page success must NOT reset error streak');
  assert.equal(sm.errorCode, 'swarm_load_failed');

  // Detach + start new request BEFORE old settles; stale finally must NOT clear refreshing
  const pOld = sm.refreshBoard(client, target, /* incremental */ true);
  const oldReq = queue.shift();
  sm.detach();
  assert.equal(sm.refreshing, false);
  const pNew = sm.refreshBoard(client, target, /* incremental */ true);
  const newReq = queue.shift();
  assert.equal(sm.refreshing, true);
  oldReq.resolve({
    present: true,
    active: false,
    latest_seq: 9,
    has_more: false,
    truncated: false,
    swarm: { swarm_id: 'sw-stale', title: 'Ignore' },
    members: [],
    messages: [{ seq: 9, agent: 'w1', text: 'stale' }]
  });
  assert.equal(await pOld, null);
  assert.equal(sm.refreshing, true, 'stale finally must NOT clear newer in-flight state');
  newReq.resolve({
    present: true,
    active: true,
    latest_seq: 3,
    has_more: false,
    truncated: false,
    swarm: { swarm_id: 'sw-1', title: 'Live Swarm' },
    members: [{ name: 'w1', role: 'worker', state: 'working' }],
    messages: [{ seq: 3, agent: 'w1', text: 'done', time: '2026-12-19T08:00:02Z' }]
  });
  await pNew;
  assert.equal(sm.consecutiveErrors, 0);
  assert.equal(sm.errorCode, '');

  // P1-01 (R2): Repeated non-terminal duplicate-boundary recovery failures keep errorCode === ''
  // while setting recoveryFailed = true and escalating consecutiveErrors -> 5s, 10s backoff!
  {
    const rq = [];
    const rc = {
      connected: true,
      demo: false,
      connectionGeneration: () => 1,
      scope: () => 'hub-rec',
      owns: (g, s) => g === 1 && s === 'hub-rec',
      repo: () => ({ call: (path) => { const d = deferred(); rq.push({ path, ...d }); return d.promise; } })
    };
    const rm = new SwarmBoardModel();
    const rt = { mid: 'm1', sid: 's-dup', assistant: false };
    const initP = rm.refreshBoard(rc, rt, false, 2);
    rq.shift().resolve({
      present: true, active: true, latest_seq: 10, has_more: false, truncated: false,
      swarm: { swarm_id: 'sw-dup', title: 'Dup' }, members: [], messages: [{ seq: 10, agent: 'a', text: 'm10', time: '2026-12-19T00:00:00Z' }]
    });
    await initP;

    const r1 = rm.refreshBoard(rc, rt, true, 2);
    rq.shift().resolve({
      present: true, active: true, latest_seq: 11, has_more: true, truncated: false,
      swarm: { swarm_id: 'sw-dup', title: 'Dup' }, members: [], messages: [{ seq: 11, agent: 'a', text: 'm11', time: '2026-12-19T00:00:01Z' }]
    });
    await new Promise((r) => setImmediate(r));
    rq.shift().reject(new HttpFailure(503, 'upstream_down'));
    await r1;
    assert.equal(rm.errorCode, '', 'healthy cached board keeps empty UI errorCode');
    assert.equal(rm.recoveryFailed, true);
    assert.equal(rm.consecutiveErrors, 1);
    assert.equal(rm.hasPendingCatchup, true);
    assert.equal(foldSwarmMod.nextSwarmPollDelayMs({
      visible: true, connected: true, hasTarget: true, unavailable: false, forbidden: false,
      present: true, active: true, errorCode: rm.errorCode, recoveryFailed: rm.recoveryFailed,
      consecutiveErrors: rm.consecutiveErrors, hasMore: rm.hasPendingCatchup
    }), 5000);

    const r2 = rm.refreshBoard(rc, rt, true, 2);
    rq.shift().resolve({
      present: true, active: true, latest_seq: 11, has_more: true, truncated: false,
      swarm: { swarm_id: 'sw-dup', title: 'Dup' }, members: [], messages: [{ seq: 11, agent: 'a', text: 'm11', time: '2026-12-19T00:00:01Z' }]
    });
    await new Promise((r) => setImmediate(r));
    rq.shift().reject(new HttpFailure(503, 'upstream_down'));
    await r2;
    assert.equal(rm.recoveryFailed, true);
    assert.equal(rm.consecutiveErrors, 2);
    assert.equal(foldSwarmMod.nextSwarmPollDelayMs({
      visible: true, connected: true, hasTarget: true, unavailable: false, forbidden: false,
      present: true, active: true, errorCode: rm.errorCode, recoveryFailed: rm.recoveryFailed,
      consecutiveErrors: rm.consecutiveErrors, hasMore: rm.hasPendingCatchup
    }), 10000);
  }

  // Invalid !path clears errorCode and inFlight on the SAME target key (not masked by target change)
  sm.errorCode = 'swarm_load_failed';
  assert.equal(await sm.refreshBoard(client, { mid: '', sid: 's1', assistant: false }), null);
  assert.equal(sm.refreshing, false);
  assert.equal(sm.errorCode, '');

  // 403 and 404 reset consecutiveErrors and hide board
  const pErr = sm.refreshBoard(client, target);
  queue.shift().reject(new HttpFailure(500, 'e'));
  await pErr;
  assert.equal(sm.consecutiveErrors, 1);
  const p403 = sm.refreshBoard(client, target, /* incremental */ true);
  queue.shift().reject(new HttpFailure(403, 'forbidden'));
  await p403;
  assert.equal(sm.forbidden, true);
  assert.equal(sm.consecutiveErrors, 0);
  assert.equal(sm.hasVisibleBoard, false);

  const pUnavail = sm.refreshBoard(client, { mid: 'm1', sid: 's2', assistant: false });
  queue.shift().reject(new HttpFailure(404, 'not_found'));
  await pUnavail;
  assert.equal(sm.unavailable, true);
  assert.equal(sm.consecutiveErrors, 0);

  // Disconnected resets cleanly
  await sm.refreshBoard(makeClient(false, false), target);
  assert.equal(sm.board, null);
  assert.equal(sm.unavailable, false);

  // allowDemo=true end-to-end with DemoRepository; incremental poll preserves all 4 messages
  const demo = new DemoRepository();
  const demoClient = {
    connected: true,
    demo: true,
    connectionGeneration: () => 2,
    scope: () => 'demo',
    owns: (g, s) => g === 2 && s === 'demo',
    repo: () => demo
  };
  const demoBoard = await sm.refreshBoard(demoClient, { mid: 'demo-mac', sid: 'demo-agent-changelog', assistant: false }, false, 200, true);
  assert.equal(demoBoard?.present, true);
  assert.equal(demoBoard?.messages.length, 4);
  assert.equal(sm.hasVisibleBoard, true);

  const demoDelta = await sm.refreshBoard(demoClient, { mid: 'demo-mac', sid: 'demo-agent-changelog', assistant: false }, true, 200, true);
  assert.equal(demoDelta?.present, true);
  assert.equal(demoDelta?.latestSeq, 4);
  assert.equal(demoDelta?.messages.length, 4);
  assert.equal(sm.hasVisibleBoard, true);
  assert.equal(sm.errorCode, '');
});

test('DemoRepository /swarm wire fidelity, machine identity & malformed query edge cases (P2-05, P2-08)', async () => {
  const demo = new DemoRepository();
  const full = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm', 'GET');
  assert.equal(full.present, true);
  assert.equal(full.machine_id, 'demo-mac');
  assert.equal(full.session_id, 'demo-agent-changelog');
  assert.equal(full.latest_seq, 4);
  assert.equal(full.has_more, false);
  assert.equal(full.truncated, false);
  assert.equal(full.messages.length, 4);
  assert.ok(full.members.every((m) => m.machine_id === 'demo-mac'));

  const inc = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?since_seq=2&limit=50', 'GET');
  assert.deepEqual(inc.messages.map((m) => m.seq), [3, 4]);
  assert.equal(inc.has_more, false);
  assert.equal(inc.truncated, false);

  const tailTrunc = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?since_seq=0&limit=2', 'GET');
  assert.deepEqual(tailTrunc.messages.map((m) => m.seq), [3, 4]);
  assert.equal(tailTrunc.has_more, false);
  assert.equal(tailTrunc.truncated, true);

  const incMore = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?since_seq=1&limit=1', 'GET');
  assert.deepEqual(incMore.messages.map((m) => m.seq), [2]);
  assert.equal(incMore.has_more, true);
  assert.equal(incMore.truncated, false);

  // Edge query params
  const emptyLimit = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?limit=', 'GET');
  assert.equal(emptyLimit.messages.length, 4);
  const zeroLimit = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?limit=0', 'GET');
  assert.equal(zeroLimit.messages.length, 0);
  assert.equal(zeroLimit.has_more, false);
  assert.equal(zeroLimit.truncated, false);
  const badParams = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?since_seq=1.5&limit=-3', 'GET');
  assert.equal(badParams.messages.length, 4);
  const pastEnd = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?since_seq=99', 'GET');
  assert.equal(pastEnd.messages.length, 0);
  assert.equal(pastEnd.has_more, false);
  const summary = await demo.call('/api/v1/sessions/demo-mac/demo-agent-changelog/swarm?summary=1&since_seq=1&limit=1', 'GET');
  assert.equal(summary.present, true);
  assert.equal(summary.latest_seq, 4);
  assert.equal(summary.has_more, false);
  assert.equal(summary.truncated, false);
  assert.equal(summary.messages.length, 0);

  // Wrong machine fails closed (404 from demo session router)
  await assert.rejects(
    () => demo.call('/api/v1/sessions/demo-other/demo-agent-changelog/swarm', 'GET'),
    (err) => err instanceof HttpFailure && err.status === 404
  );

  // Assistant endpoint using same session ID returns present:false
  const assistantSameId = await demo.call('/api/v1/assistant/conversations/demo-agent-changelog/swarm', 'GET');
  assert.equal(assistantSameId.present, false);
  assert.equal(assistantSameId.has_more, false);
  assert.equal(assistantSameId.truncated, false);

  const noneSession = await demo.call('/api/v1/sessions/demo-mac/demo-agent-review/swarm', 'GET');
  assert.equal(noneSession.present, false);
  assert.equal(noneSession.latest_seq, 0);
});

test('UI governance, read-only SwarmBoardPanel, bounded lifecycle wiring, and 4-locale placeholder parity', () => {
  const panelSrc = readText('entry/src/main/ets/components/SwarmBoardPanel.ets');
  const foldSrc = readText('entry/src/main/ets/components/FoldInspectorPanel.ets');
  const indexSrc = readText('entry/src/main/ets/pages/Index.ets');
  const convSrc = readText('entry/src/main/ets/components/Conversation.ets');

  // SwarmBoardPanel must remain 100% read-only and token-pure (3/6/8-digit hex check)
  for (const forbidden of [/\bButton\s*\(/, /\.onClick\s*\(/, /\bToggle\s*\(/, /\bCheckbox\s*\(/, /\bTextInput\s*\(/, /\bSearch\s*\(/, /\.onTouch\s*\(/]) {
    assert.doesNotMatch(panelSrc, forbidden);
  }
  assert.doesNotMatch(panelSrc, /#(?:[0-9a-fA-F]{8}|[0-9a-fA-F]{6}|[0-9a-fA-F]{3})\b/);
  assert.doesNotMatch(panelSrc, /ForEach\([^;]*?=>\s*JSON\.stringify/);
  assert.match(panelSrc, /ForEach\(this\.swarmModel\.board\.threads\.slice\(\)/);
  assert.match(panelSrc, /ForEach\(this\.swarmModel\.board\.members\.slice\(\)/);
  assert.match(panelSrc, /\.maxLines\(this\.triFoldExpanded \? 5 : 3\)/);
  assert.match(panelSrc, /\.maxLines\(this\.triFoldExpanded \? 6 : 4\)/);

  // Bounded method-body assertions in FoldInspectorPanel
  assert.match(foldSrc, /SwarmBoardPanel\s*\(\{[\s\S]*?triFoldExpanded:\s*this\.isTriFold/);
  assert.match(extractMethodBody(foldSrc, 'aboutToAppear'), /ensureSwarmController\(\)\.mount\(/);
  assert.match(extractMethodBody(foldSrc, 'aboutToDisappear'), /swarmController\.dispose\(\)/);
  assert.match(extractMethodBody(foldSrc, 'workbenchTabChanged'), /swarmController\.setVisible\(/);
  assert.match(extractMethodBody(foldSrc, 'swarmSelectionChanged'), /swarmController\.onSelectionChanged\(\)/);
  assert.match(foldSrc, /@Computed private get activeFleetSwarmText\(\): string/);
  assert.doesNotMatch(foldSrc, /fleetSwarmSummaryRow/);

  // File size ratchets
  assert.ok(indexSrc.split('\n').length < 6800, `Index.ets too large: ${indexSrc.split('\n').length}`);
  assert.ok(convSrc.split('\n').length < 6500, `Conversation.ets too large: ${convSrc.split('\n').length}`);

  // 4-locale key + placeholder parity
  const requiredKeys = new Set([...panelSrc.matchAll(/\btr\(\s*['"]([^'"]+)['"]\s*[,)]/g)].map((m) => m[1]));
  requiredKeys.add('swarm_fleet_active_tally');
  const expectedPlaceholders = (s) => [...new Set([...s.matchAll(/\{[a-z_]+\}/g)].map((m) => m[0]))].sort();
  let tallyPlaceholders = null;
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readText(`entry/src/main/resources/${loc}/element/wave60_meetings_swarm.json`));
    const map = new Map();
    for (const item of json.string) {
      assert.equal(map.has(item.name), false, `duplicate key ${item.name} in ${loc}`);
      map.set(item.name, item.value);
    }
    for (const k of requiredKeys) {
      assert.ok(map.has(k), `missing key ${k} in ${loc}/wave60_meetings_swarm.json`);
    }
    const ph = expectedPlaceholders(map.get('swarm_fleet_active_tally'));
    assert.deepEqual(ph, ['{count}', '{total}', '{working}']);
    if (tallyPlaceholders === null) tallyPlaceholders = ph;
    else assert.deepEqual(ph, tallyPlaceholders);
  }
});
