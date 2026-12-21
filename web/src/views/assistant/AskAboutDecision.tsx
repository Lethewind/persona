import { useRef, useState } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText } from "../../lib/api";
import { cardAction } from "../../lib/card-actions";
import { conversationPage } from "../../lib/conversation-page";
import { addQuote } from "../../lib/drafts";
import { mainConversationMachine } from "../../lib/feed-cache";
import { setRoute } from "../../lib/feed";
import { whenComposer } from "../../lib/link-more";
import { ownerHeaders, sameManager, shownManager } from "../../lib/manager-choice";
import { adoptedConversation, adoptConversation } from "../../lib/outbox";
import { navigate } from "../../lib/router";
import { getState } from "../../lib/store";
import { askOptions, taskReviewDecisionAsk, type Todo, type TodoAsk } from "../../lib/todos";
import type { AssistantInfo } from "../../lib/types";
import { hasFinePointer } from "../../lib/viewport";
import { toast } from "../../ui/atoms";

/** The decision text quoted into a discussion composer: question, every option with its consequence, the
 *  recommendation and the standing instruction to keep the decision open. Shared by Ask in main chat and
 *  Ask in direction chat. */
export function decisionDiscussionText(ask: TodoAsk): string {
  const options = askOptions(ask);
  return [
    ask.question || ask.verdict,
    "",
    ...options.map(({ label, leads_to }) => leads_to ? `- ${label}: ${leads_to}` : `- ${label}`),
    "",
    t("assistant-brief.recommend", { option: ask.recommend || options[0]?.label }),
    "",
    t("assistant-decisionrow.ask_discussion_context"),
  ].join("\n");
}

/** "Ask in main chat" for a task decision (#14880): quotes the decision into the main conversation's composer and opens it.
 *  A hook, so the decision card puts it in its ⋯ menu (#23314); `available` is false for decisions it does not apply to. */
export function useAskAboutDecision({ todo, ask, disabled, onOpenChat }: { todo: Todo; ask?: TodoAsk; disabled: boolean; onOpenChat?: () => void }) {
  const [busy, setBusy] = useState(false);
  const opening = useRef(false);
  const open = async () => {
    if (!ask || disabled || opening.current) return;
    opening.current = true;
    setBusy(true);
    const owner = credentialOwner();
    try {
      const assistant = await api<AssistantInfo>("/assistant", { headers: ownerHeaders(todo.manager) });
      if (owner !== credentialOwner()) return;
      const sid = assistant.main;
      const mid = mainConversationMachine(assistant);
      if (sid ? !mid : !sameManager(todo.manager, shownManager())) throw new Error(t("chat-chatview.session_gone"));

      const key = sid ? `${mid}/${sid}` : "persona-new";
      addQuote(key, {
        task: { id: todo.id, title: todo.title.replace(/[\r\n]+/g, " ") },
        text: decisionDiscussionText(ask),
      });
      if (sid && mid) {
        adoptConversation(todo.manager, sid, mid);
        // The owner is switching the composer from an earlier task reply to a main-chat discussion.
        setRoute(sid, null);
        navigate(conversationPage(sid, mid, todo.manager));
      } else {
        navigate({ name: "persona" });
      }
      onOpenChat?.();
      if (hasFinePointer()) whenComposer(key, (composer) => requestAnimationFrame(() => composer.focus()));
    } catch (e) {
      if (owner === credentialOwner()) toast(t("assistant-decisionrow.ask_in_main_failed", { error: errorText(e) }), "error");
    } finally {
      opening.current = false;
      setBusy(false);
    }
  };

  return { available: Boolean(ask && askOptions(ask).length && taskReviewDecisionAsk(todo)), busy, run: () => void open() };
}

/** The direction conversation a decision's `ask_in_direction` card action names (the hub resolves it to a current
 *  leader conversation); undefined when the hub offers no such destination. */
export function directionAskTarget(ask?: TodoAsk): string {
  const target = cardAction(ask?.card, "ask_in_direction")?.target?.trim();
  return target || "";
}

/** "Ask in direction chat" for a direction-owned task decision: the same quote-and-stay-open behavior as
 *  {@link useAskAboutDecision}, but the quote goes into the direction leader conversation the hub names. The card
 *  keeps waiting; nothing is answered or sent. */
export function useAskAboutDirection({ todo, ask, disabled, onOpenChat }: { todo: Todo; ask?: TodoAsk; disabled: boolean; onOpenChat?: () => void }) {
  const [busy, setBusy] = useState(false);
  const opening = useRef(false);
  const open = async () => {
    const sid = directionAskTarget(ask);
    if (!ask || !sid || disabled || opening.current) return;
    opening.current = true;
    setBusy(true);
    const owner = credentialOwner();
    try {
      const assistant = await api<AssistantInfo>("/assistant", { headers: ownerHeaders(todo.manager) });
      if (owner !== credentialOwner()) return;
      // Resolve the leader conversation's computer exactly as PersonaAssistant.conversationHome does: the assistant's
      // own conversation row, a loaded session row, a hand-off this tab adopted, then the assistant machine.
      const rowMachine = assistant.conversations.find((c) => c.session_id === sid)?.machine_id?.trim();
      const knownMachine = Object.values(getState().sessions).flat().find((s) => s.session_id === sid)?.machine_id?.trim();
      const adoptedMachine = adoptedConversation(sid)?.machine?.trim();
      const mid = rowMachine || knownMachine || adoptedMachine || assistant.machine_id || mainConversationMachine(assistant);
      if (!mid) throw new Error(t("chat-chatview.session_gone"));

      adoptConversation(todo.manager, sid, mid);
      const key = `${mid}/${sid}`;
      addQuote(key, {
        task: { id: todo.id, title: todo.title.replace(/[\r\n]+/g, " ") },
        text: decisionDiscussionText(ask),
      });
      // The owner is switching the composer from an earlier task reply to the direction discussion.
      setRoute(sid, null);
      navigate(conversationPage(sid, mid, todo.manager));
      onOpenChat?.();
      if (hasFinePointer()) whenComposer(key, (composer) => requestAnimationFrame(() => composer.focus()));
    } catch (e) {
      if (owner === credentialOwner()) toast(t("assistant-decisionrow.ask_in_direction_failed", { error: errorText(e) }), "error");
    } finally {
      opening.current = false;
      setBusy(false);
    }
  };

  const target = directionAskTarget(ask);
  return { available: Boolean(target && ask && askOptions(ask).length && taskReviewDecisionAsk(todo)), busy, target, run: () => void open() };
}
