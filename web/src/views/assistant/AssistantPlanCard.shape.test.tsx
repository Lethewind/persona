// @vitest-environment jsdom
// Persona's plan card has the shape every card that waits on the owner has (#23693, DESIGN_SYSTEM 4.8): what it is,
// the one question it asks, a row per task that says where it runs, and a footer whose last action is the one it asks for.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { PlanTask, TaskPlan } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { getState } from "../../lib/store";

const startPlan = vi.fn(async (..._args: unknown[]): Promise<TaskPlan | undefined> => undefined);
const dismissPlan = vi.fn(async (..._args: unknown[]) => {});

vi.mock("../../lib/feed-actions", async (orig) => ({
  ...(await orig<typeof import("../../lib/feed-actions")>()),
  startPlan: (...args: unknown[]) => startPlan(...args),
  dismissPlan: (...args: unknown[]) => dismissPlan(...args),
}));

const { PlanCard } = await import("./Tasks");
beforeAll(() => loadPages(), 60_000);
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root;
let host: HTMLDivElement;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const task = (title: string, machine: string): PlanTask => ({ title, prompt: title, machine, cwd: "/code/app" });
const plan = (...tasks: PlanTask[]): TaskPlan => ({ id: "plan-shape", state: "open", conversation: "conv-1", tasks });
const show = async (p: TaskPlan) => {
  await act(async () => { root.render(<PlanCard plan={p} />); });
  await flush();
};
const rows = () => [...host.querySelectorAll<HTMLElement>("[data-plan-task]")];
const footer = () => [...host.querySelectorAll<HTMLButtonElement>("[data-plan-actions] button")];

beforeEach(() => {
  startPlan.mockReset();
  dismissPlan.mockReset();
  Object.assign(getState(), { machines: [{ id: "box", name: "Box" }, { id: "studio", name: "Studio" }], features: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("Persona's plan card", () => {
  it("says what it is and asks one question, by the number of tasks (#23693)", async () => {
    await show(plan(task("Tidy the notes", "box")));
    expect(host.textContent).toContain(t("assistant-tasks.plan_card_kicker"));
    expect(host.textContent).toContain(t("assistant-tasks.plan_question", { count: 1 }));

    await show(plan(task("Tidy the notes", "box"), task("Sort the photos", "studio")));
    expect(host.textContent).toContain(t("assistant-tasks.plan_question", { count: 2 }));
    expect(t("assistant-tasks.plan_question", { count: 2 })).not.toBe(t("assistant-tasks.plan_question", { count: 1 }));
  });

  it("draws a task as a row that says which computer it runs on (#23693)", async () => {
    await show(plan(task("Tidy the notes", "box"), task("Sort the photos", "studio")));
    expect(rows()).toHaveLength(2);
    expect(rows()[0]!.textContent).toContain("Tidy the notes");
    expect(rows()[0]!.textContent).toContain("Box");
    expect(rows()[1]!.textContent).toContain("Studio");
    // a filled row, as the decision card's options are, not a block cut off by a rule
    for (const row of rows()) {
      expect(row.className).toContain("bg-inset");
      expect(row.className).not.toContain("border-t");
    }
  });

  it("puts the way out first and what it asks for last (#23693)", async () => {
    await show(plan(task("Tidy the notes", "box"), task("Sort the photos", "studio")));
    expect(footer().map((b) => b.textContent)).toEqual([
      t("assistant-tasks.plan_dismiss"),
      t("assistant-tasks.plan_edit"),
      t("assistant-tasks.plan_start_n", { count: 2 }),
    ]);
    const primary = footer().at(-1)!;
    expect(primary.dataset.testid).toBe("plan-primary");

    await act(async () => { primary.click(); });
    await flush();
    expect(startPlan).toHaveBeenCalledTimes(1);
    expect(dismissPlan).not.toHaveBeenCalled();
  });

  it("shows the lazy Second Opinion entry point only when module.second-opinion is enabled", async () => {
    await show(plan(task("Tidy the notes", "box")));
    expect(host.querySelector("[data-plan-second-opinion]")).toBeNull();

    Object.assign(getState(), { features: ["module.second-opinion"] });
    await show(plan(task("Tidy the notes", "box")));
    expect(host.querySelector("[data-plan-second-opinion]")).not.toBeNull();
    expect(footer().map((b) => b.textContent)).toEqual([
      t("assistant-tasks.plan_dismiss"),
      t("assistant-tasks.plan_edit"),
      t("assistant-tasks.plan_start"),
    ]);
  });

  it("shows a read-only stage summary for planned pipelines without the single/pipeline radio (#35771)", async () => {
    Object.assign(getState(), { assistant: { manager: "assistant", collaboration_roles: true, conversations: [] } });
    const single = task("Fix typo", "box");
    const piped: PlanTask = {
      ...task("Ship feature", "studio"),
      role_pipeline: {
        enabled: true,
        stages: [
          { id: "investigate", kind: "investigate", role: "@codeinsight", contract: { artifact: true } },
          { id: "implement", kind: "implement", role: "@dev", contract: { commit: true } },
          { id: "review", kind: "review", role: "@review", contract: { commit: true, verdict: true } },
        ],
      },
    };
    await show(plan(single, piped));
    expect(host.querySelector("[data-plan-pipeline-choice]")).toBeNull();
    expect(host.querySelector('[role="radiogroup"]')).toBeNull();
    expect(rows()[0]!.querySelector("[data-plan-pipeline-summary]")).toBeNull();
    expect(rows()[1]!.querySelector("[data-plan-pipeline-summary]")?.textContent).toBe(
      [t("role-pipeline.kind_investigate"), t("role-pipeline.kind_implement"), t("role-pipeline.kind_review")].join(" › "),
    );
    await act(async () => { footer().at(-1)!.click(); });
    await flush();
    expect(startPlan).toHaveBeenCalledTimes(1);
    expect(startPlan.mock.calls[0]?.[2]).toBeUndefined();
  });
});
