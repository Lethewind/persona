// The conversation the page shows, for a side panel opened from it (docs/web/web.md "Side panels"). The conversation's
// own header tells it. A page without a conversation leaves the last one, so a panel beside it keeps what it shows.
import { useSyncExternalStore } from "react";
import type { UIConversation } from "./extension-wire";

let shown: UIConversation | null = null;
const listeners = new Set<() => void>();

const same = (a: UIConversation | null, b: UIConversation | null) =>
  a === b || (!!a && !!b && a.kind === b.kind && a.id === b.id && a.machine_id === b.machine_id);

/** `null`: the conversation shown is not one an extension is told about. */
export function setShownConversation(next: UIConversation | null) {
  if (same(shown, next)) return;
  shown = next;
  for (const listener of listeners) listener();
}

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
};
const read = () => shown;

export const useShownConversation = () => useSyncExternalStore(subscribe, read, read);
