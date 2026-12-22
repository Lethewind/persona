// Settings v2 › Interface Layout Workbench (#28869 Phase 10-5 / 12-2 / 12-3 / 12-6).
// Thin lazy-loaded composition shell backed by layout-workbench controller hooks, modular views,
// scene-lazy preview canvas, unified canvas drag context, single-edit undo toast, and modular stylesheets.
import { Suspense, useCallback } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { COMPACT_FOCUS_PRESET_ID } from "../../lib/ui-placements-edits";
import { Icon } from "../../ui/icons";
import { useTheme } from "../theme";
import { ControlFloatBar } from "./layout-workbench/ControlFloatBar";
import { RegionQuickPopover } from "./layout-workbench/RegionQuickPopover";
import { UndoToast } from "./layout-workbench/UndoToast";
import { useStageScale } from "./layout-workbench/useStageScale";
import { useWorkbenchController } from "./layout-workbench/useWorkbenchController";
import { scopeLabelFor, type InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";
import { HistoryRestoreContext } from "./layout-workbench/useWorkbenchRestore";
import { WorkbenchFeed } from "./layout-workbench/WorkbenchFeed";
import { WorkbenchInspector } from "./layout-workbench/WorkbenchInspector";
import { WorkbenchStage } from "./layout-workbench/WorkbenchStage";
import { WorkbenchStatusBanner } from "./layout-workbench/WorkbenchStatusBanner";
import { WorkbenchToolbar } from "./layout-workbench/WorkbenchToolbar";
import "./interface-layout.css";

const RegionAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/RegionAdoptionDialog").then((m) => m.RegionAdoptionDialog),
);

const OverallAdoptionDialog = lazyPage(() =>
  import("./layout-workbench/OverallAdoptionDialog").then((m) => m.OverallAdoptionDialog),
);

const PresetApplyDialog = lazyPage(() =>
  import("./layout-workbench/PresetApplyDialog").then((m) => m.PresetApplyDialog),
);

export type { InterfaceLayoutPageProps } from "./layout-workbench/useWorkbenchNavigation";

export function InterfaceLayoutPage({ onNavigate }: InterfaceLayoutPageProps) {
  const controller = useWorkbenchController({ onNavigate });
  const { navigation, layout, sidebar, restore, status, undo, protectedUndo, adoption, overallAdoption, preset, edits } = controller;
  const {
    formFactor,
    scene,
    fullscreen,
    inspectorOpen,
    showHidden,
    activeRegionId,
    focusedItemId,
    setFloatBar,
    setRegionPopover,
    workbenchRef,
    handleSelectZone,
    handleSelectItem,
  } = navigation;
  const { assistantName, readOnlyReason, regionsById, previewPinnedSavedPrompts } = layout;
  const { navArrangement } = sidebar;
  const { canWritePlacements, conflictNotice, dismissConflict } = status;

  const liveTheme = useTheme();
  const previewDark =
    liveTheme === "dark" ||
    (liveTheme === "system" &&
      typeof document !== "undefined" &&
      document.documentElement.classList.contains("dark"));

  const handleCanvasInteractStart = useCallback(() => {
    setFloatBar(null);
    setRegionPopover(null);
  }, [setFloatBar, setRegionPopover]);

  const {
    stageViewportRef,
    baseW,
    baseH,
    effectiveScale,
    pan,
    scaledW,
    scaledH,
    zoomPercent,
    isViewModified,
    stepZoom,
    zoomByFactor,
    setPan,
    applyPinchTransform,
    resetView,
  } = useStageScale({
    formFactor,
    fullscreen,
    inspectorOpen,
    scene,
    onInteractStart: handleCanvasInteractStart,
  });

  const handleRestore = useCallback(() => {
    void protectedUndo.execute();
  }, [protectedUndo]);

  const handleStageSelectItem = useCallback(
    (regionId: string, itemId: string, anchor: HTMLElement | null) => {
      if (regionId === "core/message.process-blocks" && itemId === "core/message.background-activity") {
        edits.handleToggleBackgroundActivity(anchor);
        return;
      }
      handleSelectItem(regionId, itemId, anchor);
    },
    [edits, handleSelectItem],
  );

  const statusBannerEl = (
    <>
      <WorkbenchStatusBanner
        readOnlyReason={readOnlyReason}
        conflictNotice={conflictNotice}
        onDismissConflict={dismissConflict}
      />
      {!readOnlyReason && protectedUndo.available && (() => {
        const presetId = protectedUndo.available.preset_id;
        const isPresetUndo = Boolean(presetId);
        const hintKey =
          presetId === COMPACT_FOCUS_PRESET_ID
            ? "settings-ui-layout.protected_undo_preset_compact_focus_hint"
            : isPresetUndo
              ? "settings-ui-layout.protected_undo_preset_generic_hint"
              : "settings-ui-layout.protected_undo_hint";
        const btnKey = isPresetUndo
          ? "settings-ui-layout.protected_undo_preset_btn"
          : "settings-ui-layout.protected_undo_btn";
        return (
          <div
            className="uil-status-banner uil-protected-undo-banner"
            role="status"
            data-testid="uil-protected-undo-banner"
            data-protected-undo-revision={protectedUndo.available.revision}
            data-protected-undo-preset={presetId ?? undefined}
          >
            <Icon name="undo" size={14} className="shrink-0 text-accent-ink" />
            <span className="uil-protected-undo-copy">
              <span>{t(hintKey)}</span>
              {protectedUndo.available.scopes && protectedUndo.available.scopes.length > 0 && (
                <span className="uil-protected-undo-scopes">
                  {protectedUndo.available.scopes.map((scope) => (
                    <span key={scope} className="uil-pop-scope-pill" data-protected-undo-scope={scope}>
                      {scopeLabelFor(scope)}
                    </span>
                  ))}
                </span>
              )}
            </span>
            <button
              type="button"
              className="uil-protected-undo-btn ml-auto"
              data-testid="uil-protected-undo-btn"
              disabled={!canWritePlacements || protectedUndo.undoing}
              onClick={handleRestore}
            >
              <Icon name="undo" size={12} stroke={2} />
              <span>
                {protectedUndo.undoing
                  ? t("settings-ui-layout.undo_in_progress")
                  : t(btnKey)}
              </span>
            </button>
          </div>
        );
      })()}
      {overallAdoption.canShowBanner && (
        <div
          className="uil-status-banner uil-overall-adopt-banner"
          role="status"
          data-testid="uil-overall-adopt-banner"
          data-overall-adopt-digest={overallAdoption.plan.recommendationDigest}
          data-overall-adopt-scope={overallAdoption.plan.scope}
          data-overall-adopt-total={overallAdoption.plan.totalChanges}
        >
          <Icon name="spark" size={14} className="shrink-0 text-accent-ink" />
          <div className="uil-overall-adopt-copy">
            <span className="uil-overall-adopt-title">
              {t("settings-ui-layout.overall_adopt_banner_title", {
                count: overallAdoption.plan.totalChanges,
              })}
            </span>
            <span className="uil-overall-adopt-meta">
              <span>
                {t("settings-ui-layout.overall_adopt_banner_regions", {
                  count: overallAdoption.plan.regions.length,
                })}
              </span>
              {overallAdoption.plan.safeCount > 0 && (
                <>
                  <span aria-hidden="true">·</span>
                  <span>
                    {t("settings-ui-layout.adopt_banner_safe", {
                      count: overallAdoption.plan.safeCount,
                    })}
                  </span>
                </>
              )}
              {overallAdoption.plan.overrideCount > 0 && (
                <>
                  <span aria-hidden="true">·</span>
                  <span>
                    {t("settings-ui-layout.adopt_banner_custom_kept", {
                      count: overallAdoption.plan.overrideCount,
                    })}
                  </span>
                </>
              )}
            </span>
          </div>
          <div className="uil-overall-adopt-actions ml-auto">
            <button
              type="button"
              className="uil-adopt-review-btn"
              data-testid="uil-overall-adopt-trigger"
              disabled={!canWritePlacements || status.busy}
              aria-haspopup="dialog"
              onClick={overallAdoption.expand}
            >
              {t("settings-ui-layout.overall_adopt_review_btn")}
            </button>
            <button
              type="button"
              className="uil-subtle-btn uil-overall-adopt-dismiss-btn"
              data-testid="uil-overall-adopt-dismiss"
              disabled={status.busy}
              onClick={overallAdoption.dismiss}
            >
              {t("settings-ui-layout.overall_adopt_dismiss_btn")}
            </button>
          </div>
        </div>
      )}
    </>
  );

  const topbarEl = (
    <WorkbenchToolbar
      controller={controller}
      previewDark={previewDark}
      effectiveScale={effectiveScale}
      zoomPercent={zoomPercent}
      isViewModified={isViewModified}
      onStepZoom={stepZoom}
      onResetView={resetView}
    />
  );

  const stageEl = (
    <WorkbenchStage
      stageViewportRef={stageViewportRef}
      previewDark={previewDark}
      baseW={baseW}
      baseH={baseH}
      effectiveScale={effectiveScale}
      pan={pan}
      scaledW={scaledW}
      scaledH={scaledH}
      zoomPercent={zoomPercent}
      assistantName={assistantName}
      formFactor={formFactor}
      scene={scene}
      regionsById={regionsById}
      navArrangement={navArrangement}
      activeRegionId={activeRegionId}
      focusedItemId={focusedItemId}
      showHidden={showHidden}
      pinnedSavedPrompts={previewPinnedSavedPrompts}
      canWritePlacements={canWritePlacements}
      onComposerDrop={edits.handleCanvasComposerDrop}
      onComposerStepOrder={edits.handleComposerStepOrder}
      onComposerSwitchSlot={edits.handleComposerSwitchSlot}
      onPanChange={setPan}
      onZoomByFactor={zoomByFactor}
      onPinchTransform={applyPinchTransform}
      onInteractStart={handleCanvasInteractStart}
      onSelectZone={handleSelectZone}
      onSelectItem={handleStageSelectItem}
    />
  );

  const workbenchContent = (
    <HistoryRestoreContext.Provider value={restore.historyContext}>
      <div
        ref={workbenchRef}
        className="uil-root"
        data-interface-layout-page=""
        data-uil-fullscreen={fullscreen ? "true" : undefined}
        data-testid="interface-layout-page"
      >
        {fullscreen ? (
          <div className="uil-fs-shell">
            {topbarEl}
            {statusBannerEl}
            <div className="uil-fs-body">
              <div className="uil-fs-stage-col">{stageEl}</div>
              {inspectorOpen && (
                <aside className="uil-fs-inspector-col">
                  <WorkbenchInspector controller={controller} />
                </aside>
              )}
            </div>
          </div>
        ) : (
          <>
            {statusBannerEl}
            <div className="uil-workbench">
              {topbarEl}
              {stageEl}
            </div>
            <WorkbenchFeed controller={controller} />
          </>
        )}
      </div>
    </HistoryRestoreContext.Provider>
  );

  const overlays = (
    <>
      <ControlFloatBar controller={controller} effectiveScale={effectiveScale} />
      <RegionQuickPopover controller={controller} effectiveScale={effectiveScale} />
      <UndoToast
        item={undo.pending}
        undoing={undo.undoing}
        onUndo={() => void undo.execute()}
        onDismiss={undo.dismiss}
      />
      {adoption.activePlan && adoption.activeResolved && (
        <Suspense fallback={null}>
          <RegionAdoptionDialog
            plan={adoption.activePlan}
            resolved={adoption.activeResolved}
            canWrite={canWritePlacements}
            busy={status.busy}
            onConfirm={(plan, selectedKeys) => void adoption.confirmAdoption(plan, selectedKeys)}
            onCancel={adoption.closePreview}
          />
        </Suspense>
      )}
      {overallAdoption.open && (
        <Suspense fallback={null}>
          <OverallAdoptionDialog
            plan={overallAdoption.plan}
            regionsById={regionsById}
            canWrite={canWritePlacements}
            busy={status.busy}
            conflictNotice={overallAdoption.conflictNotice}
            onConfirm={(plan, selectedKeys) => void overallAdoption.confirm(plan, selectedKeys)}
            onCancel={overallAdoption.closePreview}
          />
        </Suspense>
      )}
      {preset.open && (
        <Suspense fallback={null}>
          <PresetApplyDialog
            plan={preset.plan}
            canWrite={canWritePlacements}
            busy={status.busy}
            conflictNotice={preset.conflictNotice}
            onConfirm={(plan) => void preset.confirm(plan)}
            onCancel={preset.closePreview}
          />
        </Suspense>
      )}
    </>
  );

  if (fullscreen && typeof document !== "undefined") {
    return (
      <>
        {createPortal(workbenchContent, document.body)}
        {overlays}
      </>
    );
  }
  return (
    <>
      {workbenchContent}
      {overlays}
    </>
  );
}
