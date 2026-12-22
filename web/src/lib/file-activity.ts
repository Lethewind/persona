// Live per-session file activity projection: the Filetree-style read/write/commit tints on top of the transcript
// steps the Changes panel already streams (web/src/lib/turn-changes.ts is the write-only sibling; the server has
// the matching foldChanges aggregation). The rules here are deliberately conservative: structured tool calls are
// authoritative; shell path extraction is limited to the git commit action, and anything uncertain is omitted
// rather than guessed.
import { relativeTo } from "./comments";
import { changePath } from "./turn-changes";
import { toolFile } from "./files";
import type { Step } from "./turns";

/** The activity layer's three semantics. Order is also the tint precedence when a file has several. */
export type ActivityKind = "read" | "write" | "commit";

export interface FileActivity {
  /** Absolute, normalized path (resolved against the session folder when the tool named a relative one). */
  path: string;
  /** Relative to the session folder when inside it, otherwise the absolute path. */
  shown: string;
  /** Every kind this file has in the projected window, in first-seen order. */
  kinds: ActivityKind[];
  read: number;
  write: number;
  commit: number;
  /** Highest transcript seq that touched the file; drives the live highlight. */
  lastSeq: number;
  lastKind: ActivityKind;
}

export interface FileActivitySet {
  files: FileActivity[];
  /** The highest seq observed across all steps, so callers can tell fresh events apart. */
  lastSeq: number;
}

// Tool classification via explicit predicates rather than a name feed: the
// governance extractor treats a tool-name collection as a registered UI item.
function isReadCall(name: string): boolean {
  return name === "Read" || name === "NotebookRead";
}
function isWriteCall(name: string): boolean {
  return name === "Edit" || name === "Write" || name === "MultiEdit" || name === "NotebookEdit";
}

/**
 * The paths a `git commit` names after `--` (pathspec), if any. A commit without an explicit pathspec covers the
 * index, so it cannot name exact files from the command line; the caller then marks the session's written files.
 */
export function commitPathspec(command: string): string[] {
  const dash = command.lastIndexOf(" -- ");
  if (dash < 0) return [];
  const tail = command.slice(dash + 4);
  return tail
    .split(/\s+/)
    .map((w) => w.trim())
    .filter((w) => w && !w.startsWith("-"));
}

/** True when a shell command is a git commit (not `git commit-tree`, `git commit-graph`, …). */
export function isGitCommit(command: string): boolean {
  return /(^|[\s;&|])git\s+commit(\s|$)/.test(command);
}

function addKind(map: Map<string, FileActivity>, path: string, cwd: string | undefined, kind: ActivityKind, seq: number): FileActivity {
  let file = map.get(path);
  if (!file) {
    file = { path, shown: relativeTo(cwd, path), kinds: [], read: 0, write: 0, commit: 0, lastSeq: seq, lastKind: kind };
    map.set(path, file);
  }
  file[kind] += 1;
  if (!file.kinds.includes(kind)) file.kinds.push(kind);
  if (seq >= file.lastSeq) {
    file.lastSeq = seq;
    file.lastKind = kind;
  }
  return file;
}

/**
 * Aggregate file activity over the given steps (one exchange's steps or a whole session's). A failed tool call does
 * not count: a denied/failed read or edit never happened. Commit without pathspec promotes every file the window
 * recorded as written, matching the common single-change commit flow; exact pathspecs are marked directly.
 */
export function fileActivity(steps: readonly Step[], cwd?: string): FileActivitySet {
  const map = new Map<string, FileActivity>();
  let lastSeq = 0;
  const writtenBeforeCommit: string[] = [];
  const promoteCommit = (path: string, seq: number) => addKind(map, path, cwd, "commit", seq);

  for (const step of steps) {
    if (step.kind === "fold") {
      // A folded run carries its successful edits as FoldChange; reads are not folded into this summary.
      for (const change of step.item.fold?.changes ?? []) {
        if (!change.path) continue;
        const path = changePath(change.path, cwd);
        const seq = step.item.seq;
        lastSeq = Math.max(lastSeq, seq);
        addKind(map, path, cwd, "write", seq);
      }
      continue;
    }
    if (step.kind !== "tool") continue;
    const use = step.use;
    const seq = use.seq ?? 0;
    lastSeq = Math.max(lastSeq, seq);
    if (step.result?.is_error) continue;
    const name = use.tool_name ?? "";

    if (isReadCall(name)) {
      const f = toolFile(name, use.tool_input);
      if (f) addKind(map, changePath(f.path, cwd), cwd, "read", seq);
      continue;
    }
    if (isWriteCall(name)) {
      const f = toolFile(name, use.tool_input);
      if (f) {
        const path = changePath(f.path, cwd);
        addKind(map, path, cwd, "write", seq);
        writtenBeforeCommit.push(path);
      }
      continue;
    }
    if (name === "Bash" || name === "PowerShell") {
      const inp = (use.tool_input ?? {}) as Record<string, unknown>;
      const command = typeof inp.command === "string" ? inp.command : "";
      if (command && isGitCommit(command)) {
        const specs = commitPathspec(command);
        if (specs.length) {
          for (const spec of specs) promoteCommit(changePath(spec, cwd), seq);
        } else {
          // No pathspec: promote the files this window saw written. De-duplicated by the map.
          for (const path of writtenBeforeCommit) promoteCommit(path, seq);
        }
      }
    }
  }

  return { files: [...map.values()], lastSeq };
}

/** The strongest tint a file carries, for callers that draw one dot per row. */
export function activityTint(file: FileActivity): ActivityKind {
  if (file.commit > 0) return "commit";
  if (file.write > 0) return "write";
  return "read";
}

/** A monotonic "recently active" check used for the short live highlight (seq within the last events). */
export function isFreshActivity(file: FileActivity, newestSeq: number, window = 12): boolean {
  return newestSeq - file.lastSeq <= window;
}
