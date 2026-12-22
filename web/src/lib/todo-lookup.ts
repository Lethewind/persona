// A row the caught-up to-do list lacks, for a hand-off card (HandoffCards in views/assistant/HandoffGroup.tsx) or a
// Finished row of the hub's tray (views/assistant/Tasks.tsx). The list keeps every open to-do but only the newest closed
// ones (TODO_LIST_CLOSED_LIMIT, by creation), so the row may be closed long after it was made, not deleted. One read of
// the row settles it: the row joins the older closed history, or a 404 marks it gone (State.todoGone). A failed read
// decides nothing; the card asks again after the next list read. Loaded with the hand-off cards, off the first screen.
//
// A page of cards can lack dozens of rows at once. The rows asked for in one tick are one batch: its reads go out at
// most LOOKUP_CONCURRENCY at a time, beside the opened chat's own reads, and its answers reach the store in one update
// rather than one render per row. Every row read joins olderClosedTodos, which a full list read keeps (store.ts
// applyTodos): the caught-up list lacked it, so the hub's window counts it closed, even where isClosedForHistory reads
// it open. Such a row is a start that failed and that its supervisor then cancelled, stored before #5322 without a
// done_by: the hub's Todo.Cancelled reads it cancelled (#24264), the web's isCancelled does not. A row read in the last
// LOOKUP_REMEMBER_MS is not read again: asked for once more, the row read is put back.
import { api, ApiError, credentialOwner, enc } from "./api";
import { noteItemManager } from "./manager-choice";
import { getState, updateTodoCache } from "./store";
import { apiTaskTwin, taskOwnerHeaders } from "./task-twin";
import type { TaskDetailsResponse } from "../features/tasks/types";
import { isCancelled, type Todo } from "./todos";

/** Row reads out at once. */
export const LOOKUP_CONCURRENCY = 4;
/** How long a row read answers a later ask for it. */
export const LOOKUP_REMEMBER_MS = 60_000;

interface Batch {
  owner: string;
  /** Reads queued or out. */
  left: number;
  /** No more asks join it. */
  closed: boolean;
  keys: string[];
  rows: Todo[];
  gone: string[];
}

// one read at a time per login and to-do, from its ask until its batch reaches the store
const asked = new Set<string>();
const answered = new Map<string, { todo: Todo; at: number }>();
const queue: { id: string; key: string; batch: Batch }[] = [];
let out = 0;
let open: Batch | undefined;

export function lookUpTodo(id: string) {
  const owner = credentialOwner();
  const key = `${owner}\u0000${id}`;
  if (asked.has(key) || getState().todoGone[id]) return;
  const batch = openBatch(owner);
  const kept = answered.get(key);
  if (kept && Date.now() - kept.at < LOOKUP_REMEMBER_MS) {
    batch.rows.push(kept.todo);
    return;
  }
  answered.delete(key);
  asked.add(key);
  batch.keys.push(key);
  batch.left++;
  queue.push({ id, key, batch });
  pump();
}

/** Forgets every ask and answer (tests; another login's keys never match anyway). */
export function resetTodoLookups() {
  asked.clear();
  answered.clear();
  queue.length = 0;
  open = undefined;
}

function openBatch(owner: string): Batch {
  if (open?.owner === owner) return open;
  const batch: Batch = { owner, left: 0, closed: false, keys: [], rows: [], gone: [] };
  open = batch;
  queueMicrotask(() => {
    if (open === batch) open = undefined;
    batch.closed = true;
    if (batch.left === 0) settle(batch);
  });
  return batch;
}

/**
 * Adapt the canonical `GET /tasks/{id}` detail envelope to the legacy `Todo` row the lookup cache/store consumes.
 * The detail's `task` is the same row plus the live execution projection (`done_by`, `start_error`, agents, …); spread
 * it onto a Todo so every field the hand-off card/status derivation reads is present. The detail has no legacy
 * `view`/board projection, and a cold row outside the list's closed window is not reconciled by later list reads
 * (`applyTodos` keeps olderClosedTodos rows as fetched), so the caller supplements `view` on the one boundary that
 * needs it: an uncancelled `start_error` cold row missing `view`. A hub `ProjectStartFailure` stamps the failed
 * start with both `done_at` and `start_error` (without a cancellation mark), so the row may carry `done_at`; the
 * predicate must not exclude it on that basis. See {@link supplementSupersededView}.
 */
function taskDetailToTodo(detail: TaskDetailsResponse): Todo | undefined {
  const row = detail?.task as (Todo & { agents?: Todo["agents"] }) | undefined;
  if (!row || typeof row.id !== "string") return undefined;
  return { agents: [], ...row };
}

/**
 * Whether the cold `/tasks/{id}` row needs one legacy `GET /todos/{id}` read for its board `view`. This mirrors the
 * open half of {@link isClosedForHistory}: a normal completed row (no `start_error`) and a cancelled failed start
 * ({@link isCancelled}) are already settled by the `/tasks/{id}` read alone, as is any row that already carries a
 * `view`. Only an uncancelled `start_error` cold row missing `view` — whether or not the hub stamped it with
 * `done_at`, as `ProjectStartFailure` does — is ambiguous until its `view` is read: `isSupersededFailedStart`
 * recognizes closure solely from `view`.
 */
function needsSupersededView(todo: Todo, fromTaskDetail: boolean): boolean {
  return fromTaskDetail && Boolean(todo.start_error) && !isCancelled(todo) && !todo.view;
}

/**
 * On the narrow failed-start boundary, fetch the legacy `GET /todos/{id}` once more (same auth fence/owner headers)
 * solely to read its board `view` projection and merge that `view` onto the canonical row. Any unavailability —
 * pre-handler absence, handler 404, transport error — fails safe: the original `/tasks/{id}` row is kept as-is and
 * the lookup never loses the row or surfaces an error.
 */
async function supplementSupersededView(todo: Todo, encodedId: string, current: () => boolean, ownerHeaders?: Record<string, string>): Promise<Todo> {
  try {
    const legacy = await api<{ todo?: Todo }>(`/todos/${encodedId}`, {
      isAuthContextCurrent: current,
      ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    });
    if (!current()) return todo;
    const view = legacy.todo?.view;
    return view ? { ...todo, view } : todo;
  } catch {
    return todo;
  }
}

function pump() {
  for (let next = queue.shift(); next; next = out < LOOKUP_CONCURRENCY ? queue.shift() : undefined) {
    if (out >= LOOKUP_CONCURRENCY) {
      queue.unshift(next);
      return;
    }
    const { id, key, batch } = next;
    out++;
    const current = () => batch.owner === credentialOwner();
    const encodedId = enc(id);
    // W2-S5b: canonical /tasks/{id} detail first with the strict pre-handler N-1 fallback to GET /todos/{id}. The
    // owner header reuses the list-read stamp (taskOwnerHeaders), matching the legacy byTodo ownership for an
    // unstamped cold row. The legacy envelope is `{ todo }`; the core envelope is `{ task }`.
    const ownerHeaders = taskOwnerHeaders(encodedId);
    apiTaskTwin<{ todo?: Todo } | TaskDetailsResponse>(`/tasks/${encodedId}`, `/todos/${encodedId}`, {
      isAuthContextCurrent: current,
      ...(ownerHeaders ? { headers: ownerHeaders } : {}),
    }).then(async (body) => {
      if (!current()) return;
      const fromTaskDetail = "task" in body;
      let todo = fromTaskDetail ? taskDetailToTodo(body) : body.todo;
      if (!todo || todo.id !== id) return;
      if (needsSupersededView(todo, fromTaskDetail)) {
        todo = await supplementSupersededView(todo, encodedId, current, ownerHeaders);
        if (!current() || todo.id !== id) return;
      }
      if (todo.manager) noteItemManager(`/todos/${encodedId}`, todo.manager);
      answered.set(key, { todo, at: Date.now() });
      batch.rows.push(todo);
    }, (reason) => {
      if (reason instanceof ApiError && reason.status === 404) batch.gone.push(id);
    }).finally(() => {
      out--;
      batch.left--;
      if (batch.closed && batch.left === 0) settle(batch);
      pump();
    });
  }
}

function settle({ owner, keys, rows, gone }: Batch) {
  for (const key of keys) asked.delete(key);
  if (owner !== credentialOwner()) return;
  const state = getState();
  const missing = rows.filter((row) => !state.todos.some((x) => x.id === row.id));
  if (missing.length === 0 && gone.length === 0) return;
  updateTodoCache(({ todos, olderClosedTodos }) => {
    const listed = new Set(todos.map((x) => x.id));
    const add: Todo[] = [];
    for (const row of missing) {
      if (listed.has(row.id)) continue;
      listed.add(row.id);
      add.push(row);
    }
    const older = new Set(add.map((x) => x.id));
    return {
      ...(add.length > 0 && { todos: [...todos, ...add], olderClosedTodos: [...olderClosedTodos.filter((x) => !older.has(x.id)), ...add] }),
      ...(gone.length > 0 && { todoGone: { ...getState().todoGone, ...Object.fromEntries(gone.map((id) => [id, true])) } }),
    };
  });
}
