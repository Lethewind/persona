// Runtime projection for `core/usage.task-outcomes` (#33506).
//
// The Go catalog ships every new Core entry as `hidden` (governance default-exposure
// rule). Visibility therefore follows the OFFICIAL effective projection
// (`projectUIPlacements`: accepted baseline + owner overrides, global → form factor →
// client scopes, recommendation host filtering), exactly like devices/actions and
// usage-popover readers.
//
// Consequences that must hold:
//   * Before the placement snapshot loads (`placements === undefined`) nothing is shown,
//     so there is no flash of controls that the hidden default will remove.
//   * A fresh hub initialized from the catalog projects every entry as hidden.
//   * An older accepted layout that has not adopted the new region projects no bucket,
//     so the entries stay hidden until the owner explicitly enables them (layout
//     editor adopt + set_visibility, or the product enablement path).
//   * An explicit owner `hidden` override hides one control; pinned/more shows it.
//
// The product switch `assistant.usage_task_outcomes` remains the separate feature/data
// gate: when false the section does not mount and issues no usage requests; the hub
// returns 404 for the new routes when authorized but switched off.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const TASK_OUTCOMES_REGION = "core/usage.task-outcomes" satisfies WebUIPlacementRegionID;

export const TASK_OUTCOMES_FILTER_ALL = "core/usage.task-outcomes.filter-all" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_UPGRADED = "core/usage.task-outcomes.filter-upgraded" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_UNKNOWN = "core/usage.task-outcomes.filter-unknown" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_FILTER_OPEN = "core/usage.task-outcomes.filter-open" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_NATURE = "core/usage.task-outcomes.nature-filter" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_TYPE_FILTER = "core/usage.task-outcomes.type-filter" satisfies WebUIPlacementEntryID;
export const TASK_OUTCOMES_OPEN_DETAIL = "core/usage.task-outcomes.open-detail" satisfies WebUIPlacementEntryID;

export const taskOutcomesPlacementBinding = {
  region: TASK_OUTCOMES_REGION,
  entries: {
    [TASK_OUTCOMES_FILTER_ALL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_UPGRADED]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_UNKNOWN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_FILTER_OPEN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_NATURE]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_TYPE_FILTER]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [TASK_OUTCOMES_OPEN_DETAIL]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedTaskOutcomes {
  filterAllVisible: boolean;
  filterUpgradedVisible: boolean;
  filterUnknownVisible: boolean;
  filterOpenVisible: boolean;
  natureVisible: boolean;
  typeFilterVisible: boolean;
  openDetailVisible: boolean;
}

const ALL_FIELDS: readonly (keyof ProjectedTaskOutcomes)[] = [
  "filterAllVisible",
  "filterUpgradedVisible",
  "filterUnknownVisible",
  "filterOpenVisible",
  "natureVisible",
  "typeFilterVisible",
  "openDetailVisible",
];

// Before the placement snapshot exists the hidden factory default wins: no control is
// shown, which prevents the visible-then-hidden flash. Tests that render without a
// placement provider therefore need to supply an explicit visible projection.
export const HIDDEN_TASK_OUTCOMES: ProjectedTaskOutcomes = {
  filterAllVisible: false,
  filterUpgradedVisible: false,
  filterUnknownVisible: false,
  filterOpenVisible: false,
  natureVisible: false,
  typeFilterVisible: false,
  openDetailVisible: false,
};

export function projectTaskOutcomes(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedTaskOutcomes {
  if (!placements) return HIDDEN_TASK_OUTCOMES;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === TASK_OUTCOMES_REGION);
  // An unadopted/old layout without the region still has the factory hidden default.
  if (!bucket) return HIDDEN_TASK_OUTCOMES;
  // Default every known entry to hidden (the catalog factory default) so an entry
  // missing from a partial/older projection stays hidden; the effective bucket values
  // then override it. This mirrors the devices/actions reader's hidden-set approach.
  const KNOWN_IDS = [
    TASK_OUTCOMES_FILTER_ALL,
    TASK_OUTCOMES_FILTER_UPGRADED,
    TASK_OUTCOMES_FILTER_UNKNOWN,
    TASK_OUTCOMES_FILTER_OPEN,
    TASK_OUTCOMES_NATURE,
    TASK_OUTCOMES_TYPE_FILTER,
    TASK_OUTCOMES_OPEN_DETAIL,
  ] as const;
  const visById = new Map<string, UIPlacementVisibility>(KNOWN_IDS.map((id) => [id, "hidden" as const]));
  for (const entry of bucket.entries ?? []) {
    if (entry.binding?.hosts.includes("web") && entry.visibility) visById.set(entry.id, entry.visibility);
  }
  // Direct visById.get(CONST) !== "hidden" shape is also what the static projection
  // correspondence check proves for each final control.
  return {
    filterAllVisible: visById.get(TASK_OUTCOMES_FILTER_ALL) !== "hidden",
    filterUpgradedVisible: visById.get(TASK_OUTCOMES_FILTER_UPGRADED) !== "hidden",
    filterUnknownVisible: visById.get(TASK_OUTCOMES_FILTER_UNKNOWN) !== "hidden",
    filterOpenVisible: visById.get(TASK_OUTCOMES_FILTER_OPEN) !== "hidden",
    natureVisible: visById.get(TASK_OUTCOMES_NATURE) !== "hidden",
    typeFilterVisible: visById.get(TASK_OUTCOMES_TYPE_FILTER) !== "hidden",
    openDetailVisible: visById.get(TASK_OUTCOMES_OPEN_DETAIL) !== "hidden",
  };
}

export function taskOutcomesFieldForEntry(entry: string): keyof ProjectedTaskOutcomes | null {
  switch (entry) {
    case TASK_OUTCOMES_FILTER_ALL: return "filterAllVisible";
    case TASK_OUTCOMES_FILTER_UPGRADED: return "filterUpgradedVisible";
    case TASK_OUTCOMES_FILTER_UNKNOWN: return "filterUnknownVisible";
    case TASK_OUTCOMES_FILTER_OPEN: return "filterOpenVisible";
    case TASK_OUTCOMES_NATURE: return "natureVisible";
    case TASK_OUTCOMES_TYPE_FILTER: return "typeFilterVisible";
    case TASK_OUTCOMES_OPEN_DETAIL: return "openDetailVisible";
    default: return null;
  }
}

export { ALL_FIELDS };
