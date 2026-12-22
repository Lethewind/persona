/**
 * Pure Urgent Calls & Live Calls wire contracts, reply classifier, and mandatory confirm-gate
 * state machine for Wave 28 Track 28B (`#22204`).
 *
 * Server contract:
 * - `GET /api/v1/assistant/calls/{id}` & `GET /api/v1/assistant/calls?conversation={sid}`
 * - `POST /api/v1/assistant/calls/{id}/state` (`answered|declined|missed|ended|seen`,
 *   `seconds` <= 14400, `outcome` <= 500 runes, `transcript` <= 20000 runes)
 * - WS `urgent_call`: `{ type: 'urgent_call', id, state, conversation }`
 * - WS `live_calls`: `{ type: 'live_calls', end?: string[] }`
 * - `GET /api/v1/assistant/live-calls`, `POST /api/v1/assistant/live-calls/{id}/end`
 */

export const URGENT_CALL_MAX_SECONDS: number = 14400;
export const URGENT_CALL_MAX_OUTCOME_RUNES: number = 500;
export const URGENT_CALL_MAX_TRANSCRIPT_RUNES: number = 20000;
export const URGENT_CALL_RING_TIMEOUT_MS: number = 45000;
export const DEFAULT_REALTIME_FALLBACK_MS: number = 2000;

export type OutboundCallPurpose = 'urgent' | 'oncall' | 'report';
export type OutboundCallMode = 'realtime' | 'walkie_talkie';
export type CallFeedbackVerdict = 'worth_it' | 'push_enough';
export type UrgentCallApprovalTier = 'low' | 'medium' | 'high';

export interface OutboundCallContextPacket {
  readonly call_id: string;
  readonly kind?: string;
  readonly purpose?: string;
  readonly rule_id?: string;
  readonly rule_text?: string;
  readonly title: string;
  readonly opening_line: string;
  readonly reason?: string;
  readonly body?: string;
  readonly severity?: string;
  readonly source_ref?: string;
  readonly conversation_id?: string;
  readonly machine_id?: string;
  readonly interaction_id?: string;
  readonly fallback_after_ms?: number;
}

export interface UrgentCallFeedbackTightenSummary {
  readonly id: string;
  readonly rule_id: string;
  readonly change: string;
  readonly applied_at: string;
}

export interface UrgentCallFeedbackResponse {
  readonly call_id: string;
  readonly feedback: CallFeedbackVerdict;
  readonly auto_tightened?: UrgentCallFeedbackTightenSummary;
}

/**
 * ArkTS-strict cancellation handle for outbound realtime calls so a fallback
 * decision aborts any slow realtime setup without relying on DOM AbortController.
 */
export class OutboundCallAbortHandle {
  aborted: boolean = false;
  private listeners: Array<() => void> = [];

  abort(): void {
    if (this.aborted) return;
    this.aborted = true;
    const snapshot = this.listeners.slice();
    this.listeners = [];
    for (const cb of snapshot) {
      try { cb(); } catch (_) {}
    }
  }

  onAbort(cb: () => void): () => void {
    if (this.aborted) {
      try { cb(); } catch (_) {}
      return () => {};
    }
    this.listeners.push(cb);
    return () => {
      const idx = this.listeners.indexOf(cb);
      if (idx >= 0) this.listeners.splice(idx, 1);
    };
  }
}

export interface OutboundVoiceStartRequest {
  readonly callId: string;
  readonly contextPacket?: OutboundCallContextPacket;
  readonly fallbackAfterMs: number;
  readonly abortHandle: OutboundCallAbortHandle;
  readonly onOutcome: (outcome: 'ready' | 'fallback') => void;
}

export interface OutboundCallLaunchOptions {
  readonly callId: string;
  readonly machineId: string;
  readonly conversationId: string;
  readonly contextPacket?: OutboundCallContextPacket;
  readonly timeoutMs?: number;
  readonly requestRealtime: (mid: string, sid: string, outbound: OutboundVoiceStartRequest) => void;
  readonly setTimer?: (fn: () => void, ms: number) => number;
  readonly clearTimer?: (handle: number) => void;
}

export type UrgentCallServerState =
  | 'ringing'
  | 'answered'
  | 'declined'
  | 'missed'
  | 'ended'
  | 'failed'
  | 'cancelled';

export type UrgentCallReportState = 'answered' | 'declined' | 'missed' | 'ended' | 'seen';

export type UrgentCallPhase =
  | 'idle'
  | 'ringing'
  | 'connecting'
  | 'speaking'
  | 'listening'
  | 'confirming'
  | 'ended';

export interface UrgentCallRuleRef {
  readonly id: string;
  readonly text: string;
}

export interface UrgentCallInfo {
  readonly id: string;
  readonly title: string;
  readonly body: string;
  readonly why: string;
  readonly happening: string;
  readonly machine_id: string;
  readonly conversation_id: string;
  readonly interaction_id: string;
  readonly state: string;
  readonly attempt: number;
  readonly created_at: string;
  readonly seconds: number;
  readonly outcome: string;
  readonly transcript: string;
  readonly rule?: UrgentCallRuleRef;
  readonly kind: string;
  readonly review: string;
  readonly max_seconds: number;
  readonly rang_at: string;
  readonly answered_at: string;
  readonly ended_at: string;
  readonly context_packet?: OutboundCallContextPacket;
  readonly feedback?: CallFeedbackVerdict;
  readonly feedback_prompted?: boolean;
}

export interface UrgentCallWsEvent {
  readonly id: string;
  readonly state: string;
  readonly conversation: string;
}

export interface LiveCallOwnerDevice {
  readonly id: string;
  readonly name: string;
  readonly kind: string;
}

export interface LiveCallRecord {
  readonly id: string;
  readonly kind: 'voice' | 'review';
  readonly device: LiveCallOwnerDevice;
  readonly machine_id: string;
  readonly session_id: string;
  readonly started_at: string;
  readonly ending: boolean;
  readonly here: boolean;
}

export interface LiveCallsWsEvent {
  readonly end: string[];
}

export interface UrgentCallTranscriptLine {
  readonly id: number;
  readonly who: 'persona' | 'owner';
  readonly text: string;
}

export type UrgentCallReplyKind = 'option' | 'allow' | 'deny' | 'confirm' | 'cancel' | 'hang_up' | 'words';

export interface UrgentCallReply {
  readonly kind: UrgentCallReplyKind;
  readonly value: string;
}

export interface UrgentCallCardInput {
  readonly id: string;
  readonly kind: string;
  readonly answerableHere: boolean;
  readonly question: string;
  readonly options: readonly string[];
  readonly summary: string;
}

export interface UrgentCallPendingDecision {
  readonly cardId: string;
  readonly cardKind: string;
  readonly said: string;
  readonly actionKind: 'allow' | 'deny' | 'option' | 'words';
  readonly resolution: Record<string, Object>;
}

export interface UrgentCallStateBody {
  readonly state: UrgentCallReportState;
  readonly seconds?: number;
  readonly outcome?: string;
  readonly transcript?: string;
}

export interface UrgentCallTurnOutcome {
  readonly kind: 'confirm_needed' | 'resolved' | 'cancelled' | 'forward_text' | 'hang_up' | 'screen_only' | 'noop';
  readonly prompt: string;
  readonly forwardedText: string;
  readonly resolvedCardId: string;
  readonly resolution?: Record<string, Object>;
  readonly resolvedSaid: string;
}

const VALID_REPORT_STATES: readonly string[] = ['answered', 'declined', 'missed', 'ended', 'seen'];

// Speech-recognition reply vocabularies (EN/ZH/JA), not user-facing display strings.
const CONFIRM_WORDS: readonly string[] = [
  '确认', '对的', '是的', '没错', '好的', '可以', // i18n-ignore
  'confirm', 'yes', 'correct', // i18n-ignore
  '確認', 'はい' // i18n-ignore
];
const CANCEL_WORDS: readonly string[] = [
  '不对', '不是', '取消', '重新', '不要', '不确认', '别确认', // i18n-ignore
  'cancel', 'no', 'wrong', "don't", 'do not', 'not confirm', 'not correct', // i18n-ignore
  'いいえ', '違う', 'キャンセル' // i18n-ignore
];
const ALLOW_WORDS: readonly string[] = [
  '批准', '同意', '允许', '可以做', // i18n-ignore
  'approve', 'allow', 'go ahead', // i18n-ignore
  '承認', '許可' // i18n-ignore
];
const DENY_WORDS: readonly string[] = [
  '不批准', '不同意', '不允许', '拒绝', '不行', // i18n-ignore
  'deny', 'reject', "don't", 'do not', // i18n-ignore
  '却下', '拒否', 'だめ' // i18n-ignore
];
const HANG_UP_WORDS: readonly string[] = [
  '挂断', '挂了', '没有了', '没别的', '就这样', // i18n-ignore
  'hang up', "that's all", 'nothing else', 'bye', // i18n-ignore
  '以上', '切って' // i18n-ignore
];
const ORDINAL_WORDS: readonly (readonly string[])[] = [
  ['第一', 'first', '1番', '一番目'], // i18n-ignore
  ['第二', 'second', '2番', '二番目'], // i18n-ignore
  ['第三', 'third', '3番', '三番目'], // i18n-ignore
  ['第四', 'fourth', '4番', '四番目'] // i18n-ignore
];

function strField(raw: Record<string, Object>, key: string): string {
  const v = raw[key];
  return typeof v === 'string' ? (v as string) : '';
}

function intField(raw: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = raw[key];
  return typeof v === 'number' && Number.isFinite(v as number) ? Math.floor(v as number) : fallback;
}

/** Clip string by Unicode code points (matching Go `clipRunesTo`). */
export function clipRunes(input: string, maxRunes: number): string {
  const trimmed = (input || '').trim();
  if (maxRunes <= 0 || !trimmed) return '';
  const chars = Array.from(trimmed);
  if (chars.length <= maxRunes) return trimmed;
  return chars.slice(0, maxRunes).join('');
}

export function isValidUrgentCallReportState(state: string): boolean {
  return VALID_REPORT_STATES.includes(state);
}

/** Parses an optional `OutboundCallContextPacket` returned inside call views. */
export function parseOutboundCallContextPacket(raw: Object | undefined | null): OutboundCallContextPacket | undefined {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return undefined;
  const r = raw as Record<string, Object>;
  const callId = strField(r, 'call_id').trim();
  const title = strField(r, 'title');
  const openingLine = strField(r, 'opening_line');
  if (!callId && !title && !openingLine) return undefined;
  const rawFallback = r['fallback_after_ms'];
  const fallbackAfterMs = typeof rawFallback === 'number' && Number.isFinite(rawFallback as number) && (rawFallback as number) > 0
    ? Math.trunc(rawFallback as number)
    : undefined;
  return {
    call_id: callId,
    kind: strField(r, 'kind') || undefined,
    purpose: strField(r, 'purpose') || undefined,
    rule_id: strField(r, 'rule_id') || undefined,
    rule_text: strField(r, 'rule_text') || undefined,
    title: title,
    opening_line: openingLine,
    reason: strField(r, 'reason') || undefined,
    body: strField(r, 'body') || undefined,
    severity: strField(r, 'severity') || undefined,
    source_ref: strField(r, 'source_ref') || undefined,
    conversation_id: strField(r, 'conversation_id') || undefined,
    machine_id: strField(r, 'machine_id') || undefined,
    interaction_id: strField(r, 'interaction_id') || undefined,
    fallback_after_ms: fallbackAfterMs
  };
}

export function serializeOutboundCallContextPacket(packet: OutboundCallContextPacket): Record<string, Object> {
  const out: Record<string, Object> = {};
  if (packet.call_id) out['call_id'] = packet.call_id;
  if (packet.kind) out['kind'] = packet.kind;
  if (packet.purpose) out['purpose'] = packet.purpose;
  if (packet.rule_id) out['rule_id'] = packet.rule_id;
  if (packet.rule_text) out['rule_text'] = packet.rule_text;
  out['title'] = packet.title;
  out['opening_line'] = packet.opening_line;
  if (packet.reason) out['reason'] = packet.reason;
  if (packet.body) out['body'] = packet.body;
  if (packet.severity) out['severity'] = packet.severity;
  if (packet.source_ref) out['source_ref'] = packet.source_ref;
  if (packet.conversation_id) out['conversation_id'] = packet.conversation_id;
  if (packet.machine_id) out['machine_id'] = packet.machine_id;
  if (packet.interaction_id) out['interaction_id'] = packet.interaction_id;
  if (packet.fallback_after_ms !== undefined) out['fallback_after_ms'] = packet.fallback_after_ms;
  return out;
}

export function parseUrgentCallInfo(raw: Record<string, Object>): UrgentCallInfo | undefined {
  const id = strField(raw, 'id').trim();
  if (!id) return undefined;
  let rule: UrgentCallRuleRef | undefined = undefined;
  const rawRule = raw['rule'];
  if (rawRule && typeof rawRule === 'object' && !Array.isArray(rawRule)) {
    const r = rawRule as Record<string, Object>;
    const rid = strField(r, 'id').trim();
    const rtext = strField(r, 'text').trim();
    if (rid || rtext) rule = { id: rid, text: rtext };
  }
  const contextPacket = parseOutboundCallContextPacket(raw['context_packet']);
  const rawFeedback = strField(raw, 'feedback').trim();
  const feedback: CallFeedbackVerdict | undefined =
    rawFeedback === 'worth_it' || rawFeedback === 'push_enough' ? (rawFeedback as CallFeedbackVerdict) : undefined;
  const feedbackPrompted = raw['feedback_prompted'] === true ? true : undefined;
  return {
    id: id,
    title: strField(raw, 'title'),
    body: strField(raw, 'body'),
    why: strField(raw, 'why'),
    happening: strField(raw, 'happening'),
    machine_id: strField(raw, 'machine_id'),
    conversation_id: strField(raw, 'conversation_id'),
    interaction_id: strField(raw, 'interaction_id'),
    state: strField(raw, 'state') || 'ringing',
    attempt: Math.max(1, intField(raw, 'attempt', 1)),
    created_at: strField(raw, 'created_at'),
    seconds: Math.max(0, intField(raw, 'seconds', 0)),
    outcome: strField(raw, 'outcome'),
    transcript: strField(raw, 'transcript'),
    rule: rule,
    kind: strField(raw, 'kind'),
    review: strField(raw, 'review'),
    max_seconds: Math.max(0, intField(raw, 'max_seconds', 0)),
    rang_at: strField(raw, 'rang_at'),
    answered_at: strField(raw, 'answered_at'),
    ended_at: strField(raw, 'ended_at'),
    context_packet: contextPacket,
    feedback: feedback,
    feedback_prompted: feedbackPrompted
  };
}

export function buildOutboundVoiceStartFields(
  callId: string,
  packet?: OutboundCallContextPacket
): Record<string, Object> {
  const fields: Record<string, Object> = {};
  const cleanId = (callId || '').trim();
  if (!cleanId) return fields;
  fields['mode'] = 'call';
  fields['call_id'] = cleanId;
  if (packet) {
    fields['context_packet'] = serializeOutboundCallContextPacket(packet);
  }
  return fields;
}

export function urgentCallFeedbackPath(callId: string): string {
  return '/api/v1/assistant/calls/' + encodeURIComponent((callId || '').trim()) + '/feedback';
}

export function buildUrgentCallFeedbackBody(verdict: CallFeedbackVerdict): Record<string, Object> {
  const body: Record<string, Object> = {};
  body['verdict'] = verdict;
  return body;
}

export function parseUrgentCallFeedbackResponse(raw: Record<string, Object>): UrgentCallFeedbackResponse | undefined {
  const callId = strField(raw, 'call_id').trim();
  const verdict = strField(raw, 'feedback').trim();
  if (!callId || (verdict !== 'worth_it' && verdict !== 'push_enough')) return undefined;
  let tighten: UrgentCallFeedbackTightenSummary | undefined = undefined;
  const rawTight = raw['auto_tightened'];
  if (rawTight && typeof rawTight === 'object' && !Array.isArray(rawTight)) {
    const t = rawTight as Record<string, Object>;
    const ruleId = strField(t, 'rule_id').trim();
    const change = strField(t, 'change').trim();
    if (ruleId || change) {
      tighten = {
        id: strField(t, 'id').trim(),
        rule_id: ruleId,
        change: change,
        applied_at: strField(t, 'applied_at').trim()
      };
    }
  }
  return {
    call_id: callId,
    feedback: verdict as CallFeedbackVerdict,
    auto_tightened: tighten
  };
}

/**
 * Reusable outbound-call-into-realtime-duplex coordinator (`#33495` M6).
 * Resolves `'realtime'` if ready before `timeoutMs` (default 2000 ms), or `'walkie_talkie'`
 * while aborting `abortHandle` so any late-connecting realtime session terminates cleanly.
 */
export function launchOutboundCall(opts: OutboundCallLaunchOptions): Promise<OutboundCallMode> {
  const fallbackMs = Math.max(
    1,
    opts.timeoutMs ?? opts.contextPacket?.fallback_after_ms ?? DEFAULT_REALTIME_FALLBACK_MS
  );
  const schedule = opts.setTimer ?? ((fn: () => void, ms: number): number => setTimeout(fn, ms) as number);
  const cancel = opts.clearTimer ?? ((handle: number): void => {
    if (handle >= 0) clearTimeout(handle);
  });

  return new Promise<OutboundCallMode>((resolve) => {
    let settled = false;
    const abortHandle = new OutboundCallAbortHandle();
    let timer = -1;
    const finish = (mode: OutboundCallMode): void => {
      if (settled) return;
      settled = true;
      cancel(timer);
      if (mode === 'walkie_talkie') {
        abortHandle.abort();
      }
      resolve(mode);
    };
    timer = schedule(() => finish('walkie_talkie'), fallbackMs);
    try {
      opts.requestRealtime(opts.machineId, opts.conversationId, {
        callId: opts.callId,
        contextPacket: opts.contextPacket,
        fallbackAfterMs: fallbackMs,
        abortHandle: abortHandle,
        onOutcome: (outcome: 'ready' | 'fallback'): void => {
          finish(outcome === 'ready' ? 'realtime' : 'walkie_talkie');
        }
      });
    } catch (_) {
      finish('walkie_talkie');
    }
  });
}

export function parseUrgentCallList(raw: Record<string, Object>): UrgentCallInfo[] {
  const list = raw['calls'];
  if (!Array.isArray(list)) return [];
  const out: UrgentCallInfo[] = [];
  for (const item of list as Object[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const parsed = parseUrgentCallInfo(item as Record<string, Object>);
    if (parsed) out.push(parsed);
  }
  return out;
}

export function parseUrgentCallWsEvent(raw: Record<string, Object>): UrgentCallWsEvent | undefined {
  if (strField(raw, 'type') !== 'urgent_call') return undefined;
  const id = strField(raw, 'id').trim();
  const state = strField(raw, 'state').trim();
  if (!id || !state) return undefined;
  return {
    id: id,
    state: state,
    conversation: strField(raw, 'conversation').trim()
  };
}

export function parseLiveCallsWsEvent(raw: Record<string, Object>): LiveCallsWsEvent | undefined {
  if (strField(raw, 'type') !== 'live_calls') return undefined;
  const end: string[] = [];
  const rawEnd = raw['end'];
  if (Array.isArray(rawEnd)) {
    for (const item of rawEnd as Object[]) {
      if (typeof item === 'string' && (item as string).trim().length > 0) {
        end.push((item as string).trim());
      }
    }
  }
  return { end: end };
}

export function parseLiveCallsList(raw: Record<string, Object>): LiveCallRecord[] {
  const list = raw['calls'];
  if (!Array.isArray(list)) return [];
  const out: LiveCallRecord[] = [];
  for (const item of list as Object[]) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue;
    const rec = item as Record<string, Object>;
    const id = strField(rec, 'id').trim();
    const machineId = strField(rec, 'machine_id').trim();
    const sessionId = strField(rec, 'session_id').trim();
    if (!id || !machineId || !sessionId) continue;
    const kindRaw = strField(rec, 'kind').trim();
    const kind: 'voice' | 'review' = kindRaw === 'review' ? 'review' : 'voice';
    const devRaw = rec['device'];
    let device: LiveCallOwnerDevice = { id: '', name: '', kind: 'other' };
    if (devRaw && typeof devRaw === 'object' && !Array.isArray(devRaw)) {
      const dev = devRaw as Record<string, Object>;
      device = {
        id: strField(dev, 'id').trim(),
        name: strField(dev, 'name').trim(),
        kind: strField(dev, 'kind').trim() || 'other'
      };
    }
    out.push({
      id: id,
      kind: kind,
      device: device,
      machine_id: machineId,
      session_id: sessionId,
      started_at: strField(rec, 'started_at'),
      ending: rec['ending'] === true,
      here: rec['here'] === true
    });
  }
  return out;
}

/**
 * Serializes `POST /api/v1/assistant/calls/{id}/state` enforcing server bounds:
 * seconds clamped to [0, 14400], outcome clipped to 500 runes, transcript clipped to 20000 runes.
 */
export function buildUrgentCallStateBody(
  state: UrgentCallReportState,
  seconds?: number,
  outcome?: string,
  transcript?: string
): Record<string, Object> {
  const out: Record<string, Object> = {};
  out['state'] = state;
  if (seconds !== undefined && Number.isFinite(seconds)) {
    out['seconds'] = Math.min(URGENT_CALL_MAX_SECONDS, Math.max(0, Math.floor(seconds)));
  }
  if (outcome !== undefined) {
    const cleanOutcome = clipRunes(outcome, URGENT_CALL_MAX_OUTCOME_RUNES);
    if (cleanOutcome.length > 0) out['outcome'] = cleanOutcome;
  }
  if (transcript !== undefined) {
    const cleanTranscript = clipRunes(transcript, URGENT_CALL_MAX_TRANSCRIPT_RUNES);
    if (cleanTranscript.length > 0) out['transcript'] = cleanTranscript;
  }
  return out;
}

export function normalizeUrgentSpeech(text: string): string {
  return (text || '')
    .toLowerCase()
    .replace(/[\s\p{P}\p{S}]+/gu, '');
}

function isAsciiString(text: string): boolean {
  for (let i = 0; i < text.length; i++) {
    if (text.charCodeAt(i) > 0x7f) return false;
  }
  return true;
}

function escapeRegex(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

export function urgentSpeechMatchesAny(said: string, words: readonly string[]): boolean {
  const lower = (said || '').toLowerCase().replace(/[\u2018\u2019\u02bc]/g, "'");
  const norm = normalizeUrgentSpeech(said);
  if (!norm) return false;
  for (const word of words) {
    if (isAsciiString(word)) {
      const re = new RegExp('\\b' + escapeRegex(word) + '\\b', 'i');
      if (re.test(lower)) return true;
    } else if (norm.includes(normalizeUrgentSpeech(word))) {
      return true;
    }
  }
  return false;
}

function displayOptionLabel(label: string): string {
  return label.replace(/\s*\(recommended\)\s*$/i, '').trim();
}

export function matchUrgentCallOption(said: string, options: readonly string[]): string {
  const heard = normalizeUrgentSpeech(said);
  if (!heard || options.length === 0) return '';
  const entries: Array<{ label: string; key: string }> = [];
  for (const opt of options) {
    const key = normalizeUrgentSpeech(displayOptionLabel(opt));
    if (key) entries.push({ label: opt, key: key });
  }
  for (const e of entries) {
    if (e.key === heard) return e.label;
  }
  const byLen = entries.slice().sort((a, b) => b.key.length - a.key.length);
  for (const e of byLen) {
    if (heard.includes(e.key)) return e.label;
  }
  if (Array.from(heard).length >= 2) {
    for (const e of entries) {
      if (e.key.includes(heard)) return e.label;
    }
  }
  for (let i = 0; i < ORDINAL_WORDS.length && i < entries.length; i++) {
    if (urgentSpeechMatchesAny(said, ORDINAL_WORDS[i])) {
      return entries[i].label;
    }
  }
  return '';
}

export function classifyUrgentCallAnswer(
  said: string,
  options: readonly string[],
  approval: boolean
): UrgentCallReply {
  const trimmed = (said || '').trim();
  const heard = normalizeUrgentSpeech(trimmed);
  if (!heard) return { kind: 'words', value: '' };
  const opt = matchUrgentCallOption(trimmed, options);
  if (opt) return { kind: 'option', value: opt };
  if (approval) {
    if (urgentSpeechMatchesAny(trimmed, DENY_WORDS)) return { kind: 'deny', value: '' };
    if (urgentSpeechMatchesAny(trimmed, ALLOW_WORDS)) return { kind: 'allow', value: '' };
  }
  if (urgentSpeechMatchesAny(trimmed, HANG_UP_WORDS)) return { kind: 'hang_up', value: '' };
  return { kind: 'words', value: trimmed };
}

const STRICT_CONFIRM_WORDS: readonly string[] = ['confirm', '确认', '確認']; // i18n-ignore
const SAFE_GO_TEST_BOOL_FLAGS: readonly string[] = ['-v', '-race', '-short', '-cover'];
const SAFE_GO_TEST_VALUE_FLAGS: readonly string[] = ['-run', '-count', '-timeout'];

/**
 * Exact whole-utterance check for medium-risk spoken confirmations (EN/ZH/JA strict confirm tokens).
 */
export function isStrictConfirmUtterance(said: string): boolean {
  const cleaned = (said || '')
    .trim()
    .replace(/^[.,!?;:，。！？；：\s]+|[.,!?;:，。！？；：\s]+$/gu, '')
    .toLowerCase();
  if (!cleaned) return false;
  return STRICT_CONFIRM_WORDS.includes(cleaned);
}

function parseGoDurationMs(raw: string): number {
  if (!raw) return -1;
  let idx = 0;
  let totalMs = 0;
  while (idx < raw.length) {
    const rest = raw.slice(idx);
    const match = /^(\d+(?:\.\d*)?|\.\d+)(ns|us|ms|s|m|h)/.exec(rest);
    if (!match) return -1;
    const value = Number(match[1]);
    if (!Number.isFinite(value)) return -1;
    const unit = match[2];
    const scale =
      unit === 'ns' ? 1e-6 :
      unit === 'us' ? 1e-3 :
      unit === 'ms' ? 1 :
      unit === 's' ? 1000 :
      unit === 'm' ? 60000 :
      3600000;
    totalMs += value * scale;
    idx += match[0].length;
  }
  return totalMs;
}

function validGoTestFlagValue(name: string, val: string): boolean {
  if (!val || /[\\/\x00\n\r]/.test(val) || val.includes('..')) return false;
  if (name === '-count') {
    if (!/^\d+$/.test(val)) return false;
    const n = Number(val);
    return Number.isInteger(n) && n >= 1 && n <= 100;
  }
  if (name === '-timeout') {
    const ms = parseGoDurationMs(val);
    return ms > 0 && ms <= 3600000;
  }
  if (name === '-run') {
    return !val.startsWith('-');
  }
  return false;
}

function isSafeGoTestPackageArg(pkg: string): boolean {
  if (pkg === '.' || pkg === './...') return true;
  if (!pkg.startsWith('./')) return false;
  const rest = pkg.slice(2);
  if (!rest || /[\\\x00\n\r]/.test(rest)) return false;
  const segments = rest.split('/');
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i];
    if (seg !== '...' && (seg === '' || seg.startsWith('.'))) return false;
  }
  return true;
}

/**
 * Validates whether a permission summary describes a whitelisted read/local-test command eligible
 * for medium-risk voice confirmation (mirrors `server/internal/modules/voice/outbound_call.go`):
 * zero-arg `npm test`, `make test`, `cargo test`, or in-workspace `go test` with safe flags only.
 */
export function isWhitelistedLocalTestCommand(summary: string): boolean {
  const trimmed = (summary || '').trim();
  if (!trimmed || trimmed.length > 260) return false;
  if (!/^[A-Za-z0-9 ._/=:-]+$/.test(trimmed)) return false;
  const normalized = trimmed.replace(/\s+/g, ' ');
  if (normalized === 'npm test' || normalized === 'make test' || normalized === 'cargo test') {
    return true;
  }
  const tokens = normalized.split(' ');
  if (tokens.length < 2 || tokens[0] !== 'go' || tokens[1] !== 'test') return false;
  for (let i = 2; i < tokens.length; i++) {
    const tok = tokens[i];
    if (!tok || tok.startsWith('--')) return false;
    if (tok.startsWith('-')) {
      const eqIdx = tok.indexOf('=');
      const flagName = eqIdx >= 0 ? tok.slice(0, eqIdx) : tok;
      if (SAFE_GO_TEST_BOOL_FLAGS.includes(flagName)) {
        if (eqIdx >= 0) return false;
        continue;
      }
      if (SAFE_GO_TEST_VALUE_FLAGS.includes(flagName)) {
        let val = '';
        if (eqIdx >= 0) {
          val = tok.slice(eqIdx + 1);
        } else {
          if (i + 1 >= tokens.length) return false;
          val = tokens[++i];
        }
        if (!validGoTestFlagValue(flagName, val)) return false;
        continue;
      }
      return false;
    }
    if (!isSafeGoTestPackageArg(tok)) return false;
  }
  return true;
}

/**
 * Classifies an interaction card under the 3-tier outbound call spoken approval policy (`#33495`):
 * - `'low'`: questions
 * - `'medium'`: permission requests running whitelisted local test commands (strict confirm word required)
 * - `'high'`: plans, file writes, deletes, sends, deploys, arbitrary commands (strictly on-screen only)
 */
export function classifyUrgentApprovalTier(card: UrgentCallCardInput | undefined): UrgentCallApprovalTier {
  if (!card) return 'high';
  if (card.kind === 'question') return 'low';
  if (card.kind === 'permission' && isWhitelistedLocalTestCommand(card.summary)) {
    return 'medium';
  }
  return 'high';
}

export function classifyUrgentCallReadBack(said: string): 'confirm' | 'cancel' {
  if (urgentSpeechMatchesAny(said, CANCEL_WORDS)) return 'cancel';
  if (urgentSpeechMatchesAny(said, CONFIRM_WORDS)) return 'confirm';
  return 'cancel';
}

export function isReviewUrgentCall(info: UrgentCallInfo | undefined): boolean {
  return !!info && (info.kind === 'review' || info.review.trim().length > 0);
}

/**
 * Returns true ONLY when a remote `live_calls` `end` list explicitly names a
 * voice call currently owned by THIS device (`here === true && kind === 'voice'`).
 */
export function shouldEndLocalVoiceCall(
  endIds: readonly string[],
  liveCalls: readonly LiveCallRecord[]
): boolean {
  if (endIds.length === 0 || liveCalls.length === 0) return false;
  for (const call of liveCalls) {
    if (call.here && call.kind === 'voice' && endIds.includes(call.id)) {
      return true;
    }
  }
  return false;
}

/**
 * Pure state machine for an answered urgent call session with a mandatory
 * `"confirm"` read-back gate on all approvals, rejections, and card options.
 */
export class UrgentCallStateMachine {
  phase: UrgentCallPhase = 'idle';
  info: UrgentCallInfo | undefined = undefined;
  card: UrgentCallCardInput | undefined = undefined;
  pending: UrgentCallPendingDecision | undefined = undefined;
  lines: UrgentCallTranscriptLine[] = [];
  muted: boolean = false;
  held: boolean = false;
  answeredAtMs: number = 0;
  outcome: string = '';
  threeTierPolicy: boolean = false;
  private nextLineId: number = 1;

  setThreeTierPolicy(enabled: boolean): void {
    this.threeTierPolicy = enabled;
  }

  startRinging(info: UrgentCallInfo): void {
    this.info = info;
    this.phase = 'ringing';
    this.card = undefined;
    this.pending = undefined;
    this.lines = [];
    this.muted = false;
    this.held = false;
    this.answeredAtMs = 0;
    this.outcome = '';
    this.threeTierPolicy = !!info.context_packet;
    this.nextLineId = 1;
  }

  attachCard(card: UrgentCallCardInput | undefined): void {
    if (this.phase === 'ended') {
      this.card = undefined;
      this.pending = undefined;
      return;
    }
    const nextCard = card && card.answerableHere ? card : undefined;
    const sameOptions = !!nextCard &&
      !!this.card &&
      nextCard.options.length === this.card.options.length &&
      nextCard.options.every((opt: string, idx: number) => opt === this.card!.options[idx]);
    const sameCard = !!nextCard &&
      !!this.card &&
      nextCard.id === this.card.id &&
      nextCard.kind === this.card.kind &&
      nextCard.summary === this.card.summary &&
      nextCard.question === this.card.question &&
      sameOptions;
    this.card = nextCard;
    if (!sameCard && this.pending) {
      this.pending = undefined;
      if (this.phase === 'confirming') {
        this.phase = 'listening';
      }
    }
  }

  answer(nowMs: number): void {
    if (this.phase === 'ended') return;
    this.answeredAtMs = nowMs;
    this.phase = 'connecting';
  }

  beginSpeaking(text: string): void {
    if (this.phase === 'ended') return;
    // Preserve `'confirming'` while reading back a pending decision so the UI and confirm gate stay aligned.
    if (!this.pending) {
      this.phase = 'speaking';
    }
    if (text.trim()) this.addLine('persona', text.trim());
  }

  finishSpeaking(): void {
    if (this.phase === 'ended') return;
    this.phase = this.pending ? 'confirming' : 'listening';
  }

  beginListening(): void {
    if (this.phase === 'ended') return;
    this.phase = this.pending ? 'confirming' : 'listening';
  }

  setMuted(on: boolean): void {
    this.muted = on;
  }

  setHeld(on: boolean): void {
    this.held = on;
  }

  addLine(who: 'persona' | 'owner', text: string): UrgentCallTranscriptLine {
    const line: UrgentCallTranscriptLine = { id: this.nextLineId++, who: who, text: text };
    this.lines = this.lines.concat([line]);
    return line;
  }

  /**
   * Builds a pending decision and transitions into mandatory `confirming` phase.
   * Never resolves immediately — requires an explicit `confirm` read-back step.
   */
  offerDecision(reply: UrgentCallReply, fromTap: boolean = false): UrgentCallTurnOutcome {
    if (this.phase === 'ended') {
      this.pending = undefined;
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    const card = this.card;
    if (!card || !card.answerableHere) {
      this.pending = undefined;
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    if (this.threeTierPolicy && !fromTap && classifyUrgentApprovalTier(card) === 'high' &&
      (reply.kind === 'allow' || reply.kind === 'deny' || reply.kind === 'option')) {
      this.pending = undefined;
      return { kind: 'screen_only', prompt: card.summary || card.question, forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    let pending: UrgentCallPendingDecision | undefined = undefined;
    if (reply.kind === 'option' && card.kind === 'question') {
      const answers: Record<string, Object> = {};
      answers[card.question || 'question'] = reply.value;
      const res: Record<string, Object> = {};
      res['answers'] = answers;
      pending = {
        cardId: card.id,
        cardKind: card.kind,
        said: displayOptionLabel(reply.value),
        actionKind: 'option',
        resolution: res
      };
    } else if (reply.kind === 'allow' && card.kind === 'permission') {
      const res: Record<string, Object> = {};
      res['allow'] = true;
      pending = { cardId: card.id, cardKind: card.kind, said: 'Allow', actionKind: 'allow', resolution: res };
    } else if (reply.kind === 'deny' && card.kind === 'permission') {
      const res: Record<string, Object> = {};
      res['allow'] = false;
      pending = { cardId: card.id, cardKind: card.kind, said: 'Deny', actionKind: 'deny', resolution: res };
    } else if (reply.kind === 'allow' && card.kind === 'plan') {
      const res: Record<string, Object> = {};
      res['approve'] = true;
      res['mode'] = 'acceptEdits';
      pending = { cardId: card.id, cardKind: card.kind, said: 'Approve', actionKind: 'allow', resolution: res };
    } else if (reply.kind === 'deny' && card.kind === 'plan') {
      const res: Record<string, Object> = {};
      res['approve'] = false;
      res['feedback'] = '';
      pending = { cardId: card.id, cardKind: card.kind, said: 'Reject', actionKind: 'deny', resolution: res };
    } else if (reply.kind === 'words' && card.kind === 'question' && reply.value.trim().length > 0) {
      const answers: Record<string, Object> = {};
      answers[card.question || 'question'] = reply.value.trim();
      const res: Record<string, Object> = {};
      res['answers'] = answers;
      pending = {
        cardId: card.id,
        cardKind: card.kind,
        said: reply.value.trim(),
        actionKind: 'words',
        resolution: res
      };
    }

    if (!pending) {
      this.pending = undefined;
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    this.pending = pending;
    this.phase = 'confirming';
    return {
      kind: 'confirm_needed',
      prompt: pending.said,
      forwardedText: '',
      resolvedCardId: '',
      resolvedSaid: ''
    };
  }

  /**
   * Handles read-back confirmation (either spoken text or explicit Confirm/Cancel tap).
   */
  handleReadBack(said: string, explicitConfirm?: boolean): UrgentCallTurnOutcome {
    if (this.phase === 'ended') {
      this.pending = undefined;
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    const pending = this.pending;
    const card = this.card;
    if (!pending || !card || !card.answerableHere || pending.cardId !== card.id || pending.cardKind !== card.kind) {
      this.pending = undefined;
      if (this.phase === 'confirming') {
        this.phase = 'listening';
      }
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    const tier = classifyUrgentApprovalTier(card);
    if (this.threeTierPolicy && explicitConfirm === undefined && tier === 'high') {
      if (urgentSpeechMatchesAny(said, CANCEL_WORDS)) {
        this.pending = undefined;
        this.phase = 'listening';
        return { kind: 'cancelled', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
      }
      return { kind: 'screen_only', prompt: card.summary || card.question, forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    const strictMedium = this.threeTierPolicy && explicitConfirm === undefined && tier === 'medium';
    const decision = explicitConfirm === true
      ? 'confirm'
      : explicitConfirm === false
        ? 'cancel'
        : strictMedium
          ? (isStrictConfirmUtterance(said) ? 'confirm' : 'cancel')
          : classifyUrgentCallReadBack(said);
    this.pending = undefined;
    if (decision !== 'confirm') {
      this.phase = 'listening';
      return { kind: 'cancelled', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    this.outcome = pending.said;
    this.card = undefined;
    this.phase = 'listening';
    return {
      kind: 'resolved',
      prompt: '',
      forwardedText: '',
      resolvedCardId: pending.cardId,
      resolution: pending.resolution,
      resolvedSaid: pending.said
    };
  }

  /**
   * Processes one spoken/typed owner turn depending on whether we are awaiting read-back confirmation.
   */
  handleOwnerTurn(said: string): UrgentCallTurnOutcome {
    const trimmed = (said || '').trim();
    if (!trimmed || this.phase === 'ended') {
      return { kind: 'noop', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    this.addLine('owner', trimmed);
    if (this.pending) {
      return this.handleReadBack(trimmed);
    }
    const card = this.card;
    if (!card || !card.answerableHere) {
      const reply = classifyUrgentCallAnswer(trimmed, [], false);
      if (reply.kind === 'hang_up') {
        return { kind: 'hang_up', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
      }
      if (!this.outcome) this.outcome = trimmed;
      return { kind: 'forward_text', prompt: '', forwardedText: trimmed, resolvedCardId: '', resolvedSaid: '' };
    }
    const approval = card.kind === 'permission' || card.kind === 'plan';
    const reply = classifyUrgentCallAnswer(trimmed, card.options, approval);
    if (reply.kind === 'hang_up') {
      return { kind: 'hang_up', prompt: '', forwardedText: '', resolvedCardId: '', resolvedSaid: '' };
    }
    const offered = this.offerDecision(reply, false);
    if (offered.kind === 'confirm_needed' || offered.kind === 'screen_only') {
      return offered;
    }
    if (!this.outcome) this.outcome = trimmed;
    return { kind: 'forward_text', prompt: '', forwardedText: trimmed, resolvedCardId: '', resolvedSaid: '' };
  }

  formatTranscript(youLabel: string = 'You'): string {
    return this.lines
      .map((line: UrgentCallTranscriptLine) => (line.who === 'persona' ? 'Persona' : youLabel) + ': ' + line.text)
      .join('\n');
  }

  end(nowMs: number, youLabel: string = 'You'): Record<string, Object> {
    this.phase = 'ended';
    this.card = undefined;
    this.pending = undefined;
    const elapsedSec = this.answeredAtMs > 0
      ? Math.max(0, Math.floor((nowMs - this.answeredAtMs) / 1000))
      : 0;
    return buildUrgentCallStateBody(
      'ended',
      elapsedSec,
      this.outcome,
      this.formatTranscript(youLabel)
    );
  }
}
