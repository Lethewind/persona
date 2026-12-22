import type { TodoGoalReview } from "./criterion-evidence-wire";
import type { DeliveryVerification } from "./delivery-verification";
import { formatDate, t } from "../i18n";
import { currentHeaders, noteItemManager, sameManager, MANAGER_HEADER } from "./manager-choice";
import { acceptanceStands, decisionDismissed, linkedParkInteraction, linkedParkOwnerAsk, parkInteractionID, reviewState, type Supervision } from "./supervision";
import type { LineageStep, TaskBrief } from "./brief";
import type { TodoPrimaryWait, TodoWait } from "./todo-wait-wire";
import type { TodoSummary, TodoStillRunning } from "./todo-view-wire";
import type {
  RepoGate as TodoRepoGate,
  TodoActiveBlocker,
  TodoBoardItemType,
  TodoChildSummary,
  TodoDecisionAsk,
  TodoDecisionOption,
  TodoWriteDelta,
} from "./todo-board-wire";
import { api, ApiError, credentialOwner, enc } from "./api";
import { getState, acceptTodoWrite } from "./store";
import { normalizeTaskWriteReply } from "./task-write-ack";
import { apiTaskTwin, taskOwnerHeaders } from "./task-twin";
import { taskDomainBackboneEnabled, personalItemToTodo, type PersonalItemLike, splitTodoPatchByDomain, isPersonalDomainRow } from "./todo-domain-wire";
import { parseAPIError, retryable, unrecoverableError } from "./api-errors";
import { activityOf, stateOf } from "./format";
import { foldedState } from "./child-sessions";
import { foldRows, homeKey } from "./folded-rows";
import { todoSessionOrder, splitAgentSessions, type AgentGroup, type AgentMutes } from "./agent-groups";
import { supervisorHeld } from "./supervisor-held";
import type { AgentState, Interaction, Machine, Question, Session } from "./types";
import type { Route } from "./router";
import { byTime } from "./times";
import { serverWaitReason, stateName, waitName } from "./state-labels";
import { usageLimitAgent } from "./usage-limit";

/** Number of closed rows per manager in the web's initial list projection. */
export const TODO_LIST_CLOSED_LIMIT = "20";

export type TodoAgentSource = "manual" | "space" | "spawned" | "chat";

export interface TodoAgent {
  machine_id: string;
  session_id: string;
  linked_at: string;
  released_at?: string | null;
  dismissed_at?: string | null;
  title?: string;
  cwd?: string;
  agent?: string;
  start_error?: string;
  source?: TodoAgentSource;
  via?: string;
}

export interface TodoSpace {
  machine_id: string;
  space: string;
  linked_at: string;
}

export type TodoResponsibleKind = "session" | "person";

export type {
  RepoGate as TodoRepoGate,
  TodoActiveBlocker,
  TodoBoardItemType,
  TodoBoardCounts,
  TodoBoardDirectionCounts,
  TodoBoardDirectionGroup,
  TodoBoardEntry,
  TodoBoardProjection,
  TodoBoardSectionKey,
  TodoBoardSidebarNode,
  TodoBoardStatusGroup,
  TodoChildSummary,
  TodoDecisionGroup,
  TodoDecisionGroupsResponse,
} from "./todo-board-wire";

/** A responsible party that is not a Persona-started agent (#12712). */
export interface TodoResponsible {
  kind: TodoResponsibleKind;
  name: string;
  machine_id?: string;
  session_id?: string;
}

/** The to-do's responsible party, when the hub sent a whole one (valid kind and non-empty name). */
export function responsibleOf(todo: Pick<Todo, "responsible"> | undefined): TodoResponsible | undefined {
  const r = todo?.responsible;
  if (!r) return undefined;
  if (r.kind !== "session" && r.kind !== "person") return undefined;
  const name = typeof r.name === "string" ? r.name.trim() : "";
  if (!name) return undefined;
  const machine_id = typeof r.machine_id === "string" && r.machine_id.trim() ? r.machine_id.trim() : undefined;
  const session_id = typeof r.session_id === "string" && r.session_id.trim() ? r.session_id.trim() : undefined;
  return {
    kind: r.kind,
    name,
    ...(machine_id ? { machine_id } : {}),
    ...(session_id ? { session_id } : {}),
  };
}

/** Private image metadata on a to-do; bytes are read separately from `url`. */
export interface TodoImage {
  id: string;
  mime: string;
  width: number;
  height: number;
  url: string;
  name?: string;
  size?: number;
}

/** The additive image upload accepted by both to-do creation paths. */
export interface TodoCreateOptions {
  images?: { id: string; mime: string; data: string; name?: string }[];
  operationId?: string;
  plan?: {
    item_type?: "personal" | "task";
    direction_id?: string;
    priority?: string;
  };
  /**
   * Explicit creation domain for the strict split (#34745). `task` (default for Agent/AI association creates) posts
   * to Core `/tasks`; `personal` posts to the Personal To-dos module. When omitted the capability gate and
   * `plan.item_type` decide, with the legacy `/todos` transport as the N-1 fallback.
   */
  domain?: "task" | "personal";
  /** Owning manager selector (same manager the create and its image rollback use). */
  manager?: string;
}

/** What the hub last read of a PR on GitHub (pr_status.go). */
export interface PRFacts { url: string; title?: string; head_oid?: string; state: "open" | "merged" | "closed"; draft: boolean; review: "required" | "approved" | "changes_requested" | "pending"; checks: "failure" | "pending" | "success" | "none"; conflicts: boolean; checked_at: string }

export interface TaskResultReport {
  id: string;
  state: "waiting" | "sending" | "delivered" | "retryable" | "unconfirmed";
  conversation?: string;
  can_send?: boolean;
  reason?: string;
}

/** One `after` prerequisite to-do resolved at read time by the hub with its current title and completion state. */
export interface PlanTaskPrerequisite {
  todo_id: string;
  title?: string;
  done: boolean;
}

export type TodoDecisionLaterReceipt = string & { readonly __brand: "TodoDecisionLaterReceipt" };

export interface TodoDecisionLater {
  round_at: string;
  later_until: string;
  receipt: TodoDecisionLaterReceipt;
}

type DecisionRound = Pick<Todo, "ask" | "decision_review">;

export function laterRound(todo: DecisionRound): string | undefined {
  if (!todo.decision_review?.dismissal_id) return todo.ask?.asked_at ?? todo.decision_review?.review_at;
}

export function activeDecisionLater(todo: DecisionRound & Pick<Todo, "decision_later">): TodoDecisionLater | undefined {
  if (todo.decision_later?.round_at === laterRound(todo)) return todo.decision_later;
}

export interface Todo {
  start_waiting?: boolean;
  /** Server-classified goal review; null clears it after a formal scope change. Older hubs omit it. */
  goal_review?: TodoGoalReview | null;
  category_id?: string;
  category_source?: "auto_rule" | "auto_ai" | "manual";
  /** The current Agent result's reporting status, supplied by the hub. */
  result_report?: TaskResultReport;
  /** Hub projection on list and detail reads. Older hubs omit it. */
  wait?: TodoWait | null;
  /** The manager-selected wait with its exact target identity. */
  primary_wait?: TodoPrimaryWait;
  id: string;
  title: string;
  notes?: string;
  /** First nonblank line on the list projection. */
  notes_preview?: string;
  /** The manager that owns this to-do on a multi-manager hub. */
  manager?: string;
  /** When it is due (#1683, docs/assistant/todos.md "Due date, reminder, priority"): a moment, or a day ("YYYY-MM-DD",
   * due by its end in the user's time zone); at most one. Unset from hubs without them. */
  due_at?: string | null;
  due_date?: string | null;
  /** When the phone is pushed about it, and when that was done (a new time is pushed again). */
  remind_at?: string | null;
  reminded_at?: string | null;
  /** "high" or "low"; unset or "" is normal. */
  priority?: string;
  /** The slug of the knowledge-base project it belongs to (#2581, docs/assistant/todos.md "Project"); unset for none. */
  project?: string;
  /** The to-do whose request this one is a piece of, and the pieces it waits for (docs/assistant/todos.md "Requests in
   *  pieces"); unset for a to-do that is no piece and from hubs without them. */
  part_of?: string;
  /** #31238: another open task already carrying this task's remaining work; the hub records it via task_review. */
  covered_by?: string;
  /** Server-resolved title of the covered_by target, when the projection resolves it. */
  covered_by_title?: string;
  /** Server-resolved parent title, also available when the parent is outside the list window. */
  parent_title?: string;
  /** The direction (leader conversation) this to-do is grouped under (#14704); unset for none. */
  direction_id?: string;
  /** Optional originating conversation linked to this to-do (1:N, supporting cross-direction rooms). */
  conversation_id?: string;
  /** Server-resolved effective direction ID under todos_v2 (#16939); unset when ungrouped or on older hubs. */
  effective_direction_id?: string;
  /** Server-resolved effective direction display name under todos_v2 (#16939); unset when ungrouped or on older hubs. */
  effective_direction_name?: string;
  after?: string[];
  /** Unmet prerequisite to-do IDs for a strict piece; an empty list means none, omission keeps legacy behavior. */
  prerequisite_blockers?: string[];
  /** Server-resolved `after` prerequisite to-dos with current titles and completion status; omitted when none. */
  prerequisites?: PlanTaskPrerequisite[];
  done_at?: string | null;
  created_at: string;
  updated_at: string;
  agents?: TodoAgent[];
  spaces?: TodoSpace[];
  /** Stored pictures; their private bytes are not embedded in list responses (#11084). */
  images?: TodoImage[];
  /** The assistant conversation that opened it as a task, and the plan (docs/assistant/unified-entry.md); unset for a todo made by hand. */
  origin?: string;
  plan_id?: string;
  /** The Inbox item this task was explicitly dispatched for. */
  inbox_item?: string;
  /** "concern" records a question the owner wants answered (docs/assistant/todos.md "Concerns"); unset for other to-dos and older hubs. */
  kind?: string;
  /** Additive audience metadata (#14619): "human" (personal to-do), "autonomous" (agent task), or unset for legacy rows. */
  audience?: string;
  /** Server-derived item classification (#15758): "personal" or "task"; unset on older hubs. */
  item_type?: TodoBoardItemType;
  /** "auto" when the hub marked the task done because its work was judged finished, with why (docs/assistant/todos.md "Automatic completion"). */
  done_by?: string;
  done_reason?: string;
  /** Cancellation is closed but not completed; the hub derives both fields for current and legacy rows (#5732). */
  cancelled_at?: string | null;
  cancelled_reason?: string;
  /** When the user last reopened it after it was done. */
  reopened_at?: string | null;
  /** When the owner last looked at it in Just finished: Got it, or opening it (#5707, lib/todo-seen.ts); a to-do seen
   *  since it got there is filed under Done (lib/todo-triage.ts). Unset when never seen, and from hubs before it. */
  seen_at?: string | null;
  /** Opened from the main conversation while "notify tasks the main chat dispatched only in the main chat" was on (#1731). */
  quiet?: boolean;
  /** The task's agent did not start, and why: the hub ended it there (done_at is set too, #1077). */
  start_error?: string;
  /** The main conversation supervises it (#3124): what done means and where its review stands (lib/supervision.ts). */
  supervision?: Supervision;
  /** Compact collaboration-role stage state while the Labs switch is on; absent off, for older hubs and when none runs. */
  role_pipeline?: import("./task-core-wire").RolePipelineSummary;
  /** How far the work got (`plan` / `develop` / `review` / `merge` / `deploy` / `verify`, #2776); unset on hubs that
   * don't send it, and unknown values draw nothing (lib/todo-stage.ts). */
  stage?: string;
  /** "code" uses the six stages; "general" hides them. Unset or unknown kinds keep the existing stage behavior. */
  stage_kind?: string;
  /** Closed with nothing left to deploy (#11590): the bar ends with Done after `stage` instead of marking it current.
   *  Unset while open, for work that went out or is held short of live, and from hubs before it. */
  stage_done?: boolean;
  /** The pull or merge request the work is in, when the hub knows one. */
  pr_url?: string;
  /** Fresh, observational pull request facts; these do not change the task lifecycle. */
  pr_status?: PRFacts;
  /** Facts of its earlier PRs, newest first (#7935): work spanning several PRs waits for merge while any is open. */
  other_prs?: PRFacts[];
  /** How far its finished work went out; short of live, where it is held and who can unhold it (docs/assistant/todos.md "Delivery"). */
  delivery?: TodoDelivery;
  /** Task-level delivery closeout override; when present it wins over the assistant-wide setting. */
  delivery_gate?: string;
  /** The hub's latest automatic completion check of its work, while still current (#3180, docs/assistant/todos.md
   *  "Automatic completion"); unset before one, after a reopen or a new turn, and from hubs without it. */
  check?: TodoCheck;
  /** The chat thread the todo is bound to (#5279, docs/assistant/todos.md "Chat thread"); unset while it has none. */
  thread?: TodoThread;
  /** Optional responsible party that is not a Persona-started agent (#12712); linked agents take precedence when present. */
  responsible?: TodoResponsible;
  /** What it waits on from the user (#2056, docs/assistant/todos.md "Waiting for the owner"); unset while nothing does,
   *  and from hubs before it. */
  ask?: TodoAsk;
  /** Current task-review decision, including a receipt-scoped dismissal; absent on older hubs. */
  decision_review?: { review_at: string; dismissal_id?: string };
  /** Observation-only lifecycle projection from the same LifecycleRows source as the Overview digest. Read
   *  model only: these clocks/state never close a to-do; absent on older hubs or stores without the projection. */
  lifecycle_state?: string;
  review_at?: string | null;
  expires_at?: string | null;
  last_reviewed_at?: string | null;
  decision_later?: TodoDecisionLater;
  /** Nobody is working on it (#3618, docs/assistant/todos.md "Nobody is working on this"): every agent of this open
   *  to-do is gone and nothing brings one back. `reason`: `error` (closed after a model error), `offline` (its computer
   *  is not connected) or `closed`; `since` is when the hub first saw it. Unset otherwise, and from hubs before it. */
  orphaned?: { reason?: "error" | "offline" | "closed" | (string & {}); since?: string };
  /** The brief its work is held to and the to-dos that worked for it, oldest first (#3822, lib/brief.ts,
   *  docs/assistant/unified-entry.md "Briefs"); unset for a to-do that is no task, and from hubs before briefs. */
  brief?: TaskBrief;
  lineage?: LineageStep[];
  /** The owner's latest restore of it, and until when they put it off (Someday; a far date means no date), as the hub
   *  keeps them (docs/assistant/todos.md "Restores and Someday"); unset when never, and from hubs before them. */
  restored_at?: string | null;
  someday_until?: string | null;
  /** The hub's view of the row (#10226, docs/assistant/todo-status-sop.md "The hub's view"): read only behind
   *  Developing Persona's switches for now (features/tasks/todo-view-gates.ts). Unset from managers without `todo_view`. */
  view?: TodoSummary;
  /** Server-computed weakest-link Target Repo delivery gate summary, populated only when todos_v2 === true (#15699). */
  repo_gate?: TodoRepoGate;
  /** Active persistent blocker edges blocking this to-do, populated only when todos_v2 === true (#16135, #16138). */
  active_blockers?: TodoActiveBlocker[];
  /** Read-only direct child progress summary on parent goals, populated only when todos_v2 === true (#16432). */
  child_summary?: TodoChildSummary;
}

/** The Web's two item types, including explicit aliases accepted on reads. */
export function explicitTodoItemType(itemType: Todo["item_type"]): "personal" | "task" | undefined {
  switch (itemType) {
    case "personal":
    case "quick":
    case "concern":
      return "personal";
    case "task":
    case "goal":
      return "task";
  }
}

/** The hub's item type wins, followed by its audience and the task fields sent by older hubs. */
export function isAgentTask(todo: Pick<Todo, "item_type" | "audience" | "agents" | "supervision" | "origin" | "plan_id" | "brief" | "start_error">): boolean {
  const explicit = explicitTodoItemType(todo.item_type);
  if (explicit) return explicit === "task";
  if (todo.audience === "autonomous") return true;
  if (todo.audience === "human") return false;
  return Boolean(todo.agents?.length || todo.supervision || todo.origin || todo.plan_id || todo.brief || todo.start_error);
}

/** Whether this closed to-do was cancelled, including the legacy supervision-only representation. */
export function isCancelled(todo: Pick<Todo, "cancelled_at" | "done_at" | "done_by" | "supervision">): boolean {
  return Boolean(todo.cancelled_at) || todo.done_by === "cancelled" || (todo.done_by === "review" && reviewState(todo) === "cancelled");
}

/** Whether the hub's view marks this failed start as superseded by another to-do (#21809). */
export function isSupersededFailedStart(todo: Pick<Todo, "view">): boolean {
  return todo.view?.reason === "superseded" || todo.view?.line?.key === "superseded";
}

/** Match the hub's closed cursor window, where a failed start is still open for retry unless superseded. */
export function isClosedForHistory(todo: Todo): boolean {
  return (Boolean(todo.done_at) && (!todo.start_error || isCancelled(todo))) || isSupersededFailedStart(todo);
}

/** "Nobody is working on this" and why ("closed after an error"), for an open to-do the hub found orphaned; undefined
 *  for every other. A reason this page does not know leaves the lead alone. */
export function orphanedLine(todo: Pick<Todo, "orphaned" | "done_at">): { lead: string; reason: string } | undefined {
  if (!todo.orphaned || todo.done_at) return undefined;
  const reason = todo.orphaned.reason;
  return { lead: t("lib-todos.orphaned"), reason: reason === "error" || reason === "offline" || reason === "closed" ? t(`lib-todos.orphaned_${reason}`) : "" };
}

/**
 * The ask a to-do waits on, as GET /todos carries it: a deployed to-do's "Please verify" (no outcome), or a supervised
 * task's conclusion — `done`, `cannot` (cannot be done) or `decide` (needs the user's decision, with the option the
 * supervisor recommends when it has one). `verdict` is the line its Lark card says, in the request's language;
 * `asked_at` is the round, which POST /todos/{id}/accept takes back (an earlier round's is 409).
 */
export interface TodoAsk extends TodoDecisionAsk {
  /** An expired ask_user's original form. Answer it on the to-do, not its expired interaction. */
  questions?: Question[];
  /** The conversation whose ask_user card expired into this todo (#1617); homes it in that conversation's Needs-you
   *  tray without making it an origin task. Absent on every other ask. */
  ask_conversation?: string;
  /** Sanitized visual evidence supplied with a needs_user decision. */
  visual_evidence?: {
    screenshots?: {
      label?: string;
      caption?: string;
      img_key?: string;
      preview_url?: string;
      image_url?: string;
      /** The server deterministically rejected this image (outside roots, unreadable, too large, wrong type). */
      unavailable?: boolean;
    }[];
  };
}

/** The fixed answers of a decision the web app knows (`TodoAsk.responses`); views/assistant/DecisionRow lists them. */
export type AskResponse = "decide_yourself" | "not_what_i_asked" | "explain_first";

/** Compact actions cannot accept a writable continuation without showing its execution permissions. */
export function hasExecutionOffer(ask?: TodoAsk | null): boolean {
  return ask?.outcome === "decide" && Array.isArray(ask.options) && ask.options.some((option) => option?.execution_permission);
}

/** A decision normally needs at least two choices. Even a single execution option needs its permission preview. */
export function askOptions(ask: TodoAsk): TodoDecisionOption[] {
  if (ask.outcome !== "decide" || !Array.isArray(ask.options)) return [];
  const list = ask.options.filter((o) => o && typeof o.label === "string" && o.label.trim());
  return list.length >= 2 || list[0]?.execution_permission ? list : [];
}

/** What the one button of an ask does: take a decision's recommendation, acknowledge a conclusion that only tells, or
 *  accept a deployed to-do as verified. */
export type AskTake = "take" | "ack" | "accept";

/** The ask a to-do waits on, when the hub sent a whole one (a verdict line and a round to answer). */
export function openAsk(todo: Pick<Todo, "ask">): TodoAsk | undefined {
  const a = todo.ask;
  return a && a.verdict && a.asked_at ? a : undefined;
}

/** The current Pass round of a task its supervisor explicitly asked the owner to verify. */
export function personalVerificationAsk(todo: Todo): TodoAsk | undefined {
  const ask = openAsk(todo);
  return reviewState(todo) === "user_check" && ask && !ask.outcome ? ask : undefined;
}

/** The open decision a supervisor raised for the owner through task_review. */
export function taskReviewDecisionAsk(todo: Todo): TodoAsk | undefined {
  const ask = openAsk(todo);
  return !todo.done_at && !activeDecisionLater(todo) && reviewState(todo) === "needs_user" && !decisionDismissed(todo) &&
    ask?.outcome === "decide" && !ask.questions?.length ? ask : undefined;
}

/** What the ask's button does; none for a decision that recommends nothing: nothing for one tap to take, so it is
 *  answered in its conversation (or on its Lark card). */
export function askTake(ask: TodoAsk): AskTake | undefined {
  if (ask.outcome === "decide") return ask.recommend || hasExecutionOffer(ask) ? "take" : undefined;
  return ask.outcome ? "ack" : "accept";
}

/** The tone of an ask's verdict: a decision waits on the user, what cannot be done is red, done (or deployed) is green. */
export function askTone(ask: TodoAsk): "attention" | "red" | "green" {
  return ask.outcome === "decide" ? "attention" : ask.outcome === "cannot" ? "red" : "green";
}

/** A chat thread a todo is bound to: the channel, the chat and the thread in it name it; the title is only a label. */
export interface TodoThread {
  channel: string;
  chat_id: string;
  thread_id: string;
  title: string;
}

export interface TodoDelivery {
  state: "live" | "pr" | "merged" | "off" | "none" | string;
  gate?: string;
  /** Who can unhold it. `supervisor` (#13191): an owner hold an Agent reported on a supervised task that its supervisor
   *  has not reviewed yet; it is not the owner's until the supervisor opens a decision. Only `user` is the owner's. */
  unblock?: "user" | "agent" | "other" | "supervisor" | string;
  at?: string;
}

/** A completion check: `verdict` is `done`, `not_done`, `waiting`, `needs_user`, `undelivered` or `unsure` (others may
 *  come); `reason` is the judge's line in the user's language; `work_since` the start of the work it judged. */
export interface TodoCheck {
  verdict: string;
  reason?: string;
  at: string;
  work_since?: string;
  delivery_verification?: DeliveryVerification;
}

/** Why a stopped task is still open, from its completion check (#3180): the reason ("" when the judge gave none) while
 *  the task is neither working nor done and its check, newer than its latest reopen, found it not done; else undefined
 *  (no check, or one that says done or unsure). `state` is the row's task state. */
export function stoppedReason(todo: Pick<Todo, "check" | "done_at" | "reopened_at"> | undefined, state: string | undefined): string | undefined {
  const check = todo?.check;
  if (!todo || !check?.verdict || todo.done_at) return undefined;
  if (state === "working" || state === "done" || state === "accepted" || state === "cancelled") return undefined;
  if (check.verdict === "done" || check.verdict === "unsure") return undefined;
  if (todo.reopened_at && !(Date.parse(check.at) >= Date.parse(todo.reopened_at))) return undefined;
  return check.reason?.trim() ?? "";
}

/** An open task whose work is finished but held short of live (stopped at a PR, merged, off by default); else null. */
export function heldDelivery(todo: Todo): TodoDelivery | null {
  const d = todo.delivery;
  if (todo.done_at || !d) return null;
  return d.state === "pr" || d.state === "merged" || d.state === "off" ? d : null;
}

/** Its finished work waits for its supervisor to read an owner hold its Agent reported (`unblock` supervisor, #13191):
 *  the supervisor's to turn into a decision, park or send on, never the owner's Needs you. */
export function heldForSupervisor(todo: Todo): boolean {
  return heldDelivery(todo)?.unblock === "supervisor";
}

export type TodoStatus = "done" | "needs_you" | "interrupted" | "usage_limit" | "unread" | "working" | "waiting" | "follow_up" | "not_started" | "queued" | "failed";

/** Where a status sorts, as the task board orders its sections (lib/task-board.ts): what the user must act on first —
 *  Needs you, Awaiting review (rank 2, see todoRank), Failed to start — then Working, Finished, Stopped, Done (#4896). */
export const TODO_STATUS_RANK: Record<TodoStatus, number> = {
  needs_you: 0,
  interrupted: 1,
  usage_limit: 1.5, // after Interrupted, before Awaiting review (todoRank returns 2)
  failed: 3,
  working: 4,
  waiting: 4.5, // under way like Working, its agent between rounds (#3274)
  queued: 4.75,
  not_started: 5,
  unread: 6,
  follow_up: 7,
  done: 8,
};

/** A status's tone. `attention` is the cross-client Needs-you blue for items that need the owner (`needs_you` and owner
 *  waits in lib/todo-wait-reason.ts todoLook, #11090). */
export type TodoTone = "red" | "green" | "amber" | "idle" | "off" | "attention";

/** The text color of a status's tone (TODO_STATUS_INFO, todoLook), as the Tasks page and the overview draw it. */
export const TODO_TONE_CLASS: Record<TodoTone, string> = {
  red: "text-red",
  green: "text-green",
  amber: "text-orange",
  idle: "text-ink-3",
  off: "text-ink-3",
  attention: "text-status-needs-ink",
};

/** A task that waits for the user's review while nothing of it runs or asks, so it is the user's rather than just stopped
 *  or finished-unseen (#4896): a supervised one whose work was judged finished (#3124), or an open one whose result
 *  waits on them — to verify, to acknowledge, or to decide (its `ask`, #2056). */
export function awaitsReview(todo: Todo, status: TodoStatus): boolean {
  const reviewRequired = reviewState(todo) === "pending_review" || !!openAsk(todo) || (todo.kind !== "concern" && todo.delivery?.state === "live");
  return !todo.done_at && !acceptanceStands(todo) && !waitsForOwner(todo) && reviewRequired && (status === "follow_up" || status === "unread" || status === "not_started");
}

/** A task's place in the order: its status's rank, Awaiting review right after Needs you, Cancelled after Done. */
export function todoRank(todo: Todo, status: TodoStatus): number {
  if (isCancelled(todo)) return 9;
  return awaitsReview(todo, status) ? 2 : TODO_STATUS_RANK[shownStatus(todo, status)];
}

/** Each status's word and tone. Waiting's are the word for a wait nothing names, neutral: where the to-do and its Agents
 *  are at hand, lib/todo-wait-reason.ts todoLook names what it waits on (#11090). */
export const TODO_STATUS_INFO: Record<TodoStatus, { label: string; tone: TodoTone }> = {
  done: { label: stateName("done"), tone: "off" },
  needs_you: { label: stateName("needs_you"), tone: "attention" },
  interrupted: { label: stateName("interrupted"), tone: "red" },
  usage_limit: { label: t("lib-usage-limit.short"), tone: "amber" },
  unread: { label: stateName("unread"), tone: "green" },
  working: { label: stateName("working"), tone: "amber" },
  waiting: { label: waitName("unknown"), tone: "idle" },
  follow_up: { label: stateName("follow_up"), tone: "idle" },
  not_started: { label: stateName("not_started"), tone: "off" },
  queued: { label: stateName("queued"), tone: "idle" },
  failed: { label: stateName("failed"), tone: "red" },
};

/** Nothing of the task runs (it ended, stopped, or never started): the user may remove it (#1142). */
export function isRemovable(status: TodoStatus): boolean {
  return status !== "working" && status !== "needs_you";
}

export type SessionLookup = ((mid: string, sid: string) => Session | undefined) & {
  /** Exact pending-card lookup, present when the caller supplied its current interaction list. */
  interaction?: (id: string) => Interaction | undefined;
  /** A run's own pending cards and any folded under it. */
  pendingCards?: (mid: string, sid: string) => readonly Interaction[] | undefined;
};

/** The hub closed it because its task's work was judged finished; reopening undoes it (docs/assistant/todos.md "Automatic completion"). */
export function isAutoDone(todo: Todo): boolean {
  return Boolean(todo.done_at) && todo.done_by === "auto";
}

/** Its supervisor closed it after reviewing the work (done_by review, #3124). */
export function isReviewDone(todo: Todo): boolean {
  return Boolean(todo.done_at) && todo.done_by === "review";
}

/** Whether a finished row strikes its title through: every cancellation representation used for Cancelled filing
 *  (#11677). A task that succeeded — accepted, deployed, ticked by the owner or auto-completed — keeps a plain muted
 *  title; the filled check and the muted tone already say it is closed. A row still open (a failed start waiting on
 *  the owner) is never struck (#3713). */
export function strikesThrough(todo: Todo, open: boolean): boolean {
  return !open && isCancelled(todo);
}

/** An open task its supervisor accepted, reopened by the hub when its agent got more work, with nothing of it running
 *  or asking now: it reads as accepted, not "Follow up" (#3156, docs/assistant/todo-status-sop.md "Accepted tasks").
 *  An open concern still waits for its report, so neither an accepted verdict nor its done styling applies (#3582). */
export function acceptedAtRest(todo: Todo, status: TodoStatus): boolean {
  return todo.kind !== "concern" && !todo.done_at && (!waitsForOwner(todo) || decisionDismissed(todo)) && acceptanceStands(todo) && (status === "follow_up" || status === "unread" || status === "not_started" || status === "usage_limit");
}

/** An undismissed decision only the owner can move reads Waiting for you, consistently with triage and the snapshot (#5732). */
export function waitsForOwner(todo: Todo): boolean {
  const outcome = openAsk(todo)?.outcome;
  return !todo.done_at && !activeDecisionLater(todo) && !decisionDismissed(todo) && (reviewState(todo) === "needs_user" || outcome === "decide" || outcome === "cannot");
}

/** The status a row draws its tone and mark from: Done for an accepted task at rest, else its own. */
export function shownStatus(todo: Todo, status: TodoStatus): TodoStatus {
  if (acceptedAtRest(todo, status)) return "done";
  if (waitsForOwner(todo)) return "needs_you";
  return awaitsReview(todo, status) ? "unread" : status;
}

export const PR_STATUS_FRESH_MS = 15 * 60_000;

export function normalizedPR(url: string | undefined): string {
  return (url ?? "").trim().replace(/[#?].*$/, "").replace(/\/+$/, "").toLowerCase();
}

function parseTimestampMs(at: string | null | undefined): number {
  if (!at) return 0;
  const v = Date.parse(at);
  return Number.isNaN(v) ? 0 : v;
}

/** Its PRs with fresh facts saying open and non-draft: the current one first, then earlier ones newest first (#7935). */
export function openMergePRs(todo: Todo, now: number): PRFacts[] {
  const fresh = (f: PRFacts) => {
    const checked = parseTimestampMs(f.checked_at);
    return !!checked && now - checked >= 0 && now - checked <= PR_STATUS_FRESH_MS && f.state === "open" && !f.draft;
  };
  const out: PRFacts[] = [];
  const current = todo.pr_status;
  if (current && todo.pr_url && normalizedPR(todo.pr_url) === normalizedPR(current.url) && fresh(current)) out.push(current);
  for (const f of todo.other_prs ?? []) if (normalizedPR(f.url) !== normalizedPR(todo.pr_url) && fresh(f)) out.push(f);
  return out;
}

function prBlockerLook(blockers: readonly string[] | undefined): { label: string; tone: TodoTone } | undefined {
  if (!blockers?.length) return undefined;
  // Severity aligned with server/internal/assistant/todo_repo_gate.go: ci > conflict > changes.
  if (blockers.includes("checks_failing") || blockers.includes("checks_failed")) return { label: t("todos.status_pr_checks_failed"), tone: "red" };
  if (blockers.includes("conflicts")) return { label: t("todos.status_pr_conflicts"), tone: "red" };
  if (blockers.includes("changes_requested")) return { label: t("todos.status_pr_changes_requested"), tone: "amber" };
  if (blockers.includes("review_required")) return { label: t("todos.status_pr_in_review"), tone: "idle" };
  if (blockers.includes("checks_pending")) return { label: t("todos.status_pr_checks_pending"), tone: "idle" };
  return undefined;
}

function openPRFactsLook(prs: readonly PRFacts[]): { label: string; tone: TodoTone } | undefined {
  if (!prs.length) return undefined;
  if (prs.some((f) => f.checks === "failure" || (f.checks as string) === "failing")) return { label: t("todos.status_pr_checks_failed"), tone: "red" };
  if (prs.some((f) => f.conflicts)) return { label: t("todos.status_pr_conflicts"), tone: "red" };
  if (prs.some((f) => f.review === "changes_requested")) return { label: t("todos.status_pr_changes_requested"), tone: "amber" };
  if (prs.some((f) => f.review === "required" || (f.review as string) === "review_required")) return { label: t("todos.status_pr_in_review"), tone: "idle" };
  if (prs.some((f) => f.checks === "pending")) return { label: t("todos.status_pr_checks_pending"), tone: "idle" };
  return { label: t("todos.status_pr_waiting_merge"), tone: "idle" };
}

export type TodoRepoGateLook = (gate: TodoRepoGate | undefined) => { label: string; tone: TodoTone } | undefined;

/** Accurate label and tone for an open to-do with a non-draft open PR (projected wait, fresh PR facts, or target repo gate). */
export function openPRLook(todo: Todo, now = Date.now(), repoGateLook?: TodoRepoGateLook): { label: string; tone: TodoTone } | undefined {
  if (todo.done_at) return undefined;
  if (todo.wait?.kind === "pr_merge") {
    return prBlockerLook(todo.wait.pr_blockers) ?? openPRFactsLook(openMergePRs(todo, now)) ?? { label: t("todos.status_pr_waiting_merge"), tone: "idle" };
  }
  return openPRFactsLook(openMergePRs(todo, now)) ?? repoGateLook?.(todo.repo_gate);
}

/** Display label and tone when an open to-do has no active agent handling it: open non-draft PR state, parked hold,
 *  or an open main-chat concern ("Tracking") instead of a misleading "Not started". */
export function todoRestLook(todo: Todo, status: TodoStatus, now = Date.now(), repoGateLook?: TodoRepoGateLook): { label: string; tone: TodoTone } | undefined {
  if (todo.done_at || isCancelled(todo)) return undefined;
  if (todo.supervision?.state === "user_check" || acceptedAtRest(todo, status) || waitsForOwner(todo) || awaitsReview(todo, status)) return undefined;
  if (status !== "not_started" && status !== "follow_up") return undefined;
  const pr = openPRLook(todo, now, repoGateLook);
  if (pr) return pr;
  if (todo.supervision?.state === "parked" && !openAsk(todo)) {
    if (todo.supervision.parked?.handoff) return { label: TODO_STATUS_INFO.waiting.label, tone: "idle" };
    if (status === "not_started") {
      const label = todo.supervision.parked?.evidence?.kind === "merge_review" ? t("task-wait.kind_merge_review") : t("todos.status_parked");
      return { label, tone: "idle" };
    }
  }
  if (status === "not_started" && todo.kind === "concern") {
    return { label: t("todos.status_tracking"), tone: "idle" };
  }
  return undefined;
}

/** The status's label for this todo: "Auto-completed" for one the hub closed, "Accepted" for one its supervisor did
 *  (or accepted and nothing runs again), open PR / parked state, or "Tracking" for an open concern with no active agent. */
export function todoStatusLabel(todo: Todo, status: TodoStatus, now = Date.now(), repoGateLook?: TodoRepoGateLook): string {
  if (isCancelled(todo)) return t("lib-todos.review_cancelled");
  if (!todo.done_at && todo.supervision?.state === "user_check") return t("assistant-tasks.review_user_check");
  if (acceptedAtRest(todo, status)) return t("lib-todos.review_done");
  if (waitsForOwner(todo)) return stateName("needs_you");
  if (awaitsReview(todo, status)) return t("assistant-tasks.review_pending");
  if (status === "done" && isReviewDone(todo)) return todo.supervision?.state === "cancelled" ? t("lib-todos.review_cancelled") : t("lib-todos.review_done");
  if (!todo.done_at && todo.wait != null && (status === "not_started" || status === "follow_up")) {
    if (todo.wait.kind === "pr_merge") return openPRLook(todo, now, repoGateLook)?.label ?? t("todos.status_pr_waiting_merge");
    return waitName(serverWaitReason(todo.wait));
  }
  const rest = todoRestLook(todo, status, now, repoGateLook);
  if (rest) return rest.label;
  return status === "done" && isAutoDone(todo) ? t("lib-todos.auto_done") : TODO_STATUS_INFO[status].label;
}

const pendingCardsByRun = new WeakMap<readonly Interaction[], Map<string, Interaction[]>>();

function runCardIndex(interactions: readonly Interaction[]): Map<string, Interaction[]> {
  const cached = pendingCardsByRun.get(interactions);
  if (cached) return cached;
  const runs = new Map<string, Interaction[]>();
  const add = (key: string, ix: Interaction) => {
    const cards = runs.get(key);
    if (cards) cards.push(ix);
    else runs.set(key, [ix]);
  };
  for (const ix of interactions) {
    if (ix.mirror_of) continue;
    const origin = `${ix.machine_id}/${ix.session_id}`;
    const home = homeKey(ix);
    add(origin, ix);
    if (home !== origin) add(home, ix);
  }
  pendingCardsByRun.set(interactions, runs);
  return runs;
}

export function withInteractionLookup(base: SessionLookup, interactions: readonly Interaction[]): SessionLookup {
  const lookup: SessionLookup = (mid: string, sid: string) => base(mid, sid);
  // Resolve an explicit park by ID. Share the run index across lookups of the same pending list.
  lookup.interaction = (id) => interactions.find((ix) => ix.id === id);
  lookup.pendingCards = (mid, sid) => runCardIndex(interactions).get(`${mid}/${sid}`);
  return lookup;
}

export function makeSessionLookup(sessions: Session[] | Record<string, Session[]>, interactions?: readonly Interaction[]): SessionLookup {
  let base: SessionLookup;
  if (Array.isArray(sessions)) {
    const map = new Map<string, Session>();
    for (const s of sessions) map.set(`${s.machine_id}/${s.session_id}`, s);
    base = (mid, sid) => map.get(`${mid}/${sid}`);
  } else {
    base = (mid, sid) => (sessions[mid] ?? []).find((s) => s.session_id === sid);
  }
  return interactions ? withInteractionLookup(base, interactions) : base;
}

function cardOwner(agent: TodoAgent, lookup?: SessionLookup): "user" | "supervisor" | "assistant" | undefined {
  const cards = lookup?.pendingCards?.(agent.machine_id, agent.session_id);
  if (!cards?.length) return undefined;
  if (cards.some((ix) => !ix.delegating)) return "user";
  return cards.every(supervisorHeld) ? "supervisor" : "assistant";
}

/** A run as shown in its task. Pending cards can move before the run's next state update. */
export function todoAgentState(agent: TodoAgent, session: Session | undefined, lookup?: SessionLookup): AgentState {
  const owner = cardOwner(agent, lookup);
  if (owner === "user") return "needs_you";
  if (owner === "supervisor") return "working";
  return session ? foldedState(session) : "offline";
}

/** The more specific label for Working when every pending card on the task belongs to its supervisor. */
export function todoSupervisorLabel(todo: Todo, status: TodoStatus, lookup?: SessionLookup): string | undefined {
  if (status !== "working" || todo.wait != null || todo.view?.section === "needs_you" ||
      waitsForOwner(todo) || reviewState(todo) === "user_check" || heldDelivery(todo)?.unblock === "user") return undefined;
  let held = false;
  for (const a of todo.agents ?? []) {
    if (a.released_at || a.start_error) continue;
    const owner = cardOwner(a, lookup);
    if (owner === undefined) continue;
    if (owner !== "supervisor") return undefined;
    held = true;
  }
  return held ? t("lib-todos.supervisor_processing") : undefined;
}

/**
 * Todo status rules (the first that holds wins):
 * 0. Didn't start: a task agent opened from a conversation never started and the hub ended it (start_error, #1077)
 * 1. Done: the user marked it done (done_at != null)
 * 2. Needs you: an attached agent needs you (a question, an approval)
 * 2.1 Working: an attached agent has only cards held by its supervisor
 * 2.5 Interrupted: an attached agent's turn ended on a model API error (turn_error, #1516), unfinished, waiting for you to continue it.
 *     A subscription usage limit is not this (usage_limit, below).
 * 2.6 Usage limit: an attached agent is stopped on a subscription usage limit that has not reset yet
 * 3. Unread: an attached agent finished and you have not seen it
 * 4. Working: an attached agent is working or starting
 * 4.5 Waiting: an attached agent ended its turn but something brings it back (agentWaits, #3274)
 * 5. Follow-up: every attached agent is stopped (seen, not running, failed to start)
 * 6. Not started: no attached agent
 */
export function todoStatus(todo: Todo, lookup?: SessionLookup): TodoStatus {
  if (todo.start_error) return "failed";
  if (todo.done_at) return "done";
  const linkedID = parkInteractionID(todo);
  const ownerAsk = linkedParkOwnerAsk(todo);
  const viewKeepsPark = linkedID && todo.view && !ownerAsk && todo.view.section !== "needs_you" && todo.view.section !== "can_wait";
  const candidate = viewKeepsPark ? undefined : linkedID ? lookup?.interaction?.(linkedID) : undefined;
  const linked = candidate && linkedParkInteraction(todo, [candidate]);
  if (linked) return "needs_you";
  // With no pending-card list, use the manager's view; a supplied list, including an empty one after resolution, wins.
  if (linkedID && !lookup?.interaction && ownerAsk) return "needs_you";
  if (todo.view?.reason === "queued") return "queued";
  const active = (todo.agents ?? []).filter((a) => !a.released_at);
  if (active.length === 0) {
    if (todo.child_summary && todo.child_summary.working > 0) return "working";
    if (todo.view?.section === "working" && todo.view.reason !== "starting") return "working";
    if (todo.view?.steps && todo.view.steps.total > 0) {
      if (todo.view.section === "waiting" || todo.view.phase === "waiting") return "waiting";
    }
    return responsibleOf(todo) ? "follow_up" : "not_started";
  }

  let hasSupervisorWork = false;
  let hasInterrupted = false;
  let hasLimit = false;
  let hasUnread = false;
  let hasWorking = false;
  let hasWaiting = false;

  for (const a of active) {
    if (a.start_error) {
      // a failed start counts as stopped
      continue;
    }
    const s = lookup?.(a.machine_id, a.session_id);
    const owner = cardOwner(a, lookup);
    if (owner === "user") return "needs_you";
    if (owner === "supervisor") {
      hasSupervisorWork = true;
      continue;
    }
    // its child sessions' state folded in (#5120): one waiting on the user makes the task wait, one working works
    const st: AgentState = s ? foldedState(s) : "offline";
    if (st === "needs_you") {
      if (linkedID && !linked && s?.work?.interaction_id === linkedID) {
        // The exact linked card is gone; this is its stale session state, not a new owner question.
        continue;
      }
      return "needs_you";
    }
    if (usageLimitAgent(s)) hasLimit = true;
    else if (interruptedAgent(s) && (s?.turn_error_kind === "unrecoverable" || s?.turn_error_code === "compaction_sealed" ||
      unrecoverableError(s?.turn_error))) hasInterrupted = true;
    else if (active.length > 1 && st !== "working" && s && agentWaits(s)) hasWaiting = true;
    else if (interruptedAgent(s)) hasInterrupted = true;
    else if (st === "unread") hasUnread = true;
    else if (s && agentWaits(s)) hasWaiting = true;
    else if (st === "working" || s?.starting) hasWorking = true;
  }

  if (hasSupervisorWork) return "working";
  if (hasInterrupted && !hasWorking && !hasWaiting && todo.supervision?.state !== "parked") return "interrupted";
  if (hasLimit) return "usage_limit";
  if (hasUnread) return "unread";
  if (hasWorking) return "working";
  if (hasWaiting) return "waiting";
  return "follow_up";
}

/** Active status rolled up from open direct `part_of` children when a parent to-do has no direct agents yet. */
export function activeSubtaskStatus(parentId: string, todos: readonly Todo[], lookup?: SessionLookup): "working" | "waiting" | undefined {
  let rolled: "working" | "waiting" | undefined;
  for (const child of todos) {
    if (child.part_of !== parentId || child.id === parentId || child.done_at || isCancelled(child) || child.id.startsWith("todo_od_")) continue;
    const st = todoStatus(child, lookup);
    if (st === "working") return "working";
    if (st === "waiting") rolled = "waiting";
  }
  return rolled;
}

/** The agent ended its turn, yet something brings it back, so its task waits rather than stopped (#3274; the hub's
 *  agentWaits): only its background commands, subagents, Monitors or workflows run and will report back
 *  (background_working), or the hub waits out another agent, a deploy / CI / a time, or a moment's model failure
 *  for it and wakes it (work blocked on anything but the user). */
export function agentWaits(s: Session): boolean {
  const st = activityOf(s);
  if (st === "working") return Boolean(s.background_working);
  const w = s.work;
  return st !== "needs_you" && st !== "unread" && w?.phase === "blocked" && (w.on === "agent" || w.on === "external" || w.on === "transient");
}

/** What a waiting task waits for, in one line: the first waiting agent's own words for it (#3274). */
export function waitingLine(todo: Todo, lookup?: SessionLookup): string | undefined {
  for (const a of todo.agents ?? []) {
    if (a.released_at) continue;
    const s = lookup?.(a.machine_id, a.session_id);
    if (!s || !agentWaits(s)) continue;
    const line = (s.work?.phase === "blocked" ? s.work.line || s.work.wait : undefined)?.trim();
    if (line) return line;
  }
  return undefined;
}

/** The agent stopped on a model API error (the hub's turn_error): cut off, not finished (#1516).
 *  A deferred work-card decision settles that turn's failure for the owner. */
export function interruptedAgent(s?: Session): boolean {
  if (!s?.turn_error || s.work?.deferred || usageLimitAgent(s)) return false;
  const st = activityOf(s);
  return st === "unread" || st === "idle";
}

/** The hub's own word on a turn that had no output at all (#10187): `no_output` (the model service answered nothing) or
 *  `stopped` (Persona's Stop interrupted it with its conversation). Not a model API error: its turn_error is a sentence
 *  in the user's language, said as it is. */
const SILENT_TURN_KINDS: ReadonlySet<string> = new Set(["no_output", "stopped", "user_stopped"]);

/** Why the model service cut the agent off (#1516), in words, and whether "Continue" can help (a login or a bad request is
 *  not fixed by going on); undefined when it was not cut off. A turn with no output says the hub's sentence for it. */
export function interruption(s?: Session): { reason: string; canContinue: boolean; invalid?: boolean } | undefined {
  if (!interruptedAgent(s)) return undefined;
  if (s?.turn_error_kind === "unrecoverable" || s?.turn_error_code === "compaction_sealed" || unrecoverableError(s?.turn_error)) {
    return { reason: t("lib-api-errors.conversation_invalid"), canContinue: false, invalid: true };
  }
  if (SILENT_TURN_KINDS.has(s?.turn_error_kind ?? "")) return { reason: s!.turn_error!.trim(), canContinue: true };
  const info = parseAPIError(s?.turn_error);
  return { reason: info?.reason ?? t("lib-todos.model_request_failed"), canContinue: !info || retryable(info) };
}

/**
 * The todo list's order, the task board's (#4896): what needs the user (Needs you, Interrupted, Awaiting review) first;
 * then the open ones by due date, earliest (an overdue one) first, those without one after (#1683); then by todoRank —
 * Failed to start, Working, Not started, Finished, Stopped, Done, Cancelled — then newest first. A task that did not start has
 * done_at too, but it is the user's to retry or remove, so it does not sink with the done ones.
 */
export function sortTodos(todos: Todo[], lookup?: SessionLookup): Todo[] {
  return [...todos].sort((a, b) => {
    const rA = todoRank(a, todoStatus(a, lookup));
    const rB = todoRank(b, todoStatus(b, lookup));
    return compareRankedTodos(a, b, rA, rB);
  });
}

/** The Tasks page's ordering with ranks already computed for the rows. */
export function compareRankedTodos(a: Todo, b: Todo, rA: number, rB: number): number {
  if ((rA <= 2 || rB <= 2) && rA !== rB) return rA - rB;
  if (!a.done_at && !b.done_at) {
    const dA = todoDueBy(a);
    const dB = todoDueBy(b);
    if (dA !== undefined && dB !== undefined && dA !== dB) return dA - dB;
    if ((dA === undefined) !== (dB === undefined)) return dA === undefined ? 1 : -1;
  }
  if (rA !== rB) return rA - rB;

  const created = byTime(b.created_at, a.created_at);
  if (created) return created;
  return a.id.localeCompare(b.id);
}

/** The local midnight starting a todo's due_date ("YYYY-MM-DD"), in ms; undefined without a readable one. */
export function todoDueDay(todo: Todo): number | undefined {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(todo.due_date ?? "");
  if (!m) return undefined;
  return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).getTime();
}

/** The moment a todo is due by, in ms: its due_at, or the end of its due day; undefined without either. */
export function todoDueBy(todo: Todo): number | undefined {
  if (todo.due_at) {
    const at = Date.parse(todo.due_at);
    if (!Number.isNaN(at)) return at;
  }
  const day = todoDueDay(todo);
  if (day === undefined) return undefined;
  const end = new Date(day);
  end.setDate(end.getDate() + 1);
  return end.getTime() - 1000;
}

/** An open todo whose due moment has passed. */
export function isOverdue(todo: Todo, now = Date.now()): boolean {
  const by = todoDueBy(todo);
  return !todo.done_at && by !== undefined && by < now;
}

/** A todo's due date as the list and the detail show it ("Thu, Nov 12, 18:00", or the day alone; the year only when it
 * is not this one); undefined without one. */
export function todoDueText(todo: Todo, now = Date.now()): string | undefined {
  const at = todo.due_at ? Date.parse(todo.due_at) : NaN;
  const day = todoDueDay(todo);
  const when = !Number.isNaN(at) ? at : day;
  if (when === undefined) return undefined;
  const sameYear = new Date(when).getFullYear() === new Date(now).getFullYear();
  return formatDate(when, {
    weekday: "short",
    month: "short",
    day: "numeric",
    year: sameYear ? undefined : "numeric",
    ...(!Number.isNaN(at) ? { hour: "2-digit", minute: "2-digit" } : {}),
  });
}

/**
 * Finds the most pressing agent of a todo and its summary
 */
export function mostUrgentAgent(
  todo: Todo,
  lookup?: SessionLookup,
): { agent: TodoAgent; session?: Session; status: AgentState | "failed" } | null {
  const active = (todo.agents ?? []).filter((a) => !a.released_at);
  if (active.length === 0) return null;

  const score = (st: AgentState | "failed", s?: Session) => {
    if (st === "needs_you") return 4;
    if (interruptedAgent(s)) return 3.5; // after one waiting on the user, before one done
    if (usageLimitAgent(s)) return 3.4;
    switch (st) {
      case "unread":
        return 3;
      case "working":
        return 2;
      case "failed":
        return 1;
      default:
        return 0;
    }
  };

  let best: { agent: TodoAgent; session?: Session; status: AgentState | "failed" } | null = null;
  let bestScore = -1;

  for (const a of active) {
    const s = lookup?.(a.machine_id, a.session_id);
    const st: AgentState | "failed" = a.start_error ? "failed" : todoAgentState(a, s, lookup);
    const sc = score(st, s);
    if (sc > bestScore || !best) {
      bestScore = sc;
      best = { agent: a, session: s, status: st };
    }
  }

  return best;
}

/**
 * Pure function for the Agents sidebar's "By to-do" grouping:
 * - one segment per unfinished todo with attached agents; the header is the todo's title and status, clicking it opens the todo
 * - the agents on no todo go last in one "Unassigned" segment, folded by default (#1836); the ones opened by hand in a
 *   terminal too, their row's source mark saying so (#6591; a group of their own before, #2608)
 * - pin, mute and "Recent (not running)" follow the same rules as "By status"
 */
export function buildTodoAgentGroups(
  all: Session[],
  machines: Machine[],
  todos: Todo[],
  mutes: AgentMutes = { spaces: [], sessions: [] },
  compareSessions?: (a: Session, b: Session) => number,
): AgentGroup[] {
  const { live } = splitAgentSessions(all, machines);
  const lookup = makeSessionLookup(live);

  // The To-dos page's order without live Agent rank: activity updates a group's status, not its place (#11801).
  const openTodos = sortTodos(todos.filter((t) => !t.done_at));

  // map each todo to its live sessions
  const liveByKey = new Map<string, Session>();
  for (const s of live) {
    liveByKey.set(`${s.machine_id}/${s.session_id}`, s);
  }

  // Each agent sits under one todo: the session's own open todo first (pushed with the session, so newer than a
  // todo's agents list that still has it after a move, #4802; as Android's AgentList), else the first open todo
  // listing it (not released).
  const openIds = new Set(openTodos.map((t) => t.id));
  const homeOf = new Map<string, string>();
  for (const [key, s] of liveByKey) {
    const own = s.todo?.id;
    const home = own && openIds.has(own) ? own
      : openTodos.find((t) => (t.agents ?? []).some((a) => !a.released_at && `${a.machine_id}/${a.session_id}` === key))?.id;
    if (home) homeOf.set(key, home);
  }
  const assignedSessionKeys = new Set(homeOf.keys());
  const groups: AgentGroup[] = [];
  const byRank = compareSessions ?? todoSessionOrder(mutes);

  for (const todo of openTodos) {
    // in the todo's agents order, then the sessions on it by their own todo only
    const listed = (todo.agents ?? []).filter((a) => !a.released_at).map((a) => `${a.machine_id}/${a.session_id}`);
    const keys = [...new Set([...listed, ...liveByKey.keys()])].filter((key) => homeOf.get(key) === todo.id);
    const todoSessions = keys.map((key) => liveByKey.get(key)!);

    if (todoSessions.length > 0) {
      // The caller's presentation order; without one, status priority then newest activity.
      todoSessions.sort(byRank);

      const st = todoStatus(todo, lookup);
      groups.push({
        key: `todo:${todo.id}`,
        name: todo.title,
        sessions: todoSessions,
        todoId: todo.id,
        todoStatus: st,
      });
    }
  }

  // agents on no todo go last in one "Unassigned" segment, folded by default; opened by hand in a terminal or not (#6591)
  const unassigned = live.filter((s) => !assignedSessionKeys.has(`${s.machine_id}/${s.session_id}`));
  if (unassigned.length > 0) {
    unassigned.sort(byRank);
    groups.push({
      key: "todo:none",
      name: t("lib-todos.unassigned"),
      hint: t("lib-todos.unassigned_hint"),
      sessions: unassigned,
      // folded below todos, unless something in it needs you (unread alone stays folded: many lists always have some);
      // with no todo above it is the whole list, so open
      folded: groups.some((g) => g.todoId) && !unassigned.some((s) => stateOf(s) === "needs_you"),
    });
  }

  return groups;
}

// ── Decision log (#1618, docs/assistant/todos.md "Decision records") ───────────────

/** One call the user made on a todo: written by hand, or their answer to a question card of an agent on it. */
export interface TodoDecision {
  id: string;
  todo_id: string;
  question: string;
  choice: string;
  reason: string;
  source: "manual" | "card" | "outcome" | "agent" | "thread" | string;
  source_machine: string;
  source_session: string;
  /** The question card (interaction id) it was answered in; empty for one written by hand. */
  source_message: string;
  /** The earlier decision this one replaces. */
  supersedes_id: string;
  /** The newest decision that replaces this one; empty while it is in effect. */
  superseded_by: string;
  created_at: string;
  /** Completion time for an outcome written by Persona, which may be recorded later. */
  phase_completed_at?: string;
}

/** One explicit item sent to POST /api/v1/todos/decisions/batch (#15698). */
export interface TodoDecisionBatchItem {
  todo_id: string;
  option?: string;
  reply?: string;
  expected_ask_id?: string;
  expected_asked_at?: string;
}

/** Per-item result returned by POST /api/v1/todos/decisions/batch (#15698). */
export interface TodoDecisionBatchResult {
  todo_id: string;
  ok: boolean;
  status?: number;
  error?: string;
}

/** Batch decision submission response (#15698). */
export interface TodoDecisionBatchResponse {
  results: TodoDecisionBatchResult[];
  succeeded: number;
  failed: number;
}

/** One queued PR entry in GET /api/v1/todos/mergetrain (#16432, #16433). */
export interface MergeTrainQueueItem {
  todo_id: string;
  pr_number?: number;
  pr_url?: string;
  state: string;
  policy?: string;
  approved?: boolean;
  position: number;
  rebase_failures?: number;
  last_error?: string;
}

/** Per-to-do queue position badge in GET /api/v1/todos/mergetrain (#16432, #16433). */
export interface MergeTrainTodoBadge {
  repo_key: string;
  position: number;
  ahead_pr_url?: string;
  state: string;
}

/** Per-repository merge-train queue snapshot in GET /api/v1/todos/mergetrain (#16432, #16433). */
export interface MergeTrainRepoQueue {
  repo_key: string;
  head?: MergeTrainQueueItem;
  queue: MergeTrainQueueItem[];
  escalated?: MergeTrainQueueItem[];
}

/** Response returned by GET /api/v1/todos/mergetrain (#16432, #16433). */
export interface TodoMergeTrainResponse {
  repos: MergeTrainRepoQueue[];
  by_todo: Record<string, MergeTrainTodoBadge>;
}

/** Fetch read-only same-repo merge-train queue positions; only call when todos_v2 === true (#16433). */
export async function fetchTodoMergeTrain(signal?: AbortSignal): Promise<TodoMergeTrainResponse> {
  // W2-S5c: the task-workspace module twin is byte-equal to the legacy projection (locked by
  // modules_task_workspace_orchestration_test.go); strict pre-handler-only fallback for N-1 hubs.
  const res = await apiTaskTwin<TodoMergeTrainResponse>("/modules/task-workspace/mergetrain", "/todos/mergetrain", {
    headers: currentHeaders(),
    signal,
  });
  return {
    repos: Array.isArray(res?.repos) ? res.repos : [],
    by_todo: res?.by_todo && typeof res.by_todo === "object" ? res.by_todo : {},
  };
}

/** One read-only causal audit event returned by GET /api/v1/todos/{id}/trace (#16433). */
export interface TodoCausalTraceEvent {
  id: string;
  at: string;
  category: string;
  kind: string;
  summary: string;
  ref?: string;
  url?: string;
}

/** Response returned by GET /api/v1/todos/{id}/trace (#16433). */
export interface TodoCausalTraceResponse {
  todo_id: string;
  title: string;
  events: TodoCausalTraceEvent[];
  count: number;
}

// ── API helpers ──────────────────────────────────────────────

/** A new to-do; `due` makes it due at a moment or on a day (one made on the calendar, #2029). */
type TodoCreateResponse = { todo?: Todo; state?: string };

/** A 202 receipt is not a created to-do. An older manager may also accept the request while ignoring its new image
 * field; never call that a success or leave its image-less to-do behind (#11084). `domain` names the route the create
 * actually used, so the image-mismatch compensation DELETE goes to the same domain (Core `/tasks` twin or the
 * Personal module item), reusing the same manager/auth request options. */
export async function confirmTodoCreate(
  result: TodoCreateResponse,
  images: TodoCreateOptions["images"],
  request: Parameters<typeof api>[1],
  domain: "task" | "personal" = "task",
): Promise<Todo> {
  if (request?.isAuthContextCurrent && !request.isAuthContextCurrent()) throw new Error("The editor connection changed");
  if (result.state === "pending" || result.state === "unknown") throw new Error(t("lib-todos.create_unconfirmed"));
  const todo = result.todo;
  if (!todo || typeof todo.id !== "string" || !todo.id) throw new Error(t("lib-todos.create_unconfirmed"));
  if (images?.length) {
    const stored = todo.images ?? [];
    const matches = stored.length === images.length && images.every((wanted) => stored.some((image) => image.id === wanted.id && image.mime === wanted.mime));
    if (!matches) {
      try {
        // W2-S5c / PR-W1: the image-less row is rolled back through the created domain. Core uses the canonical
        // /tasks delete twin first with the strict pre-handler /todos fallback; the Personal module deletes its item
        // route directly. The request's manager/auth-context options are reused unchanged.
        const encoded = enc(todo.id);
        if (domain === "personal") {
          await api(`/modules/personal-todos/items/${encoded}`, { ...request, method: "DELETE" });
        } else {
          await apiTaskTwin(`/tasks/${encoded}`, `/todos/${encoded}`, { ...request, method: "DELETE" });
        }
      } catch {
        throw new Error(t("lib-todos.images_cleanup_failed"));
      }
      throw new Error(t("lib-todos.images_not_saved"));
    }
  }
  return todo;
}

/** Whether the strict domain backbone should create through Core `/tasks` (advertised contract or kernel). */
function taskCreateDomainEnabled(): boolean {
  return taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel);
}

/** Fold a Core `{task: TaskWritten}` create reply (or a legacy `{todo}` reply) into the wide Todo cache row. */
function createdTodoFromReply(raw: unknown): Todo | undefined {
  const normalized = normalizeTaskWriteReply(raw);
  if (normalized.todo) return normalized.todo as Todo;
  const legacy = raw as TodoCreateResponse | null;
  return legacy?.todo;
}

export async function createTodo(title: string, notes?: string, due?: { due_at?: string; due_date?: string }, options?: TodoCreateOptions): Promise<Todo> {
  const withImages = Boolean(options?.images?.length);
  const managerHeaders = options?.manager ? { [MANAGER_HEADER]: options.manager } : currentHeaders();
  const headers = withImages ? { ...managerHeaders, "X-Persona-Op-Id": options!.operationId! } : managerHeaders;
  const plan = options?.plan;
  // Domain dispatch (#34745): an explicit domain wins; otherwise a personal plan is personal, and the AI/Agent
  // association default is the Core task domain. Ungated/N-1 hubs use the legacy /todos transport below.
  const domain: "task" | "personal" = options?.domain ?? (plan?.item_type === "personal" ? "personal" : "task");
  const body = {
    title: title.trim(),
    notes: notes?.trim() || undefined,
    ...due,
    ...(plan?.item_type ? { item_type: plan.item_type } : {}),
    ...(plan?.direction_id ? { direction_id: plan.direction_id } : {}),
    ...(plan?.priority ? { priority: plan.priority } : {}),
    ...(withImages ? { images: options!.images } : {}),
  };

  if (domain === "personal") {
    const raw = await api<{ item?: unknown }>(`/modules/personal-todos/items`, { method: "POST", headers, json: body });
    const item = raw?.item as PersonalItemLike | undefined;
    const todo = item ? personalItemToTodo(item, options?.manager) : undefined;
    return confirmTodoCreate({ todo }, options?.images, { headers }, "personal");
  }

  // An explicit task domain (AI/Agent association creates such as LinkTodoDialog) always tries Core /tasks first;
  // the strict pre-handler twin falls back once to /todos on an N-1 hub. The ungated default keeps the legacy
  // transport until the hub advertises the contract.
  if (options?.domain === "task" || taskCreateDomainEnabled()) {
    // Canonical Core create first; a strict pre-handler absence replays the identical create once at /todos. A genuine
    // handler refusal is never replayed.
    const raw = await apiTaskTwin<unknown>("/tasks", "/todos", { method: "POST", headers, json: body });
    const todo = createdTodoFromReply(raw);
    return confirmTodoCreate({ todo }, options?.images, { headers }, "task");
  }

  // Legacy merged transport for pre-contract hubs.
  const r = await api<TodoCreateResponse>("/todos", { method: "POST", headers, json: body });
  return confirmTodoCreate(r, options?.images, { headers });
}

/** A todo change as PATCH takes it; due_at / due_date / remind_at null clears them (#1683). */
export interface TodoPatch {
  title?: string;
  notes?: string;
  done?: boolean;
  due_at?: string | null;
  due_date?: string | null;
  remind_at?: string | null;
  priority?: string;
  /** A knowledge-base project's slug; "" takes it out of its project. */
  project?: string;
  /** A responsible party that is not a Persona-started agent (#12712); null clears it. */
  responsible?: TodoResponsible | null;
  /** Parent goal ID ("" clears it) and prerequisite to-do IDs ([] clears them). */
  part_of?: string;
  after?: string[];
  /** Explicit 2-type classification under todos_v2 (#15758, #16100). */
  item_type?: "personal" | "task";
}

export function confirmedTodoWrite<T extends TodoWriteDelta & { todo?: Todo }>(reply: T, owner: string, manager?: string): T["todo"] {
  const applied = reply && owner === credentialOwner() && acceptTodoWrite(reply, manager);
  const summary = applied && reply.summary;
  return reply?.todo && summary
    ? { ...reply.todo, view: summary.view, primary_wait: summary.primary_wait, wait: summary.primary_wait }
    : reply?.todo;
}

export async function updateTodo(id: string, patch: TodoPatch, manager?: string): Promise<Todo> {
  return (await updateTodoReply(id, patch, manager)).todo;
}

/** The loaded row a scalar `/tasks` receipt is folded onto, so projection-only fields survive the optimistic update. */
function currentTodoForAck(id: string, manager?: string): Todo | undefined {
  return getState().todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));
}

/**
 * A Core `/tasks/{id}` write first with the strict pre-handler N-1 fallback to `/todos/{id}` (#34278, W2-S5a). `sub`
 * is the item sub-resource suffix (`""` for the item itself, `"/seen"` for the seen route). The task route relays by
 * the request manager selector only (unlike legacy `byTodo`), so the owner header is resolved explicitly from the
 * argument or the list-read stamp. The twin helper is a tiny module whose `api`/`manager-choice` dependencies are
 * already in this module's graph, so a static import keeps the write call synchronously dispatched (the double-click
 * guard asserts the single call within the same act tick).
 */
function taskWriteTwin<T>(
  id: string,
  manager: string | undefined,
  sub: "" | "/seen",
  method: string,
  init: { json?: unknown; signal?: AbortSignal } = {},
): Promise<T> {
  const encoded = enc(id);
  const ownerHeaders = taskOwnerHeaders(encoded, manager);
  return apiTaskTwin<T>(`/tasks/${encoded}${sub}`, `/todos/${encoded}${sub}`, {
    method,
    ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    ...init,
  });
}

/** updateTodo with what the task's Agent still runs when the owner's Done closed it (#25811, lib/still-running.ts). */
export async function updateTodoReply(id: string, patch: TodoPatch, manager?: string): Promise<{ todo: Todo; stillRunning?: TodoStillRunning | null }> {
  const owner = credentialOwner();
  const known = currentTodoForAck(id, manager);
  const domainSplit = splitTodoPatchByDomain(patch as unknown as Record<string, unknown>);

  // Personal-domain rows write through the Personal To-dos module item route. The module owns the day/reminder
  // schedule fields; its `{item}` reply is adapted back to the wide Todo cache shape.
  if (taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel) && isPersonalDomainRow(known)) {
    const headers = manager ? { [MANAGER_HEADER]: manager } : taskOwnerHeaders(enc(id), manager);
    const res = await api<{ item?: PersonalItemLike }>(`/modules/personal-todos/items/${enc(id)}`, {
      method: "PATCH",
      headers,
      json: patch,
    });
    const todo = res.item ? personalItemToTodo(res.item, manager ?? known?.manager) : known;
    // The module replies with the full item (no board count delta); callers fold the returned row and refresh.
    return { todo: todo as Todo };
  }

  // Core path: never forward personal-only schedule scalars (`due_date`, `remind_at`) into PATCH /tasks/{id}. Those
  // keys are split out; the legacy /todos twin below still accepts the full patch for N-1 hubs.
  const corePatch = taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel)
    ? domainSplit.core as TodoPatch
    : patch;
  const raw = await taskWriteTwin<unknown>(id, manager, "", "PATCH", { json: corePatch });
  // The requested done transition drives invalidation of done_by/done_reason/start_error/cancellation in the narrow
  // scalar receipt (W2-S5b review P2). Other patches carry no lifecycle transition.
  const r = normalizeTaskWriteReply(raw, known, corePatch.done === undefined ? undefined : { done: corePatch.done });
  // A successful PATCH always commits a row: the scalar receipt folds one and the legacy reply carries `todo`.
  const todo = confirmedTodoWrite(r, owner, manager);
  return { todo: todo as Todo, stillRunning: r?.still_running };
}

/** Clears `seen_at` and persists server-side `AutoSeenUndone` anti-rebound protection (#14658, #16100). */
export async function unseeTodo(id: string, manager?: string): Promise<Todo | undefined> {
  const owner = credentialOwner();
  const raw = await taskWriteTwin<unknown>(id, manager, "/seen", "DELETE");
  const r = normalizeTaskWriteReply(raw, currentTodoForAck(id, manager));
  return confirmedTodoWrite(r, owner, manager);
}

export async function deleteTodo(id: string, manager?: string): Promise<void> {
  const owner = credentialOwner();
  const reply = await taskWriteTwin<TodoWriteDelta & { ok: boolean }>(id, manager, "", "DELETE");
  if (owner !== credentialOwner()) return;
  if (reply) acceptTodoWrite(reply, manager);
  noteItemManager(`/todos/${encodeURIComponent(id)}`, undefined);
}

export async function linkAgentToTodo(todoId: string, mid: string, sid: string): Promise<void> {
  const id = enc(todoId);
  // Dynamic import keeps the route-negotiation helper (and its protocol-match tables) out of the first-screen graph:
  // this binding runs only from link/unlink dialogs and menus, never at startup.
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  await apiTaskTwin(`/tasks/${id}/agents/${enc(mid)}/${enc(sid)}`, `/todos/${id}/agents/${enc(mid)}/${enc(sid)}`, {
    method: "PUT", headers: taskOwnerHeaders(id),
  });
}

export async function unlinkAgentFromTodo(todoId: string, mid: string, sid: string): Promise<void> {
  const id = enc(todoId);
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  await apiTaskTwin(`/tasks/${id}/agents/${enc(mid)}/${enc(sid)}`, `/todos/${id}/agents/${enc(mid)}/${enc(sid)}`, {
    method: "DELETE", headers: taskOwnerHeaders(id),
  });
}

export async function linkSpaceToTodo(
  todoId: string,
  mid: string,
  space: string,
): Promise<{ ok: boolean; linked: number }> {
  const id = enc(todoId);
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  return await apiTaskTwin<{ ok: boolean; linked: number }>(`/tasks/${id}/spaces/${enc(mid)}/${enc(space)}`, `/todos/${id}/spaces/${enc(mid)}/${enc(space)}`, {
    method: "PUT",
    headers: taskOwnerHeaders(id),
  });
}

export async function unlinkSpaceFromTodo(todoId: string, mid: string, space: string): Promise<void> {
  const id = enc(todoId);
  const { apiTaskTwin, taskOwnerHeaders } = await import("./task-twin");
  await apiTaskTwin(`/tasks/${id}/spaces/${enc(mid)}/${enc(space)}`, `/todos/${id}/spaces/${enc(mid)}/${enc(space)}`, {
    method: "DELETE",
    headers: taskOwnerHeaders(id),
  });
}

/**
 * Which todo a project hangs on:
 * returns the unfinished Todo that holds the project (machineId, spaceName).
 */
export function findTodoForSpace(todos: Todo[], machineId: string, spaceName: string): Todo | undefined {
  if (!machineId || !spaceName) return undefined;
  for (const t of todos) {
    if (t.done_at) continue;
    if (t.spaces?.some((sp) => sp.machine_id === machineId && sp.space === spaceName)) {
      return t;
    }
  }
  return undefined;
}

/**
 * Navigate to a todo detail view and trigger drawer close callback if provided.
 */
export function openTodoFromTag(
  todoId: string,
  nav: (to: Route) => void,
  onNavigate?: () => void,
) {
  nav({ name: "todos", id: todoId });
  onNavigate?.();
}

/**
 * Check if an error from the spaces (or decisions, #1618) endpoints is a legacy hub 404 (route does not exist).
 * In Persona hub, jsonRouteErrors produces code === "not_found" and error === "Not Found"
 * for unregistered routes. Handlers themselves return specific messages like "todo not found"
 * or a localized "todo does not exist". Only a route-level 404 (code === "not_found" and error === "Not Found", or non-JSON 404)
 * marks the hub as legacy; other 404s are ordinary business failures (#881 review).
 */
export function isLegacySpacesRouteError(e: unknown): boolean {
  if (!(e instanceof ApiError) || e.status !== 404) return false;
  if (!e.isJson) return true;
  return e.body?.code === "not_found" && e.body?.error === "Not Found";
}

/**
 * Check whether todos data supports the spaces field (legacy hub compatibility).
 * An empty list is treated as unknown/unsupported (returns false).
 * Only returns true if at least one todo explicitly contains a spaces array.
 */
export function isSpacesSupported(todos: Todo[]): boolean {
  if (todos.length === 0) return false;
  return todos.some((t) => "spaces" in t && Array.isArray(t.spaces));
}

/** An agent going on ("Needs you" / "Working") that the main conversation's dock shows after its tasks (#1113, iOS DockAgent). */
export interface DockAgent {
  session: Session;
  state: "needs_you" | "working";
}

/**
 * What a conversation's dock shows after its tasks (docs/assistant/unified-entry.md "Manual Agents in the main-chat dock"): in the main
 * conversation, every agent going on that no task stands for — the ones opened by hand on the Agents page — waiting
 * for the user first, then the newest in its state; elsewhere nothing. Persona's own conversations are not agents. A
 * task's agents (a task not done, from any conversation) are its pill already; an agent the hub tags with a todo shows
 * only when that todo was made by hand, so a task the todo list has not caught up with stays out too. A child session
 * folded under one of them is no entry of its own: its parent's entry carries its state (#5120).
 */
export function dockAgents(sessions: Session[], todos: Todo[], conversation: string, main: string | undefined): DockAgent[] {
  if (!main || conversation !== main) return [];
  sessions = foldRows(sessions);
  const taskAgents = new Set<string>();
  const manual = new Set<string>();
  for (const t of todos) {
    if (!t.origin) manual.add(t.id);
    else if (!t.done_at) for (const a of t.agents ?? []) if (!a.released_at) taskAgents.add(`${a.machine_id}/${a.session_id}`);
  }
  const out: DockAgent[] = [];
  for (const s of sessions) {
    if (s.assistant) continue;
    const state = activityOf(s);
    if (state !== "needs_you" && state !== "working") continue;
    if (taskAgents.has(`${s.machine_id}/${s.session_id}`)) continue;
    if (s.todo && !manual.has(s.todo.id)) continue;
    out.push({ session: s, state });
  }
  return out.sort(
    (a, b) =>
      (a.state === "needs_you" ? 0 : 1) - (b.state === "needs_you" ? 0 : 1) ||
      byTime(b.session.state_since, a.session.state_since) ||
      `${a.session.machine_id}/${a.session.session_id}`.localeCompare(`${b.session.machine_id}/${b.session.session_id}`),
  );
}

/** What a task's lead agent says or does now (iOS TaskNow). */
export type TaskNow = { kind: "words"; text: string } | { kind: "step"; text: string; since?: string };

/**
 * A working agent's step (its latest tool call, which the hub only sends when it is newer than its words) comes
 * before its words; once it stopped, its words do (a turn cut short on a tool call), and the step only stands in for
 * words it never said. Null when it has said and done nothing yet (docs/assistant/unified-entry.md "Task cards", #1583).
 */
export function taskNow(lead: Session | undefined, working: boolean): TaskNow | null {
  const words = lead?.last_text?.trim() ?? "";
  const step = lead?.activity?.trim() ?? "";
  if (step && (working || !words)) return { kind: "step", text: step, since: working ? lead?.activity_at : undefined };
  if (words) return { kind: "words", text: words };
  return null;
}

/** What each of an agent's running subagents is for: shown under its own progress, never instead of it. */
export function runningSubagents(s: Session | undefined): string[] {
  return (s?.subagents ?? []).filter((a) => a.running).map((a) => a.description?.trim() || a.type || t("lib-todos.subtask"));
}
