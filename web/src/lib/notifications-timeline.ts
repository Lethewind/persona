// The Inbox's History tab (#22964): what Persona told you, newest first. notify_user records and scheduled-task
// pushes/runs, with the hub's own handled / unhandled state, plus the cards you answered and the to-do decisions you
// made, as history. A card or a decision still waiting for you is not here: it has one home, Needs you (the action
// bar's tray and the Inbox's Needs you), so it is never shown twice. Nothing here is counted: a count of what needs you
// comes from the hub. Kept off the first screen (imported only by the lazy History tab).
import { formatList, t } from "../i18n";
import { conversationPage } from "./conversation-page";
import { conversationTitle } from "./conversations";
import { sessionTitle } from "./format";
import { homeNeedsYouDecisions } from "./home-needs-you";
import type { Route } from "./router";
import type { Run } from "./routines";
import { decisionDismissed, latestReview, reviewState } from "./supervision";
import { isCancelled, type Todo } from "./todos";
import type { Interaction, Machine, Session } from "./types";

export type AssistantNotificationAckState = "unhandled" | "handled";

export type BackgroundSeenSurface = "main" | "routines";

export interface BackgroundSeen {
  main_seen_at?: string;
  main_seen_by_session?: Record<string, string>;
  routines_seen_at?: string;
}

export interface AssistantNotificationsResponse {
  notifications?: AssistantNotification[];
  background_seen?: BackgroundSeen;
  unhandled_count?: number;
  unhandled_routine_count?: number;
  schedule_incomplete?: boolean;
  handled_run_ids?: string[];
  handled_run_ids_complete?: boolean;
}

export interface AssistantNotificationAck {
  state: AssistantNotificationAckState | (string & {});
  at?: string;
}

export interface AssistantNotification {
  id: string;
  kind: "notify_user" | "routine_push" | (string & {});
  source?: string;
  title: string;
  body?: string;
  at: string;
  machine_id?: string;
  session_id?: string;
  conversation_title?: string;
  todo_id?: string;
  task_id?: string;
  task_title?: string;
  run_id?: string;
  run_status?: "ok" | "failed" | "skipped" | (string & {});
  space?: string;
  held?: boolean;
  held_reason?: string;
  ack?: AssistantNotificationAck;
}

export interface InteractionHistoryResolution {
  answered_by?: string;
  allow?: boolean;
  option?: string;
  answers?: Record<string, string>;
  reason?: string;
  dismiss?: boolean;
}

/** Who answered a card, as the manager recorded it when it took the answer (interactions.answered_via, #22663). */
export interface InteractionAnsweredVia {
  /** device | extension | token (the hub token or a pairing code: no device) | channel (a chat channel's button). */
  kind: string;
  device_id?: string;
  /** The device's name when it answered. */
  device?: string;
  platform?: string;
  role?: string;
  extension?: string;
  channel?: string;
  owner?: boolean;
}

export interface InteractionHistoryRecord {
  interaction: Interaction;
  status: string;
  resolution?: InteractionHistoryResolution;
  resolved_at?: string;
  reanswerable?: boolean;
  ended_by?: string;
  answered_via?: InteractionAnsweredVia;
}

export type UnifiedNotificationKind = "notify_user" | "needs_user" | "interaction" | "routine_push";
export type UnifiedNotificationStatus = "unhandled" | "handled";
export type UnifiedNotificationTypeFilter = "all" | UnifiedNotificationKind;

export type UnifiedNotificationLinkKind = "conversation" | "session" | "todo" | "request";

export interface UnifiedNotificationLink {
  kind: UnifiedNotificationLinkKind;
  route: Route;
}

export type UnifiedNotificationOutcomeKind =
  | "answered"
  | "answered_by_assistant"
  | "allowed"
  | "declined"
  | "resolved"
  | "expired"
  | "cancelled"
  | "dismissed"
  | "accepted"
  | "done"
  | "rework"
  | "ongoing";

export interface UnifiedNotificationItem {
  id: string;
  kind: UnifiedNotificationKind;
  status: UnifiedNotificationStatus;
  title: string;
  summary?: string;
  at: string;
  sourceLabel?: string;
  interactionKind?: Interaction["kind"];
  runStatus?: "ok" | "failed" | "skipped";
  held?: boolean;
  heldReason?: string;
  outcomeKind?: UnifiedNotificationOutcomeKind;
  outcomeText?: string;
  /** Where a card was answered (a device, an extension, a chat channel); absent for older cards and answers given for the user. */
  answeredVia?: InteractionAnsweredVia;
  /** Each question a card asked and the answer it got (#23839), for the details panel; a card that asked one has one
   *  pair, and a permission card none. The row keeps showing `outcomeText`, which joins them into a line. */
  answers?: { label: string; answer?: string }[];
  /** What a permission card asked for, as it came: the tool's name and its input (#23839), for the details panel. */
  raw?: string;
  /** The tool a permission card names and the command it would run, which the clients turn into the card's title in
   *  the owner's words (lib/permission-title.ts, spec/fixtures/permission-title/cases.json). */
  toolName?: string;
  toolCommand?: string;
  primaryLink?: UnifiedNotificationLink;
  secondaryLink?: UnifiedNotificationLink;
  ackId?: string;
  canAck?: boolean;
}

export type HeldReasonKey =
  | "held_reason_not_owner_action"
  | "held_reason_quote_unverified"
  | "held_reason_quote_used"
  | "held_reason_briefing"
  | "held_reason_silent"
  | "held_reason_dedup_12h"
  | "held_reason_fragment_batch"
  | "held_reason_immersive"
  | "held_reason_quiet"
  | "held_reason_deep_deferred"
  | "held_reason_generic";

/** Maps a held notification's wire held_reason to a localized plain-language notifications.* key. */
export function notificationHeldReasonKey(held: boolean | undefined, reason: string | undefined): HeldReasonKey | undefined {
  if (!held) return undefined;
  switch (reason?.trim()) {
    case "decision_gate_not_owner_action":
      return "held_reason_not_owner_action";
    case "decision_gate_quote_unverified":
      return "held_reason_quote_unverified";
    case "decision_gate_quote_used":
      return "held_reason_quote_used";
    case "ln_p1_held":
      return "held_reason_briefing";
    case "ln_p2_silent":
      return "held_reason_silent";
    case "ln_dedup_12h":
      return "held_reason_dedup_12h";
    case "attn_fragment_batch":
      return "held_reason_fragment_batch";
    case "attn_immersive_held":
      return "held_reason_immersive";
    case "attn_quiet_held":
      return "held_reason_quiet";
    case "attn_deep_deferred":
      return "held_reason_deep_deferred";
    default:
      return "held_reason_generic";
  }
}

export interface BuildUnifiedNotificationsInput {
  notifications: readonly AssistantNotification[];
  /** The cards still waiting: not drawn (Needs you is their home), only kept out of the answered ones. */
  pendingInteractions: readonly Interaction[];
  interactionHistory: readonly InteractionHistoryRecord[];
  todos: readonly Todo[];
  conversations?: readonly Session[];
  agentSessions?: readonly Session[];
  machines?: readonly Machine[];
  directionNames?: ReadonlyMap<string, string>;
  assistantMachineId?: string;
  assistantMainId?: string;
  manager?: string;
  ackSupported?: boolean;
}

/** Converts `/assistant/runs` into fallback notification records when connected to an older hub without `/assistant/notifications`. */
export function runsToFallbackNotifications(runs: readonly Run[]): AssistantNotification[] {
  const out: AssistantNotification[] = [];
  for (const r of runs) {
    const extra = r as Run & { condition_skipped?: boolean; ended?: boolean };
    if (!r.id || r.owner_skipped || r.quiet || extra.condition_skipped || extra.ended) continue; // quiet: nothing to report (#20495)
    if (!r.session_id && r.status !== "failed") continue;
    out.push({
      id: `run:${r.id}`,
      kind: "routine_push",
      source: "schedule_run",
      title: r.title,
      body: r.error || undefined,
      at: r.at || r.due || "",
      machine_id: r.machine_id,
      session_id: r.session_id,
      task_id: r.ref_id,
      task_title: r.title,
      run_id: r.id,
      run_status: r.delivery_unknown || (r.status === "ok" && r.phase !== "succeeded") ? undefined : r.status,
      ack: { state: "unhandled" },
    });
  }
  return out;
}

function parseTimestamp(ts: string | undefined): number {
  if (!ts) return Number.NEGATIVE_INFINITY;
  const parsed = Date.parse(ts);
  return Number.isNaN(parsed) ? Number.NEGATIVE_INFINITY : parsed;
}

function machineLabel(machines: readonly Machine[] | undefined, mid: string | undefined): string | undefined {
  if (!mid || !machines?.length) return undefined;
  return machines.find((m) => m.id === mid)?.name?.trim() || undefined;
}

function findConversation(conversations: readonly Session[] | undefined, sid: string | undefined): Session | undefined {
  if (!sid || !conversations?.length) return undefined;
  return conversations.find((c) => c.session_id === sid);
}

function findAgentSession(sessions: readonly Session[] | undefined, mid: string | undefined, sid: string | undefined): Session | undefined {
  if (!sid || !sessions?.length) return undefined;
  return sessions.find((s) => s.session_id === sid && (!mid || s.machine_id === mid));
}

function isAssistantConversation(
  sid: string | undefined,
  mid: string | undefined,
  conversations: readonly Session[] | undefined,
  assistantMainId: string | undefined,
  assistantMachineId: string | undefined,
  agentSession: Session | undefined,
): boolean {
  if (!sid) return false;
  if (assistantMainId && sid === assistantMainId) return true;
  if (findConversation(conversations, sid)) return true;
  if (agentSession?.assistant) return true;
  if (!agentSession && assistantMachineId && mid === assistantMachineId) return false;
  return false;
}

/** What each of a card's questions is called, in order: its header, else its words. */
function questionNames(ix: Interaction): string[] {
  return (ix.questions ?? []).map((q) => q.header?.trim() || q.question?.trim() || "").filter(Boolean);
}

/** A card that asked several questions at once (#23282): its record names them all and pairs each answer with its
 *  question, so it never reads as if the first question got every answer. */
const severalQuestions = (ix: Interaction) => (ix.questions?.length ?? 0) > 1;

function interactionTitle(ix: Interaction): string {
  if (severalQuestions(ix)) {
    const names = questionNames(ix);
    if (names.length > 0) return formatList(names);
  }
  const firstQuestion = ix.questions?.[0];
  const header = firstQuestion?.header?.trim();
  const question = firstQuestion?.question?.trim();
  if (header) return header;
  if (question) return question;
  if (ix.kind === "plan") return t("notifications.plan_title");
  if (ix.kind === "elicitation") return t(ix.elicitation?.mode === "url" ? "notifications.link_title" : "notifications.form_title");
  if (ix.tool_name?.trim()) return ix.tool_name.trim();
  return "";
}

function interactionSummary(ix: Interaction): string | undefined {
  // several questions: the answer pairs say each one's name; their full words stay in the conversation
  if (severalQuestions(ix)) return undefined;
  const firstQuestion = ix.questions?.[0];
  if (firstQuestion?.question?.trim() && firstQuestion.question.trim() !== interactionTitle(ix)) {
    return firstQuestion.question.trim();
  }
  if (ix.tool_input && typeof ix.tool_input === "object") {
    const input = ix.tool_input as Record<string, unknown>;
    for (const key of ["command", "description", "file_path", "path", "url", "prompt"]) {
      const value = input[key];
      if (typeof value === "string" && value.trim()) return value.trim();
    }
  }
  return undefined;
}

/** A several-question card's answers, each after its question's name, in the questions' order (`answers` is keyed by a
 *  question's words, or its header); an answer whose question is no longer there comes after them as it is. */
function pairedAnswers(answers: Record<string, string>, ix: Interaction): string | undefined {
  const used = new Set<string>();
  const parts: string[] = [];
  for (const q of ix.questions ?? []) {
    const key = [q.question, q.header].find((k): k is string => Boolean(k && !used.has(k) && answers[k]?.trim()));
    if (!key) continue;
    used.add(key);
    parts.push(t("notifications.answer_pair", { question: q.header?.trim() || q.question?.trim() || key, answer: answers[key].trim() }));
  }
  for (const [k, v] of Object.entries(answers)) if (!used.has(k) && v?.trim()) parts.push(v.trim());
  return parts.length > 0 ? parts.join(" · ") : undefined;
}

/** Each question of a card with the answer it got, for the details panel: the question as it was asked (its header
 *  names it when there is one), and the answer when the record has one. A permission card asks nothing, so it has
 *  none; an answer the record kept under a name no question carries is listed on its own. */
function answerPairs(res: InteractionHistoryResolution | undefined, ix: Interaction): { label: string; answer?: string }[] {
  const answers = res?.answers && typeof res.answers === "object" ? res.answers : undefined;
  const used = new Set<string>();
  const out: { label: string; answer?: string }[] = [];
  for (const q of ix.questions ?? []) {
    const key = [q.question, q.header].find((k): k is string => Boolean(k && !used.has(k) && answers?.[k]?.trim()));
    if (key) used.add(key);
    const header = q.header?.trim();
    const question = q.question?.trim();
    const label = header && question && header !== question ? t("notifications.answer_pair", { question: header, answer: question }) : header || question || "";
    if (!label) continue;
    out.push({ label, answer: (key && answers?.[key].trim()) || (out.length === 0 ? res?.option?.trim() : undefined) || undefined });
  }
  for (const [k, v] of Object.entries(answers ?? {})) if (!used.has(k) && v?.trim()) out.push({ label: k, answer: v.trim() });
  return out;
}

/** What a permission card asked for, as it came: the tool's name over its input. */
function interactionRaw(ix: Interaction): string | undefined {
  const tool = ix.tool_name?.trim();
  const input = ix.tool_input && typeof ix.tool_input === "object" ? JSON.stringify(ix.tool_input, null, 2) : undefined;
  if (!tool && !input) return undefined;
  return [tool, input].filter(Boolean).join("\n");
}

function formatResolutionAnswer(res: InteractionHistoryResolution | undefined, ix: Interaction): string | undefined {
  if (!res) return undefined;
  if (res.option?.trim()) return res.option.trim();
  if (res.answers && typeof res.answers === "object" && severalQuestions(ix)) return pairedAnswers(res.answers, ix);
  if (res.answers && typeof res.answers === "object") {
    const vals = Object.values(res.answers)
      .map((v) => v?.trim())
      .filter((v): v is string => Boolean(v));
    if (vals.length > 0) return vals.join(", ");
  }
  if (res.reason?.trim()) return res.reason.trim();
  return undefined;
}

function interactionOutcome(rec: InteractionHistoryRecord, ix: Interaction): { kind: UnifiedNotificationOutcomeKind; text?: string } {
  const status = rec.status?.toLowerCase() ?? "";
  if (status === "expired") return { kind: "expired" };
  if (status === "cancelled" || status === "canceled") return { kind: "cancelled" };
  if (rec.resolution?.dismiss) return { kind: "dismissed", text: rec.resolution.reason?.trim() || undefined };
  const answer = formatResolutionAnswer(rec.resolution, ix);
  if (answer) {
    return {
      kind: rec.resolution?.answered_by === "assistant" ? "answered_by_assistant" : "answered",
      text: answer,
    };
  }
  if (typeof rec.resolution?.allow === "boolean" && !rec.resolution.answered_by) {
    return { kind: rec.resolution.allow ? "allowed" : "declined" };
  }
  return { kind: "resolved" };
}

function interactionLink(
  ix: Interaction,
  pending: boolean,
  conversations: readonly Session[] | undefined,
  agentSessions: readonly Session[] | undefined,
  assistantMainId: string | undefined,
  assistantMachineId: string | undefined,
  manager: string | undefined,
): UnifiedNotificationLink | undefined {
  const agentSession = findAgentSession(agentSessions, ix.machine_id, ix.session_id);
  const conv = findConversation(conversations, ix.session_id);
  if (ix.session_id && isAssistantConversation(ix.session_id, ix.machine_id, conversations, assistantMainId, assistantMachineId, agentSession)) {
    const space = conv?.space || agentSession?.space;
    return {
      kind: "conversation",
      route: space
        ? { name: "track", slug: space, sid: ix.session_id }
        : conversationPage(ix.session_id, ix.machine_id, ix.manager || manager, undefined, Boolean(ix.machine_id)),
    };
  }
  if (ix.machine_id && ix.session_id) {
    return {
      kind: "session",
      route: { name: "session", mid: ix.machine_id, sid: ix.session_id },
    };
  }
  if (pending && ix.id) {
    return { kind: "request", route: { name: "request", id: ix.id } };
  }
  return undefined;
}

function todoDirectionName(
  todo: Todo,
  directionNames: ReadonlyMap<string, string> | undefined,
  conversations: readonly Session[] | undefined,
): string | undefined {
  const explicit = todo.effective_direction_name?.trim();
  if (explicit) return explicit;
  const id = todo.effective_direction_id?.trim() || todo.direction_id?.trim() || todo.supervision?.supervisor?.trim() || todo.origin?.trim() || "";
  if (!id) return undefined;
  const cached = directionNames?.get(id)?.trim();
  if (cached) return cached;
  const conv = findConversation(conversations, id);
  return conv ? conversationTitle(conv) : undefined;
}

function todoOutcome(todo: Todo): UnifiedNotificationOutcomeKind {
  if (isCancelled(todo)) return "cancelled";
  if (decisionDismissed(todo)) return "dismissed";
  const latest = latestReview(todo.supervision)?.verdict;
  if (latest === "accepted") return "accepted";
  if (latest === "rework") return "rework";
  if (todo.done_at) return "done";
  const state = todo.supervision?.state;
  if (state === "pending_review" || state === "user_check" || state === "parked") return "ongoing";
  return "resolved";
}

function normalizeRunStatus(status: string | undefined): "ok" | "failed" | "skipped" | undefined {
  if (status === "ok" || status === "failed" || status === "skipped") return status;
  return undefined;
}

export function buildUnifiedNotifications(input: BuildUnifiedNotificationsInput): UnifiedNotificationItem[] {
  const {
    notifications,
    pendingInteractions,
    interactionHistory,
    todos,
    conversations,
    agentSessions,
    machines,
    directionNames,
    assistantMachineId,
    assistantMainId,
    manager,
    ackSupported = true,
  } = input;

  const items: UnifiedNotificationItem[] = [];

  // 1. Pending interactions (already filtered to user-visible cards): Needs you's, never drawn here.
  const pendingInteractionIds = new Set(pendingInteractions.map((ix) => ix.id).filter(Boolean));

  // 2. Resolved interaction history (deduplicated against pending interaction IDs).
  const seenHistoryIds = new Set<string>();
  for (const rec of interactionHistory) {
    const ix = rec.interaction;
    if (!ix?.id || pendingInteractionIds.has(ix.id) || seenHistoryIds.has(ix.id)) continue;
    seenHistoryIds.add(ix.id);
    const agentSession = findAgentSession(agentSessions, ix.machine_id, ix.session_id);
    const conv = findConversation(conversations, ix.session_id);
    // where the card came from: the conversation or session as this client knows it, then the name the record itself
    // carries (a session this client has not loaded, #23839, as iPhone reads it), then the machine's name
    const sourceLabel =
      (conv ? conversationTitle(conv) : undefined) ||
      (agentSession ? sessionTitle(agentSession) : undefined) ||
      ix.session_title?.trim() ||
      machineLabel(machines, ix.machine_id);
    const outcome = interactionOutcome(rec, ix);
    items.push({
      id: `ix:${ix.id}`,
      kind: "interaction",
      status: "handled",
      title: interactionTitle(ix),
      summary: interactionSummary(ix),
      at: rec.resolved_at || ix.created_at || "",
      sourceLabel,
      interactionKind: ix.kind,
      outcomeKind: outcome.kind,
      outcomeText: outcome.text,
      answers: answerPairs(rec.resolution, ix),
      raw: interactionRaw(ix),
      toolName: ix.tool_name?.trim() || undefined,
      toolCommand: typeof (ix.tool_input as Record<string, unknown> | undefined)?.command === "string" ? String((ix.tool_input as Record<string, string>).command).trim() : undefined,
      answeredVia: rec.answered_via,
      primaryLink: interactionLink(ix, false, conversations, agentSessions, assistantMainId, assistantMachineId, manager),
    });
  }

  // 3. Cross-direction needs_user to-do decisions already made. Open ones (homeNeedsYouDecisions) are Needs you's.
  const openDecisionIds = new Set(homeNeedsYouDecisions(todos).map((todo) => todo.id));
  for (const todo of todos) {
    if (openDecisionIds.has(todo.id)) continue;
    const reviews = todo.supervision?.reviews ?? [];
    const lastNeedsUserReview = [...reviews].reverse().find((r) => r.verdict === "needs_user");
    const hadNeedsUser = Boolean(lastNeedsUserReview || todo.decision_review?.dismissal_id);
    if (!hadNeedsUser) continue;
    // Exclude items still pending under agent_asks or held for_briefing: only resolved / answered ones are history.
    const resolved =
      Boolean(todo.done_at) ||
      isCancelled(todo) ||
      decisionDismissed(todo) ||
      (reviewState(todo) !== "needs_user" && Boolean(reviews.at(-1)));
    if (!resolved) continue;
    const latest = latestReview(todo.supervision);
    const todoRoute: Route = { name: "todos", id: todo.id, ...(todo.manager ? { manager: todo.manager } : {}) };
    const originLink: UnifiedNotificationLink | undefined = todo.origin
      ? {
          kind: "conversation",
          route: conversationPage(todo.origin, assistantMachineId, todo.manager || manager, undefined, Boolean(assistantMachineId)),
        }
      : undefined;
    items.push({
      id: `todo:${todo.id}`,
      kind: "needs_user",
      status: "handled",
      title: todo.title,
      summary: lastNeedsUserReview?.reason?.trim() || lastNeedsUserReview?.note?.trim() || latest?.note?.trim() || undefined,
      at: latest?.at || todo.done_at || todo.cancelled_at || todo.updated_at || todo.created_at,
      sourceLabel: todoDirectionName(todo, directionNames, conversations),
      outcomeKind: todoOutcome(todo),
      primaryLink: { kind: "todo", route: todoRoute },
      secondaryLink: originLink,
    });
  }

  // 4. Persisted notify_user alerts and scheduled-task push/run records.
  const seenNotifIds = new Set<string>();
  for (const rec of notifications) {
    if (!rec.id || seenNotifIds.has(rec.id)) continue;
    seenNotifIds.add(rec.id);
    const kind: UnifiedNotificationKind = rec.kind === "routine_push" ? "routine_push" : "notify_user";
    const conv = findConversation(conversations, rec.session_id);
    const agentSession = findAgentSession(agentSessions, rec.machine_id, rec.session_id);
    const sourceLabel =
      rec.task_title?.trim() ||
      rec.conversation_title?.trim() ||
      (conv ? conversationTitle(conv) : undefined) ||
      (agentSession ? sessionTitle(agentSession) : undefined) ||
      machineLabel(machines, rec.machine_id);
    const sessionLink: UnifiedNotificationLink | undefined = rec.session_id
      ? {
          kind: "conversation",
          route: rec.space
            ? { name: "track", slug: rec.space, sid: rec.session_id }
            : conversationPage(rec.session_id, rec.machine_id || assistantMachineId, manager, undefined, Boolean(rec.machine_id || assistantMachineId)),
        }
      : undefined;
    const todoLink: UnifiedNotificationLink | undefined = rec.todo_id
      ? { kind: "todo", route: { name: "todos", id: rec.todo_id, ...(manager ? { manager } : {}) } }
      : undefined;
    const handled = rec.ack?.state === "handled";
    items.push({
      id: `ntf:${rec.id}`,
      kind,
      status: handled ? "handled" : "unhandled",
      title: rec.title?.trim() || rec.task_title?.trim() || rec.conversation_title?.trim() || "",
      summary: rec.body?.trim() || undefined,
      at: rec.at || "",
      sourceLabel,
      runStatus: normalizeRunStatus(rec.run_status),
      held: Boolean(rec.held),
      heldReason: rec.held ? rec.held_reason?.trim() || undefined : undefined,
      // a handled record has no outcome line: its status already says Handled
      primaryLink: sessionLink ?? todoLink,
      secondaryLink: sessionLink && todoLink ? todoLink : undefined,
      ackId: rec.id,
      canAck: ackSupported,
    });
  }

  // Strict reverse-chronological sort with deterministic ID tie-break.
  items.sort((a, b) => parseTimestamp(b.at) - parseTimestamp(a.at) || b.id.localeCompare(a.id));

  return items;
}

/** The records of one kind, or all of them. History has no handled / unhandled state to filter by (#23235). */
export function filterUnifiedNotifications(
  items: readonly UnifiedNotificationItem[],
  typeFilter: UnifiedNotificationTypeFilter = "all",
): UnifiedNotificationItem[] {
  return typeFilter === "all" ? [...items] : items.filter((item) => item.kind === typeFilter);
}
