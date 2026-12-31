import { Suspense, useCallback, useMemo, useRef, useState, useEffect, type ReactNode } from "react";
import { useExternalRead } from "../features/external-sources/useExternalRead";
import { resolveTargetTasksCapability, type TargetTasksCapability } from "../features/tasks/target-capability";
import { isTaskConversationUnavailableError, isTasksContractsUnavailableError } from "../features/tasks/errors";
import { taskConversationFilterEnabled } from "../features/tasks/conversation-filter";
import { readLegacyTaskDetail } from "../features/tasks/todo-reads";
import type { TaskSummary } from "../features/tasks/types";
import { t } from "../i18n";
import { api, ApiError } from "../lib/api";
import { lazyPage } from "../lib/lazy-page";
import { stampedHeaders, useChosenManager } from "../lib/manager-choice";
import { useRoster } from "../lib/managers";
import { href, navigate, onLinkClick, type Route } from "../lib/router";
import { getState, hubHas, useStore } from "../lib/store";
import { taskInConversation } from "../lib/task-cards";
import { isPreHandlerRouteAbsent } from "../lib/task-twin";
import { calendarRange, parseDayKey, weekStartDay } from "../lib/todo-calendar";
import { taskSummaryToTodo } from "../lib/todo-domain-wire";
import { todoDueDay, type Todo } from "../lib/todos";
import type { TodosLinkStatus, TodosRoute } from "../lib/todos-split";
import { todosLinkFailure } from "../lib/todos-split-target";
import { Button, IconButton, PageLoading } from "../ui/atoms";
import { Empty } from "../ui/Empty";
import "./tasks/tasks-core.css";

type TasksRoute = Extract<Route, { name: "tasks" }>;
type LegacyTarget = Extract<TargetTasksCapability, { status: "confirmed_legacy" }>;
type SidebarProps = { onToggleSidebar?: () => void };

const DirectionDetail = lazyPage(() => import("../features/external-sources/DirectionDetail").then((m) => m.DirectionDetail), { listed: false });
const TaskDetailView = lazyPage(() => import("./tasks/TaskDetailView").then((m) => m.TaskDetailView), { listed: false });
const RelatedTasksPage = lazyPage(() => import("../pages/related-tasks/RelatedTasksPage").then((m) => m.RelatedTasksPage), { listed: false });

function LinkPage({ title, children, onToggleSidebar }: SidebarProps & { title: string; children: ReactNode }) {
  return (
    <div className="flex h-full min-h-0 flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        <h1 className="text-base font-semibold text-ink">{title}</h1>
      </header>
      {children}
    </div>
  );
}

export function TodosLinkNotice({ status, retry, onToggleSidebar }: SidebarProps & { status: TodosLinkStatus | "failed"; retry?: () => void }) {
  const copy = {
    unknown: t("todos-split.link_unknown"),
    offline: t("tasks-core.offline_title"),
    forbidden: t("todos-split.link_forbidden"),
    failed: t("tasks-core.list_error_title"),
  };
  return (
    <LinkPage title={t("sidebar.nav_tasks")} onToggleSidebar={onToggleSidebar}>
      <div className="flex flex-1 flex-col" role="status">
        <Empty icon="target" title={copy[status]}
          detail={status === "offline" ? t("tasks-core.offline_body") : undefined}
          action={retry && status !== "forbidden" ? <Button className="touch-hit" onClick={retry}>{t("tasks-core.retry")}</Button> : undefined}
        />
      </div>
    </LinkPage>
  );
}

export function LegacyTodosPage({ route, target, onToggleSidebar }: SidebarProps & { route: TodosRoute; target: LegacyTarget }) {
  const { manager } = target;
  const { id } = route;
  const read = useMemo(() => id ? (signal: AbortSignal) => readLegacyTaskDetail({ status: "confirmed_legacy", manager, canWrite: false }, id, signal)
    : null, [manager, id]);
  const item = useExternalRead(read);
  const roster = useRoster();
  if (!id) return <TodoLinkList route={route} manager={manager} onToggleSidebar={onToggleSidebar} />;
  if (item.loading) return <PageLoading />;
  if (item.error) {
    const failure = resolveTargetTasksCapability({ roster, linkManager: manager, readError: item.error }).status;
    return <TodosLinkNotice status={todosLinkFailure(failure)} retry={item.retry} onToggleSidebar={onToggleSidebar} />;
  }
  return (
    <LinkPage title={t("sidebar.nav_todos")} onToggleSidebar={onToggleSidebar}>
      <section className="w-full max-w-3xl self-center overflow-y-auto px-4 py-4">
        <p className="text-meta text-ink-3">{t("todos-split.legacy_readonly")}</p>
        {item.data && (
          <>
            <h2 className="mt-2 break-words text-card-title font-semibold text-ink">{item.data.title}</h2>
            {item.data.done_at && <p className="mt-1 text-meta text-ink-3">{t("tasks-core.filter_done")}</p>}
            {item.data.notes && <p className="mt-3 whitespace-pre-wrap break-words text-sm text-ink">{item.data.notes}</p>}
          </>
        )}
      </section>
    </LinkPage>
  );
}

export function ScopedTasksPage({ route, onToggleSidebar }: SidebarProps & { route: TasksRoute }) {
  const roster = useRoster();
  const selectedManager = useChosenManager();
  const target = resolveTargetTasksCapability({ roster, linkManager: route.manager, selectedManager });
  if (target.status !== "supported") {
    return <TodosLinkNotice status={todosLinkFailure(target.status)} onToggleSidebar={onToggleSidebar} />;
  }
  const { manager, canWrite } = target;
  if (route.id) {
    const back = { ...route, id: undefined };
    return (
      <div className="flex h-full flex-col">
        <TaskDetailView key={JSON.stringify([manager, route.id])} taskId={route.id} manager={manager} canWrite={canWrite}
          onToggleSidebar={onToggleSidebar} onBack={() => navigate(back)} onDeleted={() => navigate(back, true)}
        />
      </div>
    );
  }
  if (route.direction && !route.conversation) {
    return <DirectionDetail key={JSON.stringify([manager, route.direction])} id={route.direction} manager={manager}
      onToggleSidebar={onToggleSidebar} backRoute={{ name: "tasks", manager }}
    />;
  }
  return <TodoLinkList route={route} manager={manager} onToggleSidebar={onToggleSidebar} />;
}

type LinkPageData = { rows: Todo[]; more?: (signal: AbortSignal) => Promise<LinkPageData> };
type CursorPage = { next_cursor?: string; has_more?: boolean };

/** A plain saved list reads one page on demand. Calendar and conversation filters
 * need the complete scoped set, since older managers only filter locally. */
function useTodoLinkRows({ route, manager, relatedRead }: { route: TasksRoute | TodosRoute; manager: string; relatedRead: boolean }) {
  const roster = useRoster();
  const entry = roster?.managers.find((item) => item.id === manager);
  const contracts = entry?.tasks_contracts_v1;
  const { conversation, direction } = route;
  const calendar = route.name === "todos" && route.view === "calendar";
  return useCallback(async (signal: AbortSignal): Promise<LinkPageData> => {
    const headers = stampedHeaders(manager);
    const core = conversation
      ? taskConversationFilterEnabled(getState().features, entry?.online, entry?.tasks_conversation_filter_v1) && contracts !== false
      : contracts === true;
    const load = async (useCore: boolean, cursor: string, seen: Set<string>, signal: AbortSignal): Promise<LinkPageData> => {
      const query: Record<string, string> = useCore ? { limit: "200", include: "owner_rows" } : { fields: "list", limit: "50" };
      if (conversation) query.related_conversation_id = conversation;
      if (cursor) query.cursor = cursor;
      let page: CursorPage;
      let rows: Todo[];
      if (useCore) {
        try {
          const answer = await api<CursorPage & { tasks?: TaskSummary[] }>("/tasks", { headers, query, signal });
          page = answer;
          rows = (answer.tasks ?? []).map((task) => taskSummaryToTodo(task));
        } catch (error) {
          if (cursor || !(isPreHandlerRouteAbsent(error) || isTasksContractsUnavailableError(error) ||
              isTaskConversationUnavailableError(error))) throw error;
          return load(false, "", seen, signal);
        }
      } else {
        const read = () => api<CursorPage & { todos?: Todo[] }>("/todos", { headers, query, signal });
        const answer = await read().catch((error: unknown) => {
          if (cursor || !(error instanceof ApiError && error.status === 501 && error.code === "todos_pagination_unsupported")) throw error;
          delete query.limit;
          return read();
        });
        page = answer;
        rows = answer.todos ?? [];
      }
      const next = page.next_cursor;
      if ((!next && page.has_more) || (next && seen.has(next))) throw new Error("incomplete_todo_list");
      const more = next ? (signal: AbortSignal) => load(useCore, next, new Set(seen).add(next), signal) : undefined;
      return { rows: rows.filter((row) => {
        if (conversation && !useCore && !relatedRead && !taskInConversation(row, conversation) &&
            row.conversation_id !== conversation) return false;
        return !direction || (row.effective_direction_id || row.direction_id) === direction;
      }), more };
    };
    let page = await load(core, "", new Set(), signal);
    if (!calendar && !conversation && !direction) return page;
    const rows = [...page.rows];
    while (page.more) {
      page = await page.more(signal);
      rows.push(...page.rows);
    }
    return { rows };
  }, [manager, conversation, direction, calendar, relatedRead, contracts, entry?.online, entry?.tasks_conversation_filter_v1]);
}

function useLinkHistory(list: ReturnType<typeof useExternalRead<LinkPageData>>) {
  // Keep continuations bound to their first page. A route, owner or capability
  // change invalidates the old chain, even if an in-flight response arrives late.
  const [tail, setTail] = useState<{ first: LinkPageData; page: LinkPageData }>();
  const first = list.data;
  const current = tail && tail.first === first ? tail.page : first;
  const boundary = useRef<HTMLLIElement>(null);
  const [failed, setFailed] = useState<{ first: LinkPageData; error: unknown }>();
  useEffect(() => {
    const more = current?.more;
    if (!first || !current || !more || !boundary.current) return;
    const controller = new AbortController();
    let started = false;
    const load = () => {
      if (started || controller.signal.aborted) return;
      started = true;
      void more(controller.signal).then((page) => {
        if (!controller.signal.aborted) setTail({ first, page: { rows: [...current.rows, ...page.rows], more: page.more } });
      }, (error: unknown) => {
        if (!controller.signal.aborted) setFailed({ first, error });
      });
    };
    const observer = typeof IntersectionObserver === "undefined" ? null : new IntersectionObserver((entries) => {
      if (entries.some((item) => item.isIntersecting)) load();
    }, { root: boundary.current.parentElement });
    if (observer) observer.observe(boundary.current);
    else load();
    return () => { observer?.disconnect(); controller.abort(); };
  }, [first, current]);
  const error = list.error ?? (failed?.first === first ? failed?.error : undefined);
  return { current, boundary, list: { ...list, error } };
}

/** Core's flat task list has no conversation filter on older Managers. On a capable one the saved conversation page
 *  reads it directly (#34745); otherwise the existing scoped Manager projection is used: a conversation's address
 *  draws it as a page of its own (#32798), on a Manager without Core Tasks too (read only), and the other saved links
 *  as a plain list. */
function TodoLinkList({ route, manager, onToggleSidebar }: SidebarProps & { route: TasksRoute | TodosRoute; manager: string }) {
  const roster = useRoster();
  const { conversation } = route;
  const relatedRead = useStore((s) => hubHas(s.features, "todo_related_conversation"));
  // the store's task list when the latest read began: the conversation's page re-reads a change made while it was out
  const readFrom = useRef<readonly Todo[]>(undefined);
  const readRows = useTodoLinkRows({ route, manager, relatedRead });
  const read = useCallback(async (signal: AbortSignal) => {
    readFrom.current = getState().todos;
    return readRows(signal);
  }, [readRows]);
  const reread = useCallback(async (signal: AbortSignal) => (await read(signal)).rows, [read]);
  const { current, boundary, list } = useLinkHistory(useExternalRead(read));
  if (list.loading) return <PageLoading />;
  if (list.error) {
    const failure = resolveTargetTasksCapability({ roster, linkManager: manager, readError: list.error }).status;
    return <TodosLinkNotice status={todosLinkFailure(failure)} retry={list.retry} onToggleSidebar={onToggleSidebar} />;
  }
  const calendar = route.name === "todos" && route.view === "calendar";
  const rows = current?.rows ?? [];
  if (conversation && !calendar) {
    return (
      <Suspense fallback={<PageLoading />}>
        <RelatedTasksPage route={{ ...route, conversation }} manager={manager} rows={rows} reread={reread} readFrom={readFrom.current} onToggleSidebar={onToggleSidebar} />
      </Suspense>
    );
  }
  const visible = calendar ? rowsInCalendar(rows, route) : rows;
  return (
    <LinkPage title={t(route.name === "todos" ? "sidebar.nav_todos" : "sidebar.nav_tasks")} onToggleSidebar={onToggleSidebar}>
      {route.name === "todos" && <p className="px-4 pb-2 text-meta text-ink-3">{t("todos-split.legacy_readonly")}</p>}
      {visible.length ? (
        <ul className="w-full max-w-3xl self-center overflow-y-auto px-4">
          {visible.map((row, index) => {
            const link = { ...route, id: row.id, manager };
            return (
              <li ref={index === visible.length - 1 ? boundary : undefined} key={row.id} className="border-b border-line">
                <a href={href(link)} onClick={(e) => onLinkClick(e, link)}
                  className="touch-hit flex items-center gap-2 rounded-control px-2 text-sm text-ink hover:bg-hover">
                  <span className="min-w-0 break-words">{row.title}</span>
                  {row.done_at && <span className="shrink-0 text-meta text-ink-3">{t("tasks-core.filter_done")}</span>}
                </a>
              </li>
            );
          })}
        </ul>
      ) : <Empty icon="target" title={t("todos.empty_title")} />}
    </LinkPage>
  );
}

function rowsInCalendar(rows: Todo[], route: TodosRoute) {
  const [from, to] = calendarRange(route.mode ?? "week", parseDayKey(route.date) ?? Date.now(), weekStartDay());
  return rows.filter((row) => {
    const due = row.due_at ? Date.parse(row.due_at) : todoDueDay(row);
    return due !== undefined && due >= from && due < to;
  });
}
