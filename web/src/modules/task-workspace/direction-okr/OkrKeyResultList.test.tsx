// @vitest-environment jsdom
// Judgment-first key result board (#42208, PR 甲): full objective, status judgments with gap/next,
// and expansion with acceptance/reason/evidence/verification. Cycles without key_results keep the
// legacy metric-first rendering.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import enTaskWorkspace from "../locales/en/task-workspace.json";
import { DirectionOkrSection } from "./DirectionOkrSection";
import type { OkrBoard, OkrKeyResult } from "../api";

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
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const NOW_ISO = "2026-12-28T10:00:00.000Z";

const KEY_RESULTS: OkrKeyResult[] = [
  {
    id: "kr-1",
    title: "Core keeps only conversation, tasks, approval and history",
    status: "partial",
    acceptance: "Turn off every optional feature on an isolated hub and finish a conversation, dispatch and approval.",
    reason: "All five switches passed on the isolated hub; real-model and phone checks remain pending.",
    gap: "Real runtimes and phone cards were not exercised.",
    next: "Move the remaining hub rules out and re-verify after the stable release.",
    evidence: [
      { title: "Isolated run log", url: "https://example.com/okr/run" },
      { title: "Task page", url: "/todos/todo_example" },
    ],
    verified_commit: "0123456789ab",
    verified_at: NOW_ISO,
    metric_ids: ["m_speed"],
  },
  {
    id: "kr-2",
    title: "Each capability has one implementation and upgrades switch automatically",
    status: "not_met",
    acceptance: "Upgrade from the previous stable release without manual installs.",
    reason: "Automatic switch happened only in test and development builds.",
    gap: "No stable user has switched yet and old built-ins remain.",
    next: "Finish the recording package fix, then wait for the next stable release.",
  },
  {
    id: "kr-3",
    title: "A broken plugin rolls back within a minute",
    status: "met",
    acceptance: "Install a deliberately broken version and confirm the previous version serves traffic.",
    reason: "Start-up and health-check failures roll back on the isolated hub.",
  },
  {
    id: "kr-4",
    title: "Core does not name a specific plugin",
    status: "paused",
    acceptance: "Add a plugin without touching server/internal and remove one built-in plugin.",
    reason: "A new plugin loaded without core changes; dedicated recording code remains.",
    gap: "Ten recording-only files remain in the host root.",
  },
  {
    id: "kr-5",
    title: "The plugin version is no worse than the built-in one",
    status: "met",
    acceptance: "Walk transcription, restart and speaker separation with real audio.",
    reason: "The recording path passed on real audio.",
  },
];

function boardWithKeyResults(): OkrBoard {
  return {
    direction_id: "dir_okr",
    tenure_id: "tenure_1",
    controls: {
      ui_visible: true,
      target_accepted: true,
      collection_authorized: true,
      alerts_subscribed: true,
    },
    controls_revision: 1,
    cycle: {
      cycle: {
        id: "cycle_kr",
        direction_id: "dir_okr",
        tenure_id: "tenure_1",
        title: "Plugin decoupling objective",
        objective:
          "The core keeps only conversation, tasks, approval and history; every other capability can be installed, upgraded and disabled independently without breaking the core.",
        phase: "tracking",
        period_start: "2026-12-20T00:00:00Z",
        period_end: "2027-01-05T00:00:00Z",
        status: "active",
        revision: 2,
      },
      key_results: KEY_RESULTS,
      metrics: [
        {
          id: "m_speed",
          direction_id: "dir_okr",
          title: "Dispatch latency",
          unit: "ms",
          direction: "lower_is_better",
          baseline: 120,
          target: 80,
          definition_version: "v1",
        },
        {
          id: "m_other",
          direction_id: "dir_okr",
          title: "Other number",
          unit: "count",
          direction: "higher_is_better",
          definition_version: "v1",
        },
      ],
      revision: 2,
      updated_at: NOW_ISO,
    },
    metrics: [
      {
        metric: {
          id: "m_speed",
          direction_id: "dir_okr",
          title: "Dispatch latency",
          unit: "ms",
          direction: "lower_is_better",
          baseline: 120,
          target: 80,
          definition_version: "v1",
        },
        series: [],
      },
      {
        metric: {
          id: "m_other",
          direction_id: "dir_okr",
          title: "Other number",
          unit: "count",
          direction: "higher_is_better",
          definition_version: "v1",
        },
        series: [],
      },
    ],
  };
}

describe("DirectionOkrSection key-result layout", () => {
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

  function mockBoard(board: OkrBoard) {
    vi.spyOn(globalThis, "fetch").mockImplementation((input) => {
      const url = String(input);
      if (url.includes("/okr/directions/")) return json(board);
      return json({}, 404);
    });
  }

  async function render(board: OkrBoard) {
    mockBoard(board);
    await act(async () => {
      root.render(
        <DirectionOkrSection
          directionId={board.direction_id}
          manager="assistant"
          owner="owner-1"
          canWrite
          refreshTick={0}
        />,
      );
    });
    await flush();
  }

  it("shows the full objective, every judgment label, gap and next action without expansion", async () => {
    await render(boardWithKeyResults());

    const title = host.querySelector('[data-testid="tw-okr-cycle-title"]');
    expect(title?.textContent).toBe("Plugin decoupling objective");
    const objective = host.querySelector('[data-testid="tw-okr-cycle-objective"]');
    expect(objective?.textContent).toContain("installed, upgraded and disabled independently");
    // New layout wraps instead of truncating the objective.
    expect(objective?.className).not.toContain("truncate");
    expect(title?.className).not.toContain("truncate");

    for (const [id, label] of [
      ["kr-1", "Partial"],
      ["kr-2", "Not met"],
      ["kr-3", "Met"],
      ["kr-4", "Paused"],
      ["kr-5", "Met"],
    ] as const) {
      const row = host.querySelector(`[data-testid="tw-okr-kr-${id}"]`);
      expect(row, `row ${id}`).toBeTruthy();
      expect(row?.textContent).toContain(label);
      // Status is encoded both as text and data-status, not color alone.
      expect(row?.getAttribute("data-status")).toBeTruthy();
    }

    expect(host.querySelector('[data-testid="tw-okr-kr-gap-kr-1"]')?.textContent).toContain(
      "Real runtimes and phone cards were not exercised.",
    );
    expect(host.querySelector('[data-testid="tw-okr-kr-next-kr-1"]')?.textContent).toContain(
      "Move the remaining hub rules out",
    );

    // The judgment layout has no target-completion percentage or progress bar.
    expect(host.querySelector('[data-testid="tw-okr-ratios"]')).toBeNull();
    expect(host.querySelector('[role="progressbar"]')).toBeNull();
  });

  it("expands acceptance, reason, evidence links and verification for one key result", async () => {
    await render(boardWithKeyResults());

    const detail = host.querySelector('[data-testid="tw-okr-kr-detail-kr-1"]');
    expect(detail).toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-1"]')!.click();
    });
    await flush();

    const expanded = host.querySelector('[data-testid="tw-okr-kr-detail-kr-1"]');
    expect(expanded).toBeTruthy();
    expect(expanded?.textContent).toContain("Turn off every optional feature");
    expect(expanded?.textContent).toContain("All five switches passed");
    expect(expanded?.textContent).toContain("0123456789ab");
    const links = expanded?.querySelectorAll("a[href]") ?? [];
    const hrefs = [...links].map((a) => a.getAttribute("href"));
    expect(hrefs).toContain("https://example.com/okr/run");
    expect(hrefs).toContain("/todos/todo_example");

    // Linked supporting number renders in corroborating mode without completion % or bar.
    expect(host.querySelector('[data-testid="tw-okr-ratios"]')).toBeNull();
    expect(host.querySelector('[role="progressbar"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-current-value"]')).toBeTruthy();

    // Unverified result states so explicitly.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="tw-okr-kr-toggle-kr-2"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="tw-okr-kr-detail-kr-2"]')?.textContent).toContain(
      "Not verified yet",
    );
  });

  it("keeps unlinked metrics under a collapsed Other numbers section", async () => {
    await render(boardWithKeyResults());

    const toggle = host.querySelector('[data-testid="tw-okr-other-numbers-toggle"]');
    expect(toggle).toBeTruthy();
    expect(host.textContent).toContain("Other numbers");
    // Collapsed by default: the unlinked metric card is not mounted.
    expect(host.querySelector('[data-testid="tw-okr-current-value"]')).toBeNull();

    await act(async () => {
      (toggle as HTMLButtonElement).click();
    });
    await flush();

    // Both linked (kr-1) and other metric cards mount once their sections open; no completion bar.
    expect(host.querySelectorAll('[data-testid="tw-okr-current-value"]').length).toBeGreaterThan(0);
    expect(host.querySelector('[data-testid="tw-okr-ratios"]')).toBeNull();
    expect(host.querySelector('[role="progressbar"]')).toBeNull();
  });

  it("keeps the metric-first board readable without target progress or attribution", async () => {
    const board = boardWithKeyResults();
    board.cycle!.key_results = undefined;
    await render(board);

    expect(host.querySelector('[data-testid="tw-okr-kr-list"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-current-value"]')).toBeTruthy();
    expect(host.querySelector('[data-testid="tw-okr-ratios"]')).toBeNull();
    expect(host.querySelector('[role="progressbar"]')).toBeNull();
    expect(host.querySelector('[data-testid="tw-okr-attribution"]')).toBeNull();
  });
});
