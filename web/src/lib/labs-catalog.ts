import type { AssistantInfo } from "./types";

export const COLLABORATION_WORKSPACE_LABS_ID = "collaboration_workspace";
export const ASSISTANT_LABS = ["timeline_highlights", "agents_highlights", COLLABORATION_WORKSPACE_LABS_ID] as const;
export const UI_LABS = [
  "focused_directions", "task_detail_tabs", "rpg_role_icons", "main_context_menu",
  "todo_detail_layout", "verify_drawer", "review_report", "sidebar_keep_place", "code_projects",
  "sidebar_derived_click_popover",
] as const;
// The Health trial is shown inside Labs without a startup badge.
export type UILabId = (typeof UI_LABS)[number] | "health_main_chat";

export const uiLabStorageKey = (id: UILabId) => `persona.labs.${id}`;
export function localUILabChoice(id: UILabId): boolean | null {
  try {
    const raw = localStorage.getItem(uiLabStorageKey(id));
    return raw === "1" ? true : raw === "0" ? false : null;
  } catch { return null; }
}

/** What the manager's feature channel decides for a feature it lists (docs/architecture/feature-channels.md); undefined
 *  from a manager without channels. Only a lab with no choice of its own falls back to it. */
export const channelChoice = (assistant: Pick<AssistantInfo, "features"> | null | undefined, id: string) =>
  assistant?.features?.find((f) => f.id === id)?.effective;

export const TERMINAL_LABS_ID = "terminal";
export const TERMINAL_LOCAL_OUTPUT_LABS_ID = "terminal-local-output";
export const LABS_CATALOG = [...ASSISTANT_LABS, ...UI_LABS, TERMINAL_LABS_ID, TERMINAL_LOCAL_OUTPUT_LABS_ID] as const;
export type LabId = (typeof LABS_CATALOG)[number];
export type LabSettings = Pick<AssistantInfo, "timeline_highlights" | "collaboration_roles" | "agents_highlights" | UILabId>
  & Partial<Pick<AssistantInfo, "workspace_checkpoint_rewind" | "worktree_build_cache">>;
export interface TerminalLabsSettings {
  webgl: boolean;
  localOutput: boolean;
}

function isAvailable(id: LabId, settings: LabSettings): boolean {
  if (id === COLLABORATION_WORKSPACE_LABS_ID) {
    return typeof settings.collaboration_roles === "boolean"
      || typeof settings.workspace_checkpoint_rewind === "boolean"
      || typeof settings.worktree_build_cache === "boolean";
  }
  return id === TERMINAL_LABS_ID || id === TERMINAL_LOCAL_OUTPUT_LABS_ID || settings[id] !== undefined;
}

export function visibleLabs(settings: LabSettings): LabId[] {
  return LABS_CATALOG.filter((id) => isAvailable(id, settings));
}

export function unseenLabs(settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[] = []): LabId[] {
  return LABS_CATALOG.filter((id) => isUnseenLab(id, settings, terminal, seen, pending));
}

export function isUnseenLab(id: LabId, settings: LabSettings, terminal: TerminalLabsSettings, seen: readonly string[], pending: readonly string[]): boolean {
  if (!isAvailable(id, settings) || seen.includes(id) || pending.includes(id)) return false;
  if (id === TERMINAL_LABS_ID) return !terminal.webgl;
  if (id === TERMINAL_LOCAL_OUTPUT_LABS_ID) return !terminal.localOutput;
  if (id === COLLABORATION_WORKSPACE_LABS_ID) {
    return settings.collaboration_roles !== true
      && settings.workspace_checkpoint_rewind !== true
      && settings.worktree_build_cache !== true;
  }
  const value = settings[id];
  return value !== true && !(value === null && UI_LABS.some((lab) => lab === id && localUILabChoice(lab)));
}
