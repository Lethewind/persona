import { useMemo } from "react";
import { t } from "../../i18n";
import type { AgentModel, OrchestratorConfig } from "../../lib/launcher-models";
import { cx } from "../../ui/atoms";
import {
  groupOrchestratorRoleCandidates,
  normalizeOrchestratorConfig,
  roleDisplayName,
  selectedRoleFamily,
  selectRoleVariantForFamily,
  validateRoleModelInput,
} from "../../lib/orchestrator-models";

const selectClass =
  "h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

const compactSelectClass =
  "h-8 w-full rounded-control bg-field px-2.5 text-label text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

export function OrchestratorPickers({
  models,
  value,
  defaults,
  headless,
  disabled,
  compact,
  onChange,
}: {
  models: readonly AgentModel[];
  value?: OrchestratorConfig;
  defaults?: OrchestratorConfig;
  headless?: boolean;
  disabled?: boolean;
  compact?: boolean;
  onChange: (next: OrchestratorConfig | undefined) => void;
}) {
  const families = useMemo(() => groupOrchestratorRoleCandidates(models), [models]);
  const plannerValue = value?.planner?.trim() ?? "";
  const executorValue = value?.executor?.trim() ?? "";
  const fieldClass = compact ? compactSelectClass : selectClass;

  const updateRole = (role: "planner" | "executor", nextId: string) => {
    const updated: OrchestratorConfig = {
      ...(plannerValue ? { planner: plannerValue } : {}),
      ...(executorValue ? { executor: executorValue } : {}),
    };
    const trimmed = nextId.trim();
    if (trimmed) updated[role] = trimmed;
    else delete updated[role];
    onChange(normalizeOrchestratorConfig(updated));
  };

  return (
    <div
      data-testid="orchestrator-pickers"
      className={cx(
        "flex flex-col rounded-control bg-inset",
        compact ? "gap-2 p-2.5" : "gap-3 p-3",
      )}
    >
      <RoleRow
        role="planner"
        label={t("settings-modelconfiguration.orchestrator_planner")}
        effortLabel={t("settings-modelconfiguration.orchestrator_role_effort")}
        models={models}
        families={families}
        value={plannerValue}
        defaultId={defaults?.planner}
        fieldClass={fieldClass}
        compact={compact}
        disabled={disabled}
        onChange={(next) => updateRole("planner", next)}
      />
      <RoleRow
        role="executor"
        label={t("settings-modelconfiguration.orchestrator_executor")}
        effortLabel={t("settings-modelconfiguration.orchestrator_role_effort")}
        models={models}
        families={families}
        value={executorValue}
        defaultId={defaults?.executor}
        fieldClass={fieldClass}
        compact={compact}
        disabled={disabled}
        onChange={(next) => updateRole("executor", next)}
      />
      {!compact && (
        <span className="text-submeta leading-snug text-ink-3">
          {headless
            ? t("settings-modelconfiguration.orchestrator_chat_hint")
            : t("settings-modelconfiguration.orchestrator_hint")}
        </span>
      )}
    </div>
  );
}

function RoleRow({
  role,
  label,
  effortLabel,
  models,
  families,
  value,
  defaultId,
  fieldClass,
  compact,
  disabled,
  onChange,
}: {
  role: "planner" | "executor";
  label: string;
  effortLabel: string;
  models: readonly AgentModel[];
  families: ReturnType<typeof groupOrchestratorRoleCandidates>;
  value: string;
  defaultId?: string;
  fieldClass: string;
  compact?: boolean;
  disabled?: boolean;
  onChange: (nextId: string) => void;
}) {
  const { family: pickedFamily, variant: pickedVariant, unlistedId } = useMemo(
    () => selectedRoleFamily(families, value),
    [families, value],
  );
  const { family: defaultFamily, variant: defaultVariant } = useMemo(
    () => selectedRoleFamily(families, defaultId),
    [families, defaultId],
  );

  const defaultSummary = defaultId ? roleDisplayName(models, defaultId) : "";
  const followText = defaultSummary
    ? t("settings-modelconfiguration.follow_default_resolved", { detail: defaultSummary })
    : t("settings-modelconfiguration.follow_default");

  const activeFamily = pickedFamily ?? (!unlistedId ? defaultFamily : undefined);
  const hasEffortVariants = Boolean(activeFamily && activeFamily.variants.length > 1);
  const followEffortText = defaultVariant?.label
    ? t("settings-modelconfiguration.follow_default_resolved", { detail: defaultVariant.label })
    : t("settings-modelconfiguration.follow_default");

  if (families.length === 0) {
    const check = value ? validateRoleModelInput(value, models) : { id: "" };
    const problemText =
      check.problem === "recursive"
        ? t("settings-modelconfiguration.orchestrator_err_recursive")
        : check.problem === "invalid"
          ? t("settings-modelconfiguration.orchestrator_err_model_id")
          : "";
    return (
      <div className="flex flex-col gap-1">
        <label className="block">
          <span className="mb-1 block text-label font-medium text-ink-2">{label}</span>
          <input
            aria-label={label}
            data-testid={`orchestrator-${role}-input`}
            className={`${fieldClass} font-mono`}
            value={value}
            disabled={disabled}
            spellCheck={false}
            autoComplete="off"
            placeholder={followText}
            onChange={(e) => onChange(e.target.value)}
          />
        </label>
        {problemText && (
          <span role="alert" className="text-submeta text-red">
            {problemText}
          </span>
        )}
      </div>
    );
  }

  const familySelectValue = pickedFamily ? pickedFamily.baseId : unlistedId ? `__custom__:${unlistedId}` : "";
  const effortSelectValue = pickedVariant ? (pickedVariant.effort ?? pickedVariant.id) : "";

  return (
    <div className={cx("grid gap-2", hasEffortVariants ? "grid-cols-1 sm:grid-cols-[minmax(0,1fr)_136px]" : "grid-cols-1")}>
      <label className="min-w-0">
        <span className={cx("mb-1 block font-medium text-ink-2", compact ? "text-submeta" : "text-label")}>
          {label}
        </span>
        <select
          aria-label={label}
          data-testid={`orchestrator-${role}-model`}
          className={fieldClass}
          value={familySelectValue}
          disabled={disabled}
          onChange={(e) => {
            const picked = e.target.value;
            if (!picked) {
              onChange("");
              return;
            }
            if (picked.startsWith("__custom__:")) {
              onChange(picked.slice("__custom__:".length));
              return;
            }
            const nextFamily = families.find((f) => f.baseId === picked);
            if (!nextFamily) return;
            onChange(selectRoleVariantForFamily(nextFamily, pickedVariant?.effort ?? defaultVariant?.effort));
          }}
        >
          <option value="">{followText}</option>
          {unlistedId && (
            <option value={`__custom__:${unlistedId}`}>
              {t("settings-modelconfiguration.model_current", { id: unlistedId })}
            </option>
          )}
          {families.map((f) => (
            <option key={f.baseId} value={f.baseId}>
              {f.name}
            </option>
          ))}
        </select>
      </label>

      {hasEffortVariants && activeFamily && (
        <label className="min-w-0">
          <span className={cx("mb-1 block font-medium text-ink-2", compact ? "text-submeta" : "text-label")}>
            {effortLabel}
          </span>
          <select
            aria-label={`${label} ${effortLabel}`}
            data-testid={`orchestrator-${role}-effort`}
            className={fieldClass}
            value={pickedFamily ? effortSelectValue : ""}
            disabled={disabled}
            onChange={(e) => {
              const nextEffort = e.target.value;
              if (!nextEffort && !pickedFamily) {
                onChange("");
                return;
              }
              if (!nextEffort && pickedFamily) {
                if (defaultFamily && defaultFamily.baseId === pickedFamily.baseId) {
                  onChange("");
                } else {
                  onChange(selectRoleVariantForFamily(pickedFamily));
                }
                return;
              }
              const targetVariant = activeFamily.variants.find((v) => v.effort === nextEffort || v.id === nextEffort);
              if (targetVariant) onChange(targetVariant.id);
            }}
          >
            {(!pickedFamily || (defaultFamily && defaultFamily.baseId === pickedFamily.baseId)) && (
              <option value="">{followEffortText}</option>
            )}
            {activeFamily.variants.map((v) => (
              <option key={v.id} value={v.effort ?? v.id}>
                {v.label}
              </option>
            ))}
          </select>
        </label>
      )}
    </div>
  );
}
