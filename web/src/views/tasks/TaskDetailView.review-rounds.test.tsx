// @vitest-environment jsdom
// Regression tests for #32831: Task Detail Overview must not treat wire conversation
// TodoRound[] groups as Estimate & review rounds, must surface expected duration inline
// in tabbed Overview without duplication, and must render real supervision reviews cleanly.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { formatDate, t } from "../../i18n";
import {
  clearTaskCache,
  taskID,
  taskManagerID,
  type TaskDetailsResponse,
  type TodoRound,
} from "../../features/tasks";
import { settleRosterDefault } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";
import { applyCompleteSessions } from "../../lib/store";
import { reviewVerdictLabel } from "../../lib/supervision-more";
import { TaskDetailView } from "./TaskDetailView";
import {
  deriveTaskReviewRounds,
  formatReviewRoundMeta,
  isLegacyTaskRound,
  taskExpectedMinutes,
} from "./task-review-rounds";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const AT_START = "2026-12-15T10:00:00Z";
const AT_REVIEW_1 = "2026-12-15T10:20:00Z";
const AT_REVIEW_2 = "2026-12-15T10:45:00Z";

const WIRE_TODO_ROUNDS: TodoRound[] = [
  {
    id: "round_wire_1",
    kind: "start",
    at: AT_START,
    entries: [
      {
        id: "entry_1",
        type: "run_started",
        at: AT_START,
        actor: { kind: "persona" },
        text: "Started working on the task",
      },
    ],
  },
];

const roster = {
  default: "assistant",
  managers: [{ id: "assistant", name: "Home", online: true, tasks_contracts_v1: true }],
};

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  clearTaskCache();
  settleRosterDefault();
  setRoster(roster);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setRoster(null);
  clearTaskCache();
  vi.unstubAllGlobals();
});

function makeDetail(over: {
  task?: Partial<TaskDetailsResponse["task"]>;
  criteria?: TaskDetailsResponse["criteria"];
  rounds?: TaskDetailsResponse["rounds"];
} = {}): TaskDetailsResponse {
  return {
    task: {
      id: taskID("todo_32831"),
      manager: taskManagerID("assistant"),
      title: "Fix Task Detail review rounds",
      notes: "Ensure Overview separates conversation timeline rounds from supervision reviews.",
      phase: "working",
      created_at: AT_START,
      updated_at: AT_START,
      done_at: null,
      quiet: false,
      agents: [],
      ...over.task,
    } as TaskDetailsResponse["task"],
    criteria: over.criteria ?? [],
    rounds: over.rounds ?? [],
    decisions: [],
    links: [],
    gates: [],
    handoffs: [],
  };
}

async function renderDetail(detail: TaskDetailsResponse, tabbed: boolean) {
  applyCompleteSessions([], [], {
    assistant: { manager: "assistant", machine_id: "m1", conversations: [], task_detail_tabs: tabbed },
  });
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: string) => {
      const url = new URL(input, location.origin);
      if (url.pathname === "/api/v1/managers") return Response.json(roster);
      if (url.pathname === `/api/v1/tasks/${detail.task.id}`) return Response.json(detail);
      if (url.pathname === `/api/v1/tasks/${detail.task.id}/timeline`) {
        return Response.json({ id: detail.task.id, manager: "assistant", events: [] });
      }
      return Response.json({});
    }),
  );
  act(() => root.render(<TaskDetailView taskId={detail.task.id} manager="assistant" canWrite />));
  await flush();
}

describe("task-review-rounds helpers", () => {
  it("rejects wire TodoRound entries and accepts legacy TaskRound records", () => {
    expect(isLegacyTaskRound(WIRE_TODO_ROUNDS[0])).toBe(false);
    expect(isLegacyTaskRound({ id: "r2", kind: "background", at: AT_START, entries: [] })).toBe(false);
    expect(isLegacyTaskRound({ id: "r3", kind: "start", at: AT_START } as unknown as TodoRound)).toBe(false);
    expect(isLegacyTaskRound({ round: 1, estimate_minutes: 45, verdict: "in_progress", summary: "Initial pass" })).toBe(true);
    expect(isLegacyTaskRound({ round: 2, note: "Follow-up check" })).toBe(true);
  });

  it("derives expected duration from brief.expect_minutes_now, brief.expect_minutes, then supervision.expect_minutes", () => {
    expect(taskExpectedMinutes({ brief: { expect_minutes: 30, expect_minutes_now: 45 }, supervision: { supervisor: "c1", expect_minutes: 20 } })).toBe(45);
    expect(taskExpectedMinutes({ brief: { expect_minutes: 30 }, supervision: { supervisor: "c1", expect_minutes: 20 } })).toBe(30);
    expect(taskExpectedMinutes({ brief: null, supervision: { supervisor: "c1", expect_minutes: 20 } })).toBe(20);
    expect(taskExpectedMinutes({ brief: { expect_minutes: 0 }, supervision: null })).toBe(0);
  });

  it("joins review round duration and date without leaving an orphan leading dot", () => {
    expect(formatReviewRoundMeta({ key: "k1", round: 1, verdictTone: "muted", at: AT_REVIEW_1 })).toBe(formatDate(AT_REVIEW_1));
    expect(formatReviewRoundMeta({ key: "k2", round: 1, verdictTone: "green", actualMinutes: 18, at: AT_REVIEW_2 })).toBe(
      `${t("assistant-tasks.time_minutes", { count: 18 })} · ${formatDate(AT_REVIEW_2)}`,
    );
    expect(formatReviewRoundMeta({ key: "k3", round: 1, verdictTone: "muted", estimateMinutes: 45 })).toBe(
      t("tasks-core.brief_expect_minutes", { minutes: 45 }),
    );
    expect(formatReviewRoundMeta({ key: "k4", round: 1, verdictTone: "muted" })).toBe("");
  });

  it("attaches brief.log completion durations or brief.actual_minutes fallback to supervision reviews", () => {
    const withLog = deriveTaskReviewRounds(
      {
        brief: {
          expect_minutes: 30,
          actual_minutes: 10,
          log: [
            { at: AT_REVIEW_1, kind: "completion", actual_minutes: 15 },
            { at: AT_REVIEW_2, kind: "completion", actual_minutes: 10 },
          ],
        },
        supervision: {
          supervisor: "conv_1",
          reviews: [
            { at: AT_REVIEW_1, verdict: "rework", round: 1, reason: "Add dark mode check" },
            { at: AT_REVIEW_2, verdict: "accepted", round: 2, note: "Verified in both themes" },
          ],
        },
      },
      WIRE_TODO_ROUNDS,
    );
    expect(withLog.map((r) => ({ round: r.round, actualMinutes: r.actualMinutes, verdictTone: r.verdictTone, note: r.note }))).toEqual([
      { round: 1, actualMinutes: 15, verdictTone: "orange", note: "Add dark mode check" },
      { round: 2, actualMinutes: 10, verdictTone: "green", note: "Verified in both themes" },
    ]);

    const withFallback = deriveTaskReviewRounds(
      {
        brief: { expect_minutes: 30, actual_minutes: 22 },
        supervision: {
          supervisor: "conv_1",
          reviews: [
            { at: AT_REVIEW_1, verdict: "rework", round: 1, reason: "Needs screenshot" },
            { at: AT_REVIEW_2, verdict: "accepted", round: 2, note: "Looks good" },
          ],
        },
      },
      WIRE_TODO_ROUNDS,
    );
    expect(withFallback[0].actualMinutes).toBeUndefined();
    expect(withFallback[1].actualMinutes).toBe(22);

    // Single completion event recorded only on round 2 must not be misattributed to round 1.
    const withRound2Only = deriveTaskReviewRounds(
      {
        brief: {
          expect_minutes: 30,
          actual_minutes: 24,
          log: [
            { at: AT_REVIEW_1, kind: "scope", expect_minutes: 30 },
            { at: AT_REVIEW_2, kind: "completion", actual_minutes: 24 },
          ],
        },
        supervision: {
          supervisor: "conv_1",
          reviews: [
            { at: AT_REVIEW_1, verdict: "rework", round: 1, reason: "Needs dark check" },
            { at: AT_REVIEW_2, verdict: "accepted", round: 2, note: "Verified" },
          ],
        },
      },
      WIRE_TODO_ROUNDS,
    );
    expect(withRound2Only[0].actualMinutes).toBeUndefined();
    expect(withRound2Only[1].actualMinutes).toBe(24);
  });
});

describe("TaskDetailView review rounds and inline expected duration", () => {
  it("omits the empty review-rounds disclosure for wire TodoRound[] and shows expected time inline once in tabbed Overview", async () => {
    await renderDetail(
      makeDetail({
        task: {
          brief: {
            goal: "Verify wire TodoRound isolation",
            expect_minutes: 30,
          },
          supervision: {
            supervisor: "conv_1",
            round: 1,
            expect_minutes: 30,
          },
        },
        criteria: [{ criterion: "No empty review-rounds card", state: "unchecked" }],
        rounds: WIRE_TODO_ROUNDS,
      }),
      true,
    );

    expect(host.querySelector('[data-testid="task-review-rounds"]')).toBeNull();
    expect(host.textContent).not.toContain(t("tasks-core.brief_rounds", { count: 1 }));
    expect(host.textContent).not.toMatch(/^\s*·/m);

    const expects = host.querySelectorAll('[data-testid="task-brief-expect"]');
    expect(expects).toHaveLength(1);
    expect(expects[0].textContent).toBe(`${t("tasks-core.brief_expect")}: ${t("tasks-core.brief_expect_minutes", { minutes: 30 })}`);
  });

  it("places inline expected duration cleanly when tabbed Overview has no criteria", async () => {
    await renderDetail(
      makeDetail({
        task: {
          brief: {
            goal: "Deliver clean overview header fallback",
            expect_minutes: 25,
          },
        },
        criteria: [],
        rounds: WIRE_TODO_ROUNDS,
      }),
      true,
    );

    expect(host.querySelector('[data-testid="task-review-rounds"]')).toBeNull();
    const expects = host.querySelectorAll('[data-testid="task-brief-expect"]');
    expect(expects).toHaveLength(1);
    expect(expects[0].textContent).toBe(`${t("tasks-core.brief_expect")}: ${t("tasks-core.brief_expect_minutes", { minutes: 25 })}`);
  });

  it("places inline expected duration cleanly when tabbed Overview has neither criteria nor non-redundant goal", async () => {
    await renderDetail(
      makeDetail({
        task: {
          brief: {
            goal: "Fix Task Detail review rounds",
            expect_minutes: 15,
          },
        },
        criteria: [],
        rounds: WIRE_TODO_ROUNDS,
      }),
      true,
    );
    expect(host.querySelector('[data-testid="task-review-rounds"]')).toBeNull();
    const expectsNoGoal = host.querySelectorAll('[data-testid="task-brief-expect"]');
    expect(expectsNoGoal).toHaveLength(1);
    expect(expectsNoGoal[0].textContent).toBe(`${t("tasks-core.brief_expect")}: ${t("tasks-core.brief_expect_minutes", { minutes: 15 })}`);
  });

  it("renders real supervision reviews with localized verdicts, notes, and clean dot-joined metadata", async () => {
    await renderDetail(
      makeDetail({
        task: {
          brief: {
            goal: "Ship clean review round breakdown",
            expect_minutes: 30,
            actual_minutes: 24,
          },
          supervision: {
            supervisor: "conv_1",
            round: 2,
            state: "accepted",
            reviews: [
              {
                at: AT_REVIEW_1,
                verdict: "rework",
                round: 1,
                reason: "Dark mode contrast needs verification.",
              },
              {
                at: AT_REVIEW_2,
                verdict: "accepted",
                round: 2,
                note: "Both light and dark screenshots verified.",
              },
            ],
          },
        },
        criteria: [{ criterion: "Light and dark screenshots verified", state: "met" }],
        rounds: WIRE_TODO_ROUNDS,
      }),
      true,
    );

    const disclosure = host.querySelector<HTMLElement>('[data-testid="task-review-rounds"]');
    expect(disclosure).not.toBeNull();
    const toggle = disclosure!.querySelector<HTMLButtonElement>("button[aria-expanded]")!;
    expect(toggle.textContent).toContain(t("tasks-core.brief_rounds", { count: 2 }));

    act(() => toggle.click());

    const verdicts = [...disclosure!.querySelectorAll<HTMLElement>('[data-testid="task-review-verdict"]')];
    expect(verdicts).toHaveLength(2);
    expect(verdicts[0].textContent).toBe(t("tasks-core.round_verdict_rework"));
    expect(verdicts[0].textContent).not.toContain(t("tasks-core.round_label", { round: 1 }));
    expect(verdicts[0].getAttribute("data-tone")).toBe("orange");
    expect(verdicts[1].textContent).toBe(reviewVerdictLabel("accepted", 2));
    expect(verdicts[1].getAttribute("data-tone")).toBe("green");

    // Never leak raw enum values into rendered text.
    expect(disclosure!.textContent).not.toContain("rework");
    expect(disclosure!.textContent).not.toContain("accepted");

    const metas = [...disclosure!.querySelectorAll<HTMLElement>('[data-testid="task-review-meta"]')];
    expect(metas).toHaveLength(2);
    expect(metas[0].textContent).toBe(formatDate(AT_REVIEW_1));
    expect(metas[0].textContent!.startsWith("·")).toBe(false);
    expect(metas[1].textContent).toBe(`${t("assistant-tasks.time_minutes", { count: 24 })} · ${formatDate(AT_REVIEW_2)}`);

    expect(disclosure!.textContent).toContain("Dark mode contrast needs verification.");
    expect(disclosure!.textContent).toContain("Both light and dark screenshots verified.");
  });

  it("keeps compatibility with legacy TaskRound fixtures without mislabeling in_progress or unknown states as review", async () => {
    await renderDetail(
      makeDetail({
        task: {
          brief: { expect_minutes: 45 },
        },
        rounds: [
          { round: 1, estimate_minutes: 45, verdict: "in_progress", summary: "Initial pass" },
          { round: 2, verdict: "draft_custom", note: "Unrecognized legacy status" },
        ],
      }),
      false,
    );

    const expects = host.querySelectorAll('[data-testid="task-brief-expect"]');
    expect(expects).toHaveLength(1);

    const disclosure = host.querySelector<HTMLElement>('[data-testid="task-review-rounds"]');
    expect(disclosure).not.toBeNull();
    act(() => disclosure!.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());

    const verdicts = [...disclosure!.querySelectorAll<HTMLElement>('[data-testid="task-review-verdict"]')];
    expect(verdicts).toHaveLength(1);
    expect(verdicts[0].textContent).toBe(t("tasks-core.phase_working"));
    expect(verdicts[0].getAttribute("data-tone")).toBe("muted");
    expect(disclosure!.textContent).not.toContain(t("assistant-tasks.review_line"));
    expect(disclosure!.querySelector('[data-testid="task-review-meta"]')?.textContent).toBe(t("tasks-core.brief_expect_minutes", { minutes: 45 }));
    expect(disclosure!.textContent).toContain("Initial pass");
    expect(disclosure!.textContent).toContain("Unrecognized legacy status");
    expect(disclosure!.textContent).not.toContain("in_progress");
    expect(disclosure!.textContent).not.toContain("draft_custom");
  });
});
