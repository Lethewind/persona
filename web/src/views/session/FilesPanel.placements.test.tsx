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
  type UIPlacementBucket,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const placementsState = vi.hoisted(() => ({
  value: undefined as PublicPlacements | undefined,
  narrow: false,
  features: [] as string[],
}));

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

vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => placementsState.value,
}));

vi.mock("../../lib/viewport", async (original) => ({
  ...(await original<typeof import("../../lib/viewport")>()),
  useMedia: () => placementsState.narrow,
}));

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  return {
    ...real,
    useStore: <T,>(sel: (s: ReturnType<typeof real.getState>) => T) =>
      real.useStore((s) => sel({ ...s, features: placementsState.features })),
  };
});

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { FILE_EDIT_FEATURE, FILE_MKDIR_FEATURE, FILE_WRITE_FEATURE, UPLOAD_DIR_FEATURE } from "../../lib/file-ops";
import { FilesPanel } from "./FilesPanel";
import { RowEnd, SelectionBar, useFileOps } from "./files/FileOps";
import {
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_COPY_TO,
  FILE_BROWSER_DELETE,
  FILE_BROWSER_DOWNLOAD,
  FILE_BROWSER_HIDDEN_FILES,
  FILE_BROWSER_MOVE,
  FILE_BROWSER_NEW_FOLDER,
  FILE_BROWSER_NEW_TEXT,
  FILE_BROWSER_OPEN,
  FILE_BROWSER_RENAME,
  FILE_BROWSER_TOOLBAR_REGION,
  FILE_BROWSER_TOUCHED_ONLY,
  FILE_BROWSER_TREE,
  FILE_BROWSER_UPLOAD,
  projectFileBrowserToolbar,
} from "./files/file-browser-toolbar-placements";
import { WORKSPACE_GIT, WORKSPACE_TABS_REGION } from "./files/workspace-tabs-placements";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const owner = {
  kind: "hub_public" as const,
  hub_scope: "hub-1",
  manager_id: uIPlacementManagerID("default"),
};

const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
  id: uIPlacementID(id),
  visibility,
  binding: { hosts: ["web"] },
});

const defaultBrowserBucket: UIPlacementBucket = {
  scope: uIPlacementScope("global"),
  region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
  entries: [
    webEntry(FILE_BROWSER_TREE, "more"),
    webEntry(FILE_BROWSER_HIDDEN_FILES, "more"),
    webEntry(FILE_BROWSER_TOUCHED_ONLY, "hidden"),
    webEntry(FILE_BROWSER_NEW_FOLDER, "more"),
    webEntry(FILE_BROWSER_NEW_TEXT, "more"),
    webEntry(FILE_BROWSER_UPLOAD, "pinned"),
    webEntry(FILE_BROWSER_OPEN, "more"),
    webEntry(FILE_BROWSER_DOWNLOAD, "more"),
    webEntry(FILE_BROWSER_RENAME, "more"),
    webEntry(FILE_BROWSER_MOVE, "more"),
    webEntry(FILE_BROWSER_COPY_TO, "more"),
    webEntry(FILE_BROWSER_COPY_PATH, "pinned"),
    webEntry(FILE_BROWSER_DELETE, "more"),
  ],
};

function makeSnapshot(overrides: UIPlacementBucket[] = [], baseline: UIPlacementBucket[] = [defaultBrowserBucket]): PublicPlacements {
  return {
    layout: { owner, revision: uIPlacementRevision("rev-1"), baseline, overrides },
    recommendation: { digest: "digest-1", baseline },
  };
}

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await Promise.resolve();
      await new Promise((r) => setTimeout(r, 0));
    });
  }
};

describe("projectFileBrowserToolbar", () => {
  it("matches bundled defaults on missing or unadopted baselines", () => {
    const bundled = projectFileBrowserToolbar(undefined, "regular");
    expect(bundled.pinned).toEqual([FILE_BROWSER_UPLOAD, FILE_BROWSER_COPY_PATH]);
    // The touched-only filter is a new optional entry and ships hidden until exposed.
    expect(bundled.hidden).toEqual(new Set([FILE_BROWSER_TOUCHED_ONLY]));
    expect(bundled.more).toContain(FILE_BROWSER_TREE);
    expect(bundled.more).toContain(FILE_BROWSER_DELETE);

    const empty = projectFileBrowserToolbar(makeSnapshot([], []), "regular");
    expect(empty.pinned).toEqual(bundled.pinned);
    expect(empty.more).toEqual(bundled.more);
  });

  it("applies web:regular and web:compact overrides, ordering, and limit", () => {
    const snap = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
        order: [uIPlacementID(FILE_BROWSER_NEW_FOLDER), uIPlacementID(FILE_BROWSER_UPLOAD)],
        limit: 1,
        entries: [
          { id: uIPlacementID(FILE_BROWSER_NEW_FOLDER), visibility: "pinned" },
          { id: uIPlacementID(FILE_BROWSER_DELETE), visibility: "hidden" },
        ],
      },
      {
        scope: uIPlacementScope("web:compact"),
        region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
        entries: [
          { id: uIPlacementID(FILE_BROWSER_UPLOAD), visibility: "hidden" },
          { id: uIPlacementID(FILE_BROWSER_TREE), visibility: "pinned" },
        ],
      },
    ]);

    const reg = projectFileBrowserToolbar(snap, "regular");
    expect(reg.pinned).toEqual([FILE_BROWSER_NEW_FOLDER]);
    expect(reg.more).toContain(FILE_BROWSER_UPLOAD);
    expect(reg.hidden.has(FILE_BROWSER_DELETE)).toBe(true);

    const comp = projectFileBrowserToolbar(snap, "compact");
    expect(comp.pinned).toEqual([FILE_BROWSER_TREE, FILE_BROWSER_COPY_PATH]);
    expect(comp.hidden.has(FILE_BROWSER_UPLOAD)).toBe(true);
  });
});

function FileOpsHarness({ onRowItems }: { onRowItems: (keys: string[]) => void }) {
  const ops = useFileOps({ mid: "m1", cwd: "/work", onChanged: () => {} });
  const target = { path: "/work/a.txt", name: "a.txt", dir: false };
  const rowOps = { selecting: false, isSelected: () => false, toggle: () => {}, menu: () => {} };
  const items = ops.rowItems(target, () => {});
  onRowItems(items.map((it) => it.key));
  return (
    <div>
      <SelectionBar ops={ops} selected={[target]} onClear={() => {}} />
      <RowEnd ops={rowOps} x={target} open={() => {}} />
    </div>
  );
}

describe("FilesPanel and FileOps runtime placement wiring", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    setToken("synthetic-token");
    placementsState.value = undefined;
    placementsState.narrow = false;
    placementsState.features = [FILE_WRITE_FEATURE, FILE_MKDIR_FEATURE, UPLOAD_DIR_FEATURE, FILE_EDIT_FEATURE];
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof fetch>(async (input) => {
        const u = new URL(String(input), "https://hub.invalid");
        if (u.pathname === "/api/v1/machines/m1/files" || u.pathname === "/api/v1/machines/m1/file") {
          return new Response(
            JSON.stringify({
              path: "/work",
              is_dir: true,
              entries: [
                { name: "README.md", path: "/work/README.md", is_dir: false, size: 12 },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        if (u.pathname === "/api/v1/machines/m1/git/status") {
          return new Response(JSON.stringify({ branch: "main", modified: 1 }), {
            status: 200,
            headers: { "Content-Type": "application/json" },
          });
        }
        return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
    setToken("");
    placementsState.value = undefined;
    placementsState.narrow = false;
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    await initI18n("zh-Hans");
  });

  it("pins upload by default in FilesPanel, tucks more actions into overflow, and honors hide/pin overrides", async () => {
    placementsState.value = makeSnapshot();
    await act(async () => {
      root.render(<FilesPanel mid="m1" sid="s1" cwd="/work" onClose={() => {}} />);
    });
    await flush();

    expect(host.querySelector(`[data-ui-placement="${FILE_BROWSER_UPLOAD}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${FILE_BROWSER_NEW_FOLDER}"]`)).toBeNull();

    const moreBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("session-filespanel.more")}"]`);
    expect(moreBtn).not.toBeNull();
    await act(async () => moreBtn!.click());
    const menuText = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent ?? "");
    expect(menuText.some((x) => x.includes(t("files-tree.treeView")))).toBe(true);
    expect(menuText.some((x) => x.includes(t("session-filespanel.show_hidden")))).toBe(true);

    // Pin new-folder, hide upload and workspace-git
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
          entries: [
            { id: uIPlacementID(FILE_BROWSER_UPLOAD), visibility: "hidden" },
            { id: uIPlacementID(FILE_BROWSER_NEW_FOLDER), visibility: "pinned" },
          ],
        },
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(WORKSPACE_TABS_REGION),
          entries: [{ id: uIPlacementID(WORKSPACE_GIT), visibility: "hidden" }],
        },
      ],
      [
        defaultBrowserBucket,
        {
          scope: uIPlacementScope("global"),
          region_id: uIPlacementRegionID(WORKSPACE_TABS_REGION),
          entries: [webEntry(WORKSPACE_GIT, "pinned")],
        },
      ],
    );
    await act(async () => {
      root.render(<FilesPanel mid="m1" sid="s1" cwd="/work" onClose={() => {}} />);
    });
    await flush();

    expect(host.querySelector(`[data-ui-placement="${FILE_BROWSER_UPLOAD}"]`)).toBeNull();
    expect(host.querySelector(`[data-ui-placement="${FILE_BROWSER_NEW_FOLDER}"]`)).not.toBeNull();
    expect(host.querySelector(`[data-ui-placement="${WORKSPACE_GIT}"]`)).toBeNull();
  });

  it("keeps the touched-only filter hidden by default and exposes+toggles it through the placement", async () => {
    // No placement snapshot: bundled default for the new entry is hidden.
    placementsState.value = undefined;
    await act(async () => {
      root.render(<FilesPanel mid="m1" sid="s1" cwd="/work" onClose={() => {}} />);
    });
    await flush();
    expect(host.querySelector(`button[aria-label="${t("session-filespanel.touched_only")}"]`)).toBeNull();

    // Owner exposes the entry as pinned on web:regular; the find-row filter appears and toggles pressed state.
    placementsState.value = makeSnapshot(
      [
        {
          scope: uIPlacementScope("web:regular"),
          region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
          entries: [{ id: uIPlacementID(FILE_BROWSER_TOUCHED_ONLY), visibility: "pinned" }],
        },
      ],
      [defaultBrowserBucket],
    );
    await act(async () => {
      root.render(<FilesPanel mid="m1" sid="s1" cwd="/work" onClose={() => {}} />);
    });
    await flush();
    const toggle = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("session-filespanel.touched_only")}"]`);
    expect(toggle).not.toBeNull();
    expect(toggle?.getAttribute("aria-pressed")).toBe("false");
    await act(async () => toggle!.click());
    expect(toggle?.getAttribute("aria-pressed")).toBe("true");
  });

  it("governs FileOps rowItems, SelectionBar, and RowEnd via core/files.browser-toolbar", async () => {
    let rowKeys: string[] = [];
    placementsState.value = makeSnapshot([
      {
        scope: uIPlacementScope("web:regular"),
        region_id: uIPlacementRegionID(FILE_BROWSER_TOOLBAR_REGION),
        order: [uIPlacementID(FILE_BROWSER_DELETE), uIPlacementID(FILE_BROWSER_MOVE), uIPlacementID(FILE_BROWSER_DOWNLOAD)],
        entries: [
          { id: uIPlacementID(FILE_BROWSER_RENAME), visibility: "hidden" },
          { id: uIPlacementID(FILE_BROWSER_COPY_TO), visibility: "hidden" },
          { id: uIPlacementID(FILE_BROWSER_COPY_PATH), visibility: "hidden" },
        ],
      },
    ]);

    await act(async () => {
      root.render(<FileOpsHarness onRowItems={(keys) => { rowKeys = keys; }} />);
    });
    await flush();

    expect(rowKeys).not.toContain("rename");
    expect(rowKeys).not.toContain("copyTo");
    expect(rowKeys).not.toContain("copy");
    expect(rowKeys.indexOf("delete")).toBeLessThan(rowKeys.indexOf("move"));
    expect(rowKeys.indexOf("move")).toBeLessThan(rowKeys.indexOf("download"));

    const barIds = [...host.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(barIds).toContain(FILE_BROWSER_DELETE);
    expect(barIds).toContain(FILE_BROWSER_MOVE);
    expect(barIds).toContain(FILE_BROWSER_DOWNLOAD);
    expect(barIds).not.toContain(FILE_BROWSER_COPY_TO);
    expect(barIds).not.toContain(FILE_BROWSER_COPY_PATH);
    expect(barIds.indexOf(FILE_BROWSER_DELETE)).toBeLessThan(barIds.indexOf(FILE_BROWSER_MOVE));
  });
});
