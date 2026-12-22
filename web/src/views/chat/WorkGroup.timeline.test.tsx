// @vitest-environment jsdom
// #5155: an opened summary is cindy's timeline: the narration in order and an inner summary for each run of work
// between, opening with it (super rule 2: opening the summary shows every tool call); thoughts with words are rows.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const live = vi.hoisted(() => ({ thinking: false }));
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
});
vi.mock("../../lib/live", async (load) => ({ ...(await load<typeof import("../../lib/live")>()), useSessionLive: () => (live.thinking ? { thinking: true } : null) }));

import { emptyTaskIndex } from "../../lib/tasks";
import { loadPages } from "../../lib/lazy-page";
import type { Item } from "../../lib/types";
import { segmentIdentity, type Segment, type Step } from "../../lib/turns";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { forgetExpanded } from "./expanded";
import { revealItem, undoReveals } from "./search-reveal";
import { SegmentView } from "./SegmentView";
import { turnCapsule } from "./TurnStatusCapsule";

beforeAll(async () => {
  await turnCapsule.load();
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const T0 = Date.parse("2026-11-04T10:00:00Z");
const at = (s: number) => new Date(T0 + s * 1000).toISOString();
const tool = (n: number, done = true): Step => ({
  kind: "tool", id: `t${n}#0`,
  use: { id: `t${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: `c-${n}`, tool_input: { command: `echo ${n}` }, ts: at(n) },
  result: done ? { id: `t${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `c-${n}`, text: "ok", ts: at(n + 1) } : undefined,
  images: [],
});
const words = (n: number, text: string): Step => {
  const item: Item = { id: `a${n}#0`, seq: n, role: "assistant", kind: "text", text, ts: at(n) };
  return { kind: "text", id: item.id, item };
};
const thought = (n: number, text: string): Step => {
  const item: Item = { id: `th${n}#0`, seq: n, role: "assistant", kind: "thinking", text, ts: at(n) };
  return { kind: "thinking", id: item.id, item };
};
const seg = (steps: Step[]): Segment => ({ id: "seg", steps, tools: steps.length, thoughts: 0, replies: 0, folds: [], start: at(0) });
// a thought without words, one with, a run, the narration, a second run with a long thought, the answer
const finished = [thought(1, ""), thought(2, "Read the config first."), tool(3), words(5, "Found the setting."), tool(6), thought(8, "Line one\nline `two`"), tool(9), words(12, "Final result.")];
const running = [...finished.slice(0, -1), words(12, "Checking once more."), tool(13, false)];

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  forgetExpanded();
  live.thinking = false;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); });
function draw(s: Segment, isLive: boolean, style: "agents" | "assistant" = "agents", streaming?: string) {
  const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "x:", lineStyle: style };
  return act(() => root.render(<ChatContext.Provider value={ctx}><SegmentView key={segmentIdentity(s)} seg={s} live={isLive} mid="m" sid="s" streaming={streaming} expandFold={async () => {}} /></ChatContext.Provider>));
}
const groupsShown = () => [...host.querySelectorAll<HTMLElement>("[data-work-group]")];
const head = (g: HTMLElement) => g.querySelector<HTMLButtonElement>(":scope > button")!;
const title = (g: HTMLElement) => head(g).textContent ?? "";
const outer = () => groupsShown()[0];
const inner = () => groupsShown().slice(1);
const tap = (b: HTMLElement) => act(() => b.click());
// thought rows come in their own chunk (WorkGroup.tsx lazy): wait for it once something opened
const loaded = () => act(async () => { await vi.dynamicImportSettled(); });
const rows = () => [...host.querySelectorAll("[data-action-row]")].map((r) => r.textContent ?? "");
const thoughtRows = () => [...host.querySelectorAll<HTMLElement>('[data-thinking="words"] > div')];
const slot = () => host.querySelector("[data-latest-text]");
const detail = () => outer().querySelector("[data-work-detail]");
const occurrences = (text: string) => (host.textContent ?? "").split(text).length - 1;

describe.each(["agents", "assistant"] as const)("%s: the timeline", (style) => {
  it("a finished turn is one folded line; opened, its narration and inner summaries, each open with every row", async () => {
    draw(seg(finished), false, style);
    expect(groupsShown()).toHaveLength(1);
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-latest-text]")?.textContent).toContain("Final result.");
    expect(host.textContent).not.toContain("Found the setting.");
    tap(head(outer()));
    await loaded();
    expect(inner()).toHaveLength(2);
    expect(inner().map(title)).toEqual(["运行 1 条命令", "运行 2 条命令"]);
    expect(inner().map((g) => head(g).getAttribute("aria-expanded"))).toEqual(["true", "true"]);
    expect(rows().join(" ")).toContain("echo 3");
    expect(rows().join(" ")).toContain("echo 9");
    // in order: the first run, the narration, the second run
    const detail = outer().querySelector("[data-work-detail]")!.textContent!;
    expect(detail.indexOf("echo 3")).toBeLessThan(detail.indexOf("Found the setting."));
    expect(detail.indexOf("Found the setting.")).toBeLessThan(detail.indexOf("echo 6"));
    // a thought without words is no row; one with words is
    expect(thoughtRows().map((r) => r.textContent)).toEqual(["Read the config first.", "Line one line two"]);
    // backtick code reads as code on the row too, without its backticks
    expect(thoughtRows()[1].querySelector('[data-thinking-markup="code"]')?.textContent).toBe("two");
    expect(host.textContent).not.toContain("思考");
  });

  it("each inner summary keeps its own open / closed choice, also when the outer one opens again and after a remount", () => {
    draw(seg(finished), false, style);
    tap(head(outer()));
    tap(head(inner()[0]));
    expect(head(inner()[0]).getAttribute("aria-expanded")).toBe("false");
    tap(head(outer()));
    tap(head(outer()));
    expect(inner().map((g) => head(g).getAttribute("aria-expanded"))).toEqual(["false", "true"]);
    act(() => root.unmount());
    root = createRoot(host);
    draw(seg(finished), false, style);
    expect(head(outer()).getAttribute("aria-expanded")).toBe("true");
    expect(inner().map((g) => head(g).getAttribute("aria-expanded"))).toEqual(["false", "true"]);
  });

  it("a thought with a line break opens in place to its whole text and stays open after a remount", async () => {
    draw(seg(finished), false, style);
    tap(head(outer()));
    await loaded();
    const long = thoughtRows()[1];
    expect(long.getAttribute("aria-expanded")).toBe("false");
    tap(long);
    expect(thoughtRows()[1].getAttribute("aria-expanded")).toBe("true");
    expect(thoughtRows()[1].textContent).toBe("Line one\nline two");
    expect(thoughtRows()[1].querySelector('[data-thinking-markup="code"]')?.textContent).toBe("two");
    expect(thoughtRows()[1].className).toContain("items-start");
    act(() => root.unmount());
    root = createRoot(host);
    draw(seg(finished), false, style);
    await loaded();
    expect(thoughtRows()[1].getAttribute("aria-expanded")).toBe("true");
  });

  it("live: the last run is Working… with its own clock, earlier runs are done; nothing opens by itself", async () => {
    draw(seg(running), true, style);
    expect(groupsShown()).toHaveLength(1);
    expect(title(outer())).toContain("正在运行命令");
    expect(head(outer()).querySelector("[data-work-elapsed]")).not.toBeNull();
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-latest-text]")?.textContent).toContain("Checking once more.");
    tap(head(outer()));
    await loaded();
    const [first, second, going] = inner();
    expect([title(first), title(second)]).toEqual(["运行 1 条命令", "运行 2 条命令"]);
    expect(going.dataset.workGroup).toBe("live");
    expect(title(going)).toBe("运行 1 条命令");
    expect([first, second, going].map(g => head(g).getAttribute("aria-expanded"))).toEqual(["false", "false", "true"]);
    expect(rows().join(" ")).toContain("echo 13");
  });

  it("moves the collapsed preview into the open timeline and keeps it there as newer words arrive", async () => {
    const prefix = [tool(1), words(3, "Current narration B."), tool(4)];
    draw(seg(prefix), true, style);
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(slot()?.textContent).toContain("Current narration B.");
    tap(head(outer()));
    await loaded();
    expect(slot()).toBeNull();
    expect(occurrences("Current narration B.")).toBe(1);
    const narration = () => [...outer().querySelectorAll("[data-answer]")].find((el) => el.textContent === "Current narration B.");
    const previous = narration();
    expect(previous).toBeDefined();
    tap(head(inner()[0]));
    const timeline = detail()!.textContent!;
    expect(timeline.indexOf("echo 1")).toBeLessThan(timeline.indexOf("Current narration B."));
    expect(timeline.indexOf("Current narration B.")).toBeLessThan(timeline.indexOf("echo 4"));
    draw(seg(prefix), true, style, "New narration D.");
    expect(narration()).toBe(previous);
    expect(occurrences("Current narration B.")).toBe(1);
    expect(occurrences("New narration D.")).toBe(1);
    expect(detail()?.textContent).toContain("New narration D.");
    expect(detail()?.contains(slot())).toBe(true);
    expect(slot()?.closest('[style*="grid-template-rows"]')).toBeNull();
    const openSlot = slot();
    tap(head(outer()));
    expect(detail()?.contains(slot())).not.toBe(true);
    expect(slot()).toBe(openSlot);
    expect(slot()?.textContent).toContain("New narration D.");
    expect(occurrences("New narration D.")).toBe(1);
    tap(head(outer()));
    draw(seg([...prefix, words(6, "New narration D.")]), true, style);
    expect(detail()?.textContent).toContain("New narration D.");
    expect(slot()).toBe(openSlot);
    expect(occurrences("New narration D.")).toBe(1);
    draw(seg([...prefix, words(6, "New narration D."), words(7, "Final answer.")]), false, style);
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(slot()).toBe(openSlot);
    tap(head(outer()));
    expect(slot()?.textContent).toContain("Final answer.");
    expect(detail()?.textContent).not.toContain("Final answer.");
    expect(detail()?.textContent).toContain("New narration D.");
    expect(occurrences("Final answer.")).toBe(1);
    expect(occurrences("Current narration B.")).toBe(1);
    expect(occurrences("New narration D.")).toBe(1);
    act(() => root.unmount());
    root = createRoot(host);
    draw(seg([...prefix, words(6, "New narration D."), words(7, "Final answer.")]), false, style);
    expect(occurrences("Final answer.")).toBe(1);
    expect(occurrences("Current narration B.")).toBe(1);
  });

  it("keeps narration in the reply slot when there is no inspectable work", () => {
    draw(seg([]), true, style, "Just narration.");
    expect(groupsShown()).toHaveLength(0);
    expect(slot()?.textContent).toContain("Just narration.");
    draw(seg([words(1, "Just narration.")]), true, style);
    expect(head(outer()).disabled).toBe(true);
    expect(slot()?.textContent).toContain("Just narration.");
    expect(occurrences("Just narration.")).toBe(1);
  });

  it.each(["image", "tool view"])("keeps the %s before the text when the timeline opens", async (kind) => {
    const call = tool(1) as Extract<Step, { kind: "tool" }>;
    const selector = kind === "image" ? "[data-turn-images]" : "[data-tool-views]";
    if (kind === "image") {
      call.use = { ...call.use, tool_name: "Read", tool_input: { file_path: "example.png" } };
    } else {
      const view = { title: "Example", sections: [{ items: [{ type: "text", text: "Tool output" }] }] };
      call.result = { ...call.result!, tool_views: [view] };
    }
    await draw(seg([call, words(3, "Here is what it shows.")]), true, style);
    await act(async () => { await loadPages(); await vi.dynamicImportSettled(); });
    const card = host.querySelector(selector);
    expect(card).not.toBeNull();
    tap(head(outer()));
    expect(slot()?.textContent).toContain("Here is what it shows.");
    expect(card!.compareDocumentPosition(slot()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("keeps narration in the rail when a failed notification produces no card", async () => {
    const call = tool(1) as Extract<Step, { kind: "tool" }>;
    call.use = { ...call.use, tool_name: "mcp__persona__notify_user", tool_input: { title: "Example" } };
    call.result = { ...call.result!, is_error: true };
    await draw(seg([call, words(3, "The notification failed.")]), true, style);
    await loaded();
    tap(head(outer()));
    expect(host.querySelector("[data-notify-user-cards]")).toBeNull();
    expect(detail()?.textContent).toContain("The notification failed.");
  });

  it("an interrupted history turn moves its latest narration on every toggle without duplicating it", async () => {
    const stopped = { ...seg([tool(1), words(3, "Stopped narration."), tool(4)]), cut: true };
    draw(stopped, false, style);
    expect(slot()?.textContent).toContain("Stopped narration.");
    tap(head(outer()));
    await loaded();
    expect(slot()).toBeNull();
    expect(occurrences("Stopped narration.")).toBe(1);
    const detail = outer().querySelector("[data-work-detail]")!.textContent!;
    expect(detail).toMatch(/echo 1.*Stopped narration\..*echo 4/s);
    tap(head(outer()));
    expect(slot()?.textContent).toContain("Stopped narration.");
    expect(occurrences("Stopped narration.")).toBe(1);
  });

  it("the live Thinking line is drawn once, in the innermost live group", () => {
    live.thinking = true;
    draw(seg(running), true, style);
    tap(head(outer()));
    const lines = host.querySelectorAll('[data-thinking="live"]');
    expect(lines).toHaveLength(1);
    expect(inner().at(-1)?.contains(lines[0])).toBe(true);
    expect(lines[0].textContent).toContain("正在思考");
    // without a timeline the outer group is the live one
    draw(seg([tool(1), tool(2, false)]), true, style);
    expect(host.querySelectorAll('[data-thinking="live"]')).toHaveLength(1);
  });

  it("an opened thought's words can be selected and copied: a click that ends a selection does not fold it; keys toggle it", async () => {
    draw(seg(finished), false, style);
    tap(head(outer()));
    await loaded();
    const row = () => thoughtRows()[1];
    expect(row().getAttribute("role")).toBe("button");
    expect(row().tabIndex).toBe(0);
    act(() => row().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    expect(row().getAttribute("aria-expanded")).toBe("true");
    const words = row().querySelector<HTMLElement>("span.italic")!;
    expect(words.className).toContain("select-text");
    // the reader selected some of its words: the click that ends it leaves the row open
    const range = document.createRange();
    range.selectNodeContents(words);
    getSelection()!.removeAllRanges();
    getSelection()!.addRange(range);
    act(() => words.click());
    expect(row().getAttribute("aria-expanded")).toBe("true");
    getSelection()!.removeAllRanges();
    act(() => words.click());
    expect(row().getAttribute("aria-expanded")).toBe("false");
    act(() => row().dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true })));
    expect(row().getAttribute("aria-expanded")).toBe("true");
  });

  it("thoughts without words are no steps: a turn of nothing else has no summary, and they split no rows", async () => {
    draw(seg([thought(1, ""), words(4, "Just an answer.")]), false, style);
    expect(groupsShown()).toHaveLength(0);
    expect(host.querySelector("[data-latest-text]")?.textContent).toContain("Just an answer.");
    // live, the turn still says it is at work
    draw(seg([thought(1, "")]), true, style);
    expect(groupsShown()).toHaveLength(1);
    expect(head(outer()).disabled).toBe(true);
    // between two narrations they make no empty inner summary; between two calls they leave one block of rows
    draw(seg([tool(1), words(2, "First."), thought(3, ""), words(4, "Second."), tool(5), thought(6, " "), tool(7), words(9, "Done.")]), false, style);
    tap(head(outer()));
    await loaded();
    expect(inner().map(title)).toEqual(["运行 1 条命令", "运行 2 条命令"]);
    const blocks = [...outer().querySelectorAll("[data-action-row]")].map((r) => r.parentElement);
    expect(blocks[1]).toBe(blocks[2]);
  });

  it("while the exchange runs, a call without its result spins in a finished inner group too; in history it does not", async () => {
    const steps = [tool(1, false), words(2, "Started the build."), tool(3), words(4, "Checking the logs.")];
    const status = () => [...host.querySelectorAll("[data-action-row] [role=img]")].map((e) => e.getAttribute("aria-label"));
    draw(seg(steps), true, style);
    tap(head(outer()));
    expect(inner().map((g) => g.dataset.workGroup)).toEqual(["done", "done"]);
    for (const g of inner()) tap(head(g));
    expect(status()).toEqual(["进行中", "完成"]);
    draw(seg([...steps, words(9, "Done.")]), false, style);
    if (head(outer()).getAttribute("aria-expanded") === "false") tap(head(outer()));
    expect(status()[0]).toBe("完成");
  });

  it("a search hit in a thought opens the summary, its inner group and the row; Back closes them again", async () => {
    draw(seg(finished), false, style);
    act(() => revealItem("x:", "th8#0"));
    // the row's chunk comes in after the summary opened: the hit is still asked for, so it opens on arrival
    await loaded();
    expect(head(outer()).getAttribute("aria-expanded")).toBe("true");
    expect(head(inner()[1]).getAttribute("aria-expanded")).toBe("true");
    expect(thoughtRows()[1].getAttribute("aria-expanded")).toBe("true");
    act(() => undoReveals());
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
  });

  it("does not duplicate intermediate narration or leave an overlapping answer slot when a stale live preview matches persisted narration", async () => {
    const narrationText = "抱歉让你反复追问，我先核对一下现有状态。";
    const steps = [tool(1), words(3, narrationText), tool(4, false)];
    live.thinking = true;

    // Collapsed state: header is collapsed and the intermediate narration appears once below it.
    draw(seg(steps), true, style, narrationText);
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(slot()?.textContent).toContain(narrationText);
    expect(occurrences(narrationText)).toBe(1);
    expect(head(outer()).compareDocumentPosition(slot()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    // Expanded state: narration stays once inside the timeline between tool steps, with no duplicate slot below.
    tap(head(outer()));
    await loaded();
    expect(head(outer()).getAttribute("aria-expanded")).toBe("true");
    expect(slot()).toBeNull();
    expect(occurrences(narrationText)).toBe(1);
    const expandedDetail = detail()!;
    expect(head(outer()).compareDocumentPosition(expandedDetail) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(expandedDetail.textContent).toContain(narrationText);
    expect(expandedDetail.textContent).toContain("正在思考");

    // Collapsing restores the single preview slot cleanly below the status bar.
    tap(head(outer()));
    expect(head(outer()).getAttribute("aria-expanded")).toBe("false");
    expect(slot()?.textContent).toContain(narrationText);
    expect(occurrences(narrationText)).toBe(1);

    // Re-expanding and receiving genuinely newer streaming words keeps both distinct without duplication.
    tap(head(outer()));
    draw(seg(steps), true, style, "已经查到根因，正在验证修复。");
    expect(occurrences(narrationText)).toBe(1);
    expect(occurrences("已经查到根因，正在验证修复。")).toBe(1);
    expect(detail()?.contains(slot())).toBe(true);
  });
});
