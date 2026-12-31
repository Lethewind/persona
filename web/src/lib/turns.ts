import { FILE_RE, replaceContextBlocks, type ContextBlockSpan } from "./compatibility";
import { unescapeAttachedImagesBody, unescapeContextBody } from "./context-body";
import { splitInlineTrailer } from "./inline-mentions";
// Items → what the chat shows (docs/apple/ios.md "Information architecture"): every user message opens a segment; the segment shows
// the message, one work row folding the tools / thoughts / notices / intermediate replies, and the agent's last
// words before the next message as the answer.

import { t } from "../i18n";
import { errorSignature, CONTEXT_STALLED_CODE, CONTEXT_TOO_LONG_CODE, IMAGE_LIMIT_CODE, MEDIA_BUDGET_CODE, isRetryText, parseAPIError, parseRetryAPIError, type APIErrorInfo } from "./api-errors";
import { compactionNotice, foldCompactions, isCompaction, isCompactionCommand, isStandaloneCompaction } from "./compaction";
import { roundClass, roundLocked, type RoundClasses, type RoundLocks } from "./background-fold";
import { engineSwitchOf, type EngineSwitch } from "./engine-switch";
import { IMAGE_EXTS, isImagePath } from "./files";
import { injectedOf } from "./injected";
import { markModelChanges, markReplyModels, type ModelChange, type ReplyModel } from "./model-change";
import {
  backgroundFoldCategory,
  backgroundRoundTimelineClass,
  CLASS_BACKGROUND_FOLD,
  backgroundNewsNotice,
  canHideBackgroundReplay,
  continuesOwnerTurn,
  foldHasOwnerAlert,
  foldHasUnrecoveredError,
  foldsMainChatBackground,
  hasVisibleFormalReply,
  isActiveAskUserCall,
  isClippedObj,
  isIncompleteTool,
  isOwnerInjected,
  isRoundFailure,
  legacyFoldMayHideOwnerAlert,
  ownerVisibleBackgroundRound,
  receiptOf,
  silentReactionFinish,
  recognizedAutomatedClientId,
  strictInternalEscalate,
  strictInternalReview,
  stripToolResultTimestampHeaders,
  taskReviewEscalatedToOwner,
  type ActivePendingSignals,
  type BackgroundFoldCategory,
} from "./main-chat-fold";
import { sourceKey, sourceOf, userSourceSentinel } from "./message-source";
import { canonicalMcpToolName, isPersonaMcpServer, readPersonaToolCall } from "./persona-tool-call";
import { isNoopReviewReceipt, parseInternalCardReview, REVIEW_CLOSURE_TOOL_BARE_NAMES } from "./internal-card-review";
import { sameValue, stabilizeById } from "./stable-lines";
import { attachedAgentNotices, taskCalls } from "./task-association";
import { addUsage, countUsage, itemUsage, markFirstUsage, type TurnUsage } from "./turn-usage";
import type { Botmux, Injected, Item, MessageSource, ModelRefusal, Session, TokenUsage, TurnMemoryInjection } from "./types";

export type Step =
  | { kind: "tool"; id: string; use: Item; result?: Item; images: Item[] }
  | { kind: "thinking"; id: string; item: Item }
  | { kind: "text"; id: string; item: Item }
  | { kind: "notice"; id: string; item: Item }
  | { kind: "image"; id: string; item: Item }
  | { kind: "visualization"; id: string; item: Item }
  | { kind: "fold"; id: string; item: Item };

export interface UserMessage {
  id: string;
  text: string;
  /** The optional inline reference map at the end of this message's wire body. */
  inlineTrailer?: string;
  images: Item[];
  queued?: boolean;
  ts?: string;
  contexts: Context[];
  /** Sent by another Claude session (cross-session messaging): its name. */
  from?: string;
  /** A finished exchange that took several messages: each message's text, shown in one bubble. */
  parts?: string[];
  /** The message sent from here it came from, as the hub tied it (Item.client_msg_id). */
  client_msg_id?: string;
  /** Files it carries as <persona-file> tags (videos sent from the phone…), drawn as cards. */
  files?: AttachedFile[];
  /** Paths of photos sent with it (`<attached_images>`), on the session's machine: thumbnails above the bubble. */
  photos?: string[];
  /** Persona typed it in for the model (a task's notice, a scheduled run…): one line, not a bubble (lib/injected.ts). */
  injected?: Injected;
  source?: MessageSource;
  /** The previous visible message has the same source and no intervening reply or work. */
  continuedSource?: boolean;
  /** Original input blocks, before display parsing or shortening. */
  rawInput?: Item[];
  /** A scheduled task's or follow-up's input while background rounds fold (docs/assistant/assistant.md "Background
   *  rounds"): only its one line is shown, never the prompt (`injected.detail`, `rawInput`). */
  promptHidden?: boolean;
  /** Allow explicit inspection of the original scheduled/automated input inside Background Activity (#24004). */
  revealInput?: boolean;
  /** Inside an opened background round: drawn as its source block, not as the raw model input supervision shows. */
  sourceInTrace?: boolean;
  /** What botmux wrapped, as the node read it (Item.botmux): drawn as written in Lark while the chip decodes (lib/botmux.ts). */
  botmux?: Botmux;
  /** A promoted main-chat background round keeps its input behind its source disclosure by default. */
  promotedRelay?: boolean;
  /** A direction leader conversation compacts automated inputs into a muted single-line expandable strip. */
  compactAutomated?: boolean;
  /** Earlier than the latest compaction boundary (Item.before_compact, #18238). */
  beforeCompact?: boolean;
  /** Belongs to a retired segment before an engine or machine switch (Item.retired_segment, #18238). */
  retiredSegment?: boolean;
  /** Persona passed it to an Agent that holds another conversation's task (parseUserText, #24254). */
  side?: SideRequest;
}

/** A message the hub wrapped as a side conversation (server/internal/prompts/assistant/side_conversation.md): a separate
 *  request to an Agent that holds another conversation's task. `note` is what the hub told the Agent about it ("" when
 *  the text carries only the marker). */
export interface SideRequest {
  note: string;
}

/** The context kind of the hub's side-conversation note, and its standalone marker (prompts/message_source.go reads
 *  either as a side conversation). The marker is for the Agent and is never drawn, wherever it is in the text. */
export const SIDE_REQUEST_KIND = "side-conversation";
const SIDE_MARKER = /<persona-side-conversation\s*\/>[^\S\n]*\n?/g;

/** A <persona-file kind="video" path="…" name="…" size="…" duration="…"/> in a message (docs/protocol/protocol.md "Sending videos"). */
export interface AttachedFile {
  kind: string; // video | audio | image | file
  path: string; // on the session's machine
  name: string;
  size?: number;
  duration?: number; // seconds
}

export interface Context {
  kind: string;
  title?: string;
  url?: string;
  text: string;
  /** Its other attributes as written (a forward's `msg` and metadata, a workspace's `machine`); absent when it has none. */
  attrs?: Record<string, string>;
}

export interface Segment {
  id: string;
  user?: UserMessage;
  steps: Step[]; // the work, in order (the answer is not among them)
  answer?: Item;
  start?: string;
  end?: string;
  tools: number;
  thoughts: number;
  replies: number;
  folds: Item[];
  /** Part of a supervision round: its visibility tools stay outside the ordinary work fold. */
  supervision?: boolean;
  /** Its reply came from another model than the previous visible reply (lib/model-change.ts); drawn as a divider only
   *  when an upstream refusal's fallback made the change (its reason with it). */
  modelChange?: ModelChange;
  /** The model that wrote its reply, the one picked for it where known and a switch just before it (#26534,
   *  lib/model-change.ts markReplyModels): the reply's footer. */
  replyModel?: ReplyModel;
  /** Its message is the first the conversation's new engine got (#5054, lib/engine-switch.ts): the switch divider
   *  before it, with the handoff its block carried (never a context chip). */
  engineSwitch?: EngineSwitch;
  /** The exchange ended in a model API error or an interruption after everything in it (turnLines, lineError): its last
   *  words are not a finished reply, and say so (cindy's "This reply did not complete", #5314). */
  cut?: boolean;
  /** The latest explicit close or idle wake within this segment. Foreground work starts after this record. */
  foregroundBoundary?: Item;
  /** Its message did not start a turn (a queued follow-up, a task notice): the segment before it is in the same turn. */
  joinsTurn?: true;
  /** The turn is still running and a later segment owns its live activity. */
  turnContinues?: true;
  /** The turn is still running and no later segment has work or a reply yet. */
  turnWaiting?: true;
  /** A settled user turn without a visible response or an explicit closing notice. */
  emptyResponse?: boolean;
  /** The transcript recorded an assistant reply consisting of whitespace. */
  blankReply?: boolean;
  /** What its items used (#5426, lib/turn-usage.ts): every item counts, those it does not show too (a tool's result, a
   *  Codex turn's duration, a stopped turn's notice); each subagent counts once in the chat, in the exchange that
   *  launched it (chatLines' lineUsage). Absent when none of them carries tokens. */
  usage?: TurnUsage;
  /** First observed streaming time-to-first-token (ms) in this exchange (proto.Item.TTFTMS, #12542). */
  ttftMs?: number;
  /** Sanitized reference memories automatically injected into this turn's model context (main and direction chats). */
  memoryInjections?: TurnMemoryInjection[];
}

type FoldEnd = { seq: number; id?: string };

// Antigravity names the blocks of one planner step and emits them after its `#0` and before its prompt notice `#1`.
const namedBand = 1_000_000;
const namedBlocks: readonly (readonly [string, number])[] = [["viz", 1], ["tool", 2], ["media", 3]];

/** A block's place within its line as [numbered block, named block]: numbered blocks keep their numeric order and the
 *  named ones (`#thinking`, `#text`, `#viz<k>`, `#tool<k>`, `#media<k>`) follow block 0 in the server's emission order. */
function blockPart(id?: string): readonly [number, number] {
  // A missing through_id covers the whole line.
  if (!id) return [Number.MAX_SAFE_INTEGER, 0];
  const hash = id.lastIndexOf("#");
  if (hash < 0) return [0, 0];
  const part = id.slice(hash + 1);
  // A duration closes the line after its numbered content blocks.
  if (part === "turn_duration") return [Number.MAX_SAFE_INTEGER, 0];
  const block = Number(part);
  if (part !== "" && Number.isFinite(block)) return [block, 0];
  if (part === "thinking") return [0, 1];
  if (part === "text") return [0, 2];
  for (const [name, band] of namedBlocks) {
    const index = part.startsWith(name) ? Number(part.slice(name.length)) : NaN;
    if (part.length > name.length && Number.isInteger(index) && index >= 0) return [0, band * namedBand + Math.min(index, namedBand - 1)];
  }
  return [0, 0];
}

function blockOrder(a: FoldEnd, b: FoldEnd) {
  if (a.seq !== b.seq) return a.seq - b.seq;
  const [aBlock, aNamed] = blockPart(a.id);
  const [bBlock, bNamed] = blockPart(b.id);
  return aBlock - bBlock || aNamed - bNamed;
}

/** Server-side cross-turn background fold placeholder (`proto.KindFold` with `scope: "background"`). */
export function isBackgroundFoldItem(it: Item): boolean {
  return it.kind === "fold" && it.fold?.scope === "background";
}

/** Fold bounds are seq + numeric block, not seq alone: a final answer can share the fold's last line. */
export function insideFold(i: Item, f: Item) {
  return Boolean(f.fold && blockOrder(i, f) >= 0 && blockOrder(i, foldEndOf(f.fold)) <= 0);
}

export function sortItems(items: Item[]): Item[] {
  return [...items].sort(blockOrder);
}

/** A real user message boundary (including mid-turn queued/steered follow-ups), excluding injected/background rounds
 *  and hidden view-feedback items. */
function isRealUserBoundary(it: Item): boolean {
  return isUserInput(it) && !it.withdrawn && !viewFeedbackOnly(it) && !injectedOf(it) &&
    !isSupervisionInput(it) && !backgroundSource(it) && !fullFoldSource(it);
}

function nonRealUserEntries(items: readonly Item[]): Set<string> {
  const entries = new Set<string>();
  for (const it of items) {
    if (isUserInput(it) && !it.withdrawn && !viewFeedbackOnly(it) && !isRealUserBoundary(it)) {
      entries.add(it.id.split("#")[0]);
    }
  }
  return entries;
}

function realUserBoundaries(items: readonly Item[]): Item[] {
  const deduped = [...new Map(items.map((it) => [it.id, it])).values()];
  const filtered = withoutReplayedInputs(deduped);
  const nonReal = nonRealUserEntries(filtered);
  return sortItems(filtered.filter((it) => isRealUserBoundary(it) && !nonReal.has(it.id.split("#")[0])));
}

type OrderedItem = Pick<Item, "id" | "seq">;

function itemBound(items: readonly OrderedItem[], target: FoldEnd, side: "before" | "after" = "before") {
  let low = 0, high = items.length;
  while (low < high) {
    const mid = (low + high) >>> 1;
    const order = blockOrder(items[mid], target);
    if (order < 0 || order === 0 && side === "after") low = mid + 1;
    else high = mid;
  }
  return low;
}

/** A fold covers one contiguous, block-aware interval. An optional real user boundary clips its right edge. */
function foldRange(items: readonly OrderedItem[], f: Item, before?: OrderedItem): [number, number] {
  const start = itemBound(items, f);
  if (!f.fold) return [start, start];
  const end = itemBound(items, foldEndOf(f.fold), "after");
  const clipped = before ? Math.min(end, itemBound(items, before)) : end;
  return [start, Math.max(start, clipped)];
}

/** Mark overlapping ranges with a difference array instead of rescanning every item for every fold. */
function coveredByFoldRanges(items: readonly Item[], folds: readonly Item[], boundaries?: ReadonlyMap<string, OrderedItem | undefined>) {
  if (!folds.length) return undefined;
  const delta = new Array<number>(items.length + 1).fill(0);
  for (const fold of folds) {
    const [start, end] = foldRange(items, fold, boundaries?.get(fold.id));
    if (start >= end) continue;
    delta[start]++;
    delta[end]--;
  }
  const covered = new Set<Item>();
  let active = 0;
  for (let index = 0; index < items.length; index++) {
    active += delta[index];
    if (active > 0) covered.add(items[index]);
  }
  return covered;
}

function nextUserBoundary(item: OrderedItem, users: readonly Item[]): Item | undefined {
  return users[itemBound(users, item)];
}

/** True when a fold's recorded counts leave room for hidden non-tool, non-thinking items (such as folded narration).
 *  When a later unmatched tool_result is visible after the fold, one of this fold's tool_use entries completed later,
 *  so its in-fold item count can be as low as tools + thoughts + 1 even when a reply is folded inside. */
function foldMayHideReply(f: Item, hasOrphanResultAfter = false): boolean {
  const fo = f.fold;
  if (!fo || typeof fo.items !== "number") return false;
  const tools = fo.tools ?? 0;
  const extra = (fo.thoughts ?? 0) + (fo.images?.filter((img) => img.item_id).length ?? 0);
  if (fo.items > tools * 2 + extra) return true;
  return hasOrphanResultAfter && fo.items > tools + extra;
}

/** Folds that either span across a real user follow-up boundary or sit right before one with no newer visible reply
 *  while carrying extra non-tool/non-thinking items (e.g. a folded prior user-facing reply, #32887). */
export function foldsNeedingBoundaryRecovery(items: readonly Item[]): Item[] {
  if (!items.some((i) => i.kind === "fold" && i.fold)) return [];
  const deduped = [...new Map(items.map((it) => [it.id, it])).values()];
  const ordered = sortItems(withoutReplayedInputs(deduped));
  const nonReal = nonRealUserEntries(ordered);
  const isReal = (it: Item) => isRealUserBoundary(it) && !nonReal.has(it.id.split("#")[0]);
  const users = ordered.filter(isReal);
  if (!users.length) return [];

  const visibleToolUses = new Set(ordered.filter((i) => i.kind === "tool_use" && i.tool_use_id).map((i) => i.tool_use_id));
  const orphanResults = ordered.filter((i) => i.kind === "tool_result" && Boolean(i.tool_use_id) && !visibleToolUses.has(i.tool_use_id));
  const lastOrphanResult = orphanResults[orphanResults.length - 1];

  const spanning = new Map<string, Item>();
  // Pass 1: any work fold spanning across a real user boundary must always be expanded so each turn's work and reply separate.
  // Server-side background folds (scope="background") are cross-turn summaries and are never auto-expanded.
  for (const it of ordered) {
    if (it.kind !== "fold" || !it.fold || isBackgroundFoldItem(it)) continue;
    const nextUser = nextUserBoundary(it, users);
    if (nextUser && insideFold(nextUser, it)) spanning.set(it.id, it);
  }

  // Pass 2: for each segment preceding a real user follow-up, recover only the latest trailing fold that may hide
  // a prior user-facing reply (leaving earlier folds and single-turn / background folds untouched per Rule 2).
  const trailing: Item[] = [];
  let prevAnyUser: Item | undefined;
  let lastReplyAfterUser: Item | undefined;
  let candidateFold: Item | undefined;
  for (const it of ordered) {
    if (isUserInput(it) && !it.withdrawn && !viewFeedbackOnly(it)) {
      if (isReal(it) && candidateFold && (!prevAnyUser || isReal(prevAnyUser))) {
        trailing.push(candidateFold);
      }
      prevAnyUser = it;
      lastReplyAfterUser = undefined;
      candidateFold = undefined;
      continue;
    }
    if (isAnswerText(it)) {
      lastReplyAfterUser = it;
      candidateFold = undefined;
      continue;
    }
    if (it.kind === "fold" && it.fold && !isBackgroundFoldItem(it) && !spanning.has(it.id)) {
      const hasOrphanAfter = Boolean(lastOrphanResult && blockOrder(it, lastOrphanResult) < 0);
      if (foldMayHideReply(it, hasOrphanAfter) && (!lastReplyAfterUser || blockOrder(lastReplyAfterUser, it) < 0)) {
        candidateFold = it;
      }
    }
  }
  // Prioritize spanning folds first, then newest pre-interjection folds closest to the live viewport.
  return [...spanning.values(), ...trailing.reverse()];
}

type ProtectedSpan = { from: FoldEnd; through: FoldEnd };
const foldStartOf = (it: Item): FoldEnd => ({ seq: it.seq, id: it.id });
const foldEndOf = (f: NonNullable<Item["fold"]>): FoldEnd => ({ seq: f.through_seq, id: f.through_id });
const foldSpanOf = (it: Item): ProtectedSpan => ({ from: foldStartOf(it), through: foldEndOf(it.fold!) });
const minEnd = (a?: FoldEnd, b?: FoldEnd) => (!a ? b : !b ? a : blockOrder(a, b) <= 0 ? a : b);
const maxEnd = (a?: FoldEnd, b?: FoldEnd) => (!a ? b : !b ? a : blockOrder(a, b) >= 0 ? a : b);
const unionSpan = (a?: ProtectedSpan, b?: ProtectedSpan): ProtectedSpan | undefined =>
  !a ? b : !b ? a : { from: minEnd(a.from, b.from)!, through: maxEnd(a.through, b.through)! };
const foldCovers = (outer: Item, inner: Item) =>
  Boolean(outer.fold && inner.fold && blockOrder(outer, inner) <= 0 && blockOrder(foldEndOf(outer.fold), foldEndOf(inner.fold)) >= 0);
const foldCoversSpan = (outer: Item, span?: ProtectedSpan) =>
  !span || Boolean(outer.fold && blockOrder(foldStartOf(outer), span.from) <= 0 && blockOrder(foldEndOf(outer.fold), span.through) >= 0);

// Merge a batch into what we have, by id. A fold stands for a range of work: once any real step of that range
// (within the same user segment before any subsequent real user boundary) is here, the work fold goes.
// A background fold stands for an entire round, including the opening input.
// An item that comes out the same keeps its old object, and a batch that changes nothing returns `have` itself: a new
// array re-renders the whole chat and re-runs every effect on its items, and in production one chat merged the same
// items again eight to ten times a second, each time laying the page out (docs/lessons/web.md).
//
// A running chat brings its items a few at a time and always at the end. Those are put there (appendLive) without
// sorting and scanning the whole conversation again, which took longer the longer it was: with several long chats open,
// one merge after another held the page for up to 26 s (docs/lessons/web.md, "A chat's live items"). Both ways give the
// same result, item for item and object for object.
export function mergeItems(have: Item[], batch: Item[]): Item[] {
  const next = appendLive(have, batch) ?? stabilizeById(have, mergeBatch(have, batch));
  mergedLists.add(next);
  return next;
}

/** The lists mergeItems made: in order, an id once, and no fold beside the work it stands for. */
const mergedLists = new WeakSet<Item[]>();

// A consumer may reuse a running total only across pure appends. Move the key rather
// than copying it: two updates based on the same old list can have different tails.
const appendKeys = new WeakMap<readonly Item[], object>();
export function appendKey(items: readonly Item[]): object {
  let key = appendKeys.get(items);
  if (!key) appendKeys.set(items, key = {});
  return key;
}

/** Where each item of a merged list is, by id (`from` more than its place now, as the oldest are cut), and the last line
 *  any of its folds reaches. It moves on to the list made from this one; a list merged into twice (React runs an updater
 *  again after an interrupted render) has it counted anew. */
type ListIndex = { at: Map<string, number>; from: number; foldedThrough: number };
const listIndexes = new WeakMap<Item[], ListIndex>();

function indexOfList(items: Item[]): ListIndex {
  const kept = listIndexes.get(items);
  if (kept) return kept;
  const index: ListIndex = { at: new Map(), from: 0, foldedThrough: -Infinity };
  items.forEach((it, i) => {
    index.at.set(it.id, i);
    if (it.fold) index.foldedThrough = Math.max(index.foldedThrough, it.fold.through_seq);
  });
  return index;
}

/** mergeBatch and stabilizeById for a batch that only goes on from the end of a merged list or renews items in place;
 *  undefined when it may do more than that: a fold, a person's message (it bounds the folds before it), an item that
 *  belongs further up or inside a fold, or one whose place or kind changed. */
function appendLive(have: Item[], batch: Item[]): Item[] | undefined {
  if (!mergedLists.has(have) || batch.some((it) => it.kind === "fold" || it.fold || isUserInput(it))) return undefined;
  const index = indexOfList(have);
  const added = new Map<string, number>();
  let prefix = appendKeys.get(have);
  let next = have;
  for (const it of batch) {
    const place = index.at.get(it.id);
    const at = place === undefined ? added.get(it.id) : place - index.from;
    if (at === undefined) {
      const last = next[next.length - 1];
      if (it.seq <= index.foldedThrough || (last && blockOrder(it, last) < 0)) return undefined;
      if (next === have) next = have.slice();
      added.set(it.id, next.length);
      next.push(it);
      continue;
    }
    const old = next[at];
    if (isUserInput(old) || old.seq !== it.seq || old.kind !== it.kind || old.role !== it.role) return undefined;
    const renewed = carryOver(old, it);
    if (sameValue(have[at], renewed)) {
      if (old !== have[at]) next[at] = have[at];
      continue;
    }
    if (next === have) next = have.slice();
    if (at < have.length) prefix = undefined;
    next[at] = renewed;
  }
  if (!added.size && next.every((it, i) => it === have[i])) {
    listIndexes.set(have, index);
    return have;
  }
  for (const [id, at] of added) index.at.set(id, at + index.from);
  if (prefix) {
    appendKeys.delete(have);
    appendKeys.set(next, prefix);
  }
  listIndexes.delete(have);
  listIndexes.set(next, index);
  return next;
}

/** `items` without the ones before `start`: a merged list cut so is still one, unless the cut goes
 *  through one line: a message left behind there may have bounded a fold that stays. */
export function withoutOldest(items: Item[], start: number): Item[] {
  if (start <= 0) return items;
  const rest = items.slice(start);
  if (!mergedLists.has(items) || !rest.length || items[start - 1].seq === rest[0].seq) return rest;
  mergedLists.add(rest);
  const index = listIndexes.get(items);
  if (index) {
    for (let i = 0; i < start; i++) index.at.delete(items[i].id);
    index.from += start;
    listIndexes.delete(items);
    listIndexes.set(rest, index);
  }
  return rest;
}

/** What of a catch-up (`batch`) joins the loaded rows. It can bring a line from before them again, written again where it
 *  stands (a command that ran for long and has ended, #41364). While older pages are not loaded (`more`) the page it is on
 *  brings it: in front of the rows it would be what the next older page starts before, and the lines between would never
 *  load. */
export function fromLoaded(rows: readonly Item[], more: boolean, batch: Item[]): Item[] {
  return more && rows.length ? batch.filter((it) => it.seq >= rows[0].seq) : batch;
}

/** `it` with what the item it replaces was marked with. */
function carryOver(old: Item | undefined, it: Item): Item {
  let next = old?.supervisionUser ? { ...it, supervisionUser: true } : it;
  if (old?.ownerAlertAttempt) next = { ...next, ownerAlertAttempt: true };
  if (old?.unrecoveredError) next = { ...next, unrecoveredError: true };
  const inheritedSpan = unionSpan(old?.protectedSpan, next.protectedSpan);
  if (inheritedSpan) next = { ...next, protectedSpan: inheritedSpan };
  if (old?.branch_group && !next.branch_group) next = { ...next, branch_group: old.branch_group };
  return next;
}

function mergeBatch(have: Item[], batch: Item[]): Item[] {
  const byId = new Map(have.map((i) => [i.id, i]));
  for (const it of batch) {
    const old = byId.get(it.id);
    let next = carryOver(old, it);
    const oldFold = old?.fold, nextFold = next.fold;
    if (old && oldFold && nextFold) {
      const oldSpan = unionSpan(foldSpanOf(old), old.protectedSpan)!;
      const newSpan = foldSpanOf(next);
      const startCmp = blockOrder(newSpan.from, oldSpan.from);
      const endCmp = blockOrder(newSpan.through, oldSpan.through);
      const uncovered = startCmp > 0 || endCmp < 0;
      const sameRange = startCmp === 0 && endCmp === 0;
      const keepSup = Boolean(oldFold.supervision_user && (sameRange || uncovered));
      const keepAlert = Boolean((foldHasOwnerAlert(oldFold) || legacyFoldMayHideOwnerAlert(oldFold)) &&
        (uncovered || (sameRange && nextFold.owner_alert !== "none")));
      const keepErr = Boolean(foldHasUnrecoveredError(oldFold) &&
        (uncovered || (sameRange && nextFold.unrecovered_error !== "none")));
      if (keepSup || keepAlert || keepErr) {
        next = {
          ...next,
          ...(keepAlert && uncovered && { ownerAlertAttempt: true }),
          ...(keepErr && uncovered && { unrecoveredError: true }),
          ...(uncovered && { protectedSpan: unionSpan(oldSpan, newSpan) }),
          fold: {
            ...nextFold,
            ...(keepSup && { supervision_user: true }),
            ...(keepAlert && { owner_alert: "attempt" }),
            ...(keepErr && { unrecovered_error: "unrecovered" }),
          },
        };
      } else if (!uncovered && nextFold.owner_alert === "none" && !nextFold.supervision_user && nextFold.unrecovered_error === "none") {
        delete next.protectedSpan;
      }
    }
    byId.set(it.id, next);
  }
  const ordered = [...byId.values()].sort(blockOrder);
  const folds = ordered.filter((i) => i.kind === "fold" && i.fold);
  if (!folds.length) return ordered;
  const users = realUserBoundaries(ordered);
  const boundaries = new Map(folds.map((fold) => [fold.id, nextUserBoundary(fold, users)]));
  const work = ordered.filter((i) => i.kind === "tool_use" || i.kind === "tool_result" || i.kind === "thinking" ||
    (i.kind === "text" && i.role === "assistant")); // text inside a fold's range is its narration; outside it is the answer
  // The server names a background fold after its first input. A bare tail from
  // live replay is not an expansion: without that input the closing sentence
  // would become the answer to the previous question.
  const closed = new Set(folds.filter((f) => isBackgroundFoldItem(f) &&
    (!f.id.startsWith("fold:") || byId.get(f.id.slice("fold:".length))?.seq !== f.seq)));
  const tails = coveredByFoldRanges(ordered, [...closed], boundaries);
  const keep = (f: Item) => {
    if (f.kind !== "fold" || !f.fold) return !tails?.has(f) || !canHideBackgroundReplay(f);
    if (isBackgroundFoldItem(f)) return closed.has(f);
    const [start, end] = foldRange(work, f, boundaries.get(f.id));
    return start === end;
  };
  // An overlapping page may replace only part of a fold. Its authoritative promotion and full protected span
  // must survive that replacement, even if a later prefix- or suffix-shortened clean fold arrives.
  const promoted = new Map<Item, Item>();
  for (const fold of folds) {
    const alert = foldHasOwnerAlert(fold.fold) || legacyFoldMayHideOwnerAlert(fold.fold);
    const error = foldHasUnrecoveredError(fold.fold);
    if (!fold.fold?.supervision_user && !alert && !error) continue;
    const [start, end] = foldRange(work, fold, boundaries.get(fold.id));
    const span = unionSpan(foldSpanOf(fold), fold.protectedSpan);
    for (let idx = start; idx < end; idx++) {
      const item = work[idx];
      const next = promoted.get(item) ?? { ...item };
      if (fold.fold?.supervision_user) next.supervisionUser = true;
      if (alert) next.ownerAlertAttempt = true;
      if (error) next.unrecoveredError = true;
      next.protectedSpan = unionSpan(next.protectedSpan, span);
      promoted.set(item, next);
    }
  }
  if (!promoted.size) return ordered.filter(keep);
  return ordered.map((item) => promoted.get(item) ?? item).filter(keep);
}

/** `have` without what a fold of this fresh page now stands for. Left in, a step kept from before the fold existed
 *  would make mergeItems drop the fold as if it had been expanded, and every other step in it would be lost.
 *  A fold spanning a real user boundary, or covering the prior segment's last assistant reply before a follow-up
 *  without a newer visible reply on `page`, is never allowed to discard those kept items (#32887). */
export function withoutFolded(have: Item[], page: Item[]): Item[] {
  const folds = page.filter((f) => f.fold);
  if (!folds.length) return have;
  const users = realUserBoundaries([...have, ...page]);
  const replies = sortItems(have.filter(isAnswerText));
  const pageReplies = sortItems(page.filter(isAnswerText));
  const safeFolds = folds.filter((f) => {
    const nextIndex = itemBound(users, f);
    const nextUser = users[nextIndex];
    if (!nextUser) return true;
    if (insideFold(nextUser, f)) return false;
    const prevUser = users[nextIndex - 1];
    const last = replies[itemBound(replies, nextUser) - 1];
    // Keep the first item when malformed input has equal ordering keys, matching the original forward scan.
    const lastReply = last ? replies[itemBound(replies, last)] : undefined;
    if (lastReply && prevUser && blockOrder(lastReply, prevUser) <= 0) return true;
    if (!lastReply || !insideFold(lastReply, f)) return true;
    const newer = pageReplies[itemBound(pageReplies, lastReply, "after")];
    return Boolean(newer && blockOrder(newer, nextUser) < 0);
  });
  if (!safeFolds.length) return have;
  const sortedHave = sortItems(have);
  const bgFolds = safeFolds.filter(isBackgroundFoldItem);
  const workFolds = safeFolds.filter((f) => !isBackgroundFoldItem(f));
  const bgCovered = coveredByFoldRanges(sortedHave, bgFolds);
  const workCovered = coveredByFoldRanges(sortedHave, workFolds);
  return have.filter((i) => {
    if (bgCovered?.has(i)) return false;
    if (i.kind === "fold" && i.fold && !isBackgroundFoldItem(i)) {
      return !workFolds.some((wf) => foldCovers(wf, i) && foldCoversSpan(wf, i.protectedSpan));
    }
    if ((i.kind === "thinking" || (i.kind === "text" && i.role === "assistant") || i.tool_use_id) && workCovered?.has(i)) {
      if (i.protectedSpan && !workFolds.some((wf) => insideFold(i, wf) && foldCoversSpan(wf, i.protectedSpan))) {
        return true;
      }
      return false;
    }
    return true;
  });
}

// Only the canonical persona-context tag is recognized.

const ATTR_RE = /(\w+)="([^"]*)"/g;

const NAMED_ENTITIES: Record<string, string> = { quot: '"', apos: "'", lt: "<", gt: ">", amp: "&" };

/** One pass, so an escaped entity stays itself; numeric ones too (Go's html.EscapeString writes `&#34;` and `&#39;`). */
function unescapeAttr(s: string) {
  return s.replace(/&(quot|apos|lt|gt|amp|#\d+|#[xX][0-9a-fA-F]+);/g, (m, e: string) => {
    if (e[0] !== "#") return NAMED_ENTITIES[e];
    const code = e[1] === "x" || e[1] === "X" ? parseInt(e.slice(2), 16) : Number(e.slice(1));
    return code > 0 && code <= 0x10ffff ? String.fromCodePoint(code) : m;
  });
}

/** A tag's `name="value"` attributes, unescaped. */
export function tagAttrs(attrs: string): Record<string, string> {
  const a: Record<string, string> = {};
  for (const m of attrs.matchAll(ATTR_RE)) a[m[1]] = unescapeAttr(m[2]);
  return a;
}

const VIDEO = ["mp4", "m4v", "mov", "webm", "mkv"];
const AUDIO = ["mp3", "m4a", "aac", "wav", "flac", "ogg", "opus"];
const DOCS = ["pdf", "docx", "doc", "pptx", "ppt", "xlsx", "xls", "rtf", "csv", "ipynb", "html", "zip", "key", "pages", "numbers"];

/** What a file is for its card: video / audio play in place, the rest open in the viewer. */
export function mediaKindOf(path: string): string {
  const ext = path.split(".").pop()?.toLowerCase() ?? "";
  return VIDEO.includes(ext) ? "video" : AUDIO.includes(ext) ? "audio" : isImagePath(path) ? "image" : "file";
}

/**
 * Absolute paths (/… or ~/…) to media and documents an answer names, in order, at most 8: shown as cards under it when
 * they exist on the machine. Code files are left to the path links in the text.
 */
export function replyPaths(text: string): string[] {
  const exts = [...VIDEO, ...AUDIO, ...IMAGE_EXTS, ...DOCS].join("|");
  // i18n-ignore: CJK punctuation around paths in the agent's reply
  const re = new RegExp(`(?:^|[\\s\`'"(（「:：])((?:~/|/(?!/))[^\\s\`'"()（）<>「」，。；！？]*\\.(?:${exts}))(?=$|[\\s\`'")）」，。；！？.,:;!?])`, "gim");
  const out: string[] = [];
  for (const m of text.matchAll(re)) if (!out.includes(m[1]) && out.length < 8) out.push(m[1]);
  return out;
}

// The node's <persona-view-errors> feedback after the assistant's snapshot (its last rich views failed their check):
// for the model, never the user's words. A hub before #4315 gave it as a user item of its own, or before the message.
const VIEW_ERRORS_RE = /<persona-view-errors\b[^>]*>[\s\S]*?<\/persona-view-errors>\s*/g;

/** What a user line says without the view feedback the node put before it (#4315). */
export function withoutViewErrors(raw: string): string {
  return raw.includes("<persona-view-errors") ? raw.replace(VIEW_ERRORS_RE, "") : raw;
}

/** An older hub's user item holding nothing but that feedback: no message of the user's. */
export function viewFeedbackOnly(it: Item): boolean {
  return it.role === "user" && it.kind === "text" && !!it.text?.includes("<persona-view-errors") && !withoutViewErrors(it.text).trim();
}

/** The hub's mid-turn interject note (server/internal/prompts/assistant/interject.md): instructions for the model
 *  inside `<persona-context kind="context" title="插话">`, never a quote the owner picked, so it never renders as one.
 *  The title is pinned by server/internal/node/assistant_interject_test.go. */
export const INTERJECT_TITLE = "插话"; // i18n-ignore: canonical hub prompt title

/** A persona-context block that is the hub's interject note rather than user-picked context. */
export function isInterjectContext(attrs: { kind?: string; title?: string }): boolean {
  return (attrs.kind ?? "context") === "context" && attrs.title === INTERJECT_TITLE;
}

const LEGACY_COMPACTION_RECOVERY_TITLES = new Set([
  "Compaction recovery",
  "压缩恢复块", // i18n-ignore: canonical persisted prompt title
  "圧縮後の復元", // i18n-ignore: canonical persisted prompt title
]);

/** Old recovery headers carry a checkpoint and omit the URL attribute that picked quotes serialize. */
function isCompactionRecoveryContext(attrs: { kind?: string; title?: string; url?: string; checkpoint?: string }): boolean {
  return attrs.kind === "compaction-recovery"
    || ((attrs.kind ?? "context") === "context" && Boolean(attrs.checkpoint?.trim()) && attrs.url === undefined
      && (attrs.title === undefined || LEGACY_COMPACTION_RECOVERY_TITLES.has(attrs.title)));
}

/** Projects context blocks after removing system recovery. Without a projection, other blocks keep their wire text. */
export function replaceUserContextBlocks(raw: string, project?: (block: ContextBlockSpan, attrs: Record<string, string>) => string): string {
  return replaceContextBlocks(raw, (block, whole) => {
    const attrs = tagAttrs(block.attrs);
    if (isCompactionRecoveryContext(attrs)) return "";
    return project ? project(block, attrs) : whole;
  });
}

export function parseUserText(raw: string): { text: string; inlineTrailer?: string; contexts: Context[]; files: AttachedFile[]; photos: string[]; side?: SideRequest } {
  const contexts: Context[] = [];
  let side: SideRequest | undefined;
  const files: AttachedFile[] = [];
  const photos: string[] = [];
  let text = replaceUserContextBlocks(withoutViewErrors(raw), (block, attrs) => {
    if (attrs.kind === "skill-instructions" || isInterjectContext(attrs)) return "";
    const { kind, title, url, ...rest } = attrs;
    const words = unescapeContextBody(block.body).trim();
    // the hub's note for the Agent: the bubble's label says what it means, never a quote the owner picked
    if (kind === SIDE_REQUEST_KIND) {
      side = { note: side?.note || words };
      return "";
    }
    contexts.push({ kind: kind ?? "context", title, url, text: kind === "forward" ? splitInlineTrailer(words).text : words, ...(Object.keys(rest).length ? { attrs: rest } : {}) });
    return "";
  });
  // Block-outer text may carry the same ContextBody escaping the hub applies to untrusted lines (e.g. a visitor
  // question moved after the folded protocol block): restore it losslessly so no "&lt;persona-context" leaks in the bubble.
  text = unescapeContextBody(text);
  text = text.replace(FILE_RE, (_, attrs: string) => {
    const a = tagAttrs(attrs);
    if (!a.path) return "";
    const num = (v: string | undefined) => (v !== undefined && Number.isFinite(Number(v)) ? Number(v) : undefined);
    files.push({ kind: a.kind || "file", path: a.path, name: a.name || a.path.split("/").pop() || a.path, size: num(a.size), duration: num(a.duration) });
    return "";
  });
  text = text
    .replace(/<pasted_content\b[^>]*>([\s\S]*?)<\/pasted_content>/g, "$1")
    // photos sent with the message (from the phone, the composer, a Codex local_image): the node saved them on the
    // machine and wrote their paths here; they show as thumbnails above the bubble (iOS AttachedImages). Only bare
    // tags are real attachments: a hub-escaped forged block (&lt;attached_images&gt;) stays here until restored below.
    .replace(/<attached_images>([\s\S]*?)<\/attached_images>/g, (_, body: string) => {
      for (const line of body.split("\n")) {
        const path = line.trim();
        // only absolute / home paths, as iOS UserBubble does: stray text in the block is not a photo
        if ((path.startsWith("/") || path.startsWith("~")) && !photos.includes(path)) photos.push(path);
      }
      return "";
    })
    // Restore hub-escaped block-outer attachment wrappers only after extraction, so a typed guest forgery is shown
    // as literal words instead of being swallowed into a fake thumbnail.
    .replace(/\[Image #\d+\]\s?/g, "");
  text = unescapeAttachedImagesBody(text).trim();
  if (text.includes("<persona-side-conversation")) {
    const bare = text.replace(SIDE_MARKER, "");
    if (bare !== text) {
      side ??= { note: "" };
      text = bare.trim();
    }
  }
  return { ...splitInlineTrailer(text), contexts, files, photos, ...(side ? { side } : {}) };
}

function isUserMessage(i: Item) {
  return i.role === "user" && (i.kind === "text" || (i.kind === "image" && !i.tool_use_id));
}

/** A runtime can replay one accepted input under a new transcript record. Keep its latest record for display,
 *  without deleting the earlier work or treating equal words from distinct sends as the same input. All blocks
 *  of a record stay together; a queued record may also contain separate sends with their own client IDs.
 *  A message Claude Code took back before answering it (Item.withdrawn, #24231) is left out too: the model never had it,
 *  so it is neither a sent message nor the start of a turn that waits for a reply. Its items stay in the transcript. */
function withoutReplayedInputs(all: Item[]): Item[] {
  const items = all.some((it) => it.withdrawn) ? all.filter((it) => !it.withdrawn) : all;
  const records = new Map<string, string>();
  for (const it of items) {
    if (isUserMessage(it) && it.client_msg_id && !injectedOf(it)) records.set(it.client_msg_id, it.id.split("#")[0]);
  }
  return items.filter((it) => !isUserMessage(it) || !it.client_msg_id || injectedOf(it) || records.get(it.client_msg_id) === it.id.split("#")[0]);
}

export function segments(items: Item[], results?: ReadonlyMap<string, Item>): Segment[] {
  const attached = attachedAgentNotices(items);
  const out: Segment[] = [];
  let cur: Segment | null = null;
  let lastUserEntry = "";
  const tools = new Map<string, Extract<Step, { kind: "tool" }>>();
  // Match settledInputGroup.observe and WithoutEarlierTurnEnds independently of bubble grouping.
  // A non-input breaks adjacency but leaves the opener available for a later duration.
  let ids: Set<string> | undefined;
  let previousInput: Item | undefined;
  let groupStart = 0;
  const observe = (it: Item) => {
    if (!it.queued && (isWake(it) || (isUserMessage(it) && !it.task && !it.tool_use_id))) {
      const hash = it.id.lastIndexOf("#");
      const continued = previousInput && it.seq === previousInput.seq && (it.seq > 0 ||
        (it.seq === 0 && hash > 0 && !ids?.has(it.id) &&
          previousInput.id.lastIndexOf("#") === hash && it.id.slice(0, hash) === previousInput.id.slice(0, hash)));
      if (!continued) {
        ids = new Set();
        groupStart = out.length - 1;
        if (isWake(it)) out[groupStart].foregroundBoundary = it;
      }
      ids!.add(it.id);
      previousInput = it;
      return;
    }

    const duration = (it.kind as string) === "turn_duration";
    const uid = (it as { turn_duration?: { user_item_id?: string } }).turn_duration?.user_item_id;
    // Legacy unbound ends and pages without an opener close in place. Skip earlier ends entirely.
    if (duration && uid && ids && !ids.has(uid) && !it.compact) return;
    previousInput = undefined;
    if (it.queued && it.role === "user") ids?.add(it.id);
    if (duration || it.compact || isInterruptNotice(it)) {
      for (let i = groupStart; i < out.length; i++) out[i].foregroundBoundary = it;
    }
  };

  const open = (id: string): Segment => {
    const s: Segment = { id, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] };
    out.push(s);
    return s;
  };

  for (const it of withoutReplayedInputs(items)) {
    const attachedNotice = attached.has(it.id);
    if (attachedNotice && !isWake(it)) {
      observe(it);
      continue;
    }
    const entry = it.id.split("#")[0];
    if (viewFeedbackOnly(it)) continue;
    if (isUserMessage(it)) {
      const injected = injectedOf(it);
      const itemSource = sourceOf(it, injected);
      const isClientOwnerSend = it.kind === "image"
        ? Boolean(it.client_msg_id)
        : Boolean(it.client_msg_id) && !recognizedAutomatedClientId(it, itemSource);
      // Coalesce untagged multipart continuation blocks into an injected input, while splitting out genuine
      // owner sends (client_msg_id) and preventing non-injected sourced relays from absorbing owner text.
      if (cur?.user?.injected && entry === lastUserEntry && !cur.steps.length && !cur.answer && !isClientOwnerSend && !cur.user.rawInput!.some((i) => i.id === it.id)) {
        observe(it);
        cur.user.rawInput!.push(it);
        if (it.kind === "image") cur.user.images.push(it);
        continue;
      }
      if (injected) {
        // The line stands for the input; the complete original remains available in the supervision trace.
        cur = open(`seg:${it.id}`);
        cur.user = { id: it.id, text: injected.line, images: [], queued: it.queued, ts: it.ts, contexts: [], injected, source: turnSource(it, injected), rawInput: [it] };
        cur.start = it.ts;
        lastUserEntry = entry;
        observe(it);
        continue;
      }
      // Keep default-off multipart continuations (same entry m#0 + untagged m#1) intact while still splitting
      // out positive distinct owner sends (client_msg_id) or distinct entries (M08).
      const splitFromSourced = Boolean(cur?.user?.source) && isClientOwnerSend;
      // blocks of one transcript line (text + its images) are one message
      if (!cur || !cur.user || cur.user.injected || splitFromSourced || entry !== lastUserEntry || cur.steps.length || cur.answer) {
        cur = open(`seg:${it.id}`);
        cur.user = { id: it.id, text: "", images: [], queued: it.queued, ts: it.ts, contexts: [], from: it.from || undefined, source: sourceOf(it, null), rawInput: [it] };
        cur.start = it.ts;
      } else {
        cur.user.rawInput!.push(it);
      }
      observe(it);
      lastUserEntry = entry;
      cur.user!.client_msg_id ??= it.client_msg_id || undefined;
      if (it.memory_injections?.length) {
        cur.memoryInjections = cur.memoryInjections ? [...cur.memoryInjections, ...it.memory_injections] : it.memory_injections;
      }
      if (it.before_compact) cur.user!.beforeCompact = true;
      if (it.retired_segment) cur.user!.retiredSegment = true;
      if (it.kind === "image") cur.user!.images.push(it);
      else {
        if (it.botmux) cur.user!.botmux ??= it.botmux;
        const p = parseUserText(it.text ?? "");
        if (p.text) {
          cur.user!.text = cur.user!.text ? `${cur.user!.text}\n${p.text}` : p.text;
          cur.user!.inlineTrailer = p.inlineTrailer;
        }
        for (const c of p.contexts) {
          if (c.kind === "message-source") continue;
          // a real switch is the divider, not a chip; a block that only looks like one (pasted, naming no engines) stays a chip
          const sw = engineSwitchOf(c);
          if (sw) cur.engineSwitch ??= sw;
          else cur.user!.contexts.push(c);
        }
        if (p.side && !cur.user!.side?.note) cur.user!.side = p.side;
        if (p.files.length) cur.user!.files = [...(cur.user!.files ?? []), ...p.files];
        if (p.photos.length) cur.user!.photos = [...new Set([...(cur.user!.photos ?? []), ...p.photos])];
      }
      continue;
    }
    if (!cur) {
      cur = open(`seg:${it.id}`);
      cur.start = it.ts;
    }
    observe(it);
    if (attachedNotice) continue; // chatLines counts this notice with its launching tool
    if (it.ts) cur.end = it.ts;
    countUsage(cur, it);
    if (cur.ttftMs === undefined && typeof it.ttft_ms === "number" && Number.isFinite(it.ttft_ms) && it.ttft_ms >= 0) {
      cur.ttftMs = it.ttft_ms;
    }
    switch (it.kind) {
      case "tool_use": {
        const st: Extract<Step, { kind: "tool" }> = { kind: "tool", id: it.id, use: it, result: results?.get(it.id) ?? (it.tool_use_id ? results?.get(it.tool_use_id) : undefined), images: [] };
        if (it.tool_use_id) tools.set(it.tool_use_id, st);
        cur.steps.push(st);
        cur.tools++;
        break;
      }
      case "tool_result": {
        const st = it.tool_use_id ? tools.get(it.tool_use_id) : undefined;
        if (st && !results?.has(st.id) && !results?.has(it.tool_use_id!)) st.result = it;
        break; // a result without its call (the call is on an earlier page) has nothing to show
      }
      case "image": {
        const st = it.tool_use_id ? tools.get(it.tool_use_id) : undefined;
        if (st) st.images.push(it);
        else cur.steps.push({ kind: "image", id: it.id, item: it });
        break;
      }
      case "visualization":
        cur.steps.push({ kind: "visualization", id: it.id, item: it });
        break;
      case "thinking":
        // an empty thought (Claude Code mostly writes them without words) still shows as "Thinking Ns"
        cur.steps.push({ kind: "thinking", id: it.id, item: it });
        if (it.text?.trim()) cur.thoughts++;
        break;
      case "text":
        if (it.text?.trim()) cur.steps.push({ kind: "text", id: it.id, item: it });
        else if (it.role === "assistant" && it.text) cur.blankReply = true;
        break;
      case "notice":
        cur.steps.push({ kind: "notice", id: it.id, item: it });
        break;
      case "fold":
        cur.steps.push({ kind: "fold", id: it.id, item: it });
        cur.folds.push(it);
        if (it.fold) {
          cur.tools += it.fold.tools;
          cur.thoughts += it.fold.thoughts;
          if (it.fold.until) cur.end = it.fold.until;
        }
        break;
    }
  }

  for (let i = groupStart + 1; i < out.length; i++) out[i].joinsTurn = true;

  // the answer: the last thing the agent said in the segment
  let previous: string | undefined;
  const clampTs = (ts: string | undefined, limit: string | undefined): string | undefined => {
    if (!ts || !limit) return ts;
    const a = Date.parse(ts), b = Date.parse(limit);
    return Number.isFinite(a) && Number.isFinite(b) && a > b ? limit : ts;
  };
  for (let idx = 0; idx < out.length; idx++) {
    const s = out[idx];
    const nextUserItem = out[idx + 1]?.user?.rawInput?.[0];
    const nextUserTs = nextUserItem && isRealUserBoundary(nextUserItem) ? out[idx + 1].user?.ts : undefined;
    if (nextUserItem && nextUserTs && s.folds.length) {
      let spanned = false;
      for (let j = 0; j < s.steps.length; j++) {
        const st = s.steps[j];
        if (st.kind !== "fold" || !st.item.fold || !insideFold(nextUserItem, st.item)) continue;
        spanned = true;
        const clampedUntil = clampTs(st.item.fold.until, nextUserTs);
        if (clampedUntil !== st.item.fold.until) {
          s.steps[j] = { ...st, item: { ...st.item, fold: { ...st.item.fold, until: clampedUntil } } };
        }
      }
      if (spanned) s.end = clampTs(s.end, nextUserTs);
    }
    for (let i = s.steps.length - 1; i >= 0; i--) {
      const st = s.steps[i];
      if (st.kind === "text") {
        s.answer = st.item;
        s.steps.splice(i, 1);
        break;
      }
    }
    s.replies = s.steps.filter((x) => x.kind === "text").length;
    previous = continueSourceLabel(s, previous);
  }
  return out;
}

export interface ForegroundTurn {
  input?: Pick<Item, "id" | "ts">;
  steps: readonly Step[];
  answer?: Item;
}

/** A segment can contain work from several turns. Older steps remain inspectable, even when a close or wake
 *  leaves an unresolved call behind. Only steps after the latest boundary can describe the current foreground. */
export function foregroundTurnOf(seg: Segment | undefined): ForegroundTurn | undefined {
  if (!seg) return undefined;
  const boundary = seg.foregroundBoundary;
  if (!boundary) return { input: seg.user, steps: seg.steps, answer: seg.answer };

  const steps = seg.steps.filter((step) => blockOrder(step.kind === "tool" ? step.use : step.item, boundary) > 0);
  const firstWork = steps.find((step) => step.kind === "tool" || step.kind === "thinking");
  const firstWorkItem = firstWork?.kind === "tool" ? firstWork.use : firstWork?.item;
  const input = isWake(boundary) ? boundary : firstWorkItem;
  const answer = seg.answer;
  const answered = answer && blockOrder(answer, boundary) > 0 &&
    !steps.some((step) => step.kind === "thinking" && step.item.text?.trim() && blockOrder(step.item, answer) > 0);
  return { input, steps, answer: answered ? answer : undefined };
}

/** Whether the open turn still waits for a tool, in any of its segments. A boundary settles everything before it. */
export function foregroundToolPending(segs: readonly Segment[]): boolean {
  for (let i = segs.length - 1; i >= 0; i--) {
    if (foregroundTurnOf(segs[i])!.steps.some((step) => step.kind === "tool" && !step.result)) return true;
    if (segs[i].foregroundBoundary || !segs[i].joinsTurn) return false;
  }
  return false;
}

/** Keep consecutive provenance labels quiet without hiding any individual message. */
function continueSourceLabel(seg: Segment, previous: string | undefined): string | undefined {
  const user = seg.user;
  if (!user?.source) return;
  const key = sourceKey(user.source);
  user.continuedSource = previous === key;
  return seg.steps.length || seg.answer ? undefined : key;
}

/** The agent's words in a pushed batch that the chat did not have yet: they just came in (their words fade in once). */
export function freshWords(have: Item[], pushed: Item[]): string[] {
  const known = new Set(have.map((i) => i.id));
  return pushed.filter((i) => i.role === "assistant" && i.kind === "text" && !known.has(i.id)).map((i) => i.id);
}

/** A segment's steps with its answer back in its place: what lib/work-groups.ts groups. */
export function exchangeSteps(s: Segment): Step[] {
  if (!s.answer) return s.steps;
  const a = s.answer;
  const at = s.steps.findIndex((st) => blockOrder(st.kind === "tool" ? st.use : st.item, a) > 0);
  const step: Step = { kind: "text", id: a.id, item: a };
  return at < 0 ? [...s.steps, step] : [...s.steps.slice(0, at), step, ...s.steps.slice(at)];
}

/** Presentation identity for an exchange without input: a fold and its real nonzero block share the source sequence. */
export function segmentIdentity(s: Segment): string {
  if (s.user) return s.id;
  const first = s.steps[0];
  let seq = first ? (first.kind === "tool" ? first.use.seq : first.item.seq) : undefined;
  if (s.answer && (seq === undefined || s.answer.seq < seq)) seq = s.answer.seq;
  return seq !== undefined && Number.isFinite(seq) ? `exchange-${seq}` : s.id;
}

export type PickToolField = (...keys: string[]) => string;

/** A table's entry for a key that comes from data (a tool's name, a word of it): its own entries only, so a tool or a
 *  word called "constructor" or "toString" is not mistaken for one of Object's methods. */
export function ownEntry<T>(table: Record<string, T>, key: string): T | undefined {
  return Object.hasOwn(table, key) ? table[key] : undefined;
}

/** Words spelled their own way wherever they show up in a name (iOS ToolNaming.spelled). */
// i18n-ignore-start: product names and acronyms, the same in every language
const SPELLED: Record<string, string> = {
  api: "API", ai: "AI", aws: "AWS", ci: "CI", cli: "CLI", csv: "CSV", devtools: "DevTools", dns: "DNS", gcp: "GCP", github: "GitHub",
  gitlab: "GitLab", graphql: "GraphQL", html: "HTML", http: "HTTP", https: "HTTPS", id: "ID", ids: "IDs", ide: "IDE", ios: "iOS",
  json: "JSON", llm: "LLM", lsp: "LSP", macos: "macOS", mcp: "MCP", oauth: "OAuth", openai: "OpenAI", pdf: "PDF", pr: "PR", prs: "PRs",
  sdk: "SDK", sql: "SQL", ssh: "SSH", ui: "UI", uri: "URI", url: "URL", urls: "URLs", youtube: "YouTube",
};
// i18n-ignore-end
const SPELLED_VALUES = new Set(Object.values(SPELLED));

/** An identifier cut into words at _ - . / : and spaces, and where camel case turns ("getPRComments": get, PR, Comments). */
export function nameWords(id: string): string[] {
  return id
    .split(/[_\-./: ]+/)
    .flatMap((part) => part.split(/(?<=[a-z0-9])(?=[A-Z])|(?<=[A-Z])(?=[A-Z][a-z])/))
    .filter(Boolean);
}

/** An identifier in words, the first capitalized: "create_issue" is "Create issue", "getPRComments" "Get PR comments" (iOS ToolNaming.humanize). */
export function humanizeTool(id: string): string {
  const words = nameWords(id).map((w) => ownEntry(SPELLED, w.toLowerCase()) ?? (w.length > 1 && /^[A-Z0-9]+$/.test(w) ? w : w.toLowerCase()));
  if (!words.length) return "";
  const [first, ...rest] = words;
  return [SPELLED_VALUES.has(first) ? first : first.charAt(0).toUpperCase() + first.slice(1), ...rest].join(" ");
}

/** An MCP server's name as a name: "github" is "GitHub", "chrome-devtools" "Chrome DevTools"; a plugin's server and a
 *  claude.ai connector read as their own name, once (iOS ToolNaming.serverName). */
export function mcpServerName(server: string): string {
  let s = server;
  for (const prefix of ["plugin_", "claude_ai_"]) if (s.startsWith(prefix) && s.length > prefix.length) s = s.slice(prefix.length);
  let words = nameWords(s);
  const half = words.length / 2;
  if (half >= 1 && Number.isInteger(half) && words.slice(0, half).join(" ").toLowerCase() === words.slice(half).join(" ").toLowerCase()) words = words.slice(0, half);
  return words.map((w) => ownEntry(SPELLED, w.toLowerCase()) ?? w.charAt(0).toUpperCase() + w.slice(1)).join(" ");
}

export const TOOL_LABEL: Record<string, string> = {
  Bash: t("lib-turns.tool_run"),
  exec_command: t("lib-turns.tool_run"),
  shell: t("lib-turns.tool_run"),
  Read: t("lib-turns.tool_read"),
  Edit: t("lib-turns.tool_edit"),
  MultiEdit: t("lib-turns.tool_edit"),
  Write: t("lib-turns.tool_write"),
  Grep: t("lib-turns.tool_search"),
  Glob: t("lib-turns.tool_find_files"),
  WebFetch: t("lib-turns.tool_open_web_page"),
  WebSearch: t("lib-turns.tool_search_web"),
  Task: t("lib-turns.tool_subagent"),
  Agent: t("lib-turns.tool_subagent"),
  TodoWrite: t("lib-turns.tool_todos"),
  ToolSearch: t("lib-turns.tool_load_tools"),
  Skill: t("lib-turns.tool_skill"),
  AskUserQuestion: t("lib-turns.tool_question"),
  ExitPlanMode: t("lib-turns.tool_plan"),
  apply_patch: t("lib-turns.tool_change"),
};

export { stripToolResultTimestampHeaders };

export function toolLabel(rawName?: string): string {
  const name = canonicalMcpToolName(rawName);
  if (!name) return t("lib-turns.tool");
  const label = ownEntry(TOOL_LABEL, name);
  if (label) return label;
  // mcp__<server>__<tool>, and the server may have underscores itself (mcp__plugin_x_y__tool), like the apps
  if (name.startsWith("mcp__")) return name.slice(name.lastIndexOf("__") + 2).replace(/_/g, " ");
  return name;
}

/** The server part of mcp__<server>__<tool> ("mcp__<server>" alone for a server-wide request), else null. */
export function mcpServer(rawName?: string): string | null {
  const name = canonicalMcpToolName(rawName);
  if (!name?.startsWith("mcp__")) return null;
  const rest = name.slice(5);
  const i = rest.lastIndexOf("__");
  return i > 0 ? rest.slice(0, i) : rest || null;
}

/** A tool's name for a sentence (a permission card): Persona's own MCP tool as "Persona · mail send", another server's
 *  in words ("GitHub · Create issue", #2986), others as written. */
export function toolDisplayName(rawName?: string): string {
  const name = canonicalMcpToolName(rawName);
  const server = mcpServer(name);
  if (server === null) return name || toolLabel();
  const raw = name!.slice(5 + server.length + 2);
  if (isPersonaMcpServer(server)) return raw ? `Persona · ${raw.replace(/_/g, " ")}` : "Persona";
  const tool = humanizeTool(raw);
  return tool ? `${mcpServerName(server)} · ${tool}` : mcpServerName(server);
}

// ── exchanges and lines (iOS ChatBlock.build + ChatLines) ──────────────────────────
// Items group into exchanges (`Turn`): what you said (messages typed while the agent worked join the exchange they were
// sent during), everything the agent did, and its answer; recaps stand between them. A background task that wakes the
// idle agent starts an exchange of its own (#9140): the turn before it had ended, and its last words stay its answer.
// The lines are then what the chat draws, one per row.

export interface Turn {
  id: string;
  /** Your messages and their pictures. */
  users: Item[];
  /** Everything the agent did (no input of yours), the answer included. */
  process: Item[];
  answer?: Item;
  /** Notices that close the exchange visibly ("Interrupted"). */
  trailing: Item[];
  /** Messages and steps in arrival order (how the exchange is drawn). */
  ordered: Item[];
}

export type Block = { kind: "turn"; turn: Turn } | { kind: "row"; item: Item };

/** One of your messages, or a picture sent with one. */
export function isUserInput(i: Item): boolean {
  return i.role === "user" && (i.kind === "text" || (i.kind === "image" && !i.tool_use_id));
}

export function isAnswerText(i: Item): boolean {
  return i.role === "assistant" && i.kind === "text" && Boolean(i.text?.trim());
}

export function replyTailItem(rows: readonly Item[]): Item | undefined {
  return rows.findLast((i) => isAnswerText(i) || i.kind === "tool_use" ||
    (i.kind === "thinking" && Boolean(i.text?.trim())) || i.kind === "fold" || i.wake ||
    (!i.withdrawn && !viewFeedbackOnly(i) && isUserInput(i)));
}

/** Narration before later work belongs in the tool summary. Late results and empty thinking can follow a reply. */
export function savedReply(rows: readonly Item[], prior?: Item): Item | undefined {
  const tail = replyTailItem(rows);
  return tail && isAnswerText(tail) && !tail.narration && !tail.codex_heartbeat_quiet &&
    (tail.id !== prior?.id || tail.text !== prior?.text) ? tail : undefined;
}

/** What woke the idle agent (docs/protocol/protocol.md `wake`): a background task's notice, or a subagent's report as
 *  its call's result. The turn before it was over, so it starts an exchange as a message does (#9140). */
const isWake = (i: Item) => i.wake === true;

function newTurn(id: string): Turn {
  return { id, users: [], process: [], trailing: [], ordered: [] };
}

/** Visibility is round-wide and derived again after every page merge. Arguments alone never prove success. `newsFolds`:
 *  full-caliber folding, where an explicit P1 notify_user without the owner's own words is background news, not a
 *  promotion — the same reading the category makes. */
function supervisionDisposition(
  ordered: Item[],
  results: ReadonlyMap<string, Item> | undefined,
  active: boolean,
  newsFolds = false,
  pending?: ActivePendingSignals,
  strictDetach = false,
): "user" | "silent" | undefined {
  let silent = false;
  for (const use of ordered) {
    if (use.supervisionUser || use.supervision_user || use.fold?.supervision_user || injectedOf(use)?.level === "user") return "user";
    if (use.kind !== "tool_use") continue;
    const { bareName: name, input } = readPersonaToolCall(use);
    if (!name) continue;
    const result = results?.get(use.id) ?? (use.tool_use_id ? results?.get(use.tool_use_id) : undefined);
    // An unpaired or truncated task_review is a hard boundary in every projection, including the legacy triage
    // activity path: returning "user" keeps the round on the main timeline instead of tagging it activity:true and
    // letting splitBackgroundActivity hide it. Must precede the error skip so a truncated error receipt stays visible
    // too; mirrors roundSignal (#36137).
    if (name === "task_review" && (!result || isIncompleteTool(result) || isIncompleteTool(use))) return "user";
    if (result?.is_error) continue;
    // A waiting question is user-facing before its receipt arrives. Under full folding, once ask_user has settled
    // (not in active pending sets) it auto-collapses into the unified background summary instead of staying open forever.
    if (name === "ask_user") {
      if (newsFolds ? (active || isActiveAskUserCall(use, result, pending)) : (active || result)) return "user";
      continue;
    }
    if (name === "notify_user" && result && !(newsFolds && backgroundNewsNotice(input))) return "user";
    // An internal custody-chain ask_escalate climb reports `{"background": true}` (or legacy internal text): the owner is not asked.
    if (name === "ask_escalate") {
      if (strictDetach ? !strictInternalEscalate(result) : (!result || receiptOf(result)?.background !== true)) return "user";
      continue;
    }
    if (!result || name !== "task_review" && name !== "supervision_finish" && name !== "interaction_answer") continue;
    let receipt: { background?: boolean; visibility?: string; noop?: boolean; downgraded?: boolean } | undefined;
    try { receipt = JSON.parse(stripToolResultTimestampHeaders(result.text ?? "")); } catch { /* Legacy receipts carry no flags. */ }
    if (name === "task_review") {
      // A server clip marks large arguments with zz_persona_clipped while leaving stored.complete/full_size empty
      // (clip_bound.go), so the incomplete-tool guard above cannot see it. Align with roundSignal: a clipped input
      // is not trustworthy enough to accept as a foldable review and stays user-visible (#36137).
      if (!input || isClippedObj(input)) return "user";
      const verdict = input.verdict;
      if (verdict === "needs_user") return "user";
      if (verdict === "accepted" && (input.user_check === true || (strictDetach && !strictInternalReview(result)))) return "user";
      if ((verdict === "parked" || verdict === "rework" || strictDetach) && taskReviewEscalatedToOwner(result)) return "user";
    } else {
      if (receipt?.visibility === "user") return "user";
      if (receipt?.noop !== true && receipt?.downgraded !== true) silent ||= receipt?.visibility === "silent";
    }
  }
  return silent ? "silent" : undefined;
}

export function supervisionVisible(ordered: Item[], results: ReadonlyMap<string, Item>, live: boolean, routineMainRelay = false, attentionReply?: string): boolean {
  const disposition = supervisionDisposition(ordered, results, live);
  return disposition === "user" || !live && hasBackgroundReply(ordered, routineMainRelay || disposition === "silent", attentionReply);
}

const SILENT_FINISH_GENERATION_ERROR = "response encountered a generation error";

/** Trailing empty-reply or generation-error noise emitted after a completed silent supervision_finish. */
function isSilentFinishTailNoise(text: string | undefined): boolean {
  const trimmed = (text ?? "").trim();
  if (!trimmed) return true;
  const lower = trimmed.toLowerCase().replace(/^api error:\s*/, "").trim();
  return lower.includes(SILENT_FINISH_GENERATION_ERROR) ||
    lower === "no response returned. please try again." ||
    lower === "no response returned.";
}

/** What the runtime itself writes after a silent finish: no part of the round's outcome. */
const isSilentFinishTailItem = (it: Item): boolean => !isInterruptNotice(it) &&
  (it.role === "assistant" && it.kind === "text" && !it.narration || it.kind === "notice" && !it.task && !it.wake) && isSilentFinishTailNoise(it.text);

/** Whether the round has a failure the owner must see (isRoundFailure). It reads the raw items, which every page, push and
 *  cache has; the hub's own verdict is missing from several of them (#45094). */
function roundFailed(ordered: readonly Item[], silentSeq: number): boolean {
  return ordered.some((it) => isRoundFailure(it) && (Boolean(it.model_refusal) || silentSeq < 0 || it.seq <= silentSeq || !isSilentFinishTailItem(it)));
}

function lastSilentFinishSeq(ordered: readonly Item[], results: ReadonlyMap<string, Item>): number {
  const useByResultId = new Map<string, Item>();
  for (const it of ordered) {
    if (it.kind !== "tool_use") continue;
    const res = results.get(it.id);
    if (res) useByResultId.set(res.id, it);
  }
  let seq = -1;
  for (const it of ordered) {
    if (isInterruptNotice(it)) {
      if (seq < 0) return -1;
      continue;
    }
    if (it.kind === "tool_use") {
      seq = -1;
      continue;
    }
    if (it.kind !== "tool_result") continue;
    if (it.is_error && it.tool_use_id) return -1;
    const use = useByResultId.get(it.id);
    if (use) {
      const { bareName } = readPersonaToolCall(use);
      if (bareName === "supervision_finish" || bareName === "interaction_answer") {
        try {
          const receipt = JSON.parse(stripToolResultTimestampHeaders(it.text ?? "")) as { visibility?: string; noop?: boolean; downgraded?: boolean };
          if (receipt?.noop === true || receipt?.downgraded === true) return -1;
          if (receipt?.visibility === "silent") {
            seq = Math.max(it.seq, use.seq);
            continue;
          }
        } catch { /* ignore */ }
      }
    }
    seq = -1;
  }
  return seq;
}

function stripSilentFinishTailNoise(lines: ChatLine[], ordered: Item[], silentSeq: number): { lines: ChatLine[]; ordered: Item[] } {
  if (silentSeq < 0) return { lines, ordered };
  const cleanOrdered = ordered.filter((it) => it.seq <= silentSeq || !isSilentFinishTailItem(it));
  const cleanLines: ChatLine[] = [];
  for (const line of lines) {
    if (line.kind === "notice" && line.item.seq > silentSeq && !isInterruptNotice(line.item) && !line.item.task && !line.item.wake && isSilentFinishTailNoise(line.item.text)) {
      continue;
    }
    if (line.kind === "apiError" && line.item.seq > silentSeq && isSilentFinishTailNoise(line.item.text)) {
      continue;
    }
    if (line.kind === "segment") {
      const e = lineError(line);
      if (e && e.item.seq > silentSeq && isSilentFinishTailNoise(e.item.text)) {
        if (e.rest) {
          cleanLines.push(
            e.rest.kind === "segment"
              ? { ...e.rest, seg: { ...e.rest.seg, cut: line.seg.cut } }
              : e.rest,
          );
        }
        continue;
      }
    }
    cleanLines.push(line);
  }
  return { lines: cleanLines, ordered: cleanOrdered };
}

function hasCompletedSilentFinishLine(line: ChatLine): boolean {
  if (line.kind === "supervision" && line.source?.kind === "reaction" && line.activity) return true;
  if (line.kind === "supervision" && line.lines.some((child) => child.kind === "notice" && isInterruptNotice(child.item))) return false;
  const segs = line.kind === "supervision"
    ? line.lines.flatMap((child) => (child.kind === "segment" ? [child.seg] : []))
    : line.kind === "segment" ? [line.seg] : [];
  let silent = false;
  for (const seg of segs) {
    if (seg.cut) return false;
    for (const step of seg.steps) {
      if (step.kind === "notice" && isInterruptNotice(step.item)) return false;
      if (step.kind !== "tool") continue;
      if (!step.result || step.result.is_error) return false;
      const { bareName } = readPersonaToolCall(step.use);
      if (bareName === "supervision_finish" || bareName === "interaction_answer") {
        try {
          const receipt = JSON.parse(stripToolResultTimestampHeaders(step.result.text ?? "")) as { visibility?: string; noop?: boolean; downgraded?: boolean };
          if (receipt?.visibility === "user" || receipt?.noop === true || receipt?.downgraded === true) return false;
          if (receipt?.visibility === "silent") {
            silent = true;
            continue;
          }
        } catch { /* ignore */ }
      }
      silent = false;
    }
  }
  return silent;
}

/** An answer ends the round's work. Older runtimes also emit plain intermediate text before their next call. */
function hasBackgroundReply(items: Item[], quiet: boolean, attentionReply?: string): boolean {
  let last: Item | undefined;
  for (const item of items) {
    const relevant = isAnswerText(item) || item.kind === "tool_use" || item.kind === "thinking" || item.kind === "fold" ||
      item.wake || item.model_refusal || isInterruptNotice(item);
    if (relevant && (!last || blockOrder(last, item) < 0)) last = item;
  }
  if (!last || !isAnswerText(last) || last.narration || last.codex_heartbeat_quiet) return false;
  return !quiet || last.id === attentionReply || parseAPIError(last.text) !== null;
}

/** Injected task notices keep their dedicated row. Raw input retains its wire provenance. */
function turnSource(item: Item, injected: Injected | null): MessageSource | undefined {
  return injected?.kind === "task_notice" ? undefined : sourceOf(item, injected);
}

/** The input's source when its round folds in the main conversation. Only scheduled follow-ups start such a round. */
export function backgroundSource(it: Item): MessageSource | undefined {
  if (!isUserInput(it) || it.kind !== "text") return undefined;
  const injected = injectedOf(it);
  const source = turnSource(it, injected);
  const kind = source?.kind;
  if (kind === "followup" && (!source?.title?.trim() || injected?.state === "limit_continue" || injected?.state === "wake")) return undefined;
  if (kind === "conversation" || kind === "patrol" || kind === "notice" || kind === "followup") return source;
}

/** Full-caliber folding's round opener (lib/main-chat-fold.ts): also a scheduled task's, an extension event's or a
 *  task notice's input, which the older rules never fold on their own. An unknown kind (a meeting…) opens no round. */
const PROMOTED_SOURCES: ReadonlySet<string> = new Set(["conversation", "patrol", "followup", "notice", "extension"]);
function fullFoldSource(it: Item): MessageSource | undefined {
  if (!isUserInput(it) || it.kind !== "text") return undefined;
  const injected = injectedOf(it);
  // A task notice keeps its dedicated row everywhere else; folding opens a round here so its done state can fold.
  if (injected?.kind === "task_notice") return injected.state === "done" ? { kind: "notice", title: injected.title } : undefined;
  const source = turnSource(it, injected);
  return source && (PROMOTED_SOURCES.has(source.kind) || source.kind === "scheduled_task") ? source : undefined;
}

function isSupervisionInput(item: Item, strictDetach = false): boolean {
  const inj = injectedOf(item);
  if (item.source?.kind === "supervision" || inj?.state === "supervise") return true;
  return strictDetach && item.kind === "text" && sourceOf(item, inj)?.kind === "supervision";
}

/** `background`: background rounds are separate rounds like supervision ones (a queued real message never joins them).
 *  `wide`: full-caliber folding, where a scheduled task's or extension event's input opens its own round too. */
export function buildBlocks(items: readonly Item[], background = false, wide = false, strictDetach = false): Block[] {
  const blocks: Block[] = [];
  let cur: Turn | null = null;
  let lastUserEntry = "";
  let lastUserSeq = 0;
  let supervisionRound = false;

  const close = () => {
    if (!cur) return;
    // the answer is the exchange's latest words
    cur.answer = [...cur.process].reverse().find(isAnswerText);
    blocks.push({ kind: "turn", turn: cur });
    cur = null;
  };
  const add = (t: Turn, it: Item, process = true) => {
    if (process) t.process.push(it);
    t.ordered.push(it);
  };

  for (const [i, it] of items.entries()) {
    if (viewFeedbackOnly(it)) continue;
    if (isUserInput(it)) {
      const entry = it.id.split("#")[0];
      const hasPart = it.id.includes("#");
      const sameEntry = (x: Item) => {
        const xBase = x.id.split("#")[0];
        if (entry && xBase && (hasPart || x.id.includes("#"))) return xBase === entry;
        return it.seq > 0 && x.seq === it.seq;
      };
      // Coalesced blocks in the same transcript entry (including across an intervening tool_result, R9-01) stay together.
      let sameMessage = false;
      if (cur && ((entry !== "" && entry === lastUserEntry) || (!hasPart && it.seq > 0 && it.seq === lastUserSeq))) {
        let j = cur.ordered.length - 1;
        while (j >= 0 && !isUserInput(cur.ordered[j]) && cur.ordered[j].kind === "tool_result" && sameEntry(cur.ordered[j])) j--;
        sameMessage = j >= 0 && isUserInput(cur.ordered[j]) && sameEntry(cur.ordered[j]);
      }
      const supervision = isSupervisionInput(it, strictDetach) || sourceOf(it, null)?.kind === "reaction" || (background && (wide ? fullFoldSource(it) : backgroundSource(it)) !== undefined);
      const supervising = supervisionRound;
      if (cur && (sameMessage || (it.queued && !supervision && !supervising))) {
        cur.users.push(it);
        add(cur, it, false);
      } else {
        close();
        cur = newTurn(it.id);
        cur.users.push(it);
        add(cur, it, false);
      }
      if (!sameMessage) supervisionRound = supervision;
      lastUserEntry = entry;
      lastUserSeq = it.seq;
      continue;
    }
    if (isWake(it)) {
      // A background task woke the idle agent: the turn before it was over, and the last words of that turn stay its
      // answer. The work it woke is an exchange of its own that opens with the notice, where a message would be
      // (#9140: kept in the exchange before it, each woken turn's last words took the answer's place and the real
      // answer folded into the work). After a recap it simply follows the recap.
      close();
      cur = newTurn(it.id);
      add(cur, it);
      continue;
    }
    // a compaction is a divider of its own after the exchange; in the middle of work (more of it follows) it stays a
    // step of that work, so an auto-compaction does not split the exchange. A standalone compaction (/compact, manual,
    // or idle) always closes the exchange before it so post-checkpoint continuation never swallows the prior answer.
    if (isCompaction(it)) {
      const next = items[i + 1];
      if (cur && next && !isUserInput(next) && !isStandaloneCompaction(it)) {
        add(cur, it);
        continue;
      }
      close();
      blocks.push({ kind: "row", item: it });
      continue;
    }
    // a switch of the model (#26534) closes the exchange before it, whose work it is no part of (it may come hours
    // later), and draws nothing of its own: the next reply says it (markReplyModels)
    if (it.kind === "recap" || isCompactionCommand(it) || isModelSwitch(it) || isBackgroundFoldItem(it)) {
      close();
      blocks.push({ kind: "row", item: it });
      continue;
    }
    if (it.kind === "notice" && (it.model_refusal || isTerminalAPIErrorNotice(it))) {
      // #2528 & #18428: an upstream refusal or terminal API error notice is a line of its own after the exchange, never
      // folded into the work row where it would go unseen or make the turn look empty.
      if (!cur) cur = newTurn(it.id);
      cur.trailing.push(it);
      continue;
    }
    if (it.kind === "notice") {
      if (!cur) {
        // e.g. a background command finishing after a recap: part of the (next) work, never its own line
        cur = newTurn(it.id);
        add(cur, it);
      } else if (isInterruptNotice(it)) {
        cur.trailing.push(it);
      } else {
        add(cur, it);
      }
      continue;
    }
    if (!cur) cur = newTurn(it.id);
    add(cur, it);
  }
  close();
  return blocks;
}

/** The notice of a switch of the model (Item.model_switch, #26534). */
export const isModelSwitch = (it: Item): boolean => it.kind === "notice" && typeof it.model_switch === "string";

/** What opened an exchange: a message, a wake, a background fold, or the first work after the one before it ended. */
export interface ExchangeOpening {
  id: string;
  at?: string;
}

/** What belongs to earlier work wherever it lands: a call's result or picture, and the record of a turn's end. */
export const isLateRecord = (it: Item): boolean => !isWake(it) &&
  (it.kind === "tool_result" || (it.kind === "image" && Boolean(it.tool_use_id)) || (it.kind as string) === "turn_duration");

/** The exchange each item is in, for placing the feed's cards (docs/protocol/protocol.md, "Exchanges"). It reads the
 *  transcript and not the lines, which draw an error or a refusal apart from the work around it. The first row of a
 *  `complete` transcript opens one whatever it is. Before that, rows began on a page not loaded yet and are absent, and
 *  so is a late record, which says nothing about where it lands. */
export function exchangeOpenings(items: Item[], complete: boolean): Map<string, ExchangeOpening> {
  const attached = attachedAgentNotices(items);
  const out = new Map<string, ExchangeOpening>();
  let opening: ExchangeOpening | undefined;
  let ended = complete, working = false;
  for (const it of foldCompactions(withoutReplayedInputs(items).filter((i) => !attached.has(i.id)))) {
    if (viewFeedbackOnly(it) || isLateRecord(it)) continue;
    const fold = isBackgroundFoldItem(it), compaction = compactionNotice(it);
    const closes = it.kind === "recap" || isModelSwitch(it) || fold;
    const work = !closes && !compaction;
    const opens = isUserInput(it) || isWake(it) || fold || (ended && work);
    if (opens || (complete && !opening)) opening = { id: it.id, at: it.ts };
    if (opens) ended = false;
    if (work) working = true;
    // An automatic compaction ends nothing in the middle of work. With no work above it, it stands alone.
    if (closes || compaction === "ended" || (compaction && !working)) {
      ended = true;
      working = false;
    }
    if (opening) out.set(it.id, opening);
  }
  return out;
}

/** Whether a line is known to draw nothing: a switch of the model or a refusal that a divider or the next reply's label
 *  says already. The chat gives it no place. */
export const isSaidOnDivider = (line: ChatLine): boolean =>
  line.kind === "notice" && line.onDivider === true && (typeof line.item.model_switch === "string" || Boolean(line.item.model_refusal));

/** The transcript's "Interrupted" notice: a line of its own after the exchange it stopped. */
export function isInterruptNotice(it: Item): boolean {
  // The hub may already have localized the canonical transcript marker.
  return it.kind === "notice" && !it.task && (it.text === "已中断" || it.text === "Interrupted" || it.text === "中断しました"); // i18n-ignore: transcript markers
}

// i18n-ignore: transcript.APIRetrying stays in Chinese so clients recognize live retry notices
const API_RETRYING_SUFFIX = "（正在重试）";

/** A terminal model API error notice (not an in-flight retry attempt), promoted to its own line after the exchange. */
export function isTerminalAPIErrorNotice(it: Item): boolean {
  if (it.kind !== "notice" || it.task || it.wake) return false;
  const text = it.text?.trimEnd() ?? "";
  if (!text || text.endsWith(API_RETRYING_SUFFIX)) return false;
  return parseAPIError(text) !== null;
}

export type ChatLine =
  /** A quiet supervision round, including all its segments and notices, never the next real input. `source`: a
   *  background round's (another conversation, a scheduled task, a follow-up); absent for supervision. */
  | { kind: "supervision"; id: string; lines: ChatLine[]; live: boolean; source?: MessageSource;
    /** Main only: this round and its feed interval belong in Background activity. */
    activity?: true; detached?: true; start?: string; until?: string;
    /** Full-caliber folding's classification (lib/main-chat-fold.ts), for the inline background grouping; absent under the older
     *  rules, where only supervision-shaped rounds fold. */
    foldCategory?: BackgroundFoldCategory }
  /** Server-side cross-turn background fold placeholder (`KindFold(scope="background")`), lazily expanded on demand. */
  | { kind: "background_fold"; id: string; item: Item }
  /** A message (or none), one work row for what the agent did after it, the agent's last words. */
  | { kind: "segment"; id: string; seg: Segment; live: boolean }
  /** A notice of its own line, such as a wake, an interruption or a /compact command. `onDivider`: an upstream
   *  refusal whose switch the exchange's model divider already says (lib/model-change.ts, #23233). */
  | { kind: "notice"; id: string; item: Item; onDivider?: true }
  /** Where the context was compacted: a divider across the chat (lib/compaction.ts). */
  | { kind: "compact"; id: string; item: Item }
  /** One or more "while you were away" recaps in a row. */
  | { kind: "recaps"; id: string; items: Item[] }
  /** A model API error, `count` times in a row (retries between folded in). */
  | { kind: "apiError"; id: string; item: Item; info: APIErrorInfo; count: number };

export interface ChatLinesOptions {
  collaborationRoles?: boolean;
  /** The agent is at work: the last exchange is the live one. */
  live?: boolean;
  /** Fold quiet background rounds in the main and leader conversations. A scheduled task's prompt stays hidden
   *  (docs/assistant/assistant.md "Background rounds"). */
  background?: boolean;
  /** This is the main conversation: unpromoted supervision belongs in Background activity. */
  main?: boolean;
  /** Session-temporary "expand full log": draw every round without collapsing background activity (troubleshooting). */
  fullLog?: boolean;
  /** @deprecated #35466: the routine-relay fold is now part of the default background fold. Kept as a
   *  tolerated internal input so the stable visibility-gate identity and older callers keep working. */
  foldRoutineRelayReplies?: boolean;
  /** The main conversation opted in to detaching routine background rounds off the timeline (#24004). */
  detachBackground?: boolean;
  /** Inside Background Activity drawer: keep scheduled/automated prompts inspectable instead of hiding them (#24004). */
  revealDetachedInputs?: boolean;
  /** The hub's push grading switch. With `main` and `background` on, the main chat folds every background category
   *  lib/main-chat-fold.ts names (patrol/follow-up runs, scheduled tasks, extension info, done task notices), not only
   *  supervision and relays; off or absent keeps the older rules exactly. Fail-visible signals always stay. */
  pushGrading?: boolean;
  /** The current session needs attention, even if its latest completed reply came from a relay. */
  latestReplyNeedsAttention?: boolean;
  /** The items may predate what the transcript holds: a cached page shown before the hub's newest page landed, or after
   *  that read failed. A turn without an answer there may have one the page has not read, so none is called empty. */
  stale?: boolean;
  /** The latest turn is paused waiting for the user (needs_you or an open interaction card on this session) and has not
   *  finished yet, so it is not marked empty even while not actively working. */
  needsYou?: boolean;
  /** The session's live state is currently unknown (for example, a runtime summary lagging behind the transcript):
   *  the latest turn may still be running or finalizing, so it is not marked empty until a definite settled state lands. */
  statusUnknown?: boolean;
  /** The latest unanswered turn is awaiting a confirming full-page transcript read before being marked empty. */
  confirmingEmpty?: boolean;
  /** Active pending approval/decision/plan IDs so live cards stay fail-visible while settled approval rounds collapse. */
  activePending?: ActivePendingSignals;
  /** Rounds the hub locked outside every background group (`timeline_entries`). An older hub and several reads have none,
   *  so a failure never depends on them (roundFailed). */
  roundLocks?: RoundLocks;
  /** Authoritative movable timeline classes from the hub (`timeline_entries`). Used before local class heuristics
   *  when `foldClasses` is supplied. */
  roundClasses?: RoundClasses;
  /** Adopted unified-timeline classes set to position="inside". When supplied, client-side round folding is limited
   *  strictly to these classes (an empty set keeps every round on the timeline) and never falls back to legacy
   *  supervision hiding for unselected classes. Undefined keeps the legacy background-fold rules. */
  foldClasses?: ReadonlySet<string>;
  /** The model the conversation was last asked to run (Session.requested_model): which model its latest replies were
   *  picked to run on, for their footers (markReplyModels, #26534). */
  asked?: string;
  /** Other IDs on the current launcher's catalog row for `asked`, never a future pick. */
  askedAliases?: readonly string[];
  /** The live engine, used only in the latest engine stretch when showing reply model details. */
  replyModelAgent?: string;
  /** The live session's fallback record can corroborate the newest reply if its model matches the fallback target. */
  activeModelFallback?: ModelRefusal;
  /** Configured provider pick -> expected upstream echoed model ID mappings for this session's launcher (#43195). */
  reportedModels?: Readonly<Record<string, string>>;
}

const COMPACT_COMMAND_RE = /^\/compact(?:\s|$)/;
const SLASH_COMMAND_RE = /^\/[a-zA-Z][\w:-]*(?:\s|$)/;

/** Local slash commands (/compact with or without args, or another slash command answered only by non-error local
 *  notices) never produce an assistant reply and must not be marked empty or offered for Retry. */
function isLocalCommandTurn(user: UserMessage, steps: readonly Step[]): boolean {
  const text = user.text.trim();
  if (COMPACT_COMMAND_RE.test(text)) return true;
  return !user.images.length && SLASH_COMMAND_RE.test(text) && steps.length > 0 &&
    steps.every((step) => step.kind === "notice" && !step.item.task && !step.item.wake && !parseAPIError(step.item.text));
}

function turnLines(t: Turn, live: boolean, results?: ReadonlyMap<string, Item>, stale = false, waiting = false): ChatLine[] {
  const out: ChatLine[] = [];
  let ordered = t.ordered;
  // work a background task woke the agent for opens with that notice, where a message would be (a subagent's report
  // that woke it is drawn under its call, so it opens with the work)
  const woke = ordered[0] && isWake(ordered[0]) ? ordered[0] : undefined;
  if (woke) {
    if (woke.kind === "notice") out.push({ kind: "notice", id: woke.id, item: woke });
    ordered = ordered.slice(1);
  }
  const segs = segments(ordered, results);
  // woken and at work with nothing of it here yet: its work row
  if (woke && live && !segs.length) segs.push({ id: `seg:${woke.id}`, steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] });
  // what the background task that woke it used is the work it woke
  if (woke && segs[0]) {
    countUsage(segs[0], woke);
    if (segs[0].ttftMs === undefined && typeof woke.ttft_ms === "number" && Number.isFinite(woke.ttft_ms) && woke.ttft_ms >= 0) {
      segs[0].ttftMs = woke.ttft_ms;
    }
  }
  // stopped after everything it did (not an exchange that went on after it): its last words are not a finished reply
  const end = segs.at(-1), at = t.ordered.at(-1)?.seq ?? 0;
  if (end && !live && t.trailing.some((n) => isInterruptNotice(n) && (!end.answer || n.seq > at))) end.cut = true;
  const user = end?.user;
  if (end && user && !live && !waiting && !stale && !end.answer && !t.trailing.length && isOwnMessage(user) && !user.queued && !isLoopTick(user) &&
      !isLocalCommandTurn(user, end.steps) &&
      !end.steps.some((step) => {
        if (step.kind !== "tool") {
          return step.kind === "visualization" || step.kind === "image" && step.item.role === "assistant";
        }
        const { bareName, input } = readPersonaToolCall(step.use);
        // An in-flight silent supervision finish still owns the turn (no empty-response fallback yet). This is the
        // origin/main behavior for every turn.
        if (!step.result) return bareName === "supervision_finish" && input?.visibility === "silent" ||
          bareName === "interaction_answer" && input?.finish_silent === true;
        // The successful silent review-tool completion exemption is limited to routed internal card-review turns so a
        // normal user question that only calls a review tool keeps its original No-response/Retry outcome. An explicit
        // no-op supervision_finish receipt records no disposition, so it must not take the exemption either.
        if (step.result.is_error === true) return false;
        if (isNoopReviewReceipt(step.result)) return false;
        return Boolean(bareName && REVIEW_CLOSURE_TOOL_BARE_NAMES.has(bareName) && parseInternalCardReview(user));
      }) &&
      !(supervisionDisposition(ordered, results, false) === "silent" && !hasBackgroundReply(ordered, true))) {
    end.emptyResponse = true;
  }
  // what a stopped turn's notice carries (a Codex turn's total) is its last exchange's
  if (end) for (const n of t.trailing) countUsage(end, n);
  const lastActivity = segs.findLastIndex((seg) => seg.steps.length > 0 || seg.answer);
  segs.forEach((seg, k) => {
    const opening = k === 0 && !seg.user && woke;
    // the work a wake opened is known by the wake: its row keeps its key from before its first step to its last
    if (opening) Object.assign(seg, { id: `seg:${woke.id}`, start: woke.ts });
    const active = live && k === segs.length - 1;
    if (live && !active) {
      seg.turnContinues = true;
      if (k > lastActivity) seg.turnWaiting = true;
    }
    out.push({ kind: "segment", id: opening ? `exchange-${woke.seq}` : segmentIdentity(seg), seg, live: active });
  });
  for (const n of t.trailing) out.push({ kind: "notice", id: n.id, item: n });
  return out;
}

/** The unanswered owner segment a supervision/background round taken in mid-turn continues, walking back past notices,
 *  recaps, folded supervision rounds and other queued segments absorbed into the same run. `running`: that turn is known
 *  to have no final answer, so what a segment holds as its answer is progress text written between its tools. */
function absorbedOwnerSegment(out: ChatLine[], strictDetach = false, unansweredOwner?: WeakSet<Segment>, running = false): Segment | undefined {
  for (let i = out.length - 1; i >= 0; i--) {
    const line = out[i];
    if (line.kind === "notice" || line.kind === "recaps" || line.kind === "compact" || line.kind === "supervision" || line.kind === "background_fold") continue;
    if (line.kind === "apiError") return undefined;
    const seg = line.seg;
    if (strictDetach) {
      const unanswered = unansweredOwner ? unansweredOwner.has(seg) : !seg.answer || seg.answer.narration === true;
      if (!seg.user) {
        if (unanswered && !seg.cut) continue;
        return undefined;
      }
      if (isOwnMessage(seg.user) || unansweredOwner?.has(seg)) return unanswered && !seg.cut ? seg : undefined;
    }
    if (seg.user?.queued) continue;
    if (seg.user && isOwnMessage(seg.user) && (running || !seg.answer) && !seg.cut) return seg;
    return undefined;
  }
  return undefined;
}

function projectTurnDisplay(opts: ChatLinesOptions) {
  const hasTimelinePolicy = opts.foldClasses !== undefined;
  const background = hasTimelinePolicy ? opts.foldClasses!.size > 0 : opts.background === true;
  const fullLog = opts.fullLog === true;
  // Full-caliber background folding (lib/main-chat-fold.ts, #7711): the main chat with the hub push-grading
  // switch on folds every category that module names. An adopted timeline policy replaces the legacy switches.
  const mainFullFold = hasTimelinePolicy
    ? opts.main === true && background
    : foldsMainChatBackground({ isMain: opts.main, foldBackground: background, pushGrading: opts.pushGrading });
  // Direction (leader) conversations fold routine automated rounds by default with the leader-focused
  // classification; there is no longer a legacy/focused/full mode switch.
  const directionFold = background && opts.main !== true;
  const leaderFold = !fullLog && directionFold;
  // The session-temporary full-log view disables every collapse while keeping the background transforms.
  // Keep fullFold an explicit derived expression in the return so the display-mode guard can reject a
  // literal or undefined replacement rather than resolving a same-named local.
  return { background, fullLog, leaderFold, fullFold: !fullLog && (mainFullFold || directionFold) };
}

/** The chat as lines (iOS ChatLines.lines): exchanges, the notices that opened or closed them, recaps, API errors as cards. */
export function chatLines(items: Item[], opts: ChatLinesOptions = {}): ChatLine[] {
  return projectChatLines(items, opts).lines;
}

// Inline groups and the rounds they contain must use the same folding decision.
export function projectChatLines(items: Item[], input: ChatLinesOptions) {
  // #35466: routine relays fold by default. The legacy visibility gate below keeps its stable
  // identity and reads this token; default it on while still honoring an explicit older caller.
  const opts: ChatLinesOptions = { ...input, foldRoutineRelayReplies: input.foldRoutineRelayReplies ?? true };
  const attached = attachedAgentNotices(items);
  const feed = withoutReplayedInputs(items).filter((i) => !attached.has(i.id));
  const { background, fullLog, leaderFold, fullFold } = projectTurnDisplay(opts);
  const detachMain = opts.main === true && opts.detachBackground === true;
  const effectiveFullFold = fullFold || detachMain;
  // `fullLog` keeps the rich source classification even though collapsing is off; the round-creation gate
  // below is what actually forces every round open for the session-temporary full-log view.
  const blocks = buildBlocks(foldCompactions(feed), background || detachMain, effectiveFullFold || fullLog, detachMain);
  const source = feed.at(-1);
  const tailItem = detachMain ? (feed.findLast((i) => !viewFeedbackOnly(i)) ?? source) : source;
  // The latest reply the session needs attended (a failed turn, a blocked session): never folded away by either path.
  const attentionReply = opts.latestReplyNeedsAttention && (background || detachMain) ? feed.findLast(isAnswerText)?.id : undefined;
  // The live exchange is the owner of the latest source item, not the last drawn block.
  const latestTurn = (opts.live || opts.needsYou || opts.statusUnknown || opts.confirmingEmpty || detachMain && opts.latestReplyNeedsAttention) && tailItem
    ? blocks.find((b) => b.kind === "turn" && (b.turn.ordered.some((i) => i.id === tailItem.id) || b.turn.trailing.some((i) => i.id === tailItem.id)))
      ?? (detachMain ? blocks.findLast((b) => b.kind === "turn") : undefined)
    : undefined;
  const latestTurnId = latestTurn && latestTurn.kind === "turn" ? latestTurn.turn.id : undefined;
  const liveId = opts.live ? latestTurnId : undefined;
  const waitingId = (opts.needsYou || opts.statusUnknown || opts.confirmingEmpty) ? latestTurnId : undefined;
  const out: ChatLine[] = [];
  const unansweredOwnerSegs = detachMain ? new WeakSet<Segment>() : undefined;
  let pendingOwnerExchange = false;
  // Pair each tool_use with its own originating tool_result chronologically so reused tool_use_ids cannot
  // borrow another round's receipt; overlapping open calls and duplicate receipts are tracked as ambiguous.
  const pairedByUseId = new Map<string, Item>();
  const ambiguousUseIds = new Set<string>();
  {
    const open = new Map<string, Item>();
    const ambiguousOpen = new Set<string>();
    const lastClosed = new Map<string, Item>();
    for (const it of sortItems(items)) {
      if (!it.tool_use_id) continue;
      if (it.kind === "tool_use") {
        if (ambiguousOpen.has(it.tool_use_id)) {
          ambiguousUseIds.add(it.id);
        } else {
          const prevOpen = open.get(it.tool_use_id);
          if (prevOpen) {
            ambiguousUseIds.add(prevOpen.id);
            ambiguousUseIds.add(it.id);
            ambiguousOpen.add(it.tool_use_id);
            open.delete(it.tool_use_id);
            lastClosed.delete(it.tool_use_id);
          } else {
            open.set(it.tool_use_id, it);
            lastClosed.delete(it.tool_use_id);
          }
        }
      } else if (it.kind === "tool_result") {
        if (ambiguousOpen.has(it.tool_use_id)) continue;
        const u = open.get(it.tool_use_id);
        if (u) {
          pairedByUseId.set(u.id, it);
          open.delete(it.tool_use_id);
          lastClosed.set(it.tool_use_id, u);
        } else {
          const prev = lastClosed.get(it.tool_use_id);
          if (prev) {
            pairedByUseId.delete(prev.id);
            ambiguousUseIds.add(prev.id);
          }
        }
      }
    }
  }
  // A recap or compaction can split one round into several blocks. Supervision lasts until the next actual input,
  // not merely until one Turn closes; orphan continuation segments and live prose still belong to that round.
  // `absorbed`: its input was queued into the run of the owner's still-unanswered message (docs/assistant/assistant.md
  // "A user message absorbed mid-turn"), so its final reply is the owner's answer too.
  let round: { lines: ChatLine[]; ordered: Item[]; live: boolean; waiting?: boolean; latest?: boolean; source?: MessageSource; absorbed?: boolean; ownerVisible: boolean } | undefined;
  const flush = (until?: string) => {
    if (!round) return;
    const roundResults = new Map<string, Item>();
    let roundAmbiguous: Set<string> | undefined;
    for (const it of round.ordered) {
      if (it.kind === "tool_use") {
        const res = pairedByUseId.get(it.id);
        if (res) roundResults.set(it.id, res);
        if (ambiguousUseIds.has(it.id)) (roundAmbiguous ??= new Set()).add(it.id);
      }
    }
    const hasUnresolvedTool = detachMain && (opts.needsYou === true || opts.live === true || opts.statusUnknown === true) &&
      round.ordered.some((i) => i.kind === "tool_use" && (!i.tool_use_id || !pairedByUseId.has(i.id)));
    // A failure keeps the round on the timeline whichever fold setting is on (#45094). Like the hub, only supervision has
    // runtime noise to leave out. The hub's verdict, where a read has one, adds the rounds locked for another reason, such
    // as a run cut off in the middle of a call. Activity moved to Notifications keeps its own rule (terminalError): it also
    // takes away replies the hub locks as the owner's.
    const failed = !detachMain && roundFailed(round.ordered, round.source ? -1 : lastSilentFinishSeq(round.ordered, roundResults));
    const locked = failed || !detachMain && roundLocked(round.ordered, opts.roundLocks);
    const waitingOnOwner = hasUnresolvedTool ||
      opts.needsYou === true && (round.waiting === true || round.ordered.at(-1) === tailItem || round.ordered.at(-1) === source);
    let disposition = supervisionDisposition(round.ordered, roundResults, round.live || waitingOnOwner, effectiveFullFold, opts.activePending, detachMain);
    if (disposition === "silent" && !failed && !round.live && !waitingOnOwner) {
      const silentSeq = lastSilentFinishSeq(round.ordered, roundResults);
      if (silentSeq >= 0) {
        const cleaned = stripSilentFinishTailNoise(round.lines, round.ordered, silentSeq);
        round.lines = cleaned.lines;
        round.ordered = cleaned.ordered;
      }
    }
    const triage = opts.main && !round.source;
    const relay = round.source?.kind === "conversation";
    const roundAnswered = hasBackgroundReply(round.ordered, false);
    const roundCut = round.lines.some((line) => line.kind === "apiError" || line.kind === "segment" && line.seg.cut);
    // An absorbed round's final reply is the owner's answer, and in non-detach full-fold a running live tail stays fail-visible until settled.
    // A formal reply is for the owner whoever started the round, so its end never takes the reply away (#38608).
    let answersOwner = locked || (!detachMain && round.live && fullFold) || (round.absorbed && !round.live && roundAnswered) ||
      !detachMain && !round.live && hasVisibleFormalReply(round.ordered, roundResults, roundAmbiguous);
    const needsAttention = (attentionReply !== undefined && round.ordered.some((i) => i.id === attentionReply)) ||
      (detachMain && opts.latestReplyNeedsAttention === true && (round.latest === true || Boolean(tailItem && round.ordered.some((i) => i.id === tailItem.id))));
    const terminalError = detachMain && (
      round.lines.some((line) => line.kind === "apiError" || lineError(line) !== null) ||
      round.ordered.some((i) => (i.role === "assistant" && !i.narration || i.kind === "notice") && i.is_error === true)
    );
    if (detachMain && (round.ownerVisible || round.absorbed) && unansweredOwnerSegs) {
      if (roundCut || terminalError) pendingOwnerExchange = false;
      else if (!roundAnswered) {
        for (const line of round.lines) if (line.kind === "segment") unansweredOwnerSegs.add(line.seg);
        pendingOwnerExchange = true;
      } else {
        pendingOwnerExchange = false;
      }
    }
    const reactionWake = round.source?.kind === "reaction";
    if (reactionWake) {
      for (const line of round.lines) {
        if (line.kind === "segment" && line.seg.user?.source?.kind === "reaction") line.seg.user.promptHidden = true;
      }
      disposition = "user";
    }
    const quietReaction = reactionWake && !round.live && !round.absorbed && !roundCut &&
      silentReactionFinish(round.ordered, roundResults, roundAmbiguous, opts.activePending) >= 0;
    const quietBackground = effectiveFullFold && !answersOwner && !(detachMain && round.absorbed) && disposition !== "user";
    if ((quietReaction || quietBackground) && !terminalError && !round.ownerVisible && !waitingOnOwner && !needsAttention) {
      // Only a paired, unpromoted receipt can fold a reaction wake.
      const fold = quietReaction ? "notice" : backgroundFoldCategory(
        { items: round.ordered, source: round.source, results: roundResults, ambiguous: roundAmbiguous, active: opts.activePending },
        leaderFold ? { leaderFocused: true } : detachMain ? { strictDetach: true } : undefined,
      );
      if (fold) {
        const effectiveClass = opts.foldClasses
          ? (roundClass(round.ordered, opts.roundClasses) ?? backgroundRoundTimelineClass(
            { items: round.ordered, source: round.source, results: roundResults },
            fold,
            leaderFold ? { leaderFocused: true } : undefined,
          ))
          : undefined;
        if (!opts.foldClasses || (effectiveClass !== undefined && opts.foldClasses.has(effectiveClass))) {
          const foldCategory = effectiveClass ? (CLASS_BACKGROUND_FOLD[effectiveClass] ?? fold) : fold;
          out.push({
            kind: "supervision", id: round.lines[0].id, lines: round.lines, live: round.live, source: round.source,
            foldCategory, activity: true, ...(detachMain ? { detached: true as const } : {}), start: round.ordered.find((i) => i.ts)?.ts, until,
          });
          round = undefined;
          return;
        }
      }
    }
    if (detachMain) disposition = "user";
    if (opts.foldClasses !== undefined) answersOwner = true;
    // The `foldRoutineRelayReplies` token is the stable identity of this visibility gate in the
    // Core UI host guard. The user-facing switch was retired into the default background fold in
    // #35466; ChatView no longer passes it, and the projector defaults it to the converged behavior.
    if (round.ownerVisible || answersOwner || disposition === "user" || !triage && !round.live && hasBackgroundReply(round.ordered, disposition === "silent" || opts.foldRoutineRelayReplies === true && relay, attentionReply)) {
      if (opts.main && !round.ownerVisible && (disposition === "user" || effectiveFullFold)) {
        for (const line of round.lines) {
          const user = line.kind === "segment" ? line.seg.user : undefined;
          if (user?.source && PROMOTED_SOURCES.has(user.source.kind)) user.promotedRelay = true;
        }
      }
      out.push(...round.lines);
    } else out.push({
      kind: "supervision", id: round.lines[0].id, lines: round.lines, live: round.live,
      source: round.source,
      ...(triage || opts.main && !round.live && disposition === "silent" ? { activity: true, start: round.ordered.find((i) => i.ts)?.ts, until } : {}),
    });
    round = undefined;
  };
  const append = (lines: ChatLine[], ordered: Item[], live: boolean, waiting = false, latest = false, ownerTurn = false) => {
    if (!round) {
      if (unansweredOwnerSegs) {
        const lastIdx = lines.length - 1;
        const turnAnswered = hasBackgroundReply(ordered, false);
        const turnCut = lines.some((line) => line.kind === "apiError" || line.kind === "segment" && line.seg.cut);
        let sawOwnerSeg = ownerTurn;
        let ownerUnanswered = false;
        lines.forEach((line, idx) => {
          if (line.kind !== "segment" || (!ownerTurn && line.seg.user && !isOwnMessage(line.seg.user))) return;
          if (line.seg.user) sawOwnerSeg = true;
          if (!line.seg.answer || line.seg.answer.narration === true || (idx === lastIdx && !turnAnswered)) {
            unansweredOwnerSegs.add(line.seg);
            if (!line.seg.cut) ownerUnanswered = true;
          }
        });
        if (turnCut) pendingOwnerExchange = false;
        else if (sawOwnerSeg) pendingOwnerExchange = ownerUnanswered && !turnAnswered;
        else if (pendingOwnerExchange && turnAnswered) pendingOwnerExchange = false;
      }
      out.push(...lines);
      return;
    }
    for (const line of lines) if (line.kind === "segment" && !round.ownerVisible) {
      line.seg.supervision = true;
      if (round.source && line.seg.user) line.seg.user.sourceInTrace = true;
    }
    round.lines.push(...lines);
    round.ordered.push(...ordered);
    round.live ||= live;
    if (waiting) round.waiting = true;
    if (latest) round.latest = true;
  };
  // The owner's turn as far as it went, across the automated inputs it took in; undefined once an input starts a round
  // of its own or a row closes it.
  let ownerTurn: Item[] | undefined;
  for (const b of blocks) {
    let turnHasOwner = false;
    const continuesOwner = b.kind === "turn" && ownerTurn !== undefined && continuesOwnerTurn(ownerTurn, b.turn.ordered, pairedByUseId, ambiguousUseIds);
    if (b.kind === "turn" && b.turn.users.length) {
      flush(b.turn.users[0]?.ts);
      // A restart cut the turn before off and this one carries it on: it was not left without an answer.
      if (injectedOf(b.turn.users[0])?.state === "restart_continued") {
        const cutOff = out.findLast((line) => line.kind === "segment");
        if (cutOff) delete cutOff.seg.emptyResponse;
      }
      turnHasOwner = detachMain && b.turn.users.some((it) => {
        if (it.kind === "image") return Boolean(it.client_msg_id);
        if (it.kind !== "text" || it.from) return false;
        const inj = injectedOf(it);
        return isOwnerInjected(inj) || !it.source && !it.injected && !inj && !sourceOf(it, inj);
      });
      const supervision = !turnHasOwner && b.turn.users.some((it) => isSupervisionInput(it, detachMain));
      const wake = sourceOf(b.turn.users[0], null);
      const source = !turnHasOwner && wake?.kind === "reaction" ? wake : !turnHasOwner && !supervision && (background || detachMain)
        ? (effectiveFullFold || fullLog ? fullFoldSource(b.turn.users[0]) : backgroundSource(b.turn.users[0]))
        : undefined;
      // Taken in mid-turn after the owner's unanswered message: that exchange went on in this round, so it is
      // not the turn's end and never "No response returned" (a queued message of the owner's is treated the same).
      // A system notice or relay that reached the running turn without the queued mark is no different (#38608).
      const queuedInput = Boolean(b.turn.users[0].queued) || continuesOwner && (supervision || source !== undefined);
      if (detachMain && !queuedInput && !turnHasOwner) pendingOwnerExchange = false;
      const owner = queuedInput && (supervision || source) ? absorbedOwnerSegment(out, detachMain, unansweredOwnerSegs, continuesOwner) : undefined;
      if (owner) delete owner.emptyResponse;
      const prevLine = out[out.length - 1];
      const leadingOrNonBgQueued = detachMain && queuedInput && (pendingOwnerExchange || prevLine?.kind !== "supervision");
      const absorbed = Boolean(owner) || leadingOrNonBgQueued;
      if (!fullLog && (supervision || source)) {
        const ownerVisible = ownerVisibleBackgroundRound({ items: b.turn.users, source }, detachMain);
        round = { lines: [], ordered: [], live: false, source, absorbed, ownerVisible };
      }
      if (!supervision && !source) ownerTurn = [];
      else if (!queuedInput) ownerTurn = undefined;
    } else if (b.kind === "turn" && b.turn.ordered.some((i) => i.wake)) {
      if (detachMain) flush(b.turn.ordered[0]?.ts);
      // A wake inside the owner's running turn: its reply is that turn's, which was not left without one.
      const owner = continuesOwner ? absorbedOwnerSegment(out, detachMain, unansweredOwnerSegs, true) : undefined;
      if (owner) delete owner.emptyResponse;
    }
    if (b.kind === "turn") ownerTurn?.push(...b.turn.ordered, ...b.turn.trailing);
    else ownerTurn = undefined;
    if (b.kind === "row") {
      const item = b.item;
      if (isBackgroundFoldItem(item)) {
        flush(item.ts);
        out.push({ kind: "background_fold", id: item.id, item });
      } else if (isCompaction(item)) append([{ kind: "compact", id: item.id, item }], [item], false);
      else if (item.kind === "recap") append([{ kind: "recaps", id: item.id, items: [item] }], [item], false);
      else {
        // The command starts its own activity, even after a folded background round.
        flush(item.ts);
        out.push({ kind: "notice", id: item.id, item });
      }
    } else {
      const live = b.turn.id === liveId;
      const waiting = b.turn.id === waitingId;
      const latest = b.turn.id === latestTurnId;
      append(turnLines(b.turn, live, pairedByUseId, opts.stale, waiting), round ? [...b.turn.ordered, ...b.turn.trailing] : b.turn.ordered, live, waiting, latest, turnHasOwner);
    }
  }
  // Working with nothing of this run yet (the last thing is a recap): retain the supervision round's visibility.
  if (opts.live && !liveId) append([{ kind: "segment", id: "live", seg: { id: "live", steps: [], tools: 0, thoughts: 0, replies: 0, folds: [] }, live: true }], [], true);
  flush();
  lineUsage(out, items);
  const lines = markReplyModels(markModelChanges(foldRecaps(foldAPIErrors(out)), opts.collaborationRoles), opts);
  if (opts.revealDetachedInputs === true) {
    for (const line of lines) {
      if (line.kind !== "supervision") continue;
      for (const child of line.lines) {
        if (child.kind === "segment" && child.seg.user) child.seg.user.revealInput = true;
      }
    }
  } else if (background) hideScheduledPrompts(lines);
  else if (detachMain) {
    for (const line of lines) if (line.kind === "supervision") hideScheduledPrompts(line.lines);
  }
  // Phase 3B: direction (leader) conversations compact automated inputs by default — the former Focused/Full
  // timeline treatment, now the unified default; the main chat keeps its prior grouping unless detached.
  if (background && opts.main !== true) compactAutomatedInputs(lines);
  let previous: string | undefined;
  for (const line of lines) {
    if (line.kind === "supervision") {
      let traceSource: string | undefined;
      for (const child of line.lines) {
        if (child.kind === "segment") traceSource = continueSourceLabel(child.seg, traceSource);
      }
    }
    previous = line.kind === "segment" && line.seg.user?.injected?.kind !== "extension_event"
      ? continueSourceLabel(line.seg, previous)
      : undefined;
  }
  return { lines, inlineBackgroundFold: fullFold && !detachMain };
}

const KINDS = ["in", "out", "cache_read", "cache_write", "cache_write_1h"] as const;

/** What the exchanges' subagents used, across the chat (lib/turn-usage.ts): each subagent (an entry's `id`, its model and
 *  speed) once, at the largest count of each kind any of its reports gives (a later report includes the work it did
 *  after being resumed), in the earliest exchange that launched an item carrying it (the item's call, its task's, or
 *  the call taskCalls finds); with none of those on the page, where its first report is. Then only the chat's first
 *  exchange that used tokens is its first round. */
function lineUsage(lines: ChatLine[], items: Item[]) {
  const segs = lines.flatMap((l) => (l.kind === "segment" ? [l.seg] : l.kind === "supervision" ? l.lines.flatMap((c) => (c.kind === "segment" ? [c.seg] : [])) : []));
  if (items.some((it) => itemUsage(it, true).length)) {
    // each item's exchange, and each call's: the first exchange that has it
    const at = new Map<string, number>();
    const own = (id: string | undefined, k: number) => id && !at.has(id) && at.set(id, k);
    segs.forEach((s, k) => {
      for (const i of s.user?.rawInput ?? []) own(i.id, k);
      for (const st of s.steps) {
        own(st.kind === "tool" ? st.use.id : st.item.id, k);
        if (st.kind === "tool") {
          own(`call:${st.use.tool_use_id}`, k);
          own(st.result?.id, k);
        }
      }
      own(s.answer?.id, k);
    });
    const calls = taskCalls(items);
    const reports = new Map<string, { u: TokenUsage; k: number; launched?: boolean }>();
    let here = 0; // the exchange the walk is in: an item none draws (a result, a notice on a card) lands in the one before
    for (const it of items) {
      here = at.get(it.id) ?? here;
      const list = itemUsage(it, true);
      if (!list.length) continue;
      const launch = [it.tool_use_id, it.task?.tool_use_id, calls.get(it.id)].map((c) => at.get(`call:${c}`)).find((k) => k !== undefined);
      for (const u of list) {
        const key = `${u.id}\n${u.model ?? ""}\n${u.fast ? 1 : 0}`;
        const r = reports.get(key) ?? reports.set(key, { u: { id: u.id, ...(u.model ? { model: u.model } : {}), ...(u.fast ? { fast: true } : {}) }, k: here }).get(key)!;
        for (const kind of KINDS) if ((u[kind] ?? 0) > (r.u[kind] ?? 0)) r.u[kind] = u[kind];
        if (launch !== undefined && (!r.launched || launch < r.k)) Object.assign(r, { k: launch, launched: true });
      }
    }
    for (const { u, k } of reports.values()) if (segs[k]) addUsage(segs[k], [u]);
  }
  markFirstUsage(segs);
}

/** A scheduled task's or follow-up's input shows its one line, never its prompt, folded or not. */
function hideScheduledPrompts(lines: ChatLine[]) {
  for (const line of lines) {
    if (line.kind === "supervision") hideScheduledPrompts(line.lines);
    const user = line.kind === "segment" ? line.seg.user : undefined;
    if (user && (user.source?.kind === "patrol" || user.source?.kind === "followup")) user.promptHidden = true;
  }
}

const LEADER_COMPACT_SOURCES: ReadonlySet<string> = new Set([
  "supervision", "conversation", "patrol", "scheduled_task", "followup", "extension", "notice",
]);

/** In direction leader conversations, automated inputs always render as compact single-line muted strips. */
function compactAutomatedInputs(lines: ChatLine[]) {
  for (const line of lines) {
    if (line.kind === "supervision") {
      compactAutomatedInputs(line.lines);
      continue;
    }
    const user = line.kind === "segment" ? line.seg.user : undefined;
    if (user?.source && LEADER_COMPACT_SOURCES.has(user.source.kind)) {
      user.promotedRelay = true;
      user.compactAutomated = true;
    }
  }
}

/** The API error a line ends in: an answer, or a notice of its own line. `rest`: the line without it (null: nothing). */
function lineError(l: ChatLine): { item: Item; info: APIErrorInfo; rest: ChatLine | null } | null {
  if (l.kind === "notice") {
    const info = parseAPIError(l.item.text);
    return info ? { item: l.item, info, rest: null } : null;
  }
  if (l.kind !== "segment" || !l.seg.answer) return null;
  const info = parseAPIError(l.seg.answer.text);
  if (!info) return null;
  const seg: Segment = { ...l.seg, answer: undefined };
  // the error came after everything else the exchange did: the words before it are cut short (Segment.cut)
  if (!l.live && exchangeSteps(l.seg).at(-1)?.id === l.seg.answer.id) seg.cut = true;
  const empty = !seg.user && !seg.steps.length && !l.live;
  return { item: l.seg.answer, info, rest: empty ? null : { ...l, seg } };
}

/** A line that only asked to try again: "continue" with nothing else. */
function isRetryLine(l: ChatLine): boolean {
  return l.kind === "segment" && !l.live && !l.seg.steps.length && !l.seg.answer && Boolean(l.seg.user) && !l.seg.user!.images.length && isRetryText(l.seg.user!.text);
}

/** Model API errors become cards; the same error again right after, with nothing but a retry between, folds into the
 *  first with a count (iOS ChatLines.foldAPIErrors). */
export function foldAPIErrors(lines: ChatLine[]): ChatLine[] {
  const out: ChatLine[] = [];
  for (const line of lines) {
    const e = lineError(line);
    if (!e) {
      out.push(line);
      continue;
    }
    if (e.rest) out.push(e.rest);
    let last = -1;
    for (let i = out.length - 1; i >= 0; i--) if (out[i].kind === "apiError") { last = i; break; }
    const prev = last >= 0 ? out[last] : undefined;
    if (prev?.kind === "apiError" && errorSignature(prev.info) === errorSignature(e.info) && out.slice(last + 1).every(isRetryLine)) {
      out.splice(last + 1);
      out[last] = { ...prev, info: e.info, count: prev.count + 1 };
      continue;
    }
    out.push({ kind: "apiError", id: `err-${e.item.id}`, item: e.item, info: e.info, count: 1 });
  }
  return out;
}

function nonEmptyTurnId(item?: Pick<Item, "turn_id">): string | undefined {
  const id = item?.turn_id?.trim();
  return id ? id : undefined;
}

function segmentTurnId(seg: Segment): string | undefined {
  for (const it of seg.user?.rawInput ?? []) {
    const id = nonEmptyTurnId(it);
    if (id) return id;
  }
  return nonEmptyTurnId(seg.answer);
}

function lineHasTurnId(line: ChatLine, turnId: string): boolean {
  switch (line.kind) {
    case "supervision":
      return line.lines.some((child) => lineHasTurnId(child, turnId));
    case "segment":
      return (line.seg.user?.rawInput?.some((it) => nonEmptyTurnId(it) === turnId) ?? false) ||
        line.seg.steps.some((st) => st.kind === "tool"
          ? nonEmptyTurnId(st.use) === turnId || nonEmptyTurnId(st.result) === turnId
          : nonEmptyTurnId(st.item) === turnId) ||
        nonEmptyTurnId(line.seg.answer) === turnId;
    case "recaps":
      return line.items.some((it) => nonEmptyTurnId(it) === turnId);
    default:
      return nonEmptyTurnId(line.item) === turnId;
  }
}

function isTrailingRefusalNotice(line: ChatLine): line is Extract<ChatLine, { kind: "notice" }> {
  return line.kind === "notice" && Boolean(line.item.model_refusal);
}

function sameErrorInfo(existing: APIErrorInfo, incoming: APIErrorInfo): boolean {
  if (errorSignature(existing) === errorSignature(incoming)) return true;
  if (existing.code && incoming.code && existing.code === incoming.code) return true;
  const a = existing.raw.trim().replace(/^api error:\s*/i, "");
  const b = incoming.raw.trim().replace(/^api error:\s*/i, "");
  return Boolean(a && b && a === b);
}

type TrailingTerminal = {
  line: Extract<ChatLine, { kind: "apiError" }> | Extract<ChatLine, { kind: "notice" }>;
  /** True when at least one trailing refusal notice lacked an explicit turn_id linking it to `line`. */
  unlinkedTrailingRefusal: boolean;
};

function trailingTurnTerminal(lines: readonly ChatLine[]): TrailingTerminal | undefined {
  if (!lines.length) return undefined;
  let i = lines.length - 1;
  const trailingNotices: Extract<ChatLine, { kind: "notice" }>[] = [];
  while (i >= 0 && isTrailingRefusalNotice(lines[i])) {
    trailingNotices.push(lines[i] as Extract<ChatLine, { kind: "notice" }>);
    i--;
  }
  if (i < 0) return undefined;
  const candidate = lines[i];
  const isError = candidate.kind === "apiError";
  const isInterrupt = candidate.kind === "notice" && isInterruptNotice(candidate.item);
  if (!isError && !isInterrupt) return undefined;
  if (!trailingNotices.length) return { line: candidate, unlinkedTrailingRefusal: false };

  const prev = i > 0 ? lines[i - 1] : undefined;
  const candTurnId = nonEmptyTurnId(candidate.item) ?? (prev?.kind === "segment" ? segmentTurnId(prev.seg) : undefined);
  let unlinkedTrailingRefusal = false;
  for (const notice of trailingNotices) {
    const noticeTurnId = nonEmptyTurnId(notice.item);
    if (noticeTurnId) {
      if (candTurnId && noticeTurnId === candTurnId) continue;
      // A refusal notice carrying an earlier turn's id arrived late after this turn's terminal line;
      // it belongs to that earlier turn rather than opening a separate newer request.
      if (lines.slice(0, i).some((line) => lineHasTurnId(line, noticeTurnId))) continue;
      return undefined;
    }
    unlinkedTrailingRefusal = true;
  }
  return { line: candidate, unlinkedTrailingRefusal };
}

/** The active apiError closing the latest turn, looking past trailing model_refusal notices from the same turn. */
export function trailingTurnError(lines: readonly ChatLine[]): Extract<ChatLine, { kind: "apiError" }> | undefined {
  const terminal = trailingTurnTerminal(lines);
  return terminal?.line.kind === "apiError" ? terminal.line : undefined;
}

/** Appends a synthetic apiError line from session.turn_error when the transcript lacks a trailing error/interrupt line,
 *  clearing emptyResponse on the preceding segment so a failed turn does not collapse into "No response returned". */
export function withSessionTurnError(
  lines: ChatLine[],
  session?: Pick<Session, "turn_error" | "turn_error_kind" | "turn_error_code" | "updated_at" | "state_since">,
): ChatLine[] {
  if (!lines.length || !session) return lines;
  const raw = session.turn_error?.trim();
  if (!raw || session.turn_error_kind === "stopped" || session.turn_error_kind === "user_stopped") return lines;
  const last = lines[lines.length - 1];
  const terminal = trailingTurnTerminal(lines);
  if (terminal && !terminal.unlinkedTrailingRefusal) return lines;
  if (isSilentFinishTailNoise(raw) && hasCompletedSilentFinishLine(last)) return lines;
  const kind = session.turn_error_kind;
  const code = session.turn_error_code;
  const parsed: APIErrorInfo | null = code === CONTEXT_STALLED_CODE
    ? { raw, code, transient: false, reason: t("lib-api-errors.context_stalled") }
    : parseAPIError(raw) ?? parseRetryAPIError(raw);
  if (!parsed) return lines;
  if (terminal?.unlinkedTrailingRefusal) {
    if (terminal.line.kind === "notice") return lines;
    if (sameErrorInfo(terminal.line.info, parsed)) return lines;
  }
  let transient = parsed.transient;
  if (kind === "unrecoverable" || kind === "user" || code === "compaction_sealed" || code === MEDIA_BUDGET_CODE || code === IMAGE_LIMIT_CODE || code === CONTEXT_TOO_LONG_CODE) {
    transient = false;
  } else if (kind === "transient" || kind === "no_output") {
    transient = true;
  }
  const reason = kind === "no_output" && parsed.reason === t("lib-api-errors.failed") ? raw : parsed.reason;
  const id = `err-turn:${last.id}:${raw}`;
  const seq = (last.kind === "segment" ? last.seg.user?.rawInput?.at(-1)?.seq : undefined) ?? 0;
  const ts = session.state_since ?? session.updated_at;
  const item: Item = { id, seq, role: "assistant", kind: "text", text: raw, is_error: true, ...(ts ? { ts } : {}) };
  const errLine: ChatLine = { kind: "apiError", id, item, info: { ...parsed, reason, transient }, count: 1 };
  // Only the trailing segment that actually carried `emptyResponse` is the failed/unanswered turn: preserve a durable
  // `cut` marker while clearing it so aggregation never counts it as clean. A normal completed answer followed by a
  // `no_output` session error must NOT gain `cut` (the adjacent synthetic apiError already blocks review aggregation).
  const head = last.kind === "segment" && last.seg.emptyResponse
    ? [...lines.slice(0, -1), { ...last, seg: { ...last.seg, emptyResponse: undefined, cut: true } }]
    : lines;
  return [...head, errLine];
}

/** Clears emptyResponse on the trailing segment while a confirming full-page transcript read is in flight. */
export function withoutTrailingEmptyResponse(lines: ChatLine[]): ChatLine[] {
  const last = lines.at(-1);
  if (!last || last.kind !== "segment" || !last.seg.emptyResponse) return lines;
  return [...lines.slice(0, -1), { ...last, seg: { ...last.seg, emptyResponse: undefined } }];
}

/** The key a top-level segment's emptyResponse is confirmed under: the line and the message it answers. */
export function emptyResponseKey(line: ChatLine): string | undefined {
  if (line.kind !== "segment" || !line.seg.emptyResponse || !line.seg.user) return undefined;
  return `${line.id}|${line.seg.user.id}`;
}

/**
 * The original owner segment ids whose bounded automatic empty-reply nudges are spent. The hub records this on the
 * exhaustion feed notice (`empty_nudge_exhausted` + `owner_item_id`); the owner segment keeps its emptyResponse marker
 * across the injected nudge blocks even though the nudges, not the owner, are the last transcript lines.
 */
export function exhaustedEmptyOwnerIds(feed: readonly { kind?: string; ref?: string; body?: Record<string, unknown> | null }[] | undefined): Set<string> {
  const ids = new Set<string>();
  for (const item of feed ?? []) {
    if (item.kind !== "notice" || item.body?.empty_nudge_exhausted !== true) continue;
    // New hubs carry the owner item id in the notice body; older hubs stored it in the feed item's Ref.
    const bodyId = typeof item.body?.owner_item_id === "string" ? item.body.owner_item_id : "";
    const ownerId = bodyId || item.ref || "";
    if (ownerId) ids.add(ownerId);
  }
  return ids;
}

/**
 * Whether an emptyResponse segment is the live last line or the exhaustion-anchored original owner turn. The
 * exhaustion anchor is only safe while every line after the owner segment is one of its own injected answer_again
 * nudges: once the conversation has moved on (a newer owner turn, an error card, a divider), Retry would replay the
 * stale owner payload out of order. `following` is the full ordered timeline; callers that cannot supply it keep the
 * older id-set-only behaviour for compatibility.
 */
export function retryEmptyAllowed(
  line: ChatLine,
  lastLineId: string | undefined,
  exhaustedOwners: ReadonlySet<string>,
  following?: readonly ChatLine[],
): boolean {
  if (line.kind !== "segment" || !line.seg.emptyResponse) return false;
  if (line.id === lastLineId) return true;
  const ownerId = line.seg.user?.id;
  if (!ownerId || !exhaustedOwners.has(ownerId)) return false;
  if (following === undefined) return true;
  const index = following.findIndex((candidate) => candidate.id === line.id);
  if (index < 0) return false;
  return following.slice(index + 1).every((candidate) => (
    candidate.kind === "segment" && candidate.seg.user?.injected?.state === "answer_again"
  ));
}

/** The top-level segments marked emptyResponse whose message `unconfirmed` holds: turns this page saw open that ended
 *  without their reply in hand. They need not be the last line: a new message sent, queued or worked on right after
 *  pushes an unconfirmed turn up the timeline before its reply has been read. */
export function unconfirmedEmptyResponses(lines: ChatLine[], unconfirmed: (userId: string) => boolean): string[] {
  const keys: string[] = [];
  for (const line of lines) {
    const key = emptyResponseKey(line);
    if (key && line.kind === "segment" && unconfirmed(line.seg.user!.id)) keys.push(key);
  }
  return keys;
}

/** Clears emptyResponse on the top-level segments whose key is in `keys` while their confirming read is in flight. */
export function withoutEmptyResponses(lines: ChatLine[], keys: ReadonlySet<string>): ChatLine[] {
  if (!keys.size) return lines;
  let changed = false;
  const out = lines.map((line) => {
    const key = emptyResponseKey(line);
    if (!key || !keys.has(key) || line.kind !== "segment") return line;
    changed = true;
    return { ...line, seg: { ...line.seg, emptyResponse: undefined } };
  });
  return changed ? out : lines;
}

/** Several recaps in a row (nothing else between) are one line, keeping the first one's id. */
export function foldRecaps(lines: ChatLine[]): ChatLine[] {
  const out: ChatLine[] = [];
  for (const l of lines) {
    const prev = out[out.length - 1];
    if (l.kind === "recaps" && prev?.kind === "recaps") out[out.length - 1] = { ...prev, items: [...prev.items, ...l.items] };
    else out.push(l);
  }
  return out;
}

/** The newest recap shown open, in full, as the chat's last line (#1360): in the flow with the agent's words, so it
 *  scrolls with them and never covers them. Only while it is the last line and `pending` (not closed); the older
 *  recaps folded into the same line stay a one-line chip above it. */
export type OpenRecap = { line: string; earlier: Item[]; newest: Item };

export function openRecap(lines: ChatLine[], pending?: Item): OpenRecap | undefined {
  const last = lines[lines.length - 1];
  if (!pending || last?.kind !== "recaps" || last.items[last.items.length - 1]?.id !== pending.id) return undefined;
  return { line: last.id, earlier: last.items.slice(0, -1), newest: pending };
}

/** Sent by another Persona conversation (conversation_new / conversation_send), not typed by you. */
export function isRelayed(msg: UserMessage): boolean {
  if (msg.client_msg_id || msg.rawInput?.some((item) => userSourceSentinel(item.text ?? ""))) return false;
  return msg.source?.kind === "conversation";
}

/** Typed (or dictated, or a quick command expanded) by you: the pale blue bubble. Persona's own messages, another
 *  session's and another conversation's are not. */
export function isOwnMessage(msg: UserMessage): boolean {
  return !msg.source && !msg.injected && !msg.from && !isRelayed(msg);
}

/** A /loop wakeup (the transcript records each as the "/loop …" prompt again): a quiet line, not a bubble. */
export function isLoopTick(msg: UserMessage): boolean {
  return msg.text.startsWith("/loop") && !msg.parts;
}
