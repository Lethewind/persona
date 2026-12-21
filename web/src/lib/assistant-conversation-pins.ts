// Server-backed ordinary conversation pins (#31269): what the sidebar reads on its first render (pin ids,
// resolution in hub order, subtree deduplication). Eligibility checks and the Manager-scoped optimistic
// mutations load with the conversation menus (assistant-conversation-pin-actions.ts).
import { filterOrdinaryPins, normalizeConversationPins } from "./assistant-snapshot";
import { availableConversation } from "./conversation-deleted";
import { isAside } from "./conversation-origin-reads";
import type { DirectionFiledSession } from "./direction-tree";
import type { AssistantInfo, ConversationPin, Session } from "./types";

/** Parses and deduplicates server-owned `pinned_conversations` references. */
export function parseConversationPins(raw: unknown): ConversationPin[] {
  return normalizeConversationPins(raw) ?? [];
}

/** Whether the current Hub + Manager supports orthogonal conversation pins and directions (#32533). */
export function conversationPinsOrthogonal(
  assistant: Pick<AssistantInfo, "conversation_pins_orthogonal"> | null | undefined,
): boolean {
  return assistant?.conversation_pins_orthogonal === true;
}

/** Ordered pinned conversation IDs (excluding main, background supervisor, and in legacy mode active directions). */
export function conversationPinIds(
  assistant: Pick<AssistantInfo, "pinned_conversations" | "main" | "background_supervisor" | "leaders" | "conversation_pins_orthogonal"> | null | undefined,
): string[] {
  if (!assistant?.pinned_conversations?.length) return [];
  const filtered = filterOrdinaryPins(assistant.pinned_conversations, assistant) ?? [];
  return filtered.map((pin) => pin.conversation_id);
}

/** Whether `sessionId` is currently a pinned conversation in `assistant`. */
export function isConversationPinned(
  assistant: Pick<AssistantInfo, "pinned_conversations" | "main" | "background_supervisor" | "leaders" | "conversation_pins_orthogonal"> | null | undefined,
  sessionId: string | undefined,
): boolean {
  if (!sessionId) return false;
  return conversationPinIds(assistant).includes(sessionId);
}

/**
 * Resolves visible unarchived pinned conversations in hub order, before Recent filters or caps.
 * Never includes main, background supervisor, archived, deleted, or aside chats; also excludes active directions
 * in legacy mode (`orthogonal !== true`), while allowing pinned direction lead conversations in orthogonal mode.
 */
export function resolveSidebarPinnedConversations({
  pins,
  main,
  backgroundSupervisor,
  leaders,
  conversations,
  orthogonal = false,
}: {
  pins: readonly ConversationPin[] | undefined;
  main?: string;
  backgroundSupervisor?: string;
  leaders: readonly string[];
  conversations: readonly Session[];
  orthogonal?: boolean;
}): Session[] {
  if (!pins?.length) return [];
  const excluded = new Set<string>(orthogonal ? [] : leaders);
  if (main) excluded.add(main);
  if (backgroundSupervisor) excluded.add(backgroundSupervisor);

  const byId = new Map<string, Session[]>();
  for (const c of conversations) {
    if (c.archived || !availableConversation(c) || isAside(c) || c.space) continue;
    const list = byId.get(c.session_id) ?? [];
    list.push(c);
    byId.set(c.session_id, list);
  }

  const seen = new Set<string>();
  const out: Session[] = [];
  for (const pin of pins) {
    const id = pin.conversation_id?.trim();
    if (!id || seen.has(id) || excluded.has(id)) continue;
    seen.add(id);
    const candidates = byId.get(id);
    if (!candidates?.length) continue;
    const matched = (pin.machine_id && candidates.find((c) => c.machine_id === pin.machine_id || c.execution_machine_id === pin.machine_id))
      ?? candidates[0];
    if (matched) out.push(matched);
  }
  return out;
}

/**
 * Checks whether a filed session row in an expanded direction/conversation tree duplicates a conversation
 * already displayed in the top-level Pinned section of this sidebar container.
 * Matches canonical logical conversation identity + machine scope so unrelated Agents on other machines
 * with the same bare session_id are never suppressed, and never relies solely on `filed.assistant`.
 */
export function matchesDisplayedPinnedConversation(
  filed: Pick<DirectionFiledSession, "machine_id" | "session_id" | "assistant">,
  displayedPins: readonly Session[],
  assistantMachineId?: string,
): boolean {
  if (!displayedPins.length) return false;
  for (const pin of displayedPins) {
    if (pin.session_id !== filed.session_id) continue;
    if (!filed.machine_id) return true;
    if (filed.machine_id === pin.machine_id) return true;
    if (pin.execution_machine_id && filed.machine_id === pin.execution_machine_id) return true;
    if (filed.assistant === true && assistantMachineId && filed.machine_id === assistantMachineId) return true;
  }
  return false;
}
