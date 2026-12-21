import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { fileURLToPath } from 'node:url';

// Register hook to resolve extensionless TS imports inside pure core modules and mock vibrator for Haptics.ets.
registerHooks({
  resolve(specifier, context, next) {
    if (context.parentURL?.endsWith('/Haptics.ets') && specifier === '@kit.SensorServiceKit') {
      return { url: 'wave70-haptics:@kit.SensorServiceKit', shortCircuit: true };
    }
    if (context.parentURL?.endsWith('/Haptics.ets') && specifier === '../core/HapticTiers') {
      return { url: new URL('../core/HapticTiers.ts', context.parentURL).href, shortCircuit: true };
    }
    if (
      context.parentURL?.startsWith('file://') &&
      (specifier.startsWith('./') || specifier.startsWith('../')) &&
      !/\.(ts|mts|cts|ets|js|mjs|cjs|json)$/.test(specifier)
    ) {
      const candidate = new URL(`${specifier}.ts`, context.parentURL);
      if (existsSync(fileURLToPath(candidate))) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'wave70-haptics:@kit.SensorServiceKit') {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const vibrator = globalThis.__wave70VibratorMock;'
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const src = readFileSync(new URL(url), 'utf8');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(src) };
    }
    return next(url, context);
  }
});

const {
  DEFAULT_HOVER_DWELL_MS,
  DEFAULT_HOVER_LEAVE_GRACE_MS,
  DEFAULT_TRACKPAD_SWIPE_THRESHOLD,
  MAX_STYLUS_QUICK_NOTE_CHARS,
  HoverPreviewController,
  classifyPointerSource,
  formatStylusQuickNoteForDraft,
  isPrecisionPointer,
  planStylusNoteDraftMerge,
  resolveStylusDoubleTapAction,
  resolveTrackpadWheelStep
} = await import('../entry/src/main/ets/core/PeripheralInput.ts');

const {
  HAPTIC_TIER_ORDER,
  SEMANTIC_HAPTIC_EVENT_ORDER,
  SEMANTIC_HAPTIC_SPECS,
  getSemanticHapticSpec,
  shouldEmitSemanticHaptic
} = await import('../entry/src/main/ets/core/HapticTiers.ts');

const {
  filterShortcutCatalog,
  groupedShortcutCatalog
} = await import('../entry/src/main/ets/core/KeyboardShortcuts.ts');

const {
  DetachedWindowSyncHub,
  runReconcileScopeLifecycle
} = await import('../entry/src/main/ets/core/DetachedWindowSync.ts');

const {
  crossPaneDropIdentityKey,
  normalizeExternalDropToComposer,
  serializeCrossPaneDrop
} = await import('../entry/src/main/ets/core/DragDropPayload.ts');

function createFakeTimers() {
  let nextId = 1;
  const scheduled = new Map();
  const cancelled = [];
  return {
    scheduled,
    cancelled,
    adapter: {
      schedule(cb, delayMs) {
        const id = nextId++;
        scheduled.set(id, { cb, delayMs });
        return id;
      },
      cancel(id) {
        cancelled.push(id);
        scheduled.delete(id);
      }
    },
    fire(id) {
      const entry = scheduled.get(id);
      if (!entry) return false;
      scheduled.delete(id);
      entry.cb();
      return true;
    },
    fireAll() {
      const ids = Array.from(scheduled.keys());
      for (const id of ids) {
        const entry = scheduled.get(id);
        if (!entry) continue;
        scheduled.delete(id);
        entry.cb();
      }
    }
  };
}

function readRepoFile(relPath) {
  return readFileSync(new URL(`../${relPath}`, import.meta.url), 'utf8');
}

test('classifyPointerSource & isPrecisionPointer handle API 26 SourceTool/SourceType codes and non-finite inputs', () => {
  // Pen / stylus takes precedence regardless of SourceType
  assert.equal(classifyPointerSource(2, 0), 'stylus');
  assert.equal(classifyPointerSource(2, 2), 'stylus');
  assert.equal(classifyPointerSource(2.9, 1), 'stylus');

  // API 26 ArkUI SourceTool codes (common.d.ts: Unknown=0, Finger=1, Pen=2, MOUSE=3, TOUCHPAD=4, JOYSTICK=5)
  assert.equal(classifyPointerSource(4, 1), 'trackpad');
  assert.equal(classifyPointerSource(4, 2), 'trackpad');
  assert.equal(classifyPointerSource(3, 1), 'mouse');
  assert.equal(classifyPointerSource(3, 0), 'mouse');

  // JOYSTICK=5 never falls through to mouse/touch; KEY=4 SourceType returns unknown
  assert.equal(classifyPointerSource(5, 1), 'unknown');
  assert.equal(classifyPointerSource(0, 4), 'unknown');

  // Former incorrect MMI codes (7/9) with SourceType=0 are NOT misclassified as mouse/trackpad
  assert.equal(classifyPointerSource(7, 0), 'unknown');
  assert.equal(classifyPointerSource(9, 0), 'unknown');

  // Finger on Mouse source = trackpad click/gesture; Finger on TouchScreen = touch
  assert.equal(classifyPointerSource(1, 1), 'trackpad');
  assert.equal(classifyPointerSource(1, 2), 'touch');
  assert.equal(classifyPointerSource(1, 0), 'touch');

  // Tool unknown -> fall back to SourceType
  assert.equal(classifyPointerSource(0, 1), 'mouse');
  assert.equal(classifyPointerSource(0, 2), 'touch');
  assert.equal(classifyPointerSource(0, 0), 'unknown');

  // Non-finite inputs fail safe to unknown
  assert.equal(classifyPointerSource(Number.NaN, Number.POSITIVE_INFINITY), 'unknown');
  assert.equal(classifyPointerSource(Number.NaN, 2), 'touch');

  assert.equal(isPrecisionPointer('mouse'), true);
  assert.equal(isPrecisionPointer('trackpad'), true);
  assert.equal(isPrecisionPointer('stylus'), true);
  assert.equal(isPrecisionPointer('touch'), false);
  assert.equal(isPrecisionPointer('unknown'), false);
});

test('resolveTrackpadWheelStep maps pinch/ctrl zoom, shift+wheel, dominant swipe, scroll, and edge cases', () => {
  assert.deepEqual(resolveTrackpadWheelStep(0, 0, false, false), { action: 'none', magnitude: 0 });
  assert.deepEqual(resolveTrackpadWheelStep(Number.NaN, Number.NaN, false, false), { action: 'none', magnitude: 0 });

  // Pinch / Ctrl+Meta zoom
  assert.deepEqual(resolveTrackpadWheelStep(0, -12, true, false), { action: 'zoom_in', magnitude: 12 });
  assert.deepEqual(resolveTrackpadWheelStep(0, 15, true, false), { action: 'zoom_out', magnitude: 15 });
  assert.deepEqual(resolveTrackpadWheelStep(30, 0, true, false), { action: 'none', magnitude: 0 });

  // Shift + vertical wheel cycles panes when meeting threshold
  assert.deepEqual(
    resolveTrackpadWheelStep(0, -DEFAULT_TRACKPAD_SWIPE_THRESHOLD, false, true),
    { action: 'pane_prev', magnitude: DEFAULT_TRACKPAD_SWIPE_THRESHOLD }
  );
  assert.deepEqual(
    resolveTrackpadWheelStep(0, 24, false, true, 20),
    { action: 'pane_next', magnitude: 24 }
  );
  // Below threshold falls through to normal vertical scroll
  assert.deepEqual(resolveTrackpadWheelStep(0, 5, false, true, 20), { action: 'scroll', magnitude: 5 });

  // Dominant horizontal swipe (> threshold and > |dy| * 1.25)
  assert.deepEqual(resolveTrackpadWheelStep(24, 4, false, false), { action: 'pane_next', magnitude: 24 });
  assert.deepEqual(resolveTrackpadWheelStep(-24, 4, false, false), { action: 'pane_prev', magnitude: 24 });
  // Diagonal scroll that is not horizontally dominant stays scroll
  assert.deepEqual(resolveTrackpadWheelStep(20, 18, false, false), { action: 'scroll', magnitude: 18 });
  // Pure sub-threshold horizontal drift is ignored
  assert.deepEqual(resolveTrackpadWheelStep(8, 0, false, false), { action: 'none', magnitude: 0 });
  // Invalid threshold falls back to default
  assert.deepEqual(
    resolveTrackpadWheelStep(DEFAULT_TRACKPAD_SWIPE_THRESHOLD, 0, false, false, -5),
    { action: 'pane_next', magnitude: DEFAULT_TRACKPAD_SWIPE_THRESHOLD }
  );
});

test('HoverPreviewController enforces dwell, leave grace, instant switch, precision filter, suppression, scope fence, stale timer guard, and terminal dispose', () => {
  const timers = createFakeTimers();
  const events = [];
  const ctrl = new HoverPreviewController(
    timers.adapter,
    DEFAULT_HOVER_DWELL_MS,
    DEFAULT_HOVER_LEAVE_GRACE_MS,
    (snap) => events.push(snap)
  );

  // Non-precision touch / unknown ignored
  ctrl.enter('scope-a', 'item-1', 'touch');
  ctrl.enter('scope-a', 'item-1', 'unknown');
  assert.equal(timers.scheduled.size, 0);
  assert.equal(ctrl.snapshot().visible, false);

  // Blank scope/item ignored
  ctrl.enter('   ', 'item-1', 'mouse');
  ctrl.enter('scope-a', '   ', 'mouse');
  assert.equal(timers.scheduled.size, 0);

  // Precision dwell opens preview
  ctrl.enter('scope-a', 'item-1', 'mouse');
  assert.equal(timers.scheduled.size, 1);
  const [dwellId, dwellEntry] = Array.from(timers.scheduled.entries())[0];
  assert.equal(dwellEntry.delayMs, DEFAULT_HOVER_DWELL_MS);
  assert.equal(ctrl.snapshot().pendingItemId, 'item-1');

  // Re-entering same pending item does not reschedule
  ctrl.enter('scope-a', 'item-1', 'trackpad');
  assert.equal(timers.scheduled.size, 1);

  timers.fire(dwellId);
  assert.equal(ctrl.snapshot().visible, true);
  assert.equal(ctrl.snapshot().activeItemId, 'item-1');
  assert.equal(ctrl.snapshot().activeScope, 'scope-a');

  // Instant switch while already visible on same scope
  ctrl.enter('scope-a', 'item-2', 'stylus');
  assert.equal(ctrl.snapshot().visible, true);
  assert.equal(ctrl.snapshot().activeItemId, 'item-2');
  assert.equal(timers.scheduled.size, 0);

  // Leave schedules grace close; re-entering cancels grace without hiding and invalidates stale leave callback (P2-02)
  ctrl.leave('item-2');
  const [leaveId, leaveEntry] = Array.from(timers.scheduled.entries())[0];
  assert.equal(leaveEntry.delayMs, DEFAULT_HOVER_LEAVE_GRACE_MS);
  ctrl.enter('scope-a', 'item-2', 'mouse');
  assert.equal(timers.scheduled.size, 0);
  assert.equal(ctrl.snapshot().visible, true);
  leaveEntry.cb();
  assert.equal(ctrl.snapshot().visible, true);
  assert.equal(ctrl.snapshot().activeItemId, 'item-2');

  // Leave firing closes preview
  ctrl.leave('item-2');
  const leaveId2 = Array.from(timers.scheduled.keys())[0];
  timers.fire(leaveId2);
  assert.equal(ctrl.snapshot().visible, false);
  assert.equal(ctrl.snapshot().activeItemId, '');

  // Stale dwell callback cannot resurrect after scope switch, and resetForScope emits target scope without empty flicker
  ctrl.enter('scope-a', 'stale-item', 'mouse');
  const staleCallback = Array.from(timers.scheduled.values())[0].cb;
  const eventsBeforeReset = events.length;
  ctrl.resetForScope('scope-b');
  assert.equal(ctrl.snapshot().activeScope, 'scope-b');
  const resetEvents = events.slice(eventsBeforeReset);
  assert.equal(resetEvents.length, 1);
  assert.equal(resetEvents[0].activeScope, 'scope-b');
  staleCallback();
  assert.equal(ctrl.snapshot().visible, false);
  assert.equal(ctrl.snapshot().activeItemId, '');
  assert.equal(ctrl.snapshot().activeScope, 'scope-b');

  // Entering another scope hides the previous visible preview AND notifies observers even if new dwell cancels (P2-01)
  ctrl.enter('scope-b', 'b-1', 'mouse');
  timers.fireAll();
  assert.equal(ctrl.snapshot().activeItemId, 'b-1');
  assert.equal(events.at(-1).visible, true);
  ctrl.enter('scope-c', 'c-1', 'mouse');
  assert.equal(ctrl.snapshot().visible, false);
  assert.equal(ctrl.snapshot().activeScope, 'scope-c');
  assert.equal(ctrl.snapshot().pendingItemId, 'c-1');
  assert.equal(events.at(-1).visible, false);
  assert.equal(events.at(-1).activeScope, 'scope-c');
  assert.equal(events.at(-1).activeItemId, '');
  ctrl.leave('c-1');
  timers.fireAll();
  assert.equal(events.at(-1).visible, false);

  // Suppression emits exactly once with updated snapshot even when clearing active/pending state
  const eventsBeforeSuppress = events.length;
  ctrl.setSuppressed(true);
  const suppressEvents = events.slice(eventsBeforeSuppress);
  assert.equal(suppressEvents.length, 1);
  assert.equal(suppressEvents[0].suppressed, true);
  assert.equal(ctrl.snapshot().suppressed, true);
  assert.equal(ctrl.snapshot().pendingItemId, '');
  assert.equal(ctrl.snapshot().visible, false);
  ctrl.enter('scope-c', 'c-2', 'mouse');
  assert.equal(timers.scheduled.size, 0);
  const eventsBeforeUnsuppress = events.length;
  ctrl.setSuppressed(false);
  const unsuppressEvents = events.slice(eventsBeforeUnsuppress);
  assert.equal(unsuppressEvents.length, 1);
  assert.equal(unsuppressEvents[0].suppressed, false);
  ctrl.enter('scope-c', 'c-2', 'mouse');
  const beforeDisposeCb = Array.from(timers.scheduled.values())[0].cb;

  // Terminal dispose clears state and blocks stale callbacks + future enters
  ctrl.dispose();
  assert.equal(ctrl.snapshot().disposed, true);
  assert.equal(ctrl.snapshot().visible, false);
  beforeDisposeCb();
  assert.equal(ctrl.snapshot().visible, false);
  ctrl.enter('scope-c', 'c-3', 'mouse');
  assert.equal(timers.scheduled.size, 0);
  assert.ok(events.length >= 6);
  void leaveId;
});

test('resolveStylusDoubleTapAction, formatStylusQuickNoteForDraft, and planStylusNoteDraftMerge enforce debounce and exact capacity', () => {
  // All 3 surfaces
  assert.deepEqual(resolveStylusDoubleTapAction('canvas', 1000, 0), {
    action: 'toggle_pen_eraser',
    accepted: true,
    nextLastTapMs: 1000
  });
  assert.deepEqual(resolveStylusDoubleTapAction('composer', 1300, 1000), {
    action: 'focus_composer_scribble',
    accepted: true,
    nextLastTapMs: 1300
  });
  assert.deepEqual(resolveStylusDoubleTapAction('shell', 1600, 1300), {
    action: 'open_quick_palette',
    accepted: true,
    nextLastTapMs: 1600
  });

  // Debounce rejection (< 220ms)
  assert.deepEqual(resolveStylusDoubleTapAction('canvas', 1150, 1000), {
    action: 'none',
    accepted: false,
    nextLastTapMs: 1000
  });

  // Clock rollback (now < last) still permits valid tap instead of locking out forever
  assert.deepEqual(resolveStylusDoubleTapAction('canvas', 500, 1000), {
    action: 'toggle_pen_eraser',
    accepted: true,
    nextLastTapMs: 500
  });

  // Non-positive or NaN timestamps rejected
  assert.deepEqual(resolveStylusDoubleTapAction('canvas', 0, 500), {
    action: 'none',
    accepted: false,
    nextLastTapMs: 500
  });
  assert.deepEqual(resolveStylusDoubleTapAction('canvas', Number.NaN, 500), {
    action: 'none',
    accepted: false,
    nextLastTapMs: 500
  });

  // Formatting collapses trailing spaces and excess blank lines
  assert.equal(formatStylusQuickNoteForDraft('  line 1   \n\n\n\nline 2\t\n  '), 'line 1\n\nline 2');
  assert.equal(formatStylusQuickNoteForDraft('   \n\t  '), '');
  assert.ok(formatStylusQuickNoteForDraft('x'.repeat(MAX_STYLUS_QUICK_NOTE_CHARS + 500)).length <= MAX_STYLUS_QUICK_NOTE_CHARS);

  // Atomic draft merge with separator and exact boundary
  assert.deepEqual(planStylusNoteDraftMerge('', 'Quick note', 10), {
    nextDraft: 'Quick note',
    inserted: true,
    capacityExceeded: false
  });
  assert.deepEqual(planStylusNoteDraftMerge('Hello', 'World', 11), {
    nextDraft: 'Hello\nWorld',
    inserted: true,
    capacityExceeded: false
  });
  // Full draft: refuses without truncating note
  assert.deepEqual(planStylusNoteDraftMerge('Hello', 'World', 10), {
    nextDraft: 'Hello',
    inserted: false,
    capacityExceeded: true
  });
  // Trailing whitespace avoids extra newline
  assert.deepEqual(planStylusNoteDraftMerge('Hello ', 'World', 11), {
    nextDraft: 'Hello World',
    inserted: true,
    capacityExceeded: false
  });
  // Blank note is a clean no-op, not capacity exceeded
  assert.deepEqual(planStylusNoteDraftMerge('Hello', '   ', 5), {
    nextDraft: 'Hello',
    inserted: false,
    capacityExceeded: false
  });
});

test('SEMANTIC_HAPTIC_SPECS, shouldEmitSemanticHaptic, and Haptics.semantic() honor reduceHaptics, desktop pointer, and coalescing', async () => {
  const validTiers = new Set(HAPTIC_TIER_ORDER);
  assert.equal(SEMANTIC_HAPTIC_EVENT_ORDER.length, 14);
  for (const ev of SEMANTIC_HAPTIC_EVENT_ORDER) {
    const spec = getSemanticHapticSpec(ev);
    assert.equal(spec.event, ev);
    assert.equal(spec, SEMANTIC_HAPTIC_SPECS[ev]);
    assert.ok(validTiers.has(spec.tier), `${ev} has valid tier ${spec.tier}`);
    assert.ok(spec.minIntervalMs >= 20 && spec.minIntervalMs <= 500);
  }

  // reduceHaptics suppresses non-critical feedback while preserving warning and error
  assert.equal(shouldEmitSemanticHaptic(true, true, false, 'command_execute', 1000, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, true, false, 'drop_accept', 1000, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, true, false, 'drop_limit_hit', 1000, 0), true);
  assert.equal(shouldEmitSemanticHaptic(true, true, false, 'action_blocked', 1000, 0), true);
  assert.equal(shouldEmitSemanticHaptic(true, true, false, 'connection_lost', 1000, 0), true);

  // desktopPointer suppresses only events marked suppressOnDesktopPointer
  assert.equal(shouldEmitSemanticHaptic(true, false, true, 'pane_focus_cycle', 1000, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, false, true, 'command_execute', 1000, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, false, true, 'drop_accept', 1000, 0), true);
  assert.equal(shouldEmitSemanticHaptic(true, false, true, 'approval_destructive', 1000, 0), true);

  // Coalescing window & disabled/NaN guards
  assert.equal(shouldEmitSemanticHaptic(false, false, false, 'drop_accept', 1000, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, false, false, 'drop_accept', Number.NaN, 0), false);
  assert.equal(shouldEmitSemanticHaptic(true, false, false, 'drop_accept', 1059, 1000), false);
  assert.equal(shouldEmitSemanticHaptic(true, false, false, 'drop_accept', 1060, 1000), true);

  // Live Haptics.ets wrapper check with mock vibrator
  const calls = [];
  globalThis.__wave70VibratorMock = {
    isSupportEffectSync: () => true,
    startVibration: (effect, attr) => {
      calls.push({ effect, attr });
      return Promise.resolve();
    }
  };
  const { Haptics } = await import('../entry/src/main/ets/platform/Haptics.ets');
  Haptics.setEnabled(true);
  Haptics.setReduceHaptics(false);
  Haptics.setDesktopPointerActive(true);
  Haptics.semantic('command_execute');
  assert.equal(calls.length, 0);

  Haptics.setReduceHaptics(true);
  Haptics.setDesktopPointerActive(false);
  Haptics.semantic('drop_accept');
  assert.equal(calls.length, 0);
  Haptics.semantic('action_blocked');
  assert.equal(calls.length, 1);

  Haptics.setReduceHaptics(false);
  // Rapid duplicate semantic event is coalesced
  Haptics.semantic('action_blocked');
  assert.equal(calls.length, 1);

  // Tier-coalesced call must NOT consume the semantic cooldown window for a different semantic event
  const origDateNow = Date.now;
  let fakeNow = origDateNow() + 10000;
  Date.now = () => fakeNow;
  try {
    Haptics.semantic('action_blocked'); // tier 'warning' emits at fakeNow (lastEmitByTier[warning]=fakeNow, warning minIntervalMs=60)
    assert.equal(calls.length, 2);
    fakeNow += 20; // within warning tier 60ms coalescing window
    Haptics.semantic('drop_limit_hit'); // tier 'warning' -> suppressed by tier coalescing; must NOT set lastEmitBySemantic['drop_limit_hit']
    assert.equal(calls.length, 2);
    fakeNow += 50; // total +70ms from action_blocked (past tier 60ms), only +50ms from suppressed drop_limit_hit (< 180ms semantic cooldown)
    Haptics.semantic('drop_limit_hit'); // MUST emit because prior call was tier-coalesced, not emitted
    assert.equal(calls.length, 3);
  } finally {
    Date.now = origDateNow;
  }

  // Synchronous vibration throw must NOT consume tier or semantic cooldowns (P2-03)
  let throwOnce = true;
  const origStart = globalThis.__wave70VibratorMock.startVibration;
  globalThis.__wave70VibratorMock.startVibration = (effect, attr) => {
    if (throwOnce) {
      throwOnce = false;
      throw new Error('transient vibrator error');
    }
    return origStart(effect, attr);
  };
  Date.now = () => fakeNow;
  try {
    fakeNow += 1000;
    const beforeThrow = calls.length;
    Haptics.semantic('drop_limit_hit'); // throws synchronously; must NOT consume cooldowns
    assert.equal(calls.length, beforeThrow);
    Haptics.semantic('drop_limit_hit'); // immediate retry MUST be attempted and succeed
    assert.equal(calls.length, beforeThrow + 1);
    Haptics.semantic('drop_limit_hit'); // third immediate call IS coalesced by the successful retry
    assert.equal(calls.length, beforeThrow + 1);
  } finally {
    globalThis.__wave70VibratorMock.startVibration = origStart;
    Date.now = origDateNow;
  }

  // Restore defaults cleanly
  Haptics.setEnabled(true);
  Haptics.setReduceHaptics(false);
  Haptics.setDesktopPointerActive(false);
});

test('filterShortcutCatalog matches translated titles, keycap labels, categories, and returns empty array on misses', () => {
  const groups = groupedShortcutCatalog(true);
  assert.ok(groups.length >= 4);
  const dict = JSON.parse(readRepoFile('entry/src/main/resources/en_US/element/workstation_keyboard_batch.json'));
  const map = new Map(dict.string.map((entry) => [entry.name, entry.value]));
  const translate = (k) => map.get(k) || k;

  // Empty/whitespace query returns shallow copy with all groups
  const all = filterShortcutCatalog(groups, '   ', translate);
  assert.equal(all.length, groups.length);
  assert.notEqual(all, groups);

  // Multi-token match combining translated title and keycap / category
  const firstGroup = groups[0];
  const firstItem = firstGroup.items[0];
  const titleWord = translate(firstItem.titleKey).split(/\s+/)[0];
  const keyToken = firstItem.keys[0];
  const matched = filterShortcutCatalog(groups, `${titleWord} ${keyToken}`, translate);
  assert.ok(matched.length >= 1);
  assert.ok(matched.some((g) => g.items.some((it) => it.id === firstItem.id)));

  // Zero-match query returns empty array
  assert.deepEqual(filterShortcutCatalog(groups, 'zzzz_no_such_shortcut_9999', translate), []);

  // Case-insensitive category match
  const catMatched = filterShortcutCatalog(groups, firstGroup.category.toUpperCase(), translate);
  assert.ok(catMatched.some((g) => g.category === firstGroup.category));
});

test('Wave 69 ma-review fix #1: scoped disconnect preserves another live hub envelope and pending drops', async () => {
  const hub = new DetachedWindowSyncHub();
  hub.publishMainSelection('scope-b', 'hub-b', 'm2', 's2', 'Live Hub B', 2, 200);
  assert.notEqual(
    hub.enqueueCrossWindowDrop('scope-b', 'hub-b', { kind: 'todo_item', id: 'b-1', title: 'Keep B' }, 210),
    null
  );

  const updates = [];
  await runReconcileScopeLifecycle(
    hub,
    'scope-a',
    'hub-a',
    false,
    [],
    (env) => { updates.push(env); },
    () => false,
    async () => {},
    () => true
  );

  // Disconnecting scope-a MUST NOT wipe scope-b
  assert.equal(hub.currentEnvelope?.ownerScope, 'scope-b');
  assert.equal(hub.currentEnvelope?.hubId, 'hub-b');
  assert.equal(hub.pendingDropCount, 1);
  assert.equal(updates.length, 1);
  assert.equal(updates[0]?.ownerScope, 'scope-b');

  // Empty scope with hub-only disconnect clears only matching hub
  hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'Hub A', 1, 300);
  await runReconcileScopeLifecycle(
    hub,
    '   ',
    'hub-a',
    false,
    [],
    (env) => { updates.push(env); },
    () => false,
    async () => {},
    () => true
  );
  assert.equal(hub.currentEnvelope, null);
  assert.equal(updates[1], null);

  // P2-R2-01: disconnect with a newer scope on hub-a MUST still clear hub-a's prior-scope envelope
  hub.publishMainSelection('old-scope-a', 'hub-a', 'm1', 's1', 'Old Hub A', 1, 400);
  await runReconcileScopeLifecycle(
    hub,
    'new-scope-a',
    'hub-a',
    false,
    [],
    (env) => { updates.push(env); },
    () => false,
    async () => {},
    () => true
  );
  assert.equal(hub.currentEnvelope, null);
  assert.equal(updates[2], null);

  // P2-R2-01: disconnect with mismatched scope on hub-a MUST still preserve unrelated live hub-b
  hub.publishMainSelection('scope-b', 'hub-b', 'm2', 's2', 'Live Hub B', 2, 500);
  await runReconcileScopeLifecycle(
    hub,
    'new-scope-a',
    'hub-a',
    false,
    [],
    (env) => { updates.push(env); },
    () => false,
    async () => {},
    () => true
  );
  assert.equal(hub.currentEnvelope?.ownerScope, 'scope-b');
  assert.equal(hub.currentEnvelope?.hubId, 'hub-b');
  assert.equal(updates[3]?.hubId, 'hub-b');

  // P2-R2-02: connected primary-owner switch replaces single main-window envelope and emits null
  hub.publishMainSelection('scope-a', 'hub-a', 'm1', 's1', 'Primary A', 1, 600);
  await runReconcileScopeLifecycle(
    hub,
    'scope-b',
    'hub-b',
    true,
    [],
    (env) => { updates.push(env); },
    () => false,
    async () => {},
    () => true
  );
  assert.equal(hub.currentEnvelope, null);
  assert.equal(updates[4], null);

  // NativeFloatWindow forwards the updated envelope directly
  const nfw = readRepoFile('entry/src/main/ets/platform/NativeFloatWindow.ets');
  assert.match(nfw, /\(env:\s*DetachedSyncEnvelope\s*\|\s*null\):\s*void\s*=>\s*\{\s*this\.applySyncEnvelope\(env\);\s*\}/);
});

test('Wave 69 ma-review fix #2: FoldInspectorPanel disposes before owner-guarded zero swarm pulse (P2-R2-03)', () => {
  const src = readRepoFile('entry/src/main/ets/components/FoldInspectorPanel.ets');
  const match = src.match(/aboutToDisappear\(\):\s*void\s*\{([\s\S]*?)\n  \}/);
  assert.ok(match, 'aboutToDisappear block missing');
  const body = match[1];
  const disposeIdx = body.indexOf('this.swarmController.dispose();');
  const resetIdx = body.indexOf('this.swarmModel.reset();');
  const pulseIdx = body.indexOf('this.floatWindow.publishSwarmPulse(owner.scope(), owner.profile.id, 0, 0, 0);');
  assert.ok(disposeIdx >= 0 && resetIdx >= 0 && pulseIdx > disposeIdx && pulseIdx > resetIdx);
  assert.match(body, /activeEnv\.ownerScope === owner\.scope\(\) &&/);
  assert.match(body, /activeEnv\.hubId === owner\.profile\.id/);
});

test('Wave 69 ma-review fix #3: duplicateExistingCount separates quiet repeat drops from rejected drops', () => {
  const item = { kind: 'todo_item', id: 'todo-70', title: 'Repeat Item' };
  const envelope = serializeCrossPaneDrop(item);
  const existingKeys = new Set([crossPaneDropIdentityKey(item)]);
  const repeat = normalizeExternalDropToComposer(
    [{ kind: 'text', text: envelope }],
    existingKeys
  );
  assert.equal(repeat.structured.length, 0);
  assert.equal(repeat.snippets.length, 0);
  assert.equal(repeat.duplicateExistingCount, 1);
  assert.equal(repeat.rejectedCount, 0);

  // Within-batch duplicate (not already present) still counts in rejectedCount
  const batchDup = normalizeExternalDropToComposer(
    [
      { kind: 'text', text: envelope },
      { kind: 'text', text: envelope }
    ],
    new Set()
  );
  assert.equal(batchDup.structured.length, 1);
  assert.equal(batchDup.duplicateExistingCount, 0);
  assert.equal(batchDup.rejectedCount, 1);

  const controllers = readRepoFile('entry/src/main/ets/components/ConversationControllers.ets');
  assert.match(controllers, /norm\.duplicateExistingCount > 0 && totalRejected === 0 && !\(host\.model\.demo && norm\.attachments\.length > 0\)/);
  assert.match(controllers, /Haptics\.semantic\('drop_accept'\)/);
  assert.match(controllers, /Haptics\.semantic\('drop_limit_hit'\)/);
  assert.match(controllers, /Haptics\.semantic\('action_blocked'\)/);
});

test('Wave 70 ShortcutCheatSheetHud wiring, 4-locale strings, and line ratchets stay compliant', () => {
  const hud = readRepoFile('entry/src/main/ets/components/ShortcutCheatSheetHud.ets');
  assert.match(hud, /Search\(\{/);
  assert.match(hud, /CancelButtonStyle\.INPUT/);
  assert.match(hud, /\.textFont\(/);
  assert.match(hud, /\.placeholderFont\(/);
  assert.match(hud, /accessibilityText\(tr\('workstation_shortcuts_filter_placeholder'\)\)/);
  assert.match(hud, /id\('shortcut\.hud\.filter'\)/);
  assert.match(hud, /id\('shortcut\.hud\.empty'\)/);
  assert.doesNotMatch(hud, /\bButton\s*\(/);
  assert.doesNotMatch(hud, /shortcut\.hud\.filter_clear/);
  assert.match(hud, /filterShortcutCatalog\(/);
  assert.match(hud, /\.minFontScale\(Tokens\.typeMinScale\('secondary'\)\)/);
  assert.match(hud, /\.maxFontScale\(Tokens\.typeMaxScale\('secondary'\)\)/);
  assert.match(hud, /constraintSize\(\{\s*minHeight:\s*44\s*\}\)/);
  assert.match(hud, /Haptics\.semantic\('command_execute'\)/);

  for (const locale of ['base', 'en_US', 'zh_CN', 'ja_JP']) {
    const json = JSON.parse(readRepoFile(`entry/src/main/resources/${locale}/element/workstation_keyboard_batch.json`));
    const keys = new Set(json.string.map((entry) => entry.name));
    assert.ok(keys.has('workstation_shortcuts_filter_placeholder'), `${locale} missing placeholder`);
    assert.ok(keys.has('workstation_shortcuts_filter_empty'), `${locale} missing empty label`);
  }

  // Protected line ratchets untouched
  const indexLines = readRepoFile('entry/src/main/ets/pages/Index.ets').split('\n').length;
  const convLines = readRepoFile('entry/src/main/ets/components/Conversation.ets').split('\n').length;
  assert.ok(indexLines < 6800, `Index.ets line count ${indexLines} must stay < 6800`);
  assert.ok(convLines < 6500, `Conversation.ets line count ${convLines} must stay < 6500`);

  // Haptics.ets keeps only its 2 allowed imports for haptic-tiers.test.mjs hook
  const hapticsSrc = readRepoFile('entry/src/main/ets/platform/Haptics.ets');
  const importMatches = hapticsSrc.match(/^import\s/mg) || [];
  assert.equal(importMatches.length, 2);
});
