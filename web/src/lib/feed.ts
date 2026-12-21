import type { TodoCardLink } from "./card-links-wire";
import { conversationDeletionScope, deletedConversationID, onConversationDeleted } from "./conversation-deleted";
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
import type { PlanTaskPrerequisite, Todo, TodoAsk } from "./todos";
export type { PlanTaskPrerequisite };
import { BUILTIN_MANAGER, conversationManager, defaultManager, itemHeaders, MANAGER_HEADER, managerHeaderFor, noteConversation, routedConversationManager, stampedHeaders } from "./manager-choice";
import { currentRoster, initialRosterRead, managerOf } from "./managers";
import { readPersonaToolCall } from "./persona-tool-call";
import { stripToolResultTimestampHeaders, type ChatLine } from "./turns";
import { sameValue } from "./stable-lines";
import type { Item } from "./types";
import { upsertTaskCards, type TaskCardMetadata } from "./task-cards";
import { newerTray } from "./conversation-tray";
import type { ConversationTray } from "./conversation-tray-wire";
import { timeNs } from "./times";
import { MountReferences } from "./mount-references";

export type TaskWorkspace = "new" | "none" | { existing: string } | { new: { branch?: string } };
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
  reason: PlanTaskDispatchReason;
  quota_note?: string;
  args?: Record<string, string | number | boolean>;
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
    legacy_launcher?: string;
    preset?: string;
    requested_preset?: string;
    preset_display_name?: string;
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
  body?: Record<string, unknown>;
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

/** How one thing that did not go through ended, in the brief and on the "Today" card: did not start, run failed, skipped. */
export function failedKey(x: BriefFailed): string {
  if (x.kind === "routine") return x.skipped ? "assistant-brief.failed_skipped_how" : "assistant-brief.failed_run_how";
  return "assistant-brief.failed_task_how";
}

/** "did not start — rpc: connection closed": how it ended, and why when the hub said. When it ended is the row's own
 *  time column (the Today card's and a brief's failed rows, S16). */
export function failedLine(x: BriefFailed): string {
  const how = t(failedKey(x));
  const why = x.why?.trim();
  return why ? `${how} — ${why}` : how;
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

/** The settings page a recommended mechanism is turned on at, for those that have one in this app: Session triage, the
 *  standing authorizations and the remembered kinds of task are on the assistant's own page; a lower tier for the
 *  background supervisor (#5805) is its purpose's page of Model settings. */
export function briefSetupPage(id: string): string | undefined {
  if (id === "supervisor_tier") return "/settings?tab=models&purpose=assistant.supervise";
  return ["triage_decide", "triage_auto_continue", "triage_wake", "standing_authorizations", "task_trust"].includes(id) ? "/settings?tab=persona" : undefined;
}

/** A string field of an item's body. */
export function field(it: FeedItem, key: string): string | undefined {
  const v = it.body?.[key];
  return typeof v === "string" ? v : undefined;
}

/** `notice`: a line the hub wrote in the user's language (#4305), e.g. a routine running again once the computer and
 *  model are ready; undefined when it has no words. */
export function feedNotice(it: FeedItem): string | undefined {
  if (it.kind !== "notice") return undefined;
  return field(it, "text")?.trim() || undefined;
}

/** `routed`: Persona wrote it to the task's agent (agent_send with a task, agent_interrupt's then, a rework; #1542), so
 *  it is drawn folded as Persona's (`SentLine`), never as the user's bubble. What the user sent has no `from`. */
export function sentByPersona(it: FeedItem): boolean {
  return it.kind === "routed" && it.body?.from === "assistant";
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
// A live item or Today's card can arrive before the first HTTP snapshot. Null marks a legacy snapshot.
const feedReads = new Map<string, FeedTail | null>();
const clearFloors = new Map<string, bigint>();
const clearFloorListeners = new Set<(conversation: string, floorAt: number) => void>();
let clearScope = conversationDeletionScope();
function feedClearFloor(conversation: string) {
  if (clearScope !== conversationDeletionScope()) {
    clearFloors.clear();
    feedReads.clear();
    clearScope = conversationDeletionScope();
  }
  return clearFloors.get(conversation);
}

/** The authoritative clear boundary of a conversation in epoch milliseconds, or undefined when none is known. */
export function feedClearFloorAt(conversation: string): number | undefined {
  const floor = feedClearFloor(conversation);
  return floor === undefined ? undefined : Number(floor / 1_000_000n);
}

/** Called when a conversation's authoritative clear floor advances (from a feed page or a local clear). */
export function onFeedClearFloor(listener: (conversation: string, floorAt: number) => void): () => void {
  clearFloorListeners.add(listener);
  return () => { clearFloorListeners.delete(listener); };
}

/** Reset the default and expanded cursors and snapshots when a newer clear boundary becomes known. */
export function setFeedClearFloor(conversation: string, at: string) {
  const next = timeNs(at);
  const previous = feedClearFloor(conversation);
  if (next === null || previous !== undefined && next <= previous) return;
  clearFloors.set(conversation, next);
  feedReads.delete(conversation);
  clearConversationCardSnapshot(conversation);
  const beforeClearFeeds = { ...st.beforeClearFeeds };
  const taskCards = { ...st.taskCards };
  delete beforeClearFeeds[conversation];
  delete taskCards[conversation];
  const after = (st.feeds[conversation] ?? []).filter((item) => (timeNs(item.at) ?? 0n) > next);
  feedChars.set(`after:${conversation}`, after.reduce((sum, item) => sum + feedItemChars(item), 0));
  set({ feeds: { ...st.feeds, [conversation]: after }, beforeClearFeeds, taskCards });
  for (const listener of [...clearFloorListeners]) listener(conversation, Number(next / 1_000_000n));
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
    if (feedMounts === mounts && !mounts.has(conversation)) received(st.feeds[conversation] ?? [], undefined, false, false, true);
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

/** Puts items into a conversation's feed, oldest first, without repeats; one it has whose body changed (a message
 *  card sent) takes the new body. */
export function mergeInto(list: FeedItem[], items: FeedItem[]): FeedItem[] {
  const have = new Map(list.map((i) => [i.id, i]));
  const changed = new Map(items.filter((i) => have.has(i.id) && !sameValue(i.body, have.get(i.id)!.body)).map((i) => [i.id, i]));
  const fresh = items.filter((i) => !have.has(i.id));
  if (!fresh.length && !changed.size) return list;
  const kept = changed.size ? list.map((i) => changed.get(i.id) ?? i) : list;
  if (!fresh.length) return kept;
  return [...kept, ...fresh].sort((a, b) => (a.at === b.at ? a.id.localeCompare(b.id) : Date.parse(a.at) - Date.parse(b.at)));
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

export function receiveFeedItems(items: FeedItem[]) {
  received(items);
}

function received(items: FeedItem[], plans?: Record<string, TaskPlan>, beforeClear = false, history = false, maintenance = false) {
  items = items.filter((it) => !deletedConversationID(it.conversation));
  const feeds = { ...(beforeClear ? st.beforeClearFeeds : st.feeds) };
  let currentPlans = st.plans;
  // one merge per conversation: merging item by item re-sorted the whole feed once per item of a 500-item page
  const byConversation = new Map<string, Map<string, FeedItem>>();
  for (const it of items) {
    const floor = feedClearFloor(it.conversation);
    if (floor !== undefined && ((timeNs(it.at) ?? 0n) <= floor) !== beforeClear) continue;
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
    const previous = feeds[c] ?? [];
    const merged = mergeInto(previous, [...group.values()]);
    const charKey = `${beforeClear ? "before" : "after"}:${c}`;
    const previousById = new Map(previous.map((item) => [item.id, item]));
    let chars = feedChars.get(charKey) ?? previous.reduce((sum, item) => sum + feedItemChars(item), 0);
    for (const item of group.values()) {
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
    feedChars.set(charKey, Math.max(0, chars));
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

const loading = new Set<string>();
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
}

const feedEndpoint = (conversation: string) => `/assistant/conversations/${enc(conversation)}/feed`;
const canApplyFeed = (conversation: string, scope: number, epoch: number) => epoch === feedEpoch && scope === conversationDeletionScope() && !deletedConversationID(conversation);

/** A conversation's feed: its initial window or the changes since it was last read. A read asked for while one is out runs once more
 *  after it (a reconnect's hello during the first read on open was dropped, and what was pushed meanwhile stayed missing). */
export async function loadFeed(conversation: string, { main = false } = {}) {
  if (deletedConversationID(conversation)) return;
  const epoch = feedGeneration();
  if (loading.has(conversation)) {
    again.add(conversation);
    return;
  }
  loading.add(conversation);
  try {
    do {
      again.delete(conversation);
      const floor = feedClearFloor(conversation);
      try {
        await readFeedPages(conversation, { main });
      } catch {
        // A clear can invalidate an in-flight cursor. Only a newer boundary needs the queued refresh.
        if (floor === feedClearFloor(conversation)) break;
      }
    } while (epoch === feedEpoch && again.has(conversation));
  } finally {
    if (epoch === feedEpoch) {
      again.delete(conversation);
      loading.delete(conversation);
      received(st.feeds[conversation] ?? [], undefined, false, false, true);
    }
  }
}

/** One bounded feed traversal. New hubs return a snapshot cursor; older hubs retain the timestamp fallback. */
export async function loadBeforeClearFeed(conversation: string, signal: AbortSignal) {
  await readFeedPages(conversation, { beforeClear: true, signal });
}

async function readFeedPages(conversation: string, { beforeClear = false, signal, main = false }: {
  beforeClear?: boolean; signal?: AbortSignal; main?: boolean;
} = {}) {
  const scope = conversationDeletionScope(), epoch = feedGeneration();
  let floor = feedClearFloor(conversation);
  if (!beforeClear && !feedReads.has(conversation)) {
    const rosterRead = initialRosterRead();
    if (rosterRead) await rosterRead;
    if (!canApplyFeed(conversation, scope, epoch)) return;
    floor = feedClearFloor(conversation);
  }
  const endpoint = feedEndpoint(conversation);
  // Capture an authoritative owner, when known, for the whole traversal. An unknown conversation can still be
  // routed by the hub itself; never stamp a guessed default onto cards arriving before their session metadata.
  const { assistant, sessions } = getState();
  const session = Object.values(sessions).flat().find((s) => s.session_id === conversation);
  const owner = conversationManager(conversation) ?? session?.manager ?? managerHeaderFor(endpoint);
  const tail = beforeClear ? undefined : feedReads.get(conversation);
  if (!beforeClear && tail === undefined) {
    const roster = currentRoster();
    const onAssistantPage = assistant?.main === conversation || assistant?.conversations?.some((c) => c.session_id === conversation);
    const manager = owner ?? (onAssistantPage ? assistant?.manager ?? roster?.default : undefined)
      ?? (roster?.managers.length === 1 ? roster.managers[0].id : undefined);
    const tailSize = main || assistant?.main === conversation ? MAIN_FEED_TAIL : FEED_TAIL;
    if (manager && managerOf(roster, manager)?.feed_tail === true && await readFeedTail(conversation, manager, tailSize, epoch)) return;
  }
  const headers = tail ? stampedHeaders(tail.manager) : itemHeaders(owner);
  let last = beforeClear ? undefined : tail?.watermark ?? st.feeds[conversation]?.at(-1)?.at;
  let cursor: string | undefined;
  let watermark = tail?.watermark;
  for (let n = 0; tail || n < FEED_PAGES; n++) {
    const readingAt = feedRevision;
    const query = cursor ? `?cursor=${enc(cursor)}&snapshot=0` : `?paginate=1${last ? `&since=${enc(last)}` : ""}`;
    const res = await api<FeedPage>(endpoint + query + (beforeClear ? "&before_clear=1" : ""), { headers, signal });
    if (signal?.aborted || !canApplyFeed(conversation, scope, epoch)) return;
    if (res.clear_floor_at) setFeedClearFloor(conversation, res.clear_floor_at);
    const currentFloor = feedClearFloor(conversation);
    if (currentFloor !== undefined && timeNs(res.clear_floor_at) !== currentFloor) return;
    if (cursor && floor !== currentFloor) return;
    if (tail && floor !== currentFloor) {
      await readFeedPages(conversation, { main });
      return;
    }
    floor = currentFloor;
    if (!beforeClear && !tail) feedReads.set(conversation, null);
    applyFeedPage(conversation, res, readingAt, tail?.manager ?? owner, { beforeClear });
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
  { beforeClear = false, history = false } = {}) {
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
  const items = (res.items ?? []).filter((it) => (itemRevisions.get(feedKey(it)) ?? 0) <= readingAt);
  if (history && items.length) {
    const tail = feedReads.get(conversation);
    if (tail) tail.historyLoaded = true;
  }
  if (owner) for (const it of items) draftOwners.set(it, owner);
  received(items, res.plans && plans, beforeClear, history);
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

async function readFeedTail(conversation: string, manager: string, tailSize: number, epoch: number): Promise<boolean> {
  const scope = conversationDeletionScope();
  const readingAt = feedRevision;
  const endpoint = feedEndpoint(conversation);
  const headers = stampedHeaders(manager);
  const first = await api<FeedPage>(`${endpoint}?tail=${tailSize}&plans=ref`, { headers });
  if (!canApplyFeed(conversation, scope, epoch)) return true;
  if (!first.watermark) return false; // the manager may have rolled back since the roster was read
  if (first.clear_floor_at) setFeedClearFloor(conversation, first.clear_floor_at);
  const floor = timeNs(first.clear_floor_at);
  if (floor !== (feedClearFloor(conversation) ?? null)) return true;

  const items = [...(first.items ?? []), ...(first.pending_items ?? [])];
  const plans = { ...first.plans };
  const taskCards = [...(first.task_cards ?? [])];
  const pendingIDs = new Set(first.pending_plan_ids);
  const seen = new Set<string>();
  let hasPendingIDs = Array.isArray(first.pending_plan_ids);
  for (let cursor = first.pending_cursor; cursor;) {
    if (seen.has(cursor)) throw new Error("Pending feed cursor did not advance");
    seen.add(cursor);
    const page = await api<FeedPage>(`${endpoint}?pending_cursor=${enc(cursor)}&plans=ref`, { headers });
    if (!canApplyFeed(conversation, scope, epoch)) return true;
    if (page.clear_floor_at) setFeedClearFloor(conversation, page.clear_floor_at);
    if (floor !== timeNs(page.clear_floor_at) || floor !== (feedClearFloor(conversation) ?? null)) return true;
    items.push(...(page.pending_items ?? []));
    Object.assign(plans, page.plans);
    taskCards.push(...(page.task_cards ?? []));
    if (page.pending_plan_ids) {
      hasPendingIDs = true;
      for (const id of page.pending_plan_ids) pendingIDs.add(id);
    }
    cursor = page.pending_cursor;
  }
  const oldest = first.items?.[0]?.at;
  feedReads.set(conversation, { manager, watermark: first.watermark, older: first.older_cursor, oldest: oldest ? Date.parse(oldest) : undefined });
  applyFeedPage(conversation, { ...first, items, plans, task_cards: taskCards, pending_plan_ids: hasPendingIDs ? [...pendingIDs] : undefined }, readingAt, manager);
  return true;
}

/** Fill the timeline back to the transcript's oldest loaded time. Multiple readers share the same cursor. */
export function loadEarlierFeed(conversation: string, through: number): Promise<void> | undefined {
  const scope = conversationDeletionScope(), epoch = feedGeneration();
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
    current: () => canApplyFeed(conversation, scope, epoch) && feedReads.get(conversation) === tail,
    revision: () => feedRevision,
    apply: (page, readingAt) => applyFeedPage(conversation, page, readingAt, tail.manager, { history: true }),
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

onHubEvent("assistant_tray", (m) => {
  if (typeof m.conversation === "string" && m.tray && typeof m.tray === "object") keepTray(m.conversation, m.tray as ConversationTray);
});
onHubEvent("assistant_feed", (m) => {
  const it = m.item as FeedItem | undefined;
  if (it) {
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
  if (p && !deletedConversationID(p.conversation)) {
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
  if (todo.start_error) return todo.start_error;
  if ((todo.agents ?? []).length > 0 || !todo.plan_id) return undefined;
  return plans[todo.plan_id]?.tasks.find((t) => t.todo_id === todo.id)?.error || undefined;
}

/**
 * Whether an Agent is being started for a to-do with none up yet (#7552): a plan made it (`plan_id`), or a plan that is
 * not dismissed holds it as a task (a to-do a plan takes over keeps no `plan_id`), and that start has not failed.
 * A to-do nobody dispatched (`todo_create`, a leader's piece, one made by hand) is not starting: it is "Not started".
 */
export function startInFlight(todo: Todo, plans: Record<string, TaskPlan>): boolean {
  if (todo.done_at || startFailure(todo, plans)) return false;
  if (todo.plan_id) return true;
  return Object.values(plans).some((p) => p.state !== "dismissed" && p.tasks.some((t) => t.todo_id === todo.id && !t.error));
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
export async function sendRouted(conversation: string, text: string, decision?: { todoId: string; askedAt: string; manager?: string; verification?: boolean }): Promise<boolean> {
  return (await sendRoutedAnswer(conversation, text, decision)) !== undefined;
}

export function sendRoutedAnswer(conversation: string, text: string, decision?: { todoId: string; askedAt: string; manager?: string; verification?: boolean }): Promise<string | undefined> {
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
 *  side of each other (#37330). */
function timeKey(at?: string | null): bigint | undefined {
  if (!at) return undefined;
  const ns = timeNs(at);
  if (ns !== null) return ns;
  const ms = Date.parse(at);
  return Number.isNaN(ms) ? undefined : BigInt(ms) * 1_000_000n;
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

/** The chat's lines with the feed among them (each item at the end of the exchange it happened in), each exchange's
 *  quick results after it, and a day line over the first line of each day. `from`: while older transcript pages are
 *  not loaded yet, the time of the oldest loaded item. Older feed items wait for the transcript page that covers them. */
export function displayLines(lines: ChatLine[], all: FeedItem[], from?: number): DisplayLine[] {
  // the hand-offs the task cards take in are drawn there, not among the lines (#1542); how a task goes on is its row (#8237)
  const feed = drawnFeed(shownFeed(all)).filter((it) => from === undefined || !(Date.parse(it.at) < from));
  const feedTimes = feed.map((it) => timeKey(it.at));
  const out: DisplayLine[] = [];
  let next = 0;
  for (let lineIndex = 0; lineIndex < lines.length; lineIndex++) {
    const line = lines[lineIndex]!;
    const at = timeKey(inputTimestamp(line));
    if (at !== undefined) {
      // Two adjacent background rounds can share a timestamp after compression. A card at that instant belongs
      // between them rather than after the second one; strict ordering is kept for every other line kind.
      const tiesBeforeFold = line.kind === "background_fold" && lines[lineIndex - 1]?.kind === "background_fold";
      while (next < feed.length) {
        const feedAt = feedTimes[next];
        if (feedAt === undefined || !(feedAt < at || (tiesBeforeFold && feedAt === at))) break;
        out.push({ kind: "feed", id: "feed-" + feed[next].id, item: feed[next] });
        next++;
      }
    }
    out.push({ kind: "chat", id: line.id, line });
    if (line.kind === "segment") {
      for (const step of line.seg.steps) {
        if (step.kind !== "tool") continue;
        const q = quickResult(step.use, step.result);
        if (q) out.push({ kind: "quick", id: "quick-" + q.callId, result: q });
      }
    }
  }
  for (; next < feed.length; next++) out.push({ kind: "feed", id: "feed-" + feed[next].id, item: feed[next] });
  return withDays(out);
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

onConversationDeleted((_mid, sid) => {
  const feeds = { ...st.feeds }, taskCards = { ...st.taskCards }, routes = { ...st.routes }, trays = { ...st.trays };
  const beforeClearFeeds = { ...st.beforeClearFeeds };
  delete feeds[sid]; delete taskCards[sid]; delete routes[sid]; delete trays[sid];
  delete beforeClearFeeds[sid]; clearFloors.delete(sid);
  feedReads.delete(sid);
  again.delete(sid); todayAsked.delete(sid);
  feedChars.delete(`after:${sid}`); feedChars.delete(`before:${sid}`);
  for (const key of itemRevisions.keys()) if (key.startsWith(`${sid}/`)) itemRevisions.delete(key);
  const plans = Object.fromEntries(Object.entries(st.plans).filter(([id, plan]) => {
    if (plan.conversation === sid) { planRevisions.delete(id); return false; }
    return true;
  }));
  set({ feeds, beforeClearFeeds, taskCards, trays, routes, plans });
});

function resetFeedState() {
  st = emptyFeedState();
  for (const memory of [feedReads, clearFloors, feedChars, itemRevisions, planRevisions, loading, again, todayAsked, reconnectFeeds]) memory.clear();
  feedMounts = new MountReferences();
  draftOwners = new WeakMap();
  feedEpoch++;
  feedRevision = 0;
  clearScope = conversationDeletionScope();
  listeners.forEach((listener) => listener());
}

onCredentialChange(resetFeedState);
