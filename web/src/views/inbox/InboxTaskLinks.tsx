import { useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
import { t } from "../../i18n";
import { deleteExternalBinding } from "../../features/external-sources/api";
import { confirmInboxItemTaskLink, unlinkInboxItemFromTask } from "../../features/tasks/api";
import { useTodoDetail } from "../../features/tasks/todo-reads";
import { errorText } from "../../lib/api";
import { useKnownDefault } from "../../lib/manager-choice";
import { href, onLinkClick, type Route } from "../../lib/router";
import { useStore } from "../../lib/store";
import { type InboxItem, type InboxLinkedTask, type InboxTodoForward } from "../../lib/inbox";
import { refreshInboxItem } from "../../lib/inbox-more";
import { hasInboxWorkProjection, inboxWorkRoute, useInboxWorkScope, type InboxWorkKind, type InboxWorkScope } from "../../lib/inbox-work";
import { explicitTodoItemType, type Todo } from "../../lib/todos";
import { Button, cx, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { openRebindTaskDialog } from "./InboxTaskDialogsHost";

export function todoForwardLabel(status: InboxTodoForward["status"]): string {
  switch (status) {
    case "queued":
      return t("inbox-inboxdetail.forward_queued");
    case "resumed":
      return t("inbox-inboxdetail.forward_resumed");
    case "fallback":
      return t("inbox-inboxdetail.forward_fallback");
    case "failed":
      return t("inbox-inboxdetail.forward_failed");
    default:
      return t("inbox-inboxdetail.forward_forwarded");
  }
}

function todoForwardReason(reason: string): string {
  switch (reason) {
    case "parked":
      return t("inbox-inboxdetail.forward_reason_parked");
    case "no bound agent on to-do":
      return t("inbox-inboxdetail.forward_reason_unlinked");
    case "no_live_agent":
    case "no usable bound agent":
      return t("inbox-inboxdetail.forward_reason_unavailable");
    case "stopped":
    case "the bound Agent is stopped":
      return t("inbox-inboxdetail.forward_reason_stopped");
    case "offline":
      return t("inbox-inboxdetail.forward_reason_offline");
    default:
      return reason;
  }
}

export type InboxRouteClick = (event: ReactMouseEvent, route: Route) => void;

export interface InboxTaskLinksProps {
  item: InboxItem;
  /** Explicit to-dos let a controlled panel own the data without reading the default store. */
  todos?: Todo[];
  /** Explicit manager identity for a controlled panel without the default manager-choice store. */
  defaultManager?: string;
  /** Builds a link address without using the default router. */
  resolveHref?: (route: Route) => string;
  /** Receives link activation while preserving the original event for modifier-key handling. */
  onRouteClick?: InboxRouteClick;
  scope?: InboxWorkScope;
  /** Optional refresh callback for controlled panels after link governance mutations. */
  onRefresh?: () => void | Promise<void>;
  /** Optional rebind opener for controlled panels that manage dialogs themselves. */
  onRebind?: (task: InboxLinkedTask) => void;
}

interface InboxTaskLinksViewProps extends InboxTaskLinksProps {
  todos: Todo[];
  defaultManager: string;
  resolveHref: (route: Route) => string;
  onRouteClick: InboxRouteClick;
}

function isControlled(props: InboxTaskLinksProps): props is Required<Pick<InboxTaskLinksProps, "todos" | "defaultManager" | "resolveHref" | "onRouteClick">> & InboxTaskLinksProps {
  return props.todos !== undefined && props.defaultManager !== undefined && Boolean(props.resolveHref) && Boolean(props.onRouteClick);
}

/** The business task and its current workers, separate from the Inbox's draft-processing chat. */
export function InboxTaskLinks(props: InboxTaskLinksProps) {
  if (isControlled(props)) {
    return <InboxTaskLinksView {...props} />;
  }
  return <DefaultInboxTaskLinks {...props} />;
}

function DefaultInboxTaskLinks(props: InboxTaskLinksProps) {
  const knownDefault = useKnownDefault();
  const itemScope = useInboxWorkScope()(props.item.manager);
  const scope = props.scope ?? itemScope;
  const projected = scope.tasksKernel && hasInboxWorkProjection(props.item, scope);
  const storedTodos = useStore((s) => projected || props.todos !== undefined ? undefined : s.todos);
  const todos = props.todos ?? storedTodos ?? [];
  const fallback = props.defaultManager ?? knownDefault;
  const manager = props.item.manager ?? fallback;
  const agentTodoId = props.item.agent?.todo_id;
  const forwarded = props.item.todo_forward;
  const missing = (id: string | undefined) => id && !projected && props.todos === undefined &&
    !(forwarded?.todo_id === id && forwarded?.todo_title) &&
    !todos.some((todo) => todo.id === id && (todo.manager ?? fallback) === manager) ? id : undefined;
  const agentTodo = useTodoDetail(missing(agentTodoId), manager || undefined).data;
  const forwardedTodo = useTodoDetail(
    forwarded?.todo_id === agentTodoId ? undefined : missing(forwarded?.todo_id), manager || undefined,
  ).data;
  const details = [agentTodo, forwardedTodo].filter((todo): todo is Todo => Boolean(todo));
  return (
    <InboxTaskLinksView
      {...props}
      defaultManager={fallback}
      todos={details.length ? [...todos, ...details] : todos}
      scope={scope}
      resolveHref={props.resolveHref ?? href}
      onRouteClick={props.onRouteClick ?? onLinkClick}
    />
  );
}

interface WorkLink {
  id: string;
  kind: InboxWorkKind;
  title: string;
  todo?: Todo;
  task?: InboxLinkedTask;
}

function legacyLinks(item: InboxItem, todos: Todo[], defaultManager: string, tasksKernel?: boolean): WorkLink[] {
  const id = item.agent?.todo_id;
  const fwd = item.todo_forward;
  const linked = todos.filter((x) => (x.manager ?? defaultManager) === (item.manager ?? defaultManager) && (x.inbox_item === item.id || x.id === id || (fwd && x.id === fwd.todo_id)));
  const tasks: { id: string; todo?: Todo }[] = linked.map((todo) => ({ id: todo.id, todo }));
  if (id && !tasks.some((x) => x.id === id)) tasks.push({ id });
  if (fwd?.todo_id && !tasks.some((x) => x.id === fwd.todo_id)) tasks.push({ id: fwd.todo_id });
  return tasks.map(({ id: taskID, todo }) => ({
    id: taskID,
    kind: tasksKernel && explicitTodoItemType(todo?.item_type) === "personal" ? "personal" : "task",
    title: todo?.title || (fwd?.todo_id === taskID ? fwd.todo_title : undefined) || taskID,
    todo,
  }));
}

type PendingLinkAction = {
  taskId: string;
  action: "confirm" | "unlink";
};

export function isSuggestedTaskLink(task: InboxLinkedTask): boolean {
  return task.via !== "entity" && task.link_state === "suggested";
}

function isSafeRouteSegment(value: string | undefined): value is string {
  if (!value || value === "." || value === "..") return false;
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) return false;
  }
  return true;
}

/** Session deep-link route for a task's Leader conversation, when both machine and session IDs are valid route segments. */
export function taskLeaderRoute(task: InboxLinkedTask): Route | undefined {
  const mid = task.leader_machine_id?.trim();
  const sid = task.leader_session_id?.trim();
  return isSafeRouteSegment(mid) && isSafeRouteSegment(sid) ? { name: "session", mid, sid } : undefined;
}

function progressUrgency(state?: InboxLinkedTask["progress_state"]): number {
  switch (state) {
    case "waiting_on_you":
      return 4;
    case "stuck":
      return 3;
    case "done_for_review":
      return 2;
    case "working":
      return 1;
    default:
      return 0;
  }
}

function progressTimestamp(at?: string): number {
  const raw = at?.trim();
  if (!raw) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(raw);
  return Number.isNaN(parsed) ? Number.NEGATIVE_INFINITY : parsed;
}

function outranksConfirmedTask(candidate: InboxLinkedTask, current: InboxLinkedTask): boolean {
  const candidateActive = candidate.phase !== "done" && candidate.phase !== "cancelled";
  const currentActive = current.phase !== "done" && current.phase !== "cancelled";
  if (candidateActive !== currentActive) return candidateActive;

  const candidateUrgency = progressUrgency(candidate.progress_state);
  const currentUrgency = progressUrgency(current.progress_state);
  if (candidateUrgency !== currentUrgency) return candidateUrgency > currentUrgency;

  const candidateFollowing = candidate.following === true;
  const currentFollowing = current.following === true;
  if (candidateFollowing !== currentFollowing) return candidateFollowing;

  const candidateAt = progressTimestamp(candidate.progress_at);
  const currentAt = progressTimestamp(current.progress_at);
  if (candidateAt !== currentAt) return candidateAt > currentAt;

  return false;
}

/** Selects the highest-priority confirmed linked task carrying a non-blank read-time `status_line` (never `suggested`). */
export function primaryConfirmedTaskProgress(item: InboxItem): { task: InboxLinkedTask; statusLine: string } | undefined {
  let best: { task: InboxLinkedTask; statusLine: string } | undefined;
  for (const task of item.linked_tasks ?? []) {
    if (isSuggestedTaskLink(task)) continue;
    const statusLine = task.status_line?.trim();
    if (!statusLine) continue;
    if (!best || outranksConfirmedTask(task, best.task)) {
      best = { task, statusLine };
    }
  }
  return best;
}

export function taskProgressTone(state?: InboxLinkedTask["progress_state"], muted = false): string {
  if (muted) return "text-ink-3";
  switch (state) {
    case "waiting_on_you":
      return "text-status-needs-ink";
    case "done_for_review":
      return "text-green";
    case "stuck":
      return "text-red";
    case "working":
      return "text-ink-2";
    default:
      return "text-ink-3";
  }
}

export function TaskProgressIcon({ state, muted = false }: { state?: InboxLinkedTask["progress_state"]; muted?: boolean }) {
  switch (state) {
    case "working":
      return <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", muted ? "bg-ink-3" : "bg-orange")} />;
    case "waiting_on_you":
      return <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", muted ? "bg-ink-3" : "bg-status-needs")} />;
    case "done_for_review":
      return <Icon name="check" size={11} stroke={2.4} className={cx("shrink-0", muted ? "text-ink-3" : "text-green")} />;
    case "stuck":
      return <Icon name="warning" size={11} className={cx("shrink-0", muted ? "text-ink-3" : "text-red")} />;
    default:
      return <Icon name="todo" size={11} className="shrink-0 text-ink-3" />;
  }
}

/** Leader badge for a linked task: clickable session deep-link when machine+session IDs exist, quiet badge otherwise. */
export function TaskLeaderBadge({
  task,
  resolveHref,
  onRouteClick,
  surface = false,
}: {
  task: InboxLinkedTask;
  resolveHref: (route: Route) => string;
  onRouteClick: InboxRouteClick;
  surface?: boolean;
}) {
  const leaderName = task.leader_name?.trim() || undefined;
  const leaderRoute = taskLeaderRoute(task);
  if (!leaderName && !leaderRoute) return null;
  const displayName = leaderName ?? t("inbox-inboxdetail.leader_session");
  const base = cx(
    "inline-flex h-5 max-w-full shrink-0 items-center gap-1 rounded-full px-1.5 text-submeta font-medium text-ink-2 shadow-hairline",
    surface ? "bg-surface" : "bg-inset",
  );
  if (leaderRoute) {
    const ariaLabel = leaderName
      ? t("inbox-inboxdetail.open_leader_session", { name: leaderName })
      : t("inbox-inboxdetail.open_leader_session_unnamed");
    return (
      <a
        href={resolveHref(leaderRoute)}
        onClick={(e) => {
          e.stopPropagation();
          onRouteClick(e, leaderRoute);
        }}
        aria-label={ariaLabel}
        title={leaderName ? ariaLabel : undefined}
        className={cx(base, "transition-colors hover:bg-hover hover:text-ink focus-visible:rounded-full!")}
        data-task-leader={displayName}
        data-task-leader-link={task.id}
      >
        <Icon name="agent" size={11} className="shrink-0 text-ink-3" />
        <span className="truncate">{displayName}</span>
        <Icon name="chevronRight" size={10} stroke={2.4} className="shrink-0 opacity-70" />
      </a>
    );
  }
  return (
    <span className={base} data-task-leader={displayName}>
      <Icon name="agent" size={11} className="shrink-0 text-ink-3" />
      <span className="truncate">{displayName}</span>
    </span>
  );
}

function InboxTaskLinksView({ item, todos, defaultManager, resolveHref, onRouteClick, scope, onRefresh, onRebind }: InboxTaskLinksViewProps) {
  const [pendingByKey, setPendingByKey] = useState<Record<string, PendingLinkAction>>({});
  const inFlightRef = useRef(new Set<string>());
  const fwd = item.todo_forward;
  const projectedTasks = item.linked_tasks ?? [];
  const orderedTasks = [
    ...projectedTasks.filter((task) => !isSuggestedTaskLink(task)),
    ...projectedTasks.filter((task) => isSuggestedTaskLink(task)),
  ];
  const links: WorkLink[] = scope?.tasksKernel && hasInboxWorkProjection(item, scope) ? [
    ...orderedTasks.map((task): WorkLink => ({ id: task.id, kind: "task", title: task.title, task })),
    ...(item.linked_personal_todos ?? []).map((todo): WorkLink => ({ id: todo.id, kind: "personal", title: todo.title })),
  ] : legacyLinks(item, todos, defaultManager, scope?.tasksKernel);
  if (!links.length && !fwd) return null;

  const manager = scope?.manager || item.manager || defaultManager;
  const currentKey = `${manager}\u0000${item.id}`;
  const currentPending = pendingByKey[currentKey];
  const isBusy = Boolean(currentPending);
  const refreshLinks = async (targetManager: string) => {
    if (onRefresh) await onRefresh();
    else await refreshInboxItem(targetManager ? { ...item, manager: targetManager } : item);
  };
  const clearPending = (actionKey: string) => {
    inFlightRef.current.delete(actionKey);
    setPendingByKey((prev) => {
      if (!(actionKey in prev)) return prev;
      const next = { ...prev };
      delete next[actionKey];
      return next;
    });
  };

  const confirmLink = async (task: InboxLinkedTask) => {
    const actionKey = currentKey;
    const actionManager = manager;
    if (inFlightRef.current.has(actionKey)) return;
    inFlightRef.current.add(actionKey);
    setPendingByKey((prev) => ({ ...prev, [actionKey]: { taskId: task.id, action: "confirm" } }));
    let ok = false;
    try {
      await confirmInboxItemTaskLink(task.id, item.id, actionManager);
      ok = true;
    } catch (e) {
      toast(t("inbox-inboxdetail.confirm_task_failed", { error: errorText(e) }), "error");
    }
    try {
      await refreshLinks(actionManager);
      if (ok) toast(t("inbox-inboxdetail.confirmed_task_toast", { title: task.title }), "ok");
    } catch (e) {
      if (ok) toast(t("inbox-inboxdetail.refresh_links_failed", { error: errorText(e) }), "error");
    } finally {
      clearPending(actionKey);
    }
  };

  const unlink = async (task: InboxLinkedTask) => {
    const actionKey = currentKey;
    const actionManager = manager;
    if (inFlightRef.current.has(actionKey)) return;
    inFlightRef.current.add(actionKey);
    const suggested = isSuggestedTaskLink(task);
    setPendingByKey((prev) => ({ ...prev, [actionKey]: { taskId: task.id, action: "unlink" } }));
    let ok = false;
    try {
      if (task.via === "entity" && task.binding_id) await deleteExternalBinding(actionManager, task.binding_id);
      await unlinkInboxItemFromTask(task.id, item.id, actionManager);
      ok = true;
    } catch (e) {
      toast(t(suggested ? "inbox-inboxdetail.dismiss_task_failed" : "inbox-inboxdetail.unlink_task_failed", { error: errorText(e) }), "error");
    }
    try {
      await refreshLinks(actionManager);
    } catch (e) {
      if (ok) toast(t("inbox-inboxdetail.refresh_links_failed", { error: errorText(e) }), "error");
    } finally {
      clearPending(actionKey);
    }
  };

  const startRebind = (task: InboxLinkedTask) => {
    if (inFlightRef.current.has(currentKey)) return;
    if (onRebind) {
      onRebind(task);
      return;
    }
    openRebindTaskDialog(item, task, { manager: manager || undefined, onRefresh });
  };

  const layout = "flex min-w-0 max-w-full items-center gap-1.5 rounded-control text-xs";
  const link = cx(layout, "text-accent hover:underline focus-visible:outline-2 focus-visible:outline-accent");
  const suggestedLink = cx(layout, "text-ink-2 hover:text-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent");
  const reason = fwd?.reason && todoForwardReason(fwd.reason);
  return (
    <div className="mt-3 flex flex-col items-start gap-1.5" data-inbox-task-links>
      {fwd && (
        <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5 text-xs" data-inbox-todo-forward={fwd.status}>
          <span className={cx("shrink-0 rounded-chip bg-field px-1.5 py-0.5 text-submeta font-medium", fwd.status === "failed" ? "text-red" : "text-ink-2")}>
            {todoForwardLabel(fwd.status)}
          </span>
          {reason && <span className="min-w-0 break-words text-ink-3" title={reason}>{reason}</span>}
        </div>
      )}
      {links.map(({ id, kind, title, todo, task }) => {
        const current = todo?.lineage?.filter((x) => x.current);
        // A current lineage supersedes previous workers, even while the next Agent is starting.
        const agents = current?.length ? current.flatMap((x) => x.machine && x.session_id ? [{
          machine: x.machine, session: x.session_id,
          title: todo?.agents?.find((a) => a.session_id === x.session_id && a.machine_id === x.machine)?.title || x.agent || x.session_id,
        }] : []) : (todo?.agents ?? []).filter((x) => !x.released_at && !x.start_error).map((x) => ({ machine: x.machine_id, session: x.session_id, title: x.title || x.session_id }));
        const route = inboxWorkRoute(id, scope, kind);
        const isEntity = task?.via === "entity";
        const suggested = Boolean(task && isSuggestedTaskLink(task));
        const label = suggested
          ? undefined
          : t(kind === "personal" ? "inbox-inboxdetail.linked_personal_todo" : scope?.tasksKernel ? "inbox-inboxdetail.linked_task" : "inbox-inboxdetail.legacy_linked_task");
        const content = <>
            <Icon name="todo" size={13} />{label && <span className="shrink-0">{label}</span>}
            <span className="truncate">{title}</span>
        </>;
        const canGovern = Boolean(task && scope?.tasksInbox);
        const canStopFollowing = Boolean(canGovern && isEntity && task!.binding_id);
        const canConfirm = Boolean(canGovern && suggested);
        // Item-level /rebind only mutates task_links and does not remove live external_bindings,
        // so entity-bound links only expose Stop following to avoid leaving orphan via="entity" bindings.
        const canRebind = Boolean(canGovern && !isEntity);
        const canUnlink = Boolean(canGovern && !isEntity);
        const confirming = isBusy && currentPending?.taskId === task?.id && currentPending.action === "confirm";
        const unlinking = isBusy && currentPending?.taskId === task?.id && currentPending.action === "unlink";
        const statusLine = task?.status_line?.trim() || undefined;
        return <div key={`${kind}:${id}`} className="contents">
          <div
            role={kind === "task" ? "group" : undefined}
            aria-label={kind === "task" ? title : undefined}
            className={cx(
              "flex min-w-0 max-w-full flex-col items-start gap-1",
              suggested && "rounded-control border border-dashed border-line bg-inset px-2 py-1",
            )}
            data-inbox-task-link={kind === "task" ? id : undefined}
            data-link-state={task ? (suggested ? "suggested" : "confirmed") : undefined}
            data-link-via={task?.via}
          >
            <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
              {suggested && <Pill tone="orange">{t("inbox-inboxdetail.suggested_task")}</Pill>}
              {route
                ? <a href={resolveHref(route)} onClick={(e) => onRouteClick(e, route)} className={suggested ? suggestedLink : link}>{content}</a>
                : <span className={cx(layout, "text-ink-2")}>{content}</span>}
              {!suggested && task?.following && <Pill>{t("inbox-inboxdetail.following_task")}</Pill>}
              {task && <TaskLeaderBadge task={task} resolveHref={resolveHref} onRouteClick={onRouteClick} surface={suggested} />}
              {canConfirm && task && (
                <Button
                  size="sm"
                  tone="secondary"
                  busy={confirming}
                  disabled={isBusy}
                  data-task-action="confirm"
                  onClick={() => void confirmLink(task)}
                >
                  {t("inbox-inboxdetail.confirm_task_link")}
                </Button>
              )}
              {canRebind && task && (
                <Button
                  size="sm"
                  tone="quiet"
                  disabled={isBusy}
                  data-task-action="rebind"
                  onClick={() => startRebind(task)}
                >
                  {t("inbox-inboxdetail.rebind_task_link")}
                </Button>
              )}
              {canUnlink && task && (
                <Button
                  size="sm"
                  tone="quiet"
                  busy={unlinking}
                  disabled={isBusy}
                  data-task-action={suggested ? "dismiss" : "unlink"}
                  onClick={() => void unlink(task)}
                >
                  {t(suggested ? "inbox-inboxdetail.dismiss_task_link" : "inbox-inboxdetail.unlink_task")}
                </Button>
              )}
              {canStopFollowing && task && (
                <Button
                  size="sm"
                  tone="quiet"
                  busy={unlinking}
                  disabled={isBusy}
                  data-task-action="stop-following"
                  onClick={() => void unlink(task)}
                >
                  {t("inbox-inboxdetail.stop_following")}
                </Button>
              )}
            </div>
            {task && statusLine && (
              <p
                className={cx("flex min-w-0 max-w-full items-center gap-1.5 text-submeta", taskProgressTone(task.progress_state, suggested))}
                data-task-status-line={task.progress_state || "plain"}
                title={statusLine}
              >
                <TaskProgressIcon state={task.progress_state} muted={suggested} />
                <span className="min-w-0 truncate">{statusLine}</span>
              </p>
            )}
          </div>
          {agents.map((agent) => {
            const route: Route = { name: "session", mid: agent.machine, sid: agent.session };
            return <a key={`${agent.machine}/${agent.session}`} href={resolveHref(route)} onClick={(e) => onRouteClick(e, route)} className={link}>
              <Icon name="agent" size={13} /><span className="shrink-0">{t("inbox-inboxdetail.linked_agent")}</span>
              <span className="truncate">{agent.title}</span>
            </a>;
          })}
        </div>;
      })}
    </div>
  );
}
