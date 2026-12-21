// Default folder fallback and unified Start-button blocker resolution for Web New Agent (#21299).
// Kept in a dedicated module imported only by lazy views/NewAgent.tsx so it stays off the first screen.
import { isCodexChatFolder } from "./desktop-start";
import { orderRecentFolders, type RecentFolder } from "./folder-picker";
import type { Session } from "./types";
import { directoryKey } from "./workspace-directory";

export type StartBlockerCode =
  | "machine_missing"
  | "machine_offline"
  | "loading_models"
  | "account_required"
  | "preset_unavailable"
  | "preset_needs_models"
  | "preset_catalog_failed"
  | "execution_blocked"
  | "orchestrator_invalid"
  | "workspace_changed"
  | "loading_folders"
  | "resolving_folder"
  | "folder_missing"
  | "folder_invalid"
  | "document_changed"
  | "document_unsupported"
  | "prompt_required";

export type AdvancedBlockerField = "folder" | "workspace" | "worktree";
export type StartBlockerTone = "muted" | "info" | "error";

export interface StartBlocker {
  code: StartBlockerCode;
  /** Translation key in the `newagent` namespace. */
  key: string;
  tone: StartBlockerTone;
  /** Field inside Advanced options responsible for this blocker, if any. */
  advancedField?: AdvancedBlockerField;
  /** True while an async request is settling (avoid flashing Advanced options open). */
  transient?: boolean;
}

export interface StartBlockerInput {
  hasPickedMachine: boolean;
  targetOnline: boolean;
  loadingModels: boolean;
  accountRequired?: boolean;
  presetUnavailable: boolean;
  presetNeedsModels: boolean;
  presetCatalogFailed: boolean;
  execBlocked: boolean;
  startOrchProblem: boolean;
  workspaceCurrent: boolean;
  desktopScratch: boolean;
  cwd: string;
  directoryBlocked: boolean;
  waitingForDefaultFolder: boolean;
  resolvingFolder: boolean;
  documentBlocked: boolean;
  documentContextCurrent: boolean;
  needsFirst: boolean;
  hasPrompt: boolean;
  hasProjectDocument: boolean;
}

/** Returns the trimmed path when it is a valid absolute directory (POSIX, Windows drive, or UNC), else "". */
export function validAbsoluteFolder(path: string | undefined): string {
  const trimmed = path?.trim() ?? "";
  return trimmed && directoryKey(trimmed) !== null ? trimmed : "";
}

/** Whether a candidate folder is usable as an automatic project default (absolute and not a Codex scratch dir). */
export function usableProjectFolder(path: string | undefined): string {
  const valid = validAbsoluteFolder(path);
  // A cache may be reclaimed between starts. An explicit selection remains valid.
  const canonical = directoryKey(valid);
  if (!canonical || canonical.split("/").includes(".cache")) return "";
  return !isCodexChatFolder(valid) ? valid : "";
}

/** Picks the best default folder from node-reported recent directories (primary project folders ahead of worktrees). */
export function recentDirFolder(recent: readonly RecentFolder[] | undefined): string {
  for (const item of orderRecentFolders(recent)) {
    const valid = usableProjectFolder(item.path);
    if (valid) return valid;
  }
  return "";
}

function sessionTimestamp(session: Session): number {
  const raw = session.updated_at || session.state_since || session.started_at || "";
  if (!raw) return 0;
  const parsed = Date.parse(raw);
  return Number.isFinite(parsed) ? parsed : 0;
}

/** Picks the most recently used non-assistant project folder for `machineId` from client session history. */
export function recentSessionFolder(sessions: readonly Session[], machineId: string): string {
  if (!machineId || !sessions.length) return "";
  const candidates = sessions
    .map((session, index) => ({ session, index }))
    .filter(({ session }) => session && session.machine_id === machineId && !session.assistant && !session.deleted && !session.archived && Boolean(usableProjectFolder(session.cwd)))
    .sort((a, b) => {
      const diff = sessionTimestamp(b.session) - sessionTimestamp(a.session);
      return diff !== 0 ? diff : a.index - b.index;
    })
    .map(({ session }) => ({ path: session.cwd.trim(), name: "" }));
  return recentDirFolder(candidates);
}

/** True while a user-entered tilde path (`~` or `~/...`) is still debouncing or awaiting its `/dirs` response. */
export function isResolvingTildeFolder(trimmedCwd: string, followingPath: string | undefined, loadingDirs: boolean): boolean {
  if (trimmedCwd !== "~" && !trimmedCwd.startsWith("~/")) return false;
  return loadingDirs || followingPath !== trimmedCwd;
}

/**
 * Resolves the first condition blocking New Agent's Start action, in user-facing priority order.
 * Returns `null` if and only if Start is enabled.
 */
export function firstStartBlocker(input: StartBlockerInput): StartBlocker | null {
  if (!input.targetOnline) {
    return input.hasPickedMachine
      ? { code: "machine_offline", key: "newagent.start_blocked_machine_offline", tone: "info" }
      : { code: "machine_missing", key: "newagent.start_blocked_machine_missing", tone: "info" };
  }
  if (input.loadingModels) {
    return { code: "loading_models", key: "newagent.start_blocked_loading_models", tone: "muted", transient: true };
  }
  if (input.accountRequired) return { code: "account_required", key: "agy-profiles.choose", tone: "info" };
  if (input.presetUnavailable) {
    return { code: "preset_unavailable", key: "newagent.start_blocked_preset_unavailable", tone: "error" };
  }
  if (input.presetNeedsModels) {
    return { code: "preset_needs_models", key: "newagent.start_blocked_preset_loading", tone: "muted", transient: true };
  }
  if (input.presetCatalogFailed) {
    return { code: "preset_catalog_failed", key: "newagent.start_blocked_preset_failed", tone: "error" };
  }
  if (input.execBlocked) {
    return { code: "execution_blocked", key: "newagent.start_blocked_execution", tone: "error" };
  }
  if (input.startOrchProblem) {
    return { code: "orchestrator_invalid", key: "newagent.start_blocked_orchestrator", tone: "error" };
  }
  if (!input.workspaceCurrent) {
    return { code: "workspace_changed", key: "newagent.start_blocked_workspace", tone: "error", advancedField: "workspace" };
  }
  const trimmedCwd = input.cwd.trim();
  if (input.directoryBlocked || !(trimmedCwd || input.desktopScratch)) {
    if (!trimmedCwd) {
      if (input.waitingForDefaultFolder) {
        return { code: "loading_folders", key: "newagent.start_blocked_loading_folders", tone: "muted", transient: true };
      }
      return { code: "folder_missing", key: "newagent.start_blocked_folder_missing", tone: "info", advancedField: "folder" };
    }
    if (input.resolvingFolder) {
      return { code: "resolving_folder", key: "newagent.start_blocked_resolving_folder", tone: "muted", advancedField: "folder", transient: true };
    }
    return { code: "folder_invalid", key: "newagent.folder_absolute_required", tone: "error", advancedField: "folder" };
  }
  if (input.documentBlocked) {
    return input.documentContextCurrent
      ? { code: "document_unsupported", key: "newagent.start_blocked_document_unsupported", tone: "error" }
      : { code: "document_changed", key: "newagent.start_blocked_document_changed", tone: "error" };
  }
  if (input.needsFirst && !input.hasPrompt && !input.hasProjectDocument) {
    return { code: "prompt_required", key: "newagent.start_blocked_prompt_required", tone: "info" };
  }
  return null;
}

/** A refused launch must remain editable even with restricted browser storage. */
export function forgetMissingFolder(machine: string, path: string): void {
  const key = `new.cwd.${machine}`;
  try {
    if (localStorage.getItem(key) === path) localStorage.removeItem(key);
  } catch {
    // The next open can validate the remembered path again.
  }
}
