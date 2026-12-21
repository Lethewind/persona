// The part of lib/conversation-origins.ts the first screen reads (docs/protocol/protocol.md "Origin of assistant chats",
// #3264): the origins and their groups, each group's label and mark, who opened a chat (an external source, an aside),
// the scheduled-task chats' title match, and the sidebar's Recent (#5195). lib/conversation-origins.ts re-exports it and
// keeps what only the pages that filter and count chats use. Pure functions, tested without a DOM.
import { t } from "../i18n";
import type { IconName } from "../ui/icons";
import type { BrandId } from "./connectors";
import { byConversationOrder } from "./conversation-order";
import { byTime } from "./times";
import type { AssistantInfo, Item, Session } from "./types";

/** The sidebar's groups of automatic conversations, in its order; `other` is any origin this page doesn't know. */
export const AUTO_ORIGINS = ["inbox", "task", "lark_agent", "spawned", "extension", "other"] as const;
export type AutoOrigin = (typeof AUTO_ORIGINS)[number];

/** What "All chats" can be filtered to: everything, the user's own, one group of automatic ones, or every chat an
 *  external source opened (`external`: Lark /agent's and other extensions', EXTERNAL_ORIGINS; the phone tab bar's
 *  Channel chats, lib/phone-nav.ts). */
export type OriginFilter = "all" | "mine" | "external" | AutoOrigin;

const USER_ORIGINS = new Set(["", "user", "channel"]);

/** Fixed hub title kind for scheduled-task chats (docs/protocol/protocol.md "Origin of assistant chats"). */
const TASK_TITLE_KIND = "定时"; // i18n-ignore: hub fixed scheduled-task title kind

/** Minimal scheduled-task fields needed to recognize a task's own chats on a hub that sends no `origin` (#25038, iOS AssistantTaskChats). */
export interface TaskChatTask {
  id: string;
  title?: string;
  session_id?: string;
  run_session_id?: string;
  last_session_id?: string;
}

/** Minimal run-history fields needed to recognize a task's own chats on a hub that sends no `origin` (#25038, iOS AssistantTaskChats). */
export interface TaskChatRun {
  ref_id?: string;
  session_id?: string;
}

/** Older-hub fallback mapping of scheduled tasks' own chats, used only when `Session.origin` is absent (#25038, iOS AssistantTaskChats). */
export interface TaskChatFallback {
  ids: ReadonlySet<string>;
  excluded: ReadonlySet<string>;
  titles: readonly string[];
}

export const foldTitle = (s: string) => s.trim().normalize("NFKC").toLowerCase();

function matchesTaskChatTitle(title: string | undefined, titles: readonly string[]): boolean {
  if (!title || !titles.length) return false;
  const m = /^\d{4}\s*\|\s*([^|]+?)\s*\|\s*(.+)$/.exec(title.trim());
  if (!m || m[1].trim() !== TASK_TITLE_KIND) return false;
  const topic = foldTitle(m[2]);
  if (!topic) return false;
  return titles.some((name) => name === topic || name.startsWith(topic) || topic.startsWith(name));
}

/** Whether a conversation without a hub `origin` is recognized as a scheduled task's own chat by the fallback list. */
export function isFallbackTaskChat(
  s: Partial<Pick<Session, "session_id" | "title">>,
  fallback: TaskChatFallback | undefined,
): boolean {
  if (!fallback) return false;
  const sid = s.session_id?.trim();
  if (sid && fallback.excluded.has(sid)) return false;
  if (sid && fallback.ids.has(sid)) return true;
  return matchesTaskChatTitle(s.title, fallback.titles);
}

/** True when at least one listed non-main, non-background, non-aside conversation lacks a hub `origin` and therefore
 *  needs the scheduled-task fallback lookup (#25038). Modern hubs that stamp `origin` on every row return false. */
export function needsTaskChatFallback(
  conversations: readonly Pick<Session, "origin" | "session_id">[],
  main?: string,
  background?: string,
): boolean {
  for (const c of conversations) {
    if (!c.session_id || c.session_id === main || (background && c.session_id === background)) continue;
    if (isAside(c)) continue;
    if (!c.origin?.trim()) return true;
  }
  return false;
}

/** The origin of a Persona conversation's side chat (lib/side-chat.ts): read-only, folded under the conversation it was
 *  asked from, and in no list of conversations (Recent, All chats, search): only in that one's Side sessions panel. */
export const ASIDE_ORIGIN = "aside";

/** A Persona conversation's side chat (`origin: "aside"`). */
export function isAside(s: Pick<Session, "origin"> & { assistant?: boolean } | undefined): boolean {
  return Boolean(s && s.assistant !== false && s.origin === ASIDE_ORIGIN);
}

/** The automatic group a conversation is in; undefined for the user's own (an older hub says nothing: falls back to
 *  `taskChats` when supplied, matching iOS `AutoConversations.source(of:tasks:)`, #25038).
 *  `background`: the background supervisor's id (lib/background-supervisor.ts, #5082). That conversation is with the
 *  scheduled tasks' whatever origin its row carries: never one of the user's own. */
export function autoOrigin(
  s: Pick<Session, "origin"> & Partial<Pick<Session, "session_id" | "title">>,
  background?: string,
  taskChats?: TaskChatFallback,
): AutoOrigin | undefined {
  if (background && s.session_id === background) return "task";
  const o = s.origin?.trim() ?? "";
  if (o === "") return isFallbackTaskChat(s, taskChats) ? "task" : undefined;
  if (USER_ORIGINS.has(o)) return undefined;
  return (AUTO_ORIGINS as readonly string[]).includes(o) ? (o as AutoOrigin) : "other";
}

export function originLabel(o: AutoOrigin): string {
  return t(`assistant-conversations.origin_${o}`);
}

/** What a row's origin mark is named (#5195): where an external conversation came from ("From Lark /agent"), else its
 *  group's name, as All chats' filter for it says it. */
export function originMarkLabel(o: AutoOrigin): string {
  return (EXTERNAL_ORIGINS as readonly string[]).includes(o) ? externalFrom(o as ExternalOrigin) : originLabel(o);
}

/** The words for an origin's mark and the line under the opening message: "From <name>" while the mark draws the icon of
 *  the extension `name` names (#10358, OriginMark's `onName`), else the origin's own (originMarkLabel). */
export function openerFrom(o: AutoOrigin, name: string | undefined): string {
  return name ? t("chat-segmentview.from", { name }) : originMarkLabel(o);
}

/** Each group's mark (OriginMark), on the rows of the conversations in it: the sidebar's and All chats' (#5195). */
export const ORIGIN_ICON: Record<AutoOrigin, IconName> = { inbox: "inbox", task: "clock", lark_agent: "at", spawned: "fork", extension: "extension", other: "more" };
/** A group with a brand of its own draws its mark instead of the icon (#3758). */
export const ORIGIN_BRAND: Partial<Record<AutoOrigin, BrandId>> = { lark_agent: "lark" };

/** The conversations an extension opened (#3758): Lark /agent's and any other extension's. */
export const EXTERNAL_ORIGINS = ["lark_agent", "extension"] as const;
export type ExternalOrigin = (typeof EXTERNAL_ORIGINS)[number];

/** The extension that opened an external conversation, by id (#10358): its `opened_by`, else its `origin_ref`, which for
 *  these two origins is that extension too (the hub's start notes both, server/internal/assistant/start.go
 *  requestOrigin); undefined for any other origin and for one nobody noted (a conversation the backfill judged). */
export function openerOf(origin: string | undefined, s: Pick<Session, "opened_by" | "origin_ref"> | undefined): string | undefined {
  if (!(EXTERNAL_ORIGINS as readonly string[]).includes(origin ?? "")) return undefined;
  return s?.opened_by?.trim() || s?.origin_ref?.trim() || undefined;
}

/** Where an external conversation came from, by its origin with the spaces trimmed; undefined for every other one (the
 *  user's own, a channel's /new, the inbox's, a task's, one spawned from a chat, an origin this page doesn't know). */
export function externalOrigin(s: Pick<Session, "origin"> | undefined): ExternalOrigin | undefined {
  const o = s?.origin?.trim() ?? "";
  return (EXTERNAL_ORIGINS as readonly string[]).includes(o) ? (o as ExternalOrigin) : undefined;
}

/** "From Lark /agent", "From an extension": under the message it was opened with, and the name of its mark on a row. */
export function externalFrom(o: ExternalOrigin): string {
  return o === "extension" ? t("assistant-conversations.from_extension") : t("chat-segmentview.from", { name: originLabel(o) });
}

/** The message an external conversation was opened with: its first user message (lib/turns.ts's rule: a text, or a
 *  picture that is not a tool's), with where it came from. Only once the loaded items reach the conversation's start: while
 *  earlier ones are still to load (`hasMore`), the first one loaded is not the first. */
export function externalOpening(s: Pick<Session, "origin"> | undefined, items: readonly Pick<Item, "id" | "role" | "kind" | "tool_use_id">[], hasMore: boolean): { id: string; origin: ExternalOrigin } | undefined {
  const origin = externalOrigin(s);
  if (!origin || hasMore) return undefined;
  const first = items.find((i) => i.role === "user" && (i.kind === "text" || (i.kind === "image" && !i.tool_use_id)));
  return first ? { id: first.id, origin } : undefined;
}

/** How a set of conversations stands, for a folded row: how many, how many run, how many wait for the user. */
export interface OriginTally {
  count: number;
  working: number;
  needsYou: number;
}

/** The sidebar's "Recent" under Persona chats (#4873, #5195), newest first: every conversation whoever opened it (the
 *  user, Lark /agent, the inbox…; a row says which with its origin's mark) except the main one, the leaders (常驻,
 *  listed above it), the archived ones, the hub's built-in background supervisor (`background`, its id: listed with the
 *  scheduled tasks' chats in "All chats" only, #4927) and the scheduled tasks' own chats (#6228: those have their own
 *  entry on Scheduled Tasks and stay in "All chats", so they no longer crowd Recent), by last activity (equal times by
 *  id, as iOS). The sidebar shows the first ones (lib/sidebar-recent.ts, #5146). `withTasks`: the user's "Show scheduled
 *  task chats" (#8324, `assistant.recent_task_chats`) brings the background supervisor and the tasks' chats back, by time. */
export function recentConversations(
  conversations: readonly Session[],
  main: string | undefined,
  leaders: readonly string[],
  background?: string,
  withTasks = false,
  order?: readonly string[],
  timeOf: (c: Session) => string | undefined = (c) => c.updated_at,
  excluded?: readonly string[] | ReadonlySet<string>,
  compare?: (a: Session, b: Session) => number,
  taskChats?: TaskChatFallback,
): Session[] {
  const lead = new Set(leaders);
  if (excluded) for (const id of excluded) lead.add(id);
  const byRecent = compare ?? ((a: Session, b: Session) =>
    byTime(timeOf(b), timeOf(a)) || (a.session_id < b.session_id ? -1 : a.session_id > b.session_id ? 1 : 0));
  const recent = conversations
    .filter((c) => c.session_id !== main && !lead.has(c.session_id) && !c.archived
      && (withTasks || (!(background && c.session_id === background) && autoOrigin(c, background, taskChats) !== "task")))
    .sort(byRecent);
  // Active time-bucket sorting takes precedence over any saved manual conversation order.
  return compare ? recent : byConversationOrder(recent, order);
}

/** Whether a session row belongs to the assistant page's answer (#31841). Rows on the answer's own machine keep the
 *  original single-machine rule unchanged. A row on another computer is released only when both the answer and the row
 *  carry the same stamped manager; if either manager is missing the machine rule decides, so unmarked older hubs and
 *  fixtures stay isolated per machine. An empty-string machine id is a real "no machine" answer and still goes through
 *  the manager check; only a fixture that omits machine_id entirely (undefined) with no manager keeps the blanket
 *  fallback. */
export function rowBelongsToAssistant(
  assistant: Partial<Pick<AssistantInfo, "machine_id" | "manager">>,
  row: Pick<Session, "machine_id" | "manager">,
): boolean {
  const host = assistant.machine_id?.trim();
  const machine = row.machine_id?.trim() || host || "";
  if (host === undefined ? !assistant.manager?.trim() : Boolean(host) && machine === host) return true;
  const manager = assistant.manager?.trim();
  const rowManager = row.manager?.trim();
  return Boolean(manager && rowManager && manager === rowManager);
}

/** How many of the held answer's conversations the hub's sidebar total (`assistant_settings` `sidebar`, #29131) counts,
 *  counted as the hub counts them (server/internal/assistant/sidebar Count): each id once, the main conversation too,
 *  none archived, deleted, introduced by an agent, a side chat, a space's or another manager's. A pushed total above it
 *  says the hub lists a conversation this answer does not hold (#31841). */
export function heldChatCount(assistant: Pick<AssistantInfo, "conversations"> & Partial<Pick<AssistantInfo, "manager">>): number {
  const ids = new Set<string>();
  for (const c of assistant.conversations) {
    if (c.assistant === false || c.archived || c.deleted || c.agent_introduced || c.listed_in_agents || c.space || isAside(c)) continue;
    if (c.manager && assistant.manager && c.manager !== assistant.manager) continue;
    ids.add(c.session_id);
  }
  return ids.size;
}

/** The assistant's conversations in `rows` (its machine's, as the session list or a push brings them) that the held
 *  answer of GET /api/v1/assistant does not list (#10190): one made elsewhere while the page is open (an integration's
 *  POST /api/v1/assistant/conversations, a chat started on the phone), or the background supervisor the hub made or
 *  replaced since (#5082). Not the main conversation or the named background supervisor, and none the answer leaves out
 *  anyway (archived, deleted, another space's). Only reading the answer again brings such a conversation into Recent
 *  and All chats with everything it gives one (lib/store.ts does, once for each). */
export function unlistedConversations(
  assistant: Pick<AssistantInfo, "main" | "background_supervisor" | "conversations"> & Partial<Pick<AssistantInfo, "machine_id" | "manager">>,
  rows: readonly Session[],
): string[] {
  const candidates = rows.filter((s) => s.assistant && !s.archived && !s.deleted && !s.space && !s.agent_introduced && !s.listed_in_agents && !s.is_subagent && !isAside(s));
  if (!candidates.length) return [];
  const host = assistant.machine_id?.trim() ?? "";
  const machineOf = (row: Session) => row.machine_id?.trim() || host;
  const key = (machine: string, id: string) => `${machine}\u0000${id}`;
  const listed = new Set(assistant.conversations.map((c) => key(machineOf(c), c.session_id)));
  return candidates.filter((s) => {
    const machine = machineOf(s);
    return rowBelongsToAssistant(assistant, s) && s.session_id !== assistant.main && s.session_id !== assistant.background_supervisor &&
      !listed.has(key(machine, s.session_id));
  }).map((s) => s.session_id);
}
