// A decision for the owner, answered on its card (#3804, docs/assistant/todos.md "Waiting for the owner"): in the Needs
// you tray as a row, and over an Agent's composer as a raised card in the pending cards' chrome (`dock`, #23243). What it
// is ("Your decision") and its task, the question, its link and what makes it the owner's call as chips, and the options
// as rows, each with what it leads to (the recommended one first, ringed), then what happens when nobody answers.
// Needs you keeps the question, detail and source directly readable; the compact dock over an Agent's composer folds
// the rest of the question and background into Details. The answers that are no option — "You
// decide", "This isn't what I asked for", "Tell me the background first" — and options past the fourth are in its ⋯ menu.
// Option answers go through POST /todos/{id}/accept (lib/feed acceptBrief), as the recommendation's OK always did; a
// written answer uses the decision's ask or routed answer on an older hub (DecisionReply).
import { cardOffer } from "../../lib/card-actions";
import { decisionKeys, moveDecisionFocus } from "./decision-option-keys";
import { openTask } from "../../lib/handoff";
import { lazy, Suspense, useId, useLayoutEffect, useMemo, useRef, useState, type CSSProperties } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { EvidenceLinks } from "./EvidenceLink";
import { DecisionReply, decisionReplyTarget } from "./DecisionReply";
import { acceptBrief, type AskAnswer } from "../../lib/accept-brief";
import { blockedChoice, recordedRefusal } from "../../lib/answer-taken";
import { parseDecisionBody, type DecisionBody } from "../../lib/decision-body";
import { clock, when } from "../../lib/format";
import { navigate } from "../../lib/router";
import { hubHas, refreshTodos, useStore } from "../../lib/store";
import { askOptions, type AskResponse, type Todo, type TodoAsk } from "../../lib/todos";
import { parseTodoDecisionOutsideKind } from "../../lib/todo-board-wire";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import { CardHead } from "../../ui/CardHead";
import { Button, Collapse, cx, IconButton, Loading, Menu, Spinner, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DisclosureButton, DisclosureChevron } from "../../ui/Disclosure";
import { useClamped } from "../../ui/use-clamped";
import type { MenuItem } from "../../ui/menu-model";
import { RecommendedTag } from "../../ui/RecommendedTag";
import { BriefingMark } from "./BriefingMark";
import { DecisionContent } from "./DecisionContent";
import { DecisionVisualEvidence } from "./DecisionVisualEvidence";
import { ExecutionPermission, primaryExecutionOption, useExecutionChoice } from "./ExecutionPermission";

const SecondOpinionPanel = lazy(() => import("./SecondOpinionPanel"));

/** Where answering the round stands: not yet, being sent, or answered (with what the row then says). */
type Answering = { state: "idle" } | { state: "busy"; key: string } | { state: "done"; text: string };

/** A dialog that has the Agent's terminal and kept the answer from it (423 dialog_open, #7343): its first line ("" when the
 *  hub could not read it) and the Agent whose terminal it is, when the hub said. */
type Blocker = { dialog: string; mid?: string; sid?: string; recorded?: boolean };

/** The blocker a failed answer is, or undefined for any other failure. */
export function dialogBlocker(e: unknown): Blocker | undefined {
  if (!(e instanceof ApiError) || e.code !== "dialog_open") return undefined;
  const str = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  return { dialog: str(e.body.dialog) ?? "", mid: str(e.body.machine_id), sid: str(e.body.session_id) };
}

/** The fixed answers in the menu's order. */
const RESPONSES: AskResponse[] = ["decide_yourself", "not_what_i_asked", "explain_first"];

/** The fixed answers this hub takes for the ask; none from a hub that does not know them. */
function askResponses(ask: TodoAsk): AskResponse[] {
  return RESPONSES.filter((r) => ask.responses?.includes(r));
}

const RESPONSE_LABEL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked",
  explain_first: "assistant-decisionrow.explain_first",
};
const RESPONSE_DETAIL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself_detail",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked_detail",
  explain_first: "assistant-decisionrow.explain_first_detail",
};

/** What happens when nobody answers: the recommendation is taken at the deadline, or never; "" when the hub said neither. */
export function defaultLine(ask: Pick<TodoAsk, "default" | "deadline">): string {
  if (ask.default === "never") return t("assistant-decisionrow.default_never");
  const at = ask.default === "taken" ? clock(ask.deadline) : "";
  return at ? t("assistant-decisionrow.default_at", { time: at }) : "";
}

/** Where a decision came from, from the hub's fields (#23440): a caller outside a supervisor (an extension, a script, an
 *  app, as the hub authenticated it) or the conversation a supervisor's decision came out of, then where it stands. An
 *  older manager sends neither and keeps its glued line, which the card then shows instead — never both. */
function sourceLines(ask: TodoAsk, loc: string): string[] {
  const stands = ask.stands?.trim();
  const tail = stands ? [t("assistant-decisionrow.source_stands", { stands })] : [];
  const outside = ask.outside;
  if (outside?.name) {
    const kind = parseTodoDecisionOutsideKind(outside.kind);
    // a kind this build does not know says only that something outside raised it, never the raw word
    const key = typeof kind === "string" ? `assistant-decisionrow.source_outside_${kind}` : "assistant-decisionrow.source_outside_other";
    return [t(key, { name: outside.name }), ...tail];
  }
  const from = ask.from;
  if (from) {
    const date = when(from.at) || loc;
    const head = from.main
      ? t("assistant-decisionrow.source_from_main", { date })
      : from.title
        ? t("assistant-decisionrow.source_from_named", { title: from.title, date })
        : t("assistant-decisionrow.source_from_other", { date });
    const said = from.message?.trim();
    return [said ? t("assistant-decisionrow.source_said", { head, said }) : head, ...tail];
  }
  return [];
}

/** Options shown as rows; any more go into the ⋯ menu (task_review sends at most four). */
const OPTION_ROWS = 4;

// The progressive-disclosure bounds: with a separate "what changed" summary, structured or long
// evidence folds into one bar; without one, a short plain explanation shows whole (PR #22425) and only long or
// structured evidence folds into a faded preview.
const EVIDENCE_LONG_CHARS = 220;
const EVIDENCE_LONG_LINES = 4;
const EVIDENCE_SHORT_CHARS = 400;
const EVIDENCE_SHORT_LINES = 6;

/** What changed, never folded, then the earlier decision as one quiet line under it. */
function DecisionContext({ body, mid }: { body: DecisionBody; mid?: string }) {
  if (!body.newContext && !body.priorDecision) return null;
  return (
    <div data-decision-context className="flex min-w-0 flex-col gap-1.5">
      {body.newContext && (
        <div data-decision-new-context className="min-w-0 border-l-2 border-status-needs pl-2.5">
          <div className="text-submeta font-semibold text-status-needs-ink">{t("assistant-decisionrow.context_changed")}</div>
          <div className="mt-0.5 text-meta leading-relaxed text-ink"><DecisionContent text={body.newContext} mid={mid} /></div>
        </div>
      )}
      {body.priorDecision && (
        <div data-decision-prior-decision className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 text-label leading-snug text-ink-2">
          <span className="shrink-0 text-submeta font-medium text-ink-3">{t("assistant-decisionrow.context_prior")}</span>
          <span className="min-w-0 [overflow-wrap:anywhere]"><DecisionContent text={body.priorDecision} mid={mid} format="inline" /></span>
        </div>
      )}
    </div>
  );
}

/** The evidence with the heading the bar already names taken out, so the full body does not say it twice. */
function evidenceWithoutTitle(body: DecisionBody): string {
  const stripped = body.title ? body.evidence.replace(/^[ \t]{0,3}#{1,6}[ \t]+.*(?:\n|$)/, "").trim() : body.evidence;
  return stripped || body.evidence;
}

/** The folded evidence bar: the heading it found (or "Review details") and how many items it holds. */
function EvidenceFold({ body, mid, open, onToggle }: { body: DecisionBody; mid?: string; open: boolean; onToggle: () => void }) {
  const id = useId();
  const title = body.title || t("assistant-decisionrow.review_details");
  const count = body.items > 0 ? t("assistant-decisionrow.detail_items", { count: body.items }) : "";
  const text = evidenceWithoutTitle(body);
  return (
    <div data-decision-detail className="min-w-0 overflow-hidden rounded-control bg-inset shadow-hairline">
      <button
        type="button"
        data-decision-evidence-toggle
        aria-expanded={open}
        aria-controls={id}
        onClick={onToggle}
        className="touch-hit flex min-h-11 w-full min-w-0 items-center gap-2 px-2.5 py-2 text-left transition-colors enabled:hover:bg-hover"
      >
        <DisclosureChevron open={open} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1 truncate text-label font-medium text-ink-2">{title}</span>
        {count && <span className="shrink-0 rounded-full bg-surface px-1.5 py-0.5 text-submeta text-ink-3 tabular-nums">{count}</span>}
      </button>
      <Collapse open={open} lazy>
        <div id={id} className="px-2.5 pb-2.5 text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">
          <DecisionContent text={text} mid={mid} />
        </div>
      </Collapse>
    </div>
  );
}

/** Long or structured evidence without a separate summary: a few faded lines and "Show full text". */
function EvidencePreview({ body, mid, open, onToggle }: { body: DecisionBody; mid?: string; open: boolean; onToggle: () => void }) {
  const id = useId();
  const content = useRef<HTMLDivElement>(null);
  const limit = useRef<HTMLSpanElement>(null);
  const [size, setSize] = useState({ height: 0, limit: 0 });
  const cut = size.height > size.limit;
  const text = evidenceWithoutTitle(body);
  useLayoutEffect(() => {
    const words = content.current;
    const cap = limit.current;
    if (!words || !cap) return;
    // Measure the limit independently of the transition so the focused button stays mounted while closing.
    const measure = () => {
      const height = words.offsetHeight;
      const limit = cap.offsetHeight;
      setSize((previous) => previous.height === height && previous.limit === limit ? previous : { height, limit });
    };
    measure();
    const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    observer?.observe(words);
    observer?.observe(cap);
    return () => observer?.disconnect();
  }, [text]);
  return (
    <div data-decision-detail className="min-w-0 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
      <div className="mb-1 flex min-w-0 items-center gap-2">
        <span className="min-w-0 flex-1 truncate text-submeta font-medium text-ink-3">{body.title || t("assistant-decisionrow.review_details")}</span>
        {(cut || open) && <DisclosureButton kind="full" open={open} onToggle={onToggle} controls={id} testId="decision-evidence-expand" className="-mr-2 shrink-0" />}
      </div>
      <div
        id={id}
        className="question-body-preview relative overflow-clip"
        data-folded={(cut && !open) || undefined}
        // About four lines before "Show full text"; the limit lives inline so this lazy card adds no first-screen CSS.
        style={{ "--question-body-limit": "4lh", ...(open && cut ? { maxHeight: size.height } : {}) } as CSSProperties}
      >
        <span ref={limit} className="question-body-limit" aria-hidden="true" />
        <div ref={content} className="text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">
          <DecisionContent text={text} mid={mid} />
        </div>
      </div>
    </div>
  );
}

/** The review detail: whole when short and plain, folded when a new-context summary precedes it or when it is long. */
function DecisionEvidence({ body, mid, open, onToggle }: { body: DecisionBody; mid?: string; open: boolean; onToggle: () => void }) {
  if (!body.evidence) return null;
  const long = body.chars > EVIDENCE_LONG_CHARS || body.lines > EVIDENCE_LONG_LINES;
  const shortPlain = !body.structured && body.chars <= EVIDENCE_SHORT_CHARS && body.lines <= EVIDENCE_SHORT_LINES;
  const hasContext = Boolean(body.newContext || body.priorDecision);
  if (hasContext && (body.structured || long)) return <EvidenceFold body={body} mid={mid} open={open} onToggle={onToggle} />;
  if (!hasContext && !shortPlain) return <EvidencePreview body={body} mid={mid} open={open} onToggle={onToggle} />;
  return (
    <div data-decision-detail className="text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">
      <DecisionContent text={body.evidence} mid={mid} />
    </div>
  );
}

export function DecisionRow({ todo, ask, trayKeys = false, rowKey, admission, onBusyChange, onAnswered, blocked = false, moreItems, hideTitle = false, hideBriefingMark = false, dock = false, collapse, onBlockedChoice, onDismiss, dismissingBlocked = false, blockedDone = false }: { todo: Pick<Todo, "id" | "title" | "origin" | "manager" | "view" | "agents">; ask: TodoAsk; trayKeys?: boolean; rowKey?: string; admission?: { current: boolean }; onBusyChange?: (busy: boolean) => void; onAnswered?: () => void; blocked?: boolean; /** What else the ⋯ menu offers (#23314): putting the decision aside (Later, Don't handle) and other ways to answer it (Ask in main chat), each group under its heading. */ moreItems?: { aside: MenuItem[]; another: MenuItem[] }; hideTitle?: boolean; hideBriefingMark?: boolean; collapse?: React.ReactNode; /** Over an Agent's composer: a raised card, as the pending cards there, instead of the tray's row. */ dock?: boolean; /** Notifies the owner wrapper when an inline refusal records a choice on this round (#34424). */ onBlockedChoice?: (choice: string) => void; /** Dismisses a blocked round via the asks decline handoff, sharing `admission` with Resend (#34424). */ onDismiss?: () => void; dismissingBlocked?: boolean; blockedDone?: boolean }) {
  const options = askOptions(ask);
  const execution = useExecutionChoice(todo.id, options, ask.asked_at, todo.manager);
  const recommended = ask.recommend && (options.find((o) => o.label === ask.recommend) ?? options.find((o) => o.id === ask.recommend));
  const primaryExecution = primaryExecutionOption(options, recommended || undefined);
  const responses = askResponses(ask);
  const [answering, setAnswering] = useState<Answering>({ state: "idle" });
  const [replyBusyRound, setReplyBusyRound] = useState<string | null>(null);
  const [replyUncertainRound, setReplyUncertainRound] = useState<string | null>(null);
  const [replyDoneRound, setReplyDoneRound] = useState<string | null>(null);
  const replyBusy = replyBusyRound === ask.asked_at;
  const replyUncertain = replyUncertainRound === ask.asked_at;
  const replyDone = replyDoneRound === ask.asked_at;
  const [blocker, setBlocker] = useState<Blocker>();
  // The answer a refusal kept on this round (#25289), until the hub's row says it blocked itself (#25490)
  const [refused, setRefused] = useState<{ round: string; choice: string }>();
  const kept = blockedChoice(ask) || (refused?.round === ask.asked_at ? refused.choice : "");
  const replyId = useId();
  const todoAsks = useStore((s) => hubHas(s.features, "todo_asks"));
  const secondOpinionOn = useStore((s) => hubHas(s.features, "module.second-opinion"));
  const secondOpinionTarget = `${todo.id}:${ask.asked_at}`;
  const [secondOpinionOpenKey, setSecondOpinionOpenKey] = useState<string | null>(null);
  const secondOpinionOpen = secondOpinionOpenKey === secondOpinionTarget;
  // an answer of one's own where the hub offers it (`card.actions`, #24222); a hub before #24104 offers it wherever it can go
  const replyTarget = cardOffer(ask.card, "write_other", true).offered ? decisionReplyTarget(todo, ask, todoAsks) : undefined;
  // Admit one answer synchronously, before React disables the other buttons.
  const ownAdmission = useRef(false);
  const admitted = admission ?? ownAdmission;
  const menu = useMenu();
  const fit = Math.min(options.length, OPTION_ROWS);
  const [focusKeys, setFocusKeys] = useState<string[] | null>(null);
  const choiceList = useRef<HTMLUListElement>(null);
  const keys = trayKeys && !dock && !window.personaDesktop;
  const busy = answering.state === "busy";
  const done = answering.state === "done" || blockedDone;
  const disabled = busy || done || blocked || replyBusy || replyUncertain;
  const showBlockedDismiss = Boolean(onDismiss) && cardOffer(ask.card, "dismiss", true).offered;
  const open = () => openTask(todo.id);


  const answer = (key: string, body: AskAnswer, done: string) => {
    if (disabled || admitted.current || answering.state !== "idle") return;
    admitted.current = true;
    onBusyChange?.(true);
    setAnswering({ state: "busy", key });
    setBlocker(undefined);
    const request = todo.manager ? acceptBrief(todo.id, ask.asked_at, body, todo.manager) : acceptBrief(todo.id, ask.asked_at, body);
    request.then(
      (res) => {
        setAnswering({ state: "done", text: res === "handled" ? t("assistant-brief.handled") : res === "recorded" ? t("assistant-brief.recorded_not_delivered") : res === "pending" ? t("assistant-brief.recorded_pending_delivery") : done });
        onAnswered?.();
        if (res === "handled") void refreshTodos(); // acceptBrief reads them again only when the hub took it
      },
      (e) => {
        // The hub kept the answer but the Agent's computer refused it, nothing typed (#25289): not a failure, and not
        // on its way either. Said on the card with the way to the terminal; the options stay, and choosing again sends
        // the same recorded answer.
        if (recordedRefusal(e)) {
          admitted.current = false;
          onBusyChange?.(false);
          setAnswering({ state: "idle" });
          setBlocker({ ...(dialogBlocker(e) ?? { dialog: "" }), recorded: true });
          if ("option" in body) {
            setRefused({ round: ask.asked_at, choice: body.option });
            onBlockedChoice?.(body.option);
          }
          return;
        }
        admitted.current = false;
        onBusyChange?.(false);
        setAnswering({ state: "idle" });
        // a dialog in the Agent's terminal: said on the card, where the button was pressed, with the way to it
        const b = dialogBlocker(e);
        if (e instanceof ApiError && e.code === "execution_permission_changed") {
          setArmed(null);
          toast(t("assistant-decisionrow.execution_changed"), "error");
        } else if (b) setBlocker(b);
        else toast(t("assistant-decisionrow.failed", { error: errorText(e) }), "error");
      },
    );
  };
  // A step that cannot be undone, or that other people will see, takes two presses: the first arms the option.
  const twoStep = ask.why_owner === "irreversible" || ask.why_owner === "visible_to_others";
  const [armed, setArmed] = useState<number | null>(null);
  const terminal = ask.resume_terminal;
  const openTerminal = () => {
    if (terminal) navigate({ name: "session", mid: terminal.machine_id, sid: terminal.session_id, view: "term" });
  };
  const choose = (o: TodoDecisionOption, i: number) => {
    if (o.execution_permission && i >= fit) {
      navigate({ name: "todos", id: todo.id, manager: todo.manager });
      return;
    }
    const permission = execution.choiceFor(o, i);
    if (permission?.blocked) return;
    if (terminal && ask.terminal_option === o.label) {
      openTerminal();
      return;
    }
    if (twoStep && armed !== i) {
      setArmed(i);
      return;
    }
    const body = permission?.answer ?? { option: o.label };
    answer(`option:${i}`, body, t("assistant-decisionrow.chosen", { option: o.label }));
  };
  const respond = (r: AskResponse) => answer(`response:${r}`, { response: r }, t("assistant-decisionrow.responded"));

  // ⋯: put it aside, then the other ways to answer (#23314); without the aside group, as before. A blocked round takes
  // only its recorded answer again (#25534): no other way to answer it.
  const another: MenuItem[] = kept ? [] : [
    ...(moreItems?.another ?? []),
    ...responses.map((r): MenuItem => ({ key: `response:${r}`, label: t(RESPONSE_LABEL[r]), detail: t(RESPONSE_DETAIL[r]), onSelect: () => respond(r) })),
    ...options.slice(fit).map((o, i): MenuItem => ({
      key: `option:${fit + i}`,
      label: armed === fit + i ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label,
      detail: o.execution_permission ? t("assistant-decisionrow.execution_review") : o.leads_to,
      onSelect: () => choose(o, fit + i),
    })),
  ];
  const aside = moreItems?.aside ?? [];
  const items: MenuItem[] = aside.length
    ? [
      { key: "heading:aside", label: t("assistant-decisionrow.menu_aside"), heading: true, onSelect: () => {} },
      ...aside,
      ...(another.length ? [{ key: "heading:another", label: t("assistant-decisionrow.menu_another"), heading: true, divider: true, onSelect: () => {} }, ...another] : []),
    ]
    : another;
  const fallback = defaultLine(ask);
  // The hub sends the question in pieces (#23329): the headline is the one sentence the card leads with, detail the rest
  // of it. An older manager sends neither and keeps everything glued in question, which is then what the card draws —
  // never both, or the card would say the opening twice (the headline ends in "…", detail starts the sentence again).
  const headline = ask.headline?.trim();
  const question = headline || ask.question || ask.verdict;
  const detail = headline ? ask.detail?.trim() : "";
  const followUp = ask.follow_up_preview?.trim();
  const source = sourceLines(ask, todo.title);
  const [expanded, setExpanded] = useState(false);
  // the review detail's own fold: reset with the round, like the rest of the card
  const [evidenceOpen, setEvidenceOpen] = useState(false);
  // the custom answer opens on request (#23364) and stays open for the round, so nothing typed is ever put away
  const [writing, setWriting] = useState(false);
  // Opening the editor cancels an outstanding confirmation even on touch,
  // where tapping an option need not focus the button or dispatch blur.
  useLayoutEffect(() => {
    if (writing) setArmed(null);
  }, [writing]);
  // A first confirmation press only covers the exact permission the owner just saw.
  useLayoutEffect(() => { setArmed(null); }, [execution.scope, execution.choices]);
  useLayoutEffect(() => {
    setExpanded(false);
    setEvidenceOpen(false);
    setWriting(false);
    setArmed(null);
    setFocusKeys(null);
  }, [todo.id, ask.asked_at]);
  const activeKeys = focusKeys?.length === fit ? focusKeys : null;
  const focusedChoice = activeKeys?.indexOf("↵") ?? null;
  const defaultChoice = keys && !writing && !disabled && armed === null && recommended
    ? options.slice(0, fit).indexOf(recommended) : -1;
  const shortcuts = activeKeys ?? decisionKeys(fit, defaultChoice);
  // The hub appends "Earlier decision"/"What changed" to the detail (server decisionbrief.WithContext); lift them
  // out so the owner reads the new fact before the review log.
  const body = useMemo(() => parseDecisionBody(detail || (!headline ? question : "")), [detail, headline, question]);
  // A legacy record sends no headline or detail: its context was lifted out of question, so the question area draws
  // only the main text and DecisionContext shows the two blocks once.
  const questionText = !detail && !headline && (body.newContext || body.priorDecision) ? body.evidence || question : question;
  const questionClamp = useClamped<HTMLDivElement>(expanded, "y", questionText);
  const backgroundClamp = useClamped<HTMLParagraphElement>(expanded, "y", ask.background);
  const evidence = detail ? body.evidence : "";
  const machines = [...new Set(todo.agents?.filter((agent) => !agent.dismissed_at).map((agent) => agent.machine_id))];
  const mediaMachine = machines.length === 1 ? machines[0] : undefined;
  const assistant = useStore((s) => s.assistant);
  const sourceConversation = ask.from?.conversation;
  const sourceRow = assistant?.conversations.find((row) => row.session_id === sourceConversation);
  // A quotation belongs to its conversation's computer, not necessarily the task executor's.
  const sourceMachine = sourceConversation && sourceConversation === assistant?.main
    ? assistant?.main_machine_id || assistant?.machine_id
    : sourceRow?.machine_id;
  const longQuestion = questionText.length > 2000;
  const longBackground = (ask.background?.length ?? 0) > 2000;
  // Needs-you keeps the owner's selected direct prose/source layout; the dock over an Agent's
  // composer stays compact and puts the hub's detail and provenance behind Details.
  const direct = !dock;
  const questionCut = direct ? longQuestion && questionClamp.cut : questionClamp.cut;
  const backgroundCut = direct ? longBackground && backgroundClamp.cut : backgroundClamp.cut;
  const canExpand = expanded || questionCut || backgroundCut || Boolean(followUp) || Boolean(!direct && (evidence || source.length));
  // what makes it the owner's call, in the decision queue's words (todos.decision_queue_*)
  const mark = ask.why_owner === "irreversible" ? t("assistant-decisionrow.irreversible") : ask.why_owner === "visible_to_others" ? t("assistant-decisionrow.visible_to_others") : "";

  return (
    <div data-needs-row={rowKey} data-decision-row={ask.why_owner || ""} className={cx("@container/decision flex min-w-0 flex-col gap-1.5 px-3 py-2.5 [[data-assistant-tray=needs]_&]:bg-transparent [[data-assistant-tray=needs]_&]:shadow-none", dock ? "rounded-card bg-surface shadow-card" : "rounded-control bg-field")}>
      {!hideTitle && <CardHead word={t("assistant-tasks.review_needs_user")} name={todo.title} onName={open} nameTitle={t("assistant-brief.open_row", { title: todo.title })} right={collapse} wrapName={!collapse} />}
      <div ref={questionClamp.ref} data-decision-question className={`text-card-title leading-snug font-semibold select-text whitespace-pre-wrap [overflow-wrap:anywhere] [[data-assistant-tray=needs]_&]:text-[13.5px] [[data-assistant-tray=needs]_&]:font-medium${expanded || direct && !longQuestion ? "" : direct ? " line-clamp-[30]" : " line-clamp-2"}`}>
        <DecisionContent text={questionText} mid={mediaMachine} format="inline" />
      </div>
      {/* the owner's way in and the risk, directly under the decision itself: seen in the first second */}
      {(ask.link || ask.links?.length || mark || canExpand) && (
        <div data-decision-links className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          <EvidenceLinks ask={ask} todoId={todo.id} chip={dock ? "field" : "surface"} />
          {mark && (
            <span data-decision-mark={ask.why_owner} className="inline-flex shrink-0 items-center gap-1 rounded-full bg-orange-tint px-2 py-0.5 text-label font-medium text-orange">
              <Icon name={ask.why_owner === "irreversible" ? "warning" : "users"} size={12} className="shrink-0" />
              {mark}
            </span>
          )}
          {canExpand && (
            // the card's own fold (ui/Disclosure): "Details", "Hide details" once open
            <DisclosureButton kind="details" open={expanded} onToggle={() => setExpanded((v) => !v)} testId="decision-expand" className="shrink-0" />
          )}
        </div>
      )}
      <DecisionContext body={body} mid={mediaMachine} />
      {direct ? (
        <DecisionEvidence body={{ ...body, evidence }} mid={mediaMachine} open={evidenceOpen} onToggle={() => setEvidenceOpen((v) => !v)} />
      ) : (
        expanded && evidence && (
          <div data-decision-detail className="text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]">
            <DecisionContent text={evidence} mid={mediaMachine} />
          </div>
        )
      )}
      {(direct || expanded) && source.length > 0 && (
        <div data-decision-source className="flex min-w-0 flex-col gap-0.5">
          {!direct && <span className="text-submeta font-medium text-ink-3">{t("assistant-decisionrow.source_head")}</span>}
          {source.map((line, i) => (
            <span key={i} className="text-label leading-snug text-ink-2 [overflow-wrap:anywhere]"><DecisionContent text={line} sourceText={ask.from?.message} mid={ask.from ? sourceMachine : mediaMachine} format="inline" /></span>
          ))}
        </div>
      )}
      {/* an older manager sends no fields, only the line it glued together */}
      {(direct || expanded) && source.length === 0 && ask.background && (
        <p ref={backgroundClamp.ref} data-decision-background className={`text-label leading-snug whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]${expanded || direct && !longBackground ? "" : direct ? " line-clamp-[30]" : ""}`}>
          <DecisionContent text={ask.background} sourceText={ask.from?.message} mid={ask.from ? sourceMachine : mediaMachine} format="inline" />
        </p>
      )}
      {/* what an option would post to a group, and where: the very thing the "visible to others" chip warns about */}
      {(direct || expanded) && followUp && (
        <div data-decision-follow-up className="flex min-w-0 flex-col gap-0.5 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
          <span className="flex items-center gap-1.5 text-submeta font-medium text-ink-3">
            <Icon name="send" size={11} className="shrink-0" />
            {t("assistant-decisionrow.follow_up_head")}
          </span>
          <span className="text-label leading-snug whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]">{followUp}</span>
        </div>
      )}
      <DecisionVisualEvidence key={ask.asked_at} ask={ask} todo={todo} />
      {/* held for the briefing (#5803): nothing was pushed for it, which is why it did not ring */}
      {!hideBriefingMark && ask.for_briefing && answering.state !== "done" && !replyDone && <BriefingMark />}
      {ask.response && answering.state !== "done" && !replyDone && (
        <p data-decision-response={ask.response} className="truncate text-label text-ink-2">
          {t("assistant-decisionrow.responded")}
        </p>
      )}
      {terminal && !ask.terminal_option && !kept && answering.state !== "busy" && !replyDone && (
        <Button tone="secondary" onClick={openTerminal}>{t("assistant-decisionrow.open_terminal")}</Button>
      )}
      {blocker && !kept && !replyDone && (
        <div data-decision-blocked role="alert" className="flex min-w-0 items-center gap-2 rounded-control bg-orange-tint px-2.5 py-1.5 text-label text-orange">
          <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            {blocker.recorded && <span data-decision-recorded className="block">{t("assistant-brief.recorded_refused")}</span>}
            {(blocker.dialog || !blocker.recorded) && (blocker.dialog ? t("assistant-decisionrow.dialog_open", { dialog: blocker.dialog }) : t("assistant-decisionrow.dialog_open_unnamed"))}
          </span>
          {blocker.mid && blocker.sid && (
            <Button tone="secondary" onClick={() => navigate({ name: "session", mid: blocker.mid!, sid: blocker.sid!, view: "term" })} className="shrink-0">
              {t("assistant-decisionrow.open_terminal")}
            </Button>
          )}
        </div>
      )}
      {secondOpinionOn && answering.state !== "done" && !replyDone && (
        <div data-decision-second-opinion className="flex min-w-0 flex-col gap-1.5">
          {!secondOpinionOpen ? (
            <div className="flex items-center">
              <Button tone="quiet" disabled={disabled} onClick={() => setSecondOpinionOpenKey(secondOpinionTarget)} className="whitespace-nowrap">
                {t("assistant-second-opinion.trigger")}
              </Button>
            </div>
          ) : (
            <Suspense fallback={<Loading />}>
              <SecondOpinionPanel
                key={secondOpinionTarget}
                kind="decision"
                decision={{ todo, ask }}
                manager={todo.manager}
                onClose={() => setSecondOpinionOpenKey(null)}
              />
            </Suspense>
          )}
        </div>
      )}
      <div className="flex min-w-0 flex-col gap-1.5">
      {answering.state === "done" ? (
        <p data-decision-done className="text-label text-ink-2 [overflow-wrap:anywhere]" title={answering.text}>
          {answering.text}
        </p>
      ) : (
        <>
          {/* the round's answer is recorded but its Agent's computer refused it (#25490): said as that, with sending it
              again, dismissing it to the supervisor (#34424), and the way to the terminal that holds it */}
          {kept && !replyDone && (blockedDone ? (
            <p data-decision-done className="text-label text-ink-2 [overflow-wrap:anywhere]" title={t("assistant-brief.recorded_not_delivered")}>
              {t("assistant-brief.recorded_not_delivered")}
            </p>
          ) : (
            <div data-decision-kept className="flex min-w-0 flex-col gap-1.5 pt-0.5">
              <p role="status" className="rounded-control bg-orange-tint px-2.5 py-1.5 text-label text-orange [overflow-wrap:anywhere]">
                {t("todos.ask_blocked", { option: kept })}
                {blocker?.dialog && <span className="block">{t("assistant-decisionrow.dialog_open", { dialog: blocker.dialog })}</span>}
              </p>
              <div className="flex min-w-0 flex-wrap items-center gap-2">
                <Button tone="primary" icon="send" className="touch-hit" busy={busy && answering.key === "resend"} disabled={disabled} onClick={() => answer("resend", { option: kept }, t("assistant-decisionrow.chosen", { option: kept }))}>
                  {t("todos.ask_resend")}
                </Button>
                {blocker?.mid && blocker.sid ? (
                  <Button tone="secondary" className="touch-hit" onClick={() => navigate({ name: "session", mid: blocker.mid!, sid: blocker.sid!, view: "term" })}>{t("assistant-decisionrow.open_terminal")}</Button>
                ) : terminal ? (
                  <Button tone="secondary" className="touch-hit" onClick={openTerminal}>{t("assistant-decisionrow.open_terminal")}</Button>
                ) : null}
                {showBlockedDismiss && (
                  <Button tone="quiet" className="touch-hit" busy={dismissingBlocked} disabled={disabled} onClick={onDismiss}>
                    {t("tasks-core.ask_dismiss")}
                  </Button>
                )}
              </div>
            </div>
          ))}
          {!kept && !replyDone && options.length > 0 && (
            <ul ref={choiceList} data-choice-list={keys || undefined} onKeyDown={keys ? moveDecisionFocus : undefined}
              className="group/choices flex min-w-0 flex-col gap-1.5 pt-0.5">
              {options.slice(0, fit).map((o, i) => {
                const permission = execution.choiceFor(o, i);
                const isArmed = armed === i;
                const filled = isArmed || (o === primaryExecution && !permission?.blocked);
                const isRecommended = o === recommended;
                const isDefault = i === defaultChoice;
                const showKey = keys && !disabled && !permission?.blocked && (!isArmed || focusedChoice === i);
                const hint = shortcuts[i];
                return (
                  <li key={i} className={cx("flex min-w-0 [[data-assistant-tray=needs]_&]:border-t [[data-assistant-tray=needs]_&]:border-line", permission && "flex-col gap-2 pt-2")}>
                    {permission && <ExecutionPermission key={permission.key} choice={permission} disabled={disabled} />}
                    <button
                      type="button"
                      aria-describedby={permission?.id}
                      disabled={disabled || permission?.blocked}
                      title={isRecommended ? t("assistant-decisionrow.choose_recommended", { option: o.label, title: todo.title }) : t("assistant-decisionrow.choose", { option: o.label, title: todo.title })}
                      data-choice-index={keys ? i : undefined}
                      data-choice-arrow={showKey && (hint === "↑" || hint === "↓") ? hint : undefined}
                      data-choice-default={isDefault || undefined}
                      aria-keyshortcuts={keys && !disabled && !permission?.blocked ? String(i + 1) : undefined}
                      onFocus={keys ? () => {
                        setFocusKeys(decisionKeys(fit, i, shortcuts));
                        if (armed !== null && armed !== i) setArmed(null);
                      } : undefined}
                      onBlur={keys ? (event) => {
                        if (!(event.relatedTarget instanceof Node) || !choiceList.current?.contains(event.relatedTarget)) setFocusKeys(null);
                        if (isArmed) setArmed(null);
                      } : undefined}
                      onClick={() => choose(o, i)}
                      className={cx(
                        "flex min-h-11 w-full min-w-0 items-center gap-2.5 rounded-control px-3 py-1.5 text-left transition-colors disabled:opacity-45 @max-md/decision:py-2.5",
                        keys && "focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent",
                        filled ? "bg-ink text-surface enabled:hover:opacity-90" : cx(dock ? "bg-field" : "bg-surface", "enabled:hover:bg-hover [[data-assistant-tray=needs]_&]:bg-transparent [[data-assistant-tray=needs]_&]:enabled:hover:bg-hover", isRecommended && "ring-2 ring-inset ring-status-needs [[data-assistant-tray=needs]_&]:@md/decision:ring-0"),
                      )}
                    >
                      {keys && (
                        <span aria-hidden data-choice-number={i + 1}
                          className={cx("inline-flex size-5 shrink-0 items-center justify-center rounded-full text-label font-medium tabular-nums",
                            !permission && "self-start",
                            filled ? "bg-surface/20" : focusedChoice === i ? "bg-accent/10 text-accent-ink" : "bg-inset text-ink-2")}>
                          {i + 1}
                        </span>
                      )}
                      {/* the effect sits beside the label when the whole sentence fits there, else it moves to the next line whole;
                          never cut: seeing what an option does before pressing it is the point of the row (#23243) */}
                      <span className="flex min-w-0 flex-1 flex-col gap-y-0.5 @md/decision:flex-row @md/decision:flex-wrap @md/decision:items-baseline @md/decision:gap-x-2.5 [[data-assistant-tray=needs]_&]:flex-col [[data-assistant-tray=needs]_&]:items-start">
                        <span className="min-w-0 max-w-full text-meta font-semibold [overflow-wrap:anywhere] [[data-assistant-tray=needs]_&]:@md/decision:text-[12.5px] [[data-assistant-tray=needs]_&]:@md/decision:font-medium">
                          <span data-decision-option={i} data-decision-armed={isArmed ? "" : undefined}>
                            {isArmed ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label}
                          </span>
                          {isRecommended && !isArmed && <RecommendedTag />}
                        </span>
                        {!permission && o.leads_to && (
                          <span data-decision-leads className={cx("min-w-0 grow text-label [overflow-wrap:anywhere]", isArmed ? "opacity-80" : "text-ink-2")}>
                            {o.leads_to}
                          </span>
                        )}
                      </span>
                      {showKey && (
                        <kbd aria-hidden data-choice-key={i + 1}
                          className={cx("inline-flex size-5 shrink-0 items-center justify-center rounded-chip border font-sans text-label font-medium empty:invisible pointer-coarse:hidden pointer-coarse:group-has-focus-visible/choices:inline-flex pointer-coarse:group-focus-visible/question:inline-flex",
                            isDefault && focusedChoice === null && "invisible group-focus/question:visible",
                            filled ? "border-current/30 bg-surface/10" : "border-line bg-inset text-ink-2")}>
                          {hint}
                        </kbd>
                      )}
                      {/* The send icon would look like an Up shortcut beside a focused choice. */}
                      {busy && answering.key === `option:${i}` ? <Spinner /> : isArmed && !showKey && <Icon name="up" size={14} className="shrink-0" />}
                    </button>
                  </li>
                );
              })}
            </ul>
          )}
          {replyTarget && !kept && !writing && !replyDone && !replyBusy && !replyUncertain && (
            <button
              type="button"
              data-decision-write
              onClick={() => setWriting(true)}
              disabled={busy || blocked}
              className="touch-hit flex min-h-11 w-full min-w-0 items-center gap-2.5 rounded-control px-3 py-1.5 text-left text-meta font-medium text-ink-2 transition-colors enabled:hover:bg-hover enabled:hover:text-ink disabled:opacity-45 [[data-assistant-tray=needs]_&]:text-[12.5px]"
            >
              <Icon name="pencil" size={14} className="shrink-0" />
              {t("assistant-decisionrow.write_another")}
            </button>
          )}
          {replyTarget && !kept && (writing || replyDone || replyBusy || replyUncertain) && (
            <DecisionReply
              autoFocus={writing}
              onClose={() => {
                setWriting(false);
                if (keys && document.activeElement === document.body) {
                  choiceList.current?.closest<HTMLElement>("[data-choice-start]")?.focus({ preventScroll: true });
                }
              }}
              key={`${todo.id}:${ask.asked_at}`}
              id={replyId}
              todo={todo}
              ask={ask}
              target={replyTarget}
              admission={admitted}
              disabled={busy || (blocked && !replyBusy)}
              onBusyChange={(next) => {
                setReplyBusyRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev));
                onBusyChange?.(next);
              }}
              onUncertainChange={(next) =>
                setReplyUncertainRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev))
              }
              onFocus={() => setBlocker(undefined)}
              onAnswered={() => {
                setReplyDoneRound(ask.asked_at);
                onAnswered?.();
              }}
            />
          )}
          {!replyDone && (fallback || ask.cost_of_waiting || items.length > 0) && (
            <div data-decision-footer className="flex min-w-0 flex-wrap items-start gap-2 @md/decision:flex-nowrap @md/decision:items-center">
              {(fallback || ask.cost_of_waiting) && (
                <p className="flex min-w-0 basis-full items-start gap-1 text-label text-ink-2 [overflow-wrap:anywhere] @md/decision:flex-1">
                  <Icon name="clock" size={12} className="mt-0.5 shrink-0 text-ink-3" />
                  <span className="min-w-0">
                    {fallback && <span data-decision-default={ask.default}>{fallback}</span>}
                    {fallback && ask.cost_of_waiting ? t("assistant-decisionrow.separator") : ""}
                    {ask.cost_of_waiting && <span data-decision-cost>{t("assistant-decisionrow.cost", { cost: ask.cost_of_waiting })}</span>}
                  </span>
                </p>
              )}
              {items.length > 0 && (
                <IconButton icon="more" label={t("assistant-decisionrow.more")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={disabled} size={32}
                  className="ml-auto @max-md/decision:min-h-11 @max-md/decision:min-w-11" />
              )}
            </div>
          )}
        </>
      )}
      </div>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={264} items={items} />}
    </div>
  );
}
