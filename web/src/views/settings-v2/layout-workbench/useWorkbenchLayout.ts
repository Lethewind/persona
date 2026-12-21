import { useMemo, useSyncExternalStore } from "react";
import { useShownManager } from "../../../lib/manager-choice";
import { currentRoster, managerOf, onRoster } from "../../../lib/managers";
import { useOverviewPrefs } from "../../../lib/overview-card-more";
import { useSavedPromptRowSnapshot } from "../../../lib/saved-prompt-rows";
import { useSidebarRowDisplay } from "../../../lib/sidebar-display";
import { chosen, useSidebarPrefs } from "../../../lib/sidebar-pages";
import {
  usePrivateUIPlacements,
  usePrivateUIPlacementsReadOnly,
  usePublicUIPlacements,
  usePublicUIPlacementsReadOnly,
  type PublicPlacements,
} from "../../../lib/ui-placements-client";
import type { UIPlacementScope } from "../../../lib/ui-placements-wire";
import { hasRecommendedPrivateSavedPrompts, resolvePrivateSavedPromptsRegion } from "../interface-layout-model";
import { createWorkbenchProjection, selectFeedDomains, withNavigationPreferences } from "./projection";
import type { WorkbenchNavigation } from "./useWorkbenchNavigation";

export interface PendingPublicPreview {
  baseSnapshot: PublicPlacements;
  scope: UIPlacementScope;
  snapshot: PublicPlacements;
}

export function useWorkbenchLayout(
  { formFactor, effectiveScope, activeRegionId, feedFilter }: WorkbenchNavigation,
  pendingPreview: PendingPublicPreview | null = null,
) {
  const snapshot = usePublicUIPlacements();
  const displaySnapshot =
    pendingPreview &&
    pendingPreview.baseSnapshot === snapshot &&
    pendingPreview.scope === effectiveScope
      ? pendingPreview.snapshot
      : snapshot;
  const readOnlyReason = usePublicUIPlacementsReadOnly();
  const privateSnapshot = usePrivateUIPlacements();
  const privateReadOnlyReason = usePrivateUIPlacementsReadOnly();
  const sidebarPrefs = useSidebarPrefs();
  const rowDisplay = useSidebarRowDisplay();
  const localDirectionBadge = readOnlyReason && effectiveScope.startsWith("web:") ? rowDisplay.directionBadge : undefined;
  const overviewPrefs = useOverviewPrefs();
  const roster = useSyncExternalStore(onRoster, currentRoster);
  const shownManagerId = useShownManager();
  const assistantName = managerOf(roster, shownManagerId)?.name || "Persona";
  // Always send explicit editingScope so changing previewViewport never reroutes writes (#28869 Phase 12-4).
  const explicitPatchScope = effectiveScope;

  const publicWritable = !readOnlyReason && Boolean(snapshot);
  const privateWritable =
    !privateReadOnlyReason &&
    Boolean(privateSnapshot) &&
    privateSnapshot?.layout.owner.manager_id === shownManagerId;

  const hasPrivateRecommendations = useMemo(
    () => hasRecommendedPrivateSavedPrompts(privateSnapshot, effectiveScope, shownManagerId),
    [privateSnapshot, effectiveScope, shownManagerId],
  );
  const savedPromptCatalog = useSavedPromptRowSnapshot(hasPrivateRecommendations);
  const privateResolved = useMemo(
    () => resolvePrivateSavedPromptsRegion(privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId),
    [privateSnapshot, effectiveScope, savedPromptCatalog, shownManagerId],
  );
  const previewPinnedSavedPrompts = useMemo(
    () =>
      privateResolved.items
        .filter((entry) => entry.visibility === "pinned")
        .map((entry) => ({ id: entry.id, name: entry.name || entry.promptId })),
    [privateResolved.items],
  );

  const sidebarNavModified = useMemo(() => chosen(sidebarPrefs), [sidebarPrefs]);

  const projectScope = useMemo(() => createWorkbenchProjection(displaySnapshot), [displaySnapshot]);
  const projected = projectScope(effectiveScope, formFactor);
  const projection = useMemo(
    () => withNavigationPreferences(projected, overviewPrefs, sidebarNavModified, localDirectionBadge),
    [projected, overviewPrefs, sidebarNavModified, localDirectionBadge],
  );
  const { resolvedRegions, visibleRegions, regionsById, overviewModified } = projection;
  const activeResolved = projection.activeRegion(activeRegionId);
  const activeRegion = activeResolved.region;

  // Aggregate counts for topbar & feed filters.
  const privateHiddenCount = useMemo(
    () => privateResolved.items.filter((entry) => entry.visibility === "hidden").length,
    [privateResolved.items],
  );

  const totalHiddenCount = useMemo(
    () =>
      visibleRegions.reduce(
        (sum, res) => sum + res.items.filter((entry) => entry.visibility === "hidden").length,
        0,
      ) + privateHiddenCount,
    [privateHiddenCount, visibleRegions],
  );

  const modifiedRegionCount = useMemo(
    () => visibleRegions.filter((res) => res.modified).length + (privateResolved.modified ? 1 : 0),
    [privateResolved.modified, visibleRegions],
  );

  const feedDomains = useMemo(() => selectFeedDomains(resolvedRegions, feedFilter), [feedFilter, resolvedRegions]);

  const showPrivateSavedPromptsInFeed =
    feedFilter === "all" ||
    feedFilter === "chat" ||
    (feedFilter === "modified" && privateResolved.modified) ||
    (feedFilter === "hidden" && privateHiddenCount > 0);

  return {
    snapshot, displaySnapshot, privateSnapshot, sidebarPrefs, overviewPrefs, shownManagerId, assistantName,
    formFactor, effectiveScope, explicitPatchScope, readOnlyReason, privateReadOnlyReason,
    publicWritable, privateWritable, sidebarNavModified, overviewModified,
    resolvedRegions, visibleRegions, regionsById, activeResolved, activeRegion, privateResolved, previewPinnedSavedPrompts,
    totalHiddenCount, modifiedRegionCount, feedDomains, showPrivateSavedPromptsInFeed,
  };
}

export type WorkbenchLayout = ReturnType<typeof useWorkbenchLayout>;
