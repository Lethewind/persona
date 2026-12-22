import type { ActiveHubRecording } from '../core/SupervisionFleet';
import {
  extractRecordingIdFromRelatedKey,
  isRecordingStopUnsupported,
  parseActiveRecordingsNow,
  parseRecordingStopState
} from '../core/SupervisionFleet';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { Wire } from './Wire';

const ACTIVE_RECORDINGS_POLL_MS = 30000;
const STOPPING_RECHECK_MS = 3000;

@ObservedV2
export class ActiveRecordingsStore {
  @Trace recordings: ActiveHubRecording[] = [];
  @Trace stoppingIds: string[] = [];
  @Trace lastError: string = '';
  @Trace lastFailureStatus: number = 0;
  @Trace lastFailureCode: string = '';

  private boundModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundHub: string = '';
  private boundGeneration: number = -1;
  private boundDemo: boolean = false;
  private boundConnected: boolean = false;
  private scopeEpoch: number = 0;
  private readSeq: number = 0;
  private inFlight: boolean = false;
  private inFlightTask: Promise<void> | undefined = undefined;
  private pendingReload: boolean = false;
  private pollTimer: number = -1;
  private recheckTimer: number = -1;
  private stopObservingEvents: (() => void) | undefined = undefined;

  configure(model: ClientModel): void {
    const scope = model.scope();
    const hub = model.profile.id;
    const generation = model.connectionGeneration();
    const demo = model.demo;
    const connected = model.connected;

    if (!hub) {
      this.reset(model);
      return;
    }

    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      hub !== this.boundHub ||
      generation !== this.boundGeneration ||
      demo !== this.boundDemo;

    if (identityChanged) {
      this.detachObserver();
      this.clearTimers();
      this.scopeEpoch++;
      this.readSeq++;
      this.boundModel = model;
      this.boundScope = scope;
      this.boundHub = hub;
      this.boundGeneration = generation;
      this.boundDemo = demo;
      this.boundConnected = connected;
      this.inFlight = false;
      this.inFlightTask = undefined;
      this.pendingReload = false;
      this.recordings = [];
      this.stoppingIds = [];
      this.lastError = '';
      this.lastFailureStatus = 0;
      this.lastFailureCode = '';
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleEvent(model, payload, type);
      });
      if (connected || demo) {
        void this.refresh(model);
      }
      this.syncPollTimer();
      return;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      if (connected || demo) {
        void this.refresh(model);
      }
      this.syncPollTimer();
    }
  }

  dispose(): void {
    this.reset(undefined);
  }

  otherThan(localRecordingId: string): ActiveHubRecording[] {
    const clean = localRecordingId.trim().toLowerCase();
    if (!clean) return this.recordings;
    return this.recordings.filter((item: ActiveHubRecording) => item.id !== clean);
  }

  isStopping(id: string): boolean {
    return this.stoppingIds.includes(id.trim().toLowerCase());
  }

  private identityChanged(model: ClientModel): boolean {
    return (
      model !== this.boundModel ||
      model.scope() !== this.boundScope ||
      model.profile.id !== this.boundHub ||
      model.connectionGeneration() !== this.boundGeneration ||
      model.demo !== this.boundDemo
    );
  }

  private configureIfNeeded(model: ClientModel): void {
    if (this.identityChanged(model)) {
      this.configure(model);
    }
  }

  async refresh(model: ClientModel = this.boundModel!): Promise<void> {
    if (!model || !model.profile.id || (!model.connected && !model.demo)) return;
    if (this.identityChanged(model)) {
      this.configure(model);
      if (this.inFlightTask) {
        await this.inFlightTask;
      }
      return;
    }
    if (this.inFlightTask) {
      this.pendingReload = true;
      await this.inFlightTask;
      return;
    }
    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    this.inFlight = true;
    const task = (async (): Promise<void> => {
      try {
        while (epoch === this.scopeEpoch && model.owns(generation, scope)) {
          this.pendingReload = false;
          const seq = ++this.readSeq;
          try {
            const res = await model.repo().call(
              '/api/v1/recordings?now=1',
              'GET',
              {},
              '',
              () => model.owns(generation, scope) && epoch === this.scopeEpoch
            );
            if (epoch === this.scopeEpoch && seq === this.readSeq && model.owns(generation, scope)) {
              const next = parseActiveRecordingsNow(res);
              this.recordings = next;
              const activeSet = new Set<string>(next.map((item: ActiveHubRecording) => item.id));
              this.stoppingIds = this.stoppingIds.filter((id: string) => activeSet.has(id));
            }
          } catch (_) {
            // Older hubs without ?now=1 return 404/405 or omit `now`; keep current list empty without failing UI.
          }
          if (!this.pendingReload || epoch !== this.scopeEpoch) break;
        }
      } finally {
        if (epoch === this.scopeEpoch) {
          this.inFlight = false;
          this.inFlightTask = undefined;
          this.pendingReload = false;
        }
      }
    })();
    this.inFlightTask = task;
    await task;
  }

  async stopRecording(
    model: ClientModel,
    recordingId: string,
    managerOverride: string = ''
  ): Promise<'stopping' | 'ended' | ''> {
    const id = recordingId.trim().toLowerCase();
    if (!id || !model || !model.profile.id || (!model.connected && !model.demo)) return '';
    this.configureIfNeeded(model);
    if (this.isStopping(id)) return 'stopping';

    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const cleanManager = (managerOverride || '').trim();
    const extraHeaders: Record<string, string> | undefined = cleanManager
      ? { 'X-Persona-Manager': cleanManager }
      : undefined;
    this.lastError = '';
    this.lastFailureStatus = 0;
    this.lastFailureCode = '';
    this.stoppingIds = this.stoppingIds.concat([id]);

    try {
      const path = '/api/v1/recordings/' + encodeURIComponent(id) + '/stop';
      const res = await model.repo().call(
        path,
        'POST',
        {},
        '',
        () => model.owns(generation, scope) && epoch === this.scopeEpoch,
        false,
        undefined,
        false,
        undefined,
        extraHeaders
      );
      if (epoch !== this.scopeEpoch || !model.owns(generation, scope)) return '';
      const state = parseRecordingStopState(res);
      if (state === 'ended') {
        this.readSeq++;
        this.recordings = this.recordings.filter((item: ActiveHubRecording) => item.id !== id);
        this.stoppingIds = this.stoppingIds.filter((item: string) => item !== id);
        void this.refresh(model);
      } else {
        this.scheduleRecheck(model, STOPPING_RECHECK_MS);
      }
      return state;
    } catch (err) {
      if (epoch === this.scopeEpoch) {
        this.stoppingIds = this.stoppingIds.filter((item: string) => item !== id);
        if (err instanceof HttpFailure) {
          this.lastFailureStatus = err.status;
          this.lastFailureCode = err.code;
          this.lastError = isRecordingStopUnsupported(err.status, err.code)
            ? 'supervision_meeting_stop_old_hub'
            : 'supervision_meeting_stop_failed';
        } else {
          this.lastFailureStatus = 0;
          this.lastFailureCode = '';
          this.lastError = 'supervision_meeting_stop_failed';
        }
        void this.refresh(model);
      }
      return '';
    }
  }

  private handleEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel) return;
    if (type === 'hello') {
      Promise.resolve().then(() => {
        if (model === this.boundModel && (model.connected || model.demo)) {
          void this.refresh(model);
        }
      });
      return;
    }
    if (['recording', 'recordings', 'recording_stopped', 'meeting_stop', 'kb'].includes(type)) {
      void this.refresh(model);
      return;
    }
    if (type === 'notify' || type === 'assistant_notifications') {
      const data = Wire.parse(payload);
      const relatedKey = Wire.text(data, 'related_key');
      if (extractRecordingIdFromRelatedKey(relatedKey) || type === 'assistant_notifications') {
        void this.refresh(model);
      }
    }
  }

  private scheduleRecheck(model: ClientModel, delayMs: number): void {
    if (this.recheckTimer !== -1) clearTimeout(this.recheckTimer);
    const epoch = this.scopeEpoch;
    this.recheckTimer = setTimeout(() => {
      this.recheckTimer = -1;
      if (epoch === this.scopeEpoch && model === this.boundModel && (model.connected || model.demo)) {
        void this.refresh(model);
      }
    }, delayMs);
  }

  private syncPollTimer(): void {
    if (this.pollTimer !== -1) {
      clearInterval(this.pollTimer);
      this.pollTimer = -1;
    }
    const model = this.boundModel;
    if (!model || !model.profile.id || (!model.connected && !model.demo)) return;
    const epoch = this.scopeEpoch;
    this.pollTimer = setInterval(() => {
      if (epoch === this.scopeEpoch && this.boundModel && (this.boundModel.connected || this.boundModel.demo)) {
        void this.refresh(this.boundModel);
      }
    }, ACTIVE_RECORDINGS_POLL_MS);
  }

  private clearTimers(): void {
    if (this.pollTimer !== -1) {
      clearInterval(this.pollTimer);
      this.pollTimer = -1;
    }
    if (this.recheckTimer !== -1) {
      clearTimeout(this.recheckTimer);
      this.recheckTimer = -1;
    }
  }

  private detachObserver(): void {
    if (this.stopObservingEvents) {
      this.stopObservingEvents();
      this.stopObservingEvents = undefined;
    }
  }

  private reset(model?: ClientModel): void {
    this.detachObserver();
    this.clearTimers();
    this.scopeEpoch++;
    this.readSeq++;
    this.boundModel = model;
    this.boundScope = model ? model.scope() : '';
    this.boundHub = '';
    this.boundGeneration = model ? model.connectionGeneration() : -1;
    this.boundDemo = model ? model.demo : false;
    this.boundConnected = model ? model.connected : false;
    this.inFlight = false;
    this.inFlightTask = undefined;
    this.pendingReload = false;
    this.recordings = [];
    this.stoppingIds = [];
    this.lastError = '';
    this.lastFailureStatus = 0;
    this.lastFailureCode = '';
  }
}

export const activeRecordingsStore: ActiveRecordingsStore = new ActiveRecordingsStore();
