import { type CSSProperties, Fragment, lazy, memo, type ReactNode, type RefObject, Suspense, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { clock } from "../../lib/format";
import type { stripCloseout as stripCloseoutText } from "../../lib/closeout-text";
import { useCloseoutReader } from "./closeout-chunks";
import { getSession, getState, useStore } from "../../lib/store";
import { BOTMUX_SENTINEL, useBotmuxMode } from "../../lib/botmux-mode";
import { withChildSessions } from "../../lib/child-cards";
import { agyStandaloneUuid } from "../../lib/child-sessions";
import { launchedBy } from "../../lib/task-association";
import { agentStatus, isNestedSubagentStep, nestedSubagentStatus, nestingKey, subagentFor, withNestedSubagents } from "../../lib/tasks";
import { turnImages } from "../../lib/turn-images";
import { estimateTurnToolViews } from "../../lib/turn-tool-view-estimate";
import { exchangeSteps, parseUserText, segmentIdentity, isLoopTick, isOwnMessage, type Context, type Segment, type SideRequest, type UserMessage } from "../../lib/turns";
import { withoutCutMark } from "../../lib/tool-detail-reads";
import { usageKey } from "../../lib/turn-usage";
import type { Item } from "../../lib/types";
import { ENGINE_SWITCH_KIND, legacyEngineSwitch } from "../../lib/engine-switch";
import { isApprovalResult } from "../../lib/injected";
import { parseInternalCardReview } from "../../lib/internal-card-review";
import { spawnedChild, turnWorkId, workBlocks, type ToolStep } from "../../lib/work-groups";
import { NO_WORKFLOW_CALLS } from "../../lib/workflow-reads";
import { channelOf, useChannels } from "../../lib/channel-source";
import { splitQuotes } from "../../lib/drafts";
import { cx, EASE } from "../../ui/atoms";
import { ChannelMark, OriginMark } from "../../ui/ChannelMark";
import { openerFrom, type ExternalOrigin } from "../../lib/conversation-origin-reads";
import { MessageBody } from "../../ui/MessageBody";
import { messageStream } from "../shell/chat/MessageStream";
import { useMessageProcessBlocks } from "../shell/chat/message-display-mode";
import { BlockShareContext, type BlockShareHandler } from "../../ui/block-share";
import { CardConversation, CardItem } from "../../ui/AssistantCard";
import { cardReply } from "../../lib/assistant-card-actions";
import { CardReplyPlaces } from "../../lib/card-reply-place";
import { InjectedHint, LoopTick, MergedBubble, PeerMessage } from "../shell/chat/Messages";
import { ModelChangeDivider } from "./ModelChangeDivider";
import { ReplyModelLabel } from "./ReplyModel";
import type { ReplyModel } from "../../lib/model-change";
import { CardReplyNote, EngineSwitchDivider } from "../after-paint";
import { SideRequestFrame } from "./SideRequestLabel";
import { ContextGroup } from "./ContextGroup";
import type { InlineBubbleContent } from "./InlineUserBubble";
import type { LatestPlan } from "./latest-plan";
import { ForwardBlock, ForwardCards } from "./ForwardCard";
import { AttachedPhotos } from "./LazyPhotos";
import { useFullText } from "./FullText";
import { LazyFileCards, LazyReplyFiles } from "./LazyFileCards";
import { LazyReplyPorts, LazyTurnChanges, LazyTurnImages } from "./LazyTurnExtras";
import { MessageActions } from "../shell/chat/MessageActions";
import { replyTranslationId } from "../../lib/reply-translation-memory";
import { useChatActions, type ChatActions } from "./chat-actions";
import { skillEditText } from "../../lib/skill-mentions";
import { contextXML } from "../../lib/context-xml";
import type { ContextRef } from "../../lib/links";
import { useIsLatestMessage } from "./latest-message-time";
import { QuoteStack } from "./Quote";
import { PathTextOnDemand } from "../../ui/PathTextOnDemand";
import { MessagePictures } from "./LazyPhotos";
import { useFoldScroll } from "./fold-scroll";
import { useChatContext } from "./chat-context";
import { useFreshWords } from "./fresh-words";
import { Icon } from "../../ui/icons";
import { rowLoading } from "../../ui/row-loading";
import { DisclosureButton } from "../../ui/Disclosure";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { WorkGroup, WorkNodes, type WorkProps } from "./WorkGroup";
import { turnChanges, turnChangesHeight } from "../../lib/turn-changes";
import { useTurnChangesShown } from "../../lib/turn-changes-read";
import type { Step } from "../../lib/turns";
import { useCallSeeker } from "./jump";
import { t } from "../../i18n";
import { useMessageFeedback } from "../../lib/message-send";
import { segmentItemIds } from "../../lib/chat-search";
import { useReveal } from "./search-reveal";
import { inOpenedFold, useExpanded, useWorkGroupExpansion } from "./expanded";
import {
  MESSAGE_ANSWER_BODY,
  MESSAGE_PROCESS_BLOCKS_REGION,
  MESSAGE_THINKING_BLOCK,
  MESSAGE_TURN_CHANGES,
  MESSAGE_TURN_MEMORY,
  MESSAGE_TURN_SOURCES,
  MESSAGE_WORK_STEPS,
} from "./message-process-blocks-placements";

// a finished reply's Sources row (#9132) and per-turn memory capsule: share one lazy chunk, loaded only when used
const loadTurnSources = () => import("./TurnSources");
const TurnSources = lazy(() => loadTurnSources().then((m) => ({ default: m.TurnSources })));
const TurnMemoryInjections = lazy(() => loadTurnSources().then((m) => ({ default: m.TurnMemoryInjections })));
// Source messages load when the transcript contains an automatic or relayed input.
const RewindSlot = lazy(() => import("./RewindSlot").then((m) => ({ default: m.RewindSlot })));
const SourceMessage = lazy(() => import("./SourceMessage").then((m) => ({ default: m.SourceMessage })));
// botmux sessions as in Lark: only a botmux session's chat needs them
const BotmuxPart = lazy(() => import("./BotmuxMessages"));
// Out-of-band tool views (UI v12 route maps, etc.): lazy-loaded only when a turn carries Fold.tool_views or tool_result.tool_views
const ToolViews = lazy(() => import("./ToolViews").then((m) => ({ default: m.TurnToolViews })));
const InlineUserBubble = lazy(() => import("./InlineUserBubble").catch(() => ({ default: ({ render }: { render: () => ReactNode }) => render() })));

/** A folded message: ten lines high, scrolling inside (the chat scrolls on at its top and end). */
const FOLDED = "max-h-[10lh] overflow-y-auto";

// Height estimates shared with the chat's virtualizer (views/chat/virtual/estimate.ts); re-exported here for the
// existing callers and tests.
export {
  BUBBLE_MAX_LINES,
  bubbleLines,
  ENGINE_DIVIDER_HEIGHT,
  MODEL_DIVIDER_HEIGHT,
  NOTIFY_USER_CARD_HEIGHT,
  PROMOTED_RELAY_SOURCE_HEIGHT,
  ROLE_ACTIVITY_SOURCE_HEIGHT,
  segmentHeight,
  TOOL_VIEW_HEIGHT,
} from "./virtual/estimate";
import { BUBBLE_MAX_LINES, bubbleLines, NARROWEST_CHARS, segmentHeight } from "./virtual/estimate";

export type SendGutterState = "sending" | "waiting" | "failed" | "inDoubt";

const SEND_MARK_DELAY_MS = 500;

/** Quiet outer-gutter mark beside the bubble's leading edge: delayed 500ms for online sending and cleared on hub
 *  processing receipt; immediate at 0ms for offline waiting, unconfirmed/held, and failed sends. */
function SendGutterMark({ state, processing }: { state?: SendGutterState; processing?: boolean }) {
  const activeSending = state === "sending" && !processing;
  const [sendingVisible, setSendingVisible] = useState(false);

  useEffect(() => {
    if (!activeSending) {
      setSendingVisible(false);
      return;
    }
    setSendingVisible(false);
    const timer = window.setTimeout(() => setSendingVisible(true), SEND_MARK_DELAY_MS);
    return () => window.clearTimeout(timer);
  }, [activeSending]);

  if (!state) return null;
  if (state === "sending") {
    if (!activeSending || !sendingVisible) return null;
    return (
      <span
        aria-hidden="true"
        data-send-gutter="sending"
        className="pointer-events-none absolute right-full bottom-2.5 mr-1 flex size-6 items-center justify-center text-ink-3"
        style={{ animation: `fade-in 200ms ${EASE} both` }}
      >
        <Icon name="clock" size={14} />
      </span>
    );
  }
  const tone = state === "failed" ? "text-red" : state === "inDoubt" ? "text-orange" : "text-ink-2";
  const icon = state === "failed" ? "alertCircle" : "clock";
  const size = state === "failed" ? 15 : 14;
  return (
    <span
      aria-hidden="true"
      data-send-gutter={state}
      className={cx(
        "pointer-events-none absolute right-full bottom-2.5 mr-1 flex size-6 items-center justify-center transition-opacity duration-200 motion-reduce:transition-none",
        state !== "waiting" && "[@media(hover:hover)]:group-hover/msg:opacity-0 [@media(hover:hover)]:group-focus-within/msg:opacity-0",
        tone,
      )}
    >
      <Icon name={icon} size={size} />
    </span>
  );
}

function shareBlockFrom(
  element: HTMLElement,
  boundary: Element | null,
  shareSelection: NonNullable<ChatActions["shareSelection"]>,
  meta: { role: "assistant" | "user"; itemId?: string; speaker?: string; ts?: string },
): void {
  if (!element.isConnected) return;
  const doc = element.ownerDocument;
  doc.getSelection()?.removeAllRanges();
  const range = doc.createRange();
  range.selectNode(element);
  void import("../../lib/selection-snapshot").then(({ captureSelectionSnapshot }) => {
    if (!element.isConnected) return;
    const snapshot = captureSelectionSnapshot(range, { boundary });
    if (!snapshot) return;
    shareSelection({ ...meta, snapshot });
  });
}

/** `sendState`: a message not in the transcript yet (a sending bubble, the outbox's), marked for the sync scenarios
 *  (spec/fixtures/sync); the transcript's own bubbles have none. `starting`: the first message of a conversation still
 *  starting (the new-conversation page, #1697): drawn as it will be once sent, without actions (there is nothing yet to
 *  act on) and without "Sending…" (the page says it is preparing). */
/** `onDelete`: a message only on this device (a failed send): its menu ends in Delete, and it has no Rewind (it is not in
 *  the transcript to go back to). */
export function UserBubble({ msg, mid, sid, lineId, pending, sendState, dimmed, gutterState, starting, onDelete, turnLive }: {
  msg: UserMessage; mid: string; sid: string; lineId?: string; pending?: boolean; sendState?: "sending" | "sent" | "failed";
  dimmed?: boolean; gutterState?: SendGutterState; starting?: boolean; onDelete?: () => void; turnLive?: boolean;
}) {
  const own = isOwnMessage(msg);
  const chat = useChatActions();
  const bubbleRef = useRef<HTMLDivElement>(null);
  const shareSelection = chat?.shareSelection;
  const local = pending || starting;
  const confirmed = !local && !sendState;
  const shareBlock = useMemo<BlockShareHandler | null>(() => {
    if (!confirmed || onDelete || !shareSelection) return null;
    return (element) => shareBlockFrom(element, bubbleRef.current ?? element.parentElement, shareSelection, {
      role: "user",
      itemId: msg.id,
      ts: msg.ts,
    });
  }, [confirmed, onDelete, shareSelection, msg.id, msg.ts]);
  const feedback = useMessageFeedback(mid, sid, msg.client_msg_id ?? msg.id?.replace(/^(pending:|outbox:)/, "") ?? "");
  // A transcript echo confirms delivery. A short-lived send receipt cannot tell how long this turn is running.
  const waiting = confirmed && turnLive && msg.queued;
  const { opening, inQueue } = useChatContext();
  const delivery = waiting && !inQueue?.includes(msg.id) && <span className="text-label text-right text-ink-2">{t("chat-segmentview.queued")}</span>;
  // the chat's last message keeps its time on screen under the bubble (#5285); a hover shows the others' beside it
  const pinned = useIsLatestMessage(msg.ts) && !local && !waiting;
  const editNode = confirmed && chat?.inPlaceEdit?.targetId === msg.id ? chat.inPlaceEdit.node : undefined;
  const switcher = confirmed && !editNode ? chat?.branchSwitchers?.[msg.id] : undefined;
  // the message an extension opened the conversation with (#3758)
  const openedBy = opening && opening.id === msg.id ? opening : undefined;
  const botmuxDecoded = Boolean(msg.botmux) && useBotmuxMode() !== "all";
  const rawTexts = useMemo(() => msg.rawInput?.filter((item) => item.kind === "text") ?? [], [msg.rawInput]);
  const cutInput = confirmed && !botmuxDecoded ? rawTexts.find((item) => item.full_size) : undefined;
  const full = useFullText(cutInput, mid, sid);
  const loadedParsed = useMemo(() => {
    if (!full.loaded || !cutInput) return null;
    const combined = rawTexts.length <= 1
      ? full.text
      : rawTexts.map((item) => (item.id === cutInput.id ? full.text : item.text ?? "")).join("\n");
    return parseUserText(combined);
  }, [full.loaded, full.text, cutInput, rawTexts]);
  const displayText = loadedParsed ? loadedParsed.text : full.more ? withoutCutMark(msg.text) : msg.text;
  const displayContexts = loadedParsed
    ? loadedParsed.contexts
    : full.more
      ? msg.contexts.map((c) => ({ ...c, text: withoutCutMark(c.text) }))
      : msg.contexts;
  const displayTrailer = loadedParsed ? loadedParsed.inlineTrailer : msg.inlineTrailer;
  const side = loadedParsed ? loadedParsed.side : msg.side;
  const loadFullText = cutInput && mid && sid ? async () => {
    const raw = await full.getText();
    return rawTexts.length <= 1
      ? parseUserText(raw).text
      : rawTexts.map((it) => parseUserText(it.id === cutInput.id ? raw : it.text ?? "").text).filter(Boolean).join("\n");
  } : undefined;
  // forwards (#3899) are cards at the top of the bubble (several at once, #3838: ForwardCards); the other contexts fold in
  // the row above it
  const forwards = displayContexts.filter((c) => c.kind === "forward");
  const contexts = forwards.length ? displayContexts.filter((c) => c.kind !== "forward") : displayContexts;
  const fromCard = useContext(CardConversation) ? cardReply(displayText) : undefined;
  const whole = fromCard?.text ?? displayText;
  const split = useMemo(() => splitQuotes(whole), [whole]);
  const text = split ? split.rest : whole;
  const cardPlace = useContext(CardReplyPlaces).get(msg.id);
  // plan B: a card's answer that the hub has is one quiet line (CardReplyNote); one still sending, failed, being edited,
  // quoting or forwarding keeps its bubble with its state and actions
  if (fromCard && confirmed && !onDelete && !editNode && !split && forwards.length === 0 && !displayTrailer) {
    const attachments = msg.images.length > 0 || Boolean(msg.photos?.length) || Boolean(msg.files?.length) || contexts.length > 0;
    const attached = Boolean(cardPlace?.attached) && !attachments;
    return (
      <div className={attached ? "flex w-full min-w-0 flex-col items-start gap-1.5" : "ml-auto flex max-w-[min(100%,488px)] min-w-0 flex-col items-end gap-1.5"}
        data-user-bubble data-from-card={fromCard.view} data-items={[msg.id, ...msg.images.map((i) => i.id)].join(" ")}>
        {msg.images.length > 0 && <MessagePictures items={msg.images} raw={msg.rawInput} mid={mid} sid={sid} />}
        {msg.photos && <AttachedPhotos paths={msg.photos} raw={msg.rawInput} mid={mid} sid={sid} />}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {contexts.length > 0 && <ContextGroup contexts={contexts} />}
        <CardReplyNote reply={{ ...fromCard, text: whole }} attached={attached} loaded={Boolean(cardPlace?.loaded)} mid={mid} sid={sid} />
        {full.more}
        {delivery}
      </div>
    );
  }
  const render = (inline?: InlineBubbleContent) => {
    const remaining = inline?.remaining ?? contexts;
    const bubble = <BubbleText text={text} quotes={split?.quotes} forwards={forwards} blocks={displayContexts} fromCard={fromCard?.view} side={side}
      ts={pending || starting ? undefined : msg.ts} mid={mid} sid={sid} own={own} dimmed={Boolean(dimmed && !starting)}
      gutterState={starting ? undefined : gutterState} gutterProcessing={feedback === "processing"} inline={inline} images={msg.images} />;
    const imageOnlyRewind = !editNode && !displayText && forwards.length === 0 && msg.images.length > 0 && !local && !onDelete && Boolean(chat?.rewind?.editInPlace) && !chat?.viewingHistory;
    const imageStrip = msg.images.length > 0 && <MessagePictures items={msg.images} raw={msg.rawInput} mid={mid} sid={sid} />;
    return (
      <div ref={bubbleRef} className="ml-auto flex max-w-[min(100%,488px)] min-w-0 flex-col items-end gap-1.5 pl-[12%]" style={pending ? { animation: `fade-up 300ms ${EASE} both` } : undefined} data-user-bubble data-input-generation={msg.rawInput?.[0]?.input_generation} data-input-time={msg.ts} data-source-fingerprint={msg.rawInput?.[0]?.source_fingerprint} data-send-state={sendState} data-items={confirmed ? [msg.id, ...msg.images.map((i) => i.id)].join(" ") : undefined}>
        {imageOnlyRewind ? (
          <MessageActions text="" isUser imageOnly userMessage={msg} ts={msg.ts} side messageId={msg.id} images={msg.images} className="max-w-full">
            {imageStrip}
          </MessageActions>
        ) : imageStrip}
        {msg.photos && <AttachedPhotos paths={msg.photos} raw={msg.rawInput} mid={mid} sid={sid} />}
        {/* the composer's order (#29430): pictures, files, context chips, then forwards, quotes and comments in the bubble */}
        {msg.files && <LazyFileCards files={msg.files} mid={mid} />}
        {remaining.length > 0 && <ContextGroup contexts={remaining} />}
        {editNode ?? ((displayText || forwards.length > 0) && (
          <MessageActions text={displayText} loadFull={loadFullText} editText={displayTrailer
            ? `${displayContexts.map((c) => contextXML({ ...c, kind: c.kind as ContextRef["kind"], title: c.title ?? "", url: c.url ?? "" })).join("\n")}\n\n${displayText}${displayTrailer}`
            : skillEditText(displayContexts, displayText)} isUser ts={msg.ts} side messageId={onDelete ? undefined : msg.id} userMessage={onDelete ? undefined : msg} onDelete={onDelete}
            starSource={!onDelete && !sendState ? { mid, sid, item: msg.id, fingerprint: msg.rawInput?.[0]?.source_fingerprint, userInputs: msg.rawInput } : undefined}
            pinSource={!onDelete && confirmed && mid && sid && msg.id ? { mid, sid, id: msg.id, lineId, role: "user", ts: msg.ts, generation: msg.rawInput?.[0]?.input_generation } : undefined}
            images={msg.images} photos={msg.photos} disabled={Boolean(local)} className="max-w-full">
            <BlockShareContext.Provider value={shareBlock}>{bubble}</BlockShareContext.Provider>
          </MessageActions>
        ))}
        {full.more}
        {(switcher || pinned) && (
          <div className="flex items-center justify-end gap-2">
            {switcher}
            {pinned && <span className="text-[11px] text-ink-3 tabular-nums select-none" data-latest-time>{clock(msg.ts)}</span>}
          </div>
        )}
        {delivery}
        {!local && <ChannelSource clientMsgId={msg.client_msg_id} openedBy={openedBy} />}
      </div>
    );
  };
  // parseUserText keeps the wire trailer separate from display text. Its offsets count back from the end,
  // so a leading quote can stay a separate card without shifting the anchors in the prose.
  return displayTrailer && contexts.length && text ? (
    <Suspense fallback={render()}><InlineUserBubble body={text + displayTrailer} contexts={contexts}
      mid={mid} cwd={getSession(mid, sid)?.cwd} render={render} /></Suspense>
  ) : render();
}

/** The bubble's words, folded to ten lines past fourteen; the fold scrolls (the wheel, a trackpad, a finger), fading
 *  each edge that has more past it (fold-scroll.tsx). `dimmed` (offline waiting or failed/in-doubt): 0.6 opacity,
 *  the same fold. A leading `> ` block ("Quote") is a folded quote card at its top instead of `>` lines (Quote.tsx). */
function BubbleText({ text, quotes, forwards, blocks, fromCard, side, ts, mid, sid, own, dimmed, gutterState, gutterProcessing, inline, images }: {
  text: string; quotes?: string[]; forwards: Context[]; blocks: Context[]; fromCard?: string; side?: SideRequest;
  ts?: string; mid: string; sid: string; own: boolean; dimmed?: boolean; gutterState?: SendGutterState;
  gutterProcessing?: boolean; inline?: InlineBubbleContent; images: Item[];
}) {
  const fill = own ? "bg-user-bubble" : "bg-neutral-bubble";
  const ref = useRef<HTMLDivElement>(null);
  const [long, setLong] = useState(() => bubbleLines(text) > BUBBLE_MAX_LINES);
  const [open, setOpen] = useState(false);
  const hasInline = Boolean(inline);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || open) return;
    // short however narrow: no layout read (opening a long chat read every bubble's, each a forced layout)
    if (!hasInline && bubbleLines(text, NARROWEST_CHARS) <= BUBBLE_MAX_LINES) {
      setLong(false);
      return;
    }
    // its full height in lines (a fold's scrollHeight is all of it)
    const line = parseFloat(getComputedStyle(el).lineHeight) || 24;
    setLong(el.scrollHeight / line > BUBBLE_MAX_LINES + 0.5);
  }, [text, open, hasInline]);
  const folded = long && !open;
  const fold = useFoldScroll(ref, folded, [text]);
  const words = text && (
    <div
      ref={ref}
      {...fold}
      className={`text-[length:var(--chat-body)] leading-[1.6] whitespace-pre-wrap [overflow-wrap:anywhere] ${folded ? FOLDED : ""}`}
      data-folded={folded || undefined}
      data-bubble-text
    >
      {inline?.words ?? <PathTextOnDemand text={text} mid={mid} cwd={getSession(mid, sid)?.cwd} />}
    </div>
  );
  // a side request (#24254) wraps it in its label over it and, on a phone, the card that label opens under it
  const box = (
    <div className="relative max-w-full">
      <SendGutterMark state={gutterState} processing={gutterProcessing} />
      {quotes || forwards.length ? (
        <div className={`flex max-w-full flex-col gap-1.5 rounded-[12px] ${fill} px-4 py-2.5 text-ink ${dimmed ? "opacity-60" : ""}`} title={clock(ts)} data-hit-target>
          {forwards.length > 1 ? <ForwardCards blocks={blocks} count={forwards.length} /> : forwards.map((c, i) => <ForwardBlock key={i} c={c} />)}
          {quotes && <QuoteStack blocks={quotes} mid={mid} sid={sid} images={images} />}
          {words}
        </div>
      ) : (
        <div className={`max-w-full rounded-[12px] ${fill} px-4 py-2.5 text-ink ${dimmed ? "opacity-60" : ""}`} title={clock(ts)} data-hit-target>
          {words}
        </div>
      )}
    </div>
  );
  return (
    <div className="flex max-w-full flex-col items-end gap-1" data-from-card={fromCard}>
      {fromCard && (
        <span className="flex items-center gap-1 text-[11px] font-medium whitespace-nowrap text-accent">
          <Icon name="check" size={11} />
          {t("ui-assistantcard.from_card")}
        </span>
      )}
      {side ? <SideRequestFrame note={side.note}>{box}</SideRequestFrame> : box}
      {long && <DisclosureButton kind="full" open={open} onToggle={() => setOpen((o) => !o)} />}
      {inline?.details}
    </div>
  );
}

/** "From WeChat" under a message that came from a channel (its client_msg_id is `<channel>-…`, docs/extensions/channels.md);
 *  else, under the message an extension opened the conversation with, "From Lark /agent" / "From an extension" (#3758),
 *  its mark the opening extension's icon as on the conversation's rows and its words that extension's name while the icon
 *  is drawn (#10358). */
function ChannelSource({ clientMsgId, openedBy }: { clientMsgId?: string; openedBy?: { origin: ExternalOrigin; opened_by?: string; manager?: string } }) {
  const via = channelOf(clientMsgId, useChannels());
  // the extension whose own icon the mark draws, which the words then name (#10358)
  const [name, setName] = useState<string>();
  if (!via && openedBy) {
    return (
      <span data-opened-by={openedBy.origin} className="flex items-center gap-1.5 whitespace-nowrap text-[11px] text-ink-3 select-none">
        <OriginMark origin={openedBy.origin} size={14} decorative session={openedBy} onName={setName} />
        {openerFrom(openedBy.origin, name)}
      </span>
    );
  }
  if (!via) return null;
  return (
    <span className="flex items-center gap-1.5 whitespace-nowrap text-[11px] text-ink-3 select-none">
      <ChannelMark c={via} size={14} />
      {t("chat-segmentview.from", { name: via.name })}
    </span>
  );
}

/** What the agent said, without a bubble, the chat's body size (15, 16 on a phone) / 1.6. `fade`: it just came in, its
 *  words fade in once. Still streaming, it has the same right-click / long-press menu (copy what is there so far, quote
 *  it); only a finished turn's last reply has the bar under it (`bar`, #5314).
 *  Memo'd: the chat context changes with every streamed item, so each SegmentView re-renders; a finished answer's
 *  props stay the same and it is skipped (#3024). */
export const Answer = memo(function Answer({ item, streaming, mid, sid, lineId, fade, stripCloseout, bar, cut, usage, usageMs, ttftMs, replyModel }: {
  item?: Item;
  streaming?: string;
  mid?: string;
  sid?: string;
  lineId?: string;
  fade?: boolean;
  /** The card above the transcript shows its closeout (#3612): drawn without the raw block. */
  stripCloseout?: typeof stripCloseoutText;
  /** The bar under it (ReplyBar): a finished turn's last reply, never narration in a work summary. */
  bar?: boolean;
  /** Its turn ended in a model error or an interruption right after these words (Segment.cut): cindy's line above them. */
  cut?: boolean;
  /** With `bar`: what its exchange used (lib/turn-usage.ts usageKey, a string so the memo holds), its work time, and streaming TTFT. */
  usage?: string;
  usageMs?: number;
  ttftMs?: number;
  /** The model that wrote it, under its words (#26534, ReplyModel.tsx): a finished exchange's reply only. A priced
   *  reply's cost card names it instead (#28697). */
  replyModel?: ReplyModel;
}) {
  // a long answer the hub cut for the page: its start, and "View full text" under it
  const chat = useChatActions();
  const answerRef = useRef<HTMLDivElement>(null);
  const live = streaming !== undefined;
  const shareSelection = chat?.shareSelection;
  const speaker = chat?.speaker;
  const shareBlock = useMemo<BlockShareHandler | null>(() => {
    if (live || !shareSelection) return null;
    return (element) => shareBlockFrom(
      element,
      answerRef.current ?? element.closest<HTMLElement>("[data-answer]") ?? element.parentElement,
      shareSelection,
      { role: "assistant", itemId: item?.id, speaker, ts: item?.ts },
    );
  }, [live, shareSelection, item?.id, item?.ts, speaker]);
  const full = useFullText(live ? undefined : item, mid, sid);
  const text = streaming ?? (stripCloseout ? stripCloseout(full.text, !item?.full_size || (Boolean(mid && sid) && !full.more)) : full.text);
  if (!text) return null;
  const cwd = mid && sid ? getSession(mid, sid)?.cwd : undefined;
  return (
    <MessageActions text={text} ts={item?.ts} itemId={item?.id} bar={bar} usage={bar ? usage : undefined} usageMs={bar ? usageMs : undefined} ttftMs={bar ? ttftMs : undefined} replyModel={bar ? replyModel?.answered : undefined}
      starSource={!live && mid && sid && item?.id ? { mid, sid, item: item.id, seq: item.seq, fingerprint: item.source_fingerprint } : undefined}
      pinSource={!live && mid && sid && item?.id ? { mid, sid, id: item.id, lineId, role: "assistant", ts: item.ts } : undefined}
      textLang={item?.text_lang}
      translationId={!live && mid && sid && item?.id ? replyTranslationId(mid, sid, item.id, item.source_fingerprint) : undefined}
      translationSource={item?.full_size ? {
        key: JSON.stringify([mid, sid, item.id, item.text, item.full_size, item.source_fingerprint, Boolean(stripCloseout)]),
        load: async () => {
          const complete = await full.getText();
          return stripCloseout ? stripCloseout(complete) : complete;
        },
      } : undefined}>
      {cut && <p className="mb-1 text-[13px] leading-[1.384615] text-ink-2" data-cut-short>{t("chat-messageactions.cut_short")}</p>}
      <BlockShareContext.Provider value={shareBlock}>
        <CardItem.Provider value={item?.id ? { id: item.id, text } : null}>
          <MessageBody ref={answerRef} text={text} mid={mid} sid={sid} cwd={cwd} itemId={item?.id} fingerprint={item?.source_fingerprint} live={live} fade={fade}
            virtualSessionKey={!live && mid && sid ? `${mid}/${sid}` : undefined}
            virtualSegmentKey={!live ? (lineId ?? item?.id) : undefined} />
        </CardItem.Provider>
      </BlockShareContext.Provider>
      {full.more}
      {!live && mid && sid && <LazyReplyFiles text={text} mid={mid} cwd={cwd} />}
      {!live && mid && sid && <LazyReplyPorts text={text} mid={mid} sid={sid} cwd={cwd} />}
      {!live && replyModel && <div className="mt-1.5"><ReplyModelLabel model={replyModel} /></div>}
    </MessageActions>
  );
});

/** Freshness reaches only the single visible persisted text, not every paragraph hidden in its execution summary: it
 *  reads its own id (fresh-words.ts), so a new reply renders these words, not every exchange. `done`: its turn is over,
 *  so the words have the bar under them (cindy: never while the turn runs). */
const LatestAnswer = memo(function LatestAnswer({ item, streaming, mid, sid, lineId, noCloseout, done, cut, usage, usageMs, ttftMs, replyModel }: { item?: Item; streaming?: string; mid: string; sid: string; lineId?: string; noCloseout?: boolean; done?: boolean; cut?: boolean; usage?: string; usageMs?: number; ttftMs?: number; replyModel?: ReplyModel }) {
  const persisted = streaming === undefined ? item?.id : undefined;
  const fresh = useFreshWords(mid, sid, persisted);
  const bar = Boolean(done && persisted);
  const stripCloseout = useCloseoutReader(Boolean(noCloseout));
  if (streaming === undefined && stripCloseout && item?.text?.trim() && !item.full_size && !stripCloseout(item.text)) return null;
  return <div data-latest-text data-ui-placement={MESSAGE_ANSWER_BODY} data-ui-protected="true"><Answer item={item} streaming={streaming} mid={mid} sid={sid} lineId={lineId} fade={persisted ? fresh : undefined} stripCloseout={stripCloseout} bar={bar || undefined} cut={cut} usage={bar ? usage : undefined} usageMs={bar ? usageMs : undefined} ttftMs={bar ? ttftMs : undefined} replyModel={persisted ? replyModel : undefined} /></div>;
});

/** Move a running reply between its two positions without restarting streaming or discarding loaded full text. */
function LiveAnswerPosition({ target, children }: { target: RefObject<HTMLDivElement | null>; children: ReactNode }) {
  const [host] = useState(() => {
    const el = document.createElement("div");
    el.className = "contents";
    return el;
  });
  const [ready, setReady] = useState(false);
  useLayoutEffect(() => {
    const anchor = target.current;
    if (!anchor) return;
    if (host.parentNode !== anchor) anchor.append(host);
    if (!ready) setReady(true);
  });
  useLayoutEffect(() => () => host.remove(), [host]);
  return ready ? createPortal(children, host) : null;
}

export type RenderTraceInput = (user: UserMessage, mid: string, sid: string) => ReactNode;

export const SegmentView = memo(function SegmentView({
  seg,
  lineId,
  live,
  mid,
  sid,
  streaming: incomingStreaming,
  streamingItemId,
  batchedWords,
  expandFold,
  beforeWords,
  trace,
  renderTraceInput,
  busy,
  dockTurnClock,
  liveLabel,
  plan,
  planSegs,
  launcher,
}: {
  seg: Segment;
  launcher?: string;
  lineId?: string;
  live: boolean;
  mid: string;
  sid: string;
  streaming?: string;
  streamingItemId?: string;
  /** The live words are an agent's as Claude shows them (docs/integrations/claude-integration.md "Live replies"): a batch
   *  of lines at a time, and still while a tool runs. The headless assistant's words stream as they are written. */
  batchedWords?: boolean;
  expandFold: (f: Item) => Promise<boolean | void>;
  /** Drawn between the work and the agent's last words (the wakes chip, #3783); above the work while it is live. */
  beforeWords?: ReactNode;
  /** A supervision round draws its transcript without foreground reply extras. */
  trace?: boolean;
  renderTraceInput?: RenderTraceInput;
  /** The chat's last exchange while its turn is still running. A pending next prompt does not make the
   *  completed previous exchange busy: its reply actions and displayed translation remain usable. */
  busy?: boolean;
  /** The dock already gives feedback for a foreground turn with no work to disclose. */
  dockTurnClock?: boolean;
  /** Semantic stage label for a live foreground turn summary, forwarded into WorkGroup. */
  liveLabel?: string;
  /** The chat's newest plan (latest-plan.ts, the pill's), passed to its last exchange only: its outermost header shows
   *  it as a chip while the exchange runs, or once it was cut short (PlanCard.tsx PlanHead). */
  plan?: LatestPlan;
  /** Loaded chat segments forwarded only to the exchange showing `plan` so PlanReveal can anchor earlier-exchange steps. */
  planSegs?: readonly Segment[];
}) {
  const { watchSegment, preparingWindow, subagents, tasks, scope, workflowCalls = NO_WORKFLOW_CALLS, lineStyle, collaborationRoles: rolesOn, manager, closeoutSegment, children } = useChatContext();
  const processBlocks = useMessageProcessBlocks();
  const turnDone = !live && !seg.turnContinues;
  const showFinishedDetails = turnDone && !trace;
  const collaborationRoles = rolesOn === true && !trace;
  const own = useMemo(() => exchangeSteps(seg), [seg]);
  // The chat's bidirectional virtualizer owns whether this exchange is in the DOM; SegmentView itself always draws
  // its full body when mounted (and is unmounted together with its row when it leaves the window and is not pinned).
  const revealIds = useMemo(() => segmentItemIds(seg), [seg]);
  // the subagents its subagents launched, each a card of its own by when it started (#5030); a trace shows the calls only.
  // Keyed by what places them, not the list: that changes with every subagent's tokens and steps.
  const nesting = trace ? "" : nestingKey(subagents);
  // the child sessions that started during this exchange, each a card among its steps (#5120, lib/child-cards.ts)
  const placed = trace ? undefined : children?.get(seg.id);
  const agyLaunchedUuids = useMemo(() => {
    if (!placed?.length) return undefined;
    const ids = new Set<string>();
    for (const step of own) {
      if (step.kind !== "tool" || (step.use.tool_name !== "Agent" && step.use.tool_name !== "Task")) continue;
      const sub = subagentFor(subagents, step.use, step.result);
      if (sub?.id) ids.add(sub.id.toLowerCase());
      const launched = step.result ? launchedBy(step.result)?.toLowerCase() : undefined;
      if (launched) ids.add(launched);
    }
    return ids.size > 0 ? ids : undefined;
  }, [own, placed, subagents]);
  const steps = useMemo(
    () => {
      const undrawn = placed?.filter((child) => {
        if (collaborationRoles && own.some((step) => spawnedChild(step, child.mid ?? mid, child.sid))) return false;
        if (agyLaunchedUuids && (child.mid ?? mid) === mid) {
          const uuid = agyStandaloneUuid(child.sid);
          if (uuid && agyLaunchedUuids.has(uuid)) return false;
        }
        return true;
      });
      return withChildSessions(nesting ? withNestedSubagents(own, subagents) : own, undrawn);
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [own, nesting, placed, collaborationRoles, agyLaunchedUuids, mid],
  );
  const turnStart = seg.user?.ts ?? seg.start;
  const ownPlanSegs = useMemo(() => (plan ? planSegs ?? [seg] : undefined), [plan, planSegs, seg]);
  const p = useMemo<WorkProps>(() => {
    const agent = (s: ToolStep) =>
      isNestedSubagentStep(s)
        ? nestedSubagentStatus(subagentFor(subagents, s.use, s.result))
        : agentStatus(s.result, subagentFor(subagents, s.use, s.result), !turnDone, s.use.tool_use_id ? tasks.notes.get(s.use.tool_use_id) : undefined);
    const activePlan = live || seg.cut ? plan : undefined;
    return { mid, sid, scope, expandFold, agentStatus: agent, segment: seg.id, workflowCalls, trace, lineStyle, collaborationRoles: rolesOn, manager, turnLive: live, plan: activePlan, planSegs: activePlan ? ownPlanSegs : undefined, cut: seg.cut, liveLabel: live ? liveLabel : undefined };
  }, [mid, sid, scope, expandFold, subagents, tasks, live, turnDone, seg.id, workflowCalls, trace, lineStyle, rolesOn, manager, plan, ownPlanSegs, seg.cut, liveLabel]);
  const identity = segmentIdentity(seg);
  const resolvedLineId = lineId ?? identity;
  const workIdentity = processBlocks.combineThinkingAndWork ? identity : `${identity}:work`;
  const workOpen = useWorkGroupExpansion(live || seg.cut ? `${scope}${turnWorkId(workIdentity)}` : undefined, live);
  const wasLive = useRef(live);
  if (live) wasLive.current = true;
  const workAnswer = useRef<HTMLDivElement>(null);
  const replyAnswer = useRef<HTMLDivElement>(null);
  const last = steps.findLast((s) => s.kind !== "thinking" || Boolean(s.item.text?.trim()));
  const lastText = steps.findLast((s): s is Extract<Step, { kind: "text" }> => s.kind === "text" && Boolean(s.item.text?.trim()));
  const sameStreamingItem = (item: Item) =>
    streamingItemId !== undefined && (item.id === streamingItemId || item.id.startsWith(`${streamingItemId}#`));
  const streamingDuplicatesLastText =
    incomingStreaming !== undefined &&
    Boolean(incomingStreaming.trim()) &&
    lastText !== undefined &&
    (streamingItemId !== undefined
      ? sameStreamingItem(lastText.item)
      : lastText.item.text?.trim() === incomingStreaming.trim());
  // A finished segment that already holds its persisted non-narration final reply must never let a
  // stale streaming/ended preview retire that final answer into the collapsed work group.
  // Likewise, a stale live preview that matches the latest persisted narration step must not render
  // a second copy below the expanded work timeline.
  const streaming = (!live && last?.kind === "text" && !last.item.narration) || streamingDuplicatesLastText
    ? undefined
    : incomingStreaming;
  const newWords = streaming !== undefined && (
    last?.kind !== "text" ||
    (streamingItemId !== undefined ? !sameStreamingItem(last.item) : last.item.text?.trimEnd() !== streaming.trimEnd())
  );
  const nodes = useMemo(
    () => workBlocks(steps, { live, turnStart, streaming: newWords, identity, interrupted: seg.cut, collaborationRoles, isOpen: (g) => workOpen ?? inOpenedFold(scope, g.seq) }),
    [steps, live, turnStart, newWords, identity, seg.cut, collaborationRoles, workOpen, scope],
  );
  const thinkingNodes = useMemo(() => {
    if (processBlocks.combineThinkingAndWork || !processBlocks.showThinkingBlock) return [];
    const thinkingSteps = steps.filter((s) => s.kind === "thinking");
    if (!thinkingSteps.length) return [];
    return workBlocks(thinkingSteps, { live, turnStart, identity: `${identity}:thinking`, interrupted: seg.cut, collaborationRoles, isOpen: (g) => workOpen ?? inOpenedFold(scope, g.seq) });
  }, [processBlocks.combineThinkingAndWork, processBlocks.showThinkingBlock, steps, live, turnStart, identity, seg.cut, collaborationRoles, workOpen, scope]);
  const workOnlyNodes = useMemo(() => {
    if (processBlocks.combineThinkingAndWork || !processBlocks.showWorkSteps) return [];
    const workSteps = steps.filter((s) => s.kind !== "thinking");
    if (!workSteps.length) return [];
    return workBlocks(workSteps, { live, turnStart, streaming: newWords, identity: `${identity}:work`, interrupted: seg.cut, collaborationRoles, isOpen: (g) => workOpen ?? inOpenedFold(scope, g.seq) });
  }, [processBlocks.combineThinkingAndWork, processBlocks.showWorkSteps, steps, live, turnStart, newWords, identity, seg.cut, collaborationRoles, workOpen, scope]);
  const thinkingProps = useMemo<WorkProps>(() => ({ ...p, thinkingBlock: true }), [p]);
  const workOnlyProps = useMemo<WorkProps>(() => ({ ...p, hideThinking: true }), [p]);
  useCallSeeker(scope, processBlocks.combineThinkingAndWork ? nodes : workOnlyNodes);
  // the pictures the agent looked at this turn, between its work and its last words
  const images = useMemo(() => turnImages(seg, getState().machines.find((m) => m.id === mid)?.name), [seg, mid]);
  // The same text slot serves the preview, trailing live narration, and final reply.
  let cut = nodes.length;
  const tail = nodes[cut - 1];
  if (tail?.kind === "step" && tail.step.kind === "text") cut--;
  let workOnlyCut = workOnlyNodes.length;
  const workOnlyTail = workOnlyNodes[workOnlyCut - 1];
  if (workOnlyTail?.kind === "step" && workOnlyTail.step.kind === "text") workOnlyCut--;
  const activeWorkNodes = processBlocks.combineThinkingAndWork ? nodes.slice(0, cut) : workOnlyNodes.slice(0, workOnlyCut);
  const latest = nodes.at(-1);
  const lastWords = latest?.kind === "step" && latest.step.kind === "text" ? latest.step.item : undefined;
  // A decoded botmux exchange (`botmux` is only on a BotMux session's messages) whose last words are only
  // BOTMUX_NOTHING_TO_SEND said everything in its replies to Lark (BotmuxReplies below): the control line is not drawn.
  // Raw mode, and any other words, stay as written.
  const decoded = useBotmuxMode() === "decode";
  const latestItem = decoded && seg.user?.botmux && streaming === undefined && lastWords?.text?.trim() === BOTMUX_SENTINEL ? undefined : lastWords;
  // The card above the transcript shows this exchange's closeout (#3612): its last words are drawn without the raw
  // block, and not at all when the block was all they said.
  const noCloseout = closeoutSegment === seg.id && streaming === undefined;
  const working = live && (streaming === undefined || batchedWords) && !activeWorkNodes.some((n) => n.kind === "group" && n.live);
  // When the dock bar already shows the foreground turn's status, skip the empty non-expandable
  // stream placeholder unless batched live text is streaming above it (#12380).
  const liveRow = processBlocks.showWorkSteps && working && (!dockTurnClock || streaming !== undefined) && <WorkGroup g={{ kind: "group", id: `work-live-${seg.id}`, children: [], live: true, startedAt: Date.parse(turnStart ?? "") || undefined }} p={processBlocks.combineThinkingAndWork ? p : workOnlyProps} />;
  const imageStrip = images.length > 0 && <LazyTurnImages images={images} mid={mid} sid={sid} cwd={getSession(mid, sid)?.cwd} />;
  // only a refusal's fallback draws a divider; any other change of model is the reply's own label (#26534)
  const divided = Boolean(seg.modelChange?.refusal);
  // the files this finished Agent exchange changed (cindy's TurnChangesCard): its own edits, never a Persona
  // conversation's (super rules 0 and 4), never while it runs, never in a supervision trace, and never when the page
  // starts inside it (no message of the user's): edits before the page would be missing from its counts
  // (and only while Settings › Agents › "Changed files after each reply" is on: off by default, lib/turn-changes-shown.ts)
  const cardOn = useTurnChangesShown();
  const memoryInjections = useStore((s) =>
    s.assistant?.memory_turn_display === true && !trace && seg.user && isOwnMessage(seg.user) && seg.memoryInjections?.length
      ? seg.memoryInjections
      : undefined,
  );
  const counted = processBlocks.showTurnChanges && cardOn && showFinishedDetails && lineStyle === "agents" && Boolean(seg.user);
  // the session's folder from the store, so the card follows it when it comes in after the transcript
  const cwd = useStore(() => (counted ? getSession(mid, sid)?.cwd : undefined));
  const changes = useMemo(() => (counted ? turnChanges(own, cwd) : null), [counted, own, cwd]);
  // the web pages the finished exchange used, in a Persona conversation and an Agent's alike (#9132)
  const sourced = processBlocks.showTurnSources && showFinishedDetails && Boolean(seg.user) && own.some(webStep);
  // what the finished exchange used, for its reply bar (#5426): the work summary's time when it has one summary
  const usage = showFinishedDetails ? usageKey(seg.usage) : undefined;
  const groups = usage ? nodes.filter((n) => n.kind === "group") : [];
  const usageMs = groups.length === 1 ? groups[0].durationMs : undefined;
  const toolViewEstimate = useMemo(() => (trace ? { views: 0, notifications: 0 } : estimateTurnToolViews(own)), [trace, own]);
  const toolViewCount = toolViewEstimate.views + toolViewEstimate.notifications;
  const [toolViewsPresent, setToolViewsPresent] = useState(false);
  // Standalone response fragments, pictures and tool views stay before the words that describe them.
  const lastWork = collaborationRoles ? activeWorkNodes.findLast((n) => n.kind === "group") : activeWorkNodes[activeWorkNodes.length - 1];
  const answerIdx = processBlocks.order.indexOf(MESSAGE_ANSWER_BODY);
  const workIdx = processBlocks.order.indexOf(MESSAGE_WORK_STEPS);
  const answerAfterWork = workIdx >= 0 && answerIdx > workIdx;
  const narrationInWork = Boolean(processBlocks.showWorkSteps && answerAfterWork && workOpen && lastWork?.kind === "group" && lastWork.live && !images.length && !toolViewsPresent);
  const engineSwitch = collaborationRoles ? seg.engineSwitch : legacyEngineSwitch(seg.engineSwitch);
  const switched = Boolean(engineSwitch);
  const approvalResult = isApprovalResult(seg.user?.injected);
  // The exchange's first-draw estimate (also the virtualizer's estimate before the row has been measured).
  const estimate = useMemo(() => segmentHeight(seg.user, nodes, divided, switched, toolViewEstimate.views, {
    notifyViews: toolViewEstimate.notifications,
    collaborationRoles,
  }) + (changes ? 12 + turnChangesHeight(changes) : 0) + (sourced ? 14 + SOURCES_HEIGHT : 0), [seg.user, nodes, divided, switched, toolViewEstimate, collaborationRoles, changes, sourced]);
  // the model that wrote the finished reply: named for people, the provider's own name a tap away (#26534)
  const replyModel = showFinishedDetails ? seg.replyModel : undefined;
  const latestAnswer = (latestItem || streaming !== undefined) && (
    <LatestAnswer key="latest-text" item={streaming === undefined ? latestItem : undefined} streaming={streaming} mid={mid} sid={sid} lineId={resolvedLineId}
      noCloseout={noCloseout || undefined} done={turnDone && !busy} cut={turnDone && seg.cut}
      usage={usage} usageMs={usageMs} ttftMs={showFinishedDetails ? seg.ttftMs : undefined} replyModel={replyModel} />
  );
  const moveAnswer = latestAnswer && wasLive.current && typeof document !== "undefined";
  const internalReview = useMemo(() => (!trace ? parseInternalCardReview(seg.user) : null), [trace, seg.user]);
  // During the lazy window handoff an interactive review would open its portal against a
  // short-lived owner. Reserve its collapsed height until the permanent row takes over.
  const mounted = !preparingWindow || !internalReview || live;
  const [reviewOpen, setReviewOpen] = useExpanded(`${scope}review:${seg.id}`);
  const rewindsHere = Boolean(useChatActions()?.rewind?.open);
  useReveal(scope, internalReview ? revealIds : [], () => {
    if (reviewOpen) return;
    setReviewOpen(true);
    return () => setReviewOpen(false);
  });
  const extras = (imageStrip || toolViewCount > 0) && (
    <>
      {imageStrip}
      {toolViewCount > 0 && <Suspense key="tool-views" fallback={null}><ToolViews steps={own} mid={mid} sid={sid} onContentChange={live ? setToolViewsPresent : undefined} /></Suspense>}
    </>
  );
  const turnMemoryNode = memoryInjections && processBlocks.turnMemoryPlacement !== "hidden" ? (
    <Suspense key="turn-memory" fallback={null}>
      <TurnMemoryInjections memories={memoryInjections} />
    </Suspense>
  ) : null;
  // A message the owner did not type has no menu of its own: "Rewind to here" goes with it (RewindSlot).
  const rewindHere = rewindsHere && !approvalResult && seg.user && !isOwnMessage(seg.user) && <Suspense fallback={null}><RewindSlot msg={seg.user} trace={trace} /></Suspense>;
  const segmentBody = (
    <Fragment>
      {/* the first message the conversation's new engine got (#5054): the switch divider above it, the user's words below */}
      {engineSwitch && <EngineSwitchDivider sw={engineSwitch} id={seg.id} item={switchItem(seg)} mid={mid} sid={sid} />}
      {seg.user && (renderTraceInput?.(seg.user, mid, sid) ?? (
          approvalResult || seg.user.injected?.kind === "extension_event" && !seg.user.promotedRelay
          ? <InjectedHint msg={seg.user} mid={mid} sid={sid} />
          : seg.user.source ? (
            <Suspense fallback={<div aria-hidden="true" className={seg.user.promotedRelay ? "h-10" : "h-24"} />}>
              <SourceMessage msg={seg.user} mid={mid} sid={sid} roleActivity={collaborationRoles && seg.user.source.kind === "supervision" && !seg.user.compactAutomated ? {
                live, failed: seg.cut === true, launcher: seg.engineSwitch?.to ?? launcher, model: seg.replyModel?.answered,
              } : undefined} />
            </Suspense>
          )
          : seg.user.injected ? <InjectedHint msg={seg.user} mid={mid} sid={sid} />
          : seg.user.botmux ? <Suspense fallback={rowLoading}><BotmuxPart msg={seg.user} mid={mid} sid={sid} bubble={(m) => <UserBubble msg={m} mid={mid} sid={sid} lineId={resolvedLineId} turnLive={!turnDone} />} /></Suspense>
          : seg.user.parts ? <MergedBubble msg={seg.user} mid={mid} sid={sid} lineId={resolvedLineId} />
          : seg.user.from ? <PeerMessage msg={seg.user} mid={mid} sid={sid} />
          : isLoopTick(seg.user) ? <LoopTick msg={seg.user} />
          : <UserBubble msg={seg.user} mid={mid} sid={sid} lineId={resolvedLineId} turnLive={(live || seg.turnWaiting === true) && !seg.steps.length && !seg.answer} />))}
      {rewindHere}
      {/* the reply below came from another model than the one before it (cindy: after the message that started it) */}
      {/* a Persona conversation's upstream refusal says why on this line, its notice drawing nothing (#23233) */}
      {seg.modelChange?.refusal && <ModelChangeDivider from={seg.modelChange.from} to={seg.modelChange.to} refusal={seg.modelChange.refusal} />}
      {live && <Fragment key="before-words">{beforeWords}</Fragment>}
      {messageStream[MESSAGE_PROCESS_BLOCKS_REGION](processBlocks, extras, (blockId) => {
        if (blockId === MESSAGE_TURN_MEMORY) {
          return turnMemoryNode;
        }
        if (blockId === MESSAGE_THINKING_BLOCK) {
          if (thinkingNodes.length === 0) return null;
          return <WorkNodes nodes={thinkingNodes} p={thinkingProps} live={live} />;
        }
        if (blockId === MESSAGE_WORK_STEPS) {
          const workProps = processBlocks.combineThinkingAndWork ? p : workOnlyProps;
          if (!activeWorkNodes.length && !liveRow) return null;
          return (
            <>
              {activeWorkNodes.length > 0 && (
                <WorkNodes nodes={activeWorkNodes} p={workProps} live={live} fade liveAnswerTarget={moveAnswer && narrationInWork ? workAnswer : undefined} />
              )}
              {liveRow}
            </>
          );
        }
        if (blockId === MESSAGE_ANSWER_BODY) {
          const hasAnswerContent = Boolean(latestAnswer || (replyModel && !latestAnswer) || own.some(botmuxStep) || (!live && beforeWords));
          if (!hasAnswerContent) return null;
          return (
            <>
              {!live && <Fragment key="before-words">{beforeWords}</Fragment>}
              {moveAnswer ? (
                <>
                  <div ref={replyAnswer} className="contents" />
                  <LiveAnswerPosition target={narrationInWork ? workAnswer : replyAnswer}>{latestAnswer}</LiveAnswerPosition>
                </>
              ) : latestAnswer}
              {/* the model that wrote the reply, under its words (Answer) or, with no words, under its work (#26534) */}
              {replyModel && !latestAnswer && <ReplyModelLabel model={replyModel} />}
              {own.some(botmuxStep) && <Suspense key="botmux-replies" fallback={null}><BotmuxPart steps={own} mid={mid} /></Suspense>}
            </>
          );
        }
        if (blockId === MESSAGE_TURN_SOURCES) {
          if (!sourced) return null;
          return <Suspense key="turn-sources" fallback={null}><TurnSources steps={own} /></Suspense>;
        }
        if (blockId === MESSAGE_TURN_CHANGES) {
          if (!changes) return null;
          return <LazyTurnChanges key="turn-changes" changes={changes} mid={mid} sid={sid} cwd={cwd} />;
        }
        return null;
      })}
    </Fragment>
  );
  return (
    <section ref={watchSegment} className="flex flex-col gap-3.5" style={{ "--seg-est": `${estimate}px` } as CSSProperties} data-segment data-segment-identity={identity} data-comment-turn={seg.user?.id}>
      {mounted ? (
        internalReview ? (
          <div data-internal-card-review={internalReview.source} className="rounded-control border border-line bg-inset/60 px-3 py-2">
            <DisclosureHeader open={reviewOpen} onToggle={() => setReviewOpen((v) => !v)} chevron="end" chevronSize={11} chevronClassName="text-ink-3"
              className="flex w-full min-w-0 items-center gap-2 text-label text-ink-2 transition-colors hover:text-ink">
              <Icon name="eye" size={13} stroke={2} className="shrink-0 text-ink-3" />
              <span className="min-w-0 flex-1 truncate">
                {t(turnDone ? "chat-delegate.review_turn_done" : "chat-delegate.review_turn_live", { source: internalReview.source })}
              </span>
            </DisclosureHeader>
            <DisclosureBody open={reviewOpen} lazy className="mt-2.5 flex flex-col gap-3.5 border-t border-line pt-2.5">{segmentBody}</DisclosureBody>
          </div>
        ) : (
          segmentBody
        )
      ) : <div style={{ height: estimate }} aria-hidden />}
    </section>
  );
});

/** The Sources row's height as drawn (TurnSources.tsx: one line of chips), for an exchange's estimate. */
const SOURCES_HEIGHT = 28;

/** A step that may name web pages: a web call, or folded work that carries some (lib/turn-sources.ts reads them). */
function webStep(s: Step): boolean {
  return s.kind === "tool" ? s.use.tool_name === "WebSearch" || s.use.tool_name === "WebFetch" : s.kind === "fold" && Boolean(s.item.fold?.sources?.length);
}

/** A step that sent a reply to Lark (completed, successful `botmux send`), or folded work that holds some. */
function botmuxStep(s: Step): boolean {
  return s.kind === "tool" ? s.use.botmux?.kind === "reply" && Boolean(s.result) && !s.result?.is_error : s.kind === "fold" && Boolean(s.item.fold?.botmux?.length);
}

/** The message's transcript item that carried the switch's block (its rest is fetched from it when the hub cut it). */
function switchItem(seg: Segment): Item | undefined {
  return seg.user?.rawInput?.find((i) => i.kind === "text" && i.text?.includes(`kind="${ENGINE_SWITCH_KIND}"`));
}
