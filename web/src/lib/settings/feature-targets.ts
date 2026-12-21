// Unified named settings target registry and Labs discovery-window display placement resolver (#35437).
// Keeps Settings search, Labs, settled advanced settings pages, Modified-only tracking, and What's New
// pointed at the exact same destination before and after a feature's discovery window ends.
// Imported only by lazy Settings and What's New chunks so FIRST_SCREEN_BUDGET stays untouched.
import type { FeatureDecision } from "../types";
import type { SettingsCategoryId } from "./compat-routes";

export type NamedFeatureSettingsTargetId =
  | "appearance.sidebar-keep-place"
  | "agents.highlights";

export type WindowedFeatureId = "sidebar_keep_place" | "agents_highlights";

export interface NamedFeatureTargetSpec {
  /** Dotted named destination from spec/features.yaml labs_window.settings_target. */
  readonly target: NamedFeatureSettingsTargetId;
  /** Feature id in spec/features.yaml. */
  readonly featureId: WindowedFeatureId;
  /** Settings v2 category hosting the settled advanced control. */
  readonly category: Extract<SettingsCategoryId, "appearance" | "agents">;
  /** Anchor rendered on the settled advanced settings page. */
  readonly advancedAnchor: string;
  /** Anchor rendered on the Labs page while the discovery window is open (or on older hubs). */
  readonly labsAnchor: string;
  /** Canonical path when settled into its advanced destination. */
  readonly advancedPath: string;
  /** Canonical path while presented in Labs. */
  readonly labsPath: string;
  /** Legacy / settings-tool key aliases accepted by What's New links. */
  readonly aliases: readonly string[];
}

export const FEATURE_SETTINGS_TARGETS: readonly NamedFeatureTargetSpec[] = [
  {
    target: "appearance.sidebar-keep-place",
    featureId: "sidebar_keep_place",
    category: "appearance",
    advancedAnchor: "sidebar-keep-place",
    labsAnchor: "configuration-sidebar-keep-place-keep_place",
    advancedPath: "/settings/appearance#sidebar-keep-place",
    labsPath: "/settings/labs#configuration-sidebar-keep-place-keep_place",
    aliases: ["labs.sidebar_keep_place", "sidebar_keep_place"],
  },
  {
    target: "agents.highlights",
    featureId: "agents_highlights",
    category: "agents",
    advancedAnchor: "highlights",
    labsAnchor: "configuration-assistant-agents-highlights-agents_highlights",
    advancedPath: "/settings/agents#highlights",
    labsPath: "/settings/labs#configuration-assistant-agents-highlights-agents_highlights",
    aliases: ["labs.agents_highlights", "agents_highlights"],
  },
] as const;

const BY_TARGET = new Map<string, NamedFeatureTargetSpec>(
  FEATURE_SETTINGS_TARGETS.map((spec) => [spec.target, spec]),
);
const BY_FEATURE = new Map<string, NamedFeatureTargetSpec>(
  FEATURE_SETTINGS_TARGETS.map((spec) => [spec.featureId, spec]),
);
const BY_ALIAS = new Map<string, NamedFeatureTargetSpec>(
  FEATURE_SETTINGS_TARGETS.flatMap((spec) => [
    [spec.target, spec] as const,
    [spec.advancedPath, spec] as const,
    [spec.labsPath, spec] as const,
    ...spec.aliases.map((alias) => [alias, spec] as const),
  ]),
);

export type ResolvedFeaturePlacement =
  | { readonly placement: "labs"; readonly target?: NamedFeatureTargetSpec }
  | { readonly placement: "advanced"; readonly target: NamedFeatureTargetSpec };

export interface ResolvedNamedSettingsLocation {
  readonly placement: "labs" | "advanced";
  readonly category: SettingsCategoryId;
  readonly anchor: string;
  readonly path: string;
  readonly spec: NamedFeatureTargetSpec;
}

export function featureTargetById(target: string | undefined): NamedFeatureTargetSpec | undefined {
  return target ? BY_TARGET.get(target) : undefined;
}

export function featureTargetForFeature(featureId: string): NamedFeatureTargetSpec | undefined {
  return BY_FEATURE.get(featureId);
}

/** Matches a What's New setting_key or settings_path to a registered named feature target. */
export function matchNamedFeatureTarget(
  settingKey?: string,
  settingsPath?: string,
): NamedFeatureTargetSpec | undefined {
  return (settingKey ? BY_ALIAS.get(settingKey) : undefined)
    ?? (settingsPath ? BY_ALIAS.get(settingsPath) : undefined);
}

/**
 * Resolves where a feature is presented from the manager's shared display projection.
 * Only settles into advanced settings when `display_placement === "advanced"` AND `settings_target`
 * matches a destination this client hosts for that feature. Omitted fields (older hubs), unknown
 * placements, or unregistered/mismatched targets fall back cleanly to Labs.
 */
export function resolveFeaturePlacement(
  featureId: string,
  decisions?: readonly FeatureDecision[] | null,
): ResolvedFeaturePlacement {
  const spec = BY_FEATURE.get(featureId);
  const decision = decisions?.find((d) => d.id === featureId);
  const declared = decision?.settings_target ? BY_TARGET.get(decision.settings_target) : undefined;
  const target = declared && declared.featureId === featureId ? declared : undefined;
  if (decision?.display_placement === "advanced" && target) {
    return { placement: "advanced", target };
  }
  return { placement: "labs", target: target ?? spec };
}

/** Whether `featureId` still occupies Labs (window open, legacy hub, unknown placement, or unregistered target). */
export function showsFeatureInLabs(
  featureId: string,
  decisions?: readonly FeatureDecision[] | null,
): boolean {
  return resolveFeaturePlacement(featureId, decisions).placement === "labs";
}

/** Whether `target` currently hosts its settled feature in advanced Settings. */
export function isFeatureSettledAtTarget(
  target: NamedFeatureSettingsTargetId,
  decisions?: readonly FeatureDecision[] | null,
): boolean {
  const spec = BY_TARGET.get(target);
  if (!spec) return false;
  const resolved = resolveFeaturePlacement(spec.featureId, decisions);
  return resolved.placement === "advanced" && resolved.target.target === target;
}

/** Feature ids that have settled out of Labs into a registered advanced Settings destination. Their Labs cards are
 *  no longer rendered, so Labs unseen dots and seen-remnant tracking must not count them either (#35626 review). */
export function settledAdvancedFeatureIds(
  decisions?: readonly FeatureDecision[] | null,
): ReadonlySet<string> {
  const settled = new Set<string>();
  for (const spec of FEATURE_SETTINGS_TARGETS) {
    if (isFeatureSettledAtTarget(spec.target, decisions)) settled.add(spec.featureId);
  }
  return settled;
}

/** Resolves the single active Settings destination (category, anchor, path) for a registered named target. */
export function resolveNamedSettingsLocation(
  target: NamedFeatureSettingsTargetId,
  decisions?: readonly FeatureDecision[] | null,
): ResolvedNamedSettingsLocation {
  const spec = BY_TARGET.get(target)!;
  const resolved = resolveFeaturePlacement(spec.featureId, decisions);
  if (resolved.placement === "advanced") {
    return {
      placement: "advanced",
      category: spec.category,
      anchor: spec.advancedAnchor,
      path: spec.advancedPath,
      spec,
    };
  }
  return {
    placement: "labs",
    category: "labs",
    anchor: spec.labsAnchor,
    path: spec.labsPath,
    spec,
  };
}
