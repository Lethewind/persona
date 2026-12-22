import test from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import {
  INSPECTOR_DETENT_BALANCED,
  INSPECTOR_DETENT_CODE,
  INSPECTOR_DETENT_COMPACT,
  INSPECTOR_DETENTS,
  INSPECTOR_SPLITTER_HIT_VP,
  WORKSTATION_LAYOUT_STORAGE_KEY,
  applyInspectorDragWidth,
  canDetachCodePane,
  clampInspectorWidth,
  classifyInspectorDetent,
  computeInspectorWidthBounds,
  createDefaultWorkstationLayout,
  deserializeWorkstationLayout,
  detectCrossedInspectorDetent,
  findNearestInspectorDetent,
  isInspectorMaximizedForPosture,
  resolveInspectorWidth,
  serializeWorkstationLayout,
  snapInspectorWidthOnRelease,
  toggleCodeDetached,
  toggleInspectorMaximize
} from '../entry/src/main/ets/core/WorkstationLayout.ts';
import {
  KEYBOARD_SHORTCUT_CATALOG,
  SHORTCUT_CATEGORY_ORDER,
  activePaletteCategory,
  availableWorkstationPanes,
  clampPaletteHighlightIndex,
  cycleWorkstationPane,
  flattenPaletteEntries,
  groupedShortcutCatalog,
  jumpPaletteSectionIndex,
  resolveGlobalShortcut,
  resolvePaletteKeyAction,
  stepPaletteHighlight
} from '../entry/src/main/ets/core/KeyboardShortcuts.ts';
import {
  CROSS_PANE_ENVELOPE_PREFIX,
  extractCrossPanePayloads,
  formatCodeFileMention,
  formatCrossPaneComposerSnippet,
  formatCrossPaneDropChipLabel,
  isSafeCodeFilePath,
  mergeDroppedTextIntoDraft,
  parseCrossPaneDrop,
  sanitizeDropRecords,
  serializeCrossPaneDrop
} from '../entry/src/main/ets/core/DragDropPayload.ts';
import {
  clearBatchItems,
  computeBatchEligibility,
  computeTodoRescheduleDue,
  createBatchSelectionState,
  enterBatchSelection,
  exitBatchSelection,
  isBatchItemSelected,
  reconcileBatchSelection,
  selectAllBatchItems,
  toggleBatchItem
} from '../entry/src/main/ets/core/BatchSelection.ts';
import { buildQuickCommandGroups } from '../entry/src/main/ets/core/QuickCommandPalette.ts';

const etsRoot = new URL('../entry/src/main/ets/', import.meta.url);
const resRoot = new URL('../entry/src/main/resources/', import.meta.url);
const readEts = (rel) => readFileSync(new URL(rel, etsRoot), 'utf8');

test('WorkstationLayout enforces chat-safe dynamic clamping, snap detents, crossing ticks, maximize/restore, detach, and LocalStore round-trip', () => {
  assert.deepEqual(INSPECTOR_DETENTS, [260, 320, 440]);
  assert.equal(INSPECTOR_SPLITTER_HIT_VP, 16);
  assert.equal(WORKSTATION_LAYOUT_STORAGE_KEY, 'workstation.layout');

  // Mate X7 dual-unfolded (707vp) with collapsed 64vp rail and 320vp chat minimum -> max inspector 323vp
  const dualBounds = computeInspectorWidthBounds(707, 64, 320);
  assert.equal(dualBounds.minWidth, 240);
  assert.equal(dualBounds.maxWidth, 323);
  assert.equal(clampInspectorWidth(480, 707, 64, 320), 323);
  assert.equal(clampInspectorWidth(180, 707, 64, 320), 240);

  // MatePad Pro 13 (1440vp) with 312vp master and 340vp detailMin -> allows up to 640vp
  const tabletBounds = computeInspectorWidthBounds(1440, 312, 340);
  assert.equal(tabletBounds.minWidth, 240);
  assert.equal(tabletBounds.maxWidth, 640);

  // Snap detent crossing detection for Haptics.tick()
  assert.equal(detectCrossedInspectorDetent(255, 265, tabletBounds), INSPECTOR_DETENT_COMPACT);
  assert.equal(detectCrossedInspectorDetent(328, 318, tabletBounds), INSPECTOR_DETENT_BALANCED);
  assert.equal(detectCrossedInspectorDetent(432, 445, tabletBounds), INSPECTOR_DETENT_CODE);
  assert.equal(detectCrossedInspectorDetent(340, 355, tabletBounds), null);
  // 440 detent outside dualBounds is ignored
  assert.equal(detectCrossedInspectorDetent(430, 450, dualBounds), null);

  // Snap on release within threshold
  assert.equal(findNearestInspectorDetent(329), INSPECTOR_DETENT_BALANCED);
  assert.equal(findNearestInspectorDetent(370), null);
  assert.equal(snapInspectorWidthOnRelease(430, 1440, 312, 340), INSPECTOR_DETENT_CODE);
  assert.equal(snapInspectorWidthOnRelease(380, 1440, 312, 340), 380);
  assert.equal(classifyInspectorDetent(260), 'compact');
  assert.equal(classifyInspectorDetent(320), 'balanced');
  assert.equal(classifyInspectorDetent(440), 'code_focus');
  assert.equal(classifyInspectorDetent(380), 'custom');

  // Per-posture widths + double-tap maximize/restore toggle
  let layout = createDefaultWorkstationLayout();
  layout = applyInspectorDragWidth(layout, 'trifold_unfolded', 440, 1440, 312, 340);
  layout = applyInspectorDragWidth(layout, 'dual_unfolded', 260, 707, 64, 320);
  assert.equal(resolveInspectorWidth(layout, 'trifold_unfolded', 356, 1440, 312, 340), 440);
  assert.equal(resolveInspectorWidth(layout, 'dual_unfolded', 268, 707, 64, 320), 260);

  const maxStep = toggleInspectorMaximize(layout, 'trifold_unfolded', 440, 1440, 312, 340);
  assert.equal(maxStep.maximized, true);
  assert.equal(maxStep.width, 640);
  assert.equal(isInspectorMaximizedForPosture(maxStep.state, 'trifold_unfolded'), true);
  assert.equal(resolveInspectorWidth(maxStep.state, 'trifold_unfolded', 356, 1440, 312, 340), 640);

  const restoreStep = toggleInspectorMaximize(maxStep.state, 'trifold_unfolded', 640, 1440, 312, 340);
  assert.equal(restoreStep.maximized, false);
  assert.equal(restoreStep.width, 440);
  assert.equal(isInspectorMaximizedForPosture(restoreStep.state, 'trifold_unfolded'), false);

  // Code detach only on trifold_unfolded / xl / wide >= 960vp
  assert.equal(canDetachCodePane('trifold_unfolded', 'lg', 1060), true);
  assert.equal(canDetachCodePane('dual_unfolded', 'xl', 1440), true);
  assert.equal(canDetachCodePane('dual_unfolded', 'md', 707), false);
  assert.equal(canDetachCodePane('cover', 'sm', 360), false);
  assert.equal(canDetachCodePane('straight', 'sm', 366), false);

  const detached = toggleCodeDetached(restoreStep.state, true);
  assert.equal(detached.codeDetached, true);
  const blockedDetach = toggleCodeDetached(restoreStep.state, false);
  assert.equal(blockedDetach.codeDetached, false);

  // Persistence serialization round-trip + malformed guard
  const encoded = serializeWorkstationLayout(detached);
  const decoded = deserializeWorkstationLayout(encoded);
  assert.deepEqual(decoded, detached);
  assert.deepEqual(deserializeWorkstationLayout('not-json{'), createDefaultWorkstationLayout());
  const sanitized = deserializeWorkstationLayout(JSON.stringify({
    widths: { trifold_unfolded: 440, evil_key: 300, dual_unfolded: 9999 },
    codeDetached: true
  }));
  assert.equal(sanitized.widthsByPosture['trifold_unfolded'], 440);
  assert.equal(sanitized.widthsByPosture['evil_key'], undefined);
  assert.equal(sanitized.widthsByPosture['dual_unfolded'], undefined);
  assert.equal(sanitized.codeDetached, true);
});

test('KeyboardShortcuts resolves pane cycling, HUD toggle, list triage, palette navigation, and preserves existing bindings', () => {
  assert.deepEqual(SHORTCUT_CATEGORY_ORDER, ['navigation', 'panes', 'palette', 'lists', 'composer', 'workbench']);
  const wideGroups = groupedShortcutCatalog(true);
  assert.equal(wideGroups.length, 6);
  const phoneGroups = groupedShortcutCatalog(false);
  assert.equal(phoneGroups.some((g) => g.category === 'workbench'), false);
  assert.ok(KEYBOARD_SHORTCUT_CATALOG.length >= 20);

  // Pane cycling
  assert.deepEqual(availableWorkstationPanes(true, true), ['master', 'chat', 'workbench']);
  assert.deepEqual(availableWorkstationPanes(true, false), ['master', 'chat']);
  assert.deepEqual(availableWorkstationPanes(false, false), ['chat']);

  assert.equal(cycleWorkstationPane('master', 1, ['master', 'chat', 'workbench']), 'chat');
  assert.equal(cycleWorkstationPane('chat', 1, ['master', 'chat', 'workbench']), 'workbench');
  assert.equal(cycleWorkstationPane('workbench', 1, ['master', 'chat', 'workbench']), 'master');
  assert.equal(cycleWorkstationPane('master', -1, ['master', 'chat', 'workbench']), 'workbench');

  // Global shortcut resolution
  assert.equal(resolveGlobalShortcut({ key: 'f6', ctrlOrMeta: false }), 'cycle_pane_next');
  assert.equal(resolveGlobalShortcut({ key: 'f6', ctrlOrMeta: false, shift: true }), 'cycle_pane_prev');
  assert.equal(resolveGlobalShortcut({ key: 'tab', ctrlOrMeta: true }), 'cycle_pane_next');
  assert.equal(resolveGlobalShortcut({ key: 'tab', ctrlOrMeta: true, shift: true }), 'cycle_pane_prev');
  assert.equal(resolveGlobalShortcut({ key: '/', ctrlOrMeta: true }), 'toggle_shortcut_hud');
  assert.equal(resolveGlobalShortcut({ key: '?', ctrlOrMeta: true, shift: true }), 'toggle_shortcut_hud');

  // Existing shortcuts preserved
  assert.equal(resolveGlobalShortcut({ key: 'k', ctrlOrMeta: true, supportsInspector: true }), 'open_palette');
  assert.equal(resolveGlobalShortcut({ key: 'n', ctrlOrMeta: true, supportsInspector: true }), 'new_chat');
  assert.equal(resolveGlobalShortcut({ key: 'i', ctrlOrMeta: true, supportsInspector: true }), 'toggle_inspector');
  assert.equal(resolveGlobalShortcut({ key: '1', ctrlOrMeta: true, supportsInspector: true }), 'workbench_pulse');
  assert.equal(resolveGlobalShortcut({ key: '2', ctrlOrMeta: true, supportsInspector: true }), 'workbench_code');
  assert.equal(resolveGlobalShortcut({ key: '3', ctrlOrMeta: true, supportsInspector: true }), 'workbench_machines');
  assert.equal(resolveGlobalShortcut({ key: '0', ctrlOrMeta: true }), 'open_xiaoyi');
  assert.equal(resolveGlobalShortcut({ key: ']', ctrlOrMeta: true }), 'next_unread');
  assert.equal(resolveGlobalShortcut({ key: '[', ctrlOrMeta: true }), 'prev_unread');
  assert.equal(resolveGlobalShortcut({ key: 'escape', ctrlOrMeta: false }), 'dismiss');

  // List triage keys active only when list is active and text input is NOT focused
  assert.equal(resolveGlobalShortcut({ key: 'j', ctrlOrMeta: false, listActive: true, textInputFocused: false }), 'list_next');
  assert.equal(resolveGlobalShortcut({ key: 'k', ctrlOrMeta: false, listActive: true, textInputFocused: false }), 'list_prev');
  assert.equal(resolveGlobalShortcut({ key: 'e', ctrlOrMeta: false, listActive: true, textInputFocused: false }), 'list_done');
  assert.equal(resolveGlobalShortcut({ key: 'space', ctrlOrMeta: false, listActive: true, textInputFocused: false }), 'list_primary');
  assert.equal(resolveGlobalShortcut({ key: 'a', ctrlOrMeta: true, listActive: true, textInputFocused: false }), 'list_select_all');
  assert.equal(resolveGlobalShortcut({ key: 'f', ctrlOrMeta: true, listActive: true, textInputFocused: true }), 'local_search');
  // Typing in a text field must NEVER steal J/K/E/Space/Ctrl+A
  assert.equal(resolveGlobalShortcut({ key: 'j', ctrlOrMeta: false, listActive: true, textInputFocused: true }), 'none');
  assert.equal(resolveGlobalShortcut({ key: 'e', ctrlOrMeta: false, listActive: true, textInputFocused: true }), 'none');
  assert.equal(resolveGlobalShortcut({ key: 'a', ctrlOrMeta: true, listActive: true, textInputFocused: true }), 'none');

  // Palette navigation helpers
  const groups = buildQuickCommandGroups('', [
    { id: 's1', title: 'Alpha', state: 'needs_you' },
    { id: 's2', title: 'Beta', state: 'working' }
  ], { showWorkbench: true });
  const flat = flattenPaletteEntries(groups);
  assert.ok(flat.length >= 6);
  assert.equal(clampPaletteHighlightIndex(-1, flat.length), 0);
  assert.equal(clampPaletteHighlightIndex(999, flat.length), flat.length - 1);
  assert.equal(stepPaletteHighlight(0, flat.length, 1), 1);
  assert.equal(stepPaletteHighlight(0, flat.length, -1), flat.length - 1);
  assert.equal(activePaletteCategory(groups, 0), 'agents');

  const wsStart = jumpPaletteSectionIndex(groups, 0, 'workspaces');
  assert.equal(wsStart, 2);
  assert.equal(activePaletteCategory(groups, wsStart), 'workspaces');
  assert.equal(jumpPaletteSectionIndex(groups, 0, undefined, 1), 2);
  assert.equal(resolvePaletteKeyAction('ArrowDown'), 'move_down');
  assert.equal(resolvePaletteKeyAction('ArrowUp'), 'move_up');
  assert.equal(resolvePaletteKeyAction('Tab', false), 'next_section');
  assert.equal(resolvePaletteKeyAction('Tab', true), 'prev_section');
  assert.equal(resolvePaletteKeyAction('Enter'), 'execute');
  assert.equal(resolvePaletteKeyAction('Escape'), 'close');
});

test('DragDropPayload round-trips typed inbox/todo/code payloads safely while preserving plain-text & URI drop compatibility', () => {
  const inboxEncoded = serializeCrossPaneDrop({
    kind: 'inbox_item',
    id: 'inb-42',
    title: 'Ship Harmony Wave 29B',
    source: 'Lark',
    preview: 'Verify splitter & keyboard shortcuts'
  });
  assert.ok(inboxEncoded.startsWith(CROSS_PANE_ENVELOPE_PREFIX));
  const inboxParsed = parseCrossPaneDrop(inboxEncoded);
  assert.deepEqual(inboxParsed, {
    kind: 'inbox_item',
    id: 'inb-42',
    title: 'Ship Harmony Wave 29B',
    source: 'Lark',
    preview: 'Verify splitter & keyboard shortcuts',
    manager: undefined
  });
  assert.equal(
    formatCrossPaneComposerSnippet(inboxParsed),
    '[Inbox · Lark] Ship Harmony Wave 29B\n> Verify splitter & keyboard shortcuts'
  );

  const todoEncoded = serializeCrossPaneDrop({
    kind: 'todo_item',
    id: 'td-9',
    title: 'Audit tri-fold keyboard focus',
    status: 'working',
    dueLabel: 'Today',
    notes: 'Verify F6 cycle'
  });
  const todoParsed = parseCrossPaneDrop(todoEncoded);
  assert.equal(todoParsed?.kind, 'todo_item');
  assert.equal(formatCrossPaneDropChipLabel(todoParsed), 'Audit tri-fold keyboard focus');
  assert.ok(formatCrossPaneComposerSnippet(todoParsed).includes('[To-Do · working · Today]'));

  const fileEncoded = serializeCrossPaneDrop({
    kind: 'code_file',
    path: '/repo/harmony/entry/src/main/ets/pages/Index.ets',
    name: 'Index.ets',
    cwd: '/repo'
  });
  const fileParsed = parseCrossPaneDrop(fileEncoded);
  assert.equal(fileParsed?.kind, 'code_file');
  assert.equal(formatCodeFileMention(fileParsed.path, fileParsed.cwd), '@harmony/entry/src/main/ets/pages/Index.ets');
  assert.equal(formatCodeFileMention('/repo/my file.ts', '/repo'), '@"my file.ts"');

  // Security guards reject traversal and malformed payloads AND never fall through as plain text (B5)
  assert.equal(isSafeCodeFilePath('/repo/../etc/passwd'), false);
  assert.equal(isSafeCodeFilePath('/repo/%2e%2e/secret'), false);
  const traversalEnvelope = CROSS_PANE_ENVELOPE_PREFIX + JSON.stringify({ kind: 'code_file', path: '../secret', name: 'secret' });
  const malformedEnvelope = CROSS_PANE_ENVELOPE_PREFIX + '{invalid';
  assert.equal(parseCrossPaneDrop(traversalEnvelope), null);
  assert.equal(parseCrossPaneDrop('plain user text'), null);
  assert.equal(parseCrossPaneDrop(malformedEnvelope), null);

  const rejectedOnly = extractCrossPanePayloads([
    { kind: 'text', text: traversalEnvelope },
    { kind: 'text', text: malformedEnvelope }
  ]);
  assert.equal(rejectedOnly.structured.length, 0);
  assert.equal(rejectedOnly.remainingRecords.length, 0);
  assert.equal(rejectedOnly.rejectedCount, 2);

  // Mixed records keep ordinary plain-text & URI drops intact while dropping invalid envelopes
  const split = extractCrossPanePayloads([
    { kind: 'text', text: fileEncoded },
    { kind: 'text', text: traversalEnvelope },
    { kind: 'text', text: 'Please inspect this file' },
    { kind: 'file', uri: 'file:///data/storage/el2/base/haps/entry/cache/report.png' }
  ]);
  assert.equal(split.structured.length, 1);
  assert.equal(split.structured[0].kind, 'code_file');
  assert.equal(split.rejectedCount, 1);
  assert.equal(split.remainingRecords.length, 2);

  const sanitized = sanitizeDropRecords(split.remainingRecords);
  assert.deepEqual(sanitized.texts, ['Please inspect this file']);
  assert.deepEqual(sanitized.uris, ['file:///data/storage/el2/base/haps/entry/cache/report.png']);
  assert.equal(mergeDroppedTextIntoDraft('Review', '@Index.ets'), 'Review\n@Index.ets');
});

test('BatchSelection supports toggle, Shift+Click contiguous range select, reconciliation, per-domain eligibility, and reschedule dates', () => {
  const ordered = ['a', 'b', 'c', 'd', 'e'];
  let sel = createBatchSelectionState();
  assert.equal(sel.active, false);

  sel = enterBatchSelection('b');
  assert.equal(sel.active, true);
  assert.deepEqual(sel.selectedIds, ['b']);
  assert.equal(isBatchItemSelected(sel, 'b'), true);

  // Shift+Click forward range b -> d selects b, c, d
  sel = toggleBatchItem(sel, 'd', ordered, true);
  assert.deepEqual(sel.selectedIds, ['b', 'c', 'd']);

  // Shift+Click backward range d -> a merges a..d cleanly in ordered sequence
  sel = toggleBatchItem(sel, 'a', ordered, true);
  assert.deepEqual(sel.selectedIds, ['a', 'b', 'c', 'd']);

  // Single toggle removes c
  sel = toggleBatchItem(sel, 'c', ordered, false);
  assert.deepEqual(sel.selectedIds, ['a', 'b', 'd']);

  // Reconciliation drops disappeared items
  const reconciled = reconcileBatchSelection(sel, ['a', 'd', 'e']);
  assert.deepEqual(reconciled.selectedIds, ['a', 'd']);

  // Select All / Clear / Exit
  const all = selectAllBatchItems(ordered);
  assert.deepEqual(all.selectedIds, ordered);
  assert.deepEqual(clearBatchItems(all).selectedIds, []);
  assert.equal(exitBatchSelection().active, false);

  // Domain eligibility checks
  const inboxSingle = computeBatchEligibility('inbox', ['i1'], [
    { id: 'i1', done: false },
    { id: 'i2', done: false }
  ]);
  assert.equal(inboxSingle.canMarkDone, true);
  assert.equal(inboxSingle.canAddTodo, true);
  assert.equal(inboxSingle.canMerge, false);
  assert.equal(inboxSingle.canHandoff, true);

  const inboxPair = computeBatchEligibility('inbox', ['i1', 'i2'], [
    { id: 'i1', done: false },
    { id: 'i2', done: false }
  ]);
  assert.equal(inboxPair.canMerge, true);

  const todoElig = computeBatchEligibility('todos', ['t1', 't2'], [
    { id: 't1', done: false, canReschedule: true, canHandoff: true },
    { id: 't2', done: true, canReschedule: true, canHandoff: false }
  ]);
  assert.equal(todoElig.canMarkDone, true);
  assert.equal(todoElig.canReopen, true);
  assert.equal(todoElig.canReschedule, true);
  assert.equal(todoElig.canHandoff, true);

  const agentElig = computeBatchEligibility('agents', ['ag1', 'ag2'], [
    { id: 'ag1', unread: true, canMarkSeen: true, canArchive: true, canInterrupt: false },
    { id: 'ag2', working: true, canMarkSeen: false, canArchive: true, canInterrupt: true }
  ]);
  assert.equal(agentElig.canMarkSeen, true);
  assert.equal(agentElig.canArchive, true);
  assert.equal(agentElig.canInterrupt, true);

  const chatElig = computeBatchEligibility('chats', ['c1'], [
    { id: 'c1', unread: false, canMarkSeen: false, canArchive: true }
  ]);
  assert.equal(chatElig.canMarkSeen, false);
  assert.equal(chatElig.canArchive, true);

  // Reschedule preset dates
  const baseDate = new Date(2026, 11, 4, 10, 0, 0); // 2026-12-04
  assert.deepEqual(computeTodoRescheduleDue('today', baseDate), { at: '', day: '2026-12-04' });
  assert.deepEqual(computeTodoRescheduleDue('tomorrow', baseDate), { at: '', day: '2026-12-05' });
  assert.deepEqual(computeTodoRescheduleDue('next_week', baseDate), { at: '', day: '2026-12-11' });
});

test('Wave 29B UI components wire splitter, hover approvals, keyboard HUD, palette nav, cross-pane DnD, and 4-list BatchSelectionBar cleanly', () => {
  const inspector = readEts('components/FoldInspectorPanel.ets');
  assert.match(inspector, /INSPECTOR_SPLITTER_HIT_VP/);
  assert.match(inspector, /id\('fold\.inspector\.splitter'\)/);
  assert.match(inspector, /PanGesture\(/);
  assert.match(inspector, /TapGesture\(\{\s*count:\s*2\s*\}\)/);
  assert.match(inspector, /detectCrossedInspectorDetent\(/);
  assert.match(inspector, /Haptics\.tick\(\)/);
  assert.match(inspector, /id\('fold\.workbench\.code\.detach'\)/);
  assert.match(inspector, /id\('fold\.inspector\.shortcuts'\)/);

  const quick = readEts('components/QuickCommandSheet.ets');
  assert.match(quick, /highlightedIndex/);
  assert.match(quick, /id\('quick\.palette\.sections'\)/);
  assert.match(quick, /handlePaletteKeyEvent\(/);
  assert.match(quick, /executeHighlightedMatch\(/);
  assert.match(quick, /KEYCODE_DPAD_DOWN/);
  assert.match(quick, /KEYCODE_DPAD_UP/);
  assert.match(quick, /KEYCODE_TAB/);

  const hud = readEts('components/ShortcutCheatSheetHud.ets');
  assert.match(hud, /export struct ShortcutCheatSheetHud/);
  assert.match(hud, /id\('shortcut\.hud\.sheet'\)/);
  assert.match(hud, /BlurStyle\.COMPONENT_THICK/);
  assert.doesNotMatch(hud, /#[0-9A-Fa-f]{6,8}\b/);

  const batchBar = readEts('components/BatchSelectionBar.ets');
  assert.match(batchBar, /export struct BatchSelectionBar/);
  assert.match(batchBar, /BlurStyle\.COMPONENT_THICK/);
  assert.match(batchBar, /Tokens\.controlBar/);
  assert.doesNotMatch(batchBar, /#[0-9A-Fa-f]{6,8}\b/);

  const index = readEts('pages/Index.ets');
  const indexSheetHosts = readEts('pages/IndexSheetHosts.ets');
  const indexRouteHelpers = readEts('pages/IndexRouteHelpers.ets');
  const overlayHost = readEts('components/ShellOverlayHost.ets');
  const hoverDeck = readEts('components/ShellHoverDeck.ets');
  assert.match(index, /ShellOverlayHost\(/);
  assert.match(index, /ShellHoverDeck\(/);
  assert.match(overlayHost, /ShortcutCheatSheetHud\(/);
  const workstation = readEts('models/ShellWorkstation.ets');
  assert.match(index, /this\.workstation\.hydrateWorkstationLayout\(\)/);
  assert.match(workstation, /this\.model\.loadView\(WORKSTATION_LAYOUT_STORAGE_KEY\)/);
  assert.match(workstation, /this\.model\.saveView\(WORKSTATION_LAYOUT_STORAGE_KEY,/);
  assert.match(indexSheetHosts, /id\('workstation\.code\.detached_pane'\)/);
  assert.match(index, /IndexDetachedCodePane\(/);
  assert.match(hoverDeck, /id\('fold\.hover\.approval\.approve'\)/);
  assert.match(hoverDeck, /id\('fold\.hover\.approval\.deny'\)/);
  assert.match(hoverDeck, /id\('fold\.hover\.approval\.jump'\)/);
  assert.match(workstation, /resolveGlobalShortcut\(/);
  assert.match(indexRouteHelpers, /KEYCODE_F6/);
  assert.match(index + '\n' + indexRouteHelpers, /KEYCODE_SLASH/);
  assert.match(index, /handleDropPayloadOnAgent\(/);

  // Cross-pane drag sources & drop targets
  const tools = readEts('components/SessionTools.ets');
  assert.match(tools, /startFileDrag\(/);
  assert.match(tools, /\.draggable\(/);
  assert.match(tools, /\.onDragStart\(/);

  const conv = readEts('components/Conversation.ets');
  const convControllers = readEts('components/ConversationControllers.ets');
  assert.match(conv + '\n' + convControllers, /normalizeExternalDropToComposer\(/);
  assert.match(readEts('core/DragDropPayload.ts'), /extractCrossPanePayloads\(/);
  assert.match(conv + '\n' + convControllers, /formatCrossPaneComposerSnippet\(/);
  assert.match(conv, /id\('chat\.composer\.drop_chips'\)/);
  assert.match(conv, /id\('chat\.composer\.drop_hint'\)/);

  // Unified 4-list BatchSelectionBar + ForEach/Repeat keys include selection state
  const inbox = readEts('components/InboxWorkspacePage.ets');
  assert.match(inbox, /BatchSelectionBar\(\{/);
  assert.match(inbox, /id\('inbox\.toolbar\.select'\)/);
  assert.match(inbox, /startInboxRowDrag\(/);
  assert.match(inbox, /this\.workspace\.selecting \? 's' : 'n'/);

  const todos = readEts('components/TodoWorkspacePage.ets');
  assert.match(todos, /BatchSelectionBar\(\{/);
  assert.match(todos, /id\('todos\.toolbar\.select'\)/);
  assert.match(todos, /id\('todos\.batch\.reschedule\.today'\)/);
  assert.match(todos, /startTodoRowDrag\(/);
  assert.match(todos, /isBatchItemSelected\(this\.batchSelection, binding\.value\.lead\.id\)/);

  const agents = readEts('components/AgentListPage.ets');
  assert.match(agents, /BatchSelectionBar\(\{/);
  assert.match(agents, /id\('agents\.toolbar\.select'\)/);
  assert.match(agents, /handleAgentRowDrop\(/);
  assert.match(agents, /\.allowDrop\(\[/);
  assert.match(agents, /confirmAgentBatchInterrupt\(/);

  const chats = readEts('components/PhoneAllChats.ets');
  assert.match(chats, /BatchSelectionBar\(\{/);
  assert.match(chats, /id\('all_chats\.toolbar\.select'\)/);
  assert.match(chats, /runChatsBatchMarkSeen\(/);
  assert.match(chats, /confirmChatsBatchArchive\(/);
  assert.match(chats, /isBatchItemSelected\(this\.batchSelection, binding\.key\)/);
});

test('workstation_keyboard_batch.json has 4-locale parity, 0 duplicates, 0 collisions, exact placeholders, and covers all tr() keys', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const ourMaps = new Map();
  const allLocaleKeys = new Map();

  for (const loc of locales) {
    const dir = new URL(`${loc}/element/`, resRoot);
    const parsed = JSON.parse(readFileSync(new URL('workstation_keyboard_batch.json', dir), 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length > 0, `${loc} workstation_keyboard_batch.json empty`);
    const ourMap = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0, `${loc} empty value for ${entry.name}`);
      assert.equal(ourMap.has(entry.name), false, `${loc} duplicate key ${entry.name}`);
      ourMap.set(entry.name, entry.value);
    }
    ourMaps.set(loc, ourMap);

    const combined = new Set(ourMap.keys());
    for (const file of readdirSync(dir)) {
      if (!file.endsWith('.json') || file === 'workstation_keyboard_batch.json') continue;
      const other = JSON.parse(readFileSync(new URL(file, dir), 'utf8'));
      for (const entry of (other.string || [])) {
        assert.equal(ourMap.has(entry.name), false, `${loc}: key ${entry.name} collides with ${file}`);
        combined.add(entry.name);
      }
    }
    allLocaleKeys.set(loc, combined);
  }

  const baseMap = ourMaps.get('base');
  const baseKeys = [...baseMap.keys()].sort();
  const placeholders = (text) => (text.match(/\{[a-zA-Z0-9_]+\}/g) || []).sort().join(',');

  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    const locMap = ourMaps.get(loc);
    assert.deepEqual([...locMap.keys()].sort(), baseKeys, `${loc} key set mismatch vs base`);
    for (const key of baseKeys) {
      assert.equal(placeholders(locMap.get(key)), placeholders(baseMap.get(key)), `${loc} placeholder mismatch for ${key}`);
    }
  }

  // Verify every literal tr('...') key in our new components + catalog titleKeys exists in all 4 locales
  const checkedFiles = [
    'components/ShortcutCheatSheetHud.ets',
    'components/BatchSelectionBar.ets'
  ];
  const referenced = new Set();
  for (const item of KEYBOARD_SHORTCUT_CATALOG) {
    referenced.add(item.titleKey);
  }
  for (const group of groupedShortcutCatalog(true)) {
    referenced.add(group.titleKey);
  }
  for (const rel of checkedFiles) {
    const src = readEts(rel);
    for (const m of src.matchAll(/\btr\('([a-z0-9_]+)'\)/g)) {
      referenced.add(m[1]);
    }
  }
  for (const key of referenced) {
    for (const loc of locales) {
      assert.equal(allLocaleKeys.get(loc).has(key), true, `${loc} missing referenced tr() key: ${key}`);
    }
  }
});

test('Wave 29B review regressions B1-B7 & P1-P8: text focus guard, hover safety, detached tabs, HUD height, batch completeness, and zero unused i18n keys', () => {
  // P4: narrow window never steals width below detailMinVp
  const tight = computeInspectorWidthBounds(640, 200, 320);
  assert.equal(tight.maxWidth, 120);
  assert.equal(tight.minWidth, 120);
  assert.ok(200 + tight.maxWidth + 320 <= 640);
  const zeroRoom = computeInspectorWidthBounds(500, 240, 320);
  assert.equal(zeroRoom.maxWidth, 0);
  assert.equal(zeroRoom.minWidth, 0);

  // B1: explicit activeTextInputCount on NativeEnvironment + list shortcut context & Ctrl+A focus guards
  const envSrc = readEts('platform/NativeEnvironment.ets');
  assert.match(envSrc, /@Trace activeTextInputCount: number = 0;/);
  assert.match(envSrc, /get hasActiveTextInput\(\): boolean/);
  assert.match(envSrc, /enterTextInput\(\): void/);
  assert.match(envSrc, /leaveTextInput\(\): void/);

  const index = readEts('pages/Index.ets');
  assert.match(index, /this\.environment\.hasActiveTextInput/);
  const listCtxFn = index.slice(index.indexOf('private isListShortcutContextActive('), index.indexOf("@Monitor('routes.detailModel', 'routes.detailModel.selected', 'routes.detailModel.draftLoading'"));
  assert.match(listCtxFn, /this\.hasCompetingModalOverlay\(\)/);
  assert.match(listCtxFn, /this\.model\.section === 5/);
  assert.doesNotMatch(listCtxFn, /this\.model\.section === 3/);
  assert.match(listCtxFn, /if \(this\.wide\(\)\)[\s\S]*this\.workstation\.focusedPane === 'master'/);

  const conv = readEts('components/Conversation.ets');
  const convControllers = readEts('components/ConversationControllers.ets');
  assert.match(readEts('models/ConversationDecisionDockModel.ets'), /this\.environment\.enterTextInput\(\)/);
  assert.match(readEts('models/ConversationDecisionDockModel.ets'), /this\.environment\.leaveTextInput\(\)/);
  assert.match(convControllers, /const totalRejected = norm\.rejectedCount;/);
  assert.match(readEts('core/DragDropPayload.ts'), /extracted\.rejectedCount \+ sanitized\.rejectedCount/);
  assert.match(conv, /droppedChipsTargetKey/);

  // B2: ShellHoverDeck ownerApprovalPhrase / secret guard + unified target + TOCTOU re-verify
  const hoverDeckSrc = readEts('components/ShellHoverDeck.ets');
  assert.match(hoverDeckSrc, /interactionOwnerApprovalPhrase\(dec\)/);
  assert.match(hoverDeckSrc, /interactionIsSecretHandoff\(dec\)/);
  assert.match(hoverDeckSrc, /interactionIsSecretRun\(dec\)/);
  assert.match(hoverDeckSrc, /private resolveHoverPendingTarget\(\): HoverPendingTarget \| undefined/);
  assert.match(hoverDeckSrc, /confirmHoverQuickApproval\(approve: boolean, snapshot: HoverPendingTarget\)/);
  assert.match(hoverDeckSrc, /live\.raw !== expected\.raw/);

  // B3: detachedWideCodePane wires onWorkspaceReady + SessionTools monitors initialTab
  assert.match(index, /this\.detachedCodeWorkspace\?\.selectTab\(tab\)/);
  assert.match(index, /this\.detachedCodeWorkspace = ws/);
  const tools = readEts('components/SessionTools.ets');
  assert.match(tools, /@Monitor\('initialTab'\)/);
  assert.match(tools, /this\.env\.enterTextInput\(\)/);

  // B4: ShortcutCheatSheetHud gives explicit height so Scroll().layoutWeight(1) never collapses
  const hud = readEts('components/ShortcutCheatSheetHud.ets');
  assert.match(hud, /\.height\(this\.isWide \? '78%' : '82%'\)/);

  // B6: PhoneAllChats Mark Seen calls /seen and Archive checks phone_chat_archived notice
  const chats = readEts('components/PhoneAllChats.ets');
  assert.match(chats, /private async markConversationRowSeen\(/);
  assert.match(chats, /if \(!this\.model\.connected\) return false;/);
  assert.match(chats, /this\.actions\.notice === 'phone_chat_archived' && !this\.actions\.failure/);
  assert.match(chats, /!this\.env\.hasActiveTextInput/);

  // B7: Inbox reopen/dismiss + canWrite, Todo reconcile + canMove + open handoff, Agent taskSections + reconcile + padding 132, Index batch handoff nav
  const inbox = readEts('components/InboxWorkspacePage.ets');
  assert.match(inbox, /id:\s*'reopen'/);
  assert.match(inbox, /id:\s*'dismiss'/);
  assert.match(inbox, /const canWrite = this\.model\.connected && this\.workspace\.canWrite\(\)/);
  assert.match(inbox, /!this\.environment\.hasActiveTextInput && !this\.searchInputFocused/);
  assert.match(inbox, /inboxSectionKey\(/);

  const todos = readEts('components/TodoWorkspacePage.ets');
  assert.match(todos, /reconcileBatchSelection\(this\.batchSelection, this\.visibleTodoIds\(\)\)/);
  assert.match(todos, /this\.workspace\.canMove\(todo\)/);
  assert.match(todos, /!this\.completionShown\(todo\)/);
  assert.match(todos, /!this\.env\.hasActiveTextInput && !this\.searchInputFocused/);
  assert.match(todos, /todoSectionKey\(/);

  const agents = readEts('components/AgentListPage.ets');
  assert.match(agents, /reconcileBatchSelection\(this\.batchSelection, this\.visibleAgentIds\(\)\)/);
  assert.match(agents, /for \(const section of this\.taskSections\)/);
  assert.match(agents, /taskSectionKey\(section\)/);
  assert.match(agents, /bottom: this\.batchSelection\.active \? 132 : Tokens\.listTail/);
  assert.match(agents, /this\.activateSearch\(\)/);
  assert.match(agents, /dnd_drop_hint_agent/);
  assert.match(agents, /!this\.environment\.hasActiveTextInput && !this\.searchInputFocused/);

  const workstation = readEts('models/ShellWorkstation.ets');
  assert.match(index, /this\.workstation\.handleBatchHandoffPrompt\(snippet, count\)/);
  const batchHandoffFn = workstation.slice(workstation.indexOf('  handleBatchHandoffPrompt('), workstation.indexOf('  clearPendingDrop()'));
  assert.match(batchHandoffFn, /this\.detailModel\.canCompose\(\)/);
  assert.doesNotMatch(batchHandoffFn, /this\.detailModel\.canSend\(\)/);
  assert.match(batchHandoffFn, /this\.host\.shownName\(\) !== 'resources'/);
  assert.match(batchHandoffFn, /this\.host\.ensureMainDestination\(\)/);
  assert.match(index, /scopeChanged\(\): void \{[^\n]*this\.workstation\.clearPendingDrop\(\)/);
  assert.match(workstation, /clearPendingDrop\(\): void \{\s*this\.pendingDropTargetKey = '';\s*this\.pendingDropSnippet = '';\s*this\.pendingDropNotice = '';/);
  assert.match(agents, /setAgentInputFocus\('rename_title'/);
  assert.match(agents, /setAgentInputFocus\('rename_tab'/);

  // P2, P5, P8: chat focus ring fixed master spacer, IME guard in QuickCommandSheet, real @Trace fields in hover @Monitor
  assert.match(readEts('components/ShellBannerOverlayHost.ets'), /\.width\(this\.workstation\.effectiveMasterWidthVp\(\)\)\s*\n\s*\.height\(2\)\s*\n\s*\.backgroundColor\(this\.workstation\.focusedPane === 'master' \? Colors\.link : Color\.Transparent\)/);
  assert.doesNotMatch(index, /@Monitor\('hoverSplit\.active'/);
  assert.match(index, /@Monitor\('environment\.foldStatus', 'environment\.foldDisplayMode', 'environment\.creaseHeightPx'/);

  const quick = readEts('components/QuickCommandSheet.ets');
  assert.match(quick, /searchComposing/);
  assert.match(quick, /if \(this\.searchComposing\) return false;/);

  // P7: zero unused keys in workstation_keyboard_batch.json across all ETS/TS sources
  const ourStrings = JSON.parse(readFileSync(new URL('base/element/workstation_keyboard_batch.json', resRoot), 'utf8')).string;
  const allSources = [
    readEts('pages/Index.ets'), workstation,
    readEts('components/ShellBannerOverlayHost.ets'),
    readEts('components/ShellNavigationHost.ets'),
    readEts('components/ShellHoverDeck.ets'),
    readEts('components/ShellOverlayHost.ets'),
    readEts('components/FoldInspectorPanel.ets'),
    readEts('components/QuickCommandSheet.ets'),
    readEts('components/ShortcutCheatSheetHud.ets'),
    readEts('components/BatchSelectionBar.ets'),
    readEts('components/Conversation.ets'),
    readEts('components/ConversationControllers.ets'),
    readEts('components/InboxWorkspacePage.ets'),
    readEts('components/TodoWorkspacePage.ets'),
    readEts('components/AgentListPage.ets'),
    readEts('components/PhoneAllChats.ets'),
    readEts('core/KeyboardShortcuts.ts')
  ].join('\n');
  const unused = ourStrings.map((e) => e.name).filter((name) => !allSources.includes(`'${name}'`));
  assert.deepEqual(unused, [], `Unused keys in workstation_keyboard_batch.json: ${unused.join(', ')}`);
});
