import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  buildCronPreviewPath,
  buildLocalCronPreview,
  buildScheduleTaskPayload,
  compileVisualCron,
  computeLocalNextRuns,
  CRON_PRESETS,
  isComplexCronExpression,
  parseCronPreviewResponse,
  parseVisualCron,
  validateCronExpression
} from '../entry/src/main/ets/core/CronSchedule.ts';

import {
  buildKanbanBoardData,
  buildReorganizePayload,
  buildTaskWorkspaceBoardPath,
  KANBAN_UNASSIGNED_COLUMN_KEY,
  kanbanStatusLabelKey
} from '../entry/src/main/ets/core/TodoKanban.ts';

import {
  buildStartSpaceConversationPayload,
  mergeSpaceConversations,
  parseSpaceAutoResumePref,
  resolveSpaceEntry,
  serializeSpaceAutoResumePref,
  SPACE_AUTO_RESUME_VIEW_KEY
} from '../entry/src/main/ets/core/SpacesWorkspace.ts';

import {
  adaptiveHeatmapWeeksForWidth,
  adaptiveUsageDaysForWidth,
  compactCardHeatmapWeeksForWidth,
  evaluateUsagePace,
  formatAgentDisplayName,
  parseUsageHoursResponse,
  parseUsagePace,
  parseUsageProjectsResponse,
  summarizeProjectGroupSplit,
  USAGE_DAYS_COMPACT,
  USAGE_DAYS_MAX,
  USAGE_DAYS_WIDE,
  usageDaysPathForWidth
} from '../entry/src/main/ets/core/TokenUsage.ts';

import {
  AUTH_PAIR_CODES_PATH,
  buildHubAddressEntries,
  buildPairCodeRequestBody,
  buildWebSignInBase,
  canonicalHubAddressKey,
  classifyHubAddressKind,
  findAddressIndex,
  formatHubCredentialOrigin,
  formatPairCodeCountdown,
  isLoopbackHubUrl,
  maskAccessClientId,
  MAX_CANDIDATE_HUB_ADDRESSES,
  pairCodeSecondsLeft,
  parsePairCodeResponse,
  removeAddressMatching,
  reorderAddressList,
  selectConnectDeviceQrPayload,
  validateCloudflareAccessDraft,
  validateHubAddressInput
} from '../entry/src/main/ets/core/PostPairingNetwork.ts';

import {
  advanceTapePosition,
  appendRollingSegment,
  buildDownloadRemoteTapeFilePath,
  buildListRemoteTapesPath,
  createBundledSampleMeetingTape,
  createRollingRecordingState,
  eraseTrailingRollingWindow,
  evaluateTapeFrameAt,
  formatTapeClock,
  formatTapeSpeedLabel,
  MEETING_TAPE_MAX_BYTES,
  MEETING_TAPE_SPEEDS,
  parseMeetingTapeJson,
  parseRemoteTapeListing,
  ROLLING_ERASE_MS,
  ROLLING_PCM_BYTES_PER_SECOND,
  ROLLING_WINDOW_MS,
  shouldPlayTapeSound,
  summarizeMeetingTape,
  totalRollingDurationSec
} from '../entry/src/main/ets/core/MeetingTapes.ts';

const mockFileIoState = {
  files: new Map(),
  dirs: new Set(),
  unlinked: [],
  truncated: [],
  opened: [],
  closed: [],
  synced: [],
  writes: [],
  nextFd: 10,
  truncateAvailable: true,
  truncateShouldThrow: false
};
globalThis.__w29dFileIo = {
  OpenMode: { CREATE: 1, WRITE_ONLY: 2, TRUNC: 4, READ_ONLY: 8, READ_WRITE: 16, APPEND: 32 },
  statSync(path) {
    if (mockFileIoState.dirs.has(path)) return { size: 0 };
    if (mockFileIoState.files.has(path)) return { size: mockFileIoState.files.get(path) };
    throw new Error('ENOENT');
  },
  mkdirSync(path) { mockFileIoState.dirs.add(path); },
  openSync(path, flags) {
    const fd = mockFileIoState.nextFd++;
    mockFileIoState.opened.push({ path, flags, fd });
    if ((flags & 4) !== 0 || !mockFileIoState.files.has(path)) {
      mockFileIoState.files.set(path, 0);
    }
    return { fd };
  },
  async write(fd, buf) {
    mockFileIoState.writes.push({ fd, bytes: buf.byteLength });
    return buf.byteLength;
  },
  async fsync(fd) { mockFileIoState.synced.push(fd); },
  fsyncSync(fd) { mockFileIoState.synced.push(fd); },
  async close(fd) { mockFileIoState.closed.push(fd); },
  closeSync(fd) { mockFileIoState.closed.push(fd); },
  unlinkSync(path) {
    mockFileIoState.unlinked.push(path);
    mockFileIoState.files.delete(path);
  },
  get truncateSync() {
    if (!mockFileIoState.truncateAvailable) return undefined;
    return (path, len) => {
      if (mockFileIoState.truncateShouldThrow) throw new Error('EIO');
      mockFileIoState.truncated.push({ path, len });
      mockFileIoState.files.set(path, len);
    };
  }
};

// Register lightweight hooks to test DemoRepository, KnowledgeRecording & NativeRecording directly
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '../platform/HubTransport') return { url: 'w29d-stub:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w29d-stub:local', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w29d-stub:mutation', shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w29d-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w29d-stub:ability', shortCircuit: true };
    if (specifier === '@kit.AudioKit') return { url: 'w29d-stub:audio', shortCircuit: true };
    if (specifier === '@kit.CoreSpeechKit') return { url: 'w29d-stub:speech', shortCircuit: true };
    if (specifier === '@kit.CoreFileKit') return { url: 'w29d-stub:fileio', shortCircuit: true };
    if (specifier === './MeetingAudioNetwork') return { url: 'w29d-stub:audio-net', shortCircuit: true };
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      const tsCandidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(tsCandidate)) return { url: tsCandidate.href, shortCircuit: true };
      return { url: new URL(specifier.endsWith('.ets') ? specifier : specifier + '.ets', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w29d-stub:transport') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          export class EndpointConfig { constructor(baseUrl, hubId, token, pin, managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } }
          export class HttpFailure extends Error { constructor(status, code) { super(code || 'failed'); this.status = status; this.code = code; } }
          export class HubTransport { constructor(config) { this.config = config; } close() {} }
        `
      };
    }
    if (url === 'w29d-stub:local') return { format: 'module', shortCircuit: true, source: 'export class LocalStore {}' };
    if (url === 'w29d-stub:mutation') return { format: 'module', shortCircuit: true, source: 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }' };
    if (url === 'w29d-stub:arkts') return { format: 'module', shortCircuit: true, source: 'export const util = { generateRandomUUID: () => "00000000-0000-0000-0000-000000000001", TextDecoder: { create: () => ({ decodeToString: (u8) => new TextDecoder().decode(u8) }) } };' };
    if (url === 'w29d-stub:ability') return { format: 'module', shortCircuit: true, source: 'export const abilityAccessCtrl = {}; export const common = {}; export const Permissions = {};' };
    if (url === 'w29d-stub:audio') return { format: 'module', shortCircuit: true, source: 'export const audio = {};' };
    if (url === 'w29d-stub:speech') return { format: 'module', shortCircuit: true, source: 'export const speechRecognizer = {}; export const textToSpeech = {};' };
    if (url === 'w29d-stub:fileio') return { format: 'module', shortCircuit: true, source: 'export const fileIo = globalThis.__w29dFileIo;' };
    if (url === 'w29d-stub:audio-net') return { format: 'module', shortCircuit: true, source: 'export const meetingAudioNetwork = { async initialize() {} };' };
    if (url.endsWith('.ets') || (url.endsWith('.ts') && context.format !== 'module')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*/g, '').replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

const { DemoRepository } = await import('../entry/src/main/ets/models/DemoRepository.ets');
const { KnowledgeRecording } = await import('../entry/src/main/ets/models/KnowledgeRecording.ets');
const { NativeRecording, AudioWriteQueue } = await import('../entry/src/main/ets/platform/NativeRecording.ets');
const { TODO_BOARD_SECTION_KEYS } = await import('../entry/src/main/ets/models/TodoBoardWire.ets');

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

// ============================================================================
// 1. Scheduled Cron Editor — strict wire contract & lossless round-trip
// ============================================================================
test('CronSchedule enforces strict 5-field server rules, rejects forbidden syntax, and preserves complex expressions losslessly', () => {
  // Valid standard 5-field expressions and aliases
  assert.equal(validateCronExpression('0 9 * * 1-5').valid, true);
  assert.equal(validateCronExpression('*/5 * * * *').valid, true);
  assert.equal(validateCronExpression('*/15 9-17 * * 1-5').valid, true);
  assert.equal(validateCronExpression('0 9 1 1,7 *').valid, true);
  assert.equal(validateCronExpression('0 9 * * 0').valid, true);
  assert.equal(validateCronExpression('0 9 * * 7').valid, true);
  assert.equal(validateCronExpression('0 9 * * MON-FRI').valid, true);
  assert.equal(validateCronExpression('@daily').valid, true);
  assert.equal(validateCronExpression('@hourly').valid, true);

  // Forbidden by server (schedule_cron.go)
  assert.equal(validateCronExpression('').errorCode, 'cron_err_empty');
  assert.equal(validateCronExpression('TZ=Asia/Shanghai 0 9 * * *').errorCode, 'cron_err_tz_forbidden');
  assert.equal(validateCronExpression('CRON_TZ=UTC 0 9 * * *').errorCode, 'cron_err_tz_forbidden');
  assert.equal(validateCronExpression('@every 10m').errorCode, 'cron_err_every_forbidden');
  assert.equal(validateCronExpression('0 0 9 * * 1-5').errorCode, 'cron_err_six_fields_forbidden');
  assert.equal(validateCronExpression('* * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('*/4 * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('0,3 * * * *').errorCode, 'cron_err_too_frequent');
  assert.equal(validateCronExpression('58,1 * * * *').errorCode, 'cron_err_too_frequent'); // wrap across adjacent hours = 3 min gap
  assert.equal(validateCronExpression('58,1 9 * * *').valid, true); // single hour only: gap is 3 min intra-hour? Wait: 58-1=57, 1..58 gap is 57 -> valid! Wait: 58-1 is 57 min!

  // Visual builder lossless parsing & compilation
  const weekdays = parseVisualCron('0 9 * * 1-5');
  assert.deepEqual(weekdays, { kind: 'weekdays', hour: 9, minute: 0, weekdays: [1, 2, 3, 4, 5], dayOfMonth: 1 });
  assert.equal(compileVisualCron(weekdays), '0 9 * * 1-5');

  const weekly = parseVisualCron('30 14 * * 1,3,5');
  assert.deepEqual(weekly, { kind: 'weekly', hour: 14, minute: 30, weekdays: [1, 3, 5], dayOfMonth: 1 });
  assert.equal(compileVisualCron(weekly), '30 14 * * 1,3,5');

  const monthly = parseVisualCron('15 8 1 * *');
  assert.deepEqual(monthly, { kind: 'monthly', hour: 8, minute: 15, weekdays: [1], dayOfMonth: 1 });
  assert.equal(compileVisualCron(monthly), '15 8 1 * *');

  // Complex expressions MUST return null from parseVisualCron so raw string is NEVER clobbered!
  assert.equal(parseVisualCron('*/15 9-17 * * 1-5'), null);
  assert.equal(parseVisualCron('0 9,18 * * 1-5'), null);
  assert.equal(parseVisualCron('0 9 1 1,7 *'), null);
  assert.equal(parseVisualCron('@hourly'), null);
  assert.equal(isComplexCronExpression('*/15 9-17 * * 1-5'), true);
  assert.equal(isComplexCronExpression('0 9 * * 1-5'), false);

  // Preview endpoint URL & parser + local next-runs fallback
  assert.equal(buildCronPreviewPath('0 9 * * 1-5'), '/api/v1/assistant/tasks/cron?cron=0%209%20*%20*%201-5');
  const parsedPreview = parseCronPreviewResponse({
    cron: '0 9 * * 1-5',
    text: 'At 09:00, Monday through Friday',
    timezone: 'Asia/Tokyo',
    next_runs: ['2026-11-30T00:00:00Z', '2026-12-01T00:00:00Z']
  });
  assert.equal(parsedPreview.fromServer, true);
  assert.equal(parsedPreview.timezone, 'Asia/Tokyo');
  assert.equal(parsedPreview.nextRuns.length, 2);

  const localRuns = computeLocalNextRuns('*/30 * * * *', 5, Date.UTC(2026, 10, 27, 8, 5, 0));
  assert.equal(localRuns.length, 5);
  assert.ok(Date.parse(localRuns[1]) - Date.parse(localRuns[0]) === 30 * 60 * 1000);
  const localPreview = buildLocalCronPreview('0 9 * * 1-5', Date.UTC(2026, 10, 27, 8, 0, 0));
  assert.equal(localPreview.fromServer, false);
  assert.equal(localPreview.nextRuns.length, 5);
  assert.ok(CRON_PRESETS.length >= 5);

  // Wire payload STRICTLY omits schedule_kind and tz, and preserves complex cron verbatim
  const payload = buildScheduleTaskPayload({
    id: 'task_123',
    title: 'Complex Check',
    prompt: 'Check build status',
    repeat: 'cron',
    at: '',
    time: '09:00',
    weekdays: [1, 2, 3],
    everyMinutes: 60,
    cron: '*/15 9-17 * * 1-5',
    enabled: true,
    sessionId: '',
    permissionMode: '',
    includePush: true,
    push: 'asked'
  });
  assert.equal(payload.repeat, 'cron');
  assert.equal(payload.cron, '*/15 9-17 * * 1-5');
  assert.equal('schedule_kind' in payload, false, 'MUST NEVER emit schedule_kind');
  assert.equal('tz' in payload, false, 'MUST NEVER emit tz');
});

test('CronSchedule matches server cronrule 7-7 Sunday range and DST wall-clock next-run semantics', () => {
  // Server sundaySeven() accepts 7-7 as Sunday (0) while rejecting stepped 7-7/2
  assert.equal(validateCronExpression('0 9 * * 7-7').valid, true);
  assert.equal(validateCronExpression('0 9 * * 7-7/2').valid, false);

  const prevTz = process.env.TZ;
  process.env.TZ = 'America/New_York';
  try {
    // Verify host ICU/V8 applied America/New_York dynamically
    assert.equal(new Date(Date.UTC(2025, 0, 15, 12, 0)).getTimezoneOffset(), 300);
    assert.equal(new Date(Date.UTC(2025, 6, 15, 12, 0)).getTimezoneOffset(), 240);

    // Fall-back DST (2025-11-02): 59 1 * * * must fire once at first pass (01:59 EDT = 05:59Z), never twice
    assert.deepEqual(
      computeLocalNextRuns('59 1 * * *', 2, Date.parse('2025-11-02T04:50:00Z')),
      ['2025-11-02T05:59:00.000Z', '2025-11-03T06:59:00.000Z']
    );
    // Starting inside second pass (01:05 EST = 06:05Z) must not re-fire 01:30 that already ran in EDT
    assert.deepEqual(
      computeLocalNextRuns('30 1 * * *', 1, Date.parse('2025-11-02T06:05:00Z')),
      ['2025-11-03T06:30:00.000Z']
    );

    // Spring-forward DST (2025-03-09): skipped 02:30 shifts forward by the 1h gap to 03:30 EDT (07:30Z)
    assert.deepEqual(
      computeLocalNextRuns('30 2 * * *', 2, Date.parse('2025-03-09T06:00:00Z')),
      ['2025-03-09T07:30:00.000Z', '2025-03-10T06:30:00.000Z']
    );
    // When both skipped 02:30 and 03:30 are scheduled, 03:30 EDT runs at most once
    assert.deepEqual(
      computeLocalNextRuns('30 2,3 * * *', 2, Date.parse('2025-03-09T06:00:00Z')),
      ['2025-03-09T07:30:00.000Z', '2025-03-10T06:30:00.000Z']
    );
  } finally {
    if (prevTz === undefined) delete process.env.TZ;
    else process.env.TZ = prevTz;
  }

  // Non-finite count must not loop unboundedly
  assert.deepEqual(computeLocalNextRuns('0 9 * * *', Number.NaN, Date.UTC(2026, 0, 1)), []);
  assert.deepEqual(computeLocalNextRuns('0 9 * * *', Number.POSITIVE_INFINITY, Date.UTC(2026, 0, 1)), []);
});

// ============================================================================
// 2. Task Workspace v2 Kanban Board & Directions UI
// ============================================================================
test('TodoKanban builds Status (read-only) and Directions (movable) boards with optimistic moves and reorganize payloads', () => {
  assert.equal(
    buildTaskWorkspaceBoardPath({ direction: 'dir_1', repository: 'repo_a', includeOpenChildren: true, stale: true, staleHours: 48 }),
    '/api/v1/modules/task-workspace/board?direction=dir_1&repository=repo_a&include_open_children=true&stale=true&stale_hours=48'
  );

  const reorg = buildReorganizePayload(['t1', 't1', 't2'], 'dir_release', true);
  assert.deepEqual(reorg, { ids: ['t1', 't2'], direction_id: 'dir_release', include_children: true });
  const unassign = buildReorganizePayload(['t1'], '');
  assert.deepEqual(unassign, { ids: ['t1'], direction_id: '' });

  const serverBoard = {
    status_groups: [
      { key: 'needs_you', total_count: 1, visible_count: 1, entries: [{ todo_id: 't1', child_summary: { total: 2, open: 1, needs_you: 1, working: 0, done: 1 } }] },
      { key: 'in_progress', total_count: 1, visible_count: 1, entries: [{ todo_id: 't2' }] },
      { key: 'done', total_count: 1, visible_count: 1, entries: [{ todo_id: 't3' }] }
    ],
    direction_groups: [
      { direction_id: '', counts: { needs_you: 1, in_progress: 0, pending_review: 0, waiting: 0, done: 0, total: 1 }, todo_ids: ['t1'] },
      { direction_id: 'dir_release', label: 'Release Ops', counts: { needs_you: 0, in_progress: 1, pending_review: 0, waiting: 0, done: 1, total: 2 }, todo_ids: ['t2', 't3'] }
    ],
    pending_decisions: [{ todo_id: 't1', ask_id: 'ask_1', asked_at: '2026-11-27T08:00:00Z', ask: { verdict: 'decide', asked_at: '2026-11-27T08:00:00Z' } }],
    sidebar_tree: [],
    counts: { needs_you: 1, can_wait: 0, in_progress: 1, pending_review: 0, waiting: 0, todo: 0, someday: 0, done: 1, cancelled: 0, open_total: 2 }
  };

  const lookups = [
    { id: 't1', title: 'Approve cut', notes: 'Need sign-off', done: false, statusKey: 'needs_you', directionId: '', directionName: '', partOf: '', priority: 'high', dueLabel: '2026-11-28', updatedAt: '', hasPendingDecision: false },
    { id: 't2', title: 'Draft notes', notes: '', done: false, statusKey: 'in_progress', directionId: 'dir_release', directionName: 'Release Ops', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false },
    { id: 't3', title: 'Done item', notes: '', done: true, statusKey: 'done', directionId: 'dir_release', directionName: 'Release Ops', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false }
  ];

  // Optimistic move of t1 from Unassigned ("") into dir_release
  const visibleOrder = TODO_BOARD_SECTION_KEYS.slice(0, 8);
  const data = buildKanbanBoardData(
    serverBoard,
    visibleOrder,
    lookups,
    new Map([['dir_release', 'Release Ops']]),
    { t1: 'dir_release' },
    'Unassigned',
    (k) => kanbanStatusLabelKey(k)
  );

  assert.equal(data.fromServerBoard, true);
  assert.equal(data.statusColumns.length, visibleOrder.length);
  const needsCol = data.statusColumns.find((c) => c.key === 'needs_you');
  assert.equal(needsCol.visibleCount, 1);
  assert.equal(needsCol.cards[0].hasPendingDecision, true);
  assert.equal(needsCol.cards[0].childDone, 1);
  assert.equal(needsCol.cards[0].childTotal, 2);

  // Directions columns reflect optimistic move cleanly
  const unassignedCol = data.directionColumns.find((c) => c.key === KANBAN_UNASSIGNED_COLUMN_KEY);
  const releaseCol = data.directionColumns.find((c) => c.directionId === 'dir_release');
  assert.equal(unassignedCol.cards.length, 0);
  assert.equal(releaseCol.cards.length, 2);
  assert.equal(releaseCol.doneCount, 1);
});

test('TodoKanban enforces allowedTodoIds in local fallback, merges aliased status groups, and avoids surrogate splits in notes', () => {
  const visibleOrder = TODO_BOARD_SECTION_KEYS.slice(0, 8);
  const emojiNote = 'a'.repeat(94) + '🚀tail\r\nsecond line';
  const lookups = [
    { id: 't1', title: 'Work open', notes: emojiNote, done: false, statusKey: 'in_progress', directionId: 'dir_a', directionName: 'Dir A', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false },
    { id: 't2', title: 'Personal open', notes: 'private note', done: false, statusKey: 'todo', directionId: 'dir_b', directionName: 'Dir B', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false },
    { id: 't3', title: 'Personal done', notes: '', done: true, statusKey: 'done', directionId: 'dir_b', directionName: 'Dir B', partOf: '', priority: '', dueLabel: '', updatedAt: '', hasPendingDecision: false }
  ];

  // 1. Local fallback (rawBoard = null) must honor allowedTodoIds scope filter
  const fallbackScoped = buildKanbanBoardData(
    null,
    visibleOrder,
    lookups,
    new Map([['dir_a', 'Dir A'], ['dir_b', 'Dir B']]),
    {},
    'Unassigned',
    (k) => kanbanStatusLabelKey(k),
    new Set(['t1'])
  );
  assert.equal(fallbackScoped.fromServerBoard, false);
  assert.equal(fallbackScoped.counts.openTotal, 1);
  assert.equal(fallbackScoped.counts.done, 0);
  const dirBCol = fallbackScoped.directionColumns.find((c) => c.directionId === 'dir_b');
  assert.equal(dirBCol.cards.length, 0);
  assert.equal(dirBCol.doneCount, 0);
  const inProgCard = fallbackScoped.statusColumns.find((c) => c.key === 'in_progress').cards[0];
  assert.equal(/[\uD800-\uDBFF](?![\uDC00-\uDFFF])/.test(inProgCard.notesPreview), false);
  assert.equal(inProgCard.notesPreview.includes('\r'), false);

  // 2. Aliased server status_groups normalizing to the same column must merge instead of overwriting
  const aliasedBoard = {
    status_groups: [
      { key: 'working', total_count: 1, visible_count: 1, entries: [{ todo_id: 't1' }] },
      { key: 'in_progress', total_count: 1, visible_count: 1, entries: [{ todo_id: 't2' }] }
    ],
    direction_groups: []
  };
  const merged = buildKanbanBoardData(
    aliasedBoard,
    visibleOrder,
    lookups,
    new Map(),
    {},
    'Unassigned',
    (k) => kanbanStatusLabelKey(k)
  );
  const inProgCol = merged.statusColumns.find((c) => c.key === 'in_progress');
  assert.deepEqual(inProgCol.cards.map((c) => c.id), ['t1', 't2']);
  assert.equal(inProgCol.totalCount, 2);
  assert.equal(inProgCol.visibleCount, 2);
});

// ============================================================================
// 3. Domain Spaces Home Composer & Auto-Resume
// ============================================================================
test('SpacesWorkspace builds space starter conversation payloads, merges conversations, and resolves auto-resume entry', () => {
  const payload = buildStartSpaceConversationPayload('release-ops', '  Check staging health  ');
  assert.deepEqual(payload, { main: false, space: 'release-ops', prompt: 'Check staging health' });

  const fetched = [
    { id: 'c1', session_id: 'c1', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-26T09:00:00Z', archived: false },
    { id: 'c2', session_id: 'c2', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-27T08:00:00Z', archived: true }
  ];
  const live = [
    { id: 'c3', session_id: 'c3', machine_id: 'm1', space: 'release-ops', updated_at: '2026-11-27T10:00:00Z', archived: false },
    { id: 'other', session_id: 'other', machine_id: 'm1', space: 'finance', updated_at: '2026-11-27T12:00:00Z', archived: false }
  ];

  const merged = mergeSpaceConversations(fetched, live, 'release-ops');
  assert.deepEqual(merged.map((c) => c.id), ['c3', 'c1']);

  const resumeDecision = resolveSpaceEntry(fetched, live, 'release-ops', true);
  assert.equal(resumeDecision.kind, 'resume');
  assert.equal(resumeDecision.sessionId, 'c3');

  const homeDecision = resolveSpaceEntry(fetched, live, 'release-ops', false);
  assert.equal(homeDecision.kind, 'home');

  assert.equal(parseSpaceAutoResumePref(serializeSpaceAutoResumePref(true)), true);
  assert.equal(parseSpaceAutoResumePref(serializeSpaceAutoResumePref(false)), false);
  assert.equal(SPACE_AUTO_RESUME_VIEW_KEY, 'space-home-auto-resume');
});

// ============================================================================
// 4. Token Calendar Card, Adaptive 20w/1y Ranges, #21811 Pace & Dev vs Non-Dev
// ============================================================================
test('TokenUsage handles adaptive 20w/1y ranges, #21811 Usual-Day Pace, exact development/other/unknown groups, and Not Split', () => {
  assert.equal(USAGE_DAYS_COMPACT, 140);
  assert.equal(USAGE_DAYS_WIDE, 364);
  assert.equal(USAGE_DAYS_MAX, 371);
  assert.equal(adaptiveUsageDaysForWidth(360), 140);
  assert.equal(adaptiveUsageDaysForWidth(840), 364);
  assert.equal(usageDaysPathForWidth(390), '/api/v1/usage/days?days=140');
  assert.equal(usageDaysPathForWidth(720), '/api/v1/usage/days?days=364');
  assert.equal(adaptiveHeatmapWeeksForWidth(360), 20);
  assert.equal(adaptiveHeatmapWeeksForWidth(720), 52);
  assert.equal(compactCardHeatmapWeeksForWidth(360), 16);
  assert.equal(compactCardHeatmapWeeksForWidth(720), 28);

  // Pace parsing + evaluation (#21811)
  const hoursWithPace = parseUsageHoursResponse({
    usage: {
      zone: 'UTC',
      stored: true,
      hours: [],
      machines: [],
      agents: [
        { agent: 'claude', in: 100, cache_write: 0, cache_read: 900, out: 50, req: 3 },
        { agent: '', in: 20, cache_write: 0, cache_read: 80, out: 10, req: 1 }
      ],
      total: { in: 120, cache_write: 0, cache_read: 980, out: 60, req: 4 },
      pace: {
        today: 1200000,
        usual_by_now: 1000000,
        usual_day: 3000000,
        projected: 3200000,
        days: 7,
        usual_hours: Array(24).fill(125000)
      }
    }
  });
  assert.ok(hoursWithPace.pace);
  assert.equal(hoursWithPace.pace.usualHours.length, 24);
  const aheadSummary = evaluateUsagePace(hoursWithPace.pace);
  assert.equal(aheadSummary.direction, 'ahead');
  assert.equal(aheadSummary.deltaPercent, 20);
  assert.equal(aheadSummary.projected, 3200000);

  // On-pace & lighter & omitted pace
  assert.equal(evaluateUsagePace(parseUsagePace({ today: 1020000, usual_by_now: 1000000, usual_day: 2000000, projected: 2020000, days: 7, usual_hours: [] })).direction, 'on_pace');
  assert.equal(evaluateUsagePace(parseUsagePace({ today: 700000, usual_by_now: 1000000, usual_day: 2000000, projected: 1700000, days: 7, usual_hours: [] })).direction, 'lighter');
  const hoursNoPace = parseUsageHoursResponse({ usage: { zone: 'UTC', stored: false, hours: [], machines: [], agents: [], total: {} } });
  assert.equal(hoursNoPace.pace, null);
  assert.equal(evaluateUsagePace(hoursNoPace.pace), null);

  // Empty agent "" maps cleanly to Not Split
  assert.equal(formatAgentDisplayName('', 'Not Split'), 'Not Split');

  // Exact server UsageProject.group enum ('development' vs 'other' vs 'unknown') + not_split
  const projectsResp = parseUsageProjectsResponse({
    usage: {
      zone: 'UTC',
      stored: true,
      ranges: [{
        days: 7,
        total: { in: 500, cache_write: 0, cache_read: 500, out: 0, req: 10 },
        not_split: { in: 100, cache_write: 0, cache_read: 0, out: 0, req: 2 },
        projects: [
          { key: 'git:github.com/nwverse/persona', kind: 'repo', group: 'development', name: 'persona', host: 'github.com', machines: 2, share: 0.6, tokens: { in: 300, cache_write: 0, cache_read: 300, out: 0, req: 5 } },
          { key: 'assistant', kind: 'assistant', group: 'other', name: '', host: '', machines: 1, share: 0.25, tokens: { in: 100, cache_write: 0, cache_read: 150, out: 0, req: 2 } },
          { key: 'unknown', kind: 'unknown', group: 'unknown', name: '', host: '', machines: 1, share: 0.05, tokens: { in: 0, cache_write: 0, cache_read: 50, out: 0, req: 1 } }
        ]
      }]
    }
  });
  const split = summarizeProjectGroupSplit(projectsResp, '7d');
  assert.equal(split.developmentTokens, 600);
  assert.equal(split.otherTokens, 250);
  assert.equal(split.unknownTokens, 50);
  assert.equal(split.notSplitTokens, 100);
  assert.equal(split.hasNotSplit, true);
  assert.equal(split.developmentProjects.length, 1);
  assert.equal(split.otherProjects.length, 1);
});

// ============================================================================
// 5. Post-Pairing CF Access, Hub Addresses & ConnectDevice QR
// ============================================================================
test('PostPairingNetwork validates addresses, reorders candidates, masks CF Access safely, and builds ConnectDevice QR payloads', () => {
  assert.equal(classifyHubAddressKind('https://my-hub.local:8443'), 'lan');
  assert.equal(classifyHubAddressKind('https://my-hub.ts.net'), 'relay');
  assert.equal(classifyHubAddressKind('https://hub.example.com', true), 'cloudflare');
  assert.equal(classifyHubAddressKind('https://hub.example.com', false), 'direct');
  assert.equal(isLoopbackHubUrl('http://127.0.0.1:8080'), true);
  assert.equal(isLoopbackHubUrl('https://hub.example.com'), false);

  assert.equal(validateHubAddressInput('hub.example.com', []).status, 'ready');
  assert.equal(validateHubAddressInput('hub.example.com', []).normalizedUrl, 'https://hub.example.com');
  assert.equal(validateHubAddressInput('ftp://hub.example.com', []).status, 'unsupported_scheme');
  assert.equal(validateHubAddressInput('https://hub.example.com', ['https://hub.example.com']).status, 'duplicate');
  assert.equal(validateHubAddressInput('not a url', []).status, 'invalid');

  assert.deepEqual(reorderAddressList(['a', 'b', 'c'], 2, -1), ['a', 'c', 'b']);
  const entries = buildHubAddressEntries('https://hub.example.com', ['https://my-hub.local:8443'], 'https://hub.example.com', 'https://hub.example.com');
  assert.equal(entries.length, 2);
  assert.equal(entries[0].isPrimary, true);
  assert.equal(entries[0].isInUse, true);
  assert.equal(entries[0].hasAccessToken, true);
  assert.equal(entries[1].routeKind, 'lan');

  // CF Access validation & secret safety
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', 'id123', '').valid, false);
  assert.equal(validateCloudflareAccessDraft('http://hub.example.com', 'id123', 'sec123').errorCode, 'credentials_require_https');
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', 'id123', 'sec123').valid, true);
  assert.equal(validateCloudflareAccessDraft('https://hub.example.com', '', '').clearing, true);
  assert.equal(maskAccessClientId('abcdef1234567890'), 'abcd••••7890');

  // Connect Another Device QR
  assert.equal(AUTH_PAIR_CODES_PATH, '/api/v1/auth/pair-codes');
  assert.equal(buildWebSignInBase('https://hub.example.com/sub'), 'https://hub.example.com/sub/');
  assert.deepEqual(buildPairCodeRequestBody('https://hub.example.com'), { web: 'https://hub.example.com/' });
  const now = Date.UTC(2026, 10, 27, 10, 0, 0);
  const code = parsePairCodeResponse({
    token: 'PAIR-42',
    pair_url: 'persona://pair?token=PAIR-42',
    web_url: 'https://hub.example.com/#token=PAIR-42',
    expires_at: new Date(now + 125000).toISOString()
  }, now);
  assert.equal(pairCodeSecondsLeft(code.expiresAtMs, now), 125);
  assert.equal(formatPairCodeCountdown(125), '2:05');
  assert.equal(selectConnectDeviceQrPayload(code, 'app'), 'persona://pair?token=PAIR-42');
  assert.equal(selectConnectDeviceQrPayload(code, 'web'), 'https://hub.example.com/#token=PAIR-42');
});

// ============================================================================
// 6. Debug Meeting Tapes Replay & All-Day Rolling Recording (Erase Last 10 Min)
// ============================================================================
test('MeetingTapes supports 1x/1.5x/2x/4x speeds, 4x mute, scrubbing, remote discovery, and 24h rolling buffer 10-min erase', async () => {
  assert.deepEqual(MEETING_TAPE_SPEEDS, [1, 1.5, 2, 4]);
  assert.equal(formatTapeSpeedLabel(1.5), '1.5×');
  assert.equal(shouldPlayTapeSound(1, true), true);
  assert.equal(shouldPlayTapeSound(2, true), true);
  assert.equal(shouldPlayTapeSound(4, true), false, '4x speed must mute audio automatically');
  assert.equal(shouldPlayTapeSound(1, false), false);

  const sample = createBundledSampleMeetingTape();
  const summary = summarizeMeetingTape(sample);
  assert.equal(summary.lineCount, 5);
  assert.equal(formatTapeClock(120), '02:00');

  const earlyFrame = evaluateTapeFrameAt(sample, 6);
  assert.equal(earlyFrame.lines.length, 0);
  assert.ok(earlyFrame.interimText.length > 0);
  const midFrame = evaluateTapeFrameAt(sample, 35);
  assert.equal(midFrame.lines.length, 2);
  assert.equal(midFrame.highlights.length, 1);

  const step = advanceTapePosition(sample, 10, 4, 1.5);
  assert.equal(step.position, 16);
  assert.equal(step.ended, false);

  // Invalid tape rejected cleanly
  assert.equal(parseMeetingTapeJson('{"format":"wrong"}'), null);

  // Remote ~/.persona/meeting-tapes listing
  assert.ok(buildListRemoteTapesPath('m1').includes(encodeURIComponent('~/.persona/meeting-tapes')));
  assert.ok(buildDownloadRemoteTapeFilePath('m1', '~/.persona/meeting-tapes/demo/tape.json').includes('file/download'));
  const remoteList = parseRemoteTapeListing({
    path: '~/.persona/meeting-tapes',
    entries: [{ name: 'sync-1', dir: true, mtime: '2026-11-27T09:00:00Z' }, { name: 'notes.txt', dir: false }]
  }, 'm1', 'My Mac');
  assert.equal(remoteList.length, 1);
  assert.equal(remoteList[0].path, '~/.persona/meeting-tapes/sync-1');

  // All-Day 24h rolling buffer + Erase Last 10 Minutes (pure + KnowledgeRecording integration)
  const now = Date.UTC(2026, 10, 27, 12, 0, 0);
  let roll = createRollingRecordingState(true, now - 25 * 3600 * 1000);
  // Old unkept segment (>24h ago) gets pruned automatically
  roll = appendRollingSegment(roll, { id: 'old', index: 1, startedAtMs: now - 25 * 3600 * 1000, endedAtMs: now - 24 * 3600 * 1000 - 1000, audioBytes: 32000, text: 'old', kept: false, filePath: '/rec/old.pcm' }, now).state;
  assert.equal(roll.segments.length, 0);

  // Kept segment 20 min ago + straddling segment (12 min ago -> 8 min ago) + trailing segment (5 min ago -> now)
  roll = appendRollingSegment(roll, { id: 's1', index: 2, startedAtMs: now - 20 * 60000, endedAtMs: now - 15 * 60000, audioBytes: 300000, text: 'earlier', kept: false, filePath: '/rec/s1.pcm' }, now).state;
  roll = appendRollingSegment(roll, { id: 's2', index: 3, startedAtMs: now - 12 * 60000, endedAtMs: now - 8 * 60000, audioBytes: 240000, text: 'straddle', kept: false, filePath: '/rec/s2.pcm' }, now).state;
  roll = appendRollingSegment(roll, { id: 's3', index: 4, startedAtMs: now - 5 * 60000, endedAtMs: now, audioBytes: 300000, text: 'recent', kept: false, filePath: '/rec/s3.pcm' }, now).state;
  assert.equal(roll.segments.length, 3);
  assert.equal(ROLLING_WINDOW_MS, 24 * 3600 * 1000);
  assert.equal(ROLLING_ERASE_MS, 10 * 60 * 1000);

  const erased = eraseTrailingRollingWindow(roll, now, ROLLING_ERASE_MS);
  assert.equal(erased.removedSegments.length, 1);
  assert.equal(erased.removedSegments[0].id, 's3');
  assert.equal(erased.state.segments.length, 2);
  // Straddling s2 trimmed to half its bytes (2 min kept of 4 min)
  assert.equal(erased.state.segments[1].audioBytes, 120000);
  assert.equal(erased.trimmedBytes, 300000 + 120000);
  assert.equal(totalRollingDurationSec(erased.state.segments), 420); // 5m + 2m = 7m

  // Verify KnowledgeRecording.eraseLastTenMinutes() truncates both memory and disk callback
  const diskCalls = [];
  const fakePlatform = {
    async truncateTrailingAudio(id, dropBytes, segmentFiles) {
      diskCalls.push({ id, dropBytes, segmentFiles });
      return Math.max(0, 600000 - dropBytes);
    }
  };
  const kr = new KnowledgeRecording(fakePlatform);
  try {
    kr.setRollingMode(true, now - 20 * 60000);
    await kr.recordRollingSegment(now - 20 * 60000, now - 15 * 60000, 300000, 'keep', false, '/rec/keep.pcm', now);
    await kr.recordRollingSegment(now - 4 * 60000, now, 240000, 'drop', false, '/rec/drop.pcm', now);
    assert.equal(kr.rollingSegments.length, 2);
    const res = await kr.eraseLastTenMinutes(now);
    assert.equal(res.removedSegments.length, 1);
    assert.equal(kr.rollingSegments.length, 1);
    assert.equal(diskCalls.length, 1);
    assert.deepEqual(diskCalls[0].segmentFiles, ['/rec/drop.pcm']);
  } finally {
    await kr.dispose();
  }
});

test('MeetingTapes blocks remote listing path traversal, guards rolling-erase NaN/accounting, and clamps advanceTapePosition', () => {
  // 1. Remote directory listing must reject path separators, NUL bytes, and traversal names.
  const listed = parseRemoteTapeListing({
    path: '~/.persona/meeting-tapes',
    entries: [
      { name: 'valid-tape', dir: true, mtime: '2026-11-27T09:00:00Z' },
      { name: 'foo/../../etc', dir: true, mtime: '2026-11-27T10:00:00Z' },
      { name: 'nested/sub', dir: true, mtime: '2026-11-27T10:00:00Z' },
      { name: 'win\\sub', dir: true, mtime: '2026-11-27T10:00:00Z' },
      { name: 'nul\0dir', dir: true, mtime: '2026-11-27T10:00:00Z' },
      { name: '..', dir: true, mtime: '2026-11-27T10:00:00Z' }
    ]
  }, 'm1', 'My Mac');
  assert.deepEqual(listed.map((e) => e.name), ['valid-tape']);

  // 2. Rolling erase must not wipe the buffer on non-finite nowMs/eraseWindowMs, must account full dropped duration, and must preserve lastErasedAtMs on no-op.
  const now = Date.UTC(2026, 10, 27, 12, 0, 0);
  const prevErasedAt = now - 60000;
  const baseState = {
    enabled: true,
    startedAtMs: now - 30 * 60000,
    windowMs: ROLLING_WINDOW_MS,
    segments: [
      { id: 'old-keep', index: 1, startedAtMs: now - 25 * 60000, endedAtMs: now - 20 * 60000, audioBytes: 300000, text: 'keep', kept: false, filePath: '/rec/keep.pcm' }
    ],
    erasedCount: 1,
    lastErasedAtMs: prevErasedAt
  };

  const nanNow = eraseTrailingRollingWindow(baseState, Number.NaN, ROLLING_ERASE_MS);
  assert.equal(nanNow.state.segments.length, 1);
  assert.equal(nanNow.removedSegments.length, 0);
  assert.equal(nanNow.trimmedBytes, 0);
  assert.equal(nanNow.erasedDurationSec, 0);
  assert.equal(nanNow.state.lastErasedAtMs, prevErasedAt);

  const nanWindow = eraseTrailingRollingWindow(baseState, now, Number.NaN);
  assert.equal(nanWindow.state.segments.length, 1);
  assert.equal(nanWindow.removedSegments.length, 0);
  assert.equal(nanWindow.trimmedBytes, 0);
  assert.equal(nanWindow.state.lastErasedAtMs, prevErasedAt);

  const infWindow = eraseTrailingRollingWindow(baseState, now, Number.POSITIVE_INFINITY);
  assert.equal(infWindow.state.segments.length, 1);
  assert.equal(infWindow.removedSegments.length, 0);
  assert.equal(infWindow.state.lastErasedAtMs, prevErasedAt);

  // Straddling segment dropped entirely (keptBytes=0, keptSpan=900ms < 1000ms) must count full 2000ms dropped duration (2s), not just 1100ms (1s).
  const cutoff = now - ROLLING_ERASE_MS;
  const dropState = {
    enabled: true,
    startedAtMs: cutoff - 900,
    windowMs: ROLLING_WINDOW_MS,
    segments: [
      { id: 'tiny-straddle', index: 1, startedAtMs: cutoff - 900, endedAtMs: cutoff + 1100, audioBytes: 2, text: 'short', kept: false, filePath: '/rec/short.pcm' }
    ],
    erasedCount: 0,
    lastErasedAtMs: 0
  };
  const dropped = eraseTrailingRollingWindow(dropState, now, ROLLING_ERASE_MS);
  assert.equal(dropped.removedSegments.length, 1);
  assert.equal(dropped.state.segments.length, 0);
  assert.equal(dropped.trimmedBytes, 2);
  assert.equal(dropped.erasedDurationSec, 2);

  // 3. advanceTapePosition must clamp non-finite currentSec / deltaSec instead of propagating NaN.
  const sample = createBundledSampleMeetingTape();
  const nanCurrent = advanceTapePosition(sample, Number.NaN, 5, 1);
  assert.equal(nanCurrent.position, 5);
  assert.equal(nanCurrent.ended, false);
  const nanDelta = advanceTapePosition(sample, 10, Number.NaN, 1);
  assert.equal(nanDelta.position, 10);
  assert.equal(nanDelta.ended, false);
});

// ============================================================================
// 7. DemoRepository end-to-end Wave 29D routes
// ============================================================================
test('DemoRepository serves cron preview/CRUD, task-workspace board & reorganize, space starter chat, usage pace, pair-codes, and remote tapes', async () => {
  const repo = new DemoRepository();

  // 1. Cron preview & tasks CRUD (rejecting forbidden wire fields)
  const preview = await repo.call('/api/v1/assistant/tasks/cron?cron=' + encodeURIComponent('0 9 * * 1-5'));
  assert.equal(preview.cron, '0 9 * * 1-5');
  assert.equal(preview.next_runs.length, 5);
  await assert.rejects(() => repo.call('/api/v1/assistant/tasks/cron?cron=' + encodeURIComponent('TZ=UTC 0 9 * * *')));
  await assert.rejects(() => repo.call('/api/v1/assistant/tasks', 'POST', { title: 'Bad', prompt: 'p', repeat: 'cron', cron: '0 9 * * *', schedule_kind: 'cron' }));
  const createdTask = await repo.call('/api/v1/assistant/tasks', 'POST', { title: 'Weekday Cron', prompt: 'Check CI', repeat: 'cron', cron: '*/15 9-17 * * 1-5', enabled: true });
  assert.equal(createdTask.task.cron, '*/15 9-17 * * 1-5');

  // 2. Todos board & Task Workspace v2 Kanban + reorganize
  const todosRes = await repo.call('/api/v1/todos');
  assert.ok(Array.isArray(todosRes.board.status_groups));
  const boardRes = await repo.call('/api/v1/modules/task-workspace/board?include_open_children=true');
  assert.ok(Array.isArray(boardRes.direction_groups));
  const firstTodoId = todosRes.todos[0].id;
  const reorgRes = await repo.call('/api/v1/modules/task-workspace/reorganize', 'POST', { ids: [firstTodoId], direction_id: 'demo-main' });
  assert.equal(reorgRes.updated, 1);
  assert.equal(reorgRes.direction_id, 'demo-main');

  // 3. Space starter conversation
  const started = await repo.call('/api/v1/assistant/conversations', 'POST', { main: false, space: 'release-ops', prompt: 'Status check?' });
  assert.equal(started.session.space, 'release-ops');

  // 4. Token Usage pace & Not Split
  const hoursRes = await repo.call('/api/v1/usage/hours?days=7');
  assert.ok(hoursRes.usage.pace);
  assert.equal(hoursRes.usage.pace.usual_hours.length, 24);
  assert.equal(hoursRes.usage.agents.length, 2);
  const projectsRes = await repo.call('/api/v1/usage/projects');
  assert.ok(projectsRes.usage.ranges[2].not_split.in > 0);

  // 5. Connect Device QR pair-codes (matches server/internal/hub/pairing.go:50-72 url + token + hub)
  const pairRes = await repo.call('/api/v1/auth/pair-codes', 'POST', { web: 'https://demo.hub.local/' });
  assert.ok(pairRes.token);
  assert.ok(pairRes.pair_url.startsWith('persona://pair?url='));
  assert.ok(pairRes.pair_url.includes('&token='));
  assert.ok(pairRes.pair_url.includes('&hub='));
  assert.ok(pairRes.web_url.includes('#token='));

  // 6. Remote meeting tapes listing via /fs (NOT /files) & raw UTF-8 byte download via requestBytes
  const tapesList = await repo.call(buildListRemoteTapesPath('demo-mac'));
  assert.equal(tapesList.entries.length, 1);
  assert.equal(tapesList.entries[0].name, 'release-sync-demo');
  const tapeBytes = await repo.transport.requestBytes(
    buildDownloadRemoteTapeFilePath('demo-mac', '~/.persona/meeting-tapes/release-sync-demo/tape.json'),
    'GET'
  );
  assert.ok(tapeBytes.data.byteLength > 0);
  const tapeJson = new TextDecoder().decode(new Uint8Array(tapeBytes.data));
  assert.ok(parseMeetingTapeJson(tapeJson) !== null);
});

// ============================================================================
// 8. ArkUI V2 guardrails + 4-locale parity & zero collisions
// ============================================================================
test('Wave 29D ArkUI components obey V2 guardrails (0 hex literals, 0 bare fp on SymbolGlyph, 0 chained bindSheet, 0 bindMenu arrows) and 4-locale i18n parity', () => {
  const newComponents = [
    'components/CronScheduleEditor.ets',
    'components/TodoKanbanBoard.ets',
    'components/TokenCalendarCard.ets',
    'components/PostPairingNetworkSheet.ets',
    'components/MeetingTapesPage.ets'
  ];

  for (const rel of newComponents) {
    const src = readEts(rel);
    assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} must have zero hardcoded hex literals`);
    assert.doesNotMatch(src, /SymbolGlyph\([^)]*\)[^\n;]*\.fontSize\(\s*\d+\s*\)/, `${rel} must not pass bare numeric fp to SymbolGlyph.fontSize`);
    assert.doesNotMatch(src, /\.bindMenu\(\s*\(/, `${rel} must not wrap bindMenu in arrow function`);
    assert.doesNotMatch(src, /\.bindSheet\([^)]*\)\s*\.bindSheet\(/, `${rel} must not chain bindSheet on one node`);
    assert.doesNotMatch(src, /Flex\(\{[^}]*wrap:\s*FlexWrap\.Wrap[^}]*\}\)[\s\S]{0,400}\.layoutWeight\(/, `${rel} must not use layoutWeight inside wrapping Flex`);
  }

  // Verify 4-locale parity & zero collisions against all existing string resources
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const localeMaps = new Map();
  const allTrKeys = new Set();
  for (const rel of [
    ...newComponents,
    'components/SettingsPage.ets',
    'components/TodoWorkspacePage.ets',
    'components/SpacesSheet.ets',
    'components/TokenUsageSheet.ets',
    'components/AssistantWelcome.ets',
    'components/DevicePage.ets',
    'components/KnowledgeRecordingView.ets'
  ]) {
    const src = readEts(rel);
    for (const m of src.matchAll(/\btr\('([a-z0-9_]+)'\)/g)) {
      if (/^(cron_|kanban_|space_home_|token_pace_|net_pair_|tapes_roll_)/.test(m[1])) {
        allTrKeys.add(m[1]);
      }
    }
  }

  for (const loc of locales) {
    const dir = new URL(`${loc}/element/`, resRoot);
    const existing = new Set();
    for (const f of readdirSync(dir)) {
      if (!f.endsWith('.json') || f === 'kanban_cron_pace_tapes.json') continue;
      const parsed = JSON.parse(readFileSync(new URL(f, dir), 'utf8'));
      for (const s of (parsed.string || [])) existing.add(s.name);
    }
    const mine = JSON.parse(readFileSync(new URL('kanban_cron_pace_tapes.json', dir), 'utf8')).string;
    const map = new Map();
    for (const s of mine) {
      assert.equal(existing.has(s.name), false, `Key collision in ${loc}: ${s.name}`);
      assert.equal(map.has(s.name), false, `Duplicate key in ${loc}: ${s.name}`);
      map.set(s.name, s.value);
    }
    localeMaps.set(loc, map);
  }

  const baseMap = localeMaps.get('base');
  for (const key of allTrKeys) {
    assert.equal(baseMap.has(key), true, `Missing tr() key in kanban_cron_pace_tapes.json: ${key}`);
  }
  const placeholders = (str) => [...str.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort().join(',');
  for (const loc of locales) {
    const map = localeMaps.get(loc);
    assert.equal(map.size, baseMap.size, `Locale ${loc} key count mismatch`);
    for (const [k, v] of baseMap.entries()) {
      assert.equal(map.has(k), true, `Locale ${loc} missing ${k}`);
      assert.equal(placeholders(map.get(k)), placeholders(v), `Placeholder mismatch for ${k} in ${loc}`);
    }
  }
});

// ============================================================================
// 9. Regression tests for PR #22390 independent review blocking bugs (#1–#9) & polish (#2–#9)
// ============================================================================
test('Blocking #1, #2, #3 & Polish #9: CF Access origin includes :443, candidates enforce https:// + max 8, trailing slash matches, and Hub switch resets sheet', () => {
  // Blocking #1: explicit :443 / :80 port matching HubTransport.hubCredentialOrigin
  assert.equal(formatHubCredentialOrigin('https://Hub.Example.COM/api'), 'https://hub.example.com:443');
  assert.equal(formatHubCredentialOrigin('https://hub.example.com:8443/prefix'), 'https://hub.example.com:8443');
  assert.equal(formatHubCredentialOrigin('https://[::1]/'), 'https://[::1]:443');
  const entriesWithPort = buildHubAddressEntries(
    'https://hub.example.com/',
    ['https://hub.example.com:8443/'],
    'https://hub.example.com:443',
    'https://hub.example.com:443'
  );
  assert.equal(entriesWithPort[0].hasAccessToken, true, 'Primary https://hub.example.com/ must match :443 accessOrigin');
  assert.equal(entriesWithPort[0].isInUse, true);
  assert.equal(entriesWithPort[1].hasAccessToken, false, 'Different port :8443 must NOT falsely match :443 accessOrigin');

  const sheetSrc = readEts('components/PostPairingNetworkSheet.ets');
  assert.match(sheetSrc, /import\s*\{\s*hubCredentialOrigin\s*\}\s*from\s*'\.\.\/platform\/HubTransport'/);
  assert.match(sheetSrc, /hubCredentialOrigin\(primary\)/);
  assert.match(sheetSrc, /@Monitor\('model',\s*'model\.profile'\)/);

  // Blocking #2: https://-only, max 8 alternates, reject credentials/query/hash/traversal
  assert.equal(MAX_CANDIDATE_HUB_ADDRESSES, 8);
  assert.equal(validateHubAddressInput('http://hub.example.com', []).status, 'unsupported_scheme');
  assert.equal(validateHubAddressInput('https://user:pass@hub.example.com', []).status, 'invalid');
  assert.equal(validateHubAddressInput('https://hub.example.com?foo=1', []).status, 'invalid');
  assert.equal(validateHubAddressInput('https://hub.example.com#frag', []).status, 'invalid');
  assert.equal(validateHubAddressInput('https://hub.example.com/a/../b', []).status, 'invalid');
  assert.equal(validateHubAddressInput('https://nine.example.com', [], 8).status, 'limit_reached');
  assert.equal(validateHubAddressInput('https://eight.example.com', [], 7).status, 'ready');

  const connectionSrc = readEts('models/ClientConnectionController.ets');
  const updateBlock = connectionSrc.slice(connectionSrc.indexOf('async updateHubAddresses('), connectionSrc.indexOf('async readHubAccessSummary('));
  assert.match(updateBlock, /normalizeCandidateHubUrl/);
  assert.match(updateBlock, /deduped\.length\s*>=\s*8/);
  assert.match(updateBlock, /this\.model\.selectProfile\(this\.model\.profile,\s*true\)/);

  // Blocking #3: trailing-slash mismatch never breaks Reorder / Remove / enabled checks
  const storedWithSlash = ['https://alt1.hub.local/', 'https://alt2.hub.local:8443/'];
  assert.equal(canonicalHubAddressKey('https://alt1.hub.local:443/'), 'https://alt1.hub.local');
  assert.equal(findAddressIndex(storedWithSlash, 'https://alt1.hub.local'), 0);
  assert.equal(findAddressIndex(storedWithSlash, 'https://alt2.hub.local:8443'), 1);
  assert.deepEqual(
    removeAddressMatching(storedWithSlash, 'https://alt1.hub.local'),
    ['https://alt2.hub.local:8443/']
  );
  assert.match(sheetSrc, /findAddressIndex\(list,\s*url\)/);
  assert.match(sheetSrc, /removeAddressMatching\(this\.candidateUrls\(\),\s*url\)/);
});

test('Blocking #4: Remote meeting tapes use /fs directory listing and requestBytes (32 MiB cap) for tape.json', () => {
  const listPath = buildListRemoteTapesPath('mac-1');
  assert.ok(listPath.includes('/api/v1/machines/mac-1/fs?'), `Expected /fs route, got ${listPath}`);
  assert.equal(listPath.includes('/files?'), false, 'MUST NEVER hit non-existent GET /files');
  assert.equal(MEETING_TAPE_MAX_BYTES, 32 * 1024 * 1024);

  const pageSrc = readEts('components/MeetingTapesPage.ets');
  assert.match(pageSrc, /transport\.requestBytes\(/);
  assert.match(pageSrc, /MEETING_TAPE_MAX_BYTES/);
  assert.match(pageSrc, /TextDecoder\.create\('utf-8'/);
});

test('Blocking #5 & Polish #8: NativeRecording.truncateTrailingAudio blocks traversal, serializes active FD, refuses false success, and KnowledgeRecording trims transcript', async () => {
  const recId = '11111111-2222-4333-8444-555555555555';
  const resetMock = () => {
    mockFileIoState.files.clear();
    mockFileIoState.dirs.clear();
    mockFileIoState.unlinked.length = 0;
    mockFileIoState.truncated.length = 0;
    mockFileIoState.opened.length = 0;
    mockFileIoState.closed.length = 0;
    mockFileIoState.synced.length = 0;
    mockFileIoState.writes.length = 0;
    mockFileIoState.truncateAvailable = true;
    mockFileIoState.truncateShouldThrow = false;
  };

  // 5a. Empty directory & path-traversal rejection (never unlinks outside owned directory)
  resetMock();
  const uninitRec = new NativeRecording();
  assert.equal(await uninitRec.truncateTrailingAudio(recId, 1000, ['/etc/passwd']), -1);
  assert.equal(mockFileIoState.unlinked.length, 0);

  const rec = new NativeRecording();
  await rec.initialize({ filesDir: '/app/files' });
  const dir = '/app/files/knowledge-recordings';
  const pcmPath = `${dir}/${recId}.pcm`;
  mockFileIoState.files.set(pcmPath, 400000);
  mockFileIoState.files.set('/app/files/secret.txt', 128);

  assert.equal(await rec.truncateTrailingAudio(recId, 1000, [`${dir}/../secret.txt`]), -1);
  assert.equal(await rec.truncateTrailingAudio(recId, 1000, [`${dir}\\evil.pcm`]), -1);
  assert.equal(await rec.truncateTrailingAudio(recId, 1000, [`${dir}/ok.pcm\u0000`]), -1);
  assert.equal(mockFileIoState.unlinked.length, 0, 'Must NOT unlink any path when traversal is present');

  // 5b. Missing truncateSync with alignedKeep > 0 OR thrown error MUST return -1 (no false success)
  mockFileIoState.truncateAvailable = false;
  assert.equal(await rec.truncateTrailingAudio(recId, 100000), -1);
  mockFileIoState.truncateAvailable = true;
  mockFileIoState.truncateShouldThrow = true;
  assert.equal(await rec.truncateTrailingAudio(recId, 100000), -1);

  // 5c. Active-FD serialization: pause capturer -> drain queue -> fsync+close -> truncate -> reopen APPEND -> resume capturer
  mockFileIoState.truncateShouldThrow = false;
  const lifecycleEvents = [];
  const fakeCapturer = {
    async stop() { lifecycleEvents.push('capturer.stop'); },
    async start() { lifecycleEvents.push('capturer.start'); }
  };
  const oldQueue = new AudioWriteQueue(async (buf) => {
    lifecycleEvents.push('queue.write:' + buf.byteLength);
    return buf.byteLength;
  }, () => {}, 1024 * 1024, undefined, 400000);
  rec['activeId'] = recId;
  rec['activePath'] = pcmPath;
  rec['activeBytes'] = 400000;
  rec['fileDescriptor'] = 77;
  rec['capturer'] = fakeCapturer;
  rec['writeQueue'] = oldQueue;

  const kept = await rec.truncateTrailingAudio(recId, 100000);
  assert.equal(kept, 300000);
  assert.deepEqual(lifecycleEvents, ['capturer.stop', 'capturer.start']);
  assert.ok(mockFileIoState.synced.includes(77), 'Must fsync old FD before closing');
  assert.ok(mockFileIoState.closed.includes(77), 'Must close old FD before truncating');
  assert.equal(mockFileIoState.truncated.length, 1);
  assert.equal(mockFileIoState.truncated[0].len, 300000);
  assert.equal(mockFileIoState.opened.length, 1);
  assert.ok((mockFileIoState.opened[0].flags & 32) !== 0, 'Must reopen with OpenMode.APPEND');
  assert.equal(rec['activeBytes'], 300000);
  assert.equal(rec['writeQueue'].totalWrittenBytes, 300000);

  // 5d. KnowledgeRecording: failed disk truncation MUST reject without mutating rolling state,
  //     and successful truncation MUST trim updated.transcript so erased speech does not remain!
  const now = Date.UTC(2026, 10, 27, 12, 0, 0);
  const failingKr = new KnowledgeRecording({ async truncateTrailingAudio() { return -1; } });
  try {
    failingKr.setRollingMode(true, now - 20 * 60000);
    await failingKr.recordRollingSegment(now - 3 * 60000, now, 128000, 'private speech', false, '', now);
    failingKr.entry = {
      id: recId, profileId: 'p1', hubId: 'h1', managerId: 'm1',
      startedAt: new Date(now - 900000).toISOString(), endedAt: new Date(now).toISOString(),
      duration: 900, audioBytes: 900 * ROLLING_PCM_BYTES_PER_SECOND, language: 'zh-CN', title: 'Test',
      captureState: 'stopped', transcriptionState: 'complete', uploadState: 'idle',
      transcript: 'Keep me\nErase me', error: '', uploadError: '', revision: 1, serverRevision: 0,
      serverStatus: '', interrupted: false
    };
    await assert.rejects(() => failingKr.eraseLastTenMinutes(now), /rolling_erase_failed/);
    assert.equal(failingKr.rollingSegments.length, 1, 'State must remain unchanged when on-disk erase fails');
    assert.equal(failingKr.entry.transcript, 'Keep me\nErase me');
  } finally {
    await failingKr.dispose();
  }

  const okKr = new KnowledgeRecording({
    async truncateTrailingAudio(_id, dropBytes) {
      return Math.max(0, 900 * ROLLING_PCM_BYTES_PER_SECOND - dropBytes);
    }
  });
  try {
    okKr.setRollingMode(true, now - 15 * 60000);
    await okKr.recordRollingSegment(now - 15 * 60000, now - 12 * 60000, 180 * ROLLING_PCM_BYTES_PER_SECOND, 'Early topic', false, '', now);
    await okKr.recordRollingSegment(now - 5 * 60000, now, 300 * ROLLING_PCM_BYTES_PER_SECOND, 'Secret tail', false, '', now);
    okKr.entry = {
      id: recId, profileId: 'p1', hubId: 'h1', managerId: 'm1',
      startedAt: new Date(now - 900000).toISOString(), endedAt: new Date(now).toISOString(),
      duration: 900, audioBytes: 900 * ROLLING_PCM_BYTES_PER_SECOND, language: 'zh-CN', title: 'Test',
      captureState: 'stopped', transcriptionState: 'complete', uploadState: 'idle',
      transcript: 'Early topic\nSecret tail', error: '', uploadError: '', revision: 1, serverRevision: 0,
      serverStatus: '', interrupted: false,
      uploadBody: {
        revision: 1, started_at: '', ended_at: '', duration: 900, language: 'zh-CN', device: 'Harmony',
        title: 'Test', bookmarks: [], complete: true, kind: 'meeting',
        segments: [
          { start: 10, end: 120, text: 'Early topic' },
          { start: 650, end: 880, text: 'Secret tail' }
        ]
      }
    };
    await okKr.eraseLastTenMinutes(now);
    assert.equal(okKr.entry.duration, 600);
    assert.equal(okKr.entry.transcript, 'Early topic', 'Erased speech MUST be removed from updated.transcript');
    assert.equal(okKr.transcript, 'Early topic');
    assert.equal(okKr.entry.uploadBody.segments.length, 1);
  } finally {
    await okKr.dispose();
  }
});

test('Blocking #6, #7, #8, #9 & Polish #2–#6: phone board tab, Kanban ForEach keys, SpacesSheet non-nested buttons + timeout, TokenCalendarCard guards, Cron polish', () => {
  // Blocking #6: TodoWorkspacePage phoneListControls includes 'board' and calls setViewMode
  const todoPageSrc = readEts('components/TodoWorkspacePage.ets');
  const phoneControlsStart = todoPageSrc.indexOf('@Builder phoneListControls()');
  const phoneControlsBlock = todoPageSrc.slice(phoneControlsStart, phoneControlsStart + 2100);
  assert.match(phoneControlsBlock, /ForEach\(this\.workspace\.availableViewModes\(\)/);
  assert.match(phoneControlsBlock, /this\.workspace\.viewMode===mode/);
  assert.match(phoneControlsBlock, /this\.workspace\.setViewMode\(mode\)/);

  // Blocking #7 & Polish #3: TodoKanbanBoard @Computed + digest keys; TodoWorkspace board directions & boolean refreshBoard
  const kanbanSrc = readEts('components/TodoKanbanBoard.ets');
  assert.match(kanbanSrc, /@Computed get cachedBoardData\(\)/);
  assert.match(kanbanSrc, /hasPendingDecision[\s\S]*childDone[\s\S]*childTotal[\s\S]*dueLabel[\s\S]*notesPreview/);
  assert.match(kanbanSrc, /col\.doneCount/);
  assert.match(kanbanSrc, /col\.cards\.map\(/);
  const todoWsSrc = readEts('models/TodoWorkspace.ets');
  assert.match(todoWsSrc, /this\.effectiveGroup\(\) === 'direction' \|\| this\.viewMode === 'board'/);
  assert.match(todoWsSrc, /async refreshBoard\(query\?: KanbanBoardQuery\): Promise<boolean>/);
  assert.match(todoWsSrc, /const refreshed = await this\.refreshBoard\(\);\s*if \(refreshed && this\.ownsScope\(owner\)\)/);

  // Blocking #8 & Polish #6: SpacesSheet no nested Button-in-Button, awaited loadAutoResumePref, scope reset, 110000ms timeout
  const spacesSrc = readEts('components/SpacesSheet.ets');
  assert.match(spacesSrc, /await this\.loadAutoResumePref\(\);\s*if \(!this\.mounted\) return;\s*await this\.loadTracks\(\);/);
  assert.match(spacesSrc, /this\.autoResumeEnabled = false;\s*this\.failedStart = undefined;\s*this\.composerDraft = '';\s*this\.startingConversation = false;\s*this\.startConvSeq\+\+;/);
  assert.match(spacesSrc, /startSpaceConversationPath\(\)[\s\S]{0,220}110000/);
  const listItemStart = spacesSrc.indexOf("ForEach(this.visibleSpaces, (track: AssistantTrack)");
  const listItemEnd = spacesSrc.indexOf(".swipeAction(!track.archived", listItemStart);
  const listItemBlock = spacesSrc.slice(listItemStart, listItemEnd);
  const primaryBtnClose = listItemBlock.indexOf(".id('spaces.item.' + track.slug)");
  const homeBtnIdx = listItemBlock.indexOf("tr('space_home_open_home')");
  assert.ok(primaryBtnClose > 0 && homeBtnIdx > primaryBtnClose, 'Home Button MUST be a sibling after primary Button, never nested inside it');

  // Blocking #9 & Polish #4: TokenCalendarCard !stored hide + clear on owner switch/error + non-frozen heatmap keys + TokenUsageSheet pendingWidthReload
  const cardSrc = readEts('components/TokenCalendarCard.ets');
  assert.match(cardSrc, /if \(!parsedDays\.stored \|\| !hasAny\)/);
  assert.match(cardSrc, /this\.daysData && this\.daysData\.stored && this\.heatmap\.columns\.length > 0/);
  assert.match(cardSrc, /onOwnerChanged\(\): void \{\s*this\.clearUsageState\(\);/);
  assert.match(cardSrc, /this\.hoursData\.stored === false/);
  assert.doesNotMatch(cardSrc, /\(col: HeatmapCell\[\], colIdx: number\) => String\(colIdx\)\)/);
  const usageSheetSrc = readEts('components/TokenUsageSheet.ets');
  assert.match(usageSheetSrc, /this\.hoursData\.stored === false/);
  assert.match(usageSheetSrc, /pendingWidthReload/);
  assert.doesNotMatch(usageSheetSrc, /\(col: HeatmapCell\[\], colIdx: number\) => String\(colIdx\)\)/);

  // Polish #2 & #3: ManagementModel.setScheduleEnabled preserves cron; CronScheduleEditor removes dead branch; CronSchedule rejects impossible calendar dates
  const mgmtSrc = readEts('models/ManagementModel.ets');
  const setEnBlock = mgmtSrc.slice(mgmtSrc.indexOf('async setScheduleEnabled('), mgmtSrc.indexOf('beginSchedule('));
  assert.match(setEnBlock, /buildScheduleTaskPayload\(/);
  assert.match(setEnBlock, /cron:\s*draft\.cron/);
  const cronEditorSrc = readEts('components/CronScheduleEditor.ets');
  assert.doesNotMatch(cronEditorSrc, /parseVisualCron\(this\.cron\) === null\)\s*\{[\s\S]{0,160}const parsed = parseVisualCron\(this\.cron\)/);
  assert.equal(validateCronExpression('0 9 31 2 *').errorCode, 'cron_err_never');
  assert.equal(validateCronExpression('0 9 30 2 *').errorCode, 'cron_err_never');
  assert.equal(validateCronExpression('0 9 31 4,6,9,11 *').errorCode, 'cron_err_never');
  assert.equal(validateCronExpression('0 9 29 2 *').valid, true);
  assert.equal(validateCronExpression('0 9 * * 7/2').errorCode, 'cron_err_dow');
});
