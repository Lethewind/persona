import { common } from '@kit.AbilityKit';
import { fileIo } from '@kit.CoreFileKit';
import { util } from '@kit.ArkTS';
import { image } from '@kit.ImageKit';
import {
  MarkdownRenderMemoryCache,
  renderCacheKey
} from '../core/MarkdownRenderCache';
import type {
  MarkdownRenderEntry,
  MarkdownRenderJobSpec,
  MarkdownRenderKind
} from '../core/MarkdownRenderCache';
import {
  DEFAULT_RENDER_CACHE_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_BYTES,
  DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES,
  planMemoryTrim
} from '../core/RuntimeMemoryBudget';
import type { MemoryPressureTier } from '../core/RuntimeMemoryBudget';
import { nativeMemoryOptimizer } from './NativeMemoryOptimizer';
import { nativeEnvironment } from './NativeEnvironment';

export interface MarkdownRenderTrimReport {
  readonly tier: MemoryPressureTier;
  readonly evictedCacheKeys: number;
  readonly evictedRawBuffers: number;
  readonly remainingCacheBytes: number;
  readonly remainingRawBytes: number;
  readonly clearedFailures: number;
}

export interface MarkdownRenderOutput {
  readonly key: string;
  readonly kind: MarkdownRenderKind;
  readonly widthVp: number;
  readonly heightVp: number;
  readonly pngBytes?: ArrayBuffer;
  readonly svgMarkup?: string;
}

export type MarkdownRenderExecutor = (spec: MarkdownRenderJobSpec) => Promise<MarkdownRenderOutput>;

interface QueueWaiter {
  readonly waiterId: string;
  readonly resolve: (entry: MarkdownRenderEntry) => void;
  readonly reject: (err: Error) => void;
}

export interface MarkdownRenderRequestHandle {
  cancel(): void;
  readonly cancelled: boolean;
  onBind(fn: () => void): void;
}

class CancelHandleImpl implements MarkdownRenderRequestHandle {
  private flag: boolean = false;
  private bound: (() => void) | undefined = undefined;

  get cancelled(): boolean { return this.flag; }

  cancel(): void {
    if (this.flag) return;
    this.flag = true;
    this.bound?.();
  }

  onBind(fn: () => void): void {
    if (this.flag) fn();
    else this.bound = fn;
  }
}

export function createMarkdownRenderCancelHandle(): MarkdownRenderRequestHandle {
  return new CancelHandleImpl();
}

interface DiskRenderMeta {
  widthVp: number;
  heightVp: number;
}

const META_SUFFIX = '.json';
const PNG_SUFFIX = '.png';

function decodeBase64Bytes(base64: string): ArrayBuffer | undefined {
  if (!base64) return undefined;
  try {
    const raw = new util.Base64Helper().decodeSync(base64);
    const copy = new Uint8Array(raw.byteLength);
    copy.set(raw);
    return copy.buffer;
  } catch (_) {
    return undefined;
  }
}

function encodeBase64Bytes(buffer: ArrayBuffer): string {
  try {
    return new util.Base64Helper().encodeToStringSync(new Uint8Array(buffer));
  } catch (_) {
    return '';
  }
}

function encodedBase64CharsForBytes(byteLength: number): number {
  if (!Number.isFinite(byteLength) || byteLength <= 0) return 0;
  return 4 * Math.ceil(byteLength / 3);
}

function computeRenderByteCostForLengths(
  widthVp: number,
  heightVp: number,
  pngBase64Chars: number,
  svgMarkupChars: number
): number {
  if (!Number.isFinite(widthVp) || !Number.isFinite(heightVp) || widthVp <= 0 || heightVp <= 0) {
    return Number.NaN;
  }
  const decoded = widthVp * heightVp * 16;
  if (!Number.isFinite(decoded)) return Number.NaN;
  const encodedChars =
    (Number.isFinite(pngBase64Chars) && pngBase64Chars > 0 ? pngBase64Chars : 0) +
    (Number.isFinite(svgMarkupChars) && svgMarkupChars > 0 ? svgMarkupChars : 0);
  const total = Math.max(1024, Math.ceil(decoded)) + encodedChars * 2;
  return Number.isFinite(total) ? total : Number.NaN;
}

function computeRenderByteCost(
  widthVp: number,
  heightVp: number,
  pngBase64?: string,
  svgMarkup?: string
): number {
  return computeRenderByteCostForLengths(
    widthVp,
    heightVp,
    pngBase64 ? pngBase64.length : 0,
    svgMarkup ? svgMarkup.length : 0
  );
}

/**
 * Coordinates Web-rendered math/diagram requests with in-memory and disk caches.
 * `trimMemory()` performs a one-shot snapshot trim; subsequent admissions enforce the default 48 MiB / 16 MiB caps.
 */
export class MarkdownRenderQueue {
  private readonly cache = new MarkdownRenderMemoryCache(DEFAULT_RENDER_CACHE_MAX_BYTES, 256);
  private readonly waitersByKey = new Map<string, QueueWaiter[]>();
  private readonly rawBytes = new Map<string, ArrayBuffer>();
  private rawBytesTotal: number = 0;
  private readonly rawBytesMaxEntries: number = DEFAULT_RENDER_RAW_BYTES_MAX_ENTRIES;
  private readonly rawBytesMaxBytes: number = DEFAULT_RENDER_RAW_BYTES_MAX_BYTES;
  private readonly hostReadyWaiters: Array<() => void> = [];
  private executor: MarkdownRenderExecutor | undefined = undefined;
  private hostAvailable: boolean = false;
  private cacheRootDir: string = '';
  private drawing: boolean = false;
  private nextWaiterSeq: number = 0;

  setCacheDir(dir: string): void {
    const trimmed = (dir || '').trim();
    if (!trimmed) return;
    this.cacheRootDir = trimmed.endsWith('/') ? trimmed + 'markdown-render' : trimmed + '/markdown-render';
  }

  ensureHostDir(context: common.Context | undefined): void {
    if (!context || this.cacheRootDir) return;
    try {
      const dir = (context as common.UIAbilityContext).cacheDir;
      if (dir) this.setCacheDir(dir);
    } catch (_) {}
  }

  registerExecutor(executor: MarkdownRenderExecutor): void {
    this.executor = executor;
    this.hostAvailable = true;
    while (this.hostReadyWaiters.length > 0) {
      const wake = this.hostReadyWaiters.shift();
      wake?.();
    }
    void this.pump();
  }

  unregisterExecutor(executor: MarkdownRenderExecutor): void {
    if (this.executor !== executor) return;
    this.executor = undefined;
    this.hostAvailable = false;
  }

  isHostAvailable(): boolean {
    return this.hostAvailable && this.executor !== undefined;
  }

  cached(kind: MarkdownRenderKind, source: string, dark: boolean, points: number): MarkdownRenderEntry | undefined {
    const key = renderCacheKey(kind, source, dark, points);
    return this.cache.getCached(key);
  }

  bytesForEntry(entry: MarkdownRenderEntry): ArrayBuffer | undefined {
    const current = this.cache.peekCached(entry.key);
    if (current === entry) {
      const hit = this.rawBytes.get(entry.key);
      if (hit) {
        this.rawBytes.delete(entry.key);
        this.rawBytes.set(entry.key, hit);
        return hit;
      }
    }
    if (entry.pngBase64) {
      const decoded = decodeBase64Bytes(entry.pngBase64);
      if (decoded) {
        if (current === entry) {
          this.rememberRawBytes(entry.key, decoded);
        }
        return decoded;
      }
    }
    return undefined;
  }

  rawByteSize(): number {
    return this.rawBytesTotal;
  }

  cacheByteSize(): number {
    return this.cache.byteSize();
  }

  private removeRawBytes(key: string): boolean {
    const prev = this.rawBytes.get(key);
    if (!prev) return false;
    this.rawBytes.delete(key);
    this.rawBytesTotal = Math.max(0, this.rawBytesTotal - prev.byteLength);
    if (this.rawBytes.size === 0) this.rawBytesTotal = 0;
    return true;
  }

  private evictRawBytesForKeys(keys: readonly string[]): number {
    let removed = 0;
    for (let i = 0; i < keys.length; i++) {
      if (this.removeRawBytes(keys[i])) removed++;
    }
    return removed;
  }

  private rememberRawBytes(key: string, bytes: ArrayBuffer): void {
    this.removeRawBytes(key);
    if (bytes.byteLength <= 0 || bytes.byteLength > this.rawBytesMaxBytes || this.rawBytesMaxEntries <= 0) {
      return;
    }
    while (
      this.rawBytes.size > 0 &&
      (this.rawBytes.size >= this.rawBytesMaxEntries || this.rawBytesTotal + bytes.byteLength > this.rawBytesMaxBytes)
    ) {
      const oldest = this.rawBytes.keys().next();
      if (oldest.done) break;
      this.removeRawBytes(oldest.value as string);
    }
    this.rawBytes.set(key, bytes);
    this.rawBytesTotal += bytes.byteLength;
  }

  trimMemory(level: number, activePaneCount: number = 1): MarkdownRenderTrimReport {
    const plan = planMemoryTrim(level, activePaneCount, true);
    const evictedKeys = this.cache.trimToBytes(plan.renderCacheTargetBytes);
    let evictedRawBuffers = this.evictRawBytesForKeys(evictedKeys);
    if (plan.renderRawBytesMaxEntries <= 0 || plan.renderRawBytesMaxBytes <= 0) {
      evictedRawBuffers += this.rawBytes.size;
      this.rawBytes.clear();
      this.rawBytesTotal = 0;
    } else {
      while (
        this.rawBytes.size > 0 &&
        (this.rawBytes.size > plan.renderRawBytesMaxEntries || this.rawBytesTotal > plan.renderRawBytesMaxBytes)
      ) {
        const oldest = this.rawBytes.keys().next();
        if (oldest.done) break;
        if (this.removeRawBytes(oldest.value as string)) evictedRawBuffers++;
      }
      if (this.rawBytes.size === 0) this.rawBytesTotal = 0;
    }
    const clearedFailures = plan.clearRenderFailures ? this.cache.clearFailures() : 0;
    return {
      tier: plan.tier,
      evictedCacheKeys: evictedKeys.length,
      evictedRawBuffers,
      remainingCacheBytes: this.cache.byteSize(),
      remainingRawBytes: this.rawBytesTotal,
      clearedFailures
    };
  }

  private readDiskCache(key: string, kind: MarkdownRenderKind): MarkdownRenderEntry | undefined {
    if (!this.cacheRootDir) return undefined;
    try {
      const pngPath = this.cacheRootDir + '/' + key + PNG_SUFFIX;
      const metaPath = this.cacheRootDir + '/' + key + META_SUFFIX;
      if (!fileIo.accessSync(pngPath) || !fileIo.accessSync(metaPath)) return undefined;
      const metaText = fileIo.readTextSync(metaPath);
      const meta = JSON.parse(metaText) as Record<string, Object>;
      const widthVp = typeof meta['widthVp'] === 'number' ? meta['widthVp'] as number : 0;
      const heightVp = typeof meta['heightVp'] === 'number' ? meta['heightVp'] as number : 0;
      if (!(widthVp > 0 && heightVp > 0)) return undefined;
      const stat = fileIo.statSync(pngPath);
      if (!(stat.size > 0 && stat.size <= 16 * 1024 * 1024)) return undefined;
      const projectedCost = computeRenderByteCostForLengths(
        widthVp,
        heightVp,
        encodedBase64CharsForBytes(stat.size),
        0
      );
      if (!Number.isFinite(projectedCost) || projectedCost > DEFAULT_RENDER_CACHE_MAX_BYTES) {
        return undefined;
      }
      const file = fileIo.openSync(pngPath, fileIo.OpenMode.READ_ONLY);
      try {
        const buffer = new ArrayBuffer(stat.size);
        const read = fileIo.readSync(file.fd, buffer);
        if (read !== stat.size) return undefined;
        const base64 = encodeBase64Bytes(buffer);
        if (!base64) return undefined;
        const entry: MarkdownRenderEntry = {
          key,
          kind,
          widthVp,
          heightVp,
          pngBase64: base64,
          diskPath: pngPath,
          byteCost: computeRenderByteCost(widthVp, heightVp, base64)
        };
        const stored = this.cache.storeSuccessChecked(entry);
        this.evictRawBytesForKeys(stored.evictedKeys);
        if (!stored.admitted) {
          this.removeRawBytes(key);
          return undefined;
        }
        this.rememberRawBytes(key, buffer);
        return entry;
      } finally {
        fileIo.closeSync(file);
      }
    } catch (_) {
      return undefined;
    }
  }

  private writeDiskCache(key: string, widthVp: number, heightVp: number, pngBytes: ArrayBuffer): void {
    if (!this.cacheRootDir || !pngBytes.byteLength) return;
    try {
      if (!fileIo.accessSync(this.cacheRootDir)) {
        fileIo.mkdirSync(this.cacheRootDir, true);
      }
      const pngPath = this.cacheRootDir + '/' + key + PNG_SUFFIX;
      const metaPath = this.cacheRootDir + '/' + key + META_SUFFIX;
      const pngFile = fileIo.openSync(pngPath, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
      try {
        fileIo.writeSync(pngFile.fd, pngBytes);
      } finally {
        fileIo.closeSync(pngFile);
      }
      const metaFile = fileIo.openSync(metaPath, fileIo.OpenMode.CREATE | fileIo.OpenMode.WRITE_ONLY | fileIo.OpenMode.TRUNC);
      try {
        const metaObj: DiskRenderMeta = { widthVp: widthVp, heightVp: heightVp };
        fileIo.writeSync(metaFile.fd, JSON.stringify(metaObj));
      } finally {
        fileIo.closeSync(metaFile);
      }
    } catch (_) {}
  }

  private waitForHost(timeoutMs: number = 1500, handle?: MarkdownRenderRequestHandle): Promise<boolean> {
    if (this.isHostAvailable()) return Promise.resolve(true);
    if (handle?.cancelled) return Promise.resolve(false);
    return new Promise<boolean>((resolve: (ready: boolean) => void) => {
      let settled = false;
      const wake = (): void => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        const idx = this.hostReadyWaiters.indexOf(wake);
        if (idx >= 0) this.hostReadyWaiters.splice(idx, 1);
        resolve(this.isHostAvailable() && !handle?.cancelled);
      };
      const timer = setTimeout(wake, timeoutMs);
      this.hostReadyWaiters.push(wake);
      handle?.onBind(wake);
    });
  }

  async render(
    kind: MarkdownRenderKind,
    source: string,
    dark: boolean,
    points: number,
    context?: common.Context,
    handle?: MarkdownRenderRequestHandle
  ): Promise<MarkdownRenderEntry> {
    if (handle?.cancelled) throw new Error('render_cancelled');
    this.ensureHostDir(context);
    const key = renderCacheKey(kind, source, dark, points);
    const cached = this.cache.getCached(key);
    if (cached) return cached;
    const failed = this.cache.getFailure(key);
    if (failed) throw new Error(failed);
    const disk = this.readDiskCache(key, kind);
    if (disk) return disk;

    const ready = await this.waitForHost(3500, handle);
    if (handle?.cancelled) throw new Error('render_cancelled');
    if (!ready || !this.executor) {
      throw new Error('renderer_unavailable');
    }

    const waiterId = 'w' + String(++this.nextWaiterSeq);
    const spec: MarkdownRenderJobSpec = { key, kind, source, dark, points };

    return new Promise<MarkdownRenderEntry>((resolve: (entry: MarkdownRenderEntry) => void, reject: (err: Error) => void) => {
      const entryWaiter: QueueWaiter = { waiterId, resolve, reject };
      const list = this.waitersByKey.get(key) ?? [];
      list.push(entryWaiter);
      this.waitersByKey.set(key, list);
      this.cache.enqueue(spec, waiterId);
      handle?.onBind(() => {
        this.cache.cancelWaiter(key, waiterId);
        const current = this.waitersByKey.get(key);
        if (current) {
          const next = current.filter((w: QueueWaiter) => w.waiterId !== waiterId);
          if (next.length > 0) this.waitersByKey.set(key, next);
          else this.waitersByKey.delete(key);
        }
        reject(new Error('render_cancelled'));
      });
      void this.pump();
    });
  }

  async decodePixelMap(entry: MarkdownRenderEntry): Promise<image.PixelMap | undefined> {
    const bytes = this.bytesForEntry(entry);
    if (!bytes || !bytes.byteLength) return undefined;
    const src = image.createImageSource(bytes);
    try {
      return await src.createPixelMap();
    } finally {
      try { await src.release(); } catch (_) {}
    }
  }

  private async pump(): Promise<void> {
    if (this.drawing || !this.executor) return;
    const next = this.cache.nextPending();
    if (!next) return;
    this.drawing = true;
    try {
      const out = await this.executor(next);
      if (!out || out.key !== next.key || out.kind !== next.kind) {
        throw new Error('render_result_mismatch');
      }
      const hasPng = !!out.pngBytes && out.pngBytes.byteLength > 0;
      const hasSvg = !!out.svgMarkup && out.svgMarkup.length > 0;
      if (!hasPng && !hasSvg) {
        throw new Error('render_encode_failed');
      }
      const base64 = hasPng ? encodeBase64Bytes(out.pngBytes!) : undefined;
      if (hasPng && !base64) {
        throw new Error('render_encode_failed');
      }
      const svgMarkup = hasSvg ? out.svgMarkup : undefined;
      const byteCost = computeRenderByteCost(out.widthVp, out.heightVp, base64, svgMarkup);
      const cacheable = Number.isFinite(byteCost) && byteCost <= DEFAULT_RENDER_CACHE_MAX_BYTES;
      const entry: MarkdownRenderEntry = {
        key: out.key,
        kind: out.kind,
        widthVp: out.widthVp,
        heightVp: out.heightVp,
        pngBase64: base64 || undefined,
        svgMarkup,
        diskPath: cacheable && this.cacheRootDir && hasPng ? this.cacheRootDir + '/' + out.key + PNG_SUFFIX : undefined,
        byteCost
      };
      const completed = this.cache.completeActiveEvicting(entry);
      this.evictRawBytesForKeys(completed.evictedKeys);
      if (completed.admitted && hasPng && out.pngBytes) {
        this.rememberRawBytes(out.key, out.pngBytes);
        this.writeDiskCache(out.key, out.widthVp, out.heightVp, out.pngBytes);
      } else {
        this.removeRawBytes(out.key);
      }
      const list = this.waitersByKey.get(out.key) ?? [];
      this.waitersByKey.delete(out.key);
      for (const waiter of list) {
        waiter.resolve(entry);
      }
    } catch (err) {
      const reason = err instanceof Error && err.message ? err.message : 'render_failed';
      const transient = reason === 'web_process_exited' || reason === 'host_disposed' ||
        reason === 'render_timeout' || reason === 'renderer_not_ready' ||
        reason === 'superseded' || reason === 'render_result_mismatch' ||
        reason === 'render_encode_failed' ||
        reason.startsWith('js_eval_failed') || reason.startsWith('snapshot_failed');
      if (transient) this.cache.abandonActive(next.key);
      else this.cache.failActive(next.key, reason);
      const list = this.waitersByKey.get(next.key) ?? [];
      this.waitersByKey.delete(next.key);
      for (const waiter of list) {
        waiter.reject(new Error(reason));
      }
    } finally {
      this.drawing = false;
      if (this.cache.pendingCount() > 0 && this.hostAvailable) {
        void this.pump();
      }
    }
  }
}

export const markdownRenderQueue: MarkdownRenderQueue = new MarkdownRenderQueue();

nativeMemoryOptimizer.addTrimListener((level: number): void => {
  markdownRenderQueue.trimMemory(level, nativeEnvironment.activePaneCount);
});
