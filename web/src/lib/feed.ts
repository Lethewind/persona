import type { TodoCardLink } from "./card-links-wire";
import { conversationDeletionScope, deletedConversationID, onConversationDeleted } from "./conversation-deleted";
import { currentEphemeralSession, ephemeralSession, onEphemeralSessionChange } from "./ephemeral-chat";
// Tasks dispatched from an assistant conversation (docs/assistant/unified-entry.md, iOS TasksStore / Shared/Tasks.swift): the plans,
// each conversation's feed (what the hub inserted into it), where those go among the chat's lines, the day lines and
// the quick results. A task is a todo whose `origin` is the conversation; its state is the todo's (lib/todos.ts).
import { useEffect, useSyncExternalStore, type ReactElement } from "react";
import { api, credentialOwner, enc, getToken, onCredentialChange } from "./api";
import { formatDate, t } from "../i18n";
import { parseAPIError } from "./api-errors";
import { getState, onHubEvent, todosPushed } from "./store";
import { applySnapshot, clearConversationCardSnapshot } from "./assistant-view-store";
import type { AssistantView, ViewAction } from "./extension-wire";
import { afterFirstMessages, isMainFirstScreenPending } from "./first-screen-gate";
import { isResumed } from "./reconnect";
import type { TaskBrief } from "./brief";
import type { RuleSuggestion } from "./rule-suggestion";
import type { PlanStartView, PlanTaskCoveredBy } from "./plan-start-wire";
import type { TodoAskAnswerImage } from "./todo-view-wire";
import { failedToStart, isClosedForHistory, type PlanTaskPrerequisite, type Todo, type TodoAsk } from "./todos";
export type { PlanTaskPrerequisite };
import { BUILTIN_MANAGER, conversationManager, defaultManager, itemHeaders, MANAGER_HEADER, managerHeaderFor, noteConversation, routedConversationManager, stampedHeaders } from "./manager-choice";
import { currentRoster, initialRosterRead, managerOf } from "./managers";
import { readPersonaToolCall } from "./persona-tool-call";
import { exchangeOpenings, isLateRecord, stripToolResultTimestampHeaders, type ChatLine, type ExchangeOpening } from "./turns";
import { sameValue } from "./stable-lines";
import type { TimelineEntryMeta } from "./assistant-timeline-wire";
import type { Item } from "./types";
import { upsertTaskCards, type TaskCardMetadata } from "./task-cards";
import { newerTray } from "./conversation-tray";
import type { ConversationTray } from "./conversation-tray-wire";
import { timeNs } from "./times";
import { MountReferences } from "./mount-references";
import {
  U7_DEFAULT_ANCHOR_WINDOW_LIMIT,
  u7BuildAnchorIndex,
  u7ClearFloorInclusive,
  u7CompareTime,
  u7EffectiveCausalSeq,
  u7HasCausalFields,
  u7PositiveInt,
  u7ProjectEntries,
  u7TimeKey,
  u7WebItemCausalSeq,
  type U7ProjectedCard,
  type U7ProjectedEntry,
} from "./chat-timeline-u7";

export type TaskWorkspaceMode = "new" | "existing" | "none" | "scratch" | "backend" | "container" | "space";
export type TaskWorkspace =
  | "new"
  | "none"
  | "scratch"
  | { existing: string; queue?: boolean }
  | { new: { branch?: string } }
  | { backend: { operation_id: string; host?: string } }
  | { container: { selected_repo_ids?: string[]; operation_id?: string; host?: string } }
  | { mode: "space"; space: string; target_subpath?: string }
  | { none: true }
  | { scratch: true };
export interface TaskWorkspaceResolved { machine: string; path: string; branch?: string; workspace_id?: string; created?: boolean; reused?: boolean }

export type PlanTaskDispatchReason =
  | "only"
  | "first"
  | "score"
  | "quota"
  | "unavailable"
  | "kept"
  | "switched"
  | "over_pace"
  | (string & {});

export interface PlanTaskDispatch {
  tier?: string;
  candidate?: number;
  of?: number;
  launcher?: string;
  model?: string;
  actual_model?: string;
  effort?: string;
  reason: PlanTaskDispatchReason;
  quota_note?: string;
  args?: Record<string, string | number | boolean>;
}

export interface PlanTaskReroute {
  from_machine: string;
  to_machine: string;
  reason?: string;
}

export interface PlanTask {
  title: string;
  prompt: string;
  machine: string;
  machine_policy?: string;
  placement_constraints?: {
    os?: string;
    capabilities?: string[];
    require_hub?: boolean;
    workload?: string;
    candidate_machines?: string[];
  };
  /** The hub's placement decision once the task started, carrying the chosen computer and session_id when confirmed. */
  placement?: {
    status?: string;
    target?: string;
    choice?: string;
    session_id?: string;
    at?: string;
    reroute?: PlanTaskReroute;
  };
  /** Hub-owned reroute trail when a task moved off its originally requested computer. */
  reroute?: PlanTaskReroute;
  cwd: string;
  workspace?: TaskWorkspace;
  workspace_inferred?: boolean;
  workspace_resolved?: TaskWorkspaceResolved;
  launcher?: string;
  host?: string;
  pool?: string;
  model?: string;
  /** The hub's resolved launch, available before the Agent session appears. */
  resolved?: {
    agent?: string;
    runtime?: string;
    model?: string;
    actual_model?: string;
    wire_model?: string;
    effort?: string;
    wire_effort?: string;
    legacy_launcher?: string;
    preset?: string;
    requested_preset?: string;
    preset_display_name?: string;
    sources?: {
      runtime?: string;
      channel?: string;
      model?: string;
      effort?: string;
    };
  };
  /** An Agent preset (#2225): a tier of the model profile in use, resolved when the task starts. */
  tier?: string;
  permission?: string;
  permission_deferred?: boolean;
  permission_confirmation?: TaskPermissionPreview;
  native_permission?: string;
  /** The agent starts with Claude Code's ultracode on (#12). On start, `true` / `false` overrides it; left out, the hub keeps the assistant's choice. */
  ultracode?: boolean;
  readonly?: boolean;
  why?: string;
  /** The reasoning effort the assistant chose for its Agent (task_plan's `effort`); absent: the launcher's default. */
  effort?: string;
  /** The to-do this task runs on; cleared on an older plan once a later one continues that to-do (#11854). */
  todo_id?: string;
  /** Hub write high-water mark when this task acquired its to-do; absent from an older hub or persisted row. */
  todo_write_seq?: number;
  /** The to-do this task carries on in (task_plan's `continues`) or runs on instead of a new one (`todo_id`, kept as
   *  `reuse_todo`): both stay when `todo_id` is cleared. */
  continues?: string;
  reuse_todo?: string;
  /** The id the hub kept for the to-do this task makes, written before that to-do exists; it stays when `todo_id` is
   *  cleared. */
  reserved_todo_id?: string;
  after?: string[];
  /** Server-resolved `after` prerequisite to-dos with current titles and completion status; omitted when none. */
  prerequisites?: PlanTaskPrerequisite[];
  error?: string;
  queue?: { key?: string; reason: string; claimed?: boolean; blockers?: string[] };
  /** The failed start's coded refusal and its details (as a session's start_error_code / start_error_args). */
  error_code?: string;
  error_args?: Record<string, string>;
  /** Its launcher could not start on that computer: the others there a Retry may start it with, the first suggested
   *  (#10365, "Use … instead"). The hub's; absent from an older hub and for any other failure. */
  retry_with?: string[];
  /** The brief the task will be held to (#3822, lib/brief.ts): the card shows it, and "Start" confirms it. Absent from
   *  a hub before briefs and on a plan made before them. */
  brief?: TaskBrief;
  /** The scheduled task whose own run planned this (#8045), and its name: the card can then offer to let it start this
   *  kind of task by itself next time. Every task of such a plan carries the same; absent everywhere else. */
  schedule?: string;
  schedule_title?: string;
  /** Hub-owned candidate selection metadata for multi-candidate tiers; absent on older hubs. */
  dispatch?: PlanTaskDispatch;
  /** Recorded coverage attribution when skipped or auto-reconciled because an existing to-do covers the work. */
  covered_by?: PlanTaskCoveredBy;
  /** Whether this task was skipped or automatically covered on start/reconciliation. */
  skipped?: boolean;
  /** collaboration_roles: run this task through a capability-driven role pipeline when the plan starts. */
  role_pipeline?: import("./role-pipeline").RolePipelinePlanSpec;
}

export interface PlanStartOptions {
  skipIndices?: number[];
  allowOverlapIndices?: number[];
  permissions?: TaskPermissionPreview[];
  startReadyOnly?: boolean;
  /** Rows the owner starts on their own confirmation although their permission is unverified (owner_confirmable). */
  confirmUnverified?: number[];
}

import type { PlanPermissionReview, TaskPermissionPreview } from "./plan-permissions-wire";
export type { PlanPermissionReview, TaskPermissionPreview };
export type PlanPermissionPreview = PlanPermissionReview;

export function hasDeferredPlanTasks(plan: TaskPlan): boolean {
  return plan.state === "started" && plan.tasks.some((task) => task.permission_deferred);
}

/** Finds the planned task row linked to a to-do, preferring its recorded plan_id before scanning cached plans. */
export function plannedTaskForTodo(
  plans: Readonly<Record<string, TaskPlan>>,
  todoId: string,
  planId?: string,
): PlanTask | undefined {
  const fromPlan = planId ? plans[planId]?.tasks.find((task) => task.todo_id === todoId) : undefined;
  return fromPlan ?? Object.values(plans).flatMap((plan) => plan.tasks).find((task) => task.todo_id === todoId);
}

export interface TaskPlan {
  space?: string;
  /** Client-side ownership, captured from the response or event envelope. */
  manager?: string;
  id: string;
  conversation: string;
  tasks: PlanTask[];
  state: "open" | "started" | "dismissed";
  resolution?: "covered";
  created_at?: string;
  /** On an open plan: the rule the hub suggests once the owner started this kind of task three times (#4929,
   *  lib/rule-suggestion.ts). Filled in where the plan is read, never stored with it; absent from an older hub. */
  suggestion?: RuleSuggestion;
  /** Why an open plan waits and which tasks have a useful trust rule to remember (#17853); absent from an older hub. */
  start?: PlanStartView;
}

export type FeedKind = "plan" | "task" | "answered" | "receipt" | "routed" | "today" | "message" | "view" | "review" | "report" | "notice" | "brief" | "inbox_suggestion" | "urgent_call" | "machine_handoff";

export interface FeedItem {
  id: string;
  conversation: string;
  at: string;
  kind: FeedKind;
  ref?: string;
  /** To-do write high-water mark for a live task/plan item; older hubs and persisted reads omit it. */
  todo_write_seq?: number;
  /** Optional, backward-compatible U7 causal anchor fields (`docs/protocol/protocol.md` "Chat feed causal anchors"). */
  turn_id?: string;
  after_item_id?: string;
  causal_seq?: number;
  causal_epoch?: number;
  body?: Record<string, unknown>;
  /** The hub's class and lock for this body; absent on a live push and from an older manager. */
  timeline?: TimelineEntryMeta;
}

/** A task a Today card lists. */
export interface TodayTask {
  id: string;
  title: string;
  at?: string;
}

export interface TodayBody {
  date: string;
  /** Each row's `at` (#25119; absent on a card from a hub before it): when it was done, when the agent started waiting
   *  on the owner, when it started waiting for the owner's check. */
  done?: TodayTask[];
  waiting?: TodayTask[];
  pending_review?: TodayTask[];
  working?: number;
  meetings?: { start: string; end: string; title: string }[];
  at_me?: { name: string; unread?: number; preview?: string }[];
  unread?: number;
  /** What did not go through since yesterday 18:00 (#4124), newest first: the newest 8, `failed_total` all of them.
   *  A hub before it sends neither. */
  failed?: BriefFailed[];
  failed_total?: number;
}

/** `brief`: the fixed part of a morning or evening run (docs/protocol/protocol.md), as the hub worked it out when the run started. */
export interface BriefRow {
  evidence_link?: string;
  links?: TodoCardLink[];
  /** The card (waiting), the to-do (accept). */
  id: string;
  title: string;
  detail?: string;
  from?: string;
  link?: string;
  waited_s: number;
  nudged?: boolean;
  /** accept: when the round's "Please verify" ask was made (with or without a Lark card); the Accept button sends it back. */
  asked_at?: string;
  /** The hub confirmed that this historical acceptance round has ended. */
  handled?: boolean;
  /** accept: the verdict line, word for word as the Lark card says it (#1226), in the bot's language; a hub from before leaves it out. */
  verdict?: string;
  /** accept: a conclusion's verdict (left out for a deployed task); decide waits for the user's decision, and Accept takes `recommend`. */
  outcome?: TodoAsk["outcome"];
  recommend?: string;
  /** waiting, later: the chat the card or the question came from (#2320), which Open opens in the app (#12055); a hub from
   *  before leaves them out, and Open is then the row's `link`. */
  machine_id?: string;
  session_id?: string;
}

export interface BriefFailed {
  kind: "task" | "routine";
  id: string;
  title: string;
  at: string;
  why?: string;
  skipped?: boolean;
}

export interface BriefContribution {
  extension_id: string;
  contribution_id: string;
  title: string;
  facts: string[];
  sections: { title: string; body: string }[];
}

export interface BriefBody {
  title: string;
  at: string;
  hours: number;
  waiting_unknown?: boolean;
  waiting: BriefRow[];
  failed: BriefFailed[];
  failed_total: number;
  done: { id: string; title: string; at: string }[];
  done_total: number;
  accept: BriefRow[];
  /** Questions Agents left to wait for a briefing, the oldest first (`id` is the one the Handled button sends). A hub that does not know them leaves the list out. */
  later: BriefRow[];
  later_total: number;
  progress: { id: string; title: string; stage?: string; stage_kind?: Todo["stage_kind"] }[];
  progress_total: number;
  /** The recommended-setup block (#5085), on the first briefing of a week when it names something: which mechanism
   *  that is off would have removed how many of the last 7 days' asks or background rounds. The hub counted and worded
   *  each line; nothing is turned on from here. A hub that does not know it leaves the list out. */
  setup: BriefSetup[];
  contributions: BriefContribution[];
  deferred_supervision: { id: string; todo_id: string; title: string; reason: string }[];
}

/** One mechanism of a `brief` item's `setup`: `text` is the whole line (count, cost, where it is turned on). */
export interface BriefSetup {
  id: string;
  count: number;
  text: string;
}

/** A string field of an item's body. */
export function field(it: FeedItem, key: string): string | undefined {
  const v = it.body?.[key];
  return typeof v === "string" ? v : undefined;
}

/** Display label for a message draft's sender and chat, deduplicating direct messages where both name the same peer. */
export function draftSourceLabel(sender?: string, chat?: string): string {
  const from = sender?.trim() ?? "";
  const room = chat?.trim() ?? "";
  if (from && room && from.toLowerCase() !== room.toLowerCase()) return `${from} · ${room}`;
  return from || room;
}

/** `notice`: a line the hub wrote in the user's language (#4305), e.g. a routine running again once the computer and
 *  model are ready; undefined when it has no words. */
export function feedNotice(it: FeedItem): string | undefined {
  if (it.kind !== "notice") return undefined;
  return field(it, "text")?.trim() || undefined;
}

/** Whether the feed already says that a restart cut off the turn `user` started. It is asked only about the last turn, so
 *  a restart notice from after the message is that turn's. */
export function hasRestartNotice(feed: readonly FeedItem[], user: { ts?: string } | undefined): boolean {
  const sent = Date.parse(user?.ts ?? "");
  return feed.some((it) => it.kind === "notice" && field(it, "cause") === "restart" && Date.parse(it.at) >= sent);
}

/** `routed`: Persona wrote it to the task's agent (agent_send with a task, agent_interrupt's then, a rework; #1542), so
 *  it is drawn folded as Persona's (`SentLine`), never as the user's bubble. What the user sent has no `from`. */
export function sentByPersona(it: FeedItem): boolean {
  return it.kind === "routed" && it.body?.from === "assistant";
}

/** Whether a `routed` feed item carries a fail-visible body lock (interrupted, still_running, owner provenance, or an
 *  assistant-authored non-inbox receipt missing both non-blank `text` and `new_agent`), matching server
 *  `timelineRoutedFacts` so unverdicted fallback coalescing fails closed. */
export function hasLockedRoutedBody(it: FeedItem): boolean {
  const b = it.body;
  return !!b && (b.interrupted === true || b.still_running === true
    || b.owner_quoted === true || b.owner_subscribed === true
    || b.owner_referenced === true || !!b.owner_reference
    || (sentByPersona(it) && !isInboxAutoForwardFeed(it) && !field(it, "text")?.trim() && !field(it, "new_agent")));
}

/** Fallback timeline class for an unverdicted automated `routed` feed item, matching server `timelineRoutedFacts`. */
export function routedFallbackTimelineClass(it: FeedItem): "inbox_auto_forward" | "settled_dispatch" | "supervision" {
  return isInboxAutoForwardFeed(it) ? "inbox_auto_forward" : field(it, "new_agent") || field(it, "new_agent_machine") ? "settled_dispatch" : "supervision";
}

const INBOX_AUTO_FORWARD_PREFIX = /^Inbox auto-forward \(([^)]+)\):/;

/** The persisted audit status of an Inbox auto-forward receipt, including historical text-only rows. */
export function inboxAutoForwardStatus(it: FeedItem): string | undefined {
  const structured = field(it, "todo_forward_status")?.trim().toLowerCase();
  if (structured) return structured;
  const text = field(it, "text") ?? "";
  return INBOX_AUTO_FORWARD_PREFIX.exec(text)?.[1]?.trim().toLowerCase() || undefined;
}

/** Whether a feed row is an Inbox auto-forward audit notice (structured body or legacy summary text). */
export function isInboxAutoForwardFeed(it: FeedItem): boolean {
  if (!sentByPersona(it)) return false;
  if (field(it, "todo_forward_status")) return true;
  return (field(it, "text") ?? "").startsWith("Inbox auto-forward (");
}

/** Only a delivery the hub confirmed as sent, queued to a working Agent, or resumed is safe to fold as routine
 *  background activity. Failed, supervisor-fallback, uncertain and unknown/missing outcomes stay visible (#37329). */
export function isConfirmedInboxAutoForward(it: FeedItem): boolean {
  switch (inboxAutoForwardStatus(it)) {
    case "forwarded":
    case "queued":
    case "resumed":
      return true;
    default:
      return false;
  }
}

/** `routed`: the hub relayed an answer of the user's to the task's agent (a decision option, a recommendation, or a
 *  reply to a card; #3804, #19825), rather than words the user typed directly to the task. Drawn as a compact
 *  expandable capsule like `answered`, never as a right-aligned user bubble. */
export function relayedAnswer(it: FeedItem): boolean {
  return it.kind === "routed" && it.body?.from !== "assistant" && it.body?.relay === "answer";
}

/** Concise single-line label for a relayed answer (`routed` with `relay: "answer"`): uses the server's structured
 *  `answer` field when present, and falls back in a language-agnostic way for historical records that only carry the
 *  third-person prompt `text` (whose first non-empty line ends with `:` / `：` followed by the chosen option or reply). */
export function relayedAnswerSummary(it: FeedItem): string | undefined {
  const answer = field(it, "answer")?.trim();
  if (answer) return answer;
  const text = field(it, "text");
  if (!text) return undefined;
  const lines = text.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  if (lines.length === 0) return undefined;
  if (lines.length >= 2 && /[:：]$/.test(lines[0])) return lines[1];
  return lines[0];
}

/** How long after its task's card a message of Persona's counts as the card's hand-off: agent_send with a task writes the
 *  card and, right after it, what it sent. */
export const HAND_OFF_MS = 60_000;

/** The hand-offs the task cards take in (#1542, not drawn on their own): Persona's messages within `HAND_OFF_MS` after
 *  their own task's card in the same conversation. Only a card drawn in full (from today, FeedLineView) has the list: from
 *  another day it is a TaskLine, and its hand-off stays a folded line under it (#1668). */
export function takenIn(feed: FeedItem[], now = new Date()): Set<string> {
  const cards = new Map<string, number[]>();
  for (const it of feed) {
    if (it.kind !== "task" || !it.ref || !isToday(it.at, now)) continue;
    const key = it.conversation + "/" + it.ref;
    cards.set(key, [...(cards.get(key) ?? []), Date.parse(it.at)]);
  }
  const out = new Set<string>();
  if (cards.size === 0) return out;
  for (const it of feed) {
    if (!sentByPersona(it) || !it.ref) continue;
    const at = Date.parse(it.at);
    if ((cards.get(it.conversation + "/" + it.ref) ?? []).some((c) => c <= at && at - c <= HAND_OFF_MS)) out.add(it.id);
  }
  return out;
}

/** The feed without the hand-offs the cards take in: what the chat draws among its lines. */
export function shownFeed(feed: FeedItem[], now = new Date()): FeedItem[] {
  const hidden = takenIn(feed, now);
  return hidden.size === 0 ? feed : feed.filter((it) => !hidden.has(it.id));
}

/** What a Persona conversation draws of its feed (#8237, docs/assistant/unified-entry.md "Receipts"): a task's card comes
 *  once, when it is handed out, and updates in place; how it goes on (a receipt for each stretch of work, its Agent's
 *  reports, its reviews) is its row in Needs you / In progress, never another card. The hub keeps writing them all: the
 *  trays read them, and a hub-side reader (the "Today" card) still does. */
export function drawnFeed(feed: FeedItem[]): FeedItem[] {
  return feed.filter((it) => it.kind !== "receipt" && it.kind !== "report" && it.kind !== "review");
}

/** Persona's messages to task `todoId`, oldest first: what its card lists. */
export function sentTo(feed: FeedItem[], todoId: string): FeedItem[] {
  return feed
    .filter((it) => sentByPersona(it) && it.ref === todoId)
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
}

/** The first line with words in it, trimmed: what a folded message shows. */
export function firstLine(text: string): string {
  for (const line of text.split(/\r?\n/)) {
    const t = line.trim();
    if (t) return t;
  }
  return "";
}

/** A receipt's outcome: an `interrupted` one (#1516), or a `done` one from a hub before it whose summary is the API
 *  error that cut the turn off, is not done. */
export function receiptState(it: FeedItem): "done" | "failed" | "interrupted" {
  const st = field(it, "state");
  if (st === "failed" || st === "interrupted") return st;
  return parseAPIError(field(it, "summary")) ? "interrupted" : "done";
}

/** How an interrupted receipt's task was dealt with, as the hub worked it out (#3834): pending until it was. */
export type InterruptResolution = "pending" | "cancelled" | "rerouted" | "resumed" | "accepted" | "done";

/** One task of a batch of interruptions (`batch.tasks`). */
export interface InterruptBatchTask {
  receipt: string;
  todo_id: string;
  title: string;
  resolution: InterruptResolution;
  at: string;
}

/** What a batch's head says of the batch: interruptions with the same cause in one chat within ten minutes. */
export interface InterruptBatch {
  cause: string;
  machine?: string;
  total: number;
  pending: number;
  resolved: number;
  tasks: InterruptBatchTask[];
}

/** How the chat draws an interrupted receipt, from what the hub sent (#3834): `hidden` inside its batch's head, `batch`
 *  the head of several, `resolved` one dealt with (a grey line), `pending` still to deal with. undefined: a hub from before
 *  it (no `resolution`), drawn as ever. */
export type InterruptLook =
  | { kind: "hidden" }
  | { kind: "batch"; batch: InterruptBatch }
  | { kind: "resolved"; resolution: Exclude<InterruptResolution, "pending"> }
  | { kind: "pending" };

const RESOLUTIONS: ReadonlySet<string> = new Set(["pending", "cancelled", "rerouted", "resumed", "accepted", "done"]);

export function interruptLook(it: FeedItem): InterruptLook | undefined {
  if (it.kind !== "receipt" || field(it, "state") !== "interrupted") return undefined;
  const resolution = field(it, "resolution");
  if (!resolution || !RESOLUTIONS.has(resolution)) return undefined;
  const group = field(it, "group");
  if (group && group !== it.id) return { kind: "hidden" };
  const batch = it.body?.batch as InterruptBatch | undefined;
  if (batch && Array.isArray(batch.tasks) && batch.tasks.length > 1) return { kind: "batch", batch };
  return resolution === "pending" ? { kind: "pending" } : { kind: "resolved", resolution: resolution as Exclude<InterruptResolution, "pending"> };
}

/** One question of an answered card and what the user answered. */
export interface AnsweredItem {
  question: string;
  answer: string;
}

/** `answered`: every question of the card with the user's answer in full, newlines kept (#1231). A record from before
 *  it has only its line (question, answer), which stands in; empty when there is nothing to show. */
export function answeredItems(it: FeedItem): AnsweredItem[] {
  const str = (v: unknown) => (typeof v === "string" ? v : "");
  const raw = it.body?.items;
  if (Array.isArray(raw)) {
    const out = raw.flatMap((x): AnsweredItem[] => {
      if (!x || typeof x !== "object") return [];
      const o = x as Record<string, unknown>;
      const one = { question: str(o.question), answer: str(o.answer) };
      return one.question || one.answer ? [one] : [];
    });
    if (out.length) return out;
  }
  const line = { question: field(it, "question") ?? "", answer: field(it, "answer") ?? "" };
  return line.question || line.answer ? [line] : [];
}

// ── state ──

interface FeedState {
  feeds: Record<string, FeedItem[]>;
  beforeClearFeeds: Record<string, FeedItem[]>;
  plans: Record<string, TaskPlan>;
  taskCards: Record<string, TaskCardMetadata[]>;
  /** Each conversation's tray as the manager sorted it (#25810): from its feed answer and each assistant_tray. */
  trays: Record<string, ConversationTray>;
  /** Conversation → the task the next message goes to ("Tell "xx""). */
  routes: Record<string, string | { todoId: string; askedAt: string }>;
  busy: Record<string, boolean>;
  /** Message cards put off with "Later". */
  later: Record<string, boolean>;
}

const emptyFeedState = (): FeedState => ({ feeds: {}, beforeClearFeeds: {}, plans: {}, taskCards: {}, trays: {}, routes: {}, busy: {}, later: {} });
let st: FeedState = emptyFeedState();
export interface FeedTail {
  manager: string;
  watermark: string;
  older?: string;
  oldest?: number;
  /** A mounted reader has explicitly prepended history; keep it until the last reader releases the conversation. */
  historyLoaded?: boolean;
  earlier?: { through: number; done: Promise<void> };
}
/** Client mirror of the persisted feed clear fence (`clear_epoch` / `clear_before_seq`). The hub persists this
 *  fence in `assistant_feed_causal_state` and applies it to default feed reads (`docs/protocol/protocol.md`,
 *  "Chat feed causal anchors"); the client derives the same boundary from the wire `clear_floor_at` and observed
 *  causal epochs/sequences so in-flight or late rows obey the same rule. Feed `causal_seq` is an independent
 *  per-conversation counter and is never compared with the transcript `clear_floor_seq` coordinate. */
export interface FeedClearFence {
  /** Positive causal epoch of the latest committed clear (`clear_epoch`). */
  clearEpoch: number;
  /** Highest pre-clear feed causal sequence (`clear_before_seq`). */
  clearBeforeSeq: number;
}

interface FeedCausalHighWater {
  epoch: number;
  seq: number;
  epochMaxSeq: Map<number, number>;
}

// A live item or Today's card can arrive before the first HTTP snapshot. Null marks a legacy snapshot.
const feedReads = new Map<string, FeedTail | null>();
const clearFloors = new Map<string, bigint>();
const clearFloorSeqs = new Map<string, number>();
const clearFences = new Map<string, FeedClearFence>();
// The hub does not emit its persisted clear_epoch/clear_before_seq on the feed wire; it filters default reads with
// them server-side. A locally estimated fence is provisional only when the clear boundary had no causal evidence at
// all; the first batch of eligible post-clear rows finalizes it, aligning upward once to that batch's lowest epoch when
// it is newer and then freezing. A branch rewrite also freezes the clear fence because rewrites advance causal_epoch
// without moving the clear fence.
const clearFenceProvisional = new Map<string, boolean>();
const causalHighWater = new Map<string, FeedCausalHighWater>();
const causalGenerations = new Map<string, number>();
// Highest causal_epoch loaded through authoritative HTTP or history pages for the conversation's default window.
// Live WebSocket-only cards never raise this value, so an out-of-order post-clear live card cannot push the next
// clear fence past the epoch that wrote it.
const causalLoadedEpoch = new Map<string, number>();
// Card ids that reached the default window only through live WebSocket pushes or single-item responses and were not
// yet confirmed by an authoritative page load. Provenance is per card: an in-place live update to a loaded card keeps
// it loaded, an update to a live-only card keeps it live-only, and a page load promotes a live-only card.
const liveOnlyFeedCardIds = new Map<string, Set<string>>();
type FeedReceiveSource = "live" | "loaded" | "preserve";
const feedBranchRewinds = new Map<string, FeedBranchRewind>();
// Cards whose anchor is outside both rewind maps and not retracted: held invisibly until the anchor item
// arrives through a transcript page, then promoted into st.feeds. Bounded by the mounted feed item bound.
const deferredRewindCards = new Map<string, Map<string, FeedItem>>();
interface FeedBranchRewriteBump {
  /** How much this rewrite raised the local causal generation. */
  delta: number;
  /** True when no clear fence existed yet as this rewrite applied; only such a rewrite can turn out to be the
   *  post-clear page for the clear boundary that arrives later. */
  beforeAnyClearFence: boolean;
  /** Lowest transcript item seq visible after the rewrite, compared with the wire clear_floor_seq at a boundary. */
  visibleTranscriptMinSeq?: number;
}
const branchRewriteBumps = new Map<string, FeedBranchRewriteBump[]>();
const settledFallbacks = new Map<string, Set<string>>();
const EMPTY_CARD_IDS: ReadonlySet<string> = new Set();
interface ClearBoundaryState {
  /** Counterpart signal expected for the last applied clear boundary: an at-only boundary awaits its seq, a seq-only
   *  boundary awaits its at. A repeated signal for the same boundary must not advance the fence a second time. */
  pending: "none" | "seq" | "at";
  /** The clear_floor_at of the pending at-only boundary while `pending === "seq"`. */
  pendingAt?: bigint;
  /** The clear_floor_seq of the pending seq-only boundary while `pending === "at"`. */
  pendingSeq?: number;
}
const clearBoundaries = new Map<string, ClearBoundaryState>();
const clearFloorListeners = new Set<(conversation: string, floorAt: number) => void>();
const clearFloorSeqListeners = new Set<() => void>();
let clearScope = conversationDeletionScope();
function resetFeedConversationMemory() {
  clearFloors.clear();
  clearFloorSeqs.clear();
  clearFences.clear();
  clearFenceProvisional.clear();
  causalHighWater.clear();
  causalGenerations.clear();
  causalLoadedEpoch.clear();
  liveOnlyFeedCardIds.clear();
  feedBranchRewinds.clear();
  rewindWindowCaches.clear();
  deferredRewindCards.clear();
  branchRewriteBumps.clear();
  settledFallbacks.clear();
  clearBoundaries.clear();
  feedReads.clear();
  clearScope = conversationDeletionScope();
}
function clearBoundaryState(conversation: string): ClearBoundaryState {
  let state = clearBoundaries.get(conversation);
  if (!state) {
    state = { pending: "none" };
    clearBoundaries.set(conversation, state);
  }
  return state;
}
function clearPendingBoundary(state: ClearBoundaryState): void {
  state.pending = "none";
  delete state.pendingAt;
  delete state.pendingSeq;
}
function feedClearFloor(conversation: string) {
  if (clearScope !== conversationDeletionScope()) resetFeedConversationMemory();
  return clearFloors.get(conversation);
}

/** The authoritative clear boundary of a conversation in epoch milliseconds, or undefined when none is known. */
export function feedClearFloorAt(conversation: string): number | undefined {
  const floor = feedClearFloor(conversation);
  return floor === undefined ? undefined : Number(floor / 1_000_000n);
}

/** The authoritative clear boundary of a conversation in epoch nanoseconds, or undefined when none is known. */
export function feedClearFloorAtNs(conversation: string): bigint | undefined {
  return feedClearFloor(conversation);
}

/** The conversation's local feed clear fence (`clear_epoch` / `clear_before_seq`) once a clear boundary is known. */
export function feedClearFence(conversation: string): FeedClearFence | undefined {
  feedClearFloor(conversation);
  return clearFences.get(conversation);
}

/** Whether a feed row is a legacy pre-U7 row (`causal_epoch = 0` and `causal_seq = 0`), governed by clear_floor_at. */
export function feedCardIsLegacyClear(item: FeedItem): boolean {
  const epoch = u7PositiveInt(item.causal_epoch) ?? 0;
  const seq = u7PositiveInt(item.causal_seq) ?? 0;
  return epoch <= 0 && seq <= 0;
}

/** Mirrors the persisted feed clear fence rule for one default-window feed row. Legacy epoch-0/seq-0 rows keep the
 *  wire `clear_floor_at` time window; every other row belongs to the post-clear generation only when its causal_epoch
 *  reached clearEpoch and its causal_seq is strictly above clearBeforeSeq. Never compares feed causal_seq with the
 *  transcript clear_floor_seq coordinate. */
export function feedCardSurvivesClearFence(
  item: FeedItem,
  fence: FeedClearFence | undefined,
  clearFloorAtNs?: bigint | null,
): boolean {
  if (feedCardIsLegacyClear(item)) {
    if (clearFloorAtNs === undefined || clearFloorAtNs === null) return true;
    return (timeNs(item.at) ?? 0n) > clearFloorAtNs;
  }
  if (!fence || fence.clearEpoch <= 0) return true;
  const epoch = u7PositiveInt(item.causal_epoch) ?? 0;
  const seq = u7PositiveInt(item.causal_seq) ?? 0;
  return epoch >= fence.clearEpoch && seq > fence.clearBeforeSeq;
}

function recordFeedCausalHighWater(conversation: string, item: FeedItem): void {
  if (feedCardIsLegacyClear(item)) return;
  const epoch = u7PositiveInt(item.causal_epoch) ?? 0;
  const seq = u7PositiveInt(item.causal_seq) ?? 0;
  if (epoch <= 0 && seq <= 0) return;
  const highWater = causalHighWater.get(conversation) ?? { epoch: 0, seq: 0, epochMaxSeq: new Map<number, number>() };
  if (epoch > highWater.epoch) highWater.epoch = epoch;
  if (seq > highWater.seq) highWater.seq = seq;
  if (epoch > 0) highWater.epochMaxSeq.set(epoch, Math.max(highWater.epochMaxSeq.get(epoch) ?? 0, seq));
  causalHighWater.set(conversation, highWater);
}

function noteLoadedFeedCard(conversation: string, item: FeedItem): void {
  const live = liveOnlyFeedCardIds.get(conversation);
  if (live) {
    live.delete(item.id);
    if (!live.size) liveOnlyFeedCardIds.delete(conversation);
  }
  if (feedCardIsLegacyClear(item)) return;
  const epoch = u7PositiveInt(item.causal_epoch) ?? 0;
  if (epoch <= 0) return;
  if (epoch > (causalLoadedEpoch.get(conversation) ?? 0)) causalLoadedEpoch.set(conversation, epoch);
}

function noteLiveFeedCard(conversation: string, item: FeedItem): void {
  if (feedCardIsLegacyClear(item)) return;
  const live = liveOnlyFeedCardIds.get(conversation);
  if (live?.has(item.id)) return;
  if (st.feeds[conversation]?.some((card) => card.id === item.id)) return;
  if (deferredRewindCards.get(conversation)?.has(item.id)) return;
  let ids = live;
  if (!ids) {
    ids = new Set<string>();
    liveOnlyFeedCardIds.set(conversation, ids);
  }
  ids.add(item.id);
}

function noteFeedCardProvenance(conversation: string, item: FeedItem, source: FeedReceiveSource): void {
  if (source === "loaded") noteLoadedFeedCard(conversation, item);
  else if (source === "live") noteLiveFeedCard(conversation, item);
}

/** Drop live-only provenance for cards no longer held in the active feed or deferred buffer. */
function pruneLiveOnlyFeedCardIds(conversation: string, activeItems: readonly FeedItem[]): void {
  const live = liveOnlyFeedCardIds.get(conversation);
  if (!live?.size) {
    if (live) liveOnlyFeedCardIds.delete(conversation);
    return;
  }
  const keep = new Set<string>();
  for (const item of activeItems) keep.add(item.id);
  const deferred = deferredRewindCards.get(conversation);
  if (deferred) for (const id of deferred.keys()) keep.add(id);
  for (const id of [...live]) if (!keep.has(id)) live.delete(id);
  if (!live.size) liveOnlyFeedCardIds.delete(conversation);
}

/** Test-only inspection of the bounded live-only provenance state for one conversation. */
export function feedLiveOnlyCardsForTest(conversation: string): { ids: string[]; entryPresent: boolean } {
  feedClearFloor(conversation);
  const live = liveOnlyFeedCardIds.get(conversation);
  return { ids: live ? [...live] : [], entryPresent: live !== undefined };
}

/** Confirm the loaded provenance of an authoritative page row whose body was superseded by a newer local revision.
 *  The newer body stays, while the page's authoritative causal epoch still promotes a live-only card and advances the
 *  loaded clear fence. */
function confirmLoadedFeedCard(conversation: string, item: FeedItem): void {
  if (item.conversation !== conversation || deletedConversationID(conversation)) return;
  const floor = feedClearFloor(conversation);
  if (!feedCardSurvivesClearFence(item, clearFences.get(conversation), floor)) return;
  const rewind = feedBranchRewinds.get(conversation);
  if (rewind && feedCardBranchRewindVerdict(item, rewind) === "retire") return;
  noteLoadedFeedCard(conversation, item);
}

/** Advance the local feed clear fence to the next committed clear generation. The server advances causal_epoch on
 *  each clear (and on authority branch rewinds); loaded epochs, the local generation and observed epochs/sequences
 *  give clearEpoch and clearBeforeSeq without ever using the transcript clear_floor_seq coordinate. Loaded epochs
 *  advance the fence past every loaded pre-clear row; live-only observed epochs stay at their own value so an
 *  out-of-order post-clear card survives. */
function advanceFeedClearFence(conversation: string, observedEpochCap?: number): FeedClearFence {
  const generation = causalGenerations.get(conversation) ?? 1;
  const loadedEpoch = causalLoadedEpoch.get(conversation) ?? 0;
  const highWater = causalHighWater.get(conversation);
  const rawObservedEpoch = highWater?.epoch ?? 0;
  const observedEpoch = observedEpochCap === undefined ? rawObservedEpoch : Math.min(rawObservedEpoch, observedEpochCap);
  const candidate = Math.max(2, generation + 1, loadedEpoch + 1, observedEpoch);
  const clearEpoch = observedEpochCap === undefined ? candidate : Math.min(candidate, observedEpochCap);
  let observedBefore = 0;
  if (highWater) {
    if (clearEpoch > observedEpoch) {
      observedBefore = highWater.seq;
    } else {
      for (const [epoch, seq] of highWater.epochMaxSeq) {
        if (epoch < clearEpoch) observedBefore = Math.max(observedBefore, seq);
      }
    }
  }
  const previous = clearFences.get(conversation);
  const fence: FeedClearFence = {
    clearEpoch,
    clearBeforeSeq: Math.max(previous?.clearBeforeSeq ?? 0, observedBefore),
  };
  clearFences.set(conversation, fence);
  clearFenceProvisional.set(conversation, !highWater || (highWater.epoch <= 0 && highWater.seq <= 0));
  causalGenerations.set(conversation, observedEpochCap === undefined ? clearEpoch : Math.max(clearEpoch, rawObservedEpoch));
  return fence;
}

/** Finalize a provisional clear fence from one received batch. Eligible post-clear rows are inspected as a batch so the
 *  lowest observed epoch wins regardless of arrival order: an equal-epoch row confirms the inferred fence and freezes
 *  it, while a truly newer generation (for example an empty-store clear inferred clearEpoch 2 but the hub writes epoch
 *  3) aligns upward once. Mixed post-clear epochs keep the fence at the lowest epoch so those rows survive, while the
 *  local generation advances to the highest observed epoch so the next clear moves past every surviving generation.
 *  Keep clearBeforeSeq unchanged so out-of-order same-generation rows with a smaller sequence stay accepted. Rows below
 *  the fence never take part. */
function finalizeProvisionalFeedClearFence(items: FeedItem[]): void {
  const postEpochs = new Map<string, { min: number; max: number }>();
  for (const item of items) {
    const conversation = item.conversation;
    if (!clearFenceProvisional.get(conversation)) continue;
    const fence = clearFences.get(conversation);
    if (!fence || fence.clearEpoch <= 0 || feedCardIsLegacyClear(item)) continue;
    if (!feedCardSurvivesClearFence(item, fence, feedClearFloor(conversation))) continue;
    const rewind = feedBranchRewinds.get(conversation);
    if (rewind && feedCardRetiredByBranchRewind(item, rewind)) continue;
    const epoch = u7PositiveInt(item.causal_epoch) ?? 0;
    if (epoch < fence.clearEpoch) continue;
    const current = postEpochs.get(conversation);
    if (current === undefined) postEpochs.set(conversation, { min: epoch, max: epoch });
    else {
      if (epoch < current.min) current.min = epoch;
      if (epoch > current.max) current.max = epoch;
    }
  }
  for (const [conversation, { min: minEpoch, max: maxEpoch }] of postEpochs) {
    const fence = clearFences.get(conversation);
    if (!fence || fence.clearEpoch <= 0 || !clearFenceProvisional.get(conversation)) continue;
    if (minEpoch > fence.clearEpoch) {
      clearFences.set(conversation, { clearEpoch: minEpoch, clearBeforeSeq: fence.clearBeforeSeq });
    }
    const generation = causalGenerations.get(conversation) ?? 1;
    causalGenerations.set(conversation, Math.max(generation, maxEpoch));
    clearFenceProvisional.set(conversation, false);
  }
}

/** Whether a feed row survives the active fence after an upward generation alignment; legacy rows keep their
 *  clear_floor_at window instead of the causal fence. */
function feedCardSurvivesAlignedFence(item: FeedItem, fence: FeedClearFence | undefined): boolean {
  return feedCardIsLegacyClear(item) || feedCardSurvivesClearFence(item, fence);
}

/** Apply the clear_floor_at side of a boundary paired with an earlier clear_floor_seq-only signal: update the floor,
 *  legacy time window and cursors without advancing the fence a second time. */
function applyClearFloorAtSnapshot(conversation: string, nextAt: bigint): void {
  clearFloors.set(conversation, nextAt);
  feedReads.delete(conversation);
  clearConversationCardSnapshot(conversation);
  settledFallbacks.delete(conversation);
  feedBranchRewinds.delete(conversation);
  dropRewindWindowCache(conversation);
  clearDeferredRewindCards(conversation);
  const beforeClearFeeds = { ...st.beforeClearFeeds };
  const taskCards = { ...st.taskCards };
  delete beforeClearFeeds[conversation];
  delete taskCards[conversation];
  const current = st.feeds[conversation] ?? [];
  const fence = clearFences.get(conversation);
  const after = current.filter((item) => feedCardSurvivesClearFence(item, fence, nextAt));
  feedChars.set(`after:${conversation}`, after.reduce((sum, item) => sum + feedItemChars(item), 0));
  set({ feeds: { ...st.feeds, [conversation]: after }, beforeClearFeeds, taskCards });
  pruneLiveOnlyFeedCardIds(conversation, after);
  for (const listener of [...clearFloorListeners]) listener(conversation, Number(nextAt / 1_000_000n));
}

/** Reconcile local branch-rewrite generation bumps with an arriving clear boundary. A rewrite applied before any clear
 *  fence existed whose visible transcript items all sit above the wire clear_floor_seq belongs to the post-clear page
 *  (or to a rewrite performed after the clear), so it must not push this boundary's clear_epoch to a later generation. */
function reconcileBranchRewriteBumps(conversation: string, boundarySeq: number | undefined): number | undefined {
  const bumps = branchRewriteBumps.get(conversation);
  if (!bumps?.length) return undefined;
  branchRewriteBumps.delete(conversation);
  if (boundarySeq === undefined) return undefined;
  let postClearBumps = 0;
  for (const bump of bumps) {
    if (bump.beforeAnyClearFence && bump.visibleTranscriptMinSeq !== undefined && bump.visibleTranscriptMinSeq > boundarySeq) {
      postClearBumps += bump.delta;
    }
  }
  if (postClearBumps <= 0) return undefined;
  const generation = causalGenerations.get(conversation) ?? 1;
  const adjusted = Math.max(1, generation - postClearBumps);
  causalGenerations.set(conversation, adjusted);
  return Math.max(2, adjusted + 1);
}

/** Advance the feed clear fence and replace the pre-clear causal window at most once per committed clear boundary.
 *  Paired `clear_floor_at` / `clear_floor_seq` signals for the same clear apply together (in either order); a new
 *  boundary advances the fence once from the current generation. */
function applyClearBoundary(conversation: string, nextAt: bigint | undefined, nextSeq: number | undefined): void {
  const previousAt = feedClearFloor(conversation);
  const previousSeq = clearFloorSeqs.get(conversation);
  const atAdvance = nextAt !== undefined && (previousAt === undefined || nextAt > previousAt);
  const seqAdvance = nextSeq !== undefined && (previousSeq === undefined || nextSeq > previousSeq);
  const state = clearBoundaryState(conversation);
  const atProvided = nextAt !== undefined;
  const seqProvided = nextSeq !== undefined;
  // Stale replays from an older boundary (older at/seq, or a pair older than the pending boundary) are ignored: they
  // never clear pending pairing state and never advance the fence.
  const staleAt = atProvided && previousAt !== undefined && nextAt < previousAt;
  const staleSeq = seqProvided && previousSeq !== undefined && nextSeq < previousSeq;
  const beforePendingAt = atProvided && (staleAt
    || (state.pending === "seq" && state.pendingAt !== undefined && nextAt < state.pendingAt));
  const beforePendingSeq = seqProvided && (staleSeq
    || (state.pending === "at" && state.pendingSeq !== undefined && nextSeq < state.pendingSeq));
  if (beforePendingAt || beforePendingSeq) return;
  if (!atAdvance && !seqAdvance) {
    // An equal seq completes an at-only pending boundary whose new clear kept the same clear_floor_seq.
    if (state.pending === "seq" && seqProvided && !atAdvance) clearPendingBoundary(state);
    return;
  }
  if (state.pending === "seq" && seqProvided && !atAdvance) {
    clearPendingBoundary(state);
    if (seqAdvance) {
      clearFloorSeqs.set(conversation, nextSeq!);
      for (const listener of [...clearFloorSeqListeners]) listener();
    }
    return;
  }
  if (state.pending === "at" && atAdvance && !seqAdvance) {
    clearPendingBoundary(state);
    if (seqProvided && nextSeq !== undefined) clearFloorSeqs.set(conversation, Math.max(previousSeq ?? 0, nextSeq));
    applyClearFloorAtSnapshot(conversation, nextAt!);
    return;
  }
  let beforeClearFeeds = st.beforeClearFeeds;
  let taskCards = st.taskCards;
  if (atAdvance) {
    clearFloors.set(conversation, nextAt!);
    feedReads.delete(conversation);
    clearConversationCardSnapshot(conversation);
    beforeClearFeeds = { ...beforeClearFeeds };
    taskCards = { ...taskCards };
    delete beforeClearFeeds[conversation];
    delete taskCards[conversation];
  }
  if (seqAdvance) clearFloorSeqs.set(conversation, nextSeq!);
  const clearEpochCap = reconcileBranchRewriteBumps(conversation, clearFloorSeqs.get(conversation));
  settledFallbacks.delete(conversation);
  feedBranchRewinds.delete(conversation);
  dropRewindWindowCache(conversation);
  clearDeferredRewindCards(conversation);
  const current = st.feeds[conversation] ?? [];
  for (const item of current) recordFeedCausalHighWater(conversation, item);
  const fence = advanceFeedClearFence(conversation, clearEpochCap);
  causalLoadedEpoch.delete(conversation);
  liveOnlyFeedCardIds.delete(conversation);
  const floorForFilter = atAdvance ? nextAt! : feedClearFloor(conversation);
  const after = current.filter((item) => feedCardSurvivesClearFence(item, fence, floorForFilter));
  feedChars.set(`after:${conversation}`, after.reduce((sum, item) => sum + feedItemChars(item), 0));
  set({
    feeds: { ...st.feeds, [conversation]: after },
    ...(atAdvance ? { beforeClearFeeds, taskCards } : {}),
  });
  if (atAdvance) for (const listener of [...clearFloorListeners]) listener(conversation, Number(nextAt! / 1_000_000n));
  if (seqAdvance) for (const listener of [...clearFloorSeqListeners]) listener();
  clearPendingBoundary(state);
  if (atAdvance && !seqProvided) {
    state.pending = "seq";
    state.pendingAt = nextAt;
  } else if (seqAdvance && !atProvided) {
    state.pending = "at";
    state.pendingSeq = nextSeq;
  }
}

/** Settled fallback card ids remembered for a conversation across turns. */
export function feedSettledFallbackIds(conversation: string): ReadonlySet<string> {
  feedClearFloor(conversation);
  return settledFallbacks.get(conversation) ?? EMPTY_CARD_IDS;
}

/** Forget a conversation's persisted settled fallback state (authoritative rewrite, clear or scope switch). */
export function clearFeedSettledFallback(conversation?: string): void {
  if (conversation === undefined) settledFallbacks.clear();
  else settledFallbacks.delete(conversation);
}

/** The conversation's exclusive wire clear_floor_seq when known, otherwise undefined. */
export function feedClearFloorSeq(conversation: string): number | undefined {
  feedClearFloor(conversation);
  return clearFloorSeqs.get(conversation);
}

/** The conversation's inclusive U7 effective causal sequence clear floor (clear_floor_seq + 1), 0 when none. */
export function feedClearFloorInclusive(conversation: string): number {
  return u7ClearFloorInclusive(feedClearFloorSeq(conversation));
}

/** Called when a conversation's authoritative clear floor advances (from a feed page or a local clear). */
export function onFeedClearFloor(listener: (conversation: string, floorAt: number) => void): () => void {
  clearFloorListeners.add(listener);
  return () => { clearFloorListeners.delete(listener); };
}

/** Called when a conversation's exclusive wire clear_floor_seq advances. */
export function onFeedClearFloorSeq(listener: () => void): () => void {
  clearFloorSeqListeners.add(listener);
  return () => { clearFloorSeqListeners.delete(listener); };
}

/** Apply one clear boundary as a pair (`clear_floor_at`, `clear_floor_seq`) from a feed page, catch-up or clear
 *  receipt. Applying the same boundary again, or later supplying its paired value, never advances the fence twice. */
export function setFeedClearBoundary(conversation: string, clear: { at?: string | null; seq?: number | null }): void {
  const nextAt = typeof clear.at === "string" && clear.at.length > 0 ? timeNs(clear.at) : null;
  const rawSeq = clear.seq;
  const nextSeq = typeof rawSeq === "number" && Number.isFinite(rawSeq) && Number.isInteger(rawSeq) && rawSeq >= 0
    ? rawSeq : undefined;
  if (nextAt === null && nextSeq === undefined) return;
  applyClearBoundary(conversation, nextAt ?? undefined, nextSeq);
}

/** Record a feed page's exclusive wire clear_floor_seq when it advances. */
export function setFeedClearFloorSeq(conversation: string, seq: number | undefined): void {
  if (typeof seq !== "number" || !Number.isFinite(seq) || !Number.isInteger(seq) || seq < 0) return;
  applyClearBoundary(conversation, undefined, seq);
}

/** Subscribe to the conversation's wire clear_floor_seq for live U7 clipping. */
function subscribeFeedClearFloorSeq(listener: () => void): () => void {
  clearFloorSeqListeners.add(listener);
  return () => { clearFloorSeqListeners.delete(listener); };
}

export function useFeedClearFloorSeq(conversation: string | undefined): number | undefined {
  return useSyncExternalStore(
    subscribeFeedClearFloorSeq,
    () => (conversation ? feedClearFloorSeq(conversation) : undefined),
    () => (conversation ? feedClearFloorSeq(conversation) : undefined),
  );
}

/** Reset the default and expanded cursors and snapshots when a newer clear boundary becomes known. */
export function setFeedClearFloor(conversation: string, at: string) {
  const next = timeNs(at);
  if (next === null) return;
  applyClearBoundary(conversation, next, undefined);
}
let feedRevision = 0;
let feedEpoch = 0;
const feedGeneration = () => { credentialOwner(); return feedEpoch; };
const itemRevisions = new Map<string, number>();
// A live plan transition or an owner action wins over an older feed snapshot.
const planRevisions = new Map<string, number>();
const MAX_FEED_ITEMS = 2_000;
const MAX_FEED_CHARS = 4_000_000;
const MAX_PLANS = 1_000;
const MAX_REVISIONS = 8_000;
const feedChars = new Map<string, number>();
let feedMounts = new MountReferences();

export function retainFeedConversation(conversation: string): () => void {
  if (!conversation) return () => {};
  const mounts = feedMounts;
  mounts.retain(conversation);
  return () => {
    mounts.release(conversation);
    if (feedMounts === mounts && !mounts.has(conversation)) received(st.feeds[conversation] ?? [], undefined, false, false, true, "preserve");
  };
}

export function feedItemChars(item: FeedItem): number {
  return 64 + (item.ref?.length ?? 0) + JSON.stringify(item.body ?? null).length;
}

/** Drops the oldest cards, never the newest item, when a conversation exceeds its count or JSON-character budget. */
export function capFeedItems(items: FeedItem[], maxItems = MAX_FEED_ITEMS, maxChars = MAX_FEED_CHARS): FeedItem[] {
  let chars = items.reduce((sum, item) => sum + feedItemChars(item), 0);
  let start = 0;
  while (start < items.length - 1 && (items.length - start > maxItems || chars > maxChars)) {
    chars -= feedItemChars(items[start]);
    start++;
  }
  return start ? items.slice(start) : items;
}

export function capPlans(plans: Record<string, TaskPlan>, max = MAX_PLANS): Record<string, TaskPlan> {
  const entries = Object.entries(plans);
  if (entries.length <= max) return plans;
  // An open plan may still be waiting for the user to start it. Unknown states are protected too; only plans already
  // started or dismissed are safe to evict, and the map may exceed max when there are not enough of those.
  const evictable = entries.filter(([, plan]) => (plan.state === "started" && !hasDeferredPlanTasks(plan)) || plan.state === "dismissed");
  const protectedCount = entries.length - evictable.length;
  const keepEnded = Math.max(0, max - protectedCount);
  const endedIds = new Set(evictable.slice(evictable.length - keepEnded).map(([id]) => id));
  const kept = entries.filter(([id, plan]) =>
    hasDeferredPlanTasks(plan) || (plan.state !== "started" && plan.state !== "dismissed") || endedIds.has(id));
  if (kept.length === entries.length) return plans;
  return Object.fromEntries(kept);
}

/** Insert/update in LRU order: replacing an existing plan moves it to the newest end. */
export function mergePlans(current: Record<string, TaskPlan>, updates: Record<string, TaskPlan>, max = MAX_PLANS): Record<string, TaskPlan> {
  const next = { ...current };
  for (const [id, plan] of Object.entries(updates)) {
    delete next[id];
    next[id] = plan;
  }
  return capPlans(next, max);
}

export function rememberRevision(map: Map<string, number>, key: string, revision: number, max = MAX_REVISIONS) {
  map.delete(key); // insertion order is the LRU
  map.set(key, revision);
  while (map.size > max) map.delete(map.keys().next().value!);
}
let draftOwners = new WeakMap<FeedItem, string>();
const feedKey = (item: FeedItem) => `${item.conversation}/${item.id}`;
export const currentCard = (card: FeedItem) => st.feeds[card.conversation]?.find((it) => it.id === card.id) ?? card;
const listeners = new Set<() => void>();
function set(patch: Partial<FeedState>) {
  st = { ...st, ...patch };
  listeners.forEach((l) => l());
}

export function setFeedActionBusy(key: string, held: boolean | undefined) {
  const busy = { ...st.busy };
  if (held === undefined) delete busy[key];
  else busy[key] = held;
  set({ busy });
}

export function recordPlanDecision(plan: TaskPlan, manager: string | undefined) {
  rememberRevision(planRevisions, plan.id, ++feedRevision);
  set({ plans: mergePlans(st.plans, { [plan.id]: { ...plan, manager } }) });
}

export function useFeed<T>(select: (s: FeedState) => T): T {
  return useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => select(st),
    () => select(st), // static rendering (tests)
  );
}

export function getFeedState() {
  return st;
}

/** Whether two copies of one feed id differ only in optional U7 causal anchor fields. */
function sameFeedCausal(a: FeedItem, b: FeedItem): boolean {
  return a.turn_id === b.turn_id && a.after_item_id === b.after_item_id
    && a.causal_seq === b.causal_seq && a.causal_epoch === b.causal_epoch;
}

// Each card's U7 time in nanoseconds, 0 when Unknown. The chat sorts its whole feed at every new transcript item; a card
// is replaced, never edited, so its time is parsed once.
const feedTimes = new WeakMap<FeedItem, bigint>();
function feedTimeNs(item: FeedItem): bigint {
  let ns = feedTimes.get(item);
  if (ns === undefined) feedTimes.set(item, ns = u7TimeKey({ at: item.at }).valueNs);
  return ns;
}

/** Unified U7 feed time order: known nanosecond/millisecond scale first, Unknown last, id tie-break. */
export function compareFeedTime(a: FeedItem, b: FeedItem): number {
  return u7CompareTime({ id: a.id, at_ns: feedTimeNs(a) }, { id: b.id, at_ns: feedTimeNs(b) });
}

/** Puts items into a conversation's feed, oldest first, without repeats; one it has whose body changed (a message
 *  card sent) takes the new body. */
export function mergeInto(list: FeedItem[], items: FeedItem[]): FeedItem[] {
  const have = new Map(list.map((i) => [i.id, i]));
  const changed = new Map(items.filter((i) => have.has(i.id) && (!sameValue(i.body, have.get(i.id)!.body) || !sameFeedCausal(i, have.get(i.id)!) || i.timeline && !sameValue(i.timeline, have.get(i.id)!.timeline))).map((i) => [i.id, i]));
  const fresh = items.filter((i) => !have.has(i.id));
  if (!fresh.length && !changed.size) return list;
  const kept = changed.size ? list.map((i) => changed.get(i.id) ?? i) : list;
  if (!fresh.length) return kept;
  return [...kept, ...fresh].sort(compareFeedTime);
}

/** When Persona sent a reply, and the actual text if the hub recorded it. */
export function cardSent(it: FeedItem): { at: string; text: string } | undefined {
  const at = field(it, "sent_at");
  return at ? { at, text: field(it, "sent") ?? "" } : undefined;
}

/** Handled elsewhere, not from this card (#4797): the hub's filed_at; a sent card is never filed. */
export function cardFiled(it: FeedItem): { at: string } | undefined {
  const at = field(it, "filed_at");
  return at && !field(it, "sent_at") ? { at } : undefined;
}

/** The user dismissed this exact draft, without sending it or completing its task. */
export function cardDismissed(it: FeedItem): { at: string; id: string } | undefined {
  const at = field(it, "dismissed_at");
  const id = field(it, "dismissal_id");
  return at && !cardSent(it) ? { at, id: id ?? "" } : undefined;
}

/** The plan a feed item carries, when it names the same plan and conversation. */
export function itemPlan(item: FeedItem): TaskPlan | undefined {
  const p = item.body?.plan as TaskPlan | undefined;
  return p && p.id === item.ref && p.conversation === item.conversation && Array.isArray(p.tasks) ? p : undefined;
}

// The to-dos each set of plans lists, by conversation. The chat asks for every task item at every render, streaming
// included; the store replaces its plans whenever one of them changes.
const plannedTodos = new WeakMap<Readonly<Record<string, TaskPlan>>, Map<string, Set<string>>>();

/** Whether a plan of the conversation lists the to-do of `task` item `it`, or did until a later plan carried it on
 *  (#11854): the plan's own item draws its card. */
export function plannedTaskItem(it: FeedItem, plans: Readonly<Record<string, TaskPlan>>): boolean {
  let planned = plannedTodos.get(plans);
  if (!planned) {
    planned = new Map();
    for (const plan of Object.values(plans)) {
      const todos = planned.get(plan.conversation) ?? new Set<string>();
      for (const task of plan.tasks) {
        const lost = plan.state === "started" && !task.error && !task.skipped && !task.covered_by && !task.permission_deferred;
        for (const id of task.todo_id ? [task.todo_id] : lost ? [task.continues, task.reuse_todo, task.reserved_todo_id] : []) if (id) todos.add(id);
      }
      planned.set(plan.conversation, todos);
    }
    plannedTodos.set(plans, planned);
  }
  return Boolean(it.ref && planned.get(it.conversation)?.has(it.ref));
}

/** Whether a Persona chat draws anything for this item (views/assistant/Tasks.tsx FeedLineView, `simplified`). One that
 *  is known to draw nothing has no place in the chat from the start: its row would hold one until it is measured. An item
 *  of a kind not known here has one. */
export function feedItemDrawn(it: FeedItem, plans: Readonly<Record<string, TaskPlan>> = {}, later: Readonly<Record<string, boolean>> = {}): boolean {
  switch (it.kind) {
    case "receipt":
    case "review":
    case "report":
      return false;
    case "plan":
      return Boolean((it.ref ? plans[it.ref] : undefined) ?? itemPlan(it));
    case "task":
      return it.body?.reason === "handover" || Boolean(it.ref) && !plannedTaskItem(it, plans);
    case "message":
      return Boolean(it.ref) && !later[it.id] && Boolean(cardSent(it) || cardFiled(it));
    case "notice":
      return feedNotice(it) !== undefined;
    case "view":
    case "inbox_suggestion":
      return Boolean(it.ref);
    default:
      return true;
  }
}

export function receiveFeedItems(items: FeedItem[]) {
  received(items);
}

/** Explicit constant upper bound for a stored branch-rewind anchor window and its companion anchor sets/maps.
 *  Keeps the rewind filter bounded (R4) while still holding every anchor of the current live transcript window
 *  (when that window fits) plus recent non-live history. Shared with the cross-client contract constant. */
export const FEED_BRANCH_REWIND_ANCHOR_LIMIT = U7_DEFAULT_ANCHOR_WINDOW_LIMIT;

export interface FeedBranchRewind {
  /** Inclusive effective causal sequence boundary of the retracted transcript tail. */
  toTurn: number;
  /** Effective causal sequence by transcript item id visible before the rewrite; anchored cards follow their anchor. */
  anchorCausalSeqs?: ReadonlyMap<string, number>;
  /** Transcript item ids visible after the rewrite; an anchored card retires when its anchor no longer exists. */
  visibleItemIds?: ReadonlySet<string>;
  /** Retracted transcript item ids; cards anchored to them retire atomically. */
  removedItemIds?: ReadonlySet<string>;
  /** Retracted turn identities; cards whose `turn_id` names one retire like removed anchor items. */
  removedTurnIds?: ReadonlySet<string>;
  /** Exact card ids retired at the rewrite; when set, only these cards retire so later cards are unaffected. */
  retiredCardIds?: ReadonlySet<string>;
  /** True when the bounded retraction evidence overflowed. Turn-only cards not proven alive fail closed
   *  instead of defaulting to keep: retire when the full transcript is loaded, defer while older history is pending. */
  removedItemIdsTruncated?: boolean;
  removedTurnIdsTruncated?: boolean;
  retiredCardIdsTruncated?: boolean;
  /** Turn identities proven present in the authoritative loaded transcript (item ids and item turn_id values). */
  survivingTurnIds?: ReadonlySet<string>;
  /** Pre-rewrite causal generation; cards carrying a newer causal_epoch are genuine post-rewrite replacements. */
  rewriteEpoch?: number;
  /** Lowest transcript item seq visible after the rewrite; lets an out-of-order clear boundary tell a post-clear page
   *  rewrite from a rewrite that preceded the clear. */
  visibleTranscriptMinSeq?: number;
  /** True when older transcript history was still unloaded at the rewrite (`hasMore`). Tracked for context and
   *  diagnostics; unknown anchors are deferred until their anchor item loads regardless of exhaustion. */
  earlierHistoryPending?: boolean;
  /** Replacement cards installed in the same state update after retraction filtering. */
  replacementCards?: readonly FeedItem[];
}

function nonEmptyId(value: unknown): string | null {
  return typeof value === "string" && value.length > 0 ? value : null;
}

const EMPTY_ANCHOR_IDS: ReadonlySet<string> = new Set();

/** Keep the newest entries of a bounded anchor set (Set iteration order is oldest -> newest). */
function limitRewindIds(
  ids: ReadonlySet<string> | undefined,
  limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT,
): ReadonlySet<string> | undefined {
  if (!ids || ids.size <= limit) return ids;
  const list = [...ids];
  return new Set(list.slice(list.length - limit));
}

/** Limit a structural retraction set and remember whether evidence was evicted. */
function limitRewindIdsWithFlag(
  ids: ReadonlySet<string> | undefined,
  alreadyTruncated: boolean | undefined,
  limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT,
): { ids: ReadonlySet<string> | undefined; truncated: true | undefined } {
  if (!ids) {
    return { ids: undefined, truncated: alreadyTruncated ? true : undefined };
  }
  if (ids.size <= limit) {
    return { ids, truncated: alreadyTruncated ? true : undefined };
  }
  const list = [...ids];
  return { ids: new Set(list.slice(list.length - limit)), truncated: true };
}

/** Drop every id retracted by the merged removed-item/removed-turn evidence. Returns the original set reference
 *  when nothing overlaps so unchanged streaming ticks stay zero-copy. */
function filterRemovedTurnIds(
  ids: ReadonlySet<string> | undefined,
  removedItemIds: ReadonlySet<string> | undefined,
  removedTurnIds: ReadonlySet<string> | undefined,
): ReadonlySet<string> | undefined {
  if (!ids) return undefined;
  let overlap = false;
  for (const id of ids) {
    if (removedItemIds?.has(id) || removedTurnIds?.has(id)) {
      overlap = true;
      break;
    }
  }
  if (!overlap) return ids;
  const next = new Set<string>();
  for (const id of ids) {
    if (!removedItemIds?.has(id) && !removedTurnIds?.has(id)) next.add(id);
  }
  return next;
}

function addSurvivingItemIdentities(
  items: Iterable<RewindTranscriptItem>,
  target: Set<string>,
  removedItemIds: ReadonlySet<string> | undefined,
  removedTurnIds: ReadonlySet<string> | undefined,
): void {
  for (const item of items) {
    const id = nonEmptyId(item.id);
    if (id !== null && !removedItemIds?.has(id) && !removedTurnIds?.has(id)) target.add(id);
    const turnId = nonEmptyId(item.turn_id);
    if (turnId !== null && !removedItemIds?.has(turnId) && !removedTurnIds?.has(turnId)) target.add(turnId);
  }
}

/** Bound the turn-proof set, keeping turn identities referenced by active/deferred cards first. */
function capTurnProofIds(
  ids: ReadonlySet<string> | undefined,
  priority: ReadonlySet<string>,
  limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT,
): ReadonlySet<string> | undefined {
  if (!ids) return undefined;
  if (ids.size <= limit) return ids;
  const next = new Set<string>();
  for (const id of priority) {
    if (next.size >= limit) break;
    if (ids.has(id)) next.add(id);
  }
  if (next.size < limit) {
    const remaining = [...ids].filter((id) => !next.has(id));
    const room = limit - next.size;
    for (const id of remaining.slice(Math.max(0, remaining.length - room))) next.add(id);
  }
  return next;
}

/** Bound the anchor sequence map, keeping live-window ids first and then the newest stored history. */
function capAnchorCausalSeqs(
  seqs: ReadonlyMap<string, number> | undefined,
  priority: ReadonlySet<string>,
  limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT,
): ReadonlyMap<string, number> | undefined {
  if (!seqs) return undefined;
  if (seqs.size <= limit) return seqs;
  const next = new Map<string, number>();
  for (const id of priority) {
    if (next.size >= limit) break;
    const seq = seqs.get(id);
    if (seq !== undefined) next.set(id, seq);
  }
  if (next.size < limit) {
    const remaining: [string, number][] = [];
    for (const [id, seq] of seqs) {
      if (!next.has(id)) remaining.push([id, seq]);
    }
    const room = limit - next.size;
    for (const [id, seq] of remaining.slice(Math.max(0, remaining.length - room))) next.set(id, seq);
  }
  return next;
}

/** Enforce the explicit constant bound on every branch-rewind anchor and retraction collection. */
function boundBranchRewind(
  rewind: FeedBranchRewind,
  limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT,
  priorityTurnIds?: ReadonlySet<string>,
): FeedBranchRewind {
  const visibleItemIds = limitRewindIds(rewind.visibleItemIds, limit);
  const anchorCausalSeqs = capAnchorCausalSeqs(rewind.anchorCausalSeqs, visibleItemIds ?? EMPTY_ANCHOR_IDS, limit);
  const removedItems = limitRewindIdsWithFlag(rewind.removedItemIds, rewind.removedItemIdsTruncated, limit);
  const removedTurns = limitRewindIdsWithFlag(rewind.removedTurnIds, rewind.removedTurnIdsTruncated, limit);
  const retiredCards = limitRewindIdsWithFlag(rewind.retiredCardIds, rewind.retiredCardIdsTruncated, limit);
  const survivingTurnIds = capTurnProofIds(
    filterRemovedTurnIds(rewind.survivingTurnIds, removedItems.ids, removedTurns.ids),
    priorityTurnIds ?? EMPTY_ANCHOR_IDS,
    limit,
  );
  const changed = visibleItemIds !== rewind.visibleItemIds
    || anchorCausalSeqs !== rewind.anchorCausalSeqs
    || removedItems.ids !== rewind.removedItemIds
    || removedTurns.ids !== rewind.removedTurnIds
    || retiredCards.ids !== rewind.retiredCardIds
    || removedItems.truncated !== rewind.removedItemIdsTruncated
    || removedTurns.truncated !== rewind.removedTurnIdsTruncated
    || retiredCards.truncated !== rewind.retiredCardIdsTruncated
    || survivingTurnIds !== rewind.survivingTurnIds;
  if (!changed) return rewind;
  const next: FeedBranchRewind = {
    ...rewind,
    visibleItemIds,
    anchorCausalSeqs,
    removedItemIds: removedItems.ids,
    removedTurnIds: removedTurns.ids,
    retiredCardIds: retiredCards.ids,
  };
  if (removedItems.truncated) next.removedItemIdsTruncated = true;
  else delete next.removedItemIdsTruncated;
  if (removedTurns.truncated) next.removedTurnIdsTruncated = true;
  else delete next.removedTurnIdsTruncated;
  if (retiredCards.truncated) next.retiredCardIdsTruncated = true;
  else delete next.retiredCardIdsTruncated;
  if (survivingTurnIds) next.survivingTurnIds = survivingTurnIds;
  else delete next.survivingTurnIds;
  return next;
}

function hasTruncatedRetractionEvidence(rewind: FeedBranchRewind): boolean {
  return Boolean(
    rewind.removedItemIdsTruncated
    || rewind.removedTurnIdsTruncated
    || rewind.retiredCardIdsTruncated,
  );
}

function hasIncompleteRetractionEvidence(rewind: FeedBranchRewind): boolean {
  return hasTruncatedRetractionEvidence(rewind)
    || (rewind.removedItemIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT
    || (rewind.removedTurnIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT
    || (rewind.retiredCardIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT;
}

function collectCardTurnIds(cards: Iterable<FeedItem>, target: Set<string>): Set<string> {
  for (const card of cards) {
    const turnId = nonEmptyId(card.turn_id);
    if (turnId !== null) target.add(turnId);
  }
  return target;
}

function collectProtectedTurnIds(conversation: string, deferred?: Map<string, FeedItem>): Set<string> {
  const ids = new Set<string>();
  collectCardTurnIds(st.feeds[conversation] ?? [], ids);
  if (deferred) collectCardTurnIds(deferred.values(), ids);
  return ids;
}

type RewindTranscriptItem = Pick<Item, "id" | "seq" | "causal_seq" | "turn_id">;

function rewindTranscriptSeq(item: Pick<Item, "seq" | "causal_seq">): number {
  const transcriptSeq = typeof item.seq === "number" && Number.isFinite(item.seq) && item.seq > 0
    ? item.seq
    : u7WebItemCausalSeq(item);
  return transcriptSeq > 0 ? transcriptSeq : 0;
}

/** Three-way branch-rewind verdict for one card. Never compares a card's independent feed `causal_seq` counter with
 *  transcript-space sequences: only transcript-item anchor sequences (`anchorCausalSeqs` / `visibleItemIds`) and
 *  explicit removals decide retirement, while unknown anchors are deferred until their transcript item arrives. A
 *  turn-only card whose structural retraction evidence was bounded fails closed instead of defaulting to keep: it retires
 *  once the full authoritative transcript is loaded and stays deferred while older history is pending, unless an
 *  authoritative surviving transcript item/turn proves it alive. A card that names neither an item nor a turn, as most task
 *  cards and drafts do, is kept: the client has no evidence about it either way. */
export type FeedBranchRewindVerdict = "keep" | "defer" | "retire";

export function feedCardBranchRewindVerdict(card: FeedItem, rewind: FeedBranchRewind): FeedBranchRewindVerdict {
  if (rewind.replacementCards?.some((replacement) => replacement.id === card.id)) return "keep";
  const anchor = nonEmptyId(card.after_item_id);
  const turn = nonEmptyId(card.turn_id);
  if (anchor !== null && rewind.removedItemIds?.has(anchor)) return "retire";
  if (turn !== null && (rewind.removedTurnIds?.has(turn) || rewind.removedItemIds?.has(turn))) return "retire";
  const postRewriteReplacement = rewind.rewriteEpoch !== undefined
    && (u7PositiveInt(card.causal_epoch) ?? 0) > rewind.rewriteEpoch;
  if (rewind.retiredCardIds?.has(card.id)) return postRewriteReplacement ? "keep" : "retire";
  if (postRewriteReplacement) return "keep";
  if (anchor !== null) {
    const anchorSeq = rewind.anchorCausalSeqs?.get(anchor);
    if (anchorSeq !== undefined) return anchorSeq > rewind.toTurn ? "retire" : "keep";
    if (rewind.visibleItemIds?.has(anchor)) return "keep";
    if (!rewind.visibleItemIds && !rewind.anchorCausalSeqs) return "keep";
    return "defer";
  }
  if (turn !== null && (rewind.visibleItemIds?.has(turn) || rewind.survivingTurnIds?.has(turn))) {
    return "keep";
  }
  if (turn !== null && hasIncompleteRetractionEvidence(rewind)) {
    return rewind.earlierHistoryPending ? "defer" : "retire";
  }
  return "keep";
}

/** Whether a branch rewind keeps a feed card visible in the active feed or timeline. Deferred unknown-anchor cards
 *  are not kept until their anchor item loads and promotes them. */
export function feedCardRetiredByBranchRewind(card: FeedItem, rewind: FeedBranchRewind): boolean {
  return feedCardBranchRewindVerdict(card, rewind) !== "keep";
}

function mergeBranchRewind(previous: FeedBranchRewind | undefined, next: FeedBranchRewind): FeedBranchRewind {
  const removedItemIds = new Set([...(previous?.removedItemIds ?? []), ...(next.removedItemIds ?? [])]);
  const removedTurnIds = new Set([...(previous?.removedTurnIds ?? []), ...(next.removedTurnIds ?? [])]);
  const retiredCardIds = new Set([...(previous?.retiredCardIds ?? []), ...(next.retiredCardIds ?? [])]);
  // A new rewrite never carries the previous rewrite's surviving-turn proof forward: rebuild it strictly from the
  // incoming post-rewrite proof and drop every id retracted by the complete merged evidence before bounding.
  const survivingTurnIds = filterRemovedTurnIds(next.survivingTurnIds, removedItemIds, removedTurnIds);
  const merged: FeedBranchRewind = {
    ...next,
    anchorCausalSeqs: next.anchorCausalSeqs ?? previous?.anchorCausalSeqs,
    visibleItemIds: next.visibleItemIds ?? previous?.visibleItemIds,
    visibleTranscriptMinSeq: next.visibleTranscriptMinSeq ?? previous?.visibleTranscriptMinSeq,
    earlierHistoryPending: next.earlierHistoryPending ?? previous?.earlierHistoryPending,
    removedItemIds: removedItemIds.size ? removedItemIds : undefined,
    removedTurnIds: removedTurnIds.size ? removedTurnIds : undefined,
    retiredCardIds: retiredCardIds.size ? retiredCardIds : undefined,
    replacementCards: next.replacementCards,
  };
  if (next.removedItemIdsTruncated || previous?.removedItemIdsTruncated) merged.removedItemIdsTruncated = true;
  else delete merged.removedItemIdsTruncated;
  if (next.removedTurnIdsTruncated || previous?.removedTurnIdsTruncated) merged.removedTurnIdsTruncated = true;
  else delete merged.removedTurnIdsTruncated;
  if (next.retiredCardIdsTruncated || previous?.retiredCardIdsTruncated) merged.retiredCardIdsTruncated = true;
  else delete merged.retiredCardIdsTruncated;
  if (survivingTurnIds) merged.survivingTurnIds = survivingTurnIds;
  else delete merged.survivingTurnIds;
  return merged;
}

function deferRewindCard(conversation: string, card: FeedItem): boolean {
  let buffer = deferredRewindCards.get(conversation);
  if (!buffer) {
    buffer = new Map();
    deferredRewindCards.set(conversation, buffer);
  }
  buffer.delete(card.id);
  buffer.set(card.id, card);
  if (buffer.size > MAX_FEED_ITEMS) {
    const ordered = [...buffer.values()].sort(compareFeedTime);
    for (const stale of ordered.slice(0, buffer.size - MAX_FEED_ITEMS)) buffer.delete(stale.id);
    return true;
  }
  return false;
}

function undeferRewindCard(conversation: string, id: string): void {
  const buffer = deferredRewindCards.get(conversation);
  if (!buffer) return;
  buffer.delete(id);
  if (!buffer.size) deferredRewindCards.delete(conversation);
}

function replaceDeferredRewindCards(conversation: string, cards: readonly FeedItem[]): void {
  if (!cards.length) {
    deferredRewindCards.delete(conversation);
    return;
  }
  const buffer = new Map<string, FeedItem>();
  for (const card of cards) buffer.set(card.id, card);
  if (buffer.size > MAX_FEED_ITEMS) {
    const ordered = [...buffer.values()].sort(compareFeedTime);
    for (const stale of ordered.slice(0, buffer.size - MAX_FEED_ITEMS)) buffer.delete(stale.id);
  }
  deferredRewindCards.set(conversation, buffer);
}

function clearDeferredRewindCards(conversation: string): void {
  deferredRewindCards.delete(conversation);
}

interface RewindWindowCache {
  arrayRef: WeakRef<readonly RewindTranscriptItem[]>;
  length: number;
  firstItem: RewindTranscriptItem | undefined;
  lastItem: RewindTranscriptItem | undefined;
  minSeq: number | undefined;
  saturated: boolean;
  /** Non-saturated: every unique live item id in snapshot order. Saturated: the newest limit live ids. */
  liveIds: string[];
  /** Selected historical (non-live) ids kept in the bounded window, oldest first. */
  historicalIds: string[];
}

const rewindWindowCaches = new Map<string, RewindWindowCache>();

function dropRewindWindowCache(conversation: string): void {
  rewindWindowCaches.delete(conversation);
}

function sameIdMembership(set: ReadonlySet<string> | undefined, ordered: readonly string[]): boolean {
  if (!set) return ordered.length === 0;
  if (set.size !== ordered.length) return false;
  for (const id of ordered) if (!set.has(id)) return false;
  return true;
}

function sameIdSet(a: ReadonlySet<string> | undefined, b: ReadonlySet<string> | undefined): boolean {
  if (a === b) return true;
  if (!a || !b || a.size !== b.size) return false;
  for (const id of a) if (!b.has(id)) return false;
  return true;
}

interface RewindWindowSelection {
  saturated: boolean;
  /** Live ids retained for incremental cache reuse: newest limit raw live ids, or all live ids when unsaturated. */
  liveIds: string[];
  keptHistorical: string[];
  ordered: string[];
}

function chooseRewindWindow(
  allLive: readonly string[],
  historicalCandidates: readonly string[],
  protectedAnchors: ReadonlySet<string>,
  limit: number,
  alreadySaturated: boolean,
): RewindWindowSelection {
  const saturated = alreadySaturated || allLive.length > limit;
  if (!saturated) {
    const liveSet = new Set(allLive);
    const historical = historicalCandidates.filter((id) => !liveSet.has(id));
    const room = Math.max(0, limit - allLive.length);
    const keptHistorical = historical.length > room ? historical.slice(historical.length - room) : [...historical];
    return {
      saturated: false,
      liveIds: [...allLive],
      keptHistorical,
      ordered: [...keptHistorical, ...allLive],
    };
  }
  const rawLiveIds = allLive.length > limit ? allLive.slice(allLive.length - limit) : [...allLive];
  const chosen = new Set<string>();
  for (const id of allLive) {
    if (chosen.size >= limit) break;
    if (protectedAnchors.has(id)) chosen.add(id);
  }
  for (let index = allLive.length - 1; index >= 0 && chosen.size < limit; index--) {
    chosen.add(allLive[index]!);
  }
  const selectedLive = allLive.filter((id) => chosen.has(id));
  const room = Math.max(0, limit - selectedLive.length);
  const historical = historicalCandidates.filter((id) => !chosen.has(id));
  const keptHistorical = room > 0 && historical.length ? historical.slice(Math.max(0, historical.length - room)) : [];
  return {
    saturated: true,
    liveIds: rawLiveIds,
    keptHistorical,
    ordered: [...keptHistorical, ...selectedLive],
  };
}

function protectedDeferredAnchors(deferred: Map<string, FeedItem> | undefined, liveKnown: ReadonlySet<string>): Set<string> {
  const protectedAnchors = new Set<string>();
  if (!deferred?.size) return protectedAnchors;
  for (const card of deferred.values()) {
    const anchor = nonEmptyId(card.after_item_id);
    if (anchor !== null && liveKnown.has(anchor)) protectedAnchors.add(anchor);
  }
  return protectedAnchors;
}

/** Extend a stored branch rewind with transcript items loaded after the rewrite (older pages when scrolling up, or
 *  newer pages of a live turn), so deferred cards anchored to them promote into the active feed and timeline. This is
 *  the non-destructive reconciliation path: no new retraction is introduced, so newly observed surviving turn ids are
 *  unioned into `survivingTurnIds` while every id in `removedTurnIds`/`removedItemIds` is still excluded. Unknown
 *  anchors are never discarded solely because earlier history has finished loading: a forward card may arrive before
 *  its transcript item does. Unchanged and tail-appended snapshots use an identity/boundary-checked incremental path so
 *  streaming ticks stay proportional to the delta plus the bounded window instead of rescanning all loaded history. */
export function reconcileFeedBranchRewind(
  conversation: string,
  items: readonly RewindTranscriptItem[],
  earlierHistoryPending: boolean,
): FeedBranchRewind | undefined {
  const stored = feedBranchRewinds.get(conversation);
  if (!stored) {
    dropRewindWindowCache(conversation);
    return undefined;
  }
  const boundedCurrent = boundBranchRewind(stored);
  if (boundedCurrent !== stored) feedBranchRewinds.set(conversation, boundedCurrent);
  const current = boundedCurrent;
  const limit = FEED_BRANCH_REWIND_ANCHOR_LIMIT;
  const currentVisible = current.visibleItemIds;
  const currentAnchors = current.anchorCausalSeqs;
  const deferred = deferredRewindCards.get(conversation);
  const cache = rewindWindowCaches.get(conversation);
  const previousArray = cache?.arrayRef.deref();
  const sameSnapshot = Boolean(cache && previousArray === items && items.length === cache!.length);
  let tailDelta: number | undefined;
  let prefixDelta: number | undefined;
  if (cache && !sameSnapshot && items.length > cache.length && cache.length > 0
      && cache.firstItem !== undefined && cache.lastItem !== undefined) {
    const delta = items.length - cache.length;
    if (delta <= limit) {
      if (items[0] === cache.firstItem && items[cache.length - 1] === cache.lastItem) tailDelta = delta;
      else if (items[delta] === cache.firstItem && items[items.length - 1] === cache.lastItem) prefixDelta = delta;
    }
  }

  let visibleTranscriptMinSeq = current.visibleTranscriptMinSeq;
  let anchorUpdates: [string, number][] | undefined;
  let selection: RewindWindowSelection | undefined;
  let fastItems: readonly RewindTranscriptItem[] = [];
  let fastHandled = false;

  if (cache && (sameSnapshot || tailDelta !== undefined || prefixDelta !== undefined)) {
    const deltaStart = sameSnapshot ? items.length : tailDelta !== undefined ? cache!.length : 0;
    const deltaEnd = sameSnapshot ? items.length : tailDelta !== undefined ? items.length : prefixDelta!;
    const deltaItems = items.slice(deltaStart, deltaEnd);
    const deltaIds: string[] = [];
    const deltaSeen = new Set<string>();
    const knownIds = new Set<string>([...cache.liveIds, ...cache.historicalIds]);
    let validDelta = true;
    // A deferred anchor outside the bounded cache may still be a live item beyond the retained window or a historical
    // id: fall back to the full snapshot scan so protection stays exact when the cache cannot prove membership.
    if (deferred?.size) {
      for (const card of deferred.values()) {
        const anchor = nonEmptyId(card.after_item_id);
        if (anchor !== null && !knownIds.has(anchor)) {
          validDelta = false;
          break;
        }
      }
    }
    for (const item of validDelta ? deltaItems : []) {
      const id = nonEmptyId(item.id);
      if (id === null) continue;
      if (deltaSeen.has(id) || knownIds.has(id)) {
        validDelta = false;
        break;
      }
      deltaSeen.add(id);
      deltaIds.push(id);
      const transcriptSeq = rewindTranscriptSeq(item);
      if (transcriptSeq > 0 && (visibleTranscriptMinSeq === undefined || transcriptSeq < visibleTranscriptMinSeq)) {
        visibleTranscriptMinSeq = transcriptSeq;
      }
      if (currentAnchors) {
        if (currentAnchors.has(id) && currentAnchors.get(id) !== transcriptSeq && transcriptSeq > 0) {
          if (!anchorUpdates) anchorUpdates = [];
          anchorUpdates.push([id, transcriptSeq]);
        }
      }
    }
    if (validDelta) {
      const allLive = tailDelta !== undefined
        ? [...cache.liveIds, ...deltaIds]
        : prefixDelta !== undefined
          ? [...deltaIds, ...cache.liveIds]
          : [...cache.liveIds];
      const knownLive = new Set(allLive);
      const protectedAnchors = protectedDeferredAnchors(deferred, knownLive);
      selection = chooseRewindWindow(allLive, cache.historicalIds, protectedAnchors, limit, cache.saturated);
      fastItems = deltaItems;
      fastHandled = true;
    }
  }

  if (!fastHandled) {
    for (const item of items) {
      const id = nonEmptyId(item.id);
      if (id === null) continue;
      const transcriptSeq = rewindTranscriptSeq(item);
      if (transcriptSeq > 0 && (visibleTranscriptMinSeq === undefined || transcriptSeq < visibleTranscriptMinSeq)) {
        visibleTranscriptMinSeq = transcriptSeq;
      }
    }
    if (currentAnchors) {
      for (const item of items) {
        const id = nonEmptyId(item.id);
        if (id === null) continue;
        const transcriptSeq = rewindTranscriptSeq(item);
        if (transcriptSeq <= 0) continue;
        if (currentAnchors.has(id) && currentAnchors.get(id) !== transcriptSeq) {
          if (!anchorUpdates) anchorUpdates = [];
          anchorUpdates.push([id, transcriptSeq]);
        }
      }
    }
    const liveSet = new Set<string>();
    const liveIds: string[] = [];
    for (const item of items) {
      const id = nonEmptyId(item.id);
      if (id === null || liveSet.has(id)) continue;
      liveSet.add(id);
      liveIds.push(id);
    }
    const protectedAnchors = new Set<string>();
    if (deferred?.size) {
      for (const card of deferred.values()) {
        const anchor = nonEmptyId(card.after_item_id);
        if (anchor !== null && liveSet.has(anchor)) protectedAnchors.add(anchor);
      }
    }
    const historical: string[] = [];
    if (currentVisible) {
      for (const id of currentVisible) {
        if (!liveSet.has(id)) historical.push(id);
      }
    }
    selection = chooseRewindWindow(liveIds, historical, protectedAnchors, limit, false);
  }

  const pendingChanged = earlierHistoryPending !== Boolean(current.earlierHistoryPending);
  const minSeqChanged = visibleTranscriptMinSeq !== current.visibleTranscriptMinSeq;
  const ordered = selection!.ordered;
  const visibleChanged = !sameIdMembership(currentVisible, ordered);
  let nextAnchors: ReadonlyMap<string, number> | undefined = currentAnchors;
  let anchorsChanged = false;
  if (currentAnchors && anchorUpdates) {
    const updated = new Map(currentAnchors);
    for (const [id, seq] of anchorUpdates) updated.set(id, seq);
    nextAnchors = updated;
    anchorsChanged = true;
  }
  if (nextAnchors && nextAnchors.size > limit) {
    const priority = visibleChanged || !currentVisible ? new Set(ordered) : currentVisible;
    nextAnchors = capAnchorCausalSeqs(nextAnchors, priority, limit);
    anchorsChanged = true;
  }
  let nextSurvivingTurnIds = current.survivingTurnIds;
  {
    const existing = filterRemovedTurnIds(current.survivingTurnIds, current.removedItemIds, current.removedTurnIds);
    const proof = new Set<string>();
    if (fastHandled && prefixDelta !== undefined) {
      // Older page prepended: keep older delta identities ahead of the newer existing proof so the bound evicts
      // oldest transcript identities first, matching a full snapshot scan.
      addSurvivingItemIdentities(fastItems, proof, current.removedItemIds, current.removedTurnIds);
      for (const id of existing ?? []) proof.add(id);
    } else if (fastHandled) {
      for (const id of existing ?? []) proof.add(id);
      addSurvivingItemIdentities(fastItems, proof, current.removedItemIds, current.removedTurnIds);
    } else {
      // Full snapshot scan: insert transcript identities in snapshot order first so existing ids already present keep
      // their transcript position and any previously proven non-snapshot ids stay behind newer snapshot identities.
      addSurvivingItemIdentities(items, proof, current.removedItemIds, current.removedTurnIds);
      for (const id of existing ?? []) proof.add(id);
    }
    const capped = capTurnProofIds(proof, collectProtectedTurnIds(conversation, deferred), limit);
    if (capped !== undefined && (capped.size > 0 || current.survivingTurnIds !== undefined)) {
      nextSurvivingTurnIds = capped;
    } else {
      nextSurvivingTurnIds = undefined;
    }
    if (sameIdSet(nextSurvivingTurnIds, current.survivingTurnIds)) nextSurvivingTurnIds = current.survivingTurnIds;
  }
  const survivingChanged = nextSurvivingTurnIds !== current.survivingTurnIds;
  let next: FeedBranchRewind = visibleChanged || minSeqChanged || pendingChanged || anchorsChanged || survivingChanged
    ? {
      ...current,
      ...(visibleChanged ? { visibleItemIds: new Set(ordered) } : {}),
      ...(anchorsChanged ? { anchorCausalSeqs: nextAnchors } : {}),
      ...(minSeqChanged && visibleTranscriptMinSeq !== undefined ? { visibleTranscriptMinSeq } : {}),
      ...(pendingChanged ? { earlierHistoryPending } : {}),
      ...(survivingChanged ? { survivingTurnIds: nextSurvivingTurnIds } : {}),
    }
    : current;
  rewindWindowCaches.set(conversation, {
    arrayRef: sameSnapshot && cache ? cache.arrayRef : new WeakRef(items),
    length: items.length,
    firstItem: items[0],
    lastItem: items[items.length - 1],
    minSeq: visibleTranscriptMinSeq,
    saturated: selection!.saturated,
    liveIds: selection!.liveIds,
    historicalIds: selection!.keptHistorical,
  });

  const promoted: FeedItem[] = [];
  const retiredNow: string[] = [];
  const priorityTurnIds = collectProtectedTurnIds(conversation, deferred);
  if (deferred?.size) {
    const remaining: FeedItem[] = [];
    for (const card of deferred.values()) {
      const verdict = feedCardBranchRewindVerdict(card, next);
      if (verdict === "keep") promoted.push(card);
      else if (verdict === "retire") retiredNow.push(card.id);
      else remaining.push(card);
    }
    if (promoted.length || retiredNow.length) {
      replaceDeferredRewindCards(conversation, remaining);
    }
  }
  if (retiredNow.length) {
    const retired = limitRewindIdsWithFlag(
      new Set([...(next.retiredCardIds ?? []), ...retiredNow]),
      next.retiredCardIdsTruncated,
      limit,
    );
    next = {
      ...next,
      retiredCardIds: retired.ids,
    };
    if (retired.truncated) next.retiredCardIdsTruncated = true;
    else delete next.retiredCardIdsTruncated;
    if (retired.truncated && next.survivingTurnIds === undefined) {
      const proof = new Set<string>();
      addSurvivingItemIdentities(items, proof, next.removedItemIds, next.removedTurnIds);
      next.survivingTurnIds = capTurnProofIds(proof, priorityTurnIds, limit);
    }
  }
  if (next !== current) feedBranchRewinds.set(conversation, next);
  if (promoted.length) {
    for (const card of promoted) {
      recordFeedCausalHighWater(conversation, card);
      if (!liveOnlyFeedCardIds.get(conversation)?.has(card.id)) noteLoadedFeedCard(conversation, card);
    }
    received(promoted, undefined, false, false, false, "preserve");
  }
  if (promoted.length || retiredNow.length) {
    pruneLiveOnlyFeedCardIds(conversation, st.feeds[conversation] ?? []);
  }
  return next;
}

/** Backward-compatible name for the non-destructive reconciliation path (`reconcileFeedBranchRewind`). */
export const extendFeedBranchRewindTranscript = reconcileFeedBranchRewind;

/** Forget a conversation's stored branch-rewind filter and deferred buffer when a clear boundary supersedes prior
 *  rewrites or a conversation resets. */
export function clearFeedBranchRewind(conversation: string): void {
  feedBranchRewinds.delete(conversation);
  dropRewindWindowCache(conversation);
  clearDeferredRewindCards(conversation);
  pruneLiveOnlyFeedCardIds(conversation, st.feeds[conversation] ?? []);
}

/** Apply an authoritative branch rewind to one conversation's feed atomically, without an intermediate stale list.
 *  Cards classified defer move out of the active feed into the deferred buffer without becoming retired, so they can
 *  promote once their anchor loads. Returns the normalized rewind context for display-side filtering. */
export function applyFeedBranchRewind(conversation: string, rewind: FeedBranchRewind): FeedBranchRewind {
  const generation = causalGenerations.get(conversation) ?? 1;
  const loadedEpoch = causalLoadedEpoch.get(conversation) ?? 0;
  const highWater = causalHighWater.get(conversation);
  const beforeAnyClearFence = !clearFences.has(conversation);
  const baseGeneration = Math.max(generation, loadedEpoch);
  const nextGeneration = Math.max(baseGeneration + 1, highWater?.epoch ?? 0);
  dropRewindWindowCache(conversation);
  // Classify every in-memory card against the complete merged retraction evidence before bounding the retained
  // state; bounding flags any overflow so later stale pages fail closed instead of resurrecting retracted cards.
  let context = mergeBranchRewind(feedBranchRewinds.get(conversation), {
    ...rewind,
    rewriteEpoch: rewind.rewriteEpoch ?? baseGeneration,
  });
  settledFallbacks.delete(conversation);
  if (clearFences.has(conversation)) clearFenceProvisional.set(conversation, false);
  causalGenerations.set(conversation, nextGeneration);
  causalLoadedEpoch.delete(conversation);
  liveOnlyFeedCardIds.delete(conversation);
  const delta = nextGeneration - baseGeneration;
  if (delta > 0) {
    const bumps = branchRewriteBumps.get(conversation) ?? [];
    bumps.push({ delta, beforeAnyClearFence, visibleTranscriptMinSeq: rewind.visibleTranscriptMinSeq });
    branchRewriteBumps.set(conversation, bumps);
  }
  const current = st.feeds[conversation] ?? [];
  const existingDeferred = deferredRewindCards.get(conversation);
  const seen = new Set<string>();
  const kept: FeedItem[] = [];
  const deferred: FeedItem[] = [];
  const newlyRetired = new Set<string>();
  const consider = (card: FeedItem): void => {
    if (seen.has(card.id)) return;
    seen.add(card.id);
    const verdict = feedCardBranchRewindVerdict(card, context);
    if (verdict === "retire") {
      newlyRetired.add(card.id);
      return;
    }
    if (verdict === "defer") {
      deferred.push(card);
      return;
    }
    kept.push(card);
  };
  for (const card of current) consider(card);
  if (existingDeferred) for (const card of existingDeferred.values()) consider(card);
  const replacement = (rewind.replacementCards ?? []).filter((card) => card.conversation === conversation);
  const replacementIds = new Set(replacement.map((card) => card.id));
  const keptWithoutReplaced = kept.filter((card) => !replacementIds.has(card.id));
  const deferredWithoutReplaced = deferred.filter((card) => !replacementIds.has(card.id));
  replaceDeferredRewindCards(conversation, deferredWithoutReplaced);
  if (newlyRetired.size) {
    context = {
      ...context,
      retiredCardIds: new Set([...(context.retiredCardIds ?? []), ...newlyRetired]),
    };
  }
  const willTruncate = Boolean(
    context.removedItemIdsTruncated
    || context.removedTurnIdsTruncated
    || context.retiredCardIdsTruncated
    || (context.removedItemIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT
    || (context.removedTurnIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT
    || (context.retiredCardIds?.size ?? 0) > FEED_BRANCH_REWIND_ANCHOR_LIMIT
  );
  const priorityTurnIds = new Set<string>();
  collectCardTurnIds(keptWithoutReplaced, priorityTurnIds);
  collectCardTurnIds(deferredWithoutReplaced, priorityTurnIds);
  collectCardTurnIds(replacement, priorityTurnIds);
  if (willTruncate) {
    const proof = new Set<string>();
    for (const id of context.survivingTurnIds ?? []) {
      if (!context.removedItemIds?.has(id) && !context.removedTurnIds?.has(id)) proof.add(id);
    }
    if (context.visibleItemIds) {
      for (const id of context.visibleItemIds) {
        if (!context.removedItemIds?.has(id) && !context.removedTurnIds?.has(id)) proof.add(id);
      }
    }
    context = { ...context, survivingTurnIds: proof };
  }
  context = boundBranchRewind(context, FEED_BRANCH_REWIND_ANCHOR_LIMIT, priorityTurnIds);
  feedBranchRewinds.set(conversation, context);
  for (const card of keptWithoutReplaced) recordFeedCausalHighWater(conversation, card);
  for (const card of replacement) {
    recordFeedCausalHighWater(conversation, card);
    noteLoadedFeedCard(conversation, card);
  }
  const merged = mergeInto(keptWithoutReplaced, [...replacement]);
  if (replacement.length || merged.length !== current.length || merged.some((card, index) => card !== current[index])) {
    set({ feeds: { ...st.feeds, [conversation]: merged } });
  }
  return context;
}

function received(items: FeedItem[], plans?: Record<string, TaskPlan>, beforeClear = false, history = false, maintenance = false, source: FeedReceiveSource = "live") {
  items = items.filter((it) => {
    const visit = ephemeralSession(it.conversation);
    return !deletedConversationID(it.conversation) && visit !== null && (visit === undefined || source !== "live");
  });
  if (!beforeClear) finalizeProvisionalFeedClearFence(items);
  const feeds = { ...(beforeClear ? st.beforeClearFeeds : st.feeds) };
  let currentPlans = st.plans;
  // one merge per conversation: merging item by item re-sorted the whole feed once per item of a 500-item page
  const byConversation = new Map<string, Map<string, FeedItem>>();
  const prunedConversations = new Set<string>();
  for (const it of items) {
    const floor = feedClearFloor(it.conversation);
    if (!beforeClear) {
      const fence = clearFences.get(it.conversation);
      if (!feedCardSurvivesClearFence(it, fence, floor)) continue;
      const rewind = feedBranchRewinds.get(it.conversation);
      if (rewind) {
        const verdict = feedCardBranchRewindVerdict(it, rewind);
        if (verdict === "retire") {
          undeferRewindCard(it.conversation, it.id);
          prunedConversations.add(it.conversation);
          continue;
        }
        if (verdict === "defer") {
          const active = Boolean(byConversation.get(it.conversation)?.has(it.id))
            || Boolean(st.feeds[it.conversation]?.some((old) => old.id === it.id));
          noteFeedCardProvenance(it.conversation, it, source);
          if (!active && deferRewindCard(it.conversation, it)) prunedConversations.add(it.conversation);
          continue;
        }
        undeferRewindCard(it.conversation, it.id);
      }
      recordFeedCausalHighWater(it.conversation, it);
      noteFeedCardProvenance(it.conversation, it, source);
    } else if (floor !== undefined && !u7HasCausalFields(it) && ((timeNs(it.at) ?? 0n) <= floor) !== beforeClear) {
      continue;
    }
    if (it.kind === "plan") {
      const plan = itemPlan(it);
      const live = plan && currentPlans[plan.id];
      // A standalone feed update can recover a decision without the separate task_plan event.
      if (plan && (plan.state === "started" || plan.state === "dismissed") && (!live || (!history && (live.state === "open" || hasDeferredPlanTasks(live))))) {
        currentPlans = mergePlans(currentPlans, {
          [plan.id]: { ...plan, manager: live?.manager ?? draftOwners.get(it) ?? defaultManager() },
        });
      }
    }
    if (it.kind === "message") {
      const before = feeds[it.conversation]?.find((old) => old.id === it.id);
      const owner = draftOwners.get(it);
      if (before && owner) draftOwners.set(before, owner);
      if (!before || !sameValue(before.body, it.body)) rememberRevision(itemRevisions, feedKey(it), ++feedRevision);
    }
    const group = byConversation.get(it.conversation) ?? new Map<string, FeedItem>();
    group.set(it.id, it); // a later copy of an id wins, as merging one by one did
    byConversation.set(it.conversation, group);
  }
  for (const [c, group] of byConversation) {
    const activeFence = beforeClear ? undefined : clearFences.get(c);
    const previousAll = feeds[c] ?? [];
    // A newer causal generation observed in this batch aligns the fence upward; drop buffered rows from older
    // generations and same-batch rows that no longer pass the aligned fence.
    const previous = activeFence && activeFence.clearEpoch > 0
      ? previousAll.filter((item) => feedCardSurvivesAlignedFence(item, activeFence))
      : previousAll;
    const incoming = beforeClear
      ? [...group.values()]
      : [...group.values()].filter((item) => feedCardSurvivesAlignedFence(item, activeFence));
    if (previous.length !== previousAll.length && settledFallbacks.has(c)) {
      const keptIds = new Set(previous.map((item) => item.id));
      const settled = settledFallbacks.get(c);
      for (const item of previousAll) if (!keptIds.has(item.id)) settled?.delete(item.id);
    }
    if (!incoming.length && previous.length === previousAll.length) continue;
    const merged = mergeInto(previous, incoming);
    const charKey = `${beforeClear ? "before" : "after"}:${c}`;
    const previousById = new Map(previous.map((item) => [item.id, item]));
    let chars = previous.length === previousAll.length
      ? (feedChars.get(charKey) ?? previous.reduce((sum, item) => sum + feedItemChars(item), 0))
      : previous.reduce((sum, item) => sum + feedItemChars(item), 0);
    for (const item of incoming) {
      const old = previousById.get(item.id);
      if (old) chars -= feedItemChars(old);
      chars += feedItemChars(item);
    }
    const overBudget = merged.length > MAX_FEED_ITEMS || chars > MAX_FEED_CHARS;
    const mounted = feedMounts.has(c);
    const preserveMountedHistory = mounted && (history || feedReads.get(c)?.historyLoaded);
    if (!loading.has(c) && overBudget && !preserveMountedHistory && (!mounted || feedReads.get(c)?.older)) {
      const kept = capFeedItems(merged);
      feeds[c] = kept;
      if (kept.length < merged.length && !mounted) feedReads.delete(c); // the next mount starts a fresh history read
      chars = kept.reduce((sum, item) => sum + feedItemChars(item), 0);
    } else {
      feeds[c] = merged;
    }
    if (!beforeClear) {
      pruneLiveOnlyFeedCardIds(c, feeds[c] ?? []);
      prunedConversations.delete(c);
    }
    feedChars.set(charKey, Math.max(0, chars));
  }
  if (!beforeClear) {
    for (const c of prunedConversations) pruneLiveOnlyFeedCardIds(c, feeds[c] ?? []);
  }
  if (plans) {
    // HTTP pages also recover decisions from the index, including when plans=ref omits the embedded plan.
    const updates: Record<string, TaskPlan> = {};
    for (const [id, plan] of Object.entries(plans)) {
      const live = currentPlans[id];
      if (plan.state !== "open" || !live || live.state === "open") updates[id] = plan;
    }
    currentPlans = mergePlans(currentPlans, updates);
  }
  set({ ...(beforeClear ? { beforeClearFeeds: feeds } : { feeds }), plans: capPlans(currentPlans) });
  if (!maintenance && items.some((i) => i.kind === "task" || i.kind === "receipt")) todosPushed();
}

const loading = new Map<string, Promise<void>>();
/** Conversations asked for again while their read was out: that read's answer may predate what was asked for. */
const again = new Set<string>();
const todayAsked = new Map<string, string>();

/** The most items the hub answers at once (docs/protocol/protocol.md: oldest first, at most 500): a full page has more after it. */
const FEED_PAGE = 500;
/** Pages read in one legacy load at most. */
const FEED_PAGES = 40;
// Leave room for a busy opening transcript window while bounding the first timeline read below a legacy page of 500.
const FEED_TAIL = 200;
// The main transcript opens with two turns. The server carries this limit into its older cursor.
const MAIN_FEED_TAIL = 40;

export interface FeedPage {
  items: FeedItem[];
  next_cursor?: string;
  clear_floor_at?: string;
  /** Exclusive wire clear floor seq when a clear is active (`docs/protocol/protocol.md` "Direction conversation clearing"). */
  clear_floor_seq?: number;
  plans?: Record<string, TaskPlan>;
  pending_plan_ids?: string[];
  task_cards?: TaskCardMetadata[] | null;
  /** The conversation's tray (#25810); absent from a hub or manager without it. */
  tray?: ConversationTray | null;
  views?: Record<string, AssistantView>;
  view_actions?: Record<string, ViewAction>;
  view_blocks?: string[];
  older_cursor?: string;
  pending_items?: FeedItem[];
  pending_cursor?: string;
  watermark?: string;
  /** Each item's class and lock, when asked for with `timeline_meta=1`. */
  timeline_entries?: TimelineEntryMeta[];
}

/** Cards whose lock follows a live to-do or plan rather than their own body: the chat reads that state itself. */
const LIVE_STATE_FEED: ReadonlySet<FeedKind> = new Set(["plan", "task", "routed"]);
export const lockedByBody = (item: FeedItem) => !LIVE_STATE_FEED.has(item.kind);

/** Asks a manager that has them for the items' class and lock (docs/protocol/protocol.md, `timeline_meta`). */
export const feedMetaQuery = (manager: string | undefined) =>
  manager !== undefined && managerOf(currentRoster(), manager)?.assistant_timeline_v1 === true ? "&timeline_meta=1" : "";

const feedEndpoint = (conversation: string) => `/assistant/conversations/${enc(conversation)}/feed`;
function feedAccess(conversation: string, signal?: AbortSignal) {
  const epoch = feedGeneration(), scope = conversationDeletionScope();
  const visit = ephemeralSession(conversation);
  const bound = visit && signal ? AbortSignal.any([visit.signal, signal]) : signal ?? visit?.signal;
  return {
    request: visit?.request ?? api,
    manager: visit?.manager,
    signal: bound,
    current: () => !bound?.aborted && epoch === feedEpoch && scope === conversationDeletionScope() &&
      !deletedConversationID(conversation) && currentEphemeralSession(conversation, visit),
  };
}

/** A start point requested while another read is in flight, kept per conversation and merged with the next run:
 *  a verdict read for a card dated before the watermark (the Today briefing at local midnight) must keep that early
 *  bound even if the queued read's own start is newer. */
const earlierFeedSince = new Map<string, string>();
const queuedFeedManagers = new Map<string, Map<string, string | undefined>>();

function earliestFeedSince(...values: (string | undefined)[]): string | undefined {
  return values.filter((v): v is string => Boolean(v)).sort((a, b) => Date.parse(a) - Date.parse(b))[0];
}

/** A conversation's feed: its initial window or the changes since it was last read. A read asked for while one is out runs once more
 *  after it (a reconnect's hello during the first read on open was dropped, and what was pushed meanwhile stayed missing).
 *  `beforeAt` lowers the read's start for cards the caller already holds but that predate the watermark and still lack a
 *  verdict; it does not replace the watermark, and draining the wider window advances it as usual.
 *  `manager` routes the read explicitly to the card's owning manager (e.g. multi-manager 409 conflict recovery). */
export async function loadFeed(conversation: string, { main = false, beforeAt, manager, waitForInFlight = false }: {
  main?: boolean; beforeAt?: string; manager?: string; waitForInFlight?: boolean;
} = {}) {
  const access = feedAccess(conversation);
  if (!access.current()) return;
  const inFlight = loading.get(conversation);
  if (inFlight) {
    if (manager) {
      let queued = queuedFeedManagers.get(conversation);
      if (!queued) {
        queued = new Map();
        queuedFeedManagers.set(conversation, queued);
      }
      queued.set(manager, earliestFeedSince(queued.get(manager), beforeAt));
    } else {
      if (beforeAt) {
        const queued = earlierFeedSince.get(conversation);
        if (!queued || Date.parse(beforeAt) < Date.parse(queued)) earlierFeedSince.set(conversation, beforeAt);
      }
      again.add(conversation);
    }
    if (waitForInFlight) return inFlight;
    return;
  }
  const run = (async () => {
    let nextBeforeAt = beforeAt;
    let nextManager = manager;
    try {
      do {
        const floor = feedClearFloor(conversation);
        const queuedManagers = queuedFeedManagers.get(conversation);
        const firstQueued = nextManager === undefined && nextBeforeAt === undefined ? queuedManagers?.entries().next() : undefined;
        let early: string | undefined;
        let targetManager: string | undefined;
        if (queuedManagers && firstQueued && !firstQueued.done) {
          const [queuedManager, queuedBeforeAt] = firstQueued.value;
          queuedManagers.delete(queuedManager);
          if (queuedManagers.size === 0) queuedFeedManagers.delete(conversation);
          targetManager = queuedManager;
          early = queuedBeforeAt;
        } else {
          again.delete(conversation);
          early = earliestFeedSince(nextBeforeAt, earlierFeedSince.get(conversation));
          targetManager = nextManager;
          earlierFeedSince.delete(conversation);
          nextBeforeAt = undefined;
          nextManager = undefined;
        }
        try {
          await readFeedPages(conversation, access, { main, beforeAt: early, manager: targetManager });
        } catch {
          // A clear can invalidate an in-flight cursor. Only a newer boundary needs the queued refresh.
          if (floor === feedClearFloor(conversation)) break;
        }
      } while (access.current() && (again.has(conversation) || (queuedFeedManagers.get(conversation)?.size ?? 0) > 0));
    } finally {
      if (access.current()) {
        earlierFeedSince.delete(conversation);
        queuedFeedManagers.delete(conversation);
        again.delete(conversation);
        loading.delete(conversation);
        received(st.feeds[conversation] ?? [], undefined, false, false, true, "preserve");
      }
    }
  })();
  loading.set(conversation, run);
  return run;
}
export async function loadBeforeClearFeed(conversation: string, signal: AbortSignal) {
  await readFeedPages(conversation, feedAccess(conversation, signal), { beforeClear: true });
}

/** One bounded feed traversal. New hubs return a snapshot cursor; older hubs retain the timestamp fallback. */
async function readFeedPages(conversation: string, access: ReturnType<typeof feedAccess>, { beforeClear = false, main = false, beforeAt, manager }: {
  beforeClear?: boolean; main?: boolean; beforeAt?: string; manager?: string;
}) {
  if (!access.current()) return;
  let floor = feedClearFloor(conversation);
  if (!beforeClear && !feedReads.has(conversation)) {
    const rosterRead = initialRosterRead();
    if (rosterRead) await rosterRead;
    if (!access.current()) return;
    floor = feedClearFloor(conversation);
  }
  const endpoint = feedEndpoint(conversation);
  // Capture an authoritative owner, when known, for the whole traversal. An unknown conversation can still be
  // routed by the hub itself; never stamp a guessed default onto cards arriving before their session metadata.
  const { assistant, sessions } = getState();
  const session = Object.values(sessions).flat().find((s) => s.session_id === conversation);
  const explicitOwner = manager || undefined;
  const cachedTail = beforeClear ? undefined : feedReads.get(conversation);
  const tail = cachedTail && (!explicitOwner || cachedTail.manager === explicitOwner) ? cachedTail : undefined;
  const owner = explicitOwner ?? tail?.manager ?? access.manager ?? conversationManager(conversation) ?? session?.manager ?? managerHeaderFor(endpoint);
  if (!beforeClear && !beforeAt && cachedTail === undefined) {
    const roster = currentRoster();
    const onAssistantPage = assistant?.main === conversation || assistant?.conversations?.some((c) => c.session_id === conversation);
    const tailManager = owner ?? (onAssistantPage ? assistant?.manager ?? roster?.default : undefined)
      ?? (roster?.managers.length === 1 ? roster.managers[0].id : undefined);
    const tailSize = main || assistant?.main === conversation ? MAIN_FEED_TAIL : FEED_TAIL;
    if (tailManager && managerOf(roster, tailManager)?.feed_tail === true && await readFeedTail(conversation, tailManager, tailSize, access)) return;
  }
  const headers = explicitOwner
    ? stampedHeaders(explicitOwner)
    : tail
      ? stampedHeaders(tail.manager)
      : itemHeaders(owner);
  // A verdict read for an older card starts before its own timestamp even when the watermark is newer.
  let last = beforeClear
    ? undefined
    : earliestFeedSince(tail?.watermark ?? st.feeds[conversation]?.at(-1)?.at, beforeAt);
  let cursor: string | undefined;
  let watermark = tail?.watermark;
  for (let n = 0; tail || n < FEED_PAGES; n++) {
    const readingAt = feedRevision;
    const query = cursor ? `?cursor=${enc(cursor)}&snapshot=0` : `?paginate=1${last ? `&since=${enc(last)}` : ""}`;
    const res = await access.request<FeedPage>(endpoint + query + (beforeClear ? "&before_clear=1" : "") + feedMetaQuery(owner), { headers, signal: access.signal });
    if (!access.current()) return;
    if (res.clear_floor_at || res.clear_floor_seq !== undefined) {
      setFeedClearBoundary(conversation, { at: res.clear_floor_at, seq: res.clear_floor_seq });
    }
    const currentFloor = feedClearFloor(conversation);
    if (currentFloor !== undefined && timeNs(res.clear_floor_at) !== currentFloor) return;
    if (cursor && floor !== currentFloor) return;
    if (tail && floor !== currentFloor) {
      await readFeedPages(conversation, access, { main, beforeAt, manager: explicitOwner });
      return;
    }
    floor = currentFloor;
    if (!beforeClear && !beforeAt && cachedTail === undefined) feedReads.set(conversation, null);
    applyFeedPage(conversation, res, readingAt, owner, { beforeClear });
    const nextWatermark = timeNs(res.watermark);
    if (tail && nextWatermark !== null && nextWatermark >= (timeNs(watermark) ?? 0n)) watermark = res.watermark;
    const items = res.items ?? [];
    if (typeof res.next_cursor === "string") {
      if (!res.next_cursor || (!tail && !items.length)) break;
      if (res.next_cursor === cursor) return;
      cursor = res.next_cursor;
      continue;
    }
    const newest = items.at(-1)?.at;
    // Compatibility: a hub without cursors advances by its last original timestamp.
    if (items.length < FEED_PAGE || !newest || (last && Date.parse(newest) <= Date.parse(last))) break;
    last = newest;
  }
  // Advance only after draining the window. Managers that omit a new watermark leave the last server boundary in place.
  if (tail && watermark) tail.watermark = watermark;
}

function applyFeedPage(conversation: string, res: FeedPage, readingAt: number, owner: string | undefined,
  { beforeClear = false, history = false, confirmLoaded = [] }: {
    beforeClear?: boolean;
    history?: boolean;
    confirmLoaded?: readonly FeedItem[];
  } = {}) {
  if (res.clear_floor_at || res.clear_floor_seq !== undefined) {
    setFeedClearBoundary(conversation, { at: res.clear_floor_at, seq: res.clear_floor_seq });
  }
  if (!beforeClear && !st.feeds[conversation]) set({ feeds: { ...st.feeds, [conversation]: [] } });
  const manager = owner ?? defaultManager();
  const plans: Record<string, TaskPlan> = {};
  for (const [id, plan] of Object.entries(res.plans ?? {})) {
    if (deletedConversationID(plan.conversation)) continue;
    noteConversation(plan.conversation, manager);
    if ((planRevisions.get(id) ?? 0) <= readingAt) plans[id] = { ...plan, manager };
  }
  // Pending IDs are authoritative only after all pending pages have been collected.
  if (!beforeClear && !history && Array.isArray(res.pending_plan_ids)) {
    const current = new Set(res.pending_plan_ids);
    const plans = { ...st.plans };
    for (const [id, plan] of Object.entries(plans)) {
      if (plan.manager === manager && (plan.state === "open" || hasDeferredPlanTasks(plan)) && !current.has(id) && (planRevisions.get(id) ?? 0) <= readingAt) delete plans[id];
    }
    set({ plans });
  }
  const timeline = new Map<string, TimelineEntryMeta>((res.timeline_entries ?? []).map((entry) => [entry.anchor.item_id ?? "", entry]));
  const pageItems = (res.items ?? []).map((it) => timeline.has(it.id) ? { ...it, timeline: timeline.get(it.id) } : it);
  const items = pageItems.filter((it) => (itemRevisions.get(feedKey(it)) ?? 0) <= readingAt);
  if (history && items.length) {
    const tail = feedReads.get(conversation);
    if (tail) tail.historyLoaded = true;
  }
  if (owner) for (const it of items) draftOwners.set(it, owner);
  received(items, res.plans && plans, beforeClear, history, false, beforeClear ? "preserve" : "loaded");
  if (!beforeClear) {
    for (const it of pageItems) {
      if ((itemRevisions.get(feedKey(it)) ?? 0) <= readingAt) continue;
      confirmLoadedFeedCard(conversation, it);
    }
    for (const it of confirmLoaded) confirmLoadedFeedCard(conversation, it);
  }
  if (res.task_cards?.length) {
    const cards = st.taskCards[conversation] ?? [];
    set({ taskCards: { ...st.taskCards, [conversation]: upsertTaskCards(cards, res.task_cards) } });
  }
  if (res.views || res.view_actions || res.view_blocks) applySnapshot(conversation, res);
  if (res.tray && !beforeClear && !history) keepTray(conversation, res.tray);
}

/** Keeps a conversation's tray unless the one kept is newer. */
function keepTray(conversation: string, tray: ConversationTray) {
  if (deletedConversationID(conversation) || !newerTray(st.trays[conversation], tray)) return;
  set({ trays: { ...st.trays, [conversation]: tray } });
}

async function readFeedTail(conversation: string, manager: string, tailSize: number, access: ReturnType<typeof feedAccess>): Promise<boolean> {
  const readingAt = feedRevision;
  const endpoint = feedEndpoint(conversation);
  const headers = stampedHeaders(manager);
  const options = { headers, signal: access.signal };
  const first = await access.request<FeedPage>(`${endpoint}?tail=${tailSize}&plans=ref${feedMetaQuery(manager)}`, options);
  if (!access.current()) return true;
  if (!first.watermark) return false; // the manager may have rolled back since the roster was read
  if (first.clear_floor_at || first.clear_floor_seq !== undefined) {
    setFeedClearBoundary(conversation, { at: first.clear_floor_at, seq: first.clear_floor_seq });
  }
  const floor = timeNs(first.clear_floor_at);
  if (floor !== (feedClearFloor(conversation) ?? null)) return true;

  const tailItems = [...(first.items ?? []), ...(first.pending_items ?? [])];
  const plans = { ...first.plans };
  const taskCards = [...(first.task_cards ?? [])];
  const timeline = [...(first.timeline_entries ?? [])];
  const pendingIDs = new Set(first.pending_plan_ids);
  const seen = new Set<string>();
  let hasPendingIDs = Array.isArray(first.pending_plan_ids);
  for (let cursor = first.pending_cursor; cursor;) {
    if (seen.has(cursor)) throw new Error("Pending feed cursor did not advance");
    seen.add(cursor);
    const page = await access.request<FeedPage>(`${endpoint}?pending_cursor=${enc(cursor)}&plans=ref${feedMetaQuery(manager)}`, options);
    if (!access.current()) return true;
    if (page.clear_floor_at || page.clear_floor_seq !== undefined) {
      setFeedClearBoundary(conversation, { at: page.clear_floor_at, seq: page.clear_floor_seq });
    }
    if (floor !== timeNs(page.clear_floor_at) || floor !== (feedClearFloor(conversation) ?? null)) return true;
    tailItems.push(...(page.pending_items ?? []));
    Object.assign(plans, page.plans);
    taskCards.push(...(page.task_cards ?? []));
    timeline.push(...(page.timeline_entries ?? []));
    if (page.pending_plan_ids) {
      hasPendingIDs = true;
      for (const id of page.pending_plan_ids) pendingIDs.add(id);
    }
    cursor = page.pending_cursor;
  }
  const oldest = first.items?.[0]?.at;
  feedReads.set(conversation, { manager, watermark: first.watermark, older: first.older_cursor, oldest: oldest ? Date.parse(oldest) : undefined });
  applyFeedPage(conversation, { ...first, items: tailItems, plans, task_cards: taskCards, timeline_entries: timeline, pending_plan_ids: hasPendingIDs ? [...pendingIDs] : undefined }, readingAt, manager);
  return true;
}

/** Fill the timeline back to the transcript's oldest loaded time. Multiple readers share the same cursor. */
export function loadEarlierFeed(conversation: string, through: number): Promise<void> | undefined {
  const access = feedAccess(conversation);
  if (!access.current()) return;
  const floor = feedClearFloor(conversation);
  const tail = feedReads.get(conversation);
  if (!tail?.older || (floor !== undefined && through < Number(floor / 1_000_000n))) return;
  if (tail.earlier) {
    tail.earlier.through = Math.min(tail.earlier.through, through);
    return tail.earlier.done;
  }
  if (tail.oldest !== undefined && tail.oldest < through) return;
  const earlier = { through, done: Promise.resolve() };
  tail.earlier = earlier;
  earlier.done = import("./feed-history").then(({ readEarlierFeed }) => readEarlierFeed(conversation, feedEndpoint(conversation), tail, earlier, {
    floor,
    current: () => access.current() && feedReads.get(conversation) === tail,
    request: access.request,
    signal: access.signal,
    revision: () => feedRevision,
    apply: (page, readingAt, heldItems) => applyFeedPage(conversation, page, readingAt, tail.manager, { history: true, confirmLoaded: heldItems }),
    refresh: (clearFloor) => {
      if (clearFloor) setFeedClearFloor(conversation, clearFloor);
      void loadFeed(conversation);
    },
  })).catch(() => {}).finally(() => { tail.earlier = undefined; });
  return earlier.done;
}

export function useEarlierFeed(conversation: string | undefined, oldest: number | undefined, deferOnMainStartup = false) {
  const tail = useFeed(() => conversation ? feedReads.get(conversation) : undefined);
  useEffect(() => {
    if (!tail?.older || !conversation || oldest === undefined) return;
    if (deferOnMainStartup && isMainFirstScreenPending()) {
      // Wait before claiming the shared cursor so a reader can still start it right away.
      let cancelled = false;
      void afterFirstMessages().then(() => {
        if (!cancelled && feedReads.get(conversation) === tail) void loadEarlierFeed(conversation, oldest);
      });
      return () => { cancelled = true; };
    }
    void loadEarlierFeed(conversation, oldest);
  }, [tail, conversation, oldest, deferOnMainStartup]);
}

/** The main conversation's "Today" card, once a day (the hub makes it on the first ask). */
export async function loadToday(conversation: string) {
  if (ephemeralSession(conversation) !== undefined) return;
  const epoch = feedEpoch, day = new Date().toLocaleDateString("sv"), ticket = `${day}:${epoch}`;
  if (todayAsked.get(conversation) === ticket) return;
  todayAsked.set(conversation, ticket);
  try {
    const res = await api<{ item: FeedItem }>(`/assistant/conversations/${enc(conversation)}/today`, { method: "POST" });
    if (epoch === feedEpoch && res.item) received([res.item]);
  } catch {
    if (todayAsked.get(conversation) === ticket) todayAsked.delete(conversation);
  }
}

// Shared socket events have no visit identity. A live visit can use them as
// an invalidation, then read the actual content through its own request.
function refreshEphemeralFeed(conversation: string): boolean {
  const visit = ephemeralSession(conversation);
  if (visit) void loadFeed(conversation);
  return visit !== undefined;
}
for (const event of ["assistant_view", "assistant_view_action", "assistant_view_block"]) {
  onHubEvent(event, (m) => { if (typeof m.conversation === "string") refreshEphemeralFeed(m.conversation); });
}
onHubEvent("assistant_tray", (m) => {
  if (typeof m.conversation === "string" && !refreshEphemeralFeed(m.conversation) && m.tray && typeof m.tray === "object") keepTray(m.conversation, m.tray as ConversationTray);
});
onHubEvent("assistant_feed", (m) => {
  const it = m.item as FeedItem | undefined;
  if (it && !refreshEphemeralFeed(it.conversation)) {
    draftOwners.set(it, typeof m.manager === "string" ? m.manager : BUILTIN_MANAGER);
    received([it]);
  }
});
const reconnectFeeds = new Map<string, number>();
let reconnectReaders = 0;

async function refreshReconnectFeeds() {
  reconnectReaders++;
  const epoch = feedGeneration();
  try {
    for (const [conversation, scope] of reconnectFeeds) {
      reconnectFeeds.delete(conversation);
      if (epoch === feedEpoch && scope === conversationDeletionScope()) await loadFeed(conversation);
    }
  } finally {
    reconnectReaders--;
  }
}

// A connection that did not resume missed events: the conversations open here read their feed (and cards) again.
onHubEvent("hello", (m) => {
  if (isResumed(m)) return;
  for (const conversation of Object.keys(st.feeds)) reconnectFeeds.set(conversation, conversationDeletionScope());
  while (reconnectReaders < 4 && reconnectFeeds.size) void refreshReconnectFeeds();
});
onHubEvent("task_plan", (m) => {
  const p = m.plan as TaskPlan | undefined;
  if (p && !refreshEphemeralFeed(p.conversation) && !deletedConversationID(p.conversation)) {
    const live = st.plans[p.id];
    if (p.state === "open" && live && live.state !== "open") return;
    noteConversation(p.conversation, typeof m.manager === "string" ? m.manager : BUILTIN_MANAGER);
    recordPlanDecision(p, typeof m.manager === "string" ? m.manager : BUILTIN_MANAGER);
  }
});

// ── actions ──

/** The fields of a plan's task "Edit" lets the user change before it starts (iOS PlanEditSheet), ultracode included (#12). */
export type PlanTaskEdit = Pick<PlanTask, "title" | "machine" | "cwd" | "model" | "permission" | "prompt" | "workspace" | "role_pipeline"> & { ultracode: boolean };

/**
 * The header naming the manager of conversation, for what its feed offers (a plan, a briefing's question): the routes
 * name no conversation, so the hub would take them to the default manager (docs/protocol/protocol.md "Per-manager
 * routing"), whichever assistant the conversation is (another made current, or another's conversation opened here).
 * The manager a page noted for it, else the one the hub's sessions list has it under, else the one its address named; none for the default's.
 */
export function conversationHeaders(conversation: string): Record<string, string> | undefined {
  const noted = conversationManager(conversation);
  if (noted) return itemHeaders(noted);
  for (const list of Object.values(getState().sessions)) {
    const s = list.find((x) => x.session_id === conversation);
    if (s) return itemHeaders(s.manager);
  }
  const routed = routedConversationManager(conversation);
  return routed ? itemHeaders(routed) : undefined;
}

export type { AskAnswer } from "./accept-brief";
export const acceptBrief: typeof import("./accept-brief").acceptBrief = (...args) =>
  import("./accept-brief").then((m) => m.acceptBrief(...args));

/**
 * Why a task's agent did not start: the todo's own word (#1077), else — from a hub before it, which left the todo open
 * — its plan's, while it has no agent. Undefined while it may still start.
 */
export function startFailure(todo: Todo, plans: Record<string, TaskPlan>): string | undefined {
  if (todo.start_error) return failedToStart(todo) ? todo.start_error : undefined;
  if (isClosedForHistory(todo) || todo.agents?.length || !todo.plan_id) return undefined;
  return plans[todo.plan_id]?.tasks.find((t) => t.todo_id === todo.id)?.error || undefined;
}

/**
 * Whether an Agent is being started for a to-do with none up yet (#7552).
 * A to-do nobody dispatched (`todo_create`, a leader's piece, one made by hand) is not starting: it is "Not started".
 */
export function startInFlight(todo: Todo, plans: Record<string, TaskPlan>): boolean {
  if (todo.done_at || todo.start_error || startFailure(todo, plans)) return false;
  if (todo.view) return todo.view.reason === "starting";
  if (todo.phase !== undefined) {
    if (todo.phase !== "working") return false;
    if (todo.working) return todo.working.reason === "starting";
  }
  const agents = todo.agents ?? [];
  if (agents.some((a) => !a.released_at)) return false;
  if (!agents.length && todo.plan_id) return true;
  return Object.values(plans).some((p) => {
    if (p.state === "dismissed" || !p.tasks.some((t) => t.todo_id === todo.id && !t.error)) return false;
    if (!agents.length) return true;
    // A legacy takeover keeps released links. Only a later dispatch can be starting again.
    if (p.state !== "started" || p.id === todo.plan_id) return false;
    const createdAt = timeNs(p.created_at);
    return createdAt !== null && agents.every((a) => {
      const linkedAt = timeNs(a.linked_at);
      return linkedAt !== null && linkedAt < createdAt;
    });
  });
}

export function routeTodoId(route: FeedState["routes"][string] | undefined): string | undefined {
  return typeof route === "string" ? route : route?.todoId;
}

export function clearTaskRoutes(todoId: string) {
  const routes = { ...st.routes };
  for (const [conversation, route] of Object.entries(routes)) if (routeTodoId(route) === todoId) delete routes[conversation];
  set({ routes });
}

export function setRoute(conversation: string, todoId: string | null, askedAt?: string) {
  const routes = { ...st.routes };
  if (todoId) routes[conversation] = askedAt ? { todoId, askedAt } : todoId;
  else delete routes[conversation];
  set({ routes });
}

/** Keep the lazy module so a warmed reply starts its request in the Send handler (#33046). */
let feedActions: typeof import("./feed-actions") | undefined;
let feedActionsLoad: Promise<typeof import("./feed-actions")> | undefined;

/** Load the route while the owner can compose a reply. Send can retry a failed preload. */
export function preloadRoutedAnswer() {
  if (!feedActionsLoad) {
    feedActionsLoad = import("./feed-actions");
    void feedActionsLoad.then(
      (actions) => { feedActions = actions; },
      () => { feedActionsLoad = undefined; },
    );
  }
  return feedActionsLoad;
}

/** Sends text straight to a task. */
export async function sendRouted(conversation: string, text: string, decision?: { todoId: string; askedAt: string; manager?: string; verification?: boolean; images?: TodoAskAnswerImage[]; signal?: AbortSignal }): Promise<boolean> {
  return (await sendRoutedAnswer(conversation, text, decision)) !== undefined;
}

export function sendRoutedAnswer(conversation: string, text: string, decision?: { todoId: string; askedAt: string; manager?: string; verification?: boolean; images?: TodoAskAnswerImage[]; signal?: AbortSignal }): Promise<string | undefined> {
  const owner = credentialOwner(), token = getToken();
  const route = decision ?? st.routes[conversation];
  const todoId = routeTodoId(route);
  if (!todoId) return Promise.resolve(undefined);
  const { todos, todosLoaded } = getState();
  if (!decision && todosLoaded && !todos.some((todo) => todo.id === todoId)) {
    setRoute(conversation, null);
    return Promise.resolve(undefined);
  }
  if (feedActions) return feedActions.sendRoutedAnswer(conversation, text, decision, route, owner, token);
  return preloadRoutedAnswer().then((m) => m.sendRoutedAnswer(conversation, text, decision, route, owner, token));
}

export function feedItemManager(card: FeedItem): string | undefined {
  return draftOwners.get(currentCard(card))
    ?? draftOwners.get(card)
    ?? conversationManager(card.conversation)
    ?? Object.values(getState().sessions).flat().find((s) => s.session_id === card.conversation)?.manager
    ?? routedConversationManager(card.conversation);
}

export function draftManager(card: FeedItem, fallback?: string): string {
  return feedItemManager(card) ?? fallback ?? defaultManager();
}

export function draftHeaders(card: FeedItem, fallback?: string): Record<string, string> {
  // Include the default explicitly: otherwise api() inserts a later assistant selection.
  return { [MANAGER_HEADER]: draftManager(card, fallback) };
}

export function markDraftSent(card: FeedItem, text: string) {
  const latest = currentCard(card);
  if (!cardSent(latest)) received([{ ...latest, body: { ...latest.body, sent_at: new Date().toISOString(), sent: text } }]);
}

export function applyDraftReceipt(card: FeedItem, beforeBody: FeedItem["body"], item: FeedItem, owner: string) {
  if (!sameValue(currentCard(card).body, beforeBody)) return;
  draftOwners.set(item, owner);
  received([item]);
}

export function later(itemId: string, deferred = true) {
  set({ later: { ...st.later, [itemId]: deferred } });
}

// ── the conversation's lines ──

export interface QuickResult {
  kind: "reminder" | "event";
  callId: string;
  title: string;
  when?: string;
  place?: string;
}

export type AutoSectionKind = "auto" | "reference" | "summary" | "none";

export type DisplayLine =
  | { kind: "chat"; id: string; line: ChatLine }
  | { kind: "feed"; id: string; item: FeedItem }
  | { kind: "quick"; id: string; result: QuickResult }
  | { kind: "day"; id: string; date: Date }
  | { kind: "auto_section"; id: string; divider: ReactElement; sectionKind?: AutoSectionKind };

/** The timestamp used to place feed cards before a chat line. */
function inputTimestamp(line: ChatLine): string | undefined {
  if (line.kind === "supervision") return line.lines.map(inputTimestamp).find((at) => at !== undefined);
  if (line.kind === "background_fold") return line.item.ts ?? undefined;
  if (line.kind !== "segment" || !line.seg.user?.ts) return undefined;
  return line.seg.user.ts;
}

/** When the user sent the line's message (feed items go before the first message sent after them). */
function inputTime(line: ChatLine): number | undefined {
  const at = inputTimestamp(line);
  if (at === undefined) return undefined;
  return Date.parse(at) || undefined;
}

/** Full-precision ordering key. `timeNs` understands the hub's RFC3339 timestamps; Date.parse remains the fallback for
 *  other date spellings. Millisecond rounding otherwise puts a card and a round that share a millisecond on the wrong
 *  side of each other (#37330). Invalid or non-positive times are Unknown, never Epoch 0. */
function timeKey(at?: string | null): bigint | undefined {
  if (!at) return undefined;
  const key = u7TimeKey({ at });
  if (key.bucket === 0) return key.valueNs;
  const ms = Date.parse(at);
  return Number.isNaN(ms) || ms <= 0 ? undefined : BigInt(ms) * 1_000_000n;
}

/** When a line happened, for the day lines. */
function lineTime(l: DisplayLine): number | undefined {
  switch (l.kind) {
    case "feed":
      return Date.parse(l.item.at);
    case "chat": {
      const c = l.line;
      if (c.kind === "supervision") return inputTime(c);
      if (c.kind === "background_fold") return Date.parse(c.item.ts ?? c.item.fold?.until ?? "") || undefined;
      if (c.kind === "segment") return Date.parse(c.seg.user?.ts ?? c.seg.start ?? "") || undefined;
      if (c.kind === "notice" || c.kind === "apiError" || c.kind === "compact") return Date.parse(c.item.ts ?? "") || undefined;
      return undefined;
    }
    default:
      return undefined;
  }
}

/** A reminder or an event the assistant added on the phone, from its tool call. */
export function quickResult(use: Item, result?: Item): QuickResult | undefined {
  if (!result || result.is_error || !result.text) return undefined;
  const short = readPersonaToolCall(use).name?.split("__").at(-1);
  const kind = short === "phone_reminders_create" ? "reminder" : short === "phone_calendar_create_event" ? "event" : undefined;
  if (!kind) return undefined;
  try {
    const o = JSON.parse(stripToolResultTimestampHeaders(result.text)) as Record<string, unknown>;
    if (typeof o.id !== "string" || !o.id) return undefined;
    const when = kind === "reminder" ? o.due : o.start;
    const place = kind === "reminder" ? o.list : o.calendar;
    return { kind, callId: use.id, title: String(o.title ?? ""), when: typeof when === "string" ? when : undefined, place: typeof place === "string" ? place : undefined };
  } catch {
    return undefined;
  }
}

/** When the oldest loaded transcript item happened (displayLines `from`); undefined when none says. */
export function loadedFrom(items: Item[]): number | undefined {
  for (const it of items) {
    const at = Date.parse(it.ts ?? "");
    if (!Number.isNaN(at)) return at;
  }
  return undefined;
}

export interface DisplayLinesOptions {
  /** Transcript items backing the lines, used for U7 causal anchor resolution and item causal sequences. */
  items?: readonly Item[];
  /** Conversation scope for persisted settled fallback state; when absent, derived from the feed items. */
  conversation?: string;
  /** True when the transcript is settled (not live); enables the deterministic settled fallback for held cards. */
  settled?: boolean;
  /** True when the transcript ended in an error; enables the settled fallback even with older pages remaining. */
  error?: boolean;
  /** True while older transcript history can still arrive; missing-anchor cards stay held for that page. */
  hasMore?: boolean;
  /** Inclusive transcript-space effective causal sequence clear floor (wire clear_floor_seq + 1); 0 means none. */
  clearFloor?: number;
  /** Local equivalent of the persisted feed clear fence (`clear_epoch` / `clear_before_seq`) for feed rows.
   *  Omitted: looked up for the conversation; null: explicitly disabled (before-clear history). */
  feedClearFence?: FeedClearFence | null;
  /** Clear floor timestamp in nanoseconds for legacy feed rows, from the wire `clear_floor_at`.
   *  Omitted: looked up for the conversation; null: explicitly disabled. */
  feedClearFloorAtNs?: bigint | null;
  /** Explicit U7 causal capability hint; otherwise inferred from assistant feed causal fields. */
  causalFields?: boolean;
  /** Authoritative branch rewind retirements and replacements applied before projection. */
  branchRewind?: FeedBranchRewind;
}

interface CausalLineEntry {
  line: ChatLine;
  entry: U7ProjectedEntry;
}

function chatLineItems(line: ChatLine): Item[] {
  switch (line.kind) {
    case "supervision":
      return line.lines.flatMap(chatLineItems);
    case "background_fold":
      return [line.item];
    case "segment": {
      const collected: Item[] = [];
      for (const raw of line.seg.user?.rawInput ?? []) collected.push(raw);
      const user = line.seg.user;
      if (user && !collected.some((item) => item.id === user.id)) {
        collected.push({ id: user.id, seq: 0, ts: user.ts, role: "user", kind: "text" });
      }
      for (const step of line.seg.steps) {
        if (step.kind === "tool") {
          collected.push(step.use);
          if (step.result) collected.push(step.result);
        } else {
          collected.push(step.item);
        }
      }
      if (line.seg.answer) collected.push(line.seg.answer);
      return collected;
    }
    case "notice":
    case "compact":
    case "apiError":
      return [line.item];
    case "recaps":
      return [...line.items];
  }
}

function chatLineHasUser(line: ChatLine): boolean {
  if (line.kind === "supervision") return line.lines.some(chatLineHasUser);
  return line.kind === "segment" && Boolean(line.seg.user);
}

function chatLineTimestamp(line: ChatLine): string | undefined {
  const input = inputTimestamp(line);
  if (input !== undefined) return input;
  switch (line.kind) {
    case "segment":
      return line.seg.answer?.ts ?? line.seg.start;
    case "notice":
    case "compact":
    case "apiError":
      return line.item.ts;
    case "recaps":
      return line.items[0]?.ts;
    default:
      return undefined;
  }
}

/** A row that only ends the exchange above it: a recap, a compaction, an interruption, a refusal, an error, or a late
 *  picture of its work. */
function endsExchange(line: ChatLine): boolean {
  if (line.kind === "segment") return !line.live && !line.seg.user && chatLineItems(line).every(isLateRecord);
  return line.kind === "notice" || line.kind === "recaps" || line.kind === "compact" || line.kind === "apiError";
}

/** The exchange of each item (exchangeOpenings). Without the transcript, the lines' own items stand for it. */
function openingsOf(lines: readonly ChatLine[], items: readonly Item[] | undefined, complete: boolean): Map<string, ExchangeOpening> {
  return exchangeOpenings(items ? [...items] : lines.flatMap(chatLineItems), complete);
}

/** The time each row's exchange began, for the rows that open one: a card from before it stays above it. */
function exchangeBounds(lines: readonly (ChatLine | undefined)[], openings: ReadonlyMap<string, ExchangeOpening>): (bigint | undefined)[] {
  let current: ExchangeOpening | undefined;
  return lines.map((line) => {
    if (!line) return undefined;
    // A result is drawn under its call, also one that woke the agent for a later exchange.
    const opening = chatLineItems(line).map((item) => (item.kind === "tool_result" ? undefined : openings.get(item.id)))
      .findLast((found) => found !== undefined);
    const at = inputTimestamp(line) ?? (opening === current ? undefined : opening?.at);
    current = opening ?? current;
    return timeKey(at);
  });
}

function buildCausalLineEntries(lines: readonly ChatLine[], rawItems?: readonly Item[]): CausalLineEntry[] {
  const rawById = new Map((rawItems ?? []).map((item) => [item.id, item]));
  const entries: CausalLineEntry[] = [];
  let turn = 0;
  for (const line of lines) {
    const hasUser = chatLineHasUser(line);
    if (hasUser) turn++;
    const anchors: Record<string, number> = {};
    let effective = Number.POSITIVE_INFINITY;
    for (const item of chatLineItems(line)) {
      const raw = rawById.get(item.id) ?? item;
      const itemSeq = u7WebItemCausalSeq(raw);
      const seq = itemSeq > 0 ? itemSeq : (turn > 0 ? turn : 1);
      anchors[item.id] = seq;
      if (seq < effective) effective = seq;
    }
    const causalSeq = Number.isFinite(effective) ? effective : (turn > 0 ? turn : 1);
    entries.push({
      line,
      entry: {
        id: line.id,
        role: hasUser ? "user" : "assistant",
        turn: turn > 0 ? turn : 1,
        causal_seq: causalSeq,
        anchors,
        at: chatLineTimestamp(line),
      },
    });
  }
  return entries;
}

function feedCardEntry(card: FeedItem): U7ProjectedCard {
  return {
    id: card.id,
    kind: card.kind,
    after_item_id: card.after_item_id,
    causal_seq: card.causal_seq,
    causal_epoch: card.causal_epoch,
    turn_id: card.turn_id,
    at: card.at,
  };
}

function feedCardAnchorId(card: FeedItem): string | null {
  return typeof card.after_item_id === "string" && card.after_item_id.length > 0 ? card.after_item_id : null;
}

function weaveChronologicalFeedRows(rows: DisplayLine[], cards: readonly FeedItem[], openings: ReadonlyMap<string, ExchangeOpening>): DisplayLine[] {
  if (!cards.length) return rows;
  const bounds = exchangeBounds(rows.map((row) => (row.kind === "chat" ? row.line : undefined)), openings);
  const sorted = [...cards].sort(compareFeedTime);
  // Bound chronological interleaving against anchored/settled feed rows by the next exchange's start so a
  // clock-skewed anchored row never pulls an unanchored card ahead of a later turn.
  const nextChatAt: (bigint | undefined)[] = new Array(rows.length);
  let upcoming: bigint | undefined;
  for (let index = rows.length - 1; index >= 0; index--) {
    upcoming = bounds[index] ?? upcoming;
    nextChatAt[index] = upcoming;
  }
  const merged: DisplayLine[] = [];
  let next = 0;
  for (let index = 0; index < rows.length; index++) {
    const row = rows[index]!;
    if (row.kind === "chat") {
      const at = bounds[index];
      if (at !== undefined) {
        const previous = rows[index - 1];
        const tiesBeforeFold = row.line.kind === "background_fold"
          && previous?.kind === "chat" && previous.line.kind === "background_fold";
        while (next < sorted.length) {
          const ns = feedTimeNs(sorted[next]!);
          if (!ns || !(ns < at || (tiesBeforeFold && ns === at))) break;
          merged.push({ kind: "feed", id: "feed-" + sorted[next]!.id, item: sorted[next]! });
          next++;
        }
      }
    } else if (row.kind === "feed") {
      const upperBound = nextChatAt[index];
      while (next < sorted.length) {
        const ns = feedTimeNs(sorted[next]!);
        if (!ns) break;
        if (upperBound !== undefined && !(ns < upperBound)) break;
        if (compareFeedTime(sorted[next]!, row.item) >= 0) break;
        merged.push({ kind: "feed", id: "feed-" + sorted[next]!.id, item: sorted[next]! });
        next++;
      }
    }
    merged.push(row);
  }
  for (; next < sorted.length; next++) merged.push({ kind: "feed", id: "feed-" + sorted[next]!.id, item: sorted[next]! });
  return merged;
}

function appendQuickResults(targetRows: DisplayLine[], line: ChatLine): void {
  if (line.kind !== "segment") return;
  for (const step of line.seg.steps) {
    if (step.kind !== "tool") continue;
    const result = quickResult(step.use, step.result);
    if (result) targetRows.push({ kind: "quick", id: "quick-" + result.callId, result });
  }
}

function legacyDisplayLines(lines: ChatLine[], feed: readonly FeedItem[], items: readonly Item[] | undefined, complete: boolean): DisplayLine[] {
  const bounds = feed.length ? exchangeBounds(lines, openingsOf(lines, items, complete)) : [];
  const orderedFeed = [...feed].sort(compareFeedTime);
  const result: DisplayLine[] = [];
  let next = 0;
  for (let lineIndex = 0; lineIndex < lines.length; lineIndex++) {
    const line = lines[lineIndex]!;
    const at = bounds[lineIndex];
    if (at !== undefined) {
      // Two adjacent background rounds can share a timestamp after compression. A card at that instant belongs
      // between them rather than after the second one; strict ordering is kept for every other line kind.
      const tiesBeforeFold = line.kind === "background_fold" && lines[lineIndex - 1]?.kind === "background_fold";
      while (next < orderedFeed.length) {
        const ns = feedTimeNs(orderedFeed[next]!);
        if (!ns || !(ns < at || (tiesBeforeFold && ns === at))) break;
        result.push({ kind: "feed", id: "feed-" + orderedFeed[next]!.id, item: orderedFeed[next]! });
        next++;
      }
    }
    result.push({ kind: "chat", id: line.id, line });
    appendQuickResults(result, line);
  }
  for (; next < orderedFeed.length; next++) result.push({ kind: "feed", id: "feed-" + orderedFeed[next]!.id, item: orderedFeed[next]! });
  return result;
}

function causalDisplayLines(
  lines: ChatLine[],
  anchoredCards: readonly FeedItem[],
  unanchoredCards: readonly FeedItem[],
  from: number | undefined,
  options: DisplayLinesOptions | undefined,
): DisplayLine[] {
  const lineEntries = buildCausalLineEntries(lines, options?.items);
  const lineById = new Map(lineEntries.map((entry) => [entry.entry.id, entry.line]));
  const clearFloor = options?.clearFloor ?? 0;
  const visibleLineEntries = lineEntries.filter((entry) => u7EffectiveCausalSeq(entry.entry) >= clearFloor);
  const allAnchorIndex = u7BuildAnchorIndex(lineEntries.map((entry) => entry.entry));
  const anchorIndex = u7BuildAnchorIndex(visibleLineEntries.map((entry) => entry.entry));
  const scope = options?.conversation
    ?? anchoredCards.find((card) => typeof card.conversation === "string" && card.conversation.length > 0)?.conversation
    ?? unanchoredCards.find((card) => typeof card.conversation === "string" && card.conversation.length > 0)?.conversation
    ?? "";
  const fence = options?.feedClearFence === null
    ? undefined
    : options?.feedClearFence ?? (scope ? feedClearFence(scope) : undefined);
  const floorAtNs = options?.feedClearFloorAtNs !== undefined
    ? options.feedClearFloorAtNs
    : (scope ? feedClearFloorAtNs(scope) : undefined);
  const activeAnchored = anchoredCards.filter((card) => {
    if (!feedCardSurvivesClearFence(card, fence, floorAtNs)) return false;
    const anchorId = feedCardAnchorId(card)!;
    const anchorTarget = allAnchorIndex.get(anchorId);
    if (anchorTarget !== undefined) return clearFloor <= 0 || anchorTarget.causalSeq >= clearFloor;
    // Missing-anchor feed rows use the feed clear fence, never the transcript clear_floor_seq coordinate.
    return true;
  });
  // Cards without an explicit after_item_id (including hub-stamped task, plan, view, routed and notice cards carrying
  // causal_seq/causal_epoch) keep their chronological placement bounded by the loaded history window `from`, while
  // still honoring the feed clear fence and branch-rewind retirement (#44369, #42523). They are never held during
  // active turns and never persisted into settledFallbacks.
  const beforeWindow = (card: FeedItem) => from !== undefined && Date.parse(card.at) < from;
  const activeUnanchored = unanchoredCards.filter((card) =>
    feedCardSurvivesClearFence(card, fence, floorAtNs) && !beforeWindow(card),
  );
  const cards = activeAnchored.map(feedCardEntry);
  const cardById = new Map(activeAnchored.map((card) => [card.id, card]));
  const activeAnchoredIds = new Set(activeAnchored.map((card) => card.id));
  const replacementIds = new Set((options?.branchRewind?.replacementCards ?? []).map((card) => card.id));
  const priorSettled = settledFallbacks.get(scope);
  const resolved = new Set<string>();
  const settled = new Set<string>();
  const settleMissingAnchor = Boolean(options?.error || (options?.settled && !options?.hasMore));
  for (const card of activeAnchored) {
    const anchorId = feedCardAnchorId(card)!;
    const persisted = Boolean(priorSettled?.has(card.id) && !replacementIds.has(card.id));
    if (anchorIndex.has(anchorId)) {
      resolved.add(card.id);
      continue;
    }
    // The page with its anchor can still load. A failed turn at the end is no reason to draw it there (#47742).
    if (options?.hasMore && beforeWindow(card)) continue;
    if (persisted) settled.add(card.id);
    else if (!allAnchorIndex.has(anchorId) && settleMissingAnchor) settled.add(card.id);
  }
  // Persist each missing-anchor card's settled fallback state across later turns, scoped by conversation. Resolved,
  // clipped, fenced, retired, unanchored or replaced cards drop any old state; a replacement card starts fresh.
  const presentAnchored = new Set(anchoredCards.map((card) => card.id));
  const nextSettled = new Set([...(priorSettled ?? [])].filter((id) => !options?.branchRewind || presentAnchored.has(id)));
  for (const id of replacementIds) nextSettled.delete(id);
  for (const id of options?.branchRewind?.retiredCardIds ?? []) nextSettled.delete(id);
  for (const card of unanchoredCards) nextSettled.delete(card.id);
  for (const card of anchoredCards) {
    if (!activeAnchoredIds.has(card.id) || resolved.has(card.id)) nextSettled.delete(card.id);
  }
  for (const id of settled) nextSettled.add(id);
  if (nextSettled.size) settledFallbacks.set(scope, nextSettled);
  else settledFallbacks.delete(scope);
  const projected = u7ProjectEntries({
    hubCausal: true,
    transcript: lineEntries.map((entry) => entry.entry),
    cards,
    clearFloor,
    resolved,
    settled,
  });
  const openings = openingsOf(lines, options?.items, from === undefined && !options?.hasMore);
  const shown = projected.order.flatMap((id) => lineById.get(id) ?? []);
  const starts = exchangeBounds(shown, openings);
  const opens = new Set(shown.filter((_, index) => starts[index] !== undefined));
  const result: DisplayLine[] = [];
  for (const id of projected.order) {
    const line = lineById.get(id);
    if (line !== undefined) {
      // The anchored cards are at the end of their exchange, after the rows that end it.
      let at = result.length;
      if (endsExchange(line) && !opens.has(line)) while (result[at - 1]?.kind === "feed") at--;
      result.splice(at, 0, { kind: "chat", id: line.id, line });
      appendQuickResults(result, line);
      continue;
    }
    const card = cardById.get(id);
    if (card !== undefined) result.push({ kind: "feed", id: "feed-" + card.id, item: card });
  }
  return weaveChronologicalFeedRows(result, activeUnanchored, openings);
}

/** The chat's lines with the feed among them (each item at the end of the exchange it happened in), each exchange's
 *  quick results after it, and a day line over the first line of each day. `from`: while older transcript pages are
 *  not loaded yet, the time of the oldest loaded item. Older feed items wait for the transcript page that covers them.
 *  With U7 causal fields active, cards with an explicit `after_item_id` resolve against their transcript anchor (or
 *  wait while that anchor is outside the loaded window), while unanchored cards without `after_item_id` keep their
 *  chronological placement bounded by `from` while still honoring the feed clear fence and branch-rewind retirement;
 *  older hubs keep the wall-clock merge without fabricated anchors. */
export function displayLines(lines: ChatLine[], all: FeedItem[], from?: number, options?: DisplayLinesOptions): DisplayLine[] {
  // the hand-offs the task cards take in are drawn there, not among the lines (#1542); how a task goes on is its row (#8237)
  const rewind = options?.branchRewind;
  const baseDrawn = drawnFeed(shownFeed(all));
  const keptDrawn = rewind ? baseDrawn.filter((card) => !feedCardRetiredByBranchRewind(card, rewind)) : baseDrawn;
  const drawn = rewind?.replacementCards?.length ? mergeInto(keptDrawn, [...rewind.replacementCards]) : keptDrawn;
  const causalActive = options?.causalFields ?? drawn.some((item) => u7HasCausalFields(item));
  if (!causalActive) {
    const feed = drawn.filter((item) => from === undefined || !(Date.parse(item.at) < from));
    return withDays(legacyDisplayLines(lines, feed, options?.items, from === undefined && !options?.hasMore));
  }
  const anchoredCards = drawn.filter((item) => feedCardAnchorId(item) !== null);
  const unanchoredCards = drawn.filter((item) => feedCardAnchorId(item) === null);
  return withDays(causalDisplayLines(lines, anchoredCards, unanchoredCards, from, options));
}

/** The local day of a time, as a day line takes it (`withDays`). */
export function startOfDay(t: number): Date {
  const d = new Date(t);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate());
}

/** A day line over the first line of each later day. The lines keep their order, which is not always the order of their
 *  times (an exchange's feed items, a clock that was behind): a line from a day already passed gets no line of its own,
 *  so the days only go forward and each day line (`day-<date>`) is there once. */
export function withDays(lines: DisplayLine[], now = Date.now()): DisplayLine[] {
  const out: DisplayLine[] = [];
  let last = "";
  for (const l of lines) {
    const t = lineTime(l);
    // a day line only forward (a line from a clock that was behind is not a day back, nor the same day twice), and none
    // from a line dated after now (a clock ahead would take every day after it with it)
    if (t !== undefined && !Number.isNaN(t) && t <= now + 60_000) {
      const d = new Date(t);
      // YYYY-MM-DD: compares as a string
      const day = d.toLocaleDateString("sv");
      if (day > last) {
        out.push({ kind: "day", id: "day-" + day, date: new Date(d.getFullYear(), d.getMonth(), d.getDate()) });
        last = day;
      }
    }
    out.push(l);
  }
  return out;
}

/** "Today · Tue, Nov 3", "Yesterday · …", or the date. */
export function dayLabel(date: Date, now = new Date()): string {
  const day = formatDate(date, { month: "long", day: "numeric", weekday: "short" });
  const same = (a: Date, b: Date) => a.toDateString() === b.toDateString();
  if (same(date, now)) return t("lib-feed.today", { day });
  const y = new Date(now);
  y.setDate(now.getDate() - 1);
  if (same(date, y)) return t("lib-feed.yesterday", { day });
  if (date.getFullYear() !== now.getFullYear()) return formatDate(date, { year: "numeric", month: "long", day: "numeric", weekday: "short" });
  return day;
}

export function isToday(iso: string, now = new Date()): boolean {
  return new Date(iso).toDateString() === now.toDateString();
}

function clearConversationFeed(sid: string) {
  const feeds = { ...st.feeds }, taskCards = { ...st.taskCards }, routes = { ...st.routes }, trays = { ...st.trays };
  const beforeClearFeeds = { ...st.beforeClearFeeds };
  delete feeds[sid]; delete taskCards[sid]; delete routes[sid]; delete trays[sid];
  delete beforeClearFeeds[sid]; clearFloors.delete(sid); clearFloorSeqs.delete(sid);
  clearFences.delete(sid); clearFenceProvisional.delete(sid); causalHighWater.delete(sid); causalGenerations.delete(sid);
  causalLoadedEpoch.delete(sid); liveOnlyFeedCardIds.delete(sid);
  feedBranchRewinds.delete(sid); rewindWindowCaches.delete(sid); deferredRewindCards.delete(sid); branchRewriteBumps.delete(sid); settledFallbacks.delete(sid); clearBoundaries.delete(sid);
  feedReads.delete(sid);
  loading.delete(sid); again.delete(sid); earlierFeedSince.delete(sid); queuedFeedManagers.delete(sid);
  todayAsked.delete(sid); reconnectFeeds.delete(sid);
  feedChars.delete(`after:${sid}`); feedChars.delete(`before:${sid}`);
  for (const key of itemRevisions.keys()) if (key.startsWith(`${sid}/`)) itemRevisions.delete(key);
  const plans = Object.fromEntries(Object.entries(st.plans).filter(([id, plan]) => {
    if (plan.conversation === sid) { planRevisions.delete(id); return false; }
    return true;
  }));
  set({ feeds, beforeClearFeeds, taskCards, trays, routes, plans });
  for (const listener of [...clearFloorSeqListeners]) listener();
}
onConversationDeleted((_mid, sid) => clearConversationFeed(sid));
onEphemeralSessionChange(clearConversationFeed);

function resetFeedState() {
  st = emptyFeedState();
  for (const memory of [feedReads, clearFloors, clearFloorSeqs, clearFences, clearFenceProvisional, causalHighWater, causalGenerations, causalLoadedEpoch, liveOnlyFeedCardIds, feedBranchRewinds, rewindWindowCaches, deferredRewindCards, branchRewriteBumps, settledFallbacks, clearBoundaries, feedChars, itemRevisions, planRevisions, loading, again, earlierFeedSince, queuedFeedManagers, todayAsked, reconnectFeeds]) memory.clear();
  feedMounts = new MountReferences();
  draftOwners = new WeakMap();
  feedEpoch++;
  feedRevision = 0;
  clearScope = conversationDeletionScope();
  listeners.forEach((listener) => listener());
  for (const listener of [...clearFloorSeqListeners]) listener();
}

onCredentialChange(resetFeedState);
