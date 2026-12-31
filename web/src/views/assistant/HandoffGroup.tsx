// Collapsible summary card and consecutive-run batching for multi-task hand-offs (#17766), and the card of one hand-off.
// Loaded with task feed entries, keeping the cards, the grouping and their copy off the cold first screen.
//
// The card an Agent the conversation handed work to is drawn as (#5096): cindy's SessionHandoffCard in Persona's tokens.
// One card per Agent a dispatch started or a task took over, in the chat where it happened; a click opens that Agent's
// own page (lib/handoff.ts), never a panel. Before its Agent is up the card stands for the task: starting, or why it
// did not start, in plain words (lib/start-failure.ts; the task's Needs you row has Retry and Remove). It is the task's
// only card in the chat (#8237): a turn the model service cut off shows on it too, in place, with why.
import { Fragment, lazy, memo, Suspense, useContext, useEffect, useId, useMemo, useState } from "react";
import { feedItemManager, field, hasDeferredPlanTasks, itemPlan, plannedTaskItem, useFeed, type FeedItem, type PlanTask, type TaskPlan } from "../../lib/feed";
import { failedToStart, interruption, isCancelled, isSupersededFailedStart, type Todo, TODO_STATUS_INFO, type TodoAgent, todoStatus, todoStatusLabel } from "../../lib/todos";
import { supersededFailedStarts, supersededFailedStartTargets, workTitleKey, type SupersededTarget } from "../../lib/todo-triage";
import { stateOf, when } from "../../lib/format";
import { collaborationAgentName, isMarked, markId, providerAgent, sessionAgent } from "../../lib/agent-kind";
import { executionMachineId, machineWithHub } from "../../lib/mesh";
import { avatarParts, CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import type { CodingAgentAvatarSession } from "../../lib/coding-agent-avatar";
import { stateCount, stateName, type StateName, waitName } from "../../lib/state-labels";
import { conversationManager, defaultManager, routedConversationManager, sameManager, useShownManager } from "../../lib/manager-choice";
import { isLegacyCodexRouteFeed } from "../../lib/compatibility";
import { taskPlacementWait } from "../../lib/start-retry";
import { ensureTodo, type State, taskSessionLookup, useStore } from "../../lib/store";
import type { MissingTodoSync } from "../../lib/handoff-todo-sync";
import { missingTodoState } from "../../lib/handoff-todo-missing";
import { useStoreRows } from "../../lib/store-rows";
import { lookUpTodo } from "../../lib/todo-lookup";
import { cx, useNow } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { openAgent, openTask } from "../../lib/handoff";
import { roleMention } from "../../lib/collaboration-role-reads";
import { useCollaborationRole } from "../../lib/use-collaboration-role";
import { startFailureCardLine } from "../../lib/start-failure";
import type { AgentPhase } from "../../lib/agent-view-wire";
import { PHONE, useMedia } from "../../lib/viewport";
import type { Session, StatusMarkState } from "../../lib/types";
import { StatusMark } from "../../ui/StatusMark";
import { ROLE_ACTIVITY_CHIP, ROLE_ACTIVITY_ROW, ROLE_ACTIVITY_SURFACE, RoleActivityContent } from "../chat/CollaborationHeader";
import { t } from "../../i18n";
import {
  HANDOFF_COLLAPSE_MIN,
  HandoffFrame,
  HandoffGroupStateContext,
  isMainHandover,
  planTaskRun,
  planTaskTodo,
  whyNotStarted,
  type Handoff,
  type HandoffWake,
} from "./Handoff";

// The role-pipeline launch receipt loads only when collaboration_roles is on and the task has a role_pipeline.
const LazyPipelineLaunchReceipt = lazy(() => import("./PipelineLaunchReceipt"));

/** cindy's short id: the first 8 and last 4 characters ("83639512…7ed0"). The Assistant's chat keeps ids out of
 *  sight (super rule 4); kept exported for callers and tests. */
export function shortSessionId(id: string): string {
  return id.length <= 13 ? id : `${id.slice(0, 8)}…${id.slice(-4)}`;
}

/** The Agent's session as the store has it now, including open-task rows paged outside sessionSummaries. */
export function sessionIn(s: State, mid: string, sid: string): Session | undefined {
  return taskSessionLookup(s)(mid, sid);
}

/** "last active 3 minutes ago", from the Agent's latest step or update; undefined without either. `compact`: a phone's
 *  narrow card, where the time alone follows the history mark ("3 min. ago"). */
export function lastActive(session: Pick<Session, "activity_at" | "updated_at"> | undefined, now = Date.now(), compact = false): string | undefined {
  const at = session?.activity_at || session?.updated_at;
  const ts = at ? Date.parse(at) : NaN;
  if (!Number.isFinite(ts)) return undefined;
  if (compact) return when(at, now) || undefined;
  if (now - ts < 45_000) return t("assistant-tasks.handoff_active_now");
  const words = when(at, now);
  return words ? t("assistant-tasks.handoff_last_active", { when: words }) : undefined;
}

/** What the Agent on an earlier plan's card is doing on the task (#11854): done once the task closed or let the Agent go,
 *  as what it does since is another task's. A summary row with no `agents` cannot say it is still on the task. */
export function earlierAgentState(todo: Todo | undefined, mid: string, sid: string, session: Session | undefined): AgentPhase {
  const live = session && stateOf(session);
  const onTask = !todo?.done_at && todo?.agents?.some((a) => a.machine_id === mid && a.session_id === sid && !a.released_at);
  return onTask && (live === "working" || live === "needs_you") ? live : "done";
}

/** Presentation for a narrow Core Task summary row when its live Agent session is not in memory yet. */
function narrowPhaseLook(todo: Todo): { mark: StatusMarkState; word: string; wordState: string; tone?: string; since?: string } | undefined {
  if (todo.phase === undefined) return undefined;
  if (failedToStart(todo)) {
    return { mark: "error", word: stateName("failed"), wordState: "failed", tone: "font-medium text-red", since: todo.idle?.since };
  }
  switch (todo.phase) {
    case "working": {
      if (todo.working?.reason === "starting") return undefined;
      if (todo.working?.reason === "reviewing") {
        return { mark: "working", word: todoStatusLabel(todo, "follow_up"), wordState: "working", since: todo.working.since };
      }
      if (todo.working?.reason === "background") {
        return { mark: "working", word: stateName("waiting"), wordState: "working", since: todo.working.since };
      }
      return { mark: "working", word: stateName("working"), wordState: "working", since: todo.working?.since };
    }
    case "needs_you":
      return { mark: "needs_you", word: stateName("needs_you"), wordState: "needs_you", tone: "font-medium text-status-needs-ink" };
    case "pending_review":
      return { mark: "needs_you", word: todoStatusLabel(todo, "follow_up"), wordState: "needs_you", tone: "font-medium text-status-needs-ink" };
    case "waiting":
      return { mark: "idle", word: todoStatusLabel(todo, todoStatus(todo)), wordState: "waiting" };
    case "idle": {
      const r = todo.idle?.reason;
      if (!r || r === "not_started") return undefined;
      if (r === "queued") return { mark: "idle", word: stateName("queued"), wordState: "queued", since: todo.idle?.since };
      if (r === "start_failed") return { mark: "error", word: stateName("failed"), wordState: "error", tone: "font-medium text-red", since: todo.idle?.since };
      const st = todoStatus(todo);
      const stateKey: StateName = st === "unread" ? "unread" : r === "computer_offline" ? "offline" : "idle";
      return { mark: st === "unread" ? "unread" : r === "computer_offline" ? "offline" : "idle", word: stateName(stateKey), wordState: stateKey, since: todo.idle?.since };
    }
    default:
      return undefined;
  }
}

/** `row`: one row of a hand-off group's card (HandoffGroup.tsx), no card of its own, its open arrow on hover. */
export function HandoffCard({ handoff, row, carriedOver }: { handoff: Handoff; row?: boolean; carriedOver?: boolean }) {
  const { mid, sid, todo, failure, wake } = handoff;
  const agent = mid && sid ? { mid, sid } : undefined;
  const session = useStore((s) => (agent ? sessionIn(s, agent.mid, agent.sid) : undefined));
  const todoItem = useStore((s) => (todo ? s.todos.find((x) => x.id === todo) : undefined));
  const missingTodoId = todoItem || handoff.ended ? undefined : handoff.missingTodoId;
  const todoWriteSeq = handoff.todoWriteSeq;
  useEffect(() => {
    if (missingTodoId) void ensureTodo(missingTodoId, todoWriteSeq);
  }, [missingTodoId, todoWriteSeq]);
  const shown = useShownManager();
  const manager = handoff.manager ?? todoItem?.manager ?? session?.manager ?? shown;
  const rolesEnabled = useStore((s) => s.assistant?.collaboration_roles === true && sameManager(s.assistant.manager, manager));
  const machines = useStore((s) => s.machines);
  const covered = !agent && Boolean(handoff.covered || (todoItem && isSupersededFailedStart(todoItem)));
  const coveredTargetId = covered ? (handoff.coveredTodoId || todoItem?.view?.line?.args?.todo_id?.trim() || undefined) : undefined;
  const coveredFallbackTitle = useStore((s) =>
    covered && coveredTargetId && !handoff.coveredTodoTitle && !todoItem?.view?.line?.args?.todo_title
      ? s.todos.find((x) => x.id === coveredTargetId)?.title
      : undefined,
  );
  const coveredTargetTitle = covered
    ? (handoff.coveredTodoTitle || todoItem?.view?.line?.args?.todo_title?.trim() || coveredFallbackTitle?.trim() || undefined)
    : undefined;
  // the running plan's card has the to-do's result, pipeline and trouble; an earlier plan's only how its own Agent is
  const superseded = Boolean(agent && handoff.superseded);
  const result = superseded ? undefined : todoItem?.result_report;
  const closed = Boolean(todoItem?.done_at);
  const linkedAgent = agent ? todoItem?.agents?.find((a) => a.machine_id === agent.mid && a.session_id === agent.sid) : undefined;
  useNow(60_000, Boolean(agent)); // "last active" moves on by the minute
  // the task's own words lead (P6 N1, the owner 2026-12-06): the Agent's session title, often a branch-like code
  // name, is in the row's tooltip and on the Agent's page
  const agentTitle = session?.title?.trim() || handoff.agentTitle?.trim() || "";
  const title = handoff.title?.trim() || agentTitle || t("assistant-tasks.task_fallback");
  const launcherKind = handoff.launcher && markId(handoff.launcher);
  const knownKind = handoff.agentKind && handoff.agentKind !== "unknown" ? handoff.agentKind
    : launcherKind && (isMarked(launcherKind) || launcherKind === "omp") ? launcherKind : undefined;
  const runningAgent = session && sessionAgent(session);
  const hasRunningAgent = runningAgent && (runningAgent.agent || runningAgent.label || !knownKind);
  const recordedEngine = hasRunningAgent ? runningAgent.agent : knownKind && providerAgent(knownKind, handoff.launcher);
  const role = useCollaborationRole(rolesEnabled && Boolean(handoff.preset), {
    handle: handoff.preset, presetDisplayName: handoff.presetDisplayName, engine: recordedEngine,
  }, manager);
  const engine = rolesEnabled ? role.engine : recordedEngine;
  const executionAgent = hasRunningAgent || engine ? collaborationAgentName(engine ?? "", runningAgent?.label) : undefined;
  const targetAgent = recordedEngine ?? engine ?? "";
  const avatarSession = session ?? { agent: targetAgent, launcher: handoff.launcher };
  const parts = avatarParts.useModule();
  const avatarIdentity = parts?.resolveCodingAgentAvatar(avatarSession);
  const avatarAgent = sessionAgent(avatarSession);
  const hasBrandMark = Boolean(avatarIdentity ? avatarIdentity.mark : isMarked(markId(avatarAgent.agent, avatarAgent.label)));
  const roleChip = rolesEnabled && role.name ? roleMention(role.name) : undefined;
  const binding = carriedOver || covered ? "" : hasBrandMark && roleChip ? roleChip : [roleChip, executionAgent].filter(Boolean).join(" · ");
  // With a brand avatar the chip shrinks to @role; keep the omitted Agent brand name in the accessible text.
  const srOnlyAgent = !carriedOver && !covered && hasBrandMark && roleChip && executionAgent ? executionAgent : undefined;
  const interactive = Boolean(agent || (covered ? (coveredTargetId || todo) : todo));
  // the chip says only where the Agent came from (P6 N2, the owner 2026-12-06): it was running already, or it carries
  // on a task. New, Started and Resumed said what the state column says, so they are gone. Only while the task is open,
  // and "running already" only beside its Agent: on a closed or deleted task it read as the task's state.
  const fromBefore = (wake === "active" && agent) || wake === "continuation";
  const badge = !carriedOver && !covered && !closed && !handoff.ended && fromBefore ? t(`assistant-tasks.handoff_wake_${wake}`) : undefined;
  const hasRolePipeline = Boolean(rolesEnabled && !superseded && todoItem?.role_pipeline);
  const open = () => {
    if (hasRolePipeline && todo) openTask(todo);
    else if (agent) openAgent(agent.mid, agent.sid);
    else if (covered && coveredTargetId) openTask(coveredTargetId);
    else if (todo) openTask(todo);
  };
  const state = agent && superseded ? earlierAgentState(todoItem, agent.mid, agent.sid, session) : session ? stateOf(session) : undefined;
  const reason = todoItem?.view?.reason;
  const queued = reason === "queued";
  const placement = handoff.placementWait;
  // a turn the model service cut off, while the task is open: the card says so with why (the row in Needs you continues it)
  const cut = !closed && !superseded ? interruption(session) : undefined;
  const phone = useMedia(PHONE);
  const narrowPhase = !session && todoItem ? narrowPhaseLook(todoItem) : undefined;
  const fallbackAt = (session || closed || linkedAgent?.released_at || narrowPhase)
    ? [todoItem?.done_at, linkedAgent?.released_at, narrowPhase?.since, todoItem?.updated_at, linkedAgent?.linked_at]
      .find((ts): ts is string => Boolean(ts && Number.isFinite(Date.parse(ts))))
    : undefined;
  // an earlier plan's Agent was last on this task when the task let it go
  const letGo = superseded ? linkedAgent?.released_at : undefined;
  const active = lastActive(letGo ? { updated_at: letGo } : session, Date.now(), phone) ?? (fallbackAt ? lastActive({ updated_at: fallbackAt }, Date.now(), phone) : undefined);
  // A progress row (P6 Q3, the owner 2026-12-06): the state's mark, the title, a second line saying when it last moved
  // or what holds it, the state word in a right-hand column and a fixed end slot (task-cards.md §3.2, D1)
  const doneMark = <StatusMark state="done" size="sm" label={false} />;
  const quietMark = <StatusMark state="idle" size="sm" label={false} />;
  const errorMark = <StatusMark state="error" size="sm" label={false} />;
  let mark = quietMark;
  let word: string | undefined;
  let wordState: string | undefined;
  let wordTone = "text-ink-2";
  let sub: React.ReactNode = null;
  // The same detail sub shows, as text, so the card's accessible name carries it too (failure, interruption, wait, placement).
  let detail: string | undefined;
  let finished = false;
  if (carriedOver) {
    word = todoItem && handoff.taskStatus ? todoStatusLabel(todoItem, handoff.taskStatus) : handoff.ended ? t("assistant-tasks.handoff_gone") : undefined;
    wordState = handoff.taskStatus;
  } else if (agent) {
    if (cut) {
      mark = errorMark;
      word = TODO_STATUS_INFO.interrupted.label;
      wordTone = "font-medium text-red";
      detail = cut.reason;
      sub = <span data-handoff-interrupted className="min-w-0 truncate text-label text-red">{cut.reason}</span>;
    } else if (closed && todoItem && !superseded) {
      // a closed task says how it closed (Accepted, Cancelled…), as its row in the task list does, whatever its Agent does now
      mark = doneMark;
      word = todoStatusLabel(todoItem, "done");
      wordState = "done";
      finished = true;
    } else if (state) {
      mark = <StatusMark state={state} size="sm" label={false} />;
      word = stateName(state);
      wordState = state;
      if (state === "needs_you") wordTone = "font-medium text-status-needs-ink";
    } else if (narrowPhase) {
      mark = <StatusMark state={narrowPhase.mark} size="sm" label={false} />;
      word = narrowPhase.word;
      wordState = narrowPhase.wordState;
      if (narrowPhase.tone) wordTone = narrowPhase.tone;
    } else {
      // linked, its session not in yet: the state column says what the "Started" chip used to (D1, "Starting")
      word = t("assistant-tasks.starting_agent");
      wordState = "starting";
    }
  } else if (covered) {
    const titleKey = workTitleKey(title);
    const sameCoveredTitle = Boolean(coveredTargetTitle && titleKey && workTitleKey(coveredTargetTitle) === titleKey);
    detail = handoff.skipped && !coveredTargetId && !coveredTargetTitle
      ? t("assistant-tasks.handoff_skipped")
      : coveredTargetTitle
        ? sameCoveredTitle
          ? t("assistant-tasks.handoff_covered_retry")
          : t("assistant-tasks.handoff_covered_by", { title: coveredTargetTitle })
        : t("assistant-tasks.handoff_covered");
    sub = <span data-handoff-state="covered" className="min-w-0 truncate text-label text-ink-2">{detail}</span>;
    mark = quietMark;
    word = handoff.skipped ? t("assistant-tasks.handoff_skipped") : t("assistant-tasks.handoff_covered_status");
    wordState = "idle";
  } else if (failure) {
    mark = errorMark;
    word = stateName("failed");
    wordState = "failed";
    wordTone = "font-medium text-red";
    detail = startFailureCardLine(failure, interactive);
    sub = <span data-handoff-failure className="min-w-0 break-words text-label text-red">{detail}</span>;
  } else if (todoItem && failedToStart(todoItem)) {
    mark = errorMark;
    word = stateName("failed");
    wordState = "failed";
    wordTone = "font-medium text-red";
  } else if (handoff.ended) {
    // Narrow Core task summaries omit `agents`; a closed summary row without an attached agent in memory must not claim
    // "Closed before an Agent started" when the task completed normally — show its closed outcome instead.
    if (todoItem && todoItem.phase !== undefined && todoItem.agents === undefined) {
      mark = doneMark;
      word = todoStatusLabel(todoItem, "done");
      wordState = "done";
      finished = true;
    } else {
      detail = todo ? t("assistant-tasks.handoff_closed") : t("assistant-tasks.handoff_gone");
      sub = <span className="min-w-0 truncate text-label text-ink-3">{detail}</span>;
    }
  } else if (handoff.checking) {
    // its own read is on the way: no claim yet
  } else if (handoff.waitingPrerequisites) {
    word = waitName("prerequisite");
    wordState = "waiting_prerequisites";
    detail = handoff.waitingPrerequisiteLine;
    sub = handoff.waitingPrerequisiteLine ? (
      <span data-handoff-prerequisites title={handoff.waitingPrerequisiteTitles} className="min-w-0 truncate text-label text-ink-2">
        {handoff.waitingPrerequisiteLine}
      </span>
    ) : null;
  // A completed prerequisite stays on the plan after the task has started working.
  } else if (handoff.startingFromQueue && !placement && !narrowPhase) {
    word = t("assistant-tasks.starting_agent");
    wordState = "starting";
  } else if (queued || placement) {
    word = queued ? stateName("queued") : undefined;
    wordState = queued ? "queued" : undefined;
    detail = placement;
    sub = placement ? <span className="min-w-0 break-words text-label text-ink-2">{placement}</span> : null;
  } else if (narrowPhase) {
    mark = <StatusMark state={narrowPhase.mark} size="sm" label={false} />;
    word = narrowPhase.word;
    wordState = narrowPhase.wordState;
    if (narrowPhase.tone) wordTone = narrowPhase.tone;
  } else {
    word = reason === "rest" ? stateName("not_started") : t("assistant-tasks.starting_agent");
    wordState = reason === "rest" ? "not_started" : "starting";
  }
  const machineId = (session ? executionMachineId(session) : "") || mid || linkedAgent?.machine_id || handoff.plannedMachine || "";
  const machine = machineId ? machines.find((m) => m.id === machineId) : undefined;
  const deviceName = machineId ? machineWithHub(machineId, machines) : "";
  const deviceOffline = machine?.online === false;
  const timeText = agent ? (active ?? t("assistant-tasks.handoff_not_active")) : undefined;
  const showAvatar = !covered && !handoff.ended && Boolean(session || targetAgent || handoff.agentKind || handoff.launcher || handoff.preset);
  const statusState: StatusMarkState = cut || wordState === "failed" || wordState === "error" || wordState === "interrupted" ? "error"
    : wordState === "needs_you" ? "needs_you"
    : finished || wordState === "done" ? "done"
    : wordState === "starting" || wordState === "waiting_prerequisites" ? "working"
    : state === "needs_you" ? "needs_you"
    : state === "error" ? "error"
    : state === "done" ? "done"
    : state === "working" || wordState === "working" ? "working"
    : session?.status === "offline" ? "offline" : "idle";
  const avatarStatus = {
    state: statusState,
    ...(statusState === "working" && (wordState === "starting" || wordState === "waiting_prerequisites") ? { starting: true } : {}),
    ...(statusState === "done" ? { finished: true } : {}),
  };
  const markSlot = showAvatar ? (
    <span data-handoff-mark className={cx("relative flex size-7 shrink-0 items-center justify-center", !session && "opacity-75")}>
      <CodingAgentAvatar session={avatarSession} size={28} ring="surface" status={avatarStatus} machine={machine} decorative />
    </span>
  ) : (
    <span data-handoff-mark className="flex size-7 shrink-0 items-center justify-center">{mark}</span>
  );
  const rerouteFrom = handoff.rerouteFrom?.trim() || "";
  const rerouteTo = handoff.rerouteTo?.trim() || "";
  const rerouted = Boolean(!carriedOver && !covered && rerouteFrom && rerouteTo && rerouteFrom !== rerouteTo);
  const rerouteBadge = rerouted ? t("assistant-tasks.handoff_device_rerouted", { from: rerouteFrom }) : undefined;
  const rerouteReason = rerouted ? (handoff.rerouteReason?.trim() || undefined) : undefined;
  const deviceTooltip = [
    deviceName,
    rerouteReason ?? rerouteBadge,
    deviceOffline ? t("assistant-tasks.handoff_device_offline") : undefined,
  ].filter(Boolean).join(" · ");
  const deviceNode = deviceName ? (
    <span data-handoff-device data-handoff-device-offline={deviceOffline || undefined} data-handoff-device-rerouted={rerouted || undefined} title={deviceTooltip} className="inline-flex min-w-0 shrink items-center gap-1">
      <Icon name="monitor" size={12} stroke={2} className="shrink-0 text-ink-3" />
      <span className="min-w-0 truncate">{deviceName}</span>
      {rerouteBadge && (
        <>
          <span aria-hidden className="shrink-0 text-ink-3">·</span>
          <span data-handoff-reroute className="min-w-0 truncate text-ink-3">{rerouteBadge}</span>
        </>
      )}
      {deviceOffline && (
        <>
          <span aria-hidden className="shrink-0 text-ink-3">·</span>
          <span className="shrink-0 text-ink-3">{t("assistant-tasks.handoff_device_offline")}</span>
        </>
      )}
    </span>
  ) : null;
  const timeNode = timeText ? (
    <span data-handoff-time title={timeText} className="shrink-0 text-ink-3 tabular-nums max-[420px]:hidden">{timeText}</span>
  ) : null;
  const pipeline = hasRolePipeline ? todoItem?.role_pipeline : undefined;
  const body = (
    <RoleActivityContent title={title} mark={markSlot}
      badge={badge && <span data-handoff-wake={wake} className="shrink-0 rounded-chip bg-field px-1.5 py-px text-submeta font-medium whitespace-nowrap text-ink-2">{badge}</span>}
      chip={binding && (
        <>
          <span data-handoff-binding data-role-activity-binding={rolesEnabled || undefined} title={binding} className={cx(ROLE_ACTIVITY_CHIP, "shrink-0")}>{binding}</span>
          {srOnlyAgent && <span className="sr-only">{srOnlyAgent}</span>}
        </>
      )}
      meta={deviceName || timeText ? <>{deviceNode}{timeNode}</> : undefined}
      extra={(handoff.quotaNote || handoff.routeNote || hasRolePipeline || ((carriedOver || !result) && sub)) && (
        <>
          {handoff.quotaNote && <span className="break-words text-label text-ink-2">{handoff.quotaNote}</span>}
          {handoff.routeNote && (
            <span data-handoff-codex-route className="flex min-w-0 items-start gap-1 break-words text-label text-ink-3">
              <Icon name="info" size={12} className="mt-0.5 shrink-0" />
              <span>{handoff.routeNote}</span>
            </span>
          )}
          {hasRolePipeline && todoItem && (
            <Suspense fallback={null}>
              <LazyPipelineLaunchReceipt todo={todoItem} />
            </Suspense>
          )}
          {(carriedOver || !result) && sub}
        </>
      )}
      status={word && <span data-handoff-state={wordState} className={cx("max-w-[40%] shrink-0 truncate text-label", wordTone)}>{word}</span>}
      trailing={interactive && (
        <span data-handoff-slot className="flex size-5 shrink-0 items-center justify-center">
          <Icon name={finished ? "check" : "chevronRight"} size={14} stroke={2.2} className={finished ? "text-green" : "text-ink-3 transition-colors group-hover:text-ink"} />
        </span>
      )} />
  );
  // one row: in a group's card a hairline between rows (HandoffGroup.tsx); alone, the same row in a card of its own
  const look = cx(
    ROLE_ACTIVITY_ROW,
    !row && ROLE_ACTIVITY_SURFACE,
  );
  const data = {
    "data-handoff-card": agent ? `${agent.mid}/${agent.sid}` : todo ? `todo:${todo}` : handoff.key,
    "data-role-activity-card": rolesEnabled || undefined,
  };
  const hoverData = {
    title, agentTitle: agentTitle || undefined, roleName: carriedOver || covered ? undefined : roleChip,
    agentName: carriedOver || covered ? undefined : executionAgent, deviceName: deviceName || undefined, deviceOffline,
    rerouteFrom: rerouted ? rerouteFrom : undefined,
    rerouteReason,
    word, state: statusState, avatarStatus, session, avatar: showAvatar ? avatarSession : undefined, machine,
    cwd: session?.current_cwd || session?.cwd || linkedAgent?.cwd || handoff.plannedCwd || "",
    detail, pipeline, opensAgent: Boolean(agent && !hasRolePipeline), interactive,
  };
  return <HandoffFrame {...{ row, interactive, open, look, data, body, hoverData, result, todoItem }} />;
}

const SAME_HANDOFF_MS = 120_000;
export const TASK_LINE_SLACK_MS = 30_000;

/** A `task` feed item's wake; anything else (none, an older hub) is New. */
export function feedWake(wake: string | undefined): HandoffWake {
  return wake === "active" || wake === "resumed" ? wake : "created";
}

/** The Agents a card stands for (#11854). `until`: when a later plan took the to-do over; one linked from then on is not
 *  this card's. */
export function handoffAgents(agents: TodoAgent[], since?: string, fallback = true, slack = 0, until = Infinity): TodoAgent[] {
  const started = agents.filter((a) => !a.start_error);
  const at = (a: TodoAgent) => Date.parse(a.linked_at);
  const anchor = since ? Date.parse(since) : NaN;
  if (Number.isFinite(anchor) && started.every((a) => Number.isFinite(at(a)))) {
    const after = started.filter((a) => at(a) >= anchor - slack && at(a) < until);
    if (after.length > 0) {
      const first = Math.min(...after.map(at));
      return after.filter((a) => at(a) - first <= SAME_HANDOFF_MS);
    }
    if (!fallback) return [];
  }
  const time = (a: TodoAgent) => Date.parse(a.linked_at) || 0;
  const current = started.filter((a) => !a.released_at);
  if (current.length > 0) {
    const last = Math.max(...current.map(time));
    return current.filter((a) => last - time(a) <= SAME_HANDOFF_MS);
  }
  const released = (a: TodoAgent) => Date.parse(a.released_at ?? "") || time(a);
  const latest = started.reduce<TodoAgent | undefined>((best, a) => (!best || released(a) > released(best) ? a : best), undefined);
  return latest ? [latest] : [];
}

type HandoffPlan = Pick<Handoff, "key" | "title" | "preset" | "presetDisplayName" | "manager" | "agentKind" | "launcher" |
  "placementWait" | "quotaNote" | "waitingPrerequisites" | "waitingPrerequisiteLine" | "waitingPrerequisiteTitles" | "startingFromQueue" | "plannedMachine" | "plannedCwd" | "rerouteFrom" | "rerouteTo" | "rerouteReason"> & {
  error?: string;
  todoId?: string;
  todoWriteSeq?: number;
  /** Confirmed placement target from the started plan task, used when a narrow Core task summary has no linked agents yet. */
  placedAgent?: { mid: string; sid: string };
  /** Legacy-hub confirmation: an explicit refetch finished, and when this id was first seen. */
  legacyRefetchDone?: boolean;
  firstSeenAt?: number;
  /** The to-do's own read answered 404 (State.todoGone). */
  deleted?: boolean;
  /** Where the plan that carried this task's to-do on has its card, and when it took the to-do over. */
  successor?: "here" | "elsewhere" | "unseen";
  until?: number;
  coveredBy?: { id?: string; title?: string };
};

/** A task's cards: one per primary Agent the hand-off went to (excluding worker-spawned subagents), or one for the
 *  task while it has none: starting, why it did not start, covered by another task, or gone. */
export function taskHandoffs(todo: Todo | undefined, planned: HandoffPlan | undefined, wake: HandoffWake, plans: Record<string, TaskPlan>, sync: MissingTodoSync, since?: string, slack = 0): Handoff[] {
  // a task made of a running Agent, or resumed: its Agent may be linked before the line; one a plan started never is
  const linked = (todo?.agents ?? []).filter((agent) => agent.source !== "spawned");
  const { successor, until } = planned ?? {};
  // with no usable link time nothing tells the plans' Agents apart: the newest are the running plan's
  const undated = Boolean(successor) && linked.some((a) => !a.start_error && !Number.isFinite(Date.parse(a.linked_at)));
  // an unseen plan cannot say when it took over; taking over lets the earlier Agents go, so one still on the task is its
  const own = undated ? [] : handoffAgents(linked, since, wake === "active" || wake === "resumed", slack, until)
    .filter((a) => successor !== "unseen" || a.released_at);
  // carried on out of this conversation, with no Agent of its own: the card stands for the task, as its newest Agent
  const shown = own.length === 0 && successor && successor !== "here" ? handoffAgents(linked) : own;
  const { preset, presetDisplayName, manager, agentKind, launcher } = planned ?? {};
  const reroute = planned?.rerouteFrom && planned?.rerouteTo && planned.rerouteFrom !== planned.rerouteTo
    ? { rerouteFrom: planned.rerouteFrom, rerouteTo: planned.rerouteTo, rerouteReason: planned.rerouteReason }
    : {};
  const placement = {
    ...(planned?.plannedMachine ? { plannedMachine: planned.plannedMachine, plannedCwd: planned.plannedCwd } : {}),
    ...reroute,
  };
  const placedAgent = !todo || todo.agents === undefined ? planned?.placedAgent : undefined;
  const superseded = successor && (own.length > 0 || placedAgent) ? true : undefined;
  if (todo && shown.length > 0) {
    return shown.map((a) => ({
      key: `${a.machine_id}/${a.session_id}`, title: todo.title, wake, mid: a.machine_id, sid: a.session_id,
      agentTitle: a.title, todo: todo.id, quotaNote: planned?.quotaNote, superseded,
      preset, presetDisplayName, manager, agentKind: a.agent || agentKind, launcher, ...placement,
    }));
  }
  // an earlier plan with no Agent of its own: the later plan's card in this conversation stands for the task
  if (successor === "here" && !placedAgent) return [];
  const viewSuperseded = Boolean(todo && isSupersededFailedStart(todo));
  if (viewSuperseded || planned?.coveredBy) {
    const targetId = todo?.view?.line?.args?.todo_id?.trim() || planned?.coveredBy?.id?.trim() || undefined;
    const targetTitle = todo?.view?.line?.args?.todo_title?.trim() || planned?.coveredBy?.title?.trim() || undefined;
    return [{
      key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
      title: todo?.title ?? planned?.title ?? "",
      wake: wake === "started" ? "created" : wake,
      todo: todo?.id,
      covered: true,
      coveredTodoId: targetId,
      coveredTodoTitle: targetTitle,
    }];
  }
  // an Agent an earlier plan failed to start says nothing about this plan's
  const from = wake === "started" || wake === "continuation" ? Date.parse(since ?? "") : NaN;
  const earlier = (a: TodoAgent) => Boolean(a.start_error) && Date.parse(a.linked_at) < from;
  const mine = todo?.agents?.some(earlier) ? { ...todo, agents: todo.agents.filter((a) => !earlier(a)) } : todo;
  const failure = ((mine ? whyNotStarted(mine, plans) : undefined) ?? planned?.error)?.trim();
  if (!failure && planned && placedAgent) {
    const { mid, sid } = placedAgent;
    return [{
      key: `${mid}/${sid}`,
      title: todo?.title ?? planned.title,
      wake,
      mid,
      sid,
      todo: todo?.id ?? planned.todoId,
      quotaNote: planned.quotaNote,
      superseded,
      preset, presetDisplayName, manager, agentKind, launcher, ...placement,
    }];
  }
  const firstSeenElapsed = planned?.firstSeenAt ? Date.now() - planned.firstSeenAt : 0;
  const cardAt = since ? Date.parse(since) : NaN;
  const legacyElapsed = Number.isFinite(cardAt) ? Math.max(firstSeenElapsed, Date.now() - cardAt) : firstSeenElapsed;
  const missing = !todo && planned?.todoId ? missingTodoState({
    todoId: planned.todoId,
    entryWriteSeq: planned.todoWriteSeq,
    placementWait: planned?.placementWait,
    sync: {
      ...sync,
      legacyRefetchDone: planned.legacyRefetchDone,
      legacyElapsedMs: legacyElapsed,
    },
  }) : undefined;
  // a caught-up list without the row does not prove it gone: the list keeps only the newest closed to-dos. The row's
  // own read does (lib/todo-lookup.ts): it brings a closed row in, or answers 404 for a deleted one.
  const deleted = !todo && Boolean(planned?.deleted);
  const checking = !todo && !deleted && !failure && missing === "gone";
  const failed = Boolean(failure) || Boolean(todo && failedToStart(todo));
  const ended = !failed && (todo ? Boolean(todo.done_at) : deleted);
  const waitingPrerequisites = !ended && !failed && Boolean(planned?.waitingPrerequisites);
  return [{
    key: todo ? `todo:${todo.id}` : (planned?.key ?? "task"),
    title: todo?.title ?? planned?.title ?? "",
    wake: wake === "started" ? "created" : wake,
    todo: todo?.id,
    preset, presetDisplayName, manager, agentKind, launcher, ...placement,
    failure: failure || undefined,
    ended: ended || undefined,
    checking: checking || undefined,
    missingTodoId: !todo ? planned?.todoId : undefined,
    todoWriteSeq: planned?.todoWriteSeq,
    placementWait: !ended && !failure ? planned?.placementWait : undefined,
    quotaNote: failure ? undefined : planned?.quotaNote,
    waitingPrerequisites: waitingPrerequisites || undefined,
    waitingPrerequisiteLine: waitingPrerequisites ? planned?.waitingPrerequisiteLine : undefined,
    waitingPrerequisiteTitles: waitingPrerequisites ? planned?.waitingPrerequisiteTitles : undefined,
    startingFromQueue: !ended && !failure && !waitingPrerequisites && planned?.startingFromQueue ? true : undefined,
  }];
}

const HANDOFF_PREREQ_INLINE_LIMIT = 3;
const PREREQ_QUEUE_KEYS = new Set(["todo_blockers", "request_prerequisites"]);

function todoSync(state: State): MissingTodoSync {
  return {
    loaded: state.todosLoaded,
    syncedWriteSeq: state.todoWriteSeq,
    refreshPending: state.todoRefreshing,
  };
}

function legacyRefetch(state: State, id: string | undefined) {
  const firstSeenAt = id ? state.todoFirstSeen[id] : undefined;
  return {
    legacyRefetchDone: Boolean(id && state.todoRefetchDone[id]),
    firstSeenAt,
    deleted: Boolean(id && state.todoGone[id]),
  };
}

function legacyElapsed(firstSeenAt: number | undefined, cardAt: string | undefined): number {
  const first = firstSeenAt ? Date.now() - firstSeenAt : 0;
  const parsed = cardAt ? Date.parse(cardAt) : NaN;
  return Number.isFinite(parsed) ? Math.max(first, Date.now() - parsed) : first;
}

interface HandoffPrerequisiteState {
  hadPrerequisites: boolean;
  waiting: boolean;
  line?: string;
  tooltip?: string;
}

function cleanPrerequisiteTitle(raw: string | undefined, id?: string): string | undefined {
  const text = raw?.replace(/\s+/g, " ").trim();
  if (!text) return undefined;
  if (id && text === id) return undefined;
  return text;
}

function formatPrerequisiteTitles(titles: readonly string[]): { line?: string; tooltip?: string } {
  if (titles.length === 0) return {};
  const sep = t("assistant-tasks.list_separator");
  const tooltip = titles.join(sep);
  if (titles.length <= HANDOFF_PREREQ_INLINE_LIMIT) {
    return { line: t("assistant-tasks.multi_handoff_waiting_for", { titles: tooltip }), tooltip };
  }
  const shown = titles.slice(0, HANDOFF_PREREQ_INLINE_LIMIT - 1).join(sep);
  const more = titles.length - (HANDOFF_PREREQ_INLINE_LIMIT - 1);
  return { line: t("assistant-tasks.multi_handoff_waiting_for_more", { titles: shown, count: more }), tooltip };
}

function isTodoCompletedForPrerequisite(dep: Todo): boolean {
  return Boolean(dep.done_at) && !dep.cancelled_at && !dep.start_error;
}

function findPlanSiblingTitle(plan: TaskPlan | undefined, id: string): string | undefined {
  if (!plan) return undefined;
  for (const task of plan.tasks) {
    if (task.todo_id === id || task.reuse_todo === id) {
      return cleanPrerequisiteTitle(task.title, id);
    }
  }
  return undefined;
}

function resolveHandoffPrerequisites(
  todo: Todo | undefined,
  task: PlanTask | undefined,
  plan: TaskPlan | undefined,
  todos: readonly Todo[],
): HandoffPrerequisiteState {
  if (todo && (todo.done_at || todo.cancelled_at)) {
    return { hadPrerequisites: false, waiting: false };
  }
  const titles: string[] = [];
  const seenTitle = new Set<string>();
  const addTitle = (raw: string | undefined, id?: string) => {
    const title = cleanPrerequisiteTitle(raw, id);
    if (!title || seenTitle.has(title)) return;
    seenTitle.add(title);
    titles.push(title);
  };

  if (todo?.prerequisites && todo.prerequisites.length > 0) {
    let unmet = 0;
    for (const p of todo.prerequisites) {
      if (p.done) continue;
      unmet++;
      const dep = todos.find((x) => x.id === p.todo_id);
      addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  if (todo) {
    const activeTodoBlockers = (todo.active_blockers ?? []).filter(
      (b) => b.kind === "todo_done" && b.state === "active",
    );
    const rawIds = todo.prerequisite_blockers ?? todo.after;
    const hasLegacyPrereqs = activeTodoBlockers.length > 0
      || (rawIds !== undefined && rawIds.length > 0)
      || Boolean(task?.prerequisites?.length);
    if (hasLegacyPrereqs) {
      let unmet = 0;
      const counted = new Set<string>();
      for (const b of activeTodoBlockers) {
        counted.add(b.target_ref);
        unmet++;
        const dep = todos.find((x) => x.id === b.target_ref);
        addTitle(b.target_title ?? dep?.title ?? findPlanSiblingTitle(plan, b.target_ref), b.target_ref);
      }
      if (todo.prerequisite_blockers !== undefined) {
        for (const id of todo.prerequisite_blockers) {
          if (counted.has(id)) continue;
          counted.add(id);
          unmet++;
          const dep = todos.find((x) => x.id === id);
          addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
        }
      } else if (todo.after?.length) {
        for (const id of todo.after) {
          if (counted.has(id)) continue;
          const dep = todos.find((x) => x.id === id);
          if (dep && isTodoCompletedForPrerequisite(dep)) continue;
          counted.add(id);
          unmet++;
          addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
        }
      } else if (task?.prerequisites?.length) {
        for (const p of task.prerequisites) {
          if (p.done || counted.has(p.todo_id)) continue;
          const dep = todos.find((x) => x.id === p.todo_id);
          if (dep && isTodoCompletedForPrerequisite(dep)) continue;
          counted.add(p.todo_id);
          unmet++;
          addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
        }
      }
      const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
      return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
    }
  }

  if (task?.prerequisites && task.prerequisites.length > 0) {
    let unmet = 0;
    for (const p of task.prerequisites) {
      if (p.done) continue;
      const dep = todos.find((x) => x.id === p.todo_id);
      if (dep && isTodoCompletedForPrerequisite(dep)) continue;
      unmet++;
      addTitle(p.title ?? dep?.title ?? findPlanSiblingTitle(plan, p.todo_id), p.todo_id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  const queueIds = task?.queue && !task.queue.claimed && task.queue.key && PREREQ_QUEUE_KEYS.has(task.queue.key)
    ? (task.queue.blockers ?? []).filter((ref) => !/[\s/:\\?#]/.test(ref))
    : [];
  const fallbackIds = [...new Set([...(task?.after ?? []), ...queueIds])];
  if (fallbackIds.length > 0) {
    let unmet = 0;
    for (const id of fallbackIds) {
      const dep = todos.find((x) => x.id === id);
      if (dep && isTodoCompletedForPrerequisite(dep)) continue;
      unmet++;
      addTitle(dep?.title ?? findPlanSiblingTitle(plan, id), id);
    }
    const formatted = unmet > 0 ? formatPrerequisiteTitles(titles) : {};
    return { hadPrerequisites: true, waiting: unmet > 0, ...formatted };
  }

  return { hadPrerequisites: false, waiting: false };
}

/** Live summary bucket of a single hand-off card, mirroring HandoffCard's own precedence. */
export type HandoffBucket = "failed" | "interrupted" | "needs_you" | "starting" | "working" | "waiting_prerequisites" | "done" | "covered";

/** Bucket for a narrow Core Task summary when its live Agent session is not in memory yet. */
function narrowPhaseBucket(todo: Todo | undefined): HandoffBucket | undefined {
  if (!todo || todo.phase === undefined) return undefined;
  switch (todo.phase) {
    case "done":
    case "cancelled":
      return "done";
    case "needs_you":
    case "pending_review":
      return "needs_you";
    case "working":
      return todo.working?.reason === "starting" ? "starting" : "working";
    case "waiting":
      return "working";
    case "idle": {
      const r = todo.idle?.reason;
      if (!r || r === "not_started" || r === "queued") return undefined;
      if (r === "start_failed") return "failed";
      return "done";
    }
    default:
      return undefined;
  }
}

export function handoffLiveBucket(h: Handoff, s: State, superseded?: ReadonlySet<string>): HandoffBucket {
  if (h.mid && h.sid) {
    const session = sessionIn(s, h.mid, h.sid);
    const todoItem = h.todo ? s.todos.find((x) => x.id === h.todo) : undefined;
    const closed = Boolean(todoItem?.done_at);
    if (!closed && !h.superseded && interruption(session)) return "interrupted";
    if (!session) return closed || h.superseded ? "done" : (narrowPhaseBucket(todoItem) ?? "starting");
    const phase = h.superseded ? earlierAgentState(todoItem, h.mid, h.sid, session) : stateOf(session);
    if (phase === "needs_you") return "needs_you";
    if (phase === "error") return "failed";
    if (phase === "working") return "working";
    return "done";
  }
  if (h.covered) return "covered";
  const todoItem = h.todo ? s.todos.find((x) => x.id === h.todo) : undefined;
  if (todoItem && isSupersededFailedStart(todoItem)) return "covered";
  if (h.failure || (todoItem && failedToStart(todoItem))) {
    if (h.todo && (superseded ?? supersededFailedStarts(s.todos, Date.now())).has(h.todo)) return "covered";
    return "failed";
  }
  // a caught-up list holds every open to-do: one it lacks is closed or deleted, either way not running
  if (h.ended || h.checking) return "done";
  if (todoItem?.done_at) return "done";
  if (h.waitingPrerequisites || (todoItem && resolveHandoffPrerequisites(todoItem, undefined, undefined, s.todos).waiting)) {
    return "waiting_prerequisites";
  }
  return narrowPhaseBucket(todoItem) ?? "starting";
}

export interface HandoffSummarySegment {
  bucket: HandoffBucket;
  count: number;
  label: string;
  tone: "danger" | "attention" | "muted";
}

const BUCKET_ORDER: readonly HandoffBucket[] = ["failed", "interrupted", "needs_you", "starting", "working", "waiting_prerequisites", "done", "covered"];

function summarySegment(bucket: HandoffBucket, count: number): HandoffSummarySegment {
  switch (bucket) {
    case "failed":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_failed", { count }), tone: "danger" };
    case "interrupted":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_interrupted", { count }), tone: "danger" };
    case "needs_you":
      return { bucket, count, label: stateCount("needs_you", count), tone: "attention" };
    case "starting":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_starting", { count }), tone: "muted" };
    case "working":
      return { bucket, count, label: stateCount("working", count), tone: "muted" };
    case "waiting_prerequisites":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_waiting_prerequisites", { count }), tone: "muted" };
    case "done":
      return { bucket, count, label: stateCount("done", count), tone: "muted" };
    case "covered":
      return { bucket, count, label: t("assistant-tasks.multi_handoff_covered", { count }), tone: "muted" };
  }
}

/** Ordered non-zero live status breakdown segments for a collapsed hand-off group, urgent states first. */
export function handoffStatusSummary(buckets: readonly HandoffBucket[]): HandoffSummarySegment[] {
  const counts: Record<HandoffBucket, number> = { failed: 0, interrupted: 0, needs_you: 0, starting: 0, working: 0, waiting_prerequisites: 0, done: 0, covered: 0 };
  for (const b of buckets) counts[b]++;
  const out: HandoffSummarySegment[] = [];
  for (const bucket of BUCKET_ORDER) {
    if (counts[bucket] > 0) out.push(summarySegment(bucket, counts[bucket]));
  }
  return out;
}

/** The tasks a handover carried into this conversation (the main conversation's handover): one row that opens to them,
 *  folded at first, each with its task's own state. Not progress the conversation started, so not P6's group. */
function CarriedOverGroup({ handoffs, groupKey }: { handoffs: Handoff[]; groupKey: string }) {
  const groupState = useContext(HandoffGroupStateContext);
  const [expanded, setExpanded] = useState(() => groupState?.get(groupKey) ?? false);
  const listId = useId();
  const toggle = () => {
    setExpanded((prev) => {
      const next = !prev;
      groupState?.set(groupKey, next);
      return next;
    });
  };
  return (
    <div data-handoff-cards={handoffs.length} data-handoff-group={expanded ? "expanded" : "collapsed"} className="w-full min-w-0 overflow-clip rounded-card bg-surface shadow-card">
      <button
        type="button"
        data-handoff-group-toggle
        aria-expanded={expanded}
        aria-controls={expanded ? listId : undefined}
        onClick={toggle}
        className="group flex min-h-11 w-full min-w-0 items-center gap-3 px-3.5 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-none focus-visible:bg-hover"
      >
        <span className="min-w-0 flex-1 truncate text-meta leading-5 font-medium text-ink tabular-nums">
          {t("assistant-tasks.carried_over_tasks", { count: handoffs.length })}
        </span>
        {/* Show all / Collapse: said to assistive technology, drawn as the chevron alone */}
        <span className="sr-only">{expanded ? t("chat-interactions.collapse") : t("assistant-tasks.multi_handoff_expand")}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200 group-hover:text-ink", expanded && "rotate-180")} />
      </button>
      {expanded && (
        <div id={listId} data-handoff-group-list className="divide-y divide-line border-t border-line">
          {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} carriedOver row />)}
        </div>
      )}
    </div>
  );
}

function HandoffGroup({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  if (carriedOver) return <CarriedOverGroup handoffs={handoffs} groupKey={groupKey} />;
  return <DispatchGroup handoffs={handoffs} groupKey={groupKey} />;
}

function DispatchGroup({ handoffs, groupKey }: { handoffs: Handoff[]; groupKey: string }) {
  const machines = useStore((s) => s.machines);
  const groupView = useStore((s) => {
    const seen = new Map<string, { key: string; session: Record<string, unknown>; machineId?: string }>();
    const machineIds = new Set<string>();
    for (const h of handoffs) {
      const session = h.mid && h.sid ? sessionIn(s, h.mid, h.sid) : undefined;
      const linked = h.todo ? s.todos.find((t) => t.id === h.todo)?.agents?.find((a) => a.machine_id === h.mid && a.session_id === h.sid) : undefined;
      const machineId = (session ? executionMachineId(session) : "") || h.mid || linked?.machine_id || h.plannedMachine || "";
      if (machineId) machineIds.add(machineId);
      if (!session && !h.agentKind && !h.launcher) continue;
      const target = session ?? { agent: h.agentKind ?? "", launcher: h.launcher };
      const { agent, label } = sessionAgent(target);
      const key = markId(agent, label) || label || agent;
      if (!seen.has(key)) seen.set(key, {
        key, machineId: machineId || undefined,
        session: session ? {
          agent: session.agent, agent_label: session.agent_label, launcher: session.launcher, model: session.model,
          source_kind: session.source_kind, source_instance_id: session.source_instance_id, host: session.host,
          space_kind: session.space_kind, pane_id: session.pane_id, agent_surface: session.agent_surface,
        } : { agent: h.agentKind ?? "", launcher: h.launcher },
      });
    }
    return JSON.stringify({ avatars: [...seen.values()].slice(0, 3), machines: [...machineIds] });
  });
  const view = JSON.parse(groupView) as { avatars: { key: string; session: Record<string, unknown>; machineId?: string }[]; machines: string[] };
  const deviceRange = view.machines.length === 1 ? machineWithHub(view.machines[0]!, machines)
    : view.machines.length > 1 ? t("assistant-tasks.multi_handoff_devices", { count: view.machines.length }) : "";
  const groupState = useContext(HandoffGroupStateContext);
  const [expanded, setExpanded] = useState(() => groupState?.get(groupKey) ?? false);
  const listId = useId();
  // Primitive string selector so unrelated store pushes never re-render the summary group.
  const bucketKey = useStore((s) => {
    const needSup = handoffs.some((h) => !h.covered && Boolean(h.failure) && Boolean(h.todo));
    const sup = needSup ? supersededFailedStarts(s.todos, Date.now()) : undefined;
    return handoffs.map((h) => handoffLiveBucket(h, s, sup)).join(",");
  });
  const buckets = bucketKey ? (bucketKey.split(",") as HandoffBucket[]) : [];
  const segments = handoffStatusSummary(buckets);
  const dispatchedCount = handoffs.filter((h) => !h.planSkipped).length;
  const showSummary = (dispatchedCount > 0 || segments.length > 1 || segments[0]?.bucket !== "covered");
  const toggle = () => {
    setExpanded((prev) => {
      const next = !prev;
      groupState?.set(groupKey, next);
      return next;
    });
  };
  return (
    // one card: a collapsible summary head counting the hand-offs and live states, opening all rows in one click
    // (#30149; no card inside a card, the owner 2026-12-04). overflow-clip (not hidden) rounds the corners without
    // becoming a scroll box, so a code head in a hand-off row sticks to the conversation scroller (#25169).
    <div data-handoff-cards={handoffs.length} data-handoff-group={expanded ? "expanded" : "collapsed"} className="w-full min-w-0 overflow-clip rounded-card bg-surface shadow-card">
      <button
        type="button"
        data-handoff-group-head
        data-handoff-group-toggle
        aria-expanded={expanded}
        aria-controls={expanded ? listId : undefined}
        onClick={toggle}
        className="group flex min-h-11 w-full min-w-0 items-center gap-2.5 px-3.5 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-none focus-visible:bg-hover"
      >
        {view.avatars.length > 0 ? (
          <span data-handoff-group-avatars className="flex shrink-0 items-center -space-x-1.5">
            {view.avatars.map((a) => (
              <span key={a.key} className="relative inline-flex rounded-full bg-surface ring-2 ring-surface">
                <CodingAgentAvatar session={a.session as unknown as CodingAgentAvatarSession} size={20} ring="surface" decorative showEngineBadge={false} machine={a.machineId ? machines.find((m) => m.id === a.machineId) : undefined} />
              </span>
            ))}
          </span>
        ) : (
          <Icon name="cornerDownRight" size={14} stroke={2} className="shrink-0 text-ink-2" />
        )}
        <span className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-x-2 gap-y-0.5">
          <span className="flex min-w-0 items-center gap-2">
            <span className="min-w-0 truncate text-meta leading-5 font-medium text-ink tabular-nums">
              {dispatchedCount > 0
                ? t("assistant-tasks.multi_handoff_title", { count: dispatchedCount })
                : t("assistant-tasks.multi_handoff_covered", { count: handoffs.length })}
            </span>
            {deviceRange && (
              <span data-handoff-group-devices title={deviceRange} className="inline-flex min-w-0 shrink items-center gap-1 text-label text-ink-3">
                <Icon name="monitor" size={12} stroke={2} className="shrink-0" />
                <span className="min-w-0 truncate">{deviceRange}</span>
              </span>
            )}
          </span>
          {/* tabular figures: a proportional 1 is half a 2's width, so "1 个" read as unspaced beside "2 个" */}
          {showSummary && (
            <span data-handoff-group-summary className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-0.5 text-label leading-4 tabular-nums">
              {segments.map((seg, i) => (
                <Fragment key={seg.bucket}>
                  {i > 0 && <span aria-hidden className="text-ink-3">·</span>}
                  <span
                    data-handoff-summary-state={seg.bucket}
                    className={cx(
                      "whitespace-nowrap",
                      seg.tone === "danger" ? "font-medium text-red" : seg.tone === "attention" ? "font-medium text-status-needs-ink" : "text-ink-2",
                    )}
                  >
                    {seg.label}
                  </span>
                </Fragment>
              ))}
            </span>
          )}
        </span>
        {/* Show all / Collapse: said to assistive technology, drawn as the chevron alone */}
        <span className="sr-only">{expanded ? t("chat-interactions.collapse") : t("assistant-tasks.multi_handoff_expand")}</span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-200 group-hover:text-ink", expanded && "rotate-180")} />
      </button>
      {expanded && (
        <div id={listId} data-handoff-group-list className="divide-y divide-line border-t border-line">
          {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} row />)}
        </div>
      )}
    </div>
  );
}

/** The retry covering plan task i, a start that failed before its to-do was written (#34869), so no to-do of it can
 *  be superseded: a task of a later plan in the same conversation (or later in this one) for the same work, by title
 *  as supersededFailedStartTargets matches it and continuing the same to-do when both continue one, started on a to-do
 *  that has not itself failed to start or been cancelled. */
function retriedFailedStart(plan: TaskPlan, i: number, plans: Record<string, TaskPlan>, todos: Todo[]): SupersededTarget | undefined {
  const failed = plan.tasks[i];
  const key = failed?.error ? workTitleKey(failed.title) : undefined;
  if (!failed || !key) return undefined;
  const from = Date.parse(plan.created_at ?? "");
  const continued = failed.continues || failed.reuse_todo;
  for (const p of Object.values(plans)) {
    // an unknown order is not a retry: a failed start after a task that ran stays a failure
    if (p.conversation !== plan.conversation || p.state !== "started" || (p.id !== plan.id && !(Date.parse(p.created_at ?? "") > from))) continue;
    for (const [j, task] of p.tasks.entries()) {
      if ((p.id === plan.id && j <= i) || task.error || workTitleKey(task.title) !== key) continue;
      const retryContinues = task.continues || task.reuse_todo;
      if (continued && retryContinues && retryContinues !== continued) continue;
      const id = planTaskTodo(p, j, todos);
      const todo = id ? todos.find((x) => x.id === id) : undefined;
      if (!id || (todo && (todo.start_error || isCancelled(todo) || isSupersededFailedStart(todo)))) continue;
      return { id, title: todo?.title || task.title };
    }
  }
  return undefined;
}

export function planHandoffs(plan: TaskPlan, plans: Record<string, TaskPlan>, state: State, since?: string, supersededTargets?: ReadonlyMap<string, SupersededTarget>): Handoff[] {
  const targets = supersededTargets ?? supersededFailedStartTargets(state.todos, Date.now());
  return plan.tasks.flatMap((task, i) => {
    if (task.permission_deferred) return [];
    if (task.covered_by) {
      const targetId = String(task.covered_by.todo_id ?? "").trim() || undefined;
      const targetTitle = task.covered_by.todo_title?.trim()
        || (targetId ? state.todos.find((todo) => todo.id === targetId)?.title?.trim() : undefined)
        || undefined;
      return [{
        key: `${plan.id}/${i}`,
        planTaskIndex: i,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        planSkipped: true,
        coveredTodoId: targetId,
        coveredTodoTitle: targetTitle,
      }];
    }
    if (task.skipped) {
      return [{
        key: `${plan.id}/${i}`,
        planTaskIndex: i,
        title: task.title,
        wake: task.continues ? "continuation" : "created",
        covered: true,
        skipped: true,
        planSkipped: true,
      }];
    }
    const run = planTaskRun(plan, i, plans, state.todos);
    const id = run?.id;
    const todo = id ? state.todos.find((x) => x.id === id) : undefined;
    const coveredBy = todo ? targets.get(todo.id) : !id ? retriedFailedStart(plan, i, plans, state.todos) : undefined;
    const prereq = resolveHandoffPrerequisites(todo, task, plan, state.todos);
    const placementWait = taskPlacementWait(task);
    const startingFromQueue = Boolean(task.queue?.claimed)
      || (prereq.hadPrerequisites && !prereq.waiting && !placementWait && (!task.queue || (task.queue.key !== undefined && PREREQ_QUEUE_KEYS.has(task.queue.key))));
    const manager = plan.manager ?? todo?.manager ?? conversationManager(plan.conversation) ?? routedConversationManager(plan.conversation) ?? defaultManager();
    const placedSid = task.placement?.session_id?.trim() || "";
    const placedMid = task.placement?.choice?.trim() || task.placement?.target?.trim() || task.machine?.trim() || "";
    const placedAgent = placedSid && placedMid && placedMid !== "auto" && task.placement?.status !== "failed"
      ? { mid: placedMid, sid: placedSid }
      : undefined;
    const reroute = task.reroute ?? task.placement?.reroute;
    const rerouteFrom = reroute?.from_machine?.trim() || undefined;
    const rerouteTo = reroute?.to_machine?.trim() || undefined;
    const rerouteReason = reroute?.reason?.trim() || undefined;
    return taskHandoffs(todo, {
      key: `${plan.id}/${i}`, title: task.title, error: task.error, todoId: id, successor: run?.successor, until: run?.until,
      todoWriteSeq: task.todo_write_seq,
      placedAgent,
      ...legacyRefetch(state, id),
      plannedMachine: task.machine,
      plannedCwd: task.cwd,
      rerouteFrom,
      rerouteTo,
      rerouteReason,
      preset: task.resolved ? task.resolved.preset : task.dispatch?.tier || task.tier,
      presetDisplayName: task.resolved?.preset_display_name,
      manager,
      agentKind: task.resolved?.agent || task.resolved?.runtime,
      launcher: task.resolved?.legacy_launcher || task.dispatch?.launcher || task.launcher,
      coveredBy,
      placementWait, quotaNote: task.dispatch?.quota_note,
      waitingPrerequisites: prereq.waiting,
      waitingPrerequisiteLine: prereq.line,
      waitingPrerequisiteTitles: prereq.tooltip,
      startingFromQueue,
    }, task.continues ? "continuation" : "started", plans, todoSync(state), since)
      .map((h) => ({ ...h, planTaskIndex: i }));
  });
}

export function PlanHandoffs({ plan, since, groupKey }: { plan: TaskPlan; since?: string; groupKey: string }) {
  const plans = useFeed((s) => s.plans);
  const handoffs = useStoreRows((state) => planHandoffs(plan, plans, state, since));
  return <HandoffCards handoffs={handoffs} groupKey={groupKey} />;
}

function HandoffCards({ handoffs, groupKey, carriedOver }: { handoffs: Handoff[]; groupKey: string; carriedOver?: boolean }) {
  // a task the caught-up list lacks reads its own row (lib/todo-lookup.ts), folded or not; here, not in the store, so
  // the read stays off the first screen. A failed one is asked again once a list read has passed.
  const checking = handoffs.flatMap((h) => (h.checking && h.missingTodoId ? [h.missingTodoId] : [])).join(" ");
  useEffect(() => {
    for (const id of checking.split(" ")) if (id) lookUpTodo(id);
  }, [checking]);
  if (handoffs.length === 0) return null;
  if (carriedOver || handoffs.length >= HANDOFF_COLLAPSE_MIN) {
    return <HandoffGroup handoffs={handoffs} groupKey={groupKey} carriedOver={carriedOver} />;
  }
  return (
    <div data-handoff-cards={handoffs.length} className="flex w-full min-w-0 flex-col gap-2">
      {handoffs.map((h) => <HandoffCard key={h.key} handoff={h} />)}
    </div>
  );
}

/** Bind each old startup notice to the matching source row immediately before or after it. A row can yield several
 *  Agent cards; the notice belongs to that row and is shown once on the first card of the matching plan task. */
function attachAdjacentRouteNotices(items: readonly FeedItem[], handoffs: readonly Handoff[]): { notes: Map<Handoff, string>; consumed: Set<string> } {
  const byItem = new Map<string, Handoff[]>();
  for (const handoff of handoffs) {
    if (!handoff.sourceItem) continue;
    const list = byItem.get(handoff.sourceItem) ?? [];
    list.push(handoff);
    byItem.set(handoff.sourceItem, list);
  }
  const notes = new Map<Handoff, string>();
  const consumed = new Set<string>();
  for (let i = 0; i < items.length; i++) {
    const notice = items[i]!;
    if (notice.kind !== "notice" || !notice.ref || !isLegacyCodexRouteFeed(notice)) continue;
    for (const j of [i - 1, i + 1]) {
      const row = items[j] ? byItem.get(items[j]!.id) : undefined;
      const target = row?.find((h) => h.todo === notice.ref);
      if (!target) continue;
      const planTaskIndex = target.planTaskIndex;
      const card = planTaskIndex === undefined ? target : row!.find((h) => h.planTaskIndex === planTaskIndex);
      if (!card || notes.has(card)) continue;
      notes.set(card, t("assistant-tasks.codex_effort_terminal"));
      consumed.add(notice.id);
      break;
    }
  }
  return { notes, consumed };
}

function FeedHandoffsBatch({ groupKey, items, plans, renderOther }: {
  groupKey: string;
  items: readonly FeedItem[];
  plans: Record<string, TaskPlan>;
  renderOther?: (item: FeedItem) => React.ReactNode;
}) {
  const firstHandover = items.find((item) => isMainHandover(item));
  const carriedOver = Boolean(firstHandover);
  const handoffs = useStoreRows((s): Handoff[] => {
    const seen = new Set<string>();
    const out: Handoff[] = [];
    const lookup = carriedOver ? taskSessionLookup(s) : undefined;
    const supersededTargets = carriedOver ? undefined : supersededFailedStartTargets(s.todos, Date.now());
    for (const item of items) {
      if (carriedOver) {
        if (item.kind !== "task") continue;
        const id = item.ref;
        if (!id || seen.has(id)) continue;
        seen.add(id);
        const todo = s.todos.find((x) => x.id === id);
        const legacy = legacyRefetch(s, id);
        const checking = !todo && !legacy.deleted && missingTodoState({
          todoId: id,
          entryWriteSeq: item.todo_write_seq,
          sync: {
            ...todoSync(s),
            legacyRefetchDone: legacy.legacyRefetchDone,
            legacyElapsedMs: legacyElapsed(legacy.firstSeenAt, item.at),
          },
        }) === "gone";
        out.push({ sourceItem: item.id,
          key: id, todo: todo?.id, title: todo?.title ?? "", wake: "active",
          taskStatus: todo && todoStatus(todo, lookup), ended: !todo && legacy.deleted, checking: checking || undefined,
          missingTodoId: todo ? undefined : id, todoWriteSeq: item.todo_write_seq,
        });
        continue;
      }
      if (item.kind === "plan") {
        const plan = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!plan || plan.state !== "started") continue;
        for (const h of planHandoffs(plan, plans, s, item.at, supersededTargets)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push({ ...(key === h.key ? h : { ...h, key }), sourceItem: item.id });
        }
      } else if (item.kind === "task" && item.ref) {
        if (plannedTaskItem(item, plans)) continue;
        const wake = feedWake(field(item, "wake"));
        const todo = s.todos.find((x) => x.id === item.ref);
        const manager = todo?.manager ?? feedItemManager(item) ?? defaultManager();
        const prereq = resolveHandoffPrerequisites(todo, undefined, undefined, s.todos);
        for (const h of taskHandoffs(todo, {
          key: item.id, title: "", todoId: item.ref,
          todoWriteSeq: item.todo_write_seq,
          ...legacyRefetch(s, item.ref),
          manager,
          preset: field(item, "preset"),
          presetDisplayName: field(item, "preset_display_name"),
          agentKind: field(item, "agent") || field(item, "runtime"),
          launcher: field(item, "launcher"),
          coveredBy: todo ? supersededTargets?.get(todo.id) : undefined,
          waitingPrerequisites: prereq.waiting,
          waitingPrerequisiteLine: prereq.line,
          waitingPrerequisiteTitles: prereq.tooltip,
          startingFromQueue: prereq.hadPrerequisites && !prereq.waiting,
        }, wake, plans, todoSync(s), item.at, TASK_LINE_SLACK_MS)) {
          const key = seen.has(h.key) ? `${item.id}:${h.key}` : h.key;
          seen.add(key);
          out.push({ ...(key === h.key ? h : { ...h, key }), sourceItem: item.id });
        }
      }
    }
    return out;
  });
  const { notes: routeNotes, consumed: consumedRouteNotices } = attachAdjacentRouteNotices(items, handoffs);
  const key = carriedOver && firstHandover ? `handover:${firstHandover.conversation}:${firstHandover.at}` : groupKey;
  const output: React.ReactNode[] = [];
  let batch: Handoff[] = [];
  let batchStart = 0;
  const flush = (end: number) => {
    if (batch.length === 0) return;
    output.push(<HandoffCards key={`${key}:${items[batchStart]?.id ?? end}`} handoffs={batch} groupKey={key} carriedOver={carriedOver} />);
    batch = [];
  };
  for (const [index, item] of items.entries()) {
    const owned = handoffs.filter((h) => h.sourceItem === item.id);
    if (owned.length > 0) {
      if (batch.length === 0) batchStart = index;
      batch.push(...owned.map((h) => {
        const routeNote = routeNotes.get(h);
        return routeNote ? { ...h, routeNote } : h;
      }));
      continue;
    }
    // Only an unmatched legacy route notice splits the batch. A planned task row, an empty started plan or a
    // repeated carried-over task owns no card but is already represented by the batch, so it must not split it.
    if (item.kind !== "notice" || consumedRouteNotices.has(item.id)) continue;
    flush(index);
    output.push(<Fragment key={item.id}>{renderOther?.(item)}</Fragment>);
  }
  flush(items.length);
  return <>{output}</>;
}

/** Renders a contiguous run of `plan` / `task` feed items, splitting around any non-started plan (open or dismissed)
 *  while combining adjacent started-plan and standalone task hand-offs into one collapsible HandoffCards group. */
export const HandoffFeedRun = memo(function HandoffFeedRun({
  items,
  renderOther,
}: {
  items: readonly FeedItem[];
  renderOther?: (item: FeedItem) => React.ReactNode;
}) {
  const plans = useFeed((s) => s.plans);
  const segments = useMemo(() => {
    const out: ({ kind: "other"; item: FeedItem } | { kind: "handoffs"; key: string; items: FeedItem[] })[] = [];
    let batch: FeedItem[] = [];
    let batchHandover: boolean | undefined;
    const flush = () => {
      if (batch.length > 0) {
        out.push({ kind: "handoffs", key: batch[0]!.id, items: batch });
        batch = [];
        batchHandover = undefined;
      }
    };
    for (const item of items) {
      const handover = item.kind === "task" || item.kind === "plan" ? isMainHandover(item) : undefined;
      if (handover !== undefined && batchHandover !== undefined && batchHandover !== handover) flush();
      if (item.kind === "plan") {
        const shown = (item.ref ? plans[item.ref] : undefined) ?? itemPlan(item);
        if (!shown) continue;
        if (shown.state !== "started" || hasDeferredPlanTasks(shown)) {
          flush();
          out.push({ kind: "other", item });
        } else {
          batch.push(item);
          batchHandover = handover;
        }
      } else if (item.kind === "task") {
        batch.push(item);
        batchHandover = handover;
      } else if (item.kind === "notice" && isLegacyCodexRouteFeed(item)) {
        batch.push(item);
      }
    }
    flush();
    return out;
  }, [items, plans]);

  return (
    <>
      {segments.map((seg) =>
        seg.kind === "other"
          ? <Fragment key={seg.item.id}>{renderOther?.(seg.item)}</Fragment>
          : <FeedHandoffsBatch key={seg.key} groupKey={seg.key} items={seg.items} plans={plans} renderOther={renderOther} />,
      )}
    </>
  );
});
