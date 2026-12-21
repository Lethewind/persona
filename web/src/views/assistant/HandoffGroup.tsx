import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
// Collapsible summary card and consecutive-run batching for multi-task hand-offs (#17766).
// Loaded with task feed entries, keeping the grouping and its copy off the cold first screen.
import { Fragment, memo, useContext, useEffect, useId, useMemo, useState } from "react";
import { feedItemManager, field, hasDeferredPlanTasks, itemPlan, useFeed, type FeedItem, type PlanTask, type TaskPlan } from "../../lib/feed";
import { interruption, isCancelled, isSupersededFailedStart, todoStatus, type Todo, type TodoAgent } from "../../lib/todos";
import { supersededFailedStarts, supersededFailedStartTargets, workTitleKey, type SupersededTarget } from "../../lib/todo-triage";
import { stateOf } from "../../lib/format";
import { stateCount } from "../../lib/state-labels";
import { conversationManager, defaultManager, routedConversationManager } from "../../lib/manager-choice";
import { taskPlacementWait } from "../../lib/start-retry";
import { taskSessionLookup, useStore, type State } from "../../lib/store";
import { missingTodoState, type MissingTodoSync } from "../../lib/handoff-todo-sync";
import { useStoreRows } from "../../lib/store-rows";
import { lookUpTodo } from "../../lib/todo-lookup";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import {
  HANDOFF_COLLAPSE_MIN,
  HandoffCard,
  HandoffGroupStateContext,
  isMainHandover,
  planTaskTodo,
  sessionIn,
  whyNotStarted,
  type Handoff,
  type HandoffWake,
} from "./Handoff";

const SAME_HANDOFF_MS = 120_000;
export const TASK_LINE_SLACK_MS = 30_000;

/** A `task` feed item's wake; anything else (none, an older hub) is New. */
export function feedWake(wake: string | undefined): HandoffWake {
  return wake === "active" || wake === "resumed" ? wake : "created";
}

/** The Agents a card stands for (#11854). */
export function handoffAgents(agents: TodoAgent[], since?: string, fallback = true, slack = 0): TodoAgent[] {
  const started = agents.filter((a) => !a.start_error);
  const at = (a: TodoAgent) => Date.parse(a.linked_at);
  const anchor = since ? Date.parse(since) : NaN;
  if (Number.isFinite(anchor) && started.every((a) => Number.isFinite(at(a)))) {
    const after = started.filter((a) => at(a) >= anchor - slack);
    if (after.length > 0) {
      const first = Math.min(...after.map(at));
      return after.filter((a) => at(a) - first <= SAME_HANDOFF_MS);
    }
    if (!fallback) return [];
  }
  const time = (a: TodoAgent) => Date.parse(a.linked_at) || 0;
  const current = started.filter((a) => !a.released_at);
  if (current.length > 0) {
    const last = Math.max(...current.map(time));
    return current.filter((a) => last - time(a) <= SAME_HANDOFF_MS);
  }
  const released = (a: TodoAgent) => Date.parse(a.released_at ?? "") || time(a);
  const latest = started.reduce<TodoAgent | undefined>((best, a) => (!best || released(a) > released(best) ? a : best), undefined);
  return latest ? [latest] : [];
}

type HandoffPlan = Pick<Handoff, "key" | "title" | "preset" | "presetDisplayName" | "manager" | "agentKind" | "launcher" |
  "placementWait" | "quotaNote" | "waitingPrerequisites" | "waitingPrerequisiteLine" | "waitingPrerequisiteTitles" | "startingFromQueue"> & {
  error?: string;
  todoId?: string;
  todoWriteSeq?: number;
  /** Legacy-hub confirmation: an explicit refetch finished, and when this id was first seen. */
  legacyRefetchDone?: boolean;
  firstSeenAt?: number;
  /** The to-do's own read answered 404 (State.todoGone). */
  deleted?: boolean;
  superseded?: boolean;
  coveredBy?: { id?: string; title?: string };
};

/** A task's cards: one per primary Agent the hand-off went to (excluding worker-spawned subagents), or one for the
 *  task while it has none: starting, why it did not start, covered by another task, or gone. */
export function taskHandoffs(todo: Todo | undefined, planned: HandoffPlan | undefined, wake: HandoffWake, plans: Record<string, TaskPlan>, sync: MissingTodoSync, since?: string, slack = 0): Handoff[] {
  // a task made of a running Agent, or resumed: its Agent may be linked before the line; one a plan started never is
  const linked = (todo?.agents ?? []).filter((agent) => agent.source !== "spawned");
  const shown = handoffAgents(linked, since, wake === "active" || wake === "resumed" || Boolean(planned?.superseded), slack);
  const { preset, presetDisplayName, manager, agentKind, launcher } = planned ?? {};
  if (todo && shown.length > 0) {
    return shown.map((a) => ({
      key: `${a.machine_id}/${a.session_id}`, title: todo.title, wake, mid: a.machine_id, sid: a.session_id,
      agentTitle: a.title, todo: todo.id, quotaNote: planned?.quotaNote,
      preset, presetDisplayName, manager, agentKind: a.agent || agentKind, launcher,
    }));
  }
  const viewSuperseded = Boolean(todo && isSupersededFailedStart(todo));
  if (viewSuperseded || planned?.coveredBy) {
    const targetId = todo?.view?.line?.args?.todo_id?.trim() || planned?.coveredBy?.id?.trim() || undefined;
    const targetTitle = todo?.view?.line?.args?.todo_title?.trim() || planned?.coveredBy?.title?.trim() || undefined;
    return [{
      key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
      title: todo?.title ?? planned?.title ?? "",
      wake: wake === "started" ? "created" : wake,
      todo: todo?.id,
      covered: true,
      coveredTodoId: targetId,
      coveredTodoTitle: targetTitle,
    }];
  }
  const failure = ((todo ? whyNotStarted(todo, plans) : undefined) ?? planned?.error)?.trim();
  const firstSeenElapsed = planned?.firstSeenAt ? Date.now() - planned.firstSeenAt : 0;
  const cardAt = since ? Date.parse(since) : NaN;
  const legacyElapsed = Number.isFinite(cardAt) ? Math.max(firstSeenElapsed, Date.now() - cardAt) : firstSeenElapsed;
  const missing = !todo && planned?.todoId ? missingTodoState({
    todoId: planned.todoId,
    entryWriteSeq: planned.todoWriteSeq,
    placementWait: planned?.placementWait,
    sync: {
      ...sync,
      legacyRefetchDone: planned.legacyRefetchDone,
      legacyElapsedMs: legacyElapsed,
    },
  }) : undefined;
  // a caught-up list without the row does not prove it gone: the list keeps only the newest closed to-dos. The row's
  // own read does (lib/todo-lookup.ts): it brings a closed row in, or answers 404 for a deleted one.
  const deleted = !todo && Boolean(planned?.deleted);
  const checking = !todo && !deleted && !failure && missing === "gone";
  const ended = !failure && (todo ? Boolean(todo.done_at) : deleted);
  const waitingPrerequisites = !ended && !failure && Boolean(planned?.waitingPrerequisites);
  return [{
    key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
    title: todo?.title ?? planned?.title ?? "",
    wake: wake === "started" ? "created" : wake,
    todo: todo?.id,
    preset, presetDisplayName, manager, agentKind, launcher,
    failure: failure || undefined,
    ended: ended || undefined,
    checking: checking || undefined,
    missingTodoId: !todo ? planned?.todoId : undefined,
    todoWriteSeq: planned?.todoWriteSeq,
    placementWait: !ended && !failure ? planned?.placementWait : undefined,
    quotaNote: failure ? undefined : planned?.quotaNote,
    waitingPrerequisites: waitingPrerequisites || undefined,
    waitingPrerequisiteLine: waitingPrerequisites ? planned?.waitingPrerequisiteLine : undefined,
    waitingPrerequisiteTitles: waitingPrerequisites ? planned?.waitingPrerequisiteTitles : undefined,
    startingFromQueue: !ended && !failure && !waitingPrerequisites && planned?.startingFromQueue ? true : undefined,
  }];
}

const HANDOFF_PREREQ_INLINE_LIMIT = 3;
const PREREQ_QUEUE_KEYS = new Set(["todo_blockers", "request_prerequisites"]);

function todoSync(state: State): MissingTodoSync {
  return {
    loaded: state.todosLoaded,
    syncedWriteSeq: state.todoWriteSeq,
    refreshPending: state.todoRefreshing,
  };
}

function legacyRefetch(state: State, id: string | undefined) {
  const firstSeenAt = id ? state.todoFirstSeen[id] : undefined;
  return {
    legacyRefetchDone: Boolean(id && state.todoRefetchDone[id]),
    firstSeenAt,
    deleted: Boolean(id && state.todoGone[id]),
  };
}

function legacyElapsed(firstSeenAt: number | undefined, cardAt: string | undefined): number {
  const first = firstSeenAt ? Date.now() - firstSeenAt : 0;
  const parsed = cardAt ? Date.parse(cardAt) : NaN;
  return Number.isFinite(parsed) ? Math.max(first, Date.now() - parsed) : first;
}

interface HandoffPrerequisiteState {
  hadPrerequisites: boolean;
  waiting: boolean;
  line?: string;
  tooltip?: string;
}

function cleanPrerequisiteTitle(raw: string | undefined, id?: string): string | undefined {
  const text = raw?.replace(/\s+/g, " ").trim();
  if (!text) return undefined;
  if (id && text === id) return undefined;
  return text;
}

function formatPrerequisiteTitles(titles: readonly string[]): { line?: string; tooltip?: string } {
  if (titles.length === 0) return {};
  const sep = t("assistant-tasks.list_separator");
  const tooltip = titles.join(sep);
  if (titles.length <= HANDOFF_PREREQ_INLINE_LIMIT) {
    return { line: t("assistant-tasks.multi_handoff_waiting_for", { titles: tooltip }), tooltip };
  }
  const shown = titles.slice(0, HANDOFF_PREREQ_INLINE_LIMIT - 1).join(sep);
  const more = titles.length - (HANDOFF_PREREQ_INLINE_LIMIT - 1);
  return { line: t("assistant-tasks.multi_handoff_waiting_for_more", { titles: shown, count: more }), tooltip };
}

function isTodoCompletedForPrerequisite(dep: Todo): boolean {
  return Boolean(dep.done_at) && !dep.cancelled_at && !dep.start_error;
}

function findPlanSiblingTitle(plan: TaskPlan | undefined, id: string): string | undefined {
  if (!plan) return undefined;
  for (const task of plan.tasks) {
    if (task.todo_id === id || task.reuse_todo === id) {
      return cleanPrerequisiteTitle(task.title, id);
    }
  }
  return undefined;
}

function resolveHandoffPrerequisites(
  todo: Todo | undefined,
  task: PlanTask | undefined,
  plan: TaskPlan | undefined,
  todos: readonly Todo[],
): HandoffPrerequisiteState {
  if (todo && (todo.done_at || todo.cancelled_at)) {
    return { hadPrerequisites: false, waiting: false };
  }
  const titles: string[] = [];
  const seenTitle = new Set<string>();
  const addTitle = (raw: string | undefined, id?: string) => {
    const title = cleanPrerequisiteTitle(raw, id);
    if (!title || seenTitle.has(title)) return;
    seenTitle.add(title);
    titles.push(title);
  };

  if (todo?.prerequisites && todo.prerequisites.length > 0) {
    let unmet = 0;
    for (const p of todo.prerequisites) {
      if (p.done) continue;
      unmet++;
      const dep = todos.find((x) => x.id === p.todo_id);
      addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  if (todo) {
    const activeTodoBlockers = (todo.active_blockers ?? []).filter(
      (b) => b.kind === "todo_done" && b.state === "active",
    );
    const rawIds = todo.prerequisite_blockers ?? todo.after;
    const hasLegacyPrereqs = activeTodoBlockers.length > 0
      || (rawIds !== undefined && rawIds.length > 0)
      || Boolean(task?.prerequisites?.length);
    if (hasLegacyPrereqs) {
      let unmet = 0;
      const counted = new Set<string>();
      for (const b of activeTodoBlockers) {
        counted.add(b.target_ref);
        unmet++;
        const dep = todos.find((x) => x.id === b.target_ref);
        addTitle(b.target_title ?? dep?.title ?? findPlanSiblingTitle(plan, b.target_ref), b.target_ref);
      }
      if (todo.prerequisite_blockers !== undefined) {
        for (const id of todo.prerequisite_blockers) {
          if (counted.has(id)) continue;
          counted.add(id);
          unmet++;
          const dep = todos.find((x) => x.id === id);
          addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
        }
      } else if (todo.after?.length) {
        for (const id of todo.after) {
          if (counted.has(id)) continue;
          const dep = todos.find((x) => x.id === id);
          if (dep && isTodoCompletedForPrerequisite(dep)) continue;
          counted.add(id);
          unmet++;
          addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
        }
      } else if (task?.prerequisites?.length) {
        for (const p of task.prerequisites) {
          if (p.done || counted.has(p.todo_id)) continue;
          const dep = todos.find((x) => x.id === p.todo_id);
          if (dep && isTodoCompletedForPrerequisite(dep)) continue;
          counted.add(p.todo_id);
          unmet++;
          addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
        }
      }
      const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
      return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
    }
  }

  if (task?.prerequisites && task.prerequisites.length > 0) {
    let unmet = 0;
    for (const p of task.prerequisites) {
      if (p.done) continue;
      const dep = todos.find((x) => x.id === p.todo_id);
      if (dep && isTodoCompletedForPrerequisite(dep)) continue;
      unmet++;
      addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  const queueIds = task?.queue && !task.queue.claimed && task.queue.key && PREREQ_QUEUE_KEYS.has(task.queue.key)
    ? (task.queue.blockers ?? []).filter((ref) => !/[\s/:\\?#]/.test(ref))
    : [];
  const fallbackIds = [...new Set([...(task?.after ?? []), ...queueIds])];
  if (fallbackIds.length > 0) {
    let unmet = 0;
    for (const id of fallbackIds) {
      const dep = todos.find((x) => x.id === id);
      if (dep && isTodoCompletedForPrerequisite(dep)) continue;
      unmet++;
      addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  return { hadPrerequisites: false, waiting: false };
}

/** Live summary bucket of a single hand-off card, mirroring HandoffCard's own precedence. */
export type HandoffBucket = "failed" | "interrupted" | "needs_you" | "starting" | "working" | "waiting_prerequisites" | "done" | "covered";

export function handoffLiveBucket(h: Handoff, s: State, superseded?: ReadonlySet<string>): HandoffBucket {
  if (h.mid && h.sid) {
    const session = sessionIn(s, h.mid, h.sid);
    const closed = Boolean(h.todo && s.todos.find((x) => x.id === h.todo)?.done_at);
    if (!closed && interruption(session)) return "interrupted";
    if (!session) return closed ? "done" : "starting";
    const phase = stateOf(session);
    if (phase === "needs_you") return "needs_you";
    if (phase === "error") return "failed";
    if (phase === "working") return "working";
    return "done";
  }
  if (h.covered) return "covered";
  const todoItem = h.todo ? s.todos.find((x) => x.id === h.todo) : undefined;
  if (todoItem && isSupersededFailedStart(todoItem)) return "covered";
  if (h.failure) {
    if (h.todo && (superseded ?? supersededFailedStarts(s.todos, Date.now())).has(h.todo)) return "covered";
    return "failed";
  }
  // a caught-up list holds every open to-do: one it lacks is closed or deleted, either way not running
  if (h.ended || h.checking) return "done";
  if (todoItem?.done_at) return "done";
  if (h.waitingPrerequisites || (todoItem && resolveHandoffPrerequisites(todoItem, undefined, undefined, s.todos).waiting)) {
    return "waiting_prerequisites";
  }
  return "starting";
}

export interface HandoffSummarySegment {
  bucket: HandoffBucket;
  count: number;
  label: string;
  tone: "danger" | "attention" | "muted";
}

const BUCKET_ORDER: readonly HandoffBucket[] = ["failed", "interrupted", "needs_you", "starting", "working", "waiting_prerequisites", "done", "covered"];

function summarySegment(bucket: HandoffBucket, count: number): HandoffSummarySegment {
  switch (bucket) {
    case "failed":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_failed", { count }), tone: "danger" };
    case "interrupted":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_interrupted", { count }), tone: "danger" };
    case "needs_you":
      return { bucket, count, label: stateCount("needs_you", count), tone: "attention" };
    case "starting":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_starting", { count }), tone: "muted" };
    case "working":
      return { bucket, count, label: stateCount("working", count), tone: "muted" };
    case "waiting_prerequisites":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_waiting_prerequisites", { count }), tone: "muted" };
    case "done":
      return { bucket, count, label: stateCount("done", count), tone: "muted" };
    case "covered":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_covered", { count }), tone: "muted" };
  }
}

/** Ordered non-zero live status breakdown segments for a collapsed hand-off group, urgent states first. */
export function handoffStatusSummary(buckets: readonly HandoffBucket[]): HandoffSummarySegment[] {
  const counts: Record<HandoffBucket, number> = { failed: 0, interrupted: 0, needs_you: 0, starting: 0, working: 0, waiting_prerequisites: 0, done: 0, covered: 0 };
  for (const b of buckets) counts[b]++;
  const out: HandoffSummarySegment[] = [];
  for (const bucket of BUCKET_ORDER) {
    if (counts[bucket] > 0) out.push(summarySegment(bucket, counts[bucket]));
  }
  return out;
}

/** The tasks a handover carried into this conversation (the main conversation's handover): one row that opens to them,
 *  folded at first, each with its task's own state. Not progress the conversation started, so not P6's group. */
function CarriedOverGroup({ handoffs, groupKey }: { handoffs: Handoff[]; groupKey: string }) {
  const groupState = useContext(HandoffGroupStateContext);
  const [expanded, setExpanded] = useState(() => groupState?.get(groupKey) ?? false);
  const listId = useId();
  const toggle = () => {
    setExpanded((prev) => {
      const next = !prev;
      groupState?.set(groupKey, next);
      return next;
    });
  };
  return (
    <div data-handoff-cards={handoffs.length} data-handoff-group={expanded ? "expanded" : "collapsed"} className="w-full min-w-0 overflow-clip rounded-card bg-surface shadow-card">
      <button
        type="button"
        data-handoff-group-toggle
        aria-expanded={expanded}
        aria-controls={expanded ? listId : undefined}
        onClick={toggle}
        className="group flex min-h-11 w-full min-w-0 items-center gap-3 px-3.5 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-none focus-visible:bg-hover"
      >
        <span className="min-w-0 flex-1 truncate text-meta leading-5 font-medium text-ink tabular-nums">
          {t("assistant-tasks.carried_over_tasks", { count: handoffs.length })}
        </span>
        {/* Show all / Collapse: said to assistive technology, drawn as the chevron alone */}
        <span className="sr-only">{expanded ? t("chat-interactions.collapse") : t("assistant-tasks.multi_handoff_expand")}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200 group-hover:text-ink", expanded && "rotate-180")} />
      </button>
      {expanded && (
        <div id={listId} data-handoff-group-list className="divide-y divide-line border-t border-line">
          {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} carriedOver row />)}
        </div>
      )}
    </div>
  );
}

function HandoffGroup({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  if (carriedOver) return <CarriedOverGroup handoffs={handoffs} groupKey={groupKey} />;
  return <DispatchGroup handoffs={handoffs} groupKey={groupKey} />;
}

function DispatchGroup({ handoffs, groupKey }: { handoffs: Handoff[]; groupKey: string }) {
  const rpgIcons = useRpgRoleIcons();
  const groupRole = useStore((s) => {
    if (!rpgIcons) return undefined;
    const roles = handoffs.map((h) => rpgIcons.sessionRpgRole(h.mid && h.sid ? sessionIn(s, h.mid, h.sid) : undefined));
    return roles.includes("orc") ? "orc" : roles.includes("goblin") ? "goblin" : "skeleton";
  });
  const groupState = useContext(HandoffGroupStateContext);
  const [expanded, setExpanded] = useState(() => groupState?.get(groupKey) ?? false);
  const listId = useId();
  // Primitive string selector so unrelated store pushes never re-render the summary group.
  const bucketKey = useStore((s) => {
    const needSup = handoffs.some((h) => !h.covered && Boolean(h.failure) && Boolean(h.todo));
    const sup = needSup ? supersededFailedStarts(s.todos, Date.now()) : undefined;
    return handoffs.map((h) => handoffLiveBucket(h, s, sup)).join(",");
  });
  const buckets = bucketKey ? (bucketKey.split(",") as HandoffBucket[]) : [];
  const segments = handoffStatusSummary(buckets);
  const dispatchedCount = handoffs.filter((h) => !h.planSkipped).length;
  const showSummary = (dispatchedCount > 0 || segments.length > 1 || segments[0]?.bucket !== "covered");
  const toggle = () => {
    setExpanded((prev) => {
      const next = !prev;
      groupState?.set(groupKey, next);
      return next;
    });
  };
  return (
    // one card: a collapsible summary head counting the hand-offs and live states, opening all rows in one click
    // (#30149; no card inside a card, the owner 2026-12-04). overflow-clip (not hidden) rounds the corners without
    // becoming a scroll box, so a code head in a hand-off row sticks to the conversation scroller (#25169).
    <div data-handoff-cards={handoffs.length} data-handoff-group={expanded ? "expanded" : "collapsed"} className="w-full min-w-0 overflow-clip rounded-card bg-surface shadow-card">
      <button
        type="button"
        data-handoff-group-head
        data-handoff-group-toggle
        aria-expanded={expanded}
        aria-controls={expanded ? listId : undefined}
        onClick={toggle}
        className="group flex min-h-11 w-full min-w-0 items-center gap-2.5 px-3.5 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-none focus-visible:bg-hover"
      >
        {rpgIcons && groupRole ? <rpgIcons.RpgRoleIcon role={groupRole} size={22} /> : <Icon name="cornerDownRight" size={14} stroke={2} className="shrink-0 text-ink-2" />}
        <span className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-2 gap-y-0.5">
          <span className="min-w-0 truncate text-meta leading-5 font-medium text-ink tabular-nums">
            {dispatchedCount > 0
              ? t("assistant-tasks.multi_handoff_title", { count: dispatchedCount })
              : t("assistant-tasks.multi_handoff_covered", { count: handoffs.length })}
          </span>
          {/* tabular figures: a proportional 1 is half a 2's width, so "1 个" read as unspaced beside "2 个" */}
          {showSummary && (
            <span data-handoff-group-summary className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-label leading-4 tabular-nums">
              {segments.map((seg, i) => (
                <Fragment key={seg.bucket}>
                  {i > 0 && <span aria-hidden className="text-ink-3">·</span>}
                  <span
                    data-handoff-summary-state={seg.bucket}
                    className={cx(
                      "whitespace-nowrap",
                      seg.tone === "danger" ? "font-medium text-red" : seg.tone === "attention" ? "font-medium text-status-needs-ink" : "text-ink-2",
                    )}
                  >
                    {seg.label}
                  </span>
                </Fragment>
              ))}
            </span>
          )}
        </span>
        {/* Show all / Collapse: said to assistive technology, drawn as the chevron alone */}
        <span className="sr-only">{expanded ? t("chat-interactions.collapse") : t("assistant-tasks.multi_handoff_expand")}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200 group-hover:text-ink", expanded && "rotate-180")} />
      </button>
      {expanded && (
        <div id={listId} data-handoff-group-list className="divide-y divide-line border-t border-line">
          {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} row />)}
        </div>
      )}
    </div>
  );
}

/** The retry covering plan task i, a start that failed before its to-do was written (#34869), so no to-do of it can
 *  be superseded: a task of a later plan in the same conversation (or later in this one) for the same work, by title
 *  as supersededFailedStartTargets matches it and continuing the same to-do when both continue one, started on a to-do
 *  that has not itself failed to start or been cancelled. */
function retriedFailedStart(plan: TaskPlan, i: number, plans: Record<string, TaskPlan>, todos: Todo[]): SupersededTarget | undefined {
  const failed = plan.tasks[i];
  const key = failed?.error ? workTitleKey(failed.title) : undefined;
  if (!failed || !key) return undefined;
  const from = Date.parse(plan.created_at ?? "");
  const continued = failed.continues || failed.reuse_todo;
  for (const p of Object.values(plans)) {
    // an unknown order is not a retry: a failed start after a task that ran stays a failure
    if (p.conversation !== plan.conversation || p.state !== "started" || (p.id !== plan.id && !(Date.parse(p.created_at ?? "") > from))) continue;
    for (const [j, task] of p.tasks.entries()) {
      if ((p.id === plan.id && j <= i) || task.error || workTitleKey(task.title) !== key) continue;
      const retryContinues = task.continues || task.reuse_todo;
      if (continued && retryContinues && retryContinues !== continued) continue;
      const id = planTaskTodo(p, j, todos);
      const todo = id ? todos.find((x) => x.id === id) : undefined;
      if (!id || (todo && (todo.start_error || isCancelled(todo) || isSupersededFailedStart(todo)))) continue;
      return { id, title: todo?.title || task.title };
    }
  }
  return undefined;
}

function planHandoffs(plan: TaskPlan, plans: Record<string, TaskPlan>, state: State, since?: string, supersededTargets?: ReadonlyMap<string, SupersededTarget>): Handoff[] {
  const targets = supersededTargets ?? supersededFailedStartTargets(state.todos, Date.now());
  return plan.tasks.flatMap((task, i) => {
    if (task.permission_deferred) return [];
    if (task.covered_by) {
      const targetId = String(task.covered_by.todo_id ?? "").trim() || undefined;
      const targetTitle = task.covered_by.todo_title?.trim()
        || (targetId ? state.todos.find((todo) => todo.id === targetId)?.title?.trim() : undefined)
        || undefined;
      return [{
        key: `${plan.id}/${i}`,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        planSkipped: true,
        coveredTodoId: targetId,
        coveredTodoTitle: targetTitle,
      }];
    }
    if (task.skipped) {
      return [{
        key: `${plan.id}/${i}`,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        skipped: true,
        planSkipped: true,
      }];
    }
    const id = planTaskTodo(plan, i, state.todos);
    const todo = id ? state.todos.find((x) => x.id === id) : undefined;
    const superseded = Boolean(id && !task.todo_id && Object.values(plans).some((p) => p.id !== plan.id && p.tasks.some((x) => x.todo_id === id)));
    const coveredBy = todo ? targets.get(todo.id) : !id ? retriedFailedStart(plan, i, plans, state.todos) : undefined;
    const prereq = resolveHandoffPrerequisites(todo, task, plan, state.todos);
    const placementWait = taskPlacementWait(task);
    const startingFromQueue = Boolean(task.queue?.claimed)
      || (prereq.hadPrerequisites && !prereq.waiting && !placementWait && (!task.queue || (task.queue.key !== undefined && PREREQ_QUEUE_KEYS.has(task.queue.key))));
    const manager = plan.manager ?? todo?.manager ?? conversationManager(plan.conversation) ?? routedConversationManager(plan.conversation) ?? defaultManager();
    return taskHandoffs(todo, {
      key: `${plan.id}/${i}`, title: task.title, error: task.error, todoId: id, superseded,
      todoWriteSeq: task.todo_write_seq,
      ...legacyRefetch(state, id),
      preset: task.resolved ? task.resolved.preset : task.dispatch?.tier || task.tier,
      presetDisplayName: task.resolved?.preset_display_name,
      manager,
      agentKind: task.resolved?.agent || task.resolved?.runtime,
      launcher: task.resolved?.legacy_launcher || task.dispatch?.launcher || task.launcher,
      coveredBy,
      placementWait, quotaNote: task.dispatch?.quota_note,
      waitingPrerequisites: prereq.waiting,
      waitingPrerequisiteLine: prereq.line,
      waitingPrerequisiteTitles: prereq.tooltip,
      startingFromQueue,
    }, task.continues ? "continuation" : "started", plans, todoSync(state), since);
  });
}

export function PlanHandoffs({ plan, since, groupKey }: { plan: TaskPlan; since?: string; groupKey: string }) {
  const plans = useFeed((s) => s.plans);
  const handoffs = useStoreRows((state) => planHandoffs(plan, plans, state, since));
  return <HandoffCards handoffs={handoffs} groupKey={groupKey} />;
}

function HandoffCards({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  // a task the caught-up list lacks reads its own row (lib/todo-lookup.ts), folded or not; here, not in the store, so
  // the read stays off the first screen. A failed one is asked again once a list read has passed.
  const checking = handoffs.flatMap((h) => (h.checking && h.missingTodoId ? [h.missingTodoId] : [])).join(" ");
  useEffect(() => {
    for (const id of checking.split(" ")) if (id) lookUpTodo(id);
  }, [checking]);
  if (handoffs.length === 0) return null;
  if (carriedOver || handoffs.length >= HANDOFF_COLLAPSE_MIN) {
    return <HandoffGroup handoffs={handoffs} groupKey={groupKey} carriedOver={carriedOver} />;
  }
  return (
    <div data-handoff-cards={handoffs.length} className="flex w-full min-w-0 flex-col gap-2">
      {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} />)}
    </div>
  );
}

function FeedHandoffsBatch({ groupKey, items, plans }: { groupKey: string; items: readonly FeedItem[]; plans: Record<string, TaskPlan> }) {
  const carriedOver = Boolean(items[0] && isMainHandover(items[0]));
  const handoffs = useStoreRows((s) => {
    const seen = new Set<string>();
    const out: Handoff[] = [];
    const lookup = carriedOver ? taskSessionLookup(s) : undefined;
    const supersededTargets = carriedOver ? undefined : supersededFailedStartTargets(s.todos, Date.now());
    for (const item of items) {
      if (carriedOver) {
        const id = item.ref;
        if (!id || seen.has(id)) continue;
        seen.add(id);
        const todo = s.todos.find((x) => x.id === id);
        const legacy = legacyRefetch(s, id);
        const checking = !todo && !legacy.deleted && missingTodoState({
          todoId: id,
          entryWriteSeq: item.todo_write_seq,
          sync: {
            ...todoSync(s),
            legacyRefetchDone: legacy.legacyRefetchDone,
            legacyElapsedMs: legacyElapsed(legacy.firstSeenAt, item.at),
          },
        }) === "gone";
        out.push({
          key: id, todo: todo?.id, title: todo?.title ?? "", wake: "active",
          taskStatus: todo && todoStatus(todo, lookup), ended: !todo && legacy.deleted, checking: checking || undefined,
          missingTodoId: todo ? undefined : id, todoWriteSeq: item.todo_write_seq,
        });
        continue;
      }
      if (item.kind === "plan") {
        const plan = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!plan || plan.state !== "started") continue;
        for (const h of planHandoffs(plan, plans, s, item.at, supersededTargets)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push(key === h.key ? h : { ...h, key });
        }
      } else if (item.kind === "task" && item.ref) {
        const planned = Object.values(plans).some((p) => p.conversation === item.conversation && p.tasks.some((task) => task.todo_id === item.ref));
        if (planned) continue;
        const wake = feedWake(field(item, "wake"));
        const todo = s.todos.find((x) => x.id === item.ref);
        const manager = todo?.manager ?? feedItemManager(item) ?? defaultManager();
        const prereq = resolveHandoffPrerequisites(todo, undefined, undefined, s.todos);
        for (const h of taskHandoffs(todo, {
          key: item.id, title: "", todoId: item.ref,
          todoWriteSeq: item.todo_write_seq,
          ...legacyRefetch(s, item.ref),
          manager,
          preset: field(item, "preset"),
          presetDisplayName: field(item, "preset_display_name"),
          agentKind: field(item, "agent") || field(item, "runtime"),
          launcher: field(item, "launcher"),
          coveredBy: todo ? supersededTargets?.get(todo.id) : undefined,
          waitingPrerequisites: prereq.waiting,
          waitingPrerequisiteLine: prereq.line,
          waitingPrerequisiteTitles: prereq.tooltip,
          startingFromQueue: prereq.hadPrerequisites && !prereq.waiting,
        }, wake, plans, todoSync(s), item.at, TASK_LINE_SLACK_MS)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push(key === h.key ? h : { ...h, key });
        }
      }
    }
    return out;
  });
  const first = items[0];
  const key = carriedOver && first ? `handover:${first.conversation}:${first.at}` : groupKey;
  return <HandoffCards handoffs={handoffs} groupKey={key} carriedOver={carriedOver} />;
}

/** Renders a contiguous run of `plan` / `task` feed items, splitting around any non-started plan (open or dismissed)
 *  while combining adjacent started-plan and standalone task hand-offs into one collapsible HandoffCards group. */
export const HandoffFeedRun = memo(function HandoffFeedRun({
  items,
  renderOther,
}: {
  items: readonly FeedItem[];
  renderOther?: (item: FeedItem) => React.ReactNode;
}) {
  const plans = useFeed((s) => s.plans);
  const segments = useMemo(() => {
    const out: ({ kind: "other"; item: FeedItem } | { kind: "handoffs"; key: string; items: FeedItem[] })[] = [];
    let batch: FeedItem[] = [];
    const flush = () => {
      if (batch.length > 0) {
        out.push({ kind: "handoffs", key: batch[0]!.id, items: batch });
        batch = [];
      }
    };
    for (const item of items) {
      if (batch.length && isMainHandover(batch[0]!) !== isMainHandover(item)) flush();
      if (item.kind === "plan") {
        const shown = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!shown) continue;
        if (shown.state !== "started" || hasDeferredPlanTasks(shown)) {
          flush();
          out.push({ kind: "other", item });
        } else {
          batch.push(item);
        }
      } else if (item.kind === "task") {
        batch.push(item);
      }
    }
    flush();
    return out;
  }, [items, plans]);

  return (
    <>
      {segments.map((seg) =>
        seg.kind === "other"
          ? <Fragment key={seg.item.id}>{renderOther?.(seg.item)}</Fragment>
          : <FeedHandoffsBatch key={seg.key} groupKey={seg.key} items={seg.items} plans={plans} />,
      )}
    </>
  );
});
