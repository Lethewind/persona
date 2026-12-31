import { onQuietSettingsSaved, refreshAgentsDisplay, resetAgentsDisplay } from "./agents-display";
import { afterFirstMessages, isMainFirstScreenPending, startupSidebarRead } from "./first-screen-gate";
import { setPublishedImageLimits } from "./image-limits";
import { forgetSentHistory } from "./send-history";
import { availableConversation, clearConversationDeletions, conversationDeleted, conversationKeyDeleted, deletedConversation, hasDeletedConversations, rememberConversationDeleted } from "./conversation-deleted";
import { compatibleEnvelope, setCompatibilityFeatures } from "./compatibility";
import { noteSignInRecovered } from "./sign-in-preservation";
// App-wide state: what the hub pushes over the WebSocket (machines, sessions, interactions), plus the assistant.
// Views read it with useStore(selector); per-session item streams go to listeners (ChatView subscribes).

import { chosenManager, defaultKnown, defaultManager, fromShownManager, MANAGER_HEADER, managerHeaderFor, messageManager, noteConversation, noteItemManager, onDefaultManager, onManagerChoice, sameManager, shownManager, stampedHeaders } from "./manager-choice";
import { BASE } from "./base";
import { todoReadsChanged } from "./todo-read-changes";
import { forgetScopedTaskMembership } from "./task-conversation-memberships";
import { mainConversationMachine, clearMemoryPages, discardFeedCache, feedCacheScope, readFeedCache } from "./feed-cache";
import { clearAssistantSnapshot, filterOrdinaryPins, normalizeConversationPins, readAssistantSnapshot, writeAssistantSnapshot } from "./assistant-snapshot";
import { trackDefaultAssistantRead } from "./dictation-config";
import { useRef, useSyncExternalStore } from "react";
import { AGENTS_PAGE_COUNTS_FEATURE, agentsChanged, refreshAgentPrefs, refreshAgentSessionsOnHello, resetAgents, setAgentListMode, setPersonalPageCounts } from "./agents";
import { onRuntimeAgentChanges, onRuntimeChanges, runtimeAgents, runtimeIdentity, runtimeRemoval, runtimeSessions, SESSIONS_LOOKUP_FEATURE, SESSIONS_PAGE_COUNTS_FEATURE, setRuntimePageCounts, supportsPagedAgents } from "./runtime-list";
import { isHeldLevel } from "./attention-reads";
import { sameValue } from "./stable-lines";
import { carryGroupPreview, withBackgroundSeen, withRuntimeConversations, withSidebarCount } from "./conversation-groups";
import { SESSIONS_LIST_CHANGES_FEATURE, SESSIONS_LIST_FEATURE, type ListCounts } from "./session-list";
import { requestHome, requestHomeMachine, SESSIONS_CROSS_MACHINE_HIERARCHY_FEATURE, SESSIONS_HIERARCHY_FEATURE } from "./child-sessions";
import { SESSIONS_SIDE_FOLD_FEATURE, setSideFold } from "./side-fold";
import { applySessionDelta, assistantSessionLookup, SESSIONS_DELTA_FEATURE, sessionRefreshed, sessionSnapshot } from "./sessions-delta";
import { isCompleteSessionRow, markCompleteSessionRow } from "./complete-session-rows";
import { dueMarks, heldRows, liveMarks, markEnded, markOver, newMark, nextDue, seenCopy, settleMarks, unansweredMarks, unseen, type SeenMark, type SeenMarks } from "./seen-outbox";
import { manualRead, onManualReadChange } from "./manual-read";
import { botNews, toldCard } from "./bot-shut";
import { clearEdgeAuthReloadLock, probeEdge } from "./edge-auth";
import { RestartReadRetry } from "./restart-read-retry";
import { api, ApiError, CLIENT_FEATURES, CLIENT_PONG_TIMEOUT, CLIENT_PLATFORM, CLIENT_PROTOCOL, CLIENT_VERSION, errorText, getToken, isCompatCode, isManagerOfflineError, isTemporaryViewSession, isWriteBlockedByCompat, MIN_HUB_PROTOCOL, noteClientCompatRefusal, notifyUnauthorized, onClientCompatRefusal, resetClientCompatRefusal, credentialOwner, invalidateInFlightGets, onCredentialChange, sessionPath, type ClientCompatCode, type ClientCompatRefusal } from "./api";
import { ListBackoff } from "./read-backoff";
import { takeEarlyAssistant } from "./early-reads";
import { clientInstance, helloDeviceId } from "./device-id";
import { currentLanguage, t } from "../i18n";
import type { AgentMutes } from "./agent-groups";
import { justFinished } from "./agent-groups";
import { activityOf, sessionCan, sessionMenuActions } from "./format";
import { timeMs, timeNs } from "./times";
import { agentKey, NO_PINS, pinsOf, type AgentPins } from "./pins";
import { holdNotedSeen, onSeenVisitAccess, recordMarkedSeen, releaseOpenSeen, releaseSeen, resetSeenVisit } from "./seen-rows";
import type { TodoBoardProjection, TodoBoardRead, TodoClosedCursor, TodoReadMetadata, TodoWriteDelta } from "./todo-board-wire";
import { isBlockingBackground, type AssistantInfo, type ConversationPin, type Interaction, type Item, type Machine, type MeshHub, type Session } from "./types";
import type { Resolution } from "./answered";
import type { DelegatedAnswer, Reanswer } from "./delegate";
import { answersIn } from "./delegate-reads";
import { nextLaunchExpiry, registerLaunchRowObserver, settledLaunches } from "./launch-handoff";
import type { AgentLaunch } from "./new-agent";
import { isClosedForHistory, isSpacesSupported, makeSessionLookup, TODO_LIST_CLOSED_LIMIT, type SessionLookup, type Todo } from "./todos";
import {
  domainTaskKey,
  waitingCardRows,
  enrichDomainTaskRows,
  mergeDomainTodoRows,
  moduleFeatureEnabled,
  personalItemToTodo,
  strictClosedManagerIds,
  TASK_CARDS_WAITING,
  taskDetailEnrichmentNeeded,
  taskDomainBackboneEnabled,
  taskSummaryToTodo,
  withLinkedAgents,
  type WaitingCard,
  TASK_CONTRACTS_FEATURE,
  TASK_INCLUDE_OWNER_ROWS,
  TASK_OWNER_ROWS_HEADER,
  TASK_CLOSE_GUARD_HEADER,
  PERSONAL_TODOS_MODULE_FEATURE,
  TASK_WORKSPACE_MODULE_FEATURE,
} from "./todo-domain-wire";
import { isPreHandlerRouteAbsent } from "./task-twin";
import {
  invalidateDomainDetailCache,
  resetDomainDetailCache,
} from "./domain-detail-cache";
export { invalidateDomainDetailCache } from "./domain-detail-cache";
// currentRoster/initialRosterRead are read at call time only; the managers module already imports store, and the cycle
// is safe because neither side reads the other's binding during module evaluation.
import { currentRoster, initialRosterRead } from "./managers";
import { HANDOFF_TODO_LEGACY_GRACE_MS } from "./handoff-todo-sync";
import { releaseAttachments } from "./attachment-reads";
import { dropElicitationDraft } from "./elicitation-drafts";
import type { OutboxEntry } from "./outbox";
import { NO_LINK, RESTARTING_MS, type ConnLink } from "./connection";
import { unreachable } from "./shell";
import { setOfflineProbe } from "./feedback";
import { isExternalDirection, readDirectionTree } from "./direction-names";
import { heldChatCount, rowBelongsToAssistant, unlistedConversations } from "./conversation-origin-reads";
import { directionTreeAwaitsHello } from "./direction-tree";
import { configureMessageFeedback, resetMessageFeedback } from "./message-send";
import { afterEvent, afterHello, graceUntil, helloResumes, isResumed, NO_CURSOR, refusedDelay, RESTART_FAST_MS, retryDelay, shownConn, wsQuery, type Drop, type EventCursor } from "./reconnect";
import { wsAuthProtocols } from "./ws-auth";
import { currentCountsHub, parseCountsView, readCountsViews, reduceCountsViews, writeCountsViews, type CountsViewEvent, type KeptCountsViews } from "./counts-view";
import { forgetNodeVersions, noteNodeVersions } from "./thumb-epoch";

export type Conn = "connecting" | "online" | "offline";

export interface AnsweredCard {
  ix: Interaction;
  resolution: Resolution;
  /** The hub said it was answered already: the resolution is the answer that took effect, not what was just sent. */
  already?: boolean;
  /** When this page answered it (Date.now(), set by endInteraction): views/assistant/answered-lookup.ts compares it
   *  with the agent's state_since. */
  at?: number;
  /** Handed back to the computer (dismiss; or the hub says it was handed back already): its agent still waits there,
   *  so answered-lookup does not count it as answered (#4877). */
  handedBack?: boolean;
  /** The hub has withdrawn the card (its interaction_resolved came, or it was over already): until then a sessions push
   *  that still says needs_you may be from before the answer took (#4877). */
  withdrawn?: boolean;
}

export interface State {
  conn: Conn;
  /** What is behind `conn` once it dropped: since when, the next try, a restart, the network (lib/connection.ts). */
  link: ConnLink;
  version: string;
  /** Hub protocol contract decoded from hello (0 when omitted by an older Hub). */
  hubProtocol: number;
  minClientProtocol: number;
  minAppBuild: number;
  /** Set when Hub admission rejects this tab with app_too_old or hub_too_old. */
  compatIssue: ClientCompatRefusal | null;
  /** What the hub can do (hello `features`): terminal_stream, terminal_control… */
  features: string[];
  /** Whether the hub's push grading switch is enabled (`hello.push_grading` / `push_grading` event). */
  pushGrading: boolean;
  /** Whether the active credential is a temporary read-only session (`hello.read_only` or `jv_` link). */
  readOnlySession: boolean;
  /** RFC3339 expiry timestamp announced by the hub for a read-only session (`hello.expires_at`). */
  readOnlyExpiresAt: string;
  /** Optional cross-origin sandbox host advertised by `hello.sandbox_origin` for Lane 2C dual-iframe proxy. */
  sandboxOrigin: string;
  /** This hub's name and its interconnected group (docs/archive/operations/plan-hub-mesh.md 2.6); empty on older hubs. */
  hubName: string;
  mesh: MeshHub[];
  machines: Machine[];
  sessions: Record<string, Session[]>;
  /** Compact list rows never overwrite a chat's complete details in sessions. */
  sessionSummaries: Session[];
  /** Scoped Agents-only list rows (`runtimeAgents`), included in task agent linking and lookup. */
  agentSummaries: Session[];
  sessionCounts: ListCounts | null;
  /** The last accepted counts view of each hub and manager (lib/counts-view.ts). */
  countsViews: KeptCountsViews;
  /** List rows of open tasks' agents the Agents window does not hold, by runtimeIdentity (#3274): the list's deltas
   *  for them and an exact lookup for one no list has, so a task's state never reads a missing agent as stopped. */
  taskRows: Record<string, Session>;
  /** Finished agents this page marked seen that the hub has not recorded yet, by runtimeIdentity (lib/seen-outbox.ts):
   *  the rows in `sessions` and `sessionSummaries` are held seen meanwhile, the paged list's rows by the row itself. */
  seen: SeenMarks;
  interactions: Interaction[];
  /** Cards this page just answered, by interaction id: shown answered (with the picks) for a moment, not clickable. */
  answered: Record<string, AnsweredCard>;
  /** Questions the assistant answered for the user while this page watched, by interaction id: shown in their chat,
   *  with "Change answer", until closed (lib/delegate.ts). */
  delegated: Record<string, DelegatedAnswer>;
  /** What the user changed a delegated answer to, by interaction id (interaction_reanswered or this page's own). */
  reanswered: Record<string, Reanswer>;
  assistant: AssistantInfo | null;
  startupMain?: { sessionID: string; machineID: string; manager: string; owner: string };
  assistantError: string | null;
  /** Confirmed Labs receipts for the shown assistant. Null is an older hub, undefined is still loading. */
  labsSeen: string[] | null | undefined;
  mutes: AgentMutes;
  /** Pinned spaces / agents (GET /pins): the top of the Agents list. */
  pins: AgentPins;
  loaded: boolean;
  /** Monotonic account reset generation (reset()); clears login-scoped observations. */
  rev: number;
  launches: Record<string, AgentLaunch>;
  /** Messages other pages sent for a conversation (`mid/sid`), shown there until the transcript has them (lib/outbox.ts). */
  outbox: Record<string, OutboxEntry[]>;
  todos: Todo[];
  /** Rows appended by the closed-history cursor, also included in todos for links and detail. */
  olderClosedTodos: Todo[];
  /** Optional `shared_blockers` summary from GET /todos under todos_v2 (#14728); parsed lazily by the To-dos view. */
  sharedBlockers: unknown[];
  /** Per-manager cursors for closed rows older than the bounded default list (#15683). */
  closedCursors: Record<string, TodoClosedCursor>;
  closedLoading: boolean;
  closedErrors: Partial<Record<string, { cursor: string; message: string }>>;
  /** Optional server-computed `board` projection tree from GET /todos under todos_v2 (#15800). */
  todoBoard: TodoBoardProjection | null;
  /** Per-assistant boards from the same response as the rows and the merged board. */
  boardsByManager?: Readonly<NonNullable<TodoBoardRead["boards_by_manager"]>>;
  /** A scoped read is only used while the hub omits boards_by_manager. */
  scopedTodoBoard?: { manager: string; board: TodoBoardProjection | null; countRevision?: string | null };
  todoRead?: TodoReadMetadata & Pick<TodoBoardRead, "settings_revisions_by_manager" | "count_revision" | "count_revisions_by_manager">;
  todosSupported: boolean;
  todosLoaded: boolean;
  todosRecovering?: boolean;
  /** Highest to-do write sequence of the list held; 0 from an older hub. */
  todoWriteSeq: number;
  /** A complete list read is under way, so a missing row is not proof of deletion yet. */
  todoRefreshing: boolean;
  /** When an unknown todo id was first seen by the immediate-refetch path (legacy grace window). */
  todoFirstSeen: Record<string, number>;
  /** When the explicit refetch for an unknown todo id last completed successfully. */
  todoRefetchDone: Record<string, number>;
  /** Ids the list left out that GET /todos/{id} answered 404 for: deleted on the hub, the only proof a card may say so. */
  todoGone: Record<string, true>;
  todosError: string | null;
  spacesSupported: boolean;
  /** Revision of card-only session hints that are not part of the immutable state snapshots. */
  cardRowVersion: number;
}

function currentAssistantSnapshot(page: string) {
  const kept = readAssistantSnapshot(page);
  if (kept && !page && defaultKnown() && kept.manager && kept.manager !== defaultManager()) {
    clearAssistantSnapshot(page);
    return null;
  }
  if (kept && !kept.assistant.manager && kept.manager) kept.assistant.manager = kept.manager;
  return kept;
}

const initialAssistantPage = chosenManager() ?? "";
const initialAssistant = currentAssistantSnapshot(initialAssistantPage);
let restoredAssistant = initialAssistant ? { page: initialAssistantPage, manager: initialAssistant.manager } : null;
let defaultAssistantRetry = "";

function emptyTodoRead(supported = true, loaded = false) {
  return {
    todos: [],
    olderClosedTodos: [],
    sharedBlockers: [],
    closedCursors: {},
    closedLoading: false,
    closedErrors: {},
    todoBoard: null,
    boardsByManager: undefined,
    scopedTodoBoard: undefined,
    todoRead: undefined,
    todosSupported: supported,
    todosLoaded: loaded,
    todoWriteSeq: 0,
    todoRefreshing: false,
    todoFirstSeen: {},
    todoRefetchDone: {},
    todoGone: {},
    todosError: null, todosRecovering: false,
    spacesSupported: supported,
  cardRowVersion: 0,
  };
}

let state: State = {
  conn: "connecting",
  link: { ...NO_LINK, networkUp: networkUp() },
  version: "",
  hubProtocol: 0,
  minClientProtocol: 0,
  minAppBuild: 0,
  compatIssue: null,
  features: [],
  pushGrading: false,
  readOnlySession: isTemporaryViewSession(),
  readOnlyExpiresAt: "",
  sandboxOrigin: "",
  hubName: "",
  mesh: [],
  machines: [],
  sessions: {},
  sessionSummaries: [],
  agentSummaries: [],
  sessionCounts: null,
  countsViews: readCountsViews(),
  taskRows: {},
  seen: {},
  interactions: [],
  answered: {},
  delegated: {},
  reanswered: {},
  assistant: initialAssistant?.assistant ?? null,
  assistantError: null,
  labsSeen: initialAssistant?.assistant.labs_seen,
  mutes: { spaces: [], sessions: [], allowed: [] },
  pins: NO_PINS,
  loaded: false,
  rev: 0,
  launches: {},
  outbox: {},
  ...emptyTodoRead(),
};

const listeners = new Set<() => void>();

// What a hub push changes is in `state` at once (getState, the code after it), but the views hear of it once per
// animation frame: a busy hub sends a burst of frames each tick (machines, every machine's sessions, each pending
// card), and telling the views after each one rendered the page that many times. Everything else (a click, an answer
// coming back) still tells them at once: an optimistic update is on screen before the code after it reads the page.
let pushing = false;
let notifyFrame: number | undefined;
let notifyTimer: ReturnType<typeof setTimeout> | undefined;
// a hidden tab runs no animation frames: the timer tells the views in the end anyway
const NOTIFY_FALLBACK_MS = 100;

// Derived passes deferred during WebSocket bursts (`pushing === true`) and drained once per frame
// right before `notify()`, or immediately on any state/seen-visit read, non-pushing `set()`, `hello`, or `error`.
let pendingLink = false;
let pendingSeeViewed = false;
const pendingNotedMachines = new Set<string>();
let pendingNotedSummaries = false;
let flushingDerived = false;
let inSeeViewed = false;

type LegacyTodosSnapshotMeta = Pick<TodosListAnswer, "boards_by_manager" | "count_revisions_by_manager" | "closed_cursors">;

const reconcileMeta: [
  number,
  [boolean, LegacyTodosSnapshotMeta | null, readonly Todo[]]?,
  Todo?,
] = [0];

/** Authoritative snapshot/write metadata for lazy draft reconciliation: [ixSeq, todoSnap, todoWrite]. */
export const storeReconcileState = (): readonly [
  number,
  (readonly [boolean, LegacyTodosSnapshotMeta | null, readonly Todo[]])?,
  Todo?,
] => reconcileMeta;

let linkRuns = 0;
let linkSliceScans = 0;
let notedRuns = 0;
let seeViewedRuns = 0;

/** Tests only: counters for incremental linkTaskAgents passes, slice re-indexes, and coalesced derived flushes. */
export function storePerfStatsForTests() {
  return { linkRuns, linkSliceScans, notedRuns, seeViewedRuns };
}

function* notedSessionRows(next: State, machines: readonly string[], summaries: boolean) {
  for (const mid of machines) {
    const rows = next.sessions[mid];
    if (rows) yield* rows;
  }
  if (summaries) yield* next.sessionSummaries;
}

function flushDerived() {
  if (flushingDerived || (!pendingLink && !pendingSeeViewed && !pendingNotedMachines.size && !pendingNotedSummaries)) return;
  flushingDerived = true;
  try {
    while (pendingLink || pendingSeeViewed || pendingNotedMachines.size || pendingNotedSummaries) {
      if (pendingLink) {
        pendingLink = false;
        state = linkTaskAgents(state);
      }
      if (pendingSeeViewed) {
        pendingSeeViewed = false;
        seeViewedRuns++;
        const wasPushing = pushing;
        pushing = true;
        inSeeViewed = true;
        try {
          seeViewed(false);
        } finally {
          inSeeViewed = false;
          pushing = wasPushing;
        }
      }
      if (pendingNotedMachines.size || pendingNotedSummaries) {
        const machines = [...pendingNotedMachines];
        const summaries = pendingNotedSummaries;
        pendingNotedMachines.clear();
        pendingNotedSummaries = false;
        notedRuns++;
        holdNotedSeen(notedSessionRows(state, machines, summaries));
      }
    }
  } finally {
    flushingDerived = false;
  }
}

onSeenVisitAccess(flushDerived);

function notify() {
  flushDerived();
  if (notifyFrame !== undefined) cancelAnimationFrame(notifyFrame);
  clearTimeout(notifyTimer);
  notifyFrame = notifyTimer = undefined;
  listeners.forEach((l) => l());
}

function notifySoon() {
  if (notifyTimer !== undefined) return;
  notifyTimer = setTimeout(notify, NOTIFY_FALLBACK_MS);
  if (typeof requestAnimationFrame === "function") notifyFrame = requestAnimationFrame(notify);
}

function set(patch: Partial<State>) {
  const prev = state;
  const next = { ...state, ...patch };
  // Most sessions never encounter a deletion: only filter affected collections once one is known.
  if (hasDeletedConversations()) {
    for (const [mid, list] of Object.entries(patch.sessions ?? {})) {
      if (!list.every(availableConversation)) next.sessions = { ...next.sessions, [mid]: list.filter(availableConversation) };
    }
    if (patch.sessionSummaries?.every(availableConversation) === false) next.sessionSummaries = next.sessionSummaries.filter(availableConversation);
    if (patch.agentSummaries?.every(availableConversation) === false) next.agentSummaries = next.agentSummaries.filter(availableConversation);
    if (patch.assistant?.conversations.every(availableConversation) === false) next.assistant = { ...patch.assistant, conversations: patch.assistant.conversations.filter(availableConversation) };
  }
  state = holdSeen(next, patch);
  state = settleLaunchState(state, patch);
  if ("todos" in patch || "sessions" in patch || "sessionSummaries" in patch || "agentSummaries" in patch || "taskRows" in patch) pendingLink = true;
  if (!inSeeViewed && viewed.size && ("sessions" in patch || "sessionSummaries" in patch || "assistant" in patch)) pendingSeeViewed = true;
  if ("sessions" in patch) {
    for (const [mid, rows] of Object.entries(state.sessions)) {
      if (rows !== prev.sessions[mid]) pendingNotedMachines.add(mid);
    }
  }
  if ("sessionSummaries" in patch && state.sessionSummaries !== prev.sessionSummaries) pendingNotedSummaries = true;
  if (pushing) {
    notifySoon();
  } else {
    flushDerived();
    notify();
  }
}

interface LinkSliceCache {
  rows: readonly Session[];
  linked: Session[];
}
const machineLinkCache = new Map<string, LinkSliceCache>();
let summaryLinkCache: LinkSliceCache | null = null;
let agentSummaryLinkCache: LinkSliceCache | null = null;
let taskRowLinkCache: { rows: Record<string, Session>; linked: Session[] } | null = null;
let lastSessionsRef: Record<string, Session[]> | null = null;
let lastLinkedMachineOrder: string[] = [];
let lastLinkedTodos: readonly Todo[] | null = null;
let lastLinkedManager = "";

function isLinkedSession(s: Session): boolean {
  return !s.deleted && Boolean(s.todo?.id || s.completed_todo?.id);
}

function extractLinked(rows: readonly Session[]): Session[] {
  linkSliceScans++;
  return rows.filter(isLinkedSession);
}

function sameLinkSession(a: Session, b: Session): boolean {
  return a === b || (
    a.machine_id === b.machine_id
    && a.session_id === b.session_id
    && a.manager === b.manager
    && (a.todo?.id || "") === (b.todo?.id || "")
    && (a.completed_todo?.id || "") === (b.completed_todo?.id || "")
    && (a.started_at ?? "") === (b.started_at ?? "")
    && (a.title || "") === (b.title || "")
    && (a.cwd || "") === (b.cwd || "")
    && (a.agent || "") === (b.agent || "")
  );
}

function sameLinkedList(a: readonly Session[], b: readonly Session[]): boolean {
  if (a === b) return true;
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (!sameLinkSession(a[i], b[i])) return false;
  return true;
}

function resetLinkIndex() {
  machineLinkCache.clear();
  summaryLinkCache = agentSummaryLinkCache = taskRowLinkCache = null;
  lastSessionsRef = null;
  lastLinkedMachineOrder = [];
  lastLinkedTodos = null;
  lastLinkedManager = "";
}

function* cachedLinkedSessions() {
  for (const mid of lastLinkedMachineOrder) {
    const entry = machineLinkCache.get(mid);
    if (entry?.linked.length) yield* entry.linked;
  }
  if (summaryLinkCache?.linked.length) yield* summaryLinkCache.linked;
  if (agentSummaryLinkCache?.linked.length) yield* agentSummaryLinkCache.linked;
  if (taskRowLinkCache?.linked.length) yield* taskRowLinkCache.linked;
}

/** Core summary rows get their Agents from the sessions' own task links (withLinkedAgents): the same rows while the
 *  links stay the same. Per-source linked slices are cached so only changed collections are re-indexed. */
function linkTaskAgents(next: State): State {
  linkRuns++;
  if (!next.todos.length) {
    lastLinkedTodos = next.todos;
    return next;
  }
  let slicesChanged = false;
  if (next.sessions !== lastSessionsRef) {
    const mids = Object.keys(next.sessions);
    const linkedOrder: string[] = [];
    for (const mid of mids) {
      const rows = next.sessions[mid];
      const prev = machineLinkCache.get(mid);
      let linked: Session[];
      if (prev && prev.rows === rows) {
        linked = prev.linked;
      } else {
        linked = extractLinked(rows);
        if (prev ? !sameLinkedList(prev.linked, linked) : linked.length > 0) slicesChanged = true;
        machineLinkCache.set(mid, { rows, linked });
      }
      if (linked.length) linkedOrder.push(mid);
    }
    if (machineLinkCache.size !== mids.length) {
      for (const mid of machineLinkCache.keys()) {
        if (!Object.hasOwn(next.sessions, mid)) {
          if (machineLinkCache.get(mid)!.linked.length) slicesChanged = true;
          machineLinkCache.delete(mid);
        }
      }
    }
    if (
      linkedOrder.length !== lastLinkedMachineOrder.length
      || linkedOrder.some((mid, i) => mid !== lastLinkedMachineOrder[i])
    ) slicesChanged = true;
    lastLinkedMachineOrder = linkedOrder;
    lastSessionsRef = next.sessions;
  }
  if (!summaryLinkCache || summaryLinkCache.rows !== next.sessionSummaries) {
    const linked = extractLinked(next.sessionSummaries);
    if (summaryLinkCache ? !sameLinkedList(summaryLinkCache.linked, linked) : linked.length > 0) slicesChanged = true;
    summaryLinkCache = { rows: next.sessionSummaries, linked };
  }
  if (!agentSummaryLinkCache || agentSummaryLinkCache.rows !== next.agentSummaries) {
    const linked = extractLinked(next.agentSummaries);
    if (agentSummaryLinkCache ? !sameLinkedList(agentSummaryLinkCache.linked, linked) : linked.length > 0) slicesChanged = true;
    agentSummaryLinkCache = { rows: next.agentSummaries, linked };
  }
  if (!taskRowLinkCache || taskRowLinkCache.rows !== next.taskRows) {
    const linked = extractLinked(Object.values(next.taskRows));
    if (taskRowLinkCache ? !sameLinkedList(taskRowLinkCache.linked, linked) : linked.length > 0) slicesChanged = true;
    taskRowLinkCache = { rows: next.taskRows, linked };
  }
  const mgr = defaultManager();
  if (!slicesChanged && next.todos === lastLinkedTodos && mgr === lastLinkedManager) return next;
  const todos = withLinkedAgents(next.todos, cachedLinkedSessions());
  lastLinkedTodos = todos;
  lastLinkedManager = mgr;
  return todos === next.todos ? next : { ...next, todos };
}

let handoffTimer: ReturnType<typeof setTimeout> | undefined;

function scheduleLaunchExpiry(launches: Record<string, AgentLaunch>, now: number) {
  clearTimeout(handoffTimer);
  handoffTimer = undefined;
  const delay = nextLaunchExpiry(launches, now);
  if (delay === undefined) return;
  handoffTimer = setTimeout(() => {
    handoffTimer = undefined;
    const rows = [...Object.values(state.sessions).flat(), ...state.sessionSummaries];
    const next = settledLaunches(state.launches, rows, Date.now());
    if (next !== state.launches) set({ launches: next });
  }, delay + 10);
}

/** Settles ready launch handoffs once hub session rows confirm working / terminal state or the handoff window expires (#12380). */
function settleLaunchState(next: State, patch: Partial<State>): State {
  if (!Object.keys(next.launches).length || !("sessions" in patch || "sessionSummaries" in patch || "launches" in patch)) return next;
  const now = Date.now();
  const rows = [...Object.values(next.sessions).flat(), ...next.sessionSummaries];
  const launches = settledLaunches(next.launches, rows, now);
  scheduleLaunchExpiry(launches, now);
  return launches === next.launches ? next : { ...next, launches };
}

registerLaunchRowObserver((rows) => {
  if (!Object.keys(state.launches).length) return;
  const launches = settledLaunches(state.launches, rows, Date.now());
  if (launches !== state.launches) set({ launches });
});

/** Rows whose seen mark still holds them are shown seen, whichever way they came in (a push, a page of the list, an
 *  HTTP answer). A mark the hub's rows show recorded settles (it holds only rows read before, for SEEN_SETTLE_MS: the
 *  sidebar's own list may not have read since); one whose agent moved on (a new turn, work, a question) goes
 *  (lib/seen-outbox.ts). */
function holdSeen(next: State, patch: Partial<State>): State {
  if (!Object.keys(next.seen).length || !("sessions" in patch || "sessionSummaries" in patch || "agentSummaries" in patch || "assistant" in patch || "seen" in patch)) return next;
  const now = Date.now();
  let marks = liveMarks(next.seen, now);
  for (const rows of Object.values(next.sessions)) marks = settleMarks(rows, marks, now);
  marks = settleMarks(next.sessionSummaries, marks, now);
  marks = settleMarks(next.agentSummaries, marks, now);
  const sessions: Record<string, Session[]> = {};
  let changed = false;
  for (const [mid, rows] of Object.entries(next.sessions)) {
    sessions[mid] = heldRows(rows, marks, now);
    changed ||= sessions[mid] !== rows;
  }
  const summaries = heldRows(next.sessionSummaries, marks, now);
  const agentSummaries = heldRows(next.agentSummaries, marks, now);
  const assistant = next.assistant;
  const conversations = assistant ? heldRows(assistant.conversations, marks, now) : undefined;
  return {
    ...next,
    seen: marks,
    ...(changed ? { sessions } : {}),
    ...(summaries !== next.sessionSummaries ? { sessionSummaries: summaries } : {}),
    ...(agentSummaries !== next.agentSummaries ? { agentSummaries } : {}),
    ...(assistant && conversations && conversations !== assistant.conversations ? { assistant: { ...assistant, conversations } } : {}),
  };
}

let listedFull = new Map<string, Session>();
export const rowHints = new Map<string, Session>();
const ROW_HINT_LIMIT = 100;
runtimeSessions.subscribe(() => {
  const { rows, counts } = runtimeSessions.getSnapshot();
  const rowsChanged = rows !== state.sessionSummaries;
  if (rowsChanged) botNews({ chats: rows });
  if (rowsChanged && !runtimeSessions.isSummary()) {
    const next = new Map(rows.map((row) => [runtimeIdentity(row), row]));
    applyCompleteSessions(rows.filter((row) => listedFull.get(runtimeIdentity(row)) !== row));
    listedFull = next;
  }
  const sessions = rowsChanged ? evictUnlistedSessions(rows) : undefined;
  if (rowsChanged || counts !== state.sessionCounts || sessions) {
    set({ sessionSummaries: rows, sessionCounts: counts, ...(sessions && { sessions }) });
  }
});
function evictUnlistedSessions(rows: Session[]): Record<string, Session[]> | undefined {
  if (!runtimeSessions.isSummary() || !rows.length) return undefined;
  const live = new Set<string>();
  for (const row of rows) if (!row.unlisted) live.add(runtimeIdentity(row));
  if (!live.size) return undefined;
  let next: Record<string, Session[]> | undefined;
  for (const [mid, list] of Object.entries(state.sessions)) {
    const kept = list.filter((s) => !(s.unlisted && live.has(runtimeIdentity(s))));
    if (kept.length !== list.length) (next ??= { ...state.sessions })[mid] = kept;
  }
  return next;
}

// readFirst / rebaseline rows never reach onDelta; follow them too so a conversation the held /assistant answer does
// not list is read again (same-manager machines included), instead of waiting for a reload (#31841), and open task
// rows refresh their cached session state on rebaseline as well.
runtimeSessions.setBaselineListener((rows) => {
  followConversations(rows);
  keepTaskRows(rows);
  void lookUpTaskAgents();
});
runtimeAgents.subscribe(() => {
  const { rows } = runtimeAgents.getSnapshot();
  if (rows.length) holdNotedSeen(rows);
  if (rows !== state.agentSummaries) set({ agentSummaries: rows });
});
runtimeAgents.setBaselineListener((rows) => {
  keepTaskRows(rows);
  void lookUpTaskAgents();
});
onRuntimeAgentChanges((upsert) => {
  for (const row of upsert) if (rowHints.has(runtimeIdentity(row))) rowHints.set(runtimeIdentity(row), row);
  // A scoped agents_only removal can mean the row left the Agents filter while staying in /sessions, so only upsert.
  keepTaskRows(upsert);
});
onRuntimeChanges((upsert, remove) => {
  botNews({ chats: upsert, change: true });
  for (const row of upsert) if (rowHints.has(runtimeIdentity(row))) rowHints.set(runtimeIdentity(row), row);
  // Older paged hubs return complete rows. Update only details already retained; never materialize the delta backlog.
  const summary = runtimeSessions.isSummary();
  // A paged list has no folded rows: one that leaves it because the hub folds it now still has its open chat (#50239).
  const known = new Set(Object.values(state.sessions).flat().filter((row) => !summary || row.folded_under).map(runtimeIdentity));
  const updates = summary ? [] : upsert.filter((row) => known.has(runtimeIdentity(row)));
  const sessions = evictUnlistedSessions(upsert);
  if (sessions) set({ sessions });
  applyCompleteSessions(updates, summary ? remove.filter((id) => !known.has(runtimeRemoval(id))) : remove);
  followConversations(upsert);
  keepTaskRows(upsert, remove.map(runtimeRemoval));
  cardRowsChanged(upsert, remove.map(runtimeRemoval));
});

/** What a summary row (`waiting` present) says by leaving a field out: none (docs/protocol/protocol.md "Summary rows"). */
const SUMMARY_FLAGS = [
  "unseen_result", "view", "locallySeen", "quiet", "awaits_reply", "starting", "awaiting_first_message", "start_error", "start_error_code",
  "turn_error", "turn_error_kind", "turn_error_code", "turn_error_resets_at", "turn_error_resumes",
  "background_working", "background_waiting", "background_stalled_since",
  "background_count", "running_subagents", "running_workflows", "background_tasks_count", "workflow_progress",
] as const;

/** Drops stale blocking entries from a retained `background` detail array when a summary row reports zero active
 *  background tasks (#33727), keeping non-blocking daemons and preserving entries whose kind is still counted. */
function pruneSummaryBackground(background: Session["background"], summary: Session): Session["background"] {
  if (!background?.length) return background;
  const noBlockingTasks = (summary.background_count ?? 0) === 0 && !summary.background_working && !summary.background_waiting;
  if (summary.background_tasks_count === 0 && noBlockingTasks) {
    const next = background.filter((b) => !isBlockingBackground(b));
    return next.length ? next : undefined;
  }
  if (summary.background_tasks_count === 0) {
    const next = background.filter((b) => !isBlockingBackground(b) || b.kind === "workflow" || b.kind === "agent");
    return next.length ? next : undefined;
  }
  if (summary.background_count === 0 && noBlockingTasks) {
    const next = background.filter((b) => !isBlockingBackground(b));
    return next.length ? next : undefined;
  }
  return background;
}

function clearUnlistedFallback(next: Session, src: Session, incoming: Session) {
  if (!src.unlisted || incoming.unlisted) return;
  delete next.unlisted;
  for (const k of ["capabilities", "can_fork", "read_only_reason"] as const) {
    if (incoming[k] === undefined) delete next[k];
  }
}

/** `row` as a changed list row says it is now: a complete row is the row; a summary row goes over the fields it
 *  carries (state, last words, markers) and drops stale blocking background tasks when its counts say none remain,
 *  while details it never carries (queued) stay. */
export function listedOver(row: Session, listed: Session): Session {
  if (typeof listed.waiting !== "boolean") return sameValue(listed, row) ? row : listed;
  const next: Session = { ...row, ...listed };
  clearUnlistedFallback(next, row, listed);
  for (const key of SUMMARY_FLAGS) if (listed[key] === undefined) delete next[key];
  const background = pruneSummaryBackground(next.background, listed);
  if (background === undefined) delete next.background;
  else next.background = background;
  return sameValue(next, row) ? row : next;
}

/** The assistant's conversations follow the list's changed rows (#9049). A socket in list mode (`sessions_list`) gets
 *  hints, never `sessions` / `sessions_delta`, so nothing else moves them: the Persona sidebar and All chats kept the
 *  state of the last /assistant read, and a conversation read mid-turn kept spinning after its turn had ended until a
 *  reload, a send or opening it. Its row in the conversations and the detail kept of it (which those lists lay over
 *  them) both take the change; no other row is made or kept from them. A conversation the held answer does not list
 *  (one another client made) has the answer read again instead (askAboutUnlisted, #10190). */
function followConversations(upsert: Session[]) {
  const a = state.assistant;
  if (!a || !upsert.length) return;
  // A hub stamps each row with its manager: the same manager's conversations on another computer belong to this
  // page's answer too (#31841). Rows without manager fall back to the single-machine rule.
  const admitted = upsert.filter((row) => rowBelongsToAssistant(a, row));
  if (!admitted.length) return;
  askAboutUnlisted(admitted);
  // Assistant conversation ids are globally unique, so the overlay map stays id-keyed; the kept details below stay
  // host-machine-only because state.sessions is per machine.
  const changed = new Map<string, Session>();
  for (const row of admitted) changed.set(row.session_id, row);
  const ids = new Set(a.conversations.map((c) => c.session_id));
  let moved = false;
  const conversations = a.conversations.map((c) => {
    const row = changed.get(c.session_id);
    const next = row ? listedOver(c, row) : c;
    if (next !== c) moved = true;
    return next;
  });
  // A complete list's rows went to the kept details already (applyCompleteSessions above).
  const kept = state.sessions[a.machine_id];
  let keptMoved = false;
  const nextKept = !kept || !runtimeSessions.isSummary() ? kept : kept.map((s) => {
    const row = changed.get(s.session_id);
    if (!row || row.machine_id !== a.machine_id || !(s.assistant || ids.has(s.session_id))) return s;
    const next = listedOver(s, row);
    if (next !== s) keptMoved = true;
    return next;
  });
  if (!moved && !keptMoved) return;
  set({
    ...(moved ? { assistant: withRuntimeConversations(a, conversations) } : {}),
    ...(keptMoved && nextKept ? { sessions: { ...state.sessions, [a.machine_id]: nextKept } } : {}),
  });
}

/** The runtime identities of the open tasks' active agents, mapped to their latest `linked_at`. */
function openTaskAgents(): Map<string, string> {
  flushDerived();
  const out = new Map<string, string>();
  for (const todo of state.todos) {
    if (todo.done_at) continue;
    for (const a of todo.agents ?? []) {
      if (a.released_at || a.dismissed_at || a.start_error || !a.machine_id || !a.session_id) continue;
      const id = runtimeIdentity({ machine_id: a.machine_id, session_id: a.session_id } as Session);
      const linkedAt = a.linked_at ?? "";
      const prev = out.get(id);
      if (prev === undefined || linkedAt > prev) out.set(id, linkedAt);
    }
  }
  return out;
}

/** Keeps the list's newest rows of open tasks' agents (`taskRows`), whether the Agents window holds them or not. */
function keepTaskRows(upsert: Session[], remove: string[] = []) {
  const agents = openTaskAgents();
  let rows = state.taskRows;
  let missesChanged = false;
  const change = () => { if (rows === state.taskRows) rows = { ...rows }; };
  for (const row of upsert) {
    const id = runtimeIdentity(row);
    if (taskRowMisses.delete(id)) missesChanged = true;
    if (agents.has(id) && rows[id] !== row) { change(); rows[id] = row; }
  }
  for (const id of remove) if (id in rows) { change(); delete rows[id]; }
  for (const id of Object.keys(rows)) if (!agents.has(id)) { change(); delete rows[id]; }
  for (const id of taskRowMisses.keys()) if (!agents.has(id)) { taskRowMisses.delete(id); missesChanged = true; }
  if (missesChanged) scheduleTaskLookupRetry();
  if (rows !== state.taskRows) set({ taskRows: rows });
}

/** `base`, and for an agent it does not have, the list's row of an open task's agent (`taskRows`). */
export function withTaskRows(base: SessionLookup, rows: Record<string, Session>): SessionLookup {
  return (mid, sid) => base(mid, sid) ?? rows[runtimeIdentity({ machine_id: mid, session_id: sid } as Session)];
}

/** The newest of two list rows for the same session, comparing rev and then full-precision updated_at. */
function newerListRow(a: Session | undefined, b: Session | undefined): Session | undefined {
  if (!a || !b || a === b) return a ?? b;
  const aRev = a.rev ?? 0, bRev = b.rev ?? 0;
  if (bRev !== aRev) return bRev > aRev ? b : a;
  const aAt = timeNs(a.updated_at) ?? 0n, bAt = timeNs(b.updated_at) ?? 0n;
  if (bAt !== aAt) return bAt > aAt ? b : a;
  return a;
}

/** Live session rows for Assistant trays and waiting counts: in list mode, the deduplicated union of
 *  `sessionSummaries`, `agentSummaries` and `taskRows` (newest list row per session) so manual Agents in the Agents
 *  window and task Agents outside the 50-row unfiltered page stay visible and fold their child sessions. */
export function assistantSessionRows(
  s: Pick<State, "features" | "sessions" | "sessionSummaries"> & { agentSummaries?: Session[]; taskRows?: Record<string, Session> },
): Session[] {
  if (!s.features.includes(SESSIONS_LIST_FEATURE)) return Object.values(s.sessions).flat();
  const agents = s.agentSummaries ?? [];
  const tasks = Object.values(s.taskRows ?? {});
  if (!agents.length && !tasks.length) return s.sessionSummaries;
  const byId = new Map<string, Session>();
  const add = (row: Session) => {
    if (row.deleted) return;
    const id = runtimeIdentity(row);
    byId.set(id, newerListRow(byId.get(id), row)!);
  };
  for (const row of s.sessionSummaries) add(row);
  for (const row of agents) add(row);
  for (const row of tasks) add(row);
  return [...byId.values()];
}

/** How a task's agents are now, for its status, card and pill (#3274): the newest of the list's row (the unfiltered
 *  window, the Agents-only window, or `taskRows`, which the list's deltas keep current) and the chat's complete row,
 *  which stops being refreshed once its chat closes. The complete row stands while it says the same about the agent's
 *  state, for its subagents and steps. */
export function taskSessionLookup(s: Pick<State, "sessions" | "sessionSummaries" | "taskRows"> & { agentSummaries?: Session[] }): SessionLookup {
  const full = makeSessionLookup(s.sessions);
  const summaries = s.sessionSummaries.length ? makeSessionLookup(s.sessionSummaries) : undefined;
  const agents = s.agentSummaries?.length ? makeSessionLookup(s.agentSummaries) : undefined;
  const listed: SessionLookup = (mid, sid) => {
    const id = runtimeIdentity({ machine_id: mid, session_id: sid } as Session);
    return newerListRow(newerListRow(summaries?.(mid, sid), agents?.(mid, sid)), s.taskRows[id]);
  };
  return (mid, sid) => {
    const detail = full(mid, sid);
    const row = listed(mid, sid);
    if (!row || !detail || row === detail) return row ?? detail;
    const detailRev = detail.rev ?? 0, rowRev = row.rev ?? 0;
    if (detailRev > rowRev) return detail;
    if (rowRev > detailRev) return row;
    // New summaries carry all the tray's live work metadata. A same-state update can change counts/phase/progress
    // without changing work or pending cards; never let an older open-chat snapshot hide it.
    if (row.background_tasks_count !== undefined) return row;
    const detailAt = timeNs(detail.updated_at) ?? 0n, rowAt = timeNs(row.updated_at) ?? 0n;
    if (rowAt > detailAt) return row;
    const same = row.state === detail.state && !!row.background_working === !!detail.background_working
      && (row.pending_interactions ?? 0) === (detail.pending_interactions ?? 0) && sameValue(row.work, detail.work);
    return same ? detail : row;
  };
}

type TaskRowMiss = [tries: number, nextAt: number, linkedAt: string, transient: boolean];
const taskRowsInFlight = new Set<string>();
const taskRowMisses = new Map<string, TaskRowMiss>();
const TASK_LOOKUPS_AT_ONCE = 4;
const TASK_LOOKUP_BACKOFF_MS = [2_000, 5_000, 15_000, 60_000] as const;
let taskLookupGeneration = 0;
let taskLookupTimer: ReturnType<typeof setTimeout> | undefined;

function resetTaskLookupState() {
  taskLookupGeneration++;
  taskRowsInFlight.clear();
  taskRowMisses.clear();
  scheduleTaskLookupRetry();
}

function wakeTaskLookupsForOnlineMachines(prev: readonly Machine[], next: readonly Machine[]) {
  if (!taskRowMisses.size) return;
  let woke = false;
  for (const m of next) {
    if (!m.online || prev.some((p) => p.id === m.id && p.online)) continue;
    for (const id of taskRowMisses.keys()) if ((JSON.parse(id) as [string])[0] === m.id) { taskRowMisses.delete(id); woke = true; }
  }
  if (woke) void lookUpTaskAgents();
}

function setMachines(raw: Machine[] | null) {
  machinesRev++;
  const prev = state.machines;
  const next = receivedMachines(raw);
  set({ machines: next });
  wakeTaskLookupsForOnlineMachines(prev, next);
}

function scheduleTaskLookupRetry() {
  clearTimeout(taskLookupTimer);
  taskLookupTimer = undefined;
  let earliest = Infinity;
  for (const [tries, nextAt, , transient] of taskRowMisses.values()) if ((transient || tries <= 4) && nextAt < earliest) earliest = nextAt;
  if (!Number.isFinite(earliest)) return;
  const gen = taskLookupGeneration;
  taskLookupTimer = setTimeout(() => {
    taskLookupTimer = undefined;
    if (gen === taskLookupGeneration) void lookUpTaskAgents();
  }, Math.max(0, earliest - Date.now()));
}

/** An open task's agent that no list row or chat detail has (outside the Agents window and quiet since it loaded):
 *  exact lookups (`sessions_lookup`), bounded in concurrency and applied as a single batch, then list deltas keep them (#3274).
 *  Authoritative empty answers back off through 2s/5s/15s/60s (4 retries, 82s window) before capping; transient errors
 *  keep retrying at the 60s floor and wake on any hello. */
async function lookUpTaskAgents() {
  if (!state.features.includes(SESSIONS_LOOKUP_FEATURE)) return;
  const agents = openTaskAgents();
  const listed = new Set([...state.sessionSummaries, ...state.agentSummaries].map(runtimeIdentity));
  for (const id of taskRowMisses.keys()) if (!agents.has(id)) taskRowMisses.delete(id);
  const now = Date.now();
  const missing: Array<[string, string]> = [];
  for (const [id, linkedAt] of agents) {
    const [mid] = JSON.parse(id) as [string, string];
    if (listed.has(id) || id in state.taskRows || (state.sessions[mid] ?? []).some((s) => runtimeIdentity(s) === id)) {
      taskRowMisses.delete(id);
      continue;
    }
    if (taskRowsInFlight.has(id)) continue;
    const miss = taskRowMisses.get(id);
    if (miss) {
      if (miss[2] === linkedAt) { if ((!miss[3] && miss[0] > 4) || now < miss[1]) continue; }
      else taskRowMisses.delete(id);
    }
    missing.push([id, linkedAt]);
    if (missing.length >= 20) break;
  }
  if (!missing.length) {
    scheduleTaskLookupRetry();
    return;
  }
  const gen = taskLookupGeneration;
  for (const [id] of missing) taskRowsInFlight.add(id);
  const found: Session[] = [];
  let cursor = 0;
  const recordMiss = (id: string, linkedAt: string, transient: boolean) => {
    if (gen !== taskLookupGeneration || id in state.taskRows) return;
    const prev = taskRowMisses.get(id);
    const tries = (prev && prev[2] === linkedAt && prev[3] === transient ? prev[0] : 0) + 1;
    taskRowMisses.set(id, [tries, Date.now() + TASK_LOOKUP_BACKOFF_MS[Math.min(tries - 1, 3)], linkedAt, transient]);
  };
  const worker = async () => {
    while (cursor < missing.length) {
      const [id, linkedAt] = missing[cursor++];
      const [mid, sid] = JSON.parse(id) as [string, string];
      const params = new URLSearchParams({ summary: "1", limit: "1", machine_id: mid, session_id: sid });
      try {
        const page = await api<{ sessions?: Session[] }>(`/sessions?${params}`);
        const row = page?.sessions?.[0];
        if (row && runtimeIdentity(row) === id) {
          if (gen === taskLookupGeneration) { taskRowMisses.delete(id); found.push(row); }
        } else {
          recordMiss(id, linkedAt, false);
        }
      } catch {
        recordMiss(id, linkedAt, true);
      } finally {
        if (gen === taskLookupGeneration) taskRowsInFlight.delete(id);
      }
    }
  };
  await Promise.all(Array.from({ length: Math.min(TASK_LOOKUPS_AT_ONCE, missing.length) }, worker));
  if (gen !== taskLookupGeneration) return;
  if (found.length) keepTaskRows(found);
  scheduleTaskLookupRetry();
}

/** The exact lookups of pending cards' sessions (#8584): the row the hub returned (none: it has no such session) and
 *  whether a later list change has made it stale. The newest trusted visibility after the list's own rows. */
const cardRows = new Map<string, { row?: Session; fresh: boolean }>();
/** Failed lookups: tries so far and when the next may go (backoff); after CARD_LOOKUP_TRIES a card stays as it is. */
const cardRetries = new Map<string, { tries: number; at: number }>();
const cardInFlight = new Set<string>();
/** How many list changes each card's session has had (upserts and removals): a lookup asked before the latest one
 *  answers for an older row, so its answer is dropped (#8584). */
const cardRowVersions = new Map<string, number>();
const CARD_LOOKUPS_AT_ONCE = 4;
const CARD_LOOKUP_TRIES = 4;
const CARD_RETRY_MS = 1_000;
let cardGeneration = 0;
let cardRetryTimer: ReturnType<typeof setTimeout> | undefined;
let cardRowsFor: [Interaction[], Session[]] | null = null;
let listedFor: Session[] | null = null;
let listedIndex = new Map<string, Session>();
const cardIdentity = (mid: string, sid: string) => runtimeIdentity({ machine_id: mid, session_id: sid } as Session);
function listedRows(): Map<string, Session> {
  if (listedFor !== state.sessionSummaries) {
    listedFor = state.sessionSummaries;
    listedIndex = new Map(state.sessionSummaries.map((row) => [runtimeIdentity(row), row]));
  }
  return listedIndex;
}

/** The row that says whether a card's session is hidden (#8584). On a paging hub a chat detail kept from an opened chat
 *  is not refreshed by summary deltas: the list's row decides, else the card's exact lookup, and only then any row. */
export function cardSessionRow(mid: string, sid: string): Session | undefined {
  const id = cardIdentity(mid, sid), row = (state.features.includes(SESSIONS_LIST_FEATURE) && (listedRows().get(id) ?? cardRows.get(id)?.row)) || getSession(mid, sid);
  // The rule that keeps a bot to Orca has its chat leave every list, and the last row of it, read as the rule is set, say
  // hidden by a directory (#51164). That is no rule that hides, so it is not this card's row: the hub counts the card on.
  return row?.hidden_by_directory && !row.session_hidden && state.interactions.some((ix) => ix.bot?.blocked && cardIdentity(ix.machine_id, ix.session_id) === id) ? undefined : row;
}

/** List changes say which off-page rows changed: a changed row is that session's newest word, a removed one (hidden,
 *  ended or filtered out) is asked about again. A lookup still out for either answers for the row before the change:
 *  its version moves, so that answer is dropped. A dropped answer is asked again only while the row is not fresh (a
 *  removal), so each list change costs at most one more lookup. */
function cardRowsChanged(upsert: Session[], remove: string[]) {
  let changed = false;
  const moved = (id: string) => { cardRowVersions.set(id, (cardRowVersions.get(id) ?? 0) + 1); cardRetries.delete(id); changed = true; };
  for (const row of upsert) {
    const id = runtimeIdentity(row);
    if (cardRows.has(id) || cardInFlight.has(id)) { cardRows.set(id, { row, fresh: true }); moved(id); }
  }
  for (const id of remove) {
    const known = cardRows.get(id);
    if (known?.fresh) cardRows.set(id, { ...known, fresh: false });
    if (known?.fresh || cardInFlight.has(id)) moved(id);
  }
  if (changed) {
    set({ cardRowVersion: state.cardRowVersion + 1 });
    lookUpCardSessions(true);
  }
}

function forgetCardRows(stale: boolean) {
  cardGeneration++;
  cardInFlight.clear();
  cardRetries.clear();
  cardRowVersions.clear(); // the lookups out are dropped by cardGeneration already
  clearTimeout(cardRetryTimer);
  cardRetryTimer = undefined;
  cardRowsFor = null;
  if (!stale) cardRows.clear();
  else for (const [id, known] of cardRows) cardRows.set(id, { ...known, fresh: false });
}

/** A pending card whose session no list holds: a paging hub can leave child, off-page and directory-hidden sessions out
 *  of the Agents list's pages. An exact lookup for its row (`sessions_lookup`) puts it among the row hints, so the card
 *  can be answered wherever it shows (the main chat's Needs you, the Inbox), and says whether its folder is hidden. Keeps
 *  going, a few at a time, until every card's session is known; failures back off and stop after a few tries. */
function lookUpCardSessions(force = false) {
  if (!state.features.includes(SESSIONS_LOOKUP_FEATURE)) return;
  if (!force && cardRowsFor?.[0] === state.interactions && cardRowsFor[1] === state.sessionSummaries) return;
  cardRowsFor = [state.interactions, state.sessionSummaries];
  const bounded = state.features.includes(SESSIONS_LIST_FEATURE);
  const listed = listedRows();
  const cards = new Map<string, [string, string]>();
  for (const ix of state.interactions) {
    if (!ix.session_id) continue;
    cards.set(cardIdentity(ix.machine_id, ix.session_id), [ix.machine_id, ix.session_id]);
    // The issuer controls privacy and capabilities. Its fold home independently controls routing.
    if (bounded && ix.folded_under) {
      const mid = requestHomeMachine(ix), sid = requestHome(ix);
      cards.set(cardIdentity(mid, sid), [mid, sid]);
    }
  }
  // the answers for cards that are gone go with them
  for (const id of cardRows.keys()) if (!cards.has(id)) cardRows.delete(id);
  for (const id of cardRetries.keys()) if (!cards.has(id)) cardRetries.delete(id);
  for (const id of cardRowVersions.keys()) if (!cards.has(id) && !cardInFlight.has(id)) cardRowVersions.delete(id);
  const now = Date.now();
  let nextRetry = Infinity;
  for (const [id, [mid, sid]] of cards) {
    if (cardInFlight.size >= CARD_LOOKUPS_AT_ONCE) break;
    if (listed.has(id) || cardRows.get(id)?.fresh || cardInFlight.has(id)) continue;
    if (!bounded && !cardRows.has(id) && getSession(mid, sid)) continue;
    const retry = cardRetries.get(id);
    if (retry && retry.tries >= CARD_LOOKUP_TRIES) continue;
    if (retry && retry.at > now) { nextRetry = Math.min(nextRetry, retry.at); continue; }
    void lookUpCardSession(id, mid, sid);
  }
  clearTimeout(cardRetryTimer);
  cardRetryTimer = nextRetry === Infinity ? undefined : setTimeout(() => { cardRetryTimer = undefined; lookUpCardSessions(true); }, nextRetry - now);
}

/** The row of a waiting card's chat, read now: what this page has of it, or has asked for, is from before (lib/bot-blocked.ts).
 *  Null when the hub answers that it has none. Undefined when nothing is known: the read failed or was refused, its answer is not about
 *  this chat, or a list said something newer meanwhile. */
export function readCardRow(mid: string, sid: string): Promise<Session | null | undefined> {
  const id = cardIdentity(mid, sid);
  cardRowVersions.set(id, (cardRowVersions.get(id) ?? 0) + 1);
  return lookUpCardSession(id, mid, sid);
}

async function lookUpCardSession(id: string, mid: string, sid: string): Promise<Session | null | undefined> {
  const generation = cardGeneration;
  const version = cardRowVersions.get(id) ?? 0;
  const current = () => generation === cardGeneration && version === (cardRowVersions.get(id) ?? 0);
  cardInFlight.add(id);
  const params = new URLSearchParams({ summary: "1", limit: "1", machine_id: mid, session_id: sid });
  try {
    // never the answer of an older lookup that is still out: that one is from before
    const page = await api<{ sessions?: Session[] }>(`/sessions?${params}`, { dedupe: false });
    if (!current()) return;
    const found = page?.sessions?.[0];
    const row = found && runtimeIdentity(found) === id ? found : undefined;
    cardRows.set(id, { row, fresh: true });
    cardRetries.delete(id);
    if (row) {
      rememberSessionRow(row);
    }
    return row ?? (page?.sessions?.length === 0 ? null : undefined);
  } catch {
    if (!current()) return;
    const tries = (cardRetries.get(id)?.tries ?? 0) + 1;
    cardRetries.set(id, { tries, at: Date.now() + CARD_RETRY_MS * 2 ** (tries - 1) });
  } finally {
    if (generation === cardGeneration) {
      cardInFlight.delete(id);
      lookUpCardSessions(true);
    }
  }
}

// Re-insertion keeps these bounded Maps in oldest-to-newest eviction order.
function rememberLatest<K, V>(entries: Map<K, V>, id: K, value: V, kept: number) {
  entries.delete(id);
  entries.set(id, value);
  if (entries.size > kept) entries.delete(entries.keys().next().value!);
}

/** A clicked filtered row may not belong to the unfiltered first page. Keep a small hint until exact lookup finishes. */
export function rememberSessionRow(row: Session) {
  if (row.deleted) { markConversationDeleted(row.machine_id, row.session_id); return; }
  if (!availableConversation(row)) return;
  const id = runtimeIdentity(row);
  rememberLatest(rowHints, id, row, ROW_HINT_LIMIT);
  // rowHints is mutable and may not change any State snapshot. Revise the selector so Overview
  // privacy resolution can observe metadata that arrived through an exact or off-page lookup.
  set({ cardRowVersion: state.cardRowVersion + 1 });
  if (!state.features.includes(SESSIONS_LOOKUP_FEATURE) && typeof row.waiting !== "boolean") applyCompleteSessions([row]);
}

/** Tells the views now of the pushes still waiting for the next frame, if any: for code that keeps something tied to
 *  the session the page draws, read from the state right after a request returns (lib/ultracode.ts setUltracode), so
 *  the page draws that same session with it rather than an older one for a frame. */
export function flushPushes() {
  if (notifyTimer !== undefined) notify();
  else flushDerived();
}

export function getState() {
  flushDerived();
  return state;
}

export function getSession(mid: string, sid: string): Session | undefined {
  flushDerived();
  return deletedConversation(mid, sid) ?? (state.sessions[mid] ?? []).find((s) => s.session_id === sid)
    ?? state.assistant?.conversations.find((s) => s.machine_id === mid && s.session_id === sid)
    ?? state.sessionSummaries.find((s) => s.machine_id === mid && s.session_id === sid)
    ?? state.agentSummaries.find((s) => s.machine_id === mid && s.session_id === sid)
    ?? rowHints.get(runtimeIdentity({ machine_id: mid, session_id: sid } as Session));
}

export function routeSessionStatus(
  s: Pick<State, "assistant" | "sessions" | "sessionSummaries" | "machines">,
  at: { mid?: string; sid?: string; persona?: boolean; manager?: string },
): -1 | 0 | 1 {
  const sid = at.sid || (at.persona ? s.assistant?.main || "" : "");
  if (!sid) return 0;
  if (at.mid) {
    const row = getSession(at.mid, sid);
    return row ? (row.unlisted || row.deleted ? -1 : 1) : 0;
  }
  if (!at.persona) return 0;
  const preferMid = at.manager ? "" : s.assistant?.main === sid ? mainConversationMachine(s.assistant) : s.assistant?.machine_id;
  let status: -1 | 0 | 1 = 0;
  for (const list of [s.assistant?.conversations, ...Object.values(s.sessions), s.sessionSummaries]) {
    for (const x of list ?? []) {
      if (x.session_id !== sid) continue;
      if (at.manager) {
        const xMgr = x.manager ?? s.machines.find((m) => m.id === x.machine_id)?.manager ?? (list === s.assistant?.conversations ? s.assistant?.manager : undefined);
        if (!sameManager(xMgr, at.manager)) continue;
      }
      if (x.deleted || conversationDeleted(x.machine_id, sid)) return -1;
      if (!x.unlisted) status = 1;
      else if (!status) status = -1;
    }
  }
  if (status) return status;
  return (preferMid && conversationDeleted(preferMid, sid)) || s.machines.some((m) => (!at.manager || sameManager(m.manager, at.manager)) && conversationDeleted(m.id, sid)) ? -1 : 0;
}

/** Complete snapshots replace optional fields as well: omitted task arrays must not survive from an older snapshot.
 *  `also` goes in the same update (one render for both). */
export function applyCompleteSessions(rows: Session[], remove: string[] = [], also: Partial<State> = {}) {
  for (const row of rows) {
    if (row.deleted) markConversationDeleted(row.machine_id, row.session_id);
    markCompleteSessionRow(row);
  }
  rows = rows.filter(availableConversation);
  if (!rows.length && !remove.length) return;
  const by = { ...state.sessions };
  const updates = new Map<string, Map<string, Session>>();
  const machine = (mid: string) => {
    if (!updates.has(mid)) updates.set(mid, new Map((by[mid] ?? []).map((row) => [row.session_id, row])));
    return updates.get(mid)!;
  };
  let changed = false;
  remove = remove.map(runtimeRemoval);
  const gone = new Set(remove);
  for (const id of remove) {
    changed = rowHints.delete(id) || changed;
    const [mid, sid] = JSON.parse(id) as [string, string];
    changed = machine(mid).delete(sid) || changed;
    if (state.assistant?.conversations.some((row) => runtimeIdentity(row) === id)) changed = true;
  }
  const assistant = state.assistant;
  let listed: Set<string> | undefined;
  if (rows.some((row) => row.unlisted)) {
    listed = new Set();
    for (const list of [assistant?.conversations, state.sessionSummaries]) {
      if (!list) continue;
      for (const row of list) if (!row.unlisted && !gone.has(runtimeIdentity(row))) listed.add(runtimeIdentity(row));
    }
  }
  for (const row of rows) {
    const records = machine(row.machine_id);
    const existing = records.get(row.session_id);
    if (row.unlisted && ((existing && !existing.unlisted) || listed?.has(runtimeIdentity(row)))) continue;
    if (!isCompleteSessionRow(existing) || !sameValue(existing, row)) { records.set(row.session_id, row); changed = true; }
  }
  if (!changed) {
    if (Object.keys(also).length) set(also);
    return;
  }
  for (const [mid, records] of updates) by[mid] = [...records.values()];
  const full = new Map(rows.filter((row) => !row.unlisted).map((row) => [runtimeIdentity(row), row]));
  const conversations = assistant?.conversations.filter((row) => !gone.has(runtimeIdentity(row))).map((row) => full.get(runtimeIdentity(row)) ?? row);
  set({ ...also, sessions: by, ...(assistant && conversations ? { assistant: withRuntimeConversations(assistant, conversations) } : {}) });
}

// Selectors may build new arrays / objects: a result shallow-equal to the last one is the last one, so
// useSyncExternalStore sees a stable snapshot and only re-renders on a real change.
function shallowEqual(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((x, i) => Object.is(x, b[i]));
  if (a && b && typeof a === "object" && typeof b === "object" && !Array.isArray(a) && !Array.isArray(b)) {
    const ka = Object.keys(a), kb = Object.keys(b);
    return ka.length === kb.length && ka.every((k) => Object.is((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k]));
  }
  return false;
}

/** Called after every change of the state (lib/error-reports-start.ts watches the hello's features). */
export const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
};
// a child session's card may need its row looked up (lookUpCardSessions): checked as the cards change
subscribe(() => lookUpCardSessions());

export function useStore<T>(select: (s: State) => T): T {
  const last = useRef<{ v: T } | null>(null);
  const get = () => {
    flushDerived();
    const v = select(state);
    if (last.current && shallowEqual(last.current.v, v)) return last.current.v;
    last.current = { v };
    return v;
  };
  return useSyncExternalStore(subscribe, get, get); // the third: static rendering (tests)
}

/** A restored display snapshot cannot authorize an assistant-scoped feature read. */
export function liveAssistantProfile(owner?: string): AssistantInfo | null {
  if (restoredAssistant) return null;
  if (owner !== undefined && owner !== shownProfileOwner) return null;
  return state.assistant;
}

// The page's Offline (lib/shell.ts unreachable) as one flag, followed from every change of the state whatever is drawn:
// a list drawn while the socket retries says Offline as the page does, not Loading… (audit item 36).
let hubAway = false;
const readHubAway = () => (hubAway = unreachable(hubAway, state.conn, state.loaded));
subscribe(() => void readHubAway());

/** Whether the hub has not been reached since the page opened and the socket has given up for now (lib/shell.ts
 *  unreachable): App.tsx's Offline page and the Agents list read this one flag, so they always agree. */
export function useHubUnreachable(): boolean {
  return useSyncExternalStore(subscribe, readHubAway, readHubAway);
}

// ── what the hub can do (hello `features`) ───────────────

/**
 * Whether the hub has `feature`. `unknown` is the answer until the hub has named any (before hello, or a hub that
 * sends no features): for something the web always used to do, that keeps the old behavior until the hub says.
 */
export function hubHas(features: string[], feature: string, unknown = false): boolean {
  return features.length ? features.includes(feature) : unknown;
}

/**
 * Whether this connection gets the session list as deltas. The page asks for it on every connect, so a hub that has
 * it says so in hello; one that does not never sends `sessions_delta` and keeps sending the whole list.
 */
function deltaOn(): boolean {
  return state.features.includes(SESSIONS_DELTA_FEATURE);
}

/**
 * Feishu through the Lark gateway (feature `lark`, which an extension brings): /api/v1/lark/…, the "Messages" page, the Lark settings,
 * the side panel's readers for Feishu documents and Moments posts. Without it those links are ordinary links.
 */
export const LARK_FEATURE = "lark";

/** The web reads working Claudes' status lines (`live` pushes, lib/live.ts; docs/protocol/protocol.md "Live status"). */
export const SESSION_LIVE_FEATURE = "session_live";
/** The hub answers a client's {"type":"ping","id"} with a pong carrying the id (docs/protocol/protocol.md). */
export const APP_PING_FEATURE = "app_ping";
export const DESKTOP_UNREGISTER_FEATURE = "desktop_unregister";

export function larkOn(s: Pick<State, "features"> = state): boolean {
  return hubHas(s.features, LARK_FEATURE, true);
}

export function useLarkOn(): boolean {
  return useStore(larkOn);
}

/**
 * The Feishu plugin writes document comments for the user (feature `lark_doc_comments`, #1290): the reader can reply,
 * comment, resolve and reopen. Not "unknown is what it used to do": a hub that does not say so has no such routes.
 */
export const LARK_DOC_COMMENTS_FEATURE = "lark_doc_comments";

export function docCommentsOn(s: Pick<State, "features"> = state): boolean {
  return larkOn(s) && s.features.includes(LARK_DOC_COMMENTS_FEATURE);
}

export function useDocCommentsOn(): boolean {
  return useStore(docCommentsOn);
}

// ── item stream (subscribed sessions) ───────────────────

export interface ItemsEvent {
  machine_id: string;
  session_id: string;
  items: Item[];
  history?: string;
  clear_floor_seq?: number;
  to_seq?: number;
  from_seq?: number;
  /** Highest committed seq when unexported projected live steps follow it (`committed_to_seq < to_seq`). */
  committed_to_seq?: number;
  backlog?: boolean;
  more_after?: boolean;
  /** More frames of the same catch-up follow this one: only a frame without it (and without more_after) ends at the tail. */
  batch_more?: boolean;
  /** The hub's saved copy, served while the computer could not be read. */
  stale?: boolean;
  /** Only on a replay counted back from the end (a subscribe without since_seq): whether older items exist. */
  has_more?: boolean;
  /** Missing coverage, incomplete payloads, or an uncertain offline end. Fresh backlogs can be partial. */
  partial?: boolean;
  /** Durable history served after a live read failed or while the machine is offline. Items may lag. */
  fallback?: boolean;
}

type SessionListener = {
  items?: (e: ItemsEvent) => void;
  delta?: (text: string, itemId?: string) => void;
  /** The hub's `revs` event: the transcript grew to this rev; the list's row keeps the rev it had (lib/stale-page.ts). */
  rev?: (rev: number) => void;
  reconnected?: () => void;
  /** Contiguous cursor of a transcript that has already opened its socket watch. */
  watchCursor?: () => number | undefined;
};
const sessionListeners = new Map<string, Set<SessionListener>>();
const key = (mid: string, sid: string) => `${mid}/${sid}`;

export function listenSession(mid: string, sid: string, l: SessionListener) {
  const k = key(mid, sid);
  if (!sessionListeners.has(k)) sessionListeners.set(k, new Set());
  sessionListeners.get(k)!.add(l);
  return () => {
    const ls = sessionListeners.get(k);
    ls?.delete(l);
    // the last listener of a chat takes its set along: every reader treats a missing key as an empty set, and the
    // reconnect walk would otherwise visit one for every chat ever opened
    if (ls?.size === 0) sessionListeners.delete(k);
  };
}

/** The chats something on this page listens to, each as `<computer>/<session>`. */
export const listenedChats = () => [...sessionListeners.keys()];

/** Tests only: how many sessions have a listener set. */
export function sessionListenerKeysForTests() {
  return sessionListeners.size;
}

// ── other pushes (inbox, lark, terminal…): pages that need them listen by type ──

type HubListener = (msg: Record<string, unknown>) => void;
const hubListeners = new Map<string, Set<HubListener>>();
// Private UI trees retain their original JSON for strict numeric/schema validation.
const privateStreamListeners = new Set<(raw: string) => void>();
const uiPlacementListeners = new Set<HubListener>();
const socketListeners = new Set<(connected: boolean, code: number | undefined, heardAt: number) => void>();
const socketOpenListeners = new Set<() => void>();
export function onPrivateUIStream(listener: (raw: string) => void) {
  privateStreamListeners.add(listener);
  return () => { privateStreamListeners.delete(listener); };
}
/** Public placement hello, features_changed and invalidation frames belong to the authenticated socket's owner. */
export function onUIPlacementMessage(listener: HubListener) {
  uiPlacementListeners.add(listener);
  return () => { uiPlacementListeners.delete(listener); };
}
/** Called at each hello (true) and when the socket goes down (false, with its close event's code when it closed), and when the
 *  hub was last heard on it (Date.now(); 0: never). */
export function onAppSocket(listener: (connected: boolean, code: number | undefined, heardAt: number) => void) {
  socketListeners.add(listener);
  return () => { socketListeners.delete(listener); };
}
/** Socket-open transition before authenticated hello; onAppSocket(true) still means hello. */
export function onAppSocketOpen(listener: () => void) {
  socketOpenListeners.add(listener);
  return () => { socketOpenListeners.delete(listener); };
}
let receiptOwner: string | undefined;
function socketChanged(connected: boolean, code?: number) {
  if (!connected) { authenticatedSocket = null; receiptOwner = undefined; }
  socketListeners.forEach((listener) => listener(connected, code, lastMessage));
}
/** A WebSocket open event or cached features cannot substitute for this connection's authenticated hello. */
export function appSocketReady() { return authenticatedSocket !== null && authenticatedSocket === ws && socketToken === getToken() && isOpen(); }

/** Listen to one type of WebSocket message (`inbox`, `lark`, `terminal`, `terminal_control`…); returns the unsubscribe. */
export function onHubEvent(type: string, l: HubListener) {
  if (!hubListeners.has(type)) hubListeners.set(type, new Set());
  hubListeners.get(type)!.add(l);
  return () => {
    hubListeners.get(type)?.delete(l);
  };
}

/** Whether the socket is open now (a page that sends its own subscriptions waits for `hello` otherwise). */
export function isOpen() {
  return ws?.readyState === WebSocket.OPEN;
}

// ── WebSocket ───────────────────────────────────────────

let ws: WebSocket | null = null;
let authenticatedSocket: WebSocket | null = null;
let socketToken = "";
let retry = 0;
let retryTimer: number | undefined;
let lastMessage = 0;
let lastPing = 0;
let connectStartedAt = 0;
let handshakeTimer: ReturnType<typeof setTimeout> | undefined;
const HANDSHAKE_LIMIT = 70_000;
const WAKE_LIMIT = 40_000;
let stopped = true;
// A reconnect after a drop is invisible for a while (lib/reconnect.ts): the drop that began while online, the
// attempts since, the ones in the quick phase after a restart, and the timer that shows the drop once the grace ends.
let drop: Drop | null = null;
let fastTries = 0;
let graceTimer: number | undefined;
// The hub said hub_restarting on this socket: its close is a restart whatever the close code.
let restartNotice = false;
// Attempts in a row the hub answered and refused while this browser's sign-in still worked (probeCredential), and no
// attempt before refusedUntil (the hub's Retry-After): they space the retries out (lib/reconnect.ts refusedDelay). A
// hello, or signing out, starts over.
let refusals = 0;
let refusedUntil = 0;
let cursor: EventCursor = NO_CURSOR;
// Tracks the active failed-upgrade HTTP probe episode so stale probe results settling after hello, disconnect, or a
// credential change cannot poison state.link.lastError or block later disconnect probes.
let probeEpoch = 0;
let probeAbort: AbortController | null = null;
let probeOwner = "";

function cancelLinkProbe() {
  const prev = probeAbort;
  probeEpoch++;
  probeAbort = null;
  probeOwner = "";
  prev?.abort();
}

function nonNegativeInt(value: unknown): number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0 ? value : 0;
}

function stringField(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function helloProtocols(msg: Record<string, unknown>) {
  return {
    hubProtocol: nonNegativeInt(msg.protocol),
    minClientProtocol: nonNegativeInt(msg.min_client_protocol),
    minAppBuild: nonNegativeInt(msg.min_app_build),
  };
}

/** Evaluates compatibility from a hello payload (missing optional fields default to 0 for N-1 Hubs). */
export function evaluateHubCompat(
  hello: Record<string, unknown>,
  clientProtocol = CLIENT_PROTOCOL,
  minHubProtocol = MIN_HUB_PROTOCOL,
): ClientCompatCode | null {
  const { hubProtocol, minClientProtocol } = helloProtocols(hello);
  if (minClientProtocol > 0 && clientProtocol < minClientProtocol) return "app_too_old";
  if (hubProtocol > 0 && hubProtocol < minHubProtocol) return "hub_too_old";
  return null;
}

onClientCompatRefusal((refusal) => {
  stopped = true;
  clearTimeout(handshakeTimer);
  clearTimeout(retryTimer);
  cancelLinkProbe();
  if (ws && authenticatedSocket === ws && ws.readyState === WebSocket.OPEN) ws.close();
  set({
    compatIssue: refusal,
    conn: "offline",
    link: { ...state.link, nextTry: 0, restarting: false, lastError: refusal.message || state.link.lastError },
  });
});

export function send(msg: Record<string, unknown>) {
  if (isWriteBlockedByCompat()) return;
  if (ws?.readyState === WebSocket.OPEN) ws.send(JSON.stringify(msg));
}

// What client_hello declares beyond CLIENT_FEATURES now: lib/attention-signals.ts asks for the hub's `notify` events
// (`ws_notify`) while this page can alert (#8145). Read at every hello.
let helloExtras: () => string[] = () => [];

function sendHello(sock: WebSocket) {
  // the interface language: this connection's text, and the user's language for pushes and the assistant (docs/protocol/i18n.md)
  // and what it can render: MCP forms and links come only to a socket that says so
  // device_id: this browser's (lib/device-id.ts), so the hub pushes nothing to it while a page is open (#7459)
  sock.send(JSON.stringify({ type: "client_hello", platform: CLIENT_PLATFORM, version: CLIENT_VERSION, client_protocol: CLIENT_PROTOCOL, min_hub_protocol: MIN_HUB_PROTOCOL, instance: clientInstance, features: [...CLIENT_FEATURES, ...helloExtras()], locale: currentLanguage(), device_id: helloDeviceId(), heartbeat: { pong_timeout: CLIENT_PONG_TIMEOUT } }));
}

/** Sets what client_hello declares beyond CLIENT_FEATURES, from the next hello on. */
export function setHelloExtras(extras: () => string[]) {
  helloExtras = extras;
}

/** Says client_hello again on the open socket: the hub takes a later one's features in place of the earlier one's. */
export function sayHello() {
  if (ws?.readyState === WebSocket.OPEN) sendHello(ws);
}

/** The event that replaces the hello's features when a manager connects, leaves or changes what it offers. Only the
 *  socket declares it: a REST answer has no use for it. */
const FEATURES_CHANGED = "features_changed";

export function connect() {
  if (state.compatIssue) return;
  setCompatibilityFeatures([]);
  clearTimeout(handshakeTimer);
  const cold = stopped && !state.loaded;
  stopped = false;
  clearTimeout(retryTimer);
  stopSocketCheck();
  ws?.close();
  socketChanged(false);
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  socketToken = getToken();
  const sockOwner = credentialOwner();
  if (probeAbort && probeOwner !== sockOwner) cancelLinkProbe();
  let refreshOnHello = refresh;
  directionTreeAwaitsHello(true); // its hello reads the direction tree: the screens wait for that read
  const query = wsQuery(cursor, [SESSIONS_LIST_FEATURE, SESSIONS_LIST_CHANGES_FEATURE, SESSIONS_DELTA_FEATURE, SESSION_LIVE_FEATURE, FEATURES_CHANGED, ...CLIENT_FEATURES.slice(4, 7)]);
  const sock = new WebSocket(`${proto}//${location.host}${BASE}/api/v1/ws?${query}`, wsAuthProtocols(socketToken));
  ws = sock;
  connectStartedAt = Date.now();
  // A handshake must time out even if the heartbeat only runs after open.
  handshakeTimer = setTimeout(function checkHandshake() {
    if (ws !== sock || stopped || !isSocketConnecting(sock)) return;
    const delay = Math.max(connectStartedAt + HANDSHAKE_LIMIT + 1, refusedUntil) - Date.now();
    if (delay > 0) handshakeTimer = setTimeout(checkHandshake, delay);
    else connect();
  }, HANDSHAKE_LIMIT + 1);
  restartNotice = false;
  // an attempt does not move offline back to connecting: the pill stays on one phase while the hub is down instead of
  // flipping at every backoff tick (the app's ConnectionTitle); shownConn decides it when the attempt fails
  let opened = false; // the handshake went through: a close before the hello is no refusal
  sock.onopen = () => {
    if (ws !== sock) return;
    clearTimeout(handshakeTimer);
    opened = true;
    socketOpenListeners.forEach((listener) => listener());
    socketOpenedAt = Date.now(); // a direction tree read since then serves this hello (lib/direction-tree.ts)
    sendHello(sock);
    lastMessage = Date.now();
    lastPing = Date.now();
    if (ws === sock) startSocketCheck();
  };
  sock.onmessage = (ev) => {
    if (ws !== sock) return;
    lastMessage = Date.now();
    let msg: Record<string, unknown>;
    try {
      msg = compatibleEnvelope(JSON.parse(ev.data));
    } catch {
      return;
    }
    if (msg.type === "extension_ui_stream") {
      if (appSocketReady()) privateStreamListeners.forEach((listener) => listener(ev.data));
      return; // Private trees never enter the global replay cursor or store.
    }
    if (msg.type === "ui_placements_changed") {
      // The placement reader checks the public source identity independently of the assistant displayed.
      if (appSocketReady() && sockOwner === credentialOwner()) uiPlacementListeners.forEach((listener) => listener(msg));
      return;
    }
    if (msg.type === "error" && isCompatCode(msg.code)) {
      flushDerived();
      noteClientCompatRefusal(msg.code, typeof msg.error === "string" ? msg.error : "");
      return;
    }
    const refreshAfterHello = refreshOnHello;
    let effectiveMsg = msg;
    const immediateFrame = msg.type === "hello" || msg.type === "error";
    if (immediateFrame) flushDerived();
    if (msg.type === "hello") {
      const compat = evaluateHubCompat(msg);
      const diagnostic = !("hub_id" in msg) && !("features" in msg) && "server_version" in msg && "build" in msg
        && "protocol" in msg && "min_client_protocol" in msg && "min_app_build" in msg;
      if (compat || diagnostic) {
        set({ version: String(msg.server_version ?? state.version), ...helloProtocols(msg) });
        if (compat) noteClientCompatRefusal(compat);
        return;
      }
      // A resumed hello is real only on the same non-empty stream the cursor already holds (lib/reconnect.ts
      // helloResumes). Normalize before onMessage moves the cursor or any listener sees this hello.
      const prevCursor = cursor;
      const effectiveResumed = helloResumes(prevCursor, msg);
      if (msg.resumed === true && !effectiveResumed) effectiveMsg = { ...msg, resumed: false };
      refreshOnHello = refresh;
      authenticatedSocket = sock;
      retry = 0;
      fastTries = 0;
      refusals = 0;
      refusedUntil = 0;
      cancelLinkProbe();
    }
    pushing = true;
    try {
      onMessage(effectiveMsg, refreshAfterHello);
      if (effectiveMsg.type === "hello") socketChanged(true);
      if ((effectiveMsg.type === "hello" || effectiveMsg.type === FEATURES_CHANGED) && appSocketReady() && sockOwner === credentialOwner()) {
        uiPlacementListeners.forEach((listener) => listener(effectiveMsg));
      }
    } finally {
      pushing = false;
      if (immediateFrame) flushDerived();
    }
    // "*" reaches observers that must see each committed message before view notifications coalesce per frame.
    hubListeners.get("*")?.forEach((listener) => listener(effectiveMsg));
  };
  sock.onclose = (ev) => {
    flushDerived();
    if (ws === sock) clearTimeout(handshakeTimer);
    if (ws === sock) directionTreeAwaitsHello(false); // no hello: whoever waited for the tree reads it now
    if (ws !== sock) return;
    const wasLive = authenticatedSocket === sock;
    ws = null;
    stopSocketCheck();
    setCompatibilityFeatures([]);
    socketChanged(false, ev.code);
    if (ev.code === 1008 && isCompatCode(ev.reason)) {
      noteClientCompatRefusal(ev.reason);
      return;
    }
    if (stopped || state.compatIssue) return;
    // 4001 is wsCloseReadOnlyExpired: a temporary read-only view link or read-only session ended.
    // Exit immediately instead of spinning reconnect loops against an expired credential.
    if (ev.code === 4001) {
      stopped = true;
      cancelLinkProbe();
      notifyUnauthorized();
      return;
    }
    // an attempt that never got a hello carries no status: ask the hub once whether a sign-in layer in front of it has
    // expired (lib/edge-auth.ts); a socket that was live just dropped, and its reconnect attempt is the one to ask about
    const restart = restartNotice || ev.code === 1001;
    if (restart || (probeAbort && probeOwner !== credentialOwner())) cancelLinkProbe();
    if (!wasLive && !restart && !probeAbort && sockOwner === credentialOwner()) {
      const controller = new AbortController();
      const epoch = probeEpoch;
      const probeCurrent = () => epoch === probeEpoch && !stopped && authenticatedSocket === null && sockOwner === credentialOwner();
      probeAbort = controller;
      probeOwner = sockOwner;
      void probeEdge(
        undefined,
        () => (probeCurrent() ? probeCredential(probeCurrent, controller.signal, !opened) : Promise.resolve()),
        (reason) => {
          if (probeCurrent()) setLinkError(reason);
        },
        controller.signal,
        probeCurrent,
      ).finally(() => {
        if (probeAbort === controller) {
          probeAbort = null;
          probeOwner = "";
        }
      });
    }
    const now = Date.now();
    // the drop starts while online; a restart announced on a later attempt stretches its grace
    const next = !drop && state.conn === "online" ? { at: now, restart } : drop && restart && !drop.restart ? { ...drop, restart } : null;
    if (next) {
      drop = next;
      clearTimeout(graceTimer);
      graceTimer = window.setTimeout(showDrop, Math.max(0, graceUntil(next) - now));
    }
    const since = drop ? now - drop.at : Infinity;
    const fast = Boolean(drop?.restart) && since < RESTART_FAST_MS;
    // the ordinary backoff counts its own attempts: after a restart's quick phase it starts again from the fast one;
    // after refusals while the sign-in works, the slow one
    const wait = refusals > 0 && !restart ? refusedDelay(refusals, Math.random(), refusedUntil - now)
      : retryDelay(fast ? fastTries : retry - fastTries, Boolean(drop?.restart), since, Math.random());
    if (fast) fastTries++;
    retry++;
    const conn = shownConn(drop, retry - 1, now);
    // what the pill's details say (the facts change on every attempt; only the pill and its details read them)
    const link: ConnLink = { ...state.link, lastOnline: drop?.at ?? state.link.lastOnline, nextTry: now + wait, restarting: Boolean(drop?.restart) && now - (drop?.at ?? now) < RESTARTING_MS };
    set(conn !== state.conn ? { conn, link } : { link }); // inside the grace: the page still looks online
    retryTimer = window.setTimeout(connect, wait);
  };
  if (cold && socketToken) {
    // A tunnel hello takes several round trips and arrives too late for a 250 ms head start to help.
    // Start the assistant immediately. On the main screen, avoid a speculative legacy list before hello.
    // That read uses the ETag saved by a successful startup read when available and fetches the full list otherwise.
    const current = () => ws === sock && sockOwner === credentialOwner();
    const main = isMainFirstScreenPending();
    if (main) beginTaskDiscovery();
    const readAssistant = afterStartupRead(refreshAssistant({ coalesce: true }), refreshAssistant, current);
    const readTodos = main
      ? startupSidebarRead(current, () => refreshTodos({ coalesce: true }))
      : afterStartupRead(refreshTodos({ coalesce: true }), refreshTodos, current);
    refreshOnHello = () => current() ? refreshState(readAssistant, readTodos) : refresh();
  }
}

const setLinkError = (reason: string) => {
  const msg = reason.trim();
  if (msg && msg !== state.link.lastError) set({ link: { ...state.link, lastError: msg } });
};

// The hub answered while it refused the socket: a browser can't read why a WebSocket handshake failed, so one ordinary
// read asks. A credential it no longer takes (removed in Settings › Devices, or the hub forgot it) answers 401, which
// api() hands to the sign-in page with "signed out" (App.tsx handleUnauthorized) instead of retrying as if the hub were
// out of reach. Other HTTP/API rejections surface their error detail in ConnectionDetails; network errors change nothing.
// When the handshake itself failed (`refused`), a credential that still works means the hub refused the socket:
// socketRefused; so does a 429 asking to wait.
const probeCredential = (isCurrent: () => boolean, signal: AbortSignal, refused: boolean) =>
  api("/machines", { timeout: 15_000, signal, isAuthContextCurrent: isCurrent }).then(
    () => {
      if (!isCurrent()) return;
      if (refused) socketRefused(0, t("lib-connection.socket_refused"));
      else if (state.link.lastError) set({ link: { ...state.link, lastError: undefined } });
    },
    (e: unknown) => {
      if (!isCurrent() || !(e instanceof ApiError)) return;
      if (e.status === 429) socketRefused((e.retryAfter ?? 0) * 1000, e.message);
      else if (e.status >= 400 && e.message) setLinkError(e.message);
    },
  );

// The hub answered, and refused the socket although it takes this browser's credential (an older hub that does not
// read the sign-in this page sends on the socket, a proxy without WebSocket support), or asked to wait: say why, and
// push the next attempt out (refusedDelay) instead of trying again within seconds (#28863). An attempt under way
// waits the same once it closes.
function socketRefused(retryAfterMs: number, reason: string) {
  refusals++;
  const now = Date.now();
  refusedUntil = Math.max(refusedUntil, now + retryAfterMs);
  const link: ConnLink = { ...state.link, lastError: reason.trim() || state.link.lastError };
  if (!ws && !stopped) {
    const wait = refusedDelay(refusals, Math.random(), refusedUntil - now);
    clearTimeout(retryTimer);
    retryTimer = window.setTimeout(connect, wait);
    link.nextTry = now + wait;
  }
  set({ link });
}

// The grace is over and the socket is still not back: show it as before.
function showDrop() {
  if (!drop || stopped || state.conn !== "online") return;
  set({ conn: shownConn(drop, Math.max(0, retry - 1), Date.now()) });
}

function back() {
  drop = null;
  clearTimeout(graceTimer);
}

/** "Retry now" (the pill's details): try now instead of waiting for the backoff. */
export function reconnectNow() {
  if (stopped) return;
  cancelLinkProbe();
  connect();
}

function networkUp(): boolean {
  return typeof navigator === "undefined" || navigator.onLine !== false;
}

// An action that failed while the hub is out of reach says so once, calmly (lib/feedback.ts, ui/atoms toast).
setOfflineProbe(() => (!networkUp() ? "network" : state.conn !== "online" || drop ? "hub" : null));

export function disconnect() {
  flushDerived();
  finishTaskDiscovery?.(false);
  setCompatibilityFeatures([]);
  stopped = true;
  cancelLinkProbe();
  retry = 0;
  fastTries = 0;
  refusals = 0;
  refusedUntil = 0;
  // a reconnect scheduled after a drop would otherwise fire connect(), which clears stopped (signed out: an empty token)
  clearTimeout(retryTimer);
  stopSocketCheck();
  back();
  ws?.close();
  ws = null;
  if (state.link.lastError) set({ link: { ...state.link, lastError: undefined } });
  socketChanged(false);
  lastMessage = 0;
  clearTimeout(handshakeTimer);
}

// A socket that went quiet (sleep, network change) is reconnected. The hub's own pings are WebSocket control frames
// the page never sees, and an idle hub pushes nothing, so a hub that has app_ping is asked: every APP_PING_EVERY a
// {"type":"ping"} goes out and its pong counts as hearing from the hub (docs/protocol/protocol.md). A hub without it is left
// as before: the quiet limit alone, so a hub with nothing to say is reconnected now and then. Checked every 5 s, so a
// ping goes out every 25 to 30 s while timers run normally; background tabs can delay it further.
const APP_PING_EVERY = 25_000;
const SOCKET_CHECK_EVERY = 5_000;
let pingSeq = 0;
let socketCheckTimer: ReturnType<typeof setInterval> | undefined;

function startSocketCheck() {
  if (socketCheckTimer !== undefined) return;
  socketCheckTimer = setInterval(() => checkSocket(), SOCKET_CHECK_EVERY);
}

function stopSocketCheck() {
  if (socketCheckTimer === undefined) return;
  clearInterval(socketCheckTimer);
  socketCheckTimer = undefined;
}

/** One look at the socket (every 5 s): reconnect a quiet one, or ask a hub with app_ping whether it is there. */
export function checkSocket() {
  const now = Date.now();
  if (!ws || stopped || now < refusedUntil) return;
  if (isSocketConnecting(ws)) {
    if (now - connectStartedAt > HANDSHAKE_LIMIT) connect();
    return;
  }
  if (ws.readyState !== WebSocket.OPEN) return;
  if (now - lastMessage > 70_000) {
    connect();
    return;
  }
  if (hubHas(state.features, APP_PING_FEATURE) && now - lastPing >= APP_PING_EVERY) {
    lastPing = now;
    send({ type: "ping", id: `web-${++pingSeq}` });
  }
}
if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState !== "visible") return;
    // A card may have ended while this tab was hidden (another device answered it, a review superseded it). The
    // websocket push can be missed while frozen; a cheap list reconciliation on return retires it before the owner
    // presses a button that can no longer work.
    if (!stopped) void refreshTodos({ coalesce: true });
    handleVisibilityChange();
  });
}
if (typeof window !== "undefined") {
  window.addEventListener("online", handleNetworkOnline);
  window.addEventListener("offline", handleNetworkOffline);
}

function isSocketConnecting(sock: WebSocket): boolean {
  return sock.readyState === 0;
}

function reconnectOnWake(networkRestored: boolean) {
  const now = Date.now();
  if (stopped || now < refusedUntil) return;
  if (ws && isSocketConnecting(ws)) {
    if (now - connectStartedAt <= WAKE_LIMIT) return;
  } else if (ws?.readyState === WebSocket.OPEN) {
    if (!networkRestored && now - lastMessage <= WAKE_LIMIT) return;
  } else if (state.link.nextTry > now && (!networkRestored || refusals > 0)) {
    // Only a real network recovery can shorten ordinary backoff.
    return;
  }
  if (networkRestored) cancelLinkProbe();
  connect();
}

export function handleVisibilityChange() {
  if (!pageInFront()) return;
  if (pushedHidden) todosPushed();
  reconnectOnWake(false);
}

export function handleNetworkOnline() {
  const wasOffline = !state.link.networkUp;
  set({ link: { ...state.link, networkUp: true } });
  reconnectOnWake(wasOffline);
}

export function handleNetworkOffline() {
  set({ link: { ...state.link, networkUp: false } });
}

/** The tree read again: its leaders become the assistant's (a new one not listed yet: the assistant is read again). */
/** When the socket last opened. */
let socketOpenedAt = 0;
/** Monotonic counter bumped whenever a fresh assistant profile or role mutation lands, preventing stale tree reads from overwriting newer roles. */
let assistantRoleRev = 0;

async function followDirections(changed = false) {
  if (pageOf() !== "") return; // the tree is the default assistant's (docs/protocol/protocol.md)
  const roleRevBefore = assistantRoleRev;
  const ids = await readDirectionTree(changed, changed ? undefined : socketOpenedAt);
  const a = state.assistant;
  if (!ids || !a) return;
  const currentLeaders = (a.leaders ?? []).filter((id) => id !== a.main);
  const differs = JSON.stringify(ids) !== JSON.stringify(currentLeaders);
  // A newer assistant profile or optimistic role mutation landed while this direction tree read was in flight:
  // never roll back leaders/pinned_conversations to an older tree snapshot. Reconcile if this came from a push.
  if (assistantRoleRev !== roleRevBefore) {
    if (changed && differs) void refreshAssistant({ coalesce: true }).catch(() => {});
    return;
  }
  const known = new Set(a.conversations.map((c) => c.session_id));
  for (const s of state.sessions[a.machine_id] ?? []) {
    if (s.assistant && !s.space && !s.archived && !s.unlisted && sameManager(s.manager, a.manager) && availableConversation(s)) known.add(s.session_id);
  }
  if (differs) {
    const pinned_conversations = filterOrdinaryPins(a.pinned_conversations, { ...a, leaders: ids });
    const pinConflict = a.pinned_conversations !== undefined
      && (pinned_conversations?.length ?? 0) !== a.pinned_conversations.length;
    set({
      assistant: {
        ...a,
        leaders: ids,
        ...(pinned_conversations !== undefined ? { pinned_conversations } : {}),
      },
    });
    // On new-protocol managers, reconcile the full role snapshot so leaders and pinned_conversations stay atomic.
    if (a.conversation_pins_supported && (changed || pinConflict)) {
      void refreshAssistant({ coalesce: true }).catch(() => {});
    }
  }
  if (ids.some((id) => !known.has(id) && !isExternalDirection(id))) void refreshAssistant().catch(() => {});
}

const helloHooks = new Set<() => void>();
/** Runs `f` on every hello (lib/new-version.ts asks for the shell then); loaded after the first screen, so it is not in it. */
export function onHello(f: () => void): () => void {
  helloHooks.add(f);
  return () => void helloHooks.delete(f);
}

// The assistant's live updates about the page itself rather than one conversation: only the shown manager's count.
const PAGE_EVENTS = new Set(["assistant_schedule", "assistant_notifications", "assistant_saved_prompts", "assistant_starred"]);

function applyCountsView(event: CountsViewEvent) {
  const countsViews = reduceCountsViews(state.countsViews, event);
  if (countsViews === state.countsViews) return;
  writeCountsViews(countsViews);
  set({ countsViews });
}

const conversationCapabilities = ["assistant_segments", "assistant_direction_clear", "assistant_new_segment"] as const;

// The socket may get its hello before the default manager connects (#30069).
// Only the live roster can refresh these conversation flags. An older hub omits them.
export function syncConversationFeatures(expected: string[], manager?: { online: boolean } &
  Partial<Record<typeof conversationCapabilities[number], boolean>>) {
  if (!manager || expected !== state.features || !appSocketReady()) return;
  let features = expected;
  for (const key of conversationCapabilities) {
    if (typeof manager[key] !== "boolean") continue;
    const supported = manager.online && manager[key];
    if (supported === features.includes(key)) continue;
    features = supported ? [...features, key] : features.filter((f) => f !== key);
  }
  if (features !== expected) set({ features });
}

/** The roster removes views of managers it no longer lists and of online managers that lost the capability. */
export function syncCountsRoster(roster: { managers: readonly { id: string; online: boolean; installing?: string; counts_view?: boolean }[] } | null) {
  if (!roster) return;
  const hub = currentCountsHub();
  const capable = state.features.includes("counts_view");
  for (const id of Object.keys(state.countsViews[hub] ?? {})) {
    const manager = roster.managers.find((m) => m.id === id && !m.installing);
    if (!manager) applyCountsView({ event: "leftRoster", hub, manager: id });
    else if (capable && manager.online && manager.counts_view !== true) applyCountsView({ event: "unavailable", hub, manager: id });
  }
}

/** The feature list of a hello, or of the features_changed that replaces it, for the readers outside the state. */
function readFeatures(msg: Record<string, unknown>): string[] {
  const features = Array.isArray(msg.features) ? msg.features as string[] : [];
  // Manager settings can report a task kernel while the hub still rejects /tasks.
  // Both hello and features_changed may be the first usable relay advertisement.
  if (features.includes(TASK_CONTRACTS_FEATURE)) finishTaskDiscovery?.(true);
  setCompatibilityFeatures(features);
  // a hub that folds side sessions into their parent's chat (#7944): set before the features, which redraw the lists
  setSideFold(features.includes(SESSIONS_SIDE_FOLD_FEATURE));
  return features;
}

function onMessage(msg: Record<string, unknown>, refreshOnHello: () => Promise<void>) {
  cursor = msg.type === "hello" ? afterHello(cursor, msg) : afterEvent(cursor, msg);
  switch (msg.type) {
    case "hello": {
      clearEdgeAuthReloadLock();
      noteSignInRecovered();
      receiptOwner = msg.message_send_state === 1 ? credentialOwner() : undefined;
      setPublishedImageLimits(msg.image_limits);
      // Manual mark as read (#7356): read the hub's switch again (another hub, or one that came back, may say otherwise)
      void import("./read-setting").then((m) => m.refreshReadSetting(), () => {});
      void import("./machine-diagnosis").then((m) => m.onToolsReconnect(), () => {});
      const features = readFeatures(msg);
      const mesh = (msg.mesh as { hubs?: MeshHub[] } | undefined)?.hubs;
      set({
        conn: "online",
        link: { ...state.link, nextTry: 0, restarting: false, networkUp: true, lastError: undefined },
        version: String(msg.server_version ?? ""),
        ...helloProtocols(msg),
        features,
        pushGrading: msg.push_grading === true,
        readOnlySession: msg.read_only === true || isTemporaryViewSession(),
        readOnlyExpiresAt: stringField(msg.expires_at),
        sandboxOrigin: stringField(msg.sandbox_origin),
        hubName: stringField(msg.hub_name),
        mesh: Array.isArray(mesh) ? mesh : [],
      });
      if (!state.features.includes("counts_view")) applyCountsView({ event: "unsupported", hub: currentCountsHub() });
      // After the state has this hello's features: a hook reads them. The desktop's registration (lib/attention-signals.ts)
      // took an empty list for a hub without desktop_unregister and closed this socket, so a desktop app with system
      // notifications off never got a live update after loading. Also: a hub that came back may serve a new web build
      // (lib/new-version.ts).
      helloHooks.forEach((f) => f());
      void refreshAgentsDisplay();
      back();
      const summaryMode = state.features.includes(SESSIONS_LOOKUP_FEATURE);
      const rootsMode = state.features.includes(SESSIONS_HIERARCHY_FEATURE);
      const crossMachineMode = rootsMode && state.features.includes(SESSIONS_CROSS_MACHINE_HIERARCHY_FEATURE);
      const agentsMode = supportsPagedAgents(state.features);
      const { loaded: agentsLoaded, loading: agentsLoading, error: agentsError } = runtimeAgents.getSnapshot();
      const usedAgentsList = agentsLoaded || agentsLoading || agentsError !== null;
      if (runtimeSessions.isSummary() !== summaryMode) listedFull.clear();
      runtimeSessions.setSummary(summaryMode);
      // a hub that folds child sessions (#5120): the Agents list and its counts leave them out, each parent counted once
      runtimeSessions.setRoots(rootsMode);
      runtimeSessions.setCrossMachineHierarchy(crossMachineMode);
      if (agentsMode) {
        runtimeAgents.setSummary(summaryMode);
        runtimeAgents.setRoots(rootsMode);
        runtimeAgents.setCrossMachineHierarchy(crossMachineMode);
      } else if (usedAgentsList) {
        runtimeAgents.reset();
      }
      setRuntimePageCounts(state.features.includes(SESSIONS_PAGE_COUNTS_FEATURE));
      setPersonalPageCounts(state.features.includes(AGENTS_PAGE_COUNTS_FEATURE));
      setAgentListMode(state.features.includes(SESSIONS_LIST_FEATURE));
      if (!isResumed(msg)) {
        resetTaskLookupState();
        void lookUpTaskAgents();
      } else {
        let woke = false;
        for (const [id, miss] of taskRowMisses) if (miss[3]) { taskRowMisses.delete(id); woke = true; }
        if (woke) void lookUpTaskAgents();
      }
      forgetCardRows(true); // asked again on this connection; the answers stand until then
      // subscriptions are per connection: chats resubscribe from what they have either way
      sessionListeners.forEach((ls) => ls.forEach((l) => l.reconnected?.()));
      // a seen sent over the socket that went may be lost with it
      if (!state.readOnlySession) resendSeen();
      // resumed: the hub replays every broadcast missed since the cursor, nothing needs refetching
      if (!isResumed(msg)) {
        invalidateInFlightGets();
        void followDirections(); // the direction tree again: a `directions` may have been missed while away
        void refreshOnHello();
        refreshAgentSessionsOnHello();
        if (!state.readOnlySession) void refreshAgentPrefs();
      }
      // Overview and attention signals need counts even when the paged sidebar is closed. Read at once when a
      // reconnect may have missed changes, without waiting for another hint (docs/lessons/web.md, #6362).
      if (agentsMode && (!isResumed(msg) || !runtimeAgents.getSnapshot().loaded)) {
        void runtimeAgents.load().catch(() => {});
      }
      directionTreeAwaitsHello(false); // after followDirections started its read: those waiting share it
      break;
    }
    case FEATURES_CHANGED:
      // a manager connected, left or changed what it offers since this connection's hello
      if (appSocketReady()) {
        // readFeatures resolves a pending discovery, whose queued read already re-dispatches through the new backbone.
        // Only a change arriving after the window settled (e.g. a late manager relay) needs an explicit invalidating read.
        const discoveryWasPending = Boolean(taskDiscovery);
        const hadContracts = state.features.includes(TASK_CONTRACTS_FEATURE);
        const features = readFeatures(msg);
        set({ features });
        if (!discoveryWasPending && !hadContracts && features.includes(TASK_CONTRACTS_FEATURE)) {
          void refreshTodos({ invalidate: true });
        }
      }
      break;
    case "directions":
      // the direction tree changed (#4352): a leader made or ended anywhere, a name, a task's state. The sidebar's 常驻
      // follow at once (#4331: a sixth leader stayed hidden until a reload); a read already out may predate the change
      void followDirections(true);
      break;
    case "assistant_settings": {
      if ("sidebar" in msg) {
        const count = (msg.sidebar as { unarchived_chat_count?: unknown } | null)?.unarchived_chat_count;
        if (typeof msg.manager === "string" && msg.manager && typeof count === "number" && Number.isSafeInteger(count) && count >= 0) {
          const sidebar = { unarchived_chat_count: count };
          sidebarUpdates.set(msg.manager, { revision: ++sidebarRevision, sidebar });
          if (fromShownManager(msg) && state.assistant) {
            set({ assistant: withSidebarCount(state.assistant, sidebar) });
            readMissingConversations(count);
          }
        }
        break;
      }
      if (typeof msg.manager !== "string" || !msg.manager) break;
      if (!defaultKnown() || fromShownManager(msg)) {
        keptAssistants.delete(managerHeaderFor("/assistant") ?? "");
        assistantAsked.forget();
        void refreshAssistant({ coalesce: true }).catch(() => {});
      } else {
        keptAssistants.delete(msg.manager);
      }
      void refreshTodos({ invalidate: true });
      break;
    }
    case "assistant_labs_seen":
      if (Array.isArray(msg.labs_seen) && msg.labs_seen.length <= 64 && msg.labs_seen.every((id) => typeof id === "string")) {
        acceptLabsSeen(messageManager(msg), msg.labs_seen);
      }
      break;
    case "hub_restarting":
      restartNotice = true; // the close that follows is a restart: retry at once, stay quiet longer
      break;
    case "pong": // an app_ping answer: arriving at all is the point (lastMessage)
      break;
    case "machines":
      setMachines((msg.machines as Machine[] | null) ?? null);
      break;
    case "counts": {
      if (typeof msg.manager !== "string" || !msg.manager) break;
      const hub = currentCountsHub();
      if (msg.view === null) applyCountsView({ event: "arrivedEmpty", hub, manager: msg.manager });
      else {
        const view = parseCountsView(msg.view);
        if (view) applyCountsView({ event: "arrived", hub, manager: msg.manager, view });
      }
      break;
    }
    case "sessions_list":
      // A hint is not a checkpoint. Even resumed connections must check the HTTP epoch.
      runtimeSessions.invalidate(msg);
      if (supportsPagedAgents(state.features)) {
        const agentsList = runtimeAgents.getSnapshot();
        if (agentsList.loaded || agentsList.loading || agentsList.error !== null) runtimeAgents.invalidate(msg);
      }
      break;
    case "sessions": {
      botNews({ chats: (msg.sessions as Session[]) ?? [] });
      void refreshAgentsDisplay(true);
      const mid = msg.machine_id as string;
      sessionsChanged(mid);
      // A delta hub's list has no Codex history (the page has that from GET /sessions): keep what it already has.
      const list = sessionSnapshot((msg.sessions as Session[]) ?? [], state.sessions[mid] ?? [], deltaOn());
      set({ sessions: { ...state.sessions, [mid]: list }, ...syncAssistant(mid, list) });
      break;
    }
    case "sessions_delta": {
      const mid = msg.machine_id as string;
      sessionsChanged(mid);
      const upsert = (msg.upsert as Session[]) ?? [];
      botNews({ chats: upsert });
      const list = applySessionDelta(state.sessions[mid] ?? [], upsert, (msg.remove as string[]) ?? []);
      set({ sessions: { ...state.sessions, [mid]: list }, ...syncAssistant(mid, upsert) });
      break;
    }
    case "session": {
      const s = msg.session as Session;
      botNews({ chats: [s] });
      sessionsChanged(s.machine_id);
      markCompleteSessionRow(s); // the full `session` event carries all task arrays
      upsertSession(s, { undelivered: true }); // the hub's whole row
      break;
    }
    case "interaction": {
      const ix = msg.interaction as Interaction;
      const prev = interactionByID(ix.id);
      if (prev && laterTime(prev.created_at, ix.created_at)) break;
      if (!occurrenceCovered(endedHere, ix) && !occurrenceCovered(resolvedSeen, ix)) {
        botNews({ cards: [ix] });
        changeInteraction(ix.id, ix);
        refreshCountsForCard(prev, ix);
      }
      break;
    }
    case "interaction_resolved": {
      const id = msg.id as string;
      const current = interactionByID(id);
      const endedAt = typeof msg.created_at === "string" ? msg.created_at : undefined;
      if (current && endedAt && laterTime(current.created_at, endedAt)) break;
      if (current && msg.answer_delivery === "codex_answer_gone") {
        void import("../ui/atoms").then(({ toast }) => toast(t("chat-interactions.answer_gone"), "error"));
      }
      if (msg.answered_by === "assistant") answeredForUser(msg);
      changeInteraction(id, null);
      cardWithdrawn(id, endedAt);
      refreshCountsForCard(current, undefined);
      break;
    }
    case "push_grading":
      set({ pushGrading: msg.enabled === true });
      break;
    case "interaction_reanswered":
      noteReanswer(msg.id as string, answersIn((msg.resolution as { answers?: unknown } | undefined)?.answers));
      break;
    case "conversation_deleted":
      markConversationDeleted(msg.machine_id as string, msg.session_id as string);
      break;
    case "items": {
      const e = msg as unknown as ItemsEvent;
      if (conversationDeleted(e.machine_id, e.session_id)) break;
      sessionListeners.get(key(e.machine_id, e.session_id))?.forEach((l) => l.items?.(e));
      break;
    }
    case "error": // a subscription that was refused; one that was open only goes quiet, which says nothing
      if (msg.code === "bot_blocked" && msg.session_id) botNews({ refused: sessionPath(msg.machine_id as string, msg.session_id as string) });
      break;
    case "revs": {
      // Transcripts that grew while their rows' other fields stayed: only an open chat uses it, to notice a lost push.
      const mid = msg.machine_id as string;
      for (const [sid, rev] of Object.entries((msg.revs as Record<string, unknown> | undefined) ?? {})) {
        if (typeof rev === "number") sessionListeners.get(key(mid, sid))?.forEach((l) => l.rev?.(rev));
      }
      break;
    }
    case "agents.prefs":
      void refreshAgentPrefs();
      break;
    case "mutes":
      void refreshMutes();
      break;
    case "pins":
      void refreshPins();
      break;
    case "agents":
      agentsChanged(Array.isArray(msg.session_ids) ? (msg.session_ids as string[]) : []);
      break;
    case "todos":
      todosPushed();
      break;
    case "delta": {
      if (conversationDeleted(msg.machine_id as string, msg.session_id as string)) break;
      const itemId = typeof msg.item_id === "string" && msg.item_id ? msg.item_id : undefined;
      sessionListeners.get(key(msg.machine_id as string, msg.session_id as string))?.forEach((l) => l.delta?.(msg.text as string, itemId));
      break;
    }
  }
  if (typeof msg.type !== "string") return;
  // another manager's schedule than the assistant page shows (lib/manager-choice.ts) is not this page's; what names a
  // conversation (feed items, cards) goes by it, whichever manager's it is, and an open conversation of another stays live.
  // Before the roster says which manager is the default, every one passes: it only makes the page read its own again.
  if (PAGE_EVENTS.has(msg.type) && defaultKnown() && !fromShownManager(msg)) return;
  hubListeners.get(msg.type)?.forEach((l) => l(msg));
}

// This page's changes to the mutes and the pins: numbered, and how many PUTs are still on their way. Each goes out as a
// whole PUT and the hub pushes nothing back, so a refresh() sent before a change lands (or while its PUT is out, the
// hub may read before it writes) answers the old value, and a failed change put back over a later one undoes it.
const mutesSaves = { rev: 0, out: 0 };
const pinsSaves = { rev: 0, out: 0 };

/** Shows `next` at once and PUTs it; on failure puts back what was before, unless a later change came, and throws. */
async function save<K extends "mutes" | "pins">(key: K, path: string, next: State[K], saves: { rev: number; out: number }) {
  const before = state[key];
  const change = ++saves.rev;
  saves.out++;
  set({ [key]: next } as Partial<State>);
  try {
    await api(path, { method: "PUT", json: next });
  } catch (e) {
    if (change === saves.rev) set({ [key]: before } as Partial<State>);
    throw e;
  } finally {
    saves.out--;
  }
}

/** "Mute" (optimistic): PUT /mutes; throws when the hub refuses, with the mutes put back. */
export function saveMutes(mutes: AgentMutes): Promise<void> {
  return save("mutes", "/mutes", mutes, mutesSaves);
}

async function refreshMutes() {
  if (mutesSaves.out) return;
  const at = mutesSaves.rev;
  try {
    const v = await api<AgentMutes>("/mutes", { dedupe: false });
    if (at === mutesSaves.rev && !mutesSaves.out) set({ mutes: { spaces: v.spaces ?? [], sessions: v.sessions ?? [], allowed: v.allowed ?? [] } });
  } catch { /* keep current mutes until next sync */ }
}

async function refreshPins() {
  if (pinsSaves.out) return;
  const at = pinsSaves.rev;
  try {
    const v = await api<Partial<AgentPins>>("/pins", { dedupe: false });
    if (at === pinsSaves.rev && !pinsSaves.out) set({ pins: pinsOf(v) });
  } catch { /* keep current pins until next sync */ }
}

/** One machine as the hub answered a change to it (PUT …/engine), over what the list has: the hub's next \`machines\`
 * push says the same, this only does not wait for it (iOS AppModel.applyMachine). */
export function applyMachine(m: Machine) {
  if (!state.machines.some((x) => x.id === m.id)) return;
  setMachines(state.machines.map((x) => (x.id === m.id ? { ...x, ...m } : x)));
}

function receivedMachines(next: Machine[] | null): Machine[] {
  noteNodeVersions(next);
  return stableMachines(state.machines, next ?? []);
}

/** `next`, with each machine that is the same as `prev`'s of that id (sameValue) kept as `prev`'s object, and `prev`
 *  itself when nothing changed: the hub sends its whole list again on events that often leave this page's as it was
 *  (an extension's features, a device report), and a new array of new rows redrew every view that reads the list. */
function stableMachines(prev: Machine[], next: Machine[]): Machine[] {
  const before = new Map(prev.map((m) => [m.id, m]));
  let same = prev.length === next.length;
  const out = next.map((m, i) => {
    const old = before.get(m.id);
    const kept = old && sameValue(old, m) ? old : m;
    same &&= kept === prev[i];
    return kept;
  });
  return same ? prev : out;
}

/** "Pin" (optimistic): PUT /pins; throws when the hub refuses, with the pins put back. */
export function savePins(pins: AgentPins): Promise<void> {
  return save("pins", "/pins", pins, pinsSaves);
}

/** Older hubs have no exact lookup. A filtered or grouped list may be the only view with a newer
 *  row for an open chat. Read its mounted source on demand, without retaining the list's data. */
type AgentRowSource = () => Session | undefined;
const mountedAgentRows = new Map<string, Set<AgentRowSource>>();

export function mountAgentRowSource(id: string, read: AgentRowSource): () => void {
  const sources = mountedAgentRows.get(id) ?? new Set<AgentRowSource>();
  sources.add(read);
  mountedAgentRows.set(id, sources);
  return () => {
    sources.delete(read);
    if (!sources.size && mountedAgentRows.get(id) === sources) mountedAgentRows.delete(id);
  };
}

/** The menu may have opened on a filtered row outside the retained detail cache. Prefer the
 *  latest hub state if a list refresh or a push arrived while the menu was open. */
const seenRowTime = (s: Session) => Math.max(timeMs(s.updated_at), timeMs(s.state_since), timeMs(s.seen_at));
function currentAgentMenuRows(shown: Session): Session[] {
  const { machine_id: mid, session_id: sid } = shown;
  const matches = (row: Session) => row.machine_id === mid && row.session_id === sid;
  const current = getSession(mid, sid);
  if (current?.deleted) return [current];
  // getSession prefers a retained detail even when one of the lists has received a newer row.
  const listed = runtimeAgents.getSnapshot().rows.find(matches);
  const summary = state.sessionSummaries.find(matches);
  const mounted = Array.from(mountedAgentRows.get(runtimeIdentity(shown)) ?? [], (read) => read());
  return [current, listed, summary, shown, ...mounted].filter((row): row is Session => row !== undefined);
}

function activityTimeNs(s: Session): bigint {
  const updated = timeNs(s.updated_at) ?? 0n;
  const since = timeNs(s.state_since) ?? 0n;
  return updated > since ? updated : since;
}

export function canInterruptAgentRow(shown: Session, allowAwaiting = false): boolean {
  const candidates = currentAgentMenuRows(shown).map((s) => {
    // A read receipt does not grant control. Compare the activity clocks at full wire precision.
    return { s, at: activityTimeNs(s) };
  });
  const newest = candidates.reduce((latest, row) => row.at > latest ? row.at : latest, 0n);
  // A conflicting row at the same instant can veto an interrupt.
  return candidates.every(({ s, at }) => at < newest || (allowAwaiting ? sessionCan(s, "interrupt") : sessionMenuActions(s).includes("stop")));
}

export function markRowSeen(shown: Session) {
  const newest = currentAgentMenuRows(shown).map((s) => {
    const activity = activityTimeNs(s);
    const receipt = timeNs(s.seen_at) ?? 0n;
    return { s, at: activity > receipt ? activity : receipt };
  }).reduce((latest, row) => row.at > latest.at || (row.at === latest.at && !unseen(row.s)) ? row : latest);
  const s = newest.s;
  if (s.deleted || !unseen(s)) return;
  const cached = state.sessions[s.machine_id]?.find((row) => row.session_id === s.session_id);
  // A newer list summary updates only an existing detail's list fields. Keep paged-only summaries off the detail cache.
  const updated = cached && (cached === s ? cached : { ...listedOver(cached, s), waiting: cached.waiting });
  markSingleSeen(s, updated, true); // the row's Mark as seen: the user's own, counts in manual mode (#7356)
}

/** "Mark all as seen": every finished one of these nobody has seen (Unread, Just finished) is seen now, in one update of the list (iOS AppModel.markSeen). The
 * hub pushes the sessions back as seen; the list does not wait for it, and each waits in the seen outbox until it does. */
export function markSeen(list: Session[]) {
  // Mark all as seen lets every row in its scope go at once, including ones already read and held in place (#12585).
  releaseSeen(list.map(agentKey));
  const keys = new Set<string>();
  const retained = new Map(Object.values(state.sessions).flat().map((s) => [runtimeIdentity(s), s]));
  const now = new Date().toISOString();
  const changed: Session[] = [];
  const marks: Record<string, SeenMark> = {};
  for (const given of list) {
    const id = runtimeIdentity(given);
    if (keys.has(id)) continue;
    keys.add(id);
    // The full-list fallback can supply rows absent from the bounded store. Retain only acted-on rows,
    // and honor a more recent local state (for example, an agent that has started working again).
    const current = retained.get(id);
    const s = current && seenRowTime(current) >= seenRowTime(given) ? current : given;
    const mark = newMark(s, Date.now(), now);
    if (!mark) continue;
    marks[id] = deliverSeen(s.machine_id, s.session_id, { ...mark, manual: true }); // the user's own: counts in manual mode
    changed.push({ ...seenCopy(s), seen_at: now });
  }
  if (!changed.length) return;
  // one update of the list: the marks and the rows they hold seen together
  applyCompleteSessions(changed, [], { seen: { ...state.seen, ...marks } });
  scheduleSeenCheck();
}

export function putLaunch(launch: AgentLaunch) {
  set({ launches: { ...state.launches, [launch.id]: launch } });
}

/** Forget one launch this device kept (a failed start the person discarded): nothing is sent, retried or acknowledged. */
export function dropLaunch(id: string) {
  const { launches } = state;
  const launch = launches[id];
  if (!launch) return;
  releaseAttachments(launch.attachments);
  const next = { ...launches };
  delete next[id];
  set({ launches: next });
}

export function setOutbox(key: string, list: OutboxEntry[]) {
  if (conversationKeyDeleted(key)) list = [];
  const next = { ...state.outbox };
  if (list.length) next[key] = list;
  else delete next[key];
  set({ outbox: next });
}

/** Applies only the hub's successful deletion or its authoritative tombstone/event. */
export function markConversationDeleted(mid: string, sid: string) {
  rememberConversationDeleted(mid, sid);
  forgetSentHistory(key(mid, sid));
  const id = runtimeIdentity({ machine_id: mid, session_id: sid } as Session);
  rowHints.delete(id);
  const outbox = { ...state.outbox };
  delete outbox[key(mid, sid)];
  const taskRows = { ...state.taskRows };
  delete taskRows[id];
  for (const [manager, info] of assistantByManager) {
    assistantByManager.set(manager, {
      ...info,
      conversations: info.conversations.filter(availableConversation),
      ...(info.pinned_conversations ? { pinned_conversations: info.pinned_conversations.filter((pin) => pin.conversation_id !== sid) } : {}),
    });
  }
  send({ type: "unsubscribe", machine_id: mid, session_id: sid });
  sessionListeners.delete(key(mid, sid));
  const nextAssistant = state.assistant?.pinned_conversations?.some((pin) => pin.conversation_id === sid)
    ? { ...state.assistant, pinned_conversations: state.assistant.pinned_conversations.filter((pin) => pin.conversation_id !== sid) }
    : state.assistant;
  if (nextAssistant !== state.assistant) assistantRoleRev++;
  set({ outbox, taskRows, sessions: state.sessions, sessionSummaries: state.sessionSummaries, agentSummaries: state.agentSummaries, assistant: nextAssistant });
}

// A deleted conversation leaves the list right away; the hub's next sessions push agrees (docs/protocol/protocol.md DELETE /sessions).
export function dropSession(mid: string, sid: string) {
  const list = state.sessions[mid];
  if (!list?.some((x) => x.session_id === sid)) return;
  set({ sessions: { ...state.sessions, [mid]: list.filter((x) => x.session_id !== sid) } });
}

/** `opts.undelivered`: `s.undelivered` is the list (the hub's whole row, which leaves it out once none is left, or a
 *  change of the list itself: lib/undelivered.ts and its actions). Without it an Agent's row keeps the messages held for
 *  it (#10661): a change made from an earlier copy of the row, or a node's row, which never carries them, must not drop
 *  them. A Persona chat's row is merged as before (#10194). */
export function upsertSession(s: Session, opts: { undelivered?: boolean } = {}) {
  if (s.deleted) { markConversationDeleted(s.machine_id, s.session_id); return; }
  if (!availableConversation(s)) return;
  const list = state.sessions[s.machine_id] ?? [];
  const i = list.findIndex((x) => x.session_id === s.session_id);
  const next = i < 0 ? [...list, s] : list.map((x, j) => {
    if (j !== i) return x;
    const merged = { ...x, ...s };
    clearUnlistedFallback(merged, x, s);
    // A Persona chat's row leaves the kept messages out once none is left (#10194): not kept from the old row then.
    if (s.assistant) merged.undelivered = s.undelivered;
    else if (!x.assistant) merged.undelivered = opts.undelivered ? s.undelivered : x.undelivered; // an Agent's (#10661)
    // A completed or cancelled change disappears from the next snapshot (omitempty).
    // Local writes spread the current row, so unrelated edits keep the other pending fields.
    merged.pending_permission_mode = s.pending_permission_mode;
    merged.permission_change_failed = s.permission_change_failed;
    merged.bypass_pending = s.bypass_pending;
    merged.pending_effort = s.pending_effort;
    merged.effort_change_failed = s.effort_change_failed;
    merged.pending_model = s.pending_model;
    if (s.agent === "codex") merged.permission_mode = s.permission_mode;
    merged.background_working = s.background_working;
    merged.background_waiting = s.background_waiting;
    merged.background_stalled_since = s.background_stalled_since;
    // An optimistic action can start from getSession's summary fallback. A later complete info response must
    // drop its scalar summary markers, or they keep overriding the complete task arrays indefinitely.
    if (typeof s.waiting !== "boolean") {
      delete merged.waiting;
      delete merged.background_count;
      delete merged.running_subagents;
      delete merged.running_workflows;
      delete merged.background_tasks_count;
      delete merged.workflow_progress;
      if (isCompleteSessionRow(s)) markCompleteSessionRow(merged);
      merged.background = s.background;
      merged.background_ended = s.background_ended;
      merged.subagents = s.subagents;
      merged.workflows = s.workflows;
      // Left out once nothing is paused after a refusal. Only a complete row says so: a summary never carries them.
      merged.updates_paused = s.updates_paused;
      merged.updates_paused_count = s.updates_paused_count;
      syncQueuedFields(merged, s);
    } else {
      // A summary is a complete projection: omitted zero counts and a disappeared run clear the previous one.
      merged.background_count = s.background_count ?? 0;
      merged.running_subagents = s.running_subagents ?? 0;
      merged.running_workflows = s.running_workflows ?? 0;
      merged.background_tasks_count = s.background_tasks_count;
      merged.workflow_progress = s.workflow_progress;
      const background = pruneSummaryBackground(merged.background, s);
      if (background === undefined) delete merged.background;
      else merged.background = background;
    }
    return merged;
  });
  set({ sessions: { ...state.sessions, [s.machine_id]: next }, ...syncAssistant(s.machine_id, [s]) });
}

/**
 * Optimistically records an archive/unarchive on the machine's live session row (#26006).
 * The archive POST succeeds and `refreshAssistant()` drops the conversation from the
 * assistant snapshot (withArchived=false), but the WS `sessions` list can lag; without
 * this flag `sidebarConversations` re-injects the stale unarchived live row into Recent
 * until the next push. The hub's own next sessions push agrees (it carries archived).
 */
export function setConversationArchived(machineId: string, sessionId: string, archived: boolean) {
  const list = state.sessions[machineId];
  if (!list?.some((x) => x.session_id === sessionId)) {
    if (archived && state.assistant?.pinned_conversations?.some((pin) => pin.conversation_id === sessionId)) {
      assistantRoleRev++;
      patchAssistant({ pinned_conversations: state.assistant.pinned_conversations.filter((pin) => pin.conversation_id !== sessionId) });
    }
    return;
  }
  const next = list.map((x) => (x.session_id === sessionId ? { ...x, archived } : x));
  const synced = syncAssistant(machineId, next);
  const currentAssistant = synced.assistant ?? state.assistant;
  if (archived && currentAssistant?.pinned_conversations?.some((pin) => pin.conversation_id === sessionId)) {
    assistantRoleRev++;
    synced.assistant = {
      ...currentAssistant,
      pinned_conversations: currentAssistant.pinned_conversations.filter((pin) => pin.conversation_id !== sessionId),
    };
  }
  set({ sessions: { ...state.sessions, [machineId]: next }, ...synced });
}

/** What became of each conversation the assistant was read again for (unlistedConversations), by the page it was read
 *  for (pageOf: another manager's page reads its own answer): the reads so far, at most UNLISTED_TRIES; whether one is
 *  on its way; and whether a row of it came meanwhile (archived, renamed: a state newer than that read's), in which case
 *  another read follows it. A read that failed, was not taken or did not list it leaves it to be asked about again at
 *  its next row (review of #10199: the hub can list a new conversation a moment after its row comes). */
const askedForUnlisted = new Map<string, { tries: number; reading: boolean; changed: boolean }>();
const UNLISTED_TRIES = 3;

/** `rows` (of the assistant's machine) bring conversations the held answer does not list (#10190): one another client
 *  made, or a background supervisor the hub made since (#5082). The answer is read again for them, so the conversation
 *  comes in with everything it gives one (its manager noted for its requests, its title, its details), not as a list row
 *  laid in by this page. */
function askAboutUnlisted(rows: readonly Session[]) {
  const a = state.assistant;
  if (!a) return;
  const page = pageOf();
  const key = (id: string) => `${page}\u0000${id}`;
  for (const r of rows) {
    const e = askedForUnlisted.get(key(r.session_id));
    if (e?.reading) e.changed = true;
  }
  readUnlisted(unlistedConversations(a, rows).map(key).filter((k) => {
    const e = askedForUnlisted.get(k);
    return !e || (!e.reading && e.tries < UNLISTED_TRIES);
  }));
}

function readUnlisted(keys: string[]) {
  if (!keys.length) return;
  for (const k of keys) {
    const e = askedForUnlisted.get(k) ?? { tries: 0, reading: false, changed: false };
    askedForUnlisted.set(k, { tries: e.tries + 1, reading: true, changed: false });
  }
  // Once listed, its rows are no longer unlisted ones: only a row that came while this read was on its way reads again.
  const settle = () => {
    const again: string[] = [];
    for (const k of keys) {
      const e = askedForUnlisted.get(k);
      if (!e) continue; // signed out meanwhile (reset)
      e.reading = false;
      if (e.changed && e.tries < UNLISTED_TRIES) again.push(k);
    }
    readUnlisted(again);
  };
  void refreshAssistant().then(settle, settle);
}

// The assistant's conversations are sessions on its machine too: the change that keeps the copy in `assistant`
// current, to go with the sessions' own (one update, not two).
function syncAssistant(mid: string, list: Session[]): Partial<State> {
  const a = state.assistant;
  if (!a) return {};
  // A machine push is the assistant's own only by machine or by the stamped shared manager (#31841). The same-host
  // fast path keeps the original whole-list behavior; a remote/empty envelope first stamps rows missing a machine with
  // the envelope mid, then admits only belonging rows so unlisted asks and the overlay never touch the rest.
  const sameHost = Boolean(a.machine_id) && a.machine_id === mid;
  const admitted = sameHost ? list : list
    .map((s) => (s.machine_id ? s : { ...s, machine_id: mid }))
    .filter((s) => rowBelongsToAssistant(a, s));
  if (!sameHost && !admitted.length) return {};
  askAboutUnlisted(admitted);
  if (!a.conversations.length) return {};
  const lookup = assistantSessionLookup(admitted);
  let changed = false;
  const convs = a.conversations.map((c) => {
    const s = lookup(c);
    if (!s) return c;
    // a push carries its machine's whole list, parsed anew in a full snapshot: a conversation it leaves as it was keeps
    // its object (the sidebar's memoized rows compare by identity)
    let next: Session;
    if (typeof s.waiting === "boolean") {
      next = listedOver(c, s);
      if (next === c) return c;
      changed = true;
      return next;
    }
    next = { ...c, ...s };
    if (s.background_working === undefined) delete next.background_working;
    if (s.background_waiting === undefined) delete next.background_waiting;
    if (s.background_stalled_since === undefined) delete next.background_stalled_since;
    if (s.updates_paused === undefined) delete next.updates_paused;
    if (s.updates_paused_count === undefined) delete next.updates_paused_count;
    delete next.waiting;
    delete next.background_count;
    delete next.running_subagents;
    delete next.running_workflows;
    delete next.background_tasks_count;
    delete next.workflow_progress;
    if (s.background === undefined) delete next.background;
    else next.background = s.background;
    if (s.background_ended === undefined) delete next.background_ended;
    else next.background_ended = s.background_ended;
    if (s.subagents === undefined) delete next.subagents;
    else next.subagents = s.subagents;
    if (s.workflows === undefined) delete next.workflows;
    else next.workflows = s.workflows;
    syncQueuedFields(next, s);
    if (sameValue(next, c)) return c;
    changed = true;
    return next;
  });
  return changed ? { assistant: withRuntimeConversations(a, convs) } : {};
}

/** Synchronizes queue metadata on a fresh shallow copy of a complete session row, never keeping orphan
 *  queued_unconfirmed or queued_relayed markers when queued itself is empty or omitted. */
function syncQueuedFields(dst: Session, src: Session) {
  const hasQueued = Boolean(src.queued?.length);
  if (src.queued === undefined) delete dst.queued;
  else dst.queued = src.queued;
  if (!hasQueued || src.queued_unconfirmed === undefined) delete dst.queued_unconfirmed;
  else dst.queued_unconfirmed = src.queued_unconfirmed;
  if (src.withdrawn_queued_ids === undefined) delete dst.withdrawn_queued_ids;
  else dst.withdrawn_queued_ids = src.withdrawn_queued_ids;
  if (!hasQueued || src.queued_relayed === undefined) delete dst.queued_relayed;
  else dst.queued_relayed = src.queued_relayed;
}

// ── pending interactions ───────────────

// Every change to the pending interactions (an event, an answer from this page), numbered: a /interactions snapshot
// asked for before a change must not undo it when it lands. refresh() waits for /sessions too (seconds on a busy hub),
// so without this a card answered meanwhile came back, clickable, and answering it again said "no longer pending".
let ixRev = 0;
export const ixChanges = new Map<string, { rev: number; ix: Interaction | null }>();
const IX_CHANGES_KEPT = 500;

function refreshCountsForCard(prev: Interaction | undefined, next: Interaction | undefined) {
  if (!isHeldLevel(prev?.push_level) && !isHeldLevel(next?.push_level)) return;
  if (supportsPagedAgents(state.features)) {
    const agentsList = runtimeAgents.getSnapshot();
    if (agentsList.loaded || agentsList.loading || agentsList.error !== null) runtimeAgents.invalidate();
  } else if (state.features.includes(SESSIONS_LIST_FEATURE)) {
    runtimeSessions.invalidate();
  }
}

export function setPushGrading(pushGrading: boolean) {
  if (state.pushGrading !== pushGrading) set({ pushGrading });
}

export function interactionByID(id: string) {
  return state.interactions.find((ix) => ix.id === id);
}

export function changeInteraction(id: string, ix: Interaction | null) {
  if (ix) ix = toldCard(ix);
  rememberLatest(ixChanges, id, { rev: ++ixRev, ix }, IX_CHANGES_KEPT);
  // the hub sends every pending card again now and then: one that says what the page has already changes nothing
  const old = ix && interactionByID(id);
  if (old && JSON.stringify(old) === JSON.stringify(ix)) return;
  const interactions = state.interactions.filter((i) => i.id !== id);
  if (ix) interactions.push(ix);
  else dropElicitationDraft(id); // over here or elsewhere: what was typed into it goes with it
  if (!ix && interactions.length === state.interactions.length) return;
  set({ interactions });
}

/** Show an accepted answer immediately, without restoring a card the hub has already closed. */
export function markCardAnswerQueued(ix: Interaction) {
  const current = interactionByID(ix.id);
  if (current && current.created_at === ix.created_at && !current.answer_delivery) {
    changeInteraction(ix.id, { ...current, answer_delivery: "queued" });
  }
}

/** The pending interactions from a snapshot asked for at revision `before`, with what changed since. */
export function mergeInteractions(snapshot: Interaction[], before: number): Interaction[] {
  const out = new Map(snapshot.filter((i) => !occurrenceCovered(endedHere, i) && !occurrenceCovered(resolvedSeen, i)).map((i) => {
    const current = interactionByID(i.id);
    return [i.id, current && laterTime(current.created_at, i.created_at) ? current : toldCard(i)];
  }));
  for (const [id, c] of ixChanges) {
    if (c.rev <= before) continue;
    out.delete(id);
    if (c.ix) out.set(id, c.ix);
  }
  return [...out.values()];
}

const ANSWERED_MS = 20_000;

// Cards this page ended (answered, found over, handed back), keyed by the occurrence's creation time. Until the node
// ends one, the hub's pending cards still list it. A later occurrence may reuse the id and must remain answerable;
// an absent timestamp keeps the legacy id-only behavior (#1541, #11310). A failed answer does not end its card.
const endedHere = new Map<string, string | undefined>();
const ENDED_KEPT = 500;

function laterTime(a: string | undefined, b: string | undefined): boolean {
  const left = timeNs(a), right = timeNs(b);
  return left !== null && right !== null && left > right;
}

function rememberOccurrence(markers: Map<string, string | undefined>, id: string, occurrence: string | undefined, kept: number) {
  if (markers.has(id) && !laterTime(occurrence, markers.get(id))) return;
  rememberLatest(markers, id, occurrence, kept);
}

function occurrenceCovered(markers: Map<string, string | undefined>, ix: Interaction): boolean {
  return markers.has(ix.id) && !laterTime(ix.created_at, markers.get(ix.id));
}

/**
 * An interaction this page answered (or found over when it tried): its occurrence goes at once, without waiting for
 * the hub's interaction_resolved, which may be late or lost with a socket. A delayed response for an older occurrence
 * does not remove its same-id replacement. With `answer` it shows answered for a while.
 */
export function endInteraction(id: string, answer?: AnsweredCard, occurrence?: string) {
  occurrence = answer?.ix.created_at ?? occurrence;
  rememberOccurrence(endedHere, id, occurrence, ENDED_KEPT);
  const current = interactionByID(id);
  if (current && laterTime(current.created_at, occurrence)) return;
  changeInteraction(id, null);
  if (!answer) return;
  const previous = state.answered[id];
  if (previous && laterTime(previous.ix.created_at, occurrence)) return;
  const card = { ...answer, at: answer.at ?? Date.now(), withdrawn: answer.withdrawn || answer.already === true || occurrenceCovered(resolvedSeen, answer.ix) };
  set({ answered: { ...state.answered, [id]: card } });
  setTimeout(() => dropAnswered(id, card), ANSWERED_MS);
}

// Cards the hub has withdrawn (interaction_resolved), keyed by occurrence when the hub supplies it.
const resolvedSeen = new Map<string, string | undefined>();
const RESOLVED_KEPT = 200;

/** The hub withdrew a card (interaction_resolved, on the same socket as the sessions pushes). */
export function cardWithdrawn(id: string, occurrence?: string) {
  rememberOccurrence(resolvedSeen, id, occurrence, RESOLVED_KEPT);
  const cur = state.answered[id];
  if (!cur || cur.withdrawn || (occurrence && laterTime(cur.ix.created_at, occurrence))) return;
  set({ answered: { ...state.answered, [id]: { ...cur, withdrawn: true } } });
}

/** Takes an answered card away (its time is up, or closed); `only` keeps a newer one for the same id (the same answer
 *  marked withdrawn since is still that one: compared by its time). */
export function dropAnswered(id: string, only?: AnsweredCard) {
  const cur = state.answered[id];
  if (!cur || (only && cur !== only && cur.at !== only.at)) return;
  const answered = { ...state.answered };
  delete answered[id];
  set({ answered });
}

/** interaction_resolved with answered_by "assistant": the card it answered (the page had it pending, or just answered
 *  it too and lost) stays in its chat with what the assistant answered and why; a card the page never saw is the
 *  session history's to show. */
function answeredForUser(msg: Record<string, unknown>) {
  const id = msg.id as string;
  const occurrence = typeof msg.created_at === "string" ? msg.created_at : undefined;
  const pending = interactionByID(id);
  const answered = state.answered[id]?.ix;
  const ix = occurrence
    ? (pending?.created_at === occurrence ? pending : answered?.created_at === occurrence ? answered : undefined)
    : pending ?? answered;
  if (ix) keepDelegated(ix, msg);
}

// Delegated answers kept in their chats at most, the oldest put away first: a tab left open for days on many agents.
const DELEGATED_KEPT = 50;

/** A question the assistant answered for the user (`r`: its answers and reason, from interaction_resolved or from the
 *  hub's reply to this page's own answer that came second): it leaves the pending cards and stays in its chat. This
 *  page's own answer lost, so its "Answered" card goes. */
export function keepDelegated(ix: Interaction, r: Record<string, unknown>) {
  if (ix.kind !== "question") return;
  const current = interactionByID(ix.id);
  if (!current || !laterTime(current.created_at, ix.created_at)) changeInteraction(ix.id, null);
  const answered = { ...state.answered };
  if (!state.answered[ix.id] || !laterTime(state.answered[ix.id].ix.created_at, ix.created_at)) delete answered[ix.id];
  const previous = state.delegated[ix.id];
  if (previous && laterTime(previous.ix.created_at, ix.created_at)) return;
  const card: DelegatedAnswer = previous && !laterTime(ix.created_at, previous.ix.created_at)
    ? previous
    : { ix, answers: answersIn(r.answers), reason: typeof r.reason === "string" ? r.reason : "", at: Date.now() };
  const delegated = { ...state.delegated, [ix.id]: card };
  const ids = Object.keys(delegated);
  for (const old of ids.slice(0, Math.max(0, ids.length - DELEGATED_KEPT))) delete delegated[old];
  set({ delegated, answered });
}

/** The user changed a delegated answer (interaction_reanswered, or this page's own POST …/reanswer once it went). The
 *  hub sends only the questions that changed: an earlier change to another question of the card stays. */
export function noteReanswer(id: string, answers: Record<string, string>) {
  if (!id || !Object.keys(answers).length) return;
  const before = state.reanswered[id]?.answers;
  set({ reanswered: { ...state.reanswered, [id]: { answers: { ...before, ...answers }, at: Date.now() } } });
}

/** Closes a delegated answer's card in its chat; what was changed stays for the session's history. */
export function dropDelegated(id: string) {
  if (!state.delegated[id]) return;
  const delegated = { ...state.delegated };
  delete delegated[id];
  set({ delegated });
}

// Every request for a list the page keeps whole (/todos, /assistant), numbered: an answer to a request sent before the
// one already applied is older than what the page shows (refresh() waits for /sessions too, seconds on a busy hub) and
// must not put the old list back.
function numbered(path: string) {
  let asked = 0;
  let applied = 0;
  return {
    get revision() { return applied; },
    ask<T>(read: () => Promise<T>) {
      const n = ++asked;
      const owner = credentialOwner();
      const answer = read();
      /** Whether this answer may be applied (no later request's answer is in place); if so it is the one in place now. */
      const fresh = (apply = true) => {
        if (n < applied || owner !== credentialOwner()) return false;
        if (apply) applied = n;
        return true;
      };
      return { answer, fresh };
    },
    /** Every answer still on its way is old now (another login or confirmed mutation). */
    forget() {
      applied = ++asked;
      invalidateInFlightGets(path);
    },
  };
}

// The last to-do list the hub answered and its validator (#9590; the `GET /api/v1/todos` row in docs/assistant/todos.md):
// the hub tags its merged list with `ETag: W/"t1-<hash of its bytes>"` and answers a read naming that tag with a 304 and
// no body. Most {"type":"todos"} pushes change nothing the list holds, so a read sends the tag and a 304 leaves the
// displayed rows in place. The Web's opt-in answer is not a page: it carries every open
// to-do, a bounded closed window and the server's board projection, so it replaces this list whole; older closed
// history uses the advertised cursor.
// Memory only, one login's: reset() drops it, and a tag kept under another login is not sent.
type TodosListAnswer = TodoBoardRead & TodoReadMetadata & { todos: Todo[]; todo_write_seq?: number };

let todoBoardReads: typeof import("../features/tasks/board-reads") | undefined;
const loadTodoBoardReads = () =>
  import("../features/tasks/board-reads").then((m) => (todoBoardReads = m), () => undefined);
let keptTodos: { owner: string; etag: string; revision: string } | null = null;

/** The normalized result every backbone reader returns; applyTodos consumes exactly this shape. */
interface TodosRead {
  answer: TodosListAnswer;
  owner: string;
  etag: string;
  revision: string;
  writeSeq: number;
  notModified: boolean;
  boardReady: boolean;
  /** Legacy list rows carry every direct conversation field, so an omitted `conversation_id`/supervisor is an
   *  authoritative clear. Narrow Core summaries omit them and must never invalidate overlay-only memberships. */
  completeConversationFields?: boolean;
  /** False when active task pagination stopped early (failed later page, page cap, count mismatch, or revision drift),
   *  or when a 200 payload omitted the list array (`todos` / `tasks`). */
  complete?: boolean;
}

/** The legacy merged `/todos` backbone read, unchanged for N-1 hubs and as the single strict fallback. */
async function readTodosLegacy(dedupe: boolean, kept: { etag: string } | null, owner: string): Promise<TodosRead> {
  let etag = "", revision = "", writeSeq = 0, notModified = false;
  const answer = await api<TodosListAnswer>("/todos", {
    query: { closed_limit: TODO_LIST_CLOSED_LIMIT, fields: "list" },
    dedupe,
    headers: kept?.etag ? { "If-None-Match": kept.etag } : undefined,
    onResponse: (headers, status) => {
      notModified = status === 304;
      etag = (notModified ? kept?.etag : headers?.get("ETag")) ?? "";
      revision = headers?.get("X-Persona-Todos-Revision") ?? "";
      writeSeq = Number(headers?.get("X-Persona-Todo-Write-Seq") ?? 0) || 0;
    },
  });
  writeSeq ||= answer?.todo_write_seq ?? 0;
  // A failed chunk load leaves the rows usable and lets another read try the board again.
  const boardReady = !(answer?.board || answer?.boards_by_manager)
    || Boolean(todoBoardReads ?? await loadTodoBoardReads());
  return {
    answer, owner, etag, revision, writeSeq, notModified, boardReady,
    completeConversationFields: true,
    complete: notModified || Array.isArray(answer?.todos),
  };
}

interface DomainTasksPage {
  tasks?: Parameters<typeof taskSummaryToTodo>[0][];
  cards?: WaitingCard[];
  next_cursor?: string;
  counts?: { open: number; closed: number };
}
interface DomainPersonalPage {
  items?: Parameters<typeof personalItemToTodo>[0][];
}

/**
 * Maximum number of waiting rows whose rich detail is fetched per backbone read. The candidate set is the small
 * "needs the owner / owner verification" slice of the active list, so the cap only bounds a pathological hub; the
 * remaining rows keep the conservative fallback projection instead of fanning out an unbounded N+1.
 */
const DOMAIN_DETAIL_ENRICH_MAX = 30;

/** The rich rows of waiting tasks a narrow summary cannot classify or render: from inline `cards`, or on older hubs
 *  without `cards` (#39368), via the lazy board-reads chunk's bounded detail enrichment. */
async function enrichDomainWaitingRows(
  summaries: NonNullable<DomainTasksPage["tasks"]>,
  cards: readonly WaitingCard[],
  owner: string,
): Promise<Map<string, Todo>> {
  const details = waitingCardRows(summaries, cards);
  const candidates = summaries.filter((s) => taskDetailEnrichmentNeeded(s) && !details.has(domainTaskKey(s))).slice(0, DOMAIN_DETAIL_ENRICH_MAX);
  if (!candidates.length) return details;
  const mod = todoBoardReads ?? await loadTodoBoardReads();
  return mod ? mod.enrichMissingDomainDetails(candidates, details, owner) : details;
}

interface ClosedWindow {
  manager: string;
  tasks: Todo[];
  cursor: TodoClosedCursor;
  counts: DomainTasksPage["counts"];
}

type KeptDomainActive = [etag: string, revision: string, tasks: NonNullable<DomainTasksPage["tasks"]>, cards: WaitingCard[], counts: DomainTasksPage["counts"], closeGuard: boolean];
type KeptClosedEntry = [etag: string, window: ClosedWindow];
type KeptDomainReads = [owner: string, active: KeptDomainActive | undefined, closed: Map<string, KeptClosedEntry>, board: [etag: string, value: TodoBoardProjection] | undefined];
let keptDomainReads: KeptDomainReads | null = null;
let domainCacheEpoch = 0;
const pendingDomainCaches = new WeakMap<TodosRead, [number, KeptDomainReads]>();
const clearKeptDomainReads = () => { domainCacheEpoch++; keptDomainReads = null; };
const condHeaders = (etag?: string, base?: Record<string, string>) => etag ? { ...base, "If-None-Match": etag } : base;
const readEtag = (h: Headers | undefined, notMod: boolean, prior?: string) => h?.get("ETag") || (notMod && prior ? prior : "");

// The managers whose closed windows fitted the open list in the last read, and the roster at the time. While that roster
// stands, the next read asks for them together with the open list instead of after it. null: they did not, or there was
// no read yet.
let lastClosedWindows: { owner: string; roster: string; managers: string[] } | null = null;
const rosterManagers = () => currentRoster() ? strictClosedManagerIds(currentRoster(), [], defaultManager()).join() : "";

/**
 * The closed window of each manager. It mirrors legacy `closed_limit=20`. The merged `/tasks` cursor is a cross-manager
 * keyset that a manager-stamped `loadOlderClosed(manager)` replay cannot use, so each owner's closed window is read
 * directly and its own cursor seeded into `closed_cursors` (the same per-manager shape the merged `/todos` answer
 * carries). A manager whose read failed is left out: it must not lose the open backbone or the other managers'
 * history, and a cursor already held in state survives the answer merge.
 */
async function readClosedWindows(
  managers: readonly string[],
  dedupe: boolean,
  keptClosed?: ReadonlyMap<string, KeptClosedEntry>,
): Promise<[Map<string, ClosedWindow>, Map<string, KeptClosedEntry>]> {
  const windows = new Map<string, ClosedWindow>();
  const nextKept = new Map<string, KeptClosedEntry>();
  await Promise.all(managers.map(async (manager) => {
    try {
      const prior = keptClosed?.get(manager);
      let closeGuard = false, notMod = false, etag = "";
      const page = await api<DomainTasksPage>("/tasks", {
        // include=owner_rows keeps the closed owner-only rows and mints a cursor bound to that projection; the
        // matching loadOlderClosed replay sends the same include (the server rejects a cursor across projections).
        query: { filter: "closed", limit: TODO_LIST_CLOSED_LIMIT, include: TASK_INCLUDE_OWNER_ROWS },
        dedupe,
        headers: condHeaders(prior?.[0], stampedHeaders(manager)),
        onResponse: (h, status) => {
          notMod = status === 304;
          etag = readEtag(h, notMod, prior?.[0]);
          if (!notMod) closeGuard = h?.get(TASK_CLOSE_GUARD_HEADER) === "1";
        },
      });
      const win: ClosedWindow = notMod && prior ? prior[1] : {
        manager,
        tasks: (Array.isArray(page.tasks) ? page.tasks : []).map((summary) => {
          const row = taskSummaryToTodo(summary);
          return closeGuard ? { ...row, close_guard_known: true } : row;
        }),
        cursor: { next_cursor: page.next_cursor ?? "", has_more: !!page.next_cursor },
        counts: page.counts,
      };
      windows.set(manager, win);
      if (etag) nextKept.set(manager, [etag, win]);
    } catch {
      // Left out, as above.
    }
  }));
  return [windows, nextKept];
}

/**
 * Strict domain backbone (#34745 / #34278, PR-W1): read the Core task domain, the Personal To-dos module and the
 * Task Workspace board separately and fold them into the same whole-list answer `applyTodos` consumes.
 *
 * Module sources degrade independently: a switched-off/absent module (a non-JSON 404 or any module-route absence)
 * simply contributes no rows/board. The Core `/tasks` read is the one load-bearing route: when it is provably absent
 * *before a handler ran* (an N-1 hub), this makes exactly one legacy `/todos` request and returns its full envelope
 * (board + metadata included). Any handler-level refusal or transport error is rethrown without a replay.
 */
async function readTodosByDomains(dedupe: boolean, _kept: { etag: string } | null, owner: string): Promise<TodosRead> {
  const cacheEpoch = domainCacheEpoch;
  const keptDomain = keptDomainReads?.[0] === owner ? keptDomainReads : null;
  const keptActive = keptDomain?.[1];
  let tasksRevision = "", tasksEtag = "";
  let activeTasks: NonNullable<DomainTasksPage["tasks"]> = [];
  let cards: WaitingCard[] = [];
  let counts: DomainTasksPage["counts"];
  const last = lastClosedWindows;
  lastClosedWindows = null; // until this read has gone well too
  // On startup a single advertised manager can serve both windows from one
  // in-flight snapshot. The same count and manager checks below still guard reuse.
  const roster = currentRoster();
  const solo = !last && dedupe && roster?.managers.length === 1 && roster.managers[0];
  const early = last?.owner === owner && last.roster && last.roster === rosterManagers()
    ? readClosedWindows(last.managers, dedupe, keptDomain?.[2])
    : solo && solo.online && solo.tasks_contracts_v1 && !solo.installing && taskDomainBackboneEnabled(state.features)
      ? readClosedWindows([solo.id], true, keptDomain?.[2]) : undefined;
  let cursor: string | undefined;
  // Page the active domain to the whole open list the legacy `/todos` backbone carried (the Core route caps one
  // page at 200). A safety bound keeps a pathological cursor from looping; the closed window stays bounded below.
  // The include opt-in repeats on every cursor page: the cursor binds to the owner_rows projection.
  let activeCloseGuardHonored = true, activeNotMod = false, activePages = 0, activeComplete = true;
  for (let page = 0; page < 10; page += 1) {
    let pageBody: DomainTasksPage;
    let pageHonored = false;
    try {
      pageBody = await api<DomainTasksPage>("/tasks", {
        query: { filter: "active", limit: "200", include: TASK_INCLUDE_OWNER_ROWS, cards: TASK_CARDS_WAITING, ...(cursor ? { cursor } : {}) },
        dedupe: page === 0 ? dedupe : false,
        headers: page === 0 ? condHeaders(keptActive?.[0]) : undefined,
        onResponse: (headers, status) => {
          const revHeader = headers?.get("X-Persona-Tasks-Revision") ?? "";
          if (page === 0) {
            activeNotMod = status === 304 && !!keptActive;
            tasksEtag = readEtag(headers, activeNotMod, keptActive?.[0]);
            tasksRevision = revHeader || (activeNotMod ? keptActive![1] : "");
            if (activeNotMod) return;
          } else if (tasksRevision && revHeader && revHeader !== tasksRevision) {
            activeComplete = false;
          }
          pageHonored = headers?.get(TASK_OWNER_ROWS_HEADER) === "1";
          if (headers?.get(TASK_CLOSE_GUARD_HEADER) !== "1") activeCloseGuardHonored = false;
        },
      });
    } catch (error) {
      // Only the first request may trigger the single N-1 legacy fallback; a later page failure keeps the rows read.
      if (page === 0 && isPreHandlerRouteAbsent(error)) return readTodosLegacy(dedupe, null, owner);
      if (page === 0) throw error;
      activeComplete = false;
      break;
    }
    if (activeNotMod) {
      activePages = 1;
      [, , activeTasks, cards, counts, activeCloseGuardHonored] = keptActive!;
      break;
    }
    // A marker-less 200 is an N-1 peer that ignored include=owner_rows: the strict projection omits standalone
    // concerns and expired asks, so the complete legacy /todos ledger is the authoritative whole list.
    if (!pageHonored) return readTodosLegacy(dedupe, null, owner);
    activePages += 1;
    if (Array.isArray(pageBody?.tasks)) activeTasks.push(...pageBody.tasks);
    else activeComplete = false;
    if (Array.isArray(pageBody.cards)) cards.push(...pageBody.cards);
    counts = pageBody.counts; // of the whole list, as of the page read last
    cursor = pageBody.next_cursor;
    if (!cursor) break;
  }

  // The narrow active summaries lack the rich projections the Needs-you / To-verify trays and their decision cards
  // consume (`ask`/`supervision`/`view`/`agents`/`origin`/`delivery`). The list's cards bring them; an older hub sends
  // none, and then details are fetched for the small waiting slice (bounded concurrency/cap) and folded over the
  // summaries; failed reads keep a conservative classification floor.
  // This runs alongside the per-manager closed window and the module reads so the enrichment never serializes the
  // first paint behind up to 30 detail requests.
  const detailsPromise = enrichDomainWaitingRows(activeTasks, cards, owner);

  // Wait for the roster when a cold read started before it landed; row managers and the local default cover gaps.
  const closedWindowPromise = (async () => {
    if (!currentRoster()) await initialRosterRead()?.catch(() => undefined);
    const managers = strictClosedManagerIds(currentRoster(), activeTasks.map((task) => task?.manager), defaultManager());
    // Closed windows fit the open list when they are of its managers and count the same tasks. Those that were read
    // along with it and do not are read again, after it: a task that closed in between could be in neither answer.
    const fit = (read: Map<string, ClosedWindow>) => (["open", "closed"] as const).every((of) =>
      managers.reduce((sum, id) => sum + (read.get(id)?.counts?.[of] ?? NaN), 0) === counts?.[of]);
    let closedRead = await early;
    if (!closedRead || !fit(closedRead[0])) {
      closedRead = await readClosedWindows(managers, dedupe, closedRead ? undefined : keptDomain?.[2]);
    }
    const [windows, nextKept] = closedRead;
    lastClosedWindows = fit(windows) ? { owner, roster: rosterManagers(), managers } : null;
    const read = managers.flatMap((id) => windows.get(id) ?? []);
    return [read.flatMap((w) => w.tasks), Object.fromEntries(read.map((w) => [w.manager, w.cursor])), nextKept] as const;
  })();

  // Personal domain: only when the module is advertised. An absent module degrades to no personal rows.
  const personalPromise: Promise<Todo[]> = moduleFeatureEnabled(state.features, PERSONAL_TODOS_MODULE_FEATURE)
    ? api<DomainPersonalPage>("/modules/personal-todos/items", { dedupe })
        .then((personal) => (Array.isArray(personal.items) ? personal.items : [])
          // schedule_only items are represented by their delegated Core task row; never double-count them.
          .filter((item) => item?.schedule_only !== true)
          .map((item) => personalItemToTodo(item)))
        .catch((error) => {
          if (isPreHandlerRouteAbsent(error)) return [];
          throw error;
        })
    : Promise.resolve([]);

  // Workspace board projection is the exact TodoBoardProjection shape the legacy list carried.
  const keptBoard = keptDomain?.[3];
  let boardEtag = "", boardNotMod = false;
  const boardPromise: Promise<TodoBoardProjection | undefined> = moduleFeatureEnabled(state.features, TASK_WORKSPACE_MODULE_FEATURE)
    ? api<TodoBoardProjection>("/modules/task-workspace/board", {
        dedupe,
        headers: condHeaders(keptBoard?.[0]),
        onResponse: (h, status) => {
          boardNotMod = status === 304;
          boardEtag = readEtag(h, boardNotMod, keptBoard?.[0]);
        },
      })
        .then((next) => (boardNotMod && keptBoard ? { ...keptBoard[1] } : next))
        .catch((error) => {
          if (isPreHandlerRouteAbsent(error)) return undefined;
          throw error;
        })
    : Promise.resolve(undefined);

  const [details, [closedTasks, closedCursors, nextKeptClosed], personalRows, board] = await Promise.all([detailsPromise, closedWindowPromise, personalPromise, boardPromise]);
  const activeRows = enrichDomainTaskRows(activeTasks, details);
  const coreRows = [
    ...(activeCloseGuardHonored ? activeRows.map((row) => ({ ...row, close_guard_known: true })) : activeRows),
    ...closedTasks,
  ];

  const todos = mergeDomainTodoRows(coreRows, personalRows);
  const answer: TodosListAnswer = {
    todos,
    ...(Object.keys(closedCursors).length ? { closed_cursors: closedCursors } : {}),
    ...(board ? { board } : {}),
  };
  // The lazy board-read chunk still powers scoped per-manager board refresh.
  const boardReady = !board
    || Boolean(todoBoardReads ?? await loadTodoBoardReads());
  const read: TodosRead = {
    answer, owner, etag: tasksEtag, revision: tasksRevision, writeSeq: 0, notModified: false, boardReady,
    complete: activeComplete && !cursor && !(counts && activeTasks.length < counts.open),
  };
  pendingDomainCaches.set(read, [cacheEpoch, [
    owner,
    activePages === 1 && !cursor && tasksEtag ? [tasksEtag, tasksRevision, activeTasks, cards, counts, activeCloseGuardHonored] : undefined,
    nextKeptClosed,
    boardReady && board && boardEtag ? [boardEtag, board] : undefined,
  ]]);
  return read;
}

// Messages can paint before both hello and the assistant profile. Sidebar reconciliation,
// foreground events and push invalidations all need the same transport decision (#44608).
let taskDiscovery: Promise<boolean> | undefined;
let discoveredRead: { answer: Promise<boolean>; invalidate?: boolean; invalidateDetails?: boolean } | undefined;
let finishTaskDiscovery: ((current: boolean) => void) | undefined;
function beginTaskDiscovery() {
  taskDiscovery = new Promise((resolve) => {
    // Allow one extra interval only while the default manager is absent from the roster or offline there: the hub
    // sends task flags only for a connected manager. Once it is online, an omitted contract flag is the
    // authoritative "no contract" projection, so a legacy hub releases after the first interval.
    const release = () => finishTaskDiscovery?.(true);
    // The extension is granted at most once, so an unadvertising legacy hub still releases after the first interval
    // when its roster entry is already known, and after one bounded extra interval while registration is pending.
    const contractStillPending = (): boolean => {
      if (state.features.includes(TASK_CONTRACTS_FEATURE)) return false;
      const roster = currentRoster();
      const managerId = roster?.default || defaultManager();
      if (!roster || !managerId) return true;
      return !roster.managers.some((m) => m.id === managerId && m.online);
    };
    let extended = false;
    let timer = setTimeout(function tick() {
      if (!extended && contractStillPending() && appSocketReady()) {
        extended = true;
        timer = setTimeout(tick, 4_000);
      } else {
        release();
      }
    }, 4_000);
    finishTaskDiscovery = (current) => {
      clearTimeout(timer);
      discoveredRead = taskDiscovery = finishTaskDiscovery = undefined;
      resolve(current);
    };
  });
}

/** Resolve once the startup capability window has settled (hello/roster advertisement or its bound). Writes that must
 *  not guess the transport await this instead of creating through the legacy route while capabilities are unknown. */
export function waitForTaskDiscovery(): Promise<void> {
  return taskDiscovery ? taskDiscovery.then(() => undefined) : Promise.resolve();
}

async function readTodos(dedupe = false) {
  const owner = credentialOwner();
  const kept = keptTodos?.owner === owner ? keptTodos : null;
  // Capability-gated strict domain cutover: hubs that advertise the Core Task contract (or the kernel profile) read
  // the split domains; an unadvertised/N-1 hub keeps the merged legacy transport. The domain reader itself performs
  // the one strict pre-handler fallback when the `/tasks` route is missing despite the advertisement.
  if (taskDomainBackboneEnabled(state.features)) {
    return readTodosByDomains(dedupe, kept, owner);
  }
  return readTodosLegacy(dedupe, kept, owner);
}

export function applyScopedTodoBoard(scopedTodoBoard: NonNullable<State["scopedTodoBoard"]>, source: TodoBoardProjection) {
  if (!state.boardsByManager && state.todoBoard === source) publishTodoCache({ scopedTodoBoard });
}

const todosAsked = numbered("/todos");
const assistantAsked = numbered("/assistant");
export const assistantReadRevision = () => assistantAsked.revision;
const readBackoff = new ListBackoff();
const todosRecovery = new RestartReadRetry();
// The unmodified 200 body and its validator, partitioned by credential and route ("" for the default).
type KeptAssistant = { owner: string; manager: string; etag: string; body: AssistantInfo; view?: AssistantInfo };
const keptAssistants = new Map<string, KeptAssistant>();
let shownAssistantRead: KeptAssistant | undefined;
let sidebarRevision = 0;
const sidebarUpdates = new Map<string, { revision: number; sidebar: NonNullable<AssistantInfo["sidebar"]> }>();
// The pushed total a read was last sent for because the held answer fell short of it (#31841).
let missingReadFor: number | undefined;
let missingReadTimer: ReturnType<typeof setTimeout> | undefined;
let missingReadPendingTotal: number | undefined;

function clearMissingReadTimer() {
  if (missingReadTimer !== undefined) {
    clearTimeout(missingReadTimer);
    missingReadTimer = undefined;
  }
  missingReadPendingTotal = undefined;
}

/** The hub's sidebar total counts a conversation the held answer does not list: one the assistant opened with
 *  conversation_new, whose list rows never brought it in (#31841; their way in, askAboutUnlisted, stops after three
 *  reads and takes only the assistant's own computer's rows). Read the answer again, once for each new total: the hub
 *  counts it from the same view GET /assistant answers with, so the read brings it. A total the held chats cover, as
 *  every ordinary push's is, reads nothing (#29131). */
function readMissingConversations(total: number) {
  const a = state.assistant;
  if (!a) return;
  if (total <= heldChatCount(a)) {
    missingReadFor = undefined;
    clearMissingReadTimer();
    return;
  }
  if (missingReadFor === total) return;
  const wait = readBackoff.remainingMs("/assistant");
  if (wait > 0) {
    missingReadPendingTotal = Math.max(missingReadPendingTotal ?? 0, total);
    if (missingReadTimer === undefined) {
      missingReadTimer = setTimeout(() => {
        missingReadTimer = undefined;
        const pending = missingReadPendingTotal;
        missingReadPendingTotal = undefined;
        if (pending !== undefined) readMissingConversations(pending);
      }, wait);
    }
    return;
  }
  clearMissingReadTimer();
  missingReadFor = total;
  void refreshAssistant().then((ok) => {
    if (!ok && missingReadFor === total) missingReadFor = undefined;
  }).catch(() => {
    if (missingReadFor === total) missingReadFor = undefined;
  });
}

function clearAssistantReads() {
  missingReadFor = undefined;
  clearMissingReadTimer();
  readBackoff.reset("/assistant");
  keptAssistants.clear();
  clearKeptDomainReads();
  sidebarUpdates.clear();
  shownAssistantRead = undefined;
}
onCredentialChange(clearAssistantReads);

// refresh() calls, numbered the same way: one that started before the last one applied, or before reset(), is older
// than what the page shows and is dropped whole.
const refreshes = { asked: 0, applied: 0 };
// Bumped by every machines push and applyMachine(): a GET /machines answer asked for before one of them is older.
let machinesRev = 0;
// Session pushes, numbered, and the last one per machine: on a hub without deltas a GET /sessions answer asked for
// before a push to a machine must not put that machine's older list back.
let sessionsRev = 0;
const sessionsPushed = new Map<string, number>();

function sessionsChanged(mid: string) {
  sessionsPushed.set(mid, ++sessionsRev);
}

function afterStartupRead(startup: Promise<unknown>, read: () => Promise<unknown>, current: () => boolean) {
  let pending = true;
  const settled = startup.catch(() => {}).then(() => { pending = false; });
  return async () => {
    if (pending) {
      await settled;
      if (!current()) return;
    }
    await read();
  };
}

export function refresh() {
  return refreshState();
}
/** The same without the list of chats, which would open a chat again that the hub refuses (lib/bot-blocked.ts). */
export const refreshCards = () => refreshState(undefined, undefined, !state.loaded);

async function refreshState(readAssistant: () => Promise<unknown> = refreshAssistant, readTodos: () => Promise<void> = refreshTodos, list = true) {
  void refreshAgentsDisplay();
  const gen = ++refreshes.asked;
  const machinesAt = machinesRev;
  const sessionsAt = sessionsRev;
  const before = ixRev;
  // the answers count only if this page changes nothing while they are on their way, and had no change out when they left
  const mutesAt = mutesSaves.out ? -1 : mutesSaves.rev;
  const pinsAt = pinsSaves.out ? -1 : pinsSaves.rev;
  // The main conversation must not wait for the slowest sidebar request. refreshAssistant also guards
  // against an earlier login or manager's answer and invalidates a superseded cached main conversation.
  const assistantDone = readAssistant().catch(() => {});
  // By to-do (the default, #2812) can use the to-dos as soon as they answer.
  const todosDone = readTodos();
  const [sessions, interactions, machines, mutes, pins] = await Promise.allSettled([
    !list ? null : state.features.includes(SESSIONS_LIST_FEATURE)
      ? runtimeSessions.load().then(() => null)
      : state.loaded ? Promise.resolve(null) : api<{ sessions: Session[] }>("/sessions", { dedupe: false }),
    api<{ interactions: Interaction[] }>("/interactions", { dedupe: false }),
    api<{ machines: Machine[] | null }>("/machines", { dedupe: false }),
    api<AgentMutes>("/mutes", { dedupe: false }),
    api<Partial<AgentPins>>("/pins", { dedupe: false }),
    assistantDone, // keep the cold-start loaded gate until the main reference or its error is known
  ]);
  if (gen < refreshes.applied) return todosDone;
  refreshes.applied = gen;
  const patch: Partial<State> = { loaded: true };
  if (sessions.status === "fulfilled" && sessions.value) {
    const by: Record<string, Session[]> = {};
    botNews({ chats: sessions.value.sessions ?? [] });
    for (const s of sessions.value.sessions ?? []) (by[s.machine_id] ??= []).push(s);
    if (deltaOn()) {
      // What the socket pushed is newer than this answer (the request went out before): keep it, take only the Codex
      // history the answer has and the page does not.
      for (const [mid, old] of Object.entries(state.sessions)) by[mid] = sessionRefreshed(by[mid] ?? [], old, true);
    } else {
      // a machine pushed since the request went out keeps what was pushed
      for (const [mid, rev] of sessionsPushed) if (rev > sessionsAt && state.sessions[mid]) by[mid] = state.sessions[mid];
    }
    patch.sessions = by;
  }
  if (interactions.status === "fulfilled" && Array.isArray(interactions.value?.interactions)) {
    botNews({ cards: interactions.value.interactions, since: before });
    patch.interactions = mergeInteractions(interactions.value.interactions, before);
    reconcileMeta[0]++;
  }
  const prevMachines = state.machines;
  if (machines.status === "fulfilled" && machinesAt === machinesRev) patch.machines = receivedMachines(machines.value.machines ?? null);
  if (mutes.status === "fulfilled" && mutesAt === mutesSaves.rev) patch.mutes = { spaces: mutes.value.spaces ?? [], sessions: mutes.value.sessions ?? [], allowed: mutes.value.allowed ?? [] };
  if (pins.status === "fulfilled" && pinsAt === pinsSaves.rev) patch.pins = pinsOf(pins.value);
  set(patch);
  if (patch.machines) wakeTaskLookupsForOnlineMachines(prevMachines, patch.machines);
  await Promise.all([todosDone, assistantDone]);
}

const DECISION_CLEAR_KEYS = ["ask", "decision_review", "decision_later"] as const;

/** A confirmed clear is the own `undefined` `putTodo` records on the row (reconcileTodoAnswerRow, DecisionLater.saved,
 *  TaskDecision). A successful list read replaces the row with a bare Core task summary that structurally omits the
 *  detail-only decision fields, so carry the clear across the replacement; otherwise a stale detail snapshot merged
 *  while its refresh is in flight or after it failed could restore the cleared card. A row that states the key itself,
 *  or a summary whose ask_pending says an ask is open, wins. */
function keepDecisionClears(previous: Todo | undefined, next: Todo): Todo {
  if (!previous) return next;
  let row = next;
  for (const key of DECISION_CLEAR_KEYS) {
    if (Object.prototype.hasOwnProperty.call(next, key) || !Object.prototype.hasOwnProperty.call(previous, key)
      || previous[key] !== undefined || (key === "ask" && next.ask_pending === true)) continue;
    if (row === next) row = { ...next };
    row[key] = undefined;
  }
  return row;
}

const noteTodoManager = (t: Todo) => {
  if (t.manager) noteItemManager(`/todos/${encodeURIComponent(t.id)}`, t.manager);
};

function applyTodos(read: TodosRead) {
  const { answer, owner, etag, revision, writeSeq, notModified, boardReady, completeConversationFields } = read;
  if (notModified) {
    if (revision && keptTodos && keptTodos.etag === etag) keptTodos.revision = revision;
    todosRecovery.reset();
    if (reconcileMeta[1]) reconcileMeta[1] = [...reconcileMeta[1]];
    set({ todosLoaded: true, todosSupported: true, todosError: null, todosRecovering: false, ...(writeSeq ? { todoWriteSeq: writeSeq } : {}) });
    return;
  }
  // Only the answer that may update the rows can replace their validators.
  keptTodos = boardReady && (etag || revision) ? { owner, etag, revision } : null;
  const cached = pendingDomainCaches.get(read);
  keptDomainReads = cached && cached[0] === domainCacheEpoch ? cached[1] : null;
  const list = answer.todos ?? [];
  const { board = null, boards_by_manager: boardsByManager } = boardReady ? answer : {};
  const { olderClosedTodos, scopedTodoBoard } = state;
  const { settings_revision, settings_revisions_by_manager, todo_contract, count_revision, count_revisions_by_manager } = answer;
  const listed = new Set<string>();
  flushDerived();
  const previousByKey = new Map(state.todos.map((todo) => [domainTaskKey(todo), todo]));
  const firstSeen = { ...state.todoFirstSeen };
  const refetchDone = { ...state.todoRefetchDone };
  const rows = list.map((t) => {
    const k = domainTaskKey(t);
    listed.add(k);
    noteTodoManager(t);
    const previous = previousByKey.get(k);
    // Only a relation-complete legacy refresh can disprove an old direct conversation. A narrow Core summary keeps
    // the overlay: its missing conversation_id is not a clear, and a global refresh must not drop scoped proofs.
    if (previous && completeConversationFields) invalidateRemovedDirectConversations(previous, t);
    delete firstSeen[t.id];
    delete refetchDone[t.id];
    return keepDecisionClears(previous, t);
  });
  // A fresh row replaces its history copy. Rows outside the bounded window stay until an explicit write.
  const older = olderClosedTodos.filter((row) => !listed.has(domainTaskKey(row)));
  todosRecovery.reset();
  reconcileMeta[1] = [read.complete !== false, completeConversationFields ? answer : null, rows];
  publishTodoCache({
    todos: [...rows, ...older],
    olderClosedTodos: older,
    sharedBlockers: answer.shared_blockers ?? [],
    todoBoard: board,
    boardsByManager,
    todoRead: { settings_revision, settings_revisions_by_manager, todo_contract, count_revision, count_revisions_by_manager },
    scopedTodoBoard: board && !boardsByManager ? scopedTodoBoard : undefined,
    // A full refresh invalidates in-flight history reads but preserves the cursors and their failures.
    closedCursors: { ...answer.closed_cursors, ...state.closedCursors },
    closedLoading: false,
    todosSupported: true,
    todosLoaded: true,
    todoWriteSeq: writeSeq || answer.todo_write_seq || 0,
    todoFirstSeen: firstSeen,
    todoRefetchDone: refetchDone,
    todosError: null, todosRecovering: false,
    spacesSupported: !list.length || isSpacesSupported(list),
  });
  keepTaskRows([]);
  void lookUpTaskAgents();
}

export function setSpacesSupported(supported: boolean) {
  set({ spacesSupported: supported });
}

type TodoCache = Pick<State, "todos" | "olderClosedTodos">;

const pendingTodoSeen = new Map<string, { owner: string; at: string | null }>();
let beforeTodoSeen: Todo[] | undefined;

function confirmedTodoCache(): TodoCache {
  flushDerived();
  return { todos: beforeTodoSeen ?? state.todos, olderClosedTodos: state.olderClosedTodos };
}

function publishTodoCache(patch: Partial<State>) {
  if (!beforeTodoSeen) return set(patch);
  const base = patch.todos ?? beforeTodoSeen;
  beforeTodoSeen = pendingTodoSeen.size ? base : undefined;
  // Reapply pending marks on the latest rows. The board stays as the manager sent it.
  const todos = base.map((todo) => {
    const mark = pendingTodoSeen.get(JSON.stringify([todo.manager || defaultManager(), todo.id]));
    return mark ? { ...todo, seen_at: mark.at } : todo;
  });
  set({ ...patch, todos });
}

function directConversationIds(todo: Todo): Set<string> {
  const ids = new Set<string>();
  for (const value of [
    todo.origin,
    todo.conversation_id,
    todo.supervision?.supervisor,
    todo.effective_direction_id,
    todo.direction_id,
  ]) {
    const id = value?.trim();
    if (id) ids.add(id);
  }
  return ids;
}

/** Forget only the old direct conversations an explicit row update no longer names; other overlays stay independent. */
function invalidateRemovedDirectConversations(before: Todo, next: Todo): void {
  const nextIds = directConversationIds(next);
  const removed = [...directConversationIds(before)].filter((id) => !nextIds.has(id));
  if (removed.length) forgetScopedTaskMembership(before.id, removed);
}

function replaceTodo(cache: TodoCache, before: Todo | undefined, next: Todo): Partial<TodoCache> {
  const { todos, olderClosedTodos } = cache;
  const update = (t: Todo) => t === before ? next : t;
  const older = before && olderClosedTodos.includes(before)
    ? isClosedForHistory(next) ? olderClosedTodos.map(update) : olderClosedTodos.filter((t) => t !== before)
    : olderClosedTodos;
  return {
    todos: before ? todos.map(update) : [next, ...todos],
    olderClosedTodos: older,
  };
}

/** Keep a Seen mark visible until the hub confirms it. A failure reveals the latest confirmed snapshot. */
export function previewTodoSeen(todo: Todo, at: string | null) {
  const { id, manager } = todo;
  const key = JSON.stringify([manager || defaultManager(), id]);
  if (pendingTodoSeen.has(key)) return;
  const mark = { owner: credentialOwner(), at };
  flushDerived();
  beforeTodoSeen ??= state.todos;
  pendingTodoSeen.set(key, mark);
  publishTodoCache({});
  return (saved?: Todo) => {
    if (pendingTodoSeen.get(key) !== mark) return false;
    pendingTodoSeen.delete(key);
    const base = confirmedTodoCache();
    const current = base.todos.find((t) => t.id === id && sameManager(t.manager, manager));
    if (saved && current && mark.owner === credentialOwner()) {
      todosAsked.forget();
      publishTodoCache(replaceTodo(base, current, {
        ...current, seen_at: saved.seen_at ?? null,
        ...(saved.view && { view: saved.view, primary_wait: saved.primary_wait, wait: saved.wait }),
      }));
      todoReadsChanged({ id, manager });
      return true;
    }
    publishTodoCache({});
    return false;
  };
}

/** Puts a confirmed write in place. Only an explicit creation may add a missing row. */
export function putTodo(todo: Todo, insert = false) {
  const cache = confirmedTodoCache();
  const before = cache.todos.find((t) => t.id === todo.id && (!todo.manager || sameManager(t.manager, todo.manager)));
  const merged = { ...before, ...todo, primary_wait: todo.primary_wait, wait: todo.wait };
  if (before) invalidateRemovedDirectConversations(before, merged);
  todoReadsChanged({ id: todo.id, manager: todo.manager ?? before?.manager });
  // A confirmed local write may have changed projections that do not move `updated_at` (decision_later,
  // decision_review); drop the enriched detail so the next backbone refresh refetches it (#38691 P2).
  invalidateDomainDetailCache(todo.id);
  if (!before && !insert) return;
  todosAsked.forget();
  noteTodoManager(todo);
  reconcileMeta[2] = merged;
  publishTodoCache(replaceTodo(cache, before, merged));
}

export function setClosedHistoryLoading(closedLoading: boolean) {
  set({ closedLoading });
}

export function updateTodoCache(
  update: (cache: TodoCache) => Partial<State>,
  invalidate = false,
) {
  if (invalidate) todosAsked.forget();
  publishTodoCache(update(confirmedTodoCache()));
  if (invalidate) todoReadsChanged();
}

/** Confirm the count revision before publishing any part of a lightweight receipt. */
export function acceptTodoWrite(reply: TodoWriteDelta, manager?: string): boolean {
  const patch = todoBoardReads?.applyTodoCountDelta(state, manager, reply);
  if (patch) {
    todosAsked.forget();
    set(patch);
    return true;
  }
  if (state.todoBoard) todosPushed();
  return false;
}

// A push that says the to-dos changed ({"type":"todos"}, a task's feed item) comes in bursts. Settle 200 ms, then ask
// the hub's cheap merged revision when every manager supports it (#13804). Only a changed revision reads the complete
// list. Hidden pages leave the pending push until they become visible; old hubs keep the original full-read path.
// What this page itself just changed still reads at once (refreshTodos).
// The loop itself loads on the first push, not with the first screen. The epoch drops a load that reset beat.
let pushedEpoch = 0;
let pushedHidden = false; // only a failed hidden import; the loaded loop owns its own pending push
let resetPushedTodos: () => void = () => {};

export function todosPushed() {
  // Detach in-flight reads on both prefixes. The /todos invalidation covers the list backbone; the /tasks one covers
  // every migrated and upcoming Core twin GET (deliverables, pipeline, decisions, timeline, reports, handoffs, …).
  // Without it a push that lands while a /tasks sub-resource GET is dedupe-shared can reuse the hub's 409 from the
  // changed updated_at and swallow the refresh (#34522 ARK P2). Deleting the entry lets the next read open a fresh
  // request; the old request is not aborted here, so its own waiter still gets its answer.
  invalidateInFlightGets("/todos");
  invalidateInFlightGets("/tasks");
  const epoch = pushedEpoch;
  void import("./todo-pushes").catch(() => null).then((m) => {
    if (epoch !== pushedEpoch) return;
    pushedHidden = false;
    if (!m) {
      if (pageInFront()) void refreshTodos({ invalidateDetails: true });
      else pushedHidden = true;
      return;
    }
    resetPushedTodos = m.reset;
    // Positional hooks keep their property names out of the first-screen chunk; the lazy module names the tuple.
    // The revision token and endpoint follow the active backbone domain: the strict `/tasks` domain reuses only the
    // Core snapshot (`X-Persona-Tasks-Revision`), while personal-side changes keep the coarse full-list refresh.
    const domainBackbone = taskDomainBackboneEnabled(state.features);
    m.push([
      () => {
        if (!keptTodos || keptTodos.owner !== credentialOwner()) return "";
        if (domainBackbone) return keptTodos.revision;
        return hubHas(state.features, "todo_revision") ? keptTodos.revision : "";
      },
      // A push-triggered full read follows an external change (e.g. another device deferred/resumed or dismissed a
      // decision). Those projections live outside the task row and do not move `updated_at`, so drop the enriched
      // detail cache before reading; the push loop's 200ms settle + 2s gap still bounds the fan-out (#38691 P2).
      () => refreshTodos({ invalidateDetails: true }),
      pageInFront,
      api,
      () => todoReadsChanged("detail"),
      () => domainBackbone ? "/tasks/revision" : "/todos/revision",
      () => !domainBackbone,
      () => readBackoff.remainingMs("/todos"),
    ]);
  });
}

export function refreshTodos(opts?: { coalesce?: boolean; invalidate?: boolean; invalidateDetails?: boolean }): Promise<void> {
  return refreshTodosApplied(opts).then(() => undefined);
}

/** The read result is for ensureTodo; the public refresh keeps its historical void result. */
async function refreshTodosApplied(opts?: { coalesce?: boolean; invalidate?: boolean; invalidateDetails?: boolean }): Promise<boolean> {
  if (taskDiscovery) {
    const owner = credentialOwner();
    // All waiters precede dispatch. Preserve the strongest invalidation requested
    // before discovery, then allow later writes to start a fresh read.
    const pending: NonNullable<typeof discoveredRead> = discoveredRead ??= {
      answer: taskDiscovery.then((current): boolean | Promise<boolean> =>
        current && owner === credentialOwner() && refreshTodosApplied({
          coalesce: true, invalidate: pending.invalidate, invalidateDetails: pending.invalidateDetails,
        })),
    };
    pending.invalidate ||= opts?.invalidate;
    pending.invalidateDetails ||= opts?.invalidateDetails;
    return pending.answer;
  }
  if (opts?.invalidate) {
    readBackoff.reset("/todos");
    todosAsked.forget();
    keptTodos = null;
    todosRecovery.reset();
    clearKeptDomainReads();
    resetTaskLookupState();
  }
  // Push-triggered or explicit invalidating reads may follow writes to projections that do not move `updated_at`
  // (decision_later/decision_review); drop the enriched detail cache so the read refetches them (#38691 P2).
  if (opts?.invalidateDetails || opts?.invalidate) invalidateDomainDetailCache();
  todoRefreshCalls++;
  if (todoRefreshCalls === 1) set({ todoRefreshing: true });
  let applied = false;
  const asked = todosAsked.ask(() => readTodos(opts?.coalesce === true));
  try {
    const read = await asked.answer;
    readBackoff.recordSuccess("/todos");
    if (asked.fresh()) {
      applyTodos(read);
      todoReadsChanged();
      applied = true;
    }
  } catch (reason) {
    readBackoff.recordFailure("/todos", reason);
    if (!asked.fresh()) return false;
    if (reason instanceof ApiError && reason.status === 404) {
      todosRecovery.reset();
      keptTodos = null;
      clearKeptDomainReads();
      publishTodoCache(emptyTodoRead(false, true));
    } else if (todosRecovery.failed(reason, () => void refreshTodos({ coalesce: true }))) {
      set(isManagerOfflineError(reason)
        ? { todosLoaded: true, todosError: errorText(reason), todosRecovering: true }
        : { todosError: null, todosRecovering: true });
    } else {
      todosRecovery.reset();
      set({ todosLoaded: true, todosRecovering: false, todosError: errorText(reason) });
    }
    todoReadsChanged();
  } finally {
    todoRefreshCalls--;
    if (todoRefreshCalls === 0) set({ todoRefreshing: false });
  }
  return applied;
}

let todoRefreshCalls = 0;
const todoEnsureTimers = new Map<string, ReturnType<typeof setTimeout>>();
const legacySecondRead = new Set<string>();

/**
 * A plan/feed named a to-do the held list does not have. Unlike a push-triggered read this skips the settle and the
 * revision shortcut, and forces a full list read. Legacy hubs have no write sequence: a second explicit read after
 * the grace window is what finally lets the card call the task gone.
 */
const pendingEnsure = new Map<string, number | undefined>();
let ensureLoop: Promise<void> | undefined;

export function ensureTodo(id: string, writeSeq?: number): Promise<void> {
  if (!id) return Promise.resolve();
  if (!state.todoFirstSeen[id]) {
    set({ todoFirstSeen: { ...state.todoFirstSeen, [id]: Date.now() } });
  }
  pendingEnsure.set(id, writeSeq ?? pendingEnsure.get(id));
  if (!ensureLoop) {
    ensureLoop = Promise.resolve().then(async () => {
      for (;;) {
        const ids = [...pendingEnsure.entries()];
        pendingEnsure.clear();
        if (ids.length === 0) break;
        const read = await refreshTodosApplied({ invalidate: true });
        for (const [missing, seq] of ids) {
          if (!read || state.todos.some((todo) => todo.id === missing)) continue;
          set({ todoRefetchDone: { ...state.todoRefetchDone, [missing]: Date.now() } });
          if ((!seq || state.todoWriteSeq === 0) && !todoEnsureTimers.has(missing) && !legacySecondRead.has(missing)) {
            legacySecondRead.add(missing);
            scheduleLegacyEnsure(missing, seq);
          }
        }
      }
      ensureLoop = undefined;
    });
  }
  return ensureLoop ?? Promise.resolve();
}

function scheduleLegacyEnsure(id: string, writeSeq?: number) {
  const firstSeen = state.todoFirstSeen[id] ?? Date.now();
  const wait = Math.max(0, HANDOFF_TODO_LEGACY_GRACE_MS - (Date.now() - firstSeen));
  const timer = setTimeout(() => {
    todoEnsureTimers.delete(id);
    if (!state.todos.some((todo) => todo.id === id)) void ensureTodo(id, writeSeq);
  }, wait);
  // A pending grace timer must not keep a Node test process alive.
  (timer as unknown as { unref?: () => void }).unref?.();
  todoEnsureTimers.set(id, timer);
}

function clearTodoEnsureTimers() {
  for (const timer of todoEnsureTimers.values()) clearTimeout(timer);
  todoEnsureTimers.clear();
  legacySecondRead.clear();
  pendingEnsure.clear();
}

/** A setting of the assistant's changed from this page (#8324): the copy in `assistant` shows it before the hub answers. */
export function patchAssistant(patch: Partial<Omit<AssistantInfo, "conversations">>) {
  const a = state.assistant;
  if (!a) return;
  // These preferences can change without a new settings_revision.
  if ("sidebar_derived_nav" in patch || "timezone" in patch || "timezone_picked" in patch ||
      (patch.settings_revision && patch.settings_revision !== a.settings_revision)) {
    assistantAsked.forget();
  }
  if ("leaders" in patch || "pinned_conversations" in patch || "main" in patch || "background_supervisor" in patch) {
    assistantRoleRev++;
  }
  // A Labs receipt can be newer than the last profile response.
  const merged = { ...a, ...(state.labsSeen && { labs_seen: state.labsSeen }), ...patch };
  const bgSeen = mergeBgSeen(merged.manager || shownManager(), merged.background_seen);
  const pinned_conversations = filterOrdinaryPins(normalizeConversationPins(merged.pinned_conversations), merged);
  const assistant = {
    ...merged,
    ...(bgSeen ? { background_seen: bgSeen } : {}),
    ...(pinned_conversations !== undefined ? { pinned_conversations } : {}),
  };
  cacheAssistant(assistant.manager || cacheKey(), assistant);
  carryGroupPreview(a, assistant);
  set({ assistant });
}

/** Optimistically updates `listed_in_agents` across assistant and session rows (#37843). */
export function patchConversationPlacement(
  machineId: string,
  sessionId: string,
  listedInAgents: boolean,
  restorePin?: { pin: ConversationPin; index: number },
) {
  const patchRow = (row: Session): Session =>
    row.session_id === sessionId && (!machineId || !row.machine_id || row.machine_id === machineId)
      ? { ...row, listed_in_agents: listedInAgents || undefined }
      : row;
  const next: Parameters<typeof set>[0] = {};
  const a = state.assistant;
  if (a) {
    const convs = a.conversations.map(patchRow);
    let pins = listedInAgents && a.pinned_conversations
      ? a.pinned_conversations.filter((p) => p.conversation_id !== sessionId)
      : a.pinned_conversations;
    if (!listedInAgents && restorePin) {
      const cur = pins ?? [];
      if (!cur.some((p) => p.conversation_id === restorePin.pin.conversation_id)) {
        const idx = Math.max(0, Math.min(restorePin.index, cur.length));
        pins = [...cur.slice(0, idx), restorePin.pin, ...cur.slice(idx)];
      }
    }
    const assistant = { ...a, conversations: convs, ...(pins !== undefined ? { pinned_conversations: pins } : {}) };
    cacheAssistant(assistant.manager || cacheKey(), assistant);
    next.assistant = assistant;
  }
  const sessions = { ...state.sessions };
  let sessionsChanged = false;
  for (const [mid, rows] of Object.entries(sessions)) {
    if (machineId && mid !== machineId) continue;
    if (rows.some((r) => r.session_id === sessionId)) {
      sessions[mid] = rows.map(patchRow);
      sessionsChanged = true;
    }
  }
  if (sessionsChanged) next.sessions = sessions;
  if (state.sessionSummaries.some((r) => r.session_id === sessionId)) {
    next.sessionSummaries = state.sessionSummaries.map(patchRow);
  }
  if (Object.keys(next).length > 0) set(next);
}

const labsSeenByManager = new Map<string, string[]>();
type BgSeen = AssistantInfo["background_seen"];
let bgSeenMerge: ((manager: string, next?: BgSeen) => BgSeen) | undefined;
let bgSeenReset: (() => void) | undefined;
const mergeBgSeen = (manager: string, next?: BgSeen): BgSeen => bgSeenMerge?.(manager, next) ?? next;

export function setBackgroundSeenMerger(merge: (manager: string, next?: BgSeen) => BgSeen, clear: () => void) {
  bgSeenMerge = merge;
  bgSeenReset = clear;
  for (const [k, info] of assistantByManager) if (info.background_seen) merge(info.manager || k, info.background_seen);
  if (state.assistant?.background_seen) merge(state.assistant.manager || shownManager(), state.assistant.background_seen);
}

export function applyBackgroundSeen(manager: string, update: (current?: BgSeen) => BgSeen) {
  const a = state.assistant, activeMgr = a?.manager || shownManager(), active = Boolean(a && (!manager || activeMgr === manager));
  const key = manager || activeMgr, cached = assistantByManager.get(key);
  const next = update(active ? a?.background_seen : cached?.background_seen);
  if (!next) return;
  if (cached && cached.background_seen !== next) assistantByManager.set(key, { ...cached, background_seen: next });
  if (!active || !a || a.background_seen === next) return;
  const assistant = withBackgroundSeen(a, next);
  cacheAssistant(assistant.manager || cacheKey(), assistant);
  set({ assistant });
}

// A GET started before a receipt or a replayed event can carry a smaller set.
function keepLabsSeen(manager: string, ids: string[]): string[] {
  const before = labsSeenByManager.get(manager);
  if (before && ids.every((id) => before.includes(id))) return before;
  const seen = before ? [...new Set([...before, ...ids])] : ids;
  labsSeenByManager.set(manager, seen);
  return seen;
}

export function acceptLabsSeen(manager: string, ids: string[]) {
  const a = state.assistant;
  if (a && (a.manager || shownManager()) === manager && state.labsSeen) keepLabsSeen(manager, state.labsSeen);
  const seen = keepLabsSeen(manager, ids);
  if (!a || (a.manager || shownManager()) !== manager || state.labsSeen === seen) return;
  const cached = assistantByManager.get(cacheKey()) ?? currentAssistantSnapshot(pageOf())?.assistant;
  if (cached) {
    const assistant = { ...cached, labs_seen: seen };
    cacheAssistant(manager, assistant);
  }
  set({ labsSeen: seen });
}

let shownProfileOwner: string | undefined;
function showAssistant(assistant: AssistantInfo | null, fetched = false, read?: KeptAssistant, owner?: string) {
  // Cached views are display-only until this page receives a profile for the current credential.
  shownProfileOwner = owner;
  assistantRoleRev++;
  if (shownAssistantRead && shownAssistantRead !== read) shownAssistantRead.view = state.assistant ?? undefined;
  if (read) read.view = undefined;
  shownAssistantRead = read;
  const mgr = assistant?.manager || shownManager();
  const bgSeen = assistant ? mergeBgSeen(mgr, assistant.background_seen) : undefined;
  const shown = assistant && bgSeen && assistant.background_seen !== bgSeen ? { ...assistant, background_seen: bgSeen } : assistant;
  const labsSeen = shown?.labs_seen
    ? keepLabsSeen(mgr, shown.labs_seen)
    : fetched ? null : undefined;
  carryGroupPreview(state.assistant, shown);
  set({ assistant: shown, startupMain: undefined, assistantError: null, labsSeen });
}

/** A different default owns every no-header answer still on its way. Retire those reads and ask once for the new one. */
function replaceDefaultAssistant() {
  const manager = defaultManager();
  if (defaultAssistantRetry === manager) return;
  defaultAssistantRetry = manager;
  assistantAsked.forget();
  keptAssistants.delete("");
  restoredAssistant = null;
  assistantByManager.delete("");
  clearAssistantSnapshot("");
  showAssistant(null);
  void refreshAssistant().catch(() => {});
}

type AssistantReconciliation = { manager: string; current: () => boolean; accept: (profile: AssistantInfo) => void };

/** Reads the page's assistant again; true when its answer is the one in place now. After a mutation, reconcile asks
 * its named manager for a fresh body, never an early answer or a 304 preserving a locally patched view. */
export async function refreshAssistant(opts?: { coalesce?: boolean; reconcile?: AssistantReconciliation }): Promise<boolean> {
  const from = pageOf();
  const reconcile = opts?.reconcile;
  if (reconcile && (!reconcile.current() || shownManager() !== reconcile.manager)) return false;
  if (reconcile) readBackoff.reset("/assistant");
  if (!state.assistant) {
    const kept = currentAssistantSnapshot(from);
    restoredAssistant = kept ? { page: from, manager: kept.manager } : null;
    if (kept) showAssistant(kept.assistant);
  }
  const coalesce = !reconcile && opts?.coalesce === true;
  return !from && !managerHeaderFor("/assistant")
    ? trackDefaultAssistantRead(accept => readAssistant(from, coalesce, reconcile, accept))
    : readAssistant(from, coalesce, reconcile);
}

async function readAssistant(from: string, coalesce: boolean, reconcile?: AssistantReconciliation, acceptDictation?: (info: AssistantInfo) => void): Promise<boolean> {
  const owner = credentialOwner();
  const sidebarBefore = sidebarRevision;
  const route = managerHeaderFor("/assistant") ?? "";
  const named = reconcile?.manager || route;
  const routedManager = () => named || (defaultKnown() ? defaultManager() : "");
  const requested = routedManager();
  const cachedRead = reconcile ? undefined : keptAssistants.get(route);
  const kept = cachedRead?.owner === owner && (!requested || cachedRead.manager === requested) ? cachedRead : undefined;
  const token = getToken();
  let status = 200;
  let etag: string | null | undefined;
  const fetchProfile = (dedupe: boolean, validator?: string) => api<AssistantInfo>("/assistant", {
    dedupe,
    cache: "no-store",
    allowNotModified: true,
    token,
    tokenOwner: owner,
    skipManagerSelection: true,
    isAuthContextCurrent: reconcile?.current,
    headers: { ...(named && { [MANAGER_HEADER]: named }), ...(validator && { "If-None-Match": validator }) },
    onResponse: (headers, code) => {
      status = code;
      etag = headers?.get("ETag");
    },
  });
  const read = (dedupe: boolean, validator?: string) => {
    // A routed main can paint without the sidebar. Share the bounded first-message
    // gate with tasks, including overlapping profile refreshes during hello.
    if (!reconcile && state.startupMain?.owner === owner && isMainFirstScreenPending()) {
      return afterFirstMessages().then(() => {
        if (owner !== credentialOwner() || from !== pageOf()) throw new DOMException("Aborted", "AbortError");
        return fetchProfile(true, validator);
      });
    }
    return fetchProfile(dedupe, validator);
  };
  // Only the first cold-start read can take the early answer, before the socket opens and while the page can
  // show only an older localStorage snapshot. It gets its read number now, so this relies on the post-hello
  // read in afterStartupRead to pick up changes since the early request.
  const early = !reconcile && takeEarlyAssistant({ owner, token, page: from, route });
  const asked = assistantAsked.ask<AssistantInfo>(() => {
    if (!early) return read(coalesce, kept?.etag);
    return early.then((answer) => {
      const hint = answer.body;
      if (hint.startup_route) {
        // A route can open the transcript, but has no authority over profile or sidebar state.
        const manager = routedManager();
        if (hint.main && hint.main_machine_id && hint.manager && (!manager || manager === hint.manager)
            && fresh(false) && owner === credentialOwner()) {
          set({ startupMain: { sessionID: hint.main, machineID: hint.main_machine_id, manager: hint.manager, owner } });
        }
        return read(true, kept?.etag);
      }
      etag = answer.etag;
      return hint;
    }, () => read(coalesce, kept?.etag));
  });
  const fresh = (apply = true) => (!reconcile || (reconcile.current() && shownManager() === reconcile.manager))
    && from === pageOf() && route === (managerHeaderFor("/assistant") ?? "") && asked.fresh(apply);
  try {
    let a = await asked.answer;
    if (status === 304 && !kept) {
      if (!fresh(false)) return false;
      a = await read(coalesce);
    }
    if (!fresh()) return false;
    if (status === 304) {
      if (!kept) throw new ApiError(304, "HTTP 304", {}, false);
      a = kept.body;
    }
    if (reconcile && (status !== 200 || !Array.isArray(a?.conversations))) return false;
    const routed = routedManager();
    const manager = a.manager || (status === 304 && kept?.manager) || routed;
    if (routed && manager !== routed) {
      if (!named) replaceDefaultAssistant();
      return false;
    }
    const accepted = status === 304 ? kept : etag && manager && status === 200 ? { owner, manager, etag, body: a } : undefined;
    if (accepted) keptAssistants.set(route, accepted);
    else keptAssistants.delete(route);
    // Keep live rows and local settings laid over this exact 200, including when returning to its page.
    const view = (accepted && (accepted === shownAssistantRead ? state.assistant : accepted.view)) ?? a;
    const normalizedPins = filterOrdinaryPins(normalizeConversationPins(view.pinned_conversations), view);
    const assistant = {
      ...view,
      ...(normalizedPins !== undefined ? { pinned_conversations: normalizedPins } : {}),
      conversations: (view.conversations ?? []).filter(availableConversation),
    };
    // A sidebar push received during this request is newer than its snapshot.
    const pushedSidebar = sidebarUpdates.get(manager || messageManager({}));
    if (pushedSidebar && pushedSidebar.revision > sidebarBefore) assistant.sidebar = pushedSidebar.sidebar;
    // Older profiles can omit the owner. The response still belongs to the manager we requested.
    if (!assistant.manager && manager) assistant.manager = manager;
    if (assistant.labs_seen) assistant.labs_seen = keepLabsSeen(manager || shownManager(), assistant.labs_seen);
    const bgSeen = mergeBgSeen(manager || shownManager(), assistant.background_seen);
    if (bgSeen) assistant.background_seen = bgSeen;
    defaultAssistantRetry = "";
    const scope = feedCacheScope();
    const cached = readFeedCache(scope);
    if (cached && (cached.manager ?? "") === from && (cached.machineID !== mainConversationMachine(assistant) || cached.sessionID !== assistant.main)) discardFeedCache(scope, cached.machineID, cached.sessionID);
    restoredAssistant = null;
    cacheAssistant(manager, assistant);
    // its conversations' own requests (feed, stop…) go to it, whichever manager the page shows later
    // (the default's are not noted: with no header the hub finds their manager itself)
    for (const c of assistant.conversations) noteConversation(c.session_id, route || undefined);
    if (assistant.main) noteConversation(assistant.main, route || undefined);
    acceptDictation?.(assistant);
    showAssistant(assistant, true, accepted, owner);
    reconcile?.accept(assistant);
    readBackoff.recordSuccess("/assistant");
    return true;
  } catch (err) {
    readBackoff.recordFailure("/assistant", err);
    if (fresh()) {
      set({ assistantError: errorText(err), startupMain: undefined });
    }
    throw err;
  }
}

// The last /assistant answer of each manager this page showed: an offline one's history stays viewable (its requests
// answer 503 assistant_offline), and switching back shows the page at once while it is read again.
const assistantByManager = new Map<string, AssistantInfo>();

/** The assistant page asked for: "" the default's (no header goes, whichever manager the default turns out to be),
 *  else the manager picked on it. */
const pageOf = () => chosenManager() ?? "";
/** Where the page's answer is kept: under its manager, the one picked (kept across reloads, so it may be there before
 *  the roster is read) or the default once the roster said which that is; "" before (the default's, whose id is not
 *  known yet), moved under the default's id when it is. */
const cacheKey = () => chosenManager() ?? (defaultKnown() ? defaultManager() : "");

function cacheAssistant(manager: string, assistant: AssistantInfo) {
  assistantByManager.set(cacheKey(), assistant);
  writeAssistantSnapshot(pageOf(), manager, assistant);
}

// The manager whose page is drawn (null: the default's, before the roster said which that is).
let drawnPage = { page: pageOf(), manager: null as string | null };

// Another manager picked on the assistant page, or the default moved while its page is shown: that manager's page, from
// what this page kept of it until the hub answers. The placeholder default becoming the roster's is the same page.
onManagerChoice(() => {
  const page = pageOf();
  const manager = defaultKnown() ? shownManager() : null;
  const same = page === drawnPage.page && (drawnPage.manager === null || manager === null || manager === drawnPage.manager);
  drawnPage = { page, manager };
  if (same) return;
  clearMissingReadTimer();
  readBackoff.reset("/assistant");
  resetSeenVisit();
  assistantAsked.forget();
  restoredAssistant = null;
  let assistant = assistantByManager.get(cacheKey());
  const fetched = !!assistant;
  if (!assistant) {
    const kept = currentAssistantSnapshot(page);
    assistant = kept?.assistant;
    if (kept) restoredAssistant = { page, manager: kept.manager };
  }
  showAssistant(assistant ?? null, fetched);
  void refreshAssistant().catch(() => {});
});

// The default's page read before the roster said which manager that is: it is that one's.
onDefaultManager((was) => {
  if (was.settled && was.id !== defaultManager()) {
    keptAssistants.delete("");
    clearKeptDomainReads();
  }
  if (!was.settled && drawnPage.page === "") drawnPage = { page: "", manager: defaultManager() };
  const kept = assistantByManager.get("");
  const current = pageOf() === "" ? restoredAssistant?.manager || state.assistant?.manager || kept?.manager : undefined;
  const staleKept = kept?.manager && kept.manager !== defaultManager();
  if (staleKept) {
    assistantByManager.delete("");
    clearAssistantSnapshot("");
  }
  if (current && current !== defaultManager()) {
    replaceDefaultAssistant();
    return;
  }
  if (staleKept) return;
  if (was.settled || !kept) return;
  assistantByManager.delete("");
  assistantByManager.set(defaultManager(), kept);
});

/** The user looked at this session on this page (its chat is open and the page is in front): a finished turn stops
 *  being Unread here at once, and on the hub so every client agrees (docs/protocol/agent-states.md "Seen"). An agent
 *  already seen is told again anyway (cheap, and the hub may not have the page's last mark): only an unread one waits
 *  in the outbox. */
export function markSeenLocally(mid: string, sid: string, manual = false) {
  // Manual mark as read (#7356): looking is not reading, only markRead is
  if (!manual && manualRead()) return;
  const s = getSession(mid, sid);
  if (s?.unlisted || s?.deleted || (s && markSingleSeen(s, undefined, manual))) return;
  if (!manual) {
    if (!s) return;
    const m = state.seen[runtimeIdentity(s)];
    if (m?.recordedAt !== undefined && !markEnded(s, m, Date.now())) return;
  }
  send({ type: "seen", machine_id: mid, session_id: sid, ...(manual ? { manual: true } : {}), ...(s?.updated_at ? { observed_at: s.updated_at } : {}) });
}

/** `manual`: the user's own Mark as read, which counts while Manual mark as read is on (#7356). */
function markSingleSeen(s: Session, updatedDetail?: Session, manual = false): boolean {
  const now = Date.now();
  const localSeenAt = updatedDetail ? new Date(now).toISOString() : undefined;
  const mark = newMark(s, now, localSeenAt);
  if (!mark) return false;
  const id = runtimeIdentity(s);
  if (activityOf(s) === "unread" || justFinished(s, state.mutes)) {
    recordMarkedSeen(s, activityOf(s) === "idle" ? "just_finished" : "unread", viewed.has(id));
  }
  const seen = { ...state.seen, [id]: deliverSeen(s.machine_id, s.session_id, { ...mark, manual }) };
  if (updatedDetail) applyCompleteSessions([{ ...seenCopy(updatedDetail), seen_at: localSeenAt }], [], { seen });
  else set({ seen });
  scheduleSeenCheck();
  return true;
}

/** The user's Mark as read on one conversation or Agent: what opening it does with the switch off, and the only way
 *  to clear Unread with it on. Pressing it again is harmless. */
export function markRead(mid: string, sid: string) {
  markSeenLocally(mid, sid, true);
}

onQuietSettingsSaved(() => { void refresh(); if (supportsPagedAgents(state.features)) runtimeAgents.invalidate(); });

// The switch turned on: what this page marked by looking, and the hub may not have recorded yet, no longer holds its
// rows seen (the hub ignores such a mark now). Turned off: the chats on screen are seen, as opening them would.
onManualReadChange((on) => {
  flushDerived();
  if (!on) {
    settlePendingDrag();
    if (pointerDown || dragging || focusViewed) scheduleFocusSeen();
    else seeViewed(true);
    return;
  }
  // A look the hub already recorded stays (its read is real); one it has not recorded will not be, now.
  const looked = new Set(Object.keys(state.seen).filter((id) => !state.seen[id].manual && state.seen[id].recordedAt === undefined));
  if (!looked.size) return;
  const now = Date.now();
  const seen = { ...state.seen };
  for (const id of looked) delete seen[id];
  // the rows only those marks held seen are shown as the hub has them again (seenCopy undone), unless the hub's own row
  // says the mark is over (recorded, a new turn, working or needs you): then the row is the hub's already
  const unhold = (rows: Session[]) => {
    let out = rows;
    rows.forEach((s, i) => {
      const m = state.seen[runtimeIdentity(s)];
      if (!m || !looked.has(runtimeIdentity(s)) || markOver(s, m, now)) return;
      if (out === rows) out = [...rows];
      out[i] = s.view ? { ...s, locallySeen: false } : { ...s, state: "unread" };
    });
    return out;
  };
  const sessions = Object.fromEntries(Object.entries(state.sessions).map(([mid, rows]) => [mid, unhold(rows)]));
  const assistant = state.assistant && { ...state.assistant, conversations: unhold(state.assistant.conversations) };
  set({ seen, sessions, sessionSummaries: unhold(state.sessionSummaries), ...(assistant ? { assistant } : {}) });
  // and the hub's lists are read again for what the held copies cannot tell (a Just finished mark, a paged count)
  if (isOpen()) refresh();
});

// ── chats on screen ─────────────────────────────────────
// The agent conversations shown on this page, by runtimeIdentity, with how many views show each (the page and a side
// panel can show the same one). While the page is visible and focused, one of them that turns Unread (its turn ended
// while the user watched) is marked seen in the same update that brought it: the list never shows it green (iOS
// AppModel.notifyTransitions, ChatView's onChange(state)). In a hidden tab or unfocused window nothing is marked; coming
// back to focus marks what is still on screen.
const viewed = new Map<string, number>();

/** The tab is visible (used for list refreshes and push reconciliation; unfocused visible windows keep syncing). */
function pageInFront(): boolean {
  return typeof document === "undefined" || document.visibilityState === "visible";
}

/** The page is visible and its window has focus (used for automatic read receipts so unfocused desktop windows do not
 *  silently clear unread marks). Falls back to visible when `hasFocus` is unavailable. */
function pageFocused(): boolean {
  return pageInFront() && (typeof document === "undefined" || typeof document.hasFocus !== "function" || document.hasFocus());
}

// Clicking or dragging from a sidebar row in an unfocused desktop window fires window `focus` before `pointerup` /
// `drop` and `click` switch or replace sessions. Defer focus-triggered seen until the pointer/drag settles and a short
// grace window passes so navigation or drop can release the outgoing session before it is marked read.
const FOCUS_SEEN_DELAY_MS = 180;
let focusSeenTimer: ReturnType<typeof setTimeout> | undefined;
let focusViewed: Set<string> | undefined;
let pointerDown = false;
let dragging = false;
let pendingDrag: Event | undefined;

function settlePendingDrag() {
  const ev = pendingDrag;
  if (!ev) return;
  pendingDrag = undefined;
  if (!ev.defaultPrevented) {
    dragging = true;
    pointerDown = false;
    clearTimeout(focusSeenTimer);
    focusSeenTimer = undefined;
  } else if (!pointerDown && !dragging && focusViewed && pageFocused()) {
    armFocusSeen();
  }
}

function clearPointerState() {
  pointerDown = dragging = false;
  pendingDrag = undefined;
}

function cancelFocusSeen() {
  clearTimeout(focusSeenTimer);
  focusSeenTimer = undefined;
  focusViewed = undefined;
}

function armFocusSeen() {
  clearTimeout(focusSeenTimer);
  focusSeenTimer = setTimeout(() => {
    focusSeenTimer = undefined;
    // Drain queued WS derived passes while `focusViewed` still fences `seeViewed(false)` so the timer and a pending
    // `sessions_delta` cannot both send `seen` for the same turn.
    flushDerived();
    const ids = focusViewed;
    focusViewed = undefined;
    if (!ids || !pageFocused()) return;
    for (const id of ids) {
      if (!viewed.has(id)) continue;
      const [mid, sid] = JSON.parse(id) as [string, string];
      markSeenLocally(mid, sid);
    }
  }, FOCUS_SEEN_DELAY_MS);
}

function scheduleFocusSeen() {
  settlePendingDrag();
  if (!viewed.size || !pageFocused()) return;
  if (focusViewed) {
    for (const id of viewed.keys()) focusViewed.add(id);
  } else {
    focusViewed = new Set(viewed.keys());
  }
  if (pointerDown || dragging) {
    clearTimeout(focusSeenTimer);
    focusSeenTimer = undefined;
    return;
  }
  armFocusSeen();
}

/** Marks every viewed chat that is Unread (or Just finished) now. `always`: an opened chat, or the page coming back to focus, tells
 *  the hub even when this page has it seen already (another device's view, an older seen the hub lost), except a mark
 *  the hub already recorded that is only settling (docs/protocol/agent-states.md "Seen"). */
function seeViewed(always: boolean) {
  if (!viewed.size || !pageFocused()) return;
  if (always) {
    // Discard queued WS `seeViewed(false)` before walking `viewed` directly so a pending `sessions_delta` cannot
    // double-send `seen` when `getSession()` calls `flushDerived()`.
    pendingSeeViewed = false;
  }
  for (const id of viewed.keys()) {
    if (focusViewed?.has(id)) continue;
    const [mid, sid] = JSON.parse(id) as [string, string];
    const s = getSession(mid, sid);
    if (always || (s && unseen(s) && !state.seen[id])) markSeenLocally(mid, sid);
  }
}

/** A chat is on screen: it is seen now (if the page is visible and focused) and whenever a turn ends while it stays.
 *  Returns the release. Subagent transcripts are not their own agents: their views do not call this. */
export function viewSession(mid: string, sid: string): () => void {
  flushDerived();
  const id = runtimeIdentity({ machine_id: mid, session_id: sid } as Session);
  viewed.set(id, (viewed.get(id) ?? 0) + 1);
  if (pageFocused()) {
    settlePendingDrag();
    if (pointerDown || dragging || focusViewed?.has(id)) {
      scheduleFocusSeen();
    } else {
      markSeenLocally(mid, sid);
    }
  }
  return () => {
    flushDerived();
    const n = (viewed.get(id) ?? 1) - 1;
    if (n > 0) viewed.set(id, n);
    else {
      viewed.delete(id);
      if (focusViewed?.delete(id) && !focusViewed.size) cancelFocusSeen();
      releaseOpenSeen(`${mid}/${sid}`);
    }
  };
}

if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState !== "visible") {
      clearPointerState();
      cancelFocusSeen();
      return;
    }
    if (!pageFocused()) {
      cancelFocusSeen();
      return;
    }
    settlePendingDrag();
    if (pointerDown || dragging || focusViewed) {
      scheduleFocusSeen();
      return;
    }
    seeViewed(true);
  });
}
if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
  const settleGesture = () => {
    if (!pointerDown && !dragging && !pendingDrag && focusViewed && pageFocused()) armFocusSeen();
  };
  const onPointerCancel = () => {
    settlePendingDrag();
    if (!pointerDown) return;
    pointerDown = false;
    settleGesture();
  };
  const onPointerUp = () => {
    settlePendingDrag();
    if (!pointerDown && !dragging) return;
    pointerDown = dragging = false;
    settleGesture();
  };
  const onDragEnd = () => {
    pendingDrag = undefined;
    if (!dragging) return;
    dragging = false;
    settleGesture();
  };
  window.addEventListener("focus", scheduleFocusSeen);
  window.addEventListener("blur", () => {
    clearPointerState();
    cancelFocusSeen();
  });
  window.addEventListener("pointerdown", (e) => {
    if (e.button !== 0) return;
    pointerDown = true;
    clearTimeout(focusSeenTimer);
    focusSeenTimer = undefined;
  }, true);
  window.addEventListener("pointerup", onPointerUp, true);
  window.addEventListener("pointercancel", onPointerCancel, true);
  window.addEventListener("contextmenu", onPointerUp, true);
  window.addEventListener("dragstart", (e) => {
    // Capture runs before component handlers that may call `preventDefault()` (e.g. hold-arrange) or `stopPropagation()`
    // (e.g. SidebarDirections). Resolve after the dispatch finishes so cancelled drags never stick `dragging = true`.
    pendingDrag = e;
    clearTimeout(focusSeenTimer);
    focusSeenTimer = undefined;
    queueMicrotask(() => { if (pendingDrag === e) settlePendingDrag(); });
  }, true);
  window.addEventListener("drop", onDragEnd, true);
  window.addEventListener("dragend", onDragEnd, true);
}

/** Over the socket while it is open, else over HTTP, which answers. Returns the mark as it was sent. */
function deliverSeen(mid: string, sid: string, mark: SeenMark, overHTTP = false): SeenMark {
  const at = Date.now();
  const payload = { ...(mark.manual ? { manual: true } : {}), ...(mark.observedAt ? { observed_at: mark.observedAt } : {}) };
  if (!overHTTP && isOpen()) {
    send({ type: "seen", machine_id: mid, session_id: sid, ...payload });
    return { ...mark, sentAt: at, route: "socket", answered: false };
  }
  const id = runtimeIdentity({ machine_id: mid, session_id: sid } as Session);
  void api<{ ok?: boolean; recorded?: boolean }>(`${sessionPath(mid, sid)}/seen`, { method: "POST", ...(Object.keys(payload).length ? { json: payload } : {}) }).then(
    (res) => {
      const m = state.seen[id];
      if (!m || m.sentAt !== at) return;
      if (res?.recorded === false) {
        const seen = { ...state.seen };
        delete seen[id];
        set({ seen });
        void refresh();
        return;
      }
      set({ seen: { ...state.seen, [id]: { ...m, answered: true } } });
    },
    () => {}, // waits for the socket to come back (hello)
  );
  return { ...mark, sentAt: at, route: "http", answered: false };
}

// A socket's seen not taken (no list showing it recorded) within SEEN_CONFIRM_MS goes again over HTTP (#1588).
let seenTimer: ReturnType<typeof setTimeout> | undefined;
function scheduleSeenCheck() {
  if (seenTimer !== undefined) return;
  const at = nextDue(state.seen, Date.now());
  if (at === undefined) return;
  seenTimer = setTimeout(() => {
    seenTimer = undefined;
    const due = dueMarks(state.seen, Date.now());
    if (due.length) {
      const seen = { ...state.seen };
      for (const id of due) {
        const [mid, sid] = JSON.parse(id) as [string, string];
        seen[id] = deliverSeen(mid, sid, seen[id], true);
      }
      set({ seen });
    }
    scheduleSeenCheck();
  }, Math.max(at - Date.now(), 100));
}

/** A new connection's hello: what it has not answered goes again (a socket's seen may have gone with the old one). */
function resendSeen() {
  const ids = unansweredMarks(state.seen, Date.now());
  if (!ids.length) return;
  const seen = { ...state.seen };
  for (const id of ids) {
    const [mid, sid] = JSON.parse(id) as [string, string];
    seen[id] = deliverSeen(mid, sid, seen[id]);
  }
  set({ seen });
  scheduleSeenCheck();
}

export function reset() {
  pendingLink = pendingSeeViewed = pendingNotedSummaries = false;
  pendingNotedMachines.clear();
  resetLinkIndex();
  linkRuns = linkSliceScans = notedRuns = seeViewedRuns = 0;
  invalidateInFlightGets();
  clearMissingReadTimer();
  todosRecovery.reset();
  readBackoff.reset();
  resetAgentsDisplay();
  resetClientCompatRefusal();
  resetSeenVisit();
  disconnect();
  clearConversationDeletions();
  resetMessageFeedback();
  cursor = NO_CURSOR; // another login: another stream
  hubAway = false; // and its own first connection
  ixChanges.clear();
  reconcileMeta.length = 1;
  reconcileMeta[0] = 0;
  resolvedSeen.clear();
  endedHere.clear();
  // a /todos or /assistant answer still on its way belongs to the old login
  todosAsked.forget();
  keptTodos = lastClosedWindows = null; // and its list's validators
  clearKeptDomainReads();
  resetDomainDetailCache(); // and the waiting-row detail cache of the old login
  clearTodoEnsureTimers();
  todoReadsChanged("reset");
  pendingTodoSeen.clear();
  beforeTodoSeen = undefined;
  pushedEpoch++;
  pushedHidden = false;
  resetPushedTodos();
  assistantAsked.forget();
  assistantRoleRev++;
  clearAssistantReads();
  shownProfileOwner = undefined;
  assistantByManager.clear();
  labsSeenByManager.clear();
  bgSeenReset?.();
  restoredAssistant = null;
  defaultAssistantRetry = "";
  // and so do the pins and mutes of a refresh() or a failed save still on its way
  mutesSaves.rev++;
  pinsSaves.rev++;
  // a refresh() still on its way belongs to the old login too
  refreshes.applied = ++refreshes.asked;
  sessionsPushed.clear();
  askedForUnlisted.clear(); // the conversations asked about were the old login's
  resetAgents();
  rowHints.clear();
  mountedAgentRows.clear();
  resetTaskLookupState();
  listedFull.clear();
  runtimeSessions.reset();
  runtimeAgents.reset();
  clearMemoryPages();
  clearTimeout(seenTimer);
  seenTimer = undefined;
  clearPointerState();
  cancelFocusSeen();
  clearTimeout(handoffTimer);
  handoffTimer = undefined;
  Object.values(state.launches).forEach((launch) => releaseAttachments(launch.attachments));
  forgetNodeVersions();
  writeCountsViews({});
  set({
    machines: [],
    sessions: {},
  sessionSummaries: [],
  agentSummaries: [],
  sessionCounts: null,
    countsViews: {},
    taskRows: {},
    seen: {},
    interactions: [],
    answered: {},
    delegated: {},
    reanswered: {},
    assistant: null,
    assistantError: null,
    startupMain: undefined,
    labsSeen: undefined,
    launches: {},
    outbox: {},
    mutes: { spaces: [], sessions: [], allowed: [] },
    pins: NO_PINS,
    ...emptyTodoRead(),
    loaded: false,
    rev: state.rev + 1,
    hubProtocol: 0,
    minClientProtocol: 0,
    minAppBuild: 0,
    compatIssue: null,
    features: [],
    pushGrading: false,
    readOnlySession: isTemporaryViewSession(),
    readOnlyExpiresAt: "",
    sandboxOrigin: "",
    cardRowVersion: 0,
    conn: "connecting",
    link: { ...NO_LINK, networkUp: networkUp() },
  });
  // last: the list resets above tell subscribers while the old cards are still there, and a lookup started then
  // belongs to the old login
  forgetCardRows(false);
}

configureMessageFeedback({ getSession, send, onHubEvent, subscribe,
  watchCursor: (mid, sid) => {
    if (appSocketReady()) for (const listener of sessionListeners.get(key(mid, sid)) ?? []) {
      const cursor = listener.watchCursor?.();
      if (cursor !== undefined) return cursor;
    }
  },
  receiptsAllowed: () => appSocketReady() && receiptOwner === credentialOwner() });
