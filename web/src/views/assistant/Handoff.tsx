// What a hand-off is, and how the conversation's feed lines group into hand-off runs and background folds: what the first
// screen needs of them. Their cards are in HandoffGroup.tsx.
import { createContext, lazy, type ReactNode, Suspense, useEffect, useRef, useState } from "react";
import { field, isConfirmedInboxAutoForward, isInboxAutoForwardFeed, lockedByBody, sentByPersona, startFailure, type DisplayLine, type FeedItem, type TaskPlan } from "../../lib/feed";
import { isSettledDispatchedFeed } from "../../lib/dispatched-feed";
import { isLegacyCodexRouteFeed } from "../../lib/compatibility";
export { isSettledDispatchedFeed, isSettledDispatchedTodo, planTaskRun, planTaskTodo } from "../../lib/dispatched-feed";
import type { Todo, TodoStatus } from "../../lib/todos";
import type { BackgroundFoldCategory } from "../../lib/main-chat-fold";
import { completedInternalCardReview } from "../../lib/internal-card-review";
import { inboxForwardFallback } from "../../lib/message-source";
import type { ChatLine } from "../../lib/turns";
import { cx } from "../../ui/atoms";
import { rowLoading } from "../../ui/row-loading";
import { isRoutineSupervisionRound } from "../chat/background-round-summary";
import type { HandoffHoverData } from "./HandoffHoverCard";

// The action and its strings load only for a task that has a report.
const LazyTaskResultStatus = lazy(() => import("./TaskResultStatus").then((m) => ({ default: m.TaskResultStatus })));
const LazyHandoffHoverCard = lazy(() => import("./HandoffHoverCard"));
// The hand-off cards, their list and its summary copy load with the first task in the transcript.
const LazyHandoffFeedRunImpl = lazy(() => import("./HandoffGroup").then((m) => ({ default: m.HandoffFeedRun })));
const LazyInboxForwardGroup = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardGroup })));
const LazyInboxForwardLine = lazy(() => import("./InboxForwardGroup").then((m) => ({ default: m.InboxForwardLine })));

export const HANDOFF_HOVER_DWELL_MS = 300;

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
  /** Planned placement before an Agent is linked (Tasks.tsx place()). */
  plannedMachine?: string;
  plannedCwd?: string;
  /** Original computer and reason when the hub rerouted the task off its requested computer. */
  rerouteFrom?: string;
  rerouteTo?: string;
  rerouteReason?: string;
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
  /** An old hub's terminal-fallback notice, kept as one secondary line on the task it belongs to. */
  routeNote?: string;
  /** The task's index in its source plan, used to bind an old adjacent notice to that exact plan task. */
  planTaskIndex?: number;
  /** The source plan/task feed item, used only to order legacy notices within a hand-off run. */
  sourceItem?: string;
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
  /** A later plan carried the to-do on (#11854): the card is only about its own Agent, not the to-do's state. */
  superseded?: boolean;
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

/** A hand-off's card as drawn: the button that opens its Agent or task, the card shown on hover and the report under it.
 *  HandoffCard (HandoffGroup.tsx) works out what it says, off the first screen; the controls stay here, in the file the UI
 *  governance knows them by. */
export function HandoffFrame({ row, interactive, open, look, data, body, hoverData, result, todoItem }: {
  row?: boolean; interactive: boolean; open: () => void; look: string; data: Record<`data-${string}`, string | boolean | undefined>;
  body: ReactNode; hoverData: HandoffHoverData; result?: Todo["result_report"]; todoItem?: Todo;
}) {
  const [hoverOpen, setHoverOpen] = useState(false);
  const hoverTimer = useRef<number | undefined>(undefined);
  const hoverAnchor = useRef<HTMLButtonElement>(null);
  useEffect(() => () => { if (hoverTimer.current !== undefined) window.clearTimeout(hoverTimer.current); }, []);
  if (!interactive) return <div {...data} className={look}>{body}</div>;
  const card = (
    <>
      {/* opens the linked Agent session or task from its chat hand-off card */}
      <button
        ref={hoverAnchor}
        type="button"
        {...data}
        onClick={open}
        onPointerEnter={(e) => {
          if (e.pointerType === "touch" || e.buttons) return;
          if (!window.matchMedia?.("(hover: hover) and (pointer: fine)")?.matches) return;
          if (hoverTimer.current !== undefined) window.clearTimeout(hoverTimer.current);
          hoverTimer.current = window.setTimeout(() => {
            hoverTimer.current = undefined;
            if (hoverAnchor.current?.isConnected) setHoverOpen(true);
          }, HANDOFF_HOVER_DWELL_MS);
        }}
        onPointerLeave={() => {
          if (hoverTimer.current !== undefined) { window.clearTimeout(hoverTimer.current); hoverTimer.current = undefined; }
          setHoverOpen(false);
        }}
        className={cx(look, result && "shadow-none", row ? "group focus-visible:outline-none focus-visible:bg-hover" : "group focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ink focus-visible:ring-offset-2 focus-visible:ring-offset-canvas")}
      >
        {body}
      </button>
      {hoverOpen && interactive && hoverAnchor.current && (
        <Suspense fallback={null}>
          <LazyHandoffHoverCard anchor={hoverAnchor.current} data={hoverData} onClose={() => setHoverOpen(false)} />
        </Suspense>
      )}
    </>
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

export type BackgroundFoldLine = Extract<ChatLine, { kind: "supervision" }> & { foldCategory: BackgroundFoldCategory };

/** Any folded or routine supervision round aggregated into a background fold group. */
export type SupervisionGroupLine = Extract<ChatLine, { kind: "supervision" }>;

/** One server-folded background activity placeholder (`KindFold(scope="background")`). */
export type ServerBackgroundFoldLine = Extract<ChatLine, { kind: "background_fold" }>;

/** One completed routed internal card-review exchange, aggregated with its consecutive peers. */
export type InternalReviewLine = Extract<ChatLine, { kind: "segment" }>;

/** A member of an inline fold group: client background round, routine supervision round, server background fold, or completed card review. */
export type FoldGroupLine = BackgroundFoldLine | SupervisionGroupLine | InternalReviewLine | ServerBackgroundFoldLine;

/** An automatic context-rollover divider (`AutoFreshSegmentNotice`). */
export type AutoSectionDisplayLine = Extract<DisplayLine, { kind: "auto_section" }>;

/** One chronological member inside a unified heterogeneous background fold group. */
export type BackgroundFoldEntry =
  | { kind: "chat"; id: string; line: BackgroundFoldLine | SupervisionGroupLine | InternalReviewLine }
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
  /** Allow automatic context-rollover dividers (`sectionKind === "auto"`) to coalesce into background fold groups
   *  when `coalesceBackground` is active. Omitted defaults to true for legacy callers. */
  autoRollover?: boolean;
  /** Adopted timeline classes set to position="inside". When supplied, settled task/plan cards and unverdicted
   *  automated routed notices coalesce only if their class is inside (and never when locked_outside). */
  foldClasses?: ReadonlySet<string>;
  /** Feed cards the layout puts in the background group and the hub says may move (`TimelineReadPolicy.inside`).
   *  When the unified timeline is adopted, this set decides `lockedByBody` cards and automated routed receipts that
   *  carry a verdict. Cards without a verdict keep the source rules; task/plan cards always keep their live-state
   *  rule (`isSettledDispatchedDisplay`) and never use this set. */
  insideFeedIds?: ReadonlySet<string>;
  /** Ids of feed cards carrying a server timeline verdict (their `timeline` metadata is present); undefined when the
   *  unified timeline is not adopted or its policy is not ready. */
  timelineVerdictIds?: ReadonlySet<string>;
  /** Live plans map for checking whether a `plan` feed item is already settled (no open Start card / deferred task). */
  plans?: Readonly<Record<string, TaskPlan>>;
  /** Live to-do rows used to verify a dispatched task/plan's real-time terminal settlement. Without them a dispatched
   *  strip cannot be proven settled and stays fail-visible (#36137). */
  todos?: readonly Todo[];
  /** Ids anchoring a failed bubble before them (`outbox.placeFailed` / `outbox.placeUndelivered` `before` keys). A
   *  fold run must not extend across such an anchor, or the bubble is rendered before an earlier member and time order
   *  breaks. Applied to every fold kind, not just reviews. */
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

const isStandaloneRoutineSupervision = (d: DisplayLine, opts: GroupAssistantOptions): d is Extract<DisplayLine, { kind: "chat" }> & { line: SupervisionGroupLine } =>
  opts.coalesceBackground === true
  && (!opts.foldClasses || opts.foldClasses.has("supervision"))
  && d.kind === "chat"
  && d.line.kind === "supervision"
  && d.line.foldCategory === undefined
  && isRoutineSupervisionRound(d.line);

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
const isAdjacentRouteNotice = (item: FeedItem) => item.kind === "notice" && Boolean(item.ref) && isLegacyCodexRouteFeed(item);
const isCodexRouteNoticeDisplay = (d: DisplayLine) => d.kind === "feed" && isAdjacentRouteNotice(d.item);

export const isMainHandover = (item: FeedItem) => item.kind === "task" && item.body?.reason === "handover";

/** Whether a feed item is an inbox auto-forward audit notice (`recordTodoForwardAudit`, `todo_forward_status`). */
export function isInboxAutoForward(item: FeedItem): boolean {
  return isInboxAutoForwardFeed(item);
}

/** Whether a feed item is an automated background routing/auto-forward receipt eligible to coalesce into an inline
 *  background fold group. Strictly excludes user-authored routed messages, owner answer relays (`relay === "answer"`),
 *  failed/fallback/unconfirmed Inbox delivery audits, and non-routed cards (plans, tasks, decisions, notices, errors). */
export function isAutomatedBackgroundFeed(item: FeedItem): boolean {
  if (!sentByPersona(item) || item.body?.relay === "answer") return false;
  if (isInboxAutoForwardFeed(item) && !isConfirmedInboxAutoForward(item)) return false;
  return true;
}

/** Whether a feed card may join a background group under the adopted unified timeline. Only body-locked cards and
 *  automated routed receipts take the verdict path: their lock follows the server verdict. Task and plan cards keep
 *  their live-state rule (see `isSettledDispatchedDisplay`). A verdict-bearing card joins only when the verdict puts
 *  it inside; cards without a verdict keep the source-based rules. */
function isVerdictedFeedDisplay(
  d: DisplayLine,
  opts: GroupAssistantOptions,
): d is Extract<DisplayLine, { kind: "feed" }> {
  if (d.kind !== "feed" || opts.timelineVerdictIds === undefined) return false;
  if (d.item.timeline?.eligibility === "locked_outside") return false;
  if (isCodexRouteNoticeDisplay(d)) return false;
  const verdict = opts.timelineVerdictIds.has(d.item.id);
  if (!verdict) return false;
  const verdictEligible = lockedByBody(d.item) || d.item.kind === "routed";
  if (!verdictEligible) return false;
  return opts.insideFeedIds?.has(d.item.id) === true;
}

/** A card still missing its verdict keeps the source-based rules; a verdict-bearing eligible card follows only the hub. */
function isSourceCoalescedFeedDisplay(
  d: DisplayLine,
  opts: GroupAssistantOptions,
): d is Extract<DisplayLine, { kind: "feed" }> {
  if (d.kind !== "feed") return false;
  const { item } = d;
  if (item.timeline?.eligibility === "locked_outside") return false;
  if (isCodexRouteNoticeDisplay(d)) return false;
  if (opts.timelineVerdictIds?.has(item.id) === true
    && (lockedByBody(item) || item.kind === "routed")) return false;
  const insideBody = lockedByBody(item) && opts.insideFeedIds?.has(item.id) === true;
  if (opts.foldClasses !== undefined) {
    if (insideBody) return true;
    if (!isAutomatedBackgroundFeed(item)) return false;
    const classId = isInboxAutoForward(item) ? "inbox_auto_forward" : "settled_dispatch";
    return opts.foldClasses.has(classId);
  }
  return isAutomatedBackgroundFeed(item) || insideBody;
}

const isSettledDispatchedDisplay = (
  d: DisplayLine,
  opts: GroupAssistantOptions,
): d is Extract<DisplayLine, { kind: "feed" }> => {
  if (d.kind !== "feed" || !isSettledDispatchedFeed(d.item, opts.plans, opts.todos)) return false;
  if (d.item.timeline?.eligibility === "locked_outside") return false;
  if (opts.foldClasses !== undefined) {
    if (opts.timelineVerdictIds?.has(d.item.id) === true) return opts.insideFeedIds?.has(d.item.id) === true;
    return opts.foldClasses.has("settled_dispatch");
  }
  return true;
};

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
    || (opts.coalesceBackground === true && (
      isStandaloneRoutineSupervision(d, opts)
      || isSourceCoalescedFeedDisplay(d, opts)
      || isVerdictedFeedDisplay(d, opts)
      || (opts.autoRollover !== false && isAutoRolloverDisplay(d))
    ));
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
      let routineCount = 0;
      let serverFoldCount = 0;
      let reviewCount = 0;
      let feedCount = 0;
      let sectionCount = 0;
      let insideCount = 0;
      let allInboxForward = true;
      const addEntry = (d: DisplayLine) => {
        if (isBackgroundFoldRound(d)) {
          entries.push({ kind: "chat", id: d.id, line: d.line });
          groupLines.push(d.line);
          bgCount++;
          allInboxForward = false;
        } else if (isStandaloneRoutineSupervision(d, opts)) {
          entries.push({ kind: "chat", id: d.id, line: d.line });
          groupLines.push(d.line);
          routineCount++;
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
        } else if (isSourceCoalescedFeedDisplay(d, opts) || isVerdictedFeedDisplay(d, opts)) {
          entries.push(d);
          feedCount++;
          if (!isAutomatedBackgroundFeed(d.item)) insideCount++;
          if (!isInboxAutoForward(d.item)) allInboxForward = false;
        } else if (opts.coalesceBackground === true && isSettledDispatchedDisplay(d, opts)) {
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
            || (opts.coalesceBackground === true && isSettledDispatchedDisplay(next, opts))
          ),
        );
        if (!next || !continues) break;
        if (next.kind === "chat" && opts.failedAnchorIds?.has(next.line.id)) break;
        addEntry(next);
        if (lastDay) bridgedDay = lastDay;
        j = k + 1;
      }
      const pureSameDayInboxForward = allInboxForward && !bridgedDay && bgCount === 0 && routineCount === 0 && serverFoldCount === 0 && reviewCount === 0 && sectionCount === 0;
      const singletonReview = !(bgCount > 0 || routineCount >= 2 || insideCount > 0 || serverFoldCount > 0 || reviewCount >= 2
        || (reviewCount > 0 && (feedCount > 0 || sectionCount > 0 || routineCount > 0))
        || (feedCount >= 2 && !pureSameDayInboxForward));
      if (!singletonReview) {
        const needsEntries = feedCount > 0 || sectionCount > 0 || serverFoldCount > 0 || (reviewCount > 0 && (bgCount > 0 || routineCount > 0));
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
    if (cur.kind === "feed" && (isHandoffFeedKind(cur.item) || isAdjacentRouteNotice(cur.item))) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && (isHandoffFeedKind(next.item) || isAdjacentRouteNotice(next.item))) j++;
        else break;
      }
      const run = lines.slice(i, j) as Extract<DisplayLine, { kind: "feed" }>[];
      if (run.some((d) => isHandoffFeedKind(d.item)) && (j - i >= 2 || isMainHandover(cur.item))) {
        out.push({
          kind: "handoff_run",
          id: cur.id,
          items: run.map((d) => d.item),
        });
        i = j;
        continue;
      }
    }
    if (cur.kind === "feed" && isInboxAutoForward(cur.item) && isConfirmedInboxAutoForward(cur.item)) {
      let j = i + 1;
      while (j < lines.length) {
        const next = lines[j]!;
        if (next.kind === "feed" && isInboxAutoForward(next.item) && isConfirmedInboxAutoForward(next.item)) j++;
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
    <Suspense fallback={rowLoading}>
      <LazyHandoffFeedRunImpl items={items} renderOther={renderOther} />
    </Suspense>
  );
}

export function InboxForwardFeedRun({ items }: { items: readonly FeedItem[] }) {
  return (
    <Suspense fallback={rowLoading}>
      <LazyInboxForwardGroup items={items} groupKey={items[0]?.id} />
    </Suspense>
  );
}

export function InboxForwardFeedLine({ item, title, onOpenTask }: { item: FeedItem; title: string; onOpenTask?: () => void }) {
  return (
    <Suspense fallback={rowLoading}>
      <LazyInboxForwardLine item={item} title={title} onOpenTask={onOpenTask} />
    </Suspense>
  );
}
