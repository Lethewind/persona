import { useEffect, useRef } from "react";
import { Icon } from "../../ui/icons";
import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { FRESH_SESSION_EVENT, type FreshSessionChange } from "../../lib/compaction";
import { sameManager } from "../../lib/manager-choice";
import { conversationSwitchState, type FreshSessionBoundary } from "../../lib/conversation-switch";
import type { DisplayLine } from "../../lib/feed";
import { listenSession } from "../../lib/store";
import type { ChatLine } from "../../lib/turns";

const retryDelays = [2_000, 4_000, 8_000, 16_000] as const;

type SectionBoundary = { ordinal: number; afterSeq: number; startedAt?: number; kind: FreshSessionBoundary["kind"] };
export type AutoFreshSection = SectionBoundary & {
  scope: string;
  boundaries: SectionBoundary[];
  manual?: SectionBoundary;
  pending: boolean;
  insertDivider: typeof insertDivider;
};

function SectionDivider({ ordinal, kind, pending }: SectionBoundary & { pending: boolean }) {
  const label = pending ? t("assistant-assistantchat.segment_starting")
    : kind === "auto" ? t("assistant-assistantchat.fresh_section_notice", { number: ordinal })
    : kind === "none" ? t("assistant-assistantchat.segment_fresh")
    : t("assistant-assistantchat.segment_continued");
  return (
    <div role="separator" aria-label={label} className="flex min-w-0 items-center gap-3 py-1 text-label text-ink-2" data-auto-fresh-section>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
      <span className="min-w-0 text-center">{label}</span>
      <span aria-hidden className="h-px min-w-4 flex-1 bg-line-strong" />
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

// On a partial page, wait until it reaches the boundary or starts with the first possible item after it.
// Keep the divider at the end while the new section is empty. Insert before grouping so folds respect the boundary.
function insertDivider(lines: DisplayLine[], oldestSeq: number, section: AutoFreshSection, collapsed = false): DisplayLine[] {
  const start = collapsed && section.manual ? section.boundaries.indexOf(section.manual) : 0;
  const visible = section.boundaries.slice(start).filter((b) => oldestSeq <= b.afterSeq + 1);
  if (!visible.length) return lines;
  const result: DisplayLine[] = [];
  let next = 0;
  const insertThrough = (seq: number, feedTime = 0) => {
    while (next < visible.length && (visible[next].afterSeq < seq || (visible[next].startedAt ?? Infinity) <= feedTime)) {
      const boundary = visible[next++];
      const id = `fresh-section:${boundary.ordinal}`;
      result.push({ kind: "auto_section", id, divider: <SectionDivider key={id} {...boundary}
        pending={section.pending && boundary === section.manual} /> });
    }
  };
  for (const row of lines) {
    if (row.kind === "chat") insertThrough(firstLineSeq(row.line));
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

export function watchAutoFreshSegment({ mid, sid, manager, scope, tail }: {
  mid: string; sid: string; manager?: string; scope: string; tail?: () => number;
}, signal: AbortSignal, set: (section?: AutoFreshSection) => void) {
  if (signal.aborted) return;
  let request: AbortController | undefined;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let confirmed: SectionBoundary[] = [];
  let local: { change: FreshSessionChange; boundary: SectionBoundary } | undefined;
  const publish = () => {
    const boundaries = local ? [...confirmed, local.boundary] : confirmed;
    const last = boundaries.at(-1);
    set(last && { ...last, scope, boundaries, manual: boundaries.findLast((b) => b.kind !== "auto"),
      pending: local?.change.phase === "starting", insertDivider });
  };
  const read = async (requestSignal: AbortSignal, attempt: number) => {
    try {
      const state = await conversationSwitchState({ session_id: sid, machine_id: mid }, requestSignal, manager);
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
  const refresh = () => {
    request?.abort();
    clearTimeout(retry);
    request = new AbortController();
    void read(request.signal, 0);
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
    reconnected: refresh,
  });
  signal.addEventListener("abort", () => {
    request?.abort();
    clearTimeout(retry);
    window.removeEventListener(FRESH_SESSION_EVENT, changeSession);
    unlisten();
  }, { once: true });
  refresh();
}

export function AutoFreshSegmentNotice({ mid, sid, manager, scope, history, tailSeq, onSection, expanded, onToggleExpanded }: {
  mid: string; sid: string; manager?: string; scope: string; history?: string; tailSeq: number;
  onSection: (section?: AutoFreshSection) => void;
  expanded?: boolean;
  onToggleExpanded: () => void;
}) {
  const tail = useRef(tailSeq);
  tail.current = tailSeq;
  useEffect(() => {
    const controller = new AbortController();
    watchAutoFreshSegment({ mid, sid, manager, scope, tail: () => tail.current }, controller.signal, onSection);
    return () => controller.abort();
  }, [mid, sid, manager, scope, history, onSection]);
  if (expanded === undefined) return null;
  return (
    <button type="button" aria-expanded={expanded} onClick={onToggleExpanded}
      className="flex min-h-11 w-full items-center gap-2 rounded-control bg-inset px-3 py-2 text-sm text-ink-2 hover:text-ink">
      <Icon name={expanded ? "chevron" : "chevronRight"} size={16} />
      {t("assistant-assistantchat.segment_earlier")}
    </button>
  );
}
