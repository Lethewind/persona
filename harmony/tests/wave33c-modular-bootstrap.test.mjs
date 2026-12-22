import test from 'node:test';
import assert from 'node:assert/strict';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const testDir = dirname(fileURLToPath(import.meta.url));
const etsRoot = resolve(testDir, '../entry/src/main/ets');
const readEts = (rel) => readFileSync(resolve(etsRoot, rel), 'utf8');

registerHooks({
  load(url, context, next) {
    if (url.endsWith('.ets')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned) };
    }
    return next(url, context);
  }
});

const bootstrap = await import('../entry/src/main/ets/models/ClientBootstrap.ets');
const routeState = await import('../entry/src/main/ets/core/ShellRouteState.ts');

test('ClientBootstrap executes Phase 1 store open sequentially then fans out all 5 Phase 2 I/O tasks in one parallel wave', async () => {
  const events = [];
  let inFlight = 0;
  let maxConcurrent = 0;
  const gates = [];
  let openDone = false;

  const makeGate = (name, value, delayMs = 0) => () => {
    assert.equal(openDone, true, `${name} must wait until openStore() completes`);
    events.push(`start:${name}`);
    inFlight++;
    maxConcurrent = Math.max(maxConcurrent, inFlight);
    return new Promise((resolveTask) => {
      gates.push(() => {
        setTimeout(() => {
          inFlight--;
          events.push(`end:${name}`);
          resolveTask(value);
        }, delayMs);
      });
    });
  };

  let clock = 100;
  const runPromise = bootstrap.executeColdStartStages({
    openStore: async () => {
      events.push('start:open');
      clock += 12;
      openDone = true;
      events.push('end:open');
    },
    warmBackgroundCaches: () => {
      assert.equal(openDone, true, 'warmBackgroundCaches runs after openStore');
      events.push('warm:caches');
    },
    readQuestionCardHeight: makeGate('questionCardHeight', '0.45'),
    readPreferences: makeGate('preferences', '{"appearance":2,"style":"beautiful","alerts":false,"language":"en-US"}'),
    initializeNotifications: makeGate('notifications', undefined),
    readProfiles: makeGate('profiles', '{"active":"hub-1","profiles":[]}'),
    restoreCleanup: makeGate('restoreCleanup', undefined),
    nowMs: () => clock
  });

  // Allow microtasks to enter Phase 2 and start all 5 concurrent tasks before releasing any gate.
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(gates.length, 5, 'all 5 Phase 2 tasks must start concurrently before any settles');
  assert.equal(maxConcurrent, 5, 'Phase 2 peak concurrency must be 5');
  assert.deepEqual(events.slice(0, 3), ['start:open', 'end:open', 'warm:caches']);

  clock += 18;
  for (const release of gates) release();
  const res = await runPromise;

  assert.equal(res.questionCardHeight, '0.45');
  assert.equal(res.preferencesRaw.includes('"beautiful"'), true);
  assert.equal(res.profilesRaw.includes('"hub-1"'), true);
  assert.equal(res.openMs, 12);
  assert.equal(res.parallelStageMs, 18);
  assert.deepEqual(res.failedTasks, []);
});

test('ClientBootstrap parallel stage cuts simulated I/O wait time vs sequential sum and propagates openStore failure', async () => {
  const delay = (ms, value) => new Promise((r) => setTimeout(() => r(value), ms));
  const t0 = Date.now();
  const res = await bootstrap.executeColdStartStages({
    openStore: () => delay(15, undefined),
    readQuestionCardHeight: () => delay(40, '0.5'),
    readPreferences: () => delay(40, '{}'),
    initializeNotifications: () => delay(40, undefined),
    readProfiles: () => delay(40, '{"profiles":[]}'),
    restoreCleanup: () => delay(40, undefined)
  });
  const elapsed = Date.now() - t0;
  // Sequential would be >= 15 + 200 = 215ms; parallel stage should finish around ~55ms (well below 150ms).
  assert.ok(elapsed < 160, `expected parallel bootstrap < 160ms, got ${elapsed}ms`);
  assert.ok(res.parallelStageMs >= 30 && res.parallelStageMs < 140, `unexpected parallelStageMs=${res.parallelStageMs}`);

  let phase2Started = false;
  await assert.rejects(
    bootstrap.executeColdStartStages({
      openStore: async () => { throw new Error('rdb_open_failed'); },
      readQuestionCardHeight: async () => { phase2Started = true; return ''; },
      readPreferences: async () => { phase2Started = true; return ''; },
      initializeNotifications: async () => { phase2Started = true; },
      readProfiles: async () => { phase2Started = true; return ''; },
      restoreCleanup: async () => { phase2Started = true; }
    }),
    /rdb_open_failed/
  );
  assert.equal(phase2Started, false);
});

test('ClientBootstrap tolerates individual Phase 2 task rejections with exact fallback defaults and records failedTasks metrics', async () => {
  const partial = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => { throw new Error('height_read_err'); },
    readPreferences: async () => '{"appearance":1,"language":"zh-CN"}',
    initializeNotifications: async () => { throw new Error('notif_init_err'); },
    readProfiles: async () => '{"active":"h2","profiles":[{"id":"h2","name":"Hub 2","baseUrl":"https://h2.local"}]}',
    restoreCleanup: async () => { throw new Error('cleanup_corrupt'); }
  });
  assert.equal(partial.questionCardHeight, '');
  assert.equal(partial.preferencesRaw, '{"appearance":1,"language":"zh-CN"}');
  assert.ok(partial.profilesRaw.includes('"h2"'));
  assert.deepEqual(partial.failedTasks, ['questionCardHeight', 'notifications', 'restoreCleanup']);

  const allFailed = await bootstrap.executeColdStartStages({
    openStore: async () => {},
    readQuestionCardHeight: async () => { throw new Error('e1'); },
    readPreferences: async () => { throw new Error('e2'); },
    initializeNotifications: async () => { throw new Error('e3'); },
    readProfiles: async () => { throw new Error('e4'); },
    restoreCleanup: async () => { throw new Error('e5'); }
  });
  assert.equal(allFailed.questionCardHeight, '');
  assert.equal(allFailed.preferencesRaw, '');
  assert.equal(allFailed.profilesRaw, '');
  assert.deepEqual(allFailed.failedTasks, ['questionCardHeight', 'preferences', 'notifications', 'profiles', 'restoreCleanup']);

  const empty = bootstrap.emptyColdStartMetrics();
  assert.deepEqual(empty, { openMs: 0, parallelStageMs: 0, profileSelectMs: 0, totalMs: 0, failedTasks: [] });
  const metrics = bootstrap.finalizeColdStartMetrics(10.6, 18.2, 4.4, 33.2, ['notifications']);
  assert.deepEqual(metrics, { openMs: 11, parallelStageMs: 18, profileSelectMs: 4, totalMs: 33, failedTasks: ['notifications'] });
  assert.equal(bootstrap.formatColdStartMetricsSummary(metrics), '11ms + 18ms + 4ms = 33ms (notifications)');
  assert.equal(
    bootstrap.formatColdStartMetricsSummary(bootstrap.finalizeColdStartMetrics(5, 12, 3, 20, [])),
    '5ms + 12ms + 3ms = 20ms'
  );
});

test('ShellRouteState pure transitions cover overlays, sheets, viewport insets, fold panes, and route/settings titles', () => {
  const baseFlags = {
    phoneSettingsShown: false,
    activityVisible: false,
    readerShown: false,
    directionPermissionsVisible: false,
    spacesShown: false,
    showSheet: false,
    chatSearchShown: false,
    quickPaletteOpen: false,
    shortcutHudOpen: false,
    agentSearching: false,
    projectSearching: false,
    chatForwardChoosing: false,
    starredSheetShown: false,
    exportSheetShown: false,
    archivedSheetShown: false,
    standingAuthSheetShown: false,
    fullSearchSheetShown: false,
    autoChatsSheetShown: false,
    spacesSheetShown: false,
    directionsSheetShown: false,
    notificationsSheetShown: false,
    weeklyReviewSheetShown: false,
    urgentCallOverlayVisible: false,
    pushInterceptsSheetShown: false,
    ownerApprovalSheetShown: false,
    storageUsageSheetShown: false,
    topicsSheetShown: false,
    closeSpaceSheetOpen: false,
    tokenUsageOpen: false,
    navigationOrderSheetShown: false,
    chatTitleMenuVisible: false,
    chatBodyMenuVisible: false,
    moduleMenuShown: false,
    messageLiftActive: false
  };

  assert.equal(routeState.hasAnyShellOverlayOpen(baseFlags), false);
  assert.equal(routeState.hasCompetingShellModalOverlay(baseFlags), false);

  // Quick palette & search block shell edge-pan without blocking quick-palette modal checks.
  assert.equal(routeState.hasAnyShellOverlayOpen({ ...baseFlags, quickPaletteOpen: true }), true);
  assert.equal(routeState.hasCompetingShellModalOverlay({ ...baseFlags, quickPaletteOpen: true }), false);
  assert.equal(routeState.hasAnyShellOverlayOpen({ ...baseFlags, chatSearchShown: true }), true);
  assert.equal(routeState.hasCompetingShellModalOverlay({ ...baseFlags, chatSearchShown: true }), false);
  assert.equal(routeState.hasCompetingShellModalOverlay({ ...baseFlags, spacesShown: true }), true);
  assert.equal(routeState.hasCompetingShellModalOverlay({ ...baseFlags, urgentCallOverlayVisible: true }), true);

  // Sheet title & custom header math
  assert.equal(routeState.isCompactPairingSheet('connect', false), true);
  assert.equal(routeState.isCompactPairingSheet('connect', true), false);
  assert.equal(routeState.usesCustomSheetHeader('connect', false), true);
  assert.equal(routeState.usesCustomSheetHeader('connect', true), false);
  assert.equal(routeState.usesCustomSheetHeader('newagent', true), true);
  assert.equal(routeState.usesCustomSheetHeader('tour', true), true);
  assert.equal(routeState.resolveSheetTitleKey('tour'), 'hub_tour_title');
  assert.equal(routeState.resolveSheetTitleKey('hub'), 'hub');
  assert.equal(routeState.resolveSheetTitleKey('newagent'), 'new_agent');
  assert.equal(routeState.resolveSheetTitleKey('connect'), 'welcome');

  // Viewport & inset math
  assert.equal(routeState.isFullHeightPhoneViewport(true, false, 390, 844), true);
  assert.equal(routeState.isFullHeightPhoneViewport(true, true, 390, 844), false);
  assert.equal(routeState.isFullHeightPhoneViewport(true, false, 840, 800), false);
  assert.equal(routeState.computeCompactFormHeightVp(false, 844, 38, 46), undefined);
  assert.equal(routeState.computeCompactFormHeightVp(true, 844, 44, 46), 844 - 52);
  assert.equal(routeState.computeCompactNavigationInsetVp(true, true, 100, 30, 46), 16);
  assert.equal(routeState.computeCompactNavigationInsetVp(false, true, 100, 30, 46), 0);
  assert.equal(routeState.computeToastBottomOffsetVp(260, 0), 16);
  assert.equal(routeState.computeToastBottomOffsetVp(0, 28), 102);

  // Pane, rail, and posture math
  assert.equal(routeState.resolvePeerIndex(1), 1);
  assert.equal(routeState.resolvePeerIndex(4), 0);
  assert.equal(routeState.resolveCompactPeerIndex(4), 1);
  assert.equal(routeState.isWideShell(false, 'split'), true);
  assert.equal(routeState.isRailMode(true, true), true);
  assert.equal(routeState.isRailMode(false, true), false);
  assert.equal(routeState.shouldShowFoldInspector(true, true, true, false, false, true), true);
  assert.equal(routeState.shouldShowFoldInspector(true, true, true, true, false, true), false);
  assert.equal(routeState.isTriFoldPostureKind('trifold_angled'), true);
  assert.equal(routeState.resolveFoldPostureLabelKey('hover_tabletop', true), 'fold_posture_hover');
  assert.equal(routeState.computeEffectiveMasterWidthVp(true, 64, 312), 64);
  assert.equal(routeState.computeEffectiveMasterWidthVp(false, 64, 312), 312);

  // Header & title resolution
  assert.equal(routeState.isPhoneLargeTitle('', '', 0, true, 1, ''), true);
  assert.equal(routeState.isPhoneLargeTitle('resources', 'health', 1, false, 0, ''), true);
  assert.equal(routeState.compactHeaderUsesCanvas(true, 0, '', false), true);
  assert.equal(routeState.topScrimUsesCanvas('auto', true), true);
  assert.equal(routeState.isPhoneHeaderVisible(false, '', 1, true, false, false), false);
  assert.equal(routeState.buildChildRouteKey('session', '{"id":"1"}'), 'session:{"id":"1"}');
  assert.equal(routeState.resolveSettingsFamily('extension_catalog'), 'extensions');
  assert.equal(routeState.isAdminSettingsPage('managers'), true);
  assert.equal(routeState.isAdminSettingsPage('appearance'), false);
  assert.equal(routeState.resolveSettingsLabelKey('labs'), 'labs_title');
  assert.equal(routeState.resolveStaticDestinationTitleKey('computer', '', true, '', ''), 'computer_screen_open');
  assert.equal(routeState.resolveStaticDestinationTitleKey('resources', 'health', false, '', ''), 'phone_drawer_health');
  assert.equal(routeState.resolveStaticDestinationTitleKey('resources', 'health', true, '', ''), 'health_home_title');
  assert.equal(routeState.resolveStaticDestinationTitleKey('assistant', '', true, '', 'plan'), 'assistant_feed_plan');
  assert.equal(routeState.isListShortcutContextActiveForState(false, false, false, true, 'master', 'session', '', 0), true);
  assert.equal(routeState.isListShortcutContextActiveForState(true, false, false, true, 'master', 'session', '', 0), false);
});

test('Extracted ArkTS hosts preserve Z-order, UI IDs, reactivity, diagnostics wiring, and zero circular imports', () => {
  const overlaySrc = readEts('components/ShellOverlayHost.ets');
  const hoverSrc = readEts('components/ShellHoverDeck.ets');
  const voiceHostSrc = readEts('components/ConversationVoiceHost.ets');
  const indexSrc = readEts('pages/Index.ets');
  const convSrc = readEts('components/Conversation.ets');
  const clientSrc = readEts('models/ClientModel.ets');
  const settingsSrc = readEts('components/SettingsPage.ets');

  // 1. ShellOverlayHost exact Z-order (90 > 85 > 50 > 40 > 30 > 20) & all overlay layers
  const z20 = overlaySrc.indexOf('.zIndex(20)');
  const z30 = overlaySrc.indexOf('.zIndex(30)');
  const z40 = overlaySrc.indexOf('.zIndex(40)');
  const z50 = overlaySrc.indexOf('.zIndex(50)');
  const z85 = overlaySrc.indexOf('.zIndex(85)');
  const z90 = overlaySrc.indexOf('.zIndex(90)');
  assert.ok(z20 > 0 && z30 > z20 && z40 > z30 && z50 > z40 && z85 > z50 && z90 > z85, 'ShellOverlayHost must preserve exact Z-order');
  for (const sym of [
    'ClipboardOfferBanner(',
    'FloatingToastOverlay(',
    'ComputerScreenPipOverlay(',
    'PhoneMessageLiftHostLayer(',
    'CallReturnPill(',
    'ShortcutCheatSheetHud(',
    'UrgentCallScreen()'
  ]) {
    assert.ok(overlaySrc.includes(sym), `ShellOverlayHost missing ${sym}`);
  }

  // 2. ShellHoverDeck safety & IDs
  for (const id of [
    'fold.hover.deck',
    'fold.hover.live_status',
    'fold.hover.prev',
    'fold.hover.next',
    'fold.hover.approval.card',
    'fold.hover.approval.deny',
    'fold.hover.approval.approve',
    'fold.hover.approval.jump',
    'fold.hover.active_step',
    'fold.hover.files',
    'fold.hover.git',
    'fold.hover.terminal',
    'fold.hover.xiaoyi',
    'fold.hover.inspector'
  ]) {
    assert.ok(hoverSrc.includes(`'${id}'`), `ShellHoverDeck missing id('${id}')`);
  }
  assert.match(hoverSrc, /interactionOwnerApprovalPhrase/);
  assert.match(hoverSrc, /live\.raw !== expected\.raw/);

  // 3. ConversationVoiceHost reactivity, IDs, and Wave 31C onOpenVoiceSettings
  assert.match(voiceHostSrc, /@ObservedV2\s+export class ConversationVoiceCoordinator/);
  assert.match(voiceHostSrc, /@Trace talkMode: boolean = false;/);
  assert.match(voiceHostSrc, /@Monitor\('model\.selected', 'model\.profile'\)/);
  assert.doesNotMatch(voiceHostSrc, /@Monitor\('model\.selected', 'model\.profile', 'model\.connected'\)/);
  assert.match(voiceHostSrc, /cancelFieldHold\(\): void \{[\s\S]*this\.fieldHoldActive = false;[\s\S]*if \(wasFieldHold\)[\s\S]*this\.talkOverlayVisible = false;/);
  assert.match(convSrc, /this\.voiceHost\.canStartVoiceInChat\(this\.model\)/);
  assert.match(voiceHostSrc, /VoiceBar\(/);
  assert.match(voiceHostSrc, /ComposerTalkModeButton\(/);
  assert.match(voiceHostSrc, /ComposerTalkCapsuleButton\(/);
  assert.match(voiceHostSrc, /ComposerTalkFloatingBubble\(/);
  assert.match(voiceHostSrc, /PhoneDictationControl\(/);
  assert.match(voiceHostSrc, /id\('chat\.voice\.start'\)/);
  assert.match(voiceHostSrc, /onOpenVoiceSettings/);

  // 4. ClientModel & SettingsPage diagnostics wiring
  assert.match(readEts('models/ClientConnectionController.ets'), /executeColdStartStages\(/);
  assert.match(clientSrc, /@Trace bootstrapMetrics: ColdStartMetrics/);
  assert.match(clientSrc, /bootstrapDiagnosticsSummary\(\): string/);
  assert.match(settingsSrc, /id\('settings\.diagnostics\.bootstrap'\)/);

  // 5. Zero circular imports back into Index.ets / Conversation.ets / ClientModel.ets
  assert.doesNotMatch(overlaySrc, /pages\/Index/);
  assert.doesNotMatch(hoverSrc, /pages\/Index/);
  assert.doesNotMatch(voiceHostSrc, /Conversation['"]/);
  assert.doesNotMatch(readEts('models/ClientBootstrap.ets'), /ClientModel|@kit\./);
  assert.doesNotMatch(readEts('core/ShellRouteState.ts'), /@kit\.|pages\/Index/);

  // 6. Measurable line-count reduction in Index.ets & Conversation.ets
  assert.ok(indexSrc.split('\n').length < 7450, `Index.ets expected < 7450 lines, got ${indexSrc.split('\n').length}`);
  assert.ok(convSrc.split('\n').length < 7050, `Conversation.ets expected < 7050 lines, got ${convSrc.split('\n').length}`);
});
