/**
 * Pure TypeScript New Agent startup readiness, directory normalization/fallback,
 * permission mode filtering, reconnect auto-retry, and first-message attachment rules.
 * Zero ArkUI dependencies so host Node test suites can import directly.
 */

import { conversationPermissionModes } from './PhoneSettingsPermissions.ts';
import {
  DRIVER_FAMILY_CODEX,
  DRIVER_FAMILY_TRAEX,
  parseDriverDescriptor,
  resolveDriver
} from './DriverDescriptor.ts';
import type { DriverDescriptorWire } from './DriverDescriptor.ts';

export type AgentStartBlockerKind =
  | 'hubOffline'
  | 'machineMissing'
  | 'machineOffline'
  | 'loadingMachine'
  | 'presetNeedsModels'
  | 'directoryMissing'
  | 'launcherMissing'
  | 'codexNeedsMessage'
  | 'orchestratorInvalid'
  | 'attachmentsHold'
  | 'treeUnavailable';

export type AgentStartRecoveryAction =
  | 'none'
  | 'waitReconnect'
  | 'pickOnlineMachine'
  | 'pickFolder'
  | 'pickLauncher'
  | 'focusPrompt';

export interface AgentStartBlocker {
  readonly kind: AgentStartBlockerKind;
  readonly messageKey: string;
  readonly recovery: AgentStartRecoveryAction;
  readonly rawMessage?: string;
}

export interface AgentStartReadinessInput {
  readonly hubConnected: boolean;
  readonly hasMachine: boolean;
  readonly machineOnline: boolean;
  readonly hasPreset: boolean;
  readonly hasMachinesShown: boolean;
  readonly hasOnlineMachine: boolean;
  readonly defaultsLoaded: boolean;
  readonly loading: boolean;
  readonly starting: boolean;
  readonly presetNeedsModels?: boolean;
  readonly cwd: string;
  readonly desktopScratch?: boolean;
  readonly treeRequired?: boolean;
  readonly treeValid?: boolean;
  readonly launcher: string;
  readonly unifiedModels?: boolean;
  readonly hasLaunchers: boolean;
  readonly launcherBlocked?: boolean;
  readonly codexNeedsMessage: boolean;
  readonly orchestratorProblem?: string;
  readonly attachmentsHold?: string;
}

export interface RecentSessionFolderCandidate {
  readonly machineId: string;
  readonly manager?: string;
  readonly group?: string;
  readonly assistant?: boolean;
  readonly archived?: boolean;
  readonly cwd: string;
  readonly updatedAt?: string;
}

export interface DefaultAgentFolderInput {
  readonly saved?: string;
  readonly recentDirs?: readonly string[];
  readonly sessions?: readonly RecentSessionFolderCandidate[];
  readonly machineId: string;
  readonly machineManager?: string;
  readonly machineGroup?: string;
  readonly machineHome?: string;
  readonly dirsPath?: string;
}

export interface NewAgentLauncherMeta {
  readonly name: string;
  readonly agent?: string;
  readonly agentType?: string;
  readonly source?: string;
  readonly permissionModes?: readonly string[];
  readonly promptOptional?: boolean;
  readonly driver?: DriverDescriptorWire | Record<string, Object>;
}

export interface NewAgentPermissionChoice {
  readonly id: string;
  readonly customLabel?: string;
}

export const NEW_AGENT_MAX_STAGED_FILES: number = 8;
export const NEW_AGENT_MAX_FILE_BYTES: number = 32 * 1024 * 1024;
export const FIRST_MESSAGE_IMAGE_FALLBACK: string = 'Please look at the image [Assistant View 5ad878]';

function cleanPosix(path: string): string {
  const parts: string[] = [];
  for (const part of path.split('/')) {
    if (!part || part === '.') continue;
    if (part === '..') {
      if (parts.length > 0) parts.pop();
    } else {
      parts.push(part);
    }
  }
  return '/' + parts.join('/');
}

function isAsciiLetter(ch: string): boolean {
  if (ch.length !== 1) return false;
  const code = ch.charCodeAt(0);
  return (code >= 65 && code <= 90) || (code >= 97 && code <= 122);
}

function isWindowsCanonical(canonical: string): boolean {
  if (canonical.startsWith('//')) return true;
  return canonical.length >= 3 && isAsciiLetter(canonical.charAt(0)) && canonical.charAt(1) === ':' && canonical.charAt(2) === '/';
}

/**
 * Canonicalize POSIX, Windows drive, and UNC absolute directories.
 * Matches `apple/Persona/Views/NewChat/NewAgentStart.swift:canonicalDirectory`.
 */
export function canonicalDirectory(path: string): string | undefined {
  if (!path || path.indexOf('\0') >= 0) return undefined;
  const trimmed = path.trim();
  if (!trimmed) return undefined;
  if (trimmed.length >= 2 && isAsciiLetter(trimmed.charAt(0)) && trimmed.charAt(1) === ':') {
    if (trimmed.length < 3 || (trimmed.charAt(2) !== '\\' && trimmed.charAt(2) !== '/')) return undefined;
    const drive = trimmed.charAt(0).toLowerCase() + ':';
    const rest = trimmed.slice(2).replace(/\\/g, '/');
    return drive + cleanPosix(rest);
  }
  if (trimmed.startsWith('\\\\') || trimmed.startsWith('//')) {
    const tail = trimmed.slice(2).replace(/\\/g, '/');
    const parts = tail.split('/');
    if (parts.length < 2) return undefined;
    for (let i = 0; i < 2; i++) {
      const head = parts[i];
      if (!head || head === '.' || head === '..') return undefined;
    }
    const root = '//' + parts[0].toLowerCase() + '/' + parts[1].toLowerCase();
    const rest = cleanPosix(parts.slice(2).join('/'));
    return root + (rest === '/' ? '' : rest);
  }
  if (!trimmed.startsWith('/')) return undefined;
  return cleanPosix(trimmed);
}

/**
 * Normalize user-entered directory strings (trim whitespace, normalize slashes while preserving
 * UNC `\\` / `//` prefixes and Windows drive backslashes). Does not invent `/` for relative strings.
 */
export function normalizeDirectoryInput(raw: string | undefined | null): string {
  if (typeof raw !== 'string') return '';
  const trimmed = raw.trim();
  if (!trimmed || trimmed.indexOf('\0') >= 0) return '';
  if (trimmed.startsWith('\\\\')) {
    return '\\\\' + trimmed.slice(2).replace(/[\\/]+/g, '\\').replace(/\\+$/, '');
  }
  if (/^[A-Za-z]:[\\/]/.test(trimmed)) {
    const useBackslash = trimmed.includes('\\') && !trimmed.includes('/');
    const cleaned = canonicalDirectory(trimmed);
    if (!cleaned) return trimmed;
    const preservedDrive = trimmed.charAt(0) + ':' + cleaned.slice(2);
    if (useBackslash) {
      return preservedDrive.slice(0, 2) + preservedDrive.slice(2).replace(/\//g, '\\');
    }
    return preservedDrive;
  }
  if (trimmed.startsWith('//')) {
    return '//' + trimmed.slice(2).replace(/\/+/g, '/').replace(/\/+$/, '');
  }
  if (trimmed.startsWith('/')) {
    return cleanPosix(trimmed);
  }
  return trimmed.replace(/\/+$/, '');
}

/**
 * Return the trimmed normalized folder path if it is a valid absolute POSIX/Windows/UNC directory.
 */
export function validAbsoluteFolder(path: string | undefined | null): string | undefined {
  if (typeof path !== 'string') return undefined;
  const trimmed = path.trim();
  if (!trimmed || trimmed.indexOf('\0') >= 0) return undefined;
  if (!canonicalDirectory(trimmed)) return undefined;
  return normalizeDirectoryInput(trimmed);
}

/**
 * Whether `path` points inside a Codex App temporary chat folder
 * (`<home>/Documents/Codex/<yyyy-mm-dd>/<name>`).
 */
export function isCodexScratchFolder(path: string): boolean {
  const canonical = canonicalDirectory(path);
  if (!canonical) return false;
  const windows = isWindowsCanonical(canonical);
  const parts = canonical.split('/').filter((segment: string) => segment.length > 0);
  if (parts.length < 4) return false;
  const n = parts.length;
  const docs = windows ? parts[n - 4].toLowerCase() === 'documents' : parts[n - 4] === 'Documents';
  const codex = windows ? parts[n - 3].toLowerCase() === 'codex' : parts[n - 3] === 'Codex';
  const date = parts[n - 2];
  if (!docs || !codex || date.length !== 10) return false;
  for (let i = 0; i < 10; i++) {
    const ch = date.charAt(i);
    if (i === 4 || i === 7) {
      if (ch !== '-') return false;
    } else if (ch < '0' || ch > '9') {
      return false;
    }
  }
  return true;
}

export function usableProjectFolder(path: string | undefined | null): string | undefined {
  const valid = validAbsoluteFolder(path);
  if (!valid || isCodexScratchFolder(valid)) return undefined;
  return valid;
}

export function isWorktreePath(path: string): boolean {
  const segments = path.split(/[\\/]/);
  for (const raw of segments) {
    const seg = raw.toLowerCase();
    if (!seg) continue;
    if (seg === 'worktrees' || seg === '.worktrees') return true;
    if (seg.endsWith('_worktrees') && seg.length > '_worktrees'.length) return true;
    if (seg.endsWith('-worktrees') && seg.length > '-worktrees'.length) return true;
  }
  return false;
}

export function orderedProjectPaths(paths: readonly string[]): string[] {
  const primary: string[] = [];
  const worktrees: string[] = [];
  for (const raw of paths) {
    if (isWorktreePath(raw)) worktrees.push(raw);
    else primary.push(raw);
  }
  return primary.concat(worktrees);
}

/**
 * Fallback priority (#21354):
 * 1. Remembered folder (`saved`) if valid and not a Codex scratch directory
 * 2. Node-reported recent directories (`recentDirs`), primary repos ahead of worktrees
 * 3. Client session history for `machineId` (`sessions`), newest primary folder ahead of worktrees
 * 4. Machine home directory (`machineHome`)
 * 5. `/dirs?path=` resolved directory (`dirsPath`)
 */
export function resolveDefaultAgentFolder(input: DefaultAgentFolderInput): string {
  const remembered = usableProjectFolder(input.saved);
  if (remembered) return remembered;

  if (input.recentDirs && input.recentDirs.length > 0) {
    for (const candidate of orderedProjectPaths(input.recentDirs)) {
      const valid = usableProjectFolder(candidate);
      if (valid) return valid;
    }
  }

  if (input.machineId && input.sessions && input.sessions.length > 0) {
    interface IndexedSession {
      readonly cwd: string;
      readonly time: number;
      readonly offset: number;
    }
    const matching: IndexedSession[] = [];
    for (let i = 0; i < input.sessions.length; i++) {
      const session = input.sessions[i];
      if (session.machineId !== input.machineId) continue;
      if (input.machineManager && session.manager && session.manager !== input.machineManager) continue;
      if (input.machineGroup && session.group && session.group !== input.machineGroup) continue;
      if (session.assistant || session.archived) continue;
      const valid = usableProjectFolder(session.cwd);
      if (!valid) continue;
      const parsed = session.updatedAt ? Date.parse(session.updatedAt) : 0;
      matching.push({ cwd: valid, time: Number.isFinite(parsed) ? parsed : 0, offset: i });
    }
    matching.sort((a: IndexedSession, b: IndexedSession): number => {
      if (b.time !== a.time) return b.time - a.time;
      return a.offset - b.offset;
    });
    const ordered = orderedProjectPaths(matching.map((entry: IndexedSession) => entry.cwd));
    if (ordered.length > 0) return ordered[0];
  }

  const fromHome = usableProjectFolder(input.machineHome);
  if (fromHome) return fromHome;

  const fromDirs = usableProjectFolder(input.dirsPath);
  if (fromDirs) return fromDirs;

  return '';
}

export function normalizeSubmittedDirectory(directory: string, treeCwd?: string): string {
  if (treeCwd && treeCwd.trim()) {
    return validAbsoluteFolder(treeCwd) || treeCwd.trim();
  }
  return validAbsoluteFolder(directory) || '';
}

export function isNativeOmpLauncher(launcher: NewAgentLauncherMeta | undefined): boolean {
  if (!launcher) return false;
  const runtime = (launcher.agentType || launcher.agent || '').trim().toLowerCase();
  const source = (launcher.source || '').trim().toLowerCase();
  return launcher.name.trim().toLowerCase() === 'omp' &&
    ['', 'zshrc', 'path', 'builtin'].includes(source) &&
    (!runtime || runtime === 'omp');
}

export function isTerminalTraexLauncher(launcher: NewAgentLauncherMeta | undefined): boolean {
  if (!launcher) return false;
  const source = (launcher.source || '').trim().toLowerCase();
  const parsed = launcher.driver ? parseDriverDescriptor(launcher.driver as Object) : undefined;
  const resolved = resolveDriver({
    agent: launcher.agentType || launcher.agent,
    launcher: launcher.name,
    driver: parsed
  });
  if (parsed && parsed.refuses_start_permission_modes === true && resolved.family === DRIVER_FAMILY_TRAEX) {
    return source === 'zshrc' || source === '';
  }
  return resolved.family === DRIVER_FAMILY_TRAEX && (source === 'zshrc' || source === '');
}

export function isCodexLauncher(launcher: NewAgentLauncherMeta | undefined): boolean {
  if (!launcher) return false;
  const resolved = resolveDriver({
    agent: launcher.agentType || launcher.agent,
    launcher: launcher.name,
    driver: launcher.driver
  });
  return resolved.family === DRIVER_FAMILY_CODEX;
}

export function supportsFirstMessageDirectStart(launcher: NewAgentLauncherMeta | undefined): boolean {
  if (!launcher) return false;
  // prompt_optional is an omitempty bool on the wire (server/internal/proto/launcher.go):
  // an absent key is the zero value false, so only an explicit true lets a Codex
  // launcher start without a first message. The family descriptor's
  // behaviors.first_message_direct_start is a family default and must not supply the
  // missing per-launcher value: codex-app omits the flag and the node rejects a blank
  // start with codex_needs_prompt. Non-Codex launchers keep their existing default.
  if (launcher.promptOptional === true) return true;
  return !isCodexLauncher(launcher);
}

export function supportsFirstMessageAttachments(launcher: NewAgentLauncherMeta | undefined): boolean {
  if (!launcher || !launcher.name) return true;
  if (isCodexLauncher(launcher) || isNativeOmpLauncher(launcher)) return false;
  return true;
}

/**
 * Listed permission modes offered on New Agent beside `""` (Use Launcher's).
 * Aligns with `apple/Persona/Views/NewChat/StartModes.swift` and `DriverDescriptorWire`.
 */
export function resolveNewAgentPermissionModes(launcher: NewAgentLauncherMeta | undefined): NewAgentPermissionChoice[] {
  if (isNativeOmpLauncher(launcher)) {
    return [];
  }
  const parsed = launcher?.driver ? parseDriverDescriptor(launcher.driver as Object) : undefined;
  if (parsed) {
    if (parsed.refuses_start_permission_modes === true) return [];
    const explicit = launcher?.permissionModes || [];
    const sourceModes: readonly string[] = explicit.length > 0
      ? explicit
      : resolveDriver({ agent: launcher?.agentType || launcher?.agent, launcher: launcher?.name, driver: parsed }).permissionModes;
    if (sourceModes.length > 0) {
      const out: NewAgentPermissionChoice[] = [];
      for (const mode of sourceModes) {
        if (!mode || mode === 'launcher_default') continue;
        if (conversationPermissionModes.includes(mode)) {
          out.push({ id: mode });
        } else {
          out.push({ id: mode, customLabel: mode });
        }
      }
      return out;
    }
  }
  if (isTerminalTraexLauncher(launcher)) {
    return [];
  }
  const listed = launcher?.permissionModes || [];
  if (listed.length > 0) {
    const out: NewAgentPermissionChoice[] = [];
    for (const mode of listed) {
      if (!mode || mode === 'launcher_default') continue;
      if (conversationPermissionModes.includes(mode)) {
        out.push({ id: mode });
      } else {
        out.push({ id: mode, customLabel: mode });
      }
    }
    return out;
  }
  const source = (launcher?.source || '').trim().toLowerCase();
  const agent = (launcher?.agent || launcher?.agentType || '').trim().toLowerCase();
  const limited = source === 'paseo' && agent !== '' && agent !== 'claude' && agent !== 'codex';
  if (limited) {
    return [{ id: 'bypassPermissions' }];
  }
  return conversationPermissionModes.map((id: string): NewAgentPermissionChoice => ({ id }));
}

export function sentNewAgentPermissionMode(mode: string, launcher: NewAgentLauncherMeta | undefined): string {
  if (!mode) return '';
  const offered = resolveNewAgentPermissionModes(launcher);
  return offered.some((choice: NewAgentPermissionChoice) => choice.id === mode) ? mode : '';
}

export function newAgentPermissionDetailKey(mode: string): string {
  if (mode === 'bypassPermissions') return 'header_permission_full_detail';
  if (['default', 'acceptEdits', 'plan', 'auto'].includes(mode)) {
    return 'header_permission_detail_' + mode;
  }
  return '';
}

export function firstMessageAttachmentHoldKey(
  launcher: NewAgentLauncherMeta | undefined,
  attached: boolean,
  uploading: boolean
): string {
  if (attached && isCodexLauncher(launcher)) return 'start_attachments_codex_refused';
  if (attached && isNativeOmpLauncher(launcher)) return 'start_attachments_omp_refused';
  if (uploading) return 'start_attachments_uploading';
  return '';
}

export function buildFirstMessageText(
  prompt: string,
  contextBlock: string,
  uploadedFilePaths: readonly string[],
  photoCount: number
): string {
  const typed = prompt.trim();
  const lead = contextBlock ? (typed ? contextBlock + '\n\n' + typed : contextBlock) : typed;
  const quotedPaths = uploadedFilePaths
    .filter((p: string) => p.length > 0)
    .map((p: string) => quoteShellPath(p));
  const parts = lead ? [lead].concat(quotedPaths) : quotedPaths;
  const joined = parts.join('\n');
  if (!joined && photoCount > 0) return FIRST_MESSAGE_IMAGE_FALLBACK;
  return joined;
}

export function quoteShellPath(path: string): string {
  if (!path) return '';
  if (!/[\s"'\\$`!()&;|<>?*[\]{}]/.test(path)) return path;
  return "'" + path.replace(/'/g, "'\\''") + "'";
}

export function validateFirstMessageAttachmentSize(fileCount: number, fileBytes: number): string {
  if (fileCount >= NEW_AGENT_MAX_STAGED_FILES) return 'chat_attachment_limit_reached';
  if (fileBytes > NEW_AGENT_MAX_FILE_BYTES) return 'chat_attachment_file_too_large';
  return '';
}

/**
 * First concrete blocker preventing Start Chat from running, or undefined when ready.
 */
export function resolveAgentStartBlocker(input: AgentStartReadinessInput): AgentStartBlocker | undefined {
  if (input.starting) return undefined;
  if (!input.hubConnected) {
    return {
      kind: 'hubOffline',
      messageKey: 'start_blocker_hub_offline',
      recovery: 'waitReconnect'
    };
  }
  if (!input.hasMachine) {
    return {
      kind: 'machineMissing',
      messageKey: input.hasPreset
        ? 'start_blocker_space_machine_missing'
        : (input.hasMachinesShown ? 'start_blocker_pick_machine' : 'start_blocker_no_machines'),
      recovery: 'none'
    };
  }
  if (!input.machineOnline) {
    return {
      kind: 'machineOffline',
      messageKey: (input.hasPreset || !input.hasOnlineMachine)
        ? 'start_blocker_machine_offline'
        : 'start_blocker_machine_offline_pick_other',
      recovery: (!input.hasPreset && input.hasOnlineMachine) ? 'pickOnlineMachine' : 'waitReconnect'
    };
  }
  if (input.loading || !input.defaultsLoaded) {
    return {
      kind: 'loadingMachine',
      messageKey: 'start_blocker_loading_machine',
      recovery: 'none'
    };
  }
  if (input.presetNeedsModels) {
    return {
      kind: 'presetNeedsModels',
      messageKey: 'start_blocker_loading_preset_models',
      recovery: 'none'
    };
  }
  if (input.treeRequired && !input.treeValid) {
    return {
      kind: 'treeUnavailable',
      messageKey: 'project_gone',
      recovery: 'pickFolder'
    };
  }
  if (!input.desktopScratch && !validAbsoluteFolder(input.cwd)) {
    return {
      kind: 'directoryMissing',
      messageKey: input.cwd.trim().length > 0 ? 'start_blocker_invalid_directory' : 'start_blocker_pick_directory',
      recovery: 'pickFolder'
    };
  }
  if (input.launcherBlocked || (!input.launcher && !input.unifiedModels)) {
    return {
      kind: 'launcherMissing',
      messageKey: input.launcherBlocked
        ? 'start_blocker_launcher_unavailable'
        : (input.hasLaunchers ? 'start_blocker_pick_launcher' : 'start_blocker_no_launchers'),
      recovery: 'pickLauncher'
    };
  }
  if (input.codexNeedsMessage) {
    return {
      kind: 'codexNeedsMessage',
      messageKey: 'start_blocker_codex_needs_message',
      recovery: 'focusPrompt'
    };
  }
  if (input.orchestratorProblem && input.orchestratorProblem.trim().length > 0) {
    return {
      kind: 'orchestratorInvalid',
      messageKey: 'failed',
      rawMessage: input.orchestratorProblem.trim(),
      recovery: 'none'
    };
  }
  if (input.attachmentsHold && input.attachmentsHold.trim().length > 0) {
    return {
      kind: 'attachmentsHold',
      messageKey: input.attachmentsHold.trim(),
      recovery: 'none'
    };
  }
  return undefined;
}

/**
 * Coordinates wait-for-reconnect auto-retry while New Agent is open with an offline
 * Hub or offline target computer.
 */
export class AgentReconnectRetryCoordinator {
  private armedFingerprint: string = '';
  private retryRevision: number = 0;
  private wasOnline: boolean = false;
  private lastGeneration: number = -1;

  // shouldAutoRetry consumes the arm before async preparation starts. A later
  // cancellation (even while unarmed) must still invalidate that preparation.
  get token(): number { return this.retryRevision; }

  get armed(): boolean {
    return this.armedFingerprint.length > 0;
  }

  arm(fingerprint: string, currentlyOnline: boolean, generation: number): void {
    this.retryRevision++;
    this.armedFingerprint = fingerprint;
    this.wasOnline = currentlyOnline;
    this.lastGeneration = generation;
  }

  disarm(): void {
    this.retryRevision++;
    this.armedFingerprint = '';
    this.wasOnline = false;
    this.lastGeneration = -1;
  }

  onFingerprintChanged(currentFingerprint: string): void {
    if (currentFingerprint !== this.armedFingerprint) {
      this.disarm();
    }
  }

  /**
   * Returns true and disarms once when connectivity returns (or reconnect generation
   * advances while online) for the same armed setup fingerprint.
   */
  shouldAutoRetry(onlineNow: boolean, generation: number, currentFingerprint: string): boolean {
    if (!this.armedFingerprint) {
      this.wasOnline = onlineNow;
      this.lastGeneration = generation;
      return false;
    }
    if (currentFingerprint !== this.armedFingerprint) {
      this.disarm();
      return false;
    }
    const transitionedOnline = onlineNow && (!this.wasOnline || generation !== this.lastGeneration);
    this.wasOnline = onlineNow;
    this.lastGeneration = generation;
    if (transitionedOnline) {
      this.disarm();
      return true;
    }
    return false;
  }
}

export interface FailedLaunchDiscardInput {
  readonly hasFailure: boolean;
  readonly creating: boolean;
  readonly uncertain: boolean;
  readonly desktopSetupIncomplete: boolean;
  readonly definitive?: boolean;
  readonly operationBlocked?: boolean;
}

export interface UnsentFailedLaunchContentInput {
  readonly prompt: string;
  readonly stagedAttachmentCount: number;
  readonly hasForwardedContent: boolean;
}

export interface AgentLaunchFailureInput {
  readonly message: string;
  readonly code?: string;
  readonly status?: number;
  readonly resultUnknown?: boolean;
  readonly resultPending?: boolean;
  readonly operationBlocked?: boolean;
}

export interface AgentLaunchFailureClassification {
  readonly uncertain: boolean;
  readonly desktopSetupIncomplete: boolean;
  readonly definitive: boolean;
}

export interface AgentLaunchDiscardSnapshot {
  readonly ownerScope: string;
  readonly generation: number;
  readonly formRevision: number;
  readonly draftKey: string;
  readonly fingerprint: string;
}

export function matchesDiscardSnapshot(
  snapshot: AgentLaunchDiscardSnapshot,
  current: AgentLaunchDiscardSnapshot
): boolean {
  return snapshot.ownerScope === current.ownerScope &&
    snapshot.generation === current.generation &&
    snapshot.formRevision === current.formRevision &&
    snapshot.draftKey === current.draftKey &&
    snapshot.fingerprint === current.fingerprint;
}

const DEFINITIVE_LAUNCH_ERROR_CODES: Set<string> = new Set<string>([
  'codex_needs_prompt',
  'agent_speed_invalid',
  'launcher_missing',
  'worktree_path_taken',
  'invalid_directory',
  'invalid_cwd',
  'invalid_launcher',
  'invalid_model',
  'invalid_effort',
  'invalid_permission_mode',
  'invalid_prompt',
  'invalid_worktree',
  'folder_not_found',
  'folder_invalid',
  'permission_denied',
  'forbidden',
  'bad_request',
  'quota_exceeded'
]);

const UNCERTAIN_LAUNCH_ERROR_RE: RegExp =
  /(result_unknown|unknown|pending|timeout|timed_out|etimedout|econnreset|network|offline|connection_lost|conn_reset|uncertain|socket|fetch_failed|aborted)/i;

/**
 * Fail-closed classifier for failed Agent launches (#34321).
 * Discard is permitted ONLY when the launch failure is definitively rejected before start
 * (confirmed non-uncertain 4xx in {400, 401, 403, 404, 422}, or an exact recognized pre-start rejection code).
 * Any unknown, pending, blocked, 409/425/499, network/transport, malformed response, or unrecognized failure
 * stays non-discardable.
 */
export function classifyAgentLaunchFailure(
  error: AgentLaunchFailureInput | string,
  operationBlocked: boolean = false
): AgentLaunchFailureClassification {
  const input: AgentLaunchFailureInput = typeof error === 'string'
    ? { message: error, operationBlocked }
    : error;
  const msg = (input.message || '').trim().toLowerCase();
  const code = (input.code || '').trim().toLowerCase();
  const status = typeof input.status === 'number' && Number.isFinite(input.status) ? Math.floor(input.status) : 0;
  const blocked = input.operationBlocked === true || operationBlocked === true;
  const desktopSetupIncomplete =
    code === 'desktop_setup_incomplete' ||
    code.includes('desktop_setup') ||
    msg === 'desktop_setup_incomplete' ||
    msg.includes('desktop_setup');
  const explicitUncertain = blocked ||
    input.resultUnknown === true ||
    input.resultPending === true ||
    status === 408 ||
    status === 409 ||
    status === 425 ||
    status === 429 ||
    status === 499 ||
    status >= 500 ||
    UNCERTAIN_LAUNCH_ERROR_RE.test(code) ||
    UNCERTAIN_LAUNCH_ERROR_RE.test(msg);
  if (desktopSetupIncomplete) {
    return { uncertain: explicitUncertain, desktopSetupIncomplete: true, definitive: false };
  }
  if (explicitUncertain) {
    return { uncertain: true, desktopSetupIncomplete: false, definitive: false };
  }
  const definitiveStatus = status === 400 || status === 401 || status === 403 || status === 404 || status === 422;
  const definitiveCode = (!!code && DEFINITIVE_LAUNCH_ERROR_CODES.has(code)) ||
    (!!msg && DEFINITIVE_LAUNCH_ERROR_CODES.has(msg));
  if (definitiveStatus || definitiveCode) {
    return { uncertain: false, desktopSetupIncomplete: false, definitive: true };
  }
  // Fail closed: unrecognized failure strings/statuses cannot authorize destructive discard.
  return { uncertain: true, desktopSetupIncomplete: false, definitive: false };
}

/** True only for a definitively failed launch that can be safely forgotten without hiding a live session (#34321). */
export function canDiscardFailedAgentLaunch(input: FailedLaunchDiscardInput): boolean {
  return input.hasFailure &&
    !input.creating &&
    !input.uncertain &&
    !input.desktopSetupIncomplete &&
    input.operationBlocked !== true &&
    input.definitive === true;
}

/** True when discarding a failed launch will remove unsent prompt text, staged attachments, or forwarded content. */
export function hasUnsentFailedLaunchContent(input: UnsentFailedLaunchContentInput): boolean {
  return (input.prompt || '').trim().length > 0 ||
    input.stagedAttachmentCount > 0 ||
    input.hasForwardedContent;
}
