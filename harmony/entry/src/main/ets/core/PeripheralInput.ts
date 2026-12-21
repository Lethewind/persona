/**
 * Pure TypeScript peripheral input engine for HarmonyOS external keyboards, trackpads,
 * mice, and M-Pencil / stylus interactions (Wave 70). Zero ArkUI / `@kit.*` imports;
 * ArkTS-strict compatible.
 */

import { sanitizeDropText } from './DragDropPayload';
import { BARREL_DOUBLE_TAP_DEBOUNCE_MS } from './PenkitStroke';

export type PointerDeviceClass = 'touch' | 'mouse' | 'trackpad' | 'stylus' | 'unknown';

export type TrackpadWheelAction = 'zoom_in' | 'zoom_out' | 'pane_prev' | 'pane_next' | 'scroll' | 'none';

export interface TrackpadWheelDecision {
  readonly action: TrackpadWheelAction;
  readonly magnitude: number;
}

export type StylusActiveSurface = 'canvas' | 'composer' | 'shell';

export type StylusDoubleTapAction =
  | 'toggle_pen_eraser'
  | 'focus_composer_scribble'
  | 'open_quick_palette'
  | 'none';

export interface StylusDoubleTapDecision {
  readonly action: StylusDoubleTapAction;
  readonly accepted: boolean;
  readonly nextLastTapMs: number;
}

export interface StylusNoteDraftPlan {
  readonly nextDraft: string;
  readonly inserted: boolean;
  readonly capacityExceeded: boolean;
}

export interface HoverPreviewSnapshot {
  readonly activeScope: string;
  readonly activeItemId: string;
  readonly pendingItemId: string;
  readonly visible: boolean;
  readonly suppressed: boolean;
  readonly disposed: boolean;
}

export interface HoverPreviewTimerAdapter {
  readonly schedule: (callback: () => void, delayMs: number) => number;
  readonly cancel: (handle: number) => void;
}

export const DEFAULT_HOVER_DWELL_MS: number = 280;
export const DEFAULT_HOVER_LEAVE_GRACE_MS: number = 120;
export const DEFAULT_TRACKPAD_SWIPE_THRESHOLD: number = 18;
export const MAX_STYLUS_QUICK_NOTE_CHARS: number = 4000;

export const ARKUI_SOURCE_TYPE_MOUSE: number = 1;
export const ARKUI_SOURCE_TYPE_TOUCHSCREEN: number = 2;
export const ARKUI_SOURCE_TYPE_KEY: number = 4;

export const ARKUI_SOURCE_TOOL_FINGER: number = 1;
export const ARKUI_SOURCE_TOOL_PEN: number = 2;
export const ARKUI_SOURCE_TOOL_MOUSE: number = 3;
export const ARKUI_SOURCE_TOOL_TOUCHPAD: number = 4;
export const ARKUI_SOURCE_TOOL_JOYSTICK: number = 5;

/**
 * Classifies HarmonyOS API 26 ArkUI `BaseEvent.sourceTool` / `BaseEvent.source` numeric codes
 * (`ets/component/common.d.ts`):
 * SourceTool: Unknown=0, Finger=1, Pen=2, MOUSE=3, TOUCHPAD=4, JOYSTICK=5
 * SourceType: Unknown=0, Mouse=1, TouchScreen=2, KEY=4
 */
export function classifyPointerSource(sourceTool: number, sourceType: number): PointerDeviceClass {
  const tool = Number.isFinite(sourceTool) ? Math.floor(sourceTool) : 0;
  const src = Number.isFinite(sourceType) ? Math.floor(sourceType) : 0;
  if (tool === ARKUI_SOURCE_TOOL_PEN) return 'stylus';
  if (tool === ARKUI_SOURCE_TOOL_TOUCHPAD) return 'trackpad';
  if (tool === ARKUI_SOURCE_TOOL_MOUSE) return 'mouse';
  if (tool === ARKUI_SOURCE_TOOL_FINGER) {
    return src === ARKUI_SOURCE_TYPE_MOUSE ? 'trackpad' : 'touch';
  }
  if (tool === ARKUI_SOURCE_TOOL_JOYSTICK) return 'unknown';
  if (src === ARKUI_SOURCE_TYPE_MOUSE) return 'mouse';
  if (src === ARKUI_SOURCE_TYPE_TOUCHSCREEN) return 'touch';
  return 'unknown';
}

export function isPrecisionPointer(pointerClass: PointerDeviceClass): boolean {
  return pointerClass === 'mouse' || pointerClass === 'trackpad' || pointerClass === 'stylus';
}

/**
 * Maps trackpad wheel / pinch deltas into zoom, horizontal pane cycling, or vertical scroll.
 */
export function resolveTrackpadWheelStep(
  deltaX: number,
  deltaY: number,
  ctrlOrMeta: boolean,
  shift: boolean,
  threshold: number = DEFAULT_TRACKPAD_SWIPE_THRESHOLD
): TrackpadWheelDecision {
  const dx = Number.isFinite(deltaX) ? deltaX : 0;
  const dy = Number.isFinite(deltaY) ? deltaY : 0;
  const minStep = Number.isFinite(threshold) && threshold > 0 ? threshold : DEFAULT_TRACKPAD_SWIPE_THRESHOLD;
  if (dx === 0 && dy === 0) {
    return { action: 'none', magnitude: 0 };
  }
  if (ctrlOrMeta) {
    if (dy === 0) return { action: 'none', magnitude: 0 };
    return {
      action: dy < 0 ? 'zoom_in' : 'zoom_out',
      magnitude: Math.abs(dy)
    };
  }
  if (shift && Math.abs(dy) >= minStep) {
    return {
      action: dy < 0 ? 'pane_prev' : 'pane_next',
      magnitude: Math.abs(dy)
    };
  }
  if (Math.abs(dx) >= minStep && Math.abs(dx) > Math.abs(dy) * 1.25) {
    return {
      action: dx > 0 ? 'pane_next' : 'pane_prev',
      magnitude: Math.abs(dx)
    };
  }
  if (dy !== 0) {
    return { action: 'scroll', magnitude: Math.abs(dy) };
  }
  return { action: 'none', magnitude: 0 };
}

/**
 * Scope-fenced, cancel-safe hover preview controller for mouse/trackpad/M-Pencil hover.
 * Uses injectable timer hooks for deterministic host testing and strictly drops stale timers.
 */
export class HoverPreviewController {
  private readonly dwellMs: number;
  private readonly leaveGraceMs: number;
  private readonly timers: HoverPreviewTimerAdapter;
  private readonly onChange?: (snapshot: HoverPreviewSnapshot) => void;
  private activeScope: string = '';
  private activeItemId: string = '';
  private pendingItemId: string = '';
  private visible: boolean = false;
  private suppressed: boolean = false;
  private disposed: boolean = false;
  private timerGen: number = 0;
  private pendingHandle: number | undefined = undefined;
  private leaveHandle: number | undefined = undefined;

  constructor(
    timers: HoverPreviewTimerAdapter,
    dwellMs: number = DEFAULT_HOVER_DWELL_MS,
    leaveGraceMs: number = DEFAULT_HOVER_LEAVE_GRACE_MS,
    onChange?: (snapshot: HoverPreviewSnapshot) => void
  ) {
    this.timers = timers;
    this.dwellMs = Number.isFinite(dwellMs) && dwellMs >= 0 ? Math.floor(dwellMs) : DEFAULT_HOVER_DWELL_MS;
    this.leaveGraceMs = Number.isFinite(leaveGraceMs) && leaveGraceMs >= 0
      ? Math.floor(leaveGraceMs)
      : DEFAULT_HOVER_LEAVE_GRACE_MS;
    this.onChange = onChange;
  }

  snapshot(): HoverPreviewSnapshot {
    return {
      activeScope: this.activeScope,
      activeItemId: this.activeItemId,
      pendingItemId: this.pendingItemId,
      visible: this.visible,
      suppressed: this.suppressed,
      disposed: this.disposed
    };
  }

  private cancelPending(): void {
    if (this.pendingHandle !== undefined) {
      this.timers.cancel(this.pendingHandle);
      this.pendingHandle = undefined;
    }
    this.pendingItemId = '';
  }

  private cancelLeave(): void {
    if (this.leaveHandle !== undefined) {
      this.timerGen++;
      this.timers.cancel(this.leaveHandle);
      this.leaveHandle = undefined;
    }
  }

  private emit(): void {
    if (this.onChange) {
      this.onChange(this.snapshot());
    }
  }

  private clearActive(keepScope: boolean, nextScope?: string): boolean {
    const hadPending = this.pendingItemId.length > 0 || this.pendingHandle !== undefined;
    const prevScope = this.activeScope;
    const resolvedScope = keepScope ? prevScope : (nextScope !== undefined ? nextScope : '');
    const hadState = this.visible || this.activeItemId.length > 0 || hadPending || (!keepScope && prevScope !== resolvedScope);
    this.timerGen++;
    this.cancelPending();
    this.cancelLeave();
    this.activeItemId = '';
    this.visible = false;
    this.activeScope = resolvedScope;
    return hadState;
  }

  enter(scope: string, itemId: string, pointerClass: PointerDeviceClass): void {
    if (this.disposed || this.suppressed || !isPrecisionPointer(pointerClass)) return;
    const cleanScope = scope.trim();
    const cleanItem = itemId.trim();
    if (!cleanScope || !cleanItem) return;
    let hidPreviousPreview = false;
    if (this.activeScope && this.activeScope !== cleanScope) {
      hidPreviousPreview = this.visible;
      this.clearActive(false, cleanScope);
    }
    this.activeScope = cleanScope;
    this.cancelLeave();
    if (this.visible && this.activeItemId === cleanItem) {
      this.cancelPending();
      return;
    }
    if (this.visible) {
      // Instant switch while preview is already open on the same scope.
      this.timerGen++;
      this.cancelPending();
      this.activeItemId = cleanItem;
      this.emit();
      return;
    }
    if (this.pendingItemId === cleanItem && this.pendingHandle !== undefined) {
      return;
    }
    const gen = ++this.timerGen;
    this.cancelPending();
    this.pendingItemId = cleanItem;
    this.pendingHandle = this.timers.schedule((): void => {
      if (this.disposed || this.suppressed || gen !== this.timerGen) return;
      if (this.activeScope !== cleanScope || this.pendingItemId !== cleanItem) return;
      this.pendingHandle = undefined;
      this.pendingItemId = '';
      this.activeItemId = cleanItem;
      this.visible = true;
      this.emit();
    }, this.dwellMs);
    if (hidPreviousPreview) {
      this.emit();
    }
  }

  leave(itemId: string): void {
    if (this.disposed) return;
    const cleanItem = itemId.trim();
    if (!cleanItem) return;
    if (this.pendingItemId === cleanItem) {
      this.timerGen++;
      this.cancelPending();
    }
    if (!this.visible || this.activeItemId !== cleanItem) return;
    this.cancelLeave();
    const gen = ++this.timerGen;
    this.leaveHandle = this.timers.schedule((): void => {
      if (this.disposed || gen !== this.timerGen) return;
      this.leaveHandle = undefined;
      this.activeItemId = '';
      this.visible = false;
      this.emit();
    }, this.leaveGraceMs);
  }

  setSuppressed(suppressed: boolean): void {
    if (this.disposed) return;
    if (this.suppressed === suppressed) return;
    this.suppressed = suppressed;
    if (suppressed) {
      this.clearActive(true);
    }
    this.emit();
  }

  resetForScope(nextScope: string): void {
    if (this.disposed) return;
    const cleanNext = nextScope.trim();
    if (cleanNext && cleanNext === this.activeScope && !this.visible && !this.pendingItemId) return;
    if (this.clearActive(false, cleanNext)) {
      this.emit();
    }
  }

  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    this.timerGen++;
    this.cancelPending();
    this.cancelLeave();
    this.activeScope = '';
    this.activeItemId = '';
    this.visible = false;
  }
}

/**
 * Resolves M-Pencil barrel double-tap behavior by active surface with debounce and
 * clock-rollback guards.
 */
export function resolveStylusDoubleTapAction(
  surface: StylusActiveSurface,
  nowMs: number,
  lastTapMs: number,
  debounceMs: number = BARREL_DOUBLE_TAP_DEBOUNCE_MS
): StylusDoubleTapDecision {
  const safeDebounce = Number.isFinite(debounceMs) && debounceMs > 0
    ? Math.floor(debounceMs)
    : BARREL_DOUBLE_TAP_DEBOUNCE_MS;
  const safeNow = Number.isFinite(nowMs) ? nowMs : 0;
  const safeLast = Number.isFinite(lastTapMs) ? lastTapMs : 0;
  if (safeNow <= 0) {
    return { action: 'none', accepted: false, nextLastTapMs: safeLast };
  }
  if (safeLast > 0 && safeNow >= safeLast && (safeNow - safeLast) < safeDebounce) {
    return { action: 'none', accepted: false, nextLastTapMs: safeLast };
  }
  let action: StylusDoubleTapAction = 'open_quick_palette';
  if (surface === 'canvas') {
    action = 'toggle_pen_eraser';
  } else if (surface === 'composer') {
    action = 'focus_composer_scribble';
  }
  return { action, accepted: true, nextLastTapMs: safeNow };
}

/**
 * Normalizes recognized M-Pencil handwriting quick-notes for safe chat composer insertion.
 */
export function formatStylusQuickNoteForDraft(
  rawHandwriting: string,
  maxChars: number = MAX_STYLUS_QUICK_NOTE_CHARS
): string {
  const cleaned = sanitizeDropText(rawHandwriting, maxChars);
  if (!cleaned) return '';
  return cleaned
    .replace(/[ \t]+\n/g, '\n')
    .replace(/\n{3,}/g, '\n\n')
    .trim();
}

/**
 * Plans an atomic stylus quick-note insertion without truncating notes on a full draft.
 */
export function planStylusNoteDraftMerge(
  currentDraft: string,
  rawHandwriting: string,
  maxLen: number
): StylusNoteDraftPlan {
  const limit = Number.isFinite(maxLen) && maxLen > 0 ? Math.floor(maxLen) : 0;
  const note = formatStylusQuickNoteForDraft(rawHandwriting, MAX_STYLUS_QUICK_NOTE_CHARS);
  if (!note) {
    return { nextDraft: currentDraft, inserted: false, capacityExceeded: false };
  }
  const sep = currentDraft.length > 0 && !/\s$/.test(currentDraft) ? '\n' : '';
  if (currentDraft.length + sep.length + note.length > limit) {
    return { nextDraft: currentDraft, inserted: false, capacityExceeded: true };
  }
  return {
    nextDraft: currentDraft + sep + note,
    inserted: true,
    capacityExceeded: false
  };
}
