// The unified entry in the assistant's conversation (docs/assistant/unified-entry.md; iOS Views/Assistant/Tasks): the plan card,
// task cards that follow their agents, the hub's lines (answered, routed; receipts, reviews and reports are not drawn,
// #8237), the "Today" card, message cards about
// a task, quick results, the action bar above the composer and the route chip. The trays' rows, a row's actions, the
// dock and the tasks' questions are in TaskRows.tsx, which only lazy parts load: the chat reaches this file from the
// first screen, so nothing here may import it.
import { lazy, memo, Suspense, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, Component, type ErrorInfo, type ReactNode } from "react";
import { assistantEntries, entryStatus } from "../../lib/assistant-entries";
import { withTrayFinished, withTrayRunning } from "../../lib/conversation-tray";
import { tellHubOfKeptRestores } from "../../lib/todo-restore";
import {  type TaskCardMetadata } from "../../lib/task-cards";
import { directUserInteraction, directUserWaiting, projectDirectWaiting, takeDirectWaitingRequest } from "../../lib/direct-waiting";
import { useRestoredTodos } from "../../lib/todo-restore";
import { parkedTaskRoots } from "../../lib/parked-task-roots";
import { useClearedFinished } from "../../lib/finished-cleared";
import { reviewReportLab, subscribeReviewReportLab } from "../../lib/labs";
import {
  answeredItems,
  cardFiled,
  cardSent,
  dayLabel,
  field,
  feedNotice,
  getFeedState,
  itemPlan,
  relayedAnswer,
  relayedAnswerSummary,
  sentByPersona,
  routeTodoId,
  setRoute,
  useFeed,
  type FeedItem,
  type QuickResult,
  type TaskPlan,
  type TodayBody,
} from "../../lib/feed";
import { mostUrgentAgent, taskNow, todoSupervisorLabel, type Todo, type TodoStatus, activeSubtaskStatus } from "../../lib/todos";
import { hasActiveAgentWork } from "../../lib/todo-triage";
import { openTask } from "../../lib/handoff";
import { navigate } from "../../lib/router";
import { plainMarkdown } from "../../lib/plain-markdown";
import { sameManager } from "../../lib/manager-choice";
import { LiveCard } from "../../ui/AssistantCard";
import { conversationCards, useCards } from "../../lib/assistant-view-store";
import { onSummaryTrayRequest, openedSummary, requestSummaryTray, summaryCard, summaryCount, summaryIsNew } from "../../lib/summary-card";
import { pinnedInk } from "../extensions/pinned-look";
import type { AssistantView } from "../../lib/extension-wire";
import { getState, taskSessionLookup, useStore, type State } from "../../lib/store";
import type { AgentState, Interaction, Item, Machine, Session } from "../../lib/types";
import { Button, Collapse, cx, Loading } from "../../ui/atoms";
import { StatusMark } from "../../ui/StatusMark";
import { ErrorNotice } from "../../ui/ErrorNotice";
import { Icon } from "../../ui/icons";
import { useSidewaysRow } from "../../ui/use-sideways-row";

// A morning/evening briefing card (views/assistant/Brief.tsx) loads with the first `brief` item, not with the first
// screen; a task's open acceptance ask loads its AcceptRow through NeedsYouPart (TaskDecision.tsx already imports it).
const BriefCard = lazyPage(() => import("./Brief").then((m) => m.BriefCard));
// A plan task's brief (#3822) comes with the first plan card that has one, as the decision row does.

// A decision's row comes with the tray's first decision, not with the first screen (startup-preload's budget); the
// same chunk has a suggested rule's line (#5802), which comes with the first card that carries one, and a task whose
// Agent did not start (#10365), which comes with the first such row.
export const NeedsYouPart = lazy(() => import("./TaskDecision"));
/** The suggested rule's line of a card, drawn right after it; nothing for a card without the field, unless Always
 *  was answered on it here (the line then says what was made, though the hub sent the card again without the field). */
const ruleLine = (of: RuleCard) => (of.suggestion || underCard.made?.has(of.id!)) && <Suspense fallback={null}><NeedsYouPart rule={of} /></Suspense>;
underCard.line = ruleLine;
import { SentLine } from "./Sent";
import { HandoffCard, HandoffFeedRun, InboxForwardFeedLine, isInboxAutoForward } from "./Handoff";
import {  useShownManager } from "../../lib/manager-choice";
import { underCard } from "../chat/under-card";
import type { RuleCard } from "../../lib/rule-suggestion";
import { stateOf } from "../../lib/format";
import { formatDate, formatList, formatNumber, t } from "../../i18n";
import {} from "../../lib/compatibility";
import { reportBoundary } from "../../lib/error-hook";
import { reloadCardChunk } from "../../lib/card-chunk-reload";
import { isChunkError } from "../PageBoundary";
import { interactionAskLine, useInbox, useInboxRoster } from "../../lib/inbox";
import { conversationWrapUps } from "../../lib/wrap-ups";
import { useScope } from "../../lib/current-assistant";
import { answeredLookup, answeredSessions } from "./answered-lookup";
import { lazyPage } from "../../lib/lazy-page";
import type { RootOverlay } from "../shell/root-overlays";
const AssistantPlanCard = lazyPage(() => import("./AssistantPlanCard").then((m) => m.PlanCardView));
const PlanHandoffs = lazyPage(() => import("./HandoffGroup").then((m) => m.PlanHandoffs));
const LoadedTodayCard = lazyPage(() => import("./TodayCard").then((m) => m.TodayCardView));
import { hasDeferredPlanTasks, type TaskWorkspace } from "../../lib/feed";
import {} from "../chat/Ultracode";
export const ParkedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.ParkedTaskRows));
export const FinishedTasks = lazyPage(() => import("./ParkedTaskRow").then((m) => m.FinishedTaskRows));
import {} from "../../lib/times";
import { useStoreRows } from "../../lib/store-rows";
import { decisionKey, type DecisionCard } from "../../lib/decision-pager";
import type { DecisionScroll } from "./decision-scroll";
import { requestHome, requestHomeMachine } from "../../lib/child-sessions";
import type { WaitReason } from "../../lib/state-labels";
import { waitOf } from "../../lib/todo-wait-reason";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { useCloseOnBack } from "../../lib/back-close";
import { NARROW, PHONE, useMedia } from "../../lib/viewport";
import { projectConversationTaskTray } from "./conversation-task-tray-placements";

/** A card chunk that cannot load gets its own Retry instead of reaching the route's PageBoundary. The stateful card
 *  wrappers stay outside this boundary, so retrying keeps their local choices. */
export class AssistantCardBoundary extends Component<{ kind: "plan" | "today"; id?: string; children: ReactNode }, { error: unknown }> {
  state = { error: null as unknown };
  failures = 0;
  static getDerivedStateFromError(error: unknown) { return { error }; }
  componentDidCatch(error: unknown, info: ErrorInfo) {
    const chunk = isChunkError(error);
    reportBoundary(error, `assistant_${this.props.kind}_card`, chunk, info.componentStack);
    if (chunk && this.failures++) reloadCardChunk(`assistant-card-chunk-reload:${this.props.kind}:${this.props.id ?? "default"}`);
  }
  render() {
    if (this.state.error) {
      return <ErrorNotice role="alert" message={t("chat-fulltext.failed")}
        actions={<Button size="sm" onClick={() => this.setState({ error: null })}>{t("app.retry")}</Button>} />;
    }
    return this.props.children;
  }
}

// ── what a task is now ──

export function useTaskLookup() {
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const taskRows = useStore((s) => s.taskRows);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  return useMemo(() => answeredLookup(taskSessionLookup({ sessions, sessionSummaries, taskRows }), interactions, answered),
    [sessions, sessionSummaries, taskRows, interactions, answered]);
}

// The cards in the conversation do not take the whole session list, the pending cards or the machines: their store
// selectors work out what each one draws (its status, lead agent, question, place), so a push about another agent
// gives back the same strings and objects (the sessions delta keeps an unchanged session's object) and useStore's
// shallow compare skips the render. A push about its own agent, card or machine still draws it again.

/** What a task is now, from the store: its status and its lead agent. */
function taskNowIn(s: State, todo: Todo, plans: Record<string, TaskPlan>): TaskNow {
  const lookup = answeredLookup(taskSessionLookup(s), s.interactions, s.answered);
  let status = statusOf(todo, lookup, plans);
  if (status === "not_started" && !todo.done_at) {
    const rolled = activeSubtaskStatus(todo.id, s.todos, lookup);
    if (rolled) status = rolled;
  }
  return { status, lead: mostUrgentAgent(todo, lookup)?.session, wait: waitOf(todo, status, lookup), active: hasActiveAgentWork(todo, lookup), supervisorLabel: todoSupervisorLabel(todo, status, lookup) };
}

/** A task's status, lead agent and, while it waits, what it waits on (#11090, lib/todo-wait-reason.ts waitOf). */
export type TaskNow = { status: TodoStatus; lead?: Session; wait?: WaitReason; active: boolean; supervisorLabel?: string };

/** A task's status and lead agent (undefined without the task). */
export function useTaskNow(todo: Todo | undefined): TaskNow | undefined {
  const plans = useFeed((s) => s.plans);
  return useStore((s) => (todo ? taskNowIn(s, todo, plans) : undefined));
}

export function useTodo(id: string | undefined, manager?: string): Todo | undefined {
  return useStore((s) => (id ? s.todos.find((t) => t.id === id && (!manager || sameManager(t.manager, manager))) : undefined));
}

/** A task's status, failed too when a hub from before #1077 left it open and only its plan says the start failed. */
export const statusOf = entryStatus;

/** The task's state as an agent state, for its dot and tone. `starting`: a not-started task's Agent is being started
 *  (startInFlight); one nobody dispatched is still, as on the To-dos page (#7552). */
function dotState(st: TodoStatus, starting = true): AgentState {
  return st === "needs_you" || st === "interrupted" ? "needs_you" : st === "usage_limit" ? "idle" : st === "working" || st === "waiting" || (st === "not_started" && starting) ? "working" : st === "unread" ? "unread" : st === "follow_up" ? "idle" : "offline"; // done, failed, not started
}

function TaskMark({ status, size = 9, starting }: { status: TodoStatus; size?: number; starting?: boolean }) {
  if (status === "usage_limit") return <Icon name="clock" size={size + 4} stroke={2.4} className="text-orange" />;
  if (status === "waiting") return <Icon name="clock" size={size + 4} stroke={2.4} className="text-ink-2" />;
  if (status === "failed" || status === "interrupted") return <Icon name="info" size={size + 4} stroke={2.4} className="text-red" />;
  if (status === "done" || status === "unread")
    return <Icon name="check" size={size + 4} stroke={2.4} className={status === "done" ? "text-ink-3" : "text-green"} />;
  return <StatusMark state={dotState(status, starting)} />;
}

/** Where a task runs: machine · folder · agent. `machines` and `plans` default to the stores' own; a selector passes
 *  them in, so what it reads is what it depends on. */
function place(todo: Todo, lead?: Session, machines: Machine[] = getState().machines, plans: Record<string, TaskPlan> = getFeedState().plans): string {
  const a = (todo.agents ?? []).find((x) => !x.released_at) ?? todo.agents?.[0];
  const parts: string[] = [];
  const machineName = (id: string) => machines.find((m) => m.id === id)?.name ?? id;
  if (a) {
    parts.push(machineName(a.machine_id));
    if (a.cwd) parts.push(a.cwd.split("/").filter(Boolean).at(-1) ?? a.cwd);
  } else {
    // No agent (yet, or ever): where the plan meant it to run.
    const planned = todo.plan_id ? plans[todo.plan_id]?.tasks.find((t) => t.todo_id === todo.id) : undefined;
    if (planned) {
      if (planned.machine) parts.push(machineName(planned.machine));
      parts.push(planned.cwd.split("/").filter(Boolean).at(-1) ?? planned.cwd);
    }
  }
  if (lead?.agent) parts.push(lead.agent);
  return parts.join(" · ");
}

function since(iso?: string): string | undefined {
  if (!iso) return undefined;
  const m = Math.max(0, Math.floor((Date.now() - Date.parse(iso)) / 60000));
  if (m < 1) return t("assistant-tasks.just_started");
  if (m < 60) return t("assistant-tasks.minutes", { count: m });
  return m % 60 ? t("assistant-tasks.hours_minutes", { hours: Math.floor(m / 60), minutes: m % 60 }) : t("assistant-tasks.hours", { count: m / 60 });
}

/** What a task's lead agent says or does now, in a line (lib/todos taskNow): its words, or the step it is on. */
export function progressOf(lead: Session | undefined) {
  const now = taskNow(lead, !!lead && stateOf(lead) === "working");
  return now && { text: now.kind === "words" ? plainMarkdown(now.text) : now.text, for: now.kind === "step" ? since(now.since) : undefined };
}

/** The user card a task's agents wait on: its lead agent's first, else any of its other active agents'. */
export function taskInteraction(todo: Todo, interactions: Interaction[], lead?: Session): Interaction | undefined {
  // A card of a folded child belongs to its parent too (#5120).
  const direct = (ix: Interaction, mid: string, sid: string) => ix.machine_id === mid && ix.session_id === sid;
  const folded = (ix: Interaction, mid: string, sid: string) => requestHomeMachine(ix) === mid && requestHome(ix) === sid;
  const owned = interactions.filter((ix) => !ix.delegating && !ix.mirror_of);
  return (lead && (owned.find((ix) => direct(ix, lead.machine_id, lead.session_id))
    ?? owned.find((ix) => folded(ix, lead.machine_id, lead.session_id)))) ??
    owned.find((ix) => todo.agents?.some((a) => !a.released_at && (direct(ix, a.machine_id, a.session_id) || folded(ix, a.machine_id, a.session_id))));
}

/** What a waiting task needs, in a line (#3301): "Has a question: which framework?", "Waiting for your approval: swift test", "Plan awaiting approval", the words
 *  the to-dos page's agent rows use; undefined without a card. */
export function taskAsk(ix: Interaction | undefined): string | undefined {
  if (!ix) return undefined;
  const kicker =
    ix.kind === "plan" ? t("todos.kicker_plan") : ix.kind === "permission" ? t("todos.kicker_permission") : ix.kind === "screen" ? t("todos.kicker_screen") : ix.kind === "elicitation" ? t("todos.kicker_elicitation") : t("todos.kicker_question");
  const ask = interactionAskLine(ix);
  return ask ? `${t("todos.kicker_line", { kicker })}${ask}` : kicker;
}

// ── the plan card ──

// Keep the existing arbitrary font sizes in this baseline-covered file as the implementations move to new chunks.
const PLAN_NUMBER_CLASS = "text-[11px]";
const PLAN_REMEMBER_CLASS = "text-[12.5px]";

export function PlanCard({ plan }: { plan: TaskPlan }) {
  const [remember, setRemember] = useState(false);
  const [scheduleGrant, setScheduleGrant] = useState(false);
  const [editing, setEditing] = useState(false);
  const [ultraChoice, setUltraChoice] = useState<Record<number, boolean>>({});
  const [workspaceChoice, setWorkspaceChoice] = useState<Record<number, TaskWorkspace>>({});
  return <AssistantCardBoundary kind="plan" id={plan.id}><Suspense fallback={null}>
    <AssistantPlanCard
      plan={plan}
      remember={remember}
      scheduleGrant={scheduleGrant}
      editing={editing}
      ultraChoice={ultraChoice}
      workspaceChoice={workspaceChoice}
      setRemember={setRemember}
      setScheduleGrant={setScheduleGrant}
      setEditing={setEditing}
      setUltraChoice={setUltraChoice}
      setWorkspaceChoice={setWorkspaceChoice}
      numberClass={PLAN_NUMBER_CLASS}
      rememberClass={PLAN_REMEMBER_CLASS}
      rule={ruleLine(plan)}
    />
  </Suspense></AssistantCardBoundary>;
}

// ── the hub's lines ──

// Memoized: the chat re-renders on every streamed item and session push, while an item keeps its identity until its body
// changes (mergeInto); the plan, todo and "Later" it shows come through its own selectors.
export const FeedLineView = memo(function FeedLineView({ item, simplified = false }: { item: FeedItem; simplified?: boolean }) {
  const plan = useFeed((s) => (item.kind === "plan" && item.ref ? s.plans[item.ref] : undefined));
  const isLater = useFeed((s) => !!s.later[item.id]);
  const title = useStore((s) => s.todos.find((todo) => todo.id === item.ref)?.title) ?? t("assistant-tasks.task_fallback");
  const known = useStore((s) => s.todos.some((t) => t.id === item.ref));
  // the computer of the Agent a message started for its task (#4754): from the hub's line, else (a hub before it said) the to-do's
  const newAgent = item.kind === "routed" ? field(item, "new_agent") : undefined;
  const newAgentMachine = useStore((s) => (newAgent ? s.todos.find((x) => x.id === item.ref)?.agents?.find((a) => a.session_id === newAgent)?.machine_id : undefined));
  // how a task goes on (its receipts, its Agent's reports, its reviews) is its row in Needs you / In progress, never a
  // card in the chat (#8237; displayLines leaves them out too)
  if (item.kind === "receipt" || item.kind === "review" || item.kind === "report") return null;
  if (simplified) {
    // the Agents a dispatch handed work to, a card each that opens its page (#5096, cindy's hand-off card); never the
    // whole In progress tray (#3700)
    // a plan not started yet is its card where it was made, Start / Edit / Dismiss included, as on iOS (FeedLine,
    // #8193); it is in the Needs you tray as well. The item's own body draws it when the store has none (a missed event).
    if (item.kind === "plan") {
      const shown = plan ?? itemPlan(item);
      if (!shown) return null;
      return shown.state === "started" && !hasDeferredPlanTasks(shown) ? <Suspense fallback={null}><PlanHandoffs plan={shown} since={item.at} groupKey={item.id} /></Suspense> : <PlanCard plan={shown} />;
    }
    if (item.kind === "task") return <HandoffFeedRun items={[item]} />;
    if (item.kind === "message" && !cardSent(item) && !cardFiled(item)) return null;
  }
  switch (item.kind) {
    case "answered":
      return <AnsweredLine item={item} title={title} onOpenTask={known && item.ref ? () => openTask(item.ref!) : undefined} />;
    case "routed":
      // Persona's own message to the task's agent is folded, never the user's bubble (#1542)
      if (sentByPersona(item)) {
        const open = known && item.ref ? () => openTask(item.ref!) : undefined;
        if (isInboxAutoForward(item)) return <InboxForwardFeedLine item={item} title={title} onOpenTask={open} />;
        return <SentLine item={item} title={title} onOpenTask={open} />;
      }
      // Hub-relayed answers to decision/conclusion/acceptance cards render as a compact expandable capsule (#19825)
      if (relayedAnswer(item)) return <AnsweredLine item={item} title={title} onOpenTask={known && item.ref ? () => openTask(item.ref!) : undefined} />;
      // what the user said straight to the task (its card's Message); interrupted: from a hub before #1542
      return (
        <div className="flex flex-col gap-2">
          <div className="flex flex-col items-end gap-1 pl-10">
            <span className="inline-flex items-center gap-1 text-label font-medium text-accent">
              <Icon name={item.body?.interrupted === true ? "stop" : "send"} size={11} />
              {item.body?.interrupted === true ? t("assistant-tasks.said_to_interrupting", { title }) : t("assistant-tasks.say_to", { title })}
            </span>
            <div className="rounded-[18px] bg-field px-3.5 py-2 text-card-title">{field(item, "text")}</div>
          </div>
          {/* every Agent of the task had stopped, so the message started a new one for it (#4754): its hand-off card */}
          {newAgent && <NewAgentHandoff sid={newAgent} mid={field(item, "new_agent_machine") || newAgentMachine} title={title} todo={known ? item.ref : undefined} />}
        </div>
      );
    case "today":
      return <TodayCard body={item.body as unknown as TodayBody} conversation={item.conversation} at={item.at} />;
    case "brief":
      return <Suspense fallback={null}><BriefCard item={item} /></Suspense>;
    case "message":
      return item.ref && !isLater ? <MessageCard item={item} /> : null;
    case "inbox_suggestion":
      return item.ref ? <Suspense fallback={null}><LazyHandoffCard item={item} /></Suspense> : null;
    case "machine_handoff":
      return <Suspense fallback={null}><LazyMachineHandoffLine item={item} /></Suspense>;
    case "urgent_call":
      // an urgent call (docs/assistant/urgent-call.md): its row, loaded with the first one
      return <Suspense fallback={null}><LazyUrgentCallLine item={item} /></Suspense>;
    case "notice": {
      const text = feedNotice(item);
      if (!text) return null;
      const ref = item.ref;
      if (!text.includes("\n") && text.length <= 60 && !ref) {
        // Short hub notices (#4305) stay centered, like the chat's own notices.
        return (
          <p data-testid="feed-notice" className="px-6 text-center text-label text-ink-2 [overflow-wrap:anywhere]">
            {text}
          </p>
        );
      }
      return <FeedNoticeCard text={text} title={known ? title : undefined} onOpenTask={known && ref ? () => openTask(ref) : undefined} />;
    }
    case "view":
      // a live card: drawn where it was first shown, again at each version (ui/AssistantCard.tsx); the progress summary
      // the hub pins is one line there, opening the Summary entry's tray (#25535)
      return item.ref ? <FeedLiveCard conversation={item.conversation} id={item.ref} first={(item.body as { view?: AssistantView } | undefined)?.view} /> : null;
    default:
      return null;
  }
});

function NoticeChevron({ open, className }: { open: boolean; className?: string }) {
  return (
    <Icon
      name="chevronRight"
      size={12}
      stroke={2.2}
      className={cx("shrink-0 text-ink-3 motion-safe:transition-transform duration-200", className)}
      style={{ transform: open ? "rotate(90deg)" : "none" }}
    />
  );
}

/** A left-aligned, collapsible preview for multi-line, long, or referenced hub notices. */
function FeedNoticeCard({ text, title, onOpenTask }: { text: string; title?: string; onOpenTask?: () => void }) {
  const [open, setOpen] = useState(false);
  const bodyId = useId();
  const newline = text.indexOf("\n");
  const firstLine = newline >= 0 ? text.slice(0, newline).trim() : "";
  const body = newline >= 0 ? text.slice(newline + 1).trim() : text;
  const header = firstLine || title;

  const toggle = () => setOpen((open) => !open);
  const toggleFromText = () => {
    // Let a drag selection finish without toggling the notice.
    if (!window.getSelection()?.toString()) toggle();
  };

  const cardClass = "flex w-full items-start gap-2 rounded-card bg-inset px-3 py-2 text-left shadow-hairline";
  const bodyClass = cx(
    "min-w-0 select-text whitespace-pre-wrap text-tree-row leading-relaxed text-ink-2 [overflow-wrap:anywhere]",
    !open && "line-clamp-4",
  );
  const headerClass = cx(
    "min-w-0 text-left text-tree-row leading-snug font-medium text-ink [overflow-wrap:anywhere]",
    !open && "truncate",
  );

  if (!header) {
    return (
      <button type="button" data-testid="feed-notice" aria-expanded={open} aria-controls={bodyId} onClick={toggleFromText} className={cardClass}>
        <Icon name="info" size={13} className="mt-1 shrink-0 text-ink-3" />
        <span id={bodyId} className={cx(bodyClass, "flex-1")}>{body}</span>
        <NoticeChevron open={open} className="mt-1" />
      </button>
    );
  }

  return (
    <div data-testid="feed-notice" className={cardClass}>
      <Icon name="info" size={13} className="mt-1 shrink-0 text-ink-3" />
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <div className="flex min-w-0 items-start gap-1.5">
          {onOpenTask ? (
            <>
              <button type="button" onClick={onOpenTask} className={cx(headerClass, "hover:underline")}>
                {header}
              </button>
              <button
                type="button"
                aria-expanded={open}
                aria-controls={bodyId}
                aria-label={t("assistant-assistantchat.details")}
                onClick={toggle}
                className="flex min-w-6 flex-1 items-center justify-end pt-0.5 text-ink-3 hover:text-ink"
              >
                <NoticeChevron open={open} />
              </button>
            </>
          ) : (
            <button
              type="button"
              aria-expanded={open}
              aria-controls={bodyId}
              onClick={toggle}
              className="flex w-full min-w-0 items-start justify-between gap-2 text-left"
            >
              <span className={cx(headerClass, "flex-1")}>{header}</span>
              <NoticeChevron open={open} className="mt-0.5" />
            </button>
          )}
        </div>
        <p id={bodyId} onClick={toggleFromText} className={cx(bodyClass, "cursor-pointer")}>
          {body}
        </p>
      </div>
    </div>
  );
}

/** A live card in the transcript: none where the conversation draws it at its top, pinned. */
function FeedLiveCard({ conversation, id, first }: { conversation: string; id: string; first?: AssistantView }) {
  const card = useCards((s) => conversationCards(conversation, s).views[id]);
  // the progress summary the hub keeps current (pin "top"): one line here, the card in the Summary entry's tray (#25535)
  return card?.pin === "top" ? <SummaryLine conversation={conversation} card={card} /> : <LiveCard conversation={conversation} id={id} first={first} />;
}

/** The progress summary in the transcript, where the hub posted it (#25535): its title, the hub's counts (each number in
 *  its color, at most four, wrapping on a narrow screen) and a dot while it still needs the owner's look, one button that
 *  opens the Summary entry's tray. */
function SummaryLine({ conversation, card }: { conversation: string; card: AssistantView }) {
  const title = card.view.title || t("assistant-tasks.tray_summary");
  const counts = (Array.isArray(card.view.counts) ? card.view.counts : []).filter((c) => !!c && typeof c.label === "string" && Number.isFinite(c.count)).slice(0, 4);
  const fresh = summaryIsNew(card);
  const name = formatList([t("assistant-tasks.summary_open", { title }), ...counts.map((c) => `${formatNumber(c.count)} ${c.label}`), ...(fresh ? [t("assistant-tasks.summary_new")] : [])],
    { type: "conjunction", style: "narrow" });
  return (
    <button type="button" data-summary-line aria-label={name} onClick={() => requestSummaryTray(conversation)}
      className="flex w-full items-center gap-2.5 rounded-card bg-neutral-bubble py-2.5 pr-3 pl-3.5 text-left transition-colors hover:bg-hover">
      {fresh && <span aria-hidden data-summary-new className="size-1.5 shrink-0 rounded-full bg-accent" />}
      <span className="shrink-0 text-meta font-semibold text-ink">{title}</span>
      <span className="flex min-w-0 flex-1 flex-wrap gap-x-3 gap-y-0.5 text-label text-ink-2">
        {counts.map((c, i) => (
          <span key={i} data-summary-count className="whitespace-nowrap">
            <span className="mr-1 font-semibold tabular-nums" style={{ color: pinnedInk(c.color) }}>{formatNumber(c.count)}</span>{c.label}
          </span>
        ))}
      </span>
      <Icon name="chevronRight" size={13} className="shrink-0 text-ink-3" />
    </button>
  );
}

/** Under a message to a task whose Agents had all stopped: the hand-off card of the new Agent it started (#4754, #5096).
 *  Without its computer (an older hub, a to-do not refreshed yet) the card opens the task, which leads to the same Agent. */
function NewAgentHandoff({ sid, mid, title, todo }: { sid: string; mid?: string; title: string; todo?: string }) {
  return <HandoffCard handoff={{ key: sid, title, wake: "created", mid, sid: mid ? sid : undefined, todo }} />;
}

/** A card of a task's agent the user dealt with (`answered`), or a hub-relayed decision/conclusion/acceptance answer
 *  (`routed` with `relay: "answer"`, #19825), kept as a line "✓ task · answer". Click it for the full details (every
 *  question with its answer for `answered`, or the full relayed prompt text for `routed`), selectable, and again to
 *  fold it; the task's name opens the task. */
export function AnsweredLine({ item, title, onOpenTask }: { item: FeedItem; title: string; onOpenTask?: () => void }) {
  const [open, setOpen] = useState(false);
  const relay = relayedAnswer(item);
  const relayedText = relay ? field(item, "text")?.trim() ?? "" : "";
  const items = relay ? (relayedText ? [{ question: "", answer: relayedText }] : []) : answeredItems(item);
  const summary = relay ? (relayedAnswerSummary(item) ?? t("assistant-tasks.answered")) : (field(item, "answer") ?? t("assistant-tasks.answered"));
  const expandable = items.length > 0;
  return (
    <div
      data-testid={relay ? "relayed-answer-line" : undefined}
      className={cx("flex max-w-full flex-col self-start bg-field text-label text-ink-2", open ? "w-full rounded-card" : "rounded-full")}
    >
      <div className="flex min-w-0 items-center gap-1.5 px-3 py-1.5">
        <Icon name="check" size={12} className="shrink-0" />
        {onOpenTask ? (
          <button type="button" onClick={onOpenTask} className="max-w-[45%] shrink-0 truncate text-left hover:text-ink hover:underline">
            {title}
          </button>
        ) : (
          <span className="max-w-[45%] shrink-0 truncate">{title}</span>
        )}
        <button
          type="button"
          aria-expanded={expandable ? open : undefined}
          disabled={!expandable}
          onClick={() => setOpen(!open)}
          className="flex min-w-0 flex-1 items-center gap-1.5 text-left enabled:cursor-pointer"
        >
          <span className="min-w-0 flex-1 truncate">· {summary}</span>
          {expandable && (
            <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3 transition-transform duration-200" style={{ transform: open ? "rotate(90deg)" : "none" }} />
          )}
        </button>
      </div>
      <Collapse open={open} lazy>
        <div className="flex flex-col gap-2.5 px-3 pt-0.5 pb-2.5 select-text" data-testid="answered-detail">
          {items.map((x, i) => (
            <div key={i} className="flex flex-col gap-0.5 whitespace-pre-wrap [overflow-wrap:anywhere]">
              {x.question && <div className="font-medium text-ink-3">{x.question}</div>}
              {x.answer && <div className="text-meta leading-[1.55] text-ink">{x.answer}</div>}
            </div>
          ))}
        </div>
      </Collapse>
    </div>
  );
}

export function QuickResultCard({ result }: { result: QuickResult }) {
  const when = result.when ? formatDate(result.when, { weekday: "short", hour: "2-digit", minute: "2-digit" }) : undefined;
  return (
    <div className="flex items-center gap-3 rounded-card bg-field px-3.5 py-3">
      <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-control", result.kind === "reminder" ? "bg-orange-tint text-orange" : "bg-accent-tint text-accent")}>
        <Icon name={result.kind === "reminder" ? "bell" : "clock"} size={16} />
      </span>
      <div className="min-w-0 flex-1">
        <div className="text-[13.5px] font-semibold">{result.kind === "reminder" ? t("assistant-tasks.reminder_added") : t("assistant-tasks.calendar_added")}</div>
        <div className="truncate text-label text-ink-2">{[when, result.title, result.place].filter(Boolean).join(" · ")}</div>
      </div>
      <span className="shrink-0 text-[11.5px] text-ink-3">{t("assistant-tasks.on_iphone")}</span>
    </div>
  );
}

// ── Today ──

/** The "Today" card's "Needs you" row's lines under its title (#4478), one per task, each truncated on its own: what its task
 *  waits on ("Has a question: …"), or for several, up to three "<title>: <what it waits on>" (the title alone when the store
 *  has no card) and "N more" past them. A card just answered here is not one it waits on (answeredLookup). */
/** Each waiting task's question, in order ("" where it has none): what the Today card says under each waiting row. */
function todayWaitingAsks(s: State, waiting: { id: string; title: string }[]): string[] {
  const lookup = answeredLookup(taskSessionLookup(s), s.interactions, s.answered);
  return waiting.map((w) => {
    const todo = s.todos.find((x) => x.id === w.id);
    return (todo ? taskAsk(taskInteraction(todo, s.interactions, mostUrgentAgent(todo, lookup)?.session)) : undefined) ?? "";
  });
}

function TodayCard({ body, conversation, at }: { body: TodayBody; conversation: string; at?: string }) {
  // one string, so useStore's compare keeps the card still while nothing it shows changes
  const asks = useStore((s) => (body.waiting?.length ? todayWaitingAsks(s, body.waiting).join(ASK_SEP) : ""));
  return <AssistantCardBoundary kind="today" id={`${conversation}:${body.date}`}><Suspense fallback={null}>
    <LoadedTodayCard body={body} conversation={conversation} at={at} waitingAsks={asks ? asks.split(ASK_SEP) : []} />
  </Suspense></AssistantCardBoundary>;
}
const ASK_SEP = "\u001f";

// ── message cards ──

const LazyMessageDraft = lazy(() => import("./MessageDraft"));
// a hand-off conversation's write-back (#5932): loaded with the first such card
const LazyHandoffCard = lazy(() => import("./HandoffCard").then((m) => ({ default: m.HandoffCard })));
const LazyMachineHandoffLine = lazy(() => import("./MachineHandoffLine"));
const LazyUrgentCallLine = lazy(() => import("./UrgentCallLine").then((m) => ({ default: m.UrgentCallLine })));
export const draftTasks = { useTodo, useTaskNow, progressOf, TaskMark, openTask };

export function MessageCard({ item }: { item: FeedItem }) {
  return <Suspense fallback={null}><LazyMessageDraft item={item} tasks={draftTasks} /></Suspense>;
}

// ── above the composer ──
// The chat re-renders on every streamed item and hands these only the conversation: they are memo and read the rest
// from the store and the feed themselves, so an item that changes nothing they show renders none of them.

/** The dock's capsule: "All", the task pills and the Assistant's Pending / Progress / Agents entries share one height,
 *  radius, padding and type size, like iOS DockPillLabel (#2999), and a 44 px touch area (#24551). */
export const DOCK_CAPSULE = "touch-hit inline-flex h-8 shrink-0 items-center whitespace-nowrap rounded-full px-3 text-tree-row";

export type AssistantTray = "needs" | "verify" | "running" | "parked" | "review" | "finished" | "wrapup" | "summary";
/** Each entry's mark: Needs you waits on the user, In progress is work under way (drawn as the Working mark itself);
 *  To verify (`user_check`) is calm orange apart from red Needs you; Persona reviewing is neutral, since nothing in it
 *  is the user's (#8678); Finished is the green of a finished row's check (#10922). An open entry keeps its mark
 *  (#24551). */
const TRAY_DOT: Record<AssistantTray, string> = { needs: "bg-status-needs", verify: "bg-orange", running: "bg-orange", parked: "bg-ink-3", review: "bg-ink-3", finished: "bg-green", wrapup: "bg-ink-3", summary: "bg-(--hue-purple)" };
const EMPTY_FEED: FeedItem[] = [];
const EMPTY_CARDS: TaskCardMetadata[] = [];

/** The conversation's upward trays (#3387): Needs you, everything waiting on the user, and In progress, everything
 *  running that does not; each thing in one of them only (lib/assistant-entries). What finished in the last 24 hours is
 *  under Finished (#10922), everything finished on the board (All). */
const NO_ASKS: Interaction[] = [];
const NO_DECISIONS: readonly DecisionCard[] = [];
const LazyDecisionDock = lazyPage(() => import("./DecisionPager").then((module) => module.DecisionDock));
const LazyAssistantTray: RootOverlay<"core/shell.assistant-tray"> =
  lazyPage(() => import("../shell/overlays/AssistantTrayContents").then((module) => module.AssistantTrayContents));
const LazyMainPipelineDock = lazyPage(() => import("./MainPipelineDock").then((module) => module.default));

export const AssistantActionBar = memo(function AssistantActionBar({ conversation, ownAsks = NO_ASKS, turnAsks = NO_ASKS,
  taskDecisions = NO_DECISIONS, turnItems, focusDecision, inCall = false, openDecisionSource = () => {}, sourceOpen = false, decisionScroll, jump, replying, onDecisionCardShownChange, onTrayOpenChange }: {
  conversation: string; ownAsks?: Interaction[]; turnAsks?: readonly Interaction[]; taskDecisions?: readonly DecisionCard[]; focusDecision?: string; inCall?: boolean;
  turnItems?: readonly Item[]; openDecisionSource?: (card: DecisionCard, target?: string) => void; sourceOpen?: boolean;
  decisionScroll?: React.RefObject<DecisionScroll | null>; jump?: ReactNode; replying?: boolean;
  onDecisionCardShownChange?: (shown: boolean) => void;
  onTrayOpenChange?: (open: boolean) => void;
}) {
  const [tray, setTrayNow] = useState<AssistantTray | null>(null);
  const [pipelineOpen, setPipelineOpen] = useState(false);
  const [pipelineHasItems, setPipelineHasItems] = useState(false);
  const publicPlacements = usePublicUIPlacements();
  const phoneViewport = useMedia(PHONE);
  const narrow = useMedia(NARROW);
  const trayPlacements = useMemo(
    () => projectConversationTaskTray(publicPlacements, phoneViewport ? "compact" : "regular"),
    [publicPlacements, phoneViewport],
  );
  // the Needs you rows opened in place (#5569), by key; every row is folded again when the tray changes
  const [openRows, setOpenRows] = useState<ReadonlySet<string>>(new Set());
  const bar = useRef<HTMLDivElement>(null);
  const entriesRow = useSidewaysRow();
  const lastOwn = useRef<string | null>(null);
  const clearTray = useCallback(() => {
    setTrayNow(null);
    setOpenRows(new Set());
  }, []);
  const trayAllowed = useCallback(
    (candidate: AssistantTray) => trayPlacements.showBar && trayPlacements.capsuleOrder.includes(candidate),
    [trayPlacements],
  );
  const trayAllowedRef = useRef(trayAllowed);
  trayAllowedRef.current = trayAllowed;
  useEffect(() => {
    if (tray && !trayAllowed(tray)) clearTray();
  }, [tray, trayAllowed, clearTray]);
  const setTray = (next: AssistantTray | null) => {
    if (!next || !trayAllowedRef.current(next)) { clearTray(); return; }
    setPipelineOpen(false);
    // the owner opened the summary: what it shows no longer needs their look, on every device (#24076)
    if (next === "summary") openedSummary(conversation, summaryNow.current);
    setTrayNow(next);
    setOpenRows(new Set());
    bar.current?.querySelector(`[data-tray-entry="${next}"]`)?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
  };
  const toggleRow = (key: string) => setOpenRows((rows) => {
    const next = new Set(rows);
    if (!next.delete(key)) next.add(key);
    return next;
  });
  const [showShelved, setShowShelved] = useState(false);
  const [entrySlot, setEntrySlot] = useState<HTMLSpanElement | null>(null);
  const [pagerShown, setPagerShown] = useState(false);
  const trayId = useId();
  const pipelinePanelId = useId();
  const decisionId = useId();
  // the progress summary the hub keeps current for this conversation (pin "top", #25535); the transcript draws it as a
  // line that opens the Summary entry's tray
  const summary = useCards((s) => summaryCard(conversationCards(conversation, s).views));
  const summaryNow = useRef(summary); // what setTray reads, also from the listeners subscribed once per conversation
  summaryNow.current = summary;
  const hasDecisions = turnAsks.length > 0 || taskDecisions.length > 0;
  const decisionCardShown = hasDecisions && pagerShown;
  useLayoutEffect(() => {
    onDecisionCardShownChange?.(decisionCardShown);
  }, [onDecisionCardShownChange, decisionCardShown]);
  useEffect(() => () => onDecisionCardShownChange?.(false), [onDecisionCardShownChange]);
  const revealDecision = useRef<((id: string) => boolean) | null>(null);
  const manager = useShownManager();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => s.feeds[conversation] ?? EMPTY_FEED);
  const metadata = useFeed((s) => s.taskCards[conversation] ?? EMPTY_CARDS);
  const deferred = useFeed((s) => s.later);
  const todos = useStore((s) => s.todos);
  const sessionRows = useStoreRows<Session>((s) => s.features.includes("sessions_list") ? s.sessionSummaries : Object.values(s.sessions).flat());
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const main = useStore((s) => s.assistant?.main);
  const backgroundSupervisor = useStore((s) => s.assistant?.background_supervisor);
  const lookup = useTaskLookup();
  const [restored] = useRestoredTodos();
  const clearedFinished = useClearedFinished();
  // a minute's tick moves tasks across the 48 h shelving line while nothing else changes, as on the To-dos page
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => setTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, []);
  // In progress as the manager sorted it (#25810): its rows, groups and number; without a tray, the web's rows and no number
  const hubTray = useFeed((s) => s.trays[conversation]);
  // restores this browser kept before the hub did go to the hub once, so its tray reads them too (#25810 D4)
  const todosLoaded = todos.length > 0;
  useEffect(() => { if (todosLoaded) tellHubOfKeptRestores(); }, [todosLoaded]);
  const own = useMemo(
    () => assistantEntries({ conversation, main, backgroundSupervisor, manager, todos, sessions: answeredSessions(sessionRows, interactions, answered), interactions, plans, feed, cards: metadata, deferred, lookup, restored, clearedFinished, now: Date.now() }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- tick: re-read the clock once a minute
    [conversation, main, backgroundSupervisor, manager, todos, sessionRows, interactions, answered, plans, feed, metadata, deferred, lookup, restored, clearedFinished, tick],
  );
  const { entries, running: runningCount, finished: finishedCount, unknown: unknownFinished } = useMemo(() => {
    const ran = withTrayRunning(own, hubTray);
    return { ...ran, ...withTrayFinished(ran.entries, hubTray) };
  }, [own, hubTray]);
  // a Finished row the hub lists whose to-do the bounded list lacks (closed today, made long ago) reads its own row
  // once (lib/todo-lookup.ts, #32793), loaded off the first screen as the hand-off cards' reads are
  const missingFinished = useMemo(() => {
    const known = new Set(todos.map((todo) => todo.id));
    return unknownFinished.filter((id) => !known.has(id)).join(" ");
  }, [unknownFinished, todos]);
  useEffect(() => {
    if (!missingFinished) return;
    void import("../../lib/todo-lookup").then(({ lookUpTodo }) => { for (const id of missingFinished.split(" ")) lookUpTodo(id); }, () => {});
  }, [missingFinished]);
  const directWaiting = main === conversation;
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const hasOpenPipeline = useStore((s) =>
    s.assistant?.collaboration_roles === true &&
    s.todos.some((todo) => {
      if (todo.done_at || !todo.role_pipeline || todo.role_pipeline.state === "cancelled" || todo.role_pipeline.state === "completed") return false;
      if (manager && !sameManager(todo.manager, manager)) return false;
      if (directWaiting) return true;
      return (
        todo.effective_direction_id === conversation ||
        todo.direction_id === conversation ||
        todo.supervision?.supervisor === conversation ||
        todo.origin === conversation
      );
    }),
  );
  const [pipelineMounted, setPipelineMounted] = useState(false);
  useEffect(() => {
    if (rolesOn && hasOpenPipeline) setPipelineMounted(true);
    else if (!rolesOn) {
      setPipelineMounted(false);
      setPipelineHasItems(false);
      setPipelineOpen(false);
    }
  }, [rolesOn, hasOpenPipeline]);
  const handlePipelineHasItems = useCallback((has: boolean) => {
    setPipelineHasItems(has);
    if (!has) {
      setPipelineOpen(false);
      if (!hasOpenPipeline) setPipelineMounted(false);
    }
  }, [hasOpenPipeline]);
  const togglePipeline = useCallback(() => {
    setPipelineOpen((prev) => {
      const next = !prev;
      if (next) clearTray();
      return next;
    });
  }, [clearTray]);
  const closePipeline = useCallback(() => setPipelineOpen(false), []);
  const shouldRenderPipeline = rolesOn && (hasOpenPipeline || pipelineMounted || pipelineHasItems || pipelineOpen);
  const waiting = useMemo(() => directWaiting ? directUserWaiting(entries.needsYou, deferred) : entries.needsYou, [directWaiting, entries.needsYou, deferred]);
  const direct = useMemo(() => directWaiting ? projectDirectWaiting(waiting, ownAsks) : undefined, [directWaiting, waiting, ownAsks]);
  const countedOwnAsks = useMemo(() => directWaiting ? ownAsks.filter(directUserInteraction) : ownAsks, [directWaiting, ownAsks]);
  const stackedAsks = useMemo(() => {
    const paged = new Set([...turnAsks.map(decisionKey), ...taskDecisions.map(({ interaction }) => decisionKey(interaction))]);
    return countedOwnAsks.filter((ix) => !paged.has(decisionKey(ix)));
  }, [turnAsks, taskDecisions, countedOwnAsks]);
  // The badge and the rows it opens share directUserWaiting: current direct questions, owner-only decisions,
  // explicit acceptance, and escalated or hub-projected task cards. Unstarted/failed work, unescalated Agent
  // permissions/terminal dialogs, delegating cards and generic retries stay out.
  // In progress counts groups in assistantEntries and Waiting counts its visible roots.
  const badgeOf = (items: { kind: string; countsOpen?: boolean }[]) =>
    items.reduce((n, item) => n + (item.kind === "task" ? (item.countsOpen ? 1 : 0) : 1), 0);
  const parkedCount = useMemo(() => new Set(parkedTaskRoots(entries.parked, todos).values()).size, [entries.parked, todos]);
  // the Inbox items handed to this conversation that still want a write-back (#24989): the same list the Wrap up
  // chips drew over the composer, now the Wrap up entry's own, so the capsule row is the one row of entries
  const scope = useScope("installed");
  const wrapUpShown = directWaiting && trayAllowed("wrapup");
  useInboxRoster(scope.id, wrapUpShown ? "handoffs" : undefined);
  const wrapUp = useInbox((s) => wrapUpShown ? conversationWrapUps(s.items, s.history, scope, conversation) : [], false);
  const counts: Record<AssistantTray, number> = { needs: direct?.count ?? (countedOwnAsks.length + badgeOf(waiting)), verify: entries.verify.length, running: runningCount ?? 0, parked: parkedCount, review: badgeOf(entries.review), finished: finishedCount ?? entries.finished.filter((item) => item.fresh).length, wrapup: wrapUp.length, summary: summaryCount(summary) };
  const openOwn = (id: string, keepBar = false) => {
    setTray(null);
    if (revealDecision.current?.(id)) return;
    const from = bar.current;
    if (from) void import("../chat/Interactions").then(({ revealPendingCard }) => revealPendingCard(from, id, keepBar), () => {});
  };
  const openNextOwn = () => {
    if (!stackedAsks.length) return;
    const previous = stackedAsks.findIndex((ix) => ix.id === lastOwn.current);
    const next = stackedAsks[(previous + 1) % stackedAsks.length];
    lastOwn.current = next.id;
    openOwn(next.id, true);
  };
  useEffect(() => {
    const openRequested = () => { if (takeDirectWaitingRequest(conversation)) setTray("needs"); };
    openRequested();
    const needs = (event: Event) => {
      if ((event as CustomEvent).detail !== conversation) return;
      takeDirectWaitingRequest(conversation);
      setTray("needs");
    };
    const followUp = (event: Event) => {
      if ((event as CustomEvent).detail === conversation) setTray(null);
    };
    // the Today card's "N tasks in progress" (S16): the In progress tray, the one list of running work
    const running = (event: Event) => {
      if ((event as CustomEvent).detail === conversation) setTray("running");
    };
    window.addEventListener("persona:verification-follow-up", followUp);
    window.addEventListener("persona:task-pending", needs);
    window.addEventListener("persona:task-start", needs);
    window.addEventListener("persona:task-running", running);
    const offSummary = onSummaryTrayRequest(conversation, () => setTray("summary"));
    return () => {
      offSummary();
      window.removeEventListener("persona:verification-follow-up", followUp);
      window.removeEventListener("persona:task-pending", needs);
      window.removeEventListener("persona:task-start", needs);
      window.removeEventListener("persona:task-running", running);
    };
  }, [conversation]);
  const clearerReview = useSyncExternalStore(subscribeReviewReportLab, reviewReportLab, () => false);
  const labels: Record<AssistantTray, string> = { needs: t("lib-state-labels.needs_you"), verify: t("assistant-tasks.tray_verify"), running: t("assistant-tasks.tray_running"), parked: t("todos.section_parked"), review: t(clearerReview ? "assistant-tasks.tray_review_assistant" : "assistant-tasks.tray_review"), finished: t("assistant-tasks.tray_finished"), wrapup: t("assistant-tasks.tray_wrapup"), summary: t("assistant-tasks.tray_summary") };
  const tips: Record<AssistantTray, string> = {
    needs: t("assistant-tasks.tray_tip_needs"),
    running: t("assistant-tasks.tray_tip_running"),
    verify: t("assistant-tasks.tray_tip_verify"),
    parked: t("assistant-tasks.tray_tip_parked"),
    review: t("assistant-tasks.tray_tip_review"),
    finished: t("assistant-tasks.tray_tip_finished"),
    wrapup: t("assistant-tasks.tray_tip_wrapup"),
    summary: t("assistant-tasks.tray_tip_summary"),
  };
  // Parked is a peer, not folded inside In progress; keep an emptied tray reachable until it closes. To verify
  // (`user_check`) sits beside In progress as a calm non-attention entry while present. Finished comes last, as what
  // just finished comes after the unfinished work on the To-dos page (#10922).
  const eligible = new Set<AssistantTray>(["needs", "running"]);
  if (entries.verify.length > 0 || tray === "verify") eligible.add("verify");
  if (entries.parked.length > 0 || tray === "parked") eligible.add("parked");
  if (entries.review.length > 0 || tray === "review") eligible.add("review");
  if (entries.finished.length > 0 || tray === "finished") eligible.add("finished");
  if (directWaiting && (wrapUp.length > 0 || tray === "wrapup")) eligible.add("wrapup");
  if (summary || tray === "summary") eligible.add("summary");
  const entryKeys: AssistantTray[] = trayPlacements.showBar
    ? trayPlacements.capsuleOrder.filter((key) => eligible.has(key))
    : [];
  const activeTray = tray && trayAllowed(tray) ? tray : null;
  const anyPanelOpen = Boolean(activeTray || (shouldRenderPipeline && pipelineOpen));
  useLayoutEffect(() => {
    onTrayOpenChange?.(anyPanelOpen);
  }, [anyPanelOpen, onTrayOpenChange]);
  useCloseOnBack(Boolean(activeTray) && !inCall, clearTray, narrow);
  useCloseOnBack(Boolean(shouldRenderPipeline && pipelineOpen) && !inCall, closePipeline, narrow);
  const pipelinePanel = shouldRenderPipeline && pipelineOpen && (
    <Suspense fallback={null}>
      <LazyMainPipelineDock
        mode="panel"
        conversation={conversation}
        isMain={directWaiting}
        manager={manager}
        open={pipelineOpen}
        panelId={pipelinePanelId}
        onToggle={togglePipeline}
        onClose={closePipeline}
        capsuleClassName={DOCK_CAPSULE}
      />
    </Suspense>
  );
  const pipelineCapsule = shouldRenderPipeline && (
    <Suspense fallback={null}>
      <LazyMainPipelineDock
        mode="capsule"
        conversation={conversation}
        isMain={directWaiting}
        manager={manager}
        open={pipelineOpen}
        panelId={pipelinePanelId}
        onToggle={togglePipeline}
        onClose={closePipeline}
        onHasItemsChange={handlePipelineHasItems}
        capsuleClassName={DOCK_CAPSULE}
      />
    </Suspense>
  );
  const trayPanel = activeTray && (
    <Suspense fallback={<Loading />}>
      <LazyAssistantTray tray={activeTray} id={trayId} label={activeTray === "summary" ? summary?.view.title || labels.summary : labels[activeTray]} count={counts[activeTray]} summary={summary}
        openTodos={() => {
          clearTray();
          navigate({ name: "todos", view: "list", ...(main !== conversation && { conversation, manager }) });
        }} close={clearTray}
        conversation={conversation} entries={entries} waiting={waiting} directWaiting={directWaiting} wrapUp={wrapUp}
        needsCount={counts.needs} ownAsks={direct?.ownAsks ?? countedOwnAsks} openRows={openRows} toggleRow={toggleRow}
        openOwn={openOwn} showShelved={showShelved} toggleShelved={() => setShowShelved((value) => !value)}
        clearerReview={clearerReview} replying={replying} />
    </Suspense>
  );
  const showNextOwn = stackedAsks.length > 0 && !directWaiting;
  const capsules = (
    <>
      {showNextOwn && (
        <button
          type="button"
          data-next-own-ask
          onPointerEnter={() => void LazyDecisionDock.preload().catch(() => {})}
          onFocus={() => void LazyDecisionDock.preload().catch(() => {})}
          onClick={openNextOwn}
          className={cx(DOCK_CAPSULE, "gap-2 bg-field font-medium text-ink hover:bg-hover")}
        >
          <span className="whitespace-nowrap">{t("assistant-tasks.next_unanswered")}</span>
          <span className="tabular-nums text-ink-2">{stackedAsks.length}</span>
        </button>
      )}
      {entryKeys.map((key) => {
        const open = activeTray === key;
        // An empty entry is drawn quiet (grey), Needs you and In progress alike, and still opens its "nothing here" line.
        // Against a hub without trays In progress has no number; it is quiet only while none of its rows is at work
        // (#25810 D5, the owner chose B: the number goes, the mark stays).
        const quiet = key === "running" && runningCount === undefined ? !entries.running.some((item) => item.kind === "agent" || item.status !== "not_started") : !counts[key];
        // the summary is new while the hub says it still needs the owner's look (needs_look, #24076): a ring and a dot
        const fresh = key === "summary" && summaryIsNew(summary);
        return (
          <button
            key={key}
            type="button"
            data-tray-entry={key}
            aria-expanded={open}
            aria-controls={open ? trayId : undefined}
            title={tips[key]}
            aria-description={tips[key]}
            onPointerEnter={() => void LazyAssistantTray.preload().catch(() => {})}
            onFocus={() => void LazyAssistantTray.preload().catch(() => {})}
            onClick={() => setTray(open ? null : key)}
            // the open entry is the selected segment of the site's segmented control (the raised surface and its
            // hairline, #24551); what waits on you stands out by its mark and its count, on the same field as the rest
            className={cx(DOCK_CAPSULE, "gap-2 font-medium", open ? "bg-surface text-ink shadow-btn" : quiet ? "bg-inset/80 text-ink-3 shadow-hairline hover:bg-hover hover:text-ink-2" : key === "verify" || key === "review" || key === "parked" || key === "finished" || key === "summary" ? "bg-field text-ink-2 hover:bg-hover" : "bg-field text-ink hover:bg-hover",
              fresh && !open && "shadow-ring-new")}
          >
            {/* In progress is the sidebar's Working mark (shape and color), so the same state reads the same in both */}
            {key === "running" && !quiet ? <StatusMark state="working" size="sm" label={false} /> : <span aria-hidden className={cx("size-2 shrink-0 rounded-full", quiet ? "bg-ink-3 opacity-40" : TRAY_DOT[key])} />}
            <span>{labels[key]}</span>
            {counts[key] > 0 && <span data-tray-entry-count className={cx("tabular-nums", key === "needs" ? "font-semibold text-status-needs-ink" : "text-ink-2")}>{counts[key]}</span>}
            {fresh && <span data-summary-new className="size-1.5 shrink-0 rounded-full bg-accent"><span className="sr-only">{t("assistant-tasks.summary_new")}</span></span>}
          </button>
        );
      })}
    </>
  );
  const ownDecisionEntry = !directWaiting || turnAsks.some((ix) => !ix.delegating && !directUserInteraction(ix));
  if (inCall) {
    if (!hasDecisions) return null;
    return (
      <Suspense fallback={<div className="flex h-11 shrink-0 items-center justify-center"><Loading /></div>}>
        <LazyDecisionDock turnAsks={turnAsks} taskDecisions={taskDecisions} focusDecision={focusDecision} clearTray={clearTray} decisionId={decisionId}
          turnItems={turnItems} conversation={conversation} openDecisionSource={openDecisionSource} inCall
          sourceOpen={sourceOpen} trayOpen={Boolean(activeTray)} capsule={DOCK_CAPSULE} revealRef={revealDecision} ownEntry={ownDecisionEntry} onShownChange={setPagerShown} />
      </Suspense>
    );
  }
  const showCapsuleRow = hasDecisions || showNextOwn || entryKeys.length > 0 || Boolean(jump) || Boolean(pipelineCapsule);
  if (!hasDecisions && !trayPanel && !pipelinePanel && !showCapsuleRow) return null;
  return (
    // shrinks with the dock (ChatView's DOCK_MAX): an open tray or decision pager gives up its height and scrolls
    // inside, instead of standing taller than the dock and leaving its bottom (a card's answer row) and the entries
    // under the composer; closed it is the capsules alone, which never give way to the cards over them (#10347, #11794)
    <div ref={bar} className={cx("flex min-h-0 flex-col gap-2", !anyPanelOpen && !(hasDecisions && pagerShown) ? "shrink-0" : "shrink")} data-assistant-actionbar>
      {hasDecisions && (
        <Suspense fallback={null}>
          <LazyDecisionDock turnAsks={turnAsks} taskDecisions={taskDecisions} focusDecision={focusDecision} clearTray={clearTray} decisionId={decisionId}
            turnItems={turnItems} conversation={conversation} openDecisionSource={openDecisionSource} inCall={false}
            sourceOpen={sourceOpen} trayOpen={Boolean(activeTray)} capsule={DOCK_CAPSULE} revealRef={revealDecision} ownEntry={ownDecisionEntry}
            entrySlot={entrySlot} onShownChange={setPagerShown} decisionScroll={decisionScroll} />
        </Suspense>
      )}
      {trayPanel}
      {pipelinePanel}
      {/* The entries are the dock's old "All" / task capsules (DOCK_CAPSULE), content-wide at the leading edge; the
          open tray is the selected capsule. The scroller pads by a capsule's touch area beyond it (6 px, #24551) and
          takes it back, as the dock's did for the focus ring, so a large font scrolls sideways instead of clipping
          either. Those 6 px stand out of this bar: the box over the composer (ChatView's data-chat-dock-above) keeps
          as much at its bottom, or it scrolls by the difference (#31584); change the two together. Sideways it pads and
          takes back 4 px (-mx-1 px-1) so the first and last capsule's focus ring and shadow are not clipped; that fits
          inside the dock box's own -m-1 p-1, so the dock gains no horizontal overflow (#32047). */}
      {showCapsuleRow && (
        <div className="flex shrink-0 items-center gap-2">
          <div ref={entriesRow} className="scrollbar-none -mx-1 -my-1.5 flex min-w-0 flex-1 items-center gap-2 overflow-x-auto overflow-y-hidden px-1 py-1.5">
            {pipelineCapsule}
            <span ref={setEntrySlot} className="contents" />
            {capsules}
          </div>
          {jump}
        </div>
      )}
    </div>
  );
});

/** "Talking to "xx"" while the next message goes straight to a task; × gives it back to Persona. */
export const RouteChip = memo(function RouteChip({ conversation }: { conversation: string }) {
  const route = useFeed((s) => s.routes[conversation]);
  const todoId = routeTodoId(route);
  const todo = useTodo(todoId);
  if (!todo) return null;
  return (
    <div className="flex flex-col items-start gap-1">
      <span title={typeof route === "object" ? t("todos.ask_chat_hint") : undefined} className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-full bg-accent-tint pl-3 pr-1 text-[12.5px] font-semibold text-accent">
        <Icon name="send" size={12} />
        <span className="min-w-0 truncate">{t(typeof route === "object" ? "todos.ask_chat_route" : "assistant-tasks.say_to", { title: todo.title })}</span>
        <button type="button" aria-label={t("assistant-tasks.give_back")} onClick={() => setRoute(conversation, null)} className="touch-hit flex size-5 items-center justify-center rounded-full hover:bg-hover">
          <Icon name="x" size={11} />
        </button>
      </span>
      {typeof route === "object" && <span className="text-xs text-ink-2">{t("todos.ask_chat_hint")}</span>}
    </div>
  );
});

export function DayLine({ date }: { date: Date }) {
  return <div className="py-1 text-center text-label text-ink-3">{dayLabel(date)}</div>;
}

export { TaskMark, place };
