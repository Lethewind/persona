import { common } from '@kit.AbilityKit';
import { screenLock } from '@kit.BasicServicesKit';
import { i18n } from '@kit.LocalizationKit';
import { util } from '@kit.ArkTS';
import { clientLocale } from '../core/ClientLocale';
import { scopeKey } from '../core/Domain';
import type { HubAccess } from '../core/HubAccess';
import {
  assistantWatchPausePath,
  assistantWatchResumePath,
  assistantWatchesPath,
  parseAssistantWatchMutationResponse,
  parseAssistantWatchesListResponse
} from '../core/AssistantWatches';
import type { HarmonyAssistantWatch } from '../core/AssistantWatches';
import {
  MEETINGS_JOIN_PATH,
  buildMeetingBookingSkipRequest,
  buildMeetingJoinEventRequest,
  meetingsBookingSkipPath,
  meetingsUpcomingPath,
  parseMeetingsUpcoming,
  parseStrictRfc3339Ms
} from '../core/MeetingsBooking';
import type { MeetingOccurrenceView } from '../core/MeetingsBooking';
import type {
  XiaoYiInteraction,
  XiaoYiMachine,
  XiaoYiMeetingOccurrence,
  XiaoYiMeetingSummary,
  XiaoYiMeetingTargetQuery,
  XiaoYiMuteRules,
  XiaoYiPushItem,
  XiaoYiSession,
  XiaoYiStatusSummary,
  XiaoYiSwarmItem,
  XiaoYiSwarmSummary,
  XiaoYiTranscriptEntry,
  XiaoYiWatchRule,
  XiaoYiWatchesSummary
} from '../core/XiaoYiActions';
import {
  buildApprovalPayload,
  buildPushItem,
  buildXiaoYiScopedDeepLink,
  enqueueOutboxItem,
  extractLatestAssistantAnswer,
  extractPublishedModules,
  formatStatusSummary,
  formatWatchesSummary,
  hasSensitiveXiaoYiText,
  isInteractionClosed,
  isRecordingModuleAllowed,
  parseStoredHubModules,
  planXiaoYiVoiceCapture,
  pruneOutboxItems,
  sanitizeXiaoYiId,
  selectLiveSession,
  selectMachine,
  selectPendingApprovals,
  selectWatchRule,
  selectXiaoYiMeetingTarget,
  serializeStoredHubModules,
  summarizeXiaoYiNextMeetings,
  summarizeXiaoYiSwarmStatus,
  takeOutboxBatch,
  validXiaoYiId,
  validXiaoYiText
} from '../core/XiaoYiActions';
import { approvalImpact } from '../core/ApprovalExplanation';
import { evaluateInteractiveApprovalSafety } from '../core/XiaoYiInteractiveCardState';
import type { A2AOperation, A2ASelection } from '../core/XiaoYiA2AEngine';
import type { A2AReplayStore, QuestionClaim } from '../core/XiaoYiA2AReplay';
import { conversationKey, releaseQuestion, reserveQuestion } from '../core/XiaoYiA2AReplay';
import { validA2AId } from '../core/XiaoYiIntentCatalog';
import { XiaoYiRoute, buildXiaoYiRouteUri, createXiaoYiRoute, sanitizeHttpUrl } from '../core/XiaoYiRoutes';
import { loadAgentSetups, RecentAgentSetup } from '../models/AgentLaunchChoices';
import { intakeAmount, intakeRoute } from '../models/HealthIntake';
import { HubProfile, Wire } from '../models/Wire';
import { taskAckRow, domainDetailRow, isRouteAbsenceFailure } from '../models/TaskRouteCompat';
import type { RouteAbsenceEvidence } from '../models/TaskRouteCompat';
import { CredentialVault } from '../platform/CredentialVault';
import { Pairing } from '../platform/Pairing';
import { EndpointConfig, HttpFailure, HubTransport } from '../platform/HubTransport';
import { LocalStore } from '../platform/LocalStore';

const HEALTH_QUERY: string = '?space=health';
const MAX_A2A_CONTEXTS: number = 64;
const CONTEXT_TTL_MS: number = 24 * 60 * 60 * 1000;
const DEFAULT_ASK_TIMEOUT_MS: number = 24000;
const HEALTH_PROBE_TIMEOUT_MS: number = 2500;
const POLL_INTERVAL_MS: number = 900;

export class HeadlessHubFailure extends Error {
  readonly code: string;
  readonly host: string;
  readonly target: string;
  /** Original HTTP status when the failure came from an HttpFailure (route-absence classification). */
  readonly status: number;
  /** Original error body, retained so callers can distinguish router 404/405 from handler refusals. */
  readonly rawBody: string;
  readonly choices: string[];
  choiceScope: string = '';
  choiceMachine: string = '';
  constructor(code: string, host: string = '', target: string = '', status: number = 0, rawBody: string = '', choices: string[] = []) {
    super(code);
    this.name = 'HeadlessHubFailure';
    this.code = code;
    this.host = host;
    this.target = target;
    this.status = status;
    this.rawBody = rawBody;
    this.choices = Array.from(new Set<string>(choices.filter((id: string): boolean => validXiaoYiId(id)))).slice(0, 8);
  }
}

export interface HeadlessAskOptions {
  operation?: A2AOperation;
  contextId?: string;
  conversationId?: string;
  machineId?: string;
  timeoutMs?: number;
  onProgress?: (text: string, done: boolean) => void;
  onTarget?: (machineId: string, sessionId: string) => void;
  isCancelled?: () => boolean;
}

export interface HeadlessAskResult {
  answer: string;
  pending: boolean;
  machineId: string;
  sessionId: string;
  profileId: string;
  managerId: string;
  deepLinkUri: string;
  askUserPrompt: string;
}

export interface HeadlessSendTaskResult {
  machineId: string;
  machineName: string;
  sessionId: string;
  sessionTitle: string;
  createdNew: boolean;
  deepLinkUri: string;
}

export interface HeadlessApproveResult {
  approved: boolean;
  needsScreen: boolean;
  decisionId: string;
  summary: string;
  reason: string;
  deepLinkUri: string;
}

export interface HeadlessTodoResult {
  id: string;
  title: string;
  deepLinkUri: string;
}

export interface HeadlessWaterResult {
  recordedMl: number;
  todayMl: number;
  goalMl: number;
  deepLinkUri: string;
}

export interface HeadlessKnowledgeResult {
  hits: HeadlessKnowledgeHit[];
  deepLinkUri: string;
}

export interface HeadlessPushResult {
  deepLinkUri: string;
  status: 'sent' | 'queued';
  newCount: number;
  hasDestination: boolean;
  queuedCount: number;
}

export interface HeadlessKnowledgeHit {
  path: string;
  line: string;
}

export interface HeadlessContextBinding {
  machineId: string;
  sessionId: string;
  updatedAt: number;
}

export interface HeadlessRecordingStartResult {
  allowed: boolean;
  deepLinkUri: string;
}

export interface HeadlessDiagnosticReport {
  paired: boolean;
  profileName: string;
  hubHost: string;
  credentialReadable: boolean;
  sshTunnelOnly: boolean;
  hubReachable: boolean;
  recordingAllowed: boolean;
  onlineMachines: number;
  totalMachines: number;
  errorCode: string;
}

export interface HeadlessWatchesResult {
  watches: XiaoYiWatchRule[];
  summary: XiaoYiWatchesSummary;
  profileId?: string;
  managerId?: string;
  deepLinkUri: string;
}

export interface HeadlessWatchToggleResult {
  watchId: string;
  title: string;
  status: 'watching' | 'paused';
  action: 'pause' | 'resume';
  profileId: string;
  managerId: string;
  deepLinkUri: string;
}

export interface HeadlessNextMeetingResult {
  summary: XiaoYiMeetingSummary;
  profileId?: string;
  managerId?: string;
  deepLinkUri: string;
}

export interface HeadlessManageMeetingResult {
  meetingId: string;
  action: 'join' | 'skip';
  title: string;
  redacted: boolean;
  profileId: string;
  managerId: string;
  deepLinkUri: string;
}

export interface HeadlessSwarmStatusResult {
  summary: XiaoYiSwarmSummary;
  profileId?: string;
  managerId?: string;
  deepLinkUri: string;
}

export interface HeadlessVoiceCaptureResult {
  target: 'todo' | 'draft';
  id: string;
  text: string;
  redacted: boolean;
  autoSend: boolean;
  deepLinkUri: string;
}

type SshRouteMode = 'none' | 'fallback' | 'required';

interface ActiveHubConnection {
  profile: HubProfile;
  scope: string;
  // Snapshot the selection before resolving a legacy manager or routing a root request.
  selectedManager: string;
  host: string;
  sshFallback: boolean;
  transport: HubTransport;
  isCancelled?: () => boolean;
}

function ambiguous(choices: string[], scope: string = '', machine: string = ''): HeadlessHubFailure {
  const error = new HeadlessHubFailure('xiaoyi_ambiguous', '', '', 0, '', choices);
  error.choiceScope = scope;
  error.choiceMachine = machine;
  return error;
}

// A scoped endpoint may omit ownership. Never merge explicit foreign owners or conflicting aliases.
function assertOwner(row: Record<string, Object>, profile: HubProfile): void {
  for (const key of ['manager', 'manager_id', 'managerId']) {
    if (Wire.has(row, key) && row[key] !== profile.manager) {
      throw ambiguous([profile.manager, Wire.text(row, key)]);
    }
  }
  for (const key of ['group', 'profile_id', 'profileId', 'hub_id', 'hubId']) {
    const expected = key === 'hub_id' || key === 'hubId' ? (profile.hubId || profile.id) : profile.id;
    if (Wire.has(row, key) && row[key] !== expected) throw ambiguous([expected, Wire.text(row, key)]);
  }
}

function assertResponseScope(response: Record<string, Object>, profile: HubProfile): void {
  assertOwner(response, profile);
  for (const key of ['session', 'watch', 'task', 'todo']) assertOwner(Wire.object(response, key), profile);
  for (const key of ['sessions', 'interactions', 'watches', 'events', 'conversations', 'hits']) {
    for (const row of Wire.rows(response, key)) {
      assertOwner(row, profile);
      if (key === 'interactions') {
        const nested = Wire.object(row, 'interaction');
        assertOwner(nested, profile);
        for (const field of ['id', 'machine_id', 'session_id', 'kind']) {
          if (Wire.has(row, field) && Wire.has(nested, field) && row[field] !== nested[field]) {
            throw ambiguous([Wire.text(row, field), Wire.text(nested, field)]);
          }
        }
      }
    }
  }
}

/** Device clients receive the whole fleet, even on a manager-scoped connection. */
function scopedMachines(response: Record<string, Object>, profile: HubProfile, query: string = ''): XiaoYiMachine[] {
  const rows = Wire.rows(response, 'machines');
  const owned: Record<string, Object>[] = [];
  const foreign: Record<string, Object>[] = [];
  for (const row of rows) {
    try {
      assertOwner(row, profile);
      owned.push(row);
    } catch (error) {
      if (!(error instanceof HeadlessHubFailure) || error.code !== 'xiaoyi_ambiguous') throw error as Error;
      foreign.push(row);
    }
  }
  // A conflicting identity or explicit name must not silently resolve to the local copy.
  const ids = new Set<string>(owned.map((row: Record<string, Object>): string => Wire.text(row, 'id')));
  for (const row of foreign) {
    if (ids.has(Wire.text(row, 'id')) || (query && selectMachine(decodeMachines([row]), query).errorCode !== 'xiaoyi_machine_not_found')) {
      assertOwner(row, profile);
    }
  }
  return decodeMachines(owned);
}

function segment(value: string): string {
  return encodeURIComponent(value);
}

function extractHostLabel(baseUrl: string): string {
  const match = /^https?:\/\/([^/?#]+)/i.exec(baseUrl || '');
  return match ? match[1] : '';
}

function mapHttpError(error: Error, host: string, target: string = ''): HeadlessHubFailure {
  if (error instanceof HeadlessHubFailure) return error;
  if (error instanceof HttpFailure) {
    if (error.status === 401 || error.status === 403) return new HeadlessHubFailure('xiaoyi_auth_expired', host, target, error.status, error.rawBody);
    if (error.status === 410) return new HeadlessHubFailure('xiaoyi_already_handled', host, target, error.status, error.rawBody);
    if (error.status === 404) return new HeadlessHubFailure('xiaoyi_hub_update_required', host, target, error.status, error.rawBody);
    if (error.status === 429) return new HeadlessHubFailure('xiaoyi_rate_limited', host, target, error.status, error.rawBody);
    if (error.status === 502 || error.status === 503 || error.status === 504) {
      return new HeadlessHubFailure('xiaoyi_offline', host, target, error.status, error.rawBody);
    }
    if (error.code === 'timeout' || error.message === 'timeout') {
      return new HeadlessHubFailure('xiaoyi_timeout', host, target, error.status, error.rawBody);
    }
    if (error.status === 0) return new HeadlessHubFailure('xiaoyi_offline', host, target, error.status, error.rawBody);
    return new HeadlessHubFailure(error.code || 'xiaoyi_failed', host, target, error.status, error.rawBody);
  }
  const msg = error.message || '';
  if (msg.includes('timeout')) return new HeadlessHubFailure('xiaoyi_timeout', host, target);
  if (msg === 'offline' || msg.includes('network') || msg.includes('connect')) {
    return new HeadlessHubFailure('xiaoyi_offline', host, target);
  }
  return new HeadlessHubFailure('xiaoyi_failed', host, target);
}

function isTransientPushError(error: Error): boolean {
  if (error instanceof HttpFailure) {
    return error.status === 0 || error.status === 502 || error.status === 503 || error.status === 504;
  }
  return error instanceof HeadlessHubFailure && (error.code === 'xiaoyi_offline' || error.code === 'xiaoyi_timeout');
}

/**
 * Build the route-absence evidence from either an HttpFailure or the HeadlessHubFailure that
 * requestJson/mapHttpError produces (the latter preserves status/rawBody). Duck-typed via Wire so
 * Node test doubles work too.
 */
function routeAbsenceEvidence(error: Error): RouteAbsenceEvidence | undefined {
  const rec = error as Object as Record<string, Object>;
  const status = Wire.number(rec, 'status');
  if (!status) return undefined;
  return { status: status, code: Wire.text(rec, 'code'), rawBody: Wire.text(rec, 'rawBody') };
}

function sleepMs(ms: number): Promise<void> {
  return new Promise<void>((resolve) => {
    setTimeout(resolve, ms);
  });
}

function decodeMachines(rows: Record<string, Object>[]): XiaoYiMachine[] {
  return rows.map((row: Record<string, Object>): XiaoYiMachine => {
    const id = Wire.text(row, 'id');
    const trust = Wire.text(row, 'trust');
    const trusted = (!trust || trust === 'trusted' || trust === 'confirmed') &&
      (!Wire.has(row, 'trusted') || Wire.bool(row, 'trusted')) && !Wire.bool(row, 'pending_confirm') && !Wire.bool(row, 'pending');
    return {
      id: id,
      name: Wire.text(row, 'name', Wire.text(row, 'title', id)),
      online: Wire.bool(row, 'online'),
      trusted: trusted,
      manager: Wire.text(row, 'manager', Wire.text(row, 'manager_id'))
    };
  });
}

function decodeSessions(rows: Record<string, Object>[]): XiaoYiSession[] {
  return rows.map((row: Record<string, Object>): XiaoYiSession => {
    const id = Wire.text(row, 'session_id', Wire.text(row, 'id'));
    const caps = Wire.object(row, 'capabilities');
    const requiresSend = !!Wire.text(row, 'source_kind') || Wire.has(caps, 'send');
    const readOnly = Wire.bool(row, 'read_only', Wire.has(row, 'read_only')) || Wire.text(row, 'source_kind') === 'identity_conflict';
    const canSend = !readOnly && !Wire.bool(row, 'archived') && Wire.bool(caps, 'send', !requiresSend);
    return {
      id: id,
      machineId: Wire.text(row, 'machine_id', Wire.text(row, 'machine')),
      title: Wire.text(row, 'title', Wire.text(row, 'name', id)),
      status: Wire.text(row, 'status'),
      state: Wire.text(row, 'state', Wire.text(row, 'status')),
      updatedAt: Wire.text(row, 'updated_at'),
      assistant: Wire.bool(row, 'assistant'),
      quiet: Wire.bool(row, 'quiet') || !!Wire.text(Wire.object(row, 'todo'), 'id'),
      muted: Wire.bool(row, 'muted'),
      spaceName: Wire.text(row, 'space_name'),
      unreadCount: Wire.number(row, 'unread_count', Wire.number(row, 'unread')),
      canSend: canSend
    };
  });
}

function requiresForegroundReview(data: Record<string, Object>, id: string, kind: string): boolean {
  if (Wire.bool(data, 'display_only') || Wire.text(data, 'mirror_of') || Wire.bool(data, 'outward_write') ||
    Wire.has(data, 'message_preview') || !evaluateInteractiveApprovalSafety(data, 'approval', id, kind, true).canApproveInline) return true;
  if (kind !== 'permission') return false;
  if (Wire.text(data, 'kind') !== kind || Wire.has(data, 'decision_class') ||
    (Wire.has(data, 'tool_input') && hasSensitiveXiaoYiText(JSON.stringify(data['tool_input'])))) return true;
  // The visible summary is not the operation. Use the canonical arguments and defer unknown effects.
  const impact = approvalImpact(data);
  return impact !== undefined && impact !== 'local_read';
}

// Never let a nested display row hide a stricter envelope. Conflicting tool
// arguments and plan modes cannot safely be combined into an inline approval.
function outerRequiresReview(row: Record<string, Object>, data: Record<string, Object>, id: string, kind: string): boolean {
  if (row === data) return false;
  if (Wire.bool(row, 'display_only') || Wire.text(row, 'mirror_of') || Wire.bool(row, 'outward_write') ||
    Wire.has(row, 'message_preview') || Wire.has(row, 'decision_class') ||
    !evaluateInteractiveApprovalSafety(row, 'approval', id, kind, true).canApproveInline) return true;
  for (const key of ['tool_name', 'tool_input', 'plan_then']) {
    if (Wire.has(row, key) && JSON.stringify(row[key]) !== JSON.stringify(data[key])) return true;
  }
  return false;
}

function decodeInteractions(rows: Record<string, Object>[]): XiaoYiInteraction[] {
  return rows.map((row: Record<string, Object>): XiaoYiInteraction => {
    const nested = Wire.object(row, 'interaction');
    const data = Object.keys(nested).length > 0 ? nested : row;
    const id = Wire.text(data, 'id', Wire.text(row, 'id'));
    const kind = Wire.text(data, 'kind', Wire.text(row, 'kind'));
    const sources = data === row ? [data] : [data, row];
    const outerStatus = Wire.text(row, 'status', 'open');
    const hasRequiredFields = sources.some((source: Record<string, Object>): boolean =>
      Wire.rows(source, 'fields').some((f: Record<string, Object>): boolean => !Wire.bool(f, 'optional')));
    const hasSenderOptions = sources.some((source: Record<string, Object>): boolean => Wire.rows(source, 'sender_options').length > 0);
    const hasEditableText = sources.some((source: Record<string, Object>): boolean => typeof source['editable_text'] === 'string');
    const lintReport = Wire.object(data, 'lint_report');
    const hasVoiceLintHardBlocks = Wire.rows(lintReport, 'hard_blocks').length > 0 ||
      Wire.rows(Wire.object(row, 'lint_report'), 'hard_blocks').length > 0;
    return {
      id: id,
      machineId: Wire.text(data, 'machine_id', Wire.text(row, 'machine_id')),
      sessionId: Wire.text(data, 'session_id', Wire.text(row, 'session_id')),
      kind: kind,
      status: isInteractionClosed(outerStatus) ? outerStatus : Wire.text(data, 'status', outerStatus),
      summary: Wire.text(data, 'summary', Wire.text(data, 'plan', Wire.text(data, 'prompt', Wire.text(data, 'question')))),
      toolName: Wire.text(data, 'tool_name'),
      createdAt: Wire.text(data, 'created_at', Wire.text(row, 'created_at')),
      delegating: Wire.bool(data, 'delegating') || Wire.bool(row, 'delegating'),
      muted: Wire.bool(data, 'muted') || Wire.bool(row, 'muted'),
      quiet: Wire.bool(data, 'quiet') || Wire.bool(row, 'quiet'),
      planThen: Wire.text(data, 'plan_then'),
      hasRequiredFields: hasRequiredFields,
      hasSenderOptions: hasSenderOptions,
      hasEditableText: hasEditableText,
      requiresAppReview: outerRequiresReview(row, data, id, kind) || requiresForegroundReview(data, id, kind),
      hasVoiceLintHardBlocks: hasVoiceLintHardBlocks
    };
  });
}

function decodeTranscriptEntries(rows: Record<string, Object>[]): XiaoYiTranscriptEntry[] {
  return rows.map((row: Record<string, Object>): XiaoYiTranscriptEntry => {
    return {
      seq: Wire.number(row, 'seq'),
      kind: Wire.text(row, 'kind'),
      role: Wire.text(row, 'role'),
      text: Wire.text(row, 'text')
    };
  });
}

function sessionRouteUri(profileId: string, managerId: string, machineId: string, sessionId: string): string {
  const route: XiaoYiRoute = createXiaoYiRoute('session');
  route.profile = profileId;
  route.manager = managerId;
  route.machine = machineId;
  route.session = sessionId;
  return buildXiaoYiRouteUri(route);
}

/**
 * UI-independent Hub service usable from EntryAbility, AgentExtensionAbility,
 * AgentUIExtensionAbility, and InsightIntentEntryExecutor.
 */
export class HeadlessHubService implements A2AReplayStore {
  private readonly replayKey: string = 'xiaoyi:a2a-replay:v1';
  private readonly questionsKey: string = 'xiaoyi:a2a-questions:v1';
  private readonly context: common.Context;
  private readonly local: LocalStore;
  private readonly vault: CredentialVault;
  private opened: boolean = false;
  // A live SDK conversation cannot silently move to a newly selected Hub or manager.
  private readonly contextOwners: Map<string, string> = new Map();

  constructor(context: common.Context, dbName: string = 'persona.db') {
    this.context = context;
    this.local = new LocalStore(dbName);
    this.vault = new CredentialVault(context);
  }

  private async ensureOpen(): Promise<void> {
    if (this.opened) return;
    await this.local.open(this.context);
    this.opened = true;
  }

  async readReplay(questions: boolean = false): Promise<string> {
    await this.ensureOpen();
    return this.local.get(questions ? this.questionsKey : this.replayKey);
  }

  async replaceReplay(previous: string, next: string, questions: boolean = false): Promise<boolean> {
    const key = questions ? this.questionsKey : this.replayKey;
    const values = new Map<string, string>();
    const expected = new Map<string, string>();
    values.set(key, next);
    expected.set(key, previous);
    try {
      await this.local.updateRecords(key, this.local.revision(key), values, [], (): boolean => this.opened, expected);
      return true;
    } catch (error) {
      if ((error as Error).message === 'request_updated') return false;
      throw error as Error;
    }
  }

  async close(): Promise<void> {
    if (!this.opened) return;
    this.opened = false;
    try {
      await this.local.close();
    } catch (_) {
      // Ignore store close failures during extension teardown.
    }
  }

  /** Fail-closed screen-lock check: returns true if locked or if lock state cannot be verified. */
  async isDeviceLocked(): Promise<boolean> {
    try {
      return await screenLock.isScreenLocked() !== false;
    } catch (_) {
      return true;
    }
  }

  async requireUnlocked(): Promise<void> {
    if (await this.isDeviceLocked()) throw new HeadlessHubFailure('xiaoyi_unlock_required');
  }

  effectiveLocale(): string {
    try {
      return clientLocale(i18n.getSystemLanguage());
    } catch (_) {
      return 'en';
    }
  }

  private async loadActiveProfile(requestedProfileId: string = ''): Promise<HubProfile> {
    await this.ensureOpen();
    const saved = Wire.parse(await this.local.get('profiles'));
    const profiles = Wire.rows(saved, 'profiles').map((item: Record<string, Object>): HubProfile => {
      const profile = new HubProfile(Wire.text(item, 'id'), Wire.text(item, 'name'), Wire.text(item, 'baseUrl'));
      profile.addresses = Wire.strings(item, 'addresses');
      profile.viaAddresses = Wire.strings(item, 'viaAddresses');
      profile.manualAddressOrder = Wire.bool(item, 'manualAddressOrder');
      profile.hubId = Wire.text(item, 'hubId');
      profile.pin = Wire.text(item, 'pin');
      if (Wire.has(item, 'manager') && typeof item['manager'] !== 'string') throw new HeadlessHubFailure('xiaoyi_needs_screen');
      profile.manager = Wire.text(item, 'manager');
      return profile;
    });
    const activeId = requestedProfileId || Wire.text(saved, 'active');
    const matches = profiles.filter((p: HubProfile): boolean => p.id === activeId);
    if (matches.length > 1) throw ambiguous(matches.map((p: HubProfile): string => p.manager || p.id));
    if (!matches.length && !requestedProfileId && profiles.length > 1) {
      throw ambiguous(profiles.map((p: HubProfile): string => p.id));
    }
    const selected = matches[0];
    if (!selected || !validXiaoYiId(selected.id) || !selected.baseUrl ||
      (selected.manager && !validXiaoYiId(selected.manager))) {
      throw new HeadlessHubFailure('xiaoyi_not_paired');
    }
    return selected;
  }

  private workspace(profile: HubProfile, manager: string = profile.manager): string {
    return JSON.stringify([profile.id, profile.hubId, manager]);
  }

  private async resolveManager(profile: HubProfile, operation?: A2AOperation): Promise<string> {
    this.checkSelection(profile, operation);
    if (profile.manager) return profile.manager;
    const conn = await this.openConnection(profile.id, profile.manager);
    try {
      this.checkOperation(conn, operation);
      if (!conn.profile.manager || this.workspace(conn.profile, conn.selectedManager) !== this.workspace(profile)) {
        throw new HeadlessHubFailure('xiaoyi_needs_screen');
      }
      return conn.profile.manager;
    } finally {
      conn.transport.close();
    }
  }

  async commandSelection(contextId: string): Promise<A2ASelection> {
    const profile = await this.loadActiveProfile();
    const snapshot = this.workspace(profile);
    const manager = await this.resolveManager(profile);
    if (contextId) {
      const scope = scopeKey({ groupId: profile.id, managerId: manager });
      const owner = this.contextOwners.get(contextId);
      if (owner && owner !== scope) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      const binding = await this.readContext(contextId, scope);
      if (owner && !binding) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
    return { snapshot: snapshot, scope: this.workspace(profile, manager) };
  }

  private checkOperation(conn: ActiveHubConnection, operation?: A2AOperation): void {
    this.checkSelection(conn.profile, operation, conn.selectedManager);
    if (operation && operation.selection.scope !== this.workspace(conn.profile)) {
      throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
  }

  private checkSelection(profile: HubProfile, operation?: A2AOperation, manager: string = profile.manager): void {
    if (operation && operation.selection.snapshot !== this.workspace(profile, manager)) {
      throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
  }

  async scopeDestination(route: XiaoYiRoute, requestedProfileId: string = '', operation?: A2AOperation): Promise<void> {
    const profile = await this.loadActiveProfile(requestedProfileId);
    this.checkSelection(profile, operation);
    route.profile = profile.id;
    route.manager = profile.manager;
    if (route.dest !== 'session' && profile.manager) return;
    const conn = await this.openConnection(profile.id, profile.manager);
    try {
      this.checkOperation(conn, operation);
      route.manager = conn.profile.manager;
      if (route.dest !== 'session') return;
      const response = await this.requestJson(conn, '/api/v1/sessions');
      const matches = decodeSessions(Wire.rows(response, 'sessions')).filter((s: XiaoYiSession): boolean =>
        s.machineId === route.machine && s.id === route.session);
      if (matches.length > 1) throw ambiguous(matches.map((s: XiaoYiSession): string => s.id));
      if (matches.length !== 1) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    } finally {
      conn.transport.close();
    }
  }

  private hubModulesKey(hubId: string): string {
    return 'xiaoyi:' + scopeKey({ groupId: hubId, managerId: '' }) + ':hub-modules';
  }

  private async loadStoredHubModules(hubId: string): Promise<string[] | null> {
    if (!hubId) return null;
    try {
      return parseStoredHubModules(await this.local.get(this.hubModulesKey(hubId)));
    } catch (_) {
      return null;
    }
  }

  private async saveStoredHubModules(hubId: string, published: string[] | null): Promise<void> {
    if (!hubId) return;
    try {
      await this.local.put(this.hubModulesKey(hubId), serializeStoredHubModules(published));
    } catch (_) {
      // Non-fatal cache update.
    }
  }

  /**
   * Fail-closed recording module check matching iOS `RecordingModule.allowance` (#15978 / #15985):
   * prefers live `GET /api/v1/health` `features` when returned by the Hub and falls back to remembered
   * per-Hub WS `hello` modules (`xiaoyi:<scope>:hub-modules`) when offline or over a public URL.
   */
  async isRecordingModuleAllowed(requestedProfileId: string = '', operation?: A2AOperation): Promise<boolean> {
    const profile = await this.loadActiveProfile(requestedProfileId);
    this.checkSelection(profile, operation);
    const stored = await this.loadStoredHubModules(profile.id);
    const sshMode = await this.sshRouteMode(profile.id);
    if (sshMode === 'required') {
      return isRecordingModuleAllowed(undefined, stored);
    }
    let conn: ActiveHubConnection | undefined = undefined;
    try {
      conn = await this.openConnection(profile.id, '', true);
    } catch (_) {
      return isRecordingModuleAllowed(undefined, stored);
    }
    let timerId: number = -1;
    try {
      const timeoutPromise = new Promise<Record<string, Object> | undefined>((resolve) => {
        timerId = setTimeout(() => resolve(undefined), HEALTH_PROBE_TIMEOUT_MS);
      });
      const probePromise = this.requestJson(conn, '/api/v1/health').catch((): Record<string, Object> | undefined => undefined);
      const health = await Promise.race<Record<string, Object> | undefined>([probePromise, timeoutPromise]);
      if (health) {
        const liveFeatures = Wire.strings(health, 'features');
        if (liveFeatures.length > 0) {
          await this.saveStoredHubModules(profile.id, extractPublishedModules(liveFeatures));
          return isRecordingModuleAllowed(liveFeatures);
        }
      }
      return isRecordingModuleAllowed(undefined, stored);
    } finally {
      if (timerId !== -1) clearTimeout(timerId);
      conn.transport.close();
    }
  }

  /** Throws `xiaoyi_recording_module_off` when the Hub's recording module is off. */
  async assertRecordingModuleAllowed(requestedProfileId: string = '', operation?: A2AOperation): Promise<void> {
    const allowed = await this.isRecordingModuleAllowed(requestedProfileId, operation);
    if (!allowed) {
      let host = '';
      try {
        host = extractHostLabel((await this.loadActiveProfile(requestedProfileId)).baseUrl);
      } catch (_) {}
      throw new HeadlessHubFailure('xiaoyi_recording_module_off', host);
    }
  }

  /** Verify recording allowance and return the foreground auto-start route when allowed. */
  async prepareRecordingStart(requestedProfileId: string = '', operation?: A2AOperation): Promise<HeadlessRecordingStartResult> {
    await this.requireUnlocked();
    const route = createXiaoYiRoute('recording');
    await this.scopeDestination(route, requestedProfileId, operation);
    await this.assertRecordingModuleAllowed(route.profile, operation);
    route.autoStart = true;
    await this.requireUnlocked();
    return { allowed: true, deepLinkUri: buildXiaoYiRouteUri(route) };
  }

  private async sshRouteMode(hubId: string): Promise<SshRouteMode> {
    const sshKey = 'view:' + scopeKey({ groupId: hubId, managerId: '' }) + ':ssh-tunnel';
    const raw = await this.local.get(sshKey);
    if (!raw) return 'none';
    try {
      const parsed = Wire.parse(raw);
      if (!Wire.bool(parsed, 'enabled')) return 'none';
      const policy = Wire.text(parsed, 'routePolicy', 'legacy');
      return policy === 'fallback' ? 'fallback' : 'required';
    } catch (_) {
      return 'none';
    }
  }

  private async openConnection(requestedProfileId: string = '', managerOverride?: string, root: boolean = false): Promise<ActiveHubConnection> {
    const profile = await this.loadActiveProfile(requestedProfileId);
    const selectedManager = profile.manager;
    if (managerOverride !== undefined && managerOverride !== profile.manager) {
      if (!root || managerOverride !== '') throw ambiguous([profile.manager, managerOverride]);
      // Only hub health and intake use the root endpoint instead of the selected manager.
      profile.manager = '';
    }
    const host = extractHostLabel(profile.baseUrl);
    const sshMode = await this.sshRouteMode(profile.id);
    if (sshMode === 'required') {
      throw new HeadlessHubFailure('xiaoyi_ssh_open_app', host);
    }
    let access: HubAccess | undefined;
    let token: string | null = null;
    try {
      token = await this.vault.get(profile.id, (restored: HubAccess | undefined) => {
        access = restored;
      });
    } catch (_) {
      throw new HeadlessHubFailure('xiaoyi_auth_expired', host);
    }
    if (!token) {
      throw new HeadlessHubFailure('xiaoyi_auth_expired', host);
    }
    const viaList = profile.viaAddresses || [];
    let activeUrl = profile.baseUrl;
    let activePin = profile.pin;
    let activeIsVia = false;
    if (viaList.length > 0 && typeof Pairing.reachableRoute === 'function') {
      try {
        const route = await Pairing.reachableRoute(
          profile.baseUrl,
          profile.addresses,
          viaList,
          profile.hubId || profile.id,
          profile.pin,
          (): boolean => true,
          access,
          true,
          profile.manualAddressOrder
        );
        activeUrl = route.url;
        activePin = route.pin;
        activeIsVia = route.isVia;
      } catch (_) {
        // Keep primary endpoint so requestJson maps offline / SSH fallback cleanly.
      }
    }
    // Older pairings may predate manager selection. Only a single authenticated owner (or a
    // legacy Hub without a roster) is unambiguous. Never silently adopt a multi-owner default.
    if (!root && !profile.manager) {
      const probe = new HubTransport(new EndpointConfig(activeUrl, profile.hubId || profile.id, token, activePin,
        '', profile.addresses, undefined, access, viaList, activeUrl, activeIsVia));
      try {
        const roster = Wire.parse(await probe.request('/api/v1/managers'));
        assertOwner(roster, profile);
        const ids = Wire.rows(roster, 'managers').map((row: Record<string, Object>): string => Wire.text(row, 'id'));
        if (ids.length > 1) throw ambiguous(ids);
        if (!validXiaoYiId(ids[0]) || ids[0] !== Wire.text(roster, 'default')) throw new HeadlessHubFailure('xiaoyi_needs_screen');
        profile.manager = ids[0];
      } catch (error) {
        if (!(error instanceof HttpFailure && error.status === 404)) throw mapHttpError(error as Error, host);
      } finally {
        probe.close();
      }
    }
    const manager = profile.manager;
    const config = new EndpointConfig(activeUrl, profile.hubId || profile.id, token, activePin,
      manager, profile.addresses, undefined, access, viaList, activeUrl, activeIsVia);
    return {
      profile: profile,
      selectedManager: selectedManager,
      scope: scopeKey({ groupId: profile.id, managerId: manager }),
      host: host,
      sshFallback: sshMode === 'fallback',
      transport: new HubTransport(config)
    };
  }

  private async requestJson(
    conn: ActiveHubConnection,
    path: string,
    method: string = 'GET',
    body?: Record<string, Object>,
    opId: string = ''
  ): Promise<Record<string, Object>> {
    if (method !== 'GET') {
      // Do not dispatch a delayed action after a Hub or manager switch.
      const ownedCancel = path.endsWith('/interrupt') && conn.isCancelled?.() === true;
      if (!ownedCancel) {
        const active = await this.loadActiveProfile();
        if (active.id !== conn.profile.id || active.hubId !== conn.profile.hubId ||
          active.manager !== conn.selectedManager) {
          throw new HeadlessHubFailure('xiaoyi_needs_screen');
        }
        await this.requireUnlocked();
        if (conn.isCancelled?.()) throw new HeadlessHubFailure('xiaoyi_cancelled');
      }
    }
    try {
      const payload = body !== undefined ? JSON.stringify(body) : '';
      const raw = await conn.transport.request(path, method, payload, opId);
      const response = Wire.parse(raw);
      assertResponseScope(response, conn.profile);
      return response;
    } catch (error) {
      const mapped = mapHttpError(error as Error, conn.host);
      if (conn.sshFallback && mapped.code === 'xiaoyi_offline') {
        throw new HeadlessHubFailure('xiaoyi_ssh_open_app', conn.host);
      }
      throw mapped;
    }
  }

  private async readMutes(conn: ActiveHubConnection, strict: boolean = false): Promise<XiaoYiMuteRules> {
    try {
      const raw = await this.requestJson(conn, '/api/v1/mutes');
      return {
        spaces: Wire.strings(raw, 'spaces'),
        sessions: Wire.strings(raw, 'sessions'),
        allowed: Wire.strings(raw, 'allowed')
      };
    } catch (error) {
      if (strict || (error instanceof HeadlessHubFailure && error.code === 'xiaoyi_ambiguous')) throw error as Error;
      return { spaces: [], sessions: [], allowed: [] };
    }
  }

  async listMachines(): Promise<XiaoYiMachine[]> {
    const conn = await this.openConnection();
    try {
      const res = await this.requestJson(conn, '/api/v1/machines');
      return scopedMachines(res, conn.profile);
    } finally {
      conn.transport.close();
    }
  }

  async listActiveSessions(): Promise<XiaoYiSession[]> {
    const conn = await this.openConnection();
    try {
      const res = await this.requestJson(conn, '/api/v1/sessions');
      return decodeSessions(Wire.rows(res, 'sessions')).filter((s: XiaoYiSession): boolean =>
        !s.assistant && s.status.toLowerCase() !== 'offline' && s.state.toLowerCase() !== 'offline'
      );
    } finally {
      conn.transport.close();
    }
  }

  async checkStatus(forceLocked: boolean = false, operation?: A2AOperation): Promise<XiaoYiStatusSummary> {
    const initialLocked = forceLocked || await this.isDeviceLocked();
    const conn = await this.openConnection();
    try {
      if (operation) this.checkOperation(conn, operation);
      const sessionsRes = await this.requestJson(conn, '/api/v1/sessions');
      const sessions = decodeSessions(Wire.rows(sessionsRes, 'sessions'));
      const interactionsRes = await this.requestJson(conn, '/api/v1/interactions');
      const interactions = decodeInteractions(Wire.rows(interactionsRes, 'interactions'));
      const mutes = await this.readMutes(conn);
      const pending = selectPendingApprovals(interactions, sessions, mutes);
      let unreadPersonal = 0;
      try {
        const personalRes = await this.requestJson(conn, '/api/v1/agents/sessions');
        const personalRows = Wire.rows(personalRes, 'sessions');
        for (let i = 0; i < personalRows.length; i++) {
          if (Wire.number(personalRows[i], 'unread_count', Wire.number(personalRows[i], 'unread')) > 0) {
            unreadPersonal++;
          }
        }
      } catch (_) {
        // Optional endpoint on older hubs.
      }
      const locked = initialLocked || await this.isDeviceLocked();
      const summary = formatStatusSummary(sessions, pending, unreadPersonal, this.effectiveLocale(), locked);
      if (!locked) {
        summary.profileId = conn.profile.id;
        summary.managerId = conn.profile.manager;
      }
      return summary;
    } finally {
      conn.transport.close();
    }
  }

  private async resolveMainConversation(conn: ActiveHubConnection, operation?: A2AOperation): Promise<string[]> {
    const assistantRes = await this.requestJson(conn, '/api/v1/assistant');
    if (Wire.has(assistantRes, 'main') && typeof assistantRes['main'] !== 'string') throw new HeadlessHubFailure('xiaoyi_needs_screen');
    const mainId = Wire.text(assistantRes, 'main');
    const mainMachine = Wire.text(assistantRes, 'main_machine_id', Wire.text(assistantRes, 'machine_id'));
    const conversations = Wire.rows(assistantRes, 'conversations');
    const mainRows = conversations.filter((c: Record<string, Object>): boolean =>
      Wire.text(c, 'id', Wire.text(c, 'session_id')) === mainId
    );
    if (mainId) {
      const owners = mainRows.map((row: Record<string, Object>): string => Wire.text(row, 'machine_id'));
      if (mainRows.length > 1 || (owners[0] && mainMachine && owners[0] !== mainMachine)) {
        throw ambiguous(owners.concat([mainMachine]));
      }
      return [mainMachine || owners[0] || '', mainId];
    }
    if (conversations.length > 0) throw ambiguous(conversations.map((row: Record<string, Object>): string => Wire.text(row, 'id')));
    const opCreate = operation ? operation.id + '-main' : util.generateRandomUUID().toLowerCase();
    const created = await this.requestJson(
      conn,
      '/api/v1/assistant/conversations',
      'POST',
      Wire.payload(['main', 'prompt'], [true, '']),
      opCreate
    );
    const sessionObj = Wire.object(created, 'session');
    const sessionId = Wire.text(sessionObj, 'id', Wire.text(sessionObj, 'session_id'));
    const machineId = Wire.text(sessionObj, 'machine_id', Wire.text(sessionObj, 'machine'));
    return [machineId, sessionId];
  }

  async askPersona(question: string, options?: HeadlessAskOptions): Promise<HeadlessAskResult> {
    await this.requireUnlocked();
    const contextId = options?.contextId ?? '';
    if (!validXiaoYiText(question, 8000) || (contextId !== '' && !validA2AId(contextId)) ||
      (contextId && (options?.conversationId || options?.machineId))) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    const text = question.trim();
    const conn = await this.openConnection();
    let localClaim: QuestionClaim | undefined = undefined;
    try {
      this.checkOperation(conn, options?.operation);
      if (!conn.profile.manager) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      conn.isCancelled = options?.isCancelled;
      if (conn.isCancelled?.()) throw new HeadlessHubFailure('xiaoyi_cancelled');
      const previousOwner = this.contextOwners.get(contextId);
      if (previousOwner && previousOwner !== conn.scope) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      const binding = contextId ? await this.readContext(contextId, conn.scope) : undefined;
      if (previousOwner && !binding) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      let machineId = binding?.machineId ?? options?.machineId ?? '';
      let sessionId = binding?.sessionId ?? options?.conversationId ?? '';
      if (!machineId && !sessionId) {
        const resolved = await this.resolveMainConversation(conn, options?.operation);
        machineId = resolved[0];
        sessionId = resolved[1];
      }
      if (!validXiaoYiId(machineId) || !validXiaoYiId(sessionId)) throw new HeadlessHubFailure('xiaoyi_needs_screen');

      // A2A keeps ownership through polling and any follow-up. One-shot intents
      // have no reply channel and release their own claim on every exit.
      if (options?.operation) await options.operation.reserveTarget(machineId, sessionId);
      else localClaim = await reserveQuestion(this, conversationKey(this.workspace(conn.profile), machineId, sessionId));

      // Never retry a stale conversation on main, nor replay old replies after a failed baseline read.
      const sessionPath = '/api/v1/sessions/' + segment(machineId) + '/' + segment(sessionId);
      const itemsPathBase = sessionPath + '/items';
      let baselineSeq = 0;
      try {
        const initialItems = await this.requestJson(conn, itemsPathBase + '?lines=20&fold_work=1&lazy_images=1');
        const entries = decodeTranscriptEntries(Wire.rows(initialItems, 'items'));
        for (let i = 0; i < entries.length; i++) baselineSeq = Math.max(baselineSeq, entries[i].seq);
        if (conn.isCancelled?.()) throw new HeadlessHubFailure('xiaoyi_cancelled');
        if (options?.onTarget) options.onTarget(machineId, sessionId);
        const opSend = options?.operation?.id ?? util.generateRandomUUID().toLowerCase();
        await this.requestJson(conn, sessionPath + '/messages', 'POST',
          Wire.payload(['text', 'client_msg_id'], [text, opSend]), opSend);
        options?.operation?.onCommitted();
      } catch (error) {
        if (error instanceof HeadlessHubFailure && (error.status === 404 || error.status === 410)) {
          throw new HeadlessHubFailure('xiaoyi_needs_screen');
        }
        throw error as Error;
      }
      if (contextId) {
        this.contextOwners.set(contextId, conn.scope);
        await this.writeContext(contextId, machineId, sessionId, conn.scope);
      }

      const timeoutMs = options?.timeoutMs ?? DEFAULT_ASK_TIMEOUT_MS;
      const deadline = Date.now() + timeoutMs;
      let latestText = '';
      let askUserPrompt = '';
      let finished = false;

      while (Date.now() < deadline) {
        if (options?.isCancelled && options.isCancelled()) {
          await this.interruptSessionWithConn(conn, machineId, sessionId);
          break;
        }
        await sleepMs(POLL_INTERVAL_MS);
        if (options?.isCancelled && options.isCancelled()) {
          await this.interruptSessionWithConn(conn, machineId, sessionId);
          break;
        }

        const pollRes = await this.requestJson(
          conn,
          itemsPathBase + '?after_seq=' + String(baselineSeq) + '&lines=80&fold_work=1&lazy_images=1'
        );
        const extracted = extractLatestAssistantAnswer(decodeTranscriptEntries(Wire.rows(pollRes, 'items')), baselineSeq);
        if (extracted.hasReply && extracted.text !== latestText) {
          latestText = extracted.text;
          await this.requireUnlocked();
          if (options?.onProgress && !conn.isCancelled?.()) options.onProgress(latestText, false);
        }

        // Check if assistant is still working or posted an ask_user question.
        try {
          const interRes = await this.requestJson(conn, '/api/v1/interactions');
          const inters = decodeInteractions(Wire.rows(interRes, 'interactions'));
          const pendingAsk = inters.find((item: XiaoYiInteraction): boolean =>
            item.machineId === machineId && item.sessionId === sessionId &&
            !isInteractionClosed(item.status) &&
            (item.kind === 'question' || item.kind === 'permission' || item.kind === 'plan')
          );
          if (pendingAsk) {
            askUserPrompt = pendingAsk.summary || pendingAsk.toolName || pendingAsk.kind;
            finished = true;
            break;
          }
        } catch (_) {
          // Non-fatal during polling.
        }

        try {
          const sessionsRes = await this.requestJson(conn, '/api/v1/sessions');
          const sessions = decodeSessions(Wire.rows(sessionsRes, 'sessions'));
          const current = sessions.find((s: XiaoYiSession): boolean => s.machineId === machineId && s.id === sessionId);
          const stillWorking = current ? (current.state === 'working' || current.status === 'working' || current.status === 'running') : false;
          if (!stillWorking && extracted.hasReply) {
            finished = true;
            break;
          }
        } catch (_) {
          if (extracted.hasReply) {
            finished = true;
            break;
          }
        }
      }

      await this.requireUnlocked();
      if (latestText && options?.onProgress && !(options?.isCancelled && options.isCancelled())) {
        options.onProgress(latestText, true);
      }

      return {
        answer: latestText,
        pending: !finished && !latestText,
        machineId: machineId,
        sessionId: sessionId,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: sessionRouteUri(conn.profile.id, conn.profile.manager, machineId, sessionId),
        askUserPrompt: askUserPrompt
      };
    } finally {
      conn.transport.close();
      if (localClaim) await releaseQuestion(this, localClaim);
    }
  }

  private async interruptSessionWithConn(conn: ActiveHubConnection, machineId: string, sessionId: string): Promise<void> {
    try {
      await this.requestJson(
        conn,
        '/api/v1/sessions/' + segment(machineId) + '/' + segment(sessionId) + '/interrupt',
        'POST',
        Wire.payload([], [])
      );
    } catch (_) {
      // Best-effort cancellation.
    }
  }

  async interruptSession(machineId: string, sessionId: string, requestedProfileId: string = '', managerOverride?: string): Promise<void> {
    if (!validXiaoYiId(machineId) || !validXiaoYiId(sessionId)) return;
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      await this.interruptSessionWithConn(conn, machineId, sessionId);
    } finally {
      conn.transport.close();
    }
  }

  private async postDirectMessage(conn: ActiveHubConnection, machine: string, session: string,
    text: string, opId: string): Promise<void> {
    if (!conn.profile.manager) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    const claim = await reserveQuestion(this, conversationKey(this.workspace(conn.profile), machine, session));
    try {
      await this.requestJson(conn, '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/messages',
        'POST', Wire.payload(['text', 'client_msg_id'], [text, opId]), opId);
    } finally {
      await releaseQuestion(this, claim);
    }
  }

  async sendAgentTask(
    prompt: string,
    machineName: string = '',
    sessionName: string = '',
    newSession: boolean = false,
    isCancelled?: () => boolean,
    choiceScope: string = '',
    operation?: A2AOperation
  ): Promise<HeadlessSendTaskResult> {
    await this.requireUnlocked();
    if (!validXiaoYiText(prompt, 8000) || typeof newSession !== 'boolean' ||
      (machineName !== '' && !validXiaoYiId(machineName)) || (sessionName !== '' && !validXiaoYiId(sessionName)) ||
      (newSession && sessionName)) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    const cleanPrompt = prompt.trim();
    const conn = await this.openConnection();
    try {
      if (operation) this.checkOperation(conn, operation);
      conn.isCancelled = isCancelled;
      if (choiceScope && choiceScope !== conn.scope) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      const machinesRes = await this.requestJson(conn, '/api/v1/machines');
      const machines = scopedMachines(machinesRes, conn.profile, machineName);
      const pickedMachine = selectMachine(machines, machineName);
      if (!pickedMachine.ok || !pickedMachine.machine) {
        if (pickedMachine.choices) throw ambiguous(pickedMachine.choices, conn.scope);
        throw new HeadlessHubFailure(pickedMachine.errorCode, conn.host, pickedMachine.target);
      }
      const machine = pickedMachine.machine;
      if (choiceScope && machine.id !== machineName) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      const opId = operation?.id ?? util.generateRandomUUID().toLowerCase();

      if (newSession) {
        const setupsRaw = await this.local.get('view:' + conn.scope + ':recent-agent-setups');
        const setups = loadAgentSetups(setupsRaw || '[]').filter((s: RecentAgentSetup): boolean =>
          s.machine === machine.id && !!s.cwd && !!s.launcher);
        if (setups.length > 1) throw ambiguous(setups.map((s: RecentAgentSetup): string => s.launcher));
        const setup = setups[0];
        if (!setup) {
          throw new HeadlessHubFailure('xiaoyi_need_app_for_new_session', conn.host, machine.name || machine.id);
        }
        const body = Wire.payload(['machine_id', 'cwd', 'launcher', 'prompt'], [machine.id, setup.cwd, setup.launcher, cleanPrompt]);
        if (setup.model) body['model'] = setup.model;
        if (setup.effort) body['effort'] = setup.effort;
        const created = await this.requestJson(conn, '/api/v1/sessions', 'POST', body, opId);
        const sessionObj = Wire.object(created, 'session');
        const sessionId = Wire.text(sessionObj, 'id', Wire.text(sessionObj, 'session_id'));
        if (!validXiaoYiId(sessionId)) throw new HeadlessHubFailure('xiaoyi_needs_screen');
        const title = Wire.text(sessionObj, 'title', sessionId);
        return {
          machineId: machine.id,
          machineName: machine.name || machine.id,
          sessionId: sessionId,
          sessionTitle: title,
          createdNew: true,
          deepLinkUri: sessionRouteUri(conn.profile.id, conn.profile.manager, machine.id, sessionId)
        };
      }

      const sessionsRes = await this.requestJson(conn, '/api/v1/sessions');
      const sessions = decodeSessions(Wire.rows(sessionsRes, 'sessions'));
      const pickedSession = selectLiveSession(sessions, machine.id, sessionName);
      if (!pickedSession.ok || !pickedSession.session) {
        if (pickedSession.choices) throw ambiguous(pickedSession.choices, conn.scope, machine.id);
        throw new HeadlessHubFailure(pickedSession.errorCode, conn.host, pickedSession.target || machine.name);
      }
      const session = pickedSession.session;
      if (choiceScope && sessionName && session.id !== sessionName) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      try {
        await this.postDirectMessage(conn, machine.id, session.id, cleanPrompt, opId);
      } catch (error) {
        if (error instanceof HeadlessHubFailure && error.code === 'xiaoyi_hub_update_required') {
          throw new HeadlessHubFailure('xiaoyi_no_live_session', conn.host, session.title || session.id);
        }
        throw error as Error;
      }
      return {
        machineId: machine.id,
        machineName: machine.name || machine.id,
        sessionId: session.id,
        sessionTitle: session.title || session.id,
        createdNew: false,
        deepLinkUri: sessionRouteUri(conn.profile.id, conn.profile.manager, machine.id, session.id)
      };
    } finally {
      conn.transport.close();
    }
  }

  /**
   * Send an explicitly confirmed share message directly to a target session or main assistant.
   * Never invoked automatically; callers must gate on explicit user confirmation.
   */
  async sendShareMessage(
    text: string,
    requestedProfileId: string = '',
    managerOverride?: string,
    machineId: string = '',
    sessionId: string = '',
    clientMsgId: string = ''
  ): Promise<HeadlessSendTaskResult> {
    await this.requireUnlocked();
    if (!validXiaoYiText(text, 8000) || ((machineId || sessionId) && (!validXiaoYiId(machineId) || !validXiaoYiId(sessionId)))) {
      throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
    const cleanText = text.trim();
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      let targetMachine = (machineId || '').trim();
      let targetSession = (sessionId || '').trim();
      if (!targetMachine || !targetSession) {
        const resolved = await this.resolveMainConversation(conn);
        targetMachine = resolved[0];
        targetSession = resolved[1];
      }
      if (!validXiaoYiId(targetMachine) || !validXiaoYiId(targetSession)) {
        throw new HeadlessHubFailure('xiaoyi_no_live_session', conn.host);
      }
      const opId = (clientMsgId || '').trim() || util.generateRandomUUID().toLowerCase();
      await this.postDirectMessage(conn, targetMachine, targetSession, cleanText, opId);
      return {
        machineId: targetMachine,
        machineName: targetMachine,
        sessionId: targetSession,
        sessionTitle: targetSession,
        createdNew: false,
        deepLinkUri: sessionRouteUri(conn.profile.id, conn.profile.manager, targetMachine, targetSession)
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Approve only a unique pending eligible permission/plan. Always fails closed when the screen is locked. */
  async approveFirstPending(overrideLocked?: boolean): Promise<HeadlessApproveResult> {
    const locked = overrideLocked === true || await this.isDeviceLocked();
    if (locked) {
      throw new HeadlessHubFailure('xiaoyi_unlock_required');
    }
    const conn = await this.openConnection();
    try {
      const sessionsRes = await this.requestJson(conn, '/api/v1/sessions');
      const sessions = decodeSessions(Wire.rows(sessionsRes, 'sessions'));
      const interactionsRes = await this.requestJson(conn, '/api/v1/interactions');
      const interactions = decodeInteractions(Wire.rows(interactionsRes, 'interactions'));
      const mutes = await this.readMutes(conn, true);
      const pending = selectPendingApprovals(interactions, sessions, mutes);
      if (pending.length === 0) {
        throw new HeadlessHubFailure('xiaoyi_nothing_pending', conn.host);
      }
      if (pending.length > 1) throw ambiguous(pending.map((item: XiaoYiInteraction): string => item.id));
      const top = pending[0];
      if (interactions.filter((item: XiaoYiInteraction): boolean => item.id === top.id).length !== 1 ||
        !validXiaoYiId(top.id) || !validXiaoYiId(top.machineId) || !validXiaoYiId(top.sessionId) ||
        sessions.filter((item: XiaoYiSession): boolean => item.machineId === top.machineId && item.id === top.sessionId).length !== 1) {
        throw new HeadlessHubFailure('xiaoyi_needs_screen');
      }
      const deepLinkUri = sessionRouteUri(conn.profile.id, conn.profile.manager, top.machineId, top.sessionId);
      const resolution = buildApprovalPayload(top);
      if (resolution.kind === 'needs_screen' || !resolution.body) {
        return {
          approved: false,
          needsScreen: true,
          decisionId: top.id,
          summary: top.summary || top.toolName || top.kind,
          reason: resolution.reason,
          deepLinkUri: deepLinkUri
        };
      }
      const opId = util.generateRandomUUID().toLowerCase();
      try {
        await this.requestJson(
          conn,
          '/api/v1/interactions/' + segment(top.id) + '/resolve',
          'POST',
          resolution.body,
          opId
        );
      } catch (error) {
        if (error instanceof HeadlessHubFailure && error.code === 'xiaoyi_hub_update_required') {
          throw new HeadlessHubFailure('xiaoyi_already_handled', conn.host);
        }
        throw error as Error;
      }
      return {
        approved: true,
        needsScreen: false,
        decisionId: top.id,
        summary: top.summary || top.toolName || top.kind,
        reason: resolution.reason,
        deepLinkUri: deepLinkUri
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Resolve a specific decision ID from an inline AgentCard confirmation, still fail-closed on lock screen. */
  async resolveDecision(
    decisionId: string,
    body: Record<string, Object>,
    overrideLocked?: boolean,
    requestedProfileId: string = '',
    managerOverride?: string
  ): Promise<void> {
    if (!validXiaoYiId(decisionId)) throw new HeadlessHubFailure('xiaoyi_already_handled');
    const locked = overrideLocked === true || await this.isDeviceLocked();
    if (locked) throw new HeadlessHubFailure('xiaoyi_unlock_required');
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      const opId = util.generateRandomUUID().toLowerCase();
      await this.requestJson(conn, '/api/v1/interactions/' + segment(decisionId) + '/resolve', 'POST', body, opId);
    } catch (error) {
      if (error instanceof HeadlessHubFailure && error.code === 'xiaoyi_hub_update_required') {
        throw new HeadlessHubFailure('xiaoyi_already_handled', conn.host);
      }
      throw error as Error;
    } finally {
      conn.transport.close();
    }
  }

  async addTodo(title: string, notes: string = '', isCancelled?: () => boolean, profile?: HubProfile,
    operation?: A2AOperation): Promise<HeadlessTodoResult> {
    await this.requireUnlocked();
    if (!validXiaoYiText(title, 512) || !validXiaoYiText(notes, 8000, true)) throw new HeadlessHubFailure('xiaoyi_nothing_to_send');
    const cleanTitle = title.trim();
    if (isCancelled && isCancelled()) throw new HeadlessHubFailure('xiaoyi_cancelled');
    const conn = await this.openConnection(profile?.id, profile?.manager);
    try {
      if (operation) this.checkOperation(conn, operation);
      conn.isCancelled = isCancelled;
      if (isCancelled && isCancelled()) throw new HeadlessHubFailure('xiaoyi_cancelled');
      const body = Wire.payload(['title'], [cleanTitle]);
      const cleanNotes = notes.trim();
      if (cleanNotes) body['notes'] = cleanNotes;
      const opId = operation?.id ?? util.generateRandomUUID().toLowerCase();
      // H1 (#34745): "remember a to-do" is an owner personal reminder, so the primary write is
      // the personal-todos module collection answering {"item":…}. On an explicit, verifiable
      // pre-handler route absence (module not loaded / N-1 Hub) retry the identical create once at
      // the legacy wide /todos collection with the SAME op id. Business 404/403/timeout and every
      // handler refusal never replays, so the to-do cannot be created twice.
      let res: Record<string, Object>;
      try {
        res = await this.requestJson(conn, '/api/v1/modules/personal-todos/items', 'POST', body, opId);
      } catch (error) {
        // requestJson normally maps HttpFailure to HeadlessHubFailure but preserves status/rawBody;
        // accept either shape (and duck-typed test doubles) for the strict absence classification.
        const evidence = routeAbsenceEvidence(error as Error);
        if (!isRouteAbsenceFailure(evidence)) {
          if (error instanceof Error) {
            throw error;
          }
          throw new HeadlessHubFailure(
            evidence?.code || 'hub_request_failed',
            '',
            '',
            evidence ? evidence.status : 0,
            evidence && evidence.rawBody ? evidence.rawBody : (typeof error === 'string' ? error : '')
          );
        }
        res = await this.requestJson(conn, '/api/v1/todos', 'POST', body, opId);
      }
      // Decode {"item":…} (personal module), then {"task":…}/{"todo":…} (legacy fallback).
      // Wire.object(missingKey) returns {} which is truthy, so key-presence helpers are required.
      const itemObj = domainDetailRow(res) || taskAckRow(res) || Wire.payload([], []);
      const id = Wire.text(itemObj, 'id', Wire.text(res, 'id'));
      const savedTitle = Wire.text(itemObj, 'title', cleanTitle);
      return {
        id: id,
        title: savedTitle,
        deepLinkUri: buildXiaoYiScopedDeepLink('todos', conn.profile.id, conn.profile.manager)
      };
    } finally {
      conn.transport.close();
    }
  }

  async logWater(amountMl?: number, isCancelled?: () => boolean, operation?: A2AOperation): Promise<HeadlessWaterResult> {
    await this.requireUnlocked();
    if (amountMl !== undefined && (typeof amountMl !== 'number' || intakeAmount('water', String(amountMl)) === undefined)) {
      throw new HeadlessHubFailure('xiaoyi_failed');
    }
    // Health intake always runs on the default manager (`managerOverride: ''`).
    const conn = await this.openConnection('', '', true);
    try {
      this.checkSelection(conn.profile, operation, conn.selectedManager);
      // Root routing intentionally clears the manager. For a legacy selection,
      // revalidate the roster separately rather than comparing against root.
      if (operation && !conn.selectedManager) await this.resolveManager(conn.profile, operation);
      conn.isCancelled = isCancelled;
      const state = await this.requestJson(conn, intakeRoute + HEALTH_QUERY);
      if (Wire.has(state, 'items')) {
        const items = Wire.strings(state, 'items');
        if (items.length > 0 && !items.includes('water')) {
          throw new HeadlessHubFailure('xiaoyi_water_not_enabled', conn.host);
        }
      }
      const waterObj = Wire.object(state, 'water');
      const goalMl = Wire.number(waterObj, 'goal');
      const entryId = operation?.id ?? util.generateRandomUUID().toLowerCase();
      const body = Wire.payload(['id', 'kind', 'at'], [entryId, 'water', new Date().toISOString()]);
      if (amountMl !== undefined) body['amount'] = amountMl;
      const posted = await this.requestJson(conn, intakeRoute + HEALTH_QUERY, 'POST', body, entryId);
      const todayObj = Wire.object(posted, 'today');
      const entryObj = Wire.object(posted, 'entry');
      const recordedMl = Wire.number(entryObj, 'amount', amountMl ?? 0);
      const todayMl = Wire.number(todayObj, 'water');
      return {
        recordedMl: recordedMl,
        todayMl: todayMl,
        goalMl: goalMl,
        deepLinkUri: buildXiaoYiRouteUri(createXiaoYiRoute('health'))
      };
    } finally {
      conn.transport.close();
    }
  }

  private pushOutboxKey(scope: string): string {
    return 'xiaoyi:' + scope + ':push-outbox';
  }

  private async loadOutbox(scope: string): Promise<XiaoYiPushItem[]> {
    const raw = await this.local.get(this.pushOutboxKey(scope));
    if (!raw) return [];
    try {
      const parsed = JSON.parse(raw) as Object[];
      if (!Array.isArray(parsed)) return [];
      const items: XiaoYiPushItem[] = [];
      for (let i = 0; i < parsed.length; i++) {
        const row = Wire.record(parsed[i]);
        const key = Wire.text(row, 'key');
        if (!key) continue;
        const link = Wire.text(row, 'link');
        items.push({
          key: key,
          title: Wire.text(row, 'title'),
          body: Wire.text(row, 'body'),
          app: Wire.text(row, 'app'),
          link: link || undefined,
          time: Wire.text(row, 'time'),
          createdAtMs: Wire.number(row, 'createdAtMs', Date.now())
        });
      }
      return pruneOutboxItems(items);
    } catch (_) {
      return [];
    }
  }

  private async saveOutbox(scope: string, items: XiaoYiPushItem[]): Promise<void> {
    const key = this.pushOutboxKey(scope);
    if (items.length === 0) {
      await this.local.remove(key);
      return;
    }
    await this.local.put(key, JSON.stringify(items));
  }

  async pushSubscriptionItem(title: string, body: string, app: string = '', link: string = ''): Promise<HeadlessPushResult> {
    await this.requireUnlocked();
    if (!validXiaoYiText(title, 256, true) || !validXiaoYiText(body, 8000, true) || !validXiaoYiText(app, 128, true) ||
      !validXiaoYiText(link, 2048, true) || (link && (sanitizeHttpUrl(link) !== link || hasSensitiveXiaoYiText(link)))) {
      throw new HeadlessHubFailure('xiaoyi_failed');
    }
    const item = buildPushItem(title, body, app, link, Date.now());
    if (!item) throw new HeadlessHubFailure('xiaoyi_nothing_to_send');
    const conn = await this.openConnection();
    try {
      const deepLinkUri = buildXiaoYiScopedDeepLink('inbox', conn.profile.id, conn.profile.manager);
      const existing = await this.loadOutbox(conn.scope);
      const merged = enqueueOutboxItem(existing, item, Date.now());
      const batch = takeOutboxBatch(merged);
      const wireItems: Record<string, Object>[] = batch.map((entry: XiaoYiPushItem): Record<string, Object> => {
        const obj = Wire.payload(['key', 'title', 'body', 'app', 'time'], [entry.key, entry.title, entry.body, entry.app, entry.time]);
        if (entry.link) obj['link'] = entry.link;
        return obj;
      });
      try {
        const res = await this.requestJson(
          conn,
          '/api/v1/subscriptions/-/push',
          'POST',
          Wire.payload(['items'], [wireItems])
        );
        const sentKeys = new Set<string>(batch.map((entry: XiaoYiPushItem): string => entry.key));
        const remaining = merged.filter((entry: XiaoYiPushItem): boolean => !sentKeys.has(entry.key));
        await this.saveOutbox(conn.scope, remaining);
        const sub = Wire.object(res, 'subscription');
        const hasDest = Wire.bool(sub, 'to_inbox') || Wire.bool(sub, 'to_kb');
        return {
          status: 'sent',
          deepLinkUri: deepLinkUri,
          newCount: Wire.number(res, 'new', batch.length),
          hasDestination: hasDest,
          queuedCount: remaining.length
        };
      } catch (error) {
        if (isTransientPushError(error as Error)) {
          await this.requireUnlocked();
          await this.saveOutbox(conn.scope, merged);
          return {
            status: 'queued',
            deepLinkUri: deepLinkUri,
            newCount: 0,
            hasDestination: true,
            queuedCount: merged.length
          };
        }
        throw mapHttpError(error as Error, conn.host);
      }
    } finally {
      conn.transport.close();
    }
  }

  async searchKnowledge(query: string, operation?: A2AOperation): Promise<HeadlessKnowledgeHit[]> {
    return (await this.searchKnowledgeWithOwner(query, operation)).hits;
  }

  async searchKnowledgeWithOwner(query: string, operation?: A2AOperation): Promise<HeadlessKnowledgeResult> {
    await this.requireUnlocked();
    if (!validXiaoYiText(query, 1024)) throw new HeadlessHubFailure('xiaoyi_nothing_to_send');
    const clean = query.trim();
    const conn = await this.openConnection();
    try {
      if (operation) this.checkOperation(conn, operation);
      const res = await this.requestJson(conn, '/api/v1/kb-search?q=' + segment(clean) + '&messages=0');
      await this.requireUnlocked();
      const hits = Wire.rows(res, 'hits').slice(0, 10).map((row: Record<string, Object>): HeadlessKnowledgeHit => {
        return {
          path: Wire.text(row, 'path'),
          line: Wire.text(row, 'line')
        };
      });
      return { hits: hits, deepLinkUri: buildXiaoYiScopedDeepLink('knowledge', conn.profile.id, conn.profile.manager) };
    } finally {
      conn.transport.close();
    }
  }

  private contextMapKey(scope: string): string {
    return 'xiaoyi:' + scope + ':a2a-contexts';
  }

  async getContextConversation(contextId: string): Promise<HeadlessContextBinding | undefined> {
    const profile = await this.loadActiveProfile();
    return this.readContext(contextId, scopeKey({ groupId: profile.id, managerId: profile.manager }));
  }

  private async readContext(contextId: string, scope: string): Promise<HeadlessContextBinding | undefined> {
    if (!validA2AId(contextId)) throw new HeadlessHubFailure('xiaoyi_needs_screen');
    const key = this.contextMapKey(scope);
    // Check the persistent scope index as well as the live guard. A restarted extension may
    // receive a follow-up after the user switched Hubs. Do not read another owner's transcript.
    const bindings = await this.local.keys('xiaoyi:', JSON.stringify(contextId) + ':{');
    if (bindings.some((candidate: string): boolean => candidate.endsWith(':a2a-contexts') && candidate !== key)) {
      throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
    const map = Wire.parse(await this.local.get(key));
    if (!Wire.has(map, contextId)) return undefined;
    const entry = Wire.object(map, contextId);
    const machineId = Wire.text(entry, 'machineId');
    const sessionId = Wire.text(entry, 'sessionId');
    const updatedAt = Wire.number(entry, 'updatedAt');
    const age = Date.now() - updatedAt;
    if (!validXiaoYiId(machineId) || !validXiaoYiId(sessionId) || age < 0 || age >= CONTEXT_TTL_MS) {
      throw new HeadlessHubFailure('xiaoyi_needs_screen');
    }
    return { machineId: machineId, sessionId: sessionId, updatedAt: updatedAt };
  }

  async setContextConversation(contextId: string, machineId: string, sessionId: string): Promise<void> {
    const profile = await this.loadActiveProfile();
    await this.writeContext(contextId, machineId, sessionId, scopeKey({ groupId: profile.id, managerId: profile.manager }));
  }

  private async writeContext(contextId: string, machineId: string, sessionId: string, scope: string): Promise<void> {
    if (!validA2AId(contextId) || !validXiaoYiId(machineId) || !validXiaoYiId(sessionId)) return;
    try {
      const key = this.contextMapKey(scope);
      const raw = await this.local.get(key);
      const map = raw ? Wire.parse(raw) : Wire.payload([], []);
      map[contextId] = Wire.payload(['machineId', 'sessionId', 'updatedAt'], [machineId, sessionId, Date.now()]);
      const keys = Object.keys(map);
      let nextMap: Record<string, Object> = map;
      if (keys.length > MAX_A2A_CONTEXTS) {
        keys.sort((a: string, b: string): number =>
          Wire.number(Wire.object(map, a), 'updatedAt') - Wire.number(Wire.object(map, b), 'updatedAt')
        );
        const keep = keys.slice(keys.length - MAX_A2A_CONTEXTS);
        nextMap = Wire.payload([], []);
        for (let i = 0; i < keep.length; i++) {
          const k = keep[i];
          if (validA2AId(k)) nextMap[k] = map[k];
        }
      }
      await this.local.put(key, JSON.stringify(nextMap));
    } catch (_) {
      // Non-fatal persistence failure.
    }
  }

  async runDiagnostics(): Promise<HeadlessDiagnosticReport> {
    const report: HeadlessDiagnosticReport = {
      paired: false,
      profileName: '',
      hubHost: '',
      credentialReadable: false,
      sshTunnelOnly: false,
      hubReachable: false,
      recordingAllowed: true,
      onlineMachines: 0,
      totalMachines: 0,
      errorCode: ''
    };
    try {
      const profile = await this.loadActiveProfile();
      report.paired = true;
      report.profileName = profile.name || profile.hubId || profile.id;
      report.hubHost = extractHostLabel(profile.baseUrl);
      report.sshTunnelOnly = (await this.sshRouteMode(profile.id)) === 'required';
      const token = await this.vault.get(profile.id);
      report.credentialReadable = !!token;
      report.recordingAllowed = await this.isRecordingModuleAllowed(profile.id);
      if (report.sshTunnelOnly) {
        report.errorCode = 'xiaoyi_ssh_open_app';
        return report;
      }
      if (!report.credentialReadable) {
        report.errorCode = 'xiaoyi_auth_expired';
        return report;
      }
      const machines = await this.listMachines();
      report.hubReachable = true;
      report.totalMachines = machines.length;
      report.onlineMachines = machines.filter((m: XiaoYiMachine): boolean => m.online && m.trusted).length;
      return report;
    } catch (error) {
      const mapped = mapHttpError(error as Error, report.hubHost);
      report.errorCode = mapped.code;
      return report;
    }
  }

  /** Query autonomous "Watching for you" monitors cleanly from the Hub. */
  async queryWatches(
    statusFilter: string = '',
    requestedProfileId: string = '',
    managerOverride?: string,
    forceLocked: boolean = false
  ): Promise<HeadlessWatchesResult> {
    if (typeof statusFilter !== 'string' || !['', 'active', 'paused'].includes(statusFilter.toLowerCase())) {
      throw new HeadlessHubFailure('xiaoyi_failed');
    }
    const initialLocked = forceLocked || await this.isDeviceLocked();
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      const cleanFilter = statusFilter.trim().toLowerCase();
      const path = cleanFilter ? assistantWatchesPath({ status: cleanFilter }) : assistantWatchesPath();
      const raw = await this.requestJson(conn, path);
      const snapshot = parseAssistantWatchesListResponse(raw);
      const rules: XiaoYiWatchRule[] = snapshot.watches.map((w: HarmonyAssistantWatch): XiaoYiWatchRule => {
        return {
          id: w.id,
          title: w.title || w.id,
          status: w.status || 'active',
          triggerCount: w.trigger_count,
          sourceLabel: w.source_label || w.source
        };
      });
      const locked = initialLocked || await this.isDeviceLocked();
      const summary = formatWatchesSummary(rules, this.effectiveLocale(), locked);
      if (locked) return { watches: [], summary: summary, deepLinkUri: '' };
      const route = createXiaoYiRoute('watches');
      route.profile = conn.profile.id;
      route.manager = conn.profile.manager;
      return {
        watches: rules,
        summary: summary,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: buildXiaoYiRouteUri(route)
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Pause or resume an explicit non-destructive watch rule with fail-closed lock-screen gating. */
  async toggleWatch(
    watchIdOrName: string,
    action: string = 'toggle',
    overrideLocked?: boolean,
    requestedProfileId: string = '',
    managerOverride?: string,
    exactId: boolean = false
  ): Promise<HeadlessWatchToggleResult> {
    const locked = overrideLocked === true || await this.isDeviceLocked();
    if (locked) {
      throw new HeadlessHubFailure('xiaoyi_unlock_required');
    }
    if (!validXiaoYiId(watchIdOrName) || !validXiaoYiText(action, 16)) throw new HeadlessHubFailure('xy2_watch_not_found');
    const cleanTarget = watchIdOrName;
    const cleanAction = action.trim().toLowerCase();
    if (cleanAction !== 'pause' && cleanAction !== 'resume' && cleanAction !== 'toggle') {
      throw new HeadlessHubFailure('xy2_watch_invalid_action', '', cleanAction);
    }
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      const rawList = await this.requestJson(conn, assistantWatchesPath());
      const snapshot = parseAssistantWatchesListResponse(rawList);
      // The display parser deduplicates by ID. A mutation must detect those collisions first.
      const rawRules = Wire.rows(rawList, 'watches');
      if (rawRules.some((row: Record<string, Object>): boolean => !validXiaoYiId(Wire.text(row, 'id')))) {
        throw new HeadlessHubFailure('xy2_watch_not_found');
      }
      if (snapshot.watches.length !== rawRules.length) throw ambiguous(snapshot.watches.map((w: HarmonyAssistantWatch): string => w.id));
      const rules: XiaoYiWatchRule[] = snapshot.watches.map((w: HarmonyAssistantWatch): XiaoYiWatchRule => {
        return {
          id: w.id,
          title: w.title || w.id,
          status: w.status || 'active',
          triggerCount: w.trigger_count,
          sourceLabel: w.source_label || w.source
        };
      });
      const picked = selectWatchRule(rules, cleanTarget, cleanAction, exactId);
      if (!picked.ok || !picked.watch || !picked.targetAction) {
        if (picked.choices) throw ambiguous(picked.choices);
        throw new HeadlessHubFailure(picked.errorCode || 'xy2_watch_not_found', conn.host, picked.target);
      }
      const opId = util.generateRandomUUID().toLowerCase();
      const endpoint = picked.targetAction === 'pause'
        ? assistantWatchPausePath(picked.watch.id)
        : assistantWatchResumePath(picked.watch.id);
      const mutatedRaw = await this.requestJson(conn, endpoint, 'POST', Wire.payload([], []), opId);
      const mutated = parseAssistantWatchMutationResponse(mutatedRaw);
      const nextRawStatus = mutated ? mutated.status : (picked.targetAction === 'pause' ? 'paused' : 'active');
      const nextStatus: 'watching' | 'paused' = nextRawStatus === 'paused' ? 'paused' : 'watching';
      const route = createXiaoYiRoute('watches');
      route.profile = conn.profile.id;
      route.manager = conn.profile.manager;
      return {
        watchId: picked.watch.id,
        title: (mutated && mutated.title) ? mutated.title : picked.watch.title,
        status: nextStatus,
        action: picked.targetAction,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: buildXiaoYiRouteUri(route)
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Best-effort profile/manager-scoped fallback URI for Intent error paths. */
  async scopedErrorDeepLink(dest: 'recording' | 'agents' | 'todos' | 'share'): Promise<string> {
    try {
      const profile = await this.loadActiveProfile();
      return buildXiaoYiScopedDeepLink(dest, profile.id, profile.manager);
    } catch (_) {
      return buildXiaoYiRouteUri(createXiaoYiRoute(dest));
    }
  }

  private mapMeetingOccurrences(events: readonly MeetingOccurrenceView[]): XiaoYiMeetingOccurrence[] {
    const out: XiaoYiMeetingOccurrence[] = [];
    for (let i = 0; i < events.length; i++) {
      const ev = events[i];
      const cleanId = sanitizeXiaoYiId(ev.eventId);
      const cleanBookingId = sanitizeXiaoYiId(ev.bookingId);
      const cleanProvider = (ev.provider || '').trim();
      const startMs = parseStrictRfc3339Ms(ev.start);
      const parsedEnd = ev.end ? parseStrictRfc3339Ms(ev.end) : 0;
      const endMs = !ev.end
        ? 0
        : (Number.isFinite(parsedEnd) && parsedEnd > 0 ? parsedEnd : Number.NaN);
      out.push({
        id: cleanId || (ev.eventId || '').trim(),
        bookingId: cleanBookingId,
        title: ev.title,
        provider: cleanProvider,
        startMs: Number.isFinite(startMs) && startMs >= 1 ? startMs : 0,
        endMs: endMs,
        status: ev.inProgress ? 'live' : 'upcoming',
        autoJoinEnabled: cleanBookingId.length > 0,
        canJoin: ev.joinState !== 'cancelled' && ev.joinState !== 'joined' && cleanProvider.length > 0 && cleanId.length > 0,
        canSkip: ev.joinState !== 'cancelled' && cleanBookingId.length > 0 && cleanId.length > 0,
        isPrivate: ev.isPrivate !== false
      });
    }
    return out;
  }

  /** Summarize upcoming and live meetings with lock-screen privacy redaction and recording-module awareness. */
  async checkNextMeeting(
    overrideLocked?: boolean,
    requestedProfileId: string = '',
    managerOverride?: string,
    operation?: A2AOperation
  ): Promise<HeadlessNextMeetingResult> {
    const initialLocked = overrideLocked === true || await this.isDeviceLocked();
    const profile = await this.loadActiveProfile(requestedProfileId);
    const recordingAllowed = await this.isRecordingModuleAllowed(profile.id, operation);
    const conn = await this.openConnection(profile.id, managerOverride ?? profile.manager);
    try {
      if (operation) this.checkOperation(conn, operation);
      const raw = await this.requestJson(conn, meetingsUpcomingPath(2));
      const parsed = parseMeetingsUpcoming(raw);
      const occurrences = this.mapMeetingOccurrences(parsed.events);
      const afterLocked = overrideLocked === true || await this.isDeviceLocked();
      const effectiveLocked = initialLocked || afterLocked;
      const summary = summarizeXiaoYiNextMeetings(
        occurrences,
        Date.now(),
        effectiveLocked,
        recordingAllowed,
        this.effectiveLocale(),
        conn.profile.id,
        conn.profile.manager
      );
      if (effectiveLocked) return { summary: summary, deepLinkUri: '' };
      return {
        summary: summary,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: summary.deepLinkUri
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Join or skip a single scheduled meeting occurrence; fails closed when locked, cancelled, or recording module is off. */
  async manageMeetingJoin(
    action: string,
    target: string | XiaoYiMeetingTargetQuery = '',
    overrideLocked?: boolean,
    requestedProfileId: string = '',
    managerOverride?: string,
    isCancelled?: () => boolean,
    choiceScope: string = '',
    operation?: A2AOperation
  ): Promise<HeadlessManageMeetingResult> {
    const initialLocked = overrideLocked === true || await this.isDeviceLocked();
    if (initialLocked) {
      throw new HeadlessHubFailure('xiaoyi_unlock_required');
    }
    if (isCancelled && isCancelled()) {
      throw new HeadlessHubFailure('xiaoyi_cancelled');
    }
    const profile = await this.loadActiveProfile(requestedProfileId);
    await this.assertRecordingModuleAllowed(profile.id, operation);
    const conn = await this.openConnection(profile.id, managerOverride ?? profile.manager);
    conn.isCancelled = isCancelled;
    try {
      if (operation) this.checkOperation(conn, operation);
      if (choiceScope && choiceScope !== conn.scope) throw new HeadlessHubFailure('xiaoyi_needs_screen');
      const raw = await this.requestJson(conn, meetingsUpcomingPath(2));
      const parsed = parseMeetingsUpcoming(raw);
      const occurrences = this.mapMeetingOccurrences(parsed.events);
      const picked = selectXiaoYiMeetingTarget(occurrences, action, target, Date.now(), false);
      if (!picked.ok || !picked.meeting || !picked.action) {
        const failure = new HeadlessHubFailure(picked.errorCode || 'xy2_meeting_not_found', conn.host, picked.target, 0, '', picked.choices);
        if (picked.choices) failure.choiceScope = conn.scope;
        throw failure;
      }
      if (isCancelled && isCancelled()) {
        throw new HeadlessHubFailure('xiaoyi_cancelled');
      }
      const prePostLocked = await this.isDeviceLocked();
      if (prePostLocked) {
        throw new HeadlessHubFailure('xiaoyi_unlock_required');
      }
      if (isCancelled && isCancelled()) {
        throw new HeadlessHubFailure('xiaoyi_cancelled');
      }
      const meeting = picked.meeting;
      const opId = operation?.id ?? util.generateRandomUUID().toLowerCase();
      if (picked.action === 'skip') {
        const skipPath = meetingsBookingSkipPath(meeting.bookingId);
        const skipBody = buildMeetingBookingSkipRequest(meeting.id);
        const skipEventId = Wire.text(skipBody, 'event_id');
        if (!skipPath || !skipEventId) {
          throw new HeadlessHubFailure('xy2_meeting_not_skippable', conn.host, picked.target);
        }
        await this.requestJson(conn, skipPath, 'POST', skipBody, opId);
      } else {
        const requestProvider = picked.transportProvider || meeting.provider;
        const joinBody = buildMeetingJoinEventRequest(requestProvider, meeting.id);
        if (!joinBody) {
          throw new HeadlessHubFailure('xy2_meeting_not_joinable', conn.host, picked.target);
        }
        await this.requestJson(conn, MEETINGS_JOIN_PATH, 'POST', joinBody, opId);
      }
      const postPostLocked = await this.isDeviceLocked();
      const finalRedacted = picked.redacted || postPostLocked;
      return {
        meetingId: finalRedacted ? '' : meeting.id,
        action: picked.action,
        title: finalRedacted ? '' : meeting.title,
        redacted: finalRedacted,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: buildXiaoYiScopedDeepLink('recording', conn.profile.id, conn.profile.manager)
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Summarize active Swarm teams across sessions with lock-screen redaction and single-swarm link fencing. */
  async checkSwarmStatus(
    overrideLocked?: boolean,
    requestedProfileId: string = '',
    managerOverride?: string,
    operation?: A2AOperation
  ): Promise<HeadlessSwarmStatusResult> {
    const initialLocked = overrideLocked === true || await this.isDeviceLocked();
    const conn = await this.openConnection(requestedProfileId, managerOverride);
    try {
      if (operation) this.checkOperation(conn, operation);
      const res = await this.requestJson(conn, '/api/v1/sessions');
      const rows = Wire.rows(res, 'sessions');
      const swarms: XiaoYiSwarmItem[] = [];
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i];
        if (Wire.bool(row, 'archived') || Wire.bool(row, 'assistant')) continue;
        const machineId = Wire.text(row, 'machine') || Wire.text(row, 'machine_id');
        const sessionId = Wire.text(row, 'session_id') || Wire.text(row, 'session') || Wire.text(row, 'id');
        const title = Wire.text(row, 'title');
        const swarmObj = Wire.object(row, 'swarm');
        if (Wire.bool(swarmObj, 'present', false)) {
          const workingCount = Wire.number(swarmObj, 'working_count', Wire.number(swarmObj, 'working', 0));
          const waitingCount = Wire.number(swarmObj, 'waiting_count', Wire.number(swarmObj, 'waiting', 0));
          const workerCount = Wire.number(swarmObj, 'worker_count', Wire.number(swarmObj, 'member_count', 0));
          swarms.push({
            machine: machineId,
            session: sessionId,
            swarmId: Wire.text(swarmObj, 'swarm_id') || Wire.text(swarmObj, 'id'),
            title: Wire.text(swarmObj, 'title') || title,
            active: Wire.bool(swarmObj, 'active', false) || workingCount > 0 || waitingCount > 0,
            workingCount: workingCount,
            waitingCount: waitingCount,
            totalCount: Math.max(workerCount, workingCount + waitingCount),
            doneThreads: Wire.number(swarmObj, 'done_threads', Wire.number(swarmObj, 'threads_done', 0)),
            totalThreads: Wire.number(swarmObj, 'total_threads', Wire.number(swarmObj, 'threads_total', 0))
          });
          continue;
        }
        const workers = Wire.rows(row, 'swarm_workers');
        if (workers.length > 0) {
          let workerCount = 0;
          let workingCount = 0;
          let waitingCount = 0;
          for (let j = 0; j < workers.length; j++) {
            const w = workers[j];
            if (!Wire.text(w, 'name')) continue;
            workerCount++;
            const st = Wire.text(w, 'state').toLowerCase();
            if (st === 'working' || st === 'running') workingCount++;
            else if (st === 'waiting' || st === 'idle' || st === 'blocked') waitingCount++;
          }
          if (workerCount > 0) {
            swarms.push({
              machine: machineId,
              session: sessionId,
              swarmId: '',
              title: title,
              active: (workingCount + waitingCount) > 0,
              workingCount: workingCount,
              waitingCount: waitingCount,
              totalCount: workerCount,
              doneThreads: 0,
              totalThreads: 0
            });
          }
        }
      }
      const afterLocked = overrideLocked === true || await this.isDeviceLocked();
      const effectiveLocked = initialLocked || afterLocked;
      const summary = summarizeXiaoYiSwarmStatus(
        swarms,
        effectiveLocked,
        this.effectiveLocale(),
        conn.profile.id,
        conn.profile.manager
      );
      if (effectiveLocked) return { summary: summary, deepLinkUri: '' };
      return {
        summary: summary,
        profileId: conn.profile.id,
        managerId: conn.profile.manager,
        deepLinkUri: summary.deepLinkUri
      };
    } finally {
      conn.transport.close();
    }
  }

  /** Save a voice memo as either a personal to-do or a review-first draft (never auto-sends; requires unlock). */
  async quickVoiceCapture(
    content: string,
    target: string = 'todo',
    notes: string = '',
    overrideLocked?: boolean,
    isCancelled?: () => boolean,
    operation?: A2AOperation
  ): Promise<HeadlessVoiceCaptureResult> {
    const initialLocked = overrideLocked === true || await this.isDeviceLocked();
    if (initialLocked) {
      throw new HeadlessHubFailure('xiaoyi_unlock_required');
    }
    if (isCancelled && isCancelled()) {
      throw new HeadlessHubFailure('xiaoyi_cancelled');
    }
    const profile = await this.loadActiveProfile();
    const manager = operation ? await this.resolveManager(profile, operation) : profile.manager;
    const plan = planXiaoYiVoiceCapture(content, target, notes, false, profile.id, manager);
    if (!plan.ok) {
      throw new HeadlessHubFailure(plan.errorCode || 'xy2_capture_empty');
    }
    if (isCancelled && isCancelled()) {
      throw new HeadlessHubFailure('xiaoyi_cancelled');
    }
    const preCommitLocked = await this.isDeviceLocked();
    if (preCommitLocked) {
      throw new HeadlessHubFailure('xiaoyi_unlock_required');
    }
    if (isCancelled && isCancelled()) {
      throw new HeadlessHubFailure('xiaoyi_cancelled');
    }
    if (plan.target === 'draft') {
      return {
        target: 'draft',
        id: '',
        text: plan.redacted ? '' : plan.draftText,
        redacted: plan.redacted,
        autoSend: false,
        deepLinkUri: plan.deepLinkUri
      };
    }
    const saved = await this.addTodo(plan.title, plan.notes, isCancelled, profile, operation);
    const postLocked = await this.isDeviceLocked();
    const finalRedacted = plan.redacted || postLocked || hasSensitiveXiaoYiText(saved.title);
    return {
      target: 'todo',
      id: finalRedacted ? '' : saved.id,
      text: finalRedacted ? '' : saved.title,
      redacted: finalRedacted,
      autoSend: false,
      deepLinkUri: plan.deepLinkUri
    };
  }
}
