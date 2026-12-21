// Canonical real-title resolution for approval / "Needs you" interactions: prefers a real
// direction name, conversation/session title, or linked to-do title over empty or generic
// placeholders such as "Persona", while respecting manager scope and privacy boundaries.
import { baseName } from "./format";
import { chosenManager, sameManager } from "./manager-choice";
import type { Todo } from "./todos";
import type { AssistantInfo, Interaction, Session } from "./types";

const ISOLATED_CWD_RE = /(?:^|[/\\])\.persona[^/\\]*[/\\](?:health(?:-[^/\\]+)?|tracks)(?:[/\\]|$)/i;

function isIsolatedCwd(cwd: string | undefined): boolean {
  return Boolean(cwd && ISOLATED_CWD_RE.test(cwd));
}

/** Whether a raw interaction/session title is blank or a generic placeholder rather than a real title. */
export function isGenericInteractionTitle(title: string | undefined): boolean {
  const value = title?.trim() ?? "";
  if (!value || value === ".") return true;
  const lower = value.toLowerCase();
  return lower === "persona" || lower === "claude code" || lower === "assistant";
}

/** Trimmed title when it carries a real non-generic name, else "". */
export function realInteractionTitle(title: string | undefined): string {
  const value = title?.trim() ?? "";
  return isGenericInteractionTitle(value) ? "" : value;
}

export interface InteractionTitleContext {
  sessions?: Record<string, Session[]>;
  sessionSummaries?: readonly Session[];
  assistant?: AssistantInfo | null;
  todos?: readonly Todo[];
  directionName?: string;
  directionNames?: ReadonlyMap<string, string>;
  session?: Session;
}

type RequestSource = Pick<Interaction, "machine_id" | "session_id" | "manager" | "cwd" | "private" | "secret"> & Pick<Session, "space">;

// A summary, an open chat and the assistant's conversation can carry different parts of the same
// session. Title precedence must never let an incomplete row override another row's privacy signal.
export function interactionTitleSources(source: RequestSource, ctx: InteractionTitleContext) {
  const { machine_id: mid, session_id: sid, manager } = source;
  const matches = (s: Session) => s.session_id === sid && s.machine_id === mid && sameManager(s.manager, manager);
  const exact = ctx.session && matches(ctx.session) ? ctx.session : undefined;
  const chat = ctx.sessions?.[mid]?.find(matches);
  const summary = ctx.sessionSummaries?.find(matches);
  const assistant = ctx.assistant;
  const conversation = assistant && sameManager(assistant.manager, manager)
    ? assistant.conversations.find((c) => c.session_id === sid && (c.machine_id || assistant.machine_id) === mid
      && sameManager(c.manager ?? assistant.manager, manager))
    : undefined;
  const isolated = source.private || source.secret || [source, exact, chat, summary, conversation].some(
    (s) => s?.space === "health" || isIsolatedCwd(s?.cwd),
  );
  return { isolated, conversation, session: exact ?? chat ?? summary };
}

/**
 * Resolves a real non-generic title (direction > conversation/session > linked to-do) when
 * `ix.session_title` is empty or generic (e.g. "Persona"). Returns "" when `ix` already has a
 * real title, when `ix` is private/isolated/hidden/main, or when no real title is available.
 */
export function resolveInteractionFallbackTitle(ix: Interaction, ctx: InteractionTitleContext): string {
  if (realInteractionTitle(ix.session_title) || !ix.session_id) return "";
  const sid = ix.session_id;
  const mid = ix.machine_id;
  const assistant = ctx.assistant ?? null;
  const sameAssistant = Boolean(assistant && sameManager(ix.manager, assistant.manager));
  const isMain = Boolean(sameAssistant && assistant?.main && sid === assistant.main);
  const { isolated, conversation: conv, session: row } = interactionTitleSources(ix, ctx);
  if (isolated || row?.hidden_by_directory || isMain) return "";

  // 1. Canonical direction name (when scoped to the current manager).
  const sameChosen = sameManager(ix.manager, chosenManager() ?? undefined);
  const dir = sameChosen ? realInteractionTitle(ctx.directionName ?? ctx.directionNames?.get(sid)) : "";
  if (dir) return dir;

  // 2. Real conversation / session title.
  const convTitle = realInteractionTitle(conv?.title);
  if (convTitle) return convTitle;
  const sessTitle = realInteractionTitle(row?.title);
  if (sessTitle) return sessTitle;

  // 3. Linked to-do / task title.
  const taskTitle = realInteractionTitle(ix.task_title) || realInteractionTitle(row?.todo?.title);
  if (taskTitle) return taskTitle;
  const todo = ctx.todos?.find((td) =>
    sameManager(td.manager, ix.manager) &&
    td.agents?.some((a) => a.machine_id === mid && a.session_id === sid && !a.released_at),
  );
  const todoTitle = realInteractionTitle(todo?.title);
  if (todoTitle) return todoTitle;

  // 4. Only when session_title is genuinely empty (not generic "Persona"), allow verified non-isolated row cwd basename.
  if (!(ix.session_title?.trim())) return realInteractionTitle(baseName(row?.cwd));
  return "";
}

/**
 * Display title for an interaction: prefers a real non-generic `session_title`, then a privacy-gated
 * resolved fallback title. For private, isolated, or generic non-empty placeholder titles (such as
 * "Persona") with no gated fallback, never leaks `task_title` or `cwd`.
 */
export function displayInteractionTitle(ix: Interaction, fallbackTitle?: string, defaultFallback = "Persona"): string {
  const own = realInteractionTitle(ix.session_title);
  if (own) return own;
  const raw = ix.session_title?.trim() ?? "";
  if (ix.private || isIsolatedCwd(ix.cwd)) return raw || defaultFallback;
  const resolved = realInteractionTitle(fallbackTitle);
  if (resolved) return resolved;
  if (raw) return raw;
  const dir = realInteractionTitle(baseName(ix.cwd));
  if (dir) return dir;
  return defaultFallback;
}
