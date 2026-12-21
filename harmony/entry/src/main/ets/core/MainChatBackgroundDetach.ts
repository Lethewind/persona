// Strict Main Chat background detachment, per-conversation monotonic `background_seen` watermarks,
// and attention-first scheduled-run partitioning (#24004).
// Matches `spec/fixtures/main-chat-background/cases.json` 100% identically to Go (`server/internal/transcript`)
// and Web (`web/src/lib/main-chat-fold.ts`). Zero `@kit.*` or ArkUI imports.

import type { TranscriptFold, TranscriptItem } from './Domain';

export type MainChatDetachCategory =
  | ''
  | 'supervision'
  | 'conversation'
  | 'patrol'
  | 'scheduled_task'
  | 'internal_review'
  | 'settled_approval'
  | 'extension'
  | 'notice';

export interface ActivePendingSignals {
  readonly activeToolUseIds?: ReadonlySet<string>;
  readonly activeInteractionIds?: ReadonlySet<string>;
  readonly activePlanIds?: ReadonlySet<string>;
  readonly pendingStateUnknown?: boolean;
}

function sortedSetKey(set?: ReadonlySet<string>): string {
  if (!set || set.size === 0) return '';
  return Array.from(set).sort().join('\u0001');
}

/** Deterministic fingerprint of active pending signals so projections refresh on non-transcript changes. */
export function activePendingSignalsKey(active?: ActivePendingSignals): string {
  if (!active) return '';
  return (active.pendingStateUnknown === true ? '1' : '0') + '\u0002' +
    sortedSetKey(active.activeToolUseIds) + '\u0002' +
    sortedSetKey(active.activeInteractionIds) + '\u0002' +
    sortedSetKey(active.activePlanIds);
}

/**
 * Shared fixture evidence structure matching `spec/fixtures/main-chat-background/cases.json`.
 */
export interface MainChatDetachEvidence {
  readonly has_items?: boolean;
  readonly source_kind?: string;
  readonly source_title?: string;
  readonly source_push?: string;
  readonly injected_kind?: string;
  readonly injected_state?: string;
  readonly supervision_user?: boolean;
  readonly supervision_level?: string;
  readonly owner_request_context?: boolean;
  readonly owner_subscribed?: boolean;
  readonly owner_quoted?: boolean;
  readonly quiet_scheduled_run?: boolean;
  readonly has_notify_user?: boolean;
  readonly has_ask_user?: boolean;
  readonly has_urgent_call?: boolean;
  readonly has_user_facing_task_review?: boolean;
  readonly waiting_on_owner?: boolean;
  readonly has_terminal_error_or_refusal?: boolean;
  readonly absorbed_owner_message?: boolean;
  readonly ask_escalate_receipt?: string;
  readonly legacy_fold_tool_names?: readonly string[];
  readonly task_plan_receipt?: string;
  readonly task_review_verdict?: string;
  readonly task_review_receipt?: string;
  readonly notice_error_text?: string;
  readonly reply_text?: string;
  readonly owner_alert?: string;
  readonly unrecovered_error?: string;
  readonly wake?: boolean;
}

const KNOWN_OWNER_TOOLS: ReadonlySet<string> = new Set<string>([
  'ask_user',
  'urgent_call',
  'notify_user',
  'ask_escalate',
  'task_review',
  'supervision_finish',
  'task_plan',
  'persona_call',
  'persona_tool_call'
]);

const INTERRUPT_MARKERS: ReadonlySet<string> = new Set<string>([
  '已中断',
  'Interrupted',
  '中断しました'
]);

const RETRY_SUFFIX: string = '（正在重试）';
const LEGACY_ESCALATE_RE: RegExp =
  /^(?:The card went one level up its custody chain, to [^\s.]+\.|[1-9]\d* card\(s\) of task [^\s,]+ went one level up, to [^\s,]+, with your reason; the owner is not asked\. Tell the main conversation how it ends with conversation_send when that matters\.)$/;
const PLAN_NEEDS_START_RE: RegExp = /^Plan\s+([^\s]+)\s+needs the user's Start\b/;
const JSON_TOKEN_RE: RegExp = /"(?:\\.|[^"\\])*"|[{}[\],:]/g;
const CUTOFF_REPLY_RE: RegExp =
  /^(?:Please run \/login|Login expired ·|OAuth token revoked ·|Login reached its time limit ·|Individual quota reached\b|Request rejected \(429\) · upstream account quota usage limit has been reached; an account becomes available again at |The '[^'\r\n]+' model is not supported when using [^\r\n]+$|You(?:'|’)ve hit your [^·\n.]{0,40}\blimit\b|this conversation was compacted natively by |request inline media budget exceeded\b)/i;
const AGY_TS_HEADER_RE: RegExp =
  /^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;
const ESCALATED_REVIEW_MARKERS: readonly string[] = [
  'The owner was asked whether to postpone it',
  'waits for the user',
  'started on the next model candidate'
];
const PROTO_KEYS: ReadonlySet<string> = new Set<string>(['__proto__', 'constructor', 'prototype']);

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value);
}

function isClippedRecord(value: unknown): boolean {
  return isPlainRecord(value) && Object.prototype.hasOwnProperty.call(value, 'zz_persona_clipped');
}

function stripTimestampHeaders(text: string): string {
  if (!text.startsWith('Created At: ')) return text;
  const match = AGY_TS_HEADER_RE.exec(text);
  return match ? text.slice(match[0].length).replace(/^Output:\r?\n/, '') : text;
}

function barePersonaToolName(rawName: unknown): string {
  if (typeof rawName !== 'string') return '';
  const trimmed = rawName.trim();
  if (!trimmed) return '';
  const single = /^mcp_(?:persona|openclaw)(?:_[0-9a-f]{8,16})?_([a-z][a-z0-9_]*)$/i.exec(trimmed);
  if (single) return single[1];
  const dbl = /^mcp__(?:plugin_)?(?:persona|openclaw)__([a-z][a-z0-9_]*)$/.exec(trimmed);
  if (dbl) return dbl[1];
  return trimmed;
}

function hasDuplicateTopLevelKey(raw: string): boolean {
  const containerStack: string[] = [];
  const keyStack: Set<string>[] = [];
  let expectKey = false;
  const re = new RegExp(JSON_TOKEN_RE.source, 'g');
  let m: RegExpExecArray | null = re.exec(raw);
  while (m !== null) {
    const tok = m[0];
    if (tok === '{') {
      containerStack.push('{');
      keyStack.push(new Set<string>());
      expectKey = true;
    } else if (tok === '[') {
      containerStack.push('[');
      expectKey = false;
    } else if (tok === '}') {
      if (containerStack.length === 0 || containerStack[containerStack.length - 1] !== '{') return true;
      containerStack.pop();
      keyStack.pop();
      expectKey = false;
    } else if (tok === ']') {
      if (containerStack.length === 0 || containerStack[containerStack.length - 1] !== '[') return true;
      containerStack.pop();
      expectKey = false;
    } else if (tok === ',') {
      expectKey = containerStack.length > 0 && containerStack[containerStack.length - 1] === '{';
    } else if (tok === ':') {
      expectKey = false;
    } else if (expectKey && containerStack.length > 0 && containerStack[containerStack.length - 1] === '{' && tok[0] === '"') {
      let key: string;
      try {
        key = JSON.parse(tok) as string;
      } catch (_) {
        return true;
      }
      const currentKeys = keyStack[keyStack.length - 1];
      if (currentKeys.has(key)) return true;
      currentKeys.add(key);
      expectKey = false;
    }
    m = re.exec(raw);
  }
  return false;
}

function parseStrictReceiptObject(rawText: string | undefined): Record<string, unknown> | undefined {
  const raw = stripTimestampHeaders(rawText || '').trim();
  if (!raw.startsWith('{') || hasDuplicateTopLevelKey(raw)) return undefined;
  try {
    const value: unknown = JSON.parse(raw);
    return isPlainRecord(value) ? value : undefined;
  } catch (_) {
    return undefined;
  }
}

export function isStrictInternalEscalateReceipt(rawText: string | undefined, isError: boolean = false): boolean {
  if (isError) return false;
  const raw = stripTimestampHeaders(rawText || '');
  const trimmed = raw.trim();
  if (!trimmed) return false;
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    const obj = parseStrictReceiptObject(rawText);
    if (!obj || obj['background'] !== true) return false;
    const keys = Object.keys(obj);
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i];
      if (k === 'background') continue;
      if (k === 'message' && typeof obj['message'] === 'string') continue;
      return false;
    }
    return true;
  }
  return LEGACY_ESCALATE_RE.test(trimmed);
}

export function isStrictInternalReviewReceipt(rawText: string | undefined, isError: boolean = false): boolean {
  if (isError) return false;
  const obj = parseStrictReceiptObject(rawText);
  if (!obj || obj['background'] !== true) return false;
  if (hasReceiptContradiction(obj)) return false;
  return true;
}

export function isEscalatedReviewReceiptText(rawText: string | undefined): boolean {
  const raw = stripTimestampHeaders(rawText || '').trim();
  if (!raw) return false;
  for (let i = 0; i < ESCALATED_REVIEW_MARKERS.length; i++) {
    if (raw.includes(ESCALATED_REVIEW_MARKERS[i])) return true;
  }
  const obj = parseStrictReceiptObject(rawText);
  return Boolean(obj && (obj['needs_user'] === true || obj['owner_action'] === true || obj['verdict'] === 'needs_user'));
}

export function isTaskPlanNeedsStartReceipt(rawText: string | undefined): boolean {
  const raw = stripTimestampHeaders(rawText || '').trim();
  if (!raw) return false;
  if (PLAN_NEEDS_START_RE.test(raw)) return true;
  const obj = parseStrictReceiptObject(rawText);
  return Boolean(obj && (obj['needs_start'] === true || obj['state'] === 'open'));
}

export function isCutOffReplyText(rawText: string | undefined): boolean {
  const s = (rawText || '').trim();
  if (!s) return false;
  return CUTOFF_REPLY_RE.test(s);
}

export function legacyToolNamesMayHideOwnerAlert(toolNames: readonly string[] | undefined): boolean {
  if (!toolNames || toolNames.length === 0) return false;
  if (toolNames.length >= 10) return true;
  for (let i = 0; i < toolNames.length; i++) {
    if (KNOWN_OWNER_TOOLS.has(barePersonaToolName(toolNames[i]))) return true;
  }
  return false;
}

/**
 * Classifies one shared fixture evidence object (`spec/fixtures/main-chat-background/cases.json`)
 * strictly fail-open: returns `''` whenever any signal is uncertain, owner-facing, or unrecognized.
 */
export function classifyMainChatDetachEvidence(ev: MainChatDetachEvidence): MainChatDetachCategory {
  if (!ev || ev.has_items !== true) return '';
  if (ev.wake === true) return '';
  if (ev.supervision_user === true || ev.supervision_level === 'user') return '';
  if (ev.owner_request_context === true || ev.owner_subscribed === true || ev.owner_quoted === true) return '';
  if (ev.has_notify_user === true || ev.has_ask_user === true || ev.has_urgent_call === true) return '';
  if (ev.has_user_facing_task_review === true || ev.waiting_on_owner === true) return '';
  if (ev.has_terminal_error_or_refusal === true || ev.absorbed_owner_message === true) return '';
  if (ev.notice_error_text && ev.notice_error_text.trim().length > 0) return '';
  if (ev.reply_text && isCutOffReplyText(ev.reply_text)) return '';
  if (ev.owner_alert && ev.owner_alert !== 'none') return '';
  if (ev.unrecovered_error && ev.unrecovered_error !== 'none') return '';
  if (!ev.owner_alert && legacyToolNamesMayHideOwnerAlert(ev.legacy_fold_tool_names)) return '';
  if (ev.ask_escalate_receipt !== undefined && !isStrictInternalEscalateReceipt(ev.ask_escalate_receipt)) return '';
  if (ev.task_plan_receipt !== undefined && isTaskPlanNeedsStartReceipt(ev.task_plan_receipt)) return '';
  if (ev.task_review_verdict === 'needs_user') return '';
  if (ev.task_review_receipt !== undefined) {
    if (isEscalatedReviewReceiptText(ev.task_review_receipt)) return '';
    if (ev.task_review_verdict === 'accepted' && !isStrictInternalReviewReceipt(ev.task_review_receipt)) return '';
  }
  const injState = ev.injected_state || '';
  if (injState === 'limit_continue' || injState === 'limit_fallback' || injState === 'wake') return '';
  if (ev.injected_kind === 'task_notice') return injState === 'done' ? 'notice' : '';
  if (ev.injected_kind === 'extension_event') return injState === 'info' ? 'extension' : '';
  const srcKind = ev.source_kind || '';
  if (srcKind === 'supervision' || (!srcKind && injState === 'supervise')) return 'supervision';
  if (srcKind === 'conversation') return 'conversation';
  if (srcKind === 'patrol') {
    return ev.source_push === 'asked' || ev.quiet_scheduled_run === true ? 'patrol' : '';
  }
  if (srcKind === 'followup') {
    const titled = Boolean(ev.source_title && ev.source_title.trim().length > 0);
    return titled && (ev.source_push === 'asked' || ev.quiet_scheduled_run === true) ? 'patrol' : '';
  }
  if (srcKind === 'scheduled_task') return 'scheduled_task';
  return '';
}

function foldHasOwnerAlert(fold: TranscriptFold | undefined): boolean {
  if (!fold) return false;
  const oa = fold['owner_alert'];
  return typeof oa === 'string' && oa.length > 0 && oa !== 'none';
}

function foldHasUnrecoveredError(fold: TranscriptFold | undefined): boolean {
  if (!fold) return false;
  const ue = fold['unrecovered_error'];
  if (typeof ue === 'string' && ue.length > 0) return ue !== 'none';
  const errs = fold['errors'];
  return typeof errs === 'number' && errs > 0;
}

function legacyFoldMayHideAlert(fold: TranscriptFold | undefined): boolean {
  if (!fold) return false;
  if (typeof fold['owner_alert'] === 'string' && fold['owner_alert'].length > 0) return false;
  const tools = fold['tools'];
  const rawNames = fold['tool_names'];
  const names: string[] = Array.isArray(rawNames)
    ? (rawNames as unknown[]).filter((n: unknown): n is string => typeof n === 'string')
    : [];
  if (typeof tools === 'number' && tools > 0 && names.length === 0) return true;
  return legacyToolNamesMayHideOwnerAlert(names);
}

function strictQuietReceiptOk(result: TranscriptItem | undefined): boolean {
  if (!result || result.is_error === true) return false;
  const obj = parseStrictReceiptObject(result.text);
  if (!obj || obj['quiet'] !== true) return false;
  if (hasReceiptContradiction(obj)) return false;
  if (Object.prototype.hasOwnProperty.call(obj, 'ok') && obj['ok'] !== true) return false;
  if (Object.prototype.hasOwnProperty.call(obj, 'status')) {
    const st = obj['status'];
    if (typeof st !== 'string' || !/^(?:ok|quiet)$/i.test(st.trim())) return false;
  }
  if (Object.prototype.hasOwnProperty.call(obj, 'state')) {
    const st = obj['state'];
    if (typeof st !== 'string' || !/^(?:ok|quiet|done|settled)$/i.test(st.trim())) return false;
  }
  return true;
}

function hasOwnerRequestMarker(text: string): boolean {
  return /<persona-owner-request\b|owner_request_context/i.test(text);
}

const CARD_ANSWER_HEADER_RE: RegExp = /^🔔 你 \d{2}-\d{2} \d{2}:\d{2} 用 ask_user 问过用户（wait: false，当时没有等回答）：$/;
const CARD_ANSWER_MARKER: string = '用户在卡片上回答了：';
const CARD_ANSWER_NEXT: string = '照用户的回答接着做，做了什么、还要用户做什么，简短告诉用户。';
const CARD_ANSWER_PARTIAL: string = '当时问了几个问题，上面没列出的用户没有答，需要的话再问（ask_user）。';
const CARD_ANSWER_FOOTER: string = '（这是 Persona 的通知，不是用户在这里发的消息。）';
const CARD_ANSWER_RETRY: ReadonlySet<string> = new Set<string>([
  "The previous turn left this card unhandled. Take action in this turn. Check whether the user's choice was already carried out before proceeding, and tell the user the result.",
  '上一个回合没有处理这张卡片。请在本回合处理。先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。',
  '前のターンでこのカードが処理されませんでした。このターンで対応してください。ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。'
]);
const CARD_ANSWER_RELAY_ID_RE: RegExp = /^segment-once:relay-[a-f0-9]{24}(?:-retry)?$/;
const CONTEXT_TAG_NAMES: readonly string[] = ['persona-context', 'jarvis-context'];
const CONTEXT_ATTR_TOKEN_RE: RegExp = /([a-zA-Z_:][a-zA-Z0-9_.:-]*)[ \t\r\n]*=[ \t\r\n]*(?:"([^"]*)"|'([^']*)')/g;

type ContextAttrKind = 'message-source' | 'other-context' | 'invalid';

interface LeadingContextBlockParse {
  readonly status: 'none' | 'invalid' | 'block';
  readonly attrKind?: ContextAttrKind;
  readonly body?: string;
  readonly nextOffset?: number;
}

function isAsciiWhitespace(ch: string): boolean {
  return ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r';
}

function trimAsciiWhitespace(raw: string): string {
  let start = 0;
  let end = raw.length;
  while (start < end && isAsciiWhitespace(raw[start])) start++;
  while (end > start && isAsciiWhitespace(raw[end - 1])) end--;
  return raw.slice(start, end);
}

function isInvisibleOrNonAsciiSeparatorCodePoint(cp: number): boolean {
  return (
    (cp >= 0x0000 && cp <= 0x0008) ||
    (cp >= 0x000b && cp <= 0x000c) ||
    (cp >= 0x000e && cp <= 0x001f) ||
    (cp >= 0x007f && cp <= 0x00a0) ||
    cp === 0x00ad ||
    cp === 0x034f ||
    (cp >= 0x0600 && cp <= 0x0605) ||
    cp === 0x061c ||
    cp === 0x06dd ||
    cp === 0x070f ||
    (cp >= 0x0890 && cp <= 0x0891) ||
    cp === 0x08e2 ||
    (cp >= 0x115f && cp <= 0x1160) ||
    cp === 0x1680 ||
    (cp >= 0x17b4 && cp <= 0x17b5) ||
    (cp >= 0x180b && cp <= 0x180f) ||
    (cp >= 0x2000 && cp <= 0x200f) ||
    (cp >= 0x2028 && cp <= 0x202f) ||
    (cp >= 0x205f && cp <= 0x206f) ||
    cp === 0x3000 ||
    cp === 0x3164 ||
    (cp >= 0xd800 && cp <= 0xdfff) ||
    (cp >= 0xfe00 && cp <= 0xfe0f) ||
    cp === 0xfeff ||
    cp === 0xffa0 ||
    (cp >= 0xfff0 && cp <= 0xfffc) ||
    cp === 0x110bd ||
    cp === 0x110cd ||
    (cp >= 0x13430 && cp <= 0x1343f) ||
    (cp >= 0x1bca0 && cp <= 0x1bca3) ||
    (cp >= 0x1d173 && cp <= 0x1d17a) ||
    (cp >= 0xe0000 && cp <= 0xe0fff)
  );
}

function matchInvisibleOrNonAsciiSeparator(raw: string, pos: number): number {
  if (pos >= raw.length) return 0;
  const cp = raw.codePointAt(pos);
  if (cp === undefined || !isInvisibleOrNonAsciiSeparatorCodePoint(cp)) return 0;
  return cp > 0xffff ? 2 : 1;
}

export function trimAllLeadingTrailingSeparators(raw: string): string {
  let start = 0;
  while (start < raw.length) {
    if (isAsciiWhitespace(raw[start])) {
      start++;
      continue;
    }
    const step = matchInvisibleOrNonAsciiSeparator(raw, start);
    if (step > 0) {
      start += step;
      continue;
    }
    break;
  }
  let end = raw.length;
  while (end > start) {
    if (isAsciiWhitespace(raw[end - 1])) {
      end--;
      continue;
    }
    let previous = end - 1;
    const last = raw.charCodeAt(previous);
    if (last >= 0xdc00 && last <= 0xdfff && previous > start) {
      const high = raw.charCodeAt(previous - 1);
      if (high >= 0xd800 && high <= 0xdbff) {
        previous--;
      }
    }
    const step = matchInvisibleOrNonAsciiSeparator(raw, previous);
    if (step > 0 && previous + step === end) {
      end = previous;
      continue;
    }
    break;
  }
  return raw.slice(start, end);
}

function classifyContextAttrs(
  attrs: string,
  allowEntityDecode: boolean = false,
  strictKind: boolean = false
): ContextAttrKind {
  const re = new RegExp(CONTEXT_ATTR_TOKEN_RE.source, 'g');
  const seenAttrNames = new Set<string>();
  let cursor = 0;
  let kindValue = '';
  for (;;) {
    while (cursor < attrs.length && isAsciiWhitespace(attrs[cursor])) cursor++;
    if (cursor >= attrs.length) break;
    re.lastIndex = cursor;
    const match = re.exec(attrs);
    if (!match || match.index !== cursor) return 'invalid';
    if (re.lastIndex < attrs.length && !isAsciiWhitespace(attrs[re.lastIndex])) return 'invalid';
    const name = match[1];
    if (seenAttrNames.has(name)) return 'invalid';
    seenAttrNames.add(name);
    const value = match[2] !== undefined ? match[2] : match[3];
    if (name === 'kind') kindValue = value;
    cursor = re.lastIndex;
  }
  if (kindValue === 'message-source') return 'message-source';
  if (strictKind && kindValue.trim() === 'message-source') return 'invalid';
  if (allowEntityDecode && decodeXmlEntitiesOnce(kindValue).trim() === 'message-source') {
    return 'invalid';
  }
  return 'other-context';
}

function isContextTagBoundary(raw: string, after: number): boolean {
  return (
    after >= raw.length ||
    isAsciiWhitespace(raw[after]) ||
    matchInvisibleOrNonAsciiSeparator(raw, after) > 0 ||
    tagNameCharStep(raw, after) === 0
  );
}

function matchContextTagNameAt(raw: string, pos: number): string {
  for (let i = 0; i < CONTEXT_TAG_NAMES.length; i++) {
    const tag = CONTEXT_TAG_NAMES[i];
    const open = '<' + tag;
    if (raw.startsWith(open, pos) && isContextTagBoundary(raw, pos + open.length)) {
      return tag;
    }
  }
  return '';
}

function startsWithClosingContextTagAt(raw: string, pos: number): boolean {
  for (let i = 0; i < CONTEXT_TAG_NAMES.length; i++) {
    const close = '</' + CONTEXT_TAG_NAMES[i];
    if (raw.startsWith(close, pos) && isContextTagBoundary(raw, pos + close.length)) {
      return true;
    }
  }
  return false;
}

function startsWithJsonBraceAfter(raw: string, pos: number): boolean {
  let i = pos;
  while (i < raw.length) {
    if (isAsciiWhitespace(raw[i])) {
      i++;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, i);
    if (sep > 0) {
      i += sep;
      continue;
    }
    break;
  }
  return i < raw.length && raw[i] === '{';
}

function parseXmlNumericEntityCodePoint(numStr: string): number {
  if (numStr.length === 0) return -1;
  let isHex = false;
  let digitsStart = 0;
  if (numStr[0] === 'x' || numStr[0] === 'X') {
    isHex = true;
    digitsStart = 1;
  }
  if (digitsStart >= numStr.length) return -1;
  let firstNonZero = digitsStart;
  while (firstNonZero < numStr.length && numStr[firstNonZero] === '0') firstNonZero++;
  const sigLen = numStr.length - firstNonZero;
  const maxSigLen = isHex ? 6 : 7;
  if (sigLen > maxSigLen) return -1;
  const digits = numStr.slice(digitsStart);
  if (isHex ? !/^[0-9a-fA-F]+$/.test(digits) : !/^[0-9]+$/.test(digits)) return -1;
  const cp = sigLen === 0 ? 0 : Number.parseInt(numStr.slice(firstNonZero), isHex ? 16 : 10);
  return Number.isFinite(cp) && cp >= 0 && cp <= 0x10ffff ? cp : -1;
}

interface NumericEntityMatch {
  readonly cp: number;
  readonly len: number;
}

function matchXmlNumericEntityAt(raw: string, pos: number): NumericEntityMatch | undefined {
  if (pos + 3 >= raw.length || raw[pos] !== '&' || raw[pos + 1] !== '#') return undefined;
  let i = pos + 2;
  let isHex = false;
  if (raw[i] === 'x' || raw[i] === 'X') {
    isHex = true;
    i++;
  }
  const digitsStart = i;
  while (i < raw.length) {
    const c = raw.charCodeAt(i);
    const isDigit = c >= 0x30 && c <= 0x39;
    const isHexAlpha = isHex && ((c >= 0x41 && c <= 0x46) || (c >= 0x61 && c <= 0x66));
    if (!isDigit && !isHexAlpha) break;
    i++;
  }
  if (i === digitsStart || i >= raw.length || raw[i] !== ';') return undefined;
  const cp = parseXmlNumericEntityCodePoint(raw.slice(pos + 2, i));
  return cp >= 0 ? { cp: cp, len: i - pos + 1 } : undefined;
}

function matchXmlCharStep(
  raw: string,
  pos: number,
  literal: string,
  targetCp: number,
  namedEntity: string,
  entityAware: boolean
): number {
  if (pos >= raw.length) return 0;
  if (entityAware) {
    if (namedEntity.length > 0 && raw.startsWith(namedEntity, pos)) return namedEntity.length;
    const ncr = matchXmlNumericEntityAt(raw, pos);
    if (ncr && ncr.cp === targetCp) return ncr.len;
  }
  return raw[pos] === literal ? 1 : 0;
}

function matchLogicalCombinatorStep(raw: string, pos: number, entityAware: boolean): number {
  const a1 = matchXmlCharStep(raw, pos, '&', 38, '&amp;', entityAware);
  if (a1 > 0) {
    const a2 = matchXmlCharStep(raw, pos + a1, '&', 38, '&amp;', entityAware);
    if (a2 > 0) return a1 + a2;
  }
  const p1 = matchXmlCharStep(raw, pos, '|', 124, '', entityAware);
  if (p1 > 0) {
    const p2 = matchXmlCharStep(raw, pos + p1, '|', 124, '', entityAware);
    if (p2 > 0) return p1 + p2;
  }
  return 0;
}

interface ComparisonOpMatch {
  readonly len: number;
  readonly isEquality: boolean;
}

function matchComparisonOpStep(raw: string, pos: number, entityAware: boolean): ComparisonOpMatch | undefined {
  const firstEq = matchXmlCharStep(raw, pos, '=', 61, '', entityAware);
  if (firstEq > 0) {
    const secondEq = matchXmlCharStep(raw, pos + firstEq, '=', 61, '', entityAware);
    if (secondEq > 0) {
      const thirdEq = matchXmlCharStep(raw, pos + firstEq + secondEq, '=', 61, '', entityAware);
      return { len: firstEq + secondEq + thirdEq, isEquality: true };
    }
    return undefined;
  }
  const bang = matchXmlCharStep(raw, pos, '!', 33, '', entityAware);
  if (bang > 0) {
    const eq1 = matchXmlCharStep(raw, pos + bang, '=', 61, '', entityAware);
    if (eq1 > 0) {
      const eq2 = matchXmlCharStep(raw, pos + bang + eq1, '=', 61, '', entityAware);
      return { len: bang + eq1 + eq2, isEquality: false };
    }
  }
  return undefined;
}

function matchXmlAsciiWhitespaceStep(raw: string, pos: number, entityAware: boolean): number {
  if (pos >= raw.length) return 0;
  if (isAsciiWhitespace(raw[pos])) return 1;
  if (!entityAware) return 0;
  const ncr = matchXmlNumericEntityAt(raw, pos);
  if (ncr && (ncr.cp === 0x20 || ncr.cp === 0x09 || ncr.cp === 0x0a || ncr.cp === 0x0d)) {
    return ncr.len;
  }
  return 0;
}

function startsWithClosingContextTagFor(raw: string, pos: number, tag: string): boolean {
  const close = '</' + tag;
  return raw.startsWith(close, pos) && isContextTagBoundary(raw, pos + close.length);
}

class ClosingContextTagIndex {
  computed: boolean = false;
  lastPersonaClose: number = -1;
  lastJarvisClose: number = -1;
  lastAnyClose: number = -1;
}

function ensureClosingContextTagIndex(raw: string, index: ClosingContextTagIndex): ClosingContextTagIndex {
  if (index.computed) return index;
  let scan = 0;
  let lastPersona = -1;
  let lastJarvis = -1;
  let lastAny = -1;
  while (scan < raw.length) {
    const lt = raw.indexOf('<', scan);
    if (lt < 0) break;
    if (startsWithClosingContextTagFor(raw, lt, 'persona-context')) {
      lastPersona = lt;
      lastAny = lt;
    } else if (startsWithClosingContextTagFor(raw, lt, 'jarvis-context')) {
      lastJarvis = lt;
      lastAny = lt;
    }
    scan = lt + 1;
  }
  index.computed = true;
  index.lastPersonaClose = lastPersona;
  index.lastJarvisClose = lastJarvis;
  index.lastAnyClose = lastAny;
  return index;
}

function hasMatchingClosingContextTagAfter(
  raw: string,
  pos: number,
  tag: string,
  closingIndex?: ClosingContextTagIndex
): boolean {
  if (closingIndex !== undefined) {
    const idx = ensureClosingContextTagIndex(raw, closingIndex);
    if (tag === 'persona-context') return idx.lastPersonaClose >= pos;
    if (tag === 'jarvis-context') return idx.lastJarvisClose >= pos;
  }
  let scan = pos;
  while (scan < raw.length) {
    const lt = raw.indexOf('<', scan);
    if (lt < 0) return false;
    if (startsWithClosingContextTagFor(raw, lt, tag)) return true;
    scan = lt + 1;
  }
  return false;
}

function hasAnyClosingContextTagAfter(
  raw: string,
  pos: number,
  closingIndex?: ClosingContextTagIndex
): boolean {
  if (closingIndex !== undefined) {
    const idx = ensureClosingContextTagIndex(raw, closingIndex);
    return idx.lastAnyClose >= pos;
  }
  let scan = pos;
  while (scan < raw.length) {
    const lt = raw.indexOf('<', scan);
    if (lt < 0) return false;
    if (startsWithClosingContextTagAt(raw, lt)) return true;
    scan = lt + 1;
  }
  return false;
}

function isBenignContainerAttrTail(slice: string, allowEntityDecode: boolean = true): boolean {
  return classifyContextAttrs(slice, allowEntityDecode, true) === 'other-context';
}

interface ContextTagCandidateScan {
  readonly forbidden: boolean;
  readonly consumeEnd?: number;
  readonly tailAttrStart?: number;
}

function scanMalformedContextTagTail(
  raw: string,
  cursor: number,
  isClose: boolean,
  tag: string,
  entityAware: boolean = false,
  allowTrailingContainerAttrs: boolean = false,
  allowEntityDecode: boolean = true,
  allowStolenQuote: boolean = true,
  closingIndex?: ClosingContextTagIndex
): ContextTagCandidateScan {
  let p = cursor;
  while (p < raw.length && isAsciiWhitespace(raw[p])) p++;
  if (p >= raw.length) {
    return allowTrailingContainerAttrs ? { forbidden: false, consumeEnd: raw.length } : { forbidden: false };
  }
  if (matchInvisibleOrNonAsciiSeparator(raw, p) > 0) return { forbidden: true };
  if (raw[p] === '>') return { forbidden: true };
  let scan = p;
  let quote = '';
  let inExemptQuote = false;
  let exemptQuoteStart = -1;
  let afterExemptQuote = false;
  let sawAttrAssign = false;
  let sawHeaderQuote = false;
  let sawLogicalCombinator = false;
  let sawCompletedComparisonClause = false;
  let awaitingComparisonRhs = false;
  let expectComparisonQuote = false;
  let expectKindEqualityQuote = false;
  let inKindEqualityQuote = false;
  let lastIdentifier = '';
  let sawExemptedComparisonQuote = false;
  let sawMessageSourceComparison = false;
  let sawBareAttrAfterExemptQuote = false;
  let sawQuotedTagClose = false;
  let sawSelfClose = false;
  let sawInvisibleOutsideQuotes = false;
  let sawCloseAngle = false;
  let closeAnglePos = -1;
  let consumedTailStart = -1;
  let consumedTailEnd = -1;
  while (scan < raw.length) {
    const ch = raw[scan];
    if (quote.length > 0) {
      const closeStep =
        quote === '"'
          ? matchXmlCharStep(raw, scan, '"', 34, '&quot;', entityAware)
          : matchXmlCharStep(raw, scan, "'", 39, '&apos;', entityAware);
      if (closeStep > 0) {
        if (inExemptQuote) {
          const exemptVal = raw.slice(exemptQuoteStart, scan);
          const trimmedRaw = exemptVal.trim();
          const trimmedDecoded = entityAware ? decodeXmlEntitiesOnce(exemptVal).trim() : trimmedRaw;
          if (
            inKindEqualityQuote &&
            (trimmedRaw === 'message-source' || trimmedDecoded === 'message-source')
          ) {
            sawMessageSourceComparison = true;
          }
          if (allowTrailingContainerAttrs) {
            if (hasForbiddenContentInAttrBearingSegment(exemptVal, allowEntityDecode, entityAware, false)) {
              return { forbidden: true };
            }
            if (
              allowStolenQuote &&
              closeStep === 1 &&
              hasForbiddenStolenQuoteAt(
                raw,
                exemptQuoteStart,
                scan,
                quote,
                allowEntityDecode,
                entityAware,
                true,
                closingIndex
              )
            ) {
              return { forbidden: true };
            }
          }
          sawCompletedComparisonClause = true;
          awaitingComparisonRhs = false;
          inKindEqualityQuote = false;
          inExemptQuote = false;
          afterExemptQuote = true;
        }
        quote = '';
        scan += closeStep;
        continue;
      }
      scan++;
      continue;
    }
    const combStep = matchLogicalCombinatorStep(raw, scan, entityAware);
    if (combStep > 0) {
      sawLogicalCombinator = true;
      sawCompletedComparisonClause = false;
      awaitingComparisonRhs = false;
      expectComparisonQuote = false;
      expectKindEqualityQuote = false;
      afterExemptQuote = false;
      lastIdentifier = '';
      scan += combStep;
      continue;
    }
    const op = matchComparisonOpStep(raw, scan, entityAware);
    if (op) {
      if (sawLogicalCombinator) {
        expectComparisonQuote = true;
        expectKindEqualityQuote = op.isEquality && lastIdentifier === 'kind';
        awaitingComparisonRhs = true;
        sawCompletedComparisonClause = false;
      }
      afterExemptQuote = false;
      lastIdentifier = '';
      scan += op.len;
      continue;
    }
    const dquoteStep = matchXmlCharStep(raw, scan, '"', 34, '&quot;', entityAware);
    const squoteStep = dquoteStep === 0 ? matchXmlCharStep(raw, scan, "'", 39, '&apos;', entityAware) : 0;
    const quoteStep = dquoteStep > 0 ? dquoteStep : squoteStep;
    if (quoteStep > 0) {
      const matchedQuote = dquoteStep > 0 ? '"' : "'";
      if (expectComparisonQuote) {
        inKindEqualityQuote = expectKindEqualityQuote;
        expectComparisonQuote = false;
        expectKindEqualityQuote = false;
        inExemptQuote = true;
        sawExemptedComparisonQuote = true;
        exemptQuoteStart = scan + quoteStep;
      } else {
        sawHeaderQuote = true;
      }
      afterExemptQuote = false;
      lastIdentifier = '';
      quote = matchedQuote;
      scan += quoteStep;
      continue;
    }
    if (ch === '<') break;
    if (ch === '>') {
      if (afterExemptQuote) sawQuotedTagClose = true;
      sawCloseAngle = true;
      closeAnglePos = scan;
      break;
    }
    if (!isClose && ch === '/') {
      let slashNext = scan + 1;
      while (slashNext < raw.length) {
        if (isAsciiWhitespace(raw[slashNext])) {
          slashNext++;
          continue;
        }
        const slashSep = matchInvisibleOrNonAsciiSeparator(raw, slashNext);
        if (slashSep > 0) {
          sawInvisibleOutsideQuotes = true;
          slashNext += slashSep;
          continue;
        }
        break;
      }
      if (slashNext < raw.length && raw[slashNext] === '>') {
        sawSelfClose = true;
        sawCloseAngle = true;
        closeAnglePos = slashNext;
        break;
      }
    }
    const wsStep = matchXmlAsciiWhitespaceStep(raw, scan, entityAware);
    if (wsStep > 0) {
      scan += wsStep;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, scan);
    if (sep > 0) {
      sawInvisibleOutsideQuotes = true;
      expectComparisonQuote = false;
      expectKindEqualityQuote = false;
      afterExemptQuote = false;
      lastIdentifier = '';
      scan += sep;
      continue;
    }
    const startStep = tagNameStartStep(raw, scan);
    if (startStep > 0) {
      let nameEnd = scan + startStep;
      let step = tagNameCharStep(raw, nameEnd);
      while (step > 0) {
        nameEnd += step;
        step = tagNameCharStep(raw, nameEnd);
      }
      let afterName = nameEnd;
      while (afterName < raw.length) {
        const afterWsStep = matchXmlAsciiWhitespaceStep(raw, afterName, entityAware);
        if (afterWsStep > 0) {
          afterName += afterWsStep;
          continue;
        }
        const afterSep = matchInvisibleOrNonAsciiSeparator(raw, afterName);
        if (afterSep > 0) {
          sawInvisibleOutsideQuotes = true;
          afterName += afterSep;
          continue;
        }
        break;
      }
      const eqStep = matchXmlCharStep(raw, afterName, '=', 61, '', entityAware);
      if (eqStep > 0 && matchXmlCharStep(raw, afterName + eqStep, '=', 61, '', entityAware) === 0) {
        if (
          allowTrailingContainerAttrs &&
          sawLogicalCombinator &&
          sawCompletedComparisonClause &&
          !awaitingComparisonRhs
        ) {
          const attrTailEnd = findTagTailEndQuoteAware(raw, scan);
          const attrSlice = raw.slice(scan, attrTailEnd);
          if (
            (attrTailEnd >= raw.length || raw[attrTailEnd] !== '>') &&
            isBenignContainerAttrTail(attrSlice, allowEntityDecode)
          ) {
            if (containsMessageSourceOrInvalidContextTagInAttrs(attrSlice, allowEntityDecode)) {
              return { forbidden: true };
            }
            consumedTailStart = scan;
            consumedTailEnd = attrTailEnd;
            break;
          }
        }
        if (afterExemptQuote) sawBareAttrAfterExemptQuote = true;
        sawAttrAssign = true;
        expectComparisonQuote = false;
        expectKindEqualityQuote = false;
        afterExemptQuote = false;
        lastIdentifier = '';
        scan = afterName + eqStep;
        continue;
      }
      if (afterExemptQuote) sawBareAttrAfterExemptQuote = true;
      if (sawLogicalCombinator) {
        sawCompletedComparisonClause = true;
        awaitingComparisonRhs = false;
      }
      lastIdentifier = raw.slice(scan, nameEnd);
      expectComparisonQuote = false;
      expectKindEqualityQuote = false;
      afterExemptQuote = false;
      scan = nameEnd;
      continue;
    }
    if (sawLogicalCombinator && ((ch >= '0' && ch <= '9') || ch === ')')) {
      sawCompletedComparisonClause = true;
      awaitingComparisonRhs = false;
    }
    expectComparisonQuote = false;
    expectKindEqualityQuote = false;
    afterExemptQuote = false;
    lastIdentifier = '';
    scan++;
  }
  if (inExemptQuote || sawAttrAssign || sawHeaderQuote || sawSelfClose || sawQuotedTagClose) {
    return { forbidden: true };
  }
  if (
    sawCloseAngle &&
    (isClose ||
      sawInvisibleOutsideQuotes ||
      startsWithJsonBraceAfter(raw, closeAnglePos + 1) ||
      (sawMessageSourceComparison && sawBareAttrAfterExemptQuote) ||
      (sawExemptedComparisonQuote &&
        (hasMatchingClosingContextTagAfter(raw, closeAnglePos + 1, tag, closingIndex) ||
          ((sawMessageSourceComparison || sawBareAttrAfterExemptQuote) &&
            hasAnyClosingContextTagAfter(raw, closeAnglePos + 1, closingIndex)))))
  ) {
    return { forbidden: true };
  }
  if (allowTrailingContainerAttrs) {
    if (consumedTailEnd >= 0) {
      return { forbidden: false, consumeEnd: consumedTailEnd, tailAttrStart: consumedTailStart };
    }
    if (sawCloseAngle) return { forbidden: false, consumeEnd: closeAnglePos + 1 };
    return { forbidden: false, consumeEnd: scan };
  }
  return { forbidden: false };
}

function scanInvisibleContextTagCandidateAt(
  raw: string,
  pos: number,
  atLeadingPos: boolean = false,
  entityAware: boolean = false,
  allowTrailingContainerAttrs: boolean = false,
  allowEntityDecode: boolean = true,
  allowStolenQuote: boolean = true,
  closingIndex?: ClosingContextTagIndex
): ContextTagCandidateScan {
  if (pos >= raw.length || raw[pos] !== '<') return { forbidden: false };
  let i = pos + 1;
  let sawInvisible = false;
  let sawOpeningWhitespace = false;
  let isClose = false;
  while (i < raw.length) {
    if (isAsciiWhitespace(raw[i])) {
      sawOpeningWhitespace = true;
      i++;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, i);
    if (sep > 0) {
      sawInvisible = true;
      i += sep;
      continue;
    }
    break;
  }
  if (i < raw.length && raw[i] === '/') {
    isClose = true;
    i++;
    while (i < raw.length) {
      if (isAsciiWhitespace(raw[i])) {
        sawOpeningWhitespace = true;
        i++;
        continue;
      }
      const sep = matchInvisibleOrNonAsciiSeparator(raw, i);
      if (sep > 0) {
        sawInvisible = true;
        i += sep;
        continue;
      }
      break;
    }
  }
  let bestConsumeEnd: number | undefined = undefined;
  let bestTailAttrStart: number | undefined = undefined;
  for (let t = 0; t < CONTEXT_TAG_NAMES.length; t++) {
    const tag = CONTEXT_TAG_NAMES[t];
    let cursor = i;
    let matchedChars = 0;
    let invisible = sawInvisible;
    while (cursor < raw.length && matchedChars < tag.length) {
      const sep = matchInvisibleOrNonAsciiSeparator(raw, cursor);
      if (sep > 0) {
        invisible = true;
        cursor += sep;
        continue;
      }
      if (raw[cursor] !== tag[matchedChars]) break;
      cursor++;
      matchedChars++;
    }
    if (matchedChars === tag.length && isContextTagBoundary(raw, cursor)) {
      if (invisible || (sawOpeningWhitespace && atLeadingPos)) {
        return { forbidden: true };
      }
      if (sawOpeningWhitespace) {
        const tailScan = scanMalformedContextTagTail(
          raw,
          cursor,
          isClose,
          tag,
          entityAware,
          allowTrailingContainerAttrs,
          allowEntityDecode,
          allowStolenQuote,
          closingIndex
        );
        if (tailScan.forbidden) return { forbidden: true };
        if (
          tailScan.consumeEnd !== undefined &&
          (bestConsumeEnd === undefined || tailScan.consumeEnd > bestConsumeEnd)
        ) {
          bestConsumeEnd = tailScan.consumeEnd;
          bestTailAttrStart = tailScan.tailAttrStart;
        }
      }
    }
  }
  return bestConsumeEnd !== undefined
    ? { forbidden: false, consumeEnd: bestConsumeEnd, tailAttrStart: bestTailAttrStart }
    : { forbidden: false };
}

function hasInvisibleContextTagCandidateAt(
  raw: string,
  pos: number,
  atLeadingPos: boolean = false,
  entityAware: boolean = false,
  allowTrailingContainerAttrs: boolean = false,
  closingIndex?: ClosingContextTagIndex
): boolean {
  return scanInvisibleContextTagCandidateAt(
    raw,
    pos,
    atLeadingPos,
    entityAware,
    allowTrailingContainerAttrs,
    true,
    true,
    closingIndex
  ).forbidden;
}

function findClosingAngleQuoteAware(raw: string, start: number): number {
  let quote = '';
  for (let i = start; i < raw.length; i++) {
    const ch = raw[i];
    if (quote.length > 0) {
      if (ch === quote) quote = '';
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '<') {
      return -1;
    } else if (ch === '>') {
      return i;
    }
  }
  return -1;
}

function matchClosingContextTagEnd(raw: string, pos: number, tag: string): number {
  const close = '</' + tag;
  if (!raw.startsWith(close, pos)) return -1;
  let i = pos + close.length;
  while (i < raw.length && isAsciiWhitespace(raw[i])) i++;
  return i < raw.length && raw[i] === '>' ? i + 1 : -1;
}

type OtherOpeningTagStatus = 'none' | 'invalid' | 'forbidden-attr' | 'tag';

interface ClosingContextTagMatch {
  readonly tag: string;
  readonly end: number;
}

interface OtherOpeningTagParse {
  readonly status: OtherOpeningTagStatus;
  readonly end?: number;
}

function matchAnyClosingContextTag(raw: string, pos: number): ClosingContextTagMatch | undefined {
  for (let i = 0; i < CONTEXT_TAG_NAMES.length; i++) {
    const tag = CONTEXT_TAG_NAMES[i];
    const end = matchClosingContextTagEnd(raw, pos, tag);
    if (end >= 0) return { tag: tag, end: end };
  }
  return undefined;
}

function isTagNameStartCodePoint(cp: number): boolean {
  if (isInvisibleOrNonAsciiSeparatorCodePoint(cp)) return false;
  if ((cp >= 0x61 && cp <= 0x7a) || (cp >= 0x41 && cp <= 0x5a) || cp === 0x5f || cp === 0x3a) {
    return true;
  }
  return (
    (cp >= 0x00c0 && cp <= 0x00d6) ||
    (cp >= 0x00d8 && cp <= 0x00f6) ||
    (cp >= 0x00f8 && cp <= 0x02ff) ||
    (cp >= 0x0370 && cp <= 0x037d) ||
    (cp >= 0x037f && cp <= 0x1fff) ||
    (cp >= 0x2070 && cp <= 0x218f) ||
    (cp >= 0x2c00 && cp <= 0x2fef) ||
    (cp >= 0x3041 && cp <= 0xd7ff) ||
    (cp >= 0xf900 && cp <= 0xfdcf) ||
    (cp >= 0xfdf0 && cp <= 0xfffd)
  );
}

function isTagNameCharCodePoint(cp: number): boolean {
  if (isInvisibleOrNonAsciiSeparatorCodePoint(cp)) return false;
  if (isTagNameStartCodePoint(cp)) return true;
  return (
    (cp >= 0x30 && cp <= 0x39) ||
    cp === 0x2d ||
    cp === 0x2e ||
    cp === 0x00b7 ||
    (cp >= 0x0300 && cp <= 0x036f)
  );
}

function tagNameStartStep(raw: string, pos: number): number {
  if (pos >= raw.length) return 0;
  const cp = raw.codePointAt(pos);
  if (cp === undefined || !isTagNameStartCodePoint(cp)) return 0;
  return cp > 0xffff ? 2 : 1;
}

function tagNameCharStep(raw: string, pos: number): number {
  if (pos >= raw.length) return 0;
  const cp = raw.codePointAt(pos);
  if (cp === undefined || !isTagNameCharCodePoint(cp)) return 0;
  return cp > 0xffff ? 2 : 1;
}

function findTagTailEndQuoteAware(raw: string, start: number): number {
  let quote = '';
  for (let i = start; i < raw.length; i++) {
    const ch = raw[i];
    if (quote.length > 0) {
      if (ch === quote) quote = '';
      continue;
    }
    if (ch === '"' || ch === "'") {
      quote = ch;
    } else if (ch === '<' || ch === '>') {
      return i;
    }
  }
  return raw.length;
}

function parseOtherOpeningTag(
  raw: string,
  pos: number,
  allowEntityDecode: boolean = true,
  entityAwareRaw: boolean = false
): OtherOpeningTagParse {
  const startStep = tagNameStartStep(raw, pos + 1);
  if (pos + 1 >= raw.length || raw[pos] !== '<' || startStep === 0) {
    return { status: 'none' };
  }
  let nameEnd = pos + 1 + startStep;
  let step = tagNameCharStep(raw, nameEnd);
  while (step > 0) {
    nameEnd += step;
    step = tagNameCharStep(raw, nameEnd);
  }
  if (nameEnd >= raw.length) return { status: 'invalid' };
  const delim = raw[nameEnd];
  const validDelim =
    (delim === '>' || delim === '/' || isAsciiWhitespace(delim)) &&
    !(delim === '/' && (nameEnd + 1 >= raw.length || raw[nameEnd + 1] !== '>'));
  const openEnd = validDelim ? findClosingAngleQuoteAware(raw, nameEnd) : -1;
  if (validDelim && openEnd >= 0) {
    let attrs = raw.slice(nameEnd, openEnd);
    if (attrs.endsWith('/')) {
      attrs = attrs.slice(0, -1);
    }
    if (classifyContextAttrs(attrs) !== 'invalid') {
      if (containsMessageSourceOrInvalidContextTagInAttrs(attrs, allowEntityDecode)) {
        return { status: 'forbidden-attr' };
      }
      return { status: 'tag', end: openEnd + 1 };
    }
    let invalidSeg = raw.slice(pos + 1, openEnd);
    if (invalidSeg.endsWith('/')) {
      invalidSeg = invalidSeg.slice(0, -1);
    }
    if (hasForbiddenContentInAttrBearingSegment(invalidSeg, allowEntityDecode, entityAwareRaw)) {
      return { status: 'forbidden-attr' };
    }
    return { status: 'invalid', end: openEnd + 1 };
  }
  const tailEnd = findTagTailEndQuoteAware(raw, nameEnd);
  if (hasForbiddenContentInAttrBearingSegment(raw.slice(pos + 1, tailEnd), allowEntityDecode, entityAwareRaw)) {
    return { status: 'forbidden-attr' };
  }
  const end = tailEnd < raw.length && raw[tailEnd] === '>' ? tailEnd + 1 : tailEnd;
  return { status: 'invalid', end: end };
}

function isPlainLessThanProse(raw: string, pos: number): boolean {
  const nextPos = pos + 1;
  if (nextPos >= raw.length) return true;
  const ch = raw[nextPos];
  let plausible = false;
  if (isAsciiWhitespace(ch)) {
    let wsEnd = nextPos;
    while (wsEnd < raw.length && isAsciiWhitespace(raw[wsEnd])) wsEnd++;
    if (matchInvisibleOrNonAsciiSeparator(raw, wsEnd) > 0) return false;
    plausible = true;
  } else if (ch === '=' || ch === '<' || ch === '>') {
    let wsEnd = nextPos + 1;
    while (wsEnd < raw.length && isAsciiWhitespace(raw[wsEnd])) wsEnd++;
    if (matchInvisibleOrNonAsciiSeparator(raw, wsEnd) > 0) return false;
    plausible = true;
  } else if (ch >= '0' && ch <= '9') {
    let i = nextPos + 1;
    while (i < raw.length && ((raw[i] >= '0' && raw[i] <= '9') || raw[i] === '.')) i++;
    if (i >= raw.length) {
      plausible = true;
    } else {
      const after = raw[i];
      if (isAsciiWhitespace(after)) {
        let wsEnd = i;
        while (wsEnd < raw.length && isAsciiWhitespace(raw[wsEnd])) wsEnd++;
        if (matchInvisibleOrNonAsciiSeparator(raw, wsEnd) > 0) return false;
        plausible = true;
      } else {
        plausible = '),;]}&|=!+-*/'.includes(after);
      }
    }
  }
  if (!plausible) return false;
  const nextLt = raw.indexOf('<', nextPos);
  const segment = raw.slice(nextPos, nextLt >= 0 ? nextLt : raw.length);
  if (segment.includes('"') || segment.includes("'") || segment.includes('/>')) return false;
  if (/(?:^|\s)[a-zA-Z_:][a-zA-Z0-9_.:-]*\s*=(?!=)/.test(segment)) return false;
  return true;
}

function hasAnyContextTagToken(raw: string, offset: number): boolean {
  const closingIndex = new ClosingContextTagIndex();
  let scan = offset;
  while (scan < raw.length) {
    const lt = raw.indexOf('<', scan);
    if (lt < 0) return false;
    if (
      matchContextTagNameAt(raw, lt) ||
      startsWithClosingContextTagAt(raw, lt) ||
      hasInvisibleContextTagCandidateAt(raw, lt, false, false, false, closingIndex)
    ) {
      return true;
    }
    scan = lt + 1;
  }
  return false;
}

interface MarkupAtLtScan {
  readonly forbidden: boolean;
  readonly consumeEnd: number;
  readonly protectedStart?: number;
}

function scanMarkupAtLt(
  text: string,
  lt: number,
  allowEntityDecode: boolean,
  entityAwareRaw: boolean,
  allowTrailingContainerAttrs: boolean = false,
  allowStolenQuote: boolean = true,
  closingIndex?: ClosingContextTagIndex
): MarkupAtLtScan {
  const cand = scanInvisibleContextTagCandidateAt(
    text,
    lt,
    false,
    entityAwareRaw,
    allowTrailingContainerAttrs,
    allowEntityDecode,
    allowStolenQuote,
    closingIndex
  );
  if (cand.forbidden) return { forbidden: true, consumeEnd: 0 };
  if (cand.consumeEnd !== undefined && cand.consumeEnd > lt) {
    return cand.tailAttrStart !== undefined
      ? { forbidden: false, consumeEnd: cand.consumeEnd, protectedStart: cand.tailAttrStart }
      : { forbidden: false, consumeEnd: cand.consumeEnd };
  }
  const openTag = matchContextTagNameAt(text, lt);
  if (openTag) {
    const attrStart = lt + 1 + openTag.length;
    const openEnd = findClosingAngleQuoteAware(text, attrStart);
    if (openEnd < 0) return { forbidden: true, consumeEnd: 0 };
    const innerAttrs = text.slice(attrStart, openEnd);
    if (classifyContextAttrs(innerAttrs, allowEntityDecode, true) !== 'other-context') {
      return { forbidden: true, consumeEnd: 0 };
    }
    if (containsMessageSourceOrInvalidContextTagInAttrs(innerAttrs, allowEntityDecode)) {
      return { forbidden: true, consumeEnd: 0 };
    }
    return { forbidden: false, consumeEnd: openEnd + 1, protectedStart: lt };
  }
  if (text.startsWith('<?', lt)) {
    const piEnd = text.indexOf('?>', lt + 2);
    const segmentEnd = piEnd >= 0 ? piEnd : findTagTailEndQuoteAware(text, lt + 2);
    const piBody = text.slice(lt + 2, segmentEnd);
    if (hasForbiddenContentInAttrBearingSegment(piBody, allowEntityDecode, entityAwareRaw, true)) {
      return { forbidden: true, consumeEnd: 0 };
    }
    const end = piEnd >= 0
      ? piEnd + 2
      : (segmentEnd < text.length && text[segmentEnd] === '>' ? segmentEnd + 1 : segmentEnd);
    return { forbidden: false, consumeEnd: end };
  }
  if (text.startsWith('</', lt)) {
    const closeTailEnd = findTagTailEndQuoteAware(text, lt + 2);
    const closeBody = text.slice(lt + 2, closeTailEnd);
    if (hasForbiddenContentInAttrBearingSegment(closeBody, allowEntityDecode, entityAwareRaw)) {
      return { forbidden: true, consumeEnd: 0 };
    }
    const end = closeTailEnd < text.length && text[closeTailEnd] === '>' ? closeTailEnd + 1 : closeTailEnd;
    return { forbidden: false, consumeEnd: end };
  }
  const otherTag = parseOtherOpeningTag(text, lt, allowEntityDecode, entityAwareRaw);
  if (otherTag.status === 'forbidden-attr') return { forbidden: true, consumeEnd: 0 };
  if (otherTag.status === 'tag' && otherTag.end !== undefined) {
    return { forbidden: false, consumeEnd: otherTag.end, protectedStart: lt };
  }
  if (otherTag.status === 'invalid' && otherTag.end !== undefined) {
    return { forbidden: false, consumeEnd: otherTag.end };
  }
  return { forbidden: false, consumeEnd: 0 };
}

function containsMessageSourceOrInvalidContextTag(
  text: string,
  allowEntityDecode: boolean = true,
  entityAwareRaw: boolean = false
): boolean {
  const closingIndex = new ClosingContextTagIndex();
  let scan = 0;
  while (scan < text.length) {
    const lt = text.indexOf('<', scan);
    if (lt < 0) return false;
    const scanRes = scanMarkupAtLt(text, lt, allowEntityDecode, entityAwareRaw, false, true, closingIndex);
    if (scanRes.forbidden) return true;
    scan = scanRes.consumeEnd > lt ? scanRes.consumeEnd : lt + 1;
  }
  return false;
}

const XML_ENTITY_RE: RegExp = /&(?:lt|gt|quot|apos|amp|#([0-9]+)|#[xX]([0-9a-fA-F]+));/g;

function decodeXmlEntitiesOnce(raw: string): string {
  if (!raw.includes('&')) return raw;
  return raw.replace(XML_ENTITY_RE, (match: string, dec?: string, hex?: string): string => {
    if (dec !== undefined) {
      const cp = parseXmlNumericEntityCodePoint(dec);
      return cp >= 0 ? String.fromCodePoint(cp) : match;
    }
    if (hex !== undefined) {
      const cp = parseXmlNumericEntityCodePoint('x' + hex);
      return cp >= 0 ? String.fromCodePoint(cp) : match;
    }
    if (match === '&lt;') return '<';
    if (match === '&gt;') return '>';
    if (match === '&quot;') return '"';
    if (match === '&apos;') return "'";
    if (match === '&amp;') return '&';
    return match;
  });
}

function inspectAttributeValueForForbiddenTag(value: string, allowEntityDecode: boolean): boolean {
  if (containsMessageSourceOrInvalidContextTag(value, false, allowEntityDecode)) return true;
  if (allowEntityDecode) {
    const decoded = decodeXmlEntitiesOnce(value);
    if (decoded !== value && containsMessageSourceOrInvalidContextTag(decoded, false, false)) return true;
  }
  return false;
}

interface RecoveryAttrScan {
  readonly matched: boolean;
  readonly name?: string;
  readonly value?: string;
  readonly nextPos: number;
}

function stepBackCodePointStart(raw: string, floor: number, endPos: number): number {
  let prev = endPos - 1;
  if (prev > floor) {
    const low = raw.charCodeAt(prev);
    if (low >= 0xdc00 && low <= 0xdfff) {
      const high = raw.charCodeAt(prev - 1);
      if (high >= 0xd800 && high <= 0xdbff) {
        prev--;
      }
    }
  }
  return prev;
}

function findTrailingAttrStartBeforeQuote(raw: string, start: number, closeQ: number): number {
  let i = closeQ;
  while (i > start) {
    const prev = stepBackCodePointStart(raw, start, i);
    if (isAsciiWhitespace(raw[prev]) && prev + 1 === i) {
      i = prev;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, prev);
    if (sep > 0 && prev + sep === i) {
      i = prev;
      continue;
    }
    break;
  }
  if (i <= start || raw[i - 1] !== '=') return -1;
  i--;
  while (i > start) {
    const prev = stepBackCodePointStart(raw, start, i);
    if (isAsciiWhitespace(raw[prev]) && prev + 1 === i) {
      i = prev;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, prev);
    if (sep > 0 && prev + sep === i) {
      i = prev;
      continue;
    }
    break;
  }
  const nameEnd = i;
  while (i > start) {
    const prev = stepBackCodePointStart(raw, start, i);
    const step = tagNameCharStep(raw, prev);
    if (step > 0 && prev + step === i) {
      i = prev;
      continue;
    }
    break;
  }
  while (i < nameEnd && tagNameStartStep(raw, i) === 0) {
    const cp = raw.codePointAt(i);
    i += cp !== undefined && cp > 0xffff ? 2 : 1;
  }
  return i < nameEnd ? i : -1;
}

function scanRecoveryAttrAt(raw: string, pos: number): RecoveryAttrScan {
  const startStep = tagNameStartStep(raw, pos);
  if (startStep === 0) return { matched: false, nextPos: pos };
  let i = pos + startStep;
  let step = tagNameCharStep(raw, i);
  while (step > 0) {
    i += step;
    step = tagNameCharStep(raw, i);
  }
  const nameEnd = i;
  while (i < raw.length) {
    if (isAsciiWhitespace(raw[i])) {
      i++;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, i);
    if (sep > 0) {
      i += sep;
      continue;
    }
    break;
  }
  if (i >= raw.length || raw[i] !== '=') return { matched: false, nextPos: nameEnd };
  i++;
  while (i < raw.length) {
    if (isAsciiWhitespace(raw[i])) {
      i++;
      continue;
    }
    const sep = matchInvisibleOrNonAsciiSeparator(raw, i);
    if (sep > 0) {
      i += sep;
      continue;
    }
    break;
  }
  if (i >= raw.length) return { matched: false, nextPos: nameEnd };
  const q = raw[i];
  if (q !== '"' && q !== "'") return { matched: false, nextPos: nameEnd };
  const valStart = i + 1;
  const valEnd = raw.indexOf(q, valStart);
  if (valEnd < 0) return { matched: false, nextPos: nameEnd };
  return {
    matched: true,
    name: raw.slice(pos, nameEnd),
    value: raw.slice(valStart, valEnd),
    nextPos: valEnd + 1
  };
}

function hasForbiddenStolenAttrSpan(
  segment: string,
  fromPos: number,
  targetIdx: number,
  targetQuote: string,
  allowEntityDecode: boolean,
  entityAwareRaw: boolean,
  allowTrailingContainerAttrs: boolean,
  closingIndex?: ClosingContextTagIndex
): boolean {
  const otherQuote = targetQuote === '"' ? "'" : '"';
  let p = fromPos;
  let uninspectedStart = fromPos;
  while (p < targetIdx) {
    if (segment[p] === '<') {
      const scanRes = scanMarkupAtLt(
        segment,
        p,
        allowEntityDecode,
        entityAwareRaw,
        allowTrailingContainerAttrs,
        false,
        closingIndex
      );
      if (scanRes.forbidden) return true;
      if (scanRes.protectedStart !== undefined && scanRes.protectedStart <= targetIdx) {
        if (
          scanRes.protectedStart > uninspectedStart &&
          inspectAttributeValueForForbiddenTag(
            segment.slice(uninspectedStart, scanRes.protectedStart),
            allowEntityDecode
          )
        ) {
          return true;
        }
        if (scanRes.consumeEnd > targetIdx) {
          return false;
        }
        p = scanRes.consumeEnd > p ? scanRes.consumeEnd : p + 1;
        uninspectedStart = p;
        continue;
      }
      p = scanRes.consumeEnd > p && scanRes.consumeEnd <= targetIdx ? scanRes.consumeEnd : p + 1;
      continue;
    }
    const op = matchComparisonOpStep(segment, p, entityAwareRaw);
    if (op) {
      let qPos = p + op.len;
      while (qPos < targetIdx) {
        const wsStep = matchXmlAsciiWhitespaceStep(segment, qPos, entityAwareRaw);
        if (wsStep > 0) {
          qPos += wsStep;
          continue;
        }
        break;
      }
      if (qPos < targetIdx && segment[qPos] === otherQuote) {
        const endQ = segment.indexOf(otherQuote, qPos + 1);
        if (endQ > targetIdx) {
          const opVal = segment.slice(qPos + 1, endQ);
          if (inspectAttributeValueForForbiddenTag(opVal, allowEntityDecode)) {
            return true;
          }
          if (
            qPos > uninspectedStart &&
            inspectAttributeValueForForbiddenTag(
              segment.slice(uninspectedStart, qPos),
              allowEntityDecode
            )
          ) {
            return true;
          }
          return false;
        }
        if (endQ >= 0) {
          p = endQ + 1;
          continue;
        }
      }
      p += op.len;
      continue;
    }
    const attr = scanRecoveryAttrAt(segment, p);
    if (attr.matched) {
      const valEnd = attr.nextPos - 1;
      if (segment[valEnd] === otherQuote && valEnd > targetIdx) {
        if (attr.value !== undefined && inspectAttributeValueForForbiddenTag(attr.value, allowEntityDecode)) {
          return true;
        }
        if (
          p > uninspectedStart &&
          inspectAttributeValueForForbiddenTag(
            segment.slice(uninspectedStart, p),
            allowEntityDecode
          )
        ) {
          return true;
        }
        return false;
      }
      p = attr.nextPos;
      continue;
    }
    if (attr.nextPos > p) {
      p = attr.nextPos;
      continue;
    }
    const cp = segment.codePointAt(p);
    p += cp !== undefined && cp > 0xffff ? 2 : 1;
  }
  if (
    uninspectedStart < targetIdx &&
    inspectAttributeValueForForbiddenTag(segment.slice(uninspectedStart, targetIdx), allowEntityDecode)
  ) {
    return true;
  }
  return false;
}

function hasForbiddenStolenQuoteAt(
  segment: string,
  operandStart: number,
  closeQ: number,
  quote: string,
  allowEntityDecode: boolean,
  entityAwareRaw: boolean,
  allowTrailingContainerAttrs: boolean,
  closingIndex?: ClosingContextTagIndex
): boolean {
  const stolenStart = findTrailingAttrStartBeforeQuote(segment, operandStart, closeQ);
  if (stolenStart < 0) return false;
  const stolenAttr = scanRecoveryAttrAt(segment, stolenStart);
  if (!stolenAttr.matched || stolenAttr.value === undefined) return false;
  return hasForbiddenStolenAttrSpan(
    segment,
    closeQ + 1,
    stolenAttr.nextPos - 1,
    quote,
    allowEntityDecode,
    entityAwareRaw,
    allowTrailingContainerAttrs,
    closingIndex
  );
}

function hasForbiddenContentInAttrBearingSegment(
  segment: string,
  allowEntityDecode: boolean,
  entityAwareRaw: boolean,
  allowTrailingContainerAttrs: boolean = false
): boolean {
  const closingIndex = new ClosingContextTagIndex();
  let pos = 0;
  while (pos < segment.length) {
    if (segment[pos] === '<') {
      const scanRes = scanMarkupAtLt(
        segment,
        pos,
        allowEntityDecode,
        entityAwareRaw,
        allowTrailingContainerAttrs,
        true,
        closingIndex
      );
      if (scanRes.forbidden) return true;
      pos = scanRes.consumeEnd > pos ? scanRes.consumeEnd : pos + 1;
      continue;
    }
    const op = matchComparisonOpStep(segment, pos, entityAwareRaw);
    if (op) {
      let qPos = pos + op.len;
      while (qPos < segment.length) {
        const wsStep = matchXmlAsciiWhitespaceStep(segment, qPos, entityAwareRaw);
        if (wsStep > 0) {
          qPos += wsStep;
          continue;
        }
        break;
      }
      if (qPos < segment.length && (segment[qPos] === '"' || segment[qPos] === "'")) {
        const q = segment[qPos];
        const closeQ = segment.indexOf(q, qPos + 1);
        if (closeQ >= 0) {
          const operand = segment.slice(qPos + 1, closeQ);
          if (hasForbiddenContentInAttrBearingSegment(operand, allowEntityDecode, entityAwareRaw, false)) {
            return true;
          }
          if (
            hasForbiddenStolenQuoteAt(
              segment,
              qPos + 1,
              closeQ,
              q,
              allowEntityDecode,
              entityAwareRaw,
              allowTrailingContainerAttrs,
              closingIndex
            )
          ) {
            return true;
          }
          pos = closeQ + 1;
          continue;
        }
      }
      pos += op.len;
      continue;
    }
    const attrScan = scanRecoveryAttrAt(segment, pos);
    if (attrScan.matched && attrScan.value !== undefined) {
      if (inspectAttributeValueForForbiddenTag(attrScan.value, allowEntityDecode)) return true;
      pos = attrScan.nextPos;
      continue;
    }
    if (attrScan.nextPos > pos) {
      pos = attrScan.nextPos;
      continue;
    }
    const cp = segment.codePointAt(pos);
    pos += cp !== undefined && cp > 0xffff ? 2 : 1;
  }
  return false;
}

function containsMessageSourceOrInvalidContextTagInAttrs(attrs: string, allowEntityDecode: boolean = true): boolean {
  const re = new RegExp(CONTEXT_ATTR_TOKEN_RE.source, 'g');
  let cursor = 0;
  for (;;) {
    while (cursor < attrs.length && isAsciiWhitespace(attrs[cursor])) cursor++;
    if (cursor >= attrs.length) break;
    re.lastIndex = cursor;
    const match = re.exec(attrs);
    if (!match || match.index !== cursor) return true;
    const value = match[2] !== undefined ? match[2] : match[3];
    if (inspectAttributeValueForForbiddenTag(value, allowEntityDecode)) return true;
    cursor = re.lastIndex;
  }
  return false;
}

function containsMessageSourceOrInvalidContextTagInJsonBody(rawBody: string): boolean {
  const body = trimAsciiWhitespace(rawBody);
  if (!body.startsWith('{') || !body.endsWith('}')) {
    return containsMessageSourceOrInvalidContextTag(rawBody);
  }
  try {
    const parsed: unknown = JSON.parse(body);
    if (!isPlainRecord(parsed)) return containsMessageSourceOrInvalidContextTag(rawBody);
  } catch (_) {
    return containsMessageSourceOrInvalidContextTag(rawBody);
  }
  const re = new RegExp(JSON_TOKEN_RE.source, 'g');
  let match: RegExpExecArray | null = re.exec(body);
  while (match !== null) {
    const token = match[0];
    if (token.startsWith('"')) {
      try {
        const decoded: unknown = JSON.parse(token);
        if (typeof decoded === 'string' && containsMessageSourceOrInvalidContextTag(decoded)) {
          return true;
        }
      } catch (_) {
        return true;
      }
    }
    match = re.exec(body);
  }
  return false;
}

function parseMessageSourceBody(rawBody: string): LeadingMessageSourceResult {
  try {
    const body = trimAsciiWhitespace(rawBody);
    const strictEligible = body.startsWith('{') && body.endsWith('}') && !hasDuplicateTopLevelKey(body);
    const candidate = strictEligible ? body : trimAllLeadingTrailingSeparators(rawBody);
    if (!candidate.startsWith('{')) return { found: true };
    const parsed: unknown = JSON.parse(candidate);
    if (!isPlainRecord(parsed)) return { found: true };
    if (!strictEligible) {
      return { found: true, raw: parsed };
    }
    const author = parsed['author'];
    const kindRaw = parsed['kind'];
    const kind = typeof kindRaw === 'string' && kindRaw.trim().length > 0 ? kindRaw.trim() : undefined;
    const relayId = typeof parsed['relay_id'] === 'string' ? (parsed['relay_id'] as string) : undefined;
    if (author === 'user' || (author !== undefined && typeof author !== 'string') || !kind) {
      return { found: true, raw: parsed };
    }
    return { found: true, source: parsed, raw: parsed, kind: kind, relayId: relayId };
  } catch (_) {
    return { found: true };
  }
}

function parseLeadingContextBlock(raw: string, offset: number): LeadingContextBlockParse {
  let pos = offset;
  let sawInvisiblePrefix = false;
  while (pos < raw.length) {
    if (isAsciiWhitespace(raw[pos])) {
      pos++;
      continue;
    }
    const sepStep = matchInvisibleOrNonAsciiSeparator(raw, pos);
    if (sepStep > 0) {
      sawInvisiblePrefix = true;
      pos += sepStep;
      continue;
    }
    break;
  }
  if (pos >= raw.length) return { status: 'none' };
  if (startsWithClosingContextTagAt(raw, pos)) return { status: 'invalid' };
  if (hasInvisibleContextTagCandidateAt(raw, pos, true)) return { status: 'invalid' };
  const tag = matchContextTagNameAt(raw, pos);
  if (!tag) return { status: 'none' };
  if (sawInvisiblePrefix) return { status: 'invalid' };
  const attrStart = pos + 1 + tag.length;
  if (attrStart >= raw.length) return { status: 'invalid' };
  const openEnd = findClosingAngleQuoteAware(raw, attrStart);
  if (openEnd < 0) return { status: 'invalid' };
  const attrs = raw.slice(attrStart, openEnd);
  if (attrs.trimEnd().endsWith('/')) return { status: 'invalid' };
  const attrKind = classifyContextAttrs(attrs, true, true);
  if (attrKind === 'invalid') return { status: 'invalid' };
  if (containsMessageSourceOrInvalidContextTagInAttrs(attrs)) {
    return { status: 'invalid' };
  }
  const bodyStart = openEnd + 1;
  let scan = bodyStart;
  if (attrKind === 'message-source') {
    while (scan < raw.length) {
      const nextLt = raw.indexOf('<', scan);
      if (nextLt < 0) return { status: 'invalid' };
      const closeEnd = matchClosingContextTagEnd(raw, nextLt, tag);
      if (closeEnd >= 0) {
        const body = raw.slice(bodyStart, nextLt);
        if (containsMessageSourceOrInvalidContextTagInJsonBody(body)) return { status: 'invalid' };
        let nextOffset = closeEnd;
        while (nextOffset < raw.length && isAsciiWhitespace(raw[nextOffset])) nextOffset++;
        return {
          status: 'block',
          attrKind: attrKind,
          body: body,
          nextOffset: nextOffset
        };
      }
      scan = nextLt + 1;
    }
    return { status: 'invalid' };
  }
  const tagStack: string[] = [tag];
  const bodyClosingIndex = new ClosingContextTagIndex();
  while (scan < raw.length) {
    const nextLt = raw.indexOf('<', scan);
    if (nextLt < 0) return { status: 'invalid' };
    const closing = matchAnyClosingContextTag(raw, nextLt);
    if (closing) {
      if (tagStack[tagStack.length - 1] !== closing.tag) return { status: 'invalid' };
      tagStack.pop();
      if (tagStack.length === 0) {
        const body = raw.slice(bodyStart, nextLt);
        if (containsMessageSourceOrInvalidContextTag(body)) return { status: 'invalid' };
        let nextOffset = closing.end;
        while (nextOffset < raw.length && isAsciiWhitespace(raw[nextOffset])) nextOffset++;
        return {
          status: 'block',
          attrKind: attrKind,
          body: body,
          nextOffset: nextOffset
        };
      }
      scan = closing.end;
      continue;
    }
    const nestedTag = matchContextTagNameAt(raw, nextLt);
    if (nestedTag) {
      const nestedAttrStart = nextLt + 1 + nestedTag.length;
      const nestedOpenEnd = findClosingAngleQuoteAware(raw, nestedAttrStart);
      if (nestedOpenEnd < 0) return { status: 'invalid' };
      const nestedAttrs = raw.slice(nestedAttrStart, nestedOpenEnd);
      const nestedKind = classifyContextAttrs(nestedAttrs, true, true);
      if (
        nestedKind === 'invalid' ||
        nestedKind === 'message-source' ||
        containsMessageSourceOrInvalidContextTagInAttrs(nestedAttrs)
      ) {
        return { status: 'invalid' };
      }
      tagStack.push(nestedTag);
      scan = nestedOpenEnd + 1;
      continue;
    }
    if (hasInvisibleContextTagCandidateAt(raw, nextLt, false, false, false, bodyClosingIndex)) {
      return { status: 'invalid' };
    }
    if (raw.startsWith('<!--', nextLt)) {
      const commentEnd = raw.indexOf('-->', nextLt + 4);
      if (commentEnd < 0) return { status: 'invalid' };
      scan = commentEnd + 3;
      continue;
    }
    if (raw.startsWith('<![CDATA[', nextLt)) {
      const cdataEnd = raw.indexOf(']]>', nextLt + 9);
      if (cdataEnd < 0) return { status: 'invalid' };
      scan = cdataEnd + 3;
      continue;
    }
    if (raw.startsWith('<?', nextLt)) {
      const piEnd = raw.indexOf('?>', nextLt + 2);
      if (piEnd < 0) return { status: 'invalid' };
      scan = piEnd + 2;
      continue;
    }
    if (raw.startsWith('<!', nextLt)) {
      const declEnd = findClosingAngleQuoteAware(raw, nextLt + 2);
      if (declEnd < 0) return { status: 'invalid' };
      scan = declEnd + 1;
      continue;
    }
    if (raw.startsWith('</', nextLt)) {
      const closeStartStep = tagNameStartStep(raw, nextLt + 2);
      if (nextLt + 2 >= raw.length || closeStartStep === 0) return { status: 'invalid' };
      let closeNameEnd = nextLt + 2 + closeStartStep;
      let closeStep = tagNameCharStep(raw, closeNameEnd);
      while (closeStep > 0) {
        closeNameEnd += closeStep;
        closeStep = tagNameCharStep(raw, closeNameEnd);
      }
      while (closeNameEnd < raw.length && isAsciiWhitespace(raw[closeNameEnd])) closeNameEnd++;
      if (closeNameEnd >= raw.length || raw[closeNameEnd] !== '>') return { status: 'invalid' };
      scan = closeNameEnd + 1;
      continue;
    }
    const otherTag = parseOtherOpeningTag(raw, nextLt);
    if (otherTag.status === 'invalid' || otherTag.status === 'forbidden-attr') return { status: 'invalid' };
    if (otherTag.status === 'tag' && otherTag.end !== undefined) {
      scan = otherTag.end;
      continue;
    }
    if (!isPlainLessThanProse(raw, nextLt)) return { status: 'invalid' };
    scan = nextLt + 1;
  }
  return { status: 'invalid' };
}

function stripLeadingContextBlocks(raw: string): string {
  let offset = 0;
  for (;;) {
    const block = parseLeadingContextBlock(raw, offset);
    if (block.status !== 'block') return raw.slice(offset);
    offset = block.nextOffset !== undefined ? block.nextOffset : raw.length;
  }
}

function cardAnswerBullets(text: string): string[] {
  if (!text.startsWith('- ')) return [];
  const bullets = text.slice(2).split('\n- ');
  for (let i = 0; i < bullets.length; i++) {
    if (/\n(?! {6})/.test(bullets[i])) return [];
  }
  return bullets;
}

interface SourceMetadataInfo {
  readonly found: boolean;
  readonly kind?: string;
  readonly relayId?: string;
}

interface LeadingMessageSourceResult {
  readonly found: boolean;
  readonly source?: Record<string, unknown>;
  readonly raw?: Record<string, unknown>;
  readonly kind?: string;
  readonly relayId?: string;
}

function extractLeadingMessageSource(raw: string | undefined): LeadingMessageSourceResult {
  if (!raw) return { found: false };
  let offset = 0;
  let sawOtherContext = false;
  let firstMessageSource: LeadingMessageSourceResult | undefined = undefined;
  for (;;) {
    const block = parseLeadingContextBlock(raw, offset);
    if (block.status === 'none') {
      if (sawOtherContext && hasAnyContextTagToken(raw, offset)) return { found: true };
      return firstMessageSource !== undefined ? firstMessageSource : { found: false };
    }
    if (block.status === 'invalid') return { found: true };
    if (block.attrKind === 'message-source') {
      if (firstMessageSource !== undefined) return { found: true };
      const parsedResult = parseMessageSourceBody(block.body || '');
      if (!parsedResult.source) return parsedResult;
      firstMessageSource = parsedResult;
      offset = block.nextOffset !== undefined ? block.nextOffset : raw.length;
      continue;
    }
    sawOtherContext = true;
    offset = block.nextOffset !== undefined ? block.nextOffset : raw.length;
  }
}

function sourceMetadataKind(raw: string): SourceMetadataInfo {
  const meta = extractLeadingMessageSource(raw);
  return { found: meta.found, kind: meta.kind, relayId: meta.relayId };
}

function isIncompleteTranscriptItem(it: TranscriptItem): boolean {
  const rec = it as unknown as Record<string, unknown>;
  const stored = rec['stored'];
  if (isPlainRecord(stored) && stored['complete'] === false) return true;
  return typeof rec['full_size'] === 'number';
}

function hasHistoricalCardAnswer(input: TranscriptItem): boolean {
  const rec = input as unknown as Record<string, unknown>;
  const raw = input.text || '';
  const clientId = typeof input.client_msg_id === 'string' ? input.client_msg_id : '';
  if (rec['from'] || (clientId && !CARD_ANSWER_RELAY_ID_RE.test(clientId))) return false;
  const metadata = sourceMetadataKind(raw);
  if (metadata.found && metadata.kind !== 'notice') return false;
  if (clientId && metadata.relayId && clientId !== 'segment-once:' + metadata.relayId) return false;
  const sections = stripLeadingContextBlocks(raw).trim().split('\n\n');
  if (sections.length > 0 && CARD_ANSWER_RETRY.has(sections[0])) sections.shift();
  if (sections.length !== 4) return false;
  const questions = sections[0];
  const answers = sections[1];
  const next = sections[2];
  const footer = sections[3];
  const headerEnd = questions.indexOf('\n');
  if (headerEnd < 0 || !CARD_ANSWER_HEADER_RE.test(questions.slice(0, headerEnd))) return false;
  if (cardAnswerBullets(questions.slice(headerEnd + 1)).length === 0) return false;
  if (footer !== CARD_ANSWER_FOOTER) return false;
  if (next !== CARD_ANSWER_NEXT && next !== CARD_ANSWER_NEXT + CARD_ANSWER_PARTIAL) return false;
  if (!answers.startsWith(CARD_ANSWER_MARKER + '\n')) return false;
  const choices = cardAnswerBullets(answers.slice(CARD_ANSWER_MARKER.length + 1));
  if (choices.length === 0) return false;
  for (let i = 0; i < choices.length; i++) {
    if (!choices[i].includes(' → ')) return false;
  }
  return true;
}

export function recognizedAutomatedClientId(
  it: TranscriptItem,
  src: Record<string, unknown> | undefined
): boolean {
  const id = typeof it.client_msg_id === 'string' ? it.client_msg_id : '';
  if (!id) return true;
  if (!src) return false;
  const srcKind = typeof src['kind'] === 'string' ? (src['kind'] as string) : '';
  const a2a = id.startsWith('persona-a2a-');
  if (!a2a && !id.startsWith('segment-once:relay-')) return false;
  if (a2a ? srcKind !== 'conversation' : (srcKind !== 'supervision' && srcKind !== 'notice')) return false;
  const meta = sourceMetadataKind(it.text || '');
  if (!meta.found) {
    const itSrc = isPlainRecord(it.source) ? (it.source as Record<string, unknown>) : undefined;
    return a2a ? (itSrc?.['kind'] === 'conversation') : Boolean(itSrc);
  }
  return meta.kind === srcKind && (a2a ? meta.relayId === id : (!meta.relayId || id === 'segment-once:' + meta.relayId));
}

function readOpeningSource(input: TranscriptItem): Record<string, unknown> | undefined {
  const persistedMeta = extractLeadingMessageSource(input.text);
  if (persistedMeta.found && !persistedMeta.source) return undefined;
  if (isPlainRecord(input.source)) {
    const src = input.source as Record<string, unknown>;
    const author = src['author'];
    if (author === 'user' || (author !== undefined && typeof author !== 'string')) return undefined;
    return src;
  }
  return persistedMeta.source;
}

function isPotentialDispatcher(bareName: string): boolean {
  return bareName === 'persona_call' || bareName === 'persona_tool_call';
}

function hasAbsorbedOwnerMessage(value: unknown): boolean {
  return isPlainRecord(value) && (
    value['absorbed_owner_message'] === true ||
    value['absorbedOwnerMessage'] === true
  );
}

const CONTRADICTORY_STATES_RE: RegExp =
  /^(?:error|failed|fail|pending|open|waiting|waiting_on_owner|needs_user|rejected|aborted|escalated|blocked)$/i;

function hasReceiptContradiction(obj: Record<string, unknown>): boolean {
  if (obj['ok'] === false) return true;
  if (Object.prototype.hasOwnProperty.call(obj, 'error')) {
    const errVal = obj['error'];
    if (!(typeof errVal === 'string' && errVal.trim().length === 0)) return true;
  }
  if (
    obj['needs_user'] === true ||
    obj['needs_start'] === true ||
    obj['owner_action'] === true ||
    obj['waiting_on_owner'] === true ||
    obj['user_check'] === true ||
    obj['escalated'] === true ||
    obj['supervision_user'] === true
  ) {
    return true;
  }
  if (Object.prototype.hasOwnProperty.call(obj, 'visibility')) {
    const vis = obj['visibility'];
    if (typeof vis !== 'string' || (vis.trim().length > 0 && vis.trim().toLowerCase() !== 'silent')) {
      return true;
    }
  }
  if (typeof obj['status'] === 'string' && CONTRADICTORY_STATES_RE.test((obj['status'] as string).trim())) return true;
  if (typeof obj['state'] === 'string' && CONTRADICTORY_STATES_RE.test((obj['state'] as string).trim())) return true;
  return false;
}

interface OptInSafetyCheckResult {
  readonly safe: boolean;
  readonly sawQuietRun: boolean;
}

function evaluateOptInDetachSafety(
  items: readonly TranscriptItem[],
  running: boolean,
  isLastRound: boolean,
  active?: ActivePendingSignals
): OptInSafetyCheckResult {
  const fail: OptInSafetyCheckResult = { safe: false, sawQuietRun: false };
  if (!items || items.length === 0) return fail;
  if (running && isLastRound) return fail;
  if (active?.pendingStateUnknown === true) return fail;
  // Strictly round-local 1-to-1 tool pairing: NEVER consult a transcript-wide/foreign result map.
  const inRoundResults = new Map<string, TranscriptItem>();
  const useById = new Map<string, TranscriptItem>();
  const inRoundResultCount = new Map<string, number>();
  const failedOps = new Map<string, number>();
  const useIdx = new Map<string, number>();
  const useOpKey = new Map<string, string>();
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    const rec = it as unknown as Record<string, unknown>;
    if (isIncompleteTranscriptItem(it)) return fail;
    const leadingMeta = extractLeadingMessageSource(it.text);
    if (
      hasAbsorbedOwnerMessage(rec) ||
      hasAbsorbedOwnerMessage(it.fold) ||
      hasAbsorbedOwnerMessage(it.source) ||
      hasAbsorbedOwnerMessage(leadingMeta.raw) ||
      (leadingMeta.found && !leadingMeta.source)
    ) {
      return fail;
    }
    const tid = it.tool_use_id || it.toolUseId || '';
    if (it.kind === 'tool_result') {
      if (!tid) return fail;
      const nextCount = (inRoundResultCount.get(tid) || 0) + 1;
      if (nextCount > 1) return fail;
      inRoundResultCount.set(tid, nextCount);
      inRoundResults.set(tid, it);
    }
    if (it.kind === 'tool_use') {
      if (!tid || useById.has(tid)) return fail;
      useById.set(tid, it);
      useIdx.set(tid, i);
      useOpKey.set(tid, barePersonaToolName(it.tool_name));
    }
  }
  const inRoundResultIds = Array.from(inRoundResultCount.keys());
  for (let i = 0; i < inRoundResultIds.length; i++) {
    if (!useById.has(inRoundResultIds[i])) return fail;
  }
  const inRoundUseIds = Array.from(useById.keys());
  for (let i = 0; i < inRoundUseIds.length; i++) {
    const useId = inRoundUseIds[i];
    if (inRoundResultCount.get(useId) !== 1) return fail;
    const res = inRoundResults.get(useId);
    if (!res || isIncompleteTranscriptItem(res)) return fail;
    if (active?.activeInteractionIds && active.activeInteractionIds.size > 0) {
      const resObj = parseStrictReceiptObject(res.text);
      const resIid = resObj && typeof resObj['interaction_id'] === 'string' ? (resObj['interaction_id'] as string) : '';
      if (resIid && active.activeInteractionIds.has(resIid)) return fail;
    }
  }
  let sawQuietRun = false;
  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    const rec = it as unknown as Record<string, unknown>;
    if (rec['wake'] === true || it.supervision_user === true || it.fold?.['supervision_user'] === true) return fail;
    if (rec['model_refusal'] === true || rec['ownerAlertAttempt'] === true) return fail;
    if (foldHasOwnerAlert(it.fold) || legacyFoldMayHideAlert(it.fold) || foldHasUnrecoveredError(it.fold)) return fail;
    if (it.kind === 'notice' && it.is_error === true) return fail;
    if (it.kind === 'notice') {
      const trimmed = (it.text || '').trimEnd();
      if (INTERRUPT_MARKERS.has(trimmed)) return fail;
      if (trimmed && !trimmed.endsWith(RETRY_SUFFIX) && isCutOffReplyText(trimmed)) return fail;
    }
    if (it.role === 'assistant' && it.kind === 'text' && rec['narration'] !== true) {
      if (it.is_error === true || isCutOffReplyText(it.text)) return fail;
    }
    if (it.kind === 'tool_result') {
      const tid = it.tool_use_id || it.toolUseId || '';
      const opKey = tid ? (useOpKey.get(tid) || '') : '';
      if (it.is_error === true) {
        failedOps.set(opKey, i);
      } else if (opKey) {
        const errIdx = failedOps.get(opKey);
        if (errIdx !== undefined && (useIdx.get(tid) ?? -1) > errIdx) {
          failedOps.delete(opKey);
        }
      }
      if (!it.is_error) {
        const paired = tid ? useById.get(tid) : undefined;
        if (!paired) return fail;
        const inner = barePersonaToolName(paired.tool_name);
        if (inner === 'task_review' && isEscalatedReviewReceiptText(it.text)) return fail;
        if (inner === 'task_plan' && isTaskPlanNeedsStartReceipt(it.text)) return fail;
      }
      continue;
    }
    if (it.kind !== 'tool_use') continue;
    const tid = it.tool_use_id || it.toolUseId || '';
    const bare = barePersonaToolName(it.tool_name);
    if (isPotentialDispatcher(bare) || isClippedRecord(it.tool_input)) return fail;
    const res = inRoundResults.get(tid);
    if (!res || isIncompleteTranscriptItem(res)) return fail;
    if (KNOWN_OWNER_TOOLS.has(bare)) {
      if (bare === 'ask_user' || bare === 'urgent_call' || bare === 'notify_user') return fail;
      if (bare === 'supervision_finish') {
        if (res.is_error === true) return fail;
        const inp = isPlainRecord(it.tool_input) ? it.tool_input : undefined;
        if (inp && inp['visibility'] === 'user') return fail;
        const resObj = parseStrictReceiptObject(res.text);
        if (!resObj || hasReceiptContradiction(resObj)) return fail;
        const vis = resObj['visibility'];
        if (vis !== undefined && vis !== 'silent') return fail;
        const affirmativeSilent = vis === 'silent' || (resObj['noop'] === true && resObj['background'] === true);
        if (!affirmativeSilent) return fail;
        continue;
      }
      if (bare === 'task_plan') {
        if (res.is_error === true) return fail;
        if (isTaskPlanNeedsStartReceipt(res.text)) return fail;
        const obj = parseStrictReceiptObject(res.text);
        if (!obj || hasReceiptContradiction(obj)) return fail;
        const planId = typeof obj['plan_id'] === 'string'
          ? (obj['plan_id'] as string)
          : (typeof obj['id'] === 'string' ? (obj['id'] as string) : '');
        if (planId && active?.activePlanIds?.has(planId)) return fail;
        if (!planId && active?.activePlanIds && active.activePlanIds.size > 0) return fail;
        const st = obj['state'];
        const status = obj['status'];
        const affirmativeSettled =
          obj['background'] === true ||
          obj['started'] === true ||
          st === 'started' || st === 'running' || st === 'done' || st === 'settled' || st === 'cancelled' ||
          status === 'ok' || status === 'done' || status === 'started';
        if (!affirmativeSettled) return fail;
        continue;
      }
      if (bare === 'task_review') {
        const inp = isPlainRecord(it.tool_input) ? it.tool_input : undefined;
        if (!inp || isClippedRecord(inp) || isEscalatedReviewReceiptText(res.text)) return fail;
        const rawReview = stripTimestampHeaders(res.text || '').trim();
        const revObj = parseStrictReceiptObject(res.text);
        if ((rawReview.startsWith('{') || rawReview.startsWith('[')) && !revObj) return fail;
        if (revObj && hasReceiptContradiction(revObj)) return fail;
        const verdict = inp['verdict'];
        if (verdict !== 'accepted' && verdict !== 'parked' && verdict !== 'rework') return fail;
        if (verdict === 'accepted' && (inp['user_check'] === true || !isStrictInternalReviewReceipt(res.text, res.is_error === true))) {
          return fail;
        }
        if ((verdict === 'parked' || verdict === 'rework') && res.is_error === true) {
          return fail;
        }
        continue;
      }
      if (bare === 'ask_escalate') {
        if (!isStrictInternalEscalateReceipt(res.text, res.is_error === true)) return fail;
        continue;
      }
    }
    if (bare === 'schedule_run_quiet') {
      if (!strictQuietReceiptOk(res)) return fail;
      sawQuietRun = true;
    }
  }
  if (failedOps.size > 0) return fail;
  if (active?.activeToolUseIds && active.activeToolUseIds.size > 0) {
    for (let i = 0; i < items.length; i++) {
      const tid = items[i].tool_use_id || items[i].toolUseId || '';
      if (tid && active.activeToolUseIds.has(tid)) return fail;
    }
  }
  if (active?.activeInteractionIds && active.activeInteractionIds.size > 0) {
    for (let i = 0; i < items.length; i++) {
      const rec = items[i] as unknown as Record<string, unknown>;
      const iidRaw = rec['interaction_id'] !== undefined ? rec['interaction_id'] : rec['interactionId'];
      const iid = typeof iidRaw === 'string' ? iidRaw : '';
      if (iid && active.activeInteractionIds.has(iid)) return fail;
    }
  }
  const userItems = items.filter((it) => it.role === 'user' && it.kind !== 'tool_result');
  if (userItems.length === 0) return fail;
  const opening = userItems[0];
  const openingEntry = (opening.id || '').split('#')[0] || '';
  let textCount = 0;
  for (let i = 0; i < userItems.length; i++) {
    const it = userItems[i];
    const rec = it as unknown as Record<string, unknown>;
    if (it.kind === 'image') {
      const entry = (it.id || '').split('#')[0] || '';
      if (it === opening || rec['from'] || it.client_msg_id || entry !== openingEntry) return fail;
      continue;
    }
    if (it.kind !== 'text' || isIncompleteTranscriptItem(it)) return fail;
    if (rec['from']) return fail;
    textCount++;
    const explicitSource = isPlainRecord(it.source) ? (it.source as Record<string, unknown>) : undefined;
    const persistedMeta = extractLeadingMessageSource(it.text);
    if (persistedMeta.found && !persistedMeta.source) return fail;
    const persistedSource = persistedMeta.source;
    const source = explicitSource ? readOpeningSource(it) : persistedSource;
    if (explicitSource && !source) return fail;
    const inj = isPlainRecord(it.injected) ? (it.injected as Record<string, unknown>) : undefined;
    if (!recognizedAutomatedClientId(it, source)) return fail;
    if (source?.['kind'] === 'notice' && source?.['title'] === 'Persona' && hasHistoricalCardAnswer(it)) return fail;
    if (
      hasAbsorbedOwnerMessage(explicitSource) ||
      hasAbsorbedOwnerMessage(persistedMeta.raw) ||
      hasOwnerRequestMarker(it.text || '') ||
      explicitSource?.['owner_subscribed'] === true ||
      persistedSource?.['owner_subscribed'] === true ||
      explicitSource?.['owner_quoted'] === true ||
      persistedSource?.['owner_quoted'] === true ||
      explicitSource?.['supervision_user'] === true ||
      persistedSource?.['supervision_user'] === true ||
      it.supervision_user === true ||
      inj?.['level'] === 'user'
    ) {
      return fail;
    }
  }
  return textCount > 0 ? { safe: true, sawQuietRun: sawQuietRun } : fail;
}

/**
 * Common mandatory opt-in safety gate applied BEFORE either legacy or strict detachment
 * may remove a round from Main Chat when `assistant.main_background_to_notifications` is on.
 */
export function roundPassesOptInDetachSafety(
  items: readonly TranscriptItem[],
  running: boolean,
  isLastRound: boolean,
  active?: ActivePendingSignals
): boolean {
  return evaluateOptInDetachSafety(items, running, isLastRound, active).safe;
}

/**
 * Classifies one real transcript round strictly for opt-in `assistant.main_background_to_notifications`.
 * Returns `''` (fail-open, stays inline in Main Chat) on any owner signal, error, refusal, active card,
 * incomplete item, absorbed owner message, cross-round/unpaired tool, or unknown source.
 */
export function classifyTranscriptRoundForDetach(
  items: readonly TranscriptItem[],
  running: boolean,
  isLastRound: boolean,
  _results?: ReadonlyMap<string, TranscriptItem>,
  active?: ActivePendingSignals
): MainChatDetachCategory {
  const safety = evaluateOptInDetachSafety(items, running, isLastRound, active);
  if (!safety.safe) return '';
  const userItems = items.filter((it) => it.role === 'user' && it.kind !== 'tool_result');
  let category: MainChatDetachCategory = '';
  for (let i = 0; i < userItems.length; i++) {
    const it = userItems[i];
    if (it.kind !== 'text') continue;
    const source = readOpeningSource(it);
    const inj = isPlainRecord(it.injected) ? (it.injected as Record<string, unknown>) : undefined;
    const ev: MainChatDetachEvidence = {
      has_items: true,
      source_kind: typeof source?.['kind'] === 'string' ? (source['kind'] as string) : '',
      source_title: typeof source?.['title'] === 'string' ? (source['title'] as string) : '',
      source_push: typeof source?.['push'] === 'string' ? (source['push'] as string) : '',
      injected_kind: typeof inj?.['kind'] === 'string' ? (inj['kind'] as string) : '',
      injected_state: typeof inj?.['state'] === 'string' ? (inj['state'] as string) : '',
      supervision_user: source?.['supervision_user'] === true || it.supervision_user === true,
      supervision_level: typeof inj?.['level'] === 'string' ? (inj['level'] as string) : '',
      owner_request_context: hasOwnerRequestMarker(it.text || ''),
      owner_subscribed: source?.['owner_subscribed'] === true,
      owner_quoted: source?.['owner_quoted'] === true,
      absorbed_owner_message: hasAbsorbedOwnerMessage(it) || hasAbsorbedOwnerMessage(it.fold) || hasAbsorbedOwnerMessage(it.source) || hasAbsorbedOwnerMessage(extractLeadingMessageSource(it.text).raw),
      quiet_scheduled_run: safety.sawQuietRun
    };
    const cat = classifyMainChatDetachEvidence(ev);
    if (!cat) return '';
    if (!category) category = cat;
  }
  return category;
}

// ---------------------------------------------------------------------------
// Per-conversation monotonic `background_seen` watermarks (#24004)
// ---------------------------------------------------------------------------

export interface BackgroundSeenState {
  readonly main_seen_at?: string;
  readonly main_seen_by_session?: Record<string, string>;
  readonly routines_seen_at?: string;
}

export interface BackgroundSeenRequest {
  readonly surface: 'main' | 'routines';
  readonly observed_at: string;
  readonly session_id?: string;
}

interface ParsedIsoParts {
  readonly ms: number;
  readonly subMs: string;
}

function parseIsoParts(raw: string | undefined | null): ParsedIsoParts | undefined {
  if (typeof raw !== 'string') return undefined;
  const trimmed = raw.trim();
  if (!trimmed) return undefined;
  const ms = Date.parse(trimmed);
  if (!Number.isFinite(ms)) return undefined;
  const fracMatch = /\.(\d+)(?:Z|[+-]\d{2}:?\d{2})?$/i.exec(trimmed);
  const frac = fracMatch ? fracMatch[1] : '';
  return { ms: ms, subMs: frac.slice(3, 9).padEnd(6, '0') };
}

/** Compares RFC3339 / ISO timestamps preserving sub-millisecond fractional precision up to nanoseconds. */
export function compareIsoNano(a: string | undefined, b: string | undefined): number {
  const pa = parseIsoParts(a);
  const pb = parseIsoParts(b);
  if (!pa && !pb) return 0;
  if (!pa) return -1;
  if (!pb) return 1;
  if (pa.ms !== pb.ms) return pa.ms < pb.ms ? -1 : 1;
  if (pa.subMs === pb.subMs) return 0;
  return pa.subMs < pb.subMs ? -1 : 1;
}

export function maxIsoNano(a: string | undefined, b: string | undefined): string | undefined {
  const pa = parseIsoParts(a);
  const pb = parseIsoParts(b);
  if (pa && pb) return compareIsoNano(a, b) >= 0 ? a : b;
  return pa ? a : (pb ? b : undefined);
}

/**
 * Normalizes a string RFC3339/ISO timestamp (preserving full nanosecond precision) or a positive finite
 * numeric Unix timestamp (seconds `< 1e11`, else milliseconds, matching `auditTime`) into an ISO string.
 */
export function normalizeTimestampToIso(stamp: string | number | undefined | null): string | undefined {
  if (typeof stamp === 'string') {
    const trimmed = stamp.trim();
    return trimmed && parseIsoParts(trimmed) ? trimmed : undefined;
  }
  if (typeof stamp === 'number' && Number.isFinite(stamp) && stamp > 0) {
    const ms = stamp < 100000000000 ? Math.round(stamp * 1000) : Math.round(stamp);
    if (!Number.isFinite(ms) || ms <= 0) return undefined;
    const d = new Date(ms);
    return Number.isFinite(d.getTime()) ? d.toISOString() : undefined;
  }
  return undefined;
}

/** Prototype-safe decoder for `background_seen` snapshots from hub responses. */
export function parseBackgroundSeen(raw: unknown): BackgroundSeenState | undefined {
  if (!isPlainRecord(raw)) return undefined;
  const mainSeenAt = typeof raw['main_seen_at'] === 'string' && parseIsoParts(raw['main_seen_at'])
    ? (raw['main_seen_at'] as string).trim()
    : undefined;
  const routinesSeenAt = typeof raw['routines_seen_at'] === 'string' && parseIsoParts(raw['routines_seen_at'])
    ? (raw['routines_seen_at'] as string).trim()
    : undefined;
  let bySession: Record<string, string> | undefined;
  const rawMap = raw['main_seen_by_session'];
  if (isPlainRecord(rawMap)) {
    const out: Record<string, string> = {};
    const keys = Object.keys(rawMap);
    let count = 0;
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i];
      if (!k || PROTO_KEYS.has(k)) continue;
      const v = rawMap[k];
      if (typeof v === 'string' && parseIsoParts(v)) {
        out[k] = v.trim();
        count++;
      }
    }
    if (count > 0) bySession = out;
  }
  if (!mainSeenAt && !bySession && !routinesSeenAt) return undefined;
  return {
    main_seen_at: mainSeenAt,
    main_seen_by_session: bySession,
    routines_seen_at: routinesSeenAt
  };
}

/** Builds a validated `POST /api/v1/assistant/notifications/seen` body; returns `undefined` if invalid. */
export function buildBackgroundSeenRequest(
  surface: 'main' | 'routines',
  observedAt: string,
  sessionId?: string
): BackgroundSeenRequest | undefined {
  if (surface !== 'main' && surface !== 'routines') return undefined;
  if (!parseIsoParts(observedAt)) return undefined;
  const sid = (sessionId || '').trim();
  if (surface === 'main' && (!sid || PROTO_KEYS.has(sid))) return undefined;
  if (surface === 'main') {
    return { surface: surface, session_id: sid, observed_at: observedAt.trim() };
  }
  return { surface: surface, observed_at: observedAt.trim() };
}

/**
 * Per-`(hubId, managerId)` monotonic watermark store so switching hubs or Main Chat conversations
 * never regresses or leaks seen timestamps across boundaries.
 */
export class BackgroundSeenStore {
  private readonly byScope: Map<string, BackgroundSeenState> = new Map<string, BackgroundSeenState>();

  private scopeKey(hubId: string, managerId: string): string {
    const h = (hubId || '').trim();
    const m = (managerId || '').trim();
    return h ? h + '\u0000' + m : '';
  }

  merge(hubId: string, managerId: string, next: BackgroundSeenState | undefined): BackgroundSeenState | undefined {
    const key = this.scopeKey(hubId, managerId);
    if (!key) return undefined;
    const prev = this.byScope.get(key);
    if (!next) return prev;
    const mainSeenAt = maxIsoNano(prev?.main_seen_at, next.main_seen_at);
    const routinesSeenAt = maxIsoNano(prev?.routines_seen_at, next.routines_seen_at);
    let mergedSessions: Record<string, string> | undefined;
    if (prev?.main_seen_by_session || next.main_seen_by_session) {
      const out: Record<string, string> = {};
      if (prev?.main_seen_by_session) {
        const pk = Object.keys(prev.main_seen_by_session);
        for (let i = 0; i < pk.length; i++) {
          const sid = pk[i];
          if (!PROTO_KEYS.has(sid) && parseIsoParts(prev.main_seen_by_session[sid])) {
            out[sid] = prev.main_seen_by_session[sid];
          }
        }
      }
      if (next.main_seen_by_session) {
        const nk = Object.keys(next.main_seen_by_session);
        for (let i = 0; i < nk.length; i++) {
          const sid = nk[i];
          if (PROTO_KEYS.has(sid)) continue;
          const maxTs = maxIsoNano(out[sid], next.main_seen_by_session[sid]);
          if (maxTs) out[sid] = maxTs;
        }
      }
      if (Object.keys(out).length > 0) mergedSessions = out;
    }
    if (!mainSeenAt && !mergedSessions && !routinesSeenAt) return prev;
    const merged: BackgroundSeenState = {
      main_seen_at: mainSeenAt,
      main_seen_by_session: mergedSessions,
      routines_seen_at: routinesSeenAt
    };
    this.byScope.set(key, merged);
    return merged;
  }

  mainSeenForSession(hubId: string, managerId: string, sessionId: string): string {
    const sid = (sessionId || '').trim();
    if (!sid || PROTO_KEYS.has(sid)) return '';
    const state = this.byScope.get(this.scopeKey(hubId, managerId));
    return (state?.main_seen_by_session && state.main_seen_by_session[sid]) || '';
  }

  routinesSeenAt(hubId: string, managerId: string): string {
    const state = this.byScope.get(this.scopeKey(hubId, managerId));
    return state?.routines_seen_at || '';
  }

  countUnseenTimestamps(hubId: string, managerId: string, sessionId: string, timestamps: readonly string[]): number {
    const seen = this.mainSeenForSession(hubId, managerId, sessionId);
    let unseen = 0;
    for (let i = 0; i < timestamps.length; i++) {
      const ts = timestamps[i];
      if (!parseIsoParts(ts)) continue;
      if (!seen || compareIsoNano(ts, seen) > 0) unseen++;
    }
    return unseen;
  }

  latestTimestamp(timestamps: readonly string[]): string {
    let best: string | undefined;
    for (let i = 0; i < timestamps.length; i++) {
      best = maxIsoNano(best, timestamps[i]);
    }
    return best || '';
  }

  clearHub(hubId: string): void {
    const prefix = (hubId || '').trim() + '\u0000';
    if (!prefix || prefix === '\u0000') return;
    const keys = Array.from(this.byScope.keys());
    for (let i = 0; i < keys.length; i++) {
      if (keys[i].startsWith(prefix)) this.byScope.delete(keys[i]);
    }
  }
}

// ---------------------------------------------------------------------------
// Attention-first scheduled run partitioning (#24004)
// ---------------------------------------------------------------------------

export interface ScheduledRunSummaryEntry {
  readonly id: string;
  readonly failed?: boolean;
  readonly quiet?: boolean;
  readonly completedAt?: string;
  readonly summary?: string;
}

export interface ScheduledRunCompleteness {
  readonly scheduleIncomplete?: boolean;
  readonly unhandledRoutineCount?: number;
  readonly handledRunIdsComplete?: boolean;
}

export interface ScheduledRunPartition {
  readonly attention: ScheduledRunSummaryEntry[];
  readonly quiet: ScheduledRunSummaryEntry[];
  readonly failOpenAllVisible: boolean;
}

export function partitionScheduledRunOutcomes(
  runs: readonly ScheduledRunSummaryEntry[],
  routinesSeenAt: string,
  completeness?: ScheduledRunCompleteness
): ScheduledRunPartition {
  const failOpenAllVisible = Boolean(
    completeness && (
      completeness.scheduleIncomplete === true ||
      (typeof completeness.unhandledRoutineCount === 'number' && completeness.unhandledRoutineCount > 0) ||
      completeness.handledRunIdsComplete === false
    )
  );
  const attention: ScheduledRunSummaryEntry[] = [];
  const quiet: ScheduledRunSummaryEntry[] = [];
  for (let i = 0; i < runs.length; i++) {
    const run = runs[i];
    if (failOpenAllVisible || run.failed === true) {
      attention.push(run);
    } else if (run.quiet === true) {
      quiet.push(run);
    } else if (!routinesSeenAt || !parseIsoParts(run.completedAt) || compareIsoNano(run.completedAt, routinesSeenAt) > 0) {
      attention.push(run);
    } else {
      quiet.push(run);
    }
  }
  attention.sort((a, b) => {
    const fa = a.failed === true ? 0 : 1;
    const fb = b.failed === true ? 0 : 1;
    if (fa !== fb) return fa - fb;
    return compareIsoNano(b.completedAt, a.completedAt);
  });
  return { attention: attention, quiet: quiet, failOpenAllVisible: failOpenAllVisible };
}
