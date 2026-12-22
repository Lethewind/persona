import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const rootDir = new URL('../../', testDir);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);

const MOCK_STRINGS = new Map([
  ['history_filter_label', 'Show'],
  ['history_kind_all', 'All'],
  ['history_kind_notifications', 'Notifications'],
  ['history_kind_decisions', 'Decisions'],
  ['history_kind_cards', 'Cards'],
  ['history_kind_scheduled', 'Scheduled Tasks'],
  ['history_day_today', 'Today'],
  ['history_perm_todo_complete', 'Mark a to-do done'],
  ['history_perm_todo_create', 'Add a to-do for you'],
  ['history_perm_todo_update', 'Change one of your to-dos'],
  ['history_perm_mail_send', 'Send an email for you'],
  ['history_perm_message_send', 'Send a message for you'],
  ['history_perm_reminder_set', 'Set a reminder for you'],
  ['history_perm_routine_set', 'Set up a scheduled task'],
  ['history_perm_knowledge_write', 'Write to your knowledge base'],
  ['history_perm_calendar_event_add', 'Add an event to your calendar'],
  ['history_perm_run_fallback', 'Allow the Agent to run {what}'],
  ['history_outcome_allowed', 'Allowed'],
  ['history_outcome_declined', 'Declined'],
  ['history_outcome_resolved', 'Resolved'],
  ['history_outcome_expired', 'Expired'],
  ['history_outcome_cancelled', 'Cancelled'],
  ['history_outcome_dismissed', 'Dismissed'],
  ['history_outcome_accepted', 'Accepted'],
  ['history_outcome_done', 'Done'],
  ['history_outcome_rework', 'Sent for rework'],
  ['history_outcome_ongoing', 'In progress'],
  ['history_answered_on_device', 'On {device}'],
  ['history_answered_on_unnamed_device', 'On one of your devices'],
  ['history_answered_by_extension', 'By the extension {extension}'],
  ['history_answered_in_channel', 'In {channel}'],
  ['history_answered_without_device', 'No device recorded'],
  ['history_channel_lark', 'Lark'],
  ['history_answer_pair', '{question}: {answer}'],
  ['history_run_all_done', 'All {count} runs done'],
  ['history_untitled_plan', 'Plan review'],
  ['history_untitled_form', 'Form request'],
  ['history_untitled_link', 'Link request'],
  ['history_untitled_interaction', 'Answered request'],
  ['history_untitled_routine', 'Scheduled task'],
  ['history_untitled_notification', 'Notification'],
  ['history_details_main_chat', 'Main Chat']
]);

const stubs = new Map([
  ['w37d-stub:arkts', `
    export const url = { URL: { parseURL: (raw, base) => new globalThis.URL(raw, base) } };
    export const util = {
      generateRandomUUID: () => 'uuid-w37d',
      TextEncoder: { create: () => ({ encodeInto: (s) => Buffer.from(s, 'utf8') }) },
      TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString('utf8') }) }
    };
  `],
  ['w37d-stub:kit-arkui', 'export const LengthMetrics = { vp: (v) => v };'],
  ['w37d-stub:ability', 'export const bundleManager = { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 1 }), BundleFlag: { GET_BUNDLE_INFO_WITH_APPLICATION: 0 } };'],
  ['w37d-stub:basic', 'export const deviceInfo = { marketName: "HarmonyPhone", osFullName: "HarmonyOS", sdkApiVersion: 17 };'],
  ['w37d-stub:i18n', 'export const i18n = { getSystemLanguage: () => "en-US", System: { getSystemLanguage: () => "en-US" } };'],
  ['w37d-stub:hilog', 'export const hilog = { info: () => {}, warn: () => {}, error: () => {} };'],
  ['w37d-stub:crypto', 'export const cryptoFramework = {};'],
  ['w37d-stub:cert', 'export const cert = { EncodingFormat: { FORMAT_PEM: 0 } };'],
  ['w37d-stub:network', 'export const connection = {}; export const socket = {};'],
  ['w37d-stub:rcp', 'export const rcp = { Request: class {}, createSession: () => ({ close() {}, cancel() {} }) };'],
  ['w37d-stub:native-screen', 'export default {}; export const NativeScreenVideo = {};'],
  ['w37d-stub:local-store', 'export class LocalStore {}'],
  ['w37d-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }'],
  ['w37d-stub:haptics', 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };'],
  ['w37d-stub:strings', `const table = ${JSON.stringify(Object.fromEntries(MOCK_STRINGS))}; export const tr = (k) => table[k] ?? k; export const trError = (k) => k;`],
  ['w37d-stub:toast', 'export const toastCenter = { error() {}, info() {}, success() {} };']
]);

if (!globalThis.__w37dHooksRegistered) {
  globalThis.__w37dHooksRegistered = true;
  const resolveMap = new Map([
    ['@kit.ArkTS', 'w37d-stub:arkts'],
    ['@kit.ArkUI', 'w37d-stub:kit-arkui'],
    ['@kit.AbilityKit', 'w37d-stub:ability'],
    ['@kit.BasicServicesKit', 'w37d-stub:basic'],
    ['@kit.LocalizationKit', 'w37d-stub:i18n'],
    ['@kit.PerformanceAnalysisKit', 'w37d-stub:hilog'],
    ['@kit.CryptoArchitectureKit', 'w37d-stub:crypto'],
    ['@kit.DeviceCertificateKit', 'w37d-stub:cert'],
    ['@kit.NetworkKit', 'w37d-stub:network'],
    ['@kit.RemoteCommunicationKit', 'w37d-stub:rcp'],
    ['native_screen_video', 'w37d-stub:native-screen'],
    ['libpersona_screen_video.so', 'w37d-stub:native-screen']
  ]);
  registerHooks({
    resolve(specifier, context, nextResolve) {
      if (resolveMap.has(specifier)) {
        return { url: resolveMap.get(specifier), shortCircuit: true };
      }
      if (specifier.endsWith('/platform/LocalStore')) return { url: 'w37d-stub:local-store', shortCircuit: true };
      if (specifier.endsWith('/models/MutationStore') || specifier.endsWith('/MutationStore')) {
        return { url: 'w37d-stub:mutation-store', shortCircuit: true };
      }
      if (specifier.endsWith('/platform/Haptics')) return { url: 'w37d-stub:haptics', shortCircuit: true };
      if (specifier.endsWith('/design/Strings')) return { url: 'w37d-stub:strings', shortCircuit: true };
      if (specifier.endsWith('/models/ToastCenter') || specifier.endsWith('/ToastCenter')) {
        return { url: 'w37d-stub:toast', shortCircuit: true };
      }
      if (specifier.startsWith('.')) {
        const base = context.parentURL;
        for (const ext of ['', '.ts', '.ets']) {
          const candidate = new URL(specifier + ext, base);
          try {
            readFileSync(candidate, 'utf8');
            return { url: candidate.href, shortCircuit: true };
          } catch {}
        }
      }
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (stubs.has(url)) {
        return { format: 'module', source: stubs.get(url), shortCircuit: true };
      }
      if (url.endsWith('.ets') || url.endsWith('.ts')) {
        let source = readFileSync(new URL(url), 'utf8');
        if (url.endsWith('.ets')) {
          source = source
            .replace(/^@ObservedV2\b/gm, '')
            .replace(/^\s*@Trace\s+/gm, '  ');
        }
        const stripped = stripTypeScriptTypes(source, { mode: 'transform', sourceUrl: url });
        return { format: 'module', source: stripped, shortCircuit: true };
      }
      return nextLoad(url, context);
    }
  });
}

const timeRule = await import(new URL('core/TimeRule.ts', etsRoot).href);
const permTitle = await import(new URL('core/PermissionTitle.ts', etsRoot).href);
const notifCore = await import(new URL('core/AssistantNotifications.ts', etsRoot).href);
const historyTab = await import(new URL('core/InboxHistoryTab.ts', etsRoot).href);
const { HttpFailure } = await import(new URL('platform/HubTransport.ets', etsRoot).href);
const { AssistantNotificationsStore } = await import(new URL('models/AssistantNotificationsStore.ets', etsRoot).href);

function trMock(key) {
  return MOCK_STRINGS.get(key) ?? key;
}

function readEts(rel) {
  return readFileSync(new URL(rel, etsRoot), 'utf8');
}

function placeholderSet(text) {
  const matches = text.match(/\{[a-zA-Z0-9_]+\}/g) || [];
  return Array.from(new Set(matches)).sort();
}

test('TimeRule: replays 100% of spec/fixtures/time-rule/cases.json', () => {
  const raw = JSON.parse(readFileSync(new URL('spec/fixtures/time-rule/cases.json', rootDir), 'utf8'));
  assert.ok(Array.isArray(raw.cases) && raw.cases.length >= 12);

  for (const c of raw.cases) {
    const got = timeRule.whenForm(c.input.at, c.input.now, c.input.time_zone);
    assert.ok(got, `case ${c.name} returned null`);
    assert.equal(got.form, c.expected.form, `form mismatch on ${c.name}`);
    if (c.expected.count !== undefined) {
      assert.equal(got.count, c.expected.count, `count mismatch on ${c.name}`);
    }
    if (c.expected.shows_year !== undefined) {
      assert.equal(got.showsYear, c.expected.shows_year, `shows_year mismatch on ${c.name}`);
    }
    if (c.expected.date !== undefined) {
      assert.equal(got.date, c.expected.date, `date mismatch on ${c.name}`);
    }

    // Verify localized outputs never emit banned forms (Yesterday / weekday / clock time on prior days)
    for (const loc of ['en', 'zh-Hans', 'ja']) {
      const rendered = timeRule.formatWhen(c.input.at, c.input.now, loc, c.input.time_zone);
      assert.ok(rendered.length > 0, `empty localized format on ${c.name} (${loc})`);
      if (got.form === 'date') {
        assert.doesNotMatch(rendered, /Yesterday|昨天|昨日/);
        assert.doesNotMatch(rendered, /\b(Mon|Tue|Wed|Thu|Fri|Sat|Sun)\b/);
        assert.doesNotMatch(rendered, /\d{1,2}:\d{2}/);
      }
      const exact = timeRule.formatWhenExact(c.input.at, loc, c.input.time_zone);
      assert.match(exact, /\d{1,2}:\d{2}/, `exact time includes minute on ${c.name} (${loc})`);
    }
  }

  assert.equal(timeRule.formatWhen('2026-12-05T09:40:20Z', '2026-12-05T09:41:00Z', 'en', 'UTC'), 'Just now');
  assert.equal(timeRule.formatWhen('2026-12-05T09:40:20Z', '2026-12-05T09:41:00Z', 'zh-Hans', 'UTC'), '刚刚');
  assert.equal(timeRule.formatWhen('2026-12-05T09:40:20Z', '2026-12-05T09:41:00Z', 'ja', 'UTC'), 'たった今');
  assert.equal(timeRule.formatWhen('2025-12-30T08:00:00Z', '2026-01-02T12:00:00Z', 'zh-Hans', 'UTC'), '2025年12月30日');
  assert.equal(timeRule.formatWhen('2026-12-04T08:00:00Z', '2026-12-05T12:00:00Z', 'ja', 'UTC'), '12月4日');
  assert.equal(timeRule.formatDayHeading('2026-12-05T08:00:00Z', '2026-12-05T23:00:00Z', 'en', 'Today', 'UTC'), 'Today');
  assert.equal(timeRule.formatDayHeading('2026-12-04T23:55:00Z', '2026-12-05T00:05:00Z', 'en', 'Today', 'UTC'), 'Dec 4');
});

test('PermissionTitle: replays 100% of spec/fixtures/permission-title/cases.json and hub summary precedence', () => {
  const raw = JSON.parse(readFileSync(new URL('spec/fixtures/permission-title/cases.json', rootDir), 'utf8'));
  assert.ok(Array.isArray(raw.cases) && raw.cases.length >= 16);

  for (const c of raw.cases) {
    const spec = permTitle.permissionTitleSpec(c.input.tool_name, c.input.command);
    assert.equal(spec.key, c.expected.key, `key mismatch on ${c.name}`);
    if (c.expected.values) {
      assert.deepEqual(spec.values, c.expected.values, `values mismatch on ${c.name}`);
    } else {
      assert.equal(spec.values, undefined, `unexpected values on ${c.name}`);
    }

    if (spec.key) {
      const renderedEn = permTitle.formatPermissionTitleSpec(spec, trMock, 'en');
      const renderedZh = permTitle.formatPermissionTitleSpec(spec, undefined, 'zh-Hans');
      const renderedJa = permTitle.formatPermissionTitleSpec(spec, undefined, 'ja');
      assert.ok(renderedEn.length > 0);
      assert.ok(renderedZh.length > 0);
      assert.ok(renderedJa.length > 0);
    }
  }

  // Hub summary wins unless empty or equal to bare tool name
  assert.equal(
    permTitle.resolvePermissionCardTitle('Approve deploy script', 'todo_complete', { command: 'rm -rf' }, trMock, 'en'),
    'Approve deploy script'
  );
  assert.equal(
    permTitle.resolvePermissionCardTitle('todo_complete', 'todo_complete', {}, trMock, 'en'),
    'Mark a to-do done'
  );
  assert.equal(
    permTitle.resolvePermissionCardTitle('', '', { command: 'make test\necho done' }, trMock, 'en'),
    'Allow the Agent to run make test'
  );
  // extractPermissionCommand only inspects tool_input.command (never description/file_path/url)
  assert.equal(permTitle.extractPermissionCommand({ description: 'ignore me', file_path: '/tmp/a', url: 'https://x' }), '');
  assert.equal(permTitle.extractPermissionCommand({ command: 'npm run build' }), 'npm run build');
  // Unlisted guessed tool names fall back to permission_run_fallback
  assert.equal(permTitle.permissionTitleSpec('cron_set', '').key, 'permission_run_fallback');
});

test('Unified History Merge: merges notifications, answered cards, made decisions, routine runs, excludes waiting items, and resolves provenance', () => {
  const notifications = [
    {
      id: 'notif-1',
      kind: 'notify_user',
      title: 'Build finished',
      body: 'All targets green',
      at: '2026-12-06T09:30:00Z',
      session_id: 'main-sess',
      machine_id: 'mac-1',
      ack: { state: 'unhandled' }
    },
    {
      id: 'notif-ix-dup',
      kind: 'interaction',
      related_key: 'interaction:ix-perm-1@mac-1',
      title: 'Duplicate interaction notice',
      at: '2026-12-06T09:20:00Z',
      ack: { state: 'handled' }
    },
    {
      id: 'notif-waiting-open',
      kind: 'needs_user',
      title: 'Still open prompt',
      at: '2026-12-06T09:40:00Z',
      ack: { state: 'unhandled' }
    },
    {
      id: 'run-1',
      kind: 'routine_push',
      task_id: 'task-sync',
      task_title: 'Inbox Sweep',
      run_id: 'r1',
      run_status: 'ok',
      title: 'Inbox Sweep',
      body: 'Synced 3 items',
      at: '2026-12-06T09:10:00Z',
      ack: { state: 'handled' }
    },
    {
      id: 'run-2',
      kind: 'routine_push',
      task_id: 'task-sync',
      task_title: 'Inbox Sweep',
      run_id: 'r2',
      run_status: 'ok',
      title: 'Inbox Sweep',
      body: 'Synced 1 item',
      at: '2026-12-06T08:10:00Z',
      ack: { state: 'handled' }
    },
    {
      id: 'run-prev-day',
      kind: 'routine_push',
      task_id: 'task-sync',
      task_title: 'Inbox Sweep',
      run_id: 'r0',
      run_status: 'ok',
      title: 'Inbox Sweep',
      body: 'Yesterday UTC night',
      at: '2026-12-05T23:50:00Z',
      ack: { state: 'handled' }
    }
  ];

  const notifEntries = notifCore.notificationsEntriesFromRecords(notifications, 'mac-1');

  const interactions = notifCore.parseInteractionHistoryResponse({
    interactions: [
      {
        interaction: {
          id: 'ix-perm-1',
          machine_id: 'mac-1',
          session_id: 'main-sess',
          todo_id: 'todo-linked-1',
          kind: 'permission',
          tool_name: 'Bash',
          tool_input: { command: 'npm test' },
          created_at: '2026-12-06T09:19:00Z'
        },
        status: 'resolved',
        resolution: { allow: true },
        resolved_at: '2026-12-06T09:20:00Z',
        answered_via: { kind: 'device', device_id: 'dev-1', device: 'Mac Studio' }
      },
      {
        interaction: {
          id: 'ix-perm-denied',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          kind: 'permission',
          tool_name: 'Bash',
          tool_input: { command: 'rm -rf /tmp/old' },
          created_at: '2026-12-06T09:17:00Z'
        },
        status: 'resolved',
        resolution: { allow: false },
        resolved_at: '2026-12-06T09:18:00Z'
      },
      {
        interaction: {
          id: 'ix-assistant-reason',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          kind: 'permission',
          tool_name: 'todo_create',
          created_at: '2026-12-06T09:14:00Z'
        },
        status: 'resolved',
        resolution: { allow: true, answered_by: 'assistant', reason: 'Covered by standing policy' },
        resolved_at: '2026-12-06T09:15:00Z'
      },
      {
        interaction: {
          id: 'ix-dismissed-option',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          kind: 'question',
          questions: [{ id: 'q-opt', header: 'Dialog', question: 'Confirm action?' }],
          created_at: '2026-12-06T09:12:00Z'
        },
        status: 'resolved',
        resolution: { dismiss: true, reason: 'Dismissed in chat' },
        resolved_at: '2026-12-06T09:13:00Z'
      },
      {
        interaction: {
          id: 'ix-dialog-option',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          kind: 'question',
          questions: [{ id: 'q-d', header: 'Action', question: 'How to proceed?' }],
          created_at: '2026-12-06T09:10:30Z'
        },
        status: 'resolved',
        resolution: { option: 'Merge now' },
        resolved_at: '2026-12-06T09:11:00Z'
      },
      {
        interaction: {
          id: 'ix-multi-1',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          session_title: 'Release Branch',
          kind: 'question',
          questions: [
            { id: 'q1', header: 'Env', question: 'Which environment?' },
            { id: 'q2', header: 'Notify', question: 'Ping Slack?' }
          ],
          created_at: '2026-12-06T07:00:00Z'
        },
        status: 'resolved',
        resolution: { answers: { 'Which environment?': 'Staging', 'Ping Slack?': 'Yes' } },
        resolved_at: '2026-12-06T07:05:00Z',
        answered_via: { kind: 'channel', channel: 'lark' }
      },
      {
        interaction: {
          id: 'ix-still-waiting',
          machine_id: 'mac-1',
          session_id: 'sess-alpha',
          kind: 'question',
          created_at: '2026-12-06T09:50:00Z'
        },
        status: 'resolved',
        resolved_at: '2026-12-06T09:51:00Z'
      }
    ]
  });

  const todos = [
    {
      id: 'todo-decided-1',
      title: 'Ship Wave 37D',
      effective_direction_name: 'Harmony',
      done_at: '2026-12-06T06:40:00Z',
      supervision: {
        state: 'accepted',
        reviews: [{ verdict: 'needs_user', at: '2026-12-06T06:00:00Z' }, { verdict: 'accepted', at: '2026-12-06T06:30:00Z', note: 'Approved release' }]
      },
      origin: 'sess-alpha'
    },
    {
      id: 'todo-rework-1',
      title: 'Tighten schema',
      done_at: '2026-12-06T06:20:00Z',
      supervision: {
        state: 'rework',
        reviews: [{ verdict: 'needs_user', at: '2026-12-06T05:00:00Z' }, { verdict: 'rework', at: '2026-12-06T06:10:00Z' }]
      },
      decision_review: { dismissal_id: 'd-old', review_at: '2026-12-06T05:00:00Z' }
    },
    {
      id: 'todo-dismissed-1',
      title: 'Skipped review',
      supervision: {
        state: 'needs_user',
        reviews: [{ verdict: 'needs_user', at: '2026-12-06T04:00:00Z' }]
      },
      decision_review: { dismissal_id: 'd-curr', review_at: '2026-12-06T04:00:00Z' }
    },
    {
      id: 'todo-waiting-open',
      title: 'Needs user now',
      supervision: { state: 'needs_user', reviews: [{ verdict: 'needs_user', at: '2026-12-06T09:55:00Z' }] },
      ask: { outcome: 'decide', asked_at: '2026-12-06T09:55:00Z', for_briefing: false }
    }
  ];

  const items = notifCore.buildUnifiedHistoryItems({
    entries: notifEntries,
    interactions,
    todos,
    pendingIds: new Set(['ix-still-waiting', 'todo-waiting-open']),
    defaultMachineId: 'mac-1',
    mainSessionId: 'main-sess',
    mainMachineId: 'mac-1',
    locale: 'en',
    translate: trMock
  });

  const ids = items.map((i) => i.id);
  assert.ok(!ids.includes('ix:ix-still-waiting'), 'waiting interaction excluded');
  assert.ok(!ids.includes('todo:todo-waiting-open'), 'waiting decision excluded');
  assert.ok(!ids.includes('notif-waiting-open'), 'open unhandled needs_user notification excluded');
  assert.ok(!ids.includes('notif-ix-dup'), 'duplicate interaction notification deduped');

  const permItem = items.find((i) => i.id === 'ix:ix-perm-1');
  assert.ok(permItem);
  assert.equal(permItem.title, 'Allow the Agent to run npm test');
  assert.equal(permItem.outcomeKind, 'allowed');
  assert.equal(permItem.stateKind, 'answered');
  assert.equal(permItem.sourceIsMainChat, true);
  assert.equal(permItem.link?.kind, 'session');
  assert.equal(permItem.secondaryLink?.kind, 'todo');
  assert.match(permItem.raw, /^Bash\n\{[\s\S]*"command": "npm test"/);
  assert.equal(historyTab.formatAnsweredViaText(permItem.answeredVia, trMock), 'On Mac Studio');

  const deniedItem = items.find((i) => i.id === 'ix:ix-perm-denied');
  assert.equal(deniedItem.outcomeKind, 'declined');
  assert.equal(historyTab.historyItemTone(deniedItem), 'neutral');

  const assistantItem = items.find((i) => i.id === 'ix:ix-assistant-reason');
  assert.equal(assistantItem.stateKind, 'answered_by_assistant');
  assert.equal(assistantItem.outcomeInline, 'Covered by standing policy');
  assert.equal(historyTab.historyItemTone(assistantItem), 'ok');

  const dismissedIx = items.find((i) => i.id === 'ix:ix-dismissed-option');
  assert.equal(dismissedIx.outcomeKind, 'dismissed');
  assert.equal(dismissedIx.outcomeInline, 'Dismissed in chat');

  const optionIx = items.find((i) => i.id === 'ix:ix-dialog-option');
  assert.equal(optionIx.outcomeInline, 'Merge now');

  const multiItem = items.find((i) => i.id === 'ix:ix-multi-1');
  assert.ok(multiItem);
  assert.equal(multiItem.title, 'Env · Notify');
  assert.equal(multiItem.summary, '');
  assert.equal(multiItem.answers?.length, 2);
  assert.equal(historyTab.formatOutcomeText(multiItem.outcomeKind, multiItem.outcomeInline, multiItem.answers, trMock), 'Env: Staging · Notify: Yes');
  assert.equal(historyTab.formatAnsweredViaText(multiItem.answeredVia, trMock), 'In Lark');

  // canonical todo:<id> ID, string origin -> secondaryLink, verdict precedence accepted/rework before doneAt & dismissal
  const decisionItem = items.find((i) => i.id === 'todo:todo-decided-1');
  assert.ok(decisionItem);
  assert.equal(decisionItem.kind, 'needs_user');
  assert.equal(decisionItem.outcomeKind, 'accepted');
  assert.equal(decisionItem.summary, 'Approved release');
  assert.equal(decisionItem.link?.kind, 'todo');
  assert.equal(decisionItem.secondaryLink?.kind, 'session');
  assert.equal(decisionItem.secondaryLink?.sessionId, 'sess-alpha');

  assert.equal(items.find((i) => i.id === 'todo:todo-rework-1')?.outcomeKind, 'rework');
  assert.equal(items.find((i) => i.id === 'todo:todo-dismissed-1')?.outcomeKind, 'dismissed');

  // Kind filter + Search
  assert.equal(historyTab.filterHistoryItems(items, 'decisions').length, 3);
  assert.equal(historyTab.filterHistoryItems(items, 'cards').length, 6);
  assert.equal(historyTab.filterHistoryItems(items, 'notifications').length, 1);
  assert.equal(historyTab.filterHistoryItems(items, 'scheduled').length, 3);
  assert.equal(historyTab.filterHistoryItems(items, 'all', 'Main Chat', trMock).some((i) => i.id === 'ix:ix-perm-1'), true);
  assert.equal(historyTab.filterHistoryItems(items, 'all', 'npm test', trMock)[0]?.id, 'ix:ix-perm-1');

  // Day grouping + Same-day routine folding (never folds across UTC midnight!)
  const nowMs = Date.parse('2026-12-06T10:00:00Z');
  const days = historyTab.groupHistoryByDay(items, nowMs, 'UTC');
  assert.equal(days.length, 2);
  assert.equal(days[0].dayKey, '2026-12-06');
  assert.equal(days[0].isToday, true);
  assert.equal(days[1].dayKey, '2026-12-05');
  assert.equal(days[1].isToday, false);

  const foldedRun = days[0].rows.find((r) => r.kind === 'run');
  assert.ok(foldedRun, 'same-day consecutive routine runs fold into a run row');
  assert.equal(foldedRun.items.length, 2);
  assert.equal(days[1].rows[0]?.kind, 'single', 'prior day run does not fold across midnight');

  // Focus inside folded run finds its container ID so the UI auto-expands it
  const focusedId = historyTab.resolveFocusedHistoryItemId(items, 'r2');
  assert.equal(focusedId, 'run-2');
  assert.equal(historyTab.findRunHoldingItemId(days, focusedId), foldedRun.id);
});

test('Routine run folding splits on failure, skip, held, or another task', () => {
  const base = {
    kind: 'routine_push',
    untitledFallbackKey: 'history_untitled_routine',
    summary: '',
    held: false,
    heldReason: '',
    heldReasonKey: '',
    sourceLabel: 'Sweep',
    sourceIsMainChat: false,
    extraLines: []
  };
  const items = [
    { ...base, id: 'a1', taskId: 't1', title: 'Sweep', runStatus: 'ok', at: '2026-12-06T12:00:00Z', timestampMs: Date.parse('2026-12-06T12:00:00Z') },
    { ...base, id: 'a2', taskId: 't1', title: 'Sweep', runStatus: 'ok', at: '2026-12-06T11:00:00Z', timestampMs: Date.parse('2026-12-06T11:00:00Z') },
    { ...base, id: 'a3-fail', taskId: 't1', title: 'Sweep', runStatus: 'failed', at: '2026-12-06T10:00:00Z', timestampMs: Date.parse('2026-12-06T10:00:00Z') },
    { ...base, id: 'a4', taskId: 't1', title: 'Sweep', runStatus: 'ok', held: true, at: '2026-12-06T09:00:00Z', timestampMs: Date.parse('2026-12-06T09:00:00Z') },
    { ...base, id: 'a5', taskId: 't1', title: 'Sweep', runStatus: 'ok', at: '2026-12-06T08:00:00Z', timestampMs: Date.parse('2026-12-06T08:00:00Z') }
  ];
  const merged = historyTab.mergeRoutineRuns(items, 'UTC');
  assert.deepEqual(merged.map((r) => r.kind), ['run', 'single', 'single', 'single']);
  assert.equal(merged[0].items.length, 2);
});

test('AssistantNotificationsStore: fetches interactions/history, supports /runs fallback, and updates on WS events', async () => {
  const listeners = new Set();
  let useLegacyFallback = false;

  const mockModel = {
    profile: { id: 'hub-37d', manager: 'personal', hubId: 'hub-37d' },
    connected: true,
    demo: false,
    rosterDefaultId: 'personal',
    mainId: 'main-chat-1',
    mainMachineId: 'mac-1',
    language: 'en-US',
    machines: [{ id: 'mac-1' }],
    todos: [],
    conversations: [{ id: 'sess-2', title: 'QA Session' }],
    sessions: [],
    directorySessions: [],
    pushGradingEnabled: false,
    scope: () => '["hub-37d","personal"]',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === '["hub-37d","personal"]',
    observeEvents(cb) {
      listeners.add(cb);
      return () => listeners.delete(cb);
    },
    repo() {
      return {
        call: async (path) => {
          if (path.startsWith('/api/v1/assistant/notifications?')) {
            if (useLegacyFallback) throw new HttpFailure(404, 'not_found');
            return {
              notifications: [
                { id: 'n1', kind: 'notify_user', title: 'Ping', at: '2026-12-06T09:00:00Z', ack: { state: 'unhandled' } }
              ]
            };
          }
          if (path === '/api/v1/push/ln-mode') return { enabled: false };
          if (path.startsWith('/api/v1/interactions/history?')) {
            return {
              interactions: [
                {
                  interaction: { id: 'ix-s1', machine_id: 'mac-1', session_id: 'main-chat-1', kind: 'permission', tool_name: 'todo_create', created_at: '2026-12-06T09:05:00Z' },
                  status: 'resolved',
                  resolution: { allow: true },
                  resolved_at: '2026-12-06T09:06:00Z',
                  answered_via: { kind: 'device', device_id: 'h1', device: 'Mate 70' }
                }
              ]
            };
          }
          if (path.startsWith('/api/v1/assistant/runs?')) {
            return {
              runs: [
                { id: 'run-legacy-1', ref_id: 't-leg', title: 'Legacy Task', status: 'ok', at: '2026-12-06T08:00:00Z', session_id: 'sess-2' },
                { id: 'run-legacy-quiet', title: 'Quiet', status: 'ok', quiet: true, session_id: 'sess-2' },
                { id: 'run-legacy-cond', title: 'Skipped', status: 'ok', condition_skipped: true, session_id: 'sess-2' },
                { id: 'run-legacy-ended', title: 'Ended', status: 'ok', ended: true, session_id: 'sess-2' },
                { id: 'run-legacy-no-sess', title: 'No session ok', status: 'ok' },
                { id: 'run-legacy-fail-no-sess', ref_id: 't-fail', title: 'Failed headless', status: 'failed', at: '2026-12-06T07:50:00Z', error: 'Boom' }
              ]
            };
          }
          return {};
        }
      };
    }
  };

  const store = new AssistantNotificationsStore();
  await store.load(mockModel);
  assert.equal(store.state, 'ready');
  assert.equal(store.fallbackMode, false);
  assert.equal(store.historyItems.length, 2);
  assert.equal(store.historyItems[0].id, 'ix:ix-s1');
  assert.equal(store.historyItems[0].title, 'Add a to-do for you');
  assert.equal(store.historyItems[0].outcomeKind, 'allowed');
  assert.equal(store.historyItems[0].sourceIsMainChat, true);

  store.setWaitingCardIds(new Set(['ix:ix-s1']));
  assert.equal(store.historyItems.some((i) => i.id === 'ix:ix-s1'), false);
  store.setWaitingCardIds(new Set());
  assert.equal(store.historyItems.some((i) => i.id === 'ix:ix-s1'), true);

  // Older hub fallback (/assistant/notifications 404 -> /assistant/runs skips quiet/condition_skipped/ended/headless-ok)
  useLegacyFallback = true;
  await store.load(mockModel);
  assert.equal(store.state, 'ready');
  assert.equal(store.fallbackMode, true);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-1'), true);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-fail-no-sess'), true);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-quiet'), false);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-cond'), false);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-ended'), false);
  assert.equal(store.historyItems.some((i) => i.id === 'run:run-legacy-no-sess'), false);

  store.dispose();
});

test('Empty or invalid rec.at never crashes buildUnifiedHistoryItems or groupHistoryByDay with RangeError', () => {
  const entries = notifCore.notificationsEntriesFromRecords([
    { id: 'n-empty-at', kind: 'notify_user', title: 'Undated alert', at: '', ack: { state: 'unhandled' } },
    { id: 'n-bad-at', kind: 'routine_push', task_title: 'Bad date run', run_status: 'ok', title: 'Bad date run', at: 'not-a-timestamp', ack: { state: 'handled' } },
    { id: 'n-valid-at', kind: 'notify_user', title: 'Valid alert', at: '2026-12-06T09:00:00Z', ack: { state: 'unhandled' } }
  ], 'mac-1');
  const items = notifCore.buildUnifiedHistoryItems({
    entries,
    defaultMachineId: 'mac-1',
    locale: 'en',
    translate: trMock
  });
  assert.equal(items.length, 3);
  const undated = items.find((i) => i.id === 'n-empty-at');
  assert.equal(undated.at, '');
  assert.equal(undated.timestampMs, Number.NEGATIVE_INFINITY);
  const days = historyTab.groupHistoryByDay(items, Date.parse('2026-12-06T10:00:00Z'), 'UTC');
  assert.equal(days.length, 1);
  assert.equal(days[0].rows.length, 3);
});

test('4-locale inbox_history_redesign.json parity, zero collisions/kana, and AssistantNotificationsPage UI contracts', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const raw = JSON.parse(readFileSync(new URL(`${locale}/element/inbox_history_redesign.json`, resRoot), 'utf8'));
    assert.ok(Array.isArray(raw.string) && raw.string.length > 0);
    const names = raw.string.map((e) => e.name);
    assert.equal(new Set(names).size, names.length, `${locale} duplicate keys`);
    keySets.push(new Map(raw.string.map((e) => [e.name, e.value])));

    const collideFiles = ['string.json', 'assistant_notifications.json', 'inbox_history_feed.json'];
    for (const fileName of collideFiles) {
      const other = JSON.parse(readFileSync(new URL(`${locale}/element/${fileName}`, resRoot), 'utf8'));
      const otherSet = new Set(other.string.map((e) => e.name));
      for (const entry of raw.string) {
        assert.equal(otherSet.has(entry.name), false, `${locale} ${entry.name} collides with ${fileName}`);
        assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0);
        if (locale === 'zh_CN') {
          assert.doesNotMatch(entry.value, /[\u3040-\u30ff]/, `kana leak in zh_CN for ${entry.name}`);
        }
      }
    }
  }

  const baseMap = keySets[0];
  const baseKeys = Array.from(baseMap.keys()).sort();
  for (let i = 1; i < keySets.length; i += 1) {
    const locMap = keySets[i];
    assert.deepEqual(Array.from(locMap.keys()).sort(), baseKeys, `locale ${locales[i]} keys mismatch`);
    for (const key of baseKeys) {
      assert.deepEqual(placeholderSet(locMap.get(key)), placeholderSet(baseMap.get(key)), `placeholder mismatch for ${key}`);
    }
  }

  const pageSrc = readEts('components/AssistantNotificationsPage.ets');
  assert.match(pageSrc, /bindMenu\(this\.kindMenu\)/);
  assert.match(pageSrc, /Search\(/);
  assert.match(pageSrc, /ListItemGroup\(/);
  assert.match(pageSrc, /routineRunGroupView/);
  assert.match(pageSrc, /detailsSheetBuilder/);
  assert.match(pageSrc, /CopyOptions\.LocalDevice/);
  assert.match(pageSrc, /pasteboard\.getSystemPasteboard/);
  assert.match(pageSrc, /formatWhen\(/);
  assert.match(pageSrc, /formatWhenExact\(/);
  assert.match(pageSrc, /formatDayHeading\(/);
  assert.match(pageSrc, /notifications\.row\.stop_recording\./);
  assert.match(pageSrc, /@Monitor\('env\.foreground', 'visible'\)/);
  assert.match(pageSrc, /@Local private rawExpanded: boolean = true/);
  assert.match(pageSrc, /dayGroupRenderKey/);
  assert.match(pageSrc, /runAccessibleText/);
  assert.match(pageSrc, /accessibilityLevel\('no'\)/);
  assert.doesNotMatch(pageSrc, /notif_filter_unhandled|notif_filter_handled|notif_mark_handled|notif_mark_unhandled|swipeAction/);
  const inboxSrc = readEts('components/InboxWorkspacePage.ets');
  assert.match(inboxSrc, /visible:\s*this\.visible\s*&&\s*this\.activeTab\s*===\s*'history'/);
  assert.doesNotMatch(pageSrc, /#[0-9A-Fa-f]{6,8}\b/);
  assert.doesNotMatch(pageSrc, /JSON\.stringify/);

  for (const rel of ['core/TimeRule.ts', 'core/PermissionTitle.ts', 'core/AssistantNotifications.ts', 'core/InboxHistoryTab.ts', 'models/AssistantNotificationsStore.ets', 'components/AssistantNotificationsPage.ets']) {
    const src = readEts(rel);
    const commentLines = src.split('\n').filter((line) => /^\s*(\/\/|\*)/.test(line)).join('\n');
    assert.doesNotMatch(commentLines, /[\u3040-\u9fff]/, `${rel} comments must be English-only`);
  }
});

test('AssistantNotifications excludes pending/duplicate related_key items from History, guards intercept dedup, and clears ok on unconfirmed fallback runs', () => {
  const nowMs = Date.parse('2026-12-06T12:00:00Z');
  const at1 = '2026-12-06T11:59:00Z';
  const at2 = '2026-12-06T11:59:30Z';

  // 1. Pending open interaction intercept & prefixed/related_key needs_user entries must not leak into History
  const mergedWithPending = notifCore.mergeNotificationsAndIntercepts({
    notifications: [
      {
        id: 'n-need-prefixed',
        kind: 'needs_user',
        title: 'Pending todo decision',
        related_key: 'todo:todo-open-1@mac-1',
        at: at1,
        ack: { state: 'handled' }
      },
      {
        id: 'n-need-dup-decided',
        kind: 'needs_user',
        title: 'Already decided todo',
        related_key: 'todo:todo-decided-2',
        at: at1,
        ack: { state: 'handled' }
      }
    ],
    intercepts: [
      {
        at: at2,
        level: 'P1',
        reason: 'attn_quiet_held',
        title: 'Waiting approval',
        body: 'Approve deploy?',
        related_key: 'interaction:ix-open-7@mac-1'
      },
      {
        at: at2,
        level: 'P1',
        reason: 'attn_quiet_held',
        title: 'Deploy blocked',
        summary: 'Staging check failed',
        body: ''
      }
    ],
    includeIntercepts: true,
    nowMs,
    sameDay: () => true
  });

  // 4. Intercept summary is preserved when title is present and body is empty
  const summaryEntry = mergedWithPending.find((e) => e.title === 'Deploy blocked');
  assert.ok(summaryEntry, 'intercept with title + summary must be present');
  assert.equal(summaryEntry.summary, 'Staging check failed');

  const history = notifCore.buildUnifiedHistoryItems({
    entries: mergedWithPending,
    todos: [
      {
        id: 'todo-decided-2',
        title: 'Already decided todo',
        done_at: at2,
        supervision: { state: 'accepted', reviews: [{ verdict: 'needs_user', at: at1 }, { verdict: 'accepted', at: at2 }] }
      }
    ],
    pendingIds: new Set(['ix:ix-open-7', 'decision:todo-open-1']),
    defaultMachineId: 'mac-1',
    locale: 'en',
    translate: trMock
  });
  assert.equal(history.some((i) => i.title === 'Waiting approval'), false, 'pending interaction intercept must not leak into History');
  assert.equal(history.some((i) => i.id === 'n-need-prefixed'), false, 'pending todo via related_key + decision: prefix must not leak into History');
  assert.equal(history.some((i) => i.id === 'n-need-dup-decided'), false, 'duplicate needs_user via related_key must not duplicate todo decision');
  assert.equal(history.some((i) => i.id === 'todo:todo-decided-2'), true);

  // 2. isInterceptCovered matches held notifications via related_key todo id and does not match lone ellipsis
  const dedupMerged = notifCore.mergeNotificationsAndIntercepts({
    notifications: [
      {
        id: 'n-held-todo',
        kind: 'notify_user',
        title: 'Notification header',
        body: 'Task review is waiting for input.',
        related_key: 'todo:todo-55@mac-1',
        at: at1,
        held: true,
        held_reason: 'attn_quiet_held',
        ack: { state: 'unhandled' }
      }
    ],
    intercepts: [
      {
        at: at2,
        level: 'P1',
        reason: 'attn_quiet_held',
        title: 'Different title',
        body: 'Task review is waiting for input.',
        todo_id: 'todo-55'
      },
      {
        at: at2,
        level: 'P1',
        reason: 'attn_quiet_held',
        title: 'Unrelated notice',
        body: '…',
        todo_id: 'todo-55'
      }
    ],
    includeIntercepts: true,
    nowMs,
    sameDay: () => true
  });
  assert.equal(dedupMerged.some((e) => e.intercept && e.title === 'Different title'), false, 'matching todo via notification related_key must dedupe intercept');
  assert.equal(dedupMerged.some((e) => e.intercept && e.title === 'Unrelated notice'), true, 'lone ellipsis body must not falsely dedupe unrelated intercept');

  // 3. runsToFallbackNotifications clears run_status="ok" on delivery_unknown or non-succeeded phase
  const fallback = notifCore.runsToFallbackNotifications({
    run_states: [
      { id: 'r-unk', title: 'Uncertain run', status: 'ok', delivery_unknown: true, session_id: 's1', last_phase_at: at1 },
      { id: 'r-run', title: 'Running run', status: 'ok', phase: 'running', session_id: 's1', last_phase_at: at2 },
      { id: 'r-done', title: 'Done run', status: 'ok', phase: 'succeeded', session_id: 's1', last_phase_at: at2 }
    ]
  });
  const byId = new Map(fallback.map((r) => [r.id, r]));
  assert.equal(byId.get('run:r-unk')?.run_status, '', 'delivery_unknown run must not keep run_status ok');
  assert.equal(byId.get('run:r-run')?.run_status, '', 'non-succeeded phase run must not keep run_status ok');
  assert.equal(byId.get('run:r-done')?.run_status, 'ok', 'succeeded run keeps run_status ok');
});
