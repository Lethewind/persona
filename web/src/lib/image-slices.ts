// A long picture (a scrolling screenshot, #35106) cut into slices a model can read: scaling it whole to max_side on its
// long side leaves a 1080 × 8400 capture about 205 px wide. Each slice keeps the short side (at most max_side) and is at
// most max_side long, the slices overlapping by SLICE_OVERLAP output pixels, top to bottom (left to right for a wide
// one). The Android client cuts with the same three gates and numbers (docs/protocol/protocol.md "Long pictures"). Pure
// functions: the drawing and encoding are lib/image-scale.ts's, passed in, so the arithmetic and budget are tested here.

/** Output pixels two neighbouring slices share, so a line cut by one edge is whole in the other. */
export const SLICE_OVERLAP = 48;
/** The narrowest short side the budget may scale slices down to. */
export const MIN_SLICE_SHORT = 720;

/** One encoded picture of a message, as `DraftImage` carries it (base64 `data`). */
export interface PictureSlice {
  mime: string;
  data: string;
}

/** One slice: the source rectangle (x, y, width, height in source pixels) and the size it is drawn at. */
export interface SliceRect {
  sx: number;
  sy: number;
  sw: number;
  sh: number;
  width: number;
  height: number;
}

/** What a message has left for pictures: how many more, and how many more base64 characters. */
export interface SliceRoom {
  count: number;
  bytes: number;
}

/**
 * Whether a `width` × `height` picture is cut (#36170), identical to Android `longImageShortSide`. All three readability
 * gates must hold; each ratio check is exact integer math:
 * 1. Orientation-aware aspect: a tall picture (`height >= width`) is past 2.5:1 (`2*long > 5*short`); a wide one is past
 *    3:1 (`long > 3*short`). Moderately wide diagrams and flowcharts stay whole.
 * 2. Whole-image readability: scaling the whole picture to `maxSide` would leave the short side under 600 px
 *    (`short*maxSide < 600*long`). At/above 600 px the intact scaled image is already clear and is never cut.
 * 3. Minimum slicing gain: at slice short side `s0 = min(short, maxSide)` the rounded long side is at least 1.5×
 *    `maxSide` (`2*scaledLong >= 3*maxSide`, i.e. ≥2400 px at `maxSide = 1600`), so a barely-over-max_side image is
 *    not cut into two mostly duplicate slices.
 * Anything else (an ordinary photo, a moderate diagram, or a strip still readable whole) takes the ordinary path.
 */
export function shouldSlice(width: number, height: number, maxSide: number): boolean {
  const short = Math.min(width, height);
  const long = Math.max(width, height);
  if (short <= 0 || maxSide <= 0) return false;
  // 1. Orientation-aware aspect ratio.
  if (height >= width ? 2 * long <= 5 * short : long <= 3 * short) return false;
  // 2. The whole picture scaled to maxSide must squeeze the short side below 600 px.
  if (short * maxSide >= 600 * long) return false;
  // 3. The slices at s0 must gain at least 1.5× maxSide of long side. scaledLong is round(long*s0/short), computed as
  //    exact integer half-up so it matches the Android gate with no floating-point tie.
  const s0 = Math.min(short, maxSide);
  const scaledLong = Math.floor((2 * long * s0 + short) / (2 * short));
  return 2 * scaledLong >= 3 * maxSide;
}

/** Ranges along the long side, in source pixels, for slices with short side `s` (k = s / short): each Ls = floor(max_side
 *  / k) long, overlapping by ceil(SLICE_OVERLAP / k); the last one ends at the far edge and is as long as the others. */
export function sliceRanges(long: number, short: number, s: number, maxSide: number): { start: number; length: number }[] {
  // max_side / k and SLICE_OVERLAP / k as max_side * short / s: integer arithmetic, so floor and ceil never land an ulp off
  const ls = Math.floor((maxSide * short) / s);
  if (long <= ls) return [{ start: 0, length: long }];
  const os = Math.ceil((SLICE_OVERLAP * short) / s);
  const step = ls - os;
  const n = Math.ceil((long - ls) / step) + 1;
  const ranges: { start: number; length: number }[] = [];
  for (let i = 0; i < n - 1; i++) ranges.push({ start: i * step, length: ls });
  ranges.push({ start: long - ls, length: ls });
  return ranges;
}

/** The slices of a `width` × `height` picture at short side `s`, as source rectangles and output sizes, in reading order. */
export function planSlices(width: number, height: number, s: number, maxSide: number): SliceRect[] {
  const tall = height >= width;
  const short = tall ? width : height;
  const long = tall ? height : width;
  return sliceRanges(long, short, s, maxSide).map(({ start, length }) => {
    const out = Math.min(maxSide, Math.round((length * s) / short));
    return tall
      ? { sx: 0, sy: start, sw: width, sh: length, width: s, height: out }
      : { sx: start, sy: 0, sw: length, sh: height, width: out, height: s };
  });
}

/** Short sides to try, widest first: s0, then max(720, 0.8 × s0), then 720, keeping only narrower ones of at least 720. */
export function shortSides(s0: number): number[] {
  const sides = [s0];
  for (const s of [Math.max(MIN_SLICE_SHORT, Math.round(s0 * 0.8)), MIN_SLICE_SHORT]) {
    if (s < sides[sides.length - 1] && s >= MIN_SLICE_SHORT) sides.push(s);
  }
  return sides;
}

/** The budget's tries in order: (s0, 0.75), (s0, 0.6), then each narrower short side at 0.6. */
export function sliceSteps(s0: number): { short: number; quality: number }[] {
  const [first, ...narrower] = shortSides(s0);
  return [{ short: first, quality: 0.75 }, { short: first, quality: 0.6 }, ...narrower.map((short) => ({ short, quality: 0.6 }))];
}

/** One encoded slice: its payload and its encoded size in bytes (held to image_bytes). */
export interface EncodedSlice extends PictureSlice {
  bytes: number;
}

/** Draws and encodes one slice as a JPEG at `quality`; null when the page cannot. */
export type SliceEncoder = (rect: SliceRect, quality: number) => Promise<EncodedSlice | null>;

/** How a long picture fits a message: every slice, only the first ones, or none (why: the count or the bytes). */
export type SliceChoice =
  | { kind: "all"; slices: EncodedSlice[]; total: number }
  | { kind: "prefix"; slices: EncodedSlice[]; total: number }
  | { kind: "none"; why: "count" | "bytes"; total: number };

/** How many of `sizes` (base64 lengths, in order) fit `room`: the longest prefix within both its count and its bytes. */
export function fittingPrefix(sizes: readonly number[], room: SliceRoom): number {
  let used = 0;
  let n = 0;
  for (const size of sizes) {
    if (n + 1 > room.count || used + size > room.bytes) break;
    used += size;
    n++;
  }
  return n;
}

/** The slices of a long `width` × `height` picture that go: the first step whose slices all fit `room` and are each
 *  within image_bytes; failing every step, the longest prefix of the last step's slices that does. Null when a slice
 *  cannot be encoded. Steps that cannot fit are given up as soon as that is known, without encoding the rest. */
export async function chooseSlices(
  width: number,
  height: number,
  limits: { max_side: number; image_bytes: number },
  room: SliceRoom,
  encode: SliceEncoder,
): Promise<SliceChoice | null> {
  const s0 = Math.min(width, height, limits.max_side);
  const steps = sliceSteps(s0);
  for (let i = 0; i < steps.length; i++) {
    const { short, quality } = steps[i];
    const rects = planSlices(width, height, short, limits.max_side);
    const last = i === steps.length - 1;
    if (!last && rects.length > room.count) continue;
    const slices: EncodedSlice[] = [];
    let used = 0;
    for (const rect of rects) {
      if (slices.length >= room.count) break;
      const slice = await encode(rect, quality);
      if (!slice) return null;
      if (slice.bytes > limits.image_bytes || used + slice.data.length > room.bytes) break;
      slices.push(slice);
      used += slice.data.length;
    }
    if (slices.length === rects.length) return { kind: "all", slices, total: rects.length };
    if (!last) continue;
    if (slices.length) return { kind: "prefix", slices, total: rects.length };
    return { kind: "none", why: room.count < 1 ? "count" : "bytes", total: rects.length };
  }
  return null; // unreachable: there is always a last step
}
