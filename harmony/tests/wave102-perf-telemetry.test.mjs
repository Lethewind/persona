import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import {
  StartupTtiTracker, FrameJankTracker, MemoryWatermarkTracker
} from '../entry/src/main/ets/core/PerfTelemetry.ts';

function near(actual, expected) {
  assert.ok(Math.abs(actual - expected) < 1e-7, `${actual} != ${expected}`);
}

function sample(atMs, used) {
  return { atMs, vmHeapUsedKb: used, vmHeapTotalKb: used * 2, rssKb: used * 4,
    pssKb: used * 3, nativeHeapKb: used / 2 };
}

test('cold TTI is single-fire, additive and inclusive at budget; skew cannot move a milestone backwards', () => {
  const tracker = new StartupTtiTracker();
  tracker.markInteractive(10000);
  tracker.markAbilityCreate(0);
  tracker.markAbilityCreate(4000);
  tracker.markWindowStageCreate(100);
  tracker.markWindowStageCreate(3000);
  tracker.markFirstPaint(90);
  tracker.markFirstPaint(2000);
  assert.equal(tracker.snapshot().cold, undefined);
  tracker.markInteractive(1500);
  tracker.markInteractive(1550);
  const snapshot = tracker.snapshot();
  assert.equal(snapshot.cold_budget_ms, 1500);
  assert.deepEqual(snapshot.cold, { kind: 'cold', ttiMs: 1500, withinBudget: true,
    create_to_window_ms: 100, window_to_paint_ms: 0, paint_to_interactive_ms: 1400 });
  snapshot.cold.ttiMs = -1;
  assert.equal(tracker.snapshot().cold.ttiMs, 1500);
  const late = new StartupTtiTracker();
  late.markAbilityCreate(100);
  late.markWindowStageCreate(120);
  late.markFirstPaint(150);
  late.markInteractive(1601);
  assert.deepEqual(late.snapshot().cold, { kind: 'cold', ttiMs: 1501, withinBudget: false,
    create_to_window_ms: 20, window_to_paint_ms: 30, paint_to_interactive_ms: 1451 });
});

test('warm resumes ignore duplicate marks and abandon interrupted epochs', () => {
  const tracker = new StartupTtiTracker();
  tracker.markWarmInteractive(10);
  tracker.markForeground(500);
  tracker.markForeground(800);
  tracker.markWarmInteractive(900);
  tracker.markWarmInteractive(1100);
  assert.equal(tracker.snapshot().warm_budget_ms, 400);
  assert.deepEqual(tracker.snapshot().warm, { kind: 'warm', ttiMs: 400, withinBudget: true });
  tracker.markForeground(1000);
  tracker.markBackground();
  tracker.markWarmInteractive(5000);
  assert.equal(tracker.snapshot().warmCount, 1);
  tracker.markForeground(2000);
  tracker.markWarmInteractive(1900);
  assert.equal(tracker.snapshot().warm.ttiMs, 0);
  tracker.markForeground(3000);
  tracker.markWarmInteractive(3401);
  assert.equal(tracker.snapshot().warmCount, 3);
  assert.deepEqual(tracker.snapshot().warm, { kind: 'warm', ttiMs: 401, withinBudget: false });
});

for (const hz of [60, 90, 120]) {
  test(`${hz} Hz strict slow/jank boundaries and inclusive freeze boundary`, () => {
    const tracker = new FrameJankTracker(hz);
    const budget = 1000 / hz;
    assert.equal(tracker.snapshot().fps, 0);
    for (const ms of [0, -1, NaN, Infinity, budget, 1.5 * budget, 1.5 * budget + 0.01,
      2 * budget, 2 * budget + 0.01, 699.99, 700]) tracker.recordFrameDurationMs(ms);
    const metrics = tracker.snapshot();
    near(metrics.budgetMs, budget);
    assert.equal(metrics.sampleCount, 7);
    assert.equal(metrics.nominalFrames, 2);
    assert.equal(metrics.slowFrames, 5);
    assert.equal(metrics.jankFrames, 3);
    assert.equal(metrics.frozenFrames, 1);
  });
}

test('nanosecond targets govern the following interval, not the previous one or a pause', () => {
  const frames = new FrameJankTracker();
  frames.onFrame(0, 8333333);
  frames.onFrame(14000000, 30666667); // 14 ms is slow at 120 Hz
  frames.onFrame(28000000, 39111111); // 14 ms is nominal at 60 Hz
  frames.onFrame(28000000);
  frames.onFrame(1000);
  frames.onFrame(NaN);
  frames.onFrame(51000000); // 23 ms is jank at 90 Hz
  assert.equal(frames.snapshot().refreshHz, 90);
  assert.equal(frames.snapshot().slowFrames, 2);
  assert.equal(frames.snapshot().jankFrames, 1);
  frames.onBackground();
  frames.onFrame(8e9, 8e9 + 16666667);
  frames.onFrame(8e9 + 16000000);
  assert.equal(frames.snapshot().sampleCount, 4);
  assert.equal(frames.snapshot().frozenFrames, 0);
  assert.equal(frames.snapshot().totalWindowMs, 67);
});

test('LTPO idle callbacks use the predicted interval even below one Hz; real overruns still count', () => {
  const frames = new FrameJankTracker(120);
  frames.onFrame(0, 100e6);
  frames.onFrame(100e6, 1.1e9);
  frames.onFrame(1.1e9, 2.7e9);
  near(frames.snapshot().budgetMs, 1600);
  frames.onFrame(2.7e9, 2.8e9);
  const idle = frames.snapshot();
  assert.equal(idle.nominalFrames, 3);
  assert.equal(idle.hitchMs, 0);
  assert.equal(idle.frozenFrames, 0);
  frames.onFrame(3.5e9, 4.5e9);
  assert.equal(frames.snapshot().jankFrames, 1);
  assert.equal(frames.snapshot().frozenFrames, 1);
  near(frames.snapshot().hitchMs, 700);
  frames.onBackground();
  assert.equal(frames.snapshot().refreshHz, 120);
  frames.setRefreshHz(1);
  frames.recordFrameDurationMs(1000);
  assert.equal(frames.snapshot().nominalFrames, 4);
  assert.equal(frames.snapshot().frozenFrames, 1);
});

test('nearest-rank percentiles, FPS and hitch ratio use the full rolling window, not the 50-event history', () => {
  const frames = new FrameJankTracker();
  for (let ms = 1; ms <= 100; ms++) frames.recordFrameDurationMs(ms, ms * 100);
  const first = frames.snapshot();
  near(first.meanMs, 50.5);
  near(first.fps, 1000 / 50.5);
  assert.equal(first.p95Ms, 95);
  assert.equal(first.p99Ms, 99);
  near(first.hitchMs, 5050 - 325 - 75 * (1000 / 60));
  near(first.hitchTimeRatio, first.hitchMs / 5050);
  assert.equal(first.recentHitchesMs.length, 50);
  near(first.recentHitchesMs[0], 51 - 1000 / 60);
  first.recentHitchesMs.length = 0;
  frames.recordFrameDurationMs(730);
  for (let i = 0; i < 300; i++) frames.recordFrameDurationMs(10);
  const rolling = frames.snapshot();
  assert.equal(rolling.sampleCount, 300);
  assert.equal(rolling.p99Ms, 10);
  assert.equal(rolling.fps, 100);
  assert.equal(rolling.hitchTimeRatio, 0);
  assert.equal(rolling.frozenFrames, 0);
  assert.equal(rolling.recentHitchesMs.length, 50);
  near(rolling.recentHitchesMs.at(-1), 730 - 1000 / 60);
});

test('memory peaks survive ring wrap and invalid readings; trim drops reset only sustained growth', () => {
  const memory = new MemoryWatermarkTracker(3, 100, 10);
  const high = sample(0, 1000);
  memory.recordSample(high);
  high.rssKb = 1;
  for (let i = 1; i <= 150; i++) memory.recordSample(sample(i * 100, 10));
  memory.recordSample(sample(15001, NaN));
  memory.recordSample(sample(15002, 40));
  // Only VM usage grows, so a measured VM drop should clear the warning.
  memory.recordSample(vmOnly(15100, 20));
  memory.recordSample(vmOnly(15200, 30));
  assert.equal(memory.snapshot().slopeWarning, false);
  memory.recordSample(vmOnly(15300, 40));
  memory.recordTrim('low', 2, 0, 40, 44);
  assert.equal(memory.snapshot().slopeWarning, true);
  assert.equal(memory.snapshot().lastTrim.reclaimedVmKb, 0);
  memory.recordTrim('critical', 3, 1, 44, 0);
  assert.equal(memory.snapshot().slopeWarning, true);
  memory.recordTrim('critical', 3, 1, 44, 20);
  const result = memory.snapshot();
  assert.equal(result.slopeWarning, false);
  assert.equal(result.trimCount, 3);
  assert.deepEqual(result.lastTrim, { level: 'critical', evictedFilesCount: 3,
    evictedModulesCount: 1, reclaimedVmKb: 24 });
  assert.equal(result.sampleCount, 120);
  assert.equal(result.peakRssKb, 4000);
  assert.equal(result.peakPssKb, 3000);
  assert.equal(result.peakVmHeapUsedKb, 1000);
  assert.equal(result.peakNativeHeapKb, 500);
  result.lastTrim.level = 'untrusted';
  assert.equal(memory.snapshot().lastTrim.level, 'critical');
});

for (const counter of ['nativeHeapKb', 'rssKb']) {
  test(`VM reclamation preserves three consecutive ${counter} growth windows`, () => {
    const memory = new MemoryWatermarkTracker();
    for (let step = 0; step <= 3; step++) {
      memory.recordSample({ ...vmOnly(step * 30000), [counter]: 2048 + step * 1536 });
      memory.recordTrim('low', 0, 0, 100, 50);
      assert.equal(memory.snapshot().risingWindows, step);
    }
    assert.equal(memory.snapshot().slopeWarning, true);
    memory.resetTrend();
    assert.equal(memory.snapshot().risingWindows, 0);
  });
}

test('the default slope threshold rejects 1 KB noise but includes sustained 1 MiB steps', () => {
  const memory = new MemoryWatermarkTracker();
  for (let step = 0; step <= 3; step++) {
    memory.recordSample({ ...sample(step * 30000, 10), pssKb: 2000 + step });
  }
  assert.equal(memory.snapshot().risingWindows, 0);
  for (let step = 1; step <= 3; step++) {
    memory.recordSample({ ...sample((3 + step) * 30000, 10), pssKb: 2003 + step * 1024 });
  }
  assert.equal(memory.snapshot().slopeWarning, true);
});

// Exercise the real .ets lifecycle and API wrapper. Only the platform modules
// are replaced; keep the injected optimizer and telemetry implementation intact.
const hooks = registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.')) return { url: 'perf-test:' + specifier, shortCircuit: true };
    if (context.parentURL?.endsWith('/HarmonyPerfMonitor.ets')) {
      const ext = specifier.startsWith('../core/') ? '.ts' : '.ets';
      return { url: new URL(specifier + ext, context.parentURL).href, shortCircuit: true };
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('perf-test:')) return { format: 'module', shortCircuit: true, source: `
      export const AbilityConstant = {}, appMemoryOptimizer = {}, systemDateTime = {};
      export class FrameCallback {}
      export const UIContext = {}, window = {};
      export const taskpool = {Task: class {constructor(fn) { this.fn = fn; }}, execute: task => task.fn()};
      export const hidebug = {}, hiAppEvent = {}, displaySync = {};
    ` };
    if (url.endsWith('.ets')) return { format: 'module', shortCircuit: true,
      source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8').replace('@Concurrent', '')) };
    return next(url, context);
  }
});
const { HarmonyPerfMonitor } = await import('../entry/src/main/ets/platform/HarmonyPerfMonitor.ets');
const { NativeMemoryOptimizer } = await import('../entry/src/main/ets/platform/NativeMemoryOptimizer.ets');
const { hidebug, hiAppEvent } = await import('@kit.PerformanceAnalysisKit');
const { systemDateTime } = await import('@kit.BasicServicesKit');
const { displaySync } = await import('@kit.ArkGraphics2D');
hooks.deregister();

function stageFor(context) {
  return { getMainWindowSync: () => ({ getUIContext: () => context }) };
}

const immediate = { postFrameCallback: cb => cb.onIdle(1) };

function vmOnly(atMs, used = 100) {
  return { atMs, vmHeapUsedKb: used, vmHeapTotalKb: 1000, rssKb: 0, nativeHeapKb: 0 };
}

test('foreground ownership fences queued callbacks, interrupted resumes and disposed epochs', async t => {
  let now = 100, used = 400, stops = 0, unwatch = 0, resolvePss;
  const callbacks = [];
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => false });
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now,
    readMemory: at => sample(at, used),
    readPssKb: () => new Promise(resolve => { resolvePss = resolve; }),
    startFrames: callback => { callbacks.push(callback); return () => { stops++; }; },
    watchEvents: () => () => { unwatch++; }
  }, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  assert.equal(callbacks.length, 0);
  monitor.onForeground();
  monitor.onForeground();
  monitor.markInteractive();
  assert.equal(monitor.snapshot().startup.cold, undefined);
  now = 125;
  monitor.onContentLoaded({ postFrameCallback: frame => frame.onIdle(1) }, true);
  assert.equal(monitor.snapshot().startup.cold.ttiMs, 25);
  callbacks[0](0);
  callbacks[0](10000000);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  monitor.onBackground();
  monitor.onBackground();
  monitor.onForeground();
  monitor.onBackground();
  now = 8000;
  let rendered;
  monitor.onForeground(stageFor({ postFrameCallback: cb => { rendered = cb; } }));
  callbacks[0](5000000000);
  callbacks[1](6000000000);
  now = 8200;
  callbacks[2](8000000000);
  callbacks[2](8010000000);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  rendered.onIdle(1);
  const state = monitor.snapshot();
  assert.equal(state.startup.warm.ttiMs, 200);
  assert.equal(state.startup.warmCount, 1);
  assert.equal(state.frames.frozenFrames, 0);
  assert.equal(state.frames.sampleCount, 2);
  optimizer.addTrimListener(() => { used = 300; });
  const unsubscribe = optimizer.subscribeReport(() => { throw Error('observer failure'); });
  assert.equal(optimizer.handleMemoryLevel(0).trimListenersInvoked, 1);
  unsubscribe();
  unsubscribe();
  assert.equal(monitor.snapshot().memory.lastTrim.reclaimedVmKb, 100);
  const pending = monitor.sampleMemoryNow();
  monitor.dispose();
  monitor.dispose();
  assert.equal(stops, 3);
  assert.equal(unwatch, 1);
  assert.equal(optimizer.reportListenerCount, 0);
  assert.equal(monitor.activeHandleCount, 0);
  monitor.markAbilityCreate();
  resolvePss(99999);
  assert.equal(await pending, undefined);
  callbacks[2](10000000000);
  assert.equal(monitor.snapshot().memory.sampleCount, 0);
  assert.equal(monitor.snapshot().startup.cold, undefined);
});

test('adaptive display downshift does not manufacture slow frames', () => {
  const frames = new FrameJankTracker(120);
  frames.onFrame(0, 33333333);
  frames.onFrame(33333333, 66666666);
  assert.equal(frames.snapshot().refreshHz, 30);
  assert.equal(frames.snapshot().nominalFrames, 1);
});

test('an unavailable VM counter cannot hide sustained process growth', () => {
  const tracker = new MemoryWatermarkTracker(2, 10, 1);
  tracker.recordSample(sample(0, 10));
  tracker.recordSample(sample(10, 12));
  tracker.recordSample({ ...sample(20, 14), vmHeapUsedKb: 0 });
  assert.equal(tracker.snapshot().slopeWarning, true);
  assert.equal(tracker.snapshot().rssKb, 56);
  tracker.recordSample(sample(30, 10));
  assert.equal(tracker.snapshot().slopeWarning, false);
});

test('cold and warm interactivity require a rendered ready frame in the current epoch', async t => {
  let now = 0, tick;
  const queue = [];
  const context = { postFrameCallback: callback => queue.push(callback) };
  const stage = stageFor(context);
  const monitor = new HarmonyPerfMonitor({
    nowMs: () => now, readMemory: at => sample(at, 100),
    startFrames: callback => { tick = callback; return () => {}; }
  });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onContentLoaded(context, false);
  monitor.onForeground(stage);
  await Promise.resolve();
  assert.equal(monitor.snapshot().memory.peakVmHeapUsedKb, 100);
  now = 50;
  queue.shift().onIdle(1);
  now = 150;
  monitor.onModelReady(stage);
  tick(1e9);
  assert.equal(monitor.snapshot().startup.cold, undefined);
  now = 160;
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.cold.paint_to_interactive_ms, 110);
  monitor.onBackground();
  monitor.onForeground(stage);
  monitor.onBackground();
  now = 5000;
  monitor.onForeground(stage);
  tick(5e9);
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  now = 5420;
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.warm.ttiMs, 420);
  assert.equal(monitor.snapshot().status, 'degraded');
  monitor.dispose();
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground(stage);
  monitor.onContentLoaded(context, true);
  monitor.onBackground();
  now = 9000;
  monitor.onForeground(stage);
  queue.shift().onIdle(1);
  queue.shift().onIdle(1);
  assert.equal(monitor.snapshot().startup.cold, undefined);
  assert.equal(monitor.snapshot().startup.warmCount, 1);
});

test('no stage or failed render registration leaves the resume unmeasured despite ticks', t => {
  let tick;
  const monitor = new HarmonyPerfMonitor({ nowMs: () => 42, readMemory: vmOnly,
    startFrames: callback => { tick = callback; } });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground();
  monitor.onContentLoaded(immediate, true);
  assert.ok(monitor.snapshot().startup.cold);
  const unavailable = () => { throw Error('unavailable'); };
  for (const stage of [undefined, { getMainWindowSync: () => ({ getUIContext: unavailable }) },
    stageFor({ postFrameCallback: unavailable })]) {
    monitor.onBackground();
    monitor.onForeground(stage);
    tick(0);
    tick(16e6);
    monitor.onModelReady(stageFor(immediate));
    assert.equal(monitor.snapshot().startup.warmCount, 0);
  }
  monitor.onBackground();
  monitor.onForeground(stageFor(immediate));
  assert.equal(monitor.snapshot().startup.warmCount, 1);
});

test('replaced content cannot inherit a queued ready render or late load from the same epoch', t => {
  const queue = [];
  const context = { postFrameCallback: cb => queue.push(cb) };
  const monitor = new HarmonyPerfMonitor({ nowMs: () => 100, readMemory: vmOnly });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground();
  monitor.onContentLoaded(context, true);
  monitor.onContentLoaded(context, false);
  queue.shift().onIdle(1); // A's ready callback after B replaced it
  queue.shift().onIdle(1); // B painted but is not ready
  assert.equal(monitor.snapshot().startup.cold, undefined);
  monitor.onBackground();
  monitor.onForeground(stageFor(immediate));
  assert.equal(monitor.snapshot().startup.warmCount, 0); // B is still not ready
  monitor.onModelReady(stageFor(context));
  const stale = monitor.markContentLoading();
  queue.shift().onIdle(1);
  monitor.markWindowStageCreate();
  monitor.onContentLoaded(immediate, true, stale);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  monitor.onContentLoaded(immediate, true, monitor.markContentLoading());
  assert.equal(monitor.snapshot().startup.warmCount, 1);
});

test('missing start or completion timestamps never produce passing TTIs', () => {
  for (const missing of [undefined, -1, NaN, Infinity]) {
    for (const startMissing of [true, false]) {
      const tracker = new StartupTtiTracker();
      tracker.markAbilityCreate(startMissing ? missing : 10);
      tracker.markWindowStageCreate(20);
      tracker.markFirstPaint(30);
      tracker.markInteractive(startMissing ? 40 : missing);
      tracker.markInteractive(50);
      tracker.markForeground(startMissing ? missing : 60);
      tracker.markWarmInteractive(startMissing ? 70 : missing);
      tracker.markWarmInteractive(80);
      assert.equal(tracker.snapshot().cold, undefined);
      assert.equal(tracker.snapshot().warmCount, 0);
    }
  }
});

test('a throwing uptime provider cannot synthesize cold or warm success', t => {
  let working = false;
  const monitor = new HarmonyPerfMonitor({ readMemory: vmOnly, nowMs: () => {
    if (!working) throw Error('unavailable');
    return 123;
  } });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.onForeground();
  monitor.onContentLoaded(immediate, true);
  monitor.onBackground();
  monitor.onForeground(stageFor(immediate));
  assert.equal(monitor.snapshot().startup.cold, undefined);
  assert.equal(monitor.snapshot().startup.warmCount, 0);
  working = true;
  monitor.onBackground();
  monitor.onForeground(stageFor(immediate));
  assert.equal(monitor.snapshot().startup.warmCount, 1);
});

test('trim and failed PSS reads preserve the measured value and independent PSS streak', async t => {
  let now = 0, used = 100, pss = 2048;
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => false });
  const monitor = new HarmonyPerfMonitor({ nowMs: () => now, readMemory: at => vmOnly(at, used),
    readPssKb: async () => { if (!pss) throw Error('unavailable'); return pss; } }, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  await monitor.sampleMemoryNow();
  now = 30000;
  pss = 3072;
  await monitor.sampleMemoryNow();
  now = 60000;
  monitor.onMemoryLevel(1);
  used = 50;
  optimizer.handleMemoryLevel(1);
  assert.equal(monitor.snapshot().memory.pssKb, 3072);
  assert.equal(monitor.snapshot().memory.risingWindows, 1);
  pss = undefined;
  assert.equal((await monitor.sampleMemoryNow()).pssKb, undefined);
  assert.equal(monitor.snapshot().memory.pssKb, 3072);
  pss = 4096;
  await monitor.sampleMemoryNow();
  assert.equal(monitor.snapshot().memory.risingWindows, 2);
  now = 90000;
  pss = 5120;
  await monitor.sampleMemoryNow();
  assert.equal(monitor.snapshot().memory.slopeWarning, true);
});

test('out-of-order PSS reads cannot replace newer scheduled counters or a trim snapshot', async t => {
  const reads = [];
  let now = 0, used = 900;
  const monitor = new HarmonyPerfMonitor({ nowMs: () => now,
    readMemory: at => sample(at, used),
    readPssKb: () => new Promise(resolve => reads.push(resolve)) });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  const first = monitor.sampleMemoryNow();
  now = 30000;
  used = 200;
  const second = monitor.sampleMemoryNow();
  now = 31000;
  used = 400;
  reads[1](700);
  assert.deepEqual(await second, { ...sample(30000, 200), pssKb: 700 });
  const latest = monitor.snapshot().memory;
  assert.equal(latest.sampleCount, 1);
  assert.equal(latest.vmHeapUsedKb, 200);
  assert.equal(latest.pssKb, 700);
  reads[0](9000);
  assert.equal(await first, undefined);
  assert.deepEqual(monitor.snapshot().memory, latest);

  const pending = monitor.sampleMemoryNow();
  used = 100;
  monitor.onMemoryLevel(1);
  const trim = monitor.snapshot().memory;
  assert.equal(trim.vmHeapUsedKb, 100);
  reads[2](8000);
  assert.equal(await pending, undefined);
  assert.deepEqual(monitor.snapshot().memory, trim);
});

test('PSS worker latency cannot shorten a scheduled VM trend window', async t => {
  let now = 0, used = 100;
  const monitor = new HarmonyPerfMonitor({ nowMs: () => now, readMemory: at => vmOnly(at, used),
    readPssKb: async () => { now += now % 60000 === 0 ? 500 : 1; return undefined; } });
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  for (let i = 0; i <= 3; i++) {
    now = i * 30000;
    used += 1024;
    assert.equal((await monitor.sampleMemoryNow()).atMs, i * 30000);
  }
  assert.equal(monitor.snapshot().memory.slopeWarning, true);
});

test('an unpaired pre-trim reading expires and never crosses background or disposal', t => {
  let now = 0, used = 900;
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => false });
  optimizer.addTrimListener(() => { used -= 10; });
  const monitor = new HarmonyPerfMonitor({ nowMs: () => now, readMemory: at => vmOnly(at, used) }, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.onForeground();
  for (const abandon of [() => { now += 10000; }, () => monitor.onBackground(),
    () => { monitor.dispose(); monitor.markAbilityCreate(); }]) {
    monitor.onMemoryLevel(1);
    abandon();
    used -= 100;
    optimizer.handleMemoryLevel(1);
    assert.equal(monitor.snapshot().memory.lastTrim.reclaimedVmKb, 10);
  }
  monitor.onMemoryLevel(1);
  used -= 100;
  optimizer.handleMemoryLevel(1);
  assert.equal(monitor.snapshot().memory.lastTrim.reclaimedVmKb, 110);
});

function checkSafe(value) {
  if (typeof value === 'object' && value !== null) {
    for (const child of Object.values(value)) checkSafe(child);
  } else if (typeof value === 'string') {
    assert.ok(['display_callback', 'cold', 'warm', 'ok', 'degraded', 'normal', 'moderate', 'low', 'critical'].includes(value));
  } else assert.ok(Number.isFinite(value) || typeof value === 'boolean');
}

test('SDK guards, partial readings, cleanup on failed start and allowlisted diagnostics only', async t => {
  const previous = globalThis.canIUse;
  globalThis.canIUse = () => true;
  t.after(() => { globalThis.canIUse = previous; });
  let watcher, removed, frame, off, stopped = 0;
  Object.assign(systemDateTime, { TimeType: { ACTIVE: 0 }, getUptime: () => 100 });
  const unsupported = () => { throw Error('unavailable'); };
  Object.assign(hidebug, {
    getAppVMMemoryInfo: () => ({ heapUsed: 1024n, totalHeap: 2048n }),
    getRssInfo: unsupported, getPss: () => 3000n, getNativeHeapAllocatedSize: () => 4096n
  });
  Object.assign(hiAppEvent, {
    domain: { OS: 'OS' }, event: { APP_FREEZE: 'a', MAIN_THREAD_JANK: 'b', RESOURCE_OVERLIMIT: 'c' },
    addWatcher: obj => { watcher = obj; return {}; }, removeWatcher: obj => { removed = obj; }
  });
  displaySync.create = () => ({ on: (_, fn) => { frame = fn; }, start: unsupported,
    off: (_, fn) => { off = fn; }, stop: () => { stopped++; } });
  const optimizer = new NativeMemoryOptimizer({ canUseCapability: () => true,
    evictFilePages: async () => {}, evictModuleFilePages: async () => {} }, ['private.so'], ['privateModule']);
  const monitor = new HarmonyPerfMonitor(undefined, optimizer);
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  monitor.markWindowStageCreate();
  monitor.markFirstPaint();
  monitor.markInteractive();
  monitor.onForeground();
  assert.equal(stopped, 1);
  assert.ok(frame && off === frame);
  const reading = await monitor.sampleMemoryNow();
  assert.equal(reading.pssKb, 3000);
  assert.equal(reading.rssKb, 0);
  assert.equal(reading.vmHeapTotalKb, 2048);
  assert.equal(reading.nativeHeapKb, 4);
  hidebug.getAppVMMemoryInfo = unsupported;
  hidebug.getPss = unsupported;
  const partial = await monitor.sampleMemoryNow();
  assert.equal(partial.nativeHeapKb, 4);
  assert.equal(partial.pssKb, undefined);
  assert.equal(monitor.snapshot().memory.pssKb, 3000);
  assert.equal(monitor.snapshot().status, 'ok');
  optimizer.handleMemoryLevel(2);
  const payload = { params: { session: '/private/example', timezone: 'UTC', locale: 'en-US', user: 'private' } };
  watcher.onReceive('OS', [null, { name: 'a' }]);
  watcher.onReceive('OS', ['a', 'b', 'b', 'c', 'private'].map(name => ({ name, appEventInfos: [payload] })));
  const json = monitor.exportDiagnosticsJson();
  const result = JSON.parse(json);
  assert.equal(result.cadenceSource, 'display_callback');
  assert.equal(result.memory.pssKb, 3000);
  assert.equal(result.mainThreadJanks, 2);
  assert.equal(result.appFreezes, 1);
  assert.equal(result.resourceOverlimits, 1);
  assert.equal(result.status, 'degraded');
  assert.equal(result.memory.lastTrim.evictedFilesCount, 1);
  assert.equal(result.memory.lastTrim.evictedModulesCount, 1);
  assert.doesNotMatch(json, /private|session|user|locale|timezone|culture|path|fileName|atMs|timestamp|UTC|en-US/i);
  checkSafe(result);
  monitor.dispose();
  assert.equal(removed, watcher);
  assert.equal(monitor.activeHandleCount, 0);
});

test('a null watcher holder adds no handle; unavailable SDK capabilities skip native reads', async t => {
  const previous = globalThis.canIUse;
  t.after(() => { globalThis.canIUse = previous; });
  let watches = 0, reads = 0, timeAvailable = false;
  globalThis.canIUse = cap => cap === 'SystemCapability.HiviewDFX.HiAppEvent' ||
    (timeAvailable && cap === 'SystemCapability.MiscServices.Time');
  Object.assign(hiAppEvent, {
    domain: { OS: 'OS' }, event: { APP_FREEZE: 'a', MAIN_THREAD_JANK: 'b', RESOURCE_OVERLIMIT: 'c' },
    addWatcher: () => { watches++; return null; }
  });
  Object.assign(systemDateTime, { TimeType: { ACTIVE: 0 }, getUptime: () => { reads++; return 42; } });
  for (const name of ['getAppVMMemoryInfo', 'getRssInfo', 'getNativeHeapAllocatedSize', 'getPss']) {
    hidebug[name] = () => { reads++; return 0; };
  }
  const monitor = new HarmonyPerfMonitor();
  t.after(() => monitor.dispose());
  monitor.markAbilityCreate();
  assert.equal(watches, 1);
  assert.equal(monitor.activeHandleCount, 1); // only the optimizer observer
  assert.equal(reads, 0);
  timeAvailable = true;
  assert.equal((await monitor.sampleMemoryNow()).pssKb, undefined);
  assert.equal(reads, 1); // uptime only
});
