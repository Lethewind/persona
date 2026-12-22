// Requires Node >= 22.18 / 23.6 for flagless .ts type-stripping and node:module registerHooks.
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return nextResolve(specifier, context);
  }
});

const {
  CROSS_PANE_ENVELOPE_PREFIX,
  MAX_CROSS_PANE_BATCH,
  applyComposerDropToDraft,
  crossPaneDropIdentityKey,
  formatCrossPaneComposerSnippet,
  formatCrossPaneDropChipLabel,
  normalizeExternalDropToComposer,
  parseCrossPaneDrop,
  resolveBoardDropAction,
  serializeCrossPaneDrop
} = await import('../entry/src/main/ets/core/DragDropPayload.ts');

const {
  DetachedWindowSyncHub,
  MAX_PENDING_CROSS_WINDOW_DROPS,
  OverflowToastTracker,
  canPublishMainSelection,
  matchesSubWindowIdentity,
  mergeCrossWindowDropsIntoDraft,
  runForgetProfileLifecycle,
  runReconcileScopeLifecycle
} = await import('../entry/src/main/ets/core/DetachedWindowSync.ts');

const readText = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');

test('DragDropPayload 2.0 round-trips all 6 structured kinds with full field fidelity and strict validation', () => {
  const payloads = [
    { kind: 'inbox_item', id: 'in-1', title: 'Review PR', source: 'GitHub', preview: 'LGTM requested', manager: 'hub-a' },
    { kind: 'todo_item', id: 'td-1', title: 'Ship Wave 69', status: 'todo', dueLabel: 'Today', notes: 'Check HAPs', manager: 'hub-a' },
    { kind: 'code_file', path: '/repo/src/app.ets', name: 'app.ets', directory: true, cwd: '/repo' },
    { kind: 'meeting_item', id: 'mt-1', title: 'Design Sync', whenLabel: '14:00', summary: 'Finalize fold UX', manager: 'hub-a' },
    { kind: 'agent_session', machine: 'mac-1', session: 's-42', title: 'Harmony Build', status: 'working', manager: 'hub-a' },
    { kind: 'swarm_worker', machine: 'mac-1', session: 's-42', workerName: 'verifier', role: 'QA', state: 'working' }
  ];
  for (const p of payloads) {
    const encoded = serializeCrossPaneDrop(p);
    assert.ok(encoded.startsWith(CROSS_PANE_ENVELOPE_PREFIX));
    const decoded = parseCrossPaneDrop(encoded);
    assert.ok(decoded !== null, `failed round-trip for ${p.kind}`);
    assert.deepEqual(decoded, p, `field mismatch after round-trip for ${p.kind}`);
    assert.ok(formatCrossPaneComposerSnippet(decoded).length > 0);
    assert.ok(formatCrossPaneDropChipLabel(decoded).length > 0);
  }
  assert.equal(formatCrossPaneComposerSnippet(payloads[2]), '@src/app.ets');
  assert.equal(parseCrossPaneDrop(serializeCrossPaneDrop({ kind: 'code_file', path: '/repo/f.ts', name: 'f.ts', directory: false })).directory, undefined);
  assert.equal(formatCrossPaneDropChipLabel(payloads[5]), '@verifier');
  assert.match(formatCrossPaneComposerSnippet(payloads[3]), /\[Meeting · 14:00\] Design Sync/);
  assert.match(formatCrossPaneComposerSnippet(payloads[4]), /\[Agent · mac-1 · working\] Harmony Build \(@s-42\)/);
  assert.match(formatCrossPaneComposerSnippet(payloads[5]), /\[Swarm · QA · working\] @verifier/);

  // Strict rejection of missing required fields, non-string fields & path traversal
  for (const bad of [
    CROSS_PANE_ENVELOPE_PREFIX + '[]',
    CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"meeting_item","id":"","title":"x"}',
    CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"agent_session","machine":"m1","session":"","title":"x"}',
    CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"swarm_worker","machine":"m1","session":"s1","workerName":""}',
    CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"code_file","path":"../../etc/passwd","name":"passwd"}',
    CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"meeting_item","id":123,"title":"x"}'
  ]) {
    assert.equal(parseCrossPaneDrop(bad), null, `expected reject for ${bad}`);
  }

  // Hostile keys on a VALID discriminator must not leak own properties or pollute Object.prototype
  const hostileJson =
    CROSS_PANE_ENVELOPE_PREFIX +
    '{"kind":"meeting_item","id":"m-hostile","title":"Safe","__proto__":{"polluted":1},"constructor":{"prototype":{"polluted":2}},"prototype":{"polluted":3}}';
  const parsedHostile = parseCrossPaneDrop(hostileJson);
  assert.ok(parsedHostile !== null);
  assert.equal(Object.getPrototypeOf(parsedHostile), Object.prototype);
  assert.equal(Object.hasOwn(parsedHostile, '__proto__'), false);
  assert.equal(Object.hasOwn(parsedHostile, 'constructor'), false);
  assert.equal(Object.hasOwn(parsedHostile, 'prototype'), false);
  assert.equal(Object.hasOwn(parsedHostile, 'polluted'), false);
  assert.equal(({}).polluted, undefined);

  // Own-property enforcement: inherited required fields on Object.prototype must NOT satisfy parser
  const hadTitle = Object.hasOwn(Object.prototype, 'title');
  const hadDir = Object.hasOwn(Object.prototype, 'directory');
  const prevTitle = Object.getOwnPropertyDescriptor(Object.prototype, 'title');
  const prevDir = Object.getOwnPropertyDescriptor(Object.prototype, 'directory');
  try {
    Object.defineProperty(Object.prototype, 'title', { value: 'leaked-title', writable: true, configurable: true });
    Object.defineProperty(Object.prototype, 'directory', { value: true, writable: true, configurable: true });
    assert.equal(
      parseCrossPaneDrop(CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"meeting_item","id":"m-proto"}'),
      null,
      'must reject meeting_item whose title only exists on Object.prototype'
    );
    const codeParsed = parseCrossPaneDrop(
      CROSS_PANE_ENVELOPE_PREFIX + '{"kind":"code_file","path":"/repo/file.ts","name":"file.ts"}'
    );
    assert.ok(codeParsed !== null);
    assert.equal(codeParsed.directory, undefined, 'must not inherit directory from Object.prototype');
  } finally {
    if (hadTitle && prevTitle) Object.defineProperty(Object.prototype, 'title', prevTitle);
    else delete Object.prototype.title;
    if (hadDir && prevDir) Object.defineProperty(Object.prototype, 'directory', prevDir);
    else delete Object.prototype.directory;
  }
});

test('normalizeExternalDropToComposer deduplicates before batch cap and caps plain external text', () => {
  // 1) Duplicate inside the batch cap must NOT starve the MAX_CROSS_PANE_BATCH-th unique item
  const dedupInsideCap = [
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'm-0', title: 'Meeting 0' }) },
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'm-0', title: 'Meeting 0' }) }
  ];
  for (let i = 1; i < MAX_CROSS_PANE_BATCH; i++) {
    dedupInsideCap.push({
      kind: 'text',
      text: serializeCrossPaneDrop({ kind: 'meeting_item', id: `m-${i}`, title: `Meeting ${i}` })
    });
  }
  const dedupResult = normalizeExternalDropToComposer(dedupInsideCap);
  assert.equal(dedupResult.structured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(dedupResult.chipLabels.length, MAX_CROSS_PANE_BATCH);
  assert.equal(dedupResult.snippets.length, MAX_CROSS_PANE_BATCH);
  assert.equal(dedupResult.rejectedCount, 1);
  const dedupIds = dedupResult.structured.map((p) => p.id);
  assert.equal(new Set(dedupIds).size, MAX_CROSS_PANE_BATCH);
  assert.ok(dedupIds.includes(`m-${MAX_CROSS_PANE_BATCH - 1}`));

  // 2) Mixed batch: duplicate plain text matching structured snippet + plain text overflow + unsafe URI + malformed envelope
  const m0Payload = { kind: 'meeting_item', id: 'm-0', title: 'Meeting 0' };
  const m0Snippet = formatCrossPaneComposerSnippet(m0Payload);
  const mixed = [
    { kind: 'text', text: serializeCrossPaneDrop(m0Payload) },
    { kind: 'text', text: m0Snippet }
  ];
  for (let i = 0; i < MAX_CROSS_PANE_BATCH + 3; i++) {
    mixed.push({ kind: 'text', text: `External note ${i}` });
  }
  mixed.push({ kind: 'uri', uri: 'file:///data/sample.png' });
  mixed.push({ kind: 'uri', uri: 'javascript:alert(1)' });
  mixed.push({ kind: 'text', text: CROSS_PANE_ENVELOPE_PREFIX + '{bad-json' });

  const norm = normalizeExternalDropToComposer(mixed);
  assert.equal(norm.structured.length, 1);
  assert.equal(norm.structured[0].id, 'm-0');
  assert.equal(norm.chipLabels.length, 1);
  assert.equal(norm.snippets.length, 1 + MAX_CROSS_PANE_BATCH);
  assert.equal(norm.snippets.filter((s) => s === m0Snippet).length, 1);
  assert.ok(norm.snippets.includes(`External note ${MAX_CROSS_PANE_BATCH - 1}`));
  assert.ok(!norm.snippets.includes(`External note ${MAX_CROSS_PANE_BATCH}`));
  assert.deepEqual(norm.attachments, ['file:///data/sample.png']);
  // 1 dup plain text matching m0 + 3 plain overflow + 1 unsafe URI + 1 malformed = 6
  assert.equal(norm.rejectedCount, 6);
});

test('crossPaneDropIdentityKey deduplicates by canonical identity, not rendered snippet text', () => {
  // Unambiguous composite encoding prevents separator collisions
  assert.notEqual(
    crossPaneDropIdentityKey({ kind: 'inbox_item', id: 'c', title: 'T', manager: 'a:b' }),
    crossPaneDropIdentityKey({ kind: 'inbox_item', id: 'b:c', title: 'T', manager: 'a' })
  );

  // Distinct manager-scoped agent sessions must NOT collapse in identity key or normalizer
  const agentA = { kind: 'agent_session', manager: 'hub-a', machine: 'mac-1', session: 's-42', title: 'Build A' };
  const agentB = { kind: 'agent_session', manager: 'hub-b', machine: 'mac-1', session: 's-42', title: 'Build B' };
  assert.notEqual(crossPaneDropIdentityKey(agentA), crossPaneDropIdentityKey(agentB));
  const agentNorm = normalizeExternalDropToComposer([
    { kind: 'text', text: serializeCrossPaneDrop(agentA) },
    { kind: 'text', text: serializeCrossPaneDrop(agentB) }
  ]);
  assert.equal(agentNorm.structured.length, 2);
  assert.equal(agentNorm.rejectedCount, 0);
  // Same manager/machine/session with changed display metadata MUST deduplicate into 1 slot
  const agentSame = normalizeExternalDropToComposer([
    { kind: 'text', text: serializeCrossPaneDrop(agentA) },
    { kind: 'text', text: serializeCrossPaneDrop({ ...agentA, title: 'Build A Renamed', status: 'done' }) }
  ]);
  assert.equal(agentSame.structured.length, 1);
  assert.equal(agentSame.rejectedCount, 1);

  // Distinct meetings & swarm workers sharing identical rendered display text must both survive
  const colliding = normalizeExternalDropToComposer([
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'meeting-1', title: 'Standup' }) },
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'meeting-2', title: 'Standup' }) },
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'swarm_worker', machine: 'mac-1', session: 's-a', workerName: 'verifier' }) },
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'swarm_worker', machine: 'mac-2', session: 's-b', workerName: 'verifier' }) }
  ]);
  assert.equal(colliding.structured.length, 4);
  assert.equal(colliding.rejectedCount, 0);

  // Same identity with changed display metadata MUST deduplicate into 1 slot
  const sameIdChangedMeta = normalizeExternalDropToComposer([
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'meeting-1', title: 'Standup', whenLabel: '09:00' }) },
    { kind: 'text', text: serializeCrossPaneDrop({ kind: 'meeting_item', id: 'meeting-1', title: 'Standup Updated', whenLabel: '10:00' }) }
  ]);
  assert.equal(sameIdChangedMeta.structured.length, 1);
  assert.equal(sameIdChangedMeta.rejectedCount, 1);

  // MAX_CROSS_PANE_BATCH distinct references sharing identical display text all survive
  const sameTitleBatch = Array.from({ length: MAX_CROSS_PANE_BATCH }, (_, i) => ({
    kind: 'text',
    text: serializeCrossPaneDrop({ kind: 'meeting_item', id: `same-${i}`, title: 'Weekly' })
  }));
  const sameTitleNorm = normalizeExternalDropToComposer(sameTitleBatch);
  assert.equal(sameTitleNorm.structured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(sameTitleNorm.rejectedCount, 0);
  // Plain text identical to an accepted structured snippet is still rejected
  const withDupPlain = normalizeExternalDropToComposer([
    sameTitleBatch[0],
    { kind: 'text', text: formatCrossPaneComposerSnippet({ kind: 'meeting_item', id: 'same-0', title: 'Weekly' }) }
  ]);
  assert.equal(withDupPlain.snippets.length, 1);
  assert.equal(withDupPlain.rejectedCount, 1);
});

test('resolveBoardDropAction maps all payload kinds and returns noop for same-column todos', () => {
  assert.equal(resolveBoardDropAction({ kind: 'todo_item', id: 't1', title: 'A', status: 'todo' }, 'todo').action, 'noop');
  assert.equal(resolveBoardDropAction({ kind: 'todo_item', id: 't1', title: 'A', status: 'todo' }, 'done').action, 'move_todo');
  assert.equal(resolveBoardDropAction({ kind: 'inbox_item', id: 'i1', title: 'B' }, 'in_progress').action, 'promote_inbox_to_todo');
  assert.equal(resolveBoardDropAction({ kind: 'meeting_item', id: 'm1', title: 'C' }, 'todo').action, 'create_meeting_action');
  assert.equal(resolveBoardDropAction({ kind: 'code_file', path: '/a/b.ts', name: 'b.ts' }, 'todo').action, 'attach_context');
  assert.equal(resolveBoardDropAction({ kind: 'agent_session', machine: 'm', session: 's', title: 'D' }, 'done').action, 'attach_context');
  assert.equal(resolveBoardDropAction({ kind: 'swarm_worker', machine: 'm', session: 's', workerName: 'w' }, 'done').action, 'attach_context');
});

test('DetachedWindowSyncHub enforces ownership fencing, separate counters, monotonic syncVersion & target-bound drains', () => {
  const hub = new DetachedWindowSyncHub();

  // Telemetry & drops cannot claim ownership before a main selection is published
  assert.equal(hub.publishMainSelection('', 'hub1', 'm1', 's1', 'T', 0), null);
  assert.equal(hub.publishSwarmTelemetry('scope-a', 'hub-1', 1, 1, 2, 10), null);
  assert.equal(hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'todo_item', id: 'x', title: 'X' }, 11), null);
  assert.equal(hub.currentEnvelope, null);

  const e1 = hub.publishMainSelection('scope-a', 'hub-1', 'm1', 's1', 'Chat 1', 1, 100);
  assert.equal(e1.revision, 1);
  assert.equal(hub.syncVersion, 1);

  // Identical selection does not advance revision or syncVersion
  const e1Dup = hub.publishMainSelection('scope-a', 'hub-1', 'm1', 's1', 'Chat 1', 1, 110);
  assert.equal(e1Dup.revision, 1);
  assert.equal(hub.syncVersion, 1);

  // Cross-scope AND same-scope/different-hub rejected everywhere
  assert.equal(hub.getEnvelope('scope-b', 'hub-1'), null);
  assert.equal(hub.getEnvelope('scope-a', 'hub-2'), null);
  assert.equal(hub.publishSwarmTelemetry('scope-b', 'hub-1', 2, 3, 5), null);
  assert.equal(hub.publishSwarmTelemetry('scope-a', 'hub-2', 2, 3, 5), null);
  assert.equal(hub.enqueueCrossWindowDrop('scope-b', 'hub-1', { kind: 'todo_item', id: 'x', title: 'X' }), null);
  assert.equal(hub.enqueueCrossWindowDrop('scope-a', 'hub-2', { kind: 'todo_item', id: 'x', title: 'X' }), null);
  assert.equal(hub.reconcileDetachedTarget('scope-b', 'hub-1', 'm1', 's1', true).action, 'close');
  assert.equal(hub.reconcileDetachedTarget('scope-a', 'hub-2', 'm1', 's1', true).action, 'close');
  assert.equal(hub.reconcileDetachedTarget('', 'hub-1', 'm1', 's1', true).action, 'close');
  assert.equal(hub.reconcileDetachedTarget('scope-a', '', 'm1', 's1', true).action, 'close');

  // Interleaved telemetry -> drop -> identical telemetry: monotonic syncVersion & separate counters
  const s1 = hub.publishSwarmTelemetry('scope-a', 'hub-1', 2, 3, 5, 200);
  assert.equal(s1.revision, 2);
  assert.equal(hub.syncVersion, 2);
  const mutablePayload = { kind: 'inbox_item', id: 'imm-1', title: 'Original' };
  const dropRec = hub.enqueueCrossWindowDrop('scope-a', 'hub-1', mutablePayload, 210, 'm1', 's1');
  assert.equal(dropRec.dropSeq, 1);
  assert.equal(hub.revision, 2); // envelope revision did not advance for a drop
  assert.equal(hub.syncVersion, 3);
  // Shallow-copy immutability
  mutablePayload.title = 'MUTATED';
  const s2 = hub.publishSwarmTelemetry('scope-a', 'hub-1', 2, 3, 5, 300);
  assert.equal(s2.revision, 2);
  assert.equal(hub.syncVersion, 3); // never rolled backward!

  // Target-bound drain preserves non-matching records, rejects partial targets, and checks immutability
  assert.equal(hub.enqueueCrossWindowDrop('scope-a', 'hub-1', mutablePayload, 211, 'm1', ''), null);
  assert.equal(hub.enqueueCrossWindowDrop('scope-a', 'hub-1', mutablePayload, 212, '', 's1'), null);
  assert.deepEqual(hub.drainPendingDrops('scope-b', 'hub-1', 'm1', 's1'), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-2', 'm1', 's1'), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', ''), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', '', 's1'), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's2'), []);
  const targetDrained = hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's1');
  assert.equal(targetDrained.length, 1);
  assert.equal(targetDrained[0].payload.title, 'Original');

  // Empty target defaults to active selection so drops never leak across conversation switches
  const defaultBound = hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'todo_item', id: 'def-1', title: 'Bound' }, 220);
  assert.equal(defaultBound.targetMachine, 'm1');
  assert.equal(defaultBound.targetSession, 's1');
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's2'), []);
  const drainedDefault = hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's1');
  assert.equal(drainedDefault.length, 1);
  const merged = mergeCrossWindowDropsIntoDraft('Hello', [
    drainedDefault[0],
    { ...drainedDefault[0], payload: { kind: 'code_file', path: '/repo/a.ts', name: 'a.ts', cwd: '/repo' } }
  ], 200);
  assert.match(merged, /Hello/);
  assert.match(merged, /Bound/);
  assert.match(merged, /@a\.ts/);

  // Bounded FIFO overflow drops oldest items; mismatched drains leave all records intact in exact order
  for (let i = 0; i < MAX_PENDING_CROSS_WINDOW_DROPS + 4; i++) {
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'inbox_item', id: `d-${i}`, title: `D${i}` }, 400 + i, 'm1', 's1');
  }
  assert.deepEqual(hub.drainPendingDrops('scope-b', 'hub-1', 'm1', 's1'), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-2', 'm1', 's1'), []);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's999'), []);
  const drained = hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's1');
  assert.deepEqual(
    drained.map((r) => r.payload.id),
    Array.from({ length: MAX_PENDING_CROSS_WINDOW_DROPS }, (_, idx) => `d-${idx + 4}`)
  );
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's1'), []);

  // Reconcile actions: follow returns active metadata; keep on different session MUST NOT leak active title/tab
  assert.deepEqual(hub.reconcileDetachedTarget('scope-a', 'hub-1', 'm1', 's2', true), {
    action: 'follow', targetMachineId: 'm1', targetSessionId: 's1', targetTitle: 'Chat 1', targetTab: 1
  });
  assert.deepEqual(hub.reconcileDetachedTarget('scope-a', 'hub-1', 'm1', 's2', false), {
    action: 'keep', targetMachineId: 'm1', targetSessionId: 's2', targetTitle: '', targetTab: 0
  });
  assert.deepEqual(hub.reconcileDetachedTarget('scope-a', 'hub-1', 'm1', 's1', true), {
    action: 'keep', targetMachineId: 'm1', targetSessionId: 's1', targetTitle: 'Chat 1', targetTab: 1
  });

  // Owner switch purges old owner's drops & resets swarm telemetry
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'todo_item', id: 'old-drop', title: 'Old' }, 500),
    null
  );
  assert.equal(hub.pendingDropCount, 1);
  const switched = hub.publishMainSelection('scope-b', 'hub-2', 'm2', 's9', 'Chat 9', 0, 510);
  assert.equal(switched.swarmCount, 0);
  assert.equal(switched.swarmWorking, 0);
  assert.equal(switched.swarmWorkers, 0);
  assert.equal(hub.pendingDropCount, 0);
  // Re-publish old owner and drain with full target to prove queue was actually purged
  hub.publishMainSelection('scope-a', 'hub-1', 'm1', 's1', 'Chat 1', 1, 512);
  assert.deepEqual(hub.drainPendingDrops('scope-a', 'hub-1', 'm1', 's1'), []);
  hub.publishMainSelection('scope-b', 'hub-2', 'm2', 's9', 'Chat 9', 0, 515);

  // clearForScope keeps monotonic counters, ignores no-ops without bumping syncVersion, and clears matching scope
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-b', 'hub-2', { kind: 'todo_item', id: 'b-drop', title: 'B' }, 520),
    null
  );
  const revBefore = hub.revision;
  const verBefore = hub.syncVersion;
  hub.clearForScope('');
  assert.equal(hub.syncVersion, verBefore);
  assert.ok(hub.getEnvelope('scope-b', 'hub-2') !== null);
  hub.clearForScope('scope-a'); // does not disturb scope-b or bump syncVersion
  assert.equal(hub.syncVersion, verBefore);
  assert.ok(hub.getEnvelope('scope-b', 'hub-2') !== null);
  hub.clearForScope('scope-b');
  assert.equal(hub.getEnvelope('scope-b', 'hub-2'), null);
  assert.equal(hub.pendingDropCount, 0);
  assert.equal(hub.revision, revBefore);
  assert.ok(hub.syncVersion > verBefore);
  assert.equal(hub.reconcileDetachedTarget('scope-b', 'hub-2', 'm2', 's9', false).action, 'close');
  const repubAfterScope = hub.publishMainSelection('scope-b', 'hub-2', 'm2', 's9', 'Chat 9', 0, 530);
  assert.ok(repubAfterScope.revision > revBefore);
  assert.deepEqual(hub.drainPendingDrops('scope-b', 'hub-2', 'm2', 's9'), []);

  // clearForHub clears only matching hub
  hub.publishMainSelection('scope-c', 'hub-3', 'm3', 's3', 'Chat 3', 2, 600);
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-c', 'hub-3', { kind: 'todo_item', id: 'c-drop', title: 'C' }, 610),
    null
  );
  hub.clearForHub('hub-other');
  assert.ok(hub.getEnvelope('scope-c', 'hub-3') !== null);
  hub.clearForHub('hub-3');
  assert.equal(hub.getEnvelope('scope-c', 'hub-3'), null);
  assert.equal(hub.pendingDropCount, 0);
  assert.equal(hub.reconcileDetachedTarget('scope-c', 'hub-3', 'm3', 's3', true).action, 'close');
  hub.publishMainSelection('scope-c', 'hub-3', 'm3', 's3', 'Chat 3', 2, 620);
  assert.deepEqual(hub.drainPendingDrops('scope-c', 'hub-3', 'm3', 's3'), []);

  // clearAll clears everything and preserves monotonicity
  hub.publishMainSelection('scope-d', 'hub-4', 'm4', 's4', 'Chat 4', 0, 700);
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-d', 'hub-4', { kind: 'todo_item', id: 'd-drop', title: 'D' }, 710),
    null
  );
  const revBeforeAll = hub.revision;
  const verBeforeAll = hub.syncVersion;
  hub.clearAll();
  assert.equal(hub.currentEnvelope, null);
  assert.equal(hub.pendingDropCount, 0);
  assert.ok(hub.syncVersion > verBeforeAll);
  assert.equal(hub.reconcileDetachedTarget('scope-d', 'hub-4', 'm4', 's4', false).action, 'close');
  const repubAfterAll = hub.publishMainSelection('scope-d', 'hub-4', 'm4', 's4', 'Chat 4', 0, 720);
  assert.ok(repubAfterAll.revision > revBeforeAll);
  assert.deepEqual(hub.drainPendingDrops('scope-d', 'hub-4', 'm4', 's4'), []);
});

test('runReconcileScopeLifecycle clears synchronously before await so newer owner survives deferred close', async () => {
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'Owner A', 0, 100);
  assert.notEqual(hub.enqueueCrossWindowDrop('scope-a', 'hub-a', { kind: 'todo_item', id: 'drop-a', title: 'A' }, 110), null);

  let resolveCloseA;
  const closeDeferred = new Promise((resolve) => { resolveCloseA = resolve; });
  let clearedCalls = 0;
  let current = true;

  const reconcilePromise = runReconcileScopeLifecycle(
    hub, 'scope-a', 'hub-a', false, ['win-a1', 'win-a2'],
    () => { clearedCalls++; },
    () => true,
    async (target) => {
      if (target === 'win-a1') await closeDeferred;
      else throw new Error('stale epoch should have skipped second target');
    },
    () => current
  );

  // Immediately after starting disconnect (before closeDeferred settles), A MUST already be cleared
  assert.equal(clearedCalls, 1);
  assert.equal(hub.currentEnvelope, null);
  assert.equal(hub.pendingDropCount, 0);

  // Owner B connects and enqueues a drop while A's window close is still pending
  current = false;
  hub.publishMainSelection('scope-b', 'hub-b', 'm2', 's2', 'Owner B', 1, 200);
  assert.notEqual(hub.enqueueCrossWindowDrop('scope-b', 'hub-b', { kind: 'todo_item', id: 'drop-b', title: 'B' }, 210), null);

  resolveCloseA();
  await reconcilePromise;

  // B's envelope and drop MUST survive intact
  assert.equal(hub.currentEnvelope?.ownerScope, 'scope-b');
  assert.equal(hub.currentEnvelope?.hubId, 'hub-b');
  assert.equal(hub.pendingDropCount, 1);
  assert.deepEqual(hub.drainPendingDrops('scope-b', 'hub-b', 'm2', 's2').map((d) => d.payload.id), ['drop-b']);

  // Replaced target is skipped while a live stale target is closed
  const closed = [];
  await runReconcileScopeLifecycle(
    hub, 'scope-c', 'hub-c', true, ['replaced', 'stale'],
    () => {},
    (target) => target === 'stale',
    async (target) => { closed.push(target); },
    () => true
  );
  assert.deepEqual(closed, ['stale']);
});

test('runForgetProfileLifecycle completes A teardown despite concurrent operations while sparing B replacements', async () => {
  // Case 1: Concurrent forget/reconcile on B must NOT cancel A's remaining subwindow or float pulse close
  const hub1 = new DetachedWindowSyncHub();
  hub1.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'Owner A', 0, 100);
  assert.notEqual(hub1.enqueueCrossWindowDrop('scope-a', 'hub-a', { kind: 'todo_item', id: 'drop-a', title: 'A' }, 110), null);

  let resolveCodeA;
  const codeCloseDeferred = new Promise((resolve) => { resolveCodeA = resolve; });
  const closed1 = [];
  let ownersCleared1 = 0;
  let floatClosed1 = 0;

  const forgetA1 = runForgetProfileLifecycle(
    hub1, 'hub-a',
    [{ kind: 'code', hubId: 'hub-a' }, { kind: 'terminal', hubId: 'hub-a' }],
    true,
    () => { ownersCleared1++; },
    (desc) => desc.hubId === 'hub-a',
    async (desc) => {
      closed1.push(`${desc.kind}:${desc.hubId}`);
      if (desc.kind === 'code') await codeCloseDeferred;
    },
    () => true,
    async () => { floatClosed1++; }
  );

  // Sync invalidation already ran before first await
  assert.equal(ownersCleared1, 1);
  assert.equal(hub1.currentEnvelope, null);
  assert.equal(hub1.pendingDropCount, 0);

  // Concurrent forgetProfile('hub-b') + reconcileScope while A's code close is suspended
  await runForgetProfileLifecycle(hub1, 'hub-other', [], false, () => {}, () => false, async () => {}, () => false, async () => {});
  hub1.publishMainSelection('scope-b', 'hub-b', 'm2', 's2', 'Owner B', 1, 200);
  assert.notEqual(hub1.enqueueCrossWindowDrop('scope-b', 'hub-b', { kind: 'todo_item', id: 'drop-b', title: 'B' }, 210), null);
  await runReconcileScopeLifecycle(hub1, 'scope-b', 'hub-b', true, [], () => {}, () => false, async () => {}, () => true);

  resolveCodeA();
  await forgetA1;

  assert.deepEqual(closed1, ['code:hub-a', 'terminal:hub-a']);
  assert.equal(floatClosed1, 1);
  assert.equal(hub1.currentEnvelope?.hubId, 'hub-b');
  assert.equal(hub1.pendingDropCount, 1);

  // Case 2: Replacement terminal window and float pulse owned by B MUST survive A's resumed cleanup
  const hub2 = new DetachedWindowSyncHub();
  hub2.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'Owner A', 0, 100);
  let resolveCodeA2;
  const codeCloseDeferred2 = new Promise((resolve) => { resolveCodeA2 = resolve; });
  const liveOwnerByKind = { code: 'hub-a', terminal: 'hub-a' };
  let liveFloatHub = 'hub-a';
  const closed2 = [];
  let floatClosed2 = 0;

  const forgetA2 = runForgetProfileLifecycle(
    hub2, 'hub-a',
    [{ kind: 'code', hubId: 'hub-a' }, { kind: 'terminal', hubId: 'hub-a' }],
    true,
    () => {},
    (desc) => liveOwnerByKind[desc.kind] === desc.hubId,
    async (desc) => {
      closed2.push(`${desc.kind}:${liveOwnerByKind[desc.kind]}`);
      if (desc.kind === 'code') await codeCloseDeferred2;
    },
    () => liveFloatHub === 'hub-a',
    async () => { floatClosed2++; }
  );

  // B replaces terminal and float pulse while A's code close is suspended
  liveOwnerByKind.terminal = 'hub-b';
  liveFloatHub = 'hub-b';
  hub2.publishMainSelection('scope-b', 'hub-b', 'm2', 's2', 'Owner B', 0, 220);
  assert.notEqual(hub2.enqueueCrossWindowDrop('scope-b', 'hub-b', { kind: 'inbox_item', id: 'b-keep', title: 'Keep' }, 225), null);

  resolveCodeA2();
  await forgetA2;

  assert.deepEqual(closed2, ['code:hub-a']);
  assert.equal(floatClosed2, 0);
  assert.equal(hub2.currentEnvelope?.hubId, 'hub-b');
  assert.equal(hub2.pendingDropCount, 1);
  assert.deepEqual(hub2.drainPendingDrops('scope-b', 'hub-b', 'm2', 's2').map((d) => d.payload.id), ['b-keep']);
});

test('drainFittingDropsForDraft preserves overflowing drops in FIFO order without silent loss', () => {
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-a', 'hub-1', 'm1', 's1', 'Chat 1', 0, 100);
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/a.ts', name: 'a.ts', cwd: '/repo' }, 110, 'm1', 's1'),
    null
  );
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/b.ts', name: 'b.ts', cwd: '/repo' }, 120, 'm1', 's1'),
    null
  );
  // Non-matching target must remain untouched
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/other.ts', name: 'other.ts', cwd: '/repo' }, 130, 'm1', 's2'),
    null
  );

  // Room for "@a.ts" (5 chars + '\n' = 6) after "Hi" (2) => maxLen 8 fits first drop only
  const r1 = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's1', 'Hi', 8);
  assert.equal(r1.nextDraft, 'Hi\n@a.ts');
  assert.equal(r1.mergedCount, 1);
  assert.equal(r1.truncatedCount, 1);
  assert.equal(hub.pendingDropCount, 2); // b.ts + other.ts preserved

  // Full draft merges zero, leaves b.ts queued, and keeps overflowKey stable so repeated retries don't spam toasts
  const rFull = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's1', 'Fulltext', 8);
  assert.equal(rFull.nextDraft, 'Fulltext');
  assert.equal(rFull.mergedCount, 0);
  assert.equal(rFull.truncatedCount, 1);
  assert.ok(rFull.overflowKey.length > 0);
  assert.equal(rFull.overflowKey, r1.overflowKey);
  assert.equal(hub.pendingDropCount, 2);

  // Insufficient reduction still keeps b.ts queued with identical overflowKey
  const rStillTight = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's1', '1234', 8);
  assert.equal(rStillTight.mergedCount, 0);
  assert.equal(rStillTight.overflowKey, r1.overflowKey);
  assert.equal(hub.pendingDropCount, 2);

  // Once user shortens draft, preserved b.ts drains cleanly and overflowKey clears
  const r2 = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's1', '', 20);
  assert.equal(r2.nextDraft, '@b.ts');
  assert.equal(r2.mergedCount, 1);
  assert.equal(r2.truncatedCount, 0);
  assert.equal(r2.overflowKey, '');
  assert.equal(hub.pendingDropCount, 1); // other.ts untouched

  // Oversized single drop on empty draft truncates once without deadlocking queue
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'inbox_item', id: 'big', title: 'Oversized Item Title' }, 140, 'm1', 's1'),
    null
  );
  const rBig = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's1', '', 10);
  assert.equal(rBig.nextDraft.length, 10);
  assert.equal(rBig.mergedCount, 1);
  assert.equal(rBig.truncatedCount, 1);
  assert.ok(rBig.overflowKey.length > 0);
  assert.notEqual(rBig.overflowKey, r1.overflowKey);
  assert.equal(hub.pendingDropCount, 1); // only other.ts remains
});

test('matchesSubWindowIdentity blocks stale observer closes against replacement windows', () => {
  const winA = { hubId: 'hub-a', scope: 'scope-a', machineId: 'm1', sessionId: 's1', openedAtMs: 1001 };
  const winB = { hubId: 'hub-b', scope: 'scope-b', machineId: 'm2', sessionId: 's2', openedAtMs: 1002 };
  const winAReopened = { hubId: 'hub-a', scope: 'scope-a', machineId: 'm1', sessionId: 's1', openedAtMs: 1003 };
  assert.equal(matchesSubWindowIdentity(winA, winA), true);
  assert.equal(matchesSubWindowIdentity(winB, winA), false);
  assert.equal(matchesSubWindowIdentity(winAReopened, winA), false);
  assert.equal(matchesSubWindowIdentity(undefined, winA), false);
  assert.equal(matchesSubWindowIdentity(winA, { ...winA, openedAtMs: 0 }), false);
});

test('applyComposerDropToDraft enforces exact capacity without truncating structured refs or creating orphan chips', () => {
  const meeting = { kind: 'meeting_item', id: 'm1', title: 'Sync' };
  const agent = { kind: 'agent_session', manager: 'hub-a', machine: 'mac-1', session: 's1', title: 'Build' };
  const fileA = { kind: 'code_file', path: '/repo/a.ts', name: 'a.ts', cwd: '/repo' };
  const fileB = { kind: 'code_file', path: '/repo/b.ts', name: 'b.ts', cwd: '/repo' };

  // 1) Full draft + meeting reference
  const rMeetingFull = applyComposerDropToDraft(
    'FULL', normalizeExternalDropToComposer([{ kind: 'text', text: serializeCrossPaneDrop(meeting) }]), 4
  );
  assert.equal(rMeetingFull.nextDraft, 'FULL');
  assert.equal(rMeetingFull.acceptedStructured.length, 0);
  assert.equal(rMeetingFull.capacityRejectedCount, 1);

  // 2) Full draft + agent session
  const rAgentFull = applyComposerDropToDraft(
    'FULL', normalizeExternalDropToComposer([{ kind: 'text', text: serializeCrossPaneDrop(agent) }]), 4
  );
  assert.equal(rAgentFull.nextDraft, 'FULL');
  assert.equal(rAgentFull.acceptedStructured.length, 0);
  assert.equal(rAgentFull.capacityRejectedCount, 1);

  // 3) Full draft + plain text
  const rPlainFull = applyComposerDropToDraft(
    'FULL', normalizeExternalDropToComposer([{ kind: 'text', text: 'hello' }]), 4
  );
  assert.equal(rPlainFull.nextDraft, 'FULL');
  assert.equal(rPlainFull.acceptedPlainCount, 0);
  assert.equal(rPlainFull.capacityRejectedCount, 1);

  // 4) Nearly full draft + oversized structured snippet -> no partial ref or orphan chip
  const meetingSnippet = formatCrossPaneComposerSnippet(meeting);
  const rPartial = applyComposerDropToDraft(
    'Hi', normalizeExternalDropToComposer([{ kind: 'text', text: serializeCrossPaneDrop(meeting) }]),
    'Hi'.length + 1 + meetingSnippet.length - 1
  );
  assert.equal(rPartial.nextDraft, 'Hi');
  assert.equal(rPartial.acceptedStructured.length, 0);
  assert.equal(rPartial.capacityRejectedCount, 1);

  // 5) Exact remaining capacity -> full insertion + chip
  const rExact = applyComposerDropToDraft(
    'Hi', normalizeExternalDropToComposer([{ kind: 'text', text: serializeCrossPaneDrop(meeting) }]),
    'Hi'.length + 1 + meetingSnippet.length
  );
  assert.equal(rExact.nextDraft, 'Hi\n' + meetingSnippet);
  assert.equal(rExact.acceptedStructured.length, 1);
  assert.equal(rExact.acceptedSnippets[0], meetingSnippet);
  assert.equal(rExact.capacityRejectedCount, 0);

  // 6) Mixed batch where only the first reference fits -> only first receives a chip
  const rFirstOnly = applyComposerDropToDraft(
    'Hi',
    normalizeExternalDropToComposer([
      { kind: 'text', text: serializeCrossPaneDrop(fileA) },
      { kind: 'text', text: serializeCrossPaneDrop(fileB) }
    ]),
    'Hi @a.ts'.length
  );
  assert.equal(rFirstOnly.nextDraft, 'Hi @a.ts');
  assert.equal(rFirstOnly.acceptedStructured.length, 1);
  assert.equal(rFirstOnly.acceptedStructured[0].path, '/repo/a.ts');
  assert.equal(rFirstOnly.capacityRejectedCount, 1);

  // 7) Full draft + valid attachment -> attachment remains independently available
  const normWithUri = normalizeExternalDropToComposer([
    { kind: 'text', text: serializeCrossPaneDrop(meeting) },
    { kind: 'uri', uri: 'file:///data/pic.png' }
  ]);
  const rWithUri = applyComposerDropToDraft('FULL', normWithUri, 4);
  assert.equal(rWithUri.acceptedStructured.length, 0);
  assert.equal(rWithUri.capacityRejectedCount, 1);
  assert.deepEqual(normWithUri.attachments, ['file:///data/pic.png']);
});

test('applyComposerDropToDraft keeps chip, draft, and snippet mapping consistent across successive drops', () => {
  // Simulates persistent ConversationComposerDrop host state across separate drag events
  let draft = '';
  let chips = [];
  const snippets = new Map();
  const drop = (payloads, maxLen = 1000) => {
    const norm = normalizeExternalDropToComposer(
      payloads.map((p) => ({ kind: 'text', text: serializeCrossPaneDrop(p) }))
    );
    const existingKeys = new Set(chips.map((c) => crossPaneDropIdentityKey(c)));
    const applied = applyComposerDropToDraft(draft, norm, maxLen, existingKeys);
    if (applied.acceptedStructured.length > 0) {
      for (let i = 0; i < applied.acceptedStructured.length; i++) {
        const item = applied.acceptedStructured[i];
        const key = crossPaneDropIdentityKey(item);
        snippets.set(key, applied.acceptedSnippets[i]);
        chips.push(item);
      }
    }
    if (applied.nextDraft !== draft) draft = applied.nextDraft;
    return applied;
  };

  // 1) Same meeting dropped twice with identical metadata
  const m1 = { kind: 'meeting_item', id: 'meeting-1', title: 'Standup', whenLabel: '09:00' };
  const m1Snippet = formatCrossPaneComposerSnippet(m1);
  assert.equal(drop([m1]).acceptedStructured.length, 1);
  const m1Dup = drop([m1]);
  assert.equal(m1Dup.acceptedStructured.length, 0);
  assert.equal(m1Dup.duplicateStructuredCount, 1);
  assert.equal(draft, m1Snippet);
  assert.equal(chips.length, 1);

  // 2) Same meeting dropped twice with changed metadata -> original chip/draft/mapping stay in sync
  const m1Updated = { kind: 'meeting_item', id: 'meeting-1', title: 'Standup Updated', whenLabel: '10:00' };
  const m1UpdRes = drop([m1Updated]);
  assert.equal(m1UpdRes.acceptedStructured.length, 0);
  assert.equal(m1UpdRes.duplicateStructuredCount, 1);
  assert.equal(draft, m1Snippet);
  assert.equal(chips[0].title, 'Standup');
  assert.equal(snippets.get(crossPaneDropIdentityKey(m1)), m1Snippet);

  // 3) Same agent session with changed status/title -> first wins cleanly
  const a1 = { kind: 'agent_session', manager: 'hub-a', machine: 'mac-1', session: 's-1', title: 'Build', status: 'working' };
  const a1Snippet = formatCrossPaneComposerSnippet(a1);
  assert.equal(drop([a1]).acceptedStructured.length, 1);
  const a1Changed = { ...a1, title: 'Build Done', status: 'done' };
  const a1Dup = drop([a1Changed]);
  assert.equal(a1Dup.acceptedStructured.length, 0);
  assert.equal(a1Dup.duplicateStructuredCount, 1);
  assert.equal(chips.find((c) => c.kind === 'agent_session').title, 'Build');
  assert.equal(snippets.get(crossPaneDropIdentityKey(a1)), a1Snippet);

  // 4) Same swarm worker with changed state -> first wins cleanly
  const w1 = { kind: 'swarm_worker', machine: 'mac-1', session: 's-1', workerName: 'verifier', role: 'QA', state: 'working' };
  const w1Snippet = formatCrossPaneComposerSnippet(w1);
  assert.equal(drop([w1]).acceptedStructured.length, 1);
  const w1Dup = drop([{ ...w1, state: 'done' }]);
  assert.equal(w1Dup.acceptedStructured.length, 0);
  assert.equal(w1Dup.duplicateStructuredCount, 1);
  assert.equal(snippets.get(crossPaneDropIdentityKey(w1)), w1Snippet);

  // 5) Distinct identities with identical rendered text -> both independently represented
  const d1 = { kind: 'meeting_item', id: 'dup-text-1', title: 'Weekly' };
  const d2 = { kind: 'meeting_item', id: 'dup-text-2', title: 'Weekly' };
  const dRes = drop([d1, d2]);
  assert.equal(dRes.acceptedStructured.length, 2);
  assert.equal(dRes.duplicateStructuredCount, 0);

  // 6) Repeated reference mixed with a new reference -> existing skipped, new accepted
  const brandNew = { kind: 'todo_item', id: 'td-new', title: 'Follow Up' };
  const mixRes = drop([m1Updated, brandNew]);
  assert.equal(mixRes.acceptedStructured.length, 1);
  assert.equal(mixRes.acceptedStructured[0].id, 'td-new');
  assert.equal(mixRes.duplicateStructuredCount, 1);
  assert.equal(snippets.get(crossPaneDropIdentityKey(m1)), m1Snippet);

  // 7) Existing reference with insufficient replacement capacity -> original registered state intact
  const tightRes = drop([m1Updated], draft.length);
  assert.equal(tightRes.acceptedStructured.length, 0);
  assert.equal(tightRes.duplicateStructuredCount, 1);
  assert.equal(tightRes.capacityRejectedCount, 0);
  assert.equal(snippets.get(crossPaneDropIdentityKey(m1)), m1Snippet);
});

test('normalizeExternalDropToComposer excludes existing conversation chips before MAX_CROSS_PANE_BATCH', () => {
  const makeMeeting = (n) => ({ kind: 'meeting_item', id: `batch-${n}`, title: `Meeting ${n}` });
  const runBatch = (existingList, incomingList, maxLen = 10000) => {
    const existingKeys = new Set(existingList.map((p) => crossPaneDropIdentityKey(p)));
    const norm = normalizeExternalDropToComposer(
      incomingList.map((p) => ({ kind: 'text', text: serializeCrossPaneDrop(p) })),
      existingKeys
    );
    const applied = applyComposerDropToDraft('', norm, maxLen, existingKeys);
    return { norm, applied };
  };

  const existing8 = Array.from({ length: MAX_CROSS_PANE_BATCH }, (_, i) => makeMeeting(i));
  // 1) Eight existing followed by one new -> new reference accepted
  const r1 = runBatch(existing8, [...existing8, makeMeeting(8)]);
  assert.deepEqual(r1.applied.acceptedStructured.map((p) => p.id), ['batch-8']);
  assert.equal(r1.applied.capacityRejectedCount, 0);

  // 2) Seven existing followed by two new -> both new references accepted
  const existing7 = existing8.slice(0, MAX_CROSS_PANE_BATCH - 1);
  const r2 = runBatch(existing7, [...existing7, makeMeeting(7), makeMeeting(8)]);
  assert.deepEqual(r2.applied.acceptedStructured.map((p) => p.id), ['batch-7', 'batch-8']);

  // 3) Existing followed by eight new -> all eight new accepted
  const new8 = Array.from({ length: MAX_CROSS_PANE_BATCH }, (_, i) => makeMeeting(100 + i));
  const r3 = runBatch(existing8, [...existing8, ...new8]);
  assert.equal(r3.applied.acceptedStructured.length, MAX_CROSS_PANE_BATCH);

  // 4) Existing followed by nine new -> first eight new accepted
  const r4 = runBatch(existing8, [...existing8, ...new8, makeMeeting(199)]);
  assert.equal(r4.applied.acceptedStructured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(r4.applied.acceptedStructured[0].id, 'batch-100');
  assert.equal(r4.applied.acceptedStructured[MAX_CROSS_PANE_BATCH - 1].id, `batch-${100 + MAX_CROSS_PANE_BATCH - 1}`);

  // 5) Existing references only -> no mutation or capacity rejection
  const r5 = runBatch(existing8, existing8, 0);
  assert.equal(r5.applied.acceptedStructured.length, 0);
  assert.equal(r5.applied.nextDraft, '');
  assert.equal(r5.applied.capacityRejectedCount, 0);

  // 6) Existing mixed with insufficient-capacity new -> capacity rejection applies only to new reference
  const r6 = runBatch(existing8, [...existing8, makeMeeting(200)], 2);
  assert.equal(r6.applied.acceptedStructured.length, 0);
  assert.equal(r6.applied.capacityRejectedCount, 1);

  // R9-P2-01: Existing structured ref + matching plain-text record must NOT bypass dedup
  const existingMeeting = { kind: 'meeting_item', id: 'm-plain-dup', title: 'Standup' };
  const existingSnippet = formatCrossPaneComposerSnippet(existingMeeting);
  const existingSet = new Set([crossPaneDropIdentityKey(existingMeeting)]);
  const dupPlainNorm = normalizeExternalDropToComposer(
    [
      { kind: 'text', text: serializeCrossPaneDrop(existingMeeting) },
      { kind: 'text', text: existingSnippet }
    ],
    existingSet
  );
  // 1) No draft mutation when matching plain text accompanies existing structured ref
  const dp1 = applyComposerDropToDraft(existingSnippet, dupPlainNorm, 1000, existingSet);
  assert.equal(dp1.nextDraft, existingSnippet);
  assert.equal(dp1.acceptedStructured.length, 0);
  assert.equal(dp1.acceptedPlainCount, 0);
  // 2) Mixed with one new ref -> only the new ref is inserted
  const newRef = { kind: 'todo_item', id: 't-after-plain-dup', title: 'Next' };
  const dp2Norm = normalizeExternalDropToComposer(
    [
      { kind: 'text', text: serializeCrossPaneDrop(existingMeeting) },
      { kind: 'text', text: existingSnippet },
      { kind: 'text', text: serializeCrossPaneDrop(newRef) }
    ],
    existingSet
  );
  const dp2 = applyComposerDropToDraft(existingSnippet, dp2Norm, 1000, existingSet);
  assert.equal(dp2.acceptedStructured.length, 1);
  assert.equal(dp2.acceptedStructured[0].id, 't-after-plain-dup');
  assert.equal(dp2.acceptedPlainCount, 0);
  // 3) Full draft -> zero capacity rejections for duplicate-only drop
  const dp3 = applyComposerDropToDraft(existingSnippet, dupPlainNorm, existingSnippet.length, existingSet);
  assert.equal(dp3.nextDraft, existingSnippet);
  assert.equal(dp3.capacityRejectedCount, 0);
  // 4) Matching plain text does NOT consume any of the MAX_CROSS_PANE_BATCH plain-text slots
  const uniquePlains = Array.from({ length: MAX_CROSS_PANE_BATCH }, (_, i) => ({ kind: 'text', text: `Unique note ${i}` }));
  const dp4Norm = normalizeExternalDropToComposer(
    [
      { kind: 'text', text: serializeCrossPaneDrop(existingMeeting) },
      { kind: 'text', text: existingSnippet },
      ...uniquePlains
    ],
    existingSet
  );
  assert.equal(dp4Norm.structured.length, 0);
  assert.equal(dp4Norm.snippets.length, MAX_CROSS_PANE_BATCH);
  assert.ok(!dp4Norm.snippets.includes(existingSnippet));
  assert.ok(dp4Norm.snippets.includes(`Unique note ${MAX_CROSS_PANE_BATCH - 1}`));

  // R10-P2-01: Over-cap structured reference + matching plain-text twin must NOT bypass rejection
  const overflowMeetings = Array.from({ length: MAX_CROSS_PANE_BATCH + 1 }, (_, i) => ({
    kind: 'meeting_item',
    id: `ovf-${i}`,
    title: `Overflow ${i}`
  }));
  const overflowSnippet = formatCrossPaneComposerSnippet(overflowMeetings[MAX_CROSS_PANE_BATCH]);
  const ovfNorm = normalizeExternalDropToComposer([
    ...overflowMeetings.map((item) => ({ kind: 'text', text: serializeCrossPaneDrop(item) })),
    { kind: 'text', text: overflowSnippet }
  ]);
  assert.equal(ovfNorm.structured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(ovfNorm.snippets.length, MAX_CROSS_PANE_BATCH);
  assert.ok(!ovfNorm.snippets.includes(overflowSnippet));
  assert.equal(ovfNorm.rejectedCount, 2); // 1 over-cap structured + 1 deduped plain-text twin
  const ovfApplied = applyComposerDropToDraft('', ovfNorm, 10000);
  assert.equal(ovfApplied.acceptedStructured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(ovfApplied.acceptedPlainCount, 0);

  // Same overflow batch followed by MAX_CROSS_PANE_BATCH unique plain texts keeps all plain slots
  const ovfPlains = Array.from({ length: MAX_CROSS_PANE_BATCH }, (_, i) => ({ kind: 'text', text: `External ${i}` }));
  const ovfWithPlains = normalizeExternalDropToComposer([
    ...overflowMeetings.map((item) => ({ kind: 'text', text: serializeCrossPaneDrop(item) })),
    { kind: 'text', text: overflowSnippet },
    ...ovfPlains
  ]);
  assert.equal(ovfWithPlains.structured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(ovfWithPlains.snippets.length, MAX_CROSS_PANE_BATCH * 2);
  assert.ok(!ovfWithPlains.snippets.includes(overflowSnippet));
  assert.ok(ovfWithPlains.snippets.includes(`External ${MAX_CROSS_PANE_BATCH - 1}`));

  // Draft capacity exactly matching the 8 accepted refs produces zero capacity rejections from the suppressed twin
  const exactEightLen = ovfApplied.nextDraft.length;
  const ovfExactApplied = applyComposerDropToDraft('', ovfNorm, exactEightLen);
  assert.equal(ovfExactApplied.acceptedStructured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(ovfExactApplied.acceptedPlainCount, 0);
  assert.equal(ovfExactApplied.capacityRejectedCount, 0);

  // 8 accepted structured refs + unrelated external plain text still accepts the unrelated plain text
  const unrelatedNorm = normalizeExternalDropToComposer([
    ...overflowMeetings.slice(0, MAX_CROSS_PANE_BATCH).map((item) => ({ kind: 'text', text: serializeCrossPaneDrop(item) })),
    { kind: 'text', text: 'Unrelated external note' }
  ]);
  const unrelatedApplied = applyComposerDropToDraft('', unrelatedNorm, 10000);
  assert.equal(unrelatedApplied.acceptedStructured.length, MAX_CROSS_PANE_BATCH);
  assert.equal(unrelatedApplied.acceptedPlainCount, 1);
  assert.ok(unrelatedNorm.snippets.includes('Unrelated external note'));
});

test('OverflowToastTracker dedups per target across chat switches and alternating overflows', () => {
  const tracker = new OverflowToastTracker();
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-a', 'hub-1', 'm1', 's-a', 'Chat A', 0, 100);
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/a1.ts', name: 'a1.ts', cwd: '/repo' }, 110, 'm1', 's-a'),
    null
  );
  // A full -> notify A1
  const rA1 = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-a', 'FULL', 4);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-a', rA1.overflowKey, true), true);
  // Switch to B (no matching drops) -> no notification, MUST NOT clear A1's notified key
  const rBEmpty = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-b', 'hi', 100);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-b', rBEmpty.overflowKey, true), false);
  // Switch back to A still full -> MUST NOT notify again
  const rA1Again = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-a', 'FULL', 4);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-a', rA1Again.overflowKey, true), false);
  // Shorten A -> consume A1, clear A's key
  const rADrained = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-a', '', 20);
  assert.equal(rADrained.mergedCount, 1);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-a', rADrained.overflowKey, true), false);
  // A receives new overflowing A2 -> MUST notify A2
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/a2.ts', name: 'a2.ts', cwd: '/repo' }, 120, 'm1', 's-a'),
    null
  );
  const rA2 = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-a', 'FULL', 4);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-a', rA2.overflowKey, true), true);
  // Alternating with independently overflowing chat C must keep both keys isolated
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-a', 'hub-1', { kind: 'code_file', path: '/repo/c1.ts', name: 'c1.ts', cwd: '/repo' }, 130, 'm1', 's-c'),
    null
  );
  const rC1 = hub.drainFittingDropsForDraft('scope-a', 'hub-1', 'm1', 's-c', 'FULL', 4);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-c', rC1.overflowKey, true), true);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-a', rA2.overflowKey, true), false);
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-c', rC1.overflowKey, true), false);
  // Silent draft-edit retry (notifyOnFull=false) must never notify
  assert.equal(tracker.shouldNotify('scope-a', 'hub-1', 'm1', 's-d', 'new-key', false), false);
});

test('canPublishMainSelection blocks disconnected retained selections while allowing connected and demo', () => {
  assert.equal(canPublishMainSelection(true, false, 'hub-1', true, 'mac-1', 's-1'), true);
  assert.equal(canPublishMainSelection(false, false, 'hub-1', true, 'mac-1', 's-1'), false);
  assert.equal(canPublishMainSelection(false, false, 'hub-1', true, 'mac-1', 's-1'), false); // tab change while disconnected
  assert.equal(canPublishMainSelection(false, true, 'demo', true, 'mac-1', 's-1'), true);
  assert.equal(canPublishMainSelection(true, false, 'hub-1', true, 'mac-1', 's-1'), true); // reconnect
  assert.equal(canPublishMainSelection(true, false, '', true, 'mac-1', 's-1'), false);
  assert.equal(canPublishMainSelection(true, false, 'hub-1', false, 'mac-1', 's-1'), false);
  assert.equal(canPublishMainSelection(true, false, 'hub-1', true, '', 's-1'), false);
  assert.equal(canPublishMainSelection(true, false, 'hub-1', true, 'mac-1', ''), false);
});

test('Wave 69 governance, strictly read-only swarm pulse, live wiring & line ratchets', () => {
  const indexSrc = readText('entry/src/main/ets/pages/Index.ets');
  const convSrc = readText('entry/src/main/ets/components/Conversation.ets');
  const detachedSrc = readText('entry/src/main/ets/components/DetachedWindowPage.ets');
  const fwSrc = readText('entry/src/main/ets/platform/NativeFloatWindow.ets');
  const inspectorSrc = readText('entry/src/main/ets/components/FoldInspectorPanel.ets');
  const controllersSrc = readText('entry/src/main/ets/components/ConversationControllers.ets');

  // File line ratchets
  assert.ok(indexSrc.split('\n').length < 6800, `Index.ets too large: ${indexSrc.split('\n').length}`);
  assert.ok(convSrc.split('\n').length < 6500, `Conversation.ets too large: ${convSrc.split('\n').length}`);

  // DetachedWindowPage.ets locked interactive surface (slots.json:1115)
  assert.equal((detachedSrc.match(/\bButton\(/g) || []).length, 4);
  assert.equal((detachedSrc.match(/\.onClick\(/g) || []).length, 4);
  for (const forbidden of [
    /TapGesture/g, /\.onTouch\(/g, /\.gesture\(/g, /\.priorityGesture\(/g, /\.parallelGesture\(/g,
    /LongPressGesture/g, /PanGesture/g, /SwipeGesture/g, /\.onKeyEvent\(/g, /\.onHover\(/g,
    /\.onDrop\(/g, /\.onDragStart\(/g, /\bToggle\(/g, /\bCheckbox\(/g, /\bSelect\(/g
  ]) {
    assert.equal((detachedSrc.match(forbidden) || []).length, 0, `unexpected interactive handler ${forbidden}`);
  }
  const pillIdx = detachedSrc.indexOf('private pulsePill(');
  assert.ok(pillIdx >= 0);
  const pillEnd = detachedSrc.indexOf('.id(identity)', pillIdx);
  assert.ok(pillEnd > pillIdx, 'pulsePill must end with .id(identity)');
  const pillBlock = detachedSrc.slice(pillIdx, pillEnd + '.id(identity)'.length);
  assert.equal((pillBlock.match(/onClick|TapGesture|onTouch|gesture\(/g) || []).length, 0);
  assert.ok(pillBlock.includes('Circle('));
  assert.equal((pillBlock.match(/\bText\(/g) || []).length, 2);
  const swarmIdx = detachedSrc.indexOf("'float.pulse.swarm'");
  assert.ok(swarmIdx >= 0);
  const swarmCtx = detachedSrc.slice(Math.max(0, swarmIdx - 180), swarmIdx + 40);
  assert.match(swarmCtx, /this\.pulsePill\(/);
  assert.equal((swarmCtx.match(/onClick|onTouch|TapGesture|Button\(/g) || []).length, 0);

  // @ObservedV2 / @Trace / monotonic wrapper / unconditional cleanup wiring
  assert.match(fwSrc, /@ObservedV2\s+export class NativeFloatWindow/);
  assert.match(fwSrc, /@Trace\s+syncRevision:\s*number/);
  assert.match(fwSrc, /readonly syncHub: DetachedWindowSyncHub = new DetachedWindowSyncHub\(\);/);
  assert.match(fwSrc, /const nextVer = this\.syncHub\.syncVersion;/);
  assert.match(fwSrc, /if \(this\.syncRevision !== nextVer\) this\.syncRevision = nextVer;/);
  assert.match(fwSrc, /this\.syncHub\.clearAll\(\);/);
  assert.match(fwSrc, /runReconcileScopeLifecycle\(/);
  assert.match(fwSrc, /runForgetProfileLifecycle\(/);
  assert.match(fwSrc, /isSubWindowDescriptorLive\(/);
  assert.match(fwSrc, /closeSubWindowIfIdentityMatches\(/);
  assert.match(fwSrc, /matchesSubWindowIdentity\(/);

  // Live producer/consumer wiring
  assert.match(controllersSrc, /normalizeExternalDropToComposer\(rawRecords, existingKeys\)/);
  assert.match(controllersSrc, /applyComposerDropToDraft\(host\.model\.draft, norm, Tokens\.maxMessage, existingKeys\)/);
  assert.match(controllersSrc, /applied\.capacityRejectedCount > 0/);
  assert.match(controllersSrc, /tr\('composer_drop_limit_reached'\)/);
  assert.match(controllersSrc, /return crossPaneDropIdentityKey\(payload\);/);
  assert.match(controllersSrc, /Symbols\.agents/);
  assert.match(inspectorSrc, /@Monitor\('activeFleetSwarmText', 'floatWindow\.syncRevision'\)/);
  assert.match(inspectorSrc, /this\.floatWindow\.publishSwarmPulse\(/);
  assert.match(inspectorSrc, /this\.publishFleetSwarmPulse\(\);/);
  assert.match(detachedSrc, /@Monitor\('floatWindow\.syncRevision'\)/);
  assert.match(detachedSrc, /this\.floatWindow\.syncHub\.reconcileDetachedTarget\(/);
  assert.match(detachedSrc, /this\.floatWindow\.closeSubWindowIfIdentityMatches\(/);
  assert.match(indexSrc, /@Monitor\('routes\.detailModel', 'routes\.detailModel\.selected', 'routes\.detailModel\.draftLoading', 'routes\.detailModel\.connected', 'workstation\.foldWorkbenchTab'\)/);
  assert.match(indexSrc, /sel && canPublishMainSelection\(/);
  assert.match(indexSrc, /this\.floatWindow\.publishMainSelection\(/);
  assert.match(indexSrc, /private tryDrainPendingDrops\(notifyOnFull: boolean = true\): void/);
  assert.match(indexSrc, /this\.floatWindow\.drainFittingDropsForMain\(/);
  assert.match(indexSrc, /private dropOverflowToast: OverflowToastTracker = new OverflowToastTracker\(\);/);
  assert.match(indexSrc, /this\.dropOverflowToast\.shouldNotify\(/);
  assert.match(indexSrc, /@Monitor\('routes\.detailModel\.draft'\) onDraftSpaceChanged\(\): void/);
  assert.match(indexSrc, /tr\('composer_drop_limit_reached'\)/);
  assert.match(indexSrc, /@Monitor\('floatWindow\.syncRevision'\)/);
});
