import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { ApiError, credentialOwner, enc, errorText, isTransient } from "../../lib/api";
import { reconcileTodoAnswerRow } from "../../lib/accept-brief";
import { answerTaken, recordedRefusal } from "../../lib/answer-taken";
import { preloadRoutedAnswer, sendRoutedAnswer } from "../../lib/feed";
import { useComposition } from "../../lib/ime";
import { apiOpTaskTwin } from "../../lib/ops";
import { taskOwnerHeaders } from "../../lib/task-twin";
import { getState, hubHas, refreshTodos } from "../../lib/store";
import type { TodoAskAnswered } from "../../lib/todo-view-wire";
import type { Todo, TodoAsk } from "../../lib/todos";
import { Button } from "../../ui/atoms";

export type ReplyTodo = Pick<Todo, "id" | "origin" | "manager" | "view"> & { title?: string };
export type ReplyTarget = { askId: string } | { conversation: string };

const RFC3339 = /^(\d{4})-(\d{2})-(\d{2})[Tt](\d{2}):(\d{2}):(\d{2})(?:\.(\d+))?(?:([Zz])|([+-])(\d{2}):(\d{2}))$/;
const MAX_REPLY_HEIGHT = 112;

function parseRFC3339(raw: string): { sec: number; frac: string } | undefined {
  const m = RFC3339.exec(raw);
  if (!m) return undefined;
  const year = Number(m[1]);
  const month = Number(m[2]);
  const day = Number(m[3]);
  const hour = Number(m[4]);
  const minute = Number(m[5]);
  const second = Number(m[6]);
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) return undefined;
  let offsetMin = 0;
  if (!m[8]) {
    const offH = Number(m[10]);
    const offM = Number(m[11]);
    if (offH > 23 || offM > 59) return undefined;
    offsetMin = (m[9] === "+" ? 1 : -1) * (offH * 60 + offM);
  }
  const utcMs = Date.UTC(year, month - 1, day, hour, minute, second);
  const check = new Date(utcMs);
  if (
    check.getUTCFullYear() !== year ||
    check.getUTCMonth() !== month - 1 ||
    check.getUTCDate() !== day
  ) {
    return undefined;
  }
  return { sec: utcMs / 1000 - offsetMin * 60, frac: (m[7] ?? "").replace(/0+$/, "") };
}

/** Compare two ask round timestamps by exact instant (preserving sub-millisecond precision). */
export function sameAskRound(a?: string, b?: string): boolean {
  if (!a || !b) return false;
  if (a === b) return true;
  const pa = parseRFC3339(a);
  const pb = parseRFC3339(b);
  if (!pa || !pb) return false;
  return pa.sec === pb.sec && pa.frac === pb.frac;
}

export function decisionReplyTarget(
  todo: ReplyTodo,
  ask: TodoAsk,
  supportsTodoAsks = hubHas(getState().features, "todo_asks"),
): ReplyTarget | undefined {
  const projected = todo.view?.asks?.find(
    (item) =>
      item.home === "todo" &&
      item.kind === "decision" &&
      Boolean(item.id) &&
      !item.id.startsWith("step:") &&
      sameAskRound(item.round, ask.asked_at),
  );
  if (projected) return { askId: projected.id };
  if (todo.origin) return { conversation: todo.origin };
  const askedAt = ask.asked_at?.trim();
  if (supportsTodoAsks && askedAt) return { askId: `todo:decision@${askedAt}` };
  return undefined;
}

/** What the reply says of an answer the hub took (#25289): on its way while recorded and not yet with the Agent, recorded
 *  for the supervisor when no Agent could take it, else recorded as the Agent's. */
function answerReceipt(taken: "accepted" | "recorded" | "pending"): string {
  if (taken === "pending") return t("assistant-brief.recorded_pending_delivery");
  return t(taken === "recorded" ? "assistant-brief.recorded_not_delivered" : "assistant-decisionrow.answer_recorded");
}

/** The inline custom-instruction composer shared by a decision row and the to-do's own card. */
export function DecisionReply({
  id,
  todo,
  ask,
  target,
  admission,
  disabled = false,
  onBusyChange,
  onUncertainChange,
  onActiveChange,
  onFocus,
  onAnswered,
  autoFocus = false,
  onClose,
}: {
  id: string;
  todo: ReplyTodo;
  ask: TodoAsk;
  target: ReplyTarget;
  admission?: { current: boolean };
  disabled?: boolean;
  onBusyChange?: (busy: boolean) => void;
  onUncertainChange?: (uncertain: boolean) => void;
  onActiveChange?: (active: boolean) => void;
  onFocus?: () => void;
  onAnswered?: () => void;
  /** Opened on request (#23364): the field takes the focus as it appears. */
  autoFocus?: boolean;
  /** Escape on an empty field puts it away again; absent where the field is always there. */
  onClose?: () => void;
}) {
  const ime = useComposition();
  const fieldRef = useRef<HTMLTextAreaElement>(null);
  const roundKey = `${todo.id}\u0000${ask.asked_at}`;
  const [scope, setScope] = useState<{ key: string; epoch: number }>(() => ({ key: roundKey, epoch: 1 }));
  const [draft, setDraft] = useState("");
  const [focused, setFocused] = useState(false);
  const [busy, setBusy] = useState(false);
  const [receipt, setReceipt] = useState("");
  const [error, setError] = useState("");
  const [uncertain, setUncertain] = useState(false);
  if (scope.key !== roundKey) {
    setScope({ key: roundKey, epoch: scope.epoch + 1 });
    setDraft("");
    setFocused(false);
    setBusy(false);
    setReceipt("");
    setError("");
    setUncertain(false);
  }
  const ownAdmission = useRef(false);
  const sending = admission ?? ownAdmission;
  const activeEpoch = useRef(0);
  const requestSeq = useRef(0);
  const ownedLock = useRef<{ epoch: number; seq: number; target: { current: boolean }; settled: boolean } | null>(null);
  const reportedUncertain = useRef(false);
  const text = draft.trim();
  const active = !receipt && (focused || draft.length > 0 || busy || Boolean(error) || uncertain);

  const onBusyChangeRef = useRef(onBusyChange);
  const onUncertainChangeRef = useRef(onUncertainChange);
  const onActiveChangeRef = useRef(onActiveChange);
  const onAnsweredRef = useRef(onAnswered);
  useLayoutEffect(() => {
    onBusyChangeRef.current = onBusyChange;
    onUncertainChangeRef.current = onUncertainChange;
    onActiveChangeRef.current = onActiveChange;
    onAnsweredRef.current = onAnswered;
  }, [onBusyChange, onUncertainChange, onActiveChange, onAnswered]);

  useLayoutEffect(() => {
    if (autoFocus) fieldRef.current?.focus();
  }, [autoFocus]);

  useLayoutEffect(() => {
    activeEpoch.current = scope.epoch;
    return () => {
      activeEpoch.current = 0;
      const held = ownedLock.current;
      if (held && held.epoch === scope.epoch) {
        ownedLock.current = null;
        held.target.current = false;
        onBusyChangeRef.current?.(false);
      }
      if (reportedUncertain.current) {
        reportedUncertain.current = false;
        onUncertainChangeRef.current?.(false);
      }
    };
  }, [scope.epoch]);

  useLayoutEffect(() => {
    onActiveChangeRef.current?.(active);
  }, [active]);
  useLayoutEffect(() => () => onActiveChangeRef.current?.(false), []);

  const routed = "conversation" in target;
  useEffect(() => {
    if (routed) void preloadRoutedAnswer();
  }, [routed]);

  // Keep the focused input inside the scroll viewport after releasing sticky positioning.
  useEffect(() => {
    if (!focused) return;
    fieldRef.current?.scrollIntoView?.({ block: "nearest" });
    const frame = requestAnimationFrame(() => {
      if (document.activeElement === fieldRef.current) {
        fieldRef.current?.scrollIntoView?.({ block: "nearest" });
      }
    });
    return () => cancelAnimationFrame(frame);
  }, [focused]);

  useLayoutEffect(() => {
    const el = fieldRef.current;
    if (!el) return;
    if (!draft) {
      el.style.height = "";
      return;
    }
    const border = Math.max(0, el.offsetHeight - el.clientHeight);
    if (ime.composing) {
      if (el.scrollHeight > el.clientHeight) {
        el.style.height = `${Math.min(el.scrollHeight + border, MAX_REPLY_HEIGHT)}px`;
      }
      return;
    }
    const holder = el.parentElement;
    const held = holder?.style.minHeight ?? "";
    const holderHeight = holder?.getBoundingClientRect().height ?? 0;
    if (holder && holderHeight > 0) holder.style.minHeight = `${holderHeight}px`;
    const top = el.scrollTop;
    el.style.height = "0px";
    const measured = el.scrollHeight;
    el.style.height = measured > 0 ? `${Math.min(measured + border, MAX_REPLY_HEIGHT)}px` : "";
    el.scrollTop = top;
    if (holder && holderHeight > 0) holder.style.minHeight = held;
  }, [draft, ime.composing, scope.epoch]);

  const send = async () => {
    const runEpoch = scope.epoch;
    if (!text || disabled || sending.current || receipt || uncertain || activeEpoch.current !== runEpoch) return;
    const runSeq = ++requestSeq.current;
    const lockTarget = sending;
    lockTarget.current = true;
    ownedLock.current = { epoch: runEpoch, seq: runSeq, target: lockTarget, settled: false };
    const isCurrent = () => activeEpoch.current === runEpoch && ownedLock.current?.seq === runSeq;
    setBusy(true);
    setError("");
    onBusyChangeRef.current?.(true);
    let settled = false;
    try {
      if ("askId" in target) {
        const owner = credentialOwner();
        const encodedTodo = enc(todo.id);
        // W2-S5b: canonical /tasks twin first with the strict pre-handler N-1 fallback to /todos. The op id and
        // owner selector are preserved across both attempts and gap retries (apiOpTaskTwin).
        const ownerHeaders = taskOwnerHeaders(encodedTodo, todo.manager);
        const result = await apiOpTaskTwin<TodoAskAnswered>(
          `/tasks/${encodedTodo}/asks/${enc(target.askId)}/answer`,
          `/todos/${encodedTodo}/asks/${enc(target.askId)}/answer`,
          {
            method: "POST",
            headers: ownerHeaders,
            json: { text },
            isAuthContextCurrent: () => credentialOwner() === owner && isCurrent(),
          },
        );
        if (!isCurrent()) return;
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        setReceipt(answerReceipt(answerTaken(result.delivered)));
        onAnsweredRef.current?.();
        void refreshTodos();
      } else {
        const delivered = await sendRoutedAnswer(target.conversation, text, { todoId: todo.id, askedAt: ask.asked_at, manager: todo.manager });
        if (!isCurrent()) return;
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        setReceipt(answerReceipt(answerTaken(delivered)));
        onAnsweredRef.current?.();
      }
    } catch (e) {
      if (!isCurrent()) return;
      if (recordedRefusal(e)) { // kept, refused before anything was typed: not a failed answer; sending again resends it
        setError(t("assistant-brief.recorded_refused"));
      } else if (e instanceof ApiError && (e.code === "ask_stale" || e.status === 409 && (!e.code || e.code === "conflict"))) {
        settled = true;
        if (ownedLock.current?.seq === runSeq) ownedLock.current.settled = true;
        const row = e.body?.todo as Todo | undefined;
        if (row) reconcileTodoAnswerRow(row, todo.id, todo.manager);
        setReceipt(t("assistant-brief.handled"));
        onAnsweredRef.current?.();
        void refreshTodos();
      } else if (e instanceof ApiError && e.code === "send_in_doubt") {
        setError(errorText(e));
        setUncertain(true);
        reportedUncertain.current = true;
        onUncertainChangeRef.current?.(true);
        void refreshTodos();
      } else if (isTransient(e)) {
        setError(t("assistant-decisionrow.reply_unconfirmed"));
        setUncertain(true);
        reportedUncertain.current = true;
        onUncertainChangeRef.current?.(true);
        void refreshTodos();
      } else {
        setError(t("assistant-decisionrow.failed", { error: errorText(e) }));
      }
    } finally {
      if (isCurrent()) {
        setBusy(false);
        if (!settled) {
          ownedLock.current = null;
          lockTarget.current = false;
          onBusyChangeRef.current?.(false);
        }
      }
    }
  };

  const ariaLabel = todo.title
    ? t("assistant-decisionrow.another_row", { title: todo.title })
    : t("assistant-decisionrow.reply_label");

  if (receipt) return <p id={id} role="status" data-decision-done className="text-label text-ink-2">{receipt}</p>;
  return (
    <form
      id={id}
      aria-label={ariaLabel}
      data-decision-reply
      className="flex min-w-0 flex-col pt-1"
      onSubmit={(e) => {
        e.preventDefault();
        void send();
      }}
    >
      <div className="flex min-w-0 items-end gap-1.5">
        <textarea
          ref={fieldRef}
          aria-label={ariaLabel}
          placeholder={t("assistant-decisionrow.reply_placeholder")}
          rows={1}
          enterKeyHint="send"
          value={draft}
          disabled={disabled}
          readOnly={busy || uncertain}
          onFocus={() => {
            setFocused(true);
            onFocus?.();
          }}
          onBlur={() => {
            ime.onBlur();
            setFocused(false);
          }}
          onChange={(e) => setDraft(e.target.value)}
          {...ime.handlers}
          onKeyDown={(e) => {
            if (ime.busy(e.nativeEvent)) return;
            if (e.key === "Escape") {
              e.preventDefault();
              e.stopPropagation();
              e.nativeEvent.stopPropagation();
              e.currentTarget.blur();
              // nothing typed: the field goes away again, as it was opened on request (#23364)
              if (!draft && onClose) onClose();
              return;
            }
            if (e.key === "Enter" && ((!e.shiftKey && !e.altKey) || e.metaKey || e.ctrlKey)) {
              e.preventDefault();
              void send();
            }
          }}
          className="min-h-8 max-h-28 min-w-0 flex-1 resize-none overflow-y-auto scroll-my-14 rounded-control border border-line bg-surface px-2.5 py-1.5 text-meta leading-5 text-ink placeholder:text-ink-3 focus-visible:outline-2 focus-visible:outline-accent disabled:opacity-50"
        />
        <Button
          tone={text ? "primary" : "secondary"}
          className="touch-hit shrink-0 max-sm:min-h-11 @max-md/decision:min-h-11"
          busy={busy}
          disabled={!text || disabled || uncertain}
          type="submit"
        >
          {t("assistant-decisionrow.reply_send")}
        </Button>
      </div>
      <p role="status" className={busy ? "mt-1 text-label text-ink-2" : "sr-only"}>
        {busy ? t("assistant-decisionrow.reply_sending") : ""}
      </p>
      {error && <p role="alert" className="mt-1 text-label text-red [overflow-wrap:anywhere]">{error}</p>}
    </form>
  );
}
