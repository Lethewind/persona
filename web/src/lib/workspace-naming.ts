import { api, enc } from "./api";
import { apiTaskTwin } from "./task-twin";
import { repositoryRequestOptions, type RepositoryLayout, type RepositoryRequestContext, type RequestedRef, type TaskRepositoryPreparationSnapshot } from "./task-repositories";

/** Wave 0 S3 task-workspace module twin for a task's workspace rules/naming routes (#34745). */
const taskWorkspaceRulesPath = (todoId: string) => `/modules/task-workspace/tasks/${enc(todoId)}/workspace-rules`;
const taskWorkspacePreviewPath = (todoId: string) => `/modules/task-workspace/tasks/${enc(todoId)}/workspace-naming/preview`;

export const WORKSPACE_NAMING_VERSION = "workspace-naming/v1";
export const RULE_FIELDS = ["base_directory", "task_directory_template", "branch_template"] as const;
export type RuleField = typeof RULE_FIELDS[number];
export type WorkspaceRules = Partial<Record<RuleField, string>>;
export type WorkspaceRulesPatch = Record<RuleField, string | null>;
export type WorkspaceNamingSettings = {
  manager?: string; machine_id?: string; workspace_naming_version?: string;
  workspace_rules?: WorkspaceRules; effective_workspace_rules?: WorkspaceRules; system_defaults?: WorkspaceRules;
};
export type WorkspaceRulesRecord = { todo_id: string; revision: number; workspace_rules: WorkspaceRules };
export type NamingDiagnostic = { code: string; field: string; repo_id?: string; severity: "error" | "warning" };
export type WorkspaceNamingPlan = {
  version: string; digest: string; base_path: string; root_path: string; task_slug: string;
  node: { home: string; persona_home?: string; path_flavor?: string };
  source: { manager: string; todo_id: string; title: string; machine_id: string; planned_at: string; timezone: string;
    rules: WorkspaceRules; rule_sources?: Record<RuleField, string>; layout: RepositoryLayout; repository_snapshot: TaskRepositoryPreparationSnapshot };
  repositories: Array<{ repo_id: string; requested_ref: RequestedRef; relative_path: string; absolute_path: string; task_branch: string }>;
};
export type WorkspaceNamingPreview = {
  status: "complete" | "incomplete" | "invalid"; sample: boolean; plan?: WorkspaceNamingPlan; diagnostics: NamingDiagnostic[];
  system_defaults?: WorkspaceRules;
  branch_sources?: Array<{ repo_id: string; kind: string; branch?: string }>;
};
export function rulesPatch(rules: WorkspaceRules): WorkspaceRulesPatch {
  return Object.fromEntries(RULE_FIELDS.map((key) => [key, rules[key] ?? null])) as WorkspaceRulesPatch;
}
export function sameRules(a: WorkspaceRules, b: WorkspaceRules): boolean { return RULE_FIELDS.every((key) => a[key] === b[key]); }
export async function loadWorkspaceRules(context: RepositoryRequestContext, todoId: string) {
  const record = await apiTaskTwin<WorkspaceRulesRecord>(taskWorkspaceRulesPath(todoId), `/todos/${enc(todoId)}/workspace-rules`, repositoryRequestOptions(context));
  if (record.todo_id !== todoId || !Number.isSafeInteger(record.revision) || record.revision < 0) throw new Error("Unconfirmed workspace rules");
  return record;
}
export async function saveWorkspaceRules(context: RepositoryRequestContext, todoId: string | undefined, revision: number, rules: WorkspaceRules) {
  // The task-scoped module twin shares the legacy handler/wire; the manager-wide /assistant settings stay on /assistant.
  if (!todoId) {
    const result = await api<WorkspaceRulesRecord & WorkspaceNamingSettings>("/assistant", {
      ...repositoryRequestOptions(context), method: "PUT", json: { workspace_rules: rulesPatch(rules) },
    });
    if (!sameRules(result.workspace_rules ?? {}, rules) || result.manager !== context.manager || result.workspace_naming_version !== WORKSPACE_NAMING_VERSION) throw new Error("Unconfirmed workspace rules");
    return result;
  }
  const result = await apiTaskTwin<WorkspaceRulesRecord & WorkspaceNamingSettings>(
    taskWorkspaceRulesPath(todoId),
    `/todos/${enc(todoId)}/workspace-rules`,
    { ...repositoryRequestOptions(context), method: "PUT", json: { workspace_rules: rulesPatch(rules), expected_revision: revision } },
  );
  if (!sameRules(result.workspace_rules ?? {}, rules) || result.todo_id !== todoId || result.revision !== revision + 1) throw new Error("Unconfirmed workspace rules");
  return result;
}
export async function previewWorkspaceNaming(context: RepositoryRequestContext, todoId: string | undefined, input: {
  machine_id: string; layout: RepositoryLayout; selected_repo_ids: string[]; workspace_rules: WorkspaceRulesPatch;
}) {
  // No task id: the manager-wide preview route is not part of Wave 0 S3 and stays on /assistant.
  if (!todoId) {
    const result = await api<WorkspaceNamingPreview>("/assistant/workspace-naming/preview", {
      ...repositoryRequestOptions(context), method: "POST", json: input,
    });
    if (!["complete", "incomplete", "invalid"].includes(result.status) || !Array.isArray(result.diagnostics)
      || result.plan && (result.plan.version !== WORKSPACE_NAMING_VERSION || result.plan.source.machine_id !== input.machine_id || result.plan.source.manager !== context.manager)
      || result.status === "complete" && !result.plan) throw new Error("Unconfirmed workspace preview");
    return result;
  }
  const result = await apiTaskTwin<WorkspaceNamingPreview>(
    taskWorkspacePreviewPath(todoId),
    `/todos/${enc(todoId)}/workspace-naming/preview`,
    { ...repositoryRequestOptions(context), method: "POST", json: input },
  );
  if (!["complete", "incomplete", "invalid"].includes(result.status) || !Array.isArray(result.diagnostics)
    || result.plan && (result.plan.version !== WORKSPACE_NAMING_VERSION || result.plan.source.machine_id !== input.machine_id || result.plan.source.manager !== context.manager || result.plan.source.todo_id !== todoId)
    || result.status === "complete" && !result.plan) throw new Error("Unconfirmed workspace preview");
  return result;
}
