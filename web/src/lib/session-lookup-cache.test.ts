import { describe, expect, it, vi } from "vitest";
import { taskSessionLookup } from "./store";
import { makeSessionLookup } from "./todos";
import type { Session } from "./types";

const row = (machine_id: string, session_id: string, title: string): Session =>
  ({ machine_id, session_id, title, cwd: "/w", state: "idle", status: "idle", updated_at: "2026-01-01T00:00:00Z" });

/** Counts how often the array is walked: by iteration (index build) or by find. */
function watched(rows: Session[]) {
  const walk = vi.fn(rows[Symbol.iterator].bind(rows));
  rows[Symbol.iterator] = walk as unknown as Session[][typeof Symbol.iterator];
  return walk;
}

describe("session lookup index", () => {
  const rows = [row("a", "1", "first"), row("b", "1", "other machine"), row("a", "1", "second"), row("a", "2", "two")];
  const keys = [["a", "1"], ["b", "1"], ["a", "2"], ["a", "missing"], ["missing", "1"], ["a", ""]] as const;

  it("matches the unindexed result for a flat list: the later duplicate wins", () => {
    const lookup = makeSessionLookup(rows);
    for (const [mid, sid] of keys) {
      expect(lookup(mid, sid)).toBe([...rows].reverse().find((s) => s.machine_id === mid && s.session_id === sid));
    }
  });

  it("matches the unindexed result for a record: the first session_id wins, whatever its machine_id", () => {
    const record = { a: rows, empty: [] as Session[] };
    const lookup = makeSessionLookup(record);
    for (const [mid, sid] of [...keys, ["empty", "1"] as const]) {
      expect(lookup(mid, sid)).toBe(((record as Record<string, Session[]>)[mid] ?? []).find((s) => s.session_id === sid));
    }
  });

  it("keeps the two shapes apart when they share an array", () => {
    const shared = [...rows];
    expect(makeSessionLookup(shared)("a", "1")?.title).toBe("second");
    expect(makeSessionLookup({ a: shared })("a", "1")?.title).toBe("first");
    expect(makeSessionLookup(shared)("a", "1")?.title).toBe("second");
  });

  it("indexes each array object once", () => {
    const list = [...rows];
    const machine = [...rows];
    const listWalk = watched(list);
    const machineWalk = watched(machine);
    for (let i = 0; i < 3; i++) {
      makeSessionLookup(list)("a", "1");
      makeSessionLookup({ a: machine })("a", "1");
    }
    expect(listWalk).toHaveBeenCalledTimes(1);
    expect(machineWalk).toHaveBeenCalledTimes(1);
  });

  it("reads a replaced array, including a machine swapped in the same record", () => {
    const record: Record<string, Session[]> = { a: [row("a", "1", "old")] };
    const lookup = makeSessionLookup(record);
    expect(lookup("a", "1")?.title).toBe("old");
    record.a = [row("a", "1", "new")];
    expect(lookup("a", "1")?.title).toBe("new");
    delete record.a;
    expect(lookup("a", "1")).toBeUndefined();
  });

  it("answers undefined for a machine whose list is null, as the unindexed result did", () => {
    const record = { a: null } as unknown as Record<string, Session[]>;
    expect(makeSessionLookup(record)("a", "1")).toBeUndefined();
  });

  it("gives taskSessionLookup the new rows after the store replaces them", () => {
    const at = (title: string) => {
      const list = [row("a", "1", title)];
      return taskSessionLookup({ sessions: {}, sessionSummaries: list, taskRows: {} })("a", "1")?.title;
    };
    expect(at("old")).toBe("old");
    expect(at("new")).toBe("new");
  });
});
