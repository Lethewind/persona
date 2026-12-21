import { describe, expect, it } from "vitest";
import { type TaskPlan } from "./feed";
import { AUTO_MACHINE, isAutoMachineValue, planEditsChanged, planEditsOf, planEditsToSend, planUltracodeToSend } from "./plan-edits";

const plan: TaskPlan = {
  id: "p1",
  conversation: "c1",
  state: "open",
  tasks: [
    { title: "补测试", prompt: "给登录补测试", machine: "m1", cwd: "/work/app" },
    { title: "改文档", prompt: "更新文档", machine: "m2", cwd: "/work/docs", model: "opus", permission: "acceptEdits", ultracode: true },
  ],
};

describe("改一下 on a plan card", () => {
  it("starts from every task's fields, an unset permission as 默认权限 and ultracode as the assistant chose", () => {
    expect(planEditsOf(plan)).toEqual([
      { title: "补测试", machine: "m1", cwd: "/work/app", model: "", permission: "", prompt: "给登录补测试", ultracode: false },
      { title: "改文档", machine: "m2", cwd: "/work/docs", model: "opus", permission: "acceptEdits", prompt: "更新文档", ultracode: true },
    ]);
  });

  it("starts from the card's own ultracode choice where it has one", () => {
    expect(planEditsOf(plan, [true, false]).map((e) => e.ultracode)).toEqual([true, false]);
  });

  it("knows when something changed since it opened", () => {
    const before = planEditsOf(plan);
    const edits = planEditsOf(plan);
    expect(planEditsChanged(before, edits)).toBe(false);
    edits[1] = { ...edits[1], cwd: "/work/site" };
    expect(planEditsChanged(before, edits)).toBe(true);
    const flipped = planEditsOf(plan);
    flipped[0] = { ...flipped[0], ultracode: true };
    expect(planEditsChanged(before, flipped)).toBe(true);
  });

  it("sends the edits, leaving out a 默认权限 the plan never set", () => {
    const edits = planEditsOf(plan);
    edits[0] = { ...edits[0], title: "补登录测试" };
    const sent = planEditsToSend(plan, edits);
    expect(sent[0]).toEqual({ title: "补登录测试", machine: "m1", cwd: "/work/app", model: "", prompt: "给登录补测试" });
    expect(sent[1].permission).toBe("acceptEdits");
    edits[0] = { ...edits[0], permission: "default" };
    expect(planEditsToSend(plan, edits)[0].permission).toBe("default");
    edits[0] = { ...edits[0], permission: "plan" };
    expect(planEditsToSend(plan, edits)[0].permission).toBe("plan");
  });

  it("sends ultracode only where it differs from the assistant's, so the hub keeps the rest", () => {
    const edits = planEditsOf(plan);
    expect(planEditsToSend(plan, edits).map((e) => "ultracode" in e)).toEqual([false, false]);
    edits[0] = { ...edits[0], ultracode: true };
    edits[1] = { ...edits[1], ultracode: false };
    expect(planEditsToSend(plan, edits).map((e) => e.ultracode)).toEqual([true, false]);
  });

  it("sends ultracode off for a task on a computer that can't run it, wherever the choice came from", () => {
    const old = (machine: string) => machine === "m2";
    const edits = planEditsOf(plan); // the assistant turned it on for the task on m2
    expect(planEditsToSend(plan, edits, old)[1].ultracode).toBe(false);
    edits[1] = { ...edits[1], machine: "m1" }; // moved to a computer that can: the assistant's again
    expect(planEditsToSend(plan, edits, old)[1]).not.toHaveProperty("ultracode");
    edits[0] = { ...edits[0], machine: "m2", ultracode: true }; // turned on where it can't: as the assistant left it
    expect(planEditsToSend(plan, edits, old)[0]).not.toHaveProperty("ultracode");
  });
});

describe("Start on a plan card", () => {
  it("starts the plan as it is while the card changed no ultracode", () => {
    expect(planUltracodeToSend(plan, [false, true])).toBeUndefined();
  });

  it("sends true / false for the tasks the card changed and nothing for the others", () => {
    expect(planUltracodeToSend(plan, [true, true])).toEqual([{ ultracode: true }, {}]);
    expect(planUltracodeToSend(plan, [false, false])).toEqual([{}, { ultracode: false }]);
  });

  it("sends it off for a task on a computer that can't run it", () => {
    expect(planUltracodeToSend(plan, [false, true], (machine) => machine === "m2")).toEqual([{}, { ultracode: false }]);
    expect(planUltracodeToSend(plan, [true, true], (machine) => machine === "m1")).toBeUndefined();
  });
});

describe("automatic computer placement edits", () => {
  it("normalizes empty and auto machine values consistently", () => {
    expect(isAutoMachineValue("")).toBe(true);
    expect(isAutoMachineValue("  ")).toBe(true);
    expect(isAutoMachineValue("auto")).toBe(true);
    expect(isAutoMachineValue("AUTO")).toBe(true);
    expect(isAutoMachineValue("m1")).toBe(false);

    const autoPlan: TaskPlan = {
      ...plan,
      tasks: [
        { title: "Auto task", prompt: "Run anywhere", machine: "", cwd: "/work/app" },
        { title: "Sentinel task", prompt: "Run anywhere", machine: "auto", cwd: "/work/app" },
      ],
    };
    const edits = planEditsOf(autoPlan);
    expect(edits.map((e) => e.machine)).toEqual(["", ""]);
    expect(planEditsToSend(autoPlan, edits).map((e) => e.machine)).toEqual(["", ""]);
  });

  it("emits machine='auto' when clearing an explicitly assigned computer back to auto", () => {
    const before = planEditsOf(plan);
    const edits = planEditsOf(plan);
    edits[0] = { ...edits[0], machine: "" };
    expect(planEditsChanged(before, edits)).toBe(true);
    const sent = planEditsToSend(plan, edits);
    expect(sent[0].machine).toBe(AUTO_MACHINE);
    expect(sent[1].machine).toBe("m2");
  });

  it("sends an explicit machine when overriding an originally auto-placed task", () => {
    const autoPlan: TaskPlan = {
      ...plan,
      tasks: [{ title: "Auto task", prompt: "Run anywhere", machine: "", cwd: "/work/app" }],
    };
    const edits = planEditsOf(autoPlan);
    edits[0] = { ...edits[0], machine: "m2" };
    expect(planEditsToSend(autoPlan, edits)[0].machine).toBe("m2");
  });

  it("returns to the original explicit computer cleanly after a temporary automatic choice", () => {
    const before = planEditsOf(plan);
    const edits = planEditsOf(plan);
    edits[0] = { ...edits[0], machine: "" };
    expect(planEditsToSend(plan, edits)[0].machine).toBe(AUTO_MACHINE);
    edits[0] = { ...edits[0], machine: "m1" };
    expect(planEditsChanged(before, edits)).toBe(false);
    expect(planEditsToSend(plan, edits)[0].machine).toBe("m1");
  });

  it("does not falsely block ultracode when switching from a blocked computer back to auto", () => {
    const old = (machine: string) => machine === "m2";
    const edits = planEditsOf(plan);
    edits[1] = { ...edits[1], machine: "" }; // was m2 with ultracode: true
    const sent = planEditsToSend(plan, edits, old);
    expect(sent[1].machine).toBe(AUTO_MACHINE);
    expect(sent[1]).not.toHaveProperty("ultracode");
  });
});
