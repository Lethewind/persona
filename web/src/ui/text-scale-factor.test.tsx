// @vitest-environment jsdom
// The factor text is measured at (#51472 follow-up): the page's text size, or a subtree's own where it sets
// --text-scale itself (a shared picture's staging and export trees, ExportImage.tsx), so what script measures is
// what the subtree draws.
import { readFileSync } from "node:fs";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { readView, type UIItem } from "../lib/extension-ui";
import { loadPages } from "../lib/lazy-page";
import { ExtensionChart } from "../views/extensions/ExtensionChart";
import { forgetGraphStores, GraphCanvas } from "../views/extensions/ViewBody10";
import { setTextSize, type TextSize } from "./look";
import { FixedTextScale, TEXT_SCALES, useTextScale } from "./text-scale-factor";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia ??= () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
});
const WIDTH = 326;
let host: HTMLDivElement;
let root: Root;

beforeAll(() => loadPages());
beforeEach(() => {
  localStorage.clear();
  forgetGraphStores();
  vi.stubGlobal("ResizeObserver", class {
    constructor(private cb: ResizeObserverCallback) {}
    observe() { this.cb([{ contentRect: { width: WIDTH } } as ResizeObserverEntry], this as unknown as ResizeObserver); }
    unobserve() {}
    disconnect() {}
  });
  vi.spyOn(Element.prototype, "getBoundingClientRect").mockReturnValue({ left: 0, top: 0, right: WIDTH, bottom: 166, width: WIDTH, height: 166, x: 0, y: 0, toJSON() {} } as DOMRect);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  act(() => setTextSize("standard"));
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const SIZES: TextSize[] = ["small", "standard", "large"];

describe("useTextScale", () => {
  function Probe() {
    return <output>{useTextScale()}</output>;
  }
  const read = () => Number(host.querySelector("output")!.textContent);

  it.each(SIZES)("gives the page's factor at %s, and 1 inside a fixed subtree", (size) => {
    act(() => setTextSize(size));
    act(() => root.render(<Probe />));
    expect(read()).toBe(TEXT_SCALES[size]);
    act(() => root.render(<FixedTextScale><Probe /></FixedTextScale>));
    expect(read()).toBe(1);
  });

  it("follows a text size change outside a fixed subtree, and stays put inside it", () => {
    act(() => root.render(<><Probe /><FixedTextScale><Probe /></FixedTextScale></>));
    const both = () => [...host.querySelectorAll("output")].map((o) => Number(o.textContent));
    expect(both()).toEqual([1, 1]);
    act(() => setTextSize("large"));
    expect(both()).toEqual([TEXT_SCALES.large, 1]);
    act(() => setTextSize("small"));
    expect(both()).toEqual([TEXT_SCALES.small, 1]);
  });
});

describe("a shared picture's subtree measures at Standard whatever the page's text size", () => {
  const labels = ["D1", "D2", "D3", "D4", "D5", "D6", "D7"];
  const chart: UIItem = {
    type: "chart", kind: "line", title: "Steps",
    series: [{ name: "Steps", points: [1250000, 980000, 1520000, 1130000, 1360000, 1040000, 1470000].map((value, i) => ({ label: labels[i], value })) }],
  };
  const room = () => WIDTH - Number(host.querySelector("rect[data-chart-hit]")!.getAttribute("width"));

  it.each(["small", "large"] as const)("draws a chart's axes at Standard inside FixedTextScale at %s", (size) => {
    act(() => root.render(<ExtensionChart item={chart} />));
    const standard = room();
    act(() => setTextSize(size));
    expect(room()).not.toBe(standard);
    act(() => root.render(<FixedTextScale><ExtensionChart item={chart} /></FixedTextScale>));
    expect(room()).toBe(standard);
  });

  it("keeps every element that sets --text-scale in ExportImage.tsx wrapped in FixedTextScale", () => {
    const source = readFileSync("src/views/shell/chat/ExportImage.tsx", "utf8");
    const sets = source.match(/"--text-scale": 1\b/g) ?? [];
    expect(sets.length).toBeGreaterThan(0);
    // one FixedTextScale (scale 1, its default) per element that pins --text-scale to 1
    expect(source.match(/<FixedTextScale>/g)?.length).toBe(sets.length);
    expect(source.match(/<\/FixedTextScale>/g)?.length).toBe(sets.length);
  });
});

describe("the graph canvas (ViewBody10) at each text size", () => {
  const graph = readView({
    sections: [{ items: [{ type: "graph", key: "scale", layout: "layered", nodes: [{ id: "a", title: "Start" }, { id: "b", title: "Finish" }], edges: [{ from: "a", to: "b" }] }] }],
  } as object).sections[0].items[0];
  const nodeWidth = () => Number.parseFloat((host.querySelector('[data-graph-at="a"]') as HTMLElement).style.width);
  const mount = (tree: React.ReactNode) => act(() => root.render(tree));

  it("sizes its nodes in the page's text size, and lays out again when it changes", () => {
    mount(<GraphCanvas key="g" item={graph} busy="" onPress={() => {}} />);
    const standard = nodeWidth();
    expect(standard).toBe(224);
    for (const size of SIZES) {
      act(() => setTextSize(size));
      expect(nodeWidth()).toBeCloseTo(224 * TEXT_SCALES[size], 6);
    }
  });

  it("sizes its nodes at Standard inside a shared picture's subtree", () => {
    act(() => setTextSize("large"));
    mount(<FixedTextScale><GraphCanvas key="g" item={graph} busy="" onPress={() => {}} /></FixedTextScale>);
    expect(nodeWidth()).toBe(224);
  });
});
