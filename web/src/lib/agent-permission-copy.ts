import { t } from "../i18n";
import { modeTitle } from "./session-actions";

export const CODING_AGENT_PERMISSION_ANCHOR = "coding-agent-permission";
export const ROLE_PERMISSIONS_ANCHOR = "coding-agent-role-permissions";

export function codingAgentPermissionHref(manager?: string, anchor = CODING_AGENT_PERMISSION_ANCHOR): string {
  const query = new URLSearchParams({ tab: "safety" });
  if (manager) query.set("manager", manager);
  return "/settings?" + query.toString() + "#" + anchor;
}

export function agentApprovalModeTitle(mode: string): string {
  return mode === "default" ? t("settings-agent-permissions.mode_ask") : modeTitle(mode);
}
