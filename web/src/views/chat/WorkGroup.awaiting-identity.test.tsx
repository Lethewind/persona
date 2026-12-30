// @vitest-environment jsdom
// The shared waiting set stays one object while its keys are the same, so its readers are not redrawn.
import { act, useContext } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { SessionAwaitingProvider } from "./WorkGroup";
import { AwaitingMapContext } from "../../lib/awaiting-context";
import { assignAwaitingSteps, candidatesFromToolSteps, NO_AWAITING, reuseAwaiting } from "../../lib/approval-wait";
import { getState, reset, setPushGrading } from "../../lib/store";
import type { Interaction, Item } from "../../lib/types";
import type { ToolStep } from "../../lib/work-groups";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const step = (id: string): ToolStep => ({
  kind: "tool",
  id,
  use: { id: `${id}#0`, seq: 1, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: `c-${id}`, tool_input: { command: id } } as Item,
  result: undefined,
  images: [],
});
const steps = [step("a"), step("b")];
const card = (id: string, call: string, sid = "s"): Interaction => ({ id, machine_id: "m", session_id: sid, kind: "permission", tool_name: "Bash", tool_use_id: call });

const seen: ReadonlySet<string>[] = [];
function Probe() {
  seen.push(useContext(AwaitingMapContext)!);
  return null;
}
const probe = <Probe />;

let root: Root;
beforeEach(() => {
  seen.length = 0;
  root = createRoot(document.createElement("div"));
  act(() => root.render(<SessionAwaitingProvider mid="m" sid="s" steps={steps}>{probe}</SessionAwaitingProvider>));
});
afterEach(() => {
  act(() => root.unmount());
  reset();
});

/** New cards, told to the store's subscribers by an unrelated change of the state. */
const show = (interactions: Interaction[]) => act(() => {
  Object.assign(getState(), { interactions });
  setPushGrading(!getState().pushGrading);
});

describe("shared waiting set", () => {
  it("builds candidates once and only for permission cards in scope", () => {
    const candidates = vi.fn(() => candidatesFromToolSteps(steps));
    const scope = { mid: "m", sid: "s" };
    const unrelated = [card("1", "c-a", "other"), { ...card("2", "c-b"), machine_id: "other" }];
    expect(assignAwaitingSteps(unrelated, candidates, scope).size).toBe(0);
    expect(candidates).not.toHaveBeenCalled();
    expect(assignAwaitingSteps([card("3", "c-a"), card("4", "c-b")], candidates, scope)).toEqual(new Set(["a", "b"]));
    expect(candidates).toHaveBeenCalledTimes(1);
  });

  it("does not change for cards of other chats", () => {
    show([card("x", "c-a", "other")]);
    expect(seen).toEqual([NO_AWAITING]);
    expect(NO_AWAITING.size).toBe(0);
  });

  it("changes with its keys only, and matches the direct assignment", () => {
    const first = card("1", "c-a");
    show([first]);
    expect(seen).toHaveLength(2);
    expect([...seen[1]!]).toEqual([...assignAwaitingSteps([first], candidatesFromToolSteps(steps), { mid: "m", sid: "s" })]);
    show([first, card("2", "c-none")]);
    expect(seen).toHaveLength(2);
    show([first, card("3", "c-b")]);
    expect([...seen.at(-1)!]).toEqual(["a", "b"]);
    show([card("3", "c-b")]);
    expect([...seen.at(-1)!]).toEqual(["b"]);
    show([]);
    expect(seen.at(-1)).toBe(NO_AWAITING);
  });
});

describe("reuseAwaiting", () => {
  it("keeps the previous set only for equal keys", () => {
    const previous = new Set(["a", "b"]);
    expect(reuseAwaiting(previous, new Set(["b", "a"]))).toBe(previous);
    const other = new Set(["a", "c"]);
    expect(reuseAwaiting(previous, other)).toBe(other);
    const fewer = new Set(["a"]);
    expect(reuseAwaiting(previous, fewer)).toBe(fewer);
    expect(reuseAwaiting(previous, new Set())).toBe(NO_AWAITING);
  });
});
