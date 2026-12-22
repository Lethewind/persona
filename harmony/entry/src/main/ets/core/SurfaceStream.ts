/**
 * Stream Protocol 2 (`assistant_surface_stream`) incremental Surface Patch consumer.
 *
 * Mirrors `sdk/go/wire/surfacestream.go` and `server/internal/hub/surface_stream.go`:
 * - 6 JSONL frame ops: `surface_begin`, `patch_model`, `patch_section`, `patch_item`, `surface_commit`, `surface_abort`
 * - Strictly monotonic `seq` per `surface_id`, protocol === 2, uses v14 begin frames
 * - Atomic whole-item replacement (`patch_item`), RFC 7396 merge patch (`patch_model`) with 32 KB / 128 keys / depth 4 guard
 * - Read-only lock invariant: persistent actions (`reply`, `open`) remain locked until `surface_commit` arrives with
 *   authoritative Hub `registered: true` (and `readonly: false` on envelope). Local `Action.set` stays enabled during streaming.
 */

import {
  isForbiddenProtoKey,
  mergeDataModelPatch,
  validateDataModel
} from './ViewExpr.ts';
import type { ViewVisibility } from './ViewExpr.ts';

export const SURFACE_STREAM_PROTOCOL: number = 2;
export const HARMONY_VIEW_UI_VERSION: number = 17;
export const HARMONY_STREAM_V1_UI_VERSION: number = 15;
export const SURFACE_STREAM_UI_VERSION: number = 14;
export const SURFACE_STREAM_EVENT_TYPE: string = 'assistant_surface_stream';
export const SURFACE_STREAM_MAX_SECTIONS: number = 64;
export const SURFACE_STREAM_MAX_ITEMS_PER_SECTION: number = 128;

export type SurfaceStreamState = 'idle' | 'streaming' | 'committed' | 'aborted';

export type SurfaceStreamOp =
  | 'surface_begin'
  | 'patch_model'
  | 'patch_section'
  | 'patch_item'
  | 'surface_commit'
  | 'surface_abort';

export interface SurfaceStreamApplyResult {
  readonly ok: boolean;
  readonly error: string;
  readonly state: SurfaceStreamState;
  readonly readonly: boolean;
  readonly registered: boolean;
}

export interface SurfaceStreamSection extends ViewVisibility {
  key: string;
  title: string;
  footer: string;
  items: Record<string, Object>[];
}

export interface SurfaceStreamEnvelopeResult {
  readonly ok: boolean;
  readonly error: string;
  readonly surfaceId: string;
  readonly conversation: string;
  readonly state: SurfaceStreamState;
  readonly readonly: boolean;
  readonly registered: boolean;
  readonly viewKey: string;
  readonly version: number;
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, Object>;
}

function text(rec: Record<string, Object>, key: string): string {
  const val = rec[key];
  return typeof val === 'string' ? val as string : '';
}

function num(rec: Record<string, Object>, key: string): number {
  const val = rec[key];
  return typeof val === 'number' && Number.isFinite(val as number) ? val as number : 0;
}

function bool(rec: Record<string, Object>, key: string): boolean {
  return rec[key] === true;
}

function cloneJson<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function isValidDisplayMode(mode: string): boolean {
  return mode === '' || mode === 'inline' || mode === 'side_panel' || mode === 'fullscreen';
}

function itemContainsSecretField(item: Record<string, Object>, depth: number = 0): boolean {
  if (depth > 16) return false;
  if (text(item, 'type') === 'field' && text(item, 'kind') === 'secret') return true;
  const nestedKeys: readonly string[] = ['items', 'children'];
  for (let k = 0; k < nestedKeys.length; k++) {
    const rawNested = item[nestedKeys[k]];
    if (!Array.isArray(rawNested)) continue;
    const list = rawNested as Object[];
    for (let i = 0; i < list.length; i++) {
      const child = asRecord(list[i]);
      if (child && itemContainsSecretField(child, depth + 1)) return true;
    }
  }
  return false;
}

function containsSecretField(items: Record<string, Object>[]): boolean {
  for (let i = 0; i < items.length; i++) {
    if (itemContainsSecretField(items[i])) return true;
  }
  return false;
}

/**
 * Stateful incremental reducer for one stream protocol 2 surface.
 */
export class SurfaceStreamReducer {
  surfaceId: string;
  state: SurfaceStreamState = 'idle';
  lastSeq: number = 0;
  registered: boolean = false;
  viewKey: string = '';
  version: number = 0;
  abortReason: string = '';

  private title: string = '';
  private fallback: string = '';
  private displayMode: string = '';
  private model: Record<string, Object> = {};
  private sections: SurfaceStreamSection[] = [];
  private committedView: Record<string, Object> | undefined = undefined;

  constructor(surfaceId: string = '') {
    this.surfaceId = surfaceId;
  }

  /**
   * Persistent actions (`reply`, `open`) stay strictly locked while idle, streaming, aborted,
   * or committed without authoritative Hub registration.
   */
  isReadOnly(): boolean {
    return this.state !== 'committed' || !this.registered;
  }

  /**
   * Checks whether an action object may execute in the current surface lifecycle state.
   * Local `Action.set` is allowed during streaming & after commit; persistent `reply`/`open`
   * require committed + Hub-registered state.
   */
  canExecuteAction(action: Record<string, Object> | undefined): boolean {
    if (!action || this.state === 'idle' || this.state === 'aborted') return false;
    const hasReply = text(action, 'reply').length > 0;
    const hasOpen = text(action, 'open').length > 0;
    const hasPush = asRecord(action['push']) !== undefined;
    const hasPop = bool(action, 'pop');
    const setObj = asRecord(action['set']);
    const hasSet = setObj !== undefined && Object.keys(setObj).length > 0;
    let kinds = 0;
    if (hasReply) kinds++;
    if (hasOpen) kinds++;
    if (hasPush) kinds++;
    if (hasPop) kinds++;
    if (hasSet) kinds++;
    if (kinds !== 1) return false;
    const hasSubmit = bool(action, 'submit');
    const hasConfirm = text(action, 'confirm').length > 0;
    if (hasSet) {
      return !hasSubmit && !hasConfirm;
    }
    if (hasSubmit && !hasReply) return false;
    if (hasReply || hasOpen) {
      return !this.isReadOnly();
    }
    return this.state === 'committed';
  }

  fallbackText(): string {
    return this.fallback;
  }

  modelSnapshot(): Record<string, Object> {
    return cloneJson(this.model);
  }

  /** Materializes the current progressive or committed View record. */
  buildView(): Record<string, Object> {
    if (this.state === 'committed' && this.committedView) {
      return cloneJson(this.committedView);
    }
    const view: Record<string, Object> = {};
    if (this.title) view['title'] = this.title;
    if (this.fallback) view['fallback'] = this.fallback;
    if (this.displayMode) view['display_mode'] = this.displayMode;
    if (Object.keys(this.model).length > 0) {
      view['model'] = cloneJson(this.model);
    }
    const builtSections: Record<string, Object>[] = [];
    for (let i = 0; i < this.sections.length; i++) {
      const sec = this.sections[i];
      const entry: Record<string, Object> = {
        key: sec.key,
        items: cloneJson(sec.items)
      };
      if (sec.title) entry['title'] = sec.title;
      if (sec.footer) entry['footer'] = sec.footer;
      builtSections.push(entry);
    }
    view['sections'] = builtSections;
    return view;
  }

  private result(ok: boolean, error: string = ''): SurfaceStreamApplyResult {
    return {
      ok: ok,
      error: error,
      state: this.state,
      readonly: this.isReadOnly(),
      registered: this.registered
    };
  }

  private findSectionIndex(sectionKey: string): number {
    for (let i = 0; i < this.sections.length; i++) {
      if (this.sections[i].key === sectionKey) return i;
    }
    return -1;
  }

  private abortInternal(seq: number, reason: string): void {
    this.state = 'aborted';
    this.registered = false;
    this.committedView = undefined;
    this.abortReason = reason;
    if (seq > this.lastSeq) this.lastSeq = seq;
  }

  /**
   * Applies one stream protocol 2 frame object (`SurfaceStreamFrame`).
   * Pass `authoritativeReadonly = false` ONLY when the Hub envelope explicitly confirms
   * `readonly: false` alongside `frame.registered: true` on `surface_commit`.
   */
  applyFrame(frame: Record<string, Object>, authoritativeReadonly: boolean = true): SurfaceStreamApplyResult {
    const protocol = num(frame, 'protocol');
    if (protocol !== SURFACE_STREAM_PROTOCOL) {
      return this.result(false, 'surface stream: unsupported protocol ' + String(protocol));
    }
    const sid = text(frame, 'surface_id');
    if (!sid) {
      return this.result(false, 'surface stream: surface_id is required');
    }
    if (!this.surfaceId) {
      this.surfaceId = sid;
    } else if (sid !== this.surfaceId) {
      return this.result(false, 'surface stream: surface_id mismatch');
    }
    const seq = num(frame, 'seq');
    if (!Number.isSafeInteger(seq) || seq <= 0 || seq <= this.lastSeq) {
      return this.result(false, 'surface stream: seq must be strictly monotonic');
    }

    const op = text(frame, 'op');

    if (op === 'surface_begin') {
      if (this.state !== 'idle') {
        return this.result(false, 'surface stream: surface_begin not allowed in state ' + this.state);
      }
      const uiVersion = num(frame, 'ui_version');
      if (uiVersion !== SURFACE_STREAM_UI_VERSION) {
        return this.result(false, 'surface stream: ui_version must be 14');
      }
      const fallback = text(frame, 'fallback');
      if (!fallback.trim() || Array.from(fallback).length > 2000) {
        return this.result(false, 'surface stream: valid fallback is required');
      }
      const displayMode = text(frame, 'display_mode');
      if (!isValidDisplayMode(displayMode)) {
        return this.result(false, 'surface stream: unknown display_mode');
      }
      let nextModel: Record<string, Object> = {};
      if (frame['model'] !== undefined && frame['model'] !== null) {
        const modelCheck = validateDataModel(frame['model']);
        if (!modelCheck.ok) {
          return this.result(false, modelCheck.error);
        }
        nextModel = cloneJson(asRecord(frame['model']) || {});
      }
      this.title = text(frame, 'title');
      this.fallback = fallback;
      this.displayMode = displayMode;
      this.model = nextModel;
      this.sections = [];
      this.state = 'streaming';
      this.registered = false;
      this.lastSeq = seq;
      return this.result(true);
    }

    if (op === 'patch_model') {
      if (this.state !== 'streaming') {
        return this.result(false, 'surface stream: patch_model not allowed in state ' + this.state);
      }
      const patch = asRecord(frame['patch']);
      if (!patch) {
        return this.result(false, 'surface stream: patch_model requires patch object');
      }
      const patchCheck = validateDataModel(patch);
      if (!patchCheck.ok) {
        return this.result(false, patchCheck.error);
      }
      const merged = mergeDataModelPatch(this.model, patch);
      const mergedCheck = validateDataModel(merged);
      if (!mergedCheck.ok) {
        return this.result(false, mergedCheck.error);
      }
      this.model = merged;
      this.lastSeq = seq;
      return this.result(true);
    }

    if (op === 'patch_section') {
      if (this.state !== 'streaming') {
        return this.result(false, 'surface stream: patch_section not allowed in state ' + this.state);
      }
      const sectionKey = text(frame, 'section_key');
      if (!sectionKey || isForbiddenProtoKey(sectionKey)) {
        return this.result(false, 'surface stream: valid section_key is required');
      }
      const idx = this.findSectionIndex(sectionKey);
      if (bool(frame, 'remove')) {
        if (idx >= 0) this.sections.splice(idx, 1);
        this.lastSeq = seq;
        return this.result(true);
      }
      if (idx >= 0) {
        const sec = this.sections[idx];
        const nextTitle = text(frame, 'title');
        if (nextTitle) {
          sec.title = nextTitle;
        }
        const nextFooter = text(frame, 'footer');
        if (nextFooter) {
          sec.footer = nextFooter;
        }
        const before = text(frame, 'before_section');
        if (before && before !== sectionKey) {
          const targetIdx = this.findSectionIndex(before);
          if (targetIdx >= 0) {
            this.sections.splice(idx, 1);
            const pos = this.findSectionIndex(before);
            this.sections.splice(pos, 0, sec);
          }
        }
      } else {
        if (this.sections.length >= SURFACE_STREAM_MAX_SECTIONS) {
          return this.result(false, 'surface stream: section limit exceeded');
        }
        const sec: SurfaceStreamSection = {
          key: sectionKey,
          title: text(frame, 'title'),
          footer: text(frame, 'footer'),
          items: []
        };
        const before = text(frame, 'before_section');
        const beforeIdx = before ? this.findSectionIndex(before) : -1;
        if (beforeIdx >= 0) {
          this.sections.splice(beforeIdx, 0, sec);
        } else {
          this.sections.push(sec);
        }
      }
      this.lastSeq = seq;
      return this.result(true);
    }

    if (op === 'patch_item') {
      if (this.state !== 'streaming') {
        return this.result(false, 'surface stream: patch_item not allowed in state ' + this.state);
      }
      const sectionKey = text(frame, 'section_key');
      const itemKey = text(frame, 'item_key');
      if (!sectionKey || !itemKey || isForbiddenProtoKey(sectionKey) || isForbiddenProtoKey(itemKey)) {
        return this.result(false, 'surface stream: valid section_key and item_key are required');
      }
      let secIdx = this.findSectionIndex(sectionKey);
      if (bool(frame, 'remove')) {
        if (secIdx >= 0) {
          const sec = this.sections[secIdx];
          const itemIdx = sec.items.findIndex((it: Record<string, Object>) => text(it, 'key') === itemKey);
          if (itemIdx >= 0) sec.items.splice(itemIdx, 1);
        }
        this.lastSeq = seq;
        return this.result(true);
      }
      const rawItem = asRecord(frame['item']);
      if (!rawItem || !text(rawItem, 'type')) {
        return this.result(false, 'surface stream: patch_item requires valid item with type');
      }
      if (itemContainsSecretField(rawItem)) {
        return this.result(false, 'surface stream: secret fields are forbidden in assistant views');
      }
      const itemCopy = cloneJson(rawItem);
      const declaredKey = text(itemCopy, 'key');
      if (declaredKey && declaredKey !== itemKey) {
        return this.result(false, 'surface stream: item.key does not match item_key');
      }
      itemCopy['key'] = itemKey;

      if (secIdx < 0) {
        if (this.sections.length >= SURFACE_STREAM_MAX_SECTIONS) {
          return this.result(false, 'surface stream: section limit exceeded');
        }
        this.sections.push({ key: sectionKey, title: '', footer: '', items: [] });
        secIdx = this.sections.length - 1;
      }
      const sec = this.sections[secIdx];
      const itemIdx = sec.items.findIndex((it: Record<string, Object>) => text(it, 'key') === itemKey);

      if (itemIdx >= 0) {
        sec.items[itemIdx] = itemCopy;
        const beforeItem = text(frame, 'before_item');
        if (beforeItem && beforeItem !== itemKey) {
          const targetIdx = sec.items.findIndex((it: Record<string, Object>) => text(it, 'key') === beforeItem);
          if (targetIdx >= 0) {
            sec.items.splice(itemIdx, 1);
            const pos = sec.items.findIndex((it: Record<string, Object>) => text(it, 'key') === beforeItem);
            sec.items.splice(pos, 0, itemCopy);
          }
        }
      } else {
        if (sec.items.length >= SURFACE_STREAM_MAX_ITEMS_PER_SECTION) {
          return this.result(false, 'surface stream: section item limit exceeded');
        }
        const beforeItem = text(frame, 'before_item');
        const beforePos = beforeItem
          ? sec.items.findIndex((it: Record<string, Object>) => text(it, 'key') === beforeItem)
          : -1;
        if (beforePos >= 0) {
          sec.items.splice(beforePos, 0, itemCopy);
        } else {
          sec.items.push(itemCopy);
        }
      }
      this.lastSeq = seq;
      return this.result(true);
    }

    if (op === 'surface_commit') {
      if (this.state !== 'streaming') {
        return this.result(false, 'surface stream: surface_commit not allowed in state ' + this.state);
      }
      if (!this.fallback.trim()) {
        this.abortInternal(seq, 'missing fallback');
        return this.result(false, 'surface stream: missing fallback');
      }
      for (let i = 0; i < this.sections.length; i++) {
        if (containsSecretField(this.sections[i].items)) {
          this.abortInternal(seq, 'secret field forbidden');
          return this.result(false, 'surface stream: secret field forbidden');
        }
      }
      const modelCheck = validateDataModel(this.model);
      if (!modelCheck.ok) {
        this.abortInternal(seq, modelCheck.error);
        return this.result(false, modelCheck.error);
      }
      const materialized = this.buildView();
      this.committedView = materialized;
      this.state = 'committed';
      this.lastSeq = seq;
      // Lift read-only lock ONLY when authoritative Hub envelope marks readonly:false AND frame.registered:true.
      const hubRegistered = bool(frame, 'registered') && !authoritativeReadonly;
      if (hubRegistered) {
        const vk = text(frame, 'view_key');
        const ver = num(frame, 'version');
        if (vk && Number.isSafeInteger(ver) && ver >= 1) {
          this.registered = true;
          this.viewKey = vk;
          this.version = ver;
        }
      }
      return this.result(true);
    }

    if (op === 'surface_abort') {
      if (this.state === 'committed' || this.state === 'aborted') {
        return this.result(false, 'surface stream: surface_abort not allowed in state ' + this.state);
      }
      const overrideFallback = text(frame, 'fallback');
      if (overrideFallback.trim() && Array.from(overrideFallback).length <= 2000) {
        this.fallback = overrideFallback;
      }
      this.abortInternal(seq, text(frame, 'reason'));
      return this.result(true);
    }

    return this.result(false, 'surface stream: unknown op ' + op);
  }
}

/**
 * Manages active stream protocol 2 surfaces for one assistant conversation.
 */
export class SurfaceStreamStore {
  private reducers: Map<string, SurfaceStreamReducer> = new Map();
  private viewKeyToSurfaceId: Map<string, string> = new Map();

  clear(): void {
    this.reducers.clear();
    this.viewKeyToSurfaceId.clear();
  }

  get(surfaceOrViewKey: string): SurfaceStreamReducer | undefined {
    const direct = this.reducers.get(surfaceOrViewKey);
    if (direct) return direct;
    const mapped = this.viewKeyToSurfaceId.get(surfaceOrViewKey);
    return mapped ? this.reducers.get(mapped) : undefined;
  }

  allSurfaceIds(): string[] {
    return Array.from(this.reducers.keys());
  }

  /** Consumes one Hub WebSocket `assistant_surface_stream` envelope. */
  applyEnvelope(envelope: Record<string, Object>): SurfaceStreamEnvelopeResult {
    const type = text(envelope, 'type');
    const conversation = text(envelope, 'conversation');
    const surfaceId = text(envelope, 'surface_id');
    const frame = asRecord(envelope['frame']);
    if (type !== SURFACE_STREAM_EVENT_TYPE || !conversation || !surfaceId || !frame) {
      return {
        ok: false,
        error: 'surface stream: invalid envelope',
        surfaceId: surfaceId,
        conversation: conversation,
        state: 'idle',
        readonly: true,
        registered: false,
        viewKey: '',
        version: 0
      };
    }
    if (text(frame, 'surface_id') !== surfaceId) {
      return {
        ok: false,
        error: 'surface stream: envelope surface_id mismatch',
        surfaceId: surfaceId,
        conversation: conversation,
        state: 'idle',
        readonly: true,
        registered: false,
        viewKey: '',
        version: 0
      };
    }
    let reducer = this.reducers.get(surfaceId);
    if (!reducer) {
      reducer = new SurfaceStreamReducer(surfaceId);
      this.reducers.set(surfaceId, reducer);
    }
    // Fail-closed: unless envelope explicitly sets `readonly: false`, stay read-only.
    const envReadonly = envelope['readonly'] !== false;
    const applied = reducer.applyFrame(frame, envReadonly);
    if (applied.ok && reducer.registered && reducer.viewKey) {
      this.viewKeyToSurfaceId.set(reducer.viewKey, surfaceId);
    }
    return {
      ok: applied.ok,
      error: applied.error,
      surfaceId: surfaceId,
      conversation: conversation,
      state: reducer.state,
      readonly: reducer.isReadOnly(),
      registered: reducer.registered,
      viewKey: reducer.viewKey,
      version: reducer.version
    };
  }
}
