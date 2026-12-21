import { useEffect, useEffectEvent, useRef } from "react";
import { t } from "../../i18n";
import { useStore } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

// A chat whose first page the hub refused because its computer is being updated (node_updating, #35788). Nothing
// failed, so it is not ItemsLoadErrorNotice's error but a status with a neutral mark. ChatView loads it only when it
// shows (its lazy import waits for the rest of the strings), so neither its code nor its words are on the first screen.

type Props = { mid: string; retrying?: boolean; onRetry: () => void };

/** Pinned above the chat scroller in place of ItemsLoadErrorNotice, with the same Retry; `hint`: the middle of an empty
 *  chat meanwhile, in place of ItemsLoadErrorHint. One default export, so ChatView's lazy import stays one short line. */
export default function ItemsUpdatingNotice({ hint = false, ...props }: Props & { hint?: boolean }) {
  return hint ? <UpdatingHint {...props} /> : <UpdatingNotice {...props} />;
}

function UpdatingNotice({ mid, retrying = false, onRetry }: Props) {
  useRetryWhenUpdated(mid, onRetry);
  return (
    <div
      role="status"
      data-testid="chat-items-load-error"
      data-error-kind="updating"
      className="flex shrink-0 items-start gap-2 border-b border-line bg-inset px-4 py-2 text-xs text-ink-2"
    >
      <span aria-hidden className="mt-0.5 inline-flex shrink-0 text-ink-3">
        <Icon name="clock" size={14} />
      </span>
      <div className="min-w-0 flex-1 leading-snug">
        <div className="font-medium text-ink">{t("chat-itemsupdatingnotice.title")}</div>
        <div className="mt-0.5 break-words text-ink-2">{t("chat-itemsupdatingnotice.detail")}</div>
      </div>
      <Button size="sm" tone="secondary" icon="retry" busy={retrying} testId="chat-items-retry" onClick={onRetry}>
        {t(retrying ? "chat-chatview.items_retrying" : "chat-chatview.retry")}
      </Button>
    </div>
  );
}

/** The messages are still there. */
function UpdatingHint({ retrying = false, onRetry }: Props) {
  return (
    <div data-testid="chat-items-load-hint" className="flex flex-col items-center gap-3 px-6 py-16 text-center">
      <p className="max-w-[32rem] text-meta leading-relaxed text-ink-3">{t("chat-itemsupdatingnotice.hint")}</p>
      <Button size="sm" tone="secondary" icon="retry" busy={retrying} testId="chat-items-retry-inline" onClick={onRetry}>
        {t(retrying ? "chat-chatview.items_retrying" : "chat-chatview.retry")}
      </Button>
    </div>
  );
}

/** Reads the chat again, once, when the machine list stops showing its computer's update (`deploying` /
 *  `deploy_phase`) while this notice shows: the same refresh a person's Retry does. Nothing else retries until a read
 *  works (the page's own tries are bounded), which is why the notice asks for a Retry after the update. */
function useRetryWhenUpdated(mid: string, retry: () => void): void {
  const updating = useStore((s) => {
    const m = s.machines.find((x) => x.id === mid);
    return Boolean(m?.deploying || m?.deploy_phase);
  });
  const was = useRef(updating);
  const onEnded = useEffectEvent(retry);
  useEffect(() => {
    const ended = was.current && !updating;
    was.current = updating;
    if (ended) onEnded();
  }, [updating]);
}
