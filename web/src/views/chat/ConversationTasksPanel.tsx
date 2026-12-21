import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { lazy, Suspense, useMemo } from "react";
import { t } from "../../i18n";
import { assistantEntries } from "../../lib/assistant-entries";
import { taskInConversation } from "../../lib/task-cards";
import { useFeed } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { defaultManager } from "../../lib/manager-choice";
import { refreshTodos, useStore } from "../../lib/store";
import { reportText } from "../../lib/supervision-more";
import { mostUrgentAgent, type Todo } from "../../lib/todos";
import { Button, Loading } from "../../ui/atoms";
import { PanelHeader } from "../../ui/PanelHeader";
import { Empty } from "../assistant/parts";
import { progressOf, statusOf, TaskMark, useTaskLookup } from "../assistant/Tasks";
import { NeedsYouBody, taskStateLook } from "../assistant/TaskRows";
import { TaskRowFrame, TaskRowLine } from "../assistant/TaskRowFrame";

const RolePipelineMiniRail = lazy(() => import("../assistant/RolePipelineMiniRail"));

export function conversationTasks(todos: readonly Todo[], sid: string, manager: string, fallbackManager: string) {
  // taskInConversation also homes an expired todo_ask_* question in its asking conversation (#1617); the panel's
  // Needs-you half then draws it, while the ordinary rows half excludes anything already in Needs you.
  return todos.filter((todo) => (todo.manager ?? fallbackManager) === manager && taskInConversation(todo, sid));
}

export function ConversationTasksPanel({ sid, manager, onClose }: { sid: string; manager: string; onClose: () => void }) {
  const rpgIcons = useRpgRoleIcons();
  const allTodos = useStore((s) => s.todos);
  const todos = useMemo(
    () => conversationTasks(allTodos, sid, manager, defaultManager()),
    [allTodos, sid, manager],
  );
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const loaded = useStore((s) => s.todosLoaded);
  const error = useStore((s) => s.todosError);
  const lookup = useTaskLookup();
  const plans = useFeed((s) => s.plans);
  const interactions = useStore((s) => s.interactions);
  const deferred = useFeed((s) => s.later);
  const needsYou = useMemo(() => assistantEntries({
    conversation: sid, todos, sessions: [], interactions, plans, feed: [], lookup, deferred,
    cards: todos.map((todo) => ({
      id: `task:${todo.id}`, todo_id: todo.id, at: todo.created_at, updated_at: todo.updated_at, state: "not_started",
    })),
  }).needsYou, [sid, todos, interactions, plans, lookup, deferred]);
  const rows = useMemo(() => {
    const waiting = new Set(needsYou.flatMap((item) => item.kind === "task" ? [item.todo.id] : []));
    return todos.filter((todo) => !waiting.has(todo.id))
      .sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at));
  }, [todos, needsYou]);

  return <>
    <PanelHeader icon="todo" title={t("sidepanel.conversation_tasks")} onClose={onClose} />
    <div className="min-h-0 flex-1 overflow-y-auto p-3">
      {!loaded ? <Loading /> : error && todos.length === 0 ?
        <Empty icon="todo" title={t("todos.load_failed")} action={
          <Button tone="secondary" icon="retry" onClick={() => void refreshTodos()}>{t("todos.retry")}</Button>
        }>{error}</Empty> : rows.length === 0 && needsYou.length === 0 ? <p className="text-sm text-ink-3">{t("sidepanel.conversation_tasks_empty")}</p> :
        <div className="flex flex-col gap-2">
          {needsYou.map((item) => <div key={item.key}>
            <NeedsYouBody item={item} onOpenChat={onClose} />
            {rolesOn && item.kind === "task" && item.todo.role_pipeline && <Suspense fallback={null}><RolePipelineMiniRail todo={item.todo} /></Suspense>}
          </div>)}
          {/* the trays' row, so the panel's two halves are one list and not two shapes (#24888): the row opens the
              task, and the task panel is that Agent's own chat, so the Agent needs no link of its own */}
          {rows.length > 0 && <ul className="divide-y divide-line overflow-hidden rounded-control bg-field">
            {rows.map((todo) => {
              const status = statusOf(todo, lookup, plans);
              const session = mostUrgentAgent(todo, lookup)?.session;
              const summary = todo.wait != null ? todo.wait.reason : reportText(todo.supervision, false) || progressOf(session)?.text || todo.start_error;
              const look = taskStateLook(todo, status, lookup);
              return <li key={todo.id}>
                <TaskRowFrame
                  data-conversation-task={todo.id}
                  onClick={() => openTask(todo.id)}
                  markAttrs={{ "data-task-mark": status }}
                  mark={rpgIcons && (session || todo.agents?.length)
                    ? <rpgIcons.RpgRoleIcon role={rpgIcons.taskRpgRole(session, todo.agents, todos.some((child) => child.part_of === todo.id))} size={20} />
                    : <TaskMark status={status} />}
                  title={todo.title}
                  titleTooltip={todo.title}
                  line={summary ? <TaskRowLine title={summary}>{summary}</TaskRowLine> : undefined}
                  stateAttrs={{ "data-task-status": status }}
                  stateClass={look.tone}
                  state={look.label}
                />
              </li>;
            })}
          </ul>}
        </div>}
    </div>
  </>;
}

