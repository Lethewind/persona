// Eligibility and lightweight drag-and-drop bus for moving Lark-originated conversations
// between Persona chats and the Agents sidebar section (#37843).
import { useSyncExternalStore } from "react";
import { isBackgroundSupervisor } from "./background-supervisor";
import { isAside } from "./conversation-origin-reads";
import type { AssistantInfo, Session } from "./types";

export type ConversationPlacementTarget = "chats" | "agents";

export const CONVERSATION_PLACEMENT_DRAG_MIME = "application/x-persona-conversation-placement";

export interface ConversationPlacementDragPayload {
  sid: string;
  mid: string;
  from: ConversationPlacementTarget;
  title?: string;
}

/** Whether `s` originated from Lark/Feishu (`lark_agent`, or `channel` with `larkx` / `feishu`). */
export function isLarkOriginatedConversation(
  s: Pick<Session, "origin" | "origin_ref"> | null | undefined,
): boolean {
  if (!s) return false;
  const origin = s.origin?.trim() ?? "";
  if (origin === "lark_agent") return true;
  if (origin === "channel") {
    const ref = s.origin_ref?.trim() ?? "";
    return ref === "larkx" || ref === "feishu";
  }
  return false;
}

/** Whether an assistant conversation row is currently placed in the Agents sidebar section. */
export function isMovedToAgents(s: Pick<Session, "assistant" | "listed_in_agents"> | null | undefined): boolean {
  return Boolean(s?.assistant && s.listed_in_agents);
}

/** Whether `s` can be moved from Persona chats into the Agents sidebar section. */
export function canMoveConversationToAgents(
  s: Session | null | undefined,
  assistant: Pick<AssistantInfo, "main" | "background_supervisor" | "leaders"> | null | undefined,
  readOnly = false,
): boolean {
  if (!s || readOnly) return false;
  if (!s.assistant || s.listed_in_agents || s.archived || s.deleted || s.space || s.guest || s.agent_introduced || s.is_subagent || isAside(s)) {
    return false;
  }
  if (assistant) {
    if (s.session_id === assistant.main || isBackgroundSupervisor(assistant, s.session_id)) return false;
    if (assistant.leaders?.includes(s.session_id)) return false;
  }
  return isLarkOriginatedConversation(s);
}

let activeDrag: ConversationPlacementDragPayload | null = null;
const dragListeners = new Set<() => void>();

function notifyDrag() {
  dragListeners.forEach((fn) => fn());
}

if (typeof window !== "undefined") {
  const clear = () => {
    if (activeDrag !== null) {
      activeDrag = null;
      notifyDrag();
    }
  };
  window.addEventListener("dragend", clear, true);
  window.addEventListener("drop", clear, true);
}

export function startPlacementDrag(payload: ConversationPlacementDragPayload, dt?: DataTransfer | null) {
  activeDrag = payload;
  notifyDrag();
  if (!dt) return;
  try {
    dt.setData(CONVERSATION_PLACEMENT_DRAG_MIME, JSON.stringify(payload));
    dt.effectAllowed = "move";
  } catch {
    // Ignore DataTransfer restrictions in synthetic/headless environments.
  }
}

export function endPlacementDrag() {
  if (activeDrag === null) return;
  activeDrag = null;
  notifyDrag();
}

export function getActivePlacementDrag(): ConversationPlacementDragPayload | null {
  return activeDrag;
}

export function useActivePlacementDrag(): ConversationPlacementDragPayload | null {
  return useSyncExternalStore(
    (cb) => {
      dragListeners.add(cb);
      return () => { dragListeners.delete(cb); };
    },
    getActivePlacementDrag,
    getActivePlacementDrag,
  );
}

export function readPlacementDrag(dt?: DataTransfer | null): ConversationPlacementDragPayload | null {
  if (dt) {
    try {
      const raw = dt.getData(CONVERSATION_PLACEMENT_DRAG_MIME);
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<ConversationPlacementDragPayload>;
        if (parsed && typeof parsed.sid === "string" && parsed.sid && (parsed.from === "chats" || parsed.from === "agents")) {
          return {
            sid: parsed.sid,
            mid: typeof parsed.mid === "string" ? parsed.mid : "",
            from: parsed.from,
            title: typeof parsed.title === "string" ? parsed.title : undefined,
          };
        }
      }
    } catch {
      // Fall through to in-memory activeDrag.
    }
  }
  return activeDrag;
}
