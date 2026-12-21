// Inline Region Quick-Edit Popover portal anchored next to a clicked PreviewZone on the canvas.
import { useCallback, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import { Icon } from "../../../ui/icons";
import { COMPOSER_SAVED_PROMPTS_REGION } from "../../chat/composer-saved-prompt-placements";
import { supportsWorkbenchReorder } from "../interface-layout-model";
import {
  EntryDestinationPicker,
  EntryVariantPicker,
  EntryVisibilityPicker,
  hasEntryPresentationChoices,
} from "./EntryPresentationControls";
import { reorderableOrderOf } from "./projection";
import { RegionLimitStepper, visibleRegionVariants } from "./RegionEditorBody";
import { RegionIndentControls } from "./RegionIndentControls";
import { useRegionPopoverPosition } from "./useAnchorPosition";
import {
  isOverviewEntryDragSubject,
  isPlacementDragSubject,
  readDragSubjectFromTransfer,
  writeDragSubjectToTransfer,
  type DragSubject,
} from "./useCanvasDrag";
import type { WorkbenchController } from "./useWorkbenchController";
import { visibilityLabelFor, visibilityModesFor } from "./workbenchFormatters";

const PRIVATE_MODES: readonly UIPlacementVisibility[] = ["pinned", "more", "hidden"];

export interface RegionQuickPopoverProps {
  controller: WorkbenchController;
  effectiveScale: number;
}

export function RegionQuickPopover({ controller, effectiveScale }: RegionQuickPopoverProps) {
  const { navigation, layout, sidebar, status, edits } = controller;
  const {
    selection,
    fullscreen,
    inspectorOpen,
    setInspectorOpen,
    regionPopover,
    setRegionPopover,
    regionPopoverRef,
    focusRegion,
  } = navigation;
  const { assistantName, regionsById, privateResolved } = layout;
  const { navArrangement, navGroupOptions, navPageGroupOf, handlePlaceNavPage } = sidebar;
  const { canWritePlacements, canWritePrivate, canResetRegion, canResetEntry, canResetPrivate } = status;
  const {
    handleVisibilityChange,
    handleEntryDestinationChange,
    handleEntryVariantChange,
    handleResetEntry,
    handleReorder,
    handleMoveItem,
    handleVariantChange,
    handleOverviewVisibilityChange,
    handleOverviewReorder,
    handleOverviewMoveItem,
    handleResetRegion,
    handlePrivateVisibilityChange,
    handleResetPrivateSavedPrompts,
  } = edits;

  const [dragSubject, setDragSubject] = useState<DragSubject | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);

  const dismiss = useCallback(() => setRegionPopover(null), [setRegionPopover]);
  const regionPopoverCoords = useRegionPopoverPosition({
    regionPopover,
    regionPopoverRef,
    onDismiss: dismiss,
    effectiveScale,
    fullscreen,
    inspectorOpen,
  });

  const popoverIsPrivate = regionPopover?.regionId === COMPOSER_SAVED_PROMPTS_REGION;
  const popoverResolved = !popoverIsPrivate && regionPopover ? regionsById.get(regionPopover.regionId) : undefined;
  const popoverCanRender = Boolean(regionPopover && (popoverIsPrivate || popoverResolved) && typeof document !== "undefined");

  if (!popoverCanRender || !regionPopover) return null;

  const title = popoverIsPrivate
    ? t("settings-ui-layout.slot_composer_saved_prompts")
    : t(popoverResolved!.region.titleKey);
  const iconName = popoverIsPrivate ? "spark" : popoverResolved!.region.icon;
  const isModified = popoverIsPrivate ? privateResolved.modified : popoverResolved!.modified;
  const canResetPopover = popoverIsPrivate ? canResetPrivate : canResetRegion(popoverResolved!);

  const limitConfig = popoverResolved?.region.limitConfig;
  const showIndentControl = Boolean(!popoverIsPrivate && popoverResolved?.indentChoices && popoverResolved?.indent);

  const variants = popoverResolved ? visibleRegionVariants(popoverResolved) : [];

  const navOrderedPages = [
    ...navArrangement.top,
    ...navArrangement.groups.flatMap((g) => g.pages),
    ...navArrangement.more,
  ];

  return createPortal(
    <div
      ref={regionPopoverRef}
      className="uil-region-popover"
      data-testid="uil-region-popover"
      data-popover-region={regionPopover.regionId}
      role="dialog"
      aria-label={title}
      style={
        regionPopoverCoords
          ? { left: regionPopoverCoords.left, top: regionPopoverCoords.top }
          : { left: 12, top: 12, visibility: "hidden" }
      }
    >
      <div className="uil-rpop-head">
        <div className="uil-rpop-title-wrap">
          <Icon name={iconName} size={14} stroke={1.9} className="shrink-0 text-ink-2" />
          <h3 className="uil-rpop-title" title={title}>
            {title}
          </h3>
          {popoverIsPrivate && (
            <span className="uil-private-badge uil-rpop-private-badge">
              {t("settings-ui-layout.private_owner_badge", { assistant: assistantName })}
            </span>
          )}
          {isModified && (
            <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
          )}
        </div>
        <div className="uil-rpop-actions">
          {!fullscreen ? (
            <button
              type="button"
              className="uil-rpop-full-btn"
              data-testid="uil-region-popover-full"
              onClick={() => focusRegion(regionPopover.regionId, { scrollFeed: true })}
            >
              <span>{t("settings-ui-layout.popover_full_settings")}</span>
              <Icon name="cornerDownRight" size={11} stroke={2} />
            </button>
          ) : (
            <button
              type="button"
              className="uil-rpop-full-btn"
              data-testid="uil-region-popover-full"
              onClick={() => {
                setRegionPopover(null);
                setInspectorOpen(true);
              }}
            >
              <span>{t("settings-ui-layout.popover_open_inspector")}</span>
              <Icon name="sidebar" size={11} stroke={1.9} />
            </button>
          )}
          <button
            type="button"
            className="uil-rpop-reset-btn"
            data-testid="uil-region-popover-reset"
            disabled={!canResetPopover}
            onClick={() => {
              if (popoverIsPrivate) handleResetPrivateSavedPrompts();
              else if (popoverResolved) handleResetRegion(popoverResolved);
            }}
          >
            {t("settings-ui-layout.reset_slot")}
          </button>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-region-popover-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={dismiss}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>
      </div>

      {/* High-frequency region-level controls (display limit / indentation / server-offered style variants) */}
      {!popoverIsPrivate && popoverResolved && (limitConfig || showIndentControl || variants.length > 0) && (
        <div className="uil-rpop-controls">
          {limitConfig && (
            <div className="uil-rpop-control-row flex-wrap" data-testid="uil-rpop-limit">
              <span className="uil-rpop-control-label">{t(limitConfig.labelKey)}</span>
              <RegionLimitStepper resolved={popoverResolved} controller={controller} popover />
            </div>
          )}

          {showIndentControl && (
            <RegionIndentControls resolved={popoverResolved} controller={controller} popover />
          )}

          {variants.length > 0 && (
            <div className="uil-rpop-control-row" data-testid="uil-rpop-variants">
              <span className="uil-rpop-control-label">{t("settings-ui-layout.style_section")}</span>
              <div className="uil-seg uil-seg-compact" role="group" aria-label={t("settings-ui-layout.style_section")}>
                {variants.map(({ id, titleKey, descKey }) => (
                  <button
                    key={id}
                    type="button"
                    className="uil-seg-btn"
                    data-rpop-variant={id}
                    disabled={!canWritePlacements || (id !== "default" && !popoverResolved.offeredVariants.includes(id))}
                    aria-pressed={popoverResolved.variant === id}
                    title={t(descKey)}
                    onClick={() => handleVariantChange(popoverResolved.region, id)}
                  >
                    {t(titleKey)}
                  </button>
                ))}
              </div>
            </div>
          )}
        </div>
      )}

      {/* Scrollable compact entry list */}
      <div className="uil-rpop-body" data-testid="uil-rpop-list">
        {popoverIsPrivate ? (
          privateResolved.items.length === 0 ? (
            <p className="uil-rpop-empty">
              {t("settings-ui-layout.private_empty", { assistant: assistantName })}
            </p>
          ) : (
            <div className="uil-rpop-rows" role="list">
              {privateResolved.items.map((entry) => {
                const displayLabel = entry.name ? `/${entry.name}` : t("settings-ui-layout.private_loading_prompt");
                return (
                  <div
                    key={entry.id}
                    role="listitem"
                    className="uil-rpop-row"
                    data-rpop-row={entry.id}
                    data-entry-source={entry.source}
                  >
                    <div className="uil-rpop-row-main" title={entry.text || displayLabel}>
                      <Icon name="spark" size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                      <span className="uil-rpop-row-name">{displayLabel}</span>
                    </div>
                    <div
                      className="uil-seg uil-seg-compact"
                      data-disabled={!canWritePrivate ? "true" : undefined}
                      role="group"
                      aria-label={displayLabel}
                    >
                      {PRIVATE_MODES.map((mode) => (
                        <button
                          key={mode}
                          type="button"
                          className="uil-seg-btn"
                          disabled={!canWritePrivate}
                          data-rpop-vis={`${entry.id}:${mode}`}
                          aria-pressed={entry.visibility === mode}
                          onClick={() => handlePrivateVisibilityChange(entry, mode)}
                        >
                          {t(`settings-ui-layout.vis_${mode}`)}
                        </button>
                      ))}
                    </div>
                  </div>
                );
              })}
            </div>
          )
        ) : popoverResolved!.region.containerKind === "grouped_nav" ? (
          <div className="uil-rpop-rows" role="list">
            {navOrderedPages.map((page) => (
              <div key={page.k} role="listitem" className="uil-rpop-row" data-rpop-nav-row={page.k}>
                <div className="uil-rpop-row-main" title={page.label}>
                  <Icon name={page.icon} size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                  <span className="uil-rpop-row-name">{page.label}</span>
                </div>
                <select
                  className="uil-group-select"
                  data-rpop-group-select={page.k}
                  aria-label={`${page.label} · ${t("settings-ui-layout.nav_move_group_aria")}`}
                  value={navPageGroupOf(page.k)}
                  onChange={(e) => handlePlaceNavPage(page.k, { to: e.target.value })}
                >
                  {navGroupOptions.map((opt) => (
                    <option key={opt.id || "__top__"} value={opt.id}>
                      {opt.label}
                    </option>
                  ))}
                </select>
              </div>
            ))}
          </div>
        ) : popoverResolved!.items.length === 0 ? (
          <p className="uil-rpop-empty">{t(popoverResolved!.region.descKey)}</p>
        ) : (
          <div className="uil-rpop-rows" role="list">
            {(() => {
              const isOverviewCards = popoverResolved!.region.containerKind === "overview_cards";
              const popoverOrder: readonly string[] = isOverviewCards
                ? popoverResolved!.items.map((e) => e.item.id)
                : reorderableOrderOf(popoverResolved!).order;
              const showReorderInPopover =
                popoverResolved!.region.id === "core/message.process-blocks" ||
                popoverResolved!.region.id === "core/conversation.task-tray" ||
                popoverResolved!.region.id === "core/composer.status-bar";
              return popoverResolved!.items.map((entry) => {
                const { item, visibility, source } = entry;
                const canEditRow = isOverviewCards
                  ? true
                  : canWritePlacements && (source === "live" || source === "adoptable");
                const modes = visibilityModesFor(popoverResolved!.region, item);
                const orderIdx = popoverOrder.indexOf(item.id);
                const canReorderRow =
                  showReorderInPopover &&
                  !item.hostProtected &&
                  (isOverviewCards || (canWritePlacements && (source === "live" || source === "adoptable"))) &&
                  popoverOrder.length > 1 &&
                  orderIdx >= 0;
                const isDraggingRow =
                  (isPlacementDragSubject(dragSubject) && dragSubject.entryId === item.id) ||
                  (isOverviewEntryDragSubject(dragSubject) && dragSubject.entryId === item.id);
                const dropPosRow = dropTarget?.id === item.id ? dropTarget.pos : undefined;
                const isRichRow =
                  !isOverviewCards &&
                  source !== "protected" &&
                  !item.visibilityLocked &&
                  hasEntryPresentationChoices(entry);
                const hasEntrySlots = (entry.entryChoices?.slots?.length ?? 0) > 0;
                const hasEntryVariants = (entry.entryChoices?.variants?.length ?? 0) > 1;
                const entryResettable = isRichRow && canResetEntry(popoverResolved!.region, entry);
                const isRowFocused = selection.regionId === popoverResolved!.region.id && selection.itemId === item.id;
                if (isRichRow) {
                  return (
                    <div
                      key={item.id}
                      role="listitem"
                      className="uil-rpop-row uil-rpop-row-rich"
                      data-rpop-row={item.id}
                      data-entry-source={source}
                      data-focused={isRowFocused ? "true" : undefined}
                    >
                      <div className="uil-rpop-row-head">
                        <div className="uil-rpop-row-main" title={t(item.descKey)}>
                          <Icon name={item.icon} size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                          <span className="uil-rpop-row-name">{t(item.titleKey)}</span>
                          {entry.overridden && (
                            <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
                          )}
                        </div>
                        <div className="uil-rpop-row-controls">
                          {supportsWorkbenchReorder(popoverResolved!.region.id) && popoverOrder.length > 1 && orderIdx >= 0 && (
                            <div className="uil-rpop-move-group">
                              <button
                                type="button"
                                className="uil-rpop-move-btn"
                                data-rpop-move={`${item.id}:up`}
                                aria-label={t("settings-ui-layout.move_up")}
                                disabled={!canEditRow || orderIdx <= 0}
                                onClick={() => handleReorder(popoverResolved!, item.id, -1)}
                              >
                                <Icon name="arrowUp" size={11} stroke={2.1} />
                              </button>
                              <button
                                type="button"
                                className="uil-rpop-move-btn"
                                data-rpop-move={`${item.id}:down`}
                                aria-label={t("settings-ui-layout.move_down")}
                                disabled={!canEditRow || orderIdx >= popoverOrder.length - 1}
                                onClick={() => handleReorder(popoverResolved!, item.id, 1)}
                              >
                                <Icon name="arrowDown" size={11} stroke={2.1} />
                              </button>
                            </div>
                          )}
                          {entryResettable && (
                            <button
                              type="button"
                              className="uil-rpop-reset-btn"
                              data-rpop-reset-entry={item.id}
                              onClick={() => handleResetEntry(popoverResolved!.region, entry)}
                            >
                              {t("settings-ui-layout.reset_entry")}
                            </button>
                          )}
                        </div>
                      </div>
                      <div className="uil-rpop-rich-controls">
                        {hasEntrySlots ? (
                          <EntryDestinationPicker
                            entry={entry}
                            disabled={!canEditRow}
                            surface="popover"
                            onSelect={(dest) => handleEntryDestinationChange(popoverResolved!.region, entry, dest)}
                          />
                        ) : (
                          <EntryVisibilityPicker
                            region={popoverResolved!.region}
                            entry={entry}
                            disabled={!canEditRow}
                            surface="popover"
                            onSelect={(mode) => handleVisibilityChange(popoverResolved!.region, entry, mode)}
                          />
                        )}
                        {hasEntryVariants && (
                          <EntryVariantPicker
                            entry={entry}
                            disabled={!canEditRow}
                            surface="popover"
                            onSelect={(variantId) => handleEntryVariantChange(popoverResolved!.region, entry, variantId)}
                          />
                        )}
                      </div>
                    </div>
                  );
                }
                const rowSubject: DragSubject = isOverviewCards
                  ? { kind: "overview-entry", entryId: item.id }
                  : { kind: "placement", owner: "hub_public", regionId: popoverResolved!.region.id, entryId: item.id };
                const validDragForRegion = (candidate: DragSubject | null): string | null => {
                  if (isOverviewCards) {
                    return isOverviewEntryDragSubject(candidate) ? candidate.entryId : null;
                  }
                  return isPlacementDragSubject(candidate) && candidate.regionId === popoverResolved!.region.id
                    ? candidate.entryId
                    : null;
                };
                return (
                  <div
                    key={item.id}
                    role="listitem"
                    draggable={canReorderRow}
                    className="uil-rpop-row"
                    data-rpop-row={item.id}
                    data-entry-source={source}
                    data-focused={isRowFocused ? "true" : undefined}
                    data-dragging={isDraggingRow ? "true" : undefined}
                    data-drop-pos={dropPosRow}
                    onDragStart={(e) => {
                      if (!canReorderRow) return;
                      setDragSubject(rowSubject);
                      e.dataTransfer.effectAllowed = "move";
                      writeDragSubjectToTransfer(e.dataTransfer, rowSubject);
                    }}
                    onDragOver={(e) => {
                      const sourceId = validDragForRegion(dragSubject);
                      if (!canReorderRow || !sourceId || sourceId === item.id) return;
                      e.preventDefault();
                      e.dataTransfer.dropEffect = "move";
                      const rect = e.currentTarget.getBoundingClientRect();
                      const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
                      setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
                    }}
                    onDrop={(e) => {
                      if (!canReorderRow) return;
                      e.preventDefault();
                      const incoming = dragSubject ?? readDragSubjectFromTransfer(e.dataTransfer);
                      const sourceId = validDragForRegion(incoming);
                      if (sourceId && sourceId !== item.id) {
                        if (isOverviewCards) handleOverviewMoveItem(sourceId, item.id, dropPosRow ?? "before");
                        else handleMoveItem(popoverResolved!, sourceId, item.id, dropPosRow ?? "before");
                      }
                      setDragSubject(null);
                      setDropTarget(null);
                    }}
                    onDragEnd={() => {
                      setDragSubject(null);
                      setDropTarget(null);
                    }}
                  >
                    <div className="uil-rpop-row-main" title={t(item.descKey)}>
                      {showReorderInPopover && (
                        <span className="uil-rpop-grip" aria-hidden="true">
                          <Icon name="grip" size={11} />
                        </span>
                      )}
                      <Icon name={item.icon} size={13} stroke={1.85} className="shrink-0 text-ink-2" />
                      <span className="uil-rpop-row-name">{t(item.titleKey)}</span>
                      {source === "adoptable" && visibility === "hidden" && (
                        <span className="uil-new-dot" title={t("settings-ui-layout.default_hidden_hint")}>
                          {t("settings-ui-layout.new_badge")}
                        </span>
                      )}
                    </div>
                    <div className="uil-rpop-row-controls">
                      {showReorderInPopover && (
                        <div className="uil-rpop-move-group">
                          <button
                            type="button"
                            className="uil-rpop-move-btn"
                            data-rpop-move={`${item.id}:up`}
                            aria-label={t("settings-ui-layout.move_up")}
                            disabled={!canReorderRow || orderIdx <= 0}
                            onClick={() =>
                              isOverviewCards
                                ? handleOverviewReorder(item.id, -1)
                                : handleReorder(popoverResolved!, item.id, -1)
                            }
                          >
                            <Icon name="arrowUp" size={11} stroke={2.1} />
                          </button>
                          <button
                            type="button"
                            className="uil-rpop-move-btn"
                            data-rpop-move={`${item.id}:down`}
                            aria-label={t("settings-ui-layout.move_down")}
                            disabled={!canReorderRow || orderIdx >= popoverOrder.length - 1}
                            onClick={() =>
                              isOverviewCards
                                ? handleOverviewReorder(item.id, 1)
                                : handleReorder(popoverResolved!, item.id, 1)
                            }
                          >
                            <Icon name="arrowDown" size={11} stroke={2.1} />
                          </button>
                        </div>
                      )}
                      {source === "protected" || item.visibilityLocked ? (
                        <span
                          className="uil-lock-pill"
                          data-visibility-locked={item.visibilityLocked ? "true" : undefined}
                          title={t(item.protectedReasonKey ?? "settings-ui-layout.protected_float_hint")}
                        >
                          <Icon name="lock" size={11} />
                          <span>{t("settings-ui-layout.protected_short")}</span>
                        </span>
                      ) : (
                        <div
                          className="uil-seg uil-seg-compact"
                          data-disabled={!canEditRow ? "true" : undefined}
                          role="group"
                          aria-label={t(item.titleKey)}
                        >
                          {modes.map((mode) => (
                            <button
                              key={mode}
                              type="button"
                              className="uil-seg-btn"
                              disabled={!canEditRow}
                              data-rpop-vis={`${item.id}:${mode}`}
                              aria-pressed={visibility === mode}
                              onClick={() => {
                                if (isOverviewCards) handleOverviewVisibilityChange(item.id, mode);
                                else handleVisibilityChange(popoverResolved!.region, entry, mode);
                              }}
                            >
                              {visibilityLabelFor(popoverResolved!.region, mode, item.id)}
                            </button>
                          ))}
                        </div>
                      )}
                    </div>
                  </div>
                );
              });
            })()}
          </div>
        )}
      </div>
    </div>,
    document.body,
  );
}
