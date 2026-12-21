// @vitest-environment jsdom
// A line chart's hover read-out (#27942): lines drawn as smooth curves, the card listing the series from the highest
// value at the hovered label down with each swatch in its legend color, and the card, crosshair and dots gliding to the
// next label (one element moved, not drawn again), at once with reduced motion.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
const motion = vi.hoisted(() => {
  const state = { reduce: false };
  window.matchMedia = ((query: string) => ({ matches: query.includes("reduce") && state.reduce, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as unknown as typeof window.matchMedia;
  return state;
});
import type { UIItem } from "../../lib/extension-ui";
import { labelWidth } from "../../lib/extension-ui-presentation";
import { ExtensionChart } from "./ExtensionChart";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const WIDTH = 320;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal(
    "ResizeObserver",
    class {
      constructor(private cb: ResizeObserverCallback) {}
      observe() {
        this.cb([{ contentRect: { width: WIDTH } } as ResizeObserverEntry], this as unknown as ResizeObserver);
      }
      unobserve() {}
      disconnect() {}
    },
  );
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, right: WIDTH, bottom: 166, width: WIDTH, height: 166, x: 0, y: 0, toJSON() {} } as DOMRect);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  motion.reduce = false;
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const labels = ["00:00", "06:00", "12:00", "18:00"];
const series = [
  { name: "alpha", color: "blue" as const, values: [2, 3, 2, 4] },
  { name: "bravo", color: "orange" as const, values: [80, 93, 60, 70] },
  { name: "charlie", color: "teal" as const, values: [10, 47, 20, 30] },
];
const cpu: UIItem = {
  type: "chart",
  kind: "line",
  unit: "%",
  title: "CPU",
  series: series.map((s) => ({ name: s.name, color: s.color, points: s.values.map((value, i) => ({ label: labels[i], value })) })),
};

const svg = () => host.querySelector<SVGSVGElement>("svg[role='img']")!;
const hit = () => [...svg().querySelectorAll("rect")].at(-1)!;
const tip = () => host.querySelector<HTMLElement>("[role='status']");
const hoverAt = (x: number) => act(() => hit().dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: x })));
// the plot's points: inset 6px at the ends, the right 28px is the axis
const xAt = (i: number) => 6 + (i * (WIDTH - 28 - 12)) / (labels.length - 1);

describe("a line chart's hover read-out", () => {
  it("draws each line as a smooth curve", () => {
    act(() => root.render(<ExtensionChart item={cpu} />));
    const lines = [...svg().querySelectorAll("path[fill='none']")];
    expect(lines).toHaveLength(3);
    for (const l of lines) expect(l.getAttribute("d")).toMatch(/^M[\d.]+,[\d.]+C/);
    expect(svg().querySelector("polyline")).toBeNull();
  });

  it("lists the series from the highest value down, each swatch in its legend color", () => {
    act(() => root.render(<ExtensionChart item={cpu} />));
    hoverAt(xAt(1));
    const rows = [...tip()!.children].slice(1);
    expect(tip()!.firstElementChild!.textContent).toBe("06:00");
    expect(rows.map((r) => r.textContent)).toEqual(["bravo93 %", "charlie47 %", "alpha3 %"]);
    const legend = (name: string) => [...host.querySelectorAll("h4 ~ span span")].find((s) => s.textContent === name)!.querySelector<HTMLElement>("[aria-hidden]")!.style.background;
    for (const r of rows) {
      const name = r.children[1]!.textContent!;
      expect(legend(name)).toMatch(/\S/);
      expect((r.firstElementChild as HTMLElement).style.background).toBe(legend(name));
    }
    hoverAt(xAt(3));
    expect([...tip()!.children].slice(1).map((r) => r.children[1]!.textContent)).toEqual(["bravo", "charlie", "alpha"]);
  });

  it("glides the card, the crosshair and the dots to the next label", () => {
    act(() => root.render(<ExtensionChart item={cpu} />));
    hoverAt(xAt(0));
    const card = tip()!;
    const cross = svg().querySelector<SVGLineElement>("g[pointer-events='none'] line")!;
    const before = cross.style.transform;
    expect(card.style.transition).toContain("90ms");
    expect(cross.style.transition).toContain("90ms");
    hoverAt(xAt(2));
    // the same elements, moved: a transition can run between the two places
    expect(tip()).toBe(card);
    expect(svg().querySelector("g[pointer-events='none'] line")).toBe(cross);
    expect(cross.style.transform).not.toBe(before);
    for (const dot of svg().querySelectorAll<SVGCircleElement>("g[pointer-events='none'] circle")) expect(dot.style.transition).toContain("90ms");
  });

  it("moves at once with reduced motion", () => {
    motion.reduce = true;
    act(() => root.render(<ExtensionChart item={cpu} />));
    hoverAt(xAt(1));
    expect(tip()!.style.transition).toBe("");
    expect(svg().querySelector<SVGLineElement>("g[pointer-events='none'] line")!.style.transition).toBe("");
  });

  it("flips the card left before it reaches the axis numbers", () => {
    // eight labels 40px apart; at the fifth (x 166) the ~122px card fits right of the crosshair in the whole box (320)
    // but not in the plot (292, the axis numbers right of it), so it goes left
    const eight = Array.from({ length: 8 }, (_, i) => `${String(i * 3).padStart(2, "0")}:00`);
    const item: UIItem = { ...cpu, series: series.map((s) => ({ name: s.name, color: s.color, points: eight.map((label, i) => ({ label, value: s.values[i % 4] })) })) };
    act(() => root.render(<ExtensionChart item={item} />));
    act(() => hit().dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 166 })));
    expect(tip()!.firstElementChild!.textContent).toBe("12:00");
    expect(tip()!.getAttribute("style")).toContain("calc(156px - 100%)");
    act(() => hit().dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 86 })));
    expect(tip()!.getAttribute("style")).toContain("translate3d(96px");
  });

  it("keeps a stacked chart's rows in drawing order", () => {
    act(() => root.render(<ExtensionChart item={{ ...cpu, kind: "area", stacked: true }} />));
    hoverAt(xAt(1));
    expect([...tip()!.children].slice(1).map((r) => r.children[1]!.textContent)).toEqual(["alpha", "bravo", "charlie"]);
  });

  it("ellipsizes an x label wider than the plot instead of clipping its start", () => {
    const long = "一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十一二三四五六七八九十";
    const item: UIItem = { type: "chart", kind: "line", series: [{ name: "s", points: [{ label: "B", value: 3 }, { label: long, value: 4 }] }] };
    act(() => root.render(<ExtensionChart item={item} />));
    const shown = [...svg().querySelectorAll("text")].map((n) => n.textContent ?? "").find((t) => t.includes("…"));
    expect(shown).toBeTruthy();
    expect(labelWidth(shown!, 10.5)).toBeLessThanOrEqual(Number(hit().getAttribute("width")) - 12);
  });
});
