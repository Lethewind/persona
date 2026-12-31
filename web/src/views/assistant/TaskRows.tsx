import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { acceptanceRecheckText } from "./acceptance-recheck";
import { TaskGoal, GoalReturn } from "./TaskGoal";
// The Assistant's task rows and actions that only lazy parts draw: the trays' rows (In progress, Needs you, To verify,
// Finished), a row's Retry / Continue / Remove, the side panel's task state, and the dock and questions strips the
// chat no longer draws (their tests still do). The chat reaches views/assistant/Tasks.tsx from the first screen, so
// these live here and load with the trays, the side panel and the board instead (startup-preload's budget). Only lazy
// modules and tests import this file: Tasks.tsx must not, or all of it comes back to the first screen.
import { lazy, memo, Suspense, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { sanitizeOneLine, type QueuedRunningTask, type RowSteps } from "../../lib/assistant-overview";
import { taskInConversation, taskMeter, taskSubtaskMeter, type TaskCardMetadata, type TaskMeter } from "../../lib/task-cards";
import { hubNeedsYouSection, ownerDeliveryApproval } from "../../lib/todo-triage";
import { rowDecisionAsk } from "../../lib/decision-card";
import { agentRowKey, agentRowLabel, agentRowMark, agentRowStopped, agentRowTone, todoChipLabel, todoChipState } from "../../lib/task-row-status";
import type { NeedsYouItem, RunningTask } from "../../lib/assistant-entries";
import { field, hasDeferredPlanTasks, startFailure, useFeed, type FeedItem, type TaskPlan } from "../../lib/feed";
import { removeTask, retryKey, retryTask } from "../../lib/feed-actions";
import { type BackgroundWork } from "../../lib/background-work";
import { backgroundWorkLine } from "../../lib/background-work-line";
import { acceptedAtRest, askOptions, awaitsReview, dockAgents, type DockAgent, heldDelivery, mostUrgentAgent, openAsk, type SessionLookup, todoSupervisorLabel, TODO_STATUS_INFO, type Todo, type TodoStatus } from "../../lib/todos";
import { isRemovable, orphanedLine, waitingLine } from "../../lib/todo-lines";
import { personalVerificationAsk, stoppedReason } from "../../lib/todos-ask";
import { updateTodo, updateTodoReply } from "../../lib/todo-writes";
import { sayStillRunning } from "../../lib/still-running";
import { ApiError, errorText } from "../../lib/api";
import { usageLimitLabel } from "../../lib/usage-limit";
import { openAgent, openTask, taskChatAgents } from "../../lib/handoff";
import { navigate } from "../../lib/router";
import { conversationPage } from "../../lib/conversation-page";
import { backgroundSupervisorTitle } from "../../lib/background-supervisor";
import { plainMarkdown } from "../../lib/plain-markdown";
import { getState, putTodo, refreshTodos, taskSessionLookup, useStore, type State } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { Button, cx, Menu, Pill, toast, useNow } from "../../ui/atoms";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { StatusMark } from "../../ui/StatusMark";
import { Icon } from "../../ui/icons";
import { ProgressAgentMetaLine, useProgressAgentIdentity } from "./ProgressAgentMeta";
import { latestReview, reviewState } from "../../lib/supervision";
import { checkCount, parkedLine, progressLine } from "../../lib/supervision-more";
import { isLegacyCodexRouteNotice } from "../../lib/compatibility";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import { AnsweredSummary, InteractionCard } from "../chat/Interactions";
import { safeWebURL, sessionTitle } from "../../lib/format";
import { botCardName } from "../../lib/interaction-title";
import { answeredLookup, answeredSessions } from "./answered-lookup";
import { lazyPage } from "../../lib/lazy-page";
import { byTime } from "../../lib/times";
import { useStoreRows } from "../../lib/store-rows";
import { SOURCE_INLINE, SOURCE_NARROW, taskSourceId } from "../../lib/task-source";
import { stateName, type WaitReason } from "../../lib/state-labels";
import { waitSummary } from "../../lib/state-label-more";
import { statusWord, todoLook, waitOf } from "../../lib/todo-wait-reason";
import { TaskResultStatus } from "./TaskResultStatus";
import { DOCK_CAPSULE, MessageCard, NeedsYouPart, PlanCard, progressOf, statusOf, TaskMark, taskAsk, taskInteraction, useTaskNow, useTodo, type TaskNow } from "./Tasks";
import { beingStarted, taskPlacementWait } from "../../lib/start-retry";
import { VerifyDrawerLayout } from "./VerifyDrawerLayout";
import { RowStepsBody } from "./RowSteps";
import { ROW_END_HIDDEN, TaskRowFrame } from "./TaskRowFrame";
import { DisclosureBody } from "../../ui/DisclosureSection";
import { DisclosureChevron } from "../../ui/Disclosure";
import { taskStory } from "../../lib/task-story";
import { hasTaskStoryLine, TaskStoryLatestChange } from "./TaskStory";
import { useSidewaysRow } from "../../ui/use-sideways-row";

const TaskDeliverables = lazyPage(() => import("./TaskDeliverables").then((m) => m.default));
const TaskActivityDetail = lazyPage(() => import("./TaskActivityDetail").then((m) => m.TaskActivityDetail));
const TaskSourceLabel = lazyPage(() => import("./TaskSourceLabel").then((m) => m.TaskSourceLabel));
const TaskWaitInfo = lazyPage(() => import("./TaskWaitInfo").then((m) => m.TaskWaitInfo));
const RolePipelineMiniRail = lazy(() => import("./RolePipelineMiniRail"));
export const ParkedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.ParkedTaskRows));
// the Finished tray's rows, seeing one and its empty line come with its first opening, in the Parked rows' chunk (#10922)
export const FinishedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.FinishedTaskRows));
// The Wrap up tray's rows (#24989), in the hand-off card's own chunk: the capsule row counts the items from the
// Inbox store (views/assistant/Tasks.tsx), so the entry and its number cost the first screen nothing of this.
export const WrapUpTasks = lazyPage(() => import("./HandoffCard").then((m) => m.WrapUpRows));

// ── a task's actions ──

/** Removes a task (lib/feed removeTask), saying so when it did not go. */
export function removeTaskNow(todo: Todo) {
  removeTask(todo).then(
    (gone) => gone && toast(t("assistant-tasks.removed", { title: todo.title }), "ok"),
    (e) => toast(t("assistant-tasks.remove_failed", { error: String(e instanceof Error ? e.message : e) }), "error"),
  );
}

/** "Retry" on a task that did not start, or "Continue" on one the model service cut off (lib/feed retryTask), saying why when the
 *  hub refused (the machine offline…). */
export function retryTaskNow(todo: Todo, verb: "retry" | "continue" = "retry") {
  retryTask(todo).catch((error) => showRetryFailure(error, verb));
}

export function showRetryFailure(error: unknown, verb: "retry" | "continue" = "retry") {
  if (error instanceof ApiError && error.code === "execution_permission_changed") {
    toast(t("assistant-tasks.retry_permission_changed"), "info");
    return;
  }
  toast(t(verb === "continue" ? "assistant-tasks.continue_failed" : "assistant-tasks.retry_failed", { error: String(error instanceof Error ? error.message : error) }), "error");
}

/** A task's "Retry" is on its way to the hub. */
export function useRetrying(todoId: string | undefined): boolean {
  return useFeed((s) => (todoId ? Boolean(s.busy[retryKey(todoId)]) : false));
}

// ── the trays' rows ──

const EMPTY_FEED: FeedItem[] = [];

function pullRequestPath(url: string): string | undefined {
  const safe = safeWebURL(url.replace(/[.,;:!；：》」』]+$/, ""));
  if (!safe) return undefined;
  const { host, protocol, pathname } = new URL(safe);
  const forge = host === "www.github.com" ? "github.com" : host;
  const publicForge = forge === "github.com" || forge === "gitlab.com";
  const gitLabMergeRequest = /\/-\/merge_requests\/\d+(?:\/|$)/i.test(pathname);
  // The hub canonicalizes built-in forge addresses. Custom providers can use case-sensitive paths.
  const path = (publicForge || gitLabMergeRequest ? pathname.toLowerCase() : pathname).replace(/\/$/, "");
  const route = forge === "gitlab.com" ? path.replace(/(?:\/-)?\/merge_requests\/(?=\d+(?:\/|$))/, "/-/merge_requests/") : path;
  return (publicForge ? "https:" : protocol) + "//" + forge + route;
}

function lineNamesPullRequest(line: string, pr: string, number: string): boolean {
  if (Array.from(line.matchAll(/\bPR\s*#(\d+)\b/gi)).some(([, mentioned]) => mentioned === number)) return true;
  const prPath = pullRequestPath(pr);
  if (!prPath) return false;
  return line.match(/https?:\/\/[^\s<>()[\]{}"'、，。！？（）]+/gi)?.some((link) => {
    const path = pullRequestPath(link);
    return path === prPath || path?.startsWith(prPath + "/");
  }) ?? false;
}

export function AssistantReviewRow({ item: { card, todo, countsOpen }, waitingForReply }: { item: RunningTask; waitingForReply: boolean }) {
  const count = checkCount(todo.supervision);
  const reason = waitingForReply ? "assistant-tasks.review_after_reply"
    : todo.supervision?.auto_review?.state === "running" ? "assistant-tasks.review_checking"
    : "assistant-tasks.review_waiting";
  return (
    <div data-task-slot={card.id} data-counts-open={countsOpen ? "true" : "false"} className="flex min-w-0 items-start gap-3 px-3 py-2.5">
      <span aria-hidden className="mt-1 flex w-4 shrink-0 justify-center"><TaskMark status="follow_up" size={8} /></span>
      <div className="min-w-0 flex-1 break-words">
        <h3 className="text-sm font-semibold">{todo.title}</h3>
        <p className="mt-0.5 text-meta text-ink-2">{t(reason)}</p>
        <div className="mt-0.5 flex flex-wrap items-center gap-x-2">
          <p className="text-label tabular-nums text-ink-2">{count ? t("assistant-tasks.review_checks_met", { count }) : t("assistant-tasks.review_no_checks")}</p>
          <Button tone="quiet" size="sm" className="touch-hit ml-auto" onClick={() => openTask(todo.id, todo.manager)}>
            {t(taskChatAgents(todo).length ? "assistant-tasks.review_open_conversation" : "assistant-tasks.review_open_task")}
            <Icon name="chevronRight" size={12} />
          </Button>
        </div>
      </div>
    </div>
  );
}

/** One slot, one row: live task/session state wins over historical feed metadata. `fresh`: a Finished row the owner has
 *  not opened since it finished (#10922), drawn as new with Just finished's mark and word, as the To-dos page names it.
 *  `steps`: the In progress tray's row (#24551), which opens in place onto its steps (lib/assistant-overview
 *  `buildRowSteps`) and the Agent's own words, which its folded line leaves out; without it a click opens the task.
 *  `endSlotTaken`: the caller draws its own control over the row's end slot (the Finished rows' ×, #24596), so the row
 *  leaves the slot's room but no mark of its own. */
export function ProgressTaskRow({ card, conversation, activity, countsOpen, supervisorReview, inFinished, fresh = false, onOpen, steps, queued, endSlotTaken = false }: { card: TaskCardMetadata; conversation: string; activity?: BackgroundWork; countsOpen: boolean; supervisorReview?: boolean; inFinished?: boolean; fresh?: boolean; onOpen?: () => void; steps?: RowSteps; queued?: QueuedRunningTask; endSlotTaken?: boolean }) {
  const [open, setOpen] = useState(false);
  const stepsId = useId();
  const opened = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const box = opened.current;
    if (!open || !box) return;
    // as the tray's Needs you rows do: an opened row comes into the tray's view, its top first when it is taller than
    // the list, and keeps aligning while its steps unfold
    const reveal = () => {
      const list = box.closest("[data-tray-list]");
      box.scrollIntoView?.({ block: list && box.offsetHeight > list.clientHeight ? "start" : "nearest" });
    };
    reveal();
    if (typeof ResizeObserver === "undefined") return;
    const growing = new ResizeObserver(reveal);
    growing.observe(box);
    const stop = window.setTimeout(() => growing.disconnect(), 1000);
    return () => { window.clearTimeout(stop); growing.disconnect(); };
  }, [open]);
  const todo = useTodo(card.todo_id);
  const task = useTaskNow(todo);
  const rpgIcons = useRpgRoleIcons();
  const shown = useShownManager();
  const manager = todo?.manager ?? task?.lead?.manager ?? shown;
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true && sameManager(s.assistant.manager, manager));
  const machines = useStore((s) => s.machines);
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const planned = card.plan_id !== undefined && card.index !== undefined ? plans[card.plan_id]?.tasks[card.index] : undefined;
  const title = todo?.title ?? planned?.title ?? t("assistant-tasks.task_fallback");
  const accepted = !!todo && ((!!todo.done_at && todo.supervision?.state === "accepted") || acceptedAtRest(todo, task?.status ?? "not_started"));
  let state = task?.status ?? (card.state === "followup" ? "follow_up" : card.state);
  const reporting = todo?.result_report && todo.result_report.state !== "delivered";
  if (todo && accepted) state = "accepted";
  else if (todo?.done_at && todo.supervision?.state === "cancelled") state = "cancelled";
  else if (reporting) state = "waiting";
  else if (!todo && card.plan_id && plans[card.plan_id]?.state === "dismissed") state = "cancelled";
  // A task can hold a pipeline while its last lead still looks busy.
  const pipeline = todo?.role_pipeline;
  const pipelineState = pipeline?.effective_state ?? pipeline?.state;
  const pipelineWaiting = pipelineState === "task_waiting" ||
    (todo?.phase === "waiting" && (pipelineState === "running" || pipelineState === "rework" || pipelineState === "ready"));
  if (queued) state = "queued";
  else if (pipelineWaiting && !todo?.done_at && (state === "working" || state === "not_started" || state === "waiting")) {
    state = todo?.wait && todo.wait.kind !== "todo_handoff" ? "waiting" : "queued";
  }
  const placementWait = !todo?.done_at ? taskPlacementWait(planned) : undefined;
  if (placementWait && state === "not_started") state = "waiting";
  const finished = state === "done" || state === "accepted";
  const clock = useNow(30_000, state === "usage_limit"); // the limit's grace running out
  const blocked = ["needs_you", "interrupted", "usage_limit", "failed"].includes(state) || (!finished && todo?.supervision?.progress?.kind === "blocked");
  const childSteps = steps?.steps;
  const ownMeter = taskMeter(todo, task?.lead);
  // a report says the step its Agent is on; without one, the count is its Agent's checklist, which counts the items done
  // (docs/integrations/agent-goal.md "Plan"): each is worded for what it counts
  const checklistMeter = !!ownMeter && !taskMeter(todo);
  const hubSubtaskMeter = todo && steps ? taskSubtaskMeter(todo, []) : undefined;
  const localSubtaskMeter: TaskMeter | undefined = childSteps?.length
    ? { source: "children", value: childSteps.filter((step) => step.state === "done").length, total: childSteps.length }
    : undefined;
  const meter: TaskMeter | undefined = hubSubtaskMeter ?? localSubtaskMeter ?? ownMeter;
  const activeSubtask = sanitizeOneLine(childSteps?.find((step) => step.state === "working")?.title ??
    (meter?.source === "children" && todo?.view?.phase === "working" ? todo.view.line?.args?.step : undefined));
  const subtaskLine = activeSubtask && !ownMeter ? t("assistant-tasks.overview_active_step", { title: activeSubtask }) : undefined;
  const rawReport = feed.find((it) => it.id === card.report_id && it.kind === "report");
  const report = rawReport && !(field(rawReport, "kind") === "progress" && isLegacyCodexRouteNotice(field(rawReport, "text"))) ? rawReport : undefined;
  const receipt = feed.find((it) => it.id === card.receipt_id);
  const pr = todo?.pr_url ?? (receipt && field(receipt, "pr"));
  const prNumber = pr ? /\/(\d+)\/?$/.exec(pr)?.[1] : undefined;
  const cardPlan = card.plan_id ? plans[card.plan_id] : undefined;
  const toStart = !todo && !!cardPlan && (cardPlan.state === "open" || hasDeferredPlanTasks(cardPlan));
  // Starting only while an Agent is being started for it, by the rule the task panel and the task lists read too.
  const starting = !todo || beingStarted(todo, plans);
  const liveWork = !finished && state !== "cancelled" ? activity : undefined;
  const liveLine = backgroundWorkLine(liveWork);
  const agentActive = !finished && state !== "cancelled" && task?.active;
  const active = liveWork || agentActive || ["working", "waiting", "unread"].includes(state);
  // parked by its supervisor (#3804): the row says so, until when and why, ahead of what its agent last did
  const parked = todo?.wait != null || active || finished || state === "cancelled" ? undefined : parkedLine(todo);
  // the status column is the Agent's own state, drawn with the Agents' marks; the to-do's own state is its chip (#6492)
  const agentKey = reporting ? "waiting" : agentRowKey({ live: !!liveWork && !pipelineWaiting, status: state, lead: task?.lead, todo: !!todo, starting });
  const rowIsFinished = !!inFinished || finished;
  // a Finished row nobody has opened since it finished (#10922): Just finished's mark and word in the unread green, as the
  // To-dos page and the Agents list name it, whatever it ended as (its chip says that); once seen, the finished row's own
  const isNew = fresh && !countsOpen;
  const chip = todoChipState({ toStart, status: active ? "working" : state, done: finished, stage: todo?.stage, pr, todo });
  // judged finished and with its supervisor for review (the Persona reviewing tray, lib/assistant-entries `review`): the row says whose turn it is
  const reviewing = !!supervisorReview && !liveWork && !finished && state !== "cancelled";
  const ask = useStore((s) => taskAsk(todo ? taskInteraction(todo, s.interactions, task?.lead) : undefined));
  // what a waiting task waits for (#3274): its agent's own line for it
  const agentWait = useStore((s) => (todo && todo.wait == null && state === "waiting" ? waitingLine(todo, taskSessionLookup(s)) : undefined));
  const waits = placementWait || agentWait;
  // stopped and not done: the hub's completion check says why (#3180); an agent's open question or waiting line says more
  const why = ask || waits ? undefined : stoppedReason(todo, state);
  const stopped = why === undefined ? undefined : why ? t("assistant-tasks.progress_stopped_reason", { reason: why }) : t("assistant-tasks.progress_stopped");
  // nobody is working on it (#3618): said ahead of why it stopped and of its agent's last report
  const orphan = todo && !ask ? orphanedLine(todo) : undefined;
  const nobody = orphan && (orphan.reason ? `${orphan.lead} · ${orphan.reason}` : orphan.lead);
  // a usage limit says what stopped it and when it goes on (the status word on the right says only that it did)
  const limit = todo?.wait == null && state === "usage_limit" ? usageLimitLabel(task?.lead, clock) : undefined;
  const review = latestReview(todo?.supervision);
  const progress = todo?.supervision?.progress;
  const progressText = progressLine(todo?.supervision);
  const resultReady = finished || inFinished || reviewing || (!liveWork && todo && task && awaitsReview(todo, task.status));
  const explicitConclusion = resultReady
    ? (review?.verdict === "accepted" && review.note?.trim())
      || todo?.done_reason?.trim()
      || (progress?.kind === "done" && progressText)
      || (report && field(report, "kind") === "done" && field(report, "text")?.trim())
      || (receipt && field(receipt, "state") === "done" && field(receipt, "summary")?.trim())
      || undefined
    : undefined;
  const lastReply = resultReady ? plainMarkdown(task?.lead?.last_text?.trim() ?? "") || undefined : undefined;
  const progressAt = progress?.at ? Date.parse(progress.at) : NaN;
  const replyAt = task?.lead?.updated_at ? Date.parse(task.lead.updated_at) : NaN;
  const progressNewerThanReply = Boolean(progressText) && Number.isFinite(progressAt) && Number.isFinite(replyAt) && progressAt > replyAt;
  const reportBeatsReply = Boolean(progressText) && (progress?.kind === "question" || progress?.kind === "blocked" || progressNewerThanReply);
  const conclusion = explicitConclusion || (!reportBeatsReply ? lastReply : undefined);
  const finishedDetail = explicitConclusion || lastReply;
  const todoFinished = Boolean((inFinished || finished) && (!todo || todo.done_at || accepted));
  const settled = state === "cancelled" || todoFinished;
  // what Persona and the hub say about the task, in the owner's language; after it come only the Agent's own words
  // (its checklist's step, what it runs, what it last said) and the conversation's report
  const said = settled ? undefined : conclusion ?? limit ?? subtaskLine ?? liveLine ?? parked ?? waits ?? nobody ?? stopped ?? progressText ?? ask;
  const agentWords = settled || said !== undefined ? undefined : task?.lead?.plan?.current?.trim() || progressOf(task?.lead)?.text?.trim() || undefined;
  // Q4 (#24549, #24551): the hub works the Agent's step into one line in the owner's language and sends the words it
  // quotes apart, so the folded line can say what is happening without the Agent's own words. The summary follows the
  // step count on the line; the original belongs to the opened row. An older hub sends neither: the line then says
  // the count alone, as before, and a row that opens keeps the Agent's words for its opened part.
  const summary = settled ? undefined : task?.lead?.activity_summary?.trim() || undefined;
  const original = steps && todo ? (task?.lead?.activity_original?.trim() || (summary ? undefined : agentWords)) : undefined;
  const detail = queued ? queued.waitingAfter ?? sanitizeOneLine(todo?.notes_preview ?? todo?.notes)
    : state === "cancelled" ? review?.note ?? todo?.done_reason ?? (receipt && field(receipt, "summary"))
    : todoFinished ? finishedDetail
    : said ?? summary ?? (steps && todo ? undefined : agentWords) ?? (report && field(report, "text"));
  const shownMeter = !finished && state !== "cancelled" ? meter : undefined;
  // the count is said once, on this line (#24551): a report that already leads with its step ("Step 2/4 · …",
  // lib/supervision reportLine) keeps its own; otherwise the count leads what the line says
  const countsChecklist = checklistMeter && shownMeter === ownMeter;
  const meterLabel = shownMeter ? taskMeterLabel(countsChecklist ? "checklist" : shownMeter.source, shownMeter.value, shownMeter.total) : undefined;
  const lineHasCount = shownMeter?.source === "steps" && detail === progressText && !!progress?.step && !!progress?.steps;
  // after a checklist's count, the item under way (the hub's line for it, `plan.current`) says which step the work is
  // at, before what the line says; it is the line's part that is cut when the row is narrow
  const current = countsChecklist && !lineHasCount ? task?.lead?.plan?.current?.trim() || undefined : undefined;
  const rest = current && detail === current ? undefined : detail;
  const line = meterLabel && !lineHasCount ? [meterLabel, current, rest].filter(Boolean).join(" · ") : detail;
  const stepLine = meterLabel && current ? { count: meterLabel, title: current, rest } : undefined;
  const lineNamesPR = inFinished && pr && prNumber && line && lineNamesPullRequest(line, pr, prNumber);
  const prLabel = prNumber && !lineNamesPR ? t("assistant-tasks.progress_pr", { number: prNumber }) : undefined;
  const sourceTodo = todo && taskSourceId(todo, conversation) ? todo : undefined;
  const linkedAgent = todo?.agents?.find((a) => !a.released_at && !a.start_error)
    ?? todo?.agents?.find((a) => !a.start_error)
    ?? todo?.agents?.[0];
  const hasAgent = Boolean(task?.lead || linkedAgent);
  useNow(60_000, hasAgent && !rowIsFinished && state !== "cancelled"); // "last active" moves on by the minute
  const plannedMachine = planned?.placement?.choice?.trim()
    || planned?.placement?.target?.trim()
    || (planned?.machine && planned.machine !== "auto" ? planned.machine.trim() : "");
  const fallbackAt = hasAgent
    ? [todo?.done_at, linkedAgent?.released_at, todo?.updated_at, linkedAgent?.linked_at]
      .find((ts): ts is string => Boolean(ts && Number.isFinite(Date.parse(ts))))
    : undefined;
  const identity = useProgressAgentIdentity({
    session: task?.lead,
    machineId: linkedAgent?.machine_id || plannedMachine || "",
    agentKind: linkedAgent?.agent || planned?.resolved?.agent || planned?.resolved?.runtime,
    launcher: planned?.resolved?.legacy_launcher || planned?.dispatch?.launcher || planned?.launcher,
    preset: planned?.resolved ? planned.resolved.preset : planned?.dispatch?.tier || planned?.tier,
    presetDisplayName: planned?.resolved?.preset_display_name,
    rolesEnabled: rolesOn,
    manager,
    machines,
    fallbackAt,
    hasAgent,
  });
  const showAvatar = !rpgIcons && !isNew && !rowIsFinished && !reviewing && !agentRowStopped(agentKey) && state !== "cancelled" && identity.showAvatar;
  const showAgentMeta = !rowIsFinished && state !== "cancelled" && Boolean(identity.binding || identity.deviceName || identity.timeText);
  const avatarStatus = {
    state: agentRowMark(agentKey),
    ...(agentKey === "starting" ? { starting: true } : {}),
  };
  const hasDetailContent = Boolean(
    !reporting
    && (todo?.wait == null || liveWork || activeSubtask)
    && (line || prLabel || (liveWork?.workflow && liveWork.workflows) || (todo?.wait == null && active && todo?.supervision?.parked?.waiting_on === "date")),
  );
  const detailNode = hasDetailContent ? (
    <Suspense fallback={null}>
      <TaskActivityDetail
        activity={liveWork}
        detail={line}
        step={stepLine}
        pr={prLabel}
        todo={todo?.wait == null && active && todo?.supervision?.parked?.waiting_on === "date" ? todo : undefined}
      />
    </Suspense>
  ) : null;
  const plannedReroute = planned?.reroute ?? planned?.placement?.reroute;
  const rerouteFrom = plannedReroute?.from_machine?.trim() || "";
  const rerouteTo = plannedReroute?.to_machine?.trim() || "";
  const hasReroute = Boolean(rerouteFrom && rerouteTo && rerouteFrom !== rerouteTo);
  const agentMetaNode = showAgentMeta ? (
    <ProgressAgentMetaLine
      binding={identity.binding}
      srOnlyAgent={identity.srOnlyAgent}
      rolesEnabled={rolesOn}
      deviceName={identity.deviceName}
      deviceOffline={identity.deviceOffline}
      rerouteFrom={hasReroute ? rerouteFrom : undefined}
      rerouteReason={hasReroute ? (plannedReroute?.reason?.trim() || undefined) : undefined}
      timeText={identity.timeText}
    />
  ) : null;
  const subtitle = (agentMetaNode || detailNode) ? (
    <>
      {agentMetaNode}
      {detailNode}
    </>
  ) : null;
  const stateLabel = isNew ? stateName("just_finished") : rowIsFinished
    ? accepted ? t("assistant-tasks.review_accepted") : state === "cancelled" ? t("assistant-tasks.review_cancelled") : stateName("done")
    : reporting ? stateName("waiting") : reviewing ? t("assistant-tasks.review_supervisor") : task?.supervisorLabel ??
      (placementWait && agentKey === "waiting" ? stateName("waiting") : agentKey === "not_started" && todo ? todoLook(todo, "not_started", task?.wait).label : agentRowLabel(agentKey, task?.wait));
  const usageLimitMark = !rowIsFinished && state === "usage_limit";
  // the In progress tray's row opens in place where it has steps or keeps the Agent's words for its opened part
  // (#24551). A usage limit keeps its info link unless the row also owns folded subtasks.
  const opens = !!todo && !!steps && (steps.steps.length > 0 || (!usageLimitMark && ((steps.planItems?.length ?? 0) > 0 || !!original)));
  const indentClass = showAvatar ? "pl-13" : "pl-10";
  const row = (
    <TaskRowFrame
      className="rounded-control"
      data-task-slot={card.id}
      data-counts-open={countsOpen ? "true" : "false"}
      aria-expanded={opens ? open : undefined}
      aria-controls={opens && open ? stepsId : undefined}
      disabled={!todo && !card.plan_id}
      onClick={() => {
        if (opens) {
          setOpen((shown) => !shown);
          return;
        }
        onOpen?.();
        if (card.todo_id) openTask(card.todo_id);
        else window.dispatchEvent(new CustomEvent("persona:task-start", { detail: conversation }));
      }}
      markClass={showAvatar ? "relative size-7" : undefined}
      markAttrs={{ "data-task-mark": isNew ? "just_finished" : rowIsFinished ? "done" : reviewing ? "follow_up" : agentKey }}
      mark={rpgIcons && (task?.lead || todo?.agents?.length) ? <rpgIcons.RpgRoleIcon role={rpgIcons.taskRpgRole(task?.lead, todo?.agents, !!steps?.steps.length)} size={20} />
        : isNew ? <StatusMark state="idle" finished size="sm" /> : rowIsFinished ? <TaskMark status="done" size={8} /> : reviewing ? <TaskMark status="follow_up" size={8} />
        : agentRowStopped(agentKey) ? <Icon name="x" size={13} stroke={2.4} className="text-red" />
        : showAvatar ? (
          <CodingAgentAvatar
            session={identity.avatarSession}
            size={28}
            ring="surface"
            status={avatarStatus}
            machine={identity.machine}
            decorative
            className={cx(!task?.lead && "opacity-75")}
          />
        )
        : <StatusMark state={agentRowMark(agentKey)} size="sm" />}
      textClass="@container/task-row"
      title={title}
      titleTooltip={title}
      titleAfter={<>
        {sourceTodo && <Suspense fallback={null}><TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_INLINE} /></Suspense>}
        {chip && (!rowIsFinished || chip !== stateLabel) && <Pill data-task-todo-state="" className="max-w-1/2 truncate">{todoChipLabel(chip)}</Pill>}
      </>}
      /* too narrow for it beside the title, the source label leads the subtitle line instead (#18618) */
      line={sourceTodo ? <div className="flex min-w-0 items-start gap-1.5">
        <Suspense fallback={null}><TaskSourceLabel todo={sourceTodo} conversation={conversation} className={SOURCE_NARROW} /></Suspense>
        <div className="min-w-0 flex-1">{subtitle}</div>
      </div> : subtitle}
      below={shownMeter && meterLabel && <TaskProgressMeter meter={shownMeter} label={meterLabel} blocked={blocked} title={title} labelled={!hasDetailContent} />}
      stateAttrs={{ "data-task-status": isNew ? "just_finished" : rowIsFinished ? "done" : reviewing ? "review" : agentKey, "data-task-wait": !isNew && agentKey === "waiting" ? task?.wait ?? "unknown" : undefined }}
      stateClass={isNew ? "text-green" : rowIsFinished || reviewing ? "text-ink-2" : agentRowTone(agentKey, task?.wait)}
      state={stateLabel}
      /* the row's end: › where it opens something (turning down once a row that opens in place is open), ⓘ for a
         usage limit (#5569), and nothing of its own where the list draws its × over the slot (#24596) */
      end={endSlotTaken ? <Icon name="chevronRight" className={cx("text-ink-3", ROW_END_HIDDEN)} />
        : opens ? <DisclosureChevron open={open} size={15} className="text-ink-3" />
        : usageLimitMark ? <Icon name="info" className="text-orange" />
        : undefined}
    />
  );
  // the time now, not the mount-time `clock`: a row open for days would take a new review for one from the future
  const storyNow = Date.now();
  const story = todo && !rowIsFinished && state !== "cancelled" ? taskStory({ todo, now: storyNow, reviewSteps: true }) : undefined;
  const storyLine = story && todo && hasTaskStoryLine(story) ? (
    <div className={cx("pr-3 pb-2.5", indentClass)} data-task-story-row={todo.id}>
      <TaskStoryLatestChange story={story} todo={todo} now={storyNow} />
    </div>
  ) : null;
  const waitInfo = todo && (todo.wait != null || todo.result_report) ? (
    <div className={cx("pr-3 pb-2.5", indentClass)}>
      {todo.result_report && <TaskResultStatus todo={todo} />}
      {!reporting && (todo.wait != null || todo.supervision?.state === "parked") && <Suspense fallback={null}><TaskWaitInfo todo={todo} /></Suspense>}
    </div>
  ) : null;
  // The rail carries its own swap control, so it sits beside the row button rather than inside it.
  const pipelineRail = rolesOn && todo?.role_pipeline && (
    <div className={cx("px-3 pb-2.5", indentClass)}>
      <Suspense fallback={null}>
        <RolePipelineMiniRail className="mt-0" todo={pipelineWaiting
          ? { ...todo, role_pipeline: { ...todo.role_pipeline, effective_state: "task_waiting" } }
          : todo} />
      </Suspense>
    </div>
  );
  // an unfinished row keeps its wrapper before it has a story line, so the first one never remounts (and unfocuses) the row
  if (!waitInfo && !opens) return pipelineRail || story ? (
    <div ref={opened} className="scroll-m-2">
      {row}
      {pipelineRail}
      {storyLine}
    </div>
  ) : row;
  return (
    <div ref={opened} className="scroll-m-2">
      {row}
      {pipelineRail}
      {storyLine}
      {waitInfo}
      {opens && todo && (
        <DisclosureBody open={open} lazy id={stepsId}>
          <RowStepsBody
            todoId={todo.id}
            steps={steps}
            original={original}
            hasSession={taskChatAgents(todo).length > 0}
            subtaskCount={hubSubtaskMeter ? { done: hubSubtaskMeter.value, total: hubSubtaskMeter.total } : undefined}
            indentClass={indentClass}
          />
        </DisclosureBody>
      )}
    </div>
  );
}

/** A row's count in words: its subtasks done ("Subtasks 1/3"), the step its Agent's report says it is on ("Step 2/4"),
 *  or the items its Agent's checklist has done ("1/8 done"). */
export function taskMeterLabel(source: TaskMeter["source"] | "checklist", value: number, total: number): string {
  return source === "children" ? t("assistant-tasks.progress_subtasks", { value, total })
    : source === "checklist" ? t("assistant-tasks.progress_done", { value, total })
    : t("assistant-tasks.progress_steps", { value, total });
}

/** The task row's bar, with a larger hover target. Its count is said once, on the row's line above it (#24551), so
 *  the bar keeps it (`label`, as the line words it) for hover and screen readers; `labelled`: a row with no such line
 *  says it beside the bar. */
function TaskProgressMeter({ meter: { value, total }, label, blocked, title, labelled }: { meter: TaskMeter; label: string; blocked: boolean | undefined; title: string; labelled: boolean }) {
  return (
    <div className="mt-1.5 flex items-center gap-2" title={label}>
      <div role="progressbar" aria-label={title} aria-valuemin={0} aria-valuemax={total} aria-valuenow={value} aria-valuetext={label} className="task-count-meter min-w-0 flex-1 overflow-hidden rounded-full bg-field">
        <span className={cx("block h-full origin-left rounded-full", blocked ? "bg-orange" : "bg-accent")} style={{ width: `${value / total * 100}%` }} />
      </div>
      {labelled && <span className="shrink-0 text-xs text-ink-2 tabular-nums">{label}</span>}
    </div>
  );
}

/** The task's line in Needs you when no card of its agent stands for it: what it waits for (a waiting one's, `wait`,
 *  #11090). */
export function waitsLabel(todo: Todo, status: TodoStatus, wait?: WaitReason): string {
  if (todo.view?.reason === "owner_decides" && !openAsk(todo) && !isDecision(todo) && !heldDelivery(todo)) return t("common.loading");
  if (todo.view?.reason === "stopped_unfinished") return t("assistant-tasks.stopped_unfinished_status");
  if (todo.wait != null) return waitSummary(todo.wait);
  if (todo.supervision?.state === "pending_review") return t("assistant-tasks.review_pending");
  if (todo.supervision?.state === "needs_user") return t("assistant-tasks.review_needs_user");
  return TODO_STATUS_INFO[status] ? statusWord(status, wait) : t("assistant-tasks.review_needs_user");
}

/** A task's state for the lists that hold to-dos rather than live Agents — the task board and the side panel's tasks
 *  (#24888): its supervisor's word first, then a parked review, else what it waits on or its own status, in the tone
 *  the trays' rows use. The trays' own rows say what their Agent is doing instead, which they read from its session.
 *  With the `plans` the page has, a task whose Agent is being started says so as those rows do, and its mark turns
 *  (`starting`, for TaskMark; #39596). */
export function taskStateLook(todo: Todo, status: TodoStatus, lookup: SessionLookup, plans?: Record<string, TaskPlan>): { label: string; tone: string; starting?: boolean } {
  return taskNowLook(todo, { status, wait: waitOf(todo, status, lookup), supervisorLabel: todoSupervisorLabel(todo, status, lookup) }, plans);
}

/** taskStateLook from what useTaskNow read, for a view of one task: it draws again only when that task changes. */
export function taskNowLook(todo: Todo, { status, wait, supervisorLabel }: Pick<TaskNow, "status" | "wait" | "supervisorLabel">, plans?: Record<string, TaskPlan>): { label: string; tone: string; starting?: boolean } {
  if (plans && status === "not_started" && beingStarted(todo, plans)) {
    return { label: agentRowLabel("starting"), tone: agentRowTone("starting"), starting: true };
  }
  return supervisorLabel || todo.wait == null && reviewState(todo) === "parked"
    ? { label: supervisorLabel ?? t("assistant-tasks.review_parked"), tone: "text-ink-2" }
    : { label: todoLook(todo, status, wait).label, tone: agentRowTone(agentRowKey({ live: false, status, todo: true, starting: true }), wait) };
}

/** A decision or review the task waits on, as the row has it (a decision with options, or a review only the user can settle). */
export function isDecision(todo: Todo): boolean {
  return openAsk(todo)?.outcome === "decide" || todo.supervision?.state === "needs_user";
}


/** An additional way to the task or Agent page at the end of an opened Needs you row. */
export function OpenEntry({ title, onOpen, hidden = false }: { title: string; onOpen: () => void; hidden?: boolean }) {
  if (hidden) return null;
  return (
    <div className="flex justify-end px-1 pt-1">
      <button type="button" data-needs-open-entry onClick={onOpen} title={t("assistant-brief.open_row", { title })} className="inline-flex min-h-8 items-center text-xs font-semibold text-accent hover:underline [@media(pointer:coarse)]:min-h-10">
        {t("assistant-brief.open")}
      </button>
    </div>
  );
}

/** One-click Pass row for a `user_check` task whose ask payload is absent (e.g. recovered or legacy ledger). */
export function VerifyPassRow({ todo, rowKey, countsOpenAttr, verifyDrawerContent }: { todo: Todo; rowKey?: string; countsOpenAttr?: { "data-counts-open"?: string }; verifyDrawerContent?: ReactNode }) {
  const [busy, setBusy] = useState(false);
  const recheck = todo.supervision?.acceptance_recheck;
  const submitting = useRef(false);
  const note = todo.supervision?.reviews?.at(-1)?.note;
  const pass = () => {
    if (submitting.current || recheck) return;
    submitting.current = true;
    setBusy(true);
    const manager = verifyDrawerContent != null ? todo.manager : undefined;
    updateTodoReply(todo.id, { done: true }, manager).then(
      ({ todo: updated, stillRunning }) => {
        putTodo({ ...updated, ask: updated.ask });
        void refreshTodos();
        // passed while its Agent still runs something (#25811): say what, with View and Undo (reopen)
        const undo = () => void updateTodo(todo.id, { done: false }, manager).then(() => refreshTodos(), () => {});
        if (!sayStillRunning(stillRunning, todo.title, true, undo)) toast(t("assistant-brief.accepted"), "ok");
      },
      (e) => {
        submitting.current = false;
        setBusy(false);
        toast(t("assistant-brief.accept_failed", { error: errorText(e) }), "error");
      },
    );
  };
  if (verifyDrawerContent != null) return (
    <VerifyDrawerLayout actions={<>
      <Button tone="primary" size="sm" className="touch-hit font-normal!" busy={busy} disabled={busy || !!recheck} onClick={pass}>{t("assistant-tasks.verify_pass")}</Button>
      <GoalReturn todo={todo} disabled={busy} />
    </>}>
      {recheck && <div role="status" data-acceptance-recheck className="rounded-control border border-line bg-surface p-3 text-sm leading-relaxed">
        <div className="font-medium text-ink">{acceptanceRecheckText(todo.supervision)}</div>
        <div className="mt-1 text-label text-ink-2">{t(recheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}</div>
      </div>}
      {verifyDrawerContent}
    </VerifyDrawerLayout>
  );
  return (
    <div data-needs-row={rowKey} data-verify-pass-row={todo.id} {...countsOpenAttr} className="flex flex-wrap items-center gap-2 rounded-control bg-field px-3 py-2.5 text-sm">
      {recheck && <div role="status" data-acceptance-recheck className="w-full rounded-control border border-line bg-surface p-3 text-sm leading-relaxed">
        <div className="font-medium text-ink">{acceptanceRecheckText(todo.supervision)}</div>
        <div className="mt-1 text-label text-ink-2">{t(recheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}</div>
      </div>}
      {note && <div className="w-full text-sm leading-relaxed text-ink-2 [overflow-wrap:anywhere]">{note}</div>}
      <div className="w-full"><TaskGoal todo={todo} /><Suspense fallback={null}><TaskDeliverables todo={todo} /></Suspense></div>
      <div data-verify-pass-actions className="flex w-full flex-wrap items-center gap-2 py-2">
        <GoalReturn todo={todo} disabled={busy} />
        <Button onClick={() => openTask(todo.id)}>{t("assistant-brief.open")}</Button>
        <Button tone="primary" busy={busy} disabled={busy || !!recheck} onClick={pass}>{t("assistant-tasks.verify_pass")}</Button>
      </div>
    </div>
  );
}

/** The whole card of a Needs you row, or the one line it is. `nested`: inside its opened row, which carries the row's key.
 *  `calmVerify`: rendered from the calm To verify tray (#15680), so a verification with no Pass round yet offers the
 *  one-click Pass fallback instead of the urgent Needs-you tray's open-task line (#16002). */
/** A waiting session's title: the background supervisor's own name for the assistant's session (#17066), else its title.
 *  Over `card`, a bot's, the name that comes with the card (#50607). */
export function waitingSessionTitle(session: Session, card?: Interaction): string {
  const own = card && botCardName(card, session);
  return own ? own : session.assistant ? backgroundSupervisorTitle(session) : sessionTitle(session);
}

/** Opens a waiting session: the assistant's (the background supervisor) as its conversation page, an Agent's chat. */
export function openWaitingSession(session: Session): void {
  if (session.assistant) {
    const nameMachine = session.machine_id !== getState().assistant?.machine_id;
    navigate(conversationPage(session.session_id, session.machine_id, session.manager, undefined, nameMachine));
  } else openAgent(session.machine_id, session.session_id);
}

/** The pending cards of a row the hub lists while none of them is the owner's yet. One its supervisor holds is read-only;
 *  a question the assistant is still looking at can be answered here (lib/supervisor-held.ts). None where the row has a decision, a delivery, a verification or a retry of its own to draw. */
export function heldCards(item: NeedsYouItem): Interaction[] {
  if (item.kind !== "task" || !item.held || item.asks.length || item.status === "failed" || item.status === "interrupted") return [];
  const { todo } = item;
  return ownerDeliveryApproval(todo) || isDecision(todo) || openAsk(todo) || reviewState(todo) === "user_check" ? [] : item.held;
}

export function NeedsYouBody({ item: row, nested = false, step = false, calmVerify = false, onOpenChat, tray = false, collapsible = false }: { item: NeedsYouItem; nested?: boolean; /** A step whose title is not the expanded row's heading. */ step?: boolean; calmVerify?: boolean; onOpenChat?: () => void; /** Drawn by the Needs you tray: a decision offers Later and Don't handle only there (#24222). */ tray?: boolean; collapsible?: boolean }) {
  const rpgIcons = useRpgRoleIcons();
  // held cards are drawn as the row's asks are: each card itself decides whether it can be answered
  const held = heldCards(row);
  const item = held.length && row.kind === "task" ? { ...row, asks: held } : row;
  const rowKey = nested ? undefined : item.key;
  if (item.kind === "plan") return <div><PlanCard plan={item.plan} /><OpenEntry title={t("assistant-tasks.needs_group_another")} onOpen={() => navigate(conversationPage(item.plan.conversation, undefined, item.plan.manager))} /></div>;
  if (item.kind === "message") return <MessageCard item={item.item} />;
  const taskOpenAttr = item.kind === "task" && !nested ? { "data-counts-open": item.countsOpen ? "true" : "false" } : {};
  const delivery = item.kind === "task" && !item.approvalElsewhere && ownerDeliveryApproval(item.todo);
  const decisionAsk = item.kind === "task" && !item.approvalElsewhere && (delivery || hubNeedsYouSection(item.todo) !== false)
    ? rowDecisionAsk(item.todo, item.decisionDeferred)
    : undefined;
  const hasTaskAction = delivery || Boolean(decisionAsk);
  const hasOptions = decisionAsk && !decisionAsk.questions?.length && askOptions(decisionAsk).length > 0;
  // Decision and delivery bodies open the task themselves. Option buttons need their own task heading or link.
  const actionOpensTask = decisionAsk ? !hasOptions || step : delivery;
  let agentCards: ReactNode = null;
  if (item.asks.length) {
    const title = item.kind === "agent"
      ? waitingSessionTitle(item.session, item.asks[0])
      : item.kind === "task"
        ? item.todo.title
        : "";
    const open = () => {
      if (item.kind === "agent") openWaitingSession(item.session);
      else if (item.kind === "task") openTask(item.todo.id);
    };
    agentCards = <div data-needs-row={hasTaskAction ? undefined : rowKey} {...taskOpenAttr}>
      {!nested && (item.kind !== "card" && <button type="button" onClick={open} className="block max-w-full truncate px-1 text-left text-sm font-semibold hover:underline">{title}</button>)}
      {item.asks.map((ix) => <InteractionCard key={ix.id} ix={ix} />)}
      {nested && item.kind === "task" && <OpenEntry title={title} onOpen={open} hidden={actionOpensTask} />}
    </div>;
    if (!hasTaskAction) return agentCards;
  }
  // Sessionless cards always carry one ask and return through the shared asks branch above.
  if (item.kind === "card") return null;
  if (item.kind === "agent") {
    const { session } = item;
    return <button type="button" data-needs-row={rowKey} onClick={() => openWaitingSession(session)} className="flex items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-sm">
      {rpgIcons ? (
        <span className="relative inline-flex shrink-0" data-rpg-avatar-badge="">
          <rpgIcons.RpgRoleIcon role={session.assistant ? "watcher-eye" : rpgIcons.sessionRpgRole(session)} size={20} />
          <span className="absolute -bottom-0.5 -right-0.5 flex rounded-full bg-field p-[1px] ring-1 ring-field">
            <StatusMark state="needs_you" size="sm" />
          </span>
        </span>
      ) : (
        <StatusMark state="needs_you" />
      )}
      <span className="min-w-0 flex-1 truncate">{waitingSessionTitle(session)}</span><span className="shrink-0 text-xs text-ink-2">{stateName("needs_you")}</span>
    </button>;
  }
  const status = delivery ? "needs_you" : item.status;
  // Select the current decision or the delivery action in the same slot as other task requests.
  const todo = delivery
    ? { ...item.todo, ask: decisionAsk, supervision: undefined }
    : item.todo;
  const verifying = reviewState(todo) === "user_check" && !(item.asks.length && decisionAsk);
  const listedAsk = openAsk(todo);
  // #16002's open Pass round carries no outcome yet; #15680's acceptance round is the outcome:"done" ask. Both render
  // the same Accept/Pass row, while an unrelated ask must not stand in for the verification round.
  const ask = verifying
    ? (personalVerificationAsk(todo) ?? (listedAsk?.outcome === "done" ? listedAsk : undefined))
    : listedAsk;
  // The urgent Needs-you tray keeps #16002's one-line link to a verification whose Pass round has not arrived. The
  // calm To verify tray falls through to VerifyPassRow's one-click Pass instead.
  if (verifying && !ask && !calmVerify) return (
    <button type="button" data-needs-row={rowKey} {...taskOpenAttr} onClick={() => openTask(todo.id)} className="flex min-w-0 items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-sm hover:bg-hover">
      <StatusMark state="needs_you" />
      <span className="min-w-0 flex-1 truncate">{todo.title}</span>
      <span className="shrink-0 text-xs text-ink-2">{t(todo.supervision?.acceptance_recheck ? "assistant-brief.recheck_waiting" : "assistant-tasks.review_user_check")}</span>
    </button>
  );
  // Both structured decisions and older review-only decisions have the same deferral controls.
  if (isDecision(todo))
    return (
      <>{agentCards}
        <Suspense fallback={<div data-needs-row={rowKey} {...taskOpenAttr} className="truncate rounded-control bg-field px-3 py-2.5 text-label text-ink-2">{todo.title}</div>}>
          <NeedsYouPart key={todo.id + (item.todo.supervision?.reviews?.at(-1)?.at || todo.decision_review?.review_at || ask?.asked_at)} rowKey={rowKey} hideTitle={nested && !(step && hasOptions)} decision={item.todo} onOpenChat={onOpenChat} aside={tray} collapsible={collapsible} />
        </Suspense>
      </>
    );
  if (ask)
    return (
      <Suspense fallback={<div data-needs-row={rowKey} {...taskOpenAttr} className="truncate rounded-control bg-field px-3 py-2.5 text-label text-ink-2">{todo.title}</div>}>
        <NeedsYouPart key={todo.id + ask.asked_at} rowKey={rowKey} hideTitle={nested} accept={todo} ask={ask} countsOpenAttr={taskOpenAttr} />
      </Suspense>
    );
  if (reviewState(todo) === "user_check") return <VerifyPassRow todo={todo} rowKey={rowKey} countsOpenAttr={taskOpenAttr} />;
  if (status === "failed")
    return (
      <Suspense fallback={<div data-needs-row={item.key} {...taskOpenAttr} className="truncate rounded-control bg-danger-wash px-3 py-2 text-sm">{todo.title}</div>}>
        <NeedsYouPart rowKey={item.key} failed={todo} hideTitle={nested && !step} countsOpenAttr={taskOpenAttr} />
      </Suspense>
    );
  return (
    <>{agentCards}
      <Suspense fallback={<div data-needs-row={rowKey} {...taskOpenAttr} className={cx("truncate rounded-control px-3 py-2 text-sm", item.status === "failed" ? "bg-danger-wash" : "bg-field")}>{item.todo.title}</div>}>
        <NeedsYouPart task={todo} status={status} delivery={delivery ? item.todo : undefined} rowKey={rowKey} hideTitle={nested && !(step && status === "interrupted")} countsOpenAttr={taskOpenAttr} onOpenChat={onOpenChat} aside={tray} collapsible={collapsible} />
      </Suspense>
    </>
  );
}

/** The buttons under a Needs you task row's words (Continue; Retry and Remove), lined up with them. */
export const ROW_ACTIONS = "flex items-center gap-4 pl-6 text-tree-row";

/** A task's state for other views (the side panel's header). */
export function useTaskState(todo?: Todo): (TaskNow & { failure?: string }) | undefined {
  const now = useTaskNow(todo);
  const plans = useFeed((s) => s.plans);
  if (!todo || !now) return undefined;
  return { ...now, failure: now.status === "failed" ? startFailure(todo, plans) : undefined };
}

// ── above the composer: the dock and the tasks' questions (tests only; the chat draws AssistantActionBar) ──

/** The oldest question the conversation's tasks' agents ask, under its task's name ("N more"). */
function questionsIn(s: State, conversation: string) {
  const out: { todo: Todo; ix: Interaction }[] = [];
  const keys = new Set<string>();
  for (const t of s.todos) {
    if (!taskInConversation(t, conversation) || t.done_at) continue;
    const mine = (t.agents ?? []).filter((a) => !a.released_at).map((a) => `${a.machine_id}/${a.session_id}`);
    mine.forEach((k) => keys.add(k));
    for (const ix of s.interactions) if (mine.includes(`${ix.machine_id}/${ix.session_id}`)) out.push({ todo: t, ix });
  }
  // just answered here: shown answered for a moment above the next one
  const done = Object.values(s.answered).filter((a) => keys.has(`${a.ix.machine_id}/${a.ix.session_id}`));
  return { asks: out.sort((a, b) => byTime(a.ix.created_at, b.ix.created_at)), answered: done };
}

export const TaskQuestions = memo(function TaskQuestions({ conversation }: { conversation: string }) {
  // a card for another agent coming or going leaves these rows as they were: no render
  const asks = useStoreRows((s) => questionsIn(s, conversation).asks);
  const answered = useStoreRows((s) => questionsIn(s, conversation).answered);
  const first = asks[0];
  if (!first && !answered.length) return null;
  return (
    <div className="flex flex-col gap-1">
      {answered.length > 0 && <AnsweredSummary answered={answered} />}
      {first && (
        <>
          <div className="flex items-center gap-1.5 px-1 text-label font-semibold text-status-needs-ink">
            <Icon name="hand" size={13} />
            <span className="truncate">{first.todo.title}</span>
            <span className="flex-1" />
            {asks.length > 1 && <span className="shrink-0">{t("assistant-tasks.more_asks", { count: asks.length - 1 })}</span>}
          </div>
          <InteractionCard ix={first.ix} />
        </>
      )}
    </div>
  );
});

/** The dock: "All N" held at its left edge (it does not scroll), then a pill for each task going on (waiting first) and,
 * in the main conversation, each agent going on that no task stands for (#1113), scrolling on their own (iOS TaskDock). */
// Failed, done and stopped tasks are not in the dock.
const DOCK_RANK: Partial<Record<TodoStatus, number>> = { needs_you: 0, interrupted: 0, usage_limit: 0, working: 1, waiting: 1, queued: 1, not_started: 1, unread: 2 };

/** The dock's task pills, waiting first: each task going on, its status and what it waits on (#3463). */
function dockTasksIn(s: State, conversation: string, plans: Record<string, TaskPlan>, deferred: Record<string, boolean>, manager?: string): { t: Todo; st: TodoStatus; ask?: string; limit?: string; supervisorLabel?: string }[] {
  const interactions = manager ? s.interactions.filter((ix) => sameManager(ix.manager, manager)) : s.interactions;
  const lookup = answeredLookup(taskSessionLookup(s), interactions, s.answered, deferred);
  return s.todos
    .filter((t) => taskInConversation(t, conversation) && (!manager || sameManager(t.manager, manager)))
    .map((t) => ({ t, st: statusOf(t, lookup, plans) }))
    // a to-do nobody dispatched is not going on (#7552)
    .filter((x) => DOCK_RANK[x.st] !== undefined && (x.st !== "not_started" || beingStarted(x.t, plans)))
    .sort((a, b) => DOCK_RANK[a.st]! - DOCK_RANK[b.st]! || byTime(b.t.created_at, a.t.created_at))
    .map(({ t: todo, st }) => {
      const lead = mostUrgentAgent(todo, lookup)?.session;
      return {
        t: todo,
        st,
        supervisorLabel: todoSupervisorLabel(todo, st, lookup),
        ask: st === "needs_you" ? taskAsk(taskInteraction(todo, interactions, lead)) : undefined,
        limit: todo.wait != null ? waitSummary(todo.wait) : st === "usage_limit" ? (usageLimitLabel(lead) ?? t("lib-usage-limit.short")) : undefined,
      };
    });
}

export const TaskDock = memo(function TaskDock({ conversation }: { conversation: string }) {
  const manager = useShownManager();
  const plans = useFeed((s) => s.plans);
  const [menuFor, setMenuFor] = useState<{ todo: Todo; el: HTMLElement } | null>(null);
  const main = useStore((s) => s.assistant?.main);
  const pillsRow = useSidewaysRow();
  // rows of strings and the store's own objects: a push about an agent or a card none of them shows draws nothing
  const agents = useStoreRows<DockAgent>((s) => dockAgents(
    answeredSessions(
      Object.values(s.sessions).flat().filter((row) => sameManager(row.manager, manager)),
      s.interactions.filter((ix) => sameManager(ix.manager, manager)),
      s.answered,
    ),
    s.todos.filter((t) => sameManager(t.manager, manager)),
    conversation,
    s.assistant?.main,
  ));
  const deferred = useFeed((s) => s.later);
  const going = useStoreRows((s) => dockTasksIn(s, conversation, plans, deferred, manager));
  const mine = useStore((s) => s.todos.filter((t) => taskInConversation(t, conversation) && sameManager(t.manager, manager)).length);
  if (mine === 0 && agents.length === 0) return null;
  const capsule = DOCK_CAPSULE;
  const pill = cx(capsule, "max-w-[240px] gap-2 font-semibold");
  return (
    // Top-aligned, so a scrollbar an engine still draws under the pills cannot push "All" down from them (#1381).
    <div className="flex min-w-0 items-start gap-2" data-testid="task-dock">
      {mine > 0 && <button
        type="button"
        data-testid="task-dock-board"
        onClick={() => navigate({ name: "todos", view: "list", ...(main !== conversation && { conversation, manager }) })}
        className={cx(capsule, "bg-field font-medium text-ink-2 hover:bg-hover")}
      >
        {t("assistant-tasks.all_tasks")}
      </button>}
      {(going.length > 0 || agents.length > 0) && (
        // The scroller pads by the focus ring's width and takes it back, so the ring is not clipped and the row
        // stays a pill high.
        <div ref={pillsRow} className="scrollbar-none -my-1 flex min-w-0 flex-1 items-center gap-2 overflow-x-auto py-1">
          {going.map(({ t: todo, st, ask, limit, supervisorLabel }) => {
            // a waiting task says what it waits on when hovered or read out (#3463)
            const label = ask ? t("assistant-tasks.dock_task_asks", { title: todo.title, ask }) : limit ? `${todo.title} · ${limit}` : undefined;
            return (
            <button
              key={todo.id}
              type="button"
              title={label}
              aria-label={label}
              onClick={() => openTask(todo.id)}
              onContextMenu={(e) => {
                if (!isRemovable(st)) return;
                e.preventDefault();
                setMenuFor({ todo, el: e.currentTarget });
              }}
              className={cx(pill, st === "needs_you" ? "bg-field text-status-needs-ink" : st === "interrupted" ? "bg-field text-attention" : "bg-field text-ink hover:bg-hover")}
            >
              <TaskMark status={st} size={8} starting />
              <span className="truncate">{todo.title}</span>
              {st === "needs_you" && <span className="shrink-0">{stateName("needs_you")}</span>}
              {supervisorLabel && <span className="shrink-0">{supervisorLabel}</span>}
              {st === "interrupted" && <span className="shrink-0">{stateName("interrupted")}</span>}
              {st === "usage_limit" && <span className="shrink-0">{t("lib-usage-limit.short")}</span>}
            </button>
            );
          })}
          {agents.map(({ session: s, state }) => (
            <button
              key={`${s.machine_id}/${s.session_id}`}
              type="button"
              aria-label={t("assistant-tasks.dock_agent", { title: sessionTitle(s), state: stateName(state === "needs_you" ? "needs_you" : "working") })}
              onClick={() => openAgent(s.machine_id, s.session_id)}
              className={cx(pill, state === "needs_you" ? "bg-field text-status-needs-ink" : "bg-field text-ink hover:bg-hover")}
            >
              <StatusMark state={state} />
              <Icon name="agent" size={13} className={cx("shrink-0", state !== "needs_you" && "text-ink-2")} />
              <span className="truncate">{sessionTitle(s)}</span>
              {state === "needs_you" && <span className="shrink-0">{stateName("needs_you")}</span>}
            </button>
          ))}
        </div>
      )}
      {menuFor && (
        <Menu
          anchor={menuFor.el}
          side="top"
          onClose={() => setMenuFor(null)}
          items={[{ key: "remove", label: t("assistant-tasks.remove_ellipsis"), icon: "trash", danger: true, onSelect: () => removeTaskNow(menuFor.todo) }]}
        />
      )}
    </div>
  );
});
