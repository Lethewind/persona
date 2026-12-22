import { describe, expect, it } from "vitest";
import {
  activityTint,
  commitPathspec,
  fileActivity,
  isGitCommit,
} from "./file-activity";
import type { Item } from "./types";
import type { Step } from "./turns";

function tool(partial: Partial<Item> & Pick<Item, "id" | "tool_name">, result?: Item): Step {
  return {
    kind: "tool",
    id: partial.id,
    use: { kind: "tool_use", role: "assistant", seq: 1, ...partial } as Item,
    result,
    images: [],
  };
}

function okResult(id: string): Item {
  return { id: `${id}-r`, kind: "tool_result", role: "user", tool_use_id: id, is_error: false } as Item;
}

describe("git commit detection", () => {
  it("matches git commit but not commit-tree or graph", () => {
    expect(isGitCommit("git commit -m x")).toBe(true);
    expect(isGitCommit("echo a && git commit -am y")).toBe(true);
    expect(isGitCommit("git commit-tree abc -m x")).toBe(false);
    expect(isGitCommit("git commit-graph write")).toBe(false);
  });

  it("extracts explicit pathspecs after --", () => {
    expect(commitPathspec("git commit -m x -- a/b.ts c.ts")).toEqual(["a/b.ts", "c.ts"]);
    expect(commitPathspec("git commit -m x")).toEqual([]);
  });
});

describe("fileActivity", () => {
  it("colors reads, writes and commits with precedence and counts", () => {
    const steps: Step[] = [
      tool({ id: "r1", seq: 1, tool_name: "Read", tool_input: { file_path: "/repo/src/a.ts" } }, okResult("r1")),
      tool({ id: "w1", seq: 2, tool_name: "Edit", tool_input: { file_path: "/repo/src/a.ts" } }, okResult("w1")),
      tool({ id: "w2", seq: 3, tool_name: "Write", tool_input: { file_path: "src/b.ts" } }, okResult("w2")),
      tool(
        { id: "c1", seq: 4, tool_name: "Bash", tool_input: { command: "git commit -m done" } },
        okResult("c1"),
      ),
    ];
    const set = fileActivity(steps, "/repo");
    const byPath = Object.fromEntries(set.files.map((f) => [f.path, f]));
    expect(set.lastSeq).toBe(4);
    expect(byPath["/repo/src/a.ts"]).toMatchObject({ read: 1, write: 1, commit: 1, lastKind: "commit" });
    expect(byPath["/repo/src/b.ts"]).toMatchObject({ read: 0, write: 1, commit: 1 });
    expect(activityTint(byPath["/repo/src/a.ts"])).toBe("commit");
    expect(byPath["/repo/src/a.ts"].kinds).toEqual(["read", "write", "commit"]);
  });

  it("marks only explicit commit pathspecs when given", () => {
    const steps: Step[] = [
      tool({ id: "w1", seq: 1, tool_name: "Write", tool_input: { file_path: "/repo/x.ts" } }, okResult("w1")),
      tool(
        { id: "c1", seq: 2, tool_name: "Bash", tool_input: { command: "git commit -m c -- y.ts" } },
        okResult("c1"),
      ),
    ];
    const set = fileActivity(steps, "/repo");
    const byPath = Object.fromEntries(set.files.map((f) => [f.path, f]));
    expect(byPath["/repo/x.ts"].commit).toBe(0);
    expect(byPath["/repo/y.ts"].commit).toBe(1);
  });

  it("ignores failed and denied calls", () => {
    const failed: Item = { id: "r1", kind: "tool_result", role: "user", tool_use_id: "r1", is_error: true } as Item;
    const steps: Step[] = [
      tool({ id: "r1", seq: 1, tool_name: "Read", tool_input: { file_path: "/repo/secret.ts" } }, failed),
    ];
    expect(fileActivity(steps, "/repo").files).toEqual([]);
  });

  it("counts a folded run's successful edits as writes", () => {
    const foldStep: Step = {
      kind: "fold",
      id: "f1",
      item: {
        id: "fold:1",
        seq: 5,
        kind: "fold",
        fold: { changes: [{ path: "src/c.ts", add: 2, del: 0, exact: true }] },
      } as Item,
    };
    const set = fileActivity([foldStep], "/repo");
    expect(set.files).toHaveLength(1);
    expect(set.files[0]).toMatchObject({ path: "/repo/src/c.ts", write: 1 });
  });

  it("leaves read-only shell commands out of the activity set", () => {
    const steps: Step[] = [
      tool({ id: "b1", seq: 1, tool_name: "Bash", tool_input: { command: "cat src/a.ts && rg foo src" } }, okResult("b1")),
    ];
    expect(fileActivity(steps, "/repo").files).toEqual([]);
  });
});
