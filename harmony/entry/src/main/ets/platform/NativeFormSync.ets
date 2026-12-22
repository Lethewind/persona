import { common } from '@kit.AbilityKit';
import { formBindingData, formProvider } from '@kit.FormKit';
import type { ClientModel } from '../models/ClientModel';
import { Wire } from '../models/Wire';
import type { WidgetSnapshot } from '../core/WidgetSnapshot';
import {
  buildWidgetSnapshot,
  defaultWidgetSnapshot,
  serializeWidgetSnapshot
} from '../core/WidgetSnapshot';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  buildWidgetCardsSnapshot,
  defaultWidgetCardsSnapshot,
  isPermanentFormUpdateError,
  parseFormIds,
  parseFormDims,
  parseFormNames,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  partitionPendingTodoToggles,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject
} from '../core/WidgetCards';
import type {
  WidgetAgentSource,
  WidgetCardsSnapshot,
  WidgetComputerSource,
  WidgetFormName,
  WidgetMeetingSource,
  WidgetPendingTodoToggle,
  WidgetSwarmSource,
  WidgetTodoSource
} from '../core/WidgetCards';
import {
  WIDGET_FORM_DIMS_KEY,
  WIDGET_FORM_IDS_KEY,
  WIDGET_PREFS_NAME,
  WIDGET_SNAPSHOT_KEY
} from '../formability/PersonaFormAbility';
import { widgetRecordingClock } from './WidgetRecordingClock';
import { widgetSharedStore } from './WidgetSharedStore';
import type { WidgetStoreMutation } from './WidgetSharedStore';

const WIDGET_SYNC_DEBOUNCE_MS: number = 600;

interface WidgetFormRegistry {
  formIds: string[];
  dims: Record<string, string>;
  names: Record<string, WidgetFormName>;
}

interface WidgetApplyBatch {
  registry: WidgetFormRegistry;
  effectiveCards: WidgetCardsSnapshot;
  aborted: boolean;
}

function parseRegistry(raw: Record<string, string>, rendered?: WidgetFormRegistry): WidgetFormRegistry {
  const formIds = parseFormIds(raw[WIDGET_FORM_IDS_KEY] || '');
  const dims = parseFormDims(raw[WIDGET_FORM_DIMS_KEY] || '');
  const names = parseFormNames(raw[WIDGET_STORE_FORM_NAMES_KEY] || '');
  if (rendered) {
    for (const id of rendered.formIds) {
      // Clear the union of two independently bounded registries, even when the current one is full.
      if (!formIds.includes(id)) formIds.push(id);
      if (!dims[id] && rendered.dims[id]) dims[id] = rendered.dims[id];
      if (!names[id] && rendered.names[id]) names[id] = rendered.names[id];
    }
  }
  return { formIds: formIds, dims: dims, names: names };
}

interface WidgetDelivery {
  staleIds: string[];
  retryIds: string[];
}

async function publishWidgetBindings(registry: WidgetFormRegistry, snapshot: WidgetSnapshot,
  cards: WidgetCardsSnapshot, isCurrent: () => boolean, settled: (id: string) => void): Promise<WidgetDelivery> {
  const staleIds: string[] = [];
  const retryIds: string[] = [];
  for (const formId of registry.formIds) {
    if (!isCurrent()) break;
    try {
      const dim = registry.dims[formId] || '2*4';
      const formName = registry.names[formId] || 'PersonaWidgetCard';
      const payload = formName === 'PersonaWidgetCard'
        ? toOverviewWidgetBindingObject(snapshot, cards, dim)
        : toCardFormBindingObject(formName, cards, dim, Date.now(),
          widgetRecordingClock.startFor(cards.profileId, cards.managerId));
      const binding = formBindingData.createFormBindingData(payload);
      await formProvider.updateForm(formId, binding);
    } catch (err) {
      // Prune ONLY permanent FormKit errors (16501001 non-existent, 16501003 not owned).
      if (!isPermanentFormUpdateError(err as Object)) {
        retryIds.push(formId);
        continue;
      }
      staleIds.push(formId);
    }
    settled(formId);
  }
  return { staleIds: staleIds, retryIds: retryIds };
}

interface ResolvedTodoToggle {
  readonly done: boolean;
  readonly queuedAt: number;
}

async function prepareWidgetBatch(
  context: common.Context,
  snapshot: WidgetSnapshot,
  cardsSnapshot: WidgetCardsSnapshot | undefined,
  isCurrent: () => boolean,
  persist: boolean,
  rendered?: WidgetFormRegistry
): Promise<WidgetApplyBatch | undefined> {
  if (!isCurrent()) return undefined;
  try {
    const serialized = serializeWidgetSnapshot(snapshot);
    return await widgetSharedStore.update<WidgetApplyBatch>(
      context,
      [
        WIDGET_STORE_CARDS_KEY,
        WIDGET_FORM_IDS_KEY,
        WIDGET_FORM_DIMS_KEY,
        WIDGET_STORE_FORM_NAMES_KEY
      ],
      (current: Record<string, string>): WidgetStoreMutation<WidgetApplyBatch> => {
        if (!isCurrent()) {
          return {
            writes: {},
            result: {
              registry: { formIds: [], dims: {}, names: {} },
              effectiveCards: defaultWidgetCardsSnapshot(),
              aborted: true
            }
          };
        }
        const writes: Record<string, string> = {};
        if (persist) writes[WIDGET_SNAPSHOT_KEY] = serialized;
        if (persist && cardsSnapshot) {
          writes[WIDGET_STORE_CARDS_KEY] = serializeWidgetCardsSnapshot(cardsSnapshot);
        }
        const effectiveCards = cardsSnapshot || parseWidgetCardsSnapshot(current[WIDGET_STORE_CARDS_KEY] || '');
        return {
          writes: writes,
          result: {
            registry: parseRegistry(current, rendered),
            effectiveCards: effectiveCards,
            aborted: false
          }
        };
      },
      WIDGET_PREFS_NAME,
      undefined,
      false,
      isCurrent
    );
  } catch (_) {
    return undefined;
  }
}

async function pruneStaleForms(context: common.Context, staleIds: string[], isCurrent: () => boolean): Promise<void> {
  try {
    if (staleIds.length > 0) {
      await widgetSharedStore.update<void>(
        context,
        [WIDGET_FORM_IDS_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_STORE_FORM_NAMES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          const curIds = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '');
          const curDims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const curNames = parseFormNames(current[WIDGET_STORE_FORM_NAMES_KEY] || '');
          const remaining = curIds.filter((id: string) => !staleIds.includes(id));
          const nextDims: Record<string, string> = {};
          for (const key of Object.keys(curDims)) {
            if (!staleIds.includes(key)) nextDims[key] = curDims[key];
          }
          const nextNames: Record<string, WidgetFormName> = {};
          for (const key of Object.keys(curNames)) {
            if (!staleIds.includes(key)) nextNames[key] = curNames[key];
          }
          const writes: Record<string, string> = {};
          writes[WIDGET_FORM_IDS_KEY] = JSON.stringify(remaining);
          writes[WIDGET_FORM_DIMS_KEY] = JSON.stringify(nextDims);
          writes[WIDGET_STORE_FORM_NAMES_KEY] = JSON.stringify(nextNames);
          return { writes: writes, result: undefined };
        },
        WIDGET_PREFS_NAME,
        undefined,
        false,
        isCurrent
      );
    }
  } catch (_) {
    // Registry maintenance cannot undo a confirmed FormKit delivery or permanent removal.
  }
}

class NativeFormSyncController {
  private debounceTimer: number = -1;
  private pendingContext: common.Context | undefined;
  private pendingModel: ClientModel | undefined;
  private lastSerialized: string = '';
  private syncSeq: number = 0;
  private applying: Promise<boolean> = Promise.resolve(true);
  private rendered: WidgetFormRegistry | undefined;
  // A new sync is not proof that a particular desktop form has stopped showing the old owner.
  private pendingClears: Map<string, number> = new Map();
  private clearObligationSeq: number = 0;

  private recordClearObligation(seq: number): void {
    if (seq > this.clearObligationSeq) this.clearObligationSeq = seq;
    if (this.rendered) {
      for (const id of this.rendered.formIds) this.pendingClears.set(id, seq);
    }
  }

  // A submitted FormKit update cannot be cancelled. Submit the newest batch only after it settles.
  apply(context: common.Context, legacy: WidgetSnapshot, cards: WidgetCardsSnapshot | undefined,
    seq: number, mode: 'sync' | 'refresh' | 'clear' = 'sync'): Promise<boolean> {
    if (mode === 'clear') this.recordClearObligation(seq);
    const current = (): boolean => seq === this.syncSeq;
    this.applying = this.applying.then(async (): Promise<boolean> => {
      const batch = await prepareWidgetBatch(context, legacy, cards, current, mode !== 'refresh',
        mode === 'clear' ? this.rendered : undefined);
      if (!current() || batch?.aborted) return false;
      if (batch) {
        if (mode !== 'clear') this.rendered = batch.registry;
        return this.deliver(context, batch.registry, legacy, batch.effectiveCards, current, mode === 'clear' ? 'clear' : 'sync');
      }
      if (mode !== 'clear') return false;
      // Blank already rendered forms without treating the failed WAL clear as persisted.
      await widgetSharedStore.suppressSnapshots(context, current);
      if (!current()) return false;
      const mirror = await widgetSharedStore.readFormRegistryMirror(context);
      return this.deliver(context, parseRegistry(mirror, this.rendered), legacy, defaultWidgetCardsSnapshot(), current, 'suppressed');
    });
    return this.applying;
  }

  private async deliver(context: common.Context, registry: WidgetFormRegistry, snapshot: WidgetSnapshot,
    cards: WidgetCardsSnapshot, current: () => boolean, mode: 'sync' | 'clear' | 'suppressed',
    retryMs: number = 1000, retrySeq?: number): Promise<boolean> {
    const clearSeq = retrySeq ?? this.syncSeq;
    // The queue serializes all IPC. Check retry ownership here, after any replacement ahead of us settles.
    if (mode !== 'sync') {
      if (retrySeq === undefined) {
        if (clearSeq >= this.clearObligationSeq) this.clearObligationSeq = 0;
        for (const id of registry.formIds) this.pendingClears.set(id, clearSeq);
      } else {
        registry.formIds = registry.formIds.filter((id: string): boolean => this.pendingClears.get(id) === clearSeq);
      }
    } else if (this.clearObligationSeq > 0) {
      const obligationSeq = this.clearObligationSeq;
      this.clearObligationSeq = 0;
      for (const id of registry.formIds) this.pendingClears.set(id, obligationSeq);
    }
    const result = await publishWidgetBindings(registry, snapshot, cards, (): boolean => mode !== 'sync' || current(),
      (id: string): void => { this.pendingClears.delete(id); });
    if (result.staleIds.length > 0) {
      for (const id of result.staleIds) this.pendingClears.delete(id);
      if (this.rendered) {
        this.rendered.formIds = this.rendered.formIds.filter((id: string): boolean => !result.staleIds.includes(id));
      }
      if (mode !== 'suppressed' && current()) await pruneStaleForms(context, result.staleIds, current);
    }
    if (result.retryIds.length > 0) {
      if (mode !== 'sync') {
        // Retry only missing empty bindings, never the WAL write or a completed form. Keep IPC serialized.
        const pending: WidgetFormRegistry = { formIds: result.retryIds, dims: registry.dims, names: registry.names };
        setTimeout((): void => {
          this.applying = this.applying.then((): Promise<boolean> =>
            this.deliver(context, pending, snapshot, cards, current, mode, Math.min(30000, retryMs * 2), clearSeq));
        }, retryMs);
      } else {
        // A superseding sync that hits a transient FormKit failure on a form with an undischarged
        // clear obligation must still schedule an empty-binding retry so old owner data cannot linger.
        const grouped: Map<number, string[]> = new Map();
        for (const id of result.retryIds) {
          const pendingSeq = this.pendingClears.get(id);
          if (pendingSeq === undefined) continue;
          const bucket = grouped.get(pendingSeq) || [];
          bucket.push(id);
          grouped.set(pendingSeq, bucket);
        }
        grouped.forEach((ids: string[], pendingSeq: number): void => {
          const pending: WidgetFormRegistry = { formIds: ids, dims: registry.dims, names: registry.names };
          const blankSnap = defaultWidgetSnapshot();
          const blankCards = defaultWidgetCardsSnapshot();
          setTimeout((): void => {
            this.applying = this.applying.then((): Promise<boolean> =>
              this.deliver(context, pending, blankSnap, blankCards, (): boolean => false, 'suppressed',
                Math.min(30000, retryMs * 2), pendingSeq));
          }, retryMs);
        });
      }
      return false;
    }
    if (!current()) return false;
    if (mode === 'clear' && this.pendingClears.size === 0) {
      this.lastSerialized = serializeWidgetSnapshot(snapshot) + '|' + serializeWidgetCardsSnapshot(cards);
    }
    return mode !== 'suppressed';
  }

  currentSeq(): number {
    return this.syncSeq;
  }

  scheduleFromModel(context: common.Context, model: ClientModel): void {
    this.pendingContext = context;
    this.pendingModel = model;
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.debounceTimer = setTimeout(() => {
      this.debounceTimer = -1;
      const ctx = this.pendingContext;
      const mdl = this.pendingModel;
      this.pendingContext = undefined;
      this.pendingModel = undefined;
      if (!ctx || !mdl || !mdl.ready) return;
      void this.syncFromModel(ctx, mdl, false);
    }, WIDGET_SYNC_DEBOUNCE_MS);
  }

  async syncFromModel(context: common.Context, model: ClientModel, force: boolean): Promise<void> {
    if (!model.ready) return;
    const seq = ++this.syncSeq;
    const rawPending = await widgetSharedStore.get(
      context,
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      WIDGET_PREFS_NAME
    );
    if (seq !== this.syncSeq) return;
    const pending = parsePendingTodoToggles(rawPending);
    const legacy = buildWidgetSnapshotFromModel(model);
    const cards = buildWidgetCardsSnapshotFromModel(model, pending);
    const serialized = serializeWidgetSnapshot(legacy) + '|' + serializeWidgetCardsSnapshot(cards);
    if (!force && serialized === this.lastSerialized) return;
    const ok = await this.apply(context, legacy, cards, seq);
    if (ok && seq === this.syncSeq) {
      this.lastSerialized = serialized;
    }
  }

  async syncNow(context: common.Context, snapshot: WidgetSnapshot, cards?: WidgetCardsSnapshot): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingModel = undefined;
    const seq = ++this.syncSeq;
    const clean = buildWidgetSnapshot(snapshot);
    const safeCards = cards ? parseWidgetCardsSnapshot(serializeWidgetCardsSnapshot(cards)) : undefined;
    const serialized = serializeWidgetSnapshot(clean) + '|' + (safeCards ? serializeWidgetCardsSnapshot(safeCards) : '');
    const ok = await this.apply(context, clean, safeCards, seq);
    if (ok && seq === this.syncSeq) {
      this.lastSerialized = serialized;
    }
  }

  async clear(context: common.Context, forgottenHubId: string = ''): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingModel = undefined;
    const seq = ++this.syncSeq;
    this.recordClearObligation(seq);
    const empty = defaultWidgetSnapshot();
    const emptyCards = defaultWidgetCardsSnapshot();
    this.lastSerialized = '';
    try {
      await widgetSharedStore.update<void>(
        context,
        [WIDGET_STORE_PENDING_TOGGLES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          const cur = parsePendingTodoToggles(current[WIDGET_STORE_PENDING_TOGGLES_KEY] || '');
          const remaining = forgottenHubId
            ? cur.filter((entry: WidgetPendingTodoToggle) => entry.profileId !== forgottenHubId)
            : [];
          const writes: Record<string, string> = {};
          writes[WIDGET_STORE_PENDING_TOGGLES_KEY] = serializePendingTodoToggles(remaining);
          return { writes: writes, result: undefined };
        },
        WIDGET_PREFS_NAME
      );
    } catch (_) {}
    if (seq !== this.syncSeq) return;
    await this.apply(context, empty, emptyCards, seq, 'clear');
  }
}

const formSyncController = new NativeFormSyncController();

export function resolveWidgetTodayTokens(model: ClientModel): number {
  if (typeof model.todayTokens === 'number' && Number.isFinite(model.todayTokens) && model.todayTokens > 0) {
    return Math.floor(model.todayTokens);
  }
  const now = new Date();
  const startOfDayMs = new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime();
  let messageTotal = 0;
  for (const msg of model.messages) {
    if (msg.role === 'assistant' && msg.replyUsage !== null && msg.at >= startOfDayMs) {
      messageTotal += msg.replyUsage.total;
    }
  }
  return Math.max(0, Math.floor(messageTotal));
}

export function buildWidgetSnapshotFromModel(model: ClientModel): WidgetSnapshot {
  let needsYouCount = 0;
  let workingCount = 0;
  let unreadCount = 0;
  let topTitle = '';
  let fallbackTitle = '';

  for (const row of model.sessions) {
    const data = row.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant')) continue;
    const rawState = (row.state || Wire.text(data, 'status')).toLowerCase();
    const isNeedsYou = Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked';
    const isWorking = Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running';
    const isUnread = Wire.bool(data, 'unread') || rawState === 'unread' || rawState === 'done';
    if (isNeedsYou) {
      needsYouCount++;
      if (!topTitle && row.title) topTitle = row.title;
    } else if (isWorking) {
      workingCount++;
      if (!fallbackTitle && row.title) fallbackTitle = row.title;
    } else if (isUnread) {
      unreadCount++;
      if (!fallbackTitle && row.title) fallbackTitle = row.title;
    }
  }
  // The Agents badge's number (docs/design/DESIGN_SYSTEM.md, "One number"), not the open session's pending requests.
  if (typeof model.agentsNeedsYouTotal === 'function') needsYouCount = model.agentsNeedsYouTotal((): boolean => false);
  if (!topTitle) {
    topTitle = fallbackTitle || model.selected.title || '';
  }

  let openTodos = 0;
  for (const todo of model.todos) {
    const data = todo.data();
    const state = (todo.state || Wire.text(data, 'state') || Wire.text(data, 'status')).toLowerCase();
    if (state !== 'done' && state !== 'completed' && !Wire.bool(data, 'done')) {
      openTodos++;
    }
  }

  return buildWidgetSnapshot({
    needsYouCount: needsYouCount,
    workingCount: workingCount,
    unreadCount: unreadCount,
    topTitle: topTitle,
    todayTokens: resolveWidgetTodayTokens(model),
    openTodos: openTodos,
    updatedAt: Date.now(),
    demoMode: model.demo
  });
}

export function buildWidgetCardsSnapshotFromModel(
  model: ClientModel,
  pendingToggles: readonly WidgetPendingTodoToggle[] = []
): WidgetCardsSnapshot {
  const todos: WidgetTodoSource[] = [];
  for (let i = 0; i < model.todos.length; i++) {
    const todo = model.todos[i];
    const data = todo.data();
    const state = (todo.state || Wire.text(data, 'state') || Wire.text(data, 'status')).toLowerCase();
    todos.push({
      id: todo.id,
      title: todo.title || Wire.text(data, 'title'),
      done: Wire.bool(data, 'done') || state === 'done' || state === 'completed',
      urgent: state === 'needs_you' || Wire.bool(data, 'urgent') || Wire.text(data, 'priority') === 'high',
      dueDate: Wire.text(data, 'due_date'),
      dueAt: Wire.text(data, 'due_at'),
      stage: Wire.text(data, 'stage'),
      state: state
    });
  }

  const agents: WidgetAgentSource[] = [];
  for (let i = 0; i < model.sessions.length; i++) {
    const row = model.sessions[i];
    const data = row.data();
    const rawState = (row.state || Wire.text(data, 'status')).toLowerCase();
    agents.push({
      machine: row.machine,
      session: row.session || row.id,
      title: row.title,
      state: rawState,
      needsYou: Wire.bool(data, 'needs_you') || rawState === 'needs_you' || rawState === 'blocked',
      working: Wire.bool(data, 'working') || rawState === 'working' || rawState === 'running',
      unread: Wire.bool(data, 'unread') || rawState === 'unread' || rawState === 'done',
      archived: Wire.bool(data, 'archived'),
      assistant: Wire.bool(data, 'assistant')
    });
  }

  const computers: WidgetComputerSource[] = [];
  for (let i = 0; i < model.machines.length; i++) {
    const machine = model.machines[i];
    const data = machine.data();
    computers.push({
      id: machine.id,
      name: machine.title || Wire.text(data, 'hostname') || machine.id,
      online: Wire.bool(data, 'online')
    });
  }

  const profileId = model.profile?.id || '';
  const managerId = model.profile?.manager || '';
  const expectedScope = `${profileId}\0${managerId}\0${model.demo ? '1' : '0'}`;

  const swarms: WidgetSwarmSource[] = [];
  const rawCatalogRows = model.directoryReady && Array.isArray(model.directorySessions) && model.directorySessions.length > 0
    ? model.directorySessions
    : model.sessions;
  for (let i = 0; i < rawCatalogRows.length; i++) {
    const row = rawCatalogRows[i];
    if (!row || row.kind !== 'session') continue;
    const data = row.data();
    if (Wire.bool(data, 'archived') || Wire.bool(data, 'assistant')) continue;
    const swarmRec = Wire.object(data, 'swarm');
    const machineId = row.machine || '';
    const sessionId = row.session || row.id || '';
    if (Wire.bool(swarmRec, 'present', false)) {
      const workingCount = Wire.number(swarmRec, 'working_count', Wire.number(swarmRec, 'working', 0));
      const waitingCount = Wire.number(swarmRec, 'waiting_count', Wire.number(swarmRec, 'waiting', 0));
      const workerCount = Wire.number(swarmRec, 'worker_count', Wire.number(swarmRec, 'member_count', 0));
      swarms.push({
        machine: machineId,
        session: sessionId,
        swarmId: Wire.text(swarmRec, 'swarm_id') || Wire.text(swarmRec, 'id'),
        title: Wire.text(swarmRec, 'title') || row.title || '',
        active: Wire.bool(swarmRec, 'active', false) || workingCount > 0 || waitingCount > 0,
        workingCount: workingCount,
        waitingCount: waitingCount,
        totalCount: Math.max(workerCount, workingCount + waitingCount),
        doneThreads: Wire.number(swarmRec, 'done_threads', Wire.number(swarmRec, 'threads_done', 0)),
        totalThreads: Wire.number(swarmRec, 'total_threads', Wire.number(swarmRec, 'threads_total', 0))
      });
      continue;
    }
    const workers = Wire.rows(data, 'swarm_workers');
    if (workers.length > 0) {
      let workerCount = 0;
      let workingCount = 0;
      let waitingCount = 0;
      for (let j = 0; j < workers.length; j++) {
        const entry = workers[j];
        if (!Wire.text(entry, 'name')) continue;
        workerCount++;
        const st = Wire.text(entry, 'state').toLowerCase();
        if (st === 'working' || st === 'running') workingCount++;
        else if (st === 'waiting' || st === 'idle' || st === 'blocked') waitingCount++;
      }
      if (workerCount > 0) {
        swarms.push({
          machine: machineId,
          session: sessionId,
          swarmId: '',
          title: row.title || '',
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

  const meetings: WidgetMeetingSource[] = [];
  if (model.widgetMeetingsScope === expectedScope && Array.isArray(model.widgetMeetings)) {
    for (let i = 0; i < model.widgetMeetings.length; i++) {
      const rec = Wire.record(model.widgetMeetings[i]);
      const id = Wire.text(rec, 'id');
      if (!id) continue;
      const startRaw = rec['startMs'];
      const endRaw = rec['endMs'];
      const endAbsent = endRaw === undefined || endRaw === null;
      const endValid = endAbsent || (typeof endRaw === 'number' && Number.isFinite(endRaw));
      meetings.push({
        id: id,
        title: Wire.text(rec, 'title'),
        provider: Wire.text(rec, 'provider'),
        startMs: endValid && typeof startRaw === 'number' && Number.isFinite(startRaw) ? startRaw : null,
        endMs: endAbsent ? null : (typeof endRaw === 'number' && Number.isFinite(endRaw) ? endRaw : null),
        allDay: Wire.bool(rec, 'allDay', false),
        autoJoinEnabled: Wire.bool(rec, 'autoJoinEnabled', false),
        isPrivate: rec['isPrivate'] === false ? false : true
      });
    }
  }

  return buildWidgetCardsSnapshot({
    profileId: profileId,
    managerId: managerId,
    todos: todos,
    agents: agents,
    computers: computers,
    swarms: swarms,
    meetings: meetings,
    agentsNeedsYouCount: typeof model.agentsNeedsYouTotal === 'function'
      ? model.agentsNeedsYouTotal((): boolean => false) : undefined,
    todayTokens: resolveWidgetTodayTokens(model),
    pendingToggles: pendingToggles,
    reconcilePendingCount: model.unresolvedWrites.length + pendingToggles.length,
    updatedAt: Date.now(),
    demoMode: model.demo
  });
}

export function syncWidgetSnapshot(
  context: common.Context,
  snapshot: WidgetSnapshot,
  cardsSnapshot?: WidgetCardsSnapshot
): Promise<void> {
  return formSyncController.syncNow(context, snapshot, cardsSnapshot);
}

export function scheduleWidgetSnapshotSync(context: common.Context, model: ClientModel): void {
  if (!model.ready) return;
  formSyncController.scheduleFromModel(context, model);
}

export function clearWidgetSnapshot(context: common.Context, forgottenHubId: string = ''): Promise<void> {
  return formSyncController.clear(context, forgottenHubId);
}

/**
 * Prunes queued desktop widget todo toggles belonging to a forgotten Hub without clearing
 * toggles belonging to other still-paired Hubs.
 */
export async function prunePendingWidgetTogglesForHub(
  context: common.Context,
  forgottenHubId: string
): Promise<void> {
  if (!forgottenHubId) return;
  try {
    await widgetSharedStore.update<void>(
      context,
      [WIDGET_STORE_PENDING_TOGGLES_KEY],
      (current: Record<string, string>): WidgetStoreMutation<void> => {
        const cur = parsePendingTodoToggles(current[WIDGET_STORE_PENDING_TOGGLES_KEY] || '');
        const remaining = cur.filter((entry: WidgetPendingTodoToggle) => entry.profileId !== forgottenHubId);
        const writes: Record<string, string> = {};
        writes[WIDGET_STORE_PENDING_TOGGLES_KEY] = serializePendingTodoToggles(remaining);
        return { writes: writes, result: undefined };
      },
      WIDGET_PREFS_NAME
    );
  } catch (_) {}
}

/**
 * Reconciles interactive todo completion toggles queued from `TodosInteractiveWidget`:
 * - Strictly scopes execution to `(model.profile.id, model.profile.manager, model.demo)`.
 * - Expires entries older than 24h and drops entries for forgotten profiles or permanent 4xx errors.
 * - Preserves valid entries belonging to other paired Hubs until those Hubs become active.
 * - Retains retryable network/5xx errors in SQLite WAL for the next reconnect.
 */
export async function drainPendingWidgetTodoToggles(
  context: common.Context,
  model: ClientModel
): Promise<number> {
  if (!model.ready || (!model.connected && !model.demo)) return 0;
  let appliedCount = 0;
  let droppedCount = 0;
  try {
    const rawPending = await widgetSharedStore.get(
      context,
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      WIDGET_PREFS_NAME
    );
    const pending = parsePendingTodoToggles(rawPending);
    if (pending.length === 0) return 0;

    const knownProfileIds: string[] = [];
    if (Array.isArray(model.profiles)) {
      for (let i = 0; i < model.profiles.length; i++) {
        const pid = model.profiles[i]?.id;
        if (typeof pid === 'string' && pid.trim().length > 0) {
          knownProfileIds.push(pid.trim());
        }
      }
    }
    const activeProfileId = model.profile?.id || '';
    const activeManagerId = model.profile?.manager || '';
    const partitioned = partitionPendingTodoToggles(
      pending,
      activeProfileId,
      activeManagerId,
      model.demo,
      knownProfileIds,
      Date.now()
    );
    droppedCount += partitioned.droppedCount;

    const resolvedByKey = new Map<string, ResolvedTodoToggle>();
    for (let i = 0; i < partitioned.toApply.length; i++) {
      const entry = partitioned.toApply[i];
      const status = await model.applyWidgetTodoToggle(entry.todoId, entry.done, entry.managerId);
      const entryKey = `${entry.profileId}\0${entry.managerId}\0${entry.demoMode ? '1' : '0'}\0${entry.todoId}`;
      if (status === 'applied') {
        appliedCount++;
        resolvedByKey.set(entryKey, { done: entry.done, queuedAt: entry.queuedAt });
      } else if (status === 'drop') {
        droppedCount++;
        resolvedByKey.set(entryKey, { done: entry.done, queuedAt: entry.queuedAt });
      }
    }

    // Re-read inside an atomic transaction so any NEW toggle clicked while network calls ran is preserved!
    await widgetSharedStore.update<void>(
      context,
      [WIDGET_STORE_PENDING_TOGGLES_KEY],
      (current: Record<string, string>): WidgetStoreMutation<void> => {
        const latest = parsePendingTodoToggles(current[WIDGET_STORE_PENDING_TOGGLES_KEY] || '');
        const latestPart = partitionPendingTodoToggles(
          latest,
          activeProfileId,
          activeManagerId,
          model.demo,
          knownProfileIds,
          Date.now()
        );
        const keptActive: WidgetPendingTodoToggle[] = [];
        for (let i = 0; i < latestPart.toApply.length; i++) {
          const e = latestPart.toApply[i];
          const k = `${e.profileId}\0${e.managerId}\0${e.demoMode ? '1' : '0'}\0${e.todoId}`;
          const resolved = resolvedByKey.get(k);
          if (!resolved || e.done !== resolved.done || e.queuedAt > resolved.queuedAt) {
            keptActive.push(e);
          }
        }
        const merged = latestPart.keepForOtherProfiles.concat(keptActive);
        const writes: Record<string, string> = {};
        writes[WIDGET_STORE_PENDING_TOGGLES_KEY] = serializePendingTodoToggles(merged);
        return { writes: writes, result: undefined };
      },
      WIDGET_PREFS_NAME
    );

    if (appliedCount > 0 || droppedCount > 0) {
      await refreshWidgetFromModelNow(context, model);
    }
  } catch (_) {}
  return appliedCount;
}

export async function refreshWidgetFromModelNow(context: common.Context, model: ClientModel): Promise<void> {
  if (model.ready) {
    await formSyncController.syncFromModel(context, model, true);
    return;
  }
  const seq = formSyncController.currentSeq();
  try {
    const data = await widgetSharedStore.getMany(
      context,
      [WIDGET_SNAPSHOT_KEY, WIDGET_STORE_CARDS_KEY],
      WIDGET_PREFS_NAME
    );
    if (seq !== formSyncController.currentSeq()) return;
    const raw = data[WIDGET_SNAPSHOT_KEY] || '';
    const rawCards = data[WIDGET_STORE_CARDS_KEY] || '';
    const snap = buildWidgetSnapshot(raw ? JSON.parse(raw) as Record<string, Object> : defaultWidgetSnapshot());
    const cards = parseWidgetCardsSnapshot(rawCards);
    await formSyncController.apply(context, snap, cards, seq, 'refresh');
  } catch (_) {}
}
