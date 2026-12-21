// Unit coverage for the tasks_write_ack_v2 scalar receipt parser and its fold onto the legacy Todo row
// (#34745, #34278, W2-S5a). The adapter is pure: malformed or foreign bodies must be rejected so callers keep
// treating them as the legacy rich reply rather than fabricating a row.
import { describe, expect, it } from "vitest";
import {
  normalizeTaskWriteReply,
  parseTaskWriteAck,
  parseTaskWriteAckReply,
  taskWriteAckToTodo,
  type TaskWriteAck,
} from "./task-write-ack";
import type { Todo } from "./todos";

/** Treat a partial raw receipt as the parsed contract for fold inputs (the parser is exercised separately). */
function ack(fields: Record<string, unknown>): TaskWriteAck {
  return fields as unknown as TaskWriteAck;
}

const baseTodo: Todo = {
  id: "t1",
  title: "Old title",
  created_at: "2026-01-01T00:00:00Z",
  updated_at: "2026-01-02T00:00:00Z",
  done_at: "2026-01-03T00:00:00Z",
  reopened_at: "2026-01-04T00:00:00Z",
  seen_at: "2026-01-05T00:00:00Z",
  priority: "high",
  project: "old-project",
  due_at: "2026-02-01T00:00:00Z",
};

describe("parseTaskWriteAck", () => {
  it("parses the base scalar row and the four tasks_write_ack_v2 scalars", () => {
    const ack = parseTaskWriteAck({
      id: "t1",
      manager: "m1",
      title: "New title",
      notes: "notes",
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-02T00:00:00Z",
      done_at: "2026-01-03T00:00:00Z",
      cancelled_at: "2026-01-06T00:00:00Z",
      due_at: "2026-03-01T00:00:00Z",
      project: "proj-x",
      priority: "high",
      quiet: true,
    });
    expect(ack).not.toBeNull();
    expect(ack).toMatchObject({
      id: "t1",
      manager: "m1",
      title: "New title",
      notes: "notes",
      cancelled_at: "2026-01-06T00:00:00Z",
      due_at: "2026-03-01T00:00:00Z",
      project: "proj-x",
      priority: "high",
      quiet: true,
    });
  });

  it("accepts the v2 envelope with an explicit null still_running", () => {
    const reply = parseTaskWriteAckReply({ task: { id: "t1" }, still_running: null });
    expect(reply?.task.id).toBe("t1");
    expect(reply?.still_running).toBeNull();
  });

  it("rejects non-objects, arrays, missing/blank id, and a legacy rich reply", () => {
    expect(parseTaskWriteAck(null)).toBeNull();
    expect(parseTaskWriteAck("nope")).toBeNull();
    expect(parseTaskWriteAck([])).toBeNull();
    expect(parseTaskWriteAck({})).toBeNull();
    expect(parseTaskWriteAck({ id: "" })).toBeNull();
    expect(parseTaskWriteAck({ id: 42 })).toBeNull();
    // Legacy /todos PATCH body: { todo: {...}, ok, summary, counts }.
    expect(parseTaskWriteAck({ todo: { id: "t1" }, ok: true })).toBeNull();
    expect(parseTaskWriteAckReply({ todo: { id: "t1" } })).toBeNull();
  });

  it("ignores wrong-typed scalar fields instead of crashing", () => {
    const parsed = parseTaskWriteAck({ id: "t1", title: 7, priority: false, quiet: "yes", project: 3 });
    expect(parsed).toEqual({ id: "t1" });
  });

  it("decodes priority through the generated closed set and rejects a future unknown priority", () => {
    expect(parseTaskWriteAck({ id: "t1", priority: "high" })?.priority).toBe("high");
    expect(parseTaskWriteAck({ id: "t1", priority: "normal" })?.priority).toBe("normal");
    expect(parseTaskWriteAck({ id: "t1", priority: "low" })?.priority).toBe("low");
    // A newer manager's value must not be forged into an ordinary Todo priority string.
    expect(parseTaskWriteAck({ id: "t1", priority: "ultra" })?.priority).toBeUndefined();
  });
});

describe("taskWriteAckToTodo", () => {
  it("folds provided scalars onto the known row", () => {
    const todo = taskWriteAckToTodo(
      ack({ id: "t1", title: "Done", done_at: "2026-03-01T00:00:00Z", priority: "low", project: "p2" }),
      baseTodo,
    );
    expect(todo.title).toBe("Done");
    expect(todo.done_at).toBe("2026-03-01T00:00:00Z");
    expect(todo.priority).toBe("low");
    expect(todo.project).toBe("p2");
    // Fields the receipt did not carry are retained from the base.
    expect(todo.notes).toBeUndefined();
    expect(todo.due_at).toBe("2026-02-01T00:00:00Z");
  });

  it("treats absent omitzero lifecycle clocks as cleared (null)", () => {
    // A TaskWritten with no done_at/reopened_at/seen_at means the zero state.
    const todo = taskWriteAckToTodo(ack({ id: "t1" }), baseTodo);
    expect(todo.done_at).toBeNull();
    expect(todo.reopened_at).toBeNull();
    expect(todo.seen_at).toBeNull();
  });

  it("maps the v2 closed priority normal to the Todo empty-default vocabulary", () => {
    expect(taskWriteAckToTodo(ack({ id: "t1", priority: "normal" })).priority).toBe("");
    expect(taskWriteAckToTodo(ack({ id: "t1", priority: "high" })).priority).toBe("high");
    expect(taskWriteAckToTodo(ack({ id: "t1", priority: "low" })).priority).toBe("low");
  });

  it("does not let an absent additive v2 scalar erase a known base value (older manager)", () => {
    const todo = taskWriteAckToTodo(ack({ id: "t1", done_at: "2026-03-01T00:00:00Z" }), baseTodo);
    expect(todo.project).toBe("old-project");
    expect(todo.due_at).toBe("2026-02-01T00:00:00Z");
    expect(todo.priority).toBe("high");
    expect(todo.cancelled_at).toBeUndefined();
  });

  it("clears stale done provenance and cancellation on a reopen even when the narrow receipt omits them (W2-S5b P2)", () => {
    const stale: Todo = {
      ...baseTodo,
      done_at: "2026-01-03T00:00:00Z",
      done_by: "review",
      done_reason: "reviewed and closed",
      start_error: "the agent did not start",
      cancelled_at: "2026-01-06T00:00:00Z",
      cancelled_reason: "superseded",
    };
    // The real TaskWritten receipt carries no done_by/done_reason/start_error and omits cancelled_at at zero.
    const todo = taskWriteAckToTodo(ack({ id: "t1", reopened_at: "2026-03-02T00:00:00Z" }), stale, { done: false });
    expect(todo.done_at).toBeNull();
    expect(todo.done_by).toBeUndefined();
    expect(todo.done_reason).toBeUndefined();
    expect(todo.start_error).toBeUndefined();
    expect(todo.cancelled_at).toBeNull();
    expect(todo.cancelled_reason).toBeUndefined();
    expect(todo.reopened_at).toBe("2026-03-02T00:00:00Z");
  });

  it("clears a failed-start marker and stale provenance on owner completion (W2-S5b P2)", () => {
    const stale: Todo = {
      ...baseTodo,
      done_at: "2026-01-03T00:00:00Z",
      done_by: "auto",
      done_reason: "agent finished",
      start_error: "the agent did not start",
    };
    const todo = taskWriteAckToTodo(ack({ id: "t1", done_at: "2026-03-01T00:00:00Z" }), stale, { done: true });
    expect(todo.done_at).toBe("2026-03-01T00:00:00Z");
    expect(todo.done_by).toBeUndefined();
    expect(todo.done_reason).toBeUndefined();
    expect(todo.start_error).toBeUndefined();
    expect(todo.cancelled_at).toBeNull();
  });

  it("does not invalidate provenance for a non-done patch that carries no transition", () => {
    const stale: Todo = { ...baseTodo, done_by: "review", start_error: "boom" };
    const todo = taskWriteAckToTodo(ack({ id: "t1", title: "Renamed" }), stale);
    expect(todo.title).toBe("Renamed");
    expect(todo.done_by).toBe("review");
    expect(todo.start_error).toBe("boom");
  });

  it("builds a usable Todo without a base row", () => {
    const todo = taskWriteAckToTodo(ack({ id: "t9", title: "Fresh" }));
    expect(todo.id).toBe("t9");
    expect(todo.title).toBe("Fresh");
    expect(todo.done_at).toBeNull();
  });
});

describe("normalizeTaskWriteReply", () => {
  it("normalizes a scalar envelope into the todo delta shape", () => {
    const r = normalizeTaskWriteReply({ task: { id: "t1", title: "X" } }, baseTodo);
    expect(r.todo?.id).toBe("t1");
    expect(r.todo?.title).toBe("X");
    expect(r.todo?.done_at).toBeNull();
  });

  it("passes a legacy rich reply through untouched, including its count delta", () => {
    const legacy = {
      ok: true,
      todo: { id: "t1", title: "Legacy", created_at: "c", updated_at: "u" },
      counts: { open: 3 },
      base_count_revision: 7,
      count_revision: 8,
      summary: { section: "working" },
    };
    const r = normalizeTaskWriteReply(legacy, baseTodo);
    expect(r).toBe(legacy);
    expect(r.todo?.title).toBe("Legacy");
    expect(r.counts).toEqual({ open: 3 });
  });

  it("treats an explicit null still_running as undefined for the delta type", () => {
    const r = normalizeTaskWriteReply({ task: ack({ id: "t1" }), still_running: null });
    expect(r.still_running).toBeUndefined();
  });

  it("tolerates null/undefined bodies", () => {
    expect(normalizeTaskWriteReply(null).todo).toBeUndefined();
    expect(normalizeTaskWriteReply(undefined).todo).toBeUndefined();
  });
});
