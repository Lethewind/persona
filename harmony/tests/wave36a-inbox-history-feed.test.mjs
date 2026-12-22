import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

const testDir = new URL('.', import.meta.url);
const etsRoot = new URL('../entry/src/main/ets/', testDir);
const resRoot = new URL('../entry/src/main/resources/', testDir);

const stubs = new Map([
  ['w36-stub:arkts', `
    export const url = { URL: { parseURL: (raw, base) => new globalThis.URL(raw, base) } };
    export const util = {
      generateRandomUUID: () => 'uuid-w36a',
      TextEncoder: { create: () => ({ encodeInto: (s) => Buffer.from(s, 'utf8') }) },
      TextDecoder: { create: () => ({ decodeToString: (u8) => Buffer.from(u8).toString('utf8') }) }
    };
  `],
  ['w36-stub:kit-arkui', 'export const LengthMetrics = { vp: (v) => v };'],
  ['w36-stub:ability', 'export const bundleManager = { getBundleInfoForSelfSync: () => ({ versionName: "1.0.0", versionCode: 1 }), BundleFlag: { GET_BUNDLE_INFO_WITH_APPLICATION: 0 } };'],
  ['w36-stub:basic', 'export const deviceInfo = { marketName: "HarmonyPhone", osFullName: "HarmonyOS", sdkApiVersion: 17 };'],
  ['w36-stub:i18n', 'export const i18n = { getSystemLanguage: () => "en-US", System: { getSystemLanguage: () => "en-US" } };'],
  ['w36-stub:hilog', 'export const hilog = { info: () => {}, warn: () => {}, error: () => {} };'],
  ['w36-stub:crypto', 'export const cryptoFramework = {};'],
  ['w36-stub:cert', 'export const cert = { EncodingFormat: { FORMAT_PEM: 0 } };'],
  ['w36-stub:network', 'export const connection = {}; export const socket = {};'],
  ['w36-stub:rcp', `
    export const rcp = new Proxy({}, {
      get(_t, prop) {
        const active = globalThis.__w36aRcp || {
          Request: class { constructor(target, method, headers, body) { Object.assign(this, { target, method, headers, body }); } },
          createSession: () => ({ close() {}, cancel() {}, async fetch() { return { statusCode: 200, headers: {} }; } })
        };
        return active[prop];
      }
    });
  `],
  ['w36-stub:native-screen', 'export const NativeScreenVideo = {};'],
  ['w36-stub:local-store', 'export class LocalStore {}'],
  ['w36-stub:mutation-store', 'export class MutationRecord {} export class MutationStore { static shared() { return undefined; } }'],
  ['w36-stub:haptics', 'export const Haptics = { tap() {}, selection() {}, success() {}, error() {} };'],
  ['w36-stub:strings', 'export const tr = (k) => k; export const trError = (k) => k;'],
  ['w36-stub:toast', 'export const toastCenter = { error() {}, info() {}, success() {} };']
]);

registerHooks({
  resolve(specifier, context, next) {
    if (stubs.has(specifier)) return { url: specifier, shortCircuit: true };
    if (specifier === '@kit.ArkTS') return { url: 'w36-stub:arkts', shortCircuit: true };
    if (specifier === '@kit.ArkUI') return { url: 'w36-stub:kit-arkui', shortCircuit: true };
    if (specifier === '@kit.AbilityKit') return { url: 'w36-stub:ability', shortCircuit: true };
    if (specifier === '@kit.BasicServicesKit') return { url: 'w36-stub:basic', shortCircuit: true };
    if (specifier === '@kit.LocalizationKit') return { url: 'w36-stub:i18n', shortCircuit: true };
    if (specifier === '@kit.PerformanceAnalysisKit') return { url: 'w36-stub:hilog', shortCircuit: true };
    if (specifier === '@kit.CryptoArchitectureKit') return { url: 'w36-stub:crypto', shortCircuit: true };
    if (specifier === '@kit.DeviceCertificateKit') return { url: 'w36-stub:cert', shortCircuit: true };
    if (specifier === '@kit.NetworkKit') return { url: 'w36-stub:network', shortCircuit: true };
    if (specifier === '@kit.RemoteCommunicationKit') return { url: 'w36-stub:rcp', shortCircuit: true };
    if (specifier === './NativeScreenVideo') return { url: 'w36-stub:native-screen', shortCircuit: true };
    if (specifier === '../platform/LocalStore') return { url: 'w36-stub:local-store', shortCircuit: true };
    if (specifier === './MutationStore') return { url: 'w36-stub:mutation-store', shortCircuit: true };
    if (specifier === '../platform/Haptics') return { url: 'w36-stub:haptics', shortCircuit: true };
    if (specifier === '../design/Strings') return { url: 'w36-stub:strings', shortCircuit: true };
    if (specifier === './ToastCenter') return { url: 'w36-stub:toast', shortCircuit: true };
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      if (specifier.endsWith('.ets') || specifier.endsWith('.ts')) {
        return { url: new URL(specifier, context.parentURL).href, shortCircuit: true };
      }
      const tsUrl = new URL(specifier + '.ts', context.parentURL);
      const targetUrl = existsSync(tsUrl) ? tsUrl : new URL(specifier + '.ets', context.parentURL);
      return { url: targetUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (stubs.has(url)) return { format: 'module', source: stubs.get(url), shortCircuit: true };
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(source), shortCircuit: true };
    }
    return next(url, context);
  }
});

const historyTab = await import('../entry/src/main/ets/core/InboxHistoryTab.ts');
const notifCore = await import('../entry/src/main/ets/core/AssistantNotifications.ts');
const transportPolicy = await import('../entry/src/main/ets/core/TransportPolicy.ts');
const agentEvents = await import('../entry/src/main/ets/core/AgentEvents.ts');
const bgActivity = await import('../entry/src/main/ets/core/BackgroundActivity.ts');
const sidebarNav = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
const palette = await import('../entry/src/main/ets/core/QuickCommandPalette.ts');
const xiaoYiRoutes = await import('../entry/src/main/ets/core/XiaoYiRoutes.ts');
const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
const { HubRepository } = await import('../entry/src/main/ets/models/HubRepository.ets');
const { EndpointConfig, HubTransport } = await import('../entry/src/main/ets/platform/HubTransport.ets');
const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

function readEts(rel) {
  return readFileSync(new URL(rel, etsRoot), 'utf8');
}

test('InboxHistoryTab: Inbox | History switching & reset, All-first filters, held pushes in All only, and no waiting cards duplicated', () => {
  assert.equal(historyTab.defaultInboxTab(), 'inbox');
  assert.equal(historyTab.resolveInboxTabOnNavigation(null), 'inbox');
  assert.equal(historyTab.resolveInboxTabOnNavigation({ tab: 'inbox', token: 1 }), 'inbox');
  assert.equal(historyTab.resolveInboxTabOnNavigation({ tab: 'history', focus: 'ntf-1', token: 2 }), 'history');
  assert.equal(historyTab.shouldShowInboxSearchAndActions('inbox'), true);
  assert.equal(historyTab.shouldShowInboxSearchAndActions('history'), false);

  // Filter ordering: All first, default 'all' (Wave 37D kind selector replaces Handled/Unhandled)
  assert.equal(historyTab.DEFAULT_HISTORY_FILTER, 'all');
  assert.deepEqual(historyTab.HISTORY_FILTER_OPTIONS, ['all', 'notifications', 'decisions', 'cards', 'scheduled']);

  const entries = [
    {
      id: 'ntf-unhandled',
      record: { id: 'ntf-unhandled', kind: 'notify_user', title: 'Reminder', at: '2026-12-05T08:00:00Z', ack: { state: 'unhandled' } },
      timestampMs: 4000,
      title: 'Reminder',
      summary: 'Check PR',
      extraLines: [],
      sourceLabel: '',
      isHandled: false,
      canAck: true,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: '',
      destination: null
    },
    {
      id: 'ntf-handled',
      record: { id: 'ntf-handled', kind: 'routine_push', title: 'Nightly', at: '2026-12-05T07:00:00Z', ack: { state: 'handled' } },
      timestampMs: 3000,
      title: 'Nightly',
      summary: '',
      extraLines: [],
      sourceLabel: '',
      isHandled: true,
      canAck: true,
      isRoutine: true,
      runStatus: 'ok',
      heldReasonKey: '',
      destination: null
    },
    {
      id: 'intercept:held-1',
      intercept: { at: '2026-12-05T06:00:00Z', level: 'P2', reason: 'ln_p2_silent', summary: 'Held push' },
      timestampMs: 2000,
      title: 'Held push',
      summary: '',
      extraLines: [],
      sourceLabel: '',
      isHandled: false,
      canAck: false,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: 'notif_held_silent',
      destination: null
    },
    {
      id: 'ix-waiting-1',
      record: { id: 'ix-waiting-1', kind: 'interaction', title: 'Approve deploy?', at: '2026-12-05T05:00:00Z', ack: { state: 'unhandled' } },
      timestampMs: 1500,
      title: 'Approve deploy?',
      summary: '',
      extraLines: [],
      sourceLabel: '',
      isHandled: false,
      canAck: true,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: '',
      destination: null
    },
    {
      id: 'ntf-waiting-todo',
      record: { id: 'ntf-waiting-todo', kind: 'needs_user', todo_id: 'todo-wait-9', title: 'Decision pending', at: '2026-12-05T04:00:00Z', ack: { state: 'unhandled' } },
      timestampMs: 1000,
      title: 'Decision pending',
      summary: '',
      extraLines: [],
      sourceLabel: '',
      isHandled: false,
      canAck: true,
      isRoutine: false,
      runStatus: '',
      heldReasonKey: '',
      destination: null
    }
  ];

  const waitingIds = new Set(['ix-waiting-1', 'todo-wait-9']);
  const allShown = historyTab.filterHistoryEntries(entries, 'all', waitingIds);
  const unhandledShown = historyTab.filterHistoryEntries(entries, 'unhandled', waitingIds);
  const handledShown = historyTab.filterHistoryEntries(entries, 'handled', waitingIds);

  // Waiting Needs-You cards excluded from every filter
  assert.deepEqual(allShown.map((e) => e.id), ['ntf-unhandled', 'ntf-handled', 'intercept:held-1']);
  // Held pushes appear ONLY under 'all', never under 'unhandled' or 'handled'
  assert.deepEqual(unhandledShown.map((e) => e.id), ['ntf-unhandled']);
  assert.deepEqual(handledShown.map((e) => e.id), ['ntf-handled']);

  // Focus landing resolves either entry.id or record.id
  assert.equal(historyTab.resolveFocusedHistoryEntryId(allShown, 'ntf-handled'), 'ntf-handled');
  assert.equal(historyTab.resolveFocusedHistoryEntryId(allShown, 'missing'), '');
});

test('Routing & Zero Client Counts: /notifications, persona://open?dest=notifications|inbox_history, ⌘K, sidebar, and Schedule links', () => {
  assert.deepEqual(historyTab.parseInboxHistoryRoute('/notifications'), { tab: 'history' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('/notifications/ntf%3A42'), { tab: 'history', focus: 'ntf:42' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('/inbox?view=history'), { tab: 'history' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('/inbox?view=history&focus=run-7'), { tab: 'history', focus: 'run-7' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('/inbox'), { tab: 'inbox' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('persona://open?dest=notifications'), { tab: 'history' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('persona://open?dest=inbox_history&focus=n1'), { tab: 'history', focus: 'n1' });
  assert.deepEqual(historyTab.parseInboxHistoryRoute('persona://open/notifications/n2'), { tab: 'history', focus: 'n2' });

  // XiaoYiRoutes supports dest=notifications and dest=inbox_history cleanly
  const fromNotif = xiaoYiRoutes.parseXiaoYiUri('persona://open?dest=notifications&focus=rec-1');
  assert.equal(fromNotif?.dest, 'inbox_history');
  assert.equal(fromNotif?.focus, 'rec-1');
  const fromHistory = xiaoYiRoutes.parseXiaoYiUri('persona://open?dest=inbox_history');
  assert.equal(fromHistory?.dest, 'inbox_history');
  const roundTrip = xiaoYiRoutes.parseXiaoYiUri(xiaoYiRoutes.buildXiaoYiRouteUri(fromNotif));
  assert.deepEqual(roundTrip, fromNotif);

  // Sidebar spaces no longer include standalone 'notifications' row
  assert.equal(sidebarNav.DEFAULT_HARMONY_SIDEBAR_KEYS.includes('notifications'), false);

  // ⌘K quick command palette entry has zero client count badge even if legacy option is passed
  const groups = palette.buildQuickCommandGroups('history', [], {
    showNotifications: true,
    unhandledNotificationCount: 99,
    labels: { openNotifications: 'Inbox › History' }
  });
  const entry = groups.find((g) => g.category === 'actions')?.entries.find((e) => e.id === 'action:open_notifications');
  assert.ok(entry);
  assert.equal(entry.title, 'Inbox › History');
  assert.equal(entry.badge, '');
  assert.equal(entry.tone, 'accent');

  // Zero client-side count helper or @Trace count fields in notifications store/page/index/settings
  assert.equal('countUnhandledNotifications' in notifCore, false);
  assert.doesNotMatch(readEts('models/AssistantNotificationsStore.ets'), /\bunhandledCount\b|\bhandledCount\b/);
  assert.doesNotMatch(readEts('pages/Index.ets'), /notificationsStore\.unhandledCount|notificationsSheetShown|shell\.rail\.notifications|spaceRow\('notifications'\)/);
  assert.doesNotMatch(readEts('components/SettingsPage.ets'), /settings\.notifications\.center\.badge/);
  assert.match(readEts('components/SettingsPage.ets'), /schedules\.notifications_history/);
});

test('feed_full header: sent on feed reads and merged cleanly alongside closeout.markdown.v1 without clobbering', async () => {
  assert.equal(transportPolicy.FEED_FULL_FEATURE, 'feed_full');
  assert.equal(transportPolicy.isAssistantFeedGet('GET', '/api/v1/assistant/conversations/conv-1/feed?paginate=1'), true);
  assert.equal(transportPolicy.isAssistantFeedGet('GET', '/api/v1/sessions/mac/s1/items'), false);
  assert.equal(
    transportPolicy.resolveHttpFeaturesHeader('GET', '/api/v1/assistant/conversations/conv-1/feed?paginate=1', undefined),
    'closeout.markdown.v1, feed_full'
  );
  assert.equal(
    transportPolicy.resolveHttpFeaturesHeader('GET', '/api/v1/assistant/conversations/conv-1/feed', 'custom_cap, feed_full'),
    'custom_cap, feed_full, closeout.markdown.v1'
  );

  // AssistantFeedModel passes feed_full on readPage
  const feedModel = new AssistantFeedModel();
  const capturedFeedCalls = [];
  const convRow = new ResourceRow('conv-1', 'Main', 'conversation');
  convRow.manager = 'work';
  const feedRepository = {
    owner: 'work',
    call: async (path, method = 'GET', _body = {}, _op = '', _admit, _ack, _ok, _empty, _maxBytes, extraHeaders) => {
      capturedFeedCalls.push({ path, method, extraHeaders });
      return path.includes('/todos') ? { todos: [] } : { items: [], plans: {}, next_cursor: '' };
    }
  };
  const mockModel = {
    profile: { manager: 'work' },
    sessions: [],
    machines: [],
    scope: () => 'hub:work',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub:work',
    target: (row = convRow) => JSON.stringify(['hub:work', row.kind, row.machine, row.id]),
    repo: () => feedRepository,
    observeEvents: () => () => {}
  };
  await feedModel.open(mockModel, convRow, true);
  const feedCall = capturedFeedCalls.find((c) => c.path.includes('/assistant/conversations/conv-1/feed'));
  assert.ok(feedCall);
  assert.equal(feedCall.extraHeaders?.['X-Persona-Features'], 'feed_full');
  feedModel.close();

  // HubRepository.cards sends feed_full
  const repoCalls = [];
  const fakeTransport = {
    request: async (path, method, _body, _op, _limit, _timeout, extraHeaders) => {
      repoCalls.push({ path, method, extraHeaders });
      return '{}';
    }
  };
  const repo = new HubRepository(new EndpointConfig('https://hub.test/', 'h1', '', '', 'work'), undefined, () => {}, 'work', fakeTransport);
  await repo.cards(convRow);
  assert.equal(repoCalls[0].extraHeaders?.['X-Persona-Features'], 'feed_full');

  // HubTransport.request merges extraHeaders + closeout.markdown.v1 + feed_full on feed GETs
  const requests = [];
  globalThis.__w36aRcp = {
    Request: class { constructor(target, method, headers) { Object.assign(this, { target, method, headers }); } },
    createSession: () => ({
      close() {},
      cancel() {},
      async fetch(request) {
        requests.push(request);
        request.destination(new TextEncoder().encode('{}').buffer);
        return { statusCode: 200, headers: { 'content-type': 'application/json' } };
      }
    })
  };
  const transport = new HubTransport(new EndpointConfig('https://hub.test/', 'h1', '', '', 'work'));
  await transport.request('/api/v1/assistant/conversations/conv-1/feed?paginate=1', 'GET', '', '', undefined, undefined, {
    'X-Persona-Features': 'feed_full'
  });
  const featHeader = requests.at(-1).headers['X-Persona-Features'];
  const tokens = featHeader.split(',').map((s) => s.trim());
  assert.ok(tokens.includes('feed_full'), featHeader);
  assert.ok(tokens.includes('closeout.markdown.v1'), featHeader);
});

test('Neutral vs failure notice classification & folded Inbox relay presentation (#23097)', () => {
  // Neutral for fallback / parked / forwarded / queued / resumed; danger only for failed
  for (const status of ['fallback', 'forwarded', 'queued', 'resumed']) {
    const pres = historyTab.resolveTodoForwardPresentation({ status, reason: 'parked' });
    assert.ok(pres);
    assert.equal(pres.tone, 'neutral');
    assert.equal(pres.reasonKey, 'inbox_forward_reason_parked');
  }
  const failedPres = historyTab.resolveTodoForwardPresentation({ status: 'failed', reason: 'parked (supervisor delivery failed)' });
  assert.ok(failedPres);
  assert.equal(failedPres.tone, 'danger');
  assert.equal(failedPres.labelKey, 'inbox_forward_failed');
  assert.equal(failedPres.reasonKey, '');
  assert.equal(failedPres.rawReason, 'parked (supervisor delivery failed)');

  assert.equal(historyTab.classifyInboxNoticeTone('parked'), 'neutral');
  assert.equal(historyTab.classifyInboxNoticeTone('scheduled'), 'neutral');
  assert.equal(historyTab.classifyInboxNoticeTone('fallback'), 'neutral');
  assert.equal(historyTab.classifyInboxNoticeTone('failed'), 'danger');

  // Notification fallback badges: neutral for fallback/parked/not_configured, danger only for failed
  const neutralFallback = notifCore.resolveFallbackBadge({
    id: 'n1', kind: 'notify_user', title: 'T', at: '', fallback_status: 'fallback', ack: { state: 'unhandled' }
  });
  assert.equal(neutralFallback?.tone, 'neutral');
  const failedFallback = notifCore.resolveFallbackBadge({
    id: 'n2', kind: 'notify_user', title: 'T', at: '', fallback_channel: 'feishu', fallback_status: 'failed', ack: { state: 'unhandled' }
  });
  assert.equal(failedFallback?.tone, 'danger');

  // AgentEvents + BackgroundActivity: Inbox relay with source.kind === 'notice' folds & strips untrusted tag; task_notice keeps hint
  const t = (k) => k;
  const relayItem = {
    id: 'notice#0',
    seq: 1,
    role: 'user',
    kind: 'text',
    text: [
      'Inbox auto-forward fallback for release check',
      '<persona-untrusted-inbox-event>',
      'A review update is ready.',
      '</persona-untrusted-inbox-event>'
    ].join('\n'),
    source: { kind: 'notice', title: 'Task Release check' }
  };
  assert.equal(agentEvents.isAgentInput(relayItem), true);
  const relayView = agentEvents.agentEventDisplay(relayItem, t);
  assert.equal(relayView.label, 'work_notice');
  assert.equal(relayView.title, 'Task Release check');
  assert.equal(relayView.tone, 'normal');
  assert.equal(relayView.body.includes('persona-untrusted-inbox-event'), false);
  assert.ok(relayView.body.includes('A review update is ready.'));

  const taskHintItem = {
    ...relayItem,
    id: 'task-hint#0',
    injected: { kind: 'task_notice', state: 'needs', title: 'Release check', line: 'Release check is waiting for you' }
  };
  const taskHintView = agentEvents.agentEventDisplay(taskHintItem, t);
  assert.equal(taskHintView.label, 'ev_task');
  assert.equal(taskHintView.body, 'Release check is waiting for you');

  // BackgroundActivity folds silent notice rounds, never task_notice
  const finish = { id: 'f1', seq: 2, kind: 'tool_use', role: 'assistant', tool_name: 'mcp__persona__supervision_finish', tool_use_id: 'u1' };
  const silent = { id: 'r1', seq: 3, kind: 'tool_result', role: 'user', tool_use_id: 'u1', text: '{"visibility":"silent"}' };
  assert.equal(bgActivity.splitBackgroundRounds([relayItem, finish, silent], false).rounds.length, 1);
  assert.equal(bgActivity.splitBackgroundRounds([taskHintItem, finish, silent], false).rounds.length, 0);
});

test('4-locale inbox_history_feed.json parity & InboxWorkspacePage/AssistantNotificationsPage 4-Morph + design-system checks', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = [];
  for (const locale of locales) {
    const raw = JSON.parse(readFileSync(new URL(`${locale}/element/inbox_history_feed.json`, resRoot), 'utf8'));
    assert.ok(Array.isArray(raw.string) && raw.string.length > 0);
    const names = raw.string.map((e) => e.name);
    assert.equal(new Set(names).size, names.length, `${locale} duplicate keys`);
    keySets.push(new Set(names));

    const strJson = JSON.parse(readFileSync(new URL(`${locale}/element/string.json`, resRoot), 'utf8'));
    const strKeys = new Set(strJson.string.map((e) => e.name));
    for (const entry of raw.string) {
      assert.equal(strKeys.has(entry.name), false, `${locale} key ${entry.name} collides with string.json`);
      assert.ok(typeof entry.value === 'string' && entry.value.trim().length > 0);
    }
  }
  for (let i = 1; i < keySets.length; i++) {
    assert.deepEqual(Array.from(keySets[i]).sort(), Array.from(keySets[0]).sort());
  }

  for (const file of ['components/InboxWorkspacePage.ets', 'components/AssistantNotificationsPage.ets']) {
    const src = readEts(file);
    assert.doesNotMatch(src, /#[0-9A-Fa-f]{6,8}\b/, `${file} must use semantic Colors tokens`);
    assert.match(src, /minFontScale\(/, `${file} uses 4-Morph minFontScale`);
    assert.match(src, /maxFontScale\(/, `${file} uses 4-Morph maxFontScale`);
  }

  const inboxSrc = readEts('components/InboxWorkspacePage.ets');
  assert.match(inboxSrc, /inbox\.tab\.switcher/);
  assert.match(inboxSrc, /'inbox\.tab\.'\s*\+\s*tab/);
  assert.match(inboxSrc, /'inbox_tab_inbox'/);
  assert.match(inboxSrc, /'inbox_tab_history'/);
  assert.match(inboxSrc, /shouldShowInboxSearchAndActions\(this\.activeTab\)/);

  const histSrc = readEts('components/AssistantNotificationsPage.ets');
  assert.match(histSrc, /HISTORY_FILTER_OPTIONS/);
  assert.match(histSrc, /DEFAULT_HISTORY_FILTER/);
  assert.match(histSrc, /filterHistoryItems/);
  assert.doesNotMatch(histSrc, /filterCount/);
  assert.doesNotMatch(histSrc, /notif_mark_handled/);
  assert.doesNotMatch(histSrc, /notif_mark_unhandled/);
  assert.match(histSrc, /notifications\.filter\.trigger/);
});
