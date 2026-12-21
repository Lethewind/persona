// Core Task Kernel client types (#19908). Reuses the generated Wire types from
// schema/wire/task-{core,wait,external-run}.schema.json and aligns 1:1 with
// server/internal/assistant/task_read_detail.go, task_reads.go, task_writes.go,
// and server/internal/assistantwire/task_{reads,writes,timeline}.go.

import type { TodoRound, TodoStillRunning } from "../../lib/todo-view-wire";
import type { BriefCriterion, TaskBrief } from "../../lib/brief";
import type { Supervision } from "../../lib/supervision";
import type { ExternalBinding, ExternalPolicy, ExternalRef } from "../external-sources/api";
import type {
  CoreTaskPhase,
  TaskID,
  TaskList,
  TaskListCounts,
  TaskManagerID,
  TaskPageCursor,
  TaskSummary,
  TaskTitle,
  TaskWritten,
  UnknownCoreTaskPhase,
} from "../../lib/task-core-wire";
import type {
  TaskExternalRun,
  TaskExternalRunID,
  TaskExternalRunSource,
  TaskExternalRunStatus,
  TaskExternalRunSummary,
  TaskExternalRunURL,
  UnknownTaskExternalRunStatus,
} from "../../lib/task-external-run-wire";
import type {
  CoreTaskWait,
  TaskWaitKind,
  TaskWaitReason,
  UnknownTaskWaitKind,
} from "../../lib/task-wait-wire";
import type {
  AskResponse,
  TaskResultReport,
  TodoAgent,
  TodoAsk,
  TodoCheck,
  TodoDelivery,
  TodoDecisionLater,
  TodoImage,
} from "../../lib/todos";

export {
  CORE_TASK_PHASES,
  parseCoreTaskPhase,
  TaskCoreWireDefects,
  taskID,
  taskManagerID,
  taskPageCursor,
} from "../../lib/task-core-wire";
export type {
  CoreTaskPhase,
  TaskID,
  TaskList,
  TaskListCounts,
  TaskManagerID,
  TaskPageCursor,
  TaskSummary,
  TaskTitle,
  TaskWritten,
  UnknownCoreTaskPhase,
};

export {
  parseTaskWaitKind,
  TASK_WAIT_KINDS,
  TaskWaitWireDefects,
} from "../../lib/task-wait-wire";
export type {
  CoreTaskWait,
  TaskWaitKind,
  TaskWaitReason,
  UnknownTaskWaitKind,
};

export {
  parseTaskExternalRunStatus,
  TASK_EXTERNAL_RUN_STATUSES,
  taskExternalRunID,
  taskExternalRunSource,
  TaskExternalRunWireDefects,
} from "../../lib/task-external-run-wire";
export type {
  TaskExternalRun,
  TaskExternalRunID,
  TaskExternalRunSource,
  TaskExternalRunStatus,
  TaskExternalRunSummary,
  TaskExternalRunURL,
  UnknownTaskExternalRunStatus,
};

/** Composite identity for a Core Task across multiple managers. */
export interface TaskRef {
  manager: string;
  id: string;
}

/** Header carrying the list/revision validator (server/internal/assistantwire/task_reads.go). */
export const TASK_REVISION_HEADER = "X-Persona-Tasks-Revision";

/** Capability identifiers advertised by Managers and the Hub. */
export const CAPABILITY_TASKS_CONTRACTS = "tasks_contracts_v1";
export const CAPABILITY_TASKS_WRITE_ROUTES = "tasks_write_routes_v1";
export const CAPABILITY_TASKS_INBOX = "tasks_inbox_v1";

/** Stable machine error codes returned by Core Task routes. */
export const CODE_TASK_NOT_FOUND = "task_not_found";
export const CODE_TASKS_CONTRACTS_UNAVAILABLE = "tasks_contracts_unavailable";
export const CODE_TASK_REVISION_UNAVAILABLE = "task_revision_unavailable";
/** The hub would not pass a search on: a manager it would ask does not search (#25604). */
export const CODE_TASK_SEARCH_UNAVAILABLE = "task_search_unavailable";
export const CODE_ASSISTANT_OFFLINE = "assistant_offline";

export type TaskLinkRole = "delivery" | "reference" | "context";
export const TASK_LINK_ROLES: readonly TaskLinkRole[] = ["delivery", "reference", "context"];

export type TaskGateKind = "todo_done" | "pr_merged" | "manual_wait";
export const TASK_GATE_KINDS: readonly TaskGateKind[] = ["todo_done", "pr_merged", "manual_wait"];

export type TaskGateState = "active" | "satisfied" | "cancelled";

export interface TaskGateRecord {
  id: string;
  kind: TaskGateKind | (string & {});
  target: string;
  condition?: unknown;
  state: TaskGateState | (string & {});
  edge_epoch: number;
  created_at: string;
  updated_at: string;
  resolved_at?: string;
  /** A todo_done gate's task as the reader sees it: its title and whether it is open, done or cancelled (#26743). */
  target_title?: string;
  target_status?: "open" | "done" | "cancelled" | (string & {});
}

/** An open task waiting for this one to be done: the task page's Blocks (#26743). */
export interface TaskDependent {
  id: string;
  title: string;
}

export interface TaskGateInput {
  kind: TaskGateKind;
  target: string;
  condition?: unknown;
}

export interface TaskGateReply {
  gate: TaskGateRecord;
}

export interface TaskGatesReply {
  gates: TaskGateRecord[];
}

export interface TaskLinkRecord {
  id: string;
  kind: string;
  external_ref: string;
  source_extension?: string;
  role: TaskLinkRole | (string & {});
  delivery_state?: string;
  label?: string;
  url?: string;
  meta?: unknown;
  inbox_item_ids?: string[];
  created_at: string;
  updated_at: string;
}

export interface TaskLinkInput {
  id?: string;
  kind?: string;
  external_ref?: string;
  role?: TaskLinkRole;
  delivery_state?: string;
  label?: string;
  url?: string;
  meta?: unknown;
}

export interface TaskLinkReply {
  link: TaskLinkRecord;
}

export interface TaskLinksReply {
  links: TaskLinkRecord[];
}

export interface TaskInboxSelection {
  id: string;
  version?: string;
}

export interface TaskInboxLinkInput {
  items: TaskInboxSelection[];
  mark_done?: boolean;
  forward_once?: boolean;
}

export interface TaskFromInboxInput {
  items: TaskInboxSelection[];
  title?: TaskTitle;
  notes?: string;
  direction_id?: string;
  part_of?: string;
  mark_done?: boolean;
  bind_entity?: ExternalRef;
}

export interface TaskInboxBindingInput {
  external_ref: ExternalRef;
  policy?: ExternalPolicy;
  label?: string;
  detail?: string;
}

export interface TaskInboxUndo {
  items: { id: string; version: string; archive_id: string }[];
}

export interface TaskInboxRebindInput {
  to_task_id: string;
}

export interface TaskInboxFiling {
  changed?: string[];
  skipped?: string[];
  failed?: string[];
  undo?: TaskInboxUndo;
}

export interface TaskInboxLinkReply extends TaskInboxFiling {
  links: TaskLinkRecord[];
  forward_scheduled?: string[];
}

export interface TaskFromInboxReply extends TaskInboxFiling {
  task: TaskWritten;
  links: TaskLinkRecord[];
  binding?: ExternalBinding;
}

export interface TaskInboxBindingReply {
  binding: ExternalBinding;
  link: TaskLinkRecord;
}

export type TaskEventKind = "created" | "started" | "delivered" | "closed" | "cancelled" | "reopened";
export type TaskCauseKind = "task" | "decision" | "gate" | "external_run";

export interface TaskCauseRef {
  kind: TaskCauseKind | (string & {});
  id: string;
}

export interface TaskLifecycleEvent {
  kind: TaskEventKind | (string & {});
  at: string;
  cause_ref?: TaskCauseRef;
}

export interface TaskTimeline {
  id: TaskID;
  manager: TaskManagerID;
  events: TaskLifecycleEvent[];
}

export interface TaskDecisionRow {
  id: string;
  todo_id: string;
  question: string;
  choice: string;
  reason?: string;
  source: string;
  source_machine?: string;
  source_session?: string;
  source_message?: string;
  supersedes_id?: string;
  superseded_by?: string;
  superseded_at?: string | null;
  phase_completed_at?: string | null;
  created_at: string;
}

export interface TaskDecisionInput {
  question: string;
  choice: string;
  reason?: string;
  supersedes_id?: string;
  source?: string;
}

export type { TodoRound };

/**
 * Legacy estimate/review round shape retained for compatibility with older fixtures.
 * Note: `GET /api/v1/tasks/{id}` returns conversation history rounds (`TodoRound[]`) in
 * `TaskDetailsResponse.rounds`, while real supervision reviews live on `task.supervision.reviews`.
 */
export interface TaskRound {
  round: number;
  at?: string;
  started_at?: string;
  ended_at?: string;
  estimate_minutes?: number;
  actual_minutes?: number;
  status?: string;
  summary?: string;
  verdict?: string;
  note?: string;
  [key: string]: unknown;
}

/**
 * Wire entries of `TaskDetailsResponse.rounds`: live hubs return conversation timeline rounds
 * (`TodoRound[]`, from `server/internal/assistant/task_read_detail.go`), while legacy tests may
 * still pass explicit `TaskRound` fixtures.
 */
export type TaskDetailRound = TodoRound | TaskRound;

export interface TaskResult {
  id?: string;
  at?: string;
  summary?: string;
  verdict?: string;
  evidence?: string;
  url?: string;
  [key: string]: unknown;
}

export interface TaskRecap {
  summary?: string;
  at?: string;
  outcome?: string;
  [key: string]: unknown;
}

export interface TaskContextHandoff {
  id: string;
  todo_id?: string;
  from_machine?: string;
  from_session?: string;
  to_machine?: string;
  to_session?: string;
  summary?: string;
  note?: string;
  created_at: string;
  [key: string]: unknown;
}

export interface TaskWaitState {
  waiting_on?: string;
  reason?: string;
  until?: string;
  wait_target?: {
    kind?: string;
    ref?: string;
    summary?: string;
  };
}

/** Why a task's Agent did not start (`taskStartFailure`, #24265): the refusal's code and details (the plan task's
 *  `error_code` / `error_args`), the computer's name, and whether a plain Retry can help. */
export interface TaskStartFailure {
  code?: string;
  args?: Record<string, string>;
  machine?: string;
  retry: boolean;
}

/** Full detail row returned inside GET /api/v1/tasks/{id} (`taskDetails.task`). */
export interface TaskDetailRow extends Omit<TaskSummary, "done_at" | "cancelled_at"> {
  notes: string;
  created_at: string;
  origin?: string;
  plan_id?: string;
  done_at: string | null;
  done_by?: string;
  done_reason?: string;
  cancelled_at?: string | null;
  cancelled_reason?: string;
  reopened_at?: string | null;
  seen_at?: string | null;
  start_error?: string;
  /** Why its Agent did not start, by code, and whether Retry can help (#24265); present with start_error, absent from
   *  an older hub. */
  start_failure?: TaskStartFailure | null;
  /** The other launchers of its computer a Retry may start it with ("Use … instead", #10365). */
  retry_with?: string[];
  quiet: boolean;
  agents: TodoAgent[];
  images?: TodoImage[];
  brief?: TaskBrief | null;
  supervision?: Supervision | null;
  ask?: TodoAsk | null;
  decision_review?: TaskDecisionDismissalReply | null;
  decision_later?: TodoDecisionLater;
  delivery?: TodoDelivery | null;
  check?: TodoCheck | null;
  result_report?: TaskResultReport | null;
  stage?: string;
  stage_kind?: string;
  runtime_phase?: string;
  wait_state?: TaskWaitState | null;
  external_run?: TaskExternalRun | null;
}

/** Envelope returned by GET /api/v1/tasks/{id}. */
export interface TaskDetailsResponse {
  task: TaskDetailRow;
  criteria: BriefCriterion[];
  /** Conversation timeline rounds (`TodoRound[]` on wire); legacy `TaskRound` kept for fixture compatibility. */
  rounds: TaskDetailRound[];
  results?: TaskResult[];
  recap?: TaskRecap | null;
  decisions: TaskDecisionRow[];
  links?: TaskLinkRecord[];
  gates?: TaskGateRecord[];
  blocks?: TaskDependent[];
  handoffs?: TaskContextHandoff[];
}

/**
 * Committed task row returned by Core write endpoints (`assistantwire.TaskWritten`). It is the schema-generated
 * contract from `schema/wire/task-core.schema.json` (re-exported in the type block above), so the closed priority set
 * and the v2 scalars cannot drift from the server's wire shape (#34745, W2-S5b review P3).
 */

export interface TaskWriteReply {
  task: TaskWritten;
  /** What the task's Agent still runs when the owner's Done closed it (#25811). */
  still_running?: TodoStillRunning | null;
}

export interface TaskWriteOK {
  ok: boolean;
}

export interface TaskExternalRunReply {
  task: TaskWritten;
  changed: boolean;
}

export interface TaskRevisionReply {
  revision: string;
}

export interface TaskCreateInput {
  title: string;
  notes?: string;
}

export interface TaskEditInput {
  title?: string;
  notes?: string;
  done?: boolean;
}

export interface TaskAcceptInput {
  asked_at: string;
  option?: string;
  execution_mode?: string;
  execution_revision?: string;
  response?: AskResponse;
  answers?: Record<string, string>;
}

export interface TaskAcceptReply {
  ok?: boolean;
  delivered?: string;
  reason?: string;
  /** What the task's Agent still runs when the owner's Pass closed it (#25811). */
  still_running?: TodoStillRunning | null;
}

export interface TaskAskAnswerInput {
  option?: string;
  execution_mode?: string;
  execution_revision?: string;
  response?: AskResponse;
  text?: string;
  outcome?: "later" | "decline" | "undo";
  receipt?: string;
}

export interface TaskAskAnswered {
  ask: string;
  outcome: string;
  delivered?: string;
  reason?: string;
  receipt?: string;
}

export interface TaskDecisionDismissalReply {
  review_at: string;
  dismissal_id?: string;
}

export interface TaskDoneCheckReply {
  verdict?: string;
  reason?: string;
  applied?: boolean;
  skip?: string;
  [key: string]: unknown;
}

export interface TaskCapability {
  /** Whether the target manager (or common set) serves Core Task reads (`/api/v1/tasks*`). */
  canRead: boolean;
  /** Whether the target manager serves Core Task write routes (`tasks_write_routes_v1`). */
  canWrite: boolean;
  /** Whether capability is confirmed by live roster/hello/assistant state. */
  known: boolean;
}
