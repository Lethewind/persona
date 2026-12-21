// Shared linear 40px Region Body editor used by both the Full-Site Feed and the Fullscreen Inspector.
import { useState } from "react";
import { t } from "../../../i18n";
import { Icon } from "../../../ui/icons";
import { MESSAGE_BACKGROUND_ACTIVITY } from "../../chat/message-process-blocks-placements";
import { supportsWorkbenchReorder, type ResolvedWorkbenchItem, type ResolvedWorkbenchRegion } from "../interface-layout-model";
import {
  EntryDestinationPicker,
  EntryVariantPicker,
  EntryVisibilityPicker,
  hasEntryPresentationChoices,
} from "./EntryPresentationControls";
import { RegionIndentControls } from "./RegionIndentControls";
import { SidebarPagesEditor } from "./SidebarPagesEditor";
import type { WorkbenchController } from "./useWorkbenchController";
import {
  formatLimitTextFor,
  formatManagementLinkText,
  formatManagementLinkTitle,
  VariantThumb,
  visibilityLabelFor,
  visibilityModesFor,
} from "./workbenchFormatters";

export interface RegionEditorBodyProps {
  resolved: ResolvedWorkbenchRegion;
  compact: boolean;
  onlyHidden?: boolean;
  controller: WorkbenchController;
}

export function visibleRegionVariants({ region, variant, offeredVariants }: ResolvedWorkbenchRegion) {
  if (!offeredVariants.length) return [];
  const variants = region.variants.filter(({ id }) => id === "default" || id === variant || offeredVariants.includes(id));
  return variants.length > 1 ? variants : [];
}

function limitNeighbors(options: readonly number[], limit: number | undefined) {
  const index = limit === undefined ? -1 : options.indexOf(limit);
  if (index >= 0) return { lower: options[index - 1], higher: options[index + 1] };
  if (limit === undefined || limit === 0) return { lower: options.at(-1), higher: undefined };

  const allLast = options.at(-1) === 0;
  const counts = allLast ? options.slice(0, -1) : options;
  return {
    lower: counts.findLast((count) => count < limit),
    higher: counts.find((count) => count > limit) ?? (allLast ? 0 : undefined),
  };
}

export function RegionLimitStepper({ resolved, controller, popover = false }: {
  resolved: ResolvedWorkbenchRegion;
  controller: WorkbenchController;
  popover?: boolean;
}) {
  const { region, limit, hubBacked, liveEntryIds } = resolved;
  if (!region.limitConfig) return null;
  const { options, labelKey } = region.limitConfig;
  const header = region.id === "core/conversation.header";
  const automatic = header && limit === undefined && !liveEntryIds.length;
  const editable = controller.status.canWritePlacements && hubBacked && !automatic;
  const { lower, higher } = limitNeighbors(options, limit);
  const value = limit ?? (automatic ? "auto" : "unlimited");
  const label = automatic ? t("execution.automatic")
    : limit === undefined ? t("settings-ui-layout.limit_unlimited")
    : header && limit === 0 ? `${t("settings-ui-layout.limit_all_items")} → ${t("settings-ui-layout.nav_group_more")} (0)`
    : formatLimitTextFor(region, limit);

  const step = (direction: "dec" | "inc", next: number | undefined) => (
    <button
      type="button"
      className="uil-step-btn"
      data-limit-step={popover ? undefined : direction}
      data-slot-limit-step={popover ? undefined : `${region.id}:${direction}`}
      data-rpop-limit-step={popover ? direction : undefined}
      aria-label={t(`settings-ui-layout.limit_${direction}`)}
      disabled={!editable || next === undefined}
      onClick={() => {
        if (next === undefined) return;
        if (!popover) controller.navigation.syncCanvasToRegion(region.id);
        controller.edits.handleLimitChange(region, next);
      }}
    >
      <Icon name={direction === "dec" ? "minus" : "plus"} size={11} stroke={2.2} />
    </button>
  );
  return (
    <div className="uil-stepper" role="group" aria-label={t(labelKey)}>
      {step("dec", lower)}
      <span className="uil-step-val whitespace-nowrap" data-limit-value={popover ? undefined : value} data-rpop-limit-value={popover ? value : undefined}>
        {label}
      </span>
      {step("inc", higher)}
    </div>
  );
}

export function RegionEditorBody({
  resolved,
  compact,
  onlyHidden = false,
  controller,
}: RegionEditorBodyProps) {
  const { navigation, layout, sidebar, status, adoption, edits } = controller;
  const { deckFilter, setDeckFilter, focusedItemId, syncCanvasToRegion, jumpToManagement } = navigation;
  const { assistantName } = layout;
  const { canWritePlacements, canResetEntry } = status;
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
  } = edits;

  const [dragId, setDragId] = useState<string | null>(null);
  const [dropTarget, setDropTarget] = useState<{ id: string; pos: "before" | "after" } | null>(null);

  const { region, items, variant, offeredVariants } = resolved;
  const variants = visibleRegionVariants(resolved);
  const adoptionPlan = !onlyHidden ? adoption.plansByRegion.get(region.id) : undefined;

  const hiddenCount = items.filter((e) => e.visibility === "hidden").length;
  const showOnlyHidden = onlyHidden || (compact && deckFilter === "hidden");
  const visibleItems = showOnlyHidden ? items.filter((e) => e.visibility === "hidden") : items;

  const isOverviewCards = region.containerKind === "overview_cards";
  const supportsReorder = supportsWorkbenchReorder(region.id);
  const reorderableCount = isOverviewCards
    ? items.length
    : items.filter((e) => !e.item.hostProtected && (e.source === "live" || e.source === "adoptable")).length;

  const renderActionRow = (entry: ResolvedWorkbenchItem) => {
    const { item, visibility, source } = entry;
    const isFocused = focusedItemId === item.id;
    const isLive = source === "live";
    const isAdoptable = source === "adoptable";
    const isDraggable = isOverviewCards
      ? items.length > 1
      : supportsReorder && item.id !== MESSAGE_BACKGROUND_ACTIVITY && (isLive || isAdoptable) && canWritePlacements && reorderableCount > 1;
    const isDragging = dragId === item.id;
    const dropPos = dropTarget?.id === item.id ? dropTarget.pos : undefined;
    const canEditRow = isOverviewCards ? true : canWritePlacements && (isLive || isAdoptable);
    const isRichRow =
      !isOverviewCards &&
      source !== "protected" &&
      !item.visibilityLocked &&
      hasEntryPresentationChoices(entry);
    const hasEntrySlots = (entry.entryChoices?.slots?.length ?? 0) > 0;
    const hasEntryVariants = (entry.entryChoices?.variants?.length ?? 0) > 1;
    const entryResettable = isRichRow && canResetEntry(region, entry);

    if (isRichRow) {
      return (
        <div
          key={item.id}
          role="listitem"
          draggable={isDraggable}
          className="uil-linear-row uil-linear-row-rich"
          data-deck-row={item.id}
          data-entry-source={source}
          data-entry-rich="true"
          data-focused={isFocused ? "true" : undefined}
          data-dragging={isDragging ? "true" : undefined}
          data-drop-pos={dropPos}
          onDragStart={(e) => {
            if (!isDraggable) return;
            setDragId(item.id);
            e.dataTransfer.effectAllowed = "move";
            e.dataTransfer.setData("text/plain", item.id);
          }}
          onDragOver={(e) => {
            if (!isDraggable || !dragId || dragId === item.id) return;
            e.preventDefault();
            e.dataTransfer.dropEffect = "move";
            const rect = e.currentTarget.getBoundingClientRect();
            const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
            setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
          }}
          onDrop={(e) => {
            if (!isDraggable) return;
            e.preventDefault();
            const sourceId = dragId || e.dataTransfer.getData("text/plain");
            if (sourceId && sourceId !== item.id) {
              syncCanvasToRegion(region.id);
              handleMoveItem(resolved, sourceId, item.id, dropPos ?? "before");
            }
            setDragId(null);
            setDropTarget(null);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropTarget(null);
          }}
        >
          <div className="uil-linear-row-top">
            <div className="uil-linear-main" title={t(item.descKey)}>
              {supportsReorder && (
                <button
                  type="button"
                  className="uil-drag-handle"
                  disabled={!isDraggable}
                  aria-label={t("settings-ui-layout.drag_reorder_hint")}
                  title={t("settings-ui-layout.drag_reorder_hint")}
                  onKeyDown={(e) => {
                    if (!isDraggable) return;
                    if (e.key === "ArrowUp") {
                      e.preventDefault();
                      syncCanvasToRegion(region.id);
                      handleReorder(resolved, item.id, -1);
                    } else if (e.key === "ArrowDown") {
                      e.preventDefault();
                      syncCanvasToRegion(region.id);
                      handleReorder(resolved, item.id, 1);
                    }
                  }}
                >
                  <Icon name="grip" size={12} />
                </button>
              )}
              <span className="uil-linear-icon">
                <Icon name={item.icon} size={14} stroke={1.85} />
              </span>
              <span className="uil-linear-name">{t(item.titleKey)}</span>
              {entry.overridden && (
                <span className="uil-modified-dot" title={t("settings-ui-layout.feed_modified_badge")} />
              )}
              {isAdoptable && visibility === "hidden" && (
                <span
                  className="uil-new-dot"
                  data-default-hidden-badge={item.id}
                  title={t("settings-ui-layout.default_hidden_hint")}
                >
                  {t("settings-ui-layout.new_badge")}
                </span>
              )}
              {!compact && <span className="uil-linear-sub">{t(item.descKey)}</span>}
            </div>

            <div className="uil-linear-rich-actions">
              {entryResettable && (
                <button
                  type="button"
                  className="uil-subtle-btn uil-entry-reset-btn"
                  data-entry-reset={item.id}
                  onClick={() => {
                    syncCanvasToRegion(region.id);
                    handleResetEntry(region, entry);
                  }}
                >
                  {t("settings-ui-layout.reset_entry")}
                </button>
              )}
              {item.management && (
                <button
                  type="button"
                  className="uil-setting-link"
                  data-jump-setting={item.management.route.category}
                  title={formatManagementLinkTitle(item.management, assistantName)}
                  onClick={() => jumpToManagement(item.management!, t(item.titleKey))}
                >
                  <span>{formatManagementLinkText(item.management, assistantName, compact)}</span>
                  <Icon name="arrowUpRight" size={11} stroke={2} />
                </button>
              )}
            </div>
          </div>

          <div className="uil-entry-pres-bar">
            {hasEntrySlots ? (
              <div className="uil-entry-pres-group">
                <span className="uil-entry-pres-label">{t("settings-ui-layout.entry_dest_label")}</span>
                <EntryDestinationPicker
                  entry={entry}
                  disabled={!canEditRow}
                  surface="editor"
                  onSelect={(dest) => {
                    syncCanvasToRegion(region.id);
                    handleEntryDestinationChange(region, entry, dest);
                  }}
                />
              </div>
            ) : (
              <div className="uil-entry-pres-group">
                <span className="uil-entry-pres-label">{t("settings-ui-layout.inspector_placement")}</span>
                <EntryVisibilityPicker
                  region={region}
                  entry={entry}
                  disabled={!canEditRow}
                  surface="editor"
                  onSelect={(mode) => {
                    syncCanvasToRegion(region.id);
                    handleVisibilityChange(region, entry, mode);
                  }}
                />
              </div>
            )}
            {hasEntryVariants && (
              <div className="uil-entry-pres-group">
                <span className="uil-entry-pres-label">{t("settings-ui-layout.entry_variant_label")}</span>
                <EntryVariantPicker
                  entry={entry}
                  disabled={!canEditRow}
                  surface="editor"
                  onSelect={(variantId) => {
                    syncCanvasToRegion(region.id);
                    handleEntryVariantChange(region, entry, variantId);
                  }}
                />
              </div>
            )}
          </div>
        </div>
      );
    }

    return (
      <div
        key={item.id}
        role="listitem"
        draggable={isDraggable}
        className="uil-linear-row"
        data-deck-row={item.id}
        data-entry-source={source}
        data-focused={isFocused ? "true" : undefined}
        data-dragging={isDragging ? "true" : undefined}
        data-drop-pos={dropPos}
        onDragStart={(e) => {
          if (!isDraggable) return;
          setDragId(item.id);
          e.dataTransfer.effectAllowed = "move";
          e.dataTransfer.setData("text/plain", item.id);
        }}
        onDragOver={(e) => {
          if (!isDraggable || !dragId || dragId === item.id) return;
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          const rect = e.currentTarget.getBoundingClientRect();
          const pos: "before" | "after" = e.clientY < rect.top + rect.height / 2 ? "before" : "after";
          setDropTarget((prev) => (prev && prev.id === item.id && prev.pos === pos ? prev : { id: item.id, pos }));
        }}
        onDrop={(e) => {
          if (!isDraggable) return;
          e.preventDefault();
          const sourceId = dragId || e.dataTransfer.getData("text/plain");
          if (sourceId && sourceId !== item.id) {
            syncCanvasToRegion(region.id);
            if (isOverviewCards) handleOverviewMoveItem(sourceId, item.id, dropPos ?? "before");
            else handleMoveItem(resolved, sourceId, item.id, dropPos ?? "before");
          }
          setDragId(null);
          setDropTarget(null);
        }}
        onDragEnd={() => {
          setDragId(null);
          setDropTarget(null);
        }}
      >
        {/* Column 1: Drag handle + Icon + Concise Name */}
        <div className="uil-linear-main" title={t(item.descKey)}>
          {supportsReorder && <button
            type="button"
            className="uil-drag-handle"
            disabled={!isDraggable}
            aria-label={t("settings-ui-layout.drag_reorder_hint")}
            title={t("settings-ui-layout.drag_reorder_hint")}
            onKeyDown={(e) => {
              if (!isDraggable) return;
              if (e.key === "ArrowUp") {
                e.preventDefault();
                syncCanvasToRegion(region.id);
                if (isOverviewCards) handleOverviewReorder(item.id, -1);
                else handleReorder(resolved, item.id, -1);
              } else if (e.key === "ArrowDown") {
                e.preventDefault();
                syncCanvasToRegion(region.id);
                if (isOverviewCards) handleOverviewReorder(item.id, 1);
                else handleReorder(resolved, item.id, 1);
              }
            }}
          >
            <Icon name="grip" size={12} />
          </button>}
          <span className="uil-linear-icon">
            <Icon name={item.icon} size={14} stroke={1.85} />
          </span>
          <span className="uil-linear-name">{t(item.titleKey)}</span>
          {isAdoptable && visibility === "hidden" && (
            <span
              className="uil-new-dot"
              data-default-hidden-badge={item.id}
              title={t("settings-ui-layout.default_hidden_hint")}
            >
              {t("settings-ui-layout.new_badge")}
            </span>
          )}
          {!compact && <span className="uil-linear-sub">{t(item.descKey)}</span>}
        </div>

        {/* Column 2: Honest container-archetype placement switch (or host-protected lock) */}
        <div className="uil-linear-state">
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
              {visibilityModesFor(region, item).map((mode) => (
                <button
                  key={mode}
                  type="button"
                  className="uil-seg-btn"
                  disabled={!canEditRow}
                  data-vis-btn={`${item.id}:${mode}`}
                  aria-pressed={visibility === mode}
                  onClick={() => {
                    syncCanvasToRegion(region.id);
                    if (isOverviewCards) handleOverviewVisibilityChange(item.id, mode);
                    else handleVisibilityChange(region, entry, mode);
                  }}
                >
                  {visibilityLabelFor(region, mode, item.id)}
                </button>
              ))}
            </div>
          )}
        </div>

        {/* Column 3: Fixed-width named settings/capability management jump column (zero pseudo switches) */}
        <div className="uil-setting-col">
          {item.management && (
            <button
              type="button"
              className="uil-setting-link"
              data-jump-setting={item.management.route.category}
              title={formatManagementLinkTitle(item.management, assistantName)}
              onClick={() => jumpToManagement(item.management!, t(item.titleKey))}
            >
              <span>{formatManagementLinkText(item.management, assistantName, compact)}</span>
              <Icon name="arrowUpRight" size={11} stroke={2} />
            </button>
          )}
        </div>
      </div>
    );
  };

  return (
    <>
      {/* Restrained single-region grouped recommendation update banner (shown only when effective diffs exist) */}
      {adoptionPlan && adoptionPlan.changes.length > 0 && (
        <div
          className="uil-adopt-banner"
          data-testid="uil-region-adopt-banner"
          data-adopt-region={region.id}
        >
          <div className="uil-adopt-banner-copy">
            <Icon name="spark" size={13} stroke={1.9} className="shrink-0 text-accent-ink" />
            <div className="uil-adopt-banner-text">
              <span className="uil-adopt-banner-title">
                {t("settings-ui-layout.adopt_banner_title", { count: adoptionPlan.changes.length })}
              </span>
              <span className="uil-adopt-banner-meta">
                {adoptionPlan.safeCount > 0 && (
                  <span>{t("settings-ui-layout.adopt_banner_safe", { count: adoptionPlan.safeCount })}</span>
                )}
                {adoptionPlan.safeCount > 0 && adoptionPlan.overrideCount > 0 && (
                  <span aria-hidden="true">·</span>
                )}
                {adoptionPlan.overrideCount > 0 && (
                  <span>{t("settings-ui-layout.adopt_banner_custom_kept", { count: adoptionPlan.overrideCount })}</span>
                )}
              </span>
            </div>
          </div>
          <button
            type="button"
            className="uil-adopt-review-btn"
            data-testid="uil-region-adopt-trigger"
            data-adopt-trigger={region.id}
            onClick={() => adoption.expand(region.id)}
          >
            {t("settings-ui-layout.adopt_review_btn")}
          </button>
        </div>
      )}

      {/* Compact 1-row visual style thumbnails */}
      {!onlyHidden && variants.length > 0 && (
        <div
          className="uil-inspector-block"
          data-testid={compact ? "uil-variants-section" : `uil-variants-${region.id}`}
        >
          <div className="uil-block-label">{t("settings-ui-layout.style_section")}</div>
          <div className="uil-style-strip">
            {variants.map(({ id, titleKey, descKey, thumb }) => {
              const selected = variant === id;
              return (
                <button
                  key={id}
                  type="button"
                  className="uil-style-chip"
                  disabled={!canWritePlacements || (id !== "default" && !offeredVariants.includes(id))}
                  aria-pressed={selected}
                  data-variant-card={id}
                  data-slot-variant={`${region.id}:${id}`}
                  data-selected={selected ? "true" : undefined}
                  title={t(descKey)}
                  onClick={() => {
                    syncCanvasToRegion(region.id);
                    handleVariantChange(region, id);
                  }}
                >
                  <VariantThumb kind={thumb} />
                  <span className="uil-style-chip-label">{t(titleKey)}</span>
                </button>
              );
            })}
          </div>
        </div>
      )}

      {/* Compact single-row display limit stepper */}
      {!onlyHidden && region.limitConfig && (
        <div className="uil-limit-row" data-testid={compact ? "uil-limit-control" : `uil-limit-${region.id}`}>
          <span className="uil-limit-row-label">{t(region.limitConfig.labelKey)}</span>
          <RegionLimitStepper resolved={resolved} controller={controller} />
        </div>
      )}

      {/* Scoped list indentation controls (shown only when Hub declares indent_choices for this scope & region) */}
      {!onlyHidden && resolved.indentChoices && resolved.indent && (
        <RegionIndentControls resolved={resolved} controller={controller} />
      )}

      {/* Archetype 1: Grouped Navigation (`core/navigation.sidebar-pages`) */}
      {region.containerKind === "grouped_nav" ? (
        !onlyHidden && (
          <SidebarPagesEditor
            regionId={region.id}
            compact={compact}
            assistantName={assistantName}
            focusedItemId={focusedItemId}
            sidebar={sidebar}
            syncCanvasToRegion={syncCanvasToRegion}
            jumpToManagement={jumpToManagement}
          />
        )
      ) : (
        items.length > 0 && (
          <div
            className="uil-list-section"
            data-testid={compact ? "uil-placements-section" : `uil-placements-${region.id}`}
          >
            {compact && (
              <div className="uil-list-head">
                <span className="uil-block-label">{t("settings-ui-layout.deck_placements_title")}</span>
                <div className="uil-filter-tabs" role="group" aria-label={t("settings-ui-layout.deck_placements_title")}>
                  <button
                    type="button"
                    className="uil-filter-tab"
                    data-deck-filter="all"
                    aria-pressed={deckFilter === "all"}
                    onClick={() => setDeckFilter("all")}
                  >
                    {t("settings-ui-layout.filter_all")}
                  </button>
                  <button
                    type="button"
                    className="uil-filter-tab"
                    data-deck-filter="hidden"
                    aria-pressed={deckFilter === "hidden"}
                    onClick={() => setDeckFilter("hidden")}
                  >
                    {t("settings-ui-layout.filter_hidden", { count: hiddenCount })}
                  </button>
                </div>
              </div>
            )}

            {visibleItems.length === 0 ? (
              <p className="uil-empty-note">{t("settings-ui-layout.filter_empty")}</p>
            ) : (
              (() => {
                const hasSlotSections =
                  !showOnlyHidden &&
                  region.containerKind === "ordered_with_more" &&
                  visibleItems.some((e) => (e.entryChoices?.slots?.length ?? 0) > 0);
                const hasOverflowSections =
                  !showOnlyHidden &&
                  region.containerKind === "ordered_with_more" &&
                  visibleItems.some((e) => e.visibility === "more" || e.item.defaultVisibility === "more");

                if (!hasSlotSections && !hasOverflowSections) {
                  return (
                    <div className="uil-linear-list" role="list">
                      {visibleItems.map(renderActionRow)}
                    </div>
                  );
                }

                if (hasSlotSections) {
                  const inComposerList: ResolvedWorkbenchItem[] = [];
                  const bottomBarList: ResolvedWorkbenchItem[] = [];
                  const moreList: ResolvedWorkbenchItem[] = [];
                  const hiddenList: ResolvedWorkbenchItem[] = [];
                  for (const entry of visibleItems) {
                    if (entry.visibility === "more") moreList.push(entry);
                    else if (entry.visibility === "hidden") hiddenList.push(entry);
                    else if (entry.slot === "bottom-bar") bottomBarList.push(entry);
                    else inComposerList.push(entry);
                  }
                  const slotSections = [
                    { key: "in-composer", label: t("settings-ui-layout.dest_in_composer"), items: inComposerList },
                    { key: "bottom-bar", label: t("settings-ui-layout.dest_bottom_bar"), items: bottomBarList },
                    { key: "more", label: t("settings-ui-layout.dest_in_plus"), items: moreList },
                    { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
                  ].filter((sec) => sec.items.length > 0);

                  return (
                    <div className="uil-nav-groups" data-testid="uil-action-sections">
                      {slotSections.map((sec) => (
                        <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                          <div className="uil-nav-group-head">
                            <span className="uil-nav-group-name">{sec.label}</span>
                            <span className="uil-nav-group-count">{sec.items.length}</span>
                          </div>
                          <div className="uil-linear-list" role="list">
                            {sec.items.map(renderActionRow)}
                          </div>
                        </div>
                      ))}
                    </div>
                  );
                }

                const pinnedList: ResolvedWorkbenchItem[] = [];
                const moreList: ResolvedWorkbenchItem[] = [];
                const hiddenList: ResolvedWorkbenchItem[] = [];
                for (const entry of visibleItems) {
                  if (entry.visibility === "pinned") pinnedList.push(entry);
                  else if (entry.visibility === "more") moreList.push(entry);
                  else hiddenList.push(entry);
                }
                const sections = [
                  { key: "pinned", label: t("settings-ui-layout.section_exposed"), items: pinnedList },
                  { key: "more", label: t("settings-ui-layout.section_in_more"), items: moreList },
                  { key: "hidden", label: t("settings-ui-layout.section_hidden"), items: hiddenList },
                ].filter((sec) => sec.items.length > 0);

                return (
                  <div className="uil-nav-groups" data-testid="uil-action-sections">
                    {sections.map((sec) => (
                      <div key={sec.key} className="uil-nav-group-sec" data-action-section={sec.key}>
                        <div className="uil-nav-group-head">
                          <span className="uil-nav-group-name">{sec.label}</span>
                          <span className="uil-nav-group-count">{sec.items.length}</span>
                        </div>
                        <div className="uil-linear-list" role="list">
                          {sec.items.map(renderActionRow)}
                        </div>
                      </div>
                    ))}
                  </div>
                );
              })()
            )}
          </div>
        )
      )}
    </>
  );
}
