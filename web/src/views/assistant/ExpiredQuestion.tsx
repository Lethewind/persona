import { useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { acceptBrief } from "../../lib/feed";
import { recordedRefusal } from "../../lib/answer-taken";
import { openTask } from "../../lib/handoff";
import { refreshTodos } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import type { Interaction } from "../../lib/types";
import { Button, toast } from "../../ui/atoms";
import { QuestionCard } from "../chat/Interactions";

/** Reuse the original question form, but return answers through the to-do's late-decision path. */
export function ExpiredQuestion({
  todo, ask, rowKey, laterAction, onBusyChange,
}: {
  todo: Todo; ask: TodoAsk; rowKey?: string;
  /** The caller-owned Later control (its offer gate, busy state and persistence live in the caller). Rendered first in the shared action row; omitted when Later is not offered, leaving only Other. */
  laterAction?: ReactNode;
  /** Bridges the answer write's in-flight state so a caller-owned action stays disabled while the answer is being saved. */
  onBusyChange?: (busy: boolean) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [recorded, setRecorded] = useState(false);
  const setAnswerBusy = (next: boolean) => {
    setBusy(next);
    onBusyChange?.(next);
  };
  const ix: Interaction = {
    id: `${todo.id}:${ask.asked_at}`, manager: todo.manager, machine_id: "", session_id: "",
    kind: "question", tool_name: "ask_user", questions: ask.questions,
    created_at: ask.asked_at,
  };
  const answer = async (answers: Record<string, string>) => {
    setAnswerBusy(true);
    try {
      const result = await acceptBrief(todo.id, ask.asked_at, { answers });
      void refreshTodos();
      if (result === "handled") {
        toast(t("assistant-brief.handled"));
        return false;
      }
      setRecorded(true);
      return true;
    } catch (error) {
      if (recordedRefusal(error)) toast(t("assistant-brief.recorded_refused")); // kept; answering again sends it (#25289)
      else toast(t("assistant-decisionrow.failed", { error: errorText(error) }), "error");
      return false;
    } finally {
      setAnswerBusy(false);
    }
  };
  return <div data-needs-row={rowKey} data-expired-question className="flex min-w-0 flex-col gap-2">
    {recorded
      ? <p className="text-sm text-ink-2">{t("assistant-decisionrow.answer_recorded")}</p>
      : <QuestionCard ix={ix} canApprove onAnswer={answer} />}
    <div className="flex items-center gap-2">
      {laterAction}
      <Button className="min-h-11" disabled={busy} onClick={() => openTask(todo.id)}>{t("assistant-decisionrow.another")}</Button>
    </div>
  </div>;
}
