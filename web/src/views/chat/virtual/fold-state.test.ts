// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { beforeEach, describe, expect, it } from "vitest";
import { chatLines } from "../../../lib/turns";
import { forgetExpanded, openExpanded, openFoldRange, useLiveOverride } from "../expanded";
import { segmentFoldState } from "./fold-state";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeEach(() => forgetExpanded());

// Minimal segment fixture: chatLines gives a real Segment with user/answer ids.
function fixture() {
  const line = chatLines([
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "question" },
    { id: "a2#0", seq: 2, role: "assistant", kind: "text", text: "answer" },
  ]).find((l) => l.kind === "segment");
  if (!line || line.kind !== "segment") throw new Error("no segment");
  return { seg: line.seg, lineId: line.id };
}

describe("segment fold state", () => {
  it("is empty while nothing under the exchange is open", () => {
    const { seg, lineId } = fixture();
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe("");
  });

  it("includes only expansions relating to this exchange", () => {
    const { seg, lineId } = fixture();
    openExpanded(["mac/s1:work:u1#0", "mac/s1:other", "mac/s1:g:a2#0", "mac/s1:closed:x"]);
    const state = segmentFoldState("mac/s1:", seg, lineId);
    expect(state).toContain("mac/s1:work:u1#0");
    expect(state).toContain("mac/s1:g:a2#0");
    expect(state).not.toContain("mac/s1:other");
    expect(state).not.toContain("closed:x");
  });

  it("tracks overlapping fold ranges in a stable order and ignores distant ranges", () => {
    const { seg, lineId } = fixture();
    openFoldRange("mac/s1:", 10, 20);
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe("");
    openFoldRange("mac/s1:", 2, 4);
    openFoldRange("mac/s1:", 1, 1);
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe("range:1-1,range:2-4");
  });

  it("is stable across unrelated expansions, and changes when this exchange opens", () => {
    const { seg, lineId } = fixture();
    openExpanded(["mac/s1:g:u1#0"]);
    const first = segmentFoldState("mac/s1:", seg, lineId);
    openExpanded(["mac/s1:elsewhere"]);
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe(first);
    openExpanded(["mac/s1:g:a2#0"]);
    expect(segmentFoldState("mac/s1:", seg, lineId)).not.toBe(first);
  });

  it("tracks live work-group expansion overrides so collapsed and expanded live rows use distinct height cache keys", () => {
    const { seg, lineId } = fixture();
    const key = `mac/s1:work-turn-${lineId}`;
    let setOpen!: (next: boolean) => void;
    function Probe() {
      const [, set] = useLiveOverride(key, true);
      setOpen = set;
      return null;
    }
    const host = document.createElement("div");
    const root = createRoot(host);
    act(() => root.render(createElement(Probe)));
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe("");
    act(() => setOpen(true));
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe(key);
    act(() => setOpen(false));
    expect(segmentFoldState("mac/s1:", seg, lineId)).toBe("");
    act(() => root.unmount());
  });
});
