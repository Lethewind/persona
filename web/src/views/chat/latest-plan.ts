// The chat's newest plan for the pill above the composer (#5156, after cindy's PinnedPlanPanel): which plan it is, whether
// its card is in view, and Close Plan. Read on every render of the chat, so it stays on the first screen; the card and
// the pill themselves (PlanCard.tsx) load on demand.
import { useCallback, useEffect, useLayoutEffect, useMemo, useReducer, useState, type RefObject } from "react";
import { onDemand } from "../../lib/on-demand";
import type { Segment } from "../../lib/turns";
import type { PlanInfo } from "../../lib/types";
import { hubPlan, hubPlanList, isPlanOfTwo, isTaskStep, stepPlan, type PlanList, type Todo } from "../../lib/work-groups";

/** The plan the pill shows: its card's id, the plan, and whether it is an earlier turn's (`superseded`). `session`: an
 *  older node sent no list with the newest task call, so the plan is the session's own (Session.plan, withSessionPlan). */
export type LatestPlan = PlanList & { id: string; superseded: boolean; session?: boolean };

/** The chat's newest plan: the latest plan list (work-groups.ts `stepPlan`, the same rule as the card) in its newest
 *  exchange that has one, also when the hub folded it away with the work around it (the fold keeps the list, #5602).
 *  `superseded`: a message of the user's came after the exchange it was made in (cindy's `isPlanUserBoundary`), so it
 *  is an earlier turn's plan. The hub sends the whole plan with each call that changed it (Item.plan_snapshot, #29553), so
 *  the newest such call decides: a plan of fewer than two items is no plan, and an older list does not come back, as it
 *  is an earlier state of the same plan. A task call from an older node carries no list: if no newer list answers, the
 *  pill shows the session's plan (`session`, the same counts as the sidebar), never one folded here. */
export function latestPlan(segs: Segment[]): LatestPlan | undefined {
  let later = false;
  let unlisted: { id: string; superseded: boolean } | undefined; // the newest task call or fold an older node sent no list with
  const hubList = (id: string, list: PlanList) => (isPlanOfTwo(list) ? { id, ...list, superseded: later } : undefined);
  for (let i = segs.length - 1; i >= 0; i--) {
    for (let k = segs[i].steps.length - 1; k >= 0; k--) {
      const st = segs[i].steps[k];
      if (st.kind === "fold") {
        const fold = st.item.fold;
        if (fold?.plan_snapshot) return hubList(st.id, hubPlanList(fold.plan_snapshot));
        if (fold?.tasks?.some((t) => t.replace !== "todo")) unlisted ??= { id: st.id, superseded: later };
        const snap = fold?.tasks?.findLast((t) => t.replace === "todo" && t.entries.length >= 2);
        if (snap && !unlisted) {
          const todos = snap.entries.map((e) => ({ content: e.subject ?? "", status: todoStatus(e.status) })).filter((t) => t.content);
          return { id: snap.source_item_id, todos, done: todos.filter((t) => t.status === "completed").length, total: todos.length, superseded: later };
        }
        continue;
      }
      const hub = hubPlan(st);
      if (hub) return hubList(st.id, hubPlanList(hub));
      // a task call that changed nothing carries no list either: an older list can still answer
      if (isTaskStep(st) && st.result && !st.result.is_error) unlisted ??= { id: st.id, superseded: later };
      const own = stepPlan(st); // a TodoWrite's own list, from an older hub
      if (isPlanOfTwo(own) && !unlisted) return { id: st.id, ...own, superseded: later };
    }
    if (startsTurn(segs[i])) later = true;
  }
  return unlisted && { ...unlisted, todos: [], done: 0, total: 0, session: true };
}

/** Reports whether `segs` contains any authoritative plan snapshot or TodoWrite list (including an explicit clear
 *  to fewer than two items), so `withSessionPlan` never resurrects an explicitly cleared plan from `Session.plan`. */
export function hasPlanCallInSegments(segs: Segment[]): boolean {
  for (let i = segs.length - 1; i >= 0; i--) {
    for (let k = segs[i].steps.length - 1; k >= 0; k--) {
      const st = segs[i].steps[k];
      if (st.kind === "fold") {
        const fold = st.item.fold;
        if (fold?.plan_snapshot || fold?.tasks?.some((t) => t.replace === "todo")) return true;
        continue;
      }
      if (hubPlan(st) || stepPlan(st)) return true;
    }
  }
  return false;
}

export interface SessionPlanFallbackOptions {
  /** Loaded chat segments, checked to prevent resurrecting an explicitly cleared plan and to detect user boundaries. */
  segs?: Segment[];
  /** True when earlier unloaded transcript history exists (the latest plan call may have scrolled off the tail window). */
  hasMore?: boolean;
  /** True when the turn is actively working (a live `Session.plan` can arrive before its transcript item). */
  working?: boolean;
  /** True when the owner has an outgoing/pending send not yet echoed into `segs`. */
  pendingOwner?: boolean;
}

function sessionPlanTodos(info: PlanInfo): Todo[] {
  return (info.items ?? []).map((it): Todo => ({
    content: it.text,
    status: it.status === "done" ? "completed" : it.status === "in_progress" ? "in_progress" : "pending",
  }));
}

function isSupervisionSegment(seg: Segment | undefined): boolean {
  if (!seg) return false;
  return Boolean(seg.supervision || seg.user?.source?.kind === "supervision" || seg.user?.injected?.state === "supervise");
}

function isSourcedLaterRound(seg: Segment): boolean {
  const u = seg.user;
  if (!u || u.from || u.queued || u.injected?.kind === "task_notice") return false;
  if (u.injected?.kind === "system" && u.injected.state === "lost_tasks") return true;
  if (u.source?.kind === "notice") return Boolean(u.source.owner_subscribed || u.source.owner_quoted);
  return Boolean(u.source);
}

function segmentStartMs(seg: Segment): number {
  const raw = seg.user?.ts ?? seg.start ?? seg.answer?.ts ?? "";
  return raw ? Date.parse(raw) : NaN;
}

function activeDuringFollowUp(plan: LatestPlan, working: boolean, segs?: Segment[], pendingOwner = false): LatestPlan {
  if (!working || !plan.superseded || plan.done >= plan.total) return plan;
  if (!pendingOwner && segs?.length && isSupervisionSegment(segs[segs.length - 1])) return plan;
  if (plan.todos.some((todo) => todo.status === "in_progress") || plan.done > 0) {
    return { ...plan, superseded: false };
  }
  return plan;
}

/** `plan` with the session's own plan (Session.plan, which the sidebar and the progress tray show) where an older node
 *  sent no list (`session`), or where no plan call appears in the loaded tail window while earlier history exists or
 *  the turn is actively working; none when the session has no plan of two or more items or when the loaded segments
 *  explicitly cleared the plan. Its items are the hub's window of at most twelve around the step in progress, so the
 *  step comes from the counts. While a user follow-up turn is actively working, an unfinished plan with progress or an
 *  in-progress step stays un-superseded so the floating pill does not disappear mid-task. */
export function withSessionPlan(
  plan: LatestPlan | undefined,
  info: PlanInfo | undefined,
  opts?: SessionPlanFallbackOptions,
): LatestPlan | undefined {
  const working = Boolean(opts?.working);
  const pendingOwner = Boolean(opts?.pendingOwner);
  if (plan && !plan.session) return activeDuringFollowUp(plan, working, opts?.segs, pendingOwner);
  if (!plan) {
    if (!info || !opts || !(opts.hasMore || working)) return undefined;
    if (opts.segs && hasPlanCallInSegments(opts.segs)) return undefined;
    if (info.done >= info.total) return undefined;
    const todos = sessionPlanTodos(info);
    const list = { todos, done: info.done, total: info.total, step: Math.min(info.done + 1, info.total) };
    if (!isPlanOfTwo(list)) return undefined;
    // If earlier unloaded turns exist and the loaded tail shows a user turn, a supervision round, or a wake/sourced
    // round (lost_tasks restart wake, owner-subscribed ask_user notice, or non-notice sourced round) strictly past `info.at`,
    // mark the off-window plan superseded while leaving informational notices and other-session/queued rows open.
    const plannedAt = info.at ? Date.parse(info.at) : NaN;
    const tailHasLaterRound = Boolean(opts.segs?.some((seg) => {
      if (startsTurn(seg)) return true;
      const segMs = segmentStartMs(seg);
      if (isSupervisionSegment(seg)) return !Number.isFinite(plannedAt) || !Number.isFinite(segMs) || segMs > plannedAt;
      return isSourcedLaterRound(seg) && Number.isFinite(plannedAt) && Number.isFinite(segMs) && segMs > plannedAt;
    }));
    const superseded = Boolean(opts.hasMore && tailHasLaterRound);
    return activeDuringFollowUp({ id: "session-plan", ...list, superseded, session: true }, working, opts.segs, pendingOwner);
  }
  if (!info) return undefined;
  const todos = sessionPlanTodos(info);
  const list = { todos, done: info.done, total: info.total, step: Math.min(info.done + 1, info.total) };
  return isPlanOfTwo(list) ? activeDuringFollowUp({ ...plan, ...list }, working, opts?.segs, pendingOwner) : undefined;
}

/** A message the user wrote starts a turn of their own; what Persona typed in, another session sent, a supervision round
 *  or a message still queued does not (cindy's synthetic rows: an automation, a resume, a subagent). */
function startsTurn(seg: Segment): boolean {
  const u = seg.user;
  return !!u && !u.injected && !u.from && !u.source && !u.queued && !seg.supervision;
}

/** What usePlanOutOfView watches with (PlanCard.tsx watchPlan): it loads with the plan's chip and pill, off the first
 *  screen. */
export const planWatch = onDemand(() => import("./PlanCard"));

/** Whether the plan `id`'s chip in its exchange's header (`data-plan-id`, PlanCard.tsx PlanChip) is out of the scroll view
 *  (scrolled past, not reached, or not drawn at all). Not out while what watches it loads (the pill loads with it). */
export function usePlanOutOfView(scroller: RefObject<HTMLDivElement | null>, id?: string): boolean {
  const [out, setOut] = useState(false);
  // the chat's scroller can be drawn again in a new element (the page wraps it differently once it knows the agent has a
  // terminal to switch to): watch the one on the page, not the first one seen
  const [sc, setSc] = useState<HTMLDivElement | null>(null);
  const watch = planWatch.useModule(Boolean(id));
  useLayoutEffect(() => {
    if (scroller.current !== sc) setSc(scroller.current);
  });
  useEffect(() => {
    // a scroller with nothing in it yet is watched too: its content box comes later
    if (!sc || !id || !watch) return setOut(false);
    return watch.watchPlan(sc, id, setOut);
  }, [sc, id, watch]);
  return out;
}

const todoStatus = (s?: string): Todo["status"] => (s === "completed" || s === "in_progress" ? s : "pending");

/** What Close Plan closed, per chat, for this page's life (cindy keeps it in the view's state, not on disk): the plan as
 *  it was then, so the pill comes back once the plan changes (a step done, a new plan), as cindy's snapshot does. */
const closedPlans = new Map<string, string>();

const planSnapshot = (plan: { id: string; todos: Todo[] }) => JSON.stringify([plan.id, plan.todos.map((todo) => [todo.status, todo.content])]);

/** Whether the pill of chat `chat`'s plan was closed with Close Plan, and the close itself. */
export function usePlanClosed(chat: string, plan: { id: string; todos: Todo[] } | undefined): [boolean, () => void] {
  const snapshot = useMemo(() => (plan ? planSnapshot(plan) : ""), [plan]);
  const [, redraw] = useReducer((n: number) => n + 1, 0);
  const close = useCallback(() => {
    if (!snapshot) return;
    closedPlans.set(chat, snapshot);
    redraw();
  }, [chat, snapshot]);
  return [!!snapshot && closedPlans.get(chat) === snapshot, close];
}
