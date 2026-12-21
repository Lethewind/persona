// Lazy-loaded mutation helper for moving Lark-originated conversations between Persona chats and Agents (#37843).
import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { api, enc, errorText } from "./api";
import type { ConversationPlacementTarget } from "./conversation-placement";
import { currentHeaders, ownerHeaders } from "./manager-choice";
import { runtimeAgents, supportsPagedAgents } from "./runtime-list";
import { getState, patchConversationPlacement, refresh, refreshAssistant } from "./store";
import type { Session } from "./types";

export interface ConversationPlacementReceipt {
  conversation_id: string;
  placement: ConversationPlacementTarget;
  listed_in_agents: boolean;
  changed: boolean;
}

export async function moveConversationPlacement(
  session: Pick<Session, "session_id" | "machine_id" | "manager" | "listed_in_agents">,
  target: ConversationPlacementTarget,
  onNotice?: (message: string, tone: "ok" | "error") => void,
): Promise<boolean> {
  const notify = onNotice ?? toast;
  const listed = target === "agents";
  const st = getState();
  const prevListed = Boolean(session.listed_in_agents);
  const machineId = session.machine_id || st.assistant?.machine_id || "";
  const prevPins = st.assistant?.pinned_conversations;
  const prevPinIndex = listed && prevPins ? prevPins.findIndex((p) => p.conversation_id === session.session_id) : -1;
  const restorePin = prevPinIndex >= 0 && prevPins?.[prevPinIndex]
    ? { pin: prevPins[prevPinIndex]!, index: prevPinIndex }
    : undefined;
  patchConversationPlacement(machineId, session.session_id, listed);
  try {
    const manager = session.manager || st.assistant?.manager;
    const receipt = await api<ConversationPlacementReceipt>(
      `/assistant/conversations/${enc(session.session_id)}/placement`,
      {
        method: "PUT",
        json: { placement: target },
        headers: ownerHeaders(manager) ?? currentHeaders(),
        skipManagerSelection: true,
      },
    );
    patchConversationPlacement(machineId, session.session_id, receipt.listed_in_agents);
    void refreshAssistant().catch(() => {});
    void refresh().catch(() => {});
    if (supportsPagedAgents(getState().features)) runtimeAgents.invalidate();
    notify(
      t(receipt.listed_in_agents ? "sidebar.moved_to_agents" : "sidebar.moved_to_persona_chats"),
      "ok",
    );
    return true;
  } catch (err) {
    patchConversationPlacement(machineId, session.session_id, prevListed, restorePin);
    notify(
      t(
        listed ? "sidebar.move_to_agents_failed" : "sidebar.move_to_persona_chats_failed",
        { error: errorText(err) },
      ),
      "error",
    );
    return false;
  }
}
