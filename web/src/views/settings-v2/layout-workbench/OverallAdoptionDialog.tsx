// Lazy-loaded Multi-Region Overall Recommended Layout Update Preview Dialog (#38412 / #28869).
// Loaded on demand via lazyPage() when the user reviews overall recommended updates so FIRST_SCREEN_BUDGET stays untouched.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  buildOverallAdoptOperations,
  MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
  MAX_UI_PLACEMENT_OPERATIONS,
  type OverallAdoptionPlan,
  type RegionAdoptionChange,
} from "../../../lib/ui-placements-edits";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import { getWorkbenchRegion, type WorkbenchItemDef } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { adoptionChangeLabel, formatAdoptionValue } from "./adoption-format";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface OverallAdoptionDialogProps {
  plan: OverallAdoptionPlan;
  regionsById: ReadonlyMap<string, ResolvedWorkbenchRegion>;
  canWrite: boolean;
  busy: boolean;
  conflictNotice: string | null;
  onConfirm: (plan: OverallAdoptionPlan, selectedKeys: ReadonlySet<string>) => void;
  onCancel: () => void;
}

function safeKeysFor(plan: OverallAdoptionPlan): Set<string> {
  const keys = new Set<string>();
  for (const group of plan.regions) {
    for (const change of group.changes) {
      if (change.defaultSelected) keys.add(change.key);
    }
  }
  return keys;
}

function allKeysFor(plan: OverallAdoptionPlan): Set<string> {
  const keys = new Set<string>();
  for (const group of plan.regions) {
    for (const change of group.changes) {
      keys.add(change.key);
    }
  }
  return keys;
}

export function OverallAdoptionDialog({
  plan,
  regionsById,
  canWrite,
  busy,
  conflictNotice,
  onConfirm,
  onCancel,
}: OverallAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() => safeKeysFor(plan));
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  // Reset default selection whenever revision, digest, or scope refreshes (e.g. after 409 reread).
  const planKey = `${plan.scope}|${plan.revision}|${plan.recommendationDigest}|${plan.totalChanges}`;
  useEffect(() => {
    setSelected(safeKeysFor(plan));
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const regionGroups = useMemo(
    () =>
      plan.regions.map((group) => {
        const resolved = regionsById.get(group.regionId);
        const regionDef = resolved?.region ?? getWorkbenchRegion(group.regionId);
        const catalogById = new Map<string, WorkbenchItemDef>(
          (regionDef?.items ?? []).map((item) => [item.id as string, item]),
        );
        const safeChanges = group.changes.filter((change) => !change.overwritesUserOverride);
        const overrideChanges = group.changes.filter((change) => change.overwritesUserOverride);
        return {
          ...group,
          regionDef,
          catalogById,
          orderedChanges: [...safeChanges, ...overrideChanges],
        };
      }),
    [plan.regions, regionsById],
  );

  const batch = useMemo(() => buildOverallAdoptOperations(plan, selected), [plan, selected]);

  if (typeof document === "undefined") return null;

  const allChanges = plan.regions.flatMap((group) => group.changes);
  const selectedChanges = allChanges.filter((change) => selected.has(change.key));
  const selectedCount = selectedChanges.length;
  const selectedSafeCount = selectedChanges.filter((change) => !change.overwritesUserOverride).length;
  const selectedOverrideCount = selectedCount - selectedSafeCount;
  const isSafeOnlySelection = selectedSafeCount === plan.safeCount && selectedOverrideCount === 0;
  const isAllSelection = selectedCount === plan.totalChanges && plan.totalChanges > 0;
  const scopeLabel = scopeLabelFor(plan.scope);
  const canApply = canWrite && !busy && selectedCount > 0 && !batch.exceedsLimit;

  const confirm = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) next.delete(key);
      else next.add(key);
      return next;
    });
  };

  const restore = () => {
    setSelected(safeKeysFor(plan));
  };

  const expand = () => {
    setSelected(allKeysFor(plan));
  };

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const renderRow = (
    change: RegionAdoptionChange,
    regionDef: ReturnType<typeof getWorkbenchRegion>,
    catalogById: ReadonlyMap<string, WorkbenchItemDef>,
  ) => {
    const checked = selected.has(change.key);
    const meta = adoptionChangeLabel(change, catalogById);
    const beforeText = formatAdoptionValue(change, change.currentValue, regionDef);
    const afterText = formatAdoptionValue(change, change.recommendedValue, regionDef);
    return (
      <label
        key={change.key}
        className="uil-adopt-row"
        data-overall-adopt-row={change.key}
        data-adopt-leaf={change.leaf}
        data-adopt-override={change.overwritesUserOverride ? "true" : "false"}
        data-checked={checked ? "true" : "false"}
      >
        <input
          type="checkbox"
          className="uil-adopt-checkbox"
          data-overall-adopt-checkbox={change.key}
          checked={checked}
          disabled={busy}
          onChange={() => confirm(change.key)}
        />
        <span className="uil-adopt-row-main">
          <span className="uil-adopt-row-title-line">
            <Icon
              name={meta.icon ?? regionDef?.icon ?? "spark"}
              size={12}
              stroke={1.85}
              className="shrink-0 text-ink-2"
            />
            <span className="uil-adopt-row-name">{meta.title}</span>
            {meta.subtitle && <span className="uil-adopt-row-sub">{meta.subtitle}</span>}
            {change.overwritesUserOverride && (
              <span className="uil-adopt-custom-badge" data-overall-adopt-custom-badge={change.key}>
                {t("settings-ui-layout.overall_adopt_custom_badge")}
              </span>
            )}
          </span>
          <span className="uil-adopt-row-diff" data-overall-adopt-diff={change.key}>
            <span className="uil-adopt-val-from">{beforeText}</span>
            <span className="uil-adopt-arrow" aria-hidden="true">→</span>
            <span className="uil-adopt-val-to">{afterText}</span>
          </span>
        </span>
      </label>
    );
  };

  return createPortal(
    <div
      ref={backdrop}
      className="uil-copy-dialog-backdrop"
      data-testid="uil-overall-adopt-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog uil-overall-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-overall-adopt-dialog"
        data-adopt-scope={plan.scope}
        data-adopt-digest={plan.recommendationDigest}
        data-adopt-revision={plan.revision}
        aria-label={t("settings-ui-layout.overall_adopt_title")}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name="spark" size={14} stroke={1.9} className="shrink-0 text-accent-ink" />
            <h3 className="uil-pop-title">{t("settings-ui-layout.overall_adopt_title")}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-overall-adopt-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          <div className="uil-preset-intro" data-testid="uil-overall-adopt-intro">
            <p className="uil-preset-intro-desc">
              {t("settings-ui-layout.overall_adopt_scope_note", { scope: scopeLabel })}
            </p>
            <div className="uil-overall-adopt-quickbar" role="group" aria-label={t("settings-ui-layout.overall_adopt_quick_aria")}>
              <button
                type="button"
                className="uil-overall-adopt-quick-btn"
                data-testid="uil-overall-adopt-select-safe"
                aria-pressed={isSafeOnlySelection}
                disabled={busy}
                onClick={restore}
              >
                {t("settings-ui-layout.overall_adopt_select_safe", { count: plan.safeCount })}
              </button>
              <button
                type="button"
                className="uil-overall-adopt-quick-btn"
                data-testid="uil-overall-adopt-select-all"
                aria-pressed={isAllSelection}
                disabled={busy || plan.totalChanges === 0}
                onClick={expand}
              >
                {t("settings-ui-layout.overall_adopt_select_all", { count: plan.totalChanges })}
              </button>
            </div>
          </div>

          {conflictNotice && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-conflict-notice">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>{conflictNotice}</span>
            </div>
          )}

          {batch.exceedsLimit && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-overall-adopt-limit-warn">
              <Icon name="warning" size={13} className="shrink-0" />
              <span>
                {batch.limitReason === "max_confirmed_leaves"
                  ? t("settings-ui-layout.adopt_batch_limit_leaves", {
                      count: batch.confirmedCount,
                      limit: MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
                    })
                  : t("settings-ui-layout.adopt_batch_limit_ops", {
                      count: batch.operations.length,
                      limit: MAX_UI_PLACEMENT_OPERATIONS,
                    })}
              </span>
            </div>
          )}

          <div className="uil-adopt-groups" data-testid="uil-overall-adopt-regions">
            {regionGroups.map(({ regionId, regionDef, catalogById, orderedChanges, overrideCount }) => (
              <div key={regionId} className="uil-adopt-group" data-overall-adopt-region={regionId}>
                <div className="uil-adopt-group-head uil-preset-group-head">
                  <span className="uil-preset-group-title">
                    {regionDef && (
                      <Icon name={regionDef.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
                    )}
                    <span>{regionDef ? t(regionDef.titleKey) : regionId}</span>
                  </span>
                  <span className="uil-preset-group-count">
                    {overrideCount > 0
                      ? t("settings-ui-layout.overall_adopt_region_counts_custom", {
                          total: orderedChanges.length,
                          custom: overrideCount,
                        })
                      : t("settings-ui-layout.copy_diff_count", { count: orderedChanges.length })}
                  </span>
                </div>
                <div className="uil-adopt-rows">
                  {orderedChanges.map((change) => renderRow(change, regionDef, catalogById))}
                </div>
              </div>
            ))}
          </div>

          {selectedOverrideCount > 0 && (
            <div className="uil-copy-notice uil-copy-notice-warn" data-testid="uil-overall-adopt-override-note">
              <Icon name="info" size={13} className="shrink-0" />
              <span>
                {t("settings-ui-layout.overall_adopt_override_notice", { count: selectedOverrideCount })}
              </span>
            </div>
          )}

          <div className="uil-restore-reassurance" data-testid="uil-overall-adopt-reassurance">
            <Icon name="undo" size={12} className="shrink-0" />
            <span>{t("settings-ui-layout.overall_adopt_reassurance")}</span>
          </div>
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-overall-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: plan.totalChanges,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-overall-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-overall-adopt-confirm"
              disabled={!canApply}
              onClick={() => onConfirm(plan, selected)}
            >
              {busy
                ? t("settings-ui-layout.preset_applying")
                : t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
