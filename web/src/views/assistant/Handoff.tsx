import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
// The card an Agent the conversation handed work to is drawn as (#5096): cindy's SessionHandoffCard in Persona's tokens.
// One card per Agent a dispatch started or a task took over, in the chat where it happened; a click opens that Agent's
// own page (lib/handoff.ts), never a panel. Before its Agent is up the card stands for the task: starting, or why it
// did not start, in plain words (lib/start-failure.ts; the task's Needs you row has Retry and Remove). It is the task's
// only card in the chat (#8237): a turn the model service cut off shows on it too, in place, with why.
import { createContext, lazy, Suspense, useEffect } from "react";
import { openAgent, openTask } from "../../lib/handoff";
import { collaborationAgentName, isMarked, markId, providerAgent, sessionAgent } from "../../lib/agent-kind";
import { roleMention } from "../../lib/collaboration-role-reads";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import { field, hasDeferredPlanTasks, itemPlan, sentByPersona, startFailure, type DisplayLine, type FeedItem, type TaskPlan } from "../../lib/feed";
import { startFailureCardLine } from "../../lib/start-failure";
import { interruption, isSupersededFailedStart, todoStatus, todoStatusLabel, TODO_STATUS_INFO, type Todo, type TodoStatus } from "../../lib/todos";
import { stateOf, when } from "../../lib/format";
import { stateName, waitName } from "../../lib/state-labels";
import { ensureTodo, taskSessionLookup, useStore, type State } from "../../lib/store";
import { PHONE, useMedia } from "../../lib/viewport";
import type { BackgroundFoldCategory } from "../../lib/main-chat-fold";
import { completedInternalCardReview } from "../../lib/internal-card-review";
import { inboxForwardFallback } from "../../lib/message-source";
import type { ChatLine } from "../../lib/turns";
import type { Session } from "../../lib/types";
import { cx, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { ROLE_ACTIVITY_CHIP, ROLE_ACTIVITY_ROW, ROLE_ACTIVITY_SURFACE, RoleActivityContent } from "../chat/CollaborationHeader";
import { t } from "../../i18n";

// The hand-off list and its summary copy load with the first task in the transcript.
const LazyHandoffFeedRunImpl = lazy(() => import("./HandoffGroup").then((m) => ({ default: m.HandoffFeedRun })));
const LazyInboxForwardGroup = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardGroup })));
const LazyInboxForwardLine = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardLine })));
// The action and its strings load only for a task that has a report.
const LazyTaskResultStatus = lazy(() => import("./TaskResultStatus").then((m) => ({ default: m.TaskResultStatus })));

/** How the Agent came to the task (a `task` feed item's `wake`): started for it (New), running already when the task
 *  took it over (Already active), or closed and resumed by the hand-off's message (Resumed). A plan can start a new Agent (Started)
 *  or carry on an existing task (Continuation). */
export type HandoffWake = "created" | "started" | "active" | "resumed" | "continuation";

/** Why a task's Agent did not start, from the hub's words on the to-do, its plan or the Agent's row. */
export function whyNotStarted(todo: Todo, plans: Record<string, TaskPlan>): string | undefined {
  return startFailure(todo, plans) ?? todo.agents?.find((a) => a.start_error)?.start_error;
}

/** What one card stands for; flat, so a list of them built by a store selector compares field by field. */
export interface Handoff {
  /** Unique among the cards of one feed line. */
  key: string;
  /** The task's title: the card's until its Agent's session has one. */
  title: string;
  wake: HandoffWake;
  /** The Agent's computer and session; none while the task has no Agent yet. */
  mid?: string;
  sid?: string;
  /** What the to-do calls its Agent, before the session list has it. */
  agentTitle?: string;
  preset?: string;
  presetDisplayName?: string;
  manager?: string;
  agentKind?: string;
  launcher?: string;
  /** The to-do the task is, once there is one. */
  todo?: string;
  /** Why the task did not start (no Agent), as the hub said it; the card says it in plain words. */
  failure?: string;
  placementWait?: string;
  quotaNote?: string;
  /** Waiting on unmet `after` prerequisite tasks before an Agent can start. */
  waitingPrerequisites?: boolean;
  /** Formatted second-line hint naming the unmet prerequisite tasks. */
  waitingPrerequisiteLine?: string;
  /** Full joined prerequisite titles for the row tooltip. */
  waitingPrerequisiteTitles?: string;
  /** Launch claimed or prerequisites just cleared; show starting even while the to-do view still reads "queued". */
  startingFromQueue?: boolean;
  /** The task has no Agent and never will: closed before one started, or deleted since (no `todo`; only once its own
   *  read answered 404, lib/todo-lookup.ts). */
  ended?: boolean;
  /** The caught-up list has no row for the task and its own read has not settled it yet: neither starting nor gone. */
  checking?: boolean;
  /** A plan/feed named this missing to-do; the card asks for an immediate list read while it is absent. */
  missingTodoId?: string;
  todoWriteSeq?: number;
  /** Covered by an existing or replacement to-do (superseded failed start or plan overlap), or skipped in a plan. */
  covered?: boolean;
  /** Plan task was skipped without a covering to-do target. */
  skipped?: boolean;
  /** Plan task was skipped/covered before dispatch rather than started. */
  planSkipped?: boolean;
  /** Covering to-do id to open when clicked. */
  coveredTodoId?: string;
  /** Covering to-do title, when known. */
  coveredTodoTitle?: string;
  taskStatus?: TodoStatus;
}

/** cindy's short id: the first 8 and last 4 characters ("83639512…7ed0"). Only in the card's tooltip: the Assistant's
 *  chat keeps ids out of sight (super rule 4). */
export function shortSessionId(id: string): string {
  return id.length <= 13 ? id : `${id.slice(0, 8)}…${id.slice(-4)}`;
}

/** The Agent's session as the store has it now, including open-task rows paged outside sessionSummaries. */
export function sessionIn(s: State, mid: string, sid: string): Session | undefined {
  return taskSessionLookup(s)(mid, sid);
}

/** "last active 3 minutes ago", from the Agent's latest step or update; undefined without either. `compact`: a phone's
 *  narrow card, where the time alone follows the history mark ("3 min. ago"). */
export function lastActive(session: Pick<Session, "activity_at" | "updated_at"> | undefined, now = Date.now(), compact = false): string | undefined {
  const at = session?.activity_at || session?.updated_at;
  const ts = at ? Date.parse(at) : NaN;
  if (!Number.isFinite(ts)) return undefined;
  if (compact) return when(at, now) || undefined;
  if (now - ts < 45_000) return t("assistant-tasks.handoff_active_now");
  const words = when(at, now);
  return words ? t("assistant-tasks.handoff_last_active", { when: words }) : undefined;
}

/** `row`: one row of a hand-off group's card (HandoffGroup.tsx), no card of its own, its open arrow on hover. */
export function HandoffCard({ handoff, row, carriedOver }: { handoff: Handoff; row?: boolean; carriedOver?: boolean }) {
  const { mid, sid, todo, failure, wake } = handoff;
  const agent = mid && sid ? { mid, sid } : undefined;
  const session = useStore((s) => (agent ? sessionIn(s, agent.mid, agent.sid) : undefined));
  const todoItem = useStore((s) => (todo ? s.todos.find((x) => x.id === todo) : undefined));
  const missingTodoId = todoItem || handoff.ended ? undefined : handoff.missingTodoId;
  const todoWriteSeq = handoff.todoWriteSeq;
  useEffect(() => {
    if (missingTodoId) void ensureTodo(missingTodoId, todoWriteSeq);
  }, [missingTodoId, todoWriteSeq]);
  const shown = useShownManager();
  const manager = handoff.manager ?? todoItem?.manager ?? session?.manager ?? shown;
  const rolesEnabled = useStore((s) => s.assistant?.collaboration_roles === true && sameManager(s.assistant.manager, manager));
  const rpgIcons = useRpgRoleIcons();
  const covered = !agent && Boolean(handoff.covered || (todoItem && isSupersededFailedStart(todoItem)));
  const coveredTargetId = covered ? (handoff.coveredTodoId || todoItem?.view?.line?.args?.todo_id?.trim() || undefined) : undefined;
  const coveredFallbackTitle = useStore((s) =>
    covered && coveredTargetId && !handoff.coveredTodoTitle && !todoItem?.view?.line?.args?.todo_title
      ? s.todos.find((x) => x.id === coveredTargetId)?.title
      : undefined,
  );
  const coveredTargetTitle = covered
    ? (handoff.coveredTodoTitle || todoItem?.view?.line?.args?.todo_title?.trim() || coveredFallbackTitle?.trim() || undefined)
    : undefined;
  const result = todoItem?.result_report;
  const closed = Boolean(todoItem?.done_at);
  const linkedAgent = agent ? todoItem?.agents?.find((a) => a.machine_id === agent.mid && a.session_id === agent.sid) : undefined;
  useNow(60_000, Boolean(agent)); // "last active" moves on by the minute
  // the task's own words lead (P6 N1, the owner 2026-12-06): the Agent's session title, often a branch-like code
  // name, is in the row's tooltip and on the Agent's page
  const agentTitle = session?.title?.trim() || handoff.agentTitle?.trim() || "";
  const title = handoff.title?.trim() || agentTitle || t("assistant-tasks.task_fallback");
  const launcherKind = handoff.launcher && markId(handoff.launcher);
  const knownKind = handoff.agentKind && handoff.agentKind !== "unknown" ? handoff.agentKind
    : launcherKind && (isMarked(launcherKind) || launcherKind === "omp") ? launcherKind : undefined;
  const runningAgent = session && sessionAgent(session);
  const hasRunningAgent = runningAgent && (runningAgent.agent || runningAgent.label || !knownKind);
  const recordedEngine = hasRunningAgent ? runningAgent.agent : knownKind && providerAgent(knownKind, handoff.launcher);
  const role = useCollaborationRole(rolesEnabled && Boolean(handoff.preset), {
    handle: handoff.preset, presetDisplayName: handoff.presetDisplayName, engine: recordedEngine,
  }, manager);
  const engine = rolesEnabled ? role.engine : recordedEngine;
  const executionAgent = hasRunningAgent || engine ? collaborationAgentName(engine ?? "", runningAgent?.label) : undefined;
  const binding = carriedOver || covered ? "" : [rolesEnabled && role.name && roleMention(role.name), executionAgent].filter(Boolean).join(" · ");
  const interactive = Boolean(agent || (covered ? (coveredTargetId || todo) : todo));
  // the chip says only where the Agent came from (P6 N2, the owner 2026-12-06): it was running already, or it carries
  // on a task. New, Started and Resumed said what the state column says, so they are gone. Only while the task is open,
  // and "running already" only beside its Agent: on a closed or deleted task it read as the task's state.
  const fromBefore = (wake === "active" && agent) || wake === "continuation";
  const badge = !carriedOver && !covered && !closed && !handoff.ended && fromBefore ? t(`assistant-tasks.handoff_wake_${wake}`) : undefined;
  const open = () => {
    if (agent) openAgent(agent.mid, agent.sid);
    else if (covered && coveredTargetId) openTask(coveredTargetId);
    else if (todo) openTask(todo);
  };
  const state = session ? stateOf(session) : undefined;
  const reason = todoItem?.view?.reason;
  const queued = reason === "queued";
  const placement = handoff.placementWait;
  // a turn the model service cut off, while the task is open: the card says so with why (the row in Needs you continues it)
  const cut = !closed ? interruption(session) : undefined;
  const phone = useMedia(PHONE);
  const fallbackAt = (session || closed || linkedAgent?.released_at)
    ? [todoItem?.done_at, linkedAgent?.released_at, todoItem?.updated_at, linkedAgent?.linked_at]
      .find((ts): ts is string => Boolean(ts && Number.isFinite(Date.parse(ts))))
    : undefined;
  const active = lastActive(session, Date.now(), phone) ?? (fallbackAt ? lastActive({ updated_at: fallbackAt }, Date.now(), phone) : undefined);
  // A progress row (P6 Q3, the owner 2026-12-06): the state's mark, the title, a second line saying when it last moved
  // or what holds it, the state word in a right-hand column and a fixed end slot (task-cards.md §3.2, D1)
  const doneMark = <StatusMark state="done" size="sm" label={false} />;
  const quietMark = <StatusMark state="idle" size="sm" label={false} />;
  const errorMark = <StatusMark state="error" size="sm" label={false} />;
  let mark = quietMark;
  let word: string | undefined;
  let wordState: string | undefined;
  let wordTone = "text-ink-2";
  let sub: React.ReactNode = null;
  let finished = false;
  if (carriedOver) {
    word = todoItem && handoff.taskStatus ? todoStatusLabel(todoItem, handoff.taskStatus) : handoff.ended ? t("assistant-tasks.handoff_gone") : undefined;
    wordState = handoff.taskStatus;
  } else if (agent) {
    const time = active ?? t("assistant-tasks.handoff_not_active");
    if (cut) {
      mark = errorMark;
      word = TODO_STATUS_INFO.interrupted.label;
      wordTone = "font-medium text-red";
      sub = <span data-handoff-interrupted className="min-w-0 truncate text-red">{cut.reason}</span>;
    } else if (closed && todoItem) {
      // a closed task says how it closed (Accepted, Cancelled…), as its row in the task list does, whatever its Agent does now
      mark = doneMark;
      word = todoStatusLabel(todoItem, "done");
      wordState = "done";
      finished = true;
      sub = <span className="min-w-0 truncate">{time}</span>;
    } else if (state) {
      mark = <StatusMark state={state} size="sm" label={false} />;
      word = stateName(state);
      wordState = state;
      if (state === "needs_you") wordTone = "font-medium text-status-needs-ink";
      sub = <span className="min-w-0 truncate">{time}</span>;
    } else {
      // linked, its session not in yet: the state column says what the "Started" chip used to (D1, "Starting")
      word = t("assistant-tasks.starting_agent");
      wordState = "starting";
      sub = active ? <span className="min-w-0 truncate">{active}</span> : null;
    }
  } else if (covered) {
    sub = (
      <span data-handoff-state="covered" className="min-w-0 truncate">
        {handoff.skipped && !coveredTargetId && !coveredTargetTitle
          ? t("assistant-tasks.handoff_skipped")
          : coveredTargetTitle
            ? t("assistant-tasks.handoff_covered_by", { title: coveredTargetTitle })
            : t("assistant-tasks.handoff_covered")}
      </span>
    );
    mark = doneMark;
  } else if (failure) {
    mark = errorMark;
    word = stateName("failed");
    wordTone = "font-medium text-red";
    sub = <span data-handoff-failure className="min-w-0 break-words text-red">{startFailureCardLine(failure, interactive)}</span>;
  } else if (handoff.ended) {
    sub = <span className="min-w-0 truncate text-ink-3">{todo ? t("assistant-tasks.handoff_closed") : t("assistant-tasks.handoff_gone")}</span>;
  } else if (handoff.checking) {
    // its own read is on the way: no claim yet
  } else if (handoff.waitingPrerequisites) {
    word = waitName("prerequisite");
    wordState = "waiting_prerequisites";
    sub = handoff.waitingPrerequisiteLine ? (
      <span data-handoff-prerequisites title={handoff.waitingPrerequisiteTitles} className="min-w-0 truncate">
        {handoff.waitingPrerequisiteLine}
      </span>
    ) : null;
  } else if (handoff.startingFromQueue && !placement) {
    word = t("assistant-tasks.starting_agent");
    wordState = "starting";
  } else if (queued || placement) {
    word = queued ? stateName("queued") : undefined;
    wordState = queued ? "queued" : undefined;
    sub = placement ? <span className="min-w-0 break-words">{placement}</span> : null;
  } else {
    word = reason === "rest" ? stateName("not_started") : t("assistant-tasks.starting_agent");
    wordState = reason === "rest" ? "not_started" : "starting";
  }
  const body = (
    <RoleActivityContent title={title} mark={<>{rpgIcons && !covered && <rpgIcons.RpgRoleIcon role={rpgIcons.sessionRpgRole(session)} size={22} />}<span data-handoff-mark className="flex size-5 shrink-0 items-center justify-center">{mark}</span></>}
      badge={badge && <span data-handoff-wake={wake} className="shrink-0 rounded-chip bg-field px-1.5 py-px text-submeta font-medium whitespace-nowrap text-ink-2">{badge}</span>}
      chip={binding && <span data-handoff-binding data-role-activity-binding={rolesEnabled || undefined} title={binding} className={ROLE_ACTIVITY_CHIP}>{binding}</span>}
      meta={(carriedOver || !result) && sub}
      extra={handoff.quotaNote && <span className="break-words text-label text-ink-2">{handoff.quotaNote}</span>}
      status={word && <span data-handoff-state={wordState} className={cx("max-w-[40%] shrink-0 truncate text-label", wordTone)}>{word}</span>}
      trailing={interactive && (
        <span data-handoff-slot className="flex size-5 shrink-0 items-center justify-center">
          <Icon name={finished ? "check" : "chevronRight"} size={14} stroke={2.2} className={finished ? "text-green" : "text-ink-3 transition-colors group-hover:text-ink"} />
        </span>
      )} />
  );
  // one row: in a group's card a hairline between rows (HandoffGroup.tsx); alone, the same row in a card of its own
  const look = cx(
    ROLE_ACTIVITY_ROW,
    !row && ROLE_ACTIVITY_SURFACE,
  );
  const data = {
    "data-handoff-card": agent ? `${agent.mid}/${agent.sid}` : todo ? `todo:${todo}` : handoff.key,
    "data-role-activity-card": rolesEnabled || undefined,
  };
  if (!interactive) return <div {...data} className={look}>{body}</div>;
  const card = (
    // opens the linked Agent session or task from its chat hand-off card
    <button
      type="button"
      {...data}
      title={agent ? `${agentTitle || title} · ${shortSessionId(agent.sid)}` : title}
      onClick={open}
      className={cx(look, result && "shadow-none", row ? "group focus-visible:outline-none focus-visible:bg-hover" : "group focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink focus-visible:ring-offset-2 focus-visible:ring-offset-canvas")}
    >
      {body}
    </button>
  );
  if (!result || !todoItem) return card;
  return (
    <div data-task-result-surface="card" className={row ? "min-w-0" : "min-w-0 rounded-card bg-surface shadow-card"}>
      {card}
      <div className="px-3.5 pb-2.5 pl-11">
        <Suspense fallback={result.reason && <span className="text-label text-ink-2">{result.reason}</span>}>
          <LazyTaskResultStatus todo={todoItem} />
        </Suspense>
      </div>
    </div>
  );
}

/** How many hand-offs share one card under a head that counts them (#17766; two since P6 N3, the owner 2026-12-06):
 *  one is a row in a card of its own. */
export const HANDOFF_COLLAPSE_MIN = 2;

/** Scoped expand/collapse memory for hand-off groups inside a conversation so a live batch growing from a single feed
 *  item into a consecutive run keeps the user's toggle without leaking across conversations or tests. */
export const HandoffGroupStateContext = createContext<Map<string, boolean> | null>(null);

/** The to-do plan task i ran on: its todo_id, or, once a later plan continued that to-do and cleared it (#11854), the
 *  one it continued or reused, else the one only this task can have made (the to-do keeps the plan it came from). A
 *  task that failed to start keeps none: its card says why. */
export function planTaskTodo(plan: TaskPlan, i: number, todos: readonly Todo[]): string | undefined {
  const task = plan.tasks[i];
  if (!task) return undefined;
  if (task.todo_id) return task.todo_id;
  if (task.error || plan.state !== "started") return undefined;
  if (task.continues || task.reuse_todo) return task.continues || task.reuse_todo;
  const bare = plan.tasks.filter((x) => !x.todo_id && !x.error && !x.continues && !x.reuse_todo);
  const held = new Set(plan.tasks.map((x) => x.todo_id || x.continues || x.reuse_todo).filter(Boolean));
  const made = todos.filter((x) => x.plan_id === plan.id && !held.has(x.id));
  return bare.length === 1 && made.length === 1 ? made[0]!.id : undefined;
}

export type BackgroundFoldLine = Extract<ChatLine, { kind: "supervision" }> & { foldCategory: BackgroundFoldCategory };

/** One server-folded background activity placeholder (`KindFold(scope="background")`). */
export type ServerBackgroundFoldLine = Extract<ChatLine, { kind: "background_fold" }>;

/** One completed routed internal card-review exchange, aggregated with its consecutive peers. */
export type InternalReviewLine = Extract<ChatLine, { kind: "segment" }>;

/** A member of an inline fold group: client background round, server background fold, or completed card review. */
export type FoldGroupLine = BackgroundFoldLine | InternalReviewLine | ServerBackgroundFoldLine;

/** An automatic context-rollover divider (`AutoFreshSegmentNotice`). */
export type AutoSectionDisplayLine = Extract<DisplayLine, { kind: "auto_section" }>;

/** One chronological member inside a unified heterogeneous background fold group. */
export type BackgroundFoldEntry =
  | { kind: "chat"; id: string; line: BackgroundFoldLine | InternalReviewLine }
  | { kind: "server_fold"; id: string; line: ServerBackgroundFoldLine }
  | { kind: "feed"; id: string; item: FeedItem }
  | AutoSectionDisplayLine;

/** Explicit aggregation eligibility supplied by the chat host (it knows the timeline mode and fold switches). */
export interface GroupAssistantOptions {
  /** Allow consecutive completed internal card-review segments to join the background fold group. False in Leader
   *  Full log or when inline background folding is off; the single per-card review bar still renders either way. */
  internalReviews?: boolean;
  /** Coalesce automated background feed notices (`isInboxAutoForward` and non-owner-answer `sentByPersona` routed
   *  receipts), settled dispatched task/plan strips following background rounds, and automatic context-rollover
   *  dividers (`sectionKind === "auto"`) into inline background fold groups. True only when inline background folding
   *  is active; false in Leader legacy / Full log or when folding is off. */
  coalesceBackground?: boolean;
  /** Live plans map for checking whether a `plan` feed item is already settled (no open Start card / deferred task). */
  plans?: Readonly<Record<string, TaskPlan>>;
  /** Live to-do rows used to verify a dispatched task/plan's real-time terminal settlement. Without them a dispatched
   *  strip cannot be proven settled and stays fail-visible (#36137). */
  todos?: readonly Todo[];
  /** Ids anchoring a failed outbox bubble before them (`outbox.placeFailed` `before` keys). A fold run must not extend
   *  across such an anchor, or the bubble is rendered before an earlier member and time order breaks. Applied to every
   *  fold kind, not just reviews. */
  failedAnchorIds?: ReadonlySet<string>;
  /** Review segment ids that are fail-visible or unconfirmed after the projection cleared their marker (emptyResponse /
   *  cut) or sit next to an error line. They stay standalone with their retry/error affordances. */
  blockedReviewIds?: ReadonlySet<string>;
}

/** Unified heterogeneous fold-group member list across server folds, client background rounds, and internal reviews. */
export type FoldGroupLines = readonly FoldGroupLine[];

export type GroupedDisplayLine =
  | DisplayLine
  | { kind: "handoff_run"; id: string; items: FeedItem[] }
  | { kind: "inbox_forward_run"; id: string; items: FeedItem[] }
  | { kind: "background_group"; id: string; lines: FoldGroupLines; entries?: readonly BackgroundFoldEntry[] };

const isBackgroundFoldRound = (d: DisplayLine): d is Extract<DisplayLine, { kind: "chat" }> & { line: BackgroundFoldLine } =>
  d.kind === "chat" && d.line.kind === "supervision" && d.line.foldCategory !== undefined;

const isServerBackgroundFold = (d: DisplayLine): d is Extract<DisplayLine, { kind: "chat" }> & { line: ServerBackgroundFoldLine } =>
  d.kind === "chat" && d.line.kind === "background_fold";

const isInternalReviewDisplay = (d: DisplayLine, opts: GroupAssistantOptions): d is Extract<DisplayLine, { kind: "chat" }> & { line: InternalReviewLine } =>
  opts.internalReviews === true
  && d.kind === "chat"
  && d.line.kind === "segment"
  && !d.line.seg.user?.promotedRelay
  && !opts.blockedReviewIds?.has(d.line.id)
  && completedInternalCardReview(d.line) !== null;

const isHandoffFeedKind = (item: FeedItem) => item.kind === "plan" || item.kind === "task";

export const isMainHandover = (item: FeedItem) => item.kind === "task" && item.body?.reason === "handover";

/** Whether a feed item is an inbox auto-forward audit notice (`recordTodoForwardAudit`, `todo_forward_status`). */
export function isInboxAutoForward(item: FeedItem): boolean {
  if (!sentByPersona(item)) return false;
  if (field(item, "todo_forward_status")) return true;
  const text = field(item, "text") ?? "";
  return text.startsWith("Inbox auto-forward (");
}

/** Whether a feed item is an automated background routing/auto-forward receipt eligible to coalesce into an inline
 *  background fold group. Strictly excludes user-authored routed messages, owner answer relays (`relay === "answer"`),
 *  and non-routed cards (plans, tasks, decisions, notices, errors). */
export function isAutomatedBackgroundFeed(item: FeedItem): boolean {
  return sentByPersona(item) && item.body?.relay !== "answer";
}

/** Whether a dispatched to-do is definitively terminal and safe to fold. Reuses the same `todoStatus` derivation the
 *  hand-off card draws from; it reports `"done"` only for a closed row without a start error, so running, queued,
 *  interrupted, needs-you, failed-start and unknown rows all fail closed (#36137). */
export function isSettledDispatchedTodo(todo: Todo | undefined): boolean {
  return todo ? todoStatus(todo) === "done" : false;
}

/** One plan task is settled only when its work is terminal. A server auto-cover persists both `skipped: true` and
 *  `covered_by` (#plan_overlap), so the covering to-do is authoritative and must be checked first; a bare `skipped`
 *  with no covering id is a pure manual skip and is terminal on its own. An unresolved id or an open covering to-do
 *  fails closed (#36137). */
function isSettledPlanTask(plan: TaskPlan, index: number, todos: readonly Todo[]): boolean {
  const task = plan.tasks[index];
  if (!task) return false;
  if (task.covered_by?.todo_id) return isSettledDispatchedTodo(todos.find((todo) => todo.id === task.covered_by!.todo_id));
  if (task.skipped === true) return true;
  const todoId = planTaskTodo(plan, index, todos);
  return isSettledDispatchedTodo(todoId ? todos.find((todo) => todo.id === todoId) : undefined);
}

/** Whether a feed item is a settled dispatched-task strip safe to coalesce into a background fold group. Strictly
 *  fail-closed (#36137): a non-handover task folds only when its live to-do is terminally settled; a started plan
 *  folds only when every associated task's work is terminally settled (skipped or closed), with no
 *  permission-deferred wait. A dismissed plan is itself a terminal plan-level disposition. Anything still running,
 *  failed, interrupted, queued, waiting on the owner, or unresolvable stays visible. */
export function isSettledDispatchedFeed(
  item: FeedItem,
  plans?: Readonly<Record<string, TaskPlan>>,
  todos?: readonly Todo[],
): boolean {
  if (item.kind === "task") {
    if (isMainHandover(item) || !item.ref) return false;
    return isSettledDispatchedTodo(todos?.find((todo) => todo.id === item.ref));
  }
  if (item.kind === "plan") {
    const plan = (item.ref ? plans?.[item.ref] : undefined) ?? itemPlan(item);
    if (!plan) return false;
    if (plan.state === "dismissed") return true;
    if (plan.state !== "started" || hasDeferredPlanTasks(plan)) return false;
    // No live to-do snapshot means settlement cannot be proven: keep the plan visible rather than hiding active work.
    if (!todos) return false;
    return plan.tasks.every((_, index) => isSettledPlanTask(plan, index, todos));
  }
  return false;
}

const isAutomatedFeedDisplay = (d: DisplayLine): d is Extract<DisplayLine, { kind: "feed" }> =>
  d.kind === "feed" && isAutomatedBackgroundFeed(d.item);

const isSettledDispatchedDisplay = (
  d: DisplayLine,
  plans?: Readonly<Record<string, TaskPlan>>,
  todos?: readonly Todo[],
): d is Extract<DisplayLine, { kind: "feed" }> =>
  d.kind === "feed" && isSettledDispatchedFeed(d.item, plans, todos);

const isAutoRolloverDisplay = (d: DisplayLine): d is AutoSectionDisplayLine =>
  d.kind === "auto_section" && d.sectionKind === "auto";

/** A promoted source already describes that fallback. Keep receipts without a matching task and Inbox event. */
function withoutDuplicateInboxForwards(lines: readonly DisplayLine[]): readonly DisplayLine[] {
  const represented = new Set<string>();
  for (const row of lines) {
    const user = row.kind === "chat" && row.line.kind === "segment" ? row.line.seg.user : undefined;
    if (!user?.promotedRelay || user.source?.kind !== "notice") continue;
    const fallback = inboxForwardFallback(user.text);
    if (fallback?.eventId) represented.add(JSON.stringify([fallback.taskId, fallback.eventId]));
  }
  return represented.size ? lines.filter((row) => row.kind !== "feed" || !sentByPersona(row.item)
    || field(row.item, "todo_forward_status") !== "fallback"
    || !represented.has(JSON.stringify([row.item.ref, field(row.item, "inbox_item")]))) : lines;
}

/** Coalesces consecutive background fold rounds, server KindFold(scope="background") placeholders, completed internal
 *  card reviews, automated feed notices, and auto-section dividers (bridging empty day dividers) into one unified
 *  heterogeneous fold row, plus plan/task cards and standalone inbox auto-forward notices. */
export function groupAssistantLines(input: readonly DisplayLine[], opts: GroupAssistantOptions = {}): GroupedDisplayLine[] {
  const lines = withoutDuplicateInboxForwards(input);
  const out: GroupedDisplayLine[] = [];
  // Same call text as the original supervision-only guard: widened here with the explicit host eligibility so the
  // background fold's existing conditional item keeps its source condition (Core UI governance compares it).
  const isBackgroundFoldDisplay = (d: DisplayLine): boolean =>
    isBackgroundFoldRound(d)
    || isServerBackgroundFold(d)
    || isInternalReviewDisplay(d, opts)
    || (opts.coalesceBackground === true && (isAutomatedFeedDisplay(d) || isAutoRolloverDisplay(d)));
  const skipDays = (from: number) => {
    let k = from, lastDay: DisplayLine | undefined;
    while (k < lines.length && lines[k]!.kind === "day") lastDay = lines[k++]!;
    return { k, lastDay, next: lines[k] };
  };
  let i = 0;
  while (i < lines.length) {
    const cur = lines[i]!;
    if (isBackgroundFoldDisplay(cur)) {
      let j = i + 1;
      let bridgedDay: DisplayLine | undefined;
      const entries: BackgroundFoldEntry[] = [];
      const groupLines: FoldGroupLine[] = [];
      let bgCount = 0;
      let serverFoldCount = 0;
      let reviewCount = 0;
      let feedCount = 0;
      let sectionCount = 0;
      let allInboxForward = true;
      const addEntry = (d: DisplayLine) => {
        if (isBackgroundFoldRound(d)) {
          entries.push({ kind: "chat", id: d.id, line: d.line });
          groupLines.push(d.line);
          bgCount++;
          allInboxForward = false;
        } else if (isServerBackgroundFold(d)) {
          entries.push({ kind: "server_fold", id: d.id, line: d.line });
          groupLines.push(d.line);
          serverFoldCount++;
          allInboxForward = false;
        } else if (isInternalReviewDisplay(d, opts)) {
          entries.push({ kind: "chat", id: d.id, line: d.line });
          groupLines.push(d.line);
          reviewCount++;
          allInboxForward = false;
        } else if (isAutomatedFeedDisplay(d)) {
          entries.push(d);
          feedCount++;
          if (!isInboxAutoForward(d.item)) allInboxForward = false;
        } else if (opts.coalesceBackground === true && isSettledDispatchedDisplay(d, opts.plans, opts.todos)) {
          entries.push(d);
          feedCount++;
          allInboxForward = false;
        } else if (isAutoRolloverDisplay(d)) {
          entries.push(d);
          sectionCount++;
          allInboxForward = false;
        }
      };
      addEntry(cur);
      while (j < lines.length) {
        const { k, lastDay, next } = skipDays(j);
        const continues = Boolean(
          next && (
            isBackgroundFoldDisplay(next)
            || (opts.coalesceBackground === true && isSettledDispatchedDisplay(next, opts.plans, opts.todos))
          ),
        );
        if (!next || !continues) break;
        if (next.kind === "chat" && opts.failedAnchorIds?.has(next.line.id)) break;
        addEntry(next);
        if (lastDay) bridgedDay = lastDay;
        j = k + 1;
      }
      const pureSameDayInboxForward = allInboxForward && !bridgedDay && bgCount === 0 && serverFoldCount === 0 && reviewCount === 0 && sectionCount === 0;
      const singletonReview = !(bgCount > 0 || serverFoldCount > 0 || reviewCount >= 2
        || (reviewCount > 0 && (feedCount > 0 || sectionCount > 0))
        || (feedCount >= 2 && !pureSameDayInboxForward));
      if (!singletonReview) {
        const needsEntries = feedCount > 0 || sectionCount > 0 || serverFoldCount > 0 || (reviewCount > 0 && bgCount > 0);
        out.push({
          kind: "background_group",
          id: groupLines[0]?.id ?? entries[0]!.id,
          lines: groupLines,
          ...(needsEntries ? { entries } : {}),
        });
        if (bridgedDay && j < lines.length && lines[j]!.kind !== "day") out.push(bridgedDay);
        i = j;
        continue;
      }
    }
    if (cur.kind === "feed" && isHandoffFeedKind(cur.item)) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && isHandoffFeedKind(next.item)) j++;
        else break;
      }
      if (j - i >= 2 || isMainHandover(cur.item)) {
        out.push({
          kind: "handoff_run",
          id: cur.id,
          items: lines.slice(i, j).map((d) => (d as Extract<DisplayLine, { kind: "feed" }>).item),
        });
        i = j;
        continue;
      }
    }
    if (cur.kind === "feed" && isInboxAutoForward(cur.item)) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && isInboxAutoForward(next.item)) j++;
        else break;
      }
      if (j - i >= 2) {
        out.push({
          kind: "inbox_forward_run",
          id: cur.id,
          items: lines.slice(i, j).map((d) => (d as Extract<DisplayLine, { kind: "feed" }>).item),
        });
        i = j;
        continue;
      }
    }
    out.push(cur);
    i++;
  }
  return out;
}

export function HandoffFeedRun({ items, renderOther }: { items: readonly FeedItem[]; renderOther?: (item: FeedItem) => React.ReactNode }) {
  return (
    <Suspense fallback={null}>
      <LazyHandoffFeedRunImpl items={items} renderOther={renderOther} />
    </Suspense>
  );
}

export function InboxForwardFeedRun({ items }: { items: readonly FeedItem[] }) {
  return (
    <Suspense fallback={null}>
      <LazyInboxForwardGroup items={items} groupKey={items[0]?.id} />
    </Suspense>
  );
}

export function InboxForwardFeedLine({ item, title, onOpenTask }: { item: FeedItem; title: string; onOpenTask?: () => void }) {
  return (
    <Suspense fallback={null}>
      <LazyInboxForwardLine item={item} title={title} onOpenTask={onOpenTask} />
    </Suspense>
  );
}
