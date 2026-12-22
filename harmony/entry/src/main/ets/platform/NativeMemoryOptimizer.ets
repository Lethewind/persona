import { AbilityConstant, appMemoryOptimizer } from '@kit.AbilityKit';

export const NATIVE_EVICTABLE_LIBRARIES: readonly string[] = [
  'libpersona_core_ohos.so',
  'libpersona_ssh.so',
  'libpersona_ssh_core.so'
];

export const NATIVE_EVICTABLE_MODULES: readonly string[] = ['entry'];

const MEMORY_OPTIMIZER_SYSCAP: string = 'SystemCapability.Ability.AbilityRuntime.Core';

export interface MemoryOptimizerBackend {
  canUseCapability?: (syscap: string) => boolean;
  evictFilePages?: (fileNames: string[]) => Promise<void>;
  evictModuleFilePages?: (moduleNames: string[]) => Promise<void>;
}

export interface MemoryTrimReport {
  readonly level: number;
  readonly trimListenersInvoked: number;
  readonly evictedFiles: readonly string[];
  readonly evictedModules: readonly string[];
  readonly capabilitySupported: boolean;
}

export type MemoryTrimListener = (level: number) => void;
type ReportListener = (report: MemoryTrimReport) => void;

/** Per `@ohos.app.ability.appMemoryOptimizer.d.ts` (error 16000163), only `.so`, `.hap`, and `.hsp` names are legal. */
export function isValidEvictableFileName(fileName: string): boolean {
  const trimmed = (fileName || '').trim();
  if (!trimmed || trimmed.includes('/') || trimmed.includes('\\')) return false;
  return trimmed.endsWith('.so') || trimmed.endsWith('.hap') || trimmed.endsWith('.hsp');
}

export function filterValidEvictableFiles(fileNames: readonly string[]): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < fileNames.length; i++) {
    const candidate = (fileNames[i] || '').trim();
    if (isValidEvictableFileName(candidate) && !seen.has(candidate)) {
      seen.add(candidate);
      out.push(candidate);
    }
  }
  return out;
}

function defaultCanUseCapability(syscap: string): boolean {
  try {
    if (typeof canIUse === 'function') {
      return canIUse(syscap);
    }
  } catch (_) {}
  return true;
}

function buildDefaultBackend(): MemoryOptimizerBackend {
  const backend: MemoryOptimizerBackend = {
    canUseCapability: defaultCanUseCapability
  };
  try {
    if (typeof appMemoryOptimizer?.evictFilePages === 'function') {
      backend.evictFilePages = (fileNames: string[]): Promise<void> => appMemoryOptimizer.evictFilePages(fileNames);
    }
    if (typeof appMemoryOptimizer?.evictModuleFilePages === 'function') {
      backend.evictModuleFilePages = (moduleNames: string[]): Promise<void> => appMemoryOptimizer.evictModuleFilePages(moduleNames);
    }
  } catch (_) {}
  return backend;
}

/**
 * Guarded API 26 `appMemoryOptimizer` wrapper for `UIAbility.onMemoryLevel`.
 * - Moderate (`MEMORY_LEVEL_MODERATE = 0`): runs disposable JS cache trim listeners.
 * - Low (`MEMORY_LEVEL_LOW = 1`): trims caches + requests `evictFilePages` for native `.so` libraries.
 * - Critical (`MEMORY_LEVEL_CRITICAL = 2`): trims caches + `evictFilePages` + guarded `evictModuleFilePages`
 *   backed by `resources/rawfile/memory_optimizer.json`.
 */
export class NativeMemoryOptimizer {
  private readonly backend: MemoryOptimizerBackend;
  private readonly listeners: Set<MemoryTrimListener> = new Set<MemoryTrimListener>();
  private readonly observers = new Map<ReportListener, MemoryTrimListener>();
  private readonly evictableFiles: readonly string[];
  private readonly evictableModules: readonly string[];
  private trimCountValue: number = 0;
  private disposed: boolean = false;

  constructor(
    backend?: MemoryOptimizerBackend,
    files: readonly string[] = NATIVE_EVICTABLE_LIBRARIES,
    modules: readonly string[] = NATIVE_EVICTABLE_MODULES
  ) {
    this.backend = backend ?? buildDefaultBackend();
    this.evictableFiles = filterValidEvictableFiles(files);
    this.evictableModules = modules.filter((name: string): boolean => !!(name && name.trim()));
  }

  get listenerCount(): number {
    return this.listeners.size;
  }

  get trimCount(): number {
    return this.trimCountValue;
  }

  addTrimListener(listener: MemoryTrimListener): () => void {
    if (this.disposed) return (): void => {};
    this.listeners.add(listener);
    return (): void => {
      this.listeners.delete(listener);
    };
  }

  get reportListenerCount(): number { return this.observers.size; }

  // Observers do not count as cache trimmers. Reports describe submitted eviction
  // requests, not asynchronous OS completion.
  subscribeReport(listener: ReportListener, before: MemoryTrimListener = (): void => {}): () => void {
    if (this.disposed) return (): void => {};
    this.observers.set(listener, before);
    return (): void => { this.observers.delete(listener); };
  }

  isCapabilitySupported(): boolean {
    try {
      const check = this.backend.canUseCapability ?? defaultCanUseCapability;
      return check(MEMORY_OPTIMIZER_SYSCAP);
    } catch (_) {
      return false;
    }
  }

  handleMemoryLevel(
    level: number,
    evictFilesOverride?: (files: string[]) => Promise<void>,
    evictModulesOverride?: (modules: string[]) => Promise<void>
  ): MemoryTrimReport {
    if (this.disposed) {
      return {
        level,
        trimListenersInvoked: 0,
        evictedFiles: [],
        evictedModules: [],
        capabilitySupported: false
      };
    }

    this.trimCountValue++;
    this.observers.forEach((before: MemoryTrimListener): void => {
      try { before(level); } catch (_) {}
    });
    let invoked = 0;
    this.listeners.forEach((listener: MemoryTrimListener): void => {
      try {
        listener(level);
        invoked++;
      } catch (_) {}
    });

    const supported = this.isCapabilitySupported();
    const evictedFiles: string[] = [];
    const evictedModules: string[] = [];
    const lowThreshold = AbilityConstant.MemoryLevel?.MEMORY_LEVEL_LOW ?? 1;
    const criticalThreshold = AbilityConstant.MemoryLevel?.MEMORY_LEVEL_CRITICAL ?? 2;

    if (supported && level >= lowThreshold && this.evictableFiles.length > 0) {
      const evictFiles = evictFilesOverride ?? this.backend.evictFilePages;
      if (typeof evictFiles === 'function') {
        const targets = Array.from(this.evictableFiles);
        try {
          const pending = evictFiles(targets);
          if (pending && typeof pending.catch === 'function') {
            pending.catch((): void => {});
          }
          for (let i = 0; i < targets.length; i++) evictedFiles.push(targets[i]);
        } catch (_) {}
      }
    }

    if (supported && level >= criticalThreshold && this.evictableModules.length > 0) {
      const evictModules = evictModulesOverride ?? this.backend.evictModuleFilePages;
      if (typeof evictModules === 'function') {
        const moduleTargets = Array.from(this.evictableModules);
        try {
          const pending = evictModules(moduleTargets);
          if (pending && typeof pending.catch === 'function') {
            pending.catch((): void => {});
          }
          for (let i = 0; i < moduleTargets.length; i++) evictedModules.push(moduleTargets[i]);
        } catch (_) {}
      }
    }

    const report: MemoryTrimReport = {
      level,
      trimListenersInvoked: invoked,
      evictedFiles,
      evictedModules,
      capabilitySupported: supported
    };
    this.observers.forEach((_before: MemoryTrimListener, listener: ReportListener): void => {
      try { listener(report); } catch (_) {}
    });
    return report;
  }

  /** Clears all listeners and marks this instance disposed so no callbacks or closures are retained. */
  dispose(): void {
    this.disposed = true;
    this.listeners.clear();
    this.observers.clear();
  }
}

export const nativeMemoryOptimizer: NativeMemoryOptimizer = new NativeMemoryOptimizer();
