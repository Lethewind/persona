import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { registerHooks } from 'node:module';
import test from 'node:test';

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (
      context.parentURL &&
      !context.parentURL.startsWith('data:') &&
      specifier.startsWith('.') &&
      !/\.(ets|ts|js|mjs)$/.test(specifier)
    ) {
      const candidate = new URL(specifier + '.ts', context.parentURL);
      if (existsSync(candidate)) {
        return { url: candidate.href, shortCircuit: true };
      }
    }
    return nextResolve(specifier, context);
  }
});

const {
  ALL_FOLD_DISPLAY_MODES,
  ALL_FOLD_STATUSES,
  FOLD_DISPLAY_MODE_COORDINATION,
  FOLD_DISPLAY_MODE_FULL,
  FOLD_DISPLAY_MODE_GLOBAL_FULL,
  FOLD_DISPLAY_MODE_MAIN,
  FOLD_STATUS_EXPANDED,
  FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED,
  FOLD_STATUS_EXPANDED_WITH_SECOND_HALF_FOLDED,
  FOLD_STATUS_FOLDED,
  FOLD_STATUS_FOLDED_WITH_SECOND_EXPANDED,
  FOLD_STATUS_FOLDED_WITH_SECOND_HALF_FOLDED,
  FOLD_STATUS_HALF_FOLDED,
  FOLD_STATUS_HALF_FOLDED_WITH_SECOND_EXPANDED,
  FOLD_STATUS_HALF_FOLDED_WITH_SECOND_HALF_FOLDED,
  NARROW_STACK_MAX_WIDTH_VP,
  classifyFoldPosture,
  resolveFoldLayout,
  resolveTriFoldMatrixEntry
} = await import('../entry/src/main/ets/core/FoldPosture.ts');

const {
  MASTER_DETENT_BALANCED,
  MASTER_DETENT_COMPACT,
  MASTER_DETENT_WIDE,
  applyInspectorDragWidth,
  applyInspectorOpenForPosture,
  applyInspectorTabForPosture,
  applyMasterDragWidth,
  clampMasterWidth,
  createDefaultWorkstationLayout,
  createWorkstationHydrationDirty,
  deserializeWorkstationLayout,
  hasAnyWorkstationDirty,
  hasSavedInspectorOpenForPosture,
  mergeWorkstationLayoutHydration,
  resolveInspectorOpenForPosture,
  resolveInspectorTabForPosture,
  resolveMasterWidth,
  resolvePreferredInspectorWidth,
  resolvePreferredMasterWidth,
  serializeWorkstationLayout,
  snapMasterWidthOnRelease,
  solveThreePaneBudget
} = await import('../entry/src/main/ets/core/WorkstationLayout.ts');

const {
  TRI_FOLD_TRANSITION_DEBOUNCE_MS,
  TriFoldPostureStabilizer,
  captureCockpitContinuity,
  planPostureTransition,
  reconcileHydrationPlan,
  restoreCockpitContinuity
} = await import('../entry/src/main/ets/core/TriFoldCockpit.ts');

const readText = (rel) => readFileSync(new URL('../' + rel, import.meta.url), 'utf8');

function createFakeScheduler(startMs = 5000) {
  let nowMs = startMs;
  let nextId = 1;
  const timers = new Map();
  const pending = () => [...timers.values()].sort((a, b) => a.at - b.at || a.id - b.id);
  return {
    now: () => nowMs,
    setTimeout(fn, delayMs) {
      const safeDelay = Math.max(0, Number(delayMs) || 0);
      const id = nextId++;
      timers.set(id, { id, at: nowMs + safeDelay, delayMs: safeDelay, fn });
      return id;
    },
    clearTimeout(id) { timers.delete(id); },
    pending,
    advanceBy(ms) {
      const target = nowMs + ms;
      while (true) {
        const next = pending()[0];
        if (!next || next.at > target) break;
        nowMs = next.at;
        timers.delete(next.id);
        next.fn();
      }
      nowMs = target;
    }
  };
}

test('60-cell matrix (10 FoldStatus x 6 FoldDisplayMode), exact classifications, boundaries & conflicts', () => {
  assert.equal(NARROW_STACK_MAX_WIDTH_VP, 560);
  assert.deepEqual([...ALL_FOLD_STATUSES], [0, 1, 2, 3, 11, 12, 13, 21, 22, 23]);
  assert.deepEqual([...ALL_FOLD_DISPLAY_MODES], [0, 1, 2, 3, 4, 5]);
  const dualAxis = new Set([
    FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, FOLD_STATUS_FOLDED_WITH_SECOND_EXPANDED,
    FOLD_STATUS_HALF_FOLDED_WITH_SECOND_EXPANDED, FOLD_STATUS_EXPANDED_WITH_SECOND_HALF_FOLDED,
    FOLD_STATUS_FOLDED_WITH_SECOND_HALF_FOLDED, FOLD_STATUS_HALF_FOLDED_WITH_SECOND_HALF_FOLDED
  ]);
  const angledStatuses = new Set([
    FOLD_STATUS_EXPANDED_WITH_SECOND_HALF_FOLDED,
    FOLD_STATUS_HALF_FOLDED_WITH_SECOND_EXPANDED,
    FOLD_STATUS_HALF_FOLDED_WITH_SECOND_HALF_FOLDED
  ]);

  for (const w of [
    { widthClass: 'sm', windowWidthVp: 360 },
    { widthClass: 'md', windowWidthVp: 707 },
    { widthClass: 'lg', windowWidthVp: 1080 },
    { widthClass: 'lg', windowWidthVp: 420 }
  ]) {
    for (const status of ALL_FOLD_STATUSES) {
      for (const mode of ALL_FOLD_DISPLAY_MODES) {
        const hover = status === FOLD_STATUS_HALF_FOLDED || status === FOLD_STATUS_FOLDED_WITH_SECOND_HALF_FOLDED;
        const input = {
          widthClass: w.widthClass, windowWidthVp: w.windowWidthVp, windowHeightVp: 780,
          isFoldable: true, foldStatus: status, foldDisplayMode: mode, nativeHoverAvailable: hover
        };
        const desc = resolveTriFoldMatrixEntry(input);
        assert.equal(desc.foldStatus, status);
        assert.equal(desc.foldDisplayMode, mode);
        assert.equal(desc.hingeCount, dualAxis.has(status) || mode === FOLD_DISPLAY_MODE_GLOBAL_FULL ? 2 : 1);
        if (w.windowWidthVp < NARROW_STACK_MAX_WIDTH_VP) {
          assert.equal(desc.posture, 'cover');
          assert.equal(desc.screenTier, 'single');
          assert.equal(desc.preservesInspector, false);
        } else if (angledStatuses.has(status) && w.windowWidthVp >= 820) {
          assert.equal(desc.posture, 'trifold_angled');
          assert.equal(desc.screenTier, 'triple');
          assert.equal(desc.preservesInspector, true);
        } else if (hover) {
          assert.equal(desc.posture, 'hover_tabletop');
          assert.equal(desc.screenTier, 'dual');
          assert.equal(desc.preservesInspector, true);
        } else if (angledStatuses.has(status)) {
          assert.equal(desc.posture, 'book_half_open');
          assert.equal(desc.screenTier, 'dual');
          assert.equal(desc.preservesInspector, true);
        } else if (w.windowWidthVp >= 820 && (mode === FOLD_DISPLAY_MODE_GLOBAL_FULL || status === FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED || w.windowWidthVp >= 920)) {
          assert.equal(desc.posture, 'trifold_unfolded');
          assert.equal(desc.screenTier, 'triple');
          assert.equal(desc.preservesInspector, true);
        } else {
          assert.equal(desc.posture, 'dual_unfolded');
          assert.equal(desc.screenTier, 'dual');
          assert.equal(desc.preservesInspector, true);
        }
      }
    }
  }

  for (const [w, expected] of [[0, 'dual_unfolded'], [559, 'cover'], [560, 'dual_unfolded'], [561, 'dual_unfolded']]) {
    assert.equal(classifyFoldPosture({
      widthClass: 'md', windowWidthVp: w, isFoldable: true,
      foldStatus: FOLD_STATUS_FOLDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_MAIN, nativeHoverAvailable: false
    }), expected);
    assert.equal(classifyFoldPosture({
      widthClass: 'md', windowWidthVp: w, isFoldable: true,
      foldStatus: FOLD_STATUS_FOLDED, foldDisplayMode: FOLD_DISPLAY_MODE_COORDINATION, nativeHoverAvailable: false
    }), expected);
  }

  // Conflicting signals (including hover=true with EXPANDED must NOT become hover_tabletop)
  assert.equal(classifyFoldPosture({
    widthClass: 'md', windowWidthVp: 707, isFoldable: true,
    foldStatus: FOLD_STATUS_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_FULL, nativeHoverAvailable: true
  }), 'dual_unfolded');
  assert.equal(classifyFoldPosture({
    widthClass: 'lg', windowWidthVp: 1080, isFoldable: true,
    foldStatus: FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_COORDINATION, nativeHoverAvailable: false
  }), 'trifold_unfolded');
  assert.equal(classifyFoldPosture({
    widthClass: 'lg', windowWidthVp: 1080, isFoldable: true,
    foldStatus: FOLD_STATUS_FOLDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_GLOBAL_FULL, nativeHoverAvailable: false
  }), 'trifold_unfolded');

  assert.equal(resolveTriFoldMatrixEntry({
    widthClass: 'md', windowWidthVp: 707, isFoldable: true, foldStatus: 99, foldDisplayMode: FOLD_DISPLAY_MODE_FULL, nativeHoverAvailable: false
  }).hingeCount, 1);
  const nonFold = resolveTriFoldMatrixEntry({
    widthClass: 'sm', windowWidthVp: 366, isFoldable: false, foldStatus: FOLD_STATUS_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_FULL, nativeHoverAvailable: false
  });
  assert.equal(nonFold.hingeCount, 0);
  assert.equal(nonFold.screenTier, 'single');
});

test('solveThreePaneBudget exhaustive sweep, priority invariants, re-expansion & unmeasured/invalid widths', () => {
  for (let width = 1; width <= 1600; width += 1) {
    for (const wantsInspector of [false, true]) {
      for (const supportsInspector of [false, true]) {
        for (const userCollapsed of [false, true]) {
          const b = solveThreePaneBudget({
            windowWidthVp: width, railWidthVp: 64, preferredMasterWidthVp: 288,
            masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340,
            preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480,
            wantsInspector, supportsInspector, userCollapsed
          });
          for (const v of [b.masterWidth, b.detailWidth, b.inspectorWidth]) {
            assert.ok(Number.isFinite(v) && v >= 0, `invalid width ${v} at ${width}`);
          }
          assert.ok(b.masterWidth + b.detailWidth + b.inspectorWidth <= width);
          if (width >= 64 + 340) {
            assert.equal(b.masterWidth + b.detailWidth + b.inspectorWidth, width, `wasted space at ${width}`);
            assert.ok(b.detailWidth >= 340);
          }
          if (userCollapsed) assert.equal(b.collapsedRail, true);
          assert.equal(b.showInspector, b.inspectorWidth > 0);
          if (b.showInspector) {
            assert.ok(b.inspectorWidth >= 240 && b.inspectorWidth <= 480);
          }
          if (!wantsInspector || !supportsInspector) {
            assert.equal(b.showInspector, false);
            assert.equal(b.inspectorWidth, 0);
          } else {
            if (!userCollapsed && width >= 288 + 340 + 320) {
              assert.equal(b.collapsedRail, false);
              assert.equal(b.inspectorWidth, 320);
            } else if (width >= 64 + 340 + 320) {
              assert.equal(b.collapsedRail, true);
              assert.equal(b.inspectorWidth, 320);
            } else if (width >= 64 + 340 + 240) {
              assert.equal(b.collapsedRail, true);
              assert.equal(b.showInspector, true);
              assert.equal(b.inspectorWidth, width - 64 - 340);
            } else {
              assert.equal(b.showInspector, false);
            }
          }
          if (!b.collapsedRail) assert.ok(b.masterWidth >= 244);
        }
      }
    }
  }

  // Exact collapse-before-shrink (900vp), cramped (600vp), sub-min (500vp), and 840->1080 sequence
  const p900 = solveThreePaneBudget({ windowWidthVp: 900, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480, wantsInspector: true, supportsInspector: true, userCollapsed: false });
  assert.deepEqual(p900, { masterWidth: 64, detailWidth: 516, inspectorWidth: 320, collapsedRail: true, showInspector: true });
  const cramped = solveThreePaneBudget({ windowWidthVp: 600, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480, wantsInspector: true, supportsInspector: true, userCollapsed: false });
  assert.deepEqual(cramped, { masterWidth: 64, detailWidth: 536, inspectorWidth: 0, collapsedRail: true, showInspector: false });
  for (const wants of [false, true]) {
    const b500 = solveThreePaneBudget({ windowWidthVp: 500, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480, wantsInspector: wants, supportsInspector: true, userCollapsed: false });
    assert.deepEqual(b500, { masterWidth: 64, detailWidth: 436, inspectorWidth: 0, collapsedRail: true, showInspector: false });
  }
  const at840 = solveThreePaneBudget({ windowWidthVp: 840, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480, wantsInspector: true, supportsInspector: true, userCollapsed: false });
  assert.equal(at840.collapsedRail, true);
  const at1080 = solveThreePaneBudget({ windowWidthVp: 1080, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, inspectorMinVp: 240, inspectorMaxVp: 480, wantsInspector: true, supportsInspector: true, userCollapsed: false });
  assert.deepEqual(at1080, { masterWidth: 288, detailWidth: 472, inspectorWidth: 320, collapsedRail: false, showInspector: true });

  // Unmeasured / negative / NaN / Infinity widths safely hide inspector (placeholder detailMin = 320)
  for (const badW of [0, -100, NaN, Infinity]) {
    const u = solveThreePaneBudget({ windowWidthVp: badW, railWidthVp: 64, preferredMasterWidthVp: NaN, masterMinVp: 244, masterMaxVp: 420, detailMinVp: NaN, preferredInspectorWidthVp: NaN, wantsInspector: true, supportsInspector: true, userCollapsed: false });
    assert.deepEqual(u, { masterWidth: 244, detailWidth: 320, inspectorWidth: 0, collapsedRail: false, showInspector: false });
  }
});

test('WorkstationLayout v2 persistence, strict parsing, hostile JSON, clamping & async hydration merge', () => {
  assert.deepEqual([MASTER_DETENT_COMPACT, MASTER_DETENT_BALANCED, MASTER_DETENT_WIDE], [244, 288, 340]);
  let state = createDefaultWorkstationLayout();
  state = applyInspectorDragWidth(state, 'trifold_unfolded', 600, 1080, 288, 340);
  assert.equal(state.widthsByPosture['trifold_unfolded'], 452); // clamped to budget max
  state = applyInspectorDragWidth(state, 'trifold_unfolded', 100, 1080, 288, 340);
  assert.equal(state.widthsByPosture['trifold_unfolded'], 240); // clamped to min
  state = applyInspectorDragWidth(state, 'trifold_unfolded', 440, 1080, 288, 340);
  state = applyMasterDragWidth(state, 'trifold_unfolded', 340, 220, 420);
  state = applyInspectorTabForPosture(state, 'trifold_unfolded', 2);
  state = applyInspectorOpenForPosture(state, 'dual_unfolded', false);
  assert.equal(resolvePreferredMasterWidth(state, 'trifold_unfolded', 288), 340);
  assert.equal(resolvePreferredMasterWidth(state, 'dual_unfolded', 276), 276);
  assert.equal(resolveMasterWidth(state, 'trifold_unfolded', 288), 340);
  assert.equal(resolvePreferredInspectorWidth(state, 'trifold_unfolded', 316), 440);
  assert.equal(resolveInspectorTabForPosture(state, 'trifold_unfolded', 0), 2);
  assert.equal(resolveInspectorOpenForPosture(state, 'dual_unfolded', true), false);
  assert.equal(hasSavedInspectorOpenForPosture(state, 'dual_unfolded'), true);
  assert.equal(hasSavedInspectorOpenForPosture(state, 'cover'), false);
  assert.equal(snapMasterWidthOnRelease(252, 220, 420), 244);
  assert.equal(snapMasterWidthOnRelease(296, 220, 420), 288);
  assert.equal(snapMasterWidthOnRelease(330, 220, 420), 340);
  assert.equal(clampMasterWidth(999, 220, 420), 420);
  assert.equal(clampMasterWidth(100, 220, 420), 220);

  // Round-trip, v1 migration, unversioned legacy compat, invalid inputs & version gate
  assert.deepEqual(deserializeWorkstationLayout(serializeWorkstationLayout(state)), state);
  const v1 = deserializeWorkstationLayout(JSON.stringify({ v: 1, widths: { dual_unfolded: 300 }, maximized: { dual_unfolded: true }, restores: { dual_unfolded: 268 }, codeDetached: true }));
  assert.equal(v1.widthsByPosture['dual_unfolded'], 300);
  assert.equal(v1.codeDetached, true);
  assert.deepEqual(deserializeWorkstationLayout(JSON.stringify({ widths: { trifold_unfolded: 320 } })).widthsByPosture, { trifold_unfolded: 320 });
  for (const bad of [null, '', 'not-json', '[]', JSON.stringify({ v: 99, widths: { trifold_unfolded: 320 } }), JSON.stringify({ v: '2', widths: { trifold_unfolded: 320 } })]) {
    assert.deepEqual(deserializeWorkstationLayout(bad), createDefaultWorkstationLayout());
  }
  const badMaps = deserializeWorkstationLayout(JSON.stringify({ v: 2, widths: 'oops', masterWidths: [1, 2], inspectorTabs: 5, inspectorOpen: null }));
  assert.deepEqual(badMaps, createDefaultWorkstationLayout());

  // Literal hostile JSON including __proto__.polluted
  const rawHostile = '{"v":2,' +
    '"widths":{"trifold_unfolded":320,"__proto__":{"polluted":1},"constructor":320,"prototype":320,"bad":320,"dual_unfolded":"320"},' +
    '"masterWidths":{"trifold_unfolded":300,"cover":9999,"bad":280,"dual_unfolded":[300]},' +
    '"inspectorTabs":{"trifold_unfolded":2,"dual_unfolded":1.5,"straight":9,"cover":null,"hover_tabletop":false,"book_half_open":"","trifold_angled":"1"},' +
    '"inspectorOpen":{"trifold_unfolded":true,"dual_unfolded":"yes","bad":true}}';
  const sanitized = deserializeWorkstationLayout(rawHostile);
  assert.equal(({}).polluted, undefined);
  assert.equal(Object.prototype.hasOwnProperty.call(sanitized.widthsByPosture, '__proto__'), false);
  assert.equal(Object.keys(sanitized.widthsByPosture).includes('constructor'), false);
  assert.equal(Object.keys(sanitized.widthsByPosture).includes('prototype'), false);
  assert.equal(sanitized.widthsByPosture['trifold_unfolded'], 320);
  assert.equal(sanitized.widthsByPosture['dual_unfolded'], undefined);
  assert.equal(sanitized.masterWidthsByPosture['cover'], undefined); // 9999 > MASTER_MAX_WIDTH_VP rejected
  assert.equal(sanitized.masterWidthsByPosture['trifold_unfolded'], 300);
  assert.deepEqual(sanitized.inspectorTabByPosture, { trifold_unfolded: 2 });
  assert.deepEqual(sanitized.inspectorOpenByPosture, { trifold_unfolded: true });

  assert.deepEqual(deserializeWorkstationLayout(JSON.stringify({ v: 2, inspectorTabs: { trifold_unfolded: 2, dual_unfolded: 3 } })).inspectorTabByPosture, { trifold_unfolded: 2 });
  const loaded = deserializeWorkstationLayout(serializeWorkstationLayout(
    applyInspectorTabForPosture(
      applyInspectorTabForPosture(applyInspectorOpenForPosture(applyInspectorDragWidth(createDefaultWorkstationLayout(), 'dual_unfolded', 300, 1080, 288, 340), 'trifold_unfolded', false), 'trifold_unfolded', 0),
      'dual_unfolded', 1
    )
  ));
  let local = createDefaultWorkstationLayout();
  local = applyInspectorTabForPosture(local, 'trifold_unfolded', 2);
  local = applyInspectorOpenForPosture(local, 'trifold_unfolded', true);
  const falseDirty = createWorkstationHydrationDirty();
  falseDirty.widths['dual_unfolded'] = false;
  assert.equal(hasAnyWorkstationDirty(falseDirty), false);
  const dirty = createWorkstationHydrationDirty();
  dirty.inspectorTabs['trifold_unfolded'] = true;
  dirty.inspectorOpen['trifold_unfolded'] = true;
  dirty.widths['dual_unfolded'] = true; // absent from local -> treated as deletion
  assert.equal(hasAnyWorkstationDirty(dirty), true);
  const merged = mergeWorkstationLayoutHydration(loaded, local, dirty);
  assert.equal(merged.inspectorTabByPosture['dual_unfolded'], 1); // unrelated saved preference preserved
  assert.equal(Object.prototype.hasOwnProperty.call(merged.widthsByPosture, 'dual_unfolded'), false); // deletion honored
  assert.equal(merged.inspectorTabByPosture['trifold_unfolded'], 2); // newer local tab wins
  assert.equal(merged.inspectorOpenByPosture['trifold_unfolded'], true); // newer local open wins
});

test('planPostureTransition handles cold start, angled, profile loss, narrow & continuity clamping', () => {
  let ws = createDefaultWorkstationLayout();
  ws = applyInspectorOpenForPosture(ws, 'trifold_unfolded', false);
  ws = applyInspectorTabForPosture(ws, 'trifold_unfolded', 2);
  ws = applyInspectorOpenForPosture(ws, 'trifold_angled', true);
  ws = applyInspectorTabForPosture(ws, 'trifold_angled', 1);
  ws = applyInspectorOpenForPosture(ws, 'dual_unfolded', false);
  ws = applyInspectorTabForPosture(ws, 'dual_unfolded', 1);
  const cover = resolveFoldLayout({ widthClass: 'sm', windowWidthVp: 360, isFoldable: true, foldStatus: FOLD_STATUS_FOLDED, foldDisplayMode: FOLD_DISPLAY_MODE_MAIN, nativeHoverAvailable: false });
  const dual = resolveFoldLayout({ widthClass: 'md', windowWidthVp: 707, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_FULL, nativeHoverAvailable: false });
  const angled = resolveFoldLayout({ widthClass: 'lg', windowWidthVp: 880, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED_WITH_SECOND_HALF_FOLDED, foldDisplayMode: FOLD_DISPLAY_MODE_GLOBAL_FULL, nativeHoverAvailable: true });
  const triple = resolveFoldLayout({ widthClass: 'lg', windowWidthVp: 1080, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_GLOBAL_FULL, nativeHoverAvailable: false });

  const cold = planPostureTransition({ previousPosture: '', nextLayout: triple, workstation: ws, oldWide: false, nextWide: true, currentInspectorOpen: false, currentInspectorUserToggled: false, currentInspectorTab: 0, currentCollapsed: false, currentInspectorCollapsedRail: false, hasProfile: true, narrowFullscreen: false });
  assert.deepEqual([cold.inspectorOpen, cold.inspectorUserToggled, cold.inspectorTab, cold.collapsed, cold.inspectorCollapsedRail], [false, true, 2, false, false]);
  const toAngled = planPostureTransition({ previousPosture: 'trifold_unfolded', nextLayout: angled, workstation: ws, oldWide: true, nextWide: true, currentInspectorOpen: cold.inspectorOpen, currentInspectorUserToggled: cold.inspectorUserToggled, currentInspectorTab: cold.inspectorTab, currentCollapsed: cold.collapsed, currentInspectorCollapsedRail: cold.inspectorCollapsedRail, hasProfile: true, narrowFullscreen: false });
  assert.deepEqual([toAngled.inspectorOpen, toAngled.inspectorUserToggled, toAngled.inspectorTab, toAngled.collapsed, toAngled.inspectorCollapsedRail], [true, true, 1, true, true]);
  const profileLost = planPostureTransition({ previousPosture: 'trifold_angled', nextLayout: angled, workstation: ws, oldWide: true, nextWide: true, currentInspectorOpen: true, currentInspectorUserToggled: true, currentInspectorTab: 1, currentCollapsed: true, currentInspectorCollapsedRail: true, hasProfile: false, narrowFullscreen: false });
  assert.deepEqual([profileLost.inspectorOpen, profileLost.inspectorUserToggled, profileLost.collapsed, profileLost.inspectorCollapsedRail], [true, true, false, false]);
  const userCollapsed = planPostureTransition({ previousPosture: 'trifold_unfolded', nextLayout: dual, workstation: ws, oldWide: true, nextWide: true, currentInspectorOpen: false, currentInspectorUserToggled: true, currentInspectorTab: 2, currentCollapsed: true, currentInspectorCollapsedRail: false, hasProfile: true, narrowFullscreen: false });
  assert.deepEqual([userCollapsed.collapsed, userCollapsed.inspectorCollapsedRail], [true, false]);
  const toCover = planPostureTransition({ previousPosture: 'dual_unfolded', nextLayout: cover, workstation: ws, oldWide: true, nextWide: false, currentInspectorOpen: true, currentInspectorUserToggled: true, currentInspectorTab: 1, currentCollapsed: true, currentInspectorCollapsedRail: true, hasProfile: true, narrowFullscreen: false });
  assert.deepEqual([toCover.inspectorOpen, toCover.inspectorUserToggled, toCover.collapsed, toCover.inspectorCollapsedRail, toCover.clearPhoneHeaderHeight], [false, false, false, false, true]);

  // Continuity clamps negative scroll & out-of-range tab while preserving selection/draft/anchor
  const snap = captureCockpitContinuity('m1:s1', 'Draft', 'msg-42', -5, 9, 'chat', 'cover');
  const restored = restoreCockpitContinuity({ ...snap, scrollOffsetVp: -3 }, ws, 'dual_unfolded');
  assert.deepEqual([restored.selectedKey, restored.draftText, restored.scrollAnchorId, restored.scrollOffsetVp, restored.inspectorTab], ['m1:s1', 'Draft', 'msg-42', 0, 1]);

  // reconcileHydrationPlan across all 4 (openDirty, tabDirty) combinations
  const basePlan = {
    nextPosture: 'trifold_unfolded', inspectorOpen: false, inspectorUserToggled: true,
    inspectorTab: 2, inspectorTabChanged: true, collapsed: true, inspectorCollapsedRail: true,
    clearNarrowFullscreen: true, clearPhoneHeaderHeight: true, shouldPreserveConversation: true
  };
  const cur = { inspectorOpen: true, inspectorUserToggled: false, inspectorTab: 1, collapsed: false, inspectorCollapsedRail: false };
  assert.equal(reconcileHydrationPlan(basePlan, false, false, cur), basePlan);
  const tabOnly = reconcileHydrationPlan(basePlan, false, true, cur);
  assert.deepEqual([tabOnly.inspectorOpen, tabOnly.inspectorTab, tabOnly.inspectorTabChanged, tabOnly.collapsed, tabOnly.clearNarrowFullscreen], [false, 1, false, true, true]);
  const openOnly = reconcileHydrationPlan(basePlan, true, false, cur);
  assert.deepEqual([openOnly.inspectorOpen, openOnly.inspectorUserToggled, openOnly.inspectorTab, openOnly.inspectorTabChanged, openOnly.collapsed, openOnly.inspectorCollapsedRail, openOnly.clearNarrowFullscreen, openOnly.clearPhoneHeaderHeight], [true, false, 2, true, false, false, false, false]);
  const bothDirty = reconcileHydrationPlan(basePlan, true, true, cur);
  assert.deepEqual([bothDirty.inspectorOpen, bothDirty.inspectorTab, bothDirty.inspectorTabChanged, bothDirty.collapsed, bothDirty.clearNarrowFullscreen, bothDirty.clearPhoneHeaderHeight], [true, 1, false, false, false, false]);
});

test('TriFoldPostureStabilizer dedupes cover, restarts debounce, caps maxWait, flushes & disposes', () => {
  assert.equal(TRI_FOLD_TRANSITION_DEBOUNCE_MS, 120);
  const sched = createFakeScheduler(1000);
  const committed = [];
  const onCommit = (l) => committed.push(`${l.posture}:${l.inspectorWidth}`);
  const stab = new TriFoldPostureStabilizer(sched, TRI_FOLD_TRANSITION_DEBOUNCE_MS);
  const cover = resolveFoldLayout({ widthClass: 'sm', windowWidthVp: 360, isFoldable: true, foldStatus: FOLD_STATUS_FOLDED, foldDisplayMode: FOLD_DISPLAY_MODE_MAIN, nativeHoverAvailable: false });
  const dual = resolveFoldLayout({ widthClass: 'md', windowWidthVp: 707, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_FULL, nativeHoverAvailable: false });
  const tripleNarrow = resolveFoldLayout({ widthClass: 'lg', windowWidthVp: 900, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_GLOBAL_FULL, nativeHoverAvailable: false });
  const tripleWide = resolveFoldLayout({ widthClass: 'lg', windowWidthVp: 1200, isFoldable: true, foldStatus: FOLD_STATUS_EXPANDED_WITH_SECOND_EXPANDED, foldDisplayMode: FOLD_DISPLAY_MODE_GLOBAL_FULL, nativeHoverAvailable: false });

  // Repeated identical cover & cover -> dual -> cover emit ZERO redundant commits
  assert.equal(stab.submit(cover, 360, onCommit), true);
  assert.equal(stab.submit(cover, 360, onCommit), false);
  assert.equal(stab.submit(dual, 707, onCommit), false);
  sched.advanceBy(40);
  assert.equal(stab.submit(cover, 360, onCommit), false);
  assert.equal(sched.pending().length, 0);
  assert.deepEqual(committed, ['cover:0']);

  // Empty flush is a no-op
  stab.flush();
  assert.deepEqual(committed, ['cover:0']);

  // True debounce restart (60ms -> resubmit -> 119ms no commit -> +1ms commits)
  assert.equal(stab.submit(dual, 707, onCommit), false);
  sched.advanceBy(60);
  assert.equal(stab.submit(dual, 707, onCommit), false);
  assert.equal(sched.pending().length, 1);
  sched.advanceBy(TRI_FOLD_TRANSITION_DEBOUNCE_MS - 1);
  assert.equal(committed.length, 1);
  sched.advanceBy(1);
  assert.deepEqual(committed, ['cover:0', 'dual_unfolded:268']);

  // maxWait caps continuous hinge flutter (3 * 120 = 360ms)
  assert.equal(stab.submit(tripleNarrow, 900, onCommit), false);
  sched.advanceBy(100);
  assert.equal(stab.submit(tripleWide, 1200, onCommit), false);
  sched.advanceBy(100);
  assert.equal(stab.submit(tripleNarrow, 900, onCommit), false);
  sched.advanceBy(100);
  assert.equal(stab.submit(tripleWide, 1200, onCommit), false);
  sched.advanceBy(60);
  assert.equal(committed.length, 3);
  assert.equal(committed[2], 'trifold_unfolded:356');

  // Same-posture metric change commits immediately
  assert.equal(stab.submit(tripleNarrow, 900, onCommit), true);
  assert.equal(committed[3], 'trifold_unfolded:288');

  // Breakpoint-only effectiveWide change with identical layout metrics still commits exactly once
  const wideEvents = [];
  const stabWide = new TriFoldPostureStabilizer(sched, TRI_FOLD_TRANSITION_DEBOUNCE_MS);
  assert.equal(stabWide.submit(cover, 360, () => wideEvents.push('a'), false), true);
  assert.equal(stabWide.submit(cover, 360, () => wideEvents.push('b'), false), false);
  assert.equal(stabWide.submit(cover, 360, () => wideEvents.push('c'), true), true);
  assert.equal(stabWide.submit(cover, 360, () => wideEvents.push('d'), true), false);
  assert.deepEqual(wideEvents, ['a', 'c']);

  // Counterfactual expandRail() regimes: 1080vp (both fit -> retain inspector),
  // 600vp (neither fits -> retain inspector pref), 900vp (only without inspector fits -> close in one tap)
  for (const [w, expectWith, expectWithout, expectBlocked] of [
    [1080, false, false, false],
    [600, true, true, false],
    [900, true, false, true]
  ]) {
    const withI = solveThreePaneBudget({ windowWidthVp: w, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, wantsInspector: true, supportsInspector: true, userCollapsed: false });
    const withoutI = solveThreePaneBudget({ windowWidthVp: w, railWidthVp: 64, preferredMasterWidthVp: 288, masterMinVp: 244, masterMaxVp: 420, detailMinVp: 340, preferredInspectorWidthVp: 320, wantsInspector: false, supportsInspector: true, userCollapsed: false });
    assert.deepEqual([withI.collapsedRail, withoutI.collapsedRail, withI.collapsedRail && !withoutI.collapsedRail], [expectWith, expectWithout, expectBlocked]);
  }

  // Shrink from trifold_unfolded (autoShowInspector=true) to dual (autoShowInspector=false) commits immediately;
  // flush() commits a pending debounced unfold (dual -> trifold_unfolded) immediately;
  // terminal dispose() cancels pending timers and ignores subsequent submits.
  assert.equal(stab.submit(dual, 707, onCommit), true);
  assert.equal(committed[4], 'dual_unfolded:268');
  assert.equal(stab.submit(tripleNarrow, 900, onCommit), false);
  stab.flush();
  assert.equal(committed[5], 'trifold_unfolded:288');
  assert.equal(stab.submit(dual, 707, onCommit), true); // immediate shrink to dual
  assert.equal(committed[6], 'dual_unfolded:268');
  assert.equal(stab.submit(tripleWide, 1200, onCommit), false);
  stab.dispose();
  stab.dispose();
  assert.equal(sched.pending().length, 0);
  assert.equal(stab.submit(cover, 360, onCommit), false);
  sched.advanceBy(500);
  assert.equal(committed.length, 7);
});

test('Wave 67 size ratchets, governance, and anchored Index/FoldInspectorPanel call sites', () => {
  const indexSrc = readText('entry/src/main/ets/pages/Index.ets');
  const convSrc = readText('entry/src/main/ets/components/Conversation.ets');
  const foldSrc = readText('entry/src/main/ets/components/FoldInspectorPanel.ets');
  assert.ok(indexSrc.split('\n').length < 6800);
  assert.ok(convSrc.split('\n').length < 6500);
  const workstation = readText('entry/src/main/ets/models/ShellWorkstation.ets');
  assert.match(indexSrc, /@Local private workstation: ShellWorkstation = new ShellWorkstation\(/);
  assert.match(workstation, /@ObservedV2\s+export class ShellWorkstation/);
  assert.match(workstation, /@Trace private foldInspectorCollapsedRail: boolean = false;/);
  assert.match(workstation, /@Trace private committedFoldLayout: FoldAdaptiveLayout \| null = null;/);
  assert.match(indexSrc, /private rail\(\): boolean \{ return isRailMode\(this\.wide\(\), this\.cockpitBudget\.collapsedRail\); \}/);
  assert.match(indexSrc, /get cockpitBudget\(\): ThreePaneBudget \{ return this\.workstation\.cockpitBudget; \}/);
  assert.match(workstation, /@Computed get cockpitBudget\(\): ThreePaneBudget[\s\S]*?resolvePreferredMasterWidth\(/);
  assert.match(indexSrc, /foldEnvironmentChanged\(\): void \{\s*this\.workstation\.updateBreakpoint\(\);/);
  assert.match(workstation, /updateBreakpoint\(\): void[\s\S]*?this\.postureStabilizer\.submit\(/);
  assert.match(indexSrc, /aboutToDisappear\(\): void \{[\s\S]*?this\.workstation\.dispose\(\);/);
  assert.match(workstation, /dispose\(\): void \{\s*this\.postureStabilizer\.dispose\(\);/);
  assert.match(workstation, /mergeWorkstationLayoutHydration\(/);
  assert.match(indexSrc, /this\.workstation\.reconcileInspectorRailForProfile\(\);/);
  assert.match(indexSrc, /collapseRail: \(\): void => this\.workstation\.collapseRail\(\)/);
  assert.match(readText('entry/src/main/ets/models/ShellRoutes.ets'), /if \(kind === 'collapse'\) this\.host\.collapseRail\(\);/);
  assert.match(workstation, /collapseRail\(\): void \{\s*this\.foldInspectorCollapsedRail = false;\s*this\.collapsed = true;/);
  assert.match(workstation, /const blockedByInspector = withInsp\.collapsedRail && !withoutInsp\.collapsedRail;/);
  assert.match(workstation, /this\.collapsed = false;\s*this\.foldInspectorCollapsedRail = false;\s*if \(blockedByInspector && l\.supportsInspector\)/);
  assert.match(workstation, /toggleFoldInspector\(\): void \{\s*Haptics\.selection\(\);\s*this\.setFoldInspectorOpen\(!this\.wantsFoldInspector\(\)\);/);
  assert.match(workstation, /reconcileHydrationPlan\(/);
  assert.match(workstation, /if \(!this\.sidebarMounted\) return;/);
  assert.match(workstation, /async hydrateWorkstationLayout\(\): Promise<void>/);
  assert.match(workstation, /private persistWorkstationLayout\(\): void \{\s*if \(!this\.workstationHydrated\) \{\s*if \(this\.sidebarMounted && !this\.workstationHydrating\) void this\.hydrateWorkstationLayout\(\);\s*return;\s*\}/);
  assert.match(workstation, /catch \(_\) \{ this\.workstationHydrating = false; return; \}/);
  assert.match(indexSrc, /\.enableDragBar\(!this\.cockpitBudget\.collapsedRail\)/);
  assert.match(workstation, /persistFoldWorkbenchTab\(tab: number\): void/);
  assert.match(readText('entry/src/main/ets/components/ShellFoldWorkbenchHost.ets'), /onTabChanged:[\s\S]*?if \(tab !== this\.workstation\.foldWorkbenchTab\) this\.workstation\.persistFoldWorkbenchTab\(tab\)/);
  assert.match(foldSrc, /@Event onTabChanged:/);
  assert.match(foldSrc, /workbenchTabChanged\(\): void \{\s*this\.onTabChanged\(this\.workbenchTab\);/);
});
