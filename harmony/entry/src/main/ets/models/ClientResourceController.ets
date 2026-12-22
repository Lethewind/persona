import type { PhoneListRead } from './ClientBootstrap';
import type { WidgetTodoToggleResult } from './ClientBootstrap';
import { util } from '@kit.ArkTS';
import { HttpFailure } from '../platform/HubTransport';
import { type HubRepository, segment } from './HubRepository';
import { Wire, ResourceRow } from './Wire';
import type { ClientModel } from './ClientModel';

export interface ClientResourceHost {
  todoRead: () => PhoneListRead;
  inboxRead: () => PhoneListRead;
  refreshMainBackgroundProjection: () => void;
  failure: (error: Error) => void;
  repository: () => HubRepository | undefined;
  indexKnowledgeArchive: (rows: readonly ResourceRow[], kind: string) => void;
}

export class ClientResourceController {
  private readonly model: ClientModel;
  private readonly host: ClientResourceHost;
  private activeResourceListKind: string = '';
  private committedResourceListKind: string = '';
  private committedResourceFiltered: boolean = false;
  private committedKnowledgeKind: string = '';
  private committedKnowledgeSearchQuery: string | undefined = undefined;
  private committedResourceEpoch: number = 0;
  private committedFilteredRefreshSeq: number = 0;
  private committedFilteredRefreshInFlight: number = 0;
  private committedFilteredRefreshCommittedSeq: number = 0;
  private committedFilteredRefreshPendingSeq: number = 0;
  private filteredSearchPendingSeq: number = 0;
  private filteredSearchPendingKind: string = '';
  private filteredSearchPendingQuery: string = '';
  private committedFilteredRecoveryAfterSeq: number = -1;
  private committedFilteredRecoveryAfterRefreshSeq: number = -1;
  private committedFilteredRecoveryEpoch: number = -1;
  private committedFilteredRecoveryFiltered: boolean = false;
  private committedFilteredRecoveryGen: number = 0;
  private committedFilteredRecoveryScope: string = '';
  private committedFilteredRecoveryTarget: string = '';
  private committedFilteredRecoveryKind: string = '';
  private committedFilteredRecoveryQuery: string | undefined = undefined;
  private resourceListSeq: number = 0;
  private resourceListBusy: boolean = false;
  private activeKnowledgeSearchQuery: string | undefined = undefined;
  private knowledgeCacheSeq: number = 0;
  private knowledgeMutationEpoch: number = 0;
  private knowledgeCacheInFlight: number = 0;
  private knowledgeCacheCommittedSeq: number = 0;
  knowledgeCacheCommittedKind: string = '';
  private knowledgeCachePendingSeq: number = 0;
  private knowledgeCachePendingKind: string = '';
  private knowledgeCacheRecoveryAfterSeq: number = -1;
  private knowledgeCacheRecoveryEpoch: number = -1;
  private knowledgeRecoveryAttemptedKinds: Set<string> = new Set<string>();
  private knowledgeCacheRecoveryGen: number = 0;
  private knowledgeCacheRecoveryScope: string = '';
  private knowledgeCacheRecoveryTarget: string = '';
  private knowledgeCacheRecoveryKind: string = '';
  private todoCreatingKeys: Set<string> = new Set<string>();
  private phoneRepository: HubRepository | undefined;
  private selectedRefreshSeq: number = 0;

  constructor(model: ClientModel, host: ClientResourceHost) {
    this.model = model;
    this.host = host;
  }

  private get todoRead(): PhoneListRead { return this.host.todoRead(); }
  private get inboxRead(): PhoneListRead { return this.host.inboxRead(); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }

  /**
   * Whether the target manager advertises the personal-todos module (#34745). The roster
   * module_features list is authoritative when present; otherwise fall back to hub features for
   * the default manager. Kept local so host test harnesses do not need another resolved module.
   */
  private personalTodosModuleEnabled(): boolean {
    const manager = this.model.profile.manager || this.model.rosterDefaultId || '';
    const roster = this.model.managers || [];
    if (roster.length > 0) {
      const entry = roster.find((row: ResourceRow): boolean => row.id === manager);
      const features = entry ? Wire.strings(entry.data(), 'module_features') : [];
      if (features.includes('module.personal-todos')) return true;
      if (features.includes('modules')) return false;
    }
    const isDefault = !manager || manager === this.model.rosterDefaultId || roster.length === 0;
    return isDefault && (this.model.features || []).includes('module.personal-todos');
  }

  // A replacement repository may own the same profile and generation during a reconnect.
  private owns(generation: number, scope: string, owner: HubRepository | undefined): boolean {
    return this.repository === owner && this.model.owns(generation, scope);
  }

  private phoneReadKey(generation: number, scope: string, change: number): string {
    try { return JSON.stringify([generation, scope, change]); } catch (_) { throw new Error('request_updated'); }
  }

  async refreshPhoneList(kind: string, repo: HubRepository, generation: number, scope: string, force: boolean): Promise<void> {
    if (!this.owns(generation, scope, repo)) return;
    if (this.phoneRepository !== repo) {
      this.phoneRepository = repo;
      for (const previous of [this.todoRead, this.inboxRead]) {
        previous.pendingKey = '';
        previous.pending = undefined;
        previous.snapshot = '';
      }
    }
    const state = kind === 'todo' ? this.todoRead : this.inboxRead;
    const change = state.change, key = this.phoneReadKey(generation, scope, change);
    if (key === state.pendingKey && state.pending) return state.pending;
    if (!force && key === state.snapshot) return;
    state.pendingKey = key;
    const read = kind === 'todo' ? repo.todos() : repo.inbox();
    const pending = read.then((rows: ResourceRow[]): void => {
      if (!this.owns(generation, scope, repo) || state.change !== change) return;
      if (kind === 'todo') {
        this.model.todos = rows;
        this.syncSelectedFromResourceRows('todo', rows);
        if (this.activeResourceListKind === 'todo') {
          this.commitResourceRows(rows, 'todo', false);
        } else {
          this.reconcileCommittedResourceRows('todo', rows);
        }
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
      } else {
        this.model.inbox = rows;
        this.syncSelectedFromResourceRows('inbox', rows);
        if (this.activeResourceListKind === 'inbox') {
          this.commitResourceRows(rows, 'inbox', false);
        } else {
          this.reconcileCommittedResourceRows('inbox', rows);
        }
      }
      state.snapshot = key;
    }).catch((error: Error): void => {
      if (this.owns(generation, scope, repo) && state.change === change) throw error;
    }).finally((): void => {
      if (state.pending === pending) { state.pending = undefined; state.pendingKey = ''; }
    });
    state.pending = pending;
    return pending;
  }
  async refreshTodosSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    const owner = this.repository;
    if (!this.model.connected || this.model.demo) return this.model.todos;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    await this.refreshPhoneList('todo', this.model.repo(), generation, scope, force);
    return this.owns(generation, scope, owner) ? this.model.todos : [];
  }
  async refreshInboxSnapshot(force: boolean = true): Promise<ResourceRow[]> {
    const owner = this.repository;
    if (!this.model.connected || this.model.demo) return this.model.inbox;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    await this.refreshPhoneList('inbox', this.model.repo(), generation, scope, force);
    return this.owns(generation, scope, owner) ? this.model.inbox : [];
  }

  async createTodoFromText(
    rawText: string,
    sourceTitle: string = '',
    dueDate: string = '',
    dueAt: string = '',
    location: string = '',
    locationPrefix: string = ''
  ): Promise<boolean> {
    const owner = this.repository;
    const cleaned = (rawText || '').trim();
    if (!cleaned || (!this.model.connected && !this.model.demo)) return false;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    const lines = cleaned.split(/\r?\n/).map((line: string): string => line.trim()).filter((line: string): boolean => line.length > 0);
    const firstLine = (lines[0] || cleaned).slice(0, 120).trim();
    if (!firstLine) return false;
    const dedupKey = scope + '\0' + firstLine;
    const creating = this.todoCreatingKeys;
    if (creating.has(dedupKey)) return false;
    creating.add(dedupKey);
    const noteParts: string[] = [];
    if (sourceTitle.trim()) noteParts.push(sourceTitle.trim());
    if (location.trim()) {
      const label = locationPrefix.trim() ? (locationPrefix.trim() + ' ') : '';
      noteParts.push(label + location.trim());
    }
    if (cleaned !== firstLine) noteParts.push(cleaned.slice(0, 4000));
    const body = Wire.payload(['title'], [firstLine]);
    if (noteParts.length > 0) body['notes'] = noteParts.join('\n\n');
    if (dueAt.trim()) body['due_at'] = dueAt.trim();
    else if (dueDate.trim()) body['due_date'] = dueDate.trim();
    try {
      // H1 (#34745): free-text/share captures are owner personal reminders. When the manager
      // advertises the personal-todos module, POST the item there; the repository's strict
      // pre-handler fallback retries the legacy /todos collection once with the same op.
      const personalModuleOn = this.personalTodosModuleEnabled();
      if (personalModuleOn) {
        const managerHeader = this.model.profile.manager ? { 'X-Persona-Manager': this.model.profile.manager } : undefined;
        await repo.call('/api/v1/modules/personal-todos/items', 'POST', body, '',
          (): boolean => this.owns(generation, scope, owner), false, undefined, false, undefined, managerHeader);
      } else {
        await repo.call('/api/v1/todos', 'POST', body, '', (): boolean => this.owns(generation, scope, owner));
      }
      if (this.owns(generation, scope, owner)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch((): void => {});
      }
      return true;
    } catch (_) {
      return false;
    } finally {
      creating.delete(dedupKey);
    }
  }

  async applyWidgetTodoToggle(todoId: string, done: boolean, manager: string = ''): Promise<WidgetTodoToggleResult> {
    const owner = this.repository;
    const cleanId = (todoId || '').trim();
    if (!cleanId) return 'drop';
    if (!this.model.connected && !this.model.demo) return 'retry';
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), repo = this.model.repo();
    // Wave 1 (#34278): Core /tasks writes must name the task's owning manager; the Widget WAL
    // entry carries it. The repo also sends the active profile manager header.
    const cleanManager = (manager || '').trim() || this.model.profile.manager || '';
    const path = '/api/v1/tasks/' + segment(cleanId) + (cleanManager ? '?manager=' + segment(cleanManager) : '');
    if (this.model.operationBlocked(path)) return 'retry';
    try {
      await repo.call(path, 'PATCH', Wire.payload(['done'], [done]), '', (): boolean => this.owns(generation, scope, owner));
      if (this.owns(generation, scope, owner)) {
        this.todoRead.change++;
        this.refreshPhoneList('todo', repo, generation, scope, false).catch((): void => {});
      }
      return 'applied';
    } catch (error) {
      if (!this.owns(generation, scope, owner)) return 'retry';
      if (
        error instanceof HttpFailure &&
        (error.status === 400 || error.status === 403 || error.status === 404 || error.status === 410 || error.status === 422)
      ) {
        return 'drop';
      }
      return 'retry';
    }
  }
  private commitResourceRows(
    rows: ResourceRow[],
    kind: string,
    filtered: boolean,
    knowledgeKind: string = '',
    query: string | undefined = undefined
  ): void {
    this.model.resourceRows = rows;
    this.committedResourceListKind = kind;
    this.committedResourceFiltered = filtered;
    this.committedKnowledgeKind = kind === 'knowledge' ? knowledgeKind : '';
    this.committedKnowledgeSearchQuery = kind === 'knowledge' && filtered ? query : undefined;
    this.committedResourceEpoch++;
    this.committedFilteredRefreshSeq++;
    this.clearFilteredSearchRecovery();
  }
  private reconcileCommittedResourceRows(kind: string, rows: readonly ResourceRow[], knowledgeKind: string = ''): void {
    if (this.committedResourceListKind === kind && !this.committedResourceFiltered &&
      (kind !== 'knowledge' || this.committedKnowledgeKind === knowledgeKind)) {
      this.model.resourceRows = rows.slice();
      if (kind === 'knowledge') {
        const seq = ++this.committedFilteredRefreshSeq;
        this.committedFilteredRefreshCommittedSeq = seq;
        if (this.committedFilteredRecoveryEpoch === this.committedResourceEpoch &&
          !this.committedFilteredRecoveryFiltered &&
          this.committedFilteredRecoveryKind === knowledgeKind) {
          this.clearFilteredSearchRecovery();
        }
      }
      return;
    }
    if (kind === 'knowledge' && this.committedResourceListKind === 'knowledge') {
      if (this.committedResourceFiltered) return;
      if (this.committedKnowledgeKind && knowledgeKind && this.committedKnowledgeKind !== knowledgeKind) return;
    }
    if (!this.model.resourceRows.some((item: ResourceRow): boolean => item.kind === kind)) return;
    const byKey = new Map<string, ResourceRow>();
    for (const item of rows) byKey.set(item.key(), item);
    let changed = false;
    const next = this.model.resourceRows.map((item: ResourceRow): ResourceRow => {
      if (item.kind !== kind) return item;
      if (kind === 'knowledge' && knowledgeKind && item.path && item.path !== knowledgeKind) return item;
      const updated = byKey.get(item.key());
      if (updated && updated !== item &&
        (kind !== 'knowledge' || !item.path || !updated.path || item.path === updated.path)) {
        changed = true;
        return updated;
      }
      return item;
    });
    if (changed) this.model.resourceRows = next;
  }
  async listResources(kind: string): Promise<void> {
    const owner = this.repository;
    this.model.error = ''; this.resourceListBusy = true; this.model.busy = true;
    const generation = this.model.connectionGeneration(), scope = this.model.scope();
    const listSeq = ++this.resourceListSeq;
    this.activeResourceListKind = kind;
    this.activeKnowledgeSearchQuery = undefined;
    let uncommittedKnowledgeSeq = 0;
    try {
      if (kind === 'todo' || kind === 'inbox') {
        if (this.model.demo) {
          const rows = kind === 'todo' ? await this.model.repo().todos() : await this.model.repo().inbox();
          if (!this.owns(generation, scope, owner) || this.resourceListSeq !== listSeq) return;
          this.commitResourceRows(rows, kind, false);
          if (kind === 'todo') this.model.todos = rows;
          else this.model.inbox = rows;
        } else {
          const readState = kind === 'todo' ? this.todoRead : this.inboxRead;
          let attempts = 0;
          while (this.owns(generation, scope, owner) && this.resourceListSeq === listSeq && attempts < 3) {
            attempts++;
            const change = readState.change;
            const rows = kind === 'todo' ? await this.model.refreshTodosSnapshot(true) : await this.model.refreshInboxSnapshot(true);
            if (!this.owns(generation, scope, owner) || this.resourceListSeq !== listSeq) return;
            if (readState.change === change) {
              this.commitResourceRows(rows, kind, false);
              break;
            }
            if (readState.snapshot === this.phoneReadKey(generation, scope, readState.change)) {
              this.commitResourceRows(kind === 'todo' ? this.model.todos : this.model.inbox, kind, false);
              break;
            }
          }
        }
      } else {
        const kKind = this.model.knowledgeKind;
        const kSeq = ++this.knowledgeCacheSeq;
        let rows: ResourceRow[];
        this.knowledgeCacheInFlight++;
        this.knowledgeCachePendingSeq = kSeq;
        this.knowledgeCachePendingKind = kKind;
        try {
          rows = await this.model.repo().knowledge(kKind);
        } catch (error) {
          uncommittedKnowledgeSeq = kSeq;
          throw (error instanceof Error ? error : new Error(String(error)));
        } finally {
          this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
          if (this.knowledgeCachePendingSeq === kSeq) {
            this.knowledgeCachePendingSeq = 0;
            this.knowledgeCachePendingKind = '';
          }
        }
        if (!this.owns(generation, scope, owner)) return;
        if (!this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kKind, kSeq)) {
          uncommittedKnowledgeSeq = kSeq;
        }
        if (!this.owns(generation, scope, owner) || this.resourceListSeq !== listSeq) return;
        if (this.model.knowledgeKind !== kKind) return;
        this.commitResourceRows(rows, 'knowledge', false, kKind);
      }
    } catch (error) { if (this.owns(generation, scope, owner) && this.resourceListSeq === listSeq) this.host.failure(error as Error); }
    finally {
      if (this.owns(generation, scope, owner) && this.resourceListSeq === listSeq && this.resourceListBusy) {
        this.resourceListBusy = false;
        this.model.busy = false;
      }
      if (uncommittedKnowledgeSeq > 0 && this.owns(generation, scope, owner)) {
        await this.recoverDelegatedKnowledgeCacheIfNeeded(uncommittedKnowledgeSeq);
      }
    }
  }
  private async refreshTodosAfterSupersededMutation(generation: number, scope: string, target: string): Promise<void> {
    const owner = this.repository;
    try {
      await this.model.refreshTodosSnapshot(true);
    } catch (error) {
      if (this.owns(generation, scope, owner) && this.model.target() === target) {
        this.host.failure(error as Error);
      }
    }
  }
  private async refreshInboxAfterSupersededMutation(generation: number, scope: string, target: string): Promise<void> {
    const owner = this.repository;
    if (!this.model.connected || this.model.demo) return;
    try {
      await this.model.refreshInboxSnapshot(true);
    } catch (error) {
      if (this.owns(generation, scope, owner) && this.model.target() === target) {
        this.host.failure(error as Error);
      }
    }
  }
  private async reconcileActiveResourceAfterMutation(kind: string, generation: number, scope: string, target: string): Promise<void> {
    if (kind === 'todo') this.todoRead.change++;
    else if (kind === 'inbox') {
      this.inboxRead.change++;
      this.repository?.invalidateInFlightGets?.('/api/v1/inbox');
    }
    const activeKind = this.activeResourceListKind;
    if (activeKind === '' || activeKind === kind) {
      if (kind === 'knowledge' && this.activeKnowledgeSearchQuery !== undefined) {
        await this.model.searchKnowledge(this.activeKnowledgeSearchQuery);
      } else {
        await this.model.listResources(kind);
      }
    } else if (kind === 'todo') {
      await this.refreshTodosAfterSupersededMutation(generation, scope, target);
    } else if (kind === 'inbox') {
      await this.refreshInboxAfterSupersededMutation(generation, scope, target);
    }
  }
  private syncSelectedFromResourceRows(kind: string, rows: readonly ResourceRow[], knowledgeKind: string = ''): void {
    if (this.model.selected.kind !== kind) return;
    if (kind === 'knowledge' && knowledgeKind && this.model.selected.path && this.model.selected.path !== knowledgeKind) return;
    const matched = rows.find((item: ResourceRow): boolean =>
      item.key() === this.model.selected.key() &&
      (kind !== 'knowledge' || !this.model.selected.path || !item.path || item.path === this.model.selected.path)
    );
    if (matched) this.model.selected = matched;
  }
  private armKnowledgeCacheRecovery(
    afterSeq: number,
    mutationEpoch: number,
    generation: number,
    scope: string,
    target: string,
    kind: string
  ): void {
    if (this.knowledgeCacheRecoveryEpoch < 0 ||
      this.knowledgeCacheRecoveryGen !== generation ||
      this.knowledgeCacheRecoveryScope !== scope ||
      mutationEpoch > this.knowledgeCacheRecoveryEpoch ||
      (mutationEpoch === this.knowledgeCacheRecoveryEpoch && afterSeq >= this.knowledgeCacheRecoveryAfterSeq)) {
      this.knowledgeCacheRecoveryAfterSeq = afterSeq;
      this.knowledgeCacheRecoveryEpoch = mutationEpoch;
      this.knowledgeCacheRecoveryGen = generation;
      this.knowledgeCacheRecoveryScope = scope;
      this.knowledgeCacheRecoveryTarget = target;
      this.knowledgeCacheRecoveryKind = kind;
    }
  }
  private clearKnowledgeCacheRecovery(): void {
    this.knowledgeCacheRecoveryAfterSeq = -1;
    this.knowledgeCacheRecoveryEpoch = -1;
    this.knowledgeCacheRecoveryGen = 0;
    this.knowledgeCacheRecoveryScope = '';
    this.knowledgeCacheRecoveryTarget = '';
    this.knowledgeCacheRecoveryKind = '';
  }
  private async recoverDelegatedKnowledgeCacheIfNeeded(failedSeq: number): Promise<void> {
    const owner = this.repository;
    const afterSeq = this.knowledgeCacheRecoveryAfterSeq;
    const recoveryEpoch = this.knowledgeCacheRecoveryEpoch;
    if (afterSeq < 0 || recoveryEpoch < 0 || failedSeq <= afterSeq) return;
    const gen = this.knowledgeCacheRecoveryGen;
    const scope = this.knowledgeCacheRecoveryScope;
    const target = this.knowledgeCacheRecoveryTarget;
    if (!this.owns(gen, scope, owner) || this.knowledgeMutationEpoch !== recoveryEpoch) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    const initialKind = this.model.knowledgeKind;
    if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === initialKind) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    if (this.knowledgeRecoveryAttemptedKinds.has(initialKind)) {
      this.clearKnowledgeCacheRecovery();
      return;
    }
    const initialPending = this.knowledgeCachePendingSeq > afterSeq &&
      this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
      this.knowledgeCachePendingKind === initialKind;
    if (initialPending) return;
    this.clearKnowledgeCacheRecovery();
    for (let hop = 0; hop < 2; hop++) {
      if (!this.owns(gen, scope, owner) || this.knowledgeMutationEpoch !== recoveryEpoch) return;
      const kind = this.model.knowledgeKind;
      if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind) return;
      if (this.knowledgeRecoveryAttemptedKinds.has(kind)) return;
      const hasNewerPending = this.knowledgeCachePendingSeq > afterSeq &&
        this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
        this.knowledgeCachePendingKind === kind;
      if (hasNewerPending) {
        if (this.knowledgeCacheRecoveryAfterSeq < 0) {
          this.armKnowledgeCacheRecovery(afterSeq, recoveryEpoch, gen, scope, target, kind);
        }
        return;
      }
      this.knowledgeRecoveryAttemptedKinds.add(kind);
      await this.refreshUnfilteredKnowledgeCache(gen, scope, target, kind);
      if (!this.owns(gen, scope, owner) || this.knowledgeMutationEpoch !== recoveryEpoch) return;
      if (this.model.knowledgeKind === kind) return;
    }
  }
  private commitUnfilteredKnowledgeSnapshot(
    rows: ResourceRow[],
    generation: number,
    scope: string,
    kind: string,
    kSeq: number
  ): boolean {
    if (!this.model.owns(generation, scope) || this.model.knowledgeKind !== kind || this.knowledgeCacheSeq !== kSeq) return false;
    this.knowledgeCacheCommittedSeq = kSeq;
    this.knowledgeCacheCommittedKind = kind;
    if (this.knowledgeCacheRecoveryAfterSeq >= 0 && kSeq > this.knowledgeCacheRecoveryAfterSeq) {
      this.clearKnowledgeCacheRecovery();
    }
    this.model.knowledge = rows;
    this.host.indexKnowledgeArchive(rows, kind);
    this.syncSelectedFromResourceRows('knowledge', rows, kind);
    this.reconcileCommittedResourceRows('knowledge', rows, kind);
    return true;
  }
  private async refreshUnfilteredKnowledgeCache(
    generation: number,
    scope: string,
    target: string,
    kind: string,
    ownAfterSeq: number = -1
  ): Promise<ResourceRow[]> {
    const owner = this.repository;
    const kSeq = ++this.knowledgeCacheSeq;
    this.knowledgeCacheInFlight++;
    this.knowledgeCachePendingSeq = kSeq;
    this.knowledgeCachePendingKind = kind;
    let committed = false;
    try {
      const rows = await this.model.repo().knowledge(kind);
      committed = this.owns(generation, scope, owner) && this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kind, kSeq);
      return committed ? rows : [];
    } catch (error) {
      if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error);
      return [];
    } finally {
      this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
      if (this.knowledgeCachePendingSeq === kSeq) {
        this.knowledgeCachePendingSeq = 0;
        this.knowledgeCachePendingKind = '';
      }
      if (!committed && this.owns(generation, scope, owner) && this.knowledgeCacheRecoveryAfterSeq >= 0 &&
        this.knowledgeCacheRecoveryAfterSeq !== ownAfterSeq) {
        await this.recoverDelegatedKnowledgeCacheIfNeeded(kSeq);
      }
    }
  }
  private async ensurePostMutationKnowledgeCache(
    afterSeq: number,
    mutationEpoch: number,
    startedUnfiltered: boolean,
    generation: number,
    scope: string,
    target: string,
    initialKind: string
  ): Promise<void> {
    const owner = this.repository;
    let kind = initialKind;
    let startedDirect = startedUnfiltered;
    for (let attempt = 0; attempt < 2; attempt++) {
      if (!this.owns(generation, scope, owner) || this.knowledgeMutationEpoch !== mutationEpoch) return;
      const hasCommit = this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind;
      if (hasCommit || this.knowledgeRecoveryAttemptedKinds.has(kind)) return;
      const hasCurrentPending = this.knowledgeCachePendingSeq > afterSeq &&
        this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
        this.knowledgeCachePendingKind === kind;
      const directUnfilteredFailed = startedDirect &&
        this.knowledgeCacheSeq === afterSeq + 1 && !hasCurrentPending;
      if (directUnfilteredFailed) {
        this.knowledgeRecoveryAttemptedKinds.add(kind);
        return;
      }
      if (hasCurrentPending) {
        this.armKnowledgeCacheRecovery(afterSeq, mutationEpoch, generation, scope, target, kind);
        return;
      }
      this.armKnowledgeCacheRecovery(afterSeq, mutationEpoch, generation, scope, target, kind);
      const refreshSeq = this.knowledgeCacheSeq + 1;
      await this.refreshUnfilteredKnowledgeCache(generation, scope, target, kind, afterSeq);
      if (!this.owns(generation, scope, owner) || this.knowledgeMutationEpoch !== mutationEpoch) return;
      if (this.model.knowledgeKind !== kind) {
        const nextKind = this.model.knowledgeKind;
        if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === nextKind) return;
        if (this.knowledgeRecoveryAttemptedKinds.has(nextKind)) return;
        if (this.knowledgeCacheRecoveryAfterSeq === afterSeq &&
          this.knowledgeCacheRecoveryEpoch === mutationEpoch &&
          this.knowledgeCacheRecoveryGen === generation &&
          this.knowledgeCacheRecoveryScope === scope &&
          this.knowledgeCacheRecoveryKind === kind) {
          this.clearKnowledgeCacheRecovery();
        }
        kind = nextKind;
        startedDirect = false;
        continue;
      }
      if (this.knowledgeCacheCommittedSeq > afterSeq && this.knowledgeCacheCommittedKind === kind) return;
      if (this.knowledgeCacheRecoveryAfterSeq !== afterSeq ||
        this.knowledgeCacheRecoveryEpoch !== mutationEpoch ||
        this.knowledgeCacheRecoveryGen !== generation ||
        this.knowledgeCacheRecoveryScope !== scope ||
        this.knowledgeCacheRecoveryKind !== kind) {
        return;
      }
      if (this.knowledgeCacheSeq > refreshSeq) {
        const stillHasCurrentPending = this.knowledgeCachePendingSeq > afterSeq &&
          this.knowledgeCachePendingSeq === this.knowledgeCacheSeq &&
          this.knowledgeCachePendingKind === kind;
        if (!stillHasCurrentPending && !this.knowledgeRecoveryAttemptedKinds.has(kind)) {
          this.knowledgeRecoveryAttemptedKinds.add(kind);
          this.clearKnowledgeCacheRecovery();
          await this.refreshUnfilteredKnowledgeCache(generation, scope, target, kind);
        }
        return;
      }
      this.knowledgeRecoveryAttemptedKinds.add(kind);
      this.clearKnowledgeCacheRecovery();
      return;
    }
  }
  private hasCurrentPendingFilteredRead(
    afterListSeq: number,
    afterRefreshSeq: number,
    isFiltered: boolean,
    kind: string,
    query: string | undefined
  ): boolean {
    const foregroundPending = isFiltered && query !== undefined &&
      this.filteredSearchPendingSeq > afterListSeq &&
      this.filteredSearchPendingSeq === this.resourceListSeq &&
      this.filteredSearchPendingKind === kind &&
      this.filteredSearchPendingQuery === query;
    const backgroundPending = this.committedFilteredRefreshPendingSeq > afterRefreshSeq &&
      this.committedFilteredRefreshPendingSeq === this.committedFilteredRefreshSeq;
    return foregroundPending || backgroundPending;
  }
  private async revalidateCommittedKnowledgeSearch(
    generation: number,
    scope: string,
    target: string,
    ownAfterRefreshSeq: number = -1
  ): Promise<void> {
    const owner = this.repository;
    if (this.committedResourceListKind !== 'knowledge') return;
    const isFiltered = this.committedResourceFiltered;
    const query = isFiltered ? this.committedKnowledgeSearchQuery : undefined;
    if (isFiltered && query === undefined) return;
    const kKind = this.committedKnowledgeKind || this.model.knowledgeKind;
    if (!isFiltered && !kKind) return;
    const epoch = this.committedResourceEpoch;
    const seq = ++this.committedFilteredRefreshSeq;
    this.committedFilteredRefreshInFlight++;
    this.committedFilteredRefreshPendingSeq = seq;
    let committed = false;
    try {
      const rows = isFiltered && query !== undefined
        ? await this.model.repo().knowledge(kKind, query)
        : await this.model.repo().knowledge(kKind);
      if (!this.owns(generation, scope, owner)) return;
      if (this.committedResourceEpoch !== epoch || this.committedFilteredRefreshSeq !== seq) return;
      if (this.committedResourceListKind !== 'knowledge' ||
        this.committedResourceFiltered !== isFiltered ||
        this.committedKnowledgeKind !== kKind ||
        (isFiltered ? this.committedKnowledgeSearchQuery !== query : this.committedKnowledgeSearchQuery !== undefined)) {
        return;
      }
      this.committedFilteredRefreshCommittedSeq = seq;
      this.model.resourceRows = rows;
      if (!isFiltered) this.syncSelectedFromResourceRows('knowledge', rows, kKind);
      committed = true;
      if (this.committedFilteredRecoveryEpoch === epoch &&
        this.committedFilteredRecoveryAfterRefreshSeq >= 0 &&
        seq > this.committedFilteredRecoveryAfterRefreshSeq) {
        this.clearFilteredSearchRecovery();
      }
    } catch (error) {
      if (this.owns(generation, scope, owner) && this.model.target() === target &&
        this.committedResourceEpoch === epoch && this.committedFilteredRefreshSeq === seq) {
        this.host.failure(error as Error);
      }
    } finally {
      this.committedFilteredRefreshInFlight = Math.max(0, this.committedFilteredRefreshInFlight - 1);
      if (this.committedFilteredRefreshPendingSeq === seq) this.committedFilteredRefreshPendingSeq = 0;
      if (!committed && this.owns(generation, scope, owner) && this.committedFilteredRecoveryAfterRefreshSeq >= 0 &&
        this.committedFilteredRecoveryAfterRefreshSeq !== ownAfterRefreshSeq) {
        await this.recoverDelegatedFilteredRefreshIfNeeded(seq);
      }
    }
  }
  private armFilteredSearchRecovery(
    afterSeq: number,
    afterRefreshSeq: number,
    epoch: number,
    isFiltered: boolean,
    generation: number,
    scope: string,
    target: string,
    kind: string,
    query: string | undefined
  ): void {
    if (this.committedFilteredRecoveryAfterRefreshSeq < 0 ||
      this.committedFilteredRecoveryEpoch !== epoch ||
      this.committedFilteredRecoveryGen !== generation ||
      this.committedFilteredRecoveryScope !== scope ||
      afterRefreshSeq >= this.committedFilteredRecoveryAfterRefreshSeq) {
      this.committedFilteredRecoveryAfterSeq = afterSeq;
      this.committedFilteredRecoveryAfterRefreshSeq = afterRefreshSeq;
      this.committedFilteredRecoveryEpoch = epoch;
      this.committedFilteredRecoveryFiltered = isFiltered;
      this.committedFilteredRecoveryGen = generation;
      this.committedFilteredRecoveryScope = scope;
      this.committedFilteredRecoveryTarget = target;
      this.committedFilteredRecoveryKind = kind;
      this.committedFilteredRecoveryQuery = query;
    }
  }
  private clearFilteredSearchRecovery(): void {
    this.committedFilteredRecoveryAfterSeq = -1;
    this.committedFilteredRecoveryAfterRefreshSeq = -1;
    this.committedFilteredRecoveryEpoch = -1;
    this.committedFilteredRecoveryFiltered = false;
    this.committedFilteredRecoveryGen = 0;
    this.committedFilteredRecoveryScope = '';
    this.committedFilteredRecoveryTarget = '';
    this.committedFilteredRecoveryKind = '';
    this.committedFilteredRecoveryQuery = undefined;
  }
  private async tryRecoverDelegatedFilteredSearch(afterSeq: number, afterRefreshSeq: number): Promise<void> {
    const owner = this.repository;
    const epoch = this.committedFilteredRecoveryEpoch;
    const isFiltered = this.committedFilteredRecoveryFiltered;
    const gen = this.committedFilteredRecoveryGen;
    const scope = this.committedFilteredRecoveryScope;
    const target = this.committedFilteredRecoveryTarget;
    const kind = this.committedFilteredRecoveryKind;
    const query = this.committedFilteredRecoveryQuery;
    if (!this.owns(gen, scope, owner) ||
      this.committedResourceEpoch !== epoch ||
      this.committedResourceListKind !== 'knowledge' ||
      this.committedResourceFiltered !== isFiltered ||
      this.committedKnowledgeKind !== kind ||
      (isFiltered ? this.committedKnowledgeSearchQuery !== query : this.committedKnowledgeSearchQuery !== undefined)) {
      this.clearFilteredSearchRecovery();
      return;
    }
    if (this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) {
      this.clearFilteredSearchRecovery();
      return;
    }
    if (this.hasCurrentPendingFilteredRead(afterSeq, afterRefreshSeq, isFiltered, kind, query)) return;
    this.clearFilteredSearchRecovery();
    await this.revalidateCommittedKnowledgeSearch(gen, scope, target);
  }
  private async recoverDelegatedFilteredSearchIfNeeded(failedListSeq: number): Promise<void> {
    const afterSeq = this.committedFilteredRecoveryAfterSeq;
    const afterRefreshSeq = this.committedFilteredRecoveryAfterRefreshSeq;
    if (afterSeq < 0 || afterRefreshSeq < 0 || failedListSeq <= afterSeq) return;
    await this.tryRecoverDelegatedFilteredSearch(afterSeq, afterRefreshSeq);
  }
  private async recoverDelegatedFilteredRefreshIfNeeded(failedRefreshSeq: number): Promise<void> {
    const afterSeq = this.committedFilteredRecoveryAfterSeq;
    const afterRefreshSeq = this.committedFilteredRecoveryAfterRefreshSeq;
    if (afterSeq < 0 || afterRefreshSeq < 0 || failedRefreshSeq <= afterRefreshSeq) return;
    await this.tryRecoverDelegatedFilteredSearch(afterSeq, afterRefreshSeq);
  }
  private async ensurePostMutationFilteredKnowledgeSearch(
    afterListSeq: number,
    afterRefreshSeq: number,
    startEpoch: number,
    startedSameFiltered: boolean,
    mutatedKnowledgeKind: string,
    generation: number,
    scope: string,
    target: string
  ): Promise<void> {
    const owner = this.repository;
    if (!this.owns(generation, scope, owner) ||
      this.committedResourceEpoch !== startEpoch ||
      this.committedResourceListKind !== 'knowledge') {
      return;
    }
    const isFiltered = this.committedResourceFiltered;
    const query = isFiltered ? this.committedKnowledgeSearchQuery : undefined;
    if (isFiltered && query === undefined) return;
    const kind = this.committedKnowledgeKind || this.model.knowledgeKind;
    if (!isFiltered) {
      if (!kind || kind === this.model.knowledgeKind) return;
      if (mutatedKnowledgeKind && mutatedKnowledgeKind !== kind) return;
    }
    if (this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) return;
    const hasCurrentPending = this.hasCurrentPendingFilteredRead(afterListSeq, afterRefreshSeq, isFiltered, kind, query);
    const directFilteredFailed = isFiltered && startedSameFiltered &&
      this.resourceListSeq === afterListSeq + 1 && !hasCurrentPending;
    if (directFilteredFailed) return;
    if (hasCurrentPending) {
      this.armFilteredSearchRecovery(afterListSeq, afterRefreshSeq, startEpoch, isFiltered, generation, scope, target, kind, query);
      return;
    }
    this.armFilteredSearchRecovery(afterListSeq, afterRefreshSeq, startEpoch, isFiltered, generation, scope, target, kind, query);
    const revalSeq = this.committedFilteredRefreshSeq + 1;
    await this.revalidateCommittedKnowledgeSearch(generation, scope, target, afterRefreshSeq);
    if (!this.owns(generation, scope, owner) || this.committedResourceEpoch !== startEpoch ||
      this.committedFilteredRefreshCommittedSeq > afterRefreshSeq) {
      return;
    }
    if (this.committedFilteredRecoveryAfterRefreshSeq !== afterRefreshSeq ||
      this.committedFilteredRecoveryAfterSeq !== afterListSeq ||
      this.committedFilteredRecoveryEpoch !== startEpoch ||
      this.committedFilteredRecoveryFiltered !== isFiltered ||
      this.committedFilteredRecoveryGen !== generation ||
      this.committedFilteredRecoveryScope !== scope ||
      this.committedFilteredRecoveryKind !== kind ||
      this.committedFilteredRecoveryQuery !== query) {
      return;
    }
    if (this.committedFilteredRefreshSeq > revalSeq) {
      if (!this.hasCurrentPendingFilteredRead(afterListSeq, afterRefreshSeq, isFiltered, kind, query)) {
        this.clearFilteredSearchRecovery();
        await this.revalidateCommittedKnowledgeSearch(generation, scope, target);
      }
      return;
    }
    this.clearFilteredSearchRecovery();
  }
  private affectsCommittedKnowledgeView(mutatedKnowledgeKind: string): boolean {
    if (this.committedResourceListKind !== 'knowledge') return false;
    if (this.committedResourceFiltered) return true;
    const committedKind = this.committedKnowledgeKind || this.model.knowledgeKind;
    return !mutatedKnowledgeKind || !committedKind || committedKind === mutatedKnowledgeKind;
  }
  private async reconcileAfterSave(row: ResourceRow, generation: number, scope: string, target: string): Promise<void> {
    const owner = this.repository;
    const selectedSeq = ++this.selectedRefreshSeq;
    const expectedPhoneChange = row.kind === 'todo' ? this.todoRead.change + 1 : (row.kind === 'inbox' ? this.inboxRead.change + 1 : 0);
    const mutatedKnowledgeKind = row.kind === 'knowledge' ? (row.path || '').trim() : '';
    const affectsCommittedKnowledge = row.kind === 'knowledge' && this.affectsCommittedKnowledgeView(mutatedKnowledgeKind);
    let postAckKnowledgeSeq = 0;
    let postAckMutationEpoch = 0;
    let postAckFilteredRefreshSeq = 0;
    if (row.kind === 'knowledge') {
      this.knowledgeCacheSeq++;
      postAckKnowledgeSeq = this.knowledgeCacheSeq;
      postAckMutationEpoch = ++this.knowledgeMutationEpoch;
      this.knowledgeRecoveryAttemptedKinds.clear();
      this.clearKnowledgeCacheRecovery();
      if (affectsCommittedKnowledge) {
        this.committedFilteredRefreshSeq++;
        postAckFilteredRefreshSeq = this.committedFilteredRefreshSeq;
        this.clearFilteredSearchRecovery();
      }
    }
    const postAckListSeq = this.resourceListSeq;
    const postAckCommittedEpoch = this.committedResourceEpoch;
    const postAckKnowledgeKind = this.model.knowledgeKind;
    const startedUnfilteredKnowledge = row.kind === 'knowledge' &&
      (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
      this.activeKnowledgeSearchQuery === undefined;
    const startedSameFilteredKnowledge = row.kind === 'knowledge' &&
      this.committedResourceListKind === 'knowledge' &&
      this.committedResourceFiltered &&
      this.committedKnowledgeSearchQuery !== undefined &&
      (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
      this.model.knowledgeKind === this.committedKnowledgeKind &&
      this.activeKnowledgeSearchQuery === this.committedKnowledgeSearchQuery;
    await this.reconcileActiveResourceAfterMutation(row.kind, generation, scope, target);
    if (!this.owns(generation, scope, owner)) return;
    if (row.kind === 'knowledge') {
      await this.ensurePostMutationKnowledgeCache(
        postAckKnowledgeSeq,
        postAckMutationEpoch,
        startedUnfilteredKnowledge && this.model.knowledgeKind === postAckKnowledgeKind,
        generation,
        scope,
        target,
        this.model.knowledgeKind
      );
      if (affectsCommittedKnowledge && this.owns(generation, scope, owner)) {
        await this.ensurePostMutationFilteredKnowledgeSearch(
          postAckListSeq, postAckFilteredRefreshSeq, postAckCommittedEpoch, startedSameFilteredKnowledge, mutatedKnowledgeKind, generation, scope, target
        );
      }
      return;
    }
    if (row.kind === 'todo' || row.kind === 'inbox') {
      const readState = row.kind === 'todo' ? this.todoRead : this.inboxRead;
      let attempts = 0;
      while (this.owns(generation, scope, owner) && attempts < 3) {
        const currentKey = this.phoneReadKey(generation, scope, readState.change);
        const currentPending = readState.pending !== undefined && readState.pendingKey === currentKey;
        if (readState.change <= expectedPhoneChange || currentPending || readState.snapshot === currentKey) break;
        attempts++;
        const beforeChange = readState.change;
        if (row.kind === 'todo') {
          await this.refreshTodosAfterSupersededMutation(generation, scope, target);
        } else {
          await this.refreshInboxAfterSupersededMutation(generation, scope, target);
        }
        if (readState.change === beforeChange) break;
      }
      if (!this.owns(generation, scope, owner)) return;
    }
    let refreshed: ResourceRow | undefined;
    if (row.kind === 'todo') {
      refreshed = this.model.todos.find((item: ResourceRow): boolean => item.key() === row.key());
    } else if (row.kind === 'inbox') {
      refreshed = this.model.inbox.find((item: ResourceRow): boolean => item.key() === row.key());
    } else if (this.activeResourceListKind === '' || this.activeResourceListKind === row.kind) {
      refreshed = this.model.resourceRows.find((item: ResourceRow): boolean => item.key() === row.key());
    }
    if (refreshed && this.owns(generation, scope, owner) && this.model.target() === target &&
      this.selectedRefreshSeq === selectedSeq && this.model.selected.key() === row.key()) {
      this.model.selected = refreshed;
    }
  }
  async saveResource(row: ResourceRow, title: string, content: string, done?: boolean): Promise<boolean> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (row.manager !== this.model.profile.manager) return false;
    try {
      const repo = this.model.repo();
      if (row.kind === 'todo' && !row.id && this.personalTodosModuleEnabled()) {
        // A new owner todo edited from the generic resource page is a personal reminder: create
        // through the module collection. The repository's strict route-absence fallback retries
        // the wide /todos create once on an N-1 Hub.
        const body = Wire.payload(['title', 'notes'], [title, content]);
        if (done !== undefined) body['done'] = done;
        const managerHeader = this.model.profile.manager ? { 'X-Persona-Manager': this.model.profile.manager } : undefined;
        await repo.call('/api/v1/modules/personal-todos/items', 'POST', body, '',
          (): boolean => this.owns(generation, scope, owner), false, undefined, false, undefined, managerHeader);
      } else {
        await repo.save(row, title, content, done);
      }
      if (!this.owns(generation, scope, owner)) return false;
      await this.reconcileAfterSave(row, generation, scope, target);
      return this.owns(generation, scope, owner) && this.model.target() === target;
    } catch (error) { if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error); return false; }
  }
  async deleteResource(row: ResourceRow): Promise<boolean> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (row.manager !== this.model.profile.manager) return false;
    try {
      const repo = this.model.repo(); await repo.remove(row);
      if (!this.owns(generation, scope, owner)) return false;
      let needsKnowledgeCacheReplacement = false;
      let needsFilteredSearchReplacement = false;
      let postDeleteKnowledgeSeq = 0;
      let postDeleteMutationEpoch = 0;
      let postDeleteFilteredRefreshSeq = 0;
      const postDeleteListSeq = this.resourceListSeq;
      const postDeleteCommittedEpoch = this.committedResourceEpoch;
      const postDeleteKnowledgeKind = this.model.knowledgeKind;
      const startedUnfilteredKnowledge = row.kind === 'knowledge' &&
        (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
        this.activeKnowledgeSearchQuery === undefined;
      const startedSameFilteredKnowledge = row.kind === 'knowledge' &&
        this.committedResourceListKind === 'knowledge' &&
        this.committedResourceFiltered &&
        this.committedKnowledgeSearchQuery !== undefined &&
        (this.activeResourceListKind === '' || this.activeResourceListKind === 'knowledge') &&
        this.model.knowledgeKind === this.committedKnowledgeKind &&
        this.activeKnowledgeSearchQuery === this.committedKnowledgeSearchQuery;
      const deletedKey = row.key();
      const deletedKnowledgeKind = row.kind === 'knowledge' ? (row.path || '').trim() : '';
      const affectsCommittedKnowledge = row.kind === 'knowledge' && this.affectsCommittedKnowledgeView(deletedKnowledgeKind);
      if (row.kind === 'knowledge') {
        needsKnowledgeCacheReplacement = this.knowledgeCacheInFlight > 0 || this.knowledgeCacheRecoveryAfterSeq >= 0;
        needsFilteredSearchReplacement = affectsCommittedKnowledge &&
          (this.committedFilteredRefreshInFlight > 0 || this.committedFilteredRecoveryAfterSeq >= 0);
        this.knowledgeCacheSeq++;
        postDeleteKnowledgeSeq = this.knowledgeCacheSeq;
        if (needsKnowledgeCacheReplacement) {
          postDeleteMutationEpoch = ++this.knowledgeMutationEpoch;
          this.knowledgeRecoveryAttemptedKinds.clear();
          this.clearKnowledgeCacheRecovery();
        }
        if (affectsCommittedKnowledge) {
          this.committedFilteredRefreshSeq++;
          postDeleteFilteredRefreshSeq = this.committedFilteredRefreshSeq;
          if (needsFilteredSearchReplacement) this.clearFilteredSearchRecovery();
        }
        const cacheMatchesRowKind = !deletedKnowledgeKind || !this.knowledgeCacheCommittedKind ||
          this.knowledgeCacheCommittedKind === deletedKnowledgeKind;
        if (cacheMatchesRowKind) {
          const matchedCachedRow = this.model.knowledge.find((item: ResourceRow): boolean =>
            item.key() === deletedKey && (!deletedKnowledgeKind || !item.path || item.path === deletedKnowledgeKind));
          if (matchedCachedRow) {
            const cachedKind = this.knowledgeCacheCommittedKind || deletedKnowledgeKind ||
              (matchedCachedRow.path || '').trim() || this.model.knowledgeKind;
            this.model.knowledge = this.model.knowledge.filter((item: ResourceRow): boolean =>
              item.key() !== deletedKey || (!!deletedKnowledgeKind && !!item.path && item.path !== deletedKnowledgeKind));
            this.host.indexKnowledgeArchive(this.model.knowledge, cachedKind);
          }
        }
      } else if (row.kind === 'inbox') {
        this.model.inbox = this.model.inbox.filter((item: ResourceRow): boolean => item.key() !== row.key());
      } else if (row.kind === 'todo') {
        this.model.todos = this.model.todos.filter((item: ResourceRow): boolean => item.key() !== row.key());
        this.model.pendingSignalsRev++;
        this.host.refreshMainBackgroundProjection();
      }
      if (this.model.resourceRows.some((item: ResourceRow): boolean =>
        item.kind === row.kind && item.key() === deletedKey &&
        (!deletedKnowledgeKind || !item.path || item.path === deletedKnowledgeKind))) {
        this.model.resourceRows = this.model.resourceRows.filter((item: ResourceRow): boolean =>
          item.kind !== row.kind || item.key() !== deletedKey ||
          (!!deletedKnowledgeKind && !!item.path && item.path !== deletedKnowledgeKind));
      }
      await this.reconcileActiveResourceAfterMutation(row.kind, generation, scope, target);
      if (needsKnowledgeCacheReplacement && this.owns(generation, scope, owner)) {
        await this.ensurePostMutationKnowledgeCache(
          postDeleteKnowledgeSeq,
          postDeleteMutationEpoch,
          startedUnfilteredKnowledge && this.model.knowledgeKind === postDeleteKnowledgeKind,
          generation,
          scope,
          target,
          this.model.knowledgeKind
        );
      }
      if (needsFilteredSearchReplacement && this.owns(generation, scope, owner)) {
        await this.ensurePostMutationFilteredKnowledgeSearch(
          postDeleteListSeq, postDeleteFilteredRefreshSeq, postDeleteCommittedEpoch, startedSameFilteredKnowledge, deletedKnowledgeKind, generation, scope, target
        );
      }
      return this.owns(generation, scope, owner) && this.model.target() === target;
    } catch (error) { if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error); return false; }
  }
  async saveKnowledge(row: ResourceRow, tags: string, importance: string): Promise<boolean> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (row.manager !== this.model.profile.manager) return false;
    try {
      const repo = this.model.repo(); await repo.saveKnowledge(row, tags.split(',').map((value: string): string => value.trim()).filter((value: string): boolean => !!value), importance);
      if (!this.owns(generation, scope, owner)) return false;
      await this.reconcileAfterSave(row, generation, scope, target);
      return this.owns(generation, scope, owner) && this.model.target() === target;
    } catch (error) { if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error); return false; }
  }
  async searchKnowledge(query: string): Promise<void> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), kind = this.model.knowledgeKind;
    const listSeq = ++this.resourceListSeq;
    const isUnfiltered = !query.trim();
    const kSeq = isUnfiltered ? ++this.knowledgeCacheSeq : 0;
    this.activeResourceListKind = 'knowledge';
    this.activeKnowledgeSearchQuery = isUnfiltered ? undefined : query;
    if (isUnfiltered) {
      this.knowledgeCacheInFlight++;
      this.knowledgeCachePendingSeq = kSeq;
      this.knowledgeCachePendingKind = kind;
    } else {
      this.filteredSearchPendingSeq = listSeq;
      this.filteredSearchPendingKind = kind;
      this.filteredSearchPendingQuery = query;
    }
    let committed = false;
    try {
      const repo = this.model.repo(), rows = await repo.knowledge(kind, query);
      if (isUnfiltered) {
        committed = this.owns(generation, scope, owner) && this.commitUnfilteredKnowledgeSnapshot(rows, generation, scope, kind, kSeq);
      }
      if (this.owns(generation, scope, owner) && this.model.knowledgeKind === kind && this.resourceListSeq === listSeq) {
        this.commitResourceRows(rows, 'knowledge', !isUnfiltered, kind, isUnfiltered ? undefined : query);
        if (!isUnfiltered) committed = true;
      }
    } catch (error) {
      if (this.owns(generation, scope, owner) && this.model.knowledgeKind === kind && this.resourceListSeq === listSeq) this.host.failure(error as Error);
    } finally {
      if (isUnfiltered) {
        this.knowledgeCacheInFlight = Math.max(0, this.knowledgeCacheInFlight - 1);
        if (this.knowledgeCachePendingSeq === kSeq) {
          this.knowledgeCachePendingSeq = 0;
          this.knowledgeCachePendingKind = '';
        }
      } else if (this.filteredSearchPendingSeq === listSeq) {
        this.filteredSearchPendingSeq = 0;
        this.filteredSearchPendingKind = '';
        this.filteredSearchPendingQuery = '';
      }
      if (this.owns(generation, scope, owner) && this.resourceListSeq === listSeq && this.resourceListBusy) {
        this.resourceListBusy = false;
        this.model.busy = false;
      }
      if (!committed && this.owns(generation, scope, owner)) {
        if (isUnfiltered) {
          await this.recoverDelegatedKnowledgeCacheIfNeeded(kSeq);
        } else {
          await this.recoverDelegatedFilteredSearchIfNeeded(listSeq);
        }
      }
    }
  }
  private applyAcknowledgedInboxRow(row: ResourceRow, next: ResourceRow, target: string): void {
    this.selectedRefreshSeq++;
    const key = row.key();
    if (this.model.target() === target && this.model.selected.key() === key) this.model.selected = next;
    let matched = false;
    const updatedInbox = this.model.inbox.map((item: ResourceRow): ResourceRow => {
      if (item.key() === key) {
        matched = true;
        return next;
      }
      return item;
    });
    if (matched) {
      this.model.inbox = updatedInbox;
      this.reconcileCommittedResourceRows('inbox', this.model.inbox);
    } else if (this.model.resourceRows.some((item: ResourceRow): boolean => item.kind === 'inbox' && item.key() === key)) {
      this.model.resourceRows = this.model.resourceRows.map((item: ResourceRow): ResourceRow => item.kind === 'inbox' && item.key() === key ? next : item);
    }
  }
  async replyTo(row: ResourceRow, text: string): Promise<boolean> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (row.manager !== this.model.profile.manager) return false;
    try {
      const repo = this.model.repo(), next = await repo.reply(row, text, util.generateRandomUUID());
      if (!this.owns(generation, scope, owner)) return false;
      this.applyAcknowledgedInboxRow(row, next, target);
      await this.reconcileActiveResourceAfterMutation('inbox', generation, scope, target);
      return this.owns(generation, scope, owner);
    } catch (error) { if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error); return false; }
  }
  async processInbox(row: ResourceRow): Promise<void> {
    const owner = this.repository;
    const generation = this.model.connectionGeneration(), scope = this.model.scope(), target = this.model.target();
    if (row.manager !== this.model.profile.manager) return;
    try {
      const repo = this.model.repo(), next = await repo.processInbox(row);
      if (!this.owns(generation, scope, owner)) return;
      this.applyAcknowledgedInboxRow(row, next, target);
      await this.reconcileActiveResourceAfterMutation('inbox', generation, scope, target);
    } catch (error) { if (this.owns(generation, scope, owner) && this.model.target() === target) this.host.failure(error as Error); }
  }

  reset(): void {
    this.todoCreatingKeys = new Set<string>();
    this.activeResourceListKind = '';
    this.committedResourceListKind = '';
    this.committedResourceFiltered = false;
    this.committedKnowledgeKind = '';
    this.committedKnowledgeSearchQuery = undefined;
    this.committedResourceEpoch++;
    this.committedFilteredRefreshSeq++;
    this.committedFilteredRefreshCommittedSeq = 0;
    this.committedFilteredRefreshPendingSeq = 0;
    this.filteredSearchPendingSeq = 0;
    this.filteredSearchPendingKind = '';
    this.filteredSearchPendingQuery = '';
    this.clearFilteredSearchRecovery();
    this.activeKnowledgeSearchQuery = undefined;
    this.resourceListSeq++;
    this.knowledgeCacheSeq++;
    this.knowledgeMutationEpoch++;
    this.knowledgeRecoveryAttemptedKinds.clear();
    this.knowledgeCacheCommittedSeq = 0;
    this.knowledgeCacheCommittedKind = '';
    this.knowledgeCachePendingSeq = 0;
    this.knowledgeCachePendingKind = '';
    this.clearKnowledgeCacheRecovery();
    this.selectedRefreshSeq++;
    if (this.resourceListBusy) {
      this.resourceListBusy = false;
      this.model.busy = false;
    }
  }
}
