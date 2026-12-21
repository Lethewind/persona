import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../i18n";
import { conversationRoute } from "../lib/conversation-page";
import { storeDraft } from "../lib/drafts";
import { mainConversationMachine } from "../lib/feed-cache";
import { addContext, newContext } from "../lib/links";
import { whenComposer } from "../lib/link-more";
import { openPanel } from "../lib/panel";
import { scrollBehavior } from "../ui/stream/motion";
import { navigate } from "../lib/router";
import { getState, useStore } from "../lib/store";
import { rewriteReviewMarkdownAssets } from "../sharing/review-assets";
import {
  createReviewInvite,
  getReviewShare,
  listReviewInvites,
  listReviewShares,
  markReviewShareSeen,
  revokeReviewInvite,
  revokeReviewShare,
  triggerReviewDigest,
  updateReviewCommentResolution,
  updateReviewShare,
  type ReviewAssetInfo,
  type ReviewCommentEvent,
  type ReviewExternalComment,
  type ReviewInviteSummary,
  type ReviewSnapshotDetail,
  type ReviewSnapshotSummary,
} from "../sharing/review-client";
import {
  effectiveCommentSectionLabel,
  ReviewCommentThreadCard,
} from "../sharing/ReviewCommentThreadCard";
import { refreshReviewsUnread, setReviewsUnreadCount, sumUnreadReviewComments } from "../sharing/review-unread";
import { ReviewInvites, reviewTime, type NewReviewInvite } from "../sharing/ReviewInvites";
import "../sharing/review-share.css";
import { fileName } from "../lib/files";
import { Button, cx, EASE, IconButton, Menu, PageLoading, Pill, pillClass, toast, useMenu, type MenuItem, type PillTone } from "../ui/atoms";
import { askConfirm } from "../ui/confirm";
import { Empty } from "../ui/Empty";
import { ErrorNotice } from "../ui/ErrorNotice";
import { Icon } from "../ui/icons";
import { ListError, ListLoading } from "../ui/ListError";
import { Markdown } from "../ui/Markdown";
import { SearchField } from "../ui/SearchField";
import "../ui/share-tokens.css";
import { TabPanel, Tabs } from "../ui/Tabs";
import { Segmented } from "./assistant/parts";

const lbl = (key: string, vars?: Record<string, string | number>) => t(`review-sharing.${key}`, vars);

const fmtTime = reviewTime;

type ListFilter = "all" | "open" | "unread" | "archived";
type DetailTab = "open" | "all" | "resolved" | "ledger" | "invites";

interface ThreadGroup {
  comment: ReviewExternalComment;
  replies: ReviewExternalComment[];
}

function buildThreadGroups(comments: readonly ReviewExternalComment[]): ThreadGroup[] {
  const byID = new Map<string, ReviewExternalComment>();
  for (const c of comments) byID.set(c.id, c);

  const rootOf = (c: ReviewExternalComment): string => {
    let cur: ReviewExternalComment | undefined = c;
    const seen = new Set<string>();
    while (cur?.parent_id && byID.has(cur.parent_id) && !seen.has(cur.id)) {
      seen.add(cur.id);
      cur = byID.get(cur.parent_id);
    }
    return cur?.id ?? c.id;
  };

  const roots: ThreadGroup[] = [];
  const rootMap = new Map<string, ThreadGroup>();
  for (const c of comments) {
    if (!c.parent_id || !byID.has(c.parent_id)) {
      const g: ThreadGroup = { comment: c, replies: [] };
      roots.push(g);
      rootMap.set(c.id, g);
    }
  }
  for (const c of comments) {
    if (c.parent_id && byID.has(c.parent_id)) {
      rootMap.get(rootOf(c))?.replies.push(c);
    }
  }
  return roots;
}

function groupSnapshotsByDocument(reviews: readonly ReviewSnapshotSummary[]) {
  const groups = new Map<string, { key: string; title: string; items: ReviewSnapshotSummary[] }>();
  for (const r of reviews) {
    const key = r.source_item_id?.trim() || r.title.trim() || r.id;
    const existing = groups.get(key);
    if (existing) {
      existing.items.push(r);
    } else {
      groups.set(key, { key, title: r.title, items: [r] });
    }
  }
  return Array.from(groups.values());
}

function snapshotTone(status: ReviewSnapshotSummary["status"]): PillTone | undefined {
  if (status === "active") return "green";
  if (status === "locked") return "orange";
  if (status === "revoked") return "red";
  return undefined;
}

export function ReviewsPage({
  selectedId,
  onToggleSidebar,
}: {
  selectedId?: string;
  onToggleSidebar: () => void;
}) {
  const assistant = useStore((s) => s.assistant);
  const [reviews, setReviews] = useState<ReviewSnapshotSummary[]>([]);
  const [listBusy, setListBusy] = useState(false);
  const [listError, setListError] = useState("");
  const [listFilter, setListFilter] = useState<ListFilter>("all");
  const [searchQuery, setSearchQuery] = useState("");

  const [detail, setDetail] = useState<{
    review: ReviewSnapshotDetail;
    assets: ReviewAssetInfo[];
    comments: ReviewExternalComment[];
    events: ReviewCommentEvent[];
    invites: ReviewInviteSummary[];
    sectionTitles: Record<string, string>;
  } | null>(null);
  const [detailBusy, setDetailBusy] = useState(false);
  const [detailError, setDetailError] = useState("");
  const [tab, setTab] = useState<DetailTab>("open");
  const [sectionFilter, setSectionFilter] = useState<string | null>(null);
  const [highlightCommentId, setHighlightCommentId] = useState<string | null>(null);

  const [baseURLInputs, setBaseURLInputs] = useState<Record<string, string>>({});
  const [digestBusy, setDigestBusy] = useState(false);
  const [handoffAllBusy, setHandoffAllBusy] = useState(false);

  const tabsID = useId();
  const moreMenu = useMenu();
  const docPreviewRef = useRef<HTMLDivElement | null>(null);
  const detailReqRef = useRef(0);
  const selectedIdRef = useRef(selectedId);
  selectedIdRef.current = selectedId;
  const detailRef = useRef(detail);
  detailRef.current = detail;

  const loadList = useCallback(async () => {
    setListBusy(true);
    setListError("");
    try {
      const res = await listReviewShares();
      const list = res.reviews ?? [];
      setReviews(list);
      setReviewsUnreadCount(sumUnreadReviewComments(list));
    } catch {
      setListError(lbl("error"));
    } finally {
      setListBusy(false);
    }
  }, []);

  const loadDetail = useCallback(async (id: string) => {
    const reqId = ++detailReqRef.current;
    setDetail(null);
    setDetailBusy(true);
    setDetailError("");
    setSectionFilter(null);
    setHighlightCommentId(null);
    try {
      const res = await getReviewShare(id);
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      const invites = Array.isArray(res.invites)
        ? res.invites
        : (await listReviewInvites(id).catch(() => ({ invites: [] }))).invites ?? [];
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      const nextDetail = {
        review: res.review,
        assets: res.assets ?? [],
        comments: res.comments ?? [],
        events: res.events ?? [],
        invites,
        sectionTitles: res.section_titles ?? {},
      };
      setDetail(nextDetail);
      const hasOpen = nextDetail.comments.some(
        (c) =>
          !c.parent_id &&
          (c.author_role ?? "reviewer") === "reviewer" &&
          (c.resolution_status ?? "open") !== "resolved" &&
          (c.resolution_status ?? "open") !== "wontfix",
      );
      setTab(hasOpen || nextDetail.comments.length === 0 ? "open" : "all");

      void markReviewShareSeen(id)
        .then((seen) => {
          setReviews((prev) =>
            prev.map((r) => (r.id === id ? { ...r, ...seen.review, unread_comment_count: 0 } : r)),
          );
          if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
          setDetail((cur) =>
            cur && cur.review.id === id
              ? { ...cur, review: { ...cur.review, ...seen.review, unread_comment_count: 0 } }
              : cur,
          );
          void refreshReviewsUnread();
        })
        .catch(() => {});
    } catch {
      if (detailReqRef.current !== reqId || selectedIdRef.current !== id) return;
      setDetailError(lbl("error"));
    } finally {
      if (detailReqRef.current === reqId) {
        setDetailBusy(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadList();
  }, [loadList]);

  useEffect(() => {
    if (selectedId) {
      void loadDetail(selectedId);
    } else {
      detailReqRef.current++;
      setDetail(null);
      setDetailBusy(false);
      setDetailError("");
    }
  }, [selectedId, loadDetail]);

  const filteredReviews = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return reviews.filter((r) => {
      if (q && !r.title.toLowerCase().includes(q) && !(r.source_item_id ?? "").toLowerCase().includes(q)) {
        return false;
      }
      if (listFilter === "open") return (r.open_comment_count ?? 0) > 0;
      if (listFilter === "unread") return (r.unread_comment_count ?? 0) > 0;
      if (listFilter === "archived") return r.status !== "active";
      return true;
    });
  }, [reviews, searchQuery, listFilter]);

  const docGroups = useMemo(() => groupSnapshotsByDocument(filteredReviews), [filteredReviews]);

  const allThreads = useMemo(() => (detail ? buildThreadGroups(detail.comments) : []), [detail]);
  const openThreads = useMemo(
    () =>
      allThreads.filter((g) => {
        const st = g.comment.resolution_status ?? "open";
        return st === "open" || st === "in_progress";
      }),
    [allThreads],
  );
  const resolvedThreads = useMemo(
    () =>
      allThreads.filter((g) => {
        const st = g.comment.resolution_status ?? "open";
        return st === "resolved" || st === "wontfix";
      }),
    [allThreads],
  );

  const visibleThreads = useMemo(() => {
    const base = tab === "open" ? openThreads : tab === "resolved" ? resolvedThreads : allThreads;
    if (!sectionFilter) return base;
    return base.filter((g) => g.comment.section_key === sectionFilter);
  }, [tab, openThreads, resolvedThreads, allThreads, sectionFilter]);

  const commentedSections = useMemo(() => {
    if (!detail) return [];
    const map = new Map<string, { sectionKey: string; label: string; count: number; openCount: number }>();
    for (const g of allThreads) {
      const k = g.comment.section_key;
      const existing = map.get(k);
      const isOpen = (g.comment.resolution_status ?? "open") === "open" || g.comment.resolution_status === "in_progress";
      if (existing) {
        existing.count += 1 + g.replies.length;
        if (isOpen) existing.openCount += 1;
      } else {
        map.set(k, {
          sectionKey: k,
          label: effectiveCommentSectionLabel(g.comment, detail.sectionTitles),
          count: 1 + g.replies.length,
          openCount: isOpen ? 1 : 0,
        });
      }
    }
    return Array.from(map.values());
  }, [detail, allThreads]);

  const eventsByComment = useMemo(() => {
    const map = new Map<string, ReviewCommentEvent[]>();
    if (!detail) return map;
    for (const ev of detail.events) {
      const arr = map.get(ev.comment_id) ?? [];
      arr.push(ev);
      map.set(ev.comment_id, arr);
    }
    return map;
  }, [detail]);

  const handleCommentAdded = (targetId: string, c: ReviewExternalComment) => {
    const existingDetail = detailRef.current;
    const dupInDetail =
      existingDetail?.review.id === targetId &&
      existingDetail.comments.some((item) => item.id === c.id);
    setDetail((cur) => {
      if (!cur || cur.review.id !== targetId) return cur;
      if (cur.comments.some((item) => item.id === c.id)) {
        return {
          ...cur,
          comments: cur.comments.map((item) => (item.id === c.id ? { ...item, ...c } : item)),
        };
      }
      return {
        ...cur,
        comments: [...cur.comments, c],
        review: { ...cur.review, comment_count: cur.review.comment_count + 1 },
      };
    });
    setReviews((prev) =>
      prev.map((r) => {
        if (r.id !== targetId) return r;
        if (dupInDetail && existingDetail) {
          return { ...r, comment_count: Math.max(r.comment_count, existingDetail.review.comment_count) };
        }
        return { ...r, comment_count: r.comment_count + 1 };
      }),
    );
  };

  const handleResolutionUpdated = (targetId: string, updated: ReviewExternalComment | undefined, ev: ReviewCommentEvent | undefined) => {
    if (!updated?.id) return;
    setDetail((cur) => {
      if (!cur || (targetId && cur.review.id !== targetId)) return cur;
      const nextComments = cur.comments.map((c) => (c.id === updated.id ? { ...c, ...updated } : c));
      let openCnt = 0;
      let resolvedCnt = 0;
      for (const c of nextComments) {
        if (!c.parent_id && (c.author_role ?? "reviewer") === "reviewer") {
          const st = c.resolution_status ?? "open";
          if (st === "open" || st === "in_progress") openCnt++;
          else resolvedCnt++;
        }
      }
      const nextEvents = ev && !cur.events.some((e) => e.id === ev.id) ? [...cur.events, ev] : cur.events;
      return {
        ...cur,
        comments: nextComments,
        events: nextEvents,
        review: { ...cur.review, open_comment_count: openCnt, resolved_comment_count: resolvedCnt },
      };
    });
    void loadList();
  };

  const handleToggleLock = async (nextLocked: boolean) => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    setDetailBusy(true);
    try {
      const res = await updateReviewShare(targetId, { locked: nextLocked });
      setReviews((prev) => prev.map((r) => (r.id === targetId ? { ...r, ...res.review } : r)));
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
      }
    } catch {
      if (selectedIdRef.current === targetId) toast(lbl("error"), "error");
    } finally {
      if (selectedIdRef.current === targetId) setDetailBusy(false);
    }
  };

  const handleRevoke = async () => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    const ok = await askConfirm({ title: lbl("confirm_revoke"), message: lbl("revoke_help"), confirmLabel: lbl("revoke"), destructive: true });
    if (!ok || selectedIdRef.current !== targetId) return;
    setDetailBusy(true);
    try {
      const res = await revokeReviewShare(targetId);
      setReviews((prev) => prev.map((r) => (r.id === targetId ? { ...r, ...res.review } : r)));
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, review: { ...cur.review, ...res.review } } : cur));
      }
    } catch {
      if (selectedIdRef.current === targetId) toast(lbl("error"), "error");
    } finally {
      if (selectedIdRef.current === targetId) setDetailBusy(false);
    }
  };

  const handleSendDigest = async () => {
    if (!detail || detail.review.id !== selectedId || digestBusy) return;
    const targetId = detail.review.id;
    setDigestBusy(true);
    try {
      const res = await triggerReviewDigest(targetId);
      toast(lbl(res.notified ? "digest_sent" : "digest_prepared", { digested: res.digested_count, total: res.total_comments }), "ok");
    } catch {
      if (selectedIdRef.current === targetId) toast(lbl("error"), "error");
    } finally {
      setDigestBusy(false);
    }
  };

  const handleCreateInvite = async (input: NewReviewInvite): Promise<boolean> => {
    if (!detail || detail.review.id !== selectedId) return false;
    const targetId = detail.review.id;
    try {
      const res = await createReviewInvite(targetId, input);
      if (selectedIdRef.current === targetId) {
        setDetail((cur) => (cur && cur.review.id === targetId ? { ...cur, invites: [res.invite, ...cur.invites] } : cur));
      }
      return true;
    } catch {
      if (selectedIdRef.current === targetId) toast(lbl("error"), "error");
      return false;
    }
  };

  const handleRevokeInvite = async (inviteId: string) => {
    if (!detail || detail.review.id !== selectedId) return;
    const targetId = detail.review.id;
    try {
      const res = await revokeReviewInvite(targetId, inviteId);
      if (selectedIdRef.current === targetId) {
        setDetail((cur) =>
          cur && cur.review.id === targetId
            ? { ...cur, invites: cur.invites.map((inv) => (inv.id === inviteId ? res.invite : inv)) }
            : cur,
        );
      }
    } catch {
      if (selectedIdRef.current === targetId) toast(lbl("error"), "error");
    }
  };

  const resolveHandoffTarget = (review: ReviewSnapshotDetail) => {
    const st = getState();
    const assistantInfo = st.assistant ?? assistant;
    const fallbackSid = assistantInfo?.main || "";
    const fallbackMid = mainConversationMachine(assistantInfo) || assistantInfo?.machine_id || st.machines[0]?.id || "";
    const hasSourceSession = Boolean(review.source_session);
    const targetSid = review.source_session || fallbackSid;
    const targetMid = hasSourceSession ? review.source_machine || fallbackMid : fallbackMid;
    if (!targetSid || !targetMid) {
      toast(lbl("error"), "error");
      return null;
    }
    return {
      st,
      assistantInfo,
      targetSid,
      targetMid,
      draftKey: `${targetMid}/${targetSid}`,
      sourceHint: review.source_item_id ? lbl("handoff_source_hint", { source: review.source_item_id }) : "",
    };
  };

  const formatCommentExcerpt = (comment: ReviewExternalComment) =>
    comment.quote_text
      ? lbl("handoff_excerpt_quoted", { quote: comment.quote_text, author: comment.author_name, body: comment.body })
      : lbl("handoff_excerpt_plain", { author: comment.author_name, body: comment.body });

  const openHandoffDraft = (
    target: NonNullable<ReturnType<typeof resolveHandoffTarget>>,
    contextTitle: string,
    reviewId: string,
    excerpt: string,
    prompt: string,
    toastMessage: string,
  ) => {
    addContext(target.draftKey, newContext("context", contextTitle, `/review-center/${reviewId}`, excerpt));
    storeDraft(target.draftKey, prompt);
    toast(toastMessage, "ok");
    navigate(conversationRoute(target.targetMid, target.targetSid, target.st.sessions, target.assistantInfo));
    whenComposer(target.draftKey, (c) => c.focus());
  };

  const handleHandoffComment = async (comment: ReviewExternalComment, secLabel: string) => {
    if (!detail || detail.review.id !== selectedId) return;
    const currentDetail = detail;
    const target = resolveHandoffTarget(currentDetail.review);
    if (!target) return;

    const nextStatus = (comment.resolution_status ?? "open") === "open" ? "in_progress" : undefined;
    try {
      const res = await updateReviewCommentResolution(currentDetail.review.id, comment.id, {
        ...(nextStatus ? { resolution_status: nextStatus } : {}),
        handoff_session_id: target.targetSid,
        actor_name: lbl("author_default"),
      });
      handleResolutionUpdated(currentDetail.review.id, res.comment, res.event);
    } catch {
      // Proceed with composer handoff even if resolution log call fails transiently.
    }

    openHandoffDraft(
      target,
      `${currentDetail.review.title} · ${secLabel}`,
      currentDetail.review.id,
      formatCommentExcerpt(comment),
      lbl("handoff_prompt", { source: target.sourceHint }),
      lbl("handoff_sent"),
    );
  };

  const handleHandoffAllComments = async () => {
    if (!detail || detail.review.id !== selectedId || handoffAllBusy || openThreads.length === 0) return;
    const currentDetail = detail;
    const target = resolveHandoffTarget(currentDetail.review);
    if (!target) return;

    const threads = openThreads;
    setHandoffAllBusy(true);
    try {
      await Promise.allSettled(
        threads.map(async ({ comment }) => {
          const nextStatus = (comment.resolution_status ?? "open") === "open" ? "in_progress" : undefined;
          const res = await updateReviewCommentResolution(currentDetail.review.id, comment.id, {
            ...(nextStatus ? { resolution_status: nextStatus } : {}),
            handoff_session_id: target.targetSid,
            actor_name: lbl("author_default"),
          });
          handleResolutionUpdated(currentDetail.review.id, res.comment, res.event);
        }),
      );
    } finally {
      setHandoffAllBusy(false);
    }

    const combinedExcerpt = threads
      .map((g, idx) => {
        const secLabel = effectiveCommentSectionLabel(g.comment, currentDetail.sectionTitles);
        const lines = [`${idx + 1}. [${secLabel}]`, formatCommentExcerpt(g.comment)];
        for (const r of g.replies) {
          lines.push(lbl("handoff_all_reply_line", { author: r.author_name, body: r.body }));
        }
        return lines.join("\n");
      })
      .join("\n\n");

    const count = threads.length;
    openHandoffDraft(
      target,
      `${currentDetail.review.title} · ${lbl("handoff_all_context_label", { count })}`,
      currentDetail.review.id,
      combinedExcerpt,
      lbl("handoff_all_prompt", { count, source: target.sourceHint }),
      lbl("handoff_all_sent", { count }),
    );
  };

  const activeReview = detail && detail.review.id === selectedId ? detail.review : undefined;
  const previewMarkdown = useMemo(
    () => (activeReview ? rewriteReviewMarkdownAssets(activeReview.markdown, activeReview.id, detail?.assets ?? []) : ""),
    [activeReview, detail?.assets],
  );
  const pastedBaseURL = activeReview ? baseURLInputs[activeReview.id] ?? "" : "";

  const scrollPreviewToTarget = useCallback(
    (sectionKey: string, comment?: ReviewExternalComment) => {
      const rootEl = docPreviewRef.current;
      if (!rootEl) return;
      const needleQuote = comment?.quote_text?.trim();
      const candidates = rootEl.querySelectorAll<HTMLElement>("blockquote, p, li, td, th, pre, h1, h2, h3, h4, h5, h6");
      let target: HTMLElement | undefined;
      if (needleQuote) {
        const snippet = needleQuote.slice(0, 60);
        target = Array.from(candidates).find((el) => (el.textContent ?? "").includes(snippet));
      }
      if (!target && detail) {
        const secLabel = (
          comment ? effectiveCommentSectionLabel(comment, detail.sectionTitles) : detail.sectionTitles[sectionKey]
        )?.trim();
        if (secLabel && secLabel !== sectionKey) {
          const headings = rootEl.querySelectorAll<HTMLElement>("h1, h2, h3, h4, h5, h6");
          target = Array.from(headings).find((el) => (el.textContent ?? "").trim().includes(secLabel));
        }
      }
      target?.scrollIntoView?.({ behavior: scrollBehavior(), block: "center" });
      if (target) {
        target.classList.remove("review-center-flash");
        void target.offsetWidth;
        target.classList.add("review-center-flash");
        window.setTimeout(() => target?.classList.remove("review-center-flash"), 1500);
      }
    },
    [detail],
  );

  const filtering = searchQuery.trim().length > 0 || listFilter !== "all";
  const live = activeReview ? activeReview.status !== "revoked" && activeReview.status !== "expired" : false;
  const moreItems: MenuItem[] = activeReview
    ? [
        ...(activeReview.source_machine && activeReview.source_item_id
          ? [{
              key: "source",
              label: lbl("center_open_source_file"),
              icon: "file" as const,
              onSelect: () =>
                openPanel({
                  kind: "file",
                  mid: activeReview.source_machine!,
                  path: activeReview.source_item_id!,
                  ...(activeReview.source_session ? { sid: activeReview.source_session } : {}),
                }),
            }]
          : []),
        ...(activeReview.supersedes_snapshot_id
          ? [{ key: "previous", label: lbl("center_supersedes_label"), icon: "history" as const, onSelect: () => navigate({ name: "review-center", id: activeReview.supersedes_snapshot_id }) }]
          : []),
        { key: "digest", label: lbl("send_digest"), icon: "bell" as const, disabled: digestBusy, onSelect: () => void handleSendDigest() },
        ...(live
          ? [
              { key: "lock", label: lbl("lock_toggle"), icon: "lock" as const, checkbox: true, checked: activeReview.locked, disabled: detailBusy, divider: true, onSelect: () => void handleToggleLock(!activeReview.locked) },
              { key: "revoke", label: lbl("revoke"), icon: "trash" as const, danger: true, disabled: detailBusy, onSelect: () => void handleRevoke() },
            ]
          : []),
      ]
    : [];
  const commentTab = tab !== "ledger" && tab !== "invites";
  const handoffAll = (
    <Button size="sm" tone="primary" icon="spark" busy={handoffAllBusy} onClick={() => void handleHandoffAllComments()}>
      {lbl("handoff_all_to_ai", { count: openThreads.length })}
    </Button>
  );
  const sectionChip = sectionFilter && commentTab && detail ? (
    <span className={cx(pillClass({ tone: "accent" }), "inline-flex max-w-56 gap-0.5 pr-0.5")} data-review-section-filter>
      <span className="min-w-0 truncate">{detail.sectionTitles[sectionFilter] ?? sectionFilter}</span>
      <IconButton icon="x" size={16} iconSize={10} label={lbl("center_clear_section")} onClick={() => setSectionFilter(null)} className="text-accent-ink" />
    </span>
  ) : undefined;

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <h1 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">
          {lbl("nav_title")}
        </h1>
        <IconButton icon="retry" label={lbl("refresh")} onClick={() => void loadList()} disabled={listBusy} />
      </header>

      <div className="min-h-0 flex flex-1 overflow-hidden">
        <aside
          className={`flex min-h-0 flex-col border-r border-line bg-surface ${
            selectedId ? "hidden lg:flex lg:w-[320px] xl:w-[350px] lg:shrink-0" : "w-full lg:w-[360px] lg:shrink-0"
          }`}
        >
          <div className="flex flex-col gap-2 border-b border-line p-3">
            <SearchField tone="inset" value={searchQuery} onChange={setSearchQuery} placeholder={lbl("center_search_placeholder")} />
            <Segmented
              value={listFilter}
              onChange={setListFilter}
              label={lbl("center_filter_label")}
              compact
              options={(["all", "open", "unread", "archived"] as const).map((f) => ({ v: f, label: lbl(`center_filter_${f}`) }))}
            />
          </div>

          <div className="min-h-0 flex-1 overflow-y-auto p-2">
            {listBusy && reviews.length === 0 && <ListLoading />}
            {listError && <ListError text={listError} onRetry={() => void loadList()} action={lbl("retry")} />}
            {!listBusy && !listError && reviews.length === 0 && (
              <Empty icon="share" title={lbl("empty_list")} detail={lbl("empty_detail")} />
            )}
            {!listError && reviews.length > 0 && docGroups.length === 0 && filtering && (
              <Empty
                icon="search"
                title={lbl("center_no_match")}
                action={<Button onClick={() => { setSearchQuery(""); setListFilter("all"); }}>{lbl("center_clear_filters")}</Button>}
              />
            )}

            {docGroups.map((grp) => (
              <div key={grp.key} className="mb-1 flex flex-col gap-0.5">
                {grp.items.length > 1 && (
                  <div className="flex items-center justify-between gap-2 px-2.5 pt-2 pb-0.5 text-submeta font-medium text-ink-3">
                    <span className="truncate">{grp.title}</span>
                    <span className="shrink-0 tabular-nums">{lbl("center_version_group_count", { count: grp.items.length })}</span>
                  </div>
                )}
                {grp.items.map((rev) => {
                  const isActive = rev.id === selectedId;
                  const unread = Math.max(0, Number(rev.unread_comment_count) || 0);
                  const openCnt = Math.max(0, Number(rev.open_comment_count) || 0);
                  const resolvedCnt = Math.max(0, Number(rev.resolved_comment_count) || 0);
                  return (
                    <button
                      key={rev.id}
                      type="button"
                      data-review-list-item={rev.id}
                      aria-current={isActive ? "true" : undefined}
                      onClick={() => navigate({ name: "review-center", id: rev.id })}
                      className={cx(
                        "flex w-full flex-col gap-1 rounded-control px-2.5 py-2 text-left transition-colors",
                        isActive ? "bg-hover-2" : "hover:bg-hover",
                      )}
                    >
                      <span className="flex min-w-0 items-center gap-2">
                        <strong className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{rev.title}</strong>
                        {rev.status !== "active" && <Pill size="sm" tone={snapshotTone(rev.status)}>{lbl(`status_${rev.status}`)}</Pill>}
                      </span>
                      {rev.source_item_id && (
                        <span className="truncate text-submeta text-ink-3" title={rev.source_item_id}>{fileName(rev.source_item_id)}</span>
                      )}
                      <span className="flex min-w-0 flex-wrap items-center gap-1.5 text-submeta text-ink-2">
                        {unread > 0 && <Pill size="sm" tone="accent" data-review-unread-badge="">{lbl("unread_comments", { count: unread })}</Pill>}
                        {openCnt > 0 && <Pill size="sm" tone="orange">{lbl("center_open_count", { count: openCnt })}</Pill>}
                        {resolvedCnt > 0 && <Pill size="sm" tone="green">{lbl("center_resolved_count", { count: resolvedCnt })}</Pill>}
                        <span className="ml-auto shrink-0 text-ink-3 tabular-nums">{fmtTime(rev.created_at)}</span>
                      </span>
                    </button>
                  );
                })}
              </div>
            ))}
          </div>
        </aside>

        <main className={`min-h-0 flex-1 flex-col overflow-hidden bg-page ${selectedId ? "flex" : "hidden lg:flex"}`}>
          {!selectedId && (
            <div className="pt-16">
              <Empty icon="chat" title={lbl("center_empty_title")} detail={lbl("center_subtitle")} />
            </div>
          )}

          {selectedId && detailBusy && !activeReview && !detailError && <PageLoading />}

          {selectedId && detailError && !activeReview && (
            <div className="p-6">
              <ErrorNotice
                message={detailError}
                actions={<Button onClick={() => void loadDetail(selectedId)}>{lbl("retry")}</Button>}
              />
            </div>
          )}

          {activeReview && detail && (
            <div className="flex min-h-0 flex-1 flex-col" style={{ animation: `fade-up 200ms ${EASE} both` }}>
              <div className="flex shrink-0 flex-col gap-1.5 border-b border-line bg-surface px-3 py-2.5 sm:px-4">
                <div className="flex min-w-0 items-center gap-2">
                  <IconButton icon="chevronLeft" label={lbl("back")} className="lg:hidden" onClick={() => navigate({ name: "review-center" })} />
                  <h2 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink" title={activeReview.title}>
                    {activeReview.title}
                  </h2>
                  {openThreads.length > 0 && <span className="hidden sm:inline-flex">{handoffAll}</span>}
                  <IconButton icon="more" label={lbl("more_actions")} onClick={moreMenu.open} active={Boolean(moreMenu.anchor)} testId="review-center-more" />
                  {moreMenu.anchor && <Menu items={moreItems} anchor={moreMenu.anchor} onClose={moreMenu.close} align="right" />}
                </div>
                <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-label text-ink-2">
                  {activeReview.status !== "active" && (
                    <Pill size="sm" tone={snapshotTone(activeReview.status)}>{lbl(`status_${activeReview.status}`)}</Pill>
                  )}
                  {(activeReview.open_comment_count ?? openThreads.length) > 0 && (
                    <Pill size="sm" tone="orange">
                      {lbl("center_open_count", { count: activeReview.open_comment_count ?? openThreads.length })}
                    </Pill>
                  )}
                  {(activeReview.resolved_comment_count ?? resolvedThreads.length) > 0 && (
                    <Pill size="sm" tone="green">
                      {lbl("center_resolved_count", { count: activeReview.resolved_comment_count ?? resolvedThreads.length })}
                    </Pill>
                  )}
                  <span className="min-w-0 truncate">
                    {lbl("meta_summary", { comments: activeReview.comment_count, assets: detail.assets.length })}
                    {" · "}
                    {activeReview.expires_at ? lbl("expires_on", { date: fmtTime(activeReview.expires_at) }) : lbl("expiry_never")}
                  </span>
                </div>
                {/* a phone gives the title the row; the page's one action takes its own line under it */}
                {openThreads.length > 0 && <div className="flex sm:hidden">{handoffAll}</div>}
              </div>

              {/* The document and its comments side by side once the pane is wide enough (a container query: the sidebar and
                  the list take their share first); narrower, one column with the comments first, the work this page is for. */}
              <div className="@container/review flex min-h-0 flex-1 flex-col">
              <div className="grid min-h-0 flex-1 grid-cols-1 content-start overflow-y-auto @4xl/review:grid-cols-[minmax(0,1fr)_440px] @4xl/review:content-stretch @4xl/review:overflow-hidden">
                <section className="order-2 px-4 py-4 sm:px-5 @4xl/review:order-none @4xl/review:min-h-0 @4xl/review:overflow-y-auto @4xl/review:border-r @4xl/review:border-line" aria-label={lbl("center_doc_heading")}>
                  {commentedSections.length > 0 && (
                    <div className="mb-3 flex flex-wrap items-center gap-1.5" role="group" aria-label={lbl("center_commented_sections")}>
                      {commentedSections.map((sec) => {
                        const on = sectionFilter === sec.sectionKey;
                        return (
                          <button
                            key={sec.sectionKey}
                            type="button"
                            aria-pressed={on}
                            onClick={() => {
                              setSectionFilter((cur) => (cur === sec.sectionKey ? null : sec.sectionKey));
                              const firstComment = allThreads.find((g) => g.comment.section_key === sec.sectionKey)?.comment;
                              scrollPreviewToTarget(sec.sectionKey, firstComment);
                            }}
                            className={cx(
                              "inline-flex h-6 max-w-full items-center gap-1 rounded-full px-2 text-submeta transition-colors",
                              on ? "bg-hover-2 font-medium text-ink" : "bg-inset text-ink-2 shadow-hairline hover:bg-hover",
                            )}
                          >
                            <span className="min-w-0 truncate">{sec.label}</span>
                            <span className="shrink-0 tabular-nums text-ink-3">{sec.count}</span>
                          </button>
                        );
                      })}
                    </div>
                  )}
                  <div ref={docPreviewRef} className="rounded-card bg-surface px-4 py-4 shadow-hairline sm:px-5">
                    <Markdown text={previewMarkdown} readOnly />
                  </div>
                </section>

                <section className="order-1 flex flex-col border-b border-line bg-surface @4xl/review:order-none @4xl/review:min-h-0 @4xl/review:overflow-hidden @4xl/review:border-b-0">
                  <div className="shrink-0 px-3 pt-1">
                    <Tabs
                      idBase={tabsID}
                      label={lbl("center_tabs_label")}
                      value={tab}
                      onChange={setTab}
                      end={sectionChip}
                      items={[
                        { id: "open", label: lbl("center_tab_open_plain"), count: openThreads.length, countTone: "neutral" },
                        { id: "all", label: lbl("center_tab_all_plain"), count: allThreads.length, countTone: "neutral" },
                        { id: "resolved", label: lbl("center_tab_resolved_plain"), count: resolvedThreads.length, countTone: "neutral" },
                        { id: "ledger", label: lbl("center_tab_ledger_plain"), count: detail.events.length, countTone: "neutral" },
                        { id: "invites", label: lbl("center_tab_invites_plain"), count: detail.invites.length, countTone: "neutral" },
                      ]}
                    />
                  </div>

                  <TabPanel idBase={tabsID} id={tab} className="flex-1 p-3 @4xl/review:min-h-0 @4xl/review:overflow-y-auto">
                    {commentTab && (
                      <div className="flex flex-col">
                        <p role="note" className="review-share-untrusted mb-1 text-submeta text-ink-3">
                          <Icon name="shield" size={12} />
                          <span>{lbl("untrusted_warning")}</span>
                        </p>
                        {visibleThreads.length === 0 ? (
                          <div><Empty icon="chat" title={lbl("comments_empty")} /></div>
                        ) : (
                          <div className="flex flex-col divide-y divide-line">
                          {visibleThreads.map((g) => (
                            <ReviewCommentThreadCard
                              key={g.comment.id}
                              reviewId={activeReview.id}
                              comment={g.comment}
                              replies={g.replies}
                              events={eventsByComment.get(g.comment.id) ?? []}
                              sectionTitles={detail.sectionTitles}
                              siblingSnapshots={reviews}
                              highlighted={highlightCommentId === g.comment.id}
                              onCommentAdded={(c) => handleCommentAdded(activeReview.id, c)}
                              onResolutionUpdated={(u, ev) => handleResolutionUpdated(activeReview.id, u, ev)}
                              onSelectSection={(sk, c) => {
                                setSectionFilter((cur) => (cur === sk ? null : sk));
                                setHighlightCommentId(c.id);
                                scrollPreviewToTarget(sk, c);
                              }}
                              onHandoffComment={handleHandoffComment}
                            />
                          ))}
                          </div>
                        )}
                      </div>
                    )}

                    {tab === "ledger" && (
                      detail.events.length === 0 ? (
                        <div><Empty icon="history" title={lbl("ledger_empty")} /></div>
                      ) : (
                        <ul className="flex flex-col divide-y divide-line">
                          {detail.events.map((ev) => {
                            const target = detail.comments.find((c) => c.id === ev.comment_id);
                            const secLabel = target ? effectiveCommentSectionLabel(target, detail.sectionTitles) : ev.comment_id;
                            return (
                              <li key={ev.id} className="flex flex-col gap-1 py-2.5 text-label">
                                <div className="flex flex-wrap items-center gap-1.5">
                                  <strong className="text-ink">{ev.actor_name}</strong>
                                  <span className="text-ink-2">{lbl(`event_kind_${ev.event_kind}`)}</span>
                                  {ev.from_status && ev.to_status && ev.from_status !== ev.to_status && (
                                    <Pill size="sm" tone={ev.to_status === "resolved" ? "green" : ev.to_status === "in_progress" ? "accent" : undefined}>
                                      {lbl(`status_${ev.from_status}`)} → {lbl(`status_${ev.to_status}`)}
                                    </Pill>
                                  )}
                                  <span className="ml-auto text-submeta text-ink-3 tabular-nums">{fmtTime(ev.created_at)}</span>
                                </div>
                                <div className="text-submeta text-ink-3">{lbl("section_label", { section: secLabel })}</div>
                                {ev.note && <p className="whitespace-pre-wrap text-ink-2">{ev.note}</p>}
                              </li>
                            );
                          })}
                        </ul>
                      )
                    )}

                    {tab === "invites" && (
                      <ReviewInvites
                        status={activeReview.status}
                        invites={detail.invites}
                        pastedBaseURL={pastedBaseURL}
                        onPasteBaseURL={(val) => setBaseURLInputs((prev) => ({ ...prev, [activeReview.id]: val }))}
                        disabled={detailBusy}
                        onCreate={handleCreateInvite}
                        onRevoke={handleRevokeInvite}
                      />
                    )}
                  </TabPanel>
                </section>
              </div>
              </div>
            </div>
          )}
        </main>
      </div>
    </div>
  );
}
