// Pure runtime projection for `core/files.browser-toolbar` (#28869 Phase 5-2).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Keeps default state, legacy Hubs, and unadopted baselines 100% identical to the pre-migration UI.
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";

export const FILE_BROWSER_TOOLBAR_REGION = "core/files.browser-toolbar" satisfies WebUIPlacementRegionID;

export const FILE_BROWSER_TREE = "core/files.tree" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_HIDDEN_FILES = "core/files.hidden-files" satisfies WebUIPlacementEntryID;
// Filetree-style "only files this session touched" filter. A new optional entry starts hidden in every scope per the
// Core UI Governance policy; the host preference (persona.files.touchedOnly) stores the on/off state once exposed.
export const FILE_BROWSER_TOUCHED_ONLY = "core/files.touched-only" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_NEW_FOLDER = "core/files.new-folder" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_NEW_TEXT = "core/files.new-text" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_UPLOAD = "core/files.upload" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_OPEN = "core/files.open" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_DOWNLOAD = "core/files.download" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_RENAME = "core/files.rename" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_MOVE = "core/files.move" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_COPY_TO = "core/files.copy-to" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_COPY_PATH = "core/files.copy-path" satisfies WebUIPlacementEntryID;
export const FILE_BROWSER_DELETE = "core/files.delete" satisfies WebUIPlacementEntryID;

export const FILE_BROWSER_ENTRY_IDS = [
  FILE_BROWSER_TREE,
  FILE_BROWSER_HIDDEN_FILES,
  FILE_BROWSER_TOUCHED_ONLY,
  FILE_BROWSER_NEW_FOLDER,
  FILE_BROWSER_NEW_TEXT,
  FILE_BROWSER_UPLOAD,
  FILE_BROWSER_OPEN,
  FILE_BROWSER_DOWNLOAD,
  FILE_BROWSER_RENAME,
  FILE_BROWSER_MOVE,
  FILE_BROWSER_COPY_TO,
  FILE_BROWSER_COPY_PATH,
  FILE_BROWSER_DELETE,
] as const satisfies readonly WebUIPlacementEntryID[];

export type FileBrowserToolbarEntryID = (typeof FILE_BROWSER_ENTRY_IDS)[number];

export const FILE_BROWSER_DEFAULTS: Readonly<Record<FileBrowserToolbarEntryID, UIPlacementVisibility>> = {
  [FILE_BROWSER_TREE]: "more",
  [FILE_BROWSER_HIDDEN_FILES]: "more",
  [FILE_BROWSER_TOUCHED_ONLY]: "hidden",
  [FILE_BROWSER_NEW_FOLDER]: "more",
  [FILE_BROWSER_NEW_TEXT]: "more",
  [FILE_BROWSER_UPLOAD]: "pinned",
  [FILE_BROWSER_OPEN]: "more",
  [FILE_BROWSER_DOWNLOAD]: "more",
  [FILE_BROWSER_RENAME]: "more",
  [FILE_BROWSER_MOVE]: "more",
  [FILE_BROWSER_COPY_TO]: "more",
  [FILE_BROWSER_COPY_PATH]: "pinned",
  [FILE_BROWSER_DELETE]: "more",
};

// Explicit per-entry literal defaults so the Core UI Governance projection-credit chain and parity parser can
// correlate the typed binding with the Go recommendation catalog. Keep in sync with FILE_BROWSER_DEFAULTS above.
export const fileBrowserToolbarPlacementBinding = {
  region: FILE_BROWSER_TOOLBAR_REGION,
  entries: {
    [FILE_BROWSER_TREE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_HIDDEN_FILES]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_TOUCHED_ONLY]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [FILE_BROWSER_NEW_FOLDER]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_NEW_TEXT]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_UPLOAD]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FILE_BROWSER_OPEN]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_DOWNLOAD]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_RENAME]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_MOVE]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_COPY_TO]: { defaultVisibility: "more" as UIPlacementVisibility },
    [FILE_BROWSER_COPY_PATH]: { defaultVisibility: "pinned" as UIPlacementVisibility },
    [FILE_BROWSER_DELETE]: { defaultVisibility: "more" as UIPlacementVisibility },
  },
} as const;

export interface TouchedOnlyPlacement {
  /** Whether the entry is exposed at all (pinned or more); false while its default is hidden. */
  shown: boolean;
}

/**
 * Boolean exposure gate for the touched-only filter. The AST projection gate only credits a control whose positive
 * condition reads this field, and the field is derived from the same entry visibility the catalog declares.
 */
export function projectTouchedOnlyPlacement(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): TouchedOnlyPlacement {
  // Seed from the bundled defaults so an older hub that does not advertise this entry still starts hidden. The
  // returned field stays a direct `visibility.get(ENTRY) !== "hidden"` comparison, which the governance
  // projection-gate extractor maps to the entry constant.
  const visibility = new Map<string, UIPlacementVisibility>(
    (Object.entries(FILE_BROWSER_DEFAULTS) as [string, UIPlacementVisibility][]),
  );
  if (!placements) return { shown: visibility.get(FILE_BROWSER_TOUCHED_ONLY) !== "hidden" };
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === FILE_BROWSER_TOOLBAR_REGION);
  for (const recBucket of placements.recommendation.baseline) {
    if (recBucket.region_id !== FILE_BROWSER_TOOLBAR_REGION) continue;
    for (const recEntry of recBucket.entries ?? []) {
      if (!recEntry.binding?.hosts.includes("web")) visibility.set(recEntry.id, "hidden");
    }
  }
  if (bucket) {
    for (const entry of bucket.entries ?? []) {
      if (!entry.visibility) continue;
      visibility.set(entry.id, entry.binding?.hosts.includes("web") ? entry.visibility : "hidden");
    }
  }
  return { shown: visibility.get(FILE_BROWSER_TOUCHED_ONLY) !== "hidden" };
}

const KNOWN_IDS = new Set<string>(FILE_BROWSER_ENTRY_IDS);

export interface ProjectedFileBrowserToolbar {
  /** True when `core/files.browser-toolbar` has live adopted Web placements. */
  live: boolean;
  /** All twelve entries in projected order. */
  order: readonly FileBrowserToolbarEntryID[];
  /** Effective visibility per entry after applying overrides and optional cap. */
  visibility: Readonly<Record<FileBrowserToolbarEntryID, UIPlacementVisibility>>;
  /** Entries promoted to `pinned` in projected order. */
  pinned: readonly FileBrowserToolbarEntryID[];
  /** Entries placed in `more` in projected order. */
  more: readonly FileBrowserToolbarEntryID[];
  /** Entries set to `hidden`. */
  hidden: ReadonlySet<FileBrowserToolbarEntryID>;
  /** Effective exposure cap when configured on the bucket. */
  limit?: number;
}

function buildProjected(
  live: boolean,
  order: readonly FileBrowserToolbarEntryID[],
  visibility: Readonly<Record<FileBrowserToolbarEntryID, UIPlacementVisibility>>,
  limit?: number,
): ProjectedFileBrowserToolbar {
  const pinned: FileBrowserToolbarEntryID[] = [];
  const more: FileBrowserToolbarEntryID[] = [];
  const hidden = new Set<FileBrowserToolbarEntryID>();
  for (const id of order) {
    const vis = visibility[id];
    if (vis === "pinned") pinned.push(id);
    else if (vis === "more") more.push(id);
    else hidden.add(id);
  }
  return { live, order, visibility, pinned, more, hidden, limit };
}

const BUNDLED_FALLBACK = buildProjected(false, FILE_BROWSER_ENTRY_IDS, FILE_BROWSER_DEFAULTS);

/** Project `core/files.browser-toolbar` for the active Web form factor (`web:regular` / `web:compact`). */
export function projectFileBrowserToolbar(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedFileBrowserToolbar {
  if (!placements) return BUNDLED_FALLBACK;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === FILE_BROWSER_TOOLBAR_REGION);
  if (!bucket?.entries?.length) return BUNDLED_FALLBACK;

  const liveById = new Map<FileBrowserToolbarEntryID, UIPlacementVisibility>();
  const liveOrder: FileBrowserToolbarEntryID[] = [];
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility || !KNOWN_IDS.has(entry.id)) continue;
    const id = entry.id as FileBrowserToolbarEntryID;
    if (!liveById.has(id)) liveOrder.push(id);
    liveById.set(id, entry.visibility);
  }
  if (!liveOrder.length) return BUNDLED_FALLBACK;

  const order: FileBrowserToolbarEntryID[] = [];
  const emitted = new Set<FileBrowserToolbarEntryID>();
  let cursor = 0;
  for (const id of FILE_BROWSER_ENTRY_IDS) {
    if (liveById.has(id)) {
      while (cursor < liveOrder.length) {
        const nextId = liveOrder[cursor++]!;
        if (emitted.has(nextId)) continue;
        order.push(nextId);
        emitted.add(nextId);
        break;
      }
    } else if (!emitted.has(id)) {
      order.push(id);
      emitted.add(id);
    }
  }
  for (const id of FILE_BROWSER_ENTRY_IDS) {
    if (!emitted.has(id)) {
      order.push(id);
      emitted.add(id);
    }
  }

  const visibility: Record<FileBrowserToolbarEntryID, UIPlacementVisibility> = { ...FILE_BROWSER_DEFAULTS };
  for (const [id, vis] of liveById) visibility[id] = vis;

  const cap = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  if (cap !== undefined) {
    let kept = 0;
    for (const id of order) {
      if (visibility[id] !== "pinned") continue;
      if (kept < cap) kept++;
      else visibility[id] = "more";
    }
  }

  return buildProjected(true, order, visibility, bucket.limit);
}
