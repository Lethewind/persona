// /loop typed in an agent's composer (#1586): Claude Code's own command, `/loop [interval] <what to do>`, which re-runs
// the prompt on a schedule. The composer only helps write it; the node types it into Claude as it is. What it says about
// a draft is in loop-hint.ts, off the first screen.

/** The command word, as the "/" menu puts it in the box (the interval and the task follow). */
export const LOOP_TEXT = "/loop ";

/** The draft is a /loop command: the word alone or followed by a space (not "/looping"). */
export function isLoopDraft(draft: string): boolean {
  return /^\/loop(?:\s|$)/i.test(draft);
}

/** Claude Code has /loop; Codex, a compatible CLI and other runtimes do not. */
export function hasLoop(s: { agent?: string; source_kind?: string } | undefined): boolean {
  return !!s && (!s.agent || s.agent === "claude") && !s.source_kind?.startsWith("codex");
}
