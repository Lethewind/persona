// Shared card-actions contract, recorded-round helpers, D4 card folding, and outward-safe Markdown
// (parity with spec/fixtures/card-actions, spec/fixtures/inbox-offers, CardActions.swift, OutwardMarkdown.swift, issues 24195/24222/24485/24745/25490/25534).
// Intentionally avoids importing `.ets` (forbidden in pure `.ts` by ArkTS) and avoids redeclaring generated
// wire schema types from `CardActionsWire.ets` (`PendingCard`, `PendingCardAction`, `PendingCardActionKey`, `PendingCardClass`).

export type CardContractClass = 'answer' | 'approve' | 'confirm_send' | 'tell';
export type CardContractActionKey =
  | 'later'
  | 'dismiss'
  | 'ask_in_main'
  | 'ask_in_direction'
  | 'skip'
  | 'hand_back'
  | 'write_other';

export interface DeclaredCardActionItem {
  readonly key: CardContractActionKey;
  readonly disabled?: boolean;
  readonly target?: string;
}

export interface DeclaredPendingCard {
  readonly cardClass?: CardContractClass;
  readonly actions: DeclaredCardActionItem[];
}

export interface CardActionState {
  readonly disabled: boolean;
}

export interface AgentCardActions {
  readonly skip?: CardActionState;
  readonly handBack?: CardActionState;
  readonly writeOther?: CardActionState;
  readonly isReadOnlyHeld: boolean;
}

export interface DecisionCardActions {
  readonly later?: CardActionState;
  readonly dismiss?: CardActionState;
  readonly askInMain?: CardActionState;
  readonly askInDirection?: CardActionState;
  readonly askInDirectionTarget?: string;
  readonly writeOther?: CardActionState;
  readonly isBlockedRound: boolean;
}

export interface ReplyDraftCardActions {
  readonly later?: CardActionState;
  readonly dismiss?: CardActionState;
}

export interface WriteBackCardActions {
  readonly later?: CardActionState;
  readonly dismiss?: CardActionState;
  readonly canConfirm: boolean;
  readonly canEdit: boolean;
  readonly canReject: boolean;
  readonly canInstruct: boolean;
}

export interface AgentCardInput {
  readonly card?: Object | null;
  readonly kind: string;
  readonly toolName?: string;
  readonly supervisorHeld?: boolean;
  readonly localOnly?: boolean;
  readonly canCancel?: boolean;
  readonly noHandBack?: boolean;
  readonly canHandBackLegacy?: boolean;
  readonly canApprove?: boolean;
}

export interface DecisionCardInput {
  readonly card?: Object | null;
  readonly inTray: boolean;
  readonly offeredBefore?: boolean;
  readonly hasOptions?: boolean;
  readonly hasDecisionReview?: boolean;
  readonly dismissalId?: string;
  readonly sameRoundDismissed?: boolean;
  readonly isVerification?: boolean;
  readonly isWithoutAsk?: boolean;
  readonly expired?: boolean;
  readonly done?: boolean;
  readonly canApprove?: boolean;
  readonly delivery?: string;
  readonly chosen?: string;
  readonly blockerRecorded?: boolean;
  readonly blockerChoice?: string;
}

export interface ReplyDraftCardInput {
  readonly card?: Object | null;
}

export interface WriteBackCardInput {
  readonly card?: Object | null;
  readonly offers?: Object | null;
  readonly kind?: string;
  readonly handback?: boolean;
}

export interface BlockedDecisionInfo {
  readonly blocked: boolean;
  readonly chosen: string;
}

export type RecordedDeliveryStage = 'accepted' | 'pending' | 'recorded';

export interface QuestionHeadingInput {
  readonly kind: string;
  readonly toolName?: string;
  readonly agent?: string;
  readonly agentLabel?: string;
  readonly sessionAgentLabel?: string;
  readonly sessionLauncher?: string;
  readonly taskAgentLabel?: string;
}

export interface QuestionHeadingResolution {
  readonly isClaude: boolean;
  readonly isPersona: boolean;
  readonly agentDisplay: string;
}

export interface FoldCardOptions {
  readonly maxLines?: number;
  readonly fromTail?: boolean;
  readonly collapseBlankLines?: boolean;
}

export interface FoldCardResult {
  readonly text: string;
  readonly truncated: boolean;
  readonly totalLines: number;
  readonly omittedLines: number;
}

const KNOWN_CARD_CLASSES: readonly string[] = ['answer', 'approve', 'confirm_send', 'tell'];
const KNOWN_ACTION_KEYS: readonly string[] = [
  'later',
  'dismiss',
  'ask_in_main',
  'ask_in_direction',
  'skip',
  'hand_back',
  'write_other'
];

export const CLAUDE_QUESTION_TOOL = 'AskUserQuestion';
export const PERSONA_ASK_USER_TOOL = 'ask_user';
export const PERSONA_TOOL_LOOP_TOOL = 'persona_tool_loop';
export const PERSONA_TRIAGE_TOOL = 'persona_triage';
export const PERSONA_SESSION_REVIEW_TOOL = 'persona_session_review';
export const COMMAND_INPUT_TOOL = 'command_input';

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function readStr(rec: Record<string, Object> | undefined, key: string): string {
  if (!rec) return '';
  const raw = rec[key];
  return typeof raw === 'string' ? raw : '';
}

function readBool(rec: Record<string, Object> | undefined, key: string): boolean {
  if (!rec) return false;
  return rec[key] === true;
}

function isKnownCardClass(value: string): boolean {
  for (let i = 0; i < KNOWN_CARD_CLASSES.length; i++) {
    if (KNOWN_CARD_CLASSES[i] === value) return true;
  }
  return false;
}

function isKnownActionKey(value: string): boolean {
  for (let i = 0; i < KNOWN_ACTION_KEYS.length; i++) {
    if (KNOWN_ACTION_KEYS[i] === value) return true;
  }
  return false;
}

/**
 * Parse a Hub-declared `card: { card_class?, actions? }` payload.
 * Returns `undefined` when absent or containing any unknown class/key so clients fall back cleanly.
 */
export function declaredCardActions(rawCard?: Object | null): DeclaredPendingCard | undefined {
  const card = asRecord(rawCard);
  if (!card) return undefined;
  const hasClass = card['card_class'] !== undefined && card['card_class'] !== null;
  const hasActions = card['actions'] !== undefined && card['actions'] !== null;
  if (!hasClass && !hasActions) return undefined;

  let cardClass: CardContractClass | undefined = undefined;
  if (hasClass) {
    if (typeof card['card_class'] !== 'string') return undefined;
    const cls = card['card_class'] as string;
    if (!isKnownCardClass(cls)) return undefined;
    cardClass = cls as CardContractClass;
  }

  const parsedActions: DeclaredCardActionItem[] = [];
  if (hasActions) {
    const rawActions = card['actions'];
    if (!Array.isArray(rawActions)) return undefined;
    const list = rawActions as Object[];
    for (let i = 0; i < list.length; i++) {
      const entry = asRecord(list[i]);
      if (!entry) return undefined;
      const key = readStr(entry, 'key');
      if (!key || !isKnownActionKey(key)) return undefined;
      const target = readStr(entry, 'target');
      parsedActions.push({
        key: key as CardContractActionKey,
        disabled: readBool(entry, 'disabled'),
        target: target || undefined
      });
    }
  }
  return { cardClass, actions: parsedActions };
}

function findDeclaredActionItem(
  actions: readonly DeclaredCardActionItem[],
  key: CardContractActionKey
): DeclaredCardActionItem | undefined {
  for (let i = 0; i < actions.length; i++) {
    if (actions[i].key === key) {
      return actions[i];
    }
  }
  return undefined;
}

function findDeclaredAction(actions: readonly DeclaredCardActionItem[], key: CardContractActionKey): CardActionState | undefined {
  const item = findDeclaredActionItem(actions, key);
  return item ? { disabled: !!item.disabled } : undefined;
}

function enabledAction(): CardActionState {
  return { disabled: false };
}

/** Resolve secondary actions for an Agent Interaction card. */
export function resolveAgentCardActions(input: AgentCardInput): AgentCardActions {
  const held = input.supervisorHeld === true;
  if (held) {
    return {
      skip: undefined,
      handBack: undefined,
      writeOther: undefined,
      isReadOnlyHeld: true
    };
  }
  if (input.kind === 'call_screen') {
    return {
      skip: undefined,
      handBack: undefined,
      writeOther: undefined,
      isReadOnlyHeld: false
    };
  }
  const localOnly = input.localOnly === true;
  const tool = (input.toolName || '').trim();
  const isAskUser = tool === PERSONA_ASK_USER_TOOL || tool.endsWith('__ask_user');
  const isToolLoop = tool === PERSONA_TOOL_LOOP_TOOL || tool.endsWith('__tool_loop');
  const isTriage = tool === PERSONA_TRIAGE_TOOL || tool.endsWith('__triage');
  const isReview = tool === PERSONA_SESSION_REVIEW_TOOL || tool.endsWith('__session_review');
  const canApprove = input.canApprove !== false;
  const noHandBack = input.noHandBack === true || isAskUser;

  const declared = declaredCardActions(input.card);
  if (declared) {
    const skip = localOnly ? undefined : findDeclaredAction(declared.actions, 'skip');
    const declaredHandBack = findDeclaredAction(declared.actions, 'hand_back');
    const handBack = noHandBack ? undefined : declaredHandBack;
    const declaredWriteOther = findDeclaredAction(declared.actions, 'write_other');
    const writeOther = (localOnly || (isTriage && !canApprove)) ? undefined : declaredWriteOther;
    return {
      skip,
      handBack,
      writeOther,
      isReadOnlyHeld: false
    };
  }

  const isQuestion = input.kind === 'question';
  const skip = isQuestion && input.canCancel === true && !localOnly ? enabledAction() : undefined;
  const legacyHandBackAllowed = input.canHandBackLegacy !== false && !noHandBack &&
    tool !== 'secret_run' && tool !== 'secret_handoff' && !isTriage && !isReview && tool !== 'message_send';
  const handBack = legacyHandBackAllowed ? enabledAction() : undefined;
  const writeOther = isQuestion && !localOnly && !isToolLoop && !isReview && !(isTriage && !canApprove)
    ? enabledAction()
    : undefined;

  return {
    skip,
    handBack,
    writeOther,
    isReadOnlyHeld: false
  };
}

/** Resolve secondary actions for a task decision ask (`todo.ask`). */
export function resolveDecisionCardActions(input: DecisionCardInput): DecisionCardActions {
  const blockedInfo = resolveBlockedDecisionRound(
    input.delivery,
    input.chosen,
    input.blockerRecorded,
    input.blockerChoice
  );
  if (input.isWithoutAsk) {
    return {
      later: undefined,
      dismiss: undefined,
      askInMain: undefined,
      writeOther: undefined,
      isBlockedRound: blockedInfo.blocked
    };
  }

  const inTray = input.inTray === true;
  const hasOptions = input.hasOptions !== false;
  const canApprove = input.canApprove !== false;
  const declared = declaredCardActions(input.card);

  if (declared) {
    const rawLater = findDeclaredAction(declared.actions, 'later');
    const rawDismiss = findDeclaredAction(declared.actions, 'dismiss');
    const rawAskInMain = findDeclaredAction(declared.actions, 'ask_in_main');
    const rawAskInDir = findDeclaredActionItem(declared.actions, 'ask_in_direction');
    const rawWriteOther = findDeclaredAction(declared.actions, 'write_other');

    const later = inTray && rawLater ? enabledAction() : undefined;
    const dismiss = inTray && rawDismiss
      ? { disabled: blockedInfo.blocked ? false : rawDismiss.disabled }
      : undefined;
    const askInMain = hasOptions && !blockedInfo.blocked ? rawAskInMain : undefined;
    const askInDirTarget = rawAskInDir && rawAskInDir.target ? rawAskInDir.target.trim() : '';
    const askInDirection = hasOptions && !blockedInfo.blocked && rawAskInDir && askInDirTarget
      ? { disabled: !!rawAskInDir.disabled }
      : undefined;
    const writeOther = hasOptions && canApprove && !blockedInfo.blocked ? rawWriteOther : undefined;

    return {
      later,
      dismiss,
      askInMain,
      askInDirection,
      askInDirectionTarget: askInDirection ? askInDirTarget : undefined,
      writeOther,
      isBlockedRound: blockedInfo.blocked
    };
  }

  if (input.isVerification) {
    return {
      later: inTray ? enabledAction() : undefined,
      dismiss: inTray ? { disabled: true } : undefined,
      askInMain: undefined,
      writeOther: undefined,
      isBlockedRound: blockedInfo.blocked
    };
  }

  const offeredBefore = input.offeredBefore !== false;
  const aside = inTray && offeredBefore;
  const expired = input.expired === true;
  const inactive = input.done === true || expired;
  const dismissDisabled = blockedInfo.blocked ? false : (inactive || !input.hasDecisionReview);

  return {
    later: aside ? enabledAction() : undefined,
    dismiss: aside ? { disabled: dismissDisabled } : undefined,
    askInMain: !inactive && input.hasDecisionReview === true && hasOptions && !input.sameRoundDismissed && !blockedInfo.blocked
      ? enabledAction()
      : undefined,
    writeOther: !expired && hasOptions && canApprove && !blockedInfo.blocked ? enabledAction() : undefined,
    isBlockedRound: blockedInfo.blocked
  };
}

/** Resolve Put It Aside actions for a `reply_draft` message card. */
export function resolveReplyDraftCardActions(input: ReplyDraftCardInput): ReplyDraftCardActions {
  const declared = declaredCardActions(input.card);
  if (declared) {
    return {
      later: findDeclaredAction(declared.actions, 'later'),
      dismiss: findDeclaredAction(declared.actions, 'dismiss')
    };
  }
  return {
    later: enabledAction(),
    dismiss: enabledAction()
  };
}

/**
 * Resolve action capabilities for an inbox offer / `write_back` card using `card.actions` and `offers.actions`
 * (spec/fixtures/inbox-offers/suggestions.json + spec/fixtures/card-actions/cases.json#write-back).
 */
export function resolveWriteBackCardActions(input: WriteBackCardInput): WriteBackCardActions {
  const offersRec = asRecord(input.offers);
  const rawOfferActions = offersRec && Array.isArray(offersRec['actions'])
    ? (offersRec['actions'] as Object[])
    : undefined;

  let canConfirm = true;
  let canEdit = false;
  let canReject = true;
  let canInstruct = true;
  let offersLater = true;

  if (rawOfferActions) {
    const keys: string[] = [];
    for (let i = 0; i < rawOfferActions.length; i++) {
      if (typeof rawOfferActions[i] === 'string') {
        keys.push(rawOfferActions[i] as string);
      }
    }
    canConfirm = keys.includes('confirm');
    canEdit = keys.includes('edit');
    canReject = keys.includes('reject');
    canInstruct = keys.includes('instruct');
    offersLater = keys.includes('later');
  } else {
    const kind = (input.kind || '').trim();
    const handback = input.handback === true;
    if (handback) {
      canEdit = kind === 'reply' || kind === 'agent' || kind === 'handoff' || kind === 'conclusion';
    } else {
      canEdit = kind === 'reply' || kind === 'agent' || kind === 'handoff';
    }
  }

  const declared = declaredCardActions(input.card);
  if (declared) {
    return {
      later: findDeclaredAction(declared.actions, 'later'),
      dismiss: findDeclaredAction(declared.actions, 'dismiss'),
      canConfirm,
      canEdit,
      canReject,
      canInstruct
    };
  }

  return {
    later: offersLater ? enabledAction() : undefined,
    dismiss: undefined,
    canConfirm,
    canEdit,
    canReject,
    canInstruct
  };
}

/** Inspect whether a task decision round is in `delivery: 'blocked'` state with a recorded `chosen` answer, or just received a recorded refusal. */
export function resolveBlockedDecisionRound(
  delivery?: string,
  chosen?: string,
  blockerRecorded?: boolean,
  blockerChoice?: string
): BlockedDecisionInfo {
  const d = (delivery || '').trim();
  const c = (chosen || '').trim();
  if (d === 'blocked' && c.length > 0) {
    return { blocked: true, chosen: c };
  }
  const kept = blockerRecorded === true ? (blockerChoice || '').trim() : '';
  return {
    blocked: kept.length > 0,
    chosen: kept || c
  };
}

/** Extract the kept option on a blocked decision round (persisted `delivery === 'blocked' + chosen`, or immediate 423/409 refusal). */
export function blockedDecisionChoice(
  ask: Object | null | undefined,
  blocker?: { readonly recorded?: boolean; readonly choice?: string; readonly round?: string },
  currentRound?: string
): string {
  const rec = ask && typeof ask === 'object' && !Array.isArray(ask) ? (ask as Record<string, Object>) : null;
  const delivery = typeof rec?.['delivery'] === 'string' ? (rec['delivery'] as string).trim() : '';
  const chosen = typeof rec?.['chosen'] === 'string' ? (rec['chosen'] as string).trim() : '';
  if (delivery === 'blocked' && chosen) return chosen;
  if (!blocker?.recorded) return '';
  const askRound = typeof rec?.['asked_at'] === 'string' ? (rec['asked_at'] as string).trim() : '';
  const targetRound = (currentRound ?? askRound).trim();
  if (blocker.round && targetRound && blocker.round !== targetRound) return '';
  return (blocker.choice || '').trim();
}

/** Classify the Hub's `delivered` field from a taken decision answer (#25289). */
export function classifyRecordedDelivery(delivered?: string): RecordedDeliveryStage {
  const value = (delivered || '').trim();
  if (value === 'pending') return 'pending';
  if (value === 'none' || value === 'recorded') return 'recorded';
  return 'accepted';
}

/** Detect an HTTP error whose answer was kept by the Hub even though the Agent computer refused delivery (#25289). */
export function isRecordedRefusalError(
  status: number,
  code: string,
  recorded: boolean,
  delivered: string
): boolean {
  if (!recorded) return false;
  if (delivered !== 'none' && delivered !== '') return false;
  if (status === 423) return true;
  if (status === 409 && code !== 'answer_recorded') return true;
  return false;
}

/** Determine question card speaker / Claude title per #24745/#24794. */
export function resolveQuestionHeading(input: QuestionHeadingInput): QuestionHeadingResolution {
  const tool = (input.toolName || '').trim();
  const rawAgent = (input.agent || '').trim();
  const rawAgentLower = rawAgent.toLowerCase();
  const rawLabel = (input.agentLabel || '').trim();
  const sessionLabel = (input.sessionAgentLabel || '').trim();
  const sessionLauncher = (input.sessionLauncher || '').trim();
  const taskLabel = (input.taskAgentLabel || '').trim();

  if (input.kind === 'question') {
    if (tool === PERSONA_ASK_USER_TOOL || tool.endsWith('__ask_user') ||
      tool === PERSONA_TRIAGE_TOOL || tool === PERSONA_TOOL_LOOP_TOOL || tool === PERSONA_SESSION_REVIEW_TOOL) {
      return { isClaude: false, isPersona: true, agentDisplay: 'Persona' };
    }
    if (rawAgentLower === 'claude' || rawAgentLower === 'claude_code') {
      return { isClaude: true, isPersona: false, agentDisplay: 'Claude' };
    }
    if (rawAgentLower === 'codex') {
      return { isClaude: false, isPersona: false, agentDisplay: 'Codex' };
    }
    if (tool === CLAUDE_QUESTION_TOOL && !rawAgent && !taskLabel) {
      return { isClaude: true, isPersona: false, agentDisplay: 'Claude' };
    }
    if (!tool && !rawAgent && !rawLabel && !sessionLabel && !sessionLauncher && !taskLabel) {
      return { isClaude: false, isPersona: true, agentDisplay: 'Persona' };
    }
  }

  if (tool === PERSONA_ASK_USER_TOOL || tool.endsWith('__ask_user')) {
    return { isClaude: false, isPersona: true, agentDisplay: 'Persona' };
  }
  if (rawAgentLower === 'claude' || rawAgentLower === 'claude_code') {
    return { isClaude: true, isPersona: false, agentDisplay: 'Claude' };
  }
  if (rawAgentLower === 'codex') {
    return { isClaude: false, isPersona: false, agentDisplay: 'Codex' };
  }
  if (rawAgentLower === 'paseo' && (!rawLabel || rawLabel.toLowerCase() === 'paseo')) {
    const resolved = sessionLabel || sessionLauncher || rawLabel || rawAgent;
    return {
      isClaude: resolved.toLowerCase() === 'claude',
      isPersona: false,
      agentDisplay: resolved
    };
  }
  const fallback = rawLabel || taskLabel || rawAgent;
  if (fallback.toLowerCase() === 'claude') {
    return { isClaude: true, isPersona: false, agentDisplay: 'Claude' };
  }
  return {
    isClaude: false,
    isPersona: !fallback,
    agentDisplay: fallback || 'Persona'
  };
}

/** Extract the visible host (and non-default port when explicit) for an outward link or picture (#24195/#24269). */
export function outwardPlace(address: string): string {
  const trimmed = (address || '').trim();
  const match = /^(https?):\/\/(?:[^/?#\s@]*@)?(\[[0-9a-fA-F:.]+\]|[^/?#\s@:]+)(?::(\d+))?(?:[/?#]|$)/i.exec(trimmed);
  if (!match) return trimmed;
  const scheme = match[1].toLowerCase();
  const host = match[2];
  const port = match[3] || '';
  if (!host) return trimmed;
  if (!port || (scheme === 'https' && port === '443') || (scheme === 'http' && port === '80')) {
    return host;
  }
  return host + ':' + port;
}

interface MarkdownFenceInfo {
  readonly char: string;
  readonly length: number;
}

function openingFence(trimmedLine: string): MarkdownFenceInfo | undefined {
  const match = /^(`{3,}|~{3,})(.*)$/.exec(trimmedLine);
  if (!match) return undefined;
  const marker = match[1];
  const ch = marker[0];
  const rest = match[2] || '';
  if (ch === '`' && rest.includes('`')) return undefined;
  return { char: ch, length: marker.length };
}

function fenceCloses(fence: MarkdownFenceInfo, trimmedLine: string): boolean {
  const ch = fence.char;
  let count = 0;
  while (count < trimmedLine.length && trimmedLine[count] === ch) count++;
  if (count < fence.length) return false;
  return trimmedLine.slice(count).trim().length === 0;
}

function escapeLt(text: string): string {
  return text.replace(/</g, '\\<');
}

interface ParsedOutwardLink {
  readonly isPicture: boolean;
  readonly words: string;
  readonly address: string;
  readonly end: number;
}

function parseOutwardLinkAt(text: string, start: number): ParsedOutwardLink | undefined {
  const len = text.length;
  let isPicture = false;
  let i = start;
  if (text[i] === '!') {
    if (i + 1 >= len || text[i + 1] !== '[') return undefined;
    isPicture = true;
    i += 2;
  } else if (text[i] === '[') {
    i += 1;
  } else {
    return undefined;
  }

  const labelStart = i;
  while (i < len && text[i] !== '\n') {
    if (text[i] === '\\' && i + 1 < len) {
      i += 2;
      continue;
    }
    if (text[i] === ']') break;
    i++;
  }
  if (i >= len || text[i] !== ']') return undefined;
  const words = text.slice(labelStart, i);
  i++;
  if (i >= len || text[i] !== '(') return undefined;
  i++;

  while (i < len && (text[i] === ' ' || text[i] === '\t')) i++;
  if (i >= len) return undefined;

  let address = '';
  if (text[i] === '<') {
    i++;
    const addrStart = i;
    while (i < len && text[i] !== '>' && text[i] !== '<' && text[i] !== '\n' && text[i] !== '\r') {
      i++;
    }
    if (i >= len || text[i] !== '>') return undefined;
    address = text.slice(addrStart, i);
    i++;
  } else {
    const addrStart = i;
    let depth = 0;
    while (i < len) {
      const ch = text[i];
      if (ch === '\\' && i + 1 < len) {
        i += 2;
        continue;
      }
      if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r' || ch === '<' || ch === '>') {
        break;
      }
      if (ch === '(') {
        depth++;
        i++;
        continue;
      }
      if (ch === ')') {
        if (depth === 0) break;
        depth--;
        i++;
        continue;
      }
      i++;
    }
    if (depth !== 0) return undefined;
    address = text.slice(addrStart, i);
  }
  if (!address) return undefined;

  while (i < len && (text[i] === ' ' || text[i] === '\t')) i++;
  if (i < len && (text[i] === '"' || text[i] === "'")) {
    const quote = text[i];
    i++;
    while (i < len && text[i] !== quote && text[i] !== '\n') {
      if (text[i] === '\\' && i + 1 < len) {
        i += 2;
        continue;
      }
      i++;
    }
    if (i >= len || text[i] !== quote) return undefined;
    i++;
    while (i < len && (text[i] === ' ' || text[i] === '\t')) i++;
  }
  if (i >= len || text[i] !== ')') return undefined;
  return { isPicture, words, address, end: i + 1 };
}

function mapOutsideInlineCode(line: string, transform: (chunk: string) => string): string {
  const len = line.length;
  let out = '';
  let flushed = 0;
  let pos = 0;
  while (pos < len) {
    if (line[pos] === '\\' && pos + 1 < len) {
      pos += 2;
      continue;
    }
    if (line[pos] === '`') {
      let run = 0;
      while (pos + run < len && line[pos + run] === '`') run++;
      let close = -1;
      let scan = pos + run;
      while (scan < len) {
        if (line[scan] === '`') {
          let closeRun = 0;
          while (scan + closeRun < len && line[scan + closeRun] === '`') closeRun++;
          if (closeRun === run) {
            close = scan;
            break;
          }
          scan += closeRun;
          continue;
        }
        scan++;
      }
      if (close >= 0) {
        out += transform(line.slice(flushed, pos));
        out += line.slice(pos, close + run);
        flushed = close + run;
        pos = flushed;
        continue;
      }
      pos += run;
      continue;
    }
    pos++;
  }
  out += transform(line.slice(flushed));
  return out;
}

function rewriteOutwardWords(text: string, formatPictureLabel: (host: string) => string): string {
  if (!text) return text;
  let out = '';
  let lastIndex = 0;
  let pos = 0;
  while (pos < text.length) {
    if (text[pos] === '\\' && pos + 1 < text.length) {
      pos += 2;
      continue;
    }
    if (text[pos] === '!' || text[pos] === '[') {
      const parsed = parseOutwardLinkAt(text, pos);
      if (parsed) {
        out += escapeLt(text.slice(lastIndex, pos));
        const host = outwardPlace(parsed.address);
        const trimmedWords = parsed.words.trim();
        if (parsed.isPicture) {
          const picLabel = formatPictureLabel(host) + (trimmedWords ? ' · ' + trimmedWords : '');
          out += '[' + escapeLt(picLabel) + '](' + parsed.address + ')';
        } else {
          const hostSuffix = trimmedWords === parsed.address || trimmedWords === host ? '' : ' (' + escapeLt(host) + ')';
          out += '[' + escapeLt(parsed.words) + '](' + parsed.address + ')' + hostSuffix;
        }
        lastIndex = parsed.end;
        pos = parsed.end;
        continue;
      }
    }
    pos++;
  }
  out += escapeLt(text.slice(lastIndex));
  return out;
}

function rewriteOutwardLine(line: string, formatPictureLabel: (host: string) => string): string {
  const refMatch = /^((?: {0,3}> ?)*)( {0,3})\[[^\]\n]+\]:/.exec(line);
  if (refMatch) {
    const quotePrefix = refMatch[1] || '';
    const leadingSpaces = refMatch[2] || '';
    return quotePrefix + '\\' + line.slice(quotePrefix.length + leadingSpaces.length);
  }
  return mapOutsideInlineCode(line, (chunk: string): string => rewriteOutwardWords(chunk, formatPictureLabel));
}

/**
 * Transform outward-facing Markdown so links always reveal their host, pictures never auto-load
 * (converted to non-image links naming the host), reference definitions cannot silently resolve images,
 * and `<` stays literal outside code blocks & spans (issues 24195 / 24269).
 */
export function outwardSafeMarkdown(
  source: string,
  formatPictureLabel: (host: string) => string = (host: string): string => 'Picture: ' + host
): string {
  if (!source) return '';
  if (!source.includes('[') && !source.includes('<')) return source;

  const lines = source.split('\n');
  const out: string[] = [];
  let fence: MarkdownFenceInfo | undefined = undefined;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    if (fence) {
      if (fenceCloses(fence, trimmed)) fence = undefined;
      out.push(line);
      continue;
    }
    const opened = openingFence(trimmed);
    if (opened) {
      fence = opened;
      out.push(line);
      continue;
    }
    if (line.startsWith('    ') || line.startsWith('\t')) {
      out.push(line);
      continue;
    }
    out.push(rewriteOutwardLine(line, formatPictureLabel));
  }
  return out.join('\n');
}

function rewritePlainOutwardWords(text: string, formatPictureLabel: (host: string) => string): string {
  if (!text) return text;
  let out = '';
  let lastIndex = 0;
  let pos = 0;
  while (pos < text.length) {
    if (text[pos] === '\\' && pos + 1 < text.length) {
      pos += 2;
      continue;
    }
    if (text[pos] === '!' || text[pos] === '[') {
      const parsed = parseOutwardLinkAt(text, pos);
      if (parsed) {
        out += text.slice(lastIndex, pos);
        const words = parsed.words.trim();
        const host = outwardPlace(parsed.address);
        if (parsed.isPicture) {
          out += formatPictureLabel(host) + (words ? ' · ' + words : '');
        } else if (!words || words === parsed.address || words === host) {
          out += parsed.address;
        } else {
          out += words + ' (' + host + ')';
        }
        lastIndex = parsed.end;
        pos = parsed.end;
        continue;
      }
    }
    pos++;
  }
  out += text.slice(lastIndex);
  return out;
}

/**
 * Plain-text outward-safe formatter for `Text(...)` & monospace command views where Markdown syntax & `\<` escapes
 * should not appear literally while links & pictures still reveal their destination host.
 */
export function outwardPlainText(
  source: string,
  formatPictureLabel: (host: string) => string = (host: string): string => 'Picture: ' + host
): string {
  if (!source) return '';
  if (!source.includes('[')) return source;
  const lines = source.split('\n');
  const out: string[] = [];
  let fence: MarkdownFenceInfo | undefined = undefined;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    if (fence) {
      if (fenceCloses(fence, trimmed)) fence = undefined;
      out.push(line);
      continue;
    }
    const opened = openingFence(trimmed);
    if (opened) {
      fence = opened;
      out.push(line);
      continue;
    }
    if (line.startsWith('    ') || line.startsWith('\t')) {
      out.push(line);
      continue;
    }
    out.push(mapOutsideInlineCode(line, (chunk: string): string => rewritePlainOutwardWords(chunk, formatPictureLabel)));
  }
  return out.join('\n');
}

/** Return the visible report text for a session review card (folded when collapsed, full when expanded). */
export function sessionReviewReportDisplayText(report: string, expanded: boolean, maxLines: number = 6): string {
  if (!report) return '';
  return expanded ? report : foldCardText(report, { maxLines }).text;
}

/**
 * Fold long card text deterministically to whole lines (D4: 3–6 lines, no scrolling box inside card).
 */
export function foldCardText(source: string, options: FoldCardOptions = {}): FoldCardResult {
  const normalized = (source || '').replace(/\r\n/g, '\n').replace(/\s+$/, '');
  if (!normalized) {
    return { text: '', truncated: false, totalLines: 0, omittedLines: 0 };
  }
  const maxLines = Math.max(1, options.maxLines || 4);
  const collapseBlank = options.collapseBlankLines === true;
  const rawRows = normalized.split('\n');
  const rows: string[] = [];
  for (let i = 0; i < rawRows.length; i++) {
    if (collapseBlank && rawRows[i].trim() === '' && rows.length > 0 && rows[rows.length - 1].trim() === '') {
      continue;
    }
    rows.push(rawRows[i]);
  }
  const squeezed = collapseBlank && rows.length !== rawRows.length;
  const totalLines = rows.length;
  if (totalLines <= maxLines) {
    return {
      text: rows.join('\n'),
      truncated: squeezed,
      totalLines,
      omittedLines: 0
    };
  }
  const shown = options.fromTail ? rows.slice(totalLines - maxLines) : rows.slice(0, maxLines);
  return {
    text: shown.join('\n'),
    truncated: true,
    totalLines,
    omittedLines: totalLines - maxLines
  };
}

/** Helper to project any spec/fixtures/card-actions case into `{ card_class?, actions? }` for contract parity tests. */
export interface CardFixtureProjectionInput {
  readonly shape: 'decision' | 'interaction' | 'reply_draft' | 'write_back';
  readonly facts?: Object | null;
  readonly expired?: boolean;
  readonly interaction?: Object | null;
  readonly inTray?: boolean;
  readonly canApprove?: boolean;
  readonly localOnly?: boolean;
}

export interface ProjectedPendingCardAction {
  readonly key: CardContractActionKey;
  readonly disabled?: boolean;
}

export interface ProjectedPendingCard {
  readonly cardClass?: CardContractClass;
  readonly actions: ProjectedPendingCardAction[];
}

export function projectFixtureCase(input: CardFixtureProjectionInput): ProjectedPendingCard {
  const inTray = input.inTray !== false;
  const canApprove = input.canApprove !== false;
  const localOnly = input.localOnly === true;

  if (input.shape === 'reply_draft') {
    const acts = resolveReplyDraftCardActions({});
    const list: ProjectedPendingCardAction[] = [];
    if (acts.later) list.push(acts.later.disabled ? { key: 'later', disabled: true } : { key: 'later' });
    if (acts.dismiss) list.push(acts.dismiss.disabled ? { key: 'dismiss', disabled: true } : { key: 'dismiss' });
    return { cardClass: 'confirm_send', actions: list };
  }

  if (input.shape === 'write_back') {
    const acts = resolveWriteBackCardActions({ card: undefined, offers: undefined });
    void acts;
    return { cardClass: 'confirm_send', actions: [] };
  }

  if (input.shape === 'decision') {
    const facts = asRecord(input.facts);
    const ask = asRecord(facts ? facts['ask'] : undefined);
    const supervision = asRecord(facts ? facts['supervision'] : undefined);
    const decisionReview = asRecord(facts ? facts['decision_review'] : undefined);
    const hasAsk = !!ask;
    const outcome = readStr(ask, 'outcome');
    const supState = readStr(supervision, 'state');
    const isVerification = supState === 'user_check' && !outcome;
    const rawOptions = ask && Array.isArray(ask['options']) ? (ask['options'] as Object[]) : [];
    let validOptionCount = 0;
    for (let i = 0; i < rawOptions.length; i++) {
      const opt = asRecord(rawOptions[i]);
      if (opt && readStr(opt, 'label').trim().length > 0) validOptionCount++;
    }
    const askedAt = readStr(ask, 'asked_at');
    const reviewAt = readStr(decisionReview, 'review_at');
    const dismissalId = readStr(decisionReview, 'dismissal_id');
    const sameRoundDismissed = !!dismissalId && (!askedAt || reviewAt === askedAt);
    const done = !!readStr(facts, 'done_at') || !!readStr(facts, 'deleted_at') || readBool(facts, 'done');
    const expired = input.expired === true;

    const actions = resolveDecisionCardActions({
      card: ask ? ask['card'] : undefined,
      inTray,
      hasOptions: validOptionCount >= 2,
      hasDecisionReview: !!decisionReview && !!reviewAt,
      dismissalId,
      sameRoundDismissed,
      isVerification,
      isWithoutAsk: !hasAsk,
      expired,
      done,
      canApprove,
      delivery: readStr(ask, 'delivery'),
      chosen: readStr(ask, 'chosen')
    });

    if (!hasAsk) {
      return { cardClass: undefined, actions: [] };
    }
    const out: ProjectedPendingCardAction[] = [];
    if (actions.later) out.push({ key: 'later' });
    if (actions.dismiss) out.push(actions.dismiss.disabled ? { key: 'dismiss', disabled: true } : { key: 'dismiss' });
    if (actions.askInMain) out.push({ key: 'ask_in_main' });
    if (actions.writeOther) out.push({ key: 'write_other' });
    return {
      cardClass: isVerification ? undefined : 'answer',
      actions: out
    };
  }

  const ix = asRecord(input.interaction);
  const kind = readStr(ix, 'kind');
  const toolName = readStr(ix, 'tool_name');
  const held = readBool(ix, 'delegating');
  const noHandBack = readBool(ix, 'no_hand_back') || (ix && ix['can_hand_back'] === false);
  const canCancel = readBool(ix, 'can_cancel');
  if (kind === 'call_screen') {
    return { cardClass: undefined, actions: [] };
  }

  let cardClass: CardContractClass = 'answer';
  if (kind === 'plan' || kind === 'permission') {
    cardClass = toolName === COMMAND_INPUT_TOOL ? 'answer' : 'approve';
  } else if (kind === 'screen') {
    const dialog = asRecord(ix ? ix['dialog'] : undefined);
    const detail = readStr(dialog, 'detail').toLowerCase();
    const hasCommand = !!readStr(dialog, 'command') || detail.includes('command');
    cardClass = hasCommand ? 'approve' : 'answer';
  }

  const resolved = resolveAgentCardActions({
    card: ix ? ix['card'] : undefined,
    kind,
    toolName,
    supervisorHeld: held,
    localOnly,
    canCancel,
    noHandBack,
    canApprove
  });

  const list: ProjectedPendingCardAction[] = [];
  if (resolved.skip) list.push(resolved.skip.disabled ? { key: 'skip', disabled: true } : { key: 'skip' });
  if (resolved.handBack) list.push(resolved.handBack.disabled ? { key: 'hand_back', disabled: true } : { key: 'hand_back' });
  if (resolved.writeOther) list.push(resolved.writeOther.disabled ? { key: 'write_other', disabled: true } : { key: 'write_other' });

  return { cardClass, actions: list };
}

export interface BlockedDecisionControlInput {
  readonly blocked: boolean;
  readonly canApprove: boolean;
  readonly busy: boolean;
  readonly sending: boolean;
  readonly hasDismiss: boolean;
  readonly dismissDisabled: boolean;
  readonly hasTerminal: boolean;
}

export interface BlockedDecisionControlState {
  readonly showInlineDismiss: boolean;
  readonly canResend: boolean;
  readonly canDismiss: boolean;
  readonly showTerminal: boolean;
}

/**
 * Resolves inline controls for a blocked decision card in Needs You (#34432).
 * Resend and Dismiss share mutual exclusion (`busy` / `sending`) and `canApprove`.
 */
export function resolveBlockedDecisionControls(input: BlockedDecisionControlInput): BlockedDecisionControlState {
  if (!input.blocked) {
    return { showInlineDismiss: false, canResend: false, canDismiss: false, showTerminal: false };
  }
  const active = input.canApprove && !input.busy && !input.sending;
  return {
    showInlineDismiss: input.hasDismiss,
    canResend: active,
    canDismiss: active && input.hasDismiss && !input.dismissDisabled,
    showTerminal: input.hasTerminal
  };
}
