// @vitest-environment jsdom
// The shared motion hooks (#3434): the running bar's token count (merged from RunningStatusBar, the same curve and
// the same snap on a drop) and the rows that just came in. Frames are driven by hand.
import { act, createElement, useRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      return query.includes("reduce") && (globalThis as { __reduce?: boolean }).__reduce === true;
    },
    media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
});
import { COUNT_MS, easeOutCubic, ENTER_MS, MOVE_MS, useArrivals, useCountUp, useReorderGlide } from "./motion";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let frames = new Map<number, FrameRequestCallback>();
let nextFrame = 0;
let clock = 0;
let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  frames = new Map();
  nextFrame = 0;
  clock = 0;
  (globalThis as { __reduce?: boolean }).__reduce = false;
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => {
    frames.set(++nextFrame, f);
    return nextFrame;
  });
  vi.stubGlobal("cancelAnimationFrame", (id: number) => frames.delete(id));
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});
const tick = (ms: number) =>
  act(() => {
    clock += ms;
    const due = [...frames.values()];
    frames.clear();
    due.forEach((f) => f(clock));
  });

function Count({ n }: { n: number }) {
  return <span>{Math.round(useCountUp(n))}</span>;
}
function Rows({ keys }: { keys: string[] }) {
  const fresh = useArrivals(keys);
  return <span>{[...fresh].join(",")}</span>;
}

describe("useCountUp (the running bar's tokens)", () => {
  it("eases up along 1 − (1 − p)³ and lands on the value", () => {
    act(() => root.render(<Count n={100} />));
    expect(host.textContent).toBe("100");
    act(() => root.render(<Count n={1100} />));
    expect(host.textContent).toBe("100");
    tick(0);
    tick(COUNT_MS / 2);
    expect(host.textContent).toBe(String(Math.round(100 + 1000 * easeOutCubic(0.5))));
    tick(COUNT_MS);
    expect(host.textContent).toBe("1100");
    expect(frames.size).toBe(0);
  });

  it("snaps on a drop (a new turn) and under reduced motion", () => {
    act(() => root.render(<Count n={500} />));
    act(() => root.render(<Count n={20} />));
    expect(host.textContent).toBe("20");
    expect(frames.size).toBe(0);
    (globalThis as { __reduce?: boolean }).__reduce = true;
    act(() => root.render(<Count n={900} />));
    expect(host.textContent).toBe("900");
    expect(frames.size).toBe(0);
  });
});

describe("useArrivals", () => {
  it("names only the keys that came after the first draw, for a moment", () => {
    act(() => root.render(<Rows keys={["a", "b"]} />));
    expect(host.textContent).toBe("");
    act(() => root.render(<Rows keys={["a", "b", "c"]} />));
    expect(host.textContent).toBe("c");
    act(() => vi.advanceTimersByTime(ENTER_MS + 50));
    expect(host.textContent).toBe("");
  });

  it("names none with reduced motion", () => {
    (globalThis as { __reduce?: boolean }).__reduce = true;
    act(() => root.render(<Rows keys={["a"]} />));
    act(() => root.render(<Rows keys={["a", "b"]} />));
    expect(host.textContent).toBe("");
  });
});

describe("useReorderGlide (the sidebar's held Persona chats, 2026-12-11)", () => {
  // jsdom lays nothing out: each row's top is its index in the list, 30 px apart, and the list sits 100 px down
  function Rows({ keys, held }: { keys: string[]; held: boolean }) {
    const ref = useRef<HTMLDivElement>(null);
    useReorderGlide(ref, held);
    return createElement("div", { ref, "data-list": "" }, keys.map((k) => createElement("div", { key: k, "data-row-key": k }, k)));
  }
  const draw = (keys: string[], held: boolean) => {
    act(() => root.render(createElement(Rows, { keys, held })));
  };
  let animated: { key: string; frames: Keyframe[]; options: KeyframeAnimationOptions }[];
  beforeEach(() => {
    animated = [];
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const list = this.closest("[data-list]");
      const top = this.hasAttribute("data-list") ? 100 : 100 + 30 * [...(list?.children ?? [])].indexOf(this);
      return { top, bottom: top + 30, left: 0, right: 200, width: 200, height: 30, x: 0, y: top, toJSON() {} } as DOMRect;
    });
    HTMLElement.prototype.animate = function (this: HTMLElement, frames: Keyframe[], options: KeyframeAnimationOptions) {
      animated.push({ key: this.dataset.rowKey ?? "", frames, options });
      return {} as Animation;
    } as HTMLElement["animate"];
  });
  afterEach(() => {
    vi.restoreAllMocks();
    delete (HTMLElement.prototype as { animate?: unknown }).animate;
  });

  it("slides each moved row from where it was held to its new place once let go, and nothing else", () => {
    draw(["a", "b", "c"], false);
    draw(["a", "b", "c"], true);
    expect(animated).toEqual([]);
    draw(["c", "a", "b", "new"], false);
    expect(animated.map((a) => [a.key, a.frames[0].transform])).toEqual([
      ["c", "translateY(60px)"], ["a", "translateY(-30px)"], ["b", "translateY(-30px)"],
    ]);
    expect(animated[0].options.duration).toBe(MOVE_MS);
    // the next reorder while free is not a release: it does not glide
    animated = [];
    draw(["a", "b", "c", "new"], false);
    expect(animated).toEqual([]);
  });

  it("reads no layout in a render while held, and notes the places after the next paint instead (#36378)", () => {
    draw(["a", "b", "c"], true);
    const rect = vi.mocked(HTMLElement.prototype.getBoundingClientRect);
    const read = rect.mock.calls.length;
    draw(["a", "b", "c", "d"], true);
    draw(["a", "b", "c", "d"], true);
    expect(rect.mock.calls.length).toBe(read);
    tick(16);
    act(() => vi.runOnlyPendingTimers());
    expect(rect.mock.calls.length).toBe(read + 5);
    // the release glides "d" from where it was noted after the paint
    draw(["d", "a", "b", "c"], false);
    expect(animated.map((a) => [a.key, a.frames[0].transform])).toEqual([
      ["d", "translateY(90px)"], ["a", "translateY(-30px)"], ["b", "translateY(-30px)"], ["c", "translateY(-30px)"],
    ]);
  });

  it("glides nothing with reduced motion", () => {
    (globalThis as { __reduce?: boolean }).__reduce = true;
    draw(["a", "b"], true);
    draw(["b", "a"], false);
    expect(animated).toEqual([]);
  });
});
