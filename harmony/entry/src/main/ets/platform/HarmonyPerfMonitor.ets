import { displaySync } from '@kit.ArkGraphics2D';
import { FrameCallback, UIContext, window } from '@kit.ArkUI';
import { taskpool } from '@kit.ArkTS';
import { systemDateTime } from '@kit.BasicServicesKit';
import { hidebug, hiAppEvent } from '@kit.PerformanceAnalysisKit';
import { FrameJankTracker, MemoryWatermarkTracker, StartupTtiTracker } from '../core/PerfTelemetry';
import type { MemorySample, PerfDiagnosticsSnapshot } from '../core/PerfTelemetry';
import { resolveMemoryPressureTier } from '../core/RuntimeMemoryBudget';
import { NativeMemoryOptimizer, nativeMemoryOptimizer } from './NativeMemoryOptimizer';
import type { MemoryTrimReport } from './NativeMemoryOptimizer';

type Stop = () => void;
type FrameListener = (timestampNs: number, targetTimestampNs?: number) => void;
type EventListener = (freezes: number, janks: number, overlimits: number) => void;

export interface PerfMonitorBackend {
  nowMs: () => number | undefined;
  readMemory: (atMs: number) => MemorySample;
  readPssKb?: () => Promise<number | undefined>;
  startFrames?: (listener: FrameListener) => Stop | undefined;
  watchEvents?: (listener: EventListener) => Stop | undefined;
}

const PRE_TRIM_TTL_MS = 10000;

function uptimeMs(): number | undefined {
  if (!canIUse('SystemCapability.MiscServices.Time')) return undefined;
  return systemDateTime.getUptime(systemDateTime.TimeType.ACTIVE);
}

function readMemory(atMs: number): MemorySample {
  const sample: MemorySample = {
    rssKb: 0, vmHeapUsedKb: 0, vmHeapTotalKb: 0, nativeHeapKb: 0, atMs
  };
  try {
    if (!canIUse('SystemCapability.HiviewDFX.HiProfiler.HiDebug')) return sample;
  } catch (_) { return sample; }
  try {
    const vm = hidebug.getAppVMMemoryInfo();
    sample.vmHeapUsedKb = Number(vm.heapUsed);
    sample.vmHeapTotalKb = Number(vm.totalHeap);
  } catch (_) {}
  try { sample.rssKb = Number(hidebug.getRssInfo().rss); } catch (_) {}
  try { sample.nativeHeapKb = Number(hidebug.getNativeHeapAllocatedSize()) / 1024; } catch (_) {}
  return sample;
}

// Reading smaps_rollup on the UI thread can itself cause a hitch. VM counters,
// in contrast, must be read in the main VM rather than a worker's VM.
@Concurrent
function workerPssKb(): number | undefined {
  try {
    const pss = Number(hidebug.getPss());
    if (Number.isFinite(pss) && pss > 0) return pss;
  } catch (_) {}
  return undefined;
}

async function readPssKb(): Promise<number | undefined> {
  try {
    if (!canIUse('SystemCapability.HiviewDFX.HiProfiler.HiDebug')) return undefined;
    return await taskpool.execute(new taskpool.Task(workerPssKb)) as number | undefined;
  } catch (_) { return undefined; }
}

function startFrames(listener: FrameListener): Stop | undefined {
  if (!canIUse('SystemCapability.ArkUI.ArkUI.Full')) return undefined;
  let sync: displaySync.DisplaySync;
  try { sync = displaySync.create(); } catch (_) { return undefined; }
  const frame = (info: displaySync.IntervalInfo): void => {
    try { listener(info.timestamp, info.targetTimestamp); } catch (_) {}
  };
  const stop = (): void => {
    try { sync.stop(); } catch (_) {}
    try { sync.off('frame', frame); } catch (_) {}
  };
  try {
    sync.on('frame', frame);
    sync.start();
    return stop;
  } catch (_) {
    stop();
    return undefined;
  }
}

let watcherSequence = 0;

function watchEvents(listener: EventListener): Stop | undefined {
  if (!canIUse('SystemCapability.HiviewDFX.HiAppEvent')) return undefined;
  const watcher: hiAppEvent.Watcher = {
    name: 'PersonaPerf' + String(++watcherSequence),
    appEventFilters: [{ domain: hiAppEvent.domain.OS,
      names: [hiAppEvent.event.APP_FREEZE, hiAppEvent.event.MAIN_THREAD_JANK, hiAppEvent.event.RESOURCE_OVERLIMIT] }],
    onReceive: (_domain: string, groups: hiAppEvent.AppEventGroup[]): void => {
      // Never retain or serialize appEventInfos: their params may include user data.
      for (const group of groups) {
        if (!group?.appEventInfos) continue;
        const count = group.appEventInfos.length;
        if (group.name === hiAppEvent.event.APP_FREEZE) listener(count, 0, 0);
        if (group.name === hiAppEvent.event.MAIN_THREAD_JANK) listener(0, count, 0);
        if (group.name === hiAppEvent.event.RESOURCE_OVERLIMIT) listener(0, 0, count);
      }
    }
  };
  try {
    const holder = hiAppEvent.addWatcher(watcher);
    if (!holder) return undefined;
  } catch (_) { return undefined; }
  return (): void => { try { hiAppEvent.removeWatcher(watcher); } catch (_) {} };
}

const deviceBackend: PerfMonitorBackend = {
  nowMs: uptimeMs, readMemory, readPssKb, startFrames, watchEvents
};

class AfterRender extends FrameCallback {
  private readonly action: () => void;
  constructor(action: () => void) { super(); this.action = action; }
  onIdle(_timeLeft: number): void { try { this.action(); } catch (_) {} }
}

export class HarmonyPerfMonitor {
  private readonly backend: PerfMonitorBackend;
  private readonly optimizer: NativeMemoryOptimizer;
  private startup = new StartupTtiTracker();
  private frames = new FrameJankTracker();
  private memory = new MemoryWatermarkTracker();
  private created = false;
  private foreground = false;
  private resumed = false;
  private painted = false;
  private contentLoaded = false;
  private ready = false;
  private contentGeneration = 0;
  private lifetime = 0;
  private epoch = 0;
  private timer?: number;
  private stopFrames?: Stop;
  private stopEvents?: Stop;
  private stopReports?: Stop;
  private preTrim?: MemorySample;
  private memorySampleSeq = 0;
  private committedMemorySampleSeq = 0;
  private appFreezes = 0;
  private mainThreadJanks = 0;
  private resourceOverlimits = 0;

  constructor(backend: PerfMonitorBackend = deviceBackend, optimizer: NativeMemoryOptimizer = nativeMemoryOptimizer) {
    this.backend = backend;
    this.optimizer = optimizer;
  }

  // Never substitute wall time or a cached uptime for an unavailable milestone.
  private nowMs(): number | undefined {
    try {
      const now = this.backend.nowMs();
      if (now !== undefined && Number.isFinite(now) && now >= 0) return now;
    } catch (_) {}
    return undefined;
  }

  markAbilityCreate(): void {
    if (this.created) return;
    this.created = true;
    this.startup.markAbilityCreate(this.nowMs());
    const lifetime = this.lifetime;
    this.stopReports = this.optimizer.subscribeReport((report: MemoryTrimReport): void => {
      if (this.lifetime !== lifetime) return;
      const atMs = this.nowMs();
      const before = this.freshPreTrim(atMs);
      this.preTrim = undefined;
      const after = this.captureMemory(atMs);
      this.memory.recordTrim(resolveMemoryPressureTier(report.level), report.evictedFiles.length,
        report.evictedModules.length, before?.vmHeapUsedKb ?? 0, after?.vmHeapUsedKb ?? 0);
    }, (): void => {
      if (this.lifetime !== lifetime) return;
      const atMs = this.nowMs();
      if (!this.freshPreTrim(atMs)) this.preTrim = this.captureMemory(atMs);
    });
    try {
      this.stopEvents = this.backend.watchEvents?.((freezes: number, janks: number, overlimits: number): void => {
        if (this.lifetime !== lifetime) return;
        this.appFreezes += freezes;
        this.mainThreadJanks += janks;
        this.resourceOverlimits += overlimits;
      });
    } catch (_) {}
  }

  markWindowStageCreate(): void {
    if (!this.created) return;
    this.markContentLoading();
    this.startup.markWindowStageCreate(this.nowMs());
  }

  // Invalidate both pending load completions and queued renders, even when
  // replacing the root on the same stage without a background transition.
  markContentLoading(): number {
    this.contentLoaded = false;
    this.ready = false;
    this.painted = false;
    return ++this.contentGeneration;
  }

  // loadContent completion alone is not a paint. Wait for ArkUI's first
  // post-render idle opportunity, independently of asynchronous model readiness.
  onContentLoaded(context: UIContext, ready: boolean, generation?: number): void {
    if (!this.created || (generation !== undefined && generation !== this.contentGeneration)) return;
    this.contentGeneration++;
    this.painted = false;
    this.contentLoaded = true;
    this.ready = ready;
    this.afterRender(context, ready);
  }

  onModelReady(stage?: window.WindowStage): void {
    if (!this.created || !this.contentLoaded || !stage) return;
    this.ready = true;
    try { this.afterRender(stage.getMainWindowSync().getUIContext(), true); } catch (_) {}
  }

  private afterRender(context: UIContext, ready: boolean): boolean {
    if (this.resumed && !this.foreground) return false;
    const epoch = this.epoch;
    const generation = this.contentGeneration;
    try {
      context.postFrameCallback(new AfterRender((): void => {
        if (!this.created || epoch !== this.epoch || generation !== this.contentGeneration) return;
        this.markFirstPaint();
        if (!ready) return;
        this.markInteractive();
        if (this.resumed) this.startup.markWarmInteractive(this.nowMs());
      }));
      return true;
    } catch (_) { return false; }
  }

  markFirstPaint(): void {
    if (!this.created || this.painted) return;
    this.painted = true;
    this.startup.markFirstPaint(this.nowMs());
  }

  markInteractive(): void {
    if (!this.created) return;
    this.ready = true;
    if (this.painted && !this.resumed) this.startup.markInteractive(this.nowMs());
  }

  onForeground(stage?: window.WindowStage): void {
    if (!this.created || this.foreground) return;
    this.foreground = true;
    const epoch = this.epoch;
    // Only a fresh ArkUI render can finish a resume. If registration fails,
    // abandon this measurement rather than accepting a later display tick.
    if (this.resumed && stage) {
      this.startup.markForeground(this.nowMs());
      let installed = false;
      try { installed = this.afterRender(stage.getMainWindowSync().getUIContext(), this.ready); } catch (_) {}
      if (!installed) this.startup.markBackground();
    }
    try {
      this.stopFrames = this.backend.startFrames?.((timestampNs: number, targetTimestampNs?: number): void => {
        if (epoch !== this.epoch) return;
        this.frames.onFrame(timestampNs, targetTimestampNs);
      });
    } catch (_) {}
    this.sampleMemoryNow().catch((): void => {});
    this.timer = setInterval((): void => {
      if (epoch === this.epoch) this.sampleMemoryNow().catch((): void => {});
    }, 30000);
  }

  onBackground(): void {
    this.preTrim = undefined;
    if (!this.foreground) return;
    this.foreground = false;
    this.resumed = true;
    this.epoch++;
    this.frames.onBackground();
    this.startup.markBackground();
    this.memory.resetTrend();
    try { this.stopFrames?.(); } catch (_) {}
    this.stopFrames = undefined;
    if (this.timer !== undefined) clearInterval(this.timer);
    this.timer = undefined;
  }

  // Called before client cache trimming. Direct optimizer callers are covered
  // by the before-report observer without dispatching a second trim.
  onMemoryLevel(_level: number): void {
    if (this.created) this.preTrim = this.captureMemory(this.nowMs());
  }

  private freshPreTrim(atMs: number | undefined): MemorySample | undefined {
    if (!this.preTrim || atMs === undefined) return undefined;
    const age = atMs - this.preTrim.atMs;
    return age >= 0 && age < PRE_TRIM_TTL_MS ? this.preTrim : undefined;
  }

  private captureMemory(atMs: number | undefined): MemorySample | undefined {
    if (atMs === undefined) return undefined;
    // A synchronous trim reading also supersedes pending worker results.
    return this.commitMemory(++this.memorySampleSeq, this.backend.readMemory(atMs));
  }

  private commitMemory(seq: number, sample: MemorySample): MemorySample {
    this.committedMemorySampleSeq = seq;
    this.memory.recordSample(sample);
    return sample;
  }

  async sampleMemoryNow(): Promise<MemorySample | undefined> {
    if (!this.created) return undefined;
    const epoch = this.epoch;
    const atMs = this.nowMs();
    if (atMs === undefined) return undefined;
    const seq = ++this.memorySampleSeq;
    const sample = this.backend.readMemory(atMs);
    let pssKb: number | undefined;
    try { pssKb = await this.backend.readPssKb?.(); } catch (_) {}
    if (!this.created || epoch !== this.epoch || seq < this.committedMemorySampleSeq) return undefined;
    if (pssKb !== undefined) sample.pssKb = pssKb;
    return this.commitMemory(seq, sample);
  }

  snapshot(): PerfDiagnosticsSnapshot {
    const startup = this.startup.snapshot();
    const frames = this.frames.snapshot();
    const memory = this.memory.snapshot();
    const degraded = startup.cold?.withinBudget === false || startup.warm?.withinBudget === false ||
      frames.jankFrames > 0 || memory.slopeWarning || this.appFreezes + this.mainThreadJanks + this.resourceOverlimits > 0;
    return {
      startup, cadenceSource: 'display_callback', frames, memory, status: degraded ? 'degraded' : 'ok',
      appFreezes: this.appFreezes, mainThreadJanks: this.mainThreadJanks, resourceOverlimits: this.resourceOverlimits
    };
  }

  exportDiagnosticsJson(): string { return JSON.stringify(this.snapshot()); }

  get activeHandleCount(): number {
    return Number(this.timer !== undefined) + Number(!!this.stopFrames) +
      Number(!!this.stopEvents) + Number(!!this.stopReports);
  }

  dispose(): void {
    if (!this.created) return;
    this.created = false;
    this.lifetime++;
    this.onBackground();
    this.epoch++;
    try { this.stopEvents?.(); } catch (_) {}
    try { this.stopReports?.(); } catch (_) {}
    this.stopEvents = undefined;
    this.stopReports = undefined;
    this.preTrim = undefined;
    this.resumed = false;
    this.markContentLoading();
    this.startup = new StartupTtiTracker();
    this.frames = new FrameJankTracker();
    this.memory = new MemoryWatermarkTracker();
    this.appFreezes = 0;
    this.mainThreadJanks = 0;
    this.resourceOverlimits = 0;
  }
}

export const harmonyPerfMonitor = new HarmonyPerfMonitor();
