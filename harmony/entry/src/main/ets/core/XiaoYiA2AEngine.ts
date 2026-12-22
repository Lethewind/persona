/** Pure on-device A2A v1.0 orchestrator for XiaoYi AgentExtensionAbility. Zero platform imports. */

import type {
  XiaoYiInteraction,
  XiaoYiMeetingSummary,
  XiaoYiStatusSummary,
  XiaoYiSwarmSummary
} from './XiaoYiActions';
import {
  buildApprovalPayload,
  buildXiaoYiScopedDeepLink,
  hasSensitiveXiaoYiText,
  recordingModuleRefusalText,
  validXiaoYiId,
  validXiaoYiText
} from './XiaoYiActions';
import type { A2AReplayStore, QuestionClaim } from './XiaoYiA2AReplay';
import {
  a2aOperationId, conversationKey, hasQuestionCapacity, legacyConversationKey, MAX_ACCEPTED_TASKS, MAX_PENDING_REPLIES,
  releaseQuestion, REPLAY_WINDOW_MS, REPLY_WINDOW_MS, reserveA2AMutation, reserveQuestion
} from './XiaoYiA2AReplay';
import { validA2AId } from './XiaoYiIntentCatalog';
export { validA2AId } from './XiaoYiIntentCatalog';
import { buildXiaoYiRouteUri, createXiaoYiRoute, sanitizeHttpUrl } from './XiaoYiRoutes';

/** Numeric task states aligned 1:1 with `@hms.ai.A2A.TaskState`. */
export class A2ATaskState {
  static readonly SUBMITTED: number = 0;
  static readonly WORKING: number = 1;
  static readonly INPUT_REQUIRED: number = 2;
  static readonly COMPLETED: number = 3;
  static readonly CANCELED: number = 4;
  static readonly FAILED: number = 5;
  static readonly REJECTED: number = 6;
  static readonly AUTH_REQUIRED: number = 7;
  static readonly UNSPECIFIED: number = 8;
}

export type A2ATaskStateValue = number;

export interface A2APart {
  text?: string;
  url?: string;
  filename?: string;
  mediaType?: string;
  data?: Object;
}

export interface A2ARequestSnapshot {
  taskId: string;
  messageId?: string;
  continuation?: boolean;
  contextId: string;
  userInput: string;
  parts: A2APart[];
  locale: string;
}

export interface A2AArtifactUpdate {
  artifactId: string;
  name: string;
  parts: A2APart[];
  metadata?: Record<string, Object>;
  append: boolean;
  lastChunk: boolean;
}

export interface A2ATaskSink {
  // SDK status updates address a shared task by ID, not the incoming request.
  readonly sharedTaskStatus?: boolean;
  updateStatus: (taskId: string, state: A2ATaskStateValue, messageText?: string) => void;
  addArtifact: (taskId: string, artifact: A2AArtifactUpdate) => void;
}

export interface A2AAskResult {
  answer: string;
  pending: boolean;
  machineId: string;
  sessionId: string;
  deepLinkUri: string;
  askUserPrompt: string;
}

export interface A2ATodoResult {
  id: string;
  title: string;
  deepLinkUri: string;
}

export interface A2AWaterResult {
  recordedMl: number;
  todayMl: number;
  goalMl: number;
  deepLinkUri: string;
}

export interface A2AKnowledgeHit {
  path: string;
  line: string;
}

export interface A2ASendTaskResult {
  machineId: string;
  machineName: string;
  sessionId: string;
  sessionTitle: string;
  deepLinkUri: string;
}

export interface A2AContextBinding {
  machineId: string;
  sessionId: string;
}

export interface A2AManageMeetingResult {
  action: 'join' | 'skip';
  title: string;
  redacted: boolean;
  deepLinkUri: string;
}

export interface A2AVoiceCaptureResult {
  target: 'todo' | 'draft';
  id: string;
  text: string;
  redacted?: boolean;
  autoSend: boolean;
  deepLinkUri: string;
}

export interface A2ASelection {
  snapshot: string;
  scope: string;
}

export interface A2AOperation {
  id: string;
  selection: A2ASelection;
  onCommitted: () => void;
  reserveTarget: (machineId: string, sessionId: string) => Promise<void>;
}

export interface A2AHubBridge {
  replayStore?: A2AReplayStore;
  commandSelection?: (contextId: string) => Promise<A2ASelection>;
  askPersona: (
    question: string,
    conversationId: string,
    machineId: string,
    onProgress: (text: string, done: boolean) => void,
    isCancelled: () => boolean,
    onTarget?: (machineId: string, sessionId: string) => void,
    contextId?: string,
    operation?: A2AOperation
  ) => Promise<A2AAskResult>;
  isDeviceLocked: () => Promise<boolean>;
  checkStatus: (operation?: A2AOperation) => Promise<XiaoYiStatusSummary>;
  isRecordingAllowed?: (operation?: A2AOperation) => Promise<boolean>;
  prepareRecordingStart?: (operation?: A2AOperation) => Promise<string>;
  checkNextMeeting?: (operation?: A2AOperation) => Promise<XiaoYiMeetingSummary>;
  manageMeetingJoin?: (
    action: 'join' | 'skip',
    target: string,
    isCancelled?: () => boolean,
    choiceScope?: string,
    operation?: A2AOperation
  ) => Promise<A2AManageMeetingResult>;
  checkSwarmStatus?: (operation?: A2AOperation) => Promise<XiaoYiSwarmSummary>;
  quickVoiceCapture?: (
    content: string,
    target: 'todo' | 'draft',
    isCancelled?: () => boolean,
    operation?: A2AOperation
  ) => Promise<A2AVoiceCaptureResult>;
  addTodo: (title: string, notes: string, isCancelled?: () => boolean, operation?: A2AOperation) => Promise<A2ATodoResult>;
  logWater: (amountMl?: number, isCancelled?: () => boolean, operation?: A2AOperation) => Promise<A2AWaterResult>;
  searchKnowledge: (query: string, operation?: A2AOperation) => Promise<A2AKnowledgeHit[]>;
  sendAgentTask: (prompt: string, machineName: string, sessionName: string, isCancelled?: () => boolean,
    choiceScope?: string, operation?: A2AOperation) => Promise<A2ASendTaskResult>;
  // Single-scope bridges may own these directly. The native bridge instead binds and
  // interrupts inside askPersona, on the same connection that accepted the message.
  interruptSession?: (machineId: string, sessionId: string) => Promise<void>;
  getContextConversation?: (contextId: string) => Promise<A2AContextBinding | undefined>;
  setContextConversation?: (contextId: string, machineId: string, sessionId: string) => Promise<void>;
  formatError: (error: Error) => string;
}

export type A2AClassifiedKind =
  | 'status'
  | 'inspect_approval'
  | 'start_recording'
  | 'next_meeting'
  | 'manage_meeting'
  | 'swarm_status'
  | 'voice_capture'
  | 'add_todo'
  | 'log_water'
  | 'search_kb'
  | 'send_agent'
  | 'ask_persona';

export interface A2AClassifiedIntent {
  kind: A2AClassifiedKind;
  arg: string;
  amountMl?: number;
  machineName?: string;
  sessionName?: string;
  meetingAction?: 'join' | 'skip';
  captureTarget?: 'todo' | 'draft';
}

export interface A2ASuggestionChip {
  id: string;
  title: string;
  query: string;
  deepLinkUri: string;
}

const MAX_PROMPT_CHARS: number = 8000;
const MAX_CHUNK_CHARS: number = 4096;
const MAX_CONCURRENT_TASKS: number = 8;
const PERCEPTION_BUDGET_MS: number = 1800;

export const MAX_A2A_PARTS: number = 32;

interface PendingReply {
  contextId: string;
  issuedAt: number;
  command?: A2AClassifiedIntent;
  correction?: 'text' | 'water';
  claim?: QuestionClaim;
  workspace?: string;
  choices?: string[];
  scope?: string;
  machine?: string;
}

interface ActiveTaskHandle {
  reply?: PendingReply;
  claim?: QuestionClaim;
  contextId: string;
  dialogue: boolean;
  committed: boolean;
  cancelled: boolean;
  machineId: string;
  sessionId: string;
}

function clipChars(text: string, maxChars: number): string {
  const chars = Array.from(text);
  return chars.length <= maxChars ? text : chars.slice(0, maxChars).join('');
}

function normalizeLang(locale: string): 'zh-Hans' | 'ja' | 'en' {
  const l = (locale || '').toLowerCase();
  if (l.startsWith('zh')) return 'zh-Hans';
  if (l.startsWith('ja')) return 'ja';
  return 'en';
}

function isAuthError(error: Error): boolean {
  const msg = error.message || '';
  return msg === 'xiaoyi_not_paired' || msg === 'xiaoyi_auth_expired';
}

function validPartUrl(value: string): boolean {
  return typeof value === 'string' && value.length <= 2048 && !/[\s\\\u0000-\u001f\u007f]/.test(value) &&
    (!!sanitizeHttpUrl(value) || /^file:\/\/\/[^/].*$/i.test(value));
}

/** Combine text, URL, file, and structured data A2A parts into a bounded prompt. */
export function extractMultimodalPrompt(parts: readonly A2APart[], fallbackText: string = ''): string {
  if (!Array.isArray(parts) || parts.length > MAX_A2A_PARTS || typeof fallbackText !== 'string' ||
    fallbackText.length > MAX_PROMPT_CHARS) return '';
  const pieces: string[] = [];
  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (!part || typeof part !== 'object' || Array.isArray(part)) return '';
    const fields = [part.text, part.url, part.filename, part.mediaType];
    if (fields.some((value: string | undefined): boolean => value !== undefined &&
      (typeof value !== 'string' || value.length > MAX_PROMPT_CHARS))) return '';
    if (part.text && part.text.trim()) {
      pieces.push(part.text.trim());
    }
    if (part.url && part.url.trim()) {
      const url = part.url.trim();
      if (validPartUrl(url)) {
        const label = part.filename ? `[${part.filename}] ` : '';
        pieces.push(label + url);
      }
    } else if (part.filename && part.filename.trim()) {
      const media = part.mediaType ? ` (${part.mediaType})` : '';
      pieces.push(`[File: ${part.filename.trim()}${media}]`);
    }
    if (part.data !== undefined) {
      if (part.data === null) return '';
      try {
        const serialized = JSON.stringify(part.data);
        if (!serialized || serialized.length > 1500) return '';
        pieces.push(serialized);
      } catch (_) {
        return '';
      }
    }
  }
  if (parts.length === 0 && fallbackText.trim()) {
    pieces.push(fallbackText.trim());
  } else if (pieces.length > 0 && fallbackText.trim() && !parts.some((p: A2APart): boolean => !!p.text?.trim())) {
    pieces.unshift(fallbackText.trim());
  }
  const prompt = pieces.join('\n').trim();
  return prompt.length > MAX_PROMPT_CHARS || /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/.test(prompt) ? '' : prompt;
}

function parseWaterAmount(text: string): number | undefined {
  const match = /^(\d+)\s*(?:ml|毫升|ミリリットル)?$/i.exec(text);
  const ml = match ? Number(match[1]) : 0;
  return Number.isInteger(ml) && ml >= 1 && ml <= 3000 ? ml : undefined;
}

/** Route structured quick commands vs open-ended assistant dialogue. */
export function classifyA2AIntent(prompt: string): A2AClassifiedIntent {
  const clean = prompt.trim();
  const lowered = clean.toLowerCase();

  // Add to-do
  const todoMatch = /^(?:add\s+(?:a\s+)?to-?do|new\s+to-?do|新建待办|记个待办|加个待办|添加待办|待办|ToDoを追加|タスクを追加)\s*[:：]?\s*([\s\S]*)$/i.exec(clean);
  if (todoMatch) {
    return { kind: 'add_todo', arg: todoMatch[1].trim() };
  }

  // Log water
  const water = /^(?:log\s+water|drink\s+water|记喝水|喝了一杯水|喝水|记录喝水|水分を記録)\s*[:：]?\s*([\s\S]*)$/i.exec(clean);
  if (water) {
    return { kind: 'log_water', arg: water[1], amountMl: parseWaterAmount(water[1]) };
  }

  // Knowledge search
  const kbMatch = /^(?:search\s+(?:persona\s+)?knowledge|find\s+note|搜索知识库|查知识库|在知识库(?:里|中)?(?:搜索|查)|ナレッジ検索)\s*[:：]?\s*([\s\S]+)$/i.exec(clean);
  if (kbMatch && kbMatch[1].trim()) {
    return { kind: 'search_kb', arg: kbMatch[1].trim() };
  }

  // Dispatch to Agent
  const agentMatch = /^(?:send\s+to\s+agent|ask\s+claude|have\s+(?:an\s+)?agent|让\s*agent\s*(?:去做)?|交给\s*agent|エージェントに依頼)\s*[:：]?\s*([\s\S]*)$/i.exec(clean);
  if (agentMatch) {
    const rawArg = agentMatch[1].trim();
    if (/^on(?:\s|[:：]|$)/i.test(rawArg)) {
      const scoped = /^on\s+([^:：\n]+?)\s*[:：]\s*([\s\S]*)$/i.exec(rawArg);
      if (!scoped) return { kind: 'send_agent', arg: '' };
      const target = scoped[1].trim();
      if (!target) return { kind: 'send_agent', arg: '' };
      const session = /^(.+?)\s+in\s+session\s+(.+)$/i.exec(target);
      if (session) {
        return { kind: 'send_agent', arg: scoped[2].trim(), machineName: session[1].trim(), sessionName: session[2].trim() };
      }
      return { kind: 'send_agent', arg: scoped[2].trim(), machineName: target };
    }
    return { kind: 'send_agent', arg: rawArg };
  }

  // Voice quick-capture into personal draft (match BEFORE generic todo capture; include empty directives)
  const draftMatch = /^(?:(?:voice|quick)\s+(?:note|memo|capture)\s+(?:as\s+|to\s+)?draft|capture\s+(?:as\s+|to\s+)?draft|save\s+draft|语音速记(?:为|到)?草稿|速记(?:为|到)?草稿|记为草稿|下書きに保存|メモを下書き)(?:\s*[:：]\s*|\s+|$)([\s\S]*)$/i.exec(clean);
  if (draftMatch) {
    return { kind: 'voice_capture', arg: (draftMatch[1] || '').trim(), captureTarget: 'draft' };
  }

  // Voice quick-capture into personal to-do
  const voiceTodoMatch = /^(?:voice\s+(?:note|memo|capture)|quick\s+capture|语音速记|速记(?:待办)?|音声メモ)(?:\s*[:：]\s*|\s+)([\s\S]+)$/i.exec(clean);
  if (voiceTodoMatch && voiceTodoMatch[1].trim()) {
    return { kind: 'voice_capture', arg: voiceTodoMatch[1].trim(), captureTarget: 'todo' };
  }

  // Manage meeting join/skip (strictly gated by lock-screen & module.recording)
  const skipMeetingMatch = /^(?:skip\s+(?:next\s+)?meeting|跳过(?:下一场|这场)?会议|次の会議をスキップ)(?:\s*[:：]\s*|\s+|$)([\s\S]*)$/i.exec(clean);
  if (skipMeetingMatch) {
    return { kind: 'manage_meeting', arg: (skipMeetingMatch[1] || '').trim(), meetingAction: 'skip' };
  }
  const joinMeetingMatch = /^(?:join\s+(?:next\s+)?meeting|加入(?:下一场|这场)?会议|参加(?:下一场|这场)?会议|次の会議に参加|入会(?=$|\s|[:：]))(?:\s*[:：]\s*|\s+|$)([\s\S]*)$/i.exec(clean);
  if (joinMeetingMatch) {
    return { kind: 'manage_meeting', arg: (joinMeetingMatch[1] || '').trim(), meetingAction: 'join' };
  }

  // Check next / upcoming meeting
  if (/^(?:next\s+meeting|upcoming\s+meetings?|what(?:'s| is)\s+my\s+next\s+meeting|下一场会议|即将开始的会议|查看(?:下一场)?会议|次の会議|予定の会議)/i.test(clean)) {
    return { kind: 'next_meeting', arg: '' };
  }

  // Check Swarm collaboration status
  if (/^(?:swarm\s+status|check\s+swarm|how(?:'s| is)\s+(?:the\s+)?swarm|查看\s*swarm(?:\s*状态)?|swarm\s*协作状态|swarm\s*进度|swarm\s*の状況|スウォーム状況)/i.test(clean)) {
    return { kind: 'swarm_status', arg: '' };
  }

  // Start meeting recording (strictly gated by the Hub's `module.recording` flag)
  if (/^(?:start\s+(?:a\s+)?(?:meeting\s+)?recording|record\s+(?:a\s+)?meeting|开始(?:会议)?录音|用\s*persona\s*录音|会議を録音|録音を開始)[.!。！]?$/i.test(clean)) {
    return { kind: 'start_recording', arg: '' };
  }

  // Inspect pending approvals (always prompts inline confirmation card or Persona App, never silent auto-approve)
  if (/^(?:approve|allow\s+first|review\s+pending|批准|通过待确认|查看待审批|审批|確認待ちを承認)/i.test(clean) ||
    lowered === 'pending approvals') {
    return { kind: 'inspect_approval', arg: '' };
  }

  // Status check
  if (/^(?:persona\s+status|check\s+status|status|how(?:'s| is)\s+persona|查看状态|检查状态|任务进度|工作状态|待确认|状況確認|ステータス)/i.test(clean)) {
    return { kind: 'status', arg: '' };
  }

  return { kind: 'ask_persona', arg: clean };
}

function localizedTodoReceipt(title: string, locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return `已保存待办：${title}`;
  if (lang === 'ja') return `ToDoを保存しました: ${title}`;
  return `To-do saved: ${title}`;
}

function localizedWaterReceipt(recordedMl: number, todayMl: number, goalMl: number, locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return `已记录 ${recordedMl} 毫升。今日：${todayMl} / ${goalMl} 毫升。`;
  if (lang === 'ja') return `${recordedMl} ml を記録しました。本日: ${todayMl} / ${goalMl} ml。`;
  return `Logged ${recordedMl} ml. Today: ${todayMl} / ${goalMl} ml.`;
}

function localizedKbEmpty(query: string, locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return `知识库中未找到与“${query}”相关的内容。`;
  if (lang === 'ja') return `「${query}」に一致するナレッジは見つかりませんでした。`;
  return `No knowledge matches for "${query}".`;
}

function localizedAgentReceipt(sessionTitle: string, machineName: string, locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return `已发送至 ${sessionTitle}（${machineName}）。`;
  if (lang === 'ja') return `${sessionTitle}（${machineName}）へ送信しました。`;
  return `Sent to ${sessionTitle} (${machineName}).`;
}

function localizedTodoSavedGeneric(locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return '待办已保存，请在 Persona 中查看详情。';
  if (lang === 'ja') return 'ToDo を保存しました。詳細は Persona で確認してください。';
  return 'To-do saved. Open Persona to view details.';
}

function localizedDraftSaved(locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return '已准备草稿（不会自动发送），打开 Persona 确认。';
  if (lang === 'ja') return '下書きを準備しました（自動送信されません）。Persona で確認してください。';
  return 'Draft prepared (not sent automatically). Open Persona to review.';
}

function localizedMeetingActionReceipt(action: 'join' | 'skip', title: string, redacted: boolean, locale: string): string {
  const lang = normalizeLang(locale);
  const label = redacted || !title ? '' : `: ${title}`;
  if (action === 'skip') {
    if (lang === 'zh-Hans') return `已跳过会议${label}`;
    if (lang === 'ja') return `会議をスキップしました${label}`;
    return `Skipped meeting${label}`;
  }
  if (lang === 'zh-Hans') return `已发起入会${label}`;
  if (lang === 'ja') return `会議への参加を開始しました${label}`;
  return `Joining meeting${label}`;
}

function localizedOpeningRecording(locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return '正在打开 Persona 会议录音。';
  if (lang === 'ja') return 'Persona の会議録音を開きます。';
  return 'Opening Persona Meeting Recording.';
}

function localizedStillThinking(locale: string): string {
  const lang = normalizeLang(locale);
  if (lang === 'zh-Hans') return '已发送给 Persona，正在处理中——打开 Persona 可查看进度。';
  if (lang === 'ja') return 'Persona に送信しました。処理中です—進行状況は Persona で確認できます。';
  return 'Sent to Persona. It is still thinking — open Persona to view progress.';
}

function splitTextChunks(text: string, maxChars: number): string[] {
  const chars = Array.from(text);
  if (chars.length <= maxChars) return [text];
  const chunks: string[] = [];
  for (let offset = 0; offset < chars.length; offset += maxChars) {
    chunks.push(chars.slice(offset, offset + maxChars).join(''));
  }
  return chunks;
}

function buildSuggestionsForStatus(
  status: XiaoYiStatusSummary | undefined,
  authError: boolean,
  locale: string,
  recordingAllowed: boolean = true
): A2ASuggestionChip[] {
  const lang = normalizeLang(locale);
  const chips: A2ASuggestionChip[] = [];

  if (authError) {
    chips.push({
      id: 'pair_hub',
      title: lang === 'zh-Hans' ? '配对 Persona Hub' : lang === 'ja' ? 'Persona Hubをペアリング' : 'Pair Persona Hub',
      query: lang === 'zh-Hans' ? '打开 Persona 配对' : 'Open Persona to pair',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('assistant'))
    });
    return chips;
  }

  if (status && status.pendingCount > 0) {
    const count = Math.min(status.pendingCount, 99);
    chips.push({
      id: 'review_pending',
      title: lang === 'zh-Hans' ? `处理 ${count} 项待确认` : lang === 'ja' ? `${count} 件の確認待ちを見る` : `Review ${count} pending requests`,
      query: lang === 'zh-Hans' ? '查看待确认' : lang === 'ja' ? '状況確認' : 'Check status',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('agents'))
    });
  }

  if (status && status.workingCount > 0) {
    const count = Math.min(status.workingCount, 99);
    chips.push({
      id: 'check_working',
      title: lang === 'zh-Hans' ? `查看 ${count} 个进行中任务` : lang === 'ja' ? `実行中の ${count} 件を確認` : `Check ${count} running Agents`,
      query: lang === 'zh-Hans' ? '查看状态' : lang === 'ja' ? 'ステータス' : 'Persona status',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('agents'))
    });
  }

  const defaults: A2ASuggestionChip[] = [
    {
      id: 'add_todo',
      title: lang === 'zh-Hans' ? '新建待办' : lang === 'ja' ? 'ToDoを追加' : 'Add a to-do',
      query: lang === 'zh-Hans' ? '新建待办：' : lang === 'ja' ? 'ToDoを追加: ' : 'Add a to-do: ',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('todos'))
    },
    {
      id: 'ask_persona',
      title: lang === 'zh-Hans' ? '问一下 Persona' : lang === 'ja' ? 'Personaに聞く' : 'Ask Persona',
      query: lang === 'zh-Hans' ? '帮我整理今天的重点事项' : lang === 'ja' ? '今日の優先事項をまとめて' : 'Summarize my priorities today',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('assistant'))
    },
    {
      id: 'log_water',
      title: lang === 'zh-Hans' ? '记一杯水' : lang === 'ja' ? '水分を記録' : 'Log water',
      query: lang === 'zh-Hans' ? '喝了一杯水' : lang === 'ja' ? '水分を記録' : 'Log water',
      deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('health'))
    }
  ];
  if (recordingAllowed) {
    const recRoute = createXiaoYiRoute('recording');
    defaults.push({
      id: 'start_recording',
      title: lang === 'zh-Hans' ? '开始会议录音' : lang === 'ja' ? '会議を録音' : 'Start meeting recording',
      query: lang === 'zh-Hans' ? '开始会议录音' : lang === 'ja' ? '会議を録音' : 'Start meeting recording',
      deepLinkUri: buildXiaoYiRouteUri(recRoute)
    });
  }

  for (let i = 0; i < defaults.length && chips.length < 4; i++) {
    chips.push(defaults[i]);
  }
  return chips.slice(0, 4);
}

class A2AChoiceError extends Error {
  readonly choices: string[];
  choiceScope?: string;
  choiceMachine?: string;

  constructor(choices: string[]) {
    super('xiaoyi_ambiguous');
    this.choices = choices;
  }
}

function safeChoices(error: A2AChoiceError): string[] {
  if (!Array.isArray(error.choices)) return [];
  const choices: string[] = [];
  for (let i = 0; i < Math.min(16, error.choices.length) && choices.length < 5; i++) {
    const label = error.choices[i];
    if (typeof label !== 'string' || label.length > 128 || !label.trim() ||
      /[\u0000-\u001f\u007f\u202a-\u202e\u2066-\u2069]/.test(label) || hasSensitiveXiaoYiText(label)) continue;
    if (!choices.includes(label.trim())) choices.push(label.trim());
  }
  return choices;
}

function buildCardMetadata(cardType: string, deepLinkUri: string, extras?: Record<string, Object>): Record<string, Object> {
  const meta: Record<string, Object> = {};
  meta['cardType'] = cardType;
  meta['deepLinkUri'] = deepLinkUri;
  if (extras) {
    const keys = Object.keys(extras);
    for (let i = 0; i < keys.length; i++) {
      const k = keys[i];
      meta[k] = extras[k];
    }
  }
  return meta;
}

export class XiaoYiA2AEngine {
  private readonly bridge: A2AHubBridge;
  private readonly activeTasks: Map<string, ActiveTaskHandle> = new Map();
  private readonly acceptedIds: Map<string, number> = new Map();
  private readonly pendingReplies: Map<string, PendingReply> = new Map();
  private readonly acceptedMessages: Map<string, number> = new Map();
  private readonly perceptionBudgetMs: number;

  constructor(bridge: A2AHubBridge, perceptionBudgetMs: number = PERCEPTION_BUDGET_MS) {
    this.bridge = bridge;
    this.perceptionBudgetMs = perceptionBudgetMs;
  }

  activeTaskCount(): number {
    return this.activeTasks.size;
  }

  private cancel(handle: ActiveTaskHandle): void {
    if (handle.cancelled) return;
    handle.cancelled = true;
    if (handle.machineId && handle.sessionId && this.bridge.interruptSession) {
      this.bridge.interruptSession(handle.machineId, handle.sessionId).catch(() => {});
    }
  }

  cancelAll(): void {
    this.activeTasks.forEach((handle: ActiveTaskHandle): void => this.cancel(handle));
    this.pendingReplies.clear();
    // Keep ownership until the original operation has unwound, even after disconnect.
  }

  private async releaseClaim(claim?: QuestionClaim): Promise<void> {
    if (claim && this.bridge.replayStore) await releaseQuestion(this.bridge.replayStore, claim);
  }

  private pruneReplies(now: number): void {
    this.pendingReplies.forEach((entry: PendingReply, key: string): void => {
      if (now - entry.issuedAt >= REPLY_WINDOW_MS || now < entry.issuedAt) this.pendingReplies.delete(key);
    });
  }

  private hasReplySlot(): boolean {
    this.pruneReplies(Date.now());
    // In-flight dialogues also need room if the Hub asks for input.
    const reserved = Array.from(this.activeTasks.values()).filter((t: ActiveTaskHandle): boolean => t.dialogue).length;
    return this.pendingReplies.size + reserved < MAX_PENDING_REPLIES;
  }

  private async reserveTarget(handle: ActiveTaskHandle, key: string, legacyKey: string = ''): Promise<void> {
    if (handle.cancelled) throw new Error('xiaoyi_cancelled');
    const matchesTarget = (existingKey?: string): boolean =>
      existingKey === key || (!!legacyKey && existingKey === legacyKey);
    if (Array.from(this.pendingReplies.values()).some((p: PendingReply): boolean => matchesTarget(p.claim?.key)) ||
      Array.from(this.activeTasks.values()).some((t: ActiveTaskHandle): boolean => t !== handle && matchesTarget(t.claim?.key))) {
      throw new Error('xiaoyi_needs_screen');
    }
    const previous = handle.claim;
    if (previous && previous.key !== key) throw new Error('xiaoyi_needs_screen');
    if (!this.bridge.replayStore) {
      handle.claim = { key: key, issuedAt: Date.now() };
      return;
    }
    // The CAS owns cleanup while pending. Cancel must not release an old
    // timestamp concurrently with a renewal of the same conversation.
    handle.claim = undefined;
    try {
      handle.claim = await reserveQuestion(this.bridge.replayStore, key, previous, legacyKey);
    } catch (error) {
      handle.claim = previous;
      throw error as Error;
    }
    if (handle.cancelled) throw new Error('xiaoyi_cancelled');
  }

  private pruneReplayWindow(ledger: Map<string, number>, now: number): void {
    ledger.forEach((timestamp: number, id: string): void => {
      if (now - timestamp >= REPLAY_WINDOW_MS) ledger.delete(id);
    });
  }

  private rejectRequest(taskId: string, sink: A2ATaskSink): void {
    // Do not overwrite an existing SDK task from a duplicate or wrong-context request.
    if (!sink.sharedTaskStatus || !this.acceptedIds.has(taskId)) {
      sink.updateStatus(taskId, A2ATaskState.REJECTED);
    }
  }

  async handleMethod(method: string, req: A2ARequestSnapshot, sink: A2ATaskSink): Promise<void> {
    if (!validA2AId(req.taskId) || (req.contextId !== '' && !validA2AId(req.contextId)) ||
      (req.messageId !== undefined && !validA2AId(req.messageId))) {
      this.rejectRequest(req.taskId, sink);
      return;
    }
    if (typeof req.locale !== 'string' || req.locale.length > 64 || typeof req.userInput !== 'string' ||
      req.userInput.length > MAX_PROMPT_CHARS || !Array.isArray(req.parts) || req.parts.length > MAX_A2A_PARTS) {
      this.rejectRequest(req.taskId, sink);
      return;
    }
    // A reply to an Assistant question is a fresh message, not a replay of the original command.
    const now = Date.now();
    this.pruneReplayWindow(this.acceptedIds, now);
    this.pruneReplayWindow(this.acceptedMessages, now);
    this.pruneReplies(now);
    const pending = this.pendingReplies.get(req.taskId);
    const existing = this.activeTasks.get(req.taskId);
    if (method === 'Cancel') {
      // INPUT_REQUIRED can synchronously trigger Cancel before the active
      // handle has unwound. The pending entry already owns the claim then.
      if (pending?.contextId === req.contextId) {
        if (existing) {
          this.cancel(existing);
          existing.claim = undefined;
        }
        this.pendingReplies.delete(req.taskId);
        await this.releaseClaim(pending.claim);
        sink.updateStatus(req.taskId, A2ATaskState.CANCELED);
        return;
      }
      if (!existing || existing.cancelled || existing.contextId !== req.contextId) {
        this.rejectRequest(req.taskId, sink);
        return;
      }
      this.cancel(existing);
      // Keep the target fenced while the native send/interrupt is in flight.
      // A late lock probe or context write, however, must not delay revocation.
      if (!existing.machineId && existing.claim) {
        const claim = existing.claim;
        existing.claim = undefined;
        await this.releaseClaim(claim);
      }
      sink.updateStatus(req.taskId, A2ATaskState.CANCELED);
      return;
    }
    const reply = method === 'Execute' && !!req.messageId && !!pending && pending.contextId === req.contextId;
    if ((method !== 'Execute' && method !== 'PerceptionSuggest') || existing || ((req.continuation || this.acceptedIds.has(req.taskId)) && !reply) ||
      (req.messageId !== undefined && this.acceptedMessages.has(req.messageId)) ||
      this.acceptedMessages.size >= MAX_ACCEPTED_TASKS || this.acceptedIds.size >= MAX_ACCEPTED_TASKS ||
      this.activeTasks.size >= MAX_CONCURRENT_TASKS ||
      (req.contextId !== '' && Array.from(this.activeTasks.values()).some((t: ActiveTaskHandle): boolean => t.contextId === req.contextId))) {
      this.rejectRequest(req.taskId, sink);
      return;
    }
    // Move the capability, never the ledger entry. Every exit releases the active
    // claim unless it has been handed back to a deliverable pending question.
    this.pendingReplies.delete(req.taskId);
    const handle: ActiveTaskHandle = { reply: pending, claim: pending?.claim, contextId: req.contextId,
      dialogue: false, committed: false, cancelled: false, machineId: '', sessionId: '' };
    this.acceptedIds.set(req.taskId, now);
    if (req.messageId !== undefined) this.acceptedMessages.set(req.messageId, now);
    this.activeTasks.set(req.taskId, handle);
    try {
      if (method === 'Execute') await this.handleExecute(req, sink, handle);
      else await this.handlePerceptionSuggest(req, sink, handle);
    } finally {
      // Fence retained progress/target callbacks as well as explicitly cancelled work.
      handle.cancelled = true;
      this.activeTasks.delete(req.taskId);
      await this.releaseClaim(handle.claim);
    }
  }

  private async isLocked(): Promise<boolean> {
    if (!this.bridge.isDeviceLocked) return true;
    try { return await this.bridge.isDeviceLocked() !== false; } catch (_) { return true; }
  }

  private async withholdPrivateResult(req: A2ARequestSnapshot, sink: A2ATaskSink, handle: ActiveTaskHandle, committed: boolean = false): Promise<boolean> {
    const locked = await this.isLocked();
    if (handle.cancelled) return true;
    if (!locked) return false;
    // A successful mutation must not appear retryable simply because its receipt is private.
    sink.updateStatus(req.taskId, committed ? A2ATaskState.COMPLETED : A2ATaskState.REJECTED);
    return true;
  }

  private async handlePerceptionSuggest(req: A2ARequestSnapshot, sink: A2ATaskSink, handle: ActiveTaskHandle): Promise<void> {
    sink.updateStatus(req.taskId, A2ATaskState.WORKING);
    if (await this.isLocked()) {
      if (!handle.cancelled) sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
      return;
    }
    if (handle.cancelled) return;
    let status: XiaoYiStatusSummary | undefined = undefined;
    let recordingAllowed: boolean = false;
    let authError = false;

    let timerId: number = -1;
    try {
      const timeoutPromise = new Promise<void>((resolve) => {
        timerId = setTimeout(() => resolve(), this.perceptionBudgetMs);
      });
      const statusWork = this.bridge.checkStatus().then((res: XiaoYiStatusSummary) => {
        status = res;
      }).catch((error: Error) => {
        if (isAuthError(error)) authError = true;
      });
      const recWork = this.bridge.isRecordingAllowed
        ? this.bridge.isRecordingAllowed().then((allowed: boolean) => {
            recordingAllowed = allowed === true;
          }).catch(() => {
            // Fail closed when recording allowance cannot be read.
          })
        : Promise.resolve();
      await Promise.race<void>([
        Promise.all([statusWork, recWork]).then((): void => undefined),
        timeoutPromise
      ]);
    } finally {
      if (timerId !== -1) clearTimeout(timerId);
    }

    const locked = await this.isLocked();
    if (handle.cancelled) return;
    if (locked) {
      sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
      return;
    }
    const chips = buildSuggestionsForStatus(status, authError, req.locale, recordingAllowed);
    const payload: Record<string, Object> = {};
    payload['suggestions'] = chips as Object;
    sink.addArtifact(req.taskId, {
      artifactId: req.taskId + ':suggest',
      name: 'perception_suggestions',
      parts: [{ data: payload, mediaType: 'application/json' }],
      metadata: buildCardMetadata('status', buildXiaoYiRouteUri(createXiaoYiRoute('agents'))),
      append: false,
      lastChunk: true
    });
    sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
  }

  private async handleExecute(req: A2ARequestSnapshot, sink: A2ATaskSink, handle: ActiveTaskHandle): Promise<void> {
    const prompt = extractMultimodalPrompt(req.parts, req.userInput);
    if (!validXiaoYiText(prompt, MAX_PROMPT_CHARS) || req.parts.some((p: A2APart): boolean => p.url !== undefined && !validPartUrl(p.url))) {
      sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
      return;
    }

    // Super Rule 5: emit immediate SUBMITTED -> WORKING feedback before Hub I/O.
    sink.updateStatus(req.taskId, A2ATaskState.SUBMITTED);
    sink.updateStatus(req.taskId, A2ATaskState.WORKING);

    const reply = handle.reply;
    const answer: A2AClassifiedIntent = { kind: 'ask_persona', arg: prompt };
    const intent = reply ? (reply.command ?? answer) : classifyA2AIntent(prompt);
    let selection: A2ASelection = { snapshot: '', scope: '' };
    try {
      if (reply?.correction) {
        intent.arg = prompt;
        if (reply.correction === 'water') intent.amountMl = parseWaterAmount(prompt);
      } else if (reply?.command) {
        // A choice is an exact, single-use ID. Never parse it as another command or re-run a fuzzy search.
        if (!reply.scope || !reply.choices?.includes(prompt)) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
          return;
        }
        if (intent.kind === 'manage_meeting') intent.arg = prompt;
        else if (reply.machine) {
          intent.machineName = reply.machine;
          intent.sessionName = prompt;
        } else intent.machineName = prompt;
      }
      const attachmentOnly = req.parts.length > 0 && !req.userInput.trim() &&
        !req.parts.some((p: A2APart): boolean => !!p.text?.trim());
      if (attachmentOnly || (intent.kind !== 'ask_persona' && req.parts.length > 0 &&
        (req.parts.some((part: A2APart): boolean => !part.text || part.url !== undefined || part.filename !== undefined || part.data !== undefined) ||
          (!!req.userInput.trim() && req.userInput.trim() !== prompt)))) {
        // Attached files, structured values and conflicting text are not commands.
        sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
        return;
      }
      if (intent.kind === 'ask_persona') {
        if (!this.hasReplySlot()) throw new Error('xiaoyi_needs_screen');
        handle.dialogue = true;
      }
      const aggregate = intent.kind === 'status' || intent.kind === 'next_meeting' || intent.kind === 'swarm_status';
      if (!aggregate && await this.isLocked()) {
        if (!handle.cancelled) sink.updateStatus(req.taskId, A2ATaskState.REJECTED, this.bridge.formatError(new Error('xiaoyi_unlock_required')));
        return;
      }
      if (handle.cancelled) return;

      if (this.bridge.commandSelection) selection = await this.bridge.commandSelection(req.contextId);
      if (reply?.workspace && selection.scope !== reply.workspace) throw new Error('xiaoyi_needs_screen');
      const binding = req.contextId && this.bridge.getContextConversation
        ? await this.bridge.getContextConversation(req.contextId) : undefined;
      if (handle.cancelled) return;
      const operation: A2AOperation = {
        id: a2aOperationId(req.taskId, req.messageId), selection: selection,
        reserveTarget: (machine: string, session: string): Promise<void> =>
          this.reserveTarget(handle, conversationKey(selection.scope, machine, session),
            legacyConversationKey(selection.scope, machine, session)),
        onCommitted: (): void => { handle.committed = true; }
      };
      const mutation = handle.dialogue || intent.kind === 'add_todo' || intent.kind === 'log_water' ||
        intent.kind === 'send_agent' || intent.kind === 'manage_meeting' || intent.kind === 'voice_capture';
      if (mutation && this.bridge.replayStore) {
        const reserved = await reserveA2AMutation(this.bridge.replayStore, req.taskId, req.messageId, !!reply);
        if (handle.cancelled) return;
        if (!reserved) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
          return;
        }
      }
      const invalidWater = intent.kind === 'log_water' && !!intent.arg && intent.amountMl === undefined;
      const invalidCapture = intent.kind === 'voice_capture' && !validXiaoYiText(intent.arg, intent.captureTarget === 'draft' ? 2000 : 240);
      if (invalidWater || invalidCapture || ((intent.kind === 'add_todo' || intent.kind === 'send_agent') && !intent.arg)) {
        const error = invalidCapture ? 'xy2_capture_empty' : 'xiaoyi_nothing_to_send';
        const message = invalidWater ? undefined : this.bridge.formatError(new Error(error));
        if (!req.contextId || !req.messageId || !this.hasReplySlot()) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, message);
          return;
        }
        this.pendingReplies.set(req.taskId, { contextId: req.contextId, issuedAt: Date.now(), command: intent,
          workspace: selection.scope, correction: invalidWater ? 'water' : 'text' });
        sink.updateStatus(req.taskId, A2ATaskState.INPUT_REQUIRED, message);
        return;
      }

      if (intent.kind === 'next_meeting') {
        if (!this.bridge.checkNextMeeting) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, 'Next meeting check unavailable');
          return;
        }
        const summary = await this.bridge.checkNextMeeting(operation);
        const locked = await this.isLocked();
        if (handle.cancelled) return;
        if (locked && !summary.redacted) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
          return;
        }
        const extras: Record<string, Object> = {};
        extras['liveCount'] = summary.liveCount;
        extras['upcomingCount'] = summary.upcomingCount;
        extras['redacted'] = summary.redacted;
        extras['recordingAllowed'] = summary.recordingAllowed;
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':meeting',
          name: 'persona_next_meeting',
          parts: [{ text: summary.spokenText, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('meeting', locked ? '' : summary.deepLinkUri, extras),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, summary.headline);
        return;
      }

      if (intent.kind === 'manage_meeting') {
        const meetingAction: 'join' | 'skip' = intent.meetingAction === 'skip' ? 'skip' : 'join';
        // Fail closed when recording capability is absent on the bridge.
        const allowed = this.bridge.isRecordingAllowed ? await this.bridge.isRecordingAllowed(operation) : false;
        if (handle.cancelled) return;
        if (!allowed) {
          const refusal = recordingModuleRefusalText(req.locale);
          const readOnlyUri = buildXiaoYiRouteUri(createXiaoYiRoute('recording'));
          sink.addArtifact(req.taskId, {
            artifactId: req.taskId + ':meeting_refused',
            name: 'persona_meeting_refused',
            parts: [{ text: refusal, mediaType: 'text/plain' }],
            metadata: buildCardMetadata('meeting', readOnlyUri),
            append: false,
            lastChunk: true
          });
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, refusal);
          return;
        }
        if (!this.bridge.manageMeetingJoin) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, 'Meeting action unavailable');
          return;
        }
        try {
          const res = await this.bridge.manageMeetingJoin(
            meetingAction,
            intent.arg,
            (): boolean => handle.cancelled,
            reply?.scope, operation
          );
          if (await this.withholdPrivateResult(req, sink, handle, true) || handle.cancelled) return;
          const text = localizedMeetingActionReceipt(res.action, res.title, res.redacted, req.locale);
          sink.addArtifact(req.taskId, {
            artifactId: req.taskId + ':meeting_action',
            name: 'persona_meeting_action_receipt',
            parts: [{ text: text, mediaType: 'text/plain' }],
            metadata: buildCardMetadata('meeting', res.deepLinkUri),
            append: false,
            lastChunk: true
          });
          sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
          return;
        } catch (meetingErr) {
          if (handle.cancelled) return;
          const mErr = meetingErr as Error;
          if (mErr.message === 'xiaoyi_cancelled') throw mErr;
          if (
            mErr.message === 'xiaoyi_unlock_required' ||
            mErr.message === 'xiaoyi_recording_module_off' ||
            mErr.message === 'xy2_meeting_not_found' ||
            mErr.message === 'xy2_meeting_not_skippable' ||
            mErr.message === 'xy2_meeting_not_joinable' ||
            mErr.message === 'xy2_meeting_invalid_action'
          ) {
            const msg = mErr.message === 'xiaoyi_recording_module_off'
              ? recordingModuleRefusalText(req.locale)
              : this.bridge.formatError(mErr);
            sink.addArtifact(req.taskId, {
              artifactId: req.taskId + ':meeting_blocked',
              name: 'persona_meeting_blocked',
              parts: [{ text: msg, mediaType: 'text/plain' }],
              metadata: buildCardMetadata('meeting', buildXiaoYiRouteUri(createXiaoYiRoute('recording'))),
              append: false,
              lastChunk: true
            });
            sink.updateStatus(req.taskId, A2ATaskState.REJECTED, msg);
            return;
          }
          throw mErr;
        }
      }

      if (intent.kind === 'swarm_status') {
        if (!this.bridge.checkSwarmStatus) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, 'Swarm status unavailable');
          return;
        }
        const summary = await this.bridge.checkSwarmStatus(operation);
        const locked = await this.isLocked();
        if (handle.cancelled) return;
        if (locked && !summary.redacted) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
          return;
        }
        const extras: Record<string, Object> = {};
        extras['activeCount'] = summary.activeCount;
        extras['workingCount'] = summary.workingCount;
        extras['totalWorkers'] = summary.totalWorkers;
        extras['progressPercent'] = summary.progressPercent;
        extras['redacted'] = summary.redacted;
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':swarm',
          name: 'persona_swarm_status',
          parts: [{ text: summary.spokenText, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('swarm', locked ? '' : summary.deepLinkUri, extras),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, summary.headline);
        return;
      }

      if (intent.kind === 'voice_capture') {
        const capTarget: 'todo' | 'draft' = intent.captureTarget === 'draft' ? 'draft' : 'todo';
        if (!this.bridge.quickVoiceCapture) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, 'Voice capture unavailable');
          return;
        }
        try {
          const cap = await this.bridge.quickVoiceCapture(
            intent.arg,
            capTarget,
            (): boolean => handle.cancelled, operation
          );
          if (await this.withholdPrivateResult(req, sink, handle, cap.target === 'todo') || handle.cancelled) return;
          const isRedacted = cap.redacted === true || (cap.target === 'todo' && !cap.text);
          const text = cap.target === 'draft'
            ? localizedDraftSaved(req.locale)
            : (isRedacted ? localizedTodoSavedGeneric(req.locale) : localizedTodoReceipt(cap.text, req.locale));
          const extras: Record<string, Object> = {};
          extras['target'] = cap.target;
          extras['autoSend'] = false;
          if (isRedacted) extras['redacted'] = true;
          sink.addArtifact(req.taskId, {
            artifactId: req.taskId + ':capture',
            name: 'persona_voice_capture',
            parts: [{ text: text, mediaType: 'text/plain' }],
            metadata: buildCardMetadata('receipt', cap.deepLinkUri, extras),
            append: false,
            lastChunk: true
          });
          sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
          return;
        } catch (capErr) {
          if (handle.cancelled) return;
          const cErr = capErr as Error;
          if (cErr.message === 'xiaoyi_cancelled') throw cErr;
          if (
            cErr.message === 'xiaoyi_unlock_required' ||
            cErr.message === 'xiaoyi_needs_screen' ||
            cErr.message === 'xy2_capture_empty' ||
            cErr.message === 'xiaoyi_recording_module_off'
          ) {
            const msg = this.bridge.formatError(cErr);
            const fallbackDest = capTarget === 'draft' ? 'share' : 'todos';
            sink.addArtifact(req.taskId, {
              artifactId: req.taskId + ':capture_blocked',
              name: 'persona_voice_capture_blocked',
              parts: [{ text: msg, mediaType: 'text/plain' }],
              metadata: buildCardMetadata('receipt', buildXiaoYiRouteUri(createXiaoYiRoute(fallbackDest))),
              append: false,
              lastChunk: true
            });
            sink.updateStatus(req.taskId, A2ATaskState.REJECTED, msg);
            return;
          }
          throw cErr;
        }
      }

      if (intent.kind === 'start_recording') {
        const allowed = this.bridge.isRecordingAllowed ? await this.bridge.isRecordingAllowed(operation) : false;
        if (handle.cancelled) return;
        if (!allowed) {
          const refusal = recordingModuleRefusalText(req.locale);
          const readOnlyUri = buildXiaoYiRouteUri(createXiaoYiRoute('recording'));
          sink.addArtifact(req.taskId, {
            artifactId: req.taskId + ':recording_refused',
            name: 'persona_recording_refused',
            parts: [{ text: refusal, mediaType: 'text/plain' }],
            metadata: buildCardMetadata('receipt', readOnlyUri),
            append: false,
            lastChunk: true
          });
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED, refusal);
          return;
        }
        const route = createXiaoYiRoute('recording');
        route.autoStart = true;
        const uri = this.bridge.prepareRecordingStart ? await this.bridge.prepareRecordingStart(operation) : buildXiaoYiRouteUri(route);
        if (await this.withholdPrivateResult(req, sink, handle) || handle.cancelled) return;
        const text = localizedOpeningRecording(req.locale);
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':recording',
          name: 'persona_recording_open',
          parts: [{ text: text, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', uri),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
        return;
      }

      if (intent.kind === 'status') {
        const summary = await this.bridge.checkStatus(operation);
        if (handle.cancelled) return;
        const extras: Record<string, Object> = {};
        extras['workingCount'] = summary.workingCount;
        extras['pendingCount'] = summary.pendingCount;
        extras['unreadCount'] = summary.unreadPersonalCount;
        const locked = await this.isLocked();
        const uri = locked ? '' : buildXiaoYiScopedDeepLink('agents', summary.profileId, summary.managerId);
        if (handle.cancelled) return;
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':status',
          name: 'persona_status',
          parts: [{ text: locked ? summary.headline : summary.spokenText, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('status', uri, extras),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, summary.pendingCount > 0 ? A2ATaskState.INPUT_REQUIRED : A2ATaskState.COMPLETED, summary.headline);
        return;
      }

      if (intent.kind === 'inspect_approval') {
        const summary = await this.bridge.checkStatus(operation);
        if (await this.withholdPrivateResult(req, sink, handle) || handle.cancelled) return;
        if (summary.pendingCount > 1) {
          throw new A2AChoiceError(summary.pendingChoices || []);
        }
        const top: XiaoYiInteraction | undefined = summary.topPending;
        if (!top) {
          sink.addArtifact(req.taskId, {
            artifactId: req.taskId + ':approval',
            name: 'persona_approval',
            parts: [{ text: summary.headline, mediaType: 'text/plain' }],
            metadata: buildCardMetadata('status', buildXiaoYiRouteUri(createXiaoYiRoute('agents'))),
            append: false,
            lastChunk: true
          });
          sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, summary.headline);
          return;
        }
        const approvalPlan = buildApprovalPayload(top);
        // AgentCardPayload clips identifiers to 128 characters. Never make a clipped identity actionable.
        const scoped = validXiaoYiId(summary.profileId || '') && (summary.profileId || '').length <= 128 &&
          (!summary.managerId || (validXiaoYiId(summary.managerId) && summary.managerId.length <= 128));
        const target = scoped && validXiaoYiId(top.machineId) && validXiaoYiId(top.sessionId);
        const deepLink = buildXiaoYiScopedDeepLink(target ? 'session' : 'agents', summary.profileId, summary.managerId,
          top.machineId, top.sessionId);
        const extras: Record<string, Object> = {};
        extras['decisionId'] = top.id;
        extras['decisionKind'] = top.kind;
        extras['summary'] = top.summary || top.toolName || top.kind;
        extras['canApproveInline'] = target && validXiaoYiId(top.id) && top.id.length <= 128 && approvalPlan.kind === 'resolve';
        if (summary.profileId) extras['profileId'] = summary.profileId;
        if (summary.managerId) extras['managerId'] = summary.managerId;
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':approval',
          name: 'persona_approval_card',
          parts: [{ text: summary.detail || summary.headline, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('approval', deepLink, extras),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.INPUT_REQUIRED, summary.detail || summary.headline);
        return;
      }

      if (intent.kind === 'add_todo') {
        if (!validXiaoYiText(intent.arg, 512)) {
          sink.updateStatus(req.taskId, A2ATaskState.REJECTED);
          return;
        }
        const saved = await this.bridge.addTodo(intent.arg, '', (): boolean => handle.cancelled, operation);
        if (await this.withholdPrivateResult(req, sink, handle, true) || handle.cancelled) return;
        const text = hasSensitiveXiaoYiText(saved.title) || !saved.title
          ? localizedTodoSavedGeneric(req.locale) : localizedTodoReceipt(saved.title, req.locale);
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':todo',
          name: 'persona_todo_receipt',
          parts: [{ text: text, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', saved.deepLinkUri),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
        return;
      }

      if (intent.kind === 'log_water') {
        const logged = await this.bridge.logWater(intent.amountMl, (): boolean => handle.cancelled, operation);
        if (await this.withholdPrivateResult(req, sink, handle, true) || handle.cancelled) return;
        const text = localizedWaterReceipt(logged.recordedMl, logged.todayMl, logged.goalMl, req.locale);
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':water',
          name: 'persona_water_receipt',
          parts: [{ text: text, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', logged.deepLinkUri),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
        return;
      }

      if (intent.kind === 'search_kb') {
        const hits = await this.bridge.searchKnowledge(intent.arg, operation);
        if (await this.withholdPrivateResult(req, sink, handle) || handle.cancelled) return;
        const text = hits.length === 0
          ? localizedKbEmpty(intent.arg, req.locale)
          : hits.slice(0, 5).map((h: A2AKnowledgeHit): string => h.path + (h.line ? ': ' + h.line : '')).join('\n');
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':kb',
          name: 'persona_knowledge_hits',
          parts: [{ text: clipChars(text, MAX_CHUNK_CHARS), mediaType: 'text/plain' }],
          metadata: buildCardMetadata('answer', buildXiaoYiRouteUri(createXiaoYiRoute('knowledge'))),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
        return;
      }

      if (intent.kind === 'send_agent') {
        const sent = await this.bridge.sendAgentTask(intent.arg, intent.machineName || '', intent.sessionName || '',
          (): boolean => handle.cancelled, reply?.scope, operation);
        if (await this.withholdPrivateResult(req, sink, handle, true) || handle.cancelled) return;
        const text = localizedAgentReceipt(sent.sessionTitle, sent.machineName, req.locale);
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':agent',
          name: 'persona_agent_receipt',
          parts: [{ text: text, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', sent.deepLinkUri),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED, text);
        return;
      }

      // General Persona Assistant dialogue with contextId persistence & incremental streaming.
      if (!handle.claim && this.bridge.replayStore && !await hasQuestionCapacity(this.bridge.replayStore)) {
        throw new Error('xiaoyi_needs_screen');
      }
      const existingBinding = binding;
      if (handle.cancelled) return;
      if (handle.reply && this.bridge.getContextConversation && !existingBinding) throw new Error('xiaoyi_needs_screen');
      if (existingBinding) {
        if (!validXiaoYiId(existingBinding.machineId) || !validXiaoYiId(existingBinding.sessionId)) throw new Error('xiaoyi_needs_screen');
        await operation.reserveTarget(existingBinding.machineId, existingBinding.sessionId);
        if (handle.cancelled) return;
        handle.machineId = existingBinding.machineId;
        handle.sessionId = existingBinding.sessionId;
      }

      const artifactId = req.taskId + ':answer';
      let emittedText = '';
      let chunkCount = 0;
      let emittedFinalChunk = false;

      const publishProgress = (fullText: string, done: boolean): void => {
        if (handle.cancelled || emittedFinalChunk) return;
        const isPrefix = fullText.startsWith(emittedText);
        if (isPrefix) {
          const delta = fullText.slice(emittedText.length);
          if (delta) {
            emittedText = fullText;
            const slices = splitTextChunks(delta, MAX_CHUNK_CHARS);
            for (let i = 0; i < slices.length; i++) {
              const isLast = done && i === slices.length - 1;
              sink.addArtifact(req.taskId, {
                artifactId: artifactId,
                name: 'persona_answer',
                parts: [{ text: slices[i], mediaType: 'text/plain' }],
                append: chunkCount > 0,
                lastChunk: isLast
              });
              chunkCount++;
              if (isLast) emittedFinalChunk = true;
            }
          } else if (done && chunkCount > 0 && !emittedFinalChunk) {
            sink.addArtifact(req.taskId, {
              artifactId: artifactId,
              name: 'persona_answer',
              parts: [{ text: '', mediaType: 'text/plain' }],
              append: true,
              lastChunk: true
            });
            emittedFinalChunk = true;
          }
        } else if (fullText) {
          emittedText = fullText;
          const slices = splitTextChunks(fullText, MAX_CHUNK_CHARS);
          for (let i = 0; i < slices.length; i++) {
            const isLast = done && i === slices.length - 1;
            sink.addArtifact(req.taskId, {
              artifactId: artifactId,
              name: 'persona_answer',
              parts: [{ text: slices[i], mediaType: 'text/plain' }],
              append: i > 0,
              lastChunk: isLast
            });
            chunkCount++;
            if (isLast) emittedFinalChunk = true;
          }
        } else if (done && chunkCount > 0 && !emittedFinalChunk) {
          sink.addArtifact(req.taskId, {
            artifactId: artifactId,
            name: 'persona_answer',
            parts: [{ text: '', mediaType: 'text/plain' }],
            append: true,
            lastChunk: true
          });
          emittedFinalChunk = true;
        }
      };
      let acceptingProgress = true;
      let progressLocked = false;
      let progressQueue = Promise.resolve();
      let askResult: A2AAskResult;
      try {
        askResult = await this.bridge.askPersona(
          prompt, existingBinding ? existingBinding.sessionId : '', existingBinding ? existingBinding.machineId : '',
          (text: string, done: boolean): void => {
            if (!acceptingProgress || handle.cancelled) return;
            progressQueue = progressQueue.then(async (): Promise<void> => {
              if (progressLocked || handle.cancelled) return;
              progressLocked = await this.isLocked();
              if (!progressLocked) publishProgress(text, done);
            });
          },
          (): boolean => handle.cancelled || progressLocked,
          (machineId: string, sessionId: string): void => {
            if (!acceptingProgress || handle.cancelled) return;
            handle.machineId = machineId;
            handle.sessionId = sessionId;
          },
          req.contextId, operation
        );
        operation.onCommitted();
      } finally {
        acceptingProgress = false;
        handle.machineId = '';
        handle.sessionId = '';
        await progressQueue;
      }

      if (handle.cancelled) return;
      if (progressLocked) {
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
        return;
      }
      if (req.contextId && askResult.machineId && askResult.sessionId && this.bridge.setContextConversation) {
        try {
          await this.bridge.setContextConversation(req.contextId, askResult.machineId, askResult.sessionId);
        } catch (_) {
          // Best-effort context binding persistence; never drop a completed answer.
        }
        if (handle.cancelled) return;
      }

      const canReply = !!askResult.askUserPrompt && !!req.contextId && !!req.messageId &&
        validXiaoYiId(askResult.machineId) && validXiaoYiId(askResult.sessionId);
      if (canReply) {
        // Only the native bridge owns the resolved target before POST. Never
        // manufacture a durable claim after dispatch. Refresh it without a gap.
        if (this.bridge.replayStore && !handle.claim) throw new Error('xiaoyi_needs_screen');
        await operation.reserveTarget(askResult.machineId, askResult.sessionId);
      }
      if (await this.withholdPrivateResult(req, sink, handle, true) || handle.cancelled) return;
      if (canReply && handle.claim && this.pendingReplies.size < MAX_PENDING_REPLIES) {
        if (chunkCount > 0 && !emittedFinalChunk) {
          sink.addArtifact(req.taskId, {
            artifactId: artifactId,
            name: 'persona_answer',
            parts: [{ text: '', mediaType: 'text/plain' }],
            append: true,
            lastChunk: true
          });
          emittedFinalChunk = true;
        }
        const extras: Record<string, Object> = {};
        extras['prompt'] = askResult.askUserPrompt;
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':ask_user',
          name: 'persona_input_required',
          parts: [{ text: clipChars(askResult.askUserPrompt, MAX_CHUNK_CHARS), mediaType: 'text/plain' }],
          metadata: buildCardMetadata('answer', askResult.deepLinkUri, extras),
          append: false,
          lastChunk: true
        });
        if (handle.cancelled) return;
        this.pendingReplies.set(req.taskId, { contextId: req.contextId, issuedAt: handle.claim.issuedAt,
          workspace: selection.scope, claim: handle.claim });
        handle.dialogue = false;
        try {
          sink.updateStatus(req.taskId, A2ATaskState.INPUT_REQUIRED, askResult.askUserPrompt);
          handle.claim = undefined;
        } catch (error) {
          this.pendingReplies.delete(req.taskId);
          throw error as Error;
        }
        return;
      }

      if (chunkCount === 0) {
        const finalText = askResult.answer || (askResult.askUserPrompt
          ? this.bridge.formatError(new Error('xiaoyi_needs_screen')) : localizedStillThinking(req.locale));
        const slices = splitTextChunks(finalText, MAX_CHUNK_CHARS);
        for (let i = 0; i < slices.length; i++) {
          sink.addArtifact(req.taskId, {
            artifactId: artifactId,
            name: 'persona_answer',
            parts: [{ text: slices[i], mediaType: 'text/plain' }],
            metadata: i === 0 ? buildCardMetadata('answer', askResult.deepLinkUri) : undefined,
            append: i > 0,
            lastChunk: i === slices.length - 1
          });
        }
      } else if (!emittedFinalChunk) {
        const finalAnswer = askResult.answer || '';
        if (finalAnswer && finalAnswer.startsWith(emittedText)) {
          const remaining = finalAnswer.slice(emittedText.length);
          if (remaining) {
            const slices = splitTextChunks(remaining, MAX_CHUNK_CHARS);
            for (let i = 0; i < slices.length; i++) {
              sink.addArtifact(req.taskId, {
                artifactId: artifactId,
                name: 'persona_answer',
                parts: [{ text: slices[i], mediaType: 'text/plain' }],
                append: true,
                lastChunk: i === slices.length - 1
              });
            }
          } else {
            sink.addArtifact(req.taskId, {
              artifactId: artifactId,
              name: 'persona_answer',
              parts: [{ text: '', mediaType: 'text/plain' }],
              append: true,
              lastChunk: true
            });
          }
        } else if (finalAnswer) {
          const slices = splitTextChunks(finalAnswer, MAX_CHUNK_CHARS);
          for (let i = 0; i < slices.length; i++) {
            sink.addArtifact(req.taskId, {
              artifactId: artifactId,
              name: 'persona_answer',
              parts: [{ text: slices[i], mediaType: 'text/plain' }],
              append: i > 0,
              lastChunk: i === slices.length - 1
            });
          }
        } else {
          sink.addArtifact(req.taskId, {
            artifactId: artifactId,
            name: 'persona_answer',
            parts: [{ text: '', mediaType: 'text/plain' }],
            append: true,
            lastChunk: true
          });
        }
      }
      sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
    } catch (error) {
      if (handle.cancelled) return;
      const err = error as Error;
      if (handle.committed && err.message === 'xiaoyi_unlock_required') {
        sink.updateStatus(req.taskId, A2ATaskState.COMPLETED);
        return;
      }
      if (err.message === 'xiaoyi_cancelled') {
        sink.updateStatus(req.taskId, A2ATaskState.CANCELED);
        return;
      }
      if (await this.withholdPrivateResult(req, sink, handle, handle.committed) || handle.cancelled) return;
      if (err.message === 'xiaoyi_ambiguous' || err.message === 'xy2_meeting_ambiguous') {
        const failure = err as A2AChoiceError;
        const choices = safeChoices(failure);
        if (failure.choiceScope && choices.length > 1 && req.contextId && req.messageId &&
          (intent.kind === 'send_agent' || intent.kind === 'manage_meeting') && this.hasReplySlot()) {
          this.pendingReplies.set(req.taskId, { contextId: req.contextId, issuedAt: Date.now(), command: intent,
            choices: choices, scope: failure.choiceScope, machine: failure.choiceMachine, workspace: selection.scope });
        }
        const question = this.bridge.formatError(new Error(err.message));
        const message = choices.length ? question + '\n' + choices.join('\n') : question;
        const extras: Record<string, Object> = {};
        extras['choices'] = choices;
        const meeting = err.message === 'xy2_meeting_ambiguous';
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':choice', name: 'persona_input_required',
          parts: [{ text: message, mediaType: 'text/plain' }],
          metadata: buildCardMetadata(meeting ? 'meeting' : 'answer', buildXiaoYiRouteUri(createXiaoYiRoute(meeting ? 'recording' : 'agents')), extras),
          append: false, lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.INPUT_REQUIRED, message);
        return;
      }
      const message = this.bridge.formatError(err);
      if (err.message === 'xiaoyi_needs_screen' || err.message === 'xiaoyi_unlock_required' || err.message === 'xiaoyi_recording_module_off') {
        sink.updateStatus(req.taskId, A2ATaskState.REJECTED, message);
      } else if (isAuthError(err)) {
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':auth',
          name: 'persona_auth_required',
          parts: [{ text: message, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', buildXiaoYiRouteUri(createXiaoYiRoute('assistant'))),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.AUTH_REQUIRED, message);
      } else {
        sink.addArtifact(req.taskId, {
          artifactId: req.taskId + ':error',
          name: 'persona_error',
          parts: [{ text: message, mediaType: 'text/plain' }],
          metadata: buildCardMetadata('receipt', buildXiaoYiRouteUri(createXiaoYiRoute('assistant'))),
          append: false,
          lastChunk: true
        });
        sink.updateStatus(req.taskId, A2ATaskState.FAILED, message);
      }
    }
  }
}
