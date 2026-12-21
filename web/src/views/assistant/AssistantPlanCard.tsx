import { lazy, Suspense, useId, useMemo, useState, type Dispatch, type ReactNode, type SetStateAction } from "react";
import { ApiError } from "../../lib/api";
import { agentName } from "../../lib/agent-kind";
import { engineName } from "../../lib/engine-names";
import { agentApprovalModeTitle } from "../../lib/agent-permission-copy";
import {
  conversationHeaders,
  hasDeferredPlanTasks,
  useFeed,
  type PlanStartOptions,
  type PlanTask,
  type TaskPlan,
  type TaskPermissionPreview,
  type TaskWorkspace,
} from "../../lib/feed";
import { dismissPlan, startPlan } from "../../lib/feed-actions";
import { isAutoMachineValue, planEditsOf, planEditsToSend, planUltracodeToSend } from "../../lib/plan-edits";
import {
  buildTaskRecommendRequest,
  formatRecommendationSummary,
  resolveAutoMachineName,
  usePlacementRecommend,
} from "../../lib/placement-recommend";
import { openTask } from "../../lib/handoff";
import { openLink } from "../../lib/links";
import { navigate } from "../../lib/router";
import {
  parsePlanOverlapCertainty,
  parsePlanOverlapTodoState,
  parsePlanStartReason,
  type PlanTaskCoveredBy,
  type PlanTaskOverlap,
} from "../../lib/plan-start-wire";
import { todoID } from "../../lib/ids-wire";
import { getState, hubHas, useStore } from "../../lib/store";
import { useStoreRows } from "../../lib/store-rows";
import { isSupersededFailedStart, type Todo } from "../../lib/todos";
import { supersededFailedStartTargets } from "../../lib/todo-triage";
import type { Machine } from "../../lib/types";
import { namedLauncher, providerIdNote, providerTitle, useProviderNames } from "../../lib/provider-names";
import { useChosenManager, useLinkManager, useShownManager } from "../../lib/manager-choice";
import { machineStartBlocked, planOffersUltracode, ULTRACODE_FEATURE } from "../../lib/ultracode";
import { CardHead, CardQuestion } from "../../ui/CardHead";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { UltracodeChip } from "../chat/Ultracode";
import { formatList, t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { TaskWorkspaceEditor, TaskWorkspaceLine } from "./TaskWorkspace";
import { PlanPermissionNotice, PlanTaskPermissionNote, usePlanPermissionPreview, type OwnerConfirmation } from "./PlanPermissionPreview";
import type { RolePipelinePlanSpec } from "../../lib/role-pipeline";
import { parseRolePipelineStageKind, type RolePipelineStageKind } from "../../lib/task-core-wire";

// The plan's brief and editor remain separate intent-loaded chunks inside this on-demand card implementation.
const PlanBrief = lazy(() => import("./TaskBrief").then((m) => ({ default: m.PlanBrief })));
const PlanEditDialog = lazyPage(() => import("./PlanEdit").then((m) => m.PlanEditDialog));
const SecondOpinionPanel = lazy(() => import("./SecondOpinionPanel"));

const EMPTY_TODOS: Todo[] = [];

const PIPELINE_KIND_LABEL_KEYS: Record<RolePipelineStageKind, "role-pipeline.kind_investigate" | "role-pipeline.kind_design" | "role-pipeline.kind_implement" | "role-pipeline.kind_verify" | "role-pipeline.kind_review" | "role-pipeline.kind_custom"> = {
  investigate: "role-pipeline.kind_investigate",
  design: "role-pipeline.kind_design",
  implement: "role-pipeline.kind_implement",
  verify: "role-pipeline.kind_verify",
  review: "role-pipeline.kind_review",
  custom: "role-pipeline.kind_custom",
};

/** Read-only one-line stage summary shown on a plan task when the assistant chose a role pipeline. */
export function planPipelineSummary(spec?: RolePipelinePlanSpec): string {
  if (spec?.enabled !== true) return "";
  if (spec.stages?.length) {
    return spec.stages
      .map((stage) => {
        const rawKind = stage.kind?.trim().toLowerCase() ?? "";
        if (rawKind) {
          const parsed = parseRolePipelineStageKind(rawKind);
          if (typeof parsed === "string") return t(PIPELINE_KIND_LABEL_KEYS[parsed]);
          return stage.role?.trim() || parsed.unknown;
        }
        return stage.role?.trim() || "";
      })
      .filter(Boolean)
      .join(" › ");
  }
  return [
    t("role-pipeline.kind_investigate"),
    t("role-pipeline.kind_implement"),
    t("role-pipeline.kind_review"),
  ].join(" › ");
}

/** A task of a started plan that did not start: why. */
function PlanTaskFailed({ task }: { task: PlanTask }) {
  // A blank reason from the hub would leave the sentence hanging after the colon (#4809).
  const error = task.error?.trim() || t("assistant-tasks.unknown_reason");
  return <span className="text-red">{t("assistant-tasks.plan_task_failed", { title: task.title, error })}</span>;
}

/** Why each task's computer can't start with ultracode (#12; a known Claude Code too old), "" where it can; undefined
 *  where the hub has no ultracode, and the card shows none. Nothing is read for a plan no longer open. */
function usePlanUltracodeBlocked(plan: TaskPlan): string[] | undefined {
  const open = plan.state === "open" || hasDeferredPlanTasks(plan);
  const offered = useStore((s) => open && hubHas(s.features, ULTRACODE_FEATURE));
  const rows = useStoreRows((s) => (open ? plan.tasks.map((task) => ({ why: machineStartBlocked(s, task.machine) })) : []));
  return offered ? rows.map((r) => r.why) : undefined;
}

/** A computer can't start with ultracode now (what Start sends checks it as it goes). */
const ultracodeBlockedNow = (machine: string) => Boolean(machineStartBlocked(getState(), machine));

/** What "Start these directly" remembers, said on the card (#8095): each task that changes files, by its computer and
 *  folder; the remembered kind then covers that folder's subfolders too. "" when every task only reads: those start
 *  without asking anyway, so there is nothing to remember. */
export function rememberScope(tasks: PlanTask[], machines: Machine[]): string {
  const places = [...new Set(tasks.filter((task) => !task.readonly).map((task) =>
    t("assistant-tasks.plan_remember_place", {
      machine: isAutoMachineValue(task.machine)
        ? t("assistant-tasks.plan_machine_auto")
        : (machines.find((m) => m.id === task.machine)?.name ?? task.machine),
      directory: task.cwd,
    })))];
  return places.length ? t("assistant-tasks.plan_remember", { places: formatList(places) }) : "";
}

/** A current hub names the uncovered writable tasks; an unknown gate fails closed. No start field means an older hub. */
function rememberTasks(plan: TaskPlan, activeIndices?: ReadonlySet<number>): PlanTask[] {
  if (!plan.start) {
    return activeIndices ? plan.tasks.filter((_, index) => activeIndices.has(index)) : plan.tasks;
  }
  if (parsePlanStartReason(plan.start.reason) !== "start_authorization") return [];
  const offered = new Set(plan.start.remember ?? []);
  return plan.tasks.filter((_, index) => offered.has(index) && (!activeIndices || activeIndices.has(index)));
}

function safeTodoUrl(raw?: string): string {
  if (!raw) return "";
  const trimmed = raw.trim();
  return /^(\/todos\/|https?:\/\/)/i.test(trimmed) ? trimmed : "";
}

function parseApiOverlapConflicts(raw: unknown): PlanTaskOverlap[] {
  if (!Array.isArray(raw)) return [];
  const out: PlanTaskOverlap[] = [];
  for (const item of raw) {
    if (!item || typeof item !== "object") continue;
    const rec = item as Record<string, unknown>;
    const taskIndex = typeof rec.task_index === "number" && Number.isInteger(rec.task_index) && rec.task_index >= 0 ? rec.task_index : -1;
    if (taskIndex < 0) continue;
    const certRaw = typeof rec.certainty === "string" ? parsePlanOverlapCertainty(rec.certainty) : "suspected";
    const certainty = certRaw === "confirmed" ? "confirmed" : "suspected";
    const rawTodoId = typeof rec.todo_id === "string" ? rec.todo_id.trim() : "";
    const todoStateRaw = typeof rec.todo_state === "string" ? parsePlanOverlapTodoState(rec.todo_state) : undefined;
    const todoState = typeof todoStateRaw === "string" ? todoStateRaw : undefined;
    out.push({
      task_index: taskIndex,
      certainty,
      ...(rawTodoId ? { todo_id: todoID(rawTodoId) } : {}),
      ...(typeof rec.todo_title === "string" && rec.todo_title.trim() ? { todo_title: rec.todo_title.trim() } : {}),
      ...(typeof rec.todo_url === "string" && safeTodoUrl(rec.todo_url) ? { todo_url: safeTodoUrl(rec.todo_url) } : {}),
      ...(todoState ? { todo_state: todoState } : {}),
    });
  }
  return out;
}

function coveredStatusLabel(state?: string): string {
  const parsed = state ? parsePlanOverlapTodoState(state) : undefined;
  switch (parsed) {
    case "working":
    case "needs_you":
      return t("assistant-tasks.plan_covered_running");
    case "done":
      return t("assistant-tasks.plan_covered_done");
    case "waiting":
      return t("assistant-tasks.plan_covered_waiting");
    default:
      return t("assistant-tasks.plan_overlap_skipped_label");
  }
}

/** The scheduled task whose own run planned this (#8045), named for the card's "Let … start these by itself"; null for
 *  every other plan, which the card draws as before. */
export function planSchedule(plan: TaskPlan): { id: string; name: string } | null {
  const task = plan.tasks.find((task) => task.schedule);
  if (!task?.schedule) return null;
  return { id: task.schedule, name: task.schedule_title?.trim() || t("assistant-tasks.plan_schedule_unnamed") };
}

type PlanCardViewProps = {
  plan: TaskPlan;
  remember: boolean;
  scheduleGrant: boolean;
  editing: boolean;
  ultraChoice: Record<number, boolean>;
  workspaceChoice: Record<number, TaskWorkspace>;
  setRemember: Dispatch<SetStateAction<boolean>>;
  setScheduleGrant: Dispatch<SetStateAction<boolean>>;
  setEditing: Dispatch<SetStateAction<boolean>>;
  setUltraChoice: Dispatch<SetStateAction<Record<number, boolean>>>;
  setWorkspaceChoice: Dispatch<SetStateAction<Record<number, TaskWorkspace>>>;
  numberClass: string;
  rememberClass: string;
  rule?: ReactNode;
};

/** The loaded implementation. Tasks.tsx owns all useState values above this boundary and keeps them while this chunk
 *  is pending; this component only reads the stores and draws the same card as before the split. */
export function PlanCardView({ plan, remember, scheduleGrant, editing, ultraChoice, workspaceChoice, setRemember, setScheduleGrant, setEditing, setUltraChoice, setWorkspaceChoice, numberClass, rememberClass, rule }: PlanCardViewProps) {
  const partial = hasDeferredPlanTasks(plan);
  const pending = plan.state === "open" || partial;
  const verifyPermissions = useStore((s) => hubHas(s.features, "permissions.task-plan-preview"));
  const busy = useFeed((s) => s.busy[plan.id]);
  const machines = useStore((s) => s.machines);
  const secondOpinionOn = useStore((s) => hubHas(s.features, "module.second-opinion"));
  const chatManager = useLinkManager();
  const chosen = useChosenManager();
  const [secondOpinionPlanId, setSecondOpinionPlanId] = useState<string | null>(null);
  const secondOpinionOpen = secondOpinionPlanId === plan.id;
  const checkSuperseded = plan.state === "started" && plan.tasks.some((task) => !task.skipped && !task.covered_by && Boolean(task.error) && Boolean(task.todo_id));
  const todosForSuperseded = useStore((s) => (checkSuperseded ? s.todos : EMPTY_TODOS));
  const grantId = useId();
  const blocked = usePlanUltracodeBlocked(plan);
  const [legacyOverlap, setLegacyOverlap] = useState<{ planId: string; message: string; todoId: string; todoUrl: string }>({ planId: "", message: "", todoId: "", todoUrl: "" });
  const [runtimeConflicts, setRuntimeConflicts] = useState<{ planId: string; items: PlanTaskOverlap[] }>({ planId: "", items: [] });
  const [overrideStart, setOverrideStart] = useState<{ planId: string; map: Record<number, boolean> }>({ planId: "", map: {} });
  // Rows the owner confirmed on their own (owner_confirmable): index → the preview revision confirmed; a new preview asks again.
  const [ownerConfirmed, setOwnerConfirmed] = useState<{ planId: string; rows: Record<number, string> }>({ planId: "", rows: {} });
  const collaborationRolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const [permissionChanged, setPermissionChanged] = useState(false);
  const draftKey = JSON.stringify([plan.manager, plan.id, plan.state, plan.tasks.map((task) => !!task.permission_deferred)]);
  const [draft, setDraft] = useState<{ key: string; edits: Partial<PlanTask>[]; editedIndices: Set<number> }>();
  const activeDraft = draft?.key === draftKey ? draft : undefined;
  const planManager = useShownManager();
  const openOverlapTarget = (todoId: string, todoUrl: string) => {
    if (todoId) openTask(todoId);
    else if (todoUrl.startsWith("/")) navigate(todoUrl);
    else if (todoUrl) openLink(todoUrl);
  };
  const activeLegacyOverlap = legacyOverlap.planId === plan.id ? legacyOverlap : null;
  const run = (f: () => Promise<unknown>) => {
    if (legacyOverlap.planId === plan.id) setLegacyOverlap({ planId: "", message: "", todoId: "", todoUrl: "" });
    return f().catch((e) => {
      if (e instanceof ApiError && e.code === "plan_overlap") {
        const todoId = typeof e.body.todo_id === "string" ? e.body.todo_id.trim() : "";
        const todoUrl = safeTodoUrl(typeof e.body.todo_url === "string" ? e.body.todo_url : "");
        const parsedConflicts = parseApiOverlapConflicts(e.body.conflicts);
        if (parsedConflicts.length > 0) {
          setRuntimeConflicts({ planId: plan.id, items: parsedConflicts });
          setOverrideStart((prev) => {
            if (prev.planId !== plan.id) return prev;
            const next = { ...prev.map };
            let changed = false;
            for (const ov of parsedConflicts) {
              if (next[ov.task_index]) {
                delete next[ov.task_index];
                changed = true;
              }
            }
            return changed ? { planId: plan.id, map: next } : prev;
          });
        } else {
          const bodyPlan = e.body.plan as TaskPlan | undefined;
          if (!bodyPlan?.start?.overlaps?.length && !plan.start?.overlaps?.length) {
            setLegacyOverlap({ planId: plan.id, message: e.message, todoId, todoUrl });
          }
        }
        const action = todoId || todoUrl
          ? { label: t("assistant-tasks.plan_overlap_open"), run: () => openOverlapTarget(todoId, todoUrl) }
          : undefined;
        toast(e.message, "info", action);
        return;
      }
      toast(t("assistant-tasks.start_failed", { error: String(e instanceof Error ? e.message : e) }), "error");
    });
  };
  const overlapsByIndex = new Map<number, PlanTaskOverlap>();
  for (const ov of plan.start?.overlaps ?? []) {
    overlapsByIndex.set(ov.task_index, ov);
  }
  if (runtimeConflicts.planId === plan.id) {
    for (const ov of runtimeConflicts.items) {
      if (!overlapsByIndex.has(ov.task_index)) overlapsByIndex.set(ov.task_index, ov);
    }
  }
  const activeOverrides = overrideStart.planId === plan.id ? overrideStart.map : {};
  const classifications = plan.tasks.map((task, i) => {
    const alreadyStarted = partial && !task.permission_deferred && !task.skipped && !task.covered_by;
    const ov = overlapsByIndex.get(i);
    const certParsed = ov ? parsePlanOverlapCertainty(ov.certainty) : undefined;
    const certainty = certParsed === "confirmed" ? "confirmed" : ov ? "suspected" : undefined;
    const isConfirmedCovered = Boolean(task.skipped || task.covered_by || certainty === "confirmed");
    const suspected = !isConfirmedCovered && certainty === "suspected" ? ov : undefined;
    const isPreSkipped = Boolean(suspected && !(activeOverrides[i] ?? activeDraft?.editedIndices.has(i)));
    const willStart = !alreadyStarted && !isConfirmedCovered && !isPreSkipped;
    return { ov, certainty, alreadyStarted, isConfirmedCovered, suspected, isPreSkipped, willStart };
  });
  const activeIndicesSet = new Set<number>();
  const coveredIndicesSet = new Set<number>();
  const skipIndices: number[] = [];
  const allowOverlapIndices: number[] = [];
  classifications.forEach((c, i) => {
    if (c.willStart) activeIndicesSet.add(i);
    if (c.isConfirmedCovered || c.alreadyStarted) coveredIndicesSet.add(i);
    if (!plan.tasks[i]!.skipped && (c.certainty === "confirmed" || c.isPreSkipped)) skipIndices.push(i);
    if (c.suspected && activeOverrides[i]) allowOverlapIndices.push(i);
  });
  const startCount = activeIndicesSet.size;
  const hasAnySkipped = startCount < plan.tasks.length;
  const singleSuspected = plan.tasks.length === 1 && startCount === 0 && Boolean(classifications[0]?.suspected);
  const startOptions = skipIndices.length > 0 || allowOverlapIndices.length > 0
    ? { ...(skipIndices.length > 0 ? { skipIndices } : {}), ...(allowOverlapIndices.length > 0 ? { allowOverlapIndices } : {}) }
    : undefined;

  // each task's choice, the card's own else the assistant's: the chip draws it (off where the computer can't), "Edit"
  // opens with it (so a task moved there to a computer that can has it again), and Start sends it, off where it can't
  const ultracode = plan.tasks.map((task, i) => ultraChoice[i] ?? activeDraft?.edits[i]?.ultracode ?? task.ultracode === true);
  const editedPlan = { ...plan, tasks: plan.tasks.map((task, i) => {
    const edit = activeDraft?.edits[i];
    const workspace = workspaceChoice[i] ?? edit?.workspace;
    return { ...task, ...edit, ...(workspace === undefined ? {} : { workspace, workspace_resolved: undefined }) };
  }) };
  const startEdits = () => {
    const edits = planUltracodeToSend(plan, ultracode, ultracodeBlockedNow) ?? plan.tasks.map(() => ({}));
    const all = edits.map((e, i) => ({
      ...activeDraft?.edits[i],
      ...e,
      ...(workspaceChoice[i] === undefined ? {} : { workspace: workspaceChoice[i] }),
    }));
    return all.some((e) => Object.keys(e).length) ? all : undefined;
  };
  const selectedEdits = startEdits();
  const selectedOptions = startOptions;
  const permissionSelection = pending && verifyPermissions && startCount > 0 ? JSON.stringify([selectedEdits, selectedOptions]) : null;
  const { preview: checked, error: previewError, retry: recheckPermissions } = usePlanPermissionPreview(plan, permissionSelection);
  const confirmedRows = verifyPermissions && checked && ownerConfirmed.planId === plan.id
    ? [...activeIndicesSet].filter((i) => { const p = checked.permissions[i]; return Boolean(p?.owner_confirmable && p.revision && ownerConfirmed.rows[i] === p.revision); })
    : [];
  // the check's counts with the rows the owner confirmed counted as ready
  const preview = checked && confirmedRows.length
    ? { ...checked, ready_count: checked.ready_count + confirmedRows.length, blocked_count: checked.blocked_count - confirmedRows.length }
    : checked;
  const readyIndices = verifyPermissions
    ? new Set([...activeIndicesSet].filter((i) => preview?.permissions[i]?.revision && !preview.permissions[i]?.reason))
    : activeIndicesSet;
  const grantScope = preview ? { ...editedPlan, tasks: editedPlan.tasks.map((task, i) => ({
    ...task, machine: preview.permissions[i]?.machine || task.machine,
    readonly: task.readonly || preview.permissions[i]?.effective === "plan",
  })) } : editedPlan;
  const scope = rememberScope(rememberTasks(grantScope, readyIndices), machines);
  const rememberStart = remember && scope !== "";
  // This grant covers only the writable rows admitted in this start.
  const schedule = rememberScope(grantScope.tasks.filter((_, i) => readyIndices.has(i)), machines) ? planSchedule(plan) : null;
  const grant = Boolean(schedule) && scheduleGrant;
  const startWith = (edits?: Partial<PlanTask>[], options?: PlanStartOptions): Promise<unknown> | undefined => {
    if (options?.allowOverlapIndices?.length === 1 && options.allowOverlapIndices[0] === 0 && startCount === 0 && verifyPermissions) {
      setOverrideStart({ planId: plan.id, map: { 0: true } });
      return;
    }
    if (verifyPermissions && edits === selectedEdits && options === selectedOptions) {
      return startWithConfirmedPermissions();
    }
    return run(async () => {
      const settled = await startPlan(plan, rememberStart, edits, grant, options);
      if (settled?.state === "dismissed" && settled.resolution === "covered") {
        toast(t("assistant-tasks.plan_auto_covered_toast"), "ok");
      }
    });
  };
  const startWithConfirmedPermissions = (also: number[] = []): Promise<unknown> | undefined => {
    if (!verifyPermissions) return startWith(selectedEdits, selectedOptions);
    const confirm = [...new Set([...confirmedRows, ...also])], more = confirm.length - confirmedRows.length;
    const ready = (preview?.ready_count ?? 0) + more, blocked = (preview?.blocked_count ?? 0) - more;
    if (!preview || !ready) return;
    return run(async () => {
      try {
        const settled = await startPlan(plan, rememberStart, selectedEdits, grant, {
          ...selectedOptions, permissions: preview.permissions, startReadyOnly: blocked > 0, ...(confirm.length ? { confirmUnverified: confirm } : {}),
        });
        if (settled?.state === "dismissed" && settled.resolution === "covered") {
          toast(t("assistant-tasks.plan_auto_covered_toast"), "ok");
        }
        setDraft(undefined);
        setPermissionChanged(false);
        setOwnerConfirmed({ planId: "", rows: {} });
        setRemember(false);
        setScheduleGrant(false);
      } catch (error) {
        if (!(error instanceof ApiError) || error.code !== "permission_preview_changed") throw error;
        setPermissionChanged(true);
        setRemember(false);
        setScheduleGrant(false);
        recheckPermissions();
      }
    });
  };
  if (!pending) {
    if (plan.state === "dismissed" && plan.resolution === "covered") {
      const coveredTargets: PlanTaskCoveredBy[] = [];
      const seenTodos = new Set<string>();
      for (const task of plan.tasks) {
        if (!task.covered_by?.todo_id) continue;
        const id = String(task.covered_by.todo_id);
        if (seenTodos.has(id)) continue;
        seenTodos.add(id);
        coveredTargets.push(task.covered_by);
      }
      const singleTitle = coveredTargets.length === 1 ? coveredTargets[0].todo_title?.trim() : "";
      return (
        <div data-plan-covered className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-meta text-ink-2">
          <span className="flex min-w-0 items-center gap-1.5">
            <Icon name="check" size={13} className="shrink-0 text-ink-3" />
            <span className="min-w-0 truncate">
              {singleTitle
                ? t("assistant-tasks.plan_covered_by_title", { title: singleTitle })
                : t("assistant-tasks.plan_covered_all")}
            </span>
          </span>
          {coveredTargets.length > 0 && (
            <div className="flex shrink-0 flex-wrap items-center gap-2">
              {coveredTargets.map((target) => {
                const targetTitle = coveredTargets.length > 1 ? target.todo_title?.trim() : "";
                return (
                  <button
                    key={String(target.todo_id)}
                    type="button"
                    data-plan-covered-open={String(target.todo_id)}
                    onClick={() => openOverlapTarget(String(target.todo_id), safeTodoUrl(target.todo_url))}
                    className={cx("whitespace-nowrap text-label font-medium text-ink underline underline-offset-2 hover:opacity-80", targetTitle && "max-w-[180px] truncate")}
                  >
                    {targetTitle || t("assistant-tasks.plan_overlap_open")}
                  </button>
                );
              })}
            </div>
          )}
        </div>
      );
    }
    const supersededByTask = new Map<number, { id?: string; title?: string }>();
    if (checkSuperseded && todosForSuperseded.length > 0) {
      const targets = supersededFailedStartTargets(todosForSuperseded, Date.now());
      plan.tasks.forEach((task, i) => {
        if (task.skipped || task.covered_by || !task.error || !task.todo_id) return;
        const todo = todosForSuperseded.find((row) => row.id === task.todo_id);
        if (!todo) return;
        const target = targets.get(todo.id);
        if (!isSupersededFailedStart(todo) && !target) return;
        const id = todo.view?.line?.args?.todo_id?.trim() || target?.id || undefined;
        const title = todo.view?.line?.args?.todo_title?.trim()
          || (id ? todosForSuperseded.find((row) => row.id === id)?.title?.trim() : undefined)
          || target?.title
          || undefined;
        supersededByTask.set(i, { id, title });
      });
    }
    const skippedTasks = plan.tasks.filter((task) => task.skipped || Boolean(task.covered_by));
    const startedCount = plan.tasks.length - skippedTasks.length;
    const failed = plan.tasks.filter((task, i) => !task.skipped && !task.covered_by && task.error && !supersededByTask.has(i));
    return (
      <div className="flex flex-col gap-1 text-meta text-ink-2">
        <span className="flex items-center gap-1.5">
          <Icon name={plan.state === "started" ? "check" : "x"} size={13} />
          {plan.state === "started"
            ? skippedTasks.length > 0
              ? t("assistant-tasks.plan_started_partial", { started: startedCount, skipped: skippedTasks.length })
              : t("assistant-tasks.plan_started", { count: plan.tasks.length })
            : t("assistant-tasks.plan_dismissed", { count: plan.tasks.length })}
        </span>
        {failed.map((task) => (
          <PlanTaskFailed key={task.title} task={task} />
        ))}
        {plan.tasks.map((task, i) => {
          const sup = supersededByTask.get(i);
          if (task.skipped || task.covered_by || sup) {
            const coverTitle = task.covered_by?.todo_title?.trim() || sup?.title;
            const coverId = task.covered_by?.todo_id ? String(task.covered_by.todo_id) : sup?.id;
            const coverUrl = task.covered_by?.todo_url ? safeTodoUrl(task.covered_by.todo_url) : "";
            return (
              <div key={i} data-plan-task-covered={i} className="flex items-center justify-between gap-2 rounded-control bg-inset px-2.5 py-1.5 text-label text-ink-2">
                <span className="truncate">
                  {task.title} · {coverTitle
                    ? t("assistant-tasks.plan_covered_by_title", { title: coverTitle })
                    : task.covered_by
                      ? t("assistant-tasks.plan_covered_running")
                      : sup
                        ? t("assistant-tasks.handoff_covered")
                        : t("assistant-tasks.plan_overlap_skipped_label")}
                </span>
                {coverId && (
                  <button
                    type="button"
                    data-plan-overlap-open={i}
                    onClick={() => openOverlapTarget(coverId, coverUrl)}
                    className="shrink-0 whitespace-nowrap font-medium text-ink underline underline-offset-2 hover:opacity-80"
                  >
                    {t("assistant-tasks.plan_overlap_open")}
                  </button>
                )}
              </div>
            );
          }
          return <TaskWorkspaceLine key={i} task={task} />;
        })}
      </div>
    );
  }
  return (
    // an open plan may carry a suggested rule: its line goes under the card (#5802)
    <>
    <div className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
      {/* the shell every card that waits on the owner has (DESIGN_SYSTEM 4.8, card audit P1): what it is, then the one question */}
      <div className="flex flex-col gap-0.5">
        <CardHead word={t("assistant-tasks.plan_card_kicker")} />
        <CardQuestion>{partial ? t("assistant-tasks.plan_permission_remaining", { count: startCount }) : t("assistant-tasks.plan_question", { count: plan.tasks.length })}</CardQuestion>
      </div>
      {permissionSelection && <PlanPermissionNotice preview={preview} error={previewError} changed={permissionChanged} retry={recheckPermissions} />}
      {editedPlan.tasks.map((tTask, i) => {
        const c = classifications[i]!;
        if (c.alreadyStarted) {
          const statusLabel = tTask.error ? t("assistant-tasks.plan_permission_start_failed") : t("assistant-tasks.plan_permission_dispatched");
          return (
            <div key={i} data-plan-task-started={i} className="flex min-w-0 items-center gap-2 rounded-control bg-inset px-3 py-2 text-label text-ink-2">
              <Icon name="check" size={13} className="shrink-0" />
              <span className="min-w-0 flex-1 truncate">{tTask.title}</span>
              <span className="shrink-0 text-ink-3">{statusLabel}</span>
            </div>
          );
        }
        if (c.isConfirmedCovered) {
          const covId = String(tTask.covered_by?.todo_id ?? c.ov?.todo_id ?? "").trim();
          const covUrl = safeTodoUrl(tTask.covered_by?.todo_url ?? c.ov?.todo_url);
          return (
            <div key={i} data-plan-task-covered={i} className="flex items-center justify-between gap-2 rounded-control bg-inset px-3 py-2 text-meta text-ink-2">
              <div className="flex min-w-0 items-center gap-2">
                <span className="truncate font-medium text-ink-2 line-through decoration-ink-3/50">{tTask.title}</span>
                <span className="shrink-0 whitespace-nowrap rounded-full bg-field px-2 py-0.5 text-submeta font-medium text-ink-2">
                  {c.ov?.todo_state
                    ? coveredStatusLabel(c.ov.todo_state)
                    : tTask.covered_by
                      ? t("assistant-tasks.plan_covered_running")
                      : t("assistant-tasks.plan_overlap_skipped_label")}
                </span>
              </div>
              {(covId || covUrl) && (
                <button
                  type="button"
                  data-plan-overlap-open={i}
                  onClick={() => openOverlapTarget(covId, covUrl)}
                  className="shrink-0 whitespace-nowrap text-label font-medium text-ink underline underline-offset-2 hover:opacity-80"
                >
                  {t("assistant-tasks.plan_overlap_open")}
                </button>
              )}
            </div>
          );
        }
        const sus = c.suspected;
        const susId = sus ? String(sus.todo_id ?? "").trim() : "";
        const susUrl = sus ? safeTodoUrl(sus.todo_url) : "";
        const susTitle = sus?.todo_title?.trim() ?? "";
        const susMsg = susTitle
          ? t("assistant-tasks.plan_overlap_suspected_title", { title: susTitle })
          : t("assistant-tasks.plan_overlap_suspected_untitled");
        return (
          <div key={i} data-plan-task={i} className="flex min-w-0 flex-col gap-2 rounded-control bg-inset px-3 py-2.5">
            <div className={cx(c.isPreSkipped && "opacity-70")}>
              <PlanTaskRow
                n={i + 1}
                planId={plan.id}
                taskIndex={i}
                conversation={plan.conversation}
                open={pending}
                task={tTask}
                permission={preview?.permissions[i]}
                numbered={plan.tasks.length > 1}
                numberClass={numberClass}
                ultra={blocked && planOffersUltracode(tTask) ? { on: ultracode[i], blocked: blocked[i], usesDefault: !ultracode[i] && tTask.ultracode === undefined } : undefined}
                busy={busy}
                onUltra={(on) => setUltraChoice((ch) => ({ ...ch, [i]: on }))}
                ownerConfirm={pending && preview?.permissions[i]?.owner_confirmable ? {
                  confirmed: confirmedRows.includes(i),
                  disabled: busy,
                  // the only row this start would take: the owner's confirmation starts it at once
                  confirm: () => startCount === 1 ? startWithConfirmedPermissions([i]) : setOwnerConfirmed((c) => ({ planId: plan.id, rows: { ...(c.planId === plan.id ? c.rows : {}), [i]: preview.permissions[i]!.revision } })),
                  cancel: () => setOwnerConfirmed((c) => { const rows = { ...c.rows }; delete rows[i]; return { ...c, rows }; }),
                } : undefined}
              />
              {!tTask.readonly && collaborationRolesOn && (() => {
                const summary = planPipelineSummary(tTask.role_pipeline);
                return summary ? (
                  <div data-plan-pipeline-summary className="mt-1 truncate text-submeta text-ink-3">{summary}</div>
                ) : null;
              })()}
            </div>
            {sus && (
              <div role="status" data-plan-task-suspected={i} className="flex flex-col gap-2 rounded-control bg-orange-tint px-3 py-2 text-label text-orange">
                <div className="flex items-start gap-2">
                  <span className="mt-px shrink-0 whitespace-nowrap rounded-full bg-surface/85 px-2 py-0.5 text-submeta font-semibold text-orange">
                    {c.isPreSkipped ? t("assistant-tasks.plan_overlap_will_skip") : t("assistant-tasks.plan_overlap_will_start")}
                  </span>
                  <span className="min-w-0 leading-snug">{susMsg}</span>
                </div>
                <div className="flex flex-wrap items-center justify-end gap-2.5">
                  {(susId || susUrl) && (
                    <button
                      type="button"
                      data-plan-overlap-open={i}
                      onClick={() => openOverlapTarget(susId, susUrl)}
                      className="whitespace-nowrap font-semibold underline underline-offset-2 hover:opacity-80"
                    >
                      {t("assistant-tasks.plan_overlap_open")}
                    </button>
                  )}
                  <button
                    type="button"
                    data-plan-overlap-toggle={i}
                    disabled={busy}
                    onClick={() => setOverrideStart((prev) => ({
                      planId: plan.id,
                      map: { ...(prev.planId === plan.id ? prev.map : {}), [i]: c.isPreSkipped },
                    }))}
                    className="whitespace-nowrap rounded-full bg-surface/90 px-2.5 py-0.5 font-semibold text-orange shadow-hairline hover:bg-surface disabled:opacity-50"
                  >
                    {c.isPreSkipped ? t("assistant-tasks.plan_overlap_start_anyway") : t("assistant-tasks.plan_overlap_skip_task")}
                  </button>
                </div>
              </div>
            )}
            {!c.isPreSkipped && (
              <TaskWorkspaceEditor plan={editedPlan} index={i} disabled={busy} onChange={(workspace) => setWorkspaceChoice((ch) => ({ ...ch, [i]: workspace }))} />
            )}
          </div>
        );
      })}
      {scope && <label className={cx("flex cursor-pointer items-start gap-2", rememberClass, "text-ink-2")}>
        <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} className="mt-0.5 shrink-0 accent-[var(--accent)]" />
        <span className="min-w-0 flex-1 break-all leading-snug">{scope}</span>
      </label>}
      {schedule && <div className="grid grid-cols-[auto_1fr] items-center gap-x-2 gap-y-0.5">
        <input id={grantId} type="checkbox" checked={scheduleGrant} onChange={(e) => setScheduleGrant(e.target.checked)} aria-describedby={`${grantId}-note`} className="accent-[var(--accent)]" />
        <label htmlFor={grantId} className="cursor-pointer text-label text-ink-2">{t("assistant-tasks.plan_schedule_grant", { name: schedule.name })}</label>
        <p id={`${grantId}-note`} className="col-start-2 text-label text-ink-3">{t("assistant-tasks.plan_schedule_grant_note")}</p>
      </div>}
      {activeLegacyOverlap && (
        <div role="status" data-plan-overlap className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-orange-tint px-3 py-2 text-label text-orange">
          <span className="min-w-0 flex-1">{activeLegacyOverlap.message}</span>
          <div className="flex shrink-0 items-center gap-2.5">
            {(activeLegacyOverlap.todoId || activeLegacyOverlap.todoUrl) && (
              <button
                type="button"
                data-plan-overlap-open
                onClick={() => openOverlapTarget(activeLegacyOverlap.todoId, activeLegacyOverlap.todoUrl)}
                className="whitespace-nowrap font-semibold underline underline-offset-2 hover:opacity-80"
              >
                {t("assistant-tasks.plan_overlap_open")}
              </button>
            )}
            <button
              type="button"
              data-plan-overlap-dismiss
              onClick={() => run(() => dismissPlan(plan))}
              className="whitespace-nowrap font-semibold underline underline-offset-2 hover:opacity-80"
            >
              {t("assistant-tasks.plan_dismiss")}
            </button>
          </div>
        </div>
      )}
      {secondOpinionOn && (
        <div data-plan-second-opinion className="flex flex-col gap-2">
          {!secondOpinionOpen ? (
            <div className="flex items-center">
              <Button tone="quiet" disabled={busy} onClick={() => setSecondOpinionPlanId(plan.id)} className="whitespace-nowrap">
                {t("assistant-second-opinion.trigger")}
              </Button>
            </div>
          ) : (
            <Suspense fallback={<Loading />}>
              <SecondOpinionPanel
                key={plan.id}
                kind="plan"
                plan={editedPlan}
                manager={chatManager ?? chosen ?? undefined}
                onClose={() => setSecondOpinionPlanId(null)}
              />
            </Suspense>
          )}
        </div>
      )}
      {/* Start stays in reach (#3822): a card taller than the tray it scrolls in (several tasks, an opened brief) keeps
          its buttons at the tray's bottom edge; a card that fits looks as it did (the padding it takes it gives back) */}
      {/* the footer every waiting card has: the way out on the left, the action it asks for last on the right */}
      <div data-plan-actions className="sticky bottom-0 z-[1] -mx-4 -mt-2 -mb-4 flex flex-wrap items-center gap-2 rounded-b-card bg-surface px-4 pt-2 pb-4">
        {startCount === 0 ? (
          <>
            {singleSuspected && (
              <Button tone="quiet" disabled={busy} onClick={() => startWith(startEdits(), { allowOverlapIndices: [0] })} className="whitespace-nowrap">
                {t("assistant-tasks.plan_overlap_start_anyway")}
              </Button>
            )}
            <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
              {coveredIndicesSet.size < plan.tasks.length && (
                <Button disabled={busy} onClick={() => setEditing(true)} className="whitespace-nowrap">
                  {t("assistant-tasks.plan_edit")}
                </Button>
              )}
              <Button tone="accent" testId="plan-primary" busy={busy} onClick={() => run(() => dismissPlan(plan))} className="whitespace-nowrap">
                {t("assistant-tasks.plan_dismiss")}
              </Button>
            </div>
          </>
        ) : (
          <>
            {!partial && <Button tone="quiet" disabled={busy} onClick={() => run(() => dismissPlan(plan))} className="whitespace-nowrap">
              {t("assistant-tasks.plan_dismiss")}
            </Button>}
            <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
              <Button disabled={busy} onClick={() => setEditing(true)} className="whitespace-nowrap">
                {preview?.blocked_count ? t("assistant-tasks.plan_permission_adjust") : t("assistant-tasks.plan_edit")}
              </Button>
              {(!preview || preview.ready_count > 0) && <Button tone="accent" testId="plan-primary" busy={busy} disabled={verifyPermissions && !preview?.ready_count} onClick={() => startWith(selectedEdits, selectedOptions)} className="whitespace-nowrap">
                {permissionSelection && !preview && !previewError ? t("assistant-tasks.plan_permission_checking")
                  : preview?.blocked_count && preview.ready_count > 0 ? t("assistant-tasks.plan_permission_start_ready", { count: preview.ready_count })
                  : hasAnySkipped
                  ? t("assistant-tasks.plan_start_remaining", { count: startCount })
                  : plan.tasks.length > 1
                    ? t("assistant-tasks.plan_start_n", { count: plan.tasks.length })
                    : t("assistant-tasks.plan_start")}
              </Button>}
            </div>
          </>
        )}
      </div>
      {editing && <Suspense fallback={<Loading />}>
        <PlanEditDialog
          plan={editedPlan}
          original={plan}
          manager={planManager}
          coveredIndices={coveredIndicesSet}
          ultracode={ultracode}
          permissionPreview={preview}
          reviewPermissions={verifyPermissions}
          onClose={() => setEditing(false)}
          onStart={(edits) => {
            setEditing(false);
            const baseline = planEditsToSend(plan, planEditsOf(editedPlan, ultracode), ultracodeBlockedNow);
            const editedSet = new Set<number>();
            edits.forEach((entry, idx) => {
              if (JSON.stringify(entry ?? {}) !== JSON.stringify(baseline[idx] ?? {})) editedSet.add(idx);
            });
            const editSkip = skipIndices.filter((idx) => coveredIndicesSet.has(idx) || !editedSet.has(idx));
            const remainingCount = plan.tasks.filter((task, idx) => !task.skipped && !editSkip.includes(idx)).length;
            const finalSkip = remainingCount > 0 ? editSkip : skipIndices.filter((idx) => coveredIndicesSet.has(idx));
            const editOptions = finalSkip.length > 0 || allowOverlapIndices.length > 0
              ? { ...(finalSkip.length > 0 ? { skipIndices: finalSkip } : {}), ...(allowOverlapIndices.length > 0 ? { allowOverlapIndices } : {}) }
              : undefined;
            if (verifyPermissions) {
              setWorkspaceChoice({});
              setUltraChoice({});
              setDraft({ key: draftKey, edits, editedIndices: editedSet });
            } else void startWith(edits, editOptions);
          }}
        />
      </Suspense>}
    </div>
    {rule}
    </>
  );
}

function planDispatchReason(dispatch: PlanTask["dispatch"]): string {
  if (dispatch?.quota_note) return dispatch.quota_note;
  if (!dispatch || !dispatch.reason || dispatch.reason === "only") return "";
  const rawArgs = dispatch.args ?? {};
  const args: Record<string, string | number> = {};
  for (const [k, v] of Object.entries(rawArgs)) {
    if (typeof v === "string" || typeof v === "number") args[k] = v;
  }
  // dispatch.candidate is the 0-based index into the tier's candidates (the same index as /candidates); people count from 1
  const candidate = typeof dispatch.candidate === "number" && dispatch.candidate >= 0 ? dispatch.candidate + 1 : 1;
  const tier = args.tier ?? dispatch.tier ?? "";
  const base: Record<string, string | number> = { ...args, tier, candidate };
  const detail = args.detail ?? args.cause ?? args.provider ?? "";

  switch (dispatch.reason) {
    case "first":
      return t("assistant-tasks.dispatch_reason_first", base);
    case "score":
      if (args.minutes !== undefined && args.first_pass !== undefined && args.headroom !== undefined) {
        return t("assistant-tasks.dispatch_reason_score", base);
      }
      return t("assistant-tasks.dispatch_reason_score_short", base);
    case "quota":
      return detail
        ? t("assistant-tasks.dispatch_reason_quota_detail", { ...base, detail })
        : t("assistant-tasks.dispatch_reason_quota", base);
    case "unavailable":
      return t("assistant-tasks.dispatch_reason_unavailable", base);
    case "kept":
      return t("assistant-tasks.dispatch_reason_kept", base);
    case "switched":
      return detail
        ? t("assistant-tasks.dispatch_reason_switched_detail", { ...base, detail })
        : t("assistant-tasks.dispatch_reason_switched", base);
    case "over_pace":
      return t("assistant-tasks.dispatch_reason_over_pace", base);
    default:
      return t("assistant-tasks.dispatch_reason_fallback", { ...base, reason: dispatch.reason });
  }
}

function PlanTaskRow({ n, planId, taskIndex, conversation, open, task, permission, numbered, numberClass, ultra, busy, onUltra, ownerConfirm }: { n: number; planId: string; taskIndex: number; conversation: string; open: boolean; task: PlanTask; permission?: TaskPermissionPreview; numbered: boolean; numberClass: string; ultra?: { on: boolean; blocked: string; usesDefault: boolean }; busy?: boolean; onUltra: (on: boolean) => void; ownerConfirm?: OwnerConfirmation }) {
  const machines = useStore((s) => s.machines);
  const autoMode = isAutoMachineValue(task.machine);
  const recommendActive = open && autoMode;
  const recommendReq = useMemo(
    () => (recommendActive ? buildTaskRecommendRequest(planId, taskIndex, task, true) : null),
    [recommendActive, planId, taskIndex, task],
  );
  const recommendHeaders = useMemo(() => conversationHeaders(conversation), [conversation]);
  const recommend = usePlacementRecommend(recommendReq, { enabled: recommendActive, headers: recommendHeaders });
  const recData = recommend.data;
  const autoName = recData
    ? resolveAutoMachineName(recData.auto_machine_id, recData.auto_machine_name, recData.recommendations, machines)
    : "";
  const machineRecord = machines.find((m) => m.id === (permission?.machine || task.machine));
  const machine = permission?.machine
    ? machineRecord?.name ?? permission.machine
    : autoMode
    ? (autoName ? t("assistant-tasks.plan_machine_auto_recommended", { name: autoName }) : t("assistant-tasks.plan_machine_auto"))
    : (machineRecord?.name ?? task.machine);
  // The preview names the runtime host (herdr, Orca, Paseo…) separately from the Agent it runs.
  const runtime = permission?.host
    ? (permission.host === "agy" ? agentName("agy") : engineName(permission.host, machineRecord))
    : "";

  let placementNote = "";
  let placementTone: "muted" | "warn" = "muted";
  if (open) {
    if (recData?.pinned_local) {
      const pinText = !recData.pinned_reason || recData.pinned_reason === "require_hub"
        ? t("assistant-tasks.plan_machine_pinned_hub")
        : t("assistant-tasks.plan_machine_pinned_local", { reason: recData.pinned_reason });
      placementNote = [pinText, recData.auto_reason.trim()].filter(Boolean).join(" · ");
    } else if (autoMode) {
      if (recommend.status === "loading") {
        placementNote = t("assistant-tasks.plan_machine_checking");
      } else if (recData) {
        if (recData.auto_machine_id) {
          const autoRec = recData.recommendations.find((r) => r.machine_id === recData.auto_machine_id);
          const detail = recData.auto_reason.trim() || formatRecommendationSummary(autoRec);
          if (recData.hub_fallback) {
            placementTone = "warn";
            placementNote = detail || t("assistant-tasks.plan_machine_hub_fallback", { name: autoName });
          } else {
            placementNote = detail;
          }
        } else {
          placementTone = "warn";
          placementNote = t("assistant-tasks.plan_machine_no_match");
        }
      }
    }
  }

  // its launcher by the provider's display name, the startup ID in the chip's tooltip (#5029): the providers of the
  // assistant the chat belongs to, else the current one's
  const chatManager = useLinkManager();
  const chosen = useChosenManager();
  const launcherId = task.model ? undefined : task.launcher;
  // Plain Claude always uses its built-in title, so it doesn't need the hub's model configuration.
  const names = useProviderNames(chatManager ?? chosen ?? "", Boolean(launcherId && launcherId !== "claude"));
  const launcher = launcherId ? namedLauncher(launcherId, names) : null;
  const agentLabel = permission?.agent
    ? agentName(permission.agent)
    : task.model || [launcher && providerTitle(launcher), task.tier && t("assistant-tasks.preset", { tier: task.tier })].filter(Boolean).join(" · ") || t("assistant-tasks.default_model");
  const chips: { icon: IconName; text: string; title?: string }[] = [
    { icon: "machine", text: machine, title: placementNote || undefined },
    { icon: "folder", text: (permission?.workspace || task.cwd).split("/").filter(Boolean).at(-1) ?? task.cwd, title: permission?.workspace },
    // an explicit model wins over the preset's (resolved at the start, with the profile in use then); a launcher of its own
    // is said with it: a different one runs instead of the preset's. A resolved runtime host reads with the Agent.
    { icon: "agent", text: [agentLabel, runtime].filter(Boolean).join(" · "), title: permission?.model || (launcher && providerIdNote(launcher)) || undefined },
  ];
  const permissionMode = permission?.effective || permission?.requested || task.permission;
  return (
    <div data-plan-task-row className="flex flex-col gap-1.5">
      <div className="flex items-baseline gap-2 text-card-title font-semibold">
        {numbered && <span className={cx("flex size-[18px] shrink-0 items-center justify-center rounded-full bg-accent-tint", numberClass, "font-bold text-accent")}>{n}</span>}
        {task.title}
      </div>
      <div className="flex flex-wrap gap-1.5">
        {chips.map((c) => (
          <span key={c.icon} title={c.title} className="inline-flex h-6 items-center gap-1 rounded-full bg-field px-2 text-label text-ink-2">
            <Icon name={c.icon} size={12} />
            {c.text}
          </span>
        ))}
        <span data-plan-task-permission className={cx("inline-flex h-6 items-center rounded-full px-2 text-label", permission?.reason ? "bg-orange-tint text-orange" : task.readonly ? "bg-accent-tint text-accent" : "bg-field text-ink-2")}>
          {task.readonly ? t("assistant-tasks.readonly") : permission?.source === "native" ? t("assistant-tasks.plan_permission_native") : permissionMode ? agentApprovalModeTitle(permissionMode) : t("assistant-tasks.perm_default")}
        </span>
        {ultra && <UltracodeChip on={ultra.on} blocked={ultra.blocked} usesDefault={ultra.usesDefault} disabled={busy} onChange={onUltra} />}
      </div>
      {permission && <PlanTaskPermissionNote permission={permission} machine={machine} ownerConfirm={ownerConfirm} />}
      {placementNote && (
        <div
          data-testid="plan-task-placement"
          data-placement-tone={placementTone}
          className={cx("text-label [overflow-wrap:anywhere]", placementTone === "warn" ? "text-orange" : "text-ink-3")}
        >
          {placementNote}
        </div>
      )}
      {/* it is asked for where it can't run: say it starts without */}
      {ultra?.blocked && ultra.on && <div className="text-label text-orange">{t("ultracode.plan_blocked", { reason: ultra.blocked })}</div>}
      {task.why && <div className="text-label text-ink-2">{task.why}</div>}
      {(() => {
        const dispatchLine = planDispatchReason(task.dispatch);
        return dispatchLine ? <div data-testid="plan-task-dispatch" className="text-label text-ink-3">{dispatchLine}</div> : null;
      })()}
      {/* what the task will be held to, shown before "Start" confirms it (#3822) */}
      {task.brief && (
        <Suspense fallback={null}>
          <PlanBrief brief={task.brief} title={task.title} />
        </Suspense>
      )}
    </div>
  );
}
