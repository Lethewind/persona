// Unified per-conversation subtask status for the web sidebar.
// Reconciles the hub's direction tree, loaded to-dos, live session states, pending interactions,
// and plans into one deterministic rollup per conversation (without per-row requests or polling):
//   needs_you > running > starting > queued > idle
// Dispatched tasks entering startup surface immediately as `starting` (hollow ring + count),
// while in-progress tasks queued on an execution slot or unmet internal prerequisites stay counted
// alongside running/starting (matching the Progress tray's `runningCount`), and parked, externally
// waiting, review, shelved, finished, or untouched manual to-dos stay quiet.
import { t } from "../i18n";
import { decisionLaterKey, directUserInteraction, entryStatus, isInternalPrerequisiteHandoff, taskAwaitsDecision, taskHomes, taskRequestRouting, unmetPrerequisiteIds, visibleWaitingParent } from "./assistant-entries";
import type { ConversationTray } from "./conversation-tray-wire";
import type { LeaderCounts } from "./direction-names";
import { directionExecuting, directionTreeReadState, hasConversationHomes, leaderDirections, secretaryDirection, taskAgents, type Direction, type DirectionAgent, type DirectionTask, type DirectionTree } from "./direction-tree";
import { hasDeferredPlanTasks, startFailure, startInFlight, type FeedItem, type TaskPlan } from "./feed";
import { taskCardSlots, taskInConversation, type TaskCardMetadata } from "./task-cards";
import { foldedState, homeSessionKey, requestHome, sessionKey } from "./child-sessions";
import { backgroundWaiting, needsAnswer } from "./format";
import { sameManager } from "./manager-choice";
import type { AnsweredCard } from "./store";
import { decisionDismissed, reviewState } from "./supervision";
import { hubNeedsYou, hubNeedsYouSection, openByView, ownerDeliveryApproval, ownerRequestElsewhere, quietOwnerRequestSupervisor, recheckDecision, supersededFailedStarts, todoBucket } from "./todo-triage";
import { activeDecisionLater, activeSubtaskStatus, decisionSuppressed, failedToStart, heldForBriefing, isCancelled, isClosedForHistory, isSupersededFailedStart, makeSessionLookup, openAsk, projectedOwnerAction, readableTodoView, todoStatus, withInteractionLookup, type SessionLookup, type Todo, type TodoStatus } from "./todos";
import { rolePipelineDockOwnsCount, rolePipelineNeedsOwner } from "./role-pipeline-attention";
import { CORE_TASK_PHASES } from "./task-core-wire";
import type { AgentState, Interaction, Session } from "./types";

export type ConversationSubtaskPhase = "needs_you" | "running" | "starting" | "queued" | "idle";
export type ActiveSubtaskPhase = Exclude<ConversationSubtaskPhase, "idle">;

export interface ConversationSubtaskItem {
  key: string;
  title: string;
  phase: ActiveSubtaskPhase;
  detail?: string;
}

export interface ConversationSubtaskStatus {
  /** Highest-priority active phase: needs_you > running > starting > queued > idle. */
  phase: ConversationSubtaskPhase;
  /** Open subtasks/requests awaiting the owner's attention. */
  needsYou: number;
  /** Active subtasks/sessions currently executing. */
  running: number;
  /** Whether the direction has an active running signal even when `phase` is masked by `needs_you`. */
  nodeRunning?: boolean;
  /** Dispatched subtasks currently starting their agent (not yet working). */
  starting: number;
  /** In-progress subtasks queued on an execution slot or waiting on unmet internal prerequisites. */
  queued: number;
  /** Badge count: needsYou when phase === "needs_you", else running + starting + queued when active, else 0. */
  activeCount: number;
  /** Completed tasks awaiting optional owner verification (`user_check`), kept calm and separate. */
  userCheck: number;
  /** The tree's verification count includes these tasks with a distinct delivery approval. */
  deliveryChecks?: number;
  /** Open owner decisions held for the briefing (Can wait): listed low-emphasis, never counted in needsYou (U8). */
  deferred: number;
  /** The deferred decisions, for the low-emphasis badge's hover/focus preview. */
  deferredItems: readonly { key: string; title: string }[];
  /** Active subtask breakdown ordered by priority (needs_you -> running -> starting -> queued) for hover/focus details. */
  items: readonly ConversationSubtaskItem[];
}

export function treeDeliveryChecks(tasks: readonly DirectionTask[], todos: ReadonlyMap<string, Todo>): number {
  return tasks.filter((task) => {
    if (task.state !== "review") return false;
    const todo = todos.get(task.id);
    return todo && reviewState(todo) === "user_check" && ownerDeliveryApproval(todo);
  }).length;
}

export interface ConversationSubtaskInput {
  directionTree?: DirectionTree | null;
  /** Ordinary-conversation homes enabled for this sidebar view (`conversationDirections(unifiedTree)`). */
  conversationNodes?: readonly Direction[];
  todos?: readonly Todo[];
  sessions?: readonly Session[];
  interactions?: readonly Interaction[];
  plans?: Record<string, TaskPlan>;
  trays?: Record<string, ConversationTray>;
  deferred?: Record<string, unknown>;
  lookup?: SessionLookup;
  settledTreeAgents?: ReadonlySet<DirectionAgent>;
  /** Non-main conversation IDs eligible to own sidebar rows in the current assistant scope. */
  knownConversationIds?: ReadonlySet<string>;
  mainId?: string;
  backgroundSupervisor?: string;
  manager?: string;
  now?: number;
}

const WAITS_ON_YOU: ReadonlySet<TodoStatus> = new Set(["needs_you", "interrupted"]);
const PHASE_RANK: Record<ActiveSubtaskPhase, number> = { needs_you: 0, running: 1, starting: 2, queued: 3 };
const LEADER_REF_RE = /^[^/\s]+\/[^/\s]+$/;
const startingDetail = () => t("assistant-tasks.starting_agent");
const taskResult = (phase: ActiveSubtaskPhase | null, userCheck: boolean, detail?: string) =>
  ({ phase, userCheck, ...(detail ? { detail } : {}) });

const planTaskQueued = (todo: Todo, plans: Record<string, TaskPlan>) =>
  (todo.plan_id ? [plans[todo.plan_id]] : Object.values(plans)).some((p) =>
    p?.state === "started" && p.tasks.some((tk) =>
      tk.todo_id === todo.id && !tk.error && tk.queue && !tk.queue.claimed && Boolean(tk.queue.reason?.trim() || tk.queue.key?.trim())));

interface DirectionAgentState {
  state?: string;
  background_waiting?: boolean;
}

const treeAgentWorks = (row: DirectionAgentState) => row.state === "working" && !row.background_waiting;

const hasWorkingTreeAgent = (agents: readonly DirectionAgent[] | undefined): boolean =>
  Boolean(agents?.some((a) => treeAgentWorks(a) || hasWorkingTreeAgent(a.children)));

const hasActiveBackgroundWork = (s: Session): boolean => {
  const childrenWorking = (s.children?.working ?? 0) > 0;
  const runningSubagents = (s.running_subagents ?? 0) > 0;
  const runningWorkflows = (s.running_workflows ?? 0) > 0;
  const retainedDetails = Boolean(
    s.subagents?.some((a) => a.running) || s.workflows?.some((w) => w.running),
  );
  if (typeof s.waiting !== "boolean") {
    return childrenWorking || runningSubagents || runningWorkflows || retainedDetails;
  }
  // New compact summaries always include background_tasks_count, including zero. Their scalar agent/workflow counts
  // win over stale arrays retained from an earlier complete row.
  if (s.background_tasks_count !== undefined) {
    return childrenWorking || runningSubagents || runningWorkflows;
  }
  // Older summaries omit the independent counters. background_count is a generic active-work total, and retained
  // detail arrays may still be valid; fail closed during rolling upgrades instead of treating omitted fields as zero.
  return childrenWorking || runningSubagents || runningWorkflows ||
    (s.background_count ?? 0) > 0 || retainedDetails;
};

export const isPureBackgroundWait = (s: Session): boolean => backgroundWaiting(s) && !hasActiveBackgroundWork(s);

const sessionWorks = (s: Session, working: boolean) =>
  ((working || s.background_working === true) && !backgroundWaiting(s)) || hasActiveBackgroundWork(s);

const agentWorks = (a: { machine_id: string; session_id: string } & DirectionAgentState, lookup: SessionLookup, tree = false) => {
  const s = lookup(a.machine_id, a.session_id);
  return s ? sessionWorks(s, !s.starting && foldedState(s) === "working") : tree && treeAgentWorks(a);
};

const activeAgentsOf = (todo: Todo | undefined, treeTask: DirectionTask | undefined) => [
  ...(todo?.agents ?? []).filter((a) => !a.released_at && !a.start_error),
  ...(treeTask ? taskAgents(treeTask) : []),
];

function onlyBackgroundWaiting(todo: Todo | undefined, treeTask: DirectionTask | undefined, lookup: SessionLookup): boolean {
  if ((todo?.child_summary?.working ?? 0) > 0) return false;
  let sawWait = false;
  for (const a of activeAgentsOf(todo, treeTask)) {
    const s = lookup(a.machine_id, a.session_id);
    if (!s) {
      const row = a as DirectionAgent;
      if (treeAgentWorks(row)) return false;
      if (row.background_waiting) sawWait = true;
    } else if (s.starting || hasActiveBackgroundWork(s)) return false;
    else if (backgroundWaiting(s)) sawWait = true;
    else if (s.background_working || foldedState(s) === "working") return false;
  }
  return sawWait;
}

const hasLiveWorkingAgent = (todo: Todo | undefined, treeTask: DirectionTask | undefined, lookup: SessionLookup) =>
  (todo?.child_summary?.working ?? 0) > 0 ||
  (todo?.agents ?? []).some((a) => !a.released_at && !a.start_error && agentWorks(a, lookup)) ||
  Boolean(treeTask && taskAgents(treeTask).some((a) => agentWorks(a, lookup, true)));

const hasLiveStartingAgent = (todo: Todo | undefined, treeTask: DirectionTask | undefined, lookup: SessionLookup) =>
  activeAgentsOf(todo, treeTask).some((a) => lookup(a.machine_id, a.session_id)?.starting);

const isClosedTodo = (todo: Todo) =>
  Boolean(todo.done_at) || todo.view?.section === "done" || todo.view?.phase === "done" || isCancelled(todo);

/** A failed start whose task closed on launch under a supervisor: the supervisor's to retry or remedy, never the
 *  owner's request (U8-P1-1). A stale direction tree count must not keep it on a needs-you surface. */
export const isSupervisedClosedFailedStart = (todo: Todo) =>
  Boolean(todo.supervision?.supervisor && todo.done_at) && failedToStart(todo);

/** Whether the request is decided or suppressed, so a stale direction-tree count may not keep it listed or counted:
 *  closed or superseded, dismissed or deferred, held for briefing or Can wait, parked, quiet, or a supervised closed
 *  failed start. An unsupervised failed start stays the owner's actionable request unless it was cancelled or closed. */
export function isSuppressedOwnerRequest(todo: Todo): boolean {
  const v = todo.view;
  if (isSupersededFailedStart(todo) || isCancelled(todo) || isClosedForHistory(todo) ||
    (todo.phase === "done" && v?.reason !== "failed_start") || todo.phase === "cancelled" ||
    v?.section === "done" || v?.phase === "done" || v?.reason === "canceled") return true;
  if (failedToStart(todo) && !todo.supervision?.supervisor && !todo.quiet) return false;
  return isClosedTodo(todo) || decisionDismissed(todo) || !!activeDecisionLater(todo) || heldForBriefing(todo) ||
    !!(v && (v.section === "can_wait" || v.section === "waiting")) ||
    todo.supervision?.state === "parked" ||
    ((recheckDecision(todo) || !!todo.quiet) && !ownerDeliveryApproval(todo)) ||
    isSupervisedClosedFailedStart(todo);
}

/** A named tree row can already represent its Agent's request, independently of the task's Core phase. */
export function treeTaskAgentRequest(
  task: DirectionTask | undefined,
  directAgents: ReadonlySet<string>,
  settledTreeAgents?: ReadonlySet<DirectionAgent>,
  foldedElsewhere?: ReadonlySet<string>,
  agentTaskOwner?: (mid: string, sid: string) => string | undefined,
): "live" | "recorded" | "superseded" | undefined {
  if (task?.state !== "needs_you") return undefined;
  const agents = taskAgents(task);
  const ownedElsewhere = (agent: DirectionAgent) => {
    const owner = agentTaskOwner?.(agent.machine_id, agent.session_id);
    return owner !== undefined && owner !== task.id;
  };
  if (agents.some((agent) => !ownedElsewhere(agent) && directAgents.has(sessionKey(agent.machine_id, agent.session_id)))) return "live";
  const recorded = agents.filter((agent) => agent.state === "needs_you");
  if (!recorded.length) return undefined;
  return recorded.some((agent) => !ownedElsewhere(agent) && !settledTreeAgents?.has(agent) &&
    !foldedElsewhere?.has(sessionKey(agent.machine_id, agent.session_id))) ? "recorded" : "superseded";
}

function treeCardAgent(ix: Interaction, conversation: string): string {
  // When a worker's card folds directly into this conversation, its task can carry it here.
  return requestHome(ix) === conversation ? sessionKey(ix.machine_id, ix.session_id) : homeSessionKey(ix);
}

type WaitSettlement = 1 | 2 | 3; // answer | stopped | resumed
type ObservedAgentWait = [phase: AgentState | undefined, b?: WaitSettlement, mode?: number, gen?: number];
type CardIdentity = [id: string, createdAt: string | undefined];
type UnansweredCard = [id: string, createdAt: string | undefined, at: number];
type WaitEvidence = [mode: number, at: number, signed: number, targets?: ReadonlySet<number>];
type PendingWithdrawal = [mode: number, at: number, sent: number];
type AgentWork = [
  mid: string,
  sid: string,
  phase: AgentState | undefined,
  armed: boolean,
  cards: Map<string, CardIdentity>,
  unanswered?: UnansweredCard,
  pending?: PendingWithdrawal,
];

const isPlaceholderIdle = (td: Todo) => !td.view && td.phase === "idle" && td.idle?.reason === "not_started";
const isDirectCard = (ix: Interaction) => directUserInteraction(ix) && !ix.mirror_of;
const cardKey = (id: string, createdAt: string | undefined) => `${id}\0${createdAt}`;

/** A live session's transition can settle a recorded wait. A tree read clearing it ends that occurrence. */
export function createDirectionAgentWaitObserver() {
  let previous = new Map<string, ObservedAgentWait>();
  let settled: ReadonlySet<DirectionAgent> = new Set();
  const work = new Map<string, AgentWork>();
  const ended = new Map<string, WaitEvidence>();
  let emptyTreeActive = false;
  return (
    tree: DirectionTree | null | undefined,
    lookup: SessionLookup,
    answered: Readonly<Record<string, AnsweredCard>> = {},
    connected = true,
    pending?: readonly Interaction[],
  ) => {
    const [mode, sentGen, appliedGen, , pendingReads] = directionTreeReadState();
    const treePending = pendingReads.size > 0;
    const gen = sentGen || 1;
    const endsCreated = new Set<string>();
    const hasPendingTarget = (targets: ReadonlySet<number>) => {
      for (const seq of targets) if (pendingReads.has(seq)) return true;
      return false;
    };
    const recordEnd = (key: string, signed: number) => {
      ended.set(key, [mode, appliedGen, signed, treePending ? new Set(pendingReads) : undefined]);
      endsCreated.add(key);
    };
    const isAnswered = (id: string, createdAt: string | undefined, mid: string, sid: string) => {
      const answer = answered[id];
      return Boolean(answer && !answer.handedBack && answer.ix.created_at === createdAt &&
        answer.ix.machine_id === mid && answer.ix.session_id === sid);
    };
    const nodes = [...(tree?.directions ?? []), ...(tree?.conversations ?? [])];
    const failedRead = tree === null;
    const validEmpty = tree != null && nodes.length === 0;
    const reestablished = validEmpty && !emptyTreeActive;
    const prevWork = reestablished ? new Map(work) : undefined;
    if (reestablished) {
      // A legitimate empty snapshot drops evidence tied to the previous tree, and only carries forward unbroken
      // armed card observations for still-present workers.
      work.clear();
      ended.clear();
      previous.clear();
    }
    emptyTreeActive = validEmpty;
    const pendingCards = lookup.pendingCards;
    const cardsKnown = !!pendingCards;
    const refs = new Map<string, [string, string]>();
    for (const [key, item] of work) refs.set(key, [item[0], item[1]]);
    if (pending) for (const ix of pending) if (isDirectCard(ix)) {
      refs.set(sessionKey(ix.machine_id, ix.session_id), [ix.machine_id, ix.session_id]);
    }
    const rows: [Direction, DirectionTask, DirectionAgent][] = [];
    const rowKeys = new Set<string>();
    for (const node of nodes) for (const task of node.tasks ?? []) if (task.state === "needs_you") {
      for (const agent of taskAgents(task)) if (agent.state === "needs_you") {
        const key = sessionKey(agent.machine_id, agent.session_id);
        refs.set(key, [agent.machine_id, agent.session_id]);
        rowKeys.add(key);
        rows.push([node, task, agent]);
      }
    }

    // Validate previously recorded evidence against current mode and read sequence BEFORE consuming or updating.
    for (const [key, end] of ended) {
      if (end[0] !== mode || (end[3]
        ? (appliedGen > end[1] ? !end[3].has(appliedGen) : (!rowKeys.has(key) && !hasPendingTarget(end[3])))
        : (appliedGen > end[1] ? appliedGen !== end[1] + 1 : (!treePending && !rowKeys.has(key))))) {
        ended.delete(key);
      } else if (!end[3] && appliedGen <= end[1] && treePending) {
        end[3] = new Set(pendingReads);
      }
    }

    // Track each worker's card instance continuously, whether or not the direction tree has a waiting row yet.
    for (const [key, [mid, sid]] of refs) {
      const old = work.get(key);
      const prev = (reestablished ? prevWork?.get(key) : undefined) ?? old;
      const hasRow = rowKeys.has(key);
      const oldPending = old?.[6];
      const hadWithdrawal = Boolean(oldPending && oldPending[0] === mode &&
        (hasRow || (appliedGen <= oldPending[1] && (treePending || sentGen === oldPending[2]))));
      const ok = !failedRead && connected;
      const live = ok ? lookup(mid, sid) : undefined;
      const state = live && foldedState(live);
      const currentState = ok && state && state !== "unknown" ? state : undefined;
      const current = !failedRead && cardsKnown ? pendingCards!(mid, sid)?.filter(isDirectCard) ?? [] : undefined;
      if (!current) {
        if ((ended.get(key)?.[2] ?? 0) < 0) ended.delete(key);
        work.delete(key);
        continue;
      }
      const next = new Map<string, CardIdentity>();
      let newCard = false, answeredCard = false, withdrewCard = false, unanswered = old?.[5];
      let withdrawal = hadWithdrawal || Boolean(unanswered);
      if (unanswered && isAnswered(unanswered[0], unanswered[1], mid, sid)) { answeredCard = true; unanswered = undefined; }
      for (const ix of current) {
        const cardId = cardKey(ix.id, ix.created_at);
        if (!prev?.[4].has(cardId)) newCard = true;
        next.set(cardId, [ix.id, ix.created_at]);
      }
      for (const [cardId, [id, createdAt]] of old?.[4] ?? []) if (!next.has(cardId)) {
        withdrawal = true;
        withdrewCard = true;
        if (isAnswered(id, createdAt, mid, sid)) answeredCard = true;
        else unanswered = [id, createdAt, appliedGen];
      }
      if (newCard) { ended.delete(key); answeredCard = false; unanswered = undefined; withdrawal = false; }
      if (answeredCard) { recordEnd(key, gen); unanswered = undefined; withdrawal = false; }
      // An unknown/missing state breaks a reverse withdrawal transition; an unrelated wait keeps its previous phase.
      const phase = ok ? (currentState ?? (withdrawal ? undefined : old?.[2])) : undefined;
      if (unanswered && !hasRow && (appliedGen > unanswered[2] || (!next.size && !treePending))) unanswered = undefined;
      if (currentState !== "working" && (ended.get(key)?.[2] ?? 0) < 0) ended.delete(key);
      if (currentState === undefined && withdrawal && !answeredCard && (ended.get(key)?.[2] ?? 0) > 0) ended.delete(key);
      const canTransitionFromNeeds = old?.[2] === "needs_you" &&
        (old[4].size > 0 || hasRow || hadWithdrawal || Boolean(old[5]));
      if (currentState === "working" && !next.size && (ended.get(key)?.[2] ?? 0) <= 0 &&
        (old?.[3] || canTransitionFromNeeds)) {
        recordEnd(key, -gen);
      }
      const pendingWithdrawal: PendingWithdrawal | undefined = currentState === "needs_you" && withdrawal && !answeredCard && !newCard
        ? (!withdrewCard && hadWithdrawal ? oldPending : withdrewCard || hasRow ? [mode, appliedGen, sentGen] : undefined)
        : undefined;
      const armed = currentState === "working" && !newCard && next.size > 0 && Boolean(prev?.[3] || old?.[2] === "needs_you");
      if (next.size || hasRow || ended.has(key) || unanswered || pendingWithdrawal) {
        work.set(key, [mid, sid, phase, armed, next, unanswered, pendingWithdrawal]);
      } else {
        work.delete(key);
      }
    }
    if (failedRead) work.clear();

    const current = new Map<string, ObservedAgentWait>();
    const nextSettled = new Set<DirectionAgent>();
    for (const [node, task, agent] of rows) {
      const ref = sessionKey(agent.machine_id, agent.session_id);
      const key = JSON.stringify([node.id, task.id, ref]);
      const prior = previous.get(key);
      const live = lookup(agent.machine_id, agent.session_id);
      const state = live && foldedState(live);
      const phase = state && state !== "unknown" ? state : prior?.[0];
      const noCards = cardsKnown && !pendingCards!(agent.machine_id, agent.session_id)
        ?.filter((ix) => directUserInteraction(ix) && !ix.mirror_of && treeCardAgent(ix, node.id) === ref).length;
      const started = phase === "needs_you" && prior?.[0] !== "needs_you";
      // Stop evidence is held only while the same cardsKnown working session stays connected with a readable card list.
      const workingContext = connected && cardsKnown && state === "working";
      let b: WaitSettlement | undefined;
      let consumedEnd: WaitEvidence | undefined;
      if (!started && (!cardsKnown || noCards)) {
        if (prior?.[1] === 1 && prior[2] === mode) b = 1;
        else if (noCards) {
          if (workingContext && prior?.[1] && prior[2] === mode && appliedGen <= (prior[3] ?? 0)) b = prior[1];
          else {
            const end = ended.get(ref);
            if (end && (end[2] > 0 || workingContext)) { b = end[2] > 0 ? 1 : 3; consumedEnd = end; }
          }
        }
      }
      const sameB = b === prior?.[1];
      current.set(key, [
        phase,
        b,
        b ? (sameB ? prior?.[2] : mode) : undefined,
        b ? (sameB ? prior?.[3] : consumedEnd?.[3]?.size ? Math.max(appliedGen, ...consumedEnd[3]) : appliedGen) : undefined,
      ]);
      if (b) { ended.delete(ref); nextSettled.add(agent); }
    }
    // Evidence with no matching tree row or in-flight target read has no consumer left to wait for. Fresh evidence
    // without an in-flight read gets one snapshot window to meet an explicit next tree.
    for (const [key, end] of ended) {
      if (appliedGen > end[1] || (end[3] ? !hasPendingTarget(end[3]) : (!treePending && !endsCreated.has(key)))) ended.delete(key);
    }
    for (const [key, item] of work) {
      const keepEnded = ended.has(key) && (treePending || endsCreated.has(key));
      if (!item[4].size && !rowKeys.has(key) && !item[5] && !keepEnded && !item[6]) work.delete(key);
    }
    // A failed read drops held stop evidence and its settlement, keeping an answer already known to this page.
    if (failedRead) {
      for (const [key, prior] of previous) if (prior[1] && prior[1] !== 1) previous.set(key, [prior[0], undefined, prior[2], prior[3]]);
    } else previous = current;
    if (settled.size !== nextSettled.size || [...nextSettled].some((agent) => !settled.has(agent))) settled = nextSettled;
    return settled;
  };
}

/** A parent can inherit Needs you from a step (projection.withSteps). Hide only that inherited request,
 *  never a parent's own ask, or a rollup whose open steps have not all arrived. */
export function suppressedStepRollups(todos: Iterable<Todo>, lookup?: SessionLookup) {
  const steps = new Map<string, Todo[]>();
  for (const todo of todos) {
    const parent = todo.part_of;
    if (!parent || parent === todo.id || todo.id.startsWith("todo_od_") || isClosedTodo(todo)) continue;
    const children = steps.get(parent) ?? [];
    children.push(todo);
    steps.set(parent, children);
  }
  const ownRequest = (todo: Todo): boolean => Boolean((todo.view?.line && !todo.view.line.args?.step) ||
    todo.view?.asks?.some((ask) => !ask.id.startsWith("step:")) || (!todo.view && todo.needs) ||
    todo.ask_pending || taskAwaitsDecision(todo) || ownerDeliveryApproval(todo) ||
    reviewState(todo) === "user_check" || WAITS_ON_YOU.has(todoStatus(todo, lookup)));

  // Undefined means an open branch contributes no request; false means an uncovered or uncertain request.
  function coversSteps(todo: Todo, covered: (step: Todo) => boolean, path: Set<string>): boolean | undefined {
    const view = todo.view;
    const children = steps.get(todo.id) ?? [];
    if (path.has(todo.id)) return false;
    // The tree can roll up steps while Core describes the parent itself. Keep requests if known open steps are missing.
    if (view ? children.length !== (view.steps ? view.steps.total - view.steps.done : 0) :
      todo.child_summary && children.length !== todo.child_summary.open) return false;
    const projected = new Set<string>();
    for (const ask of view?.asks ?? []) {
      if (!ask.id.startsWith("step:")) continue;
      const step = children.find((child) => ask.id.startsWith(`step:${child.id}/`));
      if (!step) return false;
      projected.add(step.id);
    }
    path.add(todo.id);
    let hasRequest = false;
    for (const child of children) {
      const descendants = coversSteps(child, covered, path);
      const phase = hubNeedsYouSection(child);
      const waits = phase !== false || projected.has(child.id) || taskAwaitsDecision(child) || ownerDeliveryApproval(child);
      const own = waits && (phase === undefined || ownRequest(child) || descendants !== true);
      if (descendants === false || (own && !covered(child))) return false;
      hasRequest ||= own || descendants === true;
    }
    path.delete(todo.id);
    return hasRequest || undefined;
  }

  return (todo: Todo, covered: (step: Todo) => boolean, treeTask?: DirectionTask): boolean => {
    // An idle Core parent can carry a request only in the direction tree. Anonymous counts have no such evidence.
    const treeOnly = isPlaceholderIdle(todo) && treeTask?.state === "needs_you" && treeTask.id === todo.id;
    return (treeOnly || hubNeedsYouSection(todo) === true) && !ownRequest(todo) && coversSteps(todo, covered, new Set()) === true;
  };
}

function resolveTodoConversationOwner(
  todo: Todo,
  knownIds: ReadonlySet<string>,
  mainId: string | undefined,
  backgroundSupervisor: string | undefined,
): string | undefined {
  const usable = (raw: string | undefined): string | undefined => {
    const id = raw?.trim();
    if (!id || id === mainId || id === backgroundSupervisor) return undefined;
    return knownIds.has(id) ? id : undefined;
  };
  for (const raw of [todo.direction_id, todo.effective_direction_id]) {
    const id = usable(raw);
    if (id) return id;
  }
  const supervisor = todo.supervision?.supervisor?.trim();
  if (supervisor && supervisor === mainId) return undefined;
  if (supervisor && !LEADER_REF_RE.test(supervisor)) {
    const supId = usable(supervisor);
    if (supId) return supId;
  }
  for (const raw of [todo.conversation_id, todo.origin, ...(todo.id.startsWith("todo_ask_") ? [todo.ask?.ask_conversation] : [])]) {
    const id = usable(raw);
    if (id) return id;
  }
  return undefined;
}

interface CandidateTask {
  id: string;
  title: string;
  todo?: Todo;
  treeTask?: DirectionTask;
}

interface ClassifiedTask {
  id: string;
  title: string;
  phase: ActiveSubtaskPhase;
  detail?: string;
  todo?: Todo;
}

function rootOfActiveTask(id: string, activeIds: ReadonlySet<string>, todosById: ReadonlyMap<string, Todo>): string {
  const path = [id];
  let root = id;
  let parent = todosById.get(id)?.part_of?.trim();
  for (let cycle: number; parent;) {
    if ((cycle = path.indexOf(parent)) >= 0) return cycle ? path.slice(cycle).find((k) => activeIds.has(k)) ?? root : id;
    path.push(parent);
    if (activeIds.has(parent)) root = parent;
    if (parent.startsWith("todo_od_")) break;
    parent = todosById.get(parent)?.part_of?.trim();
  }
  return root;
}

function classifyTask(
  candidate: CandidateTask,
  nodeRunning: boolean,
  nodeHasAnyWorkingAgent: boolean,
  ctx: {
    conversation: string;
    todos: readonly Todo[];
    todosById: ReadonlyMap<string, Todo>;
    /** Whether the parent row actually carries this step's request (assistant-entries's carried rule). */
    openParentFor: (id: string) => boolean;
    /** Whether this parent carries at least one alerting open step (keeps parent counted once even if own decision is hidden). */
    carriedStepAlert: boolean;
    superseded: ReadonlySet<string>;
    lookup: SessionLookup;
    plans: Record<string, TaskPlan>;
    suppressedRollup: boolean;
    treeAgentRequest: ReturnType<typeof treeTaskAgentRequest>;
    requestsFor: ReturnType<typeof taskRequestRouting>["requestsFor"];
    now: number;
  },
): { phase: ActiveSubtaskPhase | null; userCheck: boolean; detail?: string } {
  const { todo: sourceTodo, treeTask } = candidate;
  const { todos, todosById, superseded, lookup, plans, requestsFor, now } = ctx;

  if (sourceTodo) {
    const { todo, active, own, routed, ownAsks, asks } = requestsFor(sourceTodo);
    let status: TodoStatus = entryStatus(todo, lookup, plans);
    if (own.length < active.length && status === "needs_you") {
      const ownStatus = todoStatus({ ...todo, agents: own }, lookup);
      if (ownStatus !== "needs_you") status = ownStatus === "not_started" ? "working" : ownStatus;
    }
    if (status === "not_started" && !todo.done_at) {
      const rolled = activeSubtaskStatus(todo.id, todos, lookup);
      if (rolled) status = rolled;
    }
    const isSuperseded = superseded.has(todo.id) || isSupersededFailedStart(todo);
    const bucket = todoBucket(todo, lookup, now, 0, isSuperseded);
    const supervised = Boolean(todo.supervision?.supervisor);

    if (isClosedTodo(todo)) {
      // Unsupervised failed starts stay actionable while open in the bucket.
      if (status === "failed" && bucket === "open" && !supervised) {
        return taskResult("needs_you", false);
      }
      return taskResult(null, false);
    }

    const review = reviewState(todo);
    const suppressed = decisionSuppressed(todo, lookup);
    const approvalElsewhere = ownerRequestElsewhere(todo, ctx.conversation);
    const briefingHeld = heldForBriefing(todo);
    const ownerRequestHere = !approvalElsewhere && !briefingHeld;
    const userCheck = ownerRequestHere && review === "user_check" && !suppressed;
    const held = routed.length > 0 && ownAsks.length === 0;
    const supervisedInterrupted = status === "interrupted" && supervised;
    const waits = status === "failed"
      ? bucket === "open" && !supervised
      : WAITS_ON_YOU.has(status) && !supervisedInterrupted && !held;
    const decision = taskAwaitsDecision(todo);
    const deliveryApproval = !approvalElsewhere && ownerDeliveryApproval(todo);
    const recheck = recheckDecision(todo);
    const hiddenDecision = !deliveryApproval && !ctx.carriedStepAlert && (recheck ||
      (status !== "needs_you" && suppressed && (decision || review === "user_check" || (held && projectedOwnerAction(todo) === "decision"))));
    const hubNeeds = hubNeedsYou(todo, ctx.openParentFor);
    const quietOwnerDecision = decision && quietOwnerRequestSupervisor(todo) === ctx.conversation && hubNeedsYouSection(todo) === true;
    const visibleRequest = ownerRequestHere && !ctx.suppressedRollup;

    // 1. Needs user attention (highest priority).
    const treeOnlyAgentRequest = ctx.treeAgentRequest === "recorded" && ownerRequestHere && isPlaceholderIdle(todo);
    if (ctx.treeAgentRequest === "live" || treeOnlyAgentRequest || asks.some((ask) => (ownerRequestHere && !recheck) || directUserInteraction(ask))) {
      return taskResult("needs_you", false);
    }
    // A cardless role_pipeline owner action is one owner request on its scope surface (U8-CONSERVATION); a live card
    // above already represents the same task, so it is never counted twice. A dock-owned pipeline is counted on the
    // dock instead (U8-PIPELINE-ONCE).
    if (!briefingHeld && !todo.quiet && !suppressed && !isSuperseded && !isClosedForHistory(todo) &&
      rolePipelineNeedsOwner(todo) && !rolePipelineDockOwnsCount(todo, asks.some(directUserInteraction))) {
      return taskResult("needs_you", false);
    }
    if (deliveryApproval || (visibleRequest && !hiddenDecision && (hubNeeds === true || quietOwnerDecision || (hubNeeds === undefined && (waits || decision))))) {
      return taskResult("needs_you", false);
    }
    if (visibleRequest && treeTask?.state === "needs_you" && ctx.treeAgentRequest !== "superseded" && !hiddenDecision && hubNeeds !== false) {
      // Respect hub tree's needs_you unless live agent requests were already answered locally.
      const hadOnlyAnsweredAgent = active.length > 0 && !decision && !deliveryApproval && !waits && status !== "needs_you";
      if (!hadOnlyAnsweredAgent) {
        return taskResult("needs_you", false);
      }
    }

    // 2. Live working agent takes precedence over starting.
    if (hasLiveWorkingAgent(todo, treeTask, lookup)) {
      return taskResult("running", userCheck);
    }

    // 3. Live starting agent session.
    // 3. Live or authoritative hub starting.
    const pureWait = onlyBackgroundWaiting(todo, treeTask, lookup);
    if (hasLiveStartingAgent(todo, treeTask, lookup) || (todo.view?.section === "working" && todo.view.reason === "starting")) {
      return taskResult("starting", userCheck, startingDetail());
    }
    if (todo.view?.section === "working" && ["agent_running", "background"].includes(todo.view.reason ?? "") &&
      !pureWait) {
      return taskResult("running", userCheck);
    }

    // 4. Progress-tray queued tasks (slot-queued or waiting on unmet internal prerequisites) match `runningCount`;
    //    explicit parks, external waits, reviews, open PRs, Can wait, shelved, failed starts, and open plans stay quiet.
    const v = todo.view;
    const vr = v?.reason ?? "";
    const ts = treeTask?.state;
    const internalPrereq = isInternalPrerequisiteHandoff(todo, todosById);
    const unmetPrereqs = unmetPrerequisiteIds(todo, todosById).length > 0;
    const queuedStart = (v ? vr : todo.idle?.reason) === "queued";
    const quietReview = review === "parked" || review === "pending_review" || review === "user_check";
    const failedStart = startFailure(todo, plans);
    const quietWait = !!(v && (v.section === "waiting" || v.phase === "waiting"));
    const blocked = quietReview || !!todo.supervision?.parked || briefingHeld || failedStart ||
      v?.section === "can_wait" || vr === "can_wait" || v?.can_wait === true || vr === "steps_proposed" ||
      !!(todo.plan_id && plans[todo.plan_id]?.state === "open") ||
      todo.pr_status?.state === "open" || !!todo.other_prs?.some((p) => p.state === "open");
    const slotQueued = todo.wait == null && (queuedStart || ts === "queued" || planTaskQueued(todo, plans)) && (!quietWait || queuedStart);
    const externalReason = vr === "pr_open" || vr === "someone_else" || vr === "deferred";
    const prereqQueued = (internalPrereq || (unmetPrereqs && todo.wait == null)) && !externalReason;
    if (!blocked && bucket === "open" && (slotQueued || prereqQueued) &&
      ts !== "review" && ts !== "stuck" && !(ts === "waiting" && treeTask?.wait_kind && treeTask.wait_kind !== "todo_handoff")) {
      return taskResult("queued", userCheck);
    }

    // 5. Explicit non-active states: parked, waiting externally, review, stuck, failed start.
    const treeQuiet = ts === "waiting" || ts === "queued" || ts === "review" || ts === "stuck";
    const viewQuiet = quietWait || externalReason || vr === "queued" || vr === "parked";
    if (treeQuiet || viewQuiet || quietReview || (todo.wait != null && !internalPrereq) || unmetPrereqs || failedStart) {
      return taskResult(null, userCheck);
    }

    // 6. Active work rolled up from subtasks or Core summary background work. Confirmed pure background waits and
    //    external Core waits stay quiet.
    const coreBackgroundWorking = !v && todo.phase === "working" && todo.working?.reason === "background";
    if (!pureWait && (status === "working" || (status === "waiting" && coreBackgroundWorking))) {
      return taskResult("running", userCheck);
    }

    // 7. Dispatched task whose agent has not attached yet (exact condition used by "Starting the agent" cards).
    if (!active.length && bucket === "open" && (startInFlight(todo, plans) || todo.start_waiting === true)) {
      return taskResult("starting", userCheck, startingDetail());
    }

    // 8. Tree task explicitly in working state with no attached agents yet (hub projects starting tasks here).
    if (ts === "working" && !(treeTask?.agents?.length) && vr !== "rest" && !isPlaceholderIdle(todo) && !pureWait) {
      return nodeRunning && !nodeHasAnyWorkingAgent
        ? taskResult("running", userCheck)
        : taskResult("starting", userCheck, startingDetail());
    }

    return taskResult(null, userCheck);
  }

  // Tree-only task (when store.todos does not carry this todo).
  if (!treeTask) return taskResult(null, false);
  const ts = treeTask.state;
  if (ts === "needs_you" && ctx.treeAgentRequest !== "superseded") return taskResult("needs_you", false);
  if (hasLiveWorkingAgent(undefined, treeTask, lookup)) return taskResult("running", false);
  if (hasLiveStartingAgent(undefined, treeTask, lookup)) return taskResult("starting", false, startingDetail());
  if (ts === "working") {
    return treeTask.agents?.length
      ? taskResult(null, false)
      : nodeRunning && !nodeHasAnyWorkingAgent
        ? taskResult("running", false)
        : taskResult("starting", false, startingDetail());
  }
  return taskResult(ts === "queued" ? "queued" : null, false);
}

/** Whether a to-do is an open owner decision held for the briefing (Can wait) in this conversation: canceled,
 * closed, quiet, carried elsewhere, delivery approval, dismissed, Later, locally deferred, and parent-carried steps are
 * excluded; listed low-emphasis and never counted in Needs you (U8). */
const deferredExcluded = (todo: Todo, convId: string, deferred: Record<string, unknown>, carried: boolean) =>
  carried || isClosedTodo(todo) || Boolean(todo.quiet) || ownerRequestElsewhere(todo, convId) || ownerDeliveryApproval(todo) ||
  decisionDismissed(todo) || activeDecisionLater(todo) || Boolean(deferred[decisionLaterKey(todo)]);

export function deferredTodo(todo: Todo | undefined, convId: string, deferred: Record<string, unknown> = {}, carried = false): boolean {
  if (!todo || deferredExcluded(todo, convId, deferred, carried)) return false;
  if (!readableTodoView(todo.view) && todo.needs?.kind && todo.needs.kind !== "decision") return false;
  const v = todo.view;
  return v?.can_wait === true || v?.reason === "can_wait" || v?.section === "can_wait" || heldForBriefing(todo);
}

/** Whether a loaded to-do locally settles a hub deferred row: `deferred` (still held for the briefing), `excluded`
 *  (closed, dismissed, deferred, carried or explicitly no longer held) or `unknown` (no projection signal yet). */
function localDeferredState(todo: Todo, convId: string, deferred: Record<string, unknown>, carried: boolean): "deferred" | "excluded" | "unknown" {
  if (deferredTodo(todo, convId, deferred, carried)) return "deferred";
  const ask = openAsk(todo);
  if (deferredExcluded(todo, convId, deferred, carried) || readableTodoView(todo.view) ||
    (ask && !(ask.outcome === "decide" && ask.for_briefing === true)) ||
    (todo.supervision?.state && todo.supervision.state !== "needs_user") ||
    (todo.phase && todo.phase !== "needs_you") ||
    (todo.needs?.kind && todo.needs.kind !== "decision")) return "excluded";
  return "unknown";
}

export interface ConversationCanWaitInput {
  conversation: string;
  main?: string;
  manager?: string;
  todos: readonly Todo[];
  deferred?: Record<string, unknown>;
  cards?: readonly TaskCardMetadata[];
  feed?: readonly FeedItem[];
  plans?: Record<string, TaskPlan>;
}

/** Open owner decisions held for the briefing (Can wait) that belong to this conversation: scoped to the shown manager
 *  and attributed by the tray's conversation membership (`taskInConversation`, effective direction included), excluding
 *  steps an open parent carries (the server's carried rule). */
export function conversationCanWaitTodos(input: ConversationCanWaitInput): Todo[] {
  const { conversation, main, manager, deferred = {} } = input;
  const owns = (owner: string | undefined) => !manager || sameManager(owner, manager);
  const todos = manager ? input.todos.filter((todo) => owns(todo.manager)) : [...input.todos];
  const plans = manager
    ? Object.fromEntries(Object.entries(input.plans ?? {}).filter(([, plan]) => owns(plan.manager)))
    : input.plans ?? {};
  const isMain = Boolean(main && main === conversation);
  const byTodo = new Map(todos.map((todo) => [todo.id, todo]));
  const openOf = openByView(todos);
  const slots = taskCardSlots(conversation, [...(input.cards ?? [])], [...(input.feed ?? [])], plans, todos, isMain);
  const slotIds = new Set(slots.map((card) => card.todo_id));
  const canCarry = (todo: Todo) => !ownerRequestElsewhere(todo, conversation, isMain) &&
    (!heldForBriefing(todo) || ownerDeliveryApproval(todo));
  const held = todos.filter((todo) => {
    if (!isMain && !taskInConversation(todo, conversation)) return false;
    if (!deferredTodo(todo, conversation, deferred)) return false;
    return !visibleWaitingParent(todo, slotIds, byTodo, openOf, canCarry);
  });
  return held.filter((todo) => !visibleWaitingParent(todo, slotIds, byTodo, openOf, canCarry, { includeCanWait: true }));
}

/** Pure, deterministic rollup of every non-main conversation's active subtask status. */
export function computeConversationSubtaskStatuses(input: ConversationSubtaskInput): Map<string, ConversationSubtaskStatus> {
  const {
    directionTree,
    conversationNodes = [],
    todos: rawTodos = [],
    sessions = [],
    interactions: rawInteractions = [],
    plans: rawPlans = {},
    trays = {},
    deferred = {},
    knownConversationIds,
    mainId,
    backgroundSupervisor,
    manager,
    now = Date.now(),
  } = input;

  const owns = (owner: string | undefined) => !manager || sameManager(owner, manager);
  const todos = manager ? rawTodos.filter((td) => owns(td.manager)) : rawTodos;
  const interactions = rawInteractions.filter((ix) => needsAnswer(ix) && (!manager || owns(ix.manager)));
  const plans = manager
    ? Object.fromEntries(Object.entries(rawPlans).filter(([, plan]) => owns(plan.manager)))
    : rawPlans;
  const lookup = withInteractionLookup(input.lookup ?? makeSessionLookup([...sessions]), interactions, deferred);
  const directAsks = interactions.filter(directUserInteraction);

  const homes = taskHomes(todos, interactions);
  const todosById = homes.byId;
  const suppressedRollup = suppressedStepRollups(todos, lookup);
  const openOf = openByView(todos);
  const superseded = supersededFailedStarts(todos, now);

  // Map non-secretary tree nodes by conversation/direction id.
  const treeNodes = new Map<string, Direction>();
  const treeTaskOwner = new Map<string, string>();
  const addTree = (d: Direction) => {
    if (!d.id || d.id === mainId || d.id === backgroundSupervisor) return;
    treeNodes.set(d.id, d);
    for (const task of d.tasks ?? []) if (task.id) treeTaskOwner.set(task.id, d.id);
  };
  leaderDirections(directionTree).forEach(addTree);
  for (const d of conversationNodes) if (!treeNodes.has(d.id)) addTree(d);

  // When conversation_homes=1 answered, tasks explicitly kept under secretary belong to main.
  const secretaryTaskIds = new Set<string>();
  if (hasConversationHomes(directionTree)) {
    for (const task of secretaryDirection(directionTree, mainId)?.tasks ?? []) {
      if (task.id) secretaryTaskIds.add(task.id);
    }
  }

  const eligibleIds = new Set<string>(treeNodes.keys());
  if (knownConversationIds) {
    for (const id of knownConversationIds) {
      if (id && id !== mainId && id !== backgroundSupervisor) eligibleIds.add(id);
    }
  }

  // Gather candidate tasks per conversation without cross-conversation duplication.
  const tasksByConv = new Map<string, CandidateTask[]>();
  const seenByConv = new Map<string, Set<string>>();
  const pushCandidate = (convId: string, cand: CandidateTask) => {
    let seen = seenByConv.get(convId);
    if (!seen) {
      seen = new Set();
      seenByConv.set(convId, seen);
    }
    if (seen.has(cand.id)) return;
    seen.add(cand.id);
    const list = tasksByConv.get(convId) ?? [];
    list.push(cand);
    tasksByConv.set(convId, list);
  };

  for (const [dirId, node] of treeNodes) {
    for (const task of node.tasks ?? []) {
      const todo = todosById.get(task.id);
      pushCandidate(dirId, {
        id: task.id,
        title: todo?.title || task.title || "",
        todo,
        treeTask: task,
      });
    }
  }

  for (const todo of todos) {
    // The direction tree may still place work under the origin after supervision moves.
    const supervisor = quietOwnerRequestSupervisor(todo);
    if (supervisor && eligibleIds.has(supervisor)) {
      pushCandidate(supervisor, { id: todo.id, title: todo.title || "", todo });
    }
    if (treeTaskOwner.has(todo.id) || secretaryTaskIds.has(todo.id)) continue;
    const owner = resolveTodoConversationOwner(todo, eligibleIds, mainId, backgroundSupervisor);
    if (!owner) continue;
    pushCandidate(owner, { id: todo.id, title: todo.title || "", todo });
  }

  // Pending open plans per conversation (exact parity with pendingPlanCounts).
  const plansByConv = new Map<string, TaskPlan[]>();
  for (const plan of Object.values(plans)) {
    if (
      (plan.state !== "open" && !hasDeferredPlanTasks(plan)) ||
      plan.space === "health" ||
      !plan.conversation ||
      plan.conversation === mainId ||
      plan.conversation === backgroundSupervisor
    ) continue;
    if (plan.manager ? plan.manager !== manager : !eligibleIds.has(plan.conversation)) continue;
    const list = plansByConv.get(plan.conversation) ?? [];
    list.push(plan);
    plansByConv.set(plan.conversation, list);
  }

  // Include conversations with active tray running rows not yet synced into todos/tree.
  const allConvIds = new Set<string>([
    ...treeNodes.keys(),
    ...tasksByConv.keys(),
    ...plansByConv.keys(),
    ...Object.keys(trays).filter((id) => eligibleIds.has(id)),
  ]);

  const out = new Map<string, ConversationSubtaskStatus>();

  for (const convId of allConvIds) {
    const node = treeNodes.get(convId);
    const candidates = tasksByConv.get(convId) ?? [];
    const convTodos = candidates.flatMap((c) => (c.todo ? [c.todo] : []));
    const { requestsFor, homeOf } = taskRequestRouting(convTodos, interactions, lookup, convId, undefined, homes);
    const directAgents = new Set<string>();
    const foldedElsewhere = new Set<string>();
    for (const ix of directAsks) {
      const ref = sessionKey(ix.machine_id, ix.session_id);
      const home = treeCardAgent(ix, convId);
      directAgents.add(home);
      if (home !== ref) foldedElsewhere.add(ref);
    }

    // A step is deducted from the hub count only when its parent row actually carries the step request, as the tray's
    // visibleWaitingParent does. An idle Core parent does not carry an ordinary sub-decision; that step stays a row.
    const candidateIds = new Set(candidates.map((cand) => cand.id));
    const trayCanCarry = (parent: Todo) => !ownerRequestElsewhere(parent, convId, convId === input.mainId) &&
      (!heldForBriefing(parent) || ownerDeliveryApproval(parent));
    const isWaitingParent = (todo: Todo | undefined, includeCanWait: boolean) =>
      todo ? visibleWaitingParent(todo, candidateIds, todosById, openOf, trayCanCarry, includeCanWait ? { includeCanWait: true } : undefined) : undefined;
    const carriedByParent = (todo: Todo | undefined) => Boolean(isWaitingParent(todo, true));
    const parentCarries = (parentId: string) => {
      const parent = todosById.get(parentId);
      return Boolean(parent && openOf(parent.id) && trayCanCarry(parent) &&
        (ownerDeliveryApproval(parent) || ((!parent.view || parent.view.steps) && hubNeedsYou(parent, openOf) === true)));
    };
    const carriedStepAlerts = new Set<string>();
    for (const cand of candidates) {
      const step = cand.todo;
      if (!step || isClosedTodo(step) || ownerRequestElsewhere(step, convId)) continue;
      const carrierId = isWaitingParent(step, false);
      if (!carrierId) continue;
      if (ownerDeliveryApproval(step) ||
        requestsFor(step).asks.some((ask) => (!heldForBriefing(step) && !recheckDecision(step)) || directUserInteraction(ask)) ||
        (!deferred[decisionLaterKey(step)] && !isSuppressedOwnerRequest(step))) {
        carriedStepAlerts.add(carrierId);
      }
    }
    const nodeTasks = node?.tasks ?? [];
    const nodeSessions = node?.sessions ?? [];
    const nodeHasAnyWorkingAgent = nodeTasks.some((tk) => hasWorkingTreeAgent(tk.agents)) || nodeSessions.some(treeAgentWorks);
    const hasUnlistedWorkingCount = (node?.counts.working ?? 0) > nodeTasks.filter((tk) => tk.state === "working").length;
    const hasUnresolvedWorkingTreeTask = nodeTasks.some((tk) => {
      if (todosById.has(tk.id) || tk.state !== "working") return false;
      const agents = taskAgents(tk);
      return !agents.length || agents.some((a) => agentWorks(a, lookup, true));
    });
    const hasLiveNodeSessionWorking = nodeSessions.some((s) => {
      const live = lookup(s.machine_id, s.session_id);
      return live ? !live.starting && sessionWorks(live, foldedState(live) === "working") : treeAgentWorks(s);
    });
    const executing = directionExecuting(node);
    const treeMarkedRunning = executing || nodeSessions.some((s) => s.state === "working");
    const nodeRunning = (executing && (!(nodeTasks.length || nodeSessions.length) || hasUnresolvedWorkingTreeTask || hasUnlistedWorkingCount)) ||
      hasLiveNodeSessionWorking;

    const classified: ClassifiedTask[] = [];
    const requestHidden = (todo: Todo) => ownerRequestElsewhere(todo, convId) ||
      ((heldForBriefing(todo) || recheckDecision(todo) || decisionDismissed(todo) ||
        Boolean(activeDecisionLater(todo) || deferred[decisionLaterKey(todo)])) && !ownerDeliveryApproval(todo));
    let userCheckCount = 0;
    const suppressedTreeRows: string[] = [];
    const deferredRows = new Map<string, { key: string; title: string }>();

    for (const cand of candidates) {
      const treeAgentRequest = treeTaskAgentRequest(cand.treeTask, directAgents, input.settledTreeAgents, foldedElsewhere, homeOf);
      const hiddenRollup = !treeAgentRequest && !!cand.todo && suppressedRollup(cand.todo, requestHidden, cand.treeTask);
      const res = classifyTask(cand, nodeRunning, nodeHasAnyWorkingAgent, {
        conversation: convId,
        todos,
        todosById,
        superseded,
        lookup,
        plans,
        openParentFor: (id) => (cand.todo ? parentCarries(id) : false),
        carriedStepAlert: carriedStepAlerts.has(cand.id),
        suppressedRollup: hiddenRollup,
        treeAgentRequest,
        requestsFor,
        now,
      });
      if (res.userCheck) userCheckCount++;
      // A loaded Core row with a decided state cancels its named stale tree row by identity. An unknown or placeholder
      // idle row with no projection signal stays on the tree fallback, like an unloaded row.
      const todo = cand.todo;
      const coreDecided = !!todo && (isClosedTodo(todo) || Boolean(todo.view) ||
        Boolean(todo.supervision?.state || todo.supervision?.reviews?.length || todo.supervision?.parked) ||
        todo.ask != null || todo.ask_pending === true || Boolean(todo.decision_later) || todo.wait != null ||
        todo.needs != null || Boolean(todo.phase && todo.phase !== "idle" && (CORE_TASK_PHASES as readonly string[]).includes(todo.phase)));
      if (res.phase !== "needs_you" && cand.treeTask?.state === "needs_you" &&
        (treeAgentRequest === "superseded" || hiddenRollup || coreDecided)) {
        suppressedTreeRows.push(cand.id);
      }
      if (res.phase) {
        classified.push({ id: cand.id, title: cand.title, phase: res.phase, detail: res.detail, todo });
      } else if (deferredTodo(todo, convId, deferred, carriedByParent(todo))) {
        // Briefing-held owner decisions (Can wait) are listed low-emphasis and never folded into needsYou (U8).
        deferredRows.set(cand.id, { key: `task:${cand.id}`, title: cand.title });
      }
    }
    // Reconcile the hub's deferred rows with local state: a loaded to-do the client already closed, dismissed, put
    // on Later, locally deferred, settled or carries under an open parent is filtered out and deducted from the hub
    // count instead of being restored by a stale tree snapshot.
    const hubDeferredIds = new Set<string>();
    let excludedHubRows = 0;
    for (const row of node?.deferred_tasks ?? []) {
      if (!row.id || hubDeferredIds.has(row.id)) continue;
      hubDeferredIds.add(row.id);
      const local = todosById.get(row.id);
      if (local && localDeferredState(local, convId, deferred, carriedByParent(local)) === "excluded") {
        excludedHubRows++;
        continue;
      }
      if (!deferredRows.has(row.id)) deferredRows.set(row.id, { key: `task:${row.id}`, title: local?.title || row.title });
    }

    // Reconcile freshly dispatched tray running rows whose todo has not arrived in store.todos yet.
    const seenTaskIds = seenByConv.get(convId);
    for (const row of trays[convId]?.entries.running?.rows ?? []) {
      if (row.uncounted || !row.key.startsWith("task:")) continue;
      const todoId = row.key.slice(5);
      if (!todoId || seenTaskIds?.has(todoId) || todosById.has(todoId) || treeTaskOwner.has(todoId)) continue;
      let planTitle = "";
      for (const plan of Object.values(plans)) {
        if (plan.conversation !== convId || plan.state === "dismissed") continue;
        const found = plan.tasks.find((pt) => pt.todo_id === todoId && !pt.error);
        if (found) { planTitle = found.title; break; }
      }
      classified.push({ id: todoId, title: planTitle, phase: "starting", detail: startingDetail() });
    }

    // Group active tasks by highest active `part_of` ancestor in this conversation (matching bottom tray count).
    const activeTaskIds = new Set(classified.map((c) => c.id));
    const rootOf = (id: string) => (id.startsWith("todo_od_") ? id : rootOfActiveTask(id, activeTaskIds, todosById));
    const grouped = new Map<string, { root: ClassifiedTask; phase: ActiveSubtaskPhase; detail?: string }>();
    for (const item of classified) {
      const rootId = rootOf(item.id);
      const existing = grouped.get(rootId);
      if (!existing) {
        const rootEntry = classified.find((c) => c.id === rootId) ?? item;
        grouped.set(rootId, { root: rootEntry, phase: item.phase, detail: item.detail });
      } else if (PHASE_RANK[item.phase] < PHASE_RANK[existing.phase]) {
        existing.phase = item.phase;
        existing.detail = item.detail;
      }
    }
    // Count each uncarried visible request in a grouped root separately, while approvals carried by a visible parent
    // fold into that parent's request. A quiet explicit approval can be projected as review/user_check with no tree
    // needs_you slot of its own, so it must not rely on the hub slot reconciliation below.
    const groupedRequestCounts = new Map<string, number>();
    for (const item of classified) {
      if (item.phase !== "needs_you") continue;
      const rootId = rootOf(item.id);
      const todo = item.todo;
      if (item.id === rootId && todo && isPlaceholderIdle(todo)) continue;
      if (todo && visibleWaitingParent(todo, candidateIds, todosById, openOf, trayCanCarry, { includeCanWait: true })) continue;
      groupedRequestCounts.set(rootId, (groupedRequestCounts.get(rootId) ?? 0) + 1);
    }

    // A settled tree row is deducted only when no grouped visible root below it still carries a needs-you request;
    // otherwise its hub slot represents that still-visible root (and the unlisted anonymous remainder stays counted).
    const coveredRoots = new Set<string>();
    for (const [rootId, entry] of grouped) {
      if (entry.phase !== "needs_you") continue;
      for (let id: string | undefined = rootId; id && !coveredRoots.has(id); id = id.startsWith("todo_od_") ? undefined : todosById.get(id)?.part_of?.trim()) coveredRoots.add(id);
    }
    const suppressedTreeNeeds = suppressedTreeRows.filter((id) => !coveredRoots.has(id)).length;

    const items: ConversationSubtaskItem[] = [];
    const item = (key: string, title: string, phase: ActiveSubtaskPhase, detail?: string) =>
      items.push({ key, title, phase, ...(detail ? { detail } : {}) });
    let needsYou = 0;
    let groupedNeedsRequests = 0;
    let running = 0;
    let starting = 0;
    let queued = 0;

    for (const [rootId, { root, phase, detail }] of grouped) {
      if (phase === "needs_you") {
        const count = Math.max(1, groupedRequestCounts.get(rootId) ?? 0);
        groupedNeedsRequests += count;
        needsYou += count;
      } else if (phase === "running") running++;
      else if (phase === "starting") starting++;
      else queued++;
      item(`task:${root.id}`, root.title, phase, detail);
    }

    // Standalone filed sessions under this direction/conversation (excluding task agents already counted above).
    let standaloneNeeds = 0;
    const taskAgentKeys = new Set<string>();
    const agentKey = (a: Pick<DirectionAgent, "machine_id" | "session_id">) => sessionKey(a.machine_id, a.session_id);
    for (const cand of candidates) {
      for (const a of cand.todo?.agents ?? []) {
        if (!a.released_at) taskAgentKeys.add(agentKey(a));
      }
      if (cand.treeTask) {
        for (const a of taskAgents(cand.treeTask)) taskAgentKeys.add(agentKey(a));
      }
    }
    for (const session of node?.sessions ?? []) {
      const ref = agentKey(session);
      if (taskAgentKeys.has(ref)) continue;
      const live = lookup(session.machine_id, session.session_id);
      const state = live ? foldedState(live) : session.state;
      if (state === "needs_you") {
        needsYou++;
        standaloneNeeds++;
        item(`session:${ref}`, live?.title || session.title || "", "needs_you");
      } else if (live?.starting && state !== "working") {
        starting++;
        item(`session:${ref}`, live.title || session.title || "", "starting", startingDetail());
      } else if (live ? sessionWorks(live, state === "working") : treeAgentWorks(session)) {
        running++;
        item(`session:${ref}`, live?.title || session.title || "", "running");
      }
    }

    // Open plans awaiting Start.
    const waitingPlans = plansByConv.get(convId) ?? [];
    for (const plan of waitingPlans) {
      const firstTitle = plan.tasks[0]?.title || "";
      item(`plan:${plan.id}`, firstTitle, "needs_you");
    }

    // Tree counts cover the listed named rows plus the anonymous remainder; the listed rows are already represented
    // by their visible requests or suppression above, so only the anonymous remainder is added here. Never invent a
    // starting state from bare counts.working without tasks/todos confirming startup.
    const listedAllIds = new Set((node?.tasks ?? []).map((task) => task.id));
    const listedNeedsIds = new Set((node?.tasks ?? []).filter((task) => task.state === "needs_you").map((task) => task.id));
    const listedNeeds = listedNeedsIds.size;
    if (node) {
      // A decided request (closed, superseded, dismissed, deferred, briefing-held, Can wait, parked, quiet or a
      // supervised closed failed start) that the stale tree still counts in its anonymous remainder is suppressed too,
      // so it cannot keep needs_you above zero (U8-P1-1, U8-SUPPRESSED-ZERO).
      const anonymousNeeds = Math.max(0, node.counts.needs_you - listedNeeds);
      const suppressedIds = new Set(suppressedTreeRows);
      const activeNeedsIds = new Set(classified.filter((c) => c.phase === "needs_you").map((c) => c.id));
      // Listed tree rows are already accounted for by listedNeeds and suppressedTreeNeeds; only unlisted candidates
      // can represent the anonymous remainder, and an active live-ask row is not suppressed.
      const anonymousStepSuppressed = (step: Todo) =>
        !ownerRequestElsewhere(step, convId) && !ownerDeliveryApproval(step) &&
        (isSuppressedOwnerRequest(step) || Boolean(deferred[decisionLaterKey(step)]));
      const suppressedAnonymous = Math.min(anonymousNeeds, candidates.reduce((n, cand) => {
        const td = cand.todo;
        const locallyDeferred = Boolean(td && !ownerDeliveryApproval(td) && deferred[decisionLaterKey(td)]);
        return n + (td && !cand.treeTask && !td.part_of && !suppressedIds.has(td.id) &&
          !activeNeedsIds.has(td.id) && !coveredRoots.has(td.id) &&
          (isSuppressedOwnerRequest(td) || locallyDeferred || suppressedRollup(td, anonymousStepSuppressed)) ? 1 : 0);
      }, 0));
      const treeNeeds = Math.max(0, node.counts.needs_you - suppressedTreeNeeds - suppressedAnonymous);
      if (node.tasks?.length) {
        const keptNamed = Math.max(0, listedNeeds - suppressedTreeNeeds);
        const anonymousEff = Math.max(0, anonymousNeeds - suppressedAnonymous);
        let namedGroupedRoots = 0;
        let unlistedGroupedRoots = 0;
        for (const [rootId, entry] of grouped) {
          if (entry.phase !== "needs_you") continue;
          let inListedNeeds = false;
          let inListedAny = false;
          const seen = new Set<string>();
          for (let id: string | undefined = rootId; id && !seen.has(id); id = id.startsWith("todo_od_") ? undefined : todosById.get(id)?.part_of?.trim()) {
            seen.add(id);
            if (listedNeedsIds.has(id)) inListedNeeds = true;
            if (listedAllIds.has(id)) inListedAny = true;
          }
          const rootTodo = entry.root.todo;
          const quietReviewDelivery = Boolean(rootTodo?.quiet && reviewState(rootTodo) === "user_check" &&
            ownerDeliveryApproval(rootTodo) && hubNeedsYouSection(rootTodo) !== true);
          if (inListedNeeds) namedGroupedRoots++;
          else if (!inListedAny && !quietReviewDelivery) unlistedGroupedRoots++;
        }
        const covered = Math.min(namedGroupedRoots, keptNamed) + Math.min(unlistedGroupedRoots, anonymousEff);
        needsYou = treeNeeds + Math.max(0, groupedNeedsRequests - covered) + standaloneNeeds;
      } else {
        needsYou = Math.max(needsYou, treeNeeds + standaloneNeeds);
      }
      if (!node.tasks?.length && executing && running === 0 && node.counts.working > 0) {
        running = node.counts.working;
      }
    }
    needsYou += waitingPlans.length;

    const deliveryChecks = treeDeliveryChecks(node?.tasks ?? [], todosById);
    const userCheck = Math.max(userCheckCount, (node?.counts.user_check ?? 0) - deliveryChecks);
    // The hub's additive counts.can_wait is authoritative when present, minus the hub rows local state suppressed;
    // an older hub without the count falls back to local rows.
    const localOnlyDeferred = [...deferredRows.keys()].filter((id) => !hubDeferredIds.has(id)).length;
    const hubCanWait = node?.counts.can_wait;
    const deferredCount = hubCanWait === undefined
      ? deferredRows.size
      : Math.max(deferredRows.size, Math.max(0, hubCanWait - excludedHubRows) + localOnlyDeferred);
    const deferredItems = [...deferredRows.values()].sort((a, b) => a.key.localeCompare(b.key));

    const phase: ConversationSubtaskPhase = needsYou > 0 ? "needs_you" : running > 0 || nodeRunning ? "running" : starting > 0 ? "starting" : queued > 0 ? "queued" : "idle";
    const activeCount = phase === "idle" ? 0 : phase === "needs_you" ? needsYou : running + starting + queued;
    const hasRunningSignal = running > 0 || nodeRunning ||
      candidates.some((cand) => hasLiveWorkingAgent(cand.todo, cand.treeTask, lookup));

    if (phase === "idle" && !userCheck && !deliveryChecks && !suppressedTreeNeeds && !deferredCount && !treeMarkedRunning) continue;

    items.sort((a, b) => PHASE_RANK[a.phase] - PHASE_RANK[b.phase] || a.key.localeCompare(b.key));
    out.set(convId, {
      phase, needsYou, running, starting, queued, activeCount, userCheck, deferred: deferredCount, deferredItems, items,
      ...(hasRunningSignal && { nodeRunning: true }),
      ...(deliveryChecks > 0 && { deliveryChecks }),
    });
  }

  return out;
}

/** Projects unified subtask statuses onto `LeaderCounts` for folded headers and section tallies. */
export function mergeLeaderCountsWithSubtasks(
  base: ReadonlyMap<string, LeaderCounts>,
  subtasks: ReadonlyMap<string, ConversationSubtaskStatus>,
): Map<string, LeaderCounts> {
  const out = new Map(base);
  for (const [id, st] of subtasks) {
    const prev = out.get(id);
    const running = Boolean(st.running > 0 || st.phase === "running" || st.nodeRunning);
    const starting = !running && (st.starting > 0 || st.phase === "starting");
    const needs_you = st.needsYou;
    const user_check = Math.max((prev?.user_check ?? 0) - (st.deliveryChecks ?? 0), st.userCheck);
    out.set(id, {
      running,
      ...(starting ? { starting: true } : {}),
      needs_you,
      ...(user_check > 0 ? { user_check } : {}),
    });
  }
  return out;
}

/** Structural equality for memo stabilization so unchanged conversation rows skip re-rendering. */
export function sameSubtaskStatus(a: ConversationSubtaskStatus | undefined, b: ConversationSubtaskStatus | undefined): boolean {
  if (a === b) return true;
  if (!a || !b || !!a.nodeRunning !== !!b.nodeRunning) return false;
  for (const k of ["phase", "needsYou", "running", "starting", "queued", "activeCount", "userCheck", "deliveryChecks", "deferred"] as const) {
    if (a[k] !== b[k]) return false;
  }
  return a.deferredItems.length === b.deferredItems.length &&
    a.deferredItems.every((x, i) => x.key === b.deferredItems[i].key && x.title === b.deferredItems[i].title) &&
    a.items.length === b.items.length &&
    a.items.every((x, i) => {
      const y = b.items[i];
      return x.key === y.key && x.title === y.title && x.phase === y.phase && x.detail === y.detail;
    });
}

/** Returns a new map reusing identical entry references from `previous` where unchanged. */
export function stabilizeSubtaskStatuses(
  previous: ReadonlyMap<string, ConversationSubtaskStatus>,
  next: Map<string, ConversationSubtaskStatus>,
): Map<string, ConversationSubtaskStatus> {
  let reusedAll = previous.size === next.size;
  for (const [id, value] of next) {
    const prev = previous.get(id);
    if (sameSubtaskStatus(prev, value)) {
      next.set(id, prev!);
    } else {
      reusedAll = false;
    }
  }
  return reusedAll ? (previous as Map<string, ConversationSubtaskStatus>) : next;
}
