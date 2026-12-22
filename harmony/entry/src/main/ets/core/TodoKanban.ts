/**
 * Pure TypeScript Task Workspace v2 Kanban Board & Directions grouping logic.
 *
 * Consumes the server's `board` projection from `GET /api/v1/todos` and
 * `GET /api/v1/modules/task-workspace/board`, and builds payloads for
 * `POST /api/v1/modules/task-workspace/reorganize`.
 *
 * NOTE: Section keys are supplied by generated `TODO_BOARD_SECTION_KEYS` (`TodoBoardWire.ets`)
 * so no wire enum or schema-owned type name from `schema/wire/*.schema.json` is hand-duplicated.
 */

export type KanbanBoardMode = 'status' | 'directions';

export const KANBAN_UNASSIGNED_COLUMN_KEY: string = '__unassigned__';
export const TASK_WORKSPACE_BOARD_PATH: string = '/api/v1/modules/task-workspace/board';
export const TASK_WORKSPACE_REORGANIZE_PATH: string = '/api/v1/modules/task-workspace/reorganize';

export interface KanbanBoardQuery {
  readonly direction?: string;
  readonly repository?: string;
  readonly includeOpenChildren?: boolean;
  readonly stale?: boolean;
  readonly staleHours?: number;
}

export interface KanbanTodoLookup {
  readonly id: string;
  readonly title: string;
  readonly notes: string;
  readonly done: boolean;
  readonly statusKey: string;
  readonly directionId: string;
  readonly directionName: string;
  readonly partOf: string;
  readonly priority: string;
  readonly dueLabel: string;
  readonly updatedAt: string;
  readonly hasPendingDecision: boolean;
}

export interface KanbanCard {
  readonly id: string;
  readonly title: string;
  readonly statusKey: string;
  readonly directionId: string;
  readonly directionLabel: string;
  readonly partOf: string;
  readonly parentTitle: string;
  readonly foldedCount: number;
  readonly childDone: number;
  readonly childTotal: number;
  readonly childNeedsYou: number;
  readonly hasPendingDecision: boolean;
  readonly priority: string;
  readonly dueLabel: string;
  readonly updatedAt: string;
  readonly notesPreview: string;
}

export interface KanbanDirectionOption {
  readonly directionId: string;
  readonly label: string;
  readonly isUnassigned: boolean;
}

export interface KanbanColumn {
  readonly key: string;
  readonly statusKey: string;
  readonly title: string;
  readonly directionId: string;
  readonly isStatus: boolean;
  readonly isUnassigned: boolean;
  readonly totalCount: number;
  readonly visibleCount: number;
  readonly doneCount: number;
  readonly cards: KanbanCard[];
}

export interface KanbanSummaryCounts {
  readonly openTotal: number;
  readonly done: number;
  readonly needsYou: number;
  readonly inProgress: number;
}

export interface KanbanBoardData {
  readonly statusColumns: KanbanColumn[];
  readonly directionColumns: KanbanColumn[];
  readonly directionOptions: KanbanDirectionOption[];
  readonly counts: KanbanSummaryCounts;
  readonly fromServerBoard: boolean;
}

export interface KanbanMoveRecord {
  readonly todoId: string;
  readonly todoTitle: string;
  readonly fromDirectionId: string;
  readonly toDirectionId: string;
  readonly toDirectionLabel: string;
}

export interface KanbanReorganizePayload {
  readonly ids: string[];
  readonly direction_id: string;
  readonly include_children?: boolean;
}

function asObj(raw: Object | null | undefined): Record<string, Object> | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  return raw as Record<string, Object>;
}

function asStr(obj: Record<string, Object> | null, key: string): string {
  if (!obj) return '';
  const v = obj[key];
  return typeof v === 'string' ? v : '';
}

function asInt(obj: Record<string, Object> | null, key: string): number {
  if (!obj) return 0;
  const v = obj[key];
  return typeof v === 'number' && Number.isFinite(v) ? Math.trunc(v) : 0;
}

export function normalizeKanbanStatusKey(raw: string, knownKeys: readonly string[]): string {
  if (knownKeys.includes(raw)) return raw;
  if (raw === 'checking') return 'pending_review';
  if (raw === 'working') return 'in_progress';
  if (raw === 'followup') return 'waiting';
  if (raw === 'not_started') return 'todo';
  return 'todo';
}

export function kanbanStatusLabelKey(key: string): string {
  const clean = (key || '').trim();
  return clean ? 'kanban_col_' + clean : 'kanban_col_todo';
}

export function buildTaskWorkspaceBoardPath(query?: KanbanBoardQuery): string {
  if (!query) return TASK_WORKSPACE_BOARD_PATH;
  const params: string[] = [];
  if (query.direction !== undefined && query.direction.trim()) {
    params.push('direction=' + encodeURIComponent(query.direction.trim()));
  }
  if (query.repository !== undefined && query.repository.trim()) {
    params.push('repository=' + encodeURIComponent(query.repository.trim()));
  }
  if (query.includeOpenChildren === true) {
    params.push('include_open_children=true');
  } else if (query.includeOpenChildren === false) {
    params.push('include_open_children=false');
  }
  if (query.stale === true) {
    params.push('stale=true');
  } else if (query.stale === false) {
    params.push('stale=false');
  }
  if (query.staleHours !== undefined && Number.isFinite(query.staleHours) && query.staleHours > 0) {
    params.push('stale_hours=' + encodeURIComponent(String(query.staleHours)));
  }
  return params.length > 0 ? TASK_WORKSPACE_BOARD_PATH + '?' + params.join('&') : TASK_WORKSPACE_BOARD_PATH;
}

export function buildReorganizePayload(
  todoIds: readonly string[],
  targetDirectionId: string,
  includeChildren?: boolean
): KanbanReorganizePayload {
  const cleanIds: string[] = [];
  const seen = new Set<string>();
  for (const id of todoIds) {
    const clean = (id || '').trim();
    if (!clean || seen.has(clean)) continue;
    seen.add(clean);
    cleanIds.push(clean);
  }
  if (includeChildren === true) {
    return {
      ids: cleanIds,
      direction_id: (targetDirectionId || '').trim(),
      include_children: true
    };
  }
  return {
    ids: cleanIds,
    direction_id: (targetDirectionId || '').trim()
  };
}

function clipNotes(raw: string): string {
  const firstLine = (raw || '').replace(/\r\n?/g, '\n').split('\n').map((s: string) => s.trim()).find((s: string) => s.length > 0) || '';
  if (firstLine.length <= 96) return firstLine;
  let end = 95;
  const code = firstLine.charCodeAt(end - 1);
  if (code >= 0xd800 && code <= 0xdbff) end--;
  return firstLine.slice(0, end) + '…';
}

/**
 * Projects a server board payload (or local todo fallback when board is absent)
 * into Status columns (strictly read-only, ordered by `visibleStatusOrder` from
 * generated `TODO_BOARD_SECTION_KEYS`) and Directions columns (supporting optimistic moves).
 */
export function buildKanbanBoardData(
  rawBoard: Object | null | undefined,
  visibleStatusOrder: readonly string[],
  items: readonly KanbanTodoLookup[],
  directionLabels: ReadonlyMap<string, string>,
  optimisticMoves: Readonly<Record<string, string>>,
  unassignedLabel: string,
  statusTitleResolver: (key: string) => string,
  allowedTodoIds?: ReadonlySet<string>
): KanbanBoardData {
  const itemById = new Map<string, KanbanTodoLookup>();
  for (const item of items) {
    if (item.id) itemById.set(item.id, item);
  }

  const boardObj = asObj(rawBoard);
  const rawStatusGroups = boardObj && Array.isArray(boardObj['status_groups'])
    ? (boardObj['status_groups'] as Object[])
    : [];
  const rawDirectionGroups = boardObj && Array.isArray(boardObj['direction_groups'])
    ? (boardObj['direction_groups'] as Object[])
    : [];
  const rawPendingDecisions = boardObj && Array.isArray(boardObj['pending_decisions'])
    ? (boardObj['pending_decisions'] as Object[])
    : [];

  const pendingDecisionIds = new Set<string>();
  for (const dec of rawPendingDecisions) {
    const decObj = asObj(dec);
    const tid = asStr(decObj, 'todo_id');
    if (tid) pendingDecisionIds.add(tid);
  }

  const directionByTodo = new Map<string, string>();
  const resolvedDirLabels = new Map<string, string>();
  directionLabels.forEach((label: string, id: string) => {
    if (id.trim()) resolvedDirLabels.set(id.trim(), label.trim() || id.trim());
  });
  for (const item of items) {
    if (item.directionId && item.directionName && !resolvedDirLabels.has(item.directionId)) {
      resolvedDirLabels.set(item.directionId, item.directionName);
    }
  }

  const directionDoneCounts = new Map<string, number>();
  const directionOrder: string[] = [];
  const ensureDirectionOrder = (dirId: string): void => {
    if (dirId && !directionOrder.includes(dirId)) directionOrder.push(dirId);
  };

  let unassignedDone = 0;
  for (const rawDg of rawDirectionGroups) {
    const dg = asObj(rawDg);
    if (!dg) continue;
    const dirId = asStr(dg, 'direction_id').trim();
    const label = asStr(dg, 'label').trim();
    const countsObj = asObj(dg['counts']);
    const done = allowedTodoIds ? 0 : asInt(countsObj, 'done');
    if (!dirId) {
      unassignedDone += done;
    } else {
      ensureDirectionOrder(dirId);
      if (label) resolvedDirLabels.set(dirId, label);
      if (!allowedTodoIds) {
        directionDoneCounts.set(dirId, Math.max(directionDoneCounts.get(dirId) || 0, done));
      }
    }
    const todoIds = Array.isArray(dg['todo_ids']) ? (dg['todo_ids'] as Object[]) : [];
    for (const rawTid of todoIds) {
      if (typeof rawTid === 'string' && rawTid.trim()) {
        directionByTodo.set(rawTid.trim(), dirId);
      }
    }
  }

  directionLabels.forEach((_label: string, id: string) => {
    ensureDirectionOrder(id.trim());
  });

  const effectiveDirectionOf = (todoId: string, fallbackDir: string): string => {
    if (Object.prototype.hasOwnProperty.call(optimisticMoves, todoId)) {
      return (optimisticMoves[todoId] || '').trim();
    }
    const fromBoard = directionByTodo.get(todoId);
    if (fromBoard !== undefined) return fromBoard;
    return (fallbackDir || '').trim();
  };

  const statusColumns: KanbanColumn[] = [];
  const allOpenCards: KanbanCard[] = [];
  const placedOpenIds = new Set<string>();
  const fromServerBoard = rawStatusGroups.length > 0;

  if (fromServerBoard) {
    const groupsByKey = new Map<string, { totalCount: number; visibleCount: number; cards: KanbanCard[] }>();
    for (const rawSg of rawStatusGroups) {
      const sg = asObj(rawSg);
      if (!sg) continue;
      const key = normalizeKanbanStatusKey(asStr(sg, 'key'), visibleStatusOrder);
      const totalCount = asInt(sg, 'total_count');
      const visibleCount = asInt(sg, 'visible_count');
      const rawEntries = Array.isArray(sg['entries']) ? (sg['entries'] as Object[]) : [];
      const cards: KanbanCard[] = [];
      for (const rawEntry of rawEntries) {
        const entry = asObj(rawEntry);
        if (!entry) continue;
        const todoId = asStr(entry, 'todo_id').trim();
        if (!todoId) continue;
        if (allowedTodoIds && !allowedTodoIds.has(todoId)) continue;
        const lookup = itemById.get(todoId);
        const dirId = effectiveDirectionOf(todoId, lookup?.directionId || '');
        const dirLabel = dirId ? (resolvedDirLabels.get(dirId) || lookup?.directionName || dirId) : unassignedLabel;
        const childObj = asObj(entry['child_summary']);
        const card: KanbanCard = {
          id: todoId,
          title: lookup?.title || todoId,
          statusKey: key,
          directionId: dirId,
          directionLabel: dirLabel,
          partOf: asStr(entry, 'part_of').trim() || lookup?.partOf || '',
          parentTitle: asStr(entry, 'parent_title').trim(),
          foldedCount: asInt(entry, 'folded_count'),
          childDone: asInt(childObj, 'done'),
          childTotal: asInt(childObj, 'total'),
          childNeedsYou: asInt(childObj, 'needs_you'),
          hasPendingDecision: (lookup?.hasPendingDecision === true) || pendingDecisionIds.has(todoId),
          priority: lookup?.priority || '',
          dueLabel: lookup?.dueLabel || '',
          updatedAt: lookup?.updatedAt || '',
          notesPreview: lookup ? clipNotes(lookup.notes) : ''
        };
        cards.push(card);
        if (key !== 'done' && key !== 'cancelled' && !placedOpenIds.has(todoId)) {
          placedOpenIds.add(todoId);
          allOpenCards.push(card);
        } else if (allowedTodoIds && key === 'done') {
          if (!dirId) unassignedDone++;
          else directionDoneCounts.set(dirId, (directionDoneCounts.get(dirId) || 0) + 1);
        }
      }
      const existingBucket = groupsByKey.get(key);
      if (existingBucket) {
        const seenCardIds = new Set<string>(existingBucket.cards.map((c: KanbanCard) => c.id));
        const mergedCards = existingBucket.cards.slice();
        for (const card of cards) {
          if (!seenCardIds.has(card.id)) {
            seenCardIds.add(card.id);
            mergedCards.push(card);
          }
        }
        groupsByKey.set(key, {
          totalCount: allowedTodoIds
            ? mergedCards.length
            : Math.max(mergedCards.length, existingBucket.totalCount + Math.max(totalCount, cards.length)),
          visibleCount: allowedTodoIds
            ? mergedCards.length
            : Math.max(mergedCards.length, existingBucket.visibleCount + Math.max(visibleCount, cards.length)),
          cards: mergedCards
        });
      } else {
        groupsByKey.set(key, {
          totalCount: allowedTodoIds ? cards.length : Math.max(totalCount, cards.length),
          visibleCount: allowedTodoIds ? cards.length : Math.max(visibleCount, cards.length),
          cards
        });
      }
    }

    for (const statusKey of visibleStatusOrder) {
      const bucket = groupsByKey.get(statusKey);
      statusColumns.push({
        key: statusKey,
        statusKey,
        title: statusTitleResolver(statusKey),
        directionId: '',
        isStatus: true,
        isUnassigned: false,
        totalCount: bucket ? bucket.totalCount : 0,
        visibleCount: bucket ? bucket.visibleCount : 0,
        doneCount: statusKey === 'done' && bucket ? bucket.totalCount : 0,
        cards: bucket ? bucket.cards : []
      });
    }
  } else {
    const byStatus = new Map<string, KanbanCard[]>();
    for (const k of visibleStatusOrder) byStatus.set(k, []);
    for (const item of items) {
      if (allowedTodoIds && !allowedTodoIds.has(item.id)) continue;
      const key = item.done ? 'done' : normalizeKanbanStatusKey(item.statusKey, visibleStatusOrder);
      const dirId = effectiveDirectionOf(item.id, item.directionId);
      if (dirId) ensureDirectionOrder(dirId);
      const dirLabel = dirId ? (resolvedDirLabels.get(dirId) || item.directionName || dirId) : unassignedLabel;
      const card: KanbanCard = {
        id: item.id,
        title: item.title || item.id,
        statusKey: key,
        directionId: dirId,
        directionLabel: dirLabel,
        partOf: item.partOf,
        parentTitle: '',
        foldedCount: 0,
        childDone: 0,
        childTotal: 0,
        childNeedsYou: 0,
        hasPendingDecision: item.hasPendingDecision,
        priority: item.priority,
        dueLabel: item.dueLabel,
        updatedAt: item.updatedAt,
        notesPreview: clipNotes(item.notes)
      };
      const list = byStatus.get(key) || [];
      list.push(card);
      byStatus.set(key, list);
      if (key !== 'done' && key !== 'cancelled' && !placedOpenIds.has(item.id)) {
        placedOpenIds.add(item.id);
        allOpenCards.push(card);
      } else if (key === 'done') {
        if (!dirId) unassignedDone++;
        else directionDoneCounts.set(dirId, (directionDoneCounts.get(dirId) || 0) + 1);
      }
    }
    for (const statusKey of visibleStatusOrder) {
      const cards = byStatus.get(statusKey) || [];
      statusColumns.push({
        key: statusKey,
        statusKey,
        title: statusTitleResolver(statusKey),
        directionId: '',
        isStatus: true,
        isUnassigned: false,
        totalCount: cards.length,
        visibleCount: cards.length,
        doneCount: statusKey === 'done' ? cards.length : 0,
        cards
      });
    }
  }

  const cardsByDirection = new Map<string, KanbanCard[]>();
  const unassignedCards: KanbanCard[] = [];
  for (const card of allOpenCards) {
    if (!card.directionId) {
      unassignedCards.push(card);
    } else {
      ensureDirectionOrder(card.directionId);
      const existing = cardsByDirection.get(card.directionId);
      if (existing) existing.push(card);
      else cardsByDirection.set(card.directionId, [card]);
    }
  }

  const directionColumns: KanbanColumn[] = [
    {
      key: KANBAN_UNASSIGNED_COLUMN_KEY,
      statusKey: '',
      title: unassignedLabel,
      directionId: '',
      isStatus: false,
      isUnassigned: true,
      totalCount: unassignedCards.length + unassignedDone,
      visibleCount: unassignedCards.length,
      doneCount: unassignedDone,
      cards: unassignedCards
    }
  ];

  const directionOptions: KanbanDirectionOption[] = [
    { directionId: '', label: unassignedLabel, isUnassigned: true }
  ];

  for (const dirId of directionOrder) {
    const label = resolvedDirLabels.get(dirId) || dirId;
    const cards = cardsByDirection.get(dirId) || [];
    const doneCount = directionDoneCounts.get(dirId) || 0;
    directionColumns.push({
      key: dirId,
      statusKey: '',
      title: label,
      directionId: dirId,
      isStatus: false,
      isUnassigned: false,
      totalCount: cards.length + doneCount,
      visibleCount: cards.length,
      doneCount,
      cards
    });
    directionOptions.push({ directionId: dirId, label, isUnassigned: false });
  }

  const countsObj = !allowedTodoIds && boardObj ? asObj(boardObj['counts']) : null;
  const counts: KanbanSummaryCounts = countsObj
    ? {
      openTotal: asInt(countsObj, 'open_total'),
      done: asInt(countsObj, 'done'),
      needsYou: asInt(countsObj, 'needs_you'),
      inProgress: asInt(countsObj, 'in_progress')
    }
    : {
      openTotal: allOpenCards.length,
      done: (statusColumns.find((c: KanbanColumn) => c.key === 'done')?.visibleCount) || 0,
      needsYou: (statusColumns.find((c: KanbanColumn) => c.key === 'needs_you')?.visibleCount) || 0,
      inProgress: (statusColumns.find((c: KanbanColumn) => c.key === 'in_progress')?.visibleCount) || 0
    };

  return {
    statusColumns,
    directionColumns,
    directionOptions,
    counts,
    fromServerBoard
  };
}
