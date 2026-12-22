import { useCallback, useMemo, useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, enc, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { defaultManager, sameManager, useKnownDefault, stampedHeaders } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import type { CriterionStatus, Supervision, TaskReview } from "../../lib/supervision";
import { timeMs } from "../../lib/times";
import { onTodoReadsChanged } from "../../lib/todo-read-changes";
import type { Todo } from "../../lib/todos";
import { taskDomainBackboneEnabled, personalItemToTodo } from "../../lib/todo-domain-wire";
import { apiTaskTwin } from "../../lib/task-twin";
import type { TargetTasksCapability } from "./target-capability";

type Snapshot<T> = { data?: T; error?: unknown; loading: boolean };
type Loader<T> = (signal: AbortSignal) => Promise<T>;
type Entry<T> = {
  load: Loader<T>;
  listeners: Set<() => void>;
  snapshot: Snapshot<T>;
  controller?: AbortController;
  target?: { id: string; manager?: string };
};

/** Share reads across open surfaces. Only settled results may outlive their last subscriber. */
function createTodoReadCache<T>(maxEntries: number, refreshOnUnchangedRevision = false) {
  const entries = new Map<string, Entry<T>>();
  const pending: Snapshot<T> = { loading: true };
  const idle: Snapshot<T> = { loading: false };
  function publish(entry: Entry<T>, snapshot: Snapshot<T>) {
    entry.snapshot = snapshot;
    entry.listeners.forEach((listener) => listener());
  }
  function start(entry: Entry<T>) {
    const controller = new AbortController();
    entry.controller?.abort();
    entry.controller = controller;
    publish(entry, { data: entry.snapshot.data, loading: true });
    void entry.load(controller.signal).then(
      (data) => settle({ data, loading: false }),
      (error) => settle({ data: entry.snapshot.data, error, loading: false }),
    );
    function settle(snapshot: Snapshot<T>) {
      if (controller.signal.aborted) return;
      entry.controller = undefined;
      publish(entry, snapshot);
    }
  }
  function trim() {
    for (const [key, entry] of entries) {
      if (entries.size <= maxEntries) break;
      if (!entry.listeners.size) entries.delete(key);
    }
  }
  const dirty = new Set<Entry<T>>();
  let scheduled = false;
  onTodoReadsChanged((change) => {
    if (change === "detail" && !refreshOnUnchangedRevision) return;
    for (const [key, entry] of entries) {
      if (typeof change === "object" && entry.target && (entry.target.id !== change.id ||
        (change.manager && !sameManager(entry.target.manager, change.manager)))) continue;
      if (change === "reset" || !entry.listeners.size) {
        entry.controller?.abort();
        dirty.delete(entry);
        if (!entry.listeners.size) entries.delete(key);
        else publish(entry, pending);
      } else {
        entry.controller?.abort();
        dirty.add(entry);
      }
    }
    if (scheduled || !dirty.size) return;
    scheduled = true;
    // One write can publish a receipt and refresh the list in the same turn.
    queueMicrotask(() => {
      scheduled = false;
      for (const entry of dirty) if (entry.listeners.size) start(entry);
      dirty.clear();
    });
  });
  onCredentialChange(() => {
    for (const entry of entries.values()) entry.controller?.abort();
    dirty.clear();
    entries.clear();
  });
  return function useRead(key: string | undefined, load: Loader<T>, id?: string, manager?: string) {
    const subscribe = useCallback((listener: () => void) => {
      if (!key) return () => {};
      const existing = entries.get(key);
      const entry: Entry<T> = existing ?? { load, listeners: new Set<() => void>(), snapshot: pending, target: id ? { id, manager } : undefined };
      entry.listeners.add(listener);
      entries.delete(key);
      entries.set(key, entry);
      if (!existing) start(entry);
      trim();
      return () => {
        entry.listeners.delete(listener);
        if (!entry.listeners.size && (entry.controller || entry.snapshot.data == null || entry.snapshot.error)) {
          entry.controller?.abort();
          dirty.delete(entry);
          if (entries.get(key) === entry) entries.delete(key);
        }
        trim();
      };
    }, [key, load, id, manager]);
    const snapshot = useCallback(() => key ? entries.get(key)?.snapshot ?? pending : idle, [key]);
    const state = useSyncExternalStore(subscribe, snapshot, snapshot);
    const retry = useCallback(() => {
      const entry = key ? entries.get(key) : undefined;
      if (entry) start(entry);
    }, [key]);
    return { ...state, retry };
  };
}

function useTodoReadOwner() {
  return useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
}

async function fetchTodo(id: string, manager: string | undefined, owner: string, signal?: AbortSignal) {
  const { todo } = await api<{ todo?: Todo }>(`/todos/${enc(id)}`, {
    signal, headers: stampedHeaders(manager), isAuthContextCurrent: () => owner === credentialOwner(),
  });
  return todo;
}

/** Structural personal-item envelope for the domain detail read (no module import: the no-module guard). */
type PersonalItemAnswer = { item?: Parameters<typeof personalItemToTodo>[0] };

/**
 * Domain-aware detail read (#34745): a row the backbone classified as a Personal item reads the personal module
 * `items/{id}`; every other row reads the Core `/tasks/{id}` twin first with the strict pre-handler N-1 fallback to
 * the legacy `/todos/{id}` envelope. The capability gate keeps pre-contract hubs on the legacy transport directly.
 */
async function fetchTodoByDomain(id: string, manager: string | undefined, owner: string, signal?: AbortSignal): Promise<Todo | undefined> {
  const options = {
    signal,
    headers: stampedHeaders(manager),
    isAuthContextCurrent: () => owner === credentialOwner(),
  };
  if (!taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel)) {
    return fetchTodo(id, manager, owner, signal);
  }
  const known = getState().todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager)));
  if (known?.item_type === "personal" || known?.audience === "human") {
    try {
      const { item } = await api<PersonalItemAnswer>(`/modules/personal-todos/items/${enc(id)}`, options);
      return item ? personalItemToTodo(item, manager) : undefined;
    } catch (error) {
      // A genuinely absent personal route on an older hub falls through to the Core/legacy twin below.
      if (!(error instanceof ApiError) || error.status !== 404) throw error;
    }
  }
  const body = await apiTaskTwin<unknown>(
    `/tasks/${enc(id)}`,
    `/todos/${enc(id)}`,
    options,
  );
  const envelope = body as { task?: Record<string, unknown>; todo?: Todo };
  if (envelope.task) return { agents: [], ...(envelope.task as unknown as Todo) };
  return envelope.todo;
}

async function readTodo(id: string, manager: string | undefined, owner: string, signal: AbortSignal) {
  const todo = await fetchTodoByDomain(id, manager, owner, signal);
  if (owner !== credentialOwner() || todo?.id !== id) return null;
  return manager && todo.manager !== manager ? { ...todo, manager } : todo;
}

export type LegacyTaskDetail = Readonly<Pick<Todo, "id" | "title" | "notes" | "done_at"> & { manager: string }>;

/** Read the display fields for one legacy task. The caller owns the read's lifetime. */
export async function readLegacyTaskDetail(target: TargetTasksCapability, id: string, signal?: AbortSignal): Promise<LegacyTaskDetail | null> {
  if (target.status !== "confirmed_legacy") return null;
  const { manager } = target;
  const owner = credentialOwner();
  const todo = await fetchTodo(id, manager, owner, signal);
  if (signal?.aborted || owner !== credentialOwner()) return null;
  if (todo?.id !== id || (todo.manager && todo.manager !== manager)) {
    throw new Error("Unexpected identity in legacy task detail response");
  }
  return { id, manager, title: todo.title, notes: todo.notes, done_at: todo.done_at };
}

const useDetailRead = createTodoReadCache<Todo | null>(64, true);

/** The API is relative to this document's hub. An unstamped link retains the hub's ownership routing. */
export function useTodoDetail(id?: string, manager?: string) {
  const owner = useTodoReadOwner();
  const fallback = useKnownDefault() || defaultManager();
  const load = useCallback((signal: AbortSignal) => id ? readTodo(id, manager, owner, signal) : Promise.resolve(null), [id, manager, owner]);
  return useDetailRead(id ? JSON.stringify([owner, manager ?? "", manager ? "" : fallback, id]) : undefined, load, id, manager);
}

function mergeProjectedReviews(projected: TaskReview[] | undefined, full: TaskReview[] | undefined) {
  if (!projected?.length || !full?.length) return projected ?? full;
  // The projection keeps at most two ledger entries, identified by their exact review timestamps.
  const byTime = new Map(projected.map((review) => [review.at, review]));
  const reviews = full.map((review) => {
    const latest = byTime.get(review.at);
    if (!latest) return review;
    byTime.delete(review.at);
    const checks = latest.checks?.map((check) => ({
      ...review.checks?.find((previous) => previous.criterion === check.criterion),
      ...check,
    }));
    return { ...review, ...latest, checks: checks ?? review.checks };
  });
  return [...reviews, ...byTime.values()];
}

function mergeProjectedCriterion(projected: CriterionStatus, full: CriterionStatus | undefined): CriterionStatus {
  const merged = { ...full, ...projected };
  if (!full?.artifacts?.length) return merged;
  // The projection supplies one anonymous stale marker. Keep the known artifacts and the current aggregate.
  if (projected.artifacts?.length) {
    merged.artifacts = full.artifacts.some((artifact) => artifact.stale)
      ? full.artifacts : [...full.artifacts, ...projected.artifacts];
  } else {
    merged.artifacts = full.artifacts.map((artifact) => artifact.stale ? { ...artifact, stale: false } : artifact);
  }
  return merged;
}

function mergeProjectedSupervision(row: Supervision | undefined, full: Supervision | undefined): Supervision | undefined {
  if (!row || !full) return row;
  const criteria = new Map(full.criteria?.map((criterion) => [criterion.criterion, criterion]));
  const progress = row.progress;
  return {
    ...full,
    ...row,
    // For the same report, prefer the detail fields because the list may shorten the text.
    progress: progress?.at && progress.at === full.progress?.at
      ? { ...progress, ...full.progress }
      : progress ?? full.progress,
    criteria: row.criteria?.map((criterion) => mergeProjectedCriterion(criterion, criteria.get(criterion.criterion))) ?? full.criteria,
    reviews: mergeProjectedReviews(row.reviews, full.reviews),
    parked: row.parked ?? (row.state === "parked" ? full.parked : undefined),
  };
}

/** Keep the list's confirmed changes visible while a detail read catches up. */
export function todoWithDetail(row: Todo, detail: Snapshot<Todo | null>): Todo;
export function todoWithDetail(row: Todo | undefined, detail: Snapshot<Todo | null>): Todo | undefined;
export function todoWithDetail(row: Todo | undefined, detail: Snapshot<Todo | null>): Todo | undefined {
  const full = detail.data;
  if (!row || !full) return full ?? row;
  const rowIsNewer = timeMs(row.updated_at) > timeMs(full.updated_at);
  if (!detail.loading && !detail.error && !rowIsNewer) return full;
  if (row.notes !== undefined) return rowIsNewer ? row : { ...row, supervision: full.supervision };
  return {
    ...row,
    manager: row.manager ?? full.manager,
    notes: full.notes,
    brief: full.brief ?? row.brief,
    lineage: full.lineage ?? row.lineage,
    supervision: rowIsNewer ? mergeProjectedSupervision(row.supervision, full.supervision) : full.supervision,
  };
}

const useSearchRead = createTodoReadCache<Map<string, string>>(1);
const useHistorySearchRead = createTodoReadCache<Map<string, string>>(4);

function noteKey(todo: Pick<Todo, "manager" | "id">, fallback: string) {
  return JSON.stringify([todo.manager || fallback, todo.id]);
}

type TodoNotesAnswer = { todos: Pick<Todo, "id" | "manager" | "notes">[] };

/** Read the normal bounded window once for search, then fetch missing full notes individually. */
export function useTodoSearchNotes(todos: readonly Todo[], searching: boolean) {
  const owner = useTodoReadOwner();
  const fallback = useKnownDefault() || defaultManager();
  const auth = useCallback(() => owner === credentialOwner(), [owner]);
  const projected = useMemo(() => searching ? todos.filter((todo) => todo.notes === undefined && todo.notes_preview) : [], [todos, searching]);
  const load = useCallback(async (signal: AbortSignal) => {
    const options = { signal, isAuthContextCurrent: auth };
    const query = { closed_limit: "50" };
    // Strict domain backbone: the legacy bulk `fields=notes` projection has no `/tasks` summary twin (TaskSummary
    // carries no notes). Return an empty window so every projected row is resolved individually through the domain
    // detail reads below (`/tasks/{id}` or the personal item), which do carry full notes.
    if (taskDomainBackboneEnabled(getState().features, getState().assistant?.tasks_kernel)) {
      return new Map<string, string>();
    }
    async function readWindow() {
      if (getState().features.includes("todo_list_notes")) {
        try {
          return await api<TodoNotesAnswer>("/todos", { ...options, query: { ...query, fields: "notes" } });
        } catch (error) {
          if (signal.aborted || !(error instanceof ApiError) || error.status !== 400 || error.code !== "invalid_todo_fields") throw error;
        }
      }
      return api<TodoNotesAnswer>("/todos", { ...options, query });
    }
    const answer = await readWindow();
    return new Map((answer.todos ?? []).map((todo) => [noteKey(todo, fallback), todo.notes ?? ""]));
  }, [auth, fallback]);
  const { data: windowNotes, error, loading } = useSearchRead(projected.length ? JSON.stringify([owner, fallback]) : undefined, load);
  const windowFailed = !windowNotes && !loading && error !== undefined;
  const missing = useMemo(() => {
    if (windowNotes) return projected.filter((todo) => !windowNotes.has(noteKey(todo, fallback)));
    // Search beyond the previews even if the bounded read fails.
    return windowFailed ? projected : [];
  }, [projected, windowNotes, fallback, windowFailed]);
  const loadOlder = useCallback(async (signal: AbortSignal) => {
    const notes = new Map<string, string>();
    for (let offset = 0; offset < missing.length && !signal.aborted; offset += 4) {
      await Promise.all(missing.slice(offset, offset + 4).map(async ({ id, manager }) => {
        const todo = await readTodo(id, manager, owner, signal).catch(() => null);
        if (todo) notes.set(noteKey({ id, manager }, fallback), todo.notes ?? "");
      }));
    }
    return notes;
  }, [missing, owner, fallback]);
  const historyKey = missing.length ? JSON.stringify([owner, missing.map((todo) => noteKey(todo, fallback))]) : undefined;
  const { data: olderNotes } = useHistorySearchRead(historyKey, loadOlder);
  return useCallback((todo: Todo) => {
    const key = noteKey(todo, fallback);
    return todo.notes ?? windowNotes?.get(key) ?? olderNotes?.get(key) ?? todo.notes_preview ?? "";
  }, [fallback, windowNotes, olderNotes]);
}
