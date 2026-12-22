import { HttpFailure } from '../platform/HubTransport';
import {
  CONVERSATION_TOPICS_FEATURE,
  computeTopicsBadge,
  emptyTopicLabels,
  encodeTopicSegment,
  groupConversationTopics,
  hasSubstantiveTopicsPresence,
  normalizeTopicResolutionNote,
  parseConversationTopicsRead,
  validTopicResolutionNote
} from '../core/ConversationTopics';
import type {
  ConversationTopic,
  ConversationTopicBoard,
  ConversationTopicLabels,
  ConversationTopicsBadge,
  ConversationTopicsRead,
  GroupedConversationTopics
} from '../core/ConversationTopics';
import { ClientModel } from './ClientModel';
import { Wire } from './Wire';

export type ConversationTopicsCellState =
  | 'idle'
  | 'loading'
  | 'hidden'
  | 'empty'
  | 'ready'
  | 'unavailable'
  | 'unknown';

interface TopicPatchPayload {
  status?: string;
  resolution?: string;
  deleted?: boolean;
}

@ObservedV2
export class ConversationTopicsCell {
  @Trace state: ConversationTopicsCellState = 'idle';
  @Trace board: ConversationTopicBoard | null = null;
  @Trace labels: ConversationTopicLabels = emptyTopicLabels();
  @Trace refreshing: boolean = false;
  @Trace mutating: boolean = false;
  @Trace actionError: string = '';
  @Trace badge: ConversationTopicsBadge = { shown: false, needsAction: 0, total: 0 };
  @Trace grouped: GroupedConversationTopics = { needsAction: [], handedOff: [], resolved: [], other: [] };

  applyRead(read: ConversationTopicsRead, preservingActionError: boolean = false): void {
    const hasBoard = (this.state === 'ready' || this.state === 'empty') && this.board !== null;
    const nextActionError = preservingActionError && hasBoard ? this.actionError : '';
    if (read.capability !== 'available' || !read.board) {
      const msg = read.labels.unavailable.trim();
      this.setState('unavailable', null, read.labels, false, false, msg);
      return;
    }
    if (hasSubstantiveTopicsPresence(read.board)) {
      this.setState('ready', read.board, read.labels, false, false, nextActionError);
    } else {
      this.setState('empty', read.board, read.labels, false, false, nextActionError);
    }
  }

  setState(
    nextState: ConversationTopicsCellState,
    nextBoard: ConversationTopicBoard | null = this.board,
    nextLabels: ConversationTopicLabels = this.labels,
    nextRefreshing: boolean = false,
    nextMutating: boolean = false,
    nextActionError: string = ''
  ): void {
    this.state = nextState;
    this.board = nextBoard;
    this.labels = nextLabels;
    this.refreshing = nextRefreshing;
    this.mutating = nextMutating;
    this.actionError = nextActionError;
    if (nextState === 'ready' && nextBoard) {
      this.badge = computeTopicsBadge(nextBoard, true);
      this.grouped = groupConversationTopics(nextBoard.topics);
    } else {
      this.badge = { shown: false, needsAction: 0, total: 0 };
      this.grouped = { needsAction: [], handedOff: [], resolved: [], other: [] };
    }
  }

  currentVersion(): number | null {
    if ((this.state === 'ready' || this.state === 'empty') && this.board) {
      return this.board.version;
    }
    return null;
  }
}

export class ConversationTopicsStore {
  private static readonly maxEntries: number = 32;
  private cells: Map<string, ConversationTopicsCell> = new Map();
  private order: string[] = [];
  private inflightEpoch: Map<string, number> = new Map();
  private mutationEpoch: Map<string, number> = new Map();
  private activeMutations: Map<string, number> = new Map();
  private pendingInvalidateVersion: Map<string, number> = new Map();

  private scopeKey(group: string, conversationId: string): string {
    return JSON.stringify([group, conversationId]);
  }

  private touch(key: string): void {
    const idx = this.order.indexOf(key);
    if (idx >= 0) this.order.splice(idx, 1);
    this.order.push(key);
  }

  private evictIfNeeded(): void {
    while (this.order.length > ConversationTopicsStore.maxEntries) {
      const oldest = this.order.shift() || '';
      if (!oldest) continue;
      this.inflightEpoch.delete(oldest);
      this.mutationEpoch.delete(oldest);
      this.activeMutations.delete(oldest);
      this.pendingInvalidateVersion.delete(oldest);
      this.cells.delete(oldest);
    }
  }

  cell(group: string, conversationId: string): ConversationTopicsCell {
    const key = this.scopeKey(group, conversationId);
    this.touch(key);
    const existing = this.cells.get(key);
    if (existing) return existing;
    const created = new ConversationTopicsCell();
    this.cells.set(key, created);
    this.evictIfNeeded();
    return created;
  }

  private nextEpoch(key: string): number {
    const next = (this.inflightEpoch.get(key) || 0) + 1;
    this.inflightEpoch.set(key, next);
    return next;
  }

  private nextMutationEpoch(key: string): number {
    const next = (this.mutationEpoch.get(key) || 0) + 1;
    this.mutationEpoch.set(key, next);
    return next;
  }

  private beginMutation(key: string): number {
    this.nextEpoch(key);
    this.activeMutations.set(key, (this.activeMutations.get(key) || 0) + 1);
    return this.nextMutationEpoch(key);
  }

  private endMutation(model: ClientModel, conversationId: string, key: string, cell: ConversationTopicsCell): void {
    const remaining = Math.max(0, (this.activeMutations.get(key) || 1) - 1);
    if (remaining === 0) {
      this.activeMutations.delete(key);
      const pendingVersion = this.pendingInvalidateVersion.get(key);
      if (pendingVersion !== undefined) {
        this.pendingInvalidateVersion.delete(key);
        const current = cell.currentVersion();
        if (current === null || pendingVersion <= 0 || current < pendingVersion) {
          void this.load(model, conversationId, true);
        }
      }
    } else {
      this.activeMutations.set(key, remaining);
    }
  }

  private canApply(
    model: ClientModel,
    generation: number,
    scope: string,
    key: string,
    epoch: number
  ): boolean {
    if (!model.owns(generation, scope)) return false;
    return this.inflightEpoch.get(key) === epoch;
  }

  private canApplyMutation(
    model: ClientModel,
    generation: number,
    scope: string,
    key: string,
    mutEpoch: number
  ): boolean {
    if (!model.owns(generation, scope)) return false;
    return this.mutationEpoch.get(key) === mutEpoch;
  }

  private isBoardCell(cell: ConversationTopicsCell): boolean {
    return (cell.state === 'ready' || cell.state === 'empty') && cell.board !== null;
  }

  private supportsTopics(model: ClientModel): boolean {
    return model.demo || model.features.includes(CONVERSATION_TOPICS_FEATURE);
  }

  async load(model: ClientModel, conversationId: string, silent: boolean = false): Promise<void> {
    const group = model.profile.id || (model.demo ? 'demo' : '');
    if (!conversationId) return;
    const cell = this.cell(group, conversationId);
    if (!this.supportsTopics(model)) {
      cell.setState('unavailable', null, emptyTopicLabels(), false, false, '');
      return;
    }
    if (!model.connected && !model.demo) {
      cell.setState('unavailable', null, emptyTopicLabels(), false, false, '');
      return;
    }
    const key = this.scopeKey(group, conversationId);
    const epoch = this.nextEpoch(key);
    const generation = model.connectionGeneration();
    const scope = model.scope();

    if (!silent && cell.state !== 'ready') {
      cell.setState('loading', null, cell.labels, false, false, '');
    }

    try {
      const repo = model.repo();
      const raw = await repo.call('/api/v1/assistant/conversations/' + encodeTopicSegment(conversationId) + '/topics');
      if (!this.canApply(model, generation, scope, key, epoch)) return;
      const read = parseConversationTopicsRead(raw);
      cell.applyRead(read, silent);
    } catch (error) {
      if (!this.canApply(model, generation, scope, key, epoch)) return;
      if (error instanceof HttpFailure) {
        if (error.status === 404 && error.code === 'conversation_topics_not_found') {
          cell.setState('hidden', null, cell.labels, false, false, '');
          return;
        }
        if (error.status === 503 || error.status === 404) {
          cell.setState('unavailable', null, emptyTopicLabels(), false, false, '');
          return;
        }
      }
      const message = error instanceof Error ? error.message : 'failed';
      if (cell.state === 'ready' && silent && cell.board) {
        cell.setState('ready', cell.board, cell.labels, false, false, message);
      } else {
        cell.setState('unknown', null, cell.labels, false, false, message);
      }
    }
  }

  invalidate(model: ClientModel, conversationId: string, version: number): void {
    const group = model.profile.id || (model.demo ? 'demo' : '');
    const key = this.scopeKey(group, conversationId);
    const cell = this.cells.get(key);
    if (!cell) return;
    if ((this.activeMutations.get(key) || 0) > 0) {
      const prev = this.pendingInvalidateVersion.get(key) || 0;
      this.pendingInvalidateVersion.set(key, version > prev ? version : prev);
      return;
    }
    const current = cell.currentVersion();
    if (current !== null && version > 0 && current >= version && !(cell.state === 'ready' && cell.refreshing)) {
      return;
    }
    void this.load(model, conversationId, true);
  }

  reconnect(model: ClientModel): void {
    const group = model.profile.id || (model.demo ? 'demo' : '');
    this.cells.forEach((cell: ConversationTopicsCell, key: string) => {
      let parsedGroup = '';
      let conversationId = '';
      try {
        const tuple = JSON.parse(key) as string[];
        parsedGroup = tuple[0] || '';
        conversationId = tuple[1] || '';
      } catch (_) {}
      if (parsedGroup !== group || !conversationId) return;
      if (!this.supportsTopics(model)) {
        cell.setState('unavailable', null, emptyTopicLabels(), false, false, '');
        return;
      }
      void this.load(model, conversationId, true);
    });
  }

  async refresh(model: ClientModel, conversationId: string): Promise<void> {
    if (!conversationId || (!model.connected && !model.demo)) return;
    const group = model.profile.id || (model.demo ? 'demo' : '');
    const cell = this.cell(group, conversationId);
    const key = this.scopeKey(group, conversationId);
    const mutEpoch = this.beginMutation(key);
    const generation = model.connectionGeneration();
    const scope = model.scope();

    if (this.isBoardCell(cell)) {
      cell.setState(cell.state, cell.board, cell.labels, true, cell.mutating, '');
    }
    let shouldReload = false;
    try {
      const repo = model.repo();
      await repo.call(
        '/api/v1/assistant/conversations/' + encodeTopicSegment(conversationId) + '/topics/refresh',
        'POST',
        {}
      );
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return;
      this.nextEpoch(key);
      shouldReload = true;
    } catch (error) {
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return;
      this.handleMutationError(model, conversationId, cell, error as Error);
    } finally {
      this.endMutation(model, conversationId, key, cell);
    }
    if (shouldReload) {
      await this.load(model, conversationId, true);
    }
  }

  async addTopic(
    model: ClientModel,
    conversationId: string,
    title: string,
    resolved: boolean,
    resolution: string
  ): Promise<boolean> {
    const trimmedTitle = title.trim();
    const trimmedResolution = normalizeTopicResolutionNote(resolution);
    if (!trimmedTitle || (!model.connected && !model.demo)) return false;
    const group = model.profile.id || (model.demo ? 'demo' : '');
    const cell = this.cell(group, conversationId);
    if (resolved && !validTopicResolutionNote(trimmedResolution)) {
      if (this.isBoardCell(cell)) {
        cell.setState(cell.state, cell.board, cell.labels, cell.refreshing, false, 'topics_resolve_note_required');
      }
      return false;
    }
    const version = cell.currentVersion();
    if (version === null) return false;
    const key = this.scopeKey(group, conversationId);
    const mutEpoch = this.beginMutation(key);
    const generation = model.connectionGeneration();
    const scope = model.scope();

    if (this.isBoardCell(cell)) {
      cell.setState(cell.state, cell.board, cell.labels, cell.refreshing, true, '');
    }
    try {
      const keys: string[] = ['expected_version', 'title', 'status'];
      const vals: Object[] = [version, trimmedTitle, resolved ? 'resolved' : 'needs_action'];
      if (trimmedResolution) {
        keys.push('resolution');
        vals.push(trimmedResolution);
      }
      const raw = await model.repo().call(
        '/api/v1/assistant/conversations/' + encodeTopicSegment(conversationId) + '/topics/items',
        'POST',
        Wire.payload(keys, vals)
      );
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return false;
      this.nextEpoch(key);
      cell.applyRead(parseConversationTopicsRead(raw));
      return true;
    } catch (error) {
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return false;
      this.handleMutationError(model, conversationId, cell, error as Error);
      return false;
    } finally {
      this.endMutation(model, conversationId, key, cell);
    }
  }

  async resolveTopic(
    model: ClientModel,
    conversationId: string,
    topic: ConversationTopic,
    resolution: string
  ): Promise<boolean> {
    const trimmed = normalizeTopicResolutionNote(resolution);
    const group = model.profile.id || (model.demo ? 'demo' : '');
    if (!validTopicResolutionNote(trimmed)) {
      if (conversationId) {
        const cell = this.cell(group, conversationId);
        if (this.isBoardCell(cell)) {
          cell.setState(cell.state, cell.board, cell.labels, cell.refreshing, false, 'topics_resolve_note_required');
        }
      }
      return false;
    }
    const patch: TopicPatchPayload = {
      status: 'resolved',
      resolution: trimmed
    };
    return this.patchTopic(model, conversationId, topic.id, patch);
  }

  async reopenTopic(
    model: ClientModel,
    conversationId: string,
    topic: ConversationTopic
  ): Promise<boolean> {
    const patch: TopicPatchPayload = {
      status: 'needs_action'
    };
    return this.patchTopic(model, conversationId, topic.id, patch);
  }

  async deleteTopic(
    model: ClientModel,
    conversationId: string,
    topic: ConversationTopic
  ): Promise<boolean> {
    const patch: TopicPatchPayload = {
      deleted: true
    };
    return this.patchTopic(model, conversationId, topic.id, patch);
  }

  dismissError(group: string, conversationId: string): void {
    const cell = this.cell(group, conversationId);
    if (this.isBoardCell(cell)) {
      cell.setState(cell.state, cell.board, cell.labels, cell.refreshing, cell.mutating, '');
    }
  }

  forgetHub(group: string): void {
    const nextOrder: string[] = [];
    for (const key of this.order) {
      let parsedGroup = '';
      try {
        const tuple = JSON.parse(key) as string[];
        parsedGroup = tuple[0] || '';
      } catch (_) {}
      if (parsedGroup === group) {
        this.inflightEpoch.delete(key);
        this.mutationEpoch.delete(key);
        this.activeMutations.delete(key);
        this.pendingInvalidateVersion.delete(key);
        this.cells.delete(key);
      } else {
        nextOrder.push(key);
      }
    }
    this.order = nextOrder;
  }

  forget(): void {
    this.inflightEpoch.clear();
    this.mutationEpoch.clear();
    this.activeMutations.clear();
    this.pendingInvalidateVersion.clear();
    this.cells.clear();
    this.order = [];
  }

  private async patchTopic(
    model: ClientModel,
    conversationId: string,
    itemId: string,
    patch: TopicPatchPayload
  ): Promise<boolean> {
    if (!conversationId || !itemId || (!model.connected && !model.demo)) return false;
    const group = model.profile.id || (model.demo ? 'demo' : '');
    const cell = this.cell(group, conversationId);
    const version = cell.currentVersion() ?? 0;
    const key = this.scopeKey(group, conversationId);
    const mutEpoch = this.beginMutation(key);
    const generation = model.connectionGeneration();
    const scope = model.scope();

    if (this.isBoardCell(cell)) {
      cell.setState(cell.state, cell.board, cell.labels, cell.refreshing, true, '');
    }
    const keys: string[] = ['expected_version'];
    const vals: Object[] = [version];
    if (patch.status !== undefined) { keys.push('status'); vals.push(patch.status); }
    if (patch.resolution !== undefined) { keys.push('resolution'); vals.push(patch.resolution); }
    if (patch.deleted !== undefined) { keys.push('deleted'); vals.push(patch.deleted); }

    try {
      const raw = await model.repo().call(
        '/api/v1/assistant/conversations/' + encodeTopicSegment(conversationId) + '/topics/items/' + encodeTopicSegment(itemId),
        'PATCH',
        Wire.payload(keys, vals)
      );
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return false;
      this.nextEpoch(key);
      cell.applyRead(parseConversationTopicsRead(raw));
      return true;
    } catch (error) {
      if (!this.canApplyMutation(model, generation, scope, key, mutEpoch)) return false;
      this.handleMutationError(model, conversationId, cell, error as Error);
      return false;
    } finally {
      this.endMutation(model, conversationId, key, cell);
    }
  }

  private handleMutationError(
    model: ClientModel,
    conversationId: string,
    cell: ConversationTopicsCell,
    error: Error
  ): void {
    if (error instanceof HttpFailure && error.status === 404 && error.message === 'conversation_topics_not_found') {
      cell.setState('hidden', null, cell.labels, false, false, '');
      return;
    }
    const isConflict = error instanceof HttpFailure && error.message === 'conversation_topics_conflict';
    const serverMsg = error instanceof HttpFailure ? (error.userMessage || error.message) : error.message;
    const message = isConflict
      ? 'conversation_topics_conflict'
      : (serverMsg || 'failed');
    if (this.isBoardCell(cell)) {
      cell.setState(cell.state, cell.board, cell.labels, false, false, message);
    }
    if (isConflict) {
      void this.load(model, conversationId, true);
    }
  }
}

export const conversationTopicsStore: ConversationTopicsStore = new ConversationTopicsStore();
