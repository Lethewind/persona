import type { ReplySource } from '../core/ReplyModels';
import type { SupervisionActivity } from '../core/SupervisionActivity';
import type { TurnChangeSet } from '../core/WorkPresentation';
import type { NextStepProposal, ToolTurnProjection, TranscriptItem } from '../core/Domain';
import type { CollaborationCall } from '../core/CollaborationTranscript';
import type { DriverDescriptorWire } from '../core/DriverDescriptor';

// Decode untrusted JSON at the transport boundary. Unknown keys never become executable actions.
import type { BranchGroupMeta } from '../core/RewindEdit';
import type { ReplyTokenUsage } from '../core/ChatDiagnostics';
import type { EngineSwitchContext } from '../core/EngineSwitch';
import type { BotmuxMessage } from '../core/BotmuxPresentation';
import type { MachineDesktopInfo } from '../core/MachineDesktop';
import type { ScreenVideoAdvertiseInfo } from '../core/ScreenVideoProtocol';
import type { ApprovalDecisionLike } from '../core/ApprovalWait';
import type { HeldMessageStatusInput, UndeliveredBackgroundTask } from '../core/HeldMessagePresentation';

export class Wire {
  static readonly legacyStartedBy: string = 'started_by_jarvis';
  static payload(keys: string[], values: Object[]): Record<string, Object> {
    const result: Record<string, Object> = {}; keys.forEach((key: string, index: number) => result[key] = values[index]); return result;
  }
  static readonly maxBytes: number = 4 * 1024 * 1024;
  static parse(raw: string): Record<string, Object> {
    if (raw.length > Wire.maxBytes) throw new Error('response_too_large');
    if (!raw.trim()) return {};
    const value: Object = JSON.parse(raw) as Object;
    return Wire.record(value);
  }
  static record(value: Object | undefined | null): Record<string, Object> {
    if (value === undefined || value === null || typeof value !== 'object' || Array.isArray(value)) return {};
    return value as Record<string, Object>;
  }
  static object(value: Record<string, Object>, key: string): Record<string, Object> { return Wire.record(value[key]); }
  static has(value: Record<string, Object>, key: string): boolean { return Object.keys(value).includes(key); }
  static text(value: Record<string, Object>, key: string, fallback: string = ''): string {
    const result = value[key];
    return typeof result === 'string' ? result as string : fallback;
  }
  static number(value: Record<string, Object>, key: string, fallback: number = 0): number {
    const result = value[key];
    return typeof result === 'number' && Number.isFinite(result as number) ? result as number : fallback;
  }
  static identifier(value: Record<string, Object>, key: string): string {
    const result = value[key];
    if (typeof result === 'string') return result as string;
    return typeof result === 'number' && Number.isSafeInteger(result as number) && (result as number) > 0 ? String(result) : '';
  }
  static bool(value: Record<string, Object>, key: string, fallback: boolean = false): boolean {
    const result = value[key]; return typeof result === 'boolean' ? result as boolean : fallback;
  }
  static rows(value: Record<string, Object>, key: string): Record<string, Object>[] {
    const result = value[key];
    if (!Array.isArray(result)) return [];
    return (result as Object[]).map((item: Object) => Wire.record(item));
  }
  static strings(value: Record<string, Object>, key: string): string[] {
    const result = value[key];
    if (!Array.isArray(result)) return [];
    return (result as Object[]).filter((item: Object) => typeof item === 'string').map((item: Object) => item as string);
  }
}

// A per-agent entry is a complete set. Missing or malformed fields in that set use the protocol defaults.
export class ImageLimits {
  requestBytes: number = 32 * 1024 * 1024;
  imageBytes: number = 3750000;
  maxSide: number = 1600;
  perMessage: number = 20;

  private static field(values: Record<string, Object>, key: string, fallback: number): number {
    const n = Wire.number(values, key);
    return n >= 1 && n < 2147483647 ? Math.floor(n) : fallback;
  }

  static forAgent(published: Record<string, Object>, agent: string): ImageLimits {
    const agents = Wire.object(published, 'agents'), name = agent || 'claude';
    const entry = agents[name];
    const values = Wire.has(agents, name) && entry !== null && typeof entry === 'object' && !Array.isArray(entry)
      ? Wire.record(entry) : published;
    const limits = new ImageLimits();
    limits.requestBytes = ImageLimits.field(values, 'request_bytes', limits.requestBytes);
    limits.imageBytes = ImageLimits.field(values, 'image_bytes', limits.imageBytes);
    limits.maxSide = ImageLimits.field(values, 'max_side', limits.maxSide);
    limits.perMessage = ImageLimits.field(values, 'per_message', limits.perMessage);
    return limits;
  }
}

/** Keep the small directory fields needed by the home badge and its view out of serialized navigation rows. */
export class SessionBadgeFields {
  readonly snapshot: string;
  readonly hidden: boolean;
  readonly quietTodo: string;
  readonly childrenWaiting: boolean;
  readonly space: string;
  /** The manager's five-phase view (`Session.view`), when it sent one; read through models/AgentViews. */
  readonly view: Record<string, Object> | undefined;

  constructor(snapshot: string, data: Record<string, Object>) {
    this.snapshot = snapshot;
    this.hidden = Wire.bool(data, 'assistant') || Wire.bool(data, 'hidden_by_directory') ||
      Wire.bool(data, 'muted') || Wire.bool(data, 'quiet');
    this.quietTodo = Wire.text(Wire.object(data, 'todo'), 'id');
    this.childrenWaiting = Wire.number(Wire.object(data, 'children'), 'needs_you') > 0;
    this.space = Wire.text(data, 'space_name');
    const view = Wire.object(data, 'view');
    this.view = Wire.text(view, 'phase') && typeof view['rank'] === 'number' ? view : undefined;
  }
}

const sessionBadgeFields: WeakMap<ResourceRow, SessionBadgeFields> = new WeakMap();

class ParsedRowCache {
  readonly raw: string;
  readonly parsed: Record<string, Object>;
  constructor(raw: string, parsed: Record<string, Object>) {
    this.raw = raw;
    this.parsed = parsed;
  }
}

const parsedRowCache: WeakMap<ResourceRow, ParsedRowCache> = new WeakMap();

function cloneJsonValue(value: Object): Object {
  if (value === null || value === undefined || typeof value !== 'object') return value;
  if (Array.isArray(value)) {
    const items = value as Object[];
    const out: Object[] = new Array<Object>(items.length);
    for (let i = 0; i < items.length; i++) out[i] = cloneJsonValue(items[i]);
    return out;
  }
  return cloneJsonRecord(value as Record<string, Object>);
}

function cloneJsonRecord(source: Record<string, Object>): Record<string, Object> {
  const copy: Record<string, Object> = {};
  const keys = Object.keys(source);
  for (let i = 0; i < keys.length; i++) {
    const key = keys[i];
    const value = source[key];
    if (value === undefined) continue;
    copy[key] = cloneJsonValue(value);
  }
  return copy;
}

export class SessionLauncher {
  readonly name: string;
  readonly agent: string;
  readonly label: string;
  readonly promptOptional: boolean;
  readonly driver?: DriverDescriptorWire;
  constructor(name: string, agent: string, label: string, promptOptional: boolean, driver?: DriverDescriptorWire) {
    this.promptOptional = promptOptional;
    this.name = name;
    this.agent = agent;
    this.label = label;
    this.driver = driver;
  }
  static choices(records: Record<string, Object>[]): SessionLauncher[] {
    const found = new Set<string>(), choices: SessionLauncher[] = [];
    for (const record of records) {
      const name = Wire.text(record, 'name').trim();
      if (!name || found.has(name)) continue;
      found.add(name);
      const rawDriver = Wire.object(record, 'driver');
      const hasDriver = Object.keys(rawDriver).length > 0;
      const driver: DriverDescriptorWire | undefined = hasDriver ? (rawDriver as Object as DriverDescriptorWire) : undefined;
      const driverFamily = hasDriver ? Wire.text(rawDriver, 'family') : '';
      const driverDisplay = hasDriver ? Wire.text(rawDriver, 'display_name') : '';
      const driverBehaviors = hasDriver ? Wire.object(rawDriver, 'behaviors') : Wire.payload([], []);
      const explicitAgent = Wire.text(record, 'agent_type', Wire.text(record, 'agent'));
      const agent = explicitAgent || driverFamily ||
        (name === 'codex' || name === 'codex-app' ? 'codex' : 'claude');
      const family = driverDisplay ||
        (agent === 'claude' ? 'Claude Code' : agent === 'codex' ? 'Codex' : agent === 'agy' ? 'Antigravity' : agent === 'traex' ? 'TRAE CLI' : agent);
      const title = Wire.text(record, 'display_name') || name;
      const label = title.toLowerCase() === agent.toLowerCase() || title.toLowerCase() === family.toLowerCase() ? family : family + ' · ' + title;
      const promptOptional = Wire.bool(record, 'prompt_optional') ||
        Wire.bool(driverBehaviors, 'first_message_direct_start') ||
        (driverFamily !== 'codex' && agent !== 'codex');
      choices.push(new SessionLauncher(name, agent, label, promptOptional, driver));
    }
    return choices;
  }
}

export class SessionModelCatalog {
  readonly models: Record<string,Object>[];
  readonly locked: boolean;

  constructor(result: Record<string,Object>) {
    if (!Array.isArray(result['models'])) throw new Error('response_invalid');
    this.locked = !!Wire.text(result,'locked');
    const seen = new Set<string>();
    this.models = Wire.rows(result,'models').filter(model => {
      const id = Wire.text(model,'id');
      if (!id || seen.has(id)) return false;
      seen.add(id);
      return true;
    });
  }

  static validTypedId(id: string): boolean {
    return id.length <= 256 && /^~?[A-Za-z0-9][A-Za-z0-9._/:@\[\]-]*$/.test(id);
  }
}

export class ResourceRow {
  id: string = '';
  title: string = '';
  detail: string = '';
  kind: string = '';
  state: string = '';
  manager: string = '';
  group: string = '';
  machine: string = '';
  session: string = '';
  path: string = '';
  raw: string = '{}';
  constructor(id: string = '', title: string = '', kind: string = '') { this.id = id; this.title = title; this.kind = kind; }
  private cachedData(): Record<string, Object> {
    const cached = parsedRowCache.get(this);
    if (cached && cached.raw === this.raw) return cached.parsed;
    const parsed = Wire.parse(this.raw);
    parsedRowCache.set(this, new ParsedRowCache(this.raw, parsed));
    return parsed;
  }
  /** Zero-copy memoized view for read-only callers; automatically invalidated when `raw` changes. */
  readData(): Record<string, Object> { return this.cachedData(); }
  /** Memoized parse returning an isolated clone so in-place caller mutations cannot corrupt the cache. */
  data(): Record<string, Object> { return cloneJsonRecord(this.cachedData()); }
  // A per-manager roster may omit its own Hub or manager on each row.
  static ownedMachine(rows: ResourceRow[], id: string, group: string, manager: string): ResourceRow | undefined {
    return rows.find((row: ResourceRow) => row.id === id && row.kind === 'machine' &&
      (!row.group || row.group === group) && (!row.manager || row.manager === manager));
  }
  supportsScreen(): boolean {
    if (this.kind !== 'machine') return false;
    const data = this.cachedData();
    const online = Wire.bool(data, 'online');
    const pending = Wire.bool(data, 'pending') || Wire.bool(data, 'pending_confirm');
    const trust = Wire.text(data, 'trust');
    if (!online || pending || !['', 'confirmed', 'personal', 'work'].includes(trust)) return false;
    const os = Wire.text(data, 'os', Wire.text(Wire.object(data, 'system'), 'os')).toLowerCase();
    if (['', 'mac', 'macos', 'darwin'].includes(os)) return true;
    if (os === 'linux') {
      const desktop = this.desktopInfo();
      return desktop.vnc && desktop.signsIn;
    }
    return false;
  }
  isLinuxDesktop(): boolean {
    if (this.kind !== 'machine') return false;
    const data = this.cachedData();
    return Wire.text(data, 'os', Wire.text(Wire.object(data, 'system'), 'os')).toLowerCase() === 'linux';
  }
  desktopInfo(): MachineDesktopInfo {
    const rec = Wire.object(this.cachedData(), 'desktop');
    const present = Object.keys(rec).length > 0;
    const vnc = Wire.bool(rec, 'vnc');
    const rawPort = Math.floor(Wire.number(rec, 'port', 0));
    const vncPort = Number.isInteger(rawPort) && rawPort >= 1 && rawPort <= 65535 ? rawPort : 5900;
    const securityTypes: number[] = [];
    if (Array.isArray(rec['security_types'])) {
      for (const item of rec['security_types'] as Object[]) {
        if (typeof item === 'number' && Number.isInteger(item)) securityTypes.push(item);
      }
    }
    const signsIn = securityTypes.length === 0 || securityTypes.some((t: number) => [1, 2, 19, 30].includes(t));
    return {
      present,
      vnc,
      port: rawPort,
      vncPort,
      version: Wire.text(rec, 'version'),
      security_types: securityTypes,
      checked: Wire.text(rec, 'checked'),
      signsIn
    };
  }
  screenVideoInfo(): ScreenVideoAdvertiseInfo {
    const computer = Wire.object(this.cachedData(), 'computer');
    const sv = Wire.object(computer, 'screen_video');
    const rawCodecs = Wire.strings(sv, 'codecs').map((c: string) => c.toLowerCase());
    return {
      version: Math.max(0, Math.floor(Wire.number(sv, 'version', 0))),
      codecs: rawCodecs.length > 0 ? rawCodecs : ['hevc', 'h264'],
      permission: Wire.text(sv, 'permission'),
      asked: Wire.bool(sv, 'asked', false),
      x264: Wire.text(sv, 'x264')
    };
  }
  badgeFields(): SessionBadgeFields {
    const known = sessionBadgeFields.get(this);
    if (known && known.snapshot === this.raw) return known;
    const fields = new SessionBadgeFields(this.raw, this.cachedData());
    sessionBadgeFields.set(this, fields);
    return fields;
  }
  copy(group: string = this.group, state: string = this.state): ResourceRow {
    const row = new ResourceRow(this.id, this.title, this.kind);
    row.group = group; row.state = state; row.manager = this.manager; row.machine = this.machine;
    row.session = this.session; row.path = this.path; row.detail = this.detail; row.raw = this.raw;
    return row;
  }
  matches(other: ResourceRow, group: string = other.group, state: string = other.state): boolean {
    return this.group === group && this.state === state && this.id === other.id && this.kind === other.kind &&
      this.manager === other.manager && this.machine === other.machine && this.session === other.session &&
      this.title === other.title && this.detail === other.detail && this.path === other.path && this.raw === other.raw;
  }
  static reconcile(previous: ResourceRow[], next: ResourceRow[]): ResourceRow[] {
    if (previous === next) return previous;
    let unchanged = previous.length === next.length;
    const rows = next.map((row: ResourceRow, i: number): ResourceRow => {
      const old = previous[i];
      if (old && (old === row || old.matches(row))) return old;
      unchanged = false;
      return row;
    });
    return unchanged ? previous : rows;
  }

  static from(data: Record<string, Object>, kind: string): ResourceRow {
    const row = new ResourceRow(Wire.text(data, 'id', Wire.text(data, 'session_id')),
      Wire.text(data, 'title', Wire.text(data, 'name', Wire.text(data, 'subject', Wire.text(data, 'label')))), kind);
    row.detail = Wire.text(data, 'summary', Wire.text(data, 'notes', Wire.text(data, 'preview', Wire.text(data, 'description', Wire.text(data, 'one_line', Wire.text(data, 'content', Wire.text(data, 'text', Wire.text(data, 'body'))))))));
    row.state = Wire.text(data, 'state', Wire.text(data, 'status'));
    row.manager = Wire.text(data, 'manager', Wire.text(data, 'manager_id'));
    row.machine = Wire.text(data, 'machine_id', Wire.text(data, 'machine'));
    row.session = Wire.text(data, 'session_id', kind === 'session' ? row.id : '');
    row.path = Wire.text(data, 'cwd', Wire.text(data, 'path'));
    row.raw = JSON.stringify(data);
    const snapshot = cloneJsonRecord(data);
    parsedRowCache.set(row, new ParsedRowCache(row.raw, snapshot));
    if (kind === 'session') sessionBadgeFields.set(row, new SessionBadgeFields(row.raw, snapshot));
    return row;
  }
  isInstallingManager(): boolean {
    const data = this.cachedData();
    return !!Wire.text(data, 'installing') || Wire.bool(data, 'installing');
  }
  isDone(): boolean { const data = this.cachedData(); return !!Wire.text(data, 'done_at') || Wire.bool(data, 'done'); }
  key(): string { return JSON.stringify(this.group ? [this.group, this.kind, this.manager, this.machine, this.id] : [this.kind, this.manager, this.machine, this.id]); }
}

export class HeldAgentMessage implements HeldMessageStatusInput {
  id: string = '';
  text: string = '';
  computer: string = '';
  line: string = '';
  state: string = '';
  queued: boolean = false;
  images: number = 0;
  at: string = '';
  deleteOnly: boolean = false;
  blocker: string = '';
  backgroundTasks: UndeliveredBackgroundTask[] = [];
  backgroundTasksCount: number = 0;

  static from(data: Record<string, Object>): HeldAgentMessage | undefined {
    const id = Wire.text(data, 'id'), computer = Wire.text(data, 'computer'), state = Wire.text(data, 'state');
    if (!id || (state !== 'waiting' && state !== 'failed')) return undefined;
    const held = new HeldAgentMessage();
    held.id = id; held.computer = computer; held.state = state;
    held.queued = Wire.bool(data, 'queued') && state !== 'failed';
    held.text = Wire.text(data, 'text'); held.line = Wire.text(data, 'error'); held.images = Wire.number(data, 'images');
    held.at = Wire.text(data, 'at'); held.deleteOnly = Wire.bool(data, 'delete_only');
    const blocker = state === 'failed' ? '' : Wire.text(data, 'blocker');
    if (blocker === 'background_tasks') {
      held.blocker = blocker;
      const tasks: UndeliveredBackgroundTask[] = [];
      const rawTasks = data['background_tasks'];
      if (Array.isArray(rawTasks)) {
        for (const entry of rawTasks as Object[]) {
          const rec = Wire.record(entry);
          const desc = Wire.text(rec, 'description') || Wire.text(rec, 'command') || Wire.text(rec, 'title');
          if (!desc) continue;
          const startedRaw = rec['started_at'];
          let startedAtMs: number | null = null;
          if (typeof startedRaw === 'number' && Number.isFinite(startedRaw) && startedRaw > 0) {
            startedAtMs = startedRaw > 1e12 ? startedRaw : startedRaw * 1000;
          } else if (typeof startedRaw === 'string' && startedRaw.trim()) {
            const parsed = Date.parse(startedRaw.trim());
            if (Number.isFinite(parsed) && parsed > 0) startedAtMs = parsed;
          }
          tasks.push({ description: desc, startedAtMs });
        }
      }
      held.backgroundTasks = tasks;
      const rawCount = Wire.number(data, 'background_tasks_count', 0);
      held.backgroundTasksCount = Math.max(rawCount > 0 ? Math.floor(rawCount) : 0, tasks.length);
    }
    return held;
  }
}

export interface ConversationRecapItem {
  id: string;
  text: string;
  at: number;
}

export class ChatMessage {
  collaboration?: CollaborationCall;
  supervisionActivity?: SupervisionActivity;
  turnChanges?: TurnChangeSet;
  botmux?: BotmuxMessage;
  id: string = '';
  role: string = 'assistant';
  recaps: ConversationRecapItem[] = [];
  terminalRecap: boolean = false;
  at: number = 0;
  text: string = '';
  liveSummary: string = '';
  providerRetry: boolean = false;
  narration: boolean = false;
  work?: ToolTurnProjection;
  toolCount: number = 0;
  thoughtCount: number = 0;
  nextStep?: NextStepProposal;
  event?: TranscriptItem;
  queued: boolean = false;
  turnDuration: string = '';
  turnMilliseconds?: number;
  processIds?: string[];
  leadIds?: string[];
  partialProcess: boolean = false;
  imageId: string = '';
  imageIds: string[] = [];
  sourceMachine: string = '';
  imageVersion: string = '';
  imageMeta: Record<string, Record<string, string>> = {};
  itemId: string = '';
  textLang: string = '';
  userTextClipped: boolean = false;
  taskBrief: boolean = false;
  sourceFingerprint: string = '';
  ownerTarget: string = '';
  imagePaths: string[] = [];
  filePaths: string[] = [];
  running: boolean = false;
  failed: boolean = false;
  deliveryState: string = '';
  held: HeldAgentMessage | undefined;
  localOperation: string = '';
  localImageCount: number = 0;
  source: string = '';
  branchGroup: BranchGroupMeta | undefined = undefined;
  beforeCompact: boolean = false;
  retiredSegment: boolean = false;
  historical: boolean = false;
  unread: boolean = false;
  replyUsage: ReplyTokenUsage | null = null;
  engineSwitch?: EngineSwitchContext;
  replySource?: ReplySource;
  replyModel: string = '';
  replySeq: number = 0;
  raw: string = '{}';
  constructor(id: string = '', role: string = 'assistant', text: string = '') { this.id = id; this.role = role; this.text = text; }

  /** Shallow copy with `turnChanges` omitted when the Hub toggle hides the Changed Files card. */
  withoutTurnChanges(): ChatMessage {
    const copy = new ChatMessage(this.id, this.role, this.text);
    copy.collaboration = this.collaboration;
    copy.supervisionActivity = this.supervisionActivity;
    copy.botmux = this.botmux;
    copy.recaps = this.recaps;
    copy.terminalRecap = this.terminalRecap;
    copy.at = this.at;
    copy.liveSummary = this.liveSummary;
    copy.providerRetry = this.providerRetry;
    copy.narration = this.narration;
    copy.work = this.work;
    copy.toolCount = this.toolCount;
    copy.thoughtCount = this.thoughtCount;
    copy.nextStep = this.nextStep;
    copy.event = this.event;
    copy.queued = this.queued;
    copy.turnDuration = this.turnDuration;
    copy.turnMilliseconds = this.turnMilliseconds;
    copy.processIds = this.processIds;
    copy.leadIds = this.leadIds;
    copy.partialProcess = this.partialProcess;
    copy.imageId = this.imageId;
    copy.imageIds = this.imageIds;
    copy.sourceMachine = this.sourceMachine;
    copy.imageVersion = this.imageVersion;
    copy.imageMeta = this.imageMeta;
    copy.itemId = this.itemId;
    copy.textLang = this.textLang;
    copy.userTextClipped = this.userTextClipped;
    copy.taskBrief = this.taskBrief;
    copy.sourceFingerprint = this.sourceFingerprint;
    copy.ownerTarget = this.ownerTarget;
    copy.imagePaths = this.imagePaths;
    copy.filePaths = this.filePaths;
    copy.running = this.running;
    copy.failed = this.failed;
    copy.deliveryState = this.deliveryState;
    copy.held = this.held;
    copy.localOperation = this.localOperation;
    copy.localImageCount = this.localImageCount;
    copy.source = this.source;
    copy.branchGroup = this.branchGroup;
    copy.beforeCompact = this.beforeCompact;
    copy.retiredSegment = this.retiredSegment;
    copy.historical = this.historical;
    copy.unread = this.unread;
    copy.replyUsage = this.replyUsage;
    copy.engineSwitch = this.engineSwitch;
    copy.replySource = this.replySource;
    copy.replyModel = this.replyModel;
    copy.replySeq = this.replySeq;
    copy.raw = this.raw;
    return copy;
  }
}

@ObservedV2
export class Decision implements ApprovalDecisionLike {
  @Trace id: string = '';
  @Trace machine: string = '';
  @Trace session: string = '';
  kind: string = '';
  prompt: string = '';
  options: string[] = [];
  fields: DecisionField[] = [];
  @Trace status: string = 'open';
  @Trace revision: string = '';
  @Trace raw: string = '{}';
  @Trace contextView: Record<string, Object> | undefined = undefined;
  @Trace resolution: Record<string, Object> | undefined = undefined;
}
export class DecisionField {
  key: string = '';
  title: string = '';
  kind: string = 'text';
  required: boolean = false;
  choices: string[] = [];
}

export class HubProfile {
  debugMock: boolean = false;
  id: string = '';
  name: string = '';
  baseUrl: string = '';
  addresses: string[] = [];
  manualAddressOrder: boolean = false;
  viaAddresses: string[] = [];
  hubId: string = '';
  pin: string = '';
  manager: string = '';
  constructor(id: string = '', name: string = '', baseUrl: string = '') { this.id = id; this.name = name; this.baseUrl = baseUrl; }
}
