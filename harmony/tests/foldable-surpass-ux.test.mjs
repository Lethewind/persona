import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import {
  FOLD_DISPLAY_MODE_FULL,
  FOLD_STATUS_FOLDED_WITH_SECOND_HALF_FOLDED,
  FOLD_STATUS_HALF_FOLDED,
  classifyFoldPosture,
  resolveFoldKeyboardShortcut,
  resolveFoldLayout
} from '../entry/src/main/ets/core/FoldPosture.ts';
import { buildQuickCommandGroups } from '../entry/src/main/ets/core/QuickCommandPalette.ts';

test('QuickCommandPalette sorts agents urgent-first, caps empty query at 6, and uses herdrTabName when enabled', () => {
  const sessions = [
    { id: 's-idle', title: 'Idle task', machineName: 'Mac Mini', state: 'idle' },
    { id: 's-unread', title: 'Organize notes', machineName: 'Mac Studio', state: 'unread' },
    { id: 's-work-1', title: 'Prepare changelog', machineName: 'Mac Studio', state: 'working' },
    {
      id: 's-needs-1',
      title: 'cli-release-audit',
      herdrTabName: 'Release Gate',
      machineName: 'Mac Studio',
      state: 'needs_you',
      keywords: ['ReleaseDesk', 'claude']
    },
    { id: 's-work-2', title: 'Build ArkTS', machineName: 'Build Box', state: 'working' },
    { id: 's-unread-2', title: 'Check diff', machineName: 'Mac Mini', state: 'unread' },
    { id: 's-idle-2', title: 'Extra idle', machineName: 'Mac Mini', state: 'idle' }
  ];

  const groups = buildQuickCommandGroups('', sessions, {
    useHerdrTabName: true,
    showWorkbench: true,
    showLiveView: true
  });

  assert.deepEqual(
    groups.map((g) => g.category),
    ['agents', 'workspaces', 'actions']
  );

  const agents = groups[0].entries;
  assert.equal(agents.length, 6);
  assert.equal(agents[0].id, 'agent:s-needs-1');
  assert.equal(agents[0].title, 'Release Gate');
  assert.equal(agents[1].tone, 'working');
  assert.equal(agents[2].tone, 'working');
  assert.equal(agents[3].tone, 'unread');
  assert.equal(agents[4].tone, 'unread');
  assert.equal(agents[5].tone, 'idle');

  // Filtering returns all matching entries case-insensitively across title, subtitle, machineName, keywords.
  const filtered = buildQuickCommandGroups('MAC MINI', sessions, { useHerdrTabName: false });
  assert.equal(filtered[0].category, 'agents');
  assert.equal(filtered[0].entries.length, 3);
  assert.ok(filtered[0].entries.some((e) => e.id === 'agent:s-idle-2'));

  // Filtering by original CLI title still finds herdr-renamed session.
  const byCli = buildQuickCommandGroups('cli-release-audit', sessions, { useHerdrTabName: true });
  assert.equal(byCli[0].entries[0].title, 'Release Gate');
});

test('QuickCommandPalette respects workspace visibility and workbench/LiveView flags', () => {
  const full = buildQuickCommandGroups('', [], {
    inboxVisible: true,
    todosVisible: true,
    showWorkbench: true,
    showLiveView: true
  });
  const wsIdsFull = full.find((g) => g.category === 'workspaces').entries.map((e) => e.id);
  assert.deepEqual(wsIdsFull, [
    'workspace:persona',
    'workspace:agents',
    'workspace:inbox',
    'workspace:todos',
    'workspace:knowledge',
    'workspace:health',
    'workspace:machines',
    'workspace:settings'
  ]);
  const actionIdsFull = full.find((g) => g.category === 'actions').entries.map((e) => e.id);
  assert.deepEqual(actionIdsFull, [
    'action:toggle_workbench',
    'action:workbench_code',
    'action:workbench_machines',
    'action:open_token_usage',
    'action:open_xiaoyi',
    'action:toggle_theme',
    'action:liveview_preview'
  ]);

  assert.ok(!buildQuickCommandGroups('', [], {}).flatMap(group => group.entries)
    .some(entry => entry.id === 'action:liveview_preview'));
  const hidden = buildQuickCommandGroups('', [], {
    inboxVisible: false,
    todosVisible: false,
    showWorkbench: false,
    showLiveView: false
  });
  const wsIdsHidden = hidden.find((g) => g.category === 'workspaces').entries.map((e) => e.id);
  assert.equal(wsIdsHidden.includes('workspace:inbox'), false);
  assert.equal(wsIdsHidden.includes('workspace:todos'), false);
  const actionIdsHidden = hidden.find((g) => g.category === 'actions').entries.map((e) => e.id);
  assert.deepEqual(actionIdsHidden, ['action:open_token_usage', 'action:open_xiaoyi', 'action:toggle_theme']);

  const compactActions = buildQuickCommandGroups('', [], {
    showWorkbench: true,
    showShortcuts: false
  }).find((g) => g.category === 'actions').entries;
  assert.equal(compactActions.some((e) => e.subtitle.includes('Ctrl/⌘')), false);
});

test('Smart book_half_open posture and Ctrl/Meta+K open_palette shortcut work cleanly alongside hover_tabletop', () => {
  assert.equal(
    classifyFoldPosture({
      widthClass: 'md',
      windowWidthVp: 707,
      isFoldable: true,
      foldStatus: FOLD_STATUS_HALF_FOLDED,
      foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
      nativeHoverAvailable: false
    }),
    'book_half_open'
  );

  assert.equal(
    classifyFoldPosture({
      widthClass: 'md',
      windowWidthVp: 707,
      windowHeightVp: 744,
      isFoldable: true,
      foldStatus: FOLD_STATUS_FOLDED_WITH_SECOND_HALF_FOLDED,
      foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
      nativeHoverAvailable: false
    }),
    'book_half_open'
  );

  // Horizontal hover crease still classifies as hover_tabletop.
  assert.equal(
    classifyFoldPosture({
      widthClass: 'md',
      windowWidthVp: 707,
      windowHeightVp: 773,
      isFoldable: true,
      foldStatus: FOLD_STATUS_HALF_FOLDED,
      foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
      nativeHoverAvailable: true
    }),
    'hover_tabletop'
  );

  const bookLayout = resolveFoldLayout({
    widthClass: 'md',
    windowWidthVp: 707,
    windowHeightVp: 773,
    isFoldable: true,
    foldStatus: FOLD_STATUS_HALF_FOLDED,
    foldDisplayMode: FOLD_DISPLAY_MODE_FULL,
    nativeHoverAvailable: false
  });
  assert.equal(bookLayout.posture, 'book_half_open');
  assert.equal(bookLayout.navigationMode, 'split');
  assert.equal(bookLayout.masterWidth, 339);
  assert.equal(bookLayout.isFoldableSplit, true);
  assert.equal(bookLayout.supportsInspector, true);
  assert.equal(bookLayout.hoverMode, false);
  assert.equal(bookLayout.cardColumns, 2);

  assert.equal(resolveFoldKeyboardShortcut('k', true, false), 'open_palette');
  assert.equal(resolveFoldKeyboardShortcut('K', true, true), 'open_palette');
  assert.equal(resolveFoldKeyboardShortcut('i', true, true), 'toggle_inspector');
  assert.equal(resolveFoldKeyboardShortcut('k', false, true), 'none');
});

test('QuickCommandSheet, FoldInspectorPanel, SessionTools, and Index wire stage-2 craft and polish cleanly', () => {
  const sheet = readFileSync(new URL('../entry/src/main/ets/components/QuickCommandSheet.ets', import.meta.url), 'utf8');
  const inspector = readFileSync(new URL('../entry/src/main/ets/components/FoldInspectorPanel.ets', import.meta.url), 'utf8');
  const tools = readFileSync(new URL('../entry/src/main/ets/components/SessionTools.ets', import.meta.url), 'utf8');
  const index = readFileSync(new URL('../entry/src/main/ets/pages/Index.ets', import.meta.url), 'utf8');
  const clientModel = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');

  // QuickCommandSheet Liquid Glass sheet & item IDs
  assert.match(sheet, /id\('quick\.palette\.search'\)/);
  assert.match(sheet, /id\('quick\.palette\.item\.' \+ entry\.id\)/);
  assert.match(sheet, /PhoneStyle\.cardRadius/);
  assert.match(sheet, /PhoneStyle\.cardBorder/);
  assert.match(sheet, /PhoneStyle\.cardElevation/);
  assert.match(sheet, /Haptics\.selection\(\)/);

  // FoldInspectorPanel: 2x2 workspace chip grid < 316vp, Demo interrupt enabled, Machines CPU/Load gauges
  assert.match(inspector, /useCompactChipGrid\(\)[\s\S]*< 316/);
  assert.match(inspector, /onAreaChange\(/);
  assert.match(inspector, /if \(this\.useCompactChipGrid\(\)\)[\s\S]*Column\(\{ space: 8 \}\)[\s\S]*Row\(\{ space: 8 \}\)[\s\S]*Row\(\{ space: 8 \}\)/);
  assert.doesNotMatch(inspector, /normalizedRowState\(row\) === 'working' && !this\.model\.demo/);
  assert.match(inspector, /canInterruptRow\(row: ResourceRow\)[\s\S]*owner\.canInterruptSession\(row\)/);
  assert.match(inspector, /if \(this\.canInterruptRow\(row\)\)[\s\S]*\.enabled\(this\.pendingInterruptKey !== row\.key\(\)\)/);
  assert.match(inspector, /machine_cpu_load/);
  assert.match(inspector, /fold\.workbench\.machine\.cpu\./);
  assert.match(inspector, /fold\.workbench\.machine\.load\./);

  // QuickCommandSheet: per-hub useHerdrTabName, single row.data() decode, and subtitle in ForEach key
  assert.match(sheet, /this\.model\.directoryOwnerFor\(row\)\?\.useHerdrTabName \?\? this\.model\.useHerdrTabName/);
  assert.equal((sheet.match(/row\.data\(\)/g) || []).length, 1);
  assert.match(sheet, /entry\.id \+ ':' \+ entry\.title \+ ':' \+ entry\.subtitle/);
  assert.match(sheet, /@Param autoFocus: boolean = false;/);
  assert.match(sheet, /\.defaultFocus\(this\.autoFocus\)/);
  assert.match(sheet, /\.align\(Alignment\.TopStart\)/);
  assert.match(sheet, /group\.entries\.map\(/);

  // SessionTools: two-tier non-clipping header in isCompactPane
  assert.match(tools, /if \(this\.isCompactPane\)/);
  assert.match(tools, /compactFolderBreadcrumbBar\(/);
  assert.match(tools, /TextOverflow\.Ellipsis/);
  assert.match(tools, /TextAlign\.Start/);
  assert.match(tools, /file_crumb_session/);

  // Index: shell.quick.palette, Ctrl/Meta+K, modal collision guard, synced theme toggle, scoped interrupt, book_half_open
  assert.match(readFileSync(new URL('../entry/src/main/ets/models/ShellRoutes.ets', import.meta.url), 'utf8'), /@Trace quickPaletteOpen: boolean = false;/);
  assert.match(index, /@Local private workbenchInterruptKey: string = '';/);
  assert.match(index, /hasCompetingModalOverlay\(\)[\s\S]*phoneSettingsShown[\s\S]*activityVisible[\s\S]*readerShown[\s\S]*directionPermissionsVisible[\s\S]*spacesShown[\s\S]*showSheet[\s\S]*chatForward\.isChoosing/);
  assert.match(index, /openQuickPalette\(\)[\s\S]*hasCompetingModalOverlay\(\)[\s\S]*chatSearchShown/);
  const phone = readFileSync(new URL('../entry/src/main/ets/models/ShellPhoneNavigation.ets', import.meta.url), 'utf8');
  assert.match(index, /this\.phone\.startPhonePan\(event\)/);
  assert.match(phone, /startPhonePan[\s\S]*this\.host\.overlayOpen\(\)/);
  assert.match(index, /overlayOpen:\s*\(\): boolean => this\.anyOverlayOpen\(\)[\s\S]*quickPaletteOpen:\s*this\.quickPaletteOpen/);
  assert.match(phone, /peerSegmentWidth\(\)[\s\S]*chromeBudget[\s\S]*paletteReserve[\s\S]*topicsReserve/);
  const workstation = readFileSync(new URL('../entry/src/main/ets/models/ShellWorkstation.ets', import.meta.url), 'utf8');
  assert.match(workstation, /resolveFoldKeyboardShortcut\(/);
  assert.match(workstation, /action === 'open_palette'/);
  assert.match(index, /id\('shell\.quick\.palette'\)/);
  assert.match(readFileSync(new URL('../entry/src/main/ets/components/ShellModalSheetsHost.ets', import.meta.url), 'utf8'), /SheetType\.CENTER/);
  assert.match(index, /SheetSize\.LARGE/);
  assert.match(index, /autoFocus:\s*this\.wide\(\)/);
  const commands = readFileSync(new URL('../entry/src/main/ets/models/ShellNavigationCommands.ets', import.meta.url), 'utf8');
  assert.match(index, /this\.quickPaletteOpen = false;\s*return executeShellQuickCommand\(entry,/);
  assert.match(commands, /action:toggle_theme/);
  assert.match(commands, /const saved = await host\.model\(\)\.setAppearance\(nextMode\);[\s\S]*if \(saved && host\.model\(\)\.appearance === nextMode\)[\s\S]*host\.environment\(\)\.dark = nextMode === 2;/);
  assert.match(workstation, /book_half_open[\s\S]*fold_posture_book/);
  const indexHelpers = readFileSync(new URL('../entry/src/main/ets/pages/IndexRouteHelpers.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(index, /interruptSessionFromWorkbench[\s\S]*this\.model\.demo \|\|/);
  const delegatorFn = index.slice(index.indexOf('  private async interruptSessionFromWorkbench('), index.indexOf('  private wide(): boolean'));
  assert.match(delegatorFn, /runInterruptSessionFromWorkbench\([\s\S]*this\.workbenchInterruptKey/);
  const interruptFn = indexHelpers.slice(indexHelpers.indexOf('export async function runInterruptSessionFromWorkbench('), indexHelpers.indexOf('export interface IndexXiaoYiRouteHost'));
  assert.match(interruptFn, /getBusyKey\(\) === rowKey/);
  assert.match(interruptFn, /owner\.owns\(generation, scope\)/);
  assert.match(interruptFn, /owner\.operationBlocked\(path\)/);
  assert.match(interruptFn, /toastCenter\.error\(/);
  assert.match(interruptFn, /finally \{[\s\S]*setBusyKey\(''\);/);
  assert.match(clientModel, /async stop\(admission\?: \(\) => boolean\): Promise<boolean>/);
  assert.match(clientModel, /async setAppearance\([^)]*\): Promise<boolean>/);
  assert.match(clientModel, /canInterruptSession\(row: ResourceRow\): boolean/);
});

test('QuickCommandPalette supports per-session multi-hub preferHerdrTabName and ClientModel.canInterruptSession isolates foreign hubs', () => {
  const multiHub = buildQuickCommandGroups('', [
    {
      id: 'hub-a-1',
      title: 'cli-a',
      herdrTabName: 'Hub A Tab',
      preferHerdrTabName: true,
      state: 'working'
    },
    {
      id: 'hub-b-1',
      title: 'cli-b',
      herdrTabName: 'Hub B Tab',
      preferHerdrTabName: false,
      state: 'working'
    }
  ], { useHerdrTabName: false });
  assert.equal(multiHub[0].entries[0].title, 'Hub A Tab');
  assert.equal(multiHub[0].entries[1].title, 'cli-b');

  // Verify ClientModel.canInterruptSession rejects foreign Hub/manager, offline, and non-session rows.
  const clientModelSrc = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  const fnStart = clientModelSrc.indexOf('  canInterruptSession(row: ResourceRow): boolean {');
  const fnEnd = clientModelSrc.indexOf('  private serializeDraftContexts', fnStart);
  const rawFn = clientModelSrc.slice(fnStart, fnEnd).trim();
  const jsFn = stripTypeScriptTypes(rawFn.replace('canInterruptSession(', 'function canInterruptSession('));
  const makeModel = (connected, profileId, manager, sessions = []) => {
    const model = {
      connected,
      profile: { id: profileId, manager },
      sessions,
      capabilities: (row) => ({ canInterrupt: row?.caps?.interrupt === true })
    };
    model.canInterruptSession = new Function(`return (${jsFn});`)();
    return model;
  };
  const root = makeModel(true, 'hub-a', 'mgr-a');
  assert.equal(root.canInterruptSession({ kind: 'session', group: 'hub-a', manager: 'mgr-a', machine: 'm1', id: 's1', caps: { interrupt: true } }), true);
  assert.equal(root.canInterruptSession({ kind: 'session', group: 'hub-b', manager: 'mgr-a', machine: 'm1', id: 's1', caps: { interrupt: true } }), false);
  assert.equal(root.canInterruptSession({ kind: 'session', group: 'hub-a', manager: 'mgr-b', machine: 'm1', id: 's1', caps: { interrupt: true } }), false);
  assert.equal(root.canInterruptSession({ kind: 'conversation', group: 'hub-a', manager: 'mgr-a', machine: 'm1', id: 'c1', caps: { interrupt: true } }), false);
  assert.equal(root.canInterruptSession({ kind: 'session', group: 'hub-a', manager: 'mgr-a', machine: 'm1', id: 's1', caps: { interrupt: false } }), false);
  const offline = makeModel(false, 'hub-a', 'mgr-a');
  assert.equal(offline.canInterruptSession({ kind: 'session', group: 'hub-a', manager: 'mgr-a', machine: 'm1', id: 's1', caps: { interrupt: true } }), false);
});

test('All 4 locales include stage-2 strings with zero duplicate keys', () => {
  const requiredKeys = [
    'quick_palette_title',
    'quick_palette_placeholder',
    'quick_palette_agents',
    'quick_palette_workspaces',
    'quick_palette_actions',
    'quick_palette_toggle_theme',
    'quick_palette_toggle_workbench',
    'quick_palette_liveview_preview',
    'quick_palette_code_tab',
    'quick_palette_machines_tab',
    'quick_palette_empty',
    'fold_posture_book',
    'machine_cpu_load'
  ];

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const raw = readFileSync(
      new URL(`../entry/src/main/resources/${locale}/element/string.json`, import.meta.url),
      'utf8'
    );
    const parsed = JSON.parse(raw);
    const seen = new Set();
    for (const entry of parsed.string) {
      assert.equal(seen.has(entry.name), false, `${locale} has duplicate string key: ${entry.name}`);
      seen.add(entry.name);
    }
    for (const key of requiredKeys) {
      assert.equal(seen.has(key), true, `${locale} missing required key: ${key}`);
      const item = parsed.string.find((s) => s.name === key);
      assert.ok(item && item.value.trim().length > 0, `${locale} key ${key} has empty value`);
    }
  }
});

test('the shell binds Live View to the preference and only the workbench toggle opens the floating pulse', () => {
  const source = name => readFileSync(new URL('../entry/src/main/ets/' + name + '.ets', import.meta.url), 'utf8');
  const index = source('pages/Index');
  assert.match(index, /showLiveView: this\.liveView\.enabled/);
  assert.match(source('models/ShellNavigationCommands'), /if \(!liveView\.enabled\) return;\s*liveView\.publishSample\('needsYou'\)/);
  const fold = source('components/ShellFoldWorkbenchHost');
  assert.match(fold, /canFloatPulse: this\.workstation\.canFloatPulseNow\(\)/);
  assert.deepEqual((index + fold).match(/this\.workstation\.toggleFloatPulseWindow\(\)/g), ['this.workstation.toggleFloatPulseWindow()']);
  assert.match(fold, /onToggleFloatPulse: \(\): void => \{ void this\.workstation\.toggleFloatPulseWindow\(\)/);
  assert.match(source('components/FoldInspectorPanel'), /if \(this\.canFloatPulse && !this\.isCompactPane\)[\s\S]*?\.onClick\([\s\S]*?this\.onToggleFloatPulse\(\)/);
  const tools = source('components/SessionTools');
  assert.doesNotMatch(tools, /\b(?:openFloatPulse|toggleFloatPulse|openSubWindow|publishSample|startLiveView|setShortcutVisibleForSelf)\(/);
  assert.match(tools, /secondaryActions\(this\.browserPlacement, position, items\)/);
  assert.match(tools, /secondaryActions\(this\.workspacePlacement, position, items\)/);
  assert.match(tools, /this\.previewPlacement\.visibility\.get\('core\/files\.preview-port'\)/);
});
