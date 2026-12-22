// Lazy-loaded Single-Region Grouped Recommendation Preview & Adoption Dialog (#35732 / #28869 Slice 2B).
// Loaded on demand when the user reviews recommended updates for a region so FIRST_SCREEN_BUDGET stays untouched.
import { useEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../../i18n";
import {
  buildGroupedAdoptOperations,
  MAX_UI_PLACEMENT_CONFIRMED_LEAVES,
  MAX_UI_PLACEMENT_OPERATIONS,
  type RegionAdoptionChange,
  type RegionAdoptionPlan,
} from "../../../lib/ui-placements-edits";
import { Icon } from "../../../ui/icons";
import { useModalBackground } from "../../../ui/modal-background";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import type { WorkbenchItemDef } from "../interface-layout-catalog";
import type { ResolvedWorkbenchRegion } from "../interface-layout-model";
import { adoptionChangeLabel, formatAdoptionValue } from "./adoption-format";
import { scopeLabelFor } from "./useWorkbenchNavigation";

export interface RegionAdoptionDialogProps {
  plan: RegionAdoptionPlan;
  resolved: ResolvedWorkbenchRegion;
  canWrite: boolean;
  busy: boolean;
  onConfirm: (plan: RegionAdoptionPlan, selectedKeys: ReadonlySet<string>) => void;
  onCancel: () => void;
}

function defaultSelectionFor(plan: RegionAdoptionPlan): Set<string> {
  return new Set(plan.changes.filter((change) => change.defaultSelected).map((change) => change.key));
}

export function RegionAdoptionDialog({
  plan,
  resolved,
  canWrite,
  busy,
  onConfirm,
  onCancel,
}: RegionAdoptionDialogProps) {
  const [selected, setSelected] = useState<Set<string>>(() => defaultSelectionFor(plan));
  const dialog = useRef<HTMLDivElement>(null);
  const backdrop = useRef<HTMLDivElement>(null);
  useEscapeClose(true, onCancel);
  useModalFocus(dialog);
  useModalBackground(backdrop, dialog);

  // Reset default selection whenever the underlying revision, digest, scope, or region changes (e.g. after conflict reread).
  const planKey = `${plan.regionId}|${plan.scope}|${plan.revision}|${plan.recommendationDigest}`;
  useEffect(() => {
    setSelected(defaultSelectionFor(plan));
  }, [planKey]); // eslint-disable-line react-hooks/exhaustive-deps

  const catalogById = useMemo(
    () => new Map<string, WorkbenchItemDef>(resolved.region.items.map((item) => [item.id as string, item])),
    [resolved.region.items],
  );
  const batch = useMemo(() => buildGroupedAdoptOperations(plan, selected), [plan, selected]);

  if (typeof document === "undefined") return null;

  const safeChanges = plan.changes.filter((change) => !change.overwritesUserOverride);
  const overrideChanges = plan.changes.filter((change) => change.overwritesUserOverride);
  const selectedCount = plan.changes.filter((change) => selected.has(change.key)).length;
  const areaTitle = t(resolved.region.titleKey);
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

  const handleDismiss = (e: React.MouseEvent<HTMLDivElement>) => {
    if (e.target === e.currentTarget) onCancel();
  };

  const renderRow = (change: RegionAdoptionChange) => {
    const checked = selected.has(change.key);
    const meta = adoptionChangeLabel(change, catalogById);
    const beforeText = formatAdoptionValue(change, change.currentValue, resolved.region);
    const afterText = formatAdoptionValue(change, change.recommendedValue, resolved.region);
    return (
      <label
        key={change.key}
        className="uil-adopt-row"
        data-adopt-row={change.key}
        data-adopt-leaf={change.leaf}
        data-adopt-override={change.overwritesUserOverride ? "true" : "false"}
        data-checked={checked ? "true" : "false"}
      >
        <input
          type="checkbox"
          className="uil-adopt-checkbox"
          data-adopt-checkbox={change.key}
          checked={checked}
          disabled={busy}
          onChange={() => confirm(change.key)}
        />
        <span className="uil-adopt-row-main">
          <span className="uil-adopt-row-title-line">
            <Icon name={meta.icon ?? resolved.region.icon} size={12} stroke={1.85} className="shrink-0 text-ink-2" />
            <span className="uil-adopt-row-name">{meta.title}</span>
            {meta.subtitle && <span className="uil-adopt-row-sub">{meta.subtitle}</span>}
            {change.overwritesUserOverride && (
              <span className="uil-adopt-custom-badge" data-adopt-custom-badge={change.key}>
                {t("settings-ui-layout.adopt_custom_badge")}
              </span>
            )}
          </span>
          <span className="uil-adopt-row-diff" data-adopt-diff={change.key}>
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
      data-testid="uil-adopt-dialog-backdrop"
      onClick={handleDismiss}
    >
      <div
        ref={dialog}
        className="uil-copy-dialog uil-adopt-dialog outline-none"
        role="dialog"
        aria-modal="true"
        tabIndex={-1}
        data-testid="uil-adopt-dialog"
        data-adopt-region={plan.regionId}
        data-adopt-scope={plan.scope}
        aria-label={t("settings-ui-layout.adopt_title", { area: areaTitle })}
      >
        <div className="uil-pop-header">
          <div className="uil-pop-title-group">
            <Icon name={resolved.region.icon} size={14} stroke={1.9} />
            <h3 className="uil-pop-title">{t("settings-ui-layout.adopt_title", { area: areaTitle })}</h3>
            <span className="uil-pop-scope-pill">{scopeLabel}</span>
          </div>
          <button
            type="button"
            className="uil-float-close"
            data-testid="uil-adopt-dialog-close"
            aria-label={t("settings-ui-layout.popover_close")}
            onClick={onCancel}
          >
            <Icon name="x" size={12} stroke={2.1} />
          </button>
        </div>

        <div className="uil-copy-dialog-body">
          {batch.exceedsLimit && (
            <div className="uil-copy-notice uil-copy-notice-warn" role="alert" data-testid="uil-adopt-limit-warn">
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

          <div className="uil-adopt-groups">
            {safeChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="safe">
                <div className="uil-adopt-group-head">
                  {t("settings-ui-layout.adopt_group_safe", { count: safeChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {safeChanges.map(renderRow)}
                </div>
              </div>
            )}

            {overrideChanges.length > 0 && (
              <div className="uil-adopt-group" data-adopt-group="override">
                <div className="uil-adopt-group-head uil-adopt-group-head-override">
                  {t("settings-ui-layout.adopt_group_override", { count: overrideChanges.length })}
                </div>
                <div className="uil-adopt-rows">
                  {overrideChanges.map(renderRow)}
                </div>
              </div>
            )}
          </div>

          <div className="uil-restore-reassurance">
            <Icon name="info" size={12} className="shrink-0" />
            <span>{t("settings-ui-layout.adopt_reassurance")}</span>
          </div>
        </div>

        <div className="uil-copy-dialog-footer">
          <span className="uil-adopt-selected-note" data-testid="uil-adopt-selected-count">
            {t("settings-ui-layout.adopt_selected_count", {
              selected: selectedCount,
              total: plan.changes.length,
            })}
          </span>
          <div className="uil-copy-dialog-actions">
            <button
              type="button"
              className="uil-subtle-btn"
              data-testid="uil-adopt-cancel"
              onClick={onCancel}
            >
              {t("settings-ui-layout.nav_group_cancel")}
            </button>
            <button
              type="button"
              className="uil-copy-confirm-btn"
              data-testid="uil-adopt-confirm"
              disabled={!canApply}
              onClick={() => onConfirm(plan, selected)}
            >
              {t("settings-ui-layout.adopt_apply_selected", { count: selectedCount })}
            </button>
          </div>
        </div>
      </div>
    </div>,
    document.body,
  );
}
