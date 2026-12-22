// The bar under a finished turn's last reply (#5314), after cindy's MessageActionBar as it sits under an assistant
// message, at the owner's request (2026-11-12): Copy message (a ✓ once copied, the copy icon again on the next hover),
// Start a new session where the session can branch, ⋯ More message actions (Quote, Forward, Use as context), then when
// the reply was written ("5 minutes ago", the exact time as its tooltip). The pointer over the reply (the element the bar
// is in: MessageActions') or keyboard focus in the bar shows it; it stays REPLY_BAR_LINGER_MS after the pointer leaves,
// then fades (at once with reduced motion), and an open ⋯ menu keeps it. Narration inside a work summary and a reply
// still streaming have no bar: their right-click / long-press menu (MessageActions) has every action, and touch screens
// have MessageActions' copy + ⋯ row instead. The chat's latest finished reply (`pinned`, #15428) keeps the full bar
// visible at rest. After the time, what the exchange cost or its tokens, with cindy's usage card (TurnUsage, #5426).
// An open usage card keeps a historical bar visible. The bar watches the pointer itself, so its reply draws nothing
// again, and MessageActions loads the bar in a separate chunk.
// MessageActions' menus and text selection share this chunk when opened.
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../../i18n";
import { clock } from "../../../lib/format";
import { exactTime, relativeTime } from "../../../lib/relative-time";
import { Button, copyText, cx, Dialog, Menu, type MenuItem, Spinner, toast } from "../../../ui/atoms";
import { copyMarkdown } from "../../../ui/copyMarkdown";
import { Icon } from "../../../ui/icons";
import { REPLY_BAR_FADE_MS, REPLY_BAR_LINGER_MS } from "../../../ui/motion";
import { isNoHover } from "../../../ui/media-query";
import { mediaMatches, NARROW } from "../../../lib/viewport";
import { getPanel, openPanel } from "../../../lib/panel";
import type { ForwardPick } from "../../../lib/forward";
import type { Action } from "./MessageActions";
import { indexFooterActions } from "./message-action-model";
import { showsTurnUsage } from "./message-display-mode";
import { messageMoreVisibility, type MessageFooterEntryID, type ResolvedMessageFooterPlacements } from "../../chat/message-footer-placements";
import { TurnUsage } from "../../chat/TurnUsage";
import type { ReplyTranslation } from "../../../lib/reply-translation";
import { ReplyTranslationButton } from "../../chat/ReplyTranslationButton";
import { useChatActions, type ChatActions } from "../../chat/chat-actions";
import { starrable, useCanStar, useStarAccess, useStarMark, type StarOrigin, type StarSource } from "../../../lib/starred-rows";
import { addStar, removeStar } from "../../../lib/starred";
import { makePinExcerpt, toggleMessagePin, updatePinnedMessageText, useIsMessagePinned, type MessagePinSource } from "../../../lib/message-pins";
import { starUserText } from "../../chat/star-user-text";
import type { RewindRestore } from "../../../lib/rewind";
import { rewindBlockReasonText } from "../../../lib/rewind-edit";
import { addQuote } from "../../../lib/drafts";
import { whenComposer } from "../../../lib/link-more";
import { checkpointInSession, checkpointsUnreadable, checkpointsVersion, chooseCheckpointTurn, clearCheckpointTurn, requestCheckpoints, subscribeCheckpoints } from "../../../lib/rewind-checkpoints";

export { TurnUsage };

/** The left edge of what shows `el`: the nearest box that clips it sideways (the chat's scroller), or the window's. */
function shownLeft(el: HTMLElement): number {
  for (let box = el.parentElement; box; box = box.parentElement) {
    const style = getComputedStyle(box);
    if (style.overflowX !== "visible" || /paint|strict|content/.test(style.contain)) return Math.max(0, box.getBoundingClientRect().left);
  }
  return 0;
}

/** Place the hover bar beside your bubble (0.375rem away) only when it still exists and fits inside the chat. */
const noCheckpoints = () => () => {};
const noCheckpointsVersion = () => 0;

/** Asks for the chat's checkpoints while `ask` holds, and re-renders when they arrive (#36533). */
function useCheckpointsOnRequest(key: string | undefined, ask: boolean): void {
  const listen = Boolean(key && ask);
  useSyncExternalStore(listen ? subscribeCheckpoints : noCheckpoints, listen ? checkpointsVersion : noCheckpointsVersion);
  useEffect(() => {
    if (key && ask) requestCheckpoints(key);
  }, [key, ask]);
}

export function placeSideBar(row: HTMLElement, bar: HTMLElement, setBelow: (below: boolean) => void): void {
  if (!row.isConnected || !bar.isConnected) return;
  const gap = 0.375 * (parseFloat(getComputedStyle(document.documentElement).fontSize) || 16);
  setBelow(!(row.getBoundingClientRect().left - gap - bar.offsetWidth >= shownLeft(row)));
}

/** "Start a new session" (cindy's words; "Start a new chat" in a Persona conversation, `chat`), on the reply bar and at the
 *  end of a reply's right-click menu, when the session can fork and the reply is a transcript line of its own
 *  (`<uuid>#<n>`; lines without a uuid are `line<seq>`, which the node cannot find). */
export function moreActions(itemId: string | undefined, fork: ((itemId: string) => void) | undefined, chat?: boolean): Action[] {
  if (!itemId || !fork || itemId.startsWith("line") || !itemId.includes("#")) return [];
  return [
    // fork action bound by the message footer
    { key: "fork", label: t(chat ? "chat-messageactions.fork_chat" : "chat-messageactions.fork"), icon: "fork", onSelect: () => fork(itemId) },
  ];
}

/** "Send to main chat" on a reply in a Persona conversation's side chat (lib/side-chat.ts isAside): the reply goes into
 *  the composer of the conversation it was asked from as quoted context ("Use as context"'s card), never sent by itself.
 *  The side chat is read-only; this is how what it found gets back. On a narrow screen the panel closes so the composer
 *  it went to is in view. `load`: the reply's full text, when what shows is cut short or translated. */
export function sendToParentActions(text: string, chat: ChatActions | null, load?: () => string | Promise<string>): Action[] {
  const parent = chat?.parent;
  if (!chat || !parent || !text.trim()) return [];
  const label = t("side-question.insert");
  return [{
    key: "send-parent", label, icon: "forward",
    onSelect: () => {
      void Promise.resolve(load ? load() : text).catch(() => text).then((value) => {
        addQuote(parent.draftKey, { text: value || text, from: chat.title }, false);
        if (mediaMatches(NARROW)) openPanel(null);
        whenComposer(parent.draftKey, (composer) => composer.focus());
        toast(t("chat-teampanel.sent_to_parent"), "ok");
      });
    },
  }];
}

export function publishReviewActions(
  text: string,
  chat: ChatActions | null,
  load?: () => string | Promise<string>,
  itemId?: string,
): Action[] {
  const publish = chat?.publishReview;
  if (!publish || !text.trim()) return [];
  return [
    {
      key: "publish-review",
      label: t("review-sharing.action"),
      icon: "external",
      onSelect: () => {
        void Promise.resolve(load ? load() : text).catch(() => text).then((value) => {
          publish({ markdown: value || text, itemId });
        });
      },
    },
  ];
}

/** Selection is opened from a message action, never drawn on the first screen. */
export function SelectMessageText({ open, onClose, text, load, plain }: { open: boolean; onClose: () => void; text: string; load?: () => Promise<string>; plain?: boolean }) {
  const [loaded, setLoaded] = useState<{ src: string; text: string } | null>(null);
  useEffect(() => {
    if (!open || !load) return;
    let active = true;
    void load().then((resolved) => {
      if (active) setLoaded({ src: text, text: resolved });
    }, () => {});
    return () => { active = false; };
  }, [open, load, text]);
  const shown = loaded?.src === text ? loaded.text : text;
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("chat-messageactions.select_text")}
      footer={
        <>
          {/* closes the text-selection dialog */}
          <Button tone="quiet" onClick={onClose}>{t("chat-messageactions.done")}</Button>
          {/* copies the contents of the text-selection dialog */}
          <Button tone="primary" onClick={() => { void copyMessage(shown, plain); onClose(); }}>{t("chat-messageactions.copy_all")}</Button>
        </>
      }
    >
      <div className="max-h-[50vh] overflow-y-auto text-sm leading-relaxed whitespace-pre-wrap text-ink select-text [overflow-wrap:anywhere]">{shown}</div>
    </Dialog>
  );
}

/** "Save as Prompt…" on a message of yours (#7329): the saved prompt editor over the page, filled with its words (a chunk of
 *  its own, settings/SavedPromptDialog). */
export function savePromptActions(text: string): Action[] {
  if (!text.trim()) return [];
  return [
    // saved-prompt action bound by the message footer
    {
      key: "save-prompt", label: t("chat-messageactions.save_as_prompt"), icon: "book",
      onSelect: () => import("../../settings/SavedPromptDialog").then(
        (m) => m.openSavedPromptDialog(text),
        (e: unknown) => toast(e instanceof Error ? e.message : String(e), "error"), // the chunk would not load
      ),
    },
  ];
}

/** "Share as image" (#26108): opens the unified share-image preview for a single assistant reply or user message. */
export function shareImageActions(chat: ChatActions | null, pick: ForwardPick | undefined, text: string, imageOnly?: boolean): Action[] {
  const share = chat?.shareImage;
  if (!share || !pick || imageOnly || !text.trim()) return [];
  return [
    // share-image action bound by the message footer
    { key: "share-image", label: t("chat-messageactions.share_image"), icon: "image", onSelect: () => share(pick) },
  ];
}

function insertShareImage(items: Action[], share: Action[]): Action[] {
  if (!share.length) return items;
  const forwardIdx = items.findIndex((a) => a.key === "forward");
  return forwardIdx >= 0
    ? [...items.slice(0, forwardIdx + 1), ...share, ...items.slice(forwardIdx + 1)]
    : [...items, ...share];
}

/** "Delete", last and in red, on a message only on this device (#4626, the apps' long press): in the right-click / long-press
 *  menu, and for your own bubbles in ⋯. */
export function deleteActions(onDelete: (() => void) | undefined): Action[] {
  return onDelete ? [
    // deletes the outbox message from its own menu
    { key: "delete", label: t("chat-outboxbubbles.delete"), icon: "trash", danger: true, onSelect: onDelete },
  ] : [];
}

type Rewind = NonNullable<ChatActions["rewind"]>;

/** "Rewind to here" (#2436) on a message of yours: "Conversation only" / "Code and conversation", the second asking again (it puts files back too). Off
 *  with the reason as its hint while the session cannot ("Claude only", "Working"…). Each choice waits for the node inside the
 *  menu (it drives Claude's own /rewind, up to a minute) and shows the failure there. */
export function rewindActions(
  messageId: string | undefined,
  text: string,
  rewind: {
    block: string; code?: boolean; assistant?: boolean; allowImageOnly?: boolean;
    /** This chat's checkpoint for the message, when the Labs switch is on and the node has one. */
    checkpoint?: { turn: number; changed: number } | null;
    /** Git could not read this chat's checkpoints, so the code choice says so instead of offering one (#36558). */
    checkpointsUnreadable?: boolean;
    checkpointKey?: string;
    checkpointFork?: (turn: number) => void;
    run: Rewind["run"];
  } | undefined,
): Action[] {
  if (!messageId || !rewind || (!text.trim() && !rewind.allowImageOnly)) return [];
  const go = (restore: RewindRestore) => () => {
    if (rewind.checkpointKey) clearCheckpointTurn(rewind.checkpointKey);
    return rewind.run(messageId, text, restore);
  };
  const blockText = rewind.block ? rewindBlockReasonText(rewind.block) : "";
  const canCode = rewind.code !== false && !rewind.assistant;
  const checkpoint = canCode ? rewind.checkpoint : undefined;
  const codeChoice =
    // restores files and conversation from the rewind submenu
    {
    key: "rewind-code",
    label: checkpoint ? t("rewind.code_checkpoint_and_conversation") : t("rewind.code_and_conversation"),
    ...(checkpoint?.changed
      ? { detail: t("rewind.checkpoint_detail", { turn: checkpoint.turn, files: checkpoint.changed }) }
      : checkpoint
        ? { detail: t("rewind.checkpoint_detail_empty", { turn: checkpoint.turn }) }
        : rewind.checkpointsUnreadable
          ? { detail: t("rewind.checkpoints_unreadable") }
          : {}),
    danger: true,
    confirm: checkpoint ? t("rewind.confirm_checkpoint_code") : t("rewind.confirm_code"),
    inline: true,
    onSelect: () => {
      if (!checkpoint) return go("code_and_conversation")();
      if (rewind.checkpointKey) chooseCheckpointTurn(rewind.checkpointKey, checkpoint.turn);
      return rewind.run(messageId, text, "code_and_conversation");
    },
  };
  const confirm = () => {
    if (checkpoint && rewind.checkpointFork) void rewind.checkpointFork(checkpoint.turn);
  };
  const forkChoice =
    // forks the checkpoint into an isolated worktree and starts a candidate session
    checkpoint && rewind.checkpointFork
      ? {
        key: "rewind-fork",
        label: t("rewind.fork_from_checkpoint"),
        ...(checkpoint.changed
          ? { detail: t("rewind.checkpoint_detail", { turn: checkpoint.turn, files: checkpoint.changed }) }
          : { detail: t("rewind.checkpoint_detail_empty", { turn: checkpoint.turn }) }),
        inline: true,
        onSelect: confirm,
      }
      : null;
  return [
    // rewind submenu for the current message
    {
      key: "rewind",
      label: t("rewind.menu"),
      icon: "undo",
      hint: blockText || undefined,
      disabled: Boolean(blockText),
      onSelect: () => {},
      children: [
        // restores the conversation from the rewind submenu
        {
          key: "rewind-conversation",
          label: t("rewind.conversation"),
          detail: rewind.assistant ? t("chat-rewind-edit.rewind_assistant_note") : undefined,
          inline: true,
          onSelect: go("conversation"),
        },
        ...(canCode ? [codeChoice] : []),
        ...(forkChoice ? [forkChoice] : []),
      ],
    },
  ];
}

const NO_STORE = () => () => {};

/** `live`'s value while `open` (a menu that shows it), `closed` otherwise: a closed menu does not render again when it
 *  changes (why "Rewind to here" is off changes each time the session starts or stops working). */
function useWhileOpen(live: Rewind["block"] | undefined, open: boolean, closed: string): string {
  const on = open ? live : undefined;
  const get = on ? on.get : () => closed;
  return useSyncExternalStore(on ? on.subscribe : NO_STORE, get, get);
}

function starSource(origin: StarOrigin | undefined, chat: ChatActions | null): StarSource | undefined {
  if (!chat || !starrable(origin)) return undefined;
  return {
    machine_id: origin.mid, session_id: origin.sid, item_id: origin.item,
    conversation: chat.assistant ? "assistant" : "agent",
    source_fingerprint: origin.fingerprint,
  };
}

export function StarAvailability({ origin, chat, report }: { origin: StarOrigin; chat: ChatActions | null; report: (available: "read" | "write" | null) => void }) {
  const available = useStarAccess();
  useEffect(() => { report(available && chat && starrable(origin) ? available : null); }, [available, chat, origin, report]);
  return null;
}

export function StarBadge({ origin }: { origin: StarOrigin }) {
  const mark = useStarMark(starSource(origin, useChatActions()));
  if (!mark.id && !mark.pending) return null;
  return (
    <span className="pointer-events-none absolute -top-2 right-0 z-10 inline-flex items-center rounded-full bg-surface p-0.5 text-accent-ink" role="status"
      aria-label={t(mark.pending ? "starred.saving" : "starred.marked")} data-star-mark={mark.pending ?? "saved"}>
      {mark.pending ? <Spinner size={12} /> : <Icon name="star" className="fill-current" size={12} />}
    </span>
  );
}

/** Corner badge cluster showing pinned anchor and/or global star side by side without overlapping. */
export function MessageMarks({ star, pin }: { star?: StarOrigin; pin?: MessagePinSource }) {
  const starMark = useStarMark(starSource(star, useChatActions()));
  const pinned = useIsMessagePinned(pin?.mid, pin?.sid, pin?.id);
  const showStar = Boolean(star && (starMark.id || starMark.pending));
  if (!pinned && !showStar) return null;
  return (
    <span className="pointer-events-none absolute -top-2 right-0 z-10 inline-flex items-center gap-1">
      {pinned && (
        <span
          className="inline-flex items-center rounded-full bg-surface p-0.5 text-accent-ink shadow-hairline"
          role="status"
          aria-label={t("chat-messagepins.pinned_badge")}
          data-pin-mark="pinned"
        >
          <Icon name="pin" className="fill-current" size={12} />
        </span>
      )}
      {showStar && (
        <span
          className="inline-flex items-center rounded-full bg-surface p-0.5 text-accent-ink"
          role="status"
          aria-label={t(starMark.pending ? "starred.saving" : "starred.marked")}
          data-star-mark={starMark.pending ?? "saved"}
        >
          {starMark.pending ? <Spinner size={12} /> : <Icon name="star" className="fill-current" size={12} />}
        </span>
      )}
    </span>
  );
}

function usePinControl(pin: MessagePinSource | undefined, text: string, loadFull: (() => Promise<string>) | undefined) {
  const pinned = useIsMessagePinned(pin?.mid, pin?.sid, pin?.id);
  if (!pin || !text.trim()) return null;
  const label = t(pinned ? "chat-messagepins.unpin" : "chat-messagepins.pin");
  const toggle = () => {
    const result = toggleMessagePin(pin, text);
    if (result.action === "limit") {
      toast(t("chat-messagepins.limit_reached", { max: result.max }), "info");
      return;
    }
    if (result.action === "pinned" && loadFull) {
      void loadFull().then((fullText) => {
        if (fullText) updatePinnedMessageText(pin.mid, pin.sid, pin.id, fullText);
      }, () => {});
    }
  };
  const action: Action = { key: "pin", label, icon: "pin", onSelect: toggle };
  return { pinned, label, toggle, action };
}

function sideReadAction(
  pin: MessagePinSource | undefined,
  text: string,
  ts: string | undefined,
  loadFull: (() => Promise<string>) | undefined,
  chat: ChatActions | null,
): Action | null {
  if (!pin || !text.trim()) return null;
  const label = t("chat-messagepins.open_side_panel");
  const open = () => {
    const targetTs = pin.ts ?? ts;
    const speaker = pin.role === "assistant" ? chat?.speaker : undefined;
    openPanel(
      {
        kind: "message",
        mid: pin.mid,
        sid: pin.sid,
        id: pin.id,
        lineId: pin.lineId,
        role: pin.role,
        text,
        excerpt: makePinExcerpt(text),
        ts: targetTs,
        speaker,
      },
      { push: false },
    );
    if (loadFull) {
      void loadFull().then((fullText) => {
        if (!fullText) return;
        updatePinnedMessageText(pin.mid, pin.sid, pin.id, fullText);
        const cur = getPanel();
        if (cur?.kind === "message" && cur.mid === pin.mid && cur.sid === pin.sid && cur.id === pin.id && cur.text !== fullText) {
          openPanel({ ...cur, text: fullText, excerpt: makePinExcerpt(fullText) }, { replace: true });
        }
      }, () => {});
    }
  };
  return { key: "side-read", label, icon: "sidebar", onSelect: open };
}

function useStarAction(origin: StarOrigin | undefined, text: string, ts: string | undefined, isUser: boolean, load: (() => Promise<string>) | undefined): Action[] {
  const chat = useChatActions();
  const source = starSource(origin, chat);
  const mark = useStarMark(source);
  const allowed = useCanStar();
  if (!chat || !source || !allowed || !text.trim()) return [];
  return [
    // star action bound by the message footer
    {
      key: "star", label: t(mark.id ? "starred.unstar" : "starred.star"), icon: "star", disabled: Boolean(mark.pending),
      onSelect: () => {
        if (mark.id) void removeStar({ ...source, id: mark.id });
        else {
          const seq = origin?.seq ?? origin?.userInputs?.[0]?.seq;
          void addStar({
            ...source, role: isUser ? "user" : "assistant", source_manager: chat.sourceManager,
            title: chat.title, speaker: isUser ? "" : chat.speaker,
            seq: typeof seq === "number" && Number.isSafeInteger(seq) && seq > 0 ? seq : undefined,
            written_at: ts && Number.isFinite(Date.parse(ts)) ? new Date(ts).toISOString() : undefined, text,
          }, load ?? starUserText(origin));
        }
      },
    },
  ];
}

// Desktop More and the touch / context menu share eligibility. A missing choice
// retains the released shortcuts, including the two inline side-chat buttons.
function messageOverflowActions(
  { placements, chat, text, isUser, itemId, load, side, pick, surface }: {
    placements?: ResolvedMessageFooterPlacements;
    chat: ChatActions | null;
    text: string;
    isUser?: boolean;
    itemId?: string;
    load?: () => string | Promise<string>;
    side: Action | null;
    pick?: ForwardPick;
    surface: "desktop" | "context" | "side";
  },
) {
  const parent = messageMoreVisibility(placements, "core/message.send-to-parent", surface);
  const promote = messageMoreVisibility(placements, "core/message.promote-side-question", surface);
  const select = messageMoreVisibility(placements, "core/message.pick-for-forward", surface);
  const send = chat?.forward;
  const sideActions = side && messageMoreVisibility(placements, "core/message.read-side-threads", surface) !== "hidden" ? [side] : [];
  const parentActions = !isUser && parent !== "hidden" ? sendToParentActions(text, chat, load) : [];
  const promoteActions: Action[] = !isUser && chat?.promoteSideQuestion && promote !== "hidden"
    ? [{ key: "promote-side", label: t("side-question.promote"), icon: "fork", onSelect: chat.promoteSideQuestion }]
    : [];
  const reviewActions = !isUser && messageMoreVisibility(placements, "core/message.publish-review", surface) !== "hidden"
    ? publishReviewActions(text, chat, load, itemId) : [];
  const pickActions: MenuItem[] = send && pick && !chat?.pick && select !== "hidden"
    ? [{ key: "pick", label: t("chat-messageactions.pick"), icon: "check", divider: true, onSelect: () => send(pick, true) }]
    : [];
  return {
    sideActions,
    replyActions: [...parentActions, ...promoteActions, ...reviewActions],
    pickActions,
    inlineParents: parent === "pinned" ? parentActions : [],
    inlinePromote: promote === "pinned" && !isUser,
  };
}

/** Menu-only actions and their live disabled reasons load with the existing reply controls, not the transcript. */
export function MessageMenu({ anchor, onClose, primary: actions, itemId, text, rewindText, messageId, isUser, onDelete, more, onSelectText, onScrollToTop, pick, star, pin, loadStar, ts, beforeCompact, retiredSegment, imageOnly, inPlaceEdit, placements }: {
  anchor: HTMLElement | { x: number; y: number };
  onClose: () => void;
  primary: Action[];
  itemId?: string;
  text: string;
  rewindText: string;
  messageId?: string;
  isUser?: boolean;
  onDelete?: () => void;
  more?: boolean;
  onSelectText: () => void;
  onScrollToTop?: () => void;
  pick?: ForwardPick;
  star?: StarOrigin;
  pin?: MessagePinSource;
  loadStar?: () => Promise<string>;
  ts?: string;
  beforeCompact?: boolean;
  retiredSegment?: boolean;
  imageOnly?: boolean;
  inPlaceEdit?: boolean;
  placements?: ResolvedMessageFooterPlacements;
}) {
  const chat = useChatActions();
  const pinControl = usePinControl(pin, text, loadStar);
  const { sideActions, replyActions, pickActions } = messageOverflowActions({
    placements, chat, text, isUser, itemId, load: loadStar, pick,
    side: sideReadAction(pin, text, ts, loadStar, chat), surface: more ? "side" : "context",
  });
  const rewind = isUser && !chat?.viewingHistory ? chat?.rewind : undefined;
  useCheckpointsOnRequest(chat?.draftKey, Boolean(rewind && messageId));
  const liveBlock = useWhileOpen(rewind?.block, true, "");
  const rewindBlock = retiredSegment ? "retired_segment" : beforeCompact ? "before_compact" : liveBlock;
  const liveBlockText = liveBlock ? rewindBlockReasonText(liveBlock) : "";
  const starActions = useStarAction(star, text, ts, Boolean(isUser), loadStar);
  const forkActions = moreActions(itemId, chat?.fork, chat?.assistant);
  const saveActions = isUser && chat?.canCompose && !chat?.viewingHistory ? savePromptActions(text) : [];
  const shareActions = shareImageActions(chat, pick, text, imageOnly);
  const delActions = deleteActions(onDelete);
  const basePrimary = (more && !placements?.live ? actions.filter((a) => a.key === "forward" || a.key === "context") : [...actions]).map((a) =>
    a.key === "edit" && inPlaceEdit && liveBlockText
      ? { ...a, disabled: true, hint: liveBlockText }
      : a,
  );
  let primary: Action[];
  let extras: Action[];
  if (placements?.live) {
    const scrollAction: Action | undefined = onScrollToTop
      ? (
        // scroll-to-top action bound by the message footer
        { key: "scroll-to-top", label: t("chat-messageactions.scroll_to_top"), icon: "arrowUp", onSelect: onScrollToTop }
      )
      : undefined;
    const selectAction: Action | undefined = !more && !imageOnly && Boolean(text.trim()) && isNoHover()
      ? (
        // opens native text selection from the message menu
        { key: "select", label: t("chat-messageactions.select_text"), icon: "read", onSelect: onSelectText }
      )
      : undefined;
    const managedById = indexFooterActions([
      ...basePrimary,
      ...shareActions,
      ...(pinControl ? [pinControl.action] : []),
      ...starActions,
      ...forkActions,
      ...saveActions,
      ...(scrollAction ? [scrollAction] : []),
      ...(selectAction ? [selectAction] : []),
      ...delActions,
    ]);
    const orderIds = more ? placements.more : placements.order.filter((id) => placements.visibility[id] !== "hidden");
    const orderIndex = new Map<MessageFooterEntryID, number>(orderIds.map((id, idx) => [id, idx]));
    const rewindBase = rewindActions(
      messageId,
      rewindText,
      rewind && {
        block: rewindBlock,
        code: rewind.code,
        assistant: rewind.assistant ?? chat?.assistant,
        allowImageOnly: Boolean(imageOnly && rewind.editInPlace),
        checkpoint: messageId && chat?.draftKey ? checkpointInSession(chat.draftKey, messageId) : null,
        checkpointsUnreadable: Boolean(chat?.draftKey && checkpointsUnreadable(chat.draftKey)),
        checkpointKey: chat?.draftKey, checkpointFork: rewind.checkpointFork, run: rewind.run,
      },
    )[0];
    const rewindChildPlacement = (key: string): MessageFooterEntryID | undefined =>
      key === "rewind-conversation" ? "core/message.rewind-conversation"
        : key === "rewind-code" ? "core/message.rewind-code"
          : key === "rewind-fork" ? "core/message.rewind-fork"
            : undefined;
    const rewindChildren = (Array.isArray(rewindBase?.children) ? rewindBase.children : [])
      .filter((child) => {
        const pid = rewindChildPlacement(child.key);
        return Boolean(pid && orderIndex.has(pid));
      })
      .sort((a, b) => (orderIndex.get(rewindChildPlacement(a.key)!) ?? 0) - (orderIndex.get(rewindChildPlacement(b.key)!) ?? 0));
    const rewindSubmenu: Action | undefined = rewindBase && rewindChildren.length > 0
      ? { ...rewindBase, children: rewindChildren }
      : undefined;
    const selectAdopted = placements.adopted.has("core/message.select-text");
    const managedOrdered: Action[] = [];
    let rewindEmitted = false;
    for (const id of orderIds) {
      if (id === "core/message.rewind-conversation" || id === "core/message.rewind-code" || id === "core/message.rewind-fork") {
        if (rewindSubmenu && !rewindEmitted) {
          managedOrdered.push(rewindSubmenu);
          rewindEmitted = true;
        }
        continue;
      }
      if (id === "core/message.select-text" && !selectAdopted) continue;
      const found = managedById.get(id);
      if (found) managedOrdered.push(found);
    }
    primary = managedOrdered;
    if (selectAction && !selectAdopted) {
      const insertAt = primary[0]?.key === "copy" ? 1 : 0;
      primary.splice(insertAt, 0, selectAction);
    }
    extras = [
      ...sideActions,
      ...replyActions,
    ];
  } else {
    primary = insertShareImage(basePrimary, shareActions);
    if (!more && !imageOnly && isNoHover()) primary.splice(1, 0,
      // opens native text selection from the bundled message menu
      { key: "select", label: t("chat-messageactions.select_text"), icon: "read", onSelect: onSelectText },
    );
    extras = [
      ...(pinControl ? [pinControl.action] : []),
      ...sideActions,
      ...starActions,
      ...forkActions,
      ...replyActions,
      ...rewindActions(messageId, rewindText, rewind && { block: rewindBlock, code: rewind.code, assistant: rewind.assistant ?? chat?.assistant, allowImageOnly: Boolean(imageOnly && rewind.editInPlace),
        checkpoint: messageId && chat?.draftKey ? checkpointInSession(chat.draftKey, messageId) : null,
        checkpointsUnreadable: Boolean(chat?.draftKey && checkpointsUnreadable(chat.draftKey)),
        checkpointKey: chat?.draftKey, checkpointFork: rewind.checkpointFork, run: rewind.run }),
      ...saveActions,
      ...delActions,
    ];
  }
  const items: MenuItem[] = [...primary, ...extras].map((a, i) => ({ ...a, divider: i === primary.length && i > 0 }));
  items.push(...pickActions);
  if (!items.length) return null;
  return (
    // renders the message menu with projected footer entries
    <Menu
      anchor={anchor instanceof HTMLElement ? anchor : null}
      point={anchor instanceof HTMLElement ? undefined : anchor}
      onClose={onClose}
      items={items}
      side={more ? "top" : undefined}
      width={items.some((i) => i.hint) ? 200 : 168}
    />
  );
}

/** How often the time updates on the pinned reply or while the pointer is over a historical reply (cindy's 30 s). */
const TIME_TICK_MS = 30_000;

const BUTTON = "flex size-6 shrink-0 items-center justify-center rounded-full transition-colors hover:bg-hover-2";

/** Lazy button for a promoted (`pinned`) bubble side-bar action (`share-image`, `save-as-prompt`, `pin`, `star`, `fork`, `select-text`, `rewind-*`, `delete`). */
export function SideBarExtraButton({
  id,
  text,
  ts,
  itemId,
  messageId,
  rewindText = text,
  beforeCompact,
  retiredSegment,
  imageOnly,
  isUser,
  pick,
  star,
  pin,
  loadStar,
  onDelete,
  onSelectText,
}: {
  id: MessageFooterEntryID;
  text: string;
  ts?: string;
  itemId?: string;
  messageId?: string;
  rewindText?: string;
  beforeCompact?: boolean;
  retiredSegment?: boolean;
  imageOnly?: boolean;
  isUser?: boolean;
  pick?: ForwardPick;
  star?: StarOrigin;
  pin?: MessagePinSource;
  loadStar?: () => Promise<string>;
  onDelete?: () => void;
  onSelectText?: () => void;
}) {
  const chat = useChatActions();
  const pinControl = usePinControl(pin, text, loadStar);
  const starAction = useStarAction(star, text, ts, Boolean(isUser), loadStar)[0];
  const branch = moreActions(itemId, chat?.fork, chat?.assistant)[0];
  const shareAction = shareImageActions(chat, pick, text, imageOnly)[0];
  const saveAction = isUser && chat?.canCompose && !chat?.viewingHistory ? savePromptActions(text)[0] : undefined;
  const delAction = deleteActions(onDelete)[0];
  const isRewind = id === "core/message.rewind-conversation" || id === "core/message.rewind-code" || id === "core/message.rewind-fork";
  const rewind = isRewind && isUser && !chat?.viewingHistory ? chat?.rewind : undefined;
  const liveBlock = useWhileOpen(rewind?.block, isRewind, "");
  const rewindBlock = retiredSegment ? "retired_segment" : beforeCompact ? "before_compact" : liveBlock;
  const rewindBlockText = rewindBlock ? rewindBlockReasonText(rewindBlock) : "";
  const canRewindText = Boolean(messageId && rewind && (rewindText.trim() || (imageOnly && rewind.editInPlace)));
  const canRewindCode = Boolean(canRewindText && rewind && rewind.code !== false && !(rewind.assistant ?? chat?.assistant));
  useCheckpointsOnRequest(chat?.draftKey, id === "core/message.rewind-fork" && Boolean(canRewindText && rewind?.checkpointFork));
  const [confirmAnchor, setConfirmAnchor] = useState<HTMLElement | null>(null);

  if (id === "core/message.pin") {
    if (!pinControl) return null;
    return (
      // projected pin action on the message bubble
      <button
        type="button"
        data-ui-placement={id}
        data-pin-toggle
        aria-pressed={pinControl.pinned}
        aria-label={pinControl.label}
        title={pinControl.label}
        onClick={pinControl.toggle}
        className={cx(
          "flex size-6 items-center justify-center rounded-chip transition-colors hover:bg-hover-2",
          pinControl.pinned ? "text-accent-ink" : "text-ink-3 hover:text-ink-2",
        )}
      >
        <Icon name="pin" size={14} className={pinControl.pinned ? "fill-current" : undefined} />
      </button>
    );
  }
  if (id === "core/message.select-text") {
    if (!onSelectText) return null;
    const label = t("chat-messageactions.select_text");
    return (
      // projected text-selection shortcut on the message bubble
      <button
        type="button"
        data-ui-placement={id}
        aria-label={label}
        title={label}
        onClick={onSelectText}
        className="flex size-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
      >
        <Icon name="read" size={14} />
      </button>
    );
  }
  if (id === "core/message.rewind-conversation") {
    if (!canRewindText || !rewind || !messageId) return null;
    const label = t("rewind.conversation");
    return (
      // projected conversation-rewind shortcut on the message bubble
      <button
        type="button"
        data-ui-placement={id}
        aria-label={label}
        title={rewindBlockText || label}
        disabled={Boolean(rewindBlockText)}
        onClick={() => void rewind.run(messageId, rewindText, "conversation")}
        className="flex size-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2 disabled:opacity-50"
      >
        <Icon name="undo" size={14} />
      </button>
    );
  }
  if (id === "core/message.rewind-fork") {
    const checkpoint = messageId && chat?.draftKey ? checkpointInSession(chat.draftKey, messageId) : null;
    if (!checkpoint || !rewind?.checkpointFork || !messageId) return null;
    const label = t("rewind.fork_from_checkpoint");
    const confirm = () => {
      rewind.checkpointFork?.(checkpoint.turn);
    };
    return (
      // projected checkpoint-fork shortcut on the message bubble
      <button
        type="button"
        data-ui-placement={id}
        aria-label={label}
        title={rewindBlockText || label}
        disabled={Boolean(rewindBlockText)}
        onClick={confirm}
        className="flex size-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2 disabled:opacity-50"
      >
        <Icon name="fork" size={14} />
      </button>
    );
  }
  if (id === "core/message.rewind-code") {
    if (!canRewindCode || !rewind || !messageId) return null;
    const label = t("rewind.code_and_conversation");
    return (
      <>
        {/* projected code-rewind shortcut with confirmation popover */}
        <button
          type="button"
          data-ui-placement={id}
          aria-label={label}
          title={rewindBlockText || label}
          aria-haspopup="menu"
          aria-expanded={Boolean(confirmAnchor)}
          disabled={Boolean(rewindBlockText)}
          onClick={(e) => setConfirmAnchor(confirmAnchor ? null : e.currentTarget)}
          className="flex size-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 hover:text-red disabled:opacity-50"
        >
          <Icon name="undo" size={14} />
        </button>
        {confirmAnchor && (
          // confirmation menu for destructive projected code rewind
          <Menu
            anchor={confirmAnchor}
            onClose={() => setConfirmAnchor(null)}
            side="top"
            width={200}
            items={[
              // confirms file and conversation restoration from pinned shortcut
              {
                key: "rewind-code",
                label,
                danger: true,
                confirm: t("rewind.confirm_code"),
                inline: true,
                onSelect: () => rewind.run(messageId, rewindText, "code_and_conversation"),
              },
            ]}
          />
        )}
      </>
    );
  }
  const action =
    id === "core/message.share-image" ? shareAction
      : id === "core/message.save-as-prompt" ? saveAction
        : id === "core/message.star" ? starAction
          : id === "core/message.fork" ? branch
            : id === "core/message.delete" ? delAction
              : undefined;
  if (!action) return null;
  return (
    // renders a projected shortcut on the message bubble
    <button
      type="button"
      data-ui-placement={id}
      aria-label={action.label}
      title={action.label}
      disabled={action.disabled}
      onClick={() => void action.onSelect()}
      className={cx(
        "flex size-6 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-hover-2 disabled:opacity-50",
        action.danger ? "hover:text-red" : "hover:text-ink-2",
      )}
    >
      <Icon name={action.icon} size={14} />
    </button>
  );
}

/** Chat replies carry semantic HTML, while a user's literal input still copies as typed. */
export function copyMessage(value: string | Promise<string>, plain = false, quiet = false): Promise<boolean> {
  if (!plain) return copyMarkdown(value, quiet);
  return typeof value === "string" ? copyText(value) : value.then((text) => copyText(text));
}

/** The touch controls load with the reply's copy handler, with a reserved row in MessageActions. */
export function TouchReplyBar({ text = "", copy, menuOpen, onMore, ts, itemId, isUser, pick, actions = [], star, pin, loadStar, usage, usageMs, ttftMs, persona, model, onPriced, translation, onSelectText, onDelete, placements }: {
  text?: string;
  copy: () => Promise<boolean>;
  menuOpen: boolean;
  onMore: (anchor: HTMLElement) => void;
  ts?: string;
  itemId?: string;
  isUser?: boolean;
  pick?: ForwardPick;
  actions?: Action[];
  star?: StarOrigin;
  pin?: MessagePinSource;
  loadStar?: () => Promise<string>;
  usage?: string;
  usageMs?: number;
  ttftMs?: number;
  persona?: boolean;
  /** TurnUsage's: the model that wrote the reply, and whether the exchange has its cost card. */
  model?: string;
  onPriced?: (priced: boolean | undefined) => void;
  translation?: ReplyTranslation;
  onSelectText?: () => void;
  onDelete?: () => void;
  placements?: ResolvedMessageFooterPlacements;
}) {
  const chat = useChatActions();
  const branch = moreActions(itemId, chat?.fork, chat?.assistant)[0];
  const pinControl = usePinControl(pin, text, loadStar);
  const starAction = useStarAction(star, text, ts, Boolean(isUser), loadStar)[0];
  const shareImageAction = shareImageActions(chat, pick, text)[0];
  const savePromptAction = isUser && chat?.canCompose && !chat?.viewingHistory ? savePromptActions(text)[0] : undefined;
  const deleteAction = deleteActions(onDelete)[0];
  const button = "touch-hit flex size-6 items-center justify-center rounded-chip text-ink-3";

  if (!placements?.live) {
    return (
      <div data-reply-touch-bar className="mt-1 flex h-6 items-center gap-5">
        {/* bundled rendering for the registered copy action */}
        <button type="button" aria-label={t("chat-messageactions.copy_reply")} title={t("chat-messageactions.copy")} onClick={copy} className={button}>
          <Icon name="copy" size={14} />
        </button>
        {translation && <ReplyTranslationButton translation={translation} touch />}
        {/* opens overflow for the bundled touch footer */}
        <button type="button" aria-label={t("chat-messageactions.more")} title={t("chat-messageactions.more")}
          aria-haspopup="menu" aria-expanded={menuOpen} onClick={(event) => onMore(event.currentTarget)} className={button}
        >
          <Icon name="more" size={14} />
        </button>
        {ts && <span data-latest-time className="-ml-3 text-xs whitespace-nowrap text-ink-3 tabular-nums">{clock(ts)}</span>}
        {usage && <TurnUsage usage={usage} ms={usageMs} ttftMs={ttftMs} persona={persona} model={model} onPriced={onPriced} touch />}
      </div>
    );
  }

  const quoteAction = actions.find((a) => a.key === "quote");
  const forwardAction = actions.find((a) => a.key === "forward");
  const contextAction = actions.find((a) => a.key === "context");
  const editAction = actions.find((a) => a.key === "edit");
  const showTurnUsage = showsTurnUsage(placements);
  const renderPinnedTouch = (id: MessageFooterEntryID) => {
    switch (id) {
      case "core/message.copy":
        return (
          // projected copy action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={t("chat-messageactions.copy_reply")} title={t("chat-messageactions.copy")} onClick={copy} className={button}>
            <Icon name="copy" size={14} />
          </button>
        );
      case "core/message.fork":
        return branch ? (
          // projected fork action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={branch.label} title={branch.label} onClick={() => void branch.onSelect()} className={button}>
            <Icon name={branch.icon} size={14} />
          </button>
        ) : null;
      case "core/message.quote":
        return quoteAction ? (
          // projected quote action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={quoteAction.label} title={quoteAction.label} onClick={() => void quoteAction.onSelect()} className={button}>
            <Icon name={quoteAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.translate":
        return translation ? <ReplyTranslationButton key={id} translation={translation} touch /> : null;
      case "core/message.pin":
        return pinControl ? (
          // projected pin action on the touch footer
          <button key={id} type="button" data-ui-placement={id} data-pin-toggle aria-pressed={pinControl.pinned} aria-label={pinControl.label} title={pinControl.label} onClick={pinControl.toggle}
            className={cx(button, pinControl.pinned && "text-accent-ink")}>
            <Icon name="pin" size={14} className={pinControl.pinned ? "fill-current" : undefined} />
          </button>
        ) : null;
      case "core/message.forward":
        return forwardAction ? (
          // projected forward action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={forwardAction.label} title={forwardAction.label} onClick={() => void forwardAction.onSelect()} className={button}>
            <Icon name={forwardAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.share-image":
        return shareImageAction ? (
          // projected share-image action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={shareImageAction.label} title={shareImageAction.label} onClick={() => void shareImageAction.onSelect()} className={button}>
            <Icon name={shareImageAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.star":
        return starAction ? (
          // projected star action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={starAction.label} title={starAction.label} disabled={starAction.disabled} onClick={() => void starAction.onSelect()} className={button}>
            <Icon name={starAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.save-as-prompt":
        return savePromptAction ? (
          // projected saved-prompt action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={savePromptAction.label} title={savePromptAction.label} onClick={() => void savePromptAction.onSelect()} className={button}>
            <Icon name={savePromptAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.edit":
        return editAction ? (
          // projected edit action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={editAction.label} title={editAction.label} onClick={() => void editAction.onSelect()} className={button}>
            <Icon name={editAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.select-text":
        return onSelectText ? (
          // projected text-selection action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={t("chat-messageactions.select_text")} title={t("chat-messageactions.select_text")} onClick={onSelectText} className={button}>
            <Icon name="read" size={14} />
          </button>
        ) : null;
      case "core/message.use-as-context":
        return contextAction ? (
          // projected use-as-context action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={contextAction.label} title={contextAction.label} onClick={() => void contextAction.onSelect()} className={button}>
            <Icon name={contextAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.delete":
        return deleteAction ? (
          // projected delete action on the touch footer
          <button key={id} type="button" data-ui-placement={id} aria-label={deleteAction.label} title={deleteAction.label} onClick={() => void deleteAction.onSelect()} className={cx(button, "hover:text-red")}>
            <Icon name={deleteAction.icon} size={14} />
          </button>
        ) : null;
      case "core/message.turn-usage":
      case "core/message.scroll-to-top":
      case "core/message.rewind-conversation":
      case "core/message.rewind-code":
      case "core/message.rewind-fork":
        return null;
    }
  };
  return (
    <div data-reply-touch-bar className="mt-1 flex h-6 items-center gap-5">
      {placements.pinned.map(renderPinnedTouch)}
      {/* opens overflow for the touch footer */}
      <button type="button" aria-label={t("chat-messageactions.more")} title={t("chat-messageactions.more")}
        aria-haspopup="menu" aria-expanded={menuOpen} onClick={(event) => onMore(event.currentTarget)} className={button}
      >
        <Icon name="more" size={14} />
      </button>
      {ts && <span data-latest-time className="-ml-3 text-xs whitespace-nowrap text-ink-3 tabular-nums">{clock(ts)}</span>}
      {usage && showTurnUsage && <TurnUsage usage={usage} ms={usageMs} ttftMs={ttftMs} persona={persona} model={model} onPriced={onPriced} touch variant={placements.turnUsageVariant} />}
    </div>
  );
}

/** `itemId`: where "Start a new session" branches, when the conversation can. `more`: the message's actions (Copy and
 *  Select have their own controls); no ⋯ without any others. `pinned`: show the bar at rest on the latest finished reply.
 *  `usage`: what the exchange used (lib/turn-usage.ts
 *  usageKey), `usageMs` its work time, `persona` a Persona conversation's plain cost, `model` the model that wrote the
 *  reply for the cost card, `onPriced` whether there is one (TurnUsage). */
export function ReplyBar({ text, copy, plain, ts, itemId, isUser, pick, more: actions, pinned, usage, usageMs, ttftMs, persona, model, onPriced, translation, star, pin, loadStar, onSelectText, onDelete, placements }: { star?: StarOrigin; pin?: MessagePinSource; loadStar?: () => Promise<string>; text: string; copy?: () => string | Promise<string>; plain?: boolean; ts?: string; itemId?: string; isUser?: boolean; pick?: ForwardPick; more: Action[]; pinned?: boolean; usage?: string; usageMs?: number; ttftMs?: number; persona?: boolean; model?: string; onPriced?: (priced: boolean | undefined) => void; translation?: ReplyTranslation; onSelectText?: () => void; onDelete?: () => void; placements?: ResolvedMessageFooterPlacements }) {
  const chat = useChatActions();
  const branch = moreActions(itemId, chat?.fork, chat?.assistant)[0];
  const pinControl = usePinControl(pin, text, loadStar);
  const { sideActions, replyActions, pickActions, inlineParents, inlinePromote } = messageOverflowActions({
    placements, chat, text, isUser, itemId, load: copy, pick,
    side: sideReadAction(pin, text, ts, loadStar, chat), surface: "desktop",
  });
  const starActions = useStarAction(star, text, ts, Boolean(isUser), loadStar);
  const shareActions = shareImageActions(chat, pick, text);
  const saveActions = isUser && chat?.canCompose && !chat?.viewingHistory ? savePromptActions(text) : [];
  const delActions = deleteActions(onDelete);
  const ref = useRef<HTMLDivElement>(null);
  const [hovered, setHovered] = useState(false);
  const [visible, setVisible] = useState(false);
  const [copied, setCopied] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [menu, setMenu] = useState<HTMLElement | null>(null);
  const [card, setCard] = useState(false);

  const runCopy = async () => {
    if (await copyMessage(copy?.() ?? text, plain, true)) setCopied(true);
  };
  const copyLabel = t("chat-messageactions.copy_message");
  const moreLabel = t("chat-replybar.more_actions");

  const managedActions = indexFooterActions(actions);
  managedActions.set("core/message.copy",
    // copy menu row keyed by the footer placement ID
    { key: "copy", label: t("chat-messageactions.copy"), icon: "copy", onSelect: runCopy });
  if (branch) managedActions.set("core/message.fork", branch);
  if (pinControl) managedActions.set("core/message.pin", pinControl.action);
  if (shareActions[0]) managedActions.set("core/message.share-image", shareActions[0]);
  if (starActions[0]) managedActions.set("core/message.star", starActions[0]);
  if (saveActions[0]) managedActions.set("core/message.save-as-prompt", saveActions[0]);
  if (delActions[0]) managedActions.set("core/message.delete", delActions[0]);

  const more: MenuItem[] = placements?.live
    ? [
        ...placements.more.flatMap((id) => {
          const found = managedActions.get(id);
          return found ? [found] : [];
        }),
        // Keep #21695 same-language reply translation reachable in More when translate is pinned without an inline button.
        ...(placements.visibility["core/message.translate"] === "pinned" && !translation && managedActions.has("core/message.translate")
          ? [managedActions.get("core/message.translate")!]
          : []),
        ...sideActions,
        ...replyActions,
        ...pickActions,
      ]
    : [
        ...insertShareImage(actions.filter((a) => a.key !== "copy" && a.key !== "select"), shareActions),
        ...sideActions,
        ...replyActions,
        ...pickActions,
        ...saveActions,
        ...starActions,
      ];

  // the pointer over the reply: the element this bar is in
  useEffect(() => {
    const reply = ref.current?.parentElement;
    if (!reply) return;
    const enter = () => setHovered(true);
    const leave = () => setHovered(false);
    reply.addEventListener("mouseenter", enter);
    reply.addEventListener("mouseleave", leave);
    if (reply.matches(":hover")) enter(); // it came in while the pointer was there
    return () => {
      reply.removeEventListener("mouseenter", enter);
      reply.removeEventListener("mouseleave", leave);
    };
  }, []);

  useEffect(() => {
    if (!hovered) {
      // a quick way back in cancels this, so the bar does not flicker
      const linger = window.setTimeout(() => setVisible(false), REPLY_BAR_LINGER_MS);
      return () => clearTimeout(linger);
    }
    setVisible(true);
    // the ✓ goes on the way back in, not as the bar fades (it would snap back mid-fade)
    setCopied(false);
  }, [hovered]);

  // The pinned time updates independently of hover so entering the reply does not change its width.
  const ticking = Boolean(pinned || hovered);
  useEffect(() => {
    if (!ticking) return;
    setNow(Date.now());
    const tick = window.setInterval(() => setNow(Date.now()), TIME_TICK_MS);
    return () => clearInterval(tick);
  }, [ticking]);

  const time = relativeTime(ts, now);
  const fade = visible || menu || card ? "opacity-100" : "pointer-events-none opacity-0 has-[:focus-visible]:pointer-events-auto has-[:focus-visible]:opacity-100";
  const showTurnUsage = showsTurnUsage(placements);

  const renderManagedInline = (id: MessageFooterEntryID) => {
    switch (id) {
      case "core/message.copy":
        return (
          // projected inline copy action
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            aria-label={copyLabel}
            title={copyLabel}
            onClick={() => void runCopy()}
            className={cx(BUTTON, !copied && "hover:text-ink")}
          >
            <Icon name={copied ? "check" : "copy"} size={14} />
          </button>
        );
      case "core/message.fork":
        return branch ? (
          // projected inline fork action
          <button key={id} type="button" data-ui-placement={id} aria-label={branch.label} title={branch.label} onClick={() => void branch.onSelect()} className={cx(BUTTON, "hover:text-ink")}>
            <Icon name={branch.icon} size={14} />
          </button>
        ) : null;
      case "core/message.translate":
        return translation ? <ReplyTranslationButton key={id} translation={translation} /> : null;
      case "core/message.pin":
        return pinControl ? (
          // projected inline pin action
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            data-pin-toggle
            aria-pressed={pinControl.pinned}
            aria-label={pinControl.label}
            title={pinControl.label}
            onClick={pinControl.toggle}
            className={cx(BUTTON, pinControl.pinned ? "text-accent-ink hover:text-accent-ink" : "hover:text-ink")}
          >
            <Icon name="pin" size={14} className={pinControl.pinned ? "fill-current" : undefined} />
          </button>
        ) : null;
      case "core/message.quote":
      case "core/message.forward":
      case "core/message.share-image":
      case "core/message.star":
      case "core/message.save-as-prompt":
      case "core/message.edit":
      case "core/message.use-as-context":
      case "core/message.delete": {
        const action = managedActions.get(id);
        if (!action) return null;
        return (
          // renders the selected inline footer placement
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            aria-label={action.label}
            title={action.label}
            disabled={action.disabled}
            onClick={() => void action.onSelect()}
            className={cx(BUTTON, action.danger ? "hover:text-red" : "hover:text-ink", "disabled:opacity-50")}
          >
            <Icon name={action.icon} size={14} />
          </button>
        );
      }
      case "core/message.select-text":
        return onSelectText ? (
          // renders the projected inline text-selection placement
          <button
            key={id}
            type="button"
            data-ui-placement={id}
            aria-label={t("chat-messageactions.select_text")}
            title={t("chat-messageactions.select_text")}
            onClick={onSelectText}
            className={cx(BUTTON, "hover:text-ink")}
          >
            <Icon name="read" size={14} />
          </button>
        ) : null;
      case "core/message.turn-usage":
      case "core/message.scroll-to-top":
      case "core/message.rewind-conversation":
      case "core/message.rewind-code":
      case "core/message.rewind-fork":
        return null;
    }
  };

  return (
    <div
      ref={ref}
      data-reply-bar
      // hidden on touch screens, which have the copy + ⋯ row (MessageActions); the keyboard shows it (:focus-visible,
      // so a click does not keep it after the pointer leaves)
      className={cx(
        "mt-1.5 hidden h-6 items-center gap-0.5 text-ink-3 [@media(hover:hover)]:flex",
        pinned ? "transition-colors group-hover/msg:text-ink-2 has-[:focus-visible]:text-ink-2" : cx("transition-opacity", fade),
      )}
      style={pinned ? undefined : { transitionDuration: `${REPLY_BAR_FADE_MS}ms` }}
      onFocus={pinned ? undefined : () => setNow(Date.now())}
    >
      {placements?.live ? (
        placements.pinned.map(renderManagedInline)
      ) : (
        <>
          {/* bundled rendering for the registered copy action */}
          <button
            type="button"
            aria-label={copyLabel}
            title={copyLabel}
            onClick={() => void runCopy()}
            className={cx(BUTTON, !copied && "hover:text-ink")}
          >
            <Icon name={copied ? "check" : "copy"} size={14} />
          </button>
          {branch && (
            // bundled rendering for the registered fork action
            <button type="button" aria-label={branch.label} title={branch.label} onClick={() => void branch.onSelect()} className={cx(BUTTON, "hover:text-ink")}>
              <Icon name={branch.icon} size={14} />
            </button>
          )}
          {translation && <ReplyTranslationButton translation={translation} />}
          {pinControl && (
            // bundled rendering for the registered pin action
            <button
              type="button"
              data-pin-toggle
              aria-pressed={pinControl.pinned}
              aria-label={pinControl.label}
              title={pinControl.label}
              onClick={pinControl.toggle}
              className={cx(BUTTON, pinControl.pinned ? "text-accent-ink hover:text-accent-ink" : "hover:text-ink")}
            >
              <Icon name="pin" size={14} className={pinControl.pinned ? "fill-current" : undefined} />
            </button>
          )}
        </>
      )}
      {inlineParents.map((action) =>
        <button key={action.key} type="button" title={action.label} aria-label={action.label} onClick={() => void action.onSelect()} className={cx(BUTTON, "whitespace-nowrap hover:text-ink")}><Icon name="quote" size={14} /></button>)}
      {inlinePromote && chat?.promoteSideQuestion &&
        <button type="button" title={t("side-question.promote")} aria-label={t("side-question.promote")} onClick={chat.promoteSideQuestion} className={cx(BUTTON, "hover:text-ink")}><Icon name="fork" size={14} /></button>}
      {more.length > 0 && (
        // opens overflow for the reply footer
        <button
          type="button"
          aria-label={moreLabel}
          title={moreLabel}
          aria-haspopup="menu"
          aria-expanded={Boolean(menu)}
          onClick={(e) => setMenu(menu ? null : e.currentTarget)}
          className={cx(BUTTON, "hover:text-ink", menu && "bg-hover-2 text-ink")}
        >
          <Icon name="more" size={14} />
        </button>
      )}
      {time && (
        <time dateTime={ts} title={exactTime(ts)} className="flex h-6 cursor-default items-center text-[12px] whitespace-nowrap">
          {time}
        </time>
      )}
      {usage && showTurnUsage && <TurnUsage usage={usage} ms={usageMs} ttftMs={ttftMs} persona={persona} model={model} onOpen={setCard} onPriced={onPriced} variant={placements?.turnUsageVariant} />}
      {menu &&
        // renders the projected footer overflow
        <Menu anchor={menu} onClose={() => setMenu(null)} items={more} width={more.some((a) => a.hint) ? 200 : 184} />}
    </div>
  );
}
