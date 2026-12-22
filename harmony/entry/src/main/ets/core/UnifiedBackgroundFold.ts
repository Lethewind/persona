// Unified server/background fold contract for the HarmonyOS client (Phase 4C, #35466 / #28869).
//
// This is the HarmonyOS counterpart of the Web reference in PR #35541:
//   - web/src/lib/main-chat-fold.ts        (background round classification + fail-visible signals)
//   - web/src/views/chat/BackgroundFoldGroup.tsx (heterogeneous tally / category breakdown)
//   - web/src/lib/background-fold-fetch.ts  (on-demand range expansion planner)
//
// It is a pure projection module. It reuses Domain's part-aware `foldContains` / `compareItems`
// primitives so `#part` boundaries and numeric ordering stay identical to the transcript store;
// Domain itself is platform-free and loads under the Node host suite. Unknown wire fields and
// older hubs that omit scope/rounds/categories degrade to the original `work` semantics.

import { compareItems, foldContains } from './Domain.ts';
import type { TranscriptFold, TranscriptItem } from './Domain';

/** One category count inside a server background fold (proto.FoldCategoryCount). */
export interface FoldCategoryCount {
  readonly kind: string;
  readonly count: number;
}

/** The category vocabulary shared with the Web client. Unknown server kinds normalize to `notice`. */
export type UnifiedBackgroundCategory =
  | 'supervision'
  | 'conversation'
  | 'patrol'
  | 'scheduled_task'
  | 'internal_review'
  | 'settled_approval'
  | 'extension'
  | 'notice'
  | 'auto_forward'
  | 'auto_routed'
  | 'auto_section';

export const UNIFIED_CATEGORY_ORDER: readonly UnifiedBackgroundCategory[] = [
  'supervision',
  'conversation',
  'patrol',
  'scheduled_task',
  'internal_review',
  'settled_approval',
  'extension',
  'notice',
  'auto_forward',
  'auto_routed',
  'auto_section',
];

const KNOWN_CATEGORIES: ReadonlySet<string> = new Set<string>(UNIFIED_CATEGORY_ORDER);

/** Normalize a server category kind; an unknown kind is tolerated and shown as a generic notice. */
export function normalizeCategoryKind(kind: unknown): UnifiedBackgroundCategory {
  if (typeof kind !== 'string') return 'notice';
  return KNOWN_CATEGORIES.has(kind) ? kind as UnifiedBackgroundCategory : 'notice';
}

function isPositiveInt(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value > 0;
}

/** Tolerant decode of one `fold.categories[]` entry. Malformed entries are dropped. */
export function parseFoldCategoryCount(raw: unknown): FoldCategoryCount | null {
  if (raw === null || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const record = raw as Record<string, unknown>;
  const kind = record['kind'];
  const count = record['count'];
  if (typeof kind !== 'string' || kind.length === 0 || !isPositiveInt(count)) return null;
  return { kind, count };
}

/** Tolerant decode of `fold.categories`, preserving server order and dropping invalid entries. */
export function parseFoldCategories(raw: unknown): FoldCategoryCount[] {
  if (!Array.isArray(raw)) return [];
  const out: FoldCategoryCount[] = [];
  for (const entry of raw) {
    const parsed = parseFoldCategoryCount(entry);
    if (parsed) out.push(parsed);
  }
  return out;
}

/** `fold.scope` defaults to the historical `work` scope when an older hub omits it. */
export function foldScope(fold: TranscriptFold | undefined | null): string {
  const scope = fold?.['scope'];
  return typeof scope === 'string' && scope.length > 0 ? scope : 'work';
}

/** Optional server-reported round count; only positive safe integers are accepted. */
export function foldRounds(fold: TranscriptFold | undefined | null): number | undefined {
  const rounds = fold?.['rounds'];
  return isPositiveInt(rounds) ? rounds : undefined;
}

/** True for a server-side `KindFold(scope="background")` placeholder. */
export function isServerBackgroundFold(item: TranscriptItem | undefined | null): boolean {
  return !!item && item.kind === 'fold' && item.fold !== undefined && foldScope(item.fold) === 'background';
}

/** True for an ordinary work fold (the default for every fold produced by an older hub). */
export function isWorkFold(item: TranscriptItem | undefined | null): boolean {
  return !!item && item.kind === 'fold' && item.fold !== undefined && foldScope(item.fold) === 'work';
}

/**
 * Logical rounds represented by a server background fold. Prefers explicit `rounds`, then the sum
 * of positive category counts, and finally one placeholder when neither is present.
 */
export function serverFoldRoundCount(fold: TranscriptFold | undefined | null): number {
  if (!fold) return 1;
  const rounds = foldRounds(fold);
  if (rounds !== undefined) return rounds;
  const categories = parseFoldCategories(fold['categories']);
  const sum = categories.reduce((total, category) => total + category.count, 0);
  return sum > 0 ? sum : 1;
}

/** Aggregated category tally for one or more background contributions. */
export interface BackgroundTally {
  readonly count: number;
  readonly categories: readonly FoldCategoryCount[];
}

export function emptyTally(): BackgroundTally {
  return { count: 0, categories: [] };
}

/** Add one category contribution to a mutable tally map. */
export function bumpCategory(
  counts: Map<UnifiedBackgroundCategory, number>,
  category: UnifiedBackgroundCategory,
  amount: number = 1,
): void {
  counts.set(category, (counts.get(category) ?? 0) + amount);
}

/** Convert a tally map into an ordered, de-duplicated category breakdown. */
export function tallyFromCounts(counts: ReadonlyMap<UnifiedBackgroundCategory, number>): BackgroundTally {
  const categories: FoldCategoryCount[] = [];
  let count = 0;
  for (const category of UNIFIED_CATEGORY_ORDER) {
    const value = counts.get(category) ?? 0;
    if (value > 0) {
      categories.push({ kind: category, count: value });
      count += value;
    }
  }
  return { count, categories };
}

/** Add the counts carried by a server background fold to a tally map; returns its round count. */
export function addServerFoldCounts(
  fold: TranscriptFold | undefined | null,
  counts: Map<UnifiedBackgroundCategory, number>,
): number {
  const rounds = serverFoldRoundCount(fold);
  const categories = parseFoldCategories(fold?.['categories']).filter(c => c.count > 0);
  if (categories.length > 0) {
    for (const category of categories) bumpCategory(counts, normalizeCategoryKind(category.kind), category.count);
  } else {
    // Older/undecorated background placeholders are supervision activity by default.
    bumpCategory(counts, 'supervision', rounds);
  }
  return rounds;
}

// ---------------------------------------------------------------------------
// Fail-visible signals (port of web roundSignal / active pending handling)
// ---------------------------------------------------------------------------

/** Live pending identifiers that keep a card/plan expanded even after a receipt exists. */
export interface ActivePendingSignals {
  readonly activeToolUseIds?: ReadonlySet<string>;
  readonly activeInteractionIds?: ReadonlySet<string>;
  readonly activePlanIds?: ReadonlySet<string>;
}

/** Index tool results by their tool_use_id so a call can be paired with its receipt. */
export function buildResultMap(items: readonly TranscriptItem[]): Map<string, TranscriptItem> {
  const results = new Map<string, TranscriptItem>();
  for (const item of items) {
    const id = item.tool_use_id || item.toolUseId;
    if (item.kind === 'tool_result' && typeof id === 'string' && id) results.set(id, item);
  }
  return results;
}

/** Normalize Harmony's many tool-name wire spellings to the bare persona tool name. */
export function bareToolName(raw: unknown): string {
  if (typeof raw !== 'string' || !raw) return '';
  // Keep in sync with BackgroundActivity.visibilityTool (legacy product name is "jarvis").
  const suffixed = /^mcp_(?:persona|jarvis)(?:_[0-9a-f]{8,16})?_([a-z][a-z0-9_]*)$/i.exec(raw);
  if (suffixed) return suffixed[1];
  if (!raw.startsWith('mcp__')) return raw;
  const namespaced = /^mcp__(?:plugin_)?(?:persona|jarvis)__([a-z][a-z0-9_]*)$/i.exec(raw);
  return namespaced?.[1] ?? '';
}

function asObject(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : undefined;
}

function parsedJson(text: unknown): Record<string, unknown> | undefined {
  if (typeof text !== 'string') return undefined;
  const start = text.indexOf('{');
  const end = text.lastIndexOf('}');
  if (start < 0 || end <= start) return undefined;
  try {
    const value: unknown = JSON.parse(text.slice(start, end + 1));
    return asObject(value);
  } catch {
    return undefined;
  }
}

const INTERRUPT_MARKERS = new Set(['已中断', 'Interrupted', '中断しました']); // i18n-ignore: transcript markers
const RETRY_SUFFIX = '（正在重试）'; // i18n-ignore: transcript.APIRetrying

/**
 * Strip leading Antigravity Created At / Completed At wrapper headers (and an immediate Output: line) from a
 * tool receipt, mirroring the server's StripToolResultTimestampHeaders so anchored receipt rules see the body.
 */
const AGY_TS_HEADER = /^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;

export function stripResultTimestampHeaders(text: string): string {
  if (!AGY_TS_HEADER.test(text)) return text;
  return text.replace(AGY_TS_HEADER, '').replace(/^Output:\r?\n/, '');
}

/**
 * Anchor-prefix API/model error markers, mirrored from the server
 * `assistantwire.APIErrorMarkers` / `refusalMarkers` and the transcript notice prefix used by
 * `terminalInterruptOrAPIError`. Every marker is matched only at the very start of the text, so a
 * background conclusion that merely quotes or discusses one of these phrases (or shows it inside an
 * example code block) stays an ordinary foldable round.
 */
const ANCHORED_API_ERROR_PREFIXES: readonly string[] = [
  'API 错误：', // i18n-ignore: transcript.APIErrorPrefix
  'API Error:',
  "There's an issue with the selected model",
  'Failed to authenticate',
  'OAuth token has expired',
  'OAuth token revoked ·',
  'Invalid API key',
  'Not logged in ·',
  'Please run /login',
  'Login expired ·',
  'Login reached its time limit ·',
  'Request too large',
];

/**
 * A genuine structured error receipt: the WHOLE text parses as one JSON object carrying an error
 * signal (an optional leading timestamp wrapper is tolerated). Unlike the old first-`{`…last-`}`
 * scan, this never matches a JSON example embedded in prose or a fenced code block.
 */
function rootErrorReceipt(text: string): Record<string, unknown> | undefined {
  const trimmed = stripResultTimestampHeaders(text).trim();
  if (!trimmed.startsWith('{') || !trimmed.endsWith('}')) return undefined;
  let value: unknown;
  try {
    value = JSON.parse(trimmed);
  } catch {
    return undefined;
  }
  const obj = asObject(value);
  if (!obj) return undefined;
  if (obj['is_error'] === true) return obj;
  const error = obj['error'];
  if (typeof error === 'string' ? error.trim() !== '' : error !== null && typeof error === 'object') return obj;
  const code = obj['code'] ?? obj['error_code'];
  if (typeof code === 'string' ? code.trim() !== '' : typeof code === 'number' && code !== 0) return obj;
  return undefined;
}

/** True only for a prefix-anchored API/model error marker, never for the same words inside prose. */
function hasAnchoredAPIErrorMarker(text: string): boolean {
  if (/^api[ _]?error\s*:/i.test(text)) return true;
  return ANCHORED_API_ERROR_PREFIXES.some((prefix) => text.startsWith(prefix));
}

/** A terminal (non-retrying) API error, interruption or refusal must stay visible. */
export function isTerminalFailVisibleNotice(item: TranscriptItem): boolean {
  if (item.model_refusal !== undefined && item.model_refusal !== null) return true;
  if (item.kind !== 'notice' || item.task !== undefined || item.wake === true) return false;
  const text = typeof item.text === 'string' ? item.text.trimEnd() : '';
  if (!text) return false;
  if (INTERRUPT_MARKERS.has(text)) return true;
  if (text.endsWith(RETRY_SUFFIX)) return false;
  // Only a whole-text error receipt or an anchored marker is terminal.
  return rootErrorReceipt(text) !== undefined || hasAnchoredAPIErrorMarker(text);
}

/**
 * A failed/cut-off non-narration assistant answer is a terminal boundary (server terminalInterruptOrAPIError).
 * Narration rows are progress, not the final answer, and stay inside their round.
 */
export function isTerminalAssistantText(item: TranscriptItem): boolean {
  if (item.role !== 'assistant' || item.kind !== 'text' || item.narration === true) return false;
  if (item.is_error === true) return true;
  const text = typeof item.text === 'string' ? item.text.trim() : '';
  if (!text || text.endsWith(RETRY_SUFFIX)) return false;
  return rootErrorReceipt(text) !== undefined || hasAnchoredAPIErrorMarker(text);
}

const PLAN_NEEDS_START_RE = /^Plan\s+([^\s]+)\s+needs the user's Start\b/;

/**
 * Plan id named by a task_plan receipt: the production plain-text Start receipt
 * ("Plan <id> needs the user's Start ...") first, then JSON plan_id/id. Mirrors the server taskPlanReceiptID.
 */
export function taskPlanReceiptId(text: unknown): string | undefined {
  if (typeof text !== 'string') return undefined;
  const raw = stripResultTimestampHeaders(text).trim();
  const textMatch = PLAN_NEEDS_START_RE.exec(raw);
  if (textMatch) return textMatch[1];
  const receipt = parsedJson(raw);
  const planId = receipt?.['plan_id'];
  if (typeof planId === 'string' && planId.trim()) return planId.trim();
  const id = receipt?.['id'];
  if (typeof id === 'string' && id.trim()) return id.trim();
  return undefined;
}

const ESCALATED_REVIEW_MARKERS = [
  'The owner was asked whether to postpone it',
  'waits for the user',
  'started on the next model candidate',
];

/**
 * A task_review receipt the server converted into an owner decision (parked/rework escalation, a user-waiting
 * receipt or an owner_action JSON receipt) stays visible. Mirrors fold_supervision.taskReviewEscalatedToOwner.
 */
export function taskReviewEscalatedToOwner(text: unknown): boolean {
  if (typeof text !== 'string') return false;
  const raw = stripResultTimestampHeaders(text).trim();
  if (!raw) return false;
  if (ESCALATED_REVIEW_MARKERS.some(marker => raw.includes(marker))) return true;
  if (!raw.startsWith('{')) return false;
  const receipt = parsedJson(raw);
  return !!receipt && (receipt['needs_user'] === true || receipt['owner_action'] === true ||
    receipt['verdict'] === 'needs_user');
}

const LEGACY_STANDALONE_ESCALATE_RE = /^The card went one level up its custody chain, to [^\s.]+\.$/;
const LEGACY_SPACE_CHAIN_ESCALATE_RE = /^[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.$/;

/**
 * Whether a successful ask_escalate result stayed inside the internal custody chain. New results carry the strict
 * `{"background":true}` object (only an optional string message); historical plain-text chain climbs match exact
 * formats. Any unrecognized or owner-bound result returns false (fail closed). Mirrors internalAskEscalateResult.
 */
export function isInternalAskEscalateResult(text: unknown): boolean {
  if (typeof text !== 'string') return false;
  const raw = stripResultTimestampHeaders(text);
  const trimmed = raw.trim();
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    if (!trimmed.startsWith('{') || !trimmed.endsWith('}')) return false;
    let parsed: unknown;
    try {
      parsed = JSON.parse(trimmed);
    } catch {
      return false;
    }
    const receipt = asObject(parsed);
    if (!receipt || receipt['background'] !== true) return false;
    return Object.keys(receipt).every(key => key === 'background' ||
      (key === 'message' && typeof receipt[key] === 'string'));
  }
  return LEGACY_STANDALONE_ESCALATE_RE.test(trimmed) || LEGACY_SPACE_CHAIN_ESCALATE_RE.test(trimmed);
}

/** Parse a tool input that may arrive as an object or a JSON string. */
function toolInputObject(raw: unknown): Record<string, unknown> | undefined {
  const object = asObject(raw);
  if (object) return object;
  if (typeof raw === 'string') return parsedJson(raw);
  return undefined;
}

export interface ResolvedToolCall {
  readonly name: string;
  readonly input: Record<string, unknown> | undefined;
}

/**
 * Resolve the canonical bare tool name and inner arguments of a call, unpacking persona_call / persona_tool_call
 * dispatch envelopes. Mirrors compat.FoldInnerCall so owner_quote/verdict checks see the real arguments.
 */
export function resolveToolCall(item: TranscriptItem): ResolvedToolCall {
  const outerName = bareToolName(item.tool_name);
  const outerInput = toolInputObject(item.tool_input);
  if ((outerName === 'persona_call' || outerName === 'persona_tool_call') && outerInput) {
    const innerName = typeof outerInput['name'] === 'string' ? bareToolName(outerInput['name']) : '';
    if (innerName) {
      return { name: innerName, input: toolInputObject(outerInput['arguments']) };
    }
  }
  return { name: outerName, input: outerInput };
}

/** An explicit non-empty owner_quote in the real call arguments keeps the round owner-visible. */
export function carriesOwnerQuote(input: Record<string, unknown> | undefined): boolean {
  const quote = input?.['owner_quote'];
  return typeof quote === 'string' && quote.trim().length > 0;
}

/** Explicit P1 notify_user without the owner's own words is background news that may fold. */
export function backgroundNewsNotice(input: Record<string, unknown> | undefined): boolean {
  return input?.['push_level'] === 'P1' && String(input?.['owner_quote'] ?? '').trim() === '';
}

/** An oversized/truncated persisted review row cannot prove an internal verdict: fail closed. */
function taskReviewClipped(item: TranscriptItem): boolean {
  if (typeof item['full_size'] === 'string' && item['full_size'].length > 0) return true;
  const stored = asObject(item['stored']);
  return !!stored && stored['complete'] === false;
}

/**
 * Owner-facing verdict for a paired, non-error task_review outcome under Plan A: needs_user always is; accepted
 * stays visible only with user_check; parked/rework stay visible only when the receipt escalated to the owner.
 * Missing or non-object arguments leave the verdict unknown and fail closed.
 */
function taskReviewVerdictOwner(call: ResolvedToolCall, result: TranscriptItem | undefined): boolean {
  const input = call.input;
  if (!input) return true;
  const verdict = input['verdict'];
  if (verdict === 'needs_user') return true;
  if (verdict === 'accepted') return input['user_check'] === true;
  if (verdict === 'parked' || verdict === 'rework') {
    return !!result && taskReviewEscalatedToOwner(result.text);
  }
  return false;
}

/**
 * Canonical owner-request relay block: a leading `<persona-context kind="owner-request" message_id="…">` carrying
 * the owner's directed words. Such a relay is the owner's own boundary even when its delivery id is automated.
 */
export function hasOwnerRequestContext(text: unknown): boolean {
  if (typeof text !== 'string') return false;
  // Attribute order is not guaranteed; match the opening context tag carrying both markers.
  return /<persona-context\b[^>]*\bkind="owner-request"[^>]*\bmessage_id="[^"]*"/u.test(text) ||
    /<persona-context\b[^>]*\bmessage_id="[^"]*"[^>]*\bkind="owner-request"/u.test(text);
}

/** Manager-assigned automated delivery ids for routine relays/A2A deliveries, never typed by the owner. */
const AUTOMATED_CLIENT_ID_RE = /^(?:segment-once:relay-[a-f0-9]{24}(?:-retry)?|persona-a2a-.+)$/;

export function isAutomatedDeliveryClientId(clientMsgId: unknown): boolean {
  return typeof clientMsgId === 'string' && AUTOMATED_CLIENT_ID_RE.test(clientMsgId);
}

/** Whether an ask_user call is still actively waiting for the owner. */
export function isActiveAskUserCall(
  call: TranscriptItem,
  result: TranscriptItem | undefined,
  active?: ActivePendingSignals,
): boolean {
  if (!result) return true;
  const id = call.tool_use_id || call.toolUseId;
  if (id && active?.activeToolUseIds?.has(id)) return true;
  const interactionId = parsedJson(result.text)?.['interaction_id'];
  return typeof interactionId === 'string' && !!active?.activeInteractionIds?.has(interactionId);
}

export type RoundSignal = 'owner' | 'settled' | false;

/**
 * Single-pass scan for owner-visible signals vs settled approval/decision calls (Plan A, #36137).
 * `owner` forces the round to stay expanded (fail-visible); `settled` marks a completed
 * approval/decision round that may auto-collapse as `settled_approval`.
 *
 * Mirrors server `roundHasHardBoundary` / `settledApprovalCategory`: every tool call without its paired result is a
 * live boundary, owner quotes/urgent calls/active cards/terminal errors stay visible, and an autonomous accepted
 * review or a settled dispatch/plan/relay round folds even without a receipt `background` marker.
 */
export function roundSignal(
  items: readonly TranscriptItem[],
  results: ReadonlyMap<string, TranscriptItem> = buildResultMap(items),
  active?: ActivePendingSignals,
): RoundSignal {
  let settled = false;
  for (const item of items) {
    if (item.supervision_user === true || item.fold?.['supervision_user'] === true ||
      isTerminalFailVisibleNotice(item) || isTerminalAssistantText(item)) {
      return 'owner';
    }
  }
  for (const item of items) {
    if (item.kind !== 'tool_use') continue;
    const id = item.tool_use_id || item.toolUseId;
    const result = id ? results.get(id) : undefined;
    // An unpaired call is still running: a hard fold boundary regardless of tool name.
    if (id && !result) return 'owner';
    const call = resolveToolCall(item);
    const name = call.name;
    if (name === 'urgent_call') return 'owner';
    // An explicit owner quote is the owner's own demand even inside a dispatch envelope.
    if (carriesOwnerQuote(call.input)) return 'owner';
    if (name === 'ask_user') {
      if (isActiveAskUserCall(item, result, active)) return 'owner';
      if (result && result.is_error !== true) settled = true;
      continue;
    }
    if (name === 'task_plan') {
      if (!result) return 'owner';
      if (result.is_error === true) continue;
      const planId = taskPlanReceiptId(result.text);
      if (planId && active?.activePlanIds?.has(planId)) return 'owner';
      settled = true;
      continue;
    }
    // Clipped/truncated review arguments fail closed even when the receipt errored.
    if (name === 'task_review' && taskReviewClipped(item)) return 'owner';
    if (result?.is_error === true) continue;
    const input = call.input ?? {};
    if (name === 'notify_user') {
      const backgroundNews = backgroundNewsNotice(input);
      if (!backgroundNews) return 'owner';
      continue;
    }
    if (name === 'supervision_finish') {
      const receipt = parsedJson(result?.text ?? item.text);
      if (input['visibility'] === 'user' || receipt?.['visibility'] === 'user') return 'owner';
    } else if (name === 'task_review') {
      // Owner-facing verdicts stay open; every other settled review is background.
      if (taskReviewVerdictOwner(call, result)) return 'owner';
      settled = true;
    } else if (name === 'ask_escalate') {
      const receiptText = result?.text ?? item.text;
      if (!isInternalAskEscalateResult(receiptText)) return 'owner';
      settled = true;
    }
  }
  return settled ? 'settled' : false;
}

// ---------------------------------------------------------------------------
// Unified heterogeneous group projection
// ---------------------------------------------------------------------------

export interface UnifiedBackgroundGroup {
  /** Stable group key (first member id). */
  readonly id: string;
  readonly startSeq: number;
  readonly endSeq: number;
  /** Total logical rounds/events represented. */
  readonly count: number;
  /** Ordered category breakdown. */
  readonly categories: readonly FoldCategoryCount[];
  /** False means fail-visible: the group must stay expanded. */
  readonly collapsed: boolean;
  /** Machine-readable reason when `collapsed` is false. */
  readonly reason?: 'active' | 'terminal' | 'owner' | 'live' | 'empty';
  /** All member item ids in arrival order. */
  readonly itemIds: readonly string[];
  /** Server `scope="background"` fold ids belonging to this group. */
  readonly serverFoldIds: readonly string[];
}

export interface UnifiedGroupOptions {
  /** The run is the still-running live tail round: always keep it expanded. */
  readonly running?: boolean;
  readonly active?: ActivePendingSignals;
  /**
   * Projection mode: a loose sub-round contributes only when it carries validated automated
   * background provenance. The transcript projection spans real owner boundaries, so the
   * assistant reply immediately after an owner message is foreground work and must never be
   * counted as internal_review/settled_approval. Server `scope="background"` folds still count
   * independently of this flag because the server is authoritative for them.
   */
  readonly requireBackgroundProvenance?: boolean;
}

/** A source block explicitly carrying the owner's own words/subscription stays fail-visible. */
export function hasOwnerSource(items: readonly TranscriptItem[]): boolean {
  for (const item of items) {
    const source = asObject(item.source);
    if (source && (source['owner_subscribed'] === true || source['owner_quoted'] === true)) return true;
    // A canonical owner-request relay quote carries the owner's directed words even though its delivery id is
    // manager-assigned and automated.
    if (item.role === 'user' && item.kind === 'text' && hasOwnerRequestContext(item.text)) return true;
  }
  return false;
}

/** A genuine owner message boundary: a real user text/image (not a tool echo/wake/background input). */
export function isRealUserBoundary(item: TranscriptItem): boolean {
  if (item.role !== 'user') return false;
  if (item.tool_use_id || item.toolUseId) return false;
  if (item.wake === true) return false;
  if (item.kind === 'text' || item.kind === 'image') {
    // Automated background inputs are injected/sourced, not the owner typing.
    const source = asObject(item.source);
    if (source && (source['owner_subscribed'] === true || source['owner_quoted'] === true)) return true;
    // Manager-assigned relay/A2A delivery ids open background rounds; an owner-request quote inside still fails
    // visible through hasOwnerSource and must not split the run as a typed owner boundary.
    if (isAutomatedDeliveryClientId(item.client_msg_id)) return false;
    if (item.client_msg_id) return true;
    return item.kind === 'image';
  }
  return false;
}

/** Classify one non-server run's dominant category from its source/injected metadata. */
function sourceCategory(items: readonly TranscriptItem[]): UnifiedBackgroundCategory | undefined {
  const opening = items.find(i => i.role === 'user' && i.kind === 'text');
  const source = asObject(opening?.source);
  const injected = asObject(opening?.injected);
  const sourceKind = typeof source?.['kind'] === 'string' ? source['kind'] : undefined;
  const injectedState = typeof injected?.['state'] === 'string' ? injected['state'] : undefined;
  if (sourceKind === 'supervision' || (!source && injectedState === 'supervise')) return 'supervision';
  if (sourceKind === 'conversation') return 'conversation';
  if (sourceKind === 'patrol' || sourceKind === 'followup') return 'patrol';
  if (sourceKind === 'scheduled_task') return 'scheduled_task';
  if (injected?.['kind'] === 'extension_event') return injectedState === 'info' ? 'extension' : undefined;
  if (injected?.['kind'] === 'task_notice') return injectedState === 'done' ? 'notice' : undefined;
  if (sourceKind === 'notice') return 'notice';
  if (sourceKind === 'followup') return 'patrol';
  return undefined;
}

/** A background user input opens a new sub-round inside one coalesced run. */
function isBackgroundInput(item: TranscriptItem): boolean {
  return item.role === 'user' && item.kind === 'text' && !item.tool_use_id && !item.toolUseId;
}

/** Split loose items into sub-rounds at each background input boundary. */
function segmentSubRounds(items: readonly TranscriptItem[]): TranscriptItem[][] {
  const rounds: TranscriptItem[][] = [];
  let current: TranscriptItem[] = [];
  for (const item of items) {
    if (isBackgroundInput(item) && current.length > 0) {
      rounds.push(current);
      current = [];
    }
    current.push(item);
  }
  if (current.length > 0) rounds.push(current);
  return rounds;
}

/**
 * Classify one sub-round; undefined means it carries no foldable background contribution.
 * In projection mode (`requireProvenance`), a loose round without validated automated-background
 * provenance is the owner's foreground turn and is never counted, even if it contains ordinary
 * tool calls or a completed task_plan/ask_user receipt.
 */
function classifySubRound(
  round: readonly TranscriptItem[],
  active?: ActivePendingSignals,
  requireProvenance: boolean = false,
): UnifiedBackgroundCategory | undefined {
  const results = buildResultMap(round);
  const signal = roundSignal(round, results, active);
  const sourced = sourceCategory(round);
  if (requireProvenance && sourced === undefined) return undefined;
  if (signal === 'owner') return undefined; // whole-run guard keeps the group open
  if (signal === 'settled') return 'settled_approval';
  if (sourced) return sourced;
  return round.some(i => i.kind === 'tool_use' || i.kind === 'tool_result') ? 'internal_review' : undefined;
}

/**
 * Build the unified compact group descriptor for one contiguous run of non-user activity.
 *
 * The group collapses only when every fail-visible guard is clear and there is at least one
 * background contribution. A settled approval/decision run is reported under
 * `settled_approval`; active cards, terminal errors, urgent calls, owner quotes and the live
 * tail keep `collapsed === false`.
 */
export function buildUnifiedBackgroundGroup(
  items: readonly TranscriptItem[],
  options: UnifiedGroupOptions = {},
): UnifiedBackgroundGroup | null {
  if (items.length === 0) return null;
  const counts = new Map<UnifiedBackgroundCategory, number>();
  const serverFoldIds: string[] = [];

  for (const item of items) {
    if (isServerBackgroundFold(item)) {
      serverFoldIds.push(item.id);
      addServerFoldCounts(item.fold, counts);
    }
  }

  const signal = roundSignal(items, buildResultMap(items), options.active);
  if (options.running === true) {
    const tally = tallyFromCounts(counts);
    return {
      id: items[0].id, startSeq: items[0].seq, endSeq: items[items.length - 1].seq,
      count: tally.count || 1, categories: tally.categories,
      collapsed: false, reason: 'live', itemIds: items.map(i => i.id), serverFoldIds,
    };
  }
  if (signal === 'owner' || hasOwnerSource(items)) {
    const tally = tallyFromCounts(counts);
    return {
      id: items[0].id, startSeq: items[0].seq, endSeq: items[items.length - 1].seq,
      count: tally.count || 1, categories: tally.categories,
      collapsed: false, reason: 'owner', itemIds: items.map(i => i.id), serverFoldIds,
    };
  }

  // Loose (non-fold) sub-rounds contribute one category each, alongside server fold counts, so
  // heterogeneous supervision/patrol/review/approval activity coalesces into one breakdown.
  const loose = items.filter(item => item.kind !== 'fold');
  for (const subRound of segmentSubRounds(loose)) {
    const category = classifySubRound(subRound, options.active, options.requireBackgroundProvenance === true);
    if (category) bumpCategory(counts, category);
  }

  const tally = tallyFromCounts(counts);
  if (tally.count === 0) {
    return {
      id: items[0].id, startSeq: items[0].seq, endSeq: items[items.length - 1].seq,
      count: 0, categories: [], collapsed: false, reason: 'empty',
      itemIds: items.map(i => i.id), serverFoldIds,
    };
  }
  return {
    id: items[0].id, startSeq: items[0].seq, endSeq: items[items.length - 1].seq,
    count: tally.count, categories: tally.categories, collapsed: true,
    itemIds: items.map(i => i.id), serverFoldIds,
  };
}

/**
 * Partition a chronological transcript into real-owner exchanges and the background runs between
 * (and after) them. Each run is projected through `buildUnifiedBackgroundGroup`. Runs that must
 * stay fail-visible are still returned with `collapsed: false` so the renderer keeps them open.
 */
export function projectUnifiedBackgroundGroups(
  items: readonly TranscriptItem[],
  options: UnifiedGroupOptions = {},
): UnifiedBackgroundGroup[] {
  const groups: UnifiedBackgroundGroup[] = [];
  let run: TranscriptItem[] = [];
  const flush = (): void => {
    if (run.length === 0) return;
    // Projection spans real owner boundaries, so loose rounds must carry automated-background
    // provenance. A run with no counted contribution (the owner's ordinary foreground reply)
    // is not a background group and must not surface as an empty/fail-visible summary row.
    const group = buildUnifiedBackgroundGroup(run, { ...options, requireBackgroundProvenance: true });
    run = [];
    if (group && group.count > 0) groups.push(group);
  };
  for (const item of items) {
    if (isRealUserBoundary(item)) {
      flush();
      continue;
    }
    run.push(item);
  }
  flush();
  return groups;
}

/** Ordered category breakdown for a tally, suitable for localized "· N kind" parts. */
export function categoryBreakdownText(
  categories: readonly FoldCategoryCount[],
  label: (kind: UnifiedBackgroundCategory) => string,
): string {
  return categories
    .filter(c => c.count > 0)
    .map(c => label(normalizeCategoryKind(c.kind)) + ' ' + String(c.count))
    .join(' · ');
}

// ---------------------------------------------------------------------------
// On-demand server background-fold expansion planner + session-memory cache
// ---------------------------------------------------------------------------

export interface ExpandedBackgroundFold {
  readonly items: readonly TranscriptItem[];
  readonly more: boolean;
  readonly nextFrom?: number;
}

/**
 * Build the range request for one background placeholder. The first page starts at the fold's own
 * seq (matching the Web client) and always asks the hub to expand inner work folds.
 */
export function backgroundFoldRangeQuery(fold: TranscriptItem, continueFrom?: number): string {
  const through = fold.fold?.through_seq;
  if (typeof through !== 'number') return '';
  const from = typeof continueFrom === 'number' && continueFrom > 0 ? continueFrom : fold.seq;
  return 'from_seq=' + String(from) + '&through_seq=' + String(through) + '&fold_work=1&lazy_images=1';
}

/**
 * Whether an item belongs inside the fold's span, including `#part` boundaries. A whole-seq
 * comparison would pull same-seq sibling parts earlier than `fold.id` or later than
 * `fold.through_id` into the expansion, so delegate to the store's part-aware `foldContains`.
 */
export function insideFoldRange(item: TranscriptItem, fold: TranscriptItem): boolean {
  return foldContains(fold, item);
}

/**
 * Reduce one range page into the expanded fold: keep items inside the range, drop nested
 * background placeholders (they expand on their own), and merge/dedupe with cached pages.
 */
export function reduceBackgroundFoldPage(
  fold: TranscriptItem,
  pageItems: readonly TranscriptItem[],
  more: boolean,
  cached?: ExpandedBackgroundFold,
): ExpandedBackgroundFold {
  const expanded = pageItems.filter(item => insideFoldRange(item, fold) && !isServerBackgroundFold(item));
  const merged = mergeFoldItems(cached?.items ?? [], expanded);
  const lastSeq = pageItems.length > 0 ? pageItems[pageItems.length - 1].seq : undefined;
  const through = fold.fold?.through_seq;
  const minNextFrom = Math.max(
    fold.seq + 1,
    typeof cached?.nextFrom === 'number' && Number.isSafeInteger(cached.nextFrom) ? cached.nextFrom + 1 : 0,
  );
  let nextFrom: number | undefined;
  if (more && typeof lastSeq === 'number' && Number.isSafeInteger(lastSeq)) {
    const candidate = lastSeq + 1;
    if (typeof through === 'number' && candidate >= minNextFrom && candidate <= through) {
      nextFrom = candidate;
    }
  }
  return { items: merged, more: more && nextFrom !== undefined, nextFrom };
}

/** Chronological merge of two item lists de-duplicated by id (first occurrence wins). */
export function mergeFoldItems(
  left: readonly TranscriptItem[],
  right: readonly TranscriptItem[],
): TranscriptItem[] {
  const byId = new Map<string, TranscriptItem>();
  for (const item of left) byId.set(item.id, item);
  for (const item of right) if (!byId.has(item.id)) byId.set(item.id, item);
  // Numeric `#part` order, not lexicographic id order (`#10` must follow `#2`).
  return [...byId.values()].sort(compareItems);
}

/**
 * Session-memory-only cache of expanded background folds keyed by `fold.id`. It must never be
 * persisted into the transcript history budget (mirrors the Web `backgroundFoldCache`).
 */
export class BackgroundFoldSessionCache {
  private readonly entries = new Map<string, ExpandedBackgroundFold>();

  get(foldId: string): ExpandedBackgroundFold | undefined {
    return this.entries.get(foldId);
  }

  has(foldId: string): boolean {
    return this.entries.has(foldId);
  }

  put(foldId: string, value: ExpandedBackgroundFold): void {
    this.entries.set(foldId, value);
  }

  /** Merge a fresh page into the cached value for one fold. */
  mergePage(foldId: string, fold: TranscriptItem, pageItems: readonly TranscriptItem[], more: boolean): ExpandedBackgroundFold {
    const reduced = reduceBackgroundFoldPage(fold, pageItems, more, this.entries.get(foldId));
    this.entries.set(foldId, reduced);
    return reduced;
  }

  delete(foldId: string): void {
    this.entries.delete(foldId);
  }

  clear(): void {
    this.entries.clear();
  }

  get size(): number {
    return this.entries.size;
  }
}

/**
 * Tracks the transcript history generation for UI-side expansion state. Replacing a transcript
 * file can reuse the same session/seq/fold ids while the node reports a new `history`
 * (docs/lessons/harmony.md, "Transcript pages belong to one history"); `TranscriptModel` bumps
 * its history epoch and clears `BackgroundFoldSessionCache` at that boundary. The drawer's
 * rendered `backgroundExpansions` must invalidate on the same generation change, otherwise stale
 * expansions from the old history stay mounted under identical fold ids.
 *
 * The first observed generation establishes the baseline without invalidating (the map starts
 * empty); every later change returns true so the caller drops its expansions.
 */
export class BackgroundExpansionGeneration {
  private generation: number = -1;

  /** Feed the model's current history epoch; true when a replacement requires clearing expansions. */
  observe(generation: unknown): boolean {
    const value = typeof generation === 'number' && Number.isSafeInteger(generation) && generation >= 0
      ? generation
      : 0;
    if (this.generation === -1) {
      this.generation = value;
      return false;
    }
    if (value === this.generation) return false;
    this.generation = value;
    return true;
  }

  /** Re-arm the baseline after a full reload (the caller already cleared the map). */
  reset(): void {
    this.generation = -1;
  }

  get current(): number {
    return this.generation;
  }
}

// ---------------------------------------------------------------------------
// Bounded contiguous tail-window merge for backward paging (cache audit)
// ---------------------------------------------------------------------------

/**
 * Merge a newly fetched older page into the contiguous tail window.
 *
 * The result is the largest contiguous newest suffix (by seq) within `maxItems`. Older items are
 * dropped only from the oldest end; whenever anything is dropped (or the server says there is
 * more), `hasMore` is forced to `true` so the UI can keep paging backward. This is the Harmony
 * counterpart of `selectContinuousFeedCachePage` / the Web `loadEarlier` forward-merge.
 */
export function mergeContiguousTailWindow(
  current: readonly TranscriptItem[],
  older: readonly TranscriptItem[],
  serverHasMore: boolean | null | undefined,
  maxItems: number,
): { items: TranscriptItem[]; hasMore: boolean } {
  const byId = new Map<string, TranscriptItem>();
  for (const item of current) byId.set(item.id, item);
  for (const item of older) if (!byId.has(item.id)) byId.set(item.id, item);
  const all = [...byId.values()].sort(compareItems);
  const cap = Number.isFinite(maxItems) && maxItems > 0 ? Math.floor(maxItems) : 0;
  let begin = cap > 0 && all.length > cap ? all.length - cap : 0;
  while (begin > 0 && begin < all.length) {
    const currentSeq = all[begin].seq;
    const olderSeq = all[begin - 1].seq;
    if (typeof currentSeq !== 'number' || typeof olderSeq !== 'number' || currentSeq !== olderSeq) break;
    begin++;
  }
  const bounded = begin > 0 ? all.slice(begin) : all;
  const trimmed = bounded.length < all.length;
  return { items: bounded, hasMore: serverHasMore === true || trimmed };
}

/** Stable localization key for a category kind; the ArkUI layer resolves it through `tr()`. */
export function unifiedCategoryLabelKey(kind: string): string {
  switch (normalizeCategoryKind(kind)) {
    case 'supervision': return 'bg_cat_supervision';
    case 'conversation': return 'bg_cat_conversation';
    case 'patrol': return 'bg_cat_patrol';
    case 'scheduled_task': return 'bg_cat_scheduled_task';
    case 'internal_review': return 'bg_cat_internal_review';
    case 'settled_approval': return 'bg_cat_settled_approval';
    case 'extension': return 'bg_cat_extension';
    case 'auto_forward': return 'bg_cat_auto_forward';
    case 'auto_routed': return 'bg_cat_auto_routed';
    case 'auto_section': return 'bg_cat_auto_section';
    case 'notice':
    default: return 'bg_cat_notice';
  }
}

export interface UnifiedCategoryView {
  readonly kind: UnifiedBackgroundCategory;
  readonly labelKey: string;
  readonly count: number;
}

/** Compact view model for the single coalesced summary fold row (total + category breakdown). */
export interface UnifiedBackgroundSummaryView {
  readonly total: number;
  readonly groupCount: number;
  readonly categories: readonly UnifiedCategoryView[];
  /** True only when every interval is safely collapsible. */
  readonly allCollapsed: boolean;
  /** True when at least one interval is fail-visible and must stay open. */
  readonly hasFailVisible: boolean;
}

/** Aggregate projected groups into one total plus an ordered category breakdown for the summary row. */
export function summarizeUnifiedBackground(groups: readonly UnifiedBackgroundGroup[]): UnifiedBackgroundSummaryView {
  const counts = new Map<UnifiedBackgroundCategory, number>();
  let total = 0;
  let hasFailVisible = false;
  for (const group of groups) {
    total += group.count;
    if (!group.collapsed) hasFailVisible = true;
    for (const category of group.categories) {
      const kind = normalizeCategoryKind(category.kind);
      counts.set(kind, (counts.get(kind) ?? 0) + category.count);
    }
  }
  const categories = UNIFIED_CATEGORY_ORDER
    .filter((kind: UnifiedBackgroundCategory): boolean => (counts.get(kind) ?? 0) > 0)
    .map((kind: UnifiedBackgroundCategory): UnifiedCategoryView => ({
      kind, labelKey: unifiedCategoryLabelKey(kind), count: counts.get(kind) ?? 0,
    }));
  return { total, groupCount: groups.length, categories, allCollapsed: groups.length > 0 && !hasFailVisible, hasFailVisible };
}

/** View model for a server `scope="background"` placeholder's own total/category summary. */
export interface ServerBackgroundFoldView {
  readonly foldId: string;
  readonly total: number;
  readonly categories: readonly UnifiedCategoryView[];
}

/**
 * Select server background folds that the unified groups reference but that no managed activity
 * round row renders. When one server fold replaces every loose background round between two real
 * owner messages, `splitBackgroundRounds` leaves it in the ignored timeline, so without this the
 * fold has no clickable lazy-expand entry. Folds already owned by a round are excluded because
 * the round's work summary already renders their expand button.
 */
export function selectStandaloneServerFolds(
  items: readonly TranscriptItem[],
  groups: readonly UnifiedBackgroundGroup[],
  renderedFoldIds: ReadonlySet<string>,
): TranscriptItem[] {
  const byId = new Map<string, TranscriptItem>();
  for (const item of items) {
    if (item.kind === 'fold') byId.set(item.id, item);
  }
  const seen = new Set<string>();
  const out: TranscriptItem[] = [];
  for (const group of groups) {
    for (const foldId of group.serverFoldIds) {
      if (seen.has(foldId) || renderedFoldIds.has(foldId)) continue;
      const fold = byId.get(foldId);
      if (fold && isServerBackgroundFold(fold)) {
        seen.add(foldId);
        out.push(fold);
      }
    }
  }
  return out;
}

export function summarizeServerBackgroundFold(item: TranscriptItem): ServerBackgroundFoldView | undefined {
  if (!isServerBackgroundFold(item) || !item.fold) return undefined;
  const counts = new Map<UnifiedBackgroundCategory, number>();
  for (const entry of parseFoldCategories(item.fold.categories)) {
    const kind = normalizeCategoryKind(entry.kind);
    counts.set(kind, (counts.get(kind) ?? 0) + entry.count);
  }
  const categories = UNIFIED_CATEGORY_ORDER
    .filter((kind: UnifiedBackgroundCategory): boolean => (counts.get(kind) ?? 0) > 0)
    .map((kind: UnifiedBackgroundCategory): UnifiedCategoryView => ({
      kind, labelKey: unifiedCategoryLabelKey(kind), count: counts.get(kind) ?? 0,
    }));
  return { foldId: item.id, total: serverFoldRoundCount(item.fold), categories };
}
