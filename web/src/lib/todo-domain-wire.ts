// Strict domain adapters for the Web's task backbone (#34745 / #34278, PR-W1).
//
// The legacy `GET /api/v1/todos` merged one wide row projection with the board and metadata in a single envelope. The
// strict domain split reads the same product truth from three bounded sources:
//   - `GET /api/v1/tasks`                         Core Task rows (narrow TaskSummary wire),
//   - `GET /api/v1/modules/personal-todos/items` personal to-do items (the personal domain),
//   - `GET /api/v1/modules/task-workspace/board`  the workspace board projection.
//
// This file holds only pure, side-effect-free adapters and the capability predicate so the mapping is unit-testable
// without a DOM or a network. Transport orchestration lives in store.ts (which owns the credential/numbering fences).
import type { TaskSummary } from "../features/tasks/types";
import type { Todo } from "./todos";

/** The hub hello feature that advertises the Core Task contract for the merged read. */
export const TASK_CONTRACTS_FEATURE = "tasks_contracts_v1";
/** The hub hello feature that advertises the Personal To-dos module. */
export const PERSONAL_TODOS_MODULE_FEATURE = "module.personal-todos";
/** The hub hello feature that advertises the Task Workspace module. */
export const TASK_WORKSPACE_MODULE_FEATURE = "module.task-workspace";

/**
 * Whether the merged backbone may use the strict `/tasks` domain. The hub publishes `tasks_contracts_v1` only when
 * every manager in the merged roster offers the contract; the assistant profile's `tasks_kernel` is the same signal on
 * the default-manager path. Unit tests and N-1 hubs that advertise neither stay on the legacy `/todos` transport.
 */
export function taskDomainBackboneEnabled(features: readonly string[] | undefined, tasksKernel: boolean | undefined): boolean {
  return Boolean(features?.includes(TASK_CONTRACTS_FEATURE) || tasksKernel === true);
}

/** Whether a module is advertised in the merged hello feature list. */
export function moduleFeatureEnabled(features: readonly string[] | undefined, feature: string): boolean {
  return Boolean(features?.includes(feature));
}

/** Fold the Core Task phase into the legacy lifecycle clocks when the wire did not carry them explicitly. */
function phaseLifecycle(summary: TaskSummary): Pick<Todo, "done_at" | "cancelled_at"> {
  const closed = summary.phase === "done" || summary.phase === "cancelled";
  return {
    // The generated summary already carries authoritative clocks; only fill a missing closed clock from the phase so
    // the row is classified closed by `isClosedForHistory`. An explicit null/undefined is respected.
    done_at: summary.done_at ?? (closed && summary.phase === "done" ? summary.updated_at : undefined),
    cancelled_at: summary.cancelled_at ?? (summary.phase === "cancelled" ? summary.updated_at : undefined),
  };
}

/**
 * Adapt one narrow Core Task summary to the wide legacy `Todo` row the store/UI cache consumes. TaskSummary overlaps
 * Todo's scalar fields by wire construction (id/manager/title/clocks/due/project/priority/direction/…), so the
 * overlap is spread rather than re-listed; only the required created_at default and phase-derived closed clocks are
 * normalized. Rich projections (notes, supervision, view, agents, blockers) are absent from the list summary and are
 * filled by the existing on-demand detail/lookup reads, exactly as the `/tasks` Tasks page already does.
 */
export function taskSummaryToTodo(summary: TaskSummary): Todo {
  if (!summary || typeof summary.id !== "string" || !summary.id) {
    throw new Error("taskSummaryToTodo requires a TaskSummary with an id");
  }
  const priority = summary.priority === "normal" ? "" : (summary.priority ?? undefined);
  return {
    ...(summary as unknown as Todo),
    id: summary.id,
    title: summary.title,
    manager: summary.manager,
    created_at: summary.created_at ?? summary.updated_at,
    updated_at: summary.updated_at,
    ...phaseLifecycle(summary),
    ...(priority !== undefined ? { priority } : {}),
  };
}

/** Structural subset of the Personal To-dos module item the backbone needs. Kept structural so this core file does
 *  not import a feature module's client (the no-module-reference guard). */
export interface PersonalItemLike {
  id: string;
  title: string;
  notes?: string;
  created_at: string;
  updated_at: string;
  done_at?: string | null;
  due_at?: string | null;
  due_date?: string | null;
  remind_at?: string | null;
  priority?: string;
  someday_until?: string | null;
  restored_at?: string | null;
  section?: string;
  schedule_only?: boolean;
}

/**
 * Adapt one Personal To-dos item to a legacy `Todo` row. Personal items are owned through the manager selector (the
 * module client sends the owner header), so no manager id is stamped here; the store's request context supplies it.
 * `item_type: "personal"` and `audience: "human"` make the domain explicit to classification code. The module-only
 * `section`/`checklist`/`schedule_only` projections are not part of the wide Todo cache; `schedule_only` items are
 * represented by their Core task row and are filtered before this adapter runs.
 */
export function personalItemToTodo(item: PersonalItemLike, manager?: string): Todo {
  if (!item || typeof item.id !== "string" || !item.id) {
    throw new Error("personalItemToTodo requires an item with an id");
  }
  return {
    id: item.id,
    title: item.title,
    notes: item.notes,
    created_at: item.created_at,
    updated_at: item.updated_at,
    done_at: item.done_at ?? null,
    due_at: item.due_at ?? null,
    due_date: item.due_date ?? null,
    remind_at: item.remind_at ?? null,
    priority: item.priority ?? "",
    someday_until: item.someday_until ?? null,
    restored_at: item.restored_at ?? null,
    ...(manager ? { manager } : {}),
    item_type: "personal",
    audience: "human",
  };
}

/** Merge domain rows into one de-duplicated Todo list. Core tasks win on an id collision; personal rows append. */
export function mergeDomainTodoRows(taskRows: readonly Todo[], personalRows: readonly Todo[]): Todo[] {
  const seen = new Set<string>();
  const merged: Todo[] = [];
  for (const row of [...taskRows, ...personalRows]) {
    if (!row?.id || seen.has(row.id)) continue;
    seen.add(row.id);
    merged.push(row);
  }
  return merged;
}

/**
 * Personal scheduling fields that belong to the Personal To-dos module and must never be forwarded as-is to the Core
 * `PATCH /tasks/{id}` wire. Core owns the instant `due_at` scalar; day-level `due_date` and `remind_at` are the
 * personal domain's schedule projection. The legacy merged `/todos/{id}` handler accepts both, which is why the
 * partition is applied only on the strict domain path.
 */
export const PERSONAL_SCHEDULE_PATCH_KEYS = ["due_date", "remind_at"] as const;

/** A patch shaped like the wide `TodoPatch` (structural to avoid importing the circular todos module). */
export type DomainTodoPatch = Record<string, unknown>;

/** Split a wide Todo patch into the Core-safe subset and the personal-schedule subset. */
export function splitTodoPatchByDomain(patch: DomainTodoPatch): { core: DomainTodoPatch; personal: DomainTodoPatch } {
  const core: DomainTodoPatch = {};
  const personal: DomainTodoPatch = {};
  for (const [key, value] of Object.entries(patch)) {
    if ((PERSONAL_SCHEDULE_PATCH_KEYS as readonly string[]).includes(key)) personal[key] = value;
    else core[key] = value;
  }
  return { core, personal };
}

/** Whether a loaded cache row belongs to the Personal domain (explicit classification or human audience). */
export function isPersonalDomainRow(row: Pick<Todo, "item_type" | "audience"> | undefined): boolean {
  return row?.item_type === "personal" || row?.audience === "human";
}
