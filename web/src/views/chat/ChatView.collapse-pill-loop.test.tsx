// @vitest-environment jsdom
// The "collapse earlier sessions" pill's sync (ChatView.tsx syncCollapseEarlierPill) runs from a layout effect on
// every commit that changes the chat's lines, and from every windowed-row commit. Setting the hidden pill to hidden
// again there is not free: while the chat's fiber holds a pending lower-priority update (a transition the sync renders
// keep skipping), React cannot bail the same value out early, so the set renders the whole view again; the skipped
// update makes a later functional update re-apply on every render (a new array, same rows), which runs the effect
// again. Under a streaming reply that chained past React's nested-update limit (#185) and the chat became its error
// page. jsdom never produces that pending state from the real ChatView, so this drives the same structure directly:
// the unguarded set loops to the limit, the guard ChatView uses (set only a change) settles.
import { act, startTransition, useLayoutEffect, useMemo, useRef, useState } from "react";
import { flushSync } from "react-dom";
import { createRoot } from "react-dom/client";
import { describe, expect, it } from "vitest";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function renderLoop(guarded: boolean): { renders: number; error: unknown } {
  let renders = 0;
  let push: () => void = () => {};
  function View() {
    renders++;
    const [, setShowPill] = useState(false);
    const pillShown = useRef(false); // ChatView's collapsePillShown
    const [lines, setLines] = useState<number[]>([1, 2, 3]);
    push = () => {
      startTransition(() => setLines((l) => [...l, l.length + 1])); // skipped by the sync renders below
      flushSync(() => setLines((l) => l.slice())); // re-applied on each of them: a new array every render
    };
    const rows = useMemo(() => lines.map((n) => n * 2), [lines]);
    useLayoutEffect(() => {
      const next = false;
      if (guarded) {
        if (pillShown.current === next) return;
        pillShown.current = next;
      }
      setShowPill(next);
    }, [rows]);
    return <div>{rows.length}</div>;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<View />));
  const before = renders;
  let error: unknown = null;
  try {
    act(() => push());
  } catch (e) {
    error = e;
  }
  act(() => root.unmount());
  return { renders: renders - before, error };
}

describe("collapse pill sync under a pending transition", () => {
  it("loops to React's update limit when it sets an unchanged value", () => {
    const { error } = renderLoop(false);
    expect(String(error)).toContain("Maximum update depth exceeded");
  });

  it("settles when only a change is set", () => {
    const { renders, error } = renderLoop(true);
    expect(error).toBeNull();
    expect(renders).toBeLessThanOrEqual(3);
  });
});
