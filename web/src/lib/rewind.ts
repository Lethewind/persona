// "Rewind to here" (#2436, Moshi's "Rewind to here"): go back in a Claude session to before one of your messages. The node drives
// Claude Code's own /rewind in the session's terminal (node/rewind.go), so what the app has to say is which message:
// its text, which of the messages with that text counted from the end, and how many messages came after it. Both the
// list in Claude's TUI and the app's transcript are read from the end, so a page of older messages not loaded yet changes
// nothing. The node checks all three against its screen and stops, changing nothing, when they disagree.
import { api, ApiError, errorText, sessionPath } from "./api";
import { t } from "../i18n";
import { activityOf } from "./format";
import type { Item, Session } from "./types";
import { stateName } from "./state-labels";
import { injectedOf } from "./injected";
import { sourceOf } from "./message-source";

export type RewindRestore = "conversation" | "code_and_conversation";
export type RewindReason = "rewind" | "edit";

export interface RewindTarget {
  /** The message as the transcript has it (Claude's own words for it, tags and all). */
  prompt: string;
  /** It is the Nth message with this text counting from the end (1 = the last one). */
  occurrence: number;
  /** How many of your messages came after it. */
  promptsAfter: number;
  /** Exact transcript item ID (`<uuid>#0`), used when supported by the server (#18238). */
  targetItemId?: string;
}

export interface RewindRequestOptions {
  targetItemId?: string;
  expectedHistory?: string;
  reason?: RewindReason;
  /** The turn whose hidden-Git-ref checkpoint restores the files after the conversation (Labs: workspace_checkpoint_rewind). */
  checkpointTurn?: number;
}

export interface RewindResult {
  prompt: string;
  restore: RewindRestore;
  /** The files went back too (not when nothing changed after the message). */
  code_restored: boolean;
  /** Claude's input box was emptied: the message is in the app's composer instead. */
  input_cleared: boolean;
  /** Archived branch created by the hub before rewinding (#18238). */
  branch_id?: string;
  /** Branch group ID linking archived versions with the replacement message (#18238). */
  branch_group_id?: string;
  /** New transcript history token after the rewind (#18238). */
  history?: string;
  /** The atomic checkpoint path: the turn restored, how many files went back, and the pre-restore snapshot. */
  checkpoint_turn?: number;
  checkpoint_hash?: string;
  restored_count?: number;
  removed_count?: number;
  restored_files?: string[];
  backup_ref?: string;
  backup_hash?: string;
  conversation_rewound?: boolean;
}

/** One turn's checkpoint as GET /api/v1/sessions/{mid}/{sid}/checkpoints lists it. */
export interface CheckpointTurn {
  turn: number;
  ref: string;
  hash: string;
  created_at: string;
  changed: number;
}

/** One message of yours, as Claude Code lists it in /rewind: the lines of one transcript entry are one message. */
interface Prompt {
  id: string; // the first item of the entry: UserMessage.id
  raw: string;
}

const entryOf = (it: Pick<Item, "id">) => it.id.split("#")[0];

/** Your messages in order. Images alone are a message too (Claude lists them), with no text; a message queued while
 *  Claude worked is not in the list yet. */
export function promptsOf(items: Item[]): Prompt[] {
  const out: Prompt[] = [];
  let entry = "";
  for (const it of items) {
    if (it.role !== "user" || it.queued || !(it.kind === "text" || (it.kind === "image" && !it.tool_use_id))) continue;
    if (out.length && entryOf(it) === entry) {
      if (it.kind === "text" && it.text) out[out.length - 1].raw += (out[out.length - 1].raw ? "\n" : "") + it.text;
      continue;
    }
    entry = entryOf(it);
    out.push({ id: it.id, raw: it.kind === "text" ? (it.text ?? "") : "" });
  }
  return out;
}

/** Only the actual last prompt can be recalled. Do not skip image-only, injected or incomplete inputs and rewind
 *  an earlier turn instead. Binary images cannot be restored by the text draft path. A last prompt Claude Code took
 *  back (withdrawn, #24231) is not in its conversation or its /rewind list, and the chat does not draw it: nothing to
 *  edit (the tab that sent it already has the words back). It still counts in promptsOf, as the node counts it. */
export function lastEditablePrompt(items: Item[]): Prompt | null {
  const last = promptsOf(items).at(-1);
  if (!last?.raw.trim()) return null;
  const blocks = items.filter((it) => entryOf(it) === entryOf(last));
  if (blocks.some((it) => it.withdrawn || it.kind === "image" || it.full_size || it.from || injectedOf(it) || sourceOf(it, null))) return null;
  return last;
}

const squash = (s: string) => s.replace(/\s+/g, "");

/** Which message a menu item stands for, in the words the node needs; null when it cannot be told apart (no words). */
export function rewindTarget(items: Item[], messageId: string): RewindTarget | null {
  const all = promptsOf(items);
  const at = all.findIndex((p) => p.id === messageId);
  if (at < 0 || !all[at].raw.trim()) return null;
  const same = squash(all[at].raw);
  return {
    prompt: all[at].raw,
    occurrence: 1 + all.slice(at + 1).filter((p) => squash(p.raw) === same).length,
    promptsAfter: all.length - 1 - at,
  };
}

/** Why "Rewind to here" is off for this session ("" when it is on). Short: it is the hint on the menu row. */
export function rewindBlock(session: Session | undefined, busy: boolean): string {
  const isAssistant = Boolean(session?.assistant);
  const supported = !session || session.is_subagent || session.session_id.includes("@") || session.guest
    ? false
    : isAssistant
      ? session.capabilities?.rewind === true
      : (session.capabilities?.rewind ?? Boolean(!session.source_kind && (!session.agent || session.agent === "claude")));
  if (!session || !supported) return t("rewind.unsupported");
  const state = activityOf(session);
  // Headless Assistant conversations release idle processes between turns (state === "offline"); rewind & edit still work (#22457).
  if (!isAssistant && (state === "offline" || session.starting)) return stateName("offline");
  if (session.switching) return t("chat-rewind-edit.block_switching");
  if (state === "needs_you" || (session.pending_interactions ?? 0) > 0) return stateName("needs_you");
  if (busy || state === "working" || (isAssistant && session.starting) || session.compaction?.state === "running") return stateName("working");
  if ((session.queued?.length ?? 0) > (session.queued_relayed ?? 0) || session.pending_input || session.undelivered?.some((m) => m.state === "waiting")) {
    return t("chat-rewind-edit.block_queued");
  }
  return "";
}

/** The hub's answer to a rewind that did not happen, in words for the toast. */
export function rewindFailure(e: unknown): string {
  if (e instanceof ApiError && (e.status === 404 || e.status === 405) && e.code !== "gone") return t("rewind.hub_unsupported");
  if (e instanceof ApiError && e.status === 403) return t("rewind.needs_full_device");
  if (e instanceof ApiError && e.code === "checkpoint_not_found") return t("rewind.checkpoint_not_found");
  if (e instanceof ApiError && e.code === "checkpoint_restore_failed") return t("rewind.checkpoint_restore_failed");
  if (e instanceof ApiError && e.code === "checkpoints_unreadable") return t("rewind.checkpoints_unreadable_failed");
  if (e instanceof ApiError && e.code === "rewind_before_compact") return t("chat-rewind-edit.error_before_compact");
  if (e instanceof ApiError && e.code === "rewind_retired_segment") return t("chat-rewind-edit.error_retired_segment");
  return errorText(e);
}

/** Asks the node to go back to before the message. Rejects with the reason in the error's message. */
export async function rewindSession(mid: string, sid: string, target: RewindTarget, restore: RewindRestore, opts?: RewindRequestOptions): Promise<RewindResult> {
  const targetItemId = opts?.targetItemId ?? target.targetItemId;
  const body: Record<string, unknown> = {
    prompt: target.prompt,
    occurrence: target.occurrence,
    prompts_after: target.promptsAfter,
    restore,
  };
  if (targetItemId) body.target_item_id = targetItemId;
  if (opts?.expectedHistory) body.expected_history = opts.expectedHistory;
  if (opts?.reason) body.reason = opts.reason;
  if (opts?.checkpointTurn) body.checkpoint_turn = opts.checkpointTurn;
  try {
    return await api<RewindResult>(`${sessionPath(mid, sid)}/rewind`, {
      method: "POST",
      json: body,
    });
  } catch (e) {
    throw new Error(rewindFailure(e));
  }
}

/** What the toast says after a rewind went through. The checkpoint path names how many files went back, and the
 *  safety snapshot written before the restore. */
export function rewindDone(res: RewindResult, asked: RewindRestore): { text: string; tone: "ok" | "info" } {
  if (res.checkpoint_turn) {
    const count = (res.restored_count ?? 0) + (res.removed_count ?? 0);
    if (!count) return { text: t("rewind.done_checkpoint_no_changes"), tone: "ok" };
    return { text: t("rewind.done_checkpoint", { count }) + (res.backup_ref ? " · " + t("rewind.checkpoint_snapshot", { ref: res.backup_ref }) : ""), tone: "ok" };
  }
  if (asked === "code_and_conversation" && !res.code_restored) return { text: t("rewind.done_no_code_changes"), tone: "ok" };
  return { text: t(res.code_restored ? "rewind.done_code_and_conversation" : "rewind.done_conversation"), tone: "ok" };
}
