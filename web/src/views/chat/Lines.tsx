import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
// Transcript notices, recaps and model errors. Background continuation belongs to the normal execution summary.
import { lazy, memo, Suspense, useId, useMemo, useState } from "react";
import { lineItemIds } from "../../lib/chat-search";
import { useChatContext } from "./chat-context";
import { useExpanded } from "./expanded";
import { useReveal } from "./search-reveal";
import { ago, clock } from "../../lib/format";
import { retryable, compactResendKind, CONTEXT_STALLED_CODE, CONTEXT_TOO_LONG_CODE, MEDIA_BUDGET_CODE, type APIErrorInfo } from "../../lib/api-errors";
import type { RefusedTurn } from "./RefusalNotice";
import type { RecoveryExhaustedView } from "../../lib/model-fallback";
import { runAction, TURN_FIX_CODES, turnErrorFix, type TurnFix } from "../../lib/readiness";
import { wakeSummary } from "../../lib/tasks";
import { isInterruptNotice, type ChatLine, type OpenRecap, type Segment, type UserMessage } from "../../lib/turns";
import { quotaLimitLabel } from "../../lib/usage-limit";
import { sourceLabel } from "../../lib/message-source";
import type { Item, Session } from "../../lib/types";
import type { LatestPlan } from "./latest-plan";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { Button, cx } from "../../ui/atoms";
import { ErrorDetailsText, ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { SegmentView, type RenderTraceInput } from "./SegmentView";
import { LatestReplyId } from "./latest-message-time";
import { CompactDivider } from "./CompactDivider";
import { t } from "../../i18n";
import { ScrollFold } from "./fold-scroll";
import { lazyPage } from "../../lib/lazy-page";

import { turnErrorHelp } from "../after-paint";
import { OverlayBoundary } from "../LazyOverlay";
import { CollaborationHeader, ROLE_ACTIVITY_SURFACE, roleActivityBinding } from "./CollaborationHeader";
import { summarizeBackgroundRound } from "./background-round-summary";
import { rowLoading } from "../../ui/row-loading";

export const APIErrorDetails = lazyPage(() => import("./APIErrorDetails").then((m) => m.APIErrorDetails));
export const RefusalNotice = lazyPage(() => import("./RefusalNotice").then((m) => m.RefusalNotice));
export const RefusalUpdatesPausedLine = lazyPage(() => import("./RefusalUpdatesPausedLine").then((m) => m.RefusalUpdatesPausedLine));
const RefusedTurnRecovery = lazy(() => import("./RefusalNotice").then((m) => ({ default: m.RefusedTurnRecovery })));
const EmptyResponse = lazy(() => import("./EmptyResponse"));
const RecapDrawer = lazy(() => import("./RecapDrawer"));
const SupervisionTrace = lazy(() => import("./SupervisionTrace"));

export interface LineProps {
  line: ChatLine;
  mid: string;
  sid: string;
  streaming?: string;
  streamingItemId?: string;
  expandFold: (f: Item) => Promise<boolean | void>;
  /** A Persona conversation: a model error's text may name a fix in Persona's settings. */
  assistant?: boolean;
  /** The session's launcher keeps a text-derived fallback fix scoped when the hub has no turn_error_code. */
  launcher?: string;
  /** The hub's word on what to fix for the turn's model error (the session's turn_error_code): the chat's last line only,
   *  so its record reads as its banner did. */
  fix?: TurnFix | null;
  /** The hub's session turn_error_code for the latest failed turn (e.g. images_too_large, context_too_long). */
  turnErrorCode?: string;
  /** The session is waiting out a subscription usage limit: the last error card says that, not that the turn was interrupted. */
  limit?: string;
  /** The node's recovery chain exhausted every model (#7824): the last error card names the cause and reset time and
   *  offers Retry even when the parsed error would otherwise read as non-transient. */
  exhausted?: RecoveryExhaustedView | null;
  /** Inside an opened supervision trace, show complete injected inputs. */
  trace?: boolean;
  renderTraceInput?: RenderTraceInput;
  /** Rendered inside the transcript's virtual row wrapper (which already carries data-line and the box): do not add
   *  the box-less `[data-line]` wrapper again. */
  bare?: boolean;
  /** The latest finished reply, when this line contains it. */
  latestReplyId?: string;
  /** The chat's last exchange while the chat is still at work (SegmentView `busy`). */
  busy?: boolean;
  retryEmpty?: (user: UserMessage, signal: AbortSignal) => Promise<boolean>;
  /** A restart notice below already explains the missing reply (EmptyResponse `explained`). */
  emptyExplained?: boolean;
  /** Only the live line: the dock owns its foreground elapsed clock (#12380). Kept out of ChatContext so a turn
   *  starting or ending does not invalidate finished exchanges (#12446). */
  dockTurnClock?: boolean;
  /** Semantic stage label for a live foreground turn summary. */
  liveLabel?: string;
  /** Only the chat's last exchange: the chat's newest plan, the pill's (SegmentView `plan`). */
  plan?: LatestPlan;
  /** Loaded segments forwarded only with `plan` so PlanReveal can resolve earlier-exchange step anchors. */
  planSegs?: readonly Segment[];
}

export const ChatLineView = memo(function ChatLineView(props: LineProps) {
  // a box-less wrapper: the line's own element stays the chat's flex item; search finds the line by it (ChatSearch)
  const body = (
    <LatestReplyId.Provider value={props.latestReplyId}>
      <LineBody {...props} />
    </LatestReplyId.Provider>
  );
  return props.bare ? body : <div className="contents" data-line={props.line.id}>{body}</div>;
});

function LineBody({ line, mid, sid, streaming, streamingItemId, expandFold, assistant, launcher, fix, turnErrorCode, limit, exhausted, trace, renderTraceInput, busy, retryEmpty, emptyExplained, dockTurnClock, liveLabel, plan, planSegs }: LineProps) {
  switch (line.kind) {
    case "supervision":
      return <SupervisionLine line={line} mid={mid} sid={sid} launcher={launcher} streaming={streaming} streamingItemId={streamingItemId} expandFold={expandFold} assistant={assistant} trace={trace} dockTurnClock={dockTurnClock} liveLabel={liveLabel} />;
    case "background_fold":
      return null;
    case "segment":
      return (
        <SegmentView
          seg={line.seg}
          launcher={launcher}
          lineId={line.id}
          trace={trace}
          renderTraceInput={renderTraceInput}
          live={line.live}
          mid={mid}
          sid={sid}
          streaming={streaming}
          streamingItemId={streamingItemId}
          batchedWords={!assistant}
          expandFold={expandFold}
          busy={busy}
          beforeWords={line.seg.emptyResponse && !busy && !streaming?.trim() && line.seg.user && (
            <Suspense fallback={null}><EmptyResponse user={line.seg.user} explained={emptyExplained} onRetry={retryEmpty} /></Suspense>
          )}
          dockTurnClock={dockTurnClock}
          liveLabel={line.live ? liveLabel : undefined}
          plan={plan}
          planSegs={planSegs}
        />
      );
    case "notice":
      return <LineNotice item={line.item} onDivider={line.onDivider} />;
    case "compact":
      return <CompactDivider item={line.item} />;
    case "recaps":
      return <RecapChip items={line.items} />;
    case "apiError": {
      // a record in the chat, as cindy's ErrorMessageCard: Retry and Edit last message belong to the banner over the
      // composer (ErrorBanner), while this error is the one the chat stopped on. An Antigravity quota refusal reads as
      // the limit wherever it is in the chat, not only on the latest turn (#26984).
      const limitText = limit || quotaLimitLabel(line.info.raw, line.item.ts);
      if (limitText) return <UsageLimitLine text={limitText} />;
      // the fix points at Persona's model settings: only for Persona's own conversations
      return (
        <APIErrorCard
          info={line.info}
          count={line.count}
          at={line.item.ts}
          fix={assistant ? fix : null}
          fixFor={assistant ? { launcher } : undefined}
          turnErrorCode={turnErrorCode}
          exhausted={exhausted}
          refused={{ itemId: line.item.id }}
        />
      );
    }
  }
}

/** What to fix for an error of a Persona conversation (`fixFor`): the session's own fix (`given`), else what the error's
 *  words say. `waiting`: there is a fix, and its words are not in yet (lib/turn-error-help.ts); the card then offers
 *  nothing else in its place. */
function useErrorFix(code: string | undefined, turnErrorCode: string | undefined, fixFor: { launcher?: string } | undefined, given?: TurnFix | null): { fix: TurnFix | null; waiting: boolean } {
  const wanted = Boolean(fixFor) && !given && (TURN_FIX_CODES.has(code ?? "") || TURN_FIX_CODES.has(turnErrorCode ?? ""));
  const help = turnErrorHelp.useModule(wanted);
  return { fix: fixFor ? given ?? turnErrorFix(code, fixFor.launcher, help) : null, waiting: wanted && !help };
}

/** One readable outcome for a background round. Opening it shows the full transcript. */
function SupervisionLine({ line, ...props }: LineProps & { line: Extract<ChatLine, { kind: "supervision" }> }) {
  const { scope, collaborationRoles, manager } = useChatContext();
  const detail = useId();
  const [open, setOpen] = useExpanded(`${scope}supervision:${line.id}`);
  const ids = useMemo(() => lineItemIds(line), [line]);
  const summary = useMemo(() => summarizeBackgroundRound(line), [line]);
  const source = line.source ?? { kind: line.foldCategory ?? "supervision" };
  const role = source.kind === "supervision";
  const rpgIcons = useRpgRoleIcons();
  const hasProgress = line.live && line.lines.some((child) => child.kind === "segment" && child.seg.answer?.text?.trim());
  const status = summary?.kind === "review" ? t(`chat-lines.bg_review_${summary.verdict}`, { title: summary.title })
    : summary?.text ?? (hasProgress ? t("chat-lines.background_progress")
      : role ? t(line.live ? "chat-lines.supervision_running" : "chat-lines.supervision_done") : undefined);
  const activity = role && collaborationRoles === true && !props.trace;
  const last = activity ? line.lines.findLast((child) => child.kind === "segment")?.seg : undefined;
  const failed = activity && !line.live && (last?.cut === true || line.lines.at(-1)?.kind === "apiError");
  const resolvedRole = useCollaborationRole(activity, {
    handle: "supervise", builtInName: t("chat-messages.source_supervision"), engine: last?.engineSwitch?.to ?? props.launcher,
  }, manager);
  const name = activity ? resolvedRole.name : sourceLabel(source);
  const binding = activity ? roleActivityBinding(resolvedRole.engine, last?.replyModel?.answered) : undefined;
  const title = activity ? (summary?.kind === "review" ? t("chat-supervision.activity_review", { title: summary.title }) : t("chat-supervision.activity_title")) : undefined;
  const meta = activity ? (summary || hasProgress ? status : clock(last?.answer?.ts ?? last?.user?.ts ?? line.start)) : undefined;
  useReveal(scope, ids, () => {
    if (open) return;
    setOpen(true);
    return () => setOpen(false);
  });
  return (
    <section className={cx("min-w-0", activity ? "overflow-hidden" : "flex flex-col gap-3", activity && ROLE_ACTIVITY_SURFACE)}
      data-supervision={line.live ? "running" : "done"} data-background-round={line.source?.kind} data-role-activity-card={activity || undefined}>
      <CollaborationHeader leading={rpgIcons && role && <rpgIcons.RpgRoleIcon role="watcher-eye" size={26} decorative />} name={!activity && name === status ? sourceLabel({ kind: source.kind }) : name} kind={role ? "role" : "source"} quiet running={line.live}
        status={activity ? undefined : status} roleActivity={activity} failed={failed} binding={binding} title={title} meta={meta}
        open={open} controls={open ? detail : undefined} onToggle={() => setOpen((o) => !o)} />
      {open && <div id={detail} className={activity ? "min-w-0 border-t border-line px-3.5 py-2.5" : undefined}>
        <Suspense fallback={null}><SupervisionTrace line={line} {...props} renderLine={LineBody} /></Suspense>
      </div>}
    </section>
  );
}

/** A notice on a line of its own: a wake opening new work (a hairline divider), "Interrupted", or a long local command's output. */
function LineNotice({ item, onDivider }: { item: Item; onDivider?: boolean }) {
  const [open, setOpen] = useState(false);
  // a switch of the model is said by the next reply's model label, never as a line of its own (#26534)
  if (onDivider && typeof item.model_switch === "string") return null;
  if (item.model_refusal) {
    // a refusal whose switch the exchange's model divider already says, with its reason (#23233, #24276)
    if (onDivider) return null;
    return <Suspense fallback={rowLoading}><RefusalNotice item={item} /></Suspense>;
  }
  if (item.wake) {
    const w = wakeSummary(item);
    return (
      <div
        role="separator"
        aria-label={w.text}
        title={clock(item.ts)}
        data-wake-divider
        data-wake-notice
        className={cx("flex min-w-0 items-center gap-2.5 py-0.5 text-[11.5px]", w.failed ? "text-red" : "text-ink-3")}
      >
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line" />
        <span className="min-w-0 truncate">{w.text}</span>
        <span aria-hidden className="h-px min-w-4 flex-1 bg-line" />
      </div>
    );
  }
  const text = isInterruptNotice(item) ? t("chat-chatview.interrupted") : item.text ?? "";
  if (!text.includes("\n") && text.length <= 60) {
    return (
      <div className="flex justify-center">
        <span className="rounded-full bg-inset px-3 py-1 text-[12px] text-ink-2 shadow-hairline" title={clock(item.ts)}>
          {text}
        </span>
      </div>
    );
  }
  return (
    <button type="button" onClick={() => setOpen((o) => !o)} aria-expanded={open} className="flex w-full items-start gap-2 rounded-card bg-inset px-3 py-2 text-left shadow-hairline">
      <Icon name="info" size={13} className="mt-[3px] shrink-0 text-ink-3" />
      <span className={cx("min-w-0 text-[12.5px] leading-relaxed whitespace-pre-wrap text-ink-2", !open && "line-clamp-4")}>{text}</span>
    </button>
  );
}

// ── recaps ──

/** Claude Code's "while you were away" recap: one short line; the recap itself opens in a drawer. Several in a row are
 *  one line, the newest first in the drawer. */
function RecapChip({ items }: { items: Item[] }) {
  const [open, setOpen] = useState(false);
  const newest = items[items.length - 1];
  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        aria-label={items.length > 1 ? t("chat-lines.recap_open_many", { count: items.length }) : t("chat-lines.recap_open")}
        className="flex w-fit max-w-full items-center gap-1.5 rounded-full bg-inset px-3 py-1 text-[12px] whitespace-nowrap text-ink-2 shadow-hairline transition-colors hover:bg-hover-2"
      >
        <Icon name="retry" size={12} className="shrink-0 text-accent" />
        {t("chat-lines.recap")}
        {items.length > 1 && <span>{t("chat-lines.recap_times", { count: items.length })}</span>}
        {newest.ts && <span>· {ago(newest.ts)}</span>}
        <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
      </button>
      {open && (
        <OverlayBoundary open onClose={() => setOpen(false)}>
          <Suspense fallback={null}>
            <RecapDrawer items={items} open onClose={() => setOpen(false)} />
          </Suspense>
        </OverlayBoundary>
      )}
    </>
  );
}

/** The open recap's line, the chat's last (#1360): the older recaps folded with it as their chip, then the newest in
 *  full. In the flow with the agent's words: it scrolls with them, and the chat's end includes it. */
export function OpenRecapLine({ open, onClose }: { open: OpenRecap; onClose: () => void }) {
  return (
    <div className="flex flex-col gap-2" data-open-recap>
      {open.earlier.length > 0 && <RecapChip items={open.earlier} />}
      <RecapStrip item={open.newest} onClose={onClose} />
    </div>
  );
}

/** The newest recap in full when you come back to a chat; a click (or typing) closes it back to its chip. */
function RecapStrip({ item, onClose }: { item: Item; onClose: () => void }) {
  return (
    <div className="group/recap relative flex gap-2.5 rounded-card bg-accent-tint px-3 py-2.5" style={{ animation: "fade-up 250ms ease-out both" }}>
      <span aria-hidden className="w-[3px] shrink-0 rounded-full bg-accent" />
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <span className="flex items-center gap-1.5 text-[12px] font-semibold whitespace-nowrap text-ink">
          <Icon name="retry" size={12} className="text-accent" />
          {t("chat-lines.recap")}
          {item.ts && <span className="font-normal text-ink-3">· {ago(item.ts)}</span>}
        </span>
        <ScrollFold className="max-h-[6lh] text-[13px] leading-relaxed text-ink-2">
          <MarkdownOnDemand text={item.text ?? ""} small lineBreaks />
        </ScrollFold>
      </div>
      <button type="button" onClick={onClose} aria-label={t("chat-lines.recap_close")} title={t("chat-lines.close")} className="flex size-6 shrink-0 items-center justify-center rounded-[6px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink">
        <Icon name="x" size={13} />
      </button>
    </div>
  );
}

const CLOSED_RECAPS = "persona.closedRecaps";
const DISMISSED_ERRORS = "persona.dismissedErrors";

/** What was closed in one conversation (`key`), by id, kept in this browser: the newest 200 or so conversations. */
export function closedIn(store: string, key: string): string | undefined {
  try {
    return (JSON.parse(localStorage.getItem(store) ?? "{}") as Record<string, string>)[key];
  } catch {
    return undefined;
  }
}

export function closeIn(store: string, key: string, id: string) {
  let all: Record<string, string> = {};
  try {
    all = JSON.parse(localStorage.getItem(store) ?? "{}");
  } catch {
    /* start over */
  }
  delete all[key];
  all[key] = id;
  const keys = Object.keys(all);
  if (keys.length > 300) for (const k of keys.slice(0, keys.length - 200)) delete all[k];
  localStorage.setItem(store, JSON.stringify(all));
}

/** The recap closed per conversation (its id), kept in this browser. */
export const closedRecap = (key: string) => closedIn(CLOSED_RECAPS, key);
export const closeRecap = (key: string, id: string) => closeIn(CLOSED_RECAPS, key, id);

/** The error banner dismissed per conversation (its `errorKey`), kept in this browser: only the newest error can be
 *  dismissed, so one per conversation is all there is to keep. */
export const dismissedError = (key: string) => closedIn(DISMISSED_ERRORS, key);
export const dismissError = (key: string, error: string) => closeIn(DISMISSED_ERRORS, key, error);

// ── model API errors ──

type APIErrorLine = Extract<ChatLine, { kind: "apiError" }>;

/** Which error a banner is about: the same error again after a retry folds into its line (foldAPIErrors) with a higher
 *  count, and that is a new failure to say, so the count is part of it. */
export const errorKey = (line: APIErrorLine) => `${line.id}#${line.count}`;

/** The error the chat stopped on, over the composer (cindy's ErrorBanner, #5313): the card the chat would draw, with what
 *  can be done about it now (Fix it, Retry, Edit last message) and ✕. While it is here the chat leaves the line out. */
export function ErrorBanner({ line, assistant, launcher, limit, fix, turnErrorCode, exhausted, onRetry, onEditLastMessage, onCompactAndResend, compactingToResend, refused, onDismiss, pausedUpdates }: {
  line: APIErrorLine;
  assistant?: boolean;
  /** The session's launcher keeps a text-derived fallback fix scoped when the hub has no turn_error_code. */
  launcher?: string;
  /** Waiting out a subscription usage limit: the banner says when it resets, as the line would. */
  limit?: string;
  /** The hub's word on what to fix for the turn's model error (the session's turn_error_code). */
  fix?: TurnFix | null;
  /** The hub's session turn_error_code for this failed turn. */
  turnErrorCode?: string;
  /** An exhausted recovery chain (#7824): Retry stays offered even for a parsed non-transient error such as a
   *  safeguards refusal, as long as the caller says the session is idle and can send. */
  exhausted?: RecoveryExhaustedView | null;
  /** Sends "continue", or the failed message again for a fix that says so (TurnFix.resend); offered only for an error
   *  that may pass by itself and needs no fix. */
  onRetry?: () => void;
  onEditLastMessage?: () => void;
  /** Compacts the conversation and resends the failed turn (#13045); offered only when the session supports compaction. */
  onCompactAndResend?: () => void;
  /** Compaction-before-resend is currently running. */
  compactingToResend?: boolean;
  /** Where "Rewind to before this turn" goes when the error is a refusal. */
  refused?: RefusedTurn;
  onDismiss: () => void;
  /** When automatic deliveries to this conversation are paused after a safety refusal, renders one compact status line. */
  pausedUpdates?: { session: Session; canEdit: boolean; offline: boolean } | null;
}) {
  const pausedLine = pausedUpdates ? (
    <Suspense fallback={null}>
      <RefusalUpdatesPausedLine session={pausedUpdates.session} canEdit={pausedUpdates.canEdit} offline={pausedUpdates.offline} />
    </Suspense>
  ) : null;
  // the text-derived fix points at Persona's model settings: only for Persona's own conversations
  const own = useErrorFix(line.info.code, turnErrorCode, assistant ? { launcher } : undefined, fix);
  const limitText = limit || quotaLimitLabel(line.info.raw, line.item.ts);
  if (limitText) return <>{<UsageLimitLine text={limitText} onDismiss={onDismiss} />}{pausedLine}</>;
  // Image-limit (#13045) and context-too-long (#24951) failures share the Compact-and-send-again recovery: no Fix-it
  // or ordinary Retry, and the card's own localized title/body keyed by the kind.
  const compactKind = compactResendKind(line.info.code, turnErrorCode);
  const f = compactKind ? null : own.fix;
  // A fix-type error (sign-in, model route) keeps its own fix card: an exhausted marker never overrides it (#7824).
  // A safeguards refusal is no such error: why the other models failed too stays on its card.
  const shownExhausted = f && !f.resend || compactKind || own.waiting ? null : exhausted;
  return (
    <>
      <APIErrorCard
        info={line.info}
        count={line.count}
        at={line.item.ts}
        fix={f}
        turnErrorCode={turnErrorCode}
        exhausted={shownExhausted}
        onRetry={!compactKind && !own.waiting && onRetry && (f ? f.action === "retry" || f.retry : shownExhausted || retryable(line.info)) ? onRetry : undefined}
        onEditLastMessage={!assistant && line.info.code === "safeguards" ? onEditLastMessage : undefined}
        onCompactAndResend={compactKind ? onCompactAndResend : undefined}
        compactingToResend={compactingToResend}
        refused={refused}
        onDismiss={onDismiss}
      />
      {pausedLine}
    </>
  );
}

/** A subscription usage limit, where an error card would have said the turn was interrupted: the same notice, with
 *  when it resets or goes on (cindy draws the limit as its error notice too). */
function UsageLimitLine({ text, onDismiss }: { text: string; onDismiss?: () => void }) {
  return <ErrorNotice role="status" message={text} onDismiss={onDismiss} data-error-banner={onDismiss ? "" : undefined} />;
}

/** A model API error (cindy's error notice): why, in words, whether it passes by itself under it, then its actions; the
 *  ids, the status code, how many times in a row and the original are under "Error details". One the user must fix (not
 *  signed in, a wrong key, a model that is not there) says so instead, with "Fix it" (docs/assistant/onboarding.md 4.4). */
function APIErrorCard({ info, count, at, onRetry, onEditLastMessage, onCompactAndResend, compactingToResend, fix: given, fixFor, turnErrorCode, onDismiss, exhausted: gaveUp, refused }: { refused?: RefusedTurn; info: APIErrorInfo; count: number; at?: string; onRetry?: () => void; onEditLastMessage?: () => void; onCompactAndResend?: () => void; compactingToResend?: boolean; fix?: TurnFix | null; fixFor?: { launcher?: string }; turnErrorCode?: string; onDismiss?: () => void; exhausted?: RecoveryExhaustedView | null }) {
  // a record in the chat finds its fix by itself (`fixFor`); the banner has it already
  const own = useErrorFix(info.code, turnErrorCode, fixFor, given);
  const fix = fixFor ? own.fix : given;
  const exhausted = fixFor && (fix || own.waiting) ? null : gaveUp;
  const compactKind = compactResendKind(info.code, turnErrorCode);
  const freshContext = compactKind === MEDIA_BUDGET_CODE || compactKind === CONTEXT_STALLED_CODE;
  let reason = fix ? fix.title : info.reason || t("chat-lines.reply_failed");
  let sub = fix ? fix.detail : info.transient === true ? t("chat-lines.api_transient") : info.transient === false ? t("chat-lines.api_permanent") : "";
  if (compactKind === CONTEXT_STALLED_CODE) {
    reason = t("lib-api-errors.context_stalled");
    sub = t(onCompactAndResend ? "lib-api-errors.context_stalled_hint" : "lib-api-errors.context_stalled_new_chat_hint");
  } else if (compactKind === MEDIA_BUDGET_CODE) {
    reason = t("lib-api-errors.media_budget_exceeded");
    sub = t(onCompactAndResend ? "lib-api-errors.media_budget_exceeded_hint" : "lib-api-errors.media_budget_exceeded_new_chat_hint");
  } else if (compactKind === CONTEXT_TOO_LONG_CODE) {
    reason = t("lib-api-errors.context_too_long");
    sub = t("lib-api-errors.context_too_long_hint");
  } else if (compactKind) {
    reason = t("lib-api-errors.images_too_large");
    sub = "";
  }
  // An exhausted recovery chain says why every model failed and when the configured one recovers (#7824). The cause
  // and the reset time stay on the card's face; the tried-model list goes under "Error details" only.
  const exhaustedLines = exhausted
    ? [exhausted.cause, exhausted.reset ? t("chat-modelfallback.exhausted_resets", { time: exhausted.reset }) : ""].filter(Boolean)
    : [];
  const description = exhausted
    ? exhaustedLines.length
      ? (
        <span className="flex flex-col gap-1" data-testid="recovery-exhausted">
          {exhaustedLines.map((line) => <span key={line}>{line}</span>)}
        </span>
      )
      : (sub || undefined)
    : (sub || undefined);
  return (
    <ErrorNotice
      // the banner over the composer is the one with ✕ (ErrorBanner); it says the error out of the transcript, so it is a
      // status of its own, as the usage limit and the failure note are
      data-error-banner={onDismiss ? "" : undefined}
      role={onDismiss ? "status" : undefined}
      message={reason}
      description={description}
      onDismiss={onDismiss}
      actions={
        <>
          {onCompactAndResend && (
            <Button tone="primary" icon="layers" size="sm" className="touch-hit" busy={compactingToResend} testId="compact-and-resend" onClick={onCompactAndResend}>
              {t(
                freshContext
                  ? (compactingToResend ? "chat-lines.continuing_clean_context" : "chat-lines.continue_clean_context")
                  : (compactingToResend ? "chat-lines.compacting_to_resend" : "chat-lines.compact_and_resend"),
              )}
            </Button>
          )}
          {fix && fix.action !== "retry" && (
            <Button tone="primary" size="sm" className="touch-hit" onClick={() => runAction(fix.action, { launcher: fix.launcher, onHelp: () => {}, onPickModel: fix.onPickModel })}>
              {fix.label || t("chat-lines.fix_it")}
            </Button>
          )}
          {fix?.back && (
            <Button size="sm" className="touch-hit" onClick={fix.back.run}>
              {fix.back.label}
            </Button>
          )}
          {fix?.restore && (
            <Button size="sm" icon="undo" className="touch-hit" testId="restore-last-good" onClick={fix.restore.run}>
              {fix.restore.label}
            </Button>
          )}
          {onRetry && (
            <Button icon="retry" size="sm" className="touch-hit" title={fix?.resend ? undefined : t("chat-lines.retry_title")} onClick={onRetry}>
              {t(fix?.resend ? "chat-lines.resend" : "chat-lines.retry")}
            </Button>
          )}
          {onEditLastMessage && (
            <Button icon="pencil" size="sm" className="touch-hit" onClick={onEditLastMessage}>
              {t("rewind.edit_last")}
            </Button>
          )}
          {info.code === "safeguards" && <Suspense fallback={null}><RefusedTurnRecovery {...refused} /></Suspense>}
        </>
      }
      details={
        <OverlayBoundary open onClose={() => {}} fallback={<ErrorDetailsText text={info.raw} />}>
          <Suspense fallback={<ErrorDetailsText text={info.raw} />}>
            <APIErrorDetails info={info} count={count} at={at} exhausted={exhausted} />
          </Suspense>
        </OverlayBoundary>
      }
    />
  );
}
