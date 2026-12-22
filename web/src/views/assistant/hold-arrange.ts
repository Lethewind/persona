// Press and hold a conversation row, then drag it to another place in its list (hold-arrange-trigger.ts arms it).
// Held still for HOLD_MS the row lifts (faded, the pointer a closed hand); a line on the row under the pointer shows
// where it lands, above that row when it moves up and below when it moves down, as the saved order will put it. The
// release saves the whole order through the hub's one writer (lib/conversation-order-save.ts), so it follows on every
// device; Escape or a release outside the list puts it back. A press that moves before the hold is an ordinary click
// or drag, and the click that ends a move never opens the row. With the sidebar's groups (#25940) a row can also land on
// a group's capsule (`data-arrange-group-head`: into that group, "" is Recent's heading: out of every group), or among
// another group's rows (`data-arrange-group` around them): it moves into that group there, through `onGroup`.
import "./hold-arrange.css";
import { errorText } from "../../lib/api";
import { conversationOrderAfterMove } from "../../lib/conversation-order-edit";
import { saveConversationOrder } from "../../lib/conversation-order-save";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { toast } from "../../ui/atoms";
import { t } from "../../i18n";
import { canMoveConversationToAgents } from "../../lib/conversation-placement";

/** How long the pointer stays down and still before the row lifts; how far it may wander meanwhile. */
export const HOLD_MS = 300;
const SLOP = 5;

/** What a row dropped into another group does: the sidebar moves the chat (lib/conversation-groups-save.ts). */
export type GroupDrop = (group: string) => void;

const TARGET = "[data-arrange-row], [data-arrange-group-head]";
const AGENTS_DROP = "[data-sidebar-agents-dropzone]";
const groupAround = (el: HTMLElement) => el.closest<HTMLElement>("[data-arrange-group]")?.dataset.arrangeGroup;

export function armHold(list: HTMLElement, row: HTMLElement, down: PointerEvent, rows: () => readonly Session[], onGroup?: GroupDrop) {
  const id = row.dataset.arrangeRow;
  if (!id) return;
  const from = groupAround(row) ?? "";
  let lifted = false;
  let cancelled = false;
  let over: HTMLElement | null = null;
  let overAgents: HTMLElement | null = null;
  const capture = { capture: true } as const;
  const markAgents = (next: HTMLElement | null) => {
    if (overAgents === next) return;
    if (overAgents) delete overAgents.dataset.placementOver;
    overAgents = next;
    if (overAgents) overAgents.dataset.placementOver = "true";
  };
  const mark = (next: HTMLElement | null) => {
    if (over === next) return;
    if (over) delete over.dataset.arrangeOver;
    over = next;
    if (!over) return;
    if (over.dataset.arrangeGroupHead !== undefined) {
      over.dataset.arrangeOver = "into";
      return;
    }
    // the side the saved order will put it on (conversationOrderAfterMove), which a group's rows drawn above Recent's
    // need: the drawn order is not the list's there
    const ids = rows().map((c) => c.session_id);
    over.dataset.arrangeOver = ids.indexOf(id) < ids.indexOf(over.dataset.arrangeRow ?? "") ? "after" : "before";
  };
  const settle = () => {
    delete row.dataset.arrangeLifted;
    mark(null);
    markAgents(null);
    delete document.documentElement.dataset.arranging;
  };
  const lift = () => {
    lifted = true;
    document.getSelection()?.removeAllRanges();
    row.dataset.arrangeLifted = "";
    document.documentElement.dataset.arranging = "";
  };
  const timer = window.setTimeout(lift, HOLD_MS);
  const end = () => {
    window.clearTimeout(timer);
    window.removeEventListener("pointermove", move, capture);
    window.removeEventListener("pointerup", up, capture);
    window.removeEventListener("pointercancel", cancel, capture);
    window.removeEventListener("keydown", key, capture);
    window.removeEventListener("dragstart", noDrag, capture);
    settle();
  };
  const eligibleForAgents = () => {
    const st = getState();
    const session = rows().find((c) => c.session_id === id);
    return canMoveConversationToAgents(session, st.assistant, st.readOnlySession) ? session : undefined;
  };
  function move(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    if (!lifted) {
      if (Math.hypot(e.clientX - down.clientX, e.clientY - down.clientY) > SLOP) end();
      return;
    }
    e.preventDefault();
    if (cancelled) return;
    const hit = document.elementFromPoint(e.clientX, e.clientY);
    const agentsZone = hit?.closest<HTMLElement>(AGENTS_DROP) ?? null;
    if (agentsZone && eligibleForAgents()) {
      mark(null);
      markAgents(agentsZone);
      return;
    }
    markAgents(null);
    const target = hit?.closest<HTMLElement>(TARGET);
    const head = target?.dataset.arrangeGroupHead;
    // a capsule is a target only for a group it is not in already, and only when the sidebar moves chats between groups
    const usable = target && target !== row && list.contains(target) && (head === undefined || (onGroup && head !== from));
    mark(usable ? target : null);
  }
  function up(e: PointerEvent) {
    if (e.pointerId !== down.pointerId) return;
    const landedAgents = lifted && !cancelled && overAgents && overAgents.isConnected ? overAgents : null;
    const landed = lifted && !cancelled && over && list.contains(over) ? over : null;
    const to = landed?.dataset.arrangeRow;
    const into = landed ? (landed.dataset.arrangeGroupHead ?? groupAround(landed) ?? "") : undefined;
    if (lifted) swallowClick();
    end();
    // A sidebar update can move the source out of its group or make it temporary while the pointer is held.
    const held = id!;
    if (landedAgents) {
      const session = eligibleForAgents();
      if (session) {
        void import("../../lib/conversation-placement-save").then((m) => m.moveConversationPlacement(session, "agents"));
      }
      return;
    }
    if (!landed || !row.isConnected || !list.contains(row) || row.dataset.arrangeRow !== held) return;
    if ((groupAround(row) ?? "") !== from) return;
    // Crossing groups is one conditional operation, never a second unconditional chat-order write.
    if (into !== undefined && into !== from) return onGroup?.(into);
    if (to && to !== held) void moveConversation(rows(), held, to);
  }
  function cancel(e: PointerEvent) {
    if (e.pointerId === down.pointerId) end();
  }
  // Escape puts the row back; the release still to come is then no click either
  function key(e: KeyboardEvent) {
    if (e.key !== "Escape" || !lifted) return;
    e.preventDefault();
    e.stopPropagation();
    cancelled = true;
    settle();
  }
  // a row is a link: while held, the browser's own drag of it never starts
  function noDrag(e: DragEvent) {
    e.preventDefault();
  }
  window.addEventListener("pointermove", move, capture);
  window.addEventListener("pointerup", up, capture);
  window.addEventListener("pointercancel", cancel, capture);
  window.addEventListener("keydown", key, capture);
  window.addEventListener("dragstart", noDrag, capture);
}

/** The click that follows the release of a moved row: it would open the row. */
function swallowClick() {
  const stop = (e: MouseEvent) => {
    e.preventDefault();
    e.stopPropagation();
  };
  window.addEventListener("click", stop, { capture: true, once: true });
  window.setTimeout(() => window.removeEventListener("click", stop, { capture: true }), 0);
}

async function moveConversation(rows: readonly Session[], from: string, to: string) {
  try {
    await saveConversationOrder(conversationOrderAfterMove(rows, getState().assistant?.conversation_order, from, to));
  } catch (error) {
    toast(t("conversation-order.order_save_failed", { error: errorText(error) }), "error");
  }
}
