// @vitest-environment jsdom
// Direction OKR board tests: read-only judgment-first layout, empty/hidden states and placement.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import zhTaskWorkspace from "../locales/zh-Hans/task-workspace.json";
import jaTaskWorkspace from "../locales/ja/task-workspace.json";
import { TaskWorkspaceCanvas } from "../TaskWorkspaceCanvas";
import type { OkrBoard } from "../api";
import { DirectionOkrSection } from "./DirectionOkrSection";
import { DirectionOkrSlot } from "./DirectionOkrSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function json(body: unknown, status = 200) {
  return Promise.resolve(
    new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    }),
  );
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const NOW_ISO = new Date().toISOString();

const SCENARIO_A_BOARD: OkrBoard = {
  direction_id: "dir_refactor",
  tenure_id: "tenure_1",
  controls: {
    ui_visible: true,
    target_accepted: true,
    collection_authorized: true,
    alerts_subscribed: true,
  },
  controls_revision: 3,
  cycle: {
    cycle: {
      id: "cycle_f6",
      direction_id: "dir_refactor",
      tenure_id: "tenure_1",
      title: "Wave F6 · Core Slimming",
      objective: "Extract business logic from root packages into domain slices",
      phase: "tracking",
      period_start: "2026-11-01T00:00:00Z",
      period_end: "2026-12-31T00:00:00Z",
      status: "active",
      revision: 2,
    },
    metrics: [
      {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
    ],
    revision: 2,
    updated_at: NOW_ISO,
  },
  metrics: [
    {
      metric: {
        id: "m_loc",
        direction_id: "dir_refactor",
        title: "Production LOC",
        unit: "LOC",
        direction: "lower_is_better",
        baseline: 48200,
        target: 26500,
        definition_version: "v1",
      },
      primary_series_id: "s_main",
      series: [
        {
          series: {
            id: "s_main",
            metric_id: "m_loc",
            env_fingerprint: "ci-linux-amd64",
            role: "primary",
            baseline_observation_id: "obs_0",
          },
          baseline: 48200,
          current: 29400,
          net_change: -18800,
          change_rate: -0.39,
          measurement_trust: "trusted",
          target_status: "not_achieved",
          baseline_observation_id: "obs_0",
          current_observation_id: "obs_3",
          last_measured_at: NOW_ISO,
          freshness_state: "fresh",
          collection_state: "active",
          recent_entries: [
            {
              id: "e1",
              from_obs_id: "obs_0",
              to_obs_id: "obs_1",
              delta: -12000,
              to_measured_at: NOW_ISO,
            },
            {
              id: "e2",
              from_obs_id: "obs_1",
              to_obs_id: "obs_2",
              delta: 2300,
              to_measured_at: NOW_ISO,
            },
            {
              id: "e3",
              from_obs_id: "obs_2",
              to_obs_id: "obs_3",
              delta: -9100,
              to_measured_at: NOW_ISO,
            },
          ],
          updated_at: NOW_ISO,
        },
      ],
    },
  ],
};

describe("DirectionOkrSection", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeAll(async () => {
    await initI18n("en", {
      en: async () => ({
        default: Object.fromEntries(
          Object.entries(enTaskWorkspace).map(([k, v]) => [`task-workspace.${k}`, v]),
        ),
        fallbacks: {},
      }),
    });
  });

  beforeEach(() => {
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => {
      root.unmount();
    });
    host.remove();
    vi.restoreAllMocks();
  });

  it("renders a restrained one-line empty state when no cycle exists and degrades silently on 503", async () => {
    const emptyBoard: OkrBoard = {
      direction_id: "dir_empty",
      tenure_id: "tenure_1",
      controls: { ui_visible: true, target_accepted: false, collection_authorized: false, alerts_subscribed: false },
      controls_revision: 0,
      metrics: [],
    };

    let mode: "empty" | "unavailable" = "empty";
    const calls: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      calls.push(url);
      if (mode === "unavailable") {
        return json({ code: "storage_unavailable", message: "Records disabled" }, 503);
      }
      return json(emptyBoard);
    });

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-empty-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();
    // The read-only empty state offers no write controls.
    expect(host.querySelector('[data-testid="tw-okr-controls-trigger"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-unmute-btn"]')).toBeNull();
    expect(calls.every((url) => url.includes("/okr/directions/dir_empty"))).toBe(true);

    // 503 storage_unavailable degrades completely silently (null render)
    mode = "unavailable";
    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_empty" owner="o1" canWrite refreshTick={1} />);
    });
    await flush();
    expect(host.innerHTML).toBe("");
  });

  it("places OKR section strictly below urgent write conflicts & pending decisions and above active tasks", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/directions/dir_refactor")) return json(SCENARIO_A_BOARD);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <TaskWorkspaceCanvas
          manager="assistant"
          owner="o1"
          canWrite
          loading={false}
          board={{
            status_groups: [
              {
                key: "in_progress",
                total_count: 1,
                visible_count: 1,
                entries: [{ todo_id: "t1" as never }],
              },
            ],
            direction_groups: [
              {
                direction_id: "dir_refactor" as never,
                label: "Core Slimming",
                counts: { needs_you: 1, in_progress: 1, pending_review: 0, waiting: 0, done: 2, total: 4 },
                todo_ids: ["t1" as never],
              },
            ],
            project_groups: [],
            pending_decisions: [
              {
                todo_id: "t1" as never,
                ask_id: "ask_1" as never,
                asked_at: NOW_ISO,
                ask: { verdict: "Confirm schema cutover", asked_at: NOW_ISO },
              },
            ],
            counts: {
              needs_you: 1,
              can_wait: 0,
              in_progress: 1,
              pending_review: 0,
              waiting: 0,
              todo: 0,
              someday: 0,
              done: 2,
              cancelled: 0,
              open_total: 1,
            },
            sidebar_tree: {
              directions: [],
              done_total: 2,
              cancelled_total: 0,
            } as never,
          }}
          directionHistory={null}
          onShowDirectionHistory={() => {}}
          activeTab="overview"
          onSelectTab={() => {}}
          directionFilter="dir_refactor"
          directionLabel="Core Slimming"
          onSelectDirection={() => {}}
          scopedTaskIds={new Set(["t1"])}
          scopedConflicts={[
            {
              task_a: "t1",
              task_b: "t2",
              repo_key: "org/repo",
              layer: "static",
              action: "serialize",
            },
          ]}
          conflictsLoading={false}
          conflictsError={null}
          pendingDecisionCount={1}
          mergeTrainCount={0}
          refreshTick={0}
          taskById={new Map()}
          hydratedTitles={{}}
          directionByTask={new Map()}
          directionOptions={[]}
          workspaceTaskOptions={[]}
          resolveTitle={(id) => `Task ${id}`}
          onSelectTask={() => {}}
          onRefresh={() => {}}
          onRefreshConflicts={() => {}}
          onDecisionCountChange={() => {}}
          onMergeTrainCountChange={() => {}}
        />,
      );
    });
    await flush();

    const conflictBanner = host.querySelector('[data-testid="tw-board-conflict-banner"]')!;
    const decisionsSection = host.querySelector('[data-testid="tw-overview-decisions"]')!;
    const okrSection = host.querySelector('[data-testid="tw-okr-section"]')!;
    const tasksSection = host.querySelector('[data-testid="tw-overview-tasks"]')!;

    expect(conflictBanner).not.toBeNull();
    expect(decisionsSection).not.toBeNull();
    expect(okrSection).not.toBeNull();
    expect(tasksSection).not.toBeNull();

    // Verify exact vertical hierarchy: conflicts -> decisions -> OKR -> active tasks
    expect(conflictBanner.compareDocumentPosition(decisionsSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(decisionsSection.compareDocumentPosition(okrSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.compareDocumentPosition(tasksSection) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(okrSection.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("mounts DirectionOkrSlot with placement attribute by default", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      if (String(input).includes("/okr/directions/dir_refactor")) return json(SCENARIO_A_BOARD);
      return json({}, 404);
    });

    await act(async () => {
      root.render(
        <DirectionOkrSlot directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />,
      );
    });
    await flush();

    const section = host.querySelector('[data-testid="tw-okr-section"]');
    expect(section?.getAttribute("data-ui-placement")).toBe("module/task-workspace/direction-okr");
  });

  it("shows only a read-only hidden strip when the direction hides the section", async () => {
    const hiddenBoard: OkrBoard = {
      ...SCENARIO_A_BOARD,
      controls: { ...SCENARIO_A_BOARD.controls, ui_visible: false },
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(() => json(hiddenBoard));

    await act(async () => {
      root.render(<DirectionOkrSection directionId="dir_refactor" owner="o1" canWrite refreshTick={0} />);
    });
    await flush();

    expect(host.querySelector('[data-testid="tw-okr-hidden-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-section"]')).toBeNull();
    // No write control remains on the hidden strip.
    expect(host.querySelector('[data-testid="tw-okr-restore-visible"]')).toBeNull();
  });

  it("keeps en, zh-Hans, and ja task-workspace OKR locale keys in exact parity", () => {
    const enKeys = Object.keys(enTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const zhKeys = Object.keys(zhTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    const jaKeys = Object.keys(jaTaskWorkspace).filter((k) => k.startsWith("okr_")).sort();
    expect(enKeys.length).toBeGreaterThan(30);
    expect(zhKeys).toEqual(enKeys);
    expect(jaKeys).toEqual(enKeys);
  });
});
