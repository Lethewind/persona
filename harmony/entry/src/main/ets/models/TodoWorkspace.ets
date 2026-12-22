import type { TaskStartRecovery } from './TaskStartRecovery';
import { ClientModel } from './ClientModel';
import { HubRepository, segment } from './HubRepository';
import { taskAckRow, domainDetailRow, domainListRows, taskRowToWide } from './TaskRouteCompat';
import { HttpFailure } from '../platform/HubTransport';
import { todoDetailPatchAccepted } from './PhoneTodoDetailEditor';
import { ResourceRow, Wire } from './Wire';
import type { TodoID } from './IDsWire';
import { TODO_HUB_CHOICES, TODO_HUB_SECTIONS, TodoHubCounts, TodoHubRow, todoHubChoiceIncludes, todoHubLabel } from './TodoHubView';
import { TODO_LIST_SECTIONS, type TodoListSection } from './TodoViewWire';
import { TODO_BOARD_DUE_KEYS, type TodoBoardDue, type TodoBoardDueGroup, type TodoBoardProjection } from './TodoBoardWire';
import {
  calendarDisplayTime,
  calendarSlotInstant,
  formatStoredCivilDay,
  matchesPersonalTodoSearch,
  normalizeRememberedTodoFilter,
  PERSONAL_TODOS_CALENDAR_DAY_STORAGE_KEY,
  PERSONAL_TODOS_DUE_KEYS,
  PERSONAL_TODOS_FILTER_STORAGE_KEY,
  projectDueBuckets,
  projectFallbackDueBuckets,
  projectPersonalDueSections,
  resolveRememberedCalendarAnchor,
  type DueBucketGroupInput,
  type DueBucketItemMeta,
  type DueBucketProjectionOutcome,
  type PersonalDueSectionResult
} from '../core/TodoDueBuckets';
import { todoCalendarYearRange } from '../core/TodoCalendarMath';
import { localCalendarDayKey } from '../core/TimeRule';
import {
  buildPersonalTodoCalendarRequest,
  buildPersonalTodoDelegateRequest,
  buildPersonalTodoItemRequest,
  buildPersonalTodoItemsRequest,
  buildPersonalTodoRestoreRequest,
  buildPersonalTodoSomedayRequest,
  parsePersonalTodoCalendar,
  parsePersonalTodoDelegation,
  parsePersonalTodoItemResponse,
  parsePersonalTodoPage,
  resolvePersonalTodosSource
} from '../core/PersonalTodos';
import type {
  PersonalTodoCalendarEntry,
  PersonalTodoDelegation,
  PersonalTodoItem,
  PersonalTodoRequest,
  PersonalTodosSource
} from '../core/PersonalTodos';
import { type TodoWait, type TodoWaitContact, type TodoWaitPRBlocker, parseTodoWaitKind, parseTodoWaitPRBlocker } from './TodoWaitWire';
import type { TodoPhonePlacement } from './TodoPhoneSections';
import { TODO_PHONE_SECTIONS, TodoPhoneRowContext, TodoPhoneSections, isTodoCancelled, phoneTodoSeenCanFile, phoneTodoTitle } from './TodoPhoneSections';
import type {
  KanbanBoardMode,
  KanbanBoardQuery,
  KanbanMoveRecord
} from '../core/TodoKanban';
import {
  isWorkTodoRecord,
  normalizeTodoScope,
  preserveTodoClassificationOnWrite,
  todoMatchesScope
} from '../core/TodoScopeFilter';
import type { TodoScopeChoice, TodoScopeClassifiable } from '../core/TodoScopeFilter';
import type { AutoReviewSummary, SecondOpinionDecisionOption } from '../core/CrossModelReview';
import type {
  ExternalEntityDisplayInfo,
  ExternalEntityLike
} from '../core/InboxSuggestionErrors';
import type { CoreTasksSplitTab, TasksKernelManagerEntry } from '../core/TasksKernel';
import {
  parseActiveTodoBlockers,
  parsePrerequisiteEntries,
  type PrerequisiteTodoInput,
  type TodoPrerequisiteBlocker,
  type TodoPrerequisiteEntry
} from '../core/HandoffPrerequisites';

export function taskManagerEntries(client: ClientModel): TasksKernelManagerEntry[] {
  return client.managers.map((row: ResourceRow): TasksKernelManagerEntry => {
    const data = row.data();
    return {
      id: row.id,
      online: Wire.bool(data, 'online', row.state === 'online'),
      tasks_contracts_v1: Wire.bool(data, 'tasks_contracts_v1'),
      tasks_write_routes_v1: Wire.bool(data, 'tasks_write_routes_v1'),
      tasks_search_v1: Wire.bool(data, 'tasks_search_v1'),
      module_features: Wire.has(data, 'module_features') ? Wire.strings(data, 'module_features') : undefined
    };
  });
}

export function todoWorkspaceSource(client: ClientModel, manager: string = ''): PersonalTodosSource {
  return resolvePersonalTodosSource({
    features: client.features,
    defaultManager: client.rosterDefaultId,
    targetManager: manager || client.profile.manager || client.rosterDefaultId,
    roster: taskManagerEntries(client)
  });
}

function localEntityIconKey(kind: string, provider: string): 'mail' | 'merge' | 'pull_request' | 'issue' | 'chat' | 'doc' | 'repo' | 'link' {
  const p = provider.trim().toLowerCase();
  if (p === 'mail' || p === 'email') return 'mail';
  const k = kind.trim().toLowerCase();
  if (k === 'merge_request' || k === 'mr' || (p === 'gitlab' && (k === 'pull_request' || k === 'pr'))) return 'merge';
  if (k === 'pull_request' || k === 'pr') return 'pull_request';
  if (k === 'issue') return 'issue';
  if (k === 'mail' || k === 'email' || k === 'mailbox' || k === 'mail_thread') return 'mail';
  if (k === 'chat' || k === 'group' || k === 'topic' || k === 'thread' || k === 'lark_chat' || k === 'lark_thread') return 'chat';
  if (k === 'doc' || k === 'document' || k === 'lark_doc') return 'doc';
  if (k === 'repository' || k === 'repo') return 'repo';
  return 'link';
}

function parseLocalExternalEntities(rawList: Object | undefined): ExternalEntityLike[] {
  if (!Array.isArray(rawList)) return [];
  const out: ExternalEntityLike[] = [];
  for (const raw of rawList as Object[]) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue;
    const obj = raw as Record<string, Object>;
    const refObj = Wire.object(obj, 'ref');
    const extRef = Object.keys(refObj).length > 0 ? refObj : Wire.object(obj, 'external_ref');
    const ref = Object.keys(extRef).length > 0 ? extRef : obj;
    const container = Wire.object(ref, 'container');
    const item = Wire.object(ref, 'item');
    const meta = Wire.object(obj, 'meta');
    const kind = Wire.text(obj, 'kind') || Wire.text(item, 'kind') || Wire.text(container, 'kind');
    const provider = Wire.text(ref, 'provider') || Wire.text(obj, 'provider');
    if (!kind && !provider) continue;
    out.push({
      kind: kind || 'entity',
      provider,
      name: Wire.text(obj, 'name') || Wire.text(obj, 'title') || undefined,
      label: Wire.text(obj, 'label') || undefined,
      detail: Wire.text(obj, 'detail') || Wire.text(meta, 'detail') || undefined,
      channel: Wire.text(ref, 'channel') || undefined,
      containerKind: Wire.text(container, 'kind') || undefined,
      containerId: Wire.text(container, 'id') || undefined,
      itemKind: Wire.text(item, 'kind') || undefined,
      itemId: Wire.text(item, 'id') || undefined,
      defaultBind: obj['default_bind'] === true,
      deliveryRoute: Wire.text(obj, 'delivery_route') || undefined
    });
  }
  return out;
}

function formatLocalExternalEntityDisplay(entity: ExternalEntityLike): ExternalEntityDisplayInfo {
  const rawName = (entity.name || '').trim();
  const rawLabel = (entity.label || '').trim();
  const rawDetail = (entity.detail || '').trim();
  const p = entity.provider.trim().toLowerCase();
  const lblLower = rawLabel.toLowerCase();
  const genericLabel = !lblLower || lblLower === p ||
    ((p === 'lark' || p === 'feishu') && (lblLower === 'lark' || lblLower === 'feishu')) ||
    ((p === 'mail' || p === 'email') && (lblLower === 'mail' || lblLower === 'email'));
  const readableLabel = !genericLabel ? rawLabel : '';
  const channelDetail = [entity.channel, entity.containerId].filter((part?: string) => !!(part && part.trim())).join(' · ');
  const name = rawName || readableLabel || rawLabel || rawDetail || (entity.itemId || '').trim() || (entity.containerId || '').trim() || entity.kind.trim() || entity.provider;
  const label = rawLabel && rawLabel !== name ? rawLabel : undefined;
  const k = entity.kind.trim().toLowerCase();
  const isMailThread = (p === 'mail' || p === 'email') && (k === 'thread' || k === 'mail_thread');
  const candidateDetail = rawDetail || (isMailThread ? channelDetail : '');
  const detail = candidateDetail && candidateDetail !== name ? candidateDetail : undefined;
  return {
    name,
    label,
    detail,
    iconKey: localEntityIconKey(entity.kind, entity.provider),
    isMailThread,
    groupingHintKey: isMailThread ? 'inbox_mail_thread_grouping_hint' : undefined
  };
}

export interface TodoDirectionNode {
  readonly id: string;
  readonly name: string;
  readonly secretary: boolean;
}

const VALID_CALENDAR_MONTH_STYLES: string[] = ['stacked', 'compact', 'list'];

const TODO_STATES: string[] = ['needs_you', 'checking', 'working', 'followup', 'not_started', 'done'];
const TODO_STATUS_ORDER: string[] = ['needs_you', 'checking', 'working', 'followup', 'not_started', 'done'];

interface TodoSeenChange { id:string; manager:string; stamp:string; otherOpen:boolean; }

interface TodoOwnerSnapshot extends TodoDetachedOwner {
  revision: number;
  todoId: string;
  todoManagerId: string;
}

interface LegacyTodoWorkspaceRequest {
  path: string;
  method: string;
  body?: Record<string, Object>;
}

type TodoWorkspaceRequest = LegacyTodoWorkspaceRequest | PersonalTodoRequest;

function itemWrite(owner: TodoDetachedOwner, method: 'POST' | 'PATCH' | 'DELETE', id: string = '',
  body?: Record<string, Object>): TodoWorkspaceRequest {
  if (owner.source === 'personal_todos') {
    return method === 'POST' ? buildPersonalTodoItemsRequest(owner.managerId, method, body)
      : buildPersonalTodoItemRequest(owner.managerId, id, method, body);
  }
  if (owner.source === 'core_tasks') {
    // H1 (#34745): Core tasks address the canonical /tasks domain. Create posts to the
    // collection (the source is already classified Core task); edit/complete/delete address the
    // item. The repository's strict pre-handler fallback retries the wide /todos twin once on an
    // N-1 Hub. Write acknowledgement is validated against the tasks_write_ack_v2 receipt (see
    // itemWriteData / validateCoreTaskAck).
    return {
      path: '/api/v1/tasks' + (id ? '/' + pathPart(id) : '') + managerQuery(owner.managerId),
      method, body
    };
  }
  // legacy source: the manager/hub does not advertise the Core contract, so the wide /todos
  // prefix remains the direct primary path (no /tasks probe on an old Hub).
  return { path: '/api/v1/todos' + (id ? '/' + pathPart(id) : '') + managerQuery(owner.managerId), method, body };
}

export class TodoWorkspaceAgent {
  machineId: string = '';
  sessionId: string = '';
  title: string = '';
  cwd: string = '';
  agent: string = '';
  startError: string = '';
  linkedAt: string = '';
  releasedAt: string = '';
  dismissedAt: string = '';
  source: string = '';
  via: string = '';
  raw: string = '{}';

  constructor(data: Record<string, Object> = {}) {
    this.machineId = Wire.text(data, 'machine_id');
    this.sessionId = Wire.text(data, 'session_id');
    this.title = Wire.text(data, 'title');
    this.cwd = Wire.text(data, 'cwd');
    this.agent = Wire.text(data, 'agent');
    this.startError = Wire.text(data, 'start_error');
    this.linkedAt = Wire.text(data, 'linked_at');
    this.releasedAt = Wire.text(data, 'released_at');
    this.dismissedAt = Wire.text(data, 'dismissed_at');
    this.source = Wire.text(data, 'source');
    this.via = Wire.text(data, 'via');
    this.raw = JSON.stringify(data);
  }

  isActive(): boolean { return !this.releasedAt && !this.dismissedAt; }
}

export class TodoWorkspaceSpace {
  machineId: string = '';
  space: string = '';
  linkedAt: string = '';

  constructor(data: Record<string, Object> = {}) {
    this.machineId = Wire.text(data, 'machine_id');
    this.space = Wire.text(data, 'space');
    this.linkedAt = Wire.text(data, 'linked_at');
  }
}

export function todoDayKey(date:Date):string {
  return String(date.getFullYear())+'-'+String(date.getMonth()+1).padStart(2,'0')+'-'+String(date.getDate()).padStart(2,'0');
}

function dayFromKey(key:string):number {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(key)) return Number.NaN;
  const d=new Date(key+'T00:00:00');
  return todoDayKey(d)===key ? d.getTime() : Number.NaN;
}

export interface TodoCalendarDue { at:string; day:string; clear?:boolean; }
export interface TodoCalendarDrop { day:number; minute:number; }
export interface TodoCalendarBand { left:number; top:number; width:number; height:number; days:number[]; hour:number; }

/** Timed rows snap to the nearest quarter. The all-day row clears the time. Month cells keep it. */
export function todoCalendarDrop(bands:TodoCalendarBand[],x:number,y:number):TodoCalendarDrop|undefined {
  const band=bands.find((b:TodoCalendarBand)=>x>=b.left && x<b.left+b.width && y>=b.top && y<b.top+b.height);
  if (!band || !band.days.length) return undefined;
  const col=Math.min(band.days.length-1,Math.floor((x-band.left)*band.days.length/band.width));
  const minute=band.hour<0 ? band.hour : Math.max(0,Math.min(1425,15*Math.round((band.hour*60+60*(y-band.top)/band.height)/15)));
  return {day:band.days[col],minute:minute};
}

export function todoDropDue(item:TodoWorkspaceItem,target:TodoCalendarDrop,zone:string = ''):TodoCalendarDue {
  const date=new Date(target.day);
  if (target.minute===-1 || target.minute===-2 && !item.dueAt) return {at:'',day:todoDayKey(date)};
  if (target.minute===-2) {
    const previous=new Date(item.due);
    return {at:calendarSlotInstant(target.day,previous.getHours()*60+previous.getMinutes(),previous.getSeconds(),zone),day:''};
  }
  return {at:calendarSlotInstant(target.day,target.minute,0,zone),day:''};
}

function sameTodoDue(a:TodoCalendarDue,b:TodoCalendarDue):boolean {
  const aEmpty = !a.at && !a.day;
  const bEmpty = !b.at && !b.day;
  if (a.clear || b.clear) return aEmpty && bEmpty;
  return a.day===b.day && (a.at===b.at || !!a.at && !!b.at && Date.parse(a.at)===Date.parse(b.at));
}

export const TODO_CALENDAR_MODES: string[] = ['day', 'week', 'month', 'year'];

export function todoCalendarDays(mode:string, anchor:number, weekStart:number):number[] {
  const first=new Date(anchor);
  first.setHours(0,0,0,0);
  if (mode==='day') return [first.getTime()];
  if (mode==='year') {
    const year=first.getFullYear(), months:number[]=[];
    for (let m=0;m<12;m++) months.push(new Date(year,m,1,0,0,0,0).getTime());
    return months;
  }
  if (mode==='month') first.setDate(1);
  const month=first.getMonth();
  first.setDate(first.getDate()-(first.getDay()-weekStart+7)%7);
  const days:number[]=[];
  do {
    for (let i=0;i<7;i++) { days.push(first.getTime()); first.setDate(first.getDate()+1); }
  } while (mode==='month' && first.getMonth()===month);
  return days;
}

function personalCalendarRequest(manager: string, mode: string, anchor: number, weekStart: number): PersonalTodoRequest {
  if (mode === 'year') {
    const years = todoCalendarYearRange(anchor);
    return buildPersonalTodoCalendarRequest(manager, todoDayKey(new Date(years[0], 0, 1)),
      todoDayKey(new Date(years[years.length - 1] + 1, 0, 1)), true);
  }
  const days = todoCalendarDays(mode, anchor, weekStart);
  const end = new Date(days[days.length - 1]);
  end.setDate(end.getDate() + 1);
  return buildPersonalTodoCalendarRequest(manager, todoDayKey(new Date(days[0])), todoDayKey(end), true);
}

function personalTodoData(item: PersonalTodoItem): Record<string, Object> {
  return item as Object as Record<string, Object>;
}

function personalCalendarRow(entry: PersonalTodoCalendarEntry, manager: string, zone: string): TodoWorkspaceItem {
  const row = new TodoWorkspaceItem(Wire.payload(['id', 'title', 'due_at', 'due_date', 'schedule_only'],
    [entry.id, entry.title, entry.due_at || '', entry.all_day ? entry.day : '', entry.schedule_only === true]), manager);
  row.calendarDone = entry.done;
  row.due = calendarDisplayTime(entry.day, row.dueAt, zone);
  return row;
}

interface ParsedTodoWait {
  wait: TodoWait;
  unknownKind: string;
}

function optionalAutoReviewInt(obj: Record<string, Object>, key: string): number | undefined {
  const value = obj[key];
  return typeof value === 'number' && Number.isFinite(value as number) ? Math.trunc(value as number) : undefined;
}

function parseTodoAutoReview(raw: Record<string, Object>): AutoReviewSummary | undefined {
  if (!Object.keys(raw).length) return undefined;
  const id = Wire.text(raw, 'id').trim();
  const state = Wire.text(raw, 'state').trim();
  const outcome = Wire.text(raw, 'outcome').trim() || undefined;
  const findingsRaw = Wire.text(raw, 'findings');
  const findings = findingsRaw.length > 0 ? findingsRaw : undefined;
  const errorRaw = Wire.text(raw, 'error');
  const error = errorRaw.length > 0 ? errorRaw : undefined;
  if (!id && !state && !outcome && !findings && !error) return undefined;
  const dedupRaw = raw['dedup_joined'];
  return {
    id,
    state,
    count: optionalAutoReviewInt(raw, 'count'),
    blocking: optionalAutoReviewInt(raw, 'blocking'),
    findings,
    started_at: Wire.text(raw, 'started_at').trim() || undefined,
    deadline_at: Wire.text(raw, 'deadline_at').trim() || undefined,
    ended_at: Wire.text(raw, 'ended_at').trim() || undefined,
    launcher: Wire.text(raw, 'launcher').trim() || undefined,
    model: Wire.text(raw, 'model').trim() || undefined,
    effort: Wire.text(raw, 'effort').trim() || undefined,
    outcome,
    rework_round: optionalAutoReviewInt(raw, 'rework_round'),
    turns: optionalAutoReviewInt(raw, 'turns'),
    tool_calls: optionalAutoReviewInt(raw, 'tool_calls'),
    dedup_joined: typeof dedupRaw === 'boolean' ? (dedupRaw as boolean) : undefined,
    error
  };
}

function parseTodoWait(raw: Record<string, Object>): ParsedTodoWait | undefined {
  const kindRaw = Wire.text(raw, 'kind').trim();
  if (!kindRaw) return undefined;
  const parsedKind = parseTodoWaitKind(kindRaw);
  const knownKind = typeof parsedKind === 'string' ? parsedKind : 'parked';
  const unknownKind = typeof parsedKind === 'string' ? '' : kindRaw;

  const blockersRaw = raw['pr_blockers'];
  const blockers: TodoWaitPRBlocker[] = [];
  if (Array.isArray(blockersRaw)) {
    for (const item of blockersRaw as Object[]) {
      if (typeof item !== 'string') continue;
      const parsedBlocker = parseTodoWaitPRBlocker(item as string);
      if (typeof parsedBlocker === 'string') blockers.push(parsedBlocker);
    }
  }

  let contact: TodoWaitContact | undefined = undefined;
  const contactObj = Wire.object(raw, 'contact');
  const channel = Wire.text(contactObj, 'channel').trim();
  if (channel) {
    contact = {
      channel: channel,
      sender: Wire.text(contactObj, 'sender') || undefined,
      sent_at: Wire.text(contactObj, 'sent_at') || undefined,
      url: Wire.text(contactObj, 'url') || undefined,
      request: Wire.text(contactObj, 'request') || undefined
    };
  }

  const wait: TodoWait = {
    kind: knownKind,
    waiting_on: Wire.text(raw, 'waiting_on') || undefined,
    reason: Wire.text(raw, 'reason') || undefined,
    wake_condition: Wire.text(raw, 'wake_condition') || undefined,
    wake_at: Wire.text(raw, 'wake_at') || undefined,
    until: Wire.text(raw, 'until') || undefined,
    since: Wire.text(raw, 'since') || undefined,
    url: Wire.text(raw, 'url') || undefined,
    handoff_todo_id: Wire.text(raw, 'handoff_todo_id') || undefined,
    contact: contact,
    pr_blockers: blockers.length ? blockers : undefined,
    step: Wire.text(raw, 'step') || undefined
  };
  return { wait: wait, unknownKind: unknownKind };
}

export class TodoWorkspaceItem implements PrerequisiteTodoInput {
  id: string = '';
  title: string = '';
  notes: string = '';
  manager: string = '';
  origin: string = '';
  planId: string = '';
  doneAt: string = '';
  cancelledAt: string = '';
  after: string[] = [];
  prerequisiteBlockers: string[] = [];
  hasPrerequisiteBlockers: boolean = false;
  prerequisites: TodoPrerequisiteEntry[] = [];
  activeBlockers: TodoPrerequisiteBlocker[] = [];
  dueAt: string = '';
  dueDate: string = '';
  due: number = Number.NaN;
  dueBy: number = Number.NaN;
  createdAt: string = '';
  updatedAt: string = '';
  reopenedAt: string = '';
  doneBy: string = '';
  doneReason: string = '';
  startError: string = '';
  project: string = '';
  priority: string = '';
  partOf: string = '';
  directionId: string = '';
  effectiveDirectionId: string = '';
  effectiveDirectionName: string = '';
  childSummaryWorking: number = 0;
  hubView: TodoHubRow | undefined;
  wait: TodoWait | undefined;
  waitUnknownKind: string = '';
  stage: string = '';
  stageKind: string = '';
  prUrl: string = '';
  kind: string = '';
  itemType: string = '';
  audience: string = '';
  sessionId: string = '';
  worker: string = '';
  agentField: string = '';
  hasBrief: boolean = false;
  hasSupervision: boolean = false;
  hasExternalRun: boolean = false;
  autoReviewRunning: boolean = false;
  autoReview: AutoReviewSummary | undefined = undefined;
  agents: TodoWorkspaceAgent[] = [];
  spaces: TodoWorkspaceSpace[] = [];
  ask: Record<string, Object> = {};
  supervision: Record<string, Object> = {};
  delivery: Record<string, Object> = {};
  check: Record<string, Object> = {};
  thread: Record<string, Object> = {};
  source: Record<string, Object> = {};
  brief: Record<string, Object> = {};
  lineage: Record<string, Object>[] = [];
  section: string = '';
  steps: string[] = [];
  scheduleOnly: boolean = false;
  somedayUntil: string = '';
  calendarDone: boolean | undefined = undefined;
  externalEntities: ExternalEntityLike[] = [];
  raw: string = '{}';

  constructor(data: Record<string, Object> = {}, manager: string = '') {
    this.id = Wire.text(data, 'id');
    this.title = Wire.text(data, 'title');
    this.notes = Wire.text(data, 'notes');
    this.manager = Wire.text(data, 'manager', manager);
    this.origin = Wire.text(data, 'origin');
    this.planId = Wire.text(data, 'plan_id');
    this.doneAt = Wire.text(data, 'done_at');
    this.cancelledAt = Wire.text(data, 'cancelled_at');
    this.after = Wire.strings(data, 'after');
    this.hasPrerequisiteBlockers = Array.isArray(data['prerequisite_blockers']);
    this.prerequisiteBlockers = Wire.strings(data, 'prerequisite_blockers');
    this.prerequisites = parsePrerequisiteEntries(data['prerequisites']);
    this.activeBlockers = parseActiveTodoBlockers(data['active_blockers']);
    this.dueAt=Wire.text(data,'due_at'); this.dueDate=Wire.text(data,'due_date');
    this.due=Date.parse(this.dueAt); this.dueBy=this.due;
    if (!Number.isFinite(this.due) && /^\d{4}-\d{2}-\d{2}$/.test(this.dueDate)) {
      const parts=this.dueDate.split('-').map((n:string) => Number(n));
      const day=new Date(0); day.setFullYear(parts[0],parts[1]-1,parts[2]); day.setHours(0,0,0,0);
      if (day.getFullYear() === parts[0] && day.getMonth() === parts[1]-1 && day.getDate() === parts[2]) {
        this.due=day.getTime(); day.setDate(day.getDate()+1); this.dueBy=day.getTime()-1000;
      }
    }
    this.createdAt = Wire.text(data, 'created_at');
    this.updatedAt = Wire.text(data, 'updated_at');
    this.reopenedAt = Wire.text(data, 'reopened_at');
    this.doneBy = Wire.text(data, 'done_by');
    this.doneReason = Wire.text(data, 'done_reason');
    this.startError = Wire.text(data, 'start_error');
    this.project = Wire.text(data, 'project');
    this.priority = Wire.text(data, 'priority');
    this.partOf = Wire.text(data, 'part_of');
    this.directionId = Wire.text(data, 'direction_id');
    this.effectiveDirectionId = Wire.text(data, 'effective_direction_id', this.directionId);
    this.effectiveDirectionName = Wire.text(data, 'effective_direction_name');
    this.childSummaryWorking = Math.max(0, Wire.number(Wire.object(data, 'child_summary'), 'working'));
    this.hubView = TodoHubRow.read(data);
    const parsedWait = parseTodoWait(Wire.object(data, 'wait'));
    this.wait = parsedWait?.wait;
    this.waitUnknownKind = parsedWait?.unknownKind || '';
    this.stage = Wire.text(data, 'stage');
    this.stageKind = Wire.text(data, 'stage_kind');
    this.prUrl = Wire.text(data, 'pr_url');
    this.kind = Wire.text(data, 'kind');
    this.itemType = Wire.text(data, 'item_type').trim();
    this.audience = Wire.text(data, 'audience').trim();
    this.sessionId = Wire.text(data, 'session_id').trim();
    this.worker = Wire.text(data, 'worker').trim();
    this.agentField = Wire.text(data, 'agent').trim();
    this.hasBrief = data['brief'] !== undefined && data['brief'] !== null && typeof data['brief'] === 'object' && !Array.isArray(data['brief']);
    this.hasSupervision = data['supervision'] !== undefined && data['supervision'] !== null && typeof data['supervision'] === 'object' && !Array.isArray(data['supervision']);
    this.hasExternalRun = data['external_run'] !== undefined && data['external_run'] !== null && typeof data['external_run'] === 'object' && !Array.isArray(data['external_run']);
    this.agents = Wire.rows(data, 'agents').map((item: Record<string, Object>) => new TodoWorkspaceAgent(item));
    this.spaces = Wire.rows(data, 'spaces').map((item: Record<string, Object>) => new TodoWorkspaceSpace(item));
    this.ask = Wire.object(data, 'ask');
    this.supervision = Wire.object(data, 'supervision');
    this.autoReviewRunning = Wire.bool(this.supervision, 'auto_review_running');
    this.autoReview = parseTodoAutoReview(Wire.object(this.supervision, 'auto_review'));
    this.delivery = Wire.object(data, 'delivery');
    this.check = Wire.object(data, 'check');
    this.thread = Wire.object(data, 'thread');
    this.source = Wire.object(data, 'source');
    this.brief = Wire.object(data, 'brief');
    this.lineage = Wire.rows(data, 'lineage');
    this.section = Wire.text(data, 'section').trim();
    this.scheduleOnly = Wire.bool(data, 'schedule_only');
    this.somedayUntil = Wire.text(data, 'someday_until');
    const stepList: string[] = [];
    const rawSteps = Array.isArray(data['steps'])
      ? (data['steps'] as Object[])
      : Array.isArray(data['checklist'])
        ? (data['checklist'] as Object[])
        : [];
    for (const rawStep of rawSteps) {
      if (typeof rawStep === 'string') {
        const s = (rawStep as string).trim();
        if (s) stepList.push(s);
      } else if (rawStep && typeof rawStep === 'object' && !Array.isArray(rawStep)) {
        const rec = rawStep as Record<string, Object>;
        const title = Wire.text(rec, 'title', Wire.text(rec, 'text')).trim();
        if (title) stepList.push(title);
      }
    }
    this.steps = stepList;
    this.externalEntities = parseLocalExternalEntities(
      Array.isArray(data['external_entities'])
        ? (data['external_entities'] as Object[])
        : Array.isArray(data['external_bindings'])
          ? (data['external_bindings'] as Object[])
          : (data['bindings'] as Object[] | undefined)
    );
    this.raw = JSON.stringify(data);
  }

  isDone(): boolean { return this.calendarDone ?? !!this.doneAt; }
  isSomeday(now: number = Date.now()): boolean { return !this.isDone() && Date.parse(this.somedayUntil) > now; }
  askVerdict(): string { return Wire.text(this.ask, 'verdict').trim(); }
  askSummary(): string { return Wire.text(this.ask, 'summary').trim(); }
  askRecommend(): string { return Wire.text(this.ask, 'recommend').trim(); }
  askQuestion(): string { return Wire.text(this.ask, 'question').trim(); }
  askHeadline(): string { return Wire.text(this.ask, 'headline').trim(); }
  askDetail(): string { return Wire.text(this.ask, 'detail').trim(); }
  askWhyOwner(): string { return Wire.text(this.ask, 'why_owner').trim(); }
  askCostOfWaiting(): string { return Wire.text(this.ask, 'cost_of_waiting').trim(); }
  askAskedAt(): string { return Wire.text(this.ask, 'asked_at').trim(); }
  askOptions(): SecondOpinionDecisionOption[] {
    return Wire.rows(this.ask, 'options').map((row: Record<string, Object>): SecondOpinionDecisionOption => ({
      label: Wire.text(row, 'label'),
      leads_to: Wire.text(row, 'leads_to')
    }));
  }
  hasAutoReview(): boolean { return this.autoReview !== undefined; }
  isAutoReviewRunning(): boolean {
    return this.autoReviewRunning || (!!this.autoReview && this.autoReview.state === 'running');
  }
  hasOpenOwnerDecision(): boolean {
    if (this.isDone()) return false;
    const supState = Wire.text(this.supervision, 'state').trim();
    const askOutcome = Wire.text(this.ask, 'outcome').trim();
    const openAsk = !!this.askVerdict() && !!this.askAskedAt();
    return supState === 'needs_user' ||
      supState === 'user_check' ||
      (openAsk && (!askOutcome || askOutcome === 'decide' || askOutcome === 'cannot'));
  }
  hasActiveStepView(): boolean {
    if (this.isDone()) return false;
    if (this.childSummaryWorking > 0) return true;
    return !!this.hubView && this.hubView.stepsTotal > 0 && ['working', 'waiting'].includes(this.hubView.section);
  }
  activeAgents(): TodoWorkspaceAgent[] { return this.agents.filter((agent: TodoWorkspaceAgent) => agent.isActive()); }
  previousAgents(): TodoWorkspaceAgent[] { return this.agents.filter((agent: TodoWorkspaceAgent) => !agent.isActive()); }
  toScopeClassifiable(): TodoScopeClassifiable {
    return {
      item_type: this.itemType,
      audience: this.audience,
      agents: this.agents,
      hasSupervision: this.hasSupervision,
      hasBrief: this.hasBrief,
      hasExternalRun: this.hasExternalRun,
      origin: this.origin,
      plan_id: this.planId,
      part_of: this.partOf,
      kind: this.kind,
      start_error: this.startError,
      session_id: this.sessionId,
      worker: this.worker,
      agent: this.agentField
    };
  }
  isWorkTodo(): boolean { return isWorkTodoRecord(this.toScopeClassifiable()); }
  isAgentTaskItem(): boolean {
    return this.itemType === 'task' || this.activeAgents().length > 0 || this.hasSupervision || this.hasBrief || this.hasExternalRun || this.isWorkTodo();
  }
  splitSurface(): CoreTasksSplitTab {
    const it = this.itemType.trim().toLowerCase();
    if (this.isAgentTaskItem() || it === 'task' || this.activeAgents().length > 0 || this.isWorkTodo()) {
      return 'core_tasks';
    }
    return it === 'personal' ? 'personal_todos' : 'core_tasks';
  }
  externalEntityDisplays(): ExternalEntityDisplayInfo[] {
    return this.externalEntities.map((item: ExternalEntityLike) => formatLocalExternalEntityDisplay(item));
  }
  progressEntryCount(): number | undefined {
    const view = Wire.object(this.data(), 'view');
    const count = view['entry_count'];
    return typeof count === 'number' && Number.isFinite(count) && count >= 0 ? Math.trunc(count) : undefined;
  }
  data(): Record<string, Object> { return Wire.parse(this.raw); }
}

export function todoAgentStateLabel(state: string): string {
  if (state === 'blocked') return 'agent_task_state_needs_you';
  if (state === 'done') return 'agent_task_state_unread';
  if (state === 'followup') return 'todo_state_followup';
  return 'agent_task_state_' + (['needs_you','unread','working','idle','offline'].includes(state) ? state : 'unknown');
}

export const TODO_DUE_FILTERS:string[] = ['all','no_due','today','week','month'];
export const TODO_LIST_ORDERS:string[] = ['recent','due','priority'];

export function todoMatchesDue(todo:TodoWorkspaceItem,filter:string,now:number,firstWeekday:number):boolean {
  if (filter === 'all') return true;
  if (filter === 'no_due') return !Number.isFinite(todo.due);
  if (!Number.isFinite(todo.due)) return false;
  if (!todo.isDone() && todo.dueBy < now) return true;
  const start=new Date(now); start.setHours(0,0,0,0);
  if (filter === 'month') start.setDate(1);
  if (filter === 'week') start.setDate(start.getDate() - (start.getDay() - firstWeekday + 7) % 7);
  const end=new Date(start.getTime());
  if (filter === 'month') end.setMonth(end.getMonth()+1);
  else end.setDate(end.getDate()+(filter === 'week' ? 7 : 1));
  return todo.due >= start.getTime() && todo.due < end.getTime();
}

export class TodoWorkspaceGroup {
  key: string = '';
  title: string = '';
  state: string = '';
  members: TodoWorkspaceItem[] = [];
  phone: TodoPhoneRowContext = new TodoPhoneRowContext();

  constructor(key: string, title: string, state: string, members: TodoWorkspaceItem[]) {
    this.key = key;
    this.title = title;
    this.state = state;
    this.members = members;
  }

  get lead(): TodoWorkspaceItem { return this.members[0] || new TodoWorkspaceItem(); }
  related(): TodoWorkspaceItem[] { return this.members.slice(1); }
}

export interface TodoBatchTargetRef {
  readonly id: string;
  readonly manager: string;
}

export interface TodoDetachedOwner {
  readonly root: ClientModel;
  readonly client: ClientModel;
  readonly repo: HubRepository;
  readonly rootGeneration: number;
  readonly rootScope: string;
  readonly generation: number;
  readonly scope: string;
  readonly groupId: string;
  readonly managerId: string;
  readonly source: PersonalTodosSource;
}

export interface BatchDeleteResult {
  readonly deleted: number;
  readonly failed: number;
  readonly aborted: boolean;
  readonly lastError: string;
}

export class TodoWorkspaceSection {
  key: string = '';
  title: string = '';
  rows: TodoWorkspaceGroup[] = [];
  displayCount: number = -1;

  constructor(key: string, title: string, rows: TodoWorkspaceGroup[], displayCount: number = -1) {
    this.key = key;
    this.title = title;
    this.rows = rows;
    this.displayCount = displayCount;
  }
}

export class TodoWorkspaceSpaceChoice {
  machineId: string = '';
  space: string = '';
  label: string = '';
  constructor(machineId: string, space: string, label: string) {
    this.machineId = machineId;
    this.space = space;
    this.label = label;
  }
}

function todoAgentSession(agents: TodoWorkspaceAgent[], sessions: ResourceRow[], agent: TodoWorkspaceAgent): ResourceRow | undefined {
  return sessions.find((session: ResourceRow) => session.kind === 'session' &&
    session.machine === agent.machineId && (session.session || session.id) === agent.sessionId);
}

function askIsOpen(todo: TodoWorkspaceItem): boolean {
  return !todo.isDone() && !!Wire.text(todo.ask, 'verdict') && !!Wire.text(todo.ask, 'asked_at');
}

function acceptanceStands(todo: TodoWorkspaceItem): boolean {
  if (Wire.text(todo.supervision, 'state') !== 'accepted') return false;
  const reviews = Wire.rows(todo.supervision, 'reviews');
  return !!reviews.length && Wire.text(reviews[reviews.length - 1], 'verdict') === 'accepted';
}

/** The native six-state view, projected from the server's todo and live session fields. */
export function todoWorkspaceStatus(todo: TodoWorkspaceItem, sessions: ResourceRow[]): string {
  // A failed task start is stored as done_at + start_error. It still needs the owner's
  // attention until they retry or close it explicitly, so inspect this before done_at.
  if (todo.startError) return 'needs_you';
  if (todo.isDone()) return 'done';

  const askOutcome = Wire.text(todo.ask, 'outcome');
  const active = todo.activeAgents();
  const supervisionState = Wire.text(todo.supervision, 'state');
  const ownerDecision = supervisionState === 'user_check' || supervisionState === 'needs_user' || askIsOpen(todo) && (askOutcome === 'decide' || askOutcome === 'cannot');
  let checking: boolean = false;
  let working: boolean = false;
  let needsYou: boolean = false;
  for (const agent of active) {
    if (agent.startError) continue;
    const session = todoAgentSession(active, sessions, agent);
    if (!session) continue;
    const data = session.data();
    const state = session.state || Wire.text(data, 'state', Wire.text(data, 'status'));
    const work = Wire.object(data, 'work');
    const stoppedWithError = (state === 'unread' || state === 'idle') && !!Wire.text(data, 'turn_error');
    const usageLimit = stoppedWithError && Wire.text(data, 'turn_error_kind') === 'usage_limit';
    const interrupted = stoppedWithError && !usageLimit && !Wire.bool(work, 'deferred');
    if (state === 'needs_you' || interrupted) needsYou = true;
    else if (usageLimit || state === 'unread') checking = true;
    else {
      const waitingOnWork = Wire.text(work, 'phase') === 'blocked' &&
        ['agent', 'external', 'transient'].includes(Wire.text(work, 'on'));
      if (state === 'working' || state === 'waiting' || Wire.bool(data, 'starting') || Wire.bool(data, 'background_working') || waitingOnWork) working = true;
    }
  }
  if (needsYou) return 'needs_you';
  if (ownerDecision) return 'needs_you';
  if (working && !checking) return 'working';
  if (acceptanceStands(todo) || Wire.text(todo.delivery, 'state') === 'live') return 'done';
  if (checking || supervisionState === 'pending_review' || askIsOpen(todo)) return 'checking';
  const deliveryState = Wire.text(todo.delivery, 'state');
  const hasOpenPr = deliveryState === 'pr' || !!todo.prUrl && ['none', ''].includes(deliveryState) &&
    !['merge', 'deploy', 'verify'].includes(todo.stage);
  if (hasOpenPr || ['merged', 'off'].includes(deliveryState) || todo.prUrl && ['merge', 'deploy', 'verify'].includes(todo.stage)) return 'followup';
  if (working) return 'working';
  if (!active.length && todo.hasActiveStepView()) return 'working';
  return active.length ? 'followup' : 'not_started';
}

export function activeSubtaskWorkspaceStatus(parentId: string, todos: TodoWorkspaceItem[], sessions: ResourceRow[]): string {
  let sawWaiting = false;
  for (const child of todos) {
    if (child.partOf !== parentId || child.id === parentId || child.isDone() || child.id.startsWith('todo_od_')) continue;
    const status = todoWorkspaceStatus(child, sessions);
    if (status === 'working') return 'working';
    if (child.wait !== undefined || (child.hubView && child.hubView.section === 'waiting')) sawWaiting = true;
  }
  return sawWaiting ? 'waiting' : '';
}

export function normalizeTodoGroupKey(value: string): string {
  const clean = (value || '').trim();
  if (clean === 'directions') return 'direction';
  return clean;
}

function normalizedTitle(value: string): string {
  return value.toLowerCase().replace(/[\s\p{P}\p{S}]+/gu, '');
}

function relationKeys(todo: TodoWorkspaceItem): string[] {
  const keys: string[] = [];
  if (todo.planId) keys.push('plan:' + todo.planId);
  const pr = todo.prUrl.trim().replace(/[#?].*$/, '').replace(/\/+$/, '').toLowerCase();
  if (pr) keys.push('pr:' + pr);
  const issue = todo.title.match(/#([0-9]{2,7})\b/);
  if (issue) keys.push('issue:' + issue[1]);
  const title = normalizedTitle(todo.title);
  if (title.length >= 6) keys.push('title:' + title);
  return keys;
}

function related(left: TodoWorkspaceItem, right: TodoWorkspaceItem): boolean {
  if (left.manager!==right.manager || left.id===right.id || left.isDone()!==right.isDone() ||
    !left.isDone() && (left.kind==='concern' || right.kind==='concern')) return false;
  const rightKeys = relationKeys(right);
  return relationKeys(left).some((key: string) => rightKeys.includes(key));
}

export function relatedTodoMembers(items: TodoWorkspaceItem[], todo: TodoWorkspaceItem): TodoWorkspaceItem[] {
  const matching: TodoWorkspaceItem[] = [];
  const seen: Set<string> = new Set([todo.id]);
  const queue: TodoWorkspaceItem[] = [todo];
  while (queue.length) {
    const current = queue.shift();
    if (!current) continue;
    for (const candidate of items) {
      if (seen.has(candidate.id) || !related(current, candidate)) continue;
      seen.add(candidate.id);
      queue.push(candidate);
      matching.push(candidate);
    }
  }
  matching.sort((left: TodoWorkspaceItem, right: TodoWorkspaceItem) => compareTodoRecent(left, right));
  return [todo].concat(matching.filter((item: TodoWorkspaceItem) => item.id !== todo.id));
}

function compareTodoRecent(left: TodoWorkspaceItem, right: TodoWorkspaceItem): number {
  const a = left.updatedAt || left.createdAt;
  const b = right.updatedAt || right.createdAt;
  if (a === b) return left.id.localeCompare(right.id);
  return a < b ? 1 : -1;
}

function statusRank(value: string): number {
  const index = TODO_STATUS_ORDER.indexOf(value);
  return index < 0 ? TODO_STATUS_ORDER.length : index;
}

function groupLead(items: TodoWorkspaceItem[], sessions: ResourceRow[]): TodoWorkspaceItem[] {
  return items.slice().sort((left: TodoWorkspaceItem, right: TodoWorkspaceItem) => {
    const byState = statusRank(todoWorkspaceStatus(left, sessions)) - statusRank(todoWorkspaceStatus(right, sessions));
    return byState || compareTodoRecent(left, right);
  });
}

function managerQuery(managerId: string): string { return managerId ? '?manager=' + segment(managerId) : ''; }

function pathPart(value: string): string { return segment(value); }

function updateRecord(todo: TodoWorkspaceItem, data: Record<string, Object>, manager: string): TodoWorkspaceItem {
  const merged = Wire.payload([], []);
  Object.keys(todo.data()).forEach((key: string) => { merged[key] = todo.data()[key]; });
  Object.keys(data).forEach((key: string) => { merged[key] = data[key]; });
  if (!Wire.text(merged, 'id')) merged['id'] = todo.id;
  if (!Wire.text(merged, 'manager')) merged['manager'] = manager;
  return new TodoWorkspaceItem(merged, manager);
}

@ObservedV2
export class TodoWorkspace {
  @Trace items: TodoWorkspaceItem[] = [];
  @Trace sessions: ResourceRow[] = [];
  @Trace machines: ResourceRow[] = [];
  @Trace conversations: ResourceRow[] = [];
  @Trace search: string = '';
  @Trace scopeFilter: TodoScopeChoice = 'all';
  @Trace outOfScopeTodoId: string = '';
  @Trace outOfScopeTodoTitle: string = '';
  @Trace statusFilter: string = 'all';
  @Trace groupBy: string = 'status';
  @Trace hubCounts: TodoHubCounts | undefined = undefined;
  @Trace hubChoice: string = 'all';
  @Trace hubUnfolded: string[] = [];
  @Trace dueFilter:string = 'all';
  @Trace order:string = 'recent';
  @Trace viewMode:string = 'list';
  @Trace calendarOpen:boolean = false;
  @Trace calendarMode:string = 'day';
  @Trace calendarAnchor:number = Date.now();
  @Trace calendarTimeZone: string = '';
  @Trace calendarMonthStyle:string = 'stacked';
  @Trace calendarShowSystemEvents:boolean = false;
  @Trace boardProjection: TodoBoardProjection | undefined = undefined;
  @Trace boardDue: TodoBoardDue | undefined = undefined;
  @Trace heldDeleteKeys: string[] = [];
  @Trace boardSubMode: KanbanBoardMode = 'status';
  @Trace boardStaleOnly: boolean = false;
  @Trace boardLoading: boolean = false;
  @Trace boardReorganizingId: string = '';
  @Trace boardOptimisticMoves: Record<string, string> = {};
  @Trace boardUndoMove: KanbanMoveRecord | undefined = undefined;
  private boardRequestRevision: number = 0;
  @Trace directions: TodoDirectionNode[] = [];
  @Trace movingItem:TodoWorkspaceItem|undefined = undefined;
  @Trace undoTodo:string = '';
  @Trace calendarReadOnly:boolean = false;
  @Trace calendarReady:boolean = false;
  private movedFrom:TodoCalendarDue = {at:'',day:''};
  private movedTo:TodoCalendarDue = {at:'',day:''};
  private movedManager:string = '';
  private moveRevision:number = 0;
  @Trace selected: TodoWorkspaceItem = new TodoWorkspaceItem();
  @Trace loading: boolean = false;
  @Trace saving: boolean = false;
  @Trace seenPreview:TodoSeenChange|undefined = undefined;
  @Trace seenUndo:TodoSeenChange|undefined = undefined;
  private seenRequest:Promise<boolean>|undefined = undefined;
  @Trace error: string = '';
  @Trace writeState: string = '';
  @Trace titleDraft: string = '';
  @Trace notesDraft: string = '';
  @Trace draftReady: boolean = false;
  @Trace targetGone: boolean = false;
  @Trace editorOpen: boolean = false;
  @Trace detailReadOnly: boolean = false;
  @Trace detailProjects: ResourceRow[] = [];
  @Trace selectedAgentKey: string = '';
  @Trace selectedSpaceKey: string = '';
  @Trace projects: ResourceRow[] = [];
  @Trace source: PersonalTodosSource = 'legacy';

  private rootClient: ClientModel | undefined;
  private ownerClient: ClientModel | undefined;
  private boundRepo: HubRepository | undefined;
  private active: boolean = false;
  private revision: number = 0;
  private listRequestRevision: number = 0;
  private latestListReadRevision: number = 0;
  private latestListRead: Promise<void> | undefined;
  private rootGeneration: number = 0;
  private rootScope: string = '';
  private ownerGeneration: number = 0;
  private ownerScope: string = '';
  private groupId: string = '';
  private managerId: string = '';
  private draftWrites: Promise<void> = Promise.resolve();
  private draftTimer: number = -1;
  private draftDirty: boolean = false;
  private readonly backgroundFlusher: () => Promise<void> = (): Promise<void> => this.flushSelectedDraft();
  private initialRow: ResourceRow | undefined;
  private listMode: boolean = true;
  private calendarWeekStart: number = 1;

  usesPersonalTodos(): boolean { return this.source === 'personal_todos'; }

  availableViewModes(): string[] {
    return this.usesPersonalTodos() ? ['list', 'calendar'] : ['list', 'board', 'calendar'];
  }

  async open(client: ClientModel, row?: ResourceRow, list: boolean = true, weekStart: number = 1): Promise<void> {
    this.flushSelectedDraft().catch(() => undefined);
    this.rootClient?.unregisterBackgroundFlush?.(this.backgroundFlusher);
    const revision = ++this.revision, openListRevision = ++this.listRequestRevision;
    this.active = true; this.initialRow = row; this.listMode = list; this.detailReadOnly=false; this.detailProjects=[];
    this.source = todoWorkspaceSource(client, row?.manager);
    this.calendarWeekStart = weekStart;
    this.rootClient = client;
    client.registerBackgroundFlush?.(this.backgroundFlusher);
    this.ownerClient = undefined;
    this.boundRepo = undefined;
    this.rootGeneration = client.connectionGeneration();
    this.rootScope = client.scope();
    this.groupId = client.profile.id;
    this.loading = true;
    this.saving = false;
    this.error = '';
    this.writeState = '';
    this.items = [];
    this.hubCounts = undefined;
    this.hubChoice = 'all';
    this.hubUnfolded = [];
    this.groupBy = 'status';
    this.statusFilter = 'all';
    this.search = '';
    this.scopeFilter = 'all';
    this.outOfScopeTodoId = '';
    this.outOfScopeTodoTitle = '';
    this.dueFilter = 'all';
    this.order = 'recent';
    this.viewMode = 'list';
    this.calendarOpen=false; this.calendarMode='day'; this.calendarAnchor=Date.now(); this.calendarMonthStyle='stacked'; this.calendarShowSystemEvents=false; this.directions=[]; this.calendarReady=false;
    this.calendarTimeZone = '';
    this.boardProjection = undefined;
    this.boardDue = undefined;
    this.heldDeleteKeys = [];
    this.boardSubMode = 'status';
    this.boardStaleOnly = false;
    this.boardLoading = false;
    this.boardReorganizingId = '';
    this.boardOptimisticMoves = {};
    this.boardUndoMove = undefined;
    this.boardRequestRevision++;
    this.resetCalendarMove();
    this.clearSeenActions();
    this.sessions = [];
    this.machines = [];
    this.conversations = [];
    this.projects = [];
    this.directions = [];
    this.selected = new TodoWorkspaceItem();
    this.editorOpen = false;
    this.titleDraft = '';
    this.notesDraft = '';
    this.draftReady = false;
    this.targetGone = false;
    try {
      let owner = client;
      if (row && row.manager && row.manager !== client.profile.manager) owner = await client.viewFor(row);
      if (!this.loadCurrent(client, revision)) return;
      this.ownerClient = owner;
      this.ownerGeneration = owner.connectionGeneration();
      this.ownerScope = owner.scope();
      this.managerId = owner.profile.manager || (this.usesPersonalTodos() ? owner.rosterDefaultId : '');
      await this.loadView(owner, revision);
      if (!this.loadCurrent(client, revision)) return;
      this.boundRepo = owner.repo();
      this.syncSessions(owner);
      if (this.source === 'legacy' && (this.effectiveGroup() === 'direction' || this.viewMode === 'board')) {
        this.loadDirections().catch(() => undefined);
      }
      const refreshRevision = this.listRequestRevision + 1;
      await this.refresh();
      if (!this.loadCurrent(client, revision)) return;
      let awaitedRevision = refreshRevision;
      while (this.listRequestRevision > awaitedRevision) {
        const latestRead = this.latestListRead, latestRevision = this.latestListReadRevision;
        if (!latestRead || latestRevision !== this.listRequestRevision) break;
        awaitedRevision = latestRevision;
        await latestRead;
        if (!this.loadCurrent(client, revision)) return;
      }
      if (this.listRequestRevision === refreshRevision) this.loading = false;
    } catch (failure) {
      if (this.loadCurrent(client, revision) && this.listRequestRevision === openListRevision) {
        this.error = this.errorCode(failure as Error);
        this.loading = false;
      }
    }
  }

  hide(): void {
    this.flushSelectedDraft().catch(() => undefined);
  }

  close(): void {
    this.flushSelectedDraft().catch(() => undefined);
    this.cancelSelectedDraftTimer();
    this.rootClient?.unregisterBackgroundFlush?.(this.backgroundFlusher);
    this.resetCalendarMove();
    this.clearSeenActions();
    this.calendarReady=false;
    this.calendarTimeZone = '';
    this.active = false;
    this.revision++;
    this.listRequestRevision++;
    this.latestListReadRevision = 0;
    this.latestListRead = undefined;
    this.rootClient = undefined;
    this.ownerClient = undefined;
    this.boundRepo = undefined;
    this.saving = false;
    this.items = [];
    this.outOfScopeTodoId = '';
    this.outOfScopeTodoTitle = '';
    this.hubCounts = undefined;
    this.boardProjection = undefined;
    this.boardDue = undefined;
    this.heldDeleteKeys = [];
    this.boardOptimisticMoves = {};
    this.boardUndoMove = undefined;
    this.boardReorganizingId = '';
    this.boardRequestRevision++;
    this.sessions = [];
    this.machines = [];
    this.conversations = [];
    this.projects = [];
    this.directions = [];
    this.selected = new TodoWorkspaceItem();
    this.draftReady = false;
    this.targetGone = false;
  }

  update(client: ClientModel): void {
    if (!this.active || client !== this.rootClient) return;
    const owner = this.ownerClient || client;
    this.syncSessions(owner);
  }

  private syncSessions(client: ClientModel): void {
    this.sessions = client.sessions.filter((row: ResourceRow) => row.kind === 'session' && row.manager === client.profile.manager);
    this.machines = client.machines.filter((row: ResourceRow) => row.kind === 'machine' && row.manager === client.profile.manager);
    this.conversations = client.conversations.filter((row: ResourceRow) => row.manager === client.profile.manager);
    this.projects = client.knowledge.filter((row: ResourceRow) => row.kind === 'knowledge' && row.path === 'projects' && row.manager === client.profile.manager);
  }

  private async loadView(client: ClientModel, revision: number): Promise<void> {
    try {
      await this.draftWrites;
      const saved = Wire.parse(await client.loadView(this.viewKey()));
      if (this.ownerClient !== client || !this.loadCurrent(this.rootClient, revision)) return;
      // Search is ephemeral per page open (#25601 / #25915): never restored across reopens.
      this.search = '';
      this.scopeFilter = this.usesPersonalTodos() ? 'all' : normalizeTodoScope(Wire.text(saved, 'scope'));
      const statuses = this.usesPersonalTodos() ? ['all', 'not_started', 'done'] : ['all'].concat(TODO_STATES);
      this.statusFilter = statuses.includes(Wire.text(saved, 'status')) ? Wire.text(saved, 'status', 'all') : 'all';
      const rawGroup = Wire.text(saved, 'group');
      const savedGroup = normalizeTodoGroupKey(rawGroup);
      if (this.usesPersonalTodos()) {
        this.groupBy = savedGroup === 'status' ? 'status' : 'due';
      } else if (['status', 'due', 'project', 'direction', 'thread', 'hub'].includes(savedGroup)) {
        this.groupBy = savedGroup;
      } else {
        this.groupBy = 'hub';
      }
      this.hubUnfolded = Wire.strings(saved, 'hubUnfolded').filter((key: string) => TODO_LIST_SECTIONS.includes(key as TodoListSection) && ['someday', TODO_LIST_SECTIONS[1], 'done'].includes(key));
      const due=Wire.text(saved,'due'),order=Wire.text(saved,'order');
      this.dueFilter=TODO_DUE_FILTERS.includes(due) ? due : 'all'; this.order=TODO_LIST_ORDERS.includes(order) ? order : 'recent';
      const savedView = Wire.text(saved, 'viewMode');
      if (this.availableViewModes().includes(savedView)) {
        this.viewMode = savedView;
        this.calendarOpen = savedView === 'calendar';
      } else {
        this.calendarOpen = Wire.bool(saved, 'calendar');
        this.viewMode = this.calendarOpen ? 'calendar' : 'list';
      }
      const savedBoardSub = Wire.text(saved, 'boardSubMode');
      this.boardSubMode = savedBoardSub === 'directions' ? 'directions' : 'status';
      const mode=Wire.text(saved,'calendarMode'),date=dayFromKey(Wire.text(saved,'calendarDate'));
      this.calendarMode=TODO_CALENDAR_MODES.includes(mode) ? mode : 'day';
      this.calendarAnchor=Number.isFinite(date) ? date : Date.now();
      const monthStyle = Wire.text(saved, 'calendarMonthStyle');
      this.calendarMonthStyle = VALID_CALENDAR_MONTH_STYLES.includes(monthStyle) ? monthStyle : 'stacked';
      this.calendarShowSystemEvents = Wire.bool(saved, 'calendarShowSystemEvents');
      if (typeof client.captureView === 'function') {
        try {
          const savedDueFilter = await client.captureView(PERSONAL_TODOS_FILTER_STORAGE_KEY).read();
          if (this.ownerClient !== client || !this.loadCurrent(this.rootClient, revision)) return;
          if (savedDueFilter.trim()) {
            this.dueFilter = normalizeRememberedTodoFilter(savedDueFilter, TODO_DUE_FILTERS, 'all');
          }
        } catch (_) {}
        try {
          const savedCalDay = await client.captureView(PERSONAL_TODOS_CALENDAR_DAY_STORAGE_KEY).read();
          if (this.ownerClient !== client || !this.loadCurrent(this.rootClient, revision)) return;
          if (savedCalDay.trim()) {
            this.calendarAnchor = resolveRememberedCalendarAnchor(savedCalDay, Date.now());
          }
        } catch (_) {}
      }
    } catch (_) { if (this.ownerClient === client && this.loadCurrent(this.rootClient, revision)) this.error = 'draft_restore_failed'; }
    finally { if (this.ownerClient===client && this.loadCurrent(this.rootClient,revision)) this.calendarReady=true; }
  }

  private viewKey(): string {
    return this.usesPersonalTodos() ? 'personal-todo-workspace' : 'todo-workspace';
  }

  private saveViewLater(): void {
    const client=this.ownerClient,root=this.rootClient;
    if (!client || !root || !this.active) return;
    const scope=this.ownerScope,rootScope=this.rootScope,group=this.groupId,manager=this.managerId;
    const current=():boolean => client.scope()===scope && root.scope()===rootScope && root.profile.id===group && client.profile.manager===manager;
    if (!current()) return;
    const value = JSON.stringify(Wire.payload(['scope','status','group','due','order','hubUnfolded','viewMode','boardSubMode','calendar','calendarMode','calendarDate','calendarMonthStyle','calendarShowSystemEvents'],
      [this.scopeFilter,this.statusFilter,this.groupBy,this.dueFilter,this.order,this.hubUnfolded,this.viewMode,this.boardSubMode,this.calendarOpen,this.calendarMode,todoDayKey(new Date(this.calendarAnchor)),this.calendarMonthStyle,this.calendarShowSystemEvents]));
    const key = this.viewKey(), epoch=client.viewRevision(key);
    this.draftWrites = this.draftWrites.catch(() => {}).then(async () => {
      if (current()) await client.saveView(key,value,epoch);
    }).catch(() => { if (current() && this.active && this.ownerClient===client) this.error='draft_save_failed'; });
  }

  setViewMode(mode: string): void {
    if (!this.availableViewModes().includes(mode) || (this.usesPersonalTodos() && mode === this.viewMode)) return;
    this.viewMode = mode;
    this.calendarOpen = mode === 'calendar';
    this.saveViewLater();
    if (this.usesPersonalTodos()) {
      this.items = [];
      this.boardDue = undefined;
      this.resetCalendarMove();
      void this.refresh();
    } else if (mode === 'board') {
      this.loadDirections().catch(() => undefined);
      this.refreshBoard().catch(() => undefined);
    }
  }

  setBoardSubMode(subMode: KanbanBoardMode): void {
    if (subMode !== 'status' && subMode !== 'directions') return;
    this.boardSubMode = subMode;
    this.saveViewLater();
    if (subMode === 'directions') {
      this.loadDirections().catch(() => undefined);
    }
  }

  setBoardStaleOnly(stale: boolean): void {
    this.boardStaleOnly = stale;
    this.refreshBoard().catch(() => undefined);
  }

  setCalendar(open:boolean,mode:string=this.calendarMode,anchor:number=this.calendarAnchor):void {
    if (!TODO_CALENDAR_MODES.includes(mode) || !Number.isFinite(new Date(anchor).getTime())) return;
    const changed = this.calendarOpen !== open || this.calendarMode !== mode || this.calendarAnchor !== anchor;
    if (this.usesPersonalTodos() && this.calendarOpen !== open) {
      this.items = [];
      this.boardDue = undefined;
      this.resetCalendarMove();
    }
    this.calendarOpen=open; this.viewMode = open ? 'calendar' : (this.viewMode === 'board' ? 'board' : 'list');
    this.calendarMode=mode; this.calendarAnchor=anchor; this.saveViewLater();
    if (this.ownerClient && typeof this.ownerClient.captureView === 'function') {
      const civilDay = formatStoredCivilDay(anchor);
      if (civilDay) {
        void this.ownerClient.captureView(PERSONAL_TODOS_CALENDAR_DAY_STORAGE_KEY).write(civilDay).catch(() => {});
      }
    }
    if (this.usesPersonalTodos() && changed) void this.refresh();
  }
  setCalendarMonthStyle(style: string): void {
    if (!VALID_CALENDAR_MONTH_STYLES.includes(style)) return;
    this.calendarMonthStyle = style;
    this.saveViewLater();
  }
  setCalendarShowSystemEvents(show: boolean): void {
    this.calendarShowSystemEvents = show;
    this.saveViewLater();
  }

  private resetCalendarMove():void {
    this.moveRevision++; this.movingItem=undefined; this.undoTodo=''; this.movedManager=''; this.calendarReadOnly=false;
  }

  canMove(todo:TodoWorkspaceItem):boolean {
    const data=todo.data();
    return !this.calendarReadOnly && !this.saving && !this.movingItem && !!this.capture(todo) && this.items.includes(todo) &&
      !Wire.bool(data,'read_only',Wire.bool(data,'readonly')) && (!Wire.has(data,'can_write') || Wire.bool(data,'can_write'));
  }

  ownerManagerId(): string {
    return this.managerId;
  }

  findLiveItem(id: string, manager: string = ''): TodoWorkspaceItem | undefined {
    const cleanId = (id || '').trim();
    const targetManager = (manager || this.managerId || '').trim();
    if (!cleanId) return undefined;
    return this.items.find((item: TodoWorkspaceItem) =>
      item.id === cleanId && (item.manager || this.managerId) === targetManager
    );
  }

  captureBatchOwner(): TodoDetachedOwner | undefined {
    const owner = this.capture(undefined);
    if (!owner) return undefined;
    return {
      root: owner.root,
      client: owner.client,
      repo: owner.repo,
      rootGeneration: owner.rootGeneration,
      rootScope: owner.rootScope,
      generation: owner.generation,
      scope: owner.scope,
      groupId: owner.groupId,
      managerId: owner.managerId,
      source: owner.source
    };
  }

  static ownsDetachedOwner(owner: TodoDetachedOwner): boolean {
    if (owner.root.connectionGeneration() !== owner.rootGeneration || owner.root.scope() !== owner.rootScope ||
      owner.client.connectionGeneration() !== owner.generation || owner.client.scope() !== owner.scope ||
      owner.root.profile.id !== owner.groupId || !owner.root.connected || !owner.client.connected ||
      todoWorkspaceSource(owner.root, owner.managerId) !== owner.source) {
      return false;
    }
    try { return owner.client.repo() === owner.repo; } catch (_) { return false; }
  }

  canDelete(todo: TodoWorkspaceItem): boolean {
    const data = todo.data();
    return !!todo.id && !todo.scheduleOnly && !todo.id.startsWith('todo_od_') && !this.saving && !!this.capture(todo) && this.items.includes(todo) &&
      !Wire.bool(data, 'read_only', Wire.bool(data, 'readonly')) && (!Wire.has(data, 'can_write') || Wire.bool(data, 'can_write'));
  }

  hasDueValue(todo: TodoWorkspaceItem): boolean {
    return !!todo.dueAt || !!todo.dueDate;
  }

  private heldDeleteKey(todo: TodoWorkspaceItem): string {
    return JSON.stringify([todo.manager || this.managerId, todo.id]);
  }

  holdBatchDelete(todos: readonly TodoWorkspaceItem[]): void {
    const next = new Set<string>(this.heldDeleteKeys);
    for (const todo of todos) {
      if (todo.id) next.add(this.heldDeleteKey(todo));
    }
    this.heldDeleteKeys = Array.from(next);
  }

  releaseBatchDelete(todos: readonly TodoWorkspaceItem[]): void {
    if (!this.heldDeleteKeys.length) return;
    const release = new Set<string>(todos.map((todo: TodoWorkspaceItem) => this.heldDeleteKey(todo)));
    this.heldDeleteKeys = this.heldDeleteKeys.filter((key: string) => !release.has(key));
  }

  clearHeldDeletes(): void {
    if (this.heldDeleteKeys.length > 0) this.heldDeleteKeys = [];
  }

  calendarRows():TodoWorkspaceItem[] {
    const pending=this.movingItem;
    const base = this.scopedItems();
    return pending ? base.map((row:TodoWorkspaceItem) => row.id===pending.id && row.manager===pending.manager ? pending : row) : base;
  }

  async reschedule(todo:TodoWorkspaceItem,due:TodoCalendarDue,undo:boolean=false):Promise<boolean> {
    const owner=this.capture(todo);
    const validDue = !!due.clear || (!!due.at ? !due.day && Number.isFinite(Date.parse(due.at)) : Number.isFinite(dayFromKey(due.day)));
    if (!owner || !this.canMove(todo) || !validDue) return false;
    const old:TodoCalendarDue={at:todo.dueAt,day:todo.dueDate,clear:!todo.dueAt && !todo.dueDate};
    if (sameTodoDue(old,due)) return false;
    const patchBody: Record<string, Object> = due.clear
      ? Wire.parse('{"due_at":null}')
      : (due.at ? Wire.payload(['due_at'], [due.at]) : Wire.payload(['due_date'], [due.day]));
    const request = itemWrite(owner, 'PATCH', todo.id, patchBody);
    if (owner.client.operationBlocked(request.path)) { this.error='todo_write_pending'; return false; }
    const run=++this.moveRevision,current=():boolean=>this.moveRevision===run && this.owns(owner,false);
    this.error='';
    const moving = updateRecord(todo, Wire.payload(['due_at','due_date'],due.clear ? ['',''] : [due.at,due.day]), owner.managerId);
    moving.calendarDone = todo.calendarDone;
    this.movingItem = this.projectCalendarDue(moving);
    try {
      let live: Record<string, Object> | undefined;
      if (owner.source === 'personal_todos') {
        live = await this.readPersonalItem(owner, todo.id);
      } else if (owner.source === 'core_tasks') {
        // Core detail carries the rich row (due scalars, ask, agents) under {task}; the strict
        // transport fallback may answer the legacy wide {todo} on an N-1 Hub.
        const detail = await owner.repo.call('/api/v1/tasks/' + pathPart(todo.id) + managerQuery(owner.managerId));
        live = domainDetailRow(detail) || Wire.object(detail, 'todo');
      } else {
        const list = await owner.repo.call('/api/v1/todos'+managerQuery(owner.managerId));
        live = Wire.rows(list,'todos').find((row:Record<string,Object>) =>
          Wire.text(row,'id')===todo.id && Wire.text(row,'manager',owner.managerId)===owner.managerId);
      }
      if (!current()) return false;
      const row=this.items.find((item:TodoWorkspaceItem)=>item.id===todo.id && (item.manager || owner.managerId)===owner.managerId);
      if (!live || !row) { this.error='todo_gone'; return false; }
      if (!sameTodoDue(old,{at:Wire.text(live,'due_at'),day:Wire.text(live,'due_date')}) || !sameTodoDue(old,{at:row.dueAt,day:row.dueDate})) {
        this.upsert(live,owner.managerId); this.error='request_updated'; return false;
      }
      if (Wire.bool(live,'read_only',Wire.bool(live,'readonly')) || Wire.has(live,'can_write') && !Wire.bool(live,'can_write')) {
        this.upsert(live,owner.managerId); this.error='permission_denied'; return false;
      }
      const result=await this.write(request,row,true,
        ():boolean => current() && this.items.some((a:TodoWorkspaceItem)=>a.id===todo.id && a.manager===row.manager && sameTodoDue(old,{at:a.dueAt,day:a.dueDate})));
      if (!result || !current()) {
        if (current() && this.error==='permission_denied') this.calendarReadOnly=true;
        if (current() && (this.writeState==='unknown' || this.writeState==='pending')) await this.refresh();
        return false;
      }
      let updated: Record<string, Object>;
      if (owner.source === 'core_tasks') {
        const confirmed = await this.confirmCoreTaskWrite(owner, todo.id, patchBody, result);
        if (!confirmed || !current()) { this.error='request_updated'; return false; }
        updated = confirmed;
      } else {
        updated = this.itemWriteData(result, owner, todo.id);
      }
      if (Wire.text(updated,'id')!==todo.id || Wire.text(updated,'manager',owner.managerId)!==owner.managerId) { this.error='request_updated'; return false; }
      const accepted=this.upsert(updated,owner.managerId);
      if (!sameTodoDue(due,{at:accepted.dueAt,day:accepted.dueDate})) { this.error='request_updated'; return false; }
      this.undoTodo=undo ? '' : todo.id; this.movedManager=owner.managerId; this.movedFrom=old; this.movedTo=due; return true;
    } catch (failure) { if (current()) this.error=this.errorCode(failure as Error); return false;
    } finally { if (this.moveRevision===run) this.movingItem=undefined; }
  }

  private projectCalendarDue(item: TodoWorkspaceItem): TodoWorkspaceItem {
    const zone = this.calendarTimeZone;
    if (this.usesPersonalTodos() && this.listMode && this.calendarOpen && zone && item.dueAt) {
      const day = localCalendarDayKey(item.dueAt, zone === 'Local' ? undefined : zone);
      item.due = calendarDisplayTime(day, item.dueAt, zone);
    }
    return item;
  }

  async rescheduleById(id: string, manager: string, due: TodoCalendarDue, undo: boolean = false): Promise<boolean> {
    const live = this.findLiveItem(id, manager);
    if (!live) {
      this.error = 'todo_gone';
      return false;
    }
    return this.reschedule(live, due, undo);
  }

  movedItem():TodoWorkspaceItem|undefined {
    return this.items.find((row:TodoWorkspaceItem)=>row.id===this.undoTodo && (row.manager || this.managerId)===this.movedManager);
  }

  async undoCalendarMove():Promise<boolean> {
    const item=this.movedItem();
    if (!item || !sameTodoDue(this.movedTo,{at:item.dueAt,day:item.dueDate})) { this.undoTodo=''; this.error='request_updated'; return false; }
    return this.reschedule(item,this.movedFrom,true);
  }

  setSearch(value: string): void { this.search = value; this.saveViewLater(); }
  setScopeFilter(value: string): void {
    if (this.usesPersonalTodos()) return;
    const next = normalizeTodoScope(value);
    if (this.scopeFilter === next) return;
    this.scopeFilter = next;
    if (next === 'all') {
      this.outOfScopeTodoId = '';
      this.outOfScopeTodoTitle = '';
    } else if (this.outOfScopeTodoId) {
      const match = this.items.find((item: TodoWorkspaceItem) => item.id === this.outOfScopeTodoId);
      if (!match || todoMatchesScope(match.toScopeClassifiable(), next)) {
        this.outOfScopeTodoId = '';
        this.outOfScopeTodoTitle = '';
      }
    }
    this.saveViewLater();
  }
  dismissOutOfScopeBanner(): void {
    this.outOfScopeTodoId = '';
    this.outOfScopeTodoTitle = '';
  }
  scopedItems(): TodoWorkspaceItem[] {
    let base = this.items;
    if (this.heldDeleteKeys.length > 0) {
      const held = new Set<string>(this.heldDeleteKeys);
      base = base.filter((item: TodoWorkspaceItem) => !held.has(this.heldDeleteKey(item)));
    }
    if (this.scopeFilter === 'all') return base;
    return base.filter((item: TodoWorkspaceItem) => todoMatchesScope(item.toScopeClassifiable(), this.scopeFilter));
  }
  scopedTodoIdSet(): Set<string> {
    return new Set<string>(this.scopedItems().map((item: TodoWorkspaceItem) => item.id));
  }
  dueFilterCount(key: string, now: number = Date.now(), firstWeekday: number = 1): number {
    return this.scopedItems().filter((item: TodoWorkspaceItem) =>
      this.searchMatches(item, this.search) && todoMatchesDue(item, key, now, firstWeekday)
    ).length;
  }
  noDueCount(): number {
    return this.scopedItems().filter((item: TodoWorkspaceItem) => !Number.isFinite(item.due)).length;
  }
  setStatusFilter(value: string): void {
    if (!['all'].concat(TODO_STATES).includes(value)) return;
    this.statusFilter = value; this.saveViewLater();
  }
  setDueFilter(value:string):void {
    if (TODO_DUE_FILTERS.includes(value)) {
      this.dueFilter=value;
      this.saveViewLater();
      if (this.ownerClient && typeof this.ownerClient.captureView === 'function') {
        void this.ownerClient.captureView(PERSONAL_TODOS_FILTER_STORAGE_KEY).write(value).catch(() => {});
      }
    }
  }
  setOrder(value:string):void {
    if (TODO_LIST_ORDERS.includes(value)) { this.order=value; this.saveViewLater(); }
  }
  hasDueBuckets(): boolean {
    return !!this.boardDue;
  }

  setGroupBy(value: string): void {
    const normalized = normalizeTodoGroupKey(value);
    if (this.usesPersonalTodos() && normalized !== 'status' && normalized !== 'due') return;
    const hubAllowed = normalized === 'hub' && !!this.hubCounts;
    const dueAllowed = normalized === 'due' && !!this.boardDue;
    if (!['status', 'project', 'direction', 'thread'].includes(normalized) && !hubAllowed && !dueAllowed) return;
    this.groupBy = normalized;
    this.saveViewLater();
    if (normalized === 'direction') {
      this.loadDirections().catch(() => undefined);
    }
  }

  effectiveGroup(): string {
    const normalized = normalizeTodoGroupKey(this.groupBy);
    if (normalized === 'hub' && !this.hubCounts) return 'status';
    if (normalized === 'due' && !this.boardDue) return 'status';
    if (!['status', 'due', 'project', 'direction', 'thread', 'hub'].includes(normalized)) return 'status';
    return normalized;
  }

  setHubChoice(choice: string): void {
    if (this.effectiveGroup() === 'hub' && TODO_HUB_CHOICES.includes(choice)) this.hubChoice = choice;
  }

  toggleHubFold(key: string): void {
    if (!['someday', TODO_LIST_SECTIONS[1], 'done'].includes(key)) return;
    this.hubUnfolded = this.hubUnfolded.includes(key) ? this.hubUnfolded.filter((value: string) => value !== key) : this.hubUnfolded.concat([key]);
    this.saveViewLater();
  }

  private capture(todo: TodoWorkspaceItem | undefined): TodoOwnerSnapshot | undefined {
    const root = this.rootClient, client = this.ownerClient, repo = this.boundRepo;
    if (!this.active || !root || !client || !repo || !root.connected || !client.connected) return undefined;
    if (root.connectionGeneration() !== this.rootGeneration || root.scope() !== this.rootScope ||
      client.connectionGeneration() !== this.ownerGeneration || client.scope() !== this.ownerScope) return undefined;
    if (this.source === 'core_tasks' || todoWorkspaceSource(root, this.managerId) !== this.source ||
      (this.usesPersonalTodos() && !this.managerId)) return undefined;
    try {
      if (root.repo() === undefined || client.repo() !== repo) return undefined;
    } catch (_) { return undefined; }
    if (todo && todo.manager && todo.manager !== this.managerId) return undefined;
    return { root: root, client: client, repo: repo, rootGeneration: this.rootGeneration, rootScope: this.rootScope,
      generation: this.ownerGeneration, scope: this.ownerScope, revision: this.revision, groupId: this.groupId,
      managerId: this.managerId, source: this.source, todoId: todo?.id || '', todoManagerId: todo?.manager || this.managerId };
  }

  private ownsScope(owner: TodoOwnerSnapshot): boolean {
    if (!this.active || this.rootClient !== owner.root || this.ownerClient !== owner.client ||
      owner.root.connectionGeneration() !== owner.rootGeneration || owner.root.scope() !== owner.rootScope ||
      owner.client.connectionGeneration() !== owner.generation || owner.client.scope() !== owner.scope ||
      owner.root.profile.id !== owner.groupId || !owner.root.connected || !owner.client.connected ||
      todoWorkspaceSource(owner.root, owner.managerId) !== owner.source) return false;
    try { return owner.client.repo() === owner.repo && this.boundRepo === owner.repo; } catch (_) { return false; }
  }

  private ownsListRequest(owner: TodoOwnerSnapshot, revision: number): boolean {
    return this.listRequestRevision === revision && this.revision === owner.revision && this.ownsScope(owner);
  }

  private invalidateListReads(): void {
    this.listRequestRevision++;
    this.loading = false;
  }

  private rejectGoneTarget(todo: TodoWorkspaceItem): boolean {
    if (!todo.id || !this.targetGone || this.selected.id !== todo.id ||
      (this.selected.manager || this.managerId) !== (todo.manager || this.managerId)) return false;
    this.error = 'todo_gone';
    return true;
  }

  private owns(owner: TodoOwnerSnapshot, requireTodo: boolean = true): boolean {
    if (!this.ownsScope(owner) || this.revision !== owner.revision) return false;
    return !requireTodo || !owner.todoId || (this.selected.id === owner.todoId &&
      (this.selected.manager || owner.managerId) === owner.todoManagerId);
  }

  isSelected(todo: TodoWorkspaceItem): boolean {
    if (this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    return !!owner && this.selected.id === todo.id && (this.selected.manager || owner.managerId) === owner.todoManagerId;
  }

  private loadCurrent(client: ClientModel | undefined, revision: number): boolean {
    if (!client || client !== this.rootClient || !this.active || this.revision !== revision) return false;
    return client.connectionGeneration() === this.rootGeneration && client.scope() === this.rootScope;
  }

  static errorCodeOf(error: Error): string {
    if (error instanceof HttpFailure) {
      if (error.resultPending) return 'todo_write_pending';
      if (error.resultUnknown) return 'todo_write_unknown';
      if (error.status === 401 || error.status === 403) return 'permission_denied';
      if (error.status === 404) return 'todo_gone';
      if (error.status === 409 || error.status === 410) return 'request_updated';
    }
    return error.message === 'offline' ? 'offline' : 'failed';
  }

  private errorCode(error: Error): string {
    return TodoWorkspace.errorCodeOf(error);
  }

  refresh(): Promise<void> {
    const revision = ++this.listRequestRevision, root = this.rootClient;
    if (!this.active || !root || !root.connected || root.scope() !== this.rootScope) {
      if (revision === this.listRequestRevision) { this.error = 'offline'; this.loading = false; }
      return Promise.resolve();
    }
    if (!this.boundRepo) return this.open(root, this.initialRow, this.listMode, this.calendarWeekStart);
    const rootScope = root.scope(), rootGeneration = root.connectionGeneration();
    this.loading = true;
    const request = this.readList(revision, root, rootScope, rootGeneration);
    this.latestListReadRevision = revision;
    this.latestListRead = request;
    return request;
  }

  private async readList(revision: number, root: ClientModel, rootScope: string, rootGeneration: number): Promise<void> {
    let ownerSnapshot: TodoOwnerSnapshot | undefined;
    try {
      const previousOwner = this.ownerClient;
      let repositoryCurrent = false;
      if (previousOwner && previousOwner.connected && this.boundRepo) {
        try { repositoryCurrent = previousOwner.repo() === this.boundRepo; } catch (_) { repositoryCurrent = false; }
      }
      if (!previousOwner || !repositoryCurrent || rootGeneration !== this.rootGeneration ||
        previousOwner.connectionGeneration() !== this.ownerGeneration || previousOwner.scope() !== this.ownerScope) {
        const ref = new ResourceRow('owner', '', 'manager');
        ref.manager = this.managerId || this.initialRow?.manager || root.profile.manager;
        const next = await root.viewFor(ref);
        if (revision !== this.listRequestRevision || !this.active || this.rootClient !== root ||
          rootScope !== this.rootScope || !root.owns(rootGeneration, rootScope)) return;
        this.hubCounts = undefined;
        this.boardProjection = undefined;
        this.boardDue = undefined;
        this.heldDeleteKeys = [];
        this.resetCalendarMove();
        this.clearSeenActions();
        this.ownerClient = next;
        this.boundRepo = next.repo();
        this.ownerGeneration = next.connectionGeneration();
        this.ownerScope = next.scope();
        this.rootGeneration = rootGeneration;
        this.managerId = next.profile.manager || (this.usesPersonalTodos() ? next.rosterDefaultId : '');
        this.syncSessions(next);
      }
      const owner = this.capture(undefined);
      if (!owner) {
        if (revision === this.listRequestRevision) this.error = 'offline';
        return;
      }
      ownerSnapshot = owner;
      let items: TodoWorkspaceItem[];
      if (owner.source === 'personal_todos') {
        const personalItems = await this.readPersonalItems(owner, revision);
        if (!personalItems || !this.ownsListRequest(owner, revision)) return;
        items = personalItems;
      } else if (owner.source === 'core_tasks') {
        // H1 domain cutover: Core tasks read the canonical /tasks collection. Sparse summaries
        // are folded to the wide vocabulary; the board projection is loaded independently via
        // refreshBoard() from the task-workspace board endpoint rather than the legacy inline board.
        const result = await owner.repo.call('/api/v1/tasks' + managerQuery(owner.managerId));
        if (!this.ownsListRequest(owner, revision)) return;
        items = domainListRows(result).map((item: Record<string, Object>) =>
          new TodoWorkspaceItem(taskRowToWide(item), owner.managerId));
        this.hubCounts = owner.client.features.includes('todo_view') ? TodoHubCounts.read(result) : undefined;
        this.boardProjection = undefined;
        this.boardDue = undefined;
      } else {
        const result = await owner.repo.call('/api/v1/todos' + managerQuery(owner.managerId));
        if (!this.ownsListRequest(owner, revision)) return;
        items = Wire.rows(result, 'todos').map((item: Record<string, Object>) => new TodoWorkspaceItem(item, owner.managerId));
        this.hubCounts = owner.client.features.includes('todo_view') ? TodoHubCounts.read(result) : undefined;
        const inlineBoard = Wire.object(result, 'board');
        this.boardProjection = Array.isArray(inlineBoard['status_groups']) ? inlineBoard as Object as TodoBoardProjection : undefined;
        const inlineDue = Wire.object(inlineBoard, 'due');
        const topDue = Wire.object(result, 'due');
        this.boardDue = Array.isArray(inlineDue['groups'])
          ? (inlineDue as Object as TodoBoardDue)
          : (Array.isArray(topDue['groups']) ? (topDue as Object as TodoBoardDue) : undefined);
      }
      this.items = items;
      this.syncSessions(owner.client);
      if (this.viewMode === 'board') {
        this.refreshBoard().catch(() => undefined);
      }
      if (this.selected.id && !(owner.source === 'personal_todos' && this.listMode && this.calendarOpen)) {
        const selectedId = this.selected.id, selectedManager = this.selected.manager || owner.managerId;
        const selected = items.find((item: TodoWorkspaceItem) => item.id === selectedId && (item.manager || owner.managerId) === selectedManager);
        if (selected) {
          this.selected = selected;
          this.targetGone = false;
        } else this.targetGone = true;
      }
      this.error = this.targetGone ? 'todo_gone' : '';
      await this.resumeInitialDetail(owner, revision, items);
    } catch (failure) {
      const currentOwner = ownerSnapshot ? this.ownsScope(ownerSnapshot) :
        this.active && this.rootClient === root && root.owns(rootGeneration, rootScope) && root.scope() === this.rootScope;
      if (revision === this.listRequestRevision && currentOwner) {
        this.error = ownerSnapshot ? this.errorCode(failure as Error) : 'offline';
        if (ownerSnapshot?.source === 'personal_todos' && !this.listMode && this.error === 'todo_gone') this.targetGone = true;
      }
    } finally {
      if (revision === this.listRequestRevision && this.rootClient === root) this.loading = false;
    }
  }

  private async readPersonalItems(owner: TodoOwnerSnapshot, revision: number): Promise<TodoWorkspaceItem[] | undefined> {
    const manager = owner.managerId;
    if (!this.listMode) {
      const id = this.initialRow?.id;
      if (!id) return [];
      const data = await this.readPersonalItem(owner, id);
      return [new TodoWorkspaceItem(data, manager)];
    }
    if (this.calendarOpen) {
      const request = personalCalendarRequest(manager, this.calendarMode, this.calendarAnchor, this.calendarWeekStart);
      const calendar = parsePersonalTodoCalendar(await owner.repo.callPersonalTodo(request));
      if (!this.ownsListRequest(owner, revision)) return undefined;
      this.calendarTimeZone = calendar.time_zone;
      return calendar.entries.map((entry: PersonalTodoCalendarEntry) => personalCalendarRow(entry, manager, calendar.time_zone));
    }
    const page = parsePersonalTodoPage(await owner.repo.callPersonalTodo(buildPersonalTodoItemsRequest(manager)));
    if (!this.ownsListRequest(owner, revision)) return undefined;
    this.boardDue = page.due as Object as TodoBoardDue | undefined;
    return page.items.map((item: PersonalTodoItem) => new TodoWorkspaceItem(personalTodoData(item), manager));
  }

  private async readPersonalItem(owner: TodoOwnerSnapshot, id: string): Promise<Record<string, Object>> {
    const result = await owner.repo.callPersonalTodo(buildPersonalTodoItemRequest(owner.managerId, id));
    return personalTodoData(parsePersonalTodoItemResponse(result, id));
  }

  /** Canonical Core Task detail ({task} rich row); the strict fallback may answer legacy {todo}. */
  private async readCoreItem(owner: TodoOwnerSnapshot, id: string): Promise<Record<string, Object>> {
    const result = await owner.repo.call('/api/v1/tasks/' + pathPart(id) + managerQuery(owner.managerId));
    return domainDetailRow(result) || Wire.object(result, 'todo');
  }

  /**
   * Validate a Core write against the tasks_write_ack_v2 receipt first. The v2 TaskWritten carries
   * due_at/priority/project/cancelled_at; the day-only due_date and remind_at fields are not part
   * of the receipt, and an older manager's receipt lacks the v2 scalars. In those cases re-read the
   * rich canonical detail and validate against it (server-first reconciliation). Returns the row
   * to upsert, or undefined when the server did not accept the requested fields.
   */
  private async confirmCoreTaskWrite(owner: TodoOwnerSnapshot, id: string, body: Record<string, Object>,
    result: Record<string, Object>): Promise<Record<string, Object> | undefined> {
    const ack = this.itemWriteData(result, owner, id);
    if (Wire.text(ack, 'id') === id && todoDetailPatchAccepted(body, ack)) return ack;
    try {
      const detail = await this.readCoreItem(owner, id);
      if (Wire.text(detail, 'id') !== id) return undefined;
      if (!todoDetailPatchAccepted(body, detail)) return undefined;
      return detail;
    } catch (_) {
      // A confirmation read failure must not turn an accepted write into a false failure; the
      // normal list refresh reconciles the row. Return the ack when identity is valid.
      return Wire.text(ack, 'id') === id ? ack : undefined;
    }
  }

  private async resumeInitialDetail(owner: TodoOwnerSnapshot, revision: number, items: TodoWorkspaceItem[]): Promise<void> {
    const initial = this.initialRow;
    if (this.listMode || !initial || this.editorOpen || !this.ownsListRequest(owner, revision)) return;
    const manager = initial.manager || owner.managerId;
    const target = items.find((item: TodoWorkspaceItem) => item.id === initial.id && (item.manager || owner.managerId) === manager);
    if (!target) {
      if (!this.selected.id || this.selected.id === initial.id) {
        this.targetGone = true;
        this.error = 'todo_gone';
      }
      return;
    }
    this.targetGone = false;
    if (this.selected.id) {
      const selectedManager = this.selected.manager || owner.managerId;
      if (this.selected.id !== target.id || selectedManager !== manager || this.draftReady) return;
    }
    await this.openRow(target);
  }

  async openRow(todo: TodoWorkspaceItem): Promise<void> {
    if (this.rejectGoneTarget(todo)) return;
    const owner = this.capture(undefined);
    if (!owner || !todo.id || todo.manager && todo.manager !== owner.managerId) { this.error = 'offline'; return; }
    const flushed = this.flushSelectedDraft().catch(() => undefined);
    this.revision++;
    if (this.selected.id!==todo.id || this.selected.manager!==todo.manager) this.detailReadOnly=false;
    this.selected = todo;
    this.targetGone = false;
    this.titleDraft = todo.title;
    this.notesDraft = todo.notes;
    this.draftReady = false;
    this.error = '';
    const snapshot = this.capture(todo);
    if (!snapshot) return;
    await flushed;
    if (!this.owns(snapshot)) return;
    let detail = todo;
    if (snapshot.source === 'personal_todos' && this.listMode) {
      try {
        const data = await this.readPersonalItem(snapshot, todo.id);
        if (!this.owns(snapshot)) return;
        detail = new TodoWorkspaceItem(data, snapshot.managerId);
        this.selected = detail;
      } catch (failure) {
        if (this.owns(snapshot)) {
          this.error = this.errorCode(failure as Error);
          this.targetGone = this.error === 'todo_gone';
        }
        return;
      }
    }
    try {
      const saved = Wire.parse(await snapshot.client.loadView(this.draftStorageKey(snapshot, todo)));
      if (!this.owns(snapshot)) return;
      this.titleDraft = Wire.text(saved, 'title', detail.title);
      this.notesDraft = Wire.text(saved, 'notes', detail.notes);
      this.draftReady = true;
    } catch (_) { if (this.owns(snapshot)) { this.draftReady = true; this.error = 'draft_restore_failed'; } }
  }

  startCreate(dueDate:string = '', dueAt:string = ''): void {
    const current = this.capture(undefined);
    if (!current) { this.error = 'offline'; return; }
    this.flushSelectedDraft().catch(() => undefined);
    this.revision++;
    const snapshot = this.capture(undefined);
    if (!snapshot) { this.error = 'offline'; return; }
    this.selected = new TodoWorkspaceItem(Wire.payload(['manager','due_date','due_at'], [snapshot.managerId,dueDate,dueAt]),snapshot.managerId);
    this.targetGone = false;
    this.titleDraft = '';
    this.notesDraft = '';
    this.draftReady = true;
    this.editorOpen = true;
    this.writeState = '';
    this.restoreDraft(snapshot, this.selected).catch(() => undefined);
  }

  beginEdit(todo: TodoWorkspaceItem): void {
    this.openRow(todo).then(() => { if (this.isSelected(todo)) this.editorOpen = true; });
  }

  closeEditor(): void { this.flushSelectedDraft().catch(() => undefined); this.editorOpen = false; }

  setTitleDraft(value: string): void { this.titleDraft = value; this.persistSelectedDraft(); }
  setNotesDraft(value: string): void { this.notesDraft = value; this.persistSelectedDraft(); }

  applyNlpPrefill(dueDate: string, dueAt: string, location: string, locationPrefix: string = ''): void {
    let changed = false;
    if (!this.selected.id && (dueAt || dueDate)) {
      const previous = this.selected;
      const owner = this.capture(undefined);
      this.selected = new TodoWorkspaceItem(
        Wire.payload(['manager', 'due_date', 'due_at'], [this.managerId, dueDate, dueAt]),
        this.managerId
      );
      if (owner) {
        this.clearDraft(owner, previous, this.titleDraft, this.notesDraft).catch(() => undefined);
      }
      changed = true;
    }
    const loc = (location || '').trim();
    if (loc && !this.notesDraft.includes(loc)) {
      const prefix = this.notesDraft.trim() ? (this.notesDraft.trimEnd() + '\n') : '';
      const label = locationPrefix.trim() ? (locationPrefix.trim() + ' ') : '';
      this.notesDraft = prefix + label + loc;
      changed = true;
    }
    if (changed) {
      this.persistSelectedDraft();
    }
  }

  private cancelSelectedDraftTimer(): void {
    if (this.draftTimer !== -1) {
      clearTimeout(this.draftTimer);
      this.draftTimer = -1;
    }
  }

  private draftIdentity(group:string,manager:string,todo:TodoWorkspaceItem):string[] {
    const key=[group,manager,todo.id || 'new'];
    if (!todo.id && (todo.dueAt || todo.dueDate)) key.push(todo.dueAt || todo.dueDate);
    return key;
  }

  private draftStorageKey(owner: TodoOwnerSnapshot, todo: TodoWorkspaceItem): string {
    return 'todo:draft:' + JSON.stringify(this.draftIdentity(owner.groupId,owner.managerId,todo));
  }

  private async restoreDraft(owner: TodoOwnerSnapshot, todo: TodoWorkspaceItem): Promise<void> {
    try {
      await this.draftWrites.catch(() => undefined);
      if (!this.owns(owner, false)) return;
      const saved = Wire.parse(await owner.client.loadView(this.draftStorageKey(owner, todo)));
      if (!this.owns(owner, false)) return;
      this.titleDraft = Wire.text(saved, 'title', this.titleDraft);
      this.notesDraft = Wire.text(saved, 'notes', this.notesDraft);
      this.draftReady = true;
    } catch (_) { if (this.owns(owner, false)) { this.draftReady = true; this.error = 'draft_restore_failed'; } }
  }

  private persistSelectedDraft(): void {
    const root = this.rootClient, client = this.ownerClient;
    if (!this.draftReady || !this.active || !root || !client || root.scope() !== this.rootScope || client.scope() !== this.ownerScope) return;
    this.draftDirty = true;
    this.cancelSelectedDraftTimer();
    this.draftTimer = setTimeout(() => {
      this.draftTimer = -1;
      this.flushSelectedDraft().catch(() => undefined);
    }, 350);
  }

  flushSelectedDraft(): Promise<void> {
    this.cancelSelectedDraftTimer();
    if (!this.draftDirty) return this.draftWrites;
    this.draftDirty = false;
    const root = this.rootClient, client = this.ownerClient;
    if (!this.draftReady || !this.active || !root || !client || root.scope() !== this.rootScope || client.scope() !== this.ownerScope) return this.draftWrites;
    const rootScope = this.rootScope, scope = this.ownerScope, group = this.groupId, key = 'todo:draft:' + JSON.stringify(this.draftIdentity(this.groupId,this.managerId,this.selected));
    const value = JSON.stringify(Wire.payload(['title', 'notes'], [this.titleDraft, this.notesDraft])), epoch = client.viewRevision(key);
    const current = (): boolean => root.scope() === rootScope && client.scope() === scope && root.profile.id === group;
    if (!current()) return this.draftWrites;
    // Invoke saveView synchronously while the owning profile/scope is active so viewKey(key) binds before hub/profile changes.
    const write = client.saveView(key, value, epoch);
    this.draftWrites = this.draftWrites.catch(() => {}).then(async () => { await write; })
      .catch(() => { if (current()) this.error = 'draft_save_failed'; });
    return this.draftWrites;
  }

  private async clearDraft(owner: TodoOwnerSnapshot, todo: TodoWorkspaceItem, title: string, notes: string): Promise<void> {
    if (!this.ownsScope(owner)) return;
    const key = this.draftStorageKey(owner, todo);
    const saved = Wire.parse(await owner.client.loadView(key));
    if (!this.ownsScope(owner)) return;
    if (Wire.text(saved, 'title') === title && Wire.text(saved, 'notes') === notes) await owner.client.saveView(key, '');
  }

  private async write(request: TodoWorkspaceRequest, todo: TodoWorkspaceItem | undefined, listRow:boolean=false,
    extraCheck?:()=>boolean): Promise<Record<string, Object> | undefined> {
    if (todo && this.rejectGoneTarget(todo)) return undefined;
    const owner = this.capture(todo);
    if (!owner) { this.error = 'offline'; return undefined; }
    const personal = owner.source === 'personal_todos' ? request as PersonalTodoRequest : undefined;
    if (personal && (!personal.headers || this.saving)) return undefined;
    const path = request.path, method = request.method, body = request.body || {};
    const admit=():boolean => (!extraCheck || extraCheck()) && this.owns(owner,!!todo && !listRow) && (!listRow || !!todo && this.items.some((item:TodoWorkspaceItem) =>
      item.id === todo.id && (item.manager || owner.managerId) === owner.todoManagerId && item.isDone() === todo.isDone()));
    if (listRow && (this.saving || !todo || !this.items.includes(todo) || !admit())) return undefined;
    if (owner.client.operationBlocked(path)) { this.error = 'todo_write_pending'; return undefined; }
    this.saving = true;
    this.writeState = 'sending';
    this.error = '';
    try {
      const result = personal ? await owner.repo.callPersonalTodo(personal, admit) :
        listRow || extraCheck ? await owner.repo.call(path,method,body,'',admit) : await owner.repo.call(path,method,body);
      if (!this.owns(owner, !!todo && !listRow)) return undefined;
      if (listRow && todo && !this.items.some((item:TodoWorkspaceItem) => item.id === todo.id && (item.manager || owner.managerId) === owner.todoManagerId)) {
        this.writeState=''; return undefined;
      }
      this.invalidateListReads();
      this.writeState = 'done';
      return result;
    } catch (failure) {
      if (!this.owns(owner, !!todo && !listRow)) return undefined;
      this.writeState = failure instanceof HttpFailure && failure.resultPending ? 'pending' :
        failure instanceof HttpFailure && failure.resultUnknown ? 'unknown' : 'failed';
      const unsupported = !!extraCheck && !listRow && failure instanceof HttpFailure &&
        ([405,501].includes(failure.status) || ['unsupported_field','unknown_field','not_implemented'].includes(failure.code));
      this.error = unsupported ? 'todo_detail_unsupported' : this.errorCode(failure as Error);
      return undefined;
    } finally { if (this.owns(owner, !!todo && !listRow)) this.saving = false; }
  }

  private itemWriteData(result: Record<string, Object>, owner: TodoOwnerSnapshot, id: string = ''): Record<string, Object> {
    if (owner.source !== 'personal_todos') {
      // itemWrite keeps ack-validated item writes on the wide /todos prefix, which answers
      // {"todo":…}. Accept {"task": TaskWritten} too so a canonical /tasks twin reply (or a
      // future path change) still unwraps; callers that validate due/remind/priority/project
      // require the wide row and must not be pointed at the narrow envelope.
      return taskAckRow(result) || Wire.object(result, 'todo');
    }
    try { return personalTodoData(parsePersonalTodoItemResponse(result, id)); }
    catch (_) { return {}; }
  }

  private recordOutOfScopeIfNeeded(item: TodoWorkspaceItem): void {
    if (this.scopeFilter !== 'all' && !todoMatchesScope(item.toScopeClassifiable(), this.scopeFilter)) {
      this.outOfScopeTodoId = item.id;
      this.outOfScopeTodoTitle = item.title;
    } else if (this.outOfScopeTodoId === item.id) {
      this.outOfScopeTodoId = '';
      this.outOfScopeTodoTitle = '';
    }
  }

  private upsert(data: Record<string, Object>, manager: string): TodoWorkspaceItem {
    const incomingId = Wire.text(data, 'id');
    const incomingManager = Wire.text(data, 'manager', manager);
    const index = this.items.findIndex((item: TodoWorkspaceItem) => item.id === incomingId && (item.manager || manager) === incomingManager);
    const mergedData = index >= 0 ? preserveTodoClassificationOnWrite(this.items[index].data(), data) : data;
    const updated = this.projectCalendarDue(new TodoWorkspaceItem(mergedData, manager));
    const next = this.items.slice();
    if (index >= 0) next[index] = updated; else next.unshift(updated);
    this.items = next;
    if (this.selected.id === updated.id && (this.selected.manager || manager) === (updated.manager || manager)) this.selected = updated;
    this.refreshAfterMutation();
    return updated;
  }

  private replace(todo: TodoWorkspaceItem): void {
    const next = this.items.slice();
    const index = next.findIndex((item: TodoWorkspaceItem) => item.id === todo.id);
    if (index >= 0) next[index] = todo; else next.unshift(todo);
    this.items = next;
    if (this.selected.id === todo.id) this.selected = todo;
    this.refreshAfterMutation();
  }

  private refreshAfterMutation(): void {
    // Mutation acknowledgements carry a row, while bucket membership comes from the next read.
    if (this.usesPersonalTodos()) {
      if (this.listMode) {
        this.boardDue = undefined;
        void this.refresh();
      }
      return;
    }
    if (!this.hubCounts) return;
    this.hubCounts = undefined;
    this.refresh().catch(() => undefined);
  }

  async createQuick(title: string, dueDate: string = '', dueAt: string = ''): Promise<TodoWorkspaceItem | undefined> {
    const trimmed = title.trim();
    if (!trimmed) { this.error = 'todo_title_required'; return undefined; }
    const owner = this.capture(undefined);
    if (!owner) { this.error = 'offline'; return undefined; }
    const body = Wire.payload(['title', 'notes'], [trimmed, '']);
    if (dueAt) body['due_at'] = dueAt;
    else if (dueDate) body['due_date'] = dueDate;
    const result = await this.write(itemWrite(owner, 'POST', '', body), undefined);
    if (!result || !this.owns(owner, false)) return undefined;
    const data = this.itemWriteData(result, owner);
    if (!Wire.text(data, 'id')) { this.error = 'failed'; return undefined; }
    const created = this.upsert(data, owner.managerId);
    this.recordOutOfScopeIfNeeded(created);
    return created;
  }

  async loadDirections(): Promise<void> {
    if (this.usesPersonalTodos()) return;
    const owner = this.capture(undefined);
    if (!owner) return;
    try {
      const result = await owner.repo.call('/api/v1/assistant/directions/tree' + managerQuery(owner.managerId));
      if (!this.ownsScope(owner)) return;
      const rows = Wire.rows(result, 'directions');
      const parsed: TodoDirectionNode[] = [];
      for (const row of rows) {
        const id = Wire.text(row, 'id').trim();
        const secretary = Wire.bool(row, 'secretary');
        if (!id && !secretary) continue;
        parsed.push({ id: id, name: Wire.text(row, 'name').trim(), secretary: secretary });
      }
      this.directions = parsed;
    } catch (_) {
      // Optional enrichment; rows still resolve direction metadata from todo fields.
    }
  }

  async save(): Promise<boolean> {
    if (this.selected.scheduleOnly || (this.selected.id && this.rejectGoneTarget(this.selected))) return false;
    const title = this.titleDraft.trim();
    if (!title) { this.error = 'todo_title_required'; return false; }
    const todo = this.selected, manager = this.managerId;
    const creating = !todo.id;
    const owner = this.capture(creating ? undefined : todo);
    if (!owner) { this.error = 'offline'; return false; }
    const body = Wire.payload(['title', 'notes'], [title, this.notesDraft]);
    if (creating && Number.isFinite(todo.due)) {
      if (todo.dueAt) body['due_at']=todo.dueAt;
      else if (todo.dueDate) body['due_date']=todo.dueDate;
    }
    const result = await this.write(itemWrite(owner, creating ? 'POST' : 'PATCH', todo.id, body), creating ? undefined : todo);
    if (!result || !this.owns(owner, !creating)) return false;
    const data = this.itemWriteData(result, owner, todo.id);
    if (!Wire.text(data, 'id')) { this.error = 'failed'; return false; }
    const updated = this.upsert(data, manager);
    this.recordOutOfScopeIfNeeded(updated);
    this.selected = updated;
    this.editorOpen = false;
    this.titleDraft = updated.title;
    this.notesDraft = updated.notes;
    this.draftReady = true;
    this.cancelSelectedDraftTimer();
    this.draftDirty = false;
    await this.draftWrites;
    try { await this.clearDraft(owner, todo, title, this.notesDraft); } catch (_) { this.error = 'draft_save_failed'; }
    return true;
  }

  openTaskStart(recovery:TaskStartRecovery, visible:()=>boolean):void {
    const todo=this.selected, owner=this.capture(todo);
    recovery.close();
    if (!owner || owner.source === 'personal_todos' || !todo.id || !todo.origin || (this.initialRow?.group && this.initialRow.group!==owner.client.profile.id) ||
      (!todo.startError && todo.agents.length)) return;
    const current=():boolean=>visible() && this.owns(owner) && !this.targetGone;
    recovery.openTodo(owner.client,()=>this.selected.data(),current,()=>current() && this.detailEditable(),async()=>{
      if (current()) await this.refresh();
    });
  }

  detailEditable(): boolean {
    const todo=this.selected, data=todo.data();
    return !!todo.id && !!this.capture(todo) && (!this.usesPersonalTodos() || this.draftReady) && !this.targetGone && !this.detailReadOnly &&
      !Wire.bool(data,'read_only',Wire.bool(data,'readonly')) && (!Wire.has(data,'can_write') || Wire.bool(data,'can_write'));
  }

  async loadDetailProjects(): Promise<void> {
    if (this.usesPersonalTodos()) return;
    const todo=this.selected, owner=this.capture(todo);
    if (!todo.id || !owner) return;
    try {
      const rows=await owner.repo.knowledge('projects');
      if (!this.owns(owner)) return;
      this.detailProjects=rows.filter((row: ResourceRow) => (!row.manager || row.manager===owner.managerId) &&
        !Wire.text(row.data(),'extra').endsWith('ignored'));
    } catch (_) { if (this.owns(owner)) this.detailProjects=this.projects; }
  }

  async updateInlineDetail(todo: TodoWorkspaceItem, body: Record<string,Object>): Promise<boolean> {
    const owner=this.capture(todo), keys=Object.keys(body);
    if (!owner || !this.owns(owner) || !this.detailEditable() || this.saving || !keys.length ||
      !keys.every((key:string) => ['title','due_at','due_date','remind_at','priority','project'].includes(key))) return false;
    if (owner.source === 'personal_todos' && (keys.includes('project') || (todo.scheduleOnly && keys.includes('title')))) return false;
    const result=await this.write(itemWrite(owner, 'PATCH', todo.id, body),todo,false,():boolean => this.detailEditable());
    if (!this.owns(owner)) return false;
    if (!result) { if (this.error==='permission_denied') this.detailReadOnly=true; return false; }
    let data: Record<string, Object>;
    if (owner.source === 'core_tasks') {
      // Core TaskWritten is narrow for non-v2 managers; confirm the field set via the rich
      // detail read before accepting the inline edit.
      const confirmed = await this.confirmCoreTaskWrite(owner, todo.id, body, result);
      if (!confirmed) { this.error='todo_detail_unsupported'; return false; }
      data = confirmed;
    } else {
      data = this.itemWriteData(result, owner, todo.id);
    }
    if (Wire.text(data,'id')!==todo.id || Wire.text(data,'manager',owner.managerId)!==owner.managerId) { this.error='request_updated'; return false; }
    const updated=this.upsert(data,owner.managerId);
    this.recordOutOfScopeIfNeeded(updated);
    if (!this.editorOpen && this.titleDraft===todo.title) this.titleDraft=updated.title;
    if (owner.source !== 'core_tasks' && !todoDetailPatchAccepted(body,data)) { this.error='todo_detail_unsupported'; return false; }
    return true;
  }

  private clearSeenActions():void {
    this.seenPreview=undefined; this.seenUndo=undefined; this.seenRequest=undefined;
  }

  supportsSeen():boolean { return !this.usesPersonalTodos() && !!this.ownerClient?.features.includes('todo_seen'); }

  showsSeenOnMember(todo:TodoWorkspaceItem):boolean {
    return this.supportsSeen() && phoneTodoSeenCanFile(todo) && this.seenPlacement(todo).section==='just_done';
  }

  private seenPlacement(todo:TodoWorkspaceItem):TodoPhonePlacement {
    const superseded=!!todo.startError && todo.isDone() && relatedTodoMembers(this.items,todo).some((row:TodoWorkspaceItem)=>row.isDone() && !row.startError);
    return new TodoPhoneSections(this.sessions,Date.now()).place(todo,superseded);
  }

  markSeen(todo:TodoWorkspaceItem, opened:boolean=false):Promise<boolean> {
    if (!this.supportsSeen() || this.saving || this.seenRequest || !this.items.includes(todo) || !this.capture(todo)) return Promise.resolve(false);
    const place=this.seenPlacement(todo);
    if (place.section!=='just_done' || !opened && !phoneTodoSeenCanFile(todo)) return Promise.resolve(false);
    const change:TodoSeenChange={id:todo.id,manager:todo.manager || this.managerId,
      stamp:new Date(Math.max(Date.now(),place.last)).toISOString(),otherOpen:todo.kind==='concern' && !todo.isDone()};
    this.seenPreview=change;
    this.seenUndo=opened ? undefined : change;
    const work:Promise<boolean>=this.sendSeen(todo,change,true,opened).finally(()=>{
      if (this.seenRequest===work) this.seenRequest=undefined;
    });
    this.seenRequest=work;
    return work;
  }

  async undoSeen():Promise<boolean> {
    const previous=this.seenUndo;
    if (!previous) return false;
    if (this.seenRequest) await this.seenRequest;
    if (this.seenUndo!==previous || this.saving || !this.supportsSeen()) return false;
    const todo=this.items.find((row:TodoWorkspaceItem)=>row.id===previous.id && (row.manager || this.managerId)===previous.manager);
    if (!todo || Wire.text(todo.data(),'seen_at')!==previous.stamp) { this.seenUndo=undefined; this.error='request_updated'; return false; }
    this.seenUndo=undefined;
    const change:TodoSeenChange={id:previous.id,manager:previous.manager,stamp:'',otherOpen:previous.otherOpen};
    this.seenPreview=change;
    return this.sendSeen(todo,change,false,false,previous.stamp);
  }

  private async sendSeen(todo:TodoWorkspaceItem,change:TodoSeenChange,mark:boolean,opened:boolean,previousStamp:string=''):Promise<boolean> {
    const owner=this.capture(todo);
    let accepted=false;
    try {
      if (!owner) return false;
      const current=():TodoWorkspaceItem|undefined=>this.items.find((row:TodoWorkspaceItem)=>row.id===change.id && (row.manager || owner.managerId)===change.manager);
      const admit=():boolean=>{
        const row=current();
        return !!row && this.supportsSeen() && (mark ? this.seenPlacement(row).section==='just_done' &&
          (opened || phoneTodoSeenCanFile(row)) : Wire.text(row.data(),'seen_at')===previousStamp);
      };
      // Wave 1 (#34278): seen is dual-registered at /tasks/{id}/seen (Core write API); carry the
      // owning manager explicitly. The /tasks ack is {"task":…} while legacy answers {"todo":…}.
      const path='/api/v1/tasks/'+pathPart(todo.id)+'/seen'+managerQuery(change.manager);
      const result=await this.write({ path, method: mark ? 'PUT' : 'DELETE' },todo,!opened,admit);
      const row=current();
      if (!result || !row || !this.owns(owner,opened)) return false;
      const ack = taskAckRow(result) || {};
      const stamp = Wire.text(ack,'seen_at');
      if (Wire.text(ack,'id')!==todo.id || Wire.text(ack,'manager',change.manager)!==change.manager ||
        (mark ? !Number.isFinite(Date.parse(stamp)) : !!stamp)) { this.error='request_updated'; return false; }
      // The acknowledgement can omit list-only fields such as the open ask.
      const data=row.data(); data['seen_at']=stamp;
      change.stamp=stamp;
      this.invalidateListReads();
      this.upsert(data,change.manager);
      accepted=true;
      return true;
    } finally {
      if (this.seenPreview===change) {
        this.seenPreview=undefined;
        if (this.seenUndo===change && !accepted) this.seenUndo=undefined;
      }
    }
  }

  async setDone(todo: TodoWorkspaceItem, done: boolean, listRow:boolean=false): Promise<boolean> {
    if (!todo.id || todo.scheduleOnly || this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner) { this.error = 'offline'; return false; }
    const result = await this.write(itemWrite(owner, 'PATCH', todo.id, Wire.payload(['done'], [done])), todo,listRow);
    if (!result || !this.owns(owner,!listRow)) return false;
    const data = this.itemWriteData(result, owner, todo.id);
    if (Wire.text(data,'id') !== todo.id || Wire.text(data,'manager') && Wire.text(data,'manager') !== (todo.manager || owner.managerId)) { this.error = 'failed'; return false; }
    this.upsert(data, todo.manager || this.managerId);
    return true;
  }

  async markPersonalTodo(todo: TodoWorkspaceItem, mark: 'someday' | 'active' | 'restored'): Promise<boolean> {
    const owner = this.capture(todo);
    if (!owner || owner.source !== 'personal_todos' || !todo.id || !this.detailEditable()) return false;
    const request = mark === 'restored' ? buildPersonalTodoRestoreRequest(owner.managerId, todo.id)
      : buildPersonalTodoSomedayRequest(owner.managerId, todo.id, mark === 'someday');
    const result = await this.write(request, todo);
    if (!result || !this.owns(owner)) return false;
    const item = this.itemWriteData(result, owner, todo.id);
    if (!Wire.text(item, 'id')) { this.error = 'failed'; return false; }
    this.upsert(item, owner.managerId);
    return true;
  }

  async delegateToCoreTask(todo: TodoWorkspaceItem, listRow: boolean): Promise<PersonalTodoDelegation | undefined> {
    const owner = this.capture(todo);
    if (!owner || owner.source !== 'personal_todos' || !todo.id || todo.scheduleOnly || todo.isDone()) return undefined;
    const result = await this.write(buildPersonalTodoDelegateRequest(owner.managerId, todo.id), todo, listRow);
    if (!result || !this.owns(owner, !listRow)) return undefined;
    try { return parsePersonalTodoDelegation(result, owner.managerId); }
    catch (_) { this.error = 'failed'; return undefined; }
  }

  async remove(todo: TodoWorkspaceItem, listRow: boolean = false): Promise<boolean> {
    if (todo.scheduleOnly || this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner) { this.error = 'offline'; return false; }
    const result = await this.write(itemWrite(owner, 'DELETE', todo.id), todo, listRow);
    if (!result || !this.owns(owner, !listRow)) return false;
    const targetManager = todo.manager || owner.managerId;
    this.items = this.items.filter((item: TodoWorkspaceItem) =>
      item.id !== todo.id || (item.manager || owner.managerId) !== targetManager
    );
    if (this.boardDue) {
      this.boardDue = {
        groups: (this.boardDue.groups || []).map((group: TodoBoardDueGroup): TodoBoardDueGroup => {
          const filteredIds = (group.todo_ids || []).filter((id: TodoID) => String(id) !== todo.id);
          const removedCount = (group.todo_ids || []).length - filteredIds.length;
          return {
            key: group.key,
            total_count: Math.max(0, group.total_count - removedCount),
            visible_count: Math.max(0, group.visible_count - removedCount),
            todo_ids: filteredIds
          };
        }),
        next_boundary: this.boardDue.next_boundary,
        zone: this.boardDue.zone
      };
    }
    if (this.selected.id === todo.id) this.selected = new TodoWorkspaceItem();
    this.targetGone = false;
    if (this.initialRow?.id === todo.id && (!this.initialRow.manager || this.initialRow.manager === targetManager))
      this.initialRow = undefined;
    this.refreshAfterMutation();
    return true;
  }

  async commitBatchDelete(todos: readonly TodoWorkspaceItem[]): Promise<BatchDeleteResult> {
    const owner = this.capture(undefined);
    if (!owner) {
      this.releaseBatchDelete(todos);
      this.error = 'offline';
      return { deleted: 0, failed: todos.length, aborted: false, lastError: 'offline' };
    }
    let deleted = 0;
    let failed = 0;
    let aborted = false;
    let lastError = '';
    for (let i = 0; i < todos.length; i++) {
      const todo = todos[i];
      if (!this.active || !this.ownsScope(owner)) {
        aborted = true;
        this.releaseBatchDelete(todos.slice(i));
        break;
      }
      const stillPresent = this.items.find((item: TodoWorkspaceItem) =>
        item.id === todo.id && (item.manager || this.managerId) === (todo.manager || this.managerId)
      );
      if (!stillPresent) {
        this.releaseBatchDelete([todo]);
        deleted++;
        continue;
      }
      const ok = await this.remove(stillPresent, true);
      this.releaseBatchDelete([stillPresent]);
      if (ok) {
        deleted++;
      } else {
        failed++;
        if (this.error) lastError = this.error;
      }
    }
    return { deleted, failed, aborted, lastError };
  }

  static async commitDetachedBatchDelete(
    owner: TodoDetachedOwner,
    targets: readonly TodoBatchTargetRef[]
  ): Promise<BatchDeleteResult> {
    let deleted = 0;
    let failed = 0;
    let aborted = false;
    let lastError = '';
    for (const target of targets) {
      if (!TodoWorkspace.ownsDetachedOwner(owner)) {
        aborted = true;
        break;
      }
      if (target.manager && target.manager !== owner.managerId) { aborted = true; break; }
      const request = itemWrite(owner, 'DELETE', target.id);
      if (owner.client.operationBlocked(request.path)) {
        failed++;
        lastError = 'todo_write_pending';
        continue;
      }
      try {
        const admit = (): boolean => TodoWorkspace.ownsDetachedOwner(owner);
        if (owner.source === 'personal_todos') await owner.repo.callPersonalTodo(request as PersonalTodoRequest, admit);
        else await owner.repo.call(request.path, request.method, Wire.payload([], []), '', admit);
        deleted++;
      } catch (failure) {
        if (!TodoWorkspace.ownsDetachedOwner(owner)) {
          aborted = true;
          break;
        }
        failed++;
        lastError = TodoWorkspace.errorCodeOf(failure as Error);
      }
    }
    return { deleted, failed, aborted, lastError };
  }

  async linkAgent(todo: TodoWorkspaceItem, session: ResourceRow): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    if (this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner) { this.error = 'offline'; return false; }
    if (todo.isDone()) { this.error = 'request_updated'; return false; }
    const machine = session.machine || Wire.text(session.data(), 'machine_id');
    const sessionId = session.session || Wire.text(session.data(), 'session_id') || session.id;
    if (!this.eligibleMachine(machine) || !machine || !sessionId) { this.error = 'todo_agent_unavailable'; return false; }
    const path = '/api/v1/tasks/' + pathPart(todo.id) + '/agents/' + pathPart(machine) + '/' + pathPart(sessionId) + managerQuery(todo.manager || this.managerId);
    const result = await this.write({ path, method: 'PUT' }, todo);
    if (!result || !this.owns(owner)) return false;
    const data = session.data();
    const agent = new TodoWorkspaceAgent(Wire.payload(['machine_id', 'session_id', 'title', 'cwd', 'agent', 'source', 'linked_at'],
      [machine, sessionId, session.title, Wire.text(data, 'cwd', session.path), Wire.text(data, 'agent'), 'manual', new Date().toISOString()]));
    const next = updateRecord(todo, Wire.payload(['agents'], [todo.agents.filter((item: TodoWorkspaceAgent) =>
      !(item.machineId === machine && item.sessionId === sessionId)).concat([agent]).map((item: TodoWorkspaceAgent) => Wire.parse(item.raw))]), todo.manager || this.managerId);
    this.replace(next);
    this.recordOutOfScopeIfNeeded(next);
    return true;
  }

  async unlinkAgent(todo: TodoWorkspaceItem, agent: TodoWorkspaceAgent): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    if (this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner || !agent.isActive()) { this.error = 'request_updated'; return false; }
    const path = '/api/v1/tasks/' + pathPart(todo.id) + '/agents/' + pathPart(agent.machineId) + '/' + pathPart(agent.sessionId) + managerQuery(todo.manager || this.managerId);
    const result = await this.write({ path, method: 'DELETE' }, todo);
    if (!result || !this.owns(owner)) return false;
    const now = new Date().toISOString();
    const agents = todo.agents.map((item: TodoWorkspaceAgent) => {
      const data = Wire.parse(item.raw);
      if (item.machineId === agent.machineId && item.sessionId === agent.sessionId) {
        data['released_at'] = now; data['dismissed_at'] = now;
      }
      return data;
    });
    this.replace(updateRecord(todo, Wire.payload(['agents'], [agents]), todo.manager || this.managerId));
    return true;
  }

  async linkSpace(todo: TodoWorkspaceItem, choice: TodoWorkspaceSpaceChoice): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    if (this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner) { this.error = 'offline'; return false; }
    if (todo.isDone()) { this.error = 'request_updated'; return false; }
    if (!this.eligibleMachine(choice.machineId) || !choice.space) { this.error = 'todo_project_unavailable'; return false; }
    const path = '/api/v1/tasks/' + pathPart(todo.id) + '/spaces/' + pathPart(choice.machineId) + '/' + pathPart(choice.space) + managerQuery(todo.manager || this.managerId);
    const result = await this.write({ path, method: 'PUT' }, todo);
    if (!result || !this.owns(owner)) return false;
    const spaces = todo.spaces.filter((item: TodoWorkspaceSpace) => !(item.machineId === choice.machineId && item.space === choice.space))
      .map((item: TodoWorkspaceSpace): Record<string, Object> => Wire.payload(['machine_id', 'space', 'linked_at'], [item.machineId, item.space, item.linkedAt]));
    spaces.push(Wire.payload(['machine_id', 'space', 'linked_at'], [choice.machineId, choice.space, new Date().toISOString()]));
    this.replace(updateRecord(todo, Wire.payload(['spaces'], [spaces]), todo.manager || this.managerId));
    return true;
  }

  async unlinkSpace(todo: TodoWorkspaceItem, space: TodoWorkspaceSpace): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    if (this.rejectGoneTarget(todo)) return false;
    const owner = this.capture(todo);
    if (!owner || !todo.spaces.some((item: TodoWorkspaceSpace) => item.machineId === space.machineId && item.space === space.space)) {
      this.error = 'request_updated'; return false;
    }
    const path = '/api/v1/tasks/' + pathPart(todo.id) + '/spaces/' + pathPart(space.machineId) + '/' + pathPart(space.space) + managerQuery(todo.manager || this.managerId);
    const result = await this.write({ path, method: 'DELETE' }, todo);
    if (!result || !this.owns(owner)) return false;
    const spaces = todo.spaces.filter((item: TodoWorkspaceSpace) => !(item.machineId === space.machineId && item.space === space.space))
      .map((item: TodoWorkspaceSpace): Record<string, Object> => Wire.payload(['machine_id', 'space', 'linked_at'], [item.machineId, item.space, item.linkedAt]));
    const agents = todo.agents.filter((item: TodoWorkspaceAgent) => !(item.source === 'space' && item.via === space.machineId + '/' + space.space))
      .map((item: TodoWorkspaceAgent): Record<string, Object> => Wire.parse(item.raw));
    this.replace(updateRecord(todo, Wire.payload(['spaces', 'agents'], [spaces, agents]), todo.manager || this.managerId));
    return true;
  }

  private eligibleMachine(machineId: string): boolean {
    const machine = this.machines.find((row: ResourceRow) => row.id === machineId && row.manager === this.managerId);
    if (!machine) return false;
    const data = machine.data();
    const trust = Wire.text(data, 'trust');
    return Wire.bool(data, 'online', false) && trust !== 'pending' && trust !== 'removed' && trust !== 'revoked' &&
      !Wire.bool(data, 'pending_confirm') && !Wire.bool(data, 'pending');
  }

  candidateSessions(todo: TodoWorkspaceItem = this.selected): ResourceRow[] {
    if (this.usesPersonalTodos()) return [];
    return this.sessions.filter((row: ResourceRow) => {
      const machine = row.machine || Wire.text(row.data(), 'machine_id');
      const session = row.session || Wire.text(row.data(), 'session_id') || row.id;
      return !Wire.bool(row.data(), 'assistant') && !!machine && !!session && this.eligibleMachine(machine) &&
        !todo.agents.some((agent: TodoWorkspaceAgent) => agent.machineId === machine && agent.sessionId === session && agent.isActive());
    });
  }

  spaceChoices(todo: TodoWorkspaceItem = this.selected): TodoWorkspaceSpaceChoice[] {
    if (this.usesPersonalTodos()) return [];
    const choices: TodoWorkspaceSpaceChoice[] = [];
    for (const session of this.sessions) {
      const machineId = session.machine || Wire.text(session.data(), 'machine_id');
      const machine = this.machines.find((row: ResourceRow) => row.id === machineId);
      const data = session.data();
      const space = Wire.text(data, 'space_name', Wire.text(data, 'space_id'));
      if (!machineId || !space || !this.eligibleMachine(machineId)) continue;
      if (todo.spaces.some((item: TodoWorkspaceSpace) => item.machineId === machineId && item.space === space)) continue;
      const label = (machine?.title || machineId) + ' · ' + space;
      if (!choices.some((item: TodoWorkspaceSpaceChoice) => item.machineId === machineId && item.space === space))
        choices.push(new TodoWorkspaceSpaceChoice(machineId, space, label));
    }
    return choices;
  }

  machineName(machineId: string, manager?: string): string {
    const named = this.machines.find((row: ResourceRow) => row.id === machineId && (manager === undefined || row.manager === manager)) ||
      this.machines.find((row: ResourceRow) => row.id === machineId && !row.manager);
    return named?.title || machineId;
  }

  agentSession(agent: TodoWorkspaceAgent): ResourceRow {
    const existing = todoAgentSession(this.selected.activeAgents(), this.sessions, agent);
    if (existing) return existing;
    const row = new ResourceRow(agent.sessionId, agent.title, 'session');
    row.manager = this.managerId; row.machine = agent.machineId; row.session = agent.sessionId; row.path = agent.cwd;
    row.raw = JSON.stringify(Wire.payload(['id', 'session_id', 'machine_id', 'manager', 'title', 'cwd', 'agent', 'state', 'status', 'start_error'],
      [agent.sessionId, agent.sessionId, agent.machineId, this.managerId, agent.title, agent.cwd, agent.agent, 'offline', 'offline', agent.startError]));
    return row;
  }

  agentState(agent: TodoWorkspaceAgent): string {
    const session = todoAgentSession(this.selected.activeAgents(), this.sessions, agent);
    if (!agent.isActive()) return 'followup';
    if (!session) return 'followup';
    return session.state || Wire.text(session.data(), 'state', Wire.text(session.data(), 'status')) || 'followup';
  }

  state(todo: TodoWorkspaceItem): string {
    const own = todoWorkspaceStatus(todo, this.sessions);
    if (own === 'not_started' && !todo.isDone()) {
      const rolled = activeSubtaskWorkspaceStatus(todo.id, this.items, this.sessions);
      if (rolled) return rolled;
    }
    return own;
  }

  hasActiveSubtasks(todo: TodoWorkspaceItem): boolean {
    return !todo.isDone() && (todo.hasActiveStepView() || !!activeSubtaskWorkspaceStatus(todo.id, this.items, this.sessions));
  }

  subtasksFor(todo: TodoWorkspaceItem = this.selected): TodoWorkspaceItem[] {
    if (!todo.id) return [];
    const manager = todo.manager || this.managerId;
    const out: TodoWorkspaceItem[] = [];
    for (const item of this.items) {
      if (!item.id || item.id === todo.id || item.id.startsWith('todo_od_')) continue;
      if (item.partOf.trim() !== todo.id) continue;
      if (manager && item.manager && item.manager !== manager) continue;
      out.push(item);
    }
    const rankOf = (child: TodoWorkspaceItem): number => {
      if (child.isDone()) return 4;
      const st = todoWorkspaceStatus(child, this.sessions);
      if (st === 'working') return 0;
      if (this.subtaskWaiting(child)) return 1;
      if (child.startError) return 2;
      return 3;
    };
    out.sort((a: TodoWorkspaceItem, b: TodoWorkspaceItem) => {
      const d = Number(a.isDone()) - Number(b.isDone());
      if (d !== 0) return d;
      const r = rankOf(a) - rankOf(b);
      if (r !== 0) return r;
      return compareTodoRecent(a, b);
    });
    return out;
  }

  subtaskWaiting(todo: TodoWorkspaceItem): boolean {
    if (todo.isDone()) return false;
    const st = todoWorkspaceStatus(todo, this.sessions);
    if (st === 'working' || st === 'needs_you') return false;
    return todo.wait !== undefined || (todo.hubView !== undefined && todo.hubView.section === 'waiting');
  }

  directionKey(todo: TodoWorkspaceItem): string {
    const id = (todo.effectiveDirectionId || todo.directionId || '').trim();
    if (!id) return 'uncategorized';
    const match = this.directions.find((d: TodoDirectionNode) => d.id === id);
    if (match && match.secretary) return 'secretary';
    return 'dir:' + id;
  }

  directionTitle(todo: TodoWorkspaceItem): string {
    const id = (todo.effectiveDirectionId || todo.directionId || '').trim();
    if (!id) return 'todo_direction_uncategorized';
    const treeNode = this.directions.find((d: TodoDirectionNode) => d.id === id);
    if (treeNode && treeNode.name) return treeNode.name;
    if (todo.effectiveDirectionName.trim()) return todo.effectiveDirectionName.trim();
    const conv = this.conversations.find((row: ResourceRow) => row.id === id);
    if (conv && conv.title) return conv.title;
    return id;
  }

  stateLabelKey(todo: TodoWorkspaceItem): string { return 'todo_state_' + this.state(todo); }

  projectTitle(todo: TodoWorkspaceItem): string {
    if (!todo.project) return '';
    const project = this.projects.find((row: ResourceRow) => row.id === todo.project);
    return project?.title || todo.project;
  }

  threadTitle(todo: TodoWorkspaceItem): string { return Wire.text(todo.thread, 'title') || Wire.text(todo.thread, 'thread_id'); }

  searchMatches(todo: TodoWorkspaceItem, query: string): boolean {
    const needle = query.trim().toLocaleLowerCase();
    if (!needle) return true;
    if (matchesPersonalTodoSearch({
      title: todo.title,
      notes: todo.notes,
      section: todo.section,
      steps: todo.steps
    }, query)) {
      return true;
    }
    const values: string[] = [todo.project, this.projectTitle(todo),
      Wire.text(todo.thread, 'title'), Wire.text(todo.source, 'channel'),
      todo.wait?.waiting_on || '', todo.wait?.reason || '', todo.wait?.step || ''];
    todo.agents.forEach((agent: TodoWorkspaceAgent) => values.push(agent.title, agent.cwd));
    todo.spaces.forEach((space: TodoWorkspaceSpace) => values.push(space.space, this.machineName(space.machineId)));
    return values.some((value: string) => value.toLocaleLowerCase().includes(needle));
  }

  private phonePlacements(now:number,triage:TodoPhoneSections=new TodoPhoneSections(this.sessions,now)):Map<TodoWorkspaceItem,TodoPhonePlacement> {
    const placed=new Map<TodoWorkspaceItem,TodoPhonePlacement>();
    this.items.forEach((item:TodoWorkspaceItem)=>{
      const superseded=!!item.startError && item.isDone() && relatedTodoMembers(this.items,item).some((other:TodoWorkspaceItem)=>other.isDone() && !other.startError);
      const preview=this.seenPreview;
      const stamp=preview && preview.id===item.id && preview.manager===(item.manager || this.managerId) ? preview.stamp : undefined;
      const placement = triage.place(item, superseded, stamp);
      if (this.usesPersonalTodos() && item.isSomeday(now)) {
        placed.set(item, { section: 'shelved', last: placement.last, superseded: false, awaitingReview: false });
      } else {
        placed.set(item, placement);
      }
    });
    return placed;
  }

  private groupsFor(visible: TodoWorkspaceItem[],directory:TodoPhoneSections,phone?:Map<TodoWorkspaceItem,TodoPhonePlacement>): TodoWorkspaceGroup[] {
    const remaining: Set<TodoWorkspaceItem> = new Set(visible);
    const groups: TodoWorkspaceGroup[] = [];
    for (const todo of visible) {
      if (!remaining.has(todo)) continue;
      const members = relatedTodoMembers(visible,todo).filter((item:TodoWorkspaceItem)=>remaining.has(item));
      const sorted = phone ? members.slice().sort((a:TodoWorkspaceItem,b:TodoWorkspaceItem)=>{
        const left=phone.get(a)!,right=phone.get(b)!;
        return TODO_PHONE_SECTIONS.indexOf(left.section)-TODO_PHONE_SECTIONS.indexOf(right.section) ||
          Number(left.superseded)-Number(right.superseded) || right.last-left.last || a.id.localeCompare(b.id);
      }) : groupLead(members,this.sessions);
      sorted.forEach((item:TodoWorkspaceItem)=>remaining.delete(item));
      const group = new TodoWorkspaceGroup(sorted.map((item: TodoWorkspaceItem) => item.id).sort().join('|'), '',
        this.state(sorted[0] || todo), sorted);
      group.phone = directory.rowContext(group.lead,phone?.get(group.lead));
      groups.push(group);
    }
    return groups;
  }

  hubSection(item: TodoWorkspaceItem, now: number): string {
    if (item.hubView) return item.hubView.section;
    const local = this.state(item);
    if (local === 'needs_you' || local === 'working' || local === 'waiting') return local;
    if (local === 'checking') return 'just_finished';
    if (local === 'done') {
      const closed = Date.parse(item.doneAt), seen = Date.parse(Wire.text(item.data(), 'seen_at'));
      return Number.isFinite(closed) && now - closed < 86400000 && !(seen >= closed) ? 'just_finished' : 'done';
    }
    return local === 'followup' && (item.prUrl || Wire.text(item.delivery, 'state') === 'pr') ? 'waiting' : 'todo';
  }

  hubCalm(): boolean {
    const counts = this.hubCounts;
    if (!counts || !counts.sections.get('todo')) return false;
    // A plain list of reminders needs neither the section header nor the bar.
    // Keep Done reachable on a device that also holds older, closed tasks.
    return TODO_HUB_SECTIONS.every((key: string) => key === 'todo' || counts.sections.get(key) === 0);
  }

  private hubSections(visible: TodoWorkspaceItem[], now: number): TodoWorkspaceSection[] {
    const grouped = new Map<string, TodoWorkspaceGroup[]>();
    const open = new Set<string>();
    this.items.forEach((item: TodoWorkspaceItem) => {
      if (item.hubView ? item.hubView.phase !== 'done' : !item.isDone() || !!item.startError) open.add(JSON.stringify([item.manager, item.id]));
    });
    const searching = !!this.search.trim();
    const choice = searching || this.hubCalm() ? 'all' : this.hubChoice;
    const fallbackRanks = new Map<string, number>();
    const nextRank = new Map<string, number>();
    for (const item of visible.slice().sort(compareTodoRecent)) {
      const identity = JSON.stringify([item.manager, item.id]);
      if (!searching && item.partOf && item.partOf !== item.id && open.has(JSON.stringify([item.manager, item.partOf]))) continue;
      const key = this.hubSection(item, now);
      if (!todoHubChoiceIncludes(choice, key)) continue;
      if (!item.hubView) {
        const group = JSON.stringify([item.manager, key]);
        const rank = nextRank.get(group) || 0;
        fallbackRanks.set(identity, rank);
        nextRank.set(group, rank + 1);
      }
      if (!grouped.has(key)) grouped.set(key, []);
      grouped.get(key)?.push(new TodoWorkspaceGroup(identity, '', key, [item]));
    }
    const rank = (group: TodoWorkspaceGroup): number => group.lead.hubView?.rank ?? fallbackRanks.get(group.key) ?? 0;
    const order = (item: TodoWorkspaceItem): number => {
      if (this.order === 'due') return Number.isFinite(item.dueBy) ? item.dueBy : Number.MAX_SAFE_INTEGER;
      if (this.order === 'priority') return item.priority === 'high' ? 0 : item.priority === 'low' ? 2 : 1;
      return 0;
    };
    const sections: TodoWorkspaceSection[] = [];
    TODO_HUB_SECTIONS.forEach((key: string) => {
      const groups = grouped.get(key);
      if (!groups) return;
      groups.sort((a: TodoWorkspaceGroup, b: TodoWorkspaceGroup) => order(a.lead) - order(b.lead) || rank(a) - rank(b) ||
        a.lead.manager.localeCompare(b.lead.manager) || a.lead.id.localeCompare(b.lead.id));
      sections.push(new TodoWorkspaceSection(key, todoHubLabel(key), groups));
    });
    return sections;
  }

  hiddenWaiting(now:number, firstWeekday:number): number {
    if (this.dueFilter === 'all') return 0;
    const phone=this.effectiveGroup()==='hub' ? undefined : this.phonePlacements(now);
    const hidden = new Set<string>();
    this.scopedItems().forEach((item: TodoWorkspaceItem) => {
      if (this.searchMatches(item,this.search) && !todoMatchesDue(item,this.dueFilter,now,firstWeekday) &&
        (phone ? phone.get(item)!.section : this.hubSection(item,now))==='needs_you') hidden.add(JSON.stringify([item.manager,item.id]));
    });
    return hidden.size;
  }

  private toDueBucketMeta(items: readonly TodoWorkspaceItem[], now: number): DueBucketItemMeta[] {
    return items.map((item: TodoWorkspaceItem): DueBucketItemMeta => {
      const atMs = item.dueAt ? Date.parse(item.dueAt) : Number.NaN;
      const dayMs = item.dueDate ? dayFromKey(item.dueDate) : Number.NaN;
      const atDayMs = Number.isFinite(atMs)
        ? new Date(new Date(atMs).getFullYear(), new Date(atMs).getMonth(), new Date(atMs).getDate()).getTime()
        : dayMs;
      const allDay = !Number.isFinite(atMs) && Number.isFinite(dayMs);
      const endMs = Number.isFinite(atMs)
        ? atMs
        : (Number.isFinite(dayMs) ? new Date(dayMs).setHours(23, 59, 59, 999) + 1 : Number.NaN);
      const raw = item.data();
      const cancelled = isTodoCancelled(item);
      const somedayUntilRaw = Wire.text(raw, 'someday_until').trim();
      const somedayUntilMs = somedayUntilRaw ? Date.parse(somedayUntilRaw) : Number.NaN;
      const activeSomedayUntil = Number.isFinite(somedayUntilMs) && somedayUntilMs > now;
      const someday = cancelled ||
        item.hubView?.section === 'someday' ||
        item.hubView?.phase === 'someday' ||
        item.hubView?.phase === 'done' ||
        Wire.bool(raw, 'someday') ||
        activeSomedayUntil;
      return {
        id: item.id,
        hasDue: !!item.dueAt || !!item.dueDate,
        done: item.isDone() || cancelled,
        failedStart: !!item.startError,
        someday,
        allDay,
        dueDayMs: atDayMs,
        dueAtMs: Number.isFinite(atMs) ? atMs : dayMs,
        dueEndMs: endMs
      };
    });
  }

  private visibleForList(now: number, firstWeekday: number): TodoWorkspaceItem[] {
    const searching = !!this.search.trim();
    return this.scopedItems().filter((item: TodoWorkspaceItem) => this.searchMatches(item, this.search) &&
      (todoMatchesDue(item, this.dueFilter, now, firstWeekday) || (searching && item.isDone() && !item.startError)));
  }

  private projectDueOutcome(visible: readonly TodoWorkspaceItem[], now: number): DueBucketProjectionOutcome {
    const narrowed = !!this.search.trim() || this.scopeFilter !== 'all' || this.statusFilter !== 'all' ||
      this.dueFilter !== 'all' || this.heldDeleteKeys.length > 0;
    const meta = this.toDueBucketMeta(visible, now);
    if (this.boardDue) {
      const groups: DueBucketGroupInput[] = (this.boardDue.groups || []).map((group: TodoBoardDueGroup): DueBucketGroupInput => ({
        key: String(group.key || ''),
        totalCount: Number.isFinite(group.total_count) ? group.total_count : 0,
        visibleCount: Number.isFinite(group.visible_count) ? group.visible_count : 0,
        todoIds: Array.isArray(group.todo_ids) ? group.todo_ids.map((id: TodoID) => String(id)) : []
      }));
      return projectDueBuckets(groups, TODO_BOARD_DUE_KEYS, meta, narrowed);
    }
    return projectFallbackDueBuckets(meta, now);
  }

  dueUndatedCount(now: number = Date.now(), firstWeekday: number = 1): number {
    let visible = this.visibleForList(now, firstWeekday);
    if (this.statusFilter !== 'all') visible = visible.filter((item: TodoWorkspaceItem) => this.state(item) === this.statusFilter);
    return this.projectDueOutcome(visible, now).undatedCount;
  }

  personalDueSections(visible: readonly TodoWorkspaceItem[]): PersonalDueSectionResult<TodoWorkspaceItem>[] {
    if (!this.boardDue) return [];
    const narrowed = !!this.search.trim() || this.scopeFilter !== 'all' || this.statusFilter !== 'all' ||
      this.dueFilter !== 'all' || this.heldDeleteKeys.length > 0;
    const groups: DueBucketGroupInput[] = (this.boardDue.groups || []).map((group: TodoBoardDueGroup): DueBucketGroupInput => ({
      key: String(group.key || ''),
      totalCount: Number.isFinite(group.total_count) ? group.total_count : 0,
      visibleCount: Number.isFinite(group.visible_count) ? group.visible_count : 0,
      todoIds: Array.isArray(group.todo_ids) ? group.todo_ids.map((id: TodoID) => String(id)) : []
    }));
    return projectPersonalDueSections(groups, visible, narrowed);
  }

  dueSections(visible: TodoWorkspaceItem[], now: number = Date.now()): TodoWorkspaceSection[] {
    const directory = new TodoPhoneSections(this.sessions, now);
    const placements = this.phonePlacements(now, directory);
    const drawn = new Set<string>();
    const sections: TodoWorkspaceSection[] = [];
    const groups = this.boardDue ? (this.boardDue.groups || []) : [];
    const hasOnlyPersonalKeys = groups.length > 0 && groups.every((g: TodoBoardDueGroup) =>
      PERSONAL_TODOS_DUE_KEYS.includes(String(g.key || '')));
    if (this.boardDue && hasOnlyPersonalKeys) {
      for (const personal of this.personalDueSections(visible)) {
        const rows: TodoWorkspaceGroup[] = [];
        for (const item of personal.items) {
          drawn.add(item.id);
          const identity = JSON.stringify([item.manager || this.managerId, item.id]);
          const group = new TodoWorkspaceGroup(identity, '', this.state(item), [item]);
          group.phone = directory.rowContext(item, placements.get(item));
          rows.push(group);
        }
        if (rows.length > 0) {
          sections.push(new TodoWorkspaceSection(personal.key, personal.titleKey, rows, personal.count));
        }
      }
    } else {
      const outcome = this.projectDueOutcome(visible, now);
      const byId = new Map<string, TodoWorkspaceItem>();
      for (const item of visible) {
        if (item.id && !byId.has(item.id)) byId.set(item.id, item);
      }

      for (const bucket of outcome.buckets) {
        const rows: TodoWorkspaceGroup[] = [];
        for (const id of bucket.ids) {
          const item = byId.get(id);
          if (!item) continue;
          drawn.add(id);
          const identity = JSON.stringify([item.manager || this.managerId, item.id]);
          const group = new TodoWorkspaceGroup(identity, '', this.state(item), [item]);
          group.phone = directory.rowContext(item, placements.get(item));
          rows.push(group);
        }
        if (rows.length > 0) {
          sections.push(new TodoWorkspaceSection(bucket.key, bucket.titleKey, rows, bucket.displayCount));
        }
      }
    }

    const shelvedRows: TodoWorkspaceGroup[] = [];
    const doneRows: TodoWorkspaceGroup[] = [];
    for (const item of visible) {
      if (drawn.has(item.id)) continue;
      if ((item.isDone() || isTodoCancelled(item)) && !item.startError) {
        const identity = JSON.stringify([item.manager || this.managerId, item.id]);
        const group = new TodoWorkspaceGroup(identity, '', this.state(item), [item]);
        group.phone = directory.rowContext(item, placements.get(item));
        doneRows.push(group);
      } else if (placements.get(item)?.section === 'shelved') {
        const identity = JSON.stringify([item.manager || this.managerId, item.id]);
        const group = new TodoWorkspaceGroup(identity, '', this.state(item), [item]);
        group.phone = directory.rowContext(item, placements.get(item));
        shelvedRows.push(group);
      }
    }
    if (shelvedRows.length > 0) {
      sections.push(new TodoWorkspaceSection('shelved', this.usesPersonalTodos() ? 'flow_todo_someday' : phoneTodoTitle('shelved'), shelvedRows));
    }
    if (doneRows.length > 0) {
      doneRows.sort((left: TodoWorkspaceGroup, right: TodoWorkspaceGroup) => compareTodoRecent(left.lead, right.lead));
      sections.push(new TodoWorkspaceSection('done', phoneTodoTitle('done'), doneRows));
    }
    return sections;
  }

  sections(now:number=Date.now(),firstWeekday:number=1): TodoWorkspaceSection[] {
    const searching = !!this.search.trim();
    let visible = this.visibleForList(now, firstWeekday);
    if (this.effectiveGroup() === 'hub') return this.hubSections(visible, now);
    if (this.statusFilter !== 'all') visible = visible.filter((item: TodoWorkspaceItem) => this.state(item) === this.statusFilter);
    if (this.effectiveGroup() === 'due') return this.dueSections(visible, now);
    const directory = new TodoPhoneSections(this.sessions,now);
    const phone=this.effectiveGroup()==='status' ? this.phonePlacements(now,directory) : undefined;
    const groups = this.groupsFor(visible,directory,phone);
    const grouped: Map<string, TodoWorkspaceGroup[]> = new Map();
    const titles: Map<string, string> = new Map();
    for (const group of groups) {
      let key = this.state(group.lead), title = this.stateLabelKey(group.lead);
      if (phone) {
        key=phone.get(group.lead)!.section;
        title=this.usesPersonalTodos() && key==='shelved' ? 'flow_todo_someday' : phoneTodoTitle(key);
      }
      else if (searching && group.lead.isDone() && !group.lead.startError) {
        key = 'done'; title = phoneTodoTitle('done');
      } else if (this.effectiveGroup() === 'project') {
        key = group.lead.project || 'unsorted'; title = group.lead.project ? this.projectTitle(group.lead) : 'todo_unsorted';
      } else if (this.effectiveGroup() === 'direction') {
        key = this.directionKey(group.lead);
        title = this.directionTitle(group.lead);
      } else if (this.effectiveGroup() === 'thread') {
        const chatId = Wire.text(group.lead.thread, 'chat_id'), threadId = Wire.text(group.lead.thread, 'thread_id');
        key = chatId && threadId ? JSON.stringify([Wire.text(group.lead.thread, 'channel'), chatId, threadId]) : 'unthreaded';
        title = this.threadTitle(group.lead) || 'todo_no_thread';
      }
      if (!grouped.has(key)) grouped.set(key, []);
      grouped.get(key)?.push(group);
      titles.set(key, title);
    }
    const order: string[] = Array.from(grouped.keys());
    if (phone) order.sort((left:string,right:string)=>TODO_PHONE_SECTIONS.indexOf(left)-TODO_PHONE_SECTIONS.indexOf(right));
    else order.sort((left: string, right: string) => {
      if (left === 'done' && right !== 'done') return 1;
      if (right === 'done' && left !== 'done') return -1;
      if (left === 'uncategorized' && right !== 'uncategorized') return 1;
      if (right === 'uncategorized' && left !== 'uncategorized') return -1;
      if (left === 'secretary' && right !== 'secretary') return -1;
      if (right === 'secretary' && left !== 'secretary') return 1;
      return (titles.get(left) || left).localeCompare(titles.get(right) || right);
    });
    return order.map((key: string) => {
      const rows = grouped.get(key) || [];
      const priority=(g:TodoWorkspaceGroup):number => g.members.reduce((best:number,item:TodoWorkspaceItem) => Math.min(best,item.priority === 'high' ? 0 : item.priority === 'low' ? 2 : 1),2);
      const due=(g:TodoWorkspaceGroup):number => g.members.reduce((earliest:number,item:TodoWorkspaceItem) => Number.isFinite(item.dueBy) ? Math.min(earliest,item.dueBy) : earliest,Number.MAX_SAFE_INTEGER);
      const last=(g:TodoWorkspaceGroup):number=>g.members.reduce((max:number,item:TodoWorkspaceItem)=>Math.max(max,phone?.get(item)?.last ?? Number.NEGATIVE_INFINITY),Number.NEGATIVE_INFINITY);
      rows.sort((left:TodoWorkspaceGroup,right:TodoWorkspaceGroup) => (this.order === 'priority' ? priority(left)-priority(right) : 0) ||
        (this.order !== 'recent' ? due(left)-due(right) : 0) || (phone ? last(right)-last(left) || left.lead.id.localeCompare(right.lead.id) : compareTodoRecent(left.lead,right.lead)));
      const awaitingReview=phone && key==='just_done' && rows.every((group:TodoWorkspaceGroup) =>
        group.members.every((member:TodoWorkspaceItem) => phone.get(member)?.awaitingReview === true));
      return new TodoWorkspaceSection(key, awaitingReview ? 'phone_todo_section_delivered' : titles.get(key) || key, rows);
    });
  }

  relatedTodos(todo: TodoWorkspaceItem): TodoWorkspaceItem[] { return relatedTodoMembers(this.items, todo).slice(1); }

  todoResource(todo: TodoWorkspaceItem): ResourceRow {
    const data = todo.data();
    if (this.usesPersonalTodos()) data['item_type'] = 'personal';
    const row = ResourceRow.from(data, 'todo');
    row.manager = todo.manager || this.managerId;
    return row;
  }

  sourceResource(todo: TodoWorkspaceItem): ResourceRow | undefined {
    if (todo.origin) {
      const existing = this.conversations.find((row: ResourceRow) => row.id === todo.origin);
      if (existing) return existing;
      const row = new ResourceRow(todo.origin, '', 'conversation');
      row.manager = todo.manager || this.managerId; row.session = todo.origin;
      row.raw = JSON.stringify(Wire.payload(['id', 'manager', 'source_kind'], [todo.origin, row.manager, 'assistant']));
      return row;
    }
    const source = todo.source;
    const chatId = Wire.text(source, 'chat_id'), messageId = Wire.text(source, 'message_id'), channel = Wire.text(source, 'channel');
    if (!chatId || !channel) return undefined;
    const row = new ResourceRow(chatId, Wire.text(source, 'title'), 'todo_source');
    row.manager = todo.manager || this.managerId; row.session = messageId; row.detail = channel;
    row.raw = JSON.stringify(Wire.payload(['id', 'manager', 'channel', 'chat_id', 'message_id', 'anchor', 'title'],
      [chatId, row.manager, channel, chatId, messageId, Wire.text(source, 'anchor'), Wire.text(source, 'title')]));
    return row;
  }

  threadResource(todo: TodoWorkspaceItem): ResourceRow | undefined {
    const threadId = Wire.text(todo.thread, 'thread_id'), chatId = Wire.text(todo.thread, 'chat_id');
    if (!threadId || !chatId) return undefined;
    const row = new ResourceRow(chatId, this.threadTitle(todo), 'todo_thread');
    row.manager = todo.manager || this.managerId; row.session = threadId; row.detail = Wire.text(todo.thread, 'channel');
    row.raw = JSON.stringify(JSON.parse(JSON.stringify(todo.thread)));
    return row;
  }

  projectResource(todo: TodoWorkspaceItem): ResourceRow | undefined {
    if (!todo.project) return undefined;
    const row = new ResourceRow(todo.project, this.projectTitle(todo), 'knowledge');
    row.path = 'projects'; row.manager = todo.manager || this.managerId;
    row.raw = JSON.stringify(Wire.payload(['id', 'title', 'manager'], [todo.project, row.title, row.manager]));
    return row;
  }

  lineageResources(todo: TodoWorkspaceItem, includeDerivedLineage: boolean = true): ResourceRow[] {
    if (!includeDerivedLineage) return [];
    const rows: ResourceRow[] = [];
    for (const step of todo.lineage) {
      const id = Wire.text(step, 'todo_id');
      if (!id || id === todo.id) continue;
      const row = new ResourceRow(id, Wire.text(step, 'title'), 'todo');
      row.manager = todo.manager || this.managerId; row.detail = Wire.text(step, 'why');
      row.raw = JSON.stringify(Wire.payload(['id', 'title', 'manager', 'todo_id', 'session_id', 'machine', 'why', 'continues', 'superseded_by'],
        [id, row.title, row.manager, id, Wire.text(step, 'session_id'), Wire.text(step, 'machine'), row.detail,
          Wire.text(step, 'continues'), Wire.text(step, 'superseded_by')]));
      rows.push(row);
    }
    return rows;
  }

  /** Fetches the authoritative Task Workspace v2 board projection, returning true only when a fresh projection was stored. */
  async refreshBoard(query?: KanbanBoardQuery): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    const owner = this.capture(undefined);
    if (!owner) return false;
    const rev = ++this.boardRequestRevision;
    this.boardLoading = true;
    try {
      const effectiveQuery: KanbanBoardQuery = query || {
        includeOpenChildren: true,
        stale: this.boardStaleOnly ? true : undefined
      };
      const params: string[] = [];
      if (effectiveQuery.direction && effectiveQuery.direction.trim()) {
        params.push('direction=' + encodeURIComponent(effectiveQuery.direction.trim()));
      }
      if (effectiveQuery.repository && effectiveQuery.repository.trim()) {
        params.push('repository=' + encodeURIComponent(effectiveQuery.repository.trim()));
      }
      if (effectiveQuery.includeOpenChildren === true) params.push('include_open_children=true');
      else if (effectiveQuery.includeOpenChildren === false) params.push('include_open_children=false');
      if (effectiveQuery.stale === true) params.push('stale=true');
      else if (effectiveQuery.stale === false) params.push('stale=false');
      if (effectiveQuery.staleHours !== undefined && Number.isFinite(effectiveQuery.staleHours) && effectiveQuery.staleHours > 0) {
        params.push('stale_hours=' + encodeURIComponent(String(effectiveQuery.staleHours)));
      }
      const hasFilter = !!(effectiveQuery.direction && effectiveQuery.direction.trim()) ||
        !!(effectiveQuery.repository && effectiveQuery.repository.trim()) ||
        effectiveQuery.stale === true;
      const path = '/api/v1/modules/task-workspace/board' + (params.length > 0 ? '?' + params.join('&') : '');
      const res = await owner.repo.call(path);
      if (rev !== this.boardRequestRevision || !this.ownsScope(owner)) return false;
      if (Array.isArray(res['status_groups'])) {
        this.boardProjection = res as Object as TodoBoardProjection;
        if (!hasFilter) {
          const boardDueObj = Wire.object(res, 'due');
          if (Array.isArray(boardDueObj['groups'])) {
            this.boardDue = boardDueObj as Object as TodoBoardDue;
          } else {
            this.boardDue = undefined;
          }
        }
        return true;
      }
      return false;
    } catch (_) {
      // Older hubs without task-workspace module still render from GET /api/v1/todos board or local items.
      return false;
    } finally {
      if (rev === this.boardRequestRevision) {
        this.boardLoading = false;
      }
    }
  }

  private setOptimisticBoardMove(todoId: string, directionId: string | undefined): void {
    const next: Record<string, string> = {};
    for (const k of Object.keys(this.boardOptimisticMoves)) {
      if (k !== todoId) next[k] = this.boardOptimisticMoves[k];
    }
    if (directionId !== undefined) next[todoId] = directionId;
    this.boardOptimisticMoves = next;
  }

  /** Moves a task across Direction columns via POST /api/v1/modules/task-workspace/reorganize with optimistic rollback + Undo. */
  async reorganizeTodoDirection(
    todoId: string,
    targetDirectionId: string,
    targetDirectionLabel: string,
    recordUndo: boolean = true
  ): Promise<boolean> {
    if (this.usesPersonalTodos()) return false;
    const owner = this.capture(undefined);
    const cleanId = (todoId || '').trim();
    const cleanTarget = (targetDirectionId || '').trim();
    if (!owner || !cleanId || this.boardReorganizingId) return false;
    const item = this.items.find((t: TodoWorkspaceItem) => t.id === cleanId);
    const previousDirection = this.boardOptimisticMoves[cleanId] !== undefined
      ? this.boardOptimisticMoves[cleanId]
      : (item ? (item.effectiveDirectionId || item.directionId || '') : '');
    if (previousDirection === cleanTarget) return true;

    const todoTitle = item ? item.title : cleanId;
    this.boardReorganizingId = cleanId;
    this.setOptimisticBoardMove(cleanId, cleanTarget);
    const body = Wire.payload(['ids', 'direction_id'], [[cleanId] as Object, cleanTarget]);
    try {
      await owner.repo.call(
        '/api/v1/modules/task-workspace/reorganize',
        'POST',
        body,
        '',
        (): boolean => this.ownsScope(owner)
      );
      if (!this.ownsScope(owner)) return false;
      if (item) {
        item.directionId = cleanTarget;
        item.effectiveDirectionId = cleanTarget;
        item.effectiveDirectionName = targetDirectionLabel;
      }
      if (recordUndo) {
        this.boardUndoMove = {
          todoId: cleanId,
          todoTitle,
          fromDirectionId: previousDirection,
          toDirectionId: cleanTarget,
          toDirectionLabel: targetDirectionLabel
        };
      } else {
        this.boardUndoMove = undefined;
      }
      const refreshed = await this.refreshBoard();
      if (refreshed && this.ownsScope(owner)) {
        this.setOptimisticBoardMove(cleanId, undefined);
      }
      return true;
    } catch (_) {
      if (this.ownsScope(owner)) {
        this.setOptimisticBoardMove(cleanId, undefined);
      }
      return false;
    } finally {
      if (this.boardReorganizingId === cleanId) {
        this.boardReorganizingId = '';
      }
    }
  }

  async undoReorganizeDirection(unassignedLabel: string): Promise<boolean> {
    const move = this.boardUndoMove;
    if (!move) return false;
    const dirNode = this.directions.find((d: TodoDirectionNode) => d.id === move.fromDirectionId);
    const targetLabel = move.fromDirectionId ? (dirNode?.name || move.fromDirectionId) : unassignedLabel;
    return this.reorganizeTodoDirection(move.todoId, move.fromDirectionId, targetLabel, false);
  }

  clearBoardUndo(): void {
    this.boardUndoMove = undefined;
  }
}
