import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';

import {
  BARREL_DOUBLE_TAP_DEBOUNCE_MS,
  BarrelToolSwitchState,
  DEFAULT_SHAPE_HOLD_MS,
  PalmRejectionFilter,
  PenStrokeSession,
  classifyInputSource,
  computeWidthFactor,
  findArrowTipPoint,
  hitTestMarksForEraser,
  isValidNativePrediction,
  mapNativeShapeType,
  normalizeEventTimestampMs,
  normalizePenPressure,
  predictNextPoint,
  recognizeInstantShape,
  shouldTriggerShapeHold,
  smoothStrokePoints
} from '../entry/src/main/ets/core/PenkitStroke.ts';
import {
  FORM_ERR_NOT_EXIST_ID,
  FORM_ERR_OPERATION_NOT_SELF,
  WIDGET_PENDING_TOGGLE_TTL_MS,
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  buildWidgetCardsSnapshot,
  classifyWidgetToggleHttpStatus,
  isPermanentFormUpdateError,
  parsePendingTodoToggles,
  parseWidgetFormEvent,
  partitionPendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject
} from '../entry/src/main/ets/core/WidgetCards.ts';
import {
  MAX_LAUNCHER_VISIBLE_SHORTCUTS,
  SHORTCUT_ACTION_NEEDS_YOU,
  SHORTCUT_ACTION_NEW_CHAT,
  SHORTCUT_ACTION_OPEN_CHAT,
  SHORTCUT_ACTION_OPEN_MACHINES,
  SHORTCUT_ACTION_OPEN_TODOS,
  SHORTCUT_ACTION_OPEN_USAGE,
  SHORTCUT_ACTION_QUICK_RECORD,
  computeShortcutVisibilityPlan,
  encodeHomeShortcutRoute,
  parseHomeLaunchWant,
  parseRecentChatShortcuts,
  projectRecentChatShortcuts,
  serializeRecentChatShortcuts
} from '../entry/src/main/ets/core/HomeShortcuts.ts';

const w29cState = {
  caps: new Set([
    'SystemCapability.Stylus.Handwrite',
    'SystemCapability.Stylus.StylusService',
    'SystemCapability.ResourceSchedule.WorkScheduler',
    'SystemCapability.BundleManager.BundleFramework.Launcher'
  ]),
  boostActions: [],
  boostThrow201: false,
  predictedPoint: { x: 142, y: 88 },
  shapeCallbacks: [],
  shapeProcessedCount: 0,
  shapeReleasedCount: 0,
  shapePauseMs: 0,
  shapeAreas: [],
  doubleTapListeners: new Set(),
  squeezeListeners: new Set(),
  sensorSupported: true,
  // Multi-process simulated SQLite WAL backing store + stale per-process preferences mirrors
  walTables: new Map(),
  walTxCount: 0,
  prefsStores: new Map(),
  prefsCacheInvalidations: 0,
  formUpdates: [],
  formErrorsById: new Map(),
  startedWorks: [],
  stoppedWorks: [],
  clearedWorks: 0,
  shortcutSupported: true,
  shortcutVisibilityCalls: [],
  declaredShortcuts: ['ask_persona', 'pending_approvals', 'quick_search', 'voice_recording', 'new_chat', 'open_todos', 'recent_chat_1', 'recent_chat_2'],
  localMutationRows: new Map()
};
globalThis.__wave29c = w29cState;
globalThis.canIUse = (cap) => w29cState.caps.has(cap);
globalThis.TouchType = { Down: 0, Up: 1, Move: 2, Cancel: 3 };

function getWalTable(name) {
  let tbl = w29cState.walTables.get(name);
  if (!tbl) {
    tbl = new Map();
    w29cState.walTables.set(name, tbl);
  }
  return tbl;
}
w29cState.getWalTable = getWalTable;

function getMockStore(name) {
  let map = w29cState.prefsStores.get(name);
  if (!map) {
    map = new Map();
    w29cState.prefsStores.set(name, map);
  }
  return {
    getSync(key, def) { return map.has(key) ? map.get(key) : def; },
    putSync(key, val) { map.set(key, val); },
    async put(key, val) { map.set(key, val); },
    async flush() {}
  };
}
w29cState.getMockStore = getMockStore;

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'w29c-kit:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.includes('/entry/src/main/ets/') && specifier.startsWith('.')) {
      if (specifier === '../platform/LocalStore') {
        return { url: 'w29c-stub:local-store', shortCircuit: true };
      }
      const base = new URL(specifier, context.parentURL);
      if (/\.(?:ets|ts)$/.test(base.pathname)) return { url: base.href, shortCircuit: true };
      const tsUrl = new URL(base.href + '.ts');
      if (existsSync(tsUrl)) return { url: tsUrl.href, shortCircuit: true };
      const etsUrl = new URL(base.href + '.ets');
      if (existsSync(etsUrl)) return { url: etsUrl.href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'w29c-stub:local-store') {
      return {
        format: 'module',
        shortCircuit: true,
        source: `
          const s = globalThis.__wave29c;
          export class LocalStore {
            async open() {}
            async keys(prefix, contains) {
              const out = [];
              for (const [k, v] of s.localMutationRows.entries()) {
                if (k.startsWith(prefix) && (!contains || v.includes(contains))) out.push(k);
              }
              return out;
            }
            async get(key) {
              return s.localMutationRows.get(key) || '';
            }
            async close() {}
          }
        `
      };
    }
    if (url.startsWith('w29c-kit:')) {
      const kit = url.slice('w29c-kit:'.length);
      const map = {
        '@kit.Penkit': `
          const s = globalThis.__wave29c;
          export class PointPredictor {
            getPredictionPoint() { return s.predictedPoint; }
          }
          export class StylusFrameBoost {
            forceRefreshOneFrame(action) {
              if (s.boostThrow201) { const err = new Error('Permission denied'); err.code = 201; throw err; }
              s.boostActions.push(action);
              return 0;
            }
          }
          export class InstantShapeGenerator {
            notifyAreaChange(w, h) { s.shapeAreas.push({ w, h }); }
            setPauseTime(ms) { s.shapePauseMs = ms; }
            onShapeRecognized(cb) { s.shapeCallbacks.push(cb); return this; }
            processTouchEvent() { s.shapeProcessedCount++; }
            release() { s.shapeReleasedCount++; }
          }
          export class HandwriteController {
            async save() {}
            load() {}
          }
          export const stylusInteraction = {
            isSensorSupported() { return s.sensorSupported; },
            on(type, cb) {
              if (type === 'doubleTap') s.doubleTapListeners.add(cb);
              if (type === 'squeeze') s.squeezeListeners.add(cb);
            },
            off(type, cb) {
              if (type === 'doubleTap') cb ? s.doubleTapListeners.delete(cb) : s.doubleTapListeners.clear();
              if (type === 'squeeze') cb ? s.squeezeListeners.delete(cb) : s.squeezeListeners.clear();
            }
          };
        `,
        '@kit.BackgroundTasksKit': `
          const s = globalThis.__wave29c;
          export const workScheduler = {
            NetworkType: { NETWORK_TYPE_ANY: 0, NETWORK_TYPE_WIFI: 2 },
            ChargingType: { CHARGING_PLUGGED_ANY: 0 },
            async obtainAllWorks() { return s.startedWorks; },
            startWork(info) { s.startedWorks.push(info); },
            stopWork(info, cancel) { s.stoppedWorks.push({ info, cancel }); },
            stopAndClearWorks() { s.clearedWorks++; }
          };
          export class WorkSchedulerExtensionAbility {
            constructor() { this.context = { applicationInfo: { name: 'com.example.persona.harmony' } }; }
          }
        `,
        '@kit.FormKit': `
          const s = globalThis.__wave29c;
          export class FormExtensionAbility {
            constructor() { this.context = { applicationInfo: { name: 'com.example.persona.harmony' } }; }
          }
          export const formInfo = {
            FormDimension: { Dimension_2_2: 2, Dimension_2_4: 3, Dimension_4_4: 4 },
            FormParam: {
              IDENTITY_KEY: 'ohos.extra.param.key.form_identity',
              DIMENSION_KEY: 'ohos.extra.param.key.form_dimension',
              NAME_KEY: 'ohos.extra.param.key.form_name'
            }
          };
          export const formBindingData = { createFormBindingData(obj) { return { data: obj }; } };
          export const formProvider = {
            async updateForm(formId, binding) {
              const err = s.formErrorsById.get(formId);
              if (err) throw err;
              s.formUpdates.push({ formId, data: binding.data });
            }
          };
        `,
        '@kit.ArkData': `
          const s = globalThis.__wave29c;
          export const relationalStore = {
            SecurityLevel: { S1: 1, S2: 2, S3: 3 },
            async getRdbStore(_ctx, cfg) {
              const tbl = s.getWalTable(cfg.name);
              let snapshot = null;
              return {
                beginTransaction() {
                  s.walTxCount++;
                  snapshot = new Map(tbl);
                },
                commit() { snapshot = null; },
                rollBack() {
                  if (snapshot) {
                    tbl.clear();
                    for (const [k, v] of snapshot.entries()) tbl.set(k, v);
                    snapshot = null;
                  }
                },
                async executeSql(sql, args) {
                  if (sql.includes('INSERT OR REPLACE INTO widget_kv') && Array.isArray(args)) {
                    tbl.set(String(args[0]), String(args[1]));
                  }
                },
                async querySql(sql, args) {
                  const key = Array.isArray(args) ? String(args[0]) : '';
                  const has = tbl.has(key);
                  const val = has ? tbl.get(key) : '';
                  return {
                    goToFirstRow() { return has; },
                    getString() { return val; },
                    close() {}
                  };
                }
              };
            }
          };
          export const preferences = {
            removePreferencesFromCacheSync() { s.prefsCacheInvalidations++; },
            async removePreferencesFromCache() { s.prefsCacheInvalidations++; },
            getPreferencesSync(_ctx, opts) { return s.getMockStore(opts.name); },
            async getPreferences(_ctx, name) { return s.getMockStore(typeof name === 'string' ? name : name.name); }
          };
        `,
        '@kit.AbilityKit': `
          const s = globalThis.__wave29c;
          export const common = {};
          export const Want = {};
          export const shortcutManager = {
            isShortcutSupported() { return s.shortcutSupported; },
            async getAllShortcutInfoForSelf() { return s.declaredShortcuts.map((id) => ({ id })); },
            async setShortcutVisibleForSelf(id, visible) { s.shortcutVisibilityCalls.push({ id, visible }); }
          };
        `
      };
      return { format: 'module', shortCircuit: true, source: map[kit] || 'export {};' };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const raw = readFileSync(new URL(url), 'utf8')
        .replace(/^@ObservedV2\s*$/gm, '')
        .replace(/^(\s*)@Trace\s+/gm, '$1');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(raw, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { widgetSharedStore, WIDGET_SHARED_DB_NAME } =
  await import('../entry/src/main/ets/platform/WidgetSharedStore.ets');
const { NativePenkitSession, mapTouchTypeToFrameBoostAction, probePenkitCapabilities } =
  await import('../entry/src/main/ets/platform/NativePenkit.ets');
const { NativeWorkSchedulerController, WIDGET_REFRESH_WORK_ID, MIN_WORK_SCHEDULER_CYCLE_MS } =
  await import('../entry/src/main/ets/platform/NativeWorkScheduler.ets');
const { default: PersonaWorkSchedulerAbility } =
  await import('../entry/src/main/ets/workscheduler/PersonaWorkSchedulerAbility.ets');
const { default: PersonaFormAbility } =
  await import('../entry/src/main/ets/formability/PersonaFormAbility.ets');
const {
  drainPendingWidgetTodoToggles,
  prunePendingWidgetTogglesForHub,
  buildWidgetCardsSnapshotFromModel,
  syncWidgetSnapshot
} = await import('../entry/src/main/ets/platform/NativeFormSync.ets');
const { NativeHomeShortcutsController } =
  await import('../entry/src/main/ets/platform/NativeHomeShortcuts.ets');

// ---------------------------------------------------------------------------
// 1. PenkitStroke pure-TS engine: B4 clock-domain, jitter-free hold, P1/P4 helpers
// ---------------------------------------------------------------------------
test('PenkitStroke classifies input sources, converts ns timestamps unconditionally (B4), modulates width, and rejects palms', () => {
  assert.equal(classifyInputSource(2), 'pen');
  assert.equal(classifyInputSource(1), 'finger');
  assert.equal(classifyInputSource(3), 'mouse');
  assert.equal(classifyInputSource(0), 'unknown');

  // B4: short uptime (<16.6 min = <1e12 ns) still converts unconditionally from ns to ms!
  assert.equal(normalizeEventTimestampMs(50_000_000_000, 9_999_999), 50_000);
  assert.equal(normalizeEventTimestampMs(5_500_000_000_000, 9_999_999), 5_500_000);
  assert.equal(normalizeEventTimestampMs(0, 123456), 123456);
  assert.equal(normalizeEventTimestampMs(undefined, 123456), 123456);

  // P1: native prediction validation rejects {0,0} and >52vp outliers
  assert.equal(isValidNativePrediction({ x: 0, y: 0 }, { x: 1, y: 1 }), false);
  assert.equal(isValidNativePrediction({ x: 100, y: 100 }, { x: 10, y: 10 }), false);
  assert.equal(isValidNativePrediction({ x: 10.1, y: 10.1 }, { x: 10, y: 10 }), false);
  assert.equal(isValidNativePrediction({ x: 24, y: 18 }, { x: 10, y: 10 }), true);

  // P4: arrow tip finder picks shaft apex instead of reversal barb tail
  const arrowStroke = [
    { x: 10, y: 100 }, { x: 80, y: 100 }, { x: 160, y: 100 }, { x: 135, y: 80 }, { x: 120, y: 72 }
  ];
  assert.deepEqual(findArrowTipPoint(arrowStroke), { x: 160, y: 100 });

  assert.equal(normalizePenPressure(32768, 'pen') > 0.49 && normalizePenPressure(32768, 'pen') < 0.51, true);
  assert.equal(normalizePenPressure(0.85, 'pen'), 0.85);

  const lightStroke = computeWidthFactor('pen', 0.15, 1.4, 0, 0, 1);
  const firmStroke = computeWidthFactor('pen', 0.95, 0.1, 45, 20, 1);
  assert.ok(firmStroke > lightStroke * 1.35);

  // Palm rejection filter
  const palmFilter = new PalmRejectionFilter(false, 24, 900);
  const fingerNormal = {
    x: 50, y: 60, timestampMs: 1000, pressure: 0.5, tiltX: 0, tiltY: 0,
    source: 'finger', contactArea: 12, touchId: 1
  };
  assert.deepEqual(palmFilter.evaluate(fingerNormal), { accept: true, reason: 'finger_allowed' });
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 1100, contactArea: 34 }), {
    accept: false,
    reason: 'palm_area'
  });
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 2000, source: 'pen', contactArea: 2 }), {
    accept: true,
    reason: 'stylus'
  });
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 2300 }), {
    accept: false,
    reason: 'active_stylus_lock'
  });
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 3200 }), {
    accept: true,
    reason: 'finger_allowed'
  });
  palmFilter.stylusOnlyMode = true;
  assert.deepEqual(palmFilter.evaluate({ ...fingerNormal, timestampMs: 5000 }), {
    accept: false,
    reason: 'stylus_only_finger'
  });
});

test('PenkitStroke B4 fixes: barrel switch guards clock jumps & 240Hz micro-jitter never starves Smart Shape hold', () => {
  // B4: BarrelToolSwitchState never freezes when timestamp jumps backwards across clock domains
  const barrel = new BarrelToolSwitchState('pen');
  const tap1 = barrel.handleDoubleTap(1_700_000_000_000);
  assert.equal(tap1.switched, true);
  assert.equal(tap1.nextMode, 'eraser');
  // Duplicate within debounce ignored
  assert.equal(barrel.handleDoubleTap(1_700_000_000_000 + BARREL_DOUBLE_TAP_DEBOUNCE_MS - 40).switched, false);
  // Smaller timestamp (simulated uptime clock) is NOT swallowed as negative delta
  const tapClockJump = barrel.handleDoubleTap(50_000);
  assert.equal(tapClockJump.switched, true);
  assert.equal(tapClockJump.nextMode, 'pen');

  // B4: 240Hz stationary micro-jitter (within 6.5vp radius) accumulates holdDurationMs without resetting anchor
  const session = new PenStrokeSession();
  session.begin({ x: 20, y: 50, timestampMs: 1000, pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 7 });
  for (let i = 1; i <= 8; i++) {
    session.push({ x: 20 + i * 20, y: 50, timestampMs: 1000 + i * 16, pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 7 });
  }
  assert.equal(session.lastPushMovedHoldAnchor, true);
  const holdStart = 1000 + 8 * 16;
  // Simulate 110 jitter frames at 240Hz (~4ms each = 440ms) oscillating by +/-1.5vp around (180, 50)
  for (let j = 1; j <= 110; j++) {
    const jitterX = 180 + (j % 2 === 0 ? 1.4 : -1.4);
    const jitterY = 50 + (j % 3 === 0 ? 1.1 : -1.1);
    session.push({
      x: jitterX, y: jitterY, timestampMs: holdStart + j * 4,
      pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 7
    });
    assert.equal(session.lastPushMovedHoldAnchor, false, 'micro-jitter must not move hold anchor');
  }
  const elapsed = session.holdDurationMs(holdStart + 110 * 4);
  assert.ok(elapsed >= DEFAULT_SHAPE_HOLD_MS, `expected holdDurationMs >= ${DEFAULT_SHAPE_HOLD_MS}, got ${elapsed}`);
  const pts = session.smoothedPoints.map((p) => ({ x: p.x, y: p.y }));
  assert.equal(shouldTriggerShapeHold(pts, elapsed, DEFAULT_SHAPE_HOLD_MS), true);
  assert.equal(recognizeInstantShape(pts)?.kind, 'line');

  // Other shapes + eraser hit-test
  const circlePts = Array.from({ length: 32 }, (_, i) => {
    const a = (Math.PI * 2 * i) / 31;
    return { x: 150 + 60 * Math.cos(a), y: 150 + 60 * Math.sin(a) };
  });
  assert.equal(recognizeInstantShape(circlePts)?.kind, 'ellipse');
  const rectPts = [];
  for (let i = 0; i <= 8; i++) rectPts.push({ x: 20 + i * 15, y: 20 });
  for (let i = 1; i <= 6; i++) rectPts.push({ x: 140, y: 20 + i * 15 });
  for (let i = 1; i <= 8; i++) rectPts.push({ x: 140 - i * 15, y: 110 });
  for (let i = 1; i <= 6; i++) rectPts.push({ x: 20, y: 110 - i * 15 });
  assert.equal(recognizeInstantShape(rectPts)?.kind, 'rectangle');
  assert.equal(mapNativeShapeType(16), 'arrow');

  const smoothed = smoothStrokePoints([
    { x: 0, y: 0, timestampMs: 10, pressure: 0.5, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 },
    { x: 20, y: 10, timestampMs: 20, pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 }
  ]);
  assert.equal(smoothed.length, 2);
  assert.deepEqual(
    hitTestMarksForEraser([{ id: 'm1', kind: 'line', width: 4, points: [{ x: 0, y: 0 }, { x: 50, y: 0 }] }], { x: 25, y: 2 }, 10),
    ['m1']
  );
});

// ---------------------------------------------------------------------------
// 2. NativePenkit: P1 outlier rejection + B4 wall-clock barrel normalization + graceful fallback
// ---------------------------------------------------------------------------
test('NativePenkit validates native predictions (P1), normalizes barrel timestamps to Date.now() (B4), and degrades cleanly', () => {
  w29cState.boostActions = [];
  w29cState.boostThrow201 = false;
  w29cState.shapeCallbacks = [];
  w29cState.shapeReleasedCount = 0;
  w29cState.doubleTapListeners.clear();

  assert.equal(mapTouchTypeToFrameBoostAction(TouchType.Move), 2);
  assert.equal(probePenkitCapabilities().handwrite, true);

  const penkit = new NativePenkitSession();
  assert.ok(penkit.ensureHandwriteController());
  const rawSamples = [
    { x: 100, y: 80, timestampMs: 100, pressure: 0.5, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 },
    { x: 120, y: 84, timestampMs: 108, pressure: 0.6, tiltX: 0, tiltY: 0, source: 'pen', contactArea: 2, touchId: 1 }
  ];

  // Valid native prediction within 0.5..52vp of last raw sample
  w29cState.predictedPoint = { x: 136, y: 87 };
  assert.deepEqual(penkit.predictPoint({ type: TouchType.Move }, rawSamples), {
    x: 136, y: 87, confidence: 0.95, source: 'native'
  });

  // P1: {0, 0} sentinel rejected -> falls back to pure-TS quadratic predictor
  w29cState.predictedPoint = { x: 0, y: 0 };
  const fbZero = penkit.predictPoint({ type: TouchType.Move }, rawSamples);
  assert.equal(fbZero?.source, 'fallback');
  assert.ok(fbZero.x > 120);

  // P1: Wild outlier (>52vp away) rejected -> falls back cleanly
  w29cState.predictedPoint = { x: 900, y: 900 };
  const fbOutlier = penkit.predictPoint({ type: TouchType.Move }, rawSamples);
  assert.equal(fbOutlier?.source, 'fallback');

  // B4: Hardware doubleTap timestamp (small uptime ms) is normalized to wall-clock Date.now()
  const taps = [];
  penkit.subscribeBarrelEvents((ts) => taps.push(ts));
  const beforeWall = Date.now();
  for (const cb of w29cState.doubleTapListeners) cb({ timestamp: 1234 });
  assert.equal(taps.length, 1);
  assert.ok(taps[0] >= beforeWall, 'barrel doubleTap timestamp must be normalized to wall clock');

  // Permission 201 latches off frame boost
  w29cState.boostThrow201 = true;
  assert.equal(penkit.boostFrame(TouchType.Move), false);
  w29cState.boostThrow201 = false;
  assert.equal(penkit.boostFrame(TouchType.Move), false);

  penkit.release();
  assert.equal(w29cState.doubleTapListeners.size, 0);
});

// ---------------------------------------------------------------------------
// 3. B1 Multi-process SQLite WAL + B2 Scoped Toggles (4xx drop, 24h TTL, other hubs preserved) + P2/P8
// ---------------------------------------------------------------------------
test('B1+B2+P2+P8: WidgetSharedStore WAL isolates multi-process writes, scopes toggles per Hub, drops 4xx/expired, and preserves transient-error forms', async () => {
  widgetSharedStore.resetForTests();
  w29cState.walTables.clear();
  w29cState.walTxCount = 0;
  w29cState.prefsStores.clear();
  w29cState.formUpdates = [];
  w29cState.formErrorsById.clear();

  const fixedNow = Date.parse('2026-12-04T10:00:00Z');
  const snapHub1 = buildWidgetCardsSnapshot({
    profileId: 'hub-1',
    managerId: 'personal',
    nowMs: fixedNow,
    todos: [
      { id: 't-urgent', title: 'Approve prod deploy', done: false, urgent: true, dueDate: '2026-12-04', dueAt: '', stage: 'review', state: 'needs_you' },
      { id: 't-normal', title: 'Organize notes', done: false, urgent: false, dueDate: '', dueAt: '', stage: 'todo', state: 'todo' },
      { id: 't-secret', title: 'Rotate Bearer supersecret_1234567890', done: false, urgent: true, dueDate: '', dueAt: '', stage: 'todo', state: 'todo' }
    ],
    agents: [
      { machine: 'm1', session: 's-needs', title: 'Release Guard', state: 'needs_you', needsYou: true, working: false, unread: false, archived: false, assistant: false }
    ],
    computers: [{ id: 'm1', name: 'Studio M4', online: true }],
    todayTokens: 154300,
    demoMode: false
  });

  // P8: AgentsPulseWidget binding carries profileId & managerId for hub-scoped deep links
  const agentsBinding = toCardFormBindingObject('AgentsPulseWidget', snapHub1, '2*4');
  assert.equal(agentsBinding.topAgentProfile, 'hub-1');
  assert.equal(agentsBinding.topAgentManager, 'personal');
  assert.equal(snapHub1.todos.length, 2, 'sensitive secret title excluded');

  // B1: Process A (EntryAbility) writes snapshot into SQLite WAL; Process B (PersonaFormAbility) reads fresh WAL even if preferences cache is stale!
  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  await syncWidgetSnapshot(ctx, { openTodos: 2, todayTokens: '154.3K' }, snapHub1);
  assert.ok(w29cState.walTxCount >= 1, 'writes must execute inside SQLite WAL transaction');
  // Corrupt stale preferences mirror to prove FormAbility reads authoritative WAL, NOT stale prefs!
  w29cState.getMockStore('persona_widget_store').putSync(WIDGET_STORE_CARDS_KEY, '{"todos":[]}');

  const formAbility = new PersonaFormAbility();
  formAbility.onAddForm({
    parameters: {
      'ohos.extra.param.key.form_identity': 'form-todos-1',
      'ohos.extra.param.key.form_dimension': 3,
      'ohos.extra.param.key.form_name': 'TodosInteractiveWidget'
    }
  });
  await new Promise((r) => setTimeout(r, 15));

  formAbility.onFormEvent('form-todos-1', JSON.stringify({ op: 'toggle_todo', todoId: 't-urgent' }));
  await new Promise((r) => setTimeout(r, 15));

  const walQueue = parsePendingTodoToggles(
    w29cState.getWalTable(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_PENDING_TOGGLES_KEY)
  );
  assert.equal(walQueue.length, 1);
  assert.equal(walQueue[0].todoId, 't-urgent');
  assert.equal(walQueue[0].profileId, 'hub-1');
  assert.equal(walQueue[0].managerId, 'personal');
  assert.equal(walQueue[0].demoMode, false);

  // B2: Partitioning logic verifies scoping, 24h TTL, forgotten profile drop, and other-hub preservation
  const partNow = fixedNow + 60_000;
  const part = partitionPendingTodoToggles(
    [
      { todoId: 't-active', done: true, queuedAt: partNow - 1000, profileId: 'hub-1', managerId: 'personal', demoMode: false },
      { todoId: 't-other-hub', done: true, queuedAt: partNow - 1000, profileId: 'hub-2', managerId: 'work', demoMode: false },
      { todoId: 't-forgotten', done: true, queuedAt: partNow - 1000, profileId: 'hub-gone', managerId: 'personal', demoMode: false },
      { todoId: 't-expired', done: true, queuedAt: partNow - WIDGET_PENDING_TOGGLE_TTL_MS - 5000, profileId: 'hub-1', managerId: 'personal', demoMode: false },
      { todoId: 't-demo-stale', done: true, queuedAt: partNow - 1000, profileId: 'demo', managerId: 'demo', demoMode: true }
    ],
    'hub-1',
    'personal',
    false,
    ['hub-1', 'hub-2'],
    partNow
  );
  assert.deepEqual(part.toApply.map((x) => x.todoId), ['t-active']);
  assert.deepEqual(part.keepForOtherProfiles.map((x) => x.todoId), ['t-other-hub']);
  assert.equal(part.droppedCount, 3, 'forgotten, expired, and stale-demo toggles dropped');

  // B2: HTTP status classification drops 4xx and retries 5xx/network
  assert.equal(classifyWidgetToggleHttpStatus(400), 'drop');
  assert.equal(classifyWidgetToggleHttpStatus(403), 'drop');
  assert.equal(classifyWidgetToggleHttpStatus(404), 'drop');
  assert.equal(classifyWidgetToggleHttpStatus(410), 'drop');
  assert.equal(classifyWidgetToggleHttpStatus(422), 'drop');
  assert.equal(classifyWidgetToggleHttpStatus(500), 'retry');
  assert.equal(classifyWidgetToggleHttpStatus(503), 'retry');
  assert.equal(classifyWidgetToggleHttpStatus(0), 'retry');

  // B2: drainPendingWidgetTodoToggles handles 'applied' | 'drop' | 'retry' and preserves other hubs
  const nowMs = Date.now();
  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_PENDING_TOGGLES_KEY]: JSON.stringify([
      { todoId: 't-ok', done: true, queuedAt: nowMs - 1000, profileId: 'hub-1', managerId: 'personal', demoMode: false },
      { todoId: 't-404', done: true, queuedAt: nowMs - 1000, profileId: 'hub-1', managerId: 'personal', demoMode: false },
      { todoId: 't-503', done: true, queuedAt: nowMs - 1000, profileId: 'hub-1', managerId: 'personal', demoMode: false },
      { todoId: 't-hub2', done: true, queuedAt: nowMs - 1000, profileId: 'hub-2', managerId: 'work', demoMode: false }
    ])
  });

  const fakeModel = {
    ready: true,
    connected: true,
    demo: false,
    profile: { id: 'hub-1', manager: 'personal' },
    profiles: [{ id: 'hub-1' }, { id: 'hub-2' }],
    todos: [],
    sessions: [],
    machines: [],
    pendingDecisions: [],
    unresolvedWrites: [],
    messages: [],
    todayTokens: 0,
    selected: { title: '' },
    async applyWidgetTodoToggle(id) {
      if (id === 't-ok') return 'applied';
      if (id === 't-404') return 'drop';
      return 'retry';
    }
  };
  const applied = await drainPendingWidgetTodoToggles(ctx, fakeModel);
  assert.equal(applied, 1);
  const afterDrain = parsePendingTodoToggles(
    w29cState.getWalTable(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_PENDING_TOGGLES_KEY)
  );
  assert.deepEqual(
    afterDrain.map((e) => e.todoId).sort(),
    ['t-503', 't-hub2'],
    '404 dropped, applied removed, 503 retried, hub-2 preserved'
  );

  // B3: Prune forgotten inactive hub-2 without touching hub-1's retry entry
  await prunePendingWidgetTogglesForHub(ctx, 'hub-2');
  const afterPrune = parsePendingTodoToggles(
    w29cState.getWalTable(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_PENDING_TOGGLES_KEY)
  );
  assert.deepEqual(afterPrune.map((e) => e.todoId), ['t-503']);

  // P2: Transient IPC error (16500050) does NOT prune formId; permanent 16501001 DOES prune
  assert.equal(isPermanentFormUpdateError({ code: 16500050 }), false);
  assert.equal(isPermanentFormUpdateError({ code: FORM_ERR_NOT_EXIST_ID }), true);
  assert.equal(isPermanentFormUpdateError({ code: FORM_ERR_OPERATION_NOT_SELF }), true);

  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_FORM_IDS_KEY]: JSON.stringify(['f-ipc-err', 'f-gone', 'f-ok']),
    [WIDGET_STORE_FORM_DIMS_KEY]: JSON.stringify({ 'f-ipc-err': '2*4', 'f-gone': '2*4', 'f-ok': '2*4' }),
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ 'f-ipc-err': 'AgentsPulseWidget', 'f-gone': 'AgentsPulseWidget', 'f-ok': 'AgentsPulseWidget' })
  });
  const ipcErr = Object.assign(new Error('ipc_busy'), { code: 16500050 });
  const goneErr = Object.assign(new Error('not_exist'), { code: FORM_ERR_NOT_EXIST_ID });
  w29cState.formErrorsById.set('f-ipc-err', ipcErr);
  w29cState.formErrorsById.set('f-gone', goneErr);
  await syncWidgetSnapshot(ctx, { openTodos: 0, todayTokens: '0' }, buildWidgetCardsSnapshotFromModel(fakeModel));
  const keptFormIds = JSON.parse(w29cState.getWalTable(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_FORM_IDS_KEY));
  assert.deepEqual(keptFormIds, ['f-ipc-err', 'f-ok'], 'transient IPC error kept, permanent 16501001 pruned');

  // Verify applyOptimisticTodoToggle + parseWidgetFormEvent basics
  assert.deepEqual(parseWidgetFormEvent(JSON.stringify({ op: 'toggle_todo', todoId: 't-urgent' })), {
    op: 'toggle_todo',
    todoId: 't-urgent'
  });
  const toggled = applyOptimisticTodoToggle(snapHub1, [], 't-urgent', fixedNow + 1000);
  assert.equal(toggled.pendingToggles[0].profileId, 'hub-1');
  assert.equal(toggled.pendingToggles[0].managerId, 'personal');
});

// ---------------------------------------------------------------------------
// 4. B2+B3+P2+P3: WorkScheduler peek/clear, scoped forget, crashed pending mutations
// ---------------------------------------------------------------------------
test('B2+B3+P2+P3: WorkScheduler counts unknown + crashed pending mutations, preserves flag until connected, and scopes forget', async () => {
  widgetSharedStore.resetForTests();
  w29cState.walTables.clear();
  w29cState.startedWorks = [];
  w29cState.stoppedWorks = [];
  w29cState.formUpdates = [];
  w29cState.formErrorsById.clear();
  w29cState.localMutationRows.clear();

  // P3: 1 unknown + 1 crashed in-flight pending (confirmedPending:false) + 1 confirmed pending (should NOT count!)
  w29cState.localMutationRows.set('mutations:h1:p:op-1', '{"id":"op-1","state":"unknown","confirmedPending":false}');
  w29cState.localMutationRows.set('mutations:h1:p:op-2', '{"id":"op-2","state":"pending","confirmedPending":false}');
  w29cState.localMutationRows.set('mutations:h1:p:op-3', '{"id":"op-3","state":"pending","confirmedPending":true}');

  const ctx = { applicationInfo: { name: 'com.example.persona.harmony' } };
  const scheduler = new NativeWorkSchedulerController();
  assert.equal(await scheduler.schedulePeriodicRefresh(ctx, 60_000), true);
  assert.equal(w29cState.startedWorks[0].workId, WIDGET_REFRESH_WORK_ID);
  assert.equal(w29cState.startedWorks[0].repeatCycleTime, MIN_WORK_SCHEDULER_CYCLE_MS);

  await widgetSharedStore.putMany(ctx, {
    [WIDGET_STORE_CARDS_KEY]: serializeWidgetCardsSnapshot(buildWidgetCardsSnapshot({ profileId: 'h1', managerId: 'p', todayTokens: 4200 })),
    [WIDGET_STORE_SNAPSHOT_KEY]: JSON.stringify({ openTodos: 1, todayTokens: '4.2K' }),
    [WIDGET_STORE_FORM_IDS_KEY]: JSON.stringify(['f-ok', 'f-transient', 'f-not-self']),
    [WIDGET_STORE_FORM_DIMS_KEY]: JSON.stringify({ 'f-ok': '2*4', 'f-transient': '2*4', 'f-not-self': '2*4' }),
    [WIDGET_STORE_FORM_NAMES_KEY]: JSON.stringify({ 'f-ok': 'AgentsPulseWidget', 'f-transient': 'AgentsPulseWidget', 'f-not-self': 'UsageComputersWidget' })
  });
  w29cState.formErrorsById.set('f-transient', Object.assign(new Error('ipc'), { code: 16500060 }));
  w29cState.formErrorsById.set('f-not-self', Object.assign(new Error('not_self'), { code: FORM_ERR_OPERATION_NOT_SELF }));

  const workAbility = new PersonaWorkSchedulerAbility();
  const refreshedCount = await workAbility.runBackgroundMaintenance();
  assert.equal(refreshedCount, 1);
  assert.equal(w29cState.formUpdates[0].data.reconcilePendingCount, 2, 'counts unknown + crashed pending (excludes confirmedPending:true)');
  assert.deepEqual(
    JSON.parse(w29cState.getWalTable(WIDGET_SHARED_DB_NAME).get(WIDGET_STORE_FORM_IDS_KEY)),
    ['f-ok', 'f-transient'],
    'P2: transient 16500060 retained, permanent 16501003 pruned'
  );

  // B2: peekReconcileNeededOnResume does NOT clear the flag while offline
  const peeked = await scheduler.peekReconcileNeededOnResume(ctx);
  assert.equal(peeked?.pendingCount, 2);
  assert.equal((await scheduler.peekReconcileNeededOnResume(ctx))?.pendingCount, 2);
  await scheduler.clearReconcileNeededOnResume(ctx);
  assert.equal(await scheduler.peekReconcileNeededOnResume(ctx), undefined);

  // B3: forgetting an inactive hub (shouldCancel=false) leaves WorkScheduler active
  await scheduler.clearOnForget('hub-inactive', ctx, false);
  assert.equal(w29cState.stoppedWorks.length, 0);
  // Forgetting active/last hub (shouldCancel=true) stops WorkScheduler
  await scheduler.clearOnForget('h1', ctx, true);
  assert.equal(w29cState.stoppedWorks.length, 1);
  assert.equal(w29cState.stoppedWorks[0].cancel, true);
});

// ---------------------------------------------------------------------------
// 5. B3+B6: HomeShortcuts 4-shortcut launcher cap, scoped Hub forget, and Want routing
// ---------------------------------------------------------------------------
test('B3+B6: HomeShortcuts enforces <=4 simultaneous visible shortcuts, scopes forget per Hub, and routes all Wants', async () => {
  widgetSharedStore.resetForTests();
  w29cState.walTables.clear();
  w29cState.shortcutVisibilityCalls = [];
  w29cState.shortcutSupported = true;

  // B6: Verify <= 4 visible shortcuts across EVERY combination of pendingCount, recentChatsCount, connected, demoMode
  for (const connected of [false, true]) {
    for (const demoMode of [false, true]) {
      for (const pending of [0, 1, 5]) {
        for (const recents of [0, 1, 2]) {
          const plan = computeShortcutVisibilityPlan(pending, recents, connected, demoMode);
          const visibleIds = plan.filter((x) => x.visible).map((x) => x.shortcutId);
          const dynamic = connected && !demoMode;
          const slots = dynamic && pending > 0 ? ['pending_approvals', recents ? 'recent_chat_1' : 'open_todos']
            : dynamic && recents ? ['recent_chat_1', recents === 2 ? 'recent_chat_2' : 'open_todos']
            : ['open_todos', 'new_chat'];
          assert.deepEqual(visibleIds, ['ask_persona', 'voice_recording', ...slots]);
          assert.ok(
            visibleIds.length <= MAX_LAUNCHER_VISIBLE_SHORTCUTS,
            `exceeded 4 visible shortcuts (${visibleIds.join(', ')})`
          );
          if (connected && !demoMode && pending > 0) {
            assert.equal(visibleIds.includes('pending_approvals'), true);
          }
          if (connected && !demoMode && pending === 0 && recents >= 2) {
            assert.equal(visibleIds.includes('recent_chat_1'), true);
            assert.equal(visibleIds.includes('recent_chat_2'), true);
          }
        }
      }
    }
  }

  // B3: Scoped forget removes ONLY the forgotten hub's recent chats and preserves active hub's recents
  const ctx = {};
  const shortcutsCtrl = new NativeHomeShortcutsController();
  await shortcutsCtrl.persistRecentChats(ctx, [
    { slot: 0, shortcutId: 'recent_chat_1', profile: 'hub-1', manager: 'personal', machine: 'm1', session: 's1', title: 'Active chat', kind: 'conversation', updatedAtMs: 5000 },
    { slot: 1, shortcutId: 'recent_chat_2', profile: 'hub-2', manager: 'work', machine: 'm2', session: 's2', title: 'Inactive hub chat', kind: 'session', updatedAtMs: 4000 }
  ]);
  await shortcutsCtrl.clearOnForget('hub-2', ctx, 'hub-1');
  const remaining = await shortcutsCtrl.loadRecentChats(ctx);
  assert.equal(remaining.length, 1);
  assert.equal(remaining[0].profile, 'hub-1');
  // Recent chat 1 remains visible since hub-1 is still active!
  assert.equal(
    w29cState.shortcutVisibilityCalls.filter((c) => c.id === 'recent_chat_1').at(-1)?.visible,
    true
  );

  // Forgetting active hub-1 clears remaining recents and hides dynamic slots
  await shortcutsCtrl.clearOnForget('hub-1', ctx, 'hub-1');
  assert.deepEqual(await shortcutsCtrl.loadRecentChats(ctx), []);
  assert.equal(
    w29cState.shortcutVisibilityCalls.filter((c) => c.id === 'recent_chat_1').at(-1)?.visible,
    false
  );

  // Projection + Want routing
  const candidates = [
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-newest', title: 'Deploy review', kind: 'conversation', updatedAtMs: 5000 },
    { profile: 'hub1', manager: 'personal', machine: 'm1', session: 'c-secret', title: 'sk-1234567890secret', kind: 'conversation', updatedAtMs: 4000 }
  ];
  const recents = projectRecentChatShortcuts(candidates, true, false);
  assert.equal(recents.length, 2);
  assert.equal(recents[1].title, '', 'secret title stripped');
  assert.deepEqual(parseRecentChatShortcuts(serializeRecentChatShortcuts(recents)), recents);

  const openSlot0 = parseHomeLaunchWant(undefined, { personaShortcutAction: SHORTCUT_ACTION_OPEN_CHAT, personaRecentSlot: '0' }, recents);
  assert.equal(openSlot0?.dest, 'session');
  assert.equal(JSON.parse(encodeHomeShortcutRoute(openSlot0)).session, 'c-newest');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_NEW_CHAT, {})?.dest, 'new_chat');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_QUICK_RECORD, {})?.autoStart, false);
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_QUICK_RECORD, {}, [], () => true)?.autoStart, true);
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_TODOS, { personaTodoId: 'todo-42' })?.todoId, 'todo-42');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_NEEDS_YOU, {})?.dest, 'agents');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_MACHINES, {})?.dest, 'machines');
  assert.equal(parseHomeLaunchWant(SHORTCUT_ACTION_OPEN_USAGE, {})?.dest, 'usage');
});

// ---------------------------------------------------------------------------
// 6. B5+B6+P5+P6+P7+P8 static structural guards + 4-locale parity + PackingCheck schemas
// ---------------------------------------------------------------------------
test('B5+B6+P5+P6+P7+P8 guards, 4-locale parity, and PackingCheck schema validation', () => {
  const locales = ['base', 'en_US', 'zh_CN', 'ja_JP'];
  const keySets = new Map();
  const placeholderSets = new Map();
  const allByLocale = new Map();

  for (const loc of locales) {
    const dirUrl = new URL(`../entry/src/main/resources/${loc}/element/`, import.meta.url);
    const parsed = JSON.parse(readFileSync(new URL('penkit_widgets_shortcuts.json', dirUrl), 'utf8'));
    assert.ok(Array.isArray(parsed.string) && parsed.string.length >= 35);
    const keys = new Set();
    const ph = new Map();
    for (const entry of parsed.string) {
      assert.equal(typeof entry.name, 'string');
      assert.equal(typeof entry.value, 'string');
      assert.ok(entry.value.trim().length > 0);
      assert.equal(keys.has(entry.name), false);
      keys.add(entry.name);
      ph.set(entry.name, [...entry.value.matchAll(/\{[a-zA-Z0-9_]+\}/g)].map((m) => m[0]).sort());
    }
    keySets.set(loc, keys);
    placeholderSets.set(loc, ph);
    const allKeys = new Set(keys);
    for (const file of readdirSync(dirUrl)) {
      if (!file.endsWith('.json') || file === 'penkit_widgets_shortcuts.json') continue;
      const other = JSON.parse(readFileSync(new URL(file, dirUrl), 'utf8'));
      if (!Array.isArray(other.string)) continue;
      for (const entry of other.string) {
        assert.equal(keys.has(entry.name), false, `${loc}: ${entry.name} collides with ${file}`);
        allKeys.add(entry.name);
      }
    }
    allByLocale.set(loc, allKeys);
  }

  const baseKeys = keySets.get('base');
  const basePh = placeholderSets.get('base');
  for (const loc of ['en_US', 'zh_CN', 'ja_JP']) {
    assert.deepEqual([...baseKeys].filter((k) => !keySets.get(loc).has(k)), []);
    assert.deepEqual([...keySets.get(loc)].filter((k) => !baseKeys.has(k)), []);
    for (const key of baseKeys) {
      assert.deepEqual(placeholderSets.get(loc).get(key), basePh.get(key));
    }
  }

  // B6: shortcuts_config.json has <= 4 default visible shortcuts
  const shortcutCfg = JSON.parse(readFileSync(
    new URL('../entry/src/main/resources/base/profile/shortcuts_config.json', import.meta.url),
    'utf8'
  ));
  assert.deepEqual(shortcutCfg.shortcuts.filter(s => s.visible !== false).map(s => s.shortcutId),
    ['ask_persona', 'voice_recording', 'new_chat', 'open_todos']);
  const forms = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/form_config.json', import.meta.url))).forms;
  assert.deepEqual(forms.map(form => [form.name, form.isDefault]), [
    ['PersonaWidgetCard', true], ['TodosInteractiveWidget', false], ['AgentsPulseWidget', false],
    ['UsageComputersWidget', false], ['QuickRecordWidget', false]
  ]);

  // B6: EntryAbility registers single shortcut controller (no duplicate syncShortcutsOnStatus)
  const entryAbilitySrc = readFileSync(new URL('../entry/src/main/ets/entryability/EntryAbility.ets', import.meta.url), 'utf8');
  assert.doesNotMatch(entryAbilitySrc, /syncShortcutsOnStatus|clearShortcutsOnForget/);

  // B5 + P4 + P5: ImageAnnotationEditor eraser history commit, touchId isolation, arrow apex, no duplicate notifyCanvasAreaChange
  const editorSrc = readFileSync(new URL('../entry/src/main/ets/components/ImageAnnotationEditor.ets', import.meta.url), 'utf8');
  assert.match(editorSrc, /private commitPendingEraseHistory\(\): void/);
  assert.match(editorSrc, /selectTool\([^)]*\): void \{[\s\S]*?this\.commitPendingEraseHistory\(\);/);
  assert.match(editorSrc, /undoAction\(\): void \{[\s\S]*?this\.commitPendingEraseHistory\(\);/);
  assert.match(editorSrc, /handleBarrelDoubleTap\([^)]*\): void \{[\s\S]*?this\.commitPendingEraseHistory\(\);/);
  assert.match(editorSrc, /aboutToDisappear\(\): void \{[\s\S]*?this\.commitPendingEraseHistory\(\);/);
  assert.match(editorSrc, /sample\.touchId !== this\.strokeSession\.touchId/);
  assert.match(editorSrc, /findArrowTipPoint\(rawPts\)/);
  assert.doesNotMatch(editorSrc, /configureInstantShape\([\s\S]{0,200}notifyCanvasAreaChange/);
  assert.doesNotMatch(editorSrc, /event\.timestamp\s*>\s*1e12/);

  // P6 + P7 + P8: Widget layout polish, pending sync string usage, and profile/manager routing
  const todosCardSrc = readFileSync(new URL('../entry/src/main/ets/widget/pages/TodosInteractiveWidget.ets', import.meta.url), 'utf8');
  assert.match(todosCardSrc, /widget_todos_pending_sync/);
  const agentsCardSrc = readFileSync(new URL('../entry/src/main/ets/widget/pages/AgentsPulseWidget.ets', import.meta.url), 'utf8');
  assert.match(agentsCardSrc, /\.padding\(12\)/);
  assert.match(agentsCardSrc, /Column\(\{ space: 6 \}\)/);
  assert.match(agentsCardSrc, /widgetRouteParams\('AgentsPulseWidget', 'session', this\.topAgentProfile, this\.topAgentManager/);
  const usageCardSrc = readFileSync(new URL('../entry/src/main/ets/widget/pages/UsageComputersWidget.ets', import.meta.url), 'utf8');
  assert.match(usageCardSrc, /\.padding\(12\)/);
  assert.match(usageCardSrc, /Column\(\{ space: 6 \}\)/);

  // Validate form_config.json & module.json5
  const formCfg = JSON.parse(readFileSync(new URL('../entry/src/main/resources/base/profile/form_config.json', import.meta.url), 'utf8'));
  assert.equal(formCfg.forms.length, 5);
  assert.equal(formCfg.forms.filter((f) => f.isDefault === true).length, 1);
  for (const form of formCfg.forms) {
    assert.equal(existsSync(new URL('../entry/src/main/' + form.src.replace(/^\.\//, ''), import.meta.url)), true);
  }
  const moduleJson = JSON.parse(readFileSync(new URL('../entry/src/main/module.json5', import.meta.url), 'utf8'));
  assert.equal(moduleJson.module.extensionAbilities.find((e) => e.name === 'PersonaWorkSchedulerAbility')?.type, 'workScheduler');
  assert.equal(moduleJson.module.requestPermissions.some((p) => p.name === 'ohos.permission.STYLUS_FRAME_BOOST'), true);

  // Zero hardcoded hex colors, zero any/unknown, zero missing tr() keys across all Wave 29C files
  const waveFiles = [
    'core/PenkitStroke.ts',
    'core/WidgetCards.ts',
    'core/HomeShortcuts.ts',
    'platform/WidgetSharedStore.ets',
    'platform/NativePenkit.ets',
    'platform/NativeWorkScheduler.ets',
    'platform/NativeHomeShortcuts.ets',
    'platform/NativeShortcutsSync.ets',
    'platform/NativeFormSync.ets',
    'formability/PersonaFormAbility.ets',
    'workscheduler/PersonaWorkSchedulerAbility.ets',
    'widget/pages/TodosInteractiveWidget.ets',
    'widget/pages/AgentsPulseWidget.ets',
    'widget/pages/UsageComputersWidget.ets',
    'widget/pages/QuickRecordWidget.ets',
    'components/ImageAnnotationEditor.ets'
  ];
  for (const rel of waveFiles) {
    const src = readFileSync(new URL('../entry/src/main/ets/' + rel, import.meta.url), 'utf8');
    assert.doesNotMatch(src, /:\s*(?:any|unknown)\b|\bas\s+(?:any|unknown)\b|<any>|<unknown>/, `${rel} uses any/unknown`);
    if (rel.endsWith('.ets')) {
      assert.deepEqual(src.match(/#[0-9A-Fa-f]{6,8}\b/g) || [], [], `${rel} has hardcoded hex color`);
    }
    for (const m of src.matchAll(/\btr\(\s*'([a-z0-9_]+)'\s*\)/g)) {
      for (const loc of locales) {
        assert.equal(allByLocale.get(loc).has(m[1]), true, `${rel}: ${loc} missing tr('${m[1]}')`);
      }
    }
  }
});
