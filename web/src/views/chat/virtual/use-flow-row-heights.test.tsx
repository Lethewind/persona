// @vitest-environment jsdom
import { act, useRef, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useFlowRowHeights } from "./use-flow-row-heights";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

/** A ResizeObserver stand-in that records what it watches and lets a test report a row's height. */
class FakeResizeObserver {
  static all: FakeResizeObserver[] = [];
  watched = new Set<Element>();
  observe = vi.fn((el: Element) => void this.watched.add(el));
  unobserve = vi.fn((el: Element) => void this.watched.delete(el));
  disconnect = vi.fn(() => this.watched.clear());
  constructor(private readonly cb: ResizeObserverCallback) {
    FakeResizeObserver.all.push(this);
  }
  report(sizes: [Element, number][]) {
    this.cb(sizes.map(([target, h]) => ({ target, borderBoxSize: [{ blockSize: h, inlineSize: 300 }] }) as unknown as ResizeObserverEntry), this as unknown as ResizeObserver);
  }
}

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  FakeResizeObserver.all = [];
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function Flow({ keys, heights, windowed = false, tick = 0 }: { keys: string[]; heights: Map<string, number>; windowed?: boolean; tick?: number }) {
  const [scroller, setScroller] = useState<HTMLDivElement | null>(null);
  const win = useRef<object | null>(null);
  win.current = windowed ? {} : null;
  useFlowRowHeights(scroller, heights, win);
  return (
    <div ref={setScroller} data-tick={tick}>
      {keys.map((k) => <div key={k} className="contents" data-flow-row={k}><section data-row={k}>{k}</section></div>)}
    </div>
  );
}
const row = (k: string) => host.querySelector(`[data-row="${k}"]`)!;

describe("useFlowRowHeights (#36378)", () => {
  it("keeps each flow row's height from the observer and reads no layout in a render", async () => {
    const rect = vi.spyOn(HTMLElement.prototype, "getBoundingClientRect");
    const heights = new Map<string, number>();
    await act(async () => root.render(<Flow keys={["a", "b"]} heights={heights} />));
    const ro = FakeResizeObserver.all.at(-1)!;
    expect([...ro.watched]).toEqual([row("a"), row("b")]);
    act(() => ro.report([[row("a"), 120], [row("b"), 80]]));
    expect([...heights]).toEqual([["a", 120], ["b", 80]]);
    // more renders with the same rows observe nothing new
    for (let i = 1; i <= 3; i++) await act(async () => root.render(<Flow keys={["a", "b"]} heights={heights} tick={i} />));
    expect(ro.observe).toHaveBeenCalledTimes(2);
    expect(rect).not.toHaveBeenCalled();
    // a grown row reports again; a row that comes is observed; a row that goes takes its height with it
    await act(async () => root.render(<Flow keys={["b", "c"]} heights={heights} />));
    expect(ro.unobserve).toHaveBeenCalledTimes(1);
    expect(ro.watched.has(row("c"))).toBe(true);
    act(() => ro.report([[row("b"), 96], [row("c"), 40]]));
    expect([...heights].sort()).toEqual([["b", 96], ["c", 40]]);
  });

  it("observes every row again for a new map, and lets go once the window takes over", async () => {
    const first = new Map<string, number>();
    await act(async () => root.render(<Flow keys={["a", "b"]} heights={first} />));
    const old = FakeResizeObserver.all.at(-1)!;
    const next = new Map<string, number>();
    await act(async () => root.render(<Flow keys={["a", "b"]} heights={next} />));
    expect(old.disconnect).toHaveBeenCalledTimes(1);
    const ro = FakeResizeObserver.all.at(-1)!;
    expect(ro).not.toBe(old);
    expect([...ro.watched]).toEqual([row("a"), row("b")]);
    act(() => ro.report([[row("a"), 50]]));
    expect([...next]).toEqual([["a", 50]]);
    expect(first.size).toBe(0);
    await act(async () => root.render(<Flow keys={["a", "b"]} heights={next} windowed />));
    expect(ro.disconnect).toHaveBeenCalledTimes(1);
  });
});
