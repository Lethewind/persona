// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  projectSchedulesAutomationToolbar,
  SCHEDULES_AUTOMATION_TOOLBAR_REGION,
  SCHEDULES_DELETE_ROUTINE,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_FILTER_SOURCES,
  SCHEDULES_NEW_ROUTINE,
  SCHEDULES_REFRESH_SUBSCRIPTIONS,
  SCHEDULES_REMOVE_WATCH,
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  SCHEDULES_USAGE_TASK_OUTCOMES,
} from "./schedules-automation-placements";

const placementsState = vi.hoisted(() => ({ value: undefined as PublicPlacements | undefined }));
const narrowState = vi.hoisted(() => ({ value: false }));

vi.mock("../../lib/ui-placements-client", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/ui-placements-client")>();
  return {
    ...actual,
    usePublicUIPlacements: () => placementsState.value,
  };
});

vi.mock("../../ui/media-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../ui/media-query")>();
  return {
    ...actual,
    useMedia: (query: string) => (query === actual.NARROW ? narrowState.value : false),
  };
});

vi.mock("../subscriptions/lazy-sources", () => ({
  LazySourcesUI: () => <div data-testid="mock-sources-ui" />,
}));

import { initI18n } from "../../i18n";
import { SubscriptionsPage } from "../subscriptions/SubscriptionsPage";
import { SourcesGraphView } from "../subscriptions/SourcesGraph";
import type { SourcesGraph } from "../../lib/sources-graph";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const OWNER = {
  kind: "hub_public" as const,
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility): UIPlacementEntry => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const RECOMMENDED_ENTRIES: UIPlacementEntry[] = [
  webEntry(SCHEDULES_NEW_ROUTINE, "pinned"),
  webEntry(SCHEDULES_RUN_ROUTINE, "more"),
  webEntry(SCHEDULES_SKIP_NEXT, "more"),
  webEntry(SCHEDULES_EDIT_ROUTINE, "more"),
  webEntry(SCHEDULES_DELETE_ROUTINE, "more"),
  webEntry(SCHEDULES_REMOVE_WATCH, "pinned"),
  webEntry(SCHEDULES_REFRESH_SUBSCRIPTIONS, "pinned"),
  webEntry(SCHEDULES_FILTER_SOURCES, "pinned"),
];

function makePlacements(opts?: {
  adopted?: boolean;
  overrides?: PublicPlacements["layout"]["overrides"];
  limit?: number;
}): PublicPlacements {
  const bucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION),
    entries: RECOMMENDED_ENTRIES,
    ...(opts?.limit !== undefined ? { limit: opts.limit } : {}),
  };
  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision("rev-1"),
      baseline: opts?.adopted === false ? [] : [bucket],
      overrides: opts?.overrides ?? [],
    },
    recommendation: {
      digest: "digest-sched-1",
      baseline: [bucket],
    },
  };
}

describe("core/schedules.automation-toolbar projection & runtime wiring", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    placementsState.value = undefined;
    narrowState.value = false;
    await initI18n("en");
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.restoreAllMocks();
  });

  it("matches bundled defaults on legacy Hub, unadopted baseline, and Phase 5-0 baseline", () => {
    const legacy = projectSchedulesAutomationToolbar(undefined, "regular");
    const unadopted = projectSchedulesAutomationToolbar(makePlacements({ adopted: false }), "regular");
    const adopted = projectSchedulesAutomationToolbar(makePlacements(), "regular");

    for (const res of [legacy, unadopted, adopted]) {
      expect(res.pinned).toEqual([
        SCHEDULES_NEW_ROUTINE,
        SCHEDULES_REMOVE_WATCH,
        SCHEDULES_REFRESH_SUBSCRIPTIONS,
        SCHEDULES_FILTER_SOURCES,
      ]);
      expect(res.more).toEqual([
        SCHEDULES_RUN_ROUTINE,
        SCHEDULES_SKIP_NEXT,
        SCHEDULES_EDIT_ROUTINE,
        SCHEDULES_DELETE_ROUTINE,
      ]);
      expect(res.routineRowPinned).toEqual([]);
      expect(res.routineRowMore).toEqual([
        SCHEDULES_RUN_ROUTINE,
        SCHEDULES_SKIP_NEXT,
        SCHEDULES_EDIT_ROUTINE,
        SCHEDULES_DELETE_ROUTINE,
      ]);
      // The task-outcomes settings row is a new hidden-by-default entry; the legacy
      // bundled result keeps its empty hidden set, while an adopted baseline that
      // does not list the new entry still defaults it to hidden.
      if (res === legacy) expect(res.hidden.size).toBe(0);
      else expect(res.hidden).toEqual(new Set([SCHEDULES_USAGE_TASK_OUTCOMES]));
    }
  });

  it("applies Option A per-client overrides, ordering, and limit overflow spilling", () => {
    const snapshot = makePlacements({
      limit: 2,
      overrides: [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION),
          entries: [
            { id: uIPlacementID(SCHEDULES_RUN_ROUTINE), visibility: "pinned" },
            { id: uIPlacementID(SCHEDULES_DELETE_ROUTINE), visibility: "hidden" },
          ],
          order: [uIPlacementID(SCHEDULES_RUN_ROUTINE), uIPlacementID(SCHEDULES_NEW_ROUTINE)],
        },
        {
          scope: uIPlacementScope("web:compact"),
          region_id: uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION),
          entries: [
            { id: uIPlacementID(SCHEDULES_FILTER_SOURCES), visibility: "hidden" },
          ],
        },
      ],
    });

    const regular = projectSchedulesAutomationToolbar(snapshot, "regular");
    expect(regular.pinned).toEqual([SCHEDULES_RUN_ROUTINE, SCHEDULES_NEW_ROUTINE]);
    expect(regular.more).toContain(SCHEDULES_REMOVE_WATCH);
    expect(regular.routineRowPinned).toEqual([SCHEDULES_RUN_ROUTINE]);
    expect(regular.visibility[SCHEDULES_DELETE_ROUTINE]).toBe("hidden");

    const compact = projectSchedulesAutomationToolbar(snapshot, "compact");
    expect(compact.visibility[SCHEDULES_FILTER_SOURCES]).toBe("hidden");
    expect(compact.visibility[SCHEDULES_RUN_ROUTINE]).toBe("more");
  });

  it("wires SubscriptionsPage refresh action to pinned, more, and hidden states", () => {
    act(() => root.render(<SubscriptionsPage onToggleSidebar={() => {}} />));
    expect(host.querySelector(`[data-ui-placement="${SCHEDULES_REFRESH_SUBSCRIPTIONS}"]`)).not.toBeNull();

    placementsState.value = makePlacements({
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION),
        entries: [{ id: uIPlacementID(SCHEDULES_REFRESH_SUBSCRIPTIONS), visibility: "hidden" }],
      }],
    });
    act(() => root.render(<SubscriptionsPage onToggleSidebar={() => {}} />));
    expect(host.querySelector(`[data-ui-placement="${SCHEDULES_REFRESH_SUBSCRIPTIONS}"]`)).toBeNull();
    expect(host.querySelector('header button[aria-label="Refresh"]')).toBeNull();
  });

  it("wires SourcesGraphView filter bar to pinned, more, and hidden states", async () => {
    const sampleGraph: SourcesGraph = {
      extensions: [{ id: "mail", name: "Mail", line: "1 source" }],
      reads: [{ id: "r1", extension: "mail", title: "IMAP", direct: true }],
      sources: [{
        id: "s1",
        read: "r1",
        kind: "builtin",
        name: "Work",
        icon: "mail",
        color: "#3b82f6",
        line: "Active",
        reading: true,
        to: ["inbox"],
        state: "mail",
      }],
      destinations: [{ id: "inbox", name: "Inbox", line: "1 source", sources: 1, reading: 1 }],
    };
    const client = { request: vi.fn().mockResolvedValue(sampleGraph) } as unknown as Parameters<typeof SourcesGraphView>[0]["client"];

    const origRO = globalThis.ResizeObserver;
    class FixedRO {
      private cb: ResizeObserverCallback;
      constructor(cb: ResizeObserverCallback) { this.cb = cb; }
      observe(target: Element) {
        Object.defineProperty(target, "clientWidth", { configurable: true, value: 900 });
        this.cb([], {} as ResizeObserver);
      }
      unobserve() {}
      disconnect() {}
    }
    vi.stubGlobal("ResizeObserver", FixedRO);
    try {
      await act(async () => {
        root.render(<SourcesGraphView assistant="Persona" onOpen={() => {}} onAsk={() => {}} client={client} v2 />);
        await Promise.resolve();
      });
      expect(host.querySelector(`[data-ui-placement="${SCHEDULES_FILTER_SOURCES}"][data-graph-filters]`)).not.toBeNull();

      placementsState.value = makePlacements({
        overrides: [{
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(SCHEDULES_AUTOMATION_TOOLBAR_REGION),
          entries: [{ id: uIPlacementID(SCHEDULES_FILTER_SOURCES), visibility: "hidden" }],
        }],
      });
      await act(async () => {
        root.render(<SourcesGraphView assistant="Persona" onOpen={() => {}} onAsk={() => {}} client={client} v2 />);
        await Promise.resolve();
      });
      expect(host.querySelector("[data-graph-filters]")).toBeNull();
    } finally {
      vi.stubGlobal("ResizeObserver", origRO);
    }
  });
});
