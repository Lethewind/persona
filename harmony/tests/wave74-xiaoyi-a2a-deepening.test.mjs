import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { resolve } from 'node:path';

registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.includes('/entry/src/main/ets/core/') && specifier.startsWith('./') && !/\.[a-z]+$/i.test(specifier)) {
      return { url: new URL(specifier + '.ts', context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  }
});

const {
  buildXiaoYiScopedDeepLink,
  formatXiaoYiError,
  hasSensitiveXiaoYiText,
  normalizeXiaoYiCaptureTarget,
  planXiaoYiVoiceCapture,
  selectXiaoYiMeetingTarget,
  summarizeXiaoYiNextMeetings,
  summarizeXiaoYiSwarmStatus
} = await import('../entry/src/main/ets/core/XiaoYiActions.ts');
const { parseXiaoYiUri } = await import('../entry/src/main/ets/core/XiaoYiRoutes.ts');
const {
  XIAOYI_INTENT_CATALOG,
  buildSafeSuggestionSeeds
} = await import('../entry/src/main/ets/core/XiaoYiIntentCatalog.ts');
const {
  A2ATaskState,
  XiaoYiA2AEngine,
  classifyA2AIntent
} = await import('../entry/src/main/ets/core/XiaoYiA2AEngine.ts');
const MeetingsBooking = await import('../entry/src/main/ets/core/MeetingsBooking.ts');

const MAIN_DIR = resolve(new URL('../entry/src/main', import.meta.url).pathname);

function makeSink() {
  const statuses = [];
  const artifacts = [];
  return {
    statuses,
    artifacts,
    updateStatus(taskId, state, messageText) {
      statuses.push({ taskId, state, messageText });
    },
    addArtifact(taskId, artifact) {
      artifacts.push({ taskId, ...artifact });
    }
  };
}

function makeBaseBridge(overrides = {}) {
  const calls = [];
  return {
    calls,
    async isDeviceLocked() { return false; },
    async askPersona() { throw new Error('unexpected askPersona'); },
    async checkStatus() {
      return { workingCount: 1, pendingCount: 0, unreadPersonalCount: 0, headline: 'ok', detail: '', spokenText: 'ok' };
    },
    async isRecordingAllowed() { return true; },
    async addTodo(title, notes) {
      calls.push({ op: 'addTodo', title, notes });
      return { id: 'todo-9', title, deepLinkUri: 'persona://open?dest=todos' };
    },
    async quickVoiceCapture(content, target) {
      calls.push({ op: 'quickVoiceCapture', content, target });
      const plan = planXiaoYiVoiceCapture(content, target, '', false, 'hub-1', 'mgr-1');
      if (!plan.ok) throw new Error(plan.errorCode);
      return {
        target: plan.target,
        id: plan.target === 'todo' ? 'todo-1' : '',
        text: plan.redacted ? '' : (plan.target === 'draft' ? plan.draftText : plan.title),
        redacted: plan.redacted,
        autoSend: false,
        deepLinkUri: plan.deepLinkUri
      };
    },
    async logWater() { throw new Error('unexpected logWater'); },
    async searchKnowledge() { return []; },
    async sendAgentTask() { throw new Error('unexpected sendAgentTask'); },
    async interruptSession() {},
    async getContextConversation() { return undefined; },
    async setContextConversation() {},
    formatError(err) { return err.message || 'xiaoyi_failed'; },
    ...overrides
  };
}

function loadHeadlessMeetingHarness() {
  const src = readFileSync(resolve(MAIN_DIR, 'ets/xiaoyi/HeadlessHubService.ets'), 'utf8');
  const mStart = src.indexOf('  /** Best-effort profile/manager-scoped fallback URI');
  const mEnd = src.lastIndexOf('\n}');
  assert.ok(mStart > 0 && mEnd > mStart);
  const body = stripTypeScriptTypes(
    `class Harness {\n${src.slice(mStart, mEnd)}\n}`,
    { mode: 'strip' }
  ) + '\nreturn Harness;';
  class HeadlessHubFailure extends Error {
    constructor(code, host = '', target = '') { super(code); this.code = code; this.host = host; this.target = target; }
  }
  const Wire = {
    text: (obj, key, fb = '') => (obj && typeof obj[key] === 'string' ? obj[key] : fb),
    bool: (obj, key, fb = false) => (obj && typeof obj[key] === 'boolean' ? obj[key] : fb),
    number: (obj, key, fb = 0) => (obj && typeof obj[key] === 'number' && Number.isFinite(obj[key]) ? obj[key] : fb),
    object: (obj, key) => (obj && obj[key] && typeof obj[key] === 'object' && !Array.isArray(obj[key]) ? obj[key] : {}),
    rows: (obj, key) => (obj && Array.isArray(obj[key]) ? obj[key] : [])
  };
  return new Function(
    'HeadlessHubFailure', 'Wire', 'util',
    'MEETINGS_JOIN_PATH', 'buildMeetingBookingSkipRequest', 'buildMeetingJoinEventRequest',
    'meetingsBookingSkipPath', 'meetingsUpcomingPath', 'parseMeetingsUpcoming', 'parseStrictRfc3339Ms',
    'buildXiaoYiScopedDeepLink', 'buildXiaoYiRouteUri', 'createXiaoYiRoute',
    'hasSensitiveXiaoYiText', 'planXiaoYiVoiceCapture', 'sanitizeXiaoYiId',
    'selectXiaoYiMeetingTarget', 'summarizeXiaoYiNextMeetings', 'summarizeXiaoYiSwarmStatus',
    body
  )(
    HeadlessHubFailure, Wire, { generateRandomUUID: () => 'UUID-1' },
    MeetingsBooking.MEETINGS_JOIN_PATH,
    MeetingsBooking.buildMeetingBookingSkipRequest,
    MeetingsBooking.buildMeetingJoinEventRequest,
    MeetingsBooking.meetingsBookingSkipPath,
    MeetingsBooking.meetingsUpcomingPath,
    MeetingsBooking.parseMeetingsUpcoming,
    MeetingsBooking.parseStrictRfc3339Ms,
    buildXiaoYiScopedDeepLink,
    (r) => `persona://open?dest=${r.dest}`,
    (dest) => ({ dest }),
    hasSensitiveXiaoYiText,
    planXiaoYiVoiceCapture,
    (raw) => {
      const t = (raw || '').trim();
      if (!t || t.length > 256 || /[\u0000-\u001f\u007f]/.test(t) || hasSensitiveXiaoYiText(t)) return '';
      return t;
    },
    selectXiaoYiMeetingTarget,
    summarizeXiaoYiNextMeetings,
    summarizeXiaoYiSwarmStatus
  );
}

test('Wave 74: summarizeXiaoYiNextMeetings enforces lock-screen redaction, opaque redacted ID & duplicate-ID privacy', () => {
  const now = 1_700_000_000_000;
  const meetings = [
    { id: 'past', bookingId: '', title: 'Old', provider: 'Zoom', startMs: now - 7_200_000, endMs: now - 3_600_000, status: 'ended', autoJoinEnabled: false, canJoin: false, canSkip: false, isPrivate: false },
    { id: 'bad-start', bookingId: '', title: 'ZeroStart', provider: 'Zoom', startMs: 0, endMs: now + 1_800_000, status: 'live', autoJoinEnabled: false, canJoin: true, canSkip: false, isPrivate: false },
    { id: 'm-1', bookingId: 'bk-1', title: 'Design Review', provider: 'https://zoom.us/j/123', startMs: now + 600_000, endMs: now + 3_600_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false }
  ];

  const unlocked = summarizeXiaoYiNextMeetings(meetings, now, false, true, 'en', 'hub-1', 'mgr-1');
  assert.equal(unlocked.totalCount, 1);
  assert.equal(unlocked.redacted, false);
  assert.equal(unlocked.nextMeeting?.id, 'm-1');
  assert.equal(unlocked.nextMeeting?.title, 'Design Review');
  assert.equal(unlocked.nextMeeting?.provider, 'Zoom');
  const parsedUri = parseXiaoYiUri(unlocked.deepLinkUri);
  assert.equal(parsedUri?.dest, 'recording');
  assert.equal(parsedUri?.profile, 'hub-1');
  assert.equal(parsedUri?.manager, 'mgr-1');

  // Locked device hides id, bookingId, title & provider completely
  const locked = summarizeXiaoYiNextMeetings(meetings, now, true, true, 'zh-Hans', 'hub-1', 'mgr-1');
  assert.equal(locked.redacted, true);
  assert.equal(locked.deepLinkUri, '');
  assert.equal(locked.nextMeeting?.id, '');
  assert.equal(locked.nextMeeting?.bookingId, '');
  assert.equal(locked.nextMeeting?.title, '');
  assert.equal(locked.nextMeeting?.provider, '');
  assert.doesNotMatch(JSON.stringify(locked), /Design Review|Zoom|m-1|bk-1/);

  // Provider URL containing a query credential fails closed
  const pwdProvider = summarizeXiaoYiNextMeetings([
    { id: 'm-pwd', bookingId: 'bk-p', title: 'Design Review', provider: 'https://zoom.us/j/123?pwd=hide', startMs: now + 600_000, endMs: now + 3_600_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false }
  ], now, false, true, 'en');
  assert.equal(pwdProvider.redacted, true);
  assert.doesNotMatch(JSON.stringify(pwdProvider), /Design Review|Zoom|pwd=hide|m-pwd/);

  // Recording module off surfaces refusal notice
  const recOff = summarizeXiaoYiNextMeetings(meetings, now, false, false, 'en');
  assert.equal(recOff.recordingAllowed, false);
  assert.match(recOff.spokenText, /Meeting recording is off/);

  // Conflicting duplicate IDs (incl. expired private duplicate) fail closed in both orders
  const pubDup = { id: 'dup', bookingId: 'b1', title: 'BoardSecret', provider: 'Feishu', startMs: now + 300_000, endMs: now + 1_800_000, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: true, isPrivate: false };
  const privExpired = { id: ' dup ', bookingId: 'b2', title: 'BoardSecret', provider: 'Feishu', startMs: now - 7_200_000, endMs: now - 3_600_000, status: 'ended', autoJoinEnabled: false, canJoin: false, canSkip: false, isPrivate: true };
  for (const order of [[pubDup, privExpired], [privExpired, pubDup]]) {
    const dupSum = summarizeXiaoYiNextMeetings(order, now, false, true, 'en');
    assert.equal(dupSum.redacted, true);
    assert.equal(dupSum.nextMeeting?.id, '');
    assert.equal(dupSum.nextMeeting?.title, '');
    assert.doesNotMatch(JSON.stringify(dupSum), /BoardSecret|Feishu|dup/);
  }
});

test('Wave 74: selectXiaoYiMeetingTarget preserves ID semantics, shared privacy scan & ambiguity fencing', () => {
  const now = 1_700_000_000_000;
  const list = [
    { id: 'ev-1', bookingId: 'bk-1', title: 'Product Sync', provider: 'Zoom', startMs: now + 300_000, endMs: now + 1_800_000, status: 'upcoming', autoJoinEnabled: true, canJoin: true, canSkip: true, isPrivate: false },
    { id: 'ev-2', bookingId: '', title: 'Product Demo', provider: 'Feishu', startMs: now + 600_000, endMs: now + 2_400_000, status: 'upcoming', autoJoinEnabled: false, canJoin: true, canSkip: false, isPrivate: false }
  ];

  // Action validation & error code alignment
  assert.equal(selectXiaoYiMeetingTarget(list, 'cancel', '', now).errorCode, 'xy2_meeting_invalid_action');
  assert.equal(formatXiaoYiError('xy2_meeting_invalid_action').key, 'xy2_meeting_invalid_action');
  assert.equal(formatXiaoYiError('xy2_meeting_ambiguous').key, 'xy2_meeting_ambiguous');
  assert.equal(formatXiaoYiError('xy2_capture_empty').key, 'xy2_capture_empty');

  // Explicit missing meetingId matching another title must NOT fall back to title
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', { meetingId: 'sync' }, now).errorCode, 'xy2_meeting_not_found');
  // Conflicting meetingId and bookingId must NOT match
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', { meetingId: 'ev-2', bookingId: 'bk-1' }, now).errorCode, 'xy2_meeting_not_found');
  // Event/booking ID collision: explicit bookingId matches ONLY bookingId
  assert.equal(selectXiaoYiMeetingTarget(list, 'join', { bookingId: 'ev-1' }, now).errorCode, 'xy2_meeting_not_found');
  // Whitespace-only meetingId does NOT mask valid bookingId
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', { meetingId: '   ', bookingId: 'bk-1' }, now).ok, true);
  // Missing/false capability fails closed
  assert.equal(selectXiaoYiMeetingTarget([{ ...list[0], canJoin: undefined }], 'join', { meetingId: 'ev-1' }, now).errorCode, 'xy2_meeting_not_joinable');
  assert.equal(selectXiaoYiMeetingTarget(list, 'skip', { meetingId: 'ev-2' }, now).errorCode, 'xy2_meeting_not_skippable');

  // Duplicate expired private copy redacts target & blocks title matching
  const withExpiredPriv = [
    ...list,
    { id: ' ev-1 ', bookingId: 'bk-priv', title: 'Product Sync', provider: 'Zoom', startMs: now - 7_200_000, endMs: now - 3_600_000, status: 'ended', autoJoinEnabled: false, canJoin: false, canSkip: false, isPrivate: true }
  ];
  assert.equal(selectXiaoYiMeetingTarget(withExpiredPriv, 'join', { titleQuery: 'Product Sync' }, now).errorCode, 'xy2_meeting_not_found');
  const byIdRedacted = selectXiaoYiMeetingTarget(withExpiredPriv, 'join', { meetingId: 'ev-1' }, now);
  assert.equal(byIdRedacted.ok, true);
  assert.equal(byIdRedacted.redacted, true);
  assert.equal(byIdRedacted.target, '');

  // Multiple live or tied upcoming meetings return xy2_meeting_ambiguous regardless of order
  const twoLive = [
    { ...list[0], startMs: now - 600_000 },
    { ...list[1], startMs: now - 120_000 }
  ];
  assert.equal(selectXiaoYiMeetingTarget(twoLive, 'join', '', now).errorCode, 'xy2_meeting_ambiguous');
  assert.equal(selectXiaoYiMeetingTarget(twoLive.slice().reverse(), 'join', '', now).errorCode, 'xy2_meeting_ambiguous');
  const tiedUpcoming = [
    { ...list[0], startMs: now + 300_000 },
    { ...list[1], startMs: now + 300_000 }
  ];
  assert.equal(selectXiaoYiMeetingTarget(tiedUpcoming, 'join', '', now).errorCode, 'xy2_meeting_ambiguous');
  assert.equal(selectXiaoYiMeetingTarget(list, 'join', '', now).meeting?.id, 'ev-1');
});

test('Wave 74: Swarm per-team progress clamp & scoped deep-link round-trips', () => {
  const mixed = [
    { machine: 'mac-1', session: 's-1', swarmId: 'a', title: 'Over', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 100, totalThreads: 1 },
    { machine: 'mac-2', session: 's-2', swarmId: 'b', title: 'Pending', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 99 },
    { machine: 'mac-3', session: 's-3', swarmId: 'c', title: 'NoTotal', active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 50, totalThreads: 0 }
  ];
  const sum = summarizeXiaoYiSwarmStatus(mixed, false, 'en', 'hub-1', 'mgr-1');
  assert.equal(sum.activeCount, 3);
  assert.equal(sum.doneThreads, 1);
  assert.equal(sum.totalThreads, 100);
  assert.equal(sum.progressPercent, 1);
  assert.equal(parseXiaoYiUri(sum.deepLinkUri)?.dest, 'agents');

  // Single swarm unlocked vs locked & invalid profile scope downgrades session -> agents
  const one = [{ machine: 'mac-1', session: 's-1', swarmId: 'sw-1', title: 'Core Build', active: true, workingCount: 2, waitingCount: 1, totalCount: 3, doneThreads: 1, totalThreads: 4 }];
  const sUri = parseXiaoYiUri(summarizeXiaoYiSwarmStatus(one, false, 'en', 'hub-1', 'mgr-1').deepLinkUri);
  assert.equal(sUri?.dest, 'session');
  assert.equal(sUri?.machine, 'mac-1');
  assert.equal(sUri?.session, 's-1');
  assert.equal(summarizeXiaoYiSwarmStatus(one, true, 'en', 'hub-1', 'mgr-1').deepLinkUri, '');
  const badScope = parseXiaoYiUri(buildXiaoYiScopedDeepLink('session', 'token=bad123', 'mgr-1', 'mac-1', 's-1'));
  assert.equal(badScope?.dest, 'agents');
  assert.equal(badScope?.profile, '');
  assert.equal(badScope?.machine, '');

  // More than 99 active swarms stay uncapped in summary count
  const many = Array.from({ length: 105 }, (_, i) => ({
    machine: 'm', session: `s-${i}`, swarmId: `sw-${i}`, title: `T${i}`, active: true, workingCount: 1, waitingCount: 0, totalCount: 1, doneThreads: 0, totalThreads: 0
  }));
  assert.equal(summarizeXiaoYiSwarmStatus(many, false, 'en').activeCount, 105);
});

test('Wave 74: planXiaoYiVoiceCapture enforces unlock, pre-truncation secret check & zero URI leakage', () => {
  assert.equal(planXiaoYiVoiceCapture('Review PR', 'todo', '', true).errorCode, 'xiaoyi_unlock_required');
  assert.equal(planXiaoYiVoiceCapture('Review PR', 'draft', '', true).errorCode, 'xiaoyi_unlock_required');
  assert.equal(planXiaoYiVoiceCapture('   ', 'todo', '', false).errorCode, 'xy2_capture_empty');

  // Pre-truncation secret detection (secret placed beyond 240 chars)
  const padded = 'a'.repeat(260) + ' api_key=supersecret999';
  const paddedTodo = planXiaoYiVoiceCapture(padded, 'todo', '', false, 'hub-1', 'mgr-1');
  assert.equal(paddedTodo.ok, true);
  assert.equal(paddedTodo.redacted, true);

  // Sensitive unlocked draft is blocked from URI embedding
  const secretDraft = planXiaoYiVoiceCapture('token=supersecret999', 'draft', '', false, 'hub-1', 'mgr-1');
  assert.equal(secretDraft.ok, false);
  assert.equal(secretDraft.errorCode, 'xiaoyi_needs_screen');
  assert.equal(secretDraft.redacted, true);
  assert.doesNotMatch(secretDraft.deepLinkUri, /supersecret999|text=/);

  // Safe non-ASCII draft round-trips through parseXiaoYiUri with autoSend=false
  const okDraft = planXiaoYiVoiceCapture('明天发版前检查测试报告', 'draft', '', false, 'hub-1', 'mgr-1');
  assert.equal(okDraft.ok, true);
  assert.equal(okDraft.autoSend, false);
  assert.equal(parseXiaoYiUri(okDraft.deepLinkUri)?.text, '明天发版前检查测试报告');

  // Extended credential formats + control-char-split keys blocked on draft & redacted on todo
  for (const cred of [
    'api-key=exampleCred123',
    'X-API-Key: exampleCred123',
    'Authorization: Basic exampleCred123',
    'a\u0000pi_key=exampleCred123'
  ]) {
    const d = planXiaoYiVoiceCapture(cred, 'draft', '', false, 'hub-1', 'mgr-1');
    assert.equal(d.ok, false, `expected draft refusal for ${cred}`);
    assert.equal(d.errorCode, 'xiaoyi_needs_screen');
    assert.equal(d.redacted, true);
    assert.doesNotMatch(d.deepLinkUri, /exampleCred123|text=/);
    const t = planXiaoYiVoiceCapture(cred, 'todo', '', false, 'hub-1', 'mgr-1');
    assert.equal(t.ok, true);
    assert.equal(t.redacted, true);
  }
  assert.equal(normalizeXiaoYiCaptureTarget(' draft '), 'draft');
  assert.equal(normalizeXiaoYiCaptureTarget('草稿'), 'draft');
  assert.equal(normalizeXiaoYiCaptureTarget('下書き'), 'draft');
  assert.equal(normalizeXiaoYiCaptureTarget('todo'), 'todo');
});

test('Wave 74: A2A grammar, fail-closed recording/capture capabilities, redaction & cancellation', async () => {
  assert.equal(classifyA2AIntent('Next meeting').kind, 'next_meeting');
  assert.equal(classifyA2AIntent('quick capture as draft: review tomorrow').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('quick capture to draft: review tomorrow').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('voice note as draft').kind, 'voice_capture');
  assert.equal(classifyA2AIntent('voice note as draft').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('语音速记草稿').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('速记草稿：').captureTarget, 'draft');
  assert.equal(classifyA2AIntent('入会申请审批').kind, 'ask_persona');
  assert.equal(classifyA2AIntent('入会').kind, 'manage_meeting');
  assert.equal(classifyA2AIntent('add to-do: buy coffee').kind, 'add_todo');

  // Empty explicit draft directive returns INPUT_REQUIRED and never calls addTodo
  const emptyDraftBridge = makeBaseBridge();
  const sEmpty = makeSink();
  await new XiaoYiA2AEngine(emptyDraftBridge).handleMethod('Execute', { taskId: 'te', contextId: 'c', messageId: 'me', userInput: '速记草稿：', parts: [], locale: 'zh-Hans' }, sEmpty);
  assert.equal(sEmpty.statuses.at(-1).state, A2ATaskState.INPUT_REQUIRED);
  assert.equal(emptyDraftBridge.calls.filter((c) => c.op === 'addTodo').length, 0);

  // Missing isRecordingAllowed fails closed with zero mutation
  let mutated = false;
  const noRecEngine = new XiaoYiA2AEngine(makeBaseBridge({
    isRecordingAllowed: undefined,
    async manageMeetingJoin() { mutated = true; return { action: 'join', title: 'X', redacted: false, deepLinkUri: 'persona://open?dest=recording' }; }
  }));
  const sNoRec = makeSink();
  await noRecEngine.handleMethod('Execute', { taskId: 'tr', contextId: 'c', userInput: 'join meeting Sync', parts: [], locale: 'en' }, sNoRec);
  assert.equal(sNoRec.statuses.at(-1).state, A2ATaskState.REJECTED);
  assert.equal(mutated, false);

  // Missing quickVoiceCapture fails closed with zero addTodo persistence
  const noCapBridge = makeBaseBridge({ quickVoiceCapture: undefined });
  const sNoCap = makeSink();
  await new XiaoYiA2AEngine(noCapBridge).handleMethod('Execute', { taskId: 'tc', contextId: 'c', userInput: 'voice note: api_key=secret123', parts: [], locale: 'en' }, sNoCap);
  assert.equal(sNoCap.statuses.at(-1).state, A2ATaskState.REJECTED);
  assert.equal(noCapBridge.calls.filter((c) => c.op === 'addTodo').length, 0);

  // Production-style quickVoiceCapture throwing unlock error -> terminal REJECTED
  const lockCapEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async quickVoiceCapture() { throw new Error('xiaoyi_unlock_required'); }
  }));
  const sLockCap = makeSink();
  await lockCapEngine.handleMethod('Execute', { taskId: 'tl', contextId: 'c', userInput: 'voice note: call mom', parts: [], locale: 'en' }, sLockCap);
  assert.equal(sLockCap.statuses.at(-1).state, A2ATaskState.REJECTED);

  // Sensitive unlocked todo receipt omits secret text everywhere
  const secTodoEngine = new XiaoYiA2AEngine(makeBaseBridge());
  const sSec = makeSink();
  await secTodoEngine.handleMethod('Execute', { taskId: 'ts', contextId: 'c', userInput: 'voice note: token=secretXYZ999', parts: [], locale: 'en' }, sSec);
  assert.equal(sSec.statuses.at(-1).state, A2ATaskState.COMPLETED);
  assert.doesNotMatch(JSON.stringify(sSec), /secretXYZ999/);

  // Ambiguous meeting returns INPUT_REQUIRED
  const ambigEngine = new XiaoYiA2AEngine(makeBaseBridge({
    async manageMeetingJoin() { throw new Error('xy2_meeting_ambiguous'); }
  }));
  const sAmb = makeSink();
  await ambigEngine.handleMethod('Execute', { taskId: 'ta', contextId: 'c', userInput: 'join meeting Sync', parts: [], locale: 'en' }, sAmb);
  assert.equal(sAmb.statuses.at(-1).state, A2ATaskState.INPUT_REQUIRED);
});

test('Wave 74: runtime HeadlessHubService boundary (POST payloads, lock transitions, cancellation & malformed end)', async () => {
  const Harness = loadHeadlessMeetingHarness();
  const futureStart = new Date(Date.now() + 600_000).toISOString();
  const futureEnd = new Date(Date.now() + 3_600_000).toISOString();
  const makeHub = (opts) => {
    const requests = [];
    let closed = 0;
    const h = new Harness();
    h.isDeviceLocked = opts.isDeviceLocked;
    h.assertRecordingModuleAllowed = async () => { if (opts.recOff) throw new Error('xiaoyi_recording_module_off'); };
    h.isRecordingModuleAllowed = async () => !opts.recOff;
    h.loadActiveProfile = async () => ({ id: 'hub-1', manager: 'mgr-1' });
    h.effectiveLocale = () => 'en';
    h.openConnection = async () => ({ profile: { id: 'hub-1', manager: 'mgr-1' }, host: 'hub.test', transport: { close: () => { closed++; } } });
    h.requestJson = async (_conn, path, method = 'GET', body) => {
      requests.push({ path, method, body });
      if (opts.onRequest) await opts.onRequest(path, method);
      if (method === 'GET') {
        return { providers: [], events: opts.events || [], until: futureEnd };
      }
      return { ok: true };
    };
    return { h, requests, getClosed: () => closed };
  };

  // 1. Valid skip POST sends exact path, method, and event_id body
  const okSkip = makeHub({
    isDeviceLocked: async () => false,
    events: [{ provider: 'zoom', event_id: 'ev-1', title: 'Sync', start: futureStart, end: futureEnd, booking_id: 'bk-1', private: false }]
  });
  const skipRes = await okSkip.h.manageMeetingJoin('skip', { meetingId: 'ev-1', bookingId: 'bk-1' });
  assert.equal(skipRes.action, 'skip');
  assert.equal(skipRes.meetingId, 'ev-1');
  assert.equal(okSkip.requests[1].path, '/api/v1/meetings/bookings/bk-1/skip');
  assert.equal(okSkip.requests[1].method, 'POST');
  assert.deepEqual(okSkip.requests[1].body, { event_id: 'ev-1' });
  assert.equal(okSkip.getClosed(), 1);

  // 2. Valid join POST sends exact path and body
  const okJoin = makeHub({
    isDeviceLocked: async () => false,
    events: [{ provider: 'zoom', event_id: 'ev-2', title: 'Demo', start: futureStart, end: futureEnd, private: false }]
  });
  await okJoin.h.manageMeetingJoin('join', { meetingId: 'ev-2' });
  assert.equal(okJoin.requests[1].path, '/api/v1/meetings/join');
  assert.equal(okJoin.requests[1].method, 'POST');
  assert.deepEqual(okJoin.requests[1].body, { provider: 'zoom', event_id: 'ev-2' });

  // 3. Malformed explicit end timestamp is rejected (never promoted to 1h unknown duration)
  const badEnd = makeHub({
    isDeviceLocked: async () => false,
    events: [{ provider: 'zoom', event_id: 'ev-bad', title: 'BadEnd', start: futureStart, end: 'not-a-timestamp', private: false }]
  });
  await assert.rejects(() => badEnd.h.manageMeetingJoin('join', { meetingId: 'ev-bad' }), /xy2_meeting_not_found/);
  assert.equal(badEnd.requests.length, 1);

  // 4. Device locking mid-flight before POST aborts mutation
  let lockState = false;
  const lockMid = makeHub({
    isDeviceLocked: async () => lockState,
    onRequest: async (_p, m) => { if (m === 'GET') lockState = true; },
    events: [{ provider: 'zoom', event_id: 'ev-1', title: 'Sync', start: futureStart, end: futureEnd, private: false }]
  });
  await assert.rejects(() => lockMid.h.manageMeetingJoin('join', { meetingId: 'ev-1' }), /xiaoyi_unlock_required/);
  assert.equal(lockMid.requests.filter((r) => r.method === 'POST').length, 0);
  assert.equal(lockMid.getClosed(), 1);

  // 5. Device locking during POST redacts receipt instead of throwing false failure
  let lockOnPost = false;
  const lockAfter = makeHub({
    isDeviceLocked: async () => lockOnPost,
    onRequest: async (_p, m) => { if (m === 'POST') lockOnPost = true; },
    events: [{ provider: 'zoom', event_id: 'ev-1', title: 'PrivateSync', start: futureStart, end: futureEnd, private: false }]
  });
  const afterRes = await lockAfter.h.manageMeetingJoin('join', { meetingId: 'ev-1' });
  assert.equal(afterRes.redacted, true);
  assert.equal(afterRes.title, '');
  assert.equal(afterRes.meetingId, '');

  // 6. Cancellation observed after GET prevents POST
  let cancelled = false;
  const cancelHub = makeHub({
    isDeviceLocked: async () => false,
    onRequest: async (_p, m) => { if (m === 'GET') cancelled = true; },
    events: [{ provider: 'zoom', event_id: 'ev-1', title: 'Sync', start: futureStart, end: futureEnd, private: false }]
  });
  await assert.rejects(
    () => cancelHub.h.manageMeetingJoin('join', { meetingId: 'ev-1' }, undefined, '', undefined, () => cancelled),
    /xiaoyi_cancelled/
  );
  assert.equal(cancelHub.requests.filter((r) => r.method === 'POST').length, 0);

  // 7. Scoped error deep link keeps active profile/manager
  assert.equal(await okJoin.h.scopedErrorDeepLink('recording'), 'persona://open?dest=recording&profile=hub-1&manager=mgr-1');

  // 8. Cancellation during final pre-POST lock await prevents join POST, skip POST, and todo commit
  let lockChecks = 0;
  let cancelOnLock = false;
  const cancelJoin = makeHub({
    isDeviceLocked: async () => { lockChecks++; if (lockChecks === 2) cancelOnLock = true; return false; },
    events: [{ provider: 'zoom', event_id: 'ev-1', title: 'Sync', start: futureStart, end: futureEnd, private: false }]
  });
  await assert.rejects(
    () => cancelJoin.h.manageMeetingJoin('join', { meetingId: 'ev-1' }, undefined, '', undefined, () => cancelOnLock),
    /xiaoyi_cancelled/
  );
  assert.equal(cancelJoin.requests.filter((r) => r.method === 'POST').length, 0);
  assert.equal(cancelJoin.getClosed(), 1);

  let todoChecks = 0;
  let todoCancelled = false;
  let addTodoCalled = false;
  const cancelTodo = makeHub({
    isDeviceLocked: async () => { todoChecks++; if (todoChecks === 2) todoCancelled = true; return false; }
  });
  cancelTodo.h.addTodo = async () => { addTodoCalled = true; return { id: 't1', title: 'x', deepLinkUri: '' }; };
  await assert.rejects(
    () => cancelTodo.h.quickVoiceCapture('Call Alex', 'todo', '', undefined, () => todoCancelled),
    /xiaoyi_cancelled/
  );
  assert.equal(addTodoCalled, false);

  // 9. Redacted private/duplicate/credential-titled meetings STILL send valid provider in join POST while redacting receipts
  const expiredStart = new Date(Date.now() - 7_200_000).toISOString();
  const expiredEnd = new Date(Date.now() - 3_600_000).toISOString();
  const redactedJoinCases = [
    { label: 'explicit private', events: [{ provider: 'zoom', event_id: 'ev-priv', title: 'Board', start: futureStart, end: futureEnd, private: true }], id: 'ev-priv' },
    { label: 'expired private dup', events: [
      { provider: 'zoom', event_id: 'ev-dup', title: 'PublicCopy', start: futureStart, end: futureEnd, private: false },
      { provider: 'zoom', event_id: ' ev-dup ', title: 'PrivateCopy', start: expiredStart, end: expiredEnd, private: true }
    ], id: 'ev-dup' },
    { label: 'credential title', events: [{ provider: 'zoom', event_id: 'ev-cred', title: 'X-API-Key: secretVal', start: futureStart, end: futureEnd, private: false }], id: 'ev-cred' }
  ];
  for (const tc of redactedJoinCases) {
    const hub = makeHub({ isDeviceLocked: async () => false, events: tc.events });
    const res = await hub.h.manageMeetingJoin('join', { meetingId: tc.id });
    assert.deepEqual(hub.requests[1].body, { provider: 'zoom', event_id: tc.id }, tc.label);
    assert.equal(res.redacted, true, tc.label);
    assert.equal(res.meetingId, '', tc.label);
    assert.equal(res.title, '', tc.label);
  }
});

test('Wave 74: 16-intent catalog (QuickVoiceCapture requiresUnlock=true) & 4-locale i18n parity', () => {
  assert.equal(XIAOYI_INTENT_CATALOG.length, 16);
  const byName = new Map(XIAOYI_INTENT_CATALOG.map((d) => [d.intentName, d]));
  assert.equal(byName.get('CheckNextMeeting')?.requiresUnlock, false);
  assert.equal(byName.get('ManageMeetingJoin')?.requiresUnlock, true);
  assert.equal(byName.get('CheckSwarmStatus')?.requiresUnlock, false);
  assert.equal(byName.get('QuickVoiceCapture')?.requiresUnlock, true);

  assert.deepEqual(buildSafeSuggestionSeeds(0, 0).map((s) => s.intentName), ['AskPersona', 'AddPersonaTodo']);
  assert.deepEqual(
    buildSafeSuggestionSeeds(0, 0, 1, 2).map((s) => s.intentName),
    ['CheckNextMeeting', 'CheckSwarmStatus', 'AskPersona', 'AddPersonaTodo']
  );

  const required = [
    'xy2_meeting_joined_receipt',
    'xy2_meeting_skipped_receipt',
    'xy2_meeting_joined_generic',
    'xy2_meeting_skipped_generic',
    'xy2_meeting_not_found',
    'xy2_meeting_ambiguous',
    'xy2_meeting_not_skippable',
    'xy2_meeting_not_joinable',
    'xy2_meeting_invalid_action',
    'xy2_swarm_label',
    'xy2_capture_empty',
    'xy2_capture_todo_receipt',
    'xy2_capture_draft_receipt',
    'xy2_capture_todo_redacted',
    'xy2_capture_draft_redacted'
  ];
  for (const loc of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const p = resolve(MAIN_DIR, `resources/${loc}/element/xiaoyi2_lockscreen.json`);
    assert.ok(existsSync(p));
    const json = JSON.parse(readFileSync(p, 'utf8'));
    const map = new Map(json.string.map((e) => [e.name, e.value]));
    for (const k of required) {
      assert.ok(map.get(k)?.trim(), `${loc} missing ${k}`);
    }
  }
  const ctxSrc = readFileSync(resolve(MAIN_DIR, 'ets/xiaoyi/XiaoYiRuntimeContext.ets'), 'utf8');
  for (const key of ['xy2_meeting_not_found', 'xy2_meeting_ambiguous', 'xy2_meeting_not_skippable', 'xy2_meeting_not_joinable', 'xy2_meeting_invalid_action', 'xy2_capture_empty']) {
    assert.ok(ctxSrc.includes(`case '${key}':`), `XiaoYiRuntimeContext missing fallback for ${key}`);
  }
});
