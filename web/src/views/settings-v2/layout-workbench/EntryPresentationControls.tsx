// Shared destination (4-way dock/overflow/hide), visibility, and entry-variant quick controls
// reused across ControlFloatBar, RegionEditorBody (Feed & Fullscreen Inspector), and RegionQuickPopover.
import { t } from "../../../i18n";
import { uIPlacementSlotID, type UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import type { WorkbenchRegionDef } from "../interface-layout-catalog";
import type { ComposerDestination, ResolvedWorkbenchItem } from "../interface-layout-model";
import { visibilityLabelFor, visibilityModesFor } from "./workbenchFormatters";

const ACTION_ICON_LABEL_VARIANTS: Readonly<Record<string, string>> = {
  icon: "settings-ui-layout.entry_var_action_icon",
  "icon-label": "settings-ui-layout.entry_var_action_icon_label",
};

const ENTRY_VARIANT_KEYS: Readonly<Record<string, Readonly<Record<string, string>>>> = {
  "core/composer.context-meter": {
    bar: "settings-ui-layout.entry_var_context_bar",
    ring: "settings-ui-layout.entry_var_context_ring",
    percent: "settings-ui-layout.entry_var_context_percent",
  },
  "core/composer.model": {
    full: "settings-ui-layout.entry_var_model_full",
    compact: "settings-ui-layout.entry_var_model_compact",
  },
  "core/composer.status-quota": {
    summary: "settings-ui-layout.entry_var_quota_summary",
    percent: "settings-ui-layout.entry_var_quota_percent",
  },
  "core/composer.status-workspace": {
    "workspace-branch": "settings-ui-layout.entry_var_workspace_full",
    branch: "settings-ui-layout.entry_var_workspace_branch",
    compact: "settings-ui-layout.entry_var_workspace_compact",
  },
  "core/composer.status-source": {
    label: "settings-ui-layout.entry_var_source_label",
    icon: "settings-ui-layout.entry_var_source_icon",
  },
  "core/composer.permission-mode": {
    label: "settings-ui-layout.entry_var_permission_label",
    compact: "settings-ui-layout.entry_var_permission_compact",
  },
  "core/message.turn-usage": {
    summary: "settings-ui-layout.entry_var_turn_usage_summary",
    compact: "settings-ui-layout.entry_var_turn_usage_compact",
  },
  "core/conversation.tasks": ACTION_ICON_LABEL_VARIANTS,
  "core/conversation.locate-in-sidebar": ACTION_ICON_LABEL_VARIANTS,
  "core/conversation.session-overview": ACTION_ICON_LABEL_VARIANTS,
  "core/conversation.files": ACTION_ICON_LABEL_VARIANTS,
  "core/conversation.new-chat": ACTION_ICON_LABEL_VARIANTS,
  "core/conversation.terminal": ACTION_ICON_LABEL_VARIANTS,
  "core/navigation.search-chats": ACTION_ICON_LABEL_VARIANTS,
  "core/navigation.open-split": ACTION_ICON_LABEL_VARIANTS,
  "core/navigation.theme": ACTION_ICON_LABEL_VARIANTS,
  "core/navigation.fullscreen": ACTION_ICON_LABEL_VARIANTS,
  "core/navigation.sidebar-spaces": {
    "icon-label": "settings-ui-layout.entry_var_spaces_icon_label",
    icon: "settings-ui-layout.entry_var_spaces_icon",
    "icon-badge": "settings-ui-layout.entry_var_spaces_icon_badge",
  },
  "core/navigation.sidebar-usage": {
    summary: "settings-ui-layout.entry_var_usage_summary",
    compact: "settings-ui-layout.entry_var_usage_compact",
    icon: "settings-ui-layout.entry_var_usage_icon",
  },
};

export function hasEntryPresentationChoices(entry: ResolvedWorkbenchItem | undefined): boolean {
  if (!entry?.entryChoices) return false;
  return (entry.entryChoices.slots?.length ?? 0) > 0 || (entry.entryChoices.variants?.length ?? 0) > 1;
}

export function entryVisibilityModesFor(
  region: WorkbenchRegionDef,
  entry: ResolvedWorkbenchItem,
): readonly UIPlacementVisibility[] {
  const choices = entry.entryChoices?.visibilities;
  if (choices?.length) return choices;
  return visibilityModesFor(region, entry.item);
}

export function entryDestinationsFor(entry: ResolvedWorkbenchItem): ComposerDestination[] {
  const choices = entry.entryChoices;
  if (!choices?.slots?.length) return [];
  const allowVis = (vis: "pinned" | "more" | "hidden") =>
    !choices.visibilities || choices.visibilities.includes(vis);
  const destinations: ComposerDestination[] = [];
  if (allowVis("pinned")) {
    if (choices.slots.includes(uIPlacementSlotID("in-composer"))) destinations.push("in-composer");
    if (choices.slots.includes(uIPlacementSlotID("bottom-bar"))) destinations.push("bottom-bar");
  }
  if (allowVis("more")) destinations.push("more");
  if (allowVis("hidden")) destinations.push("hidden");
  return destinations;
}

export function activeDestinationOf(entry: ResolvedWorkbenchItem): ComposerDestination {
  if (entry.visibility === "hidden") return "hidden";
  if (entry.visibility === "more") return "more";
  return entry.slot === "bottom-bar" ? "bottom-bar" : "in-composer";
}

export function destinationLabelFor(dest: ComposerDestination): string {
  switch (dest) {
    case "in-composer":
      return t("settings-ui-layout.dest_in_composer");
    case "bottom-bar":
      return t("settings-ui-layout.dest_bottom_bar");
    case "more":
      return t("settings-ui-layout.dest_in_plus");
    case "hidden":
      return t("settings-ui-layout.vis_hidden");
  }
}

export function entryVariantLabelFor(entryId: string, variantId: string): string {
  const key = ENTRY_VARIANT_KEYS[entryId]?.[variantId];
  return key ? t(key) : variantId;
}

function ContextMeterVariantGlyph({ variantId }: { variantId: string }) {
  if (variantId === "bar") {
    return (
      <span className="uil-meter-glyph-bar" aria-hidden="true">
        <span className="uil-meter-glyph-bar-fill" />
      </span>
    );
  }
  if (variantId === "ring") {
    return (
      <svg
        width={12}
        height={12}
        viewBox="0 0 16 16"
        fill="none"
        aria-hidden="true"
        className="uil-meter-glyph-ring"
      >
        <circle cx="8" cy="8" r="5.5" strokeWidth="2" className="uil-meter-glyph-ring-track" />
        <circle
          cx="8"
          cy="8"
          r="5.5"
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray="34.56"
          strokeDashoffset="14"
          className="uil-meter-glyph-ring-arc"
        />
      </svg>
    );
  }
  if (variantId === "percent") {
    return (
      <span className="uil-meter-glyph-pct" aria-hidden="true">
        %
      </span>
    );
  }
  return null;
}

export function EntryDestinationPicker({
  entry,
  disabled,
  surface,
  onSelect,
}: {
  entry: ResolvedWorkbenchItem;
  disabled: boolean;
  surface: "float" | "editor" | "popover";
  onSelect: (dest: ComposerDestination) => void;
}) {
  const destinations = entryDestinationsFor(entry);
  if (!destinations.length) return null;
  const active = activeDestinationOf(entry);
  const segClass = surface === "float" ? "uil-float-seg uil-float-seg-wrap" : "uil-seg uil-seg-compact uil-seg-wrap";
  const btnClass = surface === "float" ? "uil-float-seg-btn" : "uil-seg-btn";

  return (
    <div
      className={segClass}
      data-disabled={disabled ? "true" : undefined}
      role="group"
      aria-label={`${t(entry.item.titleKey)} · ${t("settings-ui-layout.entry_dest_label")}`}
    >
      {destinations.map((dest) => (
        <button
          key={dest}
          type="button"
          className={btnClass}
          disabled={disabled}
          data-popover-dest={surface === "float" ? dest : undefined}
          data-dest-btn={surface === "editor" ? `${entry.item.id}:${dest}` : undefined}
          data-rpop-dest={surface === "popover" ? `${entry.item.id}:${dest}` : undefined}
          aria-pressed={active === dest}
          onClick={() => onSelect(dest)}
        >
          {destinationLabelFor(dest)}
        </button>
      ))}
    </div>
  );
}

export function EntryVisibilityPicker({
  region,
  entry,
  disabled,
  surface,
  onSelect,
}: {
  region: WorkbenchRegionDef;
  entry: ResolvedWorkbenchItem;
  disabled: boolean;
  surface: "float" | "editor" | "popover";
  onSelect: (mode: UIPlacementVisibility) => void;
}) {
  const modes = entryVisibilityModesFor(region, entry);
  if (!modes.length) return null;
  const segClass = surface === "float" ? "uil-float-seg uil-float-seg-wrap" : "uil-seg uil-seg-compact uil-seg-wrap";
  const btnClass = surface === "float" ? "uil-float-seg-btn" : "uil-seg-btn";

  return (
    <div
      className={segClass}
      data-disabled={disabled ? "true" : undefined}
      role="group"
      aria-label={`${t(entry.item.titleKey)} · ${t("settings-ui-layout.inspector_placement")}`}
    >
      {modes.map((mode) => (
        <button
          key={mode}
          type="button"
          className={btnClass}
          disabled={disabled}
          data-popover-vis={surface === "float" ? mode : undefined}
          data-vis-btn={surface === "editor" ? `${entry.item.id}:${mode}` : undefined}
          data-rpop-vis={surface === "popover" ? `${entry.item.id}:${mode}` : undefined}
          aria-pressed={entry.visibility === mode}
          onClick={() => onSelect(mode)}
        >
          {visibilityLabelFor(region, mode, entry.item.id)}
        </button>
      ))}
    </div>
  );
}

export function EntryVariantPicker({
  entry,
  disabled,
  surface,
  onSelect,
}: {
  entry: ResolvedWorkbenchItem;
  disabled: boolean;
  surface: "float" | "editor" | "popover";
  onSelect: (variantId: string) => void;
}) {
  const variants = entry.entryChoices?.variants;
  if (!variants || variants.length < 2) return null;
  const activeVariant =
    entry.variant && variants.includes(entry.variant) ? entry.variant : variants[0];
  const isContextMeter = entry.item.id === "core/composer.context-meter";
  const segClass = surface === "float" ? "uil-float-seg uil-float-seg-wrap" : "uil-seg uil-seg-compact uil-seg-wrap";
  const btnClass = surface === "float" ? "uil-float-seg-btn uil-entry-var-btn" : "uil-seg-btn uil-entry-var-btn";

  return (
    <div
      className={segClass}
      data-disabled={disabled ? "true" : undefined}
      role="group"
      aria-label={`${t(entry.item.titleKey)} · ${t("settings-ui-layout.entry_variant_label")}`}
    >
      {variants.map((variantId) => (
        <button
          key={variantId}
          type="button"
          className={btnClass}
          disabled={disabled}
          data-popover-entry-variant={surface === "float" ? variantId : undefined}
          data-entry-variant-btn={surface === "editor" ? `${entry.item.id}:${variantId}` : undefined}
          data-rpop-entry-variant={surface === "popover" ? `${entry.item.id}:${variantId}` : undefined}
          aria-pressed={activeVariant === variantId}
          onClick={() => onSelect(variantId)}
        >
          {isContextMeter && <ContextMeterVariantGlyph variantId={variantId} />}
          <span>{entryVariantLabelFor(entry.item.id, variantId)}</span>
        </button>
      ))}
    </div>
  );
}
