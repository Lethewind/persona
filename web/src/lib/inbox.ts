// The unified inbox (docs/assistant/inbox.md): the hub's items (Feishu chats, mail threads, Feishu documents, Moments (company feed) posts, and
// the connectors' threads: GitHub, Telegram…, drawn from their generic `connector` block),
// kept in one module-level list so the sidebar's badge and the page share it. Pulled on first use, again on `inbox`
// pushes and on (re)connect. Marking done applies at once and is sent in the background; a failure puts it back.
//
// The pure parts (filters, sections, labels, the "Hand to AI" message) are plain functions so the tests can run them
// without a DOM.
//
// What only the Inbox page and the cards acting on an item use (marking done, Done's history, refreshing, hand-offs,
// suggestions, routed items) is in lib/inbox-more.ts, which loads with them rather than with every first screen.

import { defaultManager, itemHeaders, otherManager, sameManager } from "./manager-choice";
import { scoped, useScope } from "./current-assistant";
import { currentRoster, initialRosterRead, useRoster } from "./managers";
import { t } from "../i18n";
import { useEffect, useRef, useSyncExternalStore } from "react";
import { api, ApiError, enc, errorText } from "./api";
import type { AgentMutes } from "./agent-groups";
import { agentName } from "./agent-kind";
import { afterFirstMessages, isMainFirstScreenPending } from "./first-screen-gate";
import type { Route } from "./router";
import { isResumed } from "./reconnect";
import { sameValue } from "./stable-lines";
import { onHubEvent } from "./store";
import type { GatedCommandSummary, Interaction, Session } from "./types";
import { toast } from "../ui/atoms";
import { byTime } from "./times";
import { homeKey } from "./folded-rows";
import { supervisorHeld } from "./supervisor-held";
import type { ChainEntry, InboxHandling, InboxRelated, InboxStatus, InboxSuggestion, InboxSuggestionAttempt } from "./inbox-events";
import { statusOf } from "./inbox-suggestion"; // not inbox-events.ts: that one is the Inbox page's
import { plainMarkdown } from "./plain-markdown";
import type { MailAccount } from "./agent-settings";
import type { ExternalRef } from "../features/external-sources/api";
import type { CoreTaskPhase, TaskID, TaskTitle } from "./task-core-wire";
import type { InboxStoredSources } from "./inbox-sources-wire";
import type { InboxHandoffConversation, InboxHandoffOffers, InboxItemOffers } from "./inbox-offers-wire";

// Not the Inbox's: re-exported from their own modules until their importers import them from there (#11538).
export { withToken } from "./media-url";
export { shortTime } from "./format";
export { conversationRoute } from "./conversation-page";
export { comparePosition, mergeMessages, type LarkMention, type LarkMessage, type LarkPage, type LarkPart } from "./lark-messages";
export type { MailAccount };

// ── wire types (docs/protocol/protocol.md "Inbox API") ─────────

export interface DocOption {
  name: string;
  color?: string;
}

export interface DocStatus {
  field: string;
  name: string;
  value: string;
  options: DocOption[];
}

export interface DocRow {
  ref: string;
  table?: string;
  title: string;
  fields?: { name: string; value: string }[];
  status?: DocStatus[];
}

export interface DocChange {
  ref: string;
  field: string;
  value: string;
}

export interface InboxDoc {
  url: string;
  link?: string;
  type: string; // docx | doc | sheet | base | other
  notice: string; // mention | comment | reply
  notice_id?: string;
  rows?: DocRow[];
  reply?: { kind: string; label: string };
  error?: string;
}

export interface InboxAgent {
  /** The business task this event is about; distinct from its draft-processing session. */
  todo_id?: string;
  state: string; // skipped | queued | running | drafted | failed
  task?: string;
  reason?: string;
  machine_id?: string;
  session_id?: string;
  draft?: string;
  note?: string;
  error?: string;
  changes?: DocChange[];
}

/** Deterministic PR/Issue auto-forwarding metadata persisted on an Inbox item (#12492). */
export interface InboxTodoForward {
  todo_id: string;
  todo_title?: string;
  canonical_url?: string;
  match_kind?: "pull_request" | "issue" | string;
  status: "forwarded" | "queued" | "resumed" | "fallback" | "failed" | string;
  machine_id?: string;
  session_id?: string;
  reason?: string;
  forwarded_at?: string;
}

export type TaskLinkState = "suggested" | "confirmed";
export type TaskLinkSourceKind = "manual" | "url" | "judge" | "forward" | "handoff" | "plan" | "binding";
export type TaskLinkConfidence = "high" | "medium" | "low";
export type TaskProgressState = "working" | "waiting_on_you" | "done_for_review" | "stuck";

export interface InboxLinkedTask {
  id: TaskID;
  title: TaskTitle;
  phase: CoreTaskPhase;
  via: "link" | "entity" | "forward" | "agent";
  binding_id?: string;
  following?: boolean;
  link_id?: string;
  link_state?: TaskLinkState | (string & {});
  source_kind?: TaskLinkSourceKind | (string & {});
  confidence?: TaskLinkConfidence | (string & {});
  /** Read-time task progress projection (absent on older hubs). */
  progress_state?: TaskProgressState | (string & {});
  progress_summary?: string;
  progress_on?: string;
  progress_at?: string;
  leader_name?: string;
  leader_machine_id?: string;
  leader_session_id?: string;
  status_line?: string;
}

export interface InboxLinkedPersonalTodo {
  id: string;
  title: string;
  done: boolean;
}

export type InboxFollowTargetKind = "counterparty" | "task" | "external_entity";

export interface InboxExternalEntity {
  ref: ExternalRef;
  kind: string;
  label: string;
  name?: string;
  detail?: string;
  default_bind: boolean;
  delivery_route: "agent_if_live" | "supervisor_first";
}

/** `can_reply` / `can_draft` (InboxItemOffers): what its manager offers now (#19151); absent from an older hub, whose
 *  items keep the clients' own rules (lib/inbox-handoff.ts). */
export interface InboxItem extends InboxItemOffers {
  source_label?: string;
  source_label_name?: string;
  id: string;
  /** The manager whose inbox it is, in the hub's merged list (docs/protocol/protocol.md "Per-manager routing"); none: the default.
   *  Two managers may list the same id (one account in both): an item is its id and its manager (itemKey). */
  manager?: string;
  source: string; // lark | mail | a connector's id (github, telegram…)
  kind: string; // dm | mention | group | bot | mail | doc | moment
  account: string;
  account_name: string;
  title: string;
  /** Where the matter happens: a group's name, the other person of a direct chat, or a repository. */
  where?: string;
  sender?: string;
  avatar?: string;
  avatar_url?: string;
  preview: string;
  count: number;
  started_at?: string;
  updated_at?: string;
  tier?: string;
  response_tier?: "notify_only" | "direct_reply" | "agent_eligible" | string;
  summary?: string;
  /** An assistant row's text as Markdown, its line breaks kept (#9041): the detail draws it; `summary` and `preview`
   *  are the same words without the marks. Older hubs leave it out. */
  body?: string;
  reason?: string;
  read?: boolean;
  done_at?: string | null;
  done_by?: string | null;
  /** What it holds now, as listed: a bulk "Done" sends it back (an item with new messages since stays open). */
  version?: string;
  lark?: {
    feed_id: string; is_group: boolean; is_topic?: boolean; start_position?: string; mention_position?: string; at_all?: boolean;
    /** The Lark gateway account the chat is in; `ol_account` only when that is not the hub's own (docs/extensions/feishu.md "Multiple accounts"). */
    account_id?: number; ol_account?: number;
  };
  mail?: { account_id: string; mailbox?: string; uids: number[]; message_id?: string; from?: { name?: string; email?: string }; direct?: boolean; thread?: string };
  doc?: InboxDoc;
  moment?: { post_id: string; notice?: string; reply_to?: string; my_post?: boolean; post_text?: string };
  /** A connector's thread (GitHub…): `source` is the connector's id, `account_name` its name. */
  connector?: InboxConnector;
  /** The hub's normalized source followed by its ancestors in lookup order. */
  external_path?: ExternalRef[];
  /** Only in GET /inbox/{id}: the conversation as text. */
  context?: string;
  /** Only in GET /inbox/{id}, for a mail: whether the hub clipped the newest mail's text when it stored `context`.
   *  Absent: the hub does not know (or is from before it sent this). Read it through storedMailClipping (lib/mail-stored.ts). */
  mail_body_truncated?: boolean;
  /** Only in GET /inbox/{id}: the knowledge base chat it came from, when there is one (#15356). */
  kb_chat?: { id: string; path?: string } | null;
  /** Only in GET /inbox/{id}, for the user's own devices: the one-tap hand-off asks in this page's language and the
   *  Agents it can go to now (#19151); absent from an older hub. */
  handoff?: InboxHandoffOffers;
  /** Explanations on the owner's full picker read only. Never destinations. */
  handoff_unavailable?: (Omit<InboxHandoffConversation, "active_at"> & { reason: "archived" | "stopped" | "read_only" })[];
  agent?: InboxAgent;
  /** Deterministic PR/Issue auto-forward status and linked to-do metadata (#12492). */
  todo_forward?: InboxTodoForward;
  /** Live association and binding projections from the item's manager. */
  linked_tasks?: InboxLinkedTask[];
  linked_personal_todos?: InboxLinkedPersonalTodo[];
  external_entities?: InboxExternalEntity[];
  /** New foreign mail translated by the hub as it came in (for a device whose Settings › Translation asks), by target language. */
  translations?: Record<string, { subject: string; preview: string }>;
  /** What it grew out of (docs/assistant/inbox.md "Relationships: parents and children"): another item, a todo, a
   *  coding Agent's session ("<machine>/<session>") or a personal Agent's session ("<source>:<sessionKey>"). */
  parent?: InboxParent;
  /** The folder path it is filed under ("work/alerts/engine"; docs/assistant/inbox.md "Folders"); absent: unfiled. `folder_by`
   *  says who filed it: the model, or the user (then the model leaves it alone). */
  folder?: string;
  folder_by?: "model" | "user";
  /** What it can be muted by (docs/assistant/inbox.md "Muting"): its repository, chat or sender in its source. */
  mutes?: InboxMuteOption[];
  // ── events (docs/assistant/inbox.md "Events and handling chain"; lib/inbox-events.ts): absent from an older hub ──
  /** The section of an open item; absent: by `tier` as before. */
  status?: InboxStatus;
  /** What or whom it waits on, the next step, and when to look again. */
  follow?: {
    who?: string;
    next?: string;
    check_at?: string;
    target_kind?: InboxFollowTargetKind | (string & {});
    task_id?: string;
    external_ref?: string;
  };
  /** The manager's state key; apps translate it with the shared table in spec/fixtures/inbox/now.json. */
  now?: string;
  /** Urgent: stays in "Needs you" while the AI prepares a suggestion. */
  urgent?: boolean;
  /** Summary by the manager: background, progress, where it is stuck. */
  recap?: string;
  handling?: InboxHandling;
  suggestion?: InboxSuggestion;
  /** Authoritative reply outcomes retained by the server, including superseded suggestion versions. */
  suggestion_attempts?: InboxSuggestionAttempt[];
  /** Handling chain, oldest first. */
  chain?: ChainEntry[];
  /** The rows merged into this one by hand (the hub hides them; #6480). */
  merged_from?: { id: string; source: string; account_name?: string; title?: string }[];
  related?: InboxRelated[];
  /** The conversations it was handed to with "Hand to AI" (POST /inbox/{id}/handoff), oldest first: they may write back to it. */
  handoffs?: InboxHandoff[];
}

/** One hand-off of an item to Persona's main conversation. */
export interface InboxHandoff {
  machine_id: string;
  session_id: string;
  at?: string;
}

/** One thing an item can be muted by: a repository, a chat or a sender of its source. */
export interface InboxMuteOption {
  tag: string; // repo | chat | sender
  value: string;
  name: string;
}

/** A mute the user set (GET /api/v1/inbox/mutes): nothing of `value` under `tag` in `source` comes into the inbox. */
export interface InboxMute extends InboxMuteOption {
  id: string;
  source: string;
  source_name?: string;
  created_at?: string;
  /** Whose mute it is (several managers: each one keeps its own; listInboxMutes stamps it); none: the default's. */
  manager?: string;
}

export type InboxParentKind = "inbox" | "todo" | "session" | "agent";
export interface InboxParent { kind: InboxParentKind; id: string; by?: "continues" | "connector" | "user" }

/** GET /api/v1/inbox/tree/{kind}/{id}: the node's ancestors (nearest first; the last may be a todo, a coding Agent
 * session or a personal Agent session, with no item) and the items right under it. */
export interface InboxTree {
  node: InboxParent;
  item?: InboxItem;
  ancestors: (InboxParent & { item?: InboxItem })[];
  children: InboxItem[];
}

/** The route of an inbox item: its id, and its manager when that is another than the default (two managers may list
 *  the same id). */
export function itemRoute(it: { id: string; manager?: string }): Extract<Route, { name: "inbox" }> {
  const other = otherManager(it.manager);
  return other ? { name: "inbox", id: it.id, manager: other } : { name: "inbox", id: it.id };
}

export interface InboxConnector {
  preview_media?: import("./connectors").ThreadMedia[];
  thread: string;
  /** The row's tag: "review requested". */
  label?: string;
  /** The thread on the web. */
  url?: string;
  /** Observed external thread lifecycle (e.g. GitHub PR "open" | "closed" | "merged"), independent of Inbox filing. */
  thread_state?: "open" | "closed" | "merged" | (string & {});
  /** A link the system opens instead (sms:…, tg://…): where the user answers it. */
  open_url?: string;
  /** Where a reply goes and who sees it. */
  reply_to?: string;
  can_reply?: boolean;
  /** The thread's picture as the hub's avatars route serves it (`ItemAvatar`, docs/protocol/protocol.md "Avatars"): the
   *  other person of a private chat, a group's own. Apart from the item's `avatar` (Feishu's). Without one (an older
   *  hub, a connector that sends none), the initial. */
  avatar_url?: string;
  rule_tier?: string;
  /** The connector's conversation the thread is in (docs/assistant/inbox.md "Channels and scopes"); none unless it names one. */
  channel?: { id: string; kind: InboxChannelKind; name?: string };
}

/** What kind of conversation a connector channel is (#21259): a closed set; the hub records any other kind as "other". */
export type InboxChannelKind = "direct" | "group" | "topic" | "mail" | "webhook" | "schedule" | "repo" | "doc" | "other";

// ── one item ─────────────────────────────────────────────

export type Tier = "action" | "fyi" | "noise";
/** A section of open items: the tiers, and "In progress" (an event the AI or an Agent works on, or waiting for the other side). */
export type SectionKey = Tier | "working";
/** Items not triaged yet count as "Needs you" until the AI says otherwise. */
export function triage(it: InboxItem): Tier {
  return it.tier === "fyi" || it.tier === "noise" ? it.tier : "action";
}

export function isDone(it: InboxItem): boolean {
  return Boolean(it.done_at);
}

/** How old an open Needs you item's last activity must be for "Mark {days}d+ as done" (explicit, scoped exception to
 *  group-clear.ts's "no batch action on Needs you" rule, asked for by the user: a batch there usually misses something,
 *  but one bounded to items nobody has touched in a week carries that risk only for items that were already stale,
 *  not for anything live. Changing this changes both this check and the button / dialog copy that names it. */
export const STALE_ACTION_DAYS = 7;

/** An item's identity in the list: its id and the manager whose inbox it is (two managers may list the same id, one
 *  account in both). A hub with one manager stamps every item alike, so this is unique as the id is. */
export function itemKey(it: { id: string; manager?: string }): string {
  return it.manager ? `${it.manager}\u0000${it.id}` : it.id;
}

/** Whether a and b are the same item: the same id of the same manager (none: the default's). */
export function sameItem(a: { id: string; manager?: string }, b: { id: string; manager?: string }): boolean {
  return a.id === b.id && sameManager(a.manager, b.manager);
}

/** A by-id read can be unstamped even when the full list stamps the default manager. */
export function inboxLookupKey({ id, manager }: { id: string; manager?: string }): string {
  return `${manager || defaultManager()}\u0000${id}`;
}

// ── filters and sections ─────────────────────────────────

/** source: "" all, "feishu", a mail account id or a connector's id; kind: "" all, mention, dm, group, mail, agent;
 *  folder: "" all, a folder path (it and everything under it) or UNFILED. */
export interface InboxFilter {
  source: string;
  kind: string;
  query: string;
  folder?: string;
}

export interface InboxSections {
  tiers: Record<SectionKey, InboxItem[]>;
  done: InboxItem[];
}

export function hasText(fields: (string | undefined)[], query: string): boolean {
  const q = query.trim().toLowerCase();
  return !q || fields.some((f) => f?.toLowerCase().includes(q));
}

/** The sidebar badge: unread open items in Needs you; reading never completes them. */
export function badgeCount(items: InboxItem[]): number {
  return items.filter((it) => !isDone(it) && !it.read && statusOf(it) === "action").length;
}

// ── agents waiting on the user (they head "Needs you") ────────

export function waitingAgents(interactions: Interaction[], sessions: Record<string, Session[]>, mutes: AgentMutes, f: InboxFilter): Interaction[] {
  if (f.source || f.folder || (f.kind && f.kind !== "agent")) return [];
  // a card a task's supervisor holds is not the user's yet (lib/supervisor-held.ts)
  const shown = interactions
    .filter((ix) => !ix.mirror_of && !supervisorHeld(ix) && !interactionMuted(ix, sessions, mutes) && hasText([ix.session_title, ix.summary, interactionTitle(ix), interactionAsk(ix)], f.query))
    .sort((a, b) => byTime(a.created_at, b.created_at) || a.id.localeCompare(b.id));
  return withChildCardsUnderParents(shown);
}

/** A child session's cards come with its parent's (#5120), where the parent's oldest card (or its first child card) is;
 *  the rest keep their order. The same list when no card is a child's. */
function withChildCardsUnderParents(cards: Interaction[]): Interaction[] {
  if (!cards.some((ix) => ix.folded_under)) return cards;
  const homes = new Set(cards.filter((ix) => ix.folded_under).map(homeKey));
  const group = (ix: Interaction) => (ix.session_id && homes.has(homeKey(ix)) ? homeKey(ix) : `card:${ix.id}`);
  const at = new Map<string, number>();
  for (const ix of cards) if (!at.has(group(ix))) at.set(group(ix), at.size);
  return [...cards].sort((a, b) => at.get(group(a))! - at.get(group(b))!);
}

/** Muted: the agent itself, or its space unless the agent was turned back on there (the hub's rule). A child session's
 *  card goes by its parent's (#5120): the child has no row of its own to mute it from, and the switcher's count
 *  (lib/manager-attention.ts) mutes it the same way. */
export function interactionMuted(ix: Interaction, sessions: Record<string, Session[]>, mutes: AgentMutes): boolean {
  if (ix.folded_under) return interactionMuted({ ...ix, machine_id: ix.folded_under_machine_id || ix.machine_id, session_id: ix.folded_under, folded_under: undefined, folded_under_machine_id: undefined }, sessions, mutes);
  const key = `${ix.machine_id}/${ix.session_id}`;
  if (mutes.sessions.includes(key)) return true;
  if (mutes.allowed?.includes(key)) return false;
  const space = (sessions[ix.machine_id] ?? []).find((s) => s.session_id === ix.session_id)?.space_name;
  return Boolean(space && mutes.spaces.includes(`${ix.machine_id}/${space}`));
}

/** What it waits for: "Persona is asking you", "Plan waiting for your approval"…; ask_user and other agents by name:
 *  the card's own name for an agent the app doesn't know (a Paseo provider's label, "Grok", #8142), never its id. */
export function interactionTitle(ix: Interaction): string {
  if (ix.tool_name === "ask_user") return t("lib-inbox.ix_persona_asks");
  const name = ix.agent && ix.agent !== "claude" ? agentName(ix.agent, ix.agent_label) : "";
  if (name && ix.kind === "question") return t("lib-inbox.ix_named_asks", { name });
  if (name && ix.kind === "permission") return t("lib-inbox.ix_named_permission", { name });
  if (ix.kind === "elicitation") return ix.elicitation?.mode === "url" ? t("lib-inbox.ix_elicitation_url") : t("lib-inbox.ix_elicitation_form");
  if (ix.agent === "claude" && ix.kind === "question") return t("lib-inbox.ix_named_asks", { name: "Claude" });
  return { question: t("lib-inbox.ix_persona_asks"), plan: t("lib-inbox.ix_plan"), permission: t("lib-inbox.ix_permission"), screen: t("lib-inbox.ix_screen") }[ix.kind];
}

export function gatedCommandRiskLabel(risk: GatedCommandSummary["risk"]): string {
  switch (risk) {
    case "read": return t("lib-inbox.gated_read");
    case "write": return t("lib-inbox.gated_write");
    default: return t("lib-inbox.gated_unknown");
  }
}

/** What it asks, in a line. */
export function interactionAsk(ix: Interaction): string {
  const input = ix.tool_input as { description?: unknown; command?: unknown } | undefined;
  const str = (v: unknown) => (typeof v === "string" ? v : "");
  switch (ix.kind) {
    case "question":
      if (ix.tool_name === "web_publish") {
        const ti = ix.tool_input as { title?: unknown } | undefined;
        return ix.summary || str(ti?.title) || ix.questions?.[0]?.question || "";
      }
      return ix.questions?.[0]?.question || ix.summary || "";
    case "permission":
      if (ix.gated_command) {
        const risk = gatedCommandRiskLabel(ix.gated_command.risk);
        const reference = ix.gated_command.references?.[0];
        return reference ? `${risk} · ${reference}` : risk;
      }
      return ix.summary || str(input?.description) || str(input?.command) || ix.tool_title || ix.tool_name || "";
    case "screen":
      return ix.dialog?.question || ix.summary || "";
    case "elicitation":
      return ix.elicitation?.message?.trim() || ix.summary || "";
    default:
      return ix.summary || "";
  }
}

/** Cards whose ask is not Markdown: a tool approval asks with its command (or the agent's plain description of it), a
 *  terminal prompt with the screen's own text. */
const LITERAL_ASKS = new Set<Interaction["kind"]>(["permission", "screen"]);

/** What it asks as one line of plain text, for a row, a notification or an answered card's receipt: a question's or a
 *  form's words without their Markdown; a tool approval's and a terminal prompt's exactly as the card shows them, whitespace
 *  folded (a command's glob keeps its stars, `__init__.py` its underscores). */
export function interactionAskLine(ix: Interaction): string {
  const ask = interactionAsk(ix);
  return (LITERAL_ASKS.has(ix.kind) ? ask : plainMarkdown(ask)).replace(/\s+/g, " ").trim();
}

/** The hand-offs still being sent, by what was asked (lib/inbox-more.ts handOffToMain): here so resetInboxForTests
 *  clears them with the rest of the list's state. */
const pendingHandoffs = new Map<string, Promise<InboxHandoff>>();

export interface DraftAgentOptions {
  instruction?: string;
  tier?: string;
  launcher?: string;
  model?: string;
  effort?: string;
  machine_id?: string;
}

// ── Moments ──────────────────────────────────────────────

export interface MomentContent {
  text?: string;
  segments?: { kind?: string; text?: string; key?: string; emojiKey?: string }[];
}

export interface MomentPost {
  id: string;
  userName?: string;
  userAvatarUrl?: string;
  content?: MomentContent;
  images?: { url?: string; width?: number; height?: number }[];
  reactionGroups?: { type: string; count: number }[];
  reactionCount?: number;
  commentCount?: number;
  createTime?: number;
  categoryNames?: string[];
}

export interface MomentComment {
  id: string;
  userName?: string;
  userAvatarUrl?: string;
  content?: MomentContent;
  createTime?: number;
  replyUserName?: string;
  reactionCount?: number;
}

// ── triage: the new items held back from the list (#1773) ───

/**
 * How triage stands (GET /api/v1/inbox `triage`, server/internal/assistant/inbox_admit.go): new items the model could not
 * sort wait outside the list. An older hub sends nothing.
 */
export interface InboxTriage {
  /** ok | unconfigured | paused | error | timeout | behind */
  state: string;
  /** The state for people, the hub's own words; may be empty. */
  reason?: string;
  waiting: number;
  sources?: InboxTriageSource[];
}

export interface InboxTriageSource {
  source: string;
  name?: string;
  state: string;
  reason?: string;
  waiting: number;
  /** The latest round could not read this source (`timeout` / `rate_limited` / `failed`): what it lists may be behind. */
  read_error?: string;
  /** That for people, in the hub's language; may be empty. */
  read_reason?: string;
}

// ── the list, shared by the page and the sidebar badge ───

interface InboxState {
  items: InboxItem[];
  /** The hub's triage state from the last list; null from an older hub. */
  triage: InboxTriage | null;
  /** Every retained built-in source, including completed history. Null from an old or mixed-version hub (unknown). */
  storedSources: InboxStoredSources | null;
  loaded: boolean;
  loading: boolean;
  /** The full list is due. Visible items can be from attention or the first page. */
  fullPending: boolean;
  error: string;
  /** Items whose reply is being sent (the row shows a spinner, a second tap does nothing). */
  sending: string[];
  /** A confirmation whose result/readback is unavailable. Only matching server receipts can clear this local safety hint. */
  uncertainReplies: Record<string, InboxSuggestionAttempt>;
  /** Status moves being written, by "<item>|<row>|<field>". */
  moving: string[];
  /** Older Done items and items read by id outside the list. */
  history: InboxItem[];
  /** The managers ("" for the only one) with more history to give, or not asked yet. */
  historyMore: string[];
  historyLoading: boolean;
  /** Why a manager's last page didn't come, by manager ("" for the only one); an offline one has none (it is asked again later). */
  historyError: Record<string, string>;
  /** Each manager's done items per calendar day in this device's zone ("YYYY-MM-DD" → count; GET /api/v1/inbox/done/days,
   *  #2967), by manager ("" for the only one). null: its hub has no day counts, and Done pages the history from the newest
   *  as before; missing: not known yet (or the manager was offline). */
  doneDays: Record<string, Record<string, number> | null>;
  /** Done groups loading a page of their own (#2969), by "<manager>|<group key>". */
  groupLoading: string[];
  /** Done groups whose items have all come, by "<manager>|<group key>": a page of theirs reached the group's start. */
  groupComplete: string[];
  /** Items a route names being read from the hub (loadRoutedItem), by "<manager>\u0000<id>". */
  routing: string[];
}

const EMPTY: InboxState = { items: [], triage: null, storedSources: null, loaded: false, loading: false, fullPending: false, error: "", sending: [], uncertainReplies: {}, moving: [], history: [], historyMore: [""], historyLoading: false, historyError: {}, doneDays: {}, groupLoading: [], groupComplete: [], routing: [] };
let state: InboxState = EMPTY;
const listeners = new Set<() => void>();
/** A Map that tells its watchers when it changes. The unsent replies live outside InboxState: a keystroke in the draft
 *  dialog redraws only the card of that item (useUnsentReply), not every list and badge reading the inbox. */
class WatchedMap<V> extends Map<string, V> {
  readonly #watchers = new Set<() => void>();
  /** Subscribes to every change; returns the unsubscribe (useSyncExternalStore's subscribe). */
  readonly watch = (l: () => void) => {
    this.#watchers.add(l);
    return () => {
      this.#watchers.delete(l);
    };
  };
  override set(key: string, value: V): this {
    super.set(key, value);
    this.#watchers.forEach((l) => l());
    return this;
  }
  override delete(key: string): boolean {
    const had = super.delete(key);
    if (had) this.#watchers.forEach((l) => l());
    return had;
  }
  override clear() {
    if (!this.size) return;
    super.clear();
    this.#watchers.forEach((l) => l());
  }
}

/** Unsent reply edits and accepted generations, by item (itemKey): the draft dialog keeps them when it closes without
 *  Cancel and the item's draft card shows and sends them. Send clears them and a failure restores its text. */
export const unsentReplies = new WatchedMap<string>();
/** The proposed status moves the user unticked in the draft dialog, by item (itemKey), as docChangeKey; kept, cleared
 *  and restored with the item's text. */
export const droppedChanges = new WatchedMap<readonly string[]>();

// Every request about an item names its manager where it is made (itemRequest): two managers may list the same id, so
// nothing is looked up by path.
function set(patch: Partial<InboxState>) {
  state = { ...state, ...patch };
  listeners.forEach((l) => l());
}

function patchItems(fn: (it: InboxItem) => InboxItem) {
  set({ items: state.items.map(fn), history: state.history.map(fn) });
}

function patchItem(ref: { id: string; manager?: string }, fn: (it: InboxItem) => InboxItem) {
  patchItems((it) => sameItem(it, ref) ? fn(it) : it);
}

/** The list's copy of an item (by id and manager), if it has it. */
function listed(ref: { id: string; manager?: string }): InboxItem | undefined {
  return state.items.find((x) => sameItem(x, ref));
}

function storedItem(ref: { id: string; manager?: string }): InboxItem | undefined {
  return listed(ref) ?? state.history.find((x) => sameItem(x, ref));
}

/** The hub's copy of an item in place of the one shown. An answer about one item comes from its manager alone, which
 *  doesn't stamp it (the merged list does): it keeps the stamp it had, so its group and its next requests stay its own. */
function keepStamp(fresh: InboxItem, before: InboxItem): InboxItem {
  return fresh.manager || !before.manager ? fresh : { ...fresh, manager: before.manager };
}

/** A done / open mark still being sent: what the item shows until the hub answers. A mute's mark also carries its
 * reason ("Muted: <name>"). */
export type DoneMark = Pick<InboxItem, "done_at" | "done_by" | "reason">;
/** A mark and, once the hub took it, the last list request that may have left before that (see listSeq). */
type MarkEntry = { mark: DoneMark; tookAt?: number };
/** Marks by item: a list that left before the hub took one must not put it back here (every inbox push and hello
 * reloads). A mark is laid over every list while its request is out, and once the hub took it, over the lists that left
 * before that. The newest mark of an item wins. */
const pendingDone = new Map<string, MarkEntry>();
/** Numbers the list requests (reloadInbox, refreshInbox) in the order they leave; listsOut holds those not back yet. */
let listSeq = 0;
const listsOut = new Set<number>();

/** Starts a list request: its number. */
function beginList(): number {
  listsOut.add(++listSeq);
  return listSeq;
}

/** Ends a list request and drops the taken marks no list still out can undo. */
function endList(seq: number) {
  listsOut.delete(seq);
  pruneMarks();
}

function pruneMarks() {
  for (const [id, e] of pendingDone) {
    if (e.tookAt === undefined) continue;
    if (![...listsOut].some((s) => s <= e.tookAt!)) pendingDone.delete(id);
  }
}

/** Whether an item has a mark whose request is still out. */
function markOut(id: string): boolean {
  const e = pendingDone.get(id);
  return !!e && e.tookAt === undefined;
}

/** Lays the marks over a list from the hub. Without a request number (an answer that came after the hub took the
 * marks) only the marks still out are laid. */
function withPending(items: InboxItem[], seq?: number): InboxItem[] {
  if (!pendingDone.size) return items;
  return items.map((it) => {
    const e = pendingDone.get(inboxLookupKey(it));
    if (!e) return it;
    const lay = e.tookAt === undefined || (seq !== undefined && seq <= e.tookAt);
    return lay ? { ...it, ...e.mark } : it;
  });
}

/** Sets a new mark for an item, replacing any older one. */
function putMark(id: string, mark: DoneMark) {
  pendingDone.set(id, { mark });
}

/** Ends a mark's request unless a newer mark of the same item replaced it meanwhile. Taken: it stays over the lists
 * that left before now, with the hub's done fields when it answered the item. Not taken: it is dropped (those lists
 * have the item as the hub still has it). `hub` is the hub's answer about it. */
function settleMark(key: string, mark: DoneMark, taken: boolean, hub?: InboxItem) {
  const e = pendingDone.get(key);
  if (e?.mark !== mark) return;
  if (taken) {
    e.tookAt = listSeq;
    if (hub) e.mark = { done_at: hub.done_at, done_by: hub.done_by };
  } else pendingDone.delete(key);
  pruneMarks();
}

/** Marks that did not go through: the current copies (maybe fresher than when they were marked) take
 * back the done state they had (and the reason, for a mark that set one), except those with a newer mark still out. */
function undoMarks(was: Map<string, DoneMark>, withReason = false) {
  patchItems((it) => {
    const k = inboxLookupKey(it);
    const w = was.get(k);
    if (!w || markOut(k)) return it;
    const back = { ...it, done_at: w.done_at, done_by: w.done_by };
    return withReason ? { ...back, reason: w.reason } : back;
  });
}

let stopWatching: (() => void) | undefined;
let deferredRead: { promise: Promise<void>; launch: () => void } | undefined;
let inFlight: Promise<void> | null = null;
let again = false;
// A push can wait for a visible tab. An explicit read still runs in the background.
let hinted = false;
const hidden = () => globalThis.document?.visibilityState === "hidden";
const readDue = () => again || (hinted && !hidden());
let fullInbox = false;
let firstPage = false;
let activeList: AbortController | undefined;

/** The latest transition of each kind, bounded even on a long-running desktop. Resource Timing supplies the
 *  request/first-byte/body end split. No query, item, credential, or cursor in the marks. */
export function markInbox(phase: "route" | "mounted" | "request" | "parsed" | "fill-request" | "fill-parsed" | "rows" | "complete") {
  const name = `persona.inbox.${phase}`;
  globalThis.performance?.clearMarks?.(name);
  globalThis.performance?.mark?.(name);
}

/** The hub's last list as it came (before the marks were laid over it) and what names it: its cursor, so a reload asks
 * only for what changed since (docs/protocol/protocol.md "Inbox delta"), and its validator, sent as If-None-Match: a
 * 304 says the list is still this one ("Inbox validator"). Memory only. A preview supplies a cursor for catch-up, never a validator. */
let lastList: { partial: boolean; etag: string; cursor: string; items: InboxItem[]; triage: InboxTriage | null; storedSources: InboxStoredSources | null } | null = null;
/** What a reload sends before it has a validator: a tag no list has, which asks the hub for its own. */
const NO_LIST_TAG = 'W/"i1-"';
/** Without a cursor, use the validator between probes. Retry soon after a transient manager failure and back off
 * when the hub or a manager still cannot supply a cursor. Probes only happen on a reload. */
const DELTA_RETRY_MIN_MS = 5_000;
const DELTA_RETRY_MAX_MS = 60_000;
let deltaRetry: { at: number; delay: number } | undefined;

function start() {
  if (stopWatching) return;
  const tab = globalThis.document;
  const flush = () => { if (!inFlight && readDue()) void reloadInbox(); };
  const hint = () => {
    hinted = true;
    flush();
  };
  const stopInbox = onHubEvent("inbox", hint);
  const stopHello = onHubEvent("hello", (msg) => !isResumed(msg) && hint()); // resumed: the missed inbox pushes are replayed
  tab?.addEventListener("visibilitychange", flush);
  stopWatching = () => {
    stopInbox?.();
    stopHello?.();
    tab?.removeEventListener("visibilitychange", flush);
  };
  if (fullInbox || !isMainFirstScreenPending()) {
    void reloadInbox();
    return;
  }
  // Pushes and refresh hints share the pending baseline until it starts, including on explicit Inbox demand.
  let launch!: () => void;
  const promise = new Promise<void>((resolve) => {
    launch = () => {
      if (deferredRead?.launch !== launch) return;
      deferredRead = undefined;
      resolve(reloadInbox());
    };
  });
  deferredRead = { promise, launch };
  void afterFirstMessages().then(launch);
}

/** The route announces demand before the lazy view mounts, even on a direct cold open. A search still asks
 *  for every row immediately. Never replace an already usable list with a smaller preview. */
export function needInboxPage() {
  if (!fullInbox) {
    markInbox("route");
    firstPage = !state.loaded;
    needFullInbox();
  }
}

/** Keep the full list once a surface needs folded rows. */
export function needFullInbox() {
  if (fullInbox) return;
  fullInbox = true;
  // The shared GET detaches just this reader. A late result still has to pass the shape check below.
  activeList?.abort();
  lastList = null;
  deltaRetry = undefined;
  set({ fullPending: true });
  if (deferredRead) deferredRead.launch();
  else if (stopWatching) void reloadInbox();
  else start();
}

/** `next` with every item that reads the same as the one of that id we have kept as our object, and our array when
 *  nothing changed: a re-read is fresh JSON, and new objects would render every memoized row again on each push. */
export function keepSameItems(prev: InboxItem[], next: InboxItem[]): InboxItem[] {
  const before = new Map(prev.map((it) => [itemKey(it), it]));
  let all = prev.length === next.length;
  const out = next.map((it, i) => {
    const old = before.get(itemKey(it));
    const kept = old && sameValue(old, it) ? old : it;
    if (kept !== prev[i]) all = false;
    return kept;
  });
  return all ? prev : out;
}

/** Pulls the list; a request asked for while one is out runs once more after it (bursts of pushes collapse). */
export function reloadInbox(): Promise<void> {
  if (deferredRead) return deferredRead.promise;
  if (inFlight) {
    again = true;
    return inFlight;
  }
  inFlight = (async () => {
    set({ loading: true });
    try {
      do {
        const coveringHiddenHint = hinted && hidden();
        again = hinted = false;
        const seq = beginList();
        const full = fullInbox;
        const controller = new AbortController();
        activeList = controller;
        try {
          let status = 0;
          let etag = "";
          const held = lastList;
          const observed = state.uncertainReplies;
          // "0" until a list is held, so the hub answers a baseline and its cursor
          const since = deltaRetry && Date.now() < deltaRetry.at ? "" : held?.cursor || "0";
          const first = firstPage && full && !held && since === "0";
          const filling = held?.partial;
          if (full && !state.loaded) markInbox("request");
          if (filling) markInbox("fill-request");
          // If-None-Match too: a hub that knows no `since` still answers a list it has with a 304
          const r = await api<{ items?: InboxItem[]; triage?: InboxTriage; stored_sources?: InboxStoredSources | null; partial?: boolean; cursor?: string; delta?: boolean; removed?: { id: string; manager?: string }[] }>(`/inbox?sources=all${full ? "" : "&folded=omit"}${since && `&since=${enc(since)}`}${first ? "&first=50" : ""}`, {
            signal: controller.signal,
            headers: { "If-None-Match": held?.etag || NO_LIST_TAG },
            onResponse: (headers, code) => {
              status = code;
              etag = headers?.get("ETag") ?? "";
            },
          });
          if (full !== fullInbox || controller.signal.aborted) continue;
          if (full && !state.loaded) markInbox("parsed");
          if (filling) markInbox("fill-parsed");
          // A preview is not a validator for a complete list. A stray partial/304 must never enable bulk actions.
          if ((status === 304 && (!held || filling)) || (r?.partial && !first)) throw new Error(t("lib-api.hub_no_response"));
          // 304: the list is still the one kept, and the marks are laid over it again as over any list of this seq
          let list = held;
          if (status !== 304) {
            const cursor = r.cursor ?? "";
            // a delta answers only the cursor sent, so the list it changes is the one held
            firstPage = false;
            const partial = r.partial === true;
            list = { partial, etag: partial ? "" : etag, cursor, items: r.delta && held ? applyInboxDelta(held.items, r.items ?? [], r.removed ?? []) : r.items ?? [], triage: r.triage ?? null, storedSources: r.stored_sources ?? null };
            lastList = list.etag || cursor ? list : null;
            // The cursor covers exactly these rows. A normal delta adds the rest and repairs intervening changes.
            // No cursor (mixed peers): fall back once to a complete read, never loop on the preview request.
            if (partial) again = true;
          }
          if (list?.cursor) {
            deltaRetry = undefined;
          } else if (since) {
            const delay = deltaRetry ? Math.min(deltaRetry.delay * 2, DELTA_RETRY_MAX_MS) : DELTA_RETRY_MIN_MS;
            deltaRetry = { at: Date.now() + delay, delay };
          }
          if (list) set({ items: keepSameItems(state.items, withPending(list.items, seq)), triage: list.triage, storedSources: list.storedSources, loaded: true, fullPending: list.partial, error: "",
            uncertainReplies: replyHintsAfterRead(status === 304 ? [] : r.items ?? [], observed) });
        } catch (e) {
          if (controller.signal.aborted) continue;
          // A failed GET cannot cover a hidden hint or a push that arrived during the read.
          if (coveringHiddenHint) hinted = true;
          if (full === fullInbox) set({ error: errorText(e), loaded: true });
        } finally {
          if (activeList === controller) activeList = undefined;
          endList(seq);
        }
      } while (readDue());
    } finally {
      set({ loading: false });
      inFlight = null;
    }
  })();
  return inFlight;
}

/** `held` with a delta applied (docs/protocol/protocol.md "Inbox delta"): changed items in place, new ones in, removed
 *  ones out, in the hub's order (each manager's items together, the managers as they came; newest first, then by id). */
export function applyInboxDelta(held: InboxItem[], changed: InboxItem[], removed: { id: string; manager?: string }[]): InboxItem[] {
  const gone = new Set(removed.map(itemKey));
  const fresh = new Map(changed.map((it) => [itemKey(it), it]));
  const out = held.filter((it) => !gone.has(itemKey(it))).map((it) => {
    const k = itemKey(it);
    const now = fresh.get(k) ?? it;
    fresh.delete(k);
    return now;
  });
  out.push(...fresh.values());
  const managers = new Map<string | undefined, number>();
  for (const it of out) if (!managers.has(it.manager)) managers.set(it.manager, managers.size);
  return out.sort((a, b) => managers.get(a.manager)! - managers.get(b.manager)! || byTime(b.updated_at, a.updated_at) || (a.id < b.id ? -1 : +(a.id > b.id)));
}

// ── Done's history (#2200) ───

/** Where a manager's next page of done history starts: (done_at, id) of the last item it gave. */
export type DoneCursor = { before: string; before_id: string };
/** Each manager's next page ("" for the only one): undefined not asked yet, null at its end or on a hub without it. */
const historyNext = new Map<string, DoneCursor | null>();

/** Where each Done group's next page starts, once one of its pages has come and the group isn't complete. */
export const groupNext = new Map<string, DoneCursor>();

/** Share reads for the same reference, including one already in flight. */
const routesAsked = new Map<string, Promise<void>>();

/** The toast after a bulk request. */
export function bulkMessage(action: BulkAction | boolean, r: BulkResult): string {
  const a: BulkAction = action === true ? "done" : action === false ? "reopen" : action;
  const moved = r.changed.length;
  const fresh = r.skipped.filter((s) => s.reason === "changed").length;
  const head = !moved
    ? t(a === "reopen" ? "lib-inbox.bulk_undone_none" : "lib-inbox.bulk_done_none")
    : t(a === "reopen" ? "lib-inbox.bulk_undone" : a === "dismiss" ? "lib-inbox.bulk_cleaned" : "lib-inbox.bulk_done", { count: moved });
  return fresh ? t("lib-inbox.bulk_fresh", { head, count: fresh }) : head;
}

type BulkOutcome = { result: BulkResult; failed: { items: InboxItem[]; error: unknown }[] };

async function bulkOne(action: BulkAction, targets: InboxItem[], manager: string | undefined): Promise<BulkResult> {
  const items = targets.map((it) => ({ id: it.id, version: it.version }));
  const headers = itemHeaders(manager);
  try {
    return await api<BulkResult>("/inbox/bulk", { method: "POST", json: { action, items }, headers });
  } catch (e) {
    if (!(e instanceof ApiError) || (e.status !== 404 && e.status !== 405)) throw e;
    return api<BulkResult>("/inbox/done", { method: "POST", json: { done: action !== "reopen", items }, headers });
  }
}

async function bulkRequest(action: BulkAction, targets: InboxItem[]): Promise<BulkOutcome> {
  const byManager = new Map<string, InboxItem[]>();
  for (const it of targets) {
    const m = otherManager(it.manager) ?? "";
    const list = byManager.get(m);
    if (list) list.push(it);
    else byManager.set(m, [it]);
  }
  type Sent = { items: InboxItem[] } & ({ ok: true; answer: BulkResult } | { ok: false; error: unknown });
  const sent = (await Promise.all([...byManager].map(async ([m, list]) => {
    const out: Sent[] = [];
    for (let i = 0; i < list.length; i += BULK_BATCH) {
      const items = list.slice(i, i + BULK_BATCH);
      try {
        out.push({ items, ok: true, answer: await bulkOne(action, items, m || undefined) });
      } catch (error) {
        out.push({ items, ok: false, error });
      }
    }
    return out;
  }))).flat();
  const answers: BulkResult[] = [];
  const failed: BulkOutcome["failed"] = [];
  sent.forEach((s) => {
    if (!s.ok) return void failed.push({ items: s.items, error: s.error });
    const own = new Map(s.items.map((it) => [it.id, it.manager]));
    const r = s.answer;
    answers.push({
      changed: (r.changed ?? []).map((it) => (it.manager || !own.get(it.id) ? it : { ...it, manager: own.get(it.id) })),
      unchanged: r.unchanged ?? [],
      skipped: (r.skipped ?? []).map((x) => ({ ...x, manager: x.manager ?? own.get(x.id) })),
    });
  });
  if (!answers.length) throw failed[0].error;
  if (answers.length === 1) return { result: answers[0], failed };
  const result = answers.reduce<BulkResult>((all, r) => ({
    changed: [...all.changed, ...(r.changed ?? [])],
    unchanged: [...all.unchanged, ...(r.unchanged ?? [])],
    skipped: [...all.skipped, ...(r.skipped ?? [])],
  }), { changed: [], unchanged: [], skipped: [] });
  return { result, failed };
}

/** Clean up all (the view's open items), Mark all as seen / Clear all (a section), and their Undo. */
export async function setAllDone(items: InboxItem[], action: BulkAction | boolean, undoable = true): Promise<void> {
  const a: BulkAction = action === true ? "done" : action === false ? "reopen" : action;
  const done = a !== "reopen";
  const seen = new Set<string>();
  const targets = items
    .map((it) => listed(it) ?? (!done && !undoable ? it : undefined))
    .filter((it): it is InboxItem => !!it && isDone(it) !== done && !seen.has(itemKey(it)) && !!seen.add(itemKey(it)));
  if (!targets.length) return;
  const before = new Map(targets.map((it) => [inboxLookupKey(it), it]));
  const now = new Date().toISOString();
  const by = a === "dismiss" ? "dismissed" : "user";
  const mark: DoneMark = { done_at: done ? now : null, done_by: done ? by : null };
  for (const key of before.keys()) putMark(key, mark);
  patchItems((it) => before.has(inboxLookupKey(it)) ? { ...it, ...mark } : it);
  try {
    const { result: r, failed } = await bulkRequest(a, targets);
    const lost = new Set(failed.flatMap((f) => f.items.map(inboxLookupKey)));
    const left = new Set([...(r.skipped ?? []).map(inboxLookupKey), ...lost]);
    const fresh = new Map((r.changed ?? []).map((it) => [inboxLookupKey(it), it]));
    before.forEach((_, key) => settleMark(key, mark, !left.has(key), fresh.get(key)));
    const replace = (it: InboxItem) => {
      const updated = fresh.get(inboxLookupKey(it));
      return updated ? keepStamp(updated, it) : it;
    };
    set({ items: withPending(state.items.map(replace)), history: withPending(state.history.map(replace)) });
    if (left.size) undoMarks(new Map([...before].filter(([key]) => left.has(key))));
    if ((r.skipped ?? []).some((s) => s.reason === "changed")) void reloadInbox();
    const moved = r.changed ?? [];
    const undo = undoable && done && moved.length ? { label: t("lib-inbox.undo"), run: () => void setAllDone(moved, "reopen", false) } : undefined;
    if (failed.length) toast(t("lib-inbox.bulk_partly", { head: bulkMessage(a, r), count: lost.size, error: errorText(failed[0].error) }), "error", undo);
    else toast(bulkMessage(a, r), "ok", undo);
  } catch (e) {
    before.forEach((_, key) => settleMark(key, mark, false));
    undoMarks(before);
    toast(t(!done ? "lib-inbox.undone_failed" : a === "dismiss" ? "lib-inbox.clean_failed" : "lib-inbox.done_failed", { error: errorText(e) }), "error");
  }
}

/** A policy's tier (docs/assistant/inbox.md "Policies"): "" leaves the tier to triage. */
export type PolicyTier = "" | "action" | "fyi" | "noise";
/** What a policy does with the AI twin: "first" hands it over first (even when not Needs you), "never" keeps it away; "" as configured. */
export type PolicyTwin = "" | "first" | "never";
/** What a policy does with auto-starting suggested Agents: "auto" always auto-starts, "manual" keeps proposals manual; "" follows global. */
export type PolicyAutoAgent = "" | "auto" | "manual";

/** A policy the user set (GET /api/v1/inbox/policies): items of `source` with `value` under `tag` get its tier, twin, and auto-agent rule. */
export interface InboxPolicy extends InboxMuteOption {
  id: string;
  source: string;
  source_name?: string;
  tier?: PolicyTier;
  twin?: PolicyTwin;
  auto_agent?: PolicyAutoAgent;
  created_at?: string;
  updated_at?: string;
  /** Whose rule it is (several managers: each one keeps its own; listInboxPolicies stamps it); none: the default's. */
  manager?: string;
}

/** What a bulk action does (POST /api/v1/inbox/bulk): `dismiss` is Clean up all (done_by=dismissed), `done` files a section
 * (Mark all as seen / Clear all), `reopen` is Move back (their Undo). */
export type BulkAction = "done" | "dismiss" | "reopen";

/** What a bulk request did: the items it moved as the hub has them now, the ones already so, and the ones it left
 * (`changed`: new messages since the list; `missing`: gone from the hub). */
export type BulkResult = { changed: InboxItem[]; unchanged: string[]; skipped: { id: string; reason: string; manager?: string }[] };

/** The most items one bulk request carries: a hub from before #31188 refuses more (413 "too many items in one
 * request"), so a manager's share goes out in requests of at most this many, as Android's does. */
export const BULK_BATCH = 1000;

/** Identity of a local confirmation whose delivery could not be read back. */
export function uncertainReplyKey(item: InboxItem, version: number, conversation = item.suggestion?.conversation?.session_id ?? ""): string {
  return JSON.stringify([itemKey(item), version, conversation]);
}

/** Only receipts returned by this read clear hints it already knew about; held delta rows are not fresh receipts. */
function replyHintsAfterRead(items: InboxItem[], observed: InboxState["uncertainReplies"]): InboxState["uncertainReplies"] {
  const hints = { ...state.uncertainReplies };
  for (const item of items) for (const a of item.suggestion_attempts ?? []) {
    const key = uncertainReplyKey(item, a.version, a.conversation?.session_id ?? "");
    if (hints[key] === observed[key]) delete hints[key];
  }
  return hints;
}

// Selectors may build new arrays: a result shallow-equal to the last one is the last one (see store.ts).
function same(a: unknown, b: unknown): boolean {
  if (Object.is(a, b)) return true;
  if (Array.isArray(a) && Array.isArray(b)) return a.length === b.length && a.every((x, i) => Object.is(x, b[i]));
  return false;
}

const subscribe = (l: () => void) => {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
};

export function useInbox<T>(select: (s: InboxState) => T, readList = true): T {
  useEffect(() => { if (readList) start(); }, [readList]);
  const last = useRef<{ v: T } | null>(null);
  const read = () => {
    const v = select(state);
    if (last.current && same(last.current.v, v)) return last.current.v;
    last.current = { v };
    return v;
  };
  // the same read on a server render (a test's renderToStaticMarkup): the list as it is
  return useSyncExternalStore(subscribe, read, read);
}

/** Join startup's roster read before asking for an attention list. A known zero badge or an explicit
 *  absence of open handoffs avoids that read. Existing list and routed-item subscriptions stay live. */
export function useInboxRoster(id: string, need?: "badge" | "handoffs") {
  const roster = useRoster();
  const manager = roster?.managers.find((m) => m.id === id && m.online && !m.installing);
  const read = need === "badge" ? manager?.inbox_unread_needs_you === undefined
    : need === "handoffs" && manager?.inbox_has_open_handoffs !== false;
  useEffect(() => {
    if (!read || roster !== currentRoster()) return;
    const pending = initialRosterRead();
    if (!pending) return start();
    let live = true;
    void pending.then(() => {
      if (live && !currentRoster()) start();
    });
    return () => { live = false; };
  }, [read, roster]);
  return manager;
}

/** How many unread open items the inbox has (the sidebar's badge). */
export function useInboxBadge(readBadge = true): number | undefined {
  const scope = useScope("installed");
  const unread = useInboxRoster(scope.id, readBadge ? "badge" : undefined)?.inbox_unread_needs_you;
  // A loaded list also carries local optimistic marks. A partial page cannot stand in for the count.
  return useInbox((s) => s.loaded && !s.fullPending && !s.error ? badgeCount(scoped(s.items, scope)) : unread, false);
}

/** Tests only: back to an empty, unstarted list. */
export function resetInboxForTests() {
  state = EMPTY;
  historyNext.clear();
  groupNext.clear();
  routesAsked.clear();
  stopWatching?.();
  stopWatching = undefined;
  deferredRead = undefined;
  fullInbox = firstPage = false;
  activeList?.abort();
  activeList = undefined;
  inFlight = null;
  again = hinted = false;
  lastList = null;
  deltaRetry = undefined;
  pendingDone.clear();
  listsOut.clear();
  listSeq = 0;
  unsentReplies.clear();
  droppedChanges.clear();
  pendingHandoffs.clear();
}

// The list's state and the helpers that change it, for lib/inbox-more.ts only: the Inbox page's half, which loads with
// the page and the cards that act on an item rather than with the first screen.
export {
  type InboxState, state, set, patchItems, patchItem, listed, storedItem, keepStamp, withPending, replyHintsAfterRead,
  pendingDone, beginList, endList, putMark, settleMark, undoMarks, historyNext, routesAsked, pendingHandoffs,
};
