// The multi-role stage pipeline (Labs: collaboration_roles): one durable document per to-do, served by the manager.
// Only loaded when the Labs switch is on; a default install makes no request.
import { api } from "./api";
import { MANAGER_HEADER } from "./manager-choice";
import { apiTaskTwin } from "./task-twin";
import type { RolePipelineSeatState, RolePipelineStageKind, RolePipelineState } from "./task-core-wire";
export type { RolePipelineSeatState, RolePipelineStageKind, RolePipelineState };

export type RoleStageKind = RolePipelineStageKind;

export interface RoleStageContract {
  commit?: boolean;
  artifact?: boolean;
  verdict?: boolean;
  summary?: boolean;
}

export interface RolePersonalAgent {
  account_id: string;
  session_key?: string;
  name: string;
  background?: boolean;
}

export interface RolePipelineVerifySeat {
  role: string;
  state: RolePipelineSeatState;
  session_id?: string;
  machine_id?: string;
  head?: string;
  summary?: string;
  findings?: string[];
  started_at?: string;
}

export interface RolePipelineStage {
  personal_agent?: RolePersonalAgent;
  id: string;
  kind: RoleStageKind;
  role: string;
  runtime?: string;
  model?: string;
  launcher?: string;
  worktree?: boolean;
  readonly?: boolean;
  prompt?: string;
  contract: RoleStageContract;
  /** Optional read-only parallel verification seats (2-4 unique @roles) on a review or verify stage. */
  parallel_roles?: string[];
  /** Persisted per-seat state while the stage runs its verification group. */
  verify_seats?: RolePipelineVerifySeat[];
}

export interface RolePipelineAttempt {
  stage_index: number;
  role: string;
  kind: string;
  round: number;
  head?: string;
  artifact_ref?: string;
  verdict?: string;
  summary?: string;
  findings?: string[];
  rework_to_stage?: number;
  accepted: boolean;
  reason?: string;
  at: string;
}

export interface RolePipelineRework {
  from_stage: number;
  to_stage: number;
  round: number;
  findings: string[];
  head?: string;
  artifact_ref?: string;
  summary?: string;
  at: string;
}

export interface RolePipelineHotSwap {
  stage_index: number;
  from_role: string;
  to_role: string;
  runtime?: string;
  model?: string;
  launcher?: string;
  reason?: string;
  handoff_sent: boolean;
  at: string;
}

export interface RolePipeline {
  personal_turn?: { id: string; session_key?: string; waiting?: boolean };
  todo_id: string;
  title?: string;
  stages: RolePipelineStage[];
  max_rework_rounds: number;
  state: RolePipelineState;
  current: number;
  rework_rounds: number;
  attempts?: RolePipelineAttempt[];
  reworks?: RolePipelineRework[];
  hot_swaps?: RolePipelineHotSwap[];
  stage_heads?: string[];
  /** Terminal sessions recorded by the manager. They may be absent on older pipelines. */
  stage_sessions?: { stage_index: number; machine_id: string; session_id: string }[];
  created_at: string;
  updated_at: string;
  revision?: number;
}

export interface RolePipelineResponse {
  pipeline?: RolePipeline;
}

export interface CollaborationRole {
  role: string;
  name: string;
  purpose: string;
  avoid?: string;
  kind: RoleStageKind;
  capability: RoleStageKind;
  default_kind: RoleStageKind;
  /** The live role's real launcher, runtime, channel, model and effort, projected from /model-roles. */
  launcher?: string;
  runtime: string;
  channel?: string;
  model?: string;
  effort?: string;
  delegation_mode?: string;
  readonly: boolean;
  worktree: boolean;
  default_contract: RoleStageContract;
  pipeline_kind?: RoleStageKind;
  pipeline_worktree?: boolean;
  pipeline_contract?: RoleStageContract;
  custom?: boolean;
}

export interface RolePipelinePlanSpec {
  enabled: boolean;
  stages?: RolePipelineStage[];
  max_rework_rounds?: number;
}

const headers = (manager?: string) => (manager ? { [MANAGER_HEADER]: manager } : undefined);

/** A local pipeline change (start, hot swap, cancel) tells every rail of the same task to refresh at once, so the
 *  standalone Agent page and its TaskPanel never disagree for a poll interval. */
export const ROLE_PIPELINE_CHANGED_EVENT = "persona:role-pipeline-changed";

export function announceRolePipelineChange(todoId: string) {
  if (typeof window !== "undefined") window.dispatchEvent(new CustomEvent(ROLE_PIPELINE_CHANGED_EVENT, { detail: { todoId } }));
}

/** The to-do's pipeline, or null when it has none (404). */
export async function readRolePipeline(todoId: string, manager?: string, signal?: AbortSignal): Promise<RolePipeline | null> {
  try {
    const res = await apiTaskTwin<RolePipelineResponse>(`/tasks/${encodeURIComponent(todoId)}/pipeline`, `/todos/${encodeURIComponent(todoId)}/pipeline`, { headers: headers(manager), signal });
    return res.pipeline ?? null;
  } catch (e) {
    if ((e as { status?: number }).status === 404) return null;
    throw e;
  }
}

export async function startRolePipeline(todoId: string, manager: string | undefined, stages: RolePipelineStage[], maxReworkRounds: number): Promise<RolePipeline> {
  const res = await apiTaskTwin<RolePipelineResponse>(`/tasks/${encodeURIComponent(todoId)}/pipeline`, `/todos/${encodeURIComponent(todoId)}/pipeline`, {
    method: "POST", headers: headers(manager), json: { stages, max_rework_rounds: maxReworkRounds },
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export async function hotSwapRole(todoId: string, manager: string | undefined, role: string, reason?: string): Promise<RolePipeline> {
  const res = await apiTaskTwin<RolePipelineResponse>(`/tasks/${encodeURIComponent(todoId)}/pipeline/hot-swap`, `/todos/${encodeURIComponent(todoId)}/pipeline/hot-swap`, {
    method: "POST", headers: headers(manager), json: { role, reason },
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export async function cancelRolePipeline(todoId: string, manager?: string): Promise<RolePipeline> {
  const res = await apiTaskTwin<RolePipelineResponse>(`/tasks/${encodeURIComponent(todoId)}/pipeline/cancel`, `/todos/${encodeURIComponent(todoId)}/pipeline/cancel`, {
    method: "POST", headers: headers(manager), json: {},
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

/** The pipeline's read-only role projection: the live /model-roles worker roles. */
export async function readCollaborationRoles(manager?: string, signal?: AbortSignal): Promise<CollaborationRole[]> {
  const res = await api<{ roles: CollaborationRole[] }>("/assistant/collaboration-roles", { headers: headers(manager), signal });
  return res.roles ?? [];
}

export async function readRoleAgents(manager?: string, signal?: AbortSignal): Promise<RolePersonalAgent[]> {
  const res = await api<{ personal_agents?: RolePersonalAgent[] }>("/assistant/collaboration-roles?personal_agents=1", { headers: headers(manager), signal });
  return res.personal_agents ?? [];
}

export async function dispatchRoleAgent(todoId: string, manager: string | undefined, revision: number): Promise<RolePipeline> {
  const res = await apiTaskTwin<RolePipelineResponse>(`/tasks/${encodeURIComponent(todoId)}/pipeline/dispatch`, `/todos/${encodeURIComponent(todoId)}/pipeline/dispatch`, {
    method: "POST", headers: headers(manager), json: { expected_revision: revision },
  });
  if (!res.pipeline) throw new Error("no pipeline");
  return res.pipeline;
}

export function shortHead(head?: string): string {
  if (!head) return "";
  return head.slice(0, 10);
}

/** A task status (lib/todos.ts TodoStatus) that says its Agent stopped without a stage receipt: cut off by an error
 *  (Interrupted), held by a usage limit, or never started (Didn't start). */
export type RolePipelineStop = "interrupted" | "usage_limit" | "failed";

/** The task's own status, when it says the current stage's Agent stopped while the pipeline is still active (ready,
 *  running or rework). The document moves only on receipts, cancel and rework, and nothing is inferred from an Agent
 *  stopping, so a stage whose Agent stopped on an error still reads `running` there (#33033). The pipeline's surfaces then
 *  say the task's status instead, so they never contradict its row and header. Undefined otherwise: a pipeline that waits
 *  for review, passed, needs the user or ended keeps its own word, and so does one whose task works, waits or asks. */
export function rolePipelineStop(state: RolePipelineState | undefined, taskStatus: string | undefined): RolePipelineStop | undefined {
  if (state !== "ready" && state !== "running" && state !== "rework") return undefined;
  return taskStatus === "interrupted" || taskStatus === "usage_limit" || taskStatus === "failed" ? taskStatus : undefined;
}
