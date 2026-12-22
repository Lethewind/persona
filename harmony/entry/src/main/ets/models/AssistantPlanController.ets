import type { ClientModel } from './ClientModel';
import type { HubRepository } from './HubRepository';
import type { AssistantFeedHost } from './AssistantFeedActions';
import type { AssistantFeedModel, PlanEditTask } from './AssistantFeed';
import { feedSnapshot, hasId, replaceStringMap, segment, updated } from './AssistantFeedActions';
import { Wire } from './Wire';
import { parsePlanPermissionReview, previewToWireObject, type TaskPermissionPreview } from '../core/ExecutionPermission';

interface AcceptedPlanPreview {
  readonly version: string;
  readonly edits: string;
  readonly rows: string;
  readonly cardRows: string;
}

interface ConfirmUnverifiedValidation {
  readonly valid: boolean;
  readonly indices: number[];
}

function validateConfirmUnverifiedForStart(
  permissions: Record<string, Object>[],
  confirmUnverified: number[] | null | undefined,
  storedConfirmed: Record<string, string>
): ConfirmUnverifiedValidation {
  if (confirmUnverified === undefined || confirmUnverified === null) {
    return { valid: true, indices: [] };
  }
  if (!Array.isArray(confirmUnverified)) {
    return { valid: false, indices: [] };
  }
  if (confirmUnverified.length === 0) {
    return { valid: true, indices: [] };
  }
  const seen = new Set<number>();
  const out: number[] = [];
  for (const raw of confirmUnverified) {
    if (typeof raw !== 'number' || !Number.isFinite(raw) || !Number.isSafeInteger(raw) || raw < 0 || raw >= permissions.length) {
      return { valid: false, indices: [] };
    }
    const row = permissions[raw];
    if (!row || typeof row !== 'object') {
      return { valid: false, indices: [] };
    }
    const reason = typeof row['reason'] === 'string' ? (row['reason'] as string).trim() : '';
    const revision = typeof row['revision'] === 'string' ? (row['revision'] as string).trim() : '';
    const requested = typeof row['requested'] === 'string' ? (row['requested'] as string).trim() : '';
    if (reason !== 'unverified' || row['owner_confirmable'] !== true || !revision || !requested || requested === 'plan') {
      return { valid: false, indices: [] };
    }
    if (!storedConfirmed || storedConfirmed[String(raw)] !== revision) {
      return { valid: false, indices: [] };
    }
    if (!seen.has(raw)) {
      seen.add(raw);
      out.push(raw);
    }
  }
  out.sort((a: number, b: number): number => a - b);
  return { valid: true, indices: out };
}

export class AssistantPlanController {
  private readonly model: AssistantFeedModel;
  private readonly host: AssistantFeedHost;
  private readonly previewRequests: Map<string, number> = new Map();
  private readonly acceptedPreviews: Map<string, AcceptedPlanPreview> = new Map();
  private readonly reviewRequired: Set<string> = new Set();
  private readonly editedTasks: Map<string, Record<string, Object>[]> = new Map();
  private readonly pendingReads: Map<string, number> = new Map();
  private nextRead: number = 0;
  private mainPendingIds: string[] | undefined;

  constructor(model: AssistantFeedModel, host: AssistantFeedHost) {
    this.model = model;
    this.host = host;
  }

  private get client(): ClientModel | undefined { return this.host.client(); }
  private get repository(): HubRepository | undefined { return this.host.repository(); }
  private get generation(): number { return this.host.generation(); }

  reset(): void {
    this.pendingReads.clear();
    this.mainPendingIds = undefined;
    this.previewRequests.clear();
    this.acceptedPreviews.clear();
    this.reviewRequired.clear();
    this.editedTasks.clear();
  }

  matchesPlanOwner(id:string,plan:Record<string,Object>):boolean {
    return !!id && Wire.text(plan,'id')===id && (!Wire.text(plan,'manager') || Wire.text(plan,'manager')===this.model.owner) &&
      (!Wire.text(plan,'group') || Wire.text(plan,'group')===this.client?.profile.id);
  }

  planInScope(id:string,plan:Record<string,Object>):boolean {
    if (!this.matchesPlanOwner(id,plan)) return false;
    const origin=Wire.text(plan,'conversation'), previous=Wire.text(this.plan(id),'conversation');
    if (previous && origin!==previous) return false;
    if (!origin || origin===this.model.conversationId) {
      return !this.host.isMainConversation() || Wire.text(plan,'state')!=='open' || !this.mainPendingIds || this.mainPendingIds.includes(id);
    }
    return this.host.isMainConversation() && Wire.text(plan,'space')!=='health' && !!previous &&
      (Wire.text(plan,'state')!=='open' || !this.mainPendingIds || this.mainPendingIds.includes(id));
  }

  // Also detach the repository's shared GET. A subsequent read must not join the retired request.
  private retireDetailRead(id: string): void {
    this.repository?.invalidateInFlightGets?.('/api/v1/task-plans/' + segment(id));
    if (this.pendingReads.delete(id)) this.model.loadingPlanIds = updated(this.model.loadingPlanIds, id, false);
    if (this.planIsFresh(id)) this.model.freshPlanIds = updated(this.model.freshPlanIds, id, false);
  }

  invalidatePlanRead(id: string, incoming?: Record<string, Object>): void {
    this.retireDetailRead(id);
    // An identical feed snapshot supersedes the GET, not the user's reviewed task edits.
    if (incoming && feedSnapshot(incoming) === feedSnapshot(this.plan(id))) return;
    this.invalidatePreview(id);
    this.editedTasks.delete(id);
    this.reviewRequired.delete(id);
    if (this.model.planPermissionOverrides[id]) this.clearPlanPermissionOverrides(id);
  }

  private dropPlan(id:string):void {
    if (!this.model.plans[id]) return;
    const next:Record<string,Object>={};
    for (const key of Object.keys(this.model.plans)) if (key!==id) next[key]=this.model.plans[key];
    this.invalidatePlanRead(id);
    this.model.plans=next;
  }

  mergePlans(
    result: Record<string, Object>,
    related: string[],
    complete: boolean,
    prunePending: boolean = true,
    pendingPlanIdsOverride?: string[]
  ): void {
    const incoming=Wire.object(result,'plans'), main=this.host.isMainConversation();
    const hasOverride=pendingPlanIdsOverride !== undefined;
    const hasIndex=prunePending && main && (hasOverride || Array.isArray(result['pending_plan_ids']));
    if (hasIndex) {
      this.mainPendingIds=hasOverride ? (pendingPlanIdsOverride as string[]).slice() : Wire.strings(result,'pending_plan_ids');
    }
    const next:Record<string,Object>={};
    for (const id of Object.keys(this.model.plans)) {
      if (Wire.has(incoming,id)) continue;
      const old=this.plan(id), origin=Wire.text(old,'conversation'), foreign=!!origin && origin!==this.model.conversationId;
      if (prunePending && main && Wire.text(old,'state')==='open' && (this.mainPendingIds && !this.mainPendingIds.includes(id) ||
          !hasIndex && complete && foreign)) continue;
      next[id]=old;
    }
    for (const id of Object.keys(incoming)) {
      const plan=Wire.record(incoming[id]), origin=Wire.text(plan,'conversation'), previous=this.plan(id);
      if (!this.matchesPlanOwner(id,plan)) continue;
      if (Wire.text(previous,'conversation') && origin!==Wire.text(previous,'conversation')) continue;
      if (origin && origin!==this.model.conversationId) {
        if (!main || Wire.text(plan,'space')==='health' || Wire.text(plan,'state')!=='open' ||
            prunePending && this.mainPendingIds && !this.mainPendingIds.includes(id)) continue;
      } else if (!related.includes(id) && !this.model.plans[id] &&
          !(main && origin && Wire.text(plan,'state')==='open')) continue;
      if (prunePending && main && this.mainPendingIds && Wire.text(plan,'state')==='open' && !this.mainPendingIds.includes(id)) continue;
      next[id]=plan;
    }
    for (const id of Object.keys(this.model.plans)) {
      if (!next[id] || incoming[id] && feedSnapshot(next[id]) !== feedSnapshot(this.model.plans[id])) {
        this.invalidatePlanRead(id);
      }
    }
    for (const id of Object.keys(incoming)) {
      if (this.pendingReads.has(id)) this.retireDetailRead(id);
    }
    this.model.plans=next;
  }

  plan(id: string): Record<string, Object> { return Wire.record(this.model.plans[id]); }
  private planActionPath(id: string, action: string): string {
    return this.host.ownerPath('/api/v1/task-plans/' + segment(id) + '/' + action);
  }
  setPlan(id: string, plan: Record<string, Object>): void {
    if (!id || Wire.text(plan, 'id') !== id) return;
    if (!this.planInScope(id,plan)) return;
    if (feedSnapshot(this.plan(id)) !== feedSnapshot(plan)) this.invalidatePlanRead(id);
    const next: Record<string, Object> = {};
    Object.keys(this.model.plans).forEach((key: string): void => { next[key] = this.model.plans[key]; });
    next[id] = plan; this.model.plans = next;
    this.model.freshPlanIds = updated(this.model.freshPlanIds, id, true);
  }

  planState(id: string): string { return Wire.text(this.plan(id), 'state', 'unknown'); }
  planIsFresh(id: string): boolean { return hasId(this.model.freshPlanIds, id); }
  planLoading(id: string): boolean { return hasId(this.model.loadingPlanIds, id); }
  private setPlanActionError(id: string, error: string, message: string = '', todoId: string = ''): void {
    const next: Record<string, Object> = {};
    Object.keys(this.model.planActionErrors).filter((key: string): boolean => key !== id || !!error)
      .forEach((key: string): void => { next[key] = this.model.planActionErrors[key]; });
    if (error) next[id] = error;
    this.model.planActionErrors = next;

    const nextMessages: Record<string, Object> = {};
    Object.keys(this.model.planActionMessages).filter((key: string): boolean => key !== id || !!message)
      .forEach((key: string): void => { nextMessages[key] = this.model.planActionMessages[key]; });
    if (message) nextMessages[id] = message;
    this.model.planActionMessages = nextMessages;

    const nextTodos: Record<string, Object> = {};
    Object.keys(this.model.planActionTodoIds).filter((key: string): boolean => key !== id || !!todoId)
      .forEach((key: string): void => { nextTodos[key] = this.model.planActionTodoIds[key]; });
    if (todoId) nextTodos[id] = todoId;
    this.model.planActionTodoIds = nextTodos;
  }
  planActionError(id: string): string {
    const error = this.model.planActionErrors[id];
    return typeof error === 'string' ? error as string : '';
  }
  planActionMessage(id: string): string {
    const message = this.model.planActionMessages[id];
    return typeof message === 'string' ? message as string : '';
  }
  planActionTodoId(id: string): string {
    const todoId = this.model.planActionTodoIds[id];
    return typeof todoId === 'string' ? todoId as string : '';
  }
  supportsPlanPermissionPreview(): boolean {
    const features = this.client?.features;
    return Array.isArray(features) && features.includes('permissions.task-plan-preview');
  }

  planHasDeferredTasks(id: string): boolean {
    const p = this.plan(id);
    if (Wire.text(p, 'state') !== 'started') return false;
    return Wire.rows(p, 'tasks').some((task: Record<string, Object>): boolean =>
      task['permission_deferred'] === true && !Wire.text(task, 'todo_id').trim()
    );
  }

  planIsPendingStart(id: string): boolean {
    return this.planState(id) === 'open' || this.planHasDeferredTasks(id);
  }

  planPermissionPreview(id: string): Record<string, Object> {
    return this.model.planPermissionPreviews[id] || {};
  }

  planPermissionOverride(id: string, index: number): string {
    const map = this.model.planPermissionOverrides[id];
    return map ? (map[String(index)] || '') : '';
  }

  planPermissionTaskEdits(id: string): Record<string, Object>[] | undefined {
    const map = this.model.planPermissionOverrides[id];
    const edited = this.editedTasks.get(id);
    if ((!map || !Object.keys(map).length) && !edited) return undefined;
    const tasks = Wire.rows(this.plan(id), 'tasks');
    let hasEdit = !!edited;
    const out: Record<string, Object>[] = tasks.map((_task: Record<string, Object>, index: number): Record<string, Object> => {
      const patch: Record<string, Object> = {};
      const base = edited?.[index];
      if (base) for (const key of Object.keys(base)) patch[key] = base[key];
      const mode = map?.[String(index)];
      if (mode && mode.trim()) {
        hasEdit = true;
        patch['permission'] = mode.trim();
      }
      return patch;
    });
    return hasEdit ? out : undefined;
  }

  planOwnerConfirmedFor(id: string): Record<string, string> {
    return this.model.planOwnerConfirmed[id] || {};
  }

  setPlanOwnerConfirmed(id: string, index: number, revision: string): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.model.planOwnerConfirmed)) {
      if (k !== id) next[k] = this.model.planOwnerConfirmed[k];
    }
    const row: Record<string, string> = {};
    const prior = this.model.planOwnerConfirmed[id] || {};
    const targetKey = String(index);
    for (const k of Object.keys(prior)) {
      if (k !== targetKey) row[k] = prior[k];
    }
    const cleanRev = (revision || '').trim();
    if (cleanRev) row[targetKey] = cleanRev;
    if (Object.keys(row).length > 0) next[id] = row;
    this.model.planOwnerConfirmed = next;
  }

  clearPlanOwnerConfirmed(id: string): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.model.planOwnerConfirmed)) {
      if (k !== id) next[k] = this.model.planOwnerConfirmed[k];
    }
    this.model.planOwnerConfirmed = next;
  }

  private replaceOverrides(id: string, row: Record<string, string>): void {
    const next: Record<string, Record<string, string>> = {};
    for (const k of Object.keys(this.model.planPermissionOverrides)) {
      if (k !== id) next[k] = this.model.planPermissionOverrides[k];
    }
    if (Object.keys(row).length) next[id] = row;
    this.model.planPermissionOverrides = next;
  }

  private clearPlanPermissionOverrides(id: string): void {
    this.replaceOverrides(id, {});
    this.clearPlanOwnerConfirmed(id);
  }

  setPlanPermissionOverride(id: string, index: number, mode: string): void {
    const row: Record<string, string> = {};
    const prior = this.model.planPermissionOverrides[id] || {};
    const targetKey = String(index);
    for (const k of Object.keys(prior)) {
      if (k !== targetKey) row[k] = prior[k];
    }
    if (mode && mode.trim()) row[targetKey] = mode.trim();
    this.replaceOverrides(id, row);
    if (Object.keys(row).length) this.reviewRequired.add(id);
    else if (!this.editedTasks.has(id)) this.reviewRequired.delete(id);
    this.invalidatePreview(id);
    this.model.planPermissionChanged = this.replaceBoolRecord(this.model.planPermissionChanged, id, false);
    if (this.supportsPlanPermissionPreview()) {
      void this.previewPlanPermissions(id, this.planPermissionTaskEdits(id));
    }
  }

  private replaceBoolRecord(source: Record<string, boolean>, key: string, value: boolean): Record<string, boolean> {
    const next: Record<string, boolean> = {};
    for (const k of Object.keys(source)) {
      if (k !== key) next[k] = source[k];
    }
    if (value) next[key] = true;
    return next;
  }

  private invalidatePreview(id: string): void {
    this.previewRequests.delete(id);
    this.acceptedPreviews.delete(id);
    if (this.model.planPermissionPreviews[id]) {
      const next: Record<string, Record<string, Object>> = {};
      for (const k of Object.keys(this.model.planPermissionPreviews)) {
        if (k !== id) next[k] = this.model.planPermissionPreviews[k];
      }
      this.model.planPermissionPreviews = next;
    }
    if (this.model.planPermissionLoading[id]) {
      this.model.planPermissionLoading = this.replaceBoolRecord(this.model.planPermissionLoading, id, false);
    }
    if (this.model.planOwnerConfirmed[id]) this.clearPlanOwnerConfirmed(id);
  }

  private requestUpdated(id: string): boolean {
    this.model.error = 'request_updated';
    this.setPlanActionError(id, this.model.error);
    return false;
  }

  async previewPlanPermissions(id: string, edits?: Record<string, Object>[]): Promise<boolean> {
    const run = this.generation, repository = this.repository;
    this.invalidatePreview(id);
    if (!repository || !this.host.current(run) || !this.supportsPlanPermissionPreview()) return false;
    // Retry the edited payload as well as its permission selection, not the unedited base plan.
    if (edits === undefined) edits = this.planPermissionTaskEdits(id);
    this.reviewRequired.add(id);
    const version = feedSnapshot(this.plan(id)), payload = edits ? feedSnapshot(edits) : 'none';
    if (!version || !payload) return this.requestUpdated(id);
    const seq = ++this.nextRead;
    this.previewRequests.set(id, seq);
    const current = (): boolean => this.host.current(run) && this.repository === repository && this.previewRequests.get(id) === seq;
    const admit = (): boolean => current() && this.supportsPlanPermissionPreview() && version === feedSnapshot(this.plan(id)) &&
      (!edits || feedSnapshot(edits) === payload);
    const path = this.planActionPath(id, 'permission-preview');
    this.model.planPermissionLoading = this.replaceBoolRecord(this.model.planPermissionLoading, id, true);
    this.model.planPermissionErrors = replaceStringMap(this.model.planPermissionErrors, id, '');
    try {
      const body: Record<string, Object> = {};
      if (edits) body['tasks'] = edits;
      const response = await repository.call(path, 'POST', body, '', admit);
      if (!current()) return false;
      if (!admit()) return this.requestUpdated(id);
      const permissions = parsePlanPermissionReview(response).permissions;
      if (!permissions.length) throw new Error('perm_preview_failed');
      // The native card submits the wire projection (including defaulted fields), not the raw reply.
      const rows = feedSnapshot(response['permissions']);
      const cardRows = feedSnapshot(permissions.map((row: TaskPermissionPreview): Record<string, Object> => previewToWireObject(row)));
      if (!rows || !cardRows) throw new Error('perm_preview_failed');
      this.acceptedPreviews.set(id, { version, edits: payload, rows, cardRows });
      const next: Record<string, Record<string, Object>> = {};
      for (const k of Object.keys(this.model.planPermissionPreviews)) next[k] = this.model.planPermissionPreviews[k];
      next[id] = response;
      this.model.planPermissionPreviews = next;
      this.clearPlanOwnerConfirmed(id);
      return true;
    } catch (_) {
      if (current()) {
        this.clearPlanOwnerConfirmed(id);
        this.model.planPermissionErrors = replaceStringMap(this.model.planPermissionErrors, id, 'perm_preview_failed');
      }
      return false;
    } finally {
      if (current()) {
        this.previewRequests.delete(id);
        this.model.planPermissionLoading = this.replaceBoolRecord(this.model.planPermissionLoading, id, false);
      }
    }
  }

  private planAllowsWrites(): boolean { return !!this.client && this.client.canApprove(); }
  private writable(id: string): boolean {
    return this.host.current(this.generation) && this.host.routeAdmitted() && this.planAllowsWrites() &&
      this.planInScope(id, this.plan(id)) && !this.planBusy(id);
  }
  private planWriteBlocked(id: string, ownPath: string = ''): boolean {
    // During transport admission the journal already includes this write, but not its competitors.
    for (const action of ['start', 'permission-start', 'dismiss']) {
      const path = this.planActionPath(id, action);
      if (path !== ownPath && this.host.blocked(path)) return true;
    }
    return false;
  }
  planCanStart(id: string): boolean {
    return this.writable(id) && this.planIsFresh(id) && this.planIsPendingStart(id) && !this.planWriteBlocked(id);
  }
  planCanDismiss(id: string): boolean {
    return this.writable(id) && this.planIsFresh(id) && this.planState(id) === 'open' && !this.planWriteBlocked(id);
  }
  planCanEdit(id: string): boolean {
    return this.writable(id) && this.planState(id) === 'open' && !this.planWriteBlocked(id);
  }
  planBusy(id: string): boolean { return hasId(this.model.busyKeys, 'plan:' + id); }
  rememberPlan(id: string): boolean { return hasId(this.model.rememberPlans, id); }
  toggleRememberPlan(id: string): void { this.model.rememberPlans = updated(this.model.rememberPlans, id, !this.rememberPlan(id)); }

  beginEditPlan(id: string): boolean {
    if (!this.planIsFresh(id) || this.planState(id) !== 'open' || !this.planCanStart(id)) return false;
    const version = feedSnapshot(this.plan(id));
    if (!version) return false;
    this.model.editingPlanId = id;
    this.model.editingPlanVersion = version;
    this.model.editTasks = Wire.rows(this.plan(id), 'tasks').map((task: Record<string, Object>, index: number): PlanEditTask => {
      const edited = this.host.editTask(task), override = this.planPermissionOverride(id, index);
      if (override && !edited.readonly) edited.permission = override;
      return edited;
    });
    this.model.editing = true;
    return true;
  }

  updateEditTask(index: number, key: string, value: string): void {
    if (!this.model.editing || index < 0 || index >= this.model.editTasks.length || !['title', 'prompt', 'machine', 'cwd', 'permission'].includes(key)) return;
    const current = this.model.editTasks[index];
    if (key === 'permission') {
      if (current.readonly) current.permission = 'plan';
      else if (this.supportsPlanPermissionPreview() && ['default', 'acceptEdits', 'plan', 'auto', 'bypassPermissions'].includes(value)) current.permission = value;
      else if (value === 'bypassPermissions') current.permission = value;
      else return;
    } else if (key === 'title') current.title = value;
    else if (key === 'prompt') current.prompt = value;
    else if (key === 'machine') current.machine = value;
    else if (key === 'cwd') current.cwd = value;
    this.model.editTasks = this.model.editTasks.slice();
  }

  private editPayload(): Record<string, Object>[] {
    const original = Wire.rows(this.plan(this.model.editingPlanId), 'tasks');
    return this.model.editTasks.map((edited: PlanEditTask, index: number): Record<string, Object> => {
      const before = original[index] || {};
      const patch: Record<string, Object> = {};
      ['title', 'prompt', 'machine', 'cwd'].forEach((key: string): void => {
        const value = edited.value(key).trim();
        if (value && value !== Wire.text(before, key)) patch[key] = value;
      });
      if (!edited.readonly && (edited.permission !== Wire.text(before, 'permission', 'default') ||
          this.planPermissionOverride(this.model.editingPlanId, index))) {
        if (this.supportsPlanPermissionPreview() || edited.permission === 'bypassPermissions') patch['permission'] = edited.permission;
      }
      return patch;
    });
  }

  cancelPlanEdit(): void { this.model.editing = false; this.model.editingPlanId = ''; this.model.editingPlanVersion = ''; this.model.editTasks = []; }

  async startEditedPlan(): Promise<boolean> {
    const run = this.generation, id = this.model.editingPlanId, tasks = this.model.editTasks;
    if (!this.host.current(run)) return false;
    const version = this.model.editingPlanVersion;
    if (!version || version !== feedSnapshot(this.plan(id))) return this.requestUpdated(id);
    if (!id || this.model.editTasks.some((task: PlanEditTask): boolean => !task.title.trim() || !task.prompt.trim() || !task.machine.trim() || !task.cwd.trim())) {
      this.model.error = 'required'; return false;
    }
    if (!this.supportsPlanPermissionPreview() && this.model.editTasks.some((task: PlanEditTask): boolean => !task.readonly && task.permission !== 'bypassPermissions')) {
      this.model.error = 'assistant_feed_permission_required'; return false;
    }
    const preview = this.supportsPlanPermissionPreview(), edits = this.editPayload();
    const accepted = preview ? await this.previewPlanPermissions(id, edits)
      : await this.startPlan(id, this.rememberPlan(id), edits, version);
    if (!accepted || !this.host.current(run)) return false;
    if (preview) {
      const reviewed = this.acceptedPreviews.get(id);
      if (!reviewed || reviewed.version !== version || reviewed.edits !== feedSnapshot(edits)) return this.requestUpdated(id);
      if (this.model.editingPlanId !== id || this.model.editTasks !== tasks || version !== feedSnapshot(this.plan(id))) {
        this.invalidatePreview(id);
        return this.requestUpdated(id);
      }
      // The editor starts with the card selection, but its reviewed choice takes precedence.
      const overrides = this.model.planPermissionOverrides[id];
      if (overrides) {
        const next: Record<string, string> = {};
        for (const index of Object.keys(overrides)) {
          const mode = Wire.text(edits[Number(index)] || {}, 'permission');
          if (mode) next[index] = mode;
        }
        this.replaceOverrides(id, next);
      }
      this.editedTasks.set(id, edits);
    }
    // A second edit may replace the first while the preview or start is in flight.
    if (this.model.editingPlanId === id && this.model.editTasks === tasks) this.cancelPlanEdit();
    return true;
  }

  async startPlan(
    id: string,
    remember: boolean = false,
    edits?: Record<string, Object>[],
    expectedVersion: string = '',
    permissions?: Record<string, Object>[],
    startReadyOnly: boolean = false,
    confirmUnverified?: number[]
  ): Promise<boolean> {
    const usePermissionStart = permissions !== undefined || startReadyOnly || confirmUnverified !== undefined;
    const preview = this.acceptedPreviews.get(id);
    const run = this.generation, path = this.planActionPath(id, usePermissionStart ? 'permission-start' : 'start');
    const repository = this.repository;
    const route = this.host.routeSnapshot();
    if (!repository || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    const displayedVersion = expectedVersion || feedSnapshot(this.plan(id));
    const matchesPreview = (): boolean => {
      // The card can lose its capability between review and tap, omitting both rows and edits.
      const overrides = this.model.planPermissionOverrides[id];
      if (!usePermissionStart) return !this.reviewRequired.has(id) && !(overrides && Object.keys(overrides).length) &&
        !this.previewRequests.has(id);
      if (!preview || this.acceptedPreviews.get(id) !== preview || !this.supportsPlanPermissionPreview() ||
          !Array.isArray(permissions) || preview.version !== displayedVersion ||
          preview.edits !== (edits ? feedSnapshot(edits) : 'none')) return false;
      const rows = feedSnapshot(permissions);
      return rows === preview.rows || rows === preview.cardRows;
    };
    if (!displayedVersion || displayedVersion === '{}' || !matchesPreview()) return this.requestUpdated(id);
    if (!await this.reconcilePlan(id, run) || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    if (!this.planIsFresh(id)) { if (!this.model.error) this.model.error = 'failed'; return false; }
    const planVersion = feedSnapshot(this.plan(id));
    if (displayedVersion !== planVersion || !matchesPreview()) return this.requestUpdated(id);
    if (!this.planCanStart(id)) {
      if (this.planWriteBlocked(id)) this.model.error = 'result_unknown';
      else if (!this.planAllowsWrites()) this.model.error = 'permission_denied';
      if (this.model.error) this.setPlanActionError(id, this.model.error);
      return false;
    }
    const body = Wire.payload(['remember'], [remember]);
    if (edits) body['tasks'] = edits;
    if (usePermissionStart && permissions) {
      const confirmCheck = validateConfirmUnverifiedForStart(permissions, confirmUnverified, this.planOwnerConfirmedFor(id));
      if (!confirmCheck.valid) {
        this.model.error = 'request_updated';
        this.setPlanActionError(id, 'request_updated');
        return false;
      }
      body['permissions'] = permissions;
      if (startReadyOnly) body['start_ready_only'] = true;
      if (confirmCheck.indices.length > 0) body['confirm_unverified'] = confirmCheck.indices;
    }
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route) &&
      !this.planWriteBlocked(id, path) && this.planAllowsWrites() && this.planInScope(id, this.plan(id)) &&
      this.planIsPendingStart(id) && feedSnapshot(this.plan(id)) === planVersion &&
      matchesPreview() && (!usePermissionStart || !!permissions &&
        validateConfirmUnverifiedForStart(permissions, confirmUnverified, this.planOwnerConfirmedFor(id)).valid);
    this.model.error = ''; this.setPlanActionError(id, ''); this.host.markBusy('plan:' + id, true);
    try {
      if (!admit()) {
        if (!this.planAllowsWrites()) { this.model.error = 'permission_denied'; this.setPlanActionError(id, this.model.error); }
        else if (this.host.current(run) && this.host.routeIsCurrent(route)) { this.model.error = 'request_updated'; this.setPlanActionError(id, this.model.error); }
        return false;
      }
      const response = await repository.call(path, 'POST', body, '', admit);
      if (!this.host.current(run)) return false;
      const started = Wire.object(response, 'plan');
      if (Wire.text(started, 'state') !== 'started' || !this.planInScope(id,started)) {
        this.host.markUncertain(path, true); this.model.error = 'result_unknown'; this.setPlanActionError(id, this.model.error);
        await this.reconcilePlan(id, run);
        if (this.host.current(run)) await this.model.refresh();
        return false;
      }
      this.setPlan(id, started); this.host.markUncertain(path, false);
      this.clearPlanPermissionOverrides(id);
      this.model.planPermissionChanged = this.replaceBoolRecord(this.model.planPermissionChanged, id, false);
      await this.model.refresh();
      if (!this.host.current(run)) return false;
      return true;
    } catch (error) {
      if (!this.host.current(run)) return false;
      const data = error as Object as Record<string, Object>;
      if (data['code'] === 'permission_preview_changed') {
        this.clearPlanOwnerConfirmed(id);
        this.model.planPermissionChanged = this.replaceBoolRecord(this.model.planPermissionChanged, id, true);
        this.model.error = 'perm_changed_notice';
        this.setPlanActionError(id, 'perm_changed_notice');
        await this.previewPlanPermissions(id);
        return false;
      }
      if (data['code'] === 'plan_overlap') {
        const userMessage = typeof data['userMessage'] === 'string' ? (data['userMessage'] as string).trim() : '';
        const todoId = typeof data['todoId'] === 'string' ? (data['todoId'] as string).trim() : '';
        this.model.error = 'plan_overlap';
        this.setPlanActionError(id, 'plan_overlap', userMessage, todoId);
        if (this.host.current(run)) await this.host.refreshTodos(run);
        return false;
      }
      this.model.error = this.host.errorKey(error as Error);
      this.setPlanActionError(id, this.model.error);
      if (this.model.error === 'result_unknown') {
        this.host.markUncertain(path, true);
        await this.reconcilePlan(id, run);
      } else if (this.model.error === 'request_updated' || this.model.error === 'unsupported') {
        await this.reconcilePlan(id, run);
      }
      if (this.host.current(run) && (this.model.error === 'result_unknown' || this.model.error === 'request_updated' || this.model.error === 'unsupported')) {
        // A competing device may have started the plan before this response was
        // lost or rejected. Read its linked Todos before presenting a retry path.
        await this.host.refreshTodos(run);
      }
      return false;
    } finally { if (this.host.current(run)) this.host.markBusy('plan:' + id, false); }
  }

  async dismissPlan(id: string, expectedVersion: string = ''): Promise<boolean> {
    const run = this.generation, path = this.planActionPath(id, 'dismiss'), repository = this.repository;
    const route = this.host.routeSnapshot();
    if (!repository || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    const displayedVersion = expectedVersion || feedSnapshot(this.plan(id));
    if (!displayedVersion || displayedVersion === '{}') {
      this.model.error = 'request_updated';
      this.setPlanActionError(id, this.model.error);
      return false;
    }
    if (!await this.reconcilePlan(id, run) || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    if (!this.planIsFresh(id)) { if (!this.model.error) this.model.error = 'failed'; return false; }
    const planVersion = feedSnapshot(this.plan(id));
    if (displayedVersion !== planVersion) {
      this.model.error = 'request_updated';
      this.setPlanActionError(id, this.model.error);
      return false;
    }
    if (!this.planCanDismiss(id)) {
      if (this.planWriteBlocked(id)) this.model.error = 'result_unknown';
      else if (!this.planAllowsWrites()) this.model.error = 'permission_denied';
      if (this.model.error) this.setPlanActionError(id, this.model.error);
      return false;
    }
    const admit = (): boolean => this.host.current(run) && this.repository === repository && this.host.routeIsCurrent(route) &&
      !this.planWriteBlocked(id, path) && this.planAllowsWrites() && this.planInScope(id, this.plan(id)) &&
      this.planState(id) === 'open' && feedSnapshot(this.plan(id)) === planVersion;
    this.model.error = ''; this.setPlanActionError(id, ''); this.host.markBusy('plan:' + id, true);
    try {
      if (!admit()) {
        if (!this.planAllowsWrites()) { this.model.error = 'permission_denied'; this.setPlanActionError(id, this.model.error); }
        else if (this.host.current(run) && this.host.routeIsCurrent(route)) { this.model.error = 'request_updated'; this.setPlanActionError(id, this.model.error); }
        return false;
      }
      const response = await repository.call(path, 'POST', Wire.payload([], []), '', admit);
      if (!this.host.current(run)) return false;
      const dismissed = Wire.object(response, 'plan');
      if (Wire.text(dismissed, 'state') !== 'dismissed' || !this.planInScope(id,dismissed)) {
        this.host.markUncertain(path, true); this.model.error = 'result_unknown'; this.setPlanActionError(id, this.model.error);
        await this.reconcilePlan(id, run); return false;
      }
      this.setPlan(id, dismissed); this.host.markUncertain(path, false);
      await this.model.refresh(); return this.host.current(run);
    } catch (error) {
      if (!this.host.current(run)) return false;
      this.model.error = this.host.errorKey(error as Error);
      this.setPlanActionError(id, this.model.error);
      if (this.model.error === 'result_unknown') this.host.markUncertain(path, true);
      if (this.model.error === 'result_unknown' || this.model.error === 'request_updated' || this.model.error === 'unsupported') await this.reconcilePlan(id, run);
      return false;
    } finally { if (this.host.current(run)) this.host.markBusy('plan:' + id, false); }
  }

  async reconcilePlan(id: string, run: number, publish?: () => boolean): Promise<boolean> {
    const route = this.host.routeSnapshot();
    if (!this.host.current(run) || !this.repository || !this.host.routeIsCurrent(route)) return false;
    // Reads of the same plan can overlap. Only the latest one can authorize a write or clear its spinner.
    const read = ++this.nextRead;
    this.pendingReads.set(id, read);
    const ownsRead = (): boolean => this.host.current(run) && this.pendingReads.get(id) === read;
    const canPublish = (): boolean => ownsRead() && this.host.routeIsCurrent(route) && (!publish || publish());
    this.model.freshPlanIds = updated(this.model.freshPlanIds, id, false);
    const repository = this.repository, original=this.plan(id), origin=Wire.text(original,'conversation');
    const fromAnother=!!origin && origin!==this.model.conversationId;
    const path = this.host.ownerPath('/api/v1/task-plans/' + segment(id));
    this.model.loadingPlanIds = updated(this.model.loadingPlanIds, id, true);
    try {
      const result = await repository.call(path);
      if (!canPublish() || this.repository !== repository) return false;
      const plan = Wire.object(result, 'plan');
      if (Wire.text(plan,'state')==='open' && ['started','dismissed'].includes(this.planState(id))) return false;
      if (!this.planInScope(id,plan) || (fromAnother && Wire.text(this.plan(id),'conversation')!==origin)) {
        if (fromAnother) this.dropPlan(id);
        this.model.error = 'request_updated';
        this.setPlanActionError(id, this.model.error);
        return false;
      }
      this.setPlan(id, plan);
      const state = Wire.text(plan, 'state');
      const actionPath = this.planActionPath(id, 'start');
      const dismissPath = this.planActionPath(id, 'dismiss');
      const permissionPath = this.planActionPath(id, 'permission-start');
      if (state === 'started' || state === 'dismissed' || state === 'open' && !this.client?.operationBlocked(actionPath) &&
          !this.client?.operationBlocked(dismissPath) && !this.client?.operationBlocked(permissionPath)) {
        this.host.markUncertain(actionPath, false);
        this.host.markUncertain(dismissPath, false);
        this.host.markUncertain(permissionPath, false);
      }
      return true;
    } catch (error) {
      if (canPublish()) {
        this.model.error = this.host.errorKey(error as Error);
        if (fromAnother && (this.model.error==='unsupported' || this.model.error==='permission_denied')) this.dropPlan(id);
        this.setPlanActionError(id, this.model.error);
      }
      // Keep the feed snapshot readable, but do not admit writes from a failed current-plan read.
      return false;
    } finally {
      if (ownsRead()) {
        this.pendingReads.delete(id);
        this.model.loadingPlanIds = updated(this.model.loadingPlanIds, id, false);
      }
    }
  }

  async editPlan(id: string): Promise<boolean> {
    const run = this.generation, route = this.host.routeSnapshot();
    if (!this.host.current(run)) return false;
    const permission = this.planAllowsWrites();
    if (!permission) {
      this.model.error = 'permission_denied';
      this.setPlanActionError(id, this.model.error);
      return false;
    }
    if (!await this.refreshPlan(id) || !this.host.current(run) || !this.host.routeIsCurrent(route)) return false;
    if (!this.planAllowsWrites()) {
      this.model.error = 'permission_denied';
      this.setPlanActionError(id, this.model.error);
      return false;
    }
    return this.beginEditPlan(id);
  }

  async refreshPlan(id: string): Promise<boolean> {
    if (!id || !this.host.current(this.generation)) return false;
    const run = this.generation;
    this.model.error = '';
    this.setPlanActionError(id, '');
    return await this.reconcilePlan(id, run) && this.host.current(run) && this.planIsFresh(id);
  }
}
