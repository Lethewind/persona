import type { PlanTask, PlanTaskEdit, TaskPlan } from "./feed";

export const PLAN_PERMISSIONS = ["default", "acceptEdits", "plan", "auto", "bypassPermissions"] as const;

/** Explicit wire sentinel that clears an assigned computer back to automatic placement in plan edits. */
export const AUTO_MACHINE = "auto" as const;

/** Whether a computer value represents automatic placement (empty or the explicit "auto" sentinel). */
export function isAutoMachineValue(machine?: string): boolean {
  const trimmed = (machine ?? "").trim().toLowerCase();
  return trimmed === "" || trimmed === AUTO_MACHINE;
}

/** A plan's tasks as "Edit" starts them. An empty permission keeps the configured default.
 *  `ultracode`: the card's own choice per task, where it has one; else the assistant's. */
export function planEditsOf(plan: TaskPlan, ultracode?: readonly boolean[]): PlanTaskEdit[] {
  return plan.tasks.map((t, i) => ({
    title: t.title,
    machine: isAutoMachineValue(t.machine) ? "" : t.machine.trim(),
    cwd: t.cwd,
    model: t.model ?? "",
    permission: t.permission ?? "",
    prompt: t.prompt,
    ultracode: ultracode?.[i] ?? t.ultracode === true,
    ...(t.workspace !== undefined ? { workspace: t.workspace } : {}),
    ...(t.role_pipeline !== undefined ? { role_pipeline: t.role_pipeline } : {}),
  }));
}

/** Whether "Edit" changed anything since it opened with `before` (closing it then asks before throwing the changes away). */
export function planEditsChanged(before: PlanTaskEdit[], edits: PlanTaskEdit[]): boolean {
  return edits.some((e, i) => (Object.keys(e) as (keyof PlanTaskEdit)[]).some((k) => JSON.stringify(e[k] ?? "") !== JSON.stringify(before[i]?.[k] ?? "")));
}

/** Whether a computer can't start an agent with ultracode (lib/ultracode machineStartBlocked); a task chosen with it
 *  there starts without. */
export type UltracodeBlocked = (machine: string) => boolean;

/** A task's ultracode as Start sends it (#12): the choice, off on a computer that can't; undefined when that is the
 *  assistant's own (left out, the hub keeps it). */
function ultracodeToSend(planned: PlanTask | undefined, on: boolean, machine: string, blocked: UltracodeBlocked): boolean | undefined {
  const sent = on && !blocked(machine);
  return sent === (planned?.ultracode === true) ? undefined : sent;
}

/** What "Start" sends from "Edit": the edited tasks, leaving out an inherited permission
 *  and an ultracode the same as the assistant's. Clearing an explicitly assigned computer back to automatic
 *  placement sends the explicit `"auto"` sentinel so the hub clears it instead of preserving the prior machine. */
export function planEditsToSend(plan: TaskPlan, edits: PlanTaskEdit[], blocked: UltracodeBlocked = () => false): Partial<PlanTask>[] {
  return edits.map((e, i) => {
    const originalMachine = (plan.tasks[i]?.machine ?? "").trim();
    const editedMachine = (e.machine ?? "").trim();
    const wantsAuto = isAutoMachineValue(editedMachine);
    const machine = wantsAuto
      ? (originalMachine && !isAutoMachineValue(originalMachine)) || editedMachine.toLowerCase() === AUTO_MACHINE
        ? AUTO_MACHINE
        : ""
      : editedMachine;
    const out: Partial<PlanTask> = {
      ...e,
      machine,
      ultracode: ultracodeToSend(plan.tasks[i], e.ultracode, wantsAuto ? "" : machine, blocked),
    };
    if (!e.permission) delete out.permission;
    if (out.ultracode === undefined) delete out.ultracode;
    if (JSON.stringify(e.role_pipeline ?? null) === JSON.stringify(plan.tasks[i]?.role_pipeline ?? null)) {
      delete out.role_pipeline;
    }
    return out;
  });
}

/** What the card's own "Start" sends (#12): `ultracode` for each task whose choice, as sent, differs from the
 *  assistant's and nothing for the rest; undefined when nothing differs, so it starts the plan as it is. */
export function planUltracodeToSend(plan: TaskPlan, ultracode: readonly boolean[], blocked: UltracodeBlocked = () => false): Partial<PlanTask>[] | undefined {
  const edits = plan.tasks.map((t, i): Partial<PlanTask> => {
    const sent = ultracodeToSend(t, ultracode[i], t.machine, blocked);
    return sent === undefined ? {} : { ultracode: sent };
  });
  return edits.some((e) => "ultracode" in e) ? edits : undefined;
}
