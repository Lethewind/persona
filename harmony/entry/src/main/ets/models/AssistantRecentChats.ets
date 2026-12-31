import type { ClientModel } from './ClientModel';
import { ResourceRow, Wire } from './Wire';
import { phoneWhenText } from '../core/PhoneDate';
import { sortByConversationOrder } from '../core/ConversationOrder';
import { effectiveConversationPins } from '../core/ConversationPins';
import type { ConversationPin } from '../core/ConversationPins';
import {
  classifyDirectionBranchRunKind,
  classifySidebarChatStatus,
  resolveAssistantBaseState,
  sidebarChatStatusLabelKey
} from '../core/SidebarChatStatus';
import type { DirectionBranchRunKind, SidebarChatMarkState } from '../core/SidebarChatStatus';

export interface CoreRecentSetupRecord {
  machine: string;
  cwd: string;
  launcher: string;
  model: string;
  agent_type: string;
  mode: string;
  effort: string;
  at: string;
}

export interface CoreRecentMachineRecord {
  id: string;
  online: boolean;
}

export interface CoreRecentSetupCardRecord {
  index: number;
  online: boolean;
}

export interface RecentsCoreHooks {
  projectRecents?: (input: string) => string;
}

const MAX_CORE_RECENT_CONVERSATIONS: number = 10;
const MAX_CORE_RECENT_SETUPS: number = 20;
const MAX_CORE_RECENT_SETUP_CARDS: number = 3;

let recentsCoreHooks: RecentsCoreHooks = {};

/** Binds optional native Rust projection hook (`coreProjectRecents`) into `AssistantRecentChats`. */
export function bindRecentsCoreHooks(hooks: RecentsCoreHooks): void {
  const next: RecentsCoreHooks = {};
  if (hooks.projectRecents) next.projectRecents = hooks.projectRecents;
  recentsCoreHooks = next;
}

interface RecentsOpenInput {
  before: string[];
  opened: string;
}

interface RecentsShownInput {
  entries: string[];
  current: string;
  existing: string[];
  limit: number;
}

interface RecentsRecordSetupInput {
  before: CoreRecentSetupRecord[];
  setup: CoreRecentSetupRecord;
}

interface RecentsSetupCardsInput {
  entries: CoreRecentSetupRecord[];
  machines: CoreRecentMachineRecord[];
}

interface RecentsSetupModelInput {
  entries: CoreRecentSetupRecord[];
  machine: string;
  launcher: string;
}

interface RecentsRequestEnvelope {
  domain: string;
  operation: string;
  input: Object;
}

function cloneCoreRecentSetup(s: CoreRecentSetupRecord): CoreRecentSetupRecord {
  return {
    machine: s.machine,
    cwd: s.cwd,
    launcher: s.launcher,
    model: s.model,
    agent_type: s.agent_type,
    mode: s.mode,
    effort: s.effort,
    at: s.at
  };
}

function unwrapRecentsOutput(raw: string): Record<string, Object> | undefined {
  if (!raw) return undefined;
  let parsed: Object;
  try {
    parsed = JSON.parse(raw) as Object;
  } catch (_) {
    return undefined;
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return undefined;
  const record = parsed as Record<string, Object>;
  if (Wire.has(record, 'Err')) return undefined;
  if (Wire.has(record, 'Ok')) {
    const inner = record['Ok'];
    if (!inner || typeof inner !== 'object' || Array.isArray(inner)) return undefined;
    return inner as Record<string, Object>;
  }
  return record;
}

function callCoreRecents(domain: string, operation: string, input: Object): Record<string, Object> | undefined {
  const hook = recentsCoreHooks.projectRecents;
  if (!hook) return undefined;
  try {
    const envelope: RecentsRequestEnvelope = { domain, operation, input };
    return unwrapRecentsOutput(hook(JSON.stringify(envelope)));
  } catch (_) {
    return undefined;
  }
}

/** Records an opened conversation key at the front of the bounded MRU list (max 10). */
export function recordRecentConversation(before: readonly string[], opened: string): string[] {
  const payload: RecentsOpenInput = {
    before: Array.from(before),
    opened
  };
  const projected = callCoreRecents('recent_conversations', 'open', payload);
  if (projected && Array.isArray(projected['after'])) {
    return (projected['after'] as Object[]).map((item: Object): string => String(item));
  }
  if (!opened) return Array.from(before);
  const out: string[] = [opened];
  for (let i = 0; i < before.length && out.length < MAX_CORE_RECENT_CONVERSATIONS; i++) {
    if (before[i] !== opened) out.push(before[i]);
  }
  return out;
}

/** Selects up to `limit` existing recent conversation keys, skipping `current`. */
export function selectShownRecentConversations(
  entries: readonly string[],
  current: string,
  existing: readonly string[],
  limit: number
): string[] {
  const safeLimit = Number.isFinite(limit) && limit > 0 ? Math.floor(limit) : 0;
  const payload: RecentsShownInput = {
    entries: Array.from(entries),
    current,
    existing: Array.from(existing),
    limit: safeLimit
  };
  const projected = callCoreRecents('recent_conversations', 'shown', payload);
  if (projected && Array.isArray(projected['shown'])) {
    return (projected['shown'] as Object[]).map((item: Object): string => String(item));
  }
  const known = new Set<string>(existing);
  const shown: string[] = [];
  for (let i = 0; i < entries.length && shown.length < safeLimit; i++) {
    const key = entries[i];
    if (key !== current && known.has(key)) shown.push(key);
  }
  return shown;
}

function sameCoreRecentSetup(a: CoreRecentSetupRecord, b: CoreRecentSetupRecord): boolean {
  return (
    a.machine === b.machine &&
    a.cwd === b.cwd &&
    a.launcher === b.launcher &&
    a.model === b.model &&
    a.agent_type === b.agent_type &&
    a.mode === b.mode &&
    a.effort === b.effort
  );
}

/** Records a New Agent setup at the front, deduplicating by setup identity (ignoring `at`), capped at 20. */
export function recordRecentSetupCore(
  before: readonly CoreRecentSetupRecord[],
  setup: CoreRecentSetupRecord
): CoreRecentSetupRecord[] {
  const payload: RecentsRecordSetupInput = {
    before: Array.from(before),
    setup
  };
  const projected = callCoreRecents('recent_setups', 'record', payload);
  if (projected && Array.isArray(projected['after'])) {
    return (projected['after'] as Object[]).map((entry: Object): CoreRecentSetupRecord => {
      const rec = Wire.record(entry);
      return {
        machine: Wire.text(rec, 'machine'),
        cwd: Wire.text(rec, 'cwd'),
        launcher: Wire.text(rec, 'launcher'),
        model: Wire.text(rec, 'model'),
        agent_type: Wire.text(rec, 'agent_type'),
        mode: Wire.text(rec, 'mode'),
        effort: Wire.text(rec, 'effort'),
        at: Wire.text(rec, 'at')
      };
    });
  }
  const out: CoreRecentSetupRecord[] = [cloneCoreRecentSetup(setup)];
  for (let i = 0; i < before.length && out.length < MAX_CORE_RECENT_SETUPS; i++) {
    if (!sameCoreRecentSetup(before[i], setup)) out.push(cloneCoreRecentSetup(before[i]));
  }
  return out;
}

/** Selects up to 3 recent-setup card indices for known machines with online status. */
export function selectRecentSetupCardsCore(
  entries: readonly CoreRecentSetupRecord[],
  machines: readonly CoreRecentMachineRecord[]
): CoreRecentSetupCardRecord[] {
  const payload: RecentsSetupCardsInput = {
    entries: Array.from(entries),
    machines: Array.from(machines)
  };
  const projected = callCoreRecents('recent_setups', 'cards', payload);
  if (projected && Array.isArray(projected['cards'])) {
    return (projected['cards'] as Object[]).map((entry: Object): CoreRecentSetupCardRecord => {
      const rec = Wire.record(entry);
      return {
        index: Wire.number(rec, 'index'),
        online: Wire.bool(rec, 'online')
      };
    });
  }
  const onlineMap = new Map<string, boolean>();
  for (let i = 0; i < machines.length; i++) {
    if (!onlineMap.has(machines[i].id)) onlineMap.set(machines[i].id, machines[i].online);
  }
  const cards: CoreRecentSetupCardRecord[] = [];
  for (let i = 0; i < entries.length && cards.length < MAX_CORE_RECENT_SETUP_CARDS; i++) {
    const status = onlineMap.get(entries[i].machine);
    if (status !== undefined) cards.push({ index: i, online: status });
  }
  return cards;
}

/** Looks up the latest recorded model for a given `(machine, launcher)` pair. */
export function lookupRecentSetupModelCore(
  entries: readonly CoreRecentSetupRecord[],
  machine: string,
  launcher: string
): string {
  const payload: RecentsSetupModelInput = {
    entries: Array.from(entries),
    machine,
    launcher
  };
  const projected = callCoreRecents('recent_setups', 'model', payload);
  if (projected && typeof projected['model'] === 'string') {
    return projected['model'] as string;
  }
  for (let i = 0; i < entries.length; i++) {
    if (entries[i].machine === machine && entries[i].launcher === launcher) {
      return entries[i].model;
    }
  }
  return '';
}

function isAsideOrigin(data: Record<string, Object>): boolean {
  return Wire.text(data, 'origin').trim() === 'aside';
}

// Older Hubs identify a scheduled conversation through its task and run history.
// A task that continues the conversation it came from leaves that conversation in Recent.
export class ScheduledChatOrigins {
  private ids: Set<string> = new Set();
  private topics: string[] = [];
  constructor(tasks: Record<string,Object>[], runs: Record<string,Object>[]) {
    const original = new Set(tasks.map((r: Record<string,Object>) => Wire.text(r,'session_id')));
    const add = (id: string): void => { if (id && !original.has(id)) this.ids.add(id); };
    for (const task of tasks) {
      add(Wire.text(task,'run_session_id')); add(Wire.text(task,'last_session_id'));
      const title = Wire.text(task,'title').trim();
      if (title) this.topics.push(title);
    }
    for (const run of runs) add(Wire.text(run,'session_id'));
  }
  contains(row: ResourceRow): boolean {
    if (this.ids.has(row.session || row.id)) return true;
    // The Hub gives older task runs this title and shortens the topic to fit it.
    const match = /^\s*[0-9]{4}\s*\|\s*定时\s*\|\s*(.+?)\s*$/.exec(row.title);
    return !!match && this.topics.some((topic:string) => topic.startsWith(match[1]) || match[1].startsWith(topic));
  }
  taskSessionIds(rows: readonly ResourceRow[]): string[] {
    return rows.filter((row: ResourceRow) => this.contains(row)).map((row: ResourceRow) => row.session || row.id);
  }
}

export class SidebarChats {
  recent: ResourceRow[] = [];
  directions: ResourceRow[] = [];
  pinned: ResourceRow[] = [];
}

function sidebarOrigin(row: ResourceRow, data: Record<string,Object>, history: ScheduledChatOrigins): string {
  const origin = Wire.text(data,'origin').trim();
  if (origin && origin !== 'user' && origin !== 'channel') return origin;
  return history.contains(row) ? 'task' : '';
}

export function sidebarConversationTitle(row: ResourceRow, translate: (key:string) => string): string {
  return row.title && row.title !== 'Claude Code' ? row.title : translate('phone_new_chat_title');
}

const sourceKeys: Record<string,string> = {
  'inbox': 'inbox', 'task': 'phone_drawer_schedules', 'spawned': 'phone_sidebar_source_spawned',
  'extension': 'phone_sidebar_source_extension', 'lark_agent': 'phone_sidebar_source_lark'
};
const stateKeys: Record<string,string> = {
  'needs_you': 'phone_todo_section_needs',
  'working': 'phone_todo_section_working',
  'background_working': 'voice_run_held',
  'background_waiting': 'agent_group_background',
  'unread': 'phone_sidebar_unread'
};

const allChatSources: string[] = ['inbox', 'task', 'lark_agent', 'spawned', 'extension', 'other'];

export function assistantChatSource(row: ResourceRow, history: ScheduledChatOrigins): string {
  const source = sidebarOrigin(row, row.readData(), history);
  return !source || allChatSources.includes(source) ? source : 'other';
}

export function assistantChatSourceKey(source: string, spoken: boolean = false): string {
  if (!spoken && source === 'lark_agent') return 'phone_all_chats_lark';
  if (!spoken && source === 'extension') return 'extensions';
  return Wire.text(sourceKeys, source, 'phone_sidebar_source_other');
}

export function assistantChatState(row: ResourceRow): string {
  const data = row.readData();
  const mark: SidebarChatMarkState = classifySidebarChatStatus(data, row.state, false);
  if (mark) return mark;
  return resolveAssistantBaseState(data, row.state);
}

export function assistantChatSidebarState(row: ResourceRow, nodeRunning: boolean = false): SidebarChatMarkState {
  return classifySidebarChatStatus(row.readData(), row.state, nodeRunning);
}

export function assistantChatBranchRunKind(row: ResourceRow | undefined, nodeRunning: boolean = false): DirectionBranchRunKind {
  return classifyDirectionBranchRunKind(row ? row.readData() : undefined, row ? row.state : '', nodeRunning);
}

function chatActivity(row: ResourceRow, locale: string, now: number, translate: (key: string) => string): string {
  const key = sidebarChatStatusLabelKey(assistantChatState(row)) || Wire.text(stateKeys, assistantChatState(row));
  return key ? translate(key) : phoneWhenText(Wire.text(row.readData(), 'updated_at'), now, locale);
}

export function allChatDetail(row: ResourceRow, source: string, filter: string, locale: string, now: number,
  translate: (key: string) => string): string {
  return [filter === 'all' && source ? translate(assistantChatSourceKey(source)) : '',
    chatActivity(row, locale, now, translate)].filter((value: string) => !!value).join(' · ');
}

export function assistantChatTitleParts(title: string): string[] {
  const parts = title.split(' | ');
  if (parts.length < 3 || !/^[0-9]{4}$/.test(parts[0]) || parts[1].length < 1 || parts[1].length > 4) return ['', title];
  const topic = parts.slice(2).join(' | ').trim();
  return topic ? [parts[0] + ' | ' + parts[1] + ' | ', topic] : ['', title];
}

type ChatOrderPurpose = 'display' | 'arrange';

function updatedAt(row: ResourceRow, purpose: ChatOrderPurpose): number {
  const data = row.readData();
  const value = Wire.text(data, 'updated_at', purpose === 'arrange' ? Wire.text(data, 'created_at') : '');
  const stamp = Date.parse(value), fraction = value.match(/:\d{2}\.\d{3}(\d+)/);
  return Number.isFinite(stamp) ? stamp + (fraction ? Number('0.' + fraction[1]) : 0) : Number.NEGATIVE_INFINITY;
}

function newestChats(rows: ResourceRow[], purpose: ChatOrderPurpose = 'display'): ResourceRow[] {
  const activity = new Map<ResourceRow,number>();
  for (const row of rows) activity.set(row,updatedAt(row, purpose));
  return rows.sort((a: ResourceRow,b: ResourceRow) => {
    const first = activity.get(a)!, second = activity.get(b)!;
    if (first !== second) return second - first;
    // With no activity timestamp, the full write order preserves the incoming roster order.
    if (purpose === 'arrange' && !Number.isFinite(first)) return 0;
    const left = a.session || a.id, right = b.session || b.id;
    return left < right ? -1 : left > right ? 1 : 0;
  });
}

export class AllChatGroup {
  id: string;
  rows: ResourceRow[];
  constructor(id: string, rows: ResourceRow[]) { this.id = id; this.rows = rows; }
}

export function orderedOpenConversationRows(conversations: ResourceRow[], main: string, mainMachine: string,
  group: string, manager: string, order: readonly string[], purpose: ChatOrderPurpose = 'display'): ResourceRow[] {
  const open = conversations.filter((row: ResourceRow) => {
    const id = row.session || row.id;
    const data = row.readData();
    return id.length > 0 && (!row.group || row.group === group) && (!row.manager || row.manager === manager) &&
      !(id === main && (!mainMachine || row.machine === mainMachine)) && !Wire.bool(data, 'archived') && !isAsideOrigin(data);
  });
  return sortByConversationOrder(newestChats(open, purpose), order, (row: ResourceRow): string => row.session || row.id);
}

export function allAssistantChatGroups(conversations: ResourceRow[], main: string, mainMachine: string, group: string,
  manager: string, supportsOrigin: boolean, history: ScheduledChatOrigins, order: readonly string[] = []): AllChatGroup[] {
  const all = orderedOpenConversationRows(conversations, main, mainMachine, group, manager, order);
  const supported = supportsOrigin || all.some((row: ResourceRow) => typeof row.readData()['origin'] === 'string');
  const mine: ResourceRow[] = [], bySource = new Map<string,ResourceRow[]>();
  for (const row of all) {
    const source = assistantChatSource(row, history);
    if (!supported) {
      if (!history.contains(row)) mine.push(row);
    } else if (!source) {
      mine.push(row);
    } else {
      if (!bySource.has(source)) bySource.set(source, []);
      bySource.get(source)!.push(row);
    }
  }
  const groups = [new AllChatGroup('all',all), new AllChatGroup('mine',mine)];
  for (const source of allChatSources) {
    const rows = bySource.get(source);
    if (rows?.length) groups.push(new AllChatGroup(source,rows));
  }
  return groups;
}

export function sidebarConversationLabel(row: ResourceRow, history: ScheduledChatOrigins, locale: string, now: number,
  translate: (key:string) => string): string {
  const data = row.readData(), words = [sidebarConversationTitle(row,translate)];
  const origin = sidebarOrigin(row,data,history);
  if (origin) words.push(translate(Wire.text(sourceKeys,origin,'phone_sidebar_source_other')));
  const activity = chatActivity(row, locale, now, translate);
  if (activity) words.push(activity);
  const preview = Wire.text(data,'last_text').replace(/\*\*|__|`|### |## |# |> /g,'').replace(/\r\n?|\n/g,' ');
  if (preview) words.push(preview);
  return words.join(translate('phone_sidebar_label_separator'));
}

/** Apply the content budget only to Recent. The complete reorder roster and
 * pinned section are independent. Zero means all chats for this region. */
export function visibleSidebarRecents(ordered: ResourceRow[], runningIds?: ReadonlySet<string>,
  limit?: number): ResourceRow[] {
  const managed = limit !== undefined && Number.isInteger(limit) && limit >= 0;
  const count = managed ? limit : 5;
  if (count === 0 || ordered.length <= count) return ordered;
  if (!runningIds) return ordered.slice(0, count);
  let ordinary = 0;
  return ordered.filter((row: ResourceRow, index: number): boolean => {
    if (runningIds.has(row.session || row.id)) return true;
    const state = assistantChatState(row);
    if (state === 'working' || state === 'running' || state === 'background_working' || state === 'background_waiting') return true;
    // A negotiated budget counts ordinary conversations. Preserve the original
    // top-five window plus active homes when the Hub supplies no limit.
    ordinary++;
    return managed ? ordinary <= count : index < count;
  });
}

export function assistantSidebarChats(conversations: ResourceRow[], main: string, mainMachine: string,
  options: Record<string,Object>, history: ScheduledChatOrigins, group: string, manager: string,
  order: readonly string[] = [], runningIds?: ReadonlySet<string>, limit?: number): SidebarChats {
  const result = new SidebarChats();
  const leaders = Wire.strings(options,'leaders'), background = Wire.text(options,'background_supervisor');
  const pinEntries = effectiveConversationPins(options);
  const pinnedById = new Map<string, ConversationPin>();
  for (const pin of pinEntries) pinnedById.set(pin.conversation_id, pin);
  const showScheduled = Wire.bool(options,'recent_task_chats');
  const leadRows = new Map<string,ResourceRow>();
  const pinnedRows = new Map<string,ResourceRow>();
  for (const row of conversations) {
    const id = row.session || row.id;
    if (!id || row.group && row.group !== group || row.manager && row.manager !== manager ||
        id === main && (!mainMachine || row.machine === mainMachine)) continue;
    const data = row.readData();
    if (Wire.bool(data, 'archived') || isAsideOrigin(data)) continue;
    if (leaders.includes(id) && id !== main) {
      if (!leadRows.has(id)) leadRows.set(id,row);
      continue;
    }
    const pin = pinnedById.get(id);
    if (pin && id !== main && id !== background) {
      const existing = pinnedRows.get(id);
      if (!existing || (pin.machine_id && row.machine === pin.machine_id && existing.machine !== pin.machine_id)) {
        pinnedRows.set(id, row);
      }
      continue;
    }
    if (!showScheduled && (id === background || sidebarOrigin(row,data,history) === 'task')) continue;
    result.recent.push(row);
  }
  for (const id of leaders) {
    const row = leadRows.get(id);
    if (row) { result.directions.push(row); leadRows.delete(id); }
  }
  for (const pin of pinEntries) {
    const row = pinnedRows.get(pin.conversation_id);
    if (row) { result.pinned.push(row); pinnedRows.delete(pin.conversation_id); }
  }
  const ordered = sortByConversationOrder(newestChats(result.recent), order, (row: ResourceRow): string => row.session || row.id);
  result.recent = visibleSidebarRecents(ordered, runningIds, limit);
  return result;
}

@ObservedV2
export class SidebarTaskHistory {
  @Trace revision: number = 0;
  private cache: Map<string,ScheduledChatOrigins> = new Map();
  private empty: ScheduledChatOrigins = new ScheduledChatOrigins([],[]);
  private request: string = '';
  private sequence: number = 0;
  known(scope:string): ScheduledChatOrigins { return this.cache.get(scope) || this.empty; }
  async refresh(owner:ClientModel,visible:boolean): Promise<void> {
    if (!visible || !owner.connected || owner.demo) {
      if (this.request) { this.request=''; this.sequence++; }
      return;
    }
    const scope=owner.scope(), generation=owner.connectionGeneration();
    const key=JSON.stringify([scope,generation,owner.conversations.length]);
    if (key===this.request) return;
    this.request=key;
    const token=++this.sequence, repo=owner.repo();
    try {
      const pages=await Promise.all([repo.call('/api/v1/assistant/tasks'),repo.call('/api/v1/assistant/runs')]);
      const runRows=Array.isArray(pages[1]['run_states']) ? Wire.rows(pages[1],'run_states') :
        (Array.isArray(pages[1]['runs']) ? Wire.rows(pages[1],'runs') : []);
      const hasRunsList=Array.isArray(pages[1]['run_states']) || Array.isArray(pages[1]['runs']);
      if (token!==this.sequence || !owner.owns(generation,scope) || owner.repo()!==repo ||
          !Array.isArray(pages[0]['tasks']) || !hasRunsList) return;
      this.cache.set(scope,new ScheduledChatOrigins(Wire.rows(pages[0],'tasks'),runRows));
      this.revision++;
    } catch (_) { /* Keep the last successful read for this Hub and assistant. */ }
  }
}
