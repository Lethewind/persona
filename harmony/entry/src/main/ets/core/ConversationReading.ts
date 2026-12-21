export interface ReadingAnchor { id: string; offset: number; atEnd: boolean; clearFloorSeq?: number }
export interface ReadingBoundary { nextIndex: number; fromBottom: number }

/** The inverted native transcript lays out the next viewport of rows ahead of the reader.
 * Keep the trailing edge of that measured range if it ends before the newest message. */
export function measuredReadingBoundary(lastVisible: number, bottom: number, viewport: number, gap: number,
  count: number, measuredHeight: (index: number) => number, requested: number = -1): ReadingBoundary | undefined {
  if (lastVisible < 0 || viewport <= 0 || !Number.isFinite(bottom)) return undefined;
  let nextTop = bottom + gap;
  for (let index = lastVisible + 1; index < count; index++) {
    if (requested < 0 ? nextTop >= viewport * 2 : index === requested) {
      return { nextIndex: index, fromBottom: nextTop - viewport };
    }
    const height = measuredHeight(index);
    if (!(height > 0) || !Number.isFinite(height)) return undefined;
    nextTop += height + gap;
  }
  return { nextIndex: count, fromBottom: nextTop - gap - viewport };
}

// The 17pt reading face ends its standard sizes at 23pt and starts its accessibility sizes at 28pt.
// Harmony exposes a continuous scale. Values between those two categories use the nearer one.
export function readingSizeClassChanges(before: number, after: number): boolean {
  const boundary = (23 + 28) / (2 * 17);
  return Number.isFinite(before) && before > 0 && Number.isFinite(after) && after > 0 &&
    (before >= boundary) !== (after >= boundary);
}

export function parseReadingAnchor(value: string): ReadingAnchor {
  try {
    const data = JSON.parse(value) as Record<string, Object>;
    if (data && typeof data['id'] === 'string' && (data['id'] as string).length <= 4096 &&
      typeof data['offset'] === 'number' && Number.isFinite(data['offset'] as number) &&
      typeof data['atEnd'] === 'boolean') {
      const anchor: ReadingAnchor = {
        id: data['id'] as string,
        offset: Math.max(-100000, Math.min(100000, data['offset'] as number)),
        atEnd: data['atEnd'] as boolean
      };
      const floor = data['clearFloorSeq'];
      if (typeof floor === 'number' && Number.isSafeInteger(floor) && floor >= 0) {
        anchor.clearFloorSeq = floor;
      }
      return anchor;
    }
  } catch (_) {}
  return { id: '', offset: 0, atEnd: true };
}
export function readingAnchorIndex(ids: string[], anchor: ReadingAnchor): number { return anchor.id ? ids.indexOf(anchor.id) : -1; }

/** True when a saved manual reading anchor belongs to a missing or different positive clear boundary (#34418). */
export function isReadingAnchorStaleForClearFloor(anchor: ReadingAnchor, liveFloor: number | undefined): boolean {
  if (liveFloor === undefined || liveFloor <= 0) return false;
  if (anchor.atEnd || !anchor.id) return false;
  return anchor.clearFloorSeq === undefined || anchor.clearFloorSeq !== liveFloor;
}

/**
 * Matches web #34418 clear-floor guard when restoring a Direction's reading position:
 * revisiting after an earlier clear is safe within the same boundary; a new clear still cancels the return.
 */
export function shouldCancelReadingReturnForClearFloor(
  prevKey: string,
  prevHistory: string,
  prevFloor: number | undefined,
  nextKey: string,
  nextHistory: string,
  nextFloor: number | undefined,
  savedFloor: number | undefined
): boolean {
  if (nextFloor === undefined || nextFloor <= 0) return false;
  if (savedFloor === undefined || savedFloor !== nextFloor) return true;
  if (prevKey === nextKey && prevHistory === nextHistory && prevFloor === nextFloor) return false;
  if (savedFloor !== undefined && savedFloor === nextFloor && (prevKey !== nextKey || !prevHistory)) {
    return false;
  }
  return true;
}

const MAX_DIRECTION_READING_MEMORY: number = 64;

/** Bounded in-session LRU memory of Direction/conversation reading positions (never stores DOM refs). */
export class DirectionReadingMemory {
  private readonly entries: Map<string, ReadingAnchor> = new Map<string, ReadingAnchor>();
  private readonly revisions: Map<string, number> = new Map<string, number>();
  private rev: number = 0;
  private clearRev: number = 0;
  private readonly maxEntries: number;

  constructor(maxEntries: number = MAX_DIRECTION_READING_MEMORY) {
    this.maxEntries = Number.isFinite(maxEntries) ? Math.max(1, Math.floor(maxEntries)) : MAX_DIRECTION_READING_MEMORY;
  }

  static key(scope: string, manager: string, target: string): string {
    return JSON.stringify([scope, manager, target]);
  }

  revision(k: string): number {
    const found = this.revisions.get(k);
    return found !== undefined ? found : this.clearRev;
  }

  peek(k: string): ReadingAnchor | undefined {
    const found = this.entries.get(k);
    if (!found) return undefined;
    const out: ReadingAnchor = { id: found.id, offset: found.offset, atEnd: found.atEnd };
    if (found.clearFloorSeq !== undefined) out.clearFloorSeq = found.clearFloorSeq;
    return out;
  }

  get(k: string): ReadingAnchor | undefined {
    const found = this.entries.get(k);
    if (!found) return undefined;
    this.entries.delete(k);
    this.entries.set(k, found);
    const out: ReadingAnchor = {
      id: found.id,
      offset: found.offset,
      atEnd: found.atEnd
    };
    if (found.clearFloorSeq !== undefined) out.clearFloorSeq = found.clearFloorSeq;
    return out;
  }

  set(k: string, anchor: ReadingAnchor): void {
    if (!k) return;
    const isAtEnd = anchor.atEnd || !anchor.id;
    const copy: ReadingAnchor = isAtEnd
      ? { id: '', offset: 0, atEnd: true }
      : {
          id: anchor.id.slice(0, 4096),
          offset: Math.max(-100000, Math.min(100000, Number.isFinite(anchor.offset) ? anchor.offset : 0)),
          atEnd: false
        };
    if (anchor.clearFloorSeq !== undefined && Number.isSafeInteger(anchor.clearFloorSeq) && anchor.clearFloorSeq >= 0) {
      copy.clearFloorSeq = anchor.clearFloorSeq;
    }
    if (this.entries.has(k)) this.entries.delete(k);
    this.entries.set(k, copy);
    this.revisions.delete(k);
    this.revisions.set(k, ++this.rev);
    while (this.entries.size > this.maxEntries) {
      const oldest = this.entries.keys().next().value;
      if (oldest === undefined) break;
      this.entries.delete(oldest);
      this.revisions.delete(oldest);
    }
    while (this.revisions.size > this.maxEntries) {
      const oldestRev = this.revisions.keys().next().value;
      if (oldestRev === undefined) break;
      this.revisions.delete(oldestRev);
    }
  }

  delete(k: string): void {
    if (!this.entries.delete(k)) return;
    this.revisions.delete(k);
    this.revisions.set(k, ++this.rev);
    while (this.revisions.size > this.maxEntries) {
      const oldest = this.revisions.keys().next().value;
      if (oldest === undefined) break;
      this.revisions.delete(oldest);
    }
  }

  clear(): void {
    this.entries.clear();
    this.revisions.clear();
    this.clearRev = ++this.rev;
  }

  size(): number {
    return this.entries.size;
  }
}

export interface RelatedReadingPosition extends ReadingAnchor {
  openProcesses: string[];
  expandedTools: string[];
  closedSoloGroups: string[];
}

export const sharedDirectionReadingMemory: DirectionReadingMemory = new DirectionReadingMemory();

export class DirectionReadingCoordinator {
  private readonly memory: DirectionReadingMemory;
  private beginKey: string = '';
  private beginHistory: string = '';
  private beginFloor: number | undefined = undefined;
  private beginMemRev: number = 0;
  private beginSkipMemory: boolean = false;
  private memoryKey: string = '';
  private activeFloor: number | undefined = undefined;

  constructor(memory: DirectionReadingMemory = sharedDirectionReadingMemory) {
    this.memory = memory;
  }

  static parseClearFloor(raw: Object | undefined): number | undefined {
    return typeof raw === 'number' && Number.isSafeInteger(raw) && raw >= 0 ? raw : undefined;
  }

  reset(): void {
    this.memoryKey = '';
    this.activeFloor = undefined;
    this.beginKey = '';
    this.beginHistory = '';
    this.beginFloor = undefined;
    this.beginMemRev = 0;
    this.beginSkipMemory = false;
  }

  save(base: ReadingAnchor, writeLease?: (payload: string) => void): void {
    const saved: ReadingAnchor = this.activeFloor !== undefined
      ? { id: base.id, offset: base.offset, atEnd: base.atEnd, clearFloorSeq: this.activeFloor }
      : { id: base.id, offset: base.offset, atEnd: base.atEnd };
    if (this.memoryKey) this.memory.set(this.memoryKey, saved);
    if (writeLease) writeLease(JSON.stringify(saved));
  }

  begin(
    key: string,
    memKey: string,
    skipMemory: boolean,
    nextFloor: number | undefined,
    nextHistory: string
  ): { remembered?: ReadingAnchor; hasMemory: boolean; cancelled: boolean } {
    this.memoryKey = memKey;
    this.activeFloor = nextFloor;
    this.beginKey = key;
    this.beginHistory = nextHistory;
    this.beginFloor = nextFloor;
    this.beginSkipMemory = skipMemory;
    this.beginMemRev = memKey ? this.memory.revision(memKey) : 0;
    const raw = !skipMemory && memKey ? this.memory.get(memKey) : undefined;
    if (!raw) {
      return { remembered: undefined, hasMemory: false, cancelled: false };
    }
    if (isReadingAnchorStaleForClearFloor(raw, nextFloor)) {
      if (memKey) this.memory.delete(memKey);
      this.beginMemRev = memKey ? this.memory.revision(memKey) : 0;
      return { remembered: undefined, hasMemory: false, cancelled: true };
    }
    return { remembered: raw, hasMemory: true, cancelled: false };
  }

  private clearMemoryIfStale(liveFloor: number | undefined, allowPreTransitionDelete: boolean): void {
    if (!this.memoryKey) return;
    const existing = this.memory.peek(this.memoryKey);
    if (!existing) return;
    if (isReadingAnchorStaleForClearFloor(existing, liveFloor)) {
      this.memory.delete(this.memoryKey);
      return;
    }
    if (allowPreTransitionDelete && this.memory.revision(this.memoryKey) === this.beginMemRev) {
      this.memory.delete(this.memoryKey);
    }
  }

  applyLoaded(
    key: string,
    value: string,
    remembered: ReadingAnchor | undefined,
    liveFloor: number | undefined,
    liveHistory: string,
    hasMemory: boolean = remembered !== undefined
  ): { anchor: ReadingAnchor; cancelled: boolean } {
    if (this.beginKey && this.beginKey !== key) {
      return { anchor: { id: '', offset: 0, atEnd: true }, cancelled: true };
    }
    const transitionCancelled = this.beginKey === key && (
      (this.beginFloor !== undefined && liveFloor !== undefined && liveFloor > 0 && this.beginFloor !== liveFloor) ||
      (this.beginHistory !== '' && liveHistory !== '' && this.beginHistory !== liveHistory)
    );
    this.activeFloor = liveFloor;
    this.beginKey = key;
    this.beginHistory = liveHistory;
    this.beginFloor = liveFloor;
    if (transitionCancelled) {
      this.clearMemoryIfStale(liveFloor, true);
      return { anchor: { id: '', offset: 0, atEnd: true }, cancelled: true };
    }
    // Check if another instance saved or removed an in-session position while lease.read() was pending (R2-05).
    let effectiveHasMemory = hasMemory;
    let effectiveRemembered = remembered;
    if (!this.beginSkipMemory && this.memoryKey && this.memory.revision(this.memoryKey) !== this.beginMemRev) {
      const fresh = this.memory.get(this.memoryKey);
      if (fresh) {
        if (isReadingAnchorStaleForClearFloor(fresh, liveFloor)) {
          this.memory.delete(this.memoryKey);
          return { anchor: { id: '', offset: 0, atEnd: true }, cancelled: true };
        }
        return { anchor: fresh, cancelled: false };
      }
      // Entry was explicitly deleted or cleared mid-read; never resurrect the stale snapshot from begin().
      effectiveHasMemory = false;
      effectiveRemembered = undefined;
    }
    if (effectiveHasMemory && effectiveRemembered) {
      if (isReadingAnchorStaleForClearFloor(effectiveRemembered, liveFloor)) {
        this.clearMemoryIfStale(liveFloor, false);
        return { anchor: { id: '', offset: 0, atEnd: true }, cancelled: true };
      }
      const memOut: ReadingAnchor = { id: effectiveRemembered.id, offset: effectiveRemembered.offset, atEnd: effectiveRemembered.atEnd };
      if (effectiveRemembered.clearFloorSeq !== undefined) memOut.clearFloorSeq = effectiveRemembered.clearFloorSeq;
      return { anchor: memOut, cancelled: false };
    }
    const parsed = parseReadingAnchor(value);
    if (isReadingAnchorStaleForClearFloor(parsed, liveFloor)) {
      this.clearMemoryIfStale(liveFloor, false);
      return { anchor: { id: '', offset: 0, atEnd: true }, cancelled: true };
    }
    const out: ReadingAnchor = { id: parsed.id, offset: parsed.offset, atEnd: parsed.atEnd };
    if (parsed.clearFloorSeq !== undefined) out.clearFloorSeq = parsed.clearFloorSeq;
    return { anchor: out, cancelled: false };
  }
}

/**
 * Bound automatic backward fills to prevent a folding/empty-page loop from paging forever.
 * Mirrors Web `MAX_AUTO_EARLIER_FILLS`. Returns the next allowed fill count or null when capped.
 */
export const MAX_AUTO_EARLIER_FILLS = 4;

export function nextAutoEarlierFill(usedFills: number): number | null {
  if (!Number.isInteger(usedFills) || usedFills < 0) return MAX_AUTO_EARLIER_FILLS;
  if (usedFills >= MAX_AUTO_EARLIER_FILLS) return null;
  return usedFills + 1;
}

/**
 * Stateful consecutive-auto-fill budget for the reading surface. A manual (button) page resets the
 * burst; automatic near-top fills are capped so a hub that keeps returning `has_more` with moving
 * cursors cannot cascade into an infinite paging loop.
 */
export class AutoEarlierFillBudget {
  private used = 0;

  /** Record one automatic fill; returns false once the cap is reached. */
  allowAutoFill(): boolean {
    const next = nextAutoEarlierFill(this.used);
    if (next === null) return false;
    this.used = next;
    return true;
  }

  reset(): void {
    this.used = 0;
  }

  /**
   * A genuine user scroll toward newer rows (positive offset in Conversation's sign convention:
   * negative pulls toward earlier/top rows) leaves the parked-at-top burst episode. Rearming here
   * means returning to the top later starts a fresh bounded burst instead of staying rejected by
   * an already-spent budget (#35940). Callers must only pass user-sourced, non-zero offsets.
   */
  observeUserScroll(offset: number): void {
    if (Number.isFinite(offset) && offset > 0) this.reset();
  }

  /**
   * An explicit pull-to-earlier or reach-start gesture is a deliberate new paging request, not
   * another automatic back-pull in the same parked burst. Rearm so a spent cap cannot reject the
   * gesture's page.
   */
  rearmForGesture(): void {
    this.reset();
  }

  get usedFills(): number {
    return this.used;
  }
}
