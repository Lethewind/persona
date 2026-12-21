import { useMemo, useSyncExternalStore } from "react";
import { afterFirstMessages, isMainFirstScreenPending } from "../lib/first-screen-gate";
import { onDemand } from "../lib/on-demand";

export const pendingWork = onDemand(async () => {
  if (isMainFirstScreenPending()) await afterFirstMessages();
  return import("./pending-work-source");
});
const unloaded = { sessions: [], loaded: false, error: false, retry: () => {} };
const empty = () => unloaded;
const idle = { get: empty, subscribe: () => empty };

/** Subscribe only for a work sidebar or a missing Overview wait. */
export function usePendingWorkSessions(manager: string | undefined, enabled = true) {
  const module = pendingWork.useModule(enabled);
  const source = useMemo(() => enabled && module ? module.pendingFor(manager) : idle, [manager, enabled, module]);
  return useSyncExternalStore(source.subscribe, source.get, empty);
}
