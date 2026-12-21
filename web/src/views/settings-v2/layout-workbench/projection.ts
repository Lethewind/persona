import type { OverviewEntry } from "../../../lib/overview-cards";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../../lib/ui-placements-effective";
import type { UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import { uIPlacementID, type UIPlacementID, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { COMPOSER_ACTIONS_REGION } from "../../chat/composer-actions-placements";
import { COMPOSER_STATUS_BAR_REGION } from "../../chat/composer-status-bar-placements";
import { MESSAGE_BACKGROUND_ACTIVITY } from "../../chat/message-process-blocks-placements";
import { NAV_CONVERSATION_ROW_DIRECTION_BADGE, SIDEBAR_CONVERSATIONS_REGION } from "../../sidebar-placements";
import { WORKBENCH_DOMAINS, WORKBENCH_REGIONS, type WorkbenchDomainId } from "../interface-layout-catalog";
import {
  resolveOverviewWorkbenchRegion,
  resolveWorkbenchRegion,
  type ResolvedWorkbenchRegion,
} from "../interface-layout-model";

export type FeedFilter = "all" | WorkbenchDomainId | "modified" | "hidden";

function partitionSnapshot({ layout, recommendation, effective }: PublicPlacements) {
  const partitions = new Map<string, PublicPlacements>();
  function partition(regionId: string) {
    let part = partitions.get(regionId);
    if (!part) {
      part = {
        layout: { ...layout, baseline: [], overrides: [] },
        recommendation: { ...recommendation, baseline: [], variant_choices: [], entry_choices: [], indent_choices: [] },
        effective,
      };
      partitions.set(regionId, part);
    }
    return part;
  }
  for (const bucket of layout.baseline) partition(bucket.region_id).layout.baseline.push(bucket);
  for (const bucket of layout.overrides) partition(bucket.region_id).layout.overrides.push(bucket);
  for (const bucket of recommendation.baseline) partition(bucket.region_id).recommendation.baseline.push(bucket);
  for (const choice of recommendation.variant_choices ?? []) {
    partition(choice.region_id).recommendation.variant_choices!.push(choice);
  }
  for (const choice of recommendation.entry_choices ?? []) {
    partition(choice.region_id).recommendation.entry_choices!.push(choice);
  }
  for (const choice of recommendation.indent_choices ?? []) {
    partition(choice.region_id).recommendation.indent_choices!.push(choice);
  }
  if (effective) {
    partition("core/composer.actions");
    partition("core/composer.status-bar");
  }
  return partitions;
}

export function createWorkbenchProjection(snapshot: PublicPlacements | undefined) {
  const partitions = snapshot && partitionSnapshot(snapshot);
  const cache = new Map<string, readonly ResolvedWorkbenchRegion[]>();
  return (scope: UIPlacementScope, formFactor: UIPlacementFormFactor) => {
    const key = `${scope}/${formFactor}`;
    let regions = cache.get(key);
    if (!regions) {
      const sheet = effectiveUIPlacements(snapshot, scope);
      regions = WORKBENCH_REGIONS.map((region) =>
        resolveWorkbenchRegion(region, partitions?.get(region.id), scope, formFactor, sheet),
      );
      cache.set(key, regions);
    }
    return regions;
  };
}

export function visibleWorkbenchRegions(regions: readonly ResolvedWorkbenchRegion[]): readonly ResolvedWorkbenchRegion[] {
  return regions.filter(
    (resolved) => !(resolved.region.id === COMPOSER_STATUS_BAR_REGION && resolved.items.length === 0),
  );
}

export function withNavigationPreferences(
  regions: readonly ResolvedWorkbenchRegion[],
  overviewPrefs: readonly OverviewEntry[],
  sidebarModified: boolean,
  localDirectionBadge?: boolean,
) {
  const resolvedRegions = regions.map((resolved): ResolvedWorkbenchRegion => {
    switch (resolved.region.id) {
      case "core/overview.cards-and-sections":
        return resolveOverviewWorkbenchRegion(resolved.region, overviewPrefs);
      case "core/navigation.sidebar-pages":
        return { ...resolved, modified: sidebarModified };
      case SIDEBAR_CONVERSATIONS_REGION:
        if (localDirectionBadge === undefined) return resolved;
        // The preview, search and hidden count share the same read-only Web preference.
        return {
          ...resolved,
          items: resolved.items.map((entry) => entry.item.id === NAV_CONVERSATION_ROW_DIRECTION_BADGE
            ? { ...entry, visibility: localDirectionBadge ? "pinned" : "hidden" }
            : entry),
        };
      default:
        return resolved;
    }
  });
  const visibleRegions = visibleWorkbenchRegions(resolvedRegions);
  const regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion> = new Map(
    resolvedRegions.map((resolved) => [resolved.region.id, resolved]),
  );
  return {
    resolvedRegions,
    visibleRegions,
    regionsById,
    overviewModified: regionsById.get("core/overview.cards-and-sections")?.modified ?? false,
    activeRegion: (regionId: string) => {
      const target = regionsById.get(regionId);
      if (target && !(target.region.id === COMPOSER_STATUS_BAR_REGION && target.items.length === 0)) {
        return target;
      }
      if (regionId === COMPOSER_STATUS_BAR_REGION) {
        return regionsById.get(COMPOSER_ACTIONS_REGION) ?? visibleRegions[0] ?? resolvedRegions[0]!;
      }
      return visibleRegions[0] ?? resolvedRegions[0]!;
    },
  };
}

export function selectFeedDomains(regions: readonly ResolvedWorkbenchRegion[], filter: FeedFilter) {
  const visible = visibleWorkbenchRegions(regions);
  return WORKBENCH_DOMAINS.filter(
    (domain) => filter === "all" || filter === "modified" || filter === "hidden" || filter === domain.id,
  )
    .map((domain) => ({
      domain,
      regions: visible.filter((resolved) => {
        if (resolved.region.domain !== domain.id) return false;
        if (filter === "modified") return resolved.modified;
        if (filter === "hidden") return resolved.items.some((entry) => entry.visibility === "hidden");
        return true;
      }),
    }))
    .filter((group) => group.regions.length > 0);
}

export function reorderableOrderOf(resolved: ResolvedWorkbenchRegion) {
  const order: UIPlacementID[] = [];
  const adoptable: UIPlacementID[] = [];
  for (const entry of resolved.items) {
    if (entry.item.hostProtected || entry.item.id === MESSAGE_BACKGROUND_ACTIVITY) continue;
    if (entry.source !== "live" && entry.source !== "adoptable") continue;
    const pid = uIPlacementID(entry.item.id);
    order.push(pid);
    if (entry.source === "adoptable") adoptable.push(pid);
  }
  return { order, adoptable };
}
