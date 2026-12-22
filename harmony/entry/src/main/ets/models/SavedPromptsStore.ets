import { pasteboard } from '@kit.BasicServicesKit';
import { pinnedSavedPrompts, savedPromptPlacementProjection } from '../core/SavedPromptPlacements';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import type { SavedPrompt } from '../core/SavedPrompts';
import {
  decodeSavedPromptsCache,
  DEMO_SAVED_PROMPTS,
  encodeSavedPromptsCache,
  insertSavedPromptText,
  normalizeSavedPromptText,
  parseSavedPromptResponse,
  parseSavedPromptsResponse,
  SAVED_PROMPT_NAME_MAX,
  SAVED_PROMPT_TEXT_MAX,
  SAVED_PROMPTS_CACHE_KEY,
  SAVED_PROMPTS_MAX,
  SAVED_PROMPTS_PATH,
  savedPromptsConcernsManager,
  swapSavedPromptOrder,
  validateSavedPromptName,
  validateSavedPromptText
} from '../core/SavedPrompts';
import { tr, trError } from '../design/Strings';
import { Haptics } from '../platform/Haptics';
import { HttpFailure } from '../platform/HubTransport';
import type { ClientModel, ClientViewLease } from './ClientModel';
import { segment } from './HubRepository';
import { toastCenter } from './ToastCenter';
import { Wire } from './Wire';

export type SavedPromptsLoadState = 'idle' | 'loading' | 'ready' | 'failed';
export type SavedPromptsMode = 'hub' | 'local';

@ObservedV2
export class SavedPromptsStore {
  @Trace state: SavedPromptsLoadState = 'idle';
  @Trace mode: SavedPromptsMode = 'hub';
  @Trace prompts: SavedPrompt[] = [];
  @Trace pendingIds: string[] = [];
  @Trace error: string = '';

  private boundModel: ClientModel | undefined = undefined;
  private boundScope: string = '';
  private boundGeneration: number = -1;
  private boundDemo: boolean = false;
  private boundConnected: boolean = false;
  private scopeEpoch: number = 0;
  private readSeq: number = 0;
  private stopObservingEvents: (() => void) | undefined = undefined;

  configure(model: ClientModel): boolean {
    const scope = model.scope();
    const generation = model.connectionGeneration();
    const demo = model.demo;
    const connected = model.connected;
    const identityChanged =
      model !== this.boundModel ||
      scope !== this.boundScope ||
      generation !== this.boundGeneration ||
      demo !== this.boundDemo;

    if (identityChanged) {
      if (this.stopObservingEvents) {
        this.stopObservingEvents();
        this.stopObservingEvents = undefined;
      }
      this.scopeEpoch++;
      this.readSeq++;
      this.boundModel = model;
      this.boundScope = scope;
      this.boundGeneration = generation;
      this.boundDemo = demo;
      this.boundConnected = connected;
      this.prompts = [];
      this.pendingIds = [];
      this.error = '';
      this.mode = demo ? 'local' : 'hub';
      this.state = 'idle';
      this.stopObservingEvents = model.observeEvents((payload: string, type: string) => {
        this.handleModelEvent(model, payload, type);
      });
      void this.refresh(model);
      return true;
    }

    if (connected !== this.boundConnected) {
      this.boundConnected = connected;
      void this.refresh(model);
      return true;
    }
    return false;
  }

  private handleModelEvent(model: ClientModel, payload: string, type: string): void {
    if (model !== this.boundModel) return;
    if (type === 'hello') {
      void this.refresh(model);
      return;
    }
    if (type === 'assistant_saved_prompts') {
      const eventData = Wire.parse(payload);
      const eventManager = Wire.text(eventData, 'manager');
      if (savedPromptsConcernsManager(eventManager, model.profile.manager)) {
        void this.refresh(model);
      }
    }
  }

  private configureIfNeeded(model: ClientModel): void {
    if (
      model !== this.boundModel ||
      model.scope() !== this.boundScope ||
      model.connectionGeneration() !== this.boundGeneration ||
      model.demo !== this.boundDemo
    ) {
      this.configure(model);
    }
  }

  private matchesScope(model: ClientModel, epoch: number): boolean {
    return (
      epoch === this.scopeEpoch &&
      model === this.boundModel &&
      model.scope() === this.boundScope &&
      model.connectionGeneration() === this.boundGeneration &&
      model.owns(this.boundGeneration, this.boundScope)
    );
  }

  promptsFor(model: ClientModel): SavedPrompt[] {
    const prompts = this.prompts;
    return this.matchesScope(model, this.scopeEpoch) ? prompts : [];
  }

  private isUnsupportedStatus(error: Object): boolean {
    return error instanceof HttpFailure && [404, 405, 501].includes(error.status);
  }

  private isOfflineFailure(model: ClientModel, error: Object): boolean {
    if (!model.connected) return true;
    if (error instanceof HttpFailure) {
      return error.status === 0 && error.code !== 'request_updated';
    }
    return false;
  }

  private formatFailure(error: Object, fallbackKey: string = 'failed'): string {
    if (error instanceof HttpFailure) {
      if (error.userMessage && error.userMessage.trim()) {
        return error.userMessage.trim();
      }
      if (error.code) {
        return trError(error.code);
      }
    }
    const msg = error instanceof Error ? error.message : '';
    return msg ? trError(msg) : tr(fallbackKey);
  }

  private setPending(id: string, active: boolean): void {
    if (active) {
      if (!this.pendingIds.includes(id)) {
        this.pendingIds = this.pendingIds.concat([id]);
      }
    } else {
      this.pendingIds = this.pendingIds.filter((entry: string) => entry !== id);
    }
  }

  isPending(id: string): boolean {
    return this.pendingIds.includes(id);
  }

  private async writeCache(lease: ClientViewLease, prompts: readonly SavedPrompt[]): Promise<void> {
    if (!lease.valid()) return;
    try {
      await lease.write(encodeSavedPromptsCache(prompts));
    } catch (_) {
      // Cache persistence is best-effort and must not fail user edits.
    }
  }

  async refresh(model: ClientModel): Promise<void> {
    this.configureIfNeeded(model);
    const epoch = this.scopeEpoch;
    const seq = ++this.readSeq;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const lease = model.captureView(SAVED_PROMPTS_CACHE_KEY);

    if (this.prompts.length === 0) {
      this.state = 'loading';
    }

    let rawCache = '';
    try {
      rawCache = await lease.read();
    } catch (_) {
      rawCache = '';
    }
    if (!this.matchesScope(model, epoch) || seq !== this.readSeq) return;

    if (model.demo) {
      this.mode = 'local';
      if (!rawCache) {
        const seeded = DEMO_SAVED_PROMPTS.slice();
        this.prompts = seeded;
        this.state = 'ready';
        this.error = '';
        await this.writeCache(lease, seeded);
      } else {
        this.prompts = decodeSavedPromptsCache(rawCache);
        this.state = 'ready';
        this.error = '';
      }
      return;
    }

    const cached = decodeSavedPromptsCache(rawCache);
    if (cached.length > 0 && this.prompts.length === 0) {
      this.prompts = cached;
      this.state = 'ready';
    }

    if (!model.connected) {
      this.mode = 'local';
      this.prompts = cached.length > 0 ? cached : this.prompts;
      this.state = 'ready';
      this.error = '';
      return;
    }

    try {
      const response = await model.repo().call(
        SAVED_PROMPTS_PATH,
        'GET',
        {},
        '',
        () => model.owns(generation, scope)
      );
      if (!this.matchesScope(model, epoch) || seq !== this.readSeq) return;
      const remote = parseSavedPromptsResponse(response);
      this.mode = 'hub';
      this.prompts = remote;
      this.state = 'ready';
      this.error = '';
      await this.writeCache(lease, remote);
    } catch (error) {
      if (!this.matchesScope(model, epoch) || seq !== this.readSeq) return;
      const errObj = error as Object;
      if (this.isUnsupportedStatus(errObj) || this.isOfflineFailure(model, errObj)) {
        this.mode = 'local';
        this.prompts = cached.length > 0 ? cached : this.prompts;
        this.state = 'ready';
        this.error = '';
        return;
      }
      this.error = this.formatFailure(errObj, 'failed');
      this.state = this.prompts.length > 0 ? 'ready' : 'failed';
    }
  }

  async save(
    model: ClientModel,
    editingId: string | undefined,
    rawName: string,
    rawText: string
  ): Promise<boolean> {
    this.configureIfNeeded(model);
    const id = (editingId || '').trim();
    const nameCheck = validateSavedPromptName(rawName, this.prompts, id);
    if (!nameCheck.valid) {
      this.error = tr(nameCheck.errorKey)
        .replace('{name}', nameCheck.value)
        .replace('{max}', String(SAVED_PROMPT_NAME_MAX));
      Haptics.error();
      return false;
    }
    const textCheck = validateSavedPromptText(rawText);
    if (!textCheck.valid) {
      this.error = tr(textCheck.errorKey).replace('{max}', String(SAVED_PROMPT_TEXT_MAX));
      Haptics.error();
      return false;
    }
    if (!id && this.prompts.length >= SAVED_PROMPTS_MAX) {
      this.error = tr('saved_prompts_limit_reached').replace('{max}', String(SAVED_PROMPTS_MAX));
      Haptics.error();
      return false;
    }

    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const lease = model.captureView(SAVED_PROMPTS_CACHE_KEY);
    const pendingKey = id || '__new__';
    if (this.isPending(pendingKey)) return false;

    this.setPending(pendingKey, true);
    this.error = '';

    try {
      if (model.demo || this.mode === 'local' || !model.connected) {
        return await this.saveLocally(model, epoch, lease, id, nameCheck.value, textCheck.value);
      }

      const path = id ? SAVED_PROMPTS_PATH + '/' + segment(id) : SAVED_PROMPTS_PATH;
      if (model.operationBlocked(path)) {
        this.error = tr('pending_action');
        Haptics.error();
        return false;
      }

      const method = id ? 'PUT' : 'POST';
      const body: Record<string, Object> = {};
      body['name'] = nameCheck.value;
      body['text'] = textCheck.value;
      const response = await model.repo().call(
        path,
        method,
        body,
        '',
        () => model.owns(generation, scope)
      );
      if (!this.matchesScope(model, epoch)) return false;
      const saved = parseSavedPromptResponse(response);
      if (!saved) {
        this.error = tr('failed');
        Haptics.error();
        return false;
      }
      this.readSeq++;
      const targetId = id || saved.id;
      const hasTarget = this.prompts.some((p: SavedPrompt) => p.id === targetId);
      const next = hasTarget
        ? this.prompts.map((p: SavedPrompt) => (p.id === targetId ? saved : p))
        : this.prompts.concat([saved]);
      this.prompts = next;
      this.state = 'ready';
      this.error = '';
      await this.writeCache(lease, next);
      Haptics.success();
      toastCenter.success(tr('saved_prompts_saved_toast'));
      return true;
    } catch (error) {
      if (!this.matchesScope(model, epoch)) return false;
      const errObj = error as Object;
      if (errObj instanceof HttpFailure && ([405, 501].includes(errObj.status) || (!id && errObj.status === 404))) {
        return await this.saveLocally(model, epoch, lease, id, nameCheck.value, textCheck.value);
      }
      this.error = this.formatFailure(errObj, 'failed');
      Haptics.error();
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.setPending(pendingKey, false);
      }
    }
  }

  private async saveLocally(
    model: ClientModel,
    epoch: number,
    lease: ClientViewLease,
    id: string,
    cleanName: string,
    cleanText: string
  ): Promise<boolean> {
    const now = new Date().toISOString();
    let next: SavedPrompt[];
    if (id) {
      const existing = this.prompts.find((p: SavedPrompt) => p.id === id);
      if (!existing) {
        this.error = tr('failed');
        Haptics.error();
        return false;
      }
      const updated: SavedPrompt = {
        id: existing.id,
        name: cleanName,
        text: cleanText,
        created_at: existing.created_at || now,
        updated_at: now
      };
      next = this.prompts.map((p: SavedPrompt) => (p.id === id ? updated : p));
    } else {
      const created: SavedPrompt = {
        id: 'local-sp-' + String(Date.now()) + '-' + String(this.prompts.length + 1),
        name: cleanName,
        text: cleanText,
        created_at: now,
        updated_at: now
      };
      next = this.prompts.concat([created]);
    }
    if (!this.matchesScope(model, epoch)) return false;
    this.readSeq++;
    this.mode = 'local';
    this.prompts = next;
    this.state = 'ready';
    this.error = '';
    await this.writeCache(lease, next);
    Haptics.success();
    toastCenter.success(tr('saved_prompts_saved_toast'));
    return true;
  }

  async move(model: ClientModel, id: string, direction: -1 | 1): Promise<boolean> {
    this.configureIfNeeded(model);
    const reordered = swapSavedPromptOrder(this.prompts, id, direction);
    const changed = reordered.some((p: SavedPrompt, index: number) => p.id !== this.prompts[index]?.id);
    if (!changed || this.isPending(id)) return false;

    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const lease = model.captureView(SAVED_PROMPTS_CACHE_KEY);
    this.setPending(id, true);

    try {
      if (model.demo || this.mode === 'local' || !model.connected) {
        return await this.moveLocally(model, epoch, lease, reordered);
      }

      const path = SAVED_PROMPTS_PATH + '/order';
      if (model.operationBlocked(path)) {
        toastCenter.error(tr('pending_action'));
        return false;
      }
      const ids: string[] = reordered.map((p: SavedPrompt) => p.id);
      const orderBody: Record<string, Object> = {};
      orderBody['ids'] = ids;
      const response = await model.repo().call(
        path,
        'PUT',
        orderBody,
        '',
        () => model.owns(generation, scope)
      );
      if (!this.matchesScope(model, epoch)) return false;
      this.readSeq++;
      const remote = parseSavedPromptsResponse(response);
      this.prompts = remote.length > 0 || reordered.length === 0 ? remote : reordered;
      this.error = '';
      await this.writeCache(lease, this.prompts);
      Haptics.selection();
      return true;
    } catch (error) {
      if (!this.matchesScope(model, epoch)) return false;
      const errObj = error as Object;
      if (this.isUnsupportedStatus(errObj)) {
        return await this.moveLocally(model, epoch, lease, reordered);
      }
      Haptics.error();
      if (errObj instanceof HttpFailure && errObj.status === 409) {
        toastCenter.error(tr('saved_prompts_order_conflict'));
        await this.refresh(model);
      } else {
        toastCenter.error(this.formatFailure(errObj, 'failed'));
      }
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.setPending(id, false);
      }
    }
  }

  private async moveLocally(
    model: ClientModel,
    epoch: number,
    lease: ClientViewLease,
    reordered: SavedPrompt[]
  ): Promise<boolean> {
    if (!this.matchesScope(model, epoch)) return false;
    this.readSeq++;
    this.mode = 'local';
    this.prompts = reordered;
    this.error = '';
    await this.writeCache(lease, reordered);
    Haptics.selection();
    return true;
  }

  async remove(model: ClientModel, id: string): Promise<boolean> {
    this.configureIfNeeded(model);
    if (!id || this.isPending(id)) return false;

    const epoch = this.scopeEpoch;
    const generation = model.connectionGeneration();
    const scope = model.scope();
    const lease = model.captureView(SAVED_PROMPTS_CACHE_KEY);
    this.setPending(id, true);

    try {
      if (model.demo || this.mode === 'local' || !model.connected) {
        return await this.removeLocally(model, epoch, lease, id);
      }

      const path = SAVED_PROMPTS_PATH + '/' + segment(id);
      if (model.operationBlocked(path)) {
        toastCenter.error(tr('pending_action'));
        return false;
      }
      await model.repo().call(
        path,
        'DELETE',
        {},
        '',
        () => model.owns(generation, scope)
      );
      if (!this.matchesScope(model, epoch)) return false;
      this.readSeq++;
      const next = this.prompts.filter((p: SavedPrompt) => p.id !== id);
      this.prompts = next;
      this.state = 'ready';
      this.error = '';
      await this.writeCache(lease, next);
      Haptics.success();
      toastCenter.success(tr('saved_prompts_deleted_toast'));
      return true;
    } catch (error) {
      if (!this.matchesScope(model, epoch)) return false;
      const errObj = error as Object;
      if (this.isUnsupportedStatus(errObj)) {
        return await this.removeLocally(model, epoch, lease, id);
      }
      Haptics.error();
      toastCenter.error(this.formatFailure(errObj, 'failed'));
      return false;
    } finally {
      if (epoch === this.scopeEpoch) {
        this.setPending(id, false);
      }
    }
  }

  private async removeLocally(
    model: ClientModel,
    epoch: number,
    lease: ClientViewLease,
    id: string
  ): Promise<boolean> {
    if (!this.matchesScope(model, epoch)) return false;
    this.readSeq++;
    const next = this.prompts.filter((p: SavedPrompt) => p.id !== id);
    this.mode = 'local';
    this.prompts = next;
    this.error = '';
    await this.writeCache(lease, next);
    Haptics.success();
    toastCenter.success(tr('saved_prompts_deleted_toast'));
    return true;
  }

  copyPromptText(text: string): boolean {
    const normalized = normalizeSavedPromptText(text) || text;
    if (!normalized) return false;
    try {
      const board = pasteboard.getSystemPasteboard();
      const data = pasteboard.createData(pasteboard.MIMETYPE_TEXT_PLAIN, normalized);
      void board.setData(data).then(() => {
        Haptics.success();
        toastCenter.success(tr('saved_prompts_copied_toast'));
      }, () => {
        Haptics.error();
        toastCenter.error(tr('failed'));
      });
      return true;
    } catch (_) {
      Haptics.error();
      toastCenter.error(tr('failed'));
      return false;
    }
  }

  insertIntoDraft(model: ClientModel, text: string): boolean {
    const normalized = normalizeSavedPromptText(text) || text;
    if (!normalized) return false;
    if (model.isChat()) {
      const nextDraft = insertSavedPromptText(model.draft, normalized);
      model.updateDraft(nextDraft);
      if (model.draft !== nextDraft) return false;
      Haptics.success();
      toastCenter.success(tr('saved_prompts_inserted_toast'));
      return true;
    }
    return this.copyPromptText(normalized);
  }

  fillPlacedDraft(model: ClientModel, formFactor: UIPlacementFormFactor, id: string, target: string): boolean {
    if (target !== model.composerPlacementTarget() || model.draftLoading || !model.canCompose()) return false;
    const projection = savedPromptPlacementProjection(model.activePrivatePlacements(), formFactor);
    const prompt = pinnedSavedPrompts(projection, this.promptsFor(model)).find((item: SavedPrompt) => item.id === id);
    return !!prompt && this.insertIntoDraft(model, prompt.text);
  }
}

const stores = new WeakMap<ClientModel, SavedPromptsStore>();

export function savedPromptsFor(model: ClientModel): SavedPromptsStore {
  let store = stores.get(model);
  if (!store) {
    store = new SavedPromptsStore();
    stores.set(model, store);
  }
  return store;
}
