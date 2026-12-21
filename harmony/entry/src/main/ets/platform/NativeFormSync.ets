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
  normalizeWidgetFormName,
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
import { widgetSharedStore } from './WidgetSharedStore';
import type { WidgetStoreMutation } from './WidgetSharedStore';

const WIDGET_SYNC_DEBOUNCE_MS: number = 600;

function parseFormIds(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const out: string[] = [];
    for (const item of items) {
      if (typeof item === 'string' && item.trim().length > 0 && !out.includes(item.trim())) {
        out.push(item.trim());
      }
    }
    return out;
  } catch (_) {
    return [];
  }
}

function parseFormDims(raw: string): Record<string, string> {
  const dims: Record<string, string> = {};
  if (!raw) return dims;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return dims;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      const value = rec[key];
      if (value === '2*2' || value === '2*4' || value === '4*4') dims[key] = value as string;
    }
  } catch (_) {}
  return dims;
}

function parseFormNames(raw: string): Record<string, WidgetFormName> {
  const names: Record<string, WidgetFormName> = {};
  if (!raw) return names;
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return names;
    const rec = parsed as Record<string, Object>;
    for (const key of Object.keys(rec)) {
      names[key] = normalizeWidgetFormName(rec[key]);
    }
  } catch (_) {}
  return names;
}

interface WidgetApplyBatch {
  formIds: string[];
  dims: Record<string, string>;
  names: Record<string, WidgetFormName>;
  effectiveCards: WidgetCardsSnapshot;
}

async function applyWidgetSnapshot(
  context: common.Context,
  snapshot: WidgetSnapshot,
  cardsSnapshot?: WidgetCardsSnapshot
): Promise<void> {
  try {
    const serialized = serializeWidgetSnapshot(snapshot);
    const batch = await widgetSharedStore.update<WidgetApplyBatch>(
      context,
      [
        WIDGET_STORE_CARDS_KEY,
        WIDGET_FORM_IDS_KEY,
        WIDGET_FORM_DIMS_KEY,
        WIDGET_STORE_FORM_NAMES_KEY
      ],
      (current: Record<string, string>): WidgetStoreMutation<WidgetApplyBatch> => {
        const writes: Record<string, string> = {};
        writes[WIDGET_SNAPSHOT_KEY] = serialized;
        if (cardsSnapshot) {
          writes[WIDGET_STORE_CARDS_KEY] = serializeWidgetCardsSnapshot(cardsSnapshot);
        }
        const effectiveCards = cardsSnapshot || parseWidgetCardsSnapshot(current[WIDGET_STORE_CARDS_KEY] || '');
        return {
          writes: writes,
          result: {
            formIds: parseFormIds(current[WIDGET_FORM_IDS_KEY] || ''),
            dims: parseFormDims(current[WIDGET_FORM_DIMS_KEY] || ''),
            names: parseFormNames(current[WIDGET_STORE_FORM_NAMES_KEY] || ''),
            effectiveCards: effectiveCards
          }
        };
      },
      WIDGET_PREFS_NAME
    );

    const staleIds: string[] = [];
    for (const formId of batch.formIds) {
      try {
        const dim = batch.dims[formId] || '2*4';
        const formName = batch.names[formId] || 'PersonaWidgetCard';
        const payload = formName === 'PersonaWidgetCard'
          ? toOverviewWidgetBindingObject(snapshot, batch.effectiveCards, dim)
          : toCardFormBindingObject(formName, batch.effectiveCards, dim);
        const binding = formBindingData.createFormBindingData(payload);
        await formProvider.updateForm(formId, binding);
      } catch (err) {
        // Prune ONLY permanent FormKit errors (16501001 non-existent, 16501003 not owned).
        if (isPermanentFormUpdateError(err as Object)) {
          staleIds.push(formId);
        }
      }
    }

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
        WIDGET_PREFS_NAME
      );
    }
  } catch (_) {}
}

class NativeFormSyncController {
  private debounceTimer: number = -1;
  private pendingContext: common.Context | undefined;
  private pendingModel: ClientModel | undefined;
  private lastSerialized: string = '';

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
    const rawPending = await widgetSharedStore.get(
      context,
      WIDGET_STORE_PENDING_TOGGLES_KEY,
      WIDGET_PREFS_NAME
    );
    const pending = parsePendingTodoToggles(rawPending);
    const legacy = buildWidgetSnapshotFromModel(model);
    const cards = buildWidgetCardsSnapshotFromModel(model, pending);
    const serialized = serializeWidgetSnapshot(legacy) + '|' + serializeWidgetCardsSnapshot(cards);
    if (!force && serialized === this.lastSerialized) return;
    this.lastSerialized = serialized;
    await applyWidgetSnapshot(context, legacy, cards);
  }

  async syncNow(context: common.Context, snapshot: WidgetSnapshot, cards?: WidgetCardsSnapshot): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingModel = undefined;
    const clean = buildWidgetSnapshot(snapshot);
    this.lastSerialized = serializeWidgetSnapshot(clean) + '|' + (cards ? serializeWidgetCardsSnapshot(cards) : '');
    await applyWidgetSnapshot(context, clean, cards);
  }

  async clear(context: common.Context, forgottenHubId: string = ''): Promise<void> {
    if (this.debounceTimer !== -1) {
      clearTimeout(this.debounceTimer);
      this.debounceTimer = -1;
    }
    this.pendingContext = undefined;
    this.pendingModel = undefined;
    const empty = defaultWidgetSnapshot();
    const emptyCards = defaultWidgetCardsSnapshot();
    this.lastSerialized = serializeWidgetSnapshot(empty) + '|' + serializeWidgetCardsSnapshot(emptyCards);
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
    await applyWidgetSnapshot(context, empty, emptyCards);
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

    const resolvedKeys = new Set<string>();
    for (let i = 0; i < partitioned.toApply.length; i++) {
      const entry = partitioned.toApply[i];
      const status = await model.applyWidgetTodoToggle(entry.todoId, entry.done, entry.managerId);
      const entryKey = `${entry.profileId}\0${entry.managerId}\0${entry.demoMode ? '1' : '0'}\0${entry.todoId}`;
      if (status === 'applied') {
        appliedCount++;
        resolvedKeys.add(entryKey);
      } else if (status === 'drop') {
        droppedCount++;
        resolvedKeys.add(entryKey);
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
          if (!resolvedKeys.has(k)) {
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
  try {
    const data = await widgetSharedStore.getMany(
      context,
      [WIDGET_SNAPSHOT_KEY, WIDGET_STORE_CARDS_KEY],
      WIDGET_PREFS_NAME
    );
    const raw = data[WIDGET_SNAPSHOT_KEY] || '';
    const rawCards = data[WIDGET_STORE_CARDS_KEY] || '';
    const snap = buildWidgetSnapshot(raw ? JSON.parse(raw) as Record<string, Object> : defaultWidgetSnapshot());
    const cards = parseWidgetCardsSnapshot(rawCards);
    await applyWidgetSnapshot(context, snap, cards);
  } catch (_) {}
}
