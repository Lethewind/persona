import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const testDir = dirname(fileURLToPath(import.meta.url));
const repoRoot = resolve(testDir, '../..');
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'wave42a:arkts', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'wave42a:client', shortCircuit: true };
    }
    if (specifier === './HubRepository' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'wave42a:repository', shortCircuit: true };
    }
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('/TodoWorkspace.ets')) {
      return { url: 'wave42a:transport', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    if (context.parentURL?.endsWith('.ts') && specifier.startsWith('.')) {
      return { url: new URL(specifier.endsWith('.ts') ? specifier : specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave42a:arkts') {
      return { format: 'module', source: 'export const util = { generateRandomUUID: () => crypto.randomUUID() };', shortCircuit: true };
    }
    if (url === 'wave42a:client') {
      return { format: 'module', source: 'export class ClientModel {}', shortCircuit: true };
    }
    if (url === 'wave42a:repository') {
      return {
        format: 'module',
        source: 'export function segment(v) { return encodeURIComponent(v); } export class HubRepository {}',
        shortCircuit: true
      };
    }
    if (url === 'wave42a:transport') {
      return {
        format: 'module',
        source: 'export class HttpFailure extends Error { constructor(status, code) { super(code); this.status = status; this.code = code; } }',
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const trays = await import('../entry/src/main/ets/models/AssistantTrays.ets');
const tasksKernel = await import('../entry/src/main/ets/core/TasksKernel.ts');
const dueBuckets = await import('../entry/src/main/ets/core/TodoDueBuckets.ts');
const pinnedModel = await import('../entry/src/main/ets/core/PinnedProgressModel.ts');
const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');
const sidebarNav = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
const { TodoWorkspace, TodoWorkspaceItem } = await import('../entry/src/main/ets/models/TodoWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readJson(absPath) {
  return JSON.parse(readFileSync(absPath, 'utf8'));
}

// ── 1. Conversation Tray Wire Contract & Manager-Sorted Tray Replay (#25979/#25849) ─────────

test('ConversationTray monotonic epoch/rev guard and views.json samples replay accurately', () => {
  const viewsFixture = readJson(resolve(repoRoot, 'spec/fixtures/entries/tray/views.json'));
  assert.equal(viewsFixture.cases.length, 3);

  const wholeCase = viewsFixture.cases.find((c) => c.name === 'a_whole_tray');
  const parsedWhole = trays.parseConversationTray(wholeCase.view);
  assert.ok(parsedWhole);
  assert.equal(parsedWhole.epoch, 'b7e1c2a9');
  assert.equal(parsedWhole.rev, 3);

  // Monotonic guard: first snapshot accepted
  let state = trays.acceptConversationTray(undefined, parsedWhole);
  assert.equal(state.accepted, true);
  assert.equal(state.snapshot.tray.rev, 3);

  // Same epoch with lower or equal rev is rejected
  const stale = trays.parseConversationTray({ ...wholeCase.view, rev: 2 });
  const eqRev = trays.parseConversationTray(wholeCase.view);
  assert.equal(trays.acceptConversationTray(state.snapshot, stale).accepted, false);
  assert.equal(trays.acceptConversationTray(state.snapshot, eqRev).accepted, false);

  // Same epoch with higher rev is accepted
  const pastBound = viewsFixture.cases.find((c) => c.name === 'an_entry_past_its_bound');
  const parsedPastBound = trays.parseConversationTray(pastBound.view);
  const higher = trays.acceptConversationTray(state.snapshot, parsedPastBound);
  assert.equal(higher.accepted, true);
  assert.equal(higher.snapshot.tray.rev, 4);

  // New epoch replaces kept tray even if rev resets to 0
  const unknownOld = viewsFixture.cases.find((c) => c.name === 'a_build_that_sorts_nothing_yet');
  const parsedUnknown = trays.parseConversationTray(unknownOld.view);
  const restarted = trays.acceptConversationTray(higher.snapshot, parsedUnknown);
  assert.equal(restarted.accepted, true);
  assert.equal(restarted.snapshot.tray.epoch, 'c4d2');
  assert.equal(restarted.snapshot.tray.rev, 0);

  // Projection of a_whole_tray preserves exact order, roots, uncounted, fresh, shelved, n
  const sampleTodos = [
    { id: 't-hotel', title: 'Hotel booking', origin: 'main', agents: [{ machine_id: 'mac', session_id: 's1' }] },
    { id: 't-trip', title: 'Plan trip', origin: 'main', agents: [] },
    { id: 't-visa', title: 'Visa check', origin: 'main', agents: [] },
    { id: 't-old', title: 'Old dormant step', origin: 'main', agents: [] },
    { id: 't-partner', title: 'Partner wait', origin: 'main', agents: [] },
    { id: 't-client', title: 'Client child', origin: 'main', part_of: 't-partner', agents: [] },
    { id: 't-review', title: 'Review task', origin: 'main', agents: [] },
    { id: 't-done', title: 'Done fresh', origin: 'main', done_at: '2026-12-08T01:00:00Z' },
    { id: 't-seen', title: 'Done seen', origin: 'main', done_at: '2026-12-08T01:00:00Z', seen_at: '2026-12-08T02:00:00Z' }
  ];
  const sampleSessions = [
    ResourceRow.from({ id: 's-free', session_id: 's-free', machine_id: 'mac', manager: 'work', title: 'Manual Agent', state: 'working' }, 'session')
  ];
  const projWhole = trays.projectTrayWithServerEntries(
    parsedWhole,
    sampleTodos,
    sampleSessions,
    [],
    {},
    [],
    'work',
    'g1',
    'main',
    'main',
    Date.parse('2026-12-08T03:00:00Z')
  );
  assert.equal(projWhole.source, 'server');
  assert.equal(projWhole.running.n, 2);
  assert.deepEqual(
    projWhole.running.rows.map((r) => [r.wireKey, r.rootKey, r.uncounted]),
    [
      ['task:t-hotel', 'task:t-trip', false],
      ['task:t-trip', '', false],
      ['task:t-visa', 'task:t-trip', true],
      ['agent:mac/s-free', '', false]
    ]
  );
  assert.deepEqual(projWhole.running.shelved.map((r) => [r.wireKey, r.bucket]), [['task:t-old', 'shelved']]);
  assert.equal(projWhole.verify.n, 0);
  assert.equal(projWhole.parked.n, 1);
  assert.deepEqual(projWhole.parked.rows.map((r) => [r.wireKey, r.rootKey]), [['task:t-partner', ''], ['task:t-client', 'task:t-partner']]);
  assert.equal(projWhole.review.n, 1);
  assert.equal(projWhole.finished.n, 1);
  assert.deepEqual(projWhole.finished.rows.map((r) => [r.wireKey, r.fresh]), [['task:t-done', true], ['task:t-seen', false]]);

  // Partial entry: only finished is sorted by server; running falls back cleanly
  const projPastBound = trays.projectTrayWithServerEntries(
    parsedPastBound,
    sampleTodos,
    sampleSessions,
    [],
    {},
    [],
    'work',
    'g1',
    'main',
    'main',
    Date.parse('2026-12-08T03:00:00Z')
  );
  assert.equal(projPastBound.source, 'partial');
  assert.equal(projPastBound.finished.fromServer, true);
  assert.equal(projPastBound.finished.n, 230);
  assert.equal(projPastBound.finished.more, 30);
  assert.equal(projPastBound.running.fromServer, false);

  // Unknown build (`entries: {}`) falls back wholly to client-side grouping
  const projFallback = trays.projectTrayWithServerEntries(
    parsedUnknown,
    sampleTodos,
    sampleSessions,
    [],
    {},
    [],
    'work',
    'g1',
    'main',
    'main',
    Date.parse('2026-12-08T03:00:00Z')
  );
  assert.equal(projFallback.source, 'fallback');
  assert.equal(projFallback.running.fromServer, false);

  // parseConversationTray rejects malformed / non-integer wire inputs
  assert.equal(trays.parseConversationTray({ epoch: 'e1', rev: 1.5, as_of: 1000, entries: {} }), undefined);
  assert.equal(trays.parseConversationTray({ epoch: 'e1', rev: 1, entries: {} }), undefined);
  assert.equal(trays.parseConversationTray({ epoch: 'e1', rev: 1, as_of: 1000, entries: [] }), undefined);
  assert.deepEqual(trays.parseConversationTray({ epoch: 'e1', rev: 1, as_of: 1000, entries: { running: { n: 1.2 } } }), {
    epoch: 'e1',
    rev: 1,
    as_of: 1000,
    entries: {}
  });

  // Server-claimed review / verify / parked task must NOT duplicate inside needsRows
  const nowStr = '2026-12-08T05:00:00Z';
  const contestedTodos = [
    {
      id: 't-rev-overdue',
      title: 'Overdue supervisor review',
      origin: 'c1',
      supervision: { state: 'pending_review', pending_since: '2026-12-08T01:00:00Z' },
      agents: []
    },
    {
      id: 't-user-check',
      title: 'Optional check task',
      origin: 'c1',
      done_at: '2026-12-08T04:00:00Z',
      supervision: { state: 'user_check' },
      agents: []
    }
  ];
  const dedupServerTray = trays.parseConversationTray({
    epoch: 'e2',
    rev: 1,
    as_of: Date.parse(nowStr),
    entries: {
      running: { n: 0 },
      verify: { n: 1, rows: [{ key: 'task:t-user-check' }] },
      parked: { n: 0 },
      review: { n: 1, rows: [{ key: 'task:t-rev-overdue' }] },
      finished: { n: 0 }
    }
  });
  const dedupProj = trays.projectTrayWithServerEntries(
    dedupServerTray,
    contestedTodos,
    [],
    [],
    {},
    [],
    'work',
    'g1',
    'c1',
    'main',
    Date.parse(nowStr)
  );
  assert.deepEqual(dedupProj.needsRows.map((r) => r.wireKey), []);
  assert.deepEqual(dedupProj.review.rows.map((r) => [r.wireKey, r.status]), [['task:t-rev-overdue', 'followup']]);
  assert.deepEqual(dedupProj.verify.rows.map((r) => [r.wireKey, r.status]), [['task:t-user-check', 'checking']]);
  assert.equal(dedupProj.rows.length, 2);
});

test('ConversationTray replays all shared spec/fixtures/entries/tray/cases.json & expected.tray cases', () => {
  const trayCases = readJson(resolve(repoRoot, 'spec/fixtures/entries/tray/cases.json')).cases;
  const entryCases = readJson(resolve(repoRoot, 'spec/fixtures/entries/cases.json')).cases.filter((c) => Boolean(c.expected?.tray));
  assert.ok(trayCases.length >= 9);
  assert.ok(entryCases.length > 0);

  for (const tc of [...trayCases, ...entryCases]) {
    const input = tc.input;
    const expectedTray = tc.expected.tray;
    const wireTray = trays.parseConversationTray({
      epoch: 'fixture-epoch',
      rev: 1,
      as_of: Date.parse(input.now),
      entries: expectedTray
    });
    assert.ok(wireTray, `${tc.name}: expected.tray must parse`);
    const sessions = (input.sessions || []).map((s) =>
      ResourceRow.from({ ...s, id: s.session_id, manager: 'work' }, 'session')
    );
    const proj = trays.projectTrayWithServerEntries(
      wireTray,
      (input.todos || []).map((t) => ({ ...t, manager: 'work' })),
      sessions,
      input.feed || [],
      input.plans || {},
      [],
      'work',
      '',
      input.conversation,
      input.main,
      Date.parse(input.now)
    );
    assert.equal(proj.source, 'server', `${tc.name}: source should be server`);

    // Assert every wireKey appears at most once across proj.rows and never duplicates server-claimed keys in needsRows
    const allWireKeys = proj.rows.map((r) => r.wireKey || trays.trayWireKeyForRow(r));
    assert.equal(new Set(allWireKeys).size, allWireKeys.length, `${tc.name}: duplicate wireKeys in proj.rows`);
    const serverClaimedKeys = new Set();
    for (const bucketName of ['running', 'verify', 'parked', 'review', 'finished']) {
      for (const r of proj[bucketName].rows) serverClaimedKeys.add(r.wireKey);
      for (const r of proj[bucketName].shelved) serverClaimedKeys.add(r.wireKey);
    }
    for (const r of proj.needsRows) {
      const wk = r.wireKey || trays.trayWireKeyForRow(r);
      assert.equal(serverClaimedKeys.has(wk), false, `${tc.name}: needsRows contains server-claimed key ${wk}`);
    }

    for (const bucketName of ['running', 'verify', 'parked', 'review', 'finished']) {
      const exp = expectedTray[bucketName];
      const actual = proj[bucketName];
      assert.equal(actual.n, exp.n, `${tc.name}.${bucketName}.n mismatch`);
      assert.deepEqual(
        actual.rows.map((r) => ({
          key: r.wireKey,
          ...(r.rootKey ? { root: r.rootKey } : {}),
          ...(r.uncounted ? { uncounted: true } : {}),
          ...(r.fresh ? { fresh: true } : {})
        })),
        exp.rows || [],
        `${tc.name}.${bucketName}.rows mismatch`
      );
      if (bucketName === 'running') {
        assert.deepEqual(
          actual.shelved.map((r) => ({
            key: r.wireKey,
            ...(r.rootKey ? { root: r.rootKey } : {})
          })),
          exp.shelved || [],
          `${tc.name}.running.shelved mismatch`
        );
      }
    }
  }
});

// ── 2. Core Tasks Hub Search (`tasks_search_v1`) + Title-only Loaded Search (#25673/#25938) ─

test('Core Tasks search capability follows roster strictly, sends q=, handles 409 fallback and title-only local search', () => {
  assert.equal(tasksKernel.CAPABILITY_TASKS_SEARCH, 'tasks_search_v1');
  assert.equal(tasksKernel.CODE_TASK_SEARCH_UNAVAILABLE, 'task_search_unavailable');
  assert.equal(tasksKernel.CORE_TASKS_SEARCH_DEBOUNCE_MS, 300);

  // Never trust features alone when roster lacks tasks_search_v1
  assert.equal(tasksKernel.supportsCoreTasksSearch({
    features: ['tasks_search_v1'],
    roster: []
  }), false);
  assert.equal(tasksKernel.supportsCoreTasksSearch({
    roster: [{ id: 'm1', online: true, tasks_contracts_v1: true, tasks_search_v1: true }],
    targetManager: 'm1'
  }), true);
  assert.equal(tasksKernel.supportsCoreTasksSearch({
    roster: [{ id: 'm1', online: false, tasks_search_v1: true }],
    targetManager: 'm1'
  }), false);
  // Merged read requires all online managers to advertise tasks_search_v1
  assert.equal(tasksKernel.supportsCoreTasksSearch({
    roster: [
      { id: 'm1', online: true, tasks_search_v1: true },
      { id: 'm2', online: true, tasks_search_v1: false }
    ]
  }), false);
  assert.equal(tasksKernel.supportsCoreTasksSearch({
    roster: [
      { id: 'm1', online: true, tasks_search_v1: true },
      { id: 'm2', online: false, tasks_search_v1: false }
    ]
  }), true);

  const reqWithQ = tasksKernel.buildCoreTasksListRequest({
    filter: 'active',
    limit: 50,
    cursor: 'cur-2',
    search: '  release notes ',
    manager: 'm1'
  });
  assert.equal(reqWithQ.path, '/api/v1/tasks?filter=active&limit=50&cursor=cur-2&q=release%20notes');
  const reqNoQ = tasksKernel.buildCoreTasksListRequest({ filter: 'needs_you', limit: 50, search: '   ' });
  assert.equal(reqNoQ.path, '/api/v1/tasks?filter=needs_you&limit=50');

  assert.equal(tasksKernel.isTaskSearchUnavailable(409, 'task_search_unavailable'), true);
  assert.equal(tasksKernel.isTaskSearchUnavailable(409, 'tasks_contracts_unavailable'), false);

  // Loaded-row filter searches task.title only (not id, not wait.reason)
  const sampleTasks = [
    { id: 'task-notes-hit', manager: 'm1', title: 'Prepare weekly briefing', phase: 'active', updated_at: '', created_at: '', quiet: false, wait: { kind: 'user', reason: 'release check' } },
    { id: 'task-title-hit', manager: 'm1', title: 'Publish Release v2', phase: 'active', updated_at: '', created_at: '', quiet: false }
  ];
  assert.deepEqual(tasksKernel.filterCoreTaskSummaries(sampleTasks, 'active', 'release').map((t) => t.id), ['task-title-hit']);
  assert.deepEqual(tasksKernel.filterCoreTaskSummaries(sampleTasks, 'active', 'notes-hit'), []);

  // Remembered tasks filter normalization
  assert.equal(tasksKernel.normalizeRememberedCoreTasksFilter('closed'), 'closed');
  assert.equal(tasksKernel.normalizeRememberedCoreTasksFilter('later_choice'), 'active');
  assert.equal(tasksKernel.normalizeRememberedCoreTasksFilter(''), 'active');

  // isTodoItemOverdue: completed items must never be overdue even if passed in overdueBucket
  assert.equal(dueBuckets.isTodoItemOverdue(Date.now() - 10000, true, Date.now(), true), false);
  assert.equal(dueBuckets.isTodoItemOverdue(Date.now() + 10000, false, Date.now(), true), true);
});

// ── 3. Personal To-dos Search + Active Due Groups + Reopen Where It Was (#25601/#25695/#25915) ─

test('Personal To-dos due groups match all 9 shared spec/fixtures/due-groups/cases.json cases', () => {
  const fixture = readJson(resolve(repoRoot, 'spec/fixtures/due-groups/cases.json'));
  assert.equal(fixture.cases.length, 9);

  for (const c of fixture.cases) {
    const nowMs = Date.parse(c.now);
    const actual = dueBuckets.computeDueGroups(c.items, nowMs, c.zone);
    const byKey = new Map(actual.groups.map((g) => [g.key, g]));
    assert.deepEqual(byKey.get('overdue')?.todo_ids, c.overdue, `${c.name}: overdue mismatch`);
    assert.deepEqual(byKey.get('due_today')?.todo_ids, c.due_today, `${c.name}: due_today mismatch`);
    assert.deepEqual(byKey.get('later')?.todo_ids, c.later, `${c.name}: later mismatch`);
    for (const key of ['overdue', 'due_today', 'later']) {
      const g = byKey.get(key);
      assert.equal(g.total_count, g.todo_ids.length);
      assert.equal(g.visible_count, g.todo_ids.length);
    }
    if (c.next_boundary) {
      assert.equal(
        Date.parse(actual.next_boundary),
        Date.parse(c.next_boundary),
        `${c.name}: next_boundary instant mismatch (got ${actual.next_boundary}, expected ${c.next_boundary})`
      );
      if (c.zone !== 'Local') {
        assert.equal(actual.next_boundary, c.next_boundary, `${c.name}: next_boundary string mismatch`);
      }
    } else {
      assert.equal(actual.next_boundary, undefined, `${c.name}: expected no next_boundary`);
    }
    if (c.out_zone) {
      assert.equal(actual.zone, c.out_zone, `${c.name}: out_zone mismatch`);
    }
    if (c.json) {
      assert.equal(JSON.stringify(actual), c.json, `${c.name}: exact empty JSON mismatch`);
    }
  }
});

test('TodoDueBuckets handles midnight spring-forward DST gaps, invalid dueAt, and unrecognized IANA zones', () => {
  // America/Havana springs forward at 2025-03-09 00:00 -> 01:00 (2025-03-09T05:00:00Z).
  // At 2025-03-08 23:30:00 EST (2025-03-09T04:30:00Z), a 2025-03-08 all-day task is STILL due_today,
  // and a 2025-03-09 all-day task is still later, with next_boundary at 2025-03-09T01:00:00-04:00.
  const havanaEve = dueBuckets.computeDueGroups(
    [
      { id: 'today-allday', due_date: '2025-03-08', open: true },
      { id: 'tomorrow-allday', due_date: '2025-03-09', open: true }
    ],
    Date.parse('2025-03-09T04:30:00Z'),
    'America/Havana'
  );
  const havanaByKey = new Map(havanaEve.groups.map((g) => [g.key, g.todo_ids]));
  assert.deepEqual(havanaByKey.get('overdue'), []);
  assert.deepEqual(havanaByKey.get('due_today'), ['today-allday']);
  assert.deepEqual(havanaByKey.get('later'), ['tomorrow-allday']);
  assert.equal(havanaEve.next_boundary, '2025-03-09T01:00:00-04:00');

  // At the post-gap instant (2025-03-09T05:00:00Z = 01:00 EDT), 2025-03-08 becomes overdue and 2025-03-09 becomes due_today.
  const havanaNext = dueBuckets.computeDueGroups(
    [
      { id: 'today-allday', due_date: '2025-03-08', open: true },
      { id: 'tomorrow-allday', due_date: '2025-03-09', open: true }
    ],
    Date.parse('2025-03-09T05:00:00Z'),
    'America/Havana'
  );
  const havanaNextByKey = new Map(havanaNext.groups.map((g) => [g.key, g.todo_ids]));
  assert.deepEqual(havanaNextByKey.get('overdue'), ['today-allday']);
  assert.deepEqual(havanaNextByKey.get('due_today'), ['tomorrow-allday']);
  assert.equal(havanaNext.next_boundary, '2025-03-10T00:00:00-04:00');

  // Positive-offset midnight spring-forward: Asia/Beirut 2024-03-31 00:00 -> 01:00 (2024-03-30T22:00:00Z).
  const beirutEve = dueBuckets.computeDueGroups(
    [{ id: 'beirut-day', due_date: '2024-03-30', open: true }],
    Date.parse('2024-03-30T21:30:00Z'),
    'Asia/Beirut'
  );
  const beirutByKey = new Map(beirutEve.groups.map((g) => [g.key, g.todo_ids]));
  assert.deepEqual(beirutByKey.get('overdue'), []);
  assert.deepEqual(beirutByKey.get('due_today'), ['beirut-day']);
  assert.equal(beirutEve.next_boundary, '2024-03-31T01:00:00+03:00');

  // Malformed dueAt in calendarDisplayTime falls back cleanly to the civil day midnight instead of throwing RangeError.
  const expectedCellMidnight = new Date('2025-03-08T00:00:00').getTime();
  assert.equal(dueBuckets.calendarDisplayTime('2025-03-08', 'not-a-timestamp', 'America/Havana'), expectedCellMidnight);

  // Unknown IANA zone strings fall back to UTC without throwing RangeError.
  const fallbackZone = dueBuckets.computeDueGroups(
    [{ id: 'z1', due_date: '2025-03-08', open: true }],
    Date.parse('2025-03-08T12:00:00Z'),
    'Invalid/Zone'
  );
  assert.equal(fallbackZone.zone, 'UTC');
  assert.deepEqual(fallbackZone.groups.find((g) => g.key === 'due_today')?.todo_ids, ['z1']);
  assert.equal(dueBuckets.calendarDisplayTime('2025-03-08', '2025-03-08T09:15:00Z', 'Invalid/Zone'), new Date('2025-03-08T09:15:00').getTime());
  assert.equal(
    dueBuckets.calendarSlotInstant(new Date(2025, 2, 8, 12, 0, 0).getTime(), 9 * 60 + 15, 0, 'Invalid/Zone'),
    '2025-03-08T09:15:00.000Z'
  );
});

test('Personal To-dos fallback all-day-first ordering, search, due sections, and per-device reopen persistence', async () => {
  const dayStart = new Date(2026, 11, 3, 0, 0, 0, 0).getTime();
  const dayEnd = new Date(2026, 11, 4, 0, 0, 0, 0).getTime();
  const midnightTimed = new Date(2026, 11, 3, 0, 0, 0, 0).getTime();
  const nowMorning = new Date(2026, 11, 3, 8, 0, 0, 0).getTime();
  // Wait — allDay item due 2026-12-04 (later day), plus allDay today vs timed today at 15:00
  const afternoonTimed = new Date(2026, 11, 3, 15, 0, 0, 0).getTime();
  const futureDayMidnight = new Date(2026, 11, 5, 0, 0, 0, 0).getTime();
  const fallback = dueBuckets.projectFallbackDueBuckets([
    { id: 'timed-today', hasDue: true, done: false, failedStart: false, allDay: false, dueDayMs: dayStart, dueAtMs: afternoonTimed, dueEndMs: afternoonTimed },
    { id: 'allday-today', hasDue: true, done: false, failedStart: false, allDay: true, dueDayMs: dayStart, dueAtMs: dayStart, dueEndMs: dayEnd },
    { id: 'someday-item', hasDue: true, done: false, failedStart: false, someday: true, allDay: true, dueDayMs: dayStart, dueAtMs: dayStart, dueEndMs: dayEnd },
    { id: 'timed-later', hasDue: true, done: false, failedStart: false, allDay: false, dueDayMs: futureDayMidnight, dueAtMs: futureDayMidnight, dueEndMs: futureDayMidnight },
    { id: 'allday-later', hasDue: true, done: false, failedStart: false, allDay: true, dueDayMs: futureDayMidnight, dueAtMs: futureDayMidnight, dueEndMs: futureDayMidnight + 86400000 }
  ], nowMorning);
  assert.deepEqual(fallback.buckets.find((b) => b.key === 'due_today')?.ids, ['allday-today', 'timed-today']);
  assert.deepEqual(fallback.buckets.find((b) => b.key === 'later')?.ids, ['allday-later', 'timed-later']);
  assert.equal(fallback.bucketedIds.includes('someday-item'), false);
  assert.equal(midnightTimed, dayStart);

  // Personal To-dos search covers title, notes, section, and checklist steps
  assert.equal(dueBuckets.matchesPersonalTodoSearch({
    title: 'Groceries',
    notes: 'Buy oat milk',
    section: 'Errands',
    steps: ['Check Kyoto matcha', 'Pick up berries']
  }, 'kyoto'), true);
  assert.equal(dueBuckets.matchesPersonalTodoSearch({
    title: 'Groceries',
    section: 'Weekend Errands'
  }, 'errands'), true);
  assert.equal(dueBuckets.matchesPersonalTodoSearch({ title: 'Plain task' }, 'missing'), false);

  // Personal due section join respects total_count vs narrowed count
  const dueSectionsFull = dueBuckets.projectPersonalDueSections(
    [{ key: 'overdue', totalCount: 5, visibleCount: 2, todoIds: ['p1', 'p2'] }],
    [{ id: 'p1' }],
    false
  );
  assert.equal(dueSectionsFull.length, 1);
  assert.equal(dueSectionsFull[0].count, 5);
  const dueSectionsNarrowed = dueBuckets.projectPersonalDueSections(
    [{ key: 'overdue', totalCount: 5, visibleCount: 2, todoIds: ['p1', 'p2'] }],
    [{ id: 'p1' }],
    true
  );
  assert.equal(dueSectionsNarrowed[0].count, 1);

  // Civil day parsing & anchor resolution (#25915)
  assert.deepEqual(dueBuckets.parseStoredCivilDay('2027-01-15'), { year: 2027, month: 1, day: 15 });
  assert.equal(dueBuckets.parseStoredCivilDay('2027-02-30'), undefined);
  assert.equal(dueBuckets.parseStoredCivilDay('bad'), undefined);
  const openedAt = new Date(2026, 11, 8, 10, 30, 0, 0).getTime();
  assert.equal(dueBuckets.resolveRememberedCalendarAnchor('2026-12-08', openedAt), openedAt);
  const rememberedJan = new Date(dueBuckets.resolveRememberedCalendarAnchor('2027-01-15', openedAt));
  assert.equal(dueBuckets.formatStoredCivilDay(rememberedJan), '2027-01-15');

  // TodoWorkspace reads top-level `due`, searches section/steps, and remembers per-device filter + day without saving search
  const captured = new Map();
  captured.set(dueBuckets.PERSONAL_TODOS_FILTER_STORAGE_KEY, 'today');
  captured.set(dueBuckets.PERSONAL_TODOS_CALENDAR_DAY_STORAGE_KEY, '2027-01-15');
  const views = new Map();
  views.set('scope:todo-workspace', JSON.stringify({ search: 'stale-search' }));
  const stableRepo = {
    call: async () => ({
      todos: [{
        id: 't-step',
        title: 'Travel prep',
        section: 'Logistics',
        checklist: [{ title: 'Pack adapter' }],
        manager: 'work'
      }],
      due: {
        groups: [{ key: 'due_today', total_count: 1, visible_count: 1, todo_ids: ['t-step'] }],
        zone: 'UTC'
      }
    })
  };
  const client = {
    managers: [],
    profile: { id: 'p1', manager: 'work' },
    connected: true,
    todosV2: false,
    features: [],
    sessions: [],
    machines: [],
    conversations: [],
    knowledge: [],
    scope: () => 'scope',
    connectionGeneration: () => 1,
    owns: () => true,
    operationBlocked: () => false,
    repo: () => stableRepo,
    loadView: async (k) => views.get('scope:' + k) || '',
    saveView: async (k, v) => { views.set('scope:' + k, v); },
    viewRevision: () => 1,
    viewFor: async () => client,
    captureView: (k) => ({
      read: async () => captured.get(k) || '',
      write: async (val) => { captured.set(k, val); }
    })
  };
  const ws = new TodoWorkspace();
  await ws.open(client);
  assert.equal(ws.search, '', 'search must not be restored across reopen');
  assert.equal(ws.dueFilter, 'today');
  assert.equal(dueBuckets.formatStoredCivilDay(ws.calendarAnchor), '2027-01-15');
  assert.ok(ws.boardDue);
  assert.equal(ws.searchMatches(ws.items[0], 'adapter'), true);
  assert.equal(ws.searchMatches(ws.items[0], 'logistics'), true);
  ws.setSearch('ephemeral');
  await client.captureView(dueBuckets.PERSONAL_TODOS_FILTER_STORAGE_KEY).write('week');
  ws.setDueFilter('month');
  assert.equal(captured.get(dueBuckets.PERSONAL_TODOS_FILTER_STORAGE_KEY), 'month');
  // Corrupt stored filter falls back safely to default `'all'`
  assert.equal(dueBuckets.normalizeRememberedTodoFilter('bogus_value', ['all', 'no_due', 'today', 'week', 'month'], 'all'), 'all');
  ws.close();
});

// ── 4. ProgressCard To-Sort Batch Action, Sorting Loading & Row Menu Undo (#25904) ─────────

test('PinnedProgressModel collects row menu undo actions, sort action, and sorting loading state', () => {
  const card = {
    id: 'view_prog_1',
    conversation: 'main',
    version: 3,
    pin: 'top',
    needs_look: false,
    entry_count: 4,
    view: {
      title: 'Progress',
      sections: [
        {
          key: 'confirm',
          items: [
            { type: 'loading', title: 'Persona is sorting 4 items…' },
            {
              type: 'row',
              title: 'Persona sorted 3',
              action: { id: 'open_record', push: { page: 'record', title: 'Record' } }
            }
          ]
        }
      ],
      pages: {
        record: {
          sections: [
            {
              items: [
                {
                  type: 'row',
                  title: '“Skip this”',
                  subtitle: 'Not a task',
                  actions: [{ title: 'Undo', action: { id: 'undo:r1', confirm: 'Close created task?' } }]
                }
              ]
            }
          ]
        }
      }
    }
  };

  const actions = pinnedModel.collectProgressViewActions(card);
  const undoActions = pinnedModel.collectProgressUndoActions(card);
  assert.equal(undoActions.length, 1);
  assert.equal(undoActions[0].id, 'undo:r1');
  assert.equal(undoActions[0].confirm, 'Close created task?');
  assert.equal(undoActions[0].source, 'menu');
  assert.ok(actions.some((a) => a.id === 'open_record' && a.pushPage === 'record'));
  assert.equal(pinnedModel.isProgressConfirmSorting(card), true);
  assert.equal(pinnedModel.extractProgressSortingLabel(card), 'Persona is sorting 4 items…');
  assert.equal(pinnedModel.hasProgressSortButton(card), false);

  const readyCard = {
    ...card,
    view: {
      ...card.view,
      sections: [
        {
          key: 'confirm',
          items: [{ type: 'button', title: 'Let Persona sort these 4', action: { id: 'sort', reply: 'Sort 4' } }]
        }
      ]
    }
  };
  assert.equal(pinnedModel.hasProgressSortButton(readyCard), true);
  assert.equal(pinnedModel.isProgressConfirmSorting(readyCard), false);

  // Loading row in unrelated/unnamed section does not trigger confirm-sorting state
  const nonConfirmLoading = {
    view: {
      sections: [
        { key: 'working', items: [{ type: 'loading', title: 'Working…' }] },
        { items: [{ type: 'loading', title: 'Unnamed loading' }] }
      ]
    }
  };
  assert.equal(pinnedModel.isProgressConfirmSorting(nonConfirmLoading), false);
  assert.equal(pinnedModel.extractProgressSortingLabel(nonConfirmLoading), '');

  // Summary invalidates cleanly at same version if sorting toggles
  const initialMap = pinnedModel.mergePinnedAwareViews({}, { view_prog_1: readyCard }, 'main');
  const nextMap = pinnedModel.mergePinnedAwareViews(initialMap, { view_prog_1: card }, 'main');
  const k1 = pinnedModel.lineSummaryViewKey({ id: 'feed-1', kind: 'view', ref: 'view_prog_1' }, initialMap, 'main');
  const k2 = pinnedModel.lineSummaryViewKey({ id: 'feed-1', kind: 'view', ref: 'view_prog_1' }, nextMap, 'main');
  assert.notEqual(k1, k2);
});

// ── 5. Derived Sidebar Nav & Todo Lineage Labs Gate (#25967) + Workspace Settings (#25975) ──

test('Derived sidebar navigation & todo lineage stay default-OFF behind Labs and workspace naming unifies cleanly', () => {
  labsSettings.resetSidebarDerivedNavForTests();
  assert.equal(labsSettings.LAB_ID_SIDEBAR_DERIVED_NAV, 'sidebar-derived-nav');
  assert.equal(labsSettings.SIDEBAR_DERIVED_NAV_STORAGE_KEY, 'persona.labs.sidebar_derived_nav');
  assert.equal(labsSettings.isSidebarDerivedNavEnabled(), false);
  assert.equal(labsSettings.parseSidebarDerivedNavEnabled(''), false);
  assert.equal(labsSettings.parseSidebarDerivedNavEnabled('0'), false);
  assert.equal(labsSettings.parseSidebarDerivedNavEnabled('1'), true);
  assert.equal(labsSettings.parseSidebarDerivedNavEnabled('true'), true);
  assert.equal(labsSettings.serializeSidebarDerivedNavEnabled(true), '1');
  assert.equal(labsSettings.serializeSidebarDerivedNavEnabled(false), '0');

  const doc = labsSettings.buildSidebarDerivedNavDocument(false);
  assert.equal(doc.defaultValue, false);
  assert.equal(doc.value, false);
  assert.equal(doc.field, 'derived_nav');

  // Derived entries & lineage remain hidden while default OFF
  const entries = [
    { id: 'c1', kind: 'chat' },
    { id: 'd1', kind: 'derived', derived: true, origin: 'c1' }
  ];
  assert.deepEqual(sidebarNav.filterSidebarDerivedEntries(entries, false).map((e) => e.id), ['c1']);
  assert.deepEqual(sidebarNav.filterSidebarDerivedEntries(entries, true).map((e) => e.id), ['c1', 'd1']);
  assert.equal(sidebarNav.shouldShowDerivedTodoLineage(false, true), false);
  assert.equal(sidebarNav.shouldShowDerivedTodoLineage(true, true), true);

  // TodoWorkspace lineageResources respects includeDerivedLineage flag while keeping default true
  const ws = new TodoWorkspace();
  const item = new TodoWorkspaceItem({ id: 't1', lineage: [{ todo_id: 't0', title: 'Prev', why: 'continued' }] }, 'work');
  assert.equal(ws.lineageResources(item, false).length, 0);
  assert.equal(ws.lineageResources(item, true).length, 1);

  // Subscriber notifications work cleanly
  const seenEvents = [];
  const unsub = labsSettings.subscribeSidebarDerivedNav((v) => seenEvents.push(v));
  labsSettings.setSidebarDerivedNavEnabled(true);
  assert.equal(labsSettings.isSidebarDerivedNavEnabled(), true);
  assert.deepEqual(seenEvents, [true]);
  unsub();
  labsSettings.resetSidebarDerivedNavForTests();

  // Workspace naming & legacy redirect unification (#25975)
  assert.equal(labsSettings.WORKSPACE_NAMING_VERSION, 'workspace-naming/v1');
  assert.equal(labsSettings.shouldShowWorkspaceNamingSection({ manager: 'work', workspace_naming_version: 'workspace-naming/v1' }, 'work'), true);
  assert.equal(labsSettings.shouldShowWorkspaceNamingSection({ manager: 'other', workspace_naming_version: 'workspace-naming/v1' }, 'work'), false);
  assert.deepEqual(
    labsSettings.resolveLegacySettingsRedirect('task-workspace', '#workspace-naming'),
    { tab: 'persona', anchor: 'workspace-naming' }
  );
  assert.deepEqual(
    labsSettings.resolveLegacySettingsRedirect('task-workspace', 'workspace-preference'),
    { tab: 'persona', anchor: 'workspace-preference' }
  );
  assert.equal(labsSettings.resolveLegacySettingsRedirect('task-workspace', 'attention-prefs'), null);
});

// ── 6. Static Design System, Wire Guard & 4-Locale Parity Checks ───────────────────────────

test('Owned ETS sources keep zero hex literals, zero JSON.stringify in CoreTasksView, and wire schema isolation', () => {
  const coreTasksSrc = readEts('components/CoreTasksView.ets');
  const pinnedCardSrc = readEts('components/PinnedProgressCard.ets');
  const labsPageSrc = readEts('components/LabsSettingsPage.ets');
  const todoPageSrc = readEts('components/TodoWorkspacePage.ets');
  const traysSrc = readEts('models/AssistantTrays.ets');

  assert.equal(/["']#[0-9a-fA-F]{3,8}\b["']/.test(coreTasksSrc), false, 'CoreTasksView must have zero hex literals');
  assert.equal(/["']#[0-9a-fA-F]{3,8}\b["']/.test(pinnedCardSrc), false, 'PinnedProgressCard must have zero hex literals');
  assert.equal(/JSON\.stringify/.test(coreTasksSrc), false, 'CoreTasksView must have zero JSON.stringify');

  // Wire contract verification
  assert.match(coreTasksSrc, /supportsCoreTasksSearch/);
  assert.match(coreTasksSrc, /isTaskSearchUnavailable/);
  assert.match(coreTasksSrc, /CORE_TASKS_FILTER_STORAGE_KEY/);
  assert.match(coreTasksSrc, /core_tasks\.search\.loaded_only/);
  assert.match(coreTasksSrc, /loadedHubQuery/);
  assert.match(coreTasksSrc, /isSearchPending/);
  assert.match(coreTasksSrc, /filterSeq/);
  assert.match(coreTasksSrc, /restoreFilterAndLoad/);
  assert.match(coreTasksSrc, /\.accessibilityText\(tr\('core_tasks_search_placeholder'\)\)/);
  assert.match(labsPageSrc, /settings\.labs\.sidebar_derived_nav/);
  assert.match(todoPageSrc, /shouldShowDerivedTodoLineage/);
  assert.match(pinnedCardSrc, /summary-line\.sorting/);

  // Ensure AssistantTrays.ets never hand-declares generated ConversationTray* symbols
  assert.equal(/\b(?:interface|type|class)\s+ConversationTray(?:Epoch|Entries|Entry|Row|RowKey)?\b/.test(traysSrc), false);
});

test('4-locale resource files (wave42a_tasks_tray.json) have strict parity, zero collisions, and zero unused keys', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const placeholdersOf = (text) => Array.from(new Set([...text.matchAll(/\{[^}]+\}/g)].map((m) => m[0]))).sort();

  const entriesByLocale = new Map();
  for (const locale of locales) {
    const file = resolve(resRoot, locale, 'element/wave42a_tasks_tray.json');
    const json = readJson(file);
    assert.ok(Array.isArray(json.string), `${locale}: missing string array`);
    const names = json.string.map((e) => e.name);
    assert.equal(new Set(names).size, names.length, `${locale}: duplicate names inside wave42a_tasks_tray.json`);
    for (const e of json.string) {
      assert.equal(typeof e.value, 'string');
      assert.ok(e.value.trim().length > 0, `${locale}: empty translation for ${e.name}`);
    }
    entriesByLocale.set(locale, json.string);
  }

  const baseEntries = entriesByLocale.get('base');
  const baseKeys = baseEntries.map((e) => e.name).sort();
  const baseMap = new Map(baseEntries.map((e) => [e.name, e.value]));

  for (const locale of locales) {
    const localeEntries = entriesByLocale.get(locale);
    assert.deepEqual(localeEntries.map((e) => e.name).sort(), baseKeys, `${locale}: key set diverges from base`);
    for (const entry of localeEntries) {
      assert.deepEqual(
        placeholdersOf(entry.value),
        placeholdersOf(baseMap.get(entry.name)),
        `${locale}: placeholder mismatch on ${entry.name}`
      );
    }

    // Zero collisions with any sibling element/*.json in the same locale
    const dir = resolve(resRoot, locale, 'element');
    for (const file of readdirSync(dir)) {
      if (file === 'wave42a_tasks_tray.json' || !file.endsWith('.json')) continue;
      const other = readJson(resolve(dir, file)).string || [];
      const collisions = other.filter((e) => baseKeys.includes(e.name)).map((e) => e.name);
      assert.deepEqual(collisions, [], `Collision in ${locale}/${file}: ${collisions.join(', ')}`);
    }
  }

  // Zero unused keys across our touched files
  const combinedSource = [
    readEts('components/CoreTasksView.ets'),
    readEts('core/LabsSettings.ts'),
    readEts('components/LabsSettingsPage.ets'),
    readEts('components/TodoWorkspacePage.ets'),
    readEts('core/PinnedProgressModel.ts')
  ].join('\n');
  const unused = baseKeys.filter((k) => !combinedSource.includes(`'${k}'`));
  assert.deepEqual(unused, [], `Unused string keys in wave42a_tasks_tray.json: ${unused.join(', ')}`);
});
