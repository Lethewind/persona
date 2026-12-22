// Shared adoption diff formatting helpers used exclusively by lazy-loaded RegionAdoptionDialog & OverallAdoptionDialog.
// Kept out of eager workbench chunks so FIRST_SCREEN_BUDGET stays untouched.
import { t } from "../../../i18n";
import type { RegionAdoptionChange } from "../../../lib/ui-placements-edits";
import type { WorkbenchItemDef, WorkbenchRegionDef } from "../interface-layout-catalog";
import { entryVariantLabelFor } from "./EntryPresentationControls";
import { indentAnchorLabel } from "./RegionIndentControls";
import { formatLimitTextFor, visibilityLabelFor } from "./workbenchFormatters";

export function formatAdoptionValue(
  change: RegionAdoptionChange,
  value: string | undefined,
  region: WorkbenchRegionDef | undefined,
): string {
  if (value === undefined) {
    if (change.leaf === "binding") return t("settings-ui-layout.adopt_value_unadopted");
    if (change.leaf === "limit") return t("settings-ui-layout.limit_unlimited");
    return t("settings-ui-layout.copy_diff_value_default");
  }
  if (change.leaf === "binding" || change.leaf === "visibility") {
    if (value === "pinned" || value === "more" || value === "hidden") {
      return region ? visibilityLabelFor(region, value, change.entryId) : t(`settings-ui-layout.vis_${value}`);
    }
  }
  if (change.leaf === "slot") {
    if (value === "in-composer") return t("settings-ui-layout.dest_in_composer");
    if (value === "bottom-bar") return t("settings-ui-layout.dest_bottom_bar");
  }
  if (change.leaf === "entry_variant") {
    return change.entryId ? entryVariantLabelFor(change.entryId, value) : value;
  }
  if (change.leaf === "limit") {
    const parsed = Number(value);
    if (!Number.isNaN(parsed)) {
      return region ? formatLimitTextFor(region, parsed) : t("settings-ui-layout.limit_unit", { count: parsed });
    }
  }
  if (change.leaf === "variant" && region) {
    const found = region.variants.find((v) => v.id === value);
    if (found) return t(found.titleKey);
  }
  if (change.leaf === "indent") {
    const [heading, row, anchor] = value.split(":");
    if (heading !== undefined && row !== undefined && (anchor === "disclosure" || anchor === "dot")) {
      return t("settings-ui-layout.indent_summary", {
        heading,
        row,
        anchor: indentAnchorLabel(anchor),
      });
    }
  }
  if (change.leaf === "order") {
    return t("settings-ui-layout.adopt_order_pos", { pos: value });
  }
  return value;
}

export function adoptionChangeLabel(
  change: RegionAdoptionChange,
  catalogById: ReadonlyMap<string, WorkbenchItemDef>,
): { title: string; subtitle?: string; icon?: WorkbenchItemDef["icon"] } {
  if (change.entryId) {
    const def = catalogById.get(change.entryId);
    const title = def ? t(def.titleKey) : change.entryId;
    const subtitle =
      change.leaf === "slot"
        ? t("settings-ui-layout.adopt_field_slot")
        : change.leaf === "entry_variant"
          ? t("settings-ui-layout.adopt_field_variant")
          : change.leaf === "order"
            ? t("settings-ui-layout.adopt_field_order")
            : undefined;
    return { title, subtitle, icon: def?.icon };
  }
  if (change.leaf === "limit") return { title: t("settings-ui-layout.adopt_field_limit") };
  if (change.leaf === "variant") return { title: t("settings-ui-layout.adopt_field_variant") };
  if (change.leaf === "indent") return { title: t("settings-ui-layout.adopt_field_indent") };
  return { title: change.leaf };
}
