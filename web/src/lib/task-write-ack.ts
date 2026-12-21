// Parsing and adaptation for the Core `/tasks` write receipt (the generated `assistantwire.TaskWritten` contract),
// including the additive W2-S2 `tasks_write_ack_v2` scalars (#34745, #34278, W2-S5a/W2-S5b).
//
// A `/tasks/{id}` PATCH/seen write answers with the *scalar* committed row `{ task: TaskWritten }`, whereas the legacy
// `/todos/{id}` write answers with the rich `TodoWriteDelta` (`{ todo, summary, counts, … }`). The store and the
// optimistic Seen settle already consume a `Todo` plus an optional count delta, so this module folds the scalar back
// onto the known client row. It is deliberately pure and defensive: the four v2 scalars are additive and absent from
// older Managers, so their absence never clears a value the client already knows (the following list read reconciles).
//
// Lifecycle invalidation (W2-S5b review P2): a requested `done` transition makes the server clear `done_by`,
// `done_reason`, `start_error` and the cancellation state (db.TodoEdit.Apply). `TaskWritten` does not carry the first
// three and omits `cancelled_at` at zero, so the fold must clear those fields for the requested transition; otherwise
// the optimistic row keeps a stale `done_by`/`start_error`/`cancelled_at` until a successful list refresh.
import type { TaskWritten } from "./task-core-wire";
import { parseCoreTaskPriority } from "./task-core-wire";
import type { Todo } from "./todos";
import type { TodoWriteDelta } from "./todo-board-wire";
import type { TodoStillRunning } from "./todo-view-wire";

/**
 * The committed scalar row a Core Task write returns. This is the schema-generated contract from
 * `schema/wire/task-core.schema.json` (generated `web/src/lib/task-core-wire.ts`), not a hand-written copy: its field
 * set and the closed `CoreTaskPriority` vocabulary stay aligned with every other platform (#34745, W2-S5b review P3).
 */
export type TaskWriteAck = TaskWritten;

/** The envelope of a scalar `/tasks` write reply. */
export interface TaskWriteAckReply {
  task: TaskWriteAck;
  still_running?: TodoStillRunning | null;
}

/** The requested lifecycle transition the receipt is folding over, when the caller knows it. */
export interface TaskWriteAckTransition {
  /** The patch's target `done` value: `true` completes, `false` reopens. */
  done?: boolean;
}

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === "string" && value.length > 0 ? value : undefined;
}

/**
 * Parse and validate one `TaskWritten` scalar. Returns null unless it carries a non-empty string `id`; malformed or
 * foreign bodies (for example a legacy rich reply) are rejected so callers keep their legacy adaptation.
 *
 * The schema generator emits types and closed-enum parsers but no runtime object decoder for structs, so the scalar
 * fields are validated at this boundary. `priority` is decoded through the generated closed-set parser: a value this
 * client does not know is reported through `TaskCoreWireDefects.unknownEnum` and never forged into a known priority.
 */
export function parseTaskWriteAck(raw: unknown): TaskWriteAck | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const r = raw as Record<string, unknown>;
  const id = nonEmptyString(r.id);
  if (!id) return null;
  // The wire type declares the server's full row; the defensive parser keeps only the fields it could validate so a
  // malformed/foreign body never fabricates values. The fold treats every field as optional at this boundary.
  const ack: Record<string, unknown> = { id };
  const manager = nonEmptyString(r.manager);
  if (manager !== undefined) ack.manager = manager;
  if (typeof r.title === "string") ack.title = r.title;
  if (typeof r.notes === "string") ack.notes = r.notes;
  for (const key of ["created_at", "updated_at", "done_at", "reopened_at", "seen_at", "cancelled_at", "due_at", "project"] as const) {
    const value = nonEmptyString(r[key]);
    if (value !== undefined) ack[key] = value;
  }
  if (typeof r.quiet === "boolean") ack.quiet = r.quiet;
  // Priority goes through the generated closed set. An unknown value stays off the ack (the parser already invoked the
  // defect hook); it must not be accepted as an ordinary Todo priority string.
  if (typeof r.priority === "string") {
    const parsed = parseCoreTaskPriority(r.priority);
    // Known values are returned as the closed string member; unknown values are `{ unknown }`.
    if (typeof parsed === "string") ack.priority = parsed;
  }
  return ack as unknown as TaskWriteAck;
}

/** Whether a raw reply is the scalar `{ task: TaskWritten }` envelope. */
export function parseTaskWriteAckReply(raw: unknown): TaskWriteAckReply | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const envelope = raw as Record<string, unknown>;
  const task = parseTaskWriteAck(envelope.task);
  if (!task) return null;
  return {
    task,
    still_running: (envelope.still_running ?? null) as TodoStillRunning | null,
  };
}

/**
 * Clear the lifecycle fields the server invalidates on a done transition. `done: false` reopens and the server clears
 * completion provenance and cancellation; `done: true` owner-completes and clears a failed-start marker plus any
 * stale `done_by`/reason. The fields are set to the Todo zero state (`undefined`/`null`) so the optimistic merge and
 * the explicit `putTodo` stamp cannot resurrect them.
 */
function clearTransitionLifecycle(next: Todo, doneTarget: boolean): void {
  next.done_by = undefined;
  next.done_reason = undefined;
  next.start_error = undefined;
  next.cancelled_at = null;
  next.cancelled_reason = undefined;
  if (doneTarget) {
    // Completion stamps done_at from the receipt below; a reopen clears it authoritatively.
    return;
  }
  next.done_at = null;
}

/**
 * Fold a scalar receipt onto the known client row. Base lifecycle clocks are authoritative across every Task-written
 * version (an absent `omitzero` clock means cleared), so they replace the base values with `null` when missing. The
 * additive v2 scalars are applied only when the Manager sent them: an absent v2 field on an older Manager must not
 * erase a value the list projection already holds. The exception is an explicit done transition, whose server-side
 * invalidation clears the stale provenance/cancellation fields even when the narrow receipt omits them.
 */
export function taskWriteAckToTodo(ack: TaskWriteAck, base?: Todo, transition?: TaskWriteAckTransition): Todo {
  const next: Todo = { ...(base as Todo) };
  next.id = ack.id;
  if (ack.manager) next.manager = ack.manager;
  if (ack.title !== undefined) next.title = ack.title;
  if (ack.notes !== undefined) next.notes = ack.notes;
  if (ack.created_at !== undefined) next.created_at = ack.created_at;
  if (ack.updated_at !== undefined) next.updated_at = ack.updated_at;
  // omitzero clocks: absent is the zero/cleared state.
  next.done_at = ack.done_at ?? null;
  next.reopened_at = ack.reopened_at ?? null;
  next.seen_at = ack.seen_at ?? null;
  if (ack.quiet !== undefined) next.quiet = ack.quiet;
  // v2 additive scalars: only overwrite when the receipt carried them.
  if (ack.cancelled_at !== undefined) next.cancelled_at = ack.cancelled_at;
  if (ack.due_at !== undefined) next.due_at = ack.due_at;
  if (ack.project !== undefined) next.project = ack.project;
  if (ack.priority !== undefined) {
    // The client Todo vocabulary folds the explicit "normal" alias to the stored empty default (task-core-wire).
    next.priority = ack.priority === "normal" ? "" : ack.priority;
  }
  // A requested done transition invalidates provenance the narrow receipt does not carry. Apply after the clock fold so
  // a reopen's authoritative absent done_at and the cleared cancellation state win over base residue.
  if (transition?.done !== undefined) clearTransitionLifecycle(next, transition.done);
  return next;
}

/**
 * The normalized write reply. It stays assignable to `TodoWriteDelta` (whose `still_running` is a non-null optional);
 * an explicit JSON `null` scalar is folded to `undefined`, which every consumer treats as "nothing still running".
 */
export type NormalizedTaskWriteReply = TodoWriteDelta & { todo?: Todo };

/**
 * Normalize either write-reply shape into the `TodoWriteDelta & { todo? }` the existing confirmation/settle path
 * consumes. A scalar `/tasks` receipt is folded onto `base`; a legacy `/todos` rich reply is returned untouched so its
 * summary/counts delta keeps its exact behavior. `still_running` is hoisted for callers that need the close-work notice.
 * The optional `transition` carries the patch's target `done` value for stale-field invalidation.
 */
export function normalizeTaskWriteReply(
  raw: unknown,
  base?: Todo,
  transition?: TaskWriteAckTransition,
): NormalizedTaskWriteReply {
  const scalar = parseTaskWriteAckReply(raw);
  if (scalar) {
    return {
      todo: taskWriteAckToTodo(scalar.task, base, transition),
      still_running: scalar.still_running ?? undefined,
    };
  }
  return (raw ?? {}) as NormalizedTaskWriteReply;
}
