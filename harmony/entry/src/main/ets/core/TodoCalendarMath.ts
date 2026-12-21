/**
 * Pure TypeScript calendar navigation, month-grid, pinch-zoom, and pager-swipe math.
 * Zero ArkUI imports, ArkTS strict compatible.
 */

export type TodoCalendarMode = 'day' | 'week' | 'month' | 'year';

export const TODO_CALENDAR_MODES: string[] = ['day', 'week', 'month', 'year'];
export const CALENDAR_BACK_EDGE_VP = 24;
export const CALENDAR_PINCH_OUT_THRESHOLD = 0.78;
export const CALENDAR_PINCH_IN_THRESHOLD = 1.28;
export const CALENDAR_YEAR_WINDOW_RADIUS = 2;

export const CALENDAR_PINCH_SCALE_MIN = 0.88;
export const CALENDAR_PINCH_SCALE_MAX = 1.14;

export interface CalendarMonthGrid {
  readonly year: number;
  readonly month: number; // 0-based (0..11)
  readonly lead: number;  // 0..6 leading empty cells before day 1
  readonly days: number[]; // local midnight timestamps for days 1..daysInMonth
}

export interface CalendarPagerSwipeInput {
  readonly startX: number;
  readonly offsetX: number;
  readonly offsetY: number;
  readonly velocityX?: number;
  readonly width: number;
  readonly disabled?: boolean;
  readonly backEdgeVp?: number;
}

export function isValidCalendarMode(mode: string): boolean {
  return mode === 'day' || mode === 'week' || mode === 'month' || mode === 'year';
}

export function todoCalendarStepMode(mode: string, direction: number): TodoCalendarMode {
  const index = TODO_CALENDAR_MODES.indexOf(mode);
  const current = index >= 0 ? index : 0;
  if (!Number.isFinite(direction) || direction === 0) return TODO_CALENDAR_MODES[current] as TodoCalendarMode;
  const step = direction > 0 ? 1 : -1;
  const next = Math.max(0, Math.min(TODO_CALENDAR_MODES.length - 1, current + step));
  return TODO_CALENDAR_MODES[next] as TodoCalendarMode;
}

export function todoCalendarUpMode(mode: string): TodoCalendarMode | undefined {
  if (mode === 'day' || mode === 'week') return 'month';
  if (mode === 'month') return 'year';
  return undefined;
}

export function todoCalendarShiftAnchor(mode: string, anchorMs: number, delta: number): number {
  const base = Number.isFinite(anchorMs) ? anchorMs : Date.now();
  if (!Number.isFinite(delta) || delta === 0) return base;
  const step = Math.trunc(delta);
  if (step === 0) return base;
  const date = new Date(base);
  if (mode === 'week') {
    date.setDate(date.getDate() + step * 7);
    return date.getTime();
  }
  if (mode === 'month') {
    const day = date.getDate();
    date.setDate(1);
    date.setMonth(date.getMonth() + step);
    const maxDay = new Date(date.getFullYear(), date.getMonth() + 1, 0).getDate();
    date.setDate(Math.min(day, maxDay));
    return date.getTime();
  }
  if (mode === 'year') {
    const month = date.getMonth();
    const day = date.getDate();
    date.setDate(1);
    date.setFullYear(date.getFullYear() + step, month, 1);
    const maxDay = new Date(date.getFullYear(), month + 1, 0).getDate();
    date.setDate(Math.min(day, maxDay));
    return date.getTime();
  }
  date.setDate(date.getDate() + step);
  return date.getTime();
}

export function todoCalendarMonthGrid(monthAnchorMs: number, weekStart: number = 1): CalendarMonthGrid {
  const anchor = Number.isFinite(monthAnchorMs) ? monthAnchorMs : Date.now();
  const date = new Date(anchor);
  const year = date.getFullYear();
  const month = date.getMonth();
  const first = new Date(year, month, 1, 0, 0, 0, 0);
  const safeWeekStart = Number.isFinite(weekStart) ? Math.trunc(weekStart) : 1;
  const normalizedWeekStart = ((safeWeekStart % 7) + 7) % 7;
  const lead = (first.getDay() - normalizedWeekStart + 7) % 7;
  const daysInMonth = new Date(year, month + 1, 0).getDate();
  const days: number[] = [];
  for (let d = 1; d <= daysInMonth; d++) {
    days.push(new Date(year, month, d, 0, 0, 0, 0).getTime());
  }
  return { year, month, lead, days };
}

export function todoCalendarYearRange(anchorMs: number, radius: number = CALENDAR_YEAR_WINDOW_RADIUS): number[] {
  const anchor = Number.isFinite(anchorMs) ? anchorMs : Date.now();
  const centerYear = new Date(anchor).getFullYear();
  const span = Number.isFinite(radius) ? Math.max(0, Math.trunc(radius)) : CALENDAR_YEAR_WINDOW_RADIUS;
  const years: number[] = [];
  for (let y = centerYear - span; y <= centerYear + span; y++) {
    years.push(y);
  }
  return years;
}

export function clampCalendarPinchScale(scale: number): number {
  if (!Number.isFinite(scale) || scale <= 0) return 1;
  return Math.max(CALENDAR_PINCH_SCALE_MIN, Math.min(CALENDAR_PINCH_SCALE_MAX, scale));
}

export function evaluateCalendarPinchStep(mode: string, scale: number): TodoCalendarMode | undefined {
  if (!Number.isFinite(scale) || scale <= 0) return undefined;
  const current: TodoCalendarMode = isValidCalendarMode(mode) ? (mode as TodoCalendarMode) : 'day';
  if (scale <= CALENDAR_PINCH_OUT_THRESHOLD) {
    const next = todoCalendarStepMode(current, 1);
    return next !== current ? next : undefined;
  }
  if (scale >= CALENDAR_PINCH_IN_THRESHOLD) {
    const next = todoCalendarStepMode(current, -1);
    return next !== current ? next : undefined;
  }
  return undefined;
}

export function evaluateCalendarPagerSwipe(input: CalendarPagerSwipeInput): number {
  if (input.disabled) return 0;
  if (!Number.isFinite(input.startX) || !Number.isFinite(input.offsetX) || !Number.isFinite(input.offsetY)) return 0;
  if (!Number.isFinite(input.width) || input.width <= 0) return 0;

  const backEdge = input.backEdgeVp !== undefined && Number.isFinite(input.backEdgeVp) ? input.backEdgeVp : CALENDAR_BACK_EDGE_VP;
  if (input.startX <= backEdge) return 0;

  const absX = Math.abs(input.offsetX);
  const absY = Math.abs(input.offsetY);
  if (absY >= absX) return 0;

  const velocityX = input.velocityX !== undefined && Number.isFinite(input.velocityX) ? input.velocityX : 0;
  const projectedX = input.offsetX + velocityX * 0.15;
  const distanceThreshold = input.width * 0.35;
  const projectedThreshold = input.width * 0.5;
  const fastFlick = Math.abs(velocityX) >= 450 && absX >= 24 && input.offsetX * velocityX > 0;

  if (Math.abs(projectedX) >= projectedThreshold) {
    return projectedX < 0 ? 1 : -1;
  }
  if (fastFlick || (absX >= distanceThreshold && input.offsetX * projectedX > 0)) {
    return input.offsetX < 0 ? 1 : -1;
  }
  return 0;
}
