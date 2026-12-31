import { useRpgRoleIcons } from "../../../ui/RpgRoleIcon";
import { lazy, Suspense, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { rolePipelineInConversation, rolePipelineVisibleInDock } from "../../assistant/role-pipeline-open";
import { rolePipelineDockOwnsCount, rolePipelineHasLiveDirectAsk } from "../../assistant/role-pipeline-attention";
import type { AssistantView } from "../../../lib/extension-wire";
import { LiveCard } from "../../../ui/AssistantCard";
import { t } from "../../../i18n";
import { conversationHandedOutIds, directUserInteraction, type AssistantEntries, type NeedsYouItem, type RunningTask } from "../../../lib/assistant-entries";
import { needsYouBySupervisor } from "../../../lib/assistant-entries-tray";
import { buildRowSteps, partitionRunningDetails, sanitizeOneLine, type QueuedRunningTask } from "../../../lib/assistant-overview";
import { type BackgroundWork } from "../../../lib/background-work";
import { backgroundWorkLine } from "../../../lib/background-work-line";
import { draftSourceLabel, field, useFeed } from "../../../lib/feed";
import { clearFinishedBatch, unclearFinishedBatch } from "../../../lib/finished-cleared";
import { sessionTitle } from "../../../lib/format";
import { openAgent, openTask } from "../../../lib/handoff";
import { navigate } from "../../../lib/router";
import { interactionKicker } from "../../../lib/row-line";
import { overlayAbove } from "../../../lib/overlay-open";
import { moveDecisionFocus } from "../../assistant/decision-option-keys";
import { focusOpenedPermission } from "../../chat/permission-action-keys";
import { EDITABLE } from "../../../lib/shortcuts";
import { stateName } from "../../../lib/state-labels";
import { supervisorHeld } from "../../../lib/supervisor-held";
import { assistantSessionRows, useStore } from "../../../lib/store";
import { useStoreRows } from "../../../lib/store-rows";
import { openAsk } from "../../../lib/todos";
import { personalVerificationAsk } from "../../../lib/todos-ask";
import { rowDecisionAsk } from "../../../lib/decision-card";
import { ownerDeliveryApproval } from "../../../lib/todo-triage";
import { latestReview, reviewState } from "../../../lib/supervision";
import { acceptanceRecheckText } from "../../assistant/acceptance-recheck";
import { useCachedDirectionNames } from "../../../lib/direction-names";
import type { InboxItem } from "../../../lib/inbox";
import type { Interaction, Session } from "../../../lib/types";
import { Button, cx, IconButton, Loading, pillClass, toast, useNow } from "../../../ui/atoms";
import { CodingAgentAvatar } from "../../../ui/CodingAgentAvatar";
import { askConfirm } from "../../../ui/confirm";
import { ACCEPT_ALL_MIN, acceptAllItems, acceptVerifications } from "../../../lib/accept-verifications";
import { sameManager, useShownManager } from "../../../lib/manager-choice";
import { errorText } from "../../../lib/api";
import { Icon } from "../../../ui/icons";
import { StatusMark } from "../../../ui/StatusMark";
import { cardLine } from "../../chat/dock";
import { ProgressAgentMetaLine, useProgressAgentIdentity } from "../../assistant/ProgressAgentMeta";
import { TaskActivityDetail } from "../../assistant/TaskActivityDetail";
import { useTaskLookup, type AssistantTray } from "../../assistant/Tasks";
import { AssistantReviewRow, FinishedTasks, heldCards, isDecision, NeedsYouBody, openWaitingSession, ParkedTasks, ProgressTaskRow, waitingSessionTitle, waitsLabel, WrapUpTasks } from "../../assistant/TaskRows";
import { DisclosureChevron } from "../../../ui/Disclosure";
import { DisclosureBody, DisclosureHeader } from "../../../ui/DisclosureSection";
import { conversationTitle } from "../../assistant/conversations";
import { shortSourceName, SOURCE_INLINE, SOURCE_NARROW, taskSourceId } from "../../../lib/task-source";
import { TaskProvenance, TaskSourceLabel } from "../../assistant/TaskSourceLabel";
import { interactionTime, needsYouTime, needsYouTimeParts, type NeedsYouTime } from "../../../lib/needs-you-time";
import { subscribeVerifyDrawer, verifyDrawerEnabled } from "../../../lib/labs";
import { taskStory, taskStoryDecisionLine, taskStoryVerificationLine, type StoryConfidence } from "../../../lib/task-story";
import { openPanel } from "../../../lib/panel";

/** What the summary says under its title: the text of its leading section keyed `status` (its update time), "" without
 *  one. The hub's words. */
export function summaryStatus(card: AssistantView | undefined): string {
  const first = card?.view.sections?.[0];
  if (first?.key !== "status") return "";
  for (const it of first.items ?? []) if (it?.type === "text" && typeof it.text === "string" && it.text) return it.text;
  return "";
}

const VerifyDrawer = lazy(() => import("../../assistant/VerifyDrawer").then((module) => ({ default: module.VerifyDrawer })));
const RolePipelineMiniRail = lazy(() => import("../../assistant/RolePipelineMiniRail"));
const EMPTY_FEED: never[] = [];
const EMPTY_CARDS: never[] = [];

/** What a Needs you row says folded (#5569): its mark, the title and, under it, what it waits for, with the kind at the
 *  end. Every task folds (#24596): one that only waits or did not start too, its Continue, Retry and Remove in its
 *  opened row, and a failed start or a cut-off task keeps its danger wash folded (`danger`, #8237). None for the rows
 *  that are one line already (an Agent with no question, a verification whose Pass round has not arrived). */
function foldedRow(item: NeedsYouItem, calmVerify = false): { title: string; line?: string; kicker: string; danger?: boolean; confidence?: StoryConfidence } | undefined {
  // A standalone sessionless card renders its full approval/answer body directly; there is no task title to fold under.
  if (item.kind === "card") return undefined;
  if (item.kind === "plan") {
    const first = item.plan.tasks[0]?.title ?? t("assistant-tasks.plan_single");
    return { title: item.plan.tasks.length > 1 ? t("assistant-tasks.needs_more", { title: first, count: item.plan.tasks.length - 1 }) : first, kicker: t("assistant-tasks.plan_waiting") };
  }
  if (item.kind === "message") return { title: draftSourceLabel(field(item.item, "sender"), field(item.item, "chat")) || t("assistant-tasks.task_fallback"), line: field(item.item, "text"), kicker: stateName("needs_you") };
  if (item.kind === "agent") return item.asks.length ? { title: waitingSessionTitle(item.session, item.asks[0]), line: cardLine(item.asks[0]), kicker: interactionKicker(item.asks[0]) } : undefined;
  if (item.asks.length) return { title: item.todo.title, line: cardLine(item.asks[0]), kicker: interactionKicker(item.asks[0]) };
  if (!item.approvalElsewhere && ownerDeliveryApproval(item.todo)) {
    const decision = rowDecisionAsk(item.todo, item.decisionDeferred);
    return decision
      ? { title: item.todo.title, line: decision.verdict, kicker: stateName("needs_you") }
      : { title: item.todo.title, line: item.todo.delivery?.gate, kicker: t("assistant-tasks.delivery_ok") };
  }
  // In the urgent Needs-you tray a verification whose Pass round has not arrived is already one line (the body's
  // open-task button), so it has no folded form. The calm To verify tray keeps its folded note + one-click Pass.
  if (!calmVerify && reviewState(item.todo) === "user_check" && !personalVerificationAsk(item.todo)) return undefined;
  const ask = openAsk(item.todo);
  // a decision held for the briefing says so folded too (#5803): why it did not ring
  if (isDecision(item.todo)) {
    const review = latestReview(item.todo.supervision);
    return { title: item.todo.title, line: taskStoryDecisionLine(item.todo, Date.now()) || ask?.verdict || review?.reason || review?.note, kicker: ask?.for_briefing === true ? t("todos.ask_held") : stateName("needs_you") };
  }
  if (reviewState(item.todo) === "user_check") {
    const recheck = acceptanceRecheckText(item.todo.supervision);
    const confidence = recheck ? undefined : taskStory({ todo: item.todo, now: Date.now() }).claimedResult?.confidence;
    return { title: item.todo.title, line: recheck || taskStoryVerificationLine(item.todo, Date.now()) || ask?.verdict || item.todo.supervision?.reviews?.at(-1)?.note, kicker: t(item.todo.supervision?.acceptance_recheck ? "assistant-brief.recheck_waiting" : "assistant-tasks.review_user_check"), confidence };
  }
  if (ask) return { title: item.todo.title, line: ask.verdict, kicker: ask.for_briefing === true ? t("todos.ask_held") : stateName("needs_you") };
  // a question can be answered while the assistant looks at it, so it leads; the words are the opened card's own
  const cards = heldCards(item);
  const held = cards.find((ix) => !supervisorHeld(ix)) ?? cards[0];
  if (held) return { title: item.todo.title, line: cardLine(held), kicker: t(supervisorHeld(held) ? "chat-delegate.supervisor_held" : "chat-delegate.looking") };
  return { title: item.todo.title, kicker: waitsLabel(item.todo, item.status), danger: item.status === "failed" || item.status === "interrupted" };
}

/** The next of `deadline`'s turns after `now` (an hour before it, a minute before it, the deadline), where the time line
 *  reads differently; none (Infinity) past it or without one. */
function nextTurn(deadline: string | undefined, now: number): number {
  const at = deadline ? Date.parse(deadline) : NaN;
  return [at - 3600_000, at - 60_000, at].find((turn) => turn > now) ?? Infinity;
}

/** A folded Needs you row's time line (#18758): when it started waiting, then its deadline, amber under an hour before
 *  it and red past it; the exact time on hover. */
function NeedsYouTimeLine({ time }: { time: NeedsYouTime }) {
  // mounted while the row is folded and again for each new round or deadline (its key), so the clock is read at once
  // then; after that once a minute, and at each of the deadline's turns (an hour before, a minute before, the deadline),
  // so the line changes when they pass rather than up to a minute later
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const wait = Math.min(60_000, nextTurn(time.deadline, now) - now);
    const tick = window.setTimeout(() => setNow(Date.now()), Math.max(0, wait) + 50);
    return () => window.clearTimeout(tick);
  }, [time.deadline, now]);
  const parts = needsYouTimeParts(time, now);
  if (!parts.length) return null;
  return (
    <span data-needs-time className="block truncate text-xs text-ink-3">
      {parts.map((part, i) => (
        <span key={i}>
          {i > 0 && " · "}
          <span title={part.title} data-time-tone={part.tone} className={cx(part.tone === "soon" && "text-orange", part.tone === "overdue" && "text-red")}>{part.text}</span>
        </span>
      ))}
    </span>
  );
}

/** What a Needs you row's open state is kept under: its key and the round it asks, so the same task or Agent asking
 *  again comes back folded while a row that only blinks out (hidden for a moment, then restored) keeps its state. */
function openKey(item: NeedsYouItem): string {
  if (item.kind === "task") {
    const round = item.todo.supervision?.reviews?.at(-1)?.at || item.todo.decision_review?.review_at || openAsk(item.todo)?.asked_at || item.asks.map((ix) => ix.id).join(",");
    return `${item.key}@${round}${item.steps?.map(openKey).join(",") ?? ""}`;
  }
  if (item.kind === "agent") return `${item.key}@${item.asks.map((ix) => ix.id).join(",")}`;
  return item.key;
}

/** A Needs you row. Open the folded line to answer in place; its expanded title opens the asking session (or the task
 *  for a task-level decision), while the chevron folds it again. `verify` draws calm non-attention styling for
 *  completed tasks awaiting optional owner verification (`user_check`). */
function NeedsYouRow({ item, conversation, group, open, onToggle, onOpenChat, verify = false }: { item: NeedsYouItem; conversation: string; group?: string; open: boolean; onToggle: () => void; onOpenChat?: () => void; verify?: boolean }) {
  const ref = useRef<HTMLDivElement>(null);
  const foldedButton = useRef<HTMLButtonElement>(null);
  const returnOnFold = useRef(false);
  const opened = useRef(open);
  useEffect(() => {
    const row = ref.current;
    const first = open && !opened.current;
    opened.current = open;
    if (!open && returnOnFold.current) {
      returnOnFold.current = false;
      if (document.activeElement === document.body) foldedButton.current?.focus({ preventScroll: true });
    }
    if (!first || !row) return;
    // The opening button was replaced. Keep the next keystroke in this
    // question without selecting or sending an answer on expansion.
    if (row.hasAttribute("data-choice-start") && document.activeElement === document.body) {
      row.focus({ preventScroll: true });
    }
    // A card taller than the list shows its top: "nearest" would leave its question and buttons below the fold.
    const reveal = () => {
      const list = row.closest("[data-tray-list]");
      row.scrollIntoView?.({ block: list && row.offsetHeight > list.clientHeight ? "start" : "nearest" });
    };
    reveal();
    // The card's body loads after the row opens (a lazy chunk): align again as the row grows, for a moment, so the
    // finished card is what ends up in view and not the placeholder.
    if (typeof ResizeObserver === "undefined") return;
    const growing = new ResizeObserver(reveal);
    growing.observe(row);
    const stop = window.setTimeout(() => growing.disconnect(), 1000);
    return () => { window.clearTimeout(stop); growing.disconnect(); };
  }, [open]);
  const steps = item.kind === "task" ? item.steps : undefined;
  const firstStep = steps?.[0];
  const showStep = firstStep && item.kind === "task" && !item.asks.length && !openAsk(item.todo) && !isDecision(item.todo) &&
    (item.approvalElsewhere || !ownerDeliveryApproval(item.todo));
  const shown = showStep ? firstStep : item;
  // where the task the row shows came from (#18618), unless the Needs you group heading it sits under names that one
  const source = shown.kind === "task" ? taskSourceId(shown.todo, conversation) : undefined;
  const sourceTodo = shown.kind === "task" && source && source !== group ? shown.todo : undefined;
  const directionNames = useCachedDirectionNames();
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const directionId = shown.kind === "task"
    ? (shown.todo.effective_direction_id?.trim() || shown.todo.direction_id?.trim() || (shown.todo.supervision?.state === "needs_user" ? shown.todo.supervision.supervisor?.trim() : "") || "")
    : "";
  const directionLabel = shown.kind === "task" && !sourceTodo && directionId && directionId !== conversation && directionId !== group
    ? (shown.todo.effective_direction_name?.trim() || directionNames.get(directionId)?.trim() || undefined)
    : undefined;
  const folded = foldedRow(shown, verify) ?? (steps?.length && shown.kind === "task" ?
    { title: shown.todo.title, kicker: stateName("needs_you") } : undefined);
  // Whether the To-dos page counts this to-do as open (#3331): no attribute on rows that are no to-do. The chip badge
  // is summed from this same flag, so the trays and the header tell one number.
  const countsOpenAttr = item.kind === "task" ? { "data-counts-open": item.countsOpen ? "true" : "false" } : {};
  if (!folded) return <NeedsYouBody item={item} calmVerify={verify} onOpenChat={onOpenChat} tray />;
  const openTitle = item.kind === "agent" ? () => openWaitingSession(item.session)
    : shown.kind === "task" ? () => {
      const ask = shown.asks[0];
      if (ask && !showStep && reviewState(shown.todo) !== "user_check") openAgent(ask.machine_id, ask.session_id);
      else openTask(shown.todo.id);
    } : undefined;
  const line = !open && folded.line && folded.line !== folded.kicker ? folded.line : undefined;
  const lineTone = folded.confidence === "reported" ? "text-orange" : folded.confidence === "unknown" ? "text-ink-3" : "text-ink-2";
  const delivery = shown.kind === "task" && ownerDeliveryApproval(shown.todo);
  const deliveryDecision = delivery && !shown.approvalElsewhere && rowDecisionAsk(shown.todo, shown.decisionDeferred);
  const time = !open && (!delivery || deliveryDecision || shown.asks.length) ? needsYouTime(shown) : undefined;
  const decisionTitle = open && shown.kind === "task" && isDecision(shown.todo) && (!delivery || Boolean(deliveryDecision));
  const choiceStart = decisionTitle && shown.kind === "task" && shown.asks.length === 0 &&
    !verify && !window.personaDesktop && !steps?.some(step => step !== shown);
  const nameWrap = decisionTitle ? "[overflow-wrap:anywhere] sm:truncate" : "truncate";
  const directionPill = (cls: string) => directionLabel ? (
    <span data-needs-direction={directionId} title={directionLabel} className={cx(pillClass({ tone: "outline" }), "max-w-full text-ink-2", cls)}>
      {shortSourceName(directionLabel)}
    </span>
  ) : null;
  const label = <>
    {verify ? <span aria-hidden className="size-2 shrink-0 rounded-full bg-orange" /> : <StatusMark state={folded.danger ? "error" : "needs_you"} />}
    {sourceTodo || directionLabel ? (
      // from another conversation (#18618) or supervised by another direction: the label beside the title, or leading the line under it on a narrow row
      <span className="@container/task-row min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cx("min-w-0 font-semibold", nameWrap)}>{folded.title}</span>
          {sourceTodo ? <TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_INLINE} /> : directionPill(SOURCE_INLINE)}
        </span>
        <span className="flex min-w-0 items-start gap-1.5">
          {sourceTodo ? <TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_NARROW} /> : directionPill(SOURCE_NARROW)}
          {line && <span data-story-confidence={folded.confidence} className={cx("min-w-0 flex-1 truncate text-xs", lineTone)}>{line}</span>}
        </span>
        {time && <NeedsYouTimeLine key={`${time.since}|${time.deadline}`} time={time} />}
      </span>
    ) : (
      <span className="min-w-0 flex-1">
        <span className={cx("block font-semibold", nameWrap)}>{folded.title}</span>
        {line && <span data-story-confidence={folded.confidence} className={cx("block truncate text-xs", lineTone)}>{line}</span>}
        {time && <NeedsYouTimeLine key={`${time.since}|${time.deadline}`} time={time} />}
      </span>
    )}
  </>;
  // the shared fold's chevron, in the end column every tray's rows and its header's × share (#24596, S04)
  const chevron = <span className="flex w-4 shrink-0 justify-center"><DisclosureChevron open={open} size={15} className="text-ink-3" /></span>;
  const head = open && openTitle ? (
    <div className="flex min-w-0 items-center rounded-control py-2 pr-1 pl-3 text-sm">
      <button type="button" data-needs-title onClick={openTitle} className={cx("flex min-w-0 flex-1 items-center gap-2 text-left hover:underline", decisionTitle && "max-sm:min-h-11")}>
        {label}
      </button>
      <button type="button" data-needs-toggle aria-expanded={open} aria-label={t("assistant-tasks.summary_collapse")} onClick={(event) => {
        returnOnFold.current = choiceStart && document.activeElement === event.currentTarget;
        onToggle();
      }} className="touch-hit -mr-1 ml-2 flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover">
        {chevron}
      </button>
    </div>
  ) : (
    <button
      type="button"
      ref={foldedButton}
      data-needs-row={open ? undefined : item.key}
      data-needs-danger={folded.danger || undefined}
      {...countsOpenAttr}
      aria-expanded={open}
      onClick={onToggle}
      className={cx("flex w-full min-w-0 items-center gap-2 rounded-control py-2 pr-1 pl-3 text-left text-sm", open ? "hover:bg-hover" : folded.danger ? "bg-danger-wash" : "bg-field hover:bg-hover")}
    >
      {label}
      {!open && <span className={cx("max-w-[40%] shrink-0 truncate text-right text-xs", verify ? "text-ink-2" : folded.danger ? "text-ink" : "text-status-needs-ink")}>{folded.kicker}</span>}
      {chevron}
    </button>
  );
  if (!open) return head;
  return (
    <div ref={ref} data-needs-row={item.key} data-needs-open {...countsOpenAttr}
      data-choice-start={choiceStart || undefined} tabIndex={choiceStart ? -1 : undefined}
      onKeyDown={choiceStart ? moveDecisionFocus : undefined} className="group/question flex scroll-m-2 flex-col gap-1">
      {head}
      <NeedsYouBody item={shown} nested calmVerify={verify} onOpenChat={onOpenChat} tray />
      {rolesOn && shown.kind === "task" && shown.todo.role_pipeline && (
        <div className="px-3 pb-1"><Suspense fallback={null}><RolePipelineMiniRail todo={shown.todo} /></Suspense></div>
      )}
      {steps?.filter((step) => step !== shown).map((step) => (
        <div key={openKey(step)} className="flex min-w-0 flex-col gap-1">
          <NeedsYouBody item={step} nested step onOpenChat={onOpenChat} tray />
        </div>
      ))}
    </div>
  );
}

/** An Agent that belongs to no task, working: one row of In progress that opens its page. */
function RunningAgentRow({ session, activity }: { session: Session; activity?: BackgroundWork }) {
  const rpgIcons = useRpgRoleIcons();
  const machines = useStore((s) => s.machines);
  const shown = useShownManager();
  const manager = session.manager ?? shown;
  useNow(60_000, true);
  const identity = useProgressAgentIdentity({
    session,
    machineId: session.machine_id,
    rolesEnabled: false,
    manager,
    machines,
    hasAgent: true,
  });
  const title = sessionTitle(session);
  const detail = backgroundWorkLine(activity) ?? session.activity?.trim();
  return (
    <button type="button" data-running-agent={`${session.machine_id}/${session.session_id}`} onClick={() => openAgent(session.machine_id, session.session_id)} className="flex w-full min-w-0 items-center gap-3 rounded-control px-3 py-2.5 text-left hover:bg-hover">
      {rpgIcons ? (
        <span className="relative flex size-7 shrink-0 items-center justify-center" data-rpg-avatar-badge="">
          <rpgIcons.RpgRoleIcon role={rpgIcons.sessionRpgRole(session)} size={20} />
          <span className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-surface p-[1px] ring-1 ring-surface">
            <StatusMark state="working" size="sm" />
          </span>
        </span>
      ) : (
        <span className="relative flex size-7 shrink-0 items-center justify-center">
          <CodingAgentAvatar session={identity.avatarSession} size={28} ring="surface" status={{ state: "working" }} machine={identity.machine} decorative />
        </span>
      )}
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-semibold" title={title}>{title}</div>
        <ProgressAgentMetaLine
          binding={identity.binding}
          deviceName={identity.deviceName}
          deviceOffline={identity.deviceOffline}
          timeText={identity.timeText}
        />
        {detail && <TaskActivityDetail activity={activity} detail={detail} />}
      </div>
      <span className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">{stateName("working")}</span>
      <span className="flex w-4 shrink-0 justify-center"><Icon name="chevronRight" className="text-ink-3" /></span>
    </button>
  );
}

/** An open task with no active Agent waiting for a slot or unmet `after` prerequisites (Details Queued section). */
function QueuedTaskRow({ entry, rolesOn }: { entry: QueuedRunningTask; rolesOn: boolean }) {
  const { item, waitingAfter } = entry;
  const detail = waitingAfter ?? sanitizeOneLine(item.todo.notes_preview ?? item.todo.notes);
  const showPipeline = rolesOn && Boolean(item.todo.role_pipeline);
  if (!showPipeline) {
    return (
      <button
        type="button"
        data-task-slot={item.card.id}
        data-counts-open={item.countsOpen ? "true" : "false"}
        onClick={() => openTask(item.todo.id)}
        className="flex w-full min-w-0 items-center gap-3 rounded-control px-2.5 py-2.5 text-left hover:bg-hover"
      >
        <span data-task-mark="queued" className="flex w-4 shrink-0 justify-center">
          <StatusMark state="idle" size="sm" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-semibold" title={item.todo.title}>{item.todo.title}</div>
          {detail && <p data-task-queued-detail className="truncate text-xs text-ink-2" title={detail}>{detail}</p>}
        </div>
        <span data-task-status="queued" className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">
          {stateName("queued")}
        </span>
        <span className="flex w-4 shrink-0 justify-center">
          <Icon name="chevronRight" className="text-ink-3" />
        </span>
      </button>
    );
  }
  return (
    <div
      data-task-slot={item.card.id}
      data-counts-open={item.countsOpen ? "true" : "false"}
      className="flex w-full min-w-0 flex-col rounded-control px-2.5 py-2 hover:bg-hover"
    >
      <button
        type="button"
        onClick={() => openTask(item.todo.id)}
        className="flex w-full min-w-0 items-center gap-3 text-left"
      >
        <span data-task-mark="queued" className="flex w-4 shrink-0 justify-center">
          <StatusMark state="idle" size="sm" />
        </span>
        <div className="min-w-0 flex-1">
          <div className="truncate text-sm font-semibold" title={item.todo.title}>{item.todo.title}</div>
          {detail && <p data-task-queued-detail className="truncate text-xs text-ink-2" title={detail}>{detail}</p>}
        </div>
        <span data-task-status="queued" className="max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">
          {stateName("queued")}
        </span>
        <span className="flex w-4 shrink-0 justify-center">
          <Icon name="chevronRight" className="text-ink-3" />
        </span>
      </button>
      <div className="pl-7">
        <Suspense fallback={null}><RolePipelineMiniRail todo={item.todo} /></Suspense>
      </div>
    </div>
  );
}

/** A fold inside a tray (#24596, S06): the shared fold (DESIGN_SYSTEM.md 3.10.1, a header that names its section and
 *  how many it holds), a full-width row with a 44 px touch area; its rows mount when it opens. */
function TrayFold({ open, onToggle, label, headerAttrs, children }: { open: boolean; onToggle: () => void; label: string; headerAttrs?: Record<string, string | boolean | undefined>; children: React.ReactNode }) {
  return (
    <div className="flex flex-col">
      <DisclosureHeader open={open} onToggle={onToggle} {...headerAttrs} className="touch-hit flex w-full min-w-0 items-center gap-2 rounded-control px-2.5 py-2 text-left text-xs font-medium text-ink-2 hover:bg-hover hover:text-ink">
        <span className="min-w-0 truncate">{label}</span>
      </DisclosureHeader>
      <DisclosureBody open={open} lazy className="flex flex-col gap-0.5 pt-0.5">{children}</DisclosureBody>
    </div>
  );
}

/** Queued tasks in the In progress tray: collapsible like Not started, folded by default when active work is shown above. */
function RunningQueuedSection({ items, defaultOpen, renderRow }: { items: readonly QueuedRunningTask[]; defaultOpen: boolean; renderRow: (entry: QueuedRunningTask) => React.ReactNode }) {
  const [open, setOpen] = useState(defaultOpen);
  if (!items.length) return null;
  return (
    <div data-details-queued>
      <TrayFold
        open={open}
        onToggle={() => setOpen((value) => !value)}
        label={t("assistant-tasks.overview_queued_group", { count: items.length })}
        headerAttrs={{ "data-details-queued-header": "" }}
      >
        {items.map((entry) => renderRow(entry))}
      </TrayFold>
    </div>
  );
}

/** The In progress tray's to-dos nobody has started, folded under one line at the end of the list. */
function RunningNotStartedSection({ items, renderRow }: { items: readonly RunningTask[]; renderRow: (item: RunningTask) => React.ReactNode }) {
  const [open, setOpen] = useState(false);
  if (!items.length) return null;
  return (
    <div data-running-not-started>
      <TrayFold open={open} onToggle={() => setOpen((value) => !value)} label={t("assistant-tasks.tray_not_started", { count: items.length })}>
        {items.map((item) => renderRow(item))}
      </TrayFold>
    </div>
  );
}

/** One of the conversation's own cards in Needs you (#4883): the card itself is in the chat above the composer, as on
 *  iOS (ActionTrayContent's asks); its row says what it waits for and closes the tray onto it. */
function OwnAskRow({ ix, onOpen }: { ix: Interaction; onOpen: () => void }) {
  const time = interactionTime(ix);
  return (
    // the folded rows' shape (#24596, S07): mark, what it asks, the kind, and › for where it closes the tray onto
    <button type="button" data-own-ask={ix.id} onClick={onOpen} className="flex w-full min-w-0 items-center gap-2 rounded-control bg-field py-2 pr-1 pl-3 text-left text-sm hover:bg-hover">
      <StatusMark state="needs_you" />
      <span className="min-w-0 flex-1">
        <span className="block truncate font-semibold">{cardLine(ix)}</span>
        {time && <NeedsYouTimeLine key={`${time.since}|${time.deadline}`} time={time} />}
      </span>
      <span className="max-w-[40%] shrink-0 truncate text-right text-xs text-status-needs-ink">{interactionKicker(ix)}</span>
      <span className="flex w-4 shrink-0 justify-center"><Icon name="chevronRight" className="text-ink-3" /></span>
    </button>
  );
}

/** Accept all at the end of the main conversation's To verify list (#21863; a secondary button there since #24596, S08,
 *  so the verify drawer's Pass stays the one primary): shown only with ACCEPT_ALL_MIN or more
 *  plain verifications, it asks once naming the count, then the hub accepts each one it still finds a plain
 *  verification in the round shown. Decisions, questions and approvals are never among them; what the hub skips or
 *  cannot take stays in the tray for one-by-one handling. */
function AcceptAllButton({ conversation, rows }: { conversation: string; rows: readonly NeedsYouItem[] }) {
  const manager = useShownManager();
  const [busy, setBusy] = useState(false);
  const items = useMemo(() => acceptAllItems(rows.flatMap((item) => item.kind === "task" ? [item] : [])), [rows]);
  if (items.length < ACCEPT_ALL_MIN) return null;
  const run = async () => {
    if (busy) return;
    const ok = await askConfirm({
      title: t("assistant-tasks.accept_all_title", { count: items.length }),
      message: t("assistant-tasks.accept_all_message"),
      confirmLabel: t("assistant-tasks.accept_all_confirm"),
    });
    if (!ok) return;
    setBusy(true);
    try {
      const reply = await acceptVerifications(conversation, items, manager);
      const done = reply.accepted + reply.handled;
      const left = reply.skipped + reply.failed;
      // the tasks whose Agent still runs something are left for their own Pass, which says what runs (#25811)
      const running = reply.results.filter((r) => r.result === "skipped" && r.code === "active_work").length;
      if (!left) toast(t("assistant-tasks.accept_all_done", { count: done }), "ok");
      else if (running === left) toast(t("assistant-tasks.accept_all_active", { count: done, left }), "info");
      else toast(t("assistant-tasks.accept_all_partial", { count: done, left }), done ? "info" : "error");
    } catch (e) {
      toast(t("assistant-brief.accept_failed", { error: errorText(e) }), "error");
    } finally {
      setBusy(false);
    }
  };
  return (
    <Button testId="tray-accept-all" busy={busy} disabled={busy} onClick={() => void run()} className="shrink-0 whitespace-nowrap">
      {t("assistant-tasks.accept_all", { count: items.length })}
    </Button>
  );
}

/** The verify drawer's task picker (Labs; #24596, S08): a row for each task to verify instead of a native select, the
 *  chosen one drawn as the site's current row (`bg-hover`, `--ink`); arrow keys move the choice, as in a radio group.
 *  Each row keeps the list's provenance badge and pending-verification kicker (#32441). */
function VerifyPicker({ items, selected, onSelect, conversation }: { items: AssistantEntries["verify"]; selected?: string; onSelect: (key: string) => void; conversation: string }) {
  return (
    <div role="radiogroup" aria-label={t("assistant-tasks.verify_choose_task")} data-verify-picker className="flex max-h-40 flex-col gap-0.5 overflow-y-auto overscroll-contain p-1.5">
      {items.map((item, index) => {
        const chosen = item.key === selected;
        return (
          <button
            key={item.key}
            type="button"
            role="radio"
            aria-checked={chosen}
            tabIndex={chosen ? 0 : -1}
            data-verify-pick={item.key}
            onClick={() => onSelect(item.key)}
            onKeyDown={(e) => {
              const next = e.key === "ArrowDown" || e.key === "ArrowRight" ? (index + 1) % items.length
                : e.key === "ArrowUp" || e.key === "ArrowLeft" ? (index - 1 + items.length) % items.length
                : e.key === "Home" ? 0 : e.key === "End" ? items.length - 1 : -1;
              if (next < 0) return;
              e.preventDefault();
              onSelect(items[next].key);
              e.currentTarget.parentElement?.querySelectorAll<HTMLButtonElement>("[role=radio]")[next]?.focus();
            }}
            className={cx("touch-hit flex min-h-8 w-full min-w-0 items-center gap-2 rounded-control px-2.5 text-left text-sm", chosen ? "bg-hover font-medium text-ink" : "text-ink-2 hover:bg-hover hover:text-ink")}
          >
            <span aria-hidden className="size-2 shrink-0 rounded-full bg-orange" />
            <span className="min-w-0 truncate">{item.todo.title}</span>
            <TaskProvenance todo={item.todo} conversation={conversation} />
            <span className="ml-auto max-w-[40%] shrink-0 truncate text-right text-xs text-ink-2">
              {t(item.todo.supervision?.acceptance_recheck ? "assistant-brief.recheck_waiting" : "assistant-tasks.review_user_check")}
            </span>
          </button>
        );
      })}
    </div>
  );
}

function ClearSeenButton({ items, onClear }: { items: AssistantEntries["finished"]; onClear: () => void }) {
  const seen = items.filter((item) => !item.fresh);
  if (!seen.length) return null;
  return <Button onClick={() => {
    const entries = seen.map((item) => [item.todo.id, item.at] as const);
    clearFinishedBatch(entries);
    onClear();
    toast(t("assistant-finishedtaskrows.cleared_seen"), "info", {
      label: t("assistant-finishedtaskrows.undo"),
      run: () => unclearFinishedBatch(entries),
    });
  }}>{t("assistant-finishedtaskrows.clear_seen")}</Button>;
}

function useTrayDismiss(panel: React.RefObject<HTMLElement | null>, close: () => void) {
  useEffect(() => {
    const section = panel.current;
    const root = section?.closest("[data-assistant-actionbar]");
    if (!section || !root) return;
    const dock = root.closest("[data-chat-dock-above]");
    const pane = root.closest("[data-chat-pane]");
    // A dialog/menu above this tray blocks its dismissal; the narrow side panel hosting the tray does not.
    const overlaid = () => overlayAbove(section);
    const editing = () => section.querySelector(`[data-needs-open] :is(${EDITABLE}):focus-within, [data-needs-open] [data-pending-card] :is(:checked,[aria-pressed=true])`) ||
      Array.from(section.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("[data-needs-open] :is(textarea,input:not([type=radio],[type=checkbox],[type=button]),[contenteditable=true])"))
        .some((el) => el.value ?? el.textContent);
    const dismiss = () => { if (!overlaid() && !editing()) close(); };
    const outside = (e: PointerEvent) => { if (!e.button && e.target instanceof Node && !root.contains(e.target)) dismiss(); };
    // The focused field, card or overlay gets Escape first, before ChatView's window shortcut.
    const escape = (e: KeyboardEvent) => {
      const target = e.target;
      if (e.key !== "Escape" || e.defaultPrevented || e.isComposing || e.keyCode === 229 || !(target instanceof Element) ||
        (pane && !pane.contains(target) && target !== document.body) || overlaid()) return;
      e.stopPropagation();
      if (e.repeat || (!root.contains(target) && editing()) || target.closest("[data-card-keys]") || (!target.matches("[data-composer-input]") && target.closest(EDITABLE))) return;
      e.preventDefault();
      close();
      root.querySelector<HTMLButtonElement>("[data-tray-entry][aria-expanded=true]")?.focus({ preventScroll: true });
    };
    document.addEventListener("pointerdown", outside, true);
    document.addEventListener("keydown", escape);
    dock?.addEventListener("persona:composer-send", dismiss);
    return () => {
      document.removeEventListener("pointerdown", outside, true);
      document.removeEventListener("keydown", escape);
      dock?.removeEventListener("persona:composer-send", dismiss);
    };
  }, [panel, close]);
}

/** The tray loads when one of the assistant's capsules is opened. */
export function AssistantTrayContents({ tray, id, label, count, openTodos, close,
                                       conversation, entries, waiting, directWaiting, needsCount, ownAsks, openRows,
                                       toggleRow, openOwn, showShelved, toggleShelved, clearerReview, replying, wrapUp, summary }: {
  tray: AssistantTray;
  id: string;
  label: string;
  /** The tray's capsule count, said once more beside its title (#24551): one number wherever it is shown. */
  count: number;
  openTodos: () => void;
  close: () => void;
  conversation: string;
  entries: AssistantEntries;
  waiting: readonly NeedsYouItem[];
  directWaiting: boolean;
  needsCount: number;
  ownAsks: readonly Interaction[];
  openRows: ReadonlySet<string>;
  toggleRow: (key: string) => void;
  openOwn: (id: string) => void;
  showShelved: boolean;
  toggleShelved: () => void;
  clearerReview?: boolean;
  replying?: boolean;
  /** The Inbox items handed to this conversation that still want a write-back (#24989). */
  wrapUp?: readonly InboxItem[];
  /** The progress summary the Summary entry opens (#25535): the hub's card, drawn in its pinned look. */
  summary?: AssistantView;
}) {
  const panel = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  useTrayDismiss(panel, close);
  // A standalone permission is already expanded. Transfer focus only from
  // this tray's own opener and only for the single card present at open.
  const single = tray === "needs" && count === 1 && !ownAsks.length && waiting.length === 1 &&
    waiting[0].kind === "card" && waiting[0].asks[0]?.kind === "permission" ? waiting[0].key : undefined;
  const initiallyOpen = useRef(single);
  const previousTray = useRef(tray);
  useEffect(() => {
    if (tray !== previousTray.current) {
      previousTray.current = tray;
      initiallyOpen.current = single;
    }
    const section = panel.current;
    const opener = document.activeElement;
    if (!single || single !== initiallyOpen.current || window.personaDesktop || !section ||
      !opener?.matches('[data-tray-entry="needs"][aria-expanded=true]') || opener.getAttribute("aria-controls") !== id) return;
    return focusOpenedPermission(section, opener, card => card.closest<HTMLElement>("[data-needs-row]")?.dataset.needsRow === single);
  }, [single, id, tray]);
  const verifyPreview = useSyncExternalStore(subscribeVerifyDrawer, verifyDrawerEnabled, () => false) && directWaiting && tray === "verify";
  const [verifyKey, setVerifyKey] = useState<string>();
  const selectedVerify = verifyPreview ? entries.verify.find((item) => item.key === verifyKey) ?? entries.verify[0] : undefined;
  const expandVerify = () => {
    if (!selectedVerify) return;
    const { id: todo, manager } = selectedVerify.todo;
    panel.current?.closest("[data-assistant-actionbar]")?.querySelector<HTMLButtonElement>('[data-tray-entry="verify"]')?.focus({ preventScroll: true });
    openPanel({ kind: "task", todo, manager });
    close();
  };
  const isAsking = (item: NeedsYouItem) => (item.kind === "task" || item.kind === "agent") && item.asks.length > 0;
  // While background rounds fold, rows other conversations supervise are grouped under them (#4314); with the
  // switch off, or every row this conversation's, the tray is as it was.
  const foldBackground = useStore((s) => s.assistant?.main_background_folded) !== false;
  const conversations = useStore((s) => s.assistant?.conversations);
  const todos = useStore((s) => s.todos);
  const interactions = useStore((s) => s.interactions);
  const sessions = useStoreRows(assistantSessionRows);
  const taskLookup = useTaskLookup();
  const plans = useFeed((s) => s.plans);
  const cards = useFeed((s) => s.taskCards[conversation] ?? EMPTY_CARDS);
  const feedItems = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const handedOut = useMemo(() => conversationHandedOutIds(conversation, cards, feedItems, plans), [conversation, cards, feedItems, plans]);
  const manager = useShownManager();
  const running = tray === "running";
  const progress = useMemo(() => {
    if (!running) return undefined;
    const input = {
      running: entries.running, shelved: entries.shelved, roots: entries.runningRoots, plans, lookup: taskLookup,
      todos: manager ? todos.filter((todo) => sameManager(todo.manager, manager)) : todos,
      sessions: manager ? sessions.filter((session) => sameManager(session.manager, manager)) : sessions,
    };
    return { details: partitionRunningDetails(input), steps: buildRowSteps(input) };
  }, [running, entries.running, entries.shelved, entries.runningRoots, manager, todos, sessions, taskLookup, plans]);
  const runningDetails = progress?.details;
  const runningRow = (item: RunningTask, queued?: QueuedRunningTask) => (
    <ProgressTaskRow key={item.key} card={item.card} conversation={conversation} activity={item.activity}
      countsOpen={item.countsOpen} steps={progress?.steps.get(item.todo.id)} queued={queued} />
  );
  const groups = foldBackground ? needsYouBySupervisor(waiting, conversation, directWaiting) : [{ supervisor: conversation, items: waiting }];
  const own = groups[0].items;
  const asking = own.filter(isAsking);
  const rest = own.filter((item) => !asking.includes(item));
  const directionNames = useCachedDirectionNames();
  const supervisorTitle = (id: string, groupItems?: readonly NeedsYouItem[]) => {
    const cached = directionNames.get(id)?.trim();
    if (cached) return cached;
    const effective = groupItems?.find(
      (item) => item.kind === "task" &&
        (item.todo.effective_direction_id === id || item.todo.direction_id === id || item.todo.supervision?.supervisor === id) &&
        item.todo.effective_direction_name?.trim(),
    );
    if (effective?.kind === "task" && effective.todo.effective_direction_name?.trim()) {
      return effective.todo.effective_direction_name.trim();
    }
    const row = conversations?.find((c) => c.session_id === id);
    return row ? conversationTitle(row) : t("assistant-tasks.needs_group_another");
  };
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const pipelines = rolesOn ? todos.filter((todo) => {
    if (manager && !sameManager(todo.manager, manager)) return false;
    if (!rolePipelineVisibleInDock(todo)) return false;
    return rolePipelineInConversation(todo, conversation, directWaiting, handedOut);
  }) : [];
  // A scope-homed, live-asked or task-projected pipeline is counted on its owning tray/tree surface; the dock view
  // adds no second count. The tray may list the task in its rest/deciding rows without an interaction.
  const pipelineNeeds = pipelines.filter((todo) => rolePipelineDockOwnsCount(todo,
    rolePipelineHasLiveDirectAsk(todo, interactions, directUserInteraction) ||
    waiting.some((item) => item.kind === "task" && item.todo.id === todo.id))).length;
  const pipelineReworks = pipelines.filter((todo) => {
    const state = todo.role_pipeline?.effective_state ?? todo.role_pipeline?.state;
    return state === "rework";
  }).length;
  const needsRow = (item: NeedsYouItem, group?: string) => {
    const key = openKey(item);
    return <NeedsYouRow key={item.key} item={item} conversation={conversation} group={group} open={openRows.has(key)} onToggle={() => toggleRow(key)} onOpenChat={close} />;
  };
  return (
    // The header stays visible while the list and its sticky actions scroll below it.
    <section ref={panel} id={id} aria-label={label} data-assistant-tray={tray} data-verify-drawer-preview={verifyPreview || undefined} className={cx("assistant-action-tray flex min-h-0 flex-col overflow-hidden rounded-card bg-surface shadow-card", verifyPreview && "border border-line")}>
      {/* One header for every tray (#24551): the title and its count, at most this tray's own action, then All tasks ›
          and × in the rows' end columns: × centred on the rows' ›, All tasks › ending at their status column. */}
      <div data-tray-header className={cx("flex shrink-0 items-center gap-1 bg-surface py-1 pr-1.5 pl-3 text-sm", verifyPreview && "border-b border-line")}>
        <h2 ref={heading} tabIndex={-1} className="mr-1 min-w-0 flex-1 truncate font-semibold">
          {label}
          {count > 0 && <span data-tray-count className="font-normal tabular-nums text-ink-3">{" · "}{count}</span>}
        </h2>
        {tray === "running" && pipelines.length > 0 && (
          <span data-pipeline-pulse data-pipeline-needs={pipelineNeeds} className={cx("shrink-0 whitespace-nowrap rounded-full border px-2 py-0.5 text-submeta",
            pipelineNeeds > 0 ? "border-orange/35 bg-orange-tint text-orange" : "border-line bg-inset text-ink-2")}>
            {t("role-pipeline.pulse", { count: pipelines.length })}{pipelineNeeds > 0
              ? t("role-pipeline.pulse_needs", { needs: pipelineNeeds })
              : pipelineReworks ? t("role-pipeline.pulse_rework", { reworks: pipelineReworks }) : ""}
          </span>
        )}
        {selectedVerify && <Button tone="quiet" size="sm" icon="arrowUpRight" className="touch-hit" onClick={expandVerify}>{t("assistant-tasks.verify_expand_panel")}</Button>}
        {tray === "finished" && <ClearSeenButton items={entries.finished} onClear={() => heading.current?.focus({ preventScroll: true })} />}
        {/* one way out of the tray (#24596, S08): the verify drawer's is Expand in side panel. Wrap up's is the
            Inbox, not the task board: its rows are Inbox items, which the board does not hold (#24989). */}
        {!verifyPreview && tray !== "summary" && (tray === "wrapup" ? (
          <Button tone="quiet" size="sm" testId="tray-open-inbox" className="touch-hit pr-1 pl-2" onClick={() => { close(); navigate({ name: "inbox" }); }}>
            {t("assistant-tasks.tray_inbox")}
            <Icon name="chevronRight" size={12} />
          </Button>
        ) : (
          <Button tone="quiet" size="sm" testId="tray-all-tasks" className="touch-hit pr-1 pl-2" onClick={openTodos}>
            {t("assistant-tasks.all_tasks")}
            <Icon name="chevronRight" size={12} />
          </Button>
        ))}
        <IconButton icon="x" label={t("ui-atoms.close")} size={28} iconSize={14} onClick={close} />
      </div>
      {verifyPreview ? <div data-tray-verify className="flex min-h-0 flex-col">
        {entries.verify.length > 1 && <div className="shrink-0 border-b border-line">
          <VerifyPicker items={entries.verify} selected={selectedVerify?.key} onSelect={setVerifyKey} conversation={conversation} />
          <div className="flex justify-end px-1.5 pb-1.5 empty:hidden"><AcceptAllButton conversation={conversation} rows={entries.verify} /></div>
        </div>}
        {selectedVerify
          ? <Suspense fallback={<Loading />}><VerifyDrawer key={openKey(selectedVerify)} todo={selectedVerify.todo} conversation={conversation} /></Suspense>
          : <p className="p-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_verify")}</p>}
      </div> : <div data-tray-list className="min-h-0 grow overflow-y-auto overscroll-contain">
        {runningDetails && <div className="flex flex-col gap-1 p-2">
          {runningDetails.working.map((item) => item.kind === "task"
            ? runningRow(item)
            : <RunningAgentRow key={item.key} session={item.session} activity={item.activity} />)}
          <RunningQueuedSection
            items={runningDetails.queued}
            defaultOpen={runningDetails.working.length === 0}
            renderRow={(entry) => progress?.steps.get(entry.item.todo.id)?.steps.length
              ? runningRow(entry.item, entry)
              : <QueuedTaskRow key={entry.item.key} entry={entry} rolesOn={rolesOn} />}
          />
          {!count && !runningDetails.working.length && !runningDetails.queued.length && <p className="px-2.5 py-2.5 text-sm text-ink-2">{t("assistant-tasks.tray_empty_progress")}</p>}
          {runningDetails.shelved.length > 0 && (
            <div data-progress-shelved title={t("assistant-tasks.tray_shelved_hint")}>
              <TrayFold open={showShelved} onToggle={toggleShelved} label={t("assistant-tasks.tray_shelved", { count: runningDetails.shelved.length })}>
                {runningDetails.shelved.map((item) => runningRow(item))}
              </TrayFold>
            </div>
          )}
          <RunningNotStartedSection items={runningDetails.notStarted} renderRow={runningRow} />
        </div>}
        {/* how a task ended, instead of a card in the chat (#8237): what finished in the last 24 hours, newest first, seen
            or not; one nobody opened yet says Just finished (#10922) */}
        {/* the progress summary (#25535): its status line (the update time, "No new progress"), then the card itself in
            the pinned look, its title and status left out of it (they are the header and the line above) */}
        {tray === "summary" && (summary ? <div data-tray-summary className="pb-2">
          {summaryStatus(summary) && <p data-summary-status className="px-3 pb-1 text-label text-ink-2 tabular-nums">{summaryStatus(summary)}</p>}
          <LiveCard conversation={conversation} id={summary.id} first={summary} pinned />
        </div> : <p className="p-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_summary")}</p>)}
        {tray === "finished" && <div data-tray-finished className="divide-y divide-line">
          <Suspense fallback={<Loading />}><FinishedTasks items={entries.finished} conversation={conversation} /></Suspense>
        </div>}

        {tray === "review" && <div className="divide-y divide-line">
          {clearerReview && entries.review.length > 0 && <p className="border-t border-line px-3 py-2 text-meta text-ink-2">{t("assistant-tasks.review_automatic")}</p>}
          {entries.review.map((item) => item.kind === "task" && (clearerReview
            ? <AssistantReviewRow key={item.key} item={item} waitingForReply={Boolean(replying && item.todo.supervision?.supervisor === conversation)} />
            : <ProgressTaskRow key={item.key} card={item.card} conversation={conversation} countsOpen={item.countsOpen} supervisorReview />))}
          {!entries.review.length && <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_review")}</p>}
        </div>}
        {tray === "wrapup" && <div data-tray-wrapup className="divide-y divide-line">
          <Suspense fallback={<Loading />}><WrapUpTasks items={wrapUp ?? []} /></Suspense>
          {!wrapUp?.length && <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_wrapup")}</p>}
        </div>}
        {tray === "parked" && <div className="divide-y divide-line">
          <Suspense fallback={<Loading />}><ParkedTasks items={entries.parked} todos={todos} /></Suspense>
          {!entries.parked.length && <p className="px-3 py-3 text-sm text-ink-2">{t("assistant-tasks.tray_empty_parked")}</p>}
        </div>}
        {tray === "needs" && <div data-tray-decisions className="flex flex-col gap-2 p-2">
          {asking.map((item) => needsRow(item))}
          {ownAsks.map((ix) => <OwnAskRow key={ix.id} ix={ix} onOpen={() => openOwn(ix.id)} />)}
          {rest.map((item) => needsRow(item))}
          {groups.slice(1).map((group) => {
            const heading = supervisorTitle(group.supervisor, group.items);
            return (
              <section key={group.supervisor} data-needs-supervisor={group.supervisor} aria-label={heading} className="flex flex-col gap-2">
                <h3 className="truncate px-1 pt-1 text-xs text-ink-2">{heading}</h3>
                {[...group.items.filter(isAsking), ...group.items.filter((item) => !isAsking(item))].map((item) => needsRow(item, group.supervisor))}
              </section>
            );
          })}
          {!needsCount && <p className="px-1 py-2 text-sm text-ink-2">{t("assistant-tasks.tray_empty_pending")}</p>}
        </div>}
        {tray === "verify" && <div data-tray-verify className="flex flex-col gap-2 p-2">
          {entries.verify.map((item) => {
            const key = openKey(item);
            return <NeedsYouRow key={item.key} item={item} conversation={conversation} open={openRows.has(key)} onToggle={() => toggleRow(key)} verify />;
          })}
          {!entries.verify.length && <p className="px-1 py-2 text-sm text-ink-2">{t("assistant-tasks.tray_empty_verify")}</p>}
          {directWaiting && <div className="flex justify-end empty:hidden"><AcceptAllButton conversation={conversation} rows={entries.verify} /></div>}
        </div>}
      </div>}
    </section>
  );
}
