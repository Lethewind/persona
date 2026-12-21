/**
 * Pure TypeScript Core Tasks Kernel client logic (#19908, #23118).
 *
 * Aligns with:
 * - `web/src/features/tasks/types.ts`
 * - `web/src/features/tasks/api.ts`
 * - `web/src/features/tasks/cache.ts`
 *
 * Uses Harmony-local type names (`TasksKernel*`) so zero type names collide with
 * `schema/wire/task-{core,wait,external-run}.schema.json`.
 * Zero ArkUI imports so Node host tests and ArkTS can import directly.
 */

import type { CardDeliverableLink } from './CardLinks.ts';
import {
  extractDecisionRecordDeliverables,
  extractTaskAskDeliverables,
  extractTodoDetailDeliverables
} from './CardLinks.ts';
import type { TaskIdleInfo } from './TaskIdleReason.ts';
import {
  parseTaskIdle,
  taskIdleCueKey,
  taskStatusLabelKey
} from './TaskIdleReason.ts';
import type { DeliveryVerification } from './DeliveryVerification.ts';
import { parseDeliveryVerificationFromTaskObject } from './DeliveryVerification.ts';
import type { RolePipelineSummaryView } from './RolePipelineWorkflow.ts';
import { parseRolePipelineSummary, rolePipelinePath } from './RolePipelineWorkflow.ts';
export * from './DeliveryVerification.ts';
export * from './InboxSuggestionErrors.ts';
export * from './RolePipelineWorkflow.ts';

export const CAPABILITY_TASKS_CONTRACTS: string = 'tasks_contracts_v1';
export const CAPABILITY_TASKS_INBOX: string = 'tasks_inbox_v1';
export const CAPABILITY_TASKS_SEARCH: string = 'tasks_search_v1';
export const CAPABILITY_TASKS_SUMMARY_V2: string = 'tasks_summary_v2';
export const CAPABILITY_TASKS_WRITE_ACK_V2: string = 'tasks_write_ack_v2';
export const CAPABILITY_TASKS_ROUNDS_V1: string = 'tasks_rounds_v1';
export const CAPABILITY_MODULES: string = 'modules';
export const CAPABILITY_MODULE_PERSONAL_TODOS: string = 'module.personal-todos';

export const TASK_REVISION_HEADER: string = 'X-Persona-Tasks-Revision';
export const TASKS_MANAGER_HEADER: string = 'X-Persona-Manager';
export const TASKS_OP_ID_HEADER: string = 'X-Persona-Op-Id';
export const CORE_TASKS_SEARCH_DEBOUNCE_MS: number = 300;
export const CORE_TASKS_FILTER_STORAGE_KEY: string = 'tasks.filter';

export const CODE_TASK_NOT_FOUND: string = 'task_not_found';
export const CODE_TASKS_CONTRACTS_UNAVAILABLE: string = 'tasks_contracts_unavailable';
export const CODE_TASK_REVISION_UNAVAILABLE: string = 'task_revision_unavailable';
export const CODE_TASK_SEARCH_UNAVAILABLE: string = 'task_search_unavailable';
export const CODE_ASSISTANT_OFFLINE: string = 'assistant_offline';

export type CoreTasksTabFilter = 'active' | 'needs_you' | 'closed';
export type CoreTasksSplitTab = 'core_tasks' | 'personal_todos';

export const CORE_TASKS_TAB_FILTERS: readonly CoreTasksTabFilter[] = ['active', 'needs_you', 'closed'];
export const CORE_TASKS_SPLIT_TABS: readonly CoreTasksSplitTab[] = ['core_tasks', 'personal_todos'];

export type TasksKernelPhase =
  | 'idle'
  | 'working'
  | 'waiting'
  | 'needs_you'
  | 'pending_review'
  | 'done'
  | 'cancelled'
  | 'unknown';

export type TasksKernelWaitKind =
  | 'user'
  | 'external'
  | 'dependency'
  | 'date'
  | 'agent'
  | 'usage_limit'
  | 'parked'
  | 'unknown';

export type TasksKernelPriority = 'high' | 'normal' | 'low';

export interface TasksKernelManagerEntry {
  readonly id: string;
  readonly online: boolean;
  readonly tasks_contracts_v1?: boolean;
  readonly tasks_write_routes_v1?: boolean;
  readonly tasks_inbox_v1?: boolean;
  readonly tasks_search_v1?: boolean;
  readonly tasks_summary_v2?: boolean;
  readonly tasks_write_ack_v2?: boolean;
  readonly tasks_rounds_v1?: boolean;
  readonly module_features?: readonly string[];
}

export interface TasksKernelCapability {
  readonly canRead: boolean;
  readonly canWrite: boolean;
}

export interface TasksKernelCapabilityInput {
  readonly features?: readonly string[];
  readonly roster?: readonly TasksKernelManagerEntry[];
  readonly defaultManager?: string;
  readonly targetManager?: string;
}

export interface TasksKernelWaitPrerequisite {
  readonly id: string;
  readonly title: string;
}

export interface TasksKernelWaitInfo {
  readonly kind: TasksKernelWaitKind;
  readonly rawKind: string;
  readonly reason: string;
  readonly wake_at: string;
  readonly until: string;
  readonly blocked_by?: TasksKernelWaitPrerequisite[];
}

export interface TasksKernelItemSummary {
  readonly id: string;
  readonly manager: string;
  readonly title: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly updated_at: string;
  readonly wait?: TasksKernelWaitInfo;
  readonly idle?: TaskIdleInfo;
  readonly role_pipeline?: RolePipelineSummaryView;
  readonly created_at?: string;
  readonly done_at?: string;
  readonly cancelled_at?: string;
  readonly due_at?: string;
  readonly project?: string;
  readonly effective_direction_id?: string;
  readonly effective_direction_name?: string;
  readonly ask_pending?: boolean;
  readonly quiet?: boolean;
  readonly priority?: TasksKernelPriority;
  readonly rawPriority?: string;
}

export interface TasksKernelWrittenReceipt {
  readonly id: string;
  readonly manager: string;
  readonly title?: string;
  readonly phase?: TasksKernelPhase;
  readonly rawPhase?: string;
  readonly updated_at?: string;
  readonly done_at?: string;
  readonly cancelled_at?: string;
  readonly due_at?: string;
  readonly project?: string;
  readonly priority?: TasksKernelPriority;
  readonly rawPriority?: string;
  readonly quiet?: boolean;
}

export interface TasksKernelRoundsResponse {
  readonly rounds: Record<string, Object>[];
  readonly more: boolean;
}

export interface TasksKernelCounts {
  readonly open: number;
  readonly closed: number;
  readonly needs_you: number;
}

export interface TasksKernelListResponse {
  readonly notModified: boolean;
  readonly tasks: TasksKernelItemSummary[];
  readonly counts: TasksKernelCounts;
  readonly next_cursor: string;
  readonly etag: string;
  readonly revision: string;
}

export interface TasksKernelExternalRunInfo {
  readonly source: string;
  readonly run_id: string;
  readonly status: string;
  readonly updated_at: string;
  readonly summary: string;
  readonly url: string;
}

export interface TasksKernelDecisionItem {
  readonly id: string;
  readonly todo_id: string;
  readonly question: string;
  readonly choice: string;
  readonly reason: string;
  readonly source: string;
  readonly superseded_by: string;
  readonly created_at: string;
  readonly links?: CardDeliverableLink[];
}

export type TasksKernelGateKind = 'todo_done' | 'pr_merged' | 'manual_wait';
export const TASKS_KERNEL_GATE_KINDS: readonly TasksKernelGateKind[] = ['todo_done', 'pr_merged', 'manual_wait'];

export interface TasksKernelGateItem {
  readonly id: string;
  readonly kind: string;
  readonly target: string;
  readonly state: string;
  readonly target_title?: string;
  readonly target_status?: string;
}

export interface TasksKernelDependentItem {
  readonly id: string;
  readonly title: string;
}

export interface TasksKernelGateInput {
  readonly kind: TasksKernelGateKind;
  readonly target: string;
}

export interface TasksKernelLinkItem {
  readonly id: string;
  readonly kind: string;
  readonly role: string;
  readonly label: string;
  readonly url: string;
  readonly delivery_state: string;
}

export interface TasksKernelAskOption {
  readonly label: string;
  readonly leads_to: string;
  readonly execution_permission?: Record<string, Object>;
}

export interface TasksKernelAskInfo {
  readonly verdict: string;
  readonly summary: string;
  readonly question: string;
  readonly headline?: string;
  readonly detail?: string;
  readonly outcome: string;
  readonly recommend: string;
  readonly why_owner?: string;
  readonly cost_of_waiting?: string;
  readonly asked_at: string;
  readonly options: TasksKernelAskOption[];
  readonly links?: CardDeliverableLink[];
}

export interface TasksKernelWaitStateInfo {
  readonly waiting_on: string;
  readonly reason: string;
  readonly until: string;
}

export interface TasksKernelCriterionItem {
  readonly id: string;
  readonly criterion: string;
  readonly state: string;
  readonly evidence: string;
  readonly evidence_at?: string;
  readonly by?: string;
  readonly return_reason?: string;
  readonly stale: boolean;
  readonly observed_state?: string;
  readonly observed_at?: string;
  readonly current_head?: string;
  readonly checked_head?: string;
  readonly artifact_label?: string;
  readonly artifact_url?: string;
}

export interface TasksKernelCriterionProjection {
  readonly criterion: string;
  readonly effectiveState: 'met' | 'expired' | 'pending' | 'open' | 'missing' | 'failed' | 'dropped';
  readonly badgeKey: string;
  readonly evidence: string;
  readonly returnReason?: string;
  readonly observedState?: string;
  readonly observedAt?: string;
  readonly artifactLabel?: string;
  readonly artifactUrl?: string;
  readonly readOnly: boolean;
}

export interface TasksKernelAgentRef {
  readonly session_id: string;
  readonly machine_id: string;
  readonly title?: string;
  readonly cwd?: string;
  readonly agent?: string;
  readonly linked_at?: string;
  readonly released_at?: string;
  readonly dismissed_at?: string;
  readonly start_error?: string;
}

export interface TasksKernelDetailRecord {
  readonly id: string;
  readonly manager: string;
  readonly title: string;
  readonly notes: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly updated_at: string;
  readonly created_at: string;
  readonly done_at: string;
  readonly cancelled_at: string;
  readonly due_at?: string;
  readonly project?: string;
  readonly effective_direction_id?: string;
  readonly effective_direction_name?: string;
  readonly ask_pending?: boolean;
  readonly priority?: TasksKernelPriority;
  readonly rawPriority?: string;
  readonly start_error: string;
  readonly quiet: boolean;
  readonly stage: string;
  readonly stage_kind: string;
  readonly wait?: TasksKernelWaitInfo;
  readonly idle?: TaskIdleInfo;
  readonly wait_state?: TasksKernelWaitStateInfo;
  readonly external_run?: TasksKernelExternalRunInfo;
  readonly ask?: TasksKernelAskInfo;
  readonly role_pipeline?: RolePipelineSummaryView;
  readonly delivery_gate?: string;
  readonly delivery_verification?: DeliveryVerification;
}

export interface TasksKernelDetailResponse {
  readonly task: TasksKernelDetailRecord;
  readonly criteriaCount: number;
  readonly criteriaMetCount: number;
  readonly criteria: TasksKernelCriterionItem[];
  readonly agents: TasksKernelAgentRef[];
  readonly roundsCount: number;
  readonly progressView?: Record<string, Object>;
  readonly progressEntryCount?: number;
  readonly decisions: TasksKernelDecisionItem[];
  readonly links: TasksKernelLinkItem[];
  readonly gates: TasksKernelGateItem[];
  readonly blocks: TasksKernelDependentItem[];
  readonly deliverableLinks?: CardDeliverableLink[];
}

export interface TasksKernelHttpRequest {
  readonly path: string;
  readonly method: string;
  readonly headers: Record<string, string>;
  readonly body?: Record<string, Object>;
}

const KNOWN_PHASES: readonly string[] = [
  'idle',
  'working',
  'waiting',
  'needs_you',
  'pending_review',
  'done',
  'cancelled'
];

const KNOWN_WAIT_KINDS: readonly string[] = [
  'user',
  'external',
  'dependency',
  'date',
  'agent',
  'usage_limit',
  'parked'
];

function asObj(raw: Object | undefined | null): Record<string, Object> | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object> | undefined, key: string, fallback: string = ''): string {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'string' ? v : fallback;
}

function asInt(obj: Record<string, Object> | undefined, key: string, fallback: number = 0): number {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.max(0, Math.trunc(v)) : fallback;
}

function asBool(obj: Record<string, Object> | undefined, key: string, fallback: boolean = false): boolean {
  if (!obj) return fallback;
  const v = obj[key];
  return typeof v === 'boolean' ? v : fallback;
}

function enc(value: string): string {
  return encodeURIComponent(value);
}

export function normalizeTasksKernelPhase(raw: string | undefined | null): TasksKernelPhase {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_PHASES.includes(clean) ? (clean as TasksKernelPhase) : 'unknown';
}

export function normalizeTasksKernelWaitKind(raw: string | undefined | null): TasksKernelWaitKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_WAIT_KINDS.includes(clean) ? (clean as TasksKernelWaitKind) : 'unknown';
}

export function isTerminalCoreTaskPhase(phase: string | undefined | null): boolean {
  const normalized = normalizeTasksKernelPhase(phase);
  return normalized === 'done' || normalized === 'cancelled';
}

export function coreTaskPhaseLabelKey(phase: string | undefined | null): string {
  const normalized = normalizeTasksKernelPhase(phase);
  return 'core_tasks_phase_' + normalized;
}

export function coreTaskWaitLabelKey(kind: string | undefined | null): string {
  const normalized = normalizeTasksKernelWaitKind(kind);
  return 'core_tasks_wait_' + normalized;
}

export function coreTaskPhaseTone(phase: string | undefined | null): 'needs' | 'working' | 'unread' | 'teal' | 'neutral' {
  const normalized = normalizeTasksKernelPhase(phase);
  if (normalized === 'needs_you') return 'needs';
  if (normalized === 'working' || normalized === 'waiting') return 'working';
  if (normalized === 'pending_review') return 'unread';
  if (normalized === 'done') return 'teal';
  return 'neutral';
}

// Use the target's own routes. A merged list needs read support from every online Manager.
export function resolveTasksCapability(input: TasksKernelCapabilityInput): TasksKernelCapability {
  const roster = input.roster || [];
  const target = (input.targetManager || input.defaultManager || '').trim();
  if (target) {
    const entry = roster.find((m: TasksKernelManagerEntry) => m.id === target);
    const canRead = entry?.online === true && entry.tasks_contracts_v1 === true;
    return { canRead, canWrite: canRead && entry?.tasks_write_routes_v1 === true };
  }
  const online = roster.filter((m: TasksKernelManagerEntry) => m.online);
  const canRead = roster.length === 0
    ? input.features?.includes(CAPABILITY_TASKS_CONTRACTS) === true
    : online.length > 0 && online.every((m: TasksKernelManagerEntry) => m.tasks_contracts_v1 === true);
  return { canRead, canWrite: false };
}

export function isTaskNotFound(status: number, code: string = ''): boolean {
  return status === 404 && code.trim() === CODE_TASK_NOT_FOUND;
}

export function isTasksContractsUnavailable(status: number, code: string = ''): boolean {
  return status === 409 && code.trim() === CODE_TASKS_CONTRACTS_UNAVAILABLE;
}

export function isTaskSearchUnavailable(status: number, code: string = ''): boolean {
  return status === 409 && code.trim() === CODE_TASK_SEARCH_UNAVAILABLE;
}

export function isTaskManagerOffline(status: number, code: string = ''): boolean {
  return status === 503 && code.trim() === CODE_ASSISTANT_OFFLINE;
}

/**
 * Checks whether the target manager (or every online manager on a merged view) advertises
 * `tasks_search_v1` in the roster (`#25673` / `#25938`). Never trusts hello/features alone.
 */
export function supportsCoreTasksSearch(input: TasksKernelCapabilityInput): boolean {
  const roster = input.roster || [];
  if (roster.length === 0) return false;
  const target = (input.targetManager || '').trim();
  if (target) {
    const entry = roster.find((m: TasksKernelManagerEntry) => m.id.trim() === target);
    return !!entry && entry.online === true && entry.tasks_search_v1 === true;
  }
  const online = roster.filter((m: TasksKernelManagerEntry) => m.online === true);
  return online.length > 0 && online.every((m: TasksKernelManagerEntry) => m.tasks_search_v1 === true);
}

function hasRosterFlag(input: TasksKernelCapabilityInput, featureName: string, check: (m: TasksKernelManagerEntry) => boolean): boolean {
  const roster = input.roster || [];
  if (roster.length === 0) {
    return input.features?.includes(featureName) === true;
  }
  const target = (input.targetManager || '').trim();
  if (target) {
    const entry = roster.find((m: TasksKernelManagerEntry) => m.id.trim() === target);
    return !!entry && entry.online === true && check(entry);
  }
  const online = roster.filter((m: TasksKernelManagerEntry) => m.online === true);
  return online.length > 0 && online.every(check);
}

export function supportsTasksSummaryV2(input: TasksKernelCapabilityInput): boolean {
  return hasRosterFlag(input, CAPABILITY_TASKS_SUMMARY_V2, (m: TasksKernelManagerEntry) => m.tasks_summary_v2 === true);
}

export function supportsTasksWriteAckV2(input: TasksKernelCapabilityInput): boolean {
  return hasRosterFlag(input, CAPABILITY_TASKS_WRITE_ACK_V2, (m: TasksKernelManagerEntry) => m.tasks_write_ack_v2 === true);
}

export function supportsTasksRoundsV1(input: TasksKernelCapabilityInput): boolean {
  return hasRosterFlag(input, CAPABILITY_TASKS_ROUNDS_V1, (m: TasksKernelManagerEntry) => m.tasks_rounds_v1 === true);
}

export function normalizeRememberedCoreTasksFilter(raw: string | undefined | null): CoreTasksTabFilter {
  const clean = (raw || '').trim();
  if (CORE_TASKS_TAB_FILTERS.includes(clean as CoreTasksTabFilter)) {
    return clean as CoreTasksTabFilter;
  }
  return 'active';
}

export function buildTasksManagerHeaders(
  manager?: string,
  extra?: Record<string, string>,
  defaultOwner?: string
): Record<string, string> {
  const headers: Record<string, string> = {};
  const clean = (manager || '').trim();
  const def = (defaultOwner || '').trim();
  if (clean) {
    headers[TASKS_MANAGER_HEADER] = (clean === '__default__' || (def && clean === def)) ? '' : clean;
  }
  if (extra) {
    for (const k of Object.keys(extra)) {
      if (extra[k]) headers[k] = extra[k];
    }
  }
  return headers;
}

export function buildCoreTasksListRequest(opts: {
  filter?: CoreTasksTabFilter;
  limit?: number;
  cursor?: string;
  search?: string;
  manager?: string;
  etag?: string;
} = {}): TasksKernelHttpRequest {
  const params: string[] = [];
  if (opts.filter && CORE_TASKS_TAB_FILTERS.includes(opts.filter)) {
    params.push('filter=' + enc(opts.filter));
  }
  if (opts.limit !== undefined && Number.isFinite(opts.limit) && opts.limit > 0) {
    params.push('limit=' + enc(String(Math.trunc(opts.limit))));
  }
  if (opts.cursor && opts.cursor.trim()) {
    params.push('cursor=' + enc(opts.cursor.trim()));
  }
  const trimmedSearch = (opts.search || '').trim();
  if (trimmedSearch) {
    params.push('q=' + enc(trimmedSearch));
  }
  const path = '/api/v1/tasks' + (params.length > 0 ? '?' + params.join('&') : '');
  const extra: Record<string, string> = {};
  if (opts.etag && opts.etag.trim()) {
    extra['If-None-Match'] = opts.etag.trim();
  }
  return {
    path,
    method: 'GET',
    headers: buildTasksManagerHeaders(opts.manager, extra)
  };
}

export function buildCoreTasksRevisionRequest(opts: {
  manager?: string;
  etag?: string;
} = {}): TasksKernelHttpRequest {
  const extra: Record<string, string> = {};
  if (opts.etag && opts.etag.trim()) {
    extra['If-None-Match'] = opts.etag.trim();
  }
  return {
    path: '/api/v1/tasks/revision',
    method: 'GET',
    headers: buildTasksManagerHeaders(opts.manager, extra)
  };
}

export function buildCoreTaskDetailRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'GET',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskTimelineRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/timeline',
    method: 'GET',
    headers: buildTasksManagerHeaders(manager)
  };
}

/** Canonical paged conversation-rounds request (`GET /api/v1/tasks/{id}/rounds`, #34925, #35250). */
export function buildCoreTaskRoundsRequest(
  id: string,
  opts: { readonly manager?: string; readonly limit?: number; readonly before?: string } = {}
): TasksKernelHttpRequest {
  const params: string[] = [];
  if (opts.limit !== undefined && Number.isFinite(opts.limit)) {
    const n = Math.trunc(opts.limit);
    if (n > 0) params.push('limit=' + enc(String(n)));
  }
  if (opts.before && opts.before.trim()) {
    params.push('before=' + enc(opts.before.trim()));
  }
  const qs = params.length > 0 ? '?' + params.join('&') : '';
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/rounds' + qs,
    method: 'GET',
    headers: buildTasksManagerHeaders(opts.manager)
  };
}

export function parseCoreTaskRoundsResponse(raw: Record<string, Object> | undefined): TasksKernelRoundsResponse {
  const roundsRaw = raw && Array.isArray(raw['rounds']) ? (raw['rounds'] as Object[]) : [];
  const rounds: Record<string, Object>[] = [];
  for (let i = 0; i < roundsRaw.length; i++) {
    const obj = asObj(roundsRaw[i]);
    if (obj) rounds.push(obj);
  }
  return {
    rounds,
    more: raw ? asBool(raw, 'more') : false
  };
}

export function buildCoreTaskPipelineRequest(todoId: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: rolePipelinePath(todoId),
    method: 'GET',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskCreateRequest(
  title: string,
  notes: string = '',
  manager?: string,
  opId: string = ''
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['title'] = title.trim();
  if (notes !== undefined && notes.length > 0) {
    body['notes'] = notes;
  }
  const extra: Record<string, string> = {};
  if (opId.trim()) extra[TASKS_OP_ID_HEADER] = opId.trim();
  return {
    path: '/api/v1/tasks',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager, extra),
    body
  };
}

export function buildCoreTaskEditRequest(
  id: string,
  patch: { readonly title?: string; readonly notes?: string; readonly done?: boolean },
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  if (patch.title !== undefined) body['title'] = patch.title;
  if (patch.notes !== undefined) body['notes'] = patch.notes;
  if (patch.done !== undefined) body['done'] = patch.done;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'PATCH',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskDeleteRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskQuietRequest(id: string, quiet: boolean, manager?: string): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['quiet'] = quiet;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/quiet',
    method: 'PUT',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskSeenRequest(id: string, seen: boolean, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/seen',
    method: seen ? 'PUT' : 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskAcceptRequest(
  id: string,
  input: {
    readonly asked_at: string;
    readonly option?: string;
    readonly response?: string;
    readonly execution_mode?: string;
    readonly execution_revision?: string;
  },
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['asked_at'] = input.asked_at;
  if (input.option !== undefined) body['option'] = input.option;
  if (input.response !== undefined) body['response'] = input.response;
  if (input.execution_mode) body['execution_mode'] = input.execution_mode;
  if (input.execution_revision) body['execution_revision'] = input.execution_revision;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/accept',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskDoneCheckRequest(id: string, apply: boolean = true, manager?: string): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['apply'] = apply;
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/done-check',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskRetryRequest(id: string, manager?: string): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/retry',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskAddGateRequest(
  id: string,
  input: TasksKernelGateInput,
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['kind'] = input.kind;
  body['target'] = (input.target || '').trim();
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/gates',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
}

export function buildCoreTaskSatisfyGateRequest(
  id: string,
  gateId: string,
  manager?: string
): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/gates/' + enc((gateId || '').trim()) + '/satisfy',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function buildCoreTaskRemoveGateRequest(
  id: string,
  gateId: string,
  manager?: string
): TasksKernelHttpRequest {
  return {
    path: '/api/v1/tasks/' + enc((id || '').trim()) + '/gates/' + enc((gateId || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
}

export function extractTasksHttpHeaders(
  headers: Record<string, string | readonly string[] | undefined> | undefined
): { readonly etag: string; readonly revision: string } {
  if (!headers) return { etag: '', revision: '' };
  let etag = '';
  let revision = '';
  for (const key of Object.keys(headers)) {
    const lower = key.toLowerCase();
    const rawVal = headers[key];
    const val = typeof rawVal === 'string'
      ? rawVal.trim()
      : Array.isArray(rawVal) && rawVal.length > 0 && typeof rawVal[0] === 'string'
        ? rawVal[0].trim()
        : '';
    if (lower === 'etag' && val) etag = val;
    if (lower === TASK_REVISION_HEADER.toLowerCase() && val) revision = val;
  }
  return { etag, revision };
}

function parseTaskWait(raw: Object | undefined): TasksKernelWaitInfo | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const rawKind = asStr(obj, 'kind').trim();
  if (!rawKind) return undefined;
  const blockedRaw = Array.isArray(obj['blocked_by']) ? (obj['blocked_by'] as Object[]) : [];
  const blockedBy: TasksKernelWaitPrerequisite[] = [];
  const seenBlocked = new Set<string>();
  for (let i = 0; i < blockedRaw.length; i++) {
    const pObj = asObj(blockedRaw[i]);
    if (!pObj) continue;
    const pId = asStr(pObj, 'id').trim();
    const pTitle = asStr(pObj, 'title').trim();
    if (!pId || seenBlocked.has(pId)) continue;
    seenBlocked.add(pId);
    blockedBy.push({ id: pId, title: pTitle });
  }
  return {
    kind: normalizeTasksKernelWaitKind(rawKind),
    rawKind,
    reason: asStr(obj, 'reason').trim(),
    wake_at: asStr(obj, 'wake_at').trim(),
    until: asStr(obj, 'until').trim(),
    blocked_by: blockedBy.length > 0 ? blockedBy : undefined
  };
}

function parseCoreTaskPriorityField(raw: Object | undefined): { priority?: TasksKernelPriority; rawPriority?: string } {
  const text = typeof raw === 'string' ? raw.trim() : '';
  if (!text) return {};
  if (text === 'high' || text === 'normal' || text === 'low') {
    return { priority: text as TasksKernelPriority, rawPriority: text };
  }
  // Preserve unknown server vocabulary verbatim without forging it into a known priority.
  return { rawPriority: text };
}

function nullableTrimmedString(obj: Record<string, Object> | undefined, key: string): string {
  if (!obj) return '';
  const val = obj[key];
  if (val === null || val === undefined) return '';
  return typeof val === 'string' ? val.trim() : '';
}

function normalizeCancelledAt(phase: TasksKernelPhase, cancelledAt: string, doneAt: string): string {
  if (cancelledAt) return cancelledAt;
  return phase === 'cancelled' && doneAt ? doneAt : '';
}

export function parseCoreTaskSummary(raw: Object | undefined): TasksKernelItemSummary | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const id = asStr(obj, 'id').trim();
  if (!id) return undefined;
  const rawPhase = asStr(obj, 'phase').trim();
  const phase = normalizeTasksKernelPhase(rawPhase);
  const doneAt = nullableTrimmedString(obj, 'done_at');
  const cancelledAt = normalizeCancelledAt(phase, nullableTrimmedString(obj, 'cancelled_at'), doneAt);
  const prio = parseCoreTaskPriorityField(obj['priority']);
  return {
    id,
    manager: asStr(obj, 'manager').trim(),
    title: asStr(obj, 'title'),
    phase,
    rawPhase,
    updated_at: asStr(obj, 'updated_at').trim(),
    wait: parseTaskWait(obj['wait']),
    idle: parseTaskIdle(obj['idle']),
    role_pipeline: parseRolePipelineSummary(obj['role_pipeline']),
    created_at: nullableTrimmedString(obj, 'created_at') || undefined,
    done_at: doneAt || undefined,
    cancelled_at: cancelledAt || undefined,
    due_at: nullableTrimmedString(obj, 'due_at') || undefined,
    project: nullableTrimmedString(obj, 'project') || undefined,
    effective_direction_id: nullableTrimmedString(obj, 'effective_direction_id') || undefined,
    effective_direction_name: nullableTrimmedString(obj, 'effective_direction_name') || undefined,
    ask_pending: obj['ask_pending'] === true ? true : (obj['ask_pending'] === false ? false : undefined),
    quiet: obj['quiet'] === true ? true : (obj['quiet'] === false ? false : undefined),
    priority: prio.priority,
    rawPriority: prio.rawPriority
  };
}

export function parseTasksKernelWritten(raw: Object | undefined): TasksKernelWrittenReceipt | undefined {
  const root = asObj(raw);
  const taskObj = asObj(root ? root['task'] : undefined) || root;
  if (!taskObj) return undefined;
  const id = asStr(taskObj, 'id').trim();
  if (!id) return undefined;
  const hasPhase = taskObj['phase'] !== undefined && taskObj['phase'] !== null && asStr(taskObj, 'phase').trim() !== '';
  const rawPhase = hasPhase ? asStr(taskObj, 'phase').trim() : undefined;
  const phase = rawPhase !== undefined ? normalizeTasksKernelPhase(rawPhase) : undefined;
  const hasDone = Object.keys(taskObj).includes('done_at');
  const doneAt = hasDone ? nullableTrimmedString(taskObj, 'done_at') : undefined;
  const hasCancelled = Object.keys(taskObj).includes('cancelled_at');
  const rawCancelled = hasCancelled ? nullableTrimmedString(taskObj, 'cancelled_at') : undefined;
  const cancelledAt = hasCancelled ? rawCancelled : undefined;
  const hasPriority = Object.keys(taskObj).includes('priority');
  const prio = hasPriority ? parseCoreTaskPriorityField(taskObj['priority']) : undefined;
  return {
    id,
    manager: asStr(taskObj, 'manager').trim(),
    title: Object.keys(taskObj).includes('title') ? asStr(taskObj, 'title') : undefined,
    phase,
    rawPhase,
    updated_at: Object.keys(taskObj).includes('updated_at') ? nullableTrimmedString(taskObj, 'updated_at') : undefined,
    done_at: doneAt,
    cancelled_at: cancelledAt,
    due_at: Object.keys(taskObj).includes('due_at') ? nullableTrimmedString(taskObj, 'due_at') : undefined,
    project: Object.keys(taskObj).includes('project') ? nullableTrimmedString(taskObj, 'project') : undefined,
    priority: prio ? prio.priority : undefined,
    rawPriority: hasPriority ? (prio && prio.rawPriority !== undefined ? prio.rawPriority : '') : undefined,
    quiet: typeof taskObj['quiet'] === 'boolean' ? (taskObj['quiet'] as boolean) : undefined
  };
}

export function applyTaskWrittenToSummary(
  row: TasksKernelItemSummary,
  written: TasksKernelWrittenReceipt
): TasksKernelItemSummary {
  if (row.id !== written.id || (written.manager && row.manager && row.manager !== written.manager)) {
    return row;
  }
  const nextPhase = written.phase !== undefined ? written.phase : row.phase;
  const isTerminal = nextPhase === 'done' || nextPhase === 'cancelled';
  const reopened = written.phase !== undefined && !isTerminal;
  const nextDoneAt = written.done_at !== undefined
    ? (written.done_at || undefined)
    : (reopened ? undefined : row.done_at);
  const nextCancelledRaw = written.cancelled_at !== undefined
    ? written.cancelled_at
    : (reopened ? '' : (row.cancelled_at || ''));
  const nextCancelled = normalizeCancelledAt(nextPhase, nextCancelledRaw, nextDoneAt || '');
  return {
    id: row.id,
    manager: written.manager || row.manager,
    title: written.title !== undefined ? written.title : row.title,
    phase: nextPhase,
    rawPhase: written.rawPhase !== undefined ? written.rawPhase : row.rawPhase,
    updated_at: written.updated_at !== undefined && written.updated_at !== '' ? written.updated_at : row.updated_at,
    wait: row.wait,
    idle: row.idle,
    role_pipeline: row.role_pipeline,
    created_at: row.created_at,
    done_at: nextDoneAt,
    cancelled_at: nextCancelled || undefined,
    due_at: written.due_at !== undefined ? (written.due_at || undefined) : row.due_at,
    project: written.project !== undefined ? (written.project || undefined) : row.project,
    effective_direction_id: row.effective_direction_id,
    effective_direction_name: row.effective_direction_name,
    ask_pending: row.ask_pending,
    quiet: written.quiet !== undefined ? written.quiet : row.quiet,
    priority: written.priority !== undefined ? written.priority : (written.rawPriority !== undefined ? undefined : row.priority),
    rawPriority: written.rawPriority !== undefined ? (written.rawPriority || undefined) : row.rawPriority
  };
}

export function parseCoreTasksListResponse(
  raw: Record<string, Object> | undefined,
  status: number = 200,
  headers: Record<string, string | readonly string[] | undefined> = {},
  previousEtag: string = '',
  previousRevision: string = ''
): TasksKernelListResponse {
  const meta = extractTasksHttpHeaders(headers);
  if (status === 304) {
    return {
      notModified: true,
      tasks: [],
      counts: { open: 0, closed: 0, needs_you: 0 },
      next_cursor: '',
      etag: meta.etag || previousEtag,
      revision: meta.revision || previousRevision
    };
  }
  const tasksRaw = raw && Array.isArray(raw['tasks']) ? (raw['tasks'] as Object[]) : [];
  const tasks: TasksKernelItemSummary[] = [];
  for (const row of tasksRaw) {
    const parsed = parseCoreTaskSummary(row);
    if (parsed) tasks.push(parsed);
  }
  const countsObj = asObj(raw ? raw['counts'] : undefined);
  return {
    notModified: false,
    tasks,
    counts: {
      open: asInt(countsObj, 'open'),
      closed: asInt(countsObj, 'closed'),
      needs_you: asInt(countsObj, 'needs_you')
    },
    next_cursor: asStr(raw, 'next_cursor').trim(),
    etag: meta.etag,
    revision: meta.revision
  };
}

export function parseCoreTaskDetailResponse(
  raw: Record<string, Object> | undefined
): TasksKernelDetailResponse | undefined {
  const taskObj = asObj(raw ? raw['task'] : undefined);
  if (!taskObj) return undefined;
  const id = asStr(taskObj, 'id').trim();
  if (!id) return undefined;

  const rawPhase = asStr(taskObj, 'phase').trim();
  const waitStateObj = asObj(taskObj['wait_state']);
  const waitState: TasksKernelWaitStateInfo | undefined = waitStateObj
    ? {
        waiting_on: asStr(waitStateObj, 'waiting_on').trim(),
        reason: asStr(waitStateObj, 'reason').trim(),
        until: asStr(waitStateObj, 'until').trim()
      }
    : undefined;

  const extObj = asObj(taskObj['external_run']);
  const externalRun: TasksKernelExternalRunInfo | undefined = extObj && asStr(extObj, 'source').trim()
    ? {
        source: asStr(extObj, 'source').trim(),
        run_id: asStr(extObj, 'run_id').trim(),
        status: asStr(extObj, 'status').trim(),
        updated_at: asStr(extObj, 'updated_at').trim(),
        summary: asStr(extObj, 'summary').trim(),
        url: asStr(extObj, 'url').trim()
      }
    : undefined;

  const askObj = asObj(taskObj['ask']);
  const askOptionsRaw = askObj && Array.isArray(askObj['options']) ? (askObj['options'] as Object[]) : [];
  const askOptions: TasksKernelAskOption[] = [];
  for (const rawOpt of askOptionsRaw) {
    const optObj = asObj(rawOpt);
    const label = asStr(optObj, 'label').trim();
    if (label) {
      const execRaw = asObj(optObj?.['execution_permission']);
      askOptions.push({
        label,
        leads_to: asStr(optObj, 'leads_to').trim(),
        execution_permission: execRaw ? execRaw : undefined
      });
    }
  }
  const askLinks = extractTaskAskDeliverables(askObj, id);
  const ask: TasksKernelAskInfo | undefined = askObj && (asStr(askObj, 'verdict').trim() || asStr(askObj, 'question').trim() || askLinks.length > 0)
    ? {
        verdict: asStr(askObj, 'verdict').trim(),
        summary: asStr(askObj, 'summary').trim(),
        question: asStr(askObj, 'question').trim(),
        headline: asStr(askObj, 'headline').trim() || undefined,
        detail: asStr(askObj, 'detail').trim() || undefined,
        outcome: asStr(askObj, 'outcome').trim(),
        recommend: asStr(askObj, 'recommend').trim(),
        why_owner: asStr(askObj, 'why_owner').trim() || undefined,
        cost_of_waiting: asStr(askObj, 'cost_of_waiting').trim() || undefined,
        asked_at: asStr(askObj, 'asked_at').trim(),
        options: askOptions,
        links: askLinks
      }
    : undefined;

  const criteriaRaw = raw && Array.isArray(raw['criteria'])
    ? (raw['criteria'] as Object[])
    : Array.isArray(taskObj['criteria'])
      ? (taskObj['criteria'] as Object[])
      : [];
  const criteria: TasksKernelCriterionItem[] = [];
  let criteriaMet = 0;
  for (let i = 0; i < criteriaRaw.length; i++) {
    const cObj = asObj(criteriaRaw[i]);
    if (!cObj) continue;
    const text = asStr(cObj, 'criterion').trim() || asStr(cObj, 'text').trim() || asStr(cObj, 'title').trim();
    const state = asStr(cObj, 'state').trim().toLowerCase() || (asBool(cObj, 'met') ? 'met' : 'open');
    const staleFlag = asBool(cObj, 'stale');
    if ((asBool(cObj, 'met') || state === 'met') && !staleFlag) criteriaMet++;
    const artifactsRaw = Array.isArray(cObj['artifacts']) ? (cObj['artifacts'] as Object[]) : [];
    let artLabel = '';
    let artUrl = '';
    let observedState = asStr(cObj, 'observed_state').trim();
    let observedAt = asStr(cObj, 'observed_at').trim();
    let artifactStale = staleFlag;
    for (const artItem of artifactsRaw) {
      const aObj = asObj(artItem);
      if (!aObj) continue;
      if (aObj['stale'] === true) artifactStale = true;
      if (!artLabel) artLabel = asStr(aObj, 'label').trim();
      if (!artUrl) artUrl = asStr(aObj, 'url').trim();
      if (!observedState) observedState = asStr(aObj, 'observed_state').trim();
      if (!observedAt) observedAt = asStr(aObj, 'observed_at').trim();
    }
    criteria.push({
      id: asStr(cObj, 'id').trim() || ('c:' + String(i)),
      criterion: text,
      state,
      evidence: asStr(cObj, 'evidence').trim(),
      evidence_at: asStr(cObj, 'evidence_at').trim() || undefined,
      by: asStr(cObj, 'by').trim() || undefined,
      return_reason: asStr(cObj, 'return_reason').trim() || undefined,
      stale: artifactStale,
      observed_state: observedState || undefined,
      observed_at: observedAt || undefined,
      current_head: asStr(cObj, 'current_head').trim() || undefined,
      checked_head: asStr(cObj, 'checked_head').trim() || undefined,
      artifact_label: artLabel || undefined,
      artifact_url: artUrl || undefined
    });
  }

  const agentsRaw = Array.isArray(taskObj['agents'])
    ? (taskObj['agents'] as Object[])
    : raw && Array.isArray(raw['agents'])
      ? (raw['agents'] as Object[])
      : [];
  const agents: TasksKernelAgentRef[] = [];
  for (const ag of agentsRaw) {
    const aObj = asObj(ag);
    if (!aObj) continue;
    const sessionId = asStr(aObj, 'session_id').trim();
    const machineId = asStr(aObj, 'machine_id').trim();
    if (!sessionId && !machineId) continue;
    agents.push({
      session_id: sessionId,
      machine_id: machineId,
      title: asStr(aObj, 'title').trim() || undefined,
      cwd: asStr(aObj, 'cwd').trim() || undefined,
      agent: asStr(aObj, 'agent').trim() || undefined,
      linked_at: asStr(aObj, 'linked_at').trim() || undefined,
      released_at: asStr(aObj, 'released_at').trim() || undefined,
      dismissed_at: asStr(aObj, 'dismissed_at').trim() || undefined,
      start_error: asStr(aObj, 'start_error').trim() || undefined
    });
  }

  const roundsRaw = raw && Array.isArray(raw['rounds']) ? (raw['rounds'] as Object[]) : [];

  const decisionsRaw = raw && Array.isArray(raw['decisions']) ? (raw['decisions'] as Object[]) : [];
  const decisions: TasksKernelDecisionItem[] = [];
  for (const d of decisionsRaw) {
    const dObj = asObj(d);
    const dId = asStr(dObj, 'id').trim();
    if (!dId) continue;
    decisions.push({
      id: dId,
      todo_id: asStr(dObj, 'todo_id').trim(),
      question: asStr(dObj, 'question').trim(),
      choice: asStr(dObj, 'choice').trim(),
      reason: asStr(dObj, 'reason').trim(),
      source: asStr(dObj, 'source').trim(),
      superseded_by: asStr(dObj, 'superseded_by').trim(),
      created_at: asStr(dObj, 'created_at').trim(),
      links: extractDecisionRecordDeliverables(dObj, asStr(dObj, 'todo_id').trim() || id)
    });
  }

  const linksRaw = raw && Array.isArray(raw['links']) ? (raw['links'] as Object[]) : [];
  const links: TasksKernelLinkItem[] = [];
  for (const l of linksRaw) {
    const lObj = asObj(l);
    const lId = asStr(lObj, 'id').trim();
    if (!lId) continue;
    links.push({
      id: lId,
      kind: asStr(lObj, 'kind').trim(),
      role: asStr(lObj, 'role').trim(),
      label: asStr(lObj, 'label').trim(),
      url: asStr(lObj, 'url').trim(),
      delivery_state: asStr(lObj, 'delivery_state').trim()
    });
  }

  const gatesRaw = raw && Array.isArray(raw['gates']) ? (raw['gates'] as Object[]) : [];
  const gates: TasksKernelGateItem[] = [];
  for (const g of gatesRaw) {
    const gObj = asObj(g);
    const gId = asStr(gObj, 'id').trim();
    if (!gId) continue;
    const targetTitle = asStr(gObj, 'target_title').trim();
    const targetStatus = asStr(gObj, 'target_status').trim().toLowerCase();
    gates.push({
      id: gId,
      kind: asStr(gObj, 'kind').trim(),
      target: asStr(gObj, 'target').trim(),
      state: asStr(gObj, 'state').trim(),
      target_title: targetTitle || undefined,
      target_status: targetStatus || undefined
    });
  }

  const blocksRaw = raw && Array.isArray(raw['blocks']) ? (raw['blocks'] as Object[]) : [];
  const blocks: TasksKernelDependentItem[] = [];
  const seenBlocks = new Set<string>();
  for (const b of blocksRaw) {
    const bObj = asObj(b);
    const bId = asStr(bObj, 'id').trim();
    const bTitle = asStr(bObj, 'title').trim();
    if (!bId || !bTitle || seenBlocks.has(bId)) continue;
    seenBlocks.add(bId);
    blocks.push({ id: bId, title: bTitle });
  }

  const rawLinksObjs: Record<string, Object>[] = [];
  for (const l of linksRaw) {
    const lObj = asObj(l);
    if (lObj) rawLinksObjs.push(lObj);
  }
  const deliverableLinks = extractTodoDetailDeliverables(taskObj, askObj, rawLinksObjs);

  const detailPhase = normalizeTasksKernelPhase(rawPhase);
  const detailDoneAt = nullableTrimmedString(taskObj, 'done_at');
  const detailCancelledAt = normalizeCancelledAt(detailPhase, nullableTrimmedString(taskObj, 'cancelled_at'), detailDoneAt);
  const detailPrio = parseCoreTaskPriorityField(taskObj['priority']);
  const viewObj = asObj(raw ? raw['view'] : undefined);
  return {
    task: {
      id,
      manager: asStr(taskObj, 'manager').trim(),
      title: asStr(taskObj, 'title'),
      notes: asStr(taskObj, 'notes'),
      phase: detailPhase,
      rawPhase,
      updated_at: asStr(taskObj, 'updated_at').trim(),
      created_at: nullableTrimmedString(taskObj, 'created_at'),
      done_at: detailDoneAt,
      cancelled_at: detailCancelledAt,
      due_at: nullableTrimmedString(taskObj, 'due_at') || undefined,
      project: nullableTrimmedString(taskObj, 'project') || undefined,
      effective_direction_id: nullableTrimmedString(taskObj, 'effective_direction_id') || undefined,
      effective_direction_name: nullableTrimmedString(taskObj, 'effective_direction_name') || undefined,
      ask_pending: taskObj['ask_pending'] === true ? true : (taskObj['ask_pending'] === false ? false : undefined),
      priority: detailPrio.priority,
      rawPriority: detailPrio.rawPriority,
      start_error: asStr(taskObj, 'start_error').trim(),
      quiet: asBool(taskObj, 'quiet'),
      stage: asStr(taskObj, 'stage').trim(),
      stage_kind: asStr(taskObj, 'stage_kind').trim(),
      wait: parseTaskWait(taskObj['wait']),
      idle: parseTaskIdle(taskObj['idle']),
      wait_state: waitState,
      external_run: externalRun,
      ask,
      role_pipeline: parseRolePipelineSummary(taskObj['role_pipeline']),
      delivery_gate: asStr(taskObj, 'delivery_gate').trim() || undefined,
      delivery_verification: parseDeliveryVerificationFromTaskObject(taskObj, raw)
    },
    criteriaCount: criteriaRaw.length,
    criteriaMetCount: criteriaMet,
    criteria,
    agents,
    roundsCount: roundsRaw.length,
    progressView: viewObj || undefined,
    progressEntryCount: parseProgressEntryCount(viewObj),
    decisions,
    links,
    gates,
    blocks,
    deliverableLinks
  };
}

export function matchesCoreTaskFilter(
  task: TasksKernelItemSummary,
  filter: CoreTasksTabFilter,
  query: string = ''
): boolean {
  const terminal = isTerminalCoreTaskPhase(task.phase);
  if (filter === 'active' && terminal) return false;
  if (filter === 'needs_you' && task.phase !== 'needs_you') return false;
  if (filter === 'closed' && !terminal) return false;

  const q = query.trim().toLocaleLowerCase();
  if (!q) return true;
  // Client loaded-row search inspects title only; full title+notes search runs on supporting managers via `q=`.
  return task.title.toLocaleLowerCase().includes(q);
}

export function filterCoreTaskSummaries(
  tasks: readonly TasksKernelItemSummary[],
  filter: CoreTasksTabFilter,
  query: string = ''
): TasksKernelItemSummary[] {
  return tasks.filter((task: TasksKernelItemSummary) => matchesCoreTaskFilter(task, filter, query));
}

export function coreTaskCompositeKey(manager: string, id: string): string {
  return (manager || '').trim() + '\u0000' + (id || '').trim();
}

export function mergeCoreTaskPages(
  existing: readonly TasksKernelItemSummary[],
  incoming: readonly TasksKernelItemSummary[]
): TasksKernelItemSummary[] {
  const seen = new Set<string>();
  const out: TasksKernelItemSummary[] = [];
  for (const item of existing) {
    const key = coreTaskCompositeKey(item.manager, item.id);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  for (const item of incoming) {
    const key = coreTaskCompositeKey(item.manager, item.id);
    if (!seen.has(key)) {
      seen.add(key);
      out.push(item);
    }
  }
  return out;
}

export function shouldContinueCoreTaskPaging(opts: {
  filter: CoreTasksTabFilter;
  tasks: readonly TasksKernelItemSummary[];
  counts: TasksKernelCounts;
  nextCursor?: string;
}): boolean {
  if (!opts.nextCursor || !opts.nextCursor.trim()) return false;
  if (opts.filter === 'active') {
    return opts.tasks.filter((t: TasksKernelItemSummary) => !isTerminalCoreTaskPhase(t.phase)).length < opts.counts.open;
  }
  if (opts.filter === 'needs_you') {
    return opts.tasks.filter((t: TasksKernelItemSummary) => t.phase === 'needs_you').length < opts.counts.needs_you;
  }
  return opts.tasks.filter((t: TasksKernelItemSummary) => isTerminalCoreTaskPhase(t.phase)).length < opts.counts.closed;
}

// ── Inbox linked-task progress projection, follow targets & TaskInboxRoutes (#23350 Stage 1/2/3) ──

export const ROUTE_TASK_LINK_INBOX: string = '/api/v1/tasks/{id}/inbox-items';
export const ROUTE_TASK_UNLINK_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}';
export const ROUTE_TASK_CONFIRM_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}/confirm';
export const ROUTE_TASK_REBIND_INBOX: string = '/api/v1/tasks/{id}/inbox-items/{inbox_id}/rebind';
export const ROUTE_TASK_UNDO_INBOX: string = '/api/v1/tasks/{id}/inbox-items/undo';
export const ROUTE_TASK_FROM_INBOX: string = '/api/v1/tasks/from-inbox';
export const ROUTE_TASK_BIND_INBOX: string = '/api/v1/tasks/{id}/inbox-entity-binding';
export const ROUTE_EXTERNAL_SOURCE_BINDINGS: string = '/api/v1/assistant/external-source-bindings';

export type TasksKernelLinkState = 'confirmed' | 'suggested' | 'unknown';
export type TasksKernelTaskVia = 'link' | 'entity' | 'forward' | 'agent' | 'unknown';
export type TasksKernelLinkSourceKind =
  | 'manual'
  | 'url'
  | 'judge'
  | 'forward'
  | 'handoff'
  | 'plan'
  | 'binding'
  | '';
export type TasksKernelLinkConfidence = 'high' | 'medium' | 'low' | '';
export type TasksKernelTaskProgressState =
  | 'working'
  | 'waiting_on_you'
  | 'done_for_review'
  | 'stuck'
  | 'unknown';
export type TasksKernelInboxFollowTargetKind =
  | 'counterparty'
  | 'task'
  | 'external_entity'
  | ''
  | 'unknown';
export type TasksKernelConnectorThreadState = 'open' | 'merged' | 'closed' | 'draft' | '';
export type TasksKernelInboxNowState =
  | 'confirm_reply'
  | 'confirm_agent'
  | 'confirm_handoff'
  | 'confirm_todo'
  | 'decide'
  | 'queued'
  | 'looking'
  | 'agent_working'
  | 'waiting'
  | 'follow_up_ask'
  | 'check_due'
  | 'failed'
  | 'needs_you'
  | 'fyi'
  | 'folded'
  | 'done_replied'
  | 'done_manager'
  | 'done_user'
  | 'done_read'
  | 'done_dismissed'
  | 'done_muted'
  | 'done_superseded'
  | 'done_aged_out'
  | '';

export interface TasksKernelLinkedTask {
  readonly id: string;
  readonly title: string;
  readonly phase: TasksKernelPhase;
  readonly rawPhase: string;
  readonly via: TasksKernelTaskVia;
  readonly rawVia: string;
  readonly binding_id: string;
  readonly following: boolean;
  readonly link_id: string;
  readonly link_state: TasksKernelLinkState;
  readonly rawLinkState: string;
  readonly source_kind: TasksKernelLinkSourceKind;
  readonly rawSourceKind: string;
  readonly confidence: TasksKernelLinkConfidence;
  readonly rawConfidence: string;
  readonly progress_state?: TasksKernelTaskProgressState;
  readonly rawProgressState: string;
  readonly progress_summary: string;
  readonly progress_on: string;
  readonly progress_at: string;
  readonly leader_name: string;
  readonly leader_machine_id: string;
  readonly leader_session_id: string;
  readonly status_line: string;
}

export interface TasksKernelLinkedTaskGroups {
  readonly confirmed: TasksKernelLinkedTask[];
  readonly suggested: TasksKernelLinkedTask[];
}

export interface TasksKernelSessionTarget {
  readonly machineId: string;
  readonly sessionId: string;
  readonly leaderName: string;
}

export interface TasksKernelInboxFollow {
  readonly target_kind: TasksKernelInboxFollowTargetKind;
  readonly rawTargetKind: string;
  readonly task_id: string;
  readonly external_ref: string;
  readonly who: string;
  readonly next: string;
  readonly note: string;
  readonly check_at: string;
  readonly checks: number;
  readonly due: boolean;
}

export interface TasksKernelInboxFollowTarget {
  readonly kind: 'task' | 'external_entity';
  readonly taskId: string;
  readonly externalRef: string;
  readonly label: string;
  readonly checkAt: string;
  readonly note: string;
}

export interface TasksKernelInboxSelection {
  readonly id: string;
  readonly version?: string;
}

export interface TasksKernelLinkInboxOptions {
  readonly mark_done?: boolean;
  readonly forward_once?: boolean;
  readonly manager?: string;
}

export interface TasksKernelInboxLinkGovernance {
  readonly canConfirm: boolean;
  readonly canDismiss: boolean;
  readonly canUnlink: boolean;
  readonly canRebind: boolean;
  readonly canStopFollowing: boolean;
}

const KNOWN_TASK_VIAS: readonly string[] = ['link', 'entity', 'forward', 'agent'];
const KNOWN_LINK_SOURCE_KINDS: readonly string[] = [
  'manual',
  'url',
  'judge',
  'forward',
  'handoff',
  'plan',
  'binding'
];
const KNOWN_LINK_CONFIDENCES: readonly string[] = ['high', 'medium', 'low'];
const KNOWN_PROGRESS_STATES: readonly string[] = [
  'working',
  'waiting_on_you',
  'done_for_review',
  'stuck'
];
const KNOWN_FOLLOW_TARGET_KINDS: readonly string[] = [
  'counterparty',
  'task',
  'external_entity'
];
const KNOWN_CONNECTOR_THREAD_STATES: readonly string[] = ['open', 'merged', 'closed', 'draft'];
const KNOWN_INBOX_NOW_STATES: readonly string[] = [
  'confirm_reply',
  'confirm_agent',
  'confirm_handoff',
  'confirm_todo',
  'decide',
  'queued',
  'looking',
  'agent_working',
  'waiting',
  'follow_up_ask',
  'check_due',
  'failed',
  'needs_you',
  'fyi',
  'folded',
  'done_replied',
  'done_manager',
  'done_user',
  'done_read',
  'done_dismissed',
  'done_muted',
  'done_superseded',
  'done_aged_out'
];

export function normalizeTasksKernelTaskVia(raw: string | undefined | null): TasksKernelTaskVia {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_TASK_VIAS.includes(clean) ? (clean as TasksKernelTaskVia) : 'unknown';
}

/**
 * Normalizes active `link_state`. Older (N-1) backends omit `link_state` on active links,
 * which gracefully normalizes to `'confirmed'`; unknown future non-empty values map to `'unknown'`
 * and are excluded from confirmed progress projection.
 */
export function normalizeTasksKernelLinkState(raw: string | undefined | null): TasksKernelLinkState {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (clean === '' || clean === 'confirmed') return 'confirmed';
  if (clean === 'suggested') return 'suggested';
  return 'unknown';
}

export function normalizeTasksKernelLinkSourceKind(raw: string | undefined | null): TasksKernelLinkSourceKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_LINK_SOURCE_KINDS.includes(clean) ? (clean as TasksKernelLinkSourceKind) : '';
}

export function normalizeTasksKernelLinkConfidence(raw: string | undefined | null): TasksKernelLinkConfidence {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_LINK_CONFIDENCES.includes(clean) ? (clean as TasksKernelLinkConfidence) : '';
}

export function normalizeTasksKernelTaskProgressState(
  raw: string | undefined | null
): TasksKernelTaskProgressState | undefined {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (!clean) return undefined;
  return KNOWN_PROGRESS_STATES.includes(clean) ? (clean as TasksKernelTaskProgressState) : 'unknown';
}

export function normalizeInboxFollowTargetKind(
  raw: string | undefined | null
): TasksKernelInboxFollowTargetKind {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  if (!clean) return '';
  return KNOWN_FOLLOW_TARGET_KINDS.includes(clean) ? (clean as TasksKernelInboxFollowTargetKind) : 'unknown';
}

export function normalizeConnectorThreadState(
  raw: string | undefined | null
): TasksKernelConnectorThreadState {
  const clean = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  return KNOWN_CONNECTOR_THREAD_STATES.includes(clean) ? (clean as TasksKernelConnectorThreadState) : '';
}

export function normalizeInboxNowState(raw: string | undefined | null): TasksKernelInboxNowState {
  const clean = typeof raw === 'string' ? raw.trim() : '';
  return KNOWN_INBOX_NOW_STATES.includes(clean) ? (clean as TasksKernelInboxNowState) : '';
}

export function isSuggestedLinkedTask(task: TasksKernelLinkedTask): boolean {
  return task.via !== 'entity' && task.link_state === 'suggested';
}

export function isConfirmedLinkedTask(task: TasksKernelLinkedTask): boolean {
  return task.link_state === 'confirmed';
}

export function parseInboxLinkedTask(raw: Object | undefined | null): TasksKernelLinkedTask | undefined {
  const obj = asObj(raw);
  if (!obj) return undefined;
  const id = asStr(obj, 'id').trim();
  if (!id) return undefined;

  const rawPhase = asStr(obj, 'phase').trim();
  const rawVia = asStr(obj, 'via').trim();
  const rawLinkState = asStr(obj, 'link_state').trim();
  const rawSourceKind = asStr(obj, 'source_kind').trim();
  const rawConfidence = asStr(obj, 'confidence').trim();
  const rawProgressState = asStr(obj, 'progress_state').trim();

  const parsed: TasksKernelLinkedTask = {
    id,
    title: asStr(obj, 'title').trim(),
    phase: normalizeTasksKernelPhase(rawPhase),
    rawPhase,
    via: normalizeTasksKernelTaskVia(rawVia),
    rawVia,
    binding_id: asStr(obj, 'binding_id').trim(),
    following: asBool(obj, 'following', false),
    link_id: asStr(obj, 'link_id').trim(),
    link_state: normalizeTasksKernelLinkState(rawLinkState),
    rawLinkState,
    source_kind: normalizeTasksKernelLinkSourceKind(rawSourceKind),
    rawSourceKind,
    confidence: normalizeTasksKernelLinkConfidence(rawConfidence),
    rawConfidence,
    progress_state: normalizeTasksKernelTaskProgressState(rawProgressState),
    rawProgressState,
    progress_summary: asStr(obj, 'progress_summary').trim(),
    progress_on: asStr(obj, 'progress_on').trim(),
    progress_at: asStr(obj, 'progress_at').trim(),
    leader_name: asStr(obj, 'leader_name').trim(),
    leader_machine_id: asStr(obj, 'leader_machine_id').trim(),
    leader_session_id: asStr(obj, 'leader_session_id').trim(),
    status_line: asStr(obj, 'status_line').trim()
  };
  return parsed;
}

/**
 * Tolerant decoder for `linked_tasks`: accepts either the `linked_tasks` array directly
 * or an enclosing Inbox item object containing `linked_tasks`.
 */
export function parseInboxLinkedTasks(raw: Object | undefined | null): TasksKernelLinkedTask[] {
  let rows: Object[] = [];
  if (Array.isArray(raw)) {
    rows = raw as Object[];
  } else {
    const obj = asObj(raw);
    if (obj && Array.isArray(obj['linked_tasks'])) {
      rows = obj['linked_tasks'] as Object[];
    }
  }
  const out: TasksKernelLinkedTask[] = [];
  const seen = new Set<string>();
  for (let i = 0; i < rows.length; i++) {
    const parsed = parseInboxLinkedTask(rows[i]);
    if (!parsed || seen.has(parsed.id)) continue;
    seen.add(parsed.id);
    out.push(parsed);
  }
  return out;
}

export function partitionInboxLinkedTasks(
  tasks: readonly TasksKernelLinkedTask[]
): TasksKernelLinkedTaskGroups {
  const confirmed: TasksKernelLinkedTask[] = [];
  const suggested: TasksKernelLinkedTask[] = [];
  for (let i = 0; i < tasks.length; i++) {
    const task = tasks[i];
    if (isConfirmedLinkedTask(task)) {
      confirmed.push(task);
    } else if (isSuggestedLinkedTask(task)) {
      suggested.push(task);
    }
  }
  const groups: TasksKernelLinkedTaskGroups = { confirmed, suggested };
  return groups;
}

function taskProgressUrgencyRank(state: TasksKernelTaskProgressState | undefined): number {
  if (state === 'waiting_on_you') return 4;
  if (state === 'stuck') return 3;
  if (state === 'done_for_review') return 2;
  if (state === 'working') return 1;
  return 0;
}

function parseProgressTimestamp(iso: string): number {
  const clean = (iso || '').trim();
  if (!clean) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(clean);
  return Number.isFinite(parsed) ? parsed : Number.NEGATIVE_INFINITY;
}

function comparePrimaryConfirmedTasks(
  left: TasksKernelLinkedTask,
  leftIndex: number,
  right: TasksKernelLinkedTask,
  rightIndex: number
): number {
  // 1. Prefer non-empty status_line over blank status_line.
  const leftHasStatus = left.status_line.trim().length > 0 ? 1 : 0;
  const rightHasStatus = right.status_line.trim().length > 0 ? 1 : 0;
  if (leftHasStatus !== rightHasStatus) return rightHasStatus - leftHasStatus;

  // 2. Non-terminal phases outrank terminal phases (done / cancelled).
  const leftActive = isTerminalCoreTaskPhase(left.phase) ? 0 : 1;
  const rightActive = isTerminalCoreTaskPhase(right.phase) ? 0 : 1;
  if (leftActive !== rightActive) return rightActive - leftActive;

  // 3. progress_state urgency: waiting_on_you > stuck > done_for_review > working > other.
  const leftUrgency = taskProgressUrgencyRank(left.progress_state);
  const rightUrgency = taskProgressUrgencyRank(right.progress_state);
  if (leftUrgency !== rightUrgency) return rightUrgency - leftUrgency;

  // 4. following === true first, then newer progress_at, then preserve input order stably.
  const leftFollowing = left.following ? 1 : 0;
  const rightFollowing = right.following ? 1 : 0;
  if (leftFollowing !== rightFollowing) return rightFollowing - leftFollowing;

  const leftAt = parseProgressTimestamp(left.progress_at);
  const rightAt = parseProgressTimestamp(right.progress_at);
  if (leftAt !== rightAt) return rightAt > leftAt ? 1 : -1;

  return leftIndex - rightIndex;
}

/**
 * Selects the primary confirmed linked task for list-row `status_line` projection using
 * deterministic cross-platform priority (matching Web & backend ID-ordered `linked_tasks`):
 * 1. Strictly excludes `suggested` and `unknown` links; prefers non-empty `status_line`.
 * 2. Non-terminal phase (`done`/`cancelled` last).
 * 3. `progress_state` urgency (`waiting_on_you` > `stuck` > `done_for_review` > `working` > other).
 * 4. `following === true` -> newer `progress_at` -> stable input order.
 */
export function primaryConfirmedLinkedTask(
  tasks: readonly TasksKernelLinkedTask[]
): TasksKernelLinkedTask | undefined {
  let best: TasksKernelLinkedTask | undefined = undefined;
  let bestIndex = -1;
  for (let i = 0; i < tasks.length; i++) {
    const task = tasks[i];
    if (!isConfirmedLinkedTask(task)) continue;
    if (best === undefined || comparePrimaryConfirmedTasks(task, i, best, bestIndex) < 0) {
      best = task;
      bestIndex = i;
    }
  }
  return best;
}

/**
 * Resolves the deep-link session target `(leader_machine_id, leader_session_id)` for a linked task.
 * Returns `undefined` when either coordinate is missing (e.g., N-1 hubs or idle tasks without a leader session).
 */
export function resolveInboxTaskSessionTarget(
  task: TasksKernelLinkedTask | undefined | null
): TasksKernelSessionTarget | undefined {
  if (!task) return undefined;
  const machineId = task.leader_machine_id.trim();
  const sessionId = task.leader_session_id.trim();
  if (!machineId || !sessionId) return undefined;
  const target: TasksKernelSessionTarget = {
    machineId,
    sessionId,
    leaderName: task.leader_name.trim()
  };
  return target;
}

function parseInboxFollowObject(obj: Record<string, Object>): TasksKernelInboxFollow | undefined {
  const rawTargetKind = asStr(obj, 'target_kind').trim();
  const taskId = asStr(obj, 'task_id').trim();
  const externalRef = asStr(obj, 'external_ref').trim();
  const who = asStr(obj, 'who').trim();
  const next = asStr(obj, 'next').trim();
  const note = asStr(obj, 'note').trim();
  const checkAt = asStr(obj, 'check_at').trim();
  const checks = asInt(obj, 'checks', 0);
  const due = asBool(obj, 'due', false);

  if (!rawTargetKind && !taskId && !externalRef && !who && !next && !note && !checkAt && checks === 0 && !due) {
    return undefined;
  }
  const parsed: TasksKernelInboxFollow = {
    target_kind: normalizeInboxFollowTargetKind(rawTargetKind),
    rawTargetKind,
    task_id: taskId,
    external_ref: externalRef,
    who,
    next,
    note,
    check_at: checkAt,
    checks,
    due
  };
  return parsed;
}

const ENCLOSING_INBOX_ITEM_MARKERS: readonly string[] = [
  'source',
  'title',
  'tier',
  'done_at',
  'linked_tasks',
  'now'
];

function isEnclosingInboxItemKeys(keys: readonly string[]): boolean {
  if (!keys.includes('id')) return false;
  for (let i = 0; i < ENCLOSING_INBOX_ITEM_MARKERS.length; i++) {
    if (keys.includes(ENCLOSING_INBOX_ITEM_MARKERS[i])) return true;
  }
  return false;
}

/**
 * Tolerant decoder for Stage 2 `InboxFollow`: accepts either the `follow` object directly
 * or an enclosing Inbox item object containing `follow`.
 */
export function parseInboxFollow(raw: Object | undefined | null): TasksKernelInboxFollow | undefined {
  const top = asObj(raw);
  if (!top) return undefined;
  const keys = Object.keys(top);
  if (keys.includes('follow')) {
    const nested = asObj(top['follow']);
    if (!nested) return undefined;
    return parseInboxFollowObject(nested);
  }
  if (isEnclosingInboxItemKeys(keys)) {
    return undefined;
  }
  return parseInboxFollowObject(top);
}

export function resolveInboxFollowTarget(
  follow: TasksKernelInboxFollow | undefined | null,
  linkedTasks: readonly TasksKernelLinkedTask[] = []
): TasksKernelInboxFollowTarget | undefined {
  if (!follow) return undefined;
  const note = follow.note || follow.next;
  if (follow.target_kind === 'task') {
    if (!follow.task_id) return undefined;
    let linkedTitle = '';
    for (let i = 0; i < linkedTasks.length; i++) {
      if (linkedTasks[i].id === follow.task_id && linkedTasks[i].title) {
        linkedTitle = linkedTasks[i].title;
        break;
      }
    }
    const label = linkedTitle || follow.who || follow.task_id;
    const target: TasksKernelInboxFollowTarget = {
      kind: 'task',
      taskId: follow.task_id,
      externalRef: '',
      label,
      checkAt: follow.check_at,
      note
    };
    return target;
  }
  if (follow.target_kind === 'external_entity') {
    if (!follow.external_ref) return undefined;
    const label = follow.who || follow.external_ref;
    const target: TasksKernelInboxFollowTarget = {
      kind: 'external_entity',
      taskId: '',
      externalRef: follow.external_ref,
      label,
      checkAt: follow.check_at,
      note
    };
    return target;
  }
  return undefined;
}

export function taskProgressStateLabelKey(
  state: TasksKernelTaskProgressState | undefined
): string {
  if (state === 'working') return 'inbox_task_progress_working';
  if (state === 'waiting_on_you') return 'inbox_task_progress_waiting_on_you';
  if (state === 'done_for_review') return 'inbox_task_progress_done_for_review';
  if (state === 'stuck') return 'inbox_task_progress_stuck';
  return '';
}

export function taskProgressStateTone(
  state: TasksKernelTaskProgressState | undefined
): 'needs' | 'working' | 'unread' | 'danger' | 'teal' | 'neutral' {
  if (state === 'waiting_on_you') return 'needs';
  if (state === 'working') return 'working';
  if (state === 'done_for_review') return 'teal';
  if (state === 'stuck') return 'danger';
  return 'neutral';
}

export function inboxNowLabelKey(raw: string | undefined | null): string {
  const normalized = normalizeInboxNowState(raw);
  return normalized ? 'inbox_now_' + normalized : '';
}

export function inboxNowTone(
  raw: string | undefined | null
): 'needs' | 'working' | 'danger' | 'teal' | 'neutral' {
  const normalized = normalizeInboxNowState(raw);
  if (normalized === 'failed') return 'danger';
  if (
    normalized === 'confirm_reply' ||
    normalized === 'confirm_agent' ||
    normalized === 'confirm_handoff' ||
    normalized === 'confirm_todo' ||
    normalized === 'decide' ||
    normalized === 'follow_up_ask' ||
    normalized === 'check_due' ||
    normalized === 'needs_you'
  ) {
    return 'needs';
  }
  if (
    normalized === 'queued' ||
    normalized === 'looking' ||
    normalized === 'agent_working' ||
    normalized === 'waiting'
  ) {
    return 'working';
  }
  return 'neutral';
}

export function connectorThreadStateLabelKey(raw: string | undefined | null): string {
  const normalized = normalizeConnectorThreadState(raw);
  return normalized ? 'connector_thread_state_' + normalized : '';
}

export function connectorThreadStateTone(
  raw: string | undefined | null
): 'ai' | 'danger' | 'unread' | 'neutral' {
  const normalized = normalizeConnectorThreadState(raw);
  if (normalized === 'merged') return 'ai';
  if (normalized === 'closed') return 'danger';
  if (normalized === 'open') return 'unread';
  return 'neutral';
}

/**
 * Checks whether the target manager (or single-manager Hub) explicitly advertises `tasks_inbox_v1`.
 * Parity with `supportsTasksInbox` in `web/src/features/tasks/api.ts`.
 */
export function supportsTasksInbox(input: TasksKernelCapabilityInput): boolean {
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || input.defaultManager || '').trim();
  if (roster.length > 0 && target) {
    const entry = roster.find((m: TasksKernelManagerEntry) => m.id === target);
    if (entry) {
      return entry.online && entry.tasks_inbox_v1 === true;
    }
  }
  return features.includes(CAPABILITY_TASKS_INBOX);
}

export function isFullViewerRole(viewerRole: string | undefined | null): boolean {
  return (viewerRole || '').trim().toLowerCase() === 'full';
}

/**
 * Governance actions on Inbox task links require BOTH `tasks_inbox_v1` capability
 * AND a full-access viewer role (`viewerRole === 'full'`).
 */
export function canGovernInboxTaskLinks(
  input: TasksKernelCapabilityInput,
  viewerRole: string | undefined | null
): boolean {
  return isFullViewerRole(viewerRole) && supportsTasksInbox(input);
}

export function resolveInboxTaskLinkGovernance(
  task: TasksKernelLinkedTask,
  canGovern: boolean
): TasksKernelInboxLinkGovernance {
  const isEntity = task.via === 'entity';
  const suggested = isSuggestedLinkedTask(task);
  const gov: TasksKernelInboxLinkGovernance = {
    canConfirm: canGovern && suggested,
    canDismiss: canGovern && !isEntity && suggested,
    canUnlink: canGovern && !isEntity && !suggested,
    canRebind: canGovern && !isEntity,
    canStopFollowing: canGovern && isEntity && task.binding_id.length > 0
  };
  return gov;
}

// ── TaskInboxRoutes request builders (aligned with server/internal/assistant/task/taskapp/routes.go) ──

export function buildConfirmInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()) + '/confirm',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}

/**
 * Builds the `DELETE /api/v1/tasks/{id}/inbox-items/{inbox_id}` request used by the server
 * for both dismissing a suggested link and unlinking a confirmed link.
 */
export function buildUnlinkInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}

export function buildRebindInboxTaskLinkRequest(
  taskId: string,
  inboxId: string,
  toTaskId: string,
  manager?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['to_task_id'] = (toTaskId || '').trim();
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items/' + enc((inboxId || '').trim()) + '/rebind',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager),
    body
  };
  return req;
}

export function buildLinkInboxItemsToTaskRequest(
  taskId: string,
  items: readonly TasksKernelInboxSelection[],
  opts?: TasksKernelLinkInboxOptions
): TasksKernelHttpRequest {
  const wireItems: Record<string, Object>[] = [];
  for (let i = 0; i < items.length; i++) {
    const cleanId = (items[i].id || '').trim();
    if (!cleanId) continue;
    const entry: Record<string, Object> = {};
    entry['id'] = cleanId;
    const cleanVer = (items[i].version || '').trim();
    if (cleanVer) entry['version'] = cleanVer;
    wireItems.push(entry);
  }
  const body: Record<string, Object> = {};
  body['items'] = wireItems;
  if (opts && opts.mark_done === true) body['mark_done'] = true;
  if (opts && opts.forward_once === true) body['forward_once'] = true;
  const req: TasksKernelHttpRequest = {
    path: '/api/v1/tasks/' + enc((taskId || '').trim()) + '/inbox-items',
    method: 'POST',
    headers: buildTasksManagerHeaders(opts ? opts.manager : undefined),
    body
  };
  return req;
}

export function buildDeleteExternalBindingRequest(
  bindingId: string,
  manager?: string
): TasksKernelHttpRequest {
  const req: TasksKernelHttpRequest = {
    path: ROUTE_EXTERNAL_SOURCE_BINDINGS + '/' + enc((bindingId || '').trim()),
    method: 'DELETE',
    headers: buildTasksManagerHeaders(manager)
  };
  return req;
}

// ── Idle status, Read-only Criteria Expiry (#19534), Task Handoff (#25556), Split Routing (#25208), Progress (#25549) ──

/** Task status label key considering idle reasons when present. */
export function formatCoreTaskStatusLabelKey(task: { readonly phase: string; readonly idle?: TaskIdleInfo }): string {
  return taskStatusLabelKey(task.phase, task.idle, (raw: string) => coreTaskPhaseLabelKey(raw));
}

export function coreTaskIdleCueKey(task: { readonly phase: string; readonly idle?: TaskIdleInfo } | undefined): string | undefined {
  if (!task) return undefined;
  return taskIdleCueKey(task.phase, task.idle);
}

/** Projects a single acceptance criterion cleanly for read-only inspection (#19534). */
export function projectCoreTaskCriterion(item: TasksKernelCriterionItem): TasksKernelCriterionProjection {
  const rawState = (item.state || '').trim().toLowerCase();
  const isStale = item.stale === true;
  if (rawState === 'dropped') {
    return {
      criterion: item.criterion,
      effectiveState: 'dropped',
      badgeKey: 'core_tasks_criterion_dropped',
      evidence: item.evidence,
      returnReason: item.return_reason,
      observedState: item.observed_state,
      observedAt: item.observed_at,
      artifactLabel: item.artifact_label,
      artifactUrl: item.artifact_url,
      readOnly: true
    };
  }
  if (isStale) {
    return {
      criterion: item.criterion,
      effectiveState: 'expired',
      badgeKey: 'core_tasks_criterion_expired',
      evidence: item.evidence,
      returnReason: item.return_reason,
      observedState: item.observed_state,
      observedAt: item.observed_at,
      artifactLabel: item.artifact_label,
      artifactUrl: item.artifact_url,
      readOnly: true
    };
  }
  if (rawState === 'met') {
    return {
      criterion: item.criterion,
      effectiveState: 'met',
      badgeKey: 'core_tasks_criterion_met',
      evidence: item.evidence,
      returnReason: item.return_reason,
      observedState: item.observed_state,
      observedAt: item.observed_at,
      artifactLabel: item.artifact_label,
      artifactUrl: item.artifact_url,
      readOnly: true
    };
  }
  if (rawState === 'failed') {
    return {
      criterion: item.criterion,
      effectiveState: 'failed',
      badgeKey: 'core_tasks_criterion_failed',
      evidence: item.evidence,
      returnReason: item.return_reason,
      observedState: item.observed_state,
      observedAt: item.observed_at,
      artifactLabel: item.artifact_label,
      artifactUrl: item.artifact_url,
      readOnly: true
    };
  }
  if (rawState === 'missing') {
    return {
      criterion: item.criterion,
      effectiveState: 'missing',
      badgeKey: 'core_tasks_criterion_missing',
      evidence: item.evidence,
      returnReason: item.return_reason,
      observedState: item.observed_state,
      observedAt: item.observed_at,
      artifactLabel: item.artifact_label,
      artifactUrl: item.artifact_url,
      readOnly: true
    };
  }
  const effectiveState = rawState === 'pending' ? 'pending' : 'open';
  return {
    criterion: item.criterion,
    effectiveState,
    badgeKey: effectiveState === 'pending' ? 'core_tasks_criterion_pending' : 'core_tasks_criterion_open',
    evidence: item.evidence,
    returnReason: item.return_reason,
    observedState: item.observed_state,
    observedAt: item.observed_at,
    artifactLabel: item.artifact_label,
    artifactUrl: item.artifact_url,
    readOnly: true
  };
}

export function coreTaskLinkInHistory(agent: TasksKernelAgentRef, taskDone: boolean, phase: string): boolean {
  if (agent.released_at || agent.dismissed_at || agent.start_error || phase === 'offline') return true;
  return taskDone && phase !== 'working' && phase !== 'needs_you';
}

/** Whether any linked Agent is currently active (not yet released). */
export function hasActiveCoreTaskAgent(agents: readonly TasksKernelAgentRef[]): boolean {
  for (let i = 0; i < agents.length; i++) {
    const a = agents[i];
    if (!a.released_at && !a.dismissed_at && !a.start_error) return true;
  }
  return false;
}

/** Matches Apple `CoreTaskDetailView.offersHandOff`: open task without active linked Agent. */
export function offersCoreTaskHandOff(
  phase: TasksKernelPhase,
  doneAt: string,
  agents: readonly TasksKernelAgentRef[]
): boolean {
  if ((doneAt || '').trim()) return false;
  if (isTerminalCoreTaskPhase(phase)) return false;
  return !hasActiveCoreTaskAgent(agents);
}

/** Formats `[Task · <title>]` (+ optional notes) handoff context block (`#25556`). */
export function formatCoreTaskContextTag(
  title: string,
  notes: string = '',
  kindLabel: string = 'Task'
): string {
  const cleanTitle = (title || '').trim() || 'Untitled';
  const cleanLabel = (kindLabel || 'Task').trim() || 'Task';
  const header = '[' + cleanLabel + ' · ' + cleanTitle + ']';
  const cleanNotes = (notes || '').trim();
  return cleanNotes ? header + '\n' + cleanNotes : header;
}

export function buildCoreTaskHandOffMessage(
  title: string,
  notes: string,
  instruction: string,
  kindLabel: string = 'Task'
): string {
  const tag = formatCoreTaskContextTag(title, notes, kindLabel);
  const instr = (instruction || '').trim();
  return instr ? tag + '\n\n' + instr : tag;
}

/** Maps known criterion artifact `observed_state` codes to localized resource keys (#19534). */
export function criterionObservedStateLabelKey(raw: string | undefined | null): string | undefined {
  const clean = typeof raw === 'string' ? raw.trim().toLowerCase() : '';
  if (!clean) return undefined;
  switch (clean) {
    case 'merged':
      return 'core_tasks_observed_merged';
    case 'closed':
      return 'core_tasks_observed_closed';
    case 'review':
      return 'core_tasks_observed_review';
    case 'conflicts':
      return 'core_tasks_observed_conflicts';
    case 'included':
      return 'core_tasks_observed_included';
    case 'not_in':
      return 'core_tasks_observed_not_in';
    case 'unknown':
      return 'core_tasks_observed_unknown';
    default:
      return undefined;
  }
}

/** Combines persisted task notes and operator handoff instructions without dropping either when both are present. */
export function combineNewAgentHandOffNotes(taskNotes: string, instruction: string): string {
  const cleanNotes = (taskNotes || '').trim();
  const cleanInstruction = (instruction || '').trim();
  if (cleanNotes && cleanInstruction) {
    return cleanNotes + '\n\n' + cleanInstruction;
  }
  return cleanNotes || cleanInstruction;
}

/** Builds serialized JSON `ResourceRow.raw` for new-agent task handoff so `Index.ets` `prepareAgent` preserves notes (#25556). */
export function buildNewAgentHandOffRawJson(
  id: string,
  title: string,
  notes: string,
  manager: string = ''
): string {
  const payload: Record<string, Object> = {};
  payload['id'] = (id || '').trim();
  payload['title'] = title || '';
  payload['notes'] = notes || '';
  const cleanMgr = (manager || '').trim();
  if (cleanMgr) payload['manager'] = cleanMgr;
  return JSON.stringify(payload);
}

/** Builds `POST /api/v1/sessions/{machine}/{session}/messages` payload tagged with `todo_id`. */
export function buildHandOffToExistingAgentRequest(
  machineId: string,
  sessionId: string,
  taskId: string,
  text: string,
  clientMsgId: string,
  manager?: string,
  defaultOwner?: string
): TasksKernelHttpRequest {
  const body: Record<string, Object> = {};
  body['text'] = text;
  body['client_msg_id'] = clientMsgId;
  if ((taskId || '').trim()) {
    body['todo_id'] = taskId.trim();
  }
  return {
    path: '/api/v1/sessions/' + enc((machineId || '').trim()) + '/' + enc((sessionId || '').trim()) + '/messages',
    method: 'POST',
    headers: buildTasksManagerHeaders(manager, undefined, defaultOwner),
    body
  };
}

/**
 * Checks whether the Personal To-dos module (`module.personal-todos`) is loaded on the target manager
 * (parity with `web/src/lib/todos-split.ts` and `apple/Persona/Features/TasksKernel/TodosSplit.swift`, #26743).
 * When the target manager advertises `modules` in its roster `module_features`, that list is authoritative.
 * Otherwise falls back to hub `features` for the default manager only.
 */
export function hasPersonalTodosModule(input: TasksKernelCapabilityInput): boolean {
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || '').trim();
  const defaultMgr = (input.defaultManager || '').trim();

  if (roster.length > 0) {
    const lookupId = target || defaultMgr;
    const entry = lookupId
      ? roster.find((m: TasksKernelManagerEntry) => m.id.trim() === lookupId)
      : undefined;
    if (entry?.module_features?.includes(CAPABILITY_MODULE_PERSONAL_TODOS)) return true;
    if (entry?.module_features?.includes(CAPABILITY_MODULES)) return false;
  }
  const isDefault = !target || target === defaultMgr || (!defaultMgr && roster.length === 0);
  return isDefault && features.includes(CAPABILITY_MODULE_PERSONAL_TODOS);
}

/**
 * Resolves which side of split To-dos an item belongs to (`#25208`/`#25216`/`#26743`):
 * While Personal To-dos (`module.personal-todos`) is not on (`personalTodosOn === false`), Core Tasks is
 * every to-do's single home and every item opens on `'core_tasks'`.
 * Otherwise `rowKind === 'task'` or agent tasks (or unknown/unloaded IDs) open on `'core_tasks'`, personal items on `'personal_todos'`.
 */
export function resolveSplitTodoSide(
  item: {
    readonly rowKind?: string;
    readonly itemType?: string;
    readonly isAgentTask?: boolean;
    readonly hasActiveAgent?: boolean;
    readonly hasWorkFlag?: boolean;
  } | null | undefined,
  personalTodosOn: boolean = true
): CoreTasksSplitTab {
  if (!personalTodosOn) return 'core_tasks';
  if (!item) return 'core_tasks';
  if ((item.rowKind || '').trim().toLowerCase() === 'task') {
    return 'core_tasks';
  }
  const itemType = (item.itemType || '').trim().toLowerCase();
  if (item.isAgentTask === true || itemType === 'task' || item.hasActiveAgent === true || item.hasWorkFlag === true) {
    return 'core_tasks';
  }
  if (itemType === 'personal') {
    return 'personal_todos';
  }
  return item.isAgentTask === false ? 'personal_todos' : 'core_tasks';
}

export function resolveTodoRowSplitSide(
  row: {
    readonly kind?: string;
    readonly itemType?: string;
    readonly isAgentTask?: boolean;
    readonly hasActiveAgent?: boolean;
    readonly hasWorkFlag?: boolean;
  } | null | undefined,
  loadedSide?: CoreTasksSplitTab,
  personalTodosOn: boolean = true
): CoreTasksSplitTab {
  if (!personalTodosOn) return 'core_tasks';
  if (loadedSide) return loadedSide;
  if (!row) return 'core_tasks';
  return resolveSplitTodoSide({
    rowKind: row.kind,
    itemType: row.itemType,
    isAgentTask: row.isAgentTask,
    hasActiveAgent: row.hasActiveAgent,
    hasWorkFlag: row.hasWorkFlag
  }, personalTodosOn);
}

// ── Task dependencies / blockers by title (#26743, #26775) ─────────────────────────────────

const PR_BLOCKER_PATH_RE: RegExp =
  /^https?:\/\/[^/]+\/([^/]+\/[^/]+)\/(?:pull|pulls|merge_requests|-\/merge_requests)\/(\d+)/;

const SAFE_HTTPS_URL_RE: RegExp = /^https:\/\/[^/\s]+(?:\/[^\s]*)?$/i;

/** Returns only blockers currently in force (`state === 'active'`). */
export function activeCoreTaskGates(gates: readonly TasksKernelGateItem[] | undefined | null): TasksKernelGateItem[] {
  if (!gates || gates.length === 0) return [];
  const out: TasksKernelGateItem[] = [];
  for (let i = 0; i < gates.length; i++) {
    if (gates[i].state === 'active') {
      out.push(gates[i]);
    }
  }
  return out;
}

/** Accepts HTTPS pull request blocker links and returns the trimmed URL. */
export function safePullRequestBlockerUrl(raw: string | undefined | null): string {
  const clean = (raw || '').trim();
  if (!clean) return '';
  return SAFE_HTTPS_URL_RE.test(clean) ? clean : '';
}

/** Formats a pull request link as `owner/repo#12` for GitHub/GitLab URLs, else returns the trimmed string. */
export function formatPullRequestBlockerName(raw: string | undefined | null): string {
  const clean = (raw || '').trim();
  if (!clean) return '';
  const m = PR_BLOCKER_PATH_RE.exec(clean);
  return m ? m[1] + '#' + m[2] : clean;
}

/** Maps a `todo_done` blocker's `target_status` (`open` | `done` | `cancelled`) to a localized label key. */
export function blockerTargetStatusLabelKey(status: string | undefined | null): string {
  const clean = (status || '').trim().toLowerCase();
  if (clean === 'done') return 'core_tasks_phase_done';
  if (clean === 'cancelled') return 'core_tasks_phase_cancelled';
  return 'core_tasks_blocker_status_open';
}

/**
 * Formats what a waiting task waits for in plain words (#26743, #26775):
 * 1. `wait.blocked_by` titles ("Blocked by <title>" / "Blocked by <title> (+N more)")
 * 2. `wait.reason`
 * 3. Localized wait kind fallback (for `dependency`, "Waiting on prerequisite")
 */
export function formatCoreTaskWaitSummary(
  wait: TasksKernelWaitInfo | undefined | null,
  translate: (key: string) => string
): string {
  if (!wait) return '';
  const titles: string[] = [];
  if (wait.blocked_by && wait.blocked_by.length > 0) {
    for (let i = 0; i < wait.blocked_by.length; i++) {
      const t = (wait.blocked_by[i].title || '').trim();
      if (t) titles.push(t);
    }
  }
  if (titles.length === 1) {
    return translate('core_tasks_blocked_by').replace('{title}', titles[0]);
  }
  if (titles.length > 1) {
    return translate('core_tasks_blocked_by_more')
      .replace('{title}', titles[0])
      .replace('{count}', String(titles.length - 1));
  }
  const reason = (wait.reason || '').trim();
  if (reason) return reason;
  return translate(coreTaskWaitLabelKey(wait.kind));
}

export function canSubmitBlockerInput(kind: TasksKernelGateKind, targetText: string): boolean {
  const clean = (targetText || '').trim();
  if (!clean) return false;
  if (kind === 'pr_merged') return safePullRequestBlockerUrl(clean).length > 0;
  if (kind === 'manual_wait') return true;
  return false;
}

export const CORE_TASK_BLOCKER_PICKER_LIMIT: number = 50;

/**
 * Filters open task candidates for the Add Blocker picker (#26743, #26775):
 * excludes the task itself, tasks already blocking it, and terminal tasks; searches loaded titles
 * locally and appends deduped remote search hits.
 */
export function filterBlockerTaskCandidates(opts: {
  readonly loaded: readonly TasksKernelItemSummary[];
  readonly found?: readonly TasksKernelItemSummary[];
  readonly query?: string;
  readonly currentTaskId: string;
  readonly activeGates: readonly TasksKernelGateItem[];
  readonly limit?: number;
}): TasksKernelItemSummary[] {
  const excluded = new Set<string>();
  const selfId = (opts.currentTaskId || '').trim();
  if (selfId) excluded.add(selfId);
  for (let i = 0; i < opts.activeGates.length; i++) {
    const g = opts.activeGates[i];
    if (g.kind === 'todo_done' && g.target.trim()) {
      excluded.add(g.target.trim());
    }
  }
  const q = (opts.query || '').trim().toLocaleLowerCase();
  const limit = opts.limit !== undefined && opts.limit > 0 ? opts.limit : CORE_TASK_BLOCKER_PICKER_LIMIT;
  const out: TasksKernelItemSummary[] = [];
  const seen = new Set<string>();

  const consider = (row: TasksKernelItemSummary, checkQuery: boolean): void => {
    if (out.length >= limit) return;
    if (!row.id || !row.title.trim() || excluded.has(row.id) || seen.has(row.id)) return;
    if (isTerminalCoreTaskPhase(row.phase)) return;
    if (checkQuery && q && !row.title.toLocaleLowerCase().includes(q)) return;
    seen.add(row.id);
    out.push(row);
  };

  for (let i = 0; i < opts.loaded.length; i++) {
    consider(opts.loaded[i], true);
  }
  const found = opts.found || [];
  for (let i = 0; i < found.length; i++) {
    consider(found[i], false);
  }
  return out;
}

/** Progress card entry count and empty progress message key (`#25549`). */
export function parseProgressEntryCount(viewRaw: Record<string, Object> | null | undefined): number | undefined {
  if (!viewRaw) return undefined;
  const val = viewRaw['entry_count'];
  if (typeof val === 'number' && Number.isFinite(val) && val >= 0) {
    return Math.trunc(val);
  }
  return undefined;
}

export function resolveProgressNoNewKey(): string {
  return 'progress_no_new_status';
}
