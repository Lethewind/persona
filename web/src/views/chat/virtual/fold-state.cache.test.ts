// @vitest-environment jsdom
// The fold state is kept per segment until the expansion memory is written: it must equal a fresh computation.
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { beforeEach, describe, expect, it } from "vitest";
import { chatLines } from "../../../lib/turns";
import { rekeyExpanded } from "../carry-over";
import { expandedEntries, expansionVersion, forgetExpanded, MAX_EXPANDED_ENTRIES, openExpanded, openFoldRange, useLiveOverride } from "../expanded";
import { segmentFoldState } from "./fold-state";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

beforeEach(() => forgetExpanded());

function fixture() {
  const line = chatLines([
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "question" },
    { id: "a2#0", seq: 2, role: "assistant", kind: "text", text: "answer" },
  ]).find((l) => l.kind === "segment");
  if (!line || line.kind !== "segment") throw new Error("no segment");
  return line.seg;
}

/** A copy is a new object, so nothing is kept for it: the answer computed from scratch. */
const fresh = (scope: string, seg: ReturnType<typeof fixture>, identity?: string) => segmentFoldState(scope, { ...seg }, identity);

describe("kept segment fold state", () => {
  it("equals a fresh computation after every kind of write", () => {
    const seg = fixture();
    const same = () => expect(segmentFoldState("m/s:", seg)).toBe(fresh("m/s:", seg));
    same();
    openExpanded(["m/s:g:u1#0"]);
    same();
    expect(segmentFoldState("m/s:", seg)).toBe("m/s:g:u1#0");
    openFoldRange("m/s:", 1, 2);
    same();
    expect(segmentFoldState("m/s:", seg)).toBe("m/s:g:u1#0,range:1-2");
    forgetExpanded();
    same();
    expect(segmentFoldState("m/s:", seg)).toBe("");
  });

  it("drops an entry evicted by the cap", () => {
    const seg = fixture();
    openExpanded(["m/s:g:u1#0"]);
    expect(segmentFoldState("m/s:", seg)).toBe("m/s:g:u1#0");
    openExpanded(Array.from({ length: MAX_EXPANDED_ENTRIES }, (_, i) => `other:${i}`));
    expect(segmentFoldState("m/s:", seg)).toBe("");
  });

  it("is not shared across scopes or identities", () => {
    const seg = fixture();
    openExpanded(["m/s:g:u1#0", "m/t:work:turn-9"]);
    expect(segmentFoldState("m/s:", seg)).toBe("m/s:g:u1#0");
    expect(segmentFoldState("m/t:", seg)).toBe("");
    expect(segmentFoldState("m/t:", seg, "turn-9")).toBe("m/t:work:turn-9");
    expect(segmentFoldState("m/t:", seg)).toBe("");
  });

  it("scans the memory once until it is written", () => {
    openExpanded(["m/s:a"]);
    const first = expandedEntries("m/s:");
    expect(expandedEntries("m/s:")).toBe(first);
    const version = expansionVersion();
    openExpanded(["m/s:b"]);
    expect(expansionVersion()).toBeGreaterThan(version);
    expect(expandedEntries("m/s:")).toEqual([["m/s:a", true], ["m/s:b", true]]);
  });

  it("follows a live override through completion, which removes it", () => {
    const seg = fixture();
    const key = "m/s:work-u1#0";
    let setOpen!: (next: boolean) => void;
    function Probe({ running }: { running: boolean }) {
      [, setOpen] = useLiveOverride(key, running);
      return null;
    }
    const root = createRoot(document.createElement("div"));
    act(() => root.render(createElement(Probe, { running: true })));
    act(() => setOpen(true));
    expect(segmentFoldState("m/s:", seg)).toBe(key);
    act(() => root.render(createElement(Probe, { running: false })));
    expect(segmentFoldState("m/s:", seg)).toBe("");
    expect(segmentFoldState("m/s:", seg)).toBe(fresh("m/s:", seg));
    act(() => root.unmount());
  });

  it("invalidates cached fold state and expandedEntries when carry-over rekeys keptOpen", () => {
    const seg = fixture();
    openExpanded(["m/s:g:u1#0"]);
    openFoldRange("m/s:", 1, 2);
    expect(segmentFoldState("m/s:", seg)).toBe("m/s:g:u1#0,range:1-2");
    const vBefore = expansionVersion();

    rekeyExpanded(
      "m/s:",
      (key) => (key === "g:u1#0" ? "g:other#0" : undefined),
      (seq) => seq + 10,
    );

    expect(expansionVersion()).toBeGreaterThan(vBefore);
    expect(expandedEntries("m/s:")).toEqual([["m/s:g:other#0", true]]);
    expect(segmentFoldState("m/s:", seg)).toBe("");
    expect(segmentFoldState("m/s:", seg)).toBe(fresh("m/s:", seg));
  });
});
