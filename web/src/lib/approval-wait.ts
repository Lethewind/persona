// Whether a tool step is still blocked on an approval card; whether a finished result was an approval denial is in
// lib/approval-denied.ts.
// The step row uses these to show a waiting/denied state instead of a completed "Ran" check (#27785, review r1).
import type { Interaction, Item } from "./types";

interface CallRef {
  machineId?: string;
  sessionId: string;
  /** The runtime transcript call id (Claude Code's tool_use id), when the step has one. */
  toolUseId?: string;
  /** The normalized command for older cards that do not carry a tool_use id. */
  command?: string;
  /** Whether the call already has a result item (i.e. it has finished). */
  hasResult: boolean;
}

function cardCommand(ix: Interaction): string {
  return commandFromToolInput(ix.tool_input ?? {});
}

/** Normalize a Bash/exec tool input's command or cmd (string or argv array). */
export function commandFromToolInput(input: Record<string, unknown>): string {
  const value = input.command ?? input.cmd;
  if (Array.isArray(value)) return value.map((v) => String(v)).join(" ").trim();
  return typeof value === "string" ? value.trim() : "";
}

/** True when a pending permission card is the one that raised this specific tool call.
 *
 *  A result item means the call has finished, so it is never still waiting (even if the card has not yet left the
 *  pending store: the denial/error is reported from the result). IDs are compared only when both the card and the call
 *  carry one. When an id is missing on either side we fall back to the command, but only for an unfinished call: a
 *  completed row with the same command is a duplicate, not this card. */
export function interactionAwaitsCall(ix: Interaction, ref: CallRef): boolean {
  if (ix.kind !== "permission" || ix.session_id !== ref.sessionId) return false;
  if (ref.machineId && ix.machine_id !== ref.machineId) return false;
  if (ref.hasResult) return false;
  const ixId = ix.tool_use_id;
  const callId = ref.toolUseId;
  if (ixId && callId) return ixId === callId;
  const command = ref.command?.trim();
  return Boolean(command) && cardCommand(ix) === command;
}

/** A candidate tool call when resolving a command-only card across several identical commands. */
export interface CallCandidate {
  toolUseId?: string;
  command?: string;
  hasResult: boolean;
  /** Stable occurrence order within the transcript. */
  order?: number;
  /** The call's timestamp (ISO), for order disambiguation. */
  useTs?: string;
}

/** Resolve the single call a card refers to among a session's calls. A finished call is never selected. ID cards
 *  resolve by exact id among unfinished calls, falling back to the command when the candidate lacks an id. A
 *  command-only card ignores completed calls; with several identical unfinished calls it applies a deterministic
 *  policy (rank by start timestamp then occurrence order, prefer the latest at or before the card, otherwise the
 *  latest overall; equal timestamps break by order), so the choice is stable rather than arbitrary. */
export function resolveAwaitingCall<T extends CallCandidate>(
  ix: Interaction,
  calls: readonly T[],
  options: { includeFinished?: boolean } = {},
): T | null {
  if (ix.kind !== "permission") return null;
  // By default a finished call is never a waiting target. Assignment passes includeFinished so the deterministic
  // identity stays pinned to the same call across its live -> finished transition instead of jumping to a sibling.
  const pool0 = options.includeFinished ? calls : calls.filter((c) => !c.hasResult);
  if (ix.tool_use_id) {
    const byId = pool0.filter((c) => c.toolUseId === ix.tool_use_id);
    if (byId.length === 1) return byId[0]!;
  }
  const command = cardCommand(ix);
  if (!command) return null;
  // Command fallback covers an id-less card, or a card whose id is absent on the call side. When both sides carry an
  // id they must be equal; a different-id call with the same command is not this card.
  const matches = pool0
    .filter((c) => (c.command ?? "").trim() === command)
    .filter((c) => !ix.tool_use_id || !c.toolUseId || c.toolUseId === ix.tool_use_id)
    .map((c, order) => ({ c, order: c.order ?? order }))
    .sort((a, b) => {
      const ta = Date.parse(a.c.useTs ?? "") || 0;
      const tb = Date.parse(b.c.useTs ?? "") || 0;
      if (ta !== tb) return ta - tb;
      return a.order - b.order;
    });
  if (matches.length === 0) return null;
  if (matches.length === 1) return matches[0]!.c;
  // Several identical in-flight calls: choose the latest one that started at or before the card; if none is at or
  // before it (e.g. the card timestamp is missing or predates every call), take the latest overall.
  const cardAt = Date.parse(ix.created_at ?? "") || 0;
  const atOrBefore = matches.filter(({ c }) => (Date.parse(c.useTs ?? "") || 0) <= cardAt);
  const pool = atOrBefore.length ? atOrBefore : matches;
  return pool[pool.length - 1]!.c;
}

/** A tool call candidate carrying the stable key the UI row is keyed by. */
export interface AwaitingStepCandidate extends CallCandidate {
  /** Stable row/step identity (the tool_use id when present, else the step id). */
  key: string;
}

/** The waiting set when nothing waits: one object, so a context that carries it does not change. */
export const NO_AWAITING: ReadonlySet<string> = new Set<string>();

/** `previous` when it holds the same keys as `next`, so readers of the set see a change only when there is one. */
export function reuseAwaiting(previous: ReadonlySet<string>, next: ReadonlySet<string>): ReadonlySet<string> {
  if (next.size === 0) return NO_AWAITING;
  if (previous.size !== next.size) return next;
  for (const key of next) if (!previous.has(key)) return next;
  return previous;
}

/** Assign every pending permission card to at most one tool step, one-to-one. ID cards are assigned first (exact and
 *  unique); command-only cards then take their deterministic candidate (timestamp/order policy in
 *  {@link resolveAwaitingCall}), skipping steps another card already claimed. Identity is resolved over finished calls
 *  too so a card stays pinned to the call it picked when that call receives its result; a finished choice is claimed but
 *  not added to the waiting set (the row renders its result instead of transferring to an identical sibling). When
 *  `scope` is given, only cards for that session/machine are considered. Returns the set of step keys that should show
 *  waiting. */
export function assignAwaitingSteps(
  interactions: readonly Interaction[],
  candidates: readonly AwaitingStepCandidate[] | (() => readonly AwaitingStepCandidate[]),
  scope?: { mid?: string; sid?: string },
): Set<string> {
  const awaiting = new Set<string>();
  const cards = interactions.filter((ix) => {
    if (ix.kind !== "permission") return false;
    if (scope?.sid && ix.session_id !== scope.sid) return false;
    if (scope?.mid && ix.machine_id !== scope.mid) return false;
    return true;
  });
  if (!cards.length) return awaiting;
  const steps = typeof candidates === "function" ? candidates() : candidates;
  const claimed = new Set<string>();
  // ID-bearing cards anchor the exact matches first; command-only cards resolve the remaining candidates.
  const ordered = [...cards].sort((a, b) => Number(Boolean(b.tool_use_id)) - Number(Boolean(a.tool_use_id)));
  for (const ix of ordered) {
    const available = steps.filter((s) => !claimed.has(s.key));
    // Resolve identity over finished calls as well (see doc): pin the card, but only a live call is "waiting".
    const chosen = resolveAwaitingCall(ix, available, { includeFinished: true }) as AwaitingStepCandidate | null;
    if (!chosen?.key) continue;
    claimed.add(chosen.key);
    if (!chosen.hasResult) awaiting.add(chosen.key);
  }
  return awaiting;
}

/** Minimal tool-step shape needed to build assignment candidates. */
export interface ToolStepLike {
  id: string;
  result?: Item;
  use: Item;
}

/** Build assignment candidates from ToolStep-like rows in occurrence order. */
export function candidatesFromToolSteps(steps: readonly ToolStepLike[]): AwaitingStepCandidate[] {
  return steps.map((s, order) => ({
    key: s.id,
    toolUseId: s.use.tool_use_id,
    command: commandFromToolInput((s.use.tool_input ?? {}) as Record<string, unknown>),
    hasResult: Boolean(s.result),
    order,
    useTs: s.use.ts,
  }));
}
