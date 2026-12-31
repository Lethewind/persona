// HTTP client, scoped snapshot cache, and pure helpers for the Task Workspace module
// (/api/v1/modules/task-workspace/*, #19908 P4-6). Kept inside src/modules/task-workspace so
// zero bytes ship on the first screen or while the module is off.
import type { TaskSummary } from "../../features/tasks";
import { api, ApiError, credentialOwner, enc, onCredentialChange } from "../../lib/api";
import { currentHeaders, MANAGER_HEADER } from "../../lib/manager-choice";
import type { RepositoryBinding } from "../../lib/task-repositories";
import type { TodosV2DigestWindowMinutes } from "../../lib/types";
import type { TodoExecutionPermission } from "../../lib/todo-view-wire";
import type {
  TodoBoardCounts,
  TodoBoardEntry,
  TodoBoardProjection,
  TodoBoardSectionKey,
  TodoChildSummary,
} from "../../lib/todo-board-wire";
import type { DirectionNotesDeps, DirectionNotesEntry } from "../../views/settings/DirectionNotes";

const PREFIX = "/modules/task-workspace";

export const DEFAULT_STALE_HOURS = 72;
export const DEFAULT_HISTORY_LIMIT = 20;

export type WorkspaceHistoryStatus = "done" | "cancelled";

export interface WorkspaceHistoryItem {
  id: string;
  title: string;
  phase: WorkspaceHistoryStatus;
  updated_at: string;
  direction_id: string;
  direction_label: string;
  part_of: string;
  parent_title: string;
}

export interface WorkspaceHistoryPage {
  items: WorkspaceHistoryItem[];
  total_count: number;
  next_cursor?: string;
}

export interface WorkspaceHistoryQuery {
  manager?: string;
  status?: WorkspaceHistoryStatus;
  direction?: string;
  repository?: string;
  repositories?: readonly string[];
  q?: string;
  limit?: number;
  cursor?: string;
  signal?: AbortSignal;
  owner?: string;
}

export interface WorkspaceBoardQuery {
  manager?: string;
  direction?: string;
  repository?: string;
  repositories?: readonly string[];
  includeOpenChildren?: boolean;
  stale?: boolean;
  staleHours?: number;
  signal?: AbortSignal;
  owner?: string;
}

export interface WorkspaceDirectionItem {
  id: string;
  name?: string;
  title?: string;
  project?: string;
  ended_at?: string;
}

export type WorkspaceRepositoryItem = Readonly<Pick<RepositoryBinding,
  "id" | "name" | "path" | "canonical_url" | "provider" | "provider_name"
>>;

export interface WorkspaceHierarchyLink {
  task_id: string;
  part_of: string;
}

export interface WorkspaceHierarchy extends WorkspaceHierarchyLink {
  children: string[];
  parent?: TaskSummary;
  child_items?: TaskSummary[];
}

export type WorkspaceDecisionCauseKind =
  | "shared_blocker"
  | "shared_pr"
  | "shared_parent"
  | "shared_cause"
  | "singleton"
  | (string & {});

export interface WorkspaceDecisionOption {
  id?: string;
  label: string;
  leads_to?: string;
  execution_permission?: TodoExecutionPermission;
}

export interface WorkspaceDecisionAsk {
  outcome?: string;
  verdict: string;
  summary?: string;
  recommend?: string;
  link?: string;
  asked_at: string;
  risk?: string;
  question?: string;
  why_owner?: string;
  options?: WorkspaceDecisionOption[];
  cost_of_waiting?: string;
  stands?: string;
  background?: string;
  deadline?: string;
  default?: string;
  responses?: string[];
  response?: string;
  for_briefing?: boolean;
}

export interface WorkspacePendingDecision {
  task_id: string;
  ask_id: string;
  asked_at: string;
  ask: WorkspaceDecisionAsk;
}

export interface WorkspaceDecisionGroup {
  key: string;
  cause_kind: WorkspaceDecisionCauseKind;
  label: string;
  url?: string;
  items: WorkspacePendingDecision[];
  count: number;
}

export interface WorkspaceDecisionGroups {
  groups: WorkspaceDecisionGroup[];
  total_pending: number;
}

export interface WorkspaceDecisionAnswer {
  task_id: string;
  expected_ask_id: string;
  expected_asked_at: string;
  option?: string;
  reply?: string;
}

export interface WorkspaceDecisionBatch {
  items: WorkspaceDecisionAnswer[];
}

export type WorkspaceDecisionErrorCode =
  | "ask_fence_required"
  | "ask_stale"
  | "send_in_doubt"
  | (string & {});

export interface WorkspaceDecisionFailure {
  status: number;
  code?: WorkspaceDecisionErrorCode;
  message: string;
}

export interface WorkspaceDecisionResult {
  task_id: string;
  ok: boolean;
  error?: WorkspaceDecisionFailure;
}

export interface WorkspaceDecisionReceipt {
  results: WorkspaceDecisionResult[];
  succeeded: number;
  failed: number;
}

export interface WorkspaceReorganizeRequest {
  ids: string[];
  part_of?: string;
  direction_id?: string;
  include_children?: boolean;
  transfer_supervision?: boolean;
}

export interface WorkspaceReorganizedTask {
  id: string;
  title: string;
  part_of: string;
  direction_id: string;
}

export interface WorkspaceReorganizeResult {
  updated: WorkspaceReorganizedTask[];
  transferred_ids?: string[];
}

export interface WorkspaceRetitledTask {
  id: string;
  old_title: string;
  new_title: string;
}

export interface WorkspaceRetitleResult {
  dry_run: boolean;
  todos: WorkspaceRetitledTask[];
}

export type WorkspaceConflictLayer = "static" | "runtime" | "both" | (string & {});
export type WorkspaceConflictAction = "serialize" | "warn_overridden" | (string & {});

export interface WorkspaceWriteConflict {
  task_a: string;
  task_b: string;
  repo_key: string;
  layer: WorkspaceConflictLayer;
  action: WorkspaceConflictAction;
  static_overlaps?: string[];
  runtime_files?: string[];
}

export interface WorkspaceWriteConflicts {
  conflicts: WorkspaceWriteConflict[];
}

export type WorkspaceMergeTrainState = "queued" | "active" | "awaiting_approval" | (string & {});
export type WorkspaceMergeTrainReviewPolicy = "human_review_required" | "auto_merge" | (string & {});

export interface WorkspaceMergeTrainItem {
  todo_id: string;
  pr_number?: number;
  pr_url?: string;
  state: WorkspaceMergeTrainState;
  policy: WorkspaceMergeTrainReviewPolicy;
  approved: boolean;
  position: number;
  conflicts: boolean;
  head_oid?: string;
  checked_at?: string;
}

export interface WorkspaceMergeTrainRepoQueue {
  repo_key: string;
  head?: WorkspaceMergeTrainItem;
  queue: WorkspaceMergeTrainItem[];
}

export interface WorkspaceMergeTrainTodoBadge {
  repo_key: string;
  position: number;
  ahead_pr_url?: string;
  state: WorkspaceMergeTrainState;
}

export interface WorkspaceMergeTrainSnapshot {
  repos: WorkspaceMergeTrainRepoQueue[];
  by_todo: Record<string, WorkspaceMergeTrainTodoBadge>;
}

export type WorkspaceSplitPriority = "high" | "normal" | "low";

export interface WorkspaceSplitChild {
  title: string;
  notes?: string;
  priority?: WorkspaceSplitPriority;
  after_indices?: number[];
  after?: string[];
  move_blocker_ids?: string[];
  copy_repo_links?: boolean;
}

export interface WorkspaceSplitRequest {
  children: WorkspaceSplitChild[];
}

export interface WorkspaceSplitChildResult {
  id: string;
  title: string;
  after?: string[];
}

export interface WorkspaceSplitResult {
  source_id: string;
  children: WorkspaceSplitChildResult[];
  moved_blockers: number;
}

export interface WorkspaceMergeRequest {
  source_id: string;
  force_with_active_agent?: boolean;
}

export interface WorkspaceMergeResult {
  target_id: string;
  source_id: string;
  reparented_children: string[];
  transferred_blockers: number;
  transferred_links: number;
}

export type WorkspaceTaskCauseKind = "task" | "decision" | "gate" | "external_run" | (string & {});

export interface WorkspaceTaskCauseRef {
  kind: WorkspaceTaskCauseKind;
  id: string;
}

export interface WorkspaceTraceEvent {
  kind: string;
  at: string;
  cause_ref?: WorkspaceTaskCauseRef;
}

export interface WorkspaceTraceNode extends WorkspaceTaskCauseRef {
  events?: WorkspaceTraceEvent[];
}

export interface WorkspaceTraceEdge {
  cause: WorkspaceTaskCauseRef;
  task_id: string;
  event_index: number;
}

export interface WorkspaceTaskTrace {
  task_id: string;
  manager: string;
  nodes: WorkspaceTraceNode[];
  edges: WorkspaceTraceEdge[];
  truncated?: boolean;
}

export interface WorkspaceTraceEdgeSummary {
  key: string;
  cause: WorkspaceTaskCauseRef;
  task_id: string;
  event_index: number;
  event_kind?: string;
  event_at?: string;
  isCycle: boolean;
  isShared: boolean;
}

export interface WorkspaceTraceLayerNode {
  key: string;
  node: WorkspaceTraceNode;
  depth: number;
  isRoot: boolean;
  /** Edges where this node's events point to an upstream cause. */
  outgoingCauses: WorkspaceTraceEdgeSummary[];
  /** Number of downstream edges citing this node as a cause. */
  downstreamCount: number;
}

export interface WorkspaceTraceView {
  rootKey: string;
  layers: { depth: number; nodes: WorkspaceTraceLayerNode[] }[];
  cycleEdges: WorkspaceTraceEdgeSummary[];
  nodeCount: number;
  edgeCount: number;
  truncated: boolean;
}

export const WORKSPACE_DECISION_BATCH_LIMIT = 50;

export interface WorkspaceFilterOption {
  id: string;
  label: string;
  count?: number;
}

export interface TaskWorkspaceContext {
  bucket?: TodoBoardSectionKey;
  direction?: { id: string; label: string };
  projectLabel?: string;
  repositories: { id: string; label: string; providerName?: string; url?: string }[];
  parentTitle?: string;
  childSummary?: TodoChildSummary;
  foldedCount: number;
}

const EMPTY_COUNTS: TodoBoardCounts = {
  needs_you: 0,
  can_wait: 0,
  in_progress: 0,
  pending_review: 0,
  waiting: 0,
  todo: 0,
  someday: 0,
  done: 0,
  cancelled: 0,
  open_total: 0,
};

function managerHeaders(manager?: string): Record<string, string> | undefined {
  const m = manager?.trim();
  return m ? { [MANAGER_HEADER]: m } : currentHeaders();
}

function authFence(owner?: string): (() => boolean) | undefined {
  return owner ? () => owner === credentialOwner() : undefined;
}

function scopeKey(owner: string, manager?: string): string {
  return `${owner}\u0000${manager?.trim() || ""}`;
}

interface WorkspaceSnapshot {
  board?: TodoBoardProjection;
  directions?: WorkspaceDirectionItem[];
  repositories?: WorkspaceRepositoryItem[];
  fetchedAt: number;
}

type SnapshotField = "board" | "directions" | "repositories";

interface SnapshotWriteTicket {
  owner: string;
  manager: string | undefined;
  field: SnapshotField;
  epoch: number;
  seq: number;
}

let snapshotEpoch = 0;
let snapshotSeq = 0;
const snapshots = new Map<string, WorkspaceSnapshot>();
const snapshotFieldSeq = new Map<string, number>();

function resetSnapshots(): void {
  snapshotEpoch += 1;
  snapshots.clear();
  snapshotFieldSeq.clear();
}

onCredentialChange(resetSnapshots);

export function clearWorkspaceCache(): void {
  resetSnapshots();
}

export function getCachedWorkspaceSnapshot(owner: string, manager?: string): WorkspaceSnapshot | undefined {
  return snapshots.get(scopeKey(owner, manager));
}

function beginSnapshotWrite(owner: string, manager: string | undefined, field: SnapshotField): SnapshotWriteTicket {
  return { owner, manager, field, epoch: snapshotEpoch, seq: ++snapshotSeq };
}

function commitSnapshotWrite(
  ticket: SnapshotWriteTicket,
  patch: Partial<WorkspaceSnapshot>,
  signal?: AbortSignal,
): void {
  if (signal?.aborted || ticket.epoch !== snapshotEpoch || ticket.owner !== credentialOwner()) return;
  const key = scopeKey(ticket.owner, ticket.manager);
  const fieldKey = `${key}\u0000${ticket.field}`;
  const applied = snapshotFieldSeq.get(fieldKey) ?? 0;
  if (ticket.seq < applied) return;
  snapshotFieldSeq.set(fieldKey, ticket.seq);
  const prev = snapshots.get(key);
  snapshots.set(key, {
    ...prev,
    ...patch,
    fetchedAt: Date.now(),
  });
}

function normalizeBoard(raw: Partial<TodoBoardProjection> | null | undefined): TodoBoardProjection {
  return {
    status_groups: Array.isArray(raw?.status_groups)
      ? raw.status_groups.map((g) => ({
          ...g,
          total_count: typeof g.total_count === "number" ? g.total_count : 0,
          visible_count: typeof g.visible_count === "number" ? g.visible_count : 0,
          entries: Array.isArray(g.entries) ? g.entries : [],
        }))
      : [],
    direction_groups: Array.isArray(raw?.direction_groups)
      ? raw.direction_groups.map((g) => ({
          ...g,
          todo_ids: Array.isArray(g.todo_ids) ? g.todo_ids : [],
        }))
      : [],
    project_groups: Array.isArray(raw?.project_groups)
      ? raw.project_groups.map((g) => ({
          ...g,
          repositories: Array.isArray(g.repositories) ? g.repositories : [],
          todo_ids: Array.isArray(g.todo_ids) ? g.todo_ids : [],
        }))
      : [],
    pending_decisions: Array.isArray(raw?.pending_decisions) ? raw.pending_decisions : [],
    sidebar_tree: Array.isArray(raw?.sidebar_tree) ? raw.sidebar_tree : [],
    counts: { ...EMPTY_COUNTS, ...(raw?.counts ?? {}) },
  };
}

/** Validates a positive finite stale-hours input matching server `boardQuery`. */
export function parseStaleHours(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const n = Number(trimmed);
  if (!Number.isFinite(n) || n <= 0) return undefined;
  return n;
}

/** True when the Manager returned 404 (module not loaded / disabled on this Manager). */
export function isWorkspaceModuleUnavailableError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 404;
}

/** True when the Manager is offline or unreachable (503). */
export function isWorkspaceManagerOfflineError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503;
}

export async function fetchWorkspaceBoard(opts: WorkspaceBoardQuery = {}): Promise<TodoBoardProjection> {
  const params = new URLSearchParams();
  const dir = opts.direction?.trim();
  const selectedRepos: string[] = [];
  const seenRepos = new Set<string>();
  const addRepo = (raw?: string) => {
    const id = raw?.trim();
    if (!id || seenRepos.has(id)) return;
    seenRepos.add(id);
    selectedRepos.push(id);
  };
  if (opts.repositories) {
    for (const item of opts.repositories) addRepo(item);
  }
  addRepo(opts.repository);

  const includeOpenChildren = opts.includeOpenChildren ?? true;
  if (dir) params.set("direction", dir);
  for (const repoId of selectedRepos) {
    params.append("repository", repoId);
  }
  if (includeOpenChildren) params.set("include_open_children", "true");
  if (opts.stale) {
    params.set("stale", "true");
    if (opts.staleHours !== undefined && Number.isFinite(opts.staleHours) && opts.staleHours > 0) {
      params.set("stale_hours", String(opts.staleHours));
    }
  }
  const owner = opts.owner ?? credentialOwner();
  const cacheable = !dir && selectedRepos.length === 0 && !opts.stale && includeOpenChildren;
  const writeTicket = cacheable ? beginSnapshotWrite(owner, opts.manager, "board") : null;
  const qs = params.toString();
  const raw = await api<TodoBoardProjection>(qs ? `${PREFIX}/board?${qs}` : `${PREFIX}/board`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(owner),
  });
  const board = normalizeBoard(raw);
  if (writeTicket) {
    commitSnapshotWrite(writeTicket, { board }, opts.signal);
  }
  return board;
}

function normalizeHistoryItem(
  raw: Partial<WorkspaceHistoryItem>,
  fallbackPhase: WorkspaceHistoryStatus,
): WorkspaceHistoryItem {
  const phase: WorkspaceHistoryStatus =
    raw.phase === "cancelled" || raw.phase === "done" ? raw.phase : fallbackPhase;
  return {
    id: typeof raw.id === "string" ? raw.id : "",
    title: typeof raw.title === "string" ? raw.title : "",
    phase,
    updated_at: typeof raw.updated_at === "string" ? raw.updated_at : "",
    direction_id: typeof raw.direction_id === "string" ? raw.direction_id : "",
    direction_label: typeof raw.direction_label === "string" ? raw.direction_label : "",
    part_of: typeof raw.part_of === "string" ? raw.part_of : "",
    parent_title: typeof raw.parent_title === "string" ? raw.parent_title : "",
  };
}

/** Merges a new page of history items into existing items, deduplicating by task ID. */
export function mergeWorkspaceHistoryItems(
  existing: readonly WorkspaceHistoryItem[],
  incoming: readonly WorkspaceHistoryItem[],
): WorkspaceHistoryItem[] {
  if (incoming.length === 0) return [...existing];
  if (existing.length === 0) {
    const seen = new Set<string>();
    const out: WorkspaceHistoryItem[] = [];
    for (const item of incoming) {
      if (!item.id || seen.has(item.id)) continue;
      seen.add(item.id);
      out.push(item);
    }
    return out;
  }
  const indexById = new Map<string, number>();
  const out = [...existing];
  for (let i = 0; i < out.length; i++) {
    if (out[i].id) indexById.set(out[i].id, i);
  }
  for (const item of incoming) {
    if (!item.id) continue;
    const idx = indexById.get(item.id);
    if (idx !== undefined) {
      out[idx] = item;
    } else {
      indexById.set(item.id, out.length);
      out.push(item);
    }
  }
  return out;
}

export async function fetchWorkspaceHistory(opts: WorkspaceHistoryQuery = {}): Promise<WorkspaceHistoryPage> {
  const params = new URLSearchParams();
  const status: WorkspaceHistoryStatus = opts.status === "cancelled" ? "cancelled" : "done";
  params.set("status", status);

  const dir = opts.direction?.trim();
  if (dir) params.set("direction", dir);

  const seenRepos = new Set<string>();
  const addRepo = (raw?: string) => {
    const id = raw?.trim();
    if (!id || seenRepos.has(id)) return;
    seenRepos.add(id);
    params.append("repository", id);
  };
  if (opts.repositories) {
    for (const item of opts.repositories) addRepo(item);
  }
  addRepo(opts.repository);

  const q = opts.q?.trim();
  if (q) params.set("q", q);

  if (opts.limit !== undefined && Number.isFinite(opts.limit)) {
    const limit = Math.floor(opts.limit);
    if (limit >= 1 && limit <= 100) {
      params.set("limit", String(limit));
    }
  }

  const cursor = opts.cursor?.trim();
  if (cursor) params.set("cursor", cursor);

  const qs = params.toString();
  const raw = await api<Partial<WorkspaceHistoryPage>>(`${PREFIX}/history?${qs}`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const items = Array.isArray(raw?.items)
    ? raw.items.map((item) => normalizeHistoryItem(item, status)).filter((item) => Boolean(item.id))
    : [];
  const totalCount =
    typeof raw?.total_count === "number" && Number.isFinite(raw.total_count) && raw.total_count >= 0
      ? raw.total_count
      : items.length;
  const nextCursor =
    typeof raw?.next_cursor === "string" && raw.next_cursor.trim()
      ? raw.next_cursor.trim()
      : undefined;
  return {
    items,
    total_count: totalCount,
    ...(nextCursor ? { next_cursor: nextCursor } : {}),
  };
}

export async function fetchWorkspaceDirections(
  opts: { manager?: string; signal?: AbortSignal; owner?: string } = {},
): Promise<WorkspaceDirectionItem[]> {
  const owner = opts.owner ?? credentialOwner();
  const writeTicket = beginSnapshotWrite(owner, opts.manager, "directions");
  const res = await api<{ directions?: WorkspaceDirectionItem[] }>(`${PREFIX}/directions`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(owner),
  });
  const directions = Array.isArray(res.directions) ? res.directions : [];
  commitSnapshotWrite(writeTicket, { directions }, opts.signal);
  return directions;
}

export async function fetchWorkspaceRepositories(
  opts: { manager?: string; signal?: AbortSignal; owner?: string } = {},
): Promise<WorkspaceRepositoryItem[]> {
  const owner = opts.owner ?? credentialOwner();
  const writeTicket = beginSnapshotWrite(owner, opts.manager, "repositories");
  // Unverified references can also be bound to tasks.
  const res = await api<{ repositories?: WorkspaceRepositoryItem[] }>(
    "/assistant/repositories?include_references=true",
    {
      headers: managerHeaders(opts.manager),
      signal: opts.signal,
      isAuthContextCurrent: authFence(owner),
    },
  );
  const repositories = Array.isArray(res.repositories) ? res.repositories : [];
  commitSnapshotWrite(writeTicket, { repositories }, opts.signal);
  return repositories;
}

export function isAbortLikeError(err: unknown): boolean {
  return (
    (err instanceof DOMException && err.name === "AbortError") ||
    (err instanceof Error && err.name === "AbortError")
  );
}

export interface WorkspaceRequestOptions {
  manager?: string;
  signal?: AbortSignal;
  owner?: string;
}

export async function fetchWorkspaceHierarchy(
  taskId: string,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceHierarchy> {
  const res = await api<Partial<WorkspaceHierarchy>>(`${PREFIX}/hierarchy/${enc(taskId)}`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    task_id: res.task_id || taskId,
    part_of: res.part_of || "",
    children: Array.isArray(res.children) ? res.children : [],
    ...(res.parent && typeof res.parent === "object" ? { parent: res.parent } : {}),
    ...(Array.isArray(res.child_items) ? { child_items: res.child_items } : {}),
  };
}

export async function setWorkspaceTaskParent(
  taskId: string,
  partOf: string,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceHierarchyLink> {
  const res = await api<Partial<WorkspaceHierarchyLink>>(`${PREFIX}/hierarchy/${enc(taskId)}`, {
    method: "PUT",
    json: { part_of: partOf },
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    task_id: res.task_id || taskId,
    part_of: res.part_of || partOf,
  };
}

export async function detachWorkspaceTaskParent(
  taskId: string,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceHierarchyLink> {
  const res = await api<Partial<WorkspaceHierarchyLink>>(`${PREFIX}/hierarchy/${enc(taskId)}`, {
    method: "DELETE",
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    task_id: res.task_id || taskId,
    part_of: res.part_of || "",
  };
}

export async function fetchWorkspaceDecisionGroups(
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceDecisionGroups> {
  const res = await api<Partial<WorkspaceDecisionGroups>>(`${PREFIX}/decisions/groups`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const groups = Array.isArray(res.groups)
    ? res.groups.map((g) => ({
        ...g,
        items: Array.isArray(g.items) ? g.items : [],
        count: typeof g.count === "number" ? g.count : Array.isArray(g.items) ? g.items.length : 0,
      }))
    : [];
  const totalPending =
    typeof res.total_pending === "number"
      ? res.total_pending
      : groups.reduce((acc, g) => acc + g.count, 0);
  return { groups, total_pending: totalPending };
}

export async function submitWorkspaceDecisionBatch(
  batch: WorkspaceDecisionBatch,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceDecisionReceipt> {
  const res = await api<Partial<WorkspaceDecisionReceipt>>(`${PREFIX}/decisions/batch`, {
    method: "POST",
    json: {
      items: batch.items.map((item) => ({
        task_id: item.task_id,
        expected_ask_id: item.expected_ask_id,
        expected_asked_at: item.expected_asked_at,
        ...(item.option ? { option: item.option } : {}),
        ...(item.reply ? { reply: item.reply } : {}),
      })),
    },
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  const results = Array.isArray(res.results) ? res.results : [];
  return {
    results,
    succeeded: typeof res.succeeded === "number" ? res.succeeded : results.filter((r) => r.ok).length,
    failed: typeof res.failed === "number" ? res.failed : results.filter((r) => !r.ok).length,
  };
}

export async function reorganizeWorkspaceTasks(
  req: WorkspaceReorganizeRequest,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceReorganizeResult> {
  const payload: WorkspaceReorganizeRequest = {
    ids: req.ids,
    ...(req.part_of !== undefined ? { part_of: req.part_of } : {}),
    ...(req.direction_id !== undefined ? { direction_id: req.direction_id } : {}),
    ...(req.include_children ? { include_children: true } : {}),
    ...(req.transfer_supervision ? { transfer_supervision: true } : {}),
  };
  const res = await api<Partial<WorkspaceReorganizeResult>>(`${PREFIX}/reorganize`, {
    method: "POST",
    json: payload,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    updated: Array.isArray(res.updated) ? res.updated : [],
    transferred_ids: Array.isArray(res.transferred_ids) ? res.transferred_ids : [],
  };
}

export async function retitleWorkspaceTasks(
  dryRun: boolean,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceRetitleResult> {
  const res = await api<Partial<WorkspaceRetitleResult>>(`${PREFIX}/retitle`, {
    method: "POST",
    query: dryRun ? { dry_run: "1" } : undefined,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    dry_run: Boolean(res.dry_run ?? dryRun),
    todos: Array.isArray(res.todos) ? res.todos : [],
  };
}

export async function fetchWorkspaceWriteConflicts(
  opts: WorkspaceRequestOptions & { taskId?: string } = {},
): Promise<WorkspaceWriteConflicts> {
  const taskId = opts.taskId?.trim();
  const res = await api<Partial<WorkspaceWriteConflicts>>(`${PREFIX}/write-conflicts`, {
    query: taskId ? { task_id: taskId } : undefined,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    conflicts: Array.isArray(res.conflicts) ? res.conflicts : [],
  };
}

export async function fetchWorkspaceMergeTrain(
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceMergeTrainSnapshot> {
  const res = await api<Partial<WorkspaceMergeTrainSnapshot>>(`${PREFIX}/mergetrain`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    repos: Array.isArray(res.repos)
      ? res.repos.map((r) => ({
          ...r,
          queue: Array.isArray(r.queue) ? r.queue : [],
        }))
      : [],
    by_todo: res.by_todo && typeof res.by_todo === "object" ? res.by_todo : {},
  };
}

export async function splitWorkspaceTask(
  taskId: string,
  req: WorkspaceSplitRequest,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceSplitResult> {
  const payload: WorkspaceSplitRequest = {
    children: req.children.map((c) => ({
      title: c.title,
      ...(c.notes?.trim() ? { notes: c.notes.trim() } : {}),
      ...(c.priority ? { priority: c.priority } : {}),
      ...(c.after_indices && c.after_indices.length > 0 ? { after_indices: c.after_indices } : {}),
      ...(c.after && c.after.length > 0 ? { after: c.after } : {}),
      ...(c.move_blocker_ids && c.move_blocker_ids.length > 0 ? { move_blocker_ids: c.move_blocker_ids } : {}),
      ...(c.copy_repo_links ? { copy_repo_links: true } : {}),
    })),
  };
  const res = await api<Partial<WorkspaceSplitResult>>(`${PREFIX}/tasks/${enc(taskId)}/split`, {
    method: "POST",
    json: payload,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    source_id: res.source_id || taskId,
    children: Array.isArray(res.children) ? res.children : [],
    moved_blockers: typeof res.moved_blockers === "number" ? res.moved_blockers : 0,
  };
}

export async function mergeWorkspaceTasks(
  targetId: string,
  req: WorkspaceMergeRequest,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceMergeResult> {
  const payload: WorkspaceMergeRequest = {
    source_id: req.source_id,
    ...(req.force_with_active_agent ? { force_with_active_agent: true } : {}),
  };
  const res = await api<Partial<WorkspaceMergeResult>>(`${PREFIX}/tasks/${enc(targetId)}/merge`, {
    method: "POST",
    json: payload,
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    target_id: res.target_id || targetId,
    source_id: res.source_id || req.source_id,
    reparented_children: Array.isArray(res.reparented_children) ? res.reparented_children : [],
    transferred_blockers: typeof res.transferred_blockers === "number" ? res.transferred_blockers : 0,
    transferred_links: typeof res.transferred_links === "number" ? res.transferred_links : 0,
  };
}

export async function fetchWorkspaceTaskTrace(
  taskId: string,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceTaskTrace> {
  const res = await api<Partial<WorkspaceTaskTrace>>(`${PREFIX}/tasks/${enc(taskId)}/trace`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    task_id: res.task_id || taskId,
    manager: res.manager || opts.manager || "",
    nodes: Array.isArray(res.nodes) ? res.nodes : [],
    edges: Array.isArray(res.edges) ? res.edges : [],
    truncated: Boolean(res.truncated),
  };
}

export function traceNodeKey(ref: WorkspaceTaskCauseRef): string {
  return `${ref.kind}:${ref.id}`;
}

/**
 * Organizes a raw server causal trace graph into finite BFS depth layers from the root task,
 * safely identifying cycles (back-edges to equal/shallower depth or ancestors) and shared
 * branching causes without ever looping infinitely.
 */
export function buildCausalTraceView(trace: WorkspaceTaskTrace): WorkspaceTraceView {
  const rootRef: WorkspaceTaskCauseRef = { kind: "task", id: trace.task_id };
  const rootKey = traceNodeKey(rootRef);

  const nodeMap = new Map<string, WorkspaceTraceNode>();
  for (const node of trace.nodes) {
    const k = traceNodeKey(node);
    if (!nodeMap.has(k)) nodeMap.set(k, node);
  }
  if (!nodeMap.has(rootKey)) {
    nodeMap.set(rootKey, { ...rootRef, events: [] });
  }

  // Group edges by downstream task node key (an event in task_id was caused by edge.cause).
  const edgesByTask = new Map<string, WorkspaceTraceEdge[]>();
  const downstreamCounts = new Map<string, number>();
  for (const edge of trace.edges) {
    const fromKey = traceNodeKey({ kind: "task", id: edge.task_id });
    const causeKey = traceNodeKey(edge.cause);
    const list = edgesByTask.get(fromKey);
    if (list) list.push(edge);
    else edgesByTask.set(fromKey, [edge]);
    downstreamCounts.set(causeKey, (downstreamCounts.get(causeKey) ?? 0) + 1);
    if (!nodeMap.has(causeKey)) {
      nodeMap.set(causeKey, { kind: edge.cause.kind, id: edge.cause.id });
    }
  }

  // BFS from root to compute shortest upstream depth per reachable node.
  const depthByKey = new Map<string, number>([[rootKey, 0]]);
  const queue: string[] = [rootKey];
  for (let i = 0; i < queue.length; i++) {
    const curKey = queue[i]!;
    const curDepth = depthByKey.get(curKey)!;
    for (const edge of edgesByTask.get(curKey) ?? []) {
      const causeKey = traceNodeKey(edge.cause);
      if (!depthByKey.has(causeKey)) {
        depthByKey.set(causeKey, curDepth + 1);
        queue.push(causeKey);
      }
    }
  }

  // Any orphan nodes still returned by the server attach at maxDepth + 1 so nothing is dropped.
  let maxDepth = 0;
  for (const d of depthByKey.values()) {
    if (d > maxDepth) maxDepth = d;
  }
  for (const key of nodeMap.keys()) {
    if (!depthByKey.has(key)) {
      depthByKey.set(key, maxDepth + 1);
    }
  }

  // Detect cycle edges via DFS path tracking over the directed graph (node -> upstream cause).
  const visiting = new Set<string>();
  const visited = new Set<string>();
  const cycleEdgeKeys = new Set<string>();
  const edgeId = (e: WorkspaceTraceEdge, idx: number) =>
    `${e.task_id}#${e.event_index}->${traceNodeKey(e.cause)}:${idx}`;

  const dfs = (key: string) => {
    visiting.add(key);
    const list = edgesByTask.get(key) ?? [];
    for (let i = 0; i < list.length; i++) {
      const e = list[i]!;
      const nextKey = traceNodeKey(e.cause);
      if (visiting.has(nextKey)) {
        cycleEdgeKeys.add(edgeId(e, i));
      } else if (!visited.has(nextKey)) {
        dfs(nextKey);
      }
    }
    visiting.delete(key);
    visited.add(key);
  };
  dfs(rootKey);
  for (const key of nodeMap.keys()) {
    if (!visited.has(key)) dfs(key);
  }

  const cycleEdges: WorkspaceTraceEdgeSummary[] = [];
  const layerBuckets = new Map<number, WorkspaceTraceLayerNode[]>();

  for (const [key, node] of nodeMap) {
    const depth = depthByKey.get(key) ?? 0;
    const rawEdges = edgesByTask.get(key) ?? [];
    const outgoingCauses: WorkspaceTraceEdgeSummary[] = rawEdges.map((edge, idx) => {
      const ev = node.events?.[edge.event_index];
      const eKey = edgeId(edge, idx);
      const causeKey = traceNodeKey(edge.cause);
      const isCycle = cycleEdgeKeys.has(eKey);
      const isShared = (downstreamCounts.get(causeKey) ?? 0) > 1;
      const summary: WorkspaceTraceEdgeSummary = {
        key: eKey,
        cause: edge.cause,
        task_id: edge.task_id,
        event_index: edge.event_index,
        ...(ev?.kind ? { event_kind: ev.kind } : {}),
        ...(ev?.at ? { event_at: ev.at } : {}),
        isCycle,
        isShared,
      };
      if (isCycle) cycleEdges.push(summary);
      return summary;
    });

    const layerNode: WorkspaceTraceLayerNode = {
      key,
      node,
      depth,
      isRoot: key === rootKey,
      outgoingCauses,
      downstreamCount: downstreamCounts.get(key) ?? 0,
    };
    const bucket = layerBuckets.get(depth);
    if (bucket) bucket.push(layerNode);
    else layerBuckets.set(depth, [layerNode]);
  }

  const layers = [...layerBuckets.entries()]
    .sort(([a], [b]) => a - b)
    .map(([depth, nodes]) => ({ depth, nodes }));

  return {
    rootKey,
    layers,
    cycleEdges,
    nodeCount: nodeMap.size,
    edgeCount: trace.edges.length,
    truncated: Boolean(trace.truncated),
  };
}

export function directionDisplayName(d: WorkspaceDirectionItem): string {
  return d.name?.trim() || d.title?.trim() || d.id;
}

function repositoryDisplayName(r: WorkspaceRepositoryItem): string {
  return r.name?.trim() || r.path || r.canonical_url || r.id;
}

/** Merges direction options from catalog and board groups without duplicates. */
export function buildDirectionOptions(
  board: TodoBoardProjection | null | undefined,
  catalog: readonly WorkspaceDirectionItem[],
): WorkspaceFilterOption[] {
  const byId = new Map<string, WorkspaceFilterOption>();
  for (const d of catalog) {
    if (!d.id || d.ended_at) continue;
    byId.set(d.id, { id: d.id, label: directionDisplayName(d) });
  }
  for (const g of board?.direction_groups ?? []) {
    const id = g.direction_id?.trim();
    if (!id) continue;
    const prev = byId.get(id);
    const label = g.label?.trim() || prev?.label || id;
    byId.set(id, { id, label, count: g.counts.total });
  }
  return [...byId.values()].sort((a, b) => a.label.localeCompare(b.label));
}

/** Merges repository options from catalog and board project groups without duplicates. */
export function buildRepositoryOptions(
  board: TodoBoardProjection | null | undefined,
  catalog: readonly WorkspaceRepositoryItem[],
): WorkspaceFilterOption[] {
  const byId = new Map<string, WorkspaceFilterOption>();
  for (const r of catalog) {
    const id = r.id?.trim();
    if (!id) continue;
    byId.set(id, { id, label: repositoryDisplayName(r) });
  }
  for (const pg of board?.project_groups ?? []) {
    for (const r of pg.repositories ?? []) {
      const id = r.repo_id?.trim();
      if (!id) continue;
      const prev = byId.get(id);
      const label = r.label?.trim() || prev?.label || id;
      const count = (prev?.count ?? 0) + pg.counts.total;
      byId.set(id, { id, label, count });
    }
  }
  return [...byId.values()].sort((a, b) => a.label.localeCompare(b.label));
}

/**
 * Projects a full workspace board down to a single direction scope for the right-hand
 * Direction Workspace Canvas without removing sibling directions from the left rail tree.
 */
export function scopeBoardToDirection(
  board: TodoBoardProjection | null | undefined,
  directionId: string,
): TodoBoardProjection | null {
  if (!board) return null;
  const dir = directionId.trim();
  if (!dir) return board;

  const matchedGroup = board.direction_groups.find((g) => g.direction_id?.trim() === dir);
  const scopedIds = new Set<string>(matchedGroup?.todo_ids ?? []);

  const closedKeys = new Set<string>(["done", "cancelled"]);
  let openTotal = 0;
  const countByKey = new Map<string, number>();

  const status_groups = board.status_groups.map((group) => {
    const entries = group.entries.filter((entry) => scopedIds.has(entry.todo_id));
    let totalCount = entries.length;
    if (group.key === "done" && matchedGroup) {
      totalCount = Math.max(entries.length, matchedGroup.counts.done);
    }
    countByKey.set(group.key, totalCount);
    if (!closedKeys.has(group.key)) {
      openTotal += totalCount;
    }
    return {
      ...group,
      total_count: totalCount,
      visible_count: entries.length,
      entries,
    };
  });

  const direction_groups = matchedGroup ? [matchedGroup] : [];
  const project_groups = (board.project_groups ?? []).filter(
    (pg) => pg.direction_id?.trim() === dir || pg.todo_ids.some((tid) => scopedIds.has(tid)),
  );
  const pending_decisions = (board.pending_decisions ?? []).filter((item) => scopedIds.has(item.todo_id));

  const needsYou = matchedGroup ? matchedGroup.counts.needs_you : (countByKey.get("needs_you") ?? 0);
  const inProgress = matchedGroup ? matchedGroup.counts.in_progress : (countByKey.get("in_progress") ?? 0);
  const pendingReview = matchedGroup ? matchedGroup.counts.pending_review : (countByKey.get("pending_review") ?? 0);
  const waiting = matchedGroup ? matchedGroup.counts.waiting : (countByKey.get("waiting") ?? 0);
  const done = matchedGroup ? matchedGroup.counts.done : (countByKey.get("done") ?? 0);
  const minOpen = needsYou + inProgress + pendingReview + waiting;

  return {
    ...board,
    status_groups,
    direction_groups,
    project_groups,
    pending_decisions,
    counts: {
      needs_you: needsYou,
      can_wait: countByKey.get("can_wait") ?? 0,
      in_progress: inProgress,
      pending_review: pendingReview,
      waiting,
      todo: countByKey.get("todo") ?? 0,
      someday: countByKey.get("someday") ?? 0,
      done,
      cancelled: countByKey.get("cancelled") ?? 0,
      open_total: Math.max(openTotal, minOpen),
    },
  };
}

/**
 * Collects the set of task IDs belonging to a selected direction scope (`null` when viewing the
 * global workspace). Combines `direction_groups` from both the active filtered board and the
 * cached unfiltered board, plus visible status-group entries of the direction-filtered board.
 */
export function collectDirectionScopedTaskIds(
  directionId: string,
  board: TodoBoardProjection | null | undefined,
  unfilteredBoard?: TodoBoardProjection | null,
): ReadonlySet<string> | null {
  const dir = directionId.trim();
  if (!dir) return null;
  const ids = new Set<string>();
  const addFromBoard = (source: TodoBoardProjection | null | undefined) => {
    if (!source) return;
    for (const dg of source.direction_groups ?? []) {
      if (dg.direction_id?.trim() === dir) {
        for (const tid of dg.todo_ids ?? []) ids.add(tid);
      }
    }
  };
  addFromBoard(unfilteredBoard);
  addFromBoard(board);
  return ids;
}

/** Filters pending decision groups to tasks inside the active direction scope. */
export function filterDecisionGroupsByTasks(
  data: WorkspaceDecisionGroups,
  scopedTaskIds: ReadonlySet<string> | null | undefined,
): WorkspaceDecisionGroups {
  if (!scopedTaskIds) return data;
  const groups: WorkspaceDecisionGroup[] = [];
  let totalPending = 0;
  for (const group of data.groups) {
    const items = group.items.filter((item) => scopedTaskIds.has(item.task_id));
    if (items.length === 0) continue;
    groups.push({ ...group, items, count: items.length });
    totalPending += items.length;
  }
  return { groups, total_pending: totalPending };
}

/** Filters active write-scope conflicts to pairs touching at least one task in the active scope. */
export function filterWriteConflictsByTasks(
  conflicts: readonly WorkspaceWriteConflict[],
  scopedTaskIds: ReadonlySet<string> | null | undefined,
): WorkspaceWriteConflict[] {
  if (!scopedTaskIds) return [...conflicts];
  return conflicts.filter((c) => scopedTaskIds.has(c.task_a) || scopedTaskIds.has(c.task_b));
}

export function mergeTrainItemCount(snapshot: WorkspaceMergeTrainSnapshot): number {
  return snapshot.repos.reduce((total, repo) => total + (repo.head ? 1 : 0) + repo.queue.length, 0);
}

/** Filters the read-only merge train snapshot to pull requests belonging to tasks in the active scope. */
export function filterMergeTrainByTasks(
  snapshot: WorkspaceMergeTrainSnapshot,
  scopedTaskIds: ReadonlySet<string> | null | undefined,
): WorkspaceMergeTrainSnapshot {
  if (!scopedTaskIds) return snapshot;
  const repos: WorkspaceMergeTrainRepoQueue[] = [];
  for (const repo of snapshot.repos) {
    const head = repo.head && scopedTaskIds.has(repo.head.todo_id) ? repo.head : undefined;
    const queue = repo.queue.filter((item) => scopedTaskIds.has(item.todo_id));
    if (!head && queue.length === 0) continue;
    repos.push({ repo_key: repo.repo_key, ...(head ? { head } : {}), queue });
  }
  const byTodo: Record<string, WorkspaceMergeTrainTodoBadge> = {};
  for (const [tid, badge] of Object.entries(snapshot.by_todo)) {
    if (scopedTaskIds.has(tid)) byTodo[tid] = badge;
  }
  return { repos, by_todo: byTodo };
}

/** Extracts lightweight workspace metadata for a single task from the board projection and catalogs. */
export function resolveTaskWorkspaceContext(
  taskId: string,
  board: TodoBoardProjection | null | undefined,
  directions: readonly WorkspaceDirectionItem[],
  repositories: readonly WorkspaceRepositoryItem[],
): TaskWorkspaceContext | null {
  if (!board) return null;
  let bucket: TodoBoardSectionKey | undefined;
  let matchedEntry: TodoBoardEntry | undefined;
  for (const group of board.status_groups) {
    const found = group.entries.find((e) => e.todo_id === taskId);
    if (found) {
      bucket = group.key;
      matchedEntry = found;
      break;
    }
  }

  let direction: { id: string; label: string } | undefined;
  for (const dg of board.direction_groups) {
    const id = dg.direction_id?.trim();
    if (!id) continue;
    if (dg.todo_ids.includes(taskId as never)) {
      const catalogMatch = directions.find((d) => d.id === id);
      direction = {
        id,
        label: dg.label?.trim() || (catalogMatch ? directionDisplayName(catalogMatch) : id),
      };
      break;
    }
  }

  const repoCatalogById = new Map(repositories.map((r) => [r.id, r]));
  const repoMap = new Map<string, { id: string; label: string; providerName?: string; url?: string }>();
  let projectLabel: string | undefined;
  for (const pg of board.project_groups ?? []) {
    if (!pg.todo_ids.includes(taskId as never)) continue;
    if (!projectLabel && (pg.label?.trim() || pg.project?.trim())) {
      projectLabel = pg.label?.trim() || pg.project?.trim();
    }
    for (const r of pg.repositories ?? []) {
      const id = r.repo_id?.trim();
      if (!id || repoMap.has(id)) continue;
      const cat = repoCatalogById.get(id);
      repoMap.set(id, {
        id,
        label: r.label?.trim() || (cat ? repositoryDisplayName(cat) : id),
        ...(cat?.provider_name ? { providerName: cat.provider_name } : cat?.provider ? { providerName: cat.provider } : {}),
        ...(cat?.canonical_url ? { url: cat.canonical_url } : {}),
      });
    }
  }

  const repoList = [...repoMap.values()];
  if (!bucket && !direction && !projectLabel && repoList.length === 0 && !matchedEntry?.parent_title && !matchedEntry?.child_summary) {
    return null;
  }

  return {
    ...(bucket ? { bucket } : {}),
    ...(direction ? { direction } : {}),
    ...(projectLabel ? { projectLabel } : {}),
    repositories: repoList,
    ...(matchedEntry?.parent_title ? { parentTitle: matchedEntry.parent_title } : {}),
    ...(matchedEntry?.child_summary && matchedEntry.child_summary.total > 0 ? { childSummary: matchedEntry.child_summary } : {}),
    foldedCount: matchedEntry?.folded_count ?? 0,
  };
}

// ── P4-8 Workspace Settings configuration clients ─────────────────────────────

export interface WorkspaceAttentionPrefs {
  manager: string;
  digest_window_minutes: TodosV2DigestWindowMinutes;
}

export interface WorkspaceDirectionConfig extends WorkspaceDirectionItem {
  notes?: string;
  notes_at?: string;
}

export async function fetchWorkspaceAttentionPrefs(
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceAttentionPrefs> {
  return api<WorkspaceAttentionPrefs>(`${PREFIX}/attention-prefs`, {
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
}

export async function saveWorkspaceAttentionPrefs(
  minutes: TodosV2DigestWindowMinutes,
  opts: WorkspaceRequestOptions = {},
): Promise<WorkspaceAttentionPrefs> {
  return api<WorkspaceAttentionPrefs>(`${PREFIX}/attention-prefs`, {
    method: "PUT",
    json: { digest_window_minutes: minutes },
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    isAuthContextCurrent: authFence(opts.owner),
  });
}

/**
 * DirectionNotes transport backed by `/api/v1/modules/task-workspace/directions*`.
 * Tracks each direction's latest `notes_at` revision for optimistic concurrency on PUT.
 */
export function workspaceDirectionNotesDeps(manager: string, owner?: string): DirectionNotesDeps {
  const notesAtById = new Map<string, string | null>();
  return {
    list: async (): Promise<DirectionNotesEntry[]> => {
      const res = await api<{ manager?: string; directions?: WorkspaceDirectionConfig[] }>(`${PREFIX}/directions`, {
        headers: managerHeaders(manager),
        dedupe: false,
        isAuthContextCurrent: authFence(owner),
      });
      if (res.manager && res.manager !== manager) {
        throw new Error("Direction list returned another assistant");
      }
      const list = Array.isArray(res.directions) ? res.directions : [];
      notesAtById.clear();
      return list.map((d) => {
        notesAtById.set(d.id, d.notes_at ?? null);
        return {
          id: d.id,
          name: d.name,
          title: d.title,
          project: d.project,
          ended: Boolean(d.ended_at),
          notes: d.notes,
          notes_at: d.notes_at,
        };
      });
    },
    save: async (id: string, notes: string): Promise<string> => {
      const expectedAt = notesAtById.get(id);
      const res = await api<{ notes?: string; notes_at?: string }>(`${PREFIX}/directions/${enc(id)}/notes`, {
        method: "PUT",
        json: expectedAt ? { notes, notes_at: expectedAt } : { notes },
        headers: managerHeaders(manager),
        isAuthContextCurrent: authFence(owner),
      });
      notesAtById.set(id, res.notes_at ?? null);
      return res.notes ?? "";
    },
  };
}


// ── Direction OKR read-only board API (/api/v1/modules/task-workspace/okr/*) ────
// Write endpoints (cycle save, observations, controls, collection, guidance,
// proposals, rollover, history and the custom presentation projection) were retired
// with PR A; only the current-direction board read remains.

export type OkrCyclePhase = "planning" | "tracking" | "review" | "closed";
export type OkrCycleStatus = "draft" | "active" | "paused" | "completed" | "archived";
export type OkrMetricDirection = "lower_is_better" | "higher_is_better";
export type OkrSeriesRole = "primary" | "control" | "history";
export type OkrMeasurementTrust = "missing" | "trusted" | "provisional" | "untrusted" | "definition_changed";
export type OkrFreshnessState = "fresh" | "stale" | "missing";
export type OkrCollectionState = "active" | "unauthorized" | "offline" | "unconfigured";
export type OkrWindowName = "24h" | "7d" | "30d" | "all";
export type OkrTargetStatus =
  | "not_configured"
  | "no_baseline"
  | "no_measurement"
  | "achieved"
  | "not_achieved"
  | "incomparable";

export interface OkrCycle {
  id: string;
  direction_id: string;
  tenure_id: string;
  title: string;
  objective?: string;
  phase: OkrCyclePhase;
  period_start: string;
  period_end: string;
  status: OkrCycleStatus;
  previous_cycle_id?: string;
  revision?: number;
}

export interface OkrRatioScope {
  numerator_id: string;
  denominator_id: string;
  population_id?: string;
}

export interface OkrMetricSpec {
  id: string;
  direction_id: string;
  title: string;
  unit?: string;
  statistic?: string;
  direction: OkrMetricDirection;
  baseline?: number;
  target?: number;
  definition_version: string;
  measurement_scope?: string;
  ratio_scope?: OkrRatioScope;
}

export interface OkrMetricSeries {
  id: string;
  metric_id: string;
  env_fingerprint: string;
  role: OkrSeriesRole;
  baseline_observation_id?: string;
  /** Expected measurement interval in nanoseconds (Go time.Duration). */
  expected_cadence?: number;
  /** Explicit staleness threshold in nanoseconds; zero falls back to twice the cadence. */
  stale_after?: number;
}

export interface OkrTrendEntry {
  id: string;
  from_obs_id: string;
  to_obs_id: string;
  delta: number;
  from_measured_at?: string;
  to_measured_at?: string;
}

export interface OkrReconciliation {
  baseline: number;
  current?: number | null;
  net_change?: number | null;
  change_rate?: number | null;
  measurement_trust: OkrMeasurementTrust;
  target_status?: OkrTargetStatus;
  baseline_observation_id?: string;
  current_observation_id?: string;
}

export interface OkrDefinitionMigration {
  from_obs_id: string;
  to_obs_id: string;
  from_definition_version: string;
  to_definition_version: string;
  from_denominator_id?: string;
  to_denominator_id?: string;
  from_population_id?: string;
  to_population_id?: string;
}

export interface OkrControls {
  ui_visible: boolean;
  target_accepted: boolean;
  collection_authorized: boolean;
  alerts_subscribed: boolean;
}

export type OkrKeyResultStatus = "met" | "partial" | "not_met" | "paused";

export interface OkrKeyResultEvidence {
  title: string;
  url: string;
}

export interface OkrKeyResult {
  id: string;
  title: string;
  status: OkrKeyResultStatus;
  acceptance: string;
  reason: string;
  gap?: string;
  next?: string;
  evidence?: OkrKeyResultEvidence[];
  verified_commit?: string;
  verified_at?: string;
  metric_ids?: string[];
}

export interface OkrCycleSnapshot {
  cycle: OkrCycle;
  key_results?: OkrKeyResult[];
  metrics: OkrMetricSpec[];
  series?: OkrMetricSeries[];
  revision: number;
  updated_at: string;
}

export interface OkrWindowSummary {
  window: OkrWindowName;
  /** False for a timed window when measurement timestamps are incomplete. */
  available: boolean;
  has_timestamps: boolean;
  /** Authoritative net change over the full ledger for this window. */
  delta: number;
  event_count: number;
}

export interface OkrSeriesState extends OkrReconciliation {
  series: OkrMetricSeries;
  migration?: OkrDefinitionMigration;
  recent_entries?: OkrTrendEntry[];
  /** Latest real observation measured_at; never the record's updated_at. */
  last_measured_at?: string;
  freshness_state?: OkrFreshnessState;
  collection_state?: OkrCollectionState;
  /** True when every ledger interval has a real measurement time. */
  has_timestamps?: boolean;
  /** Full-ledger window rollups, not the capped recent_entries list. */
  windows?: OkrWindowSummary[];
  updated_at: string;
}

export interface OkrMetricBoard {
  metric: OkrMetricSpec;
  primary_series_id?: string;
  series: OkrSeriesState[];
}

export interface OkrBoard {
  direction_id: string;
  tenure_id: string;
  controls: OkrControls;
  controls_revision: number;
  cycle?: OkrCycleSnapshot;
  metrics: OkrMetricBoard[];
}

export interface OkrDirectionQueryOptions extends WorkspaceRequestOptions {
  tenureId?: string;
}

export function isOkrUnavailableError(err: unknown): boolean {
  if (!(err instanceof ApiError)) return false;
  if (err.status === 503 || err.status === 404 || err.status === 501) return true;
  return err.code === "storage_unavailable" || err.code === "direction_not_found";
}

function okrQueryParams(params: Record<string, string | number | undefined>): Record<string, string> | undefined {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== "") out[k] = String(v);
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

export async function fetchDirectionOkrBoard(
  directionId: string,
  opts: OkrDirectionQueryOptions = {},
): Promise<OkrBoard> {
  const res = await api<Partial<OkrBoard>>(`${PREFIX}/okr/directions/${enc(directionId)}`, {
    query: okrQueryParams({
      tenure_id: opts.tenureId,
    }),
    headers: managerHeaders(opts.manager),
    signal: opts.signal,
    dedupe: false,
    isAuthContextCurrent: authFence(opts.owner),
  });
  return {
    direction_id: res.direction_id || directionId,
    tenure_id: res.tenure_id || "",
    controls: res.controls ?? {
      ui_visible: true,
      target_accepted: false,
      collection_authorized: false,
      alerts_subscribed: false,
    },
    controls_revision: typeof res.controls_revision === "number" ? res.controls_revision : 0,
    cycle: res.cycle,
    metrics: Array.isArray(res.metrics) ? res.metrics : [],
  };
}
