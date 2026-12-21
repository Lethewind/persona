import { acceptanceRecheckText } from "./acceptance-recheck";
import { DecisionContent } from "./DecisionContent";
import { useClamped } from "../../ui/use-clamped";
import { TaskGoal, GoalReturn } from "./TaskGoal";
// The `brief` item of a morning or evening routine's conversation: the fixed part of the run (what waits for the user,
// what happened in the last hours, what is to be verified), as the hub worked it out when the run started; the same
// rows as the Lark card, with an Accept button for each task to verify and a Handled button for each question that can wait
// (docs/extensions/bots.md "Morning and evening briefings").
import { VerificationFollowUp } from "./VerificationFollowUp";
import { EvidenceLinks } from "./EvidenceLink";
import { leaveChat, openAgent, openTask } from "../../lib/handoff";
import { clickLink, linkHref } from "../../lib/link-more";
import { conversationRoute } from "../../lib/conversation-page";
import { type ReactNode, Suspense, useEffect, useRef, useState } from "react";
import { lazyPage } from "../../lib/lazy-page";
import { ApiError, errorText } from "../../lib/api";
import { getState, putTodo, refreshTodos, useStore } from "../../lib/store";
import { hasExecutionOffer, updateTodo, type Todo } from "../../lib/todos";
import { navigate } from "../../lib/router";
import { sameManager } from "../../lib/manager-choice";
import { timeNs } from "../../lib/times";
import { briefBody } from "../../lib/brief-rows";
import { acceptBrief, failedLine, feedItemManager, type BriefBody, type BriefRow, type FeedItem } from "../../lib/feed";
import { handledLater } from "../../lib/feed-actions";
import { recordedRefusal } from "../../lib/answer-taken";
import { safeWebURL, shortDuration } from "../../lib/format";
import { t } from "../../i18n";
import { CardBlock, CardHead, CardOption, CardQuestion } from "../../ui/CardHead";
import { Button, cx, toast } from "../../ui/atoms";
import { TodoStageBar } from "../TodoStageBar";
import { VerifyDrawerLayout } from "./VerifyDrawerLayout";
import { DigestHead, DigestRow, DigestSection } from "./Digest";
import { stateName } from "../../lib/state-labels";

const TaskDeliverables = lazyPage(() => import("./TaskDeliverables").then((m) => m.default));
const BriefSetupRows = lazyPage(() => import("./BriefSetup").then((m) => m.BriefSetupRows));

/** A section of the brief (BriefSetup's too): the digest's section, one line naming it (S16). */
export function Section({ title, count, empty, children }: { title: string; count?: number | string; empty?: boolean; children?: React.ReactNode }) {
  return <DigestSection title={title} count={count} empty={empty}>{children}</DigestSection>;
}

function More({ n, text = "assistant-brief.more" }: { n: number; text?: string }) {
  return n > 0 ? <div className="py-1 text-label text-ink-2">{t(text, { n })}</div> : null;
}

/** A link the hub gave, if it is a safe web address: anything else is not drawn as one. */
function webLink(link?: string): string | undefined {
  return safeWebURL(link);
}

/** Opens the chat a waiting or later row came from in the app (#12055), as iOS and Android do (#2320): an Agent's as the
 *  task rows open theirs (How Agents open: the side panel, or its page with the way back to this conversation), a
 *  Persona conversation as its page. */
function openChat(mid: string, sid: string) {
  const s = getState();
  const to = conversationRoute(mid, sid, s.sessions, s.assistant);
  if (to.name === "session") openAgent(mid, sid);
  else leaveChat(to, false);
}

/** Opening a waiting or later row: the chat it came from, in the app, as the whole row's press; from a hub that does
 *  not name it, the row's link as an Open button in a new tab, as before. */
function rowOpen(row: BriefRow): { open?: () => void; action?: ReactNode } {
  const title = t("assistant-brief.open_row", { title: row.title });
  const { machine_id: mid, session_id: sid } = row;
  if (mid && sid) return { open: () => openChat(mid, sid) };
  const link = webLink(row.link);
  return link ? { action: <Button href={linkHref(link)} onClick={(e) => clickLink(e, link, row.title)} title={title}>{t("assistant-brief.open")}</Button> } : {};
}

/** What a row's meta line is made of: numbers and text only. A row typed as BriefRow cannot carry an object here: a
 *  to-do's `ask.from` is one, and spreading the ask into a row is a type error (#11794); rows off the wire go through
 *  lib/feed `briefRow`, which drops a field that is not text. */
export function meta(row: Pick<BriefRow, "waited_s" | "nudged" | "from">): string {
  const parts: string[] = [t("assistant-brief.waited", { wait: shortDuration(row.waited_s * 1000) })];
  if (row.nudged) parts.push(t("assistant-brief.nudged"));
  if (row.from) parts.push(row.from);
  return parts.join(" · ");
}

function WaitingRow({ row }: { row: BriefRow }) {
  const { open, action } = rowOpen(row);
  return <DigestRow testId="waiting" mark={{ dot: "bg-status-needs" }} title={row.title} detail={meta(row)} open={open} action={action} />;
}

/** What the Accept button of a task says: it asked, the hub took it, or the round is already over. */
type Accepting = "idle" | "busy" | "finishing" | "finished" | "accepted" | "recorded" | "pending" | "handled";

/** What the button of a row to verify says: Accept a deployed task, Got it a conclusion, Take recommendation a decision. */
function acceptLabel(row: BriefRow): { label: string; title: string } {
  if (row.outcome === "decide") return { label: t("assistant-brief.take"), title: t("assistant-brief.take_row", { title: row.title }) };
  if (row.outcome) return { label: t("assistant-brief.got_it"), title: t("assistant-brief.accept_row", { title: row.title }) };
  return { label: t("assistant-brief.accept"), title: t("assistant-brief.accept_row", { title: row.title }) };
}

/** A brief can outlive the closed-history window. Only a known later round, a reopen,
 * or the withdrawal of an ask we actually saw can settle it from the live list. */
function BriefAcceptRow({ row, manager }: { row: BriefRow; manager?: string }) {
  const todo = useStore((s) => s.todos.find((t) => t.id === row.id && sameManager(t.manager, manager)));
  const round = timeNs(row.asked_at);
  const liveRound = timeNs(todo?.ask?.asked_at);
  const reopened = timeNs(todo?.reopened_at);
  const matches = round !== null && liveRound === round;
  const [sawAsk, setSawAsk] = useState(matches);
  useEffect(() => { if (matches) setSawAsk(true); }, [matches]);
  // A personal Pass can clear the list's ask before its final verification write succeeds.
  const reviewState = todo?.supervision?.state;
  const finishingPass = !row.outcome && (reviewState === "user_check" ||
    (reviewState === "accepted" && todo?.done_at && todo.stage !== "verify"));
  const withdrawn = !!todo && !todo.ask && sawAsk && !finishingPass;
  const ended = round !== null && ((liveRound !== null && liveRound > round) ||
    (reopened !== null && reopened > round) || withdrawn);
  return <AcceptRow card row={row} handled={row.handled || ended} manager={manager} verification={matches ? todo : undefined} />;
}

export function AcceptRow({ row, handled = false, manager, verification, stacked = false, admission, onBusyChange, blocked = false, secondary, hideTitle = false, hideDeliverables = false, verifyDrawerContent, card = false }: { /** In the chat's brief: an acceptance draws as a card of its own (card audit P1, Q4); lists keep the row. */ card?: boolean; row: BriefRow; handled?: boolean; manager?: string; verification?: Todo; hideDeliverables?: boolean; stacked?: boolean; admission?: { current: boolean }; onBusyChange?: (busy: boolean) => void; blocked?: boolean; secondary?: ReactNode; hideTitle?: boolean; verifyDrawerContent?: ReactNode }) {
  const [result, setState] = useState<Accepting>("idle");
  const [returnBusy, setReturnBusy] = useState(false);
  const recheck = verification?.supervision?.acceptance_recheck;
  const [awaitingRecheck, setAwaitingRecheck] = useState(false);
  // A live ledger update can arrive before the original 422 response. A newer review
  // clears that response's transient fallback as well as the server's waiting projection.
  useEffect(() => { setAwaitingRecheck(false); }, [recheck, verification?.supervision?.updated_at, row.asked_at]);
  const reviewWaiting = !!recheck || awaitingRecheck;
  const state = handled && result === "idle" ? "handled" : result;
  // Admit either action synchronously, before React disables the other button.
  const ownAdmission = useRef(false);
  const admitted = admission ?? ownAdmission;
  const button = acceptLabel(row);
  const acceptance = !!verification && (!row.outcome || verifyDrawerContent != null);
  // the primary button (and the settled word) on its own full-width line while the row is narrow
  const full = acceptance ? "" : stacked ? "w-full" : "@max-md:w-full";
  const deciding = row.outcome === "decide";
  const [changed, setChanged] = useState(false);
  const reviewPermissions = deciding && (changed || hasExecutionOffer(verification?.ask));
  const settled = state === "accepted" || state === "recorded" || state === "pending" || state === "handled" || state === "finished";
  // A decision with nothing recommended can still be finished, but has nothing to take.
  const takes = !deciding || !!row.recommend || reviewPermissions;
  const accept = () => {
    if (reviewPermissions) {
      navigate({ name: "todos", id: row.id, manager: manager ?? verification?.manager });
      return;
    }
    if (!row.asked_at || admitted.current || state !== "idle" || reviewWaiting) return;
    admitted.current = true;
    onBusyChange?.(true);
    setState("busy");
    acceptBrief(row.id, row.asked_at, undefined, manager).then(
      (res) => setState(res),
      (e) => {
        admitted.current = false;
        onBusyChange?.(false);
        setState("idle");
        if (e instanceof ApiError && e.code === "execution_permission_changed") {
          setChanged(true);
          toast(t("assistant-decisionrow.execution_changed"), "error");
        } else if (e instanceof ApiError && e.code === "todo_accept_delivery_changed") {
          setAwaitingRecheck(true);
          void refreshTodos({ invalidate: true });
        } else if (recordedRefusal(e)) {
          // kept, refused before anything was typed: not a failed answer; Accept again sends it (#25289)
          toast(t("assistant-brief.recorded_refused"));
        } else {
          toast(t("assistant-brief.accept_failed", { error: errorText(e) }), "error");
        }
      },
    );
  };
  const finish = () => {
    if (!stacked || !row.asked_at || admitted.current || state !== "idle") return;
    admitted.current = true;
    onBusyChange?.(true);
    setState("finishing");
    // User completion only: unlike /accept, PATCH never routes the recommendation to the Agent.
    updateTodo(row.id, { done: true }).then(
      (todo) => {
        setState("finished");
        // putTodo merges optional fields; explicitly clear the ask omitted by a completed todo.
        putTodo({ ...todo, ask: todo.ask });
        void refreshTodos();
        toast(t("assistant-brief.finished"), "ok");
      },
      (e) => {
        admitted.current = false;
        onBusyChange?.(false);
        setState("idle");
        toast(t("assistant-brief.finish_failed", { error: errorText(e) }), "error");
      },
    );
  };
  const reviewStatus = reviewWaiting && (
    <div role="status" data-acceptance-recheck className="rounded-control border border-line bg-surface p-3 text-sm leading-relaxed">
      <div className="font-medium text-ink">{recheck ? acceptanceRecheckText(verification?.supervision) : t("assistant-brief.recheck_loading")}</div>
      {recheck && <div className="mt-1 text-label text-ink-2">{t(recheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}</div>}
    </div>
  );
  const actions = <>
    {!settled && secondary}
    {settled ? (
      <span className={cx("shrink-0 text-[12.5px] text-ink-2", full)} data-brief-accepted={state}>
        {t(state === "finished" ? "assistant-brief.finished" : state === "handled" ? "assistant-brief.handled" : state === "recorded" ? "assistant-brief.recorded_not_delivered" : state === "pending" ? "assistant-brief.recorded_pending_delivery" : deciding ? "assistant-brief.taken" : row.outcome ? "assistant-brief.noted" : "assistant-brief.accepted")}
      </span>
    ) : takes ? (
      <Button tone="primary" size={acceptance ? "sm" : undefined} className={cx(full, acceptance && "font-normal!", verifyDrawerContent != null && "touch-hit")} busy={state === "busy"} disabled={blocked || (!reviewPermissions && (reviewWaiting || !row.asked_at || state === "finishing" || returnBusy))} title={reviewPermissions ? t("assistant-decisionrow.execution_review") : button.title} onClick={accept}>
        {reviewPermissions ? t("assistant-decisionrow.execution_review") : verifyDrawerContent != null ? t("assistant-tasks.verify_pass") : button.label}
      </Button>
    ) : null}
    {!settled && acceptance && <GoalReturn todo={verification} disabled={blocked || state !== "idle"} onBusyChange={setReturnBusy} />}
  </>;
  if (verifyDrawerContent != null) return (
    <VerifyDrawerLayout actions={actions} footerStart={<>
      <EvidenceLinks verification ask={{ link: row.evidence_link, links: row.links }} todoId={row.id} />
      {acceptance && !settled && <VerificationFollowUp todo={verification} disabled={blocked || state !== "idle"} textLink />}
    </>}>
      {reviewStatus}
      {verifyDrawerContent}
    </VerifyDrawerLayout>
  );
  // In the chat's brief an acceptance is a card of its own (card audit P1, the owner's Q4, 2026-12-06): what it waits for
  // and the task, "Is this done?", what it says it did, Pass and Return as answer rows each saying what follows, and Open
  // at the foot. The same actions as the row; the tray, To-dos and Inbox keep the row, and the Labs drawer its layout.
  // Inside the brief (itself a card) it is drawn as the task decision card is inside the tray: on the row's fill, its
  // answer rows the surface, no shadow (DESIGN_SYSTEM, "The task decision card", #23243).
  if (card && acceptance) return (
    <div className="flex flex-col gap-2.5 rounded-control bg-field p-3" data-brief-row="accept" data-accept-card>
      <div className="flex flex-col gap-1.5">
        <CardHead
          word={settled ? t(state === "finished" ? "assistant-brief.finished" : state === "handled" ? "assistant-brief.handled" : state === "recorded" ? "assistant-brief.recorded_not_delivered" : "assistant-brief.accepted") : t("assistant-brief.accept_card_word")}
          name={row.title}
          onName={() => openTask(row.id)}
          nameTitle={t("assistant-brief.open_row", { title: row.title })}
          settled={settled}
        />
        {!settled && <CardQuestion>{t("assistant-brief.accept_card_question")}</CardQuestion>}
      </div>
      <CardBlock label={t("assistant-brief.accept_card_said")}>
        {row.verdict && <div className="text-meta [overflow-wrap:anywhere]" data-brief-verdict="deployed">{row.verdict}</div>}
        {row.detail && <div className="line-clamp-4 text-label leading-relaxed text-ink-2 [overflow-wrap:anywhere]" title={row.detail}>{row.detail}</div>}
        {!hideDeliverables && <><TaskGoal todo={verification} /><Suspense fallback={null}><TaskDeliverables todo={verification} /></Suspense></>}
        <EvidenceLinks verification ask={{ link: row.evidence_link, links: row.links }} todoId={row.id} />
      </CardBlock>
      <div className="text-label text-ink-3" data-brief-meta>{meta(row)}</div>
      {reviewStatus}
      {!settled && (
        <div className="flex flex-col gap-1.5" data-accept-options>
          {takes && (
            <CardOption label={t("assistant-brief.accept")} detail={t("assistant-brief.accept_card_pass_detail")} recommended
              busy={state === "busy"} disabled={blocked || reviewWaiting || !row.asked_at || state === "finishing" || returnBusy} onClick={accept} testId="accept-pass" onFill />
          )}
          <GoalReturn todo={verification} disabled={blocked || state !== "idle"} onBusyChange={setReturnBusy} option={{ detail: t("assistant-brief.accept_card_return_detail") }} />
        </div>
      )}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <button type="button" className="touch-hit text-meta text-ink-2 hover:text-ink" title={t("assistant-brief.open_row", { title: row.title })} onClick={() => openTask(row.id)}>{t("assistant-brief.accept_card_look")}</button>
        {!settled && <VerificationFollowUp todo={verification} disabled={blocked || state !== "idle"} textLink />}
      </div>
    </div>
  );
  return (
    <div className="@container" data-brief-row="accept" data-tray-accept={stacked && !!verification && !settled || undefined}>
    {/* Narrow (the tray, a phone's chat column; `stacked` always): the words take the whole width, the secondary buttons
        one row under them and the primary its own full-width line, so the words are never a four-letter column (#5569). */}
    <div className={cx("flex items-center", stacked ? "flex-wrap gap-x-2 gap-y-3 py-0.5" : "gap-3 py-1.5 @max-md:flex-wrap @max-md:gap-y-2")}>
      {/* stacked, top to bottom: the task, what is asked, what is recommended, how long it has waited; the buttons
          follow after a larger gap, so the words and the actions read as two groups */}
      <div className={cx("min-w-0", stacked ? "flex w-full flex-col gap-1.5" : "flex-1 @max-md:w-full @max-md:flex-none")}>
        {!hideTitle && <div className={cx("font-medium [overflow-wrap:anywhere]", stacked ? "text-sm font-semibold" : "text-[13.5px]")}>{row.title}</div>}
        {reviewStatus}
        {row.verdict && (
          <div className={cx("[overflow-wrap:anywhere]", stacked ? "text-sm leading-relaxed" : "text-[12.5px]")} data-brief-verdict={row.outcome ?? "deployed"}>
            {row.verdict}
          </div>
        )}
        {row.detail && <BriefDetail row={row} />}
        {verification && !hideDeliverables && <><TaskGoal todo={verification} /><Suspense fallback={null}><TaskDeliverables todo={verification} /></Suspense></>}
        <EvidenceLinks verification={!row.outcome} ask={{ link: row.evidence_link, links: row.links }} todoId={row.id} />
        {row.recommend && <div className="text-label text-ink-2 [overflow-wrap:anywhere]" data-brief-recommend>{t("assistant-brief.recommend", { option: row.recommend })}</div>}
        <div className={cx("text-label", stacked ? "text-ink-3" : "text-ink-2")} data-brief-meta>{meta(row)}</div>
      </div>
      {acceptance ? <button type="button" className="touch-hit text-meta text-accent" title={t("assistant-brief.open_row", { title: row.title })} onClick={() => openTask(row.id)}>{t("assistant-brief.open")}</button> : <Button title={t("assistant-brief.open_row", { title: row.title })} onClick={() => openTask(row.id)}>{t("assistant-brief.open")}</Button>}
      {acceptance && !settled && <VerificationFollowUp todo={verification} disabled={blocked || state !== "idle"} textLink /> }
      {/* Only the live Pending row can finish a task; historical brief snapshots must not end a newer run. */}
      {stacked && deciding && !settled && (
        <Button busy={state === "finishing"} disabled={blocked || !row.asked_at || state === "busy"} title={t("assistant-brief.finish_row", { title: row.title })} onClick={finish}>
          {t("assistant-brief.finish")}
        </Button>
      )}
      <div data-acceptance-footer={acceptance || undefined} data-tray-accept-actions={stacked && !!verification && !settled || undefined} className={cx(acceptance ? "mt-2 flex w-full flex-wrap justify-end gap-2 border-t border-line py-2" : "contents", stacked && verification && !settled && "[[data-assistant-tray]_&]:flex [[data-assistant-tray]_&]:w-full [[data-assistant-tray]_&]:flex-wrap [[data-assistant-tray]_&]:justify-end [[data-assistant-tray]_&]:gap-2 [[data-assistant-tray]_&]:py-2")}>
      {actions}
      </div>
    </div>
    </div>
  );
}

/** What the Handled button of a question that can wait says: idle, the hub took it, or it was not in the queue any more. */
type Marking = "idle" | "busy" | "marked" | "handled";

function LaterRow({ row, conversation }: { row: BriefRow; conversation: string }) {
  const [state, setState] = useState<Marking>("idle");
  const mark = () => {
    if (state !== "idle") return;
    setState("busy");
    handledLater(row.id, conversation).then(
      (res) => setState(res),
      (e) => {
        setState("idle");
        toast(t("assistant-brief.later_failed", { error: String(e instanceof Error ? e.message : e) }), "error");
      },
    );
  };
  const { open, action } = rowOpen(row);
  const done = state === "marked" || state === "handled";
  const marked = done ? <span data-brief-marked={state}>{t(state === "marked" ? "assistant-brief.later_marked" : "assistant-brief.handled")}</span> : undefined;
  const label = t("assistant-brief.later_done_row", { title: row.title });
  // the row opens its chat; Handled takes it off the list from the row's end, as the trays' × does
  if (open) return <DigestRow testId="later" mark={{ icon: "chat", tone: "text-ink-3" }} title={row.title} detail={meta(row)} state={marked} open={open}
    remove={done ? undefined : { label, onClick: mark, busy: state === "busy" }} />;
  return (
    <DigestRow testId="later" mark={{ icon: "chat", tone: "text-ink-3" }} title={row.title} detail={meta(row)} state={marked}
      action={<span className="flex shrink-0 items-center gap-2">
        {action}
        {!done && <Button busy={state === "busy"} title={label} onClick={mark}>{t("assistant-brief.later_done")}</Button>}
      </span>} />
  );
}

export function BriefCard({ item }: { item: FeedItem }) {
  const body: BriefBody | undefined = briefBody(item);
  if (!body) return null;
  const manager = body.accept.length ? feedItemManager(item) : undefined;
  const past = body.failed.length + body.done.length;
  return (
    <div className="flex flex-col rounded-card bg-surface p-4 shadow-card" data-testid="brief-card">
      {/* the digest look it shares with the main chat's Today card (S16): one line per section, an empty one that line
          alone, compact rows, times by the one time rule; the sections stay the Lark card's */}
      <DigestHead title={body.title || t("assistant-brief.title")} at={body.at} />

      {body.waiting_unknown ? (
        <Section title={stateName("needs_you")} count="?">
          <div className="py-1 text-meta text-ink-2">{t("assistant-brief.waiting_unknown")}</div>
        </Section>
      ) : (
        <Section title={stateName("needs_you")} count={body.waiting.length}>
          {body.waiting.map((r) => (
            <WaitingRow key={r.id} row={r} />
          ))}
        </Section>
      )}

      <Section title={t("assistant-brief.past_head", { hours: body.hours, done: body.done_total, failed: body.failed_total })} empty={past === 0}>
        {body.failed.map((x) => (
          <DigestRow key={`${x.kind}-${x.id}-${x.at}`} testId="failed" mark={{ icon: "warning", tone: "text-red" }} title={x.title}
            detail={failedLine(x)} at={x.at} />
        ))}
        {body.done.map((x) => (
          <DigestRow key={x.id} testId="done" mark={{ icon: "check", tone: "text-green" }} title={x.title} at={x.at} open={() => openTask(x.id)} />
        ))}
        <More n={body.done_total + body.failed_total - past} />
      </Section>

      <Section title={t("assistant-brief.sec_accept")} count={body.accept.length}>
        {body.accept.map((r) => (
          <BriefAcceptRow key={r.id + (r.asked_at ?? "")} row={r} manager={manager} />
        ))}
      </Section>
      {body.later.length > 0 && (
        <Section title={t("assistant-brief.sec_later")} count={body.later_total}>
          {body.later.map((r) => (
            <LaterRow key={r.id} row={r} conversation={item.conversation} />
          ))}
          <More n={body.later_total - body.later.length} text="assistant-brief.later_more" />
        </Section>
      )}
      {body.deferred_supervision.length > 0 && (
        <Section title={t("assistant-brief.supervision_deferred")} count={body.deferred_supervision.length}>
          {body.deferred_supervision.map((row) => (
            <DigestRow key={row.id} testId="deferred" mark={{ icon: "list", tone: "text-ink-3" }} title={row.title} detail={row.reason}
              open={() => openTask(row.todo_id)} />
          ))}
        </Section>
      )}
      {body.contributions.map((entry) => (
        <Section key={entry.extension_id + ":" + entry.contribution_id} title={entry.title}>
          <div className="space-y-1 py-1 text-meta [overflow-wrap:anywhere]">
            {entry.facts.map((fact, i) => <p key={i}>{fact}</p>)}
            {entry.sections.map((section, i) => (
              <div key={i}>
                <h4 className="font-medium">{section.title}</h4>
                <p className="whitespace-pre-line text-ink-2">{section.body}</p>
              </div>
            ))}
          </div>
        </Section>
      ))}
      {body.progress_total > 0 && (
        <Section title={t("assistant-brief.sec_progress")} count={body.progress_total}>
          {body.progress.map((p) => (
            <DigestRow key={p.id} testId="progress" mark={{ dot: "bg-orange" }} title={p.title}
              detail={<TodoStageBar stage={p.stage} stageKind={p.stage_kind} />}
              open={() => openTask(p.id)} />
          ))}
          <More n={body.progress_total - body.progress.length} />
        </Section>
      )}
      {/* The week's recommended setup (#5085): the hub's own counts and words, drawn as they came. Opening the settings
          page is all a row does: nothing is turned on from here. At most once a week, so its own chunk (#11794). */}
      {body.setup.length > 0 && <Suspense fallback={null}><BriefSetupRows setup={body.setup} /></Suspense>}
    </div>
  );
}

function BriefDetail({ row }: { row: BriefRow }) {
  const [expanded, setExpanded] = useState(false);
  const clamp = useClamped<HTMLDivElement>(expanded, "y", row.detail);
  const long = !row.outcome && (row.detail?.length ?? 0) > 2000;
  return <div>
    <div ref={clamp.ref} className={cx("text-label text-ink-2 [overflow-wrap:anywhere]", !row.outcome && "leading-relaxed", long && !expanded && "line-clamp-[30]")}>
      <DecisionContent text={row.detail ?? ""} mid={row.machine_id} />
    </div>
    {long && (expanded || clamp.cut) && <button type="button" className="touch-hit text-label text-accent" aria-expanded={expanded} onClick={() => setExpanded((value) => !value)}>{t(expanded ? "ui-disclosure.show_less" : "ui-disclosure.full_text")}</button>}
  </div>;
}
