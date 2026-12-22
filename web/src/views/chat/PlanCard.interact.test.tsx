// @vitest-environment jsdom
// The plan in the chat: a chip in its exchange's work summary header (the step it is on of how many and that step, a
// click opens the whole list), every plan update a row among the steps; the pill above the composer says which step of
// how many (#5156), its flyout opens on hover and stays on a click (a second click, a press outside or Esc closes it),
// and Close Plan hides the pill until the plan changes.
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PlanSnapshot } from "../../lib/plan-snapshot-wire";
import type { Item, PlanInfo } from "../../lib/types";
import type { Segment, UserMessage } from "../../lib/turns";
import type { Todo } from "../../lib/work-groups";
import { emptyTaskIndex } from "../../lib/tasks";
import { ChatContext, type ChatContextValue } from "./chat-context";
import { forgetExpanded } from "./expanded";
import { useEscapeClose } from "../../ui/overlay";
import { hasPlanCallInSegments, latestPlan, usePlanClosed, withSessionPlan } from "./latest-plan";
import { PlanChip, PlanPill } from "./PlanCard";
import { SegmentView } from "./SegmentView";

/** The plans the hub sends with Claude Code's task calls (spec/fixtures/plan-snapshot, #29553), by case and call. */
const fixture = JSON.parse(readFileSync(resolve(import.meta.dirname, "../../../../spec/fixtures/plan-snapshot/cases.json"), "utf8")) as {
  cases: { name: string; input: { calls: { tool_use_id: string; tool: string; input: Record<string, unknown>; result: string | null; is_error?: boolean }[] }; expected: { plan_snapshots: (PlanSnapshot | null)[] } }[];
};
const fixtureCase = (name: string) => fixture.cases.find((c) => c.name === name)!;

const todos: Todo[] = [
  { content: "读代码", status: "completed" },
  { content: "改实现", status: "completed" },
  { content: "补测试", status: "in_progress" },
  { content: "跑一遍集成测试", status: "pending" },
  { content: "更新文档", status: "pending" },
];
const allDone = todos.map((todo) => ({ ...todo, status: "completed" as const }));

let host: HTMLDivElement;
let root: Root;
const render = (ui: React.ReactNode) => act(() => root.render(ui));

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

const chip = () => host.querySelector<HTMLButtonElement>("[data-plan-chip]");
const pill = () => host.querySelector<HTMLButtonElement>("[data-plan-pill]");
const flyout = () => document.querySelector<HTMLElement>("[data-plan-flyout]");
const closeButton = () => document.querySelector<HTMLButtonElement>("[data-plan-close]");
const click = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("click", { bubbles: true })));
// React's onMouseEnter / onMouseLeave come from mouseover / mouseout
const enter = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseover", { bubbles: true, relatedTarget: document.body })));
const leave = (el: Element) => act(() => el.dispatchEvent(new MouseEvent("mouseout", { bubbles: true, relatedTarget: document.body })));
const press = (el: Element) => act(() => el.dispatchEvent(new Event("pointerdown", { bubbles: true })));
const key = (k: string, at: Element = document.body) => act(() => at.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));

describe("the plan chip", () => {
  const plan = { todos, done: 2, total: 5 };

  it("says the step it is on of how many, as the pill counts, with a ring and that step", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    expect(chip()!.dataset.planId).toBe("p");
    expect(chip()!.textContent).toBe("3/5补测试");
    expect(host.querySelector("[data-plan-chip-step]")!.textContent).toBe("补测试");
    expect(chip()!.getAttribute("aria-label")).toBe("计划：第 3 / 5 步，补测试");
    const ring = chip()!.querySelectorAll("[data-plan-ring] circle")[1];
    const c = 2 * Math.PI * 6;
    // step 3 of 5, not 2 done of 5
    expect(Number(ring.getAttribute("stroke-dashoffset"))).toBeCloseTo(c * (1 - 3 / 5));
  });

  it("counts what the hub counted, also a plan whose items are not all sent", async () => {
    await render(<PlanChip id="p" plan={{ todos, done: 3, total: 120 }} live />);
    expect(chip()!.textContent).toContain("3/120");
  });

  it("names the last step once all are done", async () => {
    await render(<PlanChip id="p" plan={{ todos: allDone, done: 5, total: 5 }} live />);
    expect(chip()!.textContent).toBe("5/5更新文档");
  });

  it("a click opens the whole list under it, a second click closes it; hovering opens nothing", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    await enter(chip()!);
    expect(flyout()).toBeNull();
    await click(chip()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    expect(chip()!.getAttribute("aria-expanded")).toBe("true");
    expect(chip()!.getAttribute("aria-controls")).toBe(flyout()!.id);
    // drawn on the body: the chat scrolls and would clip it
    expect(host.contains(flyout())).toBe(false);
    expect([...flyout()!.querySelectorAll("[data-todo]")].map((r) => r.textContent)).toEqual(todos.map((todo) => todo.content));
    // no Close Plan here: that is the pill's
    expect(closeButton()).toBeNull();
    await click(chip()!);
    expect(flyout()).toBeNull();
  });

  it("pinned, it is a dialog that Esc and a press outside close", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    await click(chip()!);
    expect(document.querySelector("[role=dialog]")).toBe(flyout());
    expect(flyout()!.getAttribute("aria-labelledby")).toBe(chip()!.id);
    await key("Escape");
    expect(flyout()).toBeNull();
    await click(chip()!);
    await press(document.body);
    expect(flyout()).toBeNull();
  });

  it("turns the step in progress only while the turn runs, and once it ended is in secondary ink", async () => {
    await render(<PlanChip id="p" plan={plan} live />);
    expect(chip()!.dataset.planChip).toBe("live");
    expect(chip()!.className).toContain("text-ink");
    await click(chip()!);
    const arc = document.querySelector<HTMLElement>("[data-plan-arc]")!;
    expect(arc.dataset.planArc).toBe("turning");
    expect(arc.style.animation).toContain("spin-long");
    // it is not a busy indicator: reduced motion stops it (no busy-motion class)
    expect(arc.className).not.toContain("busy-motion");
    await click(chip()!);
    await render(<PlanChip id="p" plan={plan} live={false} />);
    expect(chip()!.dataset.planChip).toBe("stopped");
    expect(chip()!.className).toContain("text-ink-2");
    await click(chip()!);
    expect(document.querySelector<HTMLElement>("[data-plan-arc]")!.dataset.planArc).toBe("still");
  });

  it("is a finger tall on a touch screen", () => {
    expect(renderToStaticMarkup(<PlanChip id="p" plan={plan} live />)).toContain("touch-hit");
  });
});

describe("the plan pill", () => {
  it("says which step of how many, with a ring of how far the current step is", async () => {
    await render(<PlanPill todos={todos} />);
    expect(pill()!.textContent).toBe("第 3 / 5 步");
    const ring = pill()!.querySelectorAll("[data-plan-ring] circle")[1];
    const c = 2 * Math.PI * 7;
    // step 3 of 5, not 2 done of 5
    expect(Number(ring.getAttribute("stroke-dashoffset"))).toBeCloseTo(c * (1 - 3 / 5));
  });

  it("opens its flyout on hover and closes it on leaving", async () => {
    await render(<PlanPill todos={todos} onClose={() => {}} />);
    expect(flyout()).toBeNull();
    expect(pill()!.getAttribute("aria-expanded")).toBe("false");
    await enter(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("hover");
    expect(pill()!.getAttribute("aria-expanded")).toBe("true");
    expect(pill()!.getAttribute("aria-controls")).toBe(flyout()!.id);
    // drawn on the body: what holds the pill scrolls and would clip it
    expect(host.contains(flyout())).toBe(false);
    const rows = [...flyout()!.querySelectorAll("[data-todo]")];
    expect(rows.map((r) => r.textContent)).toEqual(todos.map((todo) => todo.content));
    expect(rows[2].lastElementChild!.className).toContain("font-semibold");
    await leave(pill()!);
    expect(flyout()).toBeNull();
  });

  it("stays open once clicked, until a second click", async () => {
    await render(<PlanPill todos={todos} />);
    await enter(pill()!);
    await click(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await leave(pill()!);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await click(pill()!);
    expect(flyout()).toBeNull();
  });

  it("pinned, closes on a press outside but not on one inside the flyout", async () => {
    await render(<PlanPill todos={todos} />);
    await click(pill()!);
    await press(flyout()!.querySelector("[data-todo]")!);
    expect(flyout()).not.toBeNull();
    await press(document.body);
    expect(flyout()).toBeNull();
  });

  it("pinned, it is a dialog (so the chat's Esc does not stop the turn) that Esc closes", async () => {
    await render(<PlanPill todos={todos} />);
    await enter(pill()!);
    // hovering it is no dialog: Esc is the chat's
    expect(document.querySelector("[role=dialog]")).toBeNull();
    await click(pill()!);
    const dialog = document.querySelector("[role=dialog]");
    expect(dialog).toBe(flyout());
    expect(dialog!.getAttribute("aria-labelledby")).toBe(pill()!.id);
    await key("Escape");
    expect(flyout()).toBeNull();
    expect(document.querySelector("[role=dialog]")).toBeNull();
  });

  it("Esc closes an overlay opened over the pinned flyout first", async () => {
    function Over({ open, onClose }: { open: boolean; onClose: () => void }) {
      useEscapeClose(open, onClose);
      return open ? <div data-over /> : null;
    }
    const closeOver = vi.fn();
    await render(<PlanPill todos={todos} />);
    await click(pill()!);
    await render(<><PlanPill todos={todos} /><Over open onClose={closeOver} /></>);
    await key("Escape");
    expect(closeOver).toHaveBeenCalledTimes(1);
    expect(flyout()!.dataset.planFlyout).toBe("pinned");
    await render(<><PlanPill todos={todos} /><Over open={false} onClose={closeOver} /></>);
    await key("Escape");
    expect(flyout()).toBeNull();
  });

  it("Tab goes from the pill to Close Plan while the flyout shows", async () => {
    await render(<PlanPill todos={todos} onClose={() => {}} />);
    await click(pill()!);
    pill()!.focus();
    await key("Tab", pill()!);
    expect(document.activeElement).toBe(closeButton());
    await key("Tab", closeButton()!);
    expect(document.activeElement).toBe(pill());
  });

  it("Close Plan is the flyout's ✕, labelled", async () => {
    const onClose = vi.fn();
    await render(<PlanPill todos={todos} onClose={onClose} />);
    await enter(pill()!);
    expect(closeButton()!.getAttribute("aria-label")).toBe("关闭计划");
    expect(closeButton()!.title).toBe("关闭计划");
    await click(closeButton()!);
    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("Close Plan", () => {
  /** What ChatView does with it: the pill shows unless this plan was closed. */
  function Dock({ chat, plan }: { chat: string; plan: { id: string; todos: Todo[] } }) {
    const [closed, close] = usePlanClosed(chat, plan);
    return closed ? null : <PlanPill key={plan.id} todos={plan.todos} onClose={close} />;
  }

  it("hides the pill for this plan; a change to it or a new plan brings it back", async () => {
    const plan = { id: "tw#0", todos };
    await render(<Dock chat="m/a" plan={plan} />);
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    expect(flyout()).toBeNull();
    // the same plan drawn again (a push that changed something else) stays closed
    await render(<Dock chat="m/a" plan={{ id: "tw#0", todos: todos.map((todo) => ({ ...todo })) }} />);
    expect(pill()).toBeNull();
    // the agent moved on a step: back
    const next = todos.map((todo, i) => (i === 2 ? { ...todo, status: "completed" as const } : i === 3 ? { ...todo, status: "in_progress" as const } : todo));
    await render(<Dock chat="m/a" plan={{ id: "tw#0", todos: next }} />);
    expect(pill()!.textContent).toBe("第 4 / 5 步");
    // closed again, then a new plan: back
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    await render(<Dock chat="m/a" plan={{ id: "tw2#0", todos: next }} />);
    expect(pill()).not.toBeNull();
  });

  it("is kept per chat", async () => {
    await render(<Dock chat="m/b" plan={{ id: "tw#0", todos }} />);
    await enter(pill()!);
    await click(closeButton()!);
    expect(pill()).toBeNull();
    await render(<Dock chat="m/c" plan={{ id: "tw#0", todos }} />);
    expect(pill()).not.toBeNull();
    await render(<Dock chat="m/b" plan={{ id: "tw#0", todos }} />);
    expect(pill()).toBeNull();
  });
});

describe("an exchange's plan in its summary", () => {
  // the plan is the chip in the header; every call that wrote it, the latest one too, is an ordinary row among the
  // steps (super rule 2 keeps every tool call inspectable)
  const call = (n: number, name: string, input: Record<string, unknown>): Segment["steps"][number] => ({
    kind: "tool", id: `t${n}#0`,
    use: { id: `t${n}#0`, seq: n, role: "assistant", kind: "tool_use", tool_name: name, tool_use_id: `c-${n}`, tool_input: input } as Item,
    result: { id: `t${n}-r#0`, seq: n, role: "user", kind: "tool_result", tool_use_id: `c-${n}`, text: "ok" } as Item,
    images: [],
  });
  const answer: Segment["steps"][number] = { kind: "text", id: "a9#0", item: { id: "a9#0", seq: 9, role: "assistant", kind: "text", text: "做完了。" } as Item };
  const header = () => host.querySelector<HTMLButtonElement>("[data-work-group] > button, [data-work-group] > [data-work-head] > button")!;
  /** The exchange as the chat's last one, with the chat's newest plan as ChatView passes it (latestPlan; `earlier`: the
   *  turn's exchanges before it, a turn with words between its runs). */
  const draw = async (steps: Segment["steps"], { live = false, cut = false, earlier = [] as Segment[] } = {}) => {
    forgetExpanded();
    const seg: Segment = { id: "seg", steps: live ? steps : [...steps, answer], tools: steps.length, thoughts: 0, replies: live ? 0 : 1, folds: [], ...(cut ? { cut } : {}) };
    const ctx: ChatContextValue = { tasks: emptyTaskIndex(), subagents: [], scope: "plan:", lineStyle: "agents" };
    const plan = latestPlan([...earlier, seg]);
    await render(<ChatContext.Provider value={ctx}><SegmentView seg={seg} live={live} mid="m" sid="s" expandFold={async () => {}} plan={plan} /></ChatContext.Provider>);
    await act(async () => { await vi.dynamicImportSettled(); });
  };
  const open = async () => {
    await act(async () => {
      header().click();
      await vi.dynamicImportSettled();
    });
  };
  const steps = () => [
    call(1, "TodoWrite", { todos: todos.slice(0, 2) }),
    call(2, "Bash", { command: "echo 1" }),
    call(3, "TodoWrite", { todos }),
    call(4, "TodoWrite", { todos: todos.slice(0, 1) }),
  ];

  it("while the turn runs, the latest list of two or more items is the header's chip; every plan call is a row", async () => {
    await draw(steps(), { live: true });
    expect(chip()!.dataset.planId).toBe("t3#0");
    expect(chip()!.textContent).toBe("3/5补测试");
    // the chip sits next to the header, in the row that sticks while the summary is open
    expect(chip()!.closest("[data-work-head]")!.parentElement!.hasAttribute("data-work-group")).toBe(true);
    await open();
    expect(host.querySelector("[data-plan-card]")).toBeNull();
    const rows = [...host.querySelectorAll('[data-action-row="TodoWrite"]')];
    expect(rows.map((r) => r.getAttribute("data-tool-use"))).toEqual(["c-1", "c-3", "c-4"]);
  });

  it("while the turn runs, the plan written in an earlier exchange of the turn is the running header's chip", async () => {
    // a turn with words between its runs is several exchanges: the plan was written before them, the run going is after
    const before: Segment = { id: "seg0", steps: [...steps(), { kind: "text", id: "n5#0", item: { id: "n5#0", seq: 5, role: "assistant", kind: "text", text: "布局写好了，在跑测试。" } as Item }], tools: 4, thoughts: 0, replies: 0, folds: [], turnContinues: true };
    const running: Segment["steps"][number] = {
      kind: "tool", id: "t6#0", images: [],
      use: { id: "t6#0", seq: 6, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "c-6", tool_input: { command: "go test ./..." } } as Item,
    };
    await draw([running], { live: true, earlier: [before] });
    expect(chip()!.dataset.planId).toBe("t3#0");
    expect(chip()!.dataset.planChip).toBe("live");
    expect(chip()!.textContent).toBe("3/5补测试");
  });

  it("a turn that ended draws its header alone; one cut short with steps left keeps the chip in secondary ink", async () => {
    await draw(steps());
    expect(chip()).toBeNull();
    expect(host.querySelector("[data-work-head]")).toBeNull();
    await draw(steps(), { cut: true });
    expect(chip()!.dataset.planChip).toBe("stopped");
    // the header gives the chip its place next to its words
    expect(header().style.width).toBe("auto");
    const done = [call(1, "TodoWrite", { todos: allDone }), call(2, "Bash", { command: "echo 1" })];
    await draw(done, { cut: true });
    expect(chip()).toBeNull();
  });

  // A fixture case's calls as an exchange's steps; `hub`: the hub sent the plan with each result (#29553), else it is an
  // older one, which sends none
  const fixtureSteps = (name: string, hub: boolean): Segment["steps"] => {
    const c = fixtureCase(name);
    return c.input.calls.map((call, i) => ({
      kind: "tool", id: `t${i}#0`,
      use: { id: `t${i}#0`, seq: i, role: "assistant", kind: "tool_use", tool_name: call.tool, tool_use_id: call.tool_use_id, tool_input: call.input } as Item,
      result: call.result === null ? undefined : ({ id: `t${i}-r#0`, seq: i, role: "user", kind: "tool_result", tool_use_id: call.tool_use_id, text: call.result, is_error: call.is_error,
        ...(hub && c.expected.plan_snapshots[i] ? { plan_snapshot: c.expected.plan_snapshots[i] } : {}) } as Item),
      images: [],
    }));
  };

  it("Claude Code's task calls draw one chip: the plan the hub sent with the exchange's latest one (#29276, #29553)", async () => {
    await draw(fixtureSteps("task_tools_create_update_complete", true), { live: true });
    expect(chip()!.dataset.planId).toBe("t5#0");
    expect(chip()!.textContent).toBe("2/3Fix the layout");
    await click(chip()!);
    expect([...flyout()!.querySelectorAll("[data-todo]")].map((r) => [r.getAttribute("data-todo"), r.textContent])).toEqual([
      ["completed", "Reproduce the crash"],
      ["in_progress", "Fix the layout"],
      ["pending", "Open a PR"],
    ]);
    await click(chip()!);
    // every call stays inspectable as a row
    await open();
    expect([...host.querySelectorAll("[data-action-row]")].map((r) => r.getAttribute("data-tool-use"))).toEqual(["toolu_1", "toolu_2", "toolu_3", "toolu_4", "toolu_5", "toolu_6"]);
  });

  it("an older hub sends no plan: the task calls stay rows and draw no chip, as the client folds nothing", async () => {
    await draw(fixtureSteps("task_tools_create_update_complete", false), { live: true });
    expect(chip()).toBeNull();
    await open();
    expect(host.querySelectorAll('[data-action-row="TaskCreate"], [data-action-row="TaskUpdate"]')).toHaveLength(6);
  });
});

describe("latestPlan", () => {
  const user = (id: string, extra: Partial<UserMessage> = {}): UserMessage => ({ id, text: "做", images: [], contexts: [], ...extra });
  const planSeg = (id: string, u?: UserMessage): Segment => ({
    id,
    user: u,
    steps: [{ kind: "tool", id: `${id}-tw#0`, use: { id: `${id}-tw#0`, seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos } } as Item, images: [] }],
    tools: 1,
    thoughts: 0,
    replies: 0,
    folds: [],
  });
  const plain = (id: string, u?: UserMessage, supervision?: boolean): Segment => ({ id, user: u, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [], supervision });

  it("is the newest list of two or more items; a list of one gives way to an earlier one, and none is no plan", () => {
    const tw = (id: string, list: Todo[], error = false): Segment["steps"][number] => ({
      kind: "tool", id, use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos: list } } as Item,
      result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", is_error: error } as Item, images: [],
    });
    const seg = (steps: Segment["steps"]): Segment => ({ id: "s", steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] });
    expect(latestPlan([seg([tw("a", todos), tw("b", todos), tw("c", todos.slice(0, 1))])])?.id).toBe("b");
    expect(latestPlan([seg([tw("a", todos), tw("b", todos, true)])])?.id).toBe("a"); // the tool refused it: the plan did not change
    expect(latestPlan([seg([tw("a", todos.slice(0, 1))])])).toBeUndefined();
  });

  it("finds the newest plan in a fold the hub made too (#5602)", () => {
    const fold: Item = { id: "f#0", seq: 5, role: "assistant", kind: "fold", fold: { items: 6, tools: 3, thoughts: 0, through_seq: 10,
      tasks: [{ replace: "todo", entries: [{ id: "todo:0", subject: "读代码", status: "completed" }, { id: "todo:1", subject: "改实现", status: "in_progress" }], source_item_id: "tw#0", source_tool_use_id: "tw", source_seq: 7 }] } };
    const seg = { id: "s", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 3, thoughts: 0, replies: 0, folds: [fold] };
    expect(latestPlan([seg])).toEqual({ id: "tw#0", todos: [{ content: "读代码", status: "completed" }, { content: "改实现", status: "in_progress" }], done: 1, total: 2, superseded: false });
  });

  it("is an earlier turn's once a message of the user's came after it (cindy's ownership boundary)", () => {
    expect(latestPlan([planSeg("a", user("u1"))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2"))])).toMatchObject({ id: "a-tw#0", superseded: true });
    // what Persona typed in, another session's message, a supervision round or a queued message start no turn of the user's
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { injected: { kind: "task_notice", line: "任务完成" } }))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { from: "reviewer" }))])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2"), true)])?.superseded).toBe(false);
    expect(latestPlan([planSeg("a", user("u1")), plain("b", user("u2", { queued: true }))])?.superseded).toBe(false);
    // a newer plan in the later turn is that turn's own
    expect(latestPlan([planSeg("a", user("u1")), planSeg("b", user("u2"))])).toMatchObject({ id: "b-tw#0", superseded: false });
  });

  describe("the hub's plans (#29276, #29553)", () => {
    const task = (id: string, name: string, plan?: PlanSnapshot, text = "ok"): Segment["steps"][number] => ({
      kind: "tool", id, use: { id, seq: 1, role: "assistant", kind: "tool_use", tool_name: name, tool_input: {} } as Item,
      result: { id: `${id}-r`, seq: 2, role: "user", kind: "tool_result", text, ...(plan ? { plan_snapshot: plan } : {}) } as Item, images: [],
    });
    const item = (id: string, subject: string, status: PlanSnapshot["items"][number]["status"]) => ({ id: `task:${id}`, subject, status }) as PlanSnapshot["items"][number];
    const plan = (...items: PlanSnapshot["items"]): PlanSnapshot => ({ items, done: items.filter((it) => it.status === "completed").length, total: items.length });
    const stepsSeg = (id: string, steps: Segment["steps"], u?: UserMessage): Segment => ({ id, user: u, steps, tools: steps.length, thoughts: 0, replies: 0, folds: [] });
    const ab = plan(item("1", "A", "completed"), item("2", "B", "pending"));

    it("is the plan the newest call left, with the hub's counts, an earlier turn's once the user writes again", () => {
      const segs = [stepsSeg("a", [task("c1", "TaskCreate", plan(item("1", "A", "pending"))), task("c2", "TaskCreate", plan(item("1", "A", "pending"), item("2", "B", "pending"))), task("u1", "TaskUpdate", ab)], user("u1"))];
      expect(latestPlan(segs)).toEqual({ id: "u1", todos: [{ content: "A", status: "completed" }, { content: "B", status: "pending" }], done: 1, total: 2, superseded: false });
      expect(latestPlan([...segs, plain("b", user("u2"))])).toMatchObject({ id: "u1", superseded: true });
      expect(latestPlan([...segs, stepsSeg("b", [task("u2", "TaskUpdate", plan(item("1", "A", "completed"), item("2", "B", "in_progress")))], user("u2"))])).toMatchObject({ id: "u2", done: 1, total: 2, superseded: false });
    });

    it("is none once the newest plan has fewer than two items: an older list or an older TodoWrite does not come back", () => {
      expect(latestPlan([planSeg("p", user("u0")), stepsSeg("a", [task("c", "TaskUpdate", ab), task("d", "TaskUpdate", plan(item("1", "A", "completed")))], user("u1"))])).toBeUndefined();
      expect(latestPlan([stepsSeg("a", [task("c", "TaskUpdate", ab), task("d", "TaskList", plan())])])).toBeUndefined();
    });

    it("skips a call that changed nothing (it carries no plan): an older plan answers", () => {
      const segs = [stepsSeg("a", [task("c", "TaskUpdate", ab), task("x", "TaskUpdate", undefined, "Task #9 not found")])];
      expect(latestPlan(segs)).toMatchObject({ id: "c", total: 2 });
    });

    it("is one plan when a TodoWrite and the task tools share it", () => {
      const merged = plan({ id: "todo:0", subject: "Read", status: "completed" } as PlanSnapshot["items"][number], { id: "todo:1", subject: "Test", status: "in_progress" } as PlanSnapshot["items"][number], item("1", "Ship", "pending"));
      const tw = { ...task("tw", "TodoWrite", plan({ id: "todo:0", subject: "Read", status: "completed" } as PlanSnapshot["items"][number], { id: "todo:1", subject: "Test", status: "in_progress" } as PlanSnapshot["items"][number])), use: { id: "tw", seq: 1, role: "assistant", kind: "tool_use", tool_name: "TodoWrite", tool_input: { todos: todos.slice(0, 2) } } as Item };
      const steps = [tw, task("c1", "TaskCreate", merged)];
      expect(latestPlan([stepsSeg("a", steps)])).toMatchObject({ id: "c1", done: 1, total: 3 });
      // the newest plan has one item: neither a chip nor the pill, not the TodoWrite's list before it
      const one = [tw, task("c2", "TaskUpdate", plan(item("1", "Ship", "pending")))];
      expect(latestPlan([stepsSeg("a", one)])).toBeUndefined();
    });

    it("finds the plan in a fold the hub made", () => {
      const fold: Item = { id: "f#0", seq: 5, role: "assistant", kind: "fold", fold: { items: 6, tools: 3, thoughts: 0, through_seq: 10, plan_snapshot: ab,
        tasks: [{ entries: [{ id: "task:1", status: "completed" }], source_item_id: "u1", source_tool_use_id: "u1", source_seq: 8 }] } };
      const seg = { id: "s", steps: [{ kind: "fold" as const, id: fold.id, item: fold }], tools: 3, thoughts: 0, replies: 0, folds: [fold] };
      expect(latestPlan([seg])).toEqual({ id: "f#0", todos: [{ content: "A", status: "completed" }, { content: "B", status: "pending" }], done: 1, total: 2, superseded: false });
    });

    it("from an older node, which sends no plan, the pill shows the session's own plan (Session.plan)", () => {
      const segs = [stepsSeg("a", [task("c1", "TaskCreate"), task("u1", "TaskUpdate")], user("u1"))];
      const newest = latestPlan(segs);
      expect(newest).toMatchObject({ id: "u1", session: true, superseded: false });
      const info: PlanInfo = { done: 1, total: 3, current: "Fixing", items: [{ text: "A", status: "done" }, { text: "B", status: "in_progress" }, { text: "C", status: "pending" }] };
      expect(withSessionPlan(newest, info)).toEqual({ id: "u1", session: true, superseded: false, done: 1, total: 3, step: 2,
        todos: [{ content: "A", status: "completed" }, { content: "B", status: "in_progress" }, { content: "C", status: "pending" }] });
      expect(withSessionPlan(newest, undefined)).toBeUndefined();
      expect(withSessionPlan(newest, { done: 0, total: 1, items: [{ text: "A", status: "pending" }] })).toBeUndefined();
      // a plan the hub sent is used as it is
      const hub = latestPlan([stepsSeg("a", [task("c", "TaskUpdate", ab)])]);
      expect(withSessionPlan(hub, info)).toBe(hub);
    });

    it("falls back to Session.plan when the plan call scrolled off the loaded tail or arrived live, but respects explicit clears", () => {
      const info: PlanInfo = {
        done: 1, total: 3, current: "Fixing",
        items: [{ text: "A", status: "done" }, { text: "B", status: "in_progress" }, { text: "C", status: "pending" }],
      };
      // 1. Long single turn whose opening user prompt and update_steps scrolled off the tail window (hasMore=true, no user boundary).
      const tailNoUser = [stepsSeg("tail", [])];
      expect(hasPlanCallInSegments(tailNoUser)).toBe(false);
      const fromTail = withSessionPlan(latestPlan(tailNoUser), info, { segs: tailNoUser, hasMore: true, working: false });
      expect(fromTail).toEqual({
        id: "session-plan", session: true, superseded: false, done: 1, total: 3, step: 2,
        todos: [{ content: "A", status: "completed" }, { content: "B", status: "in_progress" }, { content: "C", status: "pending" }],
      });

      // 2. Earlier turn's plan scrolled off turns=2, followed by a user follow-up: un-superseded while working, superseded once idle.
      const tailWithUser = [plain("follow-up", user("u2"))];
      expect(withSessionPlan(latestPlan(tailWithUser), info, { segs: tailWithUser, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });
      expect(withSessionPlan(latestPlan(tailWithUser), info, { segs: tailWithUser, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true, done: 1, total: 3 });

      // 3. Brand-new live turn where Session.plan arrived before the TodoWrite item (hasMore=false, working=true).
      const liveFirstTurn = [plain("turn1", user("u1"))];
      const fromLive = withSessionPlan(latestPlan(liveFirstTurn), info, { segs: liveFirstTurn, hasMore: false, working: true });
      expect(fromLive).toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });

      // 4. Explicit clear to < 2 items in the loaded tail MUST NOT resurrect Session.plan.
      const cleared = [stepsSeg("a", [task("d", "TaskUpdate", plan(item("1", "A", "completed")))], user("u1"))];
      expect(hasPlanCallInSegments(cleared)).toBe(true);
      expect(withSessionPlan(latestPlan(cleared), info, { segs: cleared, hasMore: true, working: true })).toBeUndefined();

      // 5. Completed Session.plan never re-triggers the pill.
      const finished: PlanInfo = {
        done: 2, total: 2,
        items: [{ text: "A", status: "done" }, { text: "B", status: "done" }],
      };
      expect(withSessionPlan(undefined, finished, { segs: tailNoUser, hasMore: true, working: true })).toBeUndefined();

      // 6. Superseded transcript plan with in-progress step stays visible while working on a follow-up, then stays superseded at rest.
      const sup = latestPlan([planSeg("a", user("u1")), plain("b", user("u2"))]);
      expect(sup?.superseded).toBe(true);
      expect(withSessionPlan(sup, undefined, { working: true })?.superseded).toBe(false);
      expect(withSessionPlan(sup, undefined, { working: false })?.superseded).toBe(true);

      // 7. Supervision rounds filling the loaded tail window must keep an old off-window Session.plan superseded both at rest and while waking,
      //    unless an outgoing owner send (`pendingOwner`) is active before its echo enters `segs`.
      const supTail = [plain("sup", user("s1", { source: { kind: "supervision" }, ts: "2026-12-21T05:53:00Z" }))];
      const timedInfo: PlanInfo = { ...info, at: "2026-12-18T20:51:49Z" };
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: true }))
        .toMatchObject({ id: "session-plan", superseded: true });
      expect(withSessionPlan(latestPlan(supTail), timedInfo, { segs: supTail, hasMore: true, working: true, pendingOwner: true }))
        .toMatchObject({ id: "session-plan", superseded: false });

      // 8. Genuine wake/owner-answer and non-notice sourced rounds newer than info.at also supersede the scrolled-off Session.plan.
      const laterRelayTail = [plain("relay", user("r1", { source: { kind: "conversation" }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(laterRelayTail), timedInfo, { segs: laterRelayTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const lostTasksTail = [plain("lost", user("w1", { injected: { kind: "system", state: "lost_tasks", line: "Restarted" }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(lostTasksTail), timedInfo, { segs: lostTasksTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });
      const ownerNoticeTail = [plain("ans", user("a1", { source: { kind: "notice", owner_subscribed: true }, ts: "2026-12-21T04:20:25Z" }))];
      expect(withSessionPlan(latestPlan(ownerNoticeTail), timedInfo, { segs: ownerNoticeTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: true });

      // 9. Ordinary informational notices, other-session messages, and queued owner sends newer than info.at never supersede Session.plan at idle.
      const syntheticNonTurnTail = [
        plain("notice", user("n1", { injected: { kind: "task_notice", state: "done", line: "Task done" }, ts: "2026-12-21T04:20:25Z" })),
        plain("plain-notice", user("n2", { source: { kind: "notice" }, ts: "2026-12-21T04:20:25Z" })),
        plain("other", user("o1", { from: "other-session", ts: "2026-12-21T04:20:26Z" })),
        plain("queued", user("q1", { queued: true, ts: "2026-12-21T04:20:27Z" })),
      ];
      expect(withSessionPlan(latestPlan(syntheticNonTurnTail), timedInfo, { segs: syntheticNonTurnTail, hasMore: true, working: false }))
        .toMatchObject({ id: "session-plan", superseded: false, done: 1, total: 3 });
    });
  });
});
