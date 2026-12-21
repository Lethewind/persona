// @vitest-environment jsdom
// mergeItems keeps what did not change: the same items merged again (pushed again, read again, a new object with the
// same fields) give back the array it was given, so a chat's state stays the same object and nothing that depends on
// its items renders or runs again. In production one chat merged the same items eight to ten times a second, and each
// new array re-rendered the chat and laid the page out.
import { act, useEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { mergeItems } from "./turns";
import type { Item } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const items = (): Item[] => [
  { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Plan the trip", ts: "2026-12-21T09:00:00Z" },
  { id: "a1#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "t1", tool_name: "Read", tool_input: { path: "notes.md" }, ts: "2026-12-21T09:00:05Z" },
  { id: "a1#1", seq: 3, role: "assistant", kind: "text", text: "Here is a plan.", ts: "2026-12-21T09:00:09Z" },
];

describe("mergeItems keeps what did not change", () => {
  it("returns the same array for the same batch, and for a copy of it", () => {
    const batch = items();
    const have = mergeItems([], batch);
    expect(mergeItems(have, batch)).toBe(have);
    expect(mergeItems(have, items())).toBe(have);
    expect(mergeItems(have, items().slice(1))).toBe(have);
    expect(mergeItems(have, [])).toBe(have);
  });

  it("gives a new array when an item changes or arrives, keeping each unchanged item's object", () => {
    const have = mergeItems([], items());
    const edited = mergeItems(have, [{ ...items()[2], text: "Here is a better plan." }]);
    expect(edited).not.toBe(have);
    expect(edited[0]).toBe(have[0]);
    expect(edited[1]).toBe(have[1]);
    expect(edited[2].text).toBe("Here is a better plan.");

    const grown = mergeItems(have, [{ id: "u2#0", seq: 4, role: "user", kind: "text", text: "Add a museum", ts: "2026-12-21T09:01:00Z" }]);
    expect(grown.map((i) => i.id)).toEqual(["u1#0", "a1#0", "a1#1", "u2#0"]);
    expect(grown.slice(0, 3).every((item, i) => item === have[i])).toBe(true);
  });

  it("still puts an unsorted list in order", () => {
    const sorted = mergeItems([], items());
    const shuffled = [sorted[2], sorted[0], sorted[1]];
    const out = mergeItems(shuffled, items());
    expect(out).not.toBe(shuffled);
    expect(out.map((i) => i.id)).toEqual(["u1#0", "a1#0", "a1#1"]);
  });
});

describe("merging the same batch again in a component", () => {
  let host: HTMLDivElement;
  let root: Root;
  beforeEach(() => {
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("neither re-renders it nor runs its effects on the items again", () => {
    let renders = 0, effects = 0;
    let merge: (batch: Item[]) => void = () => {};
    function Chat() {
      const [list, setList] = useState<Item[]>([]);
      merge = (batch) => setList((have) => mergeItems(have, batch));
      renders++;
      useEffect(() => {
        effects++;
      }, [list]);
      return <span>{list.length}</span>;
    }
    act(() => root.render(<Chat />));
    act(() => merge(items()));
    expect(host.textContent).toBe("3");
    const before = { renders, effects };

    // React may call the component once more before it can tell the state is the same; after that a merge that
    // changes nothing is dropped before any render.
    for (let i = 0; i < 10; i++) act(() => merge(items()));
    expect(effects).toBe(before.effects);
    expect(renders - before.renders).toBeLessThanOrEqual(1);
    expect(host.textContent).toBe("3");
  });
});
