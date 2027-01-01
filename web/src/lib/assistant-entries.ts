import { needsAnswer } from "./format";
import { backgroundSupervisorTitle } from "./background-supervisor";
import { backgroundWork, taskBackgroundWork, type BackgroundWork } from "./background-work";
import { cardDismissed, cardFiled, cardSent, hasDeferredPlanTasks, startFailure, startInFlight, type FeedItem, type TaskPlan } from "./feed";
import { cardBucket, taskCardSlots, taskInConversation, todoBelongsToOtherDirection, type TaskCardMetadata } from "./task-cards";
import { decisionDismissed, linkedParkInteraction, reviewState, withoutParkInteraction } from "./supervision";
import { rolePipelineDockOwnsCount, rolePipelineNeedsOwner } from "./role-pipeline-attention";
import { isFinishedCleared } from "./finished-cleared";
import { finishedAt, hasActiveAgentWork, hubNeedsYou, hubNeedsYouSection, JUST_DONE_MS, openByView, ownerDeliveryApproval, ownerRequestElsewhere, quietOwnerRequestSupervisor, recheckDecision, supersededFailedStarts, triage } from "./todo-triage";
import { activeDecisionLater, activeSubtaskStatus, awaitsReview, decisionSuppressed, dockAgents, heldForBriefing, heldForSupervisor, isCancelled, isClosedForHistory, isSupersededFailedStart, makeSessionLookup, openAsk, projectedOwnerAction, readableTodoView, todoRank, todoStatus, withInteractionLookup, type SessionLookup, type Todo, type TodoStatus } from "./todos";
import { byTime } from "./times";
import { homeSessionKey, requestHome, sessionKey as pairKey, sessionRowKey } from "./child-sessions";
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
type NeedsYouTask = { kind: "task"; key: string; todo: Todo; status: TodoStatus; asks: Interaction[]; /** The pending cards when every one is `delegating` (a supervisor holds it, or the assistant looks at the question first): shown, never counted as asks. */ held?: Interaction[]; countsOpen: boolean; steps?: NeedsYouTask[]; decisionDeferred?: boolean; approvalElsewhere?: boolean };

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
  /** When true on the main conversation, omit tasks attributed to other directions from non-Needs-you trays
   *  (verify, running, shelved, parked, review, finished) while preserving escalated owner requests in Needs you. */
  excludeDirectionTasks?: boolean;
}

/** Task states that wait on the user: an agent asks, or its turn broke off on an error (a failed start is below). */
const WAITS_ON_YOU: ReadonlySet<TodoStatus> = new Set(["needs_you", "interrupted"]);

/** A wrapper for carried steps has no request of its own just because its view includes theirs. */
export function hasOwnWait(item: NeedsYouTask): boolean {
  if (item.asks.length) return true;
  if (item.approvalElsewhere) return false;
  if (ownerDeliveryApproval(item.todo)) return true;
  return !heldForBriefing(item.todo) && !recheckDecision(item.todo) && (taskAwaitsDecision(item.todo) || WAITS_ON_YOU.has(item.status) ||
    (!item.steps && item.todo.view?.reason === "owner_decides"));
}

/** A task's status when some of its Agents ask under another task (`own`: its status from its own Agents alone): it
 *  does not wait on the user for them, so a Needs you that only those bring is the task at work instead. */
function withNeeds(all: TodoStatus, own: TodoStatus): TodoStatus {
  return all === "needs_you" && own !== "needs_you" ? (own === "not_started" ? "working" : own) : all;
}

export function isClosedTodo(todo: Todo): boolean {
  return Boolean(todo.done_at) || todo.view?.section === "done" || isCancelled(todo);
}

/** Returns deduplicated IDs of unmet prerequisite to-dos blocking `todo`. */
export function unmetPrerequisiteIds(todo: Todo, byId: ReadonlyMap<string, Todo>): string[] {
  if (isClosedTodo(todo)) return [];
  const ids: string[] = [];
  const seen = new Set<string>();
  const strict = todo.prerequisite_blockers !== undefined || todo.waits_for !== undefined;
  const rawIds = todo.prerequisite_blockers ?? todo.after ?? todo.waits_for?.map((p) => p.id) ?? [];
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

export { decisionLaterKey, decisionRound } from "./todos";

/** A supervisor (`ask_escalate`) or the assistant (`agents.delegate`) explicitly passed this card to the owner with
 *  context (`server/internal/assistant/ask_route.go` `ringAsks`). */
export function hasEscalationContext(ix: Pick<Interaction, "delegate">): boolean {
  return Boolean(ix.delegate && Object.values(ix.delegate).some((v) => typeof v === "string" && v.trim()));
}

/** Current cards only its user can answer, or explicitly escalated to them (`ask_escalate`, non-delegating with
 *  `delegate` context). Unescalated Agent plan/permission approvals and terminal dialogs, and cards still held by a
 *  supervisor (`delegating`), stay out. */
export function directUserInteraction(ix: Interaction): boolean {
  return needsAnswer(ix) && !ix.delegating && (
    // An unattributed, non-mirror card has no asking session and is owned by the person at the hub.
    (!ix.session_id && !ix.mirror_of) ||
    ix.kind === "question" ||
    ix.kind === "elicitation" ||
    (ix.kind === "permission" && (
      ix.owner_proposal === true ||
      ix.detachable === true ||
      Boolean(ix.decision_class?.trim()) ||
      ix.outward_write === true ||
      ix.secret === true ||
      Boolean(ix.fields?.length)
    )) ||
    hasEscalationContext(ix)
  );
}

/** These tasks by id, and the first open one that lists each Agent. The sidebar routes every conversation against all
 *  loaded tasks, so it builds this once for them. */
export function taskHomes(todos: readonly Todo[], interactions: readonly Interaction[]) {
  const byId = new Map(todos.map((td) => [td.id, td]));
  const byAgent = new Map<string, string>();
  for (const todo of todos) {
    if (todo.done_at) continue;
    const linked = linkedParkInteraction(todo, interactions);
    for (const a of todo.agents ?? []) {
      if (a.released_at && !(linked && a.machine_id === linked.machine_id && a.session_id === linked.session_id)) continue;
      const k = pairKey(a.machine_id, a.session_id);
      if (!byAgent.has(k)) byAgent.set(k, todo.id);
    }
  }
  return { byId, byAgent };
}

/** A request's task home is shared by Needs you and the decision pager. `todos`: the conversation's tasks; `all`: the
 *  homes of every loaded one, for Agents these tasks do not list and to tell whether a session's tied task has ended. */
export function taskRequestRouting(todos: readonly Todo[], interactions: readonly Interaction[], lookup: SessionLookup, conversation: string, conversationMachine?: string, all = taskHomes(todos, interactions)) {
  const activeAgents = (todo: Todo) => (todo.done_at ? [] : (todo.agents ?? []).filter((a) => !a.released_at));
  // One home per request (docs/design/DESIGN_SYSTEM.md 4.8): an Agent several of these tasks list asks under one of them,
  // the task the hub ties its session to (`todo`), else the first that lists it. The others neither repeat its cards nor
  // wait on the user for them; they are in progress.
  // A conversation can itself be the Agent of another conversation's task (a task conversation). Its workers' requests
  // still belong to its own tasks, so only an Agent these tasks list takes the requests folded under it.
  const { byId: tasksById, byAgent: parents } = taskHomes(todos, interactions);
  const listedBy = (k: string) => parents.get(k) ?? all.byAgent.get(k);
  const homeOf = (mid: string, sid: string): string | undefined => {
    const tied = lookup(mid, sid)?.todo?.id?.trim();
    if (tied) {
      const tiedTodo = all.byId.get(tied);
      if (!tiedTodo || !isClosedTodo(tiedTodo)) return tied;
    }
    return listedBy(pairKey(mid, sid));
  };
  const asksOf = new Map<string, Interaction[]>();
  const asksByKey = new Map<string, Interaction[]>();
  const formerFolds = new Set<string>();
  const conversationKey = conversationMachine ? pairKey(conversationMachine, conversation) : undefined;
  for (const ix of [...interactions].sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id))) {
    // Child requests follow their parent Agent. A task Agent's own request can fold directly under
    // the supervising conversation and still belongs to the task that lists that Agent.
    const home = homeSessionKey(ix);
    const origin = pairKey(ix.machine_id, ix.session_id);
    const foldedUnderConversation = conversationKey !== undefined
      ? home === conversationKey && origin !== conversationKey
      : requestHome(ix) === conversation && origin !== home;
    const taskId = ix.folded_under && !parents.has(home) && homeOf(ix.machine_id, ix.session_id);
    const task = taskId ? tasksById.get(taskId) : undefined;
    // A handback can leave the worker folded under a former supervisor other than the task's origin.
    // Only an active binding can move an ordinary card. Independent requests keep their own fold.
    const supervisor = task && sameManager(task.manager, ix.manager) && !ix.delegating && !directUserInteraction(ix) &&
      ix.folded_as !== "side" && !ix.folded_side &&
      task.agents?.some((a) => !a.released_at && a.machine_id === ix.machine_id && a.session_id === ix.session_id)
      ? quietOwnerRequestSupervisor(task) : undefined;
    if (task && supervisor && supervisor !== conversation && foldedUnderConversation) formerFolds.add(task.id);
    const toSupervisor = supervisor === conversation && ix.folded_under !== conversation;
    const key = (foldedUnderConversation || toSupervisor) && !parents.has(home) && listedBy(origin) ? origin : home;
    asksByKey.set(key, [...(asksByKey.get(key) ?? []), ix]);
    // Public/display map keyed as before for callers that name a request home in text form.
    const displayKey = key === origin ? `${ix.machine_id}/${ix.session_id}` : homeKey(ix);
    asksOf.set(displayKey, [...(asksOf.get(displayKey) ?? []), ix]);
  }
  function requestsFor(sourceTodo: Todo) {
    const candidate = linkedParkInteraction(sourceTodo, interactions);
    const linkedHome = candidate ? homeOf(candidate.machine_id, candidate.session_id) : undefined;
    const todo = linkedHome !== undefined && linkedHome !== sourceTodo.id ? withoutParkInteraction(sourceTodo) : sourceTodo;
    const active = activeAgents(todo);
    const own = active.filter((a) => homeOf(a.machine_id, a.session_id) === todo.id);
    const linked = linkedParkInteraction(todo, interactions);
    // a card the task's supervising conversation holds (delegating) is that conversation's until it passes it up
    const routed = own.flatMap((a) => asksByKey.get(pairKey(a.machine_id, a.session_id)) ?? []);
    const ownAsks = routed.filter((ix) => !ix.delegating);
    const asks = linked && !ownAsks.some((ix) => ix.id === linked.id) ?
      [...ownAsks, linked].sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id)) : ownAsks;
    return { todo, active, own, linked, routed, ownAsks, asks };
  }
  return { asksOf, asksByKey, requestsFor, homeOf, formerFold: (todo: Todo) => formerFolds.has(todo.id) };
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

export function isRunningItemActive(item: RunningItem, lookup: SessionLookup, plans: Record<string, TaskPlan>): boolean {
  if (item.kind === "agent" || item.activity) return true;
  const t = item.todo;
  if (runsLive(t, item.status, lookup) || hasActiveAgentWork(t, lookup) || t.view?.phase === "working" || t.phase === "working" || t.view?.reason === "starting" || t.start_waiting) return !isClosedTodo(t);
  const r = reviewState(t);
  return !isClosedTodo(t) && !t.view && (!r || r === "rework") && t.wait == null && !startFailure(t, plans) && startInFlight(t, plans);
}

/** The tray renders one level of steps. Attach each request to its highest visible open carrier, even across
 *  conversations, so an intermediate step never hides a grandchild's approval. */
export interface VisibleWaitingParentOptions {
  /** Also treat a step projected into the Can wait section as a waiting step for parent-carried reconciliation. */
  includeCanWait?: boolean;
}

export function visibleWaitingParent(step: Todo, slotIds: ReadonlySet<string | undefined>, byTodo: ReadonlyMap<string, Todo>, open: ReturnType<typeof openByView>, canCarry: (parent: Todo) => boolean, options: VisibleWaitingParentOptions = {}): string | undefined {
  if (!step.part_of || step.id.startsWith("todo_od_") || isClosedForHistory(step)) return;
  const projected = hubNeedsYouSection(step);
  const canWait = options.includeCanWait === true && readableTodoView(step.view)?.section === "can_wait";
  const waits = canWait || (projected !== false && (taskAwaitsDecision(step) || (projected === true && !!step.view)));
  if (!waits && !ownerDeliveryApproval(step)) return;
  const seen = new Set([step.id]);
  let root: string | undefined;
  let id: string | undefined = step.part_of;
  while (id && open(id)) {
    if (seen.has(id)) return;
    seen.add(id);
    const parent = byTodo.get(id);
    if (!parent) break;
    const carries = (!parent.view || parent.view.steps) && hubNeedsYou(parent, open);
    if (slotIds.has(id) && canCarry(parent) && (carries || ownerDeliveryApproval(parent))) root = id;
    if (id.startsWith("todo_od_")) break;
    id = parent.part_of;
  }
  return root;
}

/** The to-dos a conversation's own records name: its plans' tasks, the hub's task cards for it and its feed's task
 *  items. A Core summary row, which carries no origin, counts as handed out here when one of them names it. */
export function conversationHandedOutIds(conversation: string, cards: readonly TaskCardMetadata[], feed: readonly FeedItem[], plans: Record<string, TaskPlan>): Set<string> {
  const ids = new Set<string>();
  for (const card of cards) if (card.todo_id) ids.add(card.todo_id);
  for (const item of feed) if (item.ref && (item.kind === "task" || item.kind === "receipt" || item.kind === "review" || item.kind === "report")) ids.add(item.ref);
  for (const plan of Object.values(plans)) {
    if (plan.conversation !== conversation) continue;
    for (const task of plan.tasks) if (task.todo_id) ids.add(task.todo_id);
  }
  return ids;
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
  const liveLookup = input.lookup ?? makeSessionLookup(sessions);
  const lookup = withInteractionLookup(liveLookup, interactions, input.deferred);
  const conversationMachine = input.conversationMachine ?? sessions.find((session) => session.session_id === conversation)?.machine_id;
  const isMain = !!main && main === conversation;
  const excludeDirections = isMain && Boolean(input.excludeDirectionTasks);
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
  const handedOut = conversationHandedOutIds(conversation, input.cards ?? [], feed, plans);
  const openOf = openByView(todos);
  // The hub counts the parent once. Include its waiting steps even if a different conversation dispatched them.
  const carried = new Map<string, RankedTask[]>();
  const stepRows = new Map<string, RankedTask[]>();
  const slotIds = new Set(slots.map((card) => card.todo_id));
  const canCarry = (todo: Todo) => !ownerRequestElsewhere(todo, conversation, isMain) &&
    (!heldForBriefing(todo) || ownerDeliveryApproval(todo));
  for (const step of todos) {
    const parentId = visibleWaitingParent(step, slotIds, byTodo, openOf, canCarry);
    if (!parentId) continue;
    const rows = stepRows.get(parentId) ?? [];
    stepRows.set(parentId, rows);
    carried.set(step.id, rows);
    if (!slotIds.has(step.id)) {
      slots.push({ id: `task:${step.id}`, todo_id: step.id, at: step.created_at, updated_at: step.updated_at, state: "not_started" });
    }
  }
  const { asksByKey, requestsFor, formerFold } = taskRequestRouting(slots.flatMap((card) => {
    const todo = card.todo_id ? byTodo.get(card.todo_id) : undefined;
    return todo ? [todo] : [];
  }), interactions, lookup, conversation, conversationMachine, taskHomes(todos, interactions));
  for (const card of slots) {
    const sourceTodo = card.todo_id ? byTodo.get(card.todo_id) : undefined;
    // a plan task with no to-do yet is its plan's row (below); a to-do the hub no longer sends is finished
    if (!sourceTodo) continue;
    const { todo, active, own, linked, routed, ownAsks, asks: routedAsks } = requestsFor(sourceTodo);
    // what the task waits on the user for is its own Agents' (an Agent another task holds asks there)
    let status = own.length < active.length ? withNeeds(entryStatus(todo, lookup, plans), todoStatus({ ...todo, agents: own }, lookup)) : entryStatus(todo, lookup, plans);
    if (status === "not_started" && !todo.done_at) {
      const rolled = activeSubtaskStatus(todo.id, todos, lookup);
      if (rolled) status = rolled;
    }
    // Live direct cards and progress keep their place when an owner's request moves or waits for the briefing.
    // Main also lists reviews that have no answerable ask or Agent card.
    const mainReviewOnly = isMain && !routedAsks.length && !openAsk(todo) && !ownerDeliveryApproval(todo);
    const approvalElsewhere = formerFold(todo) || (!mainReviewOnly && ownerRequestElsewhere(todo, conversation, isMain));
    const deliveryApproval = !approvalElsewhere && ownerDeliveryApproval(todo);
    const briefingHeld = heldForBriefing(todo);
    const asks = approvalElsewhere || briefingHeld || recheckDecision(todo) ? routedAsks.filter(directUserInteraction) : routedAsks;
    if (briefingHeld && !asks.length && !deliveryApproval && !runsLive(todo, status, lookup)) {
      for (const agent of active) folded.add(pairKey(agent.machine_id, agent.session_id));
      if (linked) folded.add(pairKey(linked.machine_id, linked.session_id));
      continue;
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
    const waits = briefingHeld ? false : status === "failed"
      ? bucket === "open" && !supervised
      : !todo.done_at && WAITS_ON_YOU.has(status) && !supervisedInterrupted && !held;
    const decision = taskAwaitsDecision(todo) && !briefingHeld;
    const unfinishedElsewhere = approvalElsewhere && (routedAsks.length > 0 || runsLive(todo, entryStatus(todo, liveLookup, plans), liveLookup));
    const userCheck = !unfinishedElsewhere && !briefingHeld && !todo.done_at && reviewState(todo) === "user_check";
    // The global badge skips quiet tasks. Explicit reviews can still ask the owner in the conversation tray. A quiet
    // user_check the hub itself still lists as needs_you (reason verify) is un-quieted here so that authoritative view
    // is honored — this also covers an older hub during rolling upgrade. With #15680's projection the hub instead sends
    // a non-needs_you view for user_check, so `hub` is false below and it falls through to the calm To verify layer.
    const supervisesHere = todo.supervision?.supervisor === conversation;
    // A quiet task handed to another supervisor belongs to that supervisor, not to its origin or direction (#34324).
    const supervisedElsewhere = Boolean(todo.supervision?.supervisor && !supervisesHere);
    const ownsHere = isMain || supervisesHere || (!supervisedElsewhere && taskInConversation(todo, conversation));
    const ownerActionDeferred = decisionSuppressed(todo, lookup);
    const hubNeedsYouHere = hubNeedsYouSection(todo) === true;
    const quietOwnerDecision = !ownerActionDeferred && (
      reviewState(todo) === "user_check" ||
      openSupervisorNeedsUser(todo) ||
      (hubNeedsYouHere && (decision || todo.view?.reason === "owner_decides"))
    );
    const quietOwnerAskHere = Boolean(todo.quiet && ownsHere && quietOwnerDecision);
    // The hub's view decides when there is one, so this tray, the To-dos badge and the hub's needs_you agree.
    const hub = !briefingHeld && hubNeedsYou(quietOwnerAskHere ? { ...todo, quiet: false } : todo, (id) => carried.has(todo.id) && openOf(id));
    const item: NeedsYouTask = { kind: "task", key, todo, status, asks, countsOpen,
      ...(held && !asks.length && { held: routed }),
      ...(approvalElsewhere && { approvalElsewhere: true }),
      ...(ownerActionDeferred && { decisionDeferred: true }) };
    // Only the review decision is hidden; a live Agent question still has its home.
    // A user_check round follows the same Later/Dismiss rules as a decision. Its parent may still carry live
    // confirmation steps, so hiding the verification must not hide those independently actionable steps.
    const hiddenDecision = !deliveryApproval && (recheckDecision(todo) ||
      (status !== "needs_you" && ownerActionDeferred && (decision || userCheck || (held && projectedOwnerAction(todo) === "decision"))));
    // A cardless role_pipeline owner action is one owner request on its scope surface (U8-CONSERVATION): it stays
    // listed and counted once here, never twice when a live card already represents the task, and a dock-owned
    // pipeline (no scope home) is counted on the dock instead (U8-PIPELINE-ONCE).
    const pipelineOwner = !approvalElsewhere && !briefingHeld && !todo.quiet && !isClosedForHistory(todo) &&
      !ownerActionDeferred && !isSuperseded && rolePipelineNeedsOwner(todo) &&
      !rolePipelineDockOwnsCount(todo, asks.some(directUserInteraction));
    const parentSteps = !approvalElsewhere && carried.get(todo.id);
    const excludeDirection = excludeDirections && todoBelongsToOtherDirection(todo, main!);
    if (parentSteps) {
      // The hub can project an owner decision before the detailed ask reaches the client.
      if (asks.length || (!hiddenDecision && (waits || decision || deliveryApproval || userCheck ||
        (!briefingHeld && hubNeedsYouHere && todo.view?.reason === "owner_decides")))) {
        parentSteps.push({ item, rank: todoRank(todo, status), at: card.at });
      }
    } else if (asks.length && !isClosedForHistory(todo)) {
      asking.push(item);
      if (approvalElsewhere && !excludeDirection) {
        const liveStatus = entryStatus(todo, liveLookup, plans);
        if (runsLive(todo, liveStatus, liveLookup)) {
          open.push({ item: { kind: "task", key, card, todo, status: liveStatus, activity: taskBackgroundWork(todo, liveLookup), countsOpen }, rank: todoRank(todo, liveStatus), at: card.at });
        }
      }
    } else if (!approvalElsewhere && (deliveryApproval || pipelineOwner || (hub ?? (waits || decision)))) {
      if (!hiddenDecision || (recheckDecision(todo) && stepRows.has(todo.id))) {
        deciding.push({ item, rank: todoRank(todo, status), at: card.at });
      }
    } else if (excludeDirection) {
      // Display-only filter: omit tasks owned by resident directions from Main's non-Needs-you trays while keeping
      // their active Agents folded below so they never surface as standalone dock Agents.
    }
    // Completed tasks awaiting optional owner verification (`user_check`) sit in their own calm To verify entry rather
    // than inflating urgent red Needs you or disappearing into In progress.
    else if (userCheck && !ownerActionDeferred) verify.push({ item: { kind: "task", key, todo, status, asks, countsOpen }, rank: todoRank(todo, status), at: card.at });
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
      // a Core summary row carries no origin: one this conversation's own plan, card or feed names was handed out here
      const handed = todo.origin || (todo.phase !== undefined && handedOut.has(todo.id));
      if ((tr.section === "just_done" || tr.section === "done") && status !== "failed" && !isSuperseded && handed && ended > 0 && now - ended < JUST_DONE_MS &&
        !isFinishedCleared(input.clearedFinished, todo.id, ended)) {
        // Closed and accepted work is already Done on the To-dos page (#5732); Finished has its own unseen marker.
        finished.push({ kind: "task", key, card, todo, status, fresh: Number.isNaN(seenAt) || seenAt < ended, at: ended });
      }
      continue;
    }
    for (const agent of active) folded.add(pairKey(agent.machine_id, agent.session_id));
    if (linked) folded.add(pairKey(linked.machine_id, linked.session_id));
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
    const pair = pairKey(session.machine_id, session.session_id);
    if (folded.has(pair) || session.session_id === backgroundSupervisor) continue;
    const key = sessionRowKey(session.machine_id, session.session_id, "agent:");
    const agentAsks = asksByKey.get(pair) ?? [];
    const userAsks = agentAsks.filter((ix) => !ix.delegating);
    if (state === "needs_you" && (agentAsks.length === 0 || userAsks.length > 0)) {
      agentsAsking.push({ kind: "agent", key, session, asks: userAsks });
    } else {
      agentsRunning.push({ kind: "agent", key, session, activity: backgroundWork(session) });
    }
  }
  if (isMain && backgroundSupervisor && backgroundSupervisor !== conversation) {
    for (const [pair, pending] of asksByKey) {
      if (folded.has(pair)) continue;
      const asks = pending.filter((ix) => !ix.delegating && ix.session_id === backgroundSupervisor && pairKey(ix.machine_id, ix.session_id) === pair);
      const first = asks[0];
      if (!first) continue;
      const { machine_id, session_id, manager, cwd } = first;
      const found = lookup(machine_id, session_id);
      const session: Session = found ? { ...found, assistant: true } : {
        machine_id, session_id, manager, assistant: true, title: backgroundSupervisorTitle(),
        cwd: cwd ?? "", state: "needs_you", status: "blocked",
      };
      agentsAsking.push({ kind: "agent", key: sessionRowKey(machine_id, session_id, "agent:"), session, asks });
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
    return steps.length > 0 || hasOwnWait(item);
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
