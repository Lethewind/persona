import { EvidenceLinks } from "../assistant/EvidenceLink";
// What the agent is waiting on (questions, plans, permissions, terminal dialogs, MCP forms and links), as Beautiful UI's Approval Card.
import { Component, createContext, Fragment, Suspense, useCallback, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type ErrorInfo, type ReactNode, type RefObject } from "react";
import ReactMarkdown, { type Components } from "react-markdown";
import { cardOffer, offersHandBack } from "../../lib/card-actions";
import { api, ApiError, enc } from "../../lib/api";
import { answerCard, interruptCardAnswer, usePendingLine, type AnswerFrom } from "../../lib/card-answer";
import { isCommandPrompt } from "../../lib/command-prompt";
import { cardKeyAction, focusComposer } from "../../lib/card-keys";
import { composing } from "../../lib/send-history";
import { EDITABLE } from "../../lib/shortcuts";
import { lazyPage } from "../../lib/lazy-page";
import { reloadCardChunk } from "../../lib/card-chunk-reload";
import { mergeRefs } from "../../lib/tap-guard";
import type { DelegatedAnswer } from "../../lib/delegate";
import { delegateLines, recommendedLabels } from "../../lib/delegate-lines";
import { isDelegating } from "../../lib/delegate-reads";
import { timeMs } from "../../lib/times";
import { supervisorHeld } from "../../lib/supervisor-held";
import { Choice, DigitHint } from "./Choice";
import { cardLinkWords } from "./card-links";
import { optionPreviewText } from "../../lib/option-preview";
import { BUSY_MOTION, spinStyle } from "../../lib/busy-motion";
import { appArchiveDeps, archiveAgent, archiveSession } from "../../lib/agent-archives";
import { isSessionReview } from "../../lib/types";
import type { Interaction } from "../../lib/types";
import type { TurnAsk } from "../../lib/turn-asks";
import { answerLines } from "../../lib/answered";
import { answerBlock, isNativeAsyncQuestion, safeWebURL, sessionCan } from "../../lib/format";
import { modeTitle, PERMISSION_MODE_IDS } from "../../lib/session-actions";
import { interactionAskLine } from "../../lib/inbox";
import { plainMarkdown } from "../../lib/plain-markdown";
import { cardToolName } from "../../lib/turns";
import { isCommandInput, isSecretHandoff, isSecretRun, optionDisplay } from "../../lib/tool-detail";
import { RecommendedTag } from "../../ui/RecommendedTag";
import { dropAnswered, getSession, useStore, type AnsweredCard as Answered } from "../../lib/store";
import { useChildRow } from "../../lib/use-child-sessions";
import { isSide } from "../../lib/side-fold";
import { loadPreviousPlan, planFeedback, planLinesText, type PlanNote } from "../../lib/plan-review";
import { Button, Collapse, cx, EASE, IconButton, Kbd, Loading, Menu, SECRET_INPUT, toast, useMenu } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { DisclosureButton } from "../../ui/Disclosure";
import remarkGfm from "../../ui/remark-gfm-parse";
import type { MenuItem } from "../../ui/menu-model";
import { ANSWERED_LIST_MAX, cardFold, cardLine, nextWaiting, showsAnswered } from "./dock";
import { useCardCut, useFitsAboveRow } from "./card-cut";
import { FoldRow } from "./FoldRow";
import { answeredShown, answeredTally, keptAnswers, latestAnswer, nextRun, runPosition, tallyDetail, answeredHideAt } from "./card-stack";
import { CardDetails, CardText, WholeText } from "./CardDetails";
import { agentName, sessionAgent } from "../../lib/agent-kind";
import { conversationRoute } from "../../lib/conversation-page";
import { cardState, requestRoute } from "../../lib/card-focus";
import { useDirectionName } from "../../lib/direction-names";
import { displayInteractionTitle, resolveInteractionFallbackTitle } from "../../lib/interaction-title";
import { sameManager } from "../../lib/manager-choice";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import { clickLink, linkHref } from "../../lib/link-more";
import { t } from "../../i18n";
import { StatusMark } from "../../ui/StatusMark";
import { useChatSlotSurface } from "../../core/chat-slot-surface";
import { ModuleCard, useCardRenderer } from "../../core/ModuleCard";
import { useComposition } from "../../lib/ime";
import { ContextView } from "../../ui/ContextView";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { reportBoundary } from "../../lib/error-hook";
import { isChunkError } from "../PageBoundary";
import { OverlayBoundary } from "../LazyOverlay";
import { useChatCardTapGuard, useChatTapGuardView } from "./card-tap-guard";
import { decisionKey } from "../../lib/decision-pager";
import { isConversationReplyCard } from "../../lib/conversation-reply-card";
import { ApprovalHostChat } from "./chat-context";
import { DecisionCardContext, editorVersion, useDecisionEditor } from "./decision-card";
import { underCard } from "./under-card";

/** Answers a card: the chat's cards and the overview's quick answers (Home, #4090) send through this. */
export async function resolve(ix: Interaction, body: Record<string, unknown>, from: AnswerFrom = {}) {
  const r = await answerCard(ix, body, from);
  if (!r.ok) toast(r.error, "error");
  else if (r.already) toast(t("chat-interactions.already_answered"), "info");
  return r.ok;
}

/**
 * A card's own keys while it holds keyboard focus (lib/card-keys.ts decides whose a key is): digits pick options,
 * Enter runs `enter` (the card's main action; an Enter on a focused control stays that control's), Esc hands focus back
 * to the composer and never answers. `focused` is when — and only when — the card's key hints (option digits, the Enter
 * badge) are drawn: a card at rest looks exactly as before. Spread `root` on the card's root element (Card does).
 */
export function useCardKeys({ enter, digit }: { enter?: () => boolean | void; digit?: (n: number) => boolean } = {}) {
  const ref = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState(false);
  const at = useRef({ enter, digit });
  at.current = { enter, digit };
  // a card this page cannot answer (a disabled fieldset, which stops its buttons but not a plain div's focus) shows no
  // hints: cardKeyAction already leaves its keys alone
  const answerable = () => !ref.current?.closest("fieldset[disabled]");
  const onKeyDown = (e: React.KeyboardEvent) => {
    const act = cardKeyAction(e.nativeEvent, ref.current);
    if (!act) return;
    if (act.kind === "esc") {
      // always this card's: the window's own Esc (ChatView's interrupt of a working agent) must not take it. The
      // composer is where focus goes when there is one to type into; without one (read-only) focus stays put
      e.preventDefault();
      e.stopPropagation();
      focusComposer();
    } else if (act.kind === "digit") {
      if (at.current.digit?.(act.digit)) e.preventDefault();
    } else if (at.current.enter?.() !== false) e.preventDefault();
  };
  return {
    focused,
    root: {
      ref,
      tabIndex: -1,
      "data-card-keys": true,
      onFocus: (e: React.FocusEvent<HTMLDivElement>) => setFocused(e.target === ref.current && answerable()),
      onBlur: (e: React.FocusEvent<HTMLDivElement>) => {
        if (!ref.current?.contains(e.relatedTarget)) setFocused(false);
      },
      onKeyDown,
    },
  };
}

type CardKeys = ReturnType<typeof useCardKeys>;

/**
 * A card waiting on you. No `onDismiss`: it has no "Hand back" (a card no computer's terminal can take back).
 * `looking`: a question the assistant is still deciding on (#544), marked as at work rather than waiting on the user.
 * `busy`: an answer to this card is on its way; hand back is off with the rest of its answers (#1120).
 * `cardKeys`: the card's own keyboard (useCardKeys); without it the card is only reachable by pointer, as before.
 * `shrink-0`: the box above the input scrolls (ChatView's dock), and a card with `overflow-hidden` would otherwise let
 * flex squeeze it below its content — its footer (the very buttons that answer it) out of sight below the fold.
 * `overflow-clip` rather than `overflow-hidden`: it clips to the rounded corners the same, but is not a scroll container,
 * so the footer's `sticky` follows the dock's scrolling and the buttons stay at its bottom edge while the card is taller
 * than the dock. `-bottom-1` cancels the dock's `p-1` (`bottom-0` would leave 4px of the body under the buttons).
 */
/** What modules mark the card with (core/module-host.ts `interaction.asked`): Card draws it in its kicker row. */
const CardMarks = createContext<React.ReactNode>(null);
/** The answer on its way for the card, as a line for its footer ("Sending: Allowed"); empty when none, or for its first
 *  moment online. InteractionCard says so (lib/card-answer.ts usePendingLine, past the card's own state) and disables
 *  every answer meanwhile. */
const SendingAnswer = createContext("");
/** Which child session asks (#5120): "From subagent · <title>" at the top of a card on its parent's page. InteractionCard
 *  says so for every kind but a tool approval, whose body already has that line (PermissionBody). */
const AskedFrom = createContext("");
/** What the card asks, in one line (its command, its question; InteractionCard): what its answer row says it answers
 *  while the rest of the card is out of view above it (card-cut.ts). */
const CardAbout = createContext("");
/** The pending stack's ear for which of its cards are cut off below its box (PendingCards' "N pending"). */
const CutReport = createContext<((key: string, cut: boolean) => void) | null>(null);
/** On the stack's first card while cards are cut off below: how many the stack holds ("N pending", 0 for none). */
const StackCount = createContext(0);
/** On the stack's first card while others wait behind it (PendingCards): folded, where it stands in the run ("2 / 6"),
 *  which opens them all; opened, "Show first only" in the same place, which folds them back. */
const QueueSlot = createContext<{ position: number; total: number; open: boolean; onToggle: () => void } | null>(null);

/** What the card asks of the reader, in the header: its icon and word in the kind's own tone, as a decision says it
 *  (DecisionRow.tsx, #23243). The kinds that do not pass one yet keep the old kicker line. */
export type CardKind = {
  icon: IconName; word: string; tone: "needs" | "attention" | "green" | "quiet";
  /** After the kind when the card names no source (AskedFrom): what it is about, as a question's own header says it. */
  detail?: string;
};
const KIND_TONE: Record<CardKind["tone"], string> = { needs: "text-status-needs-ink", attention: "text-attention", green: "text-green", quiet: "text-ink-2" };

/**
 * View in Chat and the tool loop's Skip are in a ⋯ at the end of the footer (CardMore). Questions put Skip beside
 * their answer controls. Why a card can't be skipped stays under its body. In To
 * decide its header also carries where the card stands in the run ("‹ 2 / 5 ›") and the task it is for, as its source.
 * Hand back stays in a question's header (#23385) wherever the hub offers it (`card.actions`, else `no_hand_back`), and under the
 * body on the other kinds. `viewSource`: the card's own way to the conversation it came from, outside To decide.
 */
export function Card({ title, titleContent, subtitle, subtitleRole, subtitleTone, kicker, kind, onDismiss, headerHandBack = false, skip, viewSource, busy, children, footer, footerError, scrollCue, looking = false, compact = false, dotTone = "warm", cardKeys, tapGuard, previewWhenTitleHidden }: { title: string; titleContent?: React.ReactNode; subtitle?: React.ReactNode; subtitleRole?: "status"; subtitleTone?: "attention"; kicker: string; kind?: CardKind; onDismiss?: () => void; headerHandBack?: boolean; skip?: { run: () => void; error?: string }; viewSource?: () => void; busy?: boolean; children: React.ReactNode; footer: React.ReactNode; footerError?: string; scrollCue?: boolean; looking?: boolean; compact?: boolean; dotTone?: "warm" | "needs"; cardKeys?: CardKeys; tapGuard?: { ref: RefObject<HTMLDivElement | null> }; previewWhenTitleHidden?: boolean }) {
  const marks = useContext(CardMarks);
  const sending = useContext(SendingAnswer);
  const from = useContext(AskedFrom);
  // the answer row stuck at the bottom of the box while the card's body is below it: the row says what it answers
  const end = useRef<HTMLDivElement>(null);
  const head = useRef<HTMLDivElement>(null);
  const row = useRef<HTMLDivElement>(null);
  const { cut, titleShown } = useCardCut(end, head, row);
  const about = useContext(CardAbout);
  const stack = useContext(StackCount);
  const report = useContext(CutReport);
  const cutKey = useId();
  useEffect(() => {
    if (!report) return;
    report(cutKey, cut);
    return () => report(cutKey, false);
  }, [report, cutKey, cut]);
  const answers = about && about !== title ? (previewWhenTitleHidden ? about : `${title} · ${about}`) : title;
  // A gated script already puts its summary near the title. Use the compact footer preview when that header scrolls away.
  const says = cut && (!titleShown || (!previewWhenTitleHidden && answers !== title));
  // brings the whole card into view (its title and command over its answers) and the focus onto it, as the line goes
  const reveal = (e: React.MouseEvent<HTMLButtonElement>) => {
    const card = e.currentTarget.closest<HTMLElement>("[data-pending-card]");
    card?.scrollIntoView({ block: "nearest" });
    card?.focus({ preventScroll: true });
  };
  const queue = useContext(QueueSlot);
  const decision = useContext(DecisionCardContext);
  const noSkip = decision?.skipHint;
  // the task a card in To decide is for: its header's source (#23279)
  const source = decision?.source;
  const handBackInHeader = headerHandBack && !compact && Boolean(onDismiss);
  const handBackHint = onDismiss ? t("chat-interactions.hand_back_hint") : undefined;
  // Hand back leaves the request to the computer's terminal.
  const handBack = onDismiss && (
    <button
      type="button"
      aria-label={t("chat-interactions.hand_back")}
      onClick={onDismiss}
      disabled={busy}
      data-card-answer
      title={handBackHint}
      aria-description={handBackHint}
      className={handBackInHeader
        ? "touch-hit inline-flex shrink-0 items-center gap-1.5 rounded-control px-2 py-1 text-[length:var(--chat-secondary)] leading-snug whitespace-nowrap text-ink-3 enabled:hover:bg-hover enabled:hover:text-ink-2 disabled:opacity-40"
        : "touch-hit inline-flex items-center gap-1.5 rounded-control bg-field px-2.5 py-1 text-label font-medium whitespace-nowrap text-ink-2 shadow-btn transition-colors enabled:hover:bg-hover enabled:hover:text-ink disabled:opacity-40"}
    >
      <Icon name="monitor" size={handBackInHeader ? 14 : 13} className="shrink-0" />
      {t("chat-interactions.hand_back")}
    </button>
  );
  const toSource = viewSource ?? decision?.viewSource;
  const more: MenuItem[] = [
    ...(skip ? [{ key: "skip", label: t("chat-interactions.decision_skip_label"), disabled: busy, onSelect: skip.run }] : []),
    ...(toSource ? [{ key: "source", label: t("chat-interactions.decision_view_source"), onSelect: toSource }] : []),
  ];
  const dotClass = dotTone === "warm" ? "bg-attention" : "bg-status-needs";
  const kickerLine = (
    <div className={cx("flex min-w-0 items-center gap-1.5 text-[11px] font-medium", !handBackInHeader && "mb-0.5", looking ? "text-ink-3" : "text-status-needs-ink")}>
      <StatusMark state={looking ? "working" : "needs_you"} size="sm" label={false} />
      <span className="shrink-0">{kicker}</span>
      {source && (
        <>
          <span aria-hidden className="shrink-0 text-ink-3">·</span>
          <span data-card-source title={source} className="min-w-0 truncate font-normal text-ink-2">{source}</span>
        </>
      )}
      {marks}
    </div>
  );
  const headerControls = (
    <>
      {stack > 1 && (
        <span data-chat-cards-count className="flex shrink-0 items-center gap-1 text-xs whitespace-nowrap text-ink-2">
          {t("chat-interactions.pending", { count: stack })}
          <Icon name="arrowDown" size={12} stroke={2.2} className="text-ink-3" />
        </span>
      )}
      {/* The queue chip opens or folds the cards waiting behind this one. */}
      {queue && (
        <button
          type="button"
          data-chat-cards-position
          onClick={queue.onToggle}
          aria-expanded={queue.open}
          aria-label={queue.open ? t("chat-interactions.first_only") : t("chat-interactions.queue_position_label", { position: queue.position, total: queue.total })}
          title={queue.open ? undefined : t("chat-interactions.queue_show_all")}
          className="touch-hit shrink-0 rounded-full bg-inset px-2 py-0.5 text-submeta font-medium whitespace-nowrap text-ink-2 tabular-nums shadow-hairline transition-colors hover:text-ink"
        >
          {queue.open ? t("chat-interactions.first_only") : t("chat-interactions.queue_position", { position: queue.position, total: queue.total })}
        </button>
      )}
      {decision?.position}
      {decision?.onCollapse && (
        <IconButton
          icon="chevron"
          label={t("chat-interactions.decision_collapse")}
          onClick={decision.onCollapse}
          size={28}
          iconSize={15}
          className="-mt-1 -mr-1.5"
        />
      )}
    </>
  );
  const answersLayout = cx("flex items-center justify-between gap-2", (sending || says || footerError) && "flex-wrap", says && "[&>:last-child]:order-2");
  const answersRow = (
    <>
      {says && (
        <button type="button" data-card-answers onClick={reveal} title={answers} aria-label={`${t("chat-interactions.show_card")}: ${answers}`} className="touch-hit order-1 flex min-w-0 flex-1 basis-40 items-center gap-1.5 text-left text-xs text-ink-2 transition-colors hover:text-ink max-sm:order-first max-sm:basis-full">
          <Icon name="unfold" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
          <span className="min-w-0 truncate">{answers}</span>
        </button>
      )}
      {sending && <p data-card-pending role="status" className="basis-full truncate text-[12px] text-ink-2">{sending}</p>}
      {footerError && <p role="alert" className="basis-full text-label text-attention">{footerError}</p>}
      {footer}
    </>
  );
  return (
    <div {...(cardKeys?.root ?? { tabIndex: -1 })} ref={tapGuard ? mergeRefs(tapGuard.ref, cardKeys?.root?.ref) : cardKeys?.root?.ref} data-pending-card aria-label={title} className="shrink-0 overflow-clip rounded-card bg-surface shadow-card outline-none dark:border dark:border-line dark:shadow-none focus-visible:ring-2 focus-visible:ring-accent" style={{ animation: `fade-up 150ms ${EASE} both` }}>
      <div className={compact ? "px-3.5 pt-3 pb-2" : "px-3.5 pt-3 pb-2.5"}>
        <div className="flex items-start justify-between gap-2.5">
          <div className="min-w-0 flex-1">
            {compact ? (
              <>
                {source && <p data-card-source title={source} className="mb-1 truncate pl-3.5 text-label text-ink-3">{source}</p>}
                <div ref={head} className="flex items-center gap-2 text-[14px] font-medium leading-snug text-ink">
                  <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", dotClass)} />
                  <span className="min-w-0 whitespace-pre-wrap break-words">{titleContent ?? cardLinkWords(title)}</span>
                  {marks}
                </div>
                {subtitle && (
                  <p role={subtitleRole} className={cx("mt-0.5 pl-3.5 text-label leading-snug", subtitleTone === "attention" ? "flex items-start gap-1.5 font-medium text-attention" : "text-ink-2")}>
                    {subtitleTone === "attention" && <Icon name="warning" size={13} className="mt-0.5 shrink-0" />}
                    <span>{subtitle}</span>
                  </p>
                )}
              </>
            ) : kind ? (
              <>
                {/* what it asks of you, then where it comes from: the kind is the header, never the card's own topic;
                    a hand back the card keeps in its header (#23385) sits at the row's end with the header's controls */}
                <div data-card-kicker-row={handBackInHeader ? "" : undefined} className="mb-1 flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
                  {/* basis-24: on a narrow card the controls take a line of their own before the source shrinks to nothing */}
                  <div className="flex min-w-0 flex-1 basis-24 items-center gap-1.5 text-label text-ink-2">
                    <span className={cx("flex shrink-0 items-center gap-1 font-semibold", looking ? "text-ink-3" : KIND_TONE[kind.tone])}>
                      <Icon name={kind.icon} size={13} className="shrink-0" />
                      {kind.word}
                    </span>
                    {/* in To decide the task leads (a subagent that asks then says so in the body), else who asks */}
                    {(source || from || kind.detail) && (
                      <>
                        <span aria-hidden className="shrink-0 text-ink-3">·</span>
                        <span data-permission-from={(!source && Boolean(from)) || undefined} data-card-source={source ? "" : undefined} title={source || from || kind.detail} className="min-w-0 flex-1 truncate">{source || from || kind.detail}</span>
                      </>
                    )}
                    {marks}
                  </div>
                  {handBackInHeader && (
                    <div className="ml-auto flex flex-wrap items-center justify-end gap-x-2 gap-y-1">
                      {headerControls}
                      {handBack}
                    </div>
                  )}
                </div>
                <div ref={head} className="text-card-title leading-snug font-semibold text-ink whitespace-pre-wrap break-words">{titleContent ?? cardLinkWords(title)}</div>
              </>
            ) : (
              <>
                {handBackInHeader ? (
                  <div data-card-kicker-row className="mb-0.5 flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
                    {kickerLine}
                    <div className="ml-auto flex flex-wrap items-center justify-end gap-x-2 gap-y-1">
                      {headerControls}
                      {handBack}
                    </div>
                  </div>
                ) : kickerLine}
                <div ref={head} className="text-[13.5px] font-medium text-ink whitespace-pre-wrap break-words">{titleContent ?? cardLinkWords(title)}</div>
              </>
            )}
          </div>
          {!handBackInHeader && <div className="flex shrink-0 items-center gap-1.5">{headerControls}</div>}
        </div>
        <div className={compact ? "mt-2.5" : "mt-2"}>
          {from && (!kind || source) && <p data-permission-from title={from} className="mb-2 truncate text-[12px] leading-snug text-ink-3">{from}</p>}
          {children}
        </div>
        {/* Skip sits in the card's ⋯: why it can't be skipped, and a skip that failed, stay in view under its answers */}
        {(noSkip || skip?.error) && (
          <div data-card-notes className="mt-2 flex flex-col gap-1 text-label">
            {noSkip && <span className="text-ink-3">{noSkip}</span>}
            {skip?.error && <span role="alert" className="text-attention">{skip.error}</span>}
          </div>
        )}
        {handBack && !handBackInHeader && <div className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">{handBack}</div>}
        <div ref={end} aria-hidden className="h-0" />
      </div>
      {/* When cut, the preview goes before the main answers, fitting on their row when there is room. With a ⋯, the
          answers keep that row's layout in a box of their own and the ⋯ ends the row. */}
      <div
        ref={row}
        data-card-actions
        className={cx(
          "sticky -bottom-1",
          compact
            ? cx("bg-surface px-3.5 pt-1 pb-3", cut && "border-t border-line pt-2")
            : cx("border-t border-line bg-inset px-3", headerHandBack ? "py-1" : "py-2"),
          more.length ? "flex items-center gap-1" : answersLayout,
        )}
      >
        {scrollCue && cut && (
          <span aria-hidden data-question-overflow className="pointer-events-none absolute inset-x-0 bottom-full flex h-4 items-center justify-center bg-linear-to-t from-surface to-transparent">
            <Icon name="chevron" size={12} className="text-ink-3" />
          </span>
        )}
        {more.length ? (
          <>
            <div data-card-footer className={cx("min-w-0 flex-1", answersLayout)}>{answersRow}</div>
            <CardMore items={more} disabled={busy} />
          </>
        ) : answersRow}
      </div>
    </div>
  );
}

/** A terminal dialog's option: its words without the "(Recommended)" suffix, the "Recommended" tag instead. */
export function OptionLabel({ label }: { label: string }) {
  const shown = optionDisplay(label);
  return (
    <span className="block text-[13px] text-ink">
      {shown.text}
      {shown.recommended && <RecommendedTag />}
    </span>
  );
}

function SendArrow({ ready, onClick, label, busy, kbd }: { ready: boolean; onClick: () => void; label: string; busy?: boolean; /** While the card has keyboard focus: the Enter that runs this. */ kbd?: boolean }) {
  return (
    <span className="flex items-center gap-1.5">
      {kbd && <Kbd>Enter</Kbd>}
      <button
        type="button"
        aria-label={label}
        title={label}
        disabled={!ready || busy}
        onClick={onClick}
        className="touch-hit flex size-7 items-center justify-center rounded-[8px] transition-[background-color,color,transform] duration-200 enabled:active:scale-[0.96]"
        style={{ background: ready ? "var(--ink)" : "var(--field)", color: ready ? "var(--surface)" : "var(--ink-3)", boxShadow: ready ? "inset 0 1px 0 rgba(255,255,255,0.14)" : "var(--shadow-btn)" }}
      >
        <Icon name="up" size={14} stroke={2.5} />
      </button>
    </span>
  );
}

/** A card's secondary actions (Skip, View in Chat) behind the ⋯ at its footer's end, as a decision keeps its own
 *  (DecisionRow.tsx, #23243): off the card until asked for, so the card leads with its question and answers. */
function CardMore({ items, disabled }: { items: MenuItem[]; disabled?: boolean }) {
  const menu = useMenu();
  if (!items.length) return null;
  return (
    <>
      <IconButton icon="more" label={t("chat-chatview.more_actions")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={disabled} />
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={196} items={items} />}
    </>
  );
}

function ToolLoopCard({ ix }: { ix: Interaction }) {
  const [busy, setBusy] = useState(false);
  const [skipError, setSkipError] = useState<string>();
  const sending = useRef(false);
  const keys = useCardKeys();
  const tapGuard = useChatCardTapGuard(ix);
  const q = ix.questions?.[0];
  const options = q?.options;
  if (!q || !options || options.length !== 2) return null;
  const send = async (label: string) => {
    if (sending.current) return;
    sending.current = true;
    setBusy(true);
    try {
      await resolve(ix, { answers: { [q.question]: label } });
    } finally {
      sending.current = false;
      setBusy(false);
    }
  };
  // Skip where the hub offers it (#24222): the check can be taken back, and the hub takes nothing but its two options
  // otherwise, so there is no answer of one's own
  const skip = async () => {
    if (sending.current) return;
    sending.current = true;
    setBusy(true);
    try {
      const result = await answerCard(ix, { cancel: true });
      setSkipError(result.ok ? undefined : result.error);
    } finally {
      sending.current = false;
      setBusy(false);
    }
  };
  return (
    <Card
      kicker={t("chat-interactions.tool_loop_kicker")}
      title={q.question}
      cardKeys={keys}
      tapGuard={tapGuard}
      busy={busy}
      skip={cardOffer(ix.card, "skip", false).offered ? { run: () => void skip(), error: skipError } : undefined}
      footer={options.map((option, i) => (
        <Button key={i} tone={i === 0 ? "quiet" : "primary"} className="min-w-0 shrink" title={option.label} disabled={busy} onClick={() => void send(option.label)} testId={`tool-loop-option-${i}`}>
          <span className="truncate">{option.label}</span>
        </Button>
      ))}
    >
      {null}
    </Card>
  );
}

const SessionReviewCard = lazyPage(() => import("./SessionReviewCard").then((m) => m.SessionReviewCard));

/** Safely renders inline backtick code spans inside plain-text question titles without full markdown parsing; web
 *  addresses outside them are links (card-links.tsx), as the chat links none inside code. */
function renderInlineCode(text: string): ReactNode {
  const parts = text.split(/(`[^`\n]+`)/g);
  if (parts.length === 1) return cardLinkWords(text);
  return parts.map((part, i) =>
    part.startsWith("`") && part.endsWith("`") && part.length > 2 ? (
      <code key={i} className="rounded bg-inset px-1 py-0.5 font-mono text-[0.9em] font-normal text-ink">
        {part.slice(1, -1)}
      </code>
    ) : (
      <Fragment key={i}>{cardLinkWords(part)}</Fragment>
    ),
  );
}

const DELEGATING_SLOW_SECONDS = 60;

function formatElapsed(seconds: number): string {
  const clamped = Math.max(0, Math.floor(seconds));
  const m = Math.floor(clamped / 60);
  const s = clamped % 60;
  return `${m}:${String(s).padStart(2, "0")}`;
}

function DelegatingBanner({ ix }: { ix: Interaction }) {
  const createdMs = timeMs(ix.created_at);
  const fallbackStart = useRef<number>(Date.now());
  const startMs = createdMs || fallbackStart.current;
  const [elapsed, setElapsed] = useState(() => Math.max(0, Math.floor((Date.now() - startMs) / 1000)));
  useEffect(() => {
    const update = () => setElapsed(Math.max(0, Math.floor((Date.now() - startMs) / 1000)));
    update();
    const timer = window.setInterval(update, 1000);
    return () => window.clearInterval(timer);
  }, [startMs]);

  const supervisorSid = ix.folded_under;
  const supervisorMid = ix.folded_under_machine_id || ix.machine_id;
  const reviewerRoute: Route = supervisorSid
    ? { name: "session", mid: supervisorMid, sid: supervisorSid, ...(ix.manager ? { manager: ix.manager } : {}) }
    : { name: "persona", ...(ix.manager ? { manager: ix.manager } : {}) };
  const reviewerLabel = supervisorSid ? t("chat-delegate.looking_reviewer_supervisor") : t("chat-delegate.looking_reviewer_main");
  const slow = elapsed >= DELEGATING_SLOW_SECONDS;

  return (
    <div data-delegating className="mb-2 flex items-start gap-2 rounded-control bg-inset px-2.5 py-2 text-[12px] leading-snug shadow-hairline">
      <span className="mt-0.5 shrink-0"><StatusMark state="working" size="sm" label={false} /></span>
      <span className="min-w-0 flex-1">
        <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
          <span className="font-medium text-ink">{t("chat-delegate.looking")}</span>
          <span data-delegating-elapsed className="text-[11px] text-ink-3 tabular-nums">{formatElapsed(elapsed)}</span>
          <a
            href={href(reviewerRoute)}
            onClick={(e) => onLinkClick(e, reviewerRoute)}
            data-delegating-reviewer
            className="ml-auto text-[11px] font-medium text-accent-ink hover:underline"
          >
            {reviewerLabel} · {t("chat-delegate.looking_view_reviewer")}
          </a>
        </span>
        <span className="block pt-0.5 text-ink-3">{t("chat-delegate.looking_hint")}</span>
        {slow && <span data-delegating-slow className="block pt-0.5 text-orange">{t("chat-delegate.looking_slow_hint")}</span>}
      </span>
    </div>
  );
}

function QuestionPager({ page, total, answered, goTo }: {
  page: number;
  total: number;
  answered: (page: number) => boolean;
  goTo: (page: number) => void;
}) {
  const menu = useMenu();
  const pages = Array.from({ length: total }, (_, i) => i);
  const progress = t("chat-interactions.questions_answered", { count: pages.filter(answered).length });
  const position = t("chat-interactions.question_position", { position: page + 1, total });
  const arrow = "flex size-7 shrink-0 items-center justify-center rounded-control text-ink-2 enabled:hover:bg-hover disabled:opacity-35 [@media(pointer:coarse)]:size-11";
  return (
    <>
      <span role="group" aria-label={t("chat-interactions.question_navigation")} className="flex shrink-0 items-center">
        <button type="button" aria-label={t("chat-interactions.previous_question")} disabled={page === 0} onClick={() => goTo(page - 1)} className={arrow}>
          <Icon name="chevronLeft" size={15} stroke={2.2} />
        </button>
        <button
          type="button"
          aria-haspopup="menu"
          aria-expanded={Boolean(menu.anchor)}
          onClick={menu.open}
          className="flex min-h-7 min-w-11 items-center justify-center rounded-control px-1 text-label leading-snug whitespace-nowrap text-ink hover:bg-hover [@media(pointer:coarse)]:min-h-11"
        >
          <span aria-live="polite" aria-atomic="true" className="tabular-nums">
            <span className="sr-only">{position}</span>
            <span aria-hidden className="flex items-center gap-1 font-semibold">
              {page + 1} / {total}
              <Icon name="chevron" size={12} className="text-ink-2" />
            </span>
          </span>
        </button>
        <button type="button" aria-label={t("chat-interactions.next_question")} disabled={page === total - 1} onClick={() => goTo(page + 1)} className={arrow}>
          <Icon name="chevronRight" size={15} stroke={2.2} />
        </button>
      </span>
      <span role="status" className="text-submeta whitespace-nowrap text-ink-3 tabular-nums">{progress}</span>
      {menu.anchor && (
        <Menu anchor={menu.anchor} onClose={menu.close} side="top" items={pages.map((i) => ({
          key: String(i),
          label: t("chat-interactions.question_n", { n: i + 1 }),
          current: i === page,
          hint: answered(i) ? t("chat-interactions.question_answered") : undefined,
          onSelect: () => goTo(i),
        }))} />
      )}
    </>
  );
}

const QUESTION_BODY_ELEMENTS = ["p", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "strong", "em", "del", "code", "pre", "blockquote", "a", "br", "hr"];
// a page of this app opens in place, as an address in the card's plain words does (card-links.tsx)
const questionBodyLinks: Components = {
  a: ({ href, title, children }) => href
    ? <a href={linkHref(href) ?? href} title={title} target="_blank" rel="noreferrer noopener" onClick={(e) => clickLink(e, href)}>{children}</a>
    : <>{children}</>,
};
const foldedQuestionBodyLinks: Components = { a: ({ children }) => <>{children}</> };

/** A question's body, or with `option` an option's preview (lib/option-preview.ts): a well folded past the body's limit,
 *  with Show full text. An option's preview is monospace plain text, its lines and indentation kept (a mockup's columns),
 *  under its option and lined up with the option's words. */
function QuestionBodyPreview({ text, markdown, option = false }: { text: string; markdown: boolean; option?: boolean }) {
  const id = useId();
  const [open, setOpen] = useState(false);
  const content = useRef<HTMLDivElement>(null);
  const limit = useRef<HTMLSpanElement>(null);
  const [size, setSize] = useState({ height: 0, limit: 0 });
  const cut = size.height > size.limit;

  useLayoutEffect(() => {
    const words = content.current;
    const cap = limit.current;
    if (!words || !cap) return;
    // Measure the limit independently of the transition so the focused button stays mounted while closing.
    const measure = () => {
      const height = words.offsetHeight;
      const limit = cap.offsetHeight;
      setSize((previous) => previous.height === height && previous.limit === limit ? previous : { height, limit });
    };
    measure();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(words);
    observer?.observe(cap);
    return () => observer?.disconnect();
  }, [text, markdown]);

  return (
    <div data-question-body data-option-preview={option || undefined} className={cx("min-w-0 rounded-control bg-inset px-3 py-2 font-normal",
      option ? "ml-3 font-mono text-label leading-snug text-ink-2" : "mb-2 text-meta leading-relaxed text-ink")}>
      {cut && (
        <DisclosureButton kind="full" open={open} onToggle={() => setOpen((value) => !value)} controls={id}
          className="mb-1 -ml-2 motion-reduce:[&_*]:transition-none" />
      )}
      <div id={id} className="question-body-preview relative overflow-clip" data-folded={cut && !open || undefined}
        style={open && cut ? { maxHeight: size.height } : undefined}>
        <span ref={limit} className="question-body-limit" aria-hidden="true" />
        <div ref={content} className={markdown ? "prose-j prose-sm prose-compact flow-root" : cx("whitespace-pre-wrap", option ? "[overflow-wrap:anywhere]" : "break-words")}>
          {markdown ? (
            // Use only the display subset here. Every fence stays ordinary code, including view and diagram fences.
            <ReactMarkdown remarkPlugins={[remarkGfm]} allowedElements={QUESTION_BODY_ELEMENTS} skipHtml unwrapDisallowed
              urlTransform={(url) => safeWebURL(url)} components={cut && !open ? foldedQuestionBodyLinks : questionBodyLinks}>
              {text}
            </ReactMarkdown>
          ) : cut && !open ? text : cardLinkWords(text)}
        </div>
      </div>
    </div>
  );
}

export function QuestionCard({ ix, canApprove, onAnswer }: { ix: Interaction; canApprove: boolean; onAnswer?: (answers: Record<string, string>) => Promise<boolean> }) {
  const ime = useComposition();
  const qs = ix.questions ?? [];
  const localOnly = ix.tool_name === "persona_triage" && !canApprove;
  const decision = useContext(DecisionCardContext);
  const draftKey = decision && decisionKey(ix);
  const version = draftKey ? JSON.stringify(qs) : "";
  const stored = draftKey ? decision?.drafts.get(draftKey) : undefined;
  const draft = stored?.version === version ? stored : undefined;
  const [qi, setQi] = useState(() => draft?.page ?? 0);
  const [picked, setPicked] = useState<Record<number, string[]>>(() => draft?.picks ?? {});
  const [custom, setCustom] = useState<Record<number, string>>(() => draft?.custom ?? {});
  const [busy, setBusy] = useState(false);
  const [skipError, setSkipError] = useState<string>();
  const submitting = useRef(false);
  const q = qs[qi];
  // picking on a single-select slides to the next question by itself, a beat later; going on before that (Enter, the
  // arrow) cancels the slide, or the two would advance a question each and skip one
  const slide = useRef<number | undefined>(undefined);
  const drafts = decision?.drafts;
  useLayoutEffect(() => {
    if (draftKey) drafts?.set(draftKey, { version, page: qi, picks: picked, custom });
  }, [drafts, draftKey, version, qi, picked, custom]);
  const clearSlide = () => clearTimeout(slide.current);
  useEffect(() => () => clearTimeout(slide.current), [ix.id]);
  const goTo = (next: number | ((i: number) => number)) => {
    clearSlide();
    setQi(next);
  };
  const advance = () => goTo((i) => Math.min(qs.length - 1, i + 1));
  // the card's own keys (a hook, so before the early return): digits pick this question's options, Enter is what the
  // send arrow does, Esc is the card's wherever in it focus sits
  const keys = useCardKeys({
    digit: (n) => {
      const o = q?.options?.[n - 1];
      if (!o || busy || (localOnly && o.action !== "defer")) return false;
      toggle(o.label);
      return true;
    },
    enter: () => {
      if (busy || (last ? !all : !(answered(qi) && allowed(qi)))) return false;
      if (last) void send();
      else advance();
    },
  });
  // paging to another question shows a new option set: its answers restart the guard window
  const tapGuard = useChatCardTapGuard(ix, `:q${qi}`);
  const toggleRef = useRef<(label: string) => void>(() => {});

  useEffect(() => {
    if (!q || busy || (!canApprove && !localOnly)) return;
    const hidden = (el: Element): boolean => {
      for (let c: HTMLElement | null = el as HTMLElement; c; c = c.parentElement) {
        if (c.matches("[inert],[hidden],[aria-hidden=true],[data-chat-cards].hidden") || c.style.gridTemplateRows === "0fr") return true;
        const cs = getComputedStyle(c);
        if (cs.display === "none" || cs.visibility === "hidden") return true;
      }
      return false;
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || composing(e) || e.ctrlKey || e.metaKey || e.altKey || !/^[1-9]$/.test(e.key)) return;
      const root = keys.root.ref.current;
      if (!root?.isConnected || root.closest("fieldset[disabled]") || hidden(root)) return;
      for (const o of document.querySelectorAll("[role=dialog],[role=alertdialog],[role=menu],[aria-modal=true],dialog[open],aside[data-side-panel]")) {
        if (o.contains(root) || o.closest("[data-closing]") || hidden(o)) continue;
        if (o.tagName === "ASIDE" && (root.closest("[role=dialog],[aria-modal=true]") || getComputedStyle(o).position !== "fixed")) continue;
        return;
      }
      const el = e.target instanceof Element ? e.target : null;
      if (el && (el.closest(EDITABLE) || el.closest("[data-context-view], [data-question-body]") || (el as HTMLElement).isContentEditable || (el.closest("[data-card-keys]") ?? root) !== root)) return;
      const opt = q.options?.[Number(e.key) - 1];
      if (!opt || (localOnly && opt.action !== "defer")) return;
      e.preventDefault();
      toggleRef.current(opt.label);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [q, busy, canApprove, localOnly, keys.root.ref]);

  const fallbackSourceRoute = useStore((s) => {
    if (decision || !isConversationReplyCard(ix) || !ix.session_id) return undefined;
    const row = getSession(ix.machine_id, ix.session_id);
    if (row?.deleted) return undefined;
    const route = conversationRoute(ix.machine_id, ix.session_id, s.sessions, s.assistant, row);
    if (route.name === "session") return { ...route, view: "chat" } as const;
    return route.name === "persona" && s.assistant?.machine_id !== ix.machine_id ? { ...route, mid: ix.machine_id } : route;
  });
  if (!q) return null;
  const looking = isDelegating(ix);
  const picks = recommendedLabels(qs, ix.delegate?.recommend);
  // a recommendation that is the options' own words shows on them, not again in the context
  const onOptions = picks.every((p) => p.length > 0);
  const context = delegateLines(ix.delegate).filter((l) => !(l.key === "recommend" && onOptions));
  const last = qi === qs.length - 1;
  const answered = (i: number) => (picked[i]?.length ?? 0) > 0 || Boolean(custom[i]?.trim());
  // A card that became read-only after a pick must not submit that now-disabled answer. Only explicit defer choices
  // remain valid; the custom field and every message-sending option are disabled below.
  const allowed = (i: number) => !localOnly || ((picked[i]?.length ?? 0) > 0 && !custom[i]?.trim() &&
    (picked[i] ?? []).every((label) => qs[i].options?.some((o) => o.label === label && o.action === "defer")));
  const all = qs.every((_, i) => answered(i) && allowed(i));

  const send = async (directLabel?: string) => {
    if (submitting.current || directLabel === undefined && !all) return;
    submitting.current = true;
    clearSlide();
    setBusy(true);
    setSkipError(undefined);
    const answers: Record<string, string> = {};
    if (directLabel === undefined) {
      qs.forEach((x, i) => {
        answers[x.question] = custom[i]?.trim() || (picked[i] ?? []).join(", ");
      });
    } else {
      // The pick's state update has not rendered yet, so carry its label into the immediate submission explicitly.
      answers[q.question] = directLabel;
    }
    try {
      // The caller owns completion: false keeps the picks for retry, and finally only unlocks the form.
      if (onAnswer) await onAnswer(answers);
      else await resolve(ix, { answers });
    } finally {
      submitting.current = false;
      setBusy(false);
    }
  };

  // Skip wherever the request can be cancelled, as iOS offers it (can_cancel, not where the card sits): a question the
  // manager asks itself has no terminal behind it to hand back to, so out of To decide this is how it is put aside
  const skipOffer = cardOffer(ix.card, "skip", Boolean(ix.can_cancel));
  const showSkip = skipOffer.offered && canApprove && !onAnswer;
  // an answer of one's own wherever the hub offers it, but not on a triage card this device can't answer: what is typed
  // would go to an Agent that has stopped (#24222, as on iOS)
  const writeOther = !localOnly && cardOffer(ix.card, "write_other", true).offered;
  const skip = async () => {
    if (!showSkip || skipOffer.disabled || submitting.current) return;
    submitting.current = true;
    clearSlide();
    setBusy(true);
    try {
      const result = await answerCard(ix, { cancel: true });
      setSkipError(result.ok ? undefined : result.error);
    } finally {
      submitting.current = false;
      setBusy(false);
    }
  };

  const toggle = (label: string) => {
    if (submitting.current) return;
    if (localOnly && !q.options?.some((o) => o.label === label && o.action === "defer")) return;
    clearSlide();
    const singleChoice = qs.length === 1 && !q.multi_select;
    const hasCustomAnswer = singleChoice && Boolean(custom[qi]?.trim());
    setCustom((c) => ({ ...c, [qi]: "" }));
    setPicked((cur) => {
      const have = cur[qi] ?? [];
      const next = q.multi_select ? (have.includes(label) ? have.filter((x) => x !== label) : [...have, label]) : [label];
      return { ...cur, [qi]: next };
    });
    if (singleChoice && !hasCustomAnswer) void send(label);
    else if (!q.multi_select && !last) slide.current = window.setTimeout(() => setQi((i) => Math.min(qs.length - 1, i + 1)), 380);
  };
  toggleRef.current = toggle;
  const singleChoiceAutoSubmit = qs.length === 1 && !q.multi_select && Boolean(q.options?.length) && !localOnly;
  const showSendArrow = !singleChoiceAutoSubmit || answered(qi) || busy;
  const card = (
    <Card
      kicker={q.header || t("chat-interactions.question")}
      kind={{ icon: "hand", word: t("chat-interactions.question"), tone: "needs", detail: q.header || undefined }}
      title={q.question}
      titleContent={ix.format === "markdown" ? <div className="font-normal whitespace-normal"><Markdown text={q.question} small compact /></div> : q.question.includes("`") ? renderInlineCode(q.question) : undefined}
      looking={looking}
      cardKeys={keys}
      tapGuard={tapGuard}
      headerHandBack
      onDismiss={onAnswer || !offersHandBack(ix) ? undefined : () => {
        clearSlide();
        void resolve(ix, { dismiss: true });
      }}
      footerError={skipError}
      scrollCue
      // the conversation a reply card came from, in the dock (To decide says it itself, DecisionPager)
      viewSource={fallbackSourceRoute && (() => navigate(fallbackSourceRoute))}
      busy={busy}
      footer={
        <>
          <span className="flex min-w-0 flex-wrap items-center gap-x-2">
            {qs.length > 1 && <QuestionPager page={qi} total={qs.length} answered={answered} goTo={goTo} />}
            {q.multi_select && <span className="text-submeta text-ink-3">{t("chat-interactions.multi_select")}</span>}
            {!showSendArrow && <span data-single-choice-hint className="text-submeta text-ink-3">{t("chat-interactions.single_choice_hint")}</span>}
          </span>
          {(showSkip || showSendArrow) && (
            <span className="flex shrink-0 items-center gap-2">
              {showSkip && <Button tone="quiet" size="sm" className="touch-hit" data-card-answer disabled={busy || skipOffer.disabled} onClick={() => void skip()}>
                {t("chat-interactions.decision_skip_label")}
              </Button>}
              {showSendArrow && <SendArrow ready={last ? all : answered(qi) && allowed(qi)} busy={busy} kbd={keys.focused} label={last ? t("chat-interactions.send_answer") : t("chat-interactions.next_question")} onClick={() => (last ? void send() : advance())} />}
            </span>
          )}
        </>
      }
    >
      {looking && <DelegatingBanner ix={ix} />}
      {context.length > 0 && (
        <div data-delegate-context className="mb-2 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
          <div className="mb-1 flex items-center gap-1.5 text-[11px] font-medium text-ink-3">
            <Icon name="sparkles" size={12} stroke={2.2} className="shrink-0" />
            {t("chat-delegate.context_title")}
          </div>
          <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-[12px] leading-snug">
            {context.map((l) => (
              <Fragment key={l.key}>
                <dt className="whitespace-nowrap text-ink-3">{l.label}</dt>
                <dd className="break-words whitespace-pre-wrap text-ink-2">{l.text}</dd>
              </Fragment>
            ))}
          </dl>
        </div>
      )}
      {q.body?.trim() && <QuestionBodyPreview key={`${ix.id}:${qi}`} text={q.body} markdown={q.body_format?.trim() === "markdown"} />}
      {ix.context_view != null && <ContextView key={ix.id} raw={ix.context_view} />}
      {/* with previews, more room between one option and the next than between an option and its own preview */}
      <div key={qi} className={cx("flex flex-col", q.options?.some((o) => optionPreviewText(o.preview)) ? "gap-3" : "gap-1.5")} style={{ animation: `fade-up 300ms ${EASE} both` }}>
        {(q.options ?? []).map((o, i) => {
          const choice = <Choice key={o.label} on={(picked[qi] ?? []).includes(o.label)} multi={q.multi_select} label={o.label} desc={o.description} pick={picks[qi]?.length ? picks[qi].includes(o.label) : q.recommend === o.label} hint={keys.focused && i < 9 ? i + 1 : undefined} disabled={localOnly && o.action !== "defer"} onClick={() => toggle(o.label)} marker row sending={busy && singleChoiceAutoSubmit && (picked[qi] ?? []).includes(o.label)} />;
          const preview = optionPreviewText(o.preview);
          // what the option would look like, under it and outside its button: reading it, or selecting its text,
          // never answers the card. Keyed by the card, as the body is: this card's place may take another card
          // (QuestionCard is keyed only for decisions), which starts folded.
          return preview ? (
            <div key={o.label} className="flex min-w-0 flex-col gap-1">
              {choice}
              <QuestionBodyPreview key={ix.id} text={preview} markdown={false} option />
            </div>
          ) : choice;
        })}
        {/* the answer that is none of the options, lined up with them: what is typed takes the place of a pick */}
        {writeOther && (
          <label className="flex min-h-11 items-center gap-2.5 rounded-control px-3 py-1.5 transition-colors focus-within:bg-hover hover:bg-hover">
            <Icon name="pencil" size={14} className="shrink-0 text-ink-3" />
            <input
              value={custom[qi] ?? ""}
              onFocus={clearSlide}
              onChange={(e) => {
                clearSlide();
                setCustom((c) => ({ ...c, [qi]: e.target.value }));
                if (e.target.value) setPicked((p) => ({ ...p, [qi]: [] }));
              }}
              {...ime.handlers}
              onKeyDown={(e) => e.key === "Enter" && !ime.busy(e.nativeEvent) && (last ? all && void send() : answered(qi) && allowed(qi) && advance())}
              placeholder={t("chat-interactions.custom_placeholder")}
              aria-label={t("chat-interactions.custom_answer")}
              // focused in a box that scrolls, it lands clear of the card's sticky answer row below and of a sticky title
              // above (the assistant's Pending tray), rather than under either
              className="min-w-0 flex-1 scroll-my-14 bg-transparent text-[13px] text-ink outline-none placeholder:text-ink-3"
            />
          </label>
        )}
      </div>
    </Card>
  );
  // The sticky row previews the current question. The stack's summary always names the first one.
  return <CardAbout.Provider value="">{card}</CardAbout.Provider>;
}

// The owner chose on 2026-12-06 that a plan's approval modes are rows, not a menu behind "Approve ▾": each says what it
// allows, so what an approval gives is read before it is given. The one that asks most is first, as a decision's
// recommended row is.
const MODES = [
  { key: "default", label: t("chat-interactions.mode_default"), means: t("chat-interactions.mode_default_means") },
  { key: "acceptEdits", label: t("chat-interactions.mode_accept_edits"), means: t("chat-interactions.mode_accept_edits_means") },
  { key: "bypassPermissions", label: t("chat-interactions.mode_bypass"), means: t("chat-interactions.mode_bypass_means") },
];

const PlanReview = lazyPage(() => import("./PlanReview").then((m) => m.PlanReview));
const NO_PLAN_NOTES: readonly PlanNote[] = [];

function usePreviousPlan({ id, machine_id, session_id, manager, created_at }: Interaction, hasText: boolean) {
  const [found, setFound] = useState<{ createdAt: string | undefined; text: string }>();
  useEffect(() => {
    if (!hasText || !machine_id || !session_id) return;
    const request = new AbortController();
    void loadPreviousPlan({ id, machine_id, session_id, manager, created_at }, request.signal).then((text) => {
      if (text && !request.signal.aborted) setFound({ createdAt: created_at, text });
    }, () => {}); // Older or unavailable history leaves the current plan reviewable.
    return () => request.abort();
  }, [id, machine_id, session_id, manager, created_at, hasText]);
  return found && found.createdAt === created_at ? found.text : undefined;
}

function PlanCard({ ix, canReview }: { ix: Interaction; canReview: boolean }) {
  const ime = useComposition();
  const text = ix.plan ?? "";
  const version = editorVersion(ix) ?? "";
  const { value: draft, change } = useDecisionEditor(version);
  const { text: feedback, open: rejecting } = draft;
  const notes = draft.planNotes ?? NO_PLAN_NOTES;
  const hasNotes = notes.length > 0;
  const setFeedback = (text: string) => change({ ...draft, text });
  const setRejecting = (open: boolean) => change({ ...draft, open });
  const saveNote = (note: PlanNote) => {
    const next = notes.filter(({ partStart, section }) => partStart !== note.partStart || section !== note.section);
    if (note.text) next.push(note);
    change({ ...draft, planNotes: next.sort((a, b) => a.partStart - b.partStart || a.section - b.section) });
  };
  const [comparison, setComparison] = useState<string>();
  const previousText = usePreviousPlan(ix, Boolean(text.trim()));
  const previous = previousText && planLinesText(previousText) !== planLinesText(text) ? previousText : undefined;
  const comparing = Boolean(previous) && comparison === version;
  const [busy, setBusy] = useState(false);
  const sending = useRef(false);
  const planThen = ix.plan_then && ix.plan_then !== "plan" && PERMISSION_MODE_IDS.includes(ix.plan_then) ? ix.plan_then : undefined;
  const go = async (body: Record<string, unknown>) => {
    if (!canReview || sending.current) return;
    sending.current = true;
    setBusy(true);
    try {
      if (await resolve(ix, body)) change(undefined, draft);
    } finally {
      sending.current = false;
      setBusy(false);
    }
  };
  const canSend = hasNotes || Boolean(feedback.trim());
  const revise = () => canSend && go({ approve: false, feedback: planFeedback(notes, feedback) });
  // Enter approves in the recorded following mode, else with edits (the Approve button); rejecting's Enter is its field's
  const keys = useCardKeys({
    enter: () => {
      if (busy || rejecting || hasNotes) return false;
      void go({ approve: true, mode: planThen ?? "acceptEdits" });
    },
  });
  const tapGuard = useChatCardTapGuard(ix);
  const modeSlot = useRef<HTMLDivElement>(null);
  const rowsFit = useFitsAboveRow(modeSlot);
  const modeRows = (
    <ul className="flex min-w-0 flex-col gap-1.5">
      {MODES.map((m, i) => (
        <li key={m.key} className="flex min-w-0">
          <button
            type="button"
            data-plan-mode={m.key}
            disabled={busy || !canReview}
            onClick={() => go({ approve: true, mode: m.key })}
            className={cx(
              "flex min-h-11 w-full min-w-0 items-center gap-2.5 rounded-control bg-field px-3 py-1.5 text-left transition-colors enabled:hover:bg-hover disabled:opacity-45",
              i === 0 && "ring-2 ring-inset ring-status-needs",
            )}
          >
            <span className="flex min-w-0 flex-1 flex-wrap items-baseline gap-x-2.5">
              <span className="shrink-0 text-meta font-semibold whitespace-nowrap">
                {m.label}
                {i === 0 && <RecommendedTag />}
              </span>
              <span className="min-w-0 grow text-label text-ink-2 [overflow-wrap:anywhere]">{m.means}</span>
            </span>
          </button>
        </li>
      ))}
    </ul>
  );
  return (
    <Card
      kicker={t("chat-interactions.plan_kicker")}
      title={t("chat-interactions.plan_title")}
      cardKeys={keys}
      tapGuard={tapGuard}
      onDismiss={!offersHandBack(ix) ? undefined : () => go({ dismiss: true })}
      busy={busy}
      footer={
        rejecting ? (
          <>
            <input
              autoFocus
              value={feedback}
              onChange={(e) => setFeedback(e.target.value)}
              disabled={busy}
              {...ime.handlers}
              onKeyDown={(e) => e.key === "Enter" && !ime.busy(e.nativeEvent) && revise()}
              aria-label={t(hasNotes ? "chat-interactions.plan_more_feedback" : "chat-interactions.feedback_placeholder")}
              placeholder={t(hasNotes ? "chat-interactions.plan_general_optional" : "chat-interactions.feedback_placeholder")}
              className="h-8 min-w-0 flex-1 rounded-control bg-surface px-2.5 text-[13px] text-ink shadow-btn outline-none placeholder:text-ink-3"
            />
            <Button tone="quiet" disabled={busy} onClick={() => setRejecting(false)}>
              {t("common.cancel")}
            </Button>
            <Button tone="primary" busy={busy} disabled={!canSend} onClick={revise}>
              {t("chat-interactions.reject")}
            </Button>
          </>
        ) : (
          <>
            <Button tone={hasNotes ? "primary" : "quiet"} disabled={busy} onClick={() => setRejecting(true)}>
              {t("chat-interactions.request_changes")}
            </Button>
            <span className="flex items-center">
              {/* the hub already recorded which mode follows: one approval, never a competing set (4.8) */}
              {planThen && !hasNotes && <span className="mr-2 text-meta font-medium whitespace-nowrap text-ink-2">{modeTitle(planThen)}</span>}
              {planThen && !hasNotes && (
                <Button tone="primary" busy={busy} onClick={() => go({ approve: true, mode: planThen })}>
                  {t("chat-interactions.approve")}
                  {keys.focused && <Kbd>Enter</Kbd>}
                </Button>
              )}
            </span>
          </>
        )
      }
    >
      {/* its first lines in the card, the whole plan in Details beside the chat, never a box scrolling inside (#24195) */}
      <CardText id={`${ix.id}:plan`} title={t("chat-interactions.plan_title")} text={text} look="markdown" lines={6}
        details={false} className="rounded-control bg-inset px-3 py-2.5 shadow-hairline" data-plan-text="" />
      {text.trim() && <CardDetails id={`${ix.id}:plan`} title={t("chat-interactions.plan_title")}
        trigger={({ open, toggle, controls }) => {
          const openView = (compare: boolean) => {
            setComparison(compare ? version : undefined);
            if (!open || compare === comparing) toggle();
          };
          return <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1">
            <DisclosureButton kind="details" open={open && !comparing} onToggle={() => openView(false)}
              controls={open && !comparing ? controls : undefined} testId="plan-details" />
            {previous && <Button tone="quiet" size="sm" icon="fileDiff" className="touch-hit motion-reduce:transition-none"
              expanded={open && comparing} aria-controls={open && comparing ? controls : undefined} onClick={() => openView(true)}>
              {t("chat-interactions.plan_compare")}
            </Button>}
          </div>;
        }}>
        <OverlayBoundary open onClose={() => {}} fallback={<WholeText text={text} look="markdown" />}>
          <Suspense fallback={<Loading />}>
            <PlanReview key={version} text={text} previous={previous} comparing={comparing} notes={notes}
              disabled={!canReview || busy} onNote={saveNote} onCompare={() => setComparison(comparing ? undefined : version)} />
          </Suspense>
        </OverlayBoundary>
      </CardDetails>}
      {hasNotes && <div data-plan-notes className="mt-2 min-w-0 rounded-control bg-inset px-3 py-2 text-label leading-snug text-ink-2">
        <div role="status" className="font-medium text-ink">{t("chat-interactions.plan_notes", { count: notes.length })}</div>
        <ul className="mt-1 flex min-w-0 flex-col gap-1">
          {(rejecting ? notes : notes.slice(0, 1)).map(({ partStart, section, anchor, text }) => (
            <li key={`${partStart}:${section}`} className={rejecting ? "line-clamp-2 [overflow-wrap:anywhere]" : "truncate"}>
              <span className="font-medium">{anchor}</span> · {text}
            </li>
          ))}
        </ul>
      </div>}
      {/* one row per approval mode, in the decision card's shape: pressing a row approves with that mode. Where the rows do
          not fit above the card's answer row (the dock's room), one action opens the whole plan and its rows in the panel
          or the sheet instead (#23693, the owner's option B, 2026-12-06): never rows cut off, never smaller than 44 px */}
      {!planThen && !rejecting && !hasNotes && (
        <div ref={modeSlot} className="mt-2 flex min-w-0 flex-col" data-plan-modes>
          {rowsFit ? modeRows : (
            <CardDetails
              id={`${ix.id}:modes`}
              title={t("chat-interactions.plan_title")}
              trigger={({ open, toggle, controls }) => (
                <Button tone="primary" className="min-h-11 w-full" expanded={open} aria-controls={controls} disabled={busy} onClick={toggle} testId="plan-choose-mode">
                  {t("chat-interactions.choose_mode")}
                </Button>
              )}
            >
              <WholeText text={ix.plan ?? ""} look="markdown" />
              {modeRows}
            </CardDetails>
          )}
        </div>
      )}
    </Card>
  );
}

// The complete tool-approval card loads with the first permission interaction, keeping its optional clarification UI
// and permission editor out of the first screen. Its slot stays identifiable while the chunk loads or cannot load.
const PermissionCard = lazyPage(() => import("./PermissionCard").then((m) => m.PermissionCard));
// A card the assistant answered for the user (its "Change answer"): drawn only after such an answer, so its chunk is off
// the first screen and loads with the first one (the idle tier has no room for it).
const DelegatedCard = lazyPage(() => import("./Delegated").then((m) => m.DelegatedCard));
// A secret run's and hand-off's cards, and an MCP server's form: drawn only for such an interaction, so they load with
// the first one, in PermissionCardFrame's slot (a Retry if the chunk will not load), off the first screen (#20767).
const SecretRunCard = lazyPage(() => import("./SecretCards").then((m) => m.SecretRunCard));
const SecretHandoffCard = lazyPage(() => import("./SecretCards").then((m) => m.SecretHandoffCard));
const ElicitationCard = lazyPage(() => import("./ElicitationCard").then((m) => m.ElicitationCard));
const MultiScreenCard = lazyPage(() => import("./MultiScreenCard").then((m) => m.MultiScreenCard));
const ArtifactDraftCard = lazyPage(() => import("../artifacts/ArtifactDraftCard").then((m) => m.ArtifactDraftCard));
/** Their chunks loaded, so a card draws at once (tests). */
export const preloadInteractionCards = () => Promise.all([SecretRunCard.preload(), SecretHandoffCard.preload(), ElicitationCard.preload(), MultiScreenCard.preload()]);

/** An MCP server's form or link while its card loads: its own kicker and title, as ElicitationCard draws them. */
function ElicitationLoading({ ix }: { ix: Interaction }) {
  const url = ix.elicitation?.mode === "url";
  return (
    <Card kicker={t(url ? "chat-interactions.url_kicker" : "chat-interactions.form_kicker")} title={t(url ? "chat-interactions.url_title" : "chat-interactions.form_title")} footer={null}>
      <Loading />
    </Card>
  );
}

export function PermissionCardLoading({ ix }: { ix: Interaction }) {
  return (
    <Card kicker={t("chat-interactions.permission_kicker")} title={t("chat-interactions.permission_title", { tool: cardToolName(ix) })} footer={null}>
      <Loading />
    </Card>
  );
}

/** One failed permission chunk must not blank its card or take down the chat. Retry first remounts lazyPage; browsers
 *  that cached the failed native import reload once on its repeated failure. Another card starts without this failure. */
export class PermissionCardFrame extends Component<{ ix: Interaction; children?: ReactNode; loading?: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  failures = 0;

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    const chunk = isChunkError(error);
    reportBoundary(error, "permission_card", chunk, info.componentStack);
    if (chunk && this.failures++) reloadCardChunk(`permission-chunk-reload:${this.props.ix.id}`);
  }

  render() {
    const { ix, children } = this.props;
    if (this.state.error) {
      return (
        <Card kicker={t("chat-interactions.permission_kicker")} title={t("chat-interactions.permission_title", { tool: cardToolName(ix) })}
          footer={<Button size="sm" onClick={() => this.setState({ error: null })}>{t("app.retry")}</Button>}>
          <ErrorNotice role="alert" className="border-0 bg-transparent p-0" message={t("chat-interactions.permission_load_failed")}
            description={t("chat-interactions.permission_load_hint")} />
        </Card>
      );
    }
    return <Suspense fallback={this.props.loading ?? <PermissionCardLoading ix={ix} />}>{children ?? (ix.tool_name === "Bash" ? <BashPermissionCard ix={ix} /> : <PermissionCard ix={ix} />)}</Suspense>;
  }
}

/** The same for a card the assistant answered for the user: its chunk loads with the first such answer, and a failed
 *  load keeps a Retry in its slot instead of taking the chat (and the cards beside it) down to the page boundary. */
export class DelegatedCardFrame extends Component<{ d: DelegatedAnswer; children?: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  failures = 0;

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  componentDidCatch(error: unknown, info: ErrorInfo) {
    const chunk = isChunkError(error);
    reportBoundary(error, "delegated_card", chunk, info.componentStack);
    if (chunk && this.failures++) reloadCardChunk(`delegated-chunk-reload:${this.props.d.ix.id}`);
  }

  render() {
    const { d, children } = this.props;
    if (this.state.error) {
      return (
        <ErrorNotice role="alert" message={t("chat-fulltext.failed")}
          actions={<Button size="sm" onClick={() => this.setState({ error: null })}>{t("app.retry")}</Button>} />
      );
    }
    return <Suspense fallback={null}>{children ?? <DelegatedCard d={d} />}</Suspense>;
  }
}

/** The secret-run card's "commands" label and a multi-select option's key (SecretCards.tsx, MultiScreenCard.tsx): sizes
 *  with no named twin, declared here where those cards were before they moved to their own chunks (#20767). */
export const SECRET_COMMANDS_LABEL = "mb-1 text-[11px] font-medium text-ink-3";
export const OPTION_KEY = "flex h-4.5 min-w-4.5 shrink-0 items-center justify-center rounded-[5px] px-1 font-mono text-[10.5px] shadow-hairline";
const FROM_MAX = 48;

/** "From subagent · <type>" for a subagent's card, its type on one line and cut to FROM_MAX; for a child session's card
 *  on its parent's page (#5120, `folded_under`), the child's title the same way, "From worker · <title>" for a lead's
 *  worker's (#5180, `folded_as`) and "From side session · <title>" for a side session's (#7944); empty otherwise. */
export function permissionFrom(ix: Pick<Interaction, "agent_id" | "agent_type" | "folded_under" | "folded_as" | "session_title"> & Partial<Pick<Interaction, "kind" | "tool_name" | "tool_use_id" | "folded_side" | "questions">>): string {
  if (ix.kind && isConversationReplyCard({
    kind: ix.kind,
    tool_name: ix.tool_name,
    tool_use_id: ix.tool_use_id,
    folded_as: ix.folded_as,
    folded_side: ix.folded_side,
    questions: ix.questions,
  })) {
    return "";
  }
  const oneLine = (s: string | undefined) => (s ?? "").replace(/\s+/g, " ").trim();
  const name = ix.folded_under ? oneLine(ix.session_title) || t("chat-subagentcard.untitled_task") : ix.agent_id?.trim() ? oneLine(ix.agent_type) : "";
  if (!name || (!ix.folded_under && name.toLowerCase() === "main")) return "";
  const agent = name.length > FROM_MAX ? `${name.slice(0, FROM_MAX - 1)}…` : name;
  if (ix.folded_under && isSide(ix)) return t("lib-elicitation.from_side", { agent });
  return ix.folded_under && ix.folded_as === "worker" ? t("lib-elicitation.from_worker", { agent }) : t("lib-elicitation.from_subagent", { agent });
}

/** Link the request to the chat that displays it, including a folded child's card on its parent's page. */
function BashPermissionCard({ ix: card }: { ix: Interaction }) {
  // A main-chat display copy belongs to this card for answering, but its source is the original request.
  const original = useStore((s) => card.mirror_of
    ? s.interactions.find((other) => other.id === card.mirror_of && (other.manager ?? "") === (card.manager ?? ""))
    : card);
  const ix = original ?? card;
  const host = useContext(ApprovalHostChat);
  const child = useChildRow(ix.machine_id, ix.session_id);
  const session = useStore((s) => {
    const matched = (s.sessions[ix.machine_id] ?? []).find((x) => x.session_id === ix.session_id && sameManager(x.manager, ix.manager))
      ?? (s.assistant && sameManager(s.assistant.manager, ix.manager)
        ? s.assistant.conversations.find((c) => c.machine_id === ix.machine_id && c.session_id === ix.session_id)
        : undefined)
      ?? s.sessionSummaries.find((x) => x.machine_id === ix.machine_id && x.session_id === ix.session_id && sameManager(x.manager, ix.manager));
    if (matched) return matched;
    const fallback = getSession(ix.machine_id, ix.session_id);
    return fallback && sameManager(fallback.manager, ix.manager) ? fallback : undefined;
  }) ?? (child && sameManager(child.manager, ix.manager) ? child : undefined);
  const machine = useStore((s) => s.machines.find((m) => m.id === ix.machine_id)?.name);
  const home = requestRoute(ix);
  const to = useStore((s) => {
    if (!original || !ix.machine_id || !ix.session_id || session?.deleted || home.name !== "session") return undefined;
    const row = home.mid === ix.machine_id && home.sid === ix.session_id ? session : getSession(home.mid, home.sid);
    if (row?.deleted) return undefined;
    const route = conversationRoute(home.mid, home.sid, s.sessions, s.assistant, row);
    if (route.name === "session") return { ...route, view: "chat" } as const;
    return route.name === "persona" && s.assistant?.machine_id !== home.mid ? { ...route, mid: home.mid } : route;
  });
  const directionName = useDirectionName(ix.session_id);
  const fallbackTitle = useStore((s) => resolveInteractionFallbackTitle(ix, {
    sessions: s.sessions, sessionSummaries: s.sessionSummaries, assistant: s.assistant, todos: s.todos, directionName, session,
  }));
  const reported = session && sessionAgent(session);
  const engine = ix.agent?.trim() || reported?.agent;
  const label = ix.agent_label?.trim() || reported?.label;
  const agent = session?.agent_name?.trim() || (engine ? agentName(engine, label) : label);
  const origin = [agent, machine].filter(Boolean).join(" · ") || ix.machine_id;
  const title = displayInteractionTitle(ix, fallbackTitle, t("lib-format.untitled_session"));
  const sameChat = host?.mid === ix.machine_id && host?.sid === ix.session_id;
  const childLabel = permissionFrom(ix);
  const sessionLabel = [title, childLabel].filter(Boolean).join(" · ");
  const sourceLabel = sameChat || ix.folded_under ? childLabel
    : origin ? t("chat-interactions.bash_source", { origin, session: sessionLabel }) : sessionLabel;
  const sourceHref = to && href(to);
  return <PermissionCard ix={card} sourceLabel={original ? sourceLabel : displayInteractionTitle(card, fallbackTitle)} sourceHref={sourceHref} onOpenSource={to && (() => {
    const samePage = sourceHref === location.pathname + location.search;
    navigate(to, samePage, { ...(samePage ? history.state : null), ...cardState(ix.id) });
  })} />;
}

/**
 * The assistant's password card (#1137, #1581): what runs where, every command verbatim and read-only, the password
 * field, Decline and Run. The password lives only in this card's state and its input: emptied as Run sends it, on
 * Decline, and when the card goes (a card with another id is a new SecretRunCard, see InteractionCard). No form and
 * nothing Enter submits: the commands run on a click on Run, never on a key pressed while typing. The card's own keys
 * are only Esc back to the composer — no digits (they are the password), no Enter (never a key runs these commands).
 */
const ownerCardsSeenSent = new Set<string>();

/** Report once when an unseen owner-only timed card is displayed in a visible tab so the server can start its post-view countdown. */
function useOwnerCardSeen(ix: Interaction, active: boolean) {
  const conn = useStore((s) => s.conn);
  useEffect(() => {
    if (!active || !ix.seen_ttl_seconds || ix.seen_at || conn === "offline" || ownerCardsSeenSent.has(ix.id)) return;
    const send = () => {
      if (ownerCardsSeenSent.has(ix.id)) return;
      ownerCardsSeenSent.add(ix.id);
      void api(`/interactions/${enc(ix.id)}/seen`, { method: "POST" }).catch((err) => {
        if (!(err instanceof ApiError) || err.status === 401 || err.status === 408 || err.status === 429 || err.status >= 500) {
          ownerCardsSeenSent.delete(ix.id);
        }
      });
    };
    if (typeof document === "undefined" || document.visibilityState !== "hidden") {
      send();
      return;
    }
    const onVisible = () => {
      if (document.visibilityState === "hidden") return;
      document.removeEventListener("visibilitychange", onVisible);
      send();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => document.removeEventListener("visibilitychange", onVisible);
  }, [active, ix.id, ix.seen_at, ix.seen_ttl_seconds, conn]);
}

export function CloseBlockedAgent({ ix, disabled }: { ix: Interaction; disabled: boolean }) {
  const session = useStore(() => getSession(ix.machine_id, ix.session_id));
  const [confirming, setConfirming] = useState(false);
  const [closing, setClosing] = useState(false);
  if (!session || session.assistant || session.status !== "blocked") return null;
  const close = async () => {
    if (closing) return;
    setClosing(true);
    await archiveAgent(session, true, { ...appArchiveDeps, archive: s => archiveSession(s, true, true) });
    setClosing(false);
    setConfirming(false);
  };
  if (!confirming) return <Button className="min-h-11" disabled={disabled} onClick={() => setConfirming(true)}>{t("chat-interactions.close_agent")}</Button>;
  return <div className="flex min-w-0 flex-col gap-2">
    <p className="text-ink-2">{t("chat-interactions.close_agent_hint")}</p>
    <div className="flex flex-wrap gap-2">
      <Button className="min-h-11" disabled={disabled || closing} onClick={() => setConfirming(false)}>{t("chat-interactions.close_agent_cancel")}</Button>
      <Button className="min-h-11" tone="danger" busy={closing} disabled={disabled || closing} onClick={() => void close()}>{t("chat-interactions.close_agent_confirm")}</Button>
    </div>
  </div>;
}

/** Claude Code asking to run a command (#5266), said in plain words: its own chunk, loaded only when a command card
 *  appears, since most chats never show one. Until it is in, the card is the terminal's question as before. */
const CommandScreenCard = lazyPage(() => import("./CommandScreenCard").then((m) => m.CommandScreenCard));

/** A card a task's supervisor holds (lib/supervisor-held.ts): what it asks, read-only, and that the supervisor decides
 *  it and passes it to the user when it needs them. No answer, no hand back: it is not the user's card yet. */
function SupervisorHeldCard({ ix }: { ix: Interaction }) {
  const about = useContext(CardAbout);
  const title = ix.kind === "screen" ? ix.dialog?.question || t("chat-interactions.screen_title")
    : ix.kind === "plan" ? t("chat-interactions.plan_title")
    : ix.kind === "permission" ? t("chat-interactions.permission_title", { tool: cardToolName(ix) || ix.tool_name || "" })
    : ix.kind === "elicitation" ? t("chat-interactions.form_title")
    : about || t("chat-interactions.screen_title");
  const detail = ix.kind === "screen" ? [ix.dialog?.detail, ix.dialog?.command].filter(Boolean).join(" · ") : about;
  return (
    <Card
      looking
      kicker={t("chat-delegate.supervisor_held")}
      title={title}
      footer={
        <p data-supervisor-held className="flex min-w-0 items-start gap-1.5 text-label leading-snug text-ink-2">
          <Icon name="eye" size={13} stroke={2.2} className="mt-px shrink-0 text-ink-3" />
          <span className="min-w-0">{t("chat-delegate.supervisor_held_hint")}</span>
        </p>
      }
    >
      {detail && detail !== title && <p className="text-meta leading-snug break-words whitespace-pre-wrap text-ink-2">{detail}</p>}
    </Card>
  );
}

/** A message Claude Code held (#25941), as its own card: its own chunk, loaded only when such a card appears. */
const HeldMessageCard = lazyPage(() => import("./HeldMessageCard").then((m) => m.HeldMessageCard));

function ScreenCard({ ix, closeBelow }: { ix: Interaction; closeBelow: boolean }) {
  // The hub sets `command` only on a shell command's permission prompt (one choice, no free-text field).
  const plain = <PlainScreenCard ix={ix} closeBelow={closeBelow} />;
  if (ix.dialog?.held) return <Suspense fallback={<fieldset disabled className="contents">{plain}</fieldset>}><HeldMessageCard ix={ix} /></Suspense>;
  return isCommandPrompt(ix.dialog) ? <Suspense fallback={<fieldset disabled className="contents">{plain}</fieldset>}><CommandScreenCard ix={ix} onCloseBlockedAgent={closeBelow ? null : undefined} /></Suspense> : plain;
}

function PlainScreenCard({ ix, closeBelow }: { ix: Interaction; closeBelow: boolean }) {
  const ime = useComposition();
  const input = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => {
    const el = input.current;
    return () => {
      if (el) el.value = "";
    };
  }, []);
  const d = ix.dialog;
  const [text, setText] = useState("");
  const [typing, setTyping] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const go = async (body: Record<string, unknown>, key: string) => {
    setBusy(key);
    await resolve(ix, body);
    setBusy(null);
  };
  // digits pick the options by place (their key badges say what the computer itself reads); with no options Enter sends
  // the text. A "type something" option's digit only opens its field, as a click does
  const keys = useCardKeys({
    digit: (n) => {
      const o = d?.options?.[n - 1];
      if (!o || busy !== null) return false;
      if (o.kind === "type_something") setTyping(o.key);
      else void go({ option: o.key }, o.key);
      return true;
    },
    enter: () => {
      if (busy !== null || (d?.options?.length ?? 0) > 0) return false;
      void go({ text, keys: ["enter"] }, "text");
    },
  });
  const tapGuard = useChatCardTapGuard(ix);
  if (d?.multi) return <PermissionCardFrame ix={ix} loading={<Card kicker={[d.header, t("chat-interactions.multi_select")].filter(Boolean).join(" · ")} title={d.question || t("chat-interactions.multi_title")} footer={null}><Loading /></Card>}><MultiScreenCard ix={ix} /></PermissionCardFrame>;
  return (
    <Card
      kicker={d?.header || t("chat-interactions.screen_kicker")}
      title={d?.question || t("chat-interactions.screen_title")}
      cardKeys={keys}
      tapGuard={tapGuard}
      onDismiss={!offersHandBack(ix) ? undefined : () => go({ dismiss: true }, "dismiss")}
      busy={busy !== null}
      footer={<div className="flex w-full min-w-0 flex-col gap-2">
        <div className="flex min-w-0 items-center gap-2">
        {d?.options?.length ? (
          <span className="text-[11.5px] text-ink-3">{t("chat-interactions.screen_hint")}</span>
        ) : (
          <>
            <input
              ref={ix.secret ? input : undefined}
              type={ix.secret ? "password" : "text"}
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder={ix.secret ? t("chat-interactions.password") : t("chat-interactions.type_and_enter")}
              autoComplete={ix.secret ? "one-time-code" : "off"}
              autoCapitalize={ix.secret ? "off" : undefined}
              autoCorrect={ix.secret ? "off" : undefined}
              {...(ix.secret ? SECRET_INPUT : {})}
              className="h-8 min-w-0 flex-1 rounded-control bg-surface px-2.5 text-[13px] text-ink shadow-btn outline-none placeholder:text-ink-3"
            />
            <Button tone="primary" busy={busy === "text"} disabled={busy !== null} onClick={() => go({ text, keys: ["enter"] }, "text")}>
              {t("chat-interactions.send")}
              {keys.focused && <Kbd>Enter</Kbd>}
            </Button>
          </>
        )}
        </div>
        {!closeBelow && <CloseBlockedAgent ix={ix} disabled={busy !== null} />}
      </div>}
    >
      {/* long words (a command the hub did not read as one, #6638) fold to their first lines, so the choices under them
          are in view; Details shows them whole beside the chat (#24195) */}
      {d?.detail && <CardText id={`${ix.id}:detail`} title={d?.question || t("chat-interactions.screen_title")} text={d.detail} look="mono" className="mb-2" data-screen-detail="" />}
      {d?.options?.length ? (
        <div className="flex flex-col gap-0.5">
          {d.options.map((o, i) =>
            o.kind === "type_something" && typing === o.key ? (
              <div key={o.key} className="flex items-center gap-1.5 py-1">
                <input
                  autoFocus
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                  {...ime.handlers}
                  onKeyDown={(e) => e.key === "Enter" && !ime.busy(e.nativeEvent) && text.trim() && go({ option: o.key, text }, o.key)}
                  placeholder={o.label}
                  className="h-8 min-w-0 flex-1 rounded-control bg-surface px-2.5 text-[13px] text-ink shadow-btn outline-none placeholder:text-ink-3"
                />
                <Button tone="primary" busy={busy === o.key} disabled={!text.trim() || busy !== null} onClick={() => go({ option: o.key, text }, o.key)}>
                  {t("chat-interactions.send")}
                </Button>
              </div>
            ) : (
              <button
                key={o.key}
                type="button"
                disabled={busy !== null}
                data-tap-answer
                onClick={() => (o.kind === "type_something" ? setTyping(o.key) : go({ option: o.key }, o.key))}
                className="touch-hit -mx-1.5 flex items-start gap-2 rounded-control px-1.5 py-1.5 text-left transition-colors hover:bg-hover disabled:opacity-60"
              >
                <span className="mt-[1px] flex h-4.5 min-w-4.5 shrink-0 items-center justify-center rounded-[5px] bg-field px-1 font-mono text-[10.5px] text-ink-2 shadow-hairline">{o.key}</span>
                {keys.focused && i < 9 && <DigitHint n={i + 1} />}
                <span className="min-w-0">
                  <OptionLabel label={o.label} />
                  {o.detail && <span className="block text-[12px] text-ink-3">{o.detail}</span>}
                </span>
                {busy === o.key && <span className={`ml-auto mt-1 size-3 shrink-0 rounded-full border-[1.5px] border-line-strong border-t-ink-2 ${BUSY_MOTION}`} style={spinStyle(700)} />}
              </button>
            ),
          )}
        </div>
      ) : (
        <CardText id={`${ix.id}:screen`} title={d?.question || t("chat-interactions.screen_title")} text={ix.screen ?? ""} look="terminal" lines={4} tail data-screen-raw="" />
      )}
    </Card>
  );
}

/** What an answered card was about, in one line of plain text: what it asked (interactionAskLine: a command allowed reads
 *  as the card showed it), a plan's first line; empty when it says nothing of its own (never its kind's title, "Plan
 *  awaits your approval", which would read as still waiting). */
export function receiptAbout(ix: Interaction): string {
  if (ix.kind !== "plan") return interactionAskLine(ix);
  const first = ((ix.plan ?? "").split("\n").find((l) => l.trim()) ?? "").replace(/^\s*#+\s*/, "") || ix.summary || "";
  return plainMarkdown(first).replace(/\s+/g, " ").trim();
}

/** A card this page answered: what was asked and the picks, read-only, for a moment (lib/store.ts endInteraction). */
export function AnsweredCard({ card }: { card: Answered }) {
  // handed back: its head says so, and the line under it is which request went back to the computer, not those words again
  const handedBack = card.resolution.dismiss === true;
  const lines = handedBack ? [] : answerLines(card.ix, card.resolution);
  // a card with one unlabeled answer ("Allow", "Approve", a terminal option) says what it was about (#4353): which command was
  // allowed, not only that something was
  const about = handedBack || (lines.length === 1 && !lines[0].label) ? receiptAbout(card.ix) : "";
  return (
    <div role="status" data-answered={card.ix.id} className="shrink-0 overflow-hidden rounded-card bg-surface px-3.5 py-2.5 shadow-card" style={{ animation: `fade-up 300ms ${EASE} both` }}>
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <div className="mb-1 flex items-center gap-1.5 text-[11px] font-medium text-green">
            <Icon name="check" size={11} stroke={3} />
            {handedBack ? t("chat-interactions.handed_back") : t("chat-interactions.answered")}
          </div>
          <div className="flex flex-col gap-1">
            {about && <span data-answered-about className="block truncate text-[12px] text-ink-3" title={about}>{about}</span>}
            {lines.map((l, i) => (
              <div key={i} className="min-w-0 text-[13px] leading-snug">
                {l.label && <span className="block truncate text-[12px] text-ink-3">{l.label}</span>}
                <span className="block whitespace-pre-wrap text-ink">{l.answer}</span>
              </div>
            ))}
          </div>
        </div>
        <button
          type="button"
          aria-label={t("chat-interactions.collapse")}
          title={t("chat-interactions.collapse")}
          onClick={() => dropAnswered(card.ix.id)}
          className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-[6px] text-ink-3 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="x" size={14} stroke={2.2} />
        </button>
      </div>
    </div>
  );
}

/** An answered card in one line: the answer, and what it answered (the question, the command allowed). */
function answeredLine(card: Answered): { answer: string; about: string } {
  if (card.resolution.dismiss === true) return { answer: t("chat-interactions.handed_back"), about: receiptAbout(card.ix) };
  const lines = answerLines(card.ix, card.resolution);
  const answer = lines.map((l) => l.answer.replace(/\s+/g, " ").trim()).join(" · ");
  const labels = lines.map((l) => l.label).filter(Boolean).join(" · ");
  return { answer, about: labels || receiptAbout(card.ix) };
}

/**
 * What this page just answered, as one line over the slot instead of a card each (card-stack.ts): "Answered" with the
 * answer and what it was about for one, "4 answered · All allowed" for several. It goes ANSWERED_SHOWN_MS after the
 * last answer, unless the pointer or the keyboard is on it; tapping it lists each answer (and holds it until closed).
 * Every answer keeps its own data-answered element, listed for screen readers while the line is closed.
 */
export function AnsweredSummary({ answered }: { answered: Answered[] }) {
  const [open, setOpen] = useState(false);
  const [hover, setHover] = useState(false);
  const [focus, setFocus] = useState(false);
  const [kept, setKept] = useState<Answered[]>([]);
  const [released, setReleased] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  const listId = useId();
  const held = open || hover || focus;
  const latest = latestAnswer(answered);
  const hideAt = answeredHideAt(latest, released);
  const visible = answeredShown({ now, latest, released, held });
  useEffect(() => {
    if (held || !visible) return;
    const id = setTimeout(() => setNow(Date.now()), Math.max(0, hideAt - Date.now()));
    return () => clearTimeout(id);
  }, [held, visible, hideAt]);
  const release = () => {
    const at = Date.now();
    setReleased(at);
    setNow(at);
  };
  const items = open ? keptAnswers(kept, answered) : answered;
  if (!visible || !items.length) return null;
  const tally = answeredTally(items);
  const one = items.length === 1 ? answeredLine(items[0]) : null;
  const label = one
    ? items[0].resolution.dismiss === true ? t("chat-interactions.handed_back") : t("chat-interactions.answered")
    : t("chat-interactions.answered_count", { count: items.length });
  const detail = one
    ? items[0].resolution.dismiss === true ? one.about : [one.answer, one.about].filter(Boolean).join(" · ")
    : tallyDetail(tally) || answeredLine(items[items.length - 1]).about;
  const toggle = () => {
    if (open) {
      setOpen(false);
      setKept([]);
      release();
    } else {
      setKept(answered);
      setOpen(true);
    }
  };
  return (
    <div
      data-answered-summary
      className="shrink-0 overflow-hidden rounded-card bg-surface shadow-card"
      style={{ animation: `fade-up 250ms ${EASE} both` }}
      onPointerEnter={(e) => e.pointerType === "mouse" && setHover(true)}
      onPointerLeave={(e) => {
        if (e.pointerType !== "mouse") return;
        setHover(false);
        release();
      }}
      // the keyboard on it holds it (someone reading it with a screen reader or Tab); a click's focus does not, or a line
      // opened and closed with the pointer would stay
      onFocus={(e) => e.target.matches(":focus-visible") && setFocus(true)}
      onBlur={(e) => {
        if (e.currentTarget.contains(e.relatedTarget)) return;
        setFocus(false);
        release();
      }}
    >
      <button
        type="button"
        aria-expanded={open}
        aria-controls={listId}
        onClick={toggle}
        className="flex h-11 w-full items-center gap-2 px-3.5 text-left transition-colors hover:bg-hover"
      >
        <Icon name="check" size={12} stroke={3} className="shrink-0 text-green" />
        <span aria-live="polite" className="shrink-0 text-meta font-medium whitespace-nowrap text-ink">{label}</span>
        <span className="min-w-0 flex-1 truncate text-meta text-ink-3" title={detail}>{detail}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200", open && "rotate-180")} />
      </button>
      <ul
        id={listId}
        className={open ? "flex max-h-(--answered-max) flex-col overflow-y-auto overscroll-contain border-t border-line px-3.5 py-1" : "sr-only"}
        style={{ "--answered-max": ANSWERED_LIST_MAX } as React.CSSProperties}
      >
        {items.map((card) => {
          const { answer, about } = answeredLine(card);
          return (
            <li key={card.ix.id} data-answered={card.ix.id} className="flex min-h-9 min-w-0 items-center gap-2 py-1 text-meta">
              <span className="max-w-[45%] shrink-0 truncate font-medium text-ink" title={answer}>{answer}</span>
              {about && <span data-answered-about className="min-w-0 flex-1 truncate text-label text-ink-3" title={about}>{about}</span>}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

/** Under a card this page can't answer (#7497): why, and Live link where there is one. Its own chunk, loaded with the
 *  first blocked card, since most cards are answerable; until it is in, the card stays as it is. */
const CardBlockedLine = lazyPage(() => import("./CardBlockedLine").then((m) => m.CardBlockedLine));

function QueuedAnswerAction({ ix }: { ix: Interaction }) {
  const [sending, setSending] = useState(false);
  return <Button disabled={sending} onClick={async () => {
    setSending(true);
    const result = await interruptCardAnswer(ix);
    if (!result.ok) { toast(result.error); setSending(false); }
  }}>{t("chat-interactions.interrupt_deliver")}</Button>;
}

export function InteractionCard({ ix }: { ix: Interaction }) {
  const { InteractionMarks } = useChatSlotSurface();
  // a child session's card on its parent's page (#5120): its row is the one the parent's chat holds (a paging hub's
  // summary, which the store's complete rows never have)
  const child = useChildRow(ix.machine_id, ix.session_id);
  const block = useStore(() => answerBlock(ix, child ?? getSession(ix.machine_id, ix.session_id)));
  const canClose = useStore(() => sessionCan(getSession(ix.machine_id, ix.session_id), "close"));
  const canApprove = block === null;
  const managerWork = ix.kind === "question" && (ix.tool_name === "persona_triage" || isSessionReview(ix));
  // an answer still on its way (the hub away, apiOp retrying) holds the card, also after leaving the chat and coming back
  const { pending, line } = usePendingLine(ix);
  // a card a task's supervisor holds is not the user's yet: what it asks, read-only, never its answers
  const held = supervisorHeld(ix);
  // Pending answers, manager work and supervisor-held cards have their own status and controls.
  const blockedReason = pending || managerWork || held ? null : block;
  useOwnerCardSeen(ix, !held);
  const renderer = useCardRenderer(ix.kind);
  const screenClose = !held && !renderer && !["question", "plan", "permission", "elicitation"].includes(ix.kind) && !ix.dialog?.held && !ix.dialog?.multi;
  const closeBelow = blockedReason !== null && screenClose;
  const decision = useContext(DecisionCardContext);
  const submittedQuestion = isNativeAsyncQuestion(ix, child ?? getSession(ix.machine_id, ix.session_id)) &&
    (ix.answer_delivery === "queued" || ix.answer_delivery === "unconfirmed");
  const card = submittedQuestion ? (
    <div className="rounded-control border border-line bg-surface px-3 py-2">
      {ix.questions?.map((q, index) => <p key={index} className="text-label text-ink-2">{q.question}</p>)}
      <p className="mt-1 text-sm font-medium text-ink">{t("chat-interactions.question_submitted")}</p>
      <p data-card-pending role="status" className="mt-0.5 text-label text-ink-2">
        {ix.answer_delivery === "unconfirmed" && ix.native_question_indices?.length ? t("chat-interactions.question_awaiting_receipt") : line}
      </p>
    </div>
  ) : held ? <SupervisorHeldCard key={ix.id} ix={ix} />
    : isSessionReview(ix) ? <SessionReviewCard key={ix.id} ix={ix} />
    : ix.kind === "question" && ix.tool_name === "persona_tool_loop" ? <ToolLoopCard key={ix.id} ix={ix} />
    : ix.kind === "question" && ix.tool_name === "web_publish" ? (
      <Suspense fallback={<QuestionCard key={decision ? JSON.stringify(ix.questions ?? []) : undefined} ix={ix} canApprove={canApprove} />}>
        <ArtifactDraftCard key={ix.id} ix={ix} fallback={<QuestionCard key={decision ? JSON.stringify(ix.questions ?? []) : undefined} ix={ix} canApprove={canApprove} />} />
      </Suspense>
    )
    : ix.kind === "question" ? <QuestionCard key={decision ? JSON.stringify(ix.questions ?? []) : undefined} ix={ix} canApprove={canApprove} />
    : ix.kind === "plan" ? <PlanCard key={decisionKey(ix)} ix={ix} canReview={canApprove && !pending} />
    : isSecretRun(ix) ? <PermissionCardFrame key={ix.id} ix={ix}><SecretRunCard ix={ix} /></PermissionCardFrame>
    : isSecretHandoff(ix) ? <PermissionCardFrame key={ix.id} ix={ix}><SecretHandoffCard ix={ix} /></PermissionCardFrame>
    : ix.kind === "permission" ? <PermissionCardFrame key={ix.id} ix={ix} />
    : ix.kind === "elicitation" ? <PermissionCardFrame ix={ix} loading={<ElicitationLoading ix={ix} />}><ElicitationCard ix={ix} /></PermissionCardFrame>
    // a kind the core has no card for, drawn by the module that names it (core/module-host.ts `cardRenderers`)
    : renderer ? <ModuleCard key={ix.id} module={renderer} interaction={ix} /> : <ScreenCard ix={ix} closeBelow={closeBelow} />;
  const marks = <InteractionMarks interaction={ix} />;
  // a permission card says it in its body (PermissionBody); a secret run's, hand-off's or command input's card has none,
  // so it says it here
  const from = ix.folded_under && (ix.kind !== "permission" || isSecretRun(ix) || isSecretHandoff(ix) || isCommandInput(ix)) ? permissionFrom(ix) : "";
  // what it asks in one line, as the folded cards' line says it (the command of a tool approval, a question)
  const about = cardLine(ix);
  const disabled = pending || (!canApprove && !managerWork);
  // drawn by a module (the last branch above): no Card, so no header or ⋯ to carry the pager's controls
  const moduleDrawn = Boolean(renderer) && !held && !isSessionReview(ix) && !["question", "plan", "permission", "elicitation"].includes(ix.kind) && !isSecretRun(ix) && !isSecretHandoff(ix);
  // To decide's controls go over the card when it has no header for them, or when it cannot be answered here (its
  // fieldset turns off everything in it, and paging away must still work)
  const separateNavigation = decision && (disabled || moduleDrawn);
  // data-card: which card this is, for the sync scenarios (spec/fixtures/sync); `contents` keeps the layout as it was.
  // The fieldset is always there (switching it in would remount the card): disabled, it stops every answer and the
  // card's keys (lib/card-keys.ts) while the session can't be approved here or an answer is on its way. A manager work
  // card stays mounted for its local defer/dismiss actions; QuestionCard disables every message-sending control instead.
  return (
    <div data-card={ix.id} className="contents">
      <CardMarks.Provider value={marks}>
        <SendingAnswer.Provider value={line}>
          <AskedFrom.Provider value={from}>
            <CardAbout.Provider value={about}>
            {/* a question a supervisor passed up may carry a suggested rule: its line goes under the card (#5802) */}
            {separateNavigation && (decision.navigation || decision.onCollapse || decision.position || (moduleDrawn && decision.source)) && (
              <div data-decision-over className="mb-1 flex items-center gap-3 px-1 text-label text-ink-2">
                {decision.navigation}
                <span className="min-w-0 flex-1 truncate text-ink-3">{moduleDrawn && decision.source}</span>
                {decision.position}
                {decision.onCollapse && (
                  <button type="button" onClick={decision.onCollapse} className="touch-hit hover:text-ink">
                    {t("chat-interactions.decision_collapse")}
                  </button>
                )}
              </div>
            )}
            <DecisionCardContext.Provider value={separateNavigation ? { ...decision, navigation: undefined, viewSource: undefined, position: undefined, onCollapse: undefined } : decision}>
              <fieldset disabled={disabled} className={canApprove ? "contents" : undefined}>{card}</fieldset>
            </DecisionCardContext.Provider>
            {!held && Boolean(ix.delegate?.links?.length) && <div data-delegate-links className="flex min-w-0 flex-col gap-1 px-1"><EvidenceLinks ask={{ links: ix.delegate?.links }} todoId="" /></div>}
            {!held && canApprove && ix.answer_delivery === "queued" && ix.can_interrupt_answer && <QueuedAnswerAction ix={ix} />}
            {blockedReason && <Suspense fallback={null}><CardBlockedLine ix={ix} block={blockedReason} /></Suspense>}
            {/* Closing the agent is separate from answering the card, so it stays outside the disabled fieldset. */}
            {closeBelow && <div className="flex min-w-0 flex-col items-start px-1 empty:hidden"><CloseBlockedAgent ix={ix} disabled={!canClose} /></div>}
            {!held && !submittedQuestion && underCard.line?.(canApprove ? ix : { ...ix, disabled: true })}
            </CardAbout.Provider>
          </AskedFrom.Provider>
        </SendingAnswer.Provider>
      </CardMarks.Provider>
    </div>
  );
}

/** The cards a Persona chat's own turn waits on (lib/turn-asks.ts): each open in full, in the order they came, above the
 *  dock's capsules. Never folded behind a position chip, a "N pending" line or the Needs you tray: the chat cannot go on
 *  until one is answered. Takes only `TurnAsk`s, so no other card can be drawn here. */
export function TurnCards({ asks }: { asks: readonly TurnAsk[] }) {
  // their own box, which gives up its height first and scrolls (as the stack's does): the capsules under them stay in view
  return asks.length > 0 && <div data-turn-asks data-scroll-box className="-m-1 flex min-h-0 shrink flex-col gap-2 overflow-y-auto overscroll-contain p-1 empty:hidden">{asks.map((ix) => <InteractionCard key={ix.id} ix={ix} />)}</div>;
}

/** Reveal a waiting card in the stack. A short viewport first needs the whole stack opened, then its position chip. */
export function revealPendingCard(bar: HTMLElement, id: string, keepBar: boolean) {
  if (!bar.isConnected) return;
  const dock = bar.closest("[data-chat-dock]");
  const scroll = () => {
    const card = [...(dock ?? document).querySelectorAll<HTMLElement>("[data-card]")].find((el) => el.dataset.card === id);
    if (!card) return false;
    card.firstElementChild?.scrollIntoView?.({ block: "nearest" });
    // Showing another card can scroll the capsule row out of the dock. Keep Next ready to cycle again (#10347).
    if (keepBar) bar.scrollIntoView?.({ block: "nearest" });
    return true;
  };
  const closedStack = "[data-chat-cards-position][aria-expanded='false']";
  requestAnimationFrame(() => {
    if (scroll()) return;
    dock?.querySelector<HTMLButtonElement>(closedStack + ", [data-chat-cards-fold]")?.click();
    requestAnimationFrame(() => {
      if (scroll()) return;
      const queue = dock?.querySelector<HTMLButtonElement>(closedStack);
      if (!queue) return;
      queue.click();
      requestAnimationFrame(scroll);
    });
  });
}

/**
 * The cards waiting on you, and the ones just answered, above the composer, as one slot: the first waiting card in full
 * with where it stands in the run ("2 / 6", which opens them all), the next taking its place once it is answered, so its
 * answers are where the last one's were; what was just answered is one line over it (AnsweredSummary). On a narrow
 * screen (#1996) they sit in a box that scrolls on its own; while the keyboard is up, one line for all of them (tapping
 * it puts the keyboard away), and on a phone on its side one line until tapped.
 */
export function PendingCards({ interactions, answered, delegated = [], offerNext, narrow, short = false, keyboard, onDismissKeyboard, reveal, onOpenChange }: {
  interactions: Interaction[];
  answered: Answered[];
  /** The questions the assistant answered for the user (#544): shown with the answered ones, until put away. */
  delegated?: DelegatedAnswer[];
  /** This chat: offer what other chats wait on you with (#4091), one line under "Answered" once it has no card left. */
  offerNext?: { mid: string; sid: string };
  narrow: boolean;
  /** A phone on its side: all of them in one line until tapped. */
  short?: boolean;
  keyboard: boolean;
  onDismissKeyboard: () => void;
  /** Open the short-screen fold when the composer points to an existing card. */
  reveal?: boolean;
  /** Reports whether at least one pending card is currently expanded on screen (not folded into a single summary line). */
  onOpenChange?: (open: boolean) => void;
}) {
  const [open, setOpen] = useState(false);
  const count = interactions.length;
  // stamp the chat the dock belongs to before any card paints, so a card that arrives after opening is judged against
  // the open-grace rather than mistaken for the opening itself
  useChatTapGuardView();
  useEffect(() => {
    if (!count) setOpen(false);
  }, [count]);
  useEffect(() => { if (short && reveal) setOpen(true); }, [short, reveal]);
  // the cards cut off below the box (each Card says): while any is, a stack of two or more says how many it holds
  const [cutCards, setCutCards] = useState<ReadonlySet<string>>(() => new Set());
  const report = useCallback((key: string, cut: boolean) => setCutCards((had) => {
    if (had.has(key) === cut) return had;
    const next = new Set(had);
    if (cut) next.add(key);
    else next.delete(key);
    return next;
  }), []);
  const ids = interactions.map((ix) => ix.id).join("\n");
  const run = useRun(ids);
  const slot = useSlotFocus(interactions[0]?.id);
  const { full, summary } = cardFold(count, { narrow, keyboard, open: open || (short && reveal === true), short });
  const cardShown = full > 0;
  useEffect(() => {
    onOpenChange?.(cardShown);
    return () => onOpenChange?.(false);
  }, [cardShown, onOpenChange]);
  if (!count && !answered.length && !delegated.length) return null;
  const shown = showsAnswered({ narrow, keyboard, open, short });
  const done = shown
    ? [...delegated.map((d) => <DelegatedCardFrame key={d.ix.id} d={d} />), ...(answered.length ? [<AnsweredSummary key="answered" answered={answered} />] : [])]
    : [];
  // the cut-off count only while all the cards are opened: a stack folded to its first says where it stands instead (the
  // position chip). Each card has its own keyed provider, so a card moving up to first as the one above it goes keeps
  // its node, its typed answer and its focus.
  const stack = count > 1 && cutCards.size > 0 && full > 1 ? count : 0;
  // opened, the same chip folds them back: no line of its own under the cards, which would take a line of the dock's room
  // (a tall card's title then went out of view above the box) and put the control away from where it was opened
  const queue = count > 1 && (full === 1 || (open && !short && full > 1))
    ? { ...runPosition(run, count), open: full > 1, onToggle: () => setOpen(full === 1) }
    : null;
  const cards = interactions.map((ix, i) => (
    <CutReport.Provider key={ix.id} value={report}>
      <StackCount.Provider value={i === 0 ? stack : 0}>
        <QueueSlot.Provider value={i === 0 ? queue : null}><InteractionCard ix={ix} /></QueueSlot.Provider>
      </StackCount.Provider>
    </CutReport.Provider>
  ));
  // only right after answering here (the "Answered" receipt shows), never while this chat still has a card: no jump, no nag
  const onward = !count && shown && answered.length > 0 && offerNext ? <NextWaitingRow {...offerNext} /> : null;
  // a phone on its side, opened from its one line: one quiet button puts them back into it
  const fold = open && short && !keyboard ? (
    <Button tone="quiet" onClick={() => setOpen(false)} className="touch-hit -mt-1 self-center">
      {t("chat-interactions.collapse")}
    </Button>
  ) : null;
  if (!narrow) {
    return (
      <>
        {done}
        <div {...slot} className="contents">{cards.slice(0, full)}</div>
        {fold}
        {onward}
      </>
    );
  }
  return (
    <div className="flex min-h-0 shrink flex-col gap-2">
      {/* the box clips what is in it: its children keep a little room for their shadows (p-1; -m-1 gives it back) */}
      <div data-chat-cards data-scroll-box className={cx("-m-1 flex min-h-0 shrink flex-col overflow-y-auto overscroll-contain p-1", !done.length && !full && "hidden")}>
        {done.length > 0 && <div className="flex flex-col gap-2">{done}</div>}
        {/* unclipped once open (#3112): a clipping fold is the box a card's sticky footer sticks in, so a card taller than
            data-chat-cards (a long command) left its buttons below the fold, out of sight, with no way to bring them up */}
        {count > 0 && (
          <Collapse open={full >= 1} unclipped>
            <div {...slot} className={cx(done.length > 0 && "pt-2")}>{cards[0]}</div>
          </Collapse>
        )}
        {count > 1 && (
          <Collapse open={full > 1} unclipped>
            <div className="flex flex-col gap-2 pt-2">{cards.slice(1)}</div>
          </Collapse>
        )}
      </div>
      {/* the line for what is folded stays in view under the box (in it, a tall first card would scroll it away) */}
      {summary && (
        <FoldRow
          label={t("chat-interactions.pending", { count: summary.count })}
          detail={interactions.map(cardLine).join(" · ")}
          onClick={summary.kind === "typing" ? onDismissKeyboard : () => setOpen(true)}
        />
      )}
      {onward}
      {fold}
    </div>
  );
}

/** The cards seen waiting since the stack was last empty (card-stack.ts nextRun), from the waiting ids joined by "\n". */
function useRun(ids: string) {
  const [seen, setSeen] = useState<readonly string[]>(() => (ids ? ids.split("\n") : []));
  const next = nextRun(seen, ids ? ids.split("\n") : []);
  // adjusted while rendering (React's "storing information from previous renders"): the count is right on the frame
  // the card comes or goes, with no second render after it
  if (next !== seen) setSeen(next);
  return next;
}

/**
 * Answering with the keyboard goes on with the keyboard: when the slot's card is answered while the keyboard was on it
 * (its Enter, a digit, a focused button's Enter), the next card in the slot gets the focus, so Enter answers it in turn.
 * A pointer answer leaves the focus where the browser puts it: a card that took it would show the keyboard's hints.
 */
function useSlotFocus(first: string | undefined) {
  const ref = useRef<HTMLDivElement>(null);
  const keyed = useRef(false);
  const prev = useRef(first);
  useLayoutEffect(() => {
    if (prev.current === first) return;
    prev.current = first;
    const el = ref.current;
    const active = document.activeElement;
    if (!first || !el || !keyed.current || (active && active !== document.body && !el.contains(active))) return;
    el.querySelector<HTMLElement>("[data-card-keys]")?.focus({ preventScroll: true });
  }, [first]);
  return {
    ref,
    onKeyDown: () => {
      keyed.current = true;
    },
    onPointerDown: () => {
      keyed.current = false;
    },
    onBlur: (e: React.FocusEvent<HTMLDivElement>) => {
      // focus that goes somewhere else ends it; focus lost with the answered card (to nothing) does not
      if (e.relatedTarget && !ref.current?.contains(e.relatedTarget)) keyed.current = false;
    },
  };
}

/** One line in place of folded cards: how many, what they are, ›. */

/** "N more need you · Next: <agent> · <what it asks> ›", opening that chat with that card first (lib/card-focus.ts).
 *  Mounted only right after an answer here: the cards of other chats coming and going redraw this, not the chat. */
function NextWaitingRow({ mid, sid }: { mid: string; sid: string }) {
  const next = useStore((s) => nextWaiting(s.interactions, mid, sid));
  const session = useStore((s) => (next ? (s.sessions[next.ix.machine_id] ?? []).find((x) => x.session_id === next.ix.session_id && sameManager(x.manager, next.ix.manager)) : undefined));
  const directionName = useDirectionName(next?.ix.session_id ?? "");
  const fallbackTitle = useStore((s) => (next ? resolveInteractionFallbackTitle(next.ix, {
    sessions: s.sessions, sessionSummaries: s.sessionSummaries, assistant: s.assistant, todos: s.todos, directionName, session,
  }) : ""));
  if (!next) return null;
  const { ix, count } = next;
  // named as "Overview"'s "Needs you" row names it, worded as the folded cards' line (cardLine)
  const title = displayInteractionTitle(ix, fallbackTitle, t("home.session"));
  const ask = cardLine(ix);
  const to: Route = { name: "session", mid: ix.machine_id, sid: ix.session_id };
  return (
    <a
      href={href(to)}
      data-chat-next-waiting
      onClick={(e) => onLinkClick(e, to, cardState(ix.id))}
      className="flex h-11 shrink-0 items-center gap-2 rounded-card bg-surface px-3.5 shadow-card transition-colors hover:bg-hover"
      style={{ animation: `fade-up 250ms ${EASE} both` }}
    >
      <span className="size-1.5 shrink-0 rounded-full bg-status-needs" />
      <span className="shrink-0 text-[13px] font-medium whitespace-nowrap text-ink">{t("chat-interactions.next_waiting", { count })}</span>
      <span className="min-w-0 flex-1 truncate text-[12.5px] text-ink-3">{t("chat-interactions.next_waiting_detail", { title, ask })}</span>
      <Icon name="chevronRight" size={14} stroke={2.2} className="shrink-0 text-ink-3" />
    </a>
  );
}
