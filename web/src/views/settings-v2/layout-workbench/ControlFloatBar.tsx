// Notion-style 36px independent portal Floating Micro-Bar for single-control canvas quick-edit.
import { useCallback, useMemo } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import { uIPlacementID } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { getWorkbenchItem, SIDEBAR_PAGE_MANAGEMENT } from "../interface-layout-catalog";
import {
  EntryDestinationPicker,
  EntryVariantPicker,
  EntryVisibilityPicker,
  hasEntryPresentationChoices,
} from "./EntryPresentationControls";
import { parseNavPagePlacementId } from "./preview/previewShared";
import { reorderableOrderOf } from "./projection";
import { useFloatBarPosition } from "./useAnchorPosition";
import type { WorkbenchController } from "./useWorkbenchController";
import {
  formatManagementLinkText,
  formatManagementLinkTitle,
  visibilityLabelFor,
  visibilityModesFor,
} from "./workbenchFormatters";

export interface ControlFloatBarProps {
  controller: WorkbenchController;
  effectiveScale: number;
}

export function ControlFloatBar({ controller, effectiveScale }: ControlFloatBarProps) {
  const { navigation, layout, sidebar, status, edits } = controller;
  const { fullscreen, inspectorOpen, floatBar, setFloatBar, floatBarRef, workbenchRef, jumpToManagement } = navigation;
  const { assistantName, regionsById } = layout;
  const { purePages, navGroupOptions, navPageGroupOf, handlePlaceNavPage } = sidebar;
  const { canWritePlacements, canResetEntry } = status;
  const {
    handleVisibilityChange,
    handleEntryDestinationChange,
    handleEntryVariantChange,
    handleResetEntry,
    handleReorder,
    handleComposerStepOrder,
    handleOverviewVisibilityChange,
  } = edits;

  const dismiss = useCallback(() => setFloatBar(null), [setFloatBar]);

  const floatNavKey = floatBar ? parseNavPagePlacementId(floatBar.itemId) : null;
  const floatNavPage = useMemo(
    () => (floatNavKey ? purePages.find((p) => p.k === floatNavKey) : undefined),
    [floatNavKey, purePages],
  );
  const floatCatalogItem = floatBar ? getWorkbenchItem(floatBar.itemId) : undefined;
  const floatResolvedRegion = floatBar ? regionsById.get(floatBar.regionId) : undefined;
  const floatResolvedItem = floatResolvedRegion?.items.find((e) => e.item.id === floatBar?.itemId);
  const floatLabel = floatNavPage?.label ?? (floatCatalogItem ? t(floatCatalogItem.item.titleKey) : "");
  const floatManagement = floatNavKey ? SIDEBAR_PAGE_MANAGEMENT[floatNavKey] : floatCatalogItem?.item.management;
  const reanchorKey = floatResolvedItem
    ? `${floatResolvedItem.visibility}:${floatResolvedItem.slot ?? ""}:${floatResolvedItem.variant ?? ""}`
    : "";

  const floatCoords = useFloatBarPosition({
    floatBar,
    floatBarRef,
    workbenchRef,
    reanchorKey,
    onDismiss: dismiss,
    effectiveScale,
    fullscreen,
    inspectorOpen,
  });

  if (!floatBar || (!floatResolvedItem && !floatNavPage) || typeof document === "undefined") {
    return null;
  }

  const isRichEntry = Boolean(
    !floatNavKey &&
    floatResolvedRegion &&
    floatResolvedItem &&
    floatResolvedItem.source !== "protected" &&
    !floatResolvedItem.item.visibilityLocked &&
    hasEntryPresentationChoices(floatResolvedItem),
  );
  const entryWritable = Boolean(
    canWritePlacements &&
    floatResolvedItem &&
    (floatResolvedItem.source === "live" || floatResolvedItem.source === "adoptable"),
  );
  const entryResettable = Boolean(
    floatResolvedRegion && floatResolvedItem && canResetEntry(floatResolvedRegion.region, floatResolvedItem),
  );

  if (isRichEntry && floatResolvedItem && floatResolvedRegion) {
    const hasEntrySlots = (floatResolvedItem.entryChoices?.slots?.length ?? 0) > 0;
    const hasVariants = (floatResolvedItem.entryChoices?.variants?.length ?? 0) > 1;
    const slotPeers = hasEntrySlots
      ? floatResolvedRegion.items.filter(
          (row) =>
            !row.item.hostProtected &&
            (row.source === "live" || row.source === "adoptable") &&
            row.item.id !== "core/composer.open-attachments" &&
            row.visibility === floatResolvedItem.visibility &&
            (row.visibility !== "pinned" || row.slot === floatResolvedItem.slot),
        )
      : [];
    const peerIdx = slotPeers.findIndex((row) => row.item.id === floatResolvedItem.item.id);
    const showSlotStep = hasEntrySlots && floatResolvedItem.visibility === "pinned" && slotPeers.length > 1 && peerIdx >= 0;
    return createPortal(
      <div
        ref={floatBarRef}
        className="uil-float-bar uil-float-bar-rich"
        data-uil-float-bar="true"
        data-uil-float-rich="true"
        data-selected-item={floatResolvedItem.item.id}
        role="dialog"
        aria-label={floatLabel}
        data-testid="uil-quick-popover"
        style={
          floatCoords
            ? { left: floatCoords.left, top: floatCoords.top }
            : { left: 12, top: 12, visibility: "hidden" }
        }
      >
        <div className="uil-float-rich-head">
          <div className="uil-float-rich-title-wrap">
            <Icon name={floatResolvedItem.item.icon} size={13} stroke={1.9} className="shrink-0 text-ink-2" />
            <span className="uil-float-rich-title">{floatLabel}</span>
          </div>
          <div className="uil-float-rich-actions">
            {showSlotStep && (
              <div className="uil-rpop-move-group" role="group" aria-label={t("settings-ui-layout.drag_reorder_hint")}>
                <button
                  type="button"
                  className="uil-rpop-move-btn"
                  data-popover-step="prev"
                  aria-label={t("settings-ui-layout.move_earlier")}
                  title={t("settings-ui-layout.move_earlier")}
                  disabled={!entryWritable || peerIdx <= 0}
                  onClick={() => handleComposerStepOrder(floatResolvedItem.item.id, -1)}
                >
                  <Icon name="chevronLeft" size={11} stroke={2.1} />
                </button>
                <button
                  type="button"
                  className="uil-rpop-move-btn"
                  data-popover-step="next"
                  aria-label={t("settings-ui-layout.move_later")}
                  title={t("settings-ui-layout.move_later")}
                  disabled={!entryWritable || peerIdx >= slotPeers.length - 1}
                  onClick={() => handleComposerStepOrder(floatResolvedItem.item.id, 1)}
                >
                  <Icon name="chevronRight" size={11} stroke={2.1} />
                </button>
              </div>
            )}
            {entryResettable && (
              <button
                type="button"
                className="uil-float-reset"
                data-popover-reset-entry={floatResolvedItem.item.id}
                onClick={() => handleResetEntry(floatResolvedRegion.region, floatResolvedItem)}
              >
                {t("settings-ui-layout.reset_entry")}
              </button>
            )}
            {floatManagement && (
              <button
                type="button"
                className="uil-float-jump"
                data-testid="uil-popover-jump"
                title={formatManagementLinkTitle(floatManagement, assistantName)}
                onClick={() => jumpToManagement(floatManagement, floatLabel)}
              >
                <span>{formatManagementLinkText(floatManagement, assistantName, true)}</span>
                <Icon name="arrowUpRight" size={11} stroke={2} />
              </button>
            )}
            <button
              type="button"
              className="uil-float-close"
              aria-label={t("settings-ui-layout.popover_close")}
              onClick={dismiss}
            >
              <Icon name="x" size={12} stroke={2.1} />
            </button>
          </div>
        </div>

        {hasEntrySlots ? (
          <div className="uil-float-rich-row">
            <span className="uil-float-rich-label">{t("settings-ui-layout.entry_dest_label")}</span>
            <EntryDestinationPicker
              entry={floatResolvedItem}
              disabled={!entryWritable}
              surface="float"
              onSelect={(dest) => handleEntryDestinationChange(floatResolvedRegion.region, floatResolvedItem, dest)}
            />
          </div>
        ) : (
          <div className="uil-float-rich-row">
            <span className="uil-float-rich-label">{t("settings-ui-layout.inspector_placement")}</span>
            <EntryVisibilityPicker
              region={floatResolvedRegion.region}
              entry={floatResolvedItem}
              disabled={!entryWritable}
              surface="float"
              onSelect={(mode) => handleVisibilityChange(floatResolvedRegion.region, floatResolvedItem, mode)}
            />
          </div>
        )}

        {hasVariants && (
          <div className="uil-float-rich-row">
            <span className="uil-float-rich-label">{t("settings-ui-layout.entry_variant_label")}</span>
            <EntryVariantPicker
              entry={floatResolvedItem}
              disabled={!entryWritable}
              surface="float"
              onSelect={(variantId) => handleEntryVariantChange(floatResolvedRegion.region, floatResolvedItem, variantId)}
            />
          </div>
        )}
      </div>,
      document.body,
    );
  }

  return createPortal(
    <div
      ref={floatBarRef}
      className="uil-float-bar"
      data-uil-float-bar="true"
      role="dialog"
      aria-label={floatLabel}
      data-testid="uil-quick-popover"
      style={
        floatCoords
          ? { left: floatCoords.left, top: floatCoords.top }
          : { left: 12, top: 12, visibility: "hidden" }
      }
    >
      {floatNavKey ? (
        <select
          className="uil-float-group-select"
          data-testid="uil-float-group-select"
          aria-label={t("settings-ui-layout.nav_move_group_aria")}
          value={navPageGroupOf(floatNavKey)}
          onChange={(e) => handlePlaceNavPage(floatNavKey, { to: e.target.value })}
        >
          {navGroupOptions.map((opt) => (
            <option key={opt.id || "__top__"} value={opt.id}>
              {opt.label}
            </option>
          ))}
        </select>
      ) : floatResolvedItem?.source === "protected" ? (
        <span
          className="uil-float-protected"
          title={t(floatResolvedItem.item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
        >
          <Icon name="lock" size={12} />
          <span>{t("settings-ui-layout.protected_float_hint")}</span>
        </span>
      ) : floatResolvedItem?.item.visibilityLocked && floatResolvedRegion ? (
        (() => {
          const { order } = reorderableOrderOf(floatResolvedRegion);
          const idx = order.indexOf(uIPlacementID(floatResolvedItem.item.id));
          const canStep = canWritePlacements && order.length > 1 && idx >= 0;
          return (
            <div className="uil-float-protected-reorder">
              <span
                className="uil-float-protected"
                title={t(floatResolvedItem.item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
              >
                <Icon name="lock" size={12} />
                <span>{t("settings-ui-layout.protected_reorder_only_hint")}</span>
              </span>
              <div className="uil-rpop-move-group">
                <button
                  type="button"
                  className="uil-rpop-move-btn"
                  data-popover-move="up"
                  aria-label={t("settings-ui-layout.move_up")}
                  disabled={!canStep || idx <= 0}
                  onClick={() => handleReorder(floatResolvedRegion, floatResolvedItem.item.id, -1)}
                >
                  <Icon name="arrowUp" size={11} stroke={2.1} />
                </button>
                <button
                  type="button"
                  className="uil-rpop-move-btn"
                  data-popover-move="down"
                  aria-label={t("settings-ui-layout.move_down")}
                  disabled={!canStep || idx >= order.length - 1}
                  onClick={() => handleReorder(floatResolvedRegion, floatResolvedItem.item.id, 1)}
                >
                  <Icon name="arrowDown" size={11} stroke={2.1} />
                </button>
              </div>
            </div>
          );
        })()
      ) : floatResolvedItem && floatResolvedRegion ? (
        <div className="uil-float-seg" role="group" aria-label={t("settings-ui-layout.inspector_placement")}>
          {visibilityModesFor(floatResolvedRegion.region, floatResolvedItem.item).map((mode) => {
            const isOverviewFloat = floatResolvedRegion.region.id === "core/overview.cards-and-sections";
            const enabled = isOverviewFloat
              ? true
              : canWritePlacements &&
                (floatResolvedItem.source === "live" || floatResolvedItem.source === "adoptable");
            return (
              <button
                key={mode}
                type="button"
                className="uil-float-seg-btn"
                disabled={!enabled}
                data-popover-vis={mode}
                aria-pressed={floatResolvedItem.visibility === mode}
                onClick={() =>
                  isOverviewFloat
                    ? handleOverviewVisibilityChange(floatResolvedItem.item.id, mode)
                    : handleVisibilityChange(floatResolvedRegion.region, floatResolvedItem, mode)
                }
              >
                {visibilityLabelFor(floatResolvedRegion.region, mode, floatResolvedItem.item.id)}
              </button>
            );
          })}
        </div>
      ) : null}

      {floatManagement && (
        <>
          <span className="uil-float-div" aria-hidden="true" />
          <button
            type="button"
            className="uil-float-jump"
            data-testid="uil-popover-jump"
            title={formatManagementLinkTitle(floatManagement, assistantName)}
            onClick={() => jumpToManagement(floatManagement, floatLabel)}
          >
            <span>{formatManagementLinkText(floatManagement, assistantName, false)}</span>
            <Icon name="arrowUpRight" size={11} stroke={2} />
          </button>
        </>
      )}

      <span className="uil-float-div" aria-hidden="true" />
      <button
        type="button"
        className="uil-float-close"
        aria-label={t("settings-ui-layout.popover_close")}
        onClick={dismiss}
      >
        <Icon name="x" size={12} stroke={2.1} />
      </button>
    </div>,
    document.body,
  );
}
