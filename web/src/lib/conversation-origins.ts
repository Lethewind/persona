// Where an assistant conversation comes from (docs/protocol/protocol.md "Origin of assistant chats", #3264): the user's own (the app, a
// channel's /new), or one the hub opened by itself (the inbox's AI twin, a scheduled task, conversation_new, a plugin's /agent…).
// The sidebar's "Recent" lists both (#5195), each of the latter with its group's mark (OriginMark); "All chats" filters by
// origin. Pure functions, tested without a DOM.
//
// What the first screen reads (the origins and their groups, labels and marks, who opened a chat, the sidebar's Recent)
// is in lib/conversation-origin-reads.ts, which this module re-exports; the rest here (the scheduled-task fallback for
// older hubs, the "All chats" filters and counts) loads with the pages that use it.
import { t } from "../i18n";
import { AUTO_ORIGINS, autoOrigin, EXTERNAL_ORIGINS, foldTitle } from "./conversation-origin-reads";
import type { AutoOrigin, OriginFilter, OriginTally, TaskChatFallback, TaskChatRun, TaskChatTask } from "./conversation-origin-reads";
import type { Session } from "./types";
export * from "./conversation-origin-reads";

/** Builds the scheduled-task fallback matcher from `GET /assistant/tasks` and `GET /assistant/runs`, matching iOS `AssistantTaskChats`:
 *  `run_session_id`, `last_session_id`, and run `session_id`s belong to scheduled tasks while `main` and any continued
 *  user chat (`task.session_id`) stay excluded; normalized task titles match older `MMDD | 定时 | <task name>` chats
 *  beyond the 200-run history. */
export function buildTaskChatFallback(
  tasks: readonly TaskChatTask[],
  runs: readonly TaskChatRun[] = [],
  main?: string,
): TaskChatFallback {
  const excluded = new Set<string>();
  const mainId = main?.trim();
  if (mainId) excluded.add(mainId);
  for (const task of tasks) {
    const continued = task.session_id?.trim();
    if (continued) excluded.add(continued);
  }
  const ids = new Set<string>();
  const titles = new Set<string>();
  for (const task of tasks) {
    const own = task.run_session_id?.trim();
    const continued = task.session_id?.trim();
    if (own && own !== mainId && own !== continued) ids.add(own);
    const last = task.last_session_id?.trim();
    if (last && !excluded.has(last)) ids.add(last);
    const name = task.title ? foldTitle(task.title) : "";
    if (name) titles.add(name);
  }
  for (const run of runs) {
    const sid = run.session_id?.trim();
    if (sid && !excluded.has(sid)) ids.add(sid);
  }
  return { ids, excluded, titles: [...titles] };
}

export const isAutoConversation = (
  s: Pick<Session, "origin"> & Partial<Pick<Session, "session_id" | "title">>,
  background?: string,
  taskChats?: TaskChatFallback,
) => autoOrigin(s, background, taskChats) !== undefined;

export function isContinuation(s: Pick<Session, "continued_from" | "title">): boolean {
  // Older hubs only identify these chats by their generated titles.
  return Boolean(s.continued_from) || /^(接上旧主对话|旧主对话(?:\s*·|$))/.test(s.title?.trim() ?? ""); // i18n-ignore
}

export const PRIMARY_ORIGIN_FILTERS = ["mine", "task", "all"] as const;

export function primaryOriginLabel(filter: (typeof PRIMARY_ORIGIN_FILTERS)[number]): string {
  if (filter === "mine") return t("assistant-conversations.origin_mine");
  if (filter === "task") return t("assistant-conversations.origin_task");
  return t("assistant-conversations.origin_all");
}

/** The filter of a `/history/<filter>` address; anything else is all of them. */
export function parseOriginFilter(v: string | undefined): OriginFilter {
  return v === "mine" || v === "external" || (AUTO_ORIGINS as readonly string[]).includes(v ?? "") ? (v as OriginFilter) : "all";
}

export function matchesOrigin(
  s: Pick<Session, "origin"> & Partial<Pick<Session, "session_id" | "title" | "continued_from">>,
  filter: OriginFilter,
  background?: string,
  taskChats?: TaskChatFallback,
): boolean {
  if (filter === "all") return true;
  const o = autoOrigin(s, background, taskChats);
  if (filter === "external") return (EXTERNAL_ORIGINS as readonly string[]).includes(o ?? "");
  return filter === "mine" ? o === undefined && !isContinuation({ title: s.title ?? "", continued_from: s.continued_from }) : o === filter;
}

const working = (s: Session) => s.state === "working" || s.status === "working" || !!s.starting;
const needsYou = (s: Session) => s.state === "needs_you";

function tally(list: readonly Session[]): OriginTally {
  return { count: list.length, working: list.filter(working).length, needsYou: list.filter(needsYou).length };
}

/** The automatic conversations (not archived, not the main one) by group, only the groups that have any, in the
 *  sidebar's order, and all of them together. */
export function autoConversations(
  conversations: readonly Session[],
  main: string | undefined,
  background?: string,
  taskChats?: TaskChatFallback,
): { total: OriginTally; groups: (OriginTally & { origin: AutoOrigin })[] } {
  const auto = conversations.filter((c) => c.session_id !== main && !c.archived && isAutoConversation(c, background, taskChats));
  const groups = AUTO_ORIGINS.map((origin) => ({ origin, ...tally(auto.filter((c) => autoOrigin(c, background, taskChats) === origin)) })).filter((g) => g.count > 0);
  return { total: tally(auto), groups };
}
