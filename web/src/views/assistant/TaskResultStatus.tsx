import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { useFeed } from "../../lib/feed";
import { sendResultKey, sendTaskResult } from "../../lib/feed-actions";
import type { Todo } from "../../lib/todos";
import { Button, toast } from "../../ui/atoms";

export function TaskResultStatus({ todo }: { todo: Todo }) {
  const busy = useFeed((s) => !!s.busy[sendResultKey(todo)]);
  const report = todo.result_report;
  if (!report) return null;
  const state = busy ? "sending" : report.state;
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
      <span role="status" className="min-w-0 break-words text-label text-ink-2">
        {(state === "waiting" || state === "retryable") && report.reason ? report.reason : t(`assistant-tasks.result_${state}`)}
      </span>
      {!busy && report.can_send && (
        <Button size="sm" className="[@media(pointer:coarse)]:min-h-11" onClick={() => {
          void sendTaskResult(todo).catch((error: unknown) => {
            toast(t(error instanceof ApiError && error.status === 409 ? "assistant-tasks.result_changed" : "assistant-tasks.result_retryable"), "error");
          });
        }}>
          {state === "retryable" ? t("assistant-tasks.retry") : t("assistant-tasks.send_result_now")}
        </Button>
      )}
    </div>
  );
}
