import { useEffect, useRef } from "react";
import { createPortal } from "react-dom";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { FRESH_SESSION_EVENT, type FreshSessionChange } from "../../lib/compaction";
import { sameManager } from "../../lib/manager-choice";
import { conversationSwitchState, sharedConversationSwitchState, type FreshSessionBoundary } from "../../lib/conversation-switch";
import type { DisplayLine } from "../../lib/feed";
import { listenSession } from "../../lib/store";
import type { ChatLine } from "../../lib/turns";

const retryDelays = [2_000, 4_000, 8_000, 16_000] as const;

type SectionBoundary = { ordinal: number; afterSeq: number; startedAt?: number; kind: FreshSessionBoundary["kind"] };
export type AutoFreshSection = SectionBoundary & {
  scope: string;
  boundaries: SectionBoundary[];
  manual?: SectionBoundary;
  manualBoundaryKey?: string;
  pending: boolean;
  insertDivider: typeof insertDivider;
  shouldShowCollapseEarlierPill: typeof shouldShowCollapseEarlierPill;
};

function sectionBoundaryId(boundary: Pick<SectionBoundary, "ordinal">): string {
  return `fresh-section:${boundary.ordinal}`;
}

function SectionDivider({ ordinal, kind, pending, isManual, onCollapse }: SectionBoundary & {
  pending: boolean;
  isManual?: boolean;
  onCollapse?: () => void;
}) {
  const label = pending ? t("assistant-assistantchat.segment_starting")
    : kind === "auto" ? t("assistant-assistantchat.fresh_section_notice", { number: ordinal })
    : kind === "none" ? t("assistant-assistantchat.segment_fresh")
    : t("assistant-assistantchat.segment_continued");
  if (!onCollapse) {
    return (
      <div
        role="separator"
        aria-label={label}
        className="flex min-w-0 items-center gap-3 py-1 text-label text-ink-2"
        data-auto-fresh-section
        data-section-kind={kind}
        data-manual-boundary={isManual ? "true" : undefined}
      >
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
        <span className="min-w-0 text-center">{label}</span>
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      </div>
    );
  }
  return (
    <div className="flex min-w-0 items-center gap-2 py-1" data-manual-boundary-row>
      <span aria-hidden className="h-px min-w-3 flex-1 bg-line-strong" />
      <div
        role="separator"
        aria-label={label}
        className="min-w-0 text-center text-label leading-snug text-ink-2"
        data-auto-fresh-section
        data-section-kind={kind}
        data-manual-boundary="true"
      >
        {label}
      </div>
      <button
        type="button"
        onClick={onCollapse}
        data-collapse-earlier-divider
        aria-label={t("assistant-assistantchat.segment_collapse_earlier")}
        className="touch-hit inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-control px-2 py-1 text-label leading-none font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 hover:bg-hover hover:text-ink focus-visible:ring-2 focus-visible:ring-ink focus-visible:outline-none"
      >
        <Icon name="chevron-up" size={14} className="shrink-0" />
        <span>{t("assistant-assistantchat.segment_collapse")}</span>
      </button>
      <span aria-hidden className="h-px min-w-3 flex-1 bg-line-strong" />
    </div>
  );
}

function firstLineSeq(line: ChatLine): number {
  if (line.kind === "supervision") return line.lines.length ? firstLineSeq(line.lines[0]!) : Infinity;
  if (line.kind === "recaps") return line.items[0]?.seq ?? Infinity;
  if (line.kind !== "segment") return line.item.seq;
  const first = line.seg.steps[0];
  const stepSeq = first?.kind === "tool" ? first.use.seq : first?.item.seq;
  return Math.min(line.seg.user?.rawInput?.[0]?.seq ?? Infinity, stepSeq ?? Infinity, line.seg.answer?.seq ?? Infinity);
}

/** The sequence before which a boundary must be inserted for this row. A server background fold is an opaque span:
 *  when an older hub merged rounds and `afterSeq` falls inside it, the divider goes before the whole placeholder.
 *  Collapsing earlier sessions must not drop that row (and the new section inside it) with `next === 0`. */
function dividerBeforeSeq(line: ChatLine): number {
  if (line.kind === "background_fold") {
    const through = line.item.fold?.through_seq;
    if (typeof through === "number" && Number.isSafeInteger(through) && through >= line.item.seq) return through;
  }
  return firstLineSeq(line);
}

// On a partial page, wait until it reaches the boundary or starts with the first possible item after it.
// Keep the divider at the end while the new section is empty. Insert before grouping so folds respect the boundary.
function insertDivider(
  lines: DisplayLine[],
  oldestSeq: number,
  section: AutoFreshSection,
  collapsed = false,
  onCollapse?: () => void,
): DisplayLine[] {
  const start = collapsed && section.manual ? section.boundaries.indexOf(section.manual) : 0;
  const visible = section.boundaries.slice(start).filter((b) => oldestSeq <= b.afterSeq + 1);
  if (!visible.length) return lines;
  const result: DisplayLine[] = [];
  let next = 0;
  const insertThrough = (seq: number, feedTime = 0) => {
    while (next < visible.length && (visible[next].afterSeq < seq || (visible[next].startedAt ?? Infinity) <= feedTime)) {
      const boundary = visible[next++];
      const id = sectionBoundaryId(boundary);
      const isManual = boundary === section.manual;
      result.push({
        kind: "auto_section",
        id,
        sectionKind: boundary.kind,
        divider: (
          <SectionDivider
            key={id}
            {...boundary}
            pending={section.pending && isManual}
            isManual={isManual}
            onCollapse={!collapsed && isManual ? onCollapse : undefined}
          />
        ),
      });
    }
  };
  for (const row of lines) {
    if (row.kind === "chat") insertThrough(dividerBeforeSeq(row.line));
    // Feed cards have a time but no sequence. Keep new cards visible before the first message.
    if (row.kind === "feed") insertThrough(0, Date.parse(row.item.at));
    if (!collapsed || next > 0) result.push(row);
  }
  insertThrough(Infinity);
  return result;
}

function validBoundary({ ordinal, afterSeq, kind }: SectionBoundary) {
  return Number.isSafeInteger(ordinal) && ordinal >= 2 && Number.isSafeInteger(afterSeq) && afterSeq >= 0 &&
    (kind === "auto" || kind === "reference" || kind === "summary" || kind === "none");
}

export function watchAutoFreshSegment({ mid, sid, manager, scope, history, tail }: {
  mid: string; sid: string; manager?: string; scope: string; history?: string; tail?: () => number;
}, signal: AbortSignal, set: (section?: AutoFreshSection) => void) {
  if (signal.aborted) return;
  let request: AbortController | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let confirmed: SectionBoundary[] = [];
  let local: { change: FreshSessionChange; boundary: SectionBoundary } | undefined;
  const publish = () => {
    const boundaries = local ? [...confirmed, local.boundary] : confirmed;
    const last = boundaries.at(-1);
    const manual = boundaries.findLast((b) => b.kind !== "auto");
    set(last && { ...last, scope, boundaries, manual,
      manualBoundaryKey: manual ? sectionBoundaryId(manual) : undefined,
      pending: local?.change.phase === "starting", insertDivider, shouldShowCollapseEarlierPill });
  };
  // the first read shares the other readers' (sharedConversationSwitchState); one after an event or a retry reads fresh
  const read = async (requestSignal: AbortSignal, attempt: number, shared = false) => {
    try {
      const session = { session_id: sid, machine_id: mid };
      const state = await (shared ? sharedConversationSwitchState(session, history, requestSignal, manager) : conversationSwitchState(session, requestSignal, manager));
      if (requestSignal.aborted) return;
      confirmed = state.enabled ? (state.fresh_sessions ?? []).map(({ ordinal, after_seq, kind, started_at }) =>
        ({ ordinal, afterSeq: after_seq, kind, startedAt: started_at ? Date.parse(started_at) : undefined })).filter(validBoundary) : [];
      // Older managers and retained batch receipts report only the last automatic boundary.
      const legacy = { ordinal: state.last_auto_fresh_segment ?? 0, afterSeq: state.last_auto_fresh_segment_after_seq ?? -1, kind: "auto" as const };
      if (state.enabled && validBoundary(legacy) && !confirmed.some((b) => b.ordinal === legacy.ordinal)) {
        confirmed.push(legacy);
        confirmed.sort((a, b) => a.ordinal - b.ordinal);
      }
      if (local && state.epoch > local.change.epoch && state.reference_carry) local = undefined;
      publish();
      if (!state.enabled || state.switch?.phase !== "active") return;
    } catch (error) {
      if (requestSignal.aborted) return;
      if (error instanceof ApiError && error.status < 500 && error.status !== 408 && error.status !== 429) {
        set(undefined);
        return;
      }
    }
    // The bridge can arrive before acceptance. A stalled switch or failed read shares the same retry limit.
    const delay = retryDelays[attempt];
    if (delay !== undefined) retry = setTimeout(() => void read(requestSignal, attempt + 1), delay);
  };
  const refresh = (shared = false) => {
    request?.abort();
    clearTimeout(retry);
    request = new AbortController();
    void read(request.signal, 0, shared);
  };
  // Fold synchronously on the click, even before activation or an empty history bridge.
  const changeSession = (event: Event) => {
    const change = (event as CustomEvent<FreshSessionChange>).detail;
    if (change.mid !== mid || change.sid !== sid || !sameManager(change.manager, manager)) return;
    if (change.phase === "starting") {
      local = { change, boundary: { kind: change.carry, ordinal: change.epoch + 1, afterSeq: tail?.() ?? 0, startedAt: Date.now() } };
    } else {
      if (local?.change.operation === change.operation) {
        if (change.phase === "failed") local = undefined;
        else local.change = change;
      }
      refresh();
    }
    publish();
  };
  window.addEventListener(FRESH_SESSION_EVENT, changeSession);
  const unlisten = listenSession(mid, sid, {
    items: (event) => {
      // An idle switch can keep the logical history token and start with no messages.
      if (event.history && event.items.length === 0 && event.from_seq !== undefined && event.from_seq === event.to_seq &&
        event.has_more === undefined && !event.fallback) refresh();
    },
    reconnected: () => refresh(),
  });
  signal.addEventListener("abort", () => {
    request?.abort();
    clearTimeout(retry);
    window.removeEventListener(FRESH_SESSION_EVENT, changeSession);
    unlisten();
  }, { once: true });
  refresh(true);
}

export interface EarlierCollapsePillCheck {
  /** Whether earlier sessions are currently expanded (`foldKey && !collapsed`). */
  expanded: boolean;
  /** Hide while in-chat search is open. */
  searchOpen?: boolean;
  /** Scroll container (`[data-chat-scroll]`). */
  scroller: HTMLElement | null;
  /** Top `AutoFreshSegmentNotice` button element, when queried externally. */
  topToggle?: HTMLElement | null;
  /** Active manual boundary divider element, when mounted in the DOM. */
  boundaryEl?: HTMLElement | null;
  /** Content-coordinate `[start, end]` of the manual boundary row from `VirtualTranscriptRows`. */
  boundaryRange?: { start: number; end: number };
  /** Row index of the active manual boundary in `transcriptRows`. */
  boundaryRowIndex?: number;
}

/** Show the floating collapse pill only while the reader is browsing earlier history:
 *  earlier sessions are expanded, the top notice button has scrolled above the viewport,
 *  and the active manual boundary divider sits strictly below the viewport. */
export function shouldShowCollapseEarlierPill({
  expanded,
  searchOpen = false,
  scroller,
  topToggle,
  boundaryEl,
  boundaryRange,
  boundaryRowIndex,
}: EarlierCollapsePillCheck): boolean {
  if (!expanded || searchOpen || !scroller) return false;
  const scrollerRect = scroller.getBoundingClientRect();
  const hasLayout = scrollerRect.height > 0;

  const toggle = topToggle ?? scroller.querySelector<HTMLElement>("[data-earlier-sessions-toggle]");
  if (toggle) {
    const toggleRect = toggle.getBoundingClientRect();
    if (hasLayout && toggleRect.height > 0) {
      if (toggleRect.bottom > scrollerRect.top + 1) return false;
    } else if (scroller.scrollTop <= 48) {
      return false;
    }
  } else if (scroller.scrollTop <= 48) {
    return false;
  }

  const divider = boundaryEl ?? scroller.querySelector<HTMLElement>('[data-manual-boundary="true"]');
  if (divider) {
    const dividerRect = divider.getBoundingClientRect();
    if (hasLayout && (dividerRect.height > 0 || dividerRect.top !== 0 || dividerRect.bottom !== 0)) {
      return dividerRect.top >= scrollerRect.bottom - 2;
    }
  }

  if (boundaryRange) {
    const viewHeight = scroller.clientHeight || scrollerRect.height;
    if (viewHeight > 0) {
      return boundaryRange.start >= scroller.scrollTop + viewHeight - 2;
    }
  }

  if (boundaryRowIndex !== undefined && boundaryRowIndex >= 0) {
    const mountedRows = [...scroller.querySelectorAll<HTMLElement>("[data-virtual-row][data-virtual-index]")];
    const visibleRows = hasLayout
      ? mountedRows.filter((row) => {
          const rect = row.getBoundingClientRect();
          return rect.bottom > scrollerRect.top + 1 && rect.top < scrollerRect.bottom - 1;
        })
      : mountedRows;
    if (visibleRows.length > 0) {
      let maxIndex = -1;
      for (const row of visibleRows) {
        const index = Number(row.dataset.virtualIndex);
        if (Number.isFinite(index) && index > maxIndex) maxIndex = index;
      }
      return maxIndex >= 0 && maxIndex < boundaryRowIndex;
    }
  }

  return false;
}

function CollapseEarlierPill({ onCollapse, topClass, stacked = false }: { onCollapse: () => void; topClass: string; stacked?: boolean }) {
  return (
    <div
      className={stacked
        ? "pointer-events-none flex max-w-full justify-center"
        : `pointer-events-none absolute inset-x-3 z-10 flex justify-center ${topClass}`}
      style={{ animation: "fade-up 150ms ease-out both" }}
    >
      <button
        type="button"
        onClick={onCollapse}
        data-collapse-earlier-pill
        className="touch-hit pointer-events-auto flex min-h-8 max-w-full cursor-pointer items-center gap-1.5 rounded-full border border-line bg-surface px-3 py-1.5 text-label leading-none font-medium whitespace-nowrap text-ink-2 shadow-raised transition-colors duration-150 hover:bg-hover hover:text-ink focus-visible:ring-2 focus-visible:ring-ink focus-visible:outline-none"
      >
        <Icon name="chevron-up" size={14} className="shrink-0" />
        <span className="truncate">{t("assistant-assistantchat.segment_collapse_earlier")}</span>
      </button>
    </div>
  );
}

export function AutoFreshSegmentNotice({
  mid,
  sid,
  manager,
  scope,
  history,
  tailSeq,
  onSection,
  expanded,
  onToggleExpanded,
  onCollapse,
  showFloatingCollapse = false,
  floatingCollapseTop = "top-3",
  stackedOverlay = false,
  overlayHost,
}: {
  mid: string; sid: string; manager?: string; scope: string; history?: string; tailSeq: number;
  onSection: (section?: AutoFreshSection) => void;
  expanded?: boolean;
  onToggleExpanded: () => void;
  onCollapse?: () => void;
  showFloatingCollapse?: boolean;
  floatingCollapseTop?: string;
  stackedOverlay?: boolean;
  overlayHost?: HTMLElement | null;
}) {
  const tail = useRef(tailSeq);
  tail.current = tailSeq;
  useEffect(() => {
    const controller = new AbortController();
    watchAutoFreshSegment({ mid, sid, manager, scope, history, tail: () => tail.current }, controller.signal, onSection);
    return () => controller.abort();
  }, [mid, sid, manager, scope, history, onSection]);
  if (expanded === undefined) return null;
  return (
    <>
      <button
        type="button"
        data-earlier-sessions-toggle
        aria-expanded={expanded}
        onClick={onToggleExpanded}
        className="flex min-h-11 w-full cursor-pointer items-center gap-2 rounded-control bg-inset px-3 py-2 text-left text-sm text-ink-2 transition-colors duration-150 hover:text-ink focus-visible:ring-2 focus-visible:ring-ink focus-visible:outline-none"
      >
        <Icon name={expanded ? "chevron" : "chevronRight"} size={16} className="shrink-0" />
        <span className="min-w-0 truncate">{t("assistant-assistantchat.segment_earlier")}</span>
        {expanded && (
          <span className="ml-auto shrink-0 whitespace-nowrap text-label text-ink-3">
            {t("assistant-assistantchat.segment_collapse")}
          </span>
        )}
      </button>
      {expanded && showFloatingCollapse && overlayHost && onCollapse
        ? createPortal(<CollapseEarlierPill onCollapse={onCollapse} topClass={floatingCollapseTop} stacked={stackedOverlay} />, overlayHost)
        : null}
    </>
  );
}
