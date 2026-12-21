import { Want } from '@kit.AbilityKit';
import { FormExtensionAbility, formBindingData, formInfo, formProvider } from '@kit.FormKit';
import {
  WIDGET_STORE_CARDS_KEY,
  WIDGET_STORE_FORM_DIMS_KEY,
  WIDGET_STORE_FORM_IDS_KEY,
  WIDGET_STORE_FORM_NAMES_KEY,
  WIDGET_STORE_NAME,
  WIDGET_STORE_PENDING_TOGGLES_KEY,
  WIDGET_STORE_SNAPSHOT_KEY,
  applyOptimisticTodoToggle,
  normalizeWidgetFormName,
  parsePendingTodoToggles,
  parseWidgetCardsSnapshot,
  parseWidgetFormEvent,
  serializePendingTodoToggles,
  serializeWidgetCardsSnapshot,
  toCardFormBindingObject,
  toOverviewWidgetBindingObject
} from '../core/WidgetCards';
import type { WidgetCardsSnapshot, WidgetFormName } from '../core/WidgetCards';
import {
  buildWidgetSnapshot,
  parseWidgetSnapshot,
  serializeWidgetSnapshot
} from '../core/WidgetSnapshot';
import type { WidgetSnapshot } from '../core/WidgetSnapshot';
import { widgetSharedStore } from '../platform/WidgetSharedStore';
import type { WidgetStoreMutation } from '../platform/WidgetSharedStore';

export const WIDGET_PREFS_NAME: string = WIDGET_STORE_NAME;
export const WIDGET_SNAPSHOT_KEY: string = WIDGET_STORE_SNAPSHOT_KEY;
export const WIDGET_FORM_IDS_KEY: string = WIDGET_STORE_FORM_IDS_KEY;
export const WIDGET_FORM_DIMS_KEY: string = WIDGET_STORE_FORM_DIMS_KEY;
export const WIDGET_FORM_NAMES_KEY: string = WIDGET_STORE_FORM_NAMES_KEY;
export const WIDGET_CARDS_SNAPSHOT_KEY: string = WIDGET_STORE_CARDS_KEY;
export const WIDGET_PENDING_TODO_TOGGLES_KEY: string = WIDGET_STORE_PENDING_TOGGLES_KEY;

function dimensionLabel(rawDimension: Object | undefined): string {
  const num = typeof rawDimension === 'number' ? rawDimension : Number(rawDimension);
  if (num === formInfo.FormDimension.Dimension_2_2) return '2*2';
  if (num === formInfo.FormDimension.Dimension_4_4) return '4*4';
  return '2*4';
}

function parseFormIds(raw: string): string[] {
  if (!raw) return [];
  try {
    const parsed = JSON.parse(raw) as Object;
    if (!Array.isArray(parsed)) return [];
    const items = parsed as Object[];
    const ids: string[] = [];
    for (const item of items) {
      if (typeof item === 'string' && item.trim().length > 0 && !ids.includes(item.trim())) {
        ids.push(item.trim());
      }
    }
    return ids;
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
      if (value === '2*2' || value === '2*4' || value === '4*4') {
        dims[key] = value as string;
      }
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

interface ToggleCommitOutput {
  changed: boolean;
  legacy: WidgetSnapshot;
  cards: WidgetCardsSnapshot;
  targets: string[];
  dims: Record<string, string>;
  names: Record<string, WidgetFormName>;
}

export default class PersonaFormAbility extends FormExtensionAbility {
  private buildBindingForForm(
    formName: WidgetFormName,
    dim: string,
    legacySnapshot: WidgetSnapshot,
    cardsSnapshot: WidgetCardsSnapshot
  ): formBindingData.FormBindingData {
    if (formName === 'PersonaWidgetCard') {
      return formBindingData.createFormBindingData(toOverviewWidgetBindingObject(legacySnapshot, cardsSnapshot, dim));
    }
    return formBindingData.createFormBindingData(toCardFormBindingObject(formName, cardsSnapshot, dim));
  }

  private async recordForm(formId: string, dimension?: string, formName?: WidgetFormName): Promise<void> {
    if (!formId) return;
    try {
      await widgetSharedStore.update<void>(
        this.context,
        [WIDGET_FORM_IDS_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          const ids = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '');
          const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');
          const writes: Record<string, string> = {};
          if (!ids.includes(formId)) {
            ids.push(formId);
            writes[WIDGET_FORM_IDS_KEY] = JSON.stringify(ids);
          }
          if (dimension) {
            dims[formId] = dimension;
            writes[WIDGET_FORM_DIMS_KEY] = JSON.stringify(dims);
          }
          if (formName) {
            names[formId] = formName;
            writes[WIDGET_FORM_NAMES_KEY] = JSON.stringify(names);
          }
          return { writes: writes, result: undefined };
        },
        WIDGET_PREFS_NAME
      );
    } catch (_) {}
  }

  private async forgetForm(formId: string): Promise<void> {
    if (!formId) return;
    try {
      await widgetSharedStore.update<void>(
        this.context,
        [WIDGET_FORM_IDS_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
        (current: Record<string, string>): WidgetStoreMutation<void> => {
          const ids = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '').filter((id: string) => id !== formId);
          const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');
          const nextDims: Record<string, string> = {};
          for (const key of Object.keys(dims)) {
            if (key !== formId) nextDims[key] = dims[key];
          }
          const nextNames: Record<string, WidgetFormName> = {};
          for (const key of Object.keys(names)) {
            if (key !== formId) nextNames[key] = names[key];
          }
          const writes: Record<string, string> = {};
          writes[WIDGET_FORM_IDS_KEY] = JSON.stringify(ids);
          writes[WIDGET_FORM_DIMS_KEY] = JSON.stringify(nextDims);
          writes[WIDGET_FORM_NAMES_KEY] = JSON.stringify(nextNames);
          return { writes: writes, result: undefined };
        },
        WIDGET_PREFS_NAME
      );
    } catch (_) {}
  }

  private async pushFormUpdate(formId: string, dimension?: string, formNameOverride?: WidgetFormName): Promise<void> {
    if (!formId) return;
    try {
      const data = await widgetSharedStore.getMany(
        this.context,
        [WIDGET_SNAPSHOT_KEY, WIDGET_CARDS_SNAPSHOT_KEY, WIDGET_FORM_DIMS_KEY, WIDGET_FORM_NAMES_KEY],
        WIDGET_PREFS_NAME
      );
      const legacy = parseWidgetSnapshot(data[WIDGET_SNAPSHOT_KEY] || '');
      const cards = parseWidgetCardsSnapshot(data[WIDGET_CARDS_SNAPSHOT_KEY] || '');
      const dims = parseFormDims(data[WIDGET_FORM_DIMS_KEY] || '');
      const names = parseFormNames(data[WIDGET_FORM_NAMES_KEY] || '');
      const dim = dimension || dims[formId] || '2*4';
      const formName = formNameOverride || names[formId] || 'PersonaWidgetCard';
      const binding = this.buildBindingForForm(formName, dim, legacy, cards);
      await formProvider.updateForm(formId, binding);
    } catch (_) {}
  }

  private async handleInteractiveTodoToggle(formId: string, todoId: string): Promise<void> {
    try {
      const committed = await widgetSharedStore.update<ToggleCommitOutput>(
        this.context,
        [
          WIDGET_SNAPSHOT_KEY,
          WIDGET_CARDS_SNAPSHOT_KEY,
          WIDGET_PENDING_TODO_TOGGLES_KEY,
          WIDGET_FORM_IDS_KEY,
          WIDGET_FORM_DIMS_KEY,
          WIDGET_FORM_NAMES_KEY
        ],
        (current: Record<string, string>): WidgetStoreMutation<ToggleCommitOutput> => {
          const cards = parseWidgetCardsSnapshot(current[WIDGET_CARDS_SNAPSHOT_KEY] || '');
          const queue = parsePendingTodoToggles(current[WIDGET_PENDING_TODO_TOGGLES_KEY] || '');
          const legacy = parseWidgetSnapshot(current[WIDGET_SNAPSHOT_KEY] || '');
          const formIds = parseFormIds(current[WIDGET_FORM_IDS_KEY] || '');
          const dims = parseFormDims(current[WIDGET_FORM_DIMS_KEY] || '');
          const names = parseFormNames(current[WIDGET_FORM_NAMES_KEY] || '');

          const applied = applyOptimisticTodoToggle(cards, queue, todoId, Date.now());
          if (!applied.changed) {
            return {
              writes: {},
              result: {
                changed: false,
                legacy: legacy,
                cards: cards,
                targets: [formId],
                dims: dims,
                names: names
              }
            };
          }

          const nextLegacy = buildWidgetSnapshot({
            needsYouCount: legacy.needsYouCount,
            workingCount: legacy.workingCount,
            unreadCount: legacy.unreadCount,
            topTitle: legacy.topTitle,
            todayTokens: legacy.todayTokens,
            openTodos: applied.snapshot.openTodos,
            updatedAt: applied.snapshot.updatedAt,
            demoMode: legacy.demoMode
          });

          const writes: Record<string, string> = {};
          writes[WIDGET_CARDS_SNAPSHOT_KEY] = serializeWidgetCardsSnapshot(applied.snapshot);
          writes[WIDGET_PENDING_TODO_TOGGLES_KEY] = serializePendingTodoToggles(applied.pendingToggles);
          writes[WIDGET_SNAPSHOT_KEY] = serializeWidgetSnapshot(nextLegacy);

          const targets = formIds.includes(formId) ? formIds : formIds.concat([formId]);
          return {
            writes: writes,
            result: {
              changed: true,
              legacy: nextLegacy,
              cards: applied.snapshot,
              targets: targets,
              dims: dims,
              names: names
            }
          };
        },
        WIDGET_PREFS_NAME
      );

      if (!committed.changed) {
        await this.pushFormUpdate(formId);
        return;
      }

      for (let i = 0; i < committed.targets.length; i++) {
        const targetId = committed.targets[i];
        const dim = committed.dims[targetId] || '2*4';
        const formName = committed.names[targetId] ||
          (targetId === formId ? 'TodosInteractiveWidget' : 'PersonaWidgetCard');
        const binding = this.buildBindingForForm(formName, dim, committed.legacy, committed.cards);
        formProvider.updateForm(targetId, binding).catch(() => {});
      }
    } catch (_) {
      await this.pushFormUpdate(formId);
    }
  }

  onAddForm(want: Want): formBindingData.FormBindingData {
    const params = want.parameters || {};
    const rawId = params[formInfo.FormParam.IDENTITY_KEY];
    const formId = typeof rawId === 'string' ? rawId : rawId !== undefined ? String(rawId) : '';
    const dim = dimensionLabel(params[formInfo.FormParam.DIMENSION_KEY]);
    const formName = normalizeWidgetFormName(params[formInfo.FormParam.NAME_KEY]);

    // Synchronous initial return uses cache-invalidated mirror; immediately followed by atomic SQLite WAL registration + authoritative refresh.
    const initialLegacy = parseWidgetSnapshot(
      widgetSharedStore.readSyncMirror(this.context, WIDGET_SNAPSHOT_KEY, WIDGET_PREFS_NAME)
    );
    const initialCards = parseWidgetCardsSnapshot(
      widgetSharedStore.readSyncMirror(this.context, WIDGET_CARDS_SNAPSHOT_KEY, WIDGET_PREFS_NAME)
    );

    if (formId) {
      this.recordForm(formId, dim, formName)
        .then(() => this.pushFormUpdate(formId, dim, formName))
        .catch(() => {});
    }
    return this.buildBindingForForm(formName, dim, initialLegacy, initialCards);
  }

  onCastToNormalForm(formId: string): void {
    void this.recordForm(formId);
  }

  onUpdateForm(formId: string, _wantParams?: Record<string, Object>): void {
    void this.pushFormUpdate(formId);
  }

  onFormEvent(formId: string, message: string): void {
    const parsed = parseWidgetFormEvent(message);
    if (parsed.op === 'toggle_todo' && parsed.todoId) {
      void this.handleInteractiveTodoToggle(formId, parsed.todoId);
      return;
    }
    void this.pushFormUpdate(formId);
  }

  onSizeChanged(formId: string, newDimension: formInfo.FormDimension, _newRect: formInfo.Rect): void {
    const dim = dimensionLabel(newDimension);
    this.recordForm(formId, dim)
      .then(() => this.pushFormUpdate(formId, dim))
      .catch(() => {});
  }

  onRemoveForm(formId: string): void {
    void this.forgetForm(formId);
  }
}
