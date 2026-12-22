import { useEffect, useMemo, useRef, useState } from "react";
import { api, ApiError, credentialOwner, errorText, getToken } from "../../lib/api";
import { buildTaskIndex } from "../../lib/tasks";
import { chatLines, mergeItems, segments } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { lineItemIds } from "../../lib/chat-search";
import { activityOf } from "../../lib/format";
import { relayNeedsAttention } from "../../lib/background-fold";
import type { ActivePendingSignals } from "../../lib/main-chat-fold";
import { loadFeed, loadedFrom, retainFeedConversation, useEarlierFeed, useFeed, type FeedItem } from "../../lib/feed";
import { chosenManager, confirmedDefaultManager, messageManager, stampedHeaders, useChosenManager, useConfirmedDefault } from "../../lib/manager-choice";
import { splitBackgroundActivity } from "../../lib/quiet-activity";
import { isResumed } from "../../lib/reconnect";
import { href, onLinkClick } from "../../lib/router";
import { acceptBackgroundSeen, compareISO, mainSeenForSession } from "../../lib/background-seen";
import { getSession, getState, onHubEvent, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NO_WORKFLOW_CALLS } from "../../lib/workflow-reads";
import type { AssistantNotificationsResponse, BackgroundSeen } from "../../lib/notifications-timeline";
import { t } from "../../i18n";
import { Button, Dialog, Loading, toast } from "../../ui/atoms";
import { CardConversation } from "../../ui/AssistantCard";
import { Icon } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { FeedLineView } from "../assistant/Tasks";
import { HeldPushesEntry } from "../assistant/HeldPushes";
import {
  BACKGROUND_MARK_SEEN,
  BACKGROUND_OPEN_ROUTINES,
  projectBackgroundActivity,
} from "./background-activity-placements";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { ChatLineView } from "./Lines";
import { openFoldRange } from "./expanded";
import { revealItem } from "./search-reveal";
import { useTranscript } from "./useTranscript";

const NO_FEED: FeedItem[] = [];
const NO_SUBAGENTS: never[] = [];

function roundTimestamp(line: { start?: string; lines: { kind: string; seg?: { answer?: { ts?: string }; end?: string; user?: { ts?: string }; start?: string }; item?: { ts?: string } }[] }, feed: readonly FeedItem[]): string | undefined {
  let best: string | undefined = line.start;
  const consider = (ts?: string) => {
    if (ts && (!best || compareISO(ts, best) > 0)) best = ts;
  };
  for (const child of line.lines) {
    if (child.kind === "segment" && child.seg) {
      consider(child.seg.answer?.ts);
      consider(child.seg.end);
      consider(child.seg.user?.ts);
      consider(child.seg.start);
    } else if (child.item?.ts) {
      consider(child.item.ts);
    }
  }
  for (const item of feed) consider(item.at);
  return best;
}

/** The same read-only full quiet-round renderer from either entry. Opening marks nothing seen; the owner advances the
 *  per-conversation watermark explicitly with "Mark seen" when detached background routing is enabled (#24004). */
export default function BackgroundActivity({ open, onClose, mid, sid, updatedAt, rev, live = false, collaborationRoles = false, focusTarget = null, seedItems, seedHistory, seedHasMore }: {
  open: boolean;
  onClose: () => void;
  mid: string;
  sid: string;
  updatedAt?: string;
  rev?: number;
  live?: boolean;
  collaborationRoles?: boolean;
  focusTarget?: { itemId: string; fold?: Item; nonce: number } | null;
  seedItems?: Item[];
  seedHistory?: string;
  seedHasMore?: boolean;
}) {
  return (
    <Dialog open={open} onClose={onClose} title={t("chat-chatview.background_activity")} width={760}>
      {open && <ActivityBody key={`${mid}/${sid}`} mid={mid} sid={sid} updatedAt={updatedAt} rev={rev} live={live} collaborationRoles={collaborationRoles} focusTarget={focusTarget} seedItems={seedItems} seedHistory={seedHistory} seedHasMore={seedHasMore} onClose={onClose} />}
    </Dialog>
  );
}

function ActivityBody({ mid, sid, updatedAt, rev, live, collaborationRoles, focusTarget, seedItems, seedHistory, seedHasMore, onClose }: { mid: string; sid: string; updatedAt?: string; rev?: number; live: boolean; collaborationRoles: boolean; focusTarget: { itemId: string; fold?: Item; nonce: number } | null; seedItems?: Item[]; seedHistory?: string; seedHasMore?: boolean; onClose: () => void }) {
  const tr = useTranscript(mid, sid, { assistant: true, updatedAt, rev, readOnly: true, skipCacheSave: true });
  const detachBackground = useStore((s) => sid === s.assistant?.main && s.assistant.main_background_to_notifications === true);
  // Only merge contiguous parent-seeded items when seeking a detached focus hit so default-off and manual drawer
  // opens preserve independent loading, feed bounds, and pagination cursors (Carbon P1-1).
  const { mergedTranscript, seedExhaustedEarlier } = useMemo(() => {
    if (!detachBackground || !focusTarget || !seedItems?.length) {
      return { mergedTranscript: tr.items, seedExhaustedEarlier: false };
    }
    if (tr.history && seedHistory && tr.history !== seedHistory) {
      return { mergedTranscript: tr.items, seedExhaustedEarlier: false };
    }
    const trMinSeq = tr.items[0]?.seq;
    const itemEndSeq = (it: Item) => Math.max(it.seq ?? 0, it.fold?.through_seq ?? 0);
    const trMaxSeq = tr.items.reduce((m, it) => Math.max(m, itemEndSeq(it)), 0);
    const seedMinSeq = seedItems[0]?.seq ?? 0;
    const seedMaxSeq = seedItems.reduce((m, it) => Math.max(m, itemEndSeq(it)), 0);
    // Reject disjoint windows in BOTH directions so an older cached drawer never merges a newer seed across a gap (R9-20).
    if (trMinSeq !== undefined && (seedMaxSeq < trMinSeq - 1 || seedMinSeq > trMaxSeq + 1)) {
      return { mergedTranscript: tr.items, seedExhaustedEarlier: false };
    }
    const merged = mergeItems(tr.items, seedItems);
    const seedExtendsEarlier = trMinSeq === undefined || seedMinSeq < trMinSeq;
    return {
      mergedTranscript: merged,
      seedExhaustedEarlier: seedExtendsEarlier && seedHasMore === false,
    };
  }, [detachBackground, focusTarget, seedItems, seedHistory, seedHasMore, tr.items, tr.history]);
  const feed = useFeed((s) => s.feeds[sid] ?? NO_FEED);
  const assistantPlans = useFeed((s) => s.plans);
  const assistantTodos = useStore((s) => s.todos);
  const interactions = useStore((s) => s.interactions);
  const session = useStore(() => getSession(mid, sid));
  const sessionState = session ? activityOf(session) : "unknown";
  const lastSeg = useMemo(() => segments(mergedTranscript).at(-1), [mergedTranscript]);
  const turnFailure = Boolean(session?.failure_reason || session?.turn_error || lastSeg?.cut);
  const needsYou = sessionState === "needs_you" || (session?.pending_interactions ?? 0) > 0 ||
    interactions.some((ix) => ix.machine_id === mid && ix.session_id === sid);
  const statusUnknown = sessionState === "unknown" && !turnFailure;
  const activePending = useMemo<ActivePendingSignals | undefined>(() => {
    let activeToolUseIds: Set<string> | undefined;
    let activeInteractionIds: Set<string> | undefined;
    for (const ix of interactions) {
      (activeInteractionIds ??= new Set()).add(ix.id);
      if (ix.tool_use_id) (activeToolUseIds ??= new Set()).add(ix.tool_use_id);
    }
    let activePlanIds: Set<string> | undefined;
    for (const plan of Object.values(assistantPlans)) {
      if (plan.conversation === sid && plan.state === "open") {
        (activePlanIds ??= new Set()).add(plan.id);
      }
    }
    if (!activeToolUseIds && !activeInteractionIds && !activePlanIds) return undefined;
    return { activeToolUseIds, activeInteractionIds, activePlanIds };
  }, [interactions, assistantPlans, sid]);
  const latestReplyNeedsAttention = Boolean(turnFailure || relayNeedsAttention(session));
  const pushGrading = useStore((s) => s.pushGrading);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const drawerPlacement = useMemo(
    () => projectBackgroundActivity(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const storedMainSeenAt = useStore((s) => mainSeenForSession(s.assistant?.background_seen, sid));
  const [markingSeen, setMarkingSeen] = useState(false);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const chosen = useChosenManager();
  const confirmedDefault = useConfirmedDefault();
  const assistantManager = useStore((s) => s.assistant?.manager);
  const activeTarget = chosen ?? (confirmedDefault || assistantManager || undefined);
  const resolveTargetManager = () => chosenManager() ?? (confirmedDefaultManager() || getState().assistant?.manager || undefined);

  useEffect(() => {
    if (!detachBackground || readOnlySession) return;
    let seq = 0;
    const syncSeen = () => {
      const mine = ++seq;
      const target = resolveTargetManager();
      const token = getToken();
      const owner = credentialOwner();
      const stillCurrent = () => alive.current && mine === seq && credentialOwner() === owner && resolveTargetManager() === target;
      void api<AssistantNotificationsResponse>("/assistant/notifications?limit=1", {
        token,
        tokenOwner: owner,
        headers: stampedHeaders(target),
        skipManagerSelection: !target,
        isAuthContextCurrent: stillCurrent,
      }).then((reply) => {
        if (credentialOwner() !== owner || !target) return;
        acceptBackgroundSeen(target, reply.background_seen);
      }, () => {
        // Older hubs without /assistant/notifications degrade silently.
      });
    };
    // Initial sync picks up cross-device "Mark seen" updates that happened while the drawer was closed.
    syncSeen();
    const offNotif = onHubEvent("assistant_notifications", (msg) => {
      const target = resolveTargetManager();
      if (target && messageManager(msg) !== target) return;
      syncSeen();
    });
    const offHello = onHubEvent("hello", (msg) => { if (!isResumed(msg)) syncSeen(); });
    return () => {
      seq++;
      offNotif();
      offHello();
    };
  }, [detachBackground, readOnlySession, activeTarget, confirmedDefault]);

  useEffect(() => {
    const release = retainFeedConversation(sid);
    void loadFeed(sid);
    return release;
  }, [sid]);
  const oldest = useMemo(() => loadedFrom(mergedTranscript), [mergedTranscript]);
  useEarlierFeed(tr.firstRead ? sid : undefined, oldest);
  const activity = useMemo(
    () => splitBackgroundActivity(
      chatLines(mergedTranscript, {
        background: true, main: true, pushGrading, detachBackground,
        revealDetachedInputs: detachBackground, live, needsYou, statusUnknown, activePending, latestReplyNeedsAttention, collaborationRoles,
      }),
      feed,
      tr.hasMore ? oldest : undefined,
      { plans: assistantPlans, todos: assistantTodos },
    ).activity,
    [mergedTranscript, tr.hasMore, oldest, feed, live, needsYou, statusUnknown, activePending, latestReplyNeedsAttention, pushGrading, detachBackground, collaborationRoles, assistantPlans, assistantTodos],
  );
  const roundTimes = useMemo(
    () => activity.map(({ line, feed: items }) => ({ id: line.id, ts: roundTimestamp(line, items) })),
    [activity],
  );
  const latestActivityTs = useMemo(() => {
    let best: string | undefined;
    for (const entry of roundTimes) {
      if (entry.ts && (!best || compareISO(entry.ts, best) > 0)) best = entry.ts;
    }
    return best;
  }, [roundTimes]);
  const unseenIds = useMemo(() => {
    if (!detachBackground) return new Set<string>();
    const out = new Set<string>();
    for (const entry of roundTimes) {
      if (entry.ts && compareISO(entry.ts, storedMainSeenAt) > 0) out.add(entry.id);
    }
    return out;
  }, [detachBackground, roundTimes, storedMainSeenAt]);

  const markSeen = async () => {
    if (!latestActivityTs) return;
    const observedAt = latestActivityTs;
    const target = resolveTargetManager();
    const token = getToken();
    const owner = credentialOwner();
    const stillCurrent = () => alive.current && credentialOwner() === owner && resolveTargetManager() === target;
    setMarkingSeen(true);
    try {
      const reply = await api<{ background_seen?: BackgroundSeen }>("/assistant/notifications/seen", {
        method: "POST",
        token,
        tokenOwner: owner,
        headers: stampedHeaders(target),
        skipManagerSelection: !target,
        isAuthContextCurrent: stillCurrent,
        json: { surface: "main", session_id: sid, observed_at: observedAt },
      });
      if (credentialOwner() !== owner) return;
      if (target && reply?.background_seen) acceptBackgroundSeen(target, reply.background_seen);
    } catch (e) {
      // Older hubs without /notifications/seen degrade silently; surface real write/validation errors.
      if (!(e instanceof ApiError && (e.status === 404 || e.status === 405)) && stillCurrent()) {
        toast(errorText(e), "error");
      }
    } finally {
      if (alive.current) setMarkingSeen(false);
    }
  };

  const bodyRef = useRef<HTMLDivElement>(null);
  const tasks = useMemo(() => buildTaskIndex(mergedTranscript), [mergedTranscript]);
  const ctx = useMemo<ChatContextValue>(() => ({ tasks, subagents: NO_SUBAGENTS, scope: `${mid}/${sid}:background:`, workflowCalls: NO_WORKFLOW_CALLS, collaborationRoles }), [tasks, mid, sid, collaborationRoles]);
  const focusedRoundId = useMemo(() => {
    if (!focusTarget?.itemId) return undefined;
    return activity.find((entry) => lineItemIds(entry.line).includes(focusTarget.itemId))?.line.id;
  }, [activity, focusTarget?.itemId]);
  const expandedSeekRef = useRef<string>("");
  const pagedSeekRef = useRef<{ nonce: number; pages: number }>({ nonce: -1, pages: 0 });
  const landedNonceRef = useRef<number>(-1);
  useEffect(() => {
    if (!focusTarget?.itemId || focusedRoundId || landedNonceRef.current === focusTarget.nonce) return;
    if (focusTarget.fold?.fold) {
      openFoldRange(ctx.scope, focusTarget.fold.seq, focusTarget.fold.fold.through_seq);
      const expandKey = `${focusTarget.nonce}:${focusTarget.fold.id}`;
      const hasCollapsedFold = mergedTranscript.some((it) => it.id === focusTarget.fold!.id && Boolean(it.fold));
      if (hasCollapsedFold && expandedSeekRef.current !== expandKey) {
        expandedSeekRef.current = expandKey;
        void Promise.resolve(tr.expandFold(focusTarget.fold)).catch(() => {
          if (expandedSeekRef.current === expandKey) expandedSeekRef.current = "";
        });
        return;
      }
    }
    if (tr.firstRead && !tr.loading && tr.hasMore && !seedExhaustedEarlier && !tr.loadingEarlier) {
      if (pagedSeekRef.current.nonce !== focusTarget.nonce) {
        pagedSeekRef.current = { nonce: focusTarget.nonce, pages: 0 };
      }
      if (pagedSeekRef.current.pages < 8) {
        pagedSeekRef.current.pages += 1;
        void Promise.resolve(tr.loadEarlier()).catch(() => {});
      }
    }
  }, [ctx.scope, focusTarget, focusedRoundId, mergedTranscript, seedExhaustedEarlier, tr.expandFold, tr.firstRead, tr.hasMore, tr.loadEarlier, tr.loading, tr.loadingEarlier]);
  useEffect(() => {
    if (!focusTarget?.itemId || !focusedRoundId || landedNonceRef.current === focusTarget.nonce) return;
    const stopReveal = revealItem(ctx.scope, focusTarget.itemId);
    const frame = requestAnimationFrame(() => {
      const root = bodyRef.current;
      if (!root) return;
      const esc = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape : (s: string) => s;
      const exact = root.querySelector<HTMLElement>(`[data-items~="${esc(focusTarget.itemId)}"]`);
      const target = exact ?? root.querySelector<HTMLElement>(`[data-background-round="${esc(focusedRoundId)}"]`);
      if (target) {
        landedNonceRef.current = focusTarget.nonce;
        target.scrollIntoView?.({ block: "center", behavior: "auto" });
      }
    });
    return () => {
      cancelAnimationFrame(frame);
      stopReveal();
    };
  }, [ctx.scope, focusTarget?.itemId, focusTarget?.nonce, focusedRoundId]);
  return (
    <div ref={bodyRef} className="flex flex-col gap-4" data-background-activity>
      <div className="flex flex-wrap items-center gap-2">
        <HeldPushesEntry className="inline-flex h-8 shrink-0 items-center gap-2 rounded-full bg-field px-3 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink" />
        {detachBackground && drawerPlacement.showOpenRoutines && (
          <a
            data-background-routines-link
            data-ui-placement={BACKGROUND_OPEN_ROUTINES}
            href={href({ name: "routines" })}
            onClick={(e) => { onLinkClick(e, { name: "routines" }); onClose(); }}
            className="inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full bg-field px-3 text-label font-medium text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          >
            <Icon name="clock" size={13} stroke={2.1} className="shrink-0" />
            <span>{t("chat-background.open_routines")}</span>
          </a>
        )}
        {detachBackground && !readOnlySession && unseenIds.size > 0 && drawerPlacement.showMarkSeen && (
          <Button
            tone="secondary"
            size="sm"
            disabled={markingSeen}
            data-ui-placement={BACKGROUND_MARK_SEEN}
            onClick={() => void markSeen()}
            testId="background-mark-seen"
            className="ml-auto"
          >
            {t("chat-background.mark_seen", { count: unseenIds.size })}
          </Button>
        )}
      </div>
      {tr.loading && !activity.length && <div className="flex justify-center py-10"><Loading /></div>}
      {tr.error && !tr.items.length && <div className="flex flex-col items-center gap-3 py-8 text-center"><p className="text-meta text-ink-2">{tr.error}</p><Button icon="retry" onClick={tr.reload}>{t("chat-chatview.retry")}</Button></div>}
      {!tr.loading && !activity.length && !tr.error && <p className="py-8 text-center text-meta text-ink-3">{t("chat-background.background_empty")}</p>}
      <ChatContext.Provider value={ctx}>
        <CardConversation.Provider value={sid}>
          {activity.map(({ line, feed: items }) => (
            <section
              key={line.id}
              className={focusedRoundId === line.id ? "flex min-w-0 flex-col gap-3 rounded-card ring-1 ring-accent/40 p-1" : "flex min-w-0 flex-col gap-3"}
              data-background-round={line.id}
              data-focused-round={focusedRoundId === line.id ? "true" : undefined}
              data-unseen-round={unseenIds.has(line.id) ? "true" : undefined}
            >
              {unseenIds.has(line.id) && (
                <div className="flex items-center gap-1.5 text-submeta font-medium text-accent-ink">
                  <span className="h-1.5 w-1.5 rounded-full bg-accent" aria-hidden />
                  <span>{t("chat-background.unseen_badge")}</span>
                </div>
              )}
              <ChatLineView line={line} mid={mid} sid={sid} expandFold={tr.expandFold} assistant />
              {items.map((item) => <div key={item.id} data-activity-feed={item.kind}><FeedLineView item={item} simplified /></div>)}
            </section>
          ))}
        </CardConversation.Provider>
      </ChatContext.Provider>
      {tr.hasMore && (!seedExhaustedEarlier && <Button tone="quiet" disabled={tr.loadingEarlier} onClick={() => void tr.loadEarlier({ waitForRetry: true })}>{t(tr.loadingEarlier ? "chat-chatview.loading_earlier" : "chat-background.background_load_earlier")}</Button>)}
    </div>
  );
}
