import { pendingWork } from "./sidebar-pending-sessions";

export type { SidebarPendingRow } from "./pending-work-source";

// Both sidebar layouts memoize the result by the sessions array. The hook replaces its
// placeholder array when the module loads, even if the first page is still in flight.
export const sidebarPending: typeof import("./pending-work-source").sidebarPending =
  (...args) => pendingWork.now()?.sidebarPending(...args) ?? [];
