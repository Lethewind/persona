import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { testFixture } from './support/test-resources.mjs';

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

const stubs = new Map([
  ['w42c:arkts', "export const util = { generateRandomUUID: () => 'uuid-42c', TextDecoder: { create: (_enc, opts) => ({ decodeToString: (bytes) => new TextDecoder('utf-8', opts).decode(bytes) }) } };"],
  ['w42c:transport', "export class HttpFailure extends Error { constructor(status, code, resultUnknown = false, resultPending = false, userMessage = '', requestId = '', todoId = '', todoTitle = '', todoUrl = '', rawBody = '') { super(code); this.status = status; this.code = code; this.resultUnknown = resultUnknown; this.resultPending = resultPending; this.userMessage = userMessage; this.requestId = requestId; this.todoId = todoId; this.todoTitle = todoTitle; this.todoUrl = todoUrl; this.rawBody = rawBody; } } export class EndpointConfig { constructor(baseUrl = '', hubId = 'hub', token = '', pin = '', managerId = '') { Object.assign(this, { baseUrl, hubId, token, pin, managerId }); } } export class HubTransport { constructor(config) { this.config = config; } async request(path, method = 'GET', body = '', op = '') { const fn = globalThis.__w42cRequest; if (typeof fn !== 'function') return '{}'; const out = await fn(path, method, body, op); return typeof out === 'string' ? out : JSON.stringify(out ?? {}); } close() {} }"],
  ['w42c:local', 'export class LocalStore {}'],
  ['w42c:client', 'export class ClientModel {}'],
  ['w42c:native-rec', 'export class NativeRecording { dispose() {} }']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.ArkTS') return { url: 'w42c:arkts', shortCircuit: true };
    if (specifier.startsWith('@kit.')) return { url: 'w42c:empty:' + encodeURIComponent(specifier), shortCircuit: true };
    if (specifier === '../platform/HubTransport' || specifier.endsWith('/platform/HubTransport')) return { url: 'w42c:transport', shortCircuit: true };
    if (specifier === '../platform/LocalStore' || specifier.endsWith('/platform/LocalStore')) return { url: 'w42c:local', shortCircuit: true };
    if (specifier === '../platform/NativeRecording') return { url: 'w42c:native-rec', shortCircuit: true };
    if (specifier === './ClientModel' && context.parentURL?.endsWith('/InboxWorkspace.ets')) return { url: 'w42c:client', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      const parentPath = fileURLToPath(context.parentURL);
      const raw = resolve(dirname(parentPath), specifier);
      for (const cand of [raw, raw + '.ts', raw + '.ets']) {
        if (existsSync(cand) && statSync(cand).isFile()) {
          return { url: pathToFileURL(cand).href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.startsWith('w42c:empty:')) return { format: 'module', source: 'export default {};', shortCircuit: true };
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      let src = readFileSync(new URL(url), 'utf8');
      if (url.endsWith('.ets')) {
        src = src
          .replace(/@ObservedV2\b\s*/g, '')
          .replace(/@Trace\b\s*/g, '')
          .replace(/@Computed\b\s*/g, '');
      }
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readResource(locale, file) {
  return JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8'));
}

const recArtifacts = await import('../entry/src/main/ets/core/RecordingArtifacts.ts');
const timeRule = await import('../entry/src/main/ets/core/TimeRule.ts');
const phoneDate = await import('../entry/src/main/ets/core/PhoneDate.ts');
const botmux = await import('../entry/src/main/ets/core/BotmuxPresentation.ts');
const extPayload = await import('../entry/src/main/ets/core/ExtensionReviewPayload.ts');
const webPublish = await import('../entry/src/main/ets/core/WebPublish.ts');
const agentSharing = await import('../entry/src/main/ets/core/AgentSharing.ts');
const stripSwipe = await import('../entry/src/main/ets/core/AssistantStripSwipe.ts');
const routeState = await import('../entry/src/main/ets/core/ShellRouteState.ts');
const phoneNav = await import('../entry/src/main/ets/models/PhoneNavigation.ets');
const { KnowledgeRecording, formatRecordingStartedLabel, formatRecordingTitleOrTime } = await import('../entry/src/main/ets/models/KnowledgeRecording.ets');
const { KnowledgeWorkspace } = await import('../entry/src/main/ets/models/KnowledgeWorkspace.ets');
const {
  InboxWorkspace,
  INBOX_NOISE_REVIEW_WINDOW_MS,
  INBOX_SOURCE_LABELS_FEATURE,
  inboxSourceLabelFilter,
  inboxDisplaySourceLabel,
  parseInboxSourceOptions,
  collectInboxLabelChoices,
  isFoldedNoiseInReviewWindow,
  inboxRowSourceLabel
} = await import('../entry/src/main/ets/models/InboxWorkspace.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig } = await import('w42c:transport');

const createInboxWorkspace = testFixture(InboxWorkspace, (ws) => ws.close());
const createKnowledgeWorkspace = testFixture(KnowledgeWorkspace, (ws) => ws.hide());

// ============================================================================
// Area 1: Recording minutes failures & trimmed shared materials (#25946 / #25869)
// ============================================================================

test('Wave42C Area 1: RecordingArtifacts parses typed minutes_fail_reason, earlier-minutes failure prefix, and materials_truncated', () => {
  const enStrings = Object.fromEntries(readResource('base', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));
  const zhStrings = Object.fromEntries(readResource('zh_CN', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));
  const jaStrings = Object.fromEntries(readResource('ja_JP', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));

  const cases = [
    ['truncated', 'exceeded its length limit'],
    ['timeout', 'took too long repeatedly'],
    ['refused', 'declined the request'],
    ['unusable', 'couldn’t be used'],
    ['future_new_reason', 'Try regenerating them.'],
    [undefined, 'Try regenerating them.']
  ];

  for (const [reason, expectedSnippet] of cases) {
    const msg = recArtifacts.resolveMinutesFailureMessage(reason, false, (k) => enStrings[k] ?? k);
    assert.ok(msg.includes(expectedSnippet), `Expected '${expectedSnippet}' in '${msg}'`);
    assert.ok(!msg.startsWith('These are the earlier minutes.'));

    const rewriteMsg = recArtifacts.resolveMinutesFailureMessage(reason, true, (k) => enStrings[k] ?? k);
    assert.equal(rewriteMsg, `These are the earlier minutes. ${msg}`);

    const zhRewrite = recArtifacts.resolveMinutesFailureMessage(reason, true, (k) => zhStrings[k] ?? k);
    assert.ok(zhRewrite.startsWith('当前显示的是上一次生成的纪要。'));

    const jaRewrite = recArtifacts.resolveMinutesFailureMessage(reason, true, (k) => jaStrings[k] ?? k);
    assert.ok(jaRewrite.startsWith('表示しているのは前回の議事録です。'));
  }

  // Unknown fail reason does not break metadata decoding, and zero-value started_at is dropped.
  const metaWithFutureReason = recArtifacts.parseKBRecordingMeta({
    kind: 'recordings',
    meta: {
      kind: 'meeting',
      device: 'lark',
      started_at: '2026-12-08T10:00:00Z',
      duration_sec: 1200,
      minutes_state: 'failed',
      minutes_fail_reason: 'future_unseen_code'
    }
  });
  assert.equal(metaWithFutureReason?.deviceLabelKey, 'supervision_device_lark');
  assert.equal(metaWithFutureReason?.minutesState, 'failed');
  assert.equal(metaWithFutureReason?.minutesFailReason, 'unknown');
  assert.equal(metaWithFutureReason?.startedAt, '2026-12-08T10:00:00Z');

  const metaWithZeroDate = recArtifacts.parseKBRecordingMeta({
    kind: 'recordings',
    meta: {
      kind: 'note',
      started_at: '2001-01-01T00:00:00Z',
      minutes_state: 'failed',
      minutes_fail_reason: 'timeout'
    }
  });
  assert.equal(metaWithZeroDate?.startedAt, undefined);
  assert.equal(metaWithZeroDate?.minutesFailReason, 'timeout');

  // materials_truncated flag on parsed minutes
  const truncatedMinutes = recArtifacts.parseRecordingMinutesCitations({
    markdown: '# Minutes',
    materials_truncated: true
  });
  assert.equal(truncatedMinutes.materialsTruncated, true);
  assert.equal(recArtifacts.parseRecordingMinutesCitations({ markdown: '# Minutes' }).materialsTruncated, false);

  // KnowledgeWorkspace exposes failure reason & materials_truncated cleanly
  const ws = createKnowledgeWorkspace();
  ws.detail = {
    meta: { minutes_state: 'failed', minutes_fail_reason: 'refused' },
    minutes: { markdown: 'Earlier', materials_truncated: true }
  };
  assert.equal(ws.minutesState(), 'failed');
  assert.equal(ws.minutesFailReason(), 'refused');
  assert.equal(ws.minutesMaterialsTruncated(), true);

  // KnowledgeRecording fallback title drops zero-value dates cleanly
  assert.equal(formatRecordingStartedLabel('0001-01-01T00:00:00Z'), '');
  assert.equal(formatRecordingStartedLabel('2001-01-01T00:00:00Z'), '');
  assert.equal(formatRecordingTitleOrTime('', '2001-01-01T00:00:00Z', 'Recordings'), 'Recordings');
  assert.equal(formatRecordingTitleOrTime('Sprint Sync', '2001-01-01T00:00:00Z', 'Recordings'), 'Sprint Sync');

  // UI wiring assertions in KnowledgeWorkspacePage.ets & KnowledgeRecordingView.ets
  const kwpSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.match(kwpSrc, /resolveMinutesFailureMessage/);
  assert.match(kwpSrc, /id\('knowledge\.minutes\.failed'\)/);
  assert.match(kwpSrc, /id\('knowledge\.minutes\.materials_truncated'\)/);
  assert.match(kwpSrc, /recording_minutes_regenerate/);
  assert.match(kwpSrc, /if \(!this\.isRecordingTrimmed\(detail\.value\)\)/);
  assert.match(kwpSrc, /if \(this\.hasAnyMinutesContent\(detail\.value\)\)/);
  assert.match(kwpSrc, /minutesMaterialsTrimmedNote\(this\.minutesParsed\(detail\.value\)\.materialsTruncated\)/);
  assert.match(kwpSrc, /minutesState\(\) !== 'pending'/);
  assert.match(kwpSrc, /localDate\([\s\S]*isMeaningfulTime/);
  const krvSrc = readEts('components/KnowledgeRecordingView.ets');
  assert.match(krvSrc, /formatRecordingTitleOrTime/);
});

// ============================================================================
// Area 2: Design System 5.8 Time Rule & zero-value date drop (#25807/#25800/#25798/#25845)
// ============================================================================

test('Wave42C Area 2: TimeRule & PhoneDate enforce 2020 meaningful-time floor and 5.8 exceptions across clients', () => {
  const nowMs = Date.parse('2026-12-08T12:00:00Z');
  const badDates = [
    '0001-01-01T00:00:00Z',
    '1970-01-01T00:00:00Z',
    '2001-01-01T00:00:00Z',
    '2019-12-31T23:59:59Z',
    '2099-01-01T00:00:00Z',
    0,
    -1000,
    ''
  ];

  for (const bad of badDates) {
    assert.equal(timeRule.isMeaningfulTime(bad, nowMs), false, `Expected non-meaningful for ${String(bad)}`);
    assert.equal(timeRule.formatWhen(bad, nowMs, 'en', 'UTC'), '');
    assert.equal(timeRule.formatWhenExact(bad, 'en', 'UTC', nowMs), '');
    assert.equal(timeRule.formatClockTimeIfMeaningful(bad, nowMs), '');
    assert.equal(extPayload.formatCodeCommentTime(typeof bad === 'string' ? bad : '', nowMs, 'en', 'UTC'), '');
    assert.equal(botmux.formatBotmuxTimestamp(bad, nowMs, 'en', 'UTC'), '');
  }

  // Slight clock skew ahead (< 24h) is meaningful and reads "Just now"
  assert.equal(timeRule.isMeaningfulTime('2026-12-08T12:00:30Z', nowMs), true);
  assert.equal(timeRule.formatWhen('2026-12-08T12:00:30Z', nowMs, 'en', 'UTC'), 'Just now');

  // Three clock-time exceptions documented explicitly (#25807)
  assert.deepEqual(Array.from(timeRule.CLOCK_TIME_EXCEPTION_KINDS), [
    'chat_separator',
    'approval_event_time',
    'inbox_processing_chain'
  ]);
  assert.match(timeRule.formatClockTimeIfMeaningful('2026-12-08T09:05:00Z', nowMs), /^\d{2}:\d{2}$/);

  // PhoneDate drops 2001-01-01 Apple reference zero and exposes 5.8 Time Rule phoneWhenText
  assert.equal(phoneDate.relativeActivityDate(Date.parse('2001-01-01T00:00:00Z'), nowMs, 'zh-CN', '刚刚', '{n} 分钟前', '昨天'), '');
  assert.equal(phoneDate.phoneDueDate(Date.parse('2001-01-01T00:00:00Z'), nowMs, 'en-US', true), '');
  assert.equal(phoneDate.phoneTodoPlanDate(Date.parse('2001-01-01T00:00:00Z'), nowMs, 'zh-CN', true), '');
  assert.equal(phoneDate.phoneWhenText('2026-11-05T10:00:00Z', nowMs, 'zh-Hans', 'Asia/Shanghai'), '11月5日');
  assert.equal(phoneDate.phoneWhenText('2026-12-08T09:00:00Z', nowMs, 'zh-Hans', 'UTC'), '3 小时前');

  // Extension code-review comment time (#25798) including Go nanosecond precision & non-date pass-through
  assert.equal(extPayload.formatCodeCommentTime('2026-11-05T14:20:00.123456789Z', nowMs, 'zh-Hans', 'UTC'), '11月5日');
  assert.equal(extPayload.formatCodeCommentTime('2026-12-08T11:45:00.5Z', nowMs, 'en', 'UTC'), '15 minutes ago');
  assert.equal(extPayload.formatCodeCommentTime('just edited', nowMs, 'en', 'UTC'), 'just edited');

  // Botmux extraction drops zero-dates and formats real epoch seconds/ISO
  const workReplies = botmux.extractBotmuxRepliesFromWork({
    inspectionSteps: [
      {
        kind: 'tool',
        id: 'step-zero',
        use: { ts: '2001-01-01T00:00:00Z', botmux: { kind: 'reply', text: 'old' } },
        result: { outcome: {} }
      },
      {
        kind: 'tool',
        id: 'step-real',
        use: { ts: '2026-12-08T11:30:00Z', botmux: { kind: 'reply', text: 'ok' } },
        result: { outcome: {} }
      }
    ]
  });
  assert.equal(workReplies.length, 2);
  assert.equal(workReplies[0].at, 0);
  assert.equal(workReplies[1].at, Date.parse('2026-12-08T11:30:00Z'));
  assert.equal(botmux.formatBotmuxTimestamp(Math.floor((nowMs - 3600_000) / 1000), nowMs, 'en', 'UTC'), '1 hour ago');

  // WebPublish drops 2001-01-01 / 0001-01-01 while preserving real future expires_at
  const futureExpiry = new Date(Date.now() + 14 * 86_400_000).toISOString();
  const wpArt = webPublish.parseWebPublishArtifact({
    artifact_id: 'art-z',
    created_at: '2001-01-01T00:00:00Z',
    updated_at: '0001-01-01T00:00:00Z',
    expires_at: futureExpiry
  });
  assert.equal(wpArt.createdAt, '');
  assert.equal(wpArt.updatedAt, '');
  assert.equal(wpArt.expiresAt, futureExpiry);
  assert.equal(webPublish.parseWebPublishArtifact({ artifact_id: 'a2', expires_at: '2001-01-01T00:00:00Z' }).expiresAt, '');

  // UI integration checks: Inbox rowTime uses TimeRule formatWhen (not HH:MM), Done subheading allows cross-year, ExtensionView & owned callers use 5.8 Time Rule
  const inboxPageSrc = readEts('components/InboxWorkspacePage.ets');
  assert.match(inboxPageSrc, /rowTime\([\s\S]*formatWhen\(/);
  assert.match(inboxPageSrc, /chainStepTime\([\s\S]*formatClockTimeIfMeaningful/);
  assert.match(inboxPageSrc, /formatWhenDate\([^\n]+undefined,\s*this\.inboxLocale\(\)\)/);
  const extViewSrc = readEts('components/ExtensionView.ets');
  assert.match(extViewSrc, /formatCodeCommentTime\(Wire\.text\(comment,\s*'at'\)/);
  const kwpTimeSrc = readEts('components/KnowledgeWorkspacePage.ets');
  assert.doesNotMatch(kwpTimeSrc, /relativeActivityDate/);
  assert.match(kwpTimeSrc, /phoneWhenText\(/);
  const indexTimeSrc = readEts('pages/Index.ets');
  assert.doesNotMatch(indexTimeSrc, /relativeActivityDate/);
  assert.match(indexTimeSrc, /phoneWhenText\(/);
  const branchSrc = readEts('components/BranchHistoryViews.ets');
  assert.match(branchSrc, /formatBranchTimestamp\(entry\.created_at\)/);
  assert.match(branchSrc, /formatBranchTimestamp\(tail\.created_at\)/);
  const botmuxViewSrc = readEts('components/BotmuxMessagesView.ets');
  assert.match(botmuxViewSrc, /formatBotmuxTimestamp/);
});

// ============================================================================
// Area 3: Inbox source_label filtering & 24h folded noise review window (#26001 / #25965)
// ============================================================================

test('Wave42C Area 3: InboxWorkspace supports custom source_label filtering, /api/v1/inbox/sources, and 24h noise window', async () => {
  assert.equal(inboxSourceLabelFilter('label:weekly_digest'), 'weekly_digest');
  assert.equal(inboxSourceLabelFilter('mail'), '');
  assert.equal(inboxDisplaySourceLabel({ source_label: 'weekly_digest', source_label_name: 'Weekly Digest' }), 'Weekly Digest');
  assert.equal(inboxDisplaySourceLabel({ source_label: 'weekly_digest' }), 'weekly_digest');
  assert.equal(inboxDisplaySourceLabel({ source: 'mail' }), '');

  // Legacy mail row source label stays untouched when source_label is absent
  assert.equal(inboxRowSourceLabel({ source: 'mail', account_name: 'a@example.com', mail: { mailbox: 'Sent' } }, 'Mail'), 'Mail · a@example.com · Sent');

  const requestedPaths = [];
  const memoryStore = new Map();
  const repo = new HubRepository(new EndpointConfig('https://hub.example', 'h1', 'tok', '', 'mgr-1'), {
    async get(key) { return memoryStore.get(key) || ''; },
    async put(key, value) { memoryStore.set(key, value); },
    async remove(key) { memoryStore.delete(key); }
  });
  globalThis.__w42cRequest = async (path) => {
    requestedPaths.push(path);
    if (path.startsWith('/api/v1/inbox/sources')) {
      return {
        source_options: [
          { source: 'assistant', source_label: 'weekly_digest', name: 'Weekly Digest' },
          { source: 'assistant', source_label: 'standup_only', name: 'Standup Notes' }
        ]
      };
    }
    if (path.startsWith('/api/v1/inbox/done')) {
      return { items: [], next: {} };
    }
    if (path.startsWith('/api/v1/inbox?')) {
      return {
        items: [
          { id: 'i1', source: 'assistant', source_label: 'weekly_digest', source_label_name: 'Weekly Digest', title: 'Digest #1', tier: 'action', updated_at: '2026-12-08T10:00:00Z' },
          { id: 'i2', source: 'mail', account: 'm1', account_name: 'm1@example.com', title: 'Mail #1', tier: 'action', updated_at: '2026-12-08T10:00:00Z' }
        ]
      };
    }
    return {};
  };

  try {
    const ws = createInboxWorkspace();
    const fakeClient = {
      connected: true,
      demo: false,
      profile: { id: 'h1', manager: 'mgr-1' },
      features: [INBOX_SOURCE_LABELS_FEATURE],
      scope: () => 'h1:mgr-1',
      connectionGeneration: () => 1,
      owns: () => true,
      repo: () => repo,
      mailModuleAllowed: () => true
    };

    await ws.open(fakeClient);
    assert.ok(requestedPaths.some((p) => p.startsWith('/api/v1/inbox/sources')), 'Expected /api/v1/inbox/sources fetch when feature flag is enabled');
    assert.deepEqual(ws.labelFilterOptions, ['label:weekly_digest', 'label:standup_only']);
    assert.ok(ws.sourceOptions.includes('label:weekly_digest'));
    assert.equal(ws.labelDisplayName('weekly_digest'), 'Weekly Digest');
    assert.equal(ws.sourceName('label:standup_only'), 'Standup Notes');

    ws.setSourceFilter('label:weekly_digest');
    assert.deepEqual(ws.filteredItems.map((r) => r.id), ['i1']);
    assert.deepEqual(ws.clearableTargetsForTier('action').map((t) => t.id), ['i1']);

    await ws.loadOlderDone();
    const doneReq = requestedPaths.find((p) => p.startsWith('/api/v1/inbox/done?'));
    assert.ok(doneReq && doneReq.includes('source_label=weekly_digest'), `Expected source_label query on done fetch, got ${doneReq}`);

    // Switching sourceFilter resets Done cursor state cleanly
    ws.doneItems = [ResourceRow.from({ id: 'd-old', done_at: '2026-12-08T01:00:00Z' }, 'inbox')];
    ws.historyEnded = true;
    ws.setSourceFilter('mail');
    assert.equal(ws.historyEnded, false);
    assert.equal(ws.doneItems.length, 0);

    // 24h folded noise review window inside listView projection (#25965 / #26002)
    ws.setSourceFilter('all');
    ws.statusFilter = 'noise';
    const projNow = new Date('2026-12-08T12:00:00Z');
    ws.items = [
      ResourceRow.from({ id: 'noise-recent', source: 'mail', title: 'Recent', tier: 'noise', updated_at: new Date(projNow.getTime() - 20 * 3600_000).toISOString() }, 'inbox'),
      ResourceRow.from({ id: 'noise-stale', source: 'mail', title: 'Stale', tier: 'noise', updated_at: new Date(projNow.getTime() - 30 * 3600_000).toISOString() }, 'inbox'),
      ResourceRow.from({ id: 'noise-suggest', source: 'mail', title: 'Suggested', tier: 'noise', updated_at: new Date(projNow.getTime() - 30 * 3600_000).toISOString(), suggestion: { kind: 'todo' } }, 'inbox')
    ];
    assert.deepEqual(
      ws.listView('', () => '', false, projNow).sections.flatMap((s) => s.rows.map((r) => r.id)),
      ['noise-recent', 'noise-suggest']
    );
  } finally {
    delete globalThis.__w42cRequest;
  }

  // Helper exports & collectInboxLabelChoices precedence
  const parsedOpts = parseInboxSourceOptions({ source_options: [{ source: 'assistant', source_label: 'alerts', name: 'Alerts' }] });
  const labelsMap = collectInboxLabelChoices([ResourceRow.from({ id: 'x', source_label: 'alerts', source_label_name: 'Old Name' }, 'inbox')], parsedOpts);
  assert.equal(labelsMap.get('alerts'), 'Alerts');

  // 24h folded noise review window (#25965)
  assert.equal(INBOX_NOISE_REVIEW_WINDOW_MS, 24 * 60 * 60 * 1000);
  const baseNow = Date.parse('2026-12-08T12:00:00Z');
  assert.equal(isFoldedNoiseInReviewWindow(new Date(baseNow - 20 * 3600_000).toISOString(), baseNow), true);
  assert.equal(isFoldedNoiseInReviewWindow(new Date(baseNow - 24 * 3600_000).toISOString(), baseNow), true);
  assert.equal(isFoldedNoiseInReviewWindow(new Date(baseNow - 24 * 3600_000 - 1).toISOString(), baseNow), false);
  assert.equal(isFoldedNoiseInReviewWindow('2001-01-01T00:00:00Z', baseNow), false);

  const inboxPageSrc = readEts('components/InboxWorkspacePage.ets');
  assert.match(inboxPageSrc, /inboxDisplaySourceLabel/);
  assert.match(inboxPageSrc, /this\.workspace\.labelFilterOptions/);
  assert.match(inboxPageSrc, /applySourceFilter\(/);
  assert.match(inboxPageSrc, /clearableTargetsForTier\(tier\)/);
});

// ============================================================================
// Area 4: Agent sharing link preservation, specific refusals & fresh preview (#25713 / #25753)
// ============================================================================

test('Wave42C Area 4: AgentSharing enforces exact refusal status checks, fresh preview gate, and share_link_unrecoverable preservation', () => {
  const enShare = Object.fromEntries(readResource('base', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));
  const zhShare = Object.fromEntries(readResource('zh_CN', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));
  const jaShare = Object.fromEntries(readResource('ja_JP', 'wave42c_recording_time_sharing.json').string.map((x) => [x.name, x.value]));

  const refusalCases = [
    ['source_unsupported', 409, 'share_refusal_source_unsupported', "This kind of conversation can't be shared."],
    ['source_incomplete', 409, 'share_refusal_source_unsupported', "This kind of conversation can't be shared."],
    ['source_limit', 409, 'share_refusal_source_limit', 'This conversation exceeds secure sharing limits.'],
    ['node_outdated', 409, 'share_refusal_node_outdated', 'Persona on this computer needs an update.'],
    ['machine_offline', 503, 'share_refusal_machine_offline', 'This computer is currently unavailable.'],
    ['mesh_machine_unsupported', 409, 'share_refusal_mesh_machine_unsupported', "Sharing isn't available yet for computers connected through another hub."],
    ['manager_unsupported', 409, 'share_refusal_manager_unsupported', "This assistant doesn't support sharing yet."]
  ];

  for (const [code, status, bodyKey, expectedEn] of refusalCases) {
    assert.equal(agentSharing.isPreCommitShareRefusal({ code, status }, false), true, `${code}@${status}`);
    assert.equal(agentSharing.isPreCommitShareRefusal({ code, status: 502 }, false), false, `mismatched status for ${code}`);
    const guidance = agentSharing.resolveShareGuidance(code, false, false);
    assert.equal(guidance.bodyKey, bodyKey);
    assert.equal(enShare[guidance.bodyKey], expectedEn);
    assert.ok(zhShare[guidance.bodyKey].length > 0 && jaShare[guidance.bodyKey].length > 0);
  }

  // share_link_unrecoverable preserves existing shares list & copyable prompt matches #25713
  const unrecoverableGuidance = agentSharing.resolveShareGuidance('share_link_unrecoverable', false, true);
  assert.equal(unrecoverableGuidance.bodyKey, 'share_link_unrecoverable_notice');
  assert.equal(enShare.share_link_unrecoverable_notice, "Couldn't retrieve a copy of this link. Your previously shared links were kept.");
  assert.equal(zhShare.share_link_unrecoverable_notice, '无法取回这个链接。此前分享的链接已保留。');
  assert.equal(jaShare.share_link_unrecoverable_notice, 'このリンクを取得できませんでした。共有済みのリンクは保持されています。');
  assert.equal(enShare.share_copyable_link_prompt, 'Get a copyable link while keeping any link you already shared.');
  assert.equal(zhShare.share_copyable_link_prompt, '获取可复制链接，同时保留此前分享的链接。');
  assert.equal(jaShare.share_copyable_link_prompt, '共有済みのリンクを残したまま、コピー用リンクを取得できます。');
  assert.equal(agentSharing.isListPreservingShareError('share_link_unrecoverable'), true);

  // Fresh preview requirement after a pre-commit refusal
  assert.equal(
    agentSharing.canSubmitShareCreate({
      busy: false,
      canShare: true,
      preview: undefined,
      freshPreviewRequired: true,
      hasValidSelection: true,
      needsHttpAck: false,
      httpRiskAck: false
    }),
    false
  );
  assert.equal(
    agentSharing.canSubmitShareCreate({
      busy: false,
      canShare: true,
      preview: { preview_id: 'pv-fresh', policy_version: 2, can_create: true, total_messages: 4, selected_count: 4, requires_insecure_transport_ack: false, transport_warning: '', omissions: [], omission_counts: {}, messages: [], next_cursor: null },
      freshPreviewRequired: true,
      hasValidSelection: true,
      needsHttpAck: false,
      httpRiskAck: false
    }),
    true
  );

  assert.equal(agentSharing.isPreCommitShareRefusal({ code: 'preview_required', status: 409 }, false), true);
  assert.equal(agentSharing.isPreviewRecoverableShareCode('preview_required'), true);
  const prevReqGuidance = agentSharing.resolveShareGuidance('preview_required', false, false);
  assert.equal(prevReqGuidance.kind, 'preview_required');
  assert.equal(prevReqGuidance.blocking, false);

  // Sheet wiring keeps list visible on share_link_unrecoverable, resets errorCode on New link, invalidates on mutations, handles preview_required & edit refusals
  const sheetSrc = readEts('components/AgentSharingSheet.ets');
  assert.match(sheetSrc, /isPreCommitShareRefusal\(/);
  assert.match(sheetSrc, /isPreviewRecoverableShareCode\(/);
  assert.match(sheetSrc, /this\.freshPreviewRequired = true/);
  assert.match(sheetSrc, /invalidateSanitizedPreview\(\)/);
  assert.match(sheetSrc, /resetFormForCreate\(\): void \{\s*this\.errorCode = ''/);
  assert.match(sheetSrc, /canSaveEditedNow\(\)[\s\S]*this\.freshPreviewRequired && !this\.preview/);
  assert.match(sheetSrc, /saveEditedShare\([\s\S]*isPreCommitShareRefusal/);
  assert.match(sheetSrc, /canSubmitShareCreate\(/);
  assert.match(sheetSrc, /isListPreservingShareError\(this\.errorCode\)/);
  assert.match(sheetSrc, /this\.shares\.length > 0 \|\| isListPreservingShareError/);
  assert.match(sheetSrc, /tr\('share_copyable_link_prompt'\)/);
});

// ============================================================================
// Area 5: Phone Assistant->More swipe (#25823) & bottom bar room retention (#25900)
// ============================================================================

test('Wave42C Area 5: AssistantStripSwipe, ShellRouteState, PhoneNavigation & Index handle More swipe and bottom bar push room', () => {
  // #26012: stripMoreSlot, ordering (Assistant · Agents · [Messages ·] More), settling & layout change persistence
  assert.equal(stripSwipe.stripMoreSlot('tabs', 2), 2);
  assert.equal(stripSwipe.stripMoreSlot('tabs', 3), 3);
  assert.equal(stripSwipe.stripMoreSlot('separate', 2), null);
  assert.equal(stripSwipe.stripMoreSlot('merged', 2), null);

  let s = stripSwipe.createAssistantStripState({ layout: 'tabs', placeCount: 2, page: 0 });
  assert.equal(stripSwipe.stripSlotCount(s), 3);
  assert.equal(stripSwipe.stripSlotForPlace('tabs', 2, 0), 0); // Assistant at slot 0
  assert.equal(stripSwipe.stripSlotForPlace('tabs', 2, 1), 1); // Agents at slot 1
  assert.equal(s.position, 0);

  // Swipe left onto slot 2 (More): sets moreShown=true without changing underlying page
  s = stripSwipe.stripSettleSlot(s, 2);
  assert.equal(s.moreShown, true);
  assert.equal(s.page, 0);
  assert.equal(stripSwipe.stripRestingSlot(s), 2);

  // Adding a pinned Messages tab updates placeCount 2 -> 3 while keeping More in front at slot 3
  s = stripSwipe.stripWithLayoutAndPlaces(s, 'tabs', 3);
  assert.equal(s.moreShown, true);
  assert.equal(stripSwipe.stripRestingSlot(s), 3);
  assert.equal(s.position, 3);

  // Choosing Assistant (place 0) clears More before sliding back to slot 0
  s = stripSwipe.stripSelectPlace(s, 0);
  assert.equal(s.moreShown, false);
  assert.equal(s.page, 0);
  assert.equal(s.position, 0);

  // Mid-drag overlay exposes both Agents/strip and More without blocking pages
  const midDrag = { ...s, moving: true, position: 2.4 };
  assert.equal(stripSwipe.isStripMoreInteractive(midDrag), false);
  assert.equal(stripSwipe.doesStripMoreCoverPages(midDrag), false);
  assert.ok(Math.abs((stripSwipe.stripMoreOffsetVp(midDrag, 400) ?? 0) - 240) < 0.01);

  // PhoneNavigation intent: Assistant <-> Agents <-> More alignment in tabs (#26012) + Harmony merged/separate More overlay without toggling left drawer
  assert.equal(phoneNav.phonePanIntent(0, true, false, 200, 200, 390, 840, -18, 0, { navigationMode: 'tabs', moreShown: false }), 'agents');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 200, 200, 390, 840, 18, 0, { navigationMode: 'tabs', moreShown: false }), '');
  assert.equal(phoneNav.phonePanIntent(1, true, false, 200, 200, 390, 840, 18, 0, { navigationMode: 'tabs', moreShown: false }), 'persona');
  assert.equal(phoneNav.phonePanIntent(1, true, false, 280, 200, 390, 840, -18, 0, { navigationMode: 'tabs', moreShown: false }), 'more');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 280, 200, 390, 840, 18, 0, { navigationMode: 'tabs', moreShown: true }), 'leave_more');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 280, 200, 390, 840, -18, 0, { navigationMode: 'tabs', moreShown: true }), '');
  // Harmony live merged (passes -1 from Index.ets) & separate More swipe + legacy 9-arg untouched
  assert.equal(phoneNav.phonePanIntent(-1, true, false, 280, 200, 390, 840, -18, 0, { navigationMode: 'merged', moreShown: false, moreEnabled: true }), 'more');
  assert.equal(phoneNav.phonePanIntent(-1, true, false, 280, 200, 390, 840, 18, 0, { navigationMode: 'merged', moreShown: true, moreEnabled: true }), 'leave_more');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 280, 200, 390, 840, -18, 0, { navigationMode: 'merged', moreShown: false, moreEnabled: true }), 'more');
  assert.equal(phoneNav.phonePanIntent(1, true, false, 280, 200, 390, 840, -18, 0, { navigationMode: 'separate', moreShown: false, moreEnabled: true }), 'more');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 280, 200, 390, 840, 18, 0, { navigationMode: 'merged', moreShown: true, moreEnabled: true }), 'leave_more');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 280, 200, 390, 840, -18, 0), 'agents');

  // Overlay slide math & judgePhonePan child horizontal yield helpers
  assert.equal(stripSwipe.computeMoreOverlayFraction('more', false, -195, 390), 0.5);
  assert.equal(stripSwipe.computeMoreOverlayTranslateX(0, 390), 390);
  assert.equal(stripSwipe.computeMoreOverlayTranslateX(1, 390), 0);
  assert.equal(stripSwipe.shouldYieldPhonePanToChild(true, 'recording.slider', false, true, true, -24, 150), true);
  assert.equal(stripSwipe.shouldYieldPhonePanToChild(true, 'recording.slider', false, true, true, 24, 12), false);

  // #25900: Bottom bar room reserved ONLY when bottom bar is actually rendered (0 on merged/separate or unrendered tabs)
  assert.equal(routeState.shouldKeepPhoneBarRoom('tabs', 0, true), true);
  assert.equal(routeState.computePhoneBottomBarRoomVp('tabs', 0, true), 52);
  assert.equal(routeState.computePhoneBottomBarRoomVp('tabs', 0, false), 0);
  assert.equal(routeState.computePhoneBottomBarRoomVp('tabs', 320, true), 0);
  assert.equal(routeState.computePhoneBottomBarRoomVp('separate', 0, false), 0);
  assert.equal(routeState.computePhoneBottomBarRoomVp('merged', 0, true), 0);
  assert.equal(routeState.isPhoneBottomBarVisible('tabs', 0, false, false, false, true), false);
  assert.equal(routeState.isPhoneBottomBarVisible('tabs', 0, true, false, true, true), false);
  assert.equal(routeState.isPhoneBottomBarVisible('tabs', 0, true, false, false, true), true);
  assert.equal(routeState.isPhoneBottomBarVisible('tabs', 0, true, false, false, false), false);
  assert.equal(routeState.computeToastBottomOffsetVp(0, 28), 102);
  assert.equal(routeState.computeToastBottomOffsetVp(0, 28, 52), 154);

  // Index.ets line budget strictly < 7450 + wiring checks
  const indexSrc = readEts('pages/Index.ets');
  const indexLines = indexSrc.split('\n').length;
  assert.ok(indexLines < 7450, `Index.ets must remain < 7450 lines, got ${indexLines}`);
  assert.match(indexSrc, /computePhoneBottomBarRoomVp/);
  assert.match(indexSrc, /\.padding\(\{\s*bottom:\s*this\.phoneBottomBarRoom\(\)\s*\}\)/);
  const phone = readEts('models/ShellPhoneNavigation.ets');
  assert.match(phone, /navigationMode:\s*this\.host\.look\.phoneNavigation/);
  assert.match(indexSrc, /PhoneMoreOverlay/);
  assert.match(indexSrc, /this\.phone\.judgePhonePan\(event, current, peers\)/);
  assert.match(phone, /shouldYieldPhonePanToChild\(/);
});

// ============================================================================
// 4-locale parity, global unique resource keys, and ArkTS hygiene
// ============================================================================

test('Wave42C Hygiene: 4-locale wave42c_recording_time_sharing.json parity, zero duplicate keys, zero hex/JSON.stringify ForEach', () => {
  const byLoc = LOCALES.map((loc) => [loc, readResource(loc, 'wave42c_recording_time_sharing.json').string]);
  const baseKeys = byLoc[0][1].map((item) => item.name);
  assert.ok(baseKeys.length >= 25);
  for (const [loc, list] of byLoc) {
    assert.deepEqual(list.map((i) => i.name), baseKeys, `Key mismatch in ${loc}`);
    for (const entry of list) {
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0, `Empty translation ${entry.name} in ${loc}`);
    }
  }

  // Zero duplicate key names across all element/*.json files
  const allNames = new Set();
  for (const file of readdirSync(resolve(resRoot, 'base', 'element')).filter((f) => f.endsWith('.json'))) {
    const doc = readResource('base', file);
    for (const item of doc.string || []) {
      assert.equal(allNames.has(item.name), false, `Duplicate string key '${item.name}' found in ${file}`);
      allNames.add(item.name);
    }
  }

  // Zero hex color literals and zero JSON.stringify inside ForEach keys across modified/new ArkTS/TS files
  const ownedFiles = [
    'core/RecordingArtifacts.ts',
    'core/TimeRule.ts',
    'core/PhoneDate.ts',
    'core/InboxActions.ts',
    'core/BotmuxPresentation.ts',
    'core/ExtensionReviewPayload.ts',
    'core/AgentSharing.ts',
    'core/WebPublish.ts',
    'core/ShellRouteState.ts',
    'core/AssistantStripSwipe.ts',
    'models/KnowledgeRecording.ets',
    'models/KnowledgeWorkspace.ets',
    'models/InboxWorkspace.ets',
    'models/PhoneNavigation.ets',
    'components/KnowledgeRecordingView.ets',
    'components/KnowledgeWorkspacePage.ets',
    'components/InboxWorkspacePage.ets',
    'components/BotmuxMessagesView.ets',
    'components/BranchHistoryViews.ets',
    'components/ExtensionView.ets',
    'components/AgentSharingSheet.ets',
    'components/PhoneMoreOverlay.ets',
    'pages/Index.ets'
  ];
  for (const rel of ownedFiles) {
    const src = readEts(rel);
    const lines = src.split('\n');
    for (let i = 0; i < lines.length; i++) {
      assert.equal(/['"]#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})['"]/.test(lines[i]), false, `Hex literal forbidden in ${rel}:${i + 1}`);
      if (lines[i].includes('ForEach') && lines[i].includes('JSON.stringify')) {
        assert.fail(`JSON.stringify inside ForEach key forbidden in ${rel}:${i + 1}`);
      }
    }
  }
});
