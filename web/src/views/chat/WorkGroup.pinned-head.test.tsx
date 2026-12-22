// @vitest-environment jsdom
// #32808: an opened outermost summary's header stays at the top of the chat while its steps scroll, with Collapse.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { ToolStep, WorkGroupNode } from "../../lib/work-groups";
import { forgetExpanded } from "./expanded";
import { turnCapsule } from "./TurnStatusCapsule";
import { WorkGroup, type WorkProps } from "./WorkGroup";
import { workHeadCover } from "./work-head";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const tool = (id: string): ToolStep => ({ kind: "tool", id, use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: id, tool_input: { command: `echo ${id}` } }, result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", tool_use_id: id, text: "ok" }, images: [] });
const inner: WorkGroupNode = { kind: "group", id: "inner", live: false, clock: "run", children: [{ kind: "step", step: tool("a") }, { kind: "step", step: tool("b") }] };
const outer = (live = false): WorkGroupNode => ({ kind: "group", id: "outer", live, clock: "exchange", durationMs: 140_000, children: [inner] });
const props: WorkProps = { mid: "m", sid: "s", scope: "pin:", expandFold: async () => {}, agentStatus: () => "completed" };

// one observer per chat scroller: the test reports the mark's place as the browser would
let observers: { cb: IntersectionObserverCallback; targets: Element[] }[] = [];
class FakeObserver {
  targets: Element[] = [];
  constructor(cb: IntersectionObserverCallback) { observers.push({ cb, targets: this.targets }); }
  observe(el: Element) { this.targets.push(el); }
  unobserve(el: Element) { this.targets.splice(this.targets.indexOf(el), 1); }
  disconnect() { this.targets.length = 0; }
}
const report = (above: boolean) => act(() => {
  for (const o of observers) for (const target of o.targets) {
    o.cb([{ target, isIntersecting: !above, rootBounds: { top: 100 } as DOMRectReadOnly, boundingClientRect: { top: above ? 40 : 140 } as DOMRectReadOnly } as IntersectionObserverEntry], {} as IntersectionObserver);
  }
});

let scroller: HTMLDivElement;
let root: Root;
beforeAll(async () => { await turnCapsule.load(); await import("./work-head-watch"); });
beforeEach(() => {
  forgetExpanded();
  observers = [];
  vi.stubGlobal("IntersectionObserver", FakeObserver);
  scroller = document.createElement("div");
  scroller.setAttribute("data-chat-scroll", "");
  document.body.append(scroller);
  root = createRoot(scroller);
});
afterEach(() => { act(() => root.unmount()); scroller.remove(); vi.unstubAllGlobals(); vi.useRealTimers(); forgetExpanded(); });

const draw = (g: WorkGroupNode) => act(() => root.render(<WorkGroup g={g} p={props} />));
const group = () => scroller.querySelector<HTMLElement>('[data-group-id="outer"]')!;
const head = () => group().querySelector<HTMLButtonElement>(":scope > button")!;
// what makes it stick loads with the first summary opened
const open = async () => { act(() => head().click()); await act(async () => { await new Promise((r) => setTimeout(r, 0)); }); };

it("pins an opened outermost header only, and keeps it pinned while its fold runs", () => {
  vi.useFakeTimers();
  draw(outer());
  expect(group().hasAttribute("data-pin")).toBe(false);
  expect(head().querySelector("[data-work-collapse]")).toBeNull();
  act(() => head().click());
  expect(group().hasAttribute("data-pin")).toBe(true);
  // the header is still its group's direct button, so every lookup of a summary's header finds it as before
  expect(head().getAttribute("aria-expanded")).toBe("true");
  expect(head().querySelector("[data-work-collapse]")!.textContent).toBe(t("ui-disclosure.collapse"));
  const nested = scroller.querySelector<HTMLElement>('[data-group-id="inner"]')!;
  expect(nested.hasAttribute("data-pin")).toBe(false);
  expect(nested.querySelector(":scope > button [data-work-collapse]")).toBeNull();
  act(() => head().click());
  expect(head().getAttribute("aria-expanded")).toBe("false");
  expect(head().querySelector("[data-work-collapse]")).toBeNull();
  expect(group().hasAttribute("data-pin")).toBe(true);
  act(() => { vi.advanceTimersByTime(450); });
  expect(group().hasAttribute("data-pin")).toBe(false);
});

it("is stuck while the mark at its top is above the chat's view, and lets code heads inside stop under it", async () => {
  draw(outer());
  await open();
  Object.defineProperty(head(), "offsetHeight", { configurable: true, value: 24 });
  report(true);
  expect(group().hasAttribute("data-stuck")).toBe(true);
  expect(group().style.getPropertyValue("--sticky-top")).toBe("31px");
  report(false);
  expect(group().hasAttribute("data-stuck")).toBe(false);
});

it("keeps a folded stuck header pinned and stuck until its fold run ends", async () => {
  draw(outer());
  await open();
  Object.defineProperty(head(), "offsetHeight", { configurable: true, value: 24 });
  report(true);
  vi.useFakeTimers();
  act(() => head().click());
  expect(group().hasAttribute("data-pin")).toBe(true);
  expect(group().hasAttribute("data-stuck")).toBe(true);
  expect(group().style.getPropertyValue("--sticky-top")).toBe("31px");
  expect(observers.some((o) => o.targets.length > 0)).toBe(true);
  act(() => { vi.advanceTimersByTime(450); });
  expect(group().hasAttribute("data-pin")).toBe(false);
  expect(group().hasAttribute("data-stuck")).toBe(false);
  expect(group().style.getPropertyValue("--sticky-top")).toBe("");
  expect(observers.every((o) => o.targets.length === 0)).toBe(true);
});

it("a naturally placed folded header is never marked stuck", async () => {
  draw(outer());
  await open();
  report(false);
  vi.useFakeTimers();
  act(() => head().click());
  expect(group().hasAttribute("data-pin")).toBe(true);
  expect(group().hasAttribute("data-stuck")).toBe(false);
  act(() => { vi.advanceTimersByTime(450); });
  expect(group().hasAttribute("data-pin")).toBe(false);
  expect(group().hasAttribute("data-stuck")).toBe(false);
});

it("a click on Collapse at the end of the stuck header folds the summary", async () => {
  draw(outer());
  await open();
  report(true);
  act(() => head().querySelector<HTMLElement>("[data-work-collapse]")!.click());
  expect(head().getAttribute("aria-expanded")).toBe("false");
});

it("a running summary's capsule carries Collapse at its end when opened", () => {
  draw(outer(true));
  expect(head().classList.contains("turn-capsule")).toBe(true);
  expect(head().querySelector("[data-work-collapse]")).toBeNull();
  act(() => head().click());
  expect(group().hasAttribute("data-pin")).toBe(true);
  expect(head().lastElementChild!.matches("[data-work-collapse]")).toBe(true);
});

it("a jump to a row inside an opened summary lands below its header; anywhere else it lands as before", () => {
  draw(outer());
  act(() => head().click());
  Object.defineProperty(head(), "offsetHeight", { configurable: true, value: 24 });
  const row = scroller.querySelector('[data-tool-use="a"]') ?? scroller.querySelector('[data-group-id="inner"]')!;
  expect(workHeadCover(row)).toBe(31);
  expect(workHeadCover(head())).toBe(0);
  const outside = document.createElement("div");
  scroller.append(outside);
  expect(workHeadCover(outside)).toBe(0);
});
