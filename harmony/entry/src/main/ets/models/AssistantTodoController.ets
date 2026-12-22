import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { AssistantFeedHost } from './AssistantFeedActions';
import type { AssistantFeedModel, DecisionBlockerState, DecisionImageFetchResult,
  FeedAcceptVerificationItem, FeedAcceptVerificationResult, FeedAcceptVerificationsReply } from './AssistantFeed';
import { feedSnapshot, hasId, replaceStringMap, segment, timestamp } from './AssistantFeedActions';
import { SnapshotIndexCache } from '../core/ChatDiagnostics';
import { isPermanentDecisionEvidenceStatus } from '../core/DecisionEvidenceState';
import { receiptWireState } from './AssistantReceipt';
import { Wire, ResourceRow } from './Wire';

interface TodoReceipts {
  byId: Map<string, Record<string, Object>>;
  latestId: string;
  latestAt: number;
  otherAt: number;
}

export class AssistantTodoController {
  private readonly model: AssistantFeedModel;
  private readonly host: AssistantFeedHost;
  private readonly todosByIdCache: SnapshotIndexCache<Record<string, Object>> = new SnapshotIndexCache<Record<string, Object>>();
  private readonly receiptsByTodoCache: WeakMap<readonly Record<string, Object>[], Map<string, TodoReceipts>> =
    new WeakMap<readonly Record<string, Object>[], Map<string, TodoReceipts>>();

  constructor(model: AssistantFeedModel, host: AssistantFeedHost) {
    this.model = model;
    this.host = host;
  }

  private get client(): ClientModel | undefined { return this.host.client(); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get generation(): number { return this.host.generation(); }

  async acceptVerifications(items: readonly FeedAcceptVerificationItem[]): Promise<FeedAcceptVerificationsReply | undefined> {
    const run = this.generation;
    const repository = this.repository, route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);
    if (!repository || !admit() || this.model.acceptingVerifications || !items.length) return undefined;
    const conversation = this.model.conversationId;
    if (!conversation) return undefined;
    this.model.acceptingVerifications = true;
    this.model.acceptAllError = '';
    try {
      // Wave 1 (#34278): S1 dual-registers this batch route at /tasks/accept-verifications;
      // HubRepository retries /todos on a verified pre-handler absence for N-1 Hubs.
      const path = this.host.ownerPath('/api/v1/tasks/accept-verifications');
      const wireItems: Record<string, Object>[] = [];
      for (const item of items.slice(0, 50)) {
        const entry = Wire.payload(['todo_id'], [item.todo_id]);
        if (item.asked_at) entry['asked_at'] = item.asked_at;
        wireItems.push(entry);
      }
      const body = Wire.payload(['conversation', 'items'], [conversation, wireItems]);
      const headers: Record<string, string> = {};
      if (this.model.owner) headers['X-Persona-Manager'] = this.model.owner;
      const raw = await repository.call(
        path, 'POST', body, '', admit, false, undefined, false, undefined, headers
      );
      if (!this.host.current(run)) return undefined;
      const parsedResults: FeedAcceptVerificationResult[] = [];
      let detailCode = '';
      for (const rec of Wire.rows(raw, 'results')) {
        const todoId = Wire.text(rec, 'todo_id');
        if (!todoId) continue;
        const resultKind = Wire.text(rec, 'result', 'failed');
        const resultCode = Wire.text(rec, 'code');
        if (!detailCode && (resultKind === 'skipped' || resultKind === 'failed') && resultCode) {
          detailCode = resultCode;
        }
        parsedResults.push({
          todo_id: todoId,
          result: resultKind,
          code: resultCode || undefined,
          error: Wire.text(rec, 'error') || undefined
        });
      }
      const reply: FeedAcceptVerificationsReply = {
        results: parsedResults,
        accepted: Wire.number(raw, 'accepted', 0),
        handled: Wire.number(raw, 'handled', 0),
        skipped: Wire.number(raw, 'skipped', 0),
        failed: Wire.number(raw, 'failed', 0),
        detailCode: detailCode || undefined
      };
      await this.host.refreshTodos(run);
      return this.host.current(run) ? reply : undefined;
    } catch (error) {
      if (!this.host.current(run)) return undefined;
      const data = error as Object as Record<string, Object>;
      const code = typeof data['code'] === 'string' ? data['code'] as string : '';
      this.model.acceptAllError = code || this.host.errorKey(error as Error);
      throw error as Error;
    } finally {
      if (this.host.current(run)) this.model.acceptingVerifications = false;
    }
  }

  /** Returns the same lead Agent order used by the task receipt on iOS. */
  receiptLeadAgent(todoId: string): Record<string, Object> {
    const todo = this.todo(todoId);
    let selected: Record<string, Object> = {};
    let bestPriority = Number.MAX_SAFE_INTEGER;
    let bestUpdated = 0;
    Wire.rows(todo, 'agents').filter((agent: Record<string, Object>): boolean => !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at'))
      .forEach((agent: Record<string, Object>): void => {
        const machineId = Wire.text(agent, 'machine_id'), sessionId = Wire.text(agent, 'session_id');
        if (!machineId || !sessionId) return;
        const listed = this.client?.sessions.find((candidate: ResourceRow): boolean => candidate.manager === this.model.owner &&
          candidate.machine === machineId && (candidate.session || candidate.id) === sessionId);
        if (!listed) return;
        const data = listed.data();
        const state = listed.state || Wire.text(data, 'state', Wire.text(data, 'status'));
        if (!Wire.text(data, 'state') && !Wire.text(data, 'status') && listed.state) data['state'] = listed.state;
        const priority = state === 'needs_you' ? 0 : state === 'unread' ? 1 : state === 'working' ? 2 :
          ['waiting', 'starting', 'not_started'].includes(state) ? 3 : state === 'idle' ? 4 : state === 'unknown' ? 5 : 6;
        const parsedUpdated = Date.parse(Wire.text(data, 'updated_at', Wire.text(agent, 'updated_at')));
        const updatedAt = Number.isFinite(parsedUpdated) ? parsedUpdated : 0;
        if (priority < bestPriority || priority === bestPriority && updatedAt > bestUpdated) {
          bestPriority = priority;
          bestUpdated = updatedAt;
          selected = data;
        }
      });
    return selected;
  }

  private receiptForRecovery(receiptId: string, todoId: string): Record<string, Object> {
    if (!receiptId || !todoId) return {};
    const receipts = this.receiptsForTodo(todoId);
    const item = receipts?.byId.get(receiptId);
    if (!receipts || !item) return {};
    if (!this.receiptRecoveryResolution(item)) {
      const at = timestamp(Wire.text(item, 'at'));
      const latestOther = receipts.latestId === receiptId ? receipts.otherAt : receipts.latestAt;
      if (latestOther >= at) return {};
      if (Wire.rows(this.todo(todoId), 'agents').some((agent: Record<string, Object>): boolean => !Wire.text(agent, 'released_at') && !Wire.text(agent, 'dismissed_at') && timestamp(Wire.text(agent, 'linked_at')) > at)) return {};
    }
    return item;
  }

  private receiptRecoveryResolution(item: Record<string, Object>): string {
    return Wire.text(Wire.object(item, 'body'), 'resolution');
  }

  private receiptRecoveryState(item: Record<string, Object>): string {
    return receiptWireState(item);
  }

  private receiptRecoverySnapshot(item: Record<string, Object>): string {
    const snapshot: Record<string, Object> = Wire.payload(
      ['id', 'kind', 'ref', 'conversation', 'manager', 'state', 'resolution'],
      [
        Wire.text(item, 'id'),
        Wire.text(item, 'kind'),
        Wire.text(item, 'ref'),
        Wire.text(item, 'conversation', this.model.conversationId),
        Wire.text(item, 'manager', this.model.owner),
        this.receiptRecoveryState(item),
        this.receiptRecoveryResolution(item)
      ]
    );
    return feedSnapshot(snapshot);
  }

  canRetryReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    const item = this.receiptForRecovery(receiptId, todoId), todo = this.todo(todoId);
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    return this.host.current(this.generation) && this.host.routeAdmitted() && this.client?.canApprove() === true && !!todoId &&
      this.receiptRecoveryState(item) === 'failed' && Object.keys(todo).length > 0 &&
      Wire.text(todo, 'manager', this.model.owner) === this.model.owner && Wire.text(todo, 'origin') === this.model.conversationId &&
      !!Wire.text(todo, 'plan_id') && !!Wire.text(todo, 'done_at') && !!Wire.text(todo, 'start_error') &&
      (allowBusy || !hasId(this.model.busyKeys, 'todo:' + todoId)) && (allowBusy || !this.host.blocked(path));
  }

  canContinueReceipt(receiptId: string, todoId: string, allowBusy: boolean = false): boolean {
    const item = this.receiptForRecovery(receiptId, todoId), resolution = this.receiptRecoveryResolution(item), todo = this.todo(todoId);
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    if (!this.host.current(this.generation) || !this.host.routeAdmitted() || !this.client?.canApprove() || !todoId ||
      this.receiptRecoveryState(item) !== 'interrupted' || !['', 'pending'].includes(resolution) ||
      !Object.keys(todo).length || Wire.text(todo, 'manager', this.model.owner) !== this.model.owner ||
      Wire.text(todo, 'origin') !== this.model.conversationId || !Wire.text(todo, 'plan_id') || Wire.text(todo, 'done_at') ||
      !allowBusy && (hasId(this.model.busyKeys, 'todo:' + todoId) || this.host.blocked(path))) return false;
    const lead = this.receiptLeadAgent(todoId), state = Wire.text(lead, 'state', Wire.text(lead, 'status'));
    const error = Wire.text(lead, 'turn_error');
    if (!error || !['idle', 'unread'].includes(state)) return false;
    const work = Wire.object(lead, 'work');
    if (Wire.bool(work, 'deferred')) return false;
    const autoContinues = Wire.bool(lead, 'turn_error_resumes') ||
      Wire.text(work, 'phase') === 'blocked' && !!Wire.text(work, 'resets_at') && !!Wire.text(work, 'wake_at');
    const resetAtValue = Wire.text(lead, 'turn_error_resets_at') || Wire.text(work, 'resets_at');
    const resetAt = Date.parse(resetAtValue);
    const usageLimited = Wire.text(lead, 'turn_error_kind') === 'usage_limit' && !!error &&
      ['idle', 'unread'].includes(state) && (!Number.isFinite(resetAt) || Date.now() <= resetAt + 10 * 60 * 1000);
    // Match the receipt model: an automatic usage-limit continuation blocks a manual action only while the
    // limit is active. Expired limits are interrupted again; an unknown reset time remains limited.
    return !(usageLimited && autoContinues);
  }

  async retryReceipt(receiptId: string, todoId: string, action: string): Promise<boolean> {
    if (action !== 'retry' && action !== 'continue') return false;
    if (action === 'retry' ? !this.canRetryReceipt(receiptId, todoId) : !this.canContinueReceipt(receiptId, todoId)) return false;
    const run = this.generation, repository = this.repository;
    const route = this.host.routeSnapshot();
    if (!repository || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    const clickedReceipt = this.receiptForRecovery(receiptId, todoId);
    const clickedReceiptSnapshot = this.receiptRecoverySnapshot(clickedReceipt);
    this.model.error = '';
    // Re-read the clicked card from the authoritative feed before preparing its write. This makes the Hub's
    // resolution (especially `resumed`) part of the user's action even if the view was left open while it changed.
    const located = await this.model.locateItem(receiptId, 'receipt');
    if (!this.host.current(run) || this.repository !== repository || !this.host.routeIsCurrent(route)) return false;
    const freshReceipt = this.receiptForRecovery(receiptId, todoId);
    if (located !== 'found' || !clickedReceiptSnapshot || this.receiptRecoverySnapshot(freshReceipt) !== clickedReceiptSnapshot) {
      this.model.error = 'request_updated';
      return false;
    }
    if (!this.model.todosReady) {
      this.model.error = this.model.todoError || 'failed';
      return false;
    }
    if (action === 'retry' ? !this.canRetryReceipt(receiptId, todoId) : !this.canContinueReceipt(receiptId, todoId)) {
      this.model.error = 'request_updated';
      return false;
    }
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(todoId) + '/retry');
    const todoSnapshot = feedSnapshot(this.todo(todoId));
    const receiptSnapshot = this.receiptRecoverySnapshot(freshReceipt);
    if (!todoSnapshot || !receiptSnapshot) return false;
    const resolution = this.receiptRecoveryResolution(freshReceipt);
    // Busy and the blocked journal row are expected while this write is being journaled. The initial gate above
    // checks for pre-existing rows; this callback checks the captured receipt and todo after journaling.
    const canRecover = (): boolean => action === 'retry' ? this.canRetryReceipt(receiptId, todoId, true) : this.canContinueReceipt(receiptId, todoId, true);
    const admit = (): boolean => {
      const currentReceipt = this.receiptForRecovery(receiptId, todoId);
      return this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route) &&
        this.receiptRecoverySnapshot(currentReceipt) === receiptSnapshot && this.receiptRecoveryResolution(currentReceipt) === resolution &&
        feedSnapshot(this.todo(todoId)) === todoSnapshot && canRecover();
    };
    this.model.error = '';
    this.host.markBusy('todo:' + todoId, true);
    const conversation = this.model.conversationId, owner = this.model.owner;
    const acknowledged = (response: Record<string, Object>): boolean => {
      const todo = Wire.object(response, 'todo');
      return Wire.text(todo, 'id') === todoId && Wire.text(todo, 'origin') === conversation &&
        (!Wire.has(todo, 'manager') || typeof todo['manager'] === 'string' && todo['manager'] === owner);
    };
    try {
      if (!admit()) return false;
      const response = await repository.call(path, 'POST', Wire.payload([], []), '', admit, false, acknowledged);
      if (!this.host.current(run)) return false;
      if (!acknowledged(response)) {
        this.host.markUncertain(path, true);
        await this.model.locateItem(receiptId, 'receipt');
        if (this.host.current(run)) this.model.error = 'result_unknown';
        return false;
      }
      this.host.markUncertain(path, false);
      await this.model.refresh();
      return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      this.model.error = this.host.errorKey(error as Error);
      if (this.model.error === 'result_unknown') {
        this.host.markUncertain(path, true);
        await this.model.locateItem(receiptId, 'receipt');
        if (this.host.current(run)) this.model.error = 'result_unknown';
      }
      if (this.host.current(run) && (this.model.error === 'request_updated' || this.model.error === 'unsupported')) {
        await this.host.refreshTodos(run);
      }
      return false;
    } finally {
      if (this.host.current(run)) this.host.markBusy('todo:' + todoId, false);
    }
  }

  private receiptsForTodo(todoId: string): TodoReceipts | undefined {
    let byTodo = this.receiptsByTodoCache.get(this.model.items);
    if (!byTodo) {
      byTodo = new Map<string, TodoReceipts>();
      for (const item of this.model.items) {
        if (Wire.text(item, 'kind') !== 'receipt') continue;
        const ref = Wire.text(item, 'ref'), id = Wire.text(item, 'id');
        if (!ref) continue;
        const at = timestamp(Wire.text(item, 'at'));
        let group = byTodo.get(ref);
        if (!group) {
          group = { byId: new Map<string, Record<string, Object>>(), latestId: id, latestAt: at, otherAt: -Infinity };
          byTodo.set(ref, group);
        } else if (group.latestId === id) {
          group.latestAt = Math.max(group.latestAt, at);
        } else if (at > group.latestAt) {
          group.otherAt = group.latestAt;
          group.latestId = id;
          group.latestAt = at;
        } else {
          group.otherAt = Math.max(group.otherAt, at);
        }
        // The clicked row is the first matching receipt in scope. Recency compares distinct receipt IDs.
        if (!group.byId.has(id) && Wire.text(item, 'conversation', this.model.conversationId) === this.model.conversationId &&
          Wire.text(item, 'manager', this.model.owner) === this.model.owner) group.byId.set(id, item);
      }
      this.receiptsByTodoCache.set(this.model.items, byTodo);
    }
    return byTodo.get(todoId);
  }

  todo(todoId: string): Record<string, Object> {
    return this.todosByIdCache.get(this.model.todos, todoId, (value: Record<string, Object>): string => Wire.text(value, 'id')) || {};
  }
  taskCardsForConversation(): Record<string, Object>[] {
    const rows: Record<string, Object>[] = [];
    const seen = new Set<string>();
    this.model.taskCards.forEach((card: Record<string, Object>): void => {
      const id = Wire.text(card, 'todo_id');
      if (id && !seen.has(id) && Object.keys(this.todo(id)).length) { rows.push(card); seen.add(id); }
    });
    // Legacy servers may omit task_cards; feed refs and started plan todo ids still identify real tasks.
    this.model.items.forEach((item: Record<string, Object>): void => {
      const kind = Wire.text(item, 'kind');
      if (kind === 'task' || kind === 'receipt' || kind === 'report' || kind === 'review') {
        const id = Wire.text(item, 'ref');
        if (id && !seen.has(id) && Object.keys(this.todo(id)).length) {
          rows.push(Wire.payload(['id', 'todo_id', 'state'], ['todo:' + id, id, 'unknown'])); seen.add(id);
        }
      }
    });
    Object.keys(this.model.plans).forEach((planId: string): void => {
      const plan = Wire.record(this.model.plans[planId]);
      Wire.rows(plan, 'tasks').forEach((task: Record<string, Object>, index: number): void => {
        const id = Wire.text(task, 'todo_id');
        if (id && !seen.has(id) && Object.keys(this.todo(id)).length) {
          rows.push(Wire.payload(['id', 'plan_id', 'index', 'todo_id', 'at', 'updated_at', 'state'],
            ['plan:' + planId + ':' + String(index), planId, index, id, Wire.text(plan, 'created_at'), Wire.text(plan, 'updated_at'), 'unknown']));
          seen.add(id);
        }
      });
    });
    // A task remains in its supervising conversation after its original feed entry is paged out.
    this.model.todos.forEach((todo:Record<string,Object>): void => {
      const id=Wire.text(todo,'id');
      if (id && !seen.has(id) && Wire.text(todo,'origin')===this.model.conversationId && Wire.text(todo,'manager',this.model.owner)===this.model.owner) {
        rows.push(Wire.payload(['id','todo_id','state','at'],['todo:'+id,id,'unknown',Wire.text(todo,'created_at')]));
        seen.add(id);
      }
    });
    return rows.sort((left: Record<string, Object>, right: Record<string, Object>): number => timestamp(Wire.text(left, 'at')) - timestamp(Wire.text(right, 'at')));
  }

  openTodo(id: string): ResourceRow | undefined {
    if (!this.host.current(this.generation)) return undefined;
    const owned = this.todo(id);
    const todo = Object.keys(owned).length
      ? owned
      : (this.model.directoryTodos.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === id) || {});
    if (!Object.keys(todo).length || Wire.text(todo, 'manager', this.model.owner) !== this.model.owner) return undefined;
    const originMatches = Wire.text(todo, 'origin') === this.model.conversationId;
    const supervisor = Wire.text(Wire.object(todo, 'supervision'), 'supervisor');
    const supervisedMatch = Wire.bool(todo, 'supervised') === true && (!supervisor || supervisor === this.model.conversationId);
    const supervisorMatches = supervisor === this.model.conversationId;
    if (!originMatches && !supervisedMatch && !supervisorMatches) return undefined;
    const row = ResourceRow.from(todo, 'todo'); row.manager = this.model.owner; return row;
  }

  /**
   * Opens a covering/superseding task referenced by `covered_by` or `view.line.args.todo_id` (`#25898`).
   * Looks up loaded todos first and falls back to explicit title metadata only when `id` is verified non-empty.
   */
  openCoveringTodo(id: string, fallbackTitle: string = ''): ResourceRow | undefined {
    const cleanId = (id || '').trim();
    if (!cleanId || !this.host.current(this.generation)) return undefined;
    const direct = this.openTodo(cleanId);
    if (direct) return direct;
    const owned = this.todo(cleanId);
    const found = Object.keys(owned).length
      ? owned
      : (this.model.directoryTodos.find((value: Record<string, Object>): boolean => Wire.text(value, 'id') === cleanId) || {});
    if (Object.keys(found).length > 0 && Wire.text(found, 'manager', this.model.owner) === this.model.owner) {
      const row = ResourceRow.from(found, 'todo');
      row.manager = this.model.owner;
      return row;
    }
    if (!fallbackTitle.trim()) return undefined;
    const row = new ResourceRow(cleanId, fallbackTitle.trim(), 'todo');
    row.manager = this.model.owner;
    return row;
  }

  /** Authenticated fetch for sanitized visual-evidence decision images (`#24067`, `#34591`). */
  async fetchDecisionVisualImageResult(todoId: string, imageUrl: string): Promise<DecisionImageFetchResult> {
    const run = this.generation;
    const cleanId = (todoId || '').trim();
    const path = (imageUrl || '').trim();
    // The server now emits /api/v1/tasks/{id}/images/decision- URLs (task_read_detail.go) while
    // older payloads still use /api/v1/todos/{id}/images/decision-; accept both (#34278).
    const expectedPrefixes: string[] = cleanId
      ? [
          '/api/v1/todos/' + segment(cleanId) + '/images/decision-',
          '/api/v1/tasks/' + segment(cleanId) + '/images/decision-'
        ]
      : [];
    let matchedPrefix = '';
    let suffix = '';
    for (const prefix of expectedPrefixes) {
      if (path.startsWith(prefix)) { matchedPrefix = prefix; suffix = path.slice(prefix.length); break; }
    }
    if (!matchedPrefix || !/^[-0-9T:.Z]+$/.test(suffix)) {
      return { status: 400, permanent: true };
    }
    if (!this.host.current(run) || !this.repository) {
      return { status: 0, permanent: false };
    }
    const repository = this.repository;
    const routeSnapshot = this.host.routeSnapshot();
    const route = this.host.ownerPath(path);
    try {
      const response = await repository.transport.requestBytes(route);
      if (!this.host.current(run) || this.repository !== repository || !this.host.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      return { bytes: response.data, status: 200, permanent: false };
    } catch (err) {
      if (!this.host.current(run) || this.repository !== repository || !this.host.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      const status = err && typeof err === 'object' ? Wire.number(err as Object as Record<string, Object>, 'status', 0) : 0;
      return { status, permanent: isPermanentDecisionEvidenceStatus(status) };
    }
  }

  async fetchDecisionVisualImageBytes(todoId: string, imageUrl: string): Promise<ArrayBuffer | undefined> {
    const run = this.generation;
    const res = await this.fetchDecisionVisualImageResult(todoId, imageUrl);
    return this.host.current(run) ? res.bytes : undefined;
  }

  /** Authenticated eager download for inline decision-prose image refs (`#22425`, `#34591`). */
  async fetchDecisionMachineImageResult(machineId: string, filePath: string, cwd: string = '~'): Promise<DecisionImageFetchResult> {
    const run = this.generation;
    const mid = (machineId || '').trim();
    const cleanPath = (filePath || '').trim();
    if (!mid || !cleanPath) return { status: 400, permanent: true };
    if (!this.host.current(run) || !this.repository) return { status: 0, permanent: false };
    const repository = this.repository;
    const routeSnapshot = this.host.routeSnapshot();
    const route = '/api/v1/machines/' + segment(mid) + '/file/download?path=' + segment(cleanPath) + '&cwd=' + segment(cwd || '~');
    try {
      const response = await repository.transport.requestBytes(route);
      if (!this.host.current(run) || this.repository !== repository || !this.host.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      return { bytes: response.data, status: 200, permanent: false };
    } catch (err) {
      if (!this.host.current(run) || this.repository !== repository || !this.host.routeIsCurrent(routeSnapshot)) {
        return { status: 0, permanent: false };
      }
      const status = err && typeof err === 'object' ? Wire.number(err as Object as Record<string, Object>, 'status', 0) : 0;
      return { status, permanent: isPermanentDecisionEvidenceStatus(status) };
    }
  }

  async fetchDecisionMachineImageBytes(machineId: string, filePath: string, cwd: string = '~'): Promise<ArrayBuffer | undefined> {
    const run = this.generation;
    const res = await this.fetchDecisionMachineImageResult(machineId, filePath, cwd);
    return this.host.current(run) ? res.bytes : undefined;
  }

  openAgent(todoId: string, agent: Record<string, Object>): ResourceRow | undefined {
    if (!this.host.current(this.generation) || Wire.text(this.todo(todoId), 'origin') !== this.model.conversationId) return undefined;
    const machine = Wire.text(agent, 'machine_id'), session = Wire.text(agent, 'session_id');
    if (!machine || !session) return undefined;
    const listed = this.client?.sessions.find((row: ResourceRow): boolean => row.manager === this.model.owner && row.machine === machine && (row.session || row.id) === session);
    if (listed) return listed;
    const row = new ResourceRow(session, Wire.text(agent, 'title', Wire.text(agent, 'agent', session)), 'session');
    row.machine = machine; row.session = session; row.manager = this.model.owner; row.path = Wire.text(agent, 'cwd');
    row.raw = feedSnapshot(agent); return row;
  }

  private replaceBlockerMap(
    entries: Record<string, DecisionBlockerState>,
    key: string,
    value?: DecisionBlockerState
  ): Record<string, DecisionBlockerState> {
    const next: Record<string, DecisionBlockerState> = {};
    Object.keys(entries).forEach((other: string): void => {
      if (other !== key) next[other] = entries[other];
    });
    if (value) next[key] = value;
    return next;
  }

  private parseErrorDetails(error: Object): Record<string, Object> {
    const rec = error as Record<string, Object>;
    const rawMsg = typeof rec['message'] === 'string' ? (rec['message'] as string) : '';
    const rawBody = typeof rec['rawBody'] === 'string'
      ? (rec['rawBody'] as string)
      : (rawMsg.trim().startsWith('{') ? rawMsg : '');
    const emptyRec: Record<string, Object> = {};
    const parsed: Record<string, Object> = rawBody ? Wire.parse(rawBody) : emptyRec;
    const status = typeof rec['status'] === 'number' ? (rec['status'] as number) : Wire.number(parsed, 'status');
    const code = typeof rec['code'] === 'string' ? (rec['code'] as string) : Wire.text(parsed, 'code');
    const message = (rawMsg && !rawMsg.trim().startsWith('{')) ? rawMsg : Wire.text(parsed, 'message');
    const recorded = typeof rec['recorded'] === 'boolean' ? (rec['recorded'] as boolean) : Wire.bool(parsed, 'recorded');
    const delivered = typeof rec['delivered'] === 'string' ? (rec['delivered'] as string) : Wire.text(parsed, 'delivered');
    return Wire.payload(
      ['status', 'code', 'message', 'recorded', 'delivered', 'dialog', 'machine_id', 'session_id'],
      [
        status,
        code,
        message,
        recorded,
        delivered,
        Wire.text(parsed, 'dialog'),
        Wire.text(parsed, 'machine_id'),
        Wire.text(parsed, 'session_id')
      ]
    );
  }

  decisionRoundKey(todoId: string, askedAt: string): string {
    return (todoId || '').trim() + '@' + (askedAt || '').trim();
  }

  isDecisionPutAside(todoId: string, askedAt: string): boolean {
    const key = this.decisionRoundKey(todoId, askedAt);
    return this.model.laterPutAsideKeys.includes(key) || this.model.laterPutAsideKeys.includes((todoId || '').trim());
  }

  putDecisionAsideLater(todoId: string, askedAt: string): void {
    const key = this.decisionRoundKey(todoId, askedAt);
    if (!this.model.laterPutAsideKeys.includes(key)) {
      this.model.laterPutAsideKeys = this.model.laterPutAsideKeys.concat([key]);
    }
  }

  restoreDecisionAsideLater(todoId: string, askedAt: string): void {
    const key = this.decisionRoundKey(todoId, askedAt);
    const id = (todoId || '').trim();
    this.model.laterPutAsideKeys = this.model.laterPutAsideKeys.filter((item: string): boolean => item !== key && item !== id);
  }

  isWriteBackAside(itemId: string): boolean {
    return !!itemId && this.model.writeBackLaterIds.includes(itemId);
  }

  putWriteBackAsideLater(itemId: string): void {
    if (itemId && !this.model.writeBackLaterIds.includes(itemId)) {
      this.model.writeBackLaterIds = this.model.writeBackLaterIds.concat([itemId]);
    }
  }

  restoreWriteBackAsideLater(itemId: string): void {
    this.model.writeBackLaterIds = this.model.writeBackLaterIds.filter((id: string): boolean => id !== itemId);
  }

  decisionOutcome(key: string): string {
    return this.model.decisionOutcomes[key] || '';
  }

  decisionError(key: string): string {
    return this.model.decisionErrors[key] || '';
  }

  decisionBlocker(key: string): DecisionBlockerState | undefined {
    return this.model.decisionBlockers[key];
  }

  isDecisionArmed(key: string, optionIdx: number): boolean {
    return this.model.decisionArmedKey === key + ':' + String(optionIdx);
  }

  armDecisionOption(key: string, optionIdx: number): boolean {
    const armed = key + ':' + String(optionIdx);
    if (this.model.decisionArmedKey === armed) {
      this.model.decisionArmedKey = '';
      return true;
    }
    this.model.decisionArmedKey = armed;
    return false;
  }

  isDecisionReplyOpen(key: string): boolean {
    return this.model.replyOpenKeys.includes(key) ||
      (this.model.replyDrafts[key] || '').length > 0 ||
      !!this.model.replyStates[key];
  }

  openDecisionReply(key: string): void {
    if (!this.model.replyOpenKeys.includes(key)) {
      this.model.replyOpenKeys = this.model.replyOpenKeys.concat([key]);
    }
  }

  closeDecisionReply(key: string): void {
    if ((this.model.replyDrafts[key] || '').trim().length > 0 || this.model.replyStates[key] === 'sending') return;
    this.model.replyOpenKeys = this.model.replyOpenKeys.filter((item: string): boolean => item !== key);
    this.model.replyErrors = replaceStringMap(this.model.replyErrors, key, '');
    if (this.model.replyStates[key] === 'failed') {
      this.model.replyStates = replaceStringMap(this.model.replyStates, key, '');
    }
  }

  decisionReplyDraft(key: string): string {
    return this.model.replyDrafts[key] || '';
  }

  setDecisionReplyDraft(key: string, value: string): void {
    this.model.replyDrafts = replaceStringMap(this.model.replyDrafts, key, value);
    if (this.model.replyErrors[key]) {
      this.model.replyErrors = replaceStringMap(this.model.replyErrors, key, '');
    }
    if (this.model.replyStates[key] === 'failed') {
      this.model.replyStates = replaceStringMap(this.model.replyStates, key, '');
    }
  }

  private decisionRoundSettled(key: string): boolean {
    const separator = key.lastIndexOf('@');
    if (separator <= 0) return false;
    const id = key.slice(0, separator), round = key.slice(separator + 1);
    const todo = this.model.directoryTodos.find((row: Record<string, Object>): boolean => Wire.text(row, 'id') === id);
    if (!todo) return false;
    if (Wire.bool(todo, 'done') || Wire.text(todo, 'done_at').trim()) return true;
    const ask = Wire.object(todo, 'ask'), asked = Wire.text(ask, 'asked_at').trim();
    // A missing ask or a stale page is not a receipt. A recorded refusal is explicit
    // evidence for this exact round; otherwise require a demonstrably newer round.
    if (asked === round) return !!asked && Wire.text(ask, 'delivery') === 'blocked' && !!Wire.text(ask, 'chosen').trim();
    return timestamp(round) > 0 && timestamp(asked) > timestamp(round);
  }

  async refreshDecisionReplyStatus(key: string): Promise<void> {
    const run = this.generation;
    if (!this.host.current(run) || this.model.replyStates[key] !== 'unsure') return;
    const refreshed = await this.host.refreshDecisionTodos(run);
    if (refreshed && this.host.current(run) && this.model.todosReady && this.model.replyStates[key] === 'unsure' &&
        this.decisionRoundSettled(key)) {
      this.model.replyStates = replaceStringMap(this.model.replyStates, key, '');
    }
  }

  private replyPending(key: string): boolean {
    const state = this.decisionReplyState(key);
    return state === 'sending' || state === 'unsure';
  }

  decisionReplyState(key: string): string {
    return this.model.replyStates[key] || '';
  }

  decisionReplyError(key: string): string {
    return this.model.replyErrors[key] || '';
  }

  async answerTodoDecision(
    todoId: string,
    askedAt: string,
    option: string = '',
    fixedResponse: string = '',
    choiceLabel: string = '',
    executionMode: string = '',
    executionRevision: string = ''
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || !round || !this.host.current(run) || !this.repository) return false;
    const key = this.decisionRoundKey(id, round);
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(id) + '/accept');
    if (this.model.decisionOutcomes[key] === 'busy' || this.replyPending(key) || this.host.blocked(path)) return false;
    const repository = this.repository;
    const route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);

    this.model.decisionArmedKey = '';
    this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, 'busy');
    this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, '');
    this.model.decisionBlockers = this.replaceBlockerMap(this.model.decisionBlockers, key, undefined);

    const body = fixedResponse
      ? Wire.payload(['asked_at', 'response'], [round, fixedResponse])
      : Wire.payload(['asked_at', 'option'], [round, option]);
    if (!fixedResponse && executionMode && executionMode.trim()) body['execution_mode'] = executionMode.trim();
    if (!fixedResponse && executionRevision && executionRevision.trim()) body['execution_revision'] = executionRevision.trim();

    try {
      const response = await repository.call(path, 'POST', body, '', admit);
      if (!this.host.current(run)) return false;
      const delivered = Wire.text(response, 'delivered') || Wire.text(response, 'delivery');
      const outcome = delivered === 'pending'
        ? 'pending'
        : fixedResponse
          ? 'handled'
          : delivered === 'none' || delivered === 'recorded'
            ? 'recorded'
            : 'accepted';
      this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, outcome);
      if (outcome !== 'pending') {
        await this.host.refreshTodos(run);
      }
      return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      const recorded = Wire.bool(errInfo, 'recorded');
      const delivered = Wire.text(errInfo, 'delivered');
      if (recorded && (delivered === 'none' || !delivered) && (status === 423 || (status === 409 && code !== 'answer_recorded'))) {
        const keptChoice = (choiceLabel || '').trim() || (option || '').trim() || (fixedResponse || '').trim();
        this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, '');
        const blocker = this.host.recordedBlocker(errInfo, keptChoice, round, (fixedResponse || '').trim() || undefined);
        this.model.decisionBlockers = this.replaceBlockerMap(this.model.decisionBlockers, key, blocker);
        return false;
      }
      if (status === 409 && code === 'execution_permission_changed') {
        this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, '');
        this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, 'perm_changed_notice');
        await this.host.refreshTodos(run);
        return false;
      }
      if (code === 'ask_stale') {
        this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, 'already_handled');
        await this.host.refreshTodos(run);
        return false;
      }
      if (status === 422 && code === 'todo_accept_delivery_changed') {
        this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, 'recheck_waiting');
        await this.host.refreshTodos(run);
        return false;
      }
      this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, '');
      this.model.decisionErrors = replaceStringMap(
        this.model.decisionErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.host.errorKey(error as Error)
      );
      return false;
    }
  }

  async sendTodoDecisionWords(
    todoId: string,
    askedAt: string,
    askId: string,
    origin: string,
    rawText: string
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    const trimmedText = (rawText || '').trim();
    if (!id || !trimmedText || !this.host.current(run) || !this.repository) return false;
    const key = this.decisionRoundKey(id, round);
    const effectiveAsk = askId && !askId.startsWith('step:')
      ? askId
      : !origin && round
        ? 'todo:decision@' + round
        : '';
    const path = effectiveAsk
      ? this.host.ownerPath('/api/v1/tasks/' + segment(id) + '/asks/' + segment(effectiveAsk) + '/answer')
      : origin
        ? this.host.ownerPath('/api/v1/assistant/conversations/' + segment(origin) + '/route')
        : '';
    if (!path || this.model.decisionOutcomes[key] === 'busy' || this.replyPending(key) || this.host.blocked(path)) return false;
    const repository = this.repository;
    const route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);
    const opId = this.host.nextMessageId();
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, '');
    this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'sending');
    this.model.replyErrors = replaceStringMap(this.model.replyErrors, key, '');

    const body = effectiveAsk
      ? Wire.payload(['text'], [trimmedText])
      : round
        ? Wire.payload(['todo_id', 'text', 'asked_at'], [id, trimmedText, round])
        : Wire.payload(['todo_id', 'text'], [id, trimmedText]);

    try {
      const response = await repository.call(path, 'POST', body, opId, admit, false, undefined, false, undefined, headers);
      if (!this.host.current(run)) return false;
      const delivered = Wire.text(response, 'delivered');
      const nextState = delivered === 'pending'
        ? 'pending'
        : delivered === 'none' || delivered === 'recorded'
          ? 'recorded'
          : 'done';
      this.model.replyStates = replaceStringMap(this.model.replyStates, key, nextState);
      this.model.replyDrafts = replaceStringMap(this.model.replyDrafts, key, '');
      this.model.decisionBlockers = this.replaceBlockerMap(this.model.decisionBlockers, key, undefined);
      await this.host.refreshTodos(run);
      return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      const recorded = Wire.bool(errInfo, 'recorded');
      const delivered = Wire.text(errInfo, 'delivered');
      if (recorded && (delivered === 'none' || !delivered) && (status === 423 || (status === 409 && code !== 'answer_recorded'))) {
        this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'failed');
        this.model.replyErrors = replaceStringMap(this.model.replyErrors, key, 'card_action_recorded_refused');
        const blocker = this.host.recordedBlocker(errInfo, trimmedText, round, undefined, effectiveAsk, origin);
        this.model.decisionBlockers = this.replaceBlockerMap(this.model.decisionBlockers, key, blocker);
        return false;
      }
      if (status === 409 && code === 'execution_permission_changed') {
        this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'failed');
        this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, '');
        this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, 'perm_changed_notice');
        await this.host.refreshTodos(run);
        return false;
      }
      if (code === 'ask_stale') {
        this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'done');
        this.model.replyDrafts = replaceStringMap(this.model.replyDrafts, key, '');
        await this.host.refreshTodos(run);
        return false;
      }
      if (code === 'send_in_doubt' || status === 502) {
        this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'unsure');
        return false;
      }
      this.model.replyStates = replaceStringMap(this.model.replyStates, key, 'failed');
      this.model.replyErrors = replaceStringMap(
        this.model.replyErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.host.errorKey(error as Error)
      );
      return false;
    }
  }

  async dismissTodoDecision(
    todoId: string,
    askedAt: string,
    askId: string = '',
    blockedRound: boolean = false
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || (!askId && !round) || !this.host.current(run) || !this.repository) return false;
    const targetAsk = (askId && !askId.startsWith('step:')) ? askId : ('todo:decision@' + round);
    const key = this.decisionRoundKey(id, round);
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(id) + '/asks/' + segment(targetAsk) + '/answer');
    if (this.model.decisionOutcomes[key] === 'busy' || this.replyPending(key) || this.host.blocked(path)) return false;
    const repository = this.repository;
    const route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);
    const opId = this.host.nextMessageId();
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, 'busy');
    this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, '');
    try {
      await repository.call(path, 'POST', Wire.payload(['outcome'], ['decline']), opId, admit, false, undefined, false, undefined, headers);
      if (!this.host.current(run)) return false;
      this.model.decisionBlockers = this.replaceBlockerMap(this.model.decisionBlockers, key, undefined);
      this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, blockedRound ? 'recorded' : 'dismissed');
      await this.host.refreshTodos(run);
      return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const code = Wire.text(errInfo, 'code');
      this.model.decisionOutcomes = replaceStringMap(this.model.decisionOutcomes, key, '');
      this.model.decisionErrors = replaceStringMap(this.model.decisionErrors, key, Wire.text(errInfo, 'message') || code || this.host.errorKey(error as Error));
      return false;
    }
  }

  async setTodoDoneFromTray(todoId: string, done: boolean): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    if (!id || !this.host.current(run) || !this.repository) return false;
    // Wave 1 (#34278): this tray completion ignores the ack and re-reads the wide list, so the
    // {task} vs {todo} envelope difference is irrelevant; ownerPath carries the owning manager.
    const path = this.host.ownerPath('/api/v1/tasks/' + segment(id));
    if (hasId(this.model.busyKeys, 'todo:' + id) || this.host.blocked(path)) return false;
    const repository = this.repository;
    const route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);
    const opId = this.host.nextMessageId();
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;
    this.host.markBusy('todo:' + id, true);
    try {
      await repository.call(path, 'PATCH', Wire.payload(['done'], [done]), opId, admit, false, undefined, false, undefined, headers);
      if (!this.host.current(run)) return false;
      await this.host.refreshTodos(run);
      return this.host.current(run);
    } catch (error) {
      if (this.host.current(run)) this.model.todoError = this.host.errorKey(error as Error);
      return false;
    } finally {
      if (this.host.current(run)) this.host.markBusy('todo:' + id, false);
    }
  }

  verifyReturnKey(todoId: string, askedAt: string): string {
    return (todoId || '').trim() + '@' + (askedAt || '').trim();
  }

  isVerifyReturnOpen(key: string): boolean {
    return this.model.verifyReturnOpenKeys.includes(key);
  }

  openVerifyReturn(key: string, defaultCriterion: string = ''): void {
    if (this.model.verifyReturnStates[key] === 'returned' || this.model.verifyReturnStates[key] === 'pending' || this.model.verifyReturnStates[key] === 'already') {
      return;
    }
    if (!this.model.verifyReturnOpenKeys.includes(key)) {
      this.model.verifyReturnOpenKeys = this.model.verifyReturnOpenKeys.concat([key]);
    }
    if (defaultCriterion && !this.model.verifyReturnCriterion[key]) {
      this.model.verifyReturnCriterion = replaceStringMap(this.model.verifyReturnCriterion, key, defaultCriterion);
    }
  }

  cancelVerifyReturn(key: string): void {
    if (this.model.verifyReturnStates[key] === 'busy') return;
    this.model.verifyReturnOpenKeys = this.model.verifyReturnOpenKeys.filter((item: string): boolean => item !== key);
    if (this.model.verifyReturnStates[key] === 'failed' || this.model.verifyReturnStates[key] === 'stale') {
      this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, '');
    }
    this.model.verifyReturnErrors = replaceStringMap(this.model.verifyReturnErrors, key, '');
  }

  verifyReturnDraft(key: string): string {
    return this.model.verifyReturnDrafts[key] || '';
  }

  setVerifyReturnDraft(key: string, text: string): void {
    this.model.verifyReturnDrafts = replaceStringMap(this.model.verifyReturnDrafts, key, text);
    if (this.model.verifyReturnStates[key] === 'failed') {
      this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, '');
    }
    this.model.verifyReturnErrors = replaceStringMap(this.model.verifyReturnErrors, key, '');
  }

  selectedVerifyReturnCriterion(key: string, fallback: string = ''): string {
    return this.model.verifyReturnCriterion[key] || fallback;
  }

  selectVerifyReturnCriterion(key: string, criterion: string): void {
    this.model.verifyReturnCriterion = replaceStringMap(this.model.verifyReturnCriterion, key, criterion);
    if (this.model.verifyReturnStates[key] === 'stale') {
      this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, '');
    }
  }

  verifyReturnState(key: string): string {
    return this.model.verifyReturnStates[key] || '';
  }

  verifyReturnError(key: string): string {
    return this.model.verifyReturnErrors[key] || '';
  }

  async submitVerifyReturn(
    todoId: string,
    askedAt: string,
    criterion: string,
    revision: string,
    conversation: string,
    rawReason: string,
    fallbackReason: string = 'Returned for rework — please review and update.'
  ): Promise<boolean> {
    const run = this.generation;
    const id = (todoId || '').trim();
    const round = (askedAt || '').trim();
    if (!id || !this.host.current(run) || !this.repository) return false;
    const key = this.verifyReturnKey(id, round);
    if (this.model.verifyReturnStates[key] === 'busy') return false;

    const cleanDraft = (rawReason || '').trim().slice(0, 1000);
    const reason = cleanDraft || fallbackReason;
    const usesCriterion = !!(criterion && revision);
    const routeConv = (conversation || this.model.conversationId || '').trim();
    const path = usesCriterion
      ? this.host.ownerPath('/api/v1/todos/' + segment(id) + '/criteria/review')
      : routeConv
        ? this.host.ownerPath('/api/v1/assistant/conversations/' + segment(routeConv) + '/route')
        : '';
    if (!path || this.host.blocked(path)) return false;

    const repository = this.repository;
    const route = this.host.routeSnapshot();
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route);
    const opId = this.host.nextMessageId();
    const headers: Record<string, string> = Wire.payload(['X-Persona-Op-Id'], [opId]) as Record<string, string>;

    this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, 'busy');
    this.model.verifyReturnErrors = replaceStringMap(this.model.verifyReturnErrors, key, '');

    const body = usesCriterion
      ? Wire.payload(['criterion', 'revision', 'action', 'reason'], [criterion, revision, 'return', reason])
      : round
        ? Wire.payload(['todo_id', 'text', 'asked_at', 'verification'], [id, reason, round, true])
        : Wire.payload(['todo_id', 'text'], [id, reason]);

    try {
      const response = await repository.call(path, 'POST', body, opId, admit, false, undefined, false, undefined, headers);
      if (!this.host.current(run)) return false;
      const delivered = Wire.text(response, 'delivery') || Wire.text(response, 'delivered');
      this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, delivered === 'pending' ? 'pending' : 'returned');
      this.model.verifyReturnDrafts = replaceStringMap(this.model.verifyReturnDrafts, key, '');
      this.model.verifyReturnOpenKeys = this.model.verifyReturnOpenKeys.filter((item: string): boolean => item !== key);
      await this.host.refreshTodos(run);
      return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      const errInfo = this.parseErrorDetails(error as Object);
      const status = Wire.number(errInfo, 'status');
      const code = Wire.text(errInfo, 'code');
      if (status === 409) {
        if (usesCriterion) {
          this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, 'stale');
        } else {
          this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, 'already');
          this.model.verifyReturnDrafts = replaceStringMap(this.model.verifyReturnDrafts, key, '');
          this.model.verifyReturnOpenKeys = this.model.verifyReturnOpenKeys.filter((item: string): boolean => item !== key);
        }
        await this.host.refreshTodos(run);
        return false;
      }
      this.model.verifyReturnStates = replaceStringMap(this.model.verifyReturnStates, key, 'failed');
      this.model.verifyReturnErrors = replaceStringMap(
        this.model.verifyReturnErrors,
        key,
        Wire.text(errInfo, 'message') || code || this.host.errorKey(error as Error)
      );
      return false;
    }
  }
}
