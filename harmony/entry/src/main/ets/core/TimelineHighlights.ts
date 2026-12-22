/**
 * Pure TypeScript core logic for experimental `timeline_highlights`:
 * - Canonical mark normalization & priority (`needs_you > starred > decision > conclusion`)
 * - Non-user origin normalization (`supervision`, `scheduled`, `relay`, `extension`, `system`)
 * - `UserInputPosition` / `UserInputIndex` / `UserInputPreviews` parsing & validation
 * - Deterministic turn highlight classification & `star.seq` / local optimistic overlays
 * - Category counts, filtering, 4-way semantic geometry, haptic tiers, and edge-scrub slot allocation
 *
 * Zero ArkUI imports so Node host tests and ArkTS can import directly.
 */

export const HIGHLIGHT_MARKS = [
  'needs_you',
  'starred',
  'decision',
  'conclusion'
] as const;

export type HighlightMark = (typeof HIGHLIGHT_MARKS)[number];

export const HIGHLIGHT_ORIGINS = [
  'supervision',
  'scheduled',
  'relay',
  'extension',
  'system'
] as const;

export type HighlightOrigin = (typeof HIGHLIGHT_ORIGINS)[number];

export type HighlightFilter =
  | 'all'
  | 'important'
  | 'needs_you'
  | 'starred'
  | 'decision'
  | 'conclusion';

export type HighlightTier = 'p0' | 'p1' | 'p2' | 'normal';
export type HighlightShape = 'diamond' | 'star' | 'diamond-open' | 'square';
export type HighlightTone = 'orange' | 'attention' | 'accent' | 'green';
export type HighlightHapticTier = 'impactMedium' | 'impactLight' | 'selection' | 'tick';

export interface HighlightTierSpec {
  readonly tier: HighlightTier;
  readonly width: number;
  readonly height: number;
  readonly opacity: number;
  readonly shape: HighlightShape;
  readonly tone: HighlightTone;
}

export const HIGHLIGHT_TIER_STYLE: Record<HighlightMark, HighlightTierSpec> = {
  needs_you: { tier: 'p0', width: 16, height: 3, opacity: 1, shape: 'diamond', tone: 'orange' },
  starred: { tier: 'p1', width: 14, height: 2.5, opacity: 1, shape: 'star', tone: 'attention' },
  decision: { tier: 'p1', width: 14, height: 2.5, opacity: 1, shape: 'diamond-open', tone: 'accent' },
  conclusion: { tier: 'p2', width: 12, height: 2, opacity: 1, shape: 'square', tone: 'green' }
};

export const MAX_INPUT_PREVIEWS: number = 16;
export const MAX_NAVIGATION_SEQ: number = 2147483646;
export const EDGE_SCRUB_HIGHLIGHT_GAP_MIN: number = 10;
export const EDGE_SCRUB_HIGHLIGHT_GAP_MAX: number = 22;

const MARK_RANK: ReadonlyMap<string, number> = new Map(HIGHLIGHT_MARKS.map((m, i) => [m, i]));
const ORIGIN_SET: ReadonlySet<string> = new Set(HIGHLIGHT_ORIGINS);
const POSITIONAL_ITEM_RE: RegExp = /^line\d+#\d+$/;
const FINGERPRINT_HEX_RE: RegExp = /^[0-9a-fA-F]{32}$/;
const LIVE_NEEDS_YOU_KINDS: ReadonlySet<string> = new Set([
  'question',
  'plan',
  'permission',
  'screen',
  'elicitation'
]);

export interface UserInputRef {
  readonly id: string;
  readonly seq: number;
}

export interface UserInputPosition {
  readonly id: string;
  readonly seq: number;
  readonly preview?: string;
  readonly answer?: string;
  readonly attachments?: number;
  readonly marks?: HighlightMark[];
  readonly origin?: string;
  readonly changed_files?: number;
}

export interface UserInputIndex {
  readonly total: number;
  readonly inputs: UserInputPosition[];
  readonly history: string;
  readonly clear_floor_seq?: number;
  readonly highlights_pending?: boolean;
}

export interface UserInputPreviews {
  readonly inputs: UserInputPosition[];
  readonly history: string;
}

export interface HighlightCategoryCounts {
  readonly all: number;
  readonly important: number;
  readonly needs_you: number;
  readonly starred: number;
  readonly decision: number;
  readonly conclusion: number;
}

export interface HighlightEdgeScrubGeometry {
  readonly primary: HighlightMark | null;
  readonly tier: HighlightTier;
  readonly shape: HighlightShape | null;
  readonly width: number;
  readonly height: number;
  readonly opacity: number;
  readonly dashed: boolean;
  readonly starOverlay: boolean;
}

export interface HighlightTurnItem {
  readonly id: string;
  readonly seq: number;
  readonly ordinal: number;
  readonly lineId?: string;
  readonly lineIndex?: number;
  readonly preview: string;
  readonly answer?: string;
  readonly attachments?: number;
  readonly marks?: readonly HighlightMark[];
  readonly origin?: string;
  readonly changedFiles?: number;
  readonly loadPreview?: boolean;
}

export interface LocalStarOverlayEntry {
  readonly itemId: string;
  readonly proof?: string;
  readonly seq?: number;
  readonly pending?: 'add' | 'remove';
  readonly id?: string;
}

export interface LocalInteractionOverlayEntry {
  readonly machine_id?: string;
  readonly session_id?: string;
  readonly kind: string;
  readonly tool_use_id?: string;
  readonly folded_under?: string;
  readonly folded_side?: string;
  readonly delegating?: boolean;
  readonly mirror_of?: string;
  readonly decision_scope?: string;
  readonly tool_name?: string;
}

export interface LoadedItemOverlayMeta {
  readonly id: string;
  readonly seq?: number;
  readonly tool_use_id?: string;
  readonly source_fingerprint?: string;
}

export interface LoadedLineOverlayMeta {
  readonly lineId: string;
  readonly itemIds: readonly string[];
}

export interface HighlightClassifierItem {
  readonly id: string;
  readonly seq: number;
  readonly role?: string;
  readonly kind?: string;
  readonly text?: string;
  readonly tool_use_id?: string;
  readonly tool_name?: string;
  readonly tool_input?: Record<string, Object>;
  readonly is_error?: boolean;
  readonly queued?: boolean;
  readonly wake?: boolean;
  readonly from?: string;
  readonly client_msg_id?: string;
  readonly supervision_user?: boolean;
  readonly fold?: { readonly supervision_user?: boolean };
  readonly source?: { readonly kind?: string; readonly title?: string };
  readonly injected?: { readonly state?: string; readonly kind?: string; readonly level?: string; readonly title?: string };
  readonly botmux?: { readonly kind?: string; readonly sender_type?: string; readonly text?: string };
}

export interface StarSeqFixtureEntry {
  readonly id?: string;
  readonly machine_id?: string;
  readonly session_id?: string;
  readonly item_id: string;
  readonly conversation?: string;
  readonly source_fingerprint?: string;
  readonly seq?: number;
}

function asRecord(value: Object | undefined | null): Record<string, Object> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return {};
  return value as Record<string, Object>;
}

/**
 * Deduplicate and sort highlight marks into canonical priority order:
 * `needs_you > starred > decision > conclusion`.
 * Legacy Phase 1 marks (`error`, `interrupted`, `delivered`) and unknown future marks are ignored safely.
 */
export function normalizeHighlightMarks(marks?: readonly string[]): HighlightMark[] {
  if (!marks || marks.length === 0) return [];
  const seen = new Set<HighlightMark>();
  for (const raw of marks) {
    if (typeof raw === 'string' && MARK_RANK.has(raw)) {
      seen.add(raw as HighlightMark);
    }
  }
  if (seen.size <= 1) return Array.from(seen);
  return Array.from(seen).sort((a, b) => (MARK_RANK.get(a) ?? 99) - (MARK_RANK.get(b) ?? 99));
}

export function primaryHighlightMark(marks?: readonly string[]): HighlightMark | null {
  if (!marks || marks.length === 0) return null;
  let best: HighlightMark | null = null;
  let bestRank = Infinity;
  for (const raw of marks) {
    if (typeof raw !== 'string') continue;
    const rank = MARK_RANK.get(raw);
    if (rank !== undefined && rank < bestRank) {
      bestRank = rank;
      best = raw as HighlightMark;
    }
  }
  return best;
}

export function classifyHighlightTier(marks?: readonly string[]): HighlightTier {
  const primary = primaryHighlightMark(marks);
  if (!primary) return 'normal';
  return HIGHLIGHT_TIER_STYLE[primary].tier;
}

export function hasHighlightStarOverlay(marks?: readonly string[]): boolean {
  const primary = primaryHighlightMark(marks);
  if (primary !== 'needs_you') return false;
  return Boolean(marks && marks.includes('starred'));
}

export function normalizeHighlightOrigin(origin?: string): HighlightOrigin | null {
  if (!origin || typeof origin !== 'string') return null;
  const trimmed = origin.trim();
  if (!trimmed) return null;
  if (trimmed === 'scheduled_task') return 'scheduled';
  if (trimmed === 'conversation') return 'relay';
  return ORIGIN_SET.has(trimmed) ? (trimmed as HighlightOrigin) : null;
}

export function highlightMarkLabelKey(mark: HighlightMark): string {
  return 'timeline_mark_' + mark;
}

export function highlightOriginLabelKey(origin?: string): string | null {
  const norm = normalizeHighlightOrigin(origin);
  return norm ? 'timeline_origin_' + norm : null;
}

export function isImportantHighlight(turn: { readonly marks?: readonly string[] }): boolean {
  return primaryHighlightMark(turn.marks) !== null;
}

export function turnMatchesHighlightFilter(
  turn: { readonly marks?: readonly string[] },
  filter: HighlightFilter
): boolean {
  if (filter === 'all') return true;
  const marks = normalizeHighlightMarks(turn.marks);
  if (filter === 'important') return marks.length > 0;
  return marks.includes(filter);
}

export function countHighlightCategories(
  turns: readonly { readonly marks?: readonly string[] }[]
): HighlightCategoryCounts {
  let important = 0;
  let needsYou = 0;
  let starred = 0;
  let decision = 0;
  let conclusion = 0;
  for (const turn of turns) {
    const marks = normalizeHighlightMarks(turn.marks);
    if (marks.length === 0) continue;
    important++;
    if (marks.includes('needs_you')) needsYou++;
    if (marks.includes('starred')) starred++;
    if (marks.includes('decision')) decision++;
    if (marks.includes('conclusion')) conclusion++;
  }
  return {
    all: turns.length,
    important: important,
    needs_you: needsYou,
    starred: starred,
    decision: decision,
    conclusion: conclusion
  };
}

export function mergeHighlightMarks(
  base?: readonly string[],
  add?: readonly HighlightMark[],
  remove?: readonly HighlightMark[]
): HighlightMark[] | undefined {
  const set = new Set<HighlightMark>(normalizeHighlightMarks(base));
  if (add) {
    for (const m of add) {
      if (MARK_RANK.has(m)) set.add(m);
    }
  }
  if (remove) {
    for (const m of remove) set.delete(m);
  }
  if (set.size === 0) return undefined;
  return Array.from(set).sort((a, b) => (MARK_RANK.get(a) ?? 99) - (MARK_RANK.get(b) ?? 99));
}

/**
 * Parse and validate one `UserInputPosition`, safely tolerating unknown future fields
 * and normalizing legacy/unknown mark values.
 */
export function parseUserInputPosition(raw: Object | undefined | null): UserInputPosition | null {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  const rec = raw as Record<string, Object>;
  const id = rec['id'];
  const seq = rec['seq'];
  if (typeof id !== 'string' || !id || typeof seq !== 'number' || !Number.isSafeInteger(seq) || seq <= 0) {
    return null;
  }
  const preview = rec['preview'];
  if (preview !== undefined && typeof preview !== 'string') return null;
  const answer = rec['answer'];
  if (answer !== undefined && typeof answer !== 'string') return null;
  const attachments = rec['attachments'];
  if (attachments !== undefined && (typeof attachments !== 'number' || !Number.isSafeInteger(attachments) || attachments < 0)) {
    return null;
  }
  const origin = rec['origin'];
  if (origin !== undefined && typeof origin !== 'string') return null;
  const changedFiles = rec['changed_files'];
  if (changedFiles !== undefined && (typeof changedFiles !== 'number' || !Number.isSafeInteger(changedFiles) || changedFiles < 0)) {
    return null;
  }
  let marks: HighlightMark[] | undefined = undefined;
  if (rec['marks'] !== undefined) {
    if (!Array.isArray(rec['marks'])) return null;
    const rawMarks: string[] = [];
    for (const entry of rec['marks'] as Object[]) {
      if (typeof entry !== 'string' || entry.length === 0) return null;
      rawMarks.push(entry);
    }
    const normalized = normalizeHighlightMarks(rawMarks);
    if (normalized.length > 0) marks = normalized;
  }
  const out: UserInputPosition = {
    id: id,
    seq: seq,
    ...(preview !== undefined ? { preview: preview as string } : {}),
    ...(answer !== undefined ? { answer: answer as string } : {}),
    ...(attachments !== undefined && (attachments as number) > 0 ? { attachments: attachments as number } : {}),
    ...(marks ? { marks: marks } : {}),
    ...(origin ? { origin: origin as string } : {}),
    ...(changedFiles !== undefined && (changedFiles as number) > 0 ? { changed_files: changedFiles as number } : {})
  };
  return out;
}

export function parseUserInputPreviews(raw: Object | undefined | null): UserInputPreviews | null {
  const rec = asRecord(raw);
  if (!Array.isArray(rec['inputs']) || typeof rec['history'] !== 'string') return null;
  const seenIds = new Set<string>();
  let lastSeq = 0;
  const inputs: UserInputPosition[] = [];
  for (const entry of rec['inputs'] as Object[]) {
    const pos = parseUserInputPosition(entry);
    if (!pos || seenIds.has(pos.id) || pos.seq < lastSeq) return null;
    seenIds.add(pos.id);
    lastSeq = pos.seq;
    inputs.push(pos);
  }
  return {
    inputs: inputs,
    history: rec['history'] as string
  };
}

export function parseUserInputIndex(raw: Object | undefined | null): UserInputIndex | null {
  const rec = asRecord(raw);
  const previews = parseUserInputPreviews(raw);
  if (!previews) return null;
  const total = rec['total'];
  if (typeof total !== 'number' || !Number.isSafeInteger(total) || total !== previews.inputs.length) {
    return null;
  }
  const pending = rec['highlights_pending'];
  if (pending !== undefined && typeof pending !== 'boolean') return null;
  const floor = rec['clear_floor_seq'];
  if (floor !== undefined && (typeof floor !== 'number' || !Number.isSafeInteger(floor) || floor < 0)) {
    return null;
  }
  return {
    total: total,
    inputs: previews.inputs,
    history: previews.history,
    ...(floor !== undefined ? { clear_floor_seq: floor as number } : {}),
    ...(pending !== undefined ? { highlights_pending: pending as boolean } : {})
  };
}

export function validUserInputIndex(value: Object | undefined | null): boolean {
  return parseUserInputIndex(value) !== null;
}

export function highlightGeometryForTurn(
  turn: { readonly marks?: readonly string[]; readonly origin?: string },
  isPicked: boolean,
  isCurrent: boolean = false
): HighlightEdgeScrubGeometry {
  const primary = primaryHighlightMark(turn.marks);
  const spec = primary ? HIGHLIGHT_TIER_STYLE[primary] : null;
  const dashed = Boolean(normalizeHighlightOrigin(turn.origin) && spec);
  const baseWidth = spec
    ? (dashed ? Math.max(6, spec.width - 3) : spec.width)
    : 9;
  const baseHeight = spec ? spec.height : 2;
  const width = isPicked
    ? (spec ? (dashed ? 17 : 20) : 18)
    : isCurrent
      ? (spec ? (dashed ? 15 : 18) : 14)
      : baseWidth;
  const height = isPicked ? Math.max(3, baseHeight + 0.5) : baseHeight;
  const opacity = isPicked || isCurrent || spec ? 1 : 0.65;
  return {
    primary: primary,
    tier: spec ? spec.tier : 'normal',
    shape: spec ? spec.shape : null,
    width: width,
    height: height,
    opacity: opacity,
    dashed: dashed,
    starOverlay: hasHighlightStarOverlay(turn.marks)
  };
}

export function hapticTierForHighlight(marks?: readonly string[]): HighlightHapticTier {
  const primary = primaryHighlightMark(marks);
  if (primary === 'needs_you') return 'impactMedium';
  if (primary === 'starred' || primary === 'decision') return 'impactLight';
  if (primary === 'conclusion') return 'selection';
  return 'tick';
}

/**
 * Allocate visible tick indices for the edge scrub strip, preserving every important turn
 * (`needs_you`, `starred`, `decision`, `conclusion`), the active turn, and recent tail turns
 * when total turns exceed what fits in `height` at `EDGE_SCRUB_HIGHLIGHT_GAP_MIN`.
 */
export function fitHighlightEdgeScrubIndices(
  turns: readonly { readonly marks?: readonly string[] }[],
  height: number,
  topMargin: number,
  bottomMargin: number,
  activeIndex: number = -1
): number[] {
  const n = turns.length;
  const room = height - topMargin - bottomMargin;
  if (n <= 0 || room <= 0) return [];
  const fits = Math.max(1, Math.floor(room / EDGE_SCRUB_HIGHLIGHT_GAP_MIN) + 1);
  if (n <= fits) {
    const all: number[] = [];
    for (let i = 0; i < n; i++) all.push(i);
    return all;
  }

  const kept = new Uint8Array(n);
  let keptCount = 0;
  const keep = (i: number) => {
    if (i >= 0 && i < n && !kept[i] && keptCount < fits) {
      kept[i] = 1;
      keptCount++;
    }
  };

  // Priority 1: latest turn & active turn & recent 4 tail turns
  keep(n - 1);
  if (activeIndex >= 0 && activeIndex < n) keep(activeIndex);
  // Priority 2: important turns (newest first if budget is tighter than important count)
  for (let i = n - 1; i >= 0 && keptCount < fits; i--) {
    if (isImportantHighlight(turns[i])) keep(i);
  }
  // Priority 3: recent turns near the tail
  for (let i = n - 2; i >= Math.max(0, n - 5) && keptCount < fits; i--) {
    keep(i);
  }
  // Priority 4: evenly sampled ordinary turns across the remaining budget
  const remaining = fits - keptCount;
  if (remaining > 0) {
    for (let slot = 0; slot < remaining && keptCount < fits; slot++) {
      const idx = Math.min(n - 1, Math.floor(((slot + 0.5) * n) / remaining));
      keep(idx);
    }
    if (keptCount < fits) {
      for (let i = 0; i < n && keptCount < fits; i++) keep(i);
    }
  }

  const out: number[] = [];
  for (let i = 0; i < n; i++) {
    if (kept[i]) out.push(i);
  }
  return out;
}

export function findAdjacentImportantIndex(
  turns: readonly { readonly marks?: readonly string[] }[],
  fromIndex: number,
  direction: -1 | 1,
  filter: HighlightFilter = 'important'
): number {
  const effective: HighlightFilter = filter === 'all' ? 'important' : filter;
  if (turns.length === 0) return -1;
  const start = fromIndex < 0
    ? (direction > 0 ? 0 : turns.length - 1)
    : fromIndex + direction;
  for (let i = start; i >= 0 && i < turns.length; i += direction) {
    if (turnMatchesHighlightFilter(turns[i], effective)) return i;
  }
  return -1;
}

export function inputEntryId(id: string): string {
  const hash = id.indexOf('#');
  return hash >= 0 ? id.slice(0, hash) : id;
}

export function timelineHighlightsIndexPath(
  machineId: string,
  sessionId: string,
  includeBeforeClear: boolean = false
): string {
  const base = '/api/v1/sessions/' + encodeURIComponent(machineId) + '/' + encodeURIComponent(sessionId) +
    '/items?user_inputs=1&meta_only=1&highlights=1';
  return includeBeforeClear ? base + '&include_before_clear=1' : base;
}

export function timelineHighlightsPreviewPath(
  machineId: string,
  sessionId: string,
  positions: readonly UserInputRef[],
  history: string = ''
): string {
  const parts: string[] = [];
  const seen = new Set<string>();
  for (const pos of positions) {
    if (parts.length >= MAX_INPUT_PREVIEWS) break;
    if (!pos.id || !Number.isSafeInteger(pos.seq) || pos.seq <= 0 || pos.seq > MAX_NAVIGATION_SEQ) continue;
    const key = String(pos.seq) + ':' + pos.id;
    if (seen.has(key)) continue;
    seen.add(key);
    parts.push('preview=' + encodeURIComponent(key));
  }
  parts.push('highlights=1');
  if (history) parts.push('history=' + encodeURIComponent(history));
  return '/api/v1/sessions/' + encodeURIComponent(machineId) + '/' + encodeURIComponent(sessionId) +
    '/items?' + parts.join('&');
}

export function findTurnIndexBySeq(
  turns: readonly { readonly seq: number }[],
  seq: number
): number {
  if (!Number.isSafeInteger(seq) || seq <= 0 || turns.length === 0) return -1;
  let best = -1;
  for (let i = 0; i < turns.length; i++) {
    const s = turns[i].seq;
    if (!Number.isSafeInteger(s) || s <= 0) continue;
    if (s <= seq) best = i;
    else break;
  }
  return best;
}

function isPositionalId(id: string): boolean {
  return POSITIONAL_ITEM_RE.test(id);
}

function hasValidHexFingerprint(fp?: string): boolean {
  return typeof fp === 'string' && FINGERPRINT_HEX_RE.test(fp.trim());
}

/**
 * Apply `StarInput.seq` mapping onto `UserInputPosition[]`, matching `star-seq-cases.json`
 * (`inputs[i].seq <= star.seq < inputs[i+1].seq`, requiring 32-hex `source_fingerprint` on positional IDs).
 */
export function applyStarSeqOverlay(
  inputs: readonly UserInputPosition[],
  stars: readonly StarSeqFixtureEntry[],
  itemFingerprints?: ReadonlyMap<string, string>
): UserInputPosition[] {
  if (inputs.length === 0 || stars.length === 0) return inputs.slice();
  const byId = new Map<string, number>();
  for (let i = 0; i < inputs.length; i++) byId.set(inputs[i].id, i);

  const markedIndices = new Set<number>();
  for (const star of stars) {
    if (!star.item_id) continue;
    const positional = isPositionalId(star.item_id);
    if (positional) {
      if (!hasValidHexFingerprint(star.source_fingerprint)) continue;
      if (itemFingerprints) {
        const knownFp = itemFingerprints.get(star.item_id);
        if (knownFp && knownFp.toLowerCase() !== star.source_fingerprint!.trim().toLowerCase()) continue;
      }
    }
    const direct = byId.get(star.item_id);
    if (direct !== undefined) {
      markedIndices.add(direct);
      continue;
    }
    if (typeof star.seq === 'number' && Number.isSafeInteger(star.seq) && star.seq > 0) {
      const idx = findTurnIndexBySeq(inputs, star.seq);
      if (idx >= 0) markedIndices.add(idx);
    }
  }

  return inputs.map((pos, idx) => {
    if (!markedIndices.has(idx)) return pos;
    const merged = mergeHighlightMarks(pos.marks, ['starred']);
    if (!merged) return pos;
    return { ...pos, marks: merged };
  });
}

/**
 * Overlay local starred entries (active + optimistic add/remove, supporting both loaded line IDs
 * and unloaded turns via direct item ID or additive `star.seq`) and live non-folded owner-facing
 * pending interactions onto turn items for immediate local-first feedback.
 */
export function overlayLocalHighlights<T extends { readonly id: string; readonly seq: number; readonly lineId?: string; readonly marks?: readonly string[] }>(
  turns: readonly T[],
  lines: readonly LoadedLineOverlayMeta[],
  items: readonly LoadedItemOverlayMeta[],
  machineId: string,
  sessionId: string,
  starredEntries: readonly LocalStarOverlayEntry[],
  interactions: readonly LocalInteractionOverlayEntry[]
): T[] {
  if (turns.length === 0) return turns.slice();

  const starredAdded = new Map<string, LocalStarOverlayEntry>();
  const starredRemoved = new Map<string, LocalStarOverlayEntry>();
  for (const entry of starredEntries) {
    if (!entry.itemId) continue;
    if (entry.pending === 'remove') starredRemoved.set(entry.itemId, entry);
    else if (entry.id || entry.pending === 'add') starredAdded.set(entry.itemId, entry);
  }

  const activeIx = interactions.filter((ix) => {
    if (ix.machine_id && ix.machine_id !== machineId) return false;
    if (ix.session_id && ix.session_id !== sessionId) return false;
    if (ix.folded_under || ix.folded_side || ix.delegating || ix.mirror_of) return false;
    if (ix.tool_name === 'ask_user' && ix.decision_scope === 'internal') return false;
    return LIVE_NEEDS_YOU_KINDS.has(ix.kind);
  });
  const activeToolUseIds = new Set<string>();
  for (const ix of activeIx) {
    if (ix.tool_use_id) activeToolUseIds.add(ix.tool_use_id);
  }

  if (starredAdded.size === 0 && starredRemoved.size === 0 && activeIx.length === 0) {
    return turns.slice();
  }

  const itemFingerprint = new Map<string, string>();
  const toolUseItemIds = new Set<string>();
  for (const it of items) {
    if (it.source_fingerprint) itemFingerprint.set(it.id, it.source_fingerprint.toLowerCase());
    if (it.tool_use_id && activeToolUseIds.has(it.tool_use_id)) toolUseItemIds.add(it.id);
  }

  const fingerprintMatches = (entry: LocalStarOverlayEntry): boolean => {
    if (!isPositionalId(entry.itemId)) return true;
    const proof = (entry.proof || '').trim().toLowerCase();
    if (!hasValidHexFingerprint(proof)) return false;
    const fp = itemFingerprint.get(entry.itemId) || '';
    if (fp) return proof === fp;
    return true;
  };

  const lineStarAdd = new Set<string>();
  const lineStarRemove = new Set<string>();
  const lineNeedsYou = new Set<string>();
  const matchedLoadedItemIds = new Set<string>();

  for (const line of lines) {
    let anyStarred = false;
    let anyRemoved = false;
    for (const id of line.itemIds) {
      if (toolUseItemIds.has(id)) lineNeedsYou.add(line.lineId);
      const added = starredAdded.get(id);
      if (added) {
        matchedLoadedItemIds.add(id);
        if (fingerprintMatches(added)) anyStarred = true;
      } else {
        const removed = starredRemoved.get(id);
        if (removed) {
          matchedLoadedItemIds.add(id);
          if (fingerprintMatches(removed)) anyRemoved = true;
        }
      }
    }
    if (anyStarred) lineStarAdd.add(line.lineId);
    else if (anyRemoved) lineStarRemove.add(line.lineId);
  }

  const turnStarAdd = new Set<number>();
  const turnStarRemove = new Set<number>();
  const turnIndexById = new Map<string, number>();
  for (let i = 0; i < turns.length; i++) {
    turnIndexById.set(turns[i].id, i);
  }

  const mapUnloaded = (entries: Map<string, LocalStarOverlayEntry>, target: Set<number>) => {
    entries.forEach((entry) => {
      if (matchedLoadedItemIds.has(entry.itemId)) return;
      if (!fingerprintMatches(entry)) return;
      const direct = turnIndexById.get(entry.itemId);
      if (direct !== undefined) {
        target.add(direct);
        return;
      }
      if (typeof entry.seq === 'number' && Number.isSafeInteger(entry.seq) && entry.seq > 0) {
        const bySeq = findTurnIndexBySeq(turns, entry.seq);
        if (bySeq >= 0) target.add(bySeq);
      }
    });
  };
  mapUnloaded(starredAdded, turnStarAdd);
  mapUnloaded(starredRemoved, turnStarRemove);

  const matchedToolNeedsYou = lineNeedsYou.size > 0;
  const anyServerNeedsYou = turns.some((t) => Boolean(t.marks && t.marks.includes('needs_you')));
  const fallbackNeedsYouIndex = activeIx.length > 0 && !matchedToolNeedsYou && !anyServerNeedsYou
    ? turns.length - 1
    : -1;

  let changed = false;
  const next = turns.map((turn, idx) => {
    const localId = turn.lineId || turn.id;
    const add: HighlightMark[] = [];
    const remove: HighlightMark[] = [];
    if (lineStarAdd.has(localId) || turnStarAdd.has(idx)) add.push('starred');
    else if (lineStarRemove.has(localId) || turnStarRemove.has(idx)) remove.push('starred');
    if (lineNeedsYou.has(localId) || idx === fallbackNeedsYouIndex) add.push('needs_you');
    if (add.length === 0 && remove.length === 0) return turn;
    const merged = mergeHighlightMarks(turn.marks, add, remove);
    const prev = normalizeHighlightMarks(turn.marks);
    const same = (merged ? merged.length : 0) === prev.length &&
      prev.every((m, k) => (merged ? merged[k] === m : false));
    if (same) return turn;
    changed = true;
    const copy = Object.assign({}, turn, { marks: merged }) as T;
    return copy;
  });

  return changed ? next : turns.slice();
}

// --- Deterministic item classifier matching `server/internal/transcript/timeline_highlights.go` ---

const DECISION_TOOLS: ReadonlySet<string> = new Set([
  'AskUserQuestion',
  'ExitPlanMode',
  'ask_user'
]);

const UNANSWERED_REASONS: ReadonlySet<string> = new Set([
  'withdrawn',
  'cleared',
  'expired',
  'replied_in_chat',
  'cancelled',
  'canceled',
  'dismissed',
  'pending',
  'open',
  'defaulted',
  'auto_started'
]);

const NON_OWNER_DECISION_NEEDLES: readonly string[] = [
  'the designated supervisor answered',
  'the assistant answered your questions',
  'answered by the assistant',
  'answered_by_assistant',
  '助手按我的规则先替我答了', // i18n-ignore: matches agents/answer.md assistant-answered header
  'アシスタントが私のルールに従って先に回答しました', // i18n-ignore: matches agents/answer.md assistant-answered header
  'taken by default',
  'nobody answered by the deadline',
  'answered_by_default',
  'automatic start',
  'for dispatch without asking',
  'withdrawn',
  'expired without',
  'cleared before answer',
  'closed this question without answering',
  'was cancelled',
  'was canceled',
  'did not answer',
  'did not pick an option',
  'nobody answered',
  '分钟内没有人回答', // i18n-ignore: matches agents/question_timed_out.md (zh-Hans)
  '分以内に誰も回答しませんでした', // i18n-ignore: matches agents/question_timed_out.md (ja)
  'did not wait for the answer',
  'no longer holds this turn',
  'ended without a supervisor answer'
];

function bareToolName(raw?: string): { canon: string; base: string; supervisionTool: string } {
  const canon = (raw || '').trim();
  const idx = canon.lastIndexOf('__');
  const base = idx >= 0 ? canon.slice(idx + 2) : canon;
  const isPersona = canon.startsWith('mcp__persona__') || canon.startsWith('mcp__persona_');
  const supervisionTool = isPersona ? base : '';
  return { canon, base, supervisionTool };
}

function turnOriginForItem(it: HighlightClassifierItem, isLoop: boolean): string {
  if (isLoop) return 'scheduled_task';
  const sk = it.source?.kind;
  if (sk === 'supervision') return 'supervision';
  if (sk === 'patrol' || sk === 'followup' || sk === 'scheduled_task') return 'scheduled_task';
  if (sk === 'conversation' || sk === 'side_conversation') return 'conversation';
  if (sk === 'extension') return 'extension';
  if (sk === 'notice' || sk === 'meeting') return 'system';

  const inj = it.injected;
  if (inj) {
    if (inj.state === 'supervise') return 'supervision';
    if (inj.kind === 'followup') return 'scheduled_task';
    if (inj.kind === 'extension_event') return 'extension';
    if (inj.kind === 'task_notice' || inj.kind === 'system') return 'system';
  }
  if (it.from) return 'conversation';
  if (it.botmux && (it.botmux.kind === 'trigger' || it.botmux.sender_type === 'bot')) return 'extension';
  return 'system';
}

const AGY_TS_HEADER_RE: RegExp = /^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/;

function stripToolResultTimestamp(text: string): string {
  const withoutHeader = AGY_TS_HEADER_RE.test(text)
    ? text.replace(AGY_TS_HEADER_RE, '').replace(/^Output:\r?\n/, '')
    : text;
  return withoutHeader.replace(/^\[[^\]]*\]\s*/g, '').trim();
}

function isOwnerAnsweredDecision(useItem: HighlightClassifierItem, resItem: HighlightClassifierItem): boolean {
  if (resItem.is_error) return false;
  const { canon, base, supervisionTool } = bareToolName(useItem.tool_name);
  const isDecisionTool = DECISION_TOOLS.has(canon) ||
    ((canon.startsWith('mcp__persona__') || canon.startsWith('mcp__persona_')) && DECISION_TOOLS.has(base));
  if (!isDecisionTool) return false;

  const cleaned = stripToolResultTimestamp((resItem.text || '').trim());
  if (!cleaned) return false;

  if (cleaned.startsWith('{')) {
    try {
      const obj = JSON.parse(cleaned) as Record<string, Object>;
      if (obj && typeof obj === 'object') {
        const reason = typeof obj['reason'] === 'string' ? obj['reason'].trim().toLowerCase() : '';
        const status = typeof obj['status'] === 'string' ? obj['status'].trim().toLowerCase() : '';
        const action = typeof obj['action'] === 'string' ? obj['action'].trim().toLowerCase() : '';
        const answeredBy = typeof obj['answered_by'] === 'string' ? obj['answered_by'].trim() : '';
        const by = typeof obj['by'] === 'string' ? obj['by'].trim() : '';
        if (
          obj['dismiss'] === true ||
          obj['cancel'] === true ||
          obj['cancelled'] === true ||
          obj['pending'] === true ||
          obj['remembered'] === true ||
          obj['auto_started'] === true ||
          obj['defaulted'] === true ||
          answeredBy !== '' ||
          by !== '' ||
          UNANSWERED_REASONS.has(reason) ||
          UNANSWERED_REASONS.has(status) ||
          action === 'cancel'
        ) {
          return false;
        }
        return true;
      }
    } catch (_) {
      // Fall through to plain-text check
    }
  }

  const lower = cleaned.toLowerCase();
  if (lower.startsWith('the user answered:')) return true;
  if (NON_OWNER_DECISION_NEEDLES.some((needle) => lower.includes(needle))) return false;
  return !(supervisionTool === 'ask_user' || base === 'ask_user');
}

export function classifyItemsTimelineHighlights(
  items: readonly HighlightClassifierItem[],
  pendingToolUseIds?: readonly string[],
  starredItemIds?: readonly string[]
): UserInputPosition[] {
  if (!items || items.length === 0) return [];
  const pendingSet = new Set<string>((pendingToolUseIds || []).filter((id) => Boolean(id)));
  const starredSet = new Set<string>((starredItemIds || []).filter((id) => Boolean(id)));

  interface Group {
    id: string;
    seq: number;
    start: number;
    present: boolean;
    excluded: boolean;
    otherExchange: boolean;
    origin: string;
  }

  const byStem = new Map<string, number>();
  const order: Group[] = [];

  for (let i = 0; i < items.length; i++) {
    const it = items[i];
    if (it.role !== 'user' || (it.kind !== 'text' && it.kind !== 'image') || it.tool_use_id) {
      continue;
    }
    const botmuxIgnored = Boolean(it.botmux && (it.botmux.kind === 'trigger' || it.botmux.sender_type === 'bot'));
    let ignore = Boolean(
      it.from ||
      it.wake ||
      it.supervision_user ||
      it.source ||
      it.injected ||
      botmuxIgnored
    );
    let otherExchange = ignore && !it.queued && it.source?.kind !== 'auto_continue';
    let userPresent = false;
    let isLoop = false;

    if (it.kind === 'image') {
      userPresent = true;
    } else if (!ignore) {
      const body = (it.text || '').trim();
      if (body.startsWith('/loop')) {
        ignore = true;
        otherExchange = otherExchange || !it.queued;
        isLoop = true;
      } else {
        userPresent = body.length > 0;
      }
    }
    const origin = ignore ? turnOriginForItem(it, isLoop) : '';

    const stem = inputEntryId(it.id);
    let at = byStem.get(stem);
    if (at === undefined) {
      at = order.length;
      byStem.set(stem, at);
      order.push({
        id: it.id,
        seq: it.seq,
        start: i,
        present: false,
        excluded: false,
        otherExchange: false,
        origin: ''
      });
    }
    const g = order[at];
    g.excluded = g.excluded || ignore;
    g.otherExchange = g.otherExchange || otherExchange;
    g.present = g.present || userPresent;
    if (!g.origin && origin) g.origin = origin;
  }

  const out: UserInputPosition[] = [];
  let end = items.length;

  for (let i = order.length - 1; i >= 0; i--) {
    const g = order[i];
    const genuine = g.present && !g.excluded;
    const nonUser = g.excluded && g.otherExchange;
    if (!genuine && !nonUser) continue;

    let turnEnd = end;
    for (let k = g.start + 1; k < end; k++) {
      if (items[k].wake) {
        turnEnd = k;
        break;
      }
    }
    const turn = items.slice(g.start, turnEnd);
    const origin = nonUser ? (g.origin || 'system') : '';

    const uses = new Map<string, HighlightClassifierItem>();
    const results = new Map<string, HighlightClassifierItem>();
    let hasNeedsYou = false;
    let hasStarred = false;
    let hasDecision = false;
    let promoted = false;
    let silentFinish = false;

    for (const ev of turn) {
      if (ev.kind === 'tool_use' && ev.tool_use_id) uses.set(ev.tool_use_id, ev);
      else if (ev.kind === 'tool_result' && ev.tool_use_id) results.set(ev.tool_use_id, ev);

      if (starredSet.has(ev.id)) hasStarred = true;
      if (ev.kind === 'tool_use' && ev.tool_use_id && pendingSet.has(ev.tool_use_id)) hasNeedsYou = true;
      if (ev.supervision_user || ev.fold?.supervision_user || (ev.injected?.state === 'supervise' && ev.injected?.level === 'user')) {
        promoted = true;
      }
    }

    uses.forEach((use, id) => {
      const res = results.get(id);
      if (!res || res.is_error) return;
      if (isOwnerAnsweredDecision(use, res)) hasDecision = true;
      const { supervisionTool } = bareToolName(use.tool_name);
      if (supervisionTool === 'notify_user' || supervisionTool === 'urgent_call') {
        promoted = true;
      } else if (supervisionTool === 'ask_user') {
        promoted = true;
        if (isOwnerAnsweredDecision(use, res)) hasDecision = true;
      } else if (supervisionTool === 'supervision_finish') {
        try {
          const parsed = JSON.parse(stripToolResultTimestamp(res.text || '')) as Record<string, Object>;
          if (parsed['visibility'] === 'user') promoted = true;
          else if (parsed['visibility'] === 'silent') silentFinish = true;
        } catch (_) {}
      } else if (supervisionTool === 'task_review') {
        const verdict = use.tool_input && typeof use.tool_input['verdict'] === 'string'
          ? use.tool_input['verdict']
          : '';
        const userCheck = Boolean(use.tool_input && use.tool_input['user_check'] === true);
        let bg = false;
        try {
          const parsed = JSON.parse(stripToolResultTimestamp(res.text || '')) as Record<string, Object>;
          bg = parsed['background'] === true;
        } catch (_) {}
        const internalAccepted = verdict === 'accepted' && !userCheck && bg;
        if (!internalAccepted && (verdict === 'accepted' || verdict === 'needs_user')) promoted = true;
      }
    });

    const rawMarks: HighlightMark[] = [];
    if (hasNeedsYou) rawMarks.push('needs_you');
    if (hasStarred) rawMarks.push('starred');
    if (hasDecision) rawMarks.push('decision');
    const marks = normalizeHighlightMarks(rawMarks);

    let include = true;
    if (origin !== '') {
      const isSupSource = turn.length > 0 && turn[0].source?.kind === 'supervision';
      const completedSilent = isSupSource && !promoted && silentFinish;
      if (completedSilent || marks.length === 0) {
        include = false;
      } else if (origin === 'supervision') {
        include = promoted || hasNeedsYou || hasStarred;
      } else {
        include = hasNeedsYou || hasStarred || hasDecision;
      }
    }

    if (genuine || include) {
      const pos: UserInputPosition = {
        id: g.id,
        seq: g.seq,
        ...(marks.length > 0 ? { marks: marks } : {}),
        ...(nonUser ? { origin: origin } : {})
      };
      out.push(pos);
    }
    end = g.start;
  }

  out.reverse();
  return out;
}
