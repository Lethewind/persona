// What only the pages that change workspaces use of lib/workspace-catalog.ts: a workspace's key and target, and the
// catalog's refresh after an acknowledged change. lib/workspace-catalog.ts keeps the catalog the sidebar reads.

import { catalogFor, workspaceCatalogOwner } from "./workspace-catalog";
import type { HostWorkspace, WorkspaceTarget } from "./workspace-catalog";
import { directoryKey } from "./workspace-directory";

export function workspaceKey(w: Pick<HostWorkspace, "machine_id" | "source" | "source_id" | "cwd">, owner: string, manager: string): string {
  const identity = [owner, manager, w.machine_id, w.source, w.source_id];
  // A desktop project or saved environment can contain several roots under one source-local id.
  if (["codex_app", "claude_desktop"].includes(w.source)) identity.push(directoryKey(w.cwd) ?? w.cwd);
  return JSON.stringify(identity);
}

export function workspaceTarget(w: HostWorkspace, owner: string, manager: string): WorkspaceTarget {
  return { owner, manager, machineId: w.machine_id, host: w.source, workspaceId: w.source_id, cwd: w.cwd, label: w.title || w.branch || w.cwd };
}

/** Refresh after an acknowledged mutation. Returning to a hidden page always refreshes before resuming polling. */
export function refreshWorkspaceCatalog(): Promise<void> {
  return catalogFor(workspaceCatalogOwner()).refresh(true);
}
