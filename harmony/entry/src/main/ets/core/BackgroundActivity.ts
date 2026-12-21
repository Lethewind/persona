import { classifyTranscriptRoundForDetach, roundPassesOptInDetachSafety } from './MainChatBackgroundDetach.ts';
import type { ActivePendingSignals, MainChatDetachCategory } from './MainChatBackgroundDetach.ts';
export { activePendingSignalsKey, BackgroundSeenStore, buildBackgroundSeenRequest, compareIsoNano, maxIsoNano, normalizeTimestampToIso, parseBackgroundSeen, roundPassesOptInDetachSafety } from './MainChatBackgroundDetach.ts';
export type { ActivePendingSignals, BackgroundSeenState, MainChatDetachCategory } from './MainChatBackgroundDetach.ts';
import { supervisionInput, supervisionRun } from './SupervisionActivity.ts';
import type { SupervisionActivity } from './SupervisionActivity.ts';
import type { JsonObject, JsonValue, TranscriptItem } from './Domain';
import { legacyContextTag, legacyProduct } from './WireCompatibility.ts';
import { sanitizeMarkdownForSpeech } from './ReplySpeechText.ts';
import { isNoopReviewReceipt, parseInternalCardReviewItem } from './InternalCardReview.ts';
import { projectUnifiedBackgroundGroups, summarizeUnifiedBackground, resolveToolCall, taskReviewEscalatedToOwner } from './UnifiedBackgroundFold.ts';
import type { UnifiedBackgroundGroup, UnifiedBackgroundSummaryView } from './UnifiedBackgroundFold.ts';
export * from './InternalCardReview.ts';
export { summarizeUnifiedBackground, summarizeServerBackgroundFold, unifiedCategoryLabelKey, isServerBackgroundFold, BackgroundExpansionGeneration, selectStandaloneServerFolds } from './UnifiedBackgroundFold.ts';
export type { UnifiedBackgroundGroup, UnifiedBackgroundSummaryView, UnifiedCategoryView } from './UnifiedBackgroundFold.ts';

/**
 * Phase 4C unified heterogeneous projection over the same transcript the audit sheet reads.
 * Segments on real user boundaries and coalesces every non-user background round into one group per
 * interval, applying the fail-visible rules (active cards / terminal errors / owner / live tail).
 */
export function unifiedBackgroundGroups(
  items: readonly TranscriptItem[], running: boolean, active?: ActivePendingSignals
): UnifiedBackgroundGroup[] {
  return projectUnifiedBackgroundGroups(items, { running, active });
}

/** Compact total + category-breakdown view model for the single summary fold row. */
export function unifiedBackgroundSummary(groups: readonly UnifiedBackgroundGroup[]): UnifiedBackgroundSummaryView {
  return summarizeUnifiedBackground(groups);
}

export interface AuditTime {
  readonly at: number;
  readonly nanosWithinMs: number;
}

export interface BackgroundRound {
  readonly id: string;
  readonly start: AuditTime;
  readonly until?: AuditTime;
  readonly items: readonly TranscriptItem[];
  readonly summary?: BackgroundSummary;
  readonly supervisionActivity?: SupervisionActivity;
  readonly sourceKind?: string;
  readonly sourceTitle?: string;
  readonly internalCardReviewSource?: string;
  readonly detachCategory?: MainChatDetachCategory;
}

export interface BackgroundSummary {
  readonly text: string;
  readonly verdict?: string;
  readonly round?: number;
}

export interface BackgroundProjection {
  readonly timeline: readonly TranscriptItem[];
  readonly rounds: readonly BackgroundRound[];
}

function object(value: JsonValue | undefined): JsonObject | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as JsonObject : undefined;
}

function parsed(text: string): JsonObject | undefined {
  try { return object(JSON.parse(text) as JsonValue); }
  catch { return undefined; }
}

function visibilityTool(raw: JsonValue | undefined): string {
  if (typeof raw !== 'string') return '';
  const single = new RegExp('^mcp_(?:persona|' + legacyProduct + ')(?:_[0-9a-f]{8,16})?_([a-z][a-z0-9_]*)$', 'i').exec(raw);
  if (single) return single[1];
  if (!raw.startsWith('mcp__')) return raw;
  return new RegExp('^mcp__(?:plugin_)?(?:persona|' + legacyProduct + ')__([a-z][a-z0-9_]*)$').exec(raw)?.[1] || '';
}

// Compare Go's RFC3339Nano timestamps without storing epoch nanoseconds in a JavaScript number.
export function auditTime(stamp: string | number): AuditTime {
  if (typeof stamp === 'number') return { at: stamp < 100000000000 ? stamp * 1000 : stamp, nanosWithinMs: 0 };
  const fraction = /\.(\d{1,9})(Z|[+-]\d\d:\d\d)$/.exec(stamp);
  if (!fraction) return { at: Date.parse(stamp), nanosWithinMs: 0 };
  const digits = fraction[1].padEnd(9, '0');
  const millis = stamp.slice(0, stamp.indexOf('.')) + '.' + digits.slice(0, 3) + fraction[2];
  return { at: Date.parse(millis), nanosWithinMs: Number(digits.slice(3)) };
}

export function compareAuditTime(left: AuditTime, right: AuditTime): number {
  const leftFinite = Number.isFinite(left.at), rightFinite = Number.isFinite(right.at);
  if (leftFinite !== rightFinite) return leftFinite ? -1 : 1;
  return leftFinite ? left.at - right.at || left.nanosWithinMs - right.nanosWithinMs : 0;
}

function timeOf(item: TranscriptItem): AuditTime {
  const stamp = item.ts;
  return auditTime(typeof stamp === 'number' || typeof stamp === 'string' ? stamp : NaN);
}

const leadingContext = new RegExp('^\\s*<(persona-context|' + legacyContextTag + ')\\b([^>]*)>([\\s\\S]*?)<\\/\\1>\\s*');

/** A message-source block can explicitly identify a user's own pasted content. */
function persistedSource(text: string): JsonObject | null | undefined {
  let rest = text;
  for (;;) {
    const context = leadingContext.exec(rest);
    if (!context) return undefined;
    if (/\bkind="message-source"/.test(context[2])) {
      const source = parsed(context[3]);
      const author = source?.author;
      return source && typeof source.kind === 'string' && author !== 'user' &&
        (author === undefined || typeof author === 'string') ? source : null;
    }
    rest = rest.slice(context[0].length);
  }
}

const answerHeader = /^🔔 你 \d{2}-\d{2} \d{2}:\d{2} 用 ask_user 问过用户（wait: false，当时没有等回答）：$/u; // i18n-ignore: canonical ask_later prompt
const answerMarker = '用户在卡片上回答了：\n'; // i18n-ignore: canonical ask_later prompt
const answerNext = '照用户的回答接着做，做了什么、还要用户做什么，简短告诉用户。'; // i18n-ignore: canonical ask_later prompt
const answerPartial = '当时问了几个问题，上面没列出的用户没有答，需要的话再问（ask_user）。'; // i18n-ignore: canonical ask_later prompt
const answerFooter = '（这是 Persona 的通知，不是用户在这里发的消息。）'; // i18n-ignore: canonical ask_later prompt
const answerRetry = new Set([
  "The previous turn left this card unhandled. Take action in this turn. Check whether the user's choice was already carried out before proceeding, and tell the user the result.",
  '上一个回合没有处理这张卡片。请在本回合处理。先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。', // i18n-ignore: canonical card_wake_retry prompt
  '前のターンでこのカードが処理されませんでした。このターンで対応してください。ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。', // i18n-ignore: canonical card_wake_retry prompt
]);
const relayID = /^segment-once:relay-[a-f0-9]{24}(?:-retry)?$/;

function answerBullets(text: string): string[] {
  if (!text.startsWith('- ')) return [];
  const bullets = text.slice(2).split('\n- ');
  return bullets.every(entry => !/\n(?! {6})/.test(entry)) ? bullets : [];
}

/** Recognize the complete owner answer receipt in a trusted Persona notice from an older hub. */
function historicalCardAnswer(item: TranscriptItem, persisted: JsonObject | null | undefined): boolean {
  const clientId = item.client_msg_id;
  if (item.from || persisted === null || (clientId && (typeof clientId !== 'string' || !relayID.test(clientId)))) return false;
  let body = item.text || '';
  for (let prefix = leadingContext.exec(body); prefix; prefix = leadingContext.exec(body)) {
    body = body.slice(prefix[0].length);
  }
  const sections = body.trim().split('\n\n');
  if (answerRetry.has(sections[0])) sections.shift();
  if (sections.length !== 4) return false;
  const [questions, answers, next, footer] = sections;
  const headerEnd = questions.indexOf('\n');
  if (headerEnd < 0 || !answerHeader.test(questions.slice(0, headerEnd)) ||
      !answerBullets(questions.slice(headerEnd + 1)).length || footer !== answerFooter ||
      (next !== answerNext && next !== answerNext + answerPartial) || !answers.startsWith(answerMarker)) return false;
  const choices = answerBullets(answers.slice(answerMarker.length));
  return choices.length > 0 && choices.every(choice => choice.includes(' → '));
}

function backgroundInput(item: TranscriptItem): boolean {
  if (item.role !== 'user' || item.kind !== 'text') return false;
  const body = item.text || '';
  const explicit = object(item.source);
  const persisted = persistedSource(body);
  const clientId = item.client_msg_id;
  const hasRelayID = typeof clientId === 'string' && relayID.test(clientId);
  const source = explicit || ((!item.client_msg_id || hasRelayID) && !item.from ? persisted : undefined);
  const injected = object(item.injected);
  if (source?.owner_subscribed === true || source?.owner_quoted === true) return false;
  if (source?.kind === 'notice' && source.title === 'Persona' && historicalCardAnswer(item, persisted)) return false;
  if (injected?.kind === 'task_notice') return false;
  if (source?.kind === 'conversation' || source?.kind === 'patrol' || source?.kind === 'notice') return true;
  if (source?.kind === 'followup') {
    return injected?.state !== 'limit_continue' && injected?.state !== 'wake' && typeof source.title === 'string' && !!source.title.trim();
  }
  if (persisted === null) return false;
  if (injected?.state === 'supervise') return true;
  if (injected?.kind === 'followup' && injected.state !== 'limit_continue' && injected.state !== 'wake') {
    return injected.state === 'daily' || injected.state === 'interval' || !!injected.detail || !!injected.line;
  }
  if (item.client_msg_id || item.from) return false;
  // A legacy supervision input has both the exact heading and the Hub's notice marker.
  return /^📋 督办：你派出去的任务有 \d+ 个要你处理(?:\r?\n|$)/.test(body) && body.includes('这是 Persona 的督办消息');
}

function inputBoundary(item: TranscriptItem, previous?: TranscriptItem): boolean {
  if (item.role !== 'user' || item.tool_use_id || item.toolUseId) return false;
  return item.kind === 'text' || item.wake === true || (item.kind === 'image' && previous?.seq !== item.seq);
}

function completedSilent(items: readonly TranscriptItem[], results: ReadonlyMap<string, TranscriptItem>): boolean {
  let silent = false;
  for (const item of items) {
    const input = object(item.injected);
    if (item.supervision_user || item.fold?.supervision_user || (input?.state === 'supervise' && input.level === 'user')) return false;
    if (item.role === 'user' && !item.client_msg_id && !item.from && /^\s*<persona-supervision level="user"\s*\/>\s*$/m.test(item.text || '')) return false;
    if (item.kind !== 'tool_use') continue;
    const id = item.tool_use_id || item.toolUseId;
    const result = id ? results.get(id) : undefined;
    if (!result || result.is_error === true) continue;
    const name = visibilityTool(item.tool_name);
    const call = resolveToolCall(item);
    if (name === 'notify_user' || name === 'ask_user') return false;
    if (call.name === 'task_review') {
      // Plan A (#36137): an autonomous accepted closeout is background even without a background marker; only an
      // owner-confirming user_check, an explicit needs_user verdict or a server-escalated parked/rework receipt vetoes.
      const verdict = call.input?.verdict;
      if (verdict === 'needs_user') return false;
      if (verdict === 'accepted') {
        if (call.input?.user_check === true) return false;
      } else if (verdict === 'parked' || verdict === 'rework') {
        if (taskReviewEscalatedToOwner(result?.text)) return false;
      } else if (!call.input) {
        return false;
      }
    }
    if (name === 'supervision_finish') {
      if (isNoopReviewReceipt(result)) continue;
      const visibility = parsed(result.text || '')?.visibility;
      if (visibility === 'user') return false;
      if (visibility === 'silent') silent = true;
    }
  }
  return silent;
}

const summaryContexts = new RegExp('<(persona-context|' + legacyContextTag + ')\\b[^>]*>[\\s\\S]*?<\\/\\1>', 'g');

function summaryText(raw: JsonValue | undefined): string {
  if (typeof raw !== 'string') return '';
  const text = sanitizeMarkdownForSpeech(raw.replace(summaryContexts, ' ')).replace(/\s+/g, ' ')
    .trim().replace(/^(?:🔔|⏰|⚠️)\s*/u, '');
  const points = Array.from(text);
  return points.length > 96 ? points.slice(0, 95).join('').trimEnd() + '…' : text;
}

function backgroundSummary(items: readonly TranscriptItem[], results: ReadonlyMap<string, TranscriptItem>,
  sourceTitle: string | undefined): BackgroundSummary | undefined {
  let review: BackgroundSummary | undefined;
  for (let i = items.length - 1; i >= 0; i--) {
    const use = items[i];
    if (use.kind !== 'tool_use') continue;
    const result = results.get(use.tool_use_id || use.toolUseId || '');
    if (result?.is_error === true) continue;
    const text = result?.text || '';
    const receipt = parsed(text.slice(text.indexOf('{'), text.lastIndexOf('}') + 1));
    const args = object(use.tool_input);
    const tool = visibilityTool(use.tool_name);
    if (tool === 'supervision_finish') {
      const summary = summaryText(receipt?.summary) || summaryText(args?.summary);
      if (summary) return { text: summary };
    }
    if (tool === 'task_review' && result && !review) {
      const verdict = args?.verdict;
      const title = summaryText(receipt?.task_title ?? receipt?.title ?? args?.task_title);
      if (typeof verdict === 'string' && ['accepted', 'rework', 'needs_user', 'cancelled'].includes(verdict) && title) {
        const round = receipt?.round ?? args?.round;
        review = { text: title, verdict, round: typeof round === 'number' && Number.isInteger(round) && round > 0 ? round : undefined };
      }
    }
  }
  if (review) return review;
  for (let i = items.length - 1; i >= 0; i--) {
    const injected = object(items[i].injected);
    if (!injected || injected.state === 'supervise') continue;
    for (const candidate of [injected.line, injected.title]) {
      const text = summaryText(candidate);
      if (text && text !== sourceTitle) return { text };
    }
  }
  const answer = [...items].reverse().find(item => item.role === 'assistant' && item.kind === 'text' && !item.narration);
  const text = summaryText(answer?.text);
  return text ? { text } : undefined;
}

/** Only a completed, unpromoted round leaves Main. Results may arrive on a later history page. */
export function splitBackgroundRounds(
  items: readonly TranscriptItem[],
  running: boolean,
  collaborationRoles: boolean = false,
  detachMainBackground: boolean = false,
  activeSignals?: ActivePendingSignals
): BackgroundProjection {
  const results = new Map<string, TranscriptItem>();
  for (const item of items) {
    const id = item.tool_use_id || item.toolUseId;
    if (item.kind === 'tool_result' && id) results.set(id, item);
  }
  const rounds: BackgroundRound[] = [];
  const timeline: TranscriptItem[] = [];
  let start = 0;
  function append(end: number): void {
    if (end <= start) return;
    const input = items[start];
    const group = items.slice(start, end);
    const supervision = supervisionInput(input, collaborationRoles);
    const optInSafe = !detachMainBackground || roundPassesOptInDetachSafety(group, running, end === items.length, activeSignals);
    const legacyEligible = optInSafe && (!running || end < items.length) && (supervision || backgroundInput(input)) && completedSilent(group, results);
    const detachCategory: MainChatDetachCategory = optInSafe && !legacyEligible && detachMainBackground
      ? classifyTranscriptRoundForDetach(group, running, end === items.length, undefined, activeSignals)
      : '';
    if (legacyEligible || detachCategory !== '') {
      const source = object(input.source) || persistedSource(input.text || '');
      const injected = object(input.injected);
      const rawTitle = summaryText(source?.title ?? injected?.title);
      const sourceTitle = rawTitle && !['Persona', 'Supervision'].includes(rawTitle) ? rawTitle : undefined;
      const sourceKind = typeof source?.kind === 'string' ? source.kind : injected?.state === 'supervise' ? 'supervision' : undefined;
      const cardReview = parseInternalCardReviewItem(input);
      rounds.push({ id: input.id, start: timeOf(input), until: end < items.length ? timeOf(items[end]) : undefined,
        items: group, sourceKind, sourceTitle, internalCardReviewSource: cardReview ? cardReview.source : undefined,
        detachCategory: detachCategory !== '' ? detachCategory : undefined,
        summary: backgroundSummary(group, results, sourceTitle),
        ...(supervision ? { supervisionActivity: { ...supervision, ...supervisionRun(group, false) } } : {}) });
    } else {
      for (const item of group) timeline.push(item);
    }
  }
  for (let i = 1; i < items.length; i++) {
    if (inputBoundary(items[i], items[i - 1])) { append(i); start = i; }
  }
  append(items.length);
  return { timeline, rounds };
}

export function activityFeedRound(rounds: readonly BackgroundRound[], kind: string, time: number | AuditTime): string {
  if (!['task', 'routed', 'answered'].includes(kind) || !Number.isFinite(typeof time === 'number' ? time : time.at)) return '';
  // A caller with only milliseconds retains millisecond boundaries; the audit sheet has both wire instants.
  const compare = (edge: AuditTime): number => typeof time === 'number' ? time - edge.at : compareAuditTime(time, edge);
  return rounds.find(round => Number.isFinite(round.start.at) && compare(round.start) >= 0 &&
    (!round.until || !Number.isFinite(round.until.at) || compare(round.until) < 0))?.id || '';
}
