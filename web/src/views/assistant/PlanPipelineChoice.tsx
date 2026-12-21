// The plan card's per-task choice between one Agent and a capability-driven role pipeline. The heavy stage composer
// is a chunk of its own, loaded only when the owner asks to customize; with collaboration_roles off this renders null.
import { lazy, Suspense, useEffect, useState } from "react";
import { t } from "../../i18n";
import type { RolePipelinePlanSpec } from "../../lib/role-pipeline";
import { useStore } from "../../lib/store";
import type { RolePipelineStage } from "../../lib/role-pipeline";
import { cx } from "../../ui/atoms";

const RolePipelineStageComposer = lazy(() => import("./RolePipelineStageComposer"));

export default function PlanPipelineChoice({ manager, value, onChange }: {
  manager?: string;
  value?: RolePipelinePlanSpec;
  onChange: (next: RolePipelinePlanSpec | undefined) => void;
}) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  const [enabled, setEnabled] = useState(value?.enabled === true);
  const [customizing, setCustomizing] = useState(false);
  useEffect(() => {
    setEnabled(value?.enabled === true);
    if (value?.enabled !== true) setCustomizing(false);
  }, [value?.enabled]);
  if (!on) return null;
  const choose = (next: boolean) => {
    setEnabled(next);
    if (!next) setCustomizing(false);
    onChange(next ? { enabled: true, ...(value?.stages?.length ? { stages: value.stages } : {}) } : { enabled: false });
  };
  const stages = (next: RolePipelineStage[]) => onChange({ enabled: true, stages: next });
  const chain = value?.stages?.length
    ? t("role-pipeline.stages_summary", { count: value.stages.length, chain: value.stages.map((stage) => stage.role).join(" › ") })
    : t("role-pipeline.default_stages");
  return (
    <div data-plan-pipeline-choice className="flex min-w-0 flex-col gap-1.5">
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <span className="shrink-0 text-xs font-medium text-ink-2">{t("role-pipeline.plan_choice_title")}</span>
        <div role="radiogroup" aria-label={t("role-pipeline.plan_choice_title")} className="flex shrink-0 overflow-hidden rounded-full bg-field p-0.5">
          <button type="button" role="radio" aria-checked={!enabled} onClick={() => choose(false)}
            className={cx("rounded-full px-2 py-0.5 text-xs", !enabled ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-3")}>{t("role-pipeline.single_agent")}</button>
          <button type="button" role="radio" aria-checked={enabled} onClick={() => choose(true)}
            className={cx("rounded-full px-2 py-0.5 text-xs", enabled ? "bg-surface font-medium text-ink shadow-hairline" : "text-ink-3")}>{t("role-pipeline.role_pipeline")}</button>
        </div>
        {enabled && <span data-plan-pipeline-summary className="min-w-0 flex-1 truncate text-xs text-ink-3">{chain}</span>}
        {enabled && (
          <button type="button" data-plan-pipeline-customize aria-expanded={customizing} onClick={() => setCustomizing((v) => !v)}
            className="shrink-0 rounded-full px-1.5 py-0.5 text-xs text-ink-2 hover:bg-hover">
            {t(customizing ? "role-pipeline.customize_done" : "role-pipeline.customize")}
          </button>
        )}
      </div>
      {enabled && !customizing && <p className="text-xs leading-snug text-ink-3">{t("role-pipeline.plan_choice_hint")}</p>}
      {enabled && customizing && (
        <Suspense fallback={null}><RolePipelineStageComposer manager={manager} initial={value?.stages} onChange={stages} compact /></Suspense>
      )}
    </div>
  );
}
