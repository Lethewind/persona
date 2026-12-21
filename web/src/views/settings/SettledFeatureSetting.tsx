// Hosts a Labs trial once the manager's display_placement projection settles it into its declared advanced
// Settings destination (docs/architecture/feature-channels.md, #35437). Reuses the exact same ConfigurationForm
// source and feature-channel marks so 3-state semantics, optimistic locks, and release stage stay unchanged.
import { useMemo } from "react";
import type { ConfigurationSource } from "../../lib/configuration/contract";
import { agentsHighlightsLabsSource } from "../../lib/labs-agents-highlights";
import { sidebarKeepPlaceLabsSource } from "../../lib/labs-sidebar-keep-place";
import { useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import {
  featureTargetById,
  isFeatureSettledAtTarget,
  type NamedFeatureSettingsTargetId,
} from "../../lib/settings/feature-targets";
import { ConfigurationForm, FieldMarksContext } from "./configuration/ConfigurationForm";
import { useFeatureProjection } from "./FeatureChannel";

function sourceForTarget(target: NamedFeatureSettingsTargetId, manager: string): ConfigurationSource {
  switch (target) {
    case "appearance.sidebar-keep-place":
      return sidebarKeepPlaceLabsSource(manager);
    case "agents.highlights":
      return agentsHighlightsLabsSource(manager);
  }
}

export function SettledFeatureSetting({
  target,
  manager: explicitManager,
}: {
  target: NamedFeatureSettingsTargetId;
  manager?: string;
}) {
  const chosen = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = explicitManager ?? chosen ?? knownDefault;
  // The same target-manager decision projection FeatureChannel's marks use: it reads a linked manager's routed
  // /assistant when the global store holds another manager, so the settled control is not lost on manager pages.
  const { channels, marks } = useFeatureProjection(manager);
  const settled = isFeatureSettledAtTarget(target, channels?.features);
  const spec = featureTargetById(target);
  const source = useMemo(
    () => (settled && manager ? sourceForTarget(target, manager) : null),
    [settled, target, manager],
  );
  if (!settled || !spec || !source) return null;
  return (
    <div data-settings-row={spec.advancedAnchor} data-settings-target={spec.target}>
      <FieldMarksContext value={marks}>
        <ConfigurationForm source={source} embedded labCard />
      </FieldMarksContext>
    </div>
  );
}
