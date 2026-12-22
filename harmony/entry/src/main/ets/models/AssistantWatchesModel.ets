import { i18n } from '@kit.LocalizationKit';
import type {
  HarmonyAssistantWatch,
  HarmonyWatchCounts,
  HarmonyWatchesFailureKind,
  HarmonyWatchesFilter
} from '../core/AssistantWatches';
import {
  assistantWatchDeletePath,
  assistantWatchPausePath,
  assistantWatchResumePath,
  assistantWatchesEventMatchesManager,
  assistantWatchesManagerHeaders,
  assistantWatchesPath,
  computeWatchCounts,
  extractAssistantWatchesEventManager,
  parseAssistantWatchMutationResponse,
  parseAssistantWatchesListResponse,
  reconcileWatchesWithPending,
  withWatchStatus
} from '../core/AssistantWatches';
import { clientLocale } from '../core/ClientLocale';
import { tr, trError } from '../design/Strings';
import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import { toastCenter } from './ToastCenter';

function readFailureStatus(err: Object | undefined): number {
  if (!err || typeof err !== 'object') return 0;
  const rec = err as Record<string, Object>;
  return typeof rec['status'] === 'number' ? Number(rec['status']) : 0;
}

function readFailureCode(err: Object | undefined): string {
  if (!err || typeof err !== 'object') return '';
  const rec = err as Record<string, Object>;
  return typeof rec['code'] === 'string' ? (rec['code'] as string).trim() : '';
}

function readFailureMessage(err: Object | undefined): string {
  if (!err || typeof err !== 'object') return 'failed';
  const rec = err as Record<string, Object>;
  const userMessage = typeof rec['userMessage'] === 'string' ? (rec['userMessage'] as string).trim() : '';
  if (userMessage) return userMessage;
  const code = readFailureCode(err);
  if (code) return code;
  const message = typeof rec['message'] === 'string' ? (rec['message'] as string).trim() : '';
  return message || 'failed';
}

@ObservedV2
export class AssistantWatchesModel {
  @Trace watches: HarmonyAssistantWatch[] | undefined = undefined;
  @Trace counts: HarmonyWatchCounts | undefined = undefined;
  @Trace loading: boolean = false;
  @Trace refreshing: boolean = false;
  @Trace failureKind: HarmonyWatchesFailureKind | '' = '';
  @Trace errorMessage: string = '';
  @Trace busyIds: string[] = [];
  @Trace toggleRevision: number = 0;

  private boundModel: ClientModel | undefined = undefined;
  private boundRepo: HubRepository | undefined = undefined;
  private boundHub: string = '';
  private boundGeneration: number = -1;
  private boundManager: string = '';
  private boundDefaultManager: string = '';
  private boundDemo: boolean = false;
  private readSeq: number = 0;
  private latestLoadSeq: number = 0;
  private scopeEpoch: number = 0;
  private pendingById: Map<string, HarmonyAssistantWatch> = new Map();
  private deletedIds: Set<string> = new Set();
  private stopEvents: (() => void) | undefined = undefined;

  stickyManager(): string {
    return this.boundManager;
  }

  isBusy(id: string): boolean {
    return this.busyIds.includes(id);
  }

  attach(model: ClientModel): void {
    if (this.boundModel === model && this.stopEvents) return;
    this.detach();
    this.boundModel = model;
    this.stopEvents = model.observeEvents((payload: string, type: string) => {
      this.handleEvent(model, payload, type);
    });
  }

  detach(): void {
    if (this.stopEvents) {
      try {
        this.stopEvents();
      } catch (_) {}
      this.stopEvents = undefined;
    }
  }

  dispose(): void {
    this.detach();
    this.resetState(undefined);
  }

  private resetState(model?: ClientModel): void {
    this.scopeEpoch++;
    this.readSeq++;
    this.latestLoadSeq = 0;
    this.boundModel = model;
    this.boundRepo = undefined;
    this.boundHub = '';
    this.boundGeneration = -1;
    this.boundManager = '';
    this.boundDefaultManager = '';
    this.boundDemo = false;
    this.watches = undefined;
    this.counts = undefined;
    this.loading = false;
    this.refreshing = false;
    this.failureKind = '';
    this.errorMessage = '';
    this.busyIds = [];
    this.pendingById.clear();
    this.deletedIds.clear();
    this.toggleRevision++;
  }

  private buildRequestHeaders(manager: string): Record<string, string> | undefined {
    const base = assistantWatchesManagerHeaders(manager);
    if (!this.boundDemo) return base;
    const headers: Record<string, string> = base ? { 'X-Persona-Manager': base['X-Persona-Manager'] } : {};
    const ownerLang = this.boundModel?.language || 'default';
    headers['Accept-Language'] = ownerLang && ownerLang !== 'default'
      ? clientLocale(ownerLang)
      : clientLocale(i18n.getSystemLanguage());
    return headers;
  }

  private captureBinding(owner: ClientModel): void {
    const scopeChanged =
      this.boundRepo !== undefined &&
      (this.boundModel !== owner || this.boundHub !== owner.profile.id || this.boundDemo !== owner.demo);
    const firstCapture = !this.boundRepo || scopeChanged;
    if (scopeChanged) {
      this.scopeEpoch++;
      this.readSeq++;
      this.latestLoadSeq = 0;
      this.watches = undefined;
      this.counts = undefined;
      this.loading = false;
      this.refreshing = false;
      this.failureKind = '';
      this.errorMessage = '';
      this.busyIds = [];
      this.pendingById.clear();
      this.deletedIds.clear();
      this.toggleRevision++;
    }
    this.boundModel = owner;
    this.boundRepo = owner.repo();
    this.boundHub = owner.profile.id;
    this.boundGeneration = owner.connectionGeneration();
    this.boundDemo = owner.demo;
    if (firstCapture) {
      this.boundManager = (owner.profile.manager || owner.rosterDefaultId || '').trim();
      this.boundDefaultManager = (owner.rosterDefaultId || '').trim();
    }
  }

  private handleEvent(owner: ClientModel, payload: string, type: string): void {
    if (owner !== this.boundModel) return;
    if (type === 'assistant_watches') {
      const msgManager = extractAssistantWatchesEventManager(payload);
      if (assistantWatchesEventMatchesManager(msgManager, this.boundManager, this.boundDefaultManager)) {
        void this.load(owner, undefined, true);
      }
      return;
    }
    if (type === 'hello') {
      void this.load(owner, undefined, true);
    }
  }

  async restart(model: ClientModel, filter?: HarmonyWatchesFilter): Promise<void> {
    this.detach();
    this.resetState(model);
    this.attach(model);
    await this.load(model, filter);
  }

  async load(model?: ClientModel, filter?: HarmonyWatchesFilter, silentRefresh: boolean = false): Promise<void> {
    const owner = model || this.boundModel;
    if (!owner) {
      this.watches = undefined;
      this.counts = undefined;
      this.loading = false;
      this.refreshing = false;
      this.failureKind = 'unavailable';
      this.errorMessage = tr('offline');
      return;
    }

    this.attach(owner);
    if (!owner.connected && !owner.demo) {
      if (this.watches === undefined) {
        this.loading = false;
        this.refreshing = false;
        this.failureKind = 'unavailable';
        this.errorMessage = tr('offline');
      }
      return;
    }

    // Capture initial sticky binding or refresh the live repository on reconnect.
    if (!this.boundRepo || this.boundModel !== owner || this.boundHub !== owner.profile.id || this.boundGeneration !== owner.connectionGeneration() || this.boundDemo !== owner.demo) {
      this.captureBinding(owner);
    }

    const repo = this.boundRepo;
    if (!repo) {
      this.loading = false;
      this.refreshing = false;
      this.failureKind = 'unavailable';
      this.errorMessage = tr('offline');
      return;
    }
    const manager = this.boundManager;
    const seq = ++this.readSeq;
    this.latestLoadSeq = seq;
    const epoch = this.scopeEpoch;

    if (this.watches === undefined) {
      this.loading = true;
    } else if (!silentRefresh) {
      this.refreshing = true;
    }
    this.failureKind = '';
    this.errorMessage = '';

    try {
      const headers = this.buildRequestHeaders(manager);
      const raw = await repo.call(
        assistantWatchesPath(filter),
        'GET',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      if (seq !== this.readSeq || epoch !== this.scopeEpoch) return;
      const parsed = parseAssistantWatchesListResponse(raw);
      const reconciled = reconcileWatchesWithPending(parsed.watches, this.pendingById, this.deletedIds);
      this.watches = reconciled;
      this.counts = this.pendingById.size === 0 && this.deletedIds.size === 0
        ? parsed.counts
        : computeWatchCounts(reconciled);
      this.failureKind = '';
      this.errorMessage = '';
      this.toggleRevision++;
    } catch (err) {
      if (seq !== this.readSeq || epoch !== this.scopeEpoch) return;
      const errObj = err as Object;
      const status = readFailureStatus(errObj);
      if (status === 403) {
        this.watches = undefined;
        this.counts = undefined;
        this.failureKind = 'forbidden';
        this.errorMessage = '';
        return;
      }
      if (status === 404) {
        this.watches = undefined;
        this.counts = undefined;
        this.failureKind = 'unsupported';
        this.errorMessage = '';
        return;
      }
      const msg = trError(readFailureMessage(errObj));
      if (this.watches !== undefined) {
        if (!silentRefresh) {
          toastCenter.error(tr('assistant_watches_refresh_failed').replace('{error}', msg));
        }
      } else {
        this.failureKind = 'unavailable';
        this.errorMessage = msg;
      }
    } finally {
      if (seq === this.latestLoadSeq && epoch === this.scopeEpoch) {
        this.loading = false;
        this.refreshing = false;
      }
    }
  }

  async setWatching(watch: HarmonyAssistantWatch, watching: boolean): Promise<boolean> {
    const repo = this.boundRepo;
    const list = this.watches;
    if (!repo || !list || this.isBusy(watch.id)) return false;
    const before = list.find((item: HarmonyAssistantWatch) => item.id === watch.id);
    if (!before || (before.status === 'active') === watching) return false;

    const epoch = this.scopeEpoch;
    const manager = this.boundManager;
    const headers = this.buildRequestHeaders(manager);
    const optimistic = withWatchStatus(before, watching ? 'active' : 'paused', '');

    this.readSeq++;
    this.busyIds = this.busyIds.concat([watch.id]);
    this.pendingById.set(watch.id, optimistic);
    this.replaceWatch(optimistic);

    try {
      const path = watching ? assistantWatchResumePath(watch.id) : assistantWatchPausePath(watch.id);
      const raw = await repo.call(
        path,
        'POST',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      if (epoch !== this.scopeEpoch) return false;
      this.clearBusy(watch.id);
      this.pendingById.delete(watch.id);
      const saved = parseAssistantWatchMutationResponse(raw);
      if (saved && saved.id === watch.id) {
        this.replaceWatch(saved);
      }
      const toastKey = watching ? 'assistant_watches_resumed_toast' : 'assistant_watches_paused_toast';
      toastCenter.success(tr(toastKey).replace('{title}', before.title));
      return true;
    } catch (err) {
      if (epoch !== this.scopeEpoch) return false;
      this.clearBusy(watch.id);
      this.pendingById.delete(watch.id);
      const errObj = err as Object;
      const status = readFailureStatus(errObj);
      const code = readFailureCode(errObj);
      if (status === 404) {
        this.removeWatch(watch.id);
        return false;
      }
      this.replaceWatch(before);
      if (status === 409 && code === 'watch_already_completed') {
        toastCenter.error(tr('assistant_watches_already_completed'));
      } else {
        toastCenter.error(trError(readFailureMessage(errObj)));
      }
      void this.load(this.boundModel, undefined, true);
      return false;
    }
  }

  async deleteWatch(watch: HarmonyAssistantWatch): Promise<boolean> {
    const repo = this.boundRepo;
    const list = this.watches;
    if (!repo || !list) return false;
    const index = list.findIndex((item: HarmonyAssistantWatch) => item.id === watch.id);
    if (index < 0) return false;

    const before = list[index];
    const epoch = this.scopeEpoch;
    const manager = this.boundManager;
    const headers = this.buildRequestHeaders(manager);

    this.readSeq++;
    this.deletedIds.add(watch.id);
    this.removeWatch(watch.id);

    try {
      await repo.call(
        assistantWatchDeletePath(watch.id),
        'DELETE',
        {},
        '',
        undefined,
        false,
        undefined,
        false,
        undefined,
        headers
      );
      if (epoch !== this.scopeEpoch) return false;
      toastCenter.success(tr('assistant_watches_deleted').replace('{title}', before.title));
      return true;
    } catch (err) {
      if (epoch !== this.scopeEpoch) return false;
      const status = readFailureStatus(err as Object);
      if (status === 404) {
        return true;
      }
      this.deletedIds.delete(watch.id);
      const currentList = this.watches ? this.watches.slice() : [];
      if (!currentList.some((item: HarmonyAssistantWatch) => item.id === before.id)) {
        const at = Math.max(0, Math.min(index, currentList.length));
        currentList.splice(at, 0, before);
        this.watches = currentList;
        this.counts = computeWatchCounts(currentList);
        this.toggleRevision++;
      }
      toastCenter.error(tr('assistant_watches_delete_failed').replace('{title}', before.title));
      return false;
    }
  }

  private clearBusy(id: string): void {
    this.busyIds = this.busyIds.filter((item: string) => item !== id);
  }

  private replaceWatch(watch: HarmonyAssistantWatch): void {
    if (!this.watches) return;
    const next = this.watches.map((item: HarmonyAssistantWatch) => (item.id === watch.id ? watch : item));
    this.watches = next;
    this.counts = computeWatchCounts(next);
    this.toggleRevision++;
  }

  private removeWatch(id: string): void {
    if (!this.watches) return;
    const next = this.watches.filter((item: HarmonyAssistantWatch) => item.id !== id);
    this.watches = next;
    this.counts = computeWatchCounts(next);
    this.toggleRevision++;
  }
}
