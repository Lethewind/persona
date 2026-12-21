// Overview's cross-direction to-do decisions in the top-level Needs you section: lazy-loaded only when open
// `needs_user` to-do decisions exist so the cold first screen stays under FIRST_SCREEN_BUDGET.
import { useState } from "react";
import { t } from "../i18n";
import { errorText } from "../lib/api";
import { conversationTitle } from "../lib/conversations";
import { useCachedDirectionNames } from "../lib/direction-names";
import { acceptBrief } from "../lib/accept-brief";
import { blockedChoice, recordedRefusal } from "../lib/answer-taken";
import { linkedDecisionEvidence } from "../lib/home-needs-you";
import { defaultManager, sameManager } from "../lib/manager-choice";
import { href, navigate, onLinkClick, type Route } from "../lib/router";
import { refreshTodos, useStore } from "../lib/store";
import { latestReview } from "../lib/supervision";
import { askOptions, hasExecutionOffer, openAsk, type Todo } from "../lib/todos";
import { findPRAuthReadFailure } from "../lib/delivery-verification";
import type { Interaction } from "../lib/types";
import { ContextView } from "../ui/ContextView";
import { Button, cx, Pill, toast } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { RecommendedTag } from "../ui/RecommendedTag";
import { StatusMark } from "../ui/StatusMark";
import { DecisionVisualEvidence } from "./assistant/DecisionVisualEvidence";

function requiresDetailReview(todo: Todo): boolean {
  const ask = openAsk(todo);
  if (!ask) return true;
  const openRisk = Boolean(todo.view?.asks?.some((a) => a.risk === "open"));
  return (
    openRisk ||
    // A writable continuation needs its scope and execution permission visible before selection.
    hasExecutionOffer(ask) ||
    ask.why_owner === "irreversible" ||
    ask.why_owner === "visible_to_others" ||
    Boolean(ask.questions?.length) ||
    Boolean(ask.resume_terminal || ask.terminal_option?.trim())
  );
}

function decisionDirectionName(
  todo: Todo,
  directionNames: ReadonlyMap<string, string>,
  conversations: readonly { session_id: string; title?: string }[] | undefined,
): string | undefined {
  const explicit = todo.effective_direction_name?.trim();
  if (explicit) return explicit;
  const id = todo.effective_direction_id?.trim() || todo.direction_id?.trim() || todo.supervision?.supervisor?.trim() || todo.origin?.trim() || "";
  if (!id) return undefined;
  const cached = directionNames.get(id)?.trim();
  if (cached) return cached;
  const row = conversations?.find((c) => c.session_id === id);
  return row ? conversationTitle(row as Parameters<typeof conversationTitle>[0]) : undefined;
}

function OverviewDecisionRow({ todo, interactions, recheck = false }: { todo: Todo; interactions: readonly Interaction[]; recheck?: boolean }) {
  const directionNames = useCachedDirectionNames();
  const conversations = useStore((s) => s.assistant?.conversations);
  const assistantDeliveryGate = useStore((s) =>
    s.assistant && sameManager(s.assistant.manager, todo.manager) ? s.assistant.delivery_gate : undefined);
  const [sending, setSending] = useState<string | null>(null);
  const [answered, setAnswered] = useState<string | null>(null);
  // the answer a refusal kept (#25289), until the row says its round is blocked (#25490)
  const [refused, setRefused] = useState<{ round: string; choice: string } | null>(null);

  const ask = openAsk(todo);
  const review = latestReview(todo.supervision);
  const prAuthFailure = findPRAuthReadFailure(todo, assistantDeliveryGate);
  const direction = decisionDirectionName(todo, directionNames, conversations);
  const evidence = linkedDecisionEvidence(todo, interactions);
  const runQuestion = todo.view?.reason === "agent_asks";
  const detail = runQuestion
    ? evidence[0]?.label
    : ask?.question?.trim() || ask?.verdict?.trim() || review?.reason?.trim() || review?.note?.trim();
  const options = ask ? askOptions(ask) : [];
  const kept = blockedChoice(ask) || (refused && refused.round === ask?.asked_at ? refused.choice : "");
  const canQuickPick = !runQuestion && Boolean(ask?.asked_at && options.length > 0 && !requiresDetailReview(todo));
  const to: Route = { name: "todos", id: todo.id, ...(todo.manager ? { manager: todo.manager } : {}) };
  const evidenceCards = evidence.map(({ id, label, raw }) => (
    <div key={id} className="mx-3 mb-2">
      {label && label !== detail && <p className="mb-1 text-label text-ink-2">{label}</p>}
      <ContextView raw={raw} />
    </div>
  ));

  const pick = async (option: string) => {
    if (!ask?.asked_at || sending || answered) return;
    setSending(option);
    try {
      const res = await acceptBrief(todo.id, ask.asked_at, { option }, todo.manager || defaultManager());
      setAnswered(res === "handled" ? t("assistant-brief.handled") : res === "recorded" ? t("assistant-brief.recorded_not_delivered") : res === "pending" ? t("assistant-brief.recorded_pending_delivery") : t("assistant-decisionrow.chosen", { option }));
      if (res === "handled") void refreshTodos();
    } catch (e) {
      if (recordedRefusal(e)) setRefused({ round: ask.asked_at, choice: option }); // kept: the row offers to send it again (#25289)
      else toast(t("assistant-brief.accept_failed", { error: errorText(e) }), "error");
    } finally {
      setSending(null);
    }
  };

  return (
    <div
      data-overview-decision={todo.id}
      data-decision-freshness={recheck ? "recheck" : "current"}
      className={cx(
        "group/row flex min-w-0 flex-col rounded-card transition-colors duration-150 hover:bg-hover/60",
        recheck ? "bg-field/60" : "bg-surface shadow-card",
      )}
    >
      <a href={href(to)} onClick={(e) => onLinkClick(e, to)} className="flex min-w-0 items-start gap-2.5 px-3 py-2.5">
        <span className="mt-1 flex w-4 shrink-0 justify-center">
          <StatusMark state={answered ? "idle" : "needs_you"} finished={Boolean(answered)} />
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-1.5">
            <span className="min-w-0 truncate text-meta font-medium text-ink">{todo.title}</span>
            {direction && (
              <span data-overview-decision-direction className="shrink-0 truncate rounded-full border border-line px-1.5 text-submeta font-medium text-ink-2" title={direction}>
                {direction}
              </span>
            )}
          </span>
          {detail && <span className="mt-0.5 block truncate text-label text-ink-2">{detail}</span>}
          {!answered && prAuthFailure && (
            <span className="mt-1 flex flex-wrap items-center gap-1.5">
              <Pill tone="orange" data-overview-pr-auth-missing="true" title={t("todos.pr_auth_missing_hint")}>
                {t("todos.pr_auth_missing_badge")}
              </Pill>
            </span>
          )}
        </span>
        {!answered && (
          <span className="inline-flex h-5 shrink-0 items-center rounded-full bg-field px-1.5 text-submeta font-medium whitespace-nowrap text-status-needs-ink">
            {t("assistant-tasks.review_needs_user")}
          </span>
        )}
      </a>
      {ask?.visual_evidence?.screenshots?.length ? <div className="px-3 pb-2.5"><DecisionVisualEvidence key={ask.asked_at} ask={ask} todo={todo} /></div> : null}
      {runQuestion && evidenceCards}
      <div className="flex flex-wrap items-center gap-1.5 px-3 pb-2 pl-10.5">
        {answered ? (
          <span className="inline-flex items-center gap-1 text-label text-green">
            {answered}
          </span>
        ) : kept && !runQuestion ? (
          // a blocked round takes only its recorded answer again (#25534)
          <>
            <span data-overview-kept className="basis-full text-label text-orange [overflow-wrap:anywhere]">{t("todos.ask_blocked", { option: kept })}</span>
            <Button tone="primary" icon="send" busy={sending === kept} disabled={sending !== null} onClick={() => void pick(kept)}>
              {t("todos.ask_resend")}
            </Button>
            <Button tone="quiet" disabled={sending !== null} onClick={() => navigate(to)}>
              {t("assistant-brief.open")}
            </Button>
          </>
        ) : canQuickPick ? (
          <>
            {options.map((opt) => {
              const recommended = Boolean(ask?.recommend && opt.label === ask.recommend);
              return (
                <Button
                  key={opt.label}
                  tone={recommended ? "primary" : "secondary"}
                  busy={sending === opt.label}
                  disabled={sending !== null}
                  onClick={() => void pick(opt.label)}
                  className="max-w-full"
                >
                  <span className="min-w-0 truncate">{opt.label}</span>
                  {recommended && <RecommendedTag />}
                </Button>
              );
            })}
            <Button tone="quiet" disabled={sending !== null} onClick={() => navigate(to)}>
              {t("assistant-brief.open")}
            </Button>
          </>
        ) : (
          <Button tone="secondary" onClick={() => navigate(to)}>
            {t("approval-impact.review")}
          </Button>
        )}
      </div>
      {!runQuestion && evidenceCards}
    </div>
  );
}

export function OverviewNeedsYouDecisions({ todos, interactions = [] }: { todos: readonly Todo[]; interactions?: readonly Interaction[] }) {
  return (
    <>
      {todos.map((todo) => (
        <OverviewDecisionRow key={todo.id} todo={todo} interactions={interactions} />
      ))}
    </>
  );
}

/**
 * Lower-priority disclosure for decisions whose server lifecycle state/clock or age-without-recheck suggests the
 * premise may be stale. Rows are the same clickable decision rows: nothing is closed, dismissed or inferred from
 * titles. The rows stay in the DOM (hidden only behind the disclosure) so every link remains reachable.
 */
export function DecisionRevalidationGroup({ todos, interactions = [] }: { todos: readonly Todo[]; interactions?: readonly Interaction[] }) {
  const [open, setOpen] = useState(false);
  if (todos.length === 0) return null;
  const panelId = "overview-decision-recheck-panel";
  return (
    <div data-overview-recheck-group className="rounded-card border border-line bg-field/40 px-3 py-2.5">
      <button
        type="button"
        data-overview-recheck-toggle
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((value) => !value)}
        className="flex w-full min-w-0 items-center gap-2 text-left"
      >
        <Icon name="clock" size={14} stroke={2.1} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 truncate text-label font-medium text-ink-2">{t("overview-morning.decision_recheck_title")}</span>
        <span
          data-overview-recheck-count
          aria-label={t("overview-morning.decision_recheck", { count: todos.length })}
          className="shrink-0 rounded-full bg-surface px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap text-ink-3 tabular-nums"
        >
          {todos.length}
        </span>
        <Icon name="chevron" size={14} stroke={2.2} className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-180")} />
      </button>
      {open && <p className="mt-1.5 pl-6 text-submeta leading-relaxed text-ink-3">{t("overview-morning.decision_recheck_hint")}</p>}
      <div id={panelId} hidden={!open} className="mt-2">
        <div className="flex flex-col gap-1.5">
          {todos.map((todo) => (
            <OverviewDecisionRow key={todo.id} todo={todo} interactions={interactions} recheck />
          ))}
        </div>
      </div>
    </div>
  );
}

export default OverviewNeedsYouDecisions;
