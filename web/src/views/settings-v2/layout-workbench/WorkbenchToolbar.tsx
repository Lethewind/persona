// Studio workbench topbar (Global Search, Region Picker, Scene rail, Preview Device vs Editing Scope strip,
// Copy-with-Diff Dialog, History & Restore All, Zoom & X-Ray).
import { Suspense, useEffect, useRef, useState } from "react";
import { t } from "../../../i18n";
import { lazyPage } from "../../../lib/lazy-page";
import { uIPlacementScope, type UIPlacementScope } from "../../../lib/ui-placements-wire";
import { Icon, type IconName } from "../../../ui/icons";
import { setTheme } from "../../theme";
import { WORKBENCH_DOMAINS, type WorkbenchScene } from "../interface-layout-catalog";
import { COPY_TARGET_OPTIONS } from "../interface-layout-model";
import { HistoryPopover } from "./HistoryPopover";
import { RestoreAllDialog } from "./RestoreAllDialog";
import { MAX_SCALE, MIN_SCALE } from "./useStageScale";
import type { WorkbenchController } from "./useWorkbenchController";
import {
  PREVIEW_HOST_OPTIONS,
  previewLabelFor,
  scopeLabelFor,
} from "./useWorkbenchNavigation";
import { WorkbenchSearch } from "./WorkbenchSearch";

const PRIMARY_SCENES: readonly WorkbenchScene[] = [
  "chat",
  "files",
  "terminal",
  "inbox",
  "overview",
  "tasks",
  "agents",
];

const SECONDARY_SCENES: readonly { id: WorkbenchScene; icon: IconName }[] = [
  { id: "messages", icon: "chat" },
  { id: "schedules", icon: "clock" },
  { id: "devices", icon: "machine" },
  { id: "spaces", icon: "layers" },
  { id: "web_preview", icon: "web" },
];

const CopyDiffDialog = lazyPage(() =>
  import("./CopyDiffDialog").then((m) => m.CopyDiffDialog),
);

export interface WorkbenchToolbarProps {
  controller: WorkbenchController;
  previewDark: boolean;
  effectiveScale: number;
  zoomPercent: number;
  isViewModified: boolean;
  onStepZoom: (direction: -1 | 1) => void;
  onResetView: () => void;
}

export function WorkbenchToolbar({
  controller,
  previewDark,
  effectiveScale,
  zoomPercent,
  isViewModified,
  onStepZoom,
  onResetView,
}: WorkbenchToolbarProps) {
  const { navigation, layout, restore, status, history, copyDiff, preset, edits } = controller;
  const {
    previewViewport,
    setPreviewViewport,
    previewHost,
    selectPreviewHost,
    editingScope,
    selectEditingScope,
    switchEditingToScope,
    scopeMismatch,
    effectiveScope,
    scene,
    setScene,
    fullscreen,
    setFullscreen,
    inspectorOpen,
    setInspectorOpen,
    showHidden,
    setShowHidden,
    focusRegion,
  } = navigation;
  const {
    toggleMenu,
    closeMenu,
    locateRef,
    previewHostRef,
    scopeRef,
    copyRef,
    historyRef,
    restoreRef,
    locateOpen,
    previewHostOpen,
    scopeMenuOpen,
    copyMenuOpen,
    historyOpen,
    historyAlignRight,
    confirmClearHistory,
    setConfirmClearHistory,
    restoreOpen,
    restoreAlignRight,
  } = navigation.toolbar;
  const { assistantName, activeRegion, visibleRegions, totalHiddenCount } = layout;
  const {
    resetPlan,
    openRestoreDialog,
    canConfirmRestoreAll,
    restoreIncludePrivate,
    setRestoreIncludePrivate,
    restoreIncludeSidebar,
    setRestoreIncludeSidebar,
    restoreIncludeOverview,
    setRestoreIncludeOverview,
    handleConfirmRestoreAll,
    handleRollbackSnapshot,
  } = restore;
  const { canWritePlacements, busy } = status;
  const { historyEntries, currentPayloadFingerprint, clearHistory, removeHistoryEntry } = history;
  const { handleCopyToScope } = edits;

  const copyTargets = COPY_TARGET_OPTIONS.filter((opt) => opt.scope !== effectiveScope);
  const currentWebClientScope = uIPlacementScope(`web:${previewViewport}`);
  const altWebClientScope = uIPlacementScope(previewViewport === "regular" ? "web:compact" : "web:regular");
  const isCustomDeviceScope =
    editingScope !== "web:regular" &&
    editingScope !== "web:compact" &&
    editingScope !== "regular" &&
    editingScope !== "compact" &&
    editingScope !== "global";

  const scopeMenuOptions: {
    scope: UIPlacementScope;
    modeAttr?: string;
    label: string;
    sub: string;
  }[] = [
    {
      scope: currentWebClientScope,
      modeAttr: "client",
      label: scopeLabelFor(currentWebClientScope),
      sub: t("settings-ui-layout.scope_client_sub"),
    },
    {
      scope: altWebClientScope,
      label: scopeLabelFor(altWebClientScope),
      sub: t(
        altWebClientScope === "web:compact"
          ? "settings-ui-layout.scope_web_compact_sub"
          : "settings-ui-layout.scope_web_regular_sub",
      ),
    },
    {
      scope: uIPlacementScope("regular"),
      modeAttr: "regular",
      label: t("settings-ui-layout.scope_all_regular"),
      sub: t("settings-ui-layout.scope_regular_sub"),
    },
    {
      scope: uIPlacementScope("compact"),
      modeAttr: "compact",
      label: t("settings-ui-layout.scope_all_compact"),
      sub: t("settings-ui-layout.scope_compact_sub"),
    },
    {
      scope: uIPlacementScope("global"),
      modeAttr: "global",
      label: t("settings-ui-layout.scope_global"),
      sub: t("settings-ui-layout.scope_global_sub"),
    },
    ...(isCustomDeviceScope
      ? [
          {
            scope: editingScope,
            label: scopeLabelFor(editingScope),
            sub: t("settings-ui-layout.scope_device_custom_sub"),
          },
        ]
      : []),
  ];

  const editingLabel = scopeLabelFor(editingScope);
  const previewLabel = previewLabelFor(previewHost, previewViewport);

  const [moreScenesOpen, setMoreScenesOpen] = useState(false);
  const moreScenesRef = useRef<HTMLDivElement>(null);
  const activeSecondaryScene = SECONDARY_SCENES.find((entry) => entry.id === scene);

  useEffect(() => {
    if (!moreScenesOpen) return;
    const onPointerDown = (e: PointerEvent) => {
      const target = e.target as Node | null;
      if (moreScenesRef.current && target && !moreScenesRef.current.contains(target)) {
        setMoreScenesOpen(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setMoreScenesOpen(false);
      }
    };
    window.addEventListener("pointerdown", onPointerDown);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      window.removeEventListener("pointerdown", onPointerDown);
      window.removeEventListener("keydown", onKeyDown, true);
    };
  }, [moreScenesOpen]);

  useEffect(() => {
    setMoreScenesOpen(false);
  }, [scene]);

  return (
    <div className="uil-workbench-topbar" data-testid="uil-workbench-topbar">
      {/* Row 1 — Global Search, Active Region Picker & Scene Rail */}
      <div className="uil-topbar-row uil-topbar-row-primary" data-testid="uil-topbar-row-primary">
        <div className="uil-topbar-primary-left">
          <WorkbenchSearch controller={controller} />

          {/* Active Region Picker */}
          <div className="uil-locate-wrap" ref={locateRef}>
            <button
              type="button"
              className="uil-region-trigger"
              data-testid="uil-locate-trigger"
              aria-expanded={locateOpen}
              aria-haspopup="listbox"
              onClick={() => toggleMenu("locate")}
            >
              <Icon name={activeRegion.icon} size={13} stroke={1.9} />
              <span className="uil-region-trigger-label">{t(activeRegion.titleKey)}</span>
              <span className="uil-region-trigger-count">{visibleRegions.length}</span>
              <Icon name="chevron" size={11} stroke={2} />
            </button>
            {locateOpen && (
              <div className="uil-locate-menu" role="listbox" aria-label={t("settings-ui-layout.locate_area")}>
                {WORKBENCH_DOMAINS.map((domain) => {
                  const domainRegions = visibleRegions.filter(({ region }) => region.domain === domain.id);
                  if (!domainRegions.length) return null;
                  return (
                    <div key={domain.id} className="uil-locate-group">
                      <div className="uil-locate-group-label">{t(domain.titleKey)}</div>
                      {domainRegions.map(({ region }) => {
                        const isCurrent = region.id === activeRegion.id;
                        return (
                          <button
                            key={region.id}
                            type="button"
                            role="option"
                            aria-selected={isCurrent}
                            data-active={isCurrent ? "true" : undefined}
                            data-locate-slot={region.id}
                            className="uil-locate-item"
                            onClick={() => focusRegion(region.id, { scrollFeed: true })}
                          >
                            <Icon name={region.icon} size={13} stroke={1.8} />
                            <span className="uil-locate-item-label">{t(region.titleKey)}</span>
                            {isCurrent && <Icon name="check" size={12} stroke={2.2} />}
                          </button>
                        );
                      })}
                    </div>
                  );
                })}
              </div>
            )}
          </div>

          <span className="uil-divider" aria-hidden="true" />

          {/* Scene switcher rail + compact secondary scenes menu */}
          <div className="uil-scene-tabs" role="group" aria-label={t("settings-ui-layout.scene_group_aria")}>
            {PRIMARY_SCENES.map((sc) => (
              <button
                key={sc}
                type="button"
                className="uil-scene-tab"
                data-scene-btn={sc}
                aria-pressed={scene === sc}
                onClick={() => setScene(sc)}
              >
                {t(`settings-ui-layout.scene_${sc}`)}
              </button>
            ))}
          </div>

          <div className="uil-locate-wrap" ref={moreScenesRef}>
            <button
              type="button"
              className="uil-region-trigger"
              data-testid="uil-scene-more-trigger"
              data-active={activeSecondaryScene ? "true" : undefined}
              aria-expanded={moreScenesOpen}
              aria-haspopup="listbox"
              aria-label={t("settings-ui-layout.scene_more_aria")}
              onClick={() => setMoreScenesOpen((open) => !open)}
            >
              {activeSecondaryScene && (
                <Icon name={activeSecondaryScene.icon} size={12} stroke={1.9} className="text-accent-ink" />
              )}
              <span>
                {activeSecondaryScene
                  ? t(`settings-ui-layout.scene_${activeSecondaryScene.id}`)
                  : t("settings-ui-layout.scene_more_trigger")}
              </span>
              {!activeSecondaryScene && <span className="uil-region-trigger-count">{SECONDARY_SCENES.length}</span>}
              <Icon name="chevron" size={11} stroke={2} />
            </button>
            {moreScenesOpen && (
              <div
                className="uil-locate-menu uil-host-menu"
                role="listbox"
                data-testid="uil-scene-more-menu"
                aria-label={t("settings-ui-layout.scene_more_aria")}
              >
                <div className="uil-locate-group-label">{t("settings-ui-layout.scene_more_menu_title")}</div>
                {SECONDARY_SCENES.map((entry) => {
                  const selected = scene === entry.id;
                  return (
                    <button
                      key={entry.id}
                      type="button"
                      role="option"
                      aria-selected={selected}
                      data-scene-btn={entry.id}
                      data-active={selected ? "true" : undefined}
                      className="uil-locate-item"
                      onClick={() => {
                        setScene(entry.id);
                        setMoreScenesOpen(false);
                      }}
                    >
                      <Icon name={entry.icon} size={13} stroke={1.8} />
                      <span className="uil-locate-item-label">{t(`settings-ui-layout.scene_${entry.id}`)}</span>
                      {selected && <Icon name="check" size={12} stroke={2.2} />}
                    </button>
                  );
                })}
              </div>
            )}
          </div>
        </div>

        <div className="uil-topbar-primary-right">
          {/* Live theme toggle */}
          <button
            type="button"
            className="uil-icon-btn"
            data-testid="uil-theme-toggle"
            aria-label={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            title={t(previewDark ? "settings-ui-layout.theme_preview_dark" : "settings-ui-layout.theme_preview_light")}
            onClick={() => setTheme(previewDark ? "light" : "dark")}
          >
            <Icon name={previewDark ? "sun" : "moon"} size={14} />
          </button>

          {/* Fullscreen right inspector collapse/expand toggle */}
          {fullscreen && (
            <button
              type="button"
              className="uil-icon-btn"
              data-testid="uil-inspector-toggle"
              data-active={inspectorOpen ? "true" : undefined}
              aria-pressed={inspectorOpen}
              aria-label={t("settings-ui-layout.inspector_toggle")}
              title={t("settings-ui-layout.inspector_toggle")}
              onClick={() => setInspectorOpen((v) => !v)}
            >
              <Icon name="sidebar" size={14} />
            </button>
          )}

          {/* Fullscreen workbench toggle */}
          <button
            type="button"
            className="uil-fullscreen-btn"
            data-testid="uil-fullscreen-toggle"
            data-active={fullscreen ? "true" : undefined}
            onClick={() => setFullscreen((f) => !f)}
          >
            <Icon name={fullscreen ? "x" : "expand"} size={13} />
            <span>{t(fullscreen ? "settings-ui-layout.fullscreen_exit" : "settings-ui-layout.fullscreen_enter")}</span>
          </button>
        </div>
      </div>

      {/* Row 2 — Decoupled Preview Device, Explicit Editing Scope, Copy/History/Restore & Zoom */}
      <div className="uil-topbar-row uil-topbar-row-secondary" data-testid="uil-topbar-row-secondary">
        <div className="uil-topbar-secondary-left">
          <div className="uil-topbar-scope-group">
            {/* Preview viewport switch (Desktop / Phone) — never mutates editingScope */}
            <div className="uil-seg" role="group" aria-label={t("settings-ui-layout.form_factor_aria")}>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="regular"
                aria-pressed={previewViewport === "regular"}
                onClick={() => setPreviewViewport("regular")}
              >
                <Icon name="monitor" size={12} />
                <span>{t("settings-ui-layout.form_desktop")}</span>
              </button>
              <button
                type="button"
                className="uil-seg-btn"
                data-form-btn="compact"
                aria-pressed={previewViewport === "compact"}
                onClick={() => setPreviewViewport("compact")}
              >
                <Icon name="phone" size={12} />
                <span>{t("settings-ui-layout.form_phone")}</span>
              </button>
            </div>

            {/* Preview Host Selector (Web / iOS / Android / HarmonyOS) — never mutates editingScope */}
            <div className="uil-locate-wrap" ref={previewHostRef}>
              <button
                type="button"
                className="uil-scope-trigger uil-preview-host-trigger"
                data-testid="uil-preview-host-trigger"
                data-preview-host={previewHost}
                aria-expanded={previewHostOpen}
                aria-haspopup="listbox"
                title={t("settings-ui-layout.preview_host_hint")}
                onClick={() => toggleMenu("previewHost")}
              >
                <Icon name="web" size={12} />
                <span>{t(`settings-ui-layout.platform_${previewHost}`)}</span>
                <Icon name="chevron" size={10} stroke={2} />
              </button>
              {previewHostOpen && (
                <div
                  className="uil-locate-menu uil-host-menu"
                  role="listbox"
                  aria-label={t("settings-ui-layout.preview_host_aria")}
                >
                  <div className="uil-locate-group-label">{t("settings-ui-layout.preview_host_menu_title")}</div>
                  {PREVIEW_HOST_OPTIONS.map((host) => {
                    const selected = previewHost === host;
                    return (
                      <button
                        key={host}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        data-preview-host-option={host}
                        data-active={selected ? "true" : undefined}
                        className="uil-locate-item"
                        onClick={() => selectPreviewHost(host)}
                      >
                        <span className="uil-locate-item-label">{t(`settings-ui-layout.platform_${host}`)}</span>
                        {selected && <Icon name="check" size={12} stroke={2.2} />}
                      </button>
                    );
                  })}
                </div>
              )}
            </div>

            {/* Explicit Editing Scope Selector */}
            <div className="uil-locate-wrap" ref={scopeRef}>
              <button
                type="button"
                className="uil-scope-trigger"
                data-testid="uil-scope-trigger"
                data-active-scope={effectiveScope}
                aria-expanded={scopeMenuOpen}
                aria-haspopup="listbox"
                title={t("settings-ui-layout.scope_hint")}
                onClick={() => toggleMenu("scope")}
              >
                <Icon name="layers" size={12} />
                <span>{editingLabel}</span>
                <Icon name="chevron" size={10} stroke={2} />
              </button>
              {scopeMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="listbox" aria-label={t("settings-ui-layout.scope_menu_aria")}>
                  <div className="uil-locate-group-label">{t("settings-ui-layout.scope_menu_title")}</div>
                  {scopeMenuOptions.map((opt) => {
                    const selected = editingScope === opt.scope;
                    return (
                      <button
                        key={opt.scope}
                        type="button"
                        role="option"
                        aria-selected={selected}
                        data-scope-option={opt.modeAttr}
                        data-scope-value={opt.scope}
                        data-active={selected ? "true" : undefined}
                        className="uil-locate-item uil-scope-item"
                        onClick={() => selectEditingScope(opt.scope)}
                      >
                        <span className="uil-scope-item-copy">
                          <span className="uil-locate-item-label">{opt.label}</span>
                          <span className="uil-scope-item-sub">{opt.sub}</span>
                        </span>
                        {selected && <Icon name="check" size={12} stroke={2.2} />}
                      </button>
                    );
                  })}
                </div>
              )}
            </div>
          </div>

          <span className="uil-divider uil-topbar-secondary-divider" aria-hidden="true" />

          <div className="uil-topbar-actions-group">
            {/* Curated Layout Preset trigger (hidden cleanly on older Hubs or read-only degradation) */}
            {preset.available && (
              <button
                type="button"
                className="uil-subtle-btn uil-preset-trigger-btn"
                data-testid="uil-preset-trigger"
                data-preset-id={preset.plan.presetId}
                data-active={preset.open ? "true" : undefined}
                disabled={!canWritePlacements || busy}
                aria-haspopup="dialog"
                title={t("settings-ui-layout.preset_compact_focus_hint")}
                onClick={preset.expand}
              >
                <Icon name="sparkles" size={12} />
                <span>{t("settings-ui-layout.preset_compact_focus_trigger")}</span>
              </button>
            )}

            {/* Copy to other device scope action (opens CopyDiffDialog before PATCH) */}
            <div className="uil-locate-wrap" ref={copyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-copy-scope-btn"
                data-testid="uil-copy-scope-trigger"
                disabled={!canWritePlacements}
                aria-expanded={copyMenuOpen}
                aria-haspopup="menu"
                title={t("settings-ui-layout.copy_scope_title")}
                onClick={() => toggleMenu("copy")}
              >
                <Icon name="copy" size={12} />
                <span>{t("settings-ui-layout.copy_scope_short")}</span>
              </button>
              {copyMenuOpen && (
                <div className="uil-locate-menu uil-scope-menu" role="menu" aria-label={t("settings-ui-layout.copy_scope_title")}>
                  <div className="uil-locate-group-label">
                    {t("settings-ui-layout.copy_scope_from", { source: editingLabel })}
                  </div>
                  {copyTargets.map((opt) => (
                    <button
                      key={opt.scope}
                      type="button"
                      role="menuitem"
                      data-copy-target={opt.scope}
                      className="uil-locate-item"
                      onClick={() => handleCopyToScope(opt.scope as UIPlacementScope)}
                    >
                      <span className="uil-locate-item-label">{scopeLabelFor(opt.scope)}</span>
                    </button>
                  ))}
                </div>
              )}
            </div>

            {/* Local Layout History popover */}
            <div className="uil-locate-wrap" ref={historyRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-history-btn"
                data-testid="uil-history-trigger"
                data-active={historyOpen ? "true" : undefined}
                aria-expanded={historyOpen}
                aria-haspopup="dialog"
                title={t("settings-ui-layout.history_title")}
                onClick={() => toggleMenu("history")}
              >
                <Icon name="history" size={12} />
                <span>{t("settings-ui-layout.history_trigger")}</span>
                {historyEntries.length > 0 && (
                  <span className="uil-toolbar-count" data-testid="uil-history-count">
                    {historyEntries.length}
                  </span>
                )}
              </button>
              {historyOpen && (
                <HistoryPopover
                  effectiveScope={effectiveScope}
                  alignRight={historyAlignRight}
                  historyEntries={historyEntries}
                  currentPayloadFingerprint={currentPayloadFingerprint}
                  confirmClearHistory={confirmClearHistory}
                  setConfirmClearHistory={setConfirmClearHistory}
                  busy={busy}
                  onClearHistory={clearHistory}
                  onRemoveEntry={removeHistoryEntry}
                  onRollbackSnapshot={(entry) => void handleRollbackSnapshot(entry)}
                  onClose={() => closeMenu("history")}
                />
              )}
            </div>

            {/* One-Click Restore All Defaults (Active Scope) */}
            <div className="uil-locate-wrap" ref={restoreRef}>
              <button
                type="button"
                className="uil-subtle-btn uil-restore-all-btn"
                data-testid="uil-restore-all-trigger"
                data-active={restoreOpen ? "true" : undefined}
                disabled={!resetPlan.hasAnyCustomized || busy}
                aria-expanded={restoreOpen}
                aria-haspopup="dialog"
                title={
                  resetPlan.hasAnyCustomized
                    ? t("settings-ui-layout.restore_all_title", { scope: editingLabel })
                    : t("settings-ui-layout.restore_all_already_default")
                }
                onClick={openRestoreDialog}
              >
                <Icon name="rotateLeft" size={12} />
                <span>{t("settings-ui-layout.restore_all_trigger")}</span>
              </button>
              {restoreOpen && (
                <RestoreAllDialog
                  effectiveScope={effectiveScope}
                  assistantName={assistantName}
                  alignRight={restoreAlignRight}
                  resetPlan={resetPlan}
                  canConfirmRestoreAll={canConfirmRestoreAll}
                  restoreIncludePrivate={restoreIncludePrivate}
                  setRestoreIncludePrivate={setRestoreIncludePrivate}
                  restoreIncludeSidebar={restoreIncludeSidebar}
                  setRestoreIncludeSidebar={setRestoreIncludeSidebar}
                  restoreIncludeOverview={restoreIncludeOverview}
                  setRestoreIncludeOverview={setRestoreIncludeOverview}
                  onConfirmRestoreAll={() => void handleConfirmRestoreAll()}
                  onClose={() => closeMenu("restore")}
                />
              )}
            </div>
          </div>
        </div>

        <div className="uil-topbar-secondary-right">
          {/* Proportional Zoom Micro-Control */}
          <div className="uil-zoom-pill" data-testid="uil-zoom-control">
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-out"
              aria-label={t("settings-ui-layout.zoom_out")}
              title={t("settings-ui-layout.zoom_out")}
              disabled={effectiveScale <= MIN_SCALE + 0.005}
              onClick={() => onStepZoom(-1)}
            >
              <Icon name="minus" size={11} stroke={2.2} />
            </button>
            <button
              type="button"
              className="uil-zoom-readout"
              data-testid="uil-zoom-reset"
              data-modified={isViewModified ? "true" : undefined}
              aria-label={t("settings-ui-layout.zoom_fit_aria", { percent: zoomPercent })}
              title={t("settings-ui-layout.zoom_fit")}
              onClick={onResetView}
            >
              {zoomPercent}%
            </button>
            <button
              type="button"
              className="uil-zoom-btn"
              data-testid="uil-zoom-in"
              aria-label={t("settings-ui-layout.zoom_in")}
              title={t("settings-ui-layout.zoom_in")}
              disabled={effectiveScale >= MAX_SCALE - 0.005}
              onClick={() => onStepZoom(1)}
            >
              <Icon name="plus" size={11} stroke={2.2} />
            </button>
          </div>

          {/* Show hidden X-Ray toggle */}
          <button
            type="button"
            className="uil-xray-btn"
            data-testid="uil-show-hidden-toggle"
            aria-pressed={showHidden}
            onClick={() => setShowHidden((v) => !v)}
          >
            <Icon name="eye" size={13} />
            <span>{t("settings-ui-layout.show_hidden_toggle", { count: totalHiddenCount })}</span>
          </button>
        </div>
      </div>

      {/* Explicit Editing vs Preview Status Strip (#28869 Phase 12-4) */}
      <div
        className="uil-scope-strip"
        data-testid="uil-scope-strip"
        data-mismatch={scopeMismatch ? "true" : undefined}
        role="status"
      >
        <div className="uil-scope-strip-context">
          <span className="uil-scope-strip-item" data-testid="uil-editing-scope-badge">
            <span className="uil-scope-strip-key">{t("settings-ui-layout.status_editing_label")}</span>
            <strong className="uil-scope-strip-val">{editingLabel}</strong>
          </span>
          <span className="uil-scope-strip-sep" aria-hidden="true">/</span>
          <span className="uil-scope-strip-item" data-testid="uil-preview-target-badge">
            <span className="uil-scope-strip-key">{t("settings-ui-layout.status_preview_label")}</span>
            <span className="uil-scope-strip-val">{previewLabel}</span>
          </span>
        </div>

        {scopeMismatch && (
          <div className="uil-scope-mismatch" data-testid="uil-scope-mismatch-notice" data-mismatch-reason={scopeMismatch.reason}>
            <span className="uil-scope-mismatch-text">
              {t("settings-ui-layout.scope_mismatch_hint", { editing: editingLabel })}
            </span>
            <button
              type="button"
              className="uil-scope-switch-btn"
              data-testid="uil-switch-editing-scope-btn"
              data-suggested-scope={scopeMismatch.suggestedScope}
              onClick={() => switchEditingToScope(scopeMismatch.suggestedScope)}
            >
              {t("settings-ui-layout.scope_switch_to_target", {
                target: scopeLabelFor(scopeMismatch.suggestedScope),
              })}
            </button>
          </div>
        )}
      </div>

      {/* Lazy-loaded Cross-Scope Copy Diff Confirmation Dialog (#28869 Phase 12-5) */}
      {copyDiff.plan && (
        <Suspense fallback={null}>
          <CopyDiffDialog
            plan={copyDiff.plan}
            busy={busy}
            onConfirm={() => void copyDiff.confirmCopy()}
            onCancel={copyDiff.cancelCopy}
          />
        </Suspense>
      )}
    </div>
  );
}
