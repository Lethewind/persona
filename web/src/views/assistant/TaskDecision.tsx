import { CriterionSummary } from "./CriterionSummary";
// Task-review decisions use the existing row and draft actions, including legacy reviews without an acceptance ask.
// Both dismissal and Later belong to the current request and are saved by its manager.
import { openTask } from "../../lib/handoff";
import { lazy, Suspense, useRef, useState } from "react";
import { t } from "../../i18n";
import { credentialOwner, enc, errorText } from "../../lib/api";
import { apiTaskTwin } from "../../lib/task-twin";
import { decisionLaterKey, decisionRound } from "../../lib/assistant-entries";
import { askRow } from "../../lib/brief-rows";
import { blockedChoice } from "../../lib/answer-taken";
import { later } from "../../lib/feed";
import { defaultManager, MANAGER_HEADER, shownManager } from "../../lib/manager-choice";
import { getState, hubHas, putTodo, refreshTodos, useStore } from "../../lib/store";
import { latestReview, reviewState } from "../../lib/supervision";
import { activeDecisionLater, askOptions, laterRound, openAsk, personalVerificationAsk, type Todo, type TodoAsk, type TodoStatus } from "../../lib/todos";
import { StatusMark } from "../../ui/StatusMark";
import { Button, IconButton, Loading, toast } from "../../ui/atoms";
import { AcceptRow } from "./Brief";
import { BriefingMark } from "./BriefingMark";
import { DecisionRow } from "./DecisionRow";
import { ExpiredQuestion } from "./ExpiredQuestion";
import WaitingTaskRow from "./WaitingTaskRow";
import { FailedTaskRow } from "./FailedTaskRow";
import RuleSuggestionLine from "./RuleSuggestionLine";
import type { RuleCard } from "../../lib/rule-suggestion";
import { useAskAboutDecision, useAskAboutDirection } from "./AskAboutDecision";
import { cardOffer, declaresActions } from "../../lib/card-actions";
import type { MenuItem } from "../../ui/menu-model";
import { todoWithDetail, useTodoDetail } from "../../features/tasks/todo-reads";
import { useDecisionLater } from "../../features/tasks/DecisionLater";

type Review = NonNullable<Todo["decision_review"]>;

const SecondOpinionPanel = lazy(() => import("./SecondOpinionPanel"));

export function TaskDecision({ todo, rowKey, hideTitle = false, onOpenChat, onCollapse, dock = false, aside = false }: { todo: Todo; rowKey?: string; hideTitle?: boolean; onOpenChat?: () => void; onCollapse?: () => void; /** Over the composer (#23243). */ dock?: boolean; /** Offer the Needs you actions, including Later and Don't handle (#24222, as on iOS). */ aside?: boolean }) {
  const ask = openAsk(todo);
  const detail = useTodoDetail(ask ? undefined : todo.id, todo.manager);
  const review = latestReview(todoWithDetail(todo, detail).supervision);
  const round = decisionRound(todo);
  const [refused, setRefused] = useState<{ round: string; choice: string }>();
  const [blockedDeclinedRound, setBlockedDeclinedRound] = useState<string | null>(null);
  const kept = blockedChoice(ask) || (ask && refused?.round === ask.asked_at ? refused.choice : "");
  const admission = useRef(false);
  const [busy, setBusy] = useState(false);
  const [dismissing, setDismissing] = useState(false);
  const secondOpinionTarget = `${todo.id}:${round}`;
  const [secondOpinionOpenKey, setSecondOpinionOpenKey] = useState<string | null>(null);
  const secondOpinionOpen = secondOpinionOpenKey === secondOpinionTarget;
  const secondOpinionOn = useStore((s) => hubHas(s.features, "module.second-opinion"));
  const owner = credentialOwner();
  const manager = todo.manager || defaultManager();
  const selection = shownManager();
  const current = () => owner === credentialOwner() && selection === shownManager();
  const open = () => openTask(todo.id);
  const apply = (state: Review) => {
    if (!current()) return;
    const now = getState().todos.find((t) => t.id === todo.id && (t.manager || defaultManager()) === manager);
    // An old write cannot hide a newer review that arrived while it was pending.
    if (now && decisionRound(now) === round) putTodo({ ...now, decision_review: state });
    void refreshTodos();
  };
  const write = (undo?: string) => apiTaskTwin<Review>(
    `/tasks/${enc(todo.id)}/decision-${undo ? "undo-dismiss" : "dismiss"}`,
    `/todos/${enc(todo.id)}/decision-${undo ? "undo-dismiss" : "dismiss"}`,
    {
      method: "POST", json: { review_at: round, ...(undo ? { dismissal_id: undo } : {}) },
      headers: { [MANAGER_HEADER]: manager }, isAuthContextCurrent: current,
    },
  );
  const dismiss = async () => {
    if (admission.current || (!kept && (!round || dismissBlocked)) || !current()) return;
    admission.current = true;
    setBusy(true);
    setDismissing(true);
    const deferredKey = decisionLaterKey(todo);
    later(deferredKey);
    try {
      if (kept && ask) {
        // Don't handle on a blocked round hands its recorded answer to the supervisor to pass on (#25534): the asks
        // route's decline, not a dismissal of the decision, so nothing to undo.
        const answerSegment = enc(`todo:decision@${ask.asked_at}`);
        await apiTaskTwin(
          `/tasks/${enc(todo.id)}/asks/${answerSegment}/answer`,
          `/todos/${enc(todo.id)}/asks/${answerSegment}/answer`,
          {
            method: "POST", json: { outcome: "decline" }, headers: { [MANAGER_HEADER]: manager }, isAuthContextCurrent: current,
          },
        );
        if (!current()) return;
        setBlockedDeclinedRound(ask.asked_at);
        toast(t("assistant-brief.recorded_not_delivered"), "ok");
        await refreshTodos().catch(() => {});
        if (current()) later(deferredKey, false);
        return;
      }
      const state = await write();
      if (!current()) return;
      apply(state);
      later(deferredKey, false);
      toast(t("assistant-decisionrow.dismissed"), "ok", {
        label: t("assistant-task-actions.undo_dismiss"),
        run: async () => {
          if (!current() || !state.dismissal_id) return;
          try {
            const restored = await write(state.dismissal_id);
            apply(restored);
          } catch (error) {
            if (current()) toast(t("assistant-decisionrow.undo_failed", { error: errorText(error) }), "error");
          }
        },
      });
    } catch (error) {
      if (current()) {
        later(deferredKey, false);
        toast(t("assistant-task-actions.dismiss_failed", { error: errorText(error) }), "error");
      }
    } finally {
      admission.current = false;
      setBusy(false);
      setDismissing(false);
    }
  };
  const laterKey = decisionLaterKey(todo);
  const decisionLater = useDecisionLater({ id: todo.id, manager, round: laterRound(todo), onPending: (pending) => later(laterKey, pending) });
  const defer = () => {
    if (!admission.current && current()) decisionLater.defer();
  };
  // Later and Don't handle in the Needs you tray and its Assistant dock (#24222), each where the hub offers it (`card.actions`), Don't
  // handle disabled where its route would refuse it; a hub before #24104 offers both, Don't handle once a round waits
  const offersLater = aside && decisionLater.canDefer && !activeDecisionLater(todo) && cardOffer(ask?.card, "later", true).offered;
  const dismissOffer = cardOffer(ask?.card, "dismiss", true);
  const offersDismiss = aside && dismissOffer.offered;
  const offersBlockedDismiss = Boolean(ask) && dismissOffer.offered;
  const dismissBlocked = !kept && (declaresActions(ask?.card) ? dismissOffer.disabled : !round);
  const collapse = onCollapse && <IconButton icon="chevron" label={t("chat-interactions.decision_collapse")} onClick={onCollapse} />;
  const buttons = (offersLater || offersDismiss) && <>
    {offersLater && <Button className="min-h-11" disabled={busy} onClick={defer} testId="decision-later">{t("assistant-task-actions.later")}</Button>}
    {offersDismiss && <Button className="min-h-11" disabled={busy || dismissBlocked} busy={dismissing} onClick={dismiss} testId="decision-dismiss">{t("assistant-task-actions.dismiss_draft")}</Button>}
  </>;
  // a review with no options to choose keeps Later and Don't handle as buttons under it
  const controls = <div data-decision-actions className="sticky -bottom-2.5 -mx-3 -mb-2.5 mt-1 flex flex-wrap items-center gap-2 border-t border-line bg-field px-3 py-2.5">
    {buttons}
  </div>;
  // a decision with options keeps them in its ⋯ menu (#23314): one place for "not one of these answers"
  const askInMain = useAskAboutDecision({ todo, ask, disabled: busy, onOpenChat });
  const askInDirection = useAskAboutDirection({ todo, ask, disabled: busy, onOpenChat });
  const askDirectionOffer = cardOffer(ask?.card, "ask_in_direction", false);
  const moreItems: { aside: MenuItem[]; another: MenuItem[] } = {
    aside: [
      ...(offersLater ? [{ key: "later", label: t("assistant-task-actions.later"), detail: t("assistant-task-actions.decision_later_detail"), disabled: busy, onSelect: defer }] : []),
      ...(offersDismiss ? [{ key: "dismiss", label: t("assistant-task-actions.dismiss_draft"), detail: kept ? t("assistant-task-actions.dismiss_blocked_detail", { option: kept }) : t("assistant-task-actions.dismiss_decision_detail"), disabled: busy || dismissBlocked, onSelect: () => void dismiss() }] : []),
    ],
    another: [
      ...(cardOffer(ask?.card, "ask_in_main", askInMain.available).offered
        ? [{ key: "ask-main", label: t("assistant-decisionrow.ask_in_main_chat"), detail: t("assistant-decisionrow.ask_in_main_detail"), disabled: busy || askInMain.busy, onSelect: askInMain.run }]
        : []),
      // Only a direction-owned decision carries the hub's ask_in_direction action with its leader conversation target.
      ...(askDirectionOffer.offered && askInDirection.available && askInDirection.target
        ? [{ key: "ask-direction", label: t("assistant-decisionrow.ask_in_direction_chat"), detail: t("assistant-decisionrow.ask_in_direction_detail"), disabled: busy || askInDirection.busy || askDirectionOffer.disabled, onSelect: askInDirection.run }]
        : []),
    ],
  };
  // a decision that offers a go-ahead the owner gave three times carries a suggested rule: its line goes under the
  // row (#5802; always mounted here), answered through the to-do's manager as the row's own answers are
  // (kept by the decision's round: what Always made is not said under the to-do's next decision)
  const rule = { id: todo.id + (ask?.asked_at ?? ""), suggestion: ask?.suggestion, headers: { [MANAGER_HEADER]: manager } };
  if (ask?.questions?.length) return <ExpiredQuestion key={ask.asked_at} todo={todo} ask={ask} rowKey={rowKey}
    onBusyChange={setBusy}
    laterAction={offersLater && <Button className="min-h-11" busy={decisionLater.busy} disabled={busy} onClick={defer} testId="decision-later">{t("assistant-task-actions.later")}</Button>} />;
  if (ask && askOptions(ask).length) return <><DecisionRow todo={todo} ask={ask} trayKeys={aside && !dock} rowKey={rowKey} hideTitle={hideTitle} admission={admission} onBusyChange={setBusy} blocked={busy} moreItems={moreItems} dock={dock} collapse={collapse} onBlockedChoice={(choice) => setRefused({ round: ask.asked_at, choice })} onDismiss={offersBlockedDismiss ? () => void dismiss() : undefined} dismissingBlocked={dismissing} blockedDone={blockedDeclinedRound === ask.asked_at} /><RuleSuggestionLine of={rule} /></>;
  return <><div data-needs-row={rowKey} className="flex min-w-0 flex-col gap-1.5 rounded-control bg-field px-3 py-2.5">
    {ask ? <><AcceptRow stacked hideTitle={hideTitle} admission={admission} onBusyChange={setBusy} blocked={busy} secondary={(buttons || collapse) && <span data-decision-actions className="contents">{buttons}{collapse}</span>} row={askRow(todo, ask)} />{ask.for_briefing && <BriefingMark />}</> : <>
      <div className="flex min-w-0 items-center gap-2 text-sm"><button type="button" onClick={open} className="min-w-0 flex-1 truncate text-left font-medium hover:underline">{todo.title}</button><span className="shrink-0 text-xs text-ink-2">{t("assistant-tasks.review_needs_user")}</span></div>
      {(review?.reason || review?.note) && <p data-decision-legacy className="whitespace-pre-wrap text-sm select-text [overflow-wrap:anywhere]">{review.reason || review.note}</p>}
      {review?.recommend && <p className="text-xs text-ink-2">{t("assistant-brief.recommend", { option: review.recommend })}</p>}
      {review?.options?.length ? <ul className="text-xs text-ink-2">{review.options.map((option) => <li key={option.label}>{option.label}{option.leads_to ? t("assistant-decisionrow.leads_to", { leads: option.leads_to }) : ""}</li>)}</ul> : null}
      <p className="text-xs text-ink-2">{t("assistant-decisionrow.missing_options")}</p>
      {secondOpinionOn && (
        <div data-decision-second-opinion className="flex min-w-0 flex-col gap-1.5">
          {!secondOpinionOpen ? (
            <div className="flex items-center">
              <Button tone="quiet" disabled={busy} onClick={() => setSecondOpinionOpenKey(secondOpinionTarget)} className="whitespace-nowrap">
                {t("assistant-second-opinion.trigger")}
              </Button>
            </div>
          ) : (
            <Suspense fallback={<Loading />}>
              <SecondOpinionPanel
                key={secondOpinionTarget}
                kind="decision"
                decision={{ todo }}
                manager={manager}
                onClose={() => setSecondOpinionOpenKey(null)}
              />
            </Suspense>
          )}
        </div>
      )}
      <div><Button disabled={busy} onClick={open}>{t("assistant-decisionrow.another")}</Button></div>
    </>}
    {!ask && buttons && controls}
  </div><RuleSuggestionLine of={rule} /></>;
}

export type NeedsYouPartProps =
  /** A task's decision in the tray. */
  | { decision: Todo; rowKey?: string; hideTitle?: boolean; onOpenChat?: () => void; dock?: boolean; aside?: boolean; onCollapse?: () => void }
  /** A task's open acceptance ask in the tray. */
  | { accept: Todo; ask: TodoAsk; rowKey?: string; hideTitle?: boolean; countsOpenAttr: { "data-counts-open"?: string } }
  /** A task's decision, acceptance ask, personal verification, or other waiting state in the tray. */
  | { task: Todo; status: TodoStatus; rowKey?: string; hideTitle?: boolean; countsOpenAttr: { "data-counts-open"?: string }; onOpenChat?: () => void; aside?: boolean }
  /** A task whose Agent did not start, in the tray (#10365). */
  | { failed: Todo; rowKey: string; hideTitle?: boolean; countsOpenAttr: { "data-counts-open"?: string } }
  /** The suggested rule of a plan card or a passed-up question, under it. */
  | { rule: RuleCard };

/** What views/assistant/Tasks loads, with the first card that draws one and not with the first screen
 *  (startup-preload's budget): a decision's row, an open acceptance ask's row, a failed start's row (#10365), or a
 *  suggested rule's line (#5802). One chunk behind one component, so the first screen names one file for all. */
export default function NeedsYouParts(props: NeedsYouPartProps) {
  if ("decision" in props) return <><TaskDecision todo={props.decision} rowKey={props.rowKey} hideTitle={props.hideTitle} onOpenChat={props.onOpenChat} dock={props.dock} aside={props.aside} onCollapse={props.onCollapse} /><CriterionSummary todo={props.decision} /></>;
  if ("accept" in props) return (
    <div data-needs-row={props.rowKey} {...props.countsOpenAttr} className="min-w-0 rounded-control bg-field px-3 py-2.5">
      <CriterionSummary todo={props.accept} />
      <AcceptRow stacked hideDeliverables hideTitle={props.hideTitle} key={props.accept.id + props.ask.asked_at} verification={props.accept} row={askRow(props.accept, props.ask)} />
    </div>
  );
  if ("task" in props) {
    const { task, rowKey, hideTitle, countsOpenAttr, onOpenChat, aside } = props;
    const verifying = reviewState(task) === "user_check";
    const ask = verifying ? personalVerificationAsk(task) : openAsk(task);
    if (verifying && !ask) return (
      <div>
      <button type="button" data-needs-row={rowKey} {...countsOpenAttr} onClick={() => openTask(task.id)} className="flex min-w-0 items-center gap-2 rounded-control bg-field px-3 py-2 text-left text-sm hover:bg-hover">
        <StatusMark state="needs_you" />
        <span className="min-w-0 flex-1 truncate">{task.title}</span>
        <span className="shrink-0 text-xs text-ink-2">{t(task.supervision?.acceptance_recheck ? "assistant-brief.recheck_waiting" : "assistant-tasks.review_user_check")}</span>
      </button>
      <CriterionSummary todo={task} />
      </div>
    );
    if (!verifying && (task.supervision?.state === "needs_user" || ask?.outcome === "decide")) {
      const round = task.supervision?.reviews?.at(-1)?.at || task.decision_review?.review_at || ask?.asked_at;
      return <><TaskDecision key={task.id + round} todo={task} rowKey={rowKey} hideTitle={hideTitle} onOpenChat={onOpenChat} aside={aside} /><CriterionSummary todo={task} /></>;
    }
    if (ask) return (
      <div data-needs-row={rowKey} {...countsOpenAttr} className="min-w-0 rounded-control bg-field px-3 py-2.5">
        <CriterionSummary todo={task} />
        <AcceptRow stacked hideDeliverables hideTitle={hideTitle} key={task.id + ask.asked_at} verification={task} row={askRow(task, ask)} />
      </div>
    );
    if (props.status === "failed") return <FailedTaskRow todo={task} rowKey={rowKey ?? `task:${task.id}`} countsOpenAttr={countsOpenAttr} hideTitle={hideTitle} />;
    return <WaitingTaskRow todo={task} status={props.status} rowKey={rowKey} countsOpenAttr={countsOpenAttr} hideTitle={hideTitle} />;
  }
  if ("failed" in props) return <FailedTaskRow todo={props.failed} rowKey={props.rowKey} countsOpenAttr={props.countsOpenAttr} hideTitle={props.hideTitle} />;
  return <RuleSuggestionLine of={props.rule} />;
}
