// Scheduled-task fallback for conversation origins on hubs that send no `origin` (#25038, matching iOS
// `AssistantTaskChats` + `AutoConversations.source(of:tasks:)`). Modern hubs stamp `origin` on every row, so
// `needsTaskChatFallback` stays false: the reading, its cache and its refreshes (task-chat-fallback.ts) never load and
// no request goes out. A hub that leaves a listed conversation unmarked while online loads them on demand.
import { useEffect, useMemo, useSyncExternalStore } from "react";
import { credentialOwner, subscribeCredentialOwner } from "./api";
import { needsTaskChatFallback, type TaskChatFallback } from "./conversation-origin-reads";
import { useShownManager } from "./manager-choice";
import { onDemand } from "./on-demand";
import { useStore } from "./store";
import type { Session } from "./types";

const reading = onDemand(() => import("./task-chat-fallback"));
const noSubscribe = () => () => {};
const noChanges = () => 0;

/** Resolves the scheduled-task fallback for conversation origins when connected to a hub that omits `Session.origin`
 *  (#25038). Returns `undefined` when every listed conversation already carries a hub `origin` or when no scheduled
 *  task metadata has been loaded yet. */
export function useTaskChatFallback(
  conversations: readonly Pick<Session, "origin" | "session_id">[],
  main?: string,
  background?: string,
): TaskChatFallback | undefined {
  const needed = needsTaskChatFallback(conversations, main, background);
  const loaded = reading.useModule(needed);
  const fallback = needed ? loaded : undefined;
  const conn = useStore((s) => s.conn);
  const manager = useShownManager();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  useSyncExternalStore(fallback?.subscribe ?? noSubscribe, fallback?.changes ?? noChanges, fallback?.changes ?? noChanges);
  const sig = useMemo(() => fallback?.unmarkedSignature(conversations, main, background) ?? "", [fallback, conversations, main, background]);
  useEffect(() => (fallback && conn === "online" ? fallback.activate(owner, manager, sig) : undefined), [fallback, conn, owner, manager, sig]);
  return fallback?.result(owner, manager, main);
}
