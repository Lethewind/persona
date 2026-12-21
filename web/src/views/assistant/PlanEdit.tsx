// "Edit" on an open plan card (iOS PlanEditSheet): the task comes first; engineering choices stay under Advanced options.
import { lazy, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import { conversationHeaders, type PlanPermissionPreview, type PlanTask, type PlanTaskEdit, type TaskPlan } from "../../lib/feed";
import { AUTO_MACHINE, isAutoMachineValue, PLAN_PERMISSIONS, planEditsChanged, planEditsOf, planEditsToSend } from "../../lib/plan-edits";
import {
  formatRecommendationSummary,
  isTaskMachineLocal,
  rankMachinesByRecommendation,
  resolveAutoMachineName,
  taskWorkspaceMode,
  usePlanPlacementRecommendations,
} from "../../lib/placement-recommend";
import { getState, hubHas, useStore } from "../../lib/store";
import { machineStartBlocked, planOffersUltracode, ULTRACODE_FEATURE } from "../../lib/ultracode";
import { Button, cx, Dialog, Pill, Spinner } from "../../ui/atoms";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { askConfirm } from "../../ui/confirm";
import { UltracodeStartRow } from "../chat/UltracodeControls";
import { t } from "../../i18n";
import { TaskWorkspaceEditor } from "./TaskWorkspace";

const PlanPipelineChoice = lazy(() => import("./PlanPipelineChoice"));

const FIELD = "w-full rounded-control border border-line bg-canvas px-3 py-1.5 text-[13.5px] text-ink outline-none focus:border-accent";
const LABEL = "mb-1 block text-[12px] font-medium text-ink-2";

// An omitted mode stays omitted when starting from this editor (planEditsToSend).
export function permissionLabel(mode: string, inherited = false): string {
  switch (mode) {
    case "acceptEdits": return t("assistant-tasks.perm_accept_edits");
    case "plan": return t("assistant-tasks.perm_plan");
    case "auto": return t("assistant-tasks.perm_auto");
    case "bypassPermissions": return t("assistant-tasks.perm_bypass");
    case "default": return inherited ? t("assistant-tasks.perm_default") : agentApprovalModeTitle(mode);
    default: return mode;
  }
}

/** The hub keeps the plan's model when the field is sent empty (applyPlanEdit): say so rather than "use the default". */
export function modelPlaceholder(planned?: string, tier?: string): string {
  const m = planned?.trim();
  if (m) return t("assistant-taskeditor.plan_edit_model_placeholder_kept", { model: m });
  return tier ? t("assistant-taskeditor.plan_edit_model_placeholder_tier", { tier }) : t("assistant-taskeditor.plan_edit_model_placeholder");
}

/** `ultracode`: each task's choice on the card, where "Edit" starts from: kept while its computer can't (the switch is
 *  drawn off, and what Start sends turns it off there), so moving the task to one that can turns it back on.
 *  Keep the submit-only normalization here, off the first screen, and compare against the unedited plan. */
export function PlanEditDialog({ plan, original, manager, coveredIndices, ultracode, permissionPreview, reviewPermissions, onClose, onStart }: { plan: TaskPlan; original: TaskPlan; manager?: string; coveredIndices?: ReadonlySet<number>; ultracode?: readonly boolean[]; permissionPreview?: PlanPermissionPreview; reviewPermissions?: boolean; onClose: () => void; onStart: (edits: Partial<PlanTask>[]) => void }) {
  const machines = useStore((s) => s.machines);
  const features = useStore((s) => s.features);
  const ultracodeOffered = hubHas(features, ULTRACODE_FEATURE);
  const [before] = useState<PlanTaskEdit[]>(() => planEditsOf(plan, ultracode));
  const [tasks, setTasks] = useState<PlanTaskEdit[]>(before);
  const isCoveredRow = (i: number) => Boolean(original.tasks[i]?.skipped || coveredIndices?.has(i));
  const recommendHeaders = useMemo(() => conversationHeaders(plan.conversation), [plan.conversation]);
  const taskRecommendations = usePlanPlacementRecommendations(plan.id, tasks, original.tasks, {
    coveredIndices,
    headers: recommendHeaders,
    debounceMs: 200,
  });
  const focusIndex = useMemo(() => {
    const idx = permissionPreview?.permissions.findIndex((item) => Boolean(item.reason));
    return idx !== undefined && idx >= 0 ? idx : undefined;
  }, [permissionPreview]);
  const firstPrompt = useRef<HTMLTextAreaElement>(null);
  const dialogBody = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const row = focusIndex === undefined ? null : dialogBody.current?.querySelector<HTMLElement>(`[data-plan-edit-task="${focusIndex}"]`);
    if (!row) return firstPrompt.current?.focus({ preventScroll: true });
    row.scrollIntoView?.({ block: "start" });
    row.querySelector<HTMLElement>("select, input, textarea")?.focus({ preventScroll: true });
  }, []);
  const set = (i: number, patch: Partial<PlanTaskEdit>) => setTasks((list) => list.map((x, j) => (j === i ? { ...x, ...patch } : x)));
  const close = () => {
    if (!planEditsChanged(before, tasks)) return onClose();
    void askConfirm({ title: t("assistant-taskeditor.plan_edit_discard"), message: t("assistant-taskeditor.plan_edit_discard_body"), confirmLabel: t("assistant-taskeditor.plan_edit_discard_action"), destructive: true }).then((ok) => ok && onClose());
  };
  const ready = tasks.every((x, i) => {
    if (isCoveredRow(i)) return true;
    const wsMode = taskWorkspaceMode(x.workspace !== undefined ? x.workspace : original.tasks[i]?.workspace);
    const cwdOptional = wsMode === "scratch" || wsMode === "space" || wsMode === "backend" || wsMode === "container";
    return Boolean(x.title.trim() && (x.cwd.trim() || cwdOptional) && x.prompt.trim());
  });
  const firstEditableIndex = tasks.findIndex((_, i) => !isCoveredRow(i));
  return (
    <Dialog
      open
      onClose={close}
      title={t("assistant-tasks.plan_edit")}
      width={520}
      footer={
        <>
          <Button onClick={close}>{t("common.cancel")}</Button>
          <Button tone="accent" disabled={!ready} onClick={() => onStart(planEditsToSend(original, tasks, (machine) => Boolean(machineStartBlocked(getState(), machine))))}>
            {t(reviewPermissions ? "assistant-tasks.plan_permission_apply" : "assistant-tasks.plan_start")}
          </Button>
        </>
      }
    >
      <div ref={dialogBody} className="flex flex-col gap-5" data-testid="plan-edit">
        {tasks.map((task, i) => {
          if (isCoveredRow(i)) {
            const origTask = original.tasks[i];
            return (
              <div key={i} className="flex items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-meta text-ink-2">
                <span className="truncate font-medium line-through decoration-ink-3/50">{task.title}</span>
                <span className="shrink-0 whitespace-nowrap rounded-full bg-field px-2 py-0.5 text-submeta">
                  {origTask?.covered_by ? t("assistant-tasks.plan_covered_running") : origTask?.todo_id && !origTask.skipped ? t("assistant-tasks.plan_permission_dispatched") : t("assistant-tasks.plan_overlap_skipped_label")}
                </span>
              </div>
            );
          }
          const id = `plan-${plan.id}-${i}`;
          const origTask = original.tasks[i];
          // The hub treats any workspace sent by the editor as an explicit override, so the old inferred flag no longer applies.
          const mergedTask = origTask
            ? { ...origTask, ...task, ...(task.workspace !== undefined ? { workspace_inferred: false } : {}) }
            : task;
          const localBound = isTaskMachineLocal(mergedTask) && !isAutoMachineValue(origTask?.machine);
          const autoSelected = isAutoMachineValue(task.machine);
          const recState = taskRecommendations[i];
          const recData = recState?.data ?? null;
          const autoName = recData
            ? resolveAutoMachineName(recData.auto_machine_id, recData.auto_machine_name, recData.recommendations, machines)
            : "";
          const autoOptionLabel = recState?.status === "loading"
            ? t("assistant-taskeditor.plan_edit_machine_auto_checking")
            : recData?.auto_machine_id
              ? t("assistant-tasks.plan_machine_auto_recommended", { name: autoName })
              : t("assistant-taskeditor.plan_edit_machine_auto");
          const rankedMachines = rankMachinesByRecommendation(machines, recData?.recommendations);
          const machineChoices = [
            ...(!localBound ? [{ id: "", label: autoOptionLabel }] : []),
            ...rankedMachines.map((m) => {
              const rec = recData?.recommendations.find((r) => r.machine_id === m.id);
              const summary = formatRecommendationSummary(rec);
              const isAutoPick = Boolean(recData?.auto_machine_id && recData.auto_machine_id === m.id);
              const parts = [
                m.name,
                isAutoPick ? t("assistant-taskeditor.plan_edit_machine_tag_recommended") : "",
                summary || (m.online === false ? t("assistant-taskeditor.computer_offline") : ""),
              ].filter(Boolean);
              return { id: m.id, label: parts.join(" · ") };
            }),
          ];
          const known = autoSelected ? !localBound : machines.some((m) => m.id === task.machine);
          const selectedRec = !autoSelected ? recData?.recommendations.find((r) => r.machine_id === task.machine) : undefined;
          const selectedSummary = formatRecommendationSummary(selectedRec);
          const autoRec = recData?.auto_machine_id
            ? recData.recommendations.find((r) => r.machine_id === recData.auto_machine_id)
            : undefined;
          const autoDetail = recData
            ? (recData.auto_reason.trim() || formatRecommendationSummary(autoRec) || (recData.hub_fallback ? t("assistant-taskeditor.plan_edit_machine_hub_fallback_note") : ""))
            : "";
          const pinnedText = recData?.pinned_local
            ? (!recData.pinned_reason || recData.pinned_reason === "require_hub"
                ? t("assistant-taskeditor.plan_edit_machine_pinned_hub")
                : t("assistant-taskeditor.plan_edit_machine_pinned_reason", { reason: recData.pinned_reason }))
            : localBound
              ? t("assistant-taskeditor.plan_edit_machine_local_bound")
              : "";
          const restore = () => set(i, { machine: "" });
          const retry = () => recState?.retry();
          const showMachineStatus = Boolean(
            pinnedText
            || recState?.status === "loading"
            || recState?.status === "error"
            || recData !== null,
          );
          const advancedSummary = [
            task.cwd.trim(),
            task.model?.trim() || "",
            task.permission && (task.permission !== "default" || plan.tasks[i]?.permission) ? permissionLabel(task.permission) : "",
            task.workspace ? t("assistant-tasks.workspace") : "",
            task.role_pipeline?.enabled ? t("role-pipeline.role_pipeline") : "",
          ].filter(Boolean).join(" · ");
          const permissionBlocked = Boolean(permissionPreview?.permissions[i]?.reason);
          const permissionField = !origTask.readonly && (
            <div>
              <label htmlFor={`${id}-permission`} className={LABEL}>{t("assistant-taskeditor.plan_edit_permission")}</label>
              <select id={`${id}-permission`} value={task.permission} onChange={(e) => set(i, { permission: e.target.value })} className={FIELD}>
                {(!origTask.permission ? ["", ...PLAN_PERMISSIONS] : PLAN_PERMISSIONS).map((p) => <option key={p} value={p}>{p === "" ? t("assistant-tasks.perm_default") : permissionLabel(p)}</option>)}
              </select>
              {permissionBlocked && <p className="mt-1 text-label text-ink-3">{t("assistant-tasks.plan_permission_edit_hint")}</p>}
            </div>
          );
          return (
            <fieldset key={i} data-plan-edit-task={i} className="flex min-w-0 flex-col gap-3">
              <legend className="mb-2 text-[12px] font-semibold text-ink-3">{tasks.length > 1 ? t("assistant-taskeditor.plan_edit_task_n", { n: i + 1 }) : t("assistant-taskeditor.plan_edit_task")}</legend>
              <div>
                <label htmlFor={`${id}-prompt`} className={LABEL}>{t("assistant-taskeditor.plan_edit_prompt")}</label>
                <textarea ref={i === firstEditableIndex ? firstPrompt : undefined} autoFocus={i === firstEditableIndex} id={`${id}-prompt`} rows={4} value={task.prompt} placeholder={t("assistant-taskeditor.plan_edit_prompt")} onChange={(e) => set(i, { prompt: e.target.value })} className={`${FIELD} resize-y leading-relaxed`} />
              </div>
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                <div>
                  <label htmlFor={`${id}-title`} className={LABEL}>{t("assistant-taskeditor.plan_edit_title")}</label>
                  <input id={`${id}-title`} value={task.title} onChange={(e) => set(i, { title: e.target.value })} className={FIELD} />
                </div>
                <div>
                  <label htmlFor={`${id}-machine`} className={LABEL}>{t("assistant-taskeditor.plan_edit_machine")}</label>
                  <select id={`${id}-machine`} value={task.machine} onChange={(e) => set(i, { machine: e.target.value })} className={FIELD}>
                    {machineChoices.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.label}
                      </option>
                    ))}
                    {!known && <option value={task.machine}>{task.machine}</option>}
                  </select>
                </div>
              </div>
              {permissionBlocked && permissionField}
              {showMachineStatus && (
                <div
                  data-testid={`plan-edit-machine-status-${i}`}
                  aria-live="polite"
                  className="flex flex-col gap-1.5 rounded-control bg-inset px-3 py-2 text-submeta shadow-hairline"
                >
                  {recState?.status === "loading" && (
                    <div className="flex items-center gap-1.5 text-ink-3" role="status">
                      <Spinner size={10} />
                      <span>{t("assistant-taskeditor.plan_edit_machine_checking")}</span>
                    </div>
                  )}
                  {pinnedText && (
                    <div data-testid={`plan-edit-pinned-${i}`} role="status" className="leading-snug text-ink-2 [overflow-wrap:anywhere]">
                      {pinnedText}
                    </div>
                  )}
                  {recState?.status === "ready" && recData && autoSelected && (
                    recData.auto_machine_id ? (
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Pill tone={recData.hub_fallback ? "orange" : "accent"} size="sm">
                          {t(
                            recData.hub_fallback
                              ? "assistant-taskeditor.plan_edit_machine_fallback_badge"
                              : "assistant-taskeditor.plan_edit_machine_recommended_badge",
                            { name: autoName },
                          )}
                        </Pill>
                        {autoDetail && (
                          <span className={cx("min-w-0 leading-snug [overflow-wrap:anywhere]", recData.hub_fallback ? "text-orange" : "text-ink-2")}>
                            {autoDetail}
                          </span>
                        )}
                      </div>
                    ) : (
                      <p role="status" className="leading-snug text-orange [overflow-wrap:anywhere]">
                        {t("assistant-taskeditor.plan_edit_machine_no_match")}
                      </p>
                    )
                  )}
                  {recState?.status === "ready" && recData && !autoSelected && (
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-1">
                        {selectedSummary && (
                          <span className={cx("min-w-0 leading-snug [overflow-wrap:anywhere]", selectedRec && !selectedRec.eligible ? "text-orange" : "text-ink-2")}>
                            {selectedSummary}
                          </span>
                        )}
                        {recData.auto_machine_id && recData.auto_machine_id !== task.machine && (
                          <span className="text-ink-3">
                            {t("assistant-taskeditor.plan_edit_machine_auto_suggests", { name: autoName })}
                          </span>
                        )}
                      </div>
                      {!localBound && (
                        <Button size="sm" tone="quiet" testId={`plan-edit-restore-auto-${i}`} onClick={restore} className="shrink-0 whitespace-nowrap">
                          {t("assistant-taskeditor.plan_edit_machine_restore_auto")}
                        </Button>
                      )}
                    </div>
                  )}
                  {recState?.status === "error" && (
                    <div className="flex flex-wrap items-center justify-between gap-2 text-ink-3" role="status">
                      <span className="min-w-0 flex-1 leading-snug">{t("assistant-taskeditor.plan_edit_machine_unavailable")}</span>
                      <Button size="sm" tone="quiet" testId={`plan-edit-retry-recommend-${i}`} onClick={retry} className="shrink-0 whitespace-nowrap">
                        {t("assistant-taskeditor.plan_edit_machine_retry")}
                      </Button>
                    </div>
                  )}
                </div>
              )}
              <DisclosureSection testId={`plan-edit-advanced-${i}`} className="w-full min-w-0 rounded-card bg-inset shadow-hairline" bodyId={`${id}-advanced`} bodyClassName="border-t border-line bg-inset"
                headerClassName="flex w-full min-w-0 items-center gap-3 px-4 py-2.5 pointer-coarse:min-h-11" chevron="end" chevronClassName="text-ink-3" header={<>
                  <span className="min-w-0 flex-1">
                    <span className="block truncate text-meta text-ink">{t("assistant-taskeditor.plan_edit_advanced_options")}</span>
                    <span className="mt-0.5 block truncate text-submeta text-ink-3">{advancedSummary || t("assistant-taskeditor.plan_edit_advanced_summary")}</span>
                  </span>
                  {advancedSummary && <span className="shrink-0 text-submeta text-ink-3">{t("assistant-taskeditor.plan_edit_advanced_configured")}</span>}
                </>}>
                <div className="flex flex-col gap-3 p-3">
                  <div>
                    <label htmlFor={`${id}-cwd`} className={LABEL}>{t("assistant-taskeditor.plan_edit_cwd")}</label>
                    <input id={`${id}-cwd`} value={task.cwd} spellCheck={false} autoCapitalize="off" autoCorrect="off" onChange={(e) => set(i, { cwd: e.target.value })} className={`${FIELD} font-mono text-[12.5px]`} />
                  </div>
                  <TaskWorkspaceEditor plan={{ ...plan, tasks: plan.tasks.map((t, j) => ({ ...t, ...tasks[j], machine: isAutoMachineValue(tasks[j].machine) && original.tasks[j]?.machine ? AUTO_MACHINE : tasks[j].machine, workspace_resolved: undefined })) }} index={i}
                    onChange={(workspace) => set(i, {
                      workspace,
                      ...(isTaskMachineLocal({ ...mergedTask, workspace }) && isAutoMachineValue(task.machine) && !isAutoMachineValue(origTask?.machine)
                        ? { machine: origTask!.machine }
                        : {}),
                    })} />
                  <div>
                    <label htmlFor={`${id}-model`} className={LABEL}>{t("assistant-taskeditor.plan_edit_model")}</label>
                    <input id={`${id}-model`} value={task.model ?? ""} spellCheck={false} autoCapitalize="off" autoCorrect="off" placeholder={modelPlaceholder(plan.tasks[i]?.model, plan.tasks[i]?.tier)} onChange={(e) => set(i, { model: e.target.value })} className={FIELD} />
                  </div>
                  {!permissionBlocked && permissionField}
                  {!origTask.readonly && (
                    <Suspense fallback={null}>
                      <PlanPipelineChoice manager={manager} value={task.role_pipeline} onChange={(role_pipeline) => set(i, { role_pipeline })} />
                    </Suspense>
                  )}
                  {ultracodeOffered && planOffersUltracode(plan.tasks[i]!) && (
                    <div data-testid="plan-edit-ultracode">
                      <UltracodeStartRow on={task.ultracode} blocked={machineStartBlocked({ features, machines }, task.machine)} onChange={(on) => set(i, { ultracode: on })} />
                    </div>
                  )}
                </div>
              </DisclosureSection>
            </fieldset>
          );
        })}
      </div>
    </Dialog>
  );
}
