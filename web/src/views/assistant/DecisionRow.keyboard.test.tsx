// @vitest-environment jsdom
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { acceptBrief } from "../../lib/accept-brief";
import type { TodoAsk } from "../../lib/todos";
import { DecisionRow } from "./DecisionRow";
import { moveDecisionFocus } from "./decision-option-keys";

vi.mock("../../lib/accept-brief", () => ({ acceptBrief: vi.fn() }));

const todo = { id: "schedule", title: "Team walk", origin: "planning" };
const ask: TodoAsk = {
  outcome: "decide", asked_at: "2026-11-10T08:00:00Z", verdict: "Choose a day",
  question: "When should we meet?", recommend: "Monday",
  options: ["Monday", "Tuesday", "Wednesday", "Thursday", "Friday"].map((label) => ({ label, leads_to: "Meet at noon" })),
};
let host: HTMLDivElement;
let root: Root;
const buttons = () => [...host.querySelectorAll("[data-decision-option]")].map((label) => label.closest("button")!);

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("Unexpected request")));
  vi.mocked(acceptBrief).mockReset().mockResolvedValue("accepted");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

function render(props: Partial<ComponentProps<typeof DecisionRow>> = {}) {
  act(() => root.render(<DecisionRow todo={todo} ask={ask} trayKeys {...props} />));
}

function openQuestion(recommend?: string, count?: number) {
  const question: TodoAsk = { ...ask, options: ask.options?.slice(0, count), recommend, why_owner: "visible_to_others" };
  act(() => root.render(<div data-choice-start tabIndex={-1} onKeyDown={moveDecisionFocus}>
    <DecisionRow todo={todo} ask={question} trayKeys />
  </div>));
  const row = host.querySelector<HTMLElement>("[data-choice-start]")!;
  act(() => row.focus());
  return row;
}

function expectChoices(expected: string[], armed = false) {
  const choices = buttons();
  const focused = choices[expected.indexOf("↵")];
  expect(document.activeElement).toBe(focused);
  expect(choices.map((button) => button.querySelector("[data-choice-number]")?.textContent))
    .toEqual(expected.map((_, index) => String(index + 1)));
  expect(choices.map((button) => button.querySelector("kbd[data-choice-key]")?.textContent)).toEqual(expected);
  expect(host.querySelector("[data-decision-armed]")?.closest("button")).toBe(armed ? focused : undefined);
  expect(acceptBrief).not.toHaveBeenCalled();
}

function press(target: HTMLElement, key: string, init: KeyboardEventInit = {}) {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init });
  act(() => { target.dispatchEvent(event); });
  return event.defaultPrevented;
}

// jsdom does not synthesize a button's activation click. Supply that default
// only when the key was not consumed, at keydown for Enter and keyup for Space.
async function activate(button: HTMLButtonElement, key: "Enter" | " ") {
  expect(document.activeElement).toBe(button);
  const down = press(button, key);
  await act(async () => {
    if (!down && key === "Enter") button.click();
    const up = button.dispatchEvent(new KeyboardEvent("keyup", { key, bubbles: true, cancelable: true }));
    if (!down && up && key === " ") button.click();
  });
}

describe("Keyboard navigation on a Needs you decision", () => {
  it.each([["/another", "v1"], ["/demo", "v2"], ["/demo", "v1"]])("resets a one-time override on a new offer for %s at %s", async (workspace, revision) => {
    const repair = (workspace: string, revision: string): TodoAsk => ({
      ...ask, recommend: "Start", options: [
        { label: "Start", leads_to: "Apply fixes", grants_execute: true,
          execution_permission: { mode: "auto", source: "agent", workspace, revision, allowed_modes: ["auto", "default"] } },
        { label: "Stop", leads_to: "" },
      ],
    });
    render({ ask: repair("/demo", "v1") });
    act(() => host.querySelector<HTMLButtonElement>("[data-execution-adjust]")!.click());
    const picker = host.querySelector<HTMLSelectElement>("[data-execution-picker]")!;
    act(() => {
      picker.focus();
      picker.value = "default";
      picker.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(press(picker, "ArrowUp")).toBe(false);
    expect(acceptBrief).not.toHaveBeenCalled();
    if (workspace === "/demo" && revision === "v1") render({ ask: repair("/demo", "intermediate") });
    render({ ask: repair(workspace, revision) });
    expect(host.querySelector("[data-execution-picker]")).toBeNull();
    act(() => buttons()[1].focus());
    expect(press(buttons()[1], "1")).toBe(true);
    await activate(buttons()[0], "Enter");
    expect(acceptBrief).toHaveBeenCalledExactlyOnceWith(todo.id, ask.asked_at, { option: "Start", execution_mode: "auto", execution_revision: revision });
  });

  it("only takes an explicit visible recommendation from the open question, with its usual confirmation", async () => {
    for (const recommend of [undefined, "Friday"]) { // missing or in overflow
      const row = openQuestion(recommend);
      expect(row.querySelector("[data-choice-default]")).toBeNull();
      expect(row.querySelector("[data-choice-list]")?.textContent).not.toContain("↵");
      expect(press(row, "Enter")).toBe(false);
      expect(document.activeElement).toBe(row);
      expect(row.querySelector("[data-decision-armed]")).toBeNull();
      expect(acceptBrief).not.toHaveBeenCalled();
    }
    const row = openQuestion("Wednesday");
    press(row, "Enter", { repeat: true });
    expect(document.activeElement).toBe(row);
    expect(press(row, "Enter")).toBe(true);
    expect(document.activeElement).toBe(buttons()[2]);
    expect(host.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
    await activate(buttons()[2], "Enter");
    expect(acceptBrief).toHaveBeenCalledTimes(1);
  });

  it("swaps Enter with the chosen shortcut and cancels confirmation on a move", async () => {
    const row = openQuestion("Monday", 3);
    const [first, second, third] = buttons();
    expect(press(row, "2")).toBe(true);
    expectChoices(["↑", "↵", "↓"]);
    await activate(second, "Enter");
    expectChoices(["↑", "↵", "↓"], true);
    expect(press(second, "ArrowUp")).toBe(true);
    expectChoices(["↵", "↑", "↓"]);
    expect(press(first, "ArrowDown")).toBe(true);
    expectChoices(["↓", "↑", "↵"]);
    expect(press(third, "2")).toBe(true);
    expectChoices(["↓", "↵", "↑"]);
    expect(press(second, "ArrowUp")).toBe(true);
    expectChoices(["↓", "↑", "↵"]);
  });

  it("keeps four numbers fixed, swaps only two shortcuts, and wraps left and right", () => {
    render({ ask: { ...ask, recommend: "Tuesday" } });
    const options = buttons();
    expect(options).toHaveLength(4);
    for (const [index, button] of options.entries()) {
      const number = button.querySelector("[data-choice-number]")!;
      expect(number.textContent).toBe(String(index + 1));
      expect(number.nextElementSibling?.querySelector("[data-decision-option]")).not.toBeNull();
      expect(button.querySelector("kbd")?.textContent).not.toMatch(/[0-9]/);
    }
    expect(options.map((button) => button.querySelector("kbd[data-choice-key]")?.getAttribute("data-choice-key"))).toEqual(["1", "2", "3", "4"]);
    expect(options.map((button) => button.getAttribute("aria-keyshortcuts"))).toEqual(["1", "2", "3", "4"]);
    act(() => options[1].focus());
    const expected = ["↑", "↵", "↓", ""];
    expectChoices(expected);
    for (const [key, index] of [["4", 3], ["3", 2], ["1", 0], ["ArrowLeft", 3], ["ArrowRight", 0],
      ["2", 1], ["ArrowUp", 2], ["ArrowDown", 3]] as const) {
      const previous = expected.indexOf("↵");
      [expected[previous], expected[index]] = [expected[index], expected[previous]];
      expect(press(document.activeElement as HTMLElement, key)).toBe(true);
      expectChoices(expected);
    }
    expect(press(options[3], "5")).toBe(false);
    expectChoices(expected);
  });

  it("requires opt-in and focus on this row's own option", () => {
    render({ trayKeys: undefined });
    const [first, second] = buttons();
    act(() => first.focus());
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    expect(press(first, "2")).toBe(false);
    expect(press(first, "ArrowDown")).toBe(false);
    render();
    act(() => first.focus());
    expect(press(second, "3")).toBe(false);
    expect(press(document.body, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("keeps the composer dock and the native desktop shell out of the tray shortcuts", () => {
    render({ dock: true });
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    vi.stubGlobal("personaDesktop", {});
    render();
    const [first] = buttons();
    act(() => first.focus());
    expect(host.querySelector("[data-choice-key]")).toBeNull();
    expect(press(first, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
  });

  it("leaves numbers, arrow keys and paste in the written reply", () => {
    render();
    act(() => host.querySelector<HTMLButtonElement>("[data-decision-write]")!.click());
    const reply = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => reply.focus());
    for (const key of ["2", "ArrowDown", "ArrowLeft"]) expect(press(reply, key)).toBe(false);
    const paste = new Event("paste", { bubbles: true, cancelable: true });
    act(() => { reply.dispatchEvent(paste); });
    expect(paste.defaultPrevented).toBe(false);
    expect(document.activeElement).toBe(reply);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("returns to the question after closing an empty reply without reusing a confirmation", async () => {
    act(() => root.render(<div data-choice-start tabIndex={-1} onKeyDown={moveDecisionFocus}>
      <DecisionRow todo={todo} ask={{ ...ask, why_owner: "visible_to_others" }} trayKeys />
    </div>));
    const row = host.querySelector<HTMLElement>("[data-choice-start]")!;
    const second = buttons()[1];
    act(() => second.focus());
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("[data-decision-write]")!.click());
    const reply = host.querySelector<HTMLTextAreaElement>("[data-decision-reply] textarea")!;
    act(() => reply.focus());
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    expect(press(reply, "Escape")).toBe(true);
    expect(document.activeElement).toBe(row);
    expect(press(row, "2")).toBe(true);
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("ignores held, modified and composing keys and yields to a modal", () => {
    render();
    const [first] = buttons();
    act(() => first.focus());
    for (const flags of [{ ctrlKey: true }, { altKey: true }, { shiftKey: true }, { metaKey: true },
      { repeat: true }, { isComposing: true }]) {
      expect(press(first, "2", flags)).toBe(false);
      expect(press(first, "ArrowDown", flags)).toBe(false);
      expect(press(first, "Enter", flags)).toBe(true);
      expect(press(first, " ", flags)).toBe(true);
    }
    const modal = document.createElement("div");
    modal.setAttribute("role", "dialog");
    modal.setAttribute("aria-modal", "true");
    host.append(modal);
    expect(press(first, "2")).toBe(false);
    expect(document.activeElement).toBe(first);
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it.each(["irreversible", "visible_to_others"] as const)("retains both confirmation presses for %s", async (why_owner) => {
    render({ ask: { ...ask, why_owner } });
    const [first, second] = buttons();
    act(() => first.focus());
    press(first, "2");
    expect(host.querySelector("[data-decision-armed]")).toBeNull();
    await activate(second, "Enter");
    expect(second.querySelector("[data-decision-armed]")).not.toBeNull();
    expect(acceptBrief).not.toHaveBeenCalled();
    await activate(second, " ");
    expect(acceptBrief).toHaveBeenCalledExactlyOnceWith(todo.id, ask.asked_at, { option: "Tuesday" });
    expect(host.querySelector("[data-decision-done]")).not.toBeNull();
  });

  it.each([["ArrowUp", "ArrowDown"], ["1", "2"]])("disarms the second choice on %s and keeps it disarmed on %s", async (away, back) => {
    render({ ask: { ...ask, options: ask.options?.slice(0, 2), why_owner: "irreversible" } });
    const [first, second] = buttons();
    act(() => first.focus());
    expect(press(first, "2")).toBe(true);
    expectChoices(["↑", "↵"]);
    await activate(second, "Enter");
    expectChoices(["↑", "↵"], true);
    expect(second.querySelector("svg")).toBeNull();
    expect(press(second, "Enter", { repeat: true })).toBe(true);
    expect(press(second, away)).toBe(true);
    expectChoices(["↵", "↓"]);
    expect(press(first, back)).toBe(true);
    expectChoices(["↑", "↵"]);
    await activate(second, " ");
    expectChoices(["↑", "↵"], true);
  });

  it("does not move focus or answer through a blocked row", () => {
    render({ blocked: true });
    const [first] = buttons();
    expect(first.disabled).toBe(true);
    expect(press(first, "2")).toBe(false);
    act(() => first.click());
    expect(acceptBrief).not.toHaveBeenCalled();
  });

  it("keeps the first answer in flight exclusive", async () => {
    let finish!: () => void;
    vi.mocked(acceptBrief).mockReturnValueOnce(new Promise((resolve) => { finish = () => resolve("accepted"); }));
    render();
    const [first, second] = buttons();
    act(() => first.focus());
    await activate(first, "Enter");
    expect(buttons().every((button) => button.disabled)).toBe(true);
    expect(press(first, "ArrowDown")).toBe(false);
    act(() => second.click());
    expect(acceptBrief).toHaveBeenCalledExactlyOnceWith(todo.id, ask.asked_at, { option: "Monday" });
    await act(async () => finish());
    expect(host.querySelector("[data-decision-done]")).not.toBeNull();
  });
});
