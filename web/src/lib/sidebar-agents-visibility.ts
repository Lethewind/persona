import { useMemo, useSyncExternalStore } from "react";
import { useActivePlacementDrag } from "./conversation-placement";
import { useAgentsSidebar } from "./looks";
import type { ProjectedSidebarAgents } from "./sidebar-agents-placement";

type SidebarAgentsPlacementLike = Pick<ProjectedSidebarAgents, "showSection" | "explicitPinned" | "showAdd">;

const K = "sidebar.agents.always_show";
const L = new Set<() => void>();
const sub = (l: () => void) => {
  L.add(l);
  const w = typeof window === "undefined" ? null : window;
  w?.addEventListener("storage", l);
  return () => { L.delete(l); w?.removeEventListener("storage", l); };
};
export const getAlwaysShowSidebarAgents = (): boolean => { try { return localStorage.getItem(K) === "1"; } catch { return false; } };
export function setAlwaysShowSidebarAgents(on: boolean): void {
  try { on ? localStorage.setItem(K, "1") : localStorage.removeItem(K); } catch {}
  L.forEach((l) => l());
}
export const useAlwaysShowSidebarAgents = () => useSyncExternalStore(sub, getAlwaysShowSidebarAgents, () => false);

export function useEffectiveSidebarAgentsPlacement<T extends SidebarAgentsPlacementLike>(p: T, gateAdd = false): T {
  const always = useAlwaysShowSidebarAgents();
  const agentsOnly = useAgentsSidebar();
  const drag = useActivePlacementDrag();
  const shown = p.showSection && (
    always || Boolean(p.explicitPinned) || agentsOnly || drag?.from === "chats"
  );
  return useMemo(() => (shown === p.showSection ? p : { ...p, showSection: shown, ...(gateAdd ? { showAdd: false } : {}) }), [p, shown, gateAdd]);
}
