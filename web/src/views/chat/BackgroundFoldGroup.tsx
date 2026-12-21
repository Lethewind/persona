import { lazy, memo, Suspense, useEffect, useId, useMemo, useRef } from "react";
import { t } from "../../i18n";
import { lineItemIds } from "../../lib/chat-search";
import type { FeedItem } from "../../lib/feed";
import { clock } from "../../lib/format";
import { distinctReviewSources, parseInternalCardReview } from "../../lib/internal-card-review";
import type { BackgroundFoldCategory } from "../../lib/main-chat-fold";
import type { ChatLine } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { StatusMark } from "../../ui/StatusMark";
import { isInboxAutoForward, type BackgroundFoldEntry, type FoldGroupLines, type InternalReviewLine, type ServerBackgroundFoldLine } from "../assistant/Handoff";
import { FeedLineView } from "../assistant/Tasks";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { ChatLineView } from "./Lines";
import { useReveal } from "./search-reveal";
import type { ExpandedBackgroundFold } from "./useTranscript";

const LazyServerFoldExpanded = lazy(() => import("./ServerFoldExpanded"));

type BackgroundSummaryCategory = BackgroundFoldCategory | "auto_forward" | "auto_routed" | "auto_section";

const CATEGORY_KEY: Record<BackgroundSummaryCategory, string> = {
  supervision: "chat-lines.bg_cat_supervision",
  conversation: "chat-lines.bg_cat_conversation",
  patrol: "chat-lines.bg_cat_patrol",
  scheduled_task: "chat-lines.bg_cat_scheduled_task",
  internal_review: "chat-lines.bg_cat_internal_review",
  settled_approval: "chat-lines.bg_cat_settled_approval",
  extension: "chat-lines.bg_cat_extension",
  notice: "chat-lines.bg_cat_notice",
  auto_forward: "chat-lines.bg_cat_auto_forward",
  auto_routed: "chat-lines.bg_cat_auto_routed",
  auto_section: "chat-lines.bg_cat_auto_section",
};
const CATEGORY_ORDER = Object.keys(CATEGORY_KEY) as BackgroundSummaryCategory[];
const KNOWN_CATEGORIES = new Set<string>(CATEGORY_ORDER);

function normalizeCategory(kind: string): BackgroundSummaryCategory {
  return KNOWN_CATEGORIES.has(kind) ? kind as BackgroundSummaryCategory : "notice";
}

function serverFoldRounds(line: ServerBackgroundFoldLine): number {
  const f = line.item.fold;
  if (!f) return 1;
  if (typeof f.rounds === "number" && f.rounds > 0) return f.rounds;
  const catSum = f.categories?.reduce((sum, c) => sum + (c.count > 0 ? c.count : 0), 0) ?? 0;
  return catSum > 0 ? catSum : 1;
}

function addServerFoldCounts(line: ServerBackgroundFoldLine, counts: Map<BackgroundSummaryCategory, number>): number {
  const f = line.item.fold;
  const rounds = serverFoldRounds(line);
  const categories = f?.categories?.filter((c) => c.count > 0) ?? [];
  if (categories.length) {
    for (const c of categories) {
      const cat = normalizeCategory(c.kind);
      counts.set(cat, (counts.get(cat) ?? 0) + c.count);
    }
  } else {
    counts.set("supervision", (counts.get("supervision") ?? 0) + rounds);
  }
  return rounds;
}

function lineLastTs(line: ChatLine): string | undefined {
  if (line.kind === "supervision") return line.lines.reduceRight<string | undefined>((found, child) => found ?? lineLastTs(child), undefined) ?? line.start;
  if (line.kind === "background_fold") return line.item.fold?.until ?? line.item.ts;
  if (line.kind === "segment") return line.seg.answer?.ts ?? line.seg.end ?? line.seg.user?.ts ?? line.seg.start;
  return line.kind === "recaps" ? line.items.at(-1)?.ts : line.item.ts;
}

function latestGroupTime(
  lines: FoldGroupLines,
  feedByLine?: ReadonlyMap<string, readonly FeedItem[]>,
  entries?: readonly BackgroundFoldEntry[],
): string {
  let bestTs: string | undefined;
  let bestMs = -Infinity;
  const consider = (ts?: string) => {
    const ms = ts ? Date.parse(ts) : NaN;
    if (Number.isFinite(ms) && ms >= bestMs) { bestMs = ms; bestTs = ts; }
  };
  for (const line of lines) {
    consider(lineLastTs(line));
    feedByLine?.get(line.id)?.forEach((item) => consider(item.at));
  }
  if (entries) {
    for (const entry of entries) {
      if (entry.kind === "feed") consider(entry.item.at);
      else if (entry.kind === "server_fold") consider(lineLastTs(entry.line));
    }
  }
  return clock(bestTs);
}

function tallyBackgroundGroup(lines: FoldGroupLines, entries?: readonly BackgroundFoldEntry[]) {
  const counts = new Map<BackgroundSummaryCategory, number>();
  const bump = (cat: BackgroundSummaryCategory, n = 1) => counts.set(cat, (counts.get(cat) ?? 0) + n);
  const addLine = (line: FoldGroupLines[number]) => {
    if (line.kind === "supervision") { bump(line.foldCategory); return 1; }
    if (line.kind === "background_fold") return addServerFoldCounts(line, counts);
    bump("internal_review");
    return 1;
  };
  let count = 0;
  if (entries) {
    for (const entry of entries) {
      if (entry.kind === "chat" || entry.kind === "server_fold") count += addLine(entry.line);
      else if (entry.kind === "feed") {
        bump(isInboxAutoForward(entry.item) ? "auto_forward" : entry.item.kind === "plan" || entry.item.kind === "task" ? "notice" : "auto_routed");
        count++;
      }
    }
  } else {
    for (const line of lines) count += addLine(line);
  }
  return { count, counts };
}

/** Total logical events/rounds represented by a unified background fold group. */
export function countBackgroundGroup(lines: FoldGroupLines, entries?: readonly BackgroundFoldEntry[]): number {
  return tallyBackgroundGroup(lines, entries).count;
}

/** One restrained summary phrase for a contiguous inline group of folded background rounds, server folds, reviews, and automated feed rows. */
export function summarizeBackgroundGroup(
  lines: FoldGroupLines,
  entries?: readonly BackgroundFoldEntry[],
): string {
  const { count, counts } = tallyBackgroundGroup(lines, entries);
  if (lines.some((line) => "live" in line && line.live)) return t("chat-lines.bg_group_running", { count });
  if (count === 1) {
    const only = CATEGORY_ORDER.find((cat) => counts.has(cat)) ?? "supervision";
    return t("chat-lines.bg_group_single", { kind: t(CATEGORY_KEY[only]) });
  }
  const breakdown = CATEGORY_ORDER
    .filter((cat) => counts.has(cat))
    .map((cat) => t("chat-lines.bg_group_part", { kind: t(CATEGORY_KEY[cat]), count: counts.get(cat)! }))
    .join(" · ");
  return t("chat-lines.bg_group_many", { count, breakdown });
}

/** One restrained summary for a consecutive run of completed internal card reviews. A single shared source names it;
 *  a mixed run stays a concise count. */
export function summarizeReviewGroup(lines: readonly InternalReviewLine[]): string {
  const reviews = lines
    .map((line) => parseInternalCardReview(line.seg.user))
    .filter((r): r is NonNullable<typeof r> => r !== null);
  const sources = distinctReviewSources(reviews);
  const count = lines.length;
  if (sources.length === 1) return t("chat-delegate.review_group_same", { count, source: sources[0]! });
  return t("chat-delegate.review_group_mixed", { count });
}

/** Summary for any inline fold group: pure card-review runs keep their specialized review summary; all other
 *  homogeneous or heterogeneous background runs summarize total count and category breakdown. */
export function summarizeFoldGroup(lines: FoldGroupLines, entries?: readonly BackgroundFoldEntry[]): string {
  const pureReviews = (!entries || entries.every((entry) => entry.kind === "chat" && entry.line.kind === "segment"))
    && lines.length > 0 && lines.every((line): line is InternalReviewLine => line.kind === "segment");
  if (pureReviews) return summarizeReviewGroup(lines);
  return summarizeBackgroundGroup(lines, entries);
}

/** Restrained inline fold bar for consecutive background rounds, server background folds, internal reviews, and coalesced automated activity; opens lazily in place to the real renderers. */
export const BackgroundFoldGroup = memo(function BackgroundFoldGroup({
  id, lines, entries, feedByLine, mid, sid, expandFold, expandBackgroundFold, expandBackgroundInnerFold, backgroundFoldCache, streamingFor, latestReplyId, dockTurnClock, liveLabel,
}: {
  id: string; lines: FoldGroupLines; entries?: readonly BackgroundFoldEntry[]; feedByLine?: ReadonlyMap<string, readonly FeedItem[]>;
  mid: string; sid: string; expandFold: (f: Item) => Promise<boolean | void>;
  expandBackgroundFold?: (f: Item, options?: { continueFrom?: number }) => Promise<ExpandedBackgroundFold | null>;
  expandBackgroundInnerFold?: (parentFoldId: string, innerFold: Item) => Promise<boolean>;
  backgroundFoldCache?: ReadonlyMap<string, ExpandedBackgroundFold>;
  streamingFor?: (line: ChatLine) => string | undefined; latestReplyId?: string; dockTurnClock?: boolean; liveLabel?: string;
}) {
  const { scope } = useChatContext();
  const stateKey = `${scope}bg-group:${id}`;
  const [open, setOpen] = useExpanded(stateKey);
  const bodyId = useId();
  const live = lines.some((line) => "live" in line && line.live);
  const itemIds = useMemo(() => lines.flatMap(lineItemIds), [lines]);
  // Guard reveal undo callbacks against unmount and scope/id ABA switches.
  const activeRef = useRef({ key: "", gen: 0 });
  useEffect(() => {
    const gen = activeRef.current.gen + 1;
    activeRef.current = { key: stateKey, gen };
    return () => { activeRef.current = { key: "", gen: gen + 1 }; };
  }, [stateKey]);
  useReveal(scope, itemIds, () => {
    if (open) return;
    const { key, gen } = activeRef.current;
    if (key !== stateKey) return;
    setOpen(true);
    return () => { if (activeRef.current.key === key && activeRef.current.gen === gen) setOpen(false); };
  });
  const count = useMemo(() => countBackgroundGroup(lines, entries), [lines, entries]);
  const summary = useMemo(() => summarizeFoldGroup(lines, entries), [lines, entries]);
  const timeLabel = useMemo(() => latestGroupTime(lines, feedByLine, entries), [lines, feedByLine, entries]);
  const renderFeed = (item: FeedItem, attrs: Record<string, string>) => (
    <div key={item.id} className="flex min-w-0 flex-col" {...attrs}>
      <FeedLineView item={item} simplified />
    </div>
  );
  const renderServerFold = (sf: ServerBackgroundFoldLine) => (
    <Suspense key={sf.id} fallback={null}>
      <LazyServerFoldExpanded
        line={sf}
        cached={backgroundFoldCache?.get(sf.id)}
        mid={mid}
        sid={sid}
        expandBackgroundFold={expandBackgroundFold}
        expandFold={(inner) => (expandBackgroundInnerFold ? expandBackgroundInnerFold(sf.id, inner) : expandFold(inner))}
      />
    </Suspense>
  );
  const renderLine = (line: ChatLine) => {
    if (line.kind === "background_fold") return renderServerFold(line);
    return (
      <div key={line.id} className="flex min-w-0 flex-col gap-2" data-background-fold-item={line.id}>
        <ChatLineView line={line} mid={mid} sid={sid} streaming={streamingFor?.(line)} expandFold={expandFold} assistant latestReplyId={latestReplyId}
          dockTurnClock={("live" in line && line.live && dockTurnClock) || undefined} liveLabel={("live" in line && line.live && liveLabel) || undefined} />
        {feedByLine?.get(line.id)?.map((item) => renderFeed(item, { "data-activity-feed": item.kind }))}
      </div>
    );
  };
  return (
    <section className="flex min-w-0 flex-col" data-background-fold-group={id} data-background-fold-count={count} data-background-fold-live={live ? "true" : "false"} data-background-fold-state={open ? "expanded" : "collapsed"}>
      <DisclosureHeader open={open} onToggle={() => setOpen((o) => !o)} chevron="end" chevronSize={14} controls={open ? bodyId : undefined} testId="background-fold-toggle"
        className="touch-hit flex w-full min-w-0 items-center gap-2 rounded-control py-1 text-[length:var(--chat-secondary)] text-ink-3 transition-colors hover:text-ink-2 focus-visible:outline-2 focus-visible:outline-accent motion-reduce:transition-none pointer-coarse:min-h-11">
        {live && <StatusMark state="working" size="sm" label={false} />}
        <span className="min-w-0 flex-1 truncate">{summary}</span>
        {timeLabel && <span className="ml-auto shrink-0 tabular-nums text-ink-3">{timeLabel}</span>}
      </DisclosureHeader>
      <DisclosureBody open={open} lazy id={bodyId} className="mt-1 flex min-w-0 flex-col border-l-2 border-tool-rail pl-2">
        <div className="flex min-w-0 flex-col gap-1.5" data-background-fold-body>
          {entries
            ? entries.map((entry) => {
              if (entry.kind === "chat") return renderLine(entry.line);
              if (entry.kind === "server_fold") return renderServerFold(entry.line);
              if (entry.kind === "feed") return renderFeed(entry.item, { "data-background-fold-item": entry.id, "data-background-fold-feed": entry.item.kind });
              return (
                <div key={entry.id} className="min-w-0" data-background-fold-section={entry.id}>
                  {entry.divider}
                </div>
              );
            })
            : lines.map(renderLine)}
        </div>
      </DisclosureBody>
    </section>
  );
});
