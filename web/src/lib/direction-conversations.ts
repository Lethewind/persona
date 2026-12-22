// The conversation rows and direction targets shared by the sidebar and Assistant composer.
import { availableConversation } from "./conversation-deleted";
import { isAside } from "./conversation-origin-reads";
import type { ExternalDirection } from "./direction-tree";
import { sameManager } from "./manager-choice";
import type { Session } from "./types";

export type SidebarDirectionEntry = {
  id: string;
  conversation?: Session;
  external?: ExternalDirection;
};

/**
 * Unarchived Persona conversations visible to the sidebar: combines the assistant snapshot with live
 * assistant rows on the same machine and manager while preserving object references from `listed` so
 * memoized sidebar rows do not re-render on unrelated pushes.
 */
export function sidebarConversations(
  listed: readonly Session[],
  live: readonly Session[],
  manager?: string,
): Session[] {
  const liveById = new Map<string, Session>();
  for (const s of live) {
    if (!s.assistant || s.space || !sameManager(s.manager, manager)) continue;
    liveById.set(s.session_id, s);
  }
  const out: Session[] = [];
  const seen = new Set<string>();
  for (const c of listed) {
    seen.add(c.session_id);
    // a side chat is only in its parent's Side sessions panel (lib/side-chat.ts);
    // a Lark conversation moved to Agents lives in the Agents section (#37843).
    if (!availableConversation(c) || isAside(c) || c.listed_in_agents) continue;
    const pushed = liveById.get(c.session_id);
    if (pushed) {
      if (!availableConversation(pushed) || pushed.archived === true || pushed.listed_in_agents) continue;
      out.push(c.archived ? { ...c, ...pushed, archived: false } : c);
    } else if (!c.archived) {
      out.push(c);
    }
  }
  for (const s of liveById.values()) {
    if (seen.has(s.session_id) || !availableConversation(s) || s.archived === true || isAside(s) || s.listed_in_agents) continue;
    out.push(s);
  }
  return out;
}

/**
 * Resolves every unarchived pinned direction in hub leader order without truncation: excludes the main
 * chat and built-in background supervisor, prefers a real unarchived conversation, and falls back only
 * to explicitly external directions (never fabricating rows for archived or removed leaders).
 */
export function resolveSidebarDirections({
  leaders,
  main,
  backgroundSupervisor,
  conversations,
  externalOf,
}: {
  leaders: readonly string[];
  main?: string;
  backgroundSupervisor?: string;
  conversations: readonly Session[];
  externalOf: (id: string) => ExternalDirection | undefined;
}): SidebarDirectionEntry[] {
  const byId = new Map<string, Session>();
  for (const c of conversations) {
    if (!c.archived && availableConversation(c) && !byId.has(c.session_id)) byId.set(c.session_id, c);
  }
  const seen = new Set<string>();
  const out: SidebarDirectionEntry[] = [];
  for (const id of leaders) {
    if (!id || seen.has(id) || id === main || (backgroundSupervisor && id === backgroundSupervisor)) continue;
    seen.add(id);
    const conversation = byId.get(id);
    if (conversation) {
      out.push({ id, conversation });
      continue;
    }
    const external = externalOf(id);
    if (external) out.push({ id, external });
  }
  return out;
}
