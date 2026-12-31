export interface ProjectedSidebarAgents {
  showSection: boolean;
  /** True when `core/navigation.sidebar-agents-section` was explicitly pinned via user override. */
  explicitPinned?: boolean;
  showCounts: boolean;
  showPinnedChip: boolean;
  showDisplay: boolean;
  showAdd: boolean;
  showArchives: boolean;
  showMarkAllSeen: boolean;
  showSnoozed: boolean;
  showHiddenSessions: boolean;
  showHistory: boolean;
  showTerminal: boolean;
}

export const DEFAULT_SIDEBAR_AGENTS: ProjectedSidebarAgents = {
  showSection: true,
  showCounts: true,
  showPinnedChip: false,
  showDisplay: true,
  showAdd: true,
  showArchives: true,
  showMarkAllSeen: true,
  showSnoozed: false,
  showHiddenSessions: false,
  showHistory: false,
  showTerminal: true,
};
