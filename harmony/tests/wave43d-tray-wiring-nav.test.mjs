import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

registerHooks({
  resolve(specifier, context, next) {
    // These tests have no transport. Keep the typed failure boundary without loading device libraries.
    if (specifier === '../platform/HubTransport' && context.parentURL?.endsWith('/models/AllChatActions.ets')) {
      return { url: 'data:text/javascript,export class HttpFailure extends Error {}', shortCircuit: true };
    }
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.') || specifier === 'libpersona_ssh.so' || specifier === 'libpersona_core.so' || specifier === 'libpersona_core_ohos.so') {
      return { url: 'wave43d-kit:///' + encodeURIComponent(specifier), shortCircuit: true };
    }
    if (context.parentURL && (context.parentURL.endsWith('.ets') || context.parentURL.endsWith('.ts')) && specifier.startsWith('.')) {
      const parentPath = fileURLToPath(context.parentURL);
      const raw = resolve(dirname(parentPath), specifier);
      for (const cand of [raw, raw + '.ets', raw + '.ts', raw + '/index.ets', raw + '/index.ts']) {
        if (existsSync(cand) && statSync(cand).isFile()) {
          return { url: pathToFileURL(cand).href, shortCircuit: true };
        }
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('wave43d-kit:///')) {
      const spec = decodeURIComponent(url.slice('wave43d-kit:///'.length));
      if (spec === '@kit.ArkTS') {
        return {
          format: 'module',
          source: 'class MockTextEncoder { static create() { return new MockTextEncoder(); } encodeInto(v) { return new globalThis.TextEncoder().encode(v); } } export const util = { generateRandomUUID: () => "00000000-0000-4000-8000-000000000000", TextEncoder: MockTextEncoder, TextDecoder: globalThis.TextDecoder }; export const url = { URL: { parseURL: (v) => new URL(v) } }; export default { util, url };',
          shortCircuit: true
        };
      }
      if (spec === '@kit.PerformanceAnalysisKit') {
        return {
          format: 'module',
          source: 'export const hilog = { info: () => {}, warn: () => {}, error: () => {} }; export default { hilog };',
          shortCircuit: true
        };
      }
      if (spec === '@kit.LocalizationKit') {
        return {
          format: 'module',
          source: 'export const i18n = { System: { getSystemLanguage: () => "en-US", getFirstDayOfWeek: () => 1, is24HourClock: () => true }, getSystemLanguage: () => "en-US" }; export const intl = { RelativeTimeFormat: Intl.RelativeTimeFormat }; export default { i18n, intl };',
          shortCircuit: true
        };
      }
      if (spec === 'libpersona_core_ohos.so') {
        return { format: 'module', source: 'export default { coreProjectSort: () => "[]" };', shortCircuit: true };
      }
      return { format: 'module', source: 'export default {};', shortCircuit: true };
    }
    if (url.endsWith('.ets')) {
      const source = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\b\s*/g, '')
        .replace(/@Trace\b\s*/g, '')
        .replace(/@Param\b\s*/g, '')
        .replace(/@Local\b\s*/g, '')
        .replace(/@Once\b\s*/g, '')
        .replace(/@Event\b\s*/g, '')
        .replace(/@Require\b\s*/g, '')
        .replace(/@Monitor\([^)]*\)\s*/g, '')
        .replace(/@Computed\b\s*/g, '');
      const js = stripTypeScriptTypes(source, { mode: 'transform' });
      return { format: 'module', source: js, shortCircuit: true };
    }
    return next(url, context);
  }
});

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const resRoot = resolve(testDir, '../entry/src/main/resources');
const LOCALES = ['base', 'en_US', 'zh_CN', 'ja_JP'];

function readEts(rel) {
  return readFileSync(resolve(etsRoot, rel), 'utf8');
}

function readResource(locale, file) {
  return JSON.parse(readFileSync(resolve(resRoot, locale, 'element', file), 'utf8'));
}

test('Wave43D Area 1: Live ConversationTray wiring in AssistantFeed, AssistantCards & ClientModel (#26059 + Wave 42A)', async () => {
  const { AssistantFeedModel } = await import('../entry/src/main/ets/models/AssistantFeed.ets');
  const feed = new AssistantFeedModel();
  const feedRepository = { call: async () => ({ items: [], has_more: false }) };
  let mirroredConv = '';
  let mirroredTray = null;
  const mockModel = {
    scope: () => 'hub-1:work',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:work',
    target: (r) => r ? `conversation:${r.id}` : 'conversation:main',
    profile: { id: 'hub-1', manager: 'work' },
    observeEvents: () => () => {},
    conversationTraySnapshot: () => undefined,
    acceptConversationTrayPayload: (convId, rawTray) => {
      mirroredConv = convId;
      mirroredTray = rawTray;
      return rawTray && rawTray.epoch ? { tray: rawTray } : undefined;
    },
    repo: () => feedRepository
  };
  await feed.open(mockModel, { kind: 'conversation', id: 'main', manager: 'work', machine: 'm1' }, false);

  const initialTray = {
    epoch: 'e-43d',
    rev: 1,
    as_of: 1700000100,
    entries: {
      running: { n: 1, rows: [{ key: 'task:t_run' }] },
      verify: { n: 1, rows: [{ key: 'task:t_ver' }] },
      parked: { n: 1, rows: [{ key: 'task:t_park' }] },
      review: { n: 1, rows: [{ key: 'task:t_rev' }] },
      finished: { n: 1, rows: [{ key: 'task:t_done', fresh: true }] }
    }
  };
  assert.equal(feed.acceptServerTray(initialTray), true);
  assert.equal(mirroredConv, 'main');
  assert.equal(mirroredTray.rev, 1);
  assert.equal(feed.serverTraySnapshot.tray.entries.verify.n, 1);
  assert.equal(feed.serverTraySnapshot.tray.entries.verify.rows.length, 1);

  // Stale rev must be rejected monotonically
  assert.equal(feed.acceptServerTray({ ...initialTray, rev: 1 }), false);
  assert.equal(feed.acceptServerTray({ ...initialTray, rev: 0 }), false);

  // Newer assistant_tray & conversation_tray events advance revision
  feed.receiveEvent(JSON.stringify({
    type: 'assistant_tray',
    conversation: 'main',
    tray: { ...initialTray, rev: 2, entries: { ...initialTray.entries, verify: { n: 0 } } }
  }), feed.generation);
  assert.equal(feed.serverTraySnapshot.tray.rev, 2);
  assert.equal(feed.serverTraySnapshot.tray.entries.verify.n, 0);
  assert.equal(feed.serverTraySnapshot.tray.entries.verify.rows, undefined);

  feed.receiveEvent(JSON.stringify({
    type: 'conversation_tray',
    conversation_id: 'main',
    tray: { ...initialTray, epoch: 'e-43d-next', rev: 0 }
  }), feed.generation);
  assert.equal(feed.serverTraySnapshot.tray.epoch, 'e-43d-next');
  assert.equal(feed.serverTraySnapshot.tray.rev, 0);

  // conversation_deleted clears feed tray snapshot immediately
  feed.receiveEvent(JSON.stringify({
    type: 'conversation_deleted',
    conversation_id: 'main'
  }), feed.generation);
  assert.equal(feed.serverTraySnapshot, undefined);
  assert.equal(feed.error, 'conversation_deleted');

  // ExtensionViewTree across-pages lookup & AssistantViewModel performPageAction without double confirm
  const extTree = await import('../entry/src/main/ets/core/ExtensionViewTree.ts');
  const { AssistantViewModel } = await import('../entry/src/main/ets/models/AssistantView.ets');
  const nestedView = {
    title: 'Summary',
    fallback: 'Summary fallback.',
    sections: [{
      key: 'summary',
      items: [{ key: 'btn-sort', type: 'button', title: 'Sort', button: { title: 'Sort', action: { id: 'sort', reply: 'Sort', confirm: '' } } }]
    }],
    pages: {
      record: {
        title: 'Record',
        sections: [{
          key: 'undo-sec',
          items: [{
            key: 'row-1',
            type: 'row',
            title: 'Task 1',
            actions: [{ title: 'Undo task', action: { id: 'undo:task-1', reply: 'Undo', confirm: 'Undo sort?' } }]
          }]
        }]
      }
    }
  };
  const allSlots = extTree.extensionUIActionSlotsAcrossPages(nestedView, '@root');
  const undoSlot = allSlots.find((s) => s.action.id === 'undo:task-1');
  assert.ok(undoSlot);
  assert.equal(undoSlot.page, 'record');

  const viewCalls = [];
  const avOwner = {
    connected: true,
    unresolvedWrites: [],
    scope: () => 'hub-1:work',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:work',
    target: () => 'conversation:main',
    operationBlocked: () => false,
    profile: { id: 'hub-1', manager: 'work' },
    repo: () => ({
      call: async (path, method, body) => {
        viewCalls.push({ path, method, body: typeof body === 'string' ? JSON.parse(body) : body });
        return { version: 2, acknowledged: true };
      }
    })
  };
  const avFeed = {
    conversationId: 'main',
    owner: 'work',
    views: {
      'v-1': { id: 'v-1', conversation: 'main', version: 1, view: nestedView }
    },
    viewActions: {},
    viewBlocks: ['v-1'],
    refresh: async () => {},
    applyViewAction: () => {}
  };
  const av = AssistantViewModel.acquire(avOwner, avFeed, {
    id: 'v-1', kind: 'view', ref: 'v-1', version: 1,
    body: { view: nestedView }
  }, 'v-1', true);
  assert.ok(av);
  await av.performPageAction(undoSlot.key, 'undo:task-1', undoSlot.page, true);
  assert.equal(av.error, 'assistant_view_syncing');
  assert.equal(av.selection, undefined, 'preconfirmed performPageAction must not suspend on second confirmation');
  assert.equal(viewCalls.length, 1);
  assert.equal(viewCalls[0].body.action, 'undo:task-1');
  assert.equal(viewCalls[0].body.page, 'record');
  assert.equal(viewCalls[0].body.confirmed, true);

  // Also test AllChatActions optimistic archive + rollback on rejection
  const { AllChatActions, ChatActionTarget } = await import('../entry/src/main/ets/models/AllChatActions.ets');
  const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');
  const convRow = ResourceRow.from({ session_id: 'chat-a', machine_id: 'm1', title: 'Chat A' }, 'conversation');
  convRow.group = 'hub-1';
  convRow.manager = 'work';
  const archiveMarks = [];
  let rejectWrite = false;
  const archiveClient = {
    connected: true,
    demo: false,
    features: [],
    profile: { id: 'hub-1', manager: 'work' },
    mainId: 'main',
    mainMachineId: 'm1',
    sidebarConfig: '{}',
    conversations: [convRow],
    sessions: [],
    todos: [],
    scope: () => 'hub-1:work',
    connectionGeneration: () => 1,
    owns: (g, s) => g === 1 && s === 'hub-1:work',
    operationBlocked: () => false,
    setConversationArchived: (m, s, v) => {
      archiveMarks.push([m, s, v]);
    },
    refresh: async () => {},
    repo: () => ({
      call: async () => {
        if (rejectWrite) throw Object.assign(new Error('forbidden'), { code: 'forbidden', status: 403 });
        return { ok: true };
      }
    })
  };
  const actionsModel = new AllChatActions();
  actionsModel.bind(archiveClient);
  rejectWrite = true;
  await actionsModel.archive(new ChatActionTarget(archiveClient, convRow));
  assert.deepEqual(archiveMarks, [['m1', 'chat-a', true], ['m1', 'chat-a', false]]);

  // Static verification of AssistantCards & ClientModel wiring
  const cardsSrc = readEts('components/AssistantCards.ets') + '\n' + readEts('components/AssistantPlanCard.ets') +
    '\n' + readEts('components/AssistantTrayPanel.ets') + '\n' + readEts('components/AssistantTaskBoard.ets');
  assert.match(cardsSrc, /parseConversationTray\(/);
  assert.match(cardsSrc, /acceptConversationTray\(/);
  assert.match(cardsSrc, /keptServerTray/);
  assert.match(cardsSrc, /if \(!this\.feed\.serverTraySnapshot\) \{\s*this\.keptServerTray = undefined;\s*return;\s*\}/);
  assert.match(cardsSrc, /if \(!this\.feed\.serverTraySnapshot\) \{\s*this\.keptServerTray = undefined;\s*return undefined;\s*\}/);
  assert.match(cardsSrc, /projectTrayWithServerEntries\(/);
  assert.match(cardsSrc, /allActionSlots\(/);
  assert.match(cardsSrc, /performPageAction\(/);
  assert.match(cardsSrc, /ForEach\(\['needs','progress','verify','parked','review','done'\]/);
  assert.match(cardsSrc, /trayCountBadgeShown\(/);
  assert.match(cardsSrc, /this\.trayProjection\.running\.fromServer/);
  assert.match(cardsSrc, /this\.trayProjection\.verify\.fromServer\) return this\.trayProjection\.verify\.n/);
  assert.match(cardsSrc, /entry\.bucket === 'needs' \|\| entry\.bucket === 'verify'/);
  assert.match(cardsSrc, /tr\('chat_tray_empty_verify'\)/);
  assert.match(cardsSrc, /tr\('chat_tray_empty_parked'\)/);
  assert.match(cardsSrc, /tr\('chat_tray_empty_review'\)/);
  assert.match(cardsSrc, /\.accessibilityText\(this\.trayCountBadgeShown\(bucket\)/);
  // Duplicate plan IDs resolved across all card owners.
  const allCards = cardsSrc + '\n' + readEts('components/AssistantApprovalCard.ets');
  assert.equal((allCards.match(/\.id\('assistant\.plan\.start'\)/g) || []).length, 1);
  assert.equal((allCards.match(/\.id\('assistant\.plan\.edit'\)/g) || []).length, 1);
  assert.match(cardsSrc, /\.id\('tray\.plan\.start'\)/);
  assert.match(cardsSrc, /\.id\('tray\.plan\.edit'\)/);

  const clientSrc = readEts('models/ClientModel.ets');
  const storeSrc = readEts('models/ClientSessionStore.ets');
  const connectionSrc = readEts('models/ClientConnectionController.ets');
  assert.match(storeSrc, /parseConversationTrayRecord\(/);
  assert.match(storeSrc, /acceptConversationTrayRecord\(/);
  assert.match(storeSrc, /reconcileOptimisticArchiveSnapshot\(/);
  assert.match(connectionSrc, /type === 'assistant_tray' \|\| type === 'conversation_tray'/);
  assert.match(connectionSrc, /!eventManager \|\| eventManager === this\.model\.profile\.manager/);
  assert.match(clientSrc, /supportsAssistantTray\(\)/);
});

test('Wave43D Area 2: Tab order #26012, Peer pan sign guard, Narrow fullscreen #25741, and Sidebar/Labs wiring', async () => {
  const stripSwipe = await import('../entry/src/main/ets/core/AssistantStripSwipe.ts');
  const phoneNav = await import('../entry/src/main/ets/models/PhoneNavigation.ets');
  const routeState = await import('../entry/src/main/ets/core/ShellRouteState.ts');
  const sidebarNav = await import('../entry/src/main/ets/core/SidebarNavigation.ts');
  const labsSettings = await import('../entry/src/main/ets/core/LabsSettings.ts');
  const dueBuckets = await import('../entry/src/main/ets/core/TodoDueBuckets.ts');

  // #26012: Assistant slot 0, Agents slot 1 in BOTH 'tabs' and 'separate'
  assert.equal(stripSwipe.stripSlotForPlace('tabs', 2, 0), 0);
  assert.equal(stripSwipe.stripSlotForPlace('tabs', 2, 1), 1);
  assert.equal(stripSwipe.stripPlaceForSlot('tabs', 2, 0), 0);
  assert.equal(stripSwipe.stripPlaceForSlot('tabs', 2, 1), 1);
  assert.equal(stripSwipe.stripPlaceForSlot('tabs', 2, 2), null);

  assert.equal(phoneNav.phonePanIntent(0, true, false, 200, 200, 390, 840, -20, 0, { navigationMode: 'tabs', moreShown: false }), 'agents');
  assert.equal(phoneNav.phonePanIntent(0, true, false, 200, 200, 390, 840, 20, 0, { navigationMode: 'tabs', moreShown: false }), '');
  assert.equal(phoneNav.phonePanIntent(1, true, false, 200, 200, 390, 840, 20, 0, { navigationMode: 'tabs', moreShown: false }), 'persona');
  assert.equal(phoneNav.phonePanIntent(1, true, false, 200, 200, 390, 840, -20, 0, { navigationMode: 'tabs', moreShown: false }), 'more');

  // Wave 42C pan review note: reversing back past dx = 0 with opposite velocity must not finish peer pan
  assert.equal(phoneNav.completesPhonePeerPan('agents', -240, -100, 390), true);
  assert.equal(phoneNav.completesPhonePeerPan('agents', -30, -500, 390), true);
  assert.equal(phoneNav.completesPhonePeerPan('agents', 20, 600, 390), false);
  assert.equal(phoneNav.completesPhonePeerPan('persona', 240, 100, 390), true);
  assert.equal(phoneNav.completesPhonePeerPan('persona', -20, -600, 390), false);
  assert.equal(phoneNav.completesPhonePeerPan('more', -240, -100, 390), false);

  // #25741: narrow sidebar fullscreen toggle visibility
  assert.equal(routeState.shouldShowNarrowSidebarFullscreen(false, false), true);
  assert.equal(routeState.shouldShowNarrowSidebarFullscreen(true, false), false);
  assert.equal(routeState.shouldShowNarrowSidebarFullscreen(false, true), false);

  // Sidebar derived row wrapper
  const convRows = [
    { id: 'c1', derived: false, kind: 'conversation' },
    { id: 'd1', derived: true, kind: 'derived' }
  ];
  assert.deepEqual(
    sidebarNav.filterSidebarConversationRows(convRows, false, (r) => r.derived, (r) => r.kind, (r) => r.id).map((r) => r.id),
    ['c1']
  );
  assert.deepEqual(
    sidebarNav.filterSidebarConversationRows(convRows, true, (r) => r.derived, (r) => r.kind, (r) => r.id).map((r) => r.id),
    ['c1', 'd1']
  );

  // Labs legacy redirect helper
  assert.equal(labsSettings.resolveSettingsRouteTarget('task-workspace#workspace-naming'), 'assistant');
  assert.equal(labsSettings.resolveSettingsRouteTarget('?tab=task-workspace#workspace-preference'), 'assistant');
  assert.equal(labsSettings.resolveSettingsRouteTarget('notifications'), 'notifications');

  // Index.ets live callers + strict line budget < 7450
  const indexSrc = readEts('pages/Index.ets');
  const indexLines = indexSrc.split('\n').length;
  assert.ok(indexLines < 7450, `Index.ets line count ${indexLines} must stay < 7450`);
  const phone = readEts('models/ShellPhoneNavigation.ets');
  assert.match(indexSrc, /this\.phone\.endPhonePan\(event\.offsetX,event\.velocityX\)/);
  assert.match(phone, /completesPhonePeerPan\(/);
  assert.match(indexSrc, /shouldShowNarrowSidebarFullscreen\(/);
  assert.match(indexSrc, /environment\.setComputerImmersive\(/);
  assert.match(indexSrc, /spaces\.narrow_fullscreen/);
  assert.match(indexSrc, /filterSidebarConversationRows\(/);
  assert.match(readEts('models/ShellRoutes.ets'), /resolveSettingsRouteTarget\(/);
  assert.match(readEts('models/ShellWorkstation.ets'), /if \(plan\.clearNarrowFullscreen\)[^]*?this\.host\.clearNarrowFullscreen\(\)/);
  assert.match(indexSrc, /clearNarrowFullscreen: \(\): void => \{ this\.narrowFullscreen = false; this\.environment\.setComputerImmersive\(false\)/);
  assert.match(readEts('core/TriFoldCockpit.ts'), /clearNarrowFullscreen:\s*input\.nextWide\s*&&\s*input\.narrowFullscreen/);
  assert.match(indexSrc + '\n' + readEts('pages/IndexRouteHelpers.ets'), /type === 'conversation_deleted'/);
  assert.match(indexSrc, /\.accessibilityText\(tr\(this\.narrowFullscreen \? 'sidebar_exit_fullscreen' : 'sidebar_enter_fullscreen'\)\)\.onClick\(\(\) => this\.toggleNarrowFullscreen\(scope\)\)\.id\('spaces\.narrow_fullscreen'\)/);
  assert.doesNotMatch(indexSrc + '\n' + phone, /this\.(?:host\.)?look\?\.phoneNavigation === 'tabs' \? 1 : -1/);

  // ClientModel viewKey per-device filter keys
  const clientSrc = readEts('models/ClientModel.ets');
  assert.match(clientSrc, /'tasks\.filter'/);
  assert.match(clientSrc, /'personalTodos\.filter'/);
  assert.match(clientSrc, /'personal\.todos\.filter\.v1'/);
  assert.equal(dueBuckets.CORE_TASKS_FILTER_STORAGE_KEY, 'tasks.filter');
  assert.equal(dueBuckets.PERSONAL_TODOS_FILTER_STORAGE_KEY, 'personalTodos.filter');
});

test('Wave43D Area 3: Blocked claude_bg archive/delete (#26069), optimistic archive, PinnedProgressCard, TodoWorkspace & #25989', async () => {
  const archiveMod = await import('../entry/src/main/ets/models/SessionArchive.ets');
  const { ResourceRow } = await import('../entry/src/main/ets/models/Wire.ets');

  const unanswerable = {
    source_kind: 'claude_bg',
    status: 'blocked',
    pending_interactions: 0,
    capabilities: { terminal: false, approve: false }
  };
  assert.equal(archiveMod.isUnanswerableClaudeBg(unanswerable), true);
  assert.equal(archiveMod.isSessionArchiveBusy(unanswerable), false);
  assert.equal(archiveMod.canArchiveSessionRecord(unanswerable), true);
  assert.equal(archiveMod.canDeleteSessionRecord(unanswerable), true);
  // closeBusy stays strict for blocked/needs_you (#26069)
  assert.equal(archiveMod.isSessionCloseBusy(unanswerable), true);

  // Negative cases (including starting & state === 'working' parity with proto/session_deleted.go:12)
  assert.equal(archiveMod.isUnanswerableClaudeBg({ ...unanswerable, capabilities: { terminal: true } }), false);
  assert.equal(archiveMod.isUnanswerableClaudeBg({ ...unanswerable, starting: true }), false);
  assert.equal(archiveMod.isUnanswerableClaudeBg({ ...unanswerable, state: 'working' }), false);
  assert.equal(archiveMod.canDeleteSessionRecord({ ...unanswerable, capabilities: { approve: true } }), false);
  assert.equal(archiveMod.canArchiveSessionRecord({ ...unanswerable, pending_interactions: 1 }), false);
  assert.equal(archiveMod.canArchiveSessionRecord({ ...unanswerable, source_kind: 'claude' }), false);
  assert.equal(archiveMod.canArchiveSessionRecord({ ...unanswerable, running_subagents: 1 }), false);

  // Optimistic archived state matching store-archive-optimistic.test.ts
  const r1 = ResourceRow.from({ id: 'c1', session_id: 'c1', machine_id: 'hub', title: 'Chat' }, 'session');
  const r2 = ResourceRow.from({ id: 'c2', session_id: 'c2', machine_id: 'other', title: 'Other' }, 'session');
  const archOn = archiveMod.applyOptimisticArchivedToRows([r1, r2], 'hub', 'c1', true);
  assert.equal(archOn.changed, true);
  assert.equal(archOn.rows[0].data().archived, true);
  assert.equal(archOn.rows[1].data().archived, undefined);
  const archOff = archiveMod.applyOptimisticArchivedToRows(archOn.rows, 'hub', 'c1', false);
  assert.equal(archOff.changed, true);
  assert.equal(archOff.rows[0].data().archived, false);
  const noop = archiveMod.applyOptimisticArchivedToRows(archOff.rows, 'hub', 'missing', true);
  assert.equal(noop.changed, false);

  const clientSrc = readEts('models/ClientModel.ets');
  const storeSrc = readEts('models/ClientSessionStore.ets');
  assert.match(clientSrc, /setConversationArchived\(/);
  assert.match(storeSrc, /applyOptimisticArchiveState\(/);
  assert.match(storeSrc, /reconcileOptimisticArchiveSnapshot\(/);
  assert.match(clientSrc, /canDeleteSessionRow\(/);
  assert.doesNotMatch([clientSrc, storeSrc, readEts('models/ClientConnectionController.ets')].join('\n'), /isUnanswerableClaudeBgRow/);

  // Optimistic archive/unarchive across ArchivedConversationsSheet, AutoConversationsSheet, AllChatActions & AgentWorkspace
  const archivedSheetSrc = readEts('components/ArchivedConversationsSheet.ets');
  assert.match(archivedSheetSrc, /setConversationArchived\?\.\(row\.machine,\s*id,\s*false\)/);
  assert.match(archivedSheetSrc, /setConversationArchived\?\.\(row\.machine,\s*id,\s*true\)/);
  const autoSheetSrc = readEts('components/AutoConversationsSheet.ets');
  assert.match(autoSheetSrc, /setConversationArchived\?\.\(row\.machine,\s*sid,\s*true\)/);
  assert.match(autoSheetSrc, /setConversationArchived\?\.\(row\.machine,\s*sid,\s*false\)/);
  const allActionsSrc = readEts('models/AllChatActions.ets');
  assert.match(allActionsSrc, /setConversationArchived\?\.\(target\.machine,target\.session,true\)/);
  assert.match(allActionsSrc, /setConversationArchived\?\.\(target\.machine,target\.session,false\)/);
  const agentWsSrc = readEts('models/AgentWorkspace.ets');
  assert.match(agentWsSrc, /this\.client\.canDeleteSessionRow\(row\)/);
  assert.doesNotMatch(agentWsSrc, /isUnanswerableClaudeBgRow/);

  // AgentWorkspace: blocked headless claude_bg session cannot close (no terminal pane), but CAN delete (#26069)
  const { AgentWorkspace } = await import('../entry/src/main/ets/models/AgentWorkspace.ets');
  const ws = new AgentWorkspace();
  const bgRow = ResourceRow.from({
    session_id: 'bg-1',
    machine_id: 'm1',
    manager: 'work',
    source_kind: 'claude_bg',
    agent: 'claude_bg',
    status: 'blocked',
    pending_interactions: 0,
    capabilities: { read: true }
  }, 'session');
  bgRow.group = 'hub-1';
  const termRow = ResourceRow.from({
    session_id: 'term-1',
    machine_id: 'm1',
    manager: 'work',
    source_kind: 'claude',
    agent: 'claude',
    status: 'idle',
    capabilities: { terminal: true }
  }, 'session');
  termRow.group = 'hub-1';
  const m1 = ResourceRow.from({ id: 'm1', manager: 'work', name: 'M1', online: true, trust: 'personal' }, 'machine');
  const wsClient = {
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'work' },
    machines: [m1],
    sessions: [bgRow, termRow],
    canDeleteSessionRow: archiveMod.canDeleteSessionRecord
  };
  wsClient.directoryOwnerFor = () => wsClient;
  ws.client = wsClient;
  ws.sourceRows = [bgRow, termRow];
  assert.equal(ws.canClose(termRow), true, 'control check: terminal session canClose works');
  assert.equal(ws.canClose(bgRow), false, 'headless claude_bg has no terminal pane so canClose must stay false');
  assert.equal(ws.canDelete(bgRow), true, 'unanswerable blocked claude_bg unlocks canDelete via ClientModel.canDeleteSessionRow');

  // PinnedProgressCard live wiring + TodoWorkspace projectPersonalDueSections + #25989 alignment
  const pinnedSrc = readEts('components/PinnedProgressCard.ets');
  assert.match(pinnedSrc, /collectProgressUndoActions/);
  assert.match(pinnedSrc, /hasProgressSortButton/);
  assert.match(pinnedSrc, /isProgressConfirmSorting/);
  assert.match(pinnedSrc, /export struct PinnedProgressActionStrip/);
  assert.doesNotMatch(pinnedSrc, /onProgressAction/);
  assert.match(pinnedSrc, /\.accessibilityText\(tr\('progress_sort_button'\)\)/);
  assert.match(pinnedSrc, /\.accessibilityText\(action\.title \|\| tr\('progress_undo_action'\)\)/);

  const cardsSrc = readEts('components/AssistantTrayPanel.ets');
  assert.match(cardsSrc, /PinnedProgressActionStrip\(/);

  const todoWsSrc = readEts('models/TodoWorkspace.ets');
  assert.match(todoWsSrc, /projectPersonalDueSections\(/);
  assert.match(todoWsSrc, /groups\.length > 0 && groups\.every/);

  const todoPageSrc = readEts('components/TodoWorkspacePage.ets');
  assert.match(todoPageSrc, /\.padding\(\{left:57,right:this\.phoneList && !this\.hubMode\(\) \? 20 : 14\}\)/);
  assert.match(todoPageSrc, /effectiveGroup\(\) === 'direction' \? 14 : 8/);
});

test('Wave43D Area 4: BotMux timestamp wiring + remaining 5.8 TimeRule call sites + hygiene/locale gates', async () => {
  const watchesCore = await import('../entry/src/main/ets/core/AssistantWatches.ts');
  const now = Date.parse('2026-12-04T19:30:00Z');
  const trMap = {
    assistant_watches_never_matched: 'Not matched yet',
    assistant_watches_last_matched: 'Last matched {when}',
    assistant_watches_match_count: '{count} matches'
  };
  const trFn = (k) => trMap[k] || k;
  assert.equal(
    watchesCore.formatWatchLastMatchedLine({ last_triggered_at: '2026-12-04T19:20:00Z', trigger_count: 2 }, trFn, now, 'en-US'),
    'Last matched 10 minutes ago · 2 matches'
  );
  assert.equal(
    watchesCore.formatWatchLastMatchedLine({ last_triggered_at: '2001-01-01T00:00:00Z', trigger_count: 1 }, trFn, now, 'en-US'),
    'Not matched yet'
  );

  const convSrc = readEts('components/Conversation.ets');
  const convLines = convSrc.split('\n').length;
  assert.ok(convLines < 7050, `Conversation.ets line count ${convLines} must stay < 7050`);
  const rowSrc = readEts('components/ConversationMessageRow.ets');
  assert.doesNotMatch(convSrc, /BotmuxMessagesView\(/);
  const botmuxCalls = rowSrc.match(/BotmuxMessagesView\(\{[\s\S]*?\}\)/g) || [];
  assert.equal(botmuxCalls.length, 2, 'Expected exactly 2 BotmuxMessagesView callsites in ConversationMessageRow.ets');
  for (const call of botmuxCalls) {
    assert.match(call, /\bat:/);
    assert.match(call, /\blocale:/);
  }
  const convWorkSrc = readEts('components/ConversationWork.ets');
  assert.equal(convWorkSrc.includes("id('chat.provider.retry')"), true);
  assert.equal((convSrc + rowSrc).includes("id('chat.provider.retry')"), false);

  const ownedTimeFiles = [
    'components/AssistantBriefCard.ets',
    'components/AutoConversationsSheet.ets',
    'components/HealthConversationHistory.ets',
    'components/PhoneBackgroundActivity.ets',
    'components/PhoneTodoDetailForm.ets',
    'components/SessionTools.ets',
    'components/TodoWorkspacePage.ets',
    'core/AssistantWatches.ts',
    'models/AssistantRecentChats.ets'
  ];
  for (const rel of ownedTimeFiles) {
    const src = readEts(rel);
    assert.doesNotMatch(src, /\brelativeActivityDate\b/, `${rel} must replace relativeActivityDate`);
    assert.match(src, /\bphoneWhenText\b/, `${rel} must call phoneWhenText`);
  }

  // Zero hex literals & zero JSON.stringify ForEach keys across owned touched files
  const ownedUiFiles = [
    'models/AssistantFeed.ets',
    'models/AssistantFeedActions.ets',
    'models/AssistantPlanController.ets',
    'models/AssistantTodoController.ets',
    'components/AssistantCards.ets',
    'components/AssistantApprovalCard.ets',
    'components/AssistantPlanCard.ets',
    'components/AssistantTrayPanel.ets',
    'components/AssistantTaskBoard.ets',
    'models/ClientModel.ets',
    'models/SessionArchive.ets',
    'components/Conversation.ets',
    'components/ConversationMessageRow.ets',
    'components/ConversationStreamOverlay.ets',
    'models/ConversationMessages.ets',
    'pages/Index.ets',
    'models/TodoWorkspace.ets',
    'components/TodoWorkspacePage.ets',
    'components/PinnedProgressCard.ets',
    'core/SidebarNavigation.ts',
    'core/LabsSettings.ts',
    'models/PhoneNavigation.ets',
    'core/AssistantStripSwipe.ts',
    'core/ShellRouteState.ts',
    ...ownedTimeFiles
  ];
  for (const rel of ownedUiFiles) {
    const src = readEts(rel);
    assert.equal(/["']#[0-9a-fA-F]{3,8}\b["']/.test(src), false, `${rel} must not contain raw hex color literals`);
    const forEachBlocks = src.match(/ForEach\([\s\S]{0,600}?\)\s*$/gm) || [];
    for (const block of forEachBlocks) {
      assert.equal(/JSON\.stringify/.test(block), false, `${rel} must not use JSON.stringify in ForEach key`);
    }
  }

  // 4-locale wave43d_tray_wiring_nav.json parity, zero collisions, and zero unused keys
  const baseObj = readResource('base', 'wave43d_tray_wiring_nav.json');
  const baseKeys = baseObj.string.map((e) => e.name);
  assert.ok(baseKeys.length > 0);
  const allOtherKeys = new Set();
  for (const file of readdirSync(resolve(resRoot, 'base/element'))) {
    if (!file.endsWith('.json') || file === 'wave43d_tray_wiring_nav.json' || file === 'color.json' || file === 'float.json') continue;
    const data = readResource('base', file);
    if (Array.isArray(data.string)) {
      for (const entry of data.string) allOtherKeys.add(entry.name);
    }
  }
  const allCode = ownedUiFiles.map(readEts).join('\n');
  for (const key of baseKeys) {
    assert.equal(allOtherKeys.has(key), false, `Duplicate resource key ${key} in base/element`);
    assert.ok(allCode.includes(key), `Unused resource key ${key} in wave43d_tray_wiring_nav.json`);
  }

  const placeholderSig = (val) => [...(val.match(/\{[a-zA-Z0-9_]+\}/g) || [])].sort().join(',');
  for (const locale of LOCALES) {
    const obj = readResource(locale, 'wave43d_tray_wiring_nav.json');
    const names = obj.string.map((e) => e.name);
    assert.deepEqual(names, baseKeys, `Key parity mismatch for ${locale}/wave43d_tray_wiring_nav.json`);
    for (let i = 0; i < obj.string.length; i++) {
      assert.ok(obj.string[i].value.trim().length > 0, `Empty value for ${locale}/${obj.string[i].name}`);
      assert.equal(
        placeholderSig(obj.string[i].value),
        placeholderSig(baseObj.string[i].value),
        `Placeholder mismatch for ${locale}/${obj.string[i].name}`
      );
    }
  }
});
