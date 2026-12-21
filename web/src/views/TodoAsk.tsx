import { GoalReturn } from "./assistant/TaskGoal";
// What a to-do waits on from the user (#2056, docs/assistant/todos.md "Waiting for the owner"), where the to-do is shown:
// the verdict line its Lark card says, the option a decision recommends, and one button that answers it through
// POST /todos/{id}/accept, the route the briefing's Accept takes (Brief.tsx) — OK takes a decision's recommendation, Got it
// acknowledges a conclusion, Accept verifies a deployed to-do. On the to-do's page a decision can be answered in words.
import { VerificationFollowUp } from "./assistant/VerificationFollowUp";
import { EvidenceLinks } from "./assistant/EvidenceLink";
import { DecisionReply, decisionReplyTarget } from "./assistant/DecisionReply";
import { useId, useRef, useState } from "react";
import { t } from "../i18n";
import { errorText } from "../lib/api";
import { acceptBrief } from "../lib/feed";
import { blockedChoice, recordedRefusal } from "../lib/answer-taken";
import type { AskAnswer } from "../lib/accept-brief";
import { stateName } from "../lib/state-labels";
import { navigate } from "../lib/router";
import { hubHas, refreshTodos, useStore } from "../lib/store";
import { askTake, askTone, hasExecutionOffer, openAsk, type AskTake, type Todo, type TodoAsk } from "../lib/todos";
import { Button, cx, toast, type ToastAction } from "../ui/atoms";
import { Icon, type IconName } from "../ui/icons";

/** Where answering one round stands: not yet, sent, the hub took it, or that round was already answered (409). */
export type AskTaking = "idle" | "busy" | "taken" | "recorded" | "pending" | "handled";

/** Optional integrations for a panel that owns the ask's actions and feedback instead of using the default singletons. */
export interface TodoAskControls {
  /** `answer`: the recorded answer a blocked round sends again (#25534); none takes the recommendation. */
  onAccept?: (todoId: string, askedAt: string, answer?: AskAnswer) => ReturnType<typeof acceptBrief>;
  onOpenConversation?: (todo: Todo, ask: TodoAsk) => void;
  onRefresh?: () => void | Promise<void>;
  /** `resend`: on a failure, the action that answers the same round again (#17431). */
  onNotice?: (message: string, tone: "ok" | "error" | "info", resend?: ToastAction) => void;
  /** Called once the hub has an answer for this round. */
  onAnswered?: (askedAt: string) => void;
}

export interface TodoAskLineProps extends TodoAskControls {
  todo: Todo;
  className?: string;
}

export interface TodoAskPanelProps extends TodoAskControls {
  todo: Todo;
}

const TONE: Record<ReturnType<typeof askTone>, string> = { attention: "text-status-needs-ink", red: "text-red", green: "text-green" };
const ICON: Record<ReturnType<typeof askTone>, IconName> = { attention: "hand", red: "info", green: "check" };

/** The button's word: short on a row or a card, the whole action on the to-do's page. */
function takeLabel(what: AskTake, short: boolean): string {
  switch (what) {
    case "take":
      return short ? t("todos.ask_ok") : t("assistant-brief.take");
    case "ack":
      return t("assistant-brief.got_it");
    case "accept":
      return t("assistant-brief.accept");
  }
}

/** What the button says it does, for a screen reader and a hover. */
function takeTitle(what: AskTake, title: string): string {
  return what === "take" ? t("assistant-brief.take_row", { title }) : t("assistant-brief.accept_row", { title });
}

/** What stands in for the button once the round is answered. */
function takenText(what: AskTake, taking: AskTaking): string {
  if (taking === "handled") return t("assistant-brief.handled");
  if (taking === "recorded") return t("assistant-brief.recorded_not_delivered");
  if (taking === "pending") return t("assistant-brief.recorded_pending_delivery");
  return what === "take" ? t("assistant-brief.taken") : what === "ack" ? t("assistant-brief.noted") : t("assistant-brief.accepted");
}

/**
 * Answers one round of a to-do's ask, once. A round already answered (here, on another device, on its Lark card) is
 * "handled", and the to-dos are read again so its stale ask goes; a failure (the recommendation did not reach the agent,
 * the hub could not save) says why and leaves the button to try again. A newer round starts over.
 */
export function useTakeAsk(
  todo: Pick<Todo, "id" | "manager">,
  ask: TodoAsk,
  { onAccept = acceptBrief, onRefresh = refreshTodos, onNotice = toast, onAnswered }: TodoAskControls = {},
  admission?: { current: boolean },
): { taking: AskTaking; take: () => void } {
  const [state, setState] = useState<{ round: string; taking: AskTaking }>({ round: "", taking: "idle" });
  const taking = state.round === ask.asked_at ? state.taking : "idle";
  // a blocked round takes its recorded answer again, whatever it recommends (#25534)
  const kept = blockedChoice(ask);
  const what = kept ? "take" : askTake(ask);
  // One answer on its way at a time, from the button or the failure's Resend alike: never two for one round.
  const ownRunning = useRef(false);
  const running = admission ?? ownRunning;
  const current = useRef(ask.asked_at);
  current.current = ask.asked_at;
  const failed = (e: unknown, resend?: ToastAction) => {
    const text = t("todos.ask_failed", { error: errorText(e) });
    if (resend) onNotice(text, "error", resend);
    else onNotice(text, "error");
  };
  const refresh = async () => {
    try {
      await onRefresh();
    } catch (e) {
      failed(e); // the answer already succeeded: keep it settled and report only the stale list
    }
  };
  const take = async () => {
    if (!kept && hasExecutionOffer(ask)) {
      navigate({ name: "todos", id: todo.id, manager: todo.manager });
      return;
    }
    if (running.current || taking !== "idle" || !what) return;
    running.current = true;
    const round = ask.asked_at;
    setState({ round, taking: "busy" });
    try {
      const res = await (kept ? onAccept(todo.id, round, { option: kept }) : onAccept(todo.id, round));
      setState({ round, taking: res === "accepted" ? "taken" : res });
      onAnswered?.(round);
      onNotice(takenText(what, res === "accepted" ? "taken" : res), "ok");
      // Controlled callbacks own the reread; the all-default path needs one only for an earlier round.
      if (onRefresh !== refreshTodos || onAccept !== acceptBrief || res === "handled") void refresh();
    } catch (e) {
      setState({ round, taking: "idle" });
      // the choice stays: the button works again, and the failure offers to send this round once more; a refusal the
      // hub kept the answer through is said as that, not as a failure (#25289)
      if (recordedRefusal(e)) onNotice(t("assistant-brief.recorded_refused"), "info", { label: t("todos.ask_resend"), run: () => void resend(round) });
      else failed(e, { label: t("todos.ask_resend"), run: () => void resend(round) });
    } finally {
      running.current = false;
    }
  };
  // Resend from the failure: the same round only, while nothing else for it is on its way.
  const resend = (round: string) => {
    if (round === current.current) void take();
  };
  return { taking, take };
}

/** The ask on a to-do's row, a task's card or the task panel's banner: its verdict, the recommendation, the mark of a
 *  decision held for the briefing (#5803), and the button as a link. Its clicks never open the row. Nothing when the
 *  to-do waits on nothing. */
export function TodoAskLine({ todo, className, ...controls }: TodoAskLineProps) {
  const ask = openAsk(todo);
  return ask ? <AskLine todo={todo} ask={ask} className={className} {...controls} /> : null;
}

function AskLine({ todo, ask, className, ...controls }: TodoAskLineProps & { ask: TodoAsk }) {
  const { taking, take } = useTakeAsk(todo, ask, controls);
  const kept = blockedChoice(ask);
  const what = kept ? "take" : askTake(ask);
  const reviewPermissions = !kept && hasExecutionOffer(ask);
  const tone = askTone(ask);
  const recommend = kept ? t("todos.ask_blocked", { option: kept }) : ask.recommend ? t("assistant-brief.recommend", { option: ask.recommend }) : "";
  return (
    <div data-testid="todo-ask" data-ask={ask.outcome || "deployed"} className={cx("flex min-w-0 items-start gap-2 text-[12px]", className)}>
      {/* the verdict starts with its own mark (✅ ⛔ 🤔, as its Lark card says it): no icon beside it */}
      <span className="flex min-w-0 flex-1 flex-col">
        <span className={cx("truncate font-medium", TONE[tone])} title={ask.verdict}>
          {ask.verdict}
        </span>
        {recommend && (
          <span data-ask-kept={kept ? "" : undefined} className={cx("truncate", kept ? "text-orange" : "text-ink-2")} title={recommend}>
            {recommend}
          </span>
        )}
        {/* held for the briefing (#5803): why it did not ring; what that means on hover, written out on the to-do's page */}
        {ask.for_briefing === true && (
          <span data-for-briefing="mark" title={t("todos.ask_held_hint")} className="flex min-w-0 items-center gap-1 text-ink-2">
            <Icon name="clock" size={11} className="shrink-0" />
            <span className="truncate">{t("todos.ask_held")}</span>
          </span>
        )}
      </span>
      {what &&
        (taking === "taken" || taking === "recorded" || taking === "pending" || taking === "handled" ? (
          <span data-ask-done={taking} className="shrink-0 whitespace-nowrap text-ink-2">
            {takenText(what, taking)}
          </span>
        ) : (
          <button
            type="button"
            disabled={taking === "busy"}
            aria-busy={taking === "busy" || undefined}
            aria-label={reviewPermissions ? t("assistant-decisionrow.execution_review") : takeTitle(what, todo.title)}
            title={reviewPermissions ? t("assistant-decisionrow.execution_review") : takeTitle(what, todo.title)}
            onClick={(e) => {
              e.stopPropagation();
              take();
            }}
            className="touch-hit inline-flex shrink-0 items-center gap-1 whitespace-nowrap font-semibold text-accent-ink hover:underline disabled:opacity-50 disabled:hover:no-underline"
          >
            <Icon name={kept ? "send" : "check"} size={11} stroke={2.4} />
            {reviewPermissions ? t("assistant-decisionrow.execution_review") : kept ? t("todos.ask_resend") : takeLabel(what, true)}
          </button>
        ))}
    </div>
  );
}

/** The ask shown with a task's verification report. */
export function TodoAskPanel({ todo, ...controls }: TodoAskPanelProps) {
  const ask = openAsk(todo);
  if (!ask) return null;
  return <AskPanel key={`${todo.id}/${ask.asked_at}`} todo={todo} ask={ask} {...controls} />;
}

function AskPanel({ todo, ask, onOpenConversation, ...controls }: TodoAskPanelProps & { ask: TodoAsk }) {
  const admission = useRef(false);
  const { taking, take } = useTakeAsk(todo, ask, controls, admission);
  const [replyBusyRound, setReplyBusyRound] = useState<string | null>(null);
  const [replyUncertainRound, setReplyUncertainRound] = useState<string | null>(null);
  const [replyDoneRound, setReplyDoneRound] = useState<string | null>(null);
  const replyBusy = replyBusyRound === ask.asked_at;
  const replyUncertain = replyUncertainRound === ask.asked_at;
  const replyDone = replyDoneRound === ask.asked_at;
  const replyId = useId();
  const todoAsks = useStore((s) => hubHas(s.features, "todo_asks"));
  const kept = blockedChoice(ask);
  const what = kept ? "take" : askTake(ask);
  const tone = askTone(ask);
  const decide = ask.outcome === "decide";
  const reviewPermissions = !kept && hasExecutionOffer(ask);
  // a blocked round takes only its recorded answer again (#25534): no words of one's own
  const target = decide && !kept ? decisionReplyTarget(todo, ask, todoAsks) : undefined;
  const controlledConversation = decide && todo.origin && onOpenConversation;
  const settled = taking === "taken" || taking === "recorded" || taking === "pending" || taking === "handled";
  return (
    <section
      aria-label={stateName("needs_you")}
      data-testid="todo-ask-panel"
      data-ask={ask.outcome || "deployed"}
      className={cx("mt-4 min-w-0 rounded-control bg-inset p-3.5 shadow-hairline", decide && "ring-1 ring-status-needs/40")}
    >
      <div className="flex items-center gap-2">
        <Icon name={ICON[tone]} size={13} stroke={2.2} className={TONE[tone]} />
        <span className="text-[12.5px] font-semibold text-ink-2">{stateName("needs_you")}</span>
      </div>
      <p className={cx("mt-2 text-[13.5px] font-medium leading-[1.55] select-text [overflow-wrap:anywhere]", TONE[tone])}>{ask.verdict}</p>
      {!ask.outcome && ask.summary && <p className="mt-1 whitespace-pre-wrap text-sm leading-relaxed text-ink-2 select-text [overflow-wrap:anywhere]" title={ask.summary}>{ask.summary}</p>}
      <EvidenceLinks verification={!ask.outcome} ask={ask} todoId={todo.id} />
      {kept ? (
        <p data-ask-kept className="mt-1 text-[13px] leading-[1.55] text-orange select-text [overflow-wrap:anywhere]">{t("todos.ask_blocked", { option: kept })}</p>
      ) : ask.recommend && <p className="mt-1 text-[13px] leading-[1.55] text-ink select-text [overflow-wrap:anywhere]">{t("assistant-brief.recommend", { option: ask.recommend })}</p>}
      {!ask.outcome && !settled && <div className="mt-2"><VerificationFollowUp todo={todo} textLink /></div>}
      {(what || controlledConversation) && !replyDone && (
        <div data-acceptance-footer={!ask.outcome || undefined} className={cx("mt-3 flex flex-wrap items-center gap-2", !ask.outcome && "justify-end border-t border-line pt-3")}>
          {what &&
            (settled ? (
              <span data-ask-done={taking} className="text-[12.5px] text-ink-2">
                {takenText(what, taking)}
              </span>
            ) : (
              <Button tone="primary" icon={kept ? "send" : "check"} busy={taking === "busy"} disabled={replyBusy || replyUncertain} title={reviewPermissions ? t("assistant-decisionrow.execution_review") : kept ? t("todos.ask_resend") : takeTitle(what, todo.title)} onClick={take}
                className={decide ? "max-sm:min-h-11" : undefined}>
                {reviewPermissions ? t("assistant-decisionrow.execution_review") : kept ? t("todos.ask_resend") : takeLabel(what, false)}
              </Button>
            ))}
          {taking === "idle" && (!ask.outcome ? <GoalReturn todo={todo} disabled={replyBusy || replyUncertain} onBusyChange={(busy) => setReplyBusyRound(busy ? ask.asked_at : null)} /> : <VerificationFollowUp todo={todo} />)}
          {controlledConversation && (
            <Button icon="chat" onClick={() => controlledConversation(todo, ask)}>{t("todos.ask_answer")}</Button>
          )}
        </div>
      )}
      {!controlledConversation && target && !settled && (
        <div className="mt-2.5">
          <DecisionReply
            key={`${todo.id}:${ask.asked_at}`}
            id={replyId}
            todo={todo}
            ask={ask}
            target={target}
            admission={admission}
            disabled={taking === "busy"}
            onBusyChange={(next) =>
              setReplyBusyRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev))
            }
            onUncertainChange={(next) =>
              setReplyUncertainRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev))
            }
            onAnswered={() => {
              setReplyDoneRound(ask.asked_at);
              controls.onAnswered?.(ask.asked_at);
            }}
          />
        </div>
      )}
    </section>
  );
}
