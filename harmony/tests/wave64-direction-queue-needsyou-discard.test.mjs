import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync, readdirSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    const isLocalSource = context.parentURL?.endsWith('.ets') || context.parentURL?.endsWith('.ts');
    if (isLocalSource && specifier === '../platform/HubTransport') {
      return { url: 'wave64:http-client', shortCircuit: true };
    }
    if (isLocalSource && specifier === '@kit.ArkTS') {
      return { url: 'wave64:arkts', shortCircuit: true };
    }
    if (isLocalSource && specifier === './HubRepository') {
      return { url: 'wave64:hub-repo', shortCircuit: true };
    }
    if (isLocalSource && specifier === './ClientModel') {
      return { url: 'wave64:client-model', shortCircuit: true };
    }
    if (isLocalSource && specifier.startsWith('.')) {
      const base = new URL(specifier, context.parentURL);
      if (existsSync(new URL(base.href + '.ts'))) return { url: base.href + '.ts', shortCircuit: true };
      if (existsSync(new URL(base.href + '.ets'))) return { url: base.href + '.ets', shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave64:http-client') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class HttpFailure extends Error {
            constructor(status = 0, code = 'failed', resultUnknown = false, resultPending = false, userMessage = '', rawBody = '', fields = undefined) {
              super(code);
              this.status = status;
              this.code = code;
              this.resultUnknown = resultUnknown;
              this.resultPending = resultPending;
              this.userMessage = userMessage;
              this.rawBody = rawBody;
              this.fields = fields || {};
            }
          }
          export const transport = {};
        `
      };
    }
    if (url === 'wave64:arkts') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          let seq = 0;
          export const util = {
            generateRandomUUID() { return '00000000-0000-4000-8000-' + String(++seq).padStart(12, '0'); }
          };
        `
      };
    }
    if (url === 'wave64:hub-repo') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export function segment(v) { return encodeURIComponent(String(v || '')); }
          export class HubRepository {}
        `
      };
    }
    if (url === 'wave64:client-model') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `export class ClientModel {}`
      };
    }
    if (url.endsWith('.ets')) {
      let src = readFileSync(new URL(url), 'utf8');
      src = src
        .replace(/@ObservedV2\s+/g, '')
        .replace(/@Trace\s+/g, '')
        .replace(/@Monitor\([^)]*\)\s+/g, '')
        .replace(/@Computed\s+/g, '');
      const js = stripTypeScriptTypes(src, { mode: 'transform', sourceUrl: url });
      return { format: 'module', shortCircuit: true, source: js };
    }
    if (url.endsWith('.ts')) {
      const src = readFileSync(new URL(url), 'utf8');
      const js = stripTypeScriptTypes(src, { mode: 'transform', sourceUrl: url });
      return { format: 'module', shortCircuit: true, source: js };
    }
    return next(url, context);
  }
});

const root = resolve(import.meta.dirname, '..');
const { HttpFailure } = await import('wave64:http-client');
const switchLogic = await import('../entry/src/main/ets/core/AssistantModelSwitchLogic.ts');
const { AssistantModelSwitchController } = await import('../entry/src/main/ets/models/AssistantModelSwitch.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const readingMod = await import('../entry/src/main/ets/core/ConversationReading.ts');
const withdrawnMod = await import('../entry/src/main/ets/core/WithdrawnMessages.ts');
const queueMod = await import('../entry/src/main/ets/core/ComposerQueue.ts');
const interjectionMod = await import('../entry/src/main/ets/core/InterjectionPlacement.ts');
const domainMod = await import('../entry/src/main/ets/core/Domain.ts');
const cardActionsMod = await import('../entry/src/main/ets/core/CardActions.ts');
const newAgentMod = await import('../entry/src/main/ets/core/NewAgentStart.ts');
const workerSyncMod = await import('../entry/src/main/ets/core/WorkerWorkspaceSync.ts');

function readText(rel) {
  return readFileSync(resolve(root, rel), 'utf8');
}

function makeFakeClient(opts = {}) {
  let gen = opts.generation ?? 1;
  let scope = opts.scope ?? 'hub:test';
  let refreshCount = 0;
  let loadChatCount = 0;
  const calls = [];
  const client = {
    connected: true,
    demo: false,
    viewerRole: opts.viewerRole ?? 'full',
    mainId: opts.mainId ?? 'main-1',
    mainMachineId: opts.mainMachineId ?? 'mac-1',
    sidebarConfig: JSON.stringify(opts.sidebar ?? { leaders: ['dir-1'] }),
    features: opts.features ?? ['assistant_model_pick', 'assistant_segments', 'assistant_new_segment'],
    connectionGeneration: () => gen,
    scope: () => scope,
    owns: (g, s) => g === gen && s === scope,
    bumpGen: () => { gen++; },
    setScope: (s) => { scope = s; },
    calls,
    get refreshCount() { return refreshCount; },
    get loadChatCount() { return loadChatCount; },
    refresh: async () => {
      refreshCount++;
      if (opts.onRefresh) return await opts.onRefresh();
    },
    loadChat: async () => {
      loadChatCount++;
      if (opts.onLoadChat) return await opts.onLoadChat();
    },
    repo: () => ({
      call: async (path, method = 'GET', body = undefined, opId = '') => {
        calls.push({ path, method, body, opId });
        if (opts.handler) return await opts.handler(path, method, body, opId);
        if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
        if (path.includes('/segments?')) return { enabled: true, epoch: 3, supervision_required: false };
        if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
        if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
        if (path.endsWith('/new-segment') && method === 'POST') return { operation_id: body.operation_id, phase: 'active', epoch: 4 };
        return {};
      }
    })
  };
  return client;
}

function makeConversationRow(id = 'dir-1', machine = 'mac-1', extra = {}) {
  const row = new ResourceRow(id, 'Direction', 'conversation');
  row.session = id;
  row.machine = machine;
  row.manager = 'mgr-1';
  row.raw = JSON.stringify({ id, session_id: id, machine_id: machine, assistant: true, launcher: 'claude', ...extra });
  return row;
}

function deferred() {
  let resolveFn;
  let rejectFn;
  const promise = new Promise((res, rej) => { resolveFn = res; rejectFn = rej; });
  return { promise, resolve: resolveFn, reject: rejectFn };
}

test('Pillar 1 (#34391/#34486): new segment eligibility, busy guards, HTTP classifier, and fail-closed request builder', () => {
  const base = {
    supportsNewSegment: true,
    demo: false,
    isAssistantConversation: true,
    isMainChat: false,
    isBackgroundSupervisor: false,
    archived: false,
    guest: false,
    paneId: '',
    isSubagent: false,
    viewerRole: 'full'
  };
  assert.equal(switchLogic.canStartNewSegment(base), true);
  assert.equal(switchLogic.canStartNewSegment({ ...base, supportsNewSegment: false }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, supportsNewSegment: false, demo: true }), true);
  assert.equal(switchLogic.canStartNewSegment({ ...base, isMainChat: true }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, isBackgroundSupervisor: true }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, archived: true }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, guest: true }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, paneId: 'pane-1' }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, isSubagent: true }), false);
  assert.equal(switchLogic.canStartNewSegment({ ...base, viewerRole: 'readonly' }), false);

  // HTTP failure classifier matrix (P1-03)
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 409, resultPending: true }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 409, resultUnknown: true }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 408 }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 429 }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 503 }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 0 }), 'uncertain');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 409 }), 'definitive_409');
  assert.equal(switchLogic.classifyNewSegmentHttpFailure({ status: 400 }), 'definitive');

  assert.equal(switchLogic.isNewSegmentBusy({ starting: false, status: 'idle', compactionRunning: false, switchPending: false }), false);
  assert.equal(switchLogic.isNewSegmentBusy({ starting: true, status: 'idle', compactionRunning: false, switchPending: false }), true);
  assert.equal(switchLogic.isNewSegmentBusy({ starting: false, status: 'working', compactionRunning: false, switchPending: false }), true);
  assert.equal(switchLogic.isNewSegmentBusy({ starting: false, status: 'blocked', compactionRunning: false, switchPending: false }), true);
  assert.equal(switchLogic.isNewSegmentBusy({ starting: false, status: 'idle', compactionRunning: true, switchPending: false }), true);
  assert.equal(switchLogic.isNewSegmentBusy({ starting: false, status: 'idle', compactionRunning: false, switchPending: true }), true);

  assert.deepEqual(
    switchLogic.buildNewSegmentRequest({ machineId: 'mac-1', operationId: 'op_1', expectedEpoch: 2, carry: 'summary' }),
    { machine_id: 'mac-1', operation_id: 'op_1', expected_epoch: 2, carry: 'summary' }
  );
  assert.equal(switchLogic.buildNewSegmentRequest({ machineId: 'mac-1', operationId: 'op-3', expectedEpoch: 2, carry: '' }), undefined);
  assert.equal(switchLogic.buildNewSegmentRequest({ machineId: 'mac-1', operationId: 'op-3', expectedEpoch: 0, carry: 'summary' }), undefined);
  assert.equal(switchLogic.buildNewSegmentRequest({ machineId: '', operationId: 'op-3', expectedEpoch: 2, carry: 'summary' }), undefined);
  assert.equal(switchLogic.buildNewSegmentRequest({ machineId: 'mac-1', operationId: 'bad op id!', expectedEpoch: 2, carry: 'summary' }), undefined);
});

test('Pillar 1 (#34391): retry pinning, carry mismatch preservation, unresolved switch guard, and refresh isolation', async () => {
  let attempt = 0;
  const ctrl = new AssistantModelSwitchController();
  const row = makeConversationRow('dir-1', 'mac-1');
  const client = makeFakeClient({
    onRefresh: async () => {
      throw new HttpFailure(500, 'refresh_failed');
    },
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 5, supervision_required: false };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        attempt++;
        if (attempt === 1) throw new HttpFailure(0, 'network_lost', true, false, 'Network lost');
        return { operation_id: body.operation_id, phase: 'active', epoch: 6 };
      }
      return {};
    }
  });
  await ctrl.load(client, row);
  assert.equal(await ctrl.startNewSegment(client, row, 'summary'), false);
  const pinnedOp = ctrl.newSegmentOpId;
  assert.ok(pinnedOp.length > 0);
  assert.equal(ctrl.newSegmentCarry, 'summary');
  assert.equal(ctrl.newSegmentPinnedEpoch, 5);

  // Switching carry mode while retry is pinned preserves pinned state and surfaces error
  assert.equal(await ctrl.startNewSegment(client, row, 'none'), false);
  assert.equal(ctrl.newSegmentOpId, pinnedOp);
  assert.equal(ctrl.newSegmentCarry, 'summary');
  assert.equal(ctrl.newSegmentError, 'assistant_new_segment_busy');
  assert.equal(attempt, 1);

  // Retry succeeds even though post-success refresh throws (P1-02)
  assert.equal(await ctrl.startNewSegment(client, row, 'summary'), true);
  assert.equal(ctrl.newSegmentDoneRevision, 1);
  assert.equal(ctrl.newSegmentError, '');
  assert.equal(ctrl.newSegmentOpId, '');
  assert.equal(ctrl.segmentEpoch, 6);
  assert.equal(ctrl.notice, 'assistant_new_segment_done');

  // Cannot start new segment while an unrelated model switch is uncertain (RevB P1-s07)
  ctrl.switchUncertain = true;
  ctrl.uncertainOperationId = 'model-switch-op-99';
  assert.equal(await ctrl.startNewSegment(client, row, 'summary'), false);
  assert.equal(ctrl.newSegmentError, 'assistant_new_segment_busy');
  ctrl.switchUncertain = false;
  ctrl.uncertainOperationId = '';
});

test('Pillar 1 (R2): overlapping A/B ops, 409 pending preserve vs definitive 409 epoch invalidation, and polled completion', async () => {
  // Overlapping A (refresh pending) + B (POST pending) -> A completing never unlocks B
  const refreshA = deferred();
  const postB = deferred();
  let postIdx = 0;
  const ctrl = new AssistantModelSwitchController();
  const row = makeConversationRow('dir-1', 'mac-1');
  const client = makeFakeClient({
    onRefresh: async () => { if (postIdx === 1) await refreshA.promise; },
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 5, supervision_required: false };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        postIdx++;
        if (postIdx === 1) return { operation_id: body.operation_id, phase: 'active', epoch: 6 };
        return await postB.promise;
      }
      return {};
    }
  });
  await ctrl.load(client, row);
  const runA = ctrl.startNewSegment(client, row, 'summary');
  await new Promise((r) => setTimeout(r, 0)); // let A commit success & enter refreshA
  const runB = ctrl.startNewSegment(client, row, 'none');
  const opB = ctrl.newSegmentOpId;
  assert.equal(ctrl.newSegmentBusy, true);
  refreshA.resolve();
  assert.equal(await runA, true);
  // B must remain locked and intact
  assert.equal(ctrl.newSegmentBusy, true);
  assert.equal(ctrl.newSegmentOpId, opB);
  assert.equal(ctrl.newSegmentCarry, 'none');
  postB.resolve({ operation_id: opB, phase: 'active', epoch: 7 });
  assert.equal(await runB, true);
  assert.equal(ctrl.segmentEpoch, 7);

  // 409 with resultPending=true preserves pinned retry; definitive 409 invalidates epoch until refresh completes
  const segRefresh = deferred();
  let mode = 'pending409';
  const ctrl409 = new AssistantModelSwitchController();
  const c409 = makeFakeClient({
    handler: async (path, method) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) {
        if (mode === 'definitive409_wait') return await segRefresh.promise;
        return { enabled: true, epoch: 5, supervision_required: false };
      }
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        if (mode === 'pending409') throw new HttpFailure(409, 'in_progress', false, true, 'Still running');
        throw new HttpFailure(409, 'epoch_mismatch', false, false, 'Changed');
      }
      return {};
    }
  });
  await ctrl409.load(c409, row);
  assert.equal(await ctrl409.startNewSegment(c409, row, 'summary'), false);
  assert.ok(ctrl409.newSegmentOpId.length > 0, 'pending 409 must preserve retry identity');
  assert.equal(ctrl409.newSegmentEpochInvalidated, false);

  mode = 'definitive409_wait';
  assert.equal(await ctrl409.startNewSegment(c409, row, 'summary'), false);
  assert.equal(ctrl409.newSegmentOpId, '');
  assert.equal(ctrl409.newSegmentEpochInvalidated, true);
  // While refresh pending, cannot submit with stale epoch 5
  assert.equal(await ctrl409.startNewSegment(c409, row, 'none'), false);
  assert.equal(ctrl409.newSegmentError, 'assistant_new_segment_busy');
  segRefresh.resolve({ enabled: true, epoch: 8, supervision_required: false });
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(ctrl409.segmentEpoch, 8);
  assert.equal(ctrl409.newSegmentEpochInvalidated, false);

  // Polled preparing -> active uses new-segment notice & updates epoch
  const ctrlPoll = new AssistantModelSwitchController();
  let polled = false;
  const cPoll = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 2, supervision_required: false };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') return { operation_id: body.operation_id, phase: 'preparing', epoch: 2 };
      if (path.includes('/switch/')) {
        polled = true;
        const reqOp = path.split('/switch/')[1].split('?')[0];
        return { operation_id: reqOp, phase: 'active', epoch: 3 };
      }
      return {};
    }
  });
  await ctrlPoll.load(cPoll, row);
  assert.equal(await ctrlPoll.startNewSegment(cPoll, row, 'summary'), true);
  await new Promise((r) => setTimeout(r, 1150));
  assert.equal(polled, true);
  assert.equal(ctrlPoll.segmentEpoch, 3);
  assert.equal(ctrlPoll.newSegmentDoneRevision, 1);
  assert.equal(ctrlPoll.notice, 'assistant_new_segment_done');
  assert.equal(ctrlPoll.newSegmentBusy, false);
});

test('Pillar 2 (#34418): coordinator clear-floor enforcement, memory freshness precedence, and LRU hygiene', () => {
  // Cold memory, persisted floor 12, live floor 15 -> MUST cancel (P1-01)
  const mem = new readingMod.DirectionReadingMemory(2);
  const coord = new readingMod.DirectionReadingCoordinator(mem);
  const mk = readingMod.DirectionReadingMemory.key('hub', 'mgr', 'd1');
  const startCold = coord.begin('key1', mk, false, 15, 'h1');
  assert.equal(startCold.hasMemory, false);
  const staleRes = coord.applyLoaded('key1', JSON.stringify({ id: 'old-msg', offset: -20, atEnd: false, clearFloorSeq: 12 }), startCold.remembered, 15, 'h1', startCold.hasMemory);
  assert.equal(staleRes.cancelled, true);
  assert.deepEqual(staleRes.anchor, { id: '', offset: 0, atEnd: true });

  // Legacy anchor without clearFloorSeq under live floor > 0 -> cancel safely
  const legacyRes = coord.applyLoaded('key1', JSON.stringify({ id: 'legacy', offset: 10, atEnd: false }), undefined, 15, 'h1', false);
  assert.equal(legacyRes.cancelled, true);

  // Matching floor 15 -> restore
  const matchRes = coord.applyLoaded('key1', JSON.stringify({ id: 'cur', offset: -5, atEnd: false, clearFloorSeq: 15 }), undefined, 15, 'h1', false);
  assert.equal(matchRes.cancelled, false);
  assert.deepEqual(matchRes.anchor, { id: 'cur', offset: -5, atEnd: false, clearFloorSeq: 15 });

  // Mid-read floor transition -> cancel
  const midStart = coord.begin('key1', mk, false, 15, 'h1');
  const midRes = coord.applyLoaded('key1', JSON.stringify({ id: 'cur', offset: -5, atEnd: false, clearFloorSeq: 15 }), midStart.remembered, 18, 'h1', midStart.hasMemory);
  assert.equal(midRes.cancelled, true);

  // Fresher in-session memory beats delayed older persisted read (P2-04)
  coord.begin('keyA', mk, false, 18, 'h1');
  coord.save({ id: 'fresh-msg', offset: -12, atEnd: false });
  const reopen = coord.begin('keyA', mk, false, 18, 'h1');
  assert.equal(reopen.hasMemory, true);
  const freshRes = coord.applyLoaded('keyA', JSON.stringify({ id: 'stale-disk-msg', offset: 99, atEnd: false, clearFloorSeq: 18 }), reopen.remembered, 18, 'h1', reopen.hasMemory);
  assert.equal(freshRes.cancelled, false);
  assert.equal(freshRes.anchor.id, 'fresh-msg');

  // Explicit in-session atEnd beats stale persisted manual anchor
  coord.save({ id: '', offset: 0, atEnd: true });
  const reopenEnd = coord.begin('keyA', mk, false, 18, 'h1');
  assert.equal(reopenEnd.hasMemory, true);
  const endRes = coord.applyLoaded('keyA', JSON.stringify({ id: 'stale-manual', offset: 50, atEnd: false, clearFloorSeq: 18 }), reopenEnd.remembered, 18, 'h1', reopenEnd.hasMemory);
  assert.equal(endRes.cancelled, false);
  assert.equal(endRes.anchor.atEnd, true);

  // Non-finite capacity normalizes safely & cross-scope keys are isolated
  const safeMem = new readingMod.DirectionReadingMemory(Number.NaN);
  const kA = readingMod.DirectionReadingMemory.key('hub-a', 'mgr', 'd1');
  const kB = readingMod.DirectionReadingMemory.key('hub-b', 'mgr', 'd1');
  safeMem.set(kA, { id: 'a1', offset: 1, atEnd: false });
  safeMem.set(kB, { id: 'b1', offset: 2, atEnd: false });
  assert.equal(safeMem.get(kA).id, 'a1');
  assert.equal(safeMem.get(kB).id, 'b1');
});

test('Pillar 3 (#32591/#34621): swap destination lock, unmatched follow-up count, and external withdrawal guards', () => {
  // Foreign unconfirmed wire entry must NOT mask a pending local follow-up (P2-07)
  assert.equal(
    withdrawnMod.countUnmatchedPendingFollowUps(
      [{ id: 'loc-1', text: 'my follow up' }],
      { queued: ['foreign pending'], queued_unconfirmed: [0], queued_relayed: 0 }
    ),
    1
  );
  assert.equal(
    withdrawnMod.countUnmatchedPendingFollowUps(
      [{ id: 'loc-1', text: 'my follow up' }],
      { queued: ['my follow up'], queued_unconfirmed: [], queued_relayed: 0 }
    ),
    0
  );

  // Partial summary omission preserves withdrawn_queued_ids; explicit empty array clears it
  assert.deepEqual(withdrawnMod.mergeWithdrawnQueuedIdsIntoSummary({ withdrawn_queued_ids: ['w1'] }, { status: 'working' }), ['w1']);
  assert.equal(withdrawnMod.mergeWithdrawnQueuedIdsIntoSummary({ withdrawn_queued_ids: ['w1'] }, { withdrawn_queued_ids: [] }), undefined);

  // Both source AND destination must be unlocked to swap (P1-06)
  const q = queueMod.extractComposerQueue({
    agent: 'codex',
    capabilities: { send: true, queue_send_now: true, queue_edit: true, queue_reorder: true },
    queued: ['unconfirmed', 'confirmed-a', 'confirmed-b'],
    queued_unconfirmed: [0],
    queued_relayed: 0
  }, 0);
  assert.equal(queueMod.canMoveQueueItem(q, 1, -1), false, 'confirmed cannot swap up into unconfirmed');
  assert.equal(queueMod.canMoveQueueItem(q, 0, 1), false, 'unconfirmed cannot swap down');
  assert.equal(queueMod.canMoveQueueItem(q, 1, 1), true, 'confirmed-to-confirmed move allowed');
  assert.equal(queueMod.canMoveQueueItem(q, 2, -1), true, 'confirmed-to-confirmed move up allowed');

  // Verify ClientModel withdrawal settlement never restores draft and uses scoped drop keys
  const storeSrc = readText('entry/src/main/ets/models/ClientSessionStore.ets');
  const settleMatch = storeSrc.match(/  settleWithdrawnQueuedForSessions\(rows: readonly ResourceRow\[\]\): void \{[\s\S]*?\n  \}/);
  assert.ok(settleMatch);
  assert.doesNotMatch(settleMatch[0], /scheduleWithdrawnRestore/);
  assert.match(settleMatch[0], /JSON\.stringify\(\[scope, rowTarget, lower\]\)/);
  assert.match(storeSrc, /preserveWithdrawnQueuedSummaries/);
});

test('Pillar 4 (#34685): pre-echo adoption, non-prefix rollover guard, turn reset, and fold image preservation', () => {
  // Live text before first user echo uses STREAM_OWNER_PRE_ECHO and adopts seq 7 on echo (P2-08)
  const s1 = interjectionMod.resolveStreamOwnerSeq(interjectionMod.STREAM_OWNER_UNSET, -1, '', 'Hel');
  assert.equal(s1, interjectionMod.STREAM_OWNER_PRE_ECHO);
  const s2 = interjectionMod.resolveStreamOwnerSeq(s1, 7, 'Hel', 'Hello');
  assert.equal(s2, 7);

  // Active stream before echo is NOT treated as stale
  const preEchoPlace = interjectionMod.placeLivePreviewAndOutbox({
    liveText: 'Hel',
    streamOwnerSeq: interjectionMod.STREAM_OWNER_PRE_ECHO,
    latestEchoedUserSeq: 7
  });
  assert.equal(preEchoPlace.placement, 'append_before_outbox');
  assert.equal(preEchoPlace.staleForNewTurn, false);

  // Non-prefix correction on older turn does NOT hijack newer echoed turn
  assert.equal(interjectionMod.resolveStreamOwnerSeq(7, 9, 'hi there', 'hi corrected'), 7);
  // Explicit turnReset rebinds to newer turn
  assert.equal(interjectionMod.resolveStreamOwnerSeq(7, 9, 'hi there', 'new reply', true), 9);
  assert.equal(interjectionMod.resolveStreamOwnerSeq(7, 9, 'hi', ''), interjectionMod.STREAM_OWNER_UNSET);

  // Fold containing an image preserves img1 item_id
  const foldRows = domainMod.projectTranscriptRows([
    { id: 'u1#0', seq: 1, role: 'user', kind: 'text', text: 'Look at this' },
    { id: 'f1#0', seq: 2, role: 'assistant', kind: 'fold', fold: { tools: 0, thoughts: 1, items: 1, images: [{ item_id: 'img1' }] } }
  ], false);
  const works = foldRows.filter(r => r.kind === 'work');
  assert.equal(works.length, 1);
  assert.equal(
    works[0].work.inspectionSteps.some(s => s.kind === 'fold' && s.item?.fold?.images?.[0]?.item_id === 'img1'),
    true
  );
});

test('Pillar 5 (#34432): blocked decision card controls and execution-time mutual exclusion', () => {
  assert.deepEqual(
    cardActionsMod.resolveBlockedDecisionControls({
      blocked: true, canApprove: true, busy: true, sending: false,
      hasDismiss: true, dismissDisabled: false, hasTerminal: true
    }),
    { showInlineDismiss: true, canResend: false, canDismiss: false, showTerminal: true }
  );
  assert.deepEqual(
    cardActionsMod.resolveBlockedDecisionControls({
      blocked: true, canApprove: true, busy: false, sending: true,
      hasDismiss: true, dismissDisabled: false, hasTerminal: true
    }),
    { showInlineDismiss: true, canResend: false, canDismiss: false, showTerminal: true }
  );

  // AssistantFeed checks both busy and sending synchronously before dispatching
  const feedSrc = readText('entry/src/main/ets/models/AssistantTodoController.ets');
  assert.match(feedSrc, /private replyPending\(key: string\)[^}]*state === 'sending' \|\| state === 'unsure'/);
  for (const method of ['answerTodoDecision', 'sendTodoDecisionWords', 'dismissTodoDecision']) {
    const body = feedSrc.split(`async ${method}(`)[1].split('\n  }')[0];
    assert.match(body, /decisionOutcomes\[key\] === 'busy' \|\| this\.replyPending\(key\)/);
  }
  const cardsSrc = readText('entry/src/main/ets/components/AssistantCards.ets');
  assert.match(cardsSrc, /private dismiss\(entryId: string, todo: Record<string, Object>\): void/);
  assert.match(cardsSrc, /accessibilityText\(tr\('card_action_dismiss'\)/);
});

test('Pillar 6 (#34321/#34416/#34366/#34317): fail-closed discard, workspace sync, and deferred hidden terminal rendering', () => {
  // Fail-closed launch classification (P1-04)
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'network_lost' }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'ETIMEDOUT' }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'Generic error', resultUnknown: true }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'Generic error', resultPending: true }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'Unrecognized crash' }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'desktop_setup_incomplete', operationBlocked: true }).uncertain, true);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'desktop_setup_incomplete', operationBlocked: true }).desktopSetupIncomplete, true);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'bad input', status: 400 }).definitive, true);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'bad input', status: 408 }).definitive, false);
  assert.equal(newAgentMod.canDiscardFailedAgentLaunch({ hasFailure: true, creating: false, uncertain: false, desktopSetupIncomplete: false, definitive: true, operationBlocked: true }), false);
  assert.equal(newAgentMod.canDiscardFailedAgentLaunch({ hasFailure: true, creating: false, uncertain: false, desktopSetupIncomplete: false, definitive: false }), false);

  const snap = { ownerScope: 's1', generation: 1, formRevision: 2, draftKey: 'd', fingerprint: 'f' };
  assert.equal(newAgentMod.matchesDiscardSnapshot(snap, { ...snap }), true);
  assert.equal(newAgentMod.matchesDiscardSnapshot(snap, { ...snap, formRevision: 3 }), false);

  // Worker workspace real target mapping & initial load preservation (P1-07)
  assert.deepEqual(workerSyncMod.resolveFoldWorkspaceTarget({ isPersonaChat: true, sidebarShowsTasks: true, hasActiveWorker: true }), { workbenchTab: 0 });
  assert.deepEqual(workerSyncMod.resolveFoldWorkspaceTarget({ isPersonaChat: true, sidebarShowsTasks: true, hasActiveWorker: true, rememberedTab: 'files' }), { workbenchTab: 1, toolsTab: 0 });
  assert.deepEqual(workerSyncMod.resolveFoldWorkspaceTarget({ isPersonaChat: true, sidebarShowsTasks: true, hasActiveWorker: true, explicitTab: 'terminal' }), { workbenchTab: 1, toolsTab: 2 });

  const initial = workerSyncMod.reconcileWorkerSubjectChange('', 'mac:s1', { files: ['f1'] });
  assert.equal(initial.changed, true);
  assert.deepEqual(initial.clearedTabs, []);
  assert.deepEqual(initial.nextStacks, { files: ['f1'] });

  const switched = workerSyncMod.reconcileWorkerSubjectChange('mac:s1', 'mac:s2', { files: ['f1'], terminal: ['t1'], tasks: ['tk'] });
  assert.deepEqual(switched.clearedTabs, ['files', 'terminal']);
  assert.deepEqual(switched.nextStacks, { tasks: ['tk'] });

  // Hidden terminal defers grid-to-string rendering completely (P2-10)
  const pause = new workerSyncMod.TerminalRenderPauseController(true);
  let renders = 0;
  const onUpdate = () => { if (pause.markDirty()) renders++; };
  onUpdate();
  assert.equal(renders, 1);
  assert.deepEqual(pause.setVisible(false), { flushed: false, dirty: false });
  for (let i = 0; i < 100; i++) onUpdate();
  assert.equal(renders, 1, 'hidden terminal must perform zero renders');
  const resumed = pause.setVisible(true);
  assert.deepEqual(resumed, { flushed: false, dirty: true });
  if (resumed.dirty) renders++;
  assert.equal(renders, 2, 'resume renders exactly once');
});

test('Localization parity: 13 new Wave 64 keys and reused UI keys exist across all 4 locales', () => {
  const required = [
    'assistant_new_segment_action',
    'assistant_new_segment_title',
    'assistant_new_segment_body',
    'assistant_new_segment_direction_body',
    'assistant_new_segment_summary',
    'assistant_new_segment_summary_hint',
    'assistant_new_segment_none',
    'assistant_new_segment_none_hint',
    'assistant_new_segment_busy',
    'assistant_new_segment_unavailable',
    'assistant_new_segment_done',
    'composer_queue_unconfirmed',
    'agent_launch_discard_hint',
    'discard',
    'close',
    'retry',
    'card_action_dismiss',
    'assistant_model_switch_uncertain'
  ];
  for (const locale of ['base', 'en_US', 'ja_JP', 'zh_CN']) {
    const dir = resolve(root, `entry/src/main/resources/${locale}/element`);
    const map = new Map();
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json')) continue;
      const data = JSON.parse(readFileSync(resolve(dir, file), 'utf8'));
      if (Array.isArray(data.string)) {
        for (const entry of data.string) map.set(entry.name, entry.value);
      }
    }
    for (const key of required) {
      assert.ok(map.has(key), `${locale} missing key ${key}`);
      assert.ok(String(map.get(key)).trim().length > 0, `${locale} empty value for ${key}`);
    }
  }
});

test('Index.ets launch discard callbacks preserve unsent content on Close and reject stale snapshots or live blocked ops', () => {
  const indexSrc = readText('entry/src/main/ets/models/ShellAgentLaunch.ets');
  const extract = (name) => {
    const m = indexSrc.match(new RegExp(`  ${name}\\([^\\n]*`));
    assert.ok(m, `missing ${name}`);
    const start = m.index;
    const open = indexSrc.indexOf('{', start);
    let depth = 1;
    let i = open + 1;
    while (i < indexSrc.length && depth > 0) {
      if (indexSrc[i] === '{') depth++;
      else if (indexSrc[i] === '}') depth--;
      i++;
    }
    return indexSrc.slice(start, i);
  };
  const body = [
    'currentDiscardSnapshot',
    'canDiscardCurrentAgentLaunch',
    'hasUnsentAgentLaunchContent',
    'closeNewAgentSheet',
    'discardFailedAgentLaunch'
  ].map(extract).join('\n');
  const Harness = new Function(
    'canDiscardFailedAgentLaunch', 'hasUnsentFailedLaunchContent', 'matchesDiscardSnapshot',
    'return ' + stripTypeScriptTypes(`class H {\n${body}\n}`)
  )(
    newAgentMod.canDiscardFailedAgentLaunch,
    newAgentMod.hasUnsentFailedLaunchContent,
    newAgentMod.matchesDiscardSnapshot
  );

  let savedDrafts = [];
  let canceledUploads = 0;
  let resetAttachments = 0;
  let clearedForward = 0;
  let blocked = false;
  const h = new Harness();
  Object.assign(h, {
    agentModel: { scope: () => 'hub:1', connectionGeneration: () => 1, operationBlocked: () => blocked, saveView: async (k, v) => { savedDrafts.push([k, v]); } },
    agentFormRevision: 3,
    agentDraftKey: () => 'draft:1',
    agentFingerprint: () => 'fp:1',
    startFailure: 'bad_request',
    creatingAgent: false,
    startFailureUncertain: false,
    startFailureDesktopSetup: false,
    startFailureDefinitive: true,
    newTask: 'unsent prompt',
    agentPermissionMode: 'auto',
    startInNewWorktree: true,
    startWorktreeBranch: 'feat/x',
    agentErrorHeight: 40,
    showSheet: true,
    agentWaitingForReconnect: true,
    agentReconnectRetry: { disarm() {} },
    newAgentAttachments: { hasItems: true, uploading: false, needsPostStartDelivery: () => false, cancelUploads() { canceledUploads++; }, reset() { resetAttachments++; } },
    chatForward: { newFor: () => ({ id: 'fwd1' }), clearNew() { clearedForward++; } }
  });

  // Close is non-destructive: preserves prompt, attachments, and forwarded content
  h.closeNewAgentSheet();
  assert.equal(h.showSheet, false);
  assert.equal(h.newTask, 'unsent prompt');
  assert.equal(canceledUploads, 0);
  assert.equal(resetAttachments, 0);
  assert.equal(clearedForward, 0);
  assert.equal(savedDrafts.length, 0);

  // Stale snapshot cannot discard a newer form
  h.showSheet = true;
  const oldSnap = h.currentDiscardSnapshot();
  h.agentFormRevision = 4;
  h.discardFailedAgentLaunch(oldSnap);
  assert.equal(h.newTask, 'unsent prompt');
  assert.equal(clearedForward, 0);

  // Live operationBlocked flipped to true blocks destructive discard
  const curSnap = h.currentDiscardSnapshot();
  blocked = true;
  h.discardFailedAgentLaunch(curSnap);
  assert.equal(h.newTask, 'unsent prompt');

  // Matching snapshot with definitive unblocked failure discards cleanly
  blocked = false;
  h.discardFailedAgentLaunch(curSnap);
  assert.equal(h.newTask, '');
  assert.equal(h.startFailure, '');
  assert.equal(h.showSheet, false);
  assert.equal(canceledUploads, 1);
  assert.equal(resetAttachments, 1);
  assert.equal(clearedForward, 1);
  assert.deepEqual(savedDrafts, [['draft:1', '']]);

  // R2-09: stale Close snapshot cannot close a newer sheet or disarm reconnect
  h.showSheet = true;
  h.sheetKind = 'newagent';
  h.agentFormRevision = 10;
  h.agentWaitingForReconnect = true;
  const staleCloseSnap = h.currentDiscardSnapshot();
  h.agentFormRevision = 11;
  h.closeNewAgentSheet(staleCloseSnap);
  assert.equal(h.showSheet, true);
  assert.equal(h.agentWaitingForReconnect, true);
});

test('R3 regressions: fail-closed launch codes, 409 epoch validation, uncertainty cleanup, poll opId guard, mid-read memory, 1-to-1 follow-up match & FoldInspectorPanel worker sync', async () => {
  // R2-01: broad prefixes & omitted definitive are NOT discardable; 409/425/499 fail closed as uncertain
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'invalid_response', status: 0 }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'missing_response_body', status: 0 }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'weird_error', status: 0 }).definitive, false);
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'codex_needs_prompt', status: 0 }).definitive, true);
  for (const ambiguousStatus of [409, 425, 499]) {
    const cls = newAgentMod.classifyAgentLaunchFailure({ message: 'rejected', status: ambiguousStatus });
    assert.equal(cls.definitive, false, `HTTP ${ambiguousStatus} must not be definitive`);
    assert.equal(cls.uncertain, true, `HTTP ${ambiguousStatus} must fail closed as uncertain`);
    const conflict = newAgentMod.classifyAgentLaunchFailure({ status: ambiguousStatus, code: 'bad_request', message: 'bad_request' });
    assert.equal(conflict.definitive, false, `HTTP ${ambiguousStatus} must override recognized code`);
    assert.equal(conflict.uncertain, true, `HTTP ${ambiguousStatus} + recognized code must stay uncertain`);
  }
  assert.equal(newAgentMod.classifyAgentLaunchFailure({ message: 'bad', status: 422 }).definitive, true);
  assert.equal(newAgentMod.canDiscardFailedAgentLaunch({ hasFailure: true, creating: false, uncertain: false, desktopSetupIncomplete: false }), false);

  // R2-03: 409 recovery with invalid epochs keeps invalidation lock
  for (const badPayload of [{ enabled: true }, { enabled: true, epoch: 0 }, { enabled: true, epoch: -1 }, { enabled: true, epoch: 2.5 }]) {
    let segCalls = 0;
    const ctrl = new AssistantModelSwitchController();
    const row = makeConversationRow('dir-1', 'mac-1');
    const c = makeFakeClient({
      handler: async (path, method) => {
        if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
        if (path.includes('/segments?')) {
          segCalls++;
          return segCalls === 1 ? { enabled: true, epoch: 5 } : badPayload;
        }
        if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
        if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
        if (path.endsWith('/new-segment') && method === 'POST') throw new HttpFailure(409, 'epoch_mismatch');
        return {};
      }
    });
    await ctrl.load(c, row);
    assert.equal(await ctrl.startNewSegment(c, row, 'summary'), false);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(segCalls, 2, `bad epoch ${JSON.stringify(badPayload)} must execute recovery refetch`);
    assert.equal(ctrl.newSegmentEpochInvalidated, true, `bad epoch ${JSON.stringify(badPayload)} must keep lock`);
  }
  // Positive control: valid epoch clears invalidation lock
  {
    let segCalls = 0;
    const ctrlOk = new AssistantModelSwitchController();
    const row = makeConversationRow('dir-1', 'mac-1');
    const cOk = makeFakeClient({
      handler: async (path, method) => {
        if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
        if (path.includes('/segments?')) { segCalls++; return segCalls === 1 ? { enabled: true, epoch: 5 } : { enabled: true, epoch: 6 }; }
        if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
        if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
        if (path.endsWith('/new-segment') && method === 'POST') throw new HttpFailure(409, 'epoch_mismatch');
        return {};
      }
    });
    await ctrlOk.load(cOk, row);
    assert.equal(await ctrlOk.startNewSegment(cOk, row, 'summary'), false);
    await new Promise((r) => setTimeout(r, 0));
    assert.equal(segCalls, 2);
    assert.equal(ctrlOk.newSegmentEpochInvalidated, false, 'valid epoch 6 must clear invalidation lock');
    assert.equal(ctrlOk.segmentEpoch, 6);
  }

  // R2-12: uncertain -> retry -> definitive 400 clears own uncertainty so next segment succeeds
  let step = 0;
  const ctrlUnc = new AssistantModelSwitchController();
  const rowUnc = makeConversationRow('dir-1', 'mac-1');
  const cUnc = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 4 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        step++;
        if (step === 1) return { operation_id: body.operation_id, phase: 'in_doubt', epoch: 4 };
        if (step === 2) throw new HttpFailure(400, 'invalid_carry');
        return { operation_id: body.operation_id, phase: 'active', epoch: 5 };
      }
      return {};
    }
  });
  await ctrlUnc.load(cUnc, rowUnc);
  assert.equal(await ctrlUnc.startNewSegment(cUnc, rowUnc, 'summary'), false);
  assert.equal(ctrlUnc.switchUncertain, true);
  assert.equal(await ctrlUnc.startNewSegment(cUnc, rowUnc, 'summary'), false);
  assert.equal(ctrlUnc.switchUncertain, false);
  assert.equal(ctrlUnc.uncertainOperationId, '');
  assert.equal(await ctrlUnc.startNewSegment(cUnc, rowUnc, 'none'), true);
  assert.equal(ctrlUnc.segmentEpoch, 5);

  // Echoed operation_id on in_doubt keeps retry gate aligned; success without epoch bumps segmentEpoch
  let echoStep = 0;
  const ctrlEcho = new AssistantModelSwitchController();
  const cEcho = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 4 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        echoStep++;
        if (echoStep === 1) return { operation_id: 'echoed-op-42', phase: 'in_doubt', epoch: 4 };
        assert.equal(body.operation_id, 'echoed-op-42');
        return { operation_id: 'echoed-op-42', phase: 'active' }; // missing epoch
      }
      return {};
    }
  });
  await ctrlEcho.load(cEcho, rowUnc);
  assert.equal(await ctrlEcho.startNewSegment(cEcho, rowUnc, 'summary'), false);
  assert.equal(ctrlEcho.newSegmentOpId, 'echoed-op-42');
  assert.equal(ctrlEcho.uncertainOperationId, 'echoed-op-42');
  assert.equal(await ctrlEcho.startNewSegment(cEcho, rowUnc, 'summary'), true);
  assert.equal(ctrlEcho.segmentEpoch, 5, 'missing epoch on success bumps epoch + 1');

  const waitUntil = async (pred, timeoutMs = 6000) => {
    const deadline = Date.now() + timeoutMs;
    while (Date.now() < deadline) {
      if (pred()) return;
      await new Promise((r) => setTimeout(r, 40));
    }
    assert.ok(pred(), 'timed out waiting for async poll state');
  };

  // R2-04: poll with mismatched & missing operation_id is ignored without mutating state AND recovers on next valid poll
  let misPollCount = 0;
  const ctrlMis = new AssistantModelSwitchController();
  const rowMis = makeConversationRow('dir-1', 'mac-1');
  const cMis = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 2 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') return { operation_id: body.operation_id, phase: 'preparing', epoch: 2 };
      if (path.includes('/switch/')) {
        misPollCount++;
        const reqOp = path.split('/switch/')[1].split('?')[0];
        if (misPollCount === 1) return { operation_id: 'wrong-op-id', phase: 'active', epoch: 99 };
        if (misPollCount === 2) return { phase: 'active', epoch: 88 }; // missing operation_id
        return { operation_id: reqOp, phase: 'active', epoch: 3 };
      }
      return {};
    }
  });
  await ctrlMis.load(cMis, rowMis);
  assert.equal(await ctrlMis.startNewSegment(cMis, rowMis, 'summary'), true);
  await waitUntil(() => misPollCount >= 1);
  assert.equal(ctrlMis.segmentEpoch, 2);
  assert.equal(ctrlMis.newSegmentDoneRevision, 0);
  assert.equal(ctrlMis.newSegmentBusy, true, 'still polling after first mismatched opId');
  await waitUntil(() => !ctrlMis.newSegmentBusy);
  assert.equal(misPollCount, 3);
  assert.equal(ctrlMis.segmentEpoch, 3, 'recovers and commits valid matching poll');
  assert.equal(ctrlMis.newSegmentDoneRevision, 1);
  await new Promise((r) => setTimeout(r, 1100));
  assert.equal(misPollCount, 3, 'polling stops after commit');

  // R2-04 bounded mismatch exhaustion + R4-01 differing POST opId retry alignment
  let badPollCount = 0;
  let deadPostStep = 0;
  const ctrlDead = new AssistantModelSwitchController();
  const cDead = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 2 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        deadPostStep++;
        if (deadPostStep === 1) return { operation_id: 'srv-op-B', phase: 'preparing', epoch: 2 };
        assert.equal(body.operation_id, 'srv-op-B');
        return { operation_id: 'srv-op-B', phase: 'active', epoch: 3 };
      }
      if (path.includes('/switch/')) { badPollCount++; return { operation_id: 'other-op', phase: 'active', epoch: 99 }; }
      return {};
    }
  });
  await ctrlDead.load(cDead, rowMis);
  assert.equal(await ctrlDead.startNewSegment(cDead, rowMis, 'summary'), true);
  await waitUntil(() => !ctrlDead.newSegmentBusy);
  assert.equal(badPollCount, 4);
  assert.equal(ctrlDead.segmentEpoch, 2);
  assert.equal(ctrlDead.newSegmentDoneRevision, 0);
  assert.equal(ctrlDead.switchUncertain, true);
  assert.equal(ctrlDead.newSegmentOpId, 'srv-op-B');
  assert.equal(ctrlDead.uncertainOperationId, 'srv-op-B');
  assert.equal(await ctrlDead.startNewSegment(cDead, rowMis, 'summary'), true, 'retry succeeds using aligned server opId');
  assert.equal(ctrlDead.segmentEpoch, 3);

  // R4-01 (in_doubt poll with differing POST opId) + R4-03 (preparing epoch 6 -> active without epoch stays 6)
  let r4PostStep = 0;
  let r4PollStep = 0;
  const ctrlR4 = new AssistantModelSwitchController();
  const cR4 = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 5 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        r4PostStep++;
        if (r4PostStep === 1) return { operation_id: 'srv-op-C', phase: 'preparing', epoch: 6 };
        assert.equal(body.operation_id, 'srv-op-C');
        return { operation_id: 'srv-op-C', phase: 'preparing', epoch: 6 };
      }
      if (path.includes('/switch/')) {
        r4PollStep++;
        if (r4PollStep === 1) return { operation_id: 'srv-op-C', phase: 'in_doubt' };
        return { operation_id: 'srv-op-C', phase: 'active' }; // omitted epoch
      }
      return {};
    }
  });
  await ctrlR4.load(cR4, rowMis);
  assert.equal(await ctrlR4.startNewSegment(cR4, rowMis, 'summary'), true);
  await waitUntil(() => !ctrlR4.newSegmentBusy);
  assert.equal(ctrlR4.switchUncertain, true);
  assert.equal(ctrlR4.newSegmentOpId, 'srv-op-C');
  assert.equal(ctrlR4.uncertainOperationId, 'srv-op-C');
  assert.equal(await ctrlR4.startNewSegment(cR4, rowMis, 'summary'), true);
  await waitUntil(() => !ctrlR4.newSegmentBusy);
  assert.equal(ctrlR4.segmentEpoch, 6, 'preparing epoch 6 followed by active without epoch must NOT double-advance to 7');
  assert.equal(ctrlR4.newSegmentDoneRevision, 1);

  // R5: A/in_doubt -> retry A -> B/preparing -> B/failed clears transferred uncertainty so fresh op succeeds
  let r5PostStep = 0;
  let r5PollStep = 0;
  const ctrlR5 = new AssistantModelSwitchController();
  const cR5 = makeFakeClient({
    handler: async (path, method, body) => {
      if (path.endsWith('/segments') && !path.includes('conversations/')) return { enabled: true };
      if (path.includes('/segments?')) return { enabled: true, epoch: 3 };
      if (path.includes('/launchers?purpose=')) return { launchers: [{ name: 'claude', runtime: 'claude' }], default: { provider: 'claude' } };
      if (path.includes('/models?purpose=')) return { models: [{ id: 'default', name: 'Default' }] };
      if (path.endsWith('/new-segment') && method === 'POST') {
        r5PostStep++;
        if (r5PostStep === 1) return { operation_id: 'seg-A', phase: 'in_doubt', epoch: 3 };
        if (r5PostStep === 2) {
          assert.equal(body.operation_id, 'seg-A');
          return { operation_id: 'seg-B', phase: 'preparing', epoch: 3 };
        }
        return { operation_id: body.operation_id, phase: 'active', epoch: 4 };
      }
      if (path.includes('/switch/')) {
        r5PollStep++;
        return { operation_id: 'seg-B', phase: 'failed', error: 'segment_failed' };
      }
      return {};
    }
  });
  await ctrlR5.load(cR5, rowMis);
  assert.equal(await ctrlR5.startNewSegment(cR5, rowMis, 'summary'), false);
  assert.equal(ctrlR5.uncertainOperationId, 'seg-A');
  assert.equal(ctrlR5.newSegmentOpId, 'seg-A');
  assert.equal(await ctrlR5.startNewSegment(cR5, rowMis, 'summary'), true);
  assert.equal(ctrlR5.uncertainOperationId, 'seg-B', 'pending retry transfers owned uncertainty from A to B');
  await waitUntil(() => !ctrlR5.newSegmentBusy);
  assert.equal(r5PollStep, 1);
  assert.equal(ctrlR5.uncertainOperationId, '', 'terminal failure on B clears transferred uncertainty');
  assert.equal(ctrlR5.switchUncertain, false);
  assert.equal(await ctrlR5.startNewSegment(cR5, rowMis, 'none'), true, 'fresh operation succeeds after transferred B failure');
  assert.equal(ctrlR5.segmentEpoch, 4);

  // R2-05: two coordinators sharing one memory — B saves mid-read, A yields to B's fresher entry
  const shared = new readingMod.DirectionReadingMemory(10);
  const coordA = new readingMod.DirectionReadingCoordinator(shared);
  const coordB = new readingMod.DirectionReadingCoordinator(shared);
  const mk = readingMod.DirectionReadingMemory.key('hub', 'mgr', 'd1');
  const aStart = coordA.begin('k1', mk, false, undefined, 'h1');
  coordB.begin('k1', mk, false, 5, 'h1');
  coordB.save({ id: 'from-B', offset: -10, atEnd: false });
  const aRes = coordA.applyLoaded('k1', JSON.stringify({ id: 'stale-disk', offset: 99, atEnd: false, clearFloorSeq: 5 }), aStart.remembered, 5, 'h1', aStart.hasMemory);
  assert.equal(aRes.cancelled, false);
  assert.equal(aRes.anchor.id, 'from-B');
  // Late load for an old key does not mutate current key state
  const late = coordA.applyLoaded('old-key', JSON.stringify({ id: 'x', offset: 0, atEnd: false }), undefined, 5, 'h1', false);
  assert.equal(late.cancelled, true);

  // R2-05 known positive floor transition (12 -> 15): B saves valid floor-15 entry while A reads floor 12 -> A cancels without deleting B!
  const sharedFloor = new readingMod.DirectionReadingMemory(10);
  const fA = new readingMod.DirectionReadingCoordinator(sharedFloor);
  const fB = new readingMod.DirectionReadingCoordinator(sharedFloor);
  const fStart = fA.begin('k1', mk, false, 12, 'h1');
  fB.begin('k1', mk, false, 15, 'h1');
  fB.save({ id: 'valid-floor-15', offset: -8, atEnd: false });
  const fRes = fA.applyLoaded('k1', JSON.stringify({ id: 'old-floor-12', offset: 0, atEnd: false, clearFloorSeq: 12 }), fStart.remembered, 15, 'h1', fStart.hasMemory);
  assert.equal(fRes.cancelled, true);
  assert.equal(sharedFloor.get(mk)?.id, 'valid-floor-15', 'transition cancellation must NOT delete B newer valid floor-15 anchor');

  // R4-02: skipMemory=true with unchanged live floor 15 must NOT delete B's newer valid floor-15 entry on stale disk read
  const skipMem = new readingMod.DirectionReadingMemory(10);
  const sA = new readingMod.DirectionReadingCoordinator(skipMem);
  const sB = new readingMod.DirectionReadingCoordinator(skipMem);
  const sStart = sA.begin('k1', mk, true, 15, 'h1');
  sB.begin('k1', mk, false, 15, 'h1');
  sB.save({ id: 'b-valid-15', offset: -6, atEnd: false });
  const sRes = sA.applyLoaded('k1', JSON.stringify({ id: 'old-disk-12', offset: 0, atEnd: false, clearFloorSeq: 12 }), sStart.remembered, 15, 'h1', sStart.hasMemory);
  assert.equal(sRes.cancelled, true);
  assert.equal(skipMem.get(mk)?.id, 'b-valid-15', 'skipMemory stale disk read must preserve B newer valid floor-15 anchor');

  // Mid-read delete/clear must not resurrect stale remembered snapshot from begin(), and deleting missing key must not grow revisions
  const delMem = new readingMod.DirectionReadingMemory(2);
  const dA = new readingMod.DirectionReadingCoordinator(delMem);
  delMem.set(mk, { id: 'old-mem', offset: -4, atEnd: false, clearFloorSeq: 5 });
  const dStart = dA.begin('k1', mk, false, 5, 'h1');
  delMem.delete(mk);
  delMem.delete('never-stored-key');
  assert.equal(delMem.revision('never-stored-key'), 0);
  const dRes = dA.applyLoaded('k1', '', dStart.remembered, 5, 'h1', dStart.hasMemory);
  assert.equal(dRes.anchor.atEnd, true, 'mid-read delete must not resurrect old-mem');
  // Whitespace-only live stream must not emit empty assistant placeholder
  assert.equal(interjectionMod.placeLivePreviewAndOutbox({ liveText: ' \n\t ', streamOwnerSeq: -1, latestEchoedUserSeq: 1 }).placement, 'none');

  // R2-07: true 1-to-1 wire-entry consumption (duplicate text, both orders, conflicting IDs, malformed summary)
  const dupWire = { queued: [{ id: 'a', text: 'repeat' }], queued_relayed: 0, queued_unconfirmed: [] };
  assert.equal(withdrawnMod.countUnmatchedPendingFollowUps([{ id: 'a', text: 'repeat' }, { id: 'b', text: 'repeat' }], dupWire), 1);
  assert.equal(withdrawnMod.countUnmatchedPendingFollowUps([{ id: 'b', text: 'repeat' }, { id: 'a', text: 'repeat' }], dupWire), 1);
  assert.equal(withdrawnMod.countUnmatchedPendingFollowUps([{ id: 'b', text: 'repeat' }], dupWire), 1);
  assert.deepEqual(withdrawnMod.mergeWithdrawnQueuedIdsIntoSummary({ withdrawn_queued_ids: ['w1'] }, { withdrawn_queued_ids: 'bad' }), ['w1']);

  // R2-02: FoldInspectorPanel extracted-method harness tracks active_worker_session_id & preserves hidden reset intent
  const foldSrc = readText('entry/src/main/ets/components/FoldInspectorPanel.ets');
  const extractMethod = (name) => {
    const re = new RegExp(`\\n  (?:@Computed\\s+)?(?:private\\s+)?(?:get\\s+)?${name}\\(`);
    const m = re.exec(foldSrc);
    assert.ok(m, `missing ${name}`);
    const open = foldSrc.indexOf('{', m.index);
    let depth = 1, i = open + 1;
    while (i < foldSrc.length && depth > 0) {
      if (foldSrc[i] === '{') depth++;
      else if (foldSrc[i] === '}') depth--;
      i++;
    }
    return foldSrc.slice(m.index + 1, i).replace(/@Computed\s+/, '');
  };
  const foldBody = ['followedSelectionKey', 'followedSelectionChanged', 'applyWorkerWorkspaceSync', 'workbenchTabChanged', 'sidebarLayoutChanged'].map(extractMethod).join('\n');
  const FoldHarness = new Function('Wire', 'resolveFoldWorkspaceTarget', 'return ' + stripTypeScriptTypes(`class F {\n${foldBody}\n}`))(
    { text: (obj, k) => (obj && typeof obj[k] === 'string' ? obj[k] : '') },
    workerSyncMod.resolveFoldWorkspaceTarget
  );
  const fh = new FoldHarness();
  const selects = [];
  const binds = [];
  let rowData = { active_worker_session_id: 'wA' };
  const owner = { scope: () => 'hub:1', selected: { id: 'c1', kind: 'conversation', key: () => (owner.selected.id ? 'conv:' + owner.selected.id : ''), data: () => rowData } };
  Object.assign(fh, {
    activeOwner: () => owner,
    isTriFold: true,
    workbenchTab: 1,
    embeddedToolsTab: 0,
    explicitToolsTabChosen: false,
    followedWorkerKey: '',
    lastNonEmptyWorkerKey: '',
    pendingWorkerReconcile: false,
    pendingWorkerReset: false,
    boundWorkspaceKey: '',
    refreshMachinesTelemetry: () => {},
    onTabChanged: () => {},
    swarmController: { setVisible: () => {} },
    embeddedWorkspace: { bind: (o) => binds.push(o.selected.data().active_worker_session_id), selectTab: (t) => selects.push(t) }
  });
  fh.followedWorkerKey = fh.followedSelectionKey;
  fh.lastNonEmptyWorkerKey = fh.followedSelectionKey;
  fh.boundWorkspaceKey = fh.followedSelectionKey;
  // Same conversation key, worker changes A -> B while visible
  rowData = { active_worker_session_id: 'wB' };
  fh.followedSelectionChanged();
  assert.equal(binds.at(-1), 'wB');
  assert.equal(fh.workbenchTab, 0, 'worker switch in tri-fold opens chat/workbench 0');
  // Hidden worker change B -> C preserves reset intent until workbenchTab becomes 1 AND clears embeddedToolsTab
  rowData = { active_worker_session_id: 'wC' };
  fh.embeddedToolsTab = 2; // previously on terminal
  fh.followedSelectionChanged();
  assert.equal(binds.at(-1), 'wB', 'hidden B -> C change must defer bind until workbench becomes visible');
  assert.equal(fh.pendingWorkerReconcile, true);
  assert.equal(fh.pendingWorkerReset, true);
  fh.workbenchTab = 1;
  fh.workbenchTabChanged();
  assert.equal(binds.at(-1), 'wC');
  assert.equal(fh.workbenchTab, 0, 'deferred reset opens workbench 0');
  assert.equal(fh.embeddedToolsTab, 0, 'deferred reset clears stale terminal selection to Files (0)');
  assert.equal(selects.at(-1), 0);
  // Explicit native tools tab 1 survives reconciliation without collapsing to 0
  rowData = { active_worker_session_id: 'wD' };
  fh.followedSelectionChanged();
  fh.explicitToolsTabChosen = true;
  fh.embeddedToolsTab = 1;
  fh.workbenchTab = 1;
  fh.workbenchTabChanged();
  assert.equal(binds.at(-1), 'wD', 'deferred bind must run for wD on explicit tab 1');
  assert.equal(fh.pendingWorkerReset, false);
  assert.equal(fh.embeddedToolsTab, 1, 'explicit tools tab 1 must not collapse to files (0)');
  assert.equal(selects.at(-1), 1);
  // Empty selection transient D -> '' -> E while hidden still triggers reset on E
  assert.equal(fh.pendingWorkerReset, false);
  fh.workbenchTab = 0;
  rowData = {};
  owner.selected.id = '';
  fh.followedSelectionChanged();
  assert.equal(fh.followedWorkerKey, '', 'empty selection must clear followedWorkerKey');
  owner.selected.id = 'c1';
  rowData = { active_worker_session_id: 'wE' };
  fh.embeddedToolsTab = 2;
  fh.followedSelectionChanged();
  assert.equal(fh.pendingWorkerReset, true, 'D -> empty -> E must still mark worker reset');
  fh.workbenchTab = 1;
  fh.workbenchTabChanged();
  assert.equal(fh.embeddedToolsTab, 0);
});
