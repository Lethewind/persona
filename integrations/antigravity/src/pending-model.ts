// A model change (also a thinking effort: on Antigravity each is a model variant) made while an Antigravity
// conversation replies (#38181; docs/protocol/protocol.md "Queuing a model change"). Each conversation keeps one, the
// latest replacing an earlier one. It sits on disk beside the conversation's own model (.persona-model), so a runtime
// restart keeps it, and the runtime applies it once the conversation rests or before its next turn. One that is 24
// hours old is dropped unapplied. One that failed stays only as its error, in memory, for the row to show until the
// next pick.

export const PENDING_MODEL = ".persona-pending-model";
export const PENDING_MODEL_TTL_MS = 24 * 60 * 60e3;

/** The row's pending_model (proto.QueuedModel). */
export interface PendingModel {
  model: string;
  effort?: string;
  at: string;
  error?: string;
}

/** The conversation's file: read whole, written whole; "" is none. */
export interface PendingModelFiles {
  read(rawId: string): string | undefined;
  write(rawId: string, text: string): void;
}

function parsed(text: string | undefined): PendingModel | undefined {
  if (!text?.trim()) return undefined;
  try {
    const v: unknown = JSON.parse(text);
    if (!v || typeof v !== "object") return undefined;
    const { model, effort, at } = v as Record<string, unknown>;
    if (typeof model !== "string" || !model || typeof at !== "string" || !Number.isFinite(Date.parse(at))) return undefined;
    if (effort !== undefined && (typeof effort !== "string" || !effort)) return undefined;
    return { model, ...(effort ? { effort } : {}), at };
  } catch {
    return undefined;
  }
}

export function createPendingModels(files: PendingModelFiles, now: () => number = Date.now) {
  const kept = new Map<string, PendingModel>();
  const read = new Set<string>();
  const save = (rawId: string, p: PendingModel | undefined) => {
    try {
      files.write(rawId, p && !p.error ? JSON.stringify(p) : "");
    } catch {
      // the change still applies from memory; only a restart loses it
    }
  };
  const fresh = (rawId: string): PendingModel | undefined => {
    const p = kept.get(rawId);
    if (p && now() - Date.parse(p.at) >= PENDING_MODEL_TTL_MS) {
      kept.delete(rawId);
      save(rawId, undefined);
      return undefined;
    }
    return p;
  };
  const waiting = (rawId: string): PendingModel | undefined => {
    const p = fresh(rawId);
    return p && !p.error ? p : undefined;
  };
  return {
    /** Reads the conversation's file the first time it is asked for: once per conversation and runtime. */
    load(rawId: string): void {
      if (read.has(rawId)) return;
      read.add(rawId);
      if (kept.has(rawId)) return;
      let text: string | undefined;
      try {
        text = files.read(rawId);
      } catch {
        return;
      }
      const p = parsed(text);
      if (p) kept.set(rawId, p);
    },
    /** The conversation's pending change or its error; undefined when none (or it expired). */
    get(rawId: string): PendingModel | undefined {
      return fresh(rawId);
    },
    /** A change still to apply (not one that failed). */
    waiting,
    /** Every conversation with a change still to apply. */
    waitingIds(): string[] {
      return [...kept.keys()].filter((rawId) => waiting(rawId));
    },
    /** Keeps model (and effort) as the conversation's pending change, replacing what was there. */
    set(rawId: string, model: string, effort?: string): PendingModel {
      read.add(rawId);
      const p: PendingModel = { model, ...(effort ? { effort } : {}), at: new Date(now()).toISOString() };
      kept.set(rawId, p);
      save(rawId, p);
      return p;
    },
    /** Marks p failed, unless a later pick replaced it meanwhile. */
    fail(rawId: string, p: PendingModel, error: string): void {
      if (kept.get(rawId) !== p) return;
      kept.set(rawId, { ...p, error });
      save(rawId, undefined);
    },
    /** Drops the conversation's change (only p, when given); true when there was one. */
    clear(rawId: string, p?: PendingModel): boolean {
      const cur = kept.get(rawId);
      if (!cur || (p && cur !== p)) return false;
      kept.delete(rawId);
      save(rawId, undefined);
      return true;
    },
  };
}

export type PendingModels = ReturnType<typeof createPendingModels>;
