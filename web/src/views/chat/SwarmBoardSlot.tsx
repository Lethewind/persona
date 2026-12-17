// Ultra-light first-screen gate for the Live Swarm Board header/inline trigger.
// Keeps all Swarm Board code, CSS, and non-startup i18n keys completely off FIRST_SCREEN_BUDGET and IDLE_TIER_BUDGET.
import { createContext, lazy, memo, Suspense } from "react";
import type { Session } from "../../lib/types";

const SwarmBoardBar = lazy(() => import("./SwarmBoardBar").then((m) => ({ default: m.SwarmBoardBar })));

const AGY_PATTERN = /agy|antigravity/i;

/** Marks an embedded ChatView whose outer panel header already mounts SwarmBoardSlot, avoiding duplicate probes. */
export const SwarmHeaderOwnerContext = createContext(false);

export interface SwarmBoardSlotProps {
  mid: string;
  sid: string;
  assistant?: boolean;
  manager?: string;
  session?: Session;
  agentHint?: string;
  working?: boolean;
  variant?: "header" | "inline";
  dense?: boolean;
}

export const SwarmBoardSlot = memo(function SwarmBoardSlot({
  mid,
  sid,
  assistant,
  manager,
  session,
  agentHint,
  working,
  variant = "header",
  dense,
}: SwarmBoardSlotProps) {
  const eligible = Boolean(
    assistant
    || session?.assistant
    || session?.source_kind === "runtime"
    || AGY_PATTERN.test(session?.agent ?? "")
    || AGY_PATTERN.test(session?.launcher ?? "")
    || AGY_PATTERN.test(session?.agent_label ?? "")
    || AGY_PATTERN.test(agentHint ?? "")
    || AGY_PATTERN.test(sid),
  );
  if (!eligible || !sid || (!assistant && !mid)) return null;
  return (
    <Suspense fallback={null}>
      <SwarmBoardBar
        key={`${assistant ? "a" : "s"}:${mid}/${sid}`}
        mid={mid}
        sid={sid}
        assistant={Boolean(assistant)}
        manager={manager}
        working={working}
        variant={variant}
        dense={dense}
      />
    </Suspense>
  );
});
