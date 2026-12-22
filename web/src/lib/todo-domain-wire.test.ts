import { describe, expect, it } from "vitest";
import type { TaskSummary } from "../features/tasks/types";
import {
  isPersonalDomainRow,
  mergeDomainTodoRows,
  moduleFeatureEnabled,
  personalItemToTodo,
  splitTodoPatchByDomain,
  taskDomainBackboneEnabled,
  taskSummaryToTodo,
} from "./todo-domain-wire";

const summary = (over: Partial<TaskSummary> = {}): TaskSummary =>
  ({
    id: "todo_a",
    manager: "m1",
    title: "Ship it",
    phase: "working",
    updated_at: "2026-12-01T00:00:00Z",
    ...over,
  }) as TaskSummary;

describe("taskDomainBackboneEnabled", () => {
  it("is on only with the contract feature or kernel flag", () => {
    expect(taskDomainBackboneEnabled([], false)).toBe(false);
    expect(taskDomainBackboneEnabled(undefined, undefined)).toBe(false);
    expect(taskDomainBackboneEnabled(["other"], false)).toBe(false);
    expect(taskDomainBackboneEnabled(["tasks_contracts_v1"], false)).toBe(true);
    expect(taskDomainBackboneEnabled([], true)).toBe(true);
  });
});

describe("moduleFeatureEnabled", () => {
  it("matches the exact feature", () => {
    expect(moduleFeatureEnabled(["module.personal-todos"], "module.personal-todos")).toBe(true);
    expect(moduleFeatureEnabled(["module.task-workspace"], "module.personal-todos")).toBe(false);
    expect(moduleFeatureEnabled(undefined, "x")).toBe(false);
  });
});

describe("taskSummaryToTodo", () => {
  it("spreads the overlap and defaults created_at from updated_at", () => {
    const todo = taskSummaryToTodo(summary());
    expect(todo.id).toBe("todo_a");
    expect(todo.title).toBe("Ship it");
    expect(todo.manager).toBe("m1");
    expect(todo.created_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.updated_at).toBe("2026-12-01T00:00:00Z");
    expect(todo.done_at).toBeUndefined();
  });

  it("uses an explicit created_at and folds normal priority to empty", () => {
    const todo = taskSummaryToTodo(summary({ created_at: "2026-11-01T00:00:00Z", priority: "normal" }));
    expect(todo.created_at).toBe("2026-11-01T00:00:00Z");
    expect(todo.priority).toBe("");
  });

  it("derives closed clocks from phase only when the wire omits them", () => {
    const done = taskSummaryToTodo(summary({ phase: "done" }));
    expect(done.done_at).toBe("2026-12-01T00:00:00Z");
    const cancelled = taskSummaryToTodo(summary({ phase: "cancelled" }));
    expect(cancelled.cancelled_at).toBe("2026-12-01T00:00:00Z");
    // Explicit clocks win over the phase-derived fallback.
    const explicit = taskSummaryToTodo(summary({ phase: "done", done_at: "2026-12-02T00:00:00Z" }));
    expect(explicit.done_at).toBe("2026-12-02T00:00:00Z");
  });

  it("throws on a row without an id", () => {
    expect(() => taskSummaryToTodo({} as TaskSummary)).toThrow(/id/);
  });
});

describe("personalItemToTodo", () => {
  it("maps the personal item into the Todo cache shape with human classification", () => {
    const todo = personalItemToTodo(
      {
        id: "todo_p",
        title: "Buy milk",
        notes: "oat",
        created_at: "2026-12-01T00:00:00Z",
        updated_at: "2026-12-01T01:00:00Z",
        due_date: "2026-12-03",
        priority: "high",
      },
      "m1",
    );
    expect(todo).toMatchObject({
      id: "todo_p",
      title: "Buy milk",
      notes: "oat",
      manager: "m1",
      due_date: "2026-12-03",
      priority: "high",
      item_type: "personal",
      audience: "human",
      done_at: null,
    });
  });

  it("throws without an id", () => {
    expect(() => personalItemToTodo({ id: "", title: "x", created_at: "", updated_at: "" })).toThrow(/id/);
  });
});

describe("mergeDomainTodoRows", () => {
  it("deduplicates by id with Core tasks winning and keeps order", () => {
    const core = [taskSummaryToTodo(summary({ id: "shared" as TaskSummary["id"], title: "core" }))];
    const personal = [
      personalItemToTodo({ id: "shared", title: "personal", created_at: "a", updated_at: "b" }),
      personalItemToTodo({ id: "p2", title: "p2", created_at: "a", updated_at: "b" }),
    ];
    const merged = mergeDomainTodoRows(core, personal);
    expect(merged.map((t) => t.id)).toEqual(["shared", "p2"]);
    expect(merged[0].title).toBe("core");
  });

  it("drops malformed rows", () => {
    expect(mergeDomainTodoRows([{ id: "a" } as never], [{ id: "" } as never])).toEqual([{ id: "a" }]);
  });
});

describe("splitTodoPatchByDomain", () => {
  it("partitions personal schedule scalars out of the Core patch", () => {
    const { core, personal } = splitTodoPatchByDomain({
      title: "x", done: true, due_at: "2026-12-03T10:00:00Z", due_date: "2026-12-03", remind_at: null, priority: "high",
    });
    expect(core).toEqual({ title: "x", done: true, due_at: "2026-12-03T10:00:00Z", priority: "high" });
    expect(personal).toEqual({ due_date: "2026-12-03", remind_at: null });
  });

  it("leaves non-schedule patches entirely on Core", () => {
    const { core, personal } = splitTodoPatchByDomain({ project: "p", part_of: "g" });
    expect(core).toEqual({ project: "p", part_of: "g" });
    expect(personal).toEqual({});
  });
});

describe("isPersonalDomainRow", () => {
  it("recognizes explicit personal classification and human audience", () => {
    expect(isPersonalDomainRow({ item_type: "personal" })).toBe(true);
    expect(isPersonalDomainRow({ audience: "human" })).toBe(true);
    expect(isPersonalDomainRow({ item_type: "task" })).toBe(false);
    expect(isPersonalDomainRow(undefined)).toBe(false);
  });
});
