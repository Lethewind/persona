// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useSidebarGlide } from "./SidebarParts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;

let host: HTMLDivElement;
let root: Root;
let frames: FrameRequestCallback[];
const offsetHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight")!;
const reads = vi.fn();
beforeEach(() => {
  frames = [];
  vi.stubGlobal("requestAnimationFrame", (f: FrameRequestCallback) => frames.push(f));
  vi.stubGlobal("cancelAnimationFrame", () => {});
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
  reads.mockClear();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", { configurable: true, get: () => (reads(), 32) });
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => {
    reads();
    return { top: 0, bottom: 32, height: 32, left: 0, right: 200, width: 200, x: 0, y: 0, toJSON() {} } as DOMRect;
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", offsetHeight);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function Glide({ active, tick = 0 }: { active: string; tick?: number }) {
  const { nav, reg, highlight } = useSidebarGlide(active);
  return (
    <div ref={nav} data-tick={tick}>
      {highlight}
      {["a", "b", "c"].map((k) => <a key={k} ref={reg(`s:${k}`)} href={`#${k}`}>{k}</a>)}
    </div>
  );
}
const paint = () => act(() => {
  frames.splice(0).forEach((f) => f(0));
  vi.runOnlyPendingTimers();
});

describe("useSidebarGlide (#36378)", () => {
  it("checks the open row after the next paint, not in the renders that opened it", () => {
    act(() => root.render(<Glide active="s:a" />));
    paint();
    reads.mockClear();
    act(() => root.render(<Glide active="s:b" />));
    act(() => root.render(<Glide active="s:b" tick={1} />));
    act(() => root.render(<Glide active="s:b" tick={2} />));
    expect(reads).not.toHaveBeenCalled();
    paint();
    // the open row's height, then where it sits against the list
    expect(reads).toHaveBeenCalled();
  });
});
