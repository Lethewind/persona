// A task's detail beside the assistant's conversation (docs/assistant/unified-entry.md "Task details"; iOS TaskDetailSheet): its
// agent's own chat — everything the Agents page does works here — and, with several agents, a switch between them. Opened
// while Agents open in the side panel (lib/agent-open.ts, #5424); loaded with the first one (SidePanel).

import { lazy, Suspense, useEffect, useId, useMemo, useState, useSyncExternalStore, type ReactNode } from "react";
import { isCancelled, isClosedForHistory, isRemovable, isSupersededFailedStart, mostUrgentAgent, openAsk, TODO_STATUS_INFO, todoStatus, todoStatusLabel, type Todo } from "../../lib/todos";
import { openTask, taskChatAgents } from "../../lib/handoff";
import { supersededSummary } from "../../lib/todo-details";
import { supersededFailedStartTargets } from "../../lib/todo-triage";
import { reviewReportLab, subscribeReviewReportLab, useSidebarDerivedNav } from "../../lib/labs";
import { decisionLaterKey } from "../../lib/assistant-entries";
import { statusWord } from "../../lib/todo-wait-reason";
import { TodoAskLine } from "../TodoAsk";
import { decisionDismissed, reviewState } from "../../lib/supervision";
import { progressLine, reportText } from "../../lib/supervision-more";
import { VerificationReport } from "./VerificationReport";
import { getPanel, openPanel, useSidePanelHeader, type TaskPanelAgent } from "../../lib/panel";
import { leaveChat } from "../../lib/handoff";
import { TaskWaitInfo } from "./TaskWaitInfo";
import { LatestReport } from "./Supervision";
import { getSession, taskSessionLookup, useStore } from "../../lib/store";
import { errorText } from "../../lib/api";
import { announceRolePipelineChange, startRolePipeline, type RolePipelineStage } from "../../lib/role-pipeline";
import { Button, cx, Dialog, IconButton, Loading, Menu, useMenu, toast, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { StatusMark } from "../../ui/StatusMark";
import { useChatSurface } from "../chat/chat-surface";
import { SwarmBoardSlot } from "../chat/SwarmBoardSlot";
import { PanelHeader } from "../../ui/PanelHeader";
import { place, TaskMark, useTaskLookup, useTaskNow, useTodo } from "./Tasks";
import { NeedsYouBody, removeTaskNow, retryTaskNow, taskMeterLabel, useRetrying, useTaskState } from "./TaskRows";
import { retryOnLauncherNow, useFailedStart } from "./FailedTaskRow";
import { sessionTitle, stateOf } from "../../lib/format";
import { agentRowKey, agentRowLabel, agentRowMark, agentRowTone } from "../../lib/task-row-status";
import { taskSubtaskMeter } from "../../lib/task-cards";
import { usageLimitLabel } from "../../lib/usage-limit";
import { href, navigate, type Route } from "../../lib/router";
import { inDesktopApp, openInNewTabLabel } from "../../lib/open-in-tab";
import { resolveTodoOriginConversation, sessionRelationRoute } from "../../lib/session-relations";
import { t } from "../../i18n";
import { startInFlight, useFeed } from "../../lib/feed";
import { TaskWorkspaceLine } from "./TaskWorkspace";
import { todoWithDetail, useTodoDetail } from "../../features/tasks/todo-reads";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import { projectTasksBoardToolbar, TASKS_OPEN_DETAIL } from "../tasks/tasks-board-toolbar-placements";
import { projectTasksDetailToolbar, TASKS_ROLE_PIPELINE } from "../tasks/tasks-detail-toolbar-placements";
import { TaskPipelineUpgradeItem } from "../tasks/tasks-detail-toolbar-actions";

// the question a failed start's tab stopped on, answered here (#10365): only for such a failure. After the imports: in
// development Vite turns `import { lazy }` into a const at its place, which a call above it would read too early.
const ShellQuestion = lazy(() => import("../ShellQuestionCard"));
const TaskPanelDetails = lazy(() => import("./TaskPanelDetails"));
// The collaboration-role stage rail (Labs: collaboration_roles); it renders nothing, and requests nothing, while off.
const RolePipelineRail = lazy(() => import("./RolePipelineRail"));
// The low-frequency upgrade of an open single-Agent task to a collaboration-role pipeline, from ⋯ only.
import RolePipelineUpgradeDialog from "./RolePipelineUpgradeDialog";

/** ⋯'s "Open in new tab" (in the desktop app "Open in new window"): the page the panel shows, on its own (⌘-click on the
 *  link does the same). */
function openInWindow(to: Route): MenuItem {
  const label = inDesktopApp() ? t("assistant-taskpanel.open_in_new_window") : openInNewTabLabel();
  return /* opens the panel's route in a new browser tab */ { key: "open-window", label, icon: "external", onSelect: () => void window.open(href(to), "_blank", "noopener") };
}

export function TaskPanel({ todoId, manager, agent, onClose }: { todoId: string; manager?: string; agent?: TaskPanelAgent; onClose: () => void }) {
  const { ChatView } = useChatSurface();
  const listed = useTodo(todoId, manager);
  const detail = useTodoDetail(todoId, manager ?? listed?.manager);
  const todo = todoWithDetail(listed, detail);
  const st = useTaskState(todo);
  const sessions = useStore((s) => s.sessions);
  const derivedNav = useSidebarDerivedNav();
  const todos = useStore((s) => s.todos);
  const subtasks = useMemo(
    () => (derivedNav ? todos.filter((x) => x.id !== todoId && x.part_of?.trim() === todoId && !isCancelled(x)) : []),
    [derivedNav, todos, todoId],
  );
  const retrying = useRetrying(todoId);
  const { task: failedTask, instead } = useFailedStart(todo);
  const [showDetails, setShowDetails] = useState(false);
  const [lastAgent, setLastAgent] = useState<TaskPanelAgent>();
  // under the workspace's tabs (#30419): the slim bar names the task (beside a Persona chat, the Agent picker does) and
  // holds Details, the Agent's own page and ⋯; the Agent's chat has no header of its own under it
  const { compact } = useSidePanelHeader();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const boardPlacement = useMemo(
    () => projectTasksBoardToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const detailPlacement = useMemo(
    () => projectTasksDetailToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  useEffect(() => {
    if (!boardPlacement.showOpenDetail && showDetails) {
      setShowDetails(false);
    }
  }, [boardPlacement.showOpenDetail, showDetails]);
  const compactReport = useSyncExternalStore(subscribeReviewReportLab, reviewReportLab, () => false);
  const detailsId = useId();
  const agents = todo ? taskChatAgents(todo) : [];
  const defaultAgent = useStore((s) => todo ? mostUrgentAgent({ ...todo, agents }, taskSessionLookup(s))?.agent : undefined);
  const plans = useFeed((s) => s.plans);
  const deferred = useFeed((s) => todo?.part_of ? s.later[decisionLaterKey(todo)] : undefined);
  const planned = Object.values(plans).flatMap((p) => p.tasks).find((t) => t.todo_id === todoId);
  // The collaboration-role stage rail (Labs: collaboration_roles). Read before any early return: hooks run in order.
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const pipelineRail = rolesOn && todo
    ? <Suspense fallback={null}><RolePipelineRail todoId={todo.id} manager={todo.manager} title={todo.title} /></Suspense>
    : null;
  // Upgrading an open single-Agent task is a low-frequency, Labs-only action: it lives in ⋯, never as a banner in
  // the chat header. A task with a pipeline already shows its rail and has nothing to upgrade.
  const [pipelineDialog, setPipelineDialog] = useState(false);
  const [pipelineBusy, setPipelineBusy] = useState(false);
  const [pipelineError, setPipelineError] = useState("");
  const [pipelineStarted, setPipelineStarted] = useState(false);
  useEffect(() => {
    setPipelineDialog(false);
    setPipelineError("");
    setPipelineStarted(false);
  }, [todoId]);
  const canStartPipeline = Boolean(rolesOn && todo && !todo.done_at && !isCancelled(todo) && !todo.role_pipeline && !pipelineStarted);
  const canOfferPipeline = Boolean(canStartPipeline
    && (detailPlacement.moreHeader.includes(TASKS_ROLE_PIPELINE) || detailPlacement.pinnedHeader.includes(TASKS_ROLE_PIPELINE)));
  const startPipeline = async (stages: RolePipelineStage[]) => {
    if (!todo) return;
    setPipelineBusy(true);
    setPipelineError("");
    try {
      await startRolePipeline(todo.id, todo.manager, stages, 2);
      announceRolePipelineChange(todo.id);
      setPipelineStarted(true);
      setPipelineDialog(false);
      toast(t("role-pipeline.started"), "ok");
    } catch (e) {
      setPipelineError(errorText(e));
    } finally {
      setPipelineBusy(false);
    }
  };
  const pipelineDialogElement = pipelineDialog && todo ? (
    <Dialog open onClose={() => { if (!pipelineBusy) setPipelineDialog(false); }} title={t("role-pipeline.start_title")} width={520}>
      <div className="flex flex-col gap-3">
        <p className="text-meta leading-snug text-ink-2">{t("role-pipeline.start_hint")}</p>
        {todo.agents?.some((a) => !a.released_at && !a.dismissed_at) && (
          <p data-role-pipeline-live-hint className="rounded-control bg-inset px-3 py-2 text-meta leading-snug text-ink-2">
            {t("role-pipeline.start_live_agent_hint")}
          </p>
        )}
        <Suspense fallback={<Loading />}>
          {/* ui-placement-ok: the Labs role-pipeline stage composer, inside its confirmation dialog */}
          <RolePipelineUpgradeDialog manager={todo.manager} busy={pipelineBusy} onStart={(stages) => void startPipeline(stages)} />
        </Suspense>
        {pipelineError && <p role="alert" className="break-words text-label text-red">{pipelineError}</p>}
      </div>
    </Dialog>
  ) : null;
  const detailFeedback = listed?.notes === undefined && (detail.error != null || (listed && detail.data === null))
    ? <div role="alert" className="flex items-center gap-2 px-4 py-2 text-meta text-ink-2">
        {t("todos.detail_load_failed")}
        {/* retries reading the task panel detail */}
        <Button size="sm" icon="retry" onClick={detail.retry}>{t("todos.retry")}</Button>
      </div>
    : null;
  if (!todo || !st) {
    return (
      <>
        <PanelHeader icon="todo" title={t("assistant-taskpanel.title")} onClose={onClose} />
        {detail.loading ? <div className="p-6"><Loading /></div> : detailFeedback ??
          <div className="p-6 text-[13px] text-ink-2">{t("assistant-taskpanel.gone")}</div>}
      </>
    );
  }
  if (reviewState(todo) === "user_check") {
    return <>
      <PanelHeader icon="todo" title={todo.title} subtitle={t("assistant-taskpanel.report")} actions={boardPlacement.showOpenDetail ? <PanelMore items={[
        // projected core/tasks.open-detail action in verification panel overflow
        { key: "todo-detail", label: t("chat-chatview.todo_label", { title: todo.title }), icon: "todo", onSelect: () => navigate({ name: "todos", id: todo.id, manager: todo.manager }) },
      ]} /> : undefined} onClose={onClose} />
      <div className="min-h-0 flex-1 overflow-y-auto p-4">
        {pipelineRail}
        {detailFeedback}
        <VerificationReport allowDirectCompletion todo={todo} onOpenWorker={(mid, sid) => openPanel({ kind: "agent", mid, sid }, { push: true })} />
        <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} verification /></Suspense>
      </div>
    </>;
  }
  const lead = st.lead;
  const owner = todo.manager ?? manager;
  const linked = agent && todo.agents?.find((a) => a.machine_id === agent.mid && a.session_id === agent.sid);
  const awaitingLink = agent?.awaitingLink && !linked;
  // Rank workers when opening the task or replacing a departed worker. Live status updates can reorder them
  // while the reader is typing in the current conversation.
  const previous = lastAgent && agents.find((a) => a.machine_id === lastAgent.mid && a.session_id === lastAgent.sid);
  const chosen = awaitingLink ? undefined : (linked && agents.includes(linked) ? linked : previous ?? defaultAgent);
  if (chosen && (chosen.machine_id !== lastAgent?.mid || chosen.session_id !== lastAgent.sid)) {
    setLastAgent({ mid: chosen.machine_id, sid: chosen.session_id });
  }
  const target = awaitingLink ? agent : chosen && { mid: chosen.machine_id, sid: chosen.session_id };
  const starting = st.status === "not_started" && (todo.view?.reason === "starting" || !todo.view && startInFlight(todo, plans));
  // the header also stands for the agent shown: after ⌄ picks another, its machine and project, not the lead's
  const shown = target && (sessions[target.mid] ?? []).find((x) => x.session_id === target.sid);
  // The chat header prepends the usage-limit line of the agent it shows, so the status word is not said twice.
  const ask = openAsk(todo);
  const hasStepAction = todo.part_of && todo.view?.section === "needs_you" && ask && !deferred && !decisionDismissed(todo);
  const supersededTarget = todo.start_error ? supersededFailedStartTargets(todos, Date.now()).get(todo.id) : undefined;
  const supersededInfo = supersededSummary(todo, {
    superseded: Boolean(supersededTarget) || isSupersededFailedStart(todo),
    target: supersededTarget,
    todosById: new Map(todos.map((td) => [td.id, td])),
  });
  const effectiveStatus = supersededInfo ? "done" : st.status;
  const head = hasStepAction ? todoStatusLabel(todo, "needs_you") :
    effectiveStatus === "usage_limit" && usageLimitLabel(shown ?? lead) ? "" : starting ? t("assistant-tasks.status_starting") :
      st.supervisorLabel ?? (st.wait ? statusWord(effectiveStatus, st.wait) : todoStatusLabel(todo, effectiveStatus));
  const subtitle = [head, chosen ? place({ ...todo, agents: [chosen] }, shown ?? lead) : place(todo, shown ?? lead)].filter(Boolean).join(" · ");
  const page: Route | undefined = target && { name: "session", mid: target.mid, sid: target.sid };
  const hasSubtasks = derivedNav && (subtasks.length > 0 || (todo.child_summary?.total ?? 0) > 0);
  const taskItems: MenuItem[] = [
    ...(derivedNav && !chosen && boardPlacement.showOpenDetail ? [
      // projected core/tasks.open-detail action in task panel overflow
      { key: "todo-detail", label: t("assistant-taskpanel.open_todo_detail"), icon: "todo" as const, onSelect: () => navigate({ name: "todos", id: todo.id, manager: todo.manager }) },
    ] : []),
    openInWindow(page ?? { name: "todos", id: todo.id, manager: todo.manager }),
    // ui-placement-ok: the registered core/tasks.role-pipeline action, offered only when its placement is visible
    ...(canOfferPipeline ? [new TaskPipelineUpgradeItem(() => { setPipelineError(""); setPipelineDialog(true); })] : []),
    ...(isRemovable(st.status) ? [
      // removes the failed or inactive task from the task panel overflow
      { key: "remove", label: t("assistant-taskpanel.remove_ellipsis"), icon: "trash" as const, danger: true, onSelect: () => removeTaskNow(todo) },
    ] : []),
  ];
  // several agents: the ⌄ beside the title switches between them (iOS #3255)
  const switcher: MenuItem[] = agents.map((a) => {
    const s = (sessions[a.machine_id] ?? []).find((x) => x.session_id === a.session_id);
    const key = `${a.machine_id}/${a.session_id}`;
    return { key, label: s?.title || a.title || a.agent || a.session_id.slice(0, 8), state: s ? stateOf(s) : undefined, checked: chosen === a,
      onSelect: () => openPanel({ kind: "task", todo: todoId, ...(owner ? { manager: owner } : {}), agent: { mid: a.machine_id, sid: a.session_id } }, { replace: true }) };
  });
  // Steps opened from Needs you use the same complete, round-bound action as the tray.
  const stepAction = hasStepAction ? (
    <div className="border-b border-line bg-inset p-2.5">
      <NeedsYouBody item={{ kind: "task", key: todo.id, todo, status: st.status, asks: [], countsOpen: true }} nested />
    </div>
  ) : null;
  const waitInfo = todo.wait != null && <div className="border-b border-line px-4 py-2"><TaskWaitInfo todo={todo} /></div>;
  const detailsButton = boardPlacement.showOpenDetail && (
    <span data-ui-placement={TASKS_OPEN_DETAIL} className="inline-flex">
      {/* renders projected core/tasks.open-detail button in the task panel header */}
      <Button size="sm" tone="quiet" className="touch-hit" expanded={showDetails} aria-controls={detailsId}
        onClick={() => setShowDetails((open) => !open)}>
        {t("assistant-taskpanel.details")}
      </Button>
    </span>
  );
  // what the task's result waits on from the user (#2056), and what its agent last reported, as it wrote it (#3181),
  // over its agent's chat
  const banner = showDetails ? (
    <section id={detailsId} aria-label={t("assistant-taskpanel.details")} className="max-h-[50vh] shrink-0 overflow-y-auto overscroll-contain border-b border-line">
      {pipelineRail}
      {detailFeedback}
      {stepAction}
      <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} /></Suspense>
    </section>
  ) : pipelineRail || detailFeedback || waitInfo || ask || reportText(todo.supervision) || planned?.workspace ? (
    <>
      {pipelineRail}
      {detailFeedback}
      {waitInfo}
      {planned?.workspace && <div className={compactReport ? "border-b border-line px-4 py-1.5" : "border-b border-line px-4 py-2"}><TaskWorkspaceLine task={planned} compact={compactReport} /></div>}
      {stepAction ?? (ask && <TodoAskLine todo={todo} className="border-b border-line bg-inset px-4 py-2.5" />)}
      <LatestReport todo={todo} banner />
    </>
  ) : undefined;
  if (target && compact) {
    const shownSession = shown ?? getSession(target.mid, target.sid);
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <PanelHeader icon="todo" title={todo.title} onClose={onClose} actions={<>
          {detailsButton}
          <SwarmBoardSlot
            mid={target.mid}
            sid={target.sid}
            session={shownSession}
            agentHint={chosen?.agent}
            working={shownSession ? stateOf(shownSession) === "working" : st.status === "working"}
            variant="header"
          />
          {page && <OpenAgentPage page={page} onClose={onClose} />}
          <PanelMore items={taskItems} />
        </>} />
        {banner}
        <ChatBox><ChatView key={`${target.mid}/${target.sid}`} mid={target.mid} sid={target.sid} embedded embeddedPanel="task" swarmInHeader /></ChatBox>
        {pipelineDialogElement}
      </div>
    );
  }
  if (target) {
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <ChatView
          key={`${target.mid}/${target.sid}`}
          mid={target.mid}
          sid={target.sid}
          panel={{ kind: "task", onClose, openPage: page && <OpenAgentPage page={page} onClose={onClose} />, title: todo.title, sub: subtitle, items: taskItems, beside: <>
            {switcher.length > 1 && <AgentSwitch agents={switcher} />}
            {head && <span data-task-panel-status className="ml-1.5 max-w-28 shrink-0 truncate text-label text-ink-3">{head}</span>}
            {detailsButton}
          </> }}
          banner={banner}
        />
        {pipelineDialogElement}
      </div>
    );
  }
  const failure = supersededInfo ? undefined : (st.failure ?? todo.agents?.find((a) => a.start_error)?.start_error);
  return (
    <>
      <PanelHeader icon="todo" title={todo.title} subtitle={subtitle} actions={<PanelMore items={taskItems} />} onClose={onClose} />
      <div className="min-h-0 flex-1 overflow-y-auto">
        {pipelineRail}
        {detailFeedback}
        {planned?.workspace && <div className="border-b border-line px-4 py-2"><TaskWorkspaceLine task={planned} /></div>}
        {stepAction ?? (ask && <TodoAskLine todo={todo} className="border-b border-line bg-inset px-4 py-2.5" />)}
        {supersededInfo && (
          <div data-testid="task-panel-superseded" className="flex flex-col items-start gap-2 p-6 text-meta text-ink-2">
            <div>{supersededInfo.text}</div>
            {supersededInfo.todoId && (
              // opens the covering to-do that superseded this failed start
              <Button size="sm" tone="secondary" testId="task-panel-superseded-open" onClick={() => openTask(supersededInfo.todoId!)}>
                {t("todos.open_covering_todo")}
              </Button>
            )}
          </div>
        )}
        {failure && (
          <div role="alert" className="flex flex-col items-start gap-3 p-6 text-[13px]">
            <div className="font-semibold text-red">{t("assistant-taskpanel.start_failed")}</div>
            <div className="text-ink-2 [overflow-wrap:anywhere]">{failure}</div>
            {st.status === "failed" && failedTask?.error_code === "shell_waiting" && <Suspense fallback={null}><ShellQuestion todo={todo} task={failedTask} className="w-full" /></Suspense>}
            <div className="flex flex-wrap gap-2">
              {/* its launcher can't start there: on the computer's other launcher first (#10365) */}
              {st.status === "failed" && instead && (
                // retries the failed task start on an alternate launcher
                <Button icon="retry" tone="accent" busy={retrying} disabled={retrying} onClick={() => retryOnLauncherNow(todo, instead)} testId="task-retry-launcher">
                  {t("assistant-task-actions.use_launcher_instead", { launcher: instead })}
                </Button>
              )}
              {st.status === "failed" && (
                // retries the failed task start
                <Button icon="retry" busy={retrying} disabled={retrying} onClick={() => retryTaskNow(todo)}>
                  {t("assistant-taskpanel.retry")}
                </Button>
              )}
              {/* removes the failed task */}
              <Button icon="trash" onClick={() => removeTaskNow(todo)}>
                {t("assistant-taskpanel.remove")}
              </Button>
            </div>
          </div>
        )}
        {derivedNav && !supersededInfo && !failure && !starting && hasSubtasks && (
          <ParentSubtasksBody todo={todo} subtasks={subtasks} showOpenDetail={boardPlacement.showOpenDetail} />
        )}
        <Suspense fallback={<Loading />}><TaskPanelDetails todo={todo} hideOrigin={hasSubtasks} /></Suspense>
      </div>
      {pipelineDialogElement}
    </>
  );
}

/** A parent's subtasks in the order its panel lists them: what needs the user, then work going on, then the rest,
 *  the finished last; the latest change first within each. */
export function sortSubtasks(subtasks: readonly Todo[], lookup: ReturnType<typeof useTaskLookup>): Todo[] {
  return [...subtasks].sort((a, b) => {
    const rankDiff = subtaskRank(a, todoStatus(a, lookup)) - subtaskRank(b, todoStatus(b, lookup));
    if (rankDiff !== 0) return rankDiff;
    const tb = Date.parse(b.updated_at || b.created_at || "") || 0;
    const ta = Date.parse(a.updated_at || a.created_at || "") || 0;
    return tb - ta;
  });
}

function subtaskRank(child: Todo, status: string): number {
  if (isClosedForHistory(child) || status === "done") return 3;
  if (status === "needs_you" || status === "interrupted" || status === "failed" || status === "usage_limit") return 0;
  if (status === "working" || status === "waiting" || status === "unread") return 1;
  return 2;
}

function ParentSubtasksBody({ todo, subtasks, showOpenDetail }: { todo: Todo; subtasks: readonly Todo[]; showOpenDetail: boolean }) {
  const lookup = useTaskLookup();
  const allTodos = useStore((s) => s.todos);
  const assistant = useStore((s) => s.assistant);
  const sessionMap = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const originConversation = useMemo(
    () =>
      resolveTodoOriginConversation({
        todo,
        todos: allTodos,
        conversations: assistant?.conversations ?? [],
        sessions: [...Object.values(sessionMap).flat(), ...sessionSummaries],
        main: assistant?.main
          ? { sid: assistant.main, mid: assistant.main_machine_id || assistant.machine_id, manager: assistant.manager }
          : undefined,
      }),
    [todo, allTodos, assistant, sessionMap, sessionSummaries],
  );
  const originRoute = sessionRelationRoute(originConversation);
  const meter = taskSubtaskMeter(todo, subtasks);
  const sorted = useMemo(() => sortSubtasks(subtasks, lookup), [subtasks, lookup]);

  return (
    <div className="min-h-0 space-y-3 border-b border-line px-4 py-3" data-testid="task-panel-subtasks">
      <div className="flex items-center gap-3">
        {meter && (
          <div className="flex min-w-0 flex-1 items-center gap-2">
            <div className="task-count-meter min-w-0 flex-1 overflow-hidden rounded-full bg-field">
              <span className="block h-full origin-left rounded-full bg-accent" style={{ width: `${(meter.value / meter.total) * 100}%` }} />
            </div>
            <span className="shrink-0 text-xs text-ink-2 tabular-nums">{taskMeterLabel("children", meter.value, meter.total)}</span>
          </div>
        )}
        {showOpenDetail && (
          // renders projected core/tasks.open-detail link for the parent task
          <button
            type="button"
            data-ui-placement={TASKS_OPEN_DETAIL}
            data-testid="task-panel-open-detail"
            onClick={() => navigate({ name: "todos", id: todo.id, manager: todo.manager })}
            className="ml-auto inline-flex shrink-0 items-center gap-1 text-xs font-medium text-accent hover:underline"
          >
            {t("assistant-taskpanel.open_todo_detail")}
            <Icon name="chevronRight" size={12} />
          </button>
        )}
      </div>
      {originConversation && originRoute && (
        <a
          href={href(originRoute)}
          data-testid="task-panel-origin-link"
          onClick={(e) => {
            if (e.metaKey || e.ctrlKey || e.shiftKey) return;
            e.preventDefault();
            navigate(originRoute);
          }}
          title={t("todos.detail_origin_label", { title: originConversation.label })}
          className="inline-flex min-w-0 max-w-full items-center gap-1.5 text-xs font-medium text-accent-ink hover:underline"
        >
          <Icon name="chat" size={12} stroke={2} className="shrink-0" />
          <span className="truncate">{t("todos.detail_origin_label", { title: originConversation.label })}</span>
          <Icon name="arrowUpRight" size={11} stroke={2.2} className="shrink-0 opacity-75" />
        </a>
      )}
      {sorted.length > 0 ? (
        <div className="divide-y divide-line overflow-hidden rounded-card border border-line bg-surface">
          {sorted.map((child) => <SubtaskPanelRow key={child.id} child={child} />)}
        </div>
      ) : (
        <div className="flex flex-col items-start gap-3 rounded-card border border-line bg-surface p-4 text-meta text-ink-2">
          <span>{t("assistant-taskpanel.subtasks_empty_hint")}</span>
          {showOpenDetail && (
            <span data-ui-placement={TASKS_OPEN_DETAIL} className="inline-flex">
              {/* renders projected core/tasks.open-detail button in empty subtasks state */}
              <Button icon="todo" onClick={() => navigate({ name: "todos", id: todo.id, manager: todo.manager })}>
                {t("assistant-taskpanel.open_todo_detail")}
              </Button>
            </span>
          )}
        </div>
      )}
    </div>
  );
}

/** A subtask with its Agent's state; it opens the subtask (in the side panel unless `onOpen` says otherwise: the Tasks
 *  page selects it in its tree, #30043). */
export function SubtaskPanelRow({ child, onOpen }: { child: Todo; onOpen?: (child: Todo) => void }) {
  const task = useTaskNow(child);
  const status = task?.status ?? "not_started";
  const finished = isClosedForHistory(child) || status === "done";
  const rowKey = agentRowKey({ live: false, status, lead: task?.lead, todo: true, starting: false });
  const subline = progressLine(child.supervision) || task?.lead?.plan?.current || place(child, task?.lead) || child.done_reason?.trim();
  return (
    // opens a subtask inside the task side panel
    <button
      type="button"
      data-task-panel-subtask={child.id}
      onClick={() => onOpen ? onOpen(child) : openPanel({ kind: "task", todo: child.id }, { push: true })}
      className="flex w-full min-w-0 items-center gap-2.5 px-3 py-2.5 text-left hover:bg-hover"
    >
      <span className="flex w-4 shrink-0 justify-center">
        {finished ? <TaskMark status="done" size={8} /> : <StatusMark state={agentRowMark(rowKey)} size="sm" />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta font-medium text-ink">{child.title}</span>
        {subline && <span className="block truncate text-xs text-ink-2">{subline}</span>}
      </span>
      <span className={cx("shrink-0 text-xs", finished ? "text-ink-3" : agentRowTone(rowKey, task?.wait))}>
        {finished ? TODO_STATUS_INFO.done.label : task?.supervisorLabel ?? agentRowLabel(rowKey, task?.wait)}
      </span>
      <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
    </button>
  );
}

/** Beside the title of a task with several agents: ⌄ switches between them (iOS #3255). */
function AgentSwitch({ agents }: { agents: MenuItem[] }) {
  const pick = useMenu();
  return (
    <>
      {/* switches between Agents linked to this task */}
      <IconButton icon="chevron" label={t("assistant-taskpanel.switch_agent")} onClick={pick.open} active={Boolean(pick.anchor)} className="-ml-1.5 shrink-0" />
      {pick.anchor &&
        // lists Agents linked to this task
        <Menu anchor={pick.anchor} onClose={pick.close} items={agents} width={320} />}
    </>
  );
}

/** An Agent's chat under the panel's own bar, a banner or the role rail: a box of its own that takes the height they
 *  leave. The chat fills its box's whole height, so beside them it would be as tall as the panel and push its composer
 *  past the panel's bottom once it is long enough to scroll (#32531). */
function ChatBox({ children }: { children: ReactNode }) {
  return <div className="flex min-h-0 flex-1 flex-col">{children}</div>;
}

/** The panel header's ⋯ while no agent's chat (and so no chat header) is there yet. */
function PanelMore({ items }: { items: MenuItem[] }) {
  const more = useMenu();
  return (
    <>
      {/* host-protected overflow menu trigger for the task panel header */}
      <IconButton icon="more" label={t("assistant-taskpanel.more")} onClick={more.open} active={Boolean(more.anchor)} />
      {more.anchor &&
        // overflow menu for the task panel header
        <Menu anchor={more.anchor} onClose={more.close} align="right" items={items} />}
    </>
  );
}

/** An agent the main conversation's dock shows that no task stands for (#1113; iOS opens it in the task's sheet): its
 * own chat, whose header is the panel's (its state, title and machine; ⋯ opens it in a new window). */
export function AgentPanel({ mid, sid, onClose }: { mid: string; sid: string; onClose: () => void }) {
  const { ChatView } = useChatSurface();
  const page: Route = { name: "session", mid, sid };
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const todo = useStore((s) => s.todos.find((t) => t.agents?.some((a) => a.machine_id === mid && a.session_id === sid)));
  const pipelineRail = rolesOn && todo
    ? <Suspense fallback={null}><RolePipelineRail todoId={todo.id} manager={todo.manager} title={todo.title} /></Suspense>
    : null;
  // under the workspace's tabs (#30419): a slim bar (the Agent's name, or beside a Persona chat its picker; its own page,
  // ⋯) over its chat, which has no header of its own
  const { compact } = useSidePanelHeader();
  const session = useStore(() => getSession(mid, sid));
  if (compact) return (
    <div className="flex min-h-0 flex-1 flex-col">
      <PanelHeader icon="robot" title={session ? sessionTitle(session) : t("sidepanel.agent")} onClose={onClose}
        actions={<>
          <SwarmBoardSlot
            mid={mid}
            sid={sid}
            session={session}
            working={session ? stateOf(session) === "working" : false}
            variant="header"
          />
          <OpenAgentPage page={page} onClose={onClose} />
          <PanelMore items={[openInWindow(page)]} />
        </>} />
      {pipelineRail}
      <ChatBox><ChatView key={`${mid}/${sid}`} mid={mid} sid={sid} embedded embeddedPanel="agent" swarmInHeader /></ChatBox>
    </div>
  );
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {pipelineRail}
      <ChatBox><ChatView key={`${mid}/${sid}`} mid={mid} sid={sid} panel={{ kind: "agent", onClose, openPage: <OpenAgentPage page={page} onClose={onClose} />, items: [openInWindow(page)] }} /></ChatBox>
    </div>
  );
}

function OpenAgentPage({ page, onClose }: { page: Route; onClose: () => void }) {
  return (
    // navigates from the Agent side panel to the full Agent session page
    <IconButton icon="chat" label={t("sidepanel.open_agent_page")} onClick={() => {
      leaveChat(page, true, getPanel() ?? undefined);
      onClose();
    }} />
  );
}
