// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Segmented } from "../views/assistant/parts";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { onSegmentKey, SEGMENT, SEGMENT_THUMB, SEGMENT_TRACK, SegmentedTrack, selectedBox } from "./Segmented";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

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

function Demo({ disabled = false }: { disabled?: boolean }) {
  const [v, setV] = useState("a");
  return <Segmented label="pick" value={v} onChange={setV} disabled={disabled} options={[{ v: "a", label: "A" }, { v: "b", label: "B" }]} />;
}
const radio = (name: string) => Array.from(host.querySelectorAll<HTMLElement>('[role="radio"]')).find((e) => e.textContent === name)!;

describe("segmented control", () => {
  it("keeps its radio group, checked state and clicks", () => {
    act(() => root.render(<Demo />));
    expect(host.querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe("pick");
    expect(radio("A").getAttribute("aria-checked")).toBe("true");
    act(() => radio("B").click());
    expect(radio("B").getAttribute("aria-checked")).toBe("true");
    expect(radio("A").getAttribute("aria-checked")).toBe("false");
  });

  it("uses the shared arrow navigation and ignores keys while the whole group is disabled", () => {
    act(() => root.render(<Demo />));
    radio("A").focus();
    act(() => radio("A").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true })));
    expect(radio("B").getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(radio("B"));
    act(() => root.render(<Demo disabled />));
    act(() => radio("B").dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true, cancelable: true })));
    expect(radio("B").getAttribute("aria-checked")).toBe("true");
    expect(radio("A").getAttribute("aria-checked")).toBe("false");
  });

  it("measures the chosen segment as the thumb's box", () => {
    const track = document.createElement("div");
    track.innerHTML = '<button data-selected="false"></button><button data-selected="true"></button>';
    const [a, b] = Array.from(track.children) as HTMLElement[];
    for (const [el, x, w] of [[a, 2, 40], [b, 44, 52]] as const) {
      Object.defineProperty(el, "offsetLeft", { value: x });
      Object.defineProperty(el, "offsetTop", { value: 2 });
      Object.defineProperty(el, "offsetWidth", { value: w });
      Object.defineProperty(el, "offsetHeight", { value: 28 });
    }
    expect(selectedBox(track)).toEqual({ x: 44, y: 2, w: 52, h: 28 });
  });

  it("draws no thumb while nothing is laid out (jsdom has no layout)", () => {
    act(() => root.render(<SegmentedTrack role="tablist" label="t" thumbClassName=""><button data-selected="true" /></SegmentedTrack>));
    expect(host.querySelector('[data-testid="seg-thumb"]')).toBeNull();
  });
});

/** A ResizeObserver stand-in that records what it watches and lets a test deliver a resize callback. */
class FakeResizeObserver {
  static all: FakeResizeObserver[] = [];
  watched = new Set<Element>();
  observe = vi.fn((el: Element) => void this.watched.add(el));
  unobserve = vi.fn((el: Element) => void this.watched.delete(el));
  disconnect = vi.fn(() => this.watched.clear());
  constructor(private readonly cb: ResizeObserverCallback) {
    FakeResizeObserver.all.push(this);
  }
  fire() {
    this.cb([], this as unknown as ResizeObserver);
  }
}

function lay(el: HTMLElement, box: { x: number; w: number }) {
  Object.defineProperty(el, "offsetLeft", { configurable: true, get: () => box.x });
  Object.defineProperty(el, "offsetTop", { configurable: true, value: 2 });
  Object.defineProperty(el, "offsetWidth", { configurable: true, get: () => box.w });
  Object.defineProperty(el, "offsetHeight", { configurable: true, value: 28 });
}

describe("segmented track resize observer", () => {
  beforeEach(() => {
    FakeResizeObserver.all = [];
    vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  });
  afterEach(() => vi.unstubAllGlobals());

  const Track = ({ segs, sel, tick }: { segs: string[]; sel: string; tick?: number }) => (
    <SegmentedTrack role="tablist" label="t" thumbClassName="" data-tick={tick}>
      {segs.map((s) => <button key={s} data-selected={s === sel} data-seg={s}>{s}</button>)}
    </SegmentedTrack>
  );
  const seg = (name: string) => host.querySelector<HTMLElement>(`[data-seg="${name}"]`)!;

  it("keeps one observer across re-renders with the same segments", async () => {
    await act(async () => root.render(<Track segs={["a", "b"]} sel="a" tick={0} />));
    expect(FakeResizeObserver.all).toHaveLength(1);
    const ro = FakeResizeObserver.all[0];
    const observes = ro.observe.mock.calls.length;
    expect(observes).toBe(3); // the track and both segments
    for (let i = 1; i <= 5; i++) await act(async () => root.render(<Track segs={["a", "b"]} sel={i % 2 ? "b" : "a"} tick={i} />));
    expect(FakeResizeObserver.all).toHaveLength(1);
    expect(ro.disconnect).not.toHaveBeenCalled();
    expect(ro.observe).toHaveBeenCalledTimes(observes);
    act(() => root.unmount());
    expect(ro.disconnect).toHaveBeenCalledTimes(1);
    root = createRoot(host);
  });

  it("observes an added segment and drops a removed one", async () => {
    await act(async () => root.render(<Track segs={["a", "b"]} sel="a" />));
    const ro = FakeResizeObserver.all[0];
    await act(async () => root.render(<Track segs={["a", "b", "c"]} sel="a" />));
    const c = seg("c");
    expect(ro.observe).toHaveBeenCalledWith(c);
    expect(ro.watched.has(c)).toBe(true);
    await act(async () => root.render(<Track segs={["a", "c"]} sel="a" />));
    expect(ro.unobserve).toHaveBeenCalledTimes(1);
    expect([...ro.watched].some((el) => (el as HTMLElement).dataset.seg === "b")).toBe(false);
    expect(ro.watched.has(seg("a")) && ro.watched.has(c)).toBe(true);
  });

  it("reads no layout when it re-renders with the same segment chosen, and measures once another one is chosen (#36378)", async () => {
    await act(async () => root.render(<Track segs={["a", "b"]} sel="a" tick={0} />));
    let reads = 0;
    for (const [name, box] of [["a", { x: 2, w: 40 }], ["b", { x: 44, w: 52 }]] as const) {
      Object.defineProperty(seg(name), "offsetWidth", { configurable: true, get: () => (reads++, box.w) });
      Object.defineProperty(seg(name), "offsetLeft", { configurable: true, value: box.x });
    }
    for (let i = 1; i <= 3; i++) await act(async () => root.render(<Track segs={["a", "b"]} sel="a" tick={i} />));
    expect(reads).toBe(0);
    await act(async () => root.render(<Track segs={["a", "b"]} sel="b" tick={4} />));
    expect(reads).toBeGreaterThan(0);
    expect(host.querySelector<HTMLElement>('[data-testid="seg-thumb"]')!.style.transform).toBe("translate(44px, 0px)");
  });

  it("measures again when a segment before the chosen one goes", async () => {
    await act(async () => root.render(<Track segs={["a", "b", "c"]} sel="c" />));
    lay(seg("a"), { x: 2, w: 40 });
    lay(seg("b"), { x: 44, w: 40 });
    const c = { x: 86, w: 40 };
    lay(seg("c"), c);
    await act(async () => FakeResizeObserver.all[0].fire());
    const thumb = () => host.querySelector<HTMLElement>('[data-testid="seg-thumb"]')!;
    expect(thumb().style.transform).toBe("translate(86px, 2px)");
    c.x = 44;
    await act(async () => root.render(<Track segs={["a", "c"]} sel="c" />));
    expect(thumb().style.transform).toBe("translate(44px, 2px)");
  });

  it("moves the thumb when a segment is resized", async () => {
    await act(async () => root.render(<Track segs={["a", "b"]} sel="b" />));
    const a = { x: 2, w: 40 };
    const b = { x: 44, w: 52 };
    lay(seg("a"), a);
    lay(seg("b"), b);
    const ro = FakeResizeObserver.all[0];
    await act(async () => ro.fire());
    const thumb = () => host.querySelector<HTMLElement>('[data-testid="seg-thumb"]')!;
    expect(thumb().style.width).toBe("52px");
    expect(thumb().style.transform).toBe("translate(44px, 2px)");
    a.w = 60;
    b.x = 64;
    b.w = 70;
    await act(async () => ro.fire());
    expect(thumb().style.width).toBe("70px");
    expect(thumb().style.transform).toBe("translate(64px, 2px)");
  });
});

// A value picked in a row that is not the shared Segmented (the sidebar's computers, a map's routes): the same keys
// through onSegmentKey (#24539).
function Picker({ onPick, disabled = [] }: { onPick: (v: string) => void; disabled?: string[] }) {
  const ids = ["all", "mac", "nas"];
  const [v, setV] = useState("all");
  const choose = (id: string) => { setV(id); onPick(id); };
  return (
    <SegmentedTrack role="radiogroup" label="computers" thumbClassName="">
      {ids.map((id, i) => (
        <button key={id} type="button" role="radio" aria-checked={v === id} tabIndex={v === id ? 0 : -1} data-selected={v === id}
          disabled={disabled.includes(id)} aria-disabled={disabled.includes(id) || undefined}
          onClick={() => choose(id)} onKeyDown={(e) => onSegmentKey(e, i, ids.length, (j) => choose(ids[j]!))}>{id}</button>
      ))}
    </SegmentedTrack>
  );
}

describe("onSegmentKey", () => {
  const press = (k: string) => act(() => {
    (document.activeElement as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }));
  });

  it("chooses with Arrow keys, Home and End, wrapping, and moves the focus with the choice", () => {
    const picked = vi.fn();
    act(() => root.render(<Picker onPick={picked} />));
    radio("all").focus();
    press("ArrowRight");
    expect(document.activeElement).toBe(radio("mac"));
    expect(radio("mac").getAttribute("aria-checked")).toBe("true");
    press("ArrowDown");
    press("ArrowRight");
    expect(document.activeElement).toBe(radio("all"));
    press("ArrowLeft");
    press("Home");
    press("End");
    press("Enter");
    expect(picked.mock.calls.map(([v]) => v)).toEqual(["mac", "nas", "all", "nas", "all", "nas"]);
    expect([...host.querySelectorAll<HTMLElement>('[role="radio"]')].map((r) => r.tabIndex)).toEqual([-1, -1, 0]);
  });

  it("skips native-disabled and aria-disabled segments in both directions and at both edges", () => {
    const picked = vi.fn();
    act(() => root.render(<Picker onPick={picked} disabled={["mac"]} />));
    radio("all").focus();
    press("ArrowRight");
    expect(document.activeElement).toBe(radio("nas"));
    expect(radio("nas").getAttribute("aria-checked")).toBe("true");
    press("ArrowRight");
    expect(document.activeElement).toBe(radio("all"));
    press("ArrowLeft");
    expect(document.activeElement).toBe(radio("nas"));
    press("Home");
    expect(document.activeElement).toBe(radio("all"));
    press("End");
    expect(document.activeElement).toBe(radio("nas"));
    act(() => root.render(<Picker onPick={picked} disabled={["all"]} />));
    radio("nas").focus();
    press("Home");
    expect(document.activeElement).toBe(radio("mac"));
    radio("all").focus();
    act(() => root.render(<Picker onPick={picked} disabled={["mac", "nas"]} />));
    press("End");
    expect(document.activeElement).toBe(radio("all"));
    expect(picked.mock.calls.map(([v]) => v)).toEqual(["nas", "all", "nas", "all", "nas", "mac", "all"]);
    expect(radio("mac").getAttribute("aria-checked")).toBe("false");
  });
});

// #51485: one concentric geometry for the segmented controls: an 8 px track, 2 px padding, a 6 px thumb and segments.
describe("segmented geometry", () => {
  const px = { "rounded-control": 8, "rounded-chip": 6, "p-0.5": 2 } as const;
  it("is concentric: the track's corner minus its padding is the thumb's corner", () => {
    const [trackRadius, padding] = SEGMENT_TRACK.split(" ") as [keyof typeof px, keyof typeof px];
    expect(px[trackRadius] - px[padding]).toBe(px[SEGMENT_THUMB as keyof typeof px]);
    expect(SEGMENT).toContain(SEGMENT_THUMB);
    expect(SEGMENT).toContain("text-label");
  });

  it("draws the shared radio group on that geometry, one keyboard stop, choosing with a click", () => {
    const picks: string[] = [];
    act(() => root.render(<Segmented label="Window" value="7" onChange={(v) => picks.push(v)} options={[{ v: "7", label: "7 days" }, { v: "30", label: "30 days" }]} />));
    const track = host.querySelector<HTMLElement>('[role="radiogroup"]')!;
    expect(track.getAttribute("aria-label")).toBe("Window");
    expect(track.className).toContain("rounded-control p-0.5");
    const radios = [...host.querySelectorAll<HTMLElement>('[role="radio"]')];
    expect(radios.map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false"]);
    expect(radios.map((r) => r.tabIndex)).toEqual([0, -1]);
    for (const r of radios) expect(r.className).toContain("rounded-chip text-label");
    act(() => radios[1]!.click());
    expect(picks).toEqual(["30"]);
  });

  it.each([
    "../views/assistant/parts.tsx",
    "../admin/parts.tsx",
    "../views/session/files/parts.tsx",
    "../views/overview/attention/AttentionCard.tsx",
  ])("%s builds on the shared geometry, with no same-radius thumb", (rel) => {
    const src = readFileSync(fileURLToPath(new URL(rel, import.meta.url)), "utf8");
    expect(src).toMatch(/SEGMENT_TRACK|<Segmented\b[\s\S]*from "\.\.\/\.\.\/assistant\/parts"|from "\.\.\/\.\.\/assistant\/parts"/);
    expect(src).not.toMatch(/thumbClassName="rounded-\[6px\]"|rounded-\[8px\] p-0\.5|rounded-control bg-field p-0\.5/);
  });
});
