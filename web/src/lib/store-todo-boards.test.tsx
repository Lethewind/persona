// @vitest-environment jsdom
import { conversationID, todoID } from "./ids-wire";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { MANAGER_HEADER } from "./manager-choice";
import { setTodoSeen } from "./todo-seen";
import { useTodoRead } from "./todo-owner-needs";
import { dropTodo } from "../features/tasks/todo-actions";
import { connect, getState, onHubEvent, patchAssistant, putTodo, refreshAssistant, refreshTodos, reset } from "./store";
import { deleteTodo, updateTodo, type Todo } from "./todos";
import type { TodoBoardProjection, TodoBoardRead, TodoBoardSectionKey, TodoReadCapabilities, TodoReadMetadata } from "./todo-board-wire";

const row = (id: string, manager = "assistant", fields: Partial<Todo> = {}): Todo =>
  ({ id, manager, title: id, created_at: "", updated_at: "", ...fields });

function board(open: Todo[], review: Todo[] = [], needs: Todo[] = []): TodoBoardProjection {
  const rows = [...open, ...review, ...needs];
  const group = (key: TodoBoardSectionKey, todos: Todo[]) =>
    ({ key, total_count: todos.length, visible_count: todos.length, entries: todos.map((t) => ({ todo_id: todoID(t.id) })) });
  return {
    status_groups: [group("needs_you", needs), group("pending_review", review), group("todo", open), group("done", [])],
    direction_groups: [{
      direction_id: conversationID(""), todo_ids: rows.map((t) => todoID(t.id)),
      counts: { needs_you: needs.length, pending_review: review.length, total: rows.length, in_progress: 0, waiting: 0, done: 0 },
    }],
    sidebar_tree: rows.map((t) => ({
      todo_id: todoID(t.id), section: review.includes(t) ? "pending_review" : needs.includes(t) ? "needs_you" : "todo",
      item_type: "personal", folded_count: 0, active_count: Number(review.includes(t)), needs_you_count: Number(needs.includes(t)),
    })),
    counts: { can_wait: 0, cancelled: 0,
      needs_you: needs.length, pending_review: review.length, open_total: rows.length,
      todo: open.length, in_progress: 0, waiting: 0, someday: 0, done: 0,
    },
  };
}

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => { resolve = done; });
  return { promise, resolve };
}

class Socket {
  static OPEN = 1;
  static latest: Socket;
  readyState = Socket.OPEN;
  onmessage?: (event: { data: string }) => void;
  constructor() { Socket.latest = this; }
  send() {}
  close() {}
  push(msg: unknown) { this.onmessage?.({ data: JSON.stringify(msg) }); }
}

const combined = (
  revision: string, todos: Todo[], projection?: TodoBoardProjection, scopes?: Record<string, TodoBoardProjection>,
  metadata?: Partial<TodoBoardRead & TodoReadMetadata>,
) => Response.json({ todos, board: projection, boards_by_manager: scopes, ...metadata }, { headers: { ETag: `W/"${revision}"`, "X-Persona-Todos-Revision": revision } });
const scope = (id: string) => ({ id, several: true, manager: null, has: (manager?: string) => manager === id });
const selected = (id: string, enabled = true) => Object.assign(getState(), { assistant: { main: "main", conversations: [], manager: id, todos_v2: enabled } });
let host: HTMLElement, root: Root;
const rendered: Array<{ id: string; rows: string[]; entries: string[] } | null> = [];
function BoardProbe({ id }: { id: string }) {
  const { board: projection } = useTodoRead(scope(id));
  rendered.push(projection ? {
    id, rows: getState().todos.filter((t) => t.manager === id).map((t) => t.id),
    entries: projection.status_groups.flatMap((g) => g.entries.map((e) => e.todo_id)),
  } : null);
  return null;
}

beforeEach(() => {
  reset();
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("WebSocket", Socket);
  host = document.createElement("div");
  root = createRoot(host);
  rendered.length = 0;
});
afterEach(async () => {
  await act(async () => root.unmount());
  reset();
  vi.unstubAllGlobals();
});

it("applies each manager's rows and board in the same revision, with no scoped GET or downgrade", async () => {
  const a = row("primary");
  const b = row("secondary", "other");
  const created = row("new", "other");
  const late = deferred<Response>();
  let reply = combined("1", [a, b], board([a, b]), { assistant: board([a]), other: board([b]) });
  const reads = vi.fn(async () => reply);
  vi.stubGlobal("fetch", reads);
  await refreshTodos();
  selected("other");
  await act(async () => root.render(<BoardProbe id="other" />));
  expect(rendered.at(-1)).toEqual({ id: "other", rows: [b.id], entries: [b.id] });

  let stale!: Promise<void>;
  reads.mockImplementationOnce(() => late.promise);
  await act(async () => { stale = refreshTodos(); });
  reply = combined("2", [a, b, created], board([a, b, created]), { assistant: board([a]), other: board([b, created]) });
  await act(async () => refreshTodos({ invalidate: true }));
  await act(async () => { late.resolve(combined("1", [a, b], board([a, b]), { assistant: board([a]), other: board([b]) })); await stale; });
  expect(rendered).not.toContain(null);
  expect(rendered.at(-1)).toEqual({ id: "other", rows: [b.id, created.id], entries: [b.id, created.id] });
  selected("assistant");
  await act(async () => root.render(<BoardProbe id="assistant" />));
  expect(rendered.at(-1)).toEqual({ id: "assistant", rows: [a.id], entries: [a.id] });
  expect(reads).toHaveBeenCalledTimes(3);
});

it("fills a legacy scoped board and rejects its reply after an atomic projection arrives", async () => {
  const a = row("primary");
  const b = row("new");
  let reply = combined("legacy", [a], board([a]));
  let pending: ReturnType<typeof deferred<Response>> | undefined;
  const reads = vi.fn(async (_url: string, init?: RequestInit) =>
    new Headers(init?.headers).has(MANAGER_HEADER)
      ? pending?.promise ?? combined("legacy-scope", [a], board([a])) : reply.clone());
  vi.stubGlobal("fetch", reads);
  await refreshTodos();
  selected("assistant");
  await act(async () => root.render(<BoardProbe id="assistant" />));
  await act(async () => vi.waitFor(() => expect(getState().scopedTodoBoard?.board?.counts.todo).toBe(1)));
  const scoped = reads.mock.calls.find(([, init]) => new Headers(init?.headers).has(MANAGER_HEADER));
  // Without the task-workspace module feature the scoped read keeps the legacy /todos transport.
  expect(scoped?.[0]).toBe("/api/v1/todos?closed_limit=20&fields=list");
  expect(rendered.at(-1)).toEqual({ id: "assistant", rows: [a.id], entries: [a.id] });

  pending = deferred<Response>();
  await act(async () => refreshTodos());
  await vi.waitFor(() => expect(reads).toHaveBeenCalledTimes(4));
  expect(rendered.at(-1)).toEqual({ id: "assistant", rows: [a.id], entries: [a.id] });
  reply = combined("atomic", [a, b], board([a, b]), { assistant: board([a, b]) });
  await act(async () => refreshTodos());
  await act(async () => pending?.resolve(Response.json(board([a]))));
  expect(rendered.at(-1)).toEqual({ id: "assistant", rows: [a.id, b.id], entries: [a.id, b.id] });
  expect(getState().scopedTodoBoard).toBeUndefined();
  expect(reads).toHaveBeenCalledTimes(5);
});

it("reads the scoped board from the task-workspace module endpoint when advertised", async () => {
  const a = row("primary");
  const reads = vi.fn(async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://hub").pathname;
    if (path === "/api/v1/modules/task-workspace/board" && new Headers(init?.headers).has(MANAGER_HEADER)) {
      return Response.json(board([a]));
    }
    return combined("legacy", [a], board([a]));
  });
  vi.stubGlobal("fetch", reads);
  getState().features = ["module.task-workspace"];
  await refreshTodos();
  selected("assistant");
  await act(async () => root.render(<BoardProbe id="assistant" />));
  await act(async () => vi.waitFor(() => expect(getState().scopedTodoBoard?.board?.counts.todo).toBe(1)));
  const moduleCall = reads.mock.calls.find(([url, init]) =>
    new URL(String(url), "http://hub").pathname === "/api/v1/modules/task-workspace/board"
    && new Headers(init?.headers).get(MANAGER_HEADER) === "assistant");
  expect(moduleCall).toBeDefined();
  expect(rendered.at(-1)?.entries).toEqual([a.id]);
  getState().features = [];
});

it("advances write counts for the owning assistant and merged board only once per revision", async () => {
  const a = row("primary");
  const b = row("secondary", "other");
  const created = row("new", "other");
  const initial = board([a], [], [b]);
  const scoped = { assistant: board([a]), other: board([], [], [b]) };
  const zero = board([]).counts;
  const patch = { todo: b, base_count_revision: "other-1", count_revision: "other-2",
    counts: { ...zero, needs_you: -1, in_progress: 1 } };
  const remove = { ok: true, base_count_revision: "other-2", count_revision: "other-3",
    counts: { ...zero, in_progress: -1, open_total: -1 } };
  vi.stubGlobal("fetch", vi.fn(async (_url: string, req?: RequestInit) => {
    if (req?.method === "PATCH") return Response.json(patch);
    if (req?.method === "DELETE") return Response.json(remove);
    return combined("1", [a, b], initial, scoped, { count_revisions_by_manager: { assistant: "assistant-1", other: "other-1" } });
  }));
  await refreshTodos();
  const other = () => getState().boardsByManager?.other;
  const primary = getState().boardsByManager?.assistant;
  const membership = other()?.status_groups;
  putTodo(created, true);
  expect(other()?.counts.open_total).toBe(1);

  await updateTodo(b.id, { title: "Edited" }, b.manager);
  expect(other()?.counts).toMatchObject({ needs_you: 0, in_progress: 1, open_total: 1 });
  expect(getState().todoBoard?.counts).toMatchObject({ needs_you: 0, in_progress: 1, open_total: 2 });
  expect(other()?.status_groups).toBe(membership);
  await updateTodo(b.id, { title: "Edited" }, b.manager);
  expect(other()?.counts.in_progress).toBe(1);

  await deleteTodo(b.id, b.manager);
  dropTodo(b.id, b.manager);
  expect(getState().todos.map(({ id }) => id)).toEqual([created.id, a.id]);
  expect(other()?.counts).toMatchObject({ in_progress: 0, open_total: 0 });
  expect(getState().todoBoard?.counts).toMatchObject({ in_progress: 0, open_total: 1 });
  expect(getState().boardsByManager?.assistant).toBe(primary);
  expect(getState().todoRead?.count_revisions_by_manager).toEqual({ assistant: "assistant-1", other: "other-3" });
});

it("consumes Seen and Undo count receipts without waiting for a list read", async () => {
  const a = row("finished");
  const zero = board([]).counts;
  const held = deferred<Response>();
  let reads = 0;
  vi.stubGlobal("fetch", vi.fn(async (_url: string, req?: RequestInit) => {
    if (req?.method === "PUT") return Response.json({
      todo: { ...a, seen_at: "2026-11-26T08:00:00Z" },
      base_count_revision: "one", count_revision: "two", counts: { ...zero, pending_review: -1, done: 1 },
    });
    if (req?.method === "DELETE") return Response.json({
      todo: { ...a, seen_at: null },
      base_count_revision: "two", count_revision: "three", counts: { ...zero, pending_review: 1, done: -1 },
    });
    if (reads++) return held.promise;
    return combined("initial", [a], board([], [a]), undefined, { count_revision: "one" });
  }));
  await refreshTodos();
  expect(await setTodoSeen(a.id, true)).toBe(true);
  expect(getState().todos[0].seen_at).toBe("2026-11-26T08:00:00Z");
  expect(getState().todoBoard?.counts).toMatchObject({ pending_review: 0, done: 1 });
  expect(await setTodoSeen(a.id, false)).toBe(true);
  expect(getState().todos[0].seen_at).toBeNull();
  expect(getState().todoBoard?.counts).toMatchObject({ pending_review: 1, done: 0 });
  expect(getState().todoRead?.count_revision).toBe("three");
  held.resolve(new Response(null, { status: 304 }));
});

it("retains an in-flight Seen mark across list reads and rolls it back to the latest confirmed row and board", async () => {
  const a = row("finished");
  const b = row("unrelated");
  const pending = deferred<Response>();
  let reply = combined("1", [a], board([], [a]), { assistant: board([], [a]) });
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) =>
    init?.method === "PUT" && url.endsWith("/seen") ? pending.promise : Promise.resolve(reply)));
  await refreshTodos();
  const mark = setTodoSeen(a.id, true);
  const failed = expect(mark).rejects.toThrow("Write failed");
  const counts = () => getState().boardsByManager?.assistant?.counts;
  expect(getState().todos[0].seen_at).toBeTruthy();
  expect(counts()).toMatchObject({ pending_review: 1, done: 0 });
  const renamed = { ...a, title: "New title" };
  reply = combined("2", [renamed, b], board([b], [renamed]), { assistant: board([b], [renamed]) });
  await refreshTodos();
  expect(getState().todos[0].seen_at).toBeTruthy();
  expect(counts()).toMatchObject({ pending_review: 1, done: 0, todo: 1 });
  pending.resolve(Response.json({ error: "Write failed" }, { status: 409 }));
  await failed;
  expect(counts()).toMatchObject({ pending_review: 1, done: 0, todo: 1 });
  expect(getState().todos).toEqual([renamed, b]);
});

it("refreshes the assistant and invalidates the list when settings change in another tab", async () => {
  const a = row("primary");
  let enabled = true;
  const sent: (string | null)[] = [];
  const assistant = () => Response.json({ manager: "assistant", timeline_highlights: enabled, conversations: [] });
  const held = deferred<Response>();
  let hold = false;
  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const path = new URL(url, "http://example.com").pathname;
    if (path.endsWith("/assistant")) {
      if (hold) {
        hold = false;
        return held.promise;
      }
      return assistant();
    }
    if (path.endsWith("/todos")) {
      const headers = new Headers(init?.headers);
      expect(headers.has(MANAGER_HEADER)).toBe(false);
      sent.push(headers.get("If-None-Match"));
      return combined(enabled ? "v2" : "standard", [a], enabled ? board([a]) : undefined);
    }
    return Response.json({});
  }));
  await refreshAssistant();
  await refreshTodos();
  connect();
  Socket.latest.push({ type: "hello", resumed: true });
  const changed = vi.fn();
  const unsubscribe = onHubEvent("assistant_settings", (event) => {
    if (event.manager === "assistant") changed();
  });
  hold = true;
  const stale = refreshAssistant({ coalesce: true });
  const old = assistant();
  enabled = false;
  Socket.latest.push({ type: "assistant_settings", manager: "assistant" });
  await vi.waitFor(() => {
    expect(getState().assistant?.timeline_highlights).toBe(false);
    expect(getState().todoBoard).toBeNull();
  });
  held.resolve(old);
  expect(await stale).toBe(false);
  expect(changed).toHaveBeenCalledOnce();
  expect(sent).toEqual([null, null]);
  expect(getState().assistant?.timeline_highlights).toBe(false);
  unsubscribe();
});

const contract: TodoReadCapabilities = {
  version: 1, canonical_states: true, project_groups: true, primary_wait: true, pending_decisions: true, write_counts: true,
};

it.each([
  ["settings", true], ["list", true], ["settings", false], ["list", false],
] as const)("pairs the %s and its counterpart before committing layout %s", async (first, enabled) => {
  const legacy = row("legacy");
  const current = row("current");
  const answer = (enabled: boolean) => ({
    manager: "assistant", todos_v2: enabled, settings_revision: enabled ? "enabled" : "disabled", todo_contract: contract, conversations: [],
  });
  const list = (enabled: boolean) => combined(enabled ? "enabled" : "disabled", enabled ? [current] : [legacy],
    enabled ? board([current]) : undefined, undefined,
    { settings_revision: enabled ? "enabled" : "disabled", todo_contract: contract });
  const settings = deferred<Response>();
  const todos = deferred<Response>();
  let toggling = false;
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    if (url.endsWith("/assistant")) return toggling ? settings.promise : Response.json(answer(!enabled));
    if (url.includes("/todos")) return toggling ? todos.promise : list(!enabled);
    return Response.json({});
  }));
  const reads: Array<{ layout: boolean | null; board: string | undefined }> = [];
  function Probe() {
    const { layout, board } = useTodoRead({ ...scope("assistant"), several: false });
    reads.push({ layout, board: board?.status_groups.find((group) => group.key === "todo")?.entries[0]?.todo_id });
    return null;
  }
  await refreshAssistant();
  await refreshTodos();
  await act(async () => root.render(<Probe />));
  const expected = (v2: boolean) => ({ layout: v2, board: v2 ? current.id : undefined });
  expect(reads.at(-1)).toEqual(expected(!enabled));

  toggling = true;
  if (first === "settings") {
    await act(async () => patchAssistant(answer(enabled)));
  } else {
    todos.resolve(list(enabled));
    await act(async () => refreshTodos());
  }
  expect(reads.at(-1)).toEqual({ layout: null, board: undefined });

  settings.resolve(Response.json(answer(enabled)));
  todos.resolve(list(enabled));
  await act(async () => vi.waitFor(() => expect(reads.at(-1)).toEqual(expected(enabled))));
  expect(reads).not.toContainEqual({ layout: true, board: undefined });
  expect(reads).not.toContainEqual({ layout: false, board: current.id });
});

it("keeps To-dos layout, board, fold preference, and revision check working when /assistant omits retired todos_v2", async () => {
  const active = row("decoupled");
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    if (url.endsWith("/assistant")) {
      return Response.json({
        manager: "assistant",
        settings_revision: "rev-1",
        todo_contract: contract,
        todos_v2_fold_children: false,
        conversations: [],
      });
    }
    if (url.includes("/todos")) {
      return combined("rev-1", [active], board([active]), undefined, { settings_revision: "rev-1", todo_contract: contract });
    }
    return Response.json({});
  }));

  const snapshots: Array<{ layout: boolean | null; boardId: string | undefined; foldChildren: boolean }> = [];
  function Probe() {
    const read = useTodoRead({ ...scope("assistant"), several: false });
    snapshots.push({
      layout: read.layout,
      boardId: read.board?.status_groups.find((g) => g.key === "todo")?.entries[0]?.todo_id,
      foldChildren: read.foldChildren,
    });
    return null;
  }

  await refreshAssistant();
  await refreshTodos();
  await act(async () => root.render(<Probe />));
  expect(snapshots.at(-1)).toEqual({ layout: true, boardId: active.id, foldChildren: false });
});
