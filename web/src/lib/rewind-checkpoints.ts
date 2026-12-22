// Turn checkpoints for "Rewind to here" (Labs: workspace_checkpoint_rewind). Read only while that Labs switch is on and
// something asks for them: a message menu that can rewind, or the optional fork shortcut (#36533). Opening a chat reads
// nothing, so a default install makes no request and adds no bytes to the first screen.
import { api, ApiError, sessionPath } from "./api";
import { promptsOf, type CheckpointTurn } from "./rewind";
import type { Item } from "./types";

export async function loadCheckpoints(mid: string, sid: string, signal?: AbortSignal): Promise<CheckpointTurn[]> {
  const res = await api<{ checkpoints: CheckpointTurn[] }>(`${sessionPath(mid, sid)}/checkpoints`, { signal });
  return res.checkpoints ?? [];
}

/**
 * The checkpoint that restores the state before a prompt. The node captures a turn when it ends, so the state before
 * the Nth prompt (0-based N ≥ 1) is turn N. The first prompt has no earlier turn.
 */
export function checkpointForPrompt(items: readonly Item[], messageId: string, points: readonly CheckpointTurn[]): CheckpointTurn | null {
  const idx = promptsOf(items as Item[]).findIndex((p) => p.id === messageId);
  if (idx < 1) return null;
  return points.find((p) => p.turn === idx) ?? null;
}

/** Reads one chat's checkpoints from its computer. */
export type CheckpointLoader = (signal: AbortSignal) => Promise<CheckpointTurn[]>;

interface CheckpointSession {
  items: readonly Item[];
  points: readonly CheckpointTurn[];
  /** Reads the checkpoints on request; absent when they are already known. */
  load?: CheckpointLoader;
  /** How many prompts the last read covered, failed or not; a later prompt makes the next request read again. */
  readFor?: number;
  reading?: AbortController;
  /** The last read failed because Git could not read the checkpoints (409 checkpoints_unreadable, #36558). */
  unreadable?: boolean;
}

// What the lazy rewind controller knows and the lazy reply menus read: the session's items and its checkpoints, per
// chat, and the turn a chosen menu row picked for the next runRewindTo. Both live in this lazy chunk, so none of it
// reaches the first screen.
const sessions = new Map<string, CheckpointSession>();
let pending: { key: string; turn: number } | null = null;
let version = 0;
const listeners = new Set<() => void>();

function changed(): void {
  version += 1;
  for (const listener of listeners) listener();
}

function stopReading(at: CheckpointSession | undefined): void {
  at?.reading?.abort();
}

/** Calls listener whenever a chat's known checkpoints change, for useSyncExternalStore with checkpointsVersion. */
export function subscribeCheckpoints(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function checkpointsVersion(): number {
  return version;
}

/** A chat whose checkpoints are already known. */
export function registerCheckpointSession(key: string, items: readonly Item[], points: readonly CheckpointTurn[]): void {
  stopReading(sessions.get(key));
  sessions.set(key, { items, points, readFor: promptsOf(items as Item[]).length });
  changed();
}

/** A chat whose checkpoints are read by load the first time requestCheckpoints asks, and again after a new prompt. */
export function watchCheckpointSession(key: string, items: readonly Item[], load: CheckpointLoader): void {
  stopReading(sessions.get(key));
  sessions.set(key, { items, points: [], load });
  changed();
}

/** The chat's current items, which map a message to its prompt. Known checkpoints are kept. */
export function setCheckpointItems(key: string, items: readonly Item[]): void {
  const at = sessions.get(key);
  if (at) at.items = items;
}

/**
 * Reads the chat's checkpoints unless a read is running or the last one, failed or not, already covered every prompt.
 * Listeners hear the result. A chat registered without a loader, or not registered (the Labs switch off), reads nothing.
 */
export function requestCheckpoints(key: string): void {
  const at = sessions.get(key);
  if (!at?.load || at.reading) return;
  const prompts = promptsOf(at.items as Item[]).length;
  if (at.readFor === prompts) return;
  const reading = new AbortController();
  at.reading = reading;
  const current = () => sessions.get(key) === at && !reading.signal.aborted;
  void at.load(reading.signal)
    .then((points) => {
      if (!current()) return;
      at.points = points;
      at.unreadable = false;
    })
    .catch((e: unknown) => {
      if (!current()) return;
      at.points = [];
      at.unreadable = e instanceof ApiError && e.code === "checkpoints_unreadable";
    })
    .finally(() => {
      if (!current()) return;
      at.reading = undefined;
      at.readFor = prompts;
      changed();
    });
}

export function clearCheckpointSession(key: string): void {
  const at = sessions.get(key);
  stopReading(at);
  sessions.delete(key);
  if (pending?.key === key) pending = null;
  if (at) changed();
}

/** The checkpoint that restores the state before a message in this chat, for the message menu. */
export function checkpointInSession(key: string, messageId: string): { turn: number; changed: number } | null {
  const at = sessions.get(key);
  if (!at) return null;
  const cp = checkpointForPrompt(at.items, messageId, at.points);
  return cp ? { turn: cp.turn, changed: cp.changed } : null;
}

/** Whether the chat's last read failed because Git could not read its checkpoints, so the menu can say so. */
export function checkpointsUnreadable(key: string): boolean {
  return sessions.get(key)?.unreadable === true;
}

/** The turn a menu row chose, read once by the rewind it starts (the menu and the rewind share this lazy chunk). */
export function chooseCheckpointTurn(key: string, turn: number): void {
  pending = { key, turn };
}

export function takeCheckpointTurn(key: string): number | undefined {
  if (pending?.key !== key) return undefined;
  const turn = pending.turn;
  pending = null;
  return turn;
}

export function clearCheckpointTurn(key: string): void {
  if (pending?.key === key) pending = null;
}
