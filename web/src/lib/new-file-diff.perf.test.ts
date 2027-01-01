// A new file, or an edit from or to nothing, has one side without lines: every line of the other side is the change.
// Comparing the two would cost the square of its lines to say so, in the edit's row and in the changed-files card.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { diffStats, editDiffs, lineDiff } from "../views/chat/ActionRow";
import { editCounts, lineCounts } from "./turn-changes";
import type { Item } from "./types";

/** Every Myers pass keeps its frontier in an Int32Array, so the arrays made tell whether one ran. */
let frontiers = 0;
beforeEach(() => {
  frontiers = 0;
  vi.stubGlobal("Int32Array", class extends Int32Array {
    constructor(length: number) {
      super(length);
      frontiers++;
    }
  });
});
afterEach(() => vi.unstubAllGlobals());

const signs = (oldText: string, newText: string) => lineDiff(oldText, newText).map((l) => `${l.kind}:${l.text}`);

describe("an edit with one side empty", () => {
  it.each([
    ["a new file", "", "a\n\nb\n", ["add:a", "add:", "add:b"]],
    ["all removed", "a\nb", "", ["del:a", "del:b"]],
    ["an empty line added", "", "\n", ["add:"]],
    ["an empty line removed", "\n", "", ["del:"]],
    ["nothing at all", "", "", []],
  ])("draws and counts %s without comparing lines", (_, oldText, newText, drawn) => {
    expect(signs(oldText, newText)).toEqual(drawn);
    expect(lineCounts(oldText, newText)).toEqual(diffStats([lineDiff(oldText, newText)]));
    expect(frontiers).toBe(0);
  });

  it("holds for a Write call's row and its count in the card", () => {
    const content = Array.from({ length: 300 }, (_, i) => `line ${i}`).join("\n");
    const use: Item = { id: "w#0", seq: 1, role: "assistant", kind: "tool_use", tool_name: "Write", tool_input: { file_path: "/work/a.ts", content } };
    expect(diffStats(editDiffs(use)!)).toEqual({ add: 300, del: 0 });
    expect(editCounts(use)).toEqual({ add: 300, del: 0 });
    expect(frontiers).toBe(0);
  });
});

it("still compares two sides that both have lines, one each at the least", () => {
  expect(signs("a", "a")).toEqual(["same:a"]);
  expect(signs("a\nb", "a\nc")).toEqual(["same:a", "del:b", "add:c"]);
  expect(frontiers).toBeGreaterThan(0);
  frontiers = 0;
  expect(lineCounts("a", "a")).toEqual({ add: 0, del: 0 });
  expect(lineCounts("a\nb", "a\nc")).toEqual({ add: 1, del: 1 });
  expect(frontiers).toBeGreaterThan(0);
});

it("still draws and counts texts too big to compare as all out, then all in", () => {
  const before = "a\n".repeat(30_000), after = "b\n".repeat(30_001), drawn = lineDiff(before, after);
  expect([drawn[0].kind, drawn.at(-1)!.kind]).toEqual(["del", "add"]);
  expect(diffStats([drawn])).toEqual({ add: 30_001, del: 30_000 });
  expect(lineCounts(before, after)).toEqual({ add: 30_001, del: 30_000 });
});
