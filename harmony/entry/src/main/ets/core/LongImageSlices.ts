// Long scrolling screenshot slicer for HarmonyOS (parity with web/src/lib/image-slices.ts and Android LongImageSlices.kt,
// #35106 / #35218 / #35244; docs/protocol/protocol.md "Pictures in a message").
// Pure TypeScript — zero @kit.* or ArkUI imports so Node host tests execute the exact production arithmetic.

/** A picture is long when its long side is strictly more than this multiple of its short side. */
export const LONG_IMAGE_RATIO: number = 2;
/** Output pixels two neighbouring slices share so a line cut by one edge stays intact in the next. */
export const LONG_IMAGE_SLICE_OVERLAP: number = 48;
/** The narrowest short side the budget fallback may scale slices down to. */
export const LONG_IMAGE_MIN_SHORT_SIDE: number = 720;

export interface LongImageSliceRange {
  readonly start: number;
  readonly length: number;
}

export interface LongImageSliceRect {
  readonly sx: number;
  readonly sy: number;
  readonly sw: number;
  readonly sh: number;
  readonly width: number;
  readonly height: number;
}

export interface LongImageSliceStep {
  readonly short: number;
  readonly quality: number;
}

export interface LongImageSliceRoom {
  readonly count: number;
  readonly bytes: number;
}

export interface LongImageSliceLimits {
  readonly maxSide: number;
  readonly imageBytes: number;
}

export interface EncodedLongImageSlice {
  readonly mime: string;
  readonly data: string;
  readonly bytes: number;
}

export type LongImageSliceEncoder = (rect: LongImageSliceRect, quality: number) => Promise<EncodedLongImageSlice | null>;

export interface LongImageSliceChoice {
  readonly kind: 'all' | 'prefix' | 'none';
  readonly slices: EncodedLongImageSlice[];
  readonly total: number;
  readonly why?: 'count' | 'bytes';
}

export interface LongImageSliceNoteSpec {
  readonly attached: number;
  readonly total: number;
}

/**
 * Whether a `width` × `height` picture is cut into slices: long (> 2:1) AND still past `maxSide`
 * once its short side is capped to `maxSide`. Ordinary photos take the legacy path unchanged.
 */
export function shouldSliceLongImage(width: number, height: number, maxSide: number): boolean {
  if (!Number.isFinite(width) || !Number.isFinite(height) || !Number.isFinite(maxSide) || maxSide <= 0) {
    return false;
  }
  const short = Math.min(width, height);
  const longSide = Math.max(width, height);
  if (short <= 0 || longSide <= LONG_IMAGE_RATIO * short) return false;
  const s0 = Math.min(short, maxSide);
  return Math.round((longSide * s0) / short) > maxSide;
}

/**
 * Ranges along the long side in source pixels for output short side `targetShort`:
 * each `ls = floor(maxSide * shortSide / targetShort)`, overlapping by `ceil(48 * shortSide / targetShort)`.
 * The final range aligns to the far edge (`longSide - ls`).
 */
export function sliceLongImageRanges(
  longSide: number,
  shortSide: number,
  targetShort: number,
  maxSide: number
): LongImageSliceRange[] {
  if (longSide <= 0 || shortSide <= 0 || targetShort <= 0 || maxSide <= 0) return [];
  const ls = Math.floor((maxSide * shortSide) / targetShort);
  if (ls <= 0) return [];
  if (longSide <= ls) return [{ start: 0, length: longSide }];
  const os = Math.ceil((LONG_IMAGE_SLICE_OVERLAP * shortSide) / targetShort);
  const step = Math.max(1, ls - os);
  const count = Math.ceil((longSide - ls) / step) + 1;
  const ranges: LongImageSliceRange[] = [];
  for (let i = 0; i < count - 1; i++) {
    ranges.push({ start: i * step, length: ls });
  }
  ranges.push({ start: longSide - ls, length: ls });
  return ranges;
}

/** Source rectangles and output dimensions in reading order (top-to-bottom for tall, left-to-right for wide). */
export function planLongImageSlices(
  width: number,
  height: number,
  targetShort: number,
  maxSide: number
): LongImageSliceRect[] {
  const tall = height >= width;
  const shortSide = tall ? width : height;
  const longSide = tall ? height : width;
  const ranges = sliceLongImageRanges(longSide, shortSide, targetShort, maxSide);
  const rects: LongImageSliceRect[] = [];
  for (let i = 0; i < ranges.length; i++) {
    const r = ranges[i];
    const out = Math.min(maxSide, Math.round((r.length * targetShort) / shortSide));
    if (tall) {
      rects.push({ sx: 0, sy: r.start, sw: width, sh: r.length, width: targetShort, height: out });
    } else {
      rects.push({ sx: r.start, sy: 0, sw: r.length, sh: height, width: out, height: targetShort });
    }
  }
  return rects;
}

/** Short sides to attempt, widest first: `s0`, then `max(720, round(0.8 * s0))`, then `720`. */
export function longImageShortSides(s0: number): number[] {
  const safe = Math.floor(s0);
  if (safe <= 0) return [];
  const sides: number[] = [safe];
  const candidates: number[] = [Math.max(LONG_IMAGE_MIN_SHORT_SIDE, Math.round(safe * 0.8)), LONG_IMAGE_MIN_SHORT_SIDE];
  for (let i = 0; i < candidates.length; i++) {
    const s = candidates[i];
    if (s < sides[sides.length - 1] && s >= LONG_IMAGE_MIN_SHORT_SIDE) {
      sides.push(s);
    }
  }
  return sides;
}

/** Budget retry order: `(s0, 75)`, `(s0, 60)`, then each narrower short side at quality `60`. */
export function longImageSliceSteps(s0: number): LongImageSliceStep[] {
  const sides = longImageShortSides(s0);
  if (sides.length === 0) return [];
  const first = sides[0];
  const steps: LongImageSliceStep[] = [
    { short: first, quality: 75 },
    { short: first, quality: 60 }
  ];
  for (let i = 1; i < sides.length; i++) {
    steps.push({ short: sides[i], quality: 60 });
  }
  return steps;
}

/**
 * Picks the first step whose slices all fit `limits.imageBytes` and `room` (`count` & base64 `bytes`),
 * falling back to the longest fitting prefix of the final step. Returns `undefined` if encoding fails.
 */
export async function chooseLongImageSlices(
  width: number,
  height: number,
  limits: LongImageSliceLimits,
  room: LongImageSliceRoom,
  encode: LongImageSliceEncoder
): Promise<LongImageSliceChoice | undefined> {
  const s0 = Math.min(width, height, limits.maxSide);
  const steps = longImageSliceSteps(s0);
  if (steps.length === 0) return undefined;
  for (let i = 0; i < steps.length; i++) {
    const step = steps[i];
    const rects = planLongImageSlices(width, height, step.short, limits.maxSide);
    const isLast = i === steps.length - 1;
    if (!isLast && rects.length > room.count) continue;
    const slices: EncodedLongImageSlice[] = [];
    let used = 0;
    for (let j = 0; j < rects.length; j++) {
      if (slices.length >= room.count) break;
      const encoded = await encode(rects[j], step.quality);
      if (!encoded) return undefined;
      if (encoded.bytes > limits.imageBytes || used + encoded.data.length > room.bytes) break;
      slices.push(encoded);
      used += encoded.data.length;
    }
    if (slices.length === rects.length) {
      return { kind: 'all', slices: slices, total: rects.length };
    }
    if (!isLast) continue;
    if (slices.length > 0) {
      return { kind: 'prefix', slices: slices, total: rects.length };
    }
    return { kind: 'none', slices: [], total: rects.length, why: room.count < 1 ? 'count' : 'bytes' };
  }
  return undefined;
}

/** Estimated slice count at full `s0` for the thumbnail badge (`0` when picture is not sliced). */
export function estimateLongImageSliceCount(width: number, height: number, maxSide: number): number {
  if (!shouldSliceLongImage(width, height, maxSide)) return 0;
  const s0 = Math.min(width, height, maxSide);
  return planLongImageSlices(width, height, s0, maxSide).length;
}

/** Appends a localized slice note cleanly after the user's trimmed text. */
export function appendLongImageSliceNote(
  text: string,
  attached: number,
  total: number,
  fullTemplate: string,
  partialTemplate: string
): string {
  if (attached <= 0 || total <= 0) return text;
  const template = attached < total ? partialTemplate : fullTemplate;
  const note = template
    .replace('{total}', String(total))
    .replace('{attached}', String(attached));
  const base = text.trimEnd();
  return base ? base + '\n' + note : note;
}
