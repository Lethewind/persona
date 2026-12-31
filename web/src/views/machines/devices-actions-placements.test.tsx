// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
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
  DEVICES_ACTIONS_REGION,
  DEVICES_ADD_COMPUTER,
  DEVICES_CONNECTION_DETAILS,
  DEVICES_COPY_SETUP,
  DEVICES_LOAD_DEFINITION,
  DEVICES_PAIRED_DEVICES,
  DEVICES_SHARE_SETUP,
  DEVICES_VIEW_MODE,
  DEVICES_WORK_DIR,
  projectDevicesActions,
} from "./devices-actions-placements";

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

import { initI18n } from "../../i18n";
import { ConnectionPill, preloadConnectionDetails } from "../ConnectionPill";
import { NoComputers } from "./AddComputerEntry";

beforeAll(async () => {
  await preloadConnectionDetails();
});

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
  webEntry(DEVICES_VIEW_MODE, "pinned"),
  webEntry(DEVICES_LOAD_DEFINITION, "pinned"),
  webEntry(DEVICES_ADD_COMPUTER, "pinned"),
  webEntry(DEVICES_COPY_SETUP, "pinned"),
  webEntry(DEVICES_SHARE_SETUP, "pinned"),
  webEntry(DEVICES_CONNECTION_DETAILS, "pinned"),
  webEntry(DEVICES_PAIRED_DEVICES, "pinned"),
];

function makePlacements(opts?: {
  adopted?: boolean;
  overrides?: PublicPlacements["layout"]["overrides"];
  limit?: number;
}): PublicPlacements {
  const bucket = {
    scope: uIPlacementScope("global"),
    region_id: uIPlacementRegionID(DEVICES_ACTIONS_REGION),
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
      digest: "digest-dev-1",
      baseline: [bucket],
    },
  };
}

describe("core/devices.actions projection & runtime wiring", () => {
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
    const legacy = projectDevicesActions(undefined, "regular");
    const unadopted = projectDevicesActions(makePlacements({ adopted: false }), "regular");
    const adopted = projectDevicesActions(makePlacements(), "regular");

    for (const res of [legacy, unadopted]) {
      expect(res.pinned).toEqual([
        DEVICES_VIEW_MODE,
        DEVICES_ADD_COMPUTER,
        DEVICES_COPY_SETUP,
        DEVICES_SHARE_SETUP,
        DEVICES_CONNECTION_DETAILS,
        DEVICES_PAIRED_DEVICES,
      ]);
      expect(res.more).toEqual([]);
      expect([...res.hidden]).toEqual([DEVICES_LOAD_DEFINITION, DEVICES_WORK_DIR]);
    }
    // Accepted before #44011: what was accepted stays, while newer default-hidden entries stay hidden.
    expect(adopted.pinned).toContain(DEVICES_LOAD_DEFINITION);
    expect([...adopted.hidden]).toEqual([DEVICES_WORK_DIR]);
  });

  it("applies visibility overrides, ordering, and limit overflow", () => {
    const snapshot = makePlacements({
      limit: 2,
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(DEVICES_ACTIONS_REGION),
        entries: [
          { id: uIPlacementID(DEVICES_ADD_COMPUTER), visibility: "hidden" },
          { id: uIPlacementID(DEVICES_PAIRED_DEVICES), visibility: "more" },
        ],
      }],
    });
    const res = projectDevicesActions(snapshot, "regular");
    expect(res.pinned).toEqual([DEVICES_VIEW_MODE, DEVICES_LOAD_DEFINITION]);
    expect(res.more).toContain(DEVICES_COPY_SETUP);
    expect(res.more).toContain(DEVICES_PAIRED_DEVICES);
    expect(res.visibility[DEVICES_ADD_COMPUTER]).toBe("hidden");
  });

  it("wires NoComputers add-computer entry to pinned, more, and hidden", () => {
    const onAdd = vi.fn();
    act(() => root.render(<NoComputers body="No computers" onAdd={onAdd} />));
    expect(host.querySelector(`[data-ui-placement="${DEVICES_ADD_COMPUTER}"] button`)).not.toBeNull();

    placementsState.value = makePlacements({
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(DEVICES_ACTIONS_REGION),
        entries: [{ id: uIPlacementID(DEVICES_ADD_COMPUTER), visibility: "hidden" }],
      }],
    });
    act(() => root.render(<NoComputers body="No computers" onAdd={onAdd} />));
    expect(host.querySelector(`[data-ui-placement="${DEVICES_ADD_COMPUTER}"]`)).toBeNull();
  });

  it("keeps core/devices.status visible while hiding core/devices.connection-details disclosure when hidden", () => {
    const link = { lastOnline: 0, nextTry: 0, restarting: false, networkUp: true, lastError: "" };
    act(() => root.render(<ConnectionPill deps={{ conn: "offline", link }} />));
    const btn = host.querySelector<HTMLButtonElement>(`button[data-connection-pill][data-ui-placement="${DEVICES_CONNECTION_DETAILS}"]`);
    expect(btn).not.toBeNull();
    act(() => btn!.click());
    expect(host.querySelector("[data-connection-details]")).not.toBeNull();

    placementsState.value = makePlacements({
      overrides: [{
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(DEVICES_ACTIONS_REGION),
        entries: [{ id: uIPlacementID(DEVICES_CONNECTION_DETAILS), visibility: "hidden" }],
      }],
    });
    act(() => root.render(<ConnectionPill deps={{ conn: "offline", link }} />));
    expect(host.querySelector("button[data-connection-pill]")).toBeNull();
    expect(host.querySelector("span[data-connection-pill]")).not.toBeNull();
    expect(host.querySelector("[data-connection-details]")).toBeNull();
  });
});
