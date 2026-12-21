import type {
  AssistantNotificationEntry,
  AssistantNotificationsFilter,
  HeldPushRecord,
  InteractionHistoryRecord,
  NotificationAck,
  NotificationRecord,
  UnifiedHistoryItem
} from '../core/AssistantNotifications';
import {
  assistantNotificationAckPath,
  assistantNotificationConcernsManager,
  assistantNotificationsPath,
  assistantRunsPath,
  buildNotificationAckPayload,
  buildUnifiedHistoryItems,
  filterNotifications,
  interactionsHistoryPath,
  mergeNotificationsAndIntercepts,
  parseAssistantNotificationsResponse,
  parseInteractionHistoryResponse,
  parseNotificationAckResponse,
  runsToFallbackNotifications
} from '../core/AssistantNotifications';
import { clientLocale } from '../core/ClientLocale';
import {
  parseLnModeResponse,
  parsePushInterceptsResponse,
  pushInterceptsPath,
  pushLnModePath
} from '../core/PushIntercepts';
import { tr, trError } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel } from './ClientModel';
import { toastCenter } from './ToastCenter';
import { ResourceRow, Wire } from './Wire';

export type AssistantNotificationsLoadState = 'idle' | 'loading' | 'ready' | 'unsupported' | 'failed';

const LOW_DISTRACTION_POLL_INTERVAL_MS = 30000;

@ObservedV2
export class AssistantNotificationsStore {
  @Trace state: AssistantNotificationsLoadState = 'idle';
  @Trace lowDistractionEnabled: boolean = false;
  @Trace fallbackMode: boolean = false;
  @Trace entries: AssistantNotificationEntry[] = [];
  @Trace historyItems: UnifiedHistoryItem[] = [];
  @Trace unhandledEntries: AssistantNotificationEntry[] = [];
  @Trace handledEntries: AssistantNotificationEntry[] = [];
  @Trace busyIds: string[] = [];
  @Trace isRefreshing: boolean = false;
  @Trace errorMessage: string = '';

  private records: NotificationRecord[] = [];
  private intercepts: HeldPushRecord[] = [];
  private interactionRecords: InteractionHistoryRecord[] = [];
  private waitingCardIdsKey: string = '';
  private waitingCardIds: Set<string> = new Set();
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
  private pushGradingVersion: number = 0;
  private visible: boolean = false;
  private foreground: boolean = true;
  private pollTimer: number = -1;
  private stopObservingEvents: (() => void) | undefined = undefined;
  private ackVersions: Map<string, number> = new Map();
  private ackOverrides: Map<string, NotificationAck> = new Map();

  configure(model: ClientModel): boolean {
    const scope = model.scope();
    const hub = model.profile.id;
    const generation = model.connectionGeneration();
    const demo = model.demo;
    const connected = model.connected;

    if (!hub) {
      const hadState = this.boundHub !== '' || this.entries.length > 0 || this.state !== 'idle';
      this.resetState(model);
      return hadState;
    }

    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      hub !== this.boundHub ||
      generation !== this.boundGeneration ||
      demo !== this.boundDemo;

    if (identityChanged) {
      this.detachObserver();
      this.clearPollTimer();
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
      this.pushGradingVersion++;
      this.records = [];
      this.intercepts = [];
      this.interactionRecords = [];
      this.fallbackMode = false;
      this.lowDistractionEnabled = model.pushGradingEnabled === true;
      this.busyIds = [];
      this.ackVersions.clear();
      this.ackOverrides.clear();
      this.isRefreshing = false;
      this.errorMessage = '';
      this.state = 'idle';
      this.applyRecords(model);
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleModelEvent(model, payload, type);
      });
      if (connected || demo) {
        void this.load(model);
      }
      this.syncPollTimer();
      return true;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      if (connected || demo) {
        void this.load(model);
      }
      this.syncPollTimer();
      return true;
    }

    return false;
  }

  private resetState(model?: ClientModel): void {
    this.detachObserver();
    this.clearPollTimer();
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
    this.pushGradingVersion++;
    this.records = [];
    this.intercepts = [];
    this.interactionRecords = [];
    this.fallbackMode = false;
    this.lowDistractionEnabled = false;
    this.busyIds = [];
    this.ackVersions.clear();
    this.ackOverrides.clear();
    this.isRefreshing = false;
    this.errorMessage = '';
    this.state = 'idle';
    this.entries = [];
    this.historyItems = [];
    this.unhandledEntries = [];
    this.handledEntries = [];
  }

  setVisible(visible: boolean): void {
    const changed = this.visible !== visible;
    this.visible = visible;
    this.syncPollTimer();
    if (changed && this.visible && this.foreground && this.boundModel && (this.boundModel.connected || this.boundModel.demo)) {
      if (this.inFlight) {
        this.pendingReload = true;
      } else {
        void this.load(this.boundModel);
      }
    }
  }

  setForeground(foreground: boolean): void {
    const changed = this.foreground !== foreground;
    this.foreground = foreground;
    this.syncPollTimer();
    if (changed && this.visible && this.foreground && this.boundModel && (this.boundModel.connected || this.boundModel.demo)) {
      if (this.inFlight) {
        this.pendingReload = true;
      } else {
        void this.load(this.boundModel);
      }
    }
  }

  dispose(): void {
    this.visible = false;
    this.foreground = true;
    this.resetState(undefined);
  }

  entriesForFilter(filter: AssistantNotificationsFilter): AssistantNotificationEntry[] {
    return filterNotifications(this.entries, filter);
  }

  isBusy(id: string): boolean {
    return this.busyIds.includes(id);
  }

  setWaitingCardIds(ids: ReadonlySet<string>): void {
    const nextKey = Array.from(ids).sort().join('\u001e');
    if (nextKey === this.waitingCardIdsKey) return;
    this.waitingCardIdsKey = nextKey;
    this.waitingCardIds = new Set(ids);
    if (this.boundModel) {
      this.applyRecords(this.boundModel);
    }
  }

  syncSnapshot(model?: ClientModel): void {
    const active = model || this.boundModel;
    if (!active) return;
    this.applyRecords(active);
  }

  refreshDestinations(model?: ClientModel): void {
    const active = model || this.boundModel;
    if (!active) return;
    if (
      this.records.length === 0 &&
      this.interactionRecords.length === 0 &&
      (!active.todos || active.todos.length === 0) &&
      (!this.lowDistractionEnabled || this.intercepts.length === 0)
    ) {
      return;
    }
    this.applyRecords(active);
  }

  invalidate(model: ClientModel): void {
    this.configureIfNeeded(model);
    if (this.inFlight) {
      this.pendingReload = true;
      return;
    }
    void this.load(model);
  }

  handlePushGradingChanged(model: ClientModel, enabled: boolean, bypassConnectedGate: boolean = false): void {
    this.configureIfNeeded(model);
    this.pushGradingVersion++;
    if (this.lowDistractionEnabled !== enabled) {
      this.lowDistractionEnabled = enabled;
      if (!enabled) {
        this.intercepts = [];
        this.applyRecords(model);
      }
    }
    this.syncPollTimer();
    if (this.inFlight) {
      this.pendingReload = true;
      return;
    }
    void this.load(model, 150, bypassConnectedGate);
  }

  async load(model: ClientModel = this.boundModel!, limit: number = 150, bypassConnectedGate: boolean = false): Promise<void> {
    if (!model) return;
    const prevTask = this.inFlightTask;
    this.configureIfNeeded(model);
    if (!model.profile.id || (!bypassConnectedGate && !model.connected && !model.demo)) {
      return;
    }
    if (this.inFlightTask) {
      if (this.inFlightTask === prevTask) {
        this.pendingReload = true;
      }
      await this.inFlightTask;
      return;
    }

    const epoch = this.scopeEpoch;
    const seq = ++this.readSeq;
    const task = this.runLoad(model, limit, epoch, seq);
    this.inFlightTask = task;
    await task;
  }

  private cloneWithAck(record: NotificationRecord, ack: NotificationAck): NotificationRecord {
    return {
      id: record.id,
      kind: record.kind,
      source: record.source,
      title: record.title,
      body: record.body,
      at: record.at,
      machine_id: record.machine_id,
      session_id: record.session_id,
      conversation_title: record.conversation_title,
      todo_id: record.todo_id,
      task_id: record.task_id,
      task_title: record.task_title,
      run_id: record.run_id,
      run_status: record.run_status,
      recording_id: record.recording_id,
      related_key: record.related_key,
      space: record.space,
      held: record.held,
      held_reason: record.held_reason,
      push_id: record.push_id,
      push_level: record.push_level,
      delivery_failed: record.delivery_failed,
      delivery_outcome: record.delivery_outcome,
      delivery_reason: record.delivery_reason,
      delivery_followup_sent: record.delivery_followup_sent,
      delivery_suppress_wake: record.delivery_suppress_wake,
      fallback_channel: record.fallback_channel,
      fallback_status: record.fallback_status,
      fallback_reason: record.fallback_reason,
      ack
    };
  }

  private async runLoad(model: ClientModel, limit: number, epoch: number, seq: number): Promise<void> {
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const current = (): boolean => this.matchesScope(model, epoch) && seq === this.readSeq;
    const admit = (): boolean => model.owns(generation, scope) && epoch === this.scopeEpoch;

    this.inFlight = true;
    this.isRefreshing = true;
    if (this.entries.length === 0 && this.state === 'idle') {
      this.state = 'loading';
    }

    try {
      while (current()) {
        this.pendingReload = false;
        const preLoadVersions = new Map<string, number>(this.ackVersions);
        const preGradingVer = this.pushGradingVersion;
        try {
          const repo = model.repo();
          const settled = await Promise.allSettled([
            repo.call(assistantNotificationsPath(limit), 'GET', {}, '', admit),
            repo.call(pushLnModePath(), 'GET', {}, '', admit),
            repo.call(interactionsHistoryPath(100), 'GET', {}, '', admit)
          ]);
          if (!current()) return;

          const notifRes = settled[0];
          const lnRes = settled[1];
          const interactionsRes = settled[2];

          let nextLnEnabled = this.lowDistractionEnabled;
          if (lnRes.status === 'fulfilled') {
            nextLnEnabled = parseLnModeResponse(lnRes.value);
          } else if (this.isUnsupportedError(lnRes.reason)) {
            nextLnEnabled = false;
          }

          if (interactionsRes.status === 'fulfilled') {
            this.interactionRecords = parseInteractionHistoryResponse(interactionsRes.value);
          } else if (this.isUnsupportedError(interactionsRes.reason)) {
            this.interactionRecords = [];
          }

          let nextIntercepts: HeldPushRecord[] = nextLnEnabled ? this.intercepts : [];
          if (nextLnEnabled) {
            try {
              const rawIntercepts = await repo.call(pushInterceptsPath(), 'GET', {}, '', admit);
              if (!current()) return;
              nextIntercepts = parsePushInterceptsResponse(rawIntercepts);
            } catch (err) {
              if (!current()) return;
              if (this.isUnsupportedError(err as Object)) {
                nextLnEnabled = false;
                nextIntercepts = [];
              }
              // Transient intercept failures retain previous intercepts so the unhandled badge never flickers.
            }
          }

          if (this.pushGradingVersion === preGradingVer) {
            this.lowDistractionEnabled = nextLnEnabled;
            this.intercepts = nextIntercepts;
          }

          if (notifRes.status === 'fulfilled') {
            this.fallbackMode = false;
            const rawRecords = parseAssistantNotificationsResponse(notifRes.value);
            this.records = rawRecords.map((rec: NotificationRecord) => {
              const curVer = this.ackVersions.get(rec.id) || 0;
              const preVer = preLoadVersions.get(rec.id) || 0;
              if (this.isBusy(rec.id) || curVer > preVer) {
                const overrideAck = this.ackOverrides.get(rec.id);
                if (overrideAck) {
                  return this.cloneWithAck(rec, overrideAck);
                }
              } else if (curVer > 0) {
                this.ackVersions.delete(rec.id);
                this.ackOverrides.delete(rec.id);
              }
              return rec;
            });
            this.applyRecords(model);
            this.errorMessage = '';
            this.state = 'ready';
          } else {
            const err = notifRes.reason as Object;
            if (this.isUnsupportedError(err)) {
              let recoveredRuns = false;
              try {
                const runsRaw = await repo.call(assistantRunsPath(60), 'GET', {}, '', admit);
                if (!current()) return;
                if (Array.isArray(runsRaw['runs'])) {
                  this.records = runsToFallbackNotifications(runsRaw);
                  this.fallbackMode = true;
                  recoveredRuns = true;
                }
              } catch {
                if (!current()) return;
              }
              if (!recoveredRuns) {
                this.records = [];
                this.fallbackMode = false;
              }
              this.applyRecords(model);
              this.errorMessage = '';
              this.state = (recoveredRuns || nextLnEnabled || this.interactionRecords.length > 0 || this.historyItems.length > 0)
                ? 'ready'
                : 'unsupported';
            } else {
              this.fallbackMode = false;
              this.applyRecords(model);
              this.errorMessage = this.formatFailure(err);
              if (this.state !== 'ready') {
                this.state = 'failed';
              }
            }
          }
          this.syncPollTimer();
        } catch (err) {
          if (!current()) return;
          this.applyRecords(model);
          this.errorMessage = this.formatFailure(err as Object);
          if (this.state !== 'ready') {
            this.state = 'failed';
          }
        }
        if (!this.pendingReload || !current()) break;
      }
    } finally {
      if (epoch === this.scopeEpoch) {
        this.inFlight = false;
        this.isRefreshing = false;
        this.inFlightTask = undefined;
      }
    }
  }

  async toggleAck(model: ClientModel, id: string, handled: boolean): Promise<boolean> {
    this.configureIfNeeded(model);
    if (!id || this.isBusy(id) || (!model.connected && !model.demo)) return false;
    const idx = this.records.findIndex((item: NotificationRecord) => item.id === id);
    if (idx < 0) return false;

    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const previous = this.records[idx];
    const nextState: 'handled' | 'unhandled' = handled ? 'handled' : 'unhandled';
    const optimisticAck: NotificationAck = handled
      ? { state: 'handled', at: new Date().toISOString() }
      : { state: 'unhandled' };

    this.setBusy(id, true);
    const optimisticVer = (this.ackVersions.get(id) || 0) + 1;
    this.ackVersions.set(id, optimisticVer);
    this.ackOverrides.set(id, optimisticAck);
    const optimistic = this.cloneWithAck(previous, optimisticAck);

    this.records = this.records.map((item: NotificationRecord) => item.id === id ? optimistic : item);
    this.applyRecords(model);

    try {
      const res = await model.repo().call(
        assistantNotificationAckPath(id),
        'POST',
        buildNotificationAckPayload(nextState),
        '',
        () => model.owns(generation, scope)
      );
      if (!this.matchesScope(model, epoch)) return false;
      const updated = parseNotificationAckResponse(res);
      const settledAck = updated ? updated.ack : optimisticAck;
      this.ackVersions.set(id, optimisticVer + 1);
      this.ackOverrides.set(id, settledAck);
      if (updated) {
        this.records = this.records.map((item: NotificationRecord) => item.id === id ? updated : item);
        this.applyRecords(model);
      }
      Haptics.success();
      return true;
    } catch (err) {
      if (!this.matchesScope(model, epoch)) return false;
      this.ackVersions.set(id, optimisticVer + 1);
      this.ackOverrides.set(id, previous.ack);
      this.records = this.records.map((item: NotificationRecord) => item.id === id ? this.cloneWithAck(item, previous.ack) : item);
      this.applyRecords(model);
      Haptics.error();
      toastCenter.error(this.formatFailure(err as Object));
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.setBusy(id, false);
      }
    }
  }

  private handleModelEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel) return;
    if (type === 'hello') {
      const parsed = Wire.parse(payload);
      const hasPushGrading = Wire.has(parsed, 'push_grading');
      const gradingEnabled = hasPushGrading ? Wire.bool(parsed, 'push_grading') : this.lowDistractionEnabled;
      const epoch = this.scopeEpoch;
      if (hasPushGrading && this.lowDistractionEnabled !== gradingEnabled) {
        this.pushGradingVersion++;
        this.lowDistractionEnabled = gradingEnabled;
        if (!gradingEnabled) {
          this.intercepts = [];
          this.applyRecords(model);
        }
      }
      // ClientModel notifies eventListeners before flipping `connected = true` on `'hello'`.
      Promise.resolve().then(() => {
        if (model !== this.boundModel || epoch !== this.scopeEpoch) return;
        if (hasPushGrading) {
          this.handlePushGradingChanged(model, gradingEnabled, true);
        } else {
          void this.load(model, 150, true);
        }
      });
      return;
    }
    if (type === 'assistant_notifications') {
      const data = Wire.parse(payload);
      const eventManager = Wire.text(data, 'manager');
      const fallbackManager = model.rosterDefaultId || model.profile.manager;
      if (assistantNotificationConcernsManager(eventManager, model.profile.manager, fallbackManager)) {
        this.invalidate(model);
      }
      return;
    }
    if (type === 'push_grading') {
      const data = Wire.parse(payload);
      this.handlePushGradingChanged(model, Wire.bool(data, 'enabled'));
      return;
    }
    if (
      type === 'interaction_resolved' ||
      type === 'interaction_reanswered' ||
      type === 'assistant_schedule'
    ) {
      if (model.connected || model.demo) {
        this.invalidate(model);
      }
      return;
    }
    if (type === 'todo') {
      this.applyRecords(model);
    }
  }

  private applyRecords(model: ClientModel): void {
    const defaultMachine = model.mainMachineId || (model.machines[0]?.id ?? '');
    const todosList = model.todos || [];
    const knownTodoIds = todosList.map((row: ResourceRow) => row.id);
    const merged = mergeNotificationsAndIntercepts({
      notifications: this.records,
      intercepts: this.intercepts,
      includeIntercepts: this.lowDistractionEnabled,
      nowMs: Date.now(),
      defaultMachineId: defaultMachine,
      knownTodoIds,
      shownManager: model.profile.manager,
      defaultManager: model.rosterDefaultId || model.profile.manager
    });
    const unhandled = filterNotifications(merged, 'unhandled');
    const handled = filterNotifications(merged, 'handled');
    this.entries = merged;
    this.unhandledEntries = unhandled;
    this.handledEntries = handled;

    const sessionTitleById = new Map<string, string>();
    const collectSessionTitles = (rows: ResourceRow[] | undefined): void => {
      if (!rows) return;
      for (let i = 0; i < rows.length; i += 1) {
        const row = rows[i];
        if (row.id && row.title) {
          sessionTitleById.set(row.id, row.title);
        }
      }
    };
    collectSessionTitles(model.conversations);
    collectSessionTitles(model.sessions);
    collectSessionTitles(model.directorySessions);

    const rawTodos: Record<string, Object>[] = [];
    for (let i = 0; i < todosList.length; i += 1) {
      const row = todosList[i] as ResourceRow;
      if (typeof row.readData === 'function') {
        rawTodos.push(row.readData());
      } else if (typeof row.data === 'function') {
        rawTodos.push(row.data());
      }
    }

    const langTag = model.language && model.language !== 'default' ? model.language : '';
    const unified = buildUnifiedHistoryItems({
      entries: merged,
      interactions: this.interactionRecords,
      todos: rawTodos,
      pendingIds: this.waitingCardIds,
      defaultMachineId: defaultMachine,
      mainSessionId: model.mainId || '',
      mainMachineId: model.mainMachineId || defaultMachine,
      sessionTitleById,
      locale: clientLocale(langTag),
      translate: tr
    });
    this.historyItems = unified;
  }

  private configureIfNeeded(model: ClientModel): void {
    if (
      model !== this.boundModel ||
      model.scope() !== this.boundScope ||
      model.profile.id !== this.boundHub ||
      model.connectionGeneration() !== this.boundGeneration ||
      model.demo !== this.boundDemo
    ) {
      this.configure(model);
    }
  }

  private matchesScope(model: ClientModel, epoch: number): boolean {
    return (
      epoch === this.scopeEpoch &&
      model === this.boundModel &&
      model.scope() === this.boundScope &&
      model.profile.id === this.boundHub &&
      model.connectionGeneration() === this.boundGeneration &&
      model.owns(this.boundGeneration, this.boundScope)
    );
  }

  private detachObserver(): void {
    if (this.stopObservingEvents) {
      this.stopObservingEvents();
      this.stopObservingEvents = undefined;
    }
  }

  private clearPollTimer(): void {
    if (this.pollTimer !== -1) {
      clearInterval(this.pollTimer);
      this.pollTimer = -1;
    }
  }

  private syncPollTimer(): void {
    const active = this.visible &&
      this.foreground &&
      this.lowDistractionEnabled &&
      !!this.boundModel &&
      (this.boundModel.connected || this.boundModel.demo) &&
      !!this.boundModel.profile.id;
    if (!active) {
      this.clearPollTimer();
      return;
    }
    if (this.pollTimer !== -1) return;
    this.pollTimer = setInterval(() => {
      if (this.boundModel && this.visible && this.foreground && this.lowDistractionEnabled &&
        (this.boundModel.connected || this.boundModel.demo) && !this.inFlight) {
        void this.load(this.boundModel);
      }
    }, LOW_DISTRACTION_POLL_INTERVAL_MS);
  }

  private setBusy(id: string, active: boolean): void {
    if (active) {
      if (!this.busyIds.includes(id)) {
        this.busyIds = this.busyIds.concat([id]);
      }
    } else {
      this.busyIds = this.busyIds.filter((entry: string) => entry !== id);
    }
  }

  private isUnsupportedError(err: Object | undefined | null): boolean {
    if (!(err instanceof HttpFailure)) return false;
    return err.status === 404 || err.status === 405 || err.status === 501;
  }

  private formatFailure(err: Object | undefined | null): string {
    if (err instanceof HttpFailure) {
      if (err.userMessage && err.userMessage.trim()) return err.userMessage.trim();
      if (err.code) return trError(err.code);
    }
    const msg = err instanceof Error ? err.message : '';
    return msg ? trError(msg) : tr('failed');
  }
}

export const assistantNotificationsStore: AssistantNotificationsStore = new AssistantNotificationsStore();
