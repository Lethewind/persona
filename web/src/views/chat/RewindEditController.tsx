// Lazy-loaded controller for in-place bubble editing and read-only history branches (#18238).
// Stays completely off the first screen until the user starts an edit / branch switch or a chat carries branch metadata.
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { t } from "../../i18n";
import { useStore } from "../../lib/store";
import { errorText } from "../../lib/api";
import { normalizeBranchFeed, projectBranchView, selectBranchVersion, slicePrefix, type BranchSelection } from "../../lib/branch-view";
import { COMPOSER_INPUT } from "../../lib/dock-focus";
import { EDIT_SEND_SETTLE_MS } from "../../lib/edit-last-key";
import type { FeedItem } from "../../lib/feed";
import { uuid } from "../../lib/format";
import type { RewindRestore } from "../../lib/rewind";
import { clearCheckpointSession, loadCheckpoints, registerCheckpointSession, setCheckpointItems, watchCheckpointSession } from "../../lib/rewind-checkpoints";
import {
  fetchBranch,
  lastEditableInPlaceMessage,
  needsTerminalDraftSettle,
  notifyEditBlocked,
  prepareEditableMessage,
  rewindBlockReasonText,
  runInPlaceEditRewind,
  runRewindTo,
  turnsAfterMessage,
  type EditableMessageTarget,
} from "../../lib/rewind-edit";
import { getSession } from "../../lib/store";
import { isUserInput, type UserMessage } from "../../lib/turns";
import type { BranchPayload, BranchRef, BranchSummary, Item, Session } from "../../lib/types";
import { scrollBehavior } from "../../ui/stream/motion";
import { BranchSwitcherPill, HistoryBranchBanner, HistoryReadOnlyComposer, RewoundTailRow } from "./BranchHistoryViewer";
import { InPlaceEditBubble } from "./InPlaceEditBubble";
import type { ChatActions, LiveValue } from "./chat-actions";
import type { Outgoing } from "../shell/chat/Composer";

export type RewindEditIntent =
  | { kind: "edit"; msg: UserMessage; editText?: string }
  | { kind: "edit_last" }
  | { kind: "open_branch"; ref: BranchRef; resolve?: (ok: boolean) => void }
  | { kind: "rewind_to"; messageId: string; text: string; restore: RewindRestore; resolve: () => void; reject: (err: unknown) => void };

export type DeliverWithMeta = (
  out: Outgoing,
  id: string,
  clearDraft?: string,
  attempt?: number,
  keepInBox?: boolean,
  meta?: { editGroupId?: string; reuseImagesFromItemId?: string; afterRewind?: boolean },
) => Promise<boolean>;

export interface RewindEditSnapshot {
  key: string;
  items?: Item[];
  feed?: FeedItem[];
  viewingHistory?: boolean;
  composerLocked?: boolean;
  banner?: ReactNode;
  readOnlyComposer?: ReactNode;
  tailRow?: ReactNode;
  inPlaceEdit?: ChatActions["inPlaceEdit"];
  branchSwitchers?: ChatActions["branchSwitchers"];
  retrySendLabel?: string;
  editingSubmitting?: boolean;
}

interface ActiveInPlaceEdit {
  key: string;
  target: EditableMessageTarget;
  openedHistory: string;
  openedTailId: string;
  turnsAfter: number;
  backgroundTurnsAfter: number;
  submitting: boolean;
  error?: string;
  branchChanged?: boolean;
  returnFocusToComposer?: boolean;
}

interface OptimisticCut {
  key: string;
  fromSeq: number;
  targetEntry: string;
  hideTarget: boolean;
  history: string;
  replaceEpoch: number;
}

type PendingBranchSync =
  | { key: string; kind: "edit"; groupId: string; baselineUserIds: ReadonlySet<string>; syncedId?: string }
  | { key: string; kind: "tail"; branchId: string; triggered?: boolean };

export default function RewindEditController({
  mid,
  sid,
  assistant,
  session,
  manager,
  canRewind,
  detached,
  rewindLive,
  fine,
  outgoing,
  liveItems,
  live,
  tailBranches,
  feed,
  intent,
  onIntentConsumed,
  onState,
  deliver,
  scroller,
  composerBox,
}: {
  mid: string;
  sid: string;
  assistant: boolean;
  session: Session | undefined;
  manager: string | undefined;
  canRewind: boolean;
  detached: boolean;
  rewindLive: LiveValue<string>;
  fine: boolean;
  outgoing: number;
  liveItems: Item[];
  live: { history?: string; replaceEpoch?: number; replacing?: boolean; reloading?: boolean; refresh?: () => void; reload?: () => void };
  tailBranches: BranchSummary[] | undefined;
  feed: FeedItem[];
  intent: RewindEditIntent | null;
  onIntentConsumed: () => void;
  onState: (next: RewindEditSnapshot | null | ((cur: RewindEditSnapshot | null) => RewindEditSnapshot | null)) => void;
  deliver: DeliverWithMeta;
  scroller: RefObject<HTMLDivElement | null>;
  composerBox: RefObject<HTMLDivElement | null>;
}) {
  const draftKey = `${mid}/${sid}`;
  // The workspace_checkpoint_rewind Labs switch; read here, so ChatView only decides whether to mount this chunk.
  const checkpointRewind = useStore((s) => s.assistant?.workspace_checkpoint_rewind === true);
  const rewindDeclared = session?.capabilities?.rewind === true;
  const editInPlaceCap = Boolean(session?.capabilities?.edit_in_place);
  const liveHistory = live.history ?? "";
  const replaceEpoch = live.replaceEpoch ?? 0;
  const [activeEditState, setActiveEditState] = useState<ActiveInPlaceEdit | null>(null);
  const activeEdit = activeEditState?.key === draftKey ? activeEditState : null;
  const activeEditRef = useRef(activeEdit);
  activeEditRef.current = activeEdit;
  const editSubmitBusy = useRef(false);
  const [optimisticCut, setOptimisticCut] = useState<OptimisticCut | null>(null);
  const [pendingSync, setPendingSync] = useState<PendingBranchSync | null>(null);

  const [selectedBranch, setSelectedBranch] = useState<BranchSelection | null>(null);
  const [visibleBranch, setVisibleBranch] = useState<BranchSelection | null>(null);
  const [branchOpeningItems, setBranchOpeningItems] = useState<Item[]>();
  const [branchPayloads, setBranchPayloads] = useState<Record<string, BranchPayload>>({});
  const [branchLoading, setBranchLoading] = useState(false);
  const [branchError, setBranchError] = useState("");
  const branchFetchCtl = useRef<AbortController | null>(null);

  const chatKeyRef = useRef(draftKey);
  chatKeyRef.current = draftKey;
  const itemsRef = useRef(liveItems);
  itemsRef.current = liveItems;
  const historyRef = useRef(liveHistory);
  historyRef.current = liveHistory;
  const replaceEpochRef = useRef(replaceEpoch);
  replaceEpochRef.current = replaceEpoch;
  const deliverRef = useRef(deliver);
  deliverRef.current = deliver;
  const liveRefreshRef = useRef(live.refresh ?? live.reload);
  liveRefreshRef.current = live.refresh ?? live.reload;

  const prevChat = useRef(draftKey);
  useEffect(() => {
    if (prevChat.current === draftKey) return;
    prevChat.current = draftKey;
    branchFetchCtl.current?.abort();
    branchFetchCtl.current = null;
    setSelectedBranch(null);
    setVisibleBranch(null);
    setBranchOpeningItems(undefined);
    setBranchPayloads({});
    setBranchLoading(false);
    setBranchError("");
    setActiveEditState(null);
    setOptimisticCut(null);
    setPendingSync(null);
    editSubmitBusy.current = false;
  }, [draftKey]);

  // Live WebSocket item pushes bypass the assistant manager's branch overlay. After an in-place edit or pure rewind,
  // do a single silent page read once the updated transcript settles so the server binds superseded_by_item_id and
  // returns branch_group / tail_branches without requiring a manual page reload (#18238).
  useEffect(() => {
    if (!pendingSync || pendingSync.key !== draftKey) return;
    if (pendingSync.kind === "edit") {
      if (liveItems.some((it) => it.branch_group?.group_id === pendingSync.groupId)) {
        setPendingSync(null);
        return;
      }
      if (live.replacing || live.reloading) return;
      const landed = liveItems.findLast(
        (it) => isUserInput(it) && !it.queued && !pendingSync.baselineUserIds.has(it.id) && it.branch_group?.group_id !== pendingSync.groupId,
      );
      if (!landed || landed.id === pendingSync.syncedId) return;
      setPendingSync((cur) => (cur === pendingSync ? { ...cur, syncedId: landed.id } : cur));
      liveRefreshRef.current?.();
      return;
    }
    if ((tailBranches ?? []).some((b) => b.branch_id === pendingSync.branchId)) {
      setPendingSync(null);
      return;
    }
    if (live.replacing || live.reloading || pendingSync.triggered) return;
    setPendingSync((cur) => (cur === pendingSync ? { ...cur, triggered: true } : cur));
    liveRefreshRef.current?.();
  }, [pendingSync, draftKey, liveItems, tailBranches, live.replacing, live.reloading]);

  useEffect(() => () => {
    branchFetchCtl.current?.abort();
    onState((cur) => (cur?.key === draftKey ? null : cur));
  }, [onState, draftKey]);

  // Clear optimistic collapse once the rewritten transcript lands from the hub.
  useEffect(() => {
    if (!optimisticCut || optimisticCut.key !== draftKey) return;
    const historyMoved = Boolean(optimisticCut.history && liveHistory && liveHistory !== optimisticCut.history);
    const epochMoved = replaceEpoch !== optimisticCut.replaceEpoch;
    const targetGone = !liveItems.some((it) => it.id.split("#")[0] === optimisticCut.targetEntry);
    if (historyMoved || epochMoved || targetGone) setOptimisticCut(null);
  }, [optimisticCut, draftKey, liveHistory, replaceEpoch, liveItems]);

  // Detect live transcript updates while editing: preserve edited draft and require explicit re-confirmation.
  const currentTailId = liveItems.at(-1)?.id ?? "";
  useEffect(() => {
    if (!activeEdit || activeEdit.submitting || activeEdit.branchChanged) return;
    const historyMoved = Boolean(activeEdit.openedHistory && liveHistory && liveHistory !== activeEdit.openedHistory);
    const tailMoved = Boolean(activeEdit.openedTailId && currentTailId !== activeEdit.openedTailId);
    if (historyMoved || tailMoved) {
      setActiveEditState((cur) => (cur === activeEdit ? { ...cur, branchChanged: true } : cur));
    }
  }, [activeEdit, liveHistory, currentTailId]);

  const openBranch = useCallback(async (selection: BranchSelection | null, force = false): Promise<boolean> => {
    branchFetchCtl.current?.abort();
    branchFetchCtl.current = null;
    if (!selection) {
      setSelectedBranch(null);
      setVisibleBranch(null);
      setBranchOpeningItems(undefined);
      setBranchLoading(false);
      setBranchError("");
      return true;
    }
    const previous = selectedBranch?.group_id === selection.group_id ? selectedBranch : null;
    const group = itemsRef.current.find((it) => it.branch_group?.group_id === selection.group_id)?.branch_group ?? previous?.group;
    const anchor = group?.anchor_item_id ?? tailBranches?.find((tail) => tail.branch_id === selection.branch_id)?.anchor_item_id;
    const next = {
      ...selection,
      group,
      prefix: slicePrefix(itemsRef.current, anchor) ?? previous?.prefix,
    };
    if (!selectedBranch) setBranchOpeningItems(itemsRef.current);
    setActiveEditState(null);
    setSelectedBranch(next);
    setBranchError("");
    if (!force && branchPayloads[selection.branch_id]) {
      setVisibleBranch(next);
      setBranchLoading(false);
      return true;
    }
    const ctl = new AbortController();
    branchFetchCtl.current = ctl;
    setBranchLoading(true);
    try {
      const payload = await fetchBranch(mid, sid, selection.branch_id, { manager, signal: ctl.signal });
      if (ctl.signal.aborted) return false;
      setBranchPayloads((prev) => ({ ...prev, [selection.branch_id]: payload }));
      setVisibleBranch(next);
      setBranchLoading(false);
      return true;
    } catch (e) {
      if (ctl.signal.aborted) return false;
      setBranchLoading(false);
      setBranchError(errorText(e));
      return false;
    } finally {
      if (branchFetchCtl.current === ctl) branchFetchCtl.current = null;
    }
  }, [mid, sid, manager, branchPayloads, selectedBranch, tailBranches]);

  const onSelectBranch = useCallback((groupId: string, versionIndex: number) => {
    const group = itemsRef.current.find((it) => it.branch_group?.group_id === groupId)?.branch_group
      ?? (visibleBranch?.group_id === groupId ? visibleBranch.group : undefined);
    if (!group) return;
    void openBranch(selectBranchVersion(group, versionIndex));
  }, [openBranch, visibleBranch]);

  const openTailBranch = useCallback(() => {
    const tail = tailBranches?.at(-1);
    if (tail) void openBranch({ group_id: tail.group_id, branch_id: tail.branch_id });
  }, [tailBranches, openBranch]);

  const startInPlaceEdit = useCallback((msg: UserMessage, editText?: string) => {
    if (editSubmitBusy.current || !canRewind || detached || selectedBranch) return;
    const block = rewindLive.get();
    if (block) {
      notifyEditBlocked(block);
      return;
    }
    const target = prepareEditableMessage({
      id: msg.id,
      text: msg.text,
      editText,
      inlineTrailer: msg.inlineTrailer,
      contexts: msg.contexts,
      rawInput: msg.rawInput,
      hasImages: msg.images.length > 0,
      canReuseImages: editInPlaceCap,
    });
    const counts = turnsAfterMessage(itemsRef.current, msg.id);
    setActiveEditState({
      key: draftKey,
      target,
      openedHistory: historyRef.current,
      openedTailId: itemsRef.current.at(-1)?.id ?? "",
      turnsAfter: counts.turnsAfter,
      backgroundTurnsAfter: counts.backgroundTurnsAfter,
      submitting: false,
    });
  }, [canRewind, detached, selectedBranch, rewindLive, editInPlaceCap, draftKey]);

  const startEditLast = useCallback(() => {
    if (editSubmitBusy.current || !canRewind || rewindLive.get() || selectedBranch || activeEditRef.current) return;
    const target = lastEditableInPlaceMessage(itemsRef.current, getSession(mid, sid) ?? session, {
      assistant,
      localSending: outgoing > 0,
    });
    if (!target) return;
    const counts = turnsAfterMessage(itemsRef.current, target.id);
    setActiveEditState({
      key: draftKey,
      target,
      openedHistory: historyRef.current,
      openedTailId: itemsRef.current.at(-1)?.id ?? "",
      turnsAfter: counts.turnsAfter,
      backgroundTurnsAfter: counts.backgroundTurnsAfter,
      submitting: false,
      returnFocusToComposer: true,
    });
    requestAnimationFrame(() => {
      const escaped = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(target.id) : target.id.replace(/["\\]/g, "\\$&");
      scroller.current?.querySelector<HTMLElement>(`[data-items~="${escaped}"]`)?.scrollIntoView?.({ block: "nearest", behavior: scrollBehavior() });
    });
  }, [canRewind, rewindLive, selectedBranch, mid, sid, session, assistant, outgoing, draftKey, scroller]);

  const cancelInPlaceEdit = useCallback(() => {
    const cur = activeEditRef.current;
    if (!cur || cur.submitting) return;
    setActiveEditState(null);
    if (cur.returnFocusToComposer && fine) {
      requestAnimationFrame(() => composerBox.current?.querySelector<HTMLElement>(COMPOSER_INPUT)?.focus({ preventScroll: true }));
    }
  }, [fine, composerBox]);

  const clearInPlaceEditError = useCallback(() => {
    setActiveEditState((cur) => (cur?.error ? { ...cur, error: undefined } : cur));
  }, []);

  const submitInPlaceEdit = useCallback((nextText: string) => {
    const cur = activeEditRef.current;
    if (!cur || cur.submitting || editSubmitBusy.current) return;
    const block = rewindLive.get();
    if (block) {
      setActiveEditState((prev) => (prev && prev.target.id === cur.target.id ? { ...prev, error: rewindBlockReasonText(block) } : prev));
      return;
    }
    const liveHistoryNow = historyRef.current;
    const liveTailNow = itemsRef.current.at(-1)?.id ?? "";
    const changedSinceOpen =
      (Boolean(cur.openedHistory) && Boolean(liveHistoryNow) && liveHistoryNow !== cur.openedHistory) ||
      (Boolean(cur.openedTailId) && liveTailNow !== cur.openedTailId);
    if (changedSinceOpen && !cur.branchChanged) {
      setActiveEditState((prev) => (prev && prev.target.id === cur.target.id ? { ...prev, branchChanged: true } : prev));
      return;
    }
    editSubmitBusy.current = true;
    const baselineUserIds = new Set(itemsRef.current.filter(isUserInput).map((it) => it.id));
    const targetEntry = cur.target.id.split("#")[0];
    const targetItem = itemsRef.current.find((it) => it.id === cur.target.id || it.id.split("#")[0] === targetEntry);
    const fromSeq = targetItem?.seq ?? Infinity;
    const replaceEpochBefore = replaceEpochRef.current;
    setActiveEditState((prev) => (prev && prev.target.id === cur.target.id ? { ...prev, submitting: true, error: undefined, branchChanged: false } : prev));
    if (Number.isFinite(fromSeq)) {
      setOptimisticCut({ key: draftKey, fromSeq, targetEntry, hideTarget: false, history: liveHistoryNow, replaceEpoch: replaceEpochBefore });
    }
    void (async () => {
      try {
        const { result, target } = await runInPlaceEditRewind({
          mid,
          sid,
          items: itemsRef.current,
          messageId: cur.target.id,
          expectedHistory: liveHistoryNow || undefined,
        });
        if (chatKeyRef.current !== draftKey) return;
        if (result.branch_group_id) {
          setPendingSync({ key: draftKey, kind: "edit", groupId: result.branch_group_id, baselineUserIds });
        }
        const terminalSettle = needsTerminalDraftSettle(getSession(mid, sid) ?? session, assistant);
        if (terminalSettle) {
          await new Promise((r) => setTimeout(r, EDIT_SEND_SETTLE_MS));
          if (chatKeyRef.current !== draftKey) return;
        }
        const clearDraft = terminalSettle ? (result.prompt || target.prompt) : undefined;
        const wireText = cur.target.buildWireText(nextText);
        setActiveEditState(null);
        if (Number.isFinite(fromSeq)) {
          setOptimisticCut((cut) => (cut && cut.key === draftKey ? { ...cut, hideTarget: true } : cut));
        }
        await deliverRef.current(
          { text: wireText, images: [], edit: clearDraft ? { clearDraft } : undefined },
          uuid(),
          clearDraft,
          0,
          false,
          {
            editGroupId: result.branch_group_id,
            reuseImagesFromItemId: cur.target.reuseImagesFromItemId,
            afterRewind: true,
          },
        );
      } catch (e) {
        if (chatKeyRef.current !== draftKey) return;
        setOptimisticCut(null);
        setActiveEditState((prev) => (prev && prev.target.id === cur.target.id
          ? {
              ...prev,
              submitting: false,
              error: e instanceof Error ? e.message : errorText(e),
              openedHistory: historyRef.current,
              openedTailId: itemsRef.current.at(-1)?.id ?? "",
            }
          : prev));
      } finally {
        editSubmitBusy.current = false;
      }
    })();
  }, [mid, sid, draftKey, rewindLive, session, assistant]);

  // Consume intents dispatched from ChatView before or after controller mount.
  const lastIntent = useRef<RewindEditIntent | null>(null);
  useEffect(() => {
    if (!intent || intent === lastIntent.current) return;
    lastIntent.current = intent;
    onIntentConsumed();
    switch (intent.kind) {
      case "edit":
        startInPlaceEdit(intent.msg, intent.editText);
        break;
      case "edit_last":
        startEditLast();
        break;
      case "open_branch":
        void openBranch({ group_id: intent.ref.group_id, branch_id: intent.ref.branch_id }).then((ok) => intent.resolve?.(ok));
        break;
      case "rewind_to":
        void runRewindTo({
          mid,
          sid,
          draftKey,
          items: itemsRef.current,
          messageId: intent.messageId,
          text: intent.text,
          restore: intent.restore,
          declared: rewindDeclared,
          assistant,
          allowImageOnly: editInPlaceCap,
          expectedHistory: historyRef.current || undefined,
        }).then((res) => {
          if (chatKeyRef.current === draftKey && res.branch_id) {
            setPendingSync({ key: draftKey, kind: "tail", branchId: res.branch_id });
          }
          intent.resolve();
        }, intent.reject);
        break;
    }
  }, [intent, onIntentConsumed, startInPlaceEdit, startEditLast, openBranch, mid, sid, draftKey, rewindDeclared, assistant, editInPlaceCap]);

  const projection = useMemo(
    () => projectBranchView({
      active_items: liveItems,
      active_feed: feed,
      tail_branches: detached ? [] : (tailBranches ?? []),
      branch_payloads: branchPayloads,
      selected_branch: visibleBranch,
    }),
    [liveItems, feed, detached, tailBranches, branchPayloads, visibleBranch],
  );

  const visibleItems = useMemo<Item[] | undefined>(() => {
    if (projection.viewing_history) return projection.visible_items;
    if (selectedBranch) return branchOpeningItems;
    if (!optimisticCut || optimisticCut.key !== draftKey) return undefined;
    return liveItems.filter((it) => {
      if (it.seq < optimisticCut.fromSeq) return true;
      if (!optimisticCut.hideTarget && it.id.split("#")[0] === optimisticCut.targetEntry) return true;
      return false;
    });
  }, [projection.viewing_history, projection.visible_items, selectedBranch, branchOpeningItems, optimisticCut, draftKey, liveItems]);

  const visibleFeed = useMemo<FeedItem[] | undefined>(() => {
    if (!projection.viewing_history) return undefined;
    const archivedFeed = normalizeBranchFeed(projection.active_payload?.feed, projection.visible_items, sid);
    const archivedIds = new Set(archivedFeed.map((f) => f.id));
    const prefixFeed = projection.visible_feed.filter((f): f is FeedItem => !archivedIds.has(f.id) && "conversation" in f);
    return [...prefixFeed, ...archivedFeed];
  }, [projection.viewing_history, projection.active_payload, projection.visible_items, projection.visible_feed, sid]);

  const editNode = useMemo<ReactNode>(() => (activeEdit ? (
    <InPlaceEditBubble
      mid={mid}
      sid={sid}
      initialText={activeEdit.target.editableText}
      quotes={activeEdit.target.quotes}
      assistant={assistant}
      hasImages={activeEdit.target.hasImages}
      turnsAfter={activeEdit.turnsAfter}
      backgroundTurnsAfter={activeEdit.backgroundTurnsAfter}
      submitting={activeEdit.submitting}
      error={activeEdit.error}
      branchChanged={activeEdit.branchChanged}
      onSubmit={submitInPlaceEdit}
      onCancel={cancelInPlaceEdit}
      onClearError={clearInPlaceEditError}
    />
  ) : undefined), [activeEdit, mid, sid, assistant, submitInPlaceEdit, cancelInPlaceEdit, clearInPlaceEditError]);

  const inPlaceEditActions = useMemo<ChatActions["inPlaceEdit"]>(() => (canRewind && !detached && !selectedBranch ? {
    targetId: activeEdit?.target.id,
    node: editNode,
    start: startInPlaceEdit,
  } : undefined), [canRewind, detached, selectedBranch, activeEdit?.target.id, editNode, startInPlaceEdit]);

  const switcherNodes = useMemo<Readonly<Record<string, ReactNode>> | undefined>(() => {
    const entries = Object.entries(projection.switchers);
    if (!entries.length) return undefined;
    const map: Record<string, ReactNode> = {};
    for (const [id, sw] of entries) {
      map[id] = <BranchSwitcherPill switcher={sw} loading={branchLoading} onSelect={onSelectBranch} />;
    }
    return map;
  }, [projection.switchers, branchLoading, onSelectBranch]);

  // The menu chunk reads this registry: items and checkpoints of this chat, and the turn a row picked for the rewind.
  // Opening the chat reads nothing from its computer; a menu that can rewind asks for the checkpoints (#36533).
  const checkpointsReadable = checkpointRewind && canRewind && !detached;
  useEffect(() => {
    if (!checkpointRewind) return;
    if (checkpointsReadable) watchCheckpointSession(draftKey, itemsRef.current, (signal) => loadCheckpoints(mid, sid, signal));
    else registerCheckpointSession(draftKey, itemsRef.current, []);
    return () => clearCheckpointSession(draftKey);
  }, [checkpointRewind, checkpointsReadable, draftKey, mid, sid]);

  useEffect(() => {
    if (checkpointRewind) setCheckpointItems(draftKey, liveItems);
  }, [checkpointRewind, draftKey, liveItems]);

  const snapshot = useMemo<RewindEditSnapshot>(() => ({
    key: draftKey,
    items: visibleItems,
    feed: visibleFeed,
    viewingHistory: Boolean(selectedBranch),
    composerLocked: Boolean(selectedBranch),
    banner: selectedBranch ? (
      <HistoryBranchBanner
        banner={projection.banner}
        loading={branchLoading}
        error={branchError}
        partial={projection.active_payload?.partial}
        onRetry={branchError ? () => void openBranch(selectedBranch, true) : undefined}
        onReturn={() => void openBranch(null)}
      />
    ) : null,
    readOnlyComposer: selectedBranch ? (
      <HistoryReadOnlyComposer banner={projection.banner} onReturn={() => void openBranch(null)} />
    ) : null,
    tailRow: projection.tail_disclosure ? (
      <RewoundTailRow count={projection.tail_disclosure.count} onOpen={openTailBranch} />
    ) : null,
    inPlaceEdit: inPlaceEditActions,
    branchSwitchers: switcherNodes,
    retrySendLabel: t("chat-rewind-edit.retry_send"),
    editingSubmitting: Boolean(activeEdit?.submitting),
  }), [
    draftKey,
    visibleItems,
    visibleFeed,
    projection,
    selectedBranch,
    branchLoading,
    branchError,
    openBranch,
    openTailBranch,
    inPlaceEditActions,
    switcherNodes,
    activeEdit?.submitting,
  ]);

  useEffect(() => {
    onState(snapshot);
  }, [onState, snapshot]);

  return null;
}
