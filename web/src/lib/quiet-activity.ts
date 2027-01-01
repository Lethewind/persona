import type { FeedItem, TaskPlan } from "./feed";
import { hasLockedRoutedBody, isConfirmedInboxAutoForward, isInboxAutoForwardFeed, routedFallbackTimelineClass, sentByPersona } from "./feed";
import { isSettledDispatchedFeed } from "./dispatched-feed";
import type { Todo } from "./todos";
import type { ChatLine } from "./turns";
import { timeNs, timeOrNaN as time } from "./times";

type QuietRound = Extract<ChatLine, { kind: "supervision" }>;
export interface BackgroundActivityRound {
  line: QuietRound;
  feed: FeedItem[];
}

/** Live settlement evidence for task/plan cards. Without it a lifecycle card cannot be proven terminal and stays on
 *  the main timeline. */
export interface BackgroundActivitySettlement {
  plans?: Readonly<Record<string, TaskPlan>>;
  todos?: readonly Todo[];
  /** Adopted timeline classes configured to position="inside". Undefined keeps legacy time-window grouping. */
  foldClasses?: ReadonlySet<string>;
  /** Feed card ids allowed to move inside under the adopted timeline policy (`TimelineReadPolicy.inside`). */
  insideFeedIds?: ReadonlySet<string>;
  /** Feed card ids carrying an authoritative server `timeline` verdict under the adopted timeline policy. */
  timelineVerdictIds?: ReadonlySet<string>;
}

const ROUND_FEED: ReadonlySet<FeedItem["kind"]> = new Set(["task", "routed", "answered"]);

/** A round in Background activity: quiet supervision, or any round lib/main-chat-fold.ts classified (both mark `activity`). */
function isBackgroundRound(line: ChatLine): line is QuietRound {
  return line.kind === "supervision" && (line.activity === true || line.foldCategory !== undefined);
}

function roundTaskEvidence(line: QuietRound, ref?: string): { hasTools: boolean; matchedRef: boolean; opaqueFold: boolean; endTs?: string } {
  let hasTools = false, matchedRef = false, opaqueFold = false, endTs: string | undefined;
  const noteTs = (ts?: string) => {
    if (!ts) return;
    const ns = timeNs(ts), bestNs = endTs ? timeNs(endTs) : null;
    if (!endTs || (ns !== null && bestNs !== null ? ns > bestNs : time(ts) > time(endTs))) endTs = ts;
  };
  noteTs(line.start);
  for (const child of line.lines) {
    if (child.kind !== "segment") {
      if ("item" in child && child.item) noteTs(child.item.ts);
      continue;
    }
    const { seg } = child;
    noteTs(seg.start);
    noteTs(seg.end);
    noteTs(seg.answer?.ts);
    for (const f of seg.folds) {
      noteTs(f.fold?.until);
      if ((f.fold?.tools ?? 0) > 0) hasTools = true;
      if (ref && f.fold?.tasks?.some((snap) => snap.entries.some((e) => e.id === ref))) matchedRef = true;
      else if ((f.fold?.tools ?? 0) > 0) opaqueFold = true;
    }
    for (const s of seg.steps) {
      if (s.kind === "tool") {
        hasTools = true;
        noteTs(s.use.ts);
        noteTs(s.result?.ts);
        if (ref && (s.result?.text?.includes(ref) || JSON.stringify(s.use.tool_input ?? "").includes(ref))) matchedRef = true;
      } else if ("item" in s && s.item) {
        noteTs(s.item.ts);
      }
    }
  }
  return { hasTools, matchedRef, opaqueFold, endTs };
}

/** Feed written during a background round: [its first input, the next real input). Owner answer relays and other cards never move. */
function inRound(item: FeedItem, line: QuietRound, settlement: BackgroundActivitySettlement): boolean {
  if (!ROUND_FEED.has(item.kind)) return false;
  // A server locked_outside verdict never enters any background group (docs/protocol/protocol.md).
  if (item.timeline?.eligibility === "locked_outside") return false;
  if (item.kind === "routed" && (item.body?.relay === "answer" || hasLockedRoutedBody(item))) return false;
  // A task card may move only after its live to-do/plan proves terminal settlement. Running, waiting, failed,
  // interrupted or unknown cards stay on the main timeline even when their timestamp falls inside this round (#37329).
  if (item.kind === "task" && !isSettledDispatchedFeed(item, settlement.plans, settlement.todos)) return false;
  // Failed, fallback and unconfirmed Inbox delivery audits are recoverable owner-visible receipts, not routine noise.
  if (item.kind === "routed" && isInboxAutoForwardFeed(item) && !isConfirmedInboxAutoForward(item)) return false;
  if (settlement.foldClasses !== undefined) {
    // Under an adopted timeline policy, respect the server verdict and per-class inside/outside placement, and never
    // absorb owner-authored routed messages into a background round.
    if (item.kind === "routed" && !sentByPersona(item)) return false;
    if (settlement.timelineVerdictIds?.has(item.id) === true) {
      if (settlement.insideFeedIds?.has(item.id) !== true) return false;
    } else if (item.kind === "task") {
      if (!settlement.foldClasses.has("settled_dispatch")) return false;
    } else if (item.kind === "routed") {
      if (!settlement.foldClasses.has(routedFallbackTimelineClass(item))) return false;
    } else if (item.kind === "answered") {
      if (!settlement.foldClasses.has("answered_receipt")) return false;
    }
  }
  if (line.detached === true) {
    if (item.kind === "answered") return false;
    if (item.kind === "routed" && item.body?.from !== "assistant") return false;
    const atNs = timeNs(item.at), startNs = timeNs(line.start), untilNs = timeNs(line.until);
    if (item.kind === "task") {
      const ev = roundTaskEvidence(line, item.ref);
      // Completed detached rounds (whether open-ended or closed by a later owner message) must not absorb
      // an unrelated task the owner started after the round finished (M10, R9-17).
      if (!line.live && !ev.matchedRef) {
        if (item.ref && !ev.opaqueFold) return false;
        if (!line.until && !ev.hasTools) return false;
        if (ev.endTs) {
          const endNs = timeNs(ev.endTs);
          if (atNs !== null && endNs !== null ? atNs > endNs : time(item.at) > time(ev.endTs)) return false;
        }
      }
    }
    if (atNs !== null && startNs !== null) {
      if (atNs < startNs) return false;
      if (untilNs !== null) return atNs < untilNs;
      return line.until ? !(time(item.at) >= time(line.until)) : true;
    }
  }
  const at = time(item.at);
  // Missing boundaries parse as NaN. Only the far boundary may be open.
  return at >= time(line.start) && !(at >= time(line.until));
}

/** Split before disclosure or day dividers: hidden rounds and their cards never create an empty main-timeline row/day. */
export function splitBackgroundActivity(
  lines: ChatLine[],
  feed: FeedItem[],
  from?: number,
  settlement: BackgroundActivitySettlement = {},
): {
  timeline: ChatLine[];
  timelineFeed: FeedItem[];
  activity: BackgroundActivityRound[];
} {
  const timeline: ChatLine[] = [];
  const activity: BackgroundActivityRound[] = [];
  const hidden = new Set<string>();
  const times = feed.map((item) => time(item.at));
  for (const line of lines) {
    if (!isBackgroundRound(line)) {
      timeline.push(line);
      continue;
    }
    // The round's window first, at millisecond precision: it leaves out almost every card before inRound's lookups.
    const start = time(line.start), until = time(line.until);
    const cards = feed.filter((item, i) => {
      const at = times[i]!;
      return at >= start && !(at > until) && (from === undefined || at >= from) && inRound(item, line, settlement);
    });
    for (const item of cards) hidden.add(item.id);
    activity.push({ line, feed: cards });
  }
  return {
    timeline,
    timelineFeed: hidden.size ? feed.filter((item) => !hidden.has(item.id)) : feed,
    activity,
  };
}
