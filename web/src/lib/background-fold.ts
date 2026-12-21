import type { AssistantInfo, Session } from "./types";

/**
 * Whether a chat folds its background rounds (#4314, #6595, #36137): the main conversation and the leader
 * conversations (`AssistantInfo.leaders`, docs/assistant/unified-entry.md "Leader conversations") while folding is on.
 * When `placementFolded` is supplied from `core/message.background-activity`, it wins; when absent (older Hub),
 * `main_background_folded` is used (omitted means on). Other side conversations keep showing every round.
 */
export function foldsBackgroundRounds(
  sessionId: string,
  assistant: Pick<AssistantInfo, "main" | "leaders" | "main_background_folded"> | null | undefined,
  placementFolded?: boolean,
): boolean {
  if (!assistant) return false;
  const folded = placementFolded ?? (assistant.main_background_folded !== false);
  if (!folded) return false;
  if (assistant.main && sessionId === assistant.main) return true;
  return assistant.leaders?.includes(sessionId) ?? false;
}

/** A user question, failed turn, or blocked session still needs a visible final reply when routine relays are quiet. */
export function relayNeedsAttention(session?: Session): boolean {
  return !!session && Boolean(session.awaits_reply || session.turn_error_kind || session.status === "blocked" ||
    session.status === "interrupted" || session.work?.phase === "blocked");
}
