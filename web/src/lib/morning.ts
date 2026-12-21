// Overview as the morning glance before work (docs/web/web.md "Overview"): what got done since yesterday and what did not
// go through, what to follow up, what today holds. All of it is what the hub already sends: the briefing routines' `brief`
// (docs/protocol/protocol.md, `facts` routines), the main chat's Today card, the to-dos and the routines. Home lists pending
// requests separately before passing ordinary follow-ups to followRows.
import type { BriefBody, FeedItem, TodayBody } from "./feed";
import type { Task } from "./routines";
import type { WaitReason } from "./state-labels";
import type { Todo, TodoStatus } from "./todos";

const DAY_MS = 86_400_000;

/** The conversations the briefing routines (`facts`: the morning and evening ones) write their `brief` into, the one
 *  that ran last first: the routine's own chat, or the chat it posts into. */
export function briefConversations(tasks: readonly Task[]): string[] {
  const out: string[] = [];
  for (const task of [...tasks].filter((x) => x.facts).sort((a, b) => (b.last_run ?? "").localeCompare(a.last_run ?? ""))) {
    const conversation = task.session_id || task.run_session_id;
    if (conversation && !out.includes(conversation)) out.push(conversation);
  }
  return out;
}

/** The newest `brief` of the last day in these feeds; none when no briefing ran since (it is off, or not yet today). */
export function latestBrief(feeds: readonly (readonly FeedItem[] | undefined)[], now: number): BriefBody | undefined {
  let best: FeedItem | undefined;
  for (const feed of feeds) {
    for (const it of feed ?? []) {
      if (it.kind !== "brief" || !it.body || now - Date.parse(it.at) > DAY_MS) continue;
      if (!best || it.at > best.at) best = it;
    }
  }
  return best?.body as BriefBody | undefined;
}

export type RecapRow = { key: string; ok: boolean; title: string; at?: string; why?: string };

/** Since yesterday, newest first: the to-dos the brief says were done and what did not go through (a routine, a task's
 *  start). Without a brief, the Today card's: what was done (no times there) and what failed. */
export function recapRows(brief: BriefBody | undefined, today: TodayBody | undefined): RecapRow[] {
  const done: RecapRow[] = brief ? brief.done.map((x) => ({ key: `done:${x.id}`, ok: true, title: x.title, at: x.at })) : (today?.done ?? []).map((x) => ({ key: `done:${x.id}`, ok: true, title: x.title }));
  const failed: RecapRow[] = (brief?.failed ?? today?.failed ?? []).map((x) => ({ key: `failed:${x.kind}:${x.id}:${x.at}`, ok: false, title: x.title, at: x.at, why: x.why?.trim() || undefined }));
  return [...done, ...failed].sort((a, b) => (b.at ?? "").localeCompare(a.at ?? ""));
}

export type Due = "overdue" | "today" | "soon" | "later";

/** A to-do's due day against today, in the browser's time zone: `due_date` is a day, `due_at` a moment. */
export function dueOf(todo: Pick<Todo, "due_at" | "due_date">, now: Date): { day: Date; due: Due } | undefined {
  const at = todo.due_at ? new Date(todo.due_at) : todo.due_date ? new Date(`${todo.due_date}T00:00:00`) : undefined;
  if (!at || Number.isNaN(at.getTime())) return undefined;
  const start = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  const day = new Date(at.getFullYear(), at.getMonth(), at.getDate());
  const days = Math.round((day.getTime() - start) / DAY_MS);
  return { day: at, due: days < 0 ? "overdue" : days === 0 ? "today" : days <= 3 ? "soon" : "later" };
}

/** `hint` / `madeOn`: what tells it from another row of the same title (its direction or project, else the day it was
 *  made); the rows are the owner's own to-dos, so two of one name are both shown, never merged. */
export type FollowRow = { todo: Todo; status: TodoStatus; wait?: WaitReason; due?: Due; dueDay?: Date; hint?: string; madeOn?: Date };
/** `moreOverdue`: the open overdue to-dos the list has no place for, overdue for more than a week or beyond MAX_OVERDUE:
 *  one line says how many and opens just them, so none goes out of sight (2026-12-01). */
export type FollowList = { rows: FollowRow[]; moreOverdue: Todo[] };

/** Overdue longer than this is not something to follow up this morning but a backlog to clear (2026-12-01 feedback). */
export const STALE_AFTER_DAYS = 7;
/** Of the list's places, at most this many go to overdue to-dos; the rest to what is due today or soon and what waits. */
export const MAX_OVERDUE = 3;
/** Without a due day only these are the owner's to follow up: handed back to them, or waiting on someone. */
const FOLLOW: readonly TodoStatus[] = ["follow_up", "waiting"];

const daysLate = (day: Date, now: Date) => Math.round((new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime() - new Date(day.getFullYear(), day.getMonth(), day.getDate()).getTime()) / DAY_MS);

/** What to follow up this morning, the most pressing first: overdue to-dos of the last week (the latest first, at most
 *  MAX_OVERDUE), then those due today and in the next three days, then those handed back or waiting on someone. A to-do
 *  overdue for longer, or one more overdue than the list takes, is counted in `moreOverdue` instead; one not started
 *  without a due day is not a follow-up at all. Needs you is the main chat's, and To-dos lists the rest. */
export function followRows(tasks: readonly { todo: Todo; status: TodoStatus; wait?: WaitReason }[], now: Date, max = 6): FollowList {
  const overdue: FollowRow[] = [];
  const rest: FollowRow[] = [];
  const stale: Todo[] = [];
  for (const { todo, status, wait } of tasks) {
    if (todo.done_at) continue;
    const due = dueOf(todo, now);
    const row: FollowRow = { todo, status, wait, due: due?.due, dueDay: due?.day };
    if (due?.due === "overdue") {
      if (daysLate(due.day, now) > STALE_AFTER_DAYS) stale.push(todo);
      else overdue.push(row);
    } else if (due && due.due !== "later") rest.push(row);
    else if (FOLLOW.includes(status)) rest.push(row);
  }
  // overdue: the one due last first (yesterday's before last week's); the rest by how soon, then by due day
  overdue.sort((a, b) => (b.dueDay?.getTime() ?? 0) - (a.dueDay?.getTime() ?? 0));
  const rank = (r: FollowRow) => (r.due === "today" ? 0 : r.due === "soon" ? 1 : r.due === "later" ? 2 : 3);
  rest.sort((a, b) => rank(a) - rank(b) || (a.dueDay?.getTime() ?? 0) - (b.dueDay?.getTime() ?? 0));
  const rows = [...overdue.slice(0, MAX_OVERDUE), ...rest].slice(0, max);
  return { rows: withHints(rows), moreOverdue: [...overdue.slice(MAX_OVERDUE).map((r) => r.todo), ...stale] };
}

/** Rows whose title another shown row shares get what tells them apart: the direction's name, else the project, else the
 *  day it was made. */
function withHints(rows: FollowRow[]): FollowRow[] {
  const titles = new Map<string, number>();
  for (const r of rows) titles.set(r.todo.title, (titles.get(r.todo.title) ?? 0) + 1);
  return rows.map((r) => {
    if ((titles.get(r.todo.title) ?? 0) < 2) return r;
    const hint = r.todo.effective_direction_name?.trim() || r.todo.project?.trim();
    if (hint) return { ...r, hint };
    const made = new Date(r.todo.created_at);
    return Number.isNaN(made.getTime()) ? r : { ...r, madeOn: made };
  });
}

export type AgendaRow = {
  key: string;
  kind: "meeting" | "todo" | "routine";
  title: string;
  /** When it starts; none for an all-day to-do. */
  at?: Date;
  end?: Date;
  /** A routine that ran today: how it went. */
  ran?: string;
  phase?: string;
  id?: string;
};

const sameDay = (a: Date, b: Date) => a.getFullYear() === b.getFullYear() && a.getMonth() === b.getMonth() && a.getDate() === b.getDate();
const at = (iso?: string | null) => {
  const d = iso ? new Date(iso) : undefined;
  return d && !Number.isNaN(d.getTime()) ? d : undefined;
};

/** Today: the meetings on the main chat's Today card (Lark's), the to-dos due today and the routines that run today, by
 *  time (all-day to-dos first). A routine that runs every few minutes is not an event of the day and is left out. */
export function agendaRows(today: TodayBody | undefined, todos: readonly Todo[], tasks: readonly Task[], now: Date): AgendaRow[] {
  const rows: AgendaRow[] = [];
  for (const m of today?.meetings ?? []) {
    const start = at(m.start);
    if (start && sameDay(start, now)) rows.push({ key: `meeting:${m.start}:${m.title}`, kind: "meeting", title: m.title, at: start, end: at(m.end) });
  }
  for (const todo of todos) {
    if (todo.done_at || dueOf(todo, now)?.due !== "today") continue;
    rows.push({ key: `todo:${todo.id}`, kind: "todo", title: todo.title, at: todo.due_at ? at(todo.due_at) : undefined, id: todo.id });
  }
  for (const task of tasks) {
    if (task.repeat === "interval") continue;
    const last = at(task.last_phase_at ?? task.last_run);
    if (last && sameDay(last, now)) rows.push({ key: `ran:${task.id}`, kind: "routine", title: task.title, at: last, ran: task.last_status, phase: task.last_phase, id: task.id });
    const next = task.enabled ? at(task.next_run) : undefined;
    if (next && sameDay(next, now) && next > now) rows.push({ key: `next:${task.id}`, kind: "routine", title: task.title, at: next, id: task.id });
  }
  return rows.sort((a, b) => (a.at?.getTime() ?? -1) - (b.at?.getTime() ?? -1));
}
