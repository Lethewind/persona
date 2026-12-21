import { needsAnswer } from "./format";
import { backgroundSupervisorTitle } from "./background-supervisor";
import { backgroundWork, taskBackgroundWork, type BackgroundWork } from "./background-work";
import { cardDismissed, cardFiled, cardSent, hasDeferredPlanTasks, startFailure, startInFlight, type FeedItem, type TaskPlan } from "./feed";
import { cardBucket, taskCardSlots, type TaskCardMetadata } from "./task-cards";
import { decisionDismissed, linkedParkInteraction, reviewState, withoutParkInteraction } from "./supervision";
import { isFinishedCleared } from "./finished-cleared";
import { finishedAt, hubNeedsYou, JUST_DONE_MS, openByView, supersededFailedStarts, triage } from "./todo-triage";
import { activeDecisionLater, activeSubtaskStatus, awaitsReview, dockAgents, heldDelivery, heldForSupervisor, isAgentTask, isCancelled, isClosedForHistory, isSupersededFailedStart, makeSessionLookup, openAsk, taskReviewDecisionAsk, todoRank, todoStatus, withInteractionLookup, type SessionLookup, type Todo, type TodoStatus } from "./todos";
import { byTime } from "./times";
import { homeKey } from "./folded-rows";
import { sameManager } from "./manager-choice";
import { trayTaskRoots } from "./parked-task-roots";
import type { Interaction, Session } from "./types";

/**
 * The Assistant's entries above the composer (docs/assistant/unified-entry.md "Needs you and In progress"):
 * Needs you lists the user's turn, In progress the active work, and Parked the external waits, including ready PRs.
 * Each thing has one home and one count. Finished things are not open work: the handed-out ones that finished in the
 * last 24 hours are under Finished (`finished`, #10922), everything else on the board. A
 * task waiting for its supervisor's review is in neither: the web lists it under Persona reviewing (`review`, #8678),
 * however long it has waited. A task is one row whatever its agents: they are not listed on their own. In the main
 * conversation an Agent that belongs to no task (opened by hand) is a row of its own.
 */
type NeedsYouTask = { kind: "task"; key: string; todo: Todo; status: TodoStatus; asks: Interaction[]; countsOpen: boolean; steps?: NeedsYouTask[] };

type RankedTask = { item: NeedsYouTask; rank: number; at: string };

export type NeedsYouItem =
  /** A task whose agent asks something (`asks`, oldest first), or that waits for the user's decision.
   *  `countsOpen` says whether the To-dos page's "Not done" counts the to-do (#3331): the row stays visible whatever
   *  it says, the chip badge counts it only when it does. */
  | NeedsYouTask
  /** A standalone Agent or the background supervisor asking something. */
  | { kind: "agent"; key: string; session: Session; asks: Interaction[] }
  /** A plan waiting for Start. */
  | { kind: "plan"; key: string; plan: TaskPlan }
  /** A message card waiting for Send. */
  | { kind: "message"; key: string; item: FeedItem }
  /** An owner decision card with no asking session, homed to the main conversation (D18). */
  | { kind: "card"; key: string; card: Interaction; asks: Interaction[] };

/** An open to-do in the drawer. `countsOpen`: see NeedsYouItem. */
export type RunningTask = { kind: "task"; key: string; card: TaskCardMetadata; todo: Todo; status: TodoStatus; activity?: BackgroundWork; countsOpen: boolean };

export type RunningItem =
  | RunningTask
  /** A working Agent that belongs to no task. */
  | { kind: "agent"; key: string; session: Session; activity?: BackgroundWork };

/** A task the conversation handed out that finished in the last 24 hours (Finished, #10922). `fresh`: the owner has not
 *  opened it since it finished (the To-dos page's Just finished), so it is drawn as new; seeing it changes only that.
 *  `at`: when it finished (ms, `finishedAt`). */
export interface FinishedItem { kind: "task"; key: string; card: TaskCardMetadata; todo: Todo; status: TodoStatus; fresh: boolean; at: number }

export interface AssistantEntries {
  needsYou: NeedsYouItem[];
  /** Completed tasks accepted by their supervisor awaiting optional owner verification (`user_check`): visible with
   *  one-click Pass/Accept in a calm secondary tray, without inflating the urgent red Needs you count. */
  verify: Extract<NeedsYouItem, { kind: "task" }>[];
  running: RunningItem[];
  /** Each running or shelved task's top-level In progress row. In progress's number is the manager's
   *  (lib/conversation-tray.ts, #25810): the web counts no In progress. */
  runningRoots: ReadonlyMap<string, string>;
  /** Open tasks with no progress for 48 hours and nothing running (the To-dos page's shelved, #3331): folded under
   *  In progress, not counted. */
  shelved: RunningItem[];
  /** Explicit holds and fresh ready PR waits, outside In progress; still open tasks. */
  parked: RunningItem[];
  /** Tasks waiting for their supervisor's review (`pending_review`) with nothing of them running or asking, however long
   *  the review has waited (web only, #8678): Persona's to do, not the owner's, so outside Needs you; still open tasks,
   *  counted like the other entries. An asking agent, an open `ask` or `needs_user` makes such a task Needs you instead. */
  review: RunningItem[];
  /** Handed-out tasks that finished in the last 24 hours (JUST_DONE_MS, the To-dos page's Just finished window), seen or
   *  not, newest finished first: the Finished entry (#10922). How a task ended is told here, not by a card in the chat
   *  (#8237). Not open work: its count is its rows, and opening one marks it seen without taking it out. Until #10922
   *  only the unseen ones were listed, as a group under In progress that went as soon as one was opened. */
  finished: FinishedItem[];
}

export interface AssistantEntriesInput {
  conversation: string;
  /** The conversation's machine, when its row is not in `sessions` (the main chat's, say). */
  conversationMachine?: string;
  /** The main conversation's id: it watches every task and the Agents opened by hand. */
  main?: string;
  backgroundSupervisor?: string;
  manager?: string;
  todos: Todo[];
  /** Every session, as the lists show them (answered cards applied). */
  sessions: Session[];
  /** Pending cards. */
  interactions: Interaction[];
  plans: Record<string, TaskPlan>;
  /** The conversation's feed. */
  feed: FeedItem[];
  /** The hub's task card slots for the conversation (`task_cards`). */
  cards?: TaskCardMetadata[];
  /** Message cards and task-decision rounds the user put off locally (`later`). */
  deferred?: Record<string, unknown>;
  /** Looks up a task's agents; defaults to `sessions`. */
  lookup?: SessionLookup;
  now?: number;
  /** Tasks the user brought back from shelved, by id: when (ms). */
  restored?: ReadonlyMap<string, number>;
  /** Finished rows the user took off Finished with its ×, by id: when that completion finished (ms, lib/finished-cleared). */
  clearedFinished?: ReadonlyMap<string, number>;
}

/** Task states that wait on the user: an agent asks, or its turn broke off on an error (a failed start is below). */
const WAITS_ON_YOU: ReadonlySet<TodoStatus> = new Set(["needs_you", "interrupted"]);

const sessionKey = (mid: string, sid: string) => `${mid}/${sid}`;

/** A task's status when some of its Agents ask under another task (`own`: its status from its own Agents alone): it
 *  does not wait on the user for them, so a Needs you that only those bring is the task at work instead. */
function withNeeds(all: TodoStatus, own: TodoStatus): TodoStatus {
  return all === "needs_you" && own !== "needs_you" ? (own === "not_started" ? "working" : own) : all;
}

function isClosedTodo(todo: Todo): boolean {
  return Boolean(todo.done_at) || todo.view?.section === "done" || isCancelled(todo);
}

/** Returns deduplicated IDs of unmet prerequisite to-dos blocking `todo`. */
export function unmetPrerequisiteIds(todo: Todo, byId: ReadonlyMap<string, Todo>): string[] {
  if (isClosedTodo(todo)) return [];
  const ids: string[] = [];
  const seen = new Set<string>();
  const strict = todo.prerequisite_blockers !== undefined;
  const rawIds = todo.prerequisite_blockers ?? todo.after ?? [];
  for (const raw of rawIds) {
    const id = raw.trim();
    if (!id || seen.has(id)) continue;
    const dep = byId.get(id);
    if (dep) {
      if (isClosedTodo(dep)) continue;
    } else if (!strict) {
      continue;
    }
    seen.add(id);
    ids.push(id);
  }
  return ids;
}

/** An untouched personal to-do can be folded once live work, projected waits and legacy dispatch signals are ruled out. */
export function isNotStartedTask(item: RunningTask, byId: ReadonlyMap<string, Todo>, plans?: Record<string, TaskPlan>): boolean {
  const todo = byId.get(item.todo.id) ?? item.todo;
  if (item.status !== "not_started" || item.activity || isClosedTodo(todo) || (!todo.view && isAgentTask(todo))) return false;
  if (todo.kind === "concern" || todo.item_type === "concern" || (todo.view && todo.view.reason !== "rest")) return false;
  if (todo.wait || todo.primary_wait || todo.result_report || todo.check || todo.supervision?.parked || reviewState(todo)) return false;
  if (todo.repo_gate || todo.pr_status || todo.other_prs?.length) return false;
  return !todo.agents?.some((agent) => !agent.released_at && !agent.dismissed_at) &&
    !todo.active_blockers?.length && unmetPrerequisiteIds(todo, byId).length === 0 && (Boolean(todo.view) || !startInFlight(todo, plans ?? {}));
}

/**
 * Whether `todo`'s projected `todo_handoff` wait is an internal prerequisite hold backed by an actual
 * unmet prerequisite (`prerequisite_blockers` or legacy `after`), rather than an explicit supervision park
 * or an unrelated external hold. Respects `wait.handoff_todo_id` when present.
 */
export function isInternalPrerequisiteHandoff(todo: Todo, byId: ReadonlyMap<string, Todo>): boolean {
  if (isClosedTodo(todo)) return false;
  if (todo.wait?.kind !== "todo_handoff") return false;
  if (todo.supervision?.state === "parked" || Boolean(todo.supervision?.parked)) return false;
  if (todo.view?.section === "can_wait") return false;
  if (todo.pr_status?.state === "open" || todo.other_prs?.some((p) => p.state === "open")) return false;
  const unmet = unmetPrerequisiteIds(todo, byId);
  if (!unmet.length) return false;
  const target = todo.wait.handoff_todo_id?.trim();
  return target ? unmet.includes(target) : true;
}

/** A task's status, failed too when only its plan says the start failed (a hub from before #1077). */
export function entryStatus(todo: Todo, lookup: SessionLookup, plans: Record<string, TaskPlan>): TodoStatus {
  const st = todoStatus(todo, lookup);
  return st === "not_started" && startFailure(todo, plans) ? "failed" : st;
}

/** An open task whose supervisor escalated to `needs_user` and whose current round has not been dismissed. */
export function openSupervisorNeedsUser(todo: Todo): boolean {
  return !todo.done_at && !activeDecisionLater(todo) && reviewState(todo) === "needs_user" && !decisionDismissed(todo);
}

/** The task waits for the user's decision: an open task's ask, or its supervisor's `needs_user` on an open task. A
 *  finished task never does, whatever ask it still carries: the hub's To-dos triage files it with the finished ones
 *  and the tray has nothing to answer, so it would keep the badge up for good (#12974). A `pending_review` is its
 *  supervisor's to do, however long it has waited (#8678). */
export function taskAwaitsDecision(todo: Todo): boolean {
  if (todo.done_at) return false;
  const ask = openAsk(todo);
  const review = reviewState(todo);
  if (review === "user_check") {
    return Boolean(ask && (ask.questions?.length || ask.outcome === "decide" || ask.outcome === "cannot"));
  }
  if (ask) return true;
  return review === "needs_user";
}

/** The task waits for its supervisor's review and nothing of it runs: an open `pending_review` whose status is a
 *  finished turn (`awaitsReview`), or an owner hold its Agent reported that its supervisor has not read yet
 *  (`heldForSupervisor`). An agent at work again keeps it In progress. */
function underReview(todo: Todo, status: TodoStatus): boolean {
  if (heldForSupervisor(todo) && (status === "follow_up" || status === "unread" || status === "not_started")) return true; // #13191
  return !todo.done_at && reviewState(todo) === "pending_review" && awaitsReview(todo, status);
}

/** The message card still waits for Send: not sent, filed, dismissed, or put off. */
export function messageWaits(it: FeedItem, deferred: Record<string, unknown> = {}): boolean {
  return it.kind === "message" && !cardSent(it) && !cardFiled(it) && !cardDismissed(it) && !deferred[it.id];
}

/** The review round, not the task id alone: a later decision must remain visible. */
export function decisionRound(todo: Todo): string {
  return todo.supervision?.reviews?.at(-1)?.at || todo.decision_review?.review_at || todo.ask?.asked_at || "";
}

export function decisionLaterKey(todo: Todo): string {
  return `decision:${todo.manager || ""}:${todo.id}:${decisionRound(todo)}`;
}

/** A request's task home is shared by Needs you and the decision pager. */
export function taskRequestRouting(todos: readonly Todo[], interactions: readonly Interaction[], lookup: SessionLookup, conversation: string, conversationMachine?: string) {
  const activeAgents = (todo: Todo) => (todo.done_at ? [] : (todo.agents ?? []).filter((a) => !a.released_at));
  const homeAgents = (todo: Todo) => {
    if (todo.done_at) return [];
    const linked = linkedParkInteraction(todo, interactions);
    return (todo.agents ?? []).filter((a) => !a.released_at ||
      (linked !== undefined && a.machine_id === linked.machine_id && a.session_id === linked.session_id));
  };
  // One home per request (docs/design/DESIGN_SYSTEM.md 4.8): an Agent several of these tasks list asks under one of them,
  // the task the hub ties its session to (`todo`), else the first that lists it. The others neither repeat its cards nor
  // wait on the user for them; they are in progress.
  const listing = new Map<string, string[]>();
  for (const todo of todos) {
    for (const a of homeAgents(todo)) {
      const k = sessionKey(a.machine_id, a.session_id);
      const ids = listing.get(k) ?? [];
      if (!ids.includes(todo.id)) listing.set(k, [...ids, todo.id]);
    }
  }
  const homeOf = (mid: string, sid: string): string | undefined => {
    const ids = listing.get(sessionKey(mid, sid));
    const tied = lookup(mid, sid)?.todo?.id;
    return tied && ids?.includes(tied) ? tied : ids?.[0];
  };
  const asksOf = new Map<string, Interaction[]>();
  const conversationKey = conversationMachine ? sessionKey(conversationMachine, conversation) : undefined;
  for (const ix of [...interactions].sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id))) {
    // Child requests follow their parent Agent. A task Agent's own request can fold directly under
    // the supervising conversation and still belongs to the task that lists that Agent.
    const home = homeKey(ix);
    const origin = sessionKey(ix.machine_id, ix.session_id);
    const foldedUnderConversation = conversationKey !== undefined && home === conversationKey && origin !== conversationKey;
    const key = foldedUnderConversation && !listing.has(home) && listing.has(origin) ? origin : home;
    asksOf.set(key, [...(asksOf.get(key) ?? []), ix]);
  }
  function requestsFor(sourceTodo: Todo) {
    const candidate = linkedParkInteraction(sourceTodo, interactions);
    const linkedHome = candidate ? homeOf(candidate.machine_id, candidate.session_id) : undefined;
    const todo = linkedHome !== undefined && linkedHome !== sourceTodo.id ? withoutParkInteraction(sourceTodo) : sourceTodo;
    const active = activeAgents(todo);
    const own = active.filter((a) => homeOf(a.machine_id, a.session_id) === todo.id);
    const linked = linkedParkInteraction(todo, interactions);
    // a card the task's supervising conversation holds (delegating) is that conversation's until it passes it up
    const routed = own.flatMap((a) => asksOf.get(sessionKey(a.machine_id, a.session_id)) ?? []);
    const ownAsks = routed.filter((ix) => !ix.delegating);
    const asks = linked && !ownAsks.some((ix) => ix.id === linked.id) ?
      [...ownAsks, linked].sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id)) : ownAsks;
    return { todo, active, own, linked, routed, ownAsks, asks };
  }
  return { asksOf, requestsFor };
}

/** The open ancestor of `todo` (through `part_of`, cycle-safe) filed under Parked (`parkedIds`), if any. A closed
 *  ancestor ends the walk, as the overview's top-level open root does. */
export function parkedAncestorId(todo: Todo, byId: ReadonlyMap<string, Todo>, parkedIds: ReadonlySet<string>): string | undefined {
  if (!parkedIds.size) return undefined;
  const seen = new Set([todo.id]);
  let parentId = todo.part_of?.trim();
  while (parentId && !seen.has(parentId)) {
    seen.add(parentId);
    const parent = byId.get(parentId);
    if (!parent || isClosedTodo(parent)) return undefined;
    if (parkedIds.has(parent.id)) return parent.id;
    parentId = parent.part_of?.trim();
  }
  return undefined;
}

/** Something of the open task runs: an Agent works or waits between rounds (a subtask's rolled up too), or background
 *  work runs. */
function runsLive(todo: Todo, status: TodoStatus, lookup: SessionLookup): boolean {
  return !isClosedTodo(todo) && (status === "working" || status === "waiting" || Boolean(taskBackgroundWork(todo, lookup)));
}

/** A visible parent carries its waiting steps even when they were dispatched from another conversation. */
export function visibleWaitingParent(step: Todo, slotIds: ReadonlySet<string | undefined>, byTodo: ReadonlyMap<string, Todo>, open: ReturnType<typeof openByView>): string | undefined {
  const id = step.part_of;
  if (!id || id === step.id || !slotIds.has(id) || step.view?.section !== "needs_you" || step.id.startsWith("todo_od_")) return;
  const parent = byTodo.get(id);
  if (parent?.view?.steps && hubNeedsYou(parent, open)) return id;
}

export function assistantEntries(input: AssistantEntriesInput): AssistantEntries {
  const { conversation, main, backgroundSupervisor, feed } = input;
  const owns = (owner: string | undefined) => !input.manager || sameManager(owner, input.manager);
  const todos = input.manager ? input.todos.filter((t) => owns(t.manager)) : input.todos;
  const sessions = input.manager ? input.sessions.filter((s) => owns(s.manager)) : input.sessions;
  const interactions = input.interactions.filter((ix) => needsAnswer(ix) && (!input.manager || owns(ix.manager)));
  const plans = input.manager
    ? Object.fromEntries(Object.entries(input.plans).filter(([, plan]) => owns(plan.manager)))
    : input.plans;
  const now = input.now ?? Date.now();
  const lookup = withInteractionLookup(input.lookup ?? makeSessionLookup(sessions), interactions);
  const conversationMachine = input.conversationMachine ?? sessions.find((session) => session.session_id === conversation)?.machine_id;
  const isMain = !!main && main === conversation;
  const byTodo = new Map(todos.map((todo) => [todo.id, todo]));
  // failed starts whose work is covered by a related active or finished to-do: closed, as the To-dos page has them (#3713, #21809)
  const superseded = supersededFailedStarts(todos, now);
  const asking: NeedsYouTask[] = [];
  const deciding: RankedTask[] = [];
  const verify: { item: Extract<NeedsYouItem, { kind: "task" }>; rank: number; at: string }[] = [];
  const open: { item: RunningItem; rank: number; at: string }[] = [];
  const shelved: { item: RunningItem; at: string }[] = [];
  const parked: { item: RunningItem; at: string }[] = [];
  // open tasks with nothing of them at work, for the fold below: a parked task's subtree stays with it
  const idle = new Set<string>();
  const review: { item: RunningItem; rank: number; at: string }[] = [];
  const finished: FinishedItem[] = [];
  const folded = new Set<string>();
  const slots = taskCardSlots(conversation, input.cards ?? [], feed, plans, todos, isMain);
  const openOf = openByView(todos);
  // The hub counts the parent once. Include its waiting steps even if a different conversation dispatched them.
  const carried = new Map<string, RankedTask[]>();
  const stepRows = new Map<string, RankedTask[]>();
  const slotIds = new Set(slots.map((card) => card.todo_id));
  for (const step of todos) {
    const parentId = visibleWaitingParent(step, slotIds, byTodo, openOf);
    if (!parentId) continue;
    const rows = stepRows.get(parentId) ?? [];
    stepRows.set(parentId, rows);
    carried.set(step.id, rows);
    if (!slotIds.has(step.id)) {
      slots.push({ id: `task:${step.id}`, todo_id: step.id, at: step.created_at, updated_at: step.updated_at, state: "not_started" });
    }
  }
  const { asksOf, requestsFor } = taskRequestRouting(slots.flatMap((card) => {
    const todo = card.todo_id ? byTodo.get(card.todo_id) : undefined;
    return todo ? [todo] : [];
  }), interactions, lookup, conversation, conversationMachine);
  for (const card of slots) {
    const sourceTodo = card.todo_id ? byTodo.get(card.todo_id) : undefined;
    // a plan task with no to-do yet is its plan's row (below); a to-do the hub no longer sends is finished
    if (!sourceTodo) continue;
    const { todo, active, own, linked, routed, ownAsks, asks } = requestsFor(sourceTodo);
    // what the task waits on the user for is its own Agents' (an Agent another task holds asks there)
    let status = own.length < active.length ? withNeeds(entryStatus(todo, lookup, plans), todoStatus({ ...todo, agents: own }, lookup)) : entryStatus(todo, lookup, plans);
    if (status === "not_started" && !todo.done_at) {
      const rolled = activeSubtaskStatus(todo.id, todos, lookup);
      if (rolled) status = rolled;
    }
    const key = `task:${todo.id}`;
    const isSuperseded = superseded.has(todo.id) || isSupersededFailedStart(todo);
    const ownBucket = cardBucket(card, todo, plans, lookup, now, input.restored?.get(todo.id) ?? 0, isSuperseded);
    // A parent's own timestamp can be stale while one of its children is working.
    const bucket = ownBucket === "shelved" && status === "working" ? "open" : ownBucket;
    const countsOpen = bucket === "open";
    // a failed start carries done_at (the hub ends it), yet it is the user's to retry while its bucket says open; a
    // supervised task's failed start is its supervisor's to retry or remedy, and an Agent whose every card its
    // supervisor holds waits on that conversation, not on the user
    const supervised = !!todo.supervision?.supervisor;
    // #15763: a card set the supervisor holds (delegating) is that conversation's whenever this task has no
    // direct owner card of its own, supervised or routed by handNonOwnerCard.
    const held = routed.length > 0 && ownAsks.length === 0;
    // #15638: an interrupted run (e.g. a transient 503) under a direction supervisor stays with that supervisor
    // until it escalates; an unsupervised personal terminal still waits on its owner.
    const supervisedInterrupted = status === "interrupted" && supervised;
    const waits = status === "failed"
      ? bucket === "open" && !supervised
      : !todo.done_at && WAITS_ON_YOU.has(status) && !supervisedInterrupted && !held;
    const decision = taskAwaitsDecision(todo);
    const deliveryApproval = heldDelivery(todo)?.unblock === "user";
    const userCheck = !todo.done_at && reviewState(todo) === "user_check";
    // The global badge skips quiet tasks. Explicit reviews can still ask the owner in the conversation tray. A quiet
    // user_check the hub itself still lists as needs_you (reason verify) is un-quieted here so that authoritative view
    // is honored — this also covers an older hub during rolling upgrade. With #15680's projection the hub instead sends
    // a non-needs_you view for user_check, so `hub` is false below and it falls through to the calm To verify layer.
    const supervisesHere = todo.supervision?.supervisor === conversation;
    const quietOwnerAskHere = todo.quiet && (isMain || supervisesHere) &&
      (reviewState(todo) === "user_check" ||
        (openSupervisorNeedsUser(todo) && !input.deferred?.[decisionLaterKey(todo)]));
    // The hub's view decides when there is one, so this tray, the To-dos badge and the hub's needs_you agree.
    const hub = hubNeedsYou(quietOwnerAskHere ? { ...todo, quiet: false } : todo, (id) => carried.has(todo.id) && openOf(id));
    const item: NeedsYouTask = { kind: "task", key, todo, status, asks, countsOpen };
    // Only the review decision is hidden; a live Agent question still has its home.
    // A user_check round follows the same Later/Dismiss rules as a decision. Its parent may still carry live
    // confirmation steps, so hiding the verification must not hide those independently actionable steps.
    const later = Boolean(activeDecisionLater(todo) || input.deferred?.[decisionLaterKey(todo)]);
    const hiddenDecision = !deliveryApproval && status !== "needs_you" && (decision || userCheck) &&
      (decisionDismissed(todo) || later);
    const parentSteps = carried.get(todo.id);
    if (parentSteps) {
      if (asks.length || (!hiddenDecision && (waits || decision || deliveryApproval || userCheck))) {
        parentSteps.push({ item, rank: todoRank(todo, status), at: card.at });
      }
    } else if (asks.length && !isClosedForHistory(todo)) asking.push(item);
    else if (hub ?? (waits || decision || deliveryApproval)) {
      if (!hiddenDecision) deciding.push({ item, rank: todoRank(todo, status), at: card.at });
    }
    // Completed tasks awaiting optional owner verification (`user_check`) sit in their own calm To verify entry rather
    // than inflating urgent red Needs you or disappearing into In progress.
    else if (userCheck && !later) verify.push({ item: { kind: "task", key, todo, status, asks, countsOpen }, rank: todoRank(todo, status), at: card.at });
    else if (todo.result_report && todo.result_report.state !== "delivered") open.push({ item: { kind: "task", key, card, todo, status, countsOpen }, rank: todoRank(todo, status), at: card.at });
    // its supervisor's review (#8678): Persona's own work, not the owner's and not a wait on the upstream maintainer, so
    // its own group whatever the To-dos page files it under, even with a fresh open PR; once reviewed (accepted, or parked
    // on the PR) the PR rule below files it
    else if (underReview(todo, status)) review.push({ item: { kind: "task", key, card, todo, status, countsOpen }, rank: todoRank(todo, status), at: card.at });
    // Use the To-dos page's wait classification. Live work and owner decisions outrank a hold or an open PR.
    else if (reviewState(todo) !== "pending_review" && !isInternalPrerequisiteHandoff(todo, byTodo) && triage(todo, lookup, now, input.restored?.get(todo.id) ?? 0, isSuperseded).section === "parked") parked.push({ item: { kind: "task", key, card, todo, status, countsOpen }, at: card.at });
    else if (bucket === "open" || reviewState(todo) === "pending_review") {
      const activity = taskBackgroundWork(todo, lookup);
      if (bucket === "open" && reviewState(todo) !== "pending_review" && !activity && !runsLive(todo, status, lookup)) idle.add(todo.id);
      open.push({ item: { kind: "task", key, card, todo, status, activity, countsOpen }, rank: todoRank(todo, status), at: card.at });
    }
    else if (bucket === "shelved") shelved.push({ item: { kind: "task", key, card, todo, status, countsOpen: false }, at: card.at });
    else {
      // finished work a conversation handed out, for a day after it finished, seen or not (#10922); a failed start a
      // related to-do covered is history, not news
      const tr = triage(todo, lookup, now, input.restored?.get(todo.id) ?? 0, isSuperseded);
      const ended = finishedAt(todo, tr);
      const seenAt = Date.parse(todo.seen_at ?? "");
      if ((tr.section === "just_done" || tr.section === "done") && status !== "failed" && todo.origin && ended > 0 && now - ended < JUST_DONE_MS &&
        !isFinishedCleared(input.clearedFinished, todo.id, ended)) {
        // Closed and accepted work is already Done on the To-dos page (#5732); Finished has its own unseen marker.
        finished.push({ kind: "task", key, card, todo, status, fresh: Number.isNaN(seenAt) || seenAt < ended, at: ended });
      }
      continue;
    }
    for (const agent of active) folded.add(sessionKey(agent.machine_id, agent.session_id));
    if (linked) folded.add(sessionKey(linked.machine_id, linked.session_id));
  }

  // A parked task's open subtasks wait with it: one with no Agent at work, not waiting on the user and not under its
  // supervisor's review (only plain open rows are `idle`) is filed under Parked, where it folds under that ancestor
  // (`parkedTaskRoots`, which also keeps it out of Parked's count), instead of an In progress row and count. As soon as
  // anything in its subtree works it is In progress again.
  if (parked.length && idle.size) {
    const parkedIds = new Set(parked.flatMap(({ item }) => (item.kind === "task" ? [item.todo.id] : [])));
    const childrenOf = new Map<string, Todo[]>();
    for (const td of todos) {
      const parent = td.part_of?.trim();
      if (!parent || isClosedTodo(td)) continue;
      childrenOf.set(parent, [...(childrenOf.get(parent) ?? []), td]);
    }
    const liveCache = new Map<string, boolean>();
    const live = (td: Todo) => {
      let known = liveCache.get(td.id);
      if (known === undefined) liveCache.set(td.id, (known = runsLive(td, todoStatus(td, lookup), lookup)));
      return known;
    };
    const subtreeRuns = (id: string, seen: Set<string>): boolean =>
      (childrenOf.get(id) ?? []).some((child) => !seen.has(child.id) && (seen.add(child.id), live(child) || subtreeRuns(child.id, seen)));
    for (let i = open.length - 1; i >= 0; i--) {
      const { item, at } = open[i];
      if (item.kind !== "task" || !idle.has(item.todo.id)) continue;
      if (!parkedAncestorId(item.todo, byTodo, parkedIds) || subtreeRuns(item.todo.id, new Set([item.todo.id]))) continue;
      open.splice(i, 1);
      parked.push({ item, at });
    }
  }

  // A pending step needs its own row when its parent has no visible Needs you row.
  if (stepRows.size) {
    const visibleTasks = new Set(asking.map((item) => item.todo.id));
    for (const { item } of deciding) visibleTasks.add(item.todo.id);
    for (const [parent, steps] of stepRows) {
      if (visibleTasks.has(parent)) continue;
      for (const step of steps) {
        if (step.item.asks.length) asking.push(step.item);
        else deciding.push(step);
      }
    }
  }

  // Agents that belong to no task, the main conversation's only (dockAgents): asking ones wait on the user, working ones run.
  const agentsAsking: NeedsYouItem[] = [];
  const agentsRunning: RunningItem[] = [];
  for (const { session, state } of dockAgents(sessions.map((s) => lookup(s.machine_id, s.session_id) ?? s), todos, conversation, main)) {
    const sk = sessionKey(session.machine_id, session.session_id);
    if (folded.has(sk) || session.session_id === backgroundSupervisor) continue;
    const key = `agent:${sk}`;
    const agentAsks = asksOf.get(sk) ?? [];
    const userAsks = agentAsks.filter((ix) => !ix.delegating);
    if (state === "needs_you" && (agentAsks.length === 0 || userAsks.length > 0)) {
      agentsAsking.push({ kind: "agent", key, session, asks: userAsks });
    } else {
      agentsRunning.push({ kind: "agent", key, session, activity: backgroundWork(session) });
    }
  }
  if (isMain && backgroundSupervisor && backgroundSupervisor !== conversation) {
    for (const [sk, pending] of asksOf) {
      if (folded.has(sk)) continue;
      const asks = pending.filter((ix) => !ix.delegating && ix.session_id === backgroundSupervisor && sessionKey(ix.machine_id, ix.session_id) === sk);
      const first = asks[0];
      if (!first) continue;
      const { machine_id, session_id, manager, cwd } = first;
      const found = lookup(machine_id, session_id);
      const session: Session = found ? { ...found, assistant: true } : {
        machine_id, session_id, manager, assistant: true, title: backgroundSupervisorTitle(),
        cwd: cwd ?? "", state: "needs_you", status: "blocked",
      };
      agentsAsking.push({ kind: "agent", key: `agent:${sk}`, session, asks });
    }
  }

  const plansWaiting: NeedsYouItem[] = Object.values(plans)
    .filter((plan) => ((isMain && plan.space !== "health") || plan.conversation === conversation) && (plan.state === "open" || hasDeferredPlanTasks(plan)))
    .sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id))
    .map((plan) => ({ kind: "plan", key: `plan:${plan.id}`, plan }));
  const messages: NeedsYouItem[] = feed.filter((it) => messageWaits(it, input.deferred)).map((item) => ({ kind: "message", key: `message:${item.id}`, item }));
  // Sessionless owner decisions (an unattributed connector/MCP call or a `personad ask` outside a terminal) have no
  // conversation to home to; the main Persona conversation carries them, matching the server persona_cards tally
  // (D18). They keep their independent Agents `card:<id>` row too. Only owner-held, non-mirror cards qualify.
  const sessionlessCards: NeedsYouItem[] = isMain
    ? interactions
        .filter((ix) => !ix.session_id && !ix.delegating && !ix.mirror_of)
        .sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id))
        .map((card) => ({ kind: "card" as const, key: `card:${card.id}`, card, asks: [card] }))
    : [];

  const newest = (a: { at: string; rank?: number }, b: { at: string; rank?: number }) => (a.rank ?? 0) - (b.rank ?? 0) || byTime(b.at, a.at);
  const firstAsk = (item: NeedsYouItem) => (item.kind === "task" || item.kind === "agent" ? item.asks[0]?.created_at : undefined);
  const sortedAsking = [...asking, ...agentsAsking].sort((a, b) => byTime(firstAsk(a), firstAsk(b)));
  const needsYou: NeedsYouItem[] = [...sortedAsking];
  needsYou.push(...sessionlessCards);
  needsYou.push(...plansWaiting);
  needsYou.push(...deciding.sort(newest).map((row) => row.item));
  needsYou.push(...messages);
  const needsYouFiltered = needsYou.filter((item) => {
    if (item.kind !== "task") return true;
    const steps = stepRows.get(item.todo.id);
    if (!steps) return true;
    item.steps = steps.map(({ item }) => item);
    return steps.length > 0 || item.asks.length > 0 || taskAwaitsDecision(item.todo) ||
      heldDelivery(item.todo)?.unblock === "user" || WAITS_ON_YOU.has(item.status);
  });
  const running = [...open.sort(newest).map((row) => row.item), ...agentsRunning];
  const shelvedItems = shelved.sort(newest).map((row) => row.item);
  const runningRoots = trayTaskRoots([...running, ...shelvedItems], todos);
  return {
    needsYou: needsYouFiltered,
    verify: verify.sort(newest).map((row) => row.item),
    running,
    runningRoots,
    shelved: shelvedItems,
    parked: parked.sort(newest).map((row) => row.item),
    review: review.sort(newest).map((row) => row.item),
    // newest finished first; the same moment by id, so every client lists them in one order
    finished: finished.sort((a, b) => b.at - a.at || (a.todo.id < b.todo.id ? -1 : a.todo.id > b.todo.id ? 1 : 0)),
  };
}

/** Needs you's rows by conversation (#4314, docs/assistant/assistant.md "Background rounds"): review decisions
 *  follow their supervisor. Personal verifications are in Main's own group and their supervisor's tray. Rows
 *  showing a live Agent interaction follow their origin. This conversation's group comes
 *  first, then the others in the order their first row appears; the rows and their order within a group are as given,
 *  so the entry's count is unchanged. One group when every row is this conversation's. */
export function needsYouBySupervisor(items: readonly NeedsYouItem[], conversation: string, isMain = false): { supervisor: string; items: NeedsYouItem[] }[] {
  const groups = new Map<string, NeedsYouItem[]>([[conversation, []]]);
  for (const item of items) {
    let supervisor = conversation;
    if (item.kind === "task") {
      const { todo, asks } = item;
      const shown = !asks.length && !openAsk(todo) && !taskReviewDecisionAsk(todo) && item.steps?.[0] ? item.steps[0] : item;
      const target = shown.todo;
      if (!shown.asks.length && reviewState(target) === "user_check") {
        supervisor = isMain ? conversation : target.supervision?.supervisor || target.origin || conversation;
      } else {
        supervisor = (!shown.asks.length && openSupervisorNeedsUser(target) && target.supervision?.supervisor) || todo.origin || conversation;
      }
    } else if (item.kind === "plan") {
      supervisor = item.plan.conversation || conversation;
    }
    const group = groups.get(supervisor);
    if (group) group.push(item);
    else groups.set(supervisor, [item]);
  }
  return [...groups].map(([supervisor, rows]) => ({ supervisor, items: rows }));
}
