import { backgroundTaskManager } from '@kit.BackgroundTasksKit';
import { avSession } from '@kit.AVSessionKit';
import { bundleManager, wantAgent } from '@kit.AbilityKit';
import type { common } from '@kit.AbilityKit';
import { resetContinuationReader } from '../core/ContinuationState';
import type { WantAgent } from '@ohos.wantAgent';

export type ContinuousTaskKind = 'audio_recording' | 'audio_playback' | 'voip' | 'data_transfer';

export interface ContinuousTaskLease {
  key: string;
  kind: ContinuousTaskKind;
  title: string;
  startedAtMs: number;
}

export interface SuspendDelayStats {
  requested: number;
  cancelled: number;
}

export type ContinuousTaskCancelListener = (reason: number, activeKinds: ContinuousTaskKind[]) => void;

function modeStringFor(kind: ContinuousTaskKind): string {
  if (kind === 'audio_recording') return 'audioRecording';
  if (kind === 'audio_playback') return 'audioPlayback';
  if (kind === 'voip') return 'voip';
  return 'dataTransfer';
}

function backgroundModeEnumFor(kind: ContinuousTaskKind): backgroundTaskManager.BackgroundMode {
  if (kind === 'audio_recording') return backgroundTaskManager.BackgroundMode.AUDIO_RECORDING;
  if (kind === 'audio_playback') return backgroundTaskManager.BackgroundMode.AUDIO_PLAYBACK;
  if (kind === 'voip') return backgroundTaskManager.BackgroundMode.VOIP;
  return backgroundTaskManager.BackgroundMode.DATA_TRANSFER;
}

/**
 * Coordinates HarmonyOS `@kit.BackgroundTasksKit` (`requestSuspendDelay`, `startBackgroundRunning`)
 * paired with `@kit.AVSessionKit` so:
 * 1. `EntryAbility.onBackground()` finishes draft persistence, transcript snapshot flush, and clean WS close
 *    inside a bounded TransientTask suspend delay (always cancelled in `finally`).
 * 2. Active audio recordings (`AUDIO_RECORDING`), playback (`AUDIO_PLAYBACK` + AVSession), voice calls
 *    (`VOIP` + AVSession), and uploads (`DATA_TRANSFER`) survive screen lock & backgrounding without
 *    triggering `SYSTEM_CANCEL_AUDIO_PLAYBACK_NOT_USE_AVSESSION`.
 * All continuous-task acquire/release/stop transitions are serialized through an internal FIFO queue
 * so rapid acquire+release bursts can never leak a 0-lease running continuous task or AVSession.
 */
@ObservedV2
export class NativeBackgroundContinuity {
  @Trace continuousRunning: boolean = false;
  @Trace activeSuspendDelayId: number = -1;
  @Trace avSessionActive: boolean = false;
  @Trace lastError: string = '';

  private context: common.UIAbilityContext | undefined;
  private leases: Map<string, ContinuousTaskLease> = new Map();
  private mediaSession: avSession.AVSession | undefined;
  private mediaSessionType: avSession.AVSessionType | undefined;
  private cancelListeners: Set<ContinuousTaskCancelListener> = new Set();
  private cancelHookRegistered: boolean = false;
  private cancelCb: ((info: backgroundTaskManager.ContinuousTaskCancelInfo) => void) | undefined;
  private suspendRequestedCount: number = 0;
  private suspendCancelledCount: number = 0;
  private cancelEpoch: number = 0;
  private opQueue: Promise<void> = Promise.resolve();

  initialize(context: common.UIAbilityContext): void {
    this.context = context;
    this.registerCancelListener();
  }

  onTaskCancelled(listener: ContinuousTaskCancelListener): () => void {
    this.cancelListeners.add(listener);
    return (): void => { this.cancelListeners.delete(listener); };
  }

  getSuspendStats(): SuspendDelayStats {
    return { requested: this.suspendRequestedCount, cancelled: this.suspendCancelledCount };
  }

  hasActiveMode(kind: ContinuousTaskKind): boolean {
    if (!this.continuousRunning) return false;
    for (const lease of this.leases.values()) {
      if (lease.kind === kind) return true;
    }
    return false;
  }

  activeModes(): ContinuousTaskKind[] {
    const seen = new Set<ContinuousTaskKind>();
    for (const lease of this.leases.values()) seen.add(lease.kind);
    return Array.from(seen);
  }

  private enqueueOp<T>(operation: () => Promise<T>): Promise<T> {
    const run = this.opQueue.then(operation, operation);
    this.opQueue = run.then((): void => undefined, (): void => undefined);
    return run;
  }

  /**
   * Executes `work` inside a HarmonyOS TransientTask (`requestSuspendDelay`) and guarantees
   * `cancelSuspendDelay` runs in `finally` even if `work` throws or the OS signals expiry.
   */
  async runWithSuspendDelay(reason: string, work: () => Promise<void>): Promise<void> {
    let requestId: number = -1;
    let cancelled: boolean = false;
    const cancelOnce = (): void => {
      if (cancelled || requestId < 0) return;
      cancelled = true;
      const targetId = requestId;
      requestId = -1;
      if (this.activeSuspendDelayId === targetId) this.activeSuspendDelayId = -1;
      try {
        backgroundTaskManager.cancelSuspendDelay(targetId);
        this.suspendCancelledCount++;
      } catch (_) {}
    };

    try {
      const info = backgroundTaskManager.requestSuspendDelay(reason || 'persona_background_flush', (): void => {
        cancelOnce();
      });
      if (info && typeof info.requestId === 'number' && info.requestId >= 0) {
        requestId = info.requestId;
        this.activeSuspendDelayId = requestId;
        this.suspendRequestedCount++;
      }
    } catch (_) {
      requestId = -1;
    }

    try {
      await work();
    } finally {
      cancelOnce();
    }
  }

  acquireContinuousTask(leaseKey: string, kind: ContinuousTaskKind, title: string = 'Persona'): Promise<boolean> {
    return this.enqueueOp<boolean>(async (): Promise<boolean> => {
      if (!leaseKey) return false;
      if (this.context && !this.cancelHookRegistered) {
        this.registerCancelListener();
      }
      const epoch = this.cancelEpoch;
      const previous = this.leases.get(leaseKey);
      this.leases.set(leaseKey, { key: leaseKey, kind: kind, title: title || 'Persona', startedAtMs: Date.now() });
      const ok = await this.syncContinuousTask(title || 'Persona');
      if (!ok) {
        if (this.cancelEpoch === epoch) {
          if (previous) this.leases.set(leaseKey, previous);
          else this.leases.delete(leaseKey);
        }
        if (!this.needsAudioSession()) {
          await this.destroyAVSession();
        }
      }
      return ok;
    });
  }

  releaseContinuousTask(leaseKey: string): Promise<void> {
    return this.enqueueOp<void>(async (): Promise<void> => {
      if (!this.leases.has(leaseKey)) return;
      this.leases.delete(leaseKey);
      if (this.leases.size === 0) {
        await this.stopContinuousTaskAndSession();
        return;
      }
      await this.syncContinuousTask('Persona');
    });
  }

  stopAll(): Promise<void> {
    // Retire the old window synchronously, before any queued native work.
    resetContinuationReader();
    return this.enqueueOp<void>(async (): Promise<void> => {
      this.leases.clear();
      await this.stopContinuousTaskAndSession();
      this.unregisterCancelListener();
    });
  }

  private needsAudioSession(): avSession.AVSessionType | undefined {
    let wantAudio = false;
    for (const lease of this.leases.values()) {
      if (lease.kind === 'voip') return 'voice_call';
      if (lease.kind === 'audio_playback') wantAudio = true;
    }
    return wantAudio ? 'audio' : undefined;
  }

  private async ensureAVSession(sessionType: avSession.AVSessionType, title: string): Promise<boolean> {
    const context = this.context;
    if (!context) return false;
    try {
      if (this.mediaSession && this.mediaSessionType !== sessionType) {
        await this.destroyAVSession();
      }
      if (!this.mediaSession) {
        const tag = sessionType === 'voice_call' ? 'persona_voice_call' : 'persona_audio_playback';
        this.mediaSession = await avSession.createAVSession(context, tag, sessionType);
        this.mediaSessionType = sessionType;
      }
      try {
        await this.mediaSession.setAVMetadata({
          assetId: 'persona-active-media',
          title: title || 'Persona',
          artist: 'Persona'
        });
      } catch (_) {}
      if (sessionType === 'audio') {
        try {
          await this.mediaSession.setAVPlaybackState({
            state: avSession.PlaybackState.PLAYBACK_STATE_PLAY
          });
        } catch (_) {}
      }
      await this.mediaSession.activate();
      this.avSessionActive = true;
      return true;
    } catch (_) {
      this.lastError = 'avsession_unavailable';
      await this.destroyAVSession();
      return false;
    }
  }

  private async destroyAVSession(): Promise<void> {
    const session = this.mediaSession;
    this.mediaSession = undefined;
    this.mediaSessionType = undefined;
    this.avSessionActive = false;
    if (!session) return;
    try { await session.deactivate(); } catch (_) {}
    try { await session.destroy(); } catch (_) {}
  }

  private async buildWantAgent(): Promise<WantAgent | undefined> {
    try {
      const info = bundleManager.getBundleInfoForSelfSync(bundleManager.BundleFlag.GET_BUNDLE_INFO_DEFAULT);
      return await wantAgent.getWantAgent({
        wants: [{ bundleName: info.name, abilityName: 'EntryAbility' }],
        actionType: wantAgent.OperationType.START_ABILITY,
        requestCode: 7101,
        actionFlags: [wantAgent.WantAgentFlags.UPDATE_PRESENT_FLAG]
      });
    } catch (_) {
      return undefined;
    }
  }

  private async abortCancelledSync(context: common.UIAbilityContext, stopRunning: boolean): Promise<boolean> {
    this.continuousRunning = false;
    if (stopRunning) {
      try {
        await backgroundTaskManager.stopBackgroundRunning(context);
      } catch (_) {}
    }
    if (!this.needsAudioSession()) {
      await this.destroyAVSession();
    }
    return false;
  }

  private async syncContinuousTask(title: string): Promise<boolean> {
    const context = this.context;
    if (!context) {
      this.lastError = 'background_task_unavailable';
      return false;
    }
    const epoch = this.cancelEpoch;
    const kinds = this.activeModes();
    if (kinds.length === 0) {
      await this.stopContinuousTaskAndSession();
      return true;
    }

    // Always pair AUDIO_PLAYBACK / VOIP with an active AVSession BEFORE requesting continuous running
    // so the system never cancels with SYSTEM_CANCEL_AUDIO_PLAYBACK_NOT_USE_AVSESSION.
    const requiredSession = this.needsAudioSession();
    if (requiredSession) {
      const sessionReady = await this.ensureAVSession(requiredSession, title);
      if (this.cancelEpoch !== epoch) {
        return await this.abortCancelledSync(context, false);
      }
      if (!sessionReady && kinds.includes('audio_playback')) {
        this.lastError = 'avsession_required';
        return false;
      }
    } else {
      await this.destroyAVSession();
      if (this.cancelEpoch !== epoch) {
        return await this.abortCancelledSync(context, false);
      }
    }

    const agent = await this.buildWantAgent();
    if (this.cancelEpoch !== epoch) {
      return await this.abortCancelledSync(context, false);
    }
    if (!agent) {
      this.lastError = 'want_agent_unavailable';
      if (!this.continuousRunning) await this.destroyAVSession();
      return false;
    }

    const modeNames: string[] = kinds.map((k: ContinuousTaskKind): string => modeStringFor(k));
    try {
      if (this.continuousRunning && typeof backgroundTaskManager.updateBackgroundRunning === 'function') {
        try {
          await backgroundTaskManager.updateBackgroundRunning(context, modeNames);
          if (this.cancelEpoch !== epoch) {
            return await this.abortCancelledSync(context, true);
          }
          this.lastError = '';
          return true;
        } catch (_) {
          if (this.cancelEpoch !== epoch) {
            return await this.abortCancelledSync(context, false);
          }
          // Fall through to startBackgroundRunning if task was already stopped by OS.
        }
      }
      if (modeNames.length > 1) {
        try {
          await backgroundTaskManager.startBackgroundRunning(context, modeNames, agent);
          if (this.cancelEpoch !== epoch) {
            return await this.abortCancelledSync(context, true);
          }
          this.continuousRunning = true;
          this.lastError = '';
          return true;
        } catch (_) {
          if (this.cancelEpoch !== epoch) {
            return await this.abortCancelledSync(context, false);
          }
          // Fall back to primary enum mode if multi-mode overload is unsupported.
        }
      }
      await backgroundTaskManager.startBackgroundRunning(context, backgroundModeEnumFor(kinds[0]), agent);
      if (this.cancelEpoch !== epoch) {
        return await this.abortCancelledSync(context, true);
      }
      this.continuousRunning = true;
      this.lastError = '';
      return true;
    } catch (_) {
      this.continuousRunning = false;
      this.lastError = 'background_task_denied';
      if (this.leases.size <= 1) await this.destroyAVSession();
      return false;
    }
  }

  private async stopContinuousTaskAndSession(): Promise<void> {
    const context = this.context;
    const wasRunning = this.continuousRunning;
    this.continuousRunning = false;
    if (wasRunning && context) {
      try {
        await backgroundTaskManager.stopBackgroundRunning(context);
      } catch (_) {}
    }
    await this.destroyAVSession();
  }

  private registerCancelListener(): void {
    if (this.cancelHookRegistered) return;
    try {
      const cb = (info: backgroundTaskManager.ContinuousTaskCancelInfo): void => {
        const active = this.activeModes();
        const epoch = ++this.cancelEpoch;
        this.continuousRunning = false;
        this.leases.clear();
        this.enqueueOp<void>(async (): Promise<void> => {
          if (this.cancelEpoch !== epoch || this.needsAudioSession()) return;
          await this.destroyAVSession();
        }).catch(() => {});
        const reason = typeof info?.reason === 'number' ? info.reason : -1;
        for (const listener of this.cancelListeners) {
          try { listener(reason, active); } catch (_) {}
        }
      };
      backgroundTaskManager.on('continuousTaskCancel', cb);
      this.cancelCb = cb;
      this.cancelHookRegistered = true;
    } catch (_) {
      this.cancelHookRegistered = false;
    }
  }

  private unregisterCancelListener(): void {
    if (!this.cancelHookRegistered) return;
    this.cancelHookRegistered = false;
    const cb = this.cancelCb;
    this.cancelCb = undefined;
    try {
      backgroundTaskManager.off('continuousTaskCancel', cb);
    } catch (_) {}
  }
}

export const nativeBackgroundContinuity: NativeBackgroundContinuity = new NativeBackgroundContinuity();
