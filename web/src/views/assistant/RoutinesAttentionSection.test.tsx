// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { AssistantNotification } from "../../lib/notifications-timeline";
import type { Run } from "../../lib/routines";
import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  SCHEDULES_ATTENTION_DISCUSS_MAIN,
  SCHEDULES_ATTENTION_MARK_HANDLED,
  SCHEDULES_ATTENTION_MARK_SEEN,
  SCHEDULES_ATTENTION_OPEN_CHAT,
  SCHEDULES_ATTENTION_REGION,
  SCHEDULES_ATTENTION_TOGGLE_QUIET,
} from "./routines-attention-placements";

await initI18n("en");

const navigateSpy = vi.hoisted(() => vi.fn());
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  navigate: navigateSpy,
}));

const placementState = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
vi.mock("../../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => placementState.value,
}));

const pinnedAttentionPlacements = (): PublicPlacements => {
  const bucket = {
    scope: "global",
    region_id: SCHEDULES_ATTENTION_REGION,
    entries: [
      { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "pinned", binding: { hosts: ["web"] } },
      { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "pinned", binding: { hosts: ["web"] } },
      { id: SCHEDULES_ATTENTION_MARK_HANDLED, visibility: "pinned", binding: { hosts: ["web"] } },
      { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "pinned", binding: { hosts: ["web"] } },
      { id: SCHEDULES_ATTENTION_TOGGLE_QUIET, visibility: "pinned", binding: { hosts: ["web"] } },
    ],
  } as unknown as UIPlacementBucket;
  return { layout: { baseline: [bucket], overrides: [] }, recommendation: { baseline: [bucket] } } as unknown as PublicPlacements;
};

const { RoutinesAttentionSection } = await import("./RoutinesAttentionSection");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  reset();
  resetManagerChoice();
  placementState.value = pinnedAttentionPlacements();
  navigateSpy.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("RoutinesAttentionSection (#24004)", () => {
  const notifications: AssistantNotification[] = [
    {
      id: "run:r-fail",
      kind: "routine_push",
      title: "Nightly backup failed",
      task_title: "Nightly backup",
      body: "Disk snapshot timed out",
      at: "2026-12-19T08:00:00Z",
      machine_id: "mac",
      session_id: "sess-fail",
      task_id: "t-backup",
      run_id: "r-fail",
      run_status: "failed",
      ack: { state: "unhandled" },
    },
    {
      id: "run:r-handled",
      kind: "routine_push",
      title: "Already handled alert",
      task_title: "Handled check",
      at: "2026-12-19T07:00:00Z",
      run_id: "r-handled",
      ack: { state: "handled" },
    },
  ];

  const runs: Run[] = [
    {
      id: "r-update",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Hourly health patrol",
      due: "2026-12-19T09:00:00Z",
      at: "2026-12-19T09:00:00Z",
      completed_at: "2026-12-19T09:02:00Z",
      status: "ok",
      phase: "succeeded",
      summary: "All 3 queues drained cleanly.",
      machine_id: "mac",
      session_id: "sess-patrol",
    },
    {
      id: "r-running",
      kind: "routine",
      ref_id: "t-patrol",
      title: "In-flight patrol",
      due: "2026-12-19T09:40:00Z",
      at: "2026-12-19T09:40:00Z",
      status: "ok",
      phase: "running",
    },
    {
      id: "r-accepted",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Accepted patrol",
      due: "2026-12-19T09:41:00Z",
      at: "2026-12-19T09:41:00Z",
      status: "ok",
      phase: "accepted",
    },
    {
      id: "r-unconfirmed",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Unconfirmed patrol",
      due: "2026-12-19T09:42:00Z",
      at: "2026-12-19T09:42:00Z",
      status: "ok",
      phase: "unconfirmed",
    },
    {
      id: "r-old",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Earlier patrol",
      due: "2026-12-19T06:00:00Z",
      at: "2026-12-19T06:00:00Z",
      completed_at: "2026-12-19T06:01:00Z",
      status: "ok",
      summary: "Already seen.",
    },
    {
      id: "r-quiet",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Quiet patrol",
      due: "2026-12-19T09:30:00Z",
      at: "2026-12-19T09:30:00Z",
      status: "ok",
      quiet: true,
    },
  ];

  it("excludes accepted/running/unconfirmed runs from Recent updates, never auto-marks seen on render, and handles Discuss + Mark seen", async () => {
    const fetchMock = vi.fn((url: string, init?: RequestInit) => {
      if (url.endsWith("/assistant/notifications/seen") && init?.method === "POST") {
        const body = JSON.parse(String(init.body ?? "{}")) as { observed_at: string };
        return Promise.resolve(new Response(JSON.stringify({
          background_seen: { routines_seen_at: body.observed_at },
        }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    });
    vi.stubGlobal("fetch", fetchMock);
    const onChanged = vi.fn();
    chooseManager("mgr-a");
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
    getState().assistant = {
      manager: "mgr-a",
      machine_id: "mac",
      main: "main-1",
      conversations: [],
      background_seen: { main_seen_at: "2026-12-19T08:30:00Z" },
    };
    fetchMock.mockClear();

    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={notifications}
          notificationsState="ok"
          unhandledRoutineCount={1}
          runs={runs}
          routinesSeenAt="2026-12-19T07:00:00Z"
          manager="mgr-a"
          readOptions={{}}
          onChanged={onChanged}
        />,
      );
    });

    // Tier 1 shows only the unhandled failure; Tier 2 excludes accepted/running/unconfirmed and shows only r-update.
    expect(host.querySelectorAll("[data-attention-row]")).toHaveLength(1);
    expect(host.querySelector('[data-attention-row="run:r-fail"]')?.textContent).toContain("Nightly backup");
    expect(host.querySelectorAll("[data-update-run]")).toHaveLength(1);
    expect(host.querySelector('[data-update-run="r-update"]')?.textContent).toContain("All 3 queues drained cleanly.");
    expect(fetchMock).not.toHaveBeenCalled();

    // Clicking "Discuss in main chat" navigates to /persona?text=... prefill (never auto-sends).
    const discussButtons = [...host.querySelectorAll("button")].filter((b) => b.textContent?.includes("Discuss in main chat"));
    expect(discussButtons.length).toBe(2);
    await act(async () => { discussButtons[1].click(); });
    expect(navigateSpy).toHaveBeenCalledTimes(1);
    const dest = String(navigateSpy.mock.calls[0][0]);
    expect(dest.startsWith("/persona?text=")).toBe(true);
    expect(decodeURIComponent(dest.slice("/persona?text=".length))).toContain("Hourly health patrol");

    // Clicking "Mark updates seen" posts surface="routines" with completed_at and preserves main_seen_at monotonically.
    const markSeen = host.querySelector<HTMLButtonElement>('[data-testid="routines-mark-updates-seen"]');
    expect(markSeen).not.toBeNull();
    await act(async () => { markSeen!.click(); });
    await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

    const seenCall = fetchMock.mock.calls.find(([u]) => String(u).includes("/notifications/seen"));
    expect(seenCall).toBeTruthy();
    expect(JSON.parse(String(seenCall![1]?.body ?? "{}"))).toEqual({
      surface: "routines",
      observed_at: "2026-12-19T09:02:00Z",
    });
    expect(getState().assistant?.background_seen).toEqual({
      main_seen_at: "2026-12-19T08:30:00Z",
      routines_seen_at: "2026-12-19T09:02:00Z",
    });
    expect(onChanged).toHaveBeenCalled();
  });

  it("renders all unseen updates newest-first so Mark updates seen never clears hidden runs", async () => {
    const nineRuns: Run[] = Array.from({ length: 9 }, (_, idx) => ({
      id: `r-${idx + 1}`,
      kind: "routine",
      ref_id: "t-patrol",
      title: `Patrol #${idx + 1}`,
      due: `2026-12-19T0${idx}:00:00Z`,
      at: `2026-12-19T0${idx}:00:00Z`,
      completed_at: `2026-12-19T0${idx}:05:00Z`,
      status: "ok",
      phase: "succeeded",
      summary: `Summary ${idx + 1}`,
    }));
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={0}
          runs={nineRuns}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    const rendered = [...host.querySelectorAll("[data-update-run]")].map((el) => el.getAttribute("data-update-run"));
    expect(rendered).toHaveLength(9);
    expect(rendered[0]).toBe("r-9");
    expect(rendered[8]).toBe("r-1");
  });

  it("never claims All quiet when notifications are unavailable, loading, or older unhandled items exist, and surfaces failed runs", async () => {
    const failedRun: Run = {
      id: "r-failed-only",
      kind: "routine",
      ref_id: "t-backup",
      title: "Failed backup",
      due: "2026-12-19T08:00:00Z",
      at: "2026-12-19T08:00:00Z",
      status: "failed",
      phase: "failed",
      error: "Connection refused",
    };

    // Notifications unavailable + failed run loaded -> surfaces failed run in Needs attention, no All quiet banner.
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={null}
          notificationsState="unavailable"
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-routines-all-clear]")).toBeNull();
    expect(host.querySelector('[data-attention-row="run:r-failed-only"]')?.textContent).toContain("Connection refused");

    // Notifications still loading -> never shows All quiet.
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={null}
          notificationsState="loading"
          runs={[]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-routines-all-clear]")).toBeNull();

    // Server reports older unhandled routine items beyond the fetched page -> never shows All quiet.
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={3}
          runs={[]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-routines-all-clear]")).toBeNull();
    // Returns null rather than rendering an empty section wrapper when nothing is shown.
    expect(host.querySelector("[data-routines-attention]")).toBeNull();

    // runs=null, runsError=true, scheduleIncomplete=true, or missing unhandledRoutineCount -> never shows All quiet.
    for (const props of [
      { runs: null, runsError: false, scheduleIncomplete: false, unhandledRoutineCount: 0 },
      { runs: [], runsError: true, scheduleIncomplete: false, unhandledRoutineCount: 0 },
      { runs: [], runsError: false, scheduleIncomplete: true, unhandledRoutineCount: 0 },
      { runs: [], runsError: false, scheduleIncomplete: false, unhandledRoutineCount: undefined },
    ]) {
      await act(async () => {
        root.render(
          <RoutinesAttentionSection
            notifications={[]}
            notificationsState="ok"
            unhandledRoutineCount={props.unhandledRoutineCount}
            scheduleIncomplete={props.scheduleIncomplete}
            runs={props.runs}
            runsError={props.runsError}
            readOptions={{}}
            onChanged={() => {}}
          />,
        );
      });
      expect(host.querySelector("[data-routines-all-clear]")).toBeNull();
    }
  });

  it("does not resurrect already-handled failed runs when unhandledRoutineCount is 0, excludes legacy ok rows without completion evidence, and preserves sub-ms ordering", async () => {
    const handledFailureOutsideWindow: Run = {
      id: "r-old-fail-acked",
      kind: "routine",
      ref_id: "t-backup",
      title: "Old handled failure",
      due: "2026-12-18T08:00:00Z",
      at: "2026-12-18T08:00:00Z",
      status: "failed",
      phase: "failed",
      error: "Resolved yesterday",
    };
    const legacyNoEvidence: Run = {
      id: "r-legacy-bare",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Legacy row without completion evidence",
      due: "2026-12-19T09:00:00Z",
      at: "2026-12-19T09:00:00Z",
      status: "ok",
    };
    const subMsUpdate: Run = {
      id: "r-subms",
      kind: "routine",
      ref_id: "t-patrol",
      title: "Sub-ms completion",
      due: "2026-12-19T09:00:00Z",
      at: "2026-12-19T09:00:00Z",
      completed_at: "2026-12-19T09:00:01.000222Z",
      status: "ok",
      phase: "succeeded",
      summary: "Finished 111us later",
    };

    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={0}
          runs={[handledFailureOutsideWindow, legacyNoEvidence, subMsUpdate]}
          routinesSeenAt="2026-12-19T09:00:01.000111Z"
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-attention-row]")).toBeNull();
    expect(host.querySelector("[data-routines-all-clear]")).not.toBeNull();
    expect([...host.querySelectorAll("[data-update-run]")].map((el) => el.getAttribute("data-update-run"))).toEqual(["r-subms"]);
  });

  it("shows calm all-clear summary with quiet count when notifications succeeded and unhandledRoutineCount is 0", async () => {
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={0}
          runs={[{ id: "r-q", kind: "routine", ref_id: "t1", title: "Patrol", due: "2026-12-19T09:00:00Z", at: "2026-12-19T09:00:00Z", status: "ok", quiet: true }]}
          routinesSeenAt="2026-12-19T10:00:00Z"
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    const banner = host.querySelector("[data-routines-all-clear]");
    expect(banner).not.toBeNull();
    expect(banner!.textContent).toContain("All quiet");
    expect(banner!.textContent).toContain("1 quiet run");
  });

  it("hides mutating actions in read-only sessions and omits empty action bars when placements are explicitly hidden", async () => {
    getState().readOnlySession = true;
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={notifications}
          notificationsState="ok"
          unhandledRoutineCount={1}
          runs={runs}
          routinesSeenAt="2026-12-19T07:00:00Z"
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector('[data-testid="routines-mark-updates-seen"]')).toBeNull();
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.includes("Mark handled"))).toBe(false);

    // When placements are explicitly hidden in layout, rows render cleanly with zero buttons and no empty action bar.
    getState().readOnlySession = false;
    const hiddenBucket = {
      scope: "global",
      region_id: SCHEDULES_ATTENTION_REGION,
      entries: [
        { id: SCHEDULES_ATTENTION_OPEN_CHAT, visibility: "hidden", binding: { hosts: ["web"] } },
        { id: SCHEDULES_ATTENTION_DISCUSS_MAIN, visibility: "hidden", binding: { hosts: ["web"] } },
        { id: SCHEDULES_ATTENTION_MARK_HANDLED, visibility: "hidden", binding: { hosts: ["web"] } },
        { id: SCHEDULES_ATTENTION_MARK_SEEN, visibility: "hidden", binding: { hosts: ["web"] } },
        { id: SCHEDULES_ATTENTION_TOGGLE_QUIET, visibility: "hidden", binding: { hosts: ["web"] } },
      ],
    } as unknown as UIPlacementBucket;
    placementState.value = { layout: { baseline: [hiddenBucket], overrides: [] }, recommendation: { baseline: [hiddenBucket] } } as unknown as PublicPlacements;
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={notifications}
          notificationsState="ok"
          unhandledRoutineCount={1}
          runs={runs}
          routinesSeenAt="2026-12-19T07:00:00Z"
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelectorAll("button")).toHaveLength(0);
  });

  it("never lets a handled non-failure progress notification hide a subsequent failed run (R10)", async () => {
    const handledProgress: AssistantNotification = {
      id: "notif-progress-1",
      kind: "routine_push",
      source: "notify_user",
      title: "Mid-run progress",
      task_title: "Nightly backup",
      at: "2026-12-19T08:01:00Z",
      run_id: "r-fail-later",
      ack: { state: "handled" },
    };
    const failedRun: Run = {
      id: "r-fail-later",
      kind: "routine",
      ref_id: "t-backup",
      title: "Nightly backup",
      due: "2026-12-19T08:00:00Z",
      at: "2026-12-19T08:00:00Z",
      status: "failed",
      phase: "failed",
      error: "Upload failed after progress notice",
    };

    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[handledProgress]}
          notificationsState="ok"
          unhandledRoutineCount={1}
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector('[data-attention-row="run:r-fail-later"]')?.textContent).toContain("Upload failed after progress notice");

    // B03: An unhandled non-failure progress alert must ALSO never mask a failed run when count is truncated.
    const unhandledProgress: AssistantNotification = {
      ...handledProgress,
      id: "notif-progress-unhandled",
      ack: { state: "unhandled" },
    };
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[unhandledProgress]}
          notificationsState="ok"
          unhandledRoutineCount={2}
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector('[data-attention-row="run:r-fail-later"]')?.textContent).toContain("Upload failed after progress notice");

    // M06: brief_fallback failure notice covers its failed run without synthesizing a duplicate row.
    const briefFallback: AssistantNotification = {
      id: "ntf_brief_fallback_1",
      kind: "routine_push",
      source: "brief_fallback",
      title: "Morning brief",
      body: "Briefing failed",
      at: "2026-12-19T08:02:00Z",
      run_id: "r-fail-later",
      run_status: "failed",
      ack: { state: "unhandled" },
    };
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[briefFallback]}
          notificationsState="ok"
          unhandledRoutineCount={1}
          handledRunIds={[]}
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelectorAll("[data-attention-row]")).toHaveLength(1);
    expect(host.querySelector('[data-attention-row="ntf_brief_fallback_1"]')).not.toBeNull();

    // M02: with complete handledRunIds=[], an uncovered failed run in runs suppresses All quiet and surfaces immediately.
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={0}
          handledRunIds={[]}
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-routines-all-clear]")).toBeNull();
    expect(host.querySelector('[data-attention-row="run:r-fail-later"]')).not.toBeNull();

    // Carbon P1-2: while /assistant/tasks is still in flight (tasksLoaded=false), dashboard page_id failed runs
    // do not flash synthetically when server authoritatively reported unhandledRoutineCount=0.
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[]}
          notificationsState="ok"
          unhandledRoutineCount={0}
          handledRunIds={[]}
          pageTaskIds={new Set()}
          tasksLoaded={false}
          runs={[failedRun]}
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector('[data-attention-row="run:r-fail-later"]')).toBeNull();

    // R9-10: an unrelated mid-run notify_user alert inheriting a completed run's run_id must NOT hide that run's
    // unseen detached summary in Recent updates.
    const unrelatedAlert: AssistantNotification = {
      id: "ntf_unrelated_1",
      kind: "routine_push",
      source: "notify_user",
      title: "Heads-up during run",
      body: "Partial alert while running",
      at: "2026-12-19T12:00:00Z",
      run_id: "r-ok-summary",
      task_id: "t-summary",
    };
    const completedRun: Run = {
      id: "r-ok-summary",
      kind: "task",
      ref_id: "t-summary",
      title: "Morning digest",
      due: "2026-12-19T12:00:00Z",
      at: "2026-12-19T12:00:00Z",
      completed_at: "2026-12-19T12:05:00Z",
      status: "ok",
      phase: "succeeded",
      summary: "All 3 PRs merged cleanly.",
    };
    await act(async () => {
      root.render(
        <RoutinesAttentionSection
          notifications={[unrelatedAlert]}
          notificationsState="ok"
          unhandledRoutineCount={1}
          handledRunIds={[]}
          runs={[completedRun]}
          routinesSeenAt="2026-12-19T11:00:00Z"
          readOptions={{}}
          onChanged={() => {}}
        />,
      );
    });
    expect(host.querySelector('[data-attention-row="ntf_unrelated_1"]')).not.toBeNull();
    expect(host.querySelector("[data-routines-updates]")?.textContent).toContain("All 3 PRs merged cleanly.");
  });
});
